package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 任务页的服务端检索（#279）：搜的是这张任务板的全部任务；排序三档（编号 > 标题 > 其它）；状态数量不受状态筛选影响；
// 索引不可用时回退成与旧的 ListWorkItems 的 q 同规则的整串子串，永远有结果可给。

func (f *searchFix) setTask(id uint, cols map[string]any) {
	f.t.Helper()
	f.must(f.st.db.Model(&model.WorkItem{}).Where("id = ?", id).UpdateColumns(cols).Error)
}

func (f *searchFix) wsearch(q WorkSearchQuery) *WorkSearchResult {
	f.t.Helper()
	res, err := f.st.SearchWorkItems(f.ctx, q)
	if err != nil {
		f.t.Fatalf("SearchWorkItems(%+v): %v", q, err)
	}
	return res
}

func wsIDs(res *WorkSearchResult) []uint {
	out := make([]uint, 0, len(res.Hits))
	for _, h := range res.Hits {
		out = append(out, h.Item.ID)
	}
	return out
}

func sameIDList(got []uint, want ...uint) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func sortedUints(in []uint) []uint {
	out := append([]uint{}, in...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func sameUintSet(a, b []uint) bool { return sameIDList(sortedUints(a), sortedUints(b)...) }

// 语料：甲项目（两个工作流共用一张板）、乙项目、一个独立工作流。更新时间各不相同，排序可预期。
//
//	甲板：a1 标题命中「归档导出」/ a2 标题含 Archive（很久以前已完成）/ a3 说明里「归档」「导出」隔得很远 / a4 只有标签 /
//	      a5 进度命中 / a6 结论命中 / a7 归在模块「搜索与索引/全文索引」里、文字上与检索词无关 / a8 是 a1 的子任务
type wsCorpus struct {
	pa, pb                         model.Project
	a1, a2, a3, a4, a5, a6, a7, a8 model.WorkItem
	b1, s1                         model.WorkItem
	parentMod, childMod            model.WorkModule
	base                           time.Time
	boardA, boardB, boardSolo      string
}

func newWorkSearchCorpus(f *searchFix) *wsCorpus {
	c := &wsCorpus{base: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)}
	c.pa = f.project("proj-a", "wf-a1", "wf-a2")
	c.pb = f.project("proj-b", "wf-b1")
	c.boardA, c.boardB, c.boardSolo = ProjectBoardKey(c.pa.ID), ProjectBoardKey(c.pb.ID), WorkflowBoardKey("wf-solo")
	h := func(n int) time.Time { return c.base.Add(time.Duration(n) * time.Hour) }

	c.a1 = f.task("wf-a1", c.boardA, "归档导出方案", "增量打包 archive export 的做法")
	f.setTask(c.a1.ID, map[string]any{"state": "doing", "updated_at": h(10)})
	c.a2 = f.task("wf-a2", c.boardA, "导出 Archive 清理", "")
	f.setTask(c.a2.ID, map[string]any{"state": "done", "kind": "bug", "updated_at": c.base.Add(-40 * 24 * time.Hour)})
	c.a3 = f.task("wf-a1", c.boardA, "无关任务", "只在说明里提到归档，后面隔了很多很多字，最后才说到导出")
	f.setTask(c.a3.ID, map[string]any{"updated_at": h(9)})
	c.a4 = f.task("wf-a2", c.boardA, "只有标签命中", "")
	f.setTask(c.a4.ID, map[string]any{"labels": model.StringArray{"archive", "export"}, "state": "shelved", "kind": "ops", "updated_at": h(8)})
	c.a5 = f.task("wf-a1", c.boardA, "进度命中", "")
	f.setTask(c.a5.ID, map[string]any{"progress": "正在做归档导出的收尾", "state": "review", "updated_at": h(7)})
	c.a6 = f.task("wf-a2", c.boardA, "结论命中", "")
	f.setTask(c.a6.ID, map[string]any{"conclusion": "归档导出已完成并验证", "state": "done", "kind": "research", "updated_at": h(6)})

	c.parentMod = model.WorkModule{WorkflowID: "wf-a1", BoardKey: c.boardA, Name: "搜索与索引"}
	f.must(f.st.db.Create(&c.parentMod).Error)
	c.childMod = model.WorkModule{WorkflowID: "wf-a1", BoardKey: c.boardA, ParentID: &c.parentMod.ID, Name: "全文索引"}
	f.must(f.st.db.Create(&c.childMod).Error)
	c.a7 = f.task("wf-a1", c.boardA, "与词无关的任务X", "")
	f.setTask(c.a7.ID, map[string]any{"module_id": c.childMod.ID, "updated_at": h(5)})
	c.a8 = f.task("wf-a1", c.boardA, "子任务甲", "")
	f.setTask(c.a8.ID, map[string]any{"parent_id": c.a1.ID, "updated_at": h(4)})

	c.b1 = f.task("wf-b1", c.boardB, "归档导出方案乙项目", "archive 只属于乙")
	f.setTask(c.b1.ID, map[string]any{"updated_at": h(20)})
	c.s1 = f.task("wf-solo", c.boardSolo, "独立工作流的归档导出", "export 备份")
	f.setTask(c.s1.ID, map[string]any{"updated_at": h(30)})
	f.sync()
	return c
}

func TestSearchWorkItemsScopeRankingAndRecall(t *testing.T) {
	f := newSearchFix(t)
	c := newWorkSearchCorpus(f)
	seq3 := strconv.Itoa(c.a3.Seq)

	cases := []struct {
		name string
		q    string
		want []uint // 甲板，按展示顺序
	}{
		{"单个汉字词", "归档", []uint{c.a1.ID, c.a3.ID, c.a5.ID, c.a6.ID}},
		{"标题命中排在前面，其它按最近更新", "导出", []uint{c.a1.ID, c.a2.ID, c.a3.ID, c.a5.ID, c.a6.ID}},
		{"多个词不相邻也命中", "归档 导出", []uint{c.a1.ID, c.a3.ID, c.a5.ID, c.a6.ID}},
		{"相邻整串（说明里隔得很远的不算）", "归档导出", []uint{c.a1.ID, c.a5.ID, c.a6.ID}},
		{"英文整词，标题命中的旧任务排在新任务前", "archive", []uint{c.a2.ID, c.a1.ID, c.a4.ID}},
		{"英文前缀", "arch", []uint{c.a2.ID, c.a1.ID, c.a4.ID}},
		{"英文多词与大小写", "Archive EXPORT", []uint{c.a1.ID, c.a4.ID}},
		{"模块名（文字上与任务无关）", "全文索引", []uint{c.a7.ID}},
		{"上级模块名也能找到下级模块里的任务", "搜索与索引", []uint{c.a7.ID}},
		{"工作流名", "wf-a2", []uint{c.a4.ID, c.a6.ID, c.a2.ID}},
		{"按编号找（带 #）", "#" + seq3, []uint{c.a3.ID}},
		{"按编号找（纯数字）", seq3, []uint{c.a3.ID}},
		{"没有命中", "没有任何命中的词语", nil},
	}
	for _, wf := range []string{"wf-a1", "wf-a2"} { // 同一个项目的两个工作流看到同一张板
		for _, tc := range cases {
			res := f.wsearch(WorkSearchQuery{WorkflowID: wf, Q: tc.q})
			if got := wsIDs(res); !sameIDList(got, tc.want...) {
				t.Errorf("[%s] %s（%q）\n  实际 %v\n  期望 %v", wf, tc.name, tc.q, got, tc.want)
			}
			if res.Total != len(tc.want) {
				t.Errorf("[%s] %s：Total=%d，期望 %d", wf, tc.name, res.Total, len(tc.want))
			}
		}
	}

	// 其它板
	if got := wsIDs(f.wsearch(WorkSearchQuery{WorkflowID: "wf-b1", Q: "归档导出"})); !sameIDList(got, c.b1.ID) {
		t.Errorf("乙板只该有 b1，实际 %v", got)
	}
	if got := wsIDs(f.wsearch(WorkSearchQuery{WorkflowID: "wf-solo", Q: "归档导出"})); !sameIDList(got, c.s1.ID) {
		t.Errorf("独立板只该有 s1，实际 %v", got)
	}
	// 全部任务板：标题命中的按最近更新在前（s1 > b1 > a1），其余随后
	if got := wsIDs(f.wsearch(WorkSearchQuery{Q: "归档导出"})); !sameIDList(got, c.s1.ID, c.b1.ID, c.a1.ID, c.a5.ID, c.a6.ID) {
		t.Errorf("全部任务板的排序不对: %v", got)
	}
	// 一个不存在的工作流：没有任务，不报错
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-nobody", Q: "归档导出"}); len(res.Hits) != 0 || res.ScopeTotal != 0 {
		t.Errorf("不存在的工作流应是空结果: %+v", res)
	}

	// 命中方式标记与任务板总数
	res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: "#" + seq3})
	if len(res.Hits) != 1 || !res.Hits[0].SeqMatch {
		t.Fatalf("编号命中应带 seq_match: %+v", res.Hits)
	}
	res = f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: "导出"})
	wantTitle := map[uint]bool{c.a1.ID: true, c.a2.ID: true}
	for _, h := range res.Hits {
		if h.TitleMatch != wantTitle[h.Item.ID] || h.SeqMatch {
			t.Errorf("任务 %d 的 title_match=%v seq_match=%v，期望 title_match=%v", h.Item.ID, h.TitleMatch, h.SeqMatch, wantTitle[h.Item.ID])
		}
	}
	var inBoard, inAll int64
	f.must(f.st.db.Model(&model.WorkItem{}).Where("board_key = ?", c.boardA).Count(&inBoard).Error)
	f.must(f.st.db.Model(&model.WorkItem{}).Count(&inAll).Error)
	if int64(res.ScopeTotal) != inBoard || inBoard != 8 {
		t.Errorf("甲板的任务总数应是 8，ScopeTotal=%d 库里 %d", res.ScopeTotal, inBoard)
	}
	if all := f.wsearch(WorkSearchQuery{Q: "归档导出"}); int64(all.ScopeTotal) != inAll || inAll != 10 {
		t.Errorf("全部任务板的任务总数应是 10，ScopeTotal=%d 库里 %d", all.ScopeTotal, inAll)
	}
}

