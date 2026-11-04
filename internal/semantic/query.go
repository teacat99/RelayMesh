package semantic

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

const (
	minQueryRunes      = 2
	defaultQueryLimit  = 10
	maxQueryLimit      = 50
	snippetRunes       = 180
	candidateFactor    = 3 // 先取 3×limit 个候选，回源校验丢掉一些之后仍有足够的结果
	coverageCacheTTL   = 20 * time.Second
	indexLoadTimeout   = 3 * time.Minute
	maxCoverageEntries = 64
)

// QueryParams 是一次语义查询。范围字段与词法检索同义（project_id 与 workflow_id 互斥）。
type QueryParams struct {
	Q          string
	ProjectID  uint
	WorkflowID string
	Kinds      []string // 空 = 全部允许的类型
	Limit      int
	// MinScore 非 nil 时覆盖这一次查询的相似度下限（-1～1，余弦相似度的取值范围）。只给评测与阈值校准用：降到 -1 就是不设下限，
	// 才看得到完整的分数分布；只改「展示哪些命中」，同意范围、回源核对与限速都不受影响。
	MinScore *float32
}

// QueryHit 是一条语义命中：与词法命中同形状，外加相似度分数。
type QueryHit struct {
	store.SearchHit
	Score float32 `json:"score"`
}

// QueryResult 是一次语义查询的回执。State != ok 时 Hits 为空，Reason 说明原因（调用方退回词法结果并给一句话说明）。
type QueryResult struct {
	State   State      `json:"state"`
	Reason  string     `json:"reason,omitempty"`
	Hits    []QueryHit `json:"hits"`
	Covered int        `json:"covered"` // 范围内已追平的条目数
	Total   int        `json:"total"`   // 范围内的条目总数
}

type covEntry struct {
	at             time.Time
	covered, total int
}

func degraded(res *QueryResult, state State, reason string) *QueryResult {
	res.State, res.Reason, res.Hits = state, reason, []QueryHit{}
	return res
}

