//go:build linux

package supervise

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// 这个文件补的是变异检查（#359）发现的盲区：每个用例都对应一类「改坏了、原来的测试却没发现」的写法，
// 用例名与注释写明它守的是哪条不变量。

// --- 请求文件的校验 -------------------------------------------------------------------------------------------------

func TestReadUpdaterRequestRejections(t *testing.T) {
	now := time.Now()
	good := fmt.Sprintf(`{"v":1,"job":"job-1","at":%d}`, now.Unix())
	cases := []struct {
		name  string
		setup func(t *testing.T, path string)
		want  string // 空串表示应被接受，否则是错误里应出现的片段
	}{
		{"本用户的 0600 文件", func(t *testing.T, p string) { writeReq(t, p, good, 0o600) }, ""},
		{"别人只读的 0644 也接受（只看写权限）", func(t *testing.T, p string) { writeReq(t, p, good, 0o644) }, ""},
		{"只有同组可写（0620）", func(t *testing.T, p string) { writeReq(t, p, good, 0o620) }, "允许别的用户写入"},
		{"只有别的用户可写（0602）", func(t *testing.T, p string) { writeReq(t, p, good, 0o602) }, "允许别的用户写入"},
		{"同组与别的用户都可写（0666）", func(t *testing.T, p string) { writeReq(t, p, good, 0o666) }, "允许别的用户写入"},
		{"符号链接", func(t *testing.T, p string) {
			real := p + ".real"
			writeReq(t, real, good, 0o600)
			if err := os.Symlink(real, p); err != nil {
				t.Fatal(err)
			}
		}, "读不到请求文件"},
		{"是目录（原因要说清是「不是普通文件」）", func(t *testing.T, p string) {
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
		}, "不是普通文件"},
		{"超过大小上限", func(t *testing.T, p string) {
			writeReq(t, p, good+strings.Repeat(" ", 2000), 0o600)
		}, "大小不对"},
		{"没有这个文件", func(t *testing.T, p string) {}, "读不到请求文件"},
	}
	if os.Geteuid() == 0 {
		cases = append(cases, struct {
			name  string
			setup func(t *testing.T, path string)
			want  string
		}{"所有者不是运行看护的用户", func(t *testing.T, p string) {
			writeReq(t, p, good, 0o600)
			if err := os.Chown(p, 65534, -1); err != nil {
				t.Skipf("无法改所有者：%v", err)
			}
		}, "所有者"})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ref := Ref{Name: NameAgent, StateDir: t.TempDir()}
			c.setup(t, ref.RequestPath())
			r, err := readUpdaterRequest(ref, now)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("应被接受：%v", err)
			case c.want == "" && r.Job != "job-1":
				t.Errorf("读回来的作业不对：%+v", r)
			case c.want != "" && err == nil:
				t.Errorf("应被拒绝（%s）", c.want)
			case c.want != "" && !strings.Contains(err.Error(), c.want):
				t.Errorf("拒绝的原因应包含 %q：%v", c.want, err)
			}
		})
	}
}

// endlessSpaces 是读不完的数据源：用来证明读请求时有上限（不会被超大的文件或设备拖住）。
type endlessSpaces struct{ read int }

func (e *endlessSpaces) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	e.read += len(p)
	return len(p), nil
}

func TestReadRequestDataStopsAtLimit(t *testing.T) {
	src := &endlessSpaces{}
	data, err := readRequestData(src)
	if err != nil {
		t.Fatal(err)
	}
	// 上限 1024 字节 + 多读的一个字节（足以让校验判「大小不对」）；写字面值，常量被改动时才会被发现。
	if len(data) != 1025 || src.read != 1025 {
		t.Errorf("最多只读 1025 字节：返回 %d 字节，数据源被读走 %d 字节", len(data), src.read)
	}
}

// --- 能不能交给看护 ---------------------------------------------------------------------------------------------------