func TestSearchWorkItemsFacetsAndFilters(t *testing.T) {
	f := newSearchFix(t)
	c := newWorkSearchCorpus(f)
	// 「导出」在甲板命中 a1(doing,feature) a2(done,bug) a3(todo,feature) a5(review,feature) a6(done,research)
	base := WorkSearchQuery{WorkflowID: "wf-a1", Q: "导出"}
	wantFacets := func(res *WorkSearchResult, todo, doing, review, done, shelved int) {
		t.Helper()
		// 评审（user_review，#325）与已废弃（abandoned，#424）：这组数据里没有这两种任务，所以恒为 0，但键必须在
		want := map[string]int{"todo": todo, "user_review": 0, "doing": doing, "review": review, "done": done, "shelved": shelved, "abandoned": 0}
		if len(res.Facets.States) != 7 {
			t.Errorf("七个状态都要有（没有就是 0）: %v", res.Facets.States)
		}
		for st, n := range want {
			if res.Facets.States[st] != n {
				t.Errorf("状态 %s 的数量 = %d，期望 %d（全部 %v）", st, res.Facets.States[st], n, res.Facets.States)
			}
		}
	}

	res := f.wsearch(base)
	wantFacets(res, 1, 1, 1, 2, 0)
	if res.Total != 5 {
		t.Errorf("没有筛选时 Total=%d，期望 5", res.Total)
	}

	// 状态筛选只缩小结果，不改变状态数量（与任务页的状态按钮同口径）
	q := base
	q.States = []string{"done"}
	res = f.wsearch(q)
	if got := wsIDs(res); !sameIDList(got, c.a2.ID, c.a6.ID) || res.Total != 2 {
		t.Errorf("只要已完成: %v total=%d", got, res.Total)
	}
	wantFacets(res, 1, 1, 1, 2, 0)
	q.States = []string{"todo", "doing"}
	res = f.wsearch(q)
	if got := wsIDs(res); !sameIDList(got, c.a1.ID, c.a3.ID) || res.Total != 2 {
		t.Errorf("只要待办与进行中: %v total=%d", got, res.Total)
	}
	wantFacets(res, 1, 1, 1, 2, 0)

	// 类型筛选既缩小结果，也改变状态数量
	q = base
	q.Kinds = []string{"bug"}
	res = f.wsearch(q)
	if got := wsIDs(res); !sameIDList(got, c.a2.ID) || res.Total != 1 {
		t.Errorf("只要缺陷: %v total=%d", got, res.Total)
	}
	wantFacets(res, 0, 0, 0, 1, 0)
	q.Kinds = []string{"bug", "research"}
	res = f.wsearch(q)
	wantFacets(res, 0, 0, 0, 2, 0)
	q.States = []string{"review"} // 类型 × 状态：没有交集
	if res = f.wsearch(q); len(res.Hits) != 0 || res.Total != 0 {
		t.Errorf("缺陷 / 研究 × 验证中应为空: %+v", res.Hits)
	}
	wantFacets(res, 0, 0, 0, 2, 0)

	// 写得不规范：大小写、空白、状态别名都被规整；一个都不认识 = 什么都不匹配（与 ListWorkItems 一致）
	q = base
	q.States = []string{" DONE ", "Todo"}
	if got := wsIDs(f.wsearch(q)); !sameUintSet(got, []uint{c.a2.ID, c.a6.ID, c.a3.ID}) {
		t.Errorf("状态写法应被规整: %v", got)
	}
	q.States = []string{"nope"}
	res = f.wsearch(q)
	if len(res.Hits) != 0 || res.Total != 0 {
		t.Errorf("不认识的状态应什么都不匹配: %+v", res.Hits)
	}
	wantFacets(res, 1, 1, 1, 2, 0) // 数量仍是未按状态筛选的口径
	q = base
	q.Kinds = []string{"nope"}
	res = f.wsearch(q)
	if len(res.Hits) != 0 || res.Total != 0 {
		t.Errorf("不认识的类型应什么都不匹配: %+v", res.Hits)
	}
	wantFacets(res, 0, 0, 0, 0, 0)
}

