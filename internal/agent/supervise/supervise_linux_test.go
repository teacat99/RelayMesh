//go:build linux

package supervise

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// helperEnv 让测试二进制自己扮演 `relaymesh agent supervise run`：Start 用「<程序> supervise run --manifest <清单>」拉起看护，
// 这里的 TestMain 认出环境变量后直接跑 Run，不去跑测试。
const helperEnv = "RM_SUPERVISE_TEST_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		os.Exit(helperMain())
	}
	os.Exit(m.Run())
}

func helperMain() int {
	args := os.Args[1:]
	if len(args) != 4 || args[0] != "supervise" || args[1] != "run" || args[2] != "--manifest" {
		fmt.Fprintln(os.Stderr, "helper: 参数不对：", args)
		return 2
	}
	opts := fastOpts
	if os.Getenv(refreshTestEnv) == "1" {
		opts = relayTestOptions(args[3]) // 接力测试（handoff_linux_test.go）：带上接力钩子
	}
	if _, ok := os.LookupEnv(EnvHandoff); ok {
		relayNewBehavior() // 接力出来的新看护：按环境变量演练「起不来 / 崩了 / 迟迟不就绪」
	}
	if err := Run(context.Background(), args[3], opts); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// fastOpts 把所有等待缩到毫秒级，让「崩了重拉」「强杀」这些路径几百毫秒就能走完。
var fastOpts = Options{
	StopTimeout: 2 * time.Second,
	Backoff:     Backoff{Min: 20 * time.Millisecond, Max: 80 * time.Millisecond, Stable: time.Hour},
}

type instance struct {
	dir      string
	manifest string
	ref      Ref
	m        Manifest
}

// newInstance 在临时目录里放一份清单：子进程就是 /bin/sh -c <script>。
func newInstance(t *testing.T, script string) *instance {
	t.Helper()
	dir := t.TempDir()
	i := &instance{dir: dir, manifest: filepath.Join(dir, "agent.manifest.json")}
	i.m = Manifest{Version: ManifestVersion, Name: NameAgent, Argv: []string{"/bin/sh", "-c", script}, StateDir: filepath.Join(dir, "state")}
	i.ref = i.m.Ref()
	i.write(t)
	return i
}

func (i *instance) write(t *testing.T) {
	t.Helper()
	data, err := i.m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(i.manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (i *instance) setScript(t *testing.T, script string) {
	t.Helper()
	i.m.Argv = []string{"/bin/sh", "-c", script}
	i.write(t)
}

func (i *instance) path(name string) string { return filepath.Join(i.dir, name) }

func (i *instance) logText(t *testing.T) string {
	t.Helper()
	data, _ := os.ReadFile(i.ref.LogPath())
	return string(data)
}

func waitFor(t *testing.T, timeout time.Duration, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); ; time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待超时（%s）：%s", timeout, what)
		}
	}
}

func readInt(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return n
}

func countLines(path, want string) int {
	data, _ := os.ReadFile(path)
	n := 0
	for _, l := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(l) == want {
			n++
		}
	}
	return n
}

// startRun 在本进程里跑一个看护；返回的 stop 取消它并等它返回（可重复调用）。
func startRun(t *testing.T, i *instance, opt Options) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, i.manifest, opt) }()
	var once sync.Once
	var result error
	stop = func() error {
		once.Do(func() {
			cancel()
			select {
			case result = <-done:
			case <-time.After(20 * time.Second):
				t.Error("Run 没有在 20 秒内返回")
			}
		})
		return result
	}
	t.Cleanup(func() { _ = stop() })
	waitFor(t, 5*time.Second, "看护就绪", func() bool { return Check(i.ref).Running })
	return stop
}

