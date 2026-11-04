package store

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/search"
)

// 页面搜索走全文索引的公共底座（#266 / 1c，Q156 = a）。
//
// 页面里原有的搜索（任务页的 q、文档、会话与群聊面板）各自用 LIKE 或内存打分。1c 的做法是让它们先问全文索引，
// 但不改页面自己的过滤、排序、分页和读行的方式：
//
//  1. SearchCandidates 返回一个范围内「命中检索词」的候选引用集（最多 searchCandidateCap 个）：
//     候选来自 FTS5，然后用和全局搜索同一套 verifyBatchTier 回源核对文本与归属——索引只是提议，不是真相（I1）；
//  2. 页面把候选集和自己的条件（状态、模块、分页……）求交，行仍然从源表读（id IN (SELECT value FROM json_each(?))）；
//  3. 不能走索引的情形一律回退页面原来的逻辑，并在响应里写明 mode=legacy 与 reason（见下面的 PageReason*）。
//
// 不变量：
//   - 索引故障不会让页面搜索失效：这里任何错误都变成 legacy + reason=error，调用方照常走原来的逻辑；
//   - 可见范围不变：范围只用来缩小候选；页面最终读行时仍带自己原有的范围条件，所以范围给宽了也不会多给；
//   - 只读索引与源表：没有新表 / 新列、不改写入路径、不外发。

// 页面搜索的两种模式。
const (
	PageSearchModeIndex  = "index"  // 这次搜索用了全文索引的候选集
	PageSearchModeLegacy = "legacy" // 回退到页面原来的逻辑
)

// 回退的原因（mode=legacy 时的 reason）：稳定代码，前端与 e2e 按它分支。
const (
	PageReasonSwitchOff = "switch_off"    // 设置里的「页面搜索走全文索引」关着
	PageReasonIndexOff  = "index_off"     // 全文索引没在工作（关闭、环境变量强制关闭、建不出来）
	PageReasonBuilding  = "building"      // 这一类内容还没回填完，或正在整体重建
	PageReasonTooShort  = "too_short"     // 检索词没有可走索引的内容（只剩单个汉字、纯标点……）
	PageReasonTooMany   = "too_many"      // 索引里的候选超过上限，求交的代价不值得
	PageReasonNoMatch   = "no_candidates" // 索引一条都没找到：规则有差别（子串 vs 整词）时，交给原来的逻辑再找一次
	PageReasonError     = "error"         // 查索引时出错（记日志，页面不受影响）
)

const pageSearchSettingKey = "search.page.index"

// searchCandidateCap 是一次页面搜索最多接受的索引候选数。超过就回退（too_many）：
// 候选集要整个带进页面查询里求交，太大时不如让原来的逻辑直接扫。声明成变量只是为了让测试能调小。
var searchCandidateCap = 5000

// PageSearchWired 是已经接入「走全文索引」的页面（设置页据此如实说明哪些页面受这个开关影响）。
// 每个阶段接入一个页面就在这里加一项：work_items = 任务页；docs = 文档；conversation = 会话与群聊的搜索面板。
var PageSearchWired = []string{"work_items"}

// PageSearchInfo 是页面响应里带的那一小段：{"mode":"index"} 或 {"mode":"legacy","reason":"too_short"}。
type PageSearchInfo struct {
	Mode   string `json:"mode"`
	Reason string `json:"reason,omitempty"`
}

// SearchCandidateQuery 是一次页面搜索向索引要候选集的请求。
type SearchCandidateQuery struct {
	Q    string
	Kind string // 一次只查一类内容：SearchKinds 之一
	// 范围：都不给 = 不限定（页面自己的条件决定最终能看到什么）；给了就把候选限定在这个项目 / 工作流名下。两者互斥。
	ProjectID       uint
	WorkflowID      string
	IncludeArchived bool // 含已归档的文档 / 会话 / 群聊；页面正在显示归档内容时才传
}

// CandidateSet 是一次候选集查询的结果。Mode 为 index 时 Refs 是候选引用（新近的在前，每个引用至多出现一次）；
// 否则 Refs 为空，页面走原来的逻辑，Reason 说明为什么。
type CandidateSet struct {
	PageSearchInfo
	Refs  []string
	Terms []string // 归一后的检索词（页面要高亮时用）
	// TitleRefs 是 Refs 里「全部检索词在标题里就满足」的那些引用（校验时顺带得出，页面排序「标题命中优先」用）；Mode 不是 index 时为空。
	TitleRefs map[string]bool
}

// UseIndex 报告页面这次是否该用候选集求交。
func (c *CandidateSet) UseIndex() bool { return c != nil && c.Mode == PageSearchModeIndex }

// PageSearchViaIndex 报告设置里「页面搜索走全文索引」是否打开（没设过 = 打开）。
func (s *Store) PageSearchViaIndex(ctx context.Context) bool {
	var rec model.SystemSetting
	if err := s.db.WithContext(ctx).Where("key = ?", pageSearchSettingKey).Limit(1).Find(&rec).Error; err != nil || rec.Key == "" {
		return true
	}
	switch strings.TrimSpace(rec.Value) {
	case "0", "false", "off":
		return false
	}
	return true
}

// SetPageSearchViaIndex 打开或关闭「页面搜索走全文索引」（持久化到设置，立即生效）。关掉后各页面立刻回退原来的搜索。
func (s *Store) SetPageSearchViaIndex(ctx context.Context, on bool) error {
	val := "0"
	if on {
		val = "1"
	}
	return s.db.WithContext(ctx).Save(&model.SystemSetting{Key: pageSearchSettingKey, Value: val}).Error
}

