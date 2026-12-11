package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 严格收尾门（#232 D2，D-375；#376 起取消回复窗口）在智能体能看到的几个位置：回执 wrapup: 行、回执 tasks: 行、task_board overview。

func gateCall(t *testing.T, srv *Server, tool string, args map[string]any) string {
	t.Helper()
	return resultText(inboxCall(t, srv, asyncCred(), tool, args))
}

func gateNotice(t *testing.T, srv *Server, wf string) string {
	t.Helper()
	return gateCall(t, srv, "interactive_feedback", map[string]any{
		"workflow_id": wf, "summary": "进度", "title": "进度", "project_directory": asyncTestProject, "wait": false,
	})
}

// gateLine 取回执里以 prefix 开头的那一行（找不到返回空串）。
func gateLine(text, prefix string) string {
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	return ""
}

// seedGateTasks 建一个模块并按状态建任务，返回按创建顺序的编号（#1 起）。
func seedGateTasks(t *testing.T, srv *Server, wf string, states ...string) {
	t.Helper()
	plan := gateCall(t, srv, "task_board", map[string]any{"action": "plan", "workflow_id": wf, "modules": []map[string]any{{"name": "核心", "features": []map[string]any{{"name": "功能甲"}}}}})
	if strings.Contains(plan, "error") {
		t.Fatalf("建模块失败: %s", plan)
	}
	for i, st := range states {
		op := map[string]any{"op": "create", "title": "任务" + string(rune('A'+i)), "module": "核心/功能甲", "description": "测试用", "state": st}
		if st == "shelved" { // #424：置暂缓必须写明怎么回来
			op["resume_when"] = "测试用恢复条件"
		}
		out := gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{op}})
		if !strings.Contains(out, `"created": 1`) {
			t.Fatalf("建任务失败: %s", out)
		}
	}
}

func TestStrictGateReceiptLines(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-strict-gate"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "todo", "doing")

	notice := gateNotice(t, srv, wf)
	line := gateLine(notice, "wrapup:")
	for _, want := range []string{"还不能收尾", "2 个未完成任务挡着（#1 #2）", "确认卡（async_ask）"} {
		if !strings.Contains(line, want) {
			t.Fatalf("wrapup: 行缺少 %q：\n%s", want, notice)
		}
	}
	// #376：挡着收尾的任务只在 wrapup: 行里说一次，tasks: 行不再重复
	tasks := gateLine(notice, "tasks:")
	if strings.Contains(tasks, "收尾门：") {
		t.Fatalf("tasks: 行不该重复收尾门提示：\n%s", tasks)
	}
	if strings.Contains(tasks, "暂缓未写缘由") {
		t.Fatalf("没有暂缓任务不该有暂缓提醒：\n%s", tasks)
	}

	// 把两个任务都做完 → wrapup: 行变成可以收尾
	for _, id := range []int{1, 2} {
		gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
			{"op": "update", "task_id": id, "state": "done", "conclusion": "测试完成"},
		}})
	}
	after := gateNotice(t, srv, wf)
	if got := gateLine(after, "wrapup:"); !strings.Contains(got, "可以收尾") || strings.Contains(got, "还不能") {
		t.Fatalf("清零后应可以收尾：\n%s", after)
	}
}

