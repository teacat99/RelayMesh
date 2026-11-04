package api

import (
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 侧栏手动顺序的 Web 接口（#318，D-470）：
//   - GET /ui/sidebar-order：当前顺序 {order: {version, keys[], updated_at?}, now}；从未写过是版本 0、键表为空；
//   - PUT /ui/sidebar-order {base_version, keys[]}：整表替换。base_version 必须等于当前版本，成功后版本 +1；
//     不一致回 409，body 里带当前顺序 {error, order}，前端在这张最新的表上重放自己还没保存的移动再提交；
//     键表形状不对（前缀、长度、重复、总数）回 400；请求体太大回 413。
//
// 每次成功写入后 SSE 推 sidebar_order_updated {version}，其他标签页 / 设备据此重新取一次，顺序立即一致。
// 置顶不在这里（置顶是每台设备自己的偏好，仍在浏览器本地）。

// 请求体上限：5000 个键 × 单键 200 字节的理论最大值再留一点余量。
const sidebarOrderMaxBody = 1<<20 + 16<<10

// sidebarOrderBody 是 PUT 的请求体。base_version 用指针：缺字段必须报错，不能当成 0（0 恰好是「从未写过」的合法版本）。
type sidebarOrderBody struct {
	BaseVersion *int64   `json:"base_version"`
	Keys        []string `json:"keys"`
}

// GetSidebarOrder 返回侧栏当前的手动顺序。
func (h *APIHandler) GetSidebarOrder(c *gin.Context) {
	order, err := h.store.GetSidebarOrder(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "读取侧栏顺序失败"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"order": order, "now": time.Now()})
}

// PutSidebarOrder 整表替换侧栏的手动顺序（乐观并发，见上）。
func (h *APIHandler) PutSidebarOrder(c *gin.Context) {
	var req sidebarOrderBody
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, sidebarOrderMaxBody)
	if err := c.ShouldBindJSON(&req); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "侧栏顺序太大"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求内容不是有效的 JSON"})
		return
	}
	if req.BaseVersion == nil || *req.BaseVersion < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 base_version（取自 GET 返回的 version；从未写过是 0）"})
		return
	}
	if req.Keys == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 keys（可以是空数组）"})
		return
	}
	order, err := h.store.ReplaceSidebarOrder(c.Request.Context(), *req.BaseVersion, req.Keys)
	switch {
	case err == nil:
	case errors.Is(err, store.ErrSidebarOrderConflict):
		c.JSON(http.StatusConflict, gin.H{"error": "侧栏顺序已被别处更新，请在最新的顺序上重做", "order": order, "now": time.Now()})
		return
	case errors.Is(err, store.ErrInvalidSidebarOrder):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "保存侧栏顺序失败"})
		return
	}
	if h.broker != nil {
		h.broker.Broadcast("sidebar_order_updated", gin.H{"version": order.Version, "at": time.Now()})
	}
	log.Printf("[ui] 侧栏顺序已更新：版本 %d，%d 个键", order.Version, len(order.Keys))
	c.JSON(http.StatusOK, gin.H{"order": order, "now": time.Now()})
}
