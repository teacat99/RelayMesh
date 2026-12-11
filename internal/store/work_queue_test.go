package store

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 队列视图（#378）：列表只有带 Queue 才附位置；位置的规则本身在 model 的向量里测，这里测「查库的输入给对了没有」——
// 规划顺序取自规划树、前置状态取自库、下一个只在本会话名下挑。

func queueOf(t *testing.T, items []model.WorkItem, title string) *model.WorkQueueEntry {
	t.Helper()
	for i := range items {
		if items[i].Title == title {
			return items[i].Queue
		}
	}
	t.Fatalf("清单里没有任务 %q", title)
	return nil
}

func wantQueue(t *testing.T, items []model.WorkItem, title, seg string, rank int, why string) {
	t.Helper()
	q := queueOf(t, items, title)
	if q == nil {
		t.Fatalf("%q 应在 %s 第 %d 位，实际没有 queue", title, seg, rank)
	}
	if q.Seg != seg || q.Rank != rank || (why != "*" && q.Why != why) {
		t.Fatalf("%q 期望 %s/%d/%q，实际 %s/%d/%q", title, seg, rank, why, q.Seg, q.Rank, q.Why)
	}
}

func TestListWorkItemsQueueIsOptIn(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()

	// 规划树：模块 A 在前、B 在后（B 下有一个功能）。
	if _, err := st.ApplyWorkPlan(ctx, "w", []WorkPlanNode{{Name: "A"}, {Name: "B", Features: []WorkPlanNode{{Name: "B1"}}}}, false); err != nil {
		t.Fatal(err)
	}
	mods, err := st.ListWorkModules(ctx, "w")
	if err != nil {
		t.Fatal(err)
	}
	idOf := map[string]uint{}
	for _, m := range mods.Modules {
		idOf[m.Path] = m.ID
	}
	create := func(title string, mut func(*WorkItemInput)) *model.WorkItem {
		return mustCreateWork(t, st, "w", title, mut)
	}
	create("功能在 B1", func(in *WorkItemInput) { in.ModuleID = idOf["B/B1"] })  // #1
	create("功能在 A", func(in *WorkItemInput) { in.ModuleID = idOf["A"] })      // #2
	create("没归类的缺陷", func(in *WorkItemInput) { in.Kind = model.WorkKindBug }) // #3
	doing := create("正在做的", nil)                                              // #4
	mustUpdate(t, st, doing.ID, WorkItemPatch{State: sp(model.WorkStateDoing)}, human)
	review := create("等拍板的", nil) // #5
	mustUpdate(t, st, review.ID, WorkItemPatch{State: sp(model.WorkStateUserReview), Progress: sp("等 Q9 拍板")}, human)
	create("被 #4 挡着的", func(in *WorkItemInput) { in.BlockedBy = []string{"#4"} })                                  // #6
	create("还没到点的", func(in *WorkItemInput) { in.NotBefore = time.Now().Add(3 * time.Hour).Format(time.RFC3339) }) // #7
	done := create("刚做完的", nil)                                                                                    // #8
	mustUpdate(t, st, done.ID, WorkItemPatch{State: sp(model.WorkStateDone), Conclusion: sp("好了")}, human)

	// 平常的列表没有 queue：与以前一致。
	plain, err := st.ListWorkItems(ctx, WorkItemFilter{WorkflowID: "w"})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range plain {
		if it.Queue != nil {
			t.Fatalf("没请求队列视图，任务 %q 不该带 queue：%+v", it.Title, it.Queue)
		}
	}

	items, err := st.ListWorkItems(ctx, WorkItemFilter{WorkflowID: "w", Queue: true})
	if err != nil {
		t.Fatal(err)
	}
	wantQueue(t, items, "没归类的缺陷", model.QueueSegNext, 1, "缺陷优先")
	wantQueue(t, items, "功能在 A", model.QueueSegNext, 2, "按规划顺序") // A 的规划顺序在 B/B1 前面
	wantQueue(t, items, "功能在 B1", model.QueueSegNext, 3, "按规划顺序")
	wantQueue(t, items, "正在做的", model.QueueSegNow, 1, "")
	wantQueue(t, items, "等拍板的", model.QueueSegWaitUser, 1, "等 Q9")
	wantQueue(t, items, "被 #4 挡着的", model.QueueSegBlocked, 1, "等 #4")
	wantQueue(t, items, "还没到点的", model.QueueSegLater, 1, "*")
	wantQueue(t, items, "刚做完的", model.QueueSegRecent, 1, "")

	// 前置做完以后，被挡着的任务进入「下一步」（按名次排在已有的三个之后）。
	mustUpdate(t, st, doing.ID, WorkItemPatch{State: sp(model.WorkStateDone), Conclusion: sp("做完")}, human)
	items, err = st.ListWorkItems(ctx, WorkItemFilter{WorkflowID: "w", Queue: true})
	if err != nil {
		t.Fatal(err)
	}
	wantQueue(t, items, "被 #4 挡着的", model.QueueSegNext, 4, "按规划顺序；等的条件已满足")
}

