package mcp

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// #376「收尾只看事实」：回执里的 wrapup: 行、读收件箱的回执、stop hook 的追问（inbox_peek 的 stop_followup）、
// 网页的收尾徽标共用同一份判定（asyncmode.Wrapup）。这里测它们在 MCP 一侧的接线；判定本身的规则在 asyncmode / store 的测试里。

func wrapupLine(text string) string { return gateLine(text, "wrapup:") }

// stopPeek 模拟新版 hook 的 stop 事件：带 loop_count（已追问过几次），请服务端决定要不要再拦一次。
func stopPeek(t *testing.T, srv *Server, wf string, loop int) map[string]any {
	t.Helper()
	return firstJSON(t, inboxCall(t, srv, asyncCred(), "workflow_context", map[string]any{
		"action": "inbox_peek", "workflow_id": wf, "source": "hook",
		"agent_event": "stop", "agent_status": "completed", "loop_count": loop,
	}))
}

// followupOf 取回复里的 stop_followup 对象；没有就判失败。
func followupOf(t *testing.T, peek map[string]any) map[string]any {
	t.Helper()
	fu, ok := peek["stop_followup"].(map[string]any)
	if !ok {
		t.Fatalf("回复里应带 stop_followup：%+v", peek)
	}
	return fu
}

func followupMessage(fu map[string]any) string {
	msg, _ := fu["message"].(string)
	return msg
}

// 回执 wrapup: 行随任务与收件箱变化；没有回复窗口，也不再让智能体计时等待。
func TestWrapupLineFollowsTheFacts(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-wrapup-facts"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)

	// 没有任务、收件箱读完：可以收尾，且不再有回复窗口那一套
	notice := gateNotice(t, srv, wf)
	for _, want := range []string{"可以收尾", "没有挡着收尾的任务", "不必再等用户回复"} {
		if !strings.Contains(wrapupLine(notice), want) {
			t.Fatalf("没有未完成项时 wrapup: 行缺少 %q：\n%s", want, notice)
		}
	}
	for _, stale := range []string{"window:", "回复窗口", "AwaitShell"} {
		if strings.Contains(notice, stale) {
			t.Fatalf("回复窗口已取消，回执里不该再出现 %q：\n%s", stale, notice)
		}
	}

	// 有未完成任务：还不能收尾，点名，并给出三条出路；tasks: 行不再重复收尾门提示
	seedGateTasks(t, srv, wf, "todo", "doing")
	notice = gateNotice(t, srv, wf)
	for _, want := range []string{"还不能收尾", "2 个未完成任务挡着（#1 #2）", "确认卡（async_ask）", "「评审」", "「暂缓」"} {
		if !strings.Contains(wrapupLine(notice), want) {
			t.Fatalf("有未完成任务时 wrapup: 行缺少 %q：\n%s", want, notice)
		}
	}
	if strings.Contains(gateLine(notice, "tasks:"), "收尾门：") {
		t.Fatalf("挡着收尾的任务只在 wrapup: 行里说，tasks: 行不重复：\n%s", notice)
	}

	// 用户追加了消息：收件箱也挡着（点名未读条数）
	queueInbox(t, srv, wf, "追加一条")
	if got := wrapupLine(gateNotice(t, srv, wf)); !strings.Contains(got, "收件箱 1 条未读") || !strings.Contains(got, "2 个未完成任务") {
		t.Fatalf("未读与任务应一起点名：%s", got)
	}

	// 读完收件箱：回执最后附 wrapup: 行，只剩任务
	inbox := gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	line := wrapupLine(inbox)
	if !strings.Contains(line, "还不能收尾") || strings.Contains(line, "收件箱") || !strings.Contains(line, "2 个未完成任务") {
		t.Fatalf("读完收件箱后只该剩任务挡着：\n%s", inbox)
	}

	// 任务全部做完：可以收尾
	for _, id := range []int{1, 2} {
		gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
			{"op": "update", "task_id": id, "state": "done", "conclusion": "测试完成"},
		}})
	}
	if got := wrapupLine(gateNotice(t, srv, wf)); !strings.Contains(got, "可以收尾") || strings.Contains(got, "还不能") {
		t.Fatalf("任务清零后应可以收尾：%s", got)
	}
}

