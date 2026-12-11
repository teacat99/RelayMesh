//go:build linux

package supervise

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// 看护接力的协议边与判断分支（#359 第二期 A2）：handoff_linux_test.go 用整套真实进程走通主路径，
// 这里把每个分支单独钉住——直接调 spawnNew（「新看护」是一段读写 4 号 / 5 号描述符的 shell）、直接调 confirmHandoff（真管道）、
// 用真实子进程检验 adoptHandoff 对描述符布局的每一项核对，以及 maybeRefresh / acceptCheck / awaitCheck 的判断。

// ---------- 装置 ----------

type spawnRig struct {
	s    *supervisor
	i    *instance
	sigs chan os.Signal
}

// newSpawnRig 造一个持有真锁文件的看护对象（没在运行），只用来直接调 spawnNew。
func newSpawnRig(t *testing.T) *spawnRig {
	t.Helper()
	i := newInstance(t, "exec sleep 300")
	s := bareSupervisor(t, i, time.Second)
	lock, err := acquireLock(i.ref)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.release)
	s.lock = lock
	return &spawnRig{s: s, i: i, sigs: make(chan os.Signal, 8)}
}

func (r *spawnRig) spawn(ctx context.Context, timeout time.Duration, script string) (relayResult, int, string) {
	return r.s.spawnNew(ctx, r.sigs, []string{"/bin/sh", "-c", script}, timeout)
}

// killGroupAtEnd 保证测试结束时演练进程一个不剩。
func killGroupAtEnd(t *testing.T, pid int) {
	t.Helper()
	t.Cleanup(func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})
}

// procSessionAndGroup 读 /proc/<pid>/stat 里的会话号与进程组号（进程名可能含空格，从最后一个右括号之后数起）。
func procSessionAndGroup(pid int) (sid, pgrp int, ok bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, false
	}
	text := string(data)
	idx := strings.LastIndexByte(text, ')')
	if idx < 0 {
		return 0, 0, false
	}
	f := strings.Fields(text[idx+1:]) // state ppid pgrp session …
	if len(f) < 4 {
		return 0, 0, false
	}
	pg, _ := strconv.Atoi(f[2])
	se, _ := strconv.Atoi(f[3])
	return se, pg, true
}

func shellQuoteTest(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// ---------- spawnNew：旧看护一侧的协议 ----------

func TestSpawnNewGivesTheNewSupervisorTheLockAndThePipesAndReleasesItAfterReady(t *testing.T) {
	r := newSpawnRig(t)
	envf, gatef := r.i.path("env.txt"), r.i.path("gate.txt")
	fd := func(n int) string { return r.i.path("fd" + strconv.Itoa(n) + ".txt") }
	// 新看护：把收到的环境变量与 3/4/5 号描述符的指向记下来，写就绪字节，再读放行管道里的一个字节。
	script := fmt.Sprintf(`printf '%%s' "$%s" > %s; readlink /proc/$$/fd/3 > %s; readlink /proc/$$/fd/4 > %s; readlink /proc/$$/fd/5 > %s; printf R >&4; dd bs=1 count=1 <&5 > %s 2>/dev/null; exec sleep 300`,
		EnvHandoff, shellQuoteTest(envf), shellQuoteTest(fd(3)), shellQuoteTest(fd(4)), shellQuoteTest(fd(5)), shellQuoteTest(gatef))

	res, pid, why := r.spawn(context.Background(), 10*time.Second, script)
	if pid > 0 {
		killGroupAtEnd(t, pid)
	}
	if res != relayReady || why != "" || pid <= 0 {
		t.Fatalf("新看护按协议就绪，应成功：res=%v pid=%d why=%q", res, pid, why)
	}
	waitFor(t, 5*time.Second, "新看护读到放行字节", func() bool { return mustRead(gatef) == string(rune(handoffGoByte)) })
	if got, want := mustRead(envf), fmt.Sprintf("from=%d", os.Getpid()); got != want {
		t.Errorf("环境变量应声明旧看护的进程号：%q，期望 %q", got, want)
	}
	if got := strings.TrimSpace(mustRead(fd(3))); got != r.i.ref.LockPath() {
		t.Errorf("3 号描述符应是锁文件 %s：%q", r.i.ref.LockPath(), got)
	}
	for _, n := range []int{4, 5} {
		if got := strings.TrimSpace(mustRead(fd(n))); !strings.HasPrefix(got, "pipe:[") {
			t.Errorf("%d 号描述符应是管道：%q", n, got)
		}
	}
	// 新看护自成会话与进程组：旧看护退出、终端关闭都不会牵连它；杀它时才能把整组一起杀掉。
	if sid, pgrp, ok := procSessionAndGroup(pid); !ok || sid != pid || pgrp != pid {
		t.Errorf("新看护应是自己会话与进程组的首领：pid=%d sid=%d pgrp=%d ok=%v", pid, sid, pgrp, ok)
	}
}

func TestSpawnNewRefusesAReadySignalThatIsNotTheAgreedByte(t *testing.T) {
	r := newSpawnRig(t)
	res, pid, why := r.spawn(context.Background(), 10*time.Second, "printf X >&4; exec sleep 300")
	if res != relayFailed || !strings.Contains(why, "就绪信号不对") {
		t.Fatalf("字节不对不能算就绪：res=%v why=%q", res, why)
	}
	if pidAlive(pid) {
		t.Error("失败之后新看护必须已经被杀掉并收走")
	}
}

func TestSpawnNewFailsWhenTheNewSupervisorClosesTheReadyPipeWithoutAByte(t *testing.T) {
	r := newSpawnRig(t)
	res, pid, why := r.spawn(context.Background(), 10*time.Second, "exec 4>&-; exec sleep 300")
	if res != relayFailed || !strings.Contains(why, "没有就绪就关掉了就绪管道") {
		t.Fatalf("res=%v why=%q", res, why)
	}
	if pidAlive(pid) {
		t.Error("失败之后新看护必须已经被杀掉并收走")
	}
}

func TestSpawnNewFailsWhenTheNewSupervisorExitsBeforeReadyAndReportsItsStartupError(t *testing.T) {
	r := newSpawnRig(t)
	res, pid, why := r.spawn(context.Background(), 10*time.Second, "echo boom-from-the-new-supervisor >&2; exit 7")
	if res != relayFailed {
		t.Fatalf("res=%v why=%q", res, why)
	}
	// 「退出」与「读端看到 EOF」几乎同时发生，两条失败原因都可能先到；共同点是都带上了新看护自己写的启动报错。
	if !strings.Contains(why, "boom-from-the-new-supervisor") || !(strings.Contains(why, "就绪管道") || strings.Contains(why, "就退出了")) {
		t.Fatalf("失败原因应带上新看护的启动报错：%q", why)
	}
	if pidAlive(pid) {
		t.Error("新看护应当已经被收走")
	}
}

func TestSpawnNewKillsANewSupervisorThatNeverBecomesReady(t *testing.T) {
	r := newSpawnRig(t)
	began := time.Now()
	res, pid, why := r.spawn(context.Background(), 300*time.Millisecond, "exec sleep 300")
	if res != relayFailed || !strings.Contains(why, "内没有就绪，已结束它") {
		t.Fatalf("res=%v why=%q", res, why)
	}
	if took := time.Since(began); took < 250*time.Millisecond || took > 10*time.Second {
		t.Errorf("应在 ready 超时（300 毫秒）附近返回：%v", took)
	}
	if pidAlive(pid) {
		t.Error("超时之后新看护必须已经被杀掉并收走")
	}
}

func TestSpawnNewReportsAProgramThatCannotBeStarted(t *testing.T) {
	r := newSpawnRig(t)
	res, pid, why := r.s.spawnNew(context.Background(), r.sigs, []string{"/nonexistent/relaymesh-agent", "supervise", "run"}, time.Second)
	if res != relayFailed || pid != 0 || !strings.Contains(why, "无法拉起新看护") {
		t.Fatalf("res=%v pid=%d why=%q", res, pid, why)
	}
}

func TestSpawnNewStopsAndKillsTheNewSupervisorOnATerminationSignal(t *testing.T) {
	for _, sig := range []os.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			r := newSpawnRig(t)
			r.sigs <- sig // 信号先到也不丢：通道有缓冲，进入等待循环就会读到
			res, pid, why := r.spawn(context.Background(), 30*time.Second, "exec sleep 300")
			if res != relayStopped || why != "" {
				t.Fatalf("收到终止信号应按停止处理：res=%v why=%q", res, why)
			}
			if pidAlive(pid) {
				t.Error("停止时新看护必须已经被杀掉并收走")
			}
		})
	}
}

