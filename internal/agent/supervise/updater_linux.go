//go:build linux

package supervise

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"time"
)

// 升级器通道的 Linux 实现（设计与原因见 updater.go 开头的说明）。

// ErrNoUpdaterCap 表示看护没有亮出升级器能力：它是引入这条通道之前的旧程序，或者这个构建没有启用通道，
// 或者它是会话守护之类不接受升级器请求的看护。
var ErrNoUpdaterCap = errors.New("看护没有亮出升级器能力（旧版本的看护、没有启用，或不是 Agent 的看护）")

// ErrNotSupervisorChild 表示调用方不是这个看护直接拉起的子进程：升级请求只接受 Agent 自己发出的。
var ErrNotSupervisorChild = errors.New("本进程不是这个看护直接拉起的子进程")

// killFn 是发信号的入口，只为让测试能模拟「通知看护失败」与「升级器对强杀也没有响应」两种几乎造不出来的情形；
// 生产里始终是 syscall.Kill。只有 RequestUpdater、超时处理（onUpdaterTimeout）、Restart（要能模拟「看护恰好接力走了」）与 Stop 发出的
// SIGTERM（要能数出发了几次）经过它，别处直接用 syscall.Kill。
var killFn = syscall.Kill

// updaterReady 判断能不能把升级交给 ref 这个看护：它在运行、亮了 CapUpdater；parentPID > 0 时它还必须正是这个进程号
// （Agent 用自己的父进程号：不是看护直接拉起的就不发信号）。返回看到的状态，供调用方取看护的进程号。
func updaterReady(ref Ref, parentPID int) (Status, error) {
	st := Check(ref)
	switch {
	case st.Err != nil:
		return st, fmt.Errorf("读不到看护的状态：%w", st.Err)
	case st.Starting:
		return st, errors.New("看护刚启动，状态还没写好，稍后再试")
	case !st.Running:
		return st, ErrNotRunning
	case !st.HasCap(CapUpdater):
		return st, ErrNoUpdaterCap
	case parentPID > 0 && st.SupervisorPID != parentPID:
		return st, ErrNotSupervisorChild
	}
	return st, nil
}

// UpdaterReady 报告能不能把升级交给 ref 这个看护（见 updaterReady）；返回 nil 表示可以。
// 旧看护收到 SIGUSR2 会直接退出（默认动作），所以任何发信号的一方都必须先过这一关。
func UpdaterReady(ref Ref, parentPID int) error {
	_, err := updaterReady(ref, parentPID)
	return err
}

// RequestUpdater 把一次升级交给 ref 这个看护：先过 UpdaterReady，再写请求文件，最后发 SIGUSR2。
// 返回 nil 只表示请求已经送达，看护有没有真的拉起升级器要看升级器自己的认领（internal/agent 的 WaitUpgradeClaim）。
// 发信号失败时撤掉请求文件，免得它躺在那里被后来的信号误用。
func RequestUpdater(ref Ref, job string, parentPID int, now time.Time) error {
	if parentPID <= 0 {
		return errors.New("需要给出看护的进程号（Agent 的父进程）")
	}
	st, err := updaterReady(ref, parentPID)
	if err != nil {
		return err
	}
	if err := WriteUpdaterRequest(ref, job, now); err != nil {
		return fmt.Errorf("无法写下升级器请求：%w", err)
	}
	if err := killFn(st.SupervisorPID, syscall.SIGUSR2); err != nil {
		RemoveUpdaterRequest(ref)
		return fmt.Errorf("无法通知看护（pid %d）：%w", st.SupervisorPID, err)
	}
	return nil
}

