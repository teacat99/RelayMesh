package mcp

import (
	"strings"
	"testing"
)

// task_board digest（#330 R1）：确定性的 Markdown 摘要。

func digestCall(t *testing.T, srv *Server, wf string, extra map[string]any) string {
	t.Helper()
	args := map[string]any{"action": "digest", "workflow_id": wf}
	for k, v := range extra {
		args[k] = v
	}
	return gateCall(t, srv, "task_board", args)
}

// idxOf 返回子串第一次出现的位置，找不到时让测试失败（排序断言需要所有条目都在）。
func idxOf(t *testing.T, text, sub string) int {
	t.Helper()
	i := strings.Index(text, sub)
	if i < 0 {
		t.Fatalf("摘要里找不到 %q:\n%s", sub, text)
	}
	return i
}

func seedDigestBoard(t *testing.T, srv *Server, wf string) {
	t.Helper()
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "doing", "todo", "user_review") // #1 任务A 进行中，#2 任务B 待办，#3 任务C 评审
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "create", "title": "父任务", "module": "核心/功能甲", "description": "测试用", "state": "doing"}, // #4
	}})
	out := gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "create", "title": "子任务甲", "module": "核心/功能甲", "description": "测试用", "state": "todo", "parent_task_id": 4}, // #5
	}})
	if !strings.Contains(out, `"created": 1`) {
		t.Fatalf("建子任务失败: %s", out)
	}
	if ref, _ := askOK(t, srv, map[string]any{"workflow_id": wf, "title": "批准这个方案吗？", "options": twoOptions()})["ref"].(string); ref != "Q1" {
		t.Fatalf("第一张卡应是 Q1: %s", ref)
	}
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "progress": "做到第三步\n下一步联调", "stage": "dev", "percent": 40},
		{"op": "update", "task_id": 3, "progress": "等用户在 Q1 拍板"},
		{"op": "update", "task_id": 2, "state": "done", "conclusion": "做完了\n验证通过"},
	}})
}