func TestSearchWorkItemsPaginationIsStable(t *testing.T) {
	f := newSearchFix(t)
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	var all []uint
	for i := 0; i < 130; i++ {
		w := f.task("wf-page", WorkflowBoardKey("wf-page"), fmt.Sprintf("分页样例 第%03d条", i), "")
		f.setTask(w.ID, map[string]any{"updated_at": base.Add(time.Duration(i) * time.Minute)})
		all = append(all, w.ID)
	}
	f.sync()
	// 标题都命中：按最近更新倒序
	want := make([]uint, len(all))
	for i, id := range all {
		want[len(all)-1-i] = id
	}

	var got []uint
	offset := 0
	for page := 0; page < 10; page++ {
		res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-page", Q: "分页样例", Limit: 50, Offset: offset})
		if res.Total != 130 {
			t.Fatalf("第 %d 页 Total=%d，期望 130", page, res.Total)
		}
		got = append(got, wsIDs(res)...)
		if res.NextOffset == nil {
			if len(got) != 130 {
				t.Fatalf("没有下一页时应已翻完 130 条，实际 %d", len(got))
			}
			break
		}
		if *res.NextOffset != offset+len(res.Hits) {
			t.Fatalf("NextOffset=%d，期望 %d", *res.NextOffset, offset+len(res.Hits))
		}
		offset = *res.NextOffset
	}
	if !sameIDList(got, want...) {
		t.Errorf("分页拼起来应与整体排序一致、不重不漏\n  实际前 5 个 %v\n  期望前 5 个 %v", got[:5], want[:5])
	}

	// 一页的条数：缺省 50，上限 100；偏移越界给空页且没有下一页；负偏移当 0
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-page", Q: "分页样例"}); len(res.Hits) != 50 || res.NextOffset == nil || *res.NextOffset != 50 {
		t.Errorf("缺省一页 50 条: %d next=%v", len(res.Hits), res.NextOffset)
	}
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-page", Q: "分页样例", Limit: 500}); len(res.Hits) != 100 {
		t.Errorf("上限 100 条: %d", len(res.Hits))
	}
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-page", Q: "分页样例", Limit: 1}); len(res.Hits) != 1 || res.NextOffset == nil || *res.NextOffset != 1 {
		t.Errorf("一页 1 条: %d next=%v", len(res.Hits), res.NextOffset)
	}
	res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-page", Q: "分页样例", Offset: 130})
	if len(res.Hits) != 0 || res.NextOffset != nil || res.Total != 130 {
		t.Errorf("偏移刚好越界应是空页: %d next=%v total=%d", len(res.Hits), res.NextOffset, res.Total)
	}
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-page", Q: "分页样例", Offset: 100000}); len(res.Hits) != 0 || res.NextOffset != nil {
		t.Errorf("偏移远超总数应是空页: %d", len(res.Hits))
	}
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-page", Q: "分页样例", Offset: -5, Limit: 3}); !sameIDList(wsIDs(res), want[:3]...) {
		t.Errorf("负偏移应当 0: %v", wsIDs(res))
	}
	// 最后一页恰好取完：没有下一页
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-page", Q: "分页样例", Offset: 100, Limit: 30}); len(res.Hits) != 30 || res.NextOffset != nil {
		t.Errorf("恰好取完应没有下一页: %d next=%v", len(res.Hits), res.NextOffset)
	}
}

