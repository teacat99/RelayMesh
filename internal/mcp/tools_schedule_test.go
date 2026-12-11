package mcp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 任务计划字段（#330 R2）：截止时间 / 不早于 / 前置，经 workflow_context 与 task_board 读写，并进入追踪块与概览。

// schedCall 调一个工具：返回第一块内容解出的 JSON（出错或不是 JSON 时是 nil）与全部文本（子串断言用）。
func schedCall(t *testing.T, srv *Server, tool string, args map[string]any) (map[string]any, string) {
	t.Helper()
	res := inboxCall(t, srv, asyncCred(), tool, args)
	var first map[string]any
	if len(res.Content) > 0 {
		_ = json.Unmarshal([]byte(res.Content[0].Text), &first)
	}
	return first, resultText(res)
}

// schedTask 调 workflow_context 的 task_* 动作并取回执里的 task（取不到就失败）。
func schedTask(t *testing.T, srv *Server, args map[string]any) map[string]any {
	t.Helper()
	m, text := schedCall(t, srv, "workflow_context", args)
	task, _ := m["task"].(map[string]any)
	if task == nil {
		t.Fatalf("回执里没有 task:\n%s", text)
	}
	return task
}

func schedStrings(v any) []string {
	var out []string
	if arr, ok := v.([]any); ok {
		for _, x := range arr {
			s, _ := x.(string)
			out = append(out, s)
		}
	}
	return out
}

func schedRFC(d time.Duration) string { return time.Now().Add(d).Format(time.RFC3339) }

// 前置清单的各种写法都能读成字符串列表；没传与传了空清单要区分。
func TestLooseBlockers(t *testing.T) {
	type holder struct {
		B *looseBlockers `json:"b"`
	}
	ok := []struct {
		raw  string
		want []string
	}{
		{`{"b":["#12","Q23"]}`, []string{"#12", "Q23"}},
		{`{"b":[12,"Q23"]}`, []string{"12", "Q23"}},
		{`{"b":"#12, Q23"}`, []string{"#12", "Q23"}},
		{`{"b":12}`, []string{"12"}},
		{`{"b":"12 Q23；#7"}`, []string{"12", "Q23", "#7"}},
		{`{"b":["12、13", "q4"]}`, []string{"12", "13", "q4"}},
		{`{"b":[]}`, []string{}},
		{`{"b":""}`, []string{}},
	}
	for _, c := range ok {
		var h holder
		if err := json.Unmarshal([]byte(c.raw), &h); err != nil {
			t.Fatalf("%s: %v", c.raw, err)
		}
		if h.B == nil {
			t.Fatalf("%s: 传了值就不该是 nil", c.raw)
		}
		got := []string(*h.B)
		if got == nil || len(got) != len(c.want) {
			t.Fatalf("%s: 想要 %v，得到 %v", c.raw, c.want, got)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("%s: 想要 %v，得到 %v", c.raw, c.want, got)
			}
		}
	}
	for _, raw := range []string{`{"b":null}`, `{}`} {
		var h holder
		if err := json.Unmarshal([]byte(raw), &h); err != nil || h.B != nil || blockersPtr(h.B) != nil {
			t.Fatalf("%s: 没传 / null 应是 nil（保持不变）: %v %v", raw, h.B, err)
		}
	}
	for _, raw := range []string{`{"b":{"a":1}}`, `{"b":[true]}`, `{"b":[1.5]}`, `{"b":[["#1"]]}`} {
		var h holder
		err := json.Unmarshal([]byte(raw), &h)
		if err == nil || !strings.Contains(err.Error(), "blocked_by 需要前置清单") {
			t.Fatalf("%s: 应给出写给智能体看的错误: %v", raw, err)
		}
	}
	if p := blockersPtr(&looseBlockers{}); p == nil || *p == nil || len(*p) != 0 {
		t.Fatal("空清单应得到非 nil 的空切片（表示清除）")
	}
}