// readUpdaterRequest 读并校验请求文件：必须是普通文件（不跟随符号链接）、本用户所有、别的用户不可写，大小与内容见 ParseUpdaterRequest。
// 状态目录通常只有本用户能写；这里再核对一遍，是因为请求会让看护去执行一条由清单推出的命令，值得多一层防护。
func readUpdaterRequest(ref Ref, now time.Time) (UpdaterRequest, error) {
	path := ref.RequestPath()
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return UpdaterRequest{}, fmt.Errorf("读不到请求文件：%w", err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return UpdaterRequest{}, fmt.Errorf("读不到请求文件的属性：%w", err)
	}
	if !info.Mode().IsRegular() {
		return UpdaterRequest{}, errors.New("请求文件不是普通文件")
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return UpdaterRequest{}, fmt.Errorf("请求文件的所有者（uid %d）不是运行看护的用户", st.Uid)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return UpdaterRequest{}, fmt.Errorf("请求文件的权限 %v 允许别的用户写入", info.Mode().Perm())
	}
	data, err := readRequestData(f)
	if err != nil {
		return UpdaterRequest{}, fmt.Errorf("读取请求文件失败：%w", err)
	}
	return ParseUpdaterRequest(data, now)
}

// readRequestData 读请求内容，最多读 updaterRequestMaxSize+1 字节：多出的那一个字节足以让 ParseUpdaterRequest 判「大小不对」，
// 又不会因为有人在状态目录里放了个超大文件（或接了个读不完的设备）就把看护拖在这里。
func readRequestData(r io.Reader) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, updaterRequestMaxSize+1))
}

// updaterRun 是看护手里的一个升级器侧子进程。
type updaterRun struct {
	cmd   *exec.Cmd
	done  chan error // cmd.Wait 的结果（带缓冲，放弃跟踪之后也不会卡住等待的协程）
	timer *time.Timer
	stage int // 0 运行中；1 已发 SIGTERM；2 已发 SIGKILL
	why   string
}

func (s *supervisor) updaterEnabled() bool { return s.opt.Updater != nil && s.opt.Updater.Argv != nil }

// updaterArgv 返回按当前清单推出的升级器命令行；通道没启用、或这份清单不支持时 ok 为 false。
func (s *supervisor) updaterArgv() ([]string, bool) {
	if !s.updaterEnabled() {
		return nil, false
	}
	argv, ok := s.opt.Updater.Argv(s.m)
	if !ok || len(argv) == 0 {
		return nil, false
	}
	return argv, true
}

func (s *supervisor) updaterPending() bool {
	h := s.opt.Updater
	return h != nil && h.Pending != nil && h.Pending(s.m.DataDir)
}

// refreshCaps 按当前清单更新亮出的能力；有变化时返回 true。
func (s *supervisor) refreshCaps() bool {
	var caps []string
	if _, ok := s.updaterArgv(); ok {
		caps = append(caps, CapUpdater)
	}
	if _, ok := s.refreshArgv(); ok {
		caps = append(caps, CapRefresh) // 会接力的看护（#359 第二期 A2）
	}
	if slices.Equal(caps, s.st.Caps) {
		return false
	}
	s.st.Caps = caps
	return true
}

// updaterEnv 在子进程的环境里加上「我是哪个看护」；通道没启用、或这份清单不支持时返回 nil（子进程环境照旧）。
func (s *supervisor) updaterEnv(env []string) []string {
	if _, ok := s.updaterArgv(); !ok {
		return nil
	}
	if env == nil {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+2)
	out = append(out, env...)
	// 追加在末尾：同名变量出现多次时以最后一次为准。
	return append(out, EnvStateDir+"="+s.ref.StateDir, EnvName+"="+s.ref.Name)
}

// updDone 与 updTimeout 供 watch / sleep 的 select 使用：没有升级器时返回 nil 通道（永远不会就绪）。
func (s *supervisor) updDone() <-chan error {
	if s.upd == nil {
		return nil
	}
	return s.upd.done
}

func (s *supervisor) updTimeout() <-chan time.Time {
	if s.upd == nil {
		return nil
	}
	return s.upd.timer.C
}