func TestUpdaterReadyExplainsUnreadableAndStartingStates(t *testing.T) {
	// 看不到看护的状态（锁文件的位置被目录占着，打不开；与「普通用户看管理员目录」同类）：
	// 要如实说「读不到」，不能说成「没在运行」，更不能放行——放行就会给一个看不见的看护发 SIGUSR2。
	i := newInstance(t, "true")
	if err := os.MkdirAll(i.ref.LockPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	err := UpdaterReady(i.ref, os.Getpid())
	if err == nil || errors.Is(err, ErrNotRunning) || !strings.Contains(err.Error(), "读不到看护的状态") {
		t.Errorf("看不到状态应报「读不到看护的状态」：%v", err)
	}
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err == nil {
		t.Error("看不到状态不能发请求")
	}
	if _, statErr := os.Stat(i.ref.RequestPath()); statErr == nil {
		t.Error("没发出去的请求不该留下请求文件")
	}

	// 刚启动：锁已经被拿走、状态文件还没写好——稍后再试，不是「可以发」。
	j := newInstance(t, "true")
	if err := os.MkdirAll(j.ref.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireLock(j.ref)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.release()
	err = UpdaterReady(j.ref, os.Getpid())
	if err == nil || errors.Is(err, ErrNotRunning) || !strings.Contains(err.Error(), "刚启动") {
		t.Errorf("刚启动应报「看护刚启动」：%v", err)
	}
	if err := RequestUpdater(j.ref, "job-1", os.Getpid(), time.Now()); err == nil {
		t.Error("刚启动不能发请求")
	}
}

func TestRequestUpdaterRemovesRequestWhenSignalFails(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	startRun(t, i, updaterOpts("true", nil))
	waitAgent(t, i)
	old := killFn
	t.Cleanup(func() { killFn = old })
	killFn = func(pid int, sig syscall.Signal) error { return syscall.ESRCH }
	err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now())
	if err == nil || !strings.Contains(err.Error(), "无法通知看护") {
		t.Fatalf("通知失败应返回错误：%v", err)
	}
	if _, statErr := os.Stat(i.ref.RequestPath()); statErr == nil {
		t.Error("通知失败要撤掉请求文件，免得它躺在那里被后来的信号误用")
	}
}

func TestUpdaterArgvRejectsEmptyCommandLine(t *testing.T) {
	s := &supervisor{opt: Options{Updater: &UpdaterHooks{Argv: func(Manifest) ([]string, bool) { return []string{}, true }}}}
	if argv, ok := s.updaterArgv(); ok || argv != nil {
		t.Errorf("空命令行不能当成可用的升级器命令行：%v %v", argv, ok)
	}
	if s.refreshCaps() || len(s.st.Caps) != 0 {
		t.Error("命令行推不出来就不亮能力")
	}
	if env := s.updaterEnv(nil); env != nil {
		t.Errorf("命令行推不出来就不给子进程写看护环境变量：%v", env)
	}
}

// --- 拒绝之后与升级器输出 -----------------------------------------------------------------------------------------------

func TestRejectedRequestFileIsRemovedAndNothingRuns(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker := i.path("upd.marker")
	startRun(t, i, updaterOpts(fmt.Sprintf("echo run >> '%s'", marker), nil))
	waitAgent(t, i)
	if err := os.MkdirAll(i.ref.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeReq(t, i.ref.RequestPath(), fmt.Sprintf(`{"v":1,"job":"old","at":%d}`, time.Now().Add(-time.Hour).Unix()), 0o600)
	sendUSR2(t)
	waitLog(t, i, "升级器请求无效，已忽略", 1)
	waitFor(t, 3*time.Second, "被拒绝的请求文件被删掉", func() bool {
		_, err := os.Lstat(i.ref.RequestPath())
		return os.IsNotExist(err)
	})
	// 文件没了，之后再来的信号读不到任何东西：不会把一份「被拒绝过的」请求又读一遍。
	sendUSR2(t)
	waitLog(t, i, "升级器请求无效，已忽略", 2)
	if _, err := os.Stat(marker); err == nil {
		t.Error("被拒绝的请求不该拉起升级器")
	}
}

func TestUpdaterOutputIsWrittenToSupervisorLog(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	startRun(t, i, updaterOpts("echo UPD-OUT-LINE; echo UPD-ERR-LINE >&2", nil))
	waitAgent(t, i)
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器的标准输出与错误输出都进了看护日志", func() bool {
		log := i.logText(t)
		return strings.Contains(log, "UPD-OUT-LINE") && strings.Contains(log, "UPD-ERR-LINE")
	})
}

