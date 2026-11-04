package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 分支默认沿用主会话的任务板（#284）的 MCP 侧：分支（会话目录没登记进项目）对主会话的任务只读，可以新建自己的、接手指派给自己的、
// 往规划树里追加自己的节点。这条边界是结构性的，与项目的访问控制开没开（off / audit / enforce）无关——
// 分支的目录不在项目里，访问控制的闸认不出它，不额外加这道限制它就能改主会话板上的任何东西。

func TestInheritedBranchSharesBoardAndCreatesOwnTasks(t *testing.T) {
	f := branchAssignFixture(t)
	ctx := context.Background()
	pkey := store.ProjectBoardKey(f.project.ID)

	why, err := f.srv.store.BoardWhyOf(ctx, "wf-solo")
	if err != nil || why.Code != store.BoardWhyInherited || why.From != "wf-a" || why.Key != pkey {
		t.Fatalf("wf-solo 应沿用主会话的项目板: %+v %v", why, err)
	}
	seq := f.batchTask("wf-solo", "分支自己的任务")
	it, err := f.srv.store.GetWorkItemBySeq(ctx, "wf-a", seq)
	if err != nil || it.WorkflowID != "wf-solo" || it.BoardKey != pkey {
		t.Fatalf("分支的任务应落在主会话的项目板上、主会话按板查得到: %+v %v", it, err)
	}
	list := callToolText(t, f.srv, "task_board", f.as("wf-a", map[string]any{"action": "list"}))
	if !strings.Contains(list, "分支自己的任务") {
		t.Fatalf("主会话的清单里应能看到分支的任务: %s", list)
	}
}

func TestInheritedBranchIsReadOnlyOnOthersTasks(t *testing.T) {
	for _, mode := range []string{"off", "audit", "enforce"} {
		t.Run(mode, func(t *testing.T) {
			f := branchAssignFixture(t)
			f.mode(mode)
			ctx := context.Background()
			mainSeq := f.batchTask("wf-a", "主会话的任务")

			// 别人建的任务：只读，三档一样；文案点明沿用主会话的板与能做什么，被拒的改动不落库。
			text := f.updateFails("wf-solo", mainSeq, map[string]any{"progress": "我想改"}, "你所在的分支沿用主会话（wf-a）的任务板")
			if !strings.Contains(text, "可以新建自己的任务、接手指派给你的任务") {
				t.Fatalf("拒绝文案应写明分支能做什么: %s", text)
			}
			f.updateFails("wf-solo", mainSeq, map[string]any{"state": "doing"}, "对别人建的任务只读")
			f.updateFails("wf-solo", mainSeq, map[string]any{"note": "补一句"}, "对别人建的任务只读")
			if it, err := f.srv.store.GetWorkItemBySeq(ctx, "wf-a", mainSeq); err != nil || it.Progress != "" || it.State != model.WorkStateTodo {
				t.Fatalf("被拒绝的改动不该落库: %+v %v", it, err)
			}
			// 读不受限。
			if got := callToolText(t, f.srv, "workflow_context", f.as("wf-solo", map[string]any{"action": "task_get", "task_id": mainSeq})); !strings.Contains(got, "主会话的任务") {
				t.Fatalf("分支应能读主会话的任务: %s", got)
			}

			// 对照：项目里的普通 Agent（目录在项目里）不受这条结构性限制，仍按项目自己的访问控制档位走。
			if mode != "enforce" {
				if res := f.update("wf-b", mainSeq, map[string]any{"progress": "B 改的"}); res["status"] != "updated" {
					t.Fatalf("%s 档下项目里的普通 Agent 仍按原规则放行: %v", mode, res)
				}
			}

			// 自己建的任务：照常能建、能改，没有任何违规提示。
			own := f.batchTask("wf-solo", "分支自己的任务")
			res := f.update("wf-solo", own, map[string]any{"progress": "自己的进展"})
			if res["status"] != "updated" || hintOf(res) != "" {
				t.Fatalf("分支应能改自己建的任务: %v", res)
			}
			// 主会话不受影响：能改自己的，也能改分支建的（它是项目里的 Agent，按项目档位）。
			if mode != "enforce" {
				if res := f.update("wf-a", own, map[string]any{"progress": "主会话看过"}); res["status"] != "updated" {
					t.Fatalf("主会话在 %s 档下应能改板上的任务: %v", mode, res)
				}
			}
		})
	}
}