func TestRunRestartsCrashingChildWithBackoff(t *testing.T) {
	i := newInstance(t, "echo boom >&2; exit 3")
	stop := startRun(t, i, fastOpts)
	waitFor(t, 5*time.Second, "子进程被重新拉起至少两次", func() bool {
		st, ok := ReadState(i.ref)
		return ok && st.Restarts >= 2
	})
	waitFor(t, 5*time.Second, "状态里记下上次退出", func() bool {
		st, _ := ReadState(i.ref)
		return strings.Contains(st.LastExit, "exit status 3")
	})
	log := i.logText(t)
	for _, want := range []string{"boom", "exit status 3", "后重新拉起", "已拉起 agent"} {
		if !strings.Contains(log, want) {
			t.Errorf("日志里应有 %q：\n%s", want, log)
		}
	}
	if err := stop(); err != nil {
		t.Fatalf("取消之后 Run 应返回 nil，实际：%v", err)
	}
	for _, p := range []string{i.ref.StatePath(), i.ref.ChildPath()} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("看护退出后应清掉 %s", filepath.Base(p))
		}
	}
	if held, _ := lockHeld(i.ref); held {
		t.Error("看护退出后锁应当释放")
	}
	if Check(i.ref).Running {
		t.Error("看护退出后不应还显示在运行")
	}
}

func TestRunStopTerminatesWholeProcessGroup(t *testing.T) {
	pidFile := scratchFile(t)
	i := newInstance(t, fmt.Sprintf("sleep 300 & echo $! > '%s'; wait", pidFile))
	stop := startRun(t, i, fastOpts)
	waitFor(t, 5*time.Second, "孙进程已经起来", func() bool { return readInt(pidFile) > 0 })
	grand := readInt(pidFile)
	if !pidAlive(grand) {
		t.Fatalf("孙进程 %d 应当活着", grand)
	}
	child := Check(i.ref).ChildPID
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "孙进程随整个进程组一起结束", func() bool { return !pidAlive(grand) })
	if pidAlive(child) {
		t.Errorf("子进程 %d 也应当结束", child)
	}
}

// scratchFile 给脚本往外写东西（孙进程的进程号、启动次数……）准备一个临时文件路径；和 newInstance 各用各的临时目录。
func scratchFile(t *testing.T) string { return filepath.Join(t.TempDir(), "scratch.txt") }

func TestRunEscalatesToKillWhenChildIgnoresTerm(t *testing.T) {
	ready := scratchFile(t)
	// trap '' TERM 之后 exec：被忽略的信号会被 exec 出来的 sleep 继承，只有 SIGKILL 能结束它。
	i := newInstance(t, fmt.Sprintf("trap '' TERM; echo $$ > '%s'; exec sleep 300", ready))
	opt := fastOpts
	opt.StopTimeout = 300 * time.Millisecond
	stop := startRun(t, i, opt)
	waitFor(t, 5*time.Second, "子进程忽略 TERM 的设置已经生效", func() bool { return readInt(ready) > 0 && Check(i.ref).ChildAlive })
	child := Check(i.ref).ChildPID
	began := time.Now()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("强杀应在 StopTimeout 之后很快完成，实际用了 %v", took)
	}
	if pidAlive(child) {
		t.Errorf("子进程 %d 应当已被强制结束", child)
	}
	if log := i.logText(t); !strings.Contains(log, "强制结束") {
		t.Errorf("日志里应记下强制结束：\n%s", log)
	}
}

func TestRunRestartRequestRereadsManifest(t *testing.T) {
	out := scratchFile(t)
	i := newInstance(t, fmt.Sprintf("echo v1 >> '%s'; exec sleep 300", out))
	startRun(t, i, fastOpts)
	waitFor(t, 5*time.Second, "第一份清单的子进程起来", func() bool { return countLines(out, "v1") == 1 && Check(i.ref).ChildAlive })
	old := Check(i.ref).ChildPID

	// 重新安装改了参数：清单换成 v2，请求重启后下一个子进程就按新清单拉起。
	i.setScript(t, fmt.Sprintf("echo v2 >> '%s'; exec sleep 300", out))
	if err := Restart(i.ref); err != nil {
		t.Fatal(err)
	}
	if !WaitChildChange(i.ref, old, 5*time.Second) {
		t.Fatalf("请求重启后应换成新的子进程：%s", Check(i.ref).Describe(time.Now()))
	}
	if countLines(out, "v2") != 1 {
		t.Fatalf("新子进程应按新清单（v2）拉起，输出：%q", mustRead(out))
	}
	waitFor(t, 3*time.Second, "旧子进程已经结束", func() bool { return !pidAlive(old) })
	if st, _ := ReadState(i.ref); st.Restarts != 1 {
		t.Errorf("应记一次重新拉起，实际 %d", st.Restarts)
	}
}

