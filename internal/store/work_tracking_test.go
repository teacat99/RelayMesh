package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 追踪块的派生查询（#330 R1）：久未更新的进行中任务、孤儿父任务、待答确认卡与已等多久。

// putTrackTask 写一行任务并把 updated_at 改成 age 之前；parent 非空时作为子任务。
func putTrackTask(t *testing.T, st *Store, wf string, seq int, state string, parent *uint, age time.Duration) uint {
	t.Helper()
	it := &model.WorkItem{
		WorkflowID: wf, Seq: seq, Title: fmt.Sprintf("任务%d", seq), State: state, CreatedBy: model.WorkActorAgent,
		ParentID: parent, Progress: fmt.Sprintf("进展%d", seq),
	}
	if err := st.db.Create(it).Error; err != nil {
		t.Fatalf("写任务失败: %v", err)
	}
	at := time.Now().Add(-age)
	if err := st.db.Model(&model.WorkItem{}).Where("id = ?", it.ID).UpdateColumn("updated_at", at).Error; err != nil {
		t.Fatalf("改 updated_at 失败: %v", err)
	}
	return it.ID
}

func TestStaleWorking(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	h := time.Hour

	putTrackTask(t, st, "A", 1, "doing", nil, 5*h)  // 久未更新
	putTrackTask(t, st, "A", 2, "review", nil, 8*h) // 验证中也算，而且更久
	putTrackTask(t, st, "A", 3, "doing", nil, 1*h)  // 刚更新过
	putTrackTask(t, st, "A", 4, "todo", nil, 30*h)  // 待办不算「进行中久未更新」
	putTrackTask(t, st, "A", 5, "done", nil, 30*h)
	putTrackTask(t, st, "A", 6, "user_review", nil, 30*h) // 球在用户手里，不算
	putTrackTask(t, st, "B", 7, "doing", nil, 30*h)       // 别的会话的任务
	// A 派给 B 并已接取：该由 B 更新，不算 A 的
	it := &model.WorkItem{WorkflowID: "A", Seq: 8, Title: "派给B", State: "doing", CreatedBy: model.WorkActorAgent,
		AssigneeWorkflowID: "B", AssignedByWorkflowID: "A", ClaimState: model.WorkClaimAccepted}
	if err := st.db.Create(it).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.db.Model(&model.WorkItem{}).Where("id = ?", it.ID).UpdateColumn("updated_at", now.Add(-40*h)).Error; err != nil {
		t.Fatal(err)
	}

	got, total := st.StaleWorking(ctx, "A", now, 3*h, 10)
	if total != 2 || len(got) != 2 {
		t.Fatalf("应有 2 个久未更新（#2 验证中 8h、#1 进行中 5h）：total=%d %+v", total, got)
	}
	if got[0].Seq != 2 || got[1].Seq != 1 {
		t.Fatalf("最久没动的在前：%+v", got)
	}
	if got[0].State != "review" || got[0].Progress != "进展2" || got[0].Title != "任务2" {
		t.Fatalf("应带状态 / 标题 / 进展：%+v", got[0])
	}
	if got[0].Idle < 8*h-time.Minute || got[0].Idle > 8*h+time.Minute {
		t.Fatalf("闲置时长应约为 8 小时：%v", got[0].Idle)
	}

	// 门槛更高：只剩 #2；limit 只截点名数量，total 不变。
	if got, total := st.StaleWorking(ctx, "A", now, 6*h, 10); total != 1 || len(got) != 1 || got[0].Seq != 2 {
		t.Fatalf("门槛 6h 只该剩 #2：%d %+v", total, got)
	}
	if got, total := st.StaleWorking(ctx, "A", now, 3*h, 1); total != 2 || len(got) != 1 || got[0].Seq != 2 {
		t.Fatalf("limit=1 应只返回最久的一个但 total=2：%d %+v", total, got)
	}
	// 退化输入一律返回空
	if got, total := st.StaleWorking(ctx, "", now, 3*h, 10); got != nil || total != 0 {
		t.Fatal("空 workflow 应返回空")
	}
	if got, total := st.StaleWorking(ctx, "A", now, 0, 10); got != nil || total != 0 {
		t.Fatal("门槛为 0 表示关闭，应返回空")
	}
	if got, total := st.StaleWorking(ctx, "nobody", now, 3*h, 10); got != nil || total != 0 {
		t.Fatal("没有任务应返回空")
	}
}

