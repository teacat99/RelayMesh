//go:build linux

package supervise

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// 看护接力（#359 第二期 A2）的真实进程测试：旧看护在本测试进程里跑（Run 的 goroutine），新看护是测试二进制自己重新执行出来的真进程
// （helperMain 认出 EnvHandoff 之后走接力路径），锁、管道、信号、进程组、/proc 都是真的。
// 「程序」是一个带 `# tag: <版本标识>` 的 shell 脚本：升级 = 写一个新文件再原子换名；假的自检从程序文件里读它自报的版本，
// 与真实情形一样（程序自己报版本）。

const (
	refreshTestEnv = "RM_SUPERVISE_TEST_REFRESH"  // "1"：helper 进程（看护）带上接力钩子
	newBehaviorEnv = "RM_SUPERVISE_TEST_NEW"      // 接力出来的新看护的演练：crash / hang / slow
	readyMsEnv     = "RM_SUPERVISE_TEST_READY_MS" // helper 进程里等新看护就绪的上限（毫秒）
	maxPerHourEnv  = "RM_SUPERVISE_TEST_MAXPH"    // helper 进程里每小时最多接力几次
)

// testProgTag 读程序脚本里「# tag: X」那一行。
func testProgTag(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(l, "# tag: "); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// fakeRefreshCheck 是假的接力自检：程序文件里有 #nohandoff 表示「不认识接力协议」，#hangcheck 表示自检卡住，其余返回它自报的版本。
func fakeRefreshCheck(ctx context.Context, m Manifest) (string, error) {
	data, err := os.ReadFile(m.Argv[0])
	if err != nil {
		return "", err
	}
	text := string(data)
	switch {
	case strings.Contains(text, "#nohandoff"):
		return "", errors.New("新程序不认识看护接力协议")
	case strings.Contains(text, "#hangcheck"):
		<-ctx.Done()
		return "", ctx.Err()
	}
	return testProgTag(m.Argv[0]), nil
}

// relayTestOptions 是接力测试里看护的运行参数：版本取自清单里程序文件自报的那一行，接力钩子用测试二进制自己当「新程序」。
func relayTestOptions(manifestPath string) Options {
	o := fastOpts
	if m, err := ReadManifest(manifestPath); err == nil && len(m.Argv) > 0 {
		o.Version = testProgTag(m.Argv[0])
	}
	exe, _ := os.Executable()
	ready := 2 * time.Second
	if v, _ := strconv.Atoi(os.Getenv(readyMsEnv)); v > 0 {
		ready = time.Duration(v) * time.Millisecond
	}
	maxPerHour := 3
	if v, _ := strconv.Atoi(os.Getenv(maxPerHourEnv)); v > 0 {
		maxPerHour = v
	}
	o.Refresh = &RefreshHooks{
		Argv: func(m Manifest, path string) ([]string, bool) {
			return []string{exe, "supervise", "run", "--manifest", path}, true
		},
		Check:        fakeRefreshCheck,
		CheckTimeout: 400 * time.Millisecond,
		ReadyTimeout: ready,
		MaxPerHour:   maxPerHour,
	}
	return o
}

// relayNewBehavior 让接力出来的新看护按环境变量演练失败：一启动就崩 / 一直不就绪 / 慢一点才就绪。
func relayNewBehavior() {
	switch os.Getenv(newBehaviorEnv) {
	case "crash":
		fmt.Fprintln(os.Stderr, "helper: 演练：新看护一启动就崩")
		os.Exit(3)
	case "hang":
		time.Sleep(time.Hour)
	case "slow":
		time.Sleep(300 * time.Millisecond)
	}
}

type relayRig struct {
	*instance
	prog string // 清单里的程序（带 # tag: 的 shell 脚本）
	out  string // 程序每次被拉起追加一行 started
	exe  string
}

func newRelayRig(t *testing.T, name, tag string) *relayRig {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(helperEnv, "1") // 旧看护拉起的新看护（以及它的子进程）继承
	t.Setenv(refreshTestEnv, "1")
	dir := t.TempDir()
	r := &relayRig{exe: exe, prog: filepath.Join(dir, "prog.sh"), out: filepath.Join(dir, "started.txt")}
	r.instance = &instance{dir: dir, manifest: filepath.Join(dir, name+".manifest.json")}
	r.writeProg(t, tag, "")
	r.m = Manifest{Version: ManifestVersion, Name: name, Argv: []string{r.prog}, StateDir: filepath.Join(dir, "state")}
	r.ref = r.m.Ref()
	r.write(t)
	t.Cleanup(r.cleanup)
	return r
}

// writeProg 「升级」：写一个新文件再原子换名（新 inode），extra 是额外的注释行（演练用的标记）。
func (r *relayRig) writeProg(t *testing.T, tag, extra string) {
	t.Helper()
	body := fmt.Sprintf("#!/bin/sh\n# tag: %s\n%s\necho started >> '%s'\nexec sleep 300\n", tag, extra, r.out)
	tmp := r.prog + ".new"
	if err := os.WriteFile(tmp, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, r.prog); err != nil {
		t.Fatal(err)
	}
}

func (r *relayRig) started() int { return countLines(r.out, "started") }

// waitStarted 等程序的启动记录攒够 n 条再往下数：状态文件里的子进程号在 exec 之后就有了，
// 而脚本写启动记录要晚一点——机器忙的时候中间能隔上几十毫秒，状态一出现就数会数少（全量测试里出现过一次）：
// 新子进程的记录还没写；或者旧子进程还没来得及写就被重启，那一条就永远没有了，所以旧子进程起来之后也要先等一条。
// 数「够了」之后断言「恰好 n 条」，多拉起一次仍然会被抓到。
func (r *relayRig) waitStarted(t *testing.T, n int) {
	t.Helper()
	waitFor(t, 5*time.Second, fmt.Sprintf("程序的启动记录攒够 %d 条", n), func() bool { return r.started() >= n })
}

func (r *relayRig) logCount(t *testing.T, sub string) int {
	t.Helper()
	return strings.Count(r.logText(t), sub)
}

// cleanup 收拾接力之后留下的新看护与它的子进程。看护若还是本进程里的 Run，绝不能用 Stop：向自己发 SIGTERM 会连测试一起带走。
func (r *relayRig) cleanup() {
	if st := Check(r.ref); st.Running && st.SupervisorPID != os.Getpid() {
		_ = Stop(r.ref, 5*time.Second)
	}
	if rec, ok := readChild(r.ref); ok && sameProcess(rec.PID, rec.Start) {
		_ = syscall.Kill(-rec.PID, syscall.SIGKILL)
		_ = syscall.Kill(rec.PID, syscall.SIGKILL)
	}
}

var spawnedRE = regexp.MustCompile(`已拉起新看护（pid (\d+)）`)

// spawnedPIDs 从看护日志里取旧看护拉起过的新看护进程号。
func (r *relayRig) spawnedPIDs(t *testing.T) []int {
	t.Helper()
	var pids []int
	for _, m := range spawnedRE.FindAllStringSubmatch(r.logText(t), -1) {
		n, _ := strconv.Atoi(m[1])
		pids = append(pids, n)
	}
	return pids
}

// oldRun 是在本进程里跑的旧看护。
type oldRun struct {
	cancel   context.CancelFunc
	finished chan struct{}
	err      error
}

func (r *relayRig) startOld(t *testing.T, tune func(*Options)) *oldRun {
	t.Helper()
	o := relayTestOptions(r.manifest)
	if tune != nil {
		tune(&o)
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &oldRun{cancel: cancel, finished: make(chan struct{})}
	go func() {
		run.err = Run(ctx, r.manifest, o)
		close(run.finished)
	}()
	t.Cleanup(func() { _ = run.stop(t) })
	waitFor(t, 5*time.Second, "旧看护就绪", func() bool { return Check(r.ref).Running })
	return run
}

// stop 取消 ctx 并等 Run 返回（可重复调用）。
func (o *oldRun) stop(t *testing.T) error {
	o.cancel()
	select {
	case <-o.finished:
	case <-time.After(20 * time.Second):
		t.Error("Run 没有在 20 秒内返回")
	}
	return o.err
}

// waitReturn 等 Run 自己返回（不取消它）：接力成功时旧看护交出职责后自己退出。
func (o *oldRun) waitReturn(t *testing.T, d time.Duration) error {
	t.Helper()
	select {
	case <-o.finished:
	case <-time.After(d):
		t.Fatalf("Run 没有在 %s 内返回", d)
	}
	return o.err
}

func waitChildAliveAs(t *testing.T, r *relayRig) int {
	t.Helper()
	waitFor(t, 5*time.Second, "子进程起来", func() bool { return Check(r.ref).ChildAlive })
	return Check(r.ref).ChildPID
}

// waitRelayed 等看护换成别的进程，并且它已经拉起了新的子进程。
func waitRelayed(t *testing.T, r *relayRig, oldPID, oldChild int) Status {
	t.Helper()
	waitFor(t, 15*time.Second, "新看护接手并拉起子进程", func() bool {
		st := Check(r.ref)
		return st.Running && st.SupervisorPID != oldPID && st.ChildAlive && st.ChildPID != oldChild
	})
	return Check(r.ref)
}

// lockProbe 在接力期间不停地探测锁：从头到尾都应该是被持有的，任何一次探测到「没人持有」都说明锁出现了空档。
type lockProbe struct {
	stopCh  chan struct{}
	doneCh  chan struct{}
	samples atomic.Int64
	gaps    atomic.Int64
}

func startLockProbe(ref Ref) *lockProbe {
	p := &lockProbe{stopCh: make(chan struct{}), doneCh: make(chan struct{})}
	go func() {
		defer close(p.doneCh)
		for {
			select {
			case <-p.stopCh:
				return
			default:
			}
			// 不睡眠，连续探测：一次探测只有几十微秒，接力前后的窗口里能攒下上千个样本。
			if held, err := lockHeld(ref); err == nil {
				p.samples.Add(1)
				if !held {
					p.gaps.Add(1)
				}
			}
		}
	}()
	return p
}

func (p *lockProbe) stop(t *testing.T) {
	t.Helper()
	close(p.stopCh)
	<-p.doneCh
	t.Logf("接力期间探测锁 %d 次，空档 %d 次", p.samples.Load(), p.gaps.Load())
	if g := p.gaps.Load(); g > 0 {
		t.Errorf("接力期间锁出现了 %d 次空档（共探测 %d 次）", g, p.samples.Load())
	}
	if n := p.samples.Load(); n < 200 {
		t.Errorf("接力期间只探测了 %d 次，样本太少，结论不可信", n)
	}
}

// holdsLockFD 报告进程有没有打开着这个实例的锁文件。
func holdsLockFD(pid int, ref Ref) bool {
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if link, err := os.Readlink(filepath.Join(dir, e.Name())); err == nil && link == ref.LockPath() {
			return true
		}
	}
	return false
}

func TestRelayHandsOverToNewSupervisor(t *testing.T) {
	for _, name := range []string{NameAgent, NameHolder} {
		t.Run(name, func(t *testing.T) {
			r := newRelayRig(t, name, "v1 (rev a)")
			old := r.startOld(t, nil)
			oldChild := waitChildAliveAs(t, r)
			r.waitStarted(t, 1) // 旧子进程先写下自己的启动记录：否则马上被重启，记录永远少一条
			self := os.Getpid()
			probe := startLockProbe(r.ref)

			r.writeProg(t, "v2 (rev b)", "") // 升级换了程序文件
			if err := Restart(r.ref); err != nil {
				t.Fatal(err)
			}
			if err := old.waitReturn(t, 15*time.Second); err != nil {
				t.Fatalf("交出职责之后旧看护的 Run 应当返回 nil：%v", err)
			}
			st := waitRelayed(t, r, self, oldChild)
			probe.stop(t)

			if st.Version != "v2 (rev b)" {
				t.Errorf("新看护应记下新程序的版本：%q", st.Version)
			}
			if !st.HasCap(CapRefresh) {
				t.Errorf("新看护应亮出接力能力：%v", st.Caps)
			}
			if !strings.Contains(st.LastHandoff, "接力成功") || len(st.Handoffs) != 1 {
				t.Errorf("状态里应记下一次成功的接力：%q %v", st.LastHandoff, st.Handoffs)
			}
			if pidAlive(oldChild) {
				t.Errorf("旧看护的子进程 %d 不该还活着", oldChild)
			}
			r.waitStarted(t, 2)
			if r.started() != 2 {
				t.Errorf("程序应被拉起两次（接力前一次、接力后一次）：%d", r.started())
			}
			log := r.logText(t)
			for _, want := range []string{"看护比当前程序旧（v1 (rev a) → v2 (rev b)）", "接力完成：新看护（pid", "接力完成：已接替看护 pid", "看护退出（职责已交给新的看护）"} {
				if !strings.Contains(log, want) {
					t.Errorf("日志里应有 %q：\n%s", want, log)
				}
			}
			// 旧看护退出时既没有删状态文件，也没有清子进程记录：它们现在是新看护的。
			if rec, ok := readChild(r.ref); !ok || rec.PID != st.ChildPID {
				t.Errorf("子进程记录应指向新的子进程：%+v %v", rec, ok)
			}
			// 锁文件的描述符只在新看护手里：不在 Agent 子进程里，旧看护（本进程）也已经关了自己的那份。
			if !holdsLockFD(st.SupervisorPID, r.ref) {
				t.Error("新看护应握着锁文件")
			}
			if holdsLockFD(st.ChildPID, r.ref) {
				t.Error("锁文件的描述符不能漏给子进程")
			}
			if holdsLockFD(self, r.ref) {
				t.Error("旧看护交出职责之后不该还开着锁文件")
			}
			// 接力用的环境变量不能漏给子进程：否则子进程自己再起看护会被误认成接力。
			if env, _ := os.ReadFile(fmt.Sprintf("/proc/%d/environ", st.ChildPID)); strings.Contains(string(env), EnvHandoff) {
				t.Error("EnvHandoff 不该传给子进程")
			}

			if err := Stop(r.ref, 10*time.Second); err != nil {
				t.Fatalf("接力之后 Stop 应能停掉新看护：%v", err)
			}
			if held, _ := lockHeld(r.ref); held {
				t.Error("停掉之后锁应释放")
			}
			waitFor(t, 5*time.Second, "子进程随新看护结束", func() bool { return !pidAlive(st.ChildPID) })
			waitFor(t, 5*time.Second, "新看护退出", func() bool { return !pidAlive(st.SupervisorPID) })
		})
	}
}

func TestRelayWaitsForASlowNewSupervisor(t *testing.T) {
	r := newRelayRig(t, NameAgent, "v1")
	t.Setenv(newBehaviorEnv, "slow")
	old := r.startOld(t, nil)
	oldChild := waitChildAliveAs(t, r)
	r.writeProg(t, "v2", "")
	if err := Restart(r.ref); err != nil {
		t.Fatal(err)
	}
	if err := old.waitReturn(t, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	st := waitRelayed(t, r, os.Getpid(), oldChild)
	if !strings.Contains(st.LastHandoff, "接力成功") {
		t.Errorf("慢一点就绪也应接力成功：%q", st.LastHandoff)
	}
}

func TestRelayIsNotAttemptedWhenThereIsNothingToHandOver(t *testing.T) {
	r := newRelayRig(t, NameAgent, "v1")
	r.startOld(t, nil)
	child := waitChildAliveAs(t, r)

	// 程序没换：重启点不接力。
	if err := Restart(r.ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "子进程重启", func() bool { st := Check(r.ref); return st.ChildAlive && st.ChildPID != child })
	child = Check(r.ref).ChildPID

	// 程序换了，但子进程还在运行：没有重启点，不接力，也不打扰子进程。
	r.writeProg(t, "v2", "")
	time.Sleep(700 * time.Millisecond)
	if st := Check(r.ref); st.SupervisorPID != os.Getpid() || !st.ChildAlive || st.ChildPID != child {
		t.Fatalf("没有重启点时不该动看护和子进程：%+v", st)
	}
	if n := r.logCount(t, "在重启点接力给新程序"); n != 0 {
		t.Errorf("不该接力：\n%s", r.logText(t))
	}
}

func TestRelayRefusesCandidatesThatCannotTakeOver(t *testing.T) {
	cases := []struct{ name, extra string }{
		{"不认识接力协议", "#nohandoff"},
		{"自检卡住", "#hangcheck"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRelayRig(t, NameAgent, "v1")
			r.startOld(t, nil)
			child := waitChildAliveAs(t, r)
			r.writeProg(t, "v2", tc.extra)

			if err := Restart(r.ref); err != nil {
				t.Fatal(err)
			}
			// Agent 照常重启，看护还是旧看护。
			waitFor(t, 8*time.Second, "子进程照常重启", func() bool { st := Check(r.ref); return st.ChildAlive && st.ChildPID != child })
			if st := Check(r.ref); st.SupervisorPID != os.Getpid() || !strings.Contains(st.LastHandoff, "没有通过接力自检") {
				t.Errorf("应仍是旧看护，并记下自检没过：%+v", st)
			}
			// 这份程序不再检查：再重启一次，自检失败的日志仍只有一条。
			child = Check(r.ref).ChildPID
			if err := Restart(r.ref); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 5*time.Second, "子进程再次重启", func() bool { st := Check(r.ref); return st.ChildAlive && st.ChildPID != child })
			if n := r.logCount(t, "接力自检没有通过"); n != 1 {
				t.Errorf("同一份程序只该检查一次：%d\n%s", n, r.logText(t))
			}
			if n := len(r.spawnedPIDs(t)); n != 0 {
				t.Errorf("自检没过就不该拉起新看护：%d", n)
			}
		})
	}
}

