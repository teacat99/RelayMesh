package mcp

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/acl"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 任务级权限的接线（#175 B2c，设计稿 design/shared-task-board-b2.md 第 7 节）。
//
// 规则本身在 store 层（internal/store/work_assign.go：角色 × 操作矩阵、三档策略），这里只做两件事：
//
//  1. 进入 store 之前确定「依据」：这次调用的 Agent 是不是这个项目的管理 Agent（持有 tasks 范围授权，或项目范围的 edit 以上授权），
//     以及策略档位（取任务所在项目的访问控制模式）。查库全在这一层完成——单连接 SQLite 下，store 的事务回调里不能再回头查授权；
//  2. store 返回之后把结果记进审计：audit 档的 res.Violations（照常执行了、但若启用强制会被拒绝）记成 would_deny，
//     enforce 档的真实拒绝记成 would_deny=false。
//
// 与「工作流范围闸」（acl_gate.go）互补：那个闸管「按工作流编号访问别人的数据」，这里管「共享板上谁能改哪条任务」。
// 项目在 off 档、独立板、没有归入项目的工作流：策略为 off，与以前一样什么都不校验。
//
// 主会话把自己建的任务派给自己的分支是普通 Agent 不能指派这条规则的一个带范围例外（#236 P5）：
// 它与各分支的关系（活动与否、开放范围里「任务」是不是派单）在这里现查，放进 WorkActor.Branches；规则本身在 store 层的 branchAssignCheck。

// workPolicy 是一次 MCP 任务调用里任务级权限的依据。
type workPolicy struct {
	s      *Server
	actor  store.WorkActor
	proj   *model.Project // 非 nil = 任务板属于一个开了访问控制（audit / enforce）的项目
	caller *aclCaller
}

// newWorkPolicy 为一次任务调用确定操作者、是否管理 Agent 与策略档位。
func (s *Server) newWorkPolicy(ctx context.Context, workflowID, sessionID string) *workPolicy {
	wf := strings.TrimSpace(workflowID)
	p := &workPolicy{s: s, actor: store.WorkActor{Kind: model.WorkActorAgent, SessionID: strings.TrimSpace(sessionID), WorkflowID: wf}}
	// 主会话任务板上的「客人」（#284，见 store.BoardGuestOf：沿用主会话任务板的分支，或关系结束后任务仍留在主会话板上的分支）：
	// 在这张板上对别人建的任务强制只读，先于、也不依赖项目的访问控制档位——它自己的会话目录没登记进项目，caller.Project 是空的，
	// 不加这道结构性的限制，它就能改借来的那张板（可能是某个项目的板）上的任何任务；结束分支也不能让它的权限反而变大。
	// 读不出来时不加限制（和下面读不出项目一样回到原来的判定）；写入本身也要查同一个库，读不出来多半写不进去。
	if wf != "" {
		if parent, ended, err := s.store.BoardGuestOf(ctx, wf); err == nil && parent != "" {
			p.actor.InheritedFrom, p.actor.InheritedEnded, p.actor.Policy = parent, ended, store.WorkPolicyEnforce
		}
	}
	caller := aclCallerFrom(ctx)
	if wf == "" || caller == nil || caller.Project == nil {
		return p // 没归入项目，或项目在 off 档（闸只在 audit / enforce 档才记下项目）
	}
	// 以任务板为准：工作流的板是粘性的，目录归属后来变了也可能还留在原来的项目上。
	key, err := s.store.BoardKeyOf(ctx, wf)
	if err != nil {
		return p
	}
	pid, _, ok := store.ParseBoardKey(key)
	if !ok || pid == 0 {
		return p // 独立板：没有「项目管理 Agent」的说法
	}
	proj := caller.Project
	if proj.ID != pid {
		if proj, err = s.store.GetProject(ctx, pid); err != nil || proj == nil {
			return p
		}
	}
	switch proj.ACLMode {
	case acl.ModeAudit:
		if p.actor.Policy == store.WorkPolicyOff { // 沿用板上的分支已经是强制档，不降级
			p.actor.Policy = store.WorkPolicyAudit
		}
	case acl.ModeEnforce:
		p.actor.Policy = store.WorkPolicyEnforce
	default:
		return p
	}
	grants, _ := s.store.ActiveGrantsForCaller(ctx, proj.ID, caller.IdentityID, wf)
	p.actor.Manager = acl.CanManageTasks(caller.IdentityID, proj.ID, grants).Allow
	p.proj, p.caller = proj, caller
	// 主会话把自己建的任务派给自己的分支（#236 P5）：管理 Agent 本来就能指派，不必再查；
	// 读不出来就留空——失败即关闭，回到「普通 Agent 不能指派」。没有分支的工作流这里查到的是空集合，判定与升级前一致。
	if !p.actor.Manager {
		if sc, err := s.store.BranchScopeOf(ctx, wf); err == nil {
			p.actor.Branches = sc
		}
	}
	return p
}

// appendOnly 说明规划（task_board plan / batch 的 modules）是不是只能追加：沿用主会话任务板的分支对已有的规划节点只读（#284）。
// 被用户指定为项目管理 Agent 的不受这条限制——那是用户明确给的授权，与任务级权限里「管理者全部能做」一致。
func (p *workPolicy) appendOnly() bool {
	return p != nil && p.actor.InheritedFrom != "" && !p.actor.Manager
}

// forbiddenText 取任务级权限拒绝里写给智能体看的那句话；不是权限拒绝返回空串。
func forbiddenText(err error) string {
	var ae *store.AppError
	if errors.As(err, &ae) && ae.Kind == store.ErrForbidden {
		return ae.Message
	}
	return ""
}

// note 把一次写入的权限结果记进审计：seq 是被写的任务（新建失败时为 0）。
func (p *workPolicy) note(ctx context.Context, tool, action string, seq int, res *store.WorkItemResult, err error) {
	if p == nil || p.proj == nil {
		return
	}
	if seq == 0 && res != nil && res.Item != nil {
		seq = res.Item.Seq
	}
	target := tool + ":" + action
	if seq > 0 {
		target += "#" + strconv.Itoa(seq)
	}
	record := func(reason string, wouldDeny bool) {
		p.s.aclAudit(ctx, p.proj, p.caller, p.actor.WorkflowID, model.AuditACLDenied, model.AuditDeny, model.ScopeTasks,
			strconv.FormatUint(uint64(p.proj.ID), 10), target, store.AuditCrossReadDedupe,
			map[string]any{"mode": p.proj.ACLMode, "rule": "tasks", "reason": reason, "would_deny": wouldDeny, "manager": p.actor.Manager})
	}
	if res != nil {
		for _, v := range res.Violations {
			record(v, true)
		}
	}
	if msg := forbiddenText(err); msg != "" {
		record(msg, false)
	}
}

// hint 给回执用：普通 Agent 被 audit 档记了违规时，在回执里提醒一句（不阻止），免得它以为这条路一直走得通。
func (p *workPolicy) hint(res *store.WorkItemResult) string {
	if p == nil || p.proj == nil || res == nil || len(res.Violations) == 0 {
		return ""
	}
	return fmt.Sprintf("提示：项目「%s」的访问控制是 %s 档，这次写入照常执行了，但按规则它本该被拒绝（%s）；启用强制后会直接失败，请只改自己的任务，或请用户把你指定为项目管理 Agent。", p.proj.Name, p.proj.ACLMode, strings.Join(res.Violations, "；"))
}
