package mcp

import (
	"strings"
	"testing"
	"time"
)

// 回执里的「下一个」（#378）：异步生效的工作流里，名下有可开工的待办时，tasks: 行之后多一行 next: #N 标题（理由）；
// 同步工作流与没有候选时没有这一行（回执逐字节不变，INV-2）。

func TestNextLineInAsyncReceipt(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-next-line"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)

	if got := gateLine(gateNotice(t, srv, wf), "next:"); got != "" {
		t.Fatalf("还没有任务时不该有 next: 行：%q", got)
	}

	// #1 #2 待办、#3 进行中：下一个是编号最小的待办 #1（同一个模块、同类型，按规划顺序再按编号）。
	seedGateTasks(t, srv, wf, "todo", "todo", "doing")
	notice := gateNotice(t, srv, wf)
	next := gateLine(notice, "next:")
	if next != "next: #1 任务A（按规划顺序）" {
		t.Fatalf("next: 行不对：%q\n%s", next, notice)
	}
	iTasks, iNext := strings.Index(notice, "\ntasks:"), strings.Index(notice, "\nnext:")
	if iTasks < 0 || iNext < iTasks {
		t.Fatalf("next: 应紧跟在 tasks: 之后（%d %d）：\n%s", iTasks, iNext, notice)
	}
	if strings.Count(notice, "\nnext:") != 1 {
		t.Fatalf("next: 只该出现一次：\n%s", notice)
	}

	// #1 做完以后轮到 #2；全部做完或没有待办就没有这一行。
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "state": "done", "conclusion": "测试完成"},
	}})
	if got := gateLine(gateNotice(t, srv, wf), "next:"); got != "next: #2 任务B（按规划顺序）" {
		t.Fatalf("#1 做完后应轮到 #2：%q", got)
	}
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 2, "state": "done", "conclusion": "测试完成"},
	}})
	if got := gateLine(gateNotice(t, srv, wf), "next:"); got != "" {
		t.Fatalf("没有可开工的待办时不该有 next: 行：%q", got)
	}
}

// 标题很长时截短，整行仍在一行内。
func TestNextLineTrimsLongTitle(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-next-long"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	long := strings.Repeat("很长的标题", 20)
	plan := gateCall(t, srv, "task_board", map[string]any{"action": "plan", "workflow_id": wf, "modules": []map[string]any{{"name": "核心"}}})
	if strings.Contains(plan, "error") {
		t.Fatalf("建模块失败: %s", plan)
	}
	out := gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "create", "title": long, "module": "核心", "description": "测试用"},
	}})
	if !strings.Contains(out, `"created": 1`) {
		t.Fatalf("建任务失败: %s", out)
	}
	next := gateLine(gateNotice(t, srv, wf), "next:")
	if next == "" || strings.Contains(next, "\n") || len([]rune(next)) > 80 || !strings.HasSuffix(next, "（按规划顺序）") {
		t.Fatalf("长标题应被截短且仍是一行：%q", next)
	}
}

// 同步工作流：有待办也没有 next: 行，回执与以前逐字节一致。
func TestNextLineAbsentInSyncReceipt(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-next-sync"
	seedRound(t, srv, wf)
	seedGateTasks(t, srv, wf, "todo", "todo")

	receipt := seedRound(t, srv, wf) // 同步一轮：约 1 秒后以超时回执返回
	if !strings.Contains(receipt, "\ntasks:") {
		t.Fatalf("同步回执应带 tasks: 行（否则这个用例没测到东西）：\n%s", receipt)
	}
	if strings.Contains(receipt, "next:") {
		t.Fatalf("同步工作流的回执不该有 next: 行：\n%s", receipt)
	}

	// 异步关着（只记过 hook、没开开关）同样没有。
	srv.store.RecordHookSeen(wf, time.Now())
	if strings.Contains(gateNotice(t, srv, wf), "\nnext:") {
		t.Fatal("异步没开时不该有 next: 行")
	}
}