func TestTaskBoardDigest(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-digest"
	seedDigestBoard(t, srv, wf)

	got := digestCall(t, srv, wf, nil)
	t.Logf("默认摘要:\n%s", got)
	for _, want := range []string{
		"# 任务摘要 · wf-digest",
		"全板：未结束 4（评审 1 · 进行中 2 · 验证中 0 · 待办 1）· 暂缓 0 · 已完成 1",
		"## 核心 / 功能甲（4 个）",
		"- #1 [进行中] 任务A — 阶段 dev · 40% · 更新 ",
		"  进展：做到第三步 下一步联调", // 换行被压成一行
		"- #3 [评审] 任务C — ",
		"等 Q1", // 进展里写了 Q1 且那张卡还在等用户
		"  进展：等用户在 Q1 拍板",
		"- #4 [进行中] 父任务 — ",
		"子任务 0/1",
		"⚠ 只剩子任务 #5 没完成",
		"- #5 [待办] 子任务甲 — ",
		"父 #4",
		"数据截至 ",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("摘要缺少 %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "#2 [完成]") || strings.Contains(got, "结论：") {
		t.Errorf("默认不列已完成的任务:\n%s", got)
	}
	// 排序：评审 > 进行中（编号升序）> 待办。
	if i3, i1, i4, i5 := idxOf(t, got, "- #3 ["), idxOf(t, got, "- #1 ["), idxOf(t, got, "- #4 ["), idxOf(t, got, "- #5 ["); !(i3 < i1 && i1 < i4 && i4 < i5) {
		t.Errorf("同一模块内应是 评审 > 进行中 > 待办、同状态按编号：#3=%d #1=%d #4=%d #5=%d\n%s", i3, i1, i4, i5, got)
	}
	// 确定性：数据不变，再生成一遍逐字一致；不含「生成时间 / 闲置时长」这类随时间变化的内容。
	if again := digestCall(t, srv, wf, nil); again != got {
		t.Errorf("同一份数据两次生成的摘要应一致:\n--- 第一次\n%s\n--- 第二次\n%s", got, again)
	}
	if strings.Contains(got, "没更新") || strings.Contains(got, "已等") {
		t.Errorf("摘要不该有随时间变化的闲置时长:\n%s", got)
	}

	// include_closed：已完成的也列出，带结论，排在同模块未结束任务之后。
	closed := digestCall(t, srv, wf, map[string]any{"include_closed": true})
	for _, want := range []string{"- #2 [完成] 任务B — ", "  结论：做完了 验证通过", "本摘要范围：状态 待办 / 评审 / 进行中 / 验证中 / 完成 / 暂缓"} {
		if !strings.Contains(closed, want) {
			t.Errorf("include_closed 摘要缺少 %q:\n%s", want, closed)
		}
	}
	if idxOf(t, closed, "- #2 [完成]") < idxOf(t, closed, "- #5 [待办]") {
		t.Errorf("已完成的任务应排在未结束的之后:\n%s", closed)
	}

	// states 过滤、module 过滤、limit 截断。
	if only := digestCall(t, srv, wf, map[string]any{"states": []string{"todo"}}); !strings.Contains(only, "- #5 [待办]") || strings.Contains(only, "- #1 [") || !strings.Contains(only, "本摘要范围：状态 待办") {
		t.Errorf("states=todo 应只列待办:\n%s", only)
	}
	if scoped := digestCall(t, srv, wf, map[string]any{"module": "核心/功能甲"}); !strings.Contains(scoped, "本摘要范围：模块 核心/功能甲") || !strings.Contains(scoped, "- #1 [") {
		t.Errorf("module 过滤应带范围说明且仍有任务:\n%s", scoped)
	}
	if none := digestCall(t, srv, wf, map[string]any{"module": "未归类"}); !strings.Contains(none, "（没有符合条件的任务）") || strings.Contains(none, "## ") {
		t.Errorf("没有未归类任务时应说明没有符合条件的任务:\n%s", none)
	}
	if cut := digestCall(t, srv, wf, map[string]any{"limit": 2}); !strings.Contains(cut, "只列出前 2 个，共 4 个") || strings.Contains(cut, "- #5 [") {
		t.Errorf("limit=2 应截断并提示:\n%s", cut)
	}
	if bad := digestCall(t, srv, wf, map[string]any{"module": "不存在的模块"}); !strings.Contains(bad, "不存在") {
		t.Errorf("不存在的模块应报错:\n%s", bad)
	}
}

// 子任务全部结束而父任务还开着：摘要点出待收口；确认卡被答复 / 撤回后「等 Q」标记消失。
func TestTaskBoardDigestOrphanAndWaitingMarks(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-digest-marks"
	seedDigestBoard(t, srv, wf)

	// 子任务 #5 做完 → 父任务 #4 的子任务全部结束，自己还是进行中。
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 5, "state": "done", "conclusion": "子任务做完了"},
	}})
	got := digestCall(t, srv, wf, nil)
	if !strings.Contains(got, "⚠ 子任务已全部完成，可以完成父任务") || strings.Contains(got, "⚠ 只剩子任务") {
		t.Errorf("子任务全部完成时应提示可以完成父任务:\n%s", got)
	}

	// 子任务改成废弃（#424）：不进分母，单独给个数；全部都是废弃时说「已全部废弃」，不再说「完成」。
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 5, "state": "abandoned", "conclusion": "不做了"},
	}})
	got = digestCall(t, srv, wf, nil)
	if !strings.Contains(got, "⚠ 子任务已全部废弃，父任务待收口") || !strings.Contains(got, "（另有 1 个已废弃）") || strings.Contains(got, "可以完成父任务") {
		t.Errorf("子任务全部废弃时应说「已全部废弃」并给出废弃个数:\n%s", got)
	}

	// 撤回 Q1 后它不再「等用户」，#3 上的「等 Q1」标记消失，进展文字照旧。
	out := askOK(t, srv, map[string]any{"action": "withdraw", "workflow_id": wf, "ref": "Q1"})
	if item, _ := out["item"].(map[string]any); item["status"] != "withdrawn" {
		t.Fatalf("撤回 Q1 失败: %+v", out)
	}
	after := digestCall(t, srv, wf, nil)
	if strings.Contains(after, "等 Q1") || !strings.Contains(after, "  进展：等用户在 Q1 拍板") {
		t.Errorf("卡不再等用户后应没有「等 Q1」标记（进展文字保留）:\n%s", after)
	}
}

// digest 是读动作：不算「在干活」，也不需要写权限。
func TestDigestIsReadAction(t *testing.T) {
	if !isReadAction("digest") || !isQueryCall("task_board", "digest") {
		t.Fatal("digest 应被归为只读的查询动作")
	}
}
