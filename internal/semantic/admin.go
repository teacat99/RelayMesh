package semantic

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// tokensPerChar 把「字符数」估成「token 数」的系数：按中文约 0.7 token / 字，再加标题前缀与块间重叠的开销，
// 是偏保守的上限（英文实际约少一半）。只用于界面上的预估，实际花费以服务回报的用量为准。
const tokensPerChar = 0.8

// EstimateTokensFor 把字符数估成 token 数（上限）。
func EstimateTokensFor(chars int64) int64 { return int64(float64(chars) * tokensPerChar) }

// KindStat 是某个项目里一种内容类型的体量（与「当前是否允许外发这种类型」无关：设置页据此估算「勾上之后会多发多少」）。
type KindStat struct {
	Count int   `json:"count"`
	Chars int64 `json:"chars"`
}

// ProjectStatus 是一个项目的语义检索情况（设置页的项目列表用）。
type ProjectStatus struct {
	ID       uint   `json:"id"`
	Name     string `json:"name"`
	Slug     string `json:"slug"`
	Archived bool   `json:"archived,omitempty"`
	Enabled  bool   `json:"enabled"`

	// 以下按「当前允许的内容类型」统计。
	Eligible      int   `json:"eligible"`       // 范围内（允许类型）的条目数
	Covered       int   `json:"covered"`        // 其中已追平的（已嵌入，或判定为不嵌入）
	Chars         int64 `json:"chars"`          // 全部内容的字符数
	EstTokens     int64 `json:"est_tokens"`     // 全部嵌入需要的 token（上限估算）
	PendingTokens int64 `json:"pending_tokens"` // 还没追平的部分需要的 token（上限估算）

	// 各类内容（SearchKinds 里的每一类）各自的体量（不论当前是否允许）。
	Kinds map[string]KindStat `json:"kinds"`
}

// Status 是语义检索的整体状态。
type Status struct {
	State  State  `json:"state"`
	Reason string `json:"reason,omitempty"`

	Enabled    bool     `json:"enabled"`
	Paused     bool     `json:"paused"`
	Kinds      []string `json:"kinds"`
	ProjectIDs []uint   `json:"project_ids"`
	Sig        string   `json:"sig"`

	Entries      int64 `json:"entries"`       // 向量库里已嵌入的条目（含旧签名的）
	Skipped      int64 `json:"skipped"`       // 内容太短而不嵌入的条目
	Failed       int64 `json:"failed"`        // 服务拒绝嵌入的条目
	StaleEntries int64 `json:"stale_entries"` // 签名与当前不同、需要重建的条目
	Truncated    int64 `json:"truncated"`     // 因超长只嵌入了前面部分的条目
	Chunks       int64 `json:"chunks"`
	VecBytes     int64 `json:"vec_bytes"`
	MaxChunks    int   `json:"max_chunks"`

	// 范围内条目数 / 已追平 / 待嵌入：不带 detail 时是工作协程上一次对账的快照（snapshot_at 是它的时间）；
	// 关闭、暂停、没有勾选项目等不运行的状态下没有快照（全为 0、没有 snapshot_at），要看现算的数字请加 detail。
	Eligible      int        `json:"eligible"`
	Covered       int        `json:"covered"`
	Pending       int        `json:"pending"`
	PendingTokens int64      `json:"pending_tokens"`
	SnapshotAt    *time.Time `json:"snapshot_at,omitempty"`
	ProgressDone  int        `json:"progress_done"`
	ProgressTotal int        `json:"progress_total"`

	RetryAt     *time.Time `json:"retry_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`

	IndexLoaded  bool  `json:"index_loaded"`
	IndexEntries int   `json:"index_entries"`
	IndexChunks  int   `json:"index_chunks"`
	IndexBytes   int64 `json:"index_bytes"`

	ChunksPerMinute  int     `json:"chunks_per_minute"`
	QueriesPerMinute int     `json:"queries_per_minute"`
	MinScore         float32 `json:"min_score"`

	Projects []ProjectStatus `json:"projects,omitempty"`
}

// agg 是一组条目的统计：总数、已追平数、字符数与还差多少字符。
type agg struct {
	total, covered int
	chars, pending int64
}

func (a *agg) add(covered bool, chars int64) {
	a.total++
	a.chars += chars
	if covered {
		a.covered++
	} else {
		a.pending += chars
	}
}

// projectAgg 是一个项目的统计：allowed 只含当前允许的类型，kinds 含五类各自的体量。
type projectAgg struct {
	allowed agg
	kinds   map[string]KindStat
}

