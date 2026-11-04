package api

import (
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 智能体检索开关（#274）：用户决定 MCP 的 search 工具能不能替智能体做全文 / 语义检索。
// 这两个接口在登录保护之下（只有 Web 登录的用户能改；MCP 令牌调用一律 403，见 V9），智能体不能给自己开权限。

// GetAgentSearchAccess GET /api/v1/search/agent-access → {"keyword": true, "semantic": false}
// 全文默认开（只读本机索引、没有外发）；语义默认关（每次查询都会把查询词外发给嵌入服务）。
func (h *APIHandler) GetAgentSearchAccess(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	acc, err := h.store.AgentSearchAccess(c.Request.Context())
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, acc)
}

// UpdateAgentSearchAccess PUT /api/v1/search/agent-access {"keyword": true|false, "semantic": true|false}
// 两项都可选、至少给一项；没给的一项不动。生效立即（下一次 search 调用就按新值判定），并记一条审计（search.agent_access）。
func (h *APIHandler) UpdateAgentSearchAccess(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var body struct {
		Keyword  *bool `json:"keyword"`
		Semantic *bool `json:"semantic"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || (body.Keyword == nil && body.Semantic == nil) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体应为 {\"keyword\": true|false, \"semantic\": true|false}（至少给一项）"})
		return
	}
	acc, err := h.store.SetAgentSearchAccess(c.Request.Context(), body.Keyword, body.Semantic)
	if err != nil {
		respondDocError(c, err)
		return
	}
	detail := map[string]any{}
	if body.Keyword != nil {
		detail["keyword"] = *body.Keyword
	}
	if body.Semantic != nil {
		detail["semantic"] = *body.Semantic
	}
	h.humanAudit(c, 0, model.AuditSearchAgentAccess, "search", "agent", "", detail)
	log.Printf("[search] 智能体检索开关：全文=%v 语义=%v", acc.Keyword, acc.Semantic)
	c.JSON(http.StatusOK, acc)
}
