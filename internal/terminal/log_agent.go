package terminal

import (
	"context"
	"errors"
	"time"

	"github.com/coder/websocket"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// agentConn 的设备日志读取能力（#427 第二增量）：向主机发送 log_read，等待 log_data 或 log_denied（JSON，一问一答）。
// 是否允许完全由设备所有者在本机的开关决定（Agent 每次请求重读）；这里只做线上收发与对回包的防御性校验——
// Agent 的回包是不可信输入（读循环里已经过 LogData / LogDenied 的 Sanitized）。内容只在请求期间经过 Hub 的内存，不落盘、不进日志。

var (
	errLogTimeout  = errors.New("host did not answer the log request in time")
	errLogTooMany  = errors.New("too many log requests in flight")
	errLogProtocol = errors.New("host sent an invalid log request/response")
)

// maxPendingLogReqs 是单个 Agent 连接上同时在途的日志读取数。Agent 一侧同一时刻只受理 1 个（多出来的得到 busy），
// 这里多留 1 个位置：Hub 等待超时之后 Agent 可能还在读上一个，新来的请求要得到 Agent 的 busy 答复，而不是在这里无声地堆积。
const maxPendingLogReqs = 2

// logCallTimeout 是 Hub 等一次日志读取应答的期限（变量而非常量，仅为让测试能缩短等待）：Agent 只读两个小文件的末尾，正常几十毫秒；
// 手机在后台被限速时可能慢一些，给 15 秒。
var logCallTimeout = 15 * time.Second

// logResult 是一次读取的结果：data 与 denied 二选一（denied 非 nil 表示 Agent 拒绝）。
type logResult struct {
	data   termproto.LogData
	denied *termproto.LogDenied
}

type logWaiter struct {
	ch chan logResult
}

// deliver 非阻塞投递：读循环绝不能等任何一个请求方。
func (w *logWaiter) deliver(r logResult) {
	select {
	case w.ch <- r:
	default:
	}
}

func (a *agentConn) registerLogReq() (uint32, *logWaiter, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.logWaits == nil {
		a.logWaits = make(map[uint32]*logWaiter)
	}
	if len(a.logWaits) >= maxPendingLogReqs {
		return 0, nil, errLogTooMany
	}
	a.nextLogReq++
	if a.nextLogReq == 0 {
		a.nextLogReq = 1
	}
	req := a.nextLogReq
	w := &logWaiter{ch: make(chan logResult, 1)}
	a.logWaits[req] = w
	return req, w, nil
}

func (a *agentConn) unregisterLogReq(req uint32) {
	a.mu.Lock()
	delete(a.logWaits, req)
	a.mu.Unlock()
}

// onLogData 处理 log_data（读循环里调用）。m 已经过 Sanitized；没有人在等的（请求已超时或已取消）直接丢弃。
func (a *agentConn) onLogData(m termproto.LogData) {
	a.mu.Lock()
	w := a.logWaits[m.Req]
	a.mu.Unlock()
	if w != nil {
		w.deliver(logResult{data: m})
	}
}

// onLogDenied 处理 log_denied（同上）。
func (a *agentConn) onLogDenied(m termproto.LogDenied) {
	a.mu.Lock()
	w := a.logWaits[m.Req]
	a.mu.Unlock()
	if w != nil {
		w.deliver(logResult{denied: &m})
	}
}

// logReadAllowedAt 判断此刻能不能受理这台主机的又一次读取：距上一次被受理的读取不足 LogReadMinInterval 就拒绝（返回还要等多久）。
// 设备日志只在人排查问题时看，用不着更快；限频同时挡住了脚本的刷读。受理时记下时刻。
func (a *agentConn) logReadAllowedAt(now time.Time) (ok bool, wait time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.logReadAt.IsZero() {
		if since := now.Sub(a.logReadAt); since >= 0 && since < termproto.LogReadMinInterval {
			return false, termproto.LogReadMinInterval - since
		}
	}
	a.logReadAt = now
	return true, 0
}

// sendLogRead 序列化并发出一个读取请求。
func (a *agentConn) sendLogRead(req termproto.LogRead) error {
	req.T = termproto.TLogRead
	if req.Problem() != "" { // 我们自己构造的请求不应该有形状问题；防御性检查
		return errLogProtocol
	}
	data, err := termproto.Marshal(req)
	if err != nil {
		return err
	}
	return a.write(websocket.MessageText, data)
}

// logCall 发出一个读取请求并等待 Agent 的应答：成功得到数据，或被 Agent 拒绝（denied 非 nil）都不是 error；
// 只有传输层问题（连接不可用、同时在途太多、等待超时、调用方取消）才返回 error。
func (a *agentConn) logCall(ctx context.Context, req termproto.LogRead, wait time.Duration) (logResult, error) {
	if !a.isEnabled() {
		return logResult{}, errAgentNotActive
	}
	id, w, err := a.registerLogReq()
	if err != nil {
		return logResult{}, err
	}
	defer a.unregisterLogReq(id)
	req.Req = id
	if err := a.sendLogRead(req); err != nil {
		return logResult{}, err
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case res := <-w.ch:
		return res, nil
	case <-timer.C:
		return logResult{}, errLogTimeout
	case <-ctx.Done():
		return logResult{}, ctx.Err()
	case <-a.ctx.Done():
		return logResult{}, errAgentClosed
	}
}