// onUpdaterSignal 处理 SIGUSR2：校验请求、拉起升级器。任何一步不对都只记日志，不影响 Agent。
func (s *supervisor) onUpdaterSignal() {
	if !s.updaterEnabled() {
		s.logf("收到升级器请求（SIGUSR2），但这个看护没有启用升级器通道，已忽略")
		return
	}
	argv, ok := s.updaterArgv()
	if !ok {
		s.logf("收到升级器请求，但这份清单不支持由看护拉起升级器，已忽略")
		return
	}
	req, err := readUpdaterRequest(s.ref, s.opt.Now())
	if err != nil {
		s.logf("升级器请求无效，已忽略：%v", err)
		RemoveUpdaterRequest(s.ref) // 被拒绝的请求文件不留着，免得之后的信号又把它读一遍
		return
	}
	if s.upd != nil {
		s.logf("收到升级器请求（作业 %s），但升级器（pid %d）还在运行，已忽略", req.Job, s.upd.cmd.Process.Pid)
		RemoveUpdaterRequest(s.ref)
		return
	}
	RemoveUpdaterRequest(s.ref) // 接走：同一份请求不会被第二个信号重复执行
	s.updRerun = false          // 新的一轮请求：异常结束时可以再补跑一次
	s.startUpdater(argv, "作业 "+req.Job)
}

// startUpdater 把升级器拉起来：自成进程组，输出写进看护日志，记下进程号与启动时刻。拉不起来只记日志与状态。
func (s *supervisor) startUpdater(argv []string, why string) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // 自成进程组：Agent 被重启时只结束 Agent 自己的进程组，不会连累升级器
	cmd.Stdout, cmd.Stderr = s.log, s.log
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		s.logf("拉起升级器失败（%s）：%v", why, err)
		s.st.UpdaterLastExit, s.st.UpdaterLastExitAt = "拉起失败："+err.Error(), s.opt.Now().UTC()
		s.save()
		return
	}
	ticks, _ := procStart(cmd.Process.Pid)
	if err := writeUpdater(s.ref, childRecord{PID: cmd.Process.Pid, Start: ticks, Argv0: argv[0]}); err != nil {
		s.logf("写升级器记录失败：%v", err)
	}
	s.st.UpdaterPID, s.st.UpdaterStart, s.st.UpdaterStartedAt = cmd.Process.Pid, ticks, s.opt.Now().UTC()
	s.save()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	s.upd = &updaterRun{cmd: cmd, done: done, timer: time.NewTimer(s.opt.Updater.maxRuntime()), why: why}
	s.logf("已拉起升级器（pid %d，%s）：%s", cmd.Process.Pid, why, argv[0])
}

// clearUpdater 清掉升级器的运行记录（进程已经结束，或者放弃跟踪）；text 写进状态里作为它的结局。
func (s *supervisor) clearUpdater(text string, dropRecord bool) {
	if s.upd != nil {
		s.upd.timer.Stop()
		s.upd = nil
	}
	s.st.UpdaterPID, s.st.UpdaterStart, s.st.UpdaterStartedAt = 0, 0, time.Time{}
	s.st.UpdaterLastExit, s.st.UpdaterLastExitAt = text, s.opt.Now().UTC()
	if dropRecord {
		removeUpdater(s.ref)
	}
	s.save()
}

// onUpdaterExit 处理升级器结束。异常结束（非零退出或被信号杀掉）而升级事务还没收尾时，rerun 为 true 就补跑一次：
// 事务里的程序可能处在半截状态，需要有人把它收拾到「新版本已确认」或「旧版本已还原」。每一轮请求最多补跑一次。
func (s *supervisor) onUpdaterExit(err error, rerun bool) {
	u := s.upd
	if u == nil {
		return
	}
	pid := u.cmd.Process.Pid
	text := describeExit(err)
	s.logf("升级器（pid %d，%s）已退出：%s", pid, u.why, text)
	s.clearUpdater(text, true)
	abnormal := err != nil && !errors.Is(err, exec.ErrWaitDelay)
	if !rerun || !abnormal || s.updRerun || !s.updaterPending() {
		return
	}
	argv, ok := s.updaterArgv()
	if !ok {
		return
	}
	s.updRerun = true
	s.logf("升级器没有正常结束，升级事务还没收尾：再拉起一次升级器接手")
	s.startUpdater(argv, "补跑")
}

