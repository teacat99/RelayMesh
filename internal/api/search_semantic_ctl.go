package api

import (
	"errors"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/semantic"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 可选语义检索（#266 第 2 步 · 2b）的运行接口：总开关、勾选范围、暂停 / 继续 / 立即检查、重建、清除向量、状态与查询。
//
// 这些路由都挂在登录之后的 v1 组：调用者就是登录的「人」，MCP 令牌与 Agent 进不来（设计不变量 V9）。
// 审计只记 ID、数量与布尔，从不含任何内容文本、查询词或密钥；日志同样。
// 默认关闭：不调用 PUT .../enabled，整个进程没有后台协程、没有对嵌入服务的任何外呼。

const (
	semanticMaxProjectIDs = 2000
	semanticMaxQueryRunes = 300

	semanticEnabledHint = `请求体应为 {"enabled": true|false}`
	semanticScopeHint   = `请求体应为 {"kinds": ["doc", …], "project_ids": [1, 2]}，两个字段至少给一个`
	semanticConfirmHint = `请求体应为 {"confirm": true}`
)

// semanticCapabilities 列出这个版本的语义检索接口支持哪些可选能力。评测脚本据此判断服务端够不够新：
// 旧版本会悄悄忽略不认识的查询参数（比如 min_score），请求照样成功，扫出来的阈值曲线却是假的，
// 所以不能靠「请求成功」来判断。新增能力时在这里加一项，并同步 docs/search.md。
var semanticCapabilities = []string{"query_min_score"}

// semanticStatusView 是状态接口的响应：控制器的状态原样展开，外加可选的内容类型全集（界面据此画勾选项）
// 与这个版本支持的可选能力（见 semanticCapabilities）。
type semanticStatusView struct {
	*semantic.Status
	AllKinds     []string `json:"all_kinds"`
	Capabilities []string `json:"capabilities"`
}

// respondSemanticCtlError 把控制器的错误翻成状态码：还不能打开 → 409；范围不合法 → 400；其余只在日志里留细节。
func (h *APIHandler) respondSemanticCtlError(c *gin.Context, what string, err error) {
	if nr, ok := semantic.IsNotReady(err); ok {
		c.JSON(http.StatusConflict, gin.H{"error": nr.Reason, "reason": "not_ready"})
		return
	}
	var ae *store.AppError
	if errors.As(err, &ae) {
		respondDocError(c, err)
		return
	}
	log.Printf("[search] %s失败: %v", what, err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": what + "失败，详情见 Hub 日志"})
}

func (h *APIHandler) semanticStatusJSON(c *gin.Context, detail bool) (semanticStatusView, bool) {
	st, err := h.semctl.Status(c.Request.Context(), detail)
	if err != nil {
		h.respondSemanticCtlError(c, "读取语义检索状态", err)
		return semanticStatusView{}, false
	}
	return semanticStatusView{Status: st, AllKinds: store.SearchKinds, Capabilities: semanticCapabilities}, true
}

// SemanticStatus GET /api/v1/search/semantic/status?detail=1
// 运行状态、块数与体积、最近错误；detail=1 时再给每个项目的范围、覆盖率与预计 token（设置页打开时才用，查询较重）。
func (h *APIHandler) SemanticStatus(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if view, ok := h.semanticStatusJSON(c, queryBool(c, "detail")); ok {
		c.JSON(http.StatusOK, view)
	}
}

// SemanticIncomplete GET /api/v1/search/semantic/incomplete
// 没有被完整嵌入的条目明细（设置页「进度与存储」里的「查看明细」）：每条给出类型、标题、所属项目与原因
// （太长只嵌入了前面一部分 / 补后半部分时被服务拒绝 / 整条被服务拒绝 / 内容太短）。
// 只读、只给登录的人（V9：MCP 令牌进不来）；最多列出前 200 条，总数与各原因的条数另给；不外发任何内容。
func (h *APIHandler) SemanticIncomplete(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	list, err := h.semctl.Incomplete(c.Request.Context())
	if err != nil {
		h.respondSemanticCtlError(c, "读取未完整嵌入的条目", err)
		return
	}
	c.JSON(http.StatusOK, list)
}

// SetSemanticEnabled PUT /api/v1/search/semantic/enabled {"enabled": true}
// 总开关。打开前要求 API Key 可用且维度已填（否则 409 + 原因）；打开会清除暂停；关闭立即释放内存缓存，向量保留。
func (h *APIHandler) SetSemanticEnabled(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !bindSemanticJSON(c, semanticMaxBody, &body, semanticEnabledHint, false) {
		return
	}
	if body.Enabled == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": semanticEnabledHint})
		return
	}
	if _, err := h.semctl.SetEnabled(c.Request.Context(), *body.Enabled); err != nil {
		h.respondSemanticCtlError(c, "切换语义检索开关", err)
		return
	}
	h.humanAudit(c, 0, model.AuditSearchSemanticEnable, "search", "semantic", "", map[string]any{"enabled": *body.Enabled})
	log.Printf("[search] 语义检索总开关：%v", *body.Enabled)
	if view, ok := h.semanticStatusJSON(c, false); ok {
		c.JSON(http.StatusOK, view)
	}
}

// SetSemanticScope PUT /api/v1/search/semantic/scope {"kinds": [...], "project_ids": [...]}（给哪个改哪个）
// 勾选哪些项目、允许哪些内容类型外发。范围缩小时，范围外的向量在响应返回之前就已删除（取消勾选 = 撤回同意）。
func (h *APIHandler) SetSemanticScope(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var body struct {
		Kinds      *[]string `json:"kinds"`
		ProjectIDs *[]uint   `json:"project_ids"`
	}
	if !bindSemanticJSON(c, semanticMaxBody, &body, semanticScopeHint, false) {
		return
	}
	if body.Kinds == nil && body.ProjectIDs == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": semanticScopeHint})
		return
	}
	if body.ProjectIDs != nil && len(*body.ProjectIDs) > semanticMaxProjectIDs {
		c.JSON(http.StatusBadRequest, gin.H{"error": "一次最多勾选 " + strconv.Itoa(semanticMaxProjectIDs) + " 个项目"})
		return
	}
	res, err := h.semctl.SetScope(c.Request.Context(), body.Kinds, body.ProjectIDs)
	if err != nil {
		h.respondSemanticCtlError(c, "修改语义检索范围", err)
		return
	}
	detail := map[string]any{"added": res.Added, "removed": res.Removed, "deleted_entries": res.Deleted}
	if body.Kinds != nil {
		detail["kinds"] = *body.Kinds
	}
	h.humanAudit(c, 0, model.AuditSearchSemanticScope, "search", "semantic", "", detail)
	log.Printf("[search] 语义检索范围已更新：新增项目 %d 个，移除 %d 个，删除向量条目 %d 个", len(res.Added), len(res.Removed), res.Deleted)
	view, ok := h.semanticStatusJSON(c, true)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{"scope": res, "status": view})
}