// 回执里的「下一个」同样跟随规划树的顺序：编号靠后但模块靠前的任务排在前面；没归类的排在所有有模块的任务之后。
func TestWorkQueueNextFollowsPlanOrder(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	if _, err := st.ApplyWorkPlan(ctx, "w", []WorkPlanNode{{Name: "先做的模块"}, {Name: "后做的模块"}}, false); err != nil {
		t.Fatal(err)
	}
	mods, err := st.ListWorkModules(ctx, "w")
	if err != nil {
		t.Fatal(err)
	}
	idOf := map[string]uint{}
	for _, m := range mods.Modules {
		idOf[m.Path] = m.ID
	}
	mustCreateWork(t, st, "w", "没归类的", nil)                                                        // #1
	mustCreateWork(t, st, "w", "后做的模块里的", func(in *WorkItemInput) { in.ModuleID = idOf["后做的模块"] }) // #2
	mustCreateWork(t, st, "w", "先做的模块里的", func(in *WorkItemInput) { in.ModuleID = idOf["先做的模块"] }) // #3

	now := time.Now()
	p, err := st.WorkQueueNext(ctx, "w", now)
	if err != nil || p == nil || p.Title != "先做的模块里的" || p.Seq != 3 {
		t.Fatalf("模块靠前的应排第一（虽然编号最大）：%+v %v", p, err)
	}
	// 它做完以后轮到「后做的模块」，没归类的永远在最后。
	mustUpdate(t, st, mustFind(t, st, "先做的模块里的").ID, WorkItemPatch{State: sp(model.WorkStateDone), Conclusion: sp("好了")}, human)
	p, err = st.WorkQueueNext(ctx, "w", now)
	if err != nil || p == nil || p.Title != "后做的模块里的" {
		t.Fatalf("第二轮应轮到后做的模块：%+v %v", p, err)
	}
}

func mustFind(t *testing.T, st *Store, title string) model.WorkItem {
	t.Helper()
	var it model.WorkItem
	if err := st.db.Where("title = ?", title).First(&it).Error; err != nil {
		t.Fatal(err)
	}
	return it
}

// 待办多到超过扫描上限时，只在编号最小的那些里挑（回执不能因为一个堆了成百上千待办的工作流而变慢）。
func TestWorkQueueNextScanCap(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	old := workQueueNextScan
	workQueueNextScan = 2
	t.Cleanup(func() { workQueueNextScan = old })

	mustCreateWork(t, st, "w", "功能一", nil)                                                     // #1
	mustCreateWork(t, st, "w", "功能二", nil)                                                     // #2
	mustCreateWork(t, st, "w", "缺陷三", func(in *WorkItemInput) { in.Kind = model.WorkKindBug }) // #3
	mustCreateWork(t, st, "w", "缺陷四", func(in *WorkItemInput) { in.Kind = model.WorkKindBug }) // #4

	p, err := st.WorkQueueNext(ctx, "w", time.Now())
	if err != nil || p == nil || p.Title != "功能一" {
		t.Fatalf("只扫编号最小的 2 条：下一个应是「功能一」（缺陷在扫描范围之外）：%+v %v", p, err)
	}
	workQueueNextScan = 500
	p, err = st.WorkQueueNext(ctx, "w", time.Now())
	if err != nil || p == nil || p.Title != "缺陷三" {
		t.Fatalf("放开上限后缺陷优先、编号小的在前：%+v %v", p, err)
	}
}