func TestSpawnNewStopsOnContextCancelAndKillsTheWholeProcessGroup(t *testing.T) {
	r := newSpawnRig(t)
	childf := r.i.path("child.pid")
	ctx, cancel := context.WithCancel(context.Background())
	type outcome struct {
		res relayResult
		pid int
		why string
	}
	done := make(chan outcome, 1)
	go func() {
		// 新看护带着一个同进程组的子进程（比如它已经拉起的东西）：杀的时候要整组杀。
		res, pid, why := r.spawn(ctx, 30*time.Second, fmt.Sprintf("sleep 300 & echo $! > %s; wait", shellQuoteTest(childf)))
		done <- outcome{res, pid, why}
	}()
	waitFor(t, 10*time.Second, "新看护的子进程起来", func() bool { return readInt(childf) > 0 })
	child := readInt(childf)
	killGroupAtEnd(t, child)
	cancel()
	select {
	case o := <-done:
		if o.res != relayStopped || o.why != "" {
			t.Fatalf("ctx 取消应按停止处理：%+v", o)
		}
		if pidAlive(o.pid) {
			t.Error("新看护应当已经被杀掉并收走")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("spawnNew 没有在 ctx 取消后返回")
	}
	waitFor(t, 5*time.Second, "新看护同组的子进程也被杀掉", func() bool { return !pidAlive(child) })
}

func TestSpawnNewKeepsWaitingThroughHupUsr1AndRemembersUsr2(t *testing.T) {
	r := newSpawnRig(t)
	r.sigs <- syscall.SIGHUP
	r.sigs <- syscall.SIGUSR1
	r.sigs <- syscall.SIGUSR2
	// 新看护要半秒才就绪：这期间收到的三个信号都不能打断接力。
	res, pid, why := r.spawn(context.Background(), 10*time.Second, "sleep 0.5; printf R >&4; dd bs=1 count=1 <&5 >/dev/null 2>&1; exec sleep 300")
	if pid > 0 {
		killGroupAtEnd(t, pid)
	}
	if res != relayReady || why != "" {
		t.Fatalf("SIGHUP / SIGUSR1 / SIGUSR2 都不该打断接力：res=%v why=%q", res, why)
	}
	if !r.s.usr2 {
		t.Error("SIGUSR2（升级器请求）应当被记下，等接力有了结果再处理")
	}
	if text := r.i.logText(t); !strings.Contains(text, "收到重启请求：此刻没有子进程在运行") {
		t.Errorf("SIGUSR1 应记一笔:\n%s", text)
	}
}

// ---------- confirmHandoff：新看护一侧的协议 ----------

type confirmRig struct {
	s      *supervisor
	i      *instance
	readyR *os.File
	gateW  *os.File
	sigs   chan os.Signal
	cancel context.CancelFunc
	result chan bool
}

// startConfirm 起一个等放行的新看护（confirmHandoff 在 goroutine 里跑，管道是真的）。readerGone 为真时，就绪管道的读端先关掉
// （旧看护已经放弃接力的情形）。
func startConfirm(t *testing.T, readerGone bool) *confirmRig {
	t.Helper()
	i := newInstance(t, "exec sleep 300")
	if err := os.MkdirAll(i.m.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s := bareSupervisor(t, i, time.Second)
	s.opt.Version = "v-new"
	readyR, readyW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	gateR, gateW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readyR.Close(); _ = readyW.Close(); _ = gateR.Close(); _ = gateW.Close() })
	if readerGone {
		_ = readyR.Close()
	}
	s.in = &handoffIn{ready: readyW, gate: gateR, from: 4242}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &confirmRig{s: s, i: i, readyR: readyR, gateW: gateW, sigs: make(chan os.Signal, 8), cancel: cancel, result: make(chan bool, 1)}
	go func() { c.result <- s.confirmHandoff(ctx, c.sigs) }()
	return c
}

// readReady 读新看护写进就绪管道的那个字节。
func (c *confirmRig) readReady(t *testing.T) byte {
	t.Helper()
	_ = c.readyR.SetReadDeadline(time.Now().Add(5 * time.Second))
	var b [1]byte
	if _, err := c.readyR.Read(b[:]); err != nil {
		t.Fatalf("读不到就绪字节：%v", err)
	}
	return b[0]
}

