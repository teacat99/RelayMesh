//go:build linux

package supervise

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// 接力判断前面的几道门，以及变异检查（2026-12-03）发现原先没有测试钉住的几处行为：
// 自检的 ctx 超时、升级事务没收尾 / 程序文件读不到时一次自检都不做、升级器在退避等待期间结束时不等满退避、
// Stop 不对还在优雅退出的看护重复发 SIGTERM、钩子零值取默认值。

// pendingUpdaterHooks 是「升级事务一直没收尾」的升级器钩子（只有 Pending 会被接力判断用到）。
func pendingUpdaterHooks() *UpdaterHooks {
	return &UpdaterHooks{Pending: func(string) bool { return true }}
}

func TestRefreshCheckGetsAContextWithTheConfiguredTimeout(t *testing.T) {
	// 自检钩子拿到的 ctx 必须带 CheckTimeout 的截止时间：杀掉卡住的 selfcheck 靠的就是它（看护自己的硬性上限只是兜底）。
	var left atomic.Int64 // 钩子看到的剩余毫秒数；-1 表示 ctx 没有截止时间
	r := newRefreshRig(t, func(h *RefreshHooks) {
		h.CheckTimeout = 700 * time.Millisecond
		h.Check = func(ctx context.Context, m Manifest) (string, error) {
			if dl, ok := ctx.Deadline(); ok {
				left.Store(int64(time.Until(dl) / time.Millisecond))
			} else {
				left.Store(-1)
			}
			return testProgTag(m.Argv[0]), nil
		}
	})
	r.upgrade("v2")
	r.s.startRefreshCheck(r.s.programToken())
	select {
	case <-r.s.chk:
	case <-time.After(5 * time.Second):
		t.Fatal("自检没有返回")
	}
	if ms := left.Load(); ms <= 0 || ms > 700 {
		t.Fatalf("钩子拿到的 ctx 应在 CheckTimeout（700 毫秒）内到期：剩余 %d 毫秒", ms)
	}
}

func TestRefreshWaitsOutAnUpdateTransactionThatIsStillPending(t *testing.T) {
	// 升级事务没收尾时程序处在半截状态：这时候去自检，可能撞上半截文件而失败，还会把这份程序记成「不再重试」。
	// 所以事务没收尾期间根本不做自检（不是做了再等）：钩子一次都不被调用，也不留下任何失败记录。
	t.Run("升级器退出之后", func(t *testing.T) {
		r := newRefreshRig(t, nil)
		r.upgrade("v2")
		r.s.opt.Updater = pendingUpdaterHooks()
		r.s.afterUpdaterExit(nil)
		time.Sleep(50 * time.Millisecond) // 自检在后台 goroutine 里：给它一点时间，确认确实没起
		if r.s.chk != nil || r.checks.Load() != 0 {
			t.Fatalf("事务没收尾，不该开始自检：chk=%v checks=%d", r.s.chk != nil, r.checks.Load())
		}
	})
	t.Run("重启点", func(t *testing.T) {
		r := newRefreshRig(t, nil)
		r.upgrade("v2")
		r.s.opt.Updater = pendingUpdaterHooks()
		if out := r.maybeRefresh(); out != refreshNone || r.checks.Load() != 0 || r.s.failedToken != "" || r.s.st.LastHandoff != "" {
			t.Fatalf("事务没收尾，重启点不做自检也不留记录：out=%v checks=%d failed=%q note=%q", out, r.checks.Load(), r.s.failedToken, r.s.st.LastHandoff)
		}
		// 对照：事务收尾之后，同一份程序照常自检（排除装置本身有问题）。
		r.s.opt.Updater = nil
		r.maybeRefresh()
		if r.checks.Load() != 1 {
			t.Fatalf("事务收尾之后应当自检一次：%d", r.checks.Load())
		}
	})
}