func TestInheritedBranchAcceptsAssignedTasksOnly(t *testing.T) {
	for _, mode := range []string{"off", "enforce"} {
		t.Run(mode, func(t *testing.T) {
			f := branchAssignFixture(t)
			f.mode(mode)
			seq := f.batchTask("wf-a", "要派的任务")
			other := f.batchTask("wf-a", "没派给它的任务")

			// 沿用主会话的板：同板检查通过，主会话能把自己建的任务派给它。
			res := f.update("wf-a", seq, map[string]any{"assignee": "wf-solo"})
			if res["status"] != "updated" || hintOf(res) != "" {
				t.Fatalf("派给沿用主会话板的分支应成功: %v", res)
			}
			// 分支接手、交付、主会话验收。
			acc := f.update("wf-solo", seq, map[string]any{"claim": "accept"})
			if asMap(acc["task"])["state"] != "doing" {
				t.Fatalf("接取后应是 doing: %v", acc)
			}
			// 接手了一条，不等于能改别的：没派给它的任务仍只读，也不能替别人接取。
			f.updateFails("wf-solo", other, map[string]any{"progress": "顺手改"}, "沿用主会话（wf-a）的任务板")
			f.updateFails("wf-solo", other, map[string]any{"claim": "accept"}, "")
			dlv := f.update("wf-solo", seq, map[string]any{"claim": "deliver", "note": "做完了", "conclusion": "已完成并验证"})
			if asMap(dlv["task"])["state"] != "review" {
				t.Fatalf("交付后应是 review: %v", dlv)
			}
			// 分支不能自己验收，也不能把任务派给别人（它不是主会话）。
			f.updateFails("wf-solo", seq, map[string]any{"claim": "accept_delivery"}, "验收")
			f.updateFails("wf-solo", other, map[string]any{"assignee": "wf-b"}, "")
			done := f.update("wf-a", seq, map[string]any{"claim": "accept_delivery"})
			if asMap(done["task"])["state"] != "done" {
				t.Fatalf("主会话验收应通过: %v", done)
			}
		})
	}
}

func TestInheritedBranchPlanIsAppendOnly(t *testing.T) {
	for _, mode := range []string{"off", "enforce"} {
		t.Run(mode, func(t *testing.T) {
			f := branchAssignFixture(t)
			f.mode(mode)
			plan := func(wf string, extra map[string]any) map[string]any {
				t.Helper()
				args := map[string]any{"action": "plan"}
				for k, v := range extra {
					args[k] = v
				}
				return f.do("task_board", f.as(wf, args))
			}
			planFails := func(wf string, extra map[string]any, sub string) {
				t.Helper()
				args := map[string]any{"action": "plan"}
				for k, v := range extra {
					args[k] = v
				}
				f.fail("task_board", f.as(wf, args), sub)
			}
			mods := func(nodes ...map[string]any) map[string]any {
				items := make([]any, len(nodes))
				for i, n := range nodes {
					items[i] = n
				}
				return map[string]any{"modules": items}
			}
			feats := func(names ...string) []any {
				out := make([]any, len(names))
				for i, n := range names {
					out[i] = map[string]any{"name": n}
				}
				return out
			}

			// 主会话先规划；分支追加自己的模块与功能：放行。
			plan("wf-a", mods(map[string]any{"name": "终端", "description": "终端相关", "features": feats("历史日志")}))
			res := plan("wf-solo", mods(map[string]any{"name": "分支专题", "features": feats("调研")}))
			if res["status"] != "applied" {
				t.Fatalf("分支追加新节点应放行: %v", res)
			}
			// 同名节点直接沿用：重复提交主会话的计划不算改动。
			if again := plan("wf-solo", mods(map[string]any{"name": "终端", "features": feats("历史日志")})); again["status"] != "unchanged" {
				t.Fatalf("同名节点应直接沿用: %v", again)
			}
			// 别人建的节点只读：改名、移除、改说明、reorder 都被拒绝。
			planFails("wf-solo", mods(map[string]any{"name": "终端", "rename": "终端子系统"}), "对已有的规划节点只读")
			planFails("wf-solo", mods(map[string]any{"name": "终端", "features": []any{map[string]any{"name": "历史日志", "remove": true}}}), "不能移除")
			planFails("wf-solo", mods(map[string]any{"name": "终端", "description": "我来改说明"}), "不能改说明")
			planFails("wf-solo", map[string]any{"modules": mods(map[string]any{"name": "终端"})["modules"], "reorder": true}, "不能调整（reorder）")
			// task_board batch 里夹带的 modules 同样受限：先规划失败，ops 一条都不执行。
			f.fail("task_board", f.as("wf-solo", map[string]any{"action": "batch",
				"modules": []any{map[string]any{"name": "终端", "rename": "X"}},
				"ops":     []any{map[string]any{"title": "不该被建出来的任务", "kind": "feature"}}}), "对已有的规划节点只读")
			if text := callToolText(t, f.srv, "task_board", f.as("wf-a", map[string]any{"action": "list"})); strings.Contains(text, "不该被建出来的任务") {
				t.Fatalf("规划失败时 ops 不该执行: %s", text)
			}
			// 自己建的节点照常能改名。
			if r := plan("wf-solo", mods(map[string]any{"name": "分支专题", "rename": "分支专题二"})); r["status"] != "applied" {
				t.Fatalf("分支应能改自己建的节点: %v", r)
			}
			// 主会话不受这条限制。
			if r := plan("wf-a", mods(map[string]any{"name": "终端", "rename": "终端子系统"})); r["status"] != "applied" {
				t.Fatalf("主会话应能改自己建的节点: %v", r)
			}
		})
	}
}