func TestOrphanParents(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	h := time.Hour
	day := 24 * h

	// 父 P1：3 个子任务全做完、自己还在进行中 → all_done
	p1 := putTrackTask(t, st, "A", 10, "doing", nil, 1*h)
	for i := 0; i < 3; i++ {
		putTrackTask(t, st, "A", 11+i, "done", &p1, 2*day)
	}
	// 父 P2：2 完成 + 1 个还是待办 → last_one
	p2 := putTrackTask(t, st, "A", 20, "doing", nil, 1*h)
	putTrackTask(t, st, "A", 21, "done", &p2, 1*day)
	putTrackTask(t, st, "A", 22, "done", &p2, 1*day)
	putTrackTask(t, st, "A", 23, "todo", &p2, 1*day)
	// 父 P3：最后一个子任务正在做、刚更新过 → 不算
	p3 := putTrackTask(t, st, "A", 30, "doing", nil, 1*h)
	putTrackTask(t, st, "A", 31, "done", &p3, 1*day)
	putTrackTask(t, st, "A", 32, "doing", &p3, 1*h)
	// 父 P4：两个子任务进行中，它们与父任务都 3 天没动 → idle
	p4 := putTrackTask(t, st, "A", 40, "review", nil, 3*day)
	putTrackTask(t, st, "A", 41, "done", &p4, 3*day)
	putTrackTask(t, st, "A", 42, "doing", &p4, 3*day)
	putTrackTask(t, st, "A", 43, "doing", &p4, 2*day)
	// 父 P5：评审中的父任务（球在用户手里），子任务全做完 → 不算
	p5 := putTrackTask(t, st, "A", 50, "user_review", nil, 5*day)
	putTrackTask(t, st, "A", 51, "done", &p5, 5*day)
	// 父 P6：已完成的父任务 → 不算
	p6 := putTrackTask(t, st, "A", 60, "done", nil, 5*day)
	putTrackTask(t, st, "A", 61, "done", &p6, 5*day)
	// 父 P7：没有子任务 → 不算
	putTrackTask(t, st, "A", 70, "doing", nil, 5*day)
	// 父 P8：唯一没结束的子任务在评审（等用户）→ 不算；久没动也不算（球在用户手里）
	p8 := putTrackTask(t, st, "A", 80, "doing", nil, 4*day)
	putTrackTask(t, st, "A", 81, "done", &p8, 4*day)
	putTrackTask(t, st, "A", 82, "user_review", &p8, 4*day)
	// 父 P9：搁置的子任务也算「结束」→ all_done（完成数只数已完成的）
	p9 := putTrackTask(t, st, "A", 90, "todo", nil, 1*h)
	putTrackTask(t, st, "A", 91, "done", &p9, 1*day)
	putTrackTask(t, st, "A", 92, "shelved", &p9, 1*day)
	// 别的会话的父任务不进来
	pb := putTrackTask(t, st, "B", 100, "doing", nil, 1*h)
	putTrackTask(t, st, "B", 101, "done", &pb, 1*day)

	got, total := st.OrphanParents(ctx, "A", now, 24*h, 10)
	want := []struct {
		seq  int
		kind string
	}{
		{10, asyncmode.OrphanAllDone}, {90, asyncmode.OrphanAllDone},
		{20, asyncmode.OrphanLastOne},
		{40, asyncmode.OrphanIdle},
	}
	if total != len(want) || len(got) != len(want) {
		t.Fatalf("应有 %d 个孤儿父任务：total=%d %+v", len(want), total, got)
	}
	for i, w := range want {
		if got[i].Seq != w.seq || got[i].Kind != w.kind {
			t.Errorf("第 %d 个应是 #%d(%s)，实际 #%d(%s)", i, w.seq, w.kind, got[i].Seq, got[i].Kind)
		}
	}
	if got[0].Total != 3 || got[0].Done != 3 || got[0].State != "doing" {
		t.Errorf("all_done 应带子任务总数 / 完成数 / 父状态：%+v", got[0])
	}
	if got[1].Total != 2 || got[1].Done != 1 {
		t.Errorf("搁置的子任务算结束但不算完成（1/2）：%+v", got[1])
	}
	if got[2].OpenSeq != 23 || got[2].Total != 3 || got[2].Done != 2 {
		t.Errorf("last_one 应带唯一未结束子任务的序号与进度：%+v", got[2])
	}
	if got[3].Idle < 2*day-time.Minute || got[3].Idle > 2*day+time.Minute {
		t.Errorf("idle 取父任务与未完成子任务里最近一次更新（2 天前）：%v", got[3].Idle)
	}

	// limit 只截点名数量，total 不变；idleAfter<=0 关闭 idle 形态。
	if got, total := st.OrphanParents(ctx, "A", now, 24*h, 2); total != 4 || len(got) != 2 {
		t.Fatalf("limit=2：total=%d len=%d", total, len(got))
	}
	if _, total := st.OrphanParents(ctx, "A", now, 0, 10); total != 3 {
		t.Fatalf("idleAfter=0 应只剩 all_done / last_one 三个：%d", total)
	}
	// 子任务一更新，idle 形态就消失（任何人动过它们都算有人在管）。
	if err := st.db.Model(&model.WorkItem{}).Where("seq = ? AND workflow_id = ?", 42, "A").UpdateColumn("updated_at", now).Error; err != nil {
		t.Fatal(err)
	}
	if _, total := st.OrphanParents(ctx, "A", now, 24*h, 10); total != 3 {
		t.Fatalf("有子任务刚更新过，#40 不该再算 idle：%d", total)
	}
	if got, total := st.OrphanParents(ctx, "nobody", now, 24*h, 10); got != nil || total != 0 {
		t.Fatal("没有任务应返回空")
	}
}

