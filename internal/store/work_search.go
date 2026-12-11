package store

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/search"
	"gorm.io/gorm"
)

// 任务页的服务端检索（#279，方案 Q160）。
//
// 任务页的搜索框原来是在已载入的清单里本地过滤：清单一次最多 500 条，已结束的只载入近 30 天，所以更早的任务搜不到。
// 搜索时任务页整页换成「检索结果视图」，搜的是这张任务板的全部任务，规则与全局搜索一致（多个词都包含、汉字相邻两字、英文整词 / 前缀）。
//
// 命中集 =「全文索引候选」∪「#编号精确命中」∪「模块路径含整串」∪「工作流名含整串」：后三项是本地过滤原来就能找到的东西，不能丢。
// 索引不可用（开关关 / 索引没在工作 / 还在回填 / 词太短 / 候选超过上限 / 一条都没命中）时，第一项换成「标题、标签、说明、进度、结论的整串子串」，
// 与旧的 GET /work-items?q= 同规则，所以检索永远有结果可给、不会因为索引而失败。
//
// 排序、状态数量与分页都在内存里做（命中集只取 id / 状态 / 类型 / 标题 / 更新时间这几列，上限由索引候选上限 5000 与任务总量决定），
// 只对当前这一页取完整任务；这样排序规则与数量口径只有一份实现，测试里可以拿暴力对照。

const (
	// WorkSearchDefaultLimit / WorkSearchMaxLimit 是检索结果一页的条数。
	WorkSearchDefaultLimit = 50
	WorkSearchMaxLimit     = 100

	// workSearchMaxQueryRunes：检索词最多取这么多个字符，多的截断。
	workSearchMaxQueryRunes = 100
	// workSearchSnippetWidth 是命中片段的宽度（字符数）。
	workSearchSnippetWidth = 120
)

// 命中片段来自任务的哪一栏（SnippetField 的取值）。标题命中不出片段：标题本来就显示着。
const (
	WorkSnippetDescription = "description"
	WorkSnippetProgress    = "progress"
	WorkSnippetConclusion  = "conclusion"
	WorkSnippetLabels      = "labels"
	WorkSnippetModule      = "module"
	WorkSnippetWorkflow    = "workflow"
)

// WorkSearchQuery 是任务页检索的请求。
type WorkSearchQuery struct {
	WorkflowID string   // 所在的任务板由它解析；空 = 全部任务板
	Q          string   // 检索词（必填）
	States     []string // 只要这些状态；空 = 全部
	Kinds      []string // 只要这些类型；空 = 全部
	Limit      int      // 一页多少条：默认 50，上限 100
	Offset     int      // 跳过前多少条
}

// WorkSearchHit 是一条命中：完整的任务，加上命中片段与命中方式。
type WorkSearchHit struct {
	Item model.WorkItem `json:"item"`
	// Snippet / SnippetField：第一个带命中词的栏里取出的片段，以及它来自哪一栏；只有标题命中时为空。
	Snippet      string `json:"snippet,omitempty"`
	SnippetField string `json:"snippet_field,omitempty"`
	// TitleMatch：标题就满足了全部检索词（或标题含整个检索词）。SeqMatch：检索词就是这条任务的编号（#12 / 12）。
	TitleMatch bool `json:"title_match,omitempty"`
	SeqMatch   bool `json:"seq_match,omitempty"`
}

// WorkSearchFacets 是检索结果的分面数量。States 的口径与任务页现有的状态按钮一致：受类型筛选影响、不受状态筛选影响，六个状态（含评审）都有（没有就是 0）。
type WorkSearchFacets struct {
	States map[string]int `json:"states"`
}

// WorkSearchResult 是一页检索结果。
type WorkSearchResult struct {
	Hits []WorkSearchHit `json:"hits"`
	// Total 是按状态 / 类型筛选之后的命中总数；ScopeTotal 是这张任务板（或全部任务板）一共有多少个任务。
	Total      int              `json:"total"`
	ScopeTotal int              `json:"scope_total"`
	Facets     WorkSearchFacets `json:"facets"`
	// Terms 是归一后的检索词（界面高亮用）。
	Terms []string `json:"terms"`
	// Search 说明这次是走索引（index）还是回退成整串子串（legacy），以及回退的原因。
	Search PageSearchInfo `json:"search"`
	// NextOffset 在还有更多命中时给出下一页的偏移，没有更多时省略。
	NextOffset *int `json:"next_offset,omitempty"`
}

// workSearchRow 是命中集里的一行（只取排序与计数要用的列）。
type workSearchRow struct {
	ID        uint
	Seq       int
	State     string
	Kind      string
	Title     string
	UpdatedAt time.Time

	rank     int
	titleHit bool
	seqHit   bool
}

// 排序档位：数字越小越靠前。
const (
	workRankSeq   = 0 // 检索词就是这条任务的编号
	workRankTitle = 1 // 标题就满足了检索词
	workRankOther = 2 // 其它栏（标签 / 说明 / 进度 / 结论 / 模块 / 工作流名）命中
)

