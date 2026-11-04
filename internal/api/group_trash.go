package api

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 群聊回收站（#321）：已归档群聊的删除、「最近删除」列表与恢复。语义、不变量与快照格式见 internal/store/group_trash.go。
// 这些接口都在 /api/v1 之下：只认人类登录的 JWT，MCP 令牌一律 403（智能体不能删群，也没有对应的 MCP 工具）。
// 没有「立即彻底删除」：保留期满由后台清理（与会话回收站共用同一个清理循环与保留期设置，见 sweepTrash）。

// groupTrashItemView 是「最近删除」列表里的一个群：回收站条目的元数据加剩余天数。
type groupTrashItemView struct {
	model.GroupTrash
	// DaysLeft 是离自动清理还有几天（向上取整，最少 0）。
	DaysLeft int `json:"days_left"`
}

func newGroupTrashItemView(e model.GroupTrash, now time.Time) groupTrashItemView {
	left := e.ExpiresAt.Sub(now)
	days := 0
	if left > 0 {
		days = int((left + 24*time.Hour - 1) / (24 * time.Hour))
	}
	return groupTrashItemView{GroupTrash: e, DaysLeft: days}
}

// groupBindingProjectID 把群绑定的项目字段（项目编号的十进制字符串）转成审计用的项目编号；不是编号记 0（不属于任何项目）。
func groupBindingProjectID(binding string) uint {
	n, err := strconv.ParseUint(strings.TrimSpace(binding), 10, 32)
	if err != nil {
		return 0
	}
	return uint(n)
}

// PreviewGroupTrash GET /api/v1/groups/:id/trash-preview
// 只读：删除这个群的范围（消息、成员、体积）、将被撤销的群授权、未读 @ 提醒条数、确认框要求输入的名字，以及现在能不能删（blockers 非空 = 不能）。
func (h *APIHandler) PreviewGroupTrash(c *gin.Context) {
	p, err := h.store.PreviewGroupTrash(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

// TrashGroup POST /api/v1/groups/:id/trash  {"confirm_name": "…"}
// 把一个已归档的群整个移进回收站。confirm_name 必须与预览里给出的群名一致（服务端核对）。
func (h *APIHandler) TrashGroup(c *gin.Context) {
	var req struct {
		ConfirmName string `json:"confirm_name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体应是 {\"confirm_name\": \"群名\"}"})
		return
	}
	ctx := c.Request.Context()
	gid := c.Param("id")
	res, err := h.store.TrashGroup(ctx, store.GroupTrashInput{GroupID: gid, ConfirmName: req.ConfirmName})
	if err != nil {
		respondDocError(c, err)
		return
	}
	entry := res.Entry
	h.humanAudit(c, groupBindingProjectID(entry.ProjectID), model.AuditGroupTrash, "group", gid, entry.Title, groupTrashAuditDetail(entry, res.RetractedMentions))
	// 被撤销的每条群授权在它所属的项目名下各记一条 revoke：项目的审计页看得到「这条授权是随群删除被撤销的」。
	for _, g := range res.Grants {
		h.humanAudit(c, g.ProjectID, model.AuditRevoke, g.ScopeKind, g.ScopeRef, "→group:"+gid,
			map[string]any{"grant_id": g.ID, "via": "group.trash", "trash_id": entry.ID})
	}
	h.touchGroup(gid)
	h.broker.Broadcast("group_trashed", gin.H{"group_id": gid, "trash_id": entry.ID})
	c.JSON(http.StatusOK, gin.H{"status": "ok", "trash": newGroupTrashItemView(*entry, time.Now()), "revoked_grants": res.Grants})
}

// ListGroupTrash GET /api/v1/trash/groups —— 群聊的「最近删除」：按删除时间倒序，不含快照正文。
func (h *APIHandler) ListGroupTrash(c *gin.Context) {
	list, err := h.store.ListGroupTrash(c.Request.Context())
	if err != nil {
		respondDocError(c, err)
		return
	}
	now := time.Now()
	items := make([]groupTrashItemView, 0, len(list))
	for _, e := range list {
		items = append(items, newGroupTrashItemView(e, now))
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "retention_days": store.TrashRetentionDays()})
}

// RestoreGroupTrash POST /api/v1/trash/groups/:id/restore —— 把一个群原样恢复（仍是已归档状态）。
// 群级授权不会被恢复：结果里的 revoked_grants 列出删除时被撤销的授权，由用户决定要不要重新授权。
func (h *APIHandler) RestoreGroupTrash(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "回收站条目编号不对"})
		return
	}
	res, err := h.store.RestoreGroupTrash(c.Request.Context(), uint(id))
	if err != nil {
		respondDocError(c, err)
		return
	}
	h.humanAudit(c, groupBindingProjectIDOf(h, c.Request.Context(), res), model.AuditGroupRestore, "group", res.GroupID, res.Title, map[string]any{
		"trash_id": id, "messages": res.Messages, "members": res.Members, "left_members": res.LeftMembers,
		"project_cleared": res.ProjectCleared, "revoked_grants_not_restored": len(res.RevokedGrants),
	})
	h.touchGroup(res.GroupID)
	h.broker.Broadcast("group_restored", gin.H{"group_id": res.GroupID, "trash_id": id})
	c.JSON(http.StatusOK, gin.H{"status": "ok", "result": res})
}

// groupBindingProjectIDOf 恢复之后按群现在的绑定找项目（绑定被清空时记 0）。
func groupBindingProjectIDOf(h *APIHandler, ctx context.Context, res *store.GroupTrashRestoreResult) uint {
	if g, err := h.store.GetGroup(ctx, res.GroupID); err == nil {
		return groupBindingProjectID(g.ProjectID)
	}
	return 0
}

// groupTrashAuditDetail 只记数量与体积，从不含群聊正文。
func groupTrashAuditDetail(e *model.GroupTrash, retractedMentions int) map[string]any {
	return map[string]any{
		"trash_id": e.ID, "messages": e.Messages, "members": e.Members, "active_members": e.ActiveMembers,
		"revoked_grants": e.GrantCount, "retracted_mentions": retractedMentions,
		"size_bytes": e.SizeBytes, "expires_at": e.ExpiresAt.Format(time.RFC3339),
	}
}

// sweepGroupTrash 清理一次保留期满的群聊条目：每清掉一条记一条审计（actor = system，只记数量，不含正文）。
func (s *Server) sweepGroupTrash(ctx context.Context, now time.Time) {
	gone, err := s.store.PurgeExpiredGroupTrash(ctx, now)
	if err != nil {
		log.Printf("[trash] 清理期满的群聊回收站条目失败: %v", err)
		return
	}
	for i := range gone {
		e := &gone[i]
		_, _ = s.store.AddAuditEvent(ctx, store.AuditInput{
			ProjectID: groupBindingProjectID(e.ProjectID),
			ActorKind: "system", ActorRef: "system", ActorLabel: "系统（回收站到期清理）",
			Action: model.AuditGroupPurge, ScopeKind: "group", ScopeRef: e.GroupID, Target: e.Title,
			Detail: map[string]any{"trash_id": e.ID, "messages": e.Messages, "members": e.Members, "revoked_grants": e.GrantCount, "size_bytes": e.SizeBytes},
		})
	}
	if len(gone) > 0 {
		log.Printf("[trash] 已彻底清理 %d 个保留期满的已删除群聊", len(gone))
	}
}
