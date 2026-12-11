//go:build linux

package supervise

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

// Options 是看护的运行参数；零值可用。
type Options struct {
	// StopTimeout 是停止子进程时先发 SIGTERM、等多久再 SIGKILL（默认 10 秒）。
	StopTimeout time.Duration
	// Backoff 是子进程退出后重新拉起前的等待策略（默认 1 秒起翻倍、最长 60 秒）。
	Backoff Backoff
	// LogMaxBytes 是日志文件的轮转上限（默认 4 MiB）。
	LogMaxBytes int64
	// Now 取当前时间；测试注入。
	Now func() time.Time
	// Updater 是升级器通道的钩子（#359）；nil 表示不启用：SIGUSR2 被忽略、不亮能力、不给子进程设环境变量。
	Updater *UpdaterHooks
	// Version 是这个看护程序自己的版本标识（版本号加代码指纹），写进状态文件的 version，供 status 判断看护是不是比当前程序旧
	// （#359 第二期）；空表示不记录。只是记录与提示，不影响看护的任何行为。
	Version string
	// Refresh 是接力的钩子（#359 第二期 A2）：看护发现清单里的程序换过，就在重启点把自己换成新程序（设计见 refresh.go）；
	// nil 表示不启用：不亮 CapRefresh、不检查程序文件，行为与以前完全一致。
	Refresh *RefreshHooks
}