func TestSearchWorkItemsFallbacksMatchTheOldSubstringRule(t *testing.T) {
	f := newSearchFix(t)
	c := newWorkSearchCorpus(f)
	deploy := f.task("wf-a1", c.boardA, "deploy 流程梳理", "")
	f.sync()

	oldIDs := func(wf, q string) []uint {
		t.Helper()
		items, err := f.st.ListWorkItems(f.ctx, WorkItemFilter{WorkflowID: wf, Query: q, Limit: 1000})
		f.must(err)
		out := make([]uint, 0, len(items))
		for _, it := range items {
			out = append(out, it.ID)
		}
		return out
	}
	// 这些检索词不会被模块 / 工作流 / 编号并入，所以回退结果必须与旧的列表过滤完全一致
	queries := []string{"归档", "导出", "归档导出", "archive", "arch", "ploy", "归档 导出", "Archive EXPORT", "收尾", "不存在"}

	// 回退的每一种原因：结果集一致，原因如实写明
	reasons := []struct {
		name   string
		reason string
		setup  func()
		undo   func()
	}{
		{"页面开关关闭", "switch_off",
			func() { f.must(f.st.SetPageSearchViaIndex(f.ctx, false)) },
			func() { f.must(f.st.SetPageSearchViaIndex(f.ctx, true)) }},
		{"全文索引整体关闭", "index_off",
			func() { f.must(f.st.SetSearchIndexEnabled(f.ctx, false)) },
			func() { f.must(f.st.SetSearchIndexEnabled(f.ctx, true)); f.sync() }},
		{"任务类还没回填完", "building",
			func() {
				f.must(f.st.db.Exec("DELETE FROM search_states WHERE key = ?", searchStateReady+SearchKindTask).Error)
			},
			func() { f.sync() }},
	}
	for _, rs := range reasons {
		rs.setup()
		for _, q := range queries {
			res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: q})
			if res.Search.Mode != "legacy" || res.Search.Reason != rs.reason {
				t.Errorf("[%s] %q 应回退 %s，实际 %+v", rs.name, q, rs.reason, res.Search)
			}
			if got, want := wsIDs(res), oldIDs("wf-a1", q); !sameUintSet(got, want) {
				t.Errorf("[%s] %q 回退结果与旧规则不一致\n  实际 %v\n  旧规则 %v", rs.name, q, sortedUints(got), sortedUints(want))
			}
			if len(res.Terms) != 1 || res.Terms[0] != strings.ToLower(strings.TrimSpace(q)) {
				t.Errorf("[%s] %q 回退时 Terms 应是整个检索词（高亮用）: %v", rs.name, q, res.Terms)
			}
		}
		rs.undo()
	}

	// 词太短（单个汉字）：回退，且就是旧规则
	res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: "归"})
	if res.Search.Mode != "legacy" || res.Search.Reason != "too_short" || !sameUintSet(wsIDs(res), oldIDs("wf-a1", "归")) || len(res.Hits) == 0 {
		t.Errorf("单个汉字应回退 too_short 且与旧规则一致: %+v %v", res.Search, wsIDs(res))
	}

	// 索引一条都没命中：回退整串子串，所以 ploy 仍能找到 deploy（索引里英文要整词或 ≥3 字符前缀）
	res = f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: "ploy"})
	if res.Search.Mode != "legacy" || res.Search.Reason != "no_candidates" || !sameIDList(wsIDs(res), deploy.ID) {
		t.Errorf("ploy 应回退 no_candidates 并找到 deploy: %+v %v", res.Search, wsIDs(res))
	}

	// 候选超过上限：回退，结果集不变
	old := searchCandidateCap
	searchCandidateCap = 2
	t.Cleanup(func() { searchCandidateCap = old })
	res = f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: "归档"})
	if res.Search.Mode != "legacy" || res.Search.Reason != "too_many" || !sameUintSet(wsIDs(res), oldIDs("wf-a1", "归档")) {
		t.Errorf("候选超过上限应回退 too_many 且结果不变: %+v %v", res.Search, wsIDs(res))
	}
	searchCandidateCap = old

	// 走索引：多个词不相邻能找到，旧规则（整串子串）找不到——这是迁移的收益，也是规则变化的地方
	res = f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: "归档 导出"})
	if res.Search.Mode != "index" || res.Search.Reason != "" {
		t.Fatalf("基线应走索引: %+v", res.Search)
	}
	if !sameUintSet(wsIDs(res), []uint{c.a1.ID, c.a3.ID, c.a5.ID, c.a6.ID}) || sameUintSet(wsIDs(res), oldIDs("wf-a1", "归档 导出")) {
		t.Errorf("索引应比旧规则多找到说明里隔得远的 a3: 索引 %v 旧规则 %v", wsIDs(res), oldIDs("wf-a1", "归档 导出"))
	}
}

func TestSearchWorkItemsEscapesLikeWildcardsInFallback(t *testing.T) {
	f := newSearchFix(t)
	a := f.task("wf-a", "w:wf-a", "进度100%完成", "")
	f.task("wf-a", "w:wf-a", "进度1000完成", "")
	f.task("wf-a", "w:wf-a", "下划线_样例", "")
	f.task("wf-a", "w:wf-a", "下划线X样例", "")
	f.sync()
	f.must(f.st.SetPageSearchViaIndex(f.ctx, false)) // 回退路径才有 LIKE
	if got := wsIDs(f.wsearch(WorkSearchQuery{WorkflowID: "wf-a", Q: "100%"})); !sameIDList(got, a.ID) {
		t.Errorf("百分号应按字面匹配，不是通配符: %v", got)
	}
	res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-a", Q: "线_样"})
	if len(res.Hits) != 1 || res.Hits[0].Item.Title != "下划线_样例" {
		t.Errorf("_ 应按字面匹配，不是通配符: %v", wsIDs(res))
	}
}