// Query 做一次语义查询：任何一步失败都返回 State != ok 的回执（不是错误），让调用方退回词法；
// 只有范围本身不合法（项目不存在、参数冲突）才返回 error。
func (c *Controller) Query(ctx context.Context, p QueryParams) (*QueryResult, error) {
	res := &QueryResult{State: StateOK, Hits: []QueryHit{}}
	q := CleanLine(p.Q) // V3：查询里粘贴的凭据同样先隐去
	if utf8.RuneCountInString(q) < minQueryRunes {
		return degraded(res, StateDegraded, "查询太短"), nil
	}
	if p.ProjectID > 0 && p.WorkflowID != "" {
		return nil, store.NewInvalidInputError("project_id 与 workflow_id 只能给一个")
	}
	ev, err := c.evaluate(ctx)
	if err != nil {
		c.logf("查询前读取设置失败：%v", err)
		return degraded(res, StateDegraded, "内部错误"), nil
	}
	if ev.state != "" {
		return degraded(res, ev.state, ev.reason), nil
	}
	kinds := intersectKinds(p.Kinds, ev.run.Kinds)
	if len(kinds) == 0 {
		return degraded(res, StateNoKinds, "这些内容类型没有开启语义检索"), nil
	}
	if p.ProjectID > 0 && !containsUint(ev.pids, p.ProjectID) {
		return degraded(res, StateProjectOff, "这个项目没有开启语义检索"), nil
	}
	// 范围先解析（项目不存在等错误在这里就返回，不会白白外发一次查询）
	scope, err := c.st.SemanticScopeFor(ctx, store.SearchQuery{ProjectID: p.ProjectID, WorkflowID: p.WorkflowID})
	if err != nil {
		return nil, err
	}
	stats, err := c.st.SemanticStats(ctx, ev.sig)
	if err != nil {
		c.logf("查询前统计失败：%v", err)
		return degraded(res, StateDegraded, "内部错误"), nil
	}
	if stats.StaleSig > 0 {
		return degraded(res, StateNeedsRebuild, "嵌入模型或维度变了，旧向量已停用；到设置里确认重建后恢复"), nil
	}
	if stats.Entries == 0 {
		return degraded(res, StateEmpty, "还没有可用的向量（后台尚未开始或还在嵌入）"), nil
	}

	vec, state, reason := c.queryVector(ctx, ev, q)
	if state != StateOK {
		return degraded(res, state, reason), nil
	}

	ix, err := c.ensureIndex(ctx, ev.sig, ev.cfg.Dimensions)
	if err != nil {
		if errors.Is(err, errFull) {
			return degraded(res, StateFull, fmt.Sprintf("向量块数超过上限 %d，没有加载向量库；请减少勾选的项目或内容类型", c.o.MaxChunks)), nil
		}
		c.logf("加载向量索引失败：%v", err)
		return degraded(res, StateDegraded, "向量库加载失败"), nil
	}

	limit := p.Limit
	if limit <= 0 {
		limit = defaultQueryLimit
	}
	if limit > maxQueryLimit {
		limit = maxQueryLimit
	}
	kindSet := map[string]bool{}
	for _, k := range kinds {
		kindSet[k] = true
	}
	minScore := c.effectiveMinScore(ev.cfg)
	if p.MinScore != nil {
		minScore = *p.MinScore
	}
	cands, err := ix.Search(vec, limit*candidateFactor, minScore, func(m Meta) bool {
		return kindSet[m.Kind] && scope.AllowsMeta(m.Kind, m.WorkflowID, m.ProjectID, m.ConversationID)
	})
	if err != nil {
		c.logf("语义检索失败：%v", err)
		return degraded(res, StateDegraded, "语义检索失败"), nil
	}

	// V4：逐条回源——重读最新原文、核对范围与归档、重算 text_hash，对不上就丢弃。
	keys := make([]store.SemanticKey, len(cands))
	for i, h := range cands {
		keys[i] = store.SemanticKey{Kind: h.Meta.Kind, Ref: h.Meta.Ref}
	}
	visible, err := c.st.SemanticVisible(ctx, scope, keys)
	if err != nil {
		c.logf("回源校验失败：%v", err)
		return degraded(res, StateDegraded, "内部错误"), nil
	}
	for _, h := range cands {
		t := visible[store.SemanticKeyOf(h.Meta.Kind, h.Meta.Ref)]
		if t == nil {
			continue
		}
		pr := Prepare(t)
		if pr.Built.Skipped || pr.Built.TextHash != h.Meta.TextHash {
			continue // 内容在嵌入之后又变了：向量已过期，丢弃（后台下一轮会重嵌）
		}
		ch, ok := pr.Chunk(h.Seq)
		if !ok {
			continue
		}
		seq := t.Seq
		if t.Kind == store.SearchKindChat {
			seq = pr.MessageSeq(ch)
		}
		res.Hits = append(res.Hits, QueryHit{
			SearchHit: store.SearchHit{
				Kind: t.Kind, Ref: t.Ref, Title: t.DisplayTitle, Snippet: pr.Snippet(ch, snippetRunes),
				WorkflowID: t.WorkflowID, ProjectID: t.ProjectID, ConversationID: t.ConversationID,
				Seq: seq, Path: t.Path, Status: t.Status, Sub: t.Sub, Archived: t.Archived, UpdatedAt: t.UpdatedAt,
			},
			Score: h.Score,
		})
		if len(res.Hits) >= limit {
			break
		}
	}
	res.Covered, res.Total = c.coverage(ctx, ev, p, kinds)
	return res, nil
}

// queryVector 取查询向量：先查缓存；未命中才外发（受每分钟次数限制与每日预算约束）。
func (c *Controller) queryVector(ctx context.Context, ev *eval, q string) ([]float32, State, string) {
	key := ev.sig + "\x00" + q
	if v, ok := c.qCache.get(key); ok {
		return v, StateOK, ""
	}
	if !c.qLimiter.tryTake(1) {
		return nil, StateThrottled, "语义查询过于频繁，请稍后再试"
	}
	r, err := c.emb.Embed(ctx, []string{q})
	if err != nil {
		var ce *embedding.CallError
		switch {
		case errors.Is(err, embedding.ErrBudgetExceeded):
			return nil, StateBudget, "今日 token 额度已用完"
		case errors.Is(err, embedding.ErrKeyNotReady):
			return nil, StateNoKey, "API Key 不可用"
		case errors.As(err, &ce):
			return nil, StateDegraded, ce.Message
		default:
			c.logf("查询向量失败：%v", err)
			return nil, StateDegraded, "内部错误"
		}
	}
	// 调用期间用户改了模型 / 维度：这个向量属于别的签名，不能拿去和当前索引比
	if cur, err := c.st.GetEmbeddingConfig(ctx); err != nil || SigOf(cur) != ev.sig {
		return nil, StateDegraded, "嵌入设置刚被修改，请重试"
	}
	if len(r.Vectors) != 1 || len(r.Vectors[0]) != ev.cfg.Dimensions {
		return nil, StateDegraded, "服务返回的向量不可用"
	}
	c.qCache.put(key, r.Vectors[0])
	return r.Vectors[0], StateOK, ""
}

// ---- 内存索引的加载与释放 ----

