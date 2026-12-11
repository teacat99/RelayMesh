package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 「废弃」状态与「暂缓必须写明怎么回来」（#424，Q377 a）。

// 进入暂缓必须有一条回来的路：人和智能体一视同仁；已经暂缓的任务不许把最后一条路抹掉；旧的暂缓任务不追溯。
func TestShelveNeedsResumePath(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	shelve := func(id uint, p WorkItemPatch, actor WorkActor) error {
		p.State = ptr("shelved")
		_, err := st.UpdateWorkItem(ctx, id, p, actor)
		return err
	}

	a := mustCreateWork(t, st, "w", "无路可回", nil)
	for _, actor := range []WorkActor{human, agent} {
		wantInvalid(t, shelve(a.ID, WorkItemPatch{Conclusion: ptr("先不做")}, actor), "怎么回来")
	}
	if got, _ := st.GetWorkItem(ctx, a.ID); got.State != model.WorkStateTodo || got.ClosedAt != nil {
		t.Fatalf("被拒绝的暂缓什么都不该写: %+v", got)
	}
	// 只有空白也不算一条路
	wantInvalid(t, shelve(a.ID, WorkItemPatch{ResumeWhen: ptr("  \n ")}, agent), "怎么回来")

	// 三条路任一即可：文字条件 / 前置 / 不早于。
	dep := mustCreateWork(t, st, "w", "前置", nil)
	b := mustCreateWork(t, st, "w", "靠文字条件", nil)
	c := mustCreateWork(t, st, "w", "靠前置", nil)
	d := mustCreateWork(t, st, "w", "靠不早于", nil)
	if err := shelve(b.ID, WorkItemPatch{ResumeWhen: ptr("有 Mac 环境")}, agent); err != nil {
		t.Fatal(err)
	}
	if err := shelve(c.ID, WorkItemPatch{BlockedBy: &[]string{fmt.Sprintf("#%d", dep.Seq)}}, agent); err != nil {
		t.Fatal(err)
	}
	if err := shelve(d.ID, WorkItemPatch{NotBefore: ptr("2030-01-01")}, human); err != nil {
		t.Fatal(err)
	}
	// 之前就给过条件的任务，直接置暂缓也行（条件和状态不必在同一次调用里给）。
	e := mustCreateWork(t, st, "w", "先写条件", nil)
	mustUpdate(t, st, e.ID, WorkItemPatch{ResumeWhen: ptr("等预算")}, agent)
	if err := shelve(e.ID, WorkItemPatch{}, agent); err != nil {
		t.Fatalf("已经写过恢复条件的任务可以直接暂缓: %v", err)
	}

	// 新建时直接建成暂缓，规则相同；恢复条件有长度上限。
	_, err := st.CreateWorkItem(ctx, WorkItemInput{WorkflowID: "w", Title: "新建即暂缓", State: "shelved"}, human)
	wantInvalid(t, err, "怎么回来")
	r, err := st.CreateWorkItem(ctx, WorkItemInput{WorkflowID: "w", Title: "新建即暂缓", State: "shelved", ResumeWhen: "等预算"}, human)
	if err != nil || r.Item.ResumeWhen != "等预算" || r.Item.ClosedAt == nil {
		t.Fatalf("带恢复条件的新建暂缓应成功: %+v %v", r, err)
	}
	_, err = st.CreateWorkItem(ctx, WorkItemInput{WorkflowID: "w", Title: "条件过长", ResumeWhen: strings.Repeat("长", model.WorkResumeWhenMax+1)}, human)
	wantInvalid(t, err, "恢复条件")
	if _, err := st.UpdateWorkItem(ctx, a.ID, WorkItemPatch{ResumeWhen: ptr(strings.Repeat("长", model.WorkResumeWhenMax+1))}, human); err == nil {
		t.Fatal("更新时恢复条件超长也应被拒绝")
	}

	// 已暂缓的任务：抹掉最后一条路被拒绝；还有别的路就可以抹掉这一条。
	wantInvalid(t, func() error {
		_, err := st.UpdateWorkItem(ctx, b.ID, WorkItemPatch{ResumeWhen: ptr("")}, human)
		return err
	}(), "怎么回来")
	wantInvalid(t, func() error {
		_, err := st.UpdateWorkItem(ctx, c.ID, WorkItemPatch{BlockedBy: &[]string{}}, human)
		return err
	}(), "怎么回来")
	mustUpdate(t, st, c.ID, WorkItemPatch{ResumeWhen: ptr("前置完成后再看")}, human)
	mustUpdate(t, st, c.ID, WorkItemPatch{BlockedBy: &[]string{}}, human) // 文字条件还在，清空前置可以

	// 恢复条件是计划信息，不是进展：单独改它不动 updated_at、不占时间线。
	before, _ := st.GetWorkItem(ctx, b.ID)
	res := mustUpdate(t, st, b.ID, WorkItemPatch{ResumeWhen: ptr("有 Mac 和 Xcode")}, agent)
	if !res.Changed || res.Item.ResumeWhen != "有 Mac 和 Xcode" || !res.Item.UpdatedAt.Equal(before.UpdatedAt) || len(res.Item.Updates) != len(before.Updates) {
		t.Fatalf("只改恢复条件不该算进展: changed=%v %+v", res.Changed, res.Item)
	}

	// 旧的暂缓任务（没有任何条件，不追溯）：别的改动照常通过，补上条件也可以。
	legacy := &model.WorkItem{WorkflowID: "w", Seq: 900, Title: "旧暂缓", State: model.WorkStateShelved, CreatedBy: model.WorkActorAgent}
	if err := st.db.Create(legacy).Error; err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, st, legacy.ID, WorkItemPatch{Progress: ptr("还在等")}, agent)
	mustUpdate(t, st, legacy.ID, WorkItemPatch{Title: ptr("旧暂缓（改名）")}, human)
	mustUpdate(t, st, legacy.ID, WorkItemPatch{ResumeWhen: ptr("补一条")}, human)
}