func TestRefreshDoesNothingWhenTheProgramFileCannotBeRead(t *testing.T) {
	// 程序文件读不到（正在被换、或被删了）：令牌是空的，不是「又一份新程序」，不能拿它去自检，更不能记成失败。
	t.Run("升级器退出之后", func(t *testing.T) {
		r := newRefreshRig(t, nil)
		if err := os.Remove(r.prog); err != nil {
			t.Fatal(err)
		}
		r.s.afterUpdaterExit(nil)
		time.Sleep(50 * time.Millisecond)
		if r.s.chk != nil || r.checks.Load() != 0 {
			t.Fatalf("程序文件读不到，不该开始自检：chk=%v checks=%d", r.s.chk != nil, r.checks.Load())
		}
	})
	t.Run("重启点", func(t *testing.T) {
		r := newRefreshRig(t, nil)
		if err := os.Remove(r.prog); err != nil {
			t.Fatal(err)
		}
		if out := r.maybeRefresh(); out != refreshNone || r.checks.Load() != 0 || r.s.failedToken != "" || r.s.st.LastHandoff != "" {
			t.Fatalf("程序文件读不到，重启点不自检也不留记录：out=%v checks=%d failed=%q note=%q", out, r.checks.Load(), r.s.failedToken, r.s.st.LastHandoff)
		}
	})
}

func TestRefreshHooksZeroAndNegativeValuesFallBackToDefaults(t *testing.T) {
	// 文档写的是「零值取默认」：零值与负值都不能被当成「0 秒」「0 次」。
	for name, h := range map[string]*RefreshHooks{
		"零值": {},
		"负值": {CheckTimeout: -time.Second, ReadyTimeout: -time.Second, MaxPerHour: -1},
	} {
		if h.checkTimeout() != 15*time.Second || h.readyTimeout() != 15*time.Second || h.maxPerHour() != 3 {
			t.Errorf("%s：应取默认值（15 秒、15 秒、3 次）：%v %v %d", name, h.checkTimeout(), h.readyTimeout(), h.maxPerHour())
		}
	}
}

