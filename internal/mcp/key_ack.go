package mcp

import (
	"context"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 重点消息「已确认」的静默回执在 MCP 层的落点（#377，D-568；文案在 internal/asyncmode/ack.go，认领在 store.ClaimKeyNoticeAcks）：
//   - 反馈回执头里的 ack: 行（interactive_feedback / continue_feedback_session，紧跟 track: 行）；
//   - workflow_context(inbox) 返回的最前面（track: 行之后）；
//   - chat(action:"read") 返回里的 ack 与 acked_notices 字段；
//   - 其余所有工具：回执末尾追加的 ack: 文本块（decorateToolResult → appendKeyAckNotice，机制同 inbox: / mode / resident 提示）。
//
// 四处共用同一次「认领」：用户确认的每一条重点消息只会在其中一处出现一次（认领即记「已告知」，ack_told_at），
// 所以智能体不会为同一件事被重复提醒；批量确认在同一次认领里合并成一行。hook 的轮询（inbox_peek source=hook）与安装检查
// 不经过这里：hook 不是智能体，不能替它「读到」确认。
//
// 这是静默的：不碰收件箱、不计未读、不触发 hook 提醒与 stop 追问、不是收尾门的条件，也不是批准或回复。
// 只对异步生效的工作流出现：同步会话与没配置过异步的工作流，回执、收件箱与 chat read 逐字节不变（INV-2）；
// 同步会话里没有 ack: 行可以承载「已告知」，所以也不认领，确认留着（新鲜期内重新异步生效时再告知）。
// 这是软提示：探测或认领出错就当没有，不能因此拖垮回执。

// claimKeyAcks 认领这个工作流里新鲜的、还没告知智能体的确认；返回的会话行按确认时间从早到晚，AckToldAt 已是认领时间。
// 认领成功后把每一条推给网页（session_updated），让卡片上的「智能体已知晓」跟着翻转。
func (s *Server) claimKeyAcks(ctx context.Context, workflowID string, now time.Time) []model.FeedbackSession {
	workflowID = strings.TrimSpace(workflowID)
	// 绝大多数回执都没有新确认：先走一次只读探测，不为此去查模式状态、更不开写事务。
	if workflowID == "" || !s.store.HasUntoldKeyNoticeAcks(ctx, workflowID, now) {
		return nil
	}
	info, err := s.store.WorkflowModeInfo(ctx, workflowID, now)
	if err != nil || !info.State.Effective {
		return nil
	}
	claimed, err := s.store.ClaimKeyNoticeAcks(ctx, workflowID, now)
	if err != nil || len(claimed) == 0 {
		return nil // 出错时没有被记成已告知，下一次回执还会再试
	}
	if s.onUpdate != nil {
		for i := range claimed {
			s.onUpdate("session_updated", &claimed[i])
		}
	}
	return claimed
}

// keyAckItems 把认领到的会话行换成文案要用的条目（标题与确认时间）。
func keyAckItems(rows []model.FeedbackSession) []asyncmode.AckItem {
	items := make([]asyncmode.AckItem, 0, len(rows))
	for _, r := range rows {
		it := asyncmode.AckItem{Title: r.Title}
		if r.AckedAt != nil {
			it.At = *r.AckedAt
		}
		items = append(items, it)
	}
	return items
}

// keyAckLine 认领并写成回执里的一行 ack:；没有新确认、同步会话或出错都返回空串。
func (s *Server) keyAckLine(ctx context.Context, workflowID string, now time.Time) string {
	return asyncmode.AckLine(keyAckItems(s.claimKeyAcks(ctx, workflowID, now)), now)
}

// appendKeyAckNotice 在工具回执末尾补上 ack: 文本块（与 inbox: / mode / resident 提示同一机制，见 decorateToolResult）：
// 智能体的下一次工具调用不论是哪个工具，都能读到一次用户的确认。
// interactive_feedback / continue_feedback_session 的回执头已经带了 ack: 行（并已记为告知），不重复；出错的回执不附。
// 它作为独立的文本块追加，不会碰坏 JSON 回执。
func (s *Server) appendKeyAckNotice(ctx context.Context, tool, workflowID string, res toolCallResult, now time.Time) toolCallResult {
	if res.IsError {
		return res
	}
	switch tool {
	case "interactive_feedback", "continue_feedback_session":
		return res
	}
	if line := s.keyAckLine(ctx, workflowID, now); line != "" {
		res.Content = append(res.Content, mcpContentItem{Type: "text", Text: line})
	}
	return res
}

// addKeyAckFields 给 chat(action:"read") 的返回补上确认回执：ack 是与回执头同样的那一行文字，acked_notices 是结构化的条目
// （session_id、title、acked_at）。没有新确认时什么都不加，返回与以前一致。确认不是消息，所以不影响 messages、has_more 与 note。
func (s *Server) addKeyAckFields(ctx context.Context, workflowID string, now time.Time, out map[string]any) {
	rows := s.claimKeyAcks(ctx, workflowID, now)
	if len(rows) == 0 {
		return
	}
	entries := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		e := map[string]any{"session_id": r.ID, "title": r.Title}
		if r.AckedAt != nil {
			e["acked_at"] = *r.AckedAt
		}
		entries = append(entries, e)
	}
	out["ack"] = asyncmode.AckLine(keyAckItems(rows), now)
	out["acked_notices"] = entries
}
