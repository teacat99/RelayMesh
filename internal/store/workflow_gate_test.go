package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 严格收尾门（#232 D2，D-375）：谁的任务挡谁的收尾、门开 / 门关 / 放行三种口径下收尾判定怎么走（#376 起没有回复窗口）、暂缓缘由的软提醒。

// putGateTask 直接写一行任务：门的判定只看 workflow_id / state / 指派三元组，不必走完整的看板与指派流程。
func putGateTask(t *testing.T, st *Store, wf string, seq int, state, assignee, by, claim string) {
	t.Helper()
	it := &model.WorkItem{
		WorkflowID: wf, Seq: seq, Title: fmt.Sprintf("任务%d", seq), State: state, CreatedBy: model.WorkActorAgent,
		AssigneeWorkflowID: assignee, AssignedByWorkflowID: by, ClaimState: claim,
	}
	if err := st.db.Create(it).Error; err != nil {
		t.Fatalf("写任务失败: %v", err)
	}
}

func gateSeqs(st *Store, wf string) []int {
	tasks, _, _ := st.gateTasks(context.Background(), wf, asyncmode.GateViewMax)
	out := make([]int, 0, len(tasks))
	for _, g := range tasks {
		out = append(out, g.Seq)
	}
	return out
}

func sameInts(a, b []int) bool {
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

// 归属矩阵：同一张板上 A、B 两个会话，逐种状态 × 指派关系检查「谁被挡着」。
// 关键不变量：任何一个任务在任一时刻只挡一方（或不挡任何 Agent 会话），所以不会出现两个会话互相等对方而死锁。
func TestGateTasksOwnershipMatrix(t *testing.T) {
	cases := []struct {
		name                string
		creator, state      string
		assignee, by, claim string
		blocksA, blocksB    bool
	}{
		{"自己的待办", "A", "todo", "", "", "", true, false},
		{"自己的进行中", "A", "doing", "", "", "", true, false},
		{"自己的验证中", "A", "review", "", "", "", true, false},
		{"已完成不挡", "A", "done", "", "", "", false, false},
		{"已搁置不挡", "A", "shelved", "", "", "", false, false},
		{"自己的评审（球在用户手里）不挡收尾", "A", "user_review", "", "", "", false, false},
		{"A 派给 B 已接取、B 置评审：不挡任何会话", "A", "user_review", "B", "A", model.WorkClaimAccepted, false, false},
		{"别人的待办不挡我", "B", "todo", "", "", "", false, true},

		{"A 派给 B 待接取：B 要接", "A", "todo", "B", "A", model.WorkClaimOffered, false, true},
		{"A 派给 B 已接取进行中：B 在做", "A", "doing", "B", "A", model.WorkClaimAccepted, false, true},
		{"A 派给 B 已交付待验收：A 要验收", "A", "review", "B", "A", model.WorkClaimAccepted, true, false},
		{"B 拒绝了 A 的指派：回到 A 手里等重派", "A", "todo", "B", "A", model.WorkClaimDeclined, true, false},

		{"人派给 B 待接取", "A", "todo", "B", "", model.WorkClaimOffered, false, true},
		{"人派给 B 已交付：没有 Agent 验收，不挡任何会话", "A", "review", "B", "", model.WorkClaimAccepted, false, false},
		{"人派给 B 被 B 拒绝：等人重派，不挡任何会话", "A", "todo", "B", "", model.WorkClaimDeclined, false, false},

		{"自己派给自己的验证中：自己验", "A", "review", "A", "A", model.WorkClaimAccepted, true, false},
		{"自己派给自己的进行中", "A", "doing", "A", "A", model.WorkClaimAccepted, true, false},
		{"B 创建后派给 A（B 派）待接取：A 要接", "B", "todo", "A", "B", model.WorkClaimOffered, true, false},
		{"B 创建后派给 A 已交付：B 要验收", "B", "review", "A", "B", model.WorkClaimAccepted, false, true},
	}
	st := setupTestStore(t)
	for i, tc := range cases {
		putGateTask(t, st, tc.creator, 100+i, tc.state, tc.assignee, tc.by, tc.claim)
	}
	for i, tc := range cases {
		seq := 100 + i
		gotA := false
		for _, s := range gateSeqs(st, "A") {
			gotA = gotA || s == seq
		}
		gotB := false
		for _, s := range gateSeqs(st, "B") {
			gotB = gotB || s == seq
		}
		if gotA != tc.blocksA || gotB != tc.blocksB {
			t.Errorf("%s：挡 A=%v 挡 B=%v，期望 A=%v B=%v", tc.name, gotA, gotB, tc.blocksA, tc.blocksB)
		}
		if gotA && gotB {
			t.Errorf("%s：同一个任务不能同时挡住两个会话（会互相等待）", tc.name)
		}
	}
}

// 门口径不按时间截断：十天没动的待办 / 验证中仍然挡着。
func TestGateTasksNotTimeBounded(t *testing.T) {
	st := setupTestStore(t)
	putGateTask(t, st, "A", 1, "todo", "", "", "")
	putGateTask(t, st, "A", 2, "review", "", "", "")
	old := time.Now().Add(-10 * 24 * time.Hour)
	if err := st.db.Model(&model.WorkItem{}).Where("workflow_id = ?", "A").UpdateColumn("updated_at", old).Error; err != nil {
		t.Fatal(err)
	}
	if got := gateSeqs(st, "A"); !sameInts(got, []int{1, 2}) {
		t.Fatalf("十天没动的待办 / 验证中也该挡着: %v", got)
	}
}

func TestGateTasksOrderLimitAndTotal(t *testing.T) {
	st := setupTestStore(t)
	for _, seq := range []int{9, 3, 7, 1, 5} {
		putGateTask(t, st, "A", seq, "todo", "", "", "")
	}
	tasks, total, err := st.gateTasks(context.Background(), "A", 3)
	if err != nil || total != 5 || len(tasks) != 3 || tasks[0].Seq != 1 || tasks[1].Seq != 3 || tasks[2].Seq != 5 {
		t.Fatalf("应按编号升序取前 3 个、总数 5：%+v total=%d err=%v", tasks, total, err)
	}
	if tasks[0].Title != "任务1" || tasks[0].State != "todo" {
		t.Fatalf("应带标题与状态：%+v", tasks[0])
	}
	if got, n, err := st.gateTasks(context.Background(), "nobody", 3); got != nil || n != 0 || err != nil {
		t.Fatalf("没有任务应返回空且不是错误: %v %d %v", got, n, err)
	}
}

// asyncOn 给 wf 开启异步（先记 hook 再开关），返回此刻。
func asyncOn(t *testing.T, st *Store, wf string) time.Time {
	t.Helper()
	now := time.Now()
	st.RecordHookSeen(wf, now)
	on := true
	if _, err := st.UpdateWorkflowMode(context.Background(), wf, ModePatch{Enabled: &on}, now); err != nil {
		t.Fatalf("开启异步失败: %v", err)
	}
	return now
}

func setStrict(t *testing.T, st *Store, wf string, on bool) {
	t.Helper()
	if _, err := st.UpdateWorkflowMode(context.Background(), wf, ModePatch{StrictWrapup: &on}, time.Now()); err != nil {
		t.Fatalf("改收尾门开关失败: %v", err)
	}
}

func wrapupOf(t *testing.T, st *Store, wf string, now time.Time) WrapupStatus {
	t.Helper()
	w, err := st.WrapupStatus(context.Background(), wf, now)
	if err != nil {
		t.Fatalf("读收尾判定失败: %v", err)
	}
	return w
}

// 默认就是严格口径：一个待办（老口径根本不数）就还不能收尾；做完才可以；暂缓不挡。判定里带着挡着的任务。
func TestWrapupStatusFollowsTasks(t *testing.T) {
	st := setupTestStore(t)
	const wf = "wf-wrapup"
	now := asyncOn(t, st, wf)

	if w := wrapupOf(t, st, wf, now); w.State() != asyncmode.WrapupReady || !w.Strict || w.Total != 0 {
		t.Fatalf("没有任务：可以收尾：%+v", w)
	}
	putGateTask(t, st, wf, 1, "todo", "", "", "")
	putGateTask(t, st, wf, 2, "shelved", "", "", "")
	w := wrapupOf(t, st, wf, now)
	if w.State() != asyncmode.WrapupBlocked || w.TaskBlockers() != 1 || w.Total != 1 || len(w.Tasks) != 1 || w.Tasks[0].Seq != 1 || w.Tasks[0].Title != "任务1" {
		t.Fatalf("一个待办（暂缓不算）就该挡着：%+v", w)
	}
	if line := asyncmode.WrapupLine(w.Wrapup); !strings.Contains(line, "1 个未完成任务挡着（#1）") {
		t.Fatalf("回执行应点名：%s", line)
	}

	if err := st.db.Model(&model.WorkItem{}).Where("workflow_id = ? AND seq = ?", wf, 1).Update("state", "done").Error; err != nil {
		t.Fatal(err)
	}
	if w := wrapupOf(t, st, wf, now); w.State() != asyncmode.WrapupReady || w.Total != 0 {
		t.Fatalf("待办做完就可以收尾：%+v", w)
	}
}

// 收件箱里有用户还没读的话，不论收尾门开不开都还不能收尾；读完就放开。用户回复（追加）顺带把上一轮的放行复位。
func TestWrapupStatusIncludesUnreadInbox(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	const wf = "wf-wrapup-inbox"
	now := asyncOn(t, st, wf)
	setStrict(t, st, wf, false)

	if _, err := st.QueueWorkflowFeedback(ctx, QueueFeedbackInput{WorkflowID: wf, ResponseText: "再加一件事"}); err != nil {
		t.Fatal(err)
	}
	w := wrapupOf(t, st, wf, now)
	if w.State() != asyncmode.WrapupBlocked || w.Unread != 1 || w.Strict {
		t.Fatalf("收尾门关着也要读完收件箱才能收尾：%+v", w)
	}
	if _, err := st.InboxRead(ctx, wf, InboxReadOptions{}, now); err != nil {
		t.Fatal(err)
	}
	if w := wrapupOf(t, st, wf, now); w.State() != asyncmode.WrapupReady || w.Unread != 0 {
		t.Fatalf("读完收件箱就可以收尾：%+v", w)
	}
}

// 门关着：待办、验证中一概不挡（#376 起没有回复窗口，也就没有「3 小时」老口径）；重新打开后按本会话名下的全部未完成任务数。
func TestWrapupStatusStrictOffDoesNotBlockOnTasks(t *testing.T) {
	st := setupTestStore(t)
	const wf = "wf-wrapup-off"
	now := asyncOn(t, st, wf)
	setStrict(t, st, wf, false)
	putGateTask(t, st, wf, 1, "todo", "", "", "")
	putGateTask(t, st, wf, 2, "review", "", "", "")
	putGateTask(t, st, wf, 3, "doing", "", "", "")
	w := wrapupOf(t, st, wf, now)
	if w.State() != asyncmode.WrapupReady || w.Strict || w.Total != 0 || len(w.Tasks) != 0 || w.TaskBlockers() != 0 {
		t.Fatalf("门关着未完成任务不挡收尾、也不查名单：%+v", w)
	}
	setStrict(t, st, wf, true)
	if w := wrapupOf(t, st, wf, now); w.State() != asyncmode.WrapupBlocked || w.Total != 3 || !w.Strict {
		t.Fatalf("重新开门后应按严格口径数 3 个：%+v", w)
	}
}

// 任务查询出错：按放行处理（宁可放行也不把会话钉死），但如实标出 QueryFailed；也不能趁机复位放行与追问记录。
func TestWrapupStatusQueryFailureIsReleaseNotClear(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	const wf = "wf-wrapup-fail"
	now := asyncOn(t, st, wf)
	putGateTask(t, st, wf, 1, "todo", "", "", "")
	if err := st.RecordStopNote(ctx, wf, 1, now); err != nil {
		t.Fatal(err)
	}
	if err := st.db.Migrator().DropTable(&model.WorkItem{}); err != nil {
		t.Fatal(err)
	}
	w := wrapupOf(t, st, wf, now)
	if !w.QueryFailed || w.State() != asyncmode.WrapupReleased || w.TaskBlockers() != 0 {
		t.Fatalf("查询出错应按放行处理并标 QueryFailed：%+v", w)
	}
	if line := asyncmode.WrapupLine(w.Wrapup); !strings.Contains(line, "没能查到收尾门的任务") || strings.Contains(line, "已清零") {
		t.Fatalf("要如实说查不到，不能装成清零：%s", line)
	}
	var row model.WorkflowMode
	if err := st.db.Where("workflow_id = ?", wf).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.StopNoteAt == nil {
		t.Fatal("查询出错时不知道是不是清零，不能把追问记录复位")
	}
}

// 答复没接上（确认卡已答复、任务还在暂缓）：门开着算挡着收尾的一类，门关着只是软提醒不进判定。
func TestWrapupStatusAnsweredBlocksOnlyWhenStrict(t *testing.T) {
	st := setupTestStore(t)
	const wf = "wf-wrapup-answered"
	now := asyncOn(t, st, wf)
	answeredAt := now.Add(-2 * time.Hour)
	if err := st.db.Create(&model.ConfirmItem{WorkflowID: wf, Seq: 5, Kind: model.ConfirmKindAsk, Title: "卡5", OptionsJSON: "[]",
		Risk: model.ConfirmRiskL1, Status: model.ConfirmStatusAnswered, AnsweredAt: &answeredAt, CreatedBy: model.ConfirmCreatedByAgent}).Error; err != nil {
		t.Fatal(err)
	}
	it := &model.WorkItem{WorkflowID: wf, Seq: 1, Title: "等答复的任务", State: "shelved", CreatedBy: model.WorkActorAgent, Progress: "等 Q5 的答复"}
	if err := st.db.Create(it).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.db.Model(&model.WorkItem{}).Where("id = ?", it.ID).UpdateColumn("updated_at", now.Add(-3*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}

	w := wrapupOf(t, st, wf, now)
	if w.State() != asyncmode.WrapupBlocked || w.AnsweredTotal != 1 || w.AnswerBlockers() != 1 || len(w.Answered) != 1 || w.Answered[0].Ref != "Q5" {
		t.Fatalf("门开着，答复没接上要挡着：%+v", w)
	}
	setStrict(t, st, wf, false)
	w = wrapupOf(t, st, wf, now)
	if w.State() != asyncmode.WrapupReady || w.AnswerBlockers() != 0 || w.AnsweredTotal != 1 {
		t.Fatalf("门关着答复没接上只是软提醒，不进判定（但数据仍在，tasks: 行要用）：%+v", w)
	}
}

// 本次放行：允许带着未完成任务收尾、任务一个不动；用户回复即复位；清零也复位；门已关 / 没有东西挡着时拒绝。
func TestReleaseGateLifecycle(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	const wf = "wf-gate-release"
	now := asyncOn(t, st, wf)

	err := st.ReleaseGate(ctx, wf, now)
	var ce *AppError
	if err == nil || !strings.Contains(err.Error(), "没有未完成任务挡着收尾") || !errors.As(err, &ce) || ce.Kind != ErrConflict {
		t.Fatalf("没有东西挡着时放行应被拒绝并说明原因（冲突错误）: %T %v", err, err)
	}
	if err := st.ReleaseGate(ctx, "nope", now); err == nil {
		t.Fatal("没有模式行应报错")
	}

	putGateTask(t, st, wf, 1, "todo", "", "", "")
	putGateTask(t, st, wf, 2, "review", "", "", "")
	if err := st.ReleaseGate(ctx, wf, now); err != nil {
		t.Fatal(err)
	}
	if err := st.ReleaseGate(ctx, wf, now); err != nil {
		t.Fatalf("重复放行应是幂等的: %v", err)
	}
	w := wrapupOf(t, st, wf, now)
	if w.State() != asyncmode.WrapupReleased || !w.Released || w.Total != 2 || len(w.Tasks) != 2 || w.TaskBlockers() != 0 || w.Waived() != 2 {
		t.Fatalf("放行后可以收尾，但仍如实带着 2 个未完成任务：%+v", w)
	}
	var open int64
	st.db.Model(&model.WorkItem{}).Where("workflow_id = ? AND state IN ?", wf, []string{"todo", "review"}).Count(&open)
	if open != 2 {
		t.Fatalf("放行不该动任务：%d", open)
	}
	g, err := st.WorkflowGate(ctx, wf)
	if err != nil || !g.Strict || !g.Released || g.Total != 2 || len(g.Tasks) != 2 {
		t.Fatalf("门状态应显示已放行且仍列出任务：%+v %v", g, err)
	}

	// 用户回复：放行复位，任务重新挡着
	if err := st.ResetWrapupOnReply(ctx, wf); err != nil {
		t.Fatal(err)
	}
	if w := wrapupOf(t, st, wf, now); w.Released || w.State() != asyncmode.WrapupBlocked || w.TaskBlockers() != 2 {
		t.Fatalf("用户回复后放行应复位：%+v", w)
	}

	// 放行后任务都做完：放行自动复位（不留到下一批任务上）
	if err := st.ReleaseGate(ctx, wf, now); err != nil {
		t.Fatal(err)
	}
	if err := st.db.Model(&model.WorkItem{}).Where("workflow_id = ?", wf).Update("state", "done").Error; err != nil {
		t.Fatal(err)
	}
	if w := wrapupOf(t, st, wf, now); w.State() != asyncmode.WrapupReady || w.Released {
		t.Fatalf("未完成项清零后应是 ready 而不是 released：%+v", w)
	}
	putGateTask(t, st, wf, 3, "todo", "", "", "")
	if w := wrapupOf(t, st, wf, now); w.Released || w.State() != asyncmode.WrapupBlocked {
		t.Fatalf("上一批任务的放行不能带到新任务上：%+v", w)
	}

	// 门关着时放行没有意义
	setStrict(t, st, wf, false)
	if err := st.ReleaseGate(ctx, wf, now); err == nil || !strings.Contains(err.Error(), "已经关闭") {
		t.Fatalf("门关着时放行应被拒绝: %v", err)
	}
}

// 只有「确认卡已答复、任务还停在评审 / 暂缓」在挡着收尾时（未完成任务数是 0），放行要留得住：
// 清零判断把「没接上的答复」也算作还有东西，不能因为任务数是 0 就当成清零、把用户刚点的放行复位。
func TestReleaseGateHoldsWhileOnlyAnswersBlock(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	const wf = "wf-gate-release-answers"
	now := asyncOn(t, st, wf)
	answeredAt := now.Add(-2 * time.Hour)
	if err := st.db.Create(&model.ConfirmItem{WorkflowID: wf, Seq: 5, Kind: model.ConfirmKindAsk, Title: "卡5", OptionsJSON: "[]",
		Risk: model.ConfirmRiskL1, Status: model.ConfirmStatusAnswered, AnsweredAt: &answeredAt, CreatedBy: model.ConfirmCreatedByAgent}).Error; err != nil {
		t.Fatal(err)
	}
	it := &model.WorkItem{WorkflowID: wf, Seq: 1, Title: "等答复的任务", State: "shelved", CreatedBy: model.WorkActorAgent, Progress: "等 Q5 的答复"}
	if err := st.db.Create(it).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.db.Model(&model.WorkItem{}).Where("id = ?", it.ID).UpdateColumn("updated_at", now.Add(-3*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if w := wrapupOf(t, st, wf, now); w.State() != asyncmode.WrapupBlocked || w.Total != 0 || w.AnswerBlockers() != 1 {
		t.Fatalf("前提：只有答复没接上在挡着（任务数 0）：%+v", w)
	}
	if err := st.ReleaseGate(ctx, wf, now); err != nil {
		t.Fatalf("答复没接上也算挡着，应允许放行: %v", err)
	}
	// 连读两次：第一次读不能把放行复位，第二次也一样
	for i := 0; i < 2; i++ {
		w := wrapupOf(t, st, wf, now)
		if w.State() != asyncmode.WrapupReleased || !w.Released || w.Waived() != 1 || w.AnswerBlockers() != 0 {
			t.Fatalf("第 %d 次读：放行应留住（被放行的是 1 条没接上的答复）：%+v", i+1, w)
		}
	}
}

// 门关着时库里就算留着 gate_released=true（正常流程改开关会把它清掉，这里造的是脏数据 / 竞态的形状），
// 判定也不能说「已放行」——门关着没有放行一说；读判定顺手把这个陈旧标记清掉。
func TestWrapupStatusStrictOffIgnoresStaleRelease(t *testing.T) {
	st := setupTestStore(t)
	const wf = "wf-wrapup-stale-release"
	now := asyncOn(t, st, wf)
	putGateTask(t, st, wf, 1, "todo", "", "", "")
	setStrict(t, st, wf, false)
	if err := st.db.Model(&model.WorkflowMode{}).Where("workflow_id = ?", wf).Update("gate_released", true).Error; err != nil {
		t.Fatal(err)
	}
	w := wrapupOf(t, st, wf, now)
	if w.Released || w.State() != asyncmode.WrapupReady {
		t.Fatalf("门关着不该显示已放行：%+v", w)
	}
	var row model.WorkflowMode
	if err := st.db.Where("workflow_id = ?", wf).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.GateReleased {
		t.Fatal("陈旧的放行标记应被顺手清掉")
	}
}

// 改开关会让上一轮的放行与「追问已用完」记录作废（口径变了，不该悄悄带过去）。
func TestStrictToggleClearsReleaseAndStopNote(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	const wf = "wf-gate-toggle"
	now := asyncOn(t, st, wf)
	putGateTask(t, st, wf, 1, "todo", "", "", "")
	if err := st.ReleaseGate(ctx, wf, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordStopNote(ctx, wf, 1, now); err != nil {
		t.Fatal(err)
	}
	setStrict(t, st, wf, false)
	setStrict(t, st, wf, true)
	g, err := st.WorkflowGate(ctx, wf)
	if err != nil || g.Released || !g.Strict {
		t.Fatalf("开关一变放行应作废：%+v %v", g, err)
	}
	if w := wrapupOf(t, st, wf, now); w.StopNoteAt != nil {
		t.Fatalf("开关一变追问记录应作废：%+v", w)
	}
}

// 「追问已用完」记录：记下时间与项数；界面看到的是此刻还剩几项；用户回复 / 清零 / 没有这一行时都不留。
func TestStopNoteLifecycle(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	const wf = "wf-stop-note"
	now := asyncOn(t, st, wf)
	putGateTask(t, st, wf, 1, "todo", "", "", "")
	putGateTask(t, st, wf, 2, "doing", "", "", "")

	if w := wrapupOf(t, st, wf, now); w.StopNoteAt != nil {
		t.Fatalf("没记过就不该有：%+v", w)
	}
	if err := st.RecordStopNote(ctx, wf, 0, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordStopNote(ctx, "nope", 3, now); err != nil {
		t.Fatalf("没有模式行时记录应是无操作而不是错误: %v", err)
	}
	if w := wrapupOf(t, st, wf, now); w.StopNoteAt != nil {
		t.Fatalf("项数为 0 的记录不该写入：%+v", w)
	}

	if err := st.RecordStopNote(ctx, wf, 2, now); err != nil {
		t.Fatal(err)
	}
	w := wrapupOf(t, st, wf, now.Add(time.Minute))
	if w.StopNoteAt == nil || w.StopNoteAt.Sub(now).Abs() > time.Second || w.StopNoteLeft != 2 {
		t.Fatalf("应带着记录时间与此刻还剩的项数：%+v", w)
	}
	// 做完一个：剩 1 项，记录仍在
	if err := st.db.Model(&model.WorkItem{}).Where("workflow_id = ? AND seq = ?", wf, 1).Update("state", "done").Error; err != nil {
		t.Fatal(err)
	}
	if w := wrapupOf(t, st, wf, now); w.StopNoteAt == nil || w.StopNoteLeft != 1 {
		t.Fatalf("剩 1 项时记录仍在、项数跟着变：%+v", w)
	}
	// 用户回复：复位
	if err := st.ResetWrapupOnReply(ctx, wf); err != nil {
		t.Fatal(err)
	}
	if w := wrapupOf(t, st, wf, now); w.StopNoteAt != nil {
		t.Fatalf("用户回复后记录应复位：%+v", w)
	}
	// 再记一次，任务全部做完：记录自动清掉，之后来了新任务也不会重新冒出来
	if err := st.RecordStopNote(ctx, wf, 1, now); err != nil {
		t.Fatal(err)
	}
	if err := st.db.Model(&model.WorkItem{}).Where("workflow_id = ?", wf).Update("state", "done").Error; err != nil {
		t.Fatal(err)
	}
	if w := wrapupOf(t, st, wf, now); w.StopNoteAt != nil || w.State() != asyncmode.WrapupReady {
		t.Fatalf("清零后记录应消失：%+v", w)
	}
	putGateTask(t, st, wf, 9, "todo", "", "", "")
	if w := wrapupOf(t, st, wf, now); w.StopNoteAt != nil {
		t.Fatalf("旧记录不能在新任务出现时重新冒出来：%+v", w)
	}

	// 用户点「本次放行」也是对这条记录的回应：放行的同时清掉它，状态变成已放行
	if err := st.RecordStopNote(ctx, wf, 1, now); err != nil {
		t.Fatal(err)
	}
	if w := wrapupOf(t, st, wf, now); w.StopNoteAt == nil {
		t.Fatalf("放行前记录应在：%+v", w)
	}
	if err := st.ReleaseGate(ctx, wf, now); err != nil {
		t.Fatal(err)
	}
	if w := wrapupOf(t, st, wf, now); w.StopNoteAt != nil || w.State() != asyncmode.WrapupReleased {
		t.Fatalf("放行应清掉追问已用完的记录并变成已放行：%+v", w)
	}
	// 已经放行过、又记了一条（追问用完时用户恰好已放行）：再放行一次仍能清掉
	if err := st.RecordStopNote(ctx, wf, 1, now); err != nil {
		t.Fatal(err)
	}
	if err := st.ReleaseGate(ctx, wf, now); err != nil {
		t.Fatal(err)
	}
	if w := wrapupOf(t, st, wf, now); w.StopNoteAt != nil {
		t.Fatalf("重复放行也应清掉记录：%+v", w)
	}
}

// 没有开过异步的会话没有模式行：门状态全为零值，不报错。
func TestWorkflowGateWithoutModeRow(t *testing.T) {
	st := setupTestStore(t)
	putGateTask(t, st, "wf-never", 1, "todo", "", "", "")
	g, err := st.WorkflowGate(context.Background(), "wf-never")
	if err != nil || g.Strict || g.Total != 0 || len(g.Tasks) != 0 {
		t.Fatalf("没有模式行不该有门：%+v %v", g, err)
	}
}

// 缘由的软提醒：只提醒最近 24 小时内置的、没写 Q<N> / 「等」/ 结论的暂缓；别人的暂缓不算。
// （评审也在同一套提醒里，见 TestParkedNagsCoverUserReview。）
func TestParkedUnexplained(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	mk := func(wf string, seq int, progress, conclusion string, refs []string, age time.Duration) {
		it := &model.WorkItem{WorkflowID: wf, Seq: seq, Title: fmt.Sprintf("任务%d", seq), State: "shelved", CreatedBy: model.WorkActorAgent,
			Progress: progress, Conclusion: conclusion, Refs: refs}
		if err := st.db.Create(it).Error; err != nil {
			t.Fatal(err)
		}
		if err := st.db.Model(&model.WorkItem{}).Where("id = ?", it.ID).UpdateColumn("updated_at", now.Add(-age)).Error; err != nil {
			t.Fatal(err)
		}
	}
	mk("A", 1, "", "", nil, time.Hour)                 // 什么都没写：提醒
	mk("A", 2, "等 Q83 的答复", "", nil, time.Hour)        // 写了卡号：不提醒
	mk("A", 3, "先放一放", "", []string{"Q91"}, time.Hour) // 卡号在引用里：不提醒
	mk("A", 4, "等采样器结束", "", nil, time.Hour)           // 写明了在等什么：不提醒
	mk("A", 5, "不做了", "", nil, time.Hour)              // 没写缘由：提醒
	mk("A", 6, "不做了", "已被 #7 取代", nil, time.Hour)      // 有结论（收尾性搁置）：不提醒
	mk("A", 7, "", "", nil, 30*time.Hour)              // 24 小时前置的：不翻旧账
	mk("B", 1, "", "", nil, time.Hour)                 // 别的会话的：不算我的
	if err := st.db.Create(&model.WorkItem{WorkflowID: "B", Seq: 2, Title: "B 派给 A 的暂缓", State: "shelved", CreatedBy: model.WorkActorAgent,
		AssigneeWorkflowID: "A", AssignedByWorkflowID: "B", ClaimState: model.WorkClaimAccepted}).Error; err != nil {
		t.Fatal(err)
	}
	tasks, total := st.ParkedUnexplained(ctx, "A", now, 8)
	var seqs []int
	for _, g := range tasks {
		seqs = append(seqs, g.Seq)
	}
	// A 自己的 #1 #5，加上别人派给 A 的那条（它的 seq 是 B 板上的 2）
	if total != 3 || !sameInts(seqs, []int{1, 2, 5}) {
		t.Fatalf("应提醒 #1 #2（B 派来的）#5：%v total=%d", seqs, total)
	}
	if tasks, total := st.ParkedUnexplained(ctx, "A", now, 1); total != 3 || len(tasks) != 1 {
		t.Fatalf("limit 只截断点名，不改总数: %v %d", tasks, total)
	}
	if _, total := st.ParkedUnexplained(ctx, "", now, 8); total != 0 {
		t.Fatal("空工作流不该有提醒")
	}
}

func TestParkExplained(t *testing.T) {
	cases := []struct {
		name string
		it   model.WorkItem
		want bool
	}{
		{"空", model.WorkItem{}, false},
		{"进展里有卡号", model.WorkItem{Progress: "等用户在 Q102 拍板"}, true},
		{"引用里有卡号", model.WorkItem{Refs: model.StringArray{"Q5"}}, true},
		{"写了等什么", model.WorkItem{Progress: "等 18:38 之后热更"}, true},
		{"只有结论", model.WorkItem{Conclusion: "改由 #9 承接"}, true},
		{"进展没有缘由", model.WorkItem{Progress: "先放放"}, false},
		{"小写 q 不是卡号", model.WorkItem{Progress: "q12"}, false},
	}
	for _, tc := range cases {
		if got := ParkExplained(tc.it); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

// 反向提醒：确认卡已答复、任务还在暂缓、答复之后没人动过它（评审同口径，见 TestParkedNagsCoverUserReview）。
func TestParkedAfterAnswer(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	answeredAt := now.Add(-2 * time.Hour)

	card := func(wf string, seq, taskSeq int, status string, at time.Time) {
		c := &model.ConfirmItem{WorkflowID: wf, Seq: seq, Kind: model.ConfirmKindAsk, Title: fmt.Sprintf("卡%d", seq),
			OptionsJSON: "[]", Risk: model.ConfirmRiskL1, TaskSeq: taskSeq, Status: status, CreatedBy: model.ConfirmCreatedByAgent}
		if status == model.ConfirmStatusAnswered {
			a := at
			c.AnsweredAt = &a
		}
		if err := st.db.Create(c).Error; err != nil {
			t.Fatal(err)
		}
	}
	task := func(wf string, seq int, state, progress string, refs []string, updatedAgo time.Duration) {
		it := &model.WorkItem{WorkflowID: wf, Seq: seq, Title: fmt.Sprintf("任务%d", seq), State: state, CreatedBy: model.WorkActorAgent,
			Progress: progress, Refs: refs}
		if err := st.db.Create(it).Error; err != nil {
			t.Fatal(err)
		}
		if err := st.db.Model(&model.WorkItem{}).Where("id = ?", it.ID).UpdateColumn("updated_at", now.Add(-updatedAgo)).Error; err != nil {
			t.Fatal(err)
		}
	}

	card("A", 5, 0, model.ConfirmStatusAnswered, answeredAt)               // 已答复
	card("A", 6, 0, model.ConfirmStatusPending, time.Time{})               // 还没答复
	card("A", 7, 0, model.ConfirmStatusDismissed, time.Time{})             // 驳回：不是一次决定
	card("A", 8, 11, model.ConfirmStatusAnswered, answeredAt)              // 计划卡，task_seq 指向 #11
	card("A", 9, 0, model.ConfirmStatusAnswered, now.Add(-8*24*time.Hour)) // 8 天前：超出回看范围
	card("B", 5, 0, model.ConfirmStatusAnswered, answeredAt)               // 别的会话同号的卡不能串

	task("A", 1, "shelved", "等 Q5 的答复", nil, 3*time.Hour)        // 答复前就暂缓、之后没动过：提醒
	task("A", 2, "shelved", "等 Q5 的答复", nil, time.Hour)          // 答复之后已经更新过：当作已处理
	task("A", 3, "shelved", "等 Q6 的答复", nil, 3*time.Hour)        // 卡还没答复：不提醒
	task("A", 4, "shelved", "等 Q7", nil, 3*time.Hour)            // 卡被驳回：不提醒
	task("A", 10, "shelved", "先放着", []string{"Q5"}, 3*time.Hour) // 卡号在引用里：提醒
	task("A", 11, "shelved", "", nil, 3*time.Hour)               // 没写卡号，靠计划卡 task_seq 关联：提醒
	task("A", 12, "doing", "等 Q5", nil, 3*time.Hour)             // 不是暂缓：不提醒
	task("A", 13, "shelved", "等 Q9 的答复", nil, 3*time.Hour)       // 卡 8 天前答复：不提醒
	task("A", 14, "shelved", "见 FAQ5", nil, 3*time.Hour)         // FAQ5 不是卡号
	task("A", 15, "shelved", "等 Q5 和 Q8", nil, 3*time.Hour)      // 两张都答复了：只算一个任务，点名最近答复的
	task("B", 1, "shelved", "等 Q5", nil, 3*time.Hour)            // 别的会话的任务，它自己的 Q5 也已答复：只提醒 B 自己

	items, total := st.ParkedAfterAnswer(ctx, "A", now, 8)
	var seqs []int
	refs := map[int]string{}
	for _, it := range items {
		seqs = append(seqs, it.Seq)
		refs[it.Seq] = it.Ref
	}
	if total != 4 || !sameInts(seqs, []int{1, 10, 11, 15}) {
		t.Fatalf("应提醒 #1 #10 #11 #15：%v total=%d", seqs, total)
	}
	if refs[1] != "Q5" || refs[10] != "Q5" || refs[11] != "Q8" {
		t.Fatalf("点名的卡号不对：%v", refs)
	}
	if refs[15] != "Q5" && refs[15] != "Q8" {
		t.Fatalf("#15 应点名它挂着的已答复卡：%v", refs)
	}
	// B 会话自己的任务：只看 B 自己的卡与任务
	if items, total := st.ParkedAfterAnswer(ctx, "B", now, 8); total != 1 || len(items) != 1 || items[0].Seq != 1 || items[0].Ref != "Q5" {
		t.Fatalf("B 应只有自己的 #1：%v %d", items, total)
	}
	if items, total := st.ParkedAfterAnswer(ctx, "A", now, 2); total != 4 || len(items) != 2 {
		t.Fatalf("limit 只截断点名，不改总数: %v %d", items, total)
	}
	if _, total := st.ParkedAfterAnswer(ctx, "", now, 8); total != 0 {
		t.Fatal("空工作流不该有提醒")
	}

	// 任务被更新（比如置成进行中后又放回暂缓，或补了进展）后提醒消失
	if err := st.db.Model(&model.WorkItem{}).Where("workflow_id = ? AND seq = ?", "A", 1).UpdateColumn("updated_at", now).Error; err != nil {
		t.Fatal(err)
	}
	if _, total := st.ParkedAfterAnswer(ctx, "A", now, 8); total != 3 {
		t.Fatalf("更新过的任务不该再被点名：total=%d", total)
	}
	// 别人派给 A 的暂缓任务也归 A（按承接者）
	if err := st.db.Create(&model.WorkItem{WorkflowID: "C", Seq: 1, Title: "C 派给 A", State: "shelved", CreatedBy: model.WorkActorAgent,
		Progress: "等 Q5", AssigneeWorkflowID: "A", AssignedByWorkflowID: "C", ClaimState: model.WorkClaimAccepted,
		UpdatedAt: now.Add(-3 * time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	if _, total := st.ParkedAfterAnswer(ctx, "A", now, 8); total != 4 {
		t.Fatalf("派给 A 的暂缓任务也应算 A 的：total=%d", total)
	}
}

// 评审（#325）：球在用户手里的活跃任务。它不挡收尾（TestGateTasksOwnershipMatrix 已覆盖），
// 所以要靠「一直被点名」不被遗忘：UserReviewWaiting 给出清单、总数与最久闲置时长。
func TestUserReviewWaiting(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	mk := func(wf string, seq int, state, assignee, by string, idle time.Duration) {
		it := &model.WorkItem{WorkflowID: wf, Seq: seq, Title: fmt.Sprintf("任务%d", seq), State: state, CreatedBy: model.WorkActorAgent,
			AssigneeWorkflowID: assignee, AssignedByWorkflowID: by}
		if assignee != "" {
			it.ClaimState = model.WorkClaimAccepted
		}
		if err := st.db.Create(it).Error; err != nil {
			t.Fatal(err)
		}
		if err := st.db.Model(&model.WorkItem{}).Where("id = ?", it.ID).UpdateColumn("updated_at", now.Add(-idle)).Error; err != nil {
			t.Fatal(err)
		}
	}
	mk("A", 1, "user_review", "", "", 2*time.Hour)       // 我的评审
	mk("A", 2, "user_review", "", "", 5*24*time.Hour)    // 我的评审，5 天没人动：最久
	mk("A", 3, "shelved", "", "", 9*24*time.Hour)        // 暂缓不算评审
	mk("A", 4, "doing", "", "", 30*24*time.Hour)         // 进行中不算评审
	mk("B", 1, "user_review", "", "", time.Hour)         // 别的会话的评审
	mk("B", 2, "user_review", "A", "B", 3*time.Hour)     // B 派给 A 的评审：归承接者 A
	mk("A", 5, "user_review", "B", "A", 40*24*time.Hour) // A 派给 B 的评审：归 B，不算 A 的

	items, total, longest := st.UserReviewWaiting(ctx, "A", now, 8)
	var seqs []int
	for _, it := range items {
		seqs = append(seqs, it.Seq)
	}
	if total != 3 || !sameInts(seqs, []int{1, 2, 2}) {
		t.Fatalf("A 名下应有 #1 #2（自己的）和 B 派来的 #2：%v total=%d", seqs, total)
	}
	if longest < 5*24*time.Hour || longest > 5*24*time.Hour+time.Minute {
		t.Fatalf("最久闲置应是 5 天：%v", longest)
	}
	byIdle := map[int]time.Duration{}
	for _, it := range items {
		if it.Title == "任务2" && it.Idle < 24*time.Hour {
			byIdle[it.Seq] = it.Idle // B 派来的那条（3 小时）
		}
	}
	if d := byIdle[2]; d < 3*time.Hour || d > 3*time.Hour+time.Minute {
		t.Fatalf("B 派来的 #2 闲置应是 3 小时：%v", d)
	}
	// limit 只截断点名，总数与最久不受影响
	items, total, longest = st.UserReviewWaiting(ctx, "A", now, 1)
	if total != 3 || len(items) != 1 || longest < 5*24*time.Hour {
		t.Fatalf("limit 只截断点名：%d %d %v", len(items), total, longest)
	}
	if items, total, longest := st.UserReviewWaiting(ctx, "", now, 8); total != 0 || len(items) != 0 || longest != 0 {
		t.Fatal("空工作流不该有评审")
	}
	if _, total, _ := st.UserReviewWaiting(ctx, "no-such", now, 8); total != 0 {
		t.Fatal("没有评审任务的会话应为空")
	}
}

// 评审与暂缓共用「缘由未写」「答复未接」两套软提醒：评审不挡收尾，所以同样要求写明在等什么。
func TestParkedNagsCoverUserReview(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	answeredAt := now.Add(-2 * time.Hour)
	mk := func(seq int, state, progress string, refs []string, idle time.Duration) {
		it := &model.WorkItem{WorkflowID: "A", Seq: seq, Title: fmt.Sprintf("任务%d", seq), State: state, CreatedBy: model.WorkActorAgent,
			Progress: progress, Refs: refs}
		if err := st.db.Create(it).Error; err != nil {
			t.Fatal(err)
		}
		if err := st.db.Model(&model.WorkItem{}).Where("id = ?", it.ID).UpdateColumn("updated_at", now.Add(-idle)).Error; err != nil {
			t.Fatal(err)
		}
	}
	c := &model.ConfirmItem{WorkflowID: "A", Seq: 5, Kind: model.ConfirmKindAsk, Title: "卡5", OptionsJSON: "[]", Risk: model.ConfirmRiskL1,
		Status: model.ConfirmStatusAnswered, CreatedBy: model.ConfirmCreatedByAgent, AnsweredAt: &answeredAt}
	if err := st.db.Create(c).Error; err != nil {
		t.Fatal(err)
	}

	mk(1, "user_review", "", nil, time.Hour)           // 评审没写等什么：缘由未写
	mk(2, "user_review", "等 Q5 的答复", nil, 3*time.Hour) // 写了卡号，卡已答复、答复后没人动：答复未接
	mk(3, "user_review", "等你在场再做", nil, time.Hour)     // 写明等什么：两套提醒都不触发
	mk(4, "shelved", "", nil, time.Hour)               // 暂缓照旧
	mk(5, "doing", "", nil, time.Hour)                 // 进行中不在提醒范围

	tasks, total := st.ParkedUnexplained(ctx, "A", now, 8)
	var seqs []int
	for _, g := range tasks {
		seqs = append(seqs, g.Seq)
	}
	if total != 2 || !sameInts(seqs, []int{1, 4}) {
		t.Fatalf("缘由未写应点名评审 #1 与暂缓 #4：%v total=%d", seqs, total)
	}
	if tasks[0].State != "user_review" || tasks[1].State != "shelved" {
		t.Fatalf("点名时应带上各自的状态：%+v", tasks)
	}
	items, total := st.ParkedAfterAnswer(ctx, "A", now, 8)
	if total != 1 || len(items) != 1 || items[0].Seq != 2 || items[0].Ref != "Q5" {
		t.Fatalf("答复未接应点名评审 #2（Q5）：%v total=%d", items, total)
	}
}