func TestSearchWorkItemsSnippets(t *testing.T) {
	f := newSearchFix(t)
	c := newWorkSearchCorpus(f)
	pri := f.task("wf-a1", c.boardA, "优先级样例", "说明里有优先级测试词")
	f.setTask(pri.ID, map[string]any{"progress": "进度里也有优先级测试词", "conclusion": "结论里也有优先级测试词"})
	long := f.task("wf-a1", c.boardA, "长文本样例", strings.Repeat("前面很长的无关内容。", 30)+"这里出现了长片段关键词。"+strings.Repeat("后面很长的无关内容。", 30))
	f.sync()

	find := func(res *WorkSearchResult, id uint) WorkSearchHit {
		t.Helper()
		for _, h := range res.Hits {
			if h.Item.ID == id {
				return h
			}
		}
		t.Fatalf("结果里没有任务 %d: %v", id, wsIDs(res))
		return WorkSearchHit{}
	}
	cases := []struct {
		name      string
		q         string
		id        uint
		wantField string
		wantIn    string // 片段里必须出现的文字；空 = 不应有片段
	}{
		{"说明", "archive", c.a1.ID, WorkSnippetDescription, "archive"},
		{"只有标题命中：不出片段", "archive", c.a2.ID, "", ""},
		{"进度", "收尾", c.a5.ID, WorkSnippetProgress, "收尾"},
		{"结论", "验证", c.a6.ID, WorkSnippetConclusion, "验证"},
		{"标签", "export", c.a4.ID, WorkSnippetLabels, "export"},
		{"模块", "全文索引", c.a7.ID, WorkSnippetModule, "全文索引"},
		{"工作流名", "wf-a2", c.a2.ID, WorkSnippetWorkflow, "wf-a2"},
		{"说明优先于进度与结论", "优先级测试词", pri.ID, WorkSnippetDescription, "优先级测试词"},
		{"长文本取命中附近", "长片段关键词", long.ID, WorkSnippetDescription, "长片段关键词"},
	}
	for _, tc := range cases {
		res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: tc.q})
		h := find(res, tc.id)
		if h.SnippetField != tc.wantField {
			t.Errorf("%s：片段来自 %q，期望 %q", tc.name, h.SnippetField, tc.wantField)
		}
		if tc.wantIn == "" {
			if h.Snippet != "" {
				t.Errorf("%s：不该有片段，实际 %q", tc.name, h.Snippet)
			}
			continue
		}
		if !strings.Contains(strings.ToLower(h.Snippet), tc.wantIn) {
			t.Errorf("%s：片段应含 %q，实际 %q", tc.name, tc.wantIn, h.Snippet)
		}
		// 片段宽度是产品定下的数（约 120 个字符，两端的省略号另算）：用字面量而不是常量比，常量被改坏时测试才会失败
		n := utf8.RuneCountInString(h.Snippet)
		if n > 122 {
			t.Errorf("%s：片段 %d 个字符，超过 120 个字符的宽度", tc.name, n)
		}
		if tc.id == long.ID && n < 60 { // 长文本的片段应取满一个窗口，不是只剩几个字
			t.Errorf("%s：片段只有 %d 个字符，应接近 120: %q", tc.name, n, h.Snippet)
		}
	}
	// 长文本的片段两端带省略号（命中在中间）
	h := find(f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: "长片段关键词"}), long.ID)
	if !strings.HasPrefix(h.Snippet, "…") || !strings.HasSuffix(h.Snippet, "…") {
		t.Errorf("长文本片段两端应带省略号: %q", h.Snippet)
	}
	// 高亮用的词随结果返回
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: "Archive EXPORT"}); len(res.Terms) != 2 || res.Terms[0] != "archive" || res.Terms[1] != "export" {
		t.Errorf("Terms 应是归一后的检索词: %v", res.Terms)
	}
}

func TestSearchWorkItemsInputs(t *testing.T) {
	f := newSearchFix(t)
	newWorkSearchCorpus(f)
	for _, raw := range []string{"", "   ", "\t\n"} {
		_, err := f.st.SearchWorkItems(f.ctx, WorkSearchQuery{WorkflowID: "wf-a1", Q: raw})
		var ae *AppError
		if !errors.As(err, &ae) || ae.Kind != ErrInvalidInput || !strings.Contains(ae.Message, "检索词") {
			t.Errorf("空检索词 %q 应报 InvalidInput: %v", raw, err)
		}
	}
	// 超长检索词：截断到 100 个字符，不报错
	long := strings.Repeat("归档", 200)
	if res, err := f.st.SearchWorkItems(f.ctx, WorkSearchQuery{WorkflowID: "wf-a1", Q: long}); err != nil || res == nil || len(res.Hits) != 0 {
		t.Errorf("超长检索词应正常返回空结果: %v %+v", err, res)
	}
	// Terms 是实际用来检索与高亮的词；英文整词不会被拆开，所以能直接数出截断到了多少个字符
	for _, viaIndex := range []bool{true, false} {
		f.must(f.st.SetPageSearchViaIndex(f.ctx, viaIndex))
		wide, err := f.st.SearchWorkItems(f.ctx, WorkSearchQuery{WorkflowID: "wf-a1", Q: strings.Repeat("a", 150)})
		if err != nil || wide == nil {
			t.Fatalf("走索引=%v：超长检索词不该报错: %v", viaIndex, err)
		}
		if got := utf8.RuneCountInString(strings.Join(wide.Terms, "")); got != workSearchMaxQueryRunes {
			t.Errorf("走索引=%v：检索词应截断到 %d 个字符，Terms 里共 %d 个: %q", viaIndex, workSearchMaxQueryRunes, got, wide.Terms)
		}
	}
	f.must(f.st.SetPageSearchViaIndex(f.ctx, true))
	// 前后空白被去掉
	if got := wsIDs(f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: "  全文索引 \n"})); len(got) != 1 {
		t.Errorf("前后空白应被忽略: %v", got)
	}
	// 请求取消：报错而不是返回半截结果
	cctx, cancel := context.WithCancel(f.ctx)
	cancel()
	if _, err := f.st.SearchWorkItems(cctx, WorkSearchQuery{WorkflowID: "wf-a1", Q: "归档"}); err == nil {
		t.Error("已取消的请求应返回错误")
	}
}

