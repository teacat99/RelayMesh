package api

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 会话回收站（#292）：已归档会话的删除、「最近删除」列表与恢复。语义、不变量与快照格式见 internal/store/workflow_trash.go。
// 这些接口都在 /api/v1 之下：只认人类登录的 JWT，MCP 令牌一律 403（智能体不能删会话）。
// 没有「立即彻底删除」：保留期满由后台清理（见下面的 trashMaintenance）。

const (
	trashSweepFirstWait = 3 * time.Minute
	trashSweepInterval  = time.Hour
)

// trashItemView 是「最近删除」列表里的一条：回收站条目的元数据加剩余天数。
type trashItemView struct {
	model.WorkflowTrash
	// DaysLeft 是离自动清理还有几天（向上取整，最少 0）。
	DaysLeft int `json:"days_left"`
}

func newTrashItemView(e model.WorkflowTrash, now time.Time) trashItemView {
	left := e.ExpiresAt.Sub(now)
	days := 0
	if left > 0 {
		days = int((left + 24*time.Hour - 1) / (24 * time.Hour))
	}
	return trashItemView{WorkflowTrash: e, DaysLeft: days}
}

// PreviewWorkflowTrash GET /api/v1/workflows/:workflow_id/trash-preview
// 只读：删除这条会话的范围（轮数、追加条数、截图张数、体积）、确认框要求输入的名字，以及现在能不能删（blockers 非空 = 不能）。
func (h *APIHandler) PreviewWorkflowTrash(c *gin.Context) {
	p, err := h.store.PreviewWorkflowTrash(c.Request.Context(), c.Param("workflow_id"))
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

// TrashWorkflow POST /api/v1/workflows/:workflow_id/trash  {"confirm_name": "…"}
// 把一条已归档的会话整个移进回收站。confirm_name 必须与预览里给出的名字一致（服务端核对）。
func (h *APIHandler) TrashWorkflow(c *gin.Context) {
	var req struct {
		ConfirmName string `json:"confirm_name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体应是 {\"confirm_name\": \"会话名\"}"})
		return
	}
	ctx := c.Request.Context()
	wf := c.Param("workflow_id")
	entry, err := h.store.TrashWorkflow(ctx, store.TrashInput{WorkflowID: wf, ConfirmName: req.ConfirmName})
	if err != nil {
		respondDocError(c, err)
		return
	}
	h.humanAudit(c, h.trashProjectID(ctx, entry), model.AuditSessionTrash, "workflow", wf, entry.Title, trashAuditDetail(entry))
	h.broker.Broadcast("workflow_trashed", gin.H{"workflow_id": wf, "trash_id": entry.ID})
	c.JSON(http.StatusOK, gin.H{"status": "ok", "trash": newTrashItemView(*entry, time.Now())})
}

// ListWorkflowTrash GET /api/v1/trash/workflows —— 「最近删除」：按删除时间倒序，不含快照正文。
func (h *APIHandler) ListWorkflowTrash(c *gin.Context) {
	list, err := h.store.ListWorkflowTrash(c.Request.Context())
	if err != nil {
		respondDocError(c, err)
		return
	}
	now := time.Now()
	items := make([]trashItemView, 0, len(list))
	for _, e := range list {
		items = append(items, newTrashItemView(e, now))
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "retention_days": store.TrashRetentionDays()})
}

// RestoreWorkflowTrash POST /api/v1/trash/workflows/:id/restore —— 把一条原样恢复（仍是已归档状态，回到归档库）。
func (h *APIHandler) RestoreWorkflowTrash(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "回收站条目编号不对"})
		return
	}
	ctx := c.Request.Context()
	res, err := h.store.RestoreWorkflowTrash(ctx, uint(id))
	if err != nil {
		respondDocError(c, err)
		return
	}
	h.humanAudit(c, h.trashProjectIDOfWorkflow(ctx, res.WorkflowID), model.AuditSessionRestore, "workflow", res.WorkflowID, res.Title, map[string]any{
		"trash_id": id, "rounds": res.Rounds, "queued": res.Queued, "merged": res.Merged,
	})
	h.broker.Broadcast("workflow_restored", gin.H{"workflow_id": res.WorkflowID, "trash_id": id})
	c.JSON(http.StatusOK, gin.H{"status": "ok", "result": res})
}

// trashAuditDetail 只记数量与体积，从不含会话正文。
func trashAuditDetail(e *model.WorkflowTrash) map[string]any {
	return map[string]any{
		"trash_id": e.ID, "rounds": e.Rounds, "queued": e.Queued, "images": e.Images,
		"size_bytes": e.SizeBytes, "expires_at": e.ExpiresAt.Format(time.RFC3339),
	}
}

// trashProjectID 给审计找所属项目（按回收站条目记下的主机与项目目录）；找不到记 0（不属于任何项目）。
func (h *APIHandler) trashProjectID(ctx context.Context, e *model.WorkflowTrash) uint {
	return projectIDOfDir(ctx, h.store, e.HostName, e.ProjectDirectory)
}

// trashProjectIDOfWorkflow 恢复之后按工作流现在的项目归属找项目。
func (h *APIHandler) trashProjectIDOfWorkflow(ctx context.Context, wf string) uint {
	if p, err := h.store.ProjectOfWorkflow(ctx, wf); err == nil && p != nil {
		return p.ID
	}
	return 0
}

func projectIDOfDir(ctx context.Context, st *store.Store, host, dir string) uint {
	if dir == "" {
		return 0
	}
	if p, err := st.ProjectOfDir(ctx, host, dir); err == nil && p != nil {
		return p.ID
	}
	return 0
}

// ---------- 后台清理 ----------

// startTrashMaintenance 周期性清理保留期已满的回收站条目。重复调用无副作用；Shutdown 时随 stopTrashMaintenance 退出。
func (s *Server) startTrashMaintenance() {
	s.trashMaintMu.Lock()
	defer s.trashMaintMu.Unlock()
	if s.trashMaintCancel != nil || s.store == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.trashMaintCancel = cancel
	go func() {
		timer := time.NewTimer(trashSweepFirstWait)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			s.sweepTrash(ctx, time.Now())
			timer.Reset(trashSweepInterval)
		}
	}()
}

func (s *Server) stopTrashMaintenance() {
	s.trashMaintMu.Lock()
	defer s.trashMaintMu.Unlock()
	if s.trashMaintCancel != nil {
		s.trashMaintCancel()
		s.trashMaintCancel = nil
	}
}

// sweepTrash 清理一次：每清掉一条记一条审计（actor = system，只记数量，不含正文）。会话与群聊两个回收站在同一轮里清。
func (s *Server) sweepTrash(ctx context.Context, now time.Time) {
	s.sweepGroupTrash(ctx, now)
	gone, err := s.store.PurgeExpiredWorkflowTrash(ctx, now)
	if err != nil {
		log.Printf("[trash] 清理期满的回收站条目失败: %v", err)
		return
	}
	for i := range gone {
		e := &gone[i]
		_, _ = s.store.AddAuditEvent(ctx, store.AuditInput{
			ProjectID: projectIDOfDir(ctx, s.store, e.HostName, e.ProjectDirectory),
			ActorKind: "system", ActorRef: "system", ActorLabel: "系统（回收站到期清理）",
			Action: model.AuditSessionPurge, ScopeKind: "workflow", ScopeRef: e.WorkflowID, Target: e.Title,
			Detail: map[string]any{"trash_id": e.ID, "rounds": e.Rounds, "queued": e.Queued, "images": e.Images, "size_bytes": e.SizeBytes},
		})
	}
	if len(gone) > 0 {
		log.Printf("[trash] 已彻底清理 %d 条保留期满的已删除会话", len(gone))
	}
}
