package guiwake

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 维护循环（#320 阶段 1）：maintain=observe 才读进程表，别的任何情形（没有同意文件、没启用、文件无效、档位 off）一个进程都不读，
// 已有的采样立刻丢掉；改了同意文件下一个间隔就跟上；读进程表出问题不会让循环停下。

func writeObserve(t *testing.T, dir string, port int, maintain string) {
	t.Helper()
	c := Consent{Enabled: true, Endpoint: "http://127.0.0.1:" + strconv.Itoa(port), Allow: []string{termproto.GuiOpProbe}, Maintain: maintain}
	if err := WriteConsent(dir, c); err != nil {
		t.Fatal(err)
	}
}

func TestMaintainTickSamplesOnlyWhenObserving(t *testing.T) {
	const port = 9222
	dir := t.TempDir()
	clk := &fakeClock{t: t0}
	src := &scriptedProcs{steps: []procStep{{procs: cursorTree(port, t0.Add(-time.Hour), time.Second, time.Second, time.Second)}}}
	ex := New(Options{DataDir: dir, Procs: src, Now: clk.now, ProcInterval: time.Minute})
	ctx := context.Background()

	// 没有同意文件
	ex.maintainTick(ctx)
	// 启用了但档位是缺省（off）、或者明写 off
	writeObserve(t, dir, port, "")
	ex.maintainTick(ctx)
	writeObserve(t, dir, port, MaintainOff)
	ex.maintainTick(ctx)
	// 文件里 enabled=false，哪怕 maintain 写着 observe
	if err := WriteConsent(dir, Consent{Enabled: false, Endpoint: goodEndpoint, Maintain: MaintainObserve}); err != nil {
		t.Fatal(err)
	}
	ex.maintainTick(ctx)
	// 文件无效（maintain 写错）：整份当作没开
	writeRaw(t, dir, `{"enabled":true,"endpoint":"`+goodEndpoint+`","maintain":"obsrve"}`)
	ex.maintainTick(ctx)
	if src.Calls() != 0 {
		t.Fatalf("maintain 不是 observe 的时候一个进程都不该读，却读了 %d 次", src.Calls())
	}
	if got := ex.procSummary(&Resolved{Port: port, Maintain: MaintainOff}); got != nil {
		t.Errorf("off 档不该有指标：%+v", got)
	}

	// 打开 observe：采样一次；指标出口在 probe 里可见
	writeObserve(t, dir, port, MaintainObserve)
	ex.maintainTick(ctx)
	if src.Calls() != 1 {
		t.Fatalf("observe 应当读一次进程表：%d", src.Calls())
	}
	cfg, err := LoadConsent(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := ex.procSummary(cfg) // 刚采过样，不会再补采
	if got == nil || got.State != termproto.GuiProcWarming || got.Procs != 3 || got.RSSMB != 175 {
		t.Fatalf("第一份采样之后应是 warming、3 个进程、175 MB：%+v", got)
	}
	if src.Calls() != 1 {
		t.Errorf("新鲜的采样不该触发补采：%d", src.Calls())
	}

	// 一个间隔之后第二份：CPU 算得出来
	clk.advance(time.Minute)
	src.steps = []procStep{{procs: cursorTree(port, t0.Add(-time.Hour), 7*time.Second, 4*time.Second, time.Second)}}
	src.calls = 0
	ex.maintainTick(ctx)
	got = ex.procSummary(cfg)
	if got == nil || got.State != termproto.GuiProcRunning || !near(got.CPUAvg, 100*9.0/60) {
		t.Fatalf("第二份采样之后应是 running，CPU 约 15%%：%+v", got)
	}

	// 档位改回 off：已有的采样立刻丢掉，下次再打开从头算
	writeObserve(t, dir, port, MaintainOff)
	ex.maintainTick(ctx)
	if ex.proc.state != "" || len(ex.proc.samples) != 0 {
		t.Errorf("改回 off 之后应丢掉采样：state=%q samples=%d", ex.proc.state, len(ex.proc.samples))
	}
	writeObserve(t, dir, port, MaintainObserve)
	clk.advance(time.Minute)
	ex.maintainTick(ctx)
	if got := ex.procSummary(cfg); got == nil || got.State != termproto.GuiProcWarming {
		t.Errorf("重新打开之后应从头算（warming）：%+v", got)
	}

	// 换了调试端口：按新端口重新找主进程，旧采样作废
	const port2 = 9333
	writeObserve(t, dir, port2, MaintainObserve)
	cfg2, _ := LoadConsent(dir)
	clk.advance(time.Minute)
	ex.maintainTick(ctx)
	if got := ex.procSummary(cfg2); got == nil || got.State != termproto.GuiProcNotFound {
		t.Errorf("换端口后进程表里没有带新端口的主进程：%+v", got)
	}
}

func TestProcSummaryTakesAFreshSampleWhenStale(t *testing.T) {
	const port = 9222
	dir := t.TempDir()
	clk := &fakeClock{t: t0}
	src := &scriptedProcs{steps: []procStep{{procs: cursorTree(port, t0.Add(-time.Hour), time.Second, time.Second, time.Second)}}}
	ex := New(Options{DataDir: dir, Procs: src, Now: clk.now, ProcInterval: time.Minute})
	writeObserve(t, dir, port, MaintainObserve)
	cfg, _ := LoadConsent(dir)

	// 后台循环还没来得及采样时，probe 自己采一份（不会因为「没有数据」而空手而归）
	if got := ex.procSummary(cfg); got == nil || got.State != termproto.GuiProcWarming || src.Calls() != 1 {
		t.Fatalf("首次 probe：%+v，读了 %d 次", got, src.Calls())
	}
	// 采样超过半个间隔就补采
	clk.advance(40 * time.Second)
	if got := ex.procSummary(cfg); got == nil || got.State != termproto.GuiProcRunning || src.Calls() != 2 {
		t.Fatalf("过期后应补采：%+v，读了 %d 次", got, src.Calls())
	}
	// 新鲜（不到半个间隔）就不再读
	clk.advance(10 * time.Second)
	_ = ex.procSummary(cfg)
	if src.Calls() != 2 {
		t.Errorf("新鲜的采样不该再读：%d", src.Calls())
	}
}

// countingProcs 数读了多少次进程表，可以让前几次 panic 或失败。
type countingProcs struct {
	n           atomic.Int64
	panicFirst  int64 // 前几次调用 panic
	failFirst   int64 // 之后再有几次返回错误
	unsupported bool  // 一直报「这个平台读不了」
	procs       []RawProc
}

func (c *countingProcs) List(context.Context) ([]RawProc, error) {
	n := c.n.Add(1)
	if c.unsupported {
		return nil, ErrProcUnsupported
	}
	if n <= c.panicFirst {
		panic("读进程表炸了")
	}
	if n <= c.panicFirst+c.failFirst {
		return nil, context.DeadlineExceeded
	}
	return append([]RawProc(nil), c.procs...), nil
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时：%s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRunMaintainFollowsTheConsentAndStopsWithTheContext(t *testing.T) {
	const port = 9222
	dir := t.TempDir()
	src := &countingProcs{procs: cursorTree(port, time.Now().Add(-time.Hour), time.Second, time.Second, time.Second)}
	ex := New(Options{DataDir: dir, Procs: src, ProcInterval: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { ex.RunMaintain(ctx); close(done) }()

	// 没有同意文件、档位 off：循环在跑，但一个进程都不读
	time.Sleep(120 * time.Millisecond)
	if n := src.n.Load(); n != 0 {
		t.Fatalf("没有 observe 时不该读进程表：%d", n)
	}
	writeObserve(t, dir, port, MaintainOff)
	time.Sleep(60 * time.Millisecond)
	if n := src.n.Load(); n != 0 {
		t.Fatalf("maintain=off 时不该读进程表：%d", n)
	}

	// 打开 observe：几个间隔之内开始连续采样
	writeObserve(t, dir, port, MaintainObserve)
	waitFor(t, "observe 之后连续采样", func() bool { return src.n.Load() >= 4 })

	// 改回 off：很快停止读取
	writeObserve(t, dir, port, MaintainOff)
	time.Sleep(80 * time.Millisecond) // 正在进行的一轮可以做完
	n1 := src.n.Load()
	time.Sleep(150 * time.Millisecond)
	if n2 := src.n.Load(); n2 != n1 {
		t.Errorf("改回 off 之后应停止读取：%d → %d", n1, n2)
	}

	// 再打开又恢复；ctx 结束后循环退出、不再读取
	writeObserve(t, dir, port, MaintainObserve)
	waitFor(t, "重新打开后恢复采样", func() bool { return src.n.Load() >= n1+3 })
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 取消后 RunMaintain 没有退出")
	}
	n3 := src.n.Load()
	time.Sleep(60 * time.Millisecond)
	if src.n.Load() != n3 {
		t.Error("退出之后不该再读进程表")
	}
}

// 读进程表 panic 或失败，只影响那一轮：循环不停，下一轮恢复，probe 里看得到失败的状态。
func TestRunMaintainSurvivesAFailingProcessTable(t *testing.T) {
	const port = 9222
	dir := t.TempDir()
	writeObserve(t, dir, port, MaintainObserve)
	src := &countingProcs{panicFirst: 2, failFirst: 2, procs: cursorTree(port, time.Now().Add(-time.Hour), time.Second, time.Second, time.Second)}
	ex := New(Options{DataDir: dir, Procs: src, ProcInterval: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); ex.RunMaintain(ctx) }()
	defer func() { cancel(); wg.Wait() }()

	waitFor(t, "失败之后恢复采样", func() bool { return src.n.Load() >= 7 })
	cfg, _ := LoadConsent(dir)
	got := ex.procSummary(cfg)
	if got == nil || (got.State != termproto.GuiProcRunning && got.State != termproto.GuiProcWarming) || got.Procs != 3 {
		t.Errorf("恢复之后应给出正常的指标：%+v", got)
	}

	// 平台不支持：状态如实说明，循环照常
	un := New(Options{DataDir: dir, Procs: &countingProcs{unsupported: true}, ProcInterval: time.Minute})
	un.maintainTick(context.Background())
	if g := un.procSummary(cfg); g == nil || g.State != termproto.GuiProcUnsupported {
		t.Errorf("不支持的平台：%+v", g)
	}
}