// 评审 / 暂缓必须写缘由：刚置评审却没写 Q<N> / 「等」的，回执与概览温和提醒；补上缘由后提醒消失；它们本身不挡收尾。
// 暂缓（#424）本来就必须写明怎么回来，恢复条件就是缘由，所以暂缓只剩「没写恢复条件被拒」，不再有「暂缓没写缘由」的提醒。
func TestShelveReasonReminder(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-shelve-reason"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "todo")
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "state": "user_review"},
	}})

	notice := gateNotice(t, srv, wf)
	tasks := gateLine(notice, "tasks:")
	if !strings.Contains(tasks, "暂缓未写缘由 #1") || !strings.Contains(tasks, "Q<N>") {
		t.Fatalf("刚暂缓没写缘由应被提醒：\n%s", tasks)
	}
	if strings.Contains(tasks, "收尾门：") {
		t.Fatalf("暂缓的任务不挡收尾，不该出现收尾门提示：\n%s", tasks)
	}
	if got := gateLine(notice, "wrapup:"); !strings.Contains(got, "可以收尾") || strings.Contains(got, "还不能") {
		t.Fatalf("只有暂缓任务时不该挡收尾：\n%s", notice)
	}
	ov := gateCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf})
	if !strings.Contains(ov, "刚置「评审」或「暂缓」的 #1 进展里没写缘由") {
		t.Fatalf("overview 的 warnings 里应有暂缓提醒：\n%s", ov)
	}
	if strings.Contains(ov, "wrapup_gate") {
		t.Fatalf("没有未完成任务时 overview 不该有 wrapup_gate：\n%s", ov)
	}

	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "progress": "等用户在 Q83 拍板"},
	}})
	if got := gateLine(gateNotice(t, srv, wf), "tasks:"); strings.Contains(got, "暂缓未写缘由") {
		t.Fatalf("写了卡号之后提醒应消失：\n%s", got)
	}

	// 暂缓（#424）：没写怎么回来会被拒（任务还是评审）；写了恢复条件就算说明了缘由，不必再写 Q<N>，也不会被点名。
	out := gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "state": "shelved", "progress": "先放着"},
	}})
	if !strings.Contains(out, "怎么回来") || !strings.Contains(out, "已废弃") {
		t.Fatalf("置暂缓没写恢复条件应被拒，并指出写不出就选已废弃：\n%s", out)
	}
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "state": "shelved", "progress": "先放着", "resume_when": "等 v2.3.0 发布之后"},
	}})
	if got := gateLine(gateNotice(t, srv, wf), "tasks:"); strings.Contains(got, "暂缓未写缘由") {
		t.Fatalf("写了恢复条件的暂缓不该再被提醒缺缘由：\n%s", got)
	}
}

func TestStrictGateOverviewAndSwitches(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-gate-overview"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "todo", "review", "doing")
	ctx := context.Background()

	ov := gateCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf})
	for _, want := range []string{`"wrapup_gate"`, `"total": 3`, `"seq": 1`, `"seq": 3`, "回执会说「还不能收尾」", "stop hook 也会追问", "置 shelved"} {
		if !strings.Contains(ov, want) {
			t.Fatalf("overview 缺少 %q：\n%s", want, ov)
		}
	}
	if strings.Contains(ov, "回复窗口") {
		t.Fatalf("回复窗口已取消，overview 不该再提：\n%s", ov)
	}

	// 本次放行：wrapup: 行说明是用户放行并说可以收尾；overview 标 released
	if err := srv.store.ReleaseGate(ctx, wf, time.Now()); err != nil {
		t.Fatal(err)
	}
	notice := gateNotice(t, srv, wf)
	if strings.Contains(gateLine(notice, "tasks:"), "收尾门：") {
		t.Fatalf("放行后 tasks: 行不该有收尾门提示：\n%s", notice)
	}
	if line := gateLine(notice, "wrapup:"); !strings.Contains(line, "可以收尾") || !strings.Contains(line, "用户已「本次放行」") || !strings.Contains(line, "仍有 3 个未完成项") {
		t.Fatalf("放行后 wrapup: 行应说明原因并说可以收尾：\n%s", line)
	}
	if ov := gateCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf}); !strings.Contains(ov, `"released": true`) || !strings.Contains(ov, "stop hook 不再追问") {
		t.Fatalf("overview 应标出已放行：\n%s", ov)
	}

	// 关掉收尾门：回执与 overview 都不再把未完成任务当作挡收尾的事；wrapup: 行如实说门关着
	off := false
	if _, err := srv.store.UpdateWorkflowMode(ctx, wf, store.ModePatch{StrictWrapup: &off}, time.Now()); err != nil {
		t.Fatal(err)
	}
	notice = gateNotice(t, srv, wf)
	if strings.Contains(notice, "收尾门：") || strings.Contains(notice, "挡着收尾") {
		t.Fatalf("门关着时回执里不该把任务说成挡收尾：\n%s", notice)
	}
	if line := gateLine(notice, "wrapup:"); !strings.Contains(line, "可以收尾") || !strings.Contains(line, "严格收尾门关着") {
		t.Fatalf("门关着时 wrapup: 行应如实说明：\n%s", line)
	}
	if ov := gateCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf}); strings.Contains(ov, "wrapup_gate") {
		t.Fatalf("门关着时 overview 不该有 wrapup_gate：\n%s", ov)
	}
}

