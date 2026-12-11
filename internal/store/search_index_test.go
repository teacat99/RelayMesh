package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/search"
)

// ---- 测试夹具 ----

type searchFix struct {
	t   *testing.T
	st  *Store
	seq int
	ctx context.Context
}

func newSearchFix(t *testing.T) *searchFix {
	t.Helper()
	st, err := New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return &searchFix{t: t, st: st, ctx: context.Background()}
}

func (f *searchFix) next() int { f.seq++; return f.seq }

func (f *searchFix) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *searchFix) doc(wf string, projectID uint, title, body string) model.ProjectDoc {
	f.t.Helper()
	n := f.next()
	d := model.ProjectDoc{
		WorkflowID: wf, Seq: n, Path: fmt.Sprintf("notes/doc-%d.md", n), Title: title, Body: body,
		Kind: "note", Status: "draft", Hash: "h", Rev: 1, ProjectID: projectID, CreatedBy: "human", UpdatedBy: "human",
	}
	f.must(f.st.db.Create(&d).Error)
	return d
}

func (f *searchFix) task(wf, board, title, desc string) model.WorkItem {
	f.t.Helper()
	w := model.WorkItem{WorkflowID: wf, BoardKey: board, Seq: f.next(), Title: title, Description: desc, Kind: "feature", State: "todo", CreatedBy: "human"}
	f.must(f.st.db.Create(&w).Error)
	return w
}

func (f *searchFix) confirm(wf, title, body string) model.ConfirmItem {
	f.t.Helper()
	c := model.ConfirmItem{
		WorkflowID: wf, Seq: f.next(), Kind: "decision", Title: title, Body: body,
		OptionsJSON: `[{"id":"a","label":"同意方案"},{"id":"b","label":"暂缓处理"}]`, Status: "pending", Risk: "L1", CreatedBy: "agent",
	}
	f.must(f.st.db.Create(&c).Error)
	return c
}

func (f *searchFix) session(wf, title, summary string) model.FeedbackSession {
	f.t.Helper()
	s := model.FeedbackSession{ID: fmt.Sprintf("sess-%08d", f.next()), WorkflowID: wf, Title: title, Summary: summary, Status: "completed"}
	f.must(f.st.db.Create(&s).Error)
	return s
}

func (f *searchFix) group(id, title, projectID string, members ...string) {
	f.t.Helper()
	f.must(f.st.db.Create(&model.Conversation{ID: id, Kind: model.ConversationKindGroup, Title: title, ProjectID: projectID, CreatedBy: "human"}).Error)
	for _, m := range members {
		f.must(f.st.db.Create(&model.ConversationMember{ConversationID: id, MemberKind: model.MemberKindWorkflow, MemberRef: m, JoinedAt: time.Now()}).Error)
	}
}

func (f *searchFix) chat(conv, sender, body string) model.ChatMessage {
	f.t.Helper()
	var maxSeq int64
	f.must(f.st.db.Model(&model.ChatMessage{}).Where("conversation_id = ?", conv).Select("COALESCE(MAX(seq),0)").Scan(&maxSeq).Error)
	m := model.ChatMessage{ConversationID: conv, Seq: maxSeq + 1, SenderKind: model.MemberKindWorkflow, SenderRef: sender, Kind: model.ChatKindText, Body: body}
	f.must(f.st.db.Create(&m).Error)
	return m
}

// project 建一个项目，并让这些工作流的最近会话落在项目目录里（项目范围靠它认工作流）。
func (f *searchFix) project(slug string, wfs ...string) model.Project {
	f.t.Helper()
	p := model.Project{Slug: slug, Name: slug}
	f.must(f.st.db.Create(&p).Error)
	dir := "/work/" + slug
	f.must(f.st.db.Create(&model.ProjectDir{ProjectID: p.ID, HostName: "h1", ProjectDirectory: dir, AddedAt: time.Now()}).Error)
	for _, wf := range wfs {
		s := model.FeedbackSession{ID: fmt.Sprintf("sess-%08d", f.next()), WorkflowID: wf, HostName: "h1", ProjectDirectory: dir, Summary: "anchor", Status: "completed"}
		f.must(f.st.db.Create(&s).Error)
	}
	return p
}

func (f *searchFix) search(q SearchQuery) *SearchResult {
	f.t.Helper()
	res, err := f.st.Search(f.ctx, q)
	if err != nil {
		f.t.Fatalf("Search(%+v): %v", q, err)
	}
	return res
}

// ids 把命中变成 "kind:ref" 列表（保持结果顺序）。
func ids(res *SearchResult) []string {
	out := make([]string, 0, len(res.Hits))
	for _, h := range res.Hits {
		out = append(out, h.Kind+":"+h.Ref)
	}
	return out
}

func sortedIDs(res *SearchResult) []string {
	out := ids(res)
	sort.Strings(out)
	return out
}

func ref(kind string, id uint) string { return kind + ":" + strconv.FormatUint(uint64(id), 10) }

func sameSet(got []string, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	w := append([]string(nil), want...)
	g := append([]string(nil), got...)
	sort.Strings(w)
	sort.Strings(g)
	for i := range w {
		if w[i] != g[i] {
			return false
		}
	}
	return true
}

func (f *searchFix) sync() {
	f.t.Helper()
	f.must(f.st.SyncSearchIndex(f.ctx))
}

func (f *searchFix) status() *SearchIndexStatus {
	f.t.Helper()
	st, err := f.st.SearchStatus(f.ctx)
	f.must(err)
	return st
}

// ---- 召回与读己之写 ----

func TestSearchReadYourWritesAcrossKinds(t *testing.T) {
	f := newSearchFix(t)
	doc := f.doc("wf-a", 0, "归档导出方案", "增量打包的设计细节")
	task := f.task("wf-a", "w:wf-a", "实现归档导出", "把增量打包做完")
	cf := f.confirm("wf-a", "归档导出要不要做增量", "请确认方案")
	ss := f.session("wf-a", "归档导出汇报", "完成了增量打包")
	f.group("grp:aaaa0001", "导出讨论群", "", "wf-a")
	msg := f.chat("grp:aaaa0001", "wf-a", "归档导出的增量包已经可以验证了")

	// 没有启动后台协程、没有手动同步：Search 自己把已知脏行同步进索引。
	got := f.search(SearchQuery{Q: "归档导出"})
	want := []string{ref("doc", doc.ID), ref("task", task.ID), ref("confirm", cf.ID), "session:" + ss.ID, ref("chat", msg.ID)}
	if !sameSet(ids(got), want...) {
		t.Fatalf("五类内容都应搜到\n got  %v\n want %v", ids(got), want)
	}
	for _, h := range got.Hits {
		if h.Snippet == "" || h.UpdatedAt.IsZero() {
			t.Errorf("命中缺片段或时间: %+v", h)
		}
	}

	// 只搜某一类
	only := f.search(SearchQuery{Q: "归档导出", Kinds: []string{"doc", "task"}})
	if !sameSet(ids(only), ref("doc", doc.ID), ref("task", task.ID)) {
		t.Fatalf("类型过滤: %v", ids(only))
	}
	// 选项文本也可搜到确认项；英文按整词、三字以上带前缀
	if r := f.search(SearchQuery{Q: "暂缓处理"}); !sameSet(ids(r), ref("confirm", cf.ID)) {
		t.Fatalf("确认项选项应可搜: %v", ids(r))
	}
}

