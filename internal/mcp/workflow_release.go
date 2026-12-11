package mcp

import (
	"fmt"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 工作流编号的懒释放（#322，store/workflow_release.go）在智能体这一侧的体现：
// 用一个编号开新会话时，编号上原来只有已归档的会话，它们会被整体移走。回执头里说清楚这件事，网页那边另发一条事件让页面重取。

// releasedNote 是回执头里的 workflow_released 行；没有发生释放时为空串（回执与以前逐字节一致）。
func releasedNote(rel *model.WorkflowRelease) string {
	if rel == nil {
		return ""
	}
	return fmt.Sprintf("workflow_released: 编号 %q 原先对应一条已归档的会话（%d 轮），它已被移到 %q（归档库里仍可查看、取消归档）；"+
		"这一轮是 %q 上全新的会话。任务、文档、确认卡、常驻规则等按编号保存的内容照旧，旧会话的轮次、收件箱、阶段、检查点、备忘与草稿留在旧会话里。",
		rel.WorkflowID, rel.Rounds, rel.MovedTo, rel.WorkflowID)
}

// notifyReleased 把「这两个编号名下的会话整体换了编号」推给网页：页面丢掉它们的本地缓存并整表重取。
func (s *Server) notifyReleased(rel *model.WorkflowRelease) {
	if rel == nil || s.onUpdate == nil {
		return
	}
	s.onUpdate("workflow_ids_changed", map[string]any{"workflow_ids": []string{rel.WorkflowID, rel.MovedTo}, "reason": "released"})
}