// INV-2：同步会话（从没开过异步）的回执与概览与升级前逐字一致——没有任何收尾门 / 暂缓提醒字样。
func TestStrictGateSilentForSyncWorkflow(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-gate-sync"
	seedRound(t, srv, wf)
	seedGateTasks(t, srv, wf, "todo", "doing", "shelved")

	got := gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	if strings.Contains(got, "收尾门") || strings.Contains(got, "暂缓未写缘由") {
		t.Fatalf("同步会话的回执不该有收尾门字样：\n%s", got)
	}
	ov := gateCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf})
	if strings.Contains(ov, "wrapup_gate") || strings.Contains(ov, "进展里没写缘由") {
		t.Fatalf("同步会话的 overview 不该有收尾门字样：\n%s", ov)
	}
}

// 答复没接上：确认卡已答复、挂着它的任务还在暂缓、答复之后没人动过。
// 严格收尾门开着（默认）：它是挡收尾的一类，只在 wrapup: 行里说（#376）；overview 的 warnings 仍点名；任务一被更新就消失；
// 严格收尾门关着：不挡收尾，回到 tasks: 行里的软提醒；同步会话看不到。
func TestAnsweredCardReminder(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-answered-nag"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "todo")
	out := askOK(t, srv, map[string]any{"workflow_id": wf, "title": "批准这个方案吗？", "options": twoOptions()})
	ref, _ := out["ref"].(string)
	if ref != "Q1" {
		t.Fatalf("第一张卡应是 Q1：%+v", out)
	}
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "state": "shelved", "progress": "等用户在 Q1 拍板", "resume_when": "Q1 答复后"},
	}})

	// 卡还没答复：缘由写明了，也没有反向提醒，可以收尾
	notice := gateNotice(t, srv, wf)
	if strings.Contains(notice, "确认卡已答复") || strings.Contains(gateLine(notice, "tasks:"), "暂缓未写缘由") {
		t.Fatalf("卡未答复时不该有任何暂缓提醒：\n%s", notice)
	}
	if got := gateLine(notice, "wrapup:"); !strings.Contains(got, "可以收尾") {
		t.Fatalf("卡未答复、暂缓不挡收尾：\n%s", notice)
	}

	// 用户答复了，任务还停在暂缓：wrapup: 行点名并挡着收尾；tasks: 行不重复
	if _, err := srv.store.AnswerConfirmItem(context.Background(), wf, "Q1", store.ConfirmAnswerInput{OptionIDs: []string{"a"}, By: "human"}); err != nil {
		t.Fatal(err)
	}
	notice = gateNotice(t, srv, wf)
	line := gateLine(notice, "wrapup:")
	for _, want := range []string{"还不能收尾", "确认卡已答复、任务还在评审 / 暂缓 Q1→#1", "按答复接着做并置进行中"} {
		if !strings.Contains(line, want) {
			t.Fatalf("wrapup: 行缺少 %q：\n%s", want, notice)
		}
	}
	if tasks := gateLine(notice, "tasks:"); strings.Contains(tasks, "确认卡已答复") || strings.Contains(tasks, "收尾门：") {
		t.Fatalf("严格收尾门开着时，答复没接上只在 wrapup: 行里说：\n%s", tasks)
	}
	ov := gateCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf})
	if !strings.Contains(ov, "确认卡已答复、任务还在评审 / 暂缓：Q1→#1") {
		t.Fatalf("overview 的 warnings 里应有反向提醒：\n%s", ov)
	}

	// 接着做（置进行中）后提醒消失；再放回暂缓时只要写了进展（任务被更新过）也不再点名
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "state": "doing", "progress": "Q1 已答复，按答复继续"},
	}})
	if got := gateNotice(t, srv, wf); strings.Contains(got, "确认卡已答复") {
		t.Fatalf("任务被更新后提醒应消失：\n%s", got)
	}
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "state": "shelved", "progress": "Q1 已答复，但还要等采样器结束"},
	}})
	if got := gateNotice(t, srv, wf); strings.Contains(got, "确认卡已答复") {
		t.Fatalf("答复之后写过进展的暂缓不该再被点名：\n%s", got)
	}

	// 严格收尾门关着：同样的状态不挡收尾，改回 tasks: 行里的软提醒
	const relaxed = "wf-answered-nag-relaxed"
	seedRound(t, srv, relaxed)
	enableAsync(t, srv, relaxed)
	off := false
	if _, err := srv.store.UpdateWorkflowMode(context.Background(), relaxed, store.ModePatch{StrictWrapup: &off}, time.Now()); err != nil {
		t.Fatal(err)
	}
	seedGateTasks(t, srv, relaxed, "todo")
	askOK(t, srv, map[string]any{"workflow_id": relaxed, "title": "批准？", "options": twoOptions()})
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": relaxed, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "state": "shelved", "progress": "等用户在 Q1 拍板", "resume_when": "Q1 答复后"},
	}})
	if _, err := srv.store.AnswerConfirmItem(context.Background(), relaxed, "Q1", store.ConfirmAnswerInput{OptionIDs: []string{"a"}, By: "human"}); err != nil {
		t.Fatal(err)
	}
	gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": relaxed}) // 读完答复，免得未读挡收尾
	notice = gateNotice(t, srv, relaxed)
	if tasks := gateLine(notice, "tasks:"); !strings.Contains(tasks, "确认卡已答复、任务还在评审 / 暂缓 Q1→#1") {
		t.Fatalf("门关着时 tasks: 行应有软提醒：\n%s", notice)
	}
	if got := gateLine(notice, "wrapup:"); !strings.Contains(got, "可以收尾") || strings.Contains(got, "还不能") {
		t.Fatalf("门关着时答复没接上不挡收尾：\n%s", notice)
	}

	// 同步会话（没开过异步）：回执不带这类提醒
	const sync = "wf-answered-nag-sync"
	seedRound(t, srv, sync)
	seedGateTasks(t, srv, sync, "shelved")
	askOK(t, srv, map[string]any{"workflow_id": sync, "title": "批准？", "options": twoOptions()})
	if _, err := srv.store.AnswerConfirmItem(context.Background(), sync, "Q1", store.ConfirmAnswerInput{OptionIDs: []string{"a"}, By: "human"}); err != nil {
		t.Fatal(err)
	}
	if got := gateNotice(t, srv, sync); strings.Contains(got, "确认卡已答复") {
		t.Fatalf("同步会话不该出现反向提醒：\n%s", got)
	}
}