// 废弃：智能体置废弃要写结论（同「已完成」）；废弃是终点但可以重开；人不受结论约束；不能直接建出废弃的任务。
func TestAbandonedLifecycle(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	it := mustCreateWork(t, st, "w", "不做了", nil)

	_, err := st.UpdateWorkItem(ctx, it.ID, WorkItemPatch{State: ptr("abandoned")}, agent)
	wantInvalid(t, err, "已废弃")
	r, err := st.UpdateWorkItem(ctx, it.ID, WorkItemPatch{State: ptr("废弃"), Conclusion: ptr("被 #9 取代")}, agent)
	if err != nil || r.Item.State != model.WorkStateAbandoned || r.Item.ClosedAt == nil || r.Item.Conclusion != "被 #9 取代" {
		t.Fatalf("带结论的废弃应成功并记录关闭时间: %+v %v", r, err)
	}
	if r, err = st.UpdateWorkItem(ctx, it.ID, WorkItemPatch{State: ptr("abandoned")}, agent); err != nil || r.Changed {
		t.Fatalf("已废弃的任务再置废弃是空操作，不重复要结论: changed=%v err=%v", r != nil && r.Changed, err)
	}
	// 重开：回到待办，关闭时间清掉（智能体也可以重开，不要结论）。
	if r, err = st.UpdateWorkItem(ctx, it.ID, WorkItemPatch{State: ptr("todo")}, agent); err != nil || r.Item.State != model.WorkStateTodo || r.Item.ClosedAt != nil {
		t.Fatalf("废弃的任务可以重开: %+v %v", r, err)
	}

	// 人置废弃不必带结论（同「已完成」）。
	h := mustCreateWork(t, st, "w", "人废弃", nil)
	mustUpdate(t, st, h.ID, WorkItemPatch{State: ptr("abandoned")}, human)

	// 智能体不能直接建出废弃的任务；人可以（界面不走这条，但不必拦）。
	_, err = st.CreateWorkItem(ctx, WorkItemInput{WorkflowID: "w", Title: "直接废弃", State: "abandoned"}, agent)
	wantInvalid(t, err, "已废弃")
}

