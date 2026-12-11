package agent

import (
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// maxConcurrentLogReads 是同时受理的日志读取数。一次读取只碰一两个小文件，一个就够：同一台设备同时有两个读取没有意义，
// 多出来的得到 busy。
const maxConcurrentLogReads = 1

// setDeviceLog 设置设备日志的读取能力；必须在 relay 开始处理帧之前调用。nil 表示这台主机不提供。
// 它属于 Agent 而不是某条连接：开关与日志文件都不随 Hub 连接的重连而变。
func (r *relay) setDeviceLog(d *deviceLog) { r.devlog = d }

func (r *relay) denyLog(req uint32, reason string) {
	_ = r.sendJSON(termproto.LogDenied{T: termproto.TLogDenied, Req: req, Reason: reason})
}

// handleLogRead 受理一次设备日志读取请求：在独立协程里读盘，绝不阻塞 Hub 连接的读循环。
//
// 关卡的顺序是有意的：形状校验 → 有没有这项能力 → 设备所有者的开关（每次重读）→ 并发约束，全部通过才读文件。
// 开关没开的请求什么都不读、不留任何记录：所有者既然没有允许，Hub 就拿不到内容，也不会触碰「最近一次读取」。
func (r *relay) handleLogRead(m termproto.LogRead) {
	if m.Problem() != "" {
		r.denyLog(m.Req, termproto.LogDeniedBad)
		return
	}
	d := r.devlog
	if d == nil {
		r.denyLog(m.Req, termproto.LogDeniedUnsupported)
		return
	}
	if !d.allowed() {
		r.denyLog(m.Req, termproto.LogDeniedOff)
		return
	}
	select {
	case r.logSem <- struct{}{}:
	default:
		r.denyLog(m.Req, termproto.LogDeniedBusy)
		return
	}
	go func() {
		// 名额只管「读盘与留记录」这一段，回复发出去之前就放：对端收到回复后紧接着发的下一个请求
		// （Hub 连着读设备日志与 agent 日志、使用者连点两下）不该因为上一次的协程还没收尾就得到 busy——
		// 以前名额在协程退出时才放，回复已经发出、名额还没放的那一小段里，下一个请求会被误判成 busy。
		// 中途 panic 时也要放，所以保留一个兜底的 defer。
		released := false
		release := func() {
			if !released {
				released = true
				<-r.logSem
			}
		}
		defer release()
		data, deny := d.read(m)
		if deny != "" {
			release()
			r.denyLog(m.Req, deny)
			return
		}
		data.Req = m.Req
		// 先记再发：发送中途断开时内容也许已经到了 Hub，宁可多记一次，也不能发出去了却没有留下「读取过」的痕迹。
		d.noteRead(data.Src, data.At)
		release()
		if r.sendJSON(data) == nil {
			r.logf("Hub 读取了设备日志（来源 %s，%d 行）", data.Src, len(data.Lines))
		}
	}()
}
