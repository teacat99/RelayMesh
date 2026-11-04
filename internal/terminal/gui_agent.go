package terminal

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// agentConn 的 GUI 唤醒能力（#295）：向主机发送 gui_req，等待 gui_res（JSON，一问一答）。
// 授权（本机同意文件）、界面检查与「点发送」都发生在 Agent 一侧；这里只做线上收发与对回包的防御性校验——
// Agent 的回包是不可信输入（读循环里已经过 GuiRes.Sanitized）。

var (
	errGuiTimeout  = errors.New("host did not answer the gui request in time")
	errGuiTooMany  = errors.New("too many gui requests in flight")
	errGuiProtocol = errors.New("host sent an invalid gui request/response")
	errGuiTooBig   = errors.New("gui request does not fit in a control frame")
)

// maxPendingGuiReqs 是单个 Agent 连接上同时在途的 GUI 请求数。Agent 一侧同一时刻只做 1 个 GUI 动作（再来一个得到 busy_host），
// 这里多留 1 个位置：Hub 等待超时之后 Agent 可能还在做上一个动作，新来的请求要得到 Agent 的 busy_host 答复，而不是在这里无声地堆积。
const maxPendingGuiReqs = 2

// guiCallTimeout 是 Hub 等一次 GUI 动作应答的期限（变量而非常量，仅为让测试能缩短等待）：
// Agent 单次动作的总时限是 45 秒（设计 §4），多等 15 秒给网络与排队。
var guiCallTimeout = 60 * time.Second

type guiWaiter struct {
	ch chan termproto.GuiRes
}

// deliver 非阻塞投递：读循环绝不能等任何一个请求方。
func (w *guiWaiter) deliver(res termproto.GuiRes) {
	select {
	case w.ch <- res:
	default:
	}
}

func (a *agentConn) registerGuiReq() (uint32, *guiWaiter, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.guiWaits == nil {
		a.guiWaits = make(map[uint32]*guiWaiter)
	}
	if len(a.guiWaits) >= maxPendingGuiReqs {
		return 0, nil, errGuiTooMany
	}
	a.nextGuiReq++
	if a.nextGuiReq == 0 {
		a.nextGuiReq = 1
	}
	req := a.nextGuiReq
	w := &guiWaiter{ch: make(chan termproto.GuiRes, 1)}
	a.guiWaits[req] = w
	return req, w, nil
}

func (a *agentConn) unregisterGuiReq(req uint32) {
	a.mu.Lock()
	delete(a.guiWaits, req)
	a.mu.Unlock()
}

// onGuiRes 处理 gui_res（读循环里调用）。m 已经过 Sanitized；没有人在等的（请求已超时或已取消）直接丢弃。
func (a *agentConn) onGuiRes(m termproto.GuiRes) {
	a.mu.Lock()
	w := a.guiWaits[m.Req]
	a.mu.Unlock()
	if w != nil {
		w.deliver(m)
	}
}

// guiSupport 报告这台主机的 GUI 唤醒能力。
//
// supported 要求 Agent 自报支持（hello Meta.GuiWake 非空，旧版本是空串）、且会话守护进程已就绪——
// 本机一票否决（--deny-model-exec）由守护进程上报，没有守护进程的状态就无法确认本机策略，按不支持处理（与文件能力一致）。
// denied 是本机一票否决。mode 是 Agent 自报的开关（termproto.GuiWakeOn / GuiWakeOff），ops 是它自报的、主机所有者在本机允许的动作；
// 两者都只是提示：每次请求 Agent 仍重读本机同意文件，拒绝与否以 Agent 的应答为准。
func (a *agentConn) guiSupport() (supported, denied bool, mode string, ops []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	h := a.holder
	if a.meta.GuiWake == "" || h == nil || h.State != termproto.HolderReady {
		return false, false, "", nil
	}
	return true, h.DenyExec, a.meta.GuiWake, splitGuiOps(a.meta.GuiWakeOps)
}

// splitGuiOps 把 Meta.GuiWakeOps（逗号分隔，握手时已净化）拆成动作列表：整词匹配，顺序取规范顺序，不认识的词丢弃。
func splitGuiOps(s string) []string {
	have := make(map[string]bool)
	for _, p := range strings.Split(s, ",") {
		have[strings.TrimSpace(p)] = true
	}
	var out []string
	for _, op := range termproto.GuiOps {
		if have[op] {
			out = append(out, op)
		}
	}
	return out
}

// sendGuiReq 序列化并发出一个 GUI 请求。
func (a *agentConn) sendGuiReq(req termproto.GuiReq) error {
	req.T = termproto.TGuiReq
	if req.Problem() != "" { // 我们自己构造的请求不应该有形状问题；防御性检查
		return errGuiProtocol
	}
	data, err := termproto.Marshal(req)
	if err != nil {
		return err
	}
	if len(data) > termproto.MaxControlFrame-4<<10 {
		return errGuiTooBig
	}
	return a.write(websocket.MessageText, data)
}

// guiCall 发出一个请求并等待 Agent 的应答。无论成败，Agent 的应答都以 GuiRes 返回（失败时带稳定错误码）；
// 只有传输层问题（连接不可用、请求放不进帧、等待超时、调用方取消）才返回 error。
//
// sent 告诉调用方请求帧有没有成功写出：没写出（false）说明 Agent 一定没有动手，调用方可以放心回退；
// 写出之后才出的问题（超时、断线、取消、应答与请求对不上）Agent 可能已经动手——调用方必须当作「结果未知」，不得重试，也不得回退。
func (a *agentConn) guiCall(ctx context.Context, req termproto.GuiReq, wait time.Duration) (res termproto.GuiRes, sent bool, err error) {
	if !a.isEnabled() {
		return termproto.GuiRes{}, false, errAgentNotActive
	}
	id, w, err := a.registerGuiReq()
	if err != nil {
		return termproto.GuiRes{}, false, err
	}
	defer a.unregisterGuiReq(id)
	req.Req = id
	if err := a.sendGuiReq(req); err != nil {
		return termproto.GuiRes{}, false, err
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case res := <-w.ch:
		return res, true, nil
	case <-timer.C:
		return termproto.GuiRes{}, true, errGuiTimeout
	case <-ctx.Done():
		return termproto.GuiRes{}, true, ctx.Err()
	case <-a.ctx.Done():
		return termproto.GuiRes{}, true, errAgentClosed
	}
}