// measureAll 一次读库（五类内容在全部项目里的条目 + 全部向量条目），按项目归并统计：
// overall 只含已勾选的项目与允许的类型；per 含每个项目（包括没勾选的——「如果勾上会有多大」是设置页给用户的预估）。
func (c *Controller) measureAll(ctx context.Context, ev *eval, projectIDs []uint) (overall agg, per map[uint]*projectAgg, err error) {
	per = map[uint]*projectAgg{}
	if len(projectIDs) == 0 {
		return
	}
	elig, e := c.st.SemanticEligible(ctx, store.SearchKinds, projectIDs)
	if e != nil {
		return overall, nil, e
	}
	entries, e := c.st.SemanticEntries(ctx)
	if e != nil {
		return overall, nil, e
	}
	ticked := map[uint]bool{}
	for _, id := range ev.pids {
		ticked[id] = true
	}
	allowed := map[string]bool{}
	for _, k := range ev.run.Kinds {
		allowed[k] = true
	}
	for kind, m := range elig {
		for ref, info := range m {
			covered := false
			if en, ok := entries[kind][ref]; ok {
				covered, _, _ = entryUpToDate(en, info, ev.sig)
			}
			// 一个条目可能属于不止一个项目（例如同一个工作流被两个项目收纳）：每个项目的统计里都算一份，
			// 总体统计里只算一份（只要有一个归属项目是已勾选的）。
			anyTicked := false
			for _, pid := range info.Owners {
				a := per[pid]
				if a == nil {
					a = &projectAgg{kinds: map[string]KindStat{}}
					per[pid] = a
				}
				ks := a.kinds[kind]
				ks.Count++
				ks.Chars += info.Chars
				a.kinds[kind] = ks
				if allowed[kind] {
					a.allowed.add(covered, info.Chars)
				}
				if ticked[pid] {
					anyTicked = true
				}
			}
			if allowed[kind] && anyTicked {
				overall.add(covered, info.Chars)
			}
		}
	}
	return
}

// Status 返回整体状态；detail 为 true 时额外现算各项目的范围、覆盖率与 token 预估（查询较重，设置页打开时才用）。
func (c *Controller) Status(ctx context.Context, detail bool) (*Status, error) {
	ev, err := c.evaluate(ctx)
	if err != nil {
		return nil, err
	}
	stats, err := c.st.SemanticStats(ctx, ev.sig)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	running, rt := c.running, c.rt
	c.mu.Unlock()
	loaded, ie, ic, ib := c.IndexLoaded()

	st := &Status{
		Enabled: ev.run.Enabled, Paused: ev.run.Paused, Kinds: ev.run.Kinds, ProjectIDs: append([]uint{}, ev.pids...), Sig: ev.sig,
		Entries: stats.Entries, Skipped: stats.Skipped, Failed: stats.Failed, StaleEntries: stats.StaleSig,
		Truncated: stats.Truncated, Chunks: stats.Chunks, VecBytes: stats.VecBytes, MaxChunks: c.o.MaxChunks,
		IndexLoaded: loaded, IndexEntries: ie, IndexChunks: ic, IndexBytes: ib,
		ChunksPerMinute: c.o.ChunksPerMinute, QueriesPerMinute: c.QueriesPerMinute(), MinScore: c.effectiveMinScore(ev.cfg),
	}
	switch {
	case ev.state != "":
		st.State, st.Reason = ev.state, ev.reason
	case stats.StaleSig > 0:
		st.State, st.Reason = StateNeedsRebuild, "嵌入模型或维度变了，旧向量已停用；确认重建后会重新嵌入（会花 token）"
	case running && rt.state != "":
		st.State, st.Reason = rt.state, rt.reason
	default:
		st.State = StateIdle
	}
	if rt.lastErr != "" {
		st.LastError = rt.lastErr
		t := rt.lastErrAt
		st.LastErrorAt = &t
	}
	if !rt.retryAt.IsZero() && st.State == StateRetry {
		t := rt.retryAt
		st.RetryAt = &t
	}
	// 对账快照与本轮进度只在「允许运行」时才带：关闭、暂停、没有勾选项目……的时候工作协程已经停了，旧数字只会误导；要看现算的数字用 detail。
	if ev.state == "" {
		st.ProgressDone, st.ProgressTotal = rt.done, rt.total
		if !rt.snapAt.IsZero() {
			t := rt.snapAt
			st.SnapshotAt = &t
			st.Eligible, st.Covered, st.Pending, st.PendingTokens = rt.eligible, rt.covered, rt.pending, EstimateTokensFor(rt.pendingChars)
		}
	}
	if !detail {
		return st, nil
	}

	// 现算：整体与各项目（一次读库，不随项目数成倍增加）
	projects, err := c.st.ListProjects(ctx, true)
	if err != nil {
		return nil, err
	}
	ids := make([]uint, 0, len(projects))
	for _, p := range projects {
		ids = append(ids, p.ID)
	}
	overall, per, err := c.measureAll(ctx, ev, ids)
	if err != nil {
		return nil, err
	}
	st.Eligible, st.Covered, st.Pending, st.PendingTokens = overall.total, overall.covered, overall.total-overall.covered, EstimateTokensFor(overall.pending)
	now := c.o.Now()
	st.SnapshotAt = &now

	ticked := map[uint]bool{}
	for _, id := range ev.pids {
		ticked[id] = true
	}
	for _, p := range projects {
		a := per[p.ID]
		if a == nil {
			a = &projectAgg{kinds: map[string]KindStat{}}
		}
		kinds := make(map[string]KindStat, len(store.SearchKinds))
		for _, k := range store.SearchKinds {
			kinds[k] = a.kinds[k]
		}
		st.Projects = append(st.Projects, ProjectStatus{
			ID: p.ID, Name: p.Name, Slug: p.Slug, Archived: p.ArchivedAt != nil, Enabled: ticked[p.ID],
			Eligible: a.allowed.total, Covered: a.allowed.covered, Chars: a.allowed.chars,
			EstTokens: EstimateTokensFor(a.allowed.chars), PendingTokens: EstimateTokensFor(a.allowed.pending), Kinds: kinds,
		})
	}
	return st, nil
}