func mustRead(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}

func TestRunRestartRequestSkipsBackoff(t *testing.T) {
	out := scratchFile(t)
	i := newInstance(t, fmt.Sprintf("echo run >> '%s'; exit 1", out))
	opt := fastOpts
	opt.Backoff = Backoff{Min: time.Minute, Max: time.Minute, Stable: time.Hour} // 退避很长：不请求重启的话 1 分钟内不会再拉起
	startRun(t, i, opt)
	waitFor(t, 5*time.Second, "第一次拉起并进入退避", func() bool {
		st, _ := ReadState(i.ref)
		return countLines(out, "run") == 1 && !st.RetryAt.IsZero()
	})
	if err := Restart(i.ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "请求重启后不等退避马上再拉起一次", func() bool { return countLines(out, "run") >= 2 })
}

func TestRunRefusesSecondInstance(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	startRun(t, i, fastOpts)
	err := Run(context.Background(), i.manifest, fastOpts)
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("同一个状态目录里第二个看护应返回 ErrAlreadyRunning，实际：%v", err)
	}
	if !Check(i.ref).Running {
		t.Error("被拒绝的第二个看护不该影响第一个")
	}
}

func TestRunReportsLaunchFailure(t *testing.T) {
	i := newInstance(t, "true")
	i.m.Argv = []string{filepath.Join(i.dir, "no-such-agent")}
	i.write(t)
	startRun(t, i, fastOpts)
	waitFor(t, 5*time.Second, "记下拉不起来的原因并继续重试", func() bool {
		st, _ := ReadState(i.ref)
		return st.LastError != "" && st.Restarts >= 1
	})
	s := Check(i.ref)
	if !s.Running || s.ChildAlive {
		t.Fatalf("看护应在运行、子进程不在：%+v", s)
	}
	if desc := s.Describe(time.Now()); !strings.Contains(desc, "拉起失败") {
		t.Errorf("描述里应写明拉起失败：%s", desc)
	}
	if log := i.logText(t); !strings.Contains(log, "拉起失败") {
		t.Errorf("日志里应记下拉起失败：\n%s", log)
	}
}