// 回执里的「下一个」只在本会话名下挑：口径同收尾门（没有指派算创建者、已指派算承接者、被拒绝回到派发者）。
func TestWorkQueueNextFollowsOwnership(t *testing.T) {
	st, ctx, _ := boardFixture(t)
	now := time.Now().Truncate(time.Second)
	mgr := managerAs("wf-1", WorkPolicyEnforce)
	dev := agentAs("wf-2", WorkPolicyEnforce)

	if p, err := st.WorkQueueNext(ctx, "wf-1", now); err != nil || p != nil {
		t.Fatalf("还没有任务时没有下一个：%+v %v", p, err)
	}

	mine := mustCreate(t, st, WorkItemInput{WorkflowID: "wf-1", Title: "我自己的功能"}, mgr)
	mustCreate(t, st, WorkItemInput{WorkflowID: "wf-1", Title: "派出去的缺陷", Kind: model.WorkKindBug, Assignee: "wf-2"}, mgr)
	mustCreate(t, st, WorkItemInput{WorkflowID: "wf-1", Title: "被前置挡着的缺陷", Kind: model.WorkKindBug, BlockedBy: []string{"#" + strconv.Itoa(mine.Seq)}}, mgr)
	mustCreate(t, st, WorkItemInput{WorkflowID: "wf-1", Title: "没到点的缺陷", Kind: model.WorkKindBug, NotBefore: now.Add(2 * time.Hour).Format(time.RFC3339)}, mgr)
	doing := mustCreate(t, st, WorkItemInput{WorkflowID: "wf-1", Title: "已经在做的缺陷", Kind: model.WorkKindBug}, mgr)
	mustUpdate(t, st, doing.ID, WorkItemPatch{State: sp(model.WorkStateDoing)}, mgr)

	// wf-1：派出去的归承接者、被挡着的与没到点的不是候选、在做的不是待办——只剩「我自己的功能」。
	p, err := st.WorkQueueNext(ctx, "wf-1", now)
	if err != nil || p == nil || p.Title != "我自己的功能" || p.Seq != mine.Seq || p.Why != "按规划顺序" {
		t.Fatalf("wf-1 的下一个应是「我自己的功能」：%+v %v", p, err)
	}
	// wf-2：只有派给它的那条缺陷，不会把 wf-1 自己的任务当成自己的下一个。
	p, err = st.WorkQueueNext(ctx, "wf-2", now)
	if err != nil || p == nil || p.Title != "派出去的缺陷" || p.Why != "缺陷优先" {
		t.Fatalf("wf-2 的下一个应是派给它的缺陷：%+v %v", p, err)
	}
	// 拿一个别的工作流来看：什么都没有。
	if p, err := st.WorkQueueNext(ctx, "wf-none", now); err != nil || p != nil {
		t.Fatalf("没有名下任务的工作流没有下一个：%+v %v", p, err)
	}

	// 到点之后，没到点的缺陷成了候选（缺陷排在功能前面），并注明条件已满足。
	p, err = st.WorkQueueNext(ctx, "wf-1", now.Add(3*time.Hour))
	if err != nil || p == nil || p.Title != "没到点的缺陷" || p.Why != "缺陷优先；等的条件已满足" {
		t.Fatalf("到点后应轮到「没到点的缺陷」：%+v %v", p, err)
	}
	// 前置做完以后，被挡着的缺陷也成了候选；两个缺陷里编号小的在前（被前置挡着的 #3 先于没到点的 #4）。
	mustUpdate(t, st, mine.ID, WorkItemPatch{State: sp(model.WorkStateDone), Conclusion: sp("好了")}, mgr)
	p, err = st.WorkQueueNext(ctx, "wf-1", now.Add(3*time.Hour))
	if err != nil || p == nil || p.Title != "被前置挡着的缺陷" {
		t.Fatalf("前置做完后应轮到「被前置挡着的缺陷」：%+v %v", p, err)
	}

	// 承接者拒绝后，那条缺陷回到派发者名下。
	var offered model.WorkItem
	if err := st.db.Where("title = ?", "派出去的缺陷").First(&offered).Error; err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, st, offered.ID, WorkItemPatch{Claim: "decline", Note: "排不开"}, dev)
	if p, err := st.WorkQueueNext(ctx, "wf-2", now); err != nil || p != nil {
		t.Fatalf("拒绝后承接者没有下一个了：%+v %v", p, err)
	}
	p, err = st.WorkQueueNext(ctx, "wf-1", now)
	if err != nil || p == nil || p.Title != "派出去的缺陷" {
		t.Fatalf("被拒绝的任务回到派发者名下，应排第一（缺陷）：%+v %v", p, err)
	}
}