// 废弃的任务不进任何分母：父任务的子任务进度、模块汇总、看板总数；个数单独给出。
func TestAbandonedLeavesDenominators(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	mod := mustModule(t, st, "w", 0, "M")

	parent := mustCreateWork(t, st, "w", "父任务", func(in *WorkItemInput) { in.ModuleID = mod.ID })
	kid := func(title, state string) {
		mustCreateWork(t, st, "w", title, func(in *WorkItemInput) { in.ParentID, in.State, in.ModuleID = parent.ID, state, mod.ID })
	}
	kid("子-完成", "done")
	kid("子-待办", "todo")
	kid("子-废弃", "abandoned")

	got, err := st.GetWorkItem(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ChildTotal != 2 || got.ChildDone != 1 || got.ChildAbandoned != 1 || got.ProgressPct != 50 || got.ProgressFrom != "children" {
		t.Fatalf("详情：废弃的子任务不进分母（1/2 = 50%%），另计 1 个: total=%d done=%d abandoned=%d pct=%d/%s",
			got.ChildTotal, got.ChildDone, got.ChildAbandoned, got.ProgressPct, got.ProgressFrom)
	}
	list, err := st.ListWorkItems(ctx, WorkItemFilter{WorkflowID: "w", TopLevel: true})
	if err != nil || len(list) != 1 {
		t.Fatalf("清单应只有父任务: %v %+v", err, list)
	}
	if p := list[0]; p.ChildTotal != 2 || p.ChildDone != 1 || p.ChildAbandoned != 1 || p.ProgressPct != 50 {
		t.Fatalf("清单与详情口径一致: %+v", p)
	}

	// 模块汇总只数叶子：完成 + 待办 + 废弃 → 总数 2、废弃 1、平均进度 (100+0)/2。
	ml, err := st.ListWorkModules(ctx, "w")
	if err != nil {
		t.Fatal(err)
	}
	if s := ml.Modules[0].Stats; s.Total != 2 || s.Done != 1 || s.Todo != 1 || s.Abandoned != 1 || s.Percent != 50 || s.Open() != 1 {
		t.Fatalf("模块汇总：废弃不进总数与平均，另计个数: %+v", s)
	}

	// 看板：总数不含废弃，个数在 counts 里。
	d, err := st.WorkDigestFor(ctx, "w")
	if err != nil {
		t.Fatal(err)
	}
	if d.Total != 3 || d.Counts[model.WorkStateAbandoned] != 1 || d.Counts[model.WorkStateDone] != 1 {
		t.Fatalf("看板总数不含废弃（父 + 完成 + 待办 = 3）: total=%d counts=%v", d.Total, d.Counts)
	}

	// 关闭了很久的废弃任务，在「只看最近关闭」的清单里和完成 / 搁置一样被隐藏。
	old := mustCreateWork(t, st, "w", "很久以前废弃的", func(in *WorkItemInput) { in.State = "abandoned" })
	if err := st.db.Model(&model.WorkItem{}).Where("id = ?", old.ID).UpdateColumn("closed_at", time.Now().AddDate(0, 0, -40)).Error; err != nil {
		t.Fatal(err)
	}
	recent, err := st.ListWorkItems(ctx, WorkItemFilter{WorkflowID: "w", ClosedDays: 7})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range recent {
		if it.ID == old.ID {
			t.Fatalf("40 天前废弃的任务不该出现在最近 7 天关闭的清单里")
		}
	}
}

// 等一个已废弃的任务：前置永远不会「完成」，所以任务仍是受阻的，但被点名「前置已废弃」，不会被悄悄放行。
func TestBlockedByAbandonedIsFlagged(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	pre := mustCreateWork(t, st, "w", "前置", nil)
	other := mustCreateWork(t, st, "w", "别的前置", nil)
	waiting := mustCreateWork(t, st, "w", "等它的", func(in *WorkItemInput) {
		in.BlockedBy = []string{fmt.Sprintf("#%d", pre.Seq), fmt.Sprintf("#%d", other.Seq)}
	})
	mustUpdate(t, st, pre.ID, WorkItemPatch{State: ptr("abandoned"), Conclusion: ptr("不做了")}, agent)

	got, err := st.GetWorkItem(ctx, waiting.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.BlockedOn) != 2 || len(got.BlockedAbandoned) != 1 || got.BlockedAbandoned[0] != fmt.Sprintf("#%d", pre.Seq) || got.Ready {
		t.Fatalf("废弃的前置仍算没满足，并单独点名: blocked_on=%v abandoned=%v ready=%v", got.BlockedOn, got.BlockedAbandoned, got.Ready)
	}
	// 队列里「受阻」的理由点明出路（改前置或一并废弃）。
	items, err := st.ListWorkItems(ctx, WorkItemFilter{WorkflowID: "w", Queue: true, States: []string{"todo"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.ID == waiting.ID && (it.Queue == nil || it.Queue.Seg != model.QueueSegBlocked || !strings.Contains(it.Queue.Why, "已废弃")) {
			t.Fatalf("队列里应写明前置已废弃: %+v", it.Queue)
		}
	}
	// 改掉已废弃的前置，就只剩另一个前置在等。
	mustUpdate(t, st, waiting.ID, WorkItemPatch{BlockedBy: &[]string{fmt.Sprintf("#%d", other.Seq)}}, human)
	if got, _ = st.GetWorkItem(ctx, waiting.ID); len(got.BlockedAbandoned) != 0 || len(got.BlockedOn) != 1 {
		t.Fatalf("改掉废弃的前置后不再点名: %+v", got)
	}
}

// 暂缓盘点：可恢复（结构化条件都满足）/ 该复评（只有文字条件放久了、或前置已废弃）/ 没有任何条件（旧任务，不追溯）。
func TestShelvedWatch(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	day := 24 * time.Hour

	// 同一张板上的前置：一个已完成、一个还开着、一个已废弃。
	done := mustCreateWork(t, st, "w", "已完成的前置", nil)
	mustUpdate(t, st, done.ID, WorkItemPatch{State: ptr("done"), Conclusion: ptr("好了")}, human)
	open := mustCreateWork(t, st, "w", "还开着的前置", nil)
	dead := mustCreateWork(t, st, "w", "已废弃的前置", nil)
	mustUpdate(t, st, dead.ID, WorkItemPatch{State: ptr("abandoned"), Conclusion: ptr("不做了")}, human)
	ref := func(it *model.WorkItem) string { return fmt.Sprintf("#%d", it.Seq) }

	shelved := func(title string, mut func(*WorkItemInput)) *model.WorkItem {
		return mustCreateWork(t, st, "w", title, func(in *WorkItemInput) {
			in.State = "shelved"
			if mut != nil {
				mut(in)
			}
		})
	}
	age := func(it *model.WorkItem, d time.Duration) {
		if err := st.db.Model(&model.WorkItem{}).Where("id = ?", it.ID).UpdateColumn("updated_at", now.Add(-d)).Error; err != nil {
			t.Fatal(err)
		}
	}
	recoverable := shelved("前置都完成了", func(in *WorkItemInput) { in.BlockedBy = []string{ref(done)}; in.ResumeWhen = "再确认一下环境" })
	shelved("前置还没完成", func(in *WorkItemInput) { in.BlockedBy = []string{ref(done), ref(open)} })
	due := shelved("到点了", func(in *WorkItemInput) { in.NotBefore = "2020-01-01" })
	shelved("还没到点", func(in *WorkItemInput) { in.NotBefore = "2099-01-01" })
	stale := shelved("文字条件放久了", func(in *WorkItemInput) { in.ResumeWhen = "有 Mac 环境" })
	age(stale, 40*day)
	fresh := shelved("文字条件刚放下", func(in *WorkItemInput) { in.ResumeWhen = "有 Mac 环境" })
	age(fresh, 5*day)
	orphaned := shelved("前置被废弃了", func(in *WorkItemInput) { in.BlockedBy = []string{ref(dead)} })
	// 旧的暂缓任务：没有任何条件（#424 之前写入）。
	legacy := &model.WorkItem{WorkflowID: "w", BoardKey: "w:w", Seq: 900, Title: "旧暂缓", State: model.WorkStateShelved, CreatedBy: model.WorkActorAgent}
	if err := st.db.Create(legacy).Error; err != nil {
		t.Fatal(err)
	}
	// 派给别的工作流承接的暂缓任务（文字条件、放了 40 天）：整板盘点看得见，按「名下」盘点不算 w 的。
	away := &model.WorkItem{WorkflowID: "w", BoardKey: "w:w", Seq: 901, Title: "派出去的暂缓", State: model.WorkStateShelved, CreatedBy: model.WorkActorAgent,
		AssigneeWorkflowID: "w3", AssignedByWorkflowID: "w", ClaimState: model.WorkClaimAccepted, ResumeWhen: "等对方", UpdatedAt: now.Add(-40 * day)}
	if err := st.db.Create(away).Error; err != nil {
		t.Fatal(err)
	}
	st.db.Model(&model.WorkItem{}).Where("id = ?", away.ID).UpdateColumn("updated_at", now.Add(-40*day))
	mustCreateWork(t, st, "w2", "别的板上的任务", func(in *WorkItemInput) { in.State = "shelved"; in.ResumeWhen = "不该串到 w 的板" })

	seqs := func(list []asyncmode.ShelvedTask) []int {
		out := make([]int, 0, len(list))
		for _, it := range list {
			out = append(out, it.Seq)
		}
		return out
	}
	r := st.ShelvedWatch(ctx, "w", true, now, 10)
	if r.RecoverableTotal != 2 || fmt.Sprint(seqs(r.Recoverable)) != fmt.Sprint([]int{recoverable.Seq, due.Seq}) {
		t.Fatalf("可恢复应是「前置都完成」「到点了」两个: %+v", r.Recoverable)
	}
	if r.Recoverable[0].Why != "再确认一下环境" {
		t.Fatalf("可恢复的任务带上文字条件，供人判断: %+v", r.Recoverable[0])
	}
	if r.ReviewDueTotal != 3 || fmt.Sprint(seqs(r.ReviewDue)) != fmt.Sprint([]int{stale.Seq, orphaned.Seq, away.Seq}) {
		t.Fatalf("该复评应是「放久了的文字条件」「前置被废弃」「派出去放久了的」: %+v", r.ReviewDue)
	}
	if want := "前置 " + ref(dead) + " 已废弃"; r.ReviewDue[1].Why != want || r.ReviewDue[0].Why != "有 Mac 环境" {
		t.Fatalf("该复评的理由: %+v", r.ReviewDue)
	}
	if r.NoConditionTotal != 1 || r.NoCondition[0].Seq != legacy.Seq {
		t.Fatalf("没有任何条件的旧暂缓任务单独点名: %+v", r.NoCondition)
	}
	if r.Empty() {
		t.Fatal("Empty() 应为 false")
	}

	// limit 只截列表，总数不变。
	if r := st.ShelvedWatch(ctx, "w", true, now, 1); r.RecoverableTotal != 2 || len(r.Recoverable) != 1 {
		t.Fatalf("limit=1: %+v", r)
	}
	// 按名下盘点（口径同 trackOwnerWhere）：派给别人承接的不算 w 的；别的板上的暂缓任务不串进来。
	if r := st.ShelvedWatch(ctx, "w", false, now, 10); r.RecoverableTotal != 2 || r.ReviewDueTotal != 2 || r.NoConditionTotal != 1 {
		t.Fatalf("名下盘点不含派出去的: %+v", r)
	}
	if r := st.ShelvedWatch(ctx, "w3", false, now, 10); r.ReviewDueTotal != 1 || r.ReviewDue[0].Seq != away.Seq {
		t.Fatalf("承接者名下有它: %+v", r)
	}
	if r := st.ShelvedWatch(ctx, "w2", true, now, 10); r.RecoverableTotal != 0 || r.ReviewDueTotal != 0 || r.NoConditionTotal != 0 {
		t.Fatalf("别的板上的暂缓任务（条件刚写下，不到复评）不该出现在 w 的盘点里，w2 自己也没有要看的: %+v", r)
	}
	if r := st.ShelvedWatch(ctx, "", true, now, 10); !r.Empty() {
		t.Fatal("没有工作流编号应返回空")
	}

	// 前置一完成，「前置还没完成」那个就从等待变成可恢复；已恢复的任务不再出现在盘点里。
	mustUpdate(t, st, open.ID, WorkItemPatch{State: ptr("done"), Conclusion: ptr("也好了")}, human)
	mustUpdate(t, st, recoverable.ID, WorkItemPatch{State: ptr("doing")}, human)
	r = st.ShelvedWatch(ctx, "w", true, now, 10)
	if r.RecoverableTotal != 2 || fmt.Sprint(seqs(r.Recoverable)) == fmt.Sprint([]int{recoverable.Seq, due.Seq}) {
		t.Fatalf("恢复了一个、又有一个前置满足：仍是 2 个可恢复，但不再含已恢复的那个: %+v", r.Recoverable)
	}
}

// 子任务全被废弃 / 部分废弃时，待收口的判定与计数都不把废弃的算进去。
func TestOrphanParentsIgnoreAbandonedChildren(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	h := time.Hour

	p1 := putTrackTask(t, st, "A", 10, "doing", nil, h)
	putTrackTask(t, st, "A", 11, "done", &p1, h)
	putTrackTask(t, st, "A", 12, "abandoned", &p1, h) // 完成 + 废弃：全部完成，可以完成父任务
	p2 := putTrackTask(t, st, "A", 20, "doing", nil, h)
	putTrackTask(t, st, "A", 21, "abandoned", &p2, h) // 全废弃：Total 为 0
	p3 := putTrackTask(t, st, "A", 30, "doing", nil, h)
	putTrackTask(t, st, "A", 31, "todo", &p3, h) // 只剩一个待办，废弃的那个不挡也不算
	putTrackTask(t, st, "A", 32, "abandoned", &p3, h)

	got, total := st.OrphanParents(ctx, "A", now, 24*h, 10)
	if total != 3 || len(got) != 3 {
		t.Fatalf("三个父任务都待收口: total=%d %+v", total, got)
	}
	if o := got[0]; o.Seq != 10 || o.Kind != asyncmode.OrphanAllDone || o.Total != 1 || o.Done != 1 {
		t.Errorf("完成 + 废弃：Total 不含废弃（1/1）: %+v", o)
	}
	if o := got[1]; o.Seq != 20 || o.Kind != asyncmode.OrphanAllDone || o.Total != 0 {
		t.Errorf("全废弃：all_done 且 Total 为 0: %+v", o)
	}
	if o := got[2]; o.Seq != 30 || o.Kind != asyncmode.OrphanLastOne || o.OpenSeq != 31 || o.Total != 1 || o.Done != 0 {
		t.Errorf("只剩一个待办：废弃的子任务不算在分母里: %+v", o)
	}
}
