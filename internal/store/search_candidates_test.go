package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 页面搜索的公共底座（#266 / 1c 阶段 0）：候选集必须和全局搜索在同一范围里命中的是同一批内容；
// 不能走索引的情形都要回退并写明原因；索引只是提议，每个候选都要回源核对。

func (f *searchFix) candidates(q SearchCandidateQuery) *CandidateSet {
	f.t.Helper()
	c := f.st.SearchCandidates(f.ctx, q)
	if c == nil {
		f.t.Fatalf("SearchCandidates(%+v) 不该返回 nil", q)
	}
	return c
}

// globalRefs 翻完全局搜索所有页，取某一类内容命中的引用（顺序保持）。
func (f *searchFix) globalRefs(q SearchQuery) []string {
	f.t.Helper()
	q.Limit = 100
	var out []string
	for page := 0; page < 50; page++ {
		res := f.search(q)
		for _, h := range res.Hits {
			out = append(out, h.Ref)
		}
		if res.NextCursor == "" {
			return out
		}
		q.Cursor = res.NextCursor
	}
	f.t.Fatalf("全局搜索翻了 50 页还没完: %+v", q)
	return nil
}

func sortedCopy(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func sameStringSet(a, b []string) bool {
	a, b = sortedCopy(a), sortedCopy(b)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func refOf(id uint) string { return strconv.FormatUint(uint64(id), 10) }

// 两个项目 + 一个独立工作流的任务语料：同一批词出现在不同范围、不同位置（标题 / 说明 / 标签）。
type candidateCorpus struct {
	pa, pb                 model.Project
	a1, a2, a3, b1, s1, lb model.WorkItem
}

func newCandidateCorpus(f *searchFix) *candidateCorpus {
	c := &candidateCorpus{}
	c.pa = f.project("proj-a", "wf-a1", "wf-a2")
	c.pb = f.project("proj-b", "wf-b1")
	c.a1 = f.task("wf-a1", ProjectBoardKey(c.pa.ID), "归档导出方案", "增量打包 archive export 的做法")
	c.a2 = f.task("wf-a2", ProjectBoardKey(c.pa.ID), "导出 Archive 清理", "")
	c.a3 = f.task("wf-a1", ProjectBoardKey(c.pa.ID), "无关任务", "只在说明里提到归档 导出")
	c.b1 = f.task("wf-b1", ProjectBoardKey(c.pb.ID), "归档导出方案乙项目", "archive 只属于乙")
	c.s1 = f.task("wf-solo", WorkflowBoardKey("wf-solo"), "独立工作流的归档导出", "export 备份")
	c.lb = f.task("wf-a2", ProjectBoardKey(c.pa.ID), "只有标签命中", "")
	f.must(f.st.db.Model(&model.WorkItem{}).Where("id = ?", c.lb.ID).Update("labels", model.StringArray{"archive", "export"}).Error)
	f.sync()
	return c
}

func TestSearchCandidatesEqualGlobalSearchInEveryScope(t *testing.T) {
	f := newSearchFix(t)
	c := newCandidateCorpus(f)
	queries := []string{
		"归档导出", "archive", "arch", "ar", "Archive EXPORT", "归档 导出", "导出 archive", "增量打包", "export", "备份", "乙项目", "没有任何命中的词语",
	}
	scopes := []struct {
		name string
		q    SearchCandidateQuery
		g    SearchQuery
	}{
		{"全库", SearchCandidateQuery{}, SearchQuery{}},
		{"项目甲", SearchCandidateQuery{ProjectID: c.pa.ID}, SearchQuery{ProjectID: c.pa.ID}},
		{"项目乙", SearchCandidateQuery{ProjectID: c.pb.ID}, SearchQuery{ProjectID: c.pb.ID}},
		{"工作流 wf-a1", SearchCandidateQuery{WorkflowID: "wf-a1"}, SearchQuery{WorkflowID: "wf-a1"}},
		{"独立工作流", SearchCandidateQuery{WorkflowID: "wf-solo"}, SearchQuery{WorkflowID: "wf-solo"}},
	}
	nonEmpty := 0
	for _, sc := range scopes {
		for _, q := range queries {
			cq, gq := sc.q, sc.g
			cq.Q, cq.Kind = q, SearchKindTask
			gq.Q, gq.Kinds = q, []string{SearchKindTask}
			want := f.globalRefs(gq)
			got := f.candidates(cq)
			if len(want) == 0 {
				if got.Mode != "legacy" || got.Reason != "no_candidates" || len(got.Refs) != 0 {
					t.Errorf("[%s] %q 全局搜索没有命中，候选集应回退 no_candidates，实际 %+v", sc.name, q, got)
				}
				continue
			}
			nonEmpty++
			if got.Mode != "index" || got.Reason != "" {
				t.Errorf("[%s] %q 应走索引，实际 %+v", sc.name, q, got.PageSearchInfo)
				continue
			}
			if !sameStringSet(got.Refs, want) {
				t.Errorf("[%s] %q 候选集与全局搜索不一致\n  候选 %v\n  全局 %v", sc.name, q, sortedCopy(got.Refs), sortedCopy(want))
			}
			if len(got.Terms) == 0 {
				t.Errorf("[%s] %q 应带归一后的检索词", sc.name, q)
			}
		}
	}
	if nonEmpty < 25 {
		t.Fatalf("语料太弱：只有 %d 组有命中，差分对照没有意义", nonEmpty)
	}
	// 几个具体的值，防止「两边一起错」：项目甲里只有 a1 / a2 / a3 / lb，乙项目与独立工作流的任务不能出现
	// 汉字片段按「相邻」匹配：连写的「归档导出」只命中标题里连着写的那条；中间有空格的两个词（AND，不要求相邻）才连 a3 一起命中
	got := f.candidates(SearchCandidateQuery{Q: "归档导出", Kind: SearchKindTask, ProjectID: c.pa.ID})
	if !sameStringSet(got.Refs, []string{refOf(c.a1.ID)}) {
		t.Errorf("项目甲「归档导出」应只有 a1，实际 %v", got.Refs)
	}
	got = f.candidates(SearchCandidateQuery{Q: "归档 导出", Kind: SearchKindTask, ProjectID: c.pa.ID})
	if !sameStringSet(got.Refs, []string{refOf(c.a1.ID), refOf(c.a3.ID)}) {
		t.Errorf("项目甲「归档 导出」应是 a1 + a3，实际 %v", got.Refs)
	}
	got = f.candidates(SearchCandidateQuery{Q: "archive", Kind: SearchKindTask, ProjectID: c.pa.ID})
	if !sameStringSet(got.Refs, []string{refOf(c.a1.ID), refOf(c.a2.ID), refOf(c.lb.ID)}) {
		t.Errorf("项目甲「archive」应是 a1 + a2 + 只有标签命中的那条，实际 %v", got.Refs)
	}
}

func TestSearchCandidatesDocsAndArchiveFlag(t *testing.T) {
	f := newSearchFix(t)
	p := f.project("proj-a", "wf-a")
	live := f.doc("wf-a", p.ID, "归档设计", "增量归档的方案")
	old := f.doc("wf-a", p.ID, "归档旧稿", "已经归档的旧方案")
	f.must(f.st.db.Model(&model.ProjectDoc{}).Where("id = ?", old.ID).Update("status", model.DocStatusArchived).Error)
	f.sync()

	got := f.candidates(SearchCandidateQuery{Q: "归档", Kind: SearchKindDoc, ProjectID: p.ID})
	if got.Mode != "index" || !sameStringSet(got.Refs, []string{refOf(live.ID)}) {
		t.Fatalf("默认不含已归档的文档: %+v %v", got.PageSearchInfo, got.Refs)
	}
	got = f.candidates(SearchCandidateQuery{Q: "归档", Kind: SearchKindDoc, ProjectID: p.ID, IncludeArchived: true})
	if got.Mode != "index" || !sameStringSet(got.Refs, []string{refOf(live.ID), refOf(old.ID)}) {
		t.Fatalf("IncludeArchived 应含已归档的文档: %+v %v", got.PageSearchInfo, got.Refs)
	}
	// 与全局搜索同口径
	want := f.globalRefs(SearchQuery{Q: "归档", Kinds: []string{SearchKindDoc}, ProjectID: p.ID, IncludeArchived: true})
	if !sameStringSet(got.Refs, want) {
		t.Fatalf("含归档时候选集应与全局搜索一致: %v vs %v", got.Refs, want)
	}
}

func TestSearchCandidatesChatAndSessionKinds(t *testing.T) {
	f := newSearchFix(t)
	f.group("g1", "项目群", "", "wf-a")
	f.group("g2", "别的群", "", "wf-b")
	m1 := f.chat("g1", "wf-a", "群里讨论归档导出的进度")
	f.chat("g2", "wf-b", "别的群也在谈归档导出")
	s1 := f.session("wf-a", "归档导出回顾", "汇报内容")
	f.session("wf-b", "归档导出别家", "汇报内容")
	f.sync()

	chat := f.candidates(SearchCandidateQuery{Q: "归档导出", Kind: SearchKindChat, WorkflowID: "wf-a"})
	if chat.Mode != "index" || !sameStringSet(chat.Refs, []string{refOf(m1.ID)}) {
		t.Fatalf("群聊：只应命中 wf-a 所在群的消息: %+v %v", chat.PageSearchInfo, chat.Refs)
	}
	sess := f.candidates(SearchCandidateQuery{Q: "归档导出", Kind: SearchKindSession, WorkflowID: "wf-a"})
	if sess.Mode != "index" || !sameStringSet(sess.Refs, []string{s1.ID}) {
		t.Fatalf("会话：只应命中 wf-a 的会话轮次: %+v %v", sess.PageSearchInfo, sess.Refs)
	}
	// 范围里这一类没有任何可见的主人（wf-c 不在任何群里）：没有候选，回退
	none := f.candidates(SearchCandidateQuery{Q: "归档导出", Kind: SearchKindChat, WorkflowID: "wf-c"})
	if none.Mode != "legacy" || none.Reason != "no_candidates" {
		t.Fatalf("没有可见群时应 no_candidates: %+v", none.PageSearchInfo)
	}
}

func TestSearchCandidatesFallbackReasons(t *testing.T) {
	f := newSearchFix(t)
	f.task("wf-a", "w:wf-a", "归档导出方案", "")
	f.sync()
	q := SearchCandidateQuery{Q: "归档导出", Kind: SearchKindTask, WorkflowID: "wf-a"}
	if got := f.candidates(q); got.Mode != "index" {
		t.Fatalf("基线应走索引: %+v", got.PageSearchInfo)
	}

	// 页面开关
	f.must(f.st.SetPageSearchViaIndex(f.ctx, false))
	got := f.candidates(q)
	if got.Mode != "legacy" || got.Reason != "switch_off" || len(got.Refs) != 0 || got.UseIndex() {
		t.Errorf("页面开关关着: %+v", got)
	}
	f.must(f.st.SetPageSearchViaIndex(f.ctx, true))
	if got := f.candidates(q); !got.UseIndex() {
		t.Errorf("页面开关重新打开应恢复: %+v", got.PageSearchInfo)
	}

	// 检索词没有可走索引的内容
	for _, raw := range []string{"归", "  ", "!!!", ""} {
		qq := q
		qq.Q = raw
		if got := f.candidates(qq); got.Mode != "legacy" || got.Reason != "too_short" {
			t.Errorf("%q 应是 too_short: %+v", raw, got.PageSearchInfo)
		}
	}

	// 这一类还没回填完 / 整体重建中
	f.must(f.st.db.Exec("DELETE FROM search_states WHERE key = ?", searchStateReady+SearchKindTask).Error)
	if got := f.candidates(q); got.Mode != "legacy" || got.Reason != "building" {
		t.Errorf("任务类没回填完: %+v", got.PageSearchInfo)
	}
	// 别的类没回填完不影响这一类
	f.sync()
	f.must(f.st.db.Exec("DELETE FROM search_states WHERE key = ?", searchStateReady+SearchKindChat).Error)
	if got := f.candidates(q); got.Mode != "index" {
		t.Errorf("只有群消息类没回填完，任务页不该受影响: %+v", got.PageSearchInfo)
	}
	f.sync()
	f.st.search.rebuilding.Store(true)
	if got := f.candidates(q); got.Mode != "legacy" || got.Reason != "building" {
		t.Errorf("整体重建中: %+v", got.PageSearchInfo)
	}
	f.st.search.rebuilding.Store(false)

	// 出错：不认识的类型、两个范围都给、不存在的项目、已取消的请求
	for name, bad := range map[string]SearchCandidateQuery{
		"未知类型":   {Q: "归档导出", Kind: "nope"},
		"空类型":    {Q: "归档导出"},
		"两个范围":   {Q: "归档导出", Kind: SearchKindTask, ProjectID: 1, WorkflowID: "wf-a"},
		"不存在的项目": {Q: "归档导出", Kind: SearchKindTask, ProjectID: 424242},
	} {
		if got := f.candidates(bad); got.Mode != "legacy" || got.Reason != "error" || len(got.Refs) != 0 {
			t.Errorf("%s 应回退 error: %+v", name, got)
		}
	}
	cctx, cancel := context.WithCancel(f.ctx)
	cancel()
	if got := f.st.SearchCandidates(cctx, q); got.Mode != "legacy" || got.Reason != "error" {
		t.Errorf("已取消的请求应回退 error: %+v", got)
	}

	// 全文索引整体关闭
	f.must(f.st.SetSearchIndexEnabled(f.ctx, false))
	if got := f.candidates(q); got.Mode != "legacy" || got.Reason != "index_off" {
		t.Errorf("全文索引关闭: %+v", got.PageSearchInfo)
	}
	// 页面开关关着时，开关的原因优先于索引的原因（用户在设置页关的就是这个开关）
	f.must(f.st.SetPageSearchViaIndex(f.ctx, false))
	if got := f.candidates(q); got.Reason != "switch_off" {
		t.Errorf("两者都关时应先报页面开关: %+v", got.PageSearchInfo)
	}
}

func TestSearchCandidatesEnvOffIsIndexOff(t *testing.T) {
	t.Setenv("RELAYMESH_SEARCH_INDEX", "off")
	f := newSearchFix(t)
	got := f.candidates(SearchCandidateQuery{Q: "归档导出", Kind: SearchKindTask})
	if got.Mode != "legacy" || got.Reason != "index_off" {
		t.Fatalf("环境变量强制关闭: %+v", got.PageSearchInfo)
	}
}

func TestSearchCandidatesCapBoundary(t *testing.T) {
	if searchCandidateCap != 5000 {
		t.Fatalf("候选上限应是 5000（方案卡里写明的数字），实际 %d", searchCandidateCap)
	}
	old := searchCandidateCap
	searchCandidateCap = 3
	t.Cleanup(func() { searchCandidateCap = old })

	f := newSearchFix(t)
	for i := 0; i < 3; i++ {
		f.task("wf-a", "w:wf-a", fmt.Sprintf("归档导出 %d", i), "")
	}
	f.sync()
	q := SearchCandidateQuery{Q: "归档导出", Kind: SearchKindTask, WorkflowID: "wf-a"}
	got := f.candidates(q)
	if got.Mode != "index" || len(got.Refs) != 3 {
		t.Fatalf("恰好等于上限时仍走索引: %+v %v", got.PageSearchInfo, got.Refs)
	}
	f.task("wf-a", "w:wf-a", "归档导出 第四条", "")
	got = f.candidates(q)
	if got.Mode != "legacy" || got.Reason != "too_many" || len(got.Refs) != 0 {
		t.Fatalf("超过上限一条就回退 too_many: %+v %v", got.PageSearchInfo, got.Refs)
	}
	// 范围缩小之后又能走索引：上限是对「范围内的候选」算的
	f.task("wf-b", "w:wf-b", "归档导出 别的工作流", "")
	f.sync()
	if got := f.candidates(SearchCandidateQuery{Q: "归档导出", Kind: SearchKindTask, WorkflowID: "wf-b"}); got.Mode != "index" || len(got.Refs) != 1 {
		t.Fatalf("别的范围不受上限影响: %+v %v", got.PageSearchInfo, got.Refs)
	}
}

func TestSearchCandidatesVerifyInSeveralBatches(t *testing.T) {
	old := searchScanBatch
	searchScanBatch = 2
	t.Cleanup(func() { searchScanBatch = old })

	f := newSearchFix(t)
	var want []string
	for i := 0; i < 7; i++ { // 7 条、每批 2 条：分 4 批，最后一批只有 1 条
		want = append(want, refOf(f.task("wf-a", "w:wf-a", fmt.Sprintf("分批校验 %d", i), "").ID))
	}
	f.sync()
	got := f.candidates(SearchCandidateQuery{Q: "分批校验", Kind: SearchKindTask, WorkflowID: "wf-a"})
	if got.Mode != "index" || !sameStringSet(got.Refs, want) {
		t.Fatalf("分批校验不能丢也不能重: %+v got %v want %v", got.PageSearchInfo, sortedCopy(got.Refs), sortedCopy(want))
	}
	seen := map[string]bool{}
	for _, r := range got.Refs {
		if seen[r] {
			t.Fatalf("引用重复: %v", got.Refs)
		}
		seen[r] = true
	}
}

func TestSearchCandidatesNewestFirst(t *testing.T) {
	f := newSearchFix(t)
	base := time.Now().Add(-48 * time.Hour)
	var ids []string
	for i := 0; i < 4; i++ {
		w := model.WorkItem{WorkflowID: "wf-a", BoardKey: "w:wf-a", Seq: f.next(), Title: fmt.Sprintf("排序检验 %d", i), Kind: "feature", State: "todo", CreatedBy: "human"}
		w.UpdatedAt = base.Add(time.Duration(i) * 6 * time.Hour)
		f.must(f.st.db.Create(&w).Error)
		ids = append(ids, refOf(w.ID))
	}
	f.sync()
	got := f.candidates(SearchCandidateQuery{Q: "排序检验", Kind: SearchKindTask, WorkflowID: "wf-a"})
	want := []string{ids[3], ids[2], ids[1], ids[0]}
	if got.Mode != "index" || fmt.Sprint(got.Refs) != fmt.Sprint(want) {
		t.Fatalf("候选应新近的在前: got %v want %v", got.Refs, want)
	}
}

func TestSearchCandidatesReadYourWritesAndSourceIsTheArbiter(t *testing.T) {
	f := newSearchFix(t)
	f.task("wf-a", "w:wf-a", "已经入索引的归档导出", "")
	f.sync()
	q := SearchCandidateQuery{Q: "归档导出", Kind: SearchKindTask, WorkflowID: "wf-a"}

	// 读己之写：刚写完（脏行还没被后台处理）就能搜到
	fresh := f.task("wf-a", "w:wf-a", "刚写的归档导出任务", "")
	got := f.candidates(q)
	if got.Mode != "index" || len(got.Refs) != 2 || got.Refs[0] != refOf(fresh.ID) {
		t.Fatalf("刚写完的任务应马上进候选集（而且是最新的、排在最前）: %+v %v", got.PageSearchInfo, got.Refs)
	}
	// 改成不相关的标题（走 GORM，回调会标脏）：马上不再命中
	f.must(f.st.db.Model(&model.WorkItem{}).Where("id = ?", fresh.ID).Update("title", "完全无关的标题").Error)
	got = f.candidates(q)
	if got.Mode != "index" || len(got.Refs) != 1 || got.Refs[0] == refOf(fresh.ID) {
		t.Fatalf("改掉标题后不该再命中: %+v %v", got.PageSearchInfo, got.Refs)
	}
	// 删除
	f.must(f.st.db.Where("id = ?", fresh.ID).Delete(&model.WorkItem{}).Error)
	if got := f.candidates(q); len(got.Refs) != 1 {
		t.Fatalf("删除后不该再命中: %v", got.Refs)
	}

	// 索引只是提议：绕过 GORM 回调直接改库（索引里还是旧文本，也没有标脏），回源核对必须把它拦下来
	stale := f.task("wf-b", "w:wf-b", "只靠旧索引才命中的归档导出", "")
	f.sync()
	qb := SearchCandidateQuery{Q: "归档导出", Kind: SearchKindTask, WorkflowID: "wf-b"}
	if got := f.candidates(qb); got.Mode != "index" || len(got.Refs) != 1 {
		t.Fatalf("基线: %+v %v", got.PageSearchInfo, got.Refs)
	}
	f.must(f.st.db.Exec("UPDATE work_items SET title = ? WHERE id = ?", "已经面目全非", stale.ID).Error)
	got = f.candidates(qb)
	if got.Mode != "legacy" || got.Reason != "no_candidates" || len(got.Refs) != 0 {
		t.Fatalf("索引里的旧文本不能让已经不命中的任务进候选集: %+v %v", got.PageSearchInfo, got.Refs)
	}
	// 挪到别的工作流（归属变了、索引没跟上）：按真实归属核对，不能越过范围
	moved := f.task("wf-c", "w:wf-c", "要被挪走的归档导出", "")
	f.sync()
	f.must(f.st.db.Exec("UPDATE work_items SET workflow_id = ?, board_key = ? WHERE id = ?", "wf-d", "w:wf-d", moved.ID).Error)
	if got := f.candidates(SearchCandidateQuery{Q: "归档导出", Kind: SearchKindTask, WorkflowID: "wf-c"}); got.Mode != "legacy" || len(got.Refs) != 0 {
		t.Fatalf("归属已变的任务不能留在旧范围里: %+v %v", got.PageSearchInfo, got.Refs)
	}
}

// 「整体对账」标记（脏集合溢出时才会打上）：群消息只会新增、整库对账很贵，留给后台，页面请求不在前台做；
// 其它类型和全局搜索一样，由这次请求先处理掉再取候选。
func TestSearchCandidatesWholeKindReconcileIsOnlyDoneForNonChatKinds(t *testing.T) {
	f := newSearchFix(t)
	f.task("wf-a", "w:wf-a", "归档导出方案", "")
	f.group("g1", "项目群", "", "wf-a")
	f.chat("g1", "wf-a", "群里讨论归档导出")
	f.sync()
	e := f.st.search
	setUnknown := func(kind string) {
		e.dirtyMu.Lock()
		e.unknown[kind] = true
		e.dirtyMu.Unlock()
	}
	isUnknown := func(kind string) bool {
		e.dirtyMu.Lock()
		defer e.dirtyMu.Unlock()
		return e.unknown[kind]
	}

	setUnknown(SearchKindChat)
	if got := f.candidates(SearchCandidateQuery{Q: "归档导出", Kind: SearchKindChat, WorkflowID: "wf-a"}); got.Mode != "index" {
		t.Fatalf("群消息: %+v", got.PageSearchInfo)
	}
	if !isUnknown(SearchKindChat) {
		t.Error("群消息的整体对账标记应留给后台，页面请求不能在前台做整库对账")
	}

	setUnknown(SearchKindTask)
	if got := f.candidates(SearchCandidateQuery{Q: "归档导出", Kind: SearchKindTask, WorkflowID: "wf-a"}); got.Mode != "index" {
		t.Fatalf("任务: %+v", got.PageSearchInfo)
	}
	if isUnknown(SearchKindTask) {
		t.Error("任务的整体对账标记应在这次请求里处理掉（和全局搜索一样先对账再取候选）")
	}
}

func TestPageSearchSwitchDefaultsOnAndPersists(t *testing.T) {
	f := newSearchFix(t)
	if !f.st.PageSearchViaIndex(f.ctx) {
		t.Fatal("没设过时应打开")
	}
	if st := f.status(); !st.PageIndex {
		t.Fatalf("状态应回显页面开关为开: %+v", st)
	}
	f.must(f.st.SetPageSearchViaIndex(f.ctx, false))
	if f.st.PageSearchViaIndex(f.ctx) {
		t.Fatal("关掉后应是关")
	}
	var rec model.SystemSetting
	f.must(f.st.db.Where("key = ?", "search.page.index").First(&rec).Error)
	if rec.Value != "0" {
		t.Fatalf("应持久化为 0，实际 %q", rec.Value)
	}
	if st := f.status(); st.PageIndex {
		t.Fatalf("状态应回显页面开关为关: %+v", st)
	}
	// 全文索引关闭时状态也照实回显页面开关
	f.must(f.st.SetSearchIndexEnabled(f.ctx, false))
	if st := f.status(); st.PageIndex || st.Enabled {
		t.Fatalf("索引关闭时状态仍应回显页面开关: %+v", st)
	}
	f.must(f.st.SetPageSearchViaIndex(f.ctx, true))
	f.must(f.st.db.Where("key = ?", "search.page.index").First(&rec).Error)
	if rec.Value != "1" || !f.st.PageSearchViaIndex(f.ctx) {
		t.Fatalf("重新打开: %q", rec.Value)
	}
	for _, v := range []string{"0", "false", "off", " off "} {
		f.must(f.st.db.Save(&model.SystemSetting{Key: "search.page.index", Value: v}).Error)
		if f.st.PageSearchViaIndex(f.ctx) {
			t.Errorf("设置值 %q 应解析为关", v)
		}
	}
	for _, v := range []string{"1", "true", "on", "", "whatever"} {
		f.must(f.st.db.Save(&model.SystemSetting{Key: "search.page.index", Value: v}).Error)
		if !f.st.PageSearchViaIndex(f.ctx) {
			t.Errorf("设置值 %q 应解析为开", v)
		}
	}
}

func TestCandidateSetUseIndexIsFalseForNilAndLegacy(t *testing.T) {
	var nilSet *CandidateSet
	if nilSet.UseIndex() {
		t.Fatal("nil 的候选集不能用索引")
	}
	legacy := &CandidateSet{PageSearchInfo: PageSearchInfo{Mode: PageSearchModeLegacy, Reason: PageReasonTooShort}}
	if legacy.UseIndex() {
		t.Fatal("legacy 的候选集不能用索引")
	}
	if !(&CandidateSet{PageSearchInfo: PageSearchInfo{Mode: PageSearchModeIndex}}).UseIndex() {
		t.Fatal("index 的候选集应用索引")
	}
	// 响应里带的那一小段：index 没有 reason 字段，legacy 才有；字符串是前端与 e2e 依赖的稳定代码
	for info, want := range map[PageSearchInfo]string{
		{Mode: PageSearchModeIndex}:                           `{"mode":"index"}`,
		{Mode: PageSearchModeLegacy, Reason: "switch_off"}:    `{"mode":"legacy","reason":"switch_off"}`,
		{Mode: PageSearchModeLegacy, Reason: "index_off"}:     `{"mode":"legacy","reason":"index_off"}`,
		{Mode: PageSearchModeLegacy, Reason: "building"}:      `{"mode":"legacy","reason":"building"}`,
		{Mode: PageSearchModeLegacy, Reason: "too_short"}:     `{"mode":"legacy","reason":"too_short"}`,
		{Mode: PageSearchModeLegacy, Reason: "too_many"}:      `{"mode":"legacy","reason":"too_many"}`,
		{Mode: PageSearchModeLegacy, Reason: "no_candidates"}: `{"mode":"legacy","reason":"no_candidates"}`,
		{Mode: PageSearchModeLegacy, Reason: "error"}:         `{"mode":"legacy","reason":"error"}`,
	} {
		raw, err := json.Marshal(info)
		if err != nil || string(raw) != want {
			t.Errorf("%+v 序列化成 %s，应是 %s", info, raw, want)
		}
	}
	// 常量本身也要与上面的字面量一致（改了常量值而测试里还写着旧字符串，会在这里报出来）
	for got, want := range map[string]string{
		PageReasonSwitchOff: "switch_off", PageReasonIndexOff: "index_off", PageReasonBuilding: "building", PageReasonTooShort: "too_short",
		PageReasonTooMany: "too_many", PageReasonNoMatch: "no_candidates", PageReasonError: "error",
		PageSearchModeIndex: "index", PageSearchModeLegacy: "legacy",
	} {
		if got != want {
			t.Errorf("常量值 %q 应是 %q", got, want)
		}
	}
}

// 接入清单要和文档、更新日志里对外说的一致：每个阶段接入一个页面就改这里（以及 docs/search.md、CHANGELOG.md）。
func TestPageSearchWiredPagesArePinned(t *testing.T) {
	want := []string{"work_items"} // 阶段 1：任务页（#279）
	if fmt.Sprint(PageSearchWired) != fmt.Sprint(want) {
		t.Fatalf("已接入的页面应是 %v（阶段 1：任务页），实际 %v；改清单时请同步文档、更新日志与 e2e 里的页面名", want, PageSearchWired)
	}
}

func TestPageSearchWiredPagesAreListedInStatus(t *testing.T) {
	f := newSearchFix(t)
	st := f.status()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	pages, ok := m["page_index_pages"].([]any)
	if !ok {
		t.Fatalf("page_index_pages 应是数组（没有页面接入时也是空数组而不是 null）: %s", raw)
	}
	if len(pages) != len(PageSearchWired) {
		t.Fatalf("状态里的页面应与 PageSearchWired 一致: %v vs %v", pages, PageSearchWired)
	}
	// 改返回值不能改到全局
	st.PageIndexPages = append(st.PageIndexPages, "x")
	if len(PageSearchWired) != len(f.status().PageIndexPages) {
		t.Fatal("状态里的页面清单必须是拷贝")
	}
	// 有元素时才观察得到「共用同一个底层数组」：改返回值里的元素不能改到全局清单
	old := PageSearchWired
	PageSearchWired = []string{"docs", "conversation"}
	t.Cleanup(func() { PageSearchWired = old })
	st = f.status()
	if fmt.Sprint(st.PageIndexPages) != "[docs conversation]" {
		t.Fatalf("状态里应是当前接入的页面: %v", st.PageIndexPages)
	}
	st.PageIndexPages[0] = "x"
	if PageSearchWired[0] != "docs" {
		t.Fatalf("状态里的页面清单与全局清单共用了底层数组: %v", PageSearchWired)
	}
}