// 「本次放行」：任务保持原样，回执说可以收尾；下一次用户回复就复位。
func TestWrapupLineReleasedByUser(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-wrapup-release"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "todo", "doing")
	ctx := context.Background()

	if err := srv.store.ReleaseGate(ctx, wf, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := wrapupLine(gateNotice(t, srv, wf))
	for _, want := range []string{"可以收尾", "用户已「本次放行」", "仍有 2 个未完成项（#1 #2）", "不必再等用户回复"} {
		if !strings.Contains(got, want) {
			t.Fatalf("放行后 wrapup: 行缺少 %q：%s", want, got)
		}
	}
	// 用户再说话：放行复位，任务又挡着
	queueInbox(t, srv, wf, "我又回来了")
	gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	if got := wrapupLine(gateNotice(t, srv, wf)); !strings.Contains(got, "还不能收尾") {
		t.Fatalf("用户回复后放行应复位：%s", got)
	}
}

// 严格收尾门关着：未完成任务不挡收尾，行里如实说门关着（不能说成「没有任务」）。
func TestWrapupLineWhenStrictGateIsOff(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-wrapup-strict-off"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "doing")
	off := false
	if _, err := srv.store.UpdateWorkflowMode(context.Background(), wf, store.ModePatch{StrictWrapup: &off}, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := wrapupLine(gateNotice(t, srv, wf))
	if !strings.Contains(got, "可以收尾") || !strings.Contains(got, "严格收尾门关着") || strings.Contains(got, "没有挡着收尾的任务") {
		t.Fatalf("门关着时应如实说明：%s", got)
	}
	// 只有没读的收件箱仍然挡着
	queueInbox(t, srv, wf, "门关着也要读")
	if got := wrapupLine(gateNotice(t, srv, wf)); !strings.Contains(got, "还不能收尾") || !strings.Contains(got, "收件箱") || strings.Contains(got, "未完成任务挡着") {
		t.Fatalf("门关着时只有收件箱挡收尾：%s", got)
	}
}

// INV-2：同步会话（从没开过异步）的回执没有 wrapup: 行，读收件箱也没有。
func TestWrapupLineSilentForSyncWorkflow(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-wrapup-sync"
	seedRound(t, srv, wf)
	seedGateTasks(t, srv, wf, "todo", "doing")
	queueInbox(t, srv, wf, "同步会话的追加")
	if got := gateNotice(t, srv, wf); strings.Contains(got, "wrapup:") {
		t.Fatalf("同步会话的回执不该有 wrapup: 行：\n%s", got)
	}
	if got := gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf}); strings.Contains(got, "wrapup:") {
		t.Fatalf("同步会话读收件箱不该有 wrapup: 行：\n%s", got)
	}
}

// 智能体改了任务清单：通知网页刷新收尾判定（最后一个任务做完 → 徽标立刻变成可以收尾）；同步会话不发。
func TestTaskChangeNotifiesWrapupRefresh(t *testing.T) {
	srv := setupTestMCPServer(t)
	const asyncWF, syncWF = "wf-wrapup-notify", "wf-wrapup-notify-sync"
	seedRound(t, srv, asyncWF)
	seedRound(t, srv, syncWF)
	enableAsync(t, srv, asyncWF)

	var mu sync.Mutex
	got := map[string]int{}
	srv.onUpdate = func(eventType string, data any) {
		if eventType != "workflow_mode_updated" {
			return
		}
		if m, ok := data.(map[string]string); ok {
			mu.Lock()
			got[m["workflow_id"]]++
			mu.Unlock()
		}
	}
	seedGateTasks(t, srv, asyncWF, "doing")
	seedGateTasks(t, srv, syncWF, "doing")
	mu.Lock()
	defer mu.Unlock()
	if got[asyncWF] == 0 {
		t.Fatalf("异步会话改任务应通知网页刷新收尾判定：%v", got)
	}
	if got[syncWF] != 0 {
		t.Fatalf("同步会话不该收到这个通知：%v", got)
	}
}