// SemanticRun POST /api/v1/search/semantic/{pause|resume|rescan}
// 暂停（后台嵌入与语义查询都停，向量保留）、继续（同时清掉「自动暂停」的原因）、立即对账一次。
func (h *APIHandler) SemanticRun(op string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		ctx := c.Request.Context()
		var err error
		switch op {
		case "pause":
			err = h.semctl.Pause(ctx)
		case "resume":
			err = h.semctl.Resume(ctx)
		case "rescan":
			h.semctl.Rescan()
		}
		if err != nil {
			h.respondSemanticCtlError(c, "语义检索"+op, err)
			return
		}
		h.humanAudit(c, 0, model.AuditSearchSemanticRun, "search", "semantic", "", map[string]any{"op": op})
		if view, ok := h.semanticStatusJSON(c, false); ok {
			c.JSON(http.StatusOK, view)
		}
	}
}

// SemanticRebuild POST /api/v1/search/semantic/rebuild {"confirm": true}
// 嵌入模型或维度变了之后，旧向量已停用；确认后删掉它们并按新设置重新嵌入（会花 token——界面先回显预估再让人确认）。
func (h *APIHandler) SemanticRebuild(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var body struct {
		Confirm bool `json:"confirm"`
	}
	if !bindSemanticJSON(c, semanticMaxBody, &body, semanticConfirmHint, false) {
		return
	}
	if !body.Confirm {
		c.JSON(http.StatusBadRequest, gin.H{"error": semanticConfirmHint})
		return
	}
	res, err := h.semctl.Rebuild(c.Request.Context())
	if err != nil {
		h.respondSemanticCtlError(c, "重建语义检索向量", err)
		return
	}
	h.humanAudit(c, 0, model.AuditSearchSemanticRebuild, "search", "semantic", "", map[string]any{"dropped_entries": res.Dropped})
	log.Printf("[search] 语义检索向量重建已确认：丢弃旧条目 %d 个", res.Dropped)
	if view, ok := h.semanticStatusJSON(c, false); ok {
		c.JSON(http.StatusOK, gin.H{"rebuild": res, "status": view})
	}
}