func (c *confirmRig) wait(t *testing.T) bool {
	t.Helper()
	select {
	case v := <-c.result:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("confirmHandoff 没有在 10 秒内返回")
		return false
	}
}

func (c *confirmRig) stillWaiting() bool {
	select {
	case <-c.result:
		return false
	case <-time.After(150 * time.Millisecond):
		return true
	}
}

func TestConfirmHandoffReportsReadyThenWaitsForTheGoByte(t *testing.T) {
	c := startConfirm(t, false)
	if b := c.readReady(t); b != handoffReadyByte {
		t.Fatalf("就绪字节应是 %q：%q", handoffReadyByte, b)
	}
	if !c.stillWaiting() {
		t.Fatal("没收到放行之前不能往下走：两个看护不能同时拉 Agent")
	}
	if _, err := c.gateW.Write([]byte{handoffGoByte}); err != nil {
		t.Fatal(err)
	}
	if !c.wait(t) {
		t.Fatal("收到放行字节应返回 true")
	}
	st, ok := ReadState(c.i.ref)
	if !ok || !strings.Contains(st.LastHandoff, "接力成功：看护 pid 4242 → ") || !strings.Contains(st.LastHandoff, "v-new") || st.LastHandoffAt.IsZero() {
		t.Errorf("接力成功应记进状态文件：%+v ok=%v", st, ok)
	}
	if text := c.i.logText(t); !strings.Contains(text, "接力完成：已接替看护 pid 4242") {
		t.Errorf("应记日志:\n%s", text)
	}
}

func TestConfirmHandoffTreatsEndOfFileAsGoBecauseTheOldSupervisorIsGone(t *testing.T) {
	c := startConfirm(t, false)
	c.readReady(t)
	_ = c.gateW.Close() // 旧看护没来得及写放行字节就退出了：锁在新看护手里，它就是唯一的看护
	if !c.wait(t) {
		t.Fatal("旧看护已经不在，新看护应当继续")
	}
}

func TestConfirmHandoffGivesUpWaitingForTheGoByteAfterTheGateTimeout(t *testing.T) {
	restore := handoffGateTimeout
	t.Cleanup(func() { handoffGateTimeout = restore })
	handoffGateTimeout = 200 * time.Millisecond
	c := startConfirm(t, false)
	c.readReady(t)
	began := time.Now()
	if !c.wait(t) {
		t.Fatal("放行迟迟不来，新看护应继续按新看护运行")
	}
	if took := time.Since(began); took < 150*time.Millisecond {
		t.Errorf("应等满放行时限：%v", took)
	}
	if text := c.i.logText(t); !strings.Contains(text, "没有放行，继续按新看护运行") {
		t.Errorf("应记一笔:\n%s", text)
	}
}

func TestConfirmHandoffExitsWhenStoppedWhileWaiting(t *testing.T) {
	t.Run("SIGTERM", func(t *testing.T) {
		c := startConfirm(t, false)
		c.readReady(t)
		c.sigs <- syscall.SIGTERM
		if c.wait(t) {
			t.Fatal("等待放行期间收到 SIGTERM 应返回 false（退出）")
		}
		if st, _ := ReadState(c.i.ref); st.LastHandoff != "" {
			t.Errorf("没有完成接手，不该记接力成功：%q", st.LastHandoff)
		}
	})
	t.Run("ctx 取消", func(t *testing.T) {
		c := startConfirm(t, false)
		c.readReady(t)
		c.cancel()
		if c.wait(t) {
			t.Fatal("等待放行期间 ctx 取消应返回 false")
		}
	})
	t.Run("旧看护已经放弃：就绪字节写不进去", func(t *testing.T) {
		c := startConfirm(t, true)
		if c.wait(t) {
			t.Fatal("旧看护已经放弃接力，新看护应当退出")
		}
		if text := c.i.logText(t); !strings.Contains(text, "通知旧看护（pid 4242）就绪失败") {
			t.Errorf("应记原因:\n%s", text)
		}
	})
}

