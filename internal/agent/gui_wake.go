package agent

import (
	"context"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/guiwake"
)

// GuiWakeOptions 让这个 Agent 具备「GUI 唤醒」能力（#295）：Hub 可以经这条 Agent 通道，请本机的 Cursor 客户端
// （主机所有者用 --remote-debugging-port 启动的那个）新建一个会话，或在旧会话里发一句唤醒词。
//
// 能力是否真的可用，完全由主机所有者在本机的同意文件（<DataDir>/gui-wake.json，用 `gui-wake enable` 写）决定：
// 没有这个文件，Hub 发来的任何 gui_req 都只会得到 gui_disabled。nil 表示这个 Agent 根本不提供（临时身份、没有数据目录），
// 握手里也不声明。执行器本身的行为见 internal/agent/guiwake。
type GuiWakeOptions struct {
	// DataDir 是 Agent 的数据目录：同意文件、幂等表、审计日志都放在这里。
	DataDir string
	// Timing 与 Now 供测试注入（零值取默认）。
	Timing guiwake.Timing
	Now    func() time.Time
	// Procs、ProcInterval、ProcWindow 供测试注入进程指标的来源与节奏（零值取默认）。它们只有在同意文件里 maintain=observe 时才会被用到。
	Procs        guiwake.ProcSource
	ProcInterval time.Duration
	ProcWindow   time.Duration
}

// guiWakeWatchInterval 是检查同意文件有没有变化的间隔；变化后 Agent 重新握手，Hub 随即看到新的状态。
// 与 upgradeGateInterval 一样，它是测试会改写的包级变量，所以由调用方在启动协程之前取定。
var guiWakeWatchInterval = 5 * time.Second

// guiGate 是握手里声明的 GUI 唤醒状态（mode 为空表示这个 Agent 不提供该能力）。
type guiGate struct {
	mode string // termproto.GuiWakeOn / GuiWakeOff / ""
	ops  string // 允许的动作（逗号分隔，规范顺序）
}

// guiGate 读取同意文件，得到此刻要声明的状态。声明与稍后监视变化用的是同一个值（在 connectOnce 里一次取定），
// 所以握手期间同意文件变了也不会漏掉。
func (a *Agent) guiGate() guiGate {
	if a.gui == nil {
		return guiGate{}
	}
	mode, ops := guiwake.Status(a.opts.GuiWake.DataDir)
	return guiGate{mode: mode, ops: ops}
}

// watchGuiWake 在连接期间盯着同意文件：它变了（开启 / 关闭 / 允许的动作变了）就让 Agent 重新握手，
// Hub 随即看到新的状态（所有者不必重启服务）。真正动手之前每次请求仍会重读同意文件，这里只负责「提示」。
func (a *Agent) watchGuiWake(ctx context.Context, interval time.Duration, announced guiGate, changed func()) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if a.guiGate() != announced {
				changed()
				return
			}
		}
	}
}
