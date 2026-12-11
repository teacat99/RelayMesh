package terminal

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 管理员在 Web 上远程设置一台主机的「自动升级模式」（#362，用户 Q294 / Q299 拍板；协议与信任边界见 termproto/autoupgrade.go）。
//
// 做法：Hub 向声明了 Meta.AutoUpgradeRemote 的 Agent 发一个只带模式的帧（auto_upgrade_set），等它的回执（auto_upgrade_set_result）。
// 同意文件由 Agent 自己写（只改模式，保留所有者在本机写下的其余设置），Hub 既不碰也看不到它；写好之后 Agent 会自己重新握手，
// 主机卡片随即显示新的模式。这里只做：前提检查、发帧、等回执、记审计，以及把 Agent 的拒绝原样说清楚。
//
// 总闸（终端偏好里的 agent_auto_upgrade）仍是独立的一层：总闸关着时，即使主机设为 notify / silent，Hub 也不会回答检查、不会批准升级；
// 设置本身不受总闸影响，响应里带上总闸的状态，界面据此提醒。

// 远程设置失败的稳定代码（REST 响应里的 code）。
const (
	autoSetErrBadMode     = "bad_mode" // 模式不是 off / notify / silent
	autoSetErrNotFound    = "host_not_found"
	autoSetErrNotAgent    = "not_agent" // SSH 主机，没有 Agent
	autoSetErrNotEnabled  = "host_not_enabled"
	autoSetErrNotOnline   = "not_online"    // Agent 当前不在线
	autoSetErrUnsupported = "not_supported" // Agent 没有声明远程设置能力（旧版本 / 前台运行 / 系统暂不支持自动升级）
	autoSetErrBusy        = "busy"          // 这条连接上已有一次设置在途
	autoSetErrSendFailed  = "send_failed"   // 帧没能写出：Agent 一定没有动手
	autoSetErrTimeout     = "timeout"       // 帧已写出但没有等到回执：结果未知
	autoSetErrRefused     = "refused"       // Agent 拒绝（reason 里是它给的稳定代码，detail 是它的说明）
)

// autoSetWait 是 Hub 等 Agent 回执的期限。Agent 只是写一个几十字节的小文件，正常在几毫秒内回；
// 多留一些给网络与繁忙的主机。是变量只为让测试不必真等。
var autoSetWait = 10 * time.Second

// autoSetWaiter 是一次在途的设置：回执的标识必须与它一致才会被接受。
type autoSetWaiter struct {
	id string
	ch chan termproto.AutoUpgradeSetResult // 容量 1
}

// autoSetError 是远程设置失败的原因。
type autoSetError struct {
	status int
	code   string
	msg    string
	// reason / mode 只在 refused 时有：Agent 回执里的稳定代码，以及它回执时生效的模式（界面据此说「仍是 …」）。
	reason string
	mode   string
}

func (e *autoSetError) Error() string { return e.msg }

func newAutoSetError(status int, code, msg string) *autoSetError {
	return &autoSetError{status: status, code: code, msg: msg}
}

// AutoSetView 是一次远程设置成功之后返回给界面的结果。
type AutoSetView struct {
	// Mode 是 Agent 回执里本机生效的模式（off / notify / silent）。
	Mode string `json:"mode"`
	// Gate 是 Hub 总闸（终端偏好里的 agent_auto_upgrade）此刻是否打开：关着时，设为 notify / silent 的主机也不会得到任何回答。
	Gate bool `json:"gate"`
}

// registerAutoSet 登记一次在途的设置；同一条连接上同一时刻只有一个，免得两个回执互相混淆、也免得 Agent 被连续的设置淹没。
func (a *agentConn) registerAutoSet(id string) (*autoSetWaiter, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.autoSet != nil {
		return nil, false
	}
	w := &autoSetWaiter{id: id, ch: make(chan termproto.AutoUpgradeSetResult, 1)}
	a.autoSet = w
	return w, true
}

func (a *agentConn) unregisterAutoSet(w *autoSetWaiter) {
	a.mu.Lock()
	if a.autoSet == w {
		a.autoSet = nil
	}
	a.mu.Unlock()
}

// onAutoUpgradeSetResult 处理 Agent 的回执（读循环里调用）。m 已经过 Sanitized；标识对不上（没人在等、已超时、或别的请求）一律丢弃。
func (a *agentConn) onAutoUpgradeSetResult(m termproto.AutoUpgradeSetResult) {
	a.mu.Lock()
	w := a.autoSet
	a.mu.Unlock()
	if w == nil || w.id != m.ID {
		return
	}
	select {
	case w.ch <- m:
	default: // 读循环绝不能等任何一个请求方
	}
}

