package store

import (
	"context"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/search"
)

const (
	searchDefaultLimit = 20
	searchMaxLimit     = 100
)

// searchScanBatch 是一次向 FTS5 要的候选数上限；searchScanCap 是一个层级里最多扫描的候选数（所有类型共用）：
// 宽泛查询（候选极多、校验后大半被范围 / 归档过滤掉）也有明确的代价上限，触顶时结果标记 Truncated。
// 声明成变量只是为了让测试能把它们调小。
var (
	searchScanBatch = 200
	searchScanCap   = 5000
)

// SearchQuery 是一次全文检索请求。ProjectID 与 WorkflowID 都为空表示全库（调用方必须自己确认调用者有全库权限）。
type SearchQuery struct {
	Q               string
	Kinds           []string // 空 = 全部类型
	ProjectID       uint     // 限定在一个项目内
	WorkflowID      string   // 限定在一个工作流内（与 ProjectID 互斥）
	IncludeArchived bool     // 含已归档的文档 / 会话 / 群聊
	Limit           int      // 默认 20，最多 100
	Cursor          string   // 上一页返回的 NextCursor
}

// SearchHit 是一条命中。字段按类型取用：文档带 Path，任务 / 确认项带 Seq（板内 / 工作流内序号），群消息带会话与会话内序号。
type SearchHit struct {
	Kind           string    `json:"kind"`
	Ref            string    `json:"ref"`
	Title          string    `json:"title"`
	Snippet        string    `json:"snippet,omitempty"`
	WorkflowID     string    `json:"workflow_id,omitempty"`
	ProjectID      uint      `json:"project_id,omitempty"`
	ConversationID string    `json:"conversation_id,omitempty"`
	Seq            int64     `json:"seq,omitempty"`
	Path           string    `json:"path,omitempty"`
	Status         string    `json:"status,omitempty"`
	Sub            string    `json:"sub,omitempty"`
	Actor          string    `json:"actor,omitempty"`
	Archived       bool      `json:"archived,omitempty"`
	TitleMatch     bool      `json:"title_match"`
	UpdatedAt      time.Time `json:"updated_at"`

	rowID int64
	tier  string
	// 校验时加载的最新原文：只在查询过程中给最终那一页生成片段用，交出去之前清掉。
	body     string
	srcTitle string
}

// SearchResult 是一页结果。
type SearchResult struct {
	Hits       []SearchHit `json:"hits"`
	NextCursor string      `json:"next_cursor,omitempty"`
	// Truncated：页没满、而且某个类型的扫描量触顶，结果可能不全；NextCursor 指向没扫完的位置，可以接着扫，也可以缩小范围或换更具体的词。
	Truncated bool `json:"truncated,omitempty"`
	// Building：还有类型没回填完，结果可能不完整。
	Building bool `json:"building,omitempty"`
	// TooShort：查询没有可走索引的内容（只剩单个汉字、纯标点……），没有执行。
	TooShort bool `json:"too_short,omitempty"`
	// Terms 是归一后的查询词，前端用来高亮。
	Terms []string `json:"terms,omitempty"`
}

// searchGate 判断全文索引现在能不能用。
func (s *Store) searchGate() error {
	e := s.search
	if e == nil {
		return &SearchUnavailableError{Reason: "unsupported", Detail: "引擎未初始化"}
	}
	if msg, _ := e.broken.Load().(string); msg != "" {
		return &SearchUnavailableError{Reason: "unsupported", Detail: msg}
	}
	if e.envOff.Load() {
		return &SearchUnavailableError{Reason: "env_off"}
	}
	if !e.enabled.Load() {
		return &SearchUnavailableError{Reason: "disabled"}
	}
	return nil
}

// ---- 范围 ----