func TestSearchWorkItemsReadYourWrites(t *testing.T) {
	f := newSearchFix(t)
	f.task("wf-a", "w:wf-a", "已有任务", "")
	f.sync()
	w := f.task("wf-a", "w:wf-a", "刚刚新建的独特词汇甲乙", "") // 没有 sync：直接搜
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-a", Q: "独特词汇甲乙"}); !sameIDList(wsIDs(res), w.ID) || res.Search.Mode != "index" {
		t.Fatalf("刚新建的任务应立刻能搜到（读己之写）: %v %+v", wsIDs(res), res.Search)
	}
	f.must(f.st.db.Model(&model.WorkItem{}).Where("id = ?", w.ID).Update("title", "改名之后的另一个词汇丙丁").Error)
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-a", Q: "另一个词汇丙丁"}); !sameIDList(wsIDs(res), w.ID) {
		t.Errorf("改名后新标题应能搜到: %v", wsIDs(res))
	}
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-a", Q: "独特词汇甲乙"}); len(res.Hits) != 0 {
		t.Errorf("改名后旧标题不该再命中: %v", wsIDs(res))
	}
	f.must(f.st.db.Delete(&model.WorkItem{}, w.ID).Error)
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-a", Q: "另一个词汇丙丁"}); len(res.Hits) != 0 {
		t.Errorf("删除后不该再命中: %v", wsIDs(res))
	}
}

func TestSearchWorkItemsHitsCarryTheListFields(t *testing.T) {
	f := newSearchFix(t)
	c := newWorkSearchCorpus(f)
	res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: "归档导出方案"})
	if len(res.Hits) != 1 || res.Hits[0].Item.ID != c.a1.ID {
		t.Fatalf("应只命中 a1: %v", wsIDs(res))
	}
	if it := res.Hits[0].Item; it.ChildTotal != 1 || it.ChildDone != 0 || it.Title != "归档导出方案" || it.Seq != c.a1.Seq || it.State != "doing" {
		t.Errorf("a1 应带子任务计数与完整字段: %+v", it)
	}
	res = f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: "子任务甲"})
	if len(res.Hits) != 1 || res.Hits[0].Item.ParentSeq != c.a1.Seq || res.Hits[0].Item.ParentTitle != "归档导出方案" {
		t.Errorf("子任务应带父任务编号与标题: %+v", res.Hits)
	}
	res = f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: "全文索引"})
	if len(res.Hits) != 1 || res.Hits[0].Item.ModulePath != model.JoinModulePath("搜索与索引", "全文索引") {
		t.Errorf("应带模块完整路径: %+v", res.Hits)
	}
	// 与 ListWorkItems 返回的是同一份数据
	list, err := f.st.ListWorkItems(f.ctx, WorkItemFilter{WorkflowID: "wf-a1", Query: "归档导出方案"})
	f.must(err)
	a, _ := json.Marshal(list[0])
	b, _ := json.Marshal(res0(f, "归档导出方案"))
	if string(a) != string(b) {
		t.Errorf("命中里的任务应与列表接口的一致\n  列表 %s\n  检索 %s", a, b)
	}
}

func res0(f *searchFix, q string) model.WorkItem {
	return f.wsearch(WorkSearchQuery{WorkflowID: "wf-a1", Q: q}).Hits[0].Item
}

func TestSearchCandidatesCarryTitleRefs(t *testing.T) {
	f := newSearchFix(t)
	c := newWorkSearchCorpus(f)
	got := f.candidates(SearchCandidateQuery{Q: "导出", Kind: SearchKindTask, ProjectID: c.pa.ID})
	if got.Mode != "index" {
		t.Fatalf("应走索引: %+v", got.PageSearchInfo)
	}
	want := map[string]bool{refOf(c.a1.ID): true, refOf(c.a2.ID): true}
	if len(got.TitleRefs) != len(want) {
		t.Errorf("标题命中的候选应是 a1 / a2: %v", got.TitleRefs)
	}
	for r := range want {
		if !got.TitleRefs[r] {
			t.Errorf("缺少标题命中的候选 %s: %v", r, got.TitleRefs)
		}
	}
	for _, r := range got.Refs { // 标题命中的必须是候选的子集
		delete(want, r)
	}
	if len(want) != 0 {
		t.Errorf("标题命中的候选必须同时在候选集里: %v", got.Refs)
	}
	// 多个词：标题要满足全部词才算
	got = f.candidates(SearchCandidateQuery{Q: "归档 导出", Kind: SearchKindTask, ProjectID: c.pa.ID})
	if len(got.TitleRefs) != 1 || !got.TitleRefs[refOf(c.a1.ID)] {
		t.Errorf("多个词时只有 a1 的标题满足全部词: %v", got.TitleRefs)
	}
	// 回退时没有标题命中信息
	f.must(f.st.SetPageSearchViaIndex(f.ctx, false))
	if got := f.candidates(SearchCandidateQuery{Q: "导出", Kind: SearchKindTask, ProjectID: c.pa.ID}); len(got.TitleRefs) != 0 {
		t.Errorf("回退时不该有标题命中集: %v", got.TitleRefs)
	}
}

