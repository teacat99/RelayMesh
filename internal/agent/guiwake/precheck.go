package guiwake

import (
	"fmt"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// newPrecheck 是新建会话在点任何按钮之前的全部前置检查，只读快照、不动页面。返回第一个不满足的条件的错误码与说明；
// 全部满足时返回空串。
//
// 新建流程用它决定能不能开始；probe 的就绪度评估（termproto.EvaluateNewReadiness）与它逐项对应、次序也一致，
// ready_parity_test.go 逐个组合核对两边的结论，防止它们漂移。改这里的任何一条检查，都要同步改那边与那个测试。
func (s *snapshot) newPrecheck(repo string) (code, msg string) {
	if s.Sidebars != 1 {
		return termproto.GuiErrSelectorMissing, fmt.Sprintf("侧栏容器匹配了 %d 个（应为 1）", s.Sidebars)
	}
	groups := s.repoGroups(repo)
	if len(groups) != 1 {
		return termproto.GuiErrRepoNotFound, fmt.Sprintf("侧栏里该仓库分组出现了 %d 次（应为 1）", len(groups))
	}
	switch g := groups[0]; {
	case g.NewAgents == 0:
		return termproto.GuiErrNewAgentMissing, "该仓库分组里没有 New Agent 按钮"
	case g.NewAgents > 1:
		return termproto.GuiErrNewAgentAmbiguous, fmt.Sprintf("该仓库分组里有 %d 个 New Agent 按钮", g.NewAgents)
	case g.NewEnabled == 0:
		return termproto.GuiErrNewAgentDisabled, "该仓库分组里的 New Agent 按钮当前不可用"
	}
	if s.Blockers > 0 {
		return termproto.GuiErrBlockedDialog, fmt.Sprintf("界面上有 %d 个对话框 / 确认框，不在它们上面操作", s.Blockers)
	}
	if n := len(s.selectedRows()); n > 1 {
		return termproto.GuiErrSelectorAmbiguous, fmt.Sprintf("侧栏里有 %d 行同时处于选中状态", n)
	}
	if s.foregroundDraft("") {
		return termproto.GuiErrForegroundDraft, "用户正在前台的输入框里写东西，不抢焦点"
	}
	if s.orphanEditors() > 0 {
		return termproto.GuiErrDraftPresent, "界面上已经有一个新会话输入框，无法确认它属于哪个仓库，不使用"
	}
	return "", ""
}