// ClearSemanticVectors DELETE /api/v1/search/semantic/vectors?confirm=1
// 删除全部向量并暂停（否则后台会立刻把它们嵌回来）；勾选与设置保留。只撤某个项目的同意，取消勾选那个项目即可。
func (h *APIHandler) ClearSemanticVectors(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !queryBool(c, "confirm") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "清除全部向量需要确认：请带上 ?confirm=1"})
		return
	}
	res, err := h.semctl.Clear(c.Request.Context())
	if err != nil {
		h.respondSemanticCtlError(c, "清除语义检索向量", err)
		return
	}
	h.humanAudit(c, 0, model.AuditSearchSemanticClear, "search", "semantic", "", map[string]any{"entries": res.Entries, "chunks": res.Chunks})
	log.Printf("[search] 语义检索向量已清除：条目 %d 个，块 %d 个", res.Entries, res.Chunks)
	if view, ok := h.semanticStatusJSON(c, false); ok {
		c.JSON(http.StatusOK, gin.H{"cleared": res, "status": view})
	}
}

// SemanticQuery GET /api/v1/search/semantic/query?q=&project_id=&workflow_id=&kinds=doc,task&limit=&min_score=
// 语义查询：与词法检索同形状的命中，外加 score；回执里的 state 不是 ok 时 hits 为空、reason 说明原因（调用方退回词法）。
// 只有范围本身不合法（项目不存在、project_id 与 workflow_id 同时给）或参数无效才返回 4xx。
// min_score（-1～1）只覆盖这一次查询的相似度下限，给评测与阈值校准用（取 -1 就是不设下限）；不给就用默认值，同意范围与回源核对都不受影响。
func (h *APIHandler) SemanticQuery(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	q := strings.TrimSpace(c.Query("q"))
	if q == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请输入检索词"})
		return
	}
	if utf8.RuneCountInString(q) > semanticMaxQueryRunes {
		c.JSON(http.StatusBadRequest, gin.H{"error": "检索词太长（最多 " + strconv.Itoa(semanticMaxQueryRunes) + " 个字）"})
		return
	}
	p := semantic.QueryParams{Q: q, WorkflowID: strings.TrimSpace(c.Query("workflow_id"))}
	if v := strings.TrimSpace(c.Query("kinds")); v != "" {
		kinds, err := store.NormalizeSemanticKinds(strings.Split(v, ","))
		if err != nil {
			respondDocError(c, err)
			return
		}
		p.Kinds = kinds
	}
	if v := strings.TrimSpace(c.Query("project_id")); v != "" {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil || n == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "项目编号无效"})
			return
		}
		p.ProjectID = uint(n)
	}
	if v := strings.TrimSpace(c.Query("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "limit 无效"})
			return
		}
		p.Limit = n
	}
	if v := strings.TrimSpace(c.Query("min_score")); v != "" {
		f, err := strconv.ParseFloat(v, 32)
		if err != nil || math.IsNaN(f) || f < -1 || f > 1 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "min_score 无效（要在 -1 到 1 之间）"})
			return
		}
		ms := float32(f)
		p.MinScore = &ms
	}
	res, err := h.semctl.Query(c.Request.Context(), p)
	if err != nil {
		h.respondSemanticCtlError(c, "语义查询", err)
		return
	}
	c.JSON(http.StatusOK, res)
}