func TestRunKeepsPreviousManifestWhenReloadFails(t *testing.T) {
	out := scratchFile(t)
	i := newInstance(t, fmt.Sprintf("echo up >> '%s'; exec sleep 300", out))
	startRun(t, i, fastOpts)
	waitFor(t, 5*time.Second, "子进程起来", func() bool { return countLines(out, "up") == 1 && Check(i.ref).ChildAlive })
	old := Check(i.ref).ChildPID
	if err := os.WriteFile(i.manifest, []byte("{坏掉的清单"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Restart(i.ref); err != nil {
		t.Fatal(err)
	}
	if !WaitChildChange(i.ref, old, 5*time.Second) {
		t.Fatal("清单读不了时应沿用上一份继续拉起，而不是放弃")
	}
	if countLines(out, "up") != 2 {
		t.Errorf("应按上一份清单再拉起一次：%q", mustRead(out))
	}
	if log := i.logText(t); !strings.Contains(log, "沿用上一份") {
		t.Errorf("日志里应记下沿用上一份清单：\n%s", log)
	}
}

func TestRunIgnoresRenamedServiceInManifest(t *testing.T) {
	out := scratchFile(t)
	i := newInstance(t, fmt.Sprintf("echo up >> '%s'; exec sleep 300", out))
	startRun(t, i, fastOpts)
	waitFor(t, 5*time.Second, "子进程起来", func() bool { return Check(i.ref).ChildAlive })
	old := Check(i.ref).ChildPID
	i.m.Name = NameHolder // 清单被改成别的服务名：看护的锁与状态文件是按原来的名字建的，不能中途换
	i.write(t)
	if err := Restart(i.ref); err != nil {
		t.Fatal(err)
	}
	if !WaitChildChange(i.ref, old, 5*time.Second) {
		t.Fatal("换了服务名也应按原来的名字继续看护")
	}
	if !Check(i.ref).Running {
		t.Error("原来名字下的状态应继续有效")
	}
	if log := i.logText(t); !strings.Contains(log, "服务名或状态目录变了") {
		t.Errorf("日志里应记下清单的服务名变了：\n%s", log)
	}
}

func TestRunRejectsBadManifestAndMissingFile(t *testing.T) {
	dir := t.TempDir()
	if err := Run(context.Background(), filepath.Join(dir, "missing.json"), fastOpts); !os.IsNotExist(err) {
		t.Errorf("清单不存在应返回 not-exist 错误：%v", err)
	}
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bad, []byte(`{"version":1,"name":"agent","argv":["x"],"state_dir":"/tmp/x"}`), 0o600)
	if err := Run(context.Background(), bad, fastOpts); err == nil || !strings.Contains(err.Error(), "绝对路径") {
		t.Errorf("清单不合法应拒绝启动：%v", err)
	}
	// 状态目录建不了（父路径是文件）：错误里要说清楚是日志打不开，且不能留下锁。
	file := filepath.Join(dir, "notadir")
	_ = os.WriteFile(file, []byte("x"), 0o600)
	m := Manifest{Version: ManifestVersion, Name: NameAgent, Argv: []string{"/bin/true"}, StateDir: filepath.Join(file, "state")}
	data, _ := m.Marshal()
	path := filepath.Join(dir, "m.json")
	_ = os.WriteFile(path, data, 0o600)
	if err := Run(context.Background(), path, fastOpts); err == nil {
		t.Error("状态目录建不了应返回错误")
	}
}

func TestReapsOrphanFromPreviousSupervisor(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	if err := os.MkdirAll(i.ref.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	orphan := exec.Command("sleep", "300")
	orphan.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := orphan.Start(); err != nil {
		t.Skipf("无法启动 sleep：%v", err)
	}
	go func() { _ = orphan.Wait() }() // 被杀之后及时收尸
	t.Cleanup(func() { _ = orphan.Process.Kill() })
	ticks, ok := procStart(orphan.Process.Pid)
	if !ok {
		t.Skip("读不到启动时刻")
	}
	// 上一个看护被 kill -9 了：它的子进程记录还在，进程也还在。
	if err := writeChild(i.ref, childRecord{PID: orphan.Process.Pid, Start: ticks, Argv0: "sleep"}); err != nil {
		t.Fatal(err)
	}
	startRun(t, i, fastOpts)
	waitFor(t, 5*time.Second, "孤儿子进程被结束", func() bool { return !pidAlive(orphan.Process.Pid) })
	if log := i.logText(t); !strings.Contains(log, "孤儿") {
		t.Errorf("日志里应记下清掉了孤儿：\n%s", log)
	}
}

func TestDoesNotKillUnrelatedProcessThatReusedThePid(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	if err := os.MkdirAll(i.ref.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bystander := exec.Command("sleep", "300")
	bystander.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := bystander.Start(); err != nil {
		t.Skipf("无法启动 sleep：%v", err)
	}
	go func() { _ = bystander.Wait() }()
	t.Cleanup(func() { _ = bystander.Process.Kill() })
	ticks, ok := procStart(bystander.Process.Pid)
	if !ok {
		t.Skip("读不到启动时刻")
	}
	// 记录里的进程号恰好被别的进程占了（启动时刻对不上）：绝不能杀它。
	if err := writeChild(i.ref, childRecord{PID: bystander.Process.Pid, Start: ticks + 1, Argv0: "sleep"}); err != nil {
		t.Fatal(err)
	}
	startRun(t, i, fastOpts)
	waitFor(t, 5*time.Second, "新子进程起来", func() bool { return Check(i.ref).ChildAlive })
	if !pidAlive(bystander.Process.Pid) {
		t.Fatal("启动时刻对不上的进程不该被当成孤儿杀掉")
	}
	if log := i.logText(t); strings.Contains(log, "孤儿") {
		t.Errorf("不该记成清掉了孤儿：\n%s", log)
	}
	if rec, ok := readChild(i.ref); !ok || rec.PID == bystander.Process.Pid {
		t.Errorf("子进程记录应已换成新的子进程：%+v %v", rec, ok)
	}
}

func TestCheckIgnoresStaleStateWithoutLock(t *testing.T) {
	ref := Ref{Name: NameAgent, StateDir: t.TempDir()}
	ticks, _ := procStart(os.Getpid())
	// 看护被 kill -9 之后状态文件会过期：就算里面的进程号恰好还活着（这里用本进程冒充），没有锁也要当作没在运行。
	if err := writeState(ref, State{SupervisorPID: os.Getpid(), SupervisorStart: ticks, ChildPID: os.Getpid(), ChildStart: ticks}); err != nil {
		t.Fatal(err)
	}
	if s := Check(ref); s.Running || s.Starting {
		t.Fatalf("没有锁时状态文件不可信：%+v", s)
	}
}

func TestCheckStartingThenRunning(t *testing.T) {
	ref := Ref{Name: NameAgent, StateDir: t.TempDir()}
	lock, err := acquireLock(ref) // 冒充一个刚起来、还没写状态的看护
	if err != nil {
		t.Fatal(err)
	}
	defer lock.release()
	if s := Check(ref); !s.Starting || s.Running {
		t.Fatalf("锁被持有而状态文件还没写：应是「正在启动」：%+v", s)
	}
	// 上一个看护留下的旧状态文件（进程号已不存在）不能让它显得在运行。
	if err := writeState(ref, State{SupervisorPID: 1 << 30, SupervisorStart: 5}); err != nil {
		t.Fatal(err)
	}
	if s := Check(ref); !s.Starting || s.Running {
		t.Fatalf("旧状态文件里的进程已不存在：仍是「正在启动」：%+v", s)
	}
	ticks, _ := procStart(os.Getpid())
	if err := writeState(ref, State{SupervisorPID: os.Getpid(), SupervisorStart: ticks}); err != nil {
		t.Fatal(err)
	}
	s := Check(ref)
	if !s.Running || s.Starting || s.ChildAlive {
		t.Fatalf("状态文件核对得上：应是「在运行、子进程不在」：%+v", s)
	}
	// 启动时刻对不上（进程号被回收）也不能信。
	if err := writeState(ref, State{SupervisorPID: os.Getpid(), SupervisorStart: ticks + 1}); err != nil {
		t.Fatal(err)
	}
	if s := Check(ref); s.Running {
		t.Fatalf("启动时刻对不上的状态不可信：%+v", s)
	}
}

func TestControlOnIdleInstance(t *testing.T) {
	ref := Ref{Name: NameAgent, StateDir: t.TempDir()}
	if err := Restart(ref); !errors.Is(err, ErrNotRunning) {
		t.Errorf("Restart 没有看护时应返回 ErrNotRunning：%v", err)
	}
	if err := Stop(ref, time.Second); !errors.Is(err, ErrNotRunning) {
		t.Errorf("Stop 没有看护时应返回 ErrNotRunning：%v", err)
	}
	if WaitChildChange(ref, 0, 150*time.Millisecond) {
		t.Error("没有看护时不可能等到新的子进程")
	}
	if held, err := lockHeld(ref); held || err != nil {
		t.Errorf("没有锁文件时应是「没人持有」：%v %v", held, err)
	}
}

func TestStartRejectsBadInputs(t *testing.T) {
	dir := t.TempDir()
	if _, err := Start(filepath.Join(dir, "missing.json"), StartOptions{Exe: "/bin/true"}); !os.IsNotExist(err) {
		t.Errorf("清单不存在：%v", err)
	}
	i := newInstance(t, "exec sleep 300")
	if _, err := Start(i.manifest, StartOptions{Exe: filepath.Join(dir, "no-such-exe")}); err == nil || !strings.Contains(err.Error(), "无法启动看护") {
		t.Errorf("程序不存在：%v", err)
	}
	// 看护一启动就退出：把它写在 stderr 里的报错带回来，而不是干等到超时。
	_, err := Start(i.manifest, StartOptions{Exe: "/bin/sh", Args: []string{"-c", "echo oops-from-supervisor >&2; exit 4", "--"}})
	if err == nil || !strings.Contains(err.Error(), "立刻退出") || !strings.Contains(err.Error(), "oops-from-supervisor") {
		t.Errorf("看护启动即退出应带回它的报错：%v", err)
	}
	// 迟迟不就绪：超时报错，并且请那个没就绪的看护退出，不留在后台。
	began := time.Now()
	_, err = Start(i.manifest, StartOptions{Exe: "/bin/sh", Args: []string{"-c", "exec sleep 30", "--"}, Wait: 300 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "没有就绪") {
		t.Errorf("不就绪应超时报错：%v", err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("超时应按 Wait 返回，实际用了 %v", took)
	}
}

// helperOpts 是用测试二进制扮演看护时的 StartOptions。
func helperOpts(t *testing.T) StartOptions {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(helperEnv, "1") // 之后拉起的进程（看护、它的子进程）继承；本进程的 TestMain 早已跑过，不受影响
	return StartOptions{Exe: exe, Wait: 10 * time.Second, Settle: 100 * time.Millisecond}
}

func TestStartUpStopLifecycle(t *testing.T) {
	out := scratchFile(t)
	i := newInstance(t, fmt.Sprintf("echo started >> '%s'; exec sleep 300", out))
	so := helperOpts(t)
	t.Cleanup(func() { _ = Stop(i.ref, 5*time.Second) })

	pid, err := Start(i.manifest, so)
	if err != nil {
		t.Fatal(err)
	}
	s := Check(i.ref)
	if !s.Running || s.SupervisorPID != pid {
		t.Fatalf("Start 返回时看护应已就绪：pid=%d %+v", pid, s)
	}
	waitFor(t, 5*time.Second, "子进程起来", func() bool { return Check(i.ref).ChildAlive })
	if _, err := Start(i.manifest, so); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("已经在运行时再 Start 应返回 ErrAlreadyRunning：%v", err)
	}

	// 开机 / 登录自启：已经在运行就原样保留，不去打断。
	child := Check(i.ref).ChildPID
	if res, p, err := Up(i.manifest, true, so); err != nil || res != UpKept || p != pid {
		t.Fatalf("keep 时应原样保留：%v %d %v", res, p, err)
	}
	if Check(i.ref).ChildPID != child {
		t.Error("keep 不该换掉子进程")
	}

	// 重新安装 / 升级：请求看护重启子进程，新的清单生效。
	if res, p, err := Up(i.manifest, false, so); err != nil || res != UpRestarted || p != pid {
		t.Fatalf("非 keep 时应请求重启：%v %d %v", res, p, err)
	}
	if now := Check(i.ref).ChildPID; now == child || now == 0 {
		t.Errorf("重启之后应是新的子进程：%d → %d", child, now)
	}
	// 子进程号在 exec 之后就能从状态里读到，脚本写启动记录要晚一点；先等记录攒够，再断言「恰好两次」。
	waitFor(t, 5*time.Second, "子进程写下第二条启动记录", func() bool { return countLines(out, "started") >= 2 })
	if countLines(out, "started") != 2 {
		t.Errorf("子进程应被拉起了两次：%q", mustRead(out))
	}

	// 关掉终端会给看护发 SIGHUP：它是后台服务，必须无视。
	if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if s := Check(i.ref); !s.Running || !s.ChildAlive || s.ChildPID == 0 {
		t.Fatalf("SIGHUP 之后看护与子进程应照常运行：%+v", s)
	}

	final := Check(i.ref).ChildPID
	if err := Stop(i.ref, 0); err != nil {
		t.Fatal(err)
	}
	if Check(i.ref).Running {
		t.Error("Stop 之后不该还在运行")
	}
	waitFor(t, 3*time.Second, "子进程随看护一起结束", func() bool { return !pidAlive(final) })
	waitFor(t, 3*time.Second, "看护进程已退出", func() bool { return !pidAlive(pid) })
	if err := Stop(i.ref, 0); !errors.Is(err, ErrNotRunning) {
		t.Errorf("已经停了再 Stop 应返回 ErrNotRunning：%v", err)
	}

	// 停了之后 Up 会重新启动。
	if res, _, err := Up(i.manifest, false, so); err != nil || res != UpStarted {
		t.Fatalf("没在运行时 Up 应启动：%v %v", res, err)
	}
	waitFor(t, 5*time.Second, "子进程写下第三条启动记录", func() bool { return countLines(out, "started") >= 3 })
	if countLines(out, "started") != 3 {
		t.Errorf("子进程应被拉起了三次：%q", mustRead(out))
	}
}

func TestUpReportsChildThatCannotStart(t *testing.T) {
	i := newInstance(t, "true")
	i.m.Argv = []string{filepath.Join(i.dir, "no-such-agent")}
	i.write(t)
	so := helperOpts(t)
	t.Cleanup(func() { _ = Stop(i.ref, 5*time.Second) })
	began := time.Now()
	_, _, err := Up(i.manifest, false, so)
	if err == nil || !strings.Contains(err.Error(), "没有起来") {
		t.Fatalf("子进程拉不起来应报错：%v", err)
	}
	if took := time.Since(began); took > 4*time.Second {
		t.Errorf("已经确定拉不起来就不该干等 5 秒，实际用了 %v", took)
	}
}

func TestUpReportsChildThatCrashesRightAway(t *testing.T) {
	// 起来就退出（比如参数不对）：看护会一直重试，「起来过一次」不算成功，必须观察一小会儿才算。
	i := newInstance(t, "sleep 0.3; echo bad flag >&2; exit 2")
	so := helperOpts(t)
	so.Settle = time.Second
	t.Cleanup(func() { _ = Stop(i.ref, 5*time.Second) })
	_, _, err := Up(i.manifest, false, so)
	if err == nil || !strings.Contains(err.Error(), "很快又退出") {
		t.Fatalf("起来就崩应报错：%v", err)
	}
}

func TestStopEscalatesWhenSupervisorIgnoresTerm(t *testing.T) {
	// 看护不响应 SIGTERM（这里用一个假的「看护」：忽略 TERM 的 sleep，并伪造锁与状态），Stop 超时后要强杀，绝不留下「假运行」。
	ref := Ref{Name: NameAgent, StateDir: t.TempDir()}
	fake := exec.Command("/bin/sh", "-c", "trap '' TERM; exec sleep 300")
	fake.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := fake.Start(); err != nil {
		t.Skipf("无法启动假看护：%v", err)
	}
	go func() { _ = fake.Wait() }()
	t.Cleanup(func() { _ = fake.Process.Kill() })
	// 等 exec 完成、TERM 被忽略的设置生效，再伪造状态。
	waitFor(t, 3*time.Second, "假看护进入 sleep", func() bool {
		data, _ := os.ReadFile("/proc/" + strconv.Itoa(fake.Process.Pid) + "/comm")
		return strings.TrimSpace(string(data)) == "sleep"
	})
	ticks, ok := procStart(fake.Process.Pid)
	if !ok {
		t.Skip("读不到启动时刻")
	}
	lock, err := acquireLock(ref)
	if err != nil {
		t.Fatal(err)
	}
	// 锁由「本进程」持有（冒充假看护持有）：Stop 强杀假看护之后锁并不会释放，所以这里模拟的是「强杀之后锁释放」。
	if err := writeState(ref, State{SupervisorPID: fake.Process.Pid, SupervisorStart: ticks}); err != nil {
		t.Fatal(err)
	}
	go func() {
		// 假看护一被强杀（进程消失），就把锁放掉，等价于真看护死亡时内核释放 flock。
		for pidAlive(fake.Process.Pid) {
			time.Sleep(20 * time.Millisecond)
		}
		lock.release()
	}()
	began := time.Now()
	if err := Stop(ref, 400*time.Millisecond); err != nil {
		t.Fatalf("超时后强杀应成功：%v", err)
	}
	if pidAlive(fake.Process.Pid) {
		t.Fatal("假看护应已被强杀")
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("强杀太慢：%v", took)
	}
}