// searchScopeSets 是一次查询解析好的可见范围：用于生成 FTS5 的 scope 限定，也用于命中交出去之前的归属校验。
type searchScopeSets struct {
	restrict  bool
	projectID uint
	// projects 只用于「若干项目之并」的范围（语义检索的外发核对，见 SemanticScopeUnion）；词法检索永远是 nil，行为不变。
	projects  map[uint]bool
	workflows map[string]bool
	groups    map[string]bool
}

func (sc *searchScopeSets) tokensFor(kind string) (tokens []string, visible bool) {
	if !sc.restrict {
		return nil, true
	}
	wfTokens := func() []string {
		out := make([]string, 0, len(sc.workflows))
		for wf := range sc.workflows {
			out = append(out, searchWorkflowToken(wf))
		}
		sort.Strings(out)
		return out
	}
	switch kind {
	case SearchKindDoc:
		if sc.projectID > 0 {
			tokens = []string{searchProjectToken(sc.projectID)}
		} else {
			tokens = wfTokens()
		}
	case SearchKindTask:
		tokens = wfTokens()
		if sc.projectID > 0 {
			tokens = append(tokens, searchProjectToken(sc.projectID))
		}
	case SearchKindConfirm, SearchKindSession, SearchKindMessage:
		tokens = wfTokens()
	case SearchKindChat:
		for g := range sc.groups {
			tokens = append(tokens, searchGroupToken(g))
		}
		sort.Strings(tokens)
	}
	return tokens, len(tokens) > 0
}

// allows 按行的真实归属再核一遍（词条是摘要，理论上可能碰撞；索引也可能落后于归属变更）。
func (sc *searchScopeSets) allows(r searchRow) bool {
	if !sc.restrict {
		return true
	}
	switch r.Kind {
	case SearchKindDoc:
		if sc.projectID > 0 {
			return r.ProjectID == sc.projectID
		}
		if sc.projects != nil {
			return sc.projects[r.ProjectID]
		}
		return sc.workflows[r.WorkflowID]
	case SearchKindTask:
		if sc.projectID > 0 && r.ProjectID == sc.projectID {
			return true
		}
		if r.ProjectID > 0 && sc.projects[r.ProjectID] {
			return true
		}
		return sc.workflows[r.WorkflowID]
	case SearchKindConfirm, SearchKindSession, SearchKindMessage:
		return sc.workflows[r.WorkflowID]
	case SearchKindChat:
		return sc.groups[r.ConversationID]
	}
	return false
}

func (s *Store) resolveSearchScope(ctx context.Context, q SearchQuery) (*searchScopeSets, error) {
	sc := &searchScopeSets{workflows: map[string]bool{}, groups: map[string]bool{}}
	switch {
	case q.ProjectID > 0 && q.WorkflowID != "":
		return nil, NewInvalidInputError("project_id 与 workflow_id 只能给一个")
	case q.ProjectID > 0:
		p, err := s.GetProject(ctx, q.ProjectID)
		if err != nil {
			return nil, err
		}
		wfIDs, err := s.ProjectWorkflowIDs(ctx, q.ProjectID)
		if err != nil {
			return nil, err
		}
		sc.restrict, sc.projectID = true, q.ProjectID
		for _, wf := range wfIDs {
			sc.workflows[wf] = true
		}
		groups, err := s.searchProjectGroupIDs(ctx, p, wfIDs)
		if err != nil {
			return nil, err
		}
		for _, g := range groups {
			sc.groups[g] = true
		}
	case q.WorkflowID != "":
		sc.restrict = true
		sc.workflows[q.WorkflowID] = true
		var groups []string
		if err := s.db.WithContext(ctx).Model(&model.ConversationMember{}).
			Where("member_kind = ? AND member_ref = ?", model.MemberKindWorkflow, q.WorkflowID).
			Distinct().Pluck("conversation_id", &groups).Error; err != nil {
			return nil, err
		}
		for _, g := range groups {
			sc.groups[g] = true
		}
	}
	return sc, nil
}