func TestParseWorkSeqRef(t *testing.T) {
	for in, want := range map[string]int{"#12": 12, "12": 12, " #7 ": 7, "#000": 0, "#1": 1, "999999999": 999999999, "10": 10, "#100": 100, "205": 205} {
		n, ok := parseWorkSeqRef(in)
		if want == 0 {
			if ok {
				t.Errorf("%q 不是合法编号，却解析成 %d", in, n)
			}
			continue
		}
		if !ok || n != want {
			t.Errorf("parseWorkSeqRef(%q) = %d,%v，期望 %d", in, n, ok, want)
		}
	}
	for _, bad := range []string{"", "#", "##1", "1a", "#a1", "1.5", "-3", "+3", "1 2", "1000000000", "０１２"} {
		if n, ok := parseWorkSeqRef(bad); ok {
			t.Errorf("%q 不该被当成编号（解析出 %d）", bad, n)
		}
	}
}

func TestWorkItemLikeClauseIsLiteral(t *testing.T) {
	clause, args := workItemLikeClause(`50%_a\b`)
	if len(args) != 5 || strings.Count(clause, "?") != 5 || strings.Count(clause, `ESCAPE '\'`) != 5 {
		t.Fatalf("应是 5 个字段、5 个参数、5 处 ESCAPE: %q %v", clause, args)
	}
	for _, a := range args {
		if a != `%50\%\_a\\b%` {
			t.Errorf("通配符与转义符都要转义: %q", a)
		}
	}
	for _, col := range []string{"title", "labels", "description", "progress", "conclusion"} {
		if !strings.Contains(clause, "LOWER("+col+")") {
			t.Errorf("条件里缺少字段 %s: %s", col, clause)
		}
	}
}

// 候选集的上限按这张板算：别的板上命中再多，也不该把这张板挤成「命中太多」而回退。
func TestSearchWorkItemsCandidateCapIsPerBoard(t *testing.T) {
	f := newSearchFix(t)
	pa := f.project("proj-cap", "wf-cap")
	boardProject, boardSolo, boardOther := ProjectBoardKey(pa.ID), WorkflowBoardKey("wf-solo-cap"), WorkflowBoardKey("wf-other-cap")
	for i := 0; i < 2; i++ {
		f.task("wf-cap", boardProject, fmt.Sprintf("封顶词甲%d", i), "")
		f.task("wf-solo-cap", boardSolo, fmt.Sprintf("封顶词丙%d", i), "")
	}
	for i := 0; i < 6; i++ {
		f.task("wf-other-cap", boardOther, fmt.Sprintf("封顶词乙%d", i), "")
	}
	f.sync()
	old := searchCandidateCap
	searchCandidateCap = 3
	t.Cleanup(func() { searchCandidateCap = old })

	for _, wf := range []string{"wf-cap", "wf-solo-cap"} { // 项目板、独立工作流各自的板上只有 2 条，没超上限
		res := f.wsearch(WorkSearchQuery{WorkflowID: wf, Q: "封顶词"})
		if res.Search.Mode != PageSearchModeIndex || res.Search.Reason != "" || len(res.Hits) != 2 {
			t.Errorf("%s：这张板上只有 2 条命中，应走索引: %+v hits=%d", wf, res.Search, len(res.Hits))
		}
	}
	// 对照：另一张板自己就有 6 条，超过上限 → 回退到整串子串，结果照样完整
	res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-other-cap", Q: "封顶词"})
	if res.Search.Mode != PageSearchModeLegacy || res.Search.Reason != "too_many" || len(res.Hits) != 6 {
		t.Errorf("本板命中超过上限应回退并给全结果: %+v hits=%d", res.Search, len(res.Hits))
	}
}

// 模块名的匹配不分大小写（英文模块名最常见）；上级模块名、完整路径都能找到下级模块里的任务。
func TestSearchWorkItemsModulePathIsCaseInsensitive(t *testing.T) {
	f := newSearchFix(t)
	board := WorkflowBoardKey("wf-mod")
	top := model.WorkModule{WorkflowID: "wf-mod", BoardKey: board, Name: "Platform"}
	f.must(f.st.db.Create(&top).Error)
	sub := model.WorkModule{WorkflowID: "wf-mod", BoardKey: board, ParentID: &top.ID, Name: "Indexing"}
	f.must(f.st.db.Create(&sub).Error)
	it := f.task("wf-mod", board, "与模块名无关的标题", "")
	f.setTask(it.ID, map[string]any{"module_id": sub.ID})
	f.sync()
	for _, q := range []string{"platform", "PLATFORM", "indexing", "Platform/Indexing", "platform/INDEXING"} {
		res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-mod", Q: q})
		if got := wsIDs(res); !sameIDList(got, it.ID) {
			t.Errorf("按模块名 %q 应找到模块里的任务: %v", q, got)
			continue
		}
		if res.Hits[0].SnippetField != WorkSnippetModule {
			t.Errorf("%q：片段应来自模块，实际 %q", q, res.Hits[0].SnippetField)
		}
	}
}

// 标题命中的判定两种模式都要对：索引可用时看索引的标题命中（多个词不必相邻），回退时看整串子串。
func TestSearchWorkItemsTitleTierInBothModes(t *testing.T) {
	f := newSearchFix(t)
	board := WorkflowBoardKey("wf-tier")
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	older := f.task("wf-tier", board, "导出与归档的旧任务", "")
	newer := f.task("wf-tier", board, "较新的无关标题", "说明里写了归档和导出")
	f.setTask(older.ID, map[string]any{"updated_at": base})
	f.setTask(newer.ID, map[string]any{"updated_at": base.Add(time.Hour)})
	f.sync()

	check := func(label, q string, wantMode string) {
		t.Helper()
		res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-tier", Q: q})
		if res.Search.Mode != wantMode {
			t.Fatalf("%s：应是 %s 模式: %+v", label, wantMode, res.Search)
		}
		if got := wsIDs(res); !sameIDList(got, older.ID, newer.ID) {
			t.Fatalf("%s：标题命中的旧任务应排在只有说明命中的新任务前面: %v", label, got)
		}
		if !res.Hits[0].TitleMatch || res.Hits[1].TitleMatch {
			t.Errorf("%s：title_match 应是 旧=true 新=false: %v %v", label, res.Hits[0].TitleMatch, res.Hits[1].TitleMatch)
		}
	}
	check("索引：两个词都在标题里但不相邻", "归档 导出", PageSearchModeIndex)
	f.must(f.st.SetPageSearchViaIndex(f.ctx, false))
	check("回退：整串子串在标题里", "归档", PageSearchModeLegacy)
}

