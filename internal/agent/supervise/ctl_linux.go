//go:build linux

package supervise

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Check 看一眼某个看护实例：以锁为准（锁被持有 = 看护活着），再用状态文件里的「进程号 + 启动时刻」核对它说的是不是真话。
// 状态文件是看护写的，看护被 kill -9 之后它会过期，所以没有锁时一律当作没在运行。
func Check(ref Ref) Status {
	var s Status
	held, err := lockHeld(ref)
	if err != nil {
		// 连锁文件都打不开（常见的是普通用户看管理员目录里的看护）：不是「没在运行」，只是看不到，如实记下。
		s.Err = err
		return s
	}
	if !held {
		return s
	}
	st, ok := ReadState(ref)
	if !ok || st.SupervisorPID <= 0 || !sameProcess(st.SupervisorPID, st.SupervisorStart) {
		// 锁已经被拿了，但状态文件还没写好（看护刚起来）或者是上一个看护留下的旧文件：稍后再看。
		s.Starting = true
		return s
	}
	s.Running, s.State = true, st
	s.ChildAlive = st.ChildPID > 0 && sameProcess(st.ChildPID, st.ChildStart)
	return s
}

// settled 等 Starting 状态过去（看护刚起来的那几十毫秒），最多等 timeout。
func settled(ref Ref, timeout time.Duration) Status {
	st := Check(ref)
	for deadline := time.Now().Add(timeout); st.Starting && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
		st = Check(ref)
	}
	return st
}