func (o Options) withDefaults() Options {
	if o.StopTimeout <= 0 {
		o.StopTimeout = 10 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// action 是一轮观察的结果。
type action int

const (
	actExited  action = iota // 子进程自己退出了（或者等够了退避）：按退避重新拉起
	actRestart               // 用户要求重启：马上重新拉起，不等退避
	actStop                  // 要退出看护
)

type supervisor struct {
	ref          Ref
	manifestPath string
	m            Manifest
	opt          Options
	log          *logWriter
	backoff      Backoff
	st           State

	upd      *updaterRun // 正在运行的升级器侧子进程（#359）；没有时为 nil
	updRerun bool        // 这一轮升级请求已经补跑过一次：升级器再次异常结束时不再补跑，免得无休止地重拉

	// 接力（#359 第二期 A2，见 refresh.go / handoff_linux.go）。
	lock        *instanceLock           // 本实例的单实例锁；接力时它的文件描述符传给新看护
	in          *handoffIn              // 本看护是接力出来的新看护时有值：继承来的锁与两条管道
	token       string                  // 本看护启动时清单里程序文件的令牌；之后令牌变了才有接力的可能
	failedToken string                  // 已经确认不能接力的令牌（自检没过、接力失败）：不再重试
	cand        *refreshCand            // 自检通过、等着在重启点接力的候选
	chk         chan refreshCheckResult // 正在后台跑的接力自检；没有时为 nil
	handoffs    []time.Time             // 近一小时内的接力时刻（同时写进状态文件）
	guardLogged bool                    // 「接力太频繁」的提示已经说过：不重复刷日志
	usr2        bool                    // 接力等待期间收到过 SIGUSR2（升级器请求）：等接力有了结果再处理
	handedOff   bool                    // 职责已经交给新看护：退出时不删状态文件、不碰子进程记录
}

// Run 运行看护，直到 ctx 取消、收到 SIGTERM / SIGINT（停止子进程后返回 nil）或出现无法继续的错误。
// SIGUSR1 = 重启子进程；SIGHUP 忽略（看护是后台服务，关掉终端不该停它）。同一个状态目录里同一时刻只能有一个看护（ErrAlreadyRunning）。
func Run(ctx context.Context, manifestPath string, opt Options) error {
	opt = opt.withDefaults()
	abs, err := filepath.Abs(manifestPath)
	if err != nil {
		return err
	}
	m, err := ReadManifest(abs)
	if err != nil {
		return err
	}
	ref := m.Ref()
	var (
		lock *instanceLock
		in   *handoffIn
	)
	if v, ok := os.LookupEnv(EnvHandoff); ok {
		// 本进程是旧看护拉起来接力的新看护：锁不是抢来的，是旧看护递过来的。变量读到就删：它不能传给本进程拉起的任何子进程，
		// 否则 Agent 自己再起一个看护时会被误认成接力。
		_ = os.Unsetenv(EnvHandoff)
		if in, err = adoptHandoff(ref, v); err != nil {
			return fmt.Errorf("无法接手旧看护递过来的实例：%w", err)
		}
		lock = in.lock
	} else if lock, err = acquireLock(ref); err != nil {
		return err
	}
	defer lock.release()

	logw, err := openLog(ref.LogPath(), opt.LogMaxBytes)
	if err != nil {
		return fmt.Errorf("无法打开日志文件 %s：%w", ref.LogPath(), err)
	}
	defer logw.Close()

	s := &supervisor{ref: ref, manifestPath: abs, m: m, opt: opt, log: logw, backoff: opt.Backoff, lock: lock, in: in}
	return s.run(ctx)
}

func (s *supervisor) logf(format string, args ...any) {
	fmt.Fprintf(s.log, "%s [supervise] %s\n", s.opt.Now().UTC().Format("2006-01-02T15:04:05Z"), fmt.Sprintf(format, args...))
}

func (s *supervisor) save() {
	if err := writeState(s.ref, s.st); err != nil {
		s.logf("写状态文件失败：%v", err)
	}
}

func (s *supervisor) run(ctx context.Context) error {
	sigs := make(chan os.Signal, 16)
	// SIGUSR2 一律接住：它的默认动作是结束进程，而升级器请求（#359）就是用它送达的——没启用通道时也只能忽略，不能被它带走。
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGUSR1, syscall.SIGUSR2)
	defer signal.Stop(sigs)

	self := os.Getpid()
	ticks, _ := procStart(self)
	if s.in != nil {
		// 接力来的：把旧看护记下的接力时刻读回来，防循环的计数要跨进程。必须在下面第一次写状态文件之前读。
		if prev, ok := ReadState(s.ref); ok {
			s.handoffs = pruneHandoffs(prev.Handoffs, s.opt.Now())
		}
	}
	s.st = State{SupervisorPID: self, SupervisorStart: ticks, StartedAt: s.opt.Now().UTC(), Version: s.opt.Version, Handoffs: slices.Clone(s.handoffs)}
	s.token = s.programToken()
	s.refreshCaps()
	if s.in != nil {
		s.logf("看护启动（pid %d，服务 %s，接力自旧看护 pid %d），清单 %s", self, s.ref.Name, s.in.from, s.manifestPath)
	} else {
		s.logf("看护启动（pid %d，服务 %s），清单 %s", self, s.ref.Name, s.manifestPath)
	}
	if s.opt.Version != "" {
		s.logf("看护程序版本：%s", s.opt.Version)
	}
	switch {
	case s.st.HasCap(CapUpdater):
		s.logf("升级器通道：已启用（能力 %s）", CapUpdater)
	case s.updaterEnabled():
		s.logf("升级器通道：已启用，但这份清单（服务 %s）不支持由看护拉起升级器，不亮能力", s.ref.Name)
	}
	switch {
	case s.st.HasCap(CapRefresh):
		s.logf("看护接力：已启用（能力 %s）", CapRefresh)
	case s.opt.Refresh != nil:
		s.logf("看护接力：已启用，但这份清单（服务 %s）不接力，不亮能力", s.ref.Name)
	}
	s.reapStale()
	s.reapStaleUpdater()
	s.save() // 状态文件写好 = 看护就绪（信号处理已经装好）
	defer func() {
		if s.handedOff {
			// 职责已经交给新看护：状态文件与子进程记录现在是它的，这里一个字也不能动。
			s.logf("看护退出（职责已交给新的看护）")
			return
		}
		s.logf("看护退出")
		_ = os.Remove(s.ref.StatePath())
		removeChild(s.ref)
	}()
	defer s.stopUpdater() // 后注册先执行：先收拾升级器，再删状态文件
	if s.in != nil && !s.confirmHandoff(ctx, sigs) {
		return nil
	}
	s.recoverUpdaterAtStart()

	for first := true; ; first = false {
		if !first {
			s.st.Restarts++
		}
		s.reloadManifest()
		// 重启点（子进程不在运行）：清单里的程序换过的话，在这里把看护换成新程序（#359 第二期 A2）。
		switch s.maybeRefresh(ctx, sigs) {
		case refreshHandedOff, refreshStop:
			return nil
		}
		cmd, err := s.start()
		var act action
		var ranFor time.Duration
		if err != nil {
			s.st.ChildPID, s.st.ChildStart = 0, 0
			s.st.LastError = err.Error()
			s.logf("拉起失败：%v", err)
		} else {
			act, ranFor = s.watch(ctx, sigs, cmd)
			if act == actStop {
				return nil
			}
		}
		if act == actRestart {
			s.backoff.Reset()
			continue
		}
		wait := s.backoff.Next(ranFor)
		s.st.RetryAt = s.opt.Now().UTC().Add(wait)
		s.save()
		s.logf("%s后重新拉起", FormatDuration(wait))
		switch s.sleep(ctx, sigs, wait) {
		case actStop:
			return nil
		case actRestart:
			s.backoff.Reset()
		}
	}
}

// reloadManifest 重新读清单：重新安装改了参数、升级换了程序，下一次拉起就用新的。读不了就沿用上一份（只记日志）。
func (s *supervisor) reloadManifest() {
	m, err := ReadManifest(s.manifestPath)
	if err != nil {
		s.logf("重新读取清单失败，沿用上一份：%v", err)
		return
	}
	if m.Ref() != s.ref {
		s.logf("清单里的服务名或状态目录变了（%s → %s）；这需要停掉看护后重新启动才会生效，本次沿用原来的", s.ref.Name, m.Name)
		m.Name, m.StateDir = s.ref.Name, s.ref.StateDir
	}
	s.m = m
	s.refreshCaps() // 清单变了（重新安装）：能不能由看护拉起升级器要跟着重新判断
}

func (s *supervisor) start() (*exec.Cmd, error) {
	argv := s.m.Argv
	cmd := exec.Command(argv[0], argv[1:]...)
	// 数据目录以清单为准（#370 F1）：子进程不读清单，不补这一项的话，同一份清单换个身份启动就会换一个数据目录、冒出第二个身份。
	env, note := childEnv(os.Environ(), argv, s.m.DataDir)
	if env != nil {
		cmd.Env = env
	}
	if note != "" {
		s.logf("%s", note)
	}
	// 通道启用时，在子进程的环境里写明「我是哪个看护」，Agent 凭它找到该把升级交给谁（#359）。
	if env := s.updaterEnv(cmd.Env); env != nil {
		cmd.Env = env
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // 自成一个进程组：停止时整组一起结束
	cmd.Stdout, cmd.Stderr = s.log, s.log
	cmd.WaitDelay = 3 * time.Second // 子进程的孙进程若攥着输出管道不放，不能让 Wait 永远卡住
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ticks, _ := procStart(cmd.Process.Pid)
	if err := writeChild(s.ref, childRecord{PID: cmd.Process.Pid, Start: ticks, Argv0: argv[0]}); err != nil {
		s.logf("写子进程记录失败：%v", err)
	}
	s.st.ChildPID, s.st.ChildStart, s.st.ChildStartedAt = cmd.Process.Pid, ticks, s.opt.Now().UTC()
	s.st.RetryAt, s.st.LastError = time.Time{}, ""
	s.save()
	s.logf("已拉起 %s（pid %d）：%s", s.ref.Name, cmd.Process.Pid, argv[0])
	return cmd, nil
}

// watch 等子进程退出，或者等到重启 / 停止的请求。
func (s *supervisor) watch(ctx context.Context, sigs <-chan os.Signal, cmd *exec.Cmd) (action, time.Duration) {
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	began := s.opt.Now()
	for {
		select {
		case err := <-exited:
			s.childGone(err)
			return actExited, s.opt.Now().Sub(began)
		case err := <-s.updDone():
			s.onUpdaterExit(err, true)
			s.afterUpdaterExit(err)
		case r := <-s.chkDone():
			if s.acceptCheck(r) {
				// 升级换过程序、而看护比它旧：把重启点造出来——子进程像收到重启请求那样重启一次，循环顶部随即接力。
				s.logf("升级完成，看护比当前程序旧：重启一次 %s，在重启点换成新程序", s.ref.Name)
				s.terminate(cmd, exited)
				return actRestart, 0
			}
		case <-s.updTimeout():
			s.onUpdaterTimeout()
		case sig := <-sigs:
			switch sig {
			case syscall.SIGHUP:
				continue
			case syscall.SIGUSR2:
				s.onUpdaterSignal()
				continue
			case syscall.SIGUSR1:
				s.logf("收到重启请求：停止当前的子进程（pid %d）后马上重新拉起", cmd.Process.Pid)
				s.terminate(cmd, exited)
				return actRestart, 0
			default:
				s.logf("收到 %v：停止子进程后退出看护", sig)
				s.terminate(cmd, exited)
				return actStop, 0
			}
		case <-ctx.Done():
			s.logf("收到停止请求：停止子进程后退出看护")
			s.terminate(cmd, exited)
			return actStop, 0
		}
	}
}

// sleep 等退避时间；期间重启请求立刻返回 actRestart，停止请求返回 actStop，等够了返回 actExited。
func (s *supervisor) sleep(ctx context.Context, sigs <-chan os.Signal, d time.Duration) action {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return actExited
		case err := <-s.updDone():
			s.onUpdaterExit(err, true)
			s.afterUpdaterExit(err)
		case r := <-s.chkDone():
			if s.acceptCheck(r) {
				// 子进程本来就没在运行（退避等待中）：不必再等，马上回到循环顶部接力。
				s.logf("升级完成，看护比当前程序旧：不再等待退避，马上在重启点换成新程序")
				return actRestart
			}
		case <-s.updTimeout():
			s.onUpdaterTimeout()
		case sig := <-sigs:
			switch sig {
			case syscall.SIGHUP:
				continue
			case syscall.SIGUSR2:
				s.onUpdaterSignal()
				continue
			case syscall.SIGUSR1:
				s.logf("收到重启请求：不再等待退避，马上重新拉起")
				return actRestart
			default:
				s.logf("收到 %v：退出看护", sig)
				return actStop
			}
		case <-ctx.Done():
			s.logf("收到停止请求：退出看护")
			return actStop
		}
	}
}

