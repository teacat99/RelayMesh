package api

import (
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// 匿名图片直链（GET /api/v1/sessions/:id/images/:index，见 GetSessionImage）的「未命中」限额。
//
// 链接里的 ?hash= 是取图凭据；缺失、不一致、编号不存在都算未命中，一律回同样的 404，并计入这里。
// 只统计没取到图的请求：取到图的不占名额，所以网页一次加载很多张图不受影响；超限时回 429。
// 每个来源地址与全站各一个固定窗口（只在内存里，重启清零），用来压住匿名枚举编号 / 猜哈希的速度。
const (
	imageMissPerIPPerMin  = 120
	imageMissGlobalPerMin = 1200
)

// imageMissState 是图片接口的未命中限流状态；零值可用，第一次用到时才创建（测试里直接构造 APIHandler 也安全）。
type imageMissState struct {
	once    sync.Once
	limiter *windowLimiter
}

func (s *imageMissState) get() *windowLimiter {
	s.once.Do(func() {
		s.limiter = newWindowLimiter(time.Minute, imageMissGlobalPerMin, imageMissPerIPPerMin)
	})
	return s.limiter
}

// imageNotFound 回答「没取到图」：不区分原因（没带哈希、哈希不对、会话 / 追加消息不存在、序号越界、没有图片数据），
// 避免匿名访问者靠不同的错误信息探测哪些编号存在；同时计入来源地址的未命中限额，超限回 429。
func (h *APIHandler) imageNotFound(c *gin.Context) {
	if !h.imageMisses.get().allow(c.ClientIP()) {
		c.Header("Retry-After", "60")
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many requests"})
		return
	}
	c.JSON(http.StatusNotFound, gin.H{"error": "image not found"})
}

// setImageSafetyHeaders 给图片响应加固：这类响应是用户或智能体放进来的任意字节，且和网页同源。
//   - 响应自带的 CSP 禁掉一切脚本与外部加载并强制沙箱：即使浏览器把图片地址当独立页面打开（SVG 里可以带脚本），
//     脚本也不会在 Hub 的源下执行，读不到网页登录令牌；
//   - SVG 额外按附件下载（<img> 加载不受影响，只影响直接打开地址）；
//   - nosniff：按声明的类型处理，不让浏览器猜成 HTML。
func setImageSafetyHeaders(c *gin.Context, contentType string) {
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	if contentType == "image/svg+xml" {
		c.Header("Content-Disposition", `attachment; filename="image.svg"`)
	}
}