func TestConfirmHandoffHandlesAnUpdaterRequestThatArrivedDuringTheRelay(t *testing.T) {
	t.Run("等待期间收到 SIGUSR2", func(t *testing.T) {
		c := startConfirm(t, false)
		c.readReady(t)
		c.sigs <- syscall.SIGUSR2
		c.sigs <- syscall.SIGHUP // 忽略
		if !c.stillWaiting() {
			t.Fatal("SIGUSR2 与 SIGHUP 不该结束等待")
		}
		_, _ = c.gateW.Write([]byte{handoffGoByte})
		if !c.wait(t) {
			t.Fatal("应继续")
		}
		if c.s.usr2 {
			t.Error("补处理之后标记应清掉")
		}
		if text := c.i.logText(t); !strings.Contains(text, "收到升级器请求（SIGUSR2），但这个看护没有启用升级器通道，已忽略") {
			t.Errorf("接手之后应补处理升级器请求（这里没启用通道，所以是「忽略」）:\n%s", text)
		}
	})
	t.Run("请求文件已经在", func(t *testing.T) {
		c := startConfirm(t, false)
		if err := os.WriteFile(c.i.ref.RequestPath(), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		c.readReady(t)
		_ = c.gateW.Close()
		if !c.wait(t) {
			t.Fatal("应继续")
		}
		if text := c.i.logText(t); !strings.Contains(text, "收到升级器请求（SIGUSR2）") {
			t.Errorf("请求文件在，接手之后应处理一次:\n%s", text)
		}
	})
	t.Run("没有请求：什么都不补", func(t *testing.T) {
		c := startConfirm(t, false)
		c.readReady(t)
		_ = c.gateW.Close()
		if !c.wait(t) {
			t.Fatal("应继续")
		}
		if text := c.i.logText(t); strings.Contains(text, "升级器请求") {
			t.Errorf("没有请求就不该补处理:\n%s", text)
		}
	})
}

// ---------- adoptHandoff：对描述符布局的每一项核对（真实子进程，布局由本测试摆出来）----------

func TestAdoptHandoffRefusesEveryDescriptorLayoutThatIsNotAHandoff(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	i := newInstance(t, "exec sleep 300")
	lock, err := acquireLock(i.ref) // 本测试进程持锁：子进程「抢」不到
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.release)

	notLock, err := os.CreateTemp(t.TempDir(), "not-the-lock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = notLock.Close() })
	otherDescription, err := os.OpenFile(i.ref.LockPath(), os.O_RDWR, 0) // 同一个文件，另一个打开文件描述：锁不在它手里
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = otherDescription.Close() })
	readyR, readyW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	gateR, gateW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readyR.Close(); _ = readyW.Close(); _ = gateR.Close(); _ = gateW.Close() })

	// 锁路径是一个目录的实例：把这个目录的描述符当锁递过去，设备号与 inode 都对得上，只有文件类型不对。
	dirI := newInstance(t, "exec sleep 300")
	if err := os.MkdirAll(dirI.ref.LockPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir, err := os.Open(dirI.ref.LockPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lockDir.Close() })

	cases := []struct {
		name  string
		inst  *instance
		extra []*os.File
		want  string
	}{
		// 没给的描述符号码可能恰好被子进程自己的运行时占着（epoll、eventfd），所以「没收到」与「不是它要的类型」两种说法都算对：
		// 要钉住的是「一律拒绝」，不是运行时恰好把哪个号码分给了谁。
		{"什么描述符都没给", i, nil, "没有收到锁文件描述符|不是这个实例的锁文件"},
		{"3 号不是这个实例的锁文件", i, []*os.File{notLock, readyW, gateR}, "不是这个实例的锁文件"},
		{"3 号的设备号与 inode 对得上但不是普通文件", dirI, []*os.File{lockDir, readyW, gateR}, "不是这个实例的锁文件"},
		{"3 号是锁文件，但锁不在这个打开文件描述手里", i, []*os.File{otherDescription, readyW, gateR}, "锁不在收到的描述符手里"},
		{"没有 4 号", i, []*os.File{lock.f}, "没有收到管道描述符 4|描述符 4 不是管道"},
		{"4 号不是管道", i, []*os.File{lock.f, notLock, gateR}, "描述符 4 不是管道"},
		{"没有 5 号", i, []*os.File{lock.f, readyW}, "没有收到管道描述符 5|描述符 5 不是管道"},
		{"5 号不是管道", i, []*os.File{lock.f, readyW, notLock}, "描述符 5 不是管道"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 它该立刻拒绝并退出；万一接手了（缺陷），超时后让它走优雅停止，别把一个看护和它的子进程留在机器上。
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "supervise", "run", "--manifest", tc.inst.manifest)
			cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
			cmd.WaitDelay = 5 * time.Second
			cmd.Env = append(os.Environ(), helperEnv+"=1", EnvHandoff+"=from="+strconv.Itoa(os.Getpid()))
			cmd.ExtraFiles = tc.extra
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			err := cmd.Run()
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != 1 {
				t.Fatalf("应以错误退出（1）：%v\nstderr=%s", err, stderr.String())
			}
			text := stderr.String()
			matched := false
			for _, alt := range strings.Split(tc.want, "|") {
				matched = matched || strings.Contains(text, alt)
			}
			if !strings.Contains(text, "无法接手旧看护递过来的实例") || !matched {
				t.Fatalf("应拒绝并说出原因（%s）：%s", tc.want, text)
			}
		})
	}
	if held, _ := lockHeld(i.ref); !held {
		t.Error("被拒绝的接手不该动本测试持有的锁")
	}
}

// ---------- 判断分支：maybeRefresh / acceptCheck / afterUpdaterExit / awaitCheck ----------

type refreshRig struct {
	t      *testing.T
	i      *instance
	s      *supervisor
	prog   string
	marker string // 假新看护的命令行把一行 spawned 追加到这里
	checks atomic.Int32
	sigs   chan os.Signal
}

// newRefreshRig 造一个没在运行的看护对象：清单里的程序是带 # tag: 的文件，接力钩子是假的——自检读程序自报的版本，
// 「新看护」的命令行只记一笔 spawned 就退出（永远不会就绪，所以接力总是失败）：这里只关心判断，不关心接力成功之后的事。
func newRefreshRig(t *testing.T, tune func(*RefreshHooks)) *refreshRig {
	t.Helper()
	dir := t.TempDir()
	r := &refreshRig{t: t, prog: filepath.Join(dir, "prog"), marker: filepath.Join(dir, "spawned.txt"), sigs: make(chan os.Signal, 8)}
	r.upgrade("v1")
	i := &instance{dir: dir, manifest: filepath.Join(dir, "agent.manifest.json")}
	i.m = Manifest{Version: ManifestVersion, Name: NameAgent, Argv: []string{r.prog}, StateDir: filepath.Join(dir, "state")}
	i.ref = i.m.Ref()
	i.write(t)
	r.i = i
	lock, err := acquireLock(i.ref)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.release)
	r.s = bareSupervisor(t, i, time.Second)
	r.s.lock = lock
	r.s.manifestPath = i.manifest
	h := &RefreshHooks{
		Argv: func(Manifest, string) ([]string, bool) {
			return []string{"/bin/sh", "-c", fmt.Sprintf("echo spawned >> %s; exit 9", shellQuoteTest(r.marker))}, true
		},
		Check: func(_ context.Context, m Manifest) (string, error) {
			r.checks.Add(1)
			return testProgTag(m.Argv[0]), nil
		},
		CheckTimeout: 500 * time.Millisecond,
		ReadyTimeout: 2 * time.Second,
		MaxPerHour:   3,
	}
	if tune != nil {
		tune(h)
	}
	r.s.opt.Refresh = h
	r.s.opt.Version = "v1"
	r.s.token = r.s.programToken()
	return r
}