func TestSearchEditsAndDeletesHideOldText(t *testing.T) {
	f := newSearchFix(t)
	doc := f.doc("wf-a", 0, "设计稿", "旧版本讲的是木星探测")
	task := f.task("wf-a", "w:wf-a", "任务一", "说明里有火星采样")
	cf := f.confirm("wf-a", "请示", "需要确认冥王星")

	if r := f.search(SearchQuery{Q: "木星探测"}); !sameSet(ids(r), ref("doc", doc.ID)) {
		t.Fatalf("初始: %v", ids(r))
	}

	// 通过模型主键更新
	doc.Body = "新版本讲的是土星环"
	f.must(f.st.db.Save(&doc).Error)
	if r := f.search(SearchQuery{Q: "木星探测"}); len(r.Hits) != 0 {
		t.Fatalf("旧文本不应再命中: %v", ids(r))
	}
	if r := f.search(SearchQuery{Q: "土星环"}); !sameSet(ids(r), ref("doc", doc.ID)) {
		t.Fatalf("新文本应命中: %v", ids(r))
	}

	// 条件更新（WHERE 里钉死主键）：任务说明的改动不动 updated_at，只能靠精确标脏
	f.must(f.st.db.Model(&model.WorkItem{}).Where("id = ?", task.ID).Update("description", "说明改成了金星凌日").Error)
	if r := f.search(SearchQuery{Q: "火星采样"}); len(r.Hits) != 0 {
		t.Fatalf("任务旧说明不应再命中: %v", ids(r))
	}
	if r := f.search(SearchQuery{Q: "金星凌日"}); !sameSet(ids(r), ref("task", task.ID)) {
		t.Fatalf("任务新说明应命中: %v", ids(r))
	}
	// 同样长度的改动（版本戳的长度部分看不出来）也要在精确标脏的路径上被索引
	f.must(f.st.db.Model(&model.WorkItem{}).Where("id = ?", task.ID).Update("description", "说明改成了天王星轨").Error)
	if r := f.search(SearchQuery{Q: "金星凌日"}); len(r.Hits) != 0 {
		t.Fatalf("同长度改动后旧文本不应命中: %v", ids(r))
	}
	if r := f.search(SearchQuery{Q: "天王星轨"}); !sameSet(ids(r), ref("task", task.ID)) {
		t.Fatalf("同长度改动后新文本应命中: %v", ids(r))
	}

	// 删除：主键内联条件的 Delete、软删除（deleted_at）
	staleBefore := f.status().Stale
	f.must(f.st.db.Delete(&model.ConfirmItem{}, cf.ID).Error)
	if r := f.search(SearchQuery{Q: "冥王星"}); len(r.Hits) != 0 {
		t.Fatalf("删除的确认项不应命中: %v", ids(r))
	}
	if got := f.status().Stale; got != staleBefore+1 {
		t.Fatalf("删除应把条目的 rowid 记为作废: before=%d after=%d", staleBefore, got)
	}
	now := time.Now()
	f.must(f.st.db.Model(&model.ProjectDoc{}).Where("id = ?", doc.ID).Update("deleted_at", &now).Error)
	if r := f.search(SearchQuery{Q: "土星环"}); len(r.Hits) != 0 {
		t.Fatalf("软删除的文档不应命中: %v", ids(r))
	}
	// 恢复
	f.must(f.st.db.Model(&model.ProjectDoc{}).Where("id = ?", doc.ID).Update("deleted_at", nil).Error)
	if r := f.search(SearchQuery{Q: "土星环"}); !sameSet(ids(r), ref("doc", doc.ID)) {
		t.Fatalf("恢复后应重新可搜: %v", ids(r))
	}
}

func TestSearchDirtyMarkingShapes(t *testing.T) {
	f := newSearchFix(t)
	a := f.task("wf-a", "w:wf-a", "甲", "x")
	b := f.task("wf-a", "w:wf-a", "乙", "y")
	f.sync() // 清空脏集合
	e := f.st.search

	snapshot := func() (map[string]map[string]struct{}, map[string]bool) {
		e.dirtyMu.Lock()
		defer e.dirtyMu.Unlock()
		d := map[string]map[string]struct{}{}
		for k, v := range e.dirty {
			c := map[string]struct{}{}
			for r := range v {
				c[r] = struct{}{}
			}
			d[k] = c
		}
		u := map[string]bool{}
		for k, v := range e.unknown {
			u[k] = v
		}
		return d, u
	}
	clear := func() { f.sync() }

	cases := []struct {
		name    string
		write   func()
		refs    []string
		unknown bool
	}{
		{"Model(&row).Update", func() { f.must(f.st.db.Model(&a).Update("progress", "p1").Error) }, []string{fmt.Sprint(a.ID)}, false},
		{"Where(id = ?).Update", func() {
			f.must(f.st.db.Model(&model.WorkItem{}).Where("id = ?", b.ID).Update("progress", "p2").Error)
		}, []string{fmt.Sprint(b.ID)}, false},
		{"Where(id IN ?).Updates", func() {
			f.must(f.st.db.Model(&model.WorkItem{}).Where("id IN ?", []uint{a.ID, b.ID}).Updates(map[string]any{"progress": "p3"}).Error)
		}, []string{fmt.Sprint(a.ID), fmt.Sprint(b.ID)}, false},
		{"Where(id = ? AND state = ?)", func() {
			f.must(f.st.db.Model(&model.WorkItem{}).Where("id = ? AND state = ?", a.ID, "todo").Update("progress", "p4").Error)
		}, []string{fmt.Sprint(a.ID)}, false},
		{"Where(workflow_id = ?) 批量", func() {
			f.must(f.st.db.Model(&model.WorkItem{}).Where("workflow_id = ?", "wf-a").Update("progress", "p5").Error)
		}, nil, true},
		{"Where(id = ? OR title = ?)", func() {
			f.must(f.st.db.Model(&model.WorkItem{}).Where("id = ? OR title = ?", a.ID, "乙").Update("progress", "p6").Error)
		}, nil, true},
		{"Delete(&row, id)", func() { f.must(f.st.db.Delete(&model.WorkItem{}, b.ID).Error) }, []string{fmt.Sprint(b.ID)}, false},
	}
	for _, c := range cases {
		clear()
		c.write()
		d, u := snapshot()
		if c.unknown {
			if !u[SearchKindTask] {
				t.Errorf("%s: 应标记为整体对账, got dirty=%v unknown=%v", c.name, d, u)
			}
			continue
		}
		got := make([]string, 0)
		for r := range d[SearchKindTask] {
			got = append(got, r)
		}
		if u[SearchKindTask] || !sameSet(got, c.refs...) {
			t.Errorf("%s: 应精确标脏 %v, got dirty=%v unknown=%v", c.name, c.refs, d, u)
		}
	}

	// 创建：单个、批量、冲突被忽略的插入（没有新行，不标脏）
	clear()
	conv := "grp:bbbb0001"
	f.group(conv, "群", "", "wf-a")
	f.sync()
	m1 := f.chat(conv, "wf-a", "第一条")
	d, u := snapshot()
	if u[SearchKindChat] || len(d[SearchKindChat]) != 1 {
		t.Errorf("单条创建应精确标脏: %v %v", d, u)
	}
	clear()
	batch := []model.ChatMessage{
		{ConversationID: conv, Seq: 100, SenderKind: "workflow", SenderRef: "wf-a", Kind: "text", Body: "批量一"},
		{ConversationID: conv, Seq: 101, SenderKind: "workflow", SenderRef: "wf-a", Kind: "text", Body: "批量二"},
	}
	f.must(f.st.db.Create(&batch).Error)
	d, u = snapshot()
	if u[SearchKindChat] || len(d[SearchKindChat]) != 2 {
		t.Errorf("批量创建应精确标脏两条: %v %v", d, u)
	}
	clear()
	idem := "k1"
	dup := model.ChatMessage{ConversationID: conv, Seq: 200, SenderKind: "workflow", SenderRef: "wf-a", Kind: "text", Body: "带幂等键", IdemKey: &idem}
	f.must(f.st.db.Create(&dup).Error)
	clear()
	again := model.ChatMessage{ConversationID: conv, Seq: 201, SenderKind: "workflow", SenderRef: "wf-a", Kind: "text", Body: "重复", IdemKey: &idem}
	f.must(f.st.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&again).Error)
	if d, u = snapshot(); u[SearchKindChat] || len(d[SearchKindChat]) != 0 {
		t.Errorf("被忽略的重复插入不应标脏（没有新行）: %v %v", d, u)
	}
	_ = m1
}

// 与检索无关的字段更新（状态位、完成度……）不能把索引写成一堆作废条目。
func TestSearchNoopWriteDoesNotChurnIndex(t *testing.T) {
	f := newSearchFix(t)
	tk := f.task("wf-a", "w:wf-a", "没有变化的任务", "说明保持不变")
	f.sync()
	before := f.status()

	for i := 0; i < 5; i++ {
		f.must(f.st.db.Model(&model.WorkItem{}).Where("id = ?", tk.ID).Update("percent", 10+i).Error)
		f.sync()
	}
	after := f.status()
	if after.Stale != before.Stale {
		t.Fatalf("与文本无关的更新不应产生作废条目: before=%d after=%d", before.Stale, after.Stale)
	}
	var ent model.SearchEntry
	f.must(f.st.db.Where("kind = ? AND ref = ?", "task", fmt.Sprint(tk.ID)).Take(&ent).Error)
	var cur string
	f.must(f.st.db.Raw("SELECT (updated_at || '|' || length(IFNULL(title,'')) || '|' || length(IFNULL(description,'')) || '|' || length(IFNULL(progress,'')) || '|' || length(IFNULL(conclusion,'')) || '|' || length(IFNULL(labels,'')) || '|' || state || '|' || workflow_id || '|' || IFNULL(board_key,'')) FROM work_items WHERE id = ?", tk.ID).Scan(&cur).Error)
	if ent.Rev != cur {
		t.Fatalf("版本戳应跟上最新（否则对账会反复重载这一行）: entry=%q now=%q", ent.Rev, cur)
	}
	if r := f.search(SearchQuery{Q: "没有变化"}); len(r.Hits) != 1 {
		t.Fatalf("仍可搜: %v", ids(r))
	}
}