func TestStartupLogStatesWhetherChannelIsEnabled(t *testing.T) {
	// Agent 的看护：启动那一刻就亮出能力，日志里说清通道已启用；会话守护的看护：说明不支持、不亮能力。
	i := newInstance(t, "exec sleep 300")
	startRun(t, i, updaterOpts("true", nil))
	waitAgent(t, i)
	if log := i.logText(t); !strings.Contains(log, "升级器通道：已启用（能力 "+CapUpdater+"）") {
		t.Errorf("启动日志应写明通道已启用与亮出的能力：\n%s", log)
	}
	h := newInstance(t, "exec sleep 300")
	h.m.Name = NameHolder
	h.ref = h.m.Ref()
	h.write(t)
	startRun(t, h, updaterOpts("true", nil))
	waitAgent(t, h)
	if log := h.logText(t); !strings.Contains(log, "不支持由看护拉起升级器") {
		t.Errorf("会话守护的看护应写明不支持：\n%s", log)
	}
}

// --- 补跑 ------------------------------------------------------------------------------------------------------------

func TestStoppingSupervisorNeverRerunsUpdater(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker := i.path("upd.marker")
	// 事务在升级器起来之后才变成「没收尾」：看护启动时没有事务，所以升级器是这次请求拉起的（不是启动补跑——启动补跑自己就占了
	// 「每轮最多补跑一次」的名额，那样即使退出途中允许补跑，也会被名额挡住，测不到「退出途中不补跑」本身）。
	// 如果退出途中允许补跑，被 SIGTERM 打断的升级器（异常结束）一定会被再拉起一个。
	var pending atomic.Bool
	o := updaterOpts(fmt.Sprintf("echo run >> '%s'; exec sleep 60", marker), pending.Load)
	o.Updater.Grace = 200 * time.Millisecond
	stop := startRun(t, i, o)
	waitAgent(t, i)
	pending.Store(true)
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器起来", func() bool { return countLines(marker, "run") == 1 })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if n := countLines(marker, "run"); n != 1 {
		t.Errorf("看护退出时不该补跑升级器：%d", n)
	}
	if log := i.logText(t); strings.Contains(log, "再拉起一次升级器接手") {
		t.Errorf("看护退出时日志里不该有补跑：\n%s", log)
	}
}

func TestStartupRecoveryUpdaterIsNotRerunAgain(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker := i.path("upd.marker")
	// 事务一直「没收尾」、升级器每次都异常结束：启动补跑本身就是那一次补跑，不能再接一次（否则每次启动都多拉一轮）。
	startRun(t, i, updaterOpts(fmt.Sprintf("echo run >> '%s'; exit 1", marker), func() bool { return true }))
	waitFor(t, 5*time.Second, "启动补跑拉起的升级器已结束", func() bool {
		st := Check(i.ref)
		return countLines(marker, "run") >= 1 && st.UpdaterPID == 0 && st.UpdaterLastExit != ""
	})
	time.Sleep(500 * time.Millisecond)
	if n := countLines(marker, "run"); n != 1 {
		t.Errorf("启动补跑异常结束之后不该再补跑：%d", n)
	}
}

func TestUpdaterLeavingBackgroundChildIsNotAbnormalExit(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker, bgpid := i.path("upd.marker"), i.path("bg.pid")
	// 升级器自己正常退出，但留下一个攥着输出管道的后台进程：Wait 要等 WaitDelay 才返回「管道拖延」。这不是升级器的失败，不能补跑。
	script := fmt.Sprintf("echo run >> '%s'; sleep 30 & echo $! > '%s'; exit 0", marker, bgpid)
	var pending atomic.Bool
	startRun(t, i, updaterOpts(script, pending.Load))
	waitAgent(t, i)
	pending.Store(true) // 事务「没收尾」：若被当成异常结束就会补跑
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器起来", func() bool { return countLines(marker, "run") == 1 && readInt(bgpid) > 0 })
	t.Cleanup(func() {
		if p := readInt(bgpid); p > 0 {
			_ = syscall.Kill(p, syscall.SIGKILL)
		}
	})
	waitFor(t, 10*time.Second, "看护收了尸", func() bool {
		st := Check(i.ref)
		return st.UpdaterPID == 0 && st.UpdaterLastExit != ""
	})
	time.Sleep(400 * time.Millisecond)
	if n := countLines(marker, "run"); n != 1 {
		t.Errorf("升级器正常退出（只是留了个后台进程）不该被当成异常而补跑：%d", n)
	}
}

// --- 收拾升级器：先请它自己结束，再强杀 --------------------------------------------------------------------------------------

// gracefulUpdaterScript 收到 SIGTERM 时记一笔再正常退出：用来区分「先发 SIGTERM」与「直接强杀」。
func gracefulUpdaterScript(marker string) string {
	return fmt.Sprintf(`trap 'echo got-term >> "%s"; exit 0' TERM; echo run >> "%s"; while :; do sleep 0.1; done`, marker, marker)
}