// stop hook 的追问（有没做完的任务）：最多两轮；第二轮是最后一次提醒，并记下一条可见的「追问已用完」；之后放行。
func TestStopFollowupRoundsForPendingTasks(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-stop-rounds"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "todo", "doing")
	ctx := context.Background()
	noteOf := func() *time.Time {
		st, err := srv.store.WrapupStatus(ctx, wf, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return st.StopNoteAt
	}

	var mu sync.Mutex
	pushes := 0
	srv.onUpdate = func(eventType string, data any) {
		if eventType == "workflow_mode_updated" {
			mu.Lock()
			pushes++
			mu.Unlock()
		}
	}
	pushed := func() int { mu.Lock(); defer mu.Unlock(); return pushes }

	// 第 1 轮：提醒并点名；还没到最后一次，不记「追问已用完」
	fu := followupOf(t, stopPeek(t, srv, wf, 0))
	msg := followupMessage(fu)
	for _, want := range []string{"在你准备结束这一轮之前", "#1", "#2", "确认卡（async_ask）"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("第 1 轮文案缺少 %q：\n%s", want, msg)
		}
	}
	if fu["round"] != float64(1) || fu["max_rounds"] != float64(2) || fu["reason"] != "pending" || fu["exhausted"] == true {
		t.Fatalf("第 1 轮元数据不对：%+v", fu)
	}
	if noteOf() != nil {
		t.Fatal("第 1 轮不该记「追问已用完」")
	}
	before := pushed()

	// 第 2 轮：最后一次提醒；记下提示并通知网页
	fu = followupOf(t, stopPeek(t, srv, wf, 1))
	msg = followupMessage(fu)
	if !strings.Contains(msg, "最后一次提醒") || !strings.Contains(msg, "不会再追问") {
		t.Fatalf("第 2 轮应是最后一次提醒：\n%s", msg)
	}
	if fu["round"] != float64(2) || fu["max_rounds"] != float64(2) {
		t.Fatalf("第 2 轮元数据不对：%+v", fu)
	}
	if noteOf() == nil {
		t.Fatal("最后一次提醒发出后应记下「追问已用完」")
	}
	if pushed() <= before {
		t.Fatal("记下提示后应通知网页刷新")
	}
	if st, _ := srv.store.WrapupStatus(ctx, wf, time.Now()); st.StopNoteLeft != 2 {
		t.Fatalf("提示里应带着还剩的项数：%+v", st)
	}

	// 第 3 次问（loop_count=2）：不再追问，标明用尽
	fu = followupOf(t, stopPeek(t, srv, wf, 2))
	if followupMessage(fu) != "" || fu["exhausted"] != true {
		t.Fatalf("轮数用完后不再追问且标明 exhausted：%+v", fu)
	}

	// 用户回复：记录复位；再来一次，从第 1 轮重新开始（这回连同收件箱一起追问）
	queueInbox(t, srv, wf, "新的指示")
	if noteOf() != nil {
		t.Fatal("用户回复后「追问已用完」应复位")
	}
	fu = followupOf(t, stopPeek(t, srv, wf, 0))
	if fu["reason"] != "both" || !strings.Contains(followupMessage(fu), "还没读到") || !strings.Contains(followupMessage(fu), "未完成") {
		t.Fatalf("收件箱与任务应一起追问：%+v", fu)
	}
}

// 「本次放行」、任务清零、严格收尾门关着：stop hook 都不追问（放行与清零时不算「用尽」）。
func TestStopFollowupStaysQuietWhenNothingBlocks(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-stop-quiet"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "doing")
	ctx := context.Background()

	if err := srv.store.ReleaseGate(ctx, wf, time.Now()); err != nil {
		t.Fatal(err)
	}
	if fu := followupOf(t, stopPeek(t, srv, wf, 0)); followupMessage(fu) != "" || fu["exhausted"] == true {
		t.Fatalf("已放行不该追问：%+v", fu)
	}
	if st, _ := srv.store.WrapupStatus(ctx, wf, time.Now()); st.StopNoteAt != nil {
		t.Fatalf("放行后不该有「追问已用完」记录：%+v", st)
	}

	// 放行复位后（用户回复并读完），关掉严格收尾门：任务不再挡
	queueInbox(t, srv, wf, "再来")
	gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	off := false
	if _, err := srv.store.UpdateWorkflowMode(ctx, wf, store.ModePatch{StrictWrapup: &off}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if fu := followupOf(t, stopPeek(t, srv, wf, 0)); followupMessage(fu) != "" {
		t.Fatalf("门关着任务不挡收尾：%+v", fu)
	}
	on := true
	if _, err := srv.store.UpdateWorkflowMode(ctx, wf, store.ModePatch{StrictWrapup: &on}, time.Now()); err != nil {
		t.Fatal(err)
	}
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "state": "done", "conclusion": "测试完成"},
	}})
	if fu := followupOf(t, stopPeek(t, srv, wf, 0)); followupMessage(fu) != "" {
		t.Fatalf("任务清零不该追问：%+v", fu)
	}
}