// overviewJSON 取 task_board overview 并解析成对象（概览是纯 JSON 文本）。
func overviewJSON(t *testing.T, srv *Server, wf string) map[string]any {
	t.Helper()
	text := gateCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf})
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("overview 不是合法 JSON: %v\n%s", err, text)
	}
	return m
}

// backdateTask 把某个任务的「最近更新」往回拨 ago，用来造「评审任务久未处理」。
func backdateTask(t *testing.T, srv *Server, wf string, seq int, ago time.Duration) {
	t.Helper()
	err := srv.store.WithTx(context.Background(), func(tx *gorm.DB) error {
		return tx.Model(&model.WorkItem{}).Where("workflow_id = ? AND seq = ?", wf, seq).
			UpdateColumn("updated_at", time.Now().Add(-ago)).Error
	})
	if err != nil {
		t.Fatalf("拨动任务更新时间失败: %v", err)
	}
}

// 评审（#325）：球在用户手里的活跃任务——不挡收尾，但回执与概览一直点名、
// 计入未结束数、排在最前，久未处理会警告，这样它不会像暂缓那样悄悄没人理。
func TestUserReviewIsLiveButDoesNotBlockWrapUp(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-user-review"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "doing", "user_review") // #1 进行中，#2 评审
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 2, "progress": "方案已发 Q7，等用户拍板"},
	}})

	// 评审的 #2 不进收尾门名单：wrapup: 行里挡着收尾的只有进行中的 #1；tasks: 行另起一段点名评审
	notice := gateNotice(t, srv, wf)
	if line := gateLine(notice, "wrapup:"); !strings.Contains(line, "1 个未完成任务挡着（#1）") || strings.Contains(line, "#2") {
		t.Fatalf("wrapup: 行只该点名进行中的 #1：\n%s", notice)
	}
	tasks := gateLine(notice, "tasks:")
	if !strings.Contains(tasks, " ｜ 评审 1 项等用户（#2）") {
		t.Fatalf("tasks: 行应点名评审：\n%s", tasks)
	}
	if strings.Contains(tasks, "#1 #2") || strings.Contains(tasks, "未写缘由") || strings.Contains(tasks, "收尾门：") {
		t.Fatalf("评审不该挡收尾，写明了在等 Q7 也不该被催缘由，tasks: 行也不再重复收尾门：\n%s", tasks)
	}

	// 概览：评审计入未结束数、排在 focus 最前，并单列 awaiting_user；评审任务本身不进 wrapup_gate
	ov := overviewJSON(t, srv, wf)
	counts, _ := ov["counts"].(map[string]any)
	if counts["user_review"] != float64(1) || counts["open"] != float64(2) || counts["doing"] != float64(1) {
		t.Fatalf("counts 应把评审算作未结束：%v", counts)
	}
	focus, _ := ov["focus"].([]any)
	if len(focus) != 2 {
		t.Fatalf("focus 应有评审与进行中各一条：%v", focus)
	}
	if first, _ := focus[0].(map[string]any); first["state"] != "user_review" {
		t.Fatalf("评审应排在 focus 最前：%v", focus)
	}
	waiting, _ := ov["awaiting_user"].(map[string]any)
	if waiting["total"] != float64(1) {
		t.Fatalf("overview 应单列 awaiting_user：%v", ov["awaiting_user"])
	}
	if tasksList, _ := waiting["tasks"].([]any); len(tasksList) != 1 {
		t.Fatalf("awaiting_user.tasks 应点名 #2：%v", waiting)
	} else if item, _ := tasksList[0].(map[string]any); item["ref"] != "#2" {
		t.Fatalf("awaiting_user 里应是 #2：%v", item)
	}
	if gate, _ := ov["wrapup_gate"].(map[string]any); gate["total"] != float64(1) {
		t.Fatalf("收尾门只该挡 #1：%v", ov["wrapup_gate"])
	}
	if warns, _ := ov["warnings"].([]any); len(warns) != 0 {
		t.Fatalf("刚进评审、写明了缘由，不该有警告：%v", warns)
	}

	// 把 #1 做完：可以收尾了（评审不挡收尾），但评审仍在被点名
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "state": "done", "conclusion": "测试完成"},
	}})
	after := gateNotice(t, srv, wf)
	if got := gateLine(after, "wrapup:"); !strings.Contains(got, "可以收尾") || strings.Contains(got, "还不能") {
		t.Fatalf("只剩评审任务时应可以收尾：\n%s", after)
	}
	if !strings.Contains(gateLine(after, "tasks:"), " ｜ 评审 1 项等用户（#2）") {
		t.Fatalf("评审任务要一直被点名：\n%s", after)
	}

	// 3 天没人动：回执催一句，概览追加「久未处理」警告
	backdateTask(t, srv, wf, 2, 4*24*time.Hour)
	stale := gateLine(gateNotice(t, srv, wf), "tasks:")
	for _, want := range []string{"评审 1 项等用户（#2，最久 4 天没动）", "已超 3 天"} {
		if !strings.Contains(stale, want) {
			t.Fatalf("久未处理的评审应被催：缺少 %q\n%s", want, stale)
		}
	}
	warns, _ := overviewJSON(t, srv, wf)["warnings"].([]any)
	if len(warns) != 1 || !strings.Contains(warns[0].(string), "评审任务久未处理：#2（最久 4 天没动）") {
		t.Fatalf("overview 应警告评审任务久未处理：%v", warns)
	}

	// 用户答复后接着做（置进行中）：评审段落与警告一起消失
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 2, "state": "doing", "progress": "Q7 已批准，开始实施"},
	}})
	if got := gateLine(gateNotice(t, srv, wf), "tasks:"); strings.Contains(got, "评审 1 项") {
		t.Fatalf("不在评审了就不该再点名：\n%s", got)
	}
	if _, has := overviewJSON(t, srv, wf)["awaiting_user"]; has {
		t.Fatal("没有评审任务时 overview 不该有 awaiting_user")
	}
}

// 评审在同步会话里同样可见（概览有 awaiting_user），但回执没有异步才有的 tasks: 行收尾提示；
// 没有评审任务的会话概览与升级前一致（不出现 awaiting_user）。
func TestUserReviewVisibleInSyncOverview(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-user-review-sync"
	seedRound(t, srv, wf)
	seedGateTasks(t, srv, wf, "todo")
	if _, has := overviewJSON(t, srv, wf)["awaiting_user"]; has {
		t.Fatal("没有评审任务时 overview 不该有 awaiting_user")
	}
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "state": "评审", "progress": "等你验收"},
	}})
	ov := overviewJSON(t, srv, wf)
	if waiting, _ := ov["awaiting_user"].(map[string]any); waiting["total"] != float64(1) {
		t.Fatalf("同步会话的概览也应列出评审任务：%v", ov["awaiting_user"])
	}
	got := gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	if strings.Contains(got, "评审 1 项等用户") || strings.Contains(got, "收尾门") {
		t.Fatalf("同步会话的回执不加异步才有的收尾 / 评审提示：\n%s", got)
	}
}