// 归属变了（任务换板）而文本没变：范围词条变了，必须重新写入，否则按新范围搜不到。
func TestSearchOwnerChangeReindexes(t *testing.T) {
	f := newSearchFix(t)
	p := f.project("alpha", "wf-a")
	tk := f.task("wf-a", WorkflowBoardKey("wf-a"), "换板的任务", "内容不变")
	if r := f.search(SearchQuery{Q: "换板的任务", ProjectID: p.ID}); len(r.Hits) != 1 {
		t.Fatalf("工作流在项目里，它创建的任务按工作流词条可见: %v", ids(r))
	}
	// 一个别的项目 beta，任务被挪到 beta 的项目板上（工作流不在 beta 里）
	pb := f.project("beta", "wf-b")
	if r := f.search(SearchQuery{Q: "换板的任务", ProjectID: pb.ID}); len(r.Hits) != 0 {
		t.Fatalf("还没挪板，beta 看不到: %v", ids(r))
	}
	f.must(f.st.db.Model(&model.WorkItem{}).Where("id = ?", tk.ID).Update("board_key", ProjectBoardKey(pb.ID)).Error)
	if r := f.search(SearchQuery{Q: "换板的任务", ProjectID: pb.ID}); !sameSet(ids(r), ref("task", tk.ID)) {
		t.Fatalf("挪到 beta 的项目板后，beta 范围应能搜到: %v", ids(r))
	}
}

// 批量条件更新没有主键可认：Search 在查询前对小表做整体对账，改动立即可见。
func TestSearchBulkUpdateVisibleImmediately(t *testing.T) {
	f := newSearchFix(t)
	a := f.task("wf-a", "w:wf-a", "批量改前甲", "")
	b := f.task("wf-a", "w:wf-a", "批量改前乙", "")
	f.sync()
	f.must(f.st.db.Model(&model.WorkItem{}).Where("workflow_id = ?", "wf-a").Update("title", "批量改后统一标题").Error)
	if r := f.search(SearchQuery{Q: "批量改前"}); len(r.Hits) != 0 {
		t.Fatalf("旧标题不应命中: %v", ids(r))
	}
	if r := f.search(SearchQuery{Q: "批量改后统一"}); !sameSet(ids(r), ref("task", a.ID), ref("task", b.ID)) {
		t.Fatalf("批量更新后的新标题应立即可搜: %v", ids(r))
	}
}

// ---- 兜底：回调没覆盖到的写法 ----

func TestSearchRawSQLDriftRepairedBySync(t *testing.T) {
	f := newSearchFix(t)
	doc := f.doc("wf-a", 0, "原始标题", "原始正文内容")
	f.sync()

	// 原始 SQL 改正文（长度变了）：不经过回调，也不动 updated_at
	f.must(f.st.db.Exec("UPDATE project_docs SET body = ? WHERE id = ?", "改过之后的正文内容追加", doc.ID).Error)
	if r := f.search(SearchQuery{Q: "追加"}); len(r.Hits) != 0 {
		t.Fatalf("回调看不到的改动在对账之前搜不到（已知边界）: %v", ids(r))
	}
	f.sync()
	if r := f.search(SearchQuery{Q: "追加"}); !sameSet(ids(r), ref("doc", doc.ID)) {
		t.Fatalf("对账之后应能搜到: %v", ids(r))
	}

	// 原始 SQL 插入与删除
	f.must(f.st.db.Exec(`INSERT INTO work_items (workflow_id, board_key, seq, title, kind, state, description, created_by, created_at, updated_at)
		VALUES ('wf-a','w:wf-a',9001,'裸 SQL 任务','feature','todo','裸写入的说明','human',?,?)`, time.Now(), time.Now()).Error)
	f.sync()
	if r := f.search(SearchQuery{Q: "裸写入"}); len(r.Hits) != 1 {
		t.Fatalf("裸插入的任务经对账后应可搜: %v", ids(r))
	}
	f.must(f.st.db.Exec("DELETE FROM work_items WHERE seq = 9001").Error)
	f.sync()
	if r := f.search(SearchQuery{Q: "裸写入"}); len(r.Hits) != 0 {
		t.Fatalf("裸删除后经对账应搜不到: %v", ids(r))
	}
	if st := f.status(); st.Kinds[1].Indexed != st.Kinds[1].Source {
		t.Fatalf("对账后任务的条目数应与源行数一致: %+v", st.Kinds[1])
	}
}

// 后台的启动 / 周期对账只做「轻对账」（#346 阶段 2）：补缺条目、撤孤儿，但不比版本戳——比版本戳要把所有带正文的表整个读一遍，
// 生产库约 115 MB，留给 6 小时一次的完整对账（searchDeepRepairEvery）与前台同步（SyncSearchIndex）。
// 这个测试钉住两件事：轻对账该做的都做了（缺的补、孤儿撤）；轻对账不碰版本戳变了的行（完整对账才补）。
func TestSearchLightReconcileFixesMissingAndOrphansButSkipsVersionCheck(t *testing.T) {
	f := newSearchFix(t)
	changed := f.doc("wf-a", 0, "改动标题", "原始正文内容")
	gone := f.doc("wf-a", 0, "将被删除", "孤儿正文内容")
	f.sync()

	entryCount := func(docID uint) int64 {
		var n int64
		f.must(f.st.db.Model(&model.SearchEntry{}).Where("kind = ? AND ref = ?", "doc", fmt.Sprint(docID)).Count(&n).Error)
		return n
	}
	if entryCount(gone.ID) == 0 {
		t.Fatal("前提：被删文档在对账之前应已有索引条目")
	}

	// 绕过回调的三种写法：改正文（长度变了）、裸插入一条任务、裸删除一篇文档。
	f.must(f.st.db.Exec("UPDATE project_docs SET body = ? WHERE id = ?", "改过之后的正文内容追加", changed.ID).Error)
	f.must(f.st.db.Exec(`INSERT INTO work_items (workflow_id, board_key, seq, title, kind, state, description, created_by, created_at, updated_at)
		VALUES ('wf-a','w:wf-a',9001,'裸 SQL 任务','feature','todo','裸写入的说明','human',?,?)`, time.Now(), time.Now()).Error)
	f.must(f.st.db.Exec("DELETE FROM project_docs WHERE id = ?", gone.ID).Error)

	// 轻对账：缺的补上、孤儿撤掉，版本戳变了的行不管。
	f.must(f.st.search.syncAll(f.ctx, 0, false))
	if r := f.search(SearchQuery{Q: "裸写入"}); len(r.Hits) != 1 {
		t.Fatalf("轻对账应补上缺条目的任务: %v", ids(r))
	}
	if n := entryCount(gone.ID); n != 0 {
		t.Fatalf("轻对账应撤掉孤儿条目，还剩 %d 条", n)
	}
	if r := f.search(SearchQuery{Q: "追加"}); len(r.Hits) != 0 {
		t.Fatalf("轻对账不比版本戳：改过正文的文档此时还不该搜到新词: %v", ids(r))
	}

	// 完整对账：版本戳变了的行也补上。
	f.must(f.st.search.syncAll(f.ctx, 0, true))
	if r := f.search(SearchQuery{Q: "追加"}); !sameSet(ids(r), ref("doc", changed.ID)) {
		t.Fatalf("完整对账之后应能搜到新词: %v", ids(r))
	}
}