// autoSetTarget 检查主机能不能被远程设置，返回它当前在线的 Agent 连接。任何一条不成立都不会向 Agent 发出任何东西。
func (h *Hub) autoSetTarget(ctx context.Context, code string) (*agentConn, *autoSetError) {
	rec, err := h.store.GetTerminalHost(ctx, code)
	if err != nil {
		return nil, newAutoSetError(http.StatusInternalServerError, "internal_error", "操作失败，请查看服务端日志")
	}
	switch {
	case rec == nil:
		return nil, newAutoSetError(http.StatusNotFound, autoSetErrNotFound, "主机不存在或状态不符")
	case rec.IsSSH():
		return nil, newAutoSetError(http.StatusConflict, autoSetErrNotAgent, "这是 SSH 主机，没有 Agent，也就没有自动升级")
	case rec.Status != termproto.HostStatusEnabled:
		return nil, newAutoSetError(http.StatusConflict, autoSetErrNotEnabled, "只有已启用的主机才能设置自动升级")
	}
	a := h.onlineAgent(code)
	if a == nil || !a.isEnabled() || a.temp {
		return nil, newAutoSetError(http.StatusConflict, autoSetErrNotOnline, "这台主机的 Agent 当前不在线：远程设置需要 Agent 在线")
	}
	if a.meta.AutoUpgradeRemote != termproto.AutoUpgradeRemoteAllowed {
		return nil, newAutoSetError(http.StatusConflict, autoSetErrUnsupported,
			"这台主机上的 Agent 不支持远程设置自动升级（版本较旧、以前台方式运行，或系统暂不支持自动升级）：请在主机上执行命令来设置")
	}
	return a, nil
}

// setAgentAutoUpgrade 请 Agent 把自动升级模式设为 mode，并等它的回执。成功返回回执里的生效模式；
// Agent 拒绝（读不懂的同意文件、没有可信公钥……）时返回 refused，带上它的原因与说明。每次结果都记审计（谁、哪台主机、什么模式、结果）。
func (h *Hub) setAgentAutoUpgrade(ctx context.Context, code, actor, ip, mode string) (*AutoSetView, *autoSetError) {
	if !termproto.ValidAutoSetMode(mode) {
		return nil, newAutoSetError(http.StatusBadRequest, autoSetErrBadMode, "模式必须是 off、notify 或 silent")
	}
	a, serr := h.autoSetTarget(ctx, code)
	if serr != nil {
		return nil, serr
	}
	id := randHex(16)
	w, ok := a.registerAutoSet(id)
	if !ok {
		return nil, newAutoSetError(http.StatusConflict, autoSetErrBusy, "这台主机上已经有一次设置在进行，请稍候再试")
	}
	defer a.unregisterAutoSet(w)

	record := func(outcome, detail string) {
		// 用 Hub 自己的上下文：请求被取消（浏览器关了页面）时，审计也必须落下来。
		h.audit.record(h.ctx, auditEvent{
			Event: EvAutoUpgradeSet, Result: outcome, Actor: actor, IP: ip, MachineCode: code,
			Detail: fmt.Sprintf("mode=%s from=%s %s", mode, a.meta.AutoUpgrade, detail),
		})
	}
	if err := a.writeJSON(termproto.AutoUpgradeSet{T: termproto.TAutoUpgradeSet, ID: id, Mode: mode}); err != nil {
		record(ResultFail, "result=send_failed")
		return nil, newAutoSetError(http.StatusBadGateway, autoSetErrSendFailed, "设置请求没能送达这台主机的 Agent，请稍后重试")
	}

	timer := time.NewTimer(autoSetWait)
	defer timer.Stop()
	var res termproto.AutoUpgradeSetResult
	select {
	case res = <-w.ch:
	case <-timer.C:
		record(ResultFail, "result=timeout")
		return nil, newAutoSetError(http.StatusGatewayTimeout, autoSetErrTimeout,
			"这台主机的 Agent 没有在 10 秒内回复，结果未知：稍后刷新主机卡片看它声明的模式，不要重复点击")
	case <-ctx.Done():
		record(ResultFail, "result=canceled")
		return nil, newAutoSetError(http.StatusGatewayTimeout, autoSetErrTimeout, "请求已取消，结果未知：稍后刷新主机卡片看它声明的模式")
	case <-a.ctx.Done():
		record(ResultFail, "result=disconnected")
		return nil, newAutoSetError(http.StatusBadGateway, autoSetErrTimeout, "Agent 在回复之前断开了连接，结果未知：它重新上线后看主机卡片声明的模式")
	}

	if !res.OK {
		record(ResultFail, "result=refused reason="+res.Reason+" effective="+res.Mode)
		e := newAutoSetError(http.StatusConflict, autoSetErrRefused, res.Detail)
		if e.msg == "" {
			e.msg = "这台主机的 Agent 没有照办"
		}
		e.reason, e.mode = res.Reason, res.Mode
		return nil, e
	}
	record(ResultOK, "result=ok effective="+res.Mode)
	return &AutoSetView{Mode: res.Mode, Gate: h.termPrefs(ctx).AgentAutoUpgrade}, nil
}

type autoUpgradeSetRequest struct {
	Mode string `json:"mode"`
}

// POST /hosts/:code/auto-upgrade —— 请这台主机的 Agent 把自动升级模式设为 off / notify / silent（需要终端解锁）。
func (h *Hub) handleAutoUpgradeSet(c *gin.Context) {
	code, ok := machineCodeParam(c)
	if !ok {
		return
	}
	var req autoUpgradeSetRequest
	if !bindJSON(c, &req) {
		return
	}
	view, serr := h.setAgentAutoUpgrade(c.Request.Context(), code, subjectOf(c), c.ClientIP(), req.Mode)
	if serr != nil {
		body := gin.H{"error": serr.msg, "code": serr.code}
		if serr.reason != "" {
			body["reason"] = serr.reason
		}
		if serr.mode != "" {
			body["mode"] = serr.mode
		}
		c.JSON(serr.status, body)
		return
	}
	c.JSON(http.StatusOK, gin.H{"auto_upgrade": view})
}
