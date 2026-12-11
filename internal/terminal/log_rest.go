package terminal

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// handleLogRead 读取一台主机上设备端持久日志的最近几行（#427 第二增量）。
//
//	GET /api/v1/terminal/hosts/:code/logs?src=device|agent&max=200
//
// 只有主机自己声明了这项能力（目前是 Android App 里的 Agent）才可能成功；是否允许由设备所有者在本机的开关决定——
// 开关没开时 Agent 拒绝，这里回 403 log_read_off，Hub 无法替所有者打开它。内容只在这次请求期间经过 Hub 的内存，
// 不落盘、不写日志、不进审计（审计只记谁、哪台主机、哪个来源、多少行与结果）。需要解锁，并对同一台主机限频。
func (h *Hub) handleLogRead(c *gin.Context) {
	code, ok := machineCodeParam(c)
	if !ok {
		return
	}
	req := termproto.LogRead{Src: strings.TrimSpace(c.Query("src"))}
	if q := strings.TrimSpace(c.Query("max")); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "行数参数不正确", "code": "log_bad_request"})
			return
		}
		req.Max = n
	}
	if req.Problem() != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "来源或行数参数不正确", "code": "log_bad_request"})
		return
	}
	a := h.agentFor(c, code)
	if a == nil {
		return
	}
	if a.meta.LogRead == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "这台主机没有提供设备日志（目前只有 Android App 里的 Agent 提供）", "code": "log_unsupported"})
		return
	}
	now := h.now()
	if allowed, wait := a.logReadAllowedAt(now); !allowed {
		secs := int(wait.Seconds()) + 1
		c.Header("Retry-After", strconv.Itoa(secs))
		c.JSON(http.StatusTooManyRequests, gin.H{"error": fmt.Sprintf("读得太频繁了，请 %d 秒后再试", secs), "code": "rate_limited", "retry_after": secs})
		return
	}

	src := req.Source()
	actor := subjectOf(c)
	record := func(detail string) {
		h.audit.record(c.Request.Context(), auditEvent{Event: EvAgentLogRead, Actor: actor, IP: c.ClientIP(), MachineCode: code, Detail: detail})
	}
	res, err := a.logCall(c.Request.Context(), req, logCallTimeout)
	switch {
	case err == nil:
	case errors.Is(err, errLogTooMany):
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "这台主机还在处理上一次读取，请稍后再试", "code": "log_busy"})
		return
	case errors.Is(err, errLogTimeout):
		record("src=" + src + " result=timeout")
		c.JSON(http.StatusGatewayTimeout, gin.H{"error": "主机没有及时返回日志（手机可能在后台被限速）", "code": "log_timeout"})
		return
	case errors.Is(err, errAgentClosed), errors.Is(err, errAgentNotActive):
		c.JSON(http.StatusConflict, gin.H{"error": "主机当前不在线", "code": "host_offline"})
		return
	case errors.Is(err, c.Request.Context().Err()):
		c.Status(http.StatusRequestTimeout) // 浏览器已取消请求，没有人在等响应
		return
	default:
		c.JSON(http.StatusBadGateway, gin.H{"error": "读取设备日志失败", "code": "log_read_failed"})
		return
	}

	if den := res.denied; den != nil {
		record("src=" + src + " result=denied reason=" + den.Reason)
		switch den.Reason {
		case termproto.LogDeniedOff:
			c.JSON(http.StatusForbidden, gin.H{"error": "设备所有者没有允许 Hub 读取这台设备的日志：请在设备上的 RelayMesh App 里打开「允许 Hub 读取设备日志」", "code": "log_read_off"})
		case termproto.LogDeniedUnsupported:
			c.JSON(http.StatusNotFound, gin.H{"error": "这台设备没有提供这个日志来源", "code": "log_unsupported"})
		case termproto.LogDeniedBusy:
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "这台主机还在处理上一次读取，请稍后再试", "code": "log_busy"})
		case termproto.LogDeniedBad:
			c.JSON(http.StatusBadGateway, gin.H{"error": "主机不接受这次读取请求", "code": "agent_refused"})
		default:
			c.JSON(http.StatusBadGateway, gin.H{"error": "主机读取日志文件失败", "code": "log_read_failed"})
		}
		return
	}

	d := res.data
	record(fmt.Sprintf("src=%s lines=%d truncated=%t result=ok", d.Src, len(d.Lines), d.Truncated))
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"src": d.Src, "lines": d.Lines, "truncated": d.Truncated, "at": d.At})
}
