package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// SearchWorkItems 是任务页的服务端检索（#279）：搜这张任务板的全部任务（不受任务清单「最近 500 条 / 已结束近 30 天」的限制），
// 按相关度排序（#编号精确命中 > 标题命中 > 其它栏命中，同档按最近更新），附命中片段与各状态的命中数量。
//
//	GET /api/v1/work-items/search?workflow_id=&q=&state=todo,doing&kind=bug&limit=50&offset=0
//
// workflow_id 为空 = 全部任务板；q 必填；limit 缺省 50、最多 100。状态数量不受 state 筛选影响（与任务页的状态按钮同口径）。
// 它是管理接口，鉴权与 GET /work-items 相同（登录后的管理员）；不改 GET /work-items 的 q，也不动 MCP 的任务列表。
func (h *APIHandler) SearchWorkItems(c *gin.Context) {
	q := store.WorkSearchQuery{
		WorkflowID: strings.TrimSpace(c.Query("workflow_id")),
		Q:          c.Query("q"),
		States:     splitCSV(c.Query("state")),
		Kinds:      splitCSV(c.Query("kind")),
	}
	if v := strings.TrimSpace(c.Query("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无效的 limit"})
			return
		}
		q.Limit = n
	}
	if v := strings.TrimSpace(c.Query("offset")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无效的 offset"})
			return
		}
		q.Offset = n
	}
	res, err := h.store.SearchWorkItems(c.Request.Context(), q)
	if err != nil {
		respondWorkError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}
