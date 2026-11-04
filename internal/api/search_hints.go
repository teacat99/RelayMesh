package api

import (
	"context"
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/mcp"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 相关线索（#303 D，Q191 a）：用户给智能体发消息时，服务端在后台按这条消息的含义找几条可能相关的旧内容，挂在消息上，
// 智能体读到这条消息时一并看到（只是线索，不是指令）。计算与投递在 internal/mcp/hints.go，设置的存取在 internal/store/search_hints_config.go，
// 这里只做两件事：用户发消息的几条路径上起后台计算，以及设置页读写五项设置的接口。
// 接口在登录保护之下（只有 Web 登录的用户能改；MCP 令牌调用一律 403，见 V9），智能体不能给自己改线索的开关、条数或额度。

// startHints 给一条刚发出的用户消息起后台线索计算：立刻返回，从不让发送等它。线索写到哪里二选一：追加（queuedID）或会话回复（sessionID）。
// 算出线索之后通知网页刷新那条消息（算不出、没有、出错都不通知——消息本身没有任何变化）。
func (h *APIHandler) startHints(workflowID, text string, queuedID uint, sessionID string) {
	if h.mcpServer == nil {
		return
	}
	h.mcpServer.StartHints(mcp.HintRequest{WorkflowID: workflowID, Text: text, QueuedID: queuedID, SessionID: sessionID}, func(d mcp.HintDone) {
		if len(d.Hints) == 0 {
			return
		}
		h.broadcastHintsReady(context.Background(), workflowID, queuedID, sessionID)
	})
}

// broadcastHintsReady 让网页刷新刚挂上线索的那条消息：追加走收件箱的刷新事件；会话回复（以及已经被并进某一轮秒回的追加）广播那一轮会话的最新内容。
// 写线索不改会话的 updated_at，网页按「不比本地旧」收下这份载荷，所以能把新线索补丁进去。
func (h *APIHandler) broadcastHintsReady(ctx context.Context, workflowID string, queuedID uint, sessionID string) {
	if queuedID != 0 {
		if q, err := h.store.GetQueuedFeedback(ctx, queuedID); err == nil && q != nil {
			h.broker.Broadcast("queued_feedback_updated", gin.H{"workflow_id": workflowID, "id": q.ID, "state": q.State})
			if sid := strings.TrimPrefix(q.OriginRef, "s:"); sid != q.OriginRef && sid != "" {
				sessionID = sid
			}
		}
	}
	if sessionID == "" {
		return
	}
	if sess, err := h.store.GetFeedbackSession(ctx, sessionID); err == nil && sess != nil {
		h.broadcastSession("session_updated", sess)
	}
}

// hintsView 是接口的返回：五个当前值，外加默认值、取值范围、「是不是还是默认」、「允许智能体使用语义检索」当前是否开着
// （关着时线索不会计算也不会给智能体，设置页据此提醒）与自本次启动以来的统计。
type hintsView struct {
	store.SearchHintsConfig
	Defaults      store.SearchHintsConfig `json:"defaults"`
	Limits        store.SearchHintsLimits `json:"limits"`
	IsDefault     bool                    `json:"is_default"`
	AgentSemantic bool                    `json:"agent_semantic"`
	Stats         mcp.HintStats           `json:"stats"`
}

func (h *APIHandler) hintsViewOf(ctx context.Context, cfg store.SearchHintsConfig) hintsView {
	def := store.DefaultSearchHintsConfig()
	v := hintsView{SearchHintsConfig: cfg, Defaults: def, Limits: store.SearchHintsBounds(), IsDefault: cfg == def}
	if access, err := h.store.AgentSearchAccess(ctx); err == nil {
		v.AgentSemantic = access.Semantic
	}
	if h.mcpServer != nil {
		v.Stats = h.mcpServer.HintStats()
	}
	return v
}

// GetSearchHints GET /api/v1/search/hints →
// {"enabled": true, "max": 3, "threshold": 0.6, "session_threshold": 0.7, "per_hour": 30, "defaults": {...}, "limits": {...}, "is_default": true, "agent_semantic": true, "stats": {...}}
func (h *APIHandler) GetSearchHints(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	cfg, err := h.store.SearchHintsConfig(c.Request.Context())
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, h.hintsViewOf(c.Request.Context(), cfg))
}

// UpdateSearchHints PUT /api/v1/search/hints
//
//	{"enabled": bool, "max": n, "threshold": 0.6, "session_threshold": 0.7, "per_hour": n}   五项都可选、至少给一项，没给的不动
//	{"reset": true}                                                                          恢复默认（不能和具体数值一起给）
//
// threshold 管文档 / 任务 / 确认项，session_threshold 只管会话汇报类线索（#304，各管各的）。
// 校验：每项在范围内（条数 1–5，两个相似度下限都是 0.30–0.95，每小时 1–600）；不合法返回 400 与说明，库里不变。生效立即（下一条消息就按新设置算，
// 已经存下的线索在投递时也按新设置过滤开关与条数），并记一条审计（search.hints，只含被改项的新值或 reset: true）。
func (h *APIHandler) UpdateSearchHints(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var body struct {
		Enabled          *bool    `json:"enabled"`
		Max              *int     `json:"max"`
		Threshold        *float64 `json:"threshold"`
		SessionThreshold *float64 `json:"session_threshold"`
		PerHour          *int     `json:"per_hour"`
		Reset            *bool    `json:"reset"`
	}
	const hint = "请求体应为 {\"enabled\": true/false, \"max\": 整数, \"threshold\": 小数, \"session_threshold\": 小数, \"per_hour\": 整数}（至少给一项），或 {\"reset\": true}（恢复默认）"
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": hint})
		return
	}
	patch := store.SearchHintsPatch{Enabled: body.Enabled, Max: body.Max, Threshold: body.Threshold, SessionThreshold: body.SessionThreshold, PerHour: body.PerHour}
	reset := body.Reset != nil && *body.Reset
	switch {
	case reset && !patch.Empty():
		c.JSON(http.StatusBadRequest, gin.H{"error": "reset 不能和具体的设置一起给：要么恢复默认，要么修改数值"})
		return
	case !reset && patch.Empty():
		c.JSON(http.StatusBadRequest, gin.H{"error": hint})
		return
	}

	ctx := c.Request.Context()
	var (
		cfg    store.SearchHintsConfig
		err    error
		detail = map[string]any{}
	)
	if reset {
		cfg, err = h.store.ResetSearchHintsConfig(ctx)
		detail["reset"] = true
	} else {
		cfg, err = h.store.SetSearchHintsConfig(ctx, patch)
		if patch.Enabled != nil {
			detail["enabled"] = cfg.Enabled
		}
		if patch.Max != nil {
			detail["max"] = cfg.Max
		}
		if patch.Threshold != nil {
			detail["threshold"] = cfg.Threshold
		}
		if patch.SessionThreshold != nil {
			detail["session_threshold"] = cfg.SessionThreshold
		}
		if patch.PerHour != nil {
			detail["per_hour"] = cfg.PerHour
		}
	}
	if err != nil {
		respondDocError(c, err)
		return
	}
	h.humanAudit(c, 0, model.AuditSearchHints, "search", "hints", "", detail)
	log.Printf("[search] 相关线索：开关 %v，每条消息最多 %d 条，相似度 ≥ %.2f（会话汇报类 ≥ %.2f），每小时最多 %d 次", cfg.Enabled, cfg.Max, cfg.Threshold, cfg.SessionThreshold, cfg.PerHour)
	c.JSON(http.StatusOK, h.hintsViewOf(ctx, cfg))
}