func TestRelaySkipsWhenTheVersionDidNotChange(t *testing.T) {
	// 升级失败后还原、内容一样的重装：程序文件换过（令牌变了），但自报的版本标识与自己相同，不需要接力，也不该反复检查。
	r := newRelayRig(t, NameAgent, "v1 (rev a)")
	r.startOld(t, nil)
	child := waitChildAliveAs(t, r)
	r.writeProg(t, "v1 (rev a)", "")
	for range 2 {
		if err := Restart(r.ref); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 5*time.Second, "子进程重启", func() bool { st := Check(r.ref); return st.ChildAlive && st.ChildPID != child })
		child = Check(r.ref).ChildPID
	}
	if st := Check(r.ref); st.SupervisorPID != os.Getpid() {
		t.Fatalf("版本没变不该接力：%+v", st)
	}
	if n := r.logCount(t, "不需要接力"); n != 1 {
		t.Errorf("同一份程序只该说一次「不需要接力」：%d\n%s", n, r.logText(t))
	}
}

func TestRelayFailureLeavesTheOldSupervisorInCharge(t *testing.T) {
	cases := []struct{ behavior, want string }{
		{"crash", "新看护一启动就崩"}, // 新看护起来就退出：把它写在 stderr 里的话带回来
		{"hang", "没有就绪"},      // 新看护一直不写就绪信号：超时、杀掉
	}
	for _, tc := range cases {
		t.Run(tc.behavior, func(t *testing.T) {
			r := newRelayRig(t, NameAgent, "v1")
			t.Setenv(newBehaviorEnv, tc.behavior)
			r.startOld(t, func(o *Options) { o.Refresh.ReadyTimeout = 600 * time.Millisecond })
			child := waitChildAliveAs(t, r)
			r.writeProg(t, "v2", "")

			if err := Restart(r.ref); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 10*time.Second, "旧看护记下接力失败", func() bool {
				st, _ := ReadState(r.ref)
				return strings.Contains(st.LastHandoff, "接力失败")
			})
			// 失败之后照常拉子进程；看护、状态文件、锁都还是旧看护的。
			waitFor(t, 5*time.Second, "子进程照常拉起", func() bool { st := Check(r.ref); return st.ChildAlive && st.ChildPID != child })
			st := Check(r.ref)
			if st.SupervisorPID != os.Getpid() || st.Version != "v1" {
				t.Fatalf("失败后应仍是旧看护：%+v", st)
			}
			if !strings.Contains(st.LastHandoff, tc.want) {
				t.Errorf("失败原因应写明 %q：%q", tc.want, st.LastHandoff)
			}
			pids := r.spawnedPIDs(t)
			if len(pids) != 1 {
				t.Fatalf("应拉起过一个新看护：%v", pids)
			}
			waitFor(t, 5*time.Second, "没能就绪的新看护已被收走", func() bool { return !pidAlive(pids[0]) })
			if held, _ := lockHeld(r.ref); !held {
				t.Error("失败之后锁仍应由旧看护持有")
			}
			// 这份程序不再重试：再重启一次，不会再拉新看护。
			child = st.ChildPID
			if err := Restart(r.ref); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 5*time.Second, "子进程再次重启", func() bool { st := Check(r.ref); return st.ChildAlive && st.ChildPID != child })
			if n := len(r.spawnedPIDs(t)); n != 1 {
				t.Errorf("失败过的程序不该再试：%d", n)
			}
		})
	}
}