// terminate 先让子进程所在的整个进程组优雅退出（SIGTERM），超时再强杀（SIGKILL）。
func (s *supervisor) terminate(cmd *exec.Cmd, exited <-chan error) {
	pgid := cmd.Process.Pid
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	select {
	case err := <-exited:
		s.childGone(err)
		return
	case <-time.After(s.opt.StopTimeout):
	}
	s.logf("子进程在 %s内没有退出，强制结束", FormatDuration(s.opt.StopTimeout))
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	select {
	case err := <-exited:
		s.childGone(err)
	case <-time.After(5 * time.Second):
		s.logf("子进程对强制结束也没有响应（可能卡在内核里），不再等待")
	}
}

func (s *supervisor) childGone(err error) {
	text := describeExit(err)
	s.logf("%s（pid %d）已退出：%s", s.ref.Name, s.st.ChildPID, text)
	s.st.LastExit, s.st.LastExitAt = text, s.opt.Now().UTC()
	s.st.ChildPID, s.st.ChildStart = 0, 0
	removeChild(s.ref)
	s.save()
}

// describeExit 把 Wait 的结果写成人话。WaitDelay 到期（孙进程还攥着管道）不算子进程异常。
func describeExit(err error) string {
	var ee *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		return "正常退出（exit status 0）"
	case errors.As(err, &ee):
		return ee.String()
	default:
		return err.Error()
	}
}

// reapStale 清掉上一个看护被 kill -9 之后留下的孤儿子进程，免得新的看护再拉起一个，两个 Agent 抢同一个连接。
// 只认「进程号 + 启动时刻」都对得上的进程，绝不会误杀被回收了进程号的别人。
func (s *supervisor) reapStale() {
	rec, ok := readChild(s.ref)
	if !ok {
		return
	}
	defer removeChild(s.ref)
	if !sameProcess(rec.PID, rec.Start) {
		return
	}
	s.logf("发现上一个看护留下的孤儿子进程（pid %d），先结束它", rec.PID)
	_ = syscall.Kill(-rec.PID, syscall.SIGTERM)
	_ = syscall.Kill(rec.PID, syscall.SIGTERM)
	deadline := time.Now().Add(s.opt.StopTimeout)
	for time.Now().Before(deadline) {
		if !sameProcess(rec.PID, rec.Start) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.logf("孤儿子进程在 %s内没有退出，强制结束", FormatDuration(s.opt.StopTimeout))
	_ = syscall.Kill(-rec.PID, syscall.SIGKILL)
	_ = syscall.Kill(rec.PID, syscall.SIGKILL)
}