// searchProjectGroupIDs 与归档导出的群范围一致：绑定了本项目的群，加上范围内工作流做过成员的群（离开了也算）。
func (s *Store) searchProjectGroupIDs(ctx context.Context, p *model.Project, wfIDs []string) ([]string, error) {
	ids := map[string]bool{}
	var bound []string
	if err := s.db.WithContext(ctx).Model(&model.Conversation{}).
		Where("kind = ? AND project_id IN ?", model.ConversationKindGroup, []string{strconv.FormatUint(uint64(p.ID), 10), p.Slug}).
		Pluck("id", &bound).Error; err != nil {
		return nil, err
	}
	for _, id := range bound {
		ids[id] = true
	}
	for _, chunk := range archiveChunks(wfIDs) {
		var part []string
		if err := s.db.WithContext(ctx).Model(&model.ConversationMember{}).
			Where("member_kind = ? AND member_ref IN ?", model.MemberKindWorkflow, chunk).
			Distinct().Pluck("conversation_id", &part).Error; err != nil {
			return nil, err
		}
		for _, id := range part {
			ids[id] = true
		}
	}
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

// ---- 查询 ----

func normalizeSearchKinds(kinds []string) ([]string, error) {
	if len(kinds) == 0 {
		return SearchKinds, nil
	}
	want := map[string]bool{}
	for _, k := range kinds {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" {
			continue
		}
		if searchSourceOf(k) == nil {
			return nil, NewInvalidInputError("未知的检索类型：" + k)
		}
		want[k] = true
	}
	out := make([]string, 0, len(want))
	for _, k := range SearchKinds {
		if want[k] {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return SearchKinds, nil
	}
	return out, nil
}

func parseSearchCursor(c string) (tier string, before int64, ok bool) {
	c = strings.TrimSpace(c)
	if c == "" {
		return "t", math.MaxInt64, true
	}
	if len(c) < 3 || c[1] != ':' || (c[0] != 't' && c[0] != 'b') {
		return "", 0, false
	}
	n, err := strconv.ParseInt(c[2:], 10, 64)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return string(c[0]), n, true
}

// Search 执行一次全文检索：先把已知的脏行同步进索引（自己刚写完马上搜得到），再取 FTS5 候选、
// 回源重新加载并校验文本与归属，最后按「标题命中优先、再按新近」排序分页。
// 不能走索引的查询（只剩单个汉字等）返回 TooShort，调用方自行决定提示或回退。
func (s *Store) Search(ctx context.Context, q SearchQuery) (*SearchResult, error) {
	if err := s.searchGate(); err != nil {
		return nil, err
	}
	e := s.search
	plan := search.NewPlan(q.Q)
	res := &SearchResult{Terms: plan.Terms, Hits: []SearchHit{}}
	if !plan.Indexable {
		res.TooShort = true
		return res, nil
	}
	kinds, err := normalizeSearchKinds(q.Kinds)
	if err != nil {
		return nil, err
	}
	tier, before, ok := parseSearchCursor(q.Cursor)
	if !ok {
		return nil, NewInvalidInputError("无效的翻页游标")
	}
	limit := q.Limit
	switch {
	case limit <= 0:
		limit = searchDefaultLimit
	case limit > searchMaxLimit:
		limit = searchMaxLimit
	}
	scope, err := s.resolveSearchScope(ctx, q)
	if err != nil {
		return nil, err
	}

	// 读己之写：已知脏行必须在查询前进入索引。「整体对账」标记在小表上也一并处理；群消息只会新增，对账留给后台。
	var small, chat []string
	for _, k := range kinds {
		if k == SearchKindChat {
			chat = append(chat, k)
		} else {
			small = append(small, k)
		}
	}
	if len(small) > 0 {
		if err := e.drain(ctx, small, true, 0); err != nil {
			return nil, err
		}
	}
	if len(chat) > 0 {
		if err := e.drain(ctx, chat, false, 0); err != nil {
			return nil, err
		}
	}

	need := limit + 1
	var (
		hits       []SearchHit
		resume     int64 // 某个层级扫描量触顶时，继续扫描的起点（rowid 上界）
		resumeTier string
	)
	for _, t := range []string{"t", "b"} {
		if t == "b" && tier == "t" {
			before = math.MaxInt64 // 标题层取完，正文层从头开始
		} else if t == "t" && tier == "b" {
			continue // 游标已在正文层
		}
		got, rs, err := e.collect(ctx, plan, kinds, scope, t == "t", q.IncludeArchived, before, need-len(hits))
		if err != nil {
			return nil, err
		}
		for i := range got {
			got[i].tier = t
		}
		hits = append(hits, got...)
		if rs > 0 {
			// 这个层级没扫完：不能越过它去取下一层（会和之后续扫的结果重复），到此为止。
			resume, resumeTier = rs, t
			break
		}
		if len(hits) >= need {
			break
		}
	}
	cursorOf := func(h SearchHit) string { return h.tier + ":" + strconv.FormatInt(h.rowID, 10) }
	switch {
	case len(hits) > limit:
		hits = hits[:limit]
		res.NextCursor = cursorOf(hits[len(hits)-1])
	case resume > 0 && len(hits) == limit:
		// 满页，但扫描量触顶、没能确认后面还有没有：给出游标，让调用方可以试着往后翻。
		res.NextCursor = cursorOf(hits[len(hits)-1])
	case resume > 0:
		// 页没满、扫描量触顶：结果可能不全。游标指向没扫完的位置，可以接着扫。
		res.Truncated = true
		res.NextCursor = resumeTier + ":" + strconv.FormatInt(resume, 10)
	}
	if len(hits) > 0 {
		// 片段只给真正交出去的这一页生成（校验阶段多取的那几条用不着）
		for i := range hits {
			h := &hits[i]
			h.Snippet = search.Snippet(h.body, plan.Terms, search.DefaultSnippetWidth)
			if h.Snippet == "" {
				h.Snippet = search.Snippet(h.srcTitle, plan.Terms, search.DefaultSnippetWidth)
			}
			h.body, h.srcTitle = "", ""
		}
		res.Hits = hits
	}
	res.Building = s.searchBuilding(ctx)
	return res, nil
}

// searchBuilding 报告是否还有类型没回填完。
func (s *Store) searchBuilding(ctx context.Context) bool {
	e := s.search
	if e.rebuilding.Load() {
		return true
	}
	for _, k := range SearchKinds {
		if e.getState(ctx, searchStateReady+k) == "" {
			return true
		}
	}
	return false
}

// matchExpr 生成一个层级（标题层 / 正文层）的 FTS5 表达式：各类型按各自的主人范围 OR 在一起，
// 所有类型的候选因此落在同一条按 rowid 倒序的结果流里（调用方不用各类型分别扫描再合并）。
// 失败闭合：一个类型在这个范围里没有任何可见的主人（例如没有群）就不查它；一个类型都不剩就没有结果。
func (sc *searchScopeSets) matchExpr(plan search.Plan, kinds []string, titleOnly bool) (string, bool) {
	parts := make([]search.ScopePart, 0, len(kinds))
	for _, kind := range kinds {
		tokens, visible := sc.tokensFor(kind)
		if !visible {
			continue
		}
		parts = append(parts, search.ScopePart{KindToken: searchKindToken(kind), Restrict: sc.restrict, Owners: tokens})
	}
	if len(parts) == 0 {
		return "", false
	}
	// 所有类型都在查、而且都不限主人：不需要任何 scope 限定（最常见、也最便宜的情形）
	filter := sc.restrict || len(parts) < len(SearchKinds)
	return plan.MatchExprUnion(parts, filter, titleOnly)
}

// firstScanBatch 是第一批向 FTS5 要的候选数：只要一页（need 条）时没必要一上来就校验两百条；
// 命中率低时后面的批次逐次翻倍，直到 searchScanBatch。
func firstScanBatch(need int) int {
	n := need * 2
	if n < 24 {
		n = 24
	}
	if n > searchScanBatch {
		n = searchScanBatch
	}
	return n
}

// collect 取一个层级（标题层 / 正文层）的命中：所有类型共用一条 rowid 倒序的候选流，分批校验，凑够 need 条就停。
// 所有类型的 rowid 都按同一个时间尺度分配，所以这条流本身就是「越新越靠前」的合并顺序，不需要事后再合并。
// 返回的 resume 大于 0 表示扫描量触顶（没扫完）：此时返回的命中都在 resume 之上（含 resume 本身已扫过），
// 从 resume 往下继续（rowid < resume）既不会漏也不会重复。
func (e *searchEngine) collect(ctx context.Context, plan search.Plan, kinds []string, scope *searchScopeSets, titleOnly, includeArchived bool, before int64, need int) ([]SearchHit, int64, error) {
	if need <= 0 {
		return nil, 0, nil
	}
	expr, ok := scope.matchExpr(plan, kinds, titleOnly)
	if !ok {
		return nil, 0, nil
	}
	want := make(map[string]bool, len(kinds))
	for _, k := range kinds {
		want[k] = true
	}
	var out []SearchHit
	scanned := 0
	batch := firstScanBatch(need)
	for len(out) < need {
		var rowids []int64
		if err := e.s.db.WithContext(ctx).Raw(
			"SELECT rowid FROM "+search.FTSTable+" WHERE "+search.FTSTable+" MATCH ? AND rowid < ? ORDER BY rowid DESC LIMIT ?",
			expr, before, batch).Scan(&rowids).Error; err != nil {
			return nil, 0, err
		}
		if len(rowids) == 0 {
			return out, 0, nil
		}
		before = rowids[len(rowids)-1]
		scanned += len(rowids)
		hs, err := e.verifyBatch(ctx, plan, scope, want, titleOnly, includeArchived, rowids)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, hs...)
		if len(rowids) < batch { // 候选流到头了
			if len(out) > need {
				out = out[:need]
			}
			return out, 0, nil
		}
		if scanned >= searchScanCap && len(out) < need {
			return out, before, nil
		}
		batch = min(batch*2, searchScanBatch)
	}
	return out[:need], 0, nil
}