// 索引落后于原文时，命中必须回源校验：旧词不能把已经改掉的行交出去（I1）。
func TestSearchLiveVerificationHidesStaleIndex(t *testing.T) {
	f := newSearchFix(t)
	en := f.doc("wf-a", 0, "english doc", "the archive export plan")
	zh := f.doc("wf-a", 0, "中文文档", "讨论归档导出方案")
	f.sync()

	// 绕过回调、同样长度地改掉正文：版本戳看不出来，索引里仍是旧词。
	f.must(f.st.db.Exec("UPDATE project_docs SET body = ? WHERE id = ?", "the backup export plan", en.ID).Error)
	f.must(f.st.db.Exec("UPDATE project_docs SET body = ? WHERE id = ?", "讨论备份导出方案", zh.ID).Error)
	f.sync()

	if r := f.search(SearchQuery{Q: "archive"}); len(r.Hits) != 0 {
		t.Fatalf("英文旧词必须被回源校验挡掉: %v", ids(r))
	}
	if r := f.search(SearchQuery{Q: "归档导出"}); len(r.Hits) != 0 {
		t.Fatalf("中文旧词必须被回源校验挡掉: %v", ids(r))
	}
	if r := f.search(SearchQuery{Q: "归档"}); len(r.Hits) != 0 {
		t.Fatalf("两字旧词必须被回源校验挡掉: %v", ids(r))
	}

	// 标题也一样：索引里标题列还是旧词，原文标题已经改掉（同长度，版本戳看不出来）
	named := f.doc("wf-a", 0, "alpha ledger", "无关正文")
	f.sync()
	f.must(f.st.db.Exec("UPDATE project_docs SET title = ? WHERE id = ?", "omega ledger", named.ID).Error)
	if r := f.search(SearchQuery{Q: "alpha"}); len(r.Hits) != 0 {
		t.Fatalf("标题旧词必须被回源校验挡掉: %v", ids(r))
	}
}

// 归属变了而索引还没跟上：词条还在旧范围里，命中必须按「现在的归属」再核一遍，不能越权交给旧范围的调用方。
func TestSearchLiveOwnershipHidesStaleScope(t *testing.T) {
	f := newSearchFix(t)
	pa := f.project("alpha", "wf-a")
	pb := f.project("beta", "wf-b")
	doc := f.doc("wf-a", pa.ID, "迁移的文档", "归属检验正文")
	f.sync()
	if r := f.search(SearchQuery{Q: "归属检验", ProjectID: pa.ID}); len(r.Hits) != 1 {
		t.Fatalf("初始在 alpha: %v", ids(r))
	}
	// 绕过回调把文档挪到 beta，索引还带着 alpha 的范围词条
	f.must(f.st.db.Exec("UPDATE project_docs SET project_id = ?, workflow_id = ? WHERE id = ?", pb.ID, "wf-b", doc.ID).Error)
	if r := f.search(SearchQuery{Q: "归属检验", ProjectID: pa.ID}); len(r.Hits) != 0 {
		t.Fatalf("文档已不在 alpha，旧范围的调用方不能再看到: %v", ids(r))
	}
	f.sync()
	if r := f.search(SearchQuery{Q: "归属检验", ProjectID: pb.ID}); len(r.Hits) != 1 {
		t.Fatalf("对账后 beta 应能看到: %v", ids(r))
	}
}

// 项目范围里五类内容混在一条候选流里：整体按「越新越靠前」排，各类型各按自己的主人范围可见。
func TestSearchProjectScopeInterleavesKindsByRecency(t *testing.T) {
	f := newSearchFix(t)
	pa := f.project("alpha", "wf-a")
	pb := f.project("beta", "wf-b")
	f.group("g-a", "alpha 群", "alpha", "wf-a")
	f.group("g-b", "beta 群", "beta", "wf-b")

	const word = "交织检验词汇"
	tick := func() { time.Sleep(2 * time.Millisecond) } // 索引的 rowid 按写入时间分配：拉开间隔才有确定的先后
	d := f.doc("wf-a", pa.ID, "我的文档", word)
	f.sync()
	tick()
	f.doc("wf-b", pb.ID, "别人的文档", word)
	f.sync()
	tick()
	tk := f.task("wf-a", ProjectBoardKey(pa.ID), "我的任务", word)
	f.sync()
	tick()
	f.task("wf-b", ProjectBoardKey(pb.ID), "别人的任务", word)
	f.sync()
	tick()
	cf := f.confirm("wf-a", "我的确认项", word)
	f.sync()
	tick()
	f.confirm("wf-b", "别人的确认项", word)
	f.sync()
	tick()
	ss := f.session("wf-a", "我的会话", word)
	f.sync()
	tick()
	f.session("wf-b", "别人的会话", word)
	f.sync()
	tick()
	ch := f.chat("g-a", "wf-a", word)
	f.sync()
	tick()
	f.chat("g-b", "wf-b", word)
	f.sync()

	// 顺序：群消息 > 会话 > 确认项 > 任务 > 文档（别的项目的那五条都不在）
	order := []string{ref("chat", ch.ID), "session:" + ss.ID, ref("confirm", cf.ID), ref("task", tk.ID), ref("doc", d.ID)}
	r := f.search(SearchQuery{Q: word, ProjectID: pa.ID, Limit: 50})
	if fmt.Sprint(ids(r)) != fmt.Sprint(order) {
		t.Fatalf("五类内容应按新近顺序交织，且只含本项目\n got  %v\n want %v", ids(r), order)
	}

	// 只要其中两类：顺序不变，别的类型不出现
	r = f.search(SearchQuery{Q: word, ProjectID: pa.ID, Kinds: []string{"doc", "chat"}, Limit: 50})
	if fmt.Sprint(ids(r)) != fmt.Sprint([]string{ref("chat", ch.ID), ref("doc", d.ID)}) {
		t.Fatalf("只要文档与群消息: %v", ids(r))
	}

	// 不限范围时，两个项目的都在，同样按新近顺序
	r = f.search(SearchQuery{Q: word, Limit: 50})
	if len(r.Hits) != 10 {
		t.Fatalf("全库应有十条: %v", ids(r))
	}
	for i := 1; i < len(r.Hits); i++ {
		if r.Hits[i-1].rowID < r.Hits[i].rowID {
			t.Fatalf("全库结果必须按新近倒序: %v", ids(r))
		}
	}
}

// 扫描量触顶时翻页不重不漏：命中率很低的区段（大量已归档文档被校验丢弃）夹在好内容之间，小页 + 小扫描上限逐页跟着游标翻，
// 取到的集合与顺序必须和不限扫描量时完全一致。
func TestSearchTruncatedPagingNeverDuplicatesOrSkips(t *testing.T) {
	f := newSearchFix(t)
	const word = "翻页检验词汇"
	create := func(n int, make func(i int)) {
		for i := 0; i < n; i++ {
			make(i)
			time.Sleep(time.Millisecond)
		}
	}
	create(4, func(i int) { f.task("wf-a", WorkflowBoardKey("wf-a"), fmt.Sprintf("早期任务 %d", i), word) })
	create(14, func(i int) { // 一大段已归档文档：默认被过滤，校验后丢弃
		d := f.doc("wf-a", 0, fmt.Sprintf("归档 %d", i), word)
		f.must(f.st.db.Model(&model.ProjectDoc{}).Where("id = ?", d.ID).Update("status", model.DocStatusArchived).Error)
	})
	create(4, func(i int) { f.confirm("wf-a", fmt.Sprintf("中期确认 %d", i), word) })
	create(14, func(i int) {
		d := f.doc("wf-a", 0, fmt.Sprintf("再归档 %d", i), word)
		f.must(f.st.db.Model(&model.ProjectDoc{}).Where("id = ?", d.ID).Update("status", model.DocStatusArchived).Error)
	})
	create(4, func(i int) { f.doc("wf-a", 0, fmt.Sprintf("近期文档 %d", i), word) })
	f.sync()

	want := ids(f.search(SearchQuery{Q: word, Limit: 100}))
	if len(want) != 12 {
		t.Fatalf("基准应有 12 条（任务、确认项、文档各 4 条）: %v", want)
	}

	oldBatch, oldCap := searchScanBatch, searchScanCap
	searchScanBatch, searchScanCap = 4, 8
	t.Cleanup(func() { searchScanBatch, searchScanCap = oldBatch, oldCap })

	for _, limit := range []int{1, 2, 3, 5} {
		var got []string
		cursor := ""
		truncatedPages := 0
		for pages := 0; pages < 200; pages++ {
			r := f.search(SearchQuery{Q: word, Limit: limit, Cursor: cursor})
			if r.Truncated {
				truncatedPages++
			}
			got = append(got, ids(r)...)
			if r.NextCursor == "" {
				break
			}
			cursor = r.NextCursor
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("limit=%d 逐页翻到底应与基准一致\n got  %v\n want %v", limit, got, want)
		}
		if truncatedPages == 0 {
			t.Fatalf("limit=%d：测试没有走到扫描量触顶的分支（调整数据或上限）", limit)
		}
	}
}