func TestRelayIsAbortedByAStopRequest(t *testing.T) {
	r := newRelayRig(t, NameAgent, "v1")
	t.Setenv(newBehaviorEnv, "hang")
	old := r.startOld(t, func(o *Options) { o.Refresh.ReadyTimeout = 30 * time.Second })
	waitChildAliveAs(t, r)
	r.writeProg(t, "v2", "")
	if err := Restart(r.ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "新看护被拉起", func() bool { return len(r.spawnedPIDs(t)) == 1 })
	pid := r.spawnedPIDs(t)[0]

	began := time.Now()
	if err := old.stop(t); err != nil {
		t.Fatalf("接力等待期间收到停止请求，Run 应返回 nil：%v", err)
	}
	if took := time.Since(began); took > 8*time.Second {
		t.Errorf("停止太慢：%v", took)
	}
	waitFor(t, 5*time.Second, "没就绪的新看护被结束", func() bool { return !pidAlive(pid) })
	if held, _ := lockHeld(r.ref); held {
		t.Error("停止之后锁应释放")
	}
	if _, err := os.Stat(r.ref.StatePath()); err == nil {
		t.Error("正常停止应清掉状态文件")
	}
}

func TestSupervisorProcessStopsCleanlyInTheMiddleOfARelay(t *testing.T) {
	// 真实信号：旧看护是一个真进程，收到 SIGTERM（supervise stop）时正在等新看护就绪——两个都要结束，什么都不留。
	r := newRelayRig(t, NameAgent, "v1")
	t.Setenv(newBehaviorEnv, "hang")
	t.Setenv(readyMsEnv, "30000")
	pid, err := Start(r.manifest, StartOptions{Exe: r.exe, Wait: 10 * time.Second, Settle: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Stop(r.ref, 5*time.Second) })
	waitChildAliveAs(t, r)
	r.writeProg(t, "v2", "")
	if err := Restart(r.ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "新看护被拉起", func() bool { return len(r.spawnedPIDs(t)) == 1 })
	newPID := r.spawnedPIDs(t)[0]

	began := time.Now()
	if err := Stop(r.ref, 10*time.Second); err != nil {
		t.Fatalf("接力等待期间 Stop 应成功：%v", err)
	}
	if took := time.Since(began); took > 8*time.Second {
		t.Errorf("Stop 太慢（说明没走优雅路径）：%v", took)
	}
	waitFor(t, 5*time.Second, "旧看护退出", func() bool { return !pidAlive(pid) })
	waitFor(t, 5*time.Second, "没就绪的新看护被结束", func() bool { return !pidAlive(newPID) })
	if held, _ := lockHeld(r.ref); held {
		t.Error("停止之后锁应释放")
	}
}

