package api

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
)

// userWriteTimeout 是「用户提交内容」这类写请求的总时限：从处理开始算，不随浏览器的连接一起结束。
const userWriteTimeout = 60 * time.Second

// detachedWriteCtx 返回一个与浏览器连接脱钩的上下文，给「用户提交内容」的写请求用（#345 / #346）。
//
// 为什么需要：请求自带的上下文在浏览器断开连接（用户刷新页面、关标签页、渲染进程崩溃、网络切换）时立刻被取消，
// 而写入走的是 database/sql：它在「等连接」或「执行语句」时一看到上下文已取消就放弃。生产上 Hub 一旦卡住（单连接队头阻塞），
// 提交请求会在服务器里排上十几秒；用户等不及刷新，请求被取消，这条消息要么没写进去、要么写了一半——而网页早在发出请求时
// 就把输入框和草稿清空了，用户的话就这样丢了（2026-11-30 16:01 的 `POST …/append` 记成 499 就是这种形态）。
//
// 做法：保留请求上下文里的值（日志、SQL 追踪等），去掉它的取消与截止时间，再套一个固定时限兜底，免得卡死的写入永远占着连接。
// 这样请求一旦被服务器读完并开始处理，就一定做完：写成了，下一次页面刷新能在收件箱里看到它；没写成，也是明确的错误而不是被半路掐断。
// 只用在「写入用户刚提交的内容」的处理函数里；只读接口与长轮询仍用请求自己的上下文，客户端走了就该停。
func detachedWriteCtx(c *gin.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(c.Request.Context()), userWriteTimeout)
}