// searchRowKey 是「类型 + 主键」的复合键（不同类型的主键可能撞）。
func searchRowKey(kind, ref string) string { return kind + "\x00" + ref }

// verifyBatch 把一批候选 rowid（可能混着各个类型）变成命中：映射回源行（映射不到的是作废条目）、回源加载最新原文、
// 校验归属与文本、过滤已归档。索引只是提议，这里才是裁决（I1）。命中保持候选的顺序；片段由最终返回的那一页再生成（见 Search）。
func (e *searchEngine) verifyBatch(ctx context.Context, plan search.Plan, scope *searchScopeSets, want map[string]bool, titleOnly, includeArchived bool, rowids []int64) ([]SearchHit, error) {
	tier := verifyBody
	if titleOnly {
		tier = verifyTitle
	}
	return e.verifyBatchTier(ctx, plan, scope, want, tier, includeArchived, rowids)
}

// verifyTier 是校验时按哪一层的规则取舍：全文检索分「标题层」与「正文层」两条流分别展示（标题命中的在前），
// 页面搜索（search_candidates.go）只要「整条内容命中」的集合，不分层。
type verifyTier int

const (
	verifyTitle verifyTier = iota // 标题里就满足全部检索词
	verifyBody                    // 标题没有全部命中、但标题 + 正文合起来满足（标题层已经展示过的不再重复）
	verifyAny                     // 标题 + 正文合起来满足（不管标题是否已经全部命中）
)