// task_create / task_update：字段进回执、派生状态随之变化、单独改计划不动 updated_at、错误写给智能体看。
func TestTaskScheduleToolsRoundTrip(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-sched-tools"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	wc := func(action string, extra map[string]any) map[string]any {
		args := map[string]any{"action": action, "workflow_id": wf}
		for k, v := range extra {
			args[k] = v
		}
		return args
	}

	pre := schedTask(t, srv, wc("task_create", map[string]any{"title": "前置任务", "description": "测试用"}))
	if pre["ref"] != "#1" {
		t.Fatalf("测试前提：第一个任务应是 #1: %v", pre["ref"])
	}
	for _, k := range []string{"due_at", "not_before", "blocked_by", "due_state", "due_in_sec", "waiting", "blocked_on", "ready"} {
		if _, has := pre[k]; has {
			t.Fatalf("没设计划字段的任务不该带 %s（形状与以前一致）: %v", k, pre)
		}
	}
	if ref, _ := askOK(t, srv, map[string]any{"workflow_id": wf, "title": "要不要重构", "options": twoOptions()})["ref"].(string); ref != "Q1" {
		t.Fatalf("第一张卡应是 Q1: %s", ref)
	}

	// 创建：前置写成数字 + 小写 q，规整成 #1 / Q1；两小时后到期 = 临近；两个前置都没满足。
	task := schedTask(t, srv, wc("task_create", map[string]any{
		"title": "被卡住的", "description": "测试用",
		"due_at": schedRFC(2 * time.Hour), "not_before": schedRFC(-time.Hour), "blocked_by": []any{1, "q1"},
	}))
	if got := schedStrings(task["blocked_by"]); len(got) != 2 || got[0] != "#1" || got[1] != "Q1" {
		t.Fatalf("前置应规整成 #1 / Q1: %v", task["blocked_by"])
	}
	if task["due_state"] != "soon" || task["due_at"] == nil || task["not_before"] == nil {
		t.Fatalf("2 小时后到期应是临近: %v", task)
	}
	if left, _ := task["due_in_sec"].(float64); left <= 7000 || left > 7200 {
		t.Fatalf("due_in_sec 应约 7200: %v", task["due_in_sec"])
	}
	if got := schedStrings(task["blocked_on"]); len(got) != 2 || task["ready"] != nil {
		t.Fatalf("两个前置都没满足，不可开工: %v", task)
	}
	if task["task_id"].(float64) != 2 {
		t.Fatalf("测试前提：第二个任务应是 #2: %v", task["task_id"])
	}

	// 单独改计划：更新成功但不动 updated_at。
	time.Sleep(10 * time.Millisecond)
	updM, updText := schedCall(t, srv, "workflow_context", wc("task_update", map[string]any{"task_id": 2, "due_at": "2030-01-01"}))
	if updM["status"] != "updated" {
		t.Fatalf("改截止应报告 updated:\n%s", updText)
	}
	after, _ := updM["task"].(map[string]any)
	if after["updated_at"] != task["updated_at"] {
		t.Fatalf("只改计划字段不应动 updated_at: %v → %v", task["updated_at"], after["updated_at"])
	}
	if after["due_state"] != nil {
		t.Fatalf("远期截止不该有 due_state: %v", after["due_state"])
	}

	// 前置满足：前置任务完成、确认项答复 → 可开工。
	gateCall(t, srv, "workflow_context", wc("task_update", map[string]any{"task_id": 1, "state": "done", "conclusion": "好了"}))
	getM, _ := schedCall(t, srv, "workflow_context", wc("task_get", map[string]any{"task_id": 2}))
	one, _ := getM["task"].(map[string]any)
	if got := schedStrings(one["blocked_on"]); len(got) != 1 || got[0] != "Q1" {
		t.Fatalf("前置任务完成后只剩 Q1: %v", one)
	}
	if _, err := srv.store.AnswerConfirmItem(t.Context(), wf, "Q1", store.ConfirmAnswerInput{OptionIDs: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	getM, _ = schedCall(t, srv, "workflow_context", wc("task_get", map[string]any{"task_id": 2}))
	one, _ = getM["task"].(map[string]any)
	if one["ready"] != true || one["blocked_on"] != nil {
		t.Fatalf("前置全部满足且待办应可开工: %v", one)
	}

	// 错误写给智能体看，失败不改任何东西。
	for _, c := range []struct {
		extra map[string]any
		want  string
	}{
		{map[string]any{"due_at": "下周五"}, "写法不对"},
		{map[string]any{"due_at": "2030-01-10", "not_before": "2030-01-20"}, "不能晚于"},
		{map[string]any{"blocked_by": []any{2}}, "不能等自己"},
		{map[string]any{"blocked_by": []any{99}}, "#99"},
		{map[string]any{"blocked_by": []any{"Q9"}}, "Q9"},
		{map[string]any{"blocked_by": "乱写"}, "写法不对"},
	} {
		extra := map[string]any{"task_id": 2}
		for k, v := range c.extra {
			extra[k] = v
		}
		m, text := schedCall(t, srv, "workflow_context", wc("task_update", extra))
		if !strings.Contains(text, c.want) || m["status"] != nil {
			t.Fatalf("%v 应被拒绝并提到 %q:\n%s", c.extra, c.want, text)
		}
	}
	// 环：让 #2 等 #1，再让 #1 反过来等 #2。
	gateCall(t, srv, "workflow_context", wc("task_update", map[string]any{"task_id": 2, "blocked_by": []any{1}}))
	gateCall(t, srv, "workflow_context", wc("task_update", map[string]any{"task_id": 1, "state": "doing"}))
	if _, text := schedCall(t, srv, "workflow_context", wc("task_update", map[string]any{"task_id": 1, "blocked_by": []any{2}})); !strings.Contains(text, "#1 → #2 → #1") {
		t.Fatalf("应报循环等待并给出链条:\n%s", text)
	}

	// 清除：空串与空清单。
	cleared := schedTask(t, srv, wc("task_update", map[string]any{"task_id": 2, "due_at": "", "not_before": "", "blocked_by": []string{}}))
	for _, k := range []string{"due_at", "not_before", "blocked_by", "due_state", "due_in_sec", "blocked_on", "ready"} {
		if _, has := cleared[k]; has {
			t.Fatalf("清除后不该再带 %s: %v", k, cleared)
		}
	}
}

// task_board batch：新建与更新（含 task_ids 一次套用）都带计划字段；一个失败不影响其他；前置的松散写法可用。
func TestTaskBoardBatchSchedule(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-sched-batch"
	seedRound(t, srv, wf)
	seedGateTasks(t, srv, wf, "todo", "todo") // #1 #2

	out := gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"title": "带计划的新任务", "module": "核心/功能甲", "description": "测试用", "due_at": schedRFC(-2 * time.Hour), "not_before": "2026-01-01", "blocked_by": "#1, 2"},
	}})
	if !strings.Contains(out, `"created": 1`) || !strings.Contains(out, `"due_state": "overdue"`) || !strings.Contains(out, `"#1"`) || !strings.Contains(out, `"#2"`) {
		t.Fatalf("batch 新建应带计划字段与派生状态:\n%s", out)
	}
	// #3 等 #1 与 #2；同一条操作让 #1、#2 都去等 #3：两个都会成环，都应失败。
	out = gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"task_ids": []int{1, 2}, "blocked_by": []any{3}, "note": "都要等 #3"},
	}})
	if !strings.Contains(out, `"failed": 2`) || !strings.Contains(out, "循环等待") {
		t.Fatalf("两个都会成环，应都失败并写明循环等待:\n%s", out)
	}
	// 非环的批量更新：给 #1、#2 同时设截止。
	out = gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"task_ids": []int{1, 2}, "due_at": "2030-06-01", "not_before": "2030-05-01"},
	}})
	if !strings.Contains(out, `"updated": 2`) {
		t.Fatalf("批量设截止应两个都成功:\n%s", out)
	}
	list := gateCall(t, srv, "task_board", map[string]any{"action": "list", "workflow_id": wf})
	if strings.Count(list, `"due_at"`) != 3 || !strings.Contains(list, `"due_state": "overdue"`) || !strings.Contains(list, `"blocked_on"`) {
		t.Fatalf("列表里三个任务都应带 due_at，#3 还应带逾期状态与未满足的前置:\n%s", list)
	}

	// 摘要：绝对时间 + 前置的满足情况；同一份数据两次生成逐字节一致（不含随时钟变化的判断）。
	dg1 := gateCall(t, srv, "task_board", map[string]any{"action": "digest", "workflow_id": wf})
	dg2 := gateCall(t, srv, "task_board", map[string]any{"action": "digest", "workflow_id": wf})
	if dg1 != dg2 {
		t.Fatalf("摘要应是确定性的:\n%s\n----\n%s", dg1, dg2)
	}
	for _, want := range []string{"截止 2030-06-01 23:59", "不早于 2030-05-01 00:00", "前置 #1（未满足） #2（未满足）"} {
		if !strings.Contains(dg1, want) {
			t.Fatalf("摘要缺少 %q:\n%s", want, dg1)
		}
	}
	if strings.Contains(dg1, "逾期") {
		t.Fatalf("摘要不该含随时钟变化的逾期判断:\n%s", dg1)
	}
}