// upgrade 「升级」：写新文件再原子换名（新 inode），文件里自报的版本是 tag。
func (r *refreshRig) upgrade(tag string) {
	r.t.Helper()
	tmp := r.prog + ".new"
	if err := os.WriteFile(tmp, []byte("#!/bin/sh\n# tag: "+tag+"\nexec sleep 300\n"), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Rename(tmp, r.prog); err != nil {
		r.t.Fatal(err)
	}
}

func (r *refreshRig) spawned() int { return countLines(r.marker, "spawned") }

func (r *refreshRig) maybeRefresh() refreshOutcome {
	r.t.Helper()
	return r.s.maybeRefresh(context.Background(), r.sigs)
}

func TestMaybeRefreshIsNeverAttemptedByAProcessThatIsPidOne(t *testing.T) {
	// 容器里的 1 号进程一退出整个容器就没了，没法把职责交出去。
	restore := getpid
	t.Cleanup(func() { getpid = restore })
	r := newRefreshRig(t, nil)
	r.upgrade("v2")
	getpid = func() int { return 1 }
	if r.s.refreshEnabled() {
		t.Fatal("1 号进程不该启用接力")
	}
	if out := r.maybeRefresh(); out != refreshNone || r.checks.Load() != 0 || r.spawned() != 0 {
		t.Fatalf("1 号进程不检查、不接力：out=%v checks=%d spawned=%d", out, r.checks.Load(), r.spawned())
	}
	getpid = restore
	if !r.s.refreshEnabled() {
		t.Fatal("换回真实进程号应当启用（排除装置本身有问题）")
	}
}

func TestRefreshEnabledNeedsHooksAndAnAbsoluteProgramPath(t *testing.T) {
	r := newRefreshRig(t, nil)
	if !r.s.refreshEnabled() {
		t.Fatal("装置本身应当启用接力")
	}
	for name, mutate := range map[string]func(s *supervisor){
		"没给钩子":       func(s *supervisor) { s.opt.Refresh = nil },
		"没给命令行钩子":    func(s *supervisor) { s.opt.Refresh = &RefreshHooks{Check: s.opt.Refresh.Check} },
		"没给自检钩子":     func(s *supervisor) { s.opt.Refresh = &RefreshHooks{Argv: s.opt.Refresh.Argv} },
		"清单里程序是相对路径": func(s *supervisor) { s.m.Argv = []string{"relaymesh-agent"} },
		"清单没有命令行":    func(s *supervisor) { s.m.Argv = nil },
	} {
		rr := newRefreshRig(t, nil)
		mutate(rr.s)
		if rr.s.refreshEnabled() {
			t.Errorf("%s：不该启用接力", name)
		}
		if _, ok := rr.s.refreshArgv(); ok {
			t.Errorf("%s：也不该给出新看护的命令行", name)
		}
	}
}

func TestRefreshArgvRejectsAnEmptyCommandLine(t *testing.T) {
	r := newRefreshRig(t, func(h *RefreshHooks) {
		h.Argv = func(Manifest, string) ([]string, bool) { return nil, true } // 钩子说「可以」却给了空命令行
	})
	r.upgrade("v2")
	if _, ok := r.s.refreshArgv(); ok {
		t.Fatal("空命令行不能算可以接力")
	}
	if out := r.maybeRefresh(); out != refreshNone || r.checks.Load() != 0 {
		t.Fatalf("空命令行不该进入自检与接力（也不能 panic）：out=%v checks=%d", out, r.checks.Load())
	}
	if r.s.refreshCaps() || r.s.st.HasCap(CapRefresh) {
		t.Fatalf("没法接力的清单不该亮出 %s：%v", CapRefresh, r.s.st.Caps)
	}
	// 对照：钩子正常给出命令行时，能力亮出来。
	ok := newRefreshRig(t, nil)
	if !ok.s.refreshCaps() || !ok.s.st.HasCap(CapRefresh) {
		t.Fatalf("能接力的清单应亮出 %s：%v", CapRefresh, ok.s.st.Caps)
	}
}

func TestMaybeRefreshDoesNothingWhenTheProgramHasNotChangedOrAlreadyFailed(t *testing.T) {
	r := newRefreshRig(t, nil)
	if out := r.maybeRefresh(); out != refreshNone || r.checks.Load() != 0 {
		t.Fatalf("程序没换：out=%v checks=%d", out, r.checks.Load())
	}
	r.upgrade("v2")
	r.s.failedToken = r.s.programToken()
	if out := r.maybeRefresh(); out != refreshNone || r.checks.Load() != 0 {
		t.Fatalf("这个令牌已经失败过：不再试 out=%v checks=%d", out, r.checks.Load())
	}
	// 升级器在运行：重启点不属于接力。
	r2 := newRefreshRig(t, nil)
	r2.upgrade("v2")
	r2.s.upd = &updaterRun{}
	if out := r2.maybeRefresh(); out != refreshNone || r2.checks.Load() != 0 {
		t.Fatalf("升级器在运行：out=%v checks=%d", out, r2.checks.Load())
	}
}

func TestMaybeRefreshDoesNotReuseACandidateForAProgramThatChangedAgain(t *testing.T) {
	r := newRefreshRig(t, func(h *RefreshHooks) {
		h.Check = func(context.Context, Manifest) (string, error) { return "", errors.New("新程序没有通过自检") }
	})
	r.upgrade("v2")
	// 自检通过的候选是对更早那份程序做的：程序又换了一次，候选作废，必须对现在这份重新自检（这里自检会失败）。
	r.s.cand = &refreshCand{token: "token-of-an-earlier-program", tag: "v-earlier"}
	if out := r.maybeRefresh(); out != refreshNone {
		t.Fatalf("out=%v", out)
	}
	if r.spawned() != 0 {
		t.Fatal("不能拿过期的候选去接力：现在这份程序没有通过自检")
	}
	if r.s.failedToken == "" || r.s.failedToken != r.s.programToken() {
		t.Errorf("现在这份程序的自检失败，应记下它的令牌：%q", r.s.failedToken)
	}
}

func TestMaybeRefreshReusesTheCandidateThatPassedForTheSameProgram(t *testing.T) {
	r := newRefreshRig(t, nil)
	r.upgrade("v2")
	r.s.cand = &refreshCand{token: r.s.programToken(), tag: "v2"} // 升级器退出后自检已经通过（T1）
	if out := r.maybeRefresh(); out != refreshNone {              // 新看护演练进程立刻退出：接力失败，回到旧看护
		t.Fatalf("out=%v", out)
	}
	if r.checks.Load() != 0 {
		t.Errorf("同一份程序已经自检通过，重启点不该再检查一遍：%d 次", r.checks.Load())
	}
	if r.spawned() != 1 {
		t.Errorf("应直接去接力：拉起了 %d 次", r.spawned())
	}
}

func TestMaybeRefreshRemembersAFailedRelayAndDoesNotRetryTheSameProgram(t *testing.T) {
	r := newRefreshRig(t, nil)
	r.upgrade("v2")
	if out := r.maybeRefresh(); out != refreshNone {
		t.Fatalf("out=%v", out)
	}
	if r.spawned() != 1 || r.checks.Load() != 1 {
		t.Fatalf("应自检一次、拉起一次：checks=%d spawned=%d", r.checks.Load(), r.spawned())
	}
	tok := r.s.programToken()
	if r.s.failedToken != tok || r.s.cand != nil {
		t.Errorf("失败应记下令牌并清掉候选：failed=%q cand=%v", r.s.failedToken, r.s.cand)
	}
	st, _ := ReadState(r.i.ref)
	if !strings.Contains(st.LastHandoff, "接力失败（") || !strings.Contains(st.LastHandoff, "继续由旧看护运行") || st.LastHandoffAt.IsZero() {
		t.Errorf("状态文件应写明失败：%+v", st)
	}
	if len(st.Handoffs) != 1 {
		t.Errorf("先记账再动手：失败的尝试也要落盘 %d", len(st.Handoffs))
	}
	if out := r.maybeRefresh(); out != refreshNone || r.spawned() != 1 || r.checks.Load() != 1 {
		t.Fatalf("同一份程序不再尝试：out=%v spawned=%d checks=%d", out, r.spawned(), r.checks.Load())
	}
}

func TestRelayLoopGuardPausesAtTheLimitLogsOnceAndResumesAfterAnHour(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	r := newRefreshRig(t, func(h *RefreshHooks) { h.MaxPerHour = 1 })
	r.s.opt.Now = func() time.Time { return now }

	r.upgrade("v2")
	r.maybeRefresh()
	if r.spawned() != 1 {
		t.Fatalf("第一次应放行：%d", r.spawned())
	}
	for i, tag := range []string{"v3", "v4"} {
		r.upgrade(tag)
		if out := r.maybeRefresh(); out != refreshNone || r.spawned() != 1 {
			t.Fatalf("第 %d 次：一小时内已达上限，不该再拉起：out=%v spawned=%d", i+2, out, r.spawned())
		}
	}
	if n := strings.Count(r.i.logText(t), "暂停接力以防循环"); n != 1 {
		t.Errorf("暂停的提示只该说一次：%d 次", n)
	}
	st, _ := ReadState(r.i.ref)
	if !strings.Contains(st.LastHandoff, "暂停接力：近一小时内已经接力 1 次（上限 1 次）") {
		t.Errorf("状态里应写明暂停：%q", st.LastHandoff)
	}

	now = now.Add(61 * time.Minute) // 一小时过去：记录滑出窗口，可以再试
	if out := r.maybeRefresh(); out != refreshNone || r.spawned() != 2 {
		t.Fatalf("过了一小时应再次放行：out=%v spawned=%d", out, r.spawned())
	}
	// 放行过一次之后又触到上限：提示要能再说一次（放行时把「已经说过」的标记复位了）。
	r.upgrade("v5")
	if out := r.maybeRefresh(); out != refreshNone || r.spawned() != 2 {
		t.Fatalf("又触到上限，不该再拉起：out=%v spawned=%d", out, r.spawned())
	}
	if n := strings.Count(r.i.logText(t), "暂停接力以防循环"); n != 2 {
		t.Errorf("中间放行过一次，再次暂停时应再说一次：%d 次", n)
	}
}

func TestMaybeRefreshReportsAStopRequestAndLeavesAnUpdaterRequestAlone(t *testing.T) {
	r := newRefreshRig(t, func(h *RefreshHooks) {
		h.Check = func(ctx context.Context, _ Manifest) (string, error) { <-ctx.Done(); return "", ctx.Err() }
		h.CheckTimeout = 30 * time.Second
	})
	r.upgrade("v2")
	r.s.usr2 = true // 等待期间收到过升级器请求，但这次是停止：不去处理它（看护马上就退出）
	r.sigs <- syscall.SIGTERM
	if out := r.maybeRefresh(); out != refreshStop {
		t.Fatalf("自检期间收到 SIGTERM 应报停止：%v", out)
	}
	if !r.s.usr2 {
		t.Error("停止时不该去处理升级器请求")
	}
	if text := r.i.logText(t); strings.Contains(text, "升级器请求") {
		t.Errorf("停止时不该处理升级器请求:\n%s", text)
	}
}

func TestMaybeRefreshGivesUpWhenAnUpdateStartsWhileTheCheckIsRunning(t *testing.T) {
	var pending atomic.Bool
	r := newRefreshRig(t, func(h *RefreshHooks) {
		inner := h.Check
		h.Check = func(ctx context.Context, m Manifest) (string, error) {
			pending.Store(true) // 自检期间新的升级事务开始了：重启点已经不在，不能接力
			return inner(ctx, m)
		}
	})
	r.s.opt.Updater = &UpdaterHooks{Pending: func(string) bool { return pending.Load() }}
	r.upgrade("v2")
	if out := r.maybeRefresh(); out != refreshNone || r.spawned() != 0 || r.checks.Load() != 1 {
		t.Fatalf("自检期间升级事务开始了，不该接力：out=%v spawned=%d checks=%d", out, r.spawned(), r.checks.Load())
	}
}

func TestMaybeRefreshProcessesAnUpdaterRequestThatArrivedWhileItWasWaitingWhenNothingHandedOver(t *testing.T) {
	r := newRefreshRig(t, nil)
	r.upgrade("v2")
	r.s.usr2 = true
	if out := r.maybeRefresh(); out != refreshNone {
		t.Fatalf("out=%v", out)
	}
	if r.s.usr2 {
		t.Error("接力没有成功：收到过的升级器请求要照常处理，标记应清掉")
	}
	if text := r.i.logText(t); !strings.Contains(text, "收到升级器请求（SIGUSR2），但这个看护没有启用升级器通道") {
		t.Errorf("应当处理了那次请求:\n%s", text)
	}
}

func TestAcceptCheckDecidesWhetherANewProgramIsWorthARelay(t *testing.T) {
	t.Run("自检没通过：记下令牌，写进状态", func(t *testing.T) {
		r := newRefreshRig(t, nil)
		r.s.chk = make(chan refreshCheckResult, 1)
		ok := r.s.acceptCheck(refreshCheckResult{token: "tok-bad", tag: "v9", err: errors.New("新程序不认识看护接力协议")})
		if ok || r.s.failedToken != "tok-bad" || r.s.cand != nil || r.s.chk != nil {
			t.Fatalf("ok=%v failed=%q cand=%v chk=%v", ok, r.s.failedToken, r.s.cand, r.s.chk)
		}
		st, _ := ReadState(r.i.ref)
		if !strings.Contains(st.LastHandoff, "没有接力：新程序没有通过接力自检（新程序不认识看护接力协议）") {
			t.Errorf("状态：%q", st.LastHandoff)
		}
	})
	t.Run("版本标识与自己相同：不需要接力，记下新令牌免得反复检查", func(t *testing.T) {
		r := newRefreshRig(t, nil)
		ok := r.s.acceptCheck(refreshCheckResult{token: "tok-same", tag: "v1"})
		if ok || r.s.token != "tok-same" || r.s.cand != nil || r.s.failedToken != "" {
			t.Fatalf("ok=%v token=%q cand=%v failed=%q", ok, r.s.token, r.s.cand, r.s.failedToken)
		}
	})
	t.Run("版本标识不同：成为候选", func(t *testing.T) {
		r := newRefreshRig(t, nil)
		ok := r.s.acceptCheck(refreshCheckResult{token: "tok-new", tag: "v2"})
		if !ok || r.s.cand == nil || r.s.cand.token != "tok-new" || r.s.cand.tag != "v2" {
			t.Fatalf("ok=%v cand=%+v", ok, r.s.cand)
		}
		if r.s.token == "tok-new" {
			t.Error("还没接力成功，不能把自己的令牌改成新的")
		}
	})
	t.Run("自己的版本未记录而对方也没报版本：不能算「相同」", func(t *testing.T) {
		r := newRefreshRig(t, nil)
		r.s.opt.Version = ""
		if ok := r.s.acceptCheck(refreshCheckResult{token: "tok-new", tag: ""}); !ok {
			t.Fatal("两边都是空不等于版本相同：仍是候选")
		}
	})
}

func TestAfterUpdaterExitStartsACheckOnlyWhenTheUpgradeFinishedNormallyAndTheProgramChanged(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		prepare   func(r *refreshRig)
		wantCheck bool
	}{
		{"正常结束且程序换过", nil, func(r *refreshRig) { r.upgrade("v2") }, true},
		{"收尾等待超时也算正常结束", fmt.Errorf("wrapped: %w", exec.ErrWaitDelay), func(r *refreshRig) { r.upgrade("v2") }, true},
		{"异常结束", errors.New("exit status 1"), func(r *refreshRig) { r.upgrade("v2") }, false},
		{"程序没换", nil, func(r *refreshRig) {}, false},
		{"这份程序已经失败过", nil, func(r *refreshRig) { r.upgrade("v2"); r.s.failedToken = r.s.programToken() }, false},
		{"升级器又在跑了", nil, func(r *refreshRig) { r.upgrade("v2"); r.s.upd = &updaterRun{} }, false},
		{"没有启用接力", nil, func(r *refreshRig) { r.upgrade("v2"); r.s.opt.Refresh = nil }, false},
		{"清单不接力", nil, func(r *refreshRig) {
			r.upgrade("v2")
			r.s.opt.Refresh.Argv = func(Manifest, string) ([]string, bool) { return nil, false }
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRefreshRig(t, nil)
			tc.prepare(r)
			r.s.afterUpdaterExit(tc.err)
			if tc.wantCheck {
				if r.s.chk == nil {
					t.Fatal("应当在后台开始自检")
				}
				res := <-r.s.chk
				if res.err != nil || res.tag != "v2" || res.token != r.s.programToken() {
					t.Fatalf("自检结果不对：%+v", res)
				}
				return
			}
			time.Sleep(50 * time.Millisecond) // 自检在后台 goroutine 里：给它一点时间，确认确实没起
			if r.s.chk != nil || r.checks.Load() != 0 {
				t.Fatalf("不该开始自检：chk=%v checks=%d", r.s.chk != nil, r.checks.Load())
			}
		})
	}
	t.Run("已经有一次自检在跑：不再起第二次", func(t *testing.T) {
		r := newRefreshRig(t, nil)
		r.upgrade("v2")
		running := make(chan refreshCheckResult, 1)
		r.s.chk = running
		r.s.afterUpdaterExit(nil)
		time.Sleep(50 * time.Millisecond)
		if r.s.chk != running || r.checks.Load() != 0 {
			t.Fatalf("不该起第二次自检：checks=%d", r.checks.Load())
		}
	})
}