// 范围与类型限定要进到 FTS5 的查询里（而不是靠事后过滤）：别的项目、别的类型的大量候选不能挤占扫描量。
func TestSearchScopeAndKindRestrictionsPruneCandidates(t *testing.T) {
	oldBatch, oldCap := searchScanBatch, searchScanCap
	searchScanBatch, searchScanCap = 5, 10
	t.Cleanup(func() { searchScanBatch, searchScanCap = oldBatch, oldCap })

	f := newSearchFix(t)
	pa := f.project("alpha", "wf-a")
	pb := f.project("beta", "wf-b")
	mine := f.doc("wf-a", pa.ID, "我的文档", "挤占检验词汇")
	time.Sleep(3 * time.Millisecond)
	for i := 0; i < 40; i++ { // 都比我的文档新：不限定范围 / 类型就会先被扫到
		f.doc("wf-b", pb.ID, fmt.Sprintf("别人的文档 %d", i), "挤占检验词汇")
		f.task("wf-b", ProjectBoardKey(pb.ID), fmt.Sprintf("别人的任务 %d", i), "挤占检验词汇")
		time.Sleep(time.Millisecond)
	}
	f.sync() // 只搜某一类时查询只同步那一类：先把别的类型也都建进索引，才构成「挤占」
	r := f.search(SearchQuery{Q: "挤占检验词汇", ProjectID: pa.ID, Limit: 1})
	if len(r.Hits) != 1 || r.Hits[0].Ref != fmt.Sprint(mine.ID) || r.Truncated {
		t.Fatalf("按项目限定后，别的项目的候选不应挤占扫描量: %+v", r)
	}

	// 类型限定：只要文档，不能被更新的任务候选挤占
	for i := 0; i < 40; i++ {
		f.task("wf-a", ProjectBoardKey(pa.ID), fmt.Sprintf("更新的任务 %d", i), "挤占检验词汇")
		time.Sleep(time.Millisecond)
	}
	f.sync()
	r = f.search(SearchQuery{Q: "挤占检验词汇", ProjectID: pa.ID, Kinds: []string{"doc"}, Limit: 1})
	if len(r.Hits) != 1 || r.Hits[0].Kind != "doc" || r.Truncated {
		t.Fatalf("按类型限定后，别的类型的候选不应挤占扫描量: %+v", r)
	}
}

// ---- 范围与归档 ----

func TestSearchScopeProjectAndWorkflow(t *testing.T) {
	f := newSearchFix(t)
	pa := f.project("alpha", "wf-a1", "wf-a2")
	pb := f.project("beta", "wf-b1")

	docA := f.doc("wf-a1", pa.ID, "发布流程", "alpha 的发布流程说明")
	docB := f.doc("wf-b1", pb.ID, "发布流程", "beta 的发布流程说明")
	docLoose := f.doc("wf-a1", 0, "发布流程草稿", "没有并入项目的老文档")
	taskA := f.task("wf-a2", ProjectBoardKey(pa.ID), "发布流程任务", "")
	taskB := f.task("wf-b1", ProjectBoardKey(pb.ID), "发布流程任务", "")
	taskSolo := f.task("wf-a1", WorkflowBoardKey("wf-a1"), "发布流程独立板任务", "")
	cfA := f.confirm("wf-a1", "发布流程确认", "")
	cfB := f.confirm("wf-b1", "发布流程确认", "")
	ssA := f.session("wf-a2", "发布流程汇报", "")
	ssB := f.session("wf-b1", "发布流程汇报", "")
	f.group("grp:cc000001", "alpha 群", strconv.Itoa(int(pa.ID)), "wf-a1")
	f.group("grp:cc000002", "beta 群", "beta", "wf-b1")
	f.group("grp:cc000003", "跨项目群", "", "wf-a2", "wf-b1")
	f.group("grp:cc000004", "无关群", "", "wf-zzz")
	chA := f.chat("grp:cc000001", "wf-a1", "发布流程第一条")
	chB := f.chat("grp:cc000002", "wf-b1", "发布流程第二条")
	chX := f.chat("grp:cc000003", "wf-b1", "发布流程第三条")
	chN := f.chat("grp:cc000004", "wf-zzz", "发布流程第四条")

	all := f.search(SearchQuery{Q: "发布流程", Limit: 100})
	if len(all.Hits) < 14 {
		t.Fatalf("全库应命中全部: %d %v", len(all.Hits), ids(all))
	}

	inA := f.search(SearchQuery{Q: "发布流程", ProjectID: pa.ID, Limit: 100})
	// 项目 alpha：自己的文档（项目内）、板与工作流的任务、工作流的确认项与会话、绑定与成员的群
	wantA := []string{ref("doc", docA.ID), ref("task", taskA.ID), ref("task", taskSolo.ID), ref("confirm", cfA.ID),
		"session:" + ssA.ID, ref("chat", chA.ID), ref("chat", chX.ID)}
	if !sameSet(ids(inA), wantA...) {
		t.Fatalf("项目 alpha 的范围不对\n got  %v\n want %v", sortedIDs(inA), wantA)
	}
	for _, bad := range []string{ref("doc", docB.ID), ref("doc", docLoose.ID), ref("task", taskB.ID), ref("confirm", cfB.ID),
		"session:" + ssB.ID, ref("chat", chB.ID), ref("chat", chN.ID)} {
		for _, got := range ids(inA) {
			if got == bad {
				t.Errorf("越权: 项目 alpha 的结果里出现了 %s", bad)
			}
		}
	}

	// 单个工作流范围：它自己的文档（按工作流）、任务、确认项、会话，以及它是成员的群
	inW := f.search(SearchQuery{Q: "发布流程", WorkflowID: "wf-a1", Limit: 100})
	wantW := []string{ref("doc", docA.ID), ref("doc", docLoose.ID), ref("task", taskSolo.ID), ref("confirm", cfA.ID), ref("chat", chA.ID)}
	if !sameSet(ids(inW), wantW...) {
		t.Fatalf("工作流范围不对\n got  %v\n want %v", sortedIDs(inW), wantW)
	}

	// 没有任何工作流 / 群的项目：失败闭合，没有结果（不会退化成全库）
	empty := model.Project{Slug: "empty", Name: "empty"}
	f.must(f.st.db.Create(&empty).Error)
	if r := f.search(SearchQuery{Q: "发布流程", ProjectID: empty.ID}); len(r.Hits) != 0 {
		t.Fatalf("空项目不应命中任何东西: %v", ids(r))
	}
	// 范围参数冲突 / 不存在
	if _, err := f.st.Search(f.ctx, SearchQuery{Q: "发布流程", ProjectID: pa.ID, WorkflowID: "wf-a1"}); err == nil {
		t.Fatal("project_id 与 workflow_id 同时给应报错")
	}
	if _, err := f.st.Search(f.ctx, SearchQuery{Q: "发布流程", ProjectID: 99999}); err == nil {
		t.Fatal("不存在的项目应报错")
	}
}

func TestSearchArchivedFilter(t *testing.T) {
	f := newSearchFix(t)
	live := f.doc("wf-a", 0, "活跃文档", "关于迁移的讨论")
	old := f.doc("wf-a", 0, "归档文档", "关于迁移的旧讨论")
	f.must(f.st.db.Model(&model.ProjectDoc{}).Where("id = ?", old.ID).Update("status", model.DocStatusArchived).Error)
	ssLive := f.session("wf-a", "活跃会话", "迁移的现状")
	ssOld := f.session("wf-a", "旧会话", "迁移的历史")
	f.must(f.st.db.Model(&model.FeedbackSession{}).Where("id = ?", ssOld.ID).Update("status", "archived").Error)
	f.group("grp:dd000001", "活跃群", "", "wf-a")
	f.group("grp:dd000002", "归档群", "", "wf-a")
	chLive := f.chat("grp:dd000001", "wf-a", "迁移进展")
	chOld := f.chat("grp:dd000002", "wf-a", "迁移旧事")
	now := time.Now()
	f.must(f.st.db.Model(&model.Conversation{}).Where("id = ?", "grp:dd000002").Update("archived_at", &now).Error)

	def := f.search(SearchQuery{Q: "迁移"})
	if !sameSet(ids(def), ref("doc", live.ID), "session:"+ssLive.ID, ref("chat", chLive.ID)) {
		t.Fatalf("默认不含已归档: %v", ids(def))
	}
	inc := f.search(SearchQuery{Q: "迁移", IncludeArchived: true})
	if !sameSet(ids(inc), ref("doc", live.ID), ref("doc", old.ID), "session:"+ssLive.ID, "session:"+ssOld.ID, ref("chat", chLive.ID), ref("chat", chOld.ID)) {
		t.Fatalf("含已归档: %v", ids(inc))
	}
	for _, h := range inc.Hits {
		if (h.Ref == fmt.Sprint(old.ID) && h.Kind == "doc") && !h.Archived {
			t.Errorf("已归档文档应带 Archived 标记")
		}
	}
}