// onUpdaterTimeout 在升级器超过 MaxRuntime 之后分三步收拾：先 SIGTERM 它的进程组，StopTimeout 后 SIGKILL，再等 5 秒仍不退就放弃跟踪。
func (s *supervisor) onUpdaterTimeout() {
	u := s.upd
	if u == nil {
		return
	}
	pid := u.cmd.Process.Pid
	switch u.stage {
	case 0:
		s.logf("升级器（pid %d）已运行超过 %s，结束它", pid, FormatDuration(s.opt.Updater.maxRuntime()))
		_ = killFn(-pid, syscall.SIGTERM)
		u.stage = 1
		u.timer.Reset(s.opt.StopTimeout)
	case 1:
		s.logf("升级器在 %s内没有退出，强制结束", FormatDuration(s.opt.StopTimeout))
		_ = killFn(-pid, syscall.SIGKILL)
		u.stage = 2
		u.timer.Reset(5 * time.Second)
	default:
		// 对强制结束也没有响应（可能卡在内核里）：不再等它，也不再用它挡着后面的请求；记录文件留着，下一个看护启动时再清。
		s.logf("升级器（pid %d）对强制结束也没有响应，不再跟踪", pid)
		s.clearUpdater("无法结束，已放弃跟踪", false)
	}
}

// stopUpdater 在看护退出之前收拾升级器：先给它 Grace 的时间自己结束（一次升级进行到一半被打断比多等几秒糟得多），
// 到点 SIGTERM 它的进程组，再等 StopTimeout，仍不退就 SIGKILL。不补跑：看护马上要退出了。
func (s *supervisor) stopUpdater() {
	u := s.upd
	if u == nil {
		return
	}
	pid := u.cmd.Process.Pid
	grace := s.opt.Updater.grace()
	s.logf("看护要退出，升级器（pid %d）还在运行，最多再等它 %s", pid, FormatDuration(grace))
	finish := func(err error) { s.onUpdaterExit(err, false) }
	select {
	case err := <-u.done:
		finish(err)
		return
	case <-time.After(grace):
	}
	s.logf("升级器在 %s内没有结束，结束它", FormatDuration(grace))
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case err := <-u.done:
		finish(err)
		return
	case <-time.After(s.opt.StopTimeout):
	}
	s.logf("升级器在 %s内没有退出，强制结束", FormatDuration(s.opt.StopTimeout))
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	select {
	case err := <-u.done:
		finish(err)
	case <-time.After(5 * time.Second):
		s.logf("升级器对强制结束也没有响应（可能卡在内核里），不再等待")
	}
}

// recoverUpdaterAtStart 在看护启动时检查有没有没收尾的升级事务：有就拉起升级器接手。
// 它与随后拉起的 Agent 并行，不等：Agent 自己的启动恢复读的是同一份事务日志、用的是同一套恢复逻辑，
// 重启恢复交给谁、谁先到都得到同一个结论；若让 Agent 等升级器收拾完（最长要几分钟）才启动，反而白白多离线一段。
func (s *supervisor) recoverUpdaterAtStart() {
	argv, ok := s.updaterArgv()
	if !ok || !s.updaterPending() {
		return
	}
	s.logf("发现没有收尾的升级事务：拉起升级器接手收尾")
	s.updRerun = true
	s.startUpdater(argv, "启动补跑")
}

// reapStaleUpdater 清掉上一个看护被 kill -9 之后留下的孤儿升级器。只认「进程号 + 启动时刻」都对得上的进程。
// 升级器若恰好在升级途中被清掉，事务会留在半截状态；recoverUpdaterAtStart 与 Agent 的启动恢复随后会把它收拾好。
func (s *supervisor) reapStaleUpdater() {
	rec, ok := readUpdater(s.ref)
	if !ok {
		return
	}
	defer removeUpdater(s.ref)
	if !sameProcess(rec.PID, rec.Start) {
		return
	}
	s.logf("发现上一个看护留下的孤儿升级器（pid %d），先结束它", rec.PID)
	_ = syscall.Kill(-rec.PID, syscall.SIGTERM)
	_ = syscall.Kill(rec.PID, syscall.SIGTERM)
	deadline := time.Now().Add(s.opt.StopTimeout)
	for time.Now().Before(deadline) {
		if !sameProcess(rec.PID, rec.Start) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.logf("孤儿升级器在 %s内没有退出，强制结束", FormatDuration(s.opt.StopTimeout))
	_ = syscall.Kill(-rec.PID, syscall.SIGKILL)
	_ = syscall.Kill(rec.PID, syscall.SIGKILL)
}