// workItemLikeClause 返回「标题 / 标签 / 说明 / 进度 / 结论里含这段文字」的 SQL 条件（整串子串、不分大小写）。lowerQ 要已是小写。
// 旧的列表过滤（ListWorkItems 的 Query）与检索的回退共用它，规则只有一份。
func workItemLikeClause(lowerQ string) (string, []any) {
	like := "%" + escapeLike(lowerQ) + "%"
	return `(LOWER(title) LIKE ? ESCAPE '\' OR LOWER(labels) LIKE ? ESCAPE '\' OR LOWER(description) LIKE ? ESCAPE '\' OR LOWER(progress) LIKE ? ESCAPE '\' OR LOWER(conclusion) LIKE ? ESCAPE '\')`,
		[]any{like, like, like, like, like}
}

// parseWorkSeqRef 识别「#12」「12」这类按编号找任务的检索词：可选的 # 开头，加上 1～9 位数字（不是 0）。
func parseWorkSeqRef(text string) (int, bool) {
	t := strings.TrimPrefix(strings.TrimSpace(text), "#")
	if t == "" || len(t) > 9 {
		return 0, false
	}
	for i := 0; i < len(t); i++ {
		if t[i] < '0' || t[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(t)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// workSearchFilter 把调用方传来的筛选值规整成集合。on 表示传了筛选；传了却一个都不认识 = 什么都不匹配（与 ListWorkItems 一致）。
func workSearchFilter(raw []string, norm func(string) string) (set map[string]bool, on bool) {
	if len(raw) == 0 {
		return nil, false
	}
	set = make(map[string]bool, len(raw))
	for _, v := range raw {
		if n := norm(v); n != "" {
			set[n] = true
		}
	}
	return set, true
}

// workModuleIDsMatching 返回路径里含这段文字（不分大小写的整串子串）的模块编号：搜「模块名」要能找到该模块（含它下面各功能）里的任务。
// boardKey 为空 = 全部任务板。
func (s *Store) workModuleIDsMatching(ctx context.Context, boardKey, lowerQ string) ([]uint, error) {
	var keys []string
	if boardKey != "" {
		keys = []string{boardKey}
	} else {
		if err := s.db.WithContext(ctx).Model(&model.WorkModule{}).Distinct().Pluck("board_key", &keys).Error; err != nil {
			return nil, err
		}
	}
	paths, err := s.workModulePaths(ctx, keys)
	if err != nil {
		return nil, err
	}
	var ids []uint
	for id, p := range paths {
		if strings.Contains(strings.ToLower(p), lowerQ) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}

// workSearchSnippet 在任务的各栏文字里挑第一个带命中词的栏取一段片段（栏的先后：说明、进度、结论、标签、模块、工作流名）。
// 哪一栏都没有命中词（只有标题命中）时返回空串。terms 要已是归一后的小写词。
func workSearchSnippet(it *model.WorkItem, terms []string) (field, snippet string) {
	cands := [...]struct{ field, text string }{
		{WorkSnippetDescription, it.Description},
		{WorkSnippetProgress, it.Progress},
		{WorkSnippetConclusion, it.Conclusion},
		{WorkSnippetLabels, strings.Join(it.Labels, " · ")},
		{WorkSnippetModule, it.ModulePath},
		{WorkSnippetWorkflow, it.WorkflowID},
	}
	for _, c := range cands {
		if search.HasTerm(c.text, terms) {
			return c.field, search.Snippet(c.text, terms, workSearchSnippetWidth)
		}
	}
	return "", ""
}

// SearchWorkItems 在任务板的全部任务里检索（见文件头说明）。检索词为空报「请输入检索词」。
func (s *Store) SearchWorkItems(ctx context.Context, q WorkSearchQuery) (*WorkSearchResult, error) {
	text := strings.TrimSpace(q.Q)
	if text == "" {
		return nil, NewInvalidInputError("请输入检索词")
	}
	if utf8.RuneCountInString(text) > workSearchMaxQueryRunes {
		text = string([]rune(text)[:workSearchMaxQueryRunes])
	}
	limit := q.Limit
	switch {
	case limit <= 0:
		limit = WorkSearchDefaultLimit
	case limit > WorkSearchMaxLimit:
		limit = WorkSearchMaxLimit
	}
	offset := max(q.Offset, 0)

	// 范围：与 ListWorkItems 一致，按工作流所在的任务板取（同一个项目的工作流共用一张板）。
	cq := SearchCandidateQuery{Q: text, Kind: SearchKindTask}
	boardKey := ""
	if wf := strings.TrimSpace(q.WorkflowID); wf != "" {
		bk, err := boardKeyOn(ctx, s.db, wf)
		if err != nil {
			return nil, err
		}
		boardKey = bk
		if pid, wfid, ok := ParseBoardKey(bk); ok {
			if pid != 0 {
				cq.ProjectID = pid
			} else {
				cq.WorkflowID = wfid
			}
		}
	}
	scope := func() *gorm.DB {
		d := s.db.WithContext(ctx).Model(&model.WorkItem{})
		if boardKey != "" {
			d = d.Where("board_key = ?", boardKey)
		}
		return d
	}
	var scopeTotal int64
	if err := scope().Count(&scopeTotal).Error; err != nil {
		return nil, err
	}

	// 命中集：索引候选（或回退的整串子串）∪ 编号 ∪ 模块路径 ∪ 工作流名。
	lowerText := strings.ToLower(text)
	cs := s.SearchCandidates(ctx, cq)
	var (
		terms []string
		parts []string
		args  []any
	)
	if cs.UseIndex() {
		ids := make([]uint, 0, len(cs.Refs))
		for _, ref := range cs.Refs {
			if n, err := strconv.ParseUint(ref, 10, 64); err == nil {
				ids = append(ids, uint(n))
			}
		}
		parts, args = append(parts, "id IN ?"), append(args, ids)
		terms = cs.Terms
	} else {
		clause, a := workItemLikeClause(lowerText)
		parts, args = append(parts, clause), append(args, a...)
		terms = []string{search.Fold(text)}
	}
	seqN, seqOK := parseWorkSeqRef(text)
	if seqOK {
		parts, args = append(parts, "seq = ?"), append(args, seqN)
	}
	parts, args = append(parts, `LOWER(workflow_id) LIKE ? ESCAPE '\'`), append(args, "%"+escapeLike(lowerText)+"%")
	mods, err := s.workModuleIDsMatching(ctx, boardKey, lowerText)
	if err != nil {
		return nil, err
	}
	if len(mods) > 0 {
		parts, args = append(parts, "module_id IN ?"), append(args, mods)
	}
	var rows []workSearchRow
	if err := scope().Select("id", "seq", "state", "kind", "title", "updated_at").
		Where("("+strings.Join(parts, " OR ")+")", args...).Scan(&rows).Error; err != nil {
		return nil, err
	}

	// 排序档位、状态数量、筛选：都在内存里做。
	stateSet, stateOn := workSearchFilter(q.States, model.NormalizeWorkState)
	kindSet, kindOn := workSearchFilter(q.Kinds, model.NormalizeWorkKind)
	counts := make(map[string]int, len(model.WorkStates))
	for _, st := range model.WorkStates {
		counts[st] = 0
	}
	kept := make([]workSearchRow, 0, len(rows))
	for _, r := range rows {
		if kindOn && !kindSet[r.Kind] {
			continue
		}
		counts[r.State]++
		if stateOn && !stateSet[r.State] {
			continue
		}
		r.seqHit = seqOK && r.Seq == seqN
		r.titleHit = cs.TitleRefs[strconv.FormatUint(uint64(r.ID), 10)] || strings.Contains(strings.ToLower(r.Title), lowerText)
		switch {
		case r.seqHit:
			r.rank = workRankSeq
		case r.titleHit:
			r.rank = workRankTitle
		default:
			r.rank = workRankOther
		}
		kept = append(kept, r)
	}
	sort.Slice(kept, func(i, j int) bool {
		a, b := kept[i], kept[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		return a.ID > b.ID
	})

	total := len(kept)
	start := min(offset, total)
	end := min(start+limit, total)
	page := kept[start:end]
	if terms == nil {
		terms = []string{}
	}
	res := &WorkSearchResult{
		Hits: []WorkSearchHit{}, Total: total, ScopeTotal: int(scopeTotal),
		Facets: WorkSearchFacets{States: counts}, Terms: terms, Search: cs.PageSearchInfo,
	}
	if end < total {
		next := end
		res.NextOffset = &next
	}
	if len(page) == 0 {
		return res, nil
	}

	// 只对这一页取完整任务（补齐子任务进度、父任务、模块路径），再按页内顺序排好。
	ids := make([]uint, len(page))
	for i, r := range page {
		ids[i] = r.ID
	}
	var items []model.WorkItem
	if err := s.db.WithContext(ctx).Where("id IN ?", ids).Find(&items).Error; err != nil {
		return nil, err
	}
	if err := s.annotateWorkItems(ctx, items); err != nil {
		return nil, err
	}
	byID := make(map[uint]*model.WorkItem, len(items))
	for i := range items {
		byID[items[i].ID] = &items[i]
	}
	snipTerms := append([]string{}, terms...)
	if f := search.Fold(text); f != "" {
		snipTerms = append(snipTerms, f)
	}
	for _, r := range page {
		it, ok := byID[r.ID]
		if !ok {
			continue // 两次查询之间刚被删掉：这一页少一条，下一次刷新就对了
		}
		hit := WorkSearchHit{Item: *it, TitleMatch: r.titleHit, SeqMatch: r.seqHit}
		hit.SnippetField, hit.Snippet = workSearchSnippet(it, snipTerms)
		res.Hits = append(res.Hits, hit)
	}
	return res, nil
}
