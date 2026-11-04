package api

import (
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 智能体检索额度（#303 C）：用户决定 MCP 的 search 工具每个令牌每分钟最多查几次（全文 / 语义），以及语义检索全体令牌合计每分钟几次。
// 这两个接口在登录保护之下（只有 Web 登录的用户能改；MCP 令牌调用一律 403，见 V9），智能体不能给自己加额度。

// agentQuotaView 是接口的返回：三个当前值，外加默认值、取值范围和「是不是还是默认」，设置页据此标范围、做同样的校验、决定「恢复默认」按钮能不能点。
type agentQuotaView struct {
	store.AgentSearchQuota
	Defaults  store.AgentSearchQuota       `json:"defaults"`
	Limits    store.AgentSearchQuotaLimits `json:"limits"`
	IsDefault bool                         `json:"is_default"`
}

func agentQuotaViewOf(q store.AgentSearchQuota) agentQuotaView {
	def := store.DefaultAgentSearchQuota()
	return agentQuotaView{AgentSearchQuota: q, Defaults: def, Limits: store.AgentSearchQuotaBounds(), IsDefault: q == def}
}

// applyAgentSearchQuota 把额度里「语义合计」同步给语义检索自己的「查询向量外发」限速（网页搜索框与智能体共用它，缓存命中不占次数）。
// search 工具的三项额度不需要在这里推送：它每次调用都会读设置，改了下一次调用就生效。
func (h *APIHandler) applyAgentSearchQuota(q store.AgentSearchQuota) {
	if h.semctl != nil {
		h.semctl.SetQueriesPerMinute(q.SemanticGlobalPerMinute)
	}
}

// GetAgentSearchQuota GET /api/v1/search/agent-quota →
// {"keyword_per_minute": 60, "semantic_per_minute": 6, "semantic_global_per_minute": 30, "defaults": {...}, "limits": {...}, "is_default": true}
func (h *APIHandler) GetAgentSearchQuota(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	q, err := h.store.AgentSearchQuota(c.Request.Context())
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, agentQuotaViewOf(q))
}

// UpdateAgentSearchQuota PUT /api/v1/search/agent-quota
//
//	{"keyword_per_minute": n, "semantic_per_minute": n, "semantic_global_per_minute": n}   三项都可选、至少给一项，没给的不动
//	{"reset": true}                                                                       恢复默认（不能和具体数值一起给）
//
// 校验：每项在范围内，且语义合计不小于每个令牌的额度；不合法返回 400 与说明，库里不变。生效立即（下一次 search 调用就按新额度判定），
// 并记一条审计（search.agent_quota，只含被改项的新值或 reset: true）。
func (h *APIHandler) UpdateAgentSearchQuota(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var body struct {
		KeywordPerMinute        *int  `json:"keyword_per_minute"`
		SemanticPerMinute       *int  `json:"semantic_per_minute"`
		SemanticGlobalPerMinute *int  `json:"semantic_global_per_minute"`
		Reset                   *bool `json:"reset"`
	}
	const hint = "请求体应为 {\"keyword_per_minute\": 数字, \"semantic_per_minute\": 数字, \"semantic_global_per_minute\": 数字}（至少给一项，都是整数），或 {\"reset\": true}（恢复默认）"
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": hint})
		return
	}
	patch := store.AgentSearchQuotaPatch{
		KeywordPerMinute: body.KeywordPerMinute, SemanticPerMinute: body.SemanticPerMinute, SemanticGlobalPerMinute: body.SemanticGlobalPerMinute,
	}
	reset := body.Reset != nil && *body.Reset
	switch {
	case reset && !patch.Empty():
		c.JSON(http.StatusBadRequest, gin.H{"error": "reset 不能和具体的额度数值一起给：要么恢复默认，要么修改数值"})
		return
	case !reset && patch.Empty():
		c.JSON(http.StatusBadRequest, gin.H{"error": hint})
		return
	}

	ctx := c.Request.Context()
	var (
		q      store.AgentSearchQuota
		err    error
		detail = map[string]any{}
	)
	if reset {
		q, err = h.store.ResetAgentSearchQuota(ctx)
		detail["reset"] = true
	} else {
		q, err = h.store.SetAgentSearchQuota(ctx, patch)
		if patch.KeywordPerMinute != nil {
			detail["keyword_per_minute"] = q.KeywordPerMinute
		}
		if patch.SemanticPerMinute != nil {
			detail["semantic_per_minute"] = q.SemanticPerMinute
		}
		if patch.SemanticGlobalPerMinute != nil {
			detail["semantic_global_per_minute"] = q.SemanticGlobalPerMinute
		}
	}
	if err != nil {
		respondDocError(c, err)
		return
	}
	h.applyAgentSearchQuota(q)
	h.humanAudit(c, 0, model.AuditSearchAgentQuota, "search", "agent", "", detail)
	log.Printf("[search] 智能体检索额度：全文 %d/分钟/令牌，语义 %d/分钟/令牌、合计 %d/分钟", q.KeywordPerMinute, q.SemanticPerMinute, q.SemanticGlobalPerMinute)
	c.JSON(http.StatusOK, agentQuotaViewOf(q))
}