// NotReadyError 表示现在还不能打开语义检索（密钥不可用 / 维度没填）；Reason 面向用户。
type NotReadyError struct{ Reason string }

func (e *NotReadyError) Error() string { return e.Reason }

// SetEnabled 打开 / 关闭总开关。打开前要求密钥可用且维度已填；打开会清除暂停状态；关闭立刻释放内存缓存（向量保留、不再使用）。
func (c *Controller) SetEnabled(ctx context.Context, on bool) (store.SemanticRun, error) {
	if on {
		view, err := c.emb.Status(ctx)
		if err != nil {
			return store.SemanticRun{}, err
		}
		if view.Key.State != embedding.KeyOK {
			return store.SemanticRun{}, &NotReadyError{Reason: keyReason(view.Key) + "；请先在「语义检索」配置里保存可用的 API Key"}
		}
		if view.Config.Dimensions <= 0 {
			return store.SemanticRun{}, &NotReadyError{Reason: "请先填写具体的向量维度（不能是 0）"}
		}
	}
	run, err := c.st.UpdateSemanticRun(ctx, func(r store.SemanticRun) store.SemanticRun {
		r.Enabled = on
		if on {
			r.Paused, r.PauseReason = false, ""
		}
		return r
	}, nil)
	if err != nil {
		return run, err
	}
	if !on {
		c.releaseAll()
	}
	c.Notify()
	return run, nil
}

// ScopeResult 是修改勾选范围的结果。
type ScopeResult struct {
	Added   []uint `json:"added"`
	Removed []uint `json:"removed"`
	Deleted int    `json:"deleted_entries"` // 因为不在范围内而被立即删除向量的条目数
}

// SetScope 修改勾选的项目与允许外发的内容类型（nil = 不改）。范围缩小时，范围外的向量在返回之前就已同步删除（V8），
// 并让进行中的流水线作废它手里的落库（scopeGen 前进），所以取消勾选的内容不会被复活。
func (c *Controller) SetScope(ctx context.Context, kinds *[]string, projects *[]uint) (*ScopeResult, error) {
	var normKinds []string
	if kinds != nil {
		k, err := store.NormalizeSemanticKinds(*kinds)
		if err != nil {
			return nil, err
		}
		normKinds = k
	}
	res := &ScopeResult{Added: []uint{}, Removed: []uint{}}

	c.dataMu.Lock()
	c.scopeGen++
	err := func() error {
		if projects != nil {
			added, removed, err := c.st.SetSemanticProjectIDs(ctx, *projects)
			if err != nil {
				return err
			}
			if added != nil {
				res.Added = added
			}
			if removed != nil {
				res.Removed = removed
			}
		}
		if kinds != nil {
			if _, err := c.st.UpdateSemanticRun(ctx, func(r store.SemanticRun) store.SemanticRun {
				r.Kinds = normKinds
				return r
			}, nil); err != nil {
				return err
			}
		}
		n, err := c.removeOrphansLocked(ctx)
		res.Deleted = n
		return err
	}()
	c.dataMu.Unlock()
	if err != nil {
		return nil, err
	}
	c.covMu.Lock()
	c.cov = map[string]covEntry{}
	c.covMu.Unlock()
	c.Notify()
	return res, nil
}

