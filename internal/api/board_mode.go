package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 分支任务板模式（#379）的 Web 接口。设计与取舍见 .cursor/planning/2026-12-04-373-async-prompt-cleanup.md §3.7.1。
//
//   - GET /workflows/:workflow_id/board-mode                              现状：是不是分支、存的模式、实际用的板、能不能切（任务页的「任务板」开关据此渲染）；
//   - GET /workflows/:workflow_id/board-mode/preview?mode=auto|inherit|own  预检（只读）：切完在哪张板、独立板上有什么、要不要二选一、还会连带发生什么；
//   - PUT /workflows/:workflow_id/board-mode  { mode, content?, confirm?, expect? }  在一个事务里复查并执行，幂等。
//
// workflow_id 是分支自己的编号。只有网页开放：合并会让任务重新编号、删除是永久的，这两件事只能由人触发，不进 MCP。

// GetBoardMode GET /api/v1/workflows/:workflow_id/board-mode
// 不是分支时返回 is_branch=false（不是错误），界面据此不显示开关。
func (h *APIHandler) GetBoardMode(c *gin.Context) {
	view, err := h.store.BoardModeOf(c.Request.Context(), c.Param("workflow_id"))
	if err != nil {
		respondWorkError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"board_mode": view})
}

// PreviewBoardMode GET /api/v1/workflows/:workflow_id/board-mode/preview?mode=auto|inherit|own
// 只读：不写任何表。「切不了」（blocked）不是错误，由界面展示原因；不是分支 404，关系已结束 400。
func (h *APIHandler) PreviewBoardMode(c *gin.Context) {
	mode, ok := store.ParseBoardModeName(c.Query("mode"))
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "mode 必须是 auto、inherit 或 own"})
		return
	}
	plan, err := h.store.PlanBoardMode(c.Request.Context(), c.Param("workflow_id"), mode)
	if err != nil {
		respondWorkError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"plan": plan})
}

// SetBoardMode PUT /api/v1/workflows/:workflow_id/board-mode
//
//	{ "mode": "inherit|own|auto", "content"?: "merge|delete", "confirm"?: "delete", "expect"?: {"items": N, "modules": M} }
//
// 切到 inherit 而独立板上有内容时必须带 content 与预检时看到的 expect（数量不符 409，要重新预检）；delete 还要 confirm=delete。
// 已经是这个模式时什么都不改（changed=false）；失败时什么都不变（整个切换在一个事务里）。
func (h *APIHandler) SetBoardMode(c *gin.Context) {
	var req struct {
		Mode    string                 `json:"mode"`
		Content string                 `json:"content"`
		Confirm string                 `json:"confirm"`
		Expect  *store.BoardModeExpect `json:"expect"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式不对：" + err.Error()})
		return
	}
	mode, ok := store.ParseBoardModeName(req.Mode)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "mode 必须是 auto、inherit 或 own"})
		return
	}
	ctx := c.Request.Context()
	wf := c.Param("workflow_id")
	res, err := h.store.ApplyBoardMode(ctx, store.BoardModeInput{
		WorkflowID: wf,
		Mode:       mode,
		Content:    strings.ToLower(strings.TrimSpace(req.Content)),
		Confirm:    strings.ToLower(strings.TrimSpace(req.Confirm)),
		Expect:     req.Expect,
		By:         model.BranchCreatedByHuman,
	})
	if err != nil {
		respondWorkError(c, err)
		return
	}
	view, _ := h.store.BoardModeOf(ctx, wf) // 只是回显；读不出来不影响已经提交的切换
	if res.Changed {
		h.broadcastBoardModeChange(res, view)
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "changed": res.Changed, "result": res, "board_mode": view})
}

// broadcastBoardModeChange 让还开着的页面校准：分支关系（侧栏、页头、分支面板）、受影响的每一张任务板（清单缓存按板作废）、
// 合并 / 删除时的规划树，以及两边收件箱里新写的系统消息。
func (h *APIHandler) broadcastBoardModeChange(res *store.BoardModeResult, view *store.BoardModeView) {
	if h.broker == nil || res == nil || res.Plan == nil {
		return
	}
	p := res.Plan
	h.broadcastBranchChanged(p.Parent, p.WorkflowID, "board_mode")

	boards := make([]string, 0, 5)
	seen := map[string]bool{}
	add := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			boards = append(boards, k)
		}
	}
	add(p.FromBoard)
	add(p.ToBoard)
	add(p.ParentBoard)
	add(p.OwnBoard)
	if view != nil {
		add(view.BoardKey) // 切到「自动」时按规则解析，切完才知道落在哪张板
	}
	for _, k := range boards {
		h.broker.Broadcast("work_item_updated", gin.H{"workflow_id": p.WorkflowID, "board_key": k, "bulk": true})
	}
	if res.Content != "" { // 合并 / 删除动了规划树
		h.broadcastWorkModules(p.WorkflowID, p.OwnBoard)
		h.broadcastWorkModules(p.Parent, p.ParentBoard)
	}
	h.broker.Broadcast("queued_feedback_updated", gin.H{"workflow_id": p.WorkflowID})
	h.broker.Broadcast("queued_feedback_updated", gin.H{"workflow_id": p.Parent})
}