// ensureIndex 返回当前签名的内存索引；没有就从库里分页读入（首次查询稍慢）。加载在一个脱离请求的上下文里做完，
// 请求方放弃了也不会白费，下一次查询直接用。
func (c *Controller) ensureIndex(ctx context.Context, sig string, dims int) (*Index, error) {
	c.dataMu.Lock()
	defer c.dataMu.Unlock()
	if c.ix != nil && c.ix.Sig() == sig && c.ix.Dims() == dims {
		c.touchIndexLocked()
		return c.ix, nil
	}
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), indexLoadTimeout)
	defer cancel()
	stats, err := c.st.SemanticStats(lctx, sig)
	if err != nil {
		return nil, err
	}
	if stats.Chunks > int64(c.o.MaxChunks) {
		return nil, errFull
	}
	ix := NewIndex(sig, dims)
	err = c.st.SemanticScan(lctx, sig, func(e model.EmbedEntry, chunks []model.EmbedChunk) error {
		vecs := make([]Vec, 0, len(chunks))
		for _, ch := range chunks {
			if ch.Dims != dims || len(ch.Vec) != dims {
				continue // 维度不符的残留块：忽略
			}
			vecs = append(vecs, Vec{Seq: ch.Seq, Scale: ch.Scale, Q: UnpackInt8(ch.Vec)})
		}
		return ix.Apply(metaOf(e), vecs)
	})
	if err != nil {
		return nil, err
	}
	c.ix = ix
	c.touchIndexLocked()
	return ix, nil
}

func (c *Controller) touchIndexLocked() {
	c.ixUsed = c.o.Now()
	if c.ixTimer == nil {
		c.ixTimer = time.AfterFunc(c.o.IdleRelease, c.idleCheck)
	}
}

// idleCheck 在索引空闲满 IdleRelease 之后释放它（内存回收；下次查询重新加载）。
func (c *Controller) idleCheck() {
	c.dataMu.Lock()
	defer c.dataMu.Unlock()
	if c.ix == nil {
		c.ixTimer = nil
		return
	}
	if idle := c.o.Now().Sub(c.ixUsed); idle < c.o.IdleRelease {
		c.ixTimer.Reset(c.o.IdleRelease - idle)
		return
	}
	c.releaseIndexLocked()
}

// IndexLoaded 报告内存索引是否在内存里，以及它的条目数 / 块数 / 向量字节数。
func (c *Controller) IndexLoaded() (loaded bool, entries, chunks int, bytes int64) {
	c.dataMu.Lock()
	ix := c.ix
	c.dataMu.Unlock()
	if ix == nil {
		return false, 0, 0, 0
	}
	e, ch := ix.Len()
	return true, e, ch, ix.Bytes()
}

// ---- 覆盖率 ----

// coverage 统计查询范围内「已追平」的条目比例（带 20 秒缓存，输入框里连续查询不会反复扫库）。
func (c *Controller) coverage(ctx context.Context, ev *eval, p QueryParams, kinds []string) (covered, total int) {
	key := fmt.Sprintf("%d|%s|%s|%s", p.ProjectID, p.WorkflowID, strings.Join(kinds, ","), ev.sig)
	c.covMu.Lock()
	if e, ok := c.cov[key]; ok && c.o.Now().Sub(e.at) < coverageCacheTTL {
		c.covMu.Unlock()
		return e.covered, e.total
	}
	c.covMu.Unlock()

	pids := ev.pids
	if p.ProjectID > 0 {
		pids = []uint{p.ProjectID}
	}
	elig, err := c.st.SemanticEligible(ctx, kinds, pids)
	if err != nil {
		return 0, 0
	}
	entries, err := c.st.SemanticEntries(ctx)
	if err != nil {
		return 0, 0
	}
	for kind, m := range elig {
		for ref, info := range m {
			total++
			if e, ok := entries[kind][ref]; ok {
				if up, _, _ := entryUpToDate(e, info, ev.sig); up {
					covered++
				}
			}
		}
	}
	c.covMu.Lock()
	if len(c.cov) >= maxCoverageEntries {
		c.cov = map[string]covEntry{}
	}
	c.cov[key] = covEntry{at: c.o.Now(), covered: covered, total: total}
	c.covMu.Unlock()
	return covered, total
}

func intersectKinds(want, allowed []string) []string {
	if len(want) == 0 {
		return append([]string(nil), allowed...)
	}
	ok := map[string]bool{}
	for _, k := range allowed {
		ok[k] = true
	}
	var out []string
	for _, k := range store.SearchKinds {
		for _, w := range want {
			if w == k && ok[k] {
				out = append(out, k)
				break
			}
		}
	}
	return out
}

func containsUint(s []uint, v uint) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