// 编号命中永远排第一，即便它最旧、标题与文字都和检索词无关。
func TestSearchWorkItemsSeqMatchOutranksTitleMatch(t *testing.T) {
	f := newSearchFix(t)
	board := WorkflowBoardKey("wf-seqtier")
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	for _, name := range []string{"填充甲", "填充乙", "填充丙"} {
		f.task("wf-seqtier", board, name, "")
	}
	byNo := f.task("wf-seqtier", board, "最旧的任务只靠编号命中", "")
	n := strconv.Itoa(byNo.Seq)
	byTitle := f.task("wf-seqtier", board, "标题里写着第"+n+"项的任务", "")
	byBody := f.task("wf-seqtier", board, "只有说明里提到的任务", "说明里写了数字 "+n)
	f.setTask(byNo.ID, map[string]any{"updated_at": base})
	f.setTask(byTitle.ID, map[string]any{"updated_at": base.Add(time.Hour)})
	f.setTask(byBody.ID, map[string]any{"updated_at": base.Add(2 * time.Hour)})
	f.sync()

	res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-seqtier", Q: n})
	if got := wsIDs(res); !sameIDList(got, byNo.ID, byTitle.ID, byBody.ID) {
		t.Fatalf("顺序应是 编号 > 标题 > 其它: %v（编号任务 %d、标题 %d、说明 %d）", got, byNo.ID, byTitle.ID, byBody.ID)
	}
	if !res.Hits[0].SeqMatch || res.Hits[1].SeqMatch || res.Hits[2].SeqMatch {
		t.Errorf("seq_match 只该出现在编号命中的任务上: %v %v %v", res.Hits[0].SeqMatch, res.Hits[1].SeqMatch, res.Hits[2].SeqMatch)
	}
	if !res.Hits[1].TitleMatch || res.Hits[2].TitleMatch {
		t.Errorf("title_match 应是 标题=true 说明=false: %v %v", res.Hits[1].TitleMatch, res.Hits[2].TitleMatch)
	}
	// 带 # 的写法：编号命中同样排第一
	if res := f.wsearch(WorkSearchQuery{WorkflowID: "wf-seqtier", Q: "#" + n}); len(res.Hits) == 0 || res.Hits[0].Item.ID != byNo.ID || !res.Hits[0].SeqMatch {
		t.Errorf("#%s 应把编号命中的任务排第一: %v", n, wsIDs(res))
	}
}

// 档次与更新时间都相同时，按 id 从新到旧：翻页顺序稳定，不会随机漂移。
func TestSearchWorkItemsTieBreakIsNewestIDFirst(t *testing.T) {
	f := newSearchFix(t)
	board := WorkflowBoardKey("wf-tie")
	same := time.Date(2026, 10, 2, 8, 0, 0, 0, time.UTC)
	var want []uint
	for i := 0; i < 6; i++ {
		it := f.task("wf-tie", board, "同一时刻的任务"+string(rune('A'+i)), "")
		f.setTask(it.ID, map[string]any{"updated_at": same})
		want = append([]uint{it.ID}, want...)
	}
	f.sync()
	for round := 0; round < 3; round++ {
		if got := wsIDs(f.wsearch(WorkSearchQuery{WorkflowID: "wf-tie", Q: "同一时刻的任务"})); !sameIDList(got, want...) {
			t.Fatalf("第 %d 次：应按 id 从新到旧 %v，实际 %v", round+1, want, got)
		}
	}
}

// 片段取哪个字段有固定的先后：说明 > 进度 > 结论 > 标签 > 模块 > 工作流名。
func TestSearchWorkItemsSnippetFieldPriority(t *testing.T) {
	f := newSearchFix(t)
	const wf = "wf-zebra"
	board := WorkflowBoardKey(wf)
	mod := model.WorkModule{WorkflowID: wf, BoardKey: board, Name: "zebra"}
	f.must(f.st.db.Create(&mod).Error)
	progAndConc := f.task(wf, board, "进度与结论都提到", "")
	f.setTask(progAndConc.ID, map[string]any{"progress": "进度里有 zebra", "conclusion": "结论里有 zebra"})
	concAndLabel := f.task(wf, board, "结论与标签都提到", "")
	f.setTask(concAndLabel.ID, map[string]any{"conclusion": "结论里有 zebra", "labels": model.StringArray{"zebra"}})
	labelAndModule := f.task(wf, board, "标签与模块都提到", "")
	f.setTask(labelAndModule.ID, map[string]any{"labels": model.StringArray{"zebra"}, "module_id": mod.ID})
	moduleAndFlow := f.task(wf, board, "模块与工作流名都提到", "")
	f.setTask(moduleAndFlow.ID, map[string]any{"module_id": mod.ID})
	f.sync()

	res := f.wsearch(WorkSearchQuery{WorkflowID: wf, Q: "zebra"})
	want := map[uint]string{
		progAndConc.ID:    WorkSnippetProgress,
		concAndLabel.ID:   WorkSnippetConclusion,
		labelAndModule.ID: WorkSnippetLabels,
		moduleAndFlow.ID:  WorkSnippetModule,
	}
	if len(res.Hits) != len(want) {
		t.Fatalf("应有 %d 条命中: %v", len(want), wsIDs(res))
	}
	for _, h := range res.Hits {
		if w, ok := want[h.Item.ID]; !ok || h.SnippetField != w {
			t.Errorf("任务 %d（%s）：片段应来自 %q，实际 %q", h.Item.ID, h.Item.Title, w, h.SnippetField)
		}
	}
}
