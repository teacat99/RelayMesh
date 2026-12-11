package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 「重点」级进度通知的确认接口（#275）。
//
//	POST /api/v1/sessions/:id/ack    确认「已收到」一条重点通知
//
// 规则：
//   - 只有网页登录会话能调用：它挂在受保护的 /api/v1 分组下，认证中间件对管理类接口一律拒绝 MCP 令牌（V9，403 mcp_token_forbidden），
//     所以智能体不能替用户确认；确认也不直接通知智能体——它是静默回执（#377，D-568）：这里只写 acked_at，智能体在异步对话里的
//     下一次工具调用才由 MCP 层认领、读到一行 ack:（只一次，不进收件箱，不是批准），认领后记 ack_told_at 并再广播一次 session_updated；
//   - 只对 kind = notice 且 notice_level = key 的会话有效：别的会话返回 400（code = not_key_notice），不存在返回 404；
//   - 幂等：重复确认返回同一条会话、changed = false，不改写第一次确认的时间，也不重复广播；
//   - 不改 updated_at、不进收件箱、不唤醒任何等待者、不改变回复窗口与收尾门。
//
// 确认之后广播两个事件：
//   - session_updated：载荷是确认后的完整会话（带 acked_at、此时还没有 ack_told_at），别的标签页据此把滑动条换成「已确认 · 时间」；
//     智能体被告知之后 MCP 层会再广播一条带 ack_told_at 的 session_updated，卡片换成「智能体已知晓」；
//   - key_notice_updated：{workflow_id, unacked_key_notices}，侧栏的「重点」徽标据此校准（不必重拉整张会话列表）。
func (h *APIHandler) AckKeyNotice(c *gin.Context) {
	ctx := c.Request.Context()
	session, changed, err := h.store.AckKeyNotice(ctx, c.Param("id"), time.Now())
	if err != nil {
		var ae *store.AppError
		switch {
		case errors.As(err, &ae) && ae.Kind == store.ErrNotFound:
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		case errors.As(err, &ae) && ae.Kind == store.ErrInvalidInput:
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "not_key_notice"})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		}
		return
	}

	// 响应与事件载荷都带上这个工作流此刻待确认的重点通知总数（与会话列表同一口径）
	h.attachWorkflowAggregates(ctx, []*model.FeedbackSession{session})
	if changed {
		h.broadcastSession("session_updated", session)
		if session.UnackedKeyNotices != nil && strings.TrimSpace(session.WorkflowID) != "" {
			h.broker.Broadcast("key_notice_updated", gin.H{
				"workflow_id":         session.WorkflowID,
				"unacked_key_notices": *session.UnackedKeyNotices,
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "changed": changed, "session": h.sessionPayload(session)})
}