// verifyBatchTier 是 verifyBatch 的本体：tier 决定「标题已全部命中」的行归哪一层。
func (e *searchEngine) verifyBatchTier(ctx context.Context, plan search.Plan, scope *searchScopeSets, want map[string]bool, tier verifyTier, includeArchived bool, rowids []int64) ([]SearchHit, error) {
	db := e.s.db.WithContext(ctx)
	var ents []model.SearchEntry
	if err := db.Where("fts_rowid IN ?", rowids).Find(&ents).Error; err != nil {
		return nil, err
	}
	if len(ents) == 0 {
		return nil, nil
	}
	byRow := make(map[int64]model.SearchEntry, len(ents))
	refsByKind := make(map[string][]string, len(SearchKinds))
	for _, en := range ents {
		if !want[en.Kind] {
			continue // 不在这次要查的类型里：表达式已经限定过，这是第二道防线
		}
		byRow[en.FTSRowID] = en
		refsByKind[en.Kind] = append(refsByKind[en.Kind], en.Ref)
	}
	live := make(map[string]searchRow, len(byRow))
	var chatRows []searchRow
	for _, kind := range SearchKinds { // 固定顺序，行为可复现
		refs := refsByKind[kind]
		if len(refs) == 0 {
			continue
		}
		src := searchSourceOf(kind)
		if src == nil {
			continue
		}
		rows, err := src.build(ctx, e.s.db, src, refs)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			live[searchRowKey(kind, r.Ref)] = r
		}
		if kind == SearchKindChat {
			chatRows = rows
		}
	}
	var convs map[string]model.Conversation
	if len(chatRows) > 0 {
		var err error
		if convs, err = e.loadConversations(ctx, chatRows); err != nil {
			return nil, err
		}
	}

	var hits []SearchHit
	for _, rid := range rowids {
		ent, ok := byRow[rid]
		if !ok {
			continue
		}
		row, ok := live[searchRowKey(ent.Kind, ent.Ref)]
		if !ok || !scope.allows(row) {
			continue
		}
		titleMatch := plan.MatchesAll(row.Title)
		switch tier {
		case verifyTitle:
			if !titleMatch {
				continue
			}
		case verifyBody:
			// 正文层：标题已经全部命中的在标题层展示过；其余必须在「现在的原文」里确实命中。
			if titleMatch || !plan.MatchesAll(row.Title+"\n"+row.Body) {
				continue
			}
		default: // verifyAny：标题全部命中，或标题 + 正文合起来命中
			if !titleMatch && !plan.MatchesAll(row.Title+"\n"+row.Body) {
				continue
			}
		}
		title, archived := row.DisplayTitle, row.Archived
		if ent.Kind == SearchKindChat {
			c, ok := convs[row.ConversationID]
			if !ok {
				continue // 找不到所属的群：无法校验可见性，按不可见处理
			}
			title, archived = c.Title, c.ArchivedAt != nil
		}
		if archived && !includeArchived {
			continue
		}
		hits = append(hits, SearchHit{
			Kind: row.Kind, Ref: row.Ref, Title: title,
			WorkflowID: row.WorkflowID, ProjectID: row.ProjectID, ConversationID: row.ConversationID,
			Seq: row.Seq, Path: row.Path, Status: row.Status, Sub: row.Sub, Actor: row.Actor,
			Archived: archived, TitleMatch: titleMatch, UpdatedAt: row.UpdatedAt,
			rowID: rid, body: row.Body, srcTitle: row.Title,
		})
	}
	return hits, nil
}

func (e *searchEngine) loadConversations(ctx context.Context, rows []searchRow) (map[string]model.Conversation, error) {
	seen := map[string]bool{}
	var ids []string
	for _, r := range rows {
		if r.ConversationID != "" && !seen[r.ConversationID] {
			seen[r.ConversationID] = true
			ids = append(ids, r.ConversationID)
		}
	}
	out := make(map[string]model.Conversation, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var convs []model.Conversation
	if err := e.s.db.WithContext(ctx).Select("id", "title", "archived_at").Where("id IN ?", ids).Find(&convs).Error; err != nil {
		return nil, err
	}
	for _, c := range convs {
		out[c.ID] = c
	}
	return out, nil
}