func TestChkDoneIsNeverReadyWithoutARunningCheck(t *testing.T) {
	r := newRefreshRig(t, nil)
	select {
	case <-r.s.chkDone():
		t.Fatal("没有自检在跑，通道不该就绪")
	case <-time.After(30 * time.Millisecond):
	}
	r.s.chk = make(chan refreshCheckResult, 1)
	r.s.chk <- refreshCheckResult{token: "x"}
	select {
	case res := <-r.s.chkDone():
		if res.token != "x" {
			t.Fatalf("%+v", res)
		}
	case <-time.After(time.Second):
		t.Fatal("有结果就该读到")
	}
}

func TestAwaitCheckStartsACheckAndReturnsItsResult(t *testing.T) {
	r := newRefreshRig(t, nil)
	r.upgrade("v2")
	tok := r.s.programToken()
	res, out := r.s.awaitCheck(context.Background(), r.sigs, tok)
	if out != refreshNone || res.err != nil || res.tag != "v2" || res.token != tok || r.checks.Load() != 1 {
		t.Fatalf("res=%+v out=%v checks=%d", res, out, r.checks.Load())
	}
}

func TestAwaitCheckDiscardsAResultThatBelongsToAnEarlierProgram(t *testing.T) {
	r := newRefreshRig(t, nil)
	r.upgrade("v3")
	tok := r.s.programToken()
	// 后台那次自检是对更早的程序做的（升级器退出后起的），程序又换了：它的结果作废，对现在这份重来。
	r.s.chk = make(chan refreshCheckResult, 1)
	r.s.chk <- refreshCheckResult{token: "token-of-an-earlier-program", tag: "v-earlier"}
	res, out := r.s.awaitCheck(context.Background(), r.sigs, tok)
	if out != refreshNone || res.tag != "v3" || res.token != tok || r.checks.Load() != 1 {
		t.Fatalf("应丢掉过期结果、对现在这份重新自检：res=%+v out=%v checks=%d", res, out, r.checks.Load())
	}
}