// 追踪块与概览：异步会话里点名逾期 / 临近的任务与可开工的任务；评审中的任务不算。
func TestTrackingScheduleLines(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-sched-track"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	mk := func(args map[string]any) {
		t.Helper()
		args["action"], args["workflow_id"], args["description"] = "task_create", wf, "测试用"
		if out := gateCall(t, srv, "workflow_context", args); !strings.Contains(out, `"created"`) {
			t.Fatalf("建任务失败: %s", out)
		}
	}
	upd := func(id int, args map[string]any) {
		t.Helper()
		args["action"], args["workflow_id"], args["task_id"] = "task_update", wf, id
		gateCall(t, srv, "workflow_context", args)
	}
	mk(map[string]any{"title": "逾期的活", "state": "doing", "due_at": schedRFC(-3 * time.Hour)}) // #1
	mk(map[string]any{"title": "前置做完了", "state": "todo"})                                     // #2
	upd(2, map[string]any{"state": "done", "conclusion": "好了"})
	mk(map[string]any{"title": "可以开工的活", "state": "todo", "blocked_by": []any{2}})           // #3
	mk(map[string]any{"title": "快到期的活", "state": "todo", "due_at": schedRFC(2 * time.Hour)}) // #4
	mk(map[string]any{"title": "还被挡着的活", "state": "todo", "blocked_by": []any{1}})           // #5
	mk(map[string]any{"title": "评审中的逾期", "state": "doing", "due_at": schedRFC(-time.Hour)})  // #6
	upd(6, map[string]any{"state": "user_review", "progress": "等 Q1"})

	notice := gateNotice(t, srv, wf)
	lines := trackLinesOf(notice)
	if len(lines) != 2 {
		t.Fatalf("回执应有 2 行追踪行（截止 / 可开工）: %d\n%s", len(lines), notice)
	}
	for _, want := range []string{"截止：", "#1 进行中「逾期的活」已逾期 3 小时", "#4 待办「快到期的活」还剩 ", "改期"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("截止行缺少 %q: %s", want, lines[0])
		}
	}
	if strings.Contains(lines[0], "#6") || strings.Contains(lines[0], "#5") || strings.Contains(lines[0], "#3") {
		t.Errorf("评审中的任务、没设截止的任务不该出现在截止行: %s", lines[0])
	}
	if strings.Index(lines[0], "#1") > strings.Index(lines[0], "#4") {
		t.Errorf("逾期的应排在临近的前面: %s", lines[0])
	}
	for _, want := range []string{"可开工", "#3「可以开工的活」", "开工就置进行中"} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("可开工行缺少 %q: %s", want, lines[1])
		}
	}
	if strings.Contains(lines[1], "#5") {
		t.Errorf("还被挡着的任务不该可开工: %s", lines[1])
	}
	iAuth, iTrack, iTasks := strings.Index(notice, "\nauth:"), strings.Index(notice, "\ntrack: "), strings.Index(notice, "\ntasks:")
	if iAuth < 0 || iTrack < iAuth || iTasks < iTrack {
		t.Fatalf("追踪行应在 auth: 之后、tasks: 之前（%d %d %d）:\n%s", iAuth, iTrack, iTasks, notice)
	}
	if !strings.HasPrefix(lines[0], asyncmode.TrackPrefix) {
		t.Fatalf("行应以 track: 开头: %s", lines[0])
	}

	// 概览：结构化块 + 警告。
	ovm, ov := schedCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf})
	due, _ := ovm["due_watch"].(map[string]any)
	ready, _ := ovm["ready_tasks"].(map[string]any)
	if due == nil || due["total"].(float64) != 2 || ready == nil || ready["total"].(float64) != 1 {
		t.Fatalf("overview 应有 due_watch（2 个）与 ready_tasks（1 个）:\n%s", ov)
	}
	rows, _ := due["tasks"].([]any)
	if len(rows) != 2 {
		t.Fatalf("due_watch 应有 2 行: %v", rows)
	}
	first, _ := rows[0].(map[string]any)
	second, _ := rows[1].(map[string]any)
	if first["ref"] != "#1" || first["overdue_by"] == nil || second["ref"] != "#4" || second["due_in"] == nil {
		t.Fatalf("due_watch 行不对: %v", rows)
	}
	warnings := strings.Join(schedStrings(ovm["warnings"]), "\n")
	if !strings.Contains(warnings, "截止：") || !strings.Contains(warnings, "可开工") {
		t.Fatalf("overview 的 warnings 应点名截止与可开工:\n%s", warnings)
	}

	// 全部处理掉后，两行都消失。
	upd(1, map[string]any{"state": "done", "conclusion": "补做了"})
	upd(4, map[string]any{"state": "done", "conclusion": "做了"})
	upd(3, map[string]any{"state": "doing"})
	// 暂缓（#424）：#5 的前置（#1）已经完成，暂缓的它「可恢复」，追踪行点名；决定不做了就置废弃，追踪行清空。
	upd(5, map[string]any{"state": "shelved", "conclusion": "先不做"})
	if got := trackLinesOf(gateNotice(t, srv, wf)); len(got) != 1 || !strings.Contains(got[0], "暂缓任务该看一眼") || !strings.Contains(got[0], "可恢复") || !strings.Contains(got[0], "#5「还被挡着的活」") {
		t.Fatalf("前置都满足的暂缓任务应在追踪行里被点名可恢复: %v", got)
	}
	upd(5, map[string]any{"state": "abandoned", "conclusion": "不做了"})
	if got := trackLinesOf(gateNotice(t, srv, wf)); len(got) != 0 {
		t.Fatalf("都处理完不该再有追踪行: %v", got)
	}
}

// 同步会话与没配置异步的工作流：计划字段照常读写，但回执、收件箱与概览里没有任何追踪内容（INV-2）。
func TestTrackingScheduleSilentForSyncWorkflow(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-sched-sync"
	seedRound(t, srv, wf)
	if out := gateCall(t, srv, "workflow_context", map[string]any{
		"action": "task_create", "workflow_id": wf, "title": "逾期的活", "description": "测试用", "state": "doing", "due_at": schedRFC(-3 * time.Hour),
	}); !strings.Contains(out, `"due_state": "overdue"`) {
		t.Fatalf("同步会话也应能读写计划字段:\n%s", out)
	}
	if got := trackLinesOf(gateNotice(t, srv, wf)); len(got) != 0 {
		t.Fatalf("同步会话不该有追踪行: %v", got)
	}
	ov := gateCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf})
	for _, k := range []string{"due_watch", "ready_tasks", "截止："} {
		if strings.Contains(ov, k) {
			t.Fatalf("同步会话的 overview 不该有 %q:\n%s", k, ov)
		}
	}
}
