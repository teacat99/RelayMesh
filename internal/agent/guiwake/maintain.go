package guiwake

import (
	"context"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 维护循环与进程指标的出口（#320 阶段 1）。
//
// 阶段 1 只有「观察」：同意文件里 maintain=observe 时，Agent 在后台按间隔读一次本机进程表，记下 Cursor 进程树的
// 进程数 / CPU / 内存 / 运行时长，随 probe 一并返回；不执行任何动作（不发信号、不重启、不点界面）。
// maintain=off（缺省）时这里一个进程都不读，已有的采样也立刻丢掉。同意文件每个间隔重读一次，改了几乎立刻生效。

// RunMaintain 是后台维护循环：直到 ctx 结束，每个采样间隔重读一次同意文件，observe 就采一份样，否则丢掉已有的采样。
// 采样失败（读不了进程表、平台不支持）只记在采样状态里（probe 里看得到），循环不会停；循环内部的 panic 也不会带走 Agent。
func (e *Executor) RunMaintain(ctx context.Context) {
	t := time.NewTimer(0) // 启动后立刻采第一份：probe 随后就能算出 CPU
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		e.maintainTick(ctx)
		t.Reset(e.proc.interval)
	}
}

// maintainTick 做一轮：重读同意文件 → observe 则采样，否则（没开、没启用、文件无效、档位是 off）丢掉采样。
func (e *Executor) maintainTick(ctx context.Context) {
	defer func() { _ = recover() }()
	cfg, err := LoadConsent(e.dataDir)
	if err != nil || !cfg.Observes() {
		e.proc.reset()
		return
	}
	e.proc.sample(ctx, cfg.Port)
}

// procSummary 给 probe 结果附上的进程指标：maintain=observe 才有（一个字节都不读），否则返回 nil。
// 它用自己的时限，不占用动作的总时限：动作失败时（也许正是因为超时）照样能给出这份指标。
func (e *Executor) procSummary(cfg *Resolved) *termproto.GuiProc {
	if cfg == nil || !cfg.Observes() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), procListTimeout)
	defer cancel()
	return e.proc.summary(ctx, cfg.Port)
}

// probeSummary 把页面快照摘要变成 probe 摘要，并在 maintain=observe 时附上进程指标。
func (o *op) probeSummary(s *snapshot, conv string) *termproto.GuiProbe {
	p := probeOf(s, o.cfg.Selectors, o.pages, o.browser, conv)
	if p != nil {
		p.Proc = o.e.procSummary(o.cfg)
	}
	return p
}
