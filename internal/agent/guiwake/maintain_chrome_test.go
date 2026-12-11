//go:build linux

package guiwake

import (
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// probe 里的进程指标（#320 阶段 1）：同意文件 maintain=observe 才附上；别的情形整块不出现，也不读进程表。
// 假页面（真 Chrome）负责界面那一半，进程表用脚本化的来源，所以不依赖本机有没有开着 Cursor。

// observeScene 造一个场景：执行器用脚本化的进程来源（Cursor 主进程带着测试 Chrome 的调试端口）。
func observeScene(t *testing.T, steps ...procStep) (*scene, *scriptedProcs) {
	t.Helper()
	s := newScene(t, map[string]any{"convs": convsCfg(idA, idB), "selected": idB})
	if len(steps) == 0 {
		steps = []procStep{{procs: cursorTree(s.env.port, time.Now().Add(-time.Hour), 10*time.Second, 5*time.Second, time.Second)}}
	}
	src := &scriptedProcs{steps: steps}
	s.ex = New(Options{DataDir: s.dir, Timing: fastTiming(), Procs: src, ProcInterval: 20 * time.Millisecond})
	return s, src
}

func TestProbe_ProcMetricsOnlyWhenObserving(t *testing.T) {
	root := time.Now().Add(-time.Hour)
	// 场景里的端口要等 Chrome 起来才知道，所以先建场景再给脚本；两份进程表之间 CPU 累计值增长，第二次才算得出 CPU
	s, src := observeScene(t)
	src.steps = []procStep{
		{procs: cursorTree(s.env.port, root, 10*time.Second, 5*time.Second, time.Second)},
		{procs: cursorTree(s.env.port, root, 11*time.Second, 5*time.Second, time.Second)},
	}

	// 缺省（没写 maintain）：整块没有，也一个进程都没读
	res := s.probe("")
	mustOutcome(t, res, termproto.GuiOutcomeRead, "")
	if res.Probe == nil || res.Probe.Proc != nil || src.Calls() != 0 {
		t.Fatalf("缺省不该有进程指标，也不该读进程表：proc=%+v 读了 %d 次", res.Probe.Proc, src.Calls())
	}

	// observe：第一次 probe 自己采一份（后台循环没在跑），只有一份样本：warming，进程数与内存已经有
	s.writeConsent(Consent{Enabled: true, Allow: allOps(), Maintain: MaintainObserve})
	res = s.probe("")
	mustOutcome(t, res, termproto.GuiOutcomeRead, "")
	p := res.Probe.Proc
	if p == nil || p.State != termproto.GuiProcWarming || p.Procs != 3 || p.RSSMB != 175 || p.UptimeSec < 3590 || p.UptimeSec > 3700 || src.Calls() != 1 {
		t.Fatalf("第一次 probe：%+v，读了 %d 次", p, src.Calls())
	}

	// 隔一会儿再 probe：补采第二份，CPU 算得出来
	time.Sleep(60 * time.Millisecond)
	res = s.probe("")
	p = res.Probe.Proc
	if p == nil || p.State != termproto.GuiProcRunning || p.Samples != 2 || p.CPUAvg <= 0 || src.Calls() != 2 {
		t.Fatalf("第二次 probe：%+v，读了 %d 次", p, src.Calls())
	}
	// probe 的其余内容不受影响
	if res.Probe.RowsTotal != 2 || res.Probe.Selected != idB {
		t.Errorf("probe 本身的内容不该变：%+v", res.Probe)
	}

	// 改回 off：整块消失，不再读
	s.writeConsent(Consent{Enabled: true, Allow: allOps(), Maintain: MaintainOff})
	calls := src.Calls()
	res = s.probe("")
	if res.Probe == nil || res.Probe.Proc != nil || src.Calls() != calls {
		t.Errorf("改回 off 之后不该再有进程指标：%+v，读了 %d → %d 次", res.Probe.Proc, calls, src.Calls())
	}
}

// 进程表读不到 Cursor（没开，或没用这个调试端口启动）：probe 照常成功，指标里如实写 not_found，而不是编一个数。
func TestProbe_ProcMetricsReportNotFoundAndErrors(t *testing.T) {
	// 每个场景一个子测试：页面在子测试结束时才关，否则前面的页面还开着，会被当成「多个页面同时匹配」。
	t.Run("没找到", func(t *testing.T) {
		s, _ := observeScene(t, procStep{procs: []RawProc{{PID: 1, PPID: 0}, {PID: 200, PPID: 1, CPU: time.Hour, RSS: 1 << 30}}})
		s.writeConsent(Consent{Enabled: true, Allow: allOps(), Maintain: MaintainObserve})
		res := s.probe("")
		mustOutcome(t, res, termproto.GuiOutcomeRead, "")
		if p := res.Probe.Proc; p == nil || p.State != termproto.GuiProcNotFound || p.Procs != 0 || p.RSSMB != 0 || p.Note == "" {
			t.Errorf("进程表里没有带这个端口的主进程：%+v", p)
		}
	})
	t.Run("平台不支持", func(t *testing.T) {
		s, _ := observeScene(t, procStep{err: ErrProcUnsupported})
		s.writeConsent(Consent{Enabled: true, Allow: allOps(), Maintain: MaintainObserve})
		res := s.probe("")
		mustOutcome(t, res, termproto.GuiOutcomeRead, "")
		if p := res.Probe.Proc; p == nil || p.State != termproto.GuiProcUnsupported {
			t.Errorf("平台不支持：%+v", p)
		}
	})
}

// 动作在点发送之前失败时附带的页面快照里同样带着指标（那正是想知道「是不是客户端太忙」的时候）；off 时没有。
func TestFailure_SnapshotCarriesProcMetricsOnlyWhenObserving(t *testing.T) {
	s, src := observeScene(t)
	res := s.resume(idC, "hello") // 侧栏里没有这个会话
	if res.Outcome != termproto.GuiOutcomeNotSent || res.Probe == nil {
		t.Fatalf("应当在发送之前失败并附上页面快照：%+v", res)
	}
	if res.Probe.Proc != nil || src.Calls() != 0 {
		t.Fatalf("off 时失败结果里也不该有进程指标：%+v，读了 %d 次", res.Probe.Proc, src.Calls())
	}

	s.writeConsent(Consent{Enabled: true, Allow: allOps(), Maintain: MaintainObserve})
	res = s.resume(idC, "hello")
	if res.Outcome != termproto.GuiOutcomeNotSent || res.Probe == nil || res.Probe.Proc == nil || res.Probe.Proc.Procs != 3 {
		t.Fatalf("observe 时失败结果的快照里应当带着指标：%+v", res)
	}
	if st := s.state(); len(st.Sent) != 0 || st.Inputs != 0 {
		t.Errorf("没有发送任何东西：%+v", st)
	}
}
