package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// loginBodyMax 是登录请求体的上限：用户名 + 口令的 JSON 远小于 4 KiB。
const loginBodyMax = 4 << 10

// limitRequestBody 给匿名入口加请求体上限（#366）。
//
// 声明了超限长度的请求直接回 413；没声明长度（分块传输）或谎报长度的，读取超过上限时 MaxBytesReader 让读取失败，
// handler 里的绑定会拿到错误并按「请求体无效」回 400，连接随之关闭。登录接口过去没有任何上限，只靠 ReadTimeout 兜底：
// 对端可以在 30 秒内塞进几十兆数据，占着连接与内存。需要大请求体的入口（MCP、上传）有自己的上限，不走这里。
func limitRequestBody(max int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.ContentLength > max {
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body too large"})
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, max)
		c.Next()
	}
}