// SearchCandidates 向全文索引要一个范围内的候选引用集。它从不返回错误：不能用索引的情形都表现为 legacy + reason，
// 由页面走原来的逻辑（索引故障不会让页面搜索失效）。
//
// 流程：开关 → 索引是否在工作 → 检索词能否走索引 → 这一类是否回填完 → 解析范围 → 查询前先把已知脏行同步进索引（读己之写）
// → 取 FTS5 候选（超过上限就回退）→ 用校验器核对（文本与归属以「现在的原文」为准）→ 一条都没有也回退。
func (s *Store) SearchCandidates(ctx context.Context, q SearchCandidateQuery) *CandidateSet {
	fallback := func(reason string) *CandidateSet {
		return &CandidateSet{PageSearchInfo: PageSearchInfo{Mode: PageSearchModeLegacy, Reason: reason}}
	}
	failed := func(what string, err error) *CandidateSet {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			log.Printf("[search] 页面搜索（%s）%s失败，已回退原来的搜索: %v", q.Kind, what, err)
		}
		return fallback(PageReasonError)
	}
	if !s.PageSearchViaIndex(ctx) {
		return fallback(PageReasonSwitchOff)
	}
	if err := s.searchGate(); err != nil {
		return fallback(PageReasonIndexOff)
	}
	if searchSourceOf(q.Kind) == nil {
		return failed("检查类型", errors.New("未知的检索类型："+q.Kind))
	}
	plan := search.NewPlan(q.Q)
	if !plan.Indexable {
		return fallback(PageReasonTooShort)
	}
	e := s.search
	ready, err := e.kindReady(ctx, q.Kind)
	if err != nil {
		return failed("读回填状态", err)
	}
	if !ready || e.rebuilding.Load() {
		return fallback(PageReasonBuilding)
	}
	scope, err := s.resolveSearchScope(ctx, SearchQuery{ProjectID: q.ProjectID, WorkflowID: q.WorkflowID})
	if err != nil {
		return failed("解析范围", err)
	}
	// 读己之写：已知的脏行必须在取候选之前进入索引（和全局搜索一样；群消息只会新增，整体对账留给后台）。
	if err := e.drain(ctx, []string{q.Kind}, q.Kind != SearchKindChat, 0); err != nil {
		return failed("同步索引", err)
	}
	refs, titleRefs, reason, err := e.candidateRefs(ctx, plan, q.Kind, scope, q.IncludeArchived)
	if err != nil {
		return failed("取候选", err)
	}
	if reason != "" {
		return fallback(reason)
	}
	if len(refs) == 0 {
		return fallback(PageReasonNoMatch)
	}
	return &CandidateSet{PageSearchInfo: PageSearchInfo{Mode: PageSearchModeIndex}, Refs: refs, Terms: plan.Terms, TitleRefs: titleRefs}
}

// kindReady 报告这一类内容是否已经回填完（回填完成时写下的时间标记）。读库出错要报错，不能当成「没回填完」。
func (e *searchEngine) kindReady(ctx context.Context, kind string) (bool, error) {
	var st model.SearchState
	if err := e.s.db.WithContext(ctx).Where("key = ?", searchStateReady+kind).Limit(1).Find(&st).Error; err != nil {
		return false, err
	}
	return st.Value != "", nil
}

// candidateRefs 取一类内容在范围内的候选引用：先用 FTS5 取最多 searchCandidateCap+1 个 rowid（多出来的那一个只用来判断「超过上限」），
// 再分批回源核对；核对时顺带记下哪些候选「标题就满足全部检索词」（titleRefs，页面排序用）。
// 返回的 reason 非空表示该回退（目前只有 too_many）。
func (e *searchEngine) candidateRefs(ctx context.Context, plan search.Plan, kind string, scope *searchScopeSets, includeArchived bool) (refs []string, titleRefs map[string]bool, reason string, err error) {
	expr, ok := scope.matchExpr(plan, []string{kind}, false)
	if !ok {
		return nil, nil, "", nil // 范围里这一类没有任何可见的主人：没有候选
	}
	var rowids []int64
	if err := e.s.db.WithContext(ctx).Raw(
		"SELECT rowid FROM "+search.FTSTable+" WHERE "+search.FTSTable+" MATCH ? ORDER BY rowid DESC LIMIT ?",
		expr, searchCandidateCap+1).Scan(&rowids).Error; err != nil {
		return nil, nil, "", err
	}
	if len(rowids) > searchCandidateCap {
		return nil, nil, PageReasonTooMany, nil
	}
	want := map[string]bool{kind: true}
	refs = make([]string, 0, len(rowids))
	titleRefs = map[string]bool{}
	for start := 0; start < len(rowids); start += searchScanBatch {
		if err := ctx.Err(); err != nil {
			return nil, nil, "", err
		}
		end := min(start+searchScanBatch, len(rowids))
		hits, err := e.verifyBatchTier(ctx, plan, scope, want, verifyAny, includeArchived, rowids[start:end])
		if err != nil {
			return nil, nil, "", err
		}
		for _, h := range hits {
			refs = append(refs, h.Ref)
			if h.TitleMatch {
				titleRefs[h.Ref] = true
			}
		}
	}
	return refs, titleRefs, "", nil
}