// ---- 排序与分页 ----

func TestSearchTitleTierAndPagination(t *testing.T) {
	// 两种建立顺序：标题命中的文档比正文命中的新 / 旧。标题命中永远排在前面，翻页跨过层级时不重不漏。
	for _, titleFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("titleFirst=%v", titleFirst), func(t *testing.T) {
			f := newSearchFix(t)
			var wantTitle, wantBody []string
			makeBody := func() {
				for i := 0; i < 12; i++ {
					d := f.doc("wf-a", 0, fmt.Sprintf("杂项 %d", i), "正文里提到了迁移方案的细节")
					wantBody = append(wantBody, ref("doc", d.ID))
					time.Sleep(2 * time.Millisecond)
				}
			}
			makeTitle := func() {
				for i := 0; i < 9; i++ {
					d := f.doc("wf-a", 0, fmt.Sprintf("迁移方案 %d", i), "无关")
					wantTitle = append(wantTitle, ref("doc", d.ID))
					time.Sleep(2 * time.Millisecond)
				}
			}
			if titleFirst {
				makeTitle()
				makeBody()
			} else {
				makeBody()
				makeTitle()
			}
			// 反向排：越新越靠前
			rev := func(s []string) []string {
				out := make([]string, len(s))
				for i, v := range s {
					out[len(s)-1-i] = v
				}
				return out
			}
			want := append(rev(wantTitle), rev(wantBody)...)

			full := f.search(SearchQuery{Q: "迁移方案", Limit: 100})
			if fmt.Sprint(ids(full)) != fmt.Sprint(want) {
				t.Fatalf("全量顺序不对（标题命中优先，同层越新越靠前）\n got  %v\n want %v", ids(full), want)
			}
			for i, h := range full.Hits {
				if h.TitleMatch != (i < len(wantTitle)) {
					t.Errorf("命中 %d 的 TitleMatch=%v 不对", i, h.TitleMatch)
				}
			}

			// 逐页翻：不重不漏，页大小不整除也一样
			for _, size := range []int{1, 4, 7, 21, 50} {
				var collected []string
				cursor := ""
				for pages := 0; pages < 100; pages++ {
					r := f.search(SearchQuery{Q: "迁移方案", Limit: size, Cursor: cursor})
					collected = append(collected, ids(r)...)
					if r.NextCursor == "" {
						break
					}
					cursor = r.NextCursor
				}
				if fmt.Sprint(collected) != fmt.Sprint(want) {
					t.Fatalf("页大小 %d 翻页结果与全量不一致\n got  %v\n want %v", size, collected, want)
				}
			}
			if _, err := f.st.Search(f.ctx, SearchQuery{Q: "迁移方案", Cursor: "bogus"}); err == nil {
				t.Fatal("无效游标应报错")
			}
		})
	}
}

// 宽泛查询扫描量触顶时要明确告诉调用方「结果可能不全」，而不是悄悄少给。
func TestSearchScanCapMarksTruncated(t *testing.T) {
	oldBatch, oldCap := searchScanBatch, searchScanCap
	searchScanBatch, searchScanCap = 5, 10
	t.Cleanup(func() { searchScanBatch, searchScanCap = oldBatch, oldCap })

	f := newSearchFix(t)
	for i := 0; i < 30; i++ {
		d := f.doc("wf-a", 0, fmt.Sprintf("旧文档 %d", i), "宽泛词汇出现在这里")
		f.must(f.st.db.Model(&model.ProjectDoc{}).Where("id = ?", d.ID).Update("status", model.DocStatusArchived).Error)
		time.Sleep(time.Millisecond)
	}
	live := f.doc("wf-a", 0, "唯一活跃的", "宽泛词汇也出现在这里")
	// 活跃文档最新，排在最前：先扫到它；满页，没有触顶标记
	if r := f.search(SearchQuery{Q: "宽泛词汇", Limit: 1}); len(r.Hits) != 1 || r.Truncated {
		t.Fatalf("最新的活跃文档应在扫描量内被找到，满页不标记触顶: %+v", r)
	}
	// 让活跃文档变成最老的：前面的已归档候选先被扫到，扫描量触顶
	f.must(f.st.db.Exec("UPDATE project_docs SET updated_at = ? WHERE id = ?", time.Now().Add(-48*time.Hour), live.ID).Error)
	f.must(f.st.RebuildSearchIndex(f.ctx))
	r := f.search(SearchQuery{Q: "宽泛词汇", Limit: 1})
	if !r.Truncated || len(r.Hits) != 0 || r.NextCursor == "" {
		t.Fatalf("候选全被归档过滤、扫描量触顶时应标记 Truncated 并给出续扫游标: %+v", r)
	}
	// 顺着游标续扫，最终能找到那篇活跃文档，不会因为触顶而永远漏掉
	found := false
	cursor := r.NextCursor
	for i := 0; i < 20 && cursor != ""; i++ {
		next := f.search(SearchQuery{Q: "宽泛词汇", Limit: 1, Cursor: cursor})
		if len(next.Hits) == 1 && next.Hits[0].Ref == fmt.Sprint(live.ID) {
			found = true
			break
		}
		cursor = next.NextCursor
	}
	if !found {
		t.Fatal("顺着续扫游标应能找到被候选淹没的活跃文档")
	}
	// 含已归档时没有被过滤的，照常返回
	if r := f.search(SearchQuery{Q: "宽泛词汇", Limit: 1, IncludeArchived: true}); len(r.Hits) != 1 || r.Truncated {
		t.Fatalf("含已归档应有结果: %+v", r)
	}
}

func TestSearchTooShortAndBadKinds(t *testing.T) {
	f := newSearchFix(t)
	f.doc("wf-a", 0, "群", "一个字")
	if r := f.search(SearchQuery{Q: "群"}); !r.TooShort || len(r.Hits) != 0 {
		t.Fatalf("单个汉字不可走索引: %+v", r)
	}
	if r := f.search(SearchQuery{Q: "  ，。 "}); !r.TooShort {
		t.Fatalf("纯标点不可走索引: %+v", r)
	}
	if _, err := f.st.Search(f.ctx, SearchQuery{Q: "归档", Kinds: []string{"nope"}}); err == nil {
		t.Fatal("未知类型应报错")
	}
	if r := f.search(SearchQuery{Q: "归档", Kinds: []string{" DOC ", ""}}); len(r.Hits) != 0 {
		t.Fatalf("类型名应忽略大小写与空白: %+v", r)
	}
}

// 翻页游标只认「t:<正整数>」「b:<正整数>」，其余一律报错（不能悄悄当成第一页）。
func TestSearchRejectsMalformedCursors(t *testing.T) {
	f := newSearchFix(t)
	f.doc("wf-a", 0, "游标", "游标测试内容")
	for _, bad := range []string{"zz", "x:12", "t:", "b:", "t:abc", "t:0", "t:-5", "tt:1", "t12"} {
		if _, err := f.st.Search(f.ctx, SearchQuery{Q: "游标", Cursor: bad}); err == nil {
			t.Fatalf("非法游标 %q 应报错", bad)
		}
	}
	for _, ok := range []string{"", "t:9999999999", "b:1"} {
		if _, err := f.st.Search(f.ctx, SearchQuery{Q: "游标", Cursor: ok}); err != nil {
			t.Fatalf("合法游标 %q 不应报错: %v", ok, err)
		}
	}
}