// Restart 请求这个实例的看护重启子进程（SIGUSR1）：子进程先被优雅停止，然后马上按（重新读取的）清单重新拉起。
// 看护没在运行返回 ErrNotRunning。返回时只表示请求已送达，想确认新的子进程起来了用 WaitChildChange。
func Restart(ref Ref) error {
	var (
		pid int
		err error
	)
	for attempt := 0; attempt < 3; attempt++ {
		st := settled(ref, 3*time.Second)
		if !st.Running {
			return ErrNotRunning
		}
		pid = st.SupervisorPID
		if err = killFn(pid, syscall.SIGUSR1); err == nil {
			return nil
		}
		if !errors.Is(err, syscall.ESRCH) {
			break
		}
		// 进程已经不在了：看护恰好在这一刻接力给了新看护（#359 第二期 A2），状态文件里已经换成新的进程号，重新读一次再发。
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("无法通知看护（pid %d）：%w", pid, err)
}

// WaitChildChange 等子进程换成一个新的（进程号不同于 old 且在运行），最多等 timeout；等到返回 true。
func WaitChildChange(ref Ref, old int, timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); ; {
		st := Check(ref)
		if st.Running && st.ChildAlive && st.ChildPID != old {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// DefaultStopWait 是停止看护时最多等多久：子进程优雅退出的上限（10 秒）+ 强杀后的余量。
const DefaultStopWait = 20 * time.Second

// Stop 停止这个实例的看护（它会先优雅地停止子进程再退出）。看护没在运行返回 ErrNotRunning。
// 等不到退出就强杀看护与它的子进程，绝不留下「假运行」。
func Stop(ref Ref, wait time.Duration) error {
	st := settled(ref, 3*time.Second)
	if !st.Running {
		return ErrNotRunning
	}
	if wait <= 0 {
		wait = DefaultStopWait
	}
	target := st.SupervisorPID
	if err := killFn(target, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("无法通知看护（pid %d）：%w", target, err)
	}
	for deadline := time.Now().Add(wait); time.Now().Before(deadline); {
		if held, _ := lockHeld(ref); !held {
			return nil
		}
		// 看护接力（#359 第二期 A2）：收到 SIGTERM 的那个看护已经把职责交给了新看护、自己退出了——锁还被新看护握着，
		// 状态文件里换成了新的进程号：对它补发一次，而不是干等到超时再强杀。进程号没变（看护还在优雅地停子进程）就只是等：
		// 不能每个轮询周期再发一次，对别的程序来说，第二个 SIGTERM 往往意味着「别等了，立刻退出」。
		if cur, ok := ReadState(ref); ok && cur.SupervisorPID != target && sameProcess(cur.SupervisorPID, cur.SupervisorStart) {
			target = cur.SupervisorPID
			_ = killFn(target, syscall.SIGTERM)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// 优雅停止超时：先强杀子进程（整个进程组），再强杀看护。
	if rec, ok := readChild(ref); ok && sameProcess(rec.PID, rec.Start) {
		_ = syscall.Kill(-rec.PID, syscall.SIGKILL)
		_ = syscall.Kill(rec.PID, syscall.SIGKILL)
	}
	// 升级器侧子进程（#359）自成进程组，看护一死它就成了孤儿：一并强杀（下一个看护启动时也会清，这里是不让它多活一阵）。
	if rec, ok := readUpdater(ref); ok && sameProcess(rec.PID, rec.Start) {
		_ = syscall.Kill(-rec.PID, syscall.SIGKILL)
		_ = syscall.Kill(rec.PID, syscall.SIGKILL)
	}
	_ = syscall.Kill(target, syscall.SIGKILL)
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if held, _ := lockHeld(ref); !held {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("看护（pid %d）在 %s内没有退出，也没能强制结束", target, FormatDuration(wait))
}

// StartOptions 是把看护启动到后台时的参数。
type StartOptions struct {
	// Exe 是用来运行看护的程序；Args 是它前面的前缀参数（主程序的 `relaymesh agent` 形态里是 ["agent"]）。
	Exe  string
	Args []string
	// Wait 是等看护就绪的上限（默认 8 秒）。
	Wait time.Duration
	// Settle 是 Up 在子进程起来之后再观察多久，确认它没有「起来就崩」（默认 1.5 秒）。
	Settle time.Duration
}

// Start 把看护启动到后台（自成会话，脱离终端：关掉终端、注销桌面都不会把它带走），等它就绪才返回它的进程号。
// 已经有看护在运行返回 ErrAlreadyRunning；看护起来就退出了（清单有问题、日志打不开……）把它的报错带回来。
func Start(manifestPath string, o StartOptions) (int, error) {
	m, err := ReadManifest(manifestPath)
	if err != nil {
		return 0, err
	}
	ref := m.Ref()
	if st := settled(ref, time.Second); st.Running || st.Starting {
		return 0, ErrAlreadyRunning
	}
	if o.Wait <= 0 {
		o.Wait = 8 * time.Second
	}
	if err := os.MkdirAll(ref.StateDir, 0o700); err != nil {
		return 0, err
	}
	// 看护自己的启动报错（只有它起来之前才会有）落在这个文件里，起来之后它什么也不写；不用管道，免得本进程退出后看护写 stderr 吃到 SIGPIPE。
	errPath := ref.StartErrPath()
	errFile, err := os.OpenFile(errPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	defer errFile.Close()

	args := append(append([]string{}, o.Args...), "supervise", "run", "--manifest", manifestPath)
	cmd := exec.Command(o.Exe, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, errFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("无法启动看护 %s：%w", o.Exe, err)
	}
	pid := cmd.Process.Pid
	gone := make(chan error, 1)
	go func() { gone <- cmd.Wait() }() // 顺便回收它：它先于本进程退出时不留僵尸

	for deadline := time.Now().Add(o.Wait); ; {
		select {
		case err := <-gone:
			// 退出得比就绪还早：把它的报错带回来。
			msg, _ := os.ReadFile(errPath)
			return 0, fmt.Errorf("看护启动后立刻退出了（%v）：%s", err, strings.TrimSpace(string(msg)))
		default:
		}
		if st := Check(ref); st.Running && st.SupervisorPID == pid {
			return pid, nil
		}
		if time.Now().After(deadline) {
			// 没就绪的看护不能留在后台：用户以为没启动成功，它却可能过一会儿冒出来。
			_ = cmd.Process.Signal(syscall.SIGTERM)
			return 0, fmt.Errorf("看护（pid %d）在 %s内没有就绪，已请它退出；日志：%s", pid, FormatDuration(o.Wait), ref.LogPath())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// UpResult 说明 Up 做了什么。
type UpResult string

const (
	UpStarted   UpResult = "started"   // 之前没在运行，现在启动了
	UpRestarted UpResult = "restarted" // 之前在运行，已请求它重启子进程（让新的清单 / 新的程序生效）
	UpKept      UpResult = "kept"      // 之前在运行，按 keep 的要求原样保留
)

// Up 保证看护在运行：没在运行就启动；已在运行时，keep 为真原样保留（开机 / 登录自启用，不去打断已经在跑的服务），
// 否则请求它重启子进程（重新安装或升级之后让新配置、新程序生效）。
func Up(manifestPath string, keep bool, o StartOptions) (UpResult, int, error) {
	m, err := ReadManifest(manifestPath)
	if err != nil {
		return "", 0, err
	}
	ref := m.Ref()
	st := settled(ref, 3*time.Second)
	if st.Running {
		if keep {
			return UpKept, st.SupervisorPID, nil
		}
		old := st.ChildPID
		if err := Restart(ref); err != nil {
			return "", 0, err
		}
		if !WaitChildChange(ref, old, 20*time.Second) {
			return "", 0, fmt.Errorf("已请求重启，但新的 %s 在 20 秒内没有起来：%s", ref.Name, Check(ref).Describe(time.Now()))
		}
		if err := verifyStable(ref, o.settle()); err != nil {
			return "", st.SupervisorPID, err
		}
		// 重启期间看护可能接力给了新看护（#359 第二期 A2）：报现在的看护进程号，不是重启之前读到的那个。
		if cur := Check(ref); cur.Running {
			return UpRestarted, cur.SupervisorPID, nil
		}
		return UpRestarted, st.SupervisorPID, nil
	}
	pid, err := Start(manifestPath, o)
	if err != nil {
		if errors.Is(err, ErrAlreadyRunning) {
			// 我们探测之后别人抢先起来了：当作已经在运行。
			return UpKept, 0, nil
		}
		return "", 0, err
	}
	// 就绪只说明看护起来了；子进程是否真的拉起来、有没有「起来就崩」再确认一次
	// （可执行文件不存在、没有权限、参数不对时在这里就能发现，而不是装完才发现没在跑）。
	if !waitChildAlive(ref, 5*time.Second) {
		return "", pid, fmt.Errorf("看护已启动，但 %s 没有起来：%s（日志：%s）", ref.Name, Check(ref).Describe(time.Now()), ref.LogPath())
	}
	if err := verifyStable(ref, o.settle()); err != nil {
		return "", pid, err
	}
	return UpStarted, pid, nil
}

func (o StartOptions) settle() time.Duration {
	if o.Settle <= 0 {
		return 1500 * time.Millisecond
	}
	return o.Settle
}

// waitChildAlive 等子进程起来；已经确定拉不起来（有 LastError）就不再干等。
func waitChildAlive(ref Ref, timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); ; {
		st := Check(ref)
		if st.Running && st.ChildAlive {
			return true
		}
		if st.Running && st.LastError != "" {
			return false
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// verifyStable 观察 settle 这么久，确认子进程还是刚才那个、还活着（没有起来就崩）。
func verifyStable(ref Ref, settle time.Duration) error {
	st := Check(ref)
	if !st.Running || !st.ChildAlive {
		return fmt.Errorf("%s 没有在运行：%s（日志：%s）", ref.Name, st.Describe(time.Now()), ref.LogPath())
	}
	pid := st.ChildPID
	time.Sleep(settle)
	now := Check(ref)
	if !now.Running || !now.ChildAlive || now.ChildPID != pid {
		detail := now.LastExit
		if detail == "" {
			detail = now.Describe(time.Now())
		}
		return fmt.Errorf("%s 拉起后很快又退出了（%s）；日志：%s", ref.Name, detail, ref.LogPath())
	}
	return nil
}