// 「规划只能追加」的判定本身：没有策略、不是客人的 Agent 不受限；客人（沿用中的、或已结束但任务仍留在主会话板上的）只能追加；
// 被用户指定为项目管理 Agent 的客人不受这条限制——那是用户明确给的授权，与任务级权限里「管理者全部能做」一致。
func TestWorkPolicyAppendOnly(t *testing.T) {
	agent := func(mut func(a *store.WorkActor)) *workPolicy {
		a := store.WorkActor{Kind: model.WorkActorAgent, WorkflowID: "wf-x"}
		mut(&a)
		return &workPolicy{actor: a}
	}
	cases := []struct {
		name string
		p    *workPolicy
		want bool
	}{
		{"没有策略", nil, false},
		{"普通 Agent", agent(func(a *store.WorkActor) {}), false},
		{"普通 Agent 是项目管理者", agent(func(a *store.WorkActor) { a.Manager = true }), false},
		{"沿用中的分支", agent(func(a *store.WorkActor) { a.InheritedFrom = "wf-main" }), true},
		{"已结束但任务仍在主会话板上的分支", agent(func(a *store.WorkActor) { a.InheritedFrom, a.InheritedEnded = "wf-main", true }), true},
		{"被指定为项目管理 Agent 的分支", agent(func(a *store.WorkActor) { a.InheritedFrom, a.Manager = "wf-main", true }), false},
	}
	for _, c := range cases {
		if got := c.p.appendOnly(); got != c.want {
			t.Errorf("%s: appendOnly() = %v，应为 %v", c.name, got, c.want)
		}
	}
}

// 结束分支不能让它的权限反而变大：关系结束后，任务仍留在主会话板上的分支继续是客人，只读别人的任务；文案说明「已经结束」。
func TestEndedBranchStaysGuestOnMainBoard(t *testing.T) {
	f := branchAssignFixture(t)
	f.mode("enforce")
	ctx := context.Background()
	mainSeq := f.batchTask("wf-a", "主会话的任务")
	own := f.batchTask("wf-solo", "分支自己的任务") // 沿用期间建，任务留在主会话的项目板上

	if _, err := f.srv.store.CloseBranch(ctx, "wf-solo", model.BranchCreatedByHuman); err != nil {
		t.Fatal(err)
	}
	text := f.updateFails("wf-solo", mainSeq, map[string]any{"progress": "结束后想改"}, "你所在的分支已经结束，但你的任务仍留在主会话（wf-a）的任务板上")
	if !strings.Contains(text, "只能新建、修改自己的任务") {
		t.Fatalf("文案应写明结束后能做什么: %s", text)
	}
	if res := f.update("wf-solo", own, map[string]any{"progress": "结束后收尾"}); res["status"] != "updated" {
		t.Fatalf("结束后仍能改自己的任务: %v", res)
	}
	// 目录就在项目里的分支（wf-b）是项目的成员，不是客人：不受这条限制。
	if parent, _, err := f.srv.store.BoardGuestOf(ctx, "wf-b"); err != nil || parent != "" {
		t.Fatalf("目录在项目里的分支不是客人: %q %v", parent, err)
	}
}
