package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// respondSearchUnavailable 把「全文索引不可用」翻译成 503：调用方（前端）据 reason 提示或回退，不当成服务故障。
func respondSearchUnavailable(c *gin.Context, err error) bool {
	var u *store.SearchUnavailableError
	if !errors.As(err, &u) {
		return false
	}
	c.JSON(http.StatusServiceUnavailable, gin.H{
		"error": "search_unavailable", "reason": u.Reason, "detail": u.Detail, "message": u.Error(),
	})
	return true
}

func queryBool(c *gin.Context, key string) bool {
	switch strings.ToLower(strings.TrimSpace(c.Query(key))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// Search GET /api/v1/search?q=&kinds=doc,task&project_id=&workflow_id=&include_archived=1&limit=&cursor=
//
// 全文检索（#266）：文档、任务、确认项、会话轮次、群消息五类内容一起搜。这条路由在登录保护之下，调用者就是 Web 用户，
// 所以不带 project_id / workflow_id 就是全库。project_id 与 workflow_id 互斥。
// 不可走索引的查询（只剩单个汉字等）返回 200 与 too_short=true；索引关闭或不可用返回 503（reason 见响应）。
func (h *APIHandler) Search(c *gin.Context) {
	q := strings.TrimSpace(c.Query("q"))
	if q == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请输入检索词"})
		return
	}
	query := store.SearchQuery{
		Q:               q,
		WorkflowID:      strings.TrimSpace(c.Query("workflow_id")),
		IncludeArchived: queryBool(c, "include_archived"),
		Cursor:          c.Query("cursor"),
	}
	if v := strings.TrimSpace(c.Query("kinds")); v != "" {
		query.Kinds = strings.Split(v, ",")
	}
	if v := strings.TrimSpace(c.Query("project_id")); v != "" {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil || n == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "项目编号无效"})
			return
		}
		query.ProjectID = uint(n)
	}
	if v := strings.TrimSpace(c.Query("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "limit 无效"})
			return
		}
		query.Limit = n
	}
	res, err := h.store.Search(c.Request.Context(), query)
	if err != nil {
		if respondSearchUnavailable(c, err) {
			return
		}
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// SearchStatus GET /api/v1/search/status —— 全文索引的状态：开关、各类内容的回填进度、作废条目数。
func (h *APIHandler) SearchStatus(c *gin.Context) {
	st, err := h.store.SearchStatus(c.Request.Context())
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, st)
}

// UpdateSearchSettings PUT /api/v1/search/settings {"index_enabled": true, "page_index_enabled": true}
// 两项都可选、至少给一项；没给的一项不动。
//
//   - index_enabled：打开或关闭全文索引，立即生效并持久化。关闭只是停止维护与使用（旧的 LIKE 检索照常工作），索引数据保留，再打开时补齐。
//     环境变量 RELAYMESH_SEARCH_INDEX=off 强制关闭时，打开会被拒绝（409）。
//   - page_index_enabled（#266 / 1c）：页面里的搜索（任务页、文档、会话与群聊面板）是否先问全文索引；关掉立即回退原来的搜索。
//     它只管页面，不影响全局搜索，也不影响全文索引本身是否在维护。
func (h *APIHandler) UpdateSearchSettings(c *gin.Context) {
	var body struct {
		IndexEnabled     *bool `json:"index_enabled"`
		PageIndexEnabled *bool `json:"page_index_enabled"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || (body.IndexEnabled == nil && body.PageIndexEnabled == nil) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体应为 {\"index_enabled\": true|false, \"page_index_enabled\": true|false}（至少给一项）"})
		return
	}
	// 可能被拒绝（409）的索引开关先做：被拒绝时页面开关保持原样，不会只改一半。
	if body.IndexEnabled != nil {
		if err := h.store.SetSearchIndexEnabled(c.Request.Context(), *body.IndexEnabled); err != nil {
			var u *store.SearchUnavailableError
			if errors.As(err, &u) {
				c.JSON(http.StatusConflict, gin.H{"error": u.Error(), "reason": u.Reason, "detail": u.Detail})
				return
			}
			respondDocError(c, err)
			return
		}
	}
	if body.PageIndexEnabled != nil {
		if err := h.store.SetPageSearchViaIndex(c.Request.Context(), *body.PageIndexEnabled); err != nil {
			respondDocError(c, err)
			return
		}
	}
	st, err := h.store.SearchStatus(c.Request.Context())
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "index": st})
}