// removeOrphansLocked 删掉所有「不在当前范围（已勾选项目 ∩ 允许类型）内」的条目；调用方持有 dataMu。
func (c *Controller) removeOrphansLocked(ctx context.Context) (int, error) {
	run, err := c.st.GetSemanticRun(ctx)
	if err != nil {
		return 0, err
	}
	pids, err := c.st.SemanticProjectIDs(ctx)
	if err != nil {
		return 0, err
	}
	elig, err := c.st.SemanticEligible(ctx, run.Kinds, pids)
	if err != nil {
		return 0, err
	}
	entries, err := c.st.SemanticEntries(ctx)
	if err != nil {
		return 0, err
	}
	var orphans []store.SemanticKey
	for kind, m := range entries {
		for ref := range m {
			if _, ok := elig[kind][ref]; !ok {
				orphans = append(orphans, store.SemanticKey{Kind: kind, Ref: ref})
			}
		}
	}
	return len(orphans), c.deleteEntriesLocked(ctx, entries, orphans)
}

// Pause 暂停：后台嵌入与语义查询都停止，内存缓存释放；向量保留。
func (c *Controller) Pause(ctx context.Context) error {
	if _, err := c.st.UpdateSemanticRun(ctx, func(r store.SemanticRun) store.SemanticRun {
		r.Paused, r.PauseReason = true, ""
		return r
	}, nil); err != nil {
		return err
	}
	c.releaseAll()
	c.Notify()
	return nil
}

// Resume 继续（同时清掉自动暂停留下的原因）。
func (c *Controller) Resume(ctx context.Context) error {
	if _, err := c.st.UpdateSemanticRun(ctx, func(r store.SemanticRun) store.SemanticRun {
		r.Paused, r.PauseReason = false, ""
		return r
	}, nil); err != nil {
		return err
	}
	c.Notify()
	return nil
}

// Rescan 立即对账一次（没有工作协程且应当运行时会启动它）。
func (c *Controller) Rescan() {
	c.covMu.Lock()
	c.cov = map[string]covEntry{}
	c.covMu.Unlock()
	c.Notify()
}

// RebuildResult 是重建的结果。
type RebuildResult struct {
	Dropped int `json:"dropped_entries"`
}

// Rebuild 在模型 / 维度变了之后，由用户确认：删掉签名不符的旧向量（以及上次被服务拒绝的条目，让它们重试），
// 然后按新签名重新嵌入。没有可重建的内容返回 invalid-input 错误。
func (c *Controller) Rebuild(ctx context.Context) (*RebuildResult, error) {
	view, err := c.emb.Status(ctx)
	if err != nil {
		return nil, err
	}
	sig := SigOf(view.Config)

	c.dataMu.Lock()
	c.scopeGen++
	entries, err := c.st.SemanticEntries(ctx)
	if err != nil {
		c.dataMu.Unlock()
		return nil, err
	}
	var drop []store.SemanticKey
	for kind, m := range entries {
		for ref, e := range m {
			if (e.State == "ok" && e.Sig != sig) || (e.State == "skipped" && strings.HasPrefix(e.Sig, failedSigPrefix)) {
				drop = append(drop, store.SemanticKey{Kind: kind, Ref: ref})
			}
		}
	}
	if len(drop) == 0 {
		c.dataMu.Unlock()
		return nil, store.NewInvalidInputError("没有需要重建的内容")
	}
	err = c.deleteEntriesLocked(ctx, entries, drop)
	c.releaseIndexLocked()
	c.dataMu.Unlock()
	if err != nil {
		return nil, err
	}
	c.qCache.clear()
	c.Notify()
	return &RebuildResult{Dropped: len(drop)}, nil
}

// ClearResult 是清除向量的结果。
type ClearResult struct {
	Entries int64 `json:"entries"`
	Chunks  int64 `json:"chunks"`
}

// Clear 删除全部向量并暂停（否则后台会立刻把它们重新嵌回来）。勾选的项目与设置保留。
func (c *Controller) Clear(ctx context.Context) (*ClearResult, error) {
	if _, err := c.st.UpdateSemanticRun(ctx, func(r store.SemanticRun) store.SemanticRun {
		r.Paused, r.PauseReason = true, ""
		return r
	}, nil); err != nil {
		return nil, err
	}
	c.dataMu.Lock()
	c.scopeGen++
	n, ch, err := c.st.SemanticClear(ctx)
	if err == nil {
		c.chunkCount.Store(0)
	}
	c.releaseIndexLocked()
	c.dataMu.Unlock()
	if err != nil {
		return nil, err
	}
	c.qCache.clear()
	c.covMu.Lock()
	c.cov = map[string]covEntry{}
	c.covMu.Unlock()
	c.Notify()
	return &ClearResult{Entries: n, Chunks: ch}, nil
}

// IsNotReady 判断错误是不是「现在还不能打开」。
func IsNotReady(err error) (*NotReadyError, bool) {
	var nr *NotReadyError
	if errors.As(err, &nr) {
		return nr, true
	}
	return nil, false
}
