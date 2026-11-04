package agent

import (
	"github.com/teacat99/RelayMesh/v2/internal/agent/guiwake"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// maxConcurrentGuiReqs 是同时受理的 GUI 唤醒请求数（含马上被拒绝的那些）。真正动手的永远只有一个——执行器自己有单飞门，
// 第二个请求会得到 busy_host；这里只是不让一个失控的调用方用请求洪水把协程和同意文件 / 幂等表的读写顶起来。
const maxConcurrentGuiReqs = 4

// setGui 设置 GUI 唤醒的执行器；必须在 relay 开始处理帧之前调用。nil 表示这台主机不提供这个能力。
// 执行器属于 Agent 而不是某条连接：它的单飞门要跨越 Hub 连接的重连，免得重连之后同时有两个动作在界面上。
func (r *relay) setGui(e *guiwake.Executor) { r.gui = e }

// failGui 回一个「什么都没做」的失败应答（Outcome 固定为 not_sent）。
func (r *relay) failGui(req uint32, code, msg string) {
	_ = r.sendJSON(termproto.GuiRes{T: termproto.TGuiRes, Req: req, Outcome: termproto.GuiOutcomeNotSent, Code: code, Msg: msg})
}

// handleGuiReq 受理一次 GUI 唤醒请求：在独立协程里执行，绝不阻塞 Hub 连接的读循环。
//
// 关卡的顺序是有意的：形状校验 → 本机一票否决 → 有没有执行器 → 并发约束，全部通过才把请求交给执行器；
// 同意文件、幂等表、审计日志与 CDP 的所有判断都在执行器里。被一票否决的请求不会触碰同意文件，也不写审计
// （主机所有者既然否决了模型对本机的访问，这里就不留任何「它来过」之外的副作用）。
func (r *relay) handleGuiReq(m termproto.GuiReq) {
	if msg := m.Problem(); msg != "" {
		r.failGui(m.Req, termproto.GuiErrBadRequest, msg)
		return
	}
	if veto, msg := r.modelVetoed("界面唤醒"); veto {
		r.failGui(m.Req, termproto.GuiErrDenied, msg)
		return
	}
	if r.gui == nil {
		r.failGui(m.Req, termproto.GuiErrDisabled, "这台主机没有提供 GUI 唤醒能力")
		return
	}
	select {
	case r.guiSem <- struct{}{}:
	default:
		r.failGui(m.Req, termproto.GuiErrBusy, "这台主机正在处理太多 GUI 请求，请稍后重试")
		return
	}
	go func() {
		defer func() { <-r.guiSem }()
		// Do 保证返回的是净化过的应答、自己不会 panic；连接在动作中途断开时 r.ctx 被取消，
		// 执行器按「点了发送之后的任何失败都是 unknown」处理，幂等表里留下结果，重连后用同一个键重试只会得到回放。
		_ = r.sendJSON(r.gui.Do(r.ctx, m))
	}()
}