func TestMaxRuntimeAsksUpdaterToStopBeforeKilling(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker := i.path("upd.marker")
	o := updaterOpts(gracefulUpdaterScript(marker), nil)
	o.Updater.MaxRuntime = 300 * time.Millisecond
	o.StopTimeout = 4 * time.Second // 若没有先发 SIGTERM，要等这么久才会被强杀
	startRun(t, i, o)
	waitAgent(t, i)
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "超时后先收到 SIGTERM、自己收了尾", func() bool { return countLines(marker, "got-term") == 1 })
	waitFor(t, 3*time.Second, "升级器被收尸", func() bool { return Check(i.ref).UpdaterPID == 0 })
	if st := Check(i.ref); !strings.Contains(st.UpdaterLastExit, "exit status 0") {
		t.Errorf("升级器应是自己正常退出的（不是被强杀）：%q", st.UpdaterLastExit)
	}
}

func TestStopAsksUpdaterToStopAfterGrace(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker := i.path("upd.marker")
	o := updaterOpts(gracefulUpdaterScript(marker), nil)
	o.Updater.Grace = 200 * time.Millisecond
	o.StopTimeout = 4 * time.Second // 若宽限到点不发 SIGTERM，要等这么久才会被强杀
	stop := startRun(t, i, o)
	waitAgent(t, i)
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器起来", func() bool { return countLines(marker, "run") == 1 })
	began := time.Now()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if countLines(marker, "got-term") != 1 {
		t.Errorf("宽限到点应先发 SIGTERM，让升级器自己收尾：%q", mustRead(marker))
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("升级器听话地结束了，不该等到强杀的时限：%v", took)
	}
}

// --- 孤儿升级器 ------------------------------------------------------------------------------------------------------

// bareSupervisor 造一个没有在运行的看护对象，只用来直接调它的清理方法。
func bareSupervisor(t *testing.T, i *instance, stopTimeout time.Duration) *supervisor {
	t.Helper()
	opt := fastOpts
	opt.StopTimeout = stopTimeout
	opt = opt.withDefaults()
	logw, err := openLog(i.ref.LogPath(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logw.Close() })
	return &supervisor{ref: i.ref, m: i.m, opt: opt, log: logw}
}

// startOrphan 起一个自成进程组的「孤儿升级器」（带一个同组的子进程），并像上一个看护那样写下它的记录。
func startOrphan(t *testing.T, i *instance, script string) (leader, child int) {
	t.Helper()
	pidfile, childfile := i.path("orphan.pid"), i.path("orphan-child.pid")
	cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf(script, childfile, pidfile))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Skipf("无法启动孤儿升级器：%v", err)
	}
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	waitFor(t, 3*time.Second, "孤儿与它的子进程都起来", func() bool { return readInt(pidfile) > 0 && readInt(childfile) > 0 })
	ticks, ok := procStart(cmd.Process.Pid)
	if !ok {
		t.Skip("读不到启动时刻")
	}
	if err := writeUpdater(i.ref, childRecord{PID: cmd.Process.Pid, Start: ticks, Argv0: "sh"}); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid, readInt(childfile)
}

func TestReapStaleUpdaterEndsWholeGroupAndWaits(t *testing.T) {
	cases := []struct {
		name        string
		script      string // 两个 %s：先是子进程号文件，后是自己的进程号文件
		stopTimeout time.Duration
		// waitsForExit：orphan 收到 SIGTERM 后还要 0.4 秒才自己退出（远小于 stopTimeout）——清理方法必须等到它退出才返回
		waitsForExit bool
	}{
		{"听话但收尾要一会儿", `sleep 300 & echo $! > '%s'; echo $$ > '%s'; trap 'sleep 0.4; exit 0' TERM; wait`, 3 * time.Second, true},
		{"忽略 SIGTERM，只能强杀（含它同组的子进程）", `trap '' TERM; (trap '' TERM; exec sleep 300) & echo $! > '%s'; echo $$ > '%s'; wait`, 300 * time.Millisecond, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			i := newInstance(t, "true")
			s := bareSupervisor(t, i, c.stopTimeout)
			leader, child := startOrphan(t, i, c.script)
			s.reapStaleUpdater()
			if c.waitsForExit && pidAlive(leader) {
				t.Error("清理方法应等孤儿升级器退出之后再返回（它在收尾，不能一边收尾一边被当成已经处理完）")
			}
			waitFor(t, 3*time.Second, "孤儿升级器退出", func() bool { return !pidAlive(leader) })
			waitFor(t, 3*time.Second, "孤儿升级器同组的子进程也被结束（整个进程组一起）", func() bool { return !pidAlive(child) })
			if _, ok := readUpdater(i.ref); ok {
				t.Error("清理之后记录应删除")
			}
			data, _ := os.ReadFile(i.ref.LogPath())
			if !strings.Contains(string(data), "孤儿升级器") {
				t.Errorf("日志里应记下清掉了孤儿升级器：\n%s", data)
			}
		})
	}
}