func TestAwaitCheckHasAHardLimitEvenWhenTheHookIgnoresItsContext(t *testing.T) {
	restore := handoffCheckSlack
	t.Cleanup(func() { handoffCheckSlack = restore })
	handoffCheckSlack = 50 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	r := newRefreshRig(t, func(h *RefreshHooks) {
		h.CheckTimeout = 100 * time.Millisecond
		h.Check = func(context.Context, Manifest) (string, error) { <-release; return "", nil } // 不理会 ctx 的钩子
	})
	r.upgrade("v2")
	tok := r.s.programToken()
	began := time.Now()
	res, out := r.s.awaitCheck(context.Background(), r.sigs, tok)
	if out != refreshNone || res.err == nil || !strings.Contains(res.err.Error(), "自检没有在时限内返回") || res.token != tok {
		t.Fatalf("钩子卡住应按「没通过」处理：res=%+v out=%v", res, out)
	}
	if took := time.Since(began); took < 140*time.Millisecond || took > 5*time.Second {
		t.Errorf("应在 CheckTimeout 加余量（约 150 毫秒）之后返回：%v", took)
	}
	if r.s.chk != nil {
		t.Error("超时之后不该再留着后台自检的通道")
	}
}

func TestAwaitCheckStopsOnATerminationSignalOrContextCancel(t *testing.T) {
	block := func(h *RefreshHooks) {
		h.Check = func(ctx context.Context, _ Manifest) (string, error) { <-ctx.Done(); return "", ctx.Err() }
		h.CheckTimeout = 30 * time.Second
	}
	t.Run("SIGTERM", func(t *testing.T) {
		r := newRefreshRig(t, block)
		r.upgrade("v2")
		r.sigs <- syscall.SIGTERM
		if _, out := r.s.awaitCheck(context.Background(), r.sigs, r.s.programToken()); out != refreshStop {
			t.Fatalf("out=%v", out)
		}
	})
	t.Run("SIGHUP 与 SIGUSR1 不打断", func(t *testing.T) {
		r := newRefreshRig(t, func(h *RefreshHooks) {
			h.Check = func(context.Context, Manifest) (string, error) { time.Sleep(200 * time.Millisecond); return "v2", nil }
		})
		r.upgrade("v2")
		r.sigs <- syscall.SIGHUP
		r.sigs <- syscall.SIGUSR1
		r.sigs <- syscall.SIGUSR2
		res, out := r.s.awaitCheck(context.Background(), r.sigs, r.s.programToken())
		if out != refreshNone || res.tag != "v2" || !r.s.usr2 {
			t.Fatalf("res=%+v out=%v usr2=%v", res, out, r.s.usr2)
		}
	})
	t.Run("ctx 取消", func(t *testing.T) {
		r := newRefreshRig(t, block)
		r.upgrade("v2")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, out := r.s.awaitCheck(ctx, r.sigs, r.s.programToken()); out != refreshStop {
			t.Fatalf("out=%v", out)
		}
	})
}