// 每页条数有上限（超过按上限给），不给就用默认值：一次请求不能把整库扫出去。
func TestSearchPageSizeIsCapped(t *testing.T) {
	f := newSearchFix(t)
	for i := 0; i < searchMaxLimit+5; i++ {
		f.doc("wf-a", 0, fmt.Sprintf("分页上限 %d", i), "分页上限测试内容")
	}
	r := f.search(SearchQuery{Q: "分页上限", Limit: searchMaxLimit * 10})
	if len(r.Hits) != searchMaxLimit || r.NextCursor == "" {
		t.Fatalf("limit 超过上限应按 %d 给并带续翻游标: 命中 %d，游标 %q", searchMaxLimit, len(r.Hits), r.NextCursor)
	}
	if r := f.search(SearchQuery{Q: "分页上限"}); len(r.Hits) != searchDefaultLimit {
		t.Fatalf("不给 limit 应用默认的 %d 条，得到 %d", searchDefaultLimit, len(r.Hits))
	}
}

// 校验阶段自己也按类型过滤：FTS 表达式之外的第二道防线。混着类型的候选交进来，不在要查的类型里的不出现。
func TestSearchVerifyBatchFiltersKindsItself(t *testing.T) {
	f := newSearchFix(t)
	d := f.doc("wf-a", 0, "第二道防线", "共同词汇出现在这里")
	w := f.task("wf-a", "wf-a", "第二道防线任务", "共同词汇出现在这里")
	f.sync()
	var ents []model.SearchEntry
	f.must(f.st.db.Where("(kind = ? AND ref = ?) OR (kind = ? AND ref = ?)",
		SearchKindDoc, strconv.FormatUint(uint64(d.ID), 10), SearchKindTask, strconv.FormatUint(uint64(w.ID), 10)).Find(&ents).Error)
	if len(ents) != 2 {
		t.Fatalf("文档与任务都应有索引条目，得到 %d 条", len(ents))
	}
	rowids := make([]int64, 0, len(ents))
	for _, en := range ents {
		rowids = append(rowids, en.FTSRowID)
	}
	scope := &searchScopeSets{workflows: map[string]bool{}, groups: map[string]bool{}} // 不限范围
	got, err := f.st.search.verifyBatch(f.ctx, search.NewPlan("共同词汇"), scope, map[string]bool{SearchKindDoc: true}, false, false, rowids)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Kind != SearchKindDoc {
		t.Fatalf("只要文档时，候选里的任务不应出现: %+v", got)
	}
}

// ---- 作废条目、rowid 与重建 ----

func TestSearchStaleEntriesAndRebuild(t *testing.T) {
	f := newSearchFix(t)
	doc := f.doc("wf-a", 0, "标题", "第零版内容 关键词甲")
	f.sync()
	for i := 1; i <= 5; i++ {
		doc.Body = fmt.Sprintf("第%d版内容 关键词甲", i)
		f.must(f.st.db.Save(&doc).Error)
		f.sync()
	}
	st := f.status()
	if st.Stale != 5 {
		t.Fatalf("五次改动应留下 5 个作废条目: %+v", st)
	}
	if r := f.search(SearchQuery{Q: "关键词甲"}); len(r.Hits) != 1 {
		t.Fatalf("作废条目不应重复出现: %v", ids(r))
	}
	if r := f.search(SearchQuery{Q: "第零版内容"}); len(r.Hits) != 0 {
		t.Fatalf("旧版本文本不应命中: %v", ids(r))
	}

	f.must(f.st.RebuildSearchIndex(f.ctx))
	st = f.status()
	if st.Stale != 0 || st.Kinds[0].Indexed != 1 || st.Building {
		t.Fatalf("重建后应清掉作废条目且回填完成: %+v", st)
	}
	if r := f.search(SearchQuery{Q: "关键词甲"}); !sameSet(ids(r), ref("doc", doc.ID)) {
		t.Fatalf("重建后仍能搜到: %v", ids(r))
	}
}

func TestSearchRowIDsAreUniqueAndNeverReused(t *testing.T) {
	f := newSearchFix(t)
	stamp := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	// 同一毫秒里进来一批行：探测必须给出互不相同的 rowid
	var docs []model.ProjectDoc
	for i := 0; i < 60; i++ {
		d := f.doc("wf-a", 0, fmt.Sprintf("同刻文档 %d", i), "内容")
		docs = append(docs, d)
	}
	f.must(f.st.db.Exec("UPDATE project_docs SET updated_at = ?", stamp).Error)
	f.must(f.st.RebuildSearchIndex(f.ctx))

	var rowids []int64
	f.must(f.st.db.Model(&model.SearchEntry{}).Order("fts_rowid").Pluck("fts_rowid", &rowids).Error)
	if len(rowids) != 60 {
		t.Fatalf("应有 60 个条目: %d", len(rowids))
	}
	for i := 1; i < len(rowids); i++ {
		if rowids[i] == rowids[i-1] {
			t.Fatalf("rowid 重复: %d", rowids[i])
		}
	}
	base := stamp.UnixMilli() << 12
	if rowids[0] < base || rowids[len(rowids)-1] >= base+4096 {
		t.Fatalf("rowid 应落在该毫秒的基数附近: first=%d last=%d base=%d", rowids[0], rowids[len(rowids)-1], base)
	}

	// 编辑一行：它旧的 rowid 进作废表，之后不管怎么分配都不会再给出这个值。
	var before model.SearchEntry
	f.must(f.st.db.Where("kind = ? AND ref = ?", "doc", fmt.Sprint(docs[0].ID)).Take(&before).Error)
	docs[0].Body = "改了内容"
	f.must(f.st.db.Save(&docs[0]).Error)
	f.sync()
	var after model.SearchEntry
	f.must(f.st.db.Where("kind = ? AND ref = ?", "doc", fmt.Sprint(docs[0].ID)).Take(&after).Error)
	if after.FTSRowID == before.FTSRowID {
		t.Fatal("内容变了必须换新 rowid")
	}
	var staleN int64
	f.must(f.st.db.Model(&model.SearchStale{}).Where("fts_rowid = ?", before.FTSRowID).Count(&staleN).Error)
	if staleN != 1 {
		t.Fatalf("旧 rowid 应进作废表: %d", staleN)
	}
	e := f.st.search
	e.rowHint = map[int64]int64{} // 清掉内存里的提示：下面完全靠表里的探测
	for i := 0; i < 80; i++ {
		var got int64
		f.must(f.st.db.Transaction(func(tx *gorm.DB) error {
			e.mu.Lock()
			defer e.mu.Unlock()
			v, err := e.allocRowID(tx, stamp)
			got = v
			return err
		}))
		if got == before.FTSRowID {
			t.Fatalf("已作废的 rowid %d 被重新分配了", got)
		}
		// 占住它，让下一次探测继续往后
		f.must(f.st.db.Create(&model.SearchStale{FTSRowID: got}).Error)
	}
}

// ---- 开关 ----

func TestSearchDisableAndReenable(t *testing.T) {
	f := newSearchFix(t)
	d1 := f.doc("wf-a", 0, "开关测试一", "内容甲")
	f.sync()
	if !f.st.SearchIndexEnabled() {
		t.Fatal("默认应开启")
	}

	f.must(f.st.SetSearchIndexEnabled(f.ctx, false))
	if f.st.SearchIndexEnabled() {
		t.Fatal("关闭后应不在工作")
	}
	if _, err := f.st.Search(f.ctx, SearchQuery{Q: "开关测试"}); !IsSearchUnavailable(err) {
		t.Fatalf("关闭后 Search 应返回不可用: %v", err)
	}
	// 关闭期间的写入：不标脏
	d2 := f.doc("wf-a", 0, "开关测试二", "内容乙")
	f.must(f.st.db.Delete(&model.ProjectDoc{}, d1.ID).Error)
	f.st.search.dirtyMu.Lock()
	pending := len(f.st.search.dirty) + len(f.st.search.unknown)
	f.st.search.dirtyMu.Unlock()
	if pending != 0 {
		t.Fatalf("关闭期间不应记录脏行: %d", pending)
	}
	if st := f.status(); st.Available || st.Reason != "disabled" {
		t.Fatalf("关闭后状态应是 disabled: %+v", st)
	}

	// 重新打开：关闭期间的新增与删除由对账补齐
	f.must(f.st.SetSearchIndexEnabled(f.ctx, true))
	r := f.search(SearchQuery{Q: "开关测试"})
	if !sameSet(ids(r), ref("doc", d2.ID)) {
		t.Fatalf("重新打开后应补齐关闭期间的变化: %v", ids(r))
	}
}