// --- 放弃跟踪 --------------------------------------------------------------------------------------------------------

func TestHungUpdaterIsAbandonedButItsRecordIsKept(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	pidfile := i.path("upd.pid")
	o := updaterOpts(fmt.Sprintf("echo $$ > '%s'; exec sleep 300", pidfile), nil)
	o.Updater.MaxRuntime = 200 * time.Millisecond
	o.StopTimeout = 200 * time.Millisecond
	old := killFn
	t.Cleanup(func() { killFn = old })
	// 对进程组的 SIGTERM / SIGKILL 都「没有响应」：模拟卡在内核里、怎么杀都不退的升级器。
	killFn = func(pid int, sig syscall.Signal) error {
		if pid < 0 {
			return nil
		}
		return old(pid, sig)
	}
	startRun(t, i, o)
	waitAgent(t, i)
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器起来", func() bool { return readInt(pidfile) > 0 })
	upd := readInt(pidfile)
	t.Cleanup(func() { _ = syscall.Kill(upd, syscall.SIGKILL) }) // 它对 killFn 没有响应，测试自己收拾
	// 脚本写出进程号早于看护登记它（登记在拉起之后：读启动时刻、写记录文件、存状态）。不先等登记，机器忙时下面的
	// 「升级器进程号 == 0」会在登记之前就成立，把「还没登记」误当成「已放弃跟踪」（偶发：结局为空、记录文件读不到）。
	waitFor(t, 5*time.Second, "看护登记了升级器", func() bool { return Check(i.ref).UpdaterPID == upd })
	waitFor(t, 15*time.Second, "放弃跟踪（不再用它挡着后面的请求）", func() bool { return Check(i.ref).UpdaterPID == 0 })
	if st := Check(i.ref); !strings.Contains(st.UpdaterLastExit, "放弃跟踪") {
		t.Errorf("结局应写明已放弃跟踪：%q", st.UpdaterLastExit)
	}
	if !pidAlive(upd) {
		t.Fatal("测试前提：升级器应还活着")
	}
	if rec, ok := readUpdater(i.ref); !ok || rec.PID != upd {
		t.Errorf("放弃跟踪时要留着记录文件：下一个看护启动时凭它（进程号 + 启动时刻）清孤儿：%+v %v", rec, ok)
	}
	if log := i.logText(t); !strings.Contains(log, "不再跟踪") {
		t.Errorf("日志里应写明不再跟踪：\n%s", log)
	}
}

// --- Agent 在退避时 ---------------------------------------------------------------------------------------------------

func TestUpdaterWorksWhileAgentIsBackingOff(t *testing.T) {
	i := newInstance(t, "exit 1") // Agent 起不来：看护在退避里等
	marker := i.path("upd.marker")
	o := updaterOpts(fmt.Sprintf("echo run >> '%s'; exit 0", marker), nil)
	o.Backoff = Backoff{Min: 30 * time.Second, Max: 30 * time.Second, Stable: time.Hour}
	startRun(t, i, o)
	waitFor(t, 5*time.Second, "Agent 退出、看护进入退避", func() bool {
		st := Check(i.ref)
		return st.Running && !st.ChildAlive && !st.State.RetryAt.IsZero()
	})
	restarts := Check(i.ref).State.Restarts
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "退避期间也受理请求、拉起升级器", func() bool { return countLines(marker, "run") == 1 })
	waitFor(t, 5*time.Second, "退避期间升级器退出也被收尸（状态里清掉）", func() bool {
		st := Check(i.ref)
		return st.UpdaterPID == 0 && st.UpdaterLastExit != ""
	})
	if st := Check(i.ref); st.State.Restarts != restarts || st.ChildAlive {
		t.Errorf("升级器的来去不该牵动正在退避的 Agent：%+v", st.State)
	}
}