func TestFileTokenFollowsSymlinksAndNoticesAChangedModificationTime(t *testing.T) {
	dir := t.TempDir()
	real, link := filepath.Join(dir, "real"), filepath.Join(dir, "prog")
	if err := os.WriteFile(real, []byte("one"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("不能建符号链接：%v", err)
	}
	t0, err := fileToken(link)
	if err != nil {
		t.Fatal(err)
	}
	// 链接没动，链接指向的文件被原地改写（大小相同、只有修改时间不同）：令牌必须变（跟随链接，并且把修改时间算进去）。
	if err := os.WriteFile(real, []byte("two"), 0o755); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(real, later, later); err != nil {
		t.Fatal(err)
	}
	t1, _ := fileToken(link)
	if t1 == t0 {
		t.Fatal("链接指向的文件内容与修改时间变了，令牌应变")
	}
	// 只有修改时间变（大小、inode 都不变）。
	earlier := later.Add(-time.Hour)
	if err := os.Chtimes(real, earlier, earlier); err != nil {
		t.Fatal(err)
	}
	if t2, _ := fileToken(link); t2 == t1 {
		t.Fatal("只有修改时间变了，令牌也应变")
	}
	// 令牌里带路径：同一份内容放在不同路径是不同的令牌。
	if tr, _ := fileToken(real); tr == t1 {
		t.Error("路径不同令牌应不同")
	}
	// 原子换名替换成大小、修改时间都一样的新文件：只有 inode 不同，令牌也必须变（升级是写新文件再换名，inode 必变）。
	plain := filepath.Join(dir, "plain")
	fixed := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	for _, p := range []string{plain, plain + ".new"} {
		if err := os.WriteFile(p, []byte("one"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, fixed, fixed); err != nil {
			t.Fatal(err)
		}
	}
	p0, _ := fileToken(plain)
	if err := os.Rename(plain+".new", plain); err != nil {
		t.Fatal(err)
	}
	if p1, _ := fileToken(plain); p1 == p0 {
		t.Error("只有 inode 变了（大小与修改时间相同），令牌也应变")
	}
}

// ---------- supervise up / restart 与接力 ----------

func TestUpReportsTheSupervisorThatTookOverDuringTheRestart(t *testing.T) {
	// supervise up 在已有看护时请求它重启子进程；重启点上看护把自己换成了新程序：up 要报现在的看护进程号，不是重启之前读到的那个。
	r := newRelayRig(t, NameAgent, "v1 (rev a)")
	r.startOld(t, nil)
	waitChildAliveAs(t, r)
	oldPID := Check(r.ref).SupervisorPID
	r.writeProg(t, "v2 (rev b)", "")

	opts := helperOpts(t)
	res, pid, err := Up(r.manifest, false, opts)
	if err != nil {
		t.Fatalf("up 应成功：%v\n%s", err, r.logText(t))
	}
	if res != UpRestarted {
		t.Fatalf("已有看护应报重启：%v", res)
	}
	cur := Check(r.ref)
	if !cur.Running || cur.SupervisorPID == oldPID || pid != cur.SupervisorPID {
		t.Fatalf("up 报的看护进程号应是接力之后的新看护：报 %d，现在 %d，原来 %d", pid, cur.SupervisorPID, oldPID)
	}
}

func TestRestartDoesNotRetryAnErrorThatIsNotAMissingProcess(t *testing.T) {
	ref := Ref{Name: NameAgent, StateDir: t.TempDir()}
	lock, err := acquireLock(ref)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.release)
	self := os.Getpid()
	ticks, _ := procStart(self)
	if err := writeState(ref, State{SupervisorPID: self, SupervisorStart: ticks}); err != nil {
		t.Fatal(err)
	}
	var calls int
	orig := killFn
	killFn = func(int, syscall.Signal) error { calls++; return syscall.EPERM }
	t.Cleanup(func() { killFn = orig })
	err = Restart(ref)
	if err == nil || !errors.Is(err, syscall.EPERM) {
		t.Fatalf("没有权限应原样报错：%v", err)
	}
	if calls != 1 {
		t.Fatalf("只有「进程不存在」才值得重读状态再发，别的错误不重试：发了 %d 次", calls)
	}
}