func TestRelayHappensRightAwayWhenTheUpdaterFinishesDuringTheBackoffWait(t *testing.T) {
	// Agent 恰好在升级期间崩了、看护正在退避等待（这里 30 秒）：升级器正常结束、程序换过——不必等满退避，马上在重启点接力。
	r := newRelayRig(t, NameAgent, "v1")
	old := r.startOld(t, func(o *Options) {
		o.Updater = updaterTestHooks("sleep 1")
		o.Backoff = Backoff{Min: 30 * time.Second, Max: 30 * time.Second, Stable: time.Hour}
	})
	child := waitChildAliveAs(t, r)
	if err := RequestUpdater(r.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器在运行", func() bool { return Check(r.ref).UpdaterPID > 0 })
	r.writeProg(t, "v2", "") // 升级器换了程序
	_ = syscall.Kill(-child, syscall.SIGKILL)
	_ = syscall.Kill(child, syscall.SIGKILL) // 升级期间 Agent 崩了：看护进入 30 秒的退避等待
	waitFor(t, 5*time.Second, "看护发现子进程退出", func() bool { return !Check(r.ref).ChildAlive })

	if err := old.waitReturn(t, 10*time.Second); err != nil { // 升级器约 1 秒后结束；等满退避要 30 秒
		t.Fatalf("升级器结束后应马上接力，不必等满退避：%v\n%s", err, r.logText(t))
	}
	waitRelayed(t, r, os.Getpid(), child)
	if n := r.logCount(t, "不再等待退避，马上在重启点换成新程序"); n != 1 {
		t.Errorf("日志里应说明没有等退避：%d\n%s", n, r.logText(t))
	}
}

func TestStopSendsOnlyOneSIGTERMToASupervisorThatIsStillStopping(t *testing.T) {
	// 看护收到 SIGTERM 之后要先优雅地停子进程，这需要一点时间：状态文件里的进程号没变、进程也还在，Stop 就只是等着，
	// 不能每个轮询周期再发一次——对别的程序来说，第二个 SIGTERM 往往意味着「别等了，立刻退出」。
	ref := Ref{Name: NameAgent, StateDir: t.TempDir()}
	// 一个收到 SIGTERM 之后再过 0.8 秒才退出的「看护」；装好 trap 之后才写 ready 文件（之前收到 SIGTERM 会被默认动作立刻带走）。
	ready := filepath.Join(t.TempDir(), "ready")
	c := exec.Command("sh", "-c", `trap 'sleep 0.8; exit 0' TERM; : > "$1"; while :; do sleep 0.05; done`, "sh", ready)
	if err := c.Start(); err != nil {
		t.Skipf("无法启动 sh：%v", err)
	}
	done := make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	t.Cleanup(func() { _ = c.Process.Kill() })
	waitFor(t, 5*time.Second, "sh 装好了 trap", func() bool { _, err := os.Stat(ready); return err == nil })
	pid := c.Process.Pid
	ticks, ok := procStart(pid)
	if !ok {
		t.Skip("读不到启动时刻")
	}
	lock, err := acquireLock(ref) // 由本测试代为持有；「看护」一退出就释放，Stop 看到锁没人持有就返回
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.release)
	if err := writeState(ref, State{SupervisorPID: pid, SupervisorStart: ticks}); err != nil {
		t.Fatal(err)
	}
	go func() { <-done; lock.release() }()

	var sigterms atomic.Int32
	orig := killFn
	killFn = func(p int, sig syscall.Signal) error {
		if p == pid && sig == syscall.SIGTERM {
			sigterms.Add(1)
		}
		return orig(p, sig)
	}
	t.Cleanup(func() { killFn = orig })

	began := time.Now()
	if err := Stop(ref, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took < 500*time.Millisecond {
		t.Fatalf("装置有问题：这个「看护」应当要 0.8 秒才退出，Stop 只等了 %v", took)
	}
	if n := sigterms.Load(); n != 1 {
		t.Fatalf("进程号没变、进程还在优雅退出时，Stop 只该发一次 SIGTERM：%d 次", n)
	}
}

func TestStopDoesNotFollowAStateFileThatPointsAtSomeOtherProcess(t *testing.T) {
	// 状态文件里的进程号换了，可那个进程的启动时刻对不上（进程号被别的程序复用了，或状态文件是陈旧的）：它不是看护，
	// 不能把 SIGTERM 发给它——误杀一个不相干的进程，比多等一会儿糟得多。
	ref := Ref{Name: NameAgent, StateDir: t.TempDir()}
	spawn := func() (*exec.Cmd, uint64) {
		c := exec.Command("sleep", "300")
		if err := c.Start(); err != nil {
			t.Skipf("无法启动 sleep：%v", err)
		}
		go func() { _ = c.Wait() }()
		t.Cleanup(func() { _ = c.Process.Kill() })
		ticks, ok := procStart(c.Process.Pid)
		if !ok {
			t.Skip("读不到启动时刻")
		}
		return c, ticks
	}
	p1, ticks1 := spawn() // 真看护：收到 SIGTERM 就死
	bystander, bystanderTicks := spawn()
	lock, err := acquireLock(ref) // 锁一直握着：Stop 会进入「看状态文件有没有换人」的分支
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.release)
	if err := writeState(ref, State{SupervisorPID: p1.Process.Pid, SupervisorStart: ticks1}); err != nil {
		t.Fatal(err)
	}
	var toBystander atomic.Int32
	orig := killFn
	killFn = func(p int, sig syscall.Signal) error {
		if p == bystander.Process.Pid {
			toBystander.Add(1)
		}
		return orig(p, sig)
	}
	t.Cleanup(func() { killFn = orig })
	go func() { // p1 一死，状态文件指向旁观的进程，但启动时刻是错的；过一阵（够 Stop 轮询十几次）锁才释放
		for pidAlive(p1.Process.Pid) {
			time.Sleep(10 * time.Millisecond)
		}
		_ = writeState(ref, State{SupervisorPID: bystander.Process.Pid, SupervisorStart: bystanderTicks + 1})
		time.Sleep(1500 * time.Millisecond)
		lock.release()
	}()

	if err := Stop(ref, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if n := toBystander.Load(); n != 0 || !pidAlive(bystander.Process.Pid) {
		t.Fatalf("启动时刻对不上的进程不是看护，Stop 不该给它发信号：发了 %d 次，还活着=%v", n, pidAlive(bystander.Process.Pid))
	}
}