// 只有收件箱未读（同步会话、或异步没有未完成项）：只追问一轮，文案与旧的 stop_message 一致，行为与旧版 hook 相同。
func TestStopFollowupInboxOnlyIsOneRound(t *testing.T) {
	srv := setupTestMCPServer(t)
	const syncWF, asyncWF = "wf-stop-inbox-sync", "wf-stop-inbox-async"
	seedRound(t, srv, syncWF)
	seedRound(t, srv, asyncWF)
	enableAsync(t, srv, asyncWF)
	for _, wf := range []string{syncWF, asyncWF} {
		queueInbox(t, srv, wf, "收件箱里的追加")
		peek := stopPeek(t, srv, wf, 0)
		fu := followupOf(t, peek)
		if followupMessage(fu) == "" || followupMessage(fu) != peek["stop_message"] {
			t.Fatalf("%s：只有收件箱时追问文案应等于 stop_message：%+v", wf, peek)
		}
		if fu["round"] != float64(1) || fu["max_rounds"] != float64(1) || fu["reason"] != "inbox" {
			t.Fatalf("%s：收件箱只追问一轮：%+v", wf, fu)
		}
		if again := followupOf(t, stopPeek(t, srv, wf, 1)); followupMessage(again) != "" || again["exhausted"] == true {
			t.Fatalf("%s：第二次不再追问，也不算用尽：%+v", wf, again)
		}
	}
	// 同步会话从不记「追问已用完」
	if st, _ := srv.store.WrapupStatus(context.Background(), syncWF, time.Now()); st.StopNoteAt != nil {
		t.Fatalf("同步会话不该有记录：%+v", st)
	}
}

// 兼容：旧版 hook 不带 loop_count，回复里没有 stop_followup、旧字段照旧；hook 开关关掉、来源不是 hook 时也没有。
func TestStopFollowupIsOptInForNewHooks(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-stop-optin"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "doing")
	queueInbox(t, srv, wf, "有未读")
	ctx := context.Background()

	legacy := firstJSON(t, inboxCall(t, srv, asyncCred(), "workflow_context", map[string]any{
		"action": "inbox_peek", "workflow_id": wf, "source": "hook", "agent_event": "stop", "agent_status": "completed",
	}))
	if _, has := legacy["stop_followup"]; has {
		t.Fatalf("旧版 hook（没带 loop_count）不该收到 stop_followup：%+v", legacy)
	}
	if legacy["unread"] != float64(1) || !strings.Contains(legacy["stop_message"].(string), "还没读到") {
		t.Fatalf("旧字段应照旧：%+v", legacy)
	}

	notHook := firstJSON(t, inboxCall(t, srv, asyncCred(), "workflow_context", map[string]any{
		"action": "inbox_peek", "workflow_id": wf, "source": "check", "loop_count": 0,
	}))
	if _, has := notHook["stop_followup"]; has {
		t.Fatalf("来源不是 hook 不该有 stop_followup：%+v", notHook)
	}

	if _, err := srv.store.UpdateInboxConfig(ctx, func(c store.InboxConfig) store.InboxConfig { c.Hooks = false; return c }); err != nil {
		t.Fatal(err)
	}
	if muted := stopPeek(t, srv, wf, 0); muted["stop_followup"] != nil {
		t.Fatalf("hook 开关关掉后应安静：%+v", muted)
	}
}

// 异步没生效（开过又关了）时，stop hook 只管收件箱：名下还有没做完的任务也不追问它们、不记「追问已用完」——
// 与回执同口径（异步没生效就没有 wrapup: 行），否则 hook 会拿一条智能体在回执里看不见的规则去拦人。
func TestStopFollowupIgnoresTasksWhenAsyncNotEffective(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-stop-async-off"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "todo", "doing")
	if fu := followupOf(t, stopPeek(t, srv, wf, 0)); followupMessage(fu) == "" || fu["reason"] != "pending" {
		t.Fatalf("前提：异步生效时，没做完的任务应触发追问：%+v", fu)
	}

	disableAsync(t, srv, wf)
	for loop := 0; loop < 3; loop++ {
		fu := followupOf(t, stopPeek(t, srv, wf, loop))
		if followupMessage(fu) != "" || fu["exhausted"] == true {
			t.Fatalf("异步关闭后，任务不该再触发追问（loop_count=%d）：%+v", loop, fu)
		}
	}
	if st, err := srv.store.WrapupStatus(context.Background(), wf, time.Now()); err != nil || st.StopNoteAt != nil {
		t.Fatalf("异步没生效时不该记「追问已用完」：%+v %v", st, err)
	}

	// 收件箱仍照旧：只拦一轮、原因是 inbox
	queueInbox(t, srv, wf, "关掉异步之后的追加")
	fu := followupOf(t, stopPeek(t, srv, wf, 0))
	if followupMessage(fu) == "" || fu["reason"] != "inbox" || fu["max_rounds"] != float64(1) {
		t.Fatalf("只有收件箱未读时仍是一轮、原因 inbox：%+v", fu)
	}
	if strings.Contains(followupMessage(fu), "未完成任务") {
		t.Fatalf("异步没生效时，追问文案里不该点名任务：%s", followupMessage(fu))
	}
}