func TestSearchEnvSwitchForcesOff(t *testing.T) {
	t.Setenv(searchEnvSwitch, "off")
	f := newSearchFix(t)
	if f.st.SearchIndexEnabled() {
		t.Fatal("环境变量关闭时索引不应工作")
	}
	if _, err := f.st.Search(f.ctx, SearchQuery{Q: "归档"}); !IsSearchUnavailable(err) {
		t.Fatalf("应返回不可用: %v", err)
	}
	err := f.st.SetSearchIndexEnabled(f.ctx, true)
	var u *SearchUnavailableError
	if !errors.As(err, &u) || u.Reason != "env_off" {
		t.Fatalf("环境变量强制关闭时设置里打开应被拒绝: %v", err)
	}
	if st := f.status(); st.Reason != "env_off" || st.Available {
		t.Fatalf("状态应是 env_off: %+v", st)
	}
	// 业务写入照常工作，什么也不索引
	f.doc("wf-a", 0, "不受影响", "写入正常")
}

// 索引文本约定的版本变了（升级后规则不同）：旧索引整体作废，重新回填后才可用。
func TestSearchSchemaVersionMismatchResets(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/s.db"
	st, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	f := &searchFix{t: t, st: st, ctx: context.Background()}
	doc := f.doc("wf-a", 0, "版本测试", "内容")
	f.sync()
	if r := f.search(SearchQuery{Q: "版本测试"}); len(r.Hits) != 1 {
		t.Fatalf("初始应可搜: %v", ids(r))
	}
	f.must(st.search.setState(f.ctx, searchStateVersion, "0")) // 模拟旧版本留下的索引
	f.must(st.Close())

	st2, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	f2 := &searchFix{t: t, st: st2, ctx: context.Background()}
	status := f2.status()
	if status.Kinds[0].Indexed != 0 || !status.Building {
		t.Fatalf("版本不一致应清空索引并进入建立中: %+v", status)
	}
	if r := f2.search(SearchQuery{Q: "版本测试"}); len(r.Hits) != 0 || !r.Building {
		t.Fatalf("回填之前搜不到，并标注建立中: %+v", r)
	}
	f2.sync()
	if r := f2.search(SearchQuery{Q: "版本测试"}); !sameSet(ids(r), ref("doc", doc.ID)) || r.Building {
		t.Fatalf("回填之后应可搜: %+v", r)
	}
	if got := st2.search.getState(f2.ctx, searchStateVersion); got != strconv.Itoa(search.SchemaVersion) {
		t.Fatalf("版本应更新到当前: %q", got)
	}
}

// ---- 后台协程 ----

func TestSearchWorkerCatchesUpAndStops(t *testing.T) {
	f := newSearchFix(t)
	for i := 0; i < 30; i++ {
		f.doc("wf-a", 0, fmt.Sprintf("历史文档 %d", i), "回填内容")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// 生产里启动对账要等 45 秒（错开热更后的第一批请求，见 searchStartDelay）；测试把它缩短，必须在启动协程之前设置。
	f.st.search.startDelay = 200 * time.Millisecond
	f.st.StartSearchIndexer(ctx)
	f.st.StartSearchIndexer(ctx) // 幂等

	// 启动对账（延迟一小会儿后）把 30 篇历史文档补齐。
	deadline := time.Now().Add(15 * time.Second)
	for {
		st := f.status()
		if !st.Building && st.Kinds[0].Indexed == 30 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("启动对账没有在预期时间内完成: %+v", st)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 启动对账之后下一次周期对账在三十分钟以后：运行期间的新写入只能靠「标脏 → 防抖 → 后台处理」进索引（不调用 Search / Sync）。
	live := f.doc("wf-a", 0, "运行时文档", "实时内容")
	deadline = time.Now().Add(3 * time.Second)
	for {
		var n int64
		f.must(f.st.db.Model(&model.SearchEntry{}).Where("kind = ? AND ref = ?", "doc", fmt.Sprint(live.ID)).Count(&n).Error)
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("后台协程没有在预期时间内把新文档写进索引")
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.st.StopSearchIndexer()
	f.st.StopSearchIndexer() // 幂等
}

// 并发写入、查询与后台同步一起跑（配合 -race）：最终所有内容都能搜到，没有死锁。
func TestSearchConcurrentWritersAndReaders(t *testing.T) {
	f := newSearchFix(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.st.StartSearchIndexer(ctx)
	defer f.st.StopSearchIndexer()

	var wg sync.WaitGroup
	var mu sync.Mutex
	var created []uint
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				mu.Lock()
				n := f.next()
				mu.Unlock()
				d := model.ProjectDoc{WorkflowID: fmt.Sprintf("wf-%d", w), Seq: n, Path: fmt.Sprintf("p/%d.md", n), Title: fmt.Sprintf("并发文档 %d", n),
					Body: "并发写入的正文 共同词", Kind: "note", Status: "draft", Hash: "h", Rev: 1, CreatedBy: "human", UpdatedBy: "human"}
				if err := f.st.db.Create(&d).Error; err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				created = append(created, d.ID)
				mu.Unlock()
				if i%5 == 0 {
					_ = f.st.db.Model(&model.ProjectDoc{}).Where("id = ?", d.ID).Update("title", fmt.Sprintf("并发文档改 %d", n)).Error
				}
			}
		}(w)
	}
	for r := 0; r < 3; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := f.st.Search(f.ctx, SearchQuery{Q: "共同词", Limit: 10}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()

	res := f.search(SearchQuery{Q: "共同词", Limit: 100})
	if len(res.Hits) != len(created) {
		t.Fatalf("并发写入的 %d 篇都应能搜到, got %d", len(created), len(res.Hits))
	}
}

// ---- 展示辅助 ----

func TestSearchChatHiddenWhenGroupMissing(t *testing.T) {
	f := newSearchFix(t)
	f.group("grp:ee000001", "有群", "", "wf-a")
	ok := f.chat("grp:ee000001", "wf-a", "孤儿检验消息")
	// 消息所属的群记录没有了（例如群被清理）：无法校验可见性，按不可见处理
	f.must(f.st.db.Exec("DELETE FROM conversations WHERE id = ?", "grp:ee000001").Error)
	_ = ok
	if r := f.search(SearchQuery{Q: "孤儿检验"}); len(r.Hits) != 0 {
		t.Fatalf("找不到所属群的消息不应命中: %v", ids(r))
	}
}

func TestSearchHitFieldsPerKind(t *testing.T) {
	f := newSearchFix(t)
	d := f.doc("wf-a", 0, "字段文档", "字段检验正文")
	tk := f.task("wf-a", "w:wf-a", "字段任务", "字段检验说明")
	cf := f.confirm("wf-a", "字段确认", "字段检验问题")
	ss := f.session("wf-a", "", "字段检验汇报的第一行\n第二行")
	f.group("grp:ff000001", "字段群", "", "wf-a")
	ch := f.chat("grp:ff000001", "wf-a", "字段检验消息")

	r := f.search(SearchQuery{Q: "字段检验", Limit: 50})
	by := map[string]SearchHit{}
	for _, h := range r.Hits {
		by[h.Kind] = h
	}
	if h := by["doc"]; h.Ref != fmt.Sprint(d.ID) || h.Path != d.Path || h.Title != "字段文档" || h.Status != "draft" || h.WorkflowID != "wf-a" || h.Sub != "note" {
		t.Errorf("文档命中字段: %+v", h)
	}
	if h := by["task"]; h.Ref != fmt.Sprint(tk.ID) || h.Seq != int64(tk.Seq) || h.Status != "todo" || h.Title != "字段任务" {
		t.Errorf("任务命中字段: %+v", h)
	}
	if h := by["confirm"]; h.Ref != fmt.Sprint(cf.ID) || h.Seq != int64(cf.Seq) || h.Status != "pending" || h.Sub != "decision" {
		t.Errorf("确认项命中字段: %+v", h)
	}
	if h := by["session"]; h.Ref != ss.ID || h.Title != "字段检验汇报的第一行" || h.WorkflowID != "wf-a" {
		t.Errorf("会话命中字段（标题为空时取汇报第一行）: %+v", h)
	}
	if h := by["chat"]; h.Ref != fmt.Sprint(ch.ID) || h.ConversationID != "grp:ff000001" || h.Seq != 1 || h.Title != "字段群" || h.Actor != "wf-a" {
		t.Errorf("群消息命中字段（标题取群名）: %+v", h)
	}
	if !strings.Contains(by["doc"].Snippet, "字段检验") {
		t.Errorf("片段应含命中词: %q", by["doc"].Snippet)
	}
}
