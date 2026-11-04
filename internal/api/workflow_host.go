package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 工作流级主机覆盖（#299）：会话页「编辑主机」对话框用的三个接口。语义、不变量与存储见 internal/store/workflow_host.go。
//
// 都在 /api/v1 之下：只认人类登录的 JWT，MCP 令牌一律 403——模型没有任何办法指定主机，「主机名由服务端决定」的前提不变。
// 改主机只需要登录（与重命名同级）：它改的是显示与分组用的标签，不涉及授权、凭据与任何机密。
// 每次生效的改动写一条审计（只记旧值 / 新值、行数与项目名，不含会话正文）并广播 workflow_host_changed。

// workflowHostBody 是 PUT 与预览的请求体。HostName 用指针区分「没给」与「给了空串」：
// 空串表示清除固定、回到自动；没给这个字段按格式错误处理，免得漏写字段就悄悄清掉用户的设置。
type workflowHostBody struct {
	HostName *string `json:"host_name"`
}

func bindWorkflowHostBody(c *gin.Context) (string, bool) {
	var req workflowHostBody
	if err := c.ShouldBindJSON(&req); err != nil || req.HostName == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体应是 {\"host_name\": \"主机名\"}（空字符串表示清除固定、回到自动）"})
		return "", false
	}
	return *req.HostName, true
}

// GetWorkflowHost GET /api/v1/workflows/:workflow_id/host
// 只读：这个会话当前的主机、用户固定的覆盖，以及清除覆盖之后会重新参与计算的来源（凭据绑定的主机、全局主机名）与所属项目。
func (h *APIHandler) GetWorkflowHost(c *gin.Context) {
	info, err := h.store.WorkflowHostInfoOf(c.Request.Context(), c.Param("workflow_id"))
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, info)
}

// PreviewWorkflowHost POST /api/v1/workflows/:workflow_id/host/preview  {"host_name": "…"}
// 只读预演：将改写多少行会话与排队中的追加、哪些轮仍在等回复，以及项目归属的前后对比（成员按「主机 + 目录」认，主机变了可能移出或加入项目）。
func (h *APIHandler) PreviewWorkflowHost(c *gin.Context) {
	host, ok := bindWorkflowHostBody(c)
	if !ok {
		return
	}
	res, err := h.store.SetWorkflowHost(c.Request.Context(), store.WorkflowHostRequest{WorkflowID: c.Param("workflow_id"), HostName: host}, false)
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"preview": res})
}

// SetWorkflowHost PUT /api/v1/workflows/:workflow_id/host  {"host_name": "…"}
// 固定（或用空串清除）这个会话的主机。固定时名下已有的会话与排队追加一并改成新主机；清除只是回到自动。幂等：重复提交同样的值是空操作（noop），不写审计、不广播。
func (h *APIHandler) SetWorkflowHost(c *gin.Context) {
	host, ok := bindWorkflowHostBody(c)
	if !ok {
		return
	}
	res, err := h.store.SetWorkflowHost(c.Request.Context(), store.WorkflowHostRequest{WorkflowID: c.Param("workflow_id"), HostName: host}, true)
	if err != nil {
		respondDocError(c, err)
		return
	}
	if res.Applied {
		h.auditWorkflowHost(c, res)
		h.broker.Broadcast("workflow_host_changed", gin.H{"workflow_id": res.WorkflowID, "op": res.Op, "host_name": res.ToHost})
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "result": res})
}

// auditWorkflowHost 记审计。一次改动可能让工作流移出一个项目、加入另一个：两个项目的审计页都要看到这件事，各记一条（内容相同）；
// 不属于任何项目时记 0（与回收站审计一致）。
func (h *APIHandler) auditWorkflowHost(c *gin.Context, res *store.WorkflowHostResult) {
	detail := map[string]any{
		"op": res.Op, "from_host": res.FromHost, "from_override": res.FromOverride, "to_host": res.ToHost,
		"sessions": res.SessionsToMove, "queued": res.QueuedToMove, "pending": res.Pending,
	}
	if res.ProjectBefore != nil {
		detail["project_before"] = res.ProjectBefore.Name
	}
	if res.ProjectAfter != nil {
		detail["project_after"] = res.ProjectAfter.Name
	}
	target := h.store.WorkflowTitleOf(c.Request.Context(), res.WorkflowID)

	var projects []uint
	if res.ProjectBefore != nil {
		projects = append(projects, res.ProjectBefore.ID)
	}
	if res.ProjectAfter != nil && (res.ProjectBefore == nil || res.ProjectAfter.ID != res.ProjectBefore.ID) {
		projects = append(projects, res.ProjectAfter.ID)
	}
	if len(projects) == 0 {
		projects = []uint{0}
	}
	for _, pid := range projects {
		h.humanAudit(c, pid, model.AuditSessionHost, "workflow", res.WorkflowID, target, detail)
	}
}