func TestRelayLoopGuardSpansProcesses(t *testing.T) {
	r := newRelayRig(t, NameAgent, "v1")
	t.Setenv(maxPerHourEnv, "2")
	old := r.startOld(t, func(o *Options) { o.Refresh.MaxPerHour = 2 })
	oldChild := waitChildAliveAs(t, r)
	self := os.Getpid()

	// 第一次接力：旧看护（本进程）→ 新看护 1。
	r.writeProg(t, "v2", "")
	if err := Restart(r.ref); err != nil {
		t.Fatal(err)
	}
	if err := old.waitReturn(t, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	st := waitRelayed(t, r, self, oldChild)
	first := st.SupervisorPID

	// 第二次接力：新看护 1 → 新看护 2；计数要跟着状态文件走。
	r.writeProg(t, "v3", "")
	if err := Restart(r.ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "第二次接力", func() bool {
		s := Check(r.ref)
		return s.Running && s.SupervisorPID != first && s.ChildAlive && s.Version == "v3"
	})
	second := Check(r.ref)
	if len(second.Handoffs) != 2 {
		t.Fatalf("两次接力之后状态里应有两条记录：%v", second.Handoffs)
	}

	// 第三次：已经到上限，暂停，看护不变，Agent 照常重启。
	r.writeProg(t, "v4", "")
	child := second.ChildPID
	if err := Restart(r.ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 8*time.Second, "子进程照常重启", func() bool { s := Check(r.ref); return s.ChildAlive && s.ChildPID != child })
	third := Check(r.ref)
	if third.SupervisorPID != second.SupervisorPID || third.Version != "v3" {
		t.Fatalf("到了上限不该再接力：%+v", third)
	}
	if !strings.Contains(third.LastHandoff, "暂停接力") {
		t.Errorf("状态里应说明暂停接力：%q", third.LastHandoff)
	}
	if n := r.logCount(t, "暂停接力以防循环"); n != 1 {
		t.Errorf("上限的提示应只说一次：%d", n)
	}
}

func TestRelayIsSkippedWhileAnUpdateTransactionIsPending(t *testing.T) {
	var pending atomic.Bool
	r := newRelayRig(t, NameAgent, "v1")
	old := r.startOld(t, func(o *Options) {
		o.Updater = &UpdaterHooks{
			Argv:    func(m Manifest) ([]string, bool) { return []string{"/bin/sh", "-c", "exit 0"}, true },
			Pending: func(string) bool { return pending.Load() },
		}
	})
	oldChild := waitChildAliveAs(t, r)
	r.writeProg(t, "v2", "")

	pending.Store(true) // 升级事务没收尾：程序处在半截状态，不能在这时候换看护
	if err := Restart(r.ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "子进程重启", func() bool { st := Check(r.ref); return st.ChildAlive && st.ChildPID != oldChild })
	child := Check(r.ref).ChildPID
	if st := Check(r.ref); st.SupervisorPID != os.Getpid() || r.logCount(t, "在重启点接力给新程序") != 0 {
		t.Fatalf("事务没收尾时不该接力：%+v", st)
	}

	pending.Store(false) // 收尾了：下一个重启点接力（上一次只是跳过，没有把这份程序记成失败）
	if err := Restart(r.ref); err != nil {
		t.Fatal(err)
	}
	if err := old.waitReturn(t, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	waitRelayed(t, r, os.Getpid(), child)
}

func updaterTestHooks(script string) *UpdaterHooks {
	return &UpdaterHooks{
		Argv:    func(m Manifest) ([]string, bool) { return []string{"/bin/sh", "-c", script}, true },
		Pending: func(string) bool { return false },
	}
}

func TestRelayAfterAnUpgradeRestartsTheAgentOnce(t *testing.T) {
	// 升级器换了程序文件、正常结束：看护比当前程序旧，就把重启点造出来——Agent 重启一次，循环顶部随即接力给新程序。
	r := newRelayRig(t, NameAgent, "v1")
	old := r.startOld(t, func(o *Options) { o.Updater = updaterTestHooks("sleep 0.6") })
	child := waitChildAliveAs(t, r)
	r.waitStarted(t, 1) // 旧 Agent 先写下自己的启动记录：否则被重启得太快，记录永远少一条
	if err := RequestUpdater(r.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器在运行", func() bool { return Check(r.ref).UpdaterPID > 0 })
	r.writeProg(t, "v2", "") // 升级器换了程序

	if err := old.waitReturn(t, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	st := waitRelayed(t, r, os.Getpid(), child)
	r.waitStarted(t, 2)
	if r.started() != 2 {
		t.Errorf("升级之后 Agent 只该多重启一次：%d", r.started())
	}
	if st.Version != "v2" || !strings.Contains(st.LastHandoff, "接力成功") {
		t.Errorf("新看护应是新程序的版本：%+v", st)
	}
	if n := r.logCount(t, "升级完成，看护比当前程序旧：重启一次"); n != 1 {
		t.Errorf("日志里应说明为什么多重启一次：%d\n%s", n, r.logText(t))
	}
	// 旧看护要在交接之前自己把 Agent 停掉（重启点 = 子进程不在运行）：不能把还活着的 Agent 留给新看护当孤儿去清理。
	if n := r.logCount(t, "孤儿子进程"); n != 0 {
		t.Errorf("旧看护应当先停掉 Agent 再接力，不该留下孤儿子进程：%d\n%s", n, r.logText(t))
	}
}

func TestNoRestartAfterAnUpdaterThatDidNotFinishNormally(t *testing.T) {
	r := newRelayRig(t, NameAgent, "v1")
	r.startOld(t, func(o *Options) { o.Updater = updaterTestHooks("sleep 0.3; exit 3") })
	child := waitChildAliveAs(t, r)
	if err := RequestUpdater(r.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器在运行", func() bool { return Check(r.ref).UpdaterPID > 0 })
	r.writeProg(t, "v2", "")
	waitFor(t, 5*time.Second, "升级器异常结束", func() bool { return strings.Contains(Check(r.ref).UpdaterLastExit, "exit status 3") })
	time.Sleep(700 * time.Millisecond)
	if st := Check(r.ref); st.SupervisorPID != os.Getpid() || !st.ChildAlive || st.ChildPID != child {
		t.Fatalf("升级器异常结束不该造重启点：%+v", st)
	}
	if n := r.logCount(t, "升级完成，看护比当前程序旧"); n != 0 {
		t.Errorf("不该因为异常结束的升级器重启 Agent：\n%s", r.logText(t))
	}
}

func TestNoRestartAfterAnUpdaterThatLeftTheSameVersion(t *testing.T) {
	// 升级失败后还原：升级器正常结束，程序文件换过（新 inode），但版本与看护相同——不重启 Agent。
	r := newRelayRig(t, NameAgent, "v1")
	r.startOld(t, func(o *Options) { o.Updater = updaterTestHooks("sleep 0.3") })
	child := waitChildAliveAs(t, r)
	if err := RequestUpdater(r.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器在运行", func() bool { return Check(r.ref).UpdaterPID > 0 })
	r.writeProg(t, "v1", "")
	waitFor(t, 5*time.Second, "升级器正常结束", func() bool { return Check(r.ref).UpdaterPID == 0 })
	waitFor(t, 5*time.Second, "自检说明版本没变", func() bool { return r.logCount(t, "不需要接力") == 1 })
	time.Sleep(500 * time.Millisecond)
	if st := Check(r.ref); st.SupervisorPID != os.Getpid() || !st.ChildAlive || st.ChildPID != child {
		t.Fatalf("版本没变不该重启 Agent：%+v", st)
	}
}

func TestRelayedLockDiesWithTheNewSupervisorAlone(t *testing.T) {
	r := newRelayRig(t, NameAgent, "v1")
	old := r.startOld(t, nil)
	oldChild := waitChildAliveAs(t, r)
	r.writeProg(t, "v2", "")
	if err := Restart(r.ref); err != nil {
		t.Fatal(err)
	}
	if err := old.waitReturn(t, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	st := waitRelayed(t, r, os.Getpid(), oldChild)
	// 新看护被强杀：锁随它释放，说明没有别的进程（旧看护、Agent）攥着锁的描述符。Agent 自成进程组，仍会活着，由 cleanup 收拾。
	if err := syscall.Kill(st.SupervisorPID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "锁随新看护释放", func() bool { held, _ := lockHeld(r.ref); return !held })
}

func TestStopFollowsTheSupervisorThatTookOver(t *testing.T) {
	// Stop 先给读到的看护发 SIGTERM；它恰好已经把职责交给了新看护、自己退出了：锁还被新看护握着、状态文件换成了新的进程号，
	// Stop 要对新看护补发，而不是干等到超时再强杀一个早已不在的进程。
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
	p1, ticks1 := spawn()
	p2, ticks2 := spawn()
	lock, err := acquireLock(ref) // 由本测试代为持有：锁的主人换了人，锁文件始终被握着
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.release)
	if err := writeState(ref, State{SupervisorPID: p1.Process.Pid, SupervisorStart: ticks1}); err != nil {
		t.Fatal(err)
	}
	go func() { // p1 一死（收到了 SIGTERM），新看护的状态文件就位
		for pidAlive(p1.Process.Pid) {
			time.Sleep(10 * time.Millisecond)
		}
		_ = writeState(ref, State{SupervisorPID: p2.Process.Pid, SupervisorStart: ticks2})
		for pidAlive(p2.Process.Pid) { // 新看护一死，锁释放
			time.Sleep(10 * time.Millisecond)
		}
		lock.release()
	}()

	began := time.Now()
	if err := Stop(ref, 5*time.Second); err != nil {
		t.Fatalf("Stop 应对接力之后的新看护补发 SIGTERM：%v", err)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("Stop 应当很快（没有走超时强杀）：%v", took)
	}
	if pidAlive(p2.Process.Pid) {
		t.Error("新看护应被停掉")
	}
}

func TestRestartRetriesWhenTheSupervisorHandedOver(t *testing.T) {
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
	p1, ticks1 := spawn()
	p2, ticks2 := spawn()
	lock, err := acquireLock(ref)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.release)
	if err := writeState(ref, State{SupervisorPID: p1.Process.Pid, SupervisorStart: ticks1}); err != nil {
		t.Fatal(err)
	}
	var calls []int
	orig := killFn
	killFn = func(pid int, sig syscall.Signal) error {
		calls = append(calls, pid)
		if len(calls) == 1 {
			// 第一次发信号时，看护恰好已经接力走了：旧进程不在了，状态文件里是新的进程号。
			_ = writeState(ref, State{SupervisorPID: p2.Process.Pid, SupervisorStart: ticks2})
			return syscall.ESRCH
		}
		return nil
	}
	t.Cleanup(func() { killFn = orig })

	if err := Restart(ref); err != nil {
		t.Fatalf("进程号换了应重新读状态再发：%v", err)
	}
	if len(calls) != 2 || calls[0] != p1.Process.Pid || calls[1] != p2.Process.Pid {
		t.Fatalf("应先发给旧看护、再发给新看护：%v（旧 %d 新 %d）", calls, p1.Process.Pid, p2.Process.Pid)
	}
}

func TestRunRefusesAHandoffItWasNotGiven(t *testing.T) {
	// 有人手工设了环境变量（或它漏进了别的进程）：没有真正收到锁与管道就不能当看护，更不能抢锁。
	i := newInstance(t, "exec sleep 300")
	t.Setenv(EnvHandoff, fmt.Sprintf("from=%d", os.Getppid()))
	err := Run(context.Background(), i.manifest, fastOpts)
	if err == nil || !strings.Contains(err.Error(), "无法接手旧看护递过来的实例") {
		t.Fatalf("没有收到锁时应拒绝：%v", err)
	}
	if _, ok := os.LookupEnv(EnvHandoff); ok {
		t.Error("环境变量读到就该删掉，不能传给之后拉起的子进程")
	}
	if held, _ := lockHeld(i.ref); held {
		t.Error("拒绝之后不该留下锁")
	}
	if _, err := os.Stat(i.ref.StatePath()); err == nil {
		t.Error("拒绝之后不该写状态文件")
	}
}

func TestParseHandoffEnv(t *testing.T) {
	if pid, err := parseHandoffEnv("from=1234"); err != nil || pid != 1234 {
		t.Errorf("合法的值：%d %v", pid, err)
	}
	for _, bad := range []string{"", "from=", "from=abc", "from=1", "from=0", "from=-5", "pid=12", "12"} {
		if _, err := parseHandoffEnv(bad); err == nil {
			t.Errorf("%q 应被拒绝", bad)
		}
	}
}

func TestAdoptHandoffRequiresTheDeclaredParent(t *testing.T) {
	ref := Ref{Name: NameAgent, StateDir: t.TempDir()}
	if _, err := adoptHandoff(ref, fmt.Sprintf("from=%d", os.Getpid())); err == nil || !strings.Contains(err.Error(), "不是本进程的父进程") {
		t.Fatalf("声明的旧看护不是父进程应拒绝：%v", err)
	}
}

func TestFileTokenChangesOnReplacementAndOverwrite(t *testing.T) {
	// 每一步只动一个变量：修改时间一律设回同一个值（文件系统的时间戳粒度是几毫秒，不设的话两次写入可能落在同一个刻度里，
	// 也可能不在，令牌是不是「只因为某一项」而变，就成了碰运气）。
	dir := t.TempDir()
	p := filepath.Join(dir, "prog")
	when := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	tokenOf := func() string {
		t.Helper()
		tok, err := fileToken(p)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}

	write(p, "one")
	t0 := tokenOf()
	if tokenOf() != t0 {
		t.Error("文件没动，令牌不该变")
	}
	// 原子换名：内容、大小、修改时间都和旧的一样，只有 inode 不同。
	write(p+".new", "one")
	if err := os.Rename(p+".new", p); err != nil {
		t.Fatal(err)
	}
	t1 := tokenOf()
	if t1 == t0 {
		t.Error("换名替换之后令牌应变（只有 inode 变了）")
	}
	// 原地覆盖写：inode 与修改时间都没变，只有大小不同。
	write(p, "three")
	if t2 := tokenOf(); t2 == t1 {
		t.Error("原地覆盖写之后令牌应变（只有大小变了）")
	}
	if _, err := fileToken(filepath.Join(dir, "missing")); err == nil {
		t.Error("文件不存在应返回错误")
	}
}

func TestPruneHandoffsKeepsOnlyTheLastHour(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	got := pruneHandoffs([]time.Time{now.Add(-61 * time.Minute), now.Add(-59 * time.Minute), now.Add(-time.Minute), now.Add(time.Minute)}, now)
	if len(got) != 3 || !got[0].Equal(now.Add(-59*time.Minute)) {
		t.Fatalf("只留近一小时的（含时钟回拨造成的「未来」记录，宁可多算）：%v", got)
	}
	if got := pruneHandoffs(nil, now); len(got) != 0 {
		t.Fatalf("空的还是空的：%v", got)
	}
}

func TestStateHandoffFieldsRoundTripAndOlderFilesStillRead(t *testing.T) {
	ref := Ref{Name: "agent", StateDir: t.TempDir()}
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	want := State{SupervisorPID: 10, SupervisorStart: 7, Handoffs: []time.Time{at}, LastHandoff: "接力成功：看护 pid 9 → 10", LastHandoffAt: at}
	if err := writeState(ref, want); err != nil {
		t.Fatal(err)
	}
	got, ok := ReadState(ref)
	if !ok || len(got.Handoffs) != 1 || !got.Handoffs[0].Equal(at) || got.LastHandoff != want.LastHandoff || !got.LastHandoffAt.Equal(at) {
		t.Fatalf("接力字段应能读回：%+v ok=%v", got, ok)
	}
	// 没有接力记录时状态文件里不出现这些字段：旧程序读到的文件保持原样。
	if err := writeState(ref, State{SupervisorPID: 10}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(ref.StatePath())
	var raw map[string]any
	if json.Unmarshal(data, &raw) != nil {
		t.Fatal("状态文件不是有效 JSON")
	}
	for _, k := range []string{"handoffs", "last_handoff", "last_handoff_at"} {
		if _, has := raw[k]; has {
			t.Errorf("没有接力记录时不该写 %s：%s", k, data)
		}
	}
}

func TestRefreshHooksDefaults(t *testing.T) {
	var h *RefreshHooks
	if h.checkTimeout() != 15*time.Second || h.readyTimeout() != 15*time.Second || h.maxPerHour() != 3 {
		t.Errorf("nil 钩子取默认值：%v %v %d", h.checkTimeout(), h.readyTimeout(), h.maxPerHour())
	}
	h = &RefreshHooks{CheckTimeout: time.Second, ReadyTimeout: 2 * time.Second, MaxPerHour: 5}
	if h.checkTimeout() != time.Second || h.readyTimeout() != 2*time.Second || h.maxPerHour() != 5 {
		t.Errorf("给了值就用给的：%v %v %d", h.checkTimeout(), h.readyTimeout(), h.maxPerHour())
	}
}

func TestSupervisorWithoutRefreshHooksIsUnchanged(t *testing.T) {
	// 没给钩子（闸门关着）：不亮能力，也不检查程序文件——程序换了，重启点照旧只是重启子进程。
	r := newRelayRig(t, NameAgent, "v1")
	r.startOld(t, func(o *Options) { o.Refresh = nil })
	child := waitChildAliveAs(t, r)
	if st := Check(r.ref); st.HasCap(CapRefresh) || len(st.Caps) != 0 {
		t.Fatalf("没给钩子不该亮任何能力：%v", st.Caps)
	}
	r.writeProg(t, "v2", "")
	if err := Restart(r.ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "子进程重启", func() bool { st := Check(r.ref); return st.ChildAlive && st.ChildPID != child })
	if st := Check(r.ref); st.SupervisorPID != os.Getpid() {
		t.Fatalf("没给钩子不该接力：%+v", st)
	}
	if strings.Contains(r.logText(t), "接力") {
		t.Errorf("没给钩子时日志里不该出现接力：\n%s", r.logText(t))
	}
}