func putTrackAsk(t *testing.T, st *Store, wf string, seq int, risk, addressee string, status string, age time.Duration) {
	t.Helper()
	c := &model.ConfirmItem{
		WorkflowID: wf, Seq: seq, Kind: model.ConfirmKindAsk, Title: fmt.Sprintf("问题%d", seq), OptionsJSON: "[]",
		Risk: risk, Status: status, CreatedBy: "agent", Addressee: addressee, CreatedAt: time.Now().Add(-age),
	}
	if err := st.db.Create(c).Error; err != nil {
		t.Fatalf("写确认项失败: %v", err)
	}
}

func TestPendingAsks(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()

	putTrackAsk(t, st, "A", 1, "L1", "", model.ConfirmStatusPending, 3*24*time.Hour) // 等了 3 天
	putTrackAsk(t, st, "A", 2, "L2", "", model.ConfirmStatusPending, 12*time.Minute)
	putTrackAsk(t, st, "A", 3, "L1", "", model.ConfirmStatusAnswered, 5*time.Hour)                             // 已答复不算
	putTrackAsk(t, st, "A", 4, "L1", "", model.ConfirmStatusWithdrawn, 5*time.Hour)                            // 已撤回不算
	putTrackAsk(t, st, "A", 5, "L1", model.ConfirmAddresseeMain("M"), model.ConfirmStatusPending, 2*time.Hour) // 在等主会话，不是等用户
	putTrackAsk(t, st, "B", 1, "L1", "", model.ConfirmStatusPending, 9*time.Hour)                              // 别的会话

	items, total, longest := st.PendingAsks(ctx, "A", now, 10)
	if total != 2 || len(items) != 2 {
		t.Fatalf("应有 2 张待答卡（Q1、Q2）：total=%d %+v", total, items)
	}
	if items[0].Ref != "Q1" || items[1].Ref != "Q2" {
		t.Fatalf("按编号升序：%+v", items)
	}
	if items[1].Risk != "L2" || items[0].Title != "问题1" {
		t.Fatalf("应带风险与标题：%+v", items)
	}
	if items[1].Age < 12*time.Minute-time.Minute || items[1].Age > 12*time.Minute+time.Minute {
		t.Fatalf("Q2 已等约 12 分钟：%v", items[1].Age)
	}
	if longest < 3*24*time.Hour-time.Minute || longest > 3*24*time.Hour+time.Minute {
		t.Fatalf("最久应是 Q1 的 3 天：%v", longest)
	}

	// limit 只截点名数量；最久时长仍按全部算。
	items, total, longest = st.PendingAsks(ctx, "A", now, 1)
	if total != 2 || len(items) != 1 || items[0].Ref != "Q1" || longest < 3*24*time.Hour-time.Minute {
		t.Fatalf("limit=1：%d %+v %v", total, items, longest)
	}
	if items, total, _ := st.PendingAsks(ctx, "nobody", now, 10); items != nil || total != 0 {
		t.Fatal("没有确认卡应返回空")
	}
	if items, total, _ := st.PendingAsks(ctx, "", now, 10); items != nil || total != 0 {
		t.Fatal("空 workflow 应返回空")
	}
}
