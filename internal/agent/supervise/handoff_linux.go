//go:build linux

package supervise

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 看护接力的 Linux 实现（设计与原因见 refresh.go 开头的说明）。

// 接力时旧看护交给新看护的三个文件描述符（exec 的 ExtraFiles 从 3 开始编号）。
const (
	handoffLockFD  = 3 // 单实例锁：同一个打开的文件描述，内核里的 flock 跟着它走，所以锁自始至终没有空档
	handoffReadyFD = 4 // 就绪管道的写端：新看护写一个字节告诉旧看护「我就绪了」
	handoffGateFD  = 5 // 放行管道的读端：旧看护收到就绪后写一个字节（或直接关闭）告诉新看护「可以拉子进程了」

	handoffReadyByte = 'R'
	handoffGoByte    = 'G'

	handoffKillWait = 3 * time.Second // 杀掉没能就绪的新看护之后，最多等它被收走多久
)

var (
	// handoffGateTimeout 是新看护就绪之后最多等旧看护放行多久；变量只为测试能缩短它。
	handoffGateTimeout = 10 * time.Second
	// handoffCheckSlack 是接力自检的硬性上限比 CheckTimeout 多出的余量（钩子不理会 ctx 时也不能把看护卡死）；变量只为测试能缩短它。
	handoffCheckSlack = 2 * time.Second
	// getpid 只用于「本进程是不是 1 号进程」的判断；变量只为测试能扮演 1 号进程（单元测试里没法真的成为它）。
	getpid = os.Getpid
)

// refreshCand 是一份自检通过、等着在重启点接力的候选程序。
type refreshCand struct {
	token string // 程序文件的令牌
	tag   string // 它自报的版本标识
}

// refreshCheckResult 是一次接力自检的结果。
type refreshCheckResult struct {
	token string // 自检时程序文件的令牌
	tag   string
	err   error
}

// refreshOutcome 是一次接力判断的结果。
type refreshOutcome int

const (
	refreshNone      refreshOutcome = iota // 没有接力（不需要、不能、或失败了）：照常拉起子进程
	refreshHandedOff                       // 新看护已经就绪并接手：本进程什么都不要再碰，直接退出
	refreshStop                            // 判断过程中收到了停止请求：按停止处理
)

// fileToken 给程序文件打一个令牌：设备号、inode、大小、修改时间（不含路径：同一个文件换个路径指过来，还是同一份程序）。
// 升级是「写新文件再原子换名」，inode 必变；原地覆盖写会让大小或修改时间变。
// 令牌变了只说明这份程序可能换过（也可能只是内容一样的重装），换没换要靠自检里的版本标识判断。
func fileToken(path string) (string, error) {
	info, err := os.Stat(path) // 跟随符号链接：升级把链接指向了别的文件，也算换过
	if err != nil {
		return "", err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("读不到程序文件的设备号与 inode")
	}
	return fmt.Sprintf("%d:%d|%d|%d", uint64(st.Dev), uint64(st.Ino), info.Size(), info.ModTime().UnixNano()), nil
}

// programToken 返回当前清单里程序文件的令牌；读不到返回空串。
func (s *supervisor) programToken() string {
	if len(s.m.Argv) == 0 {
		return ""
	}
	tok, err := fileToken(s.m.Argv[0])
	if err != nil {
		return ""
	}
	return tok
}

// refreshableToken 返回清单里程序文件现在的令牌，以及值不值得去做接力判断：与正在运行的程序相同、已经确认不能接力的都不值得；
// 读不到程序文件（正在被换、被删了）时令牌是空串，恰好等于「还没有失败过」的空 failedToken，所以也在这里被挡掉，不必单独判断
// （两条路径上「程序文件读不到就一次自检都不做」的测试替这个巧合把关）。
func (s *supervisor) refreshableToken() (string, bool) {
	tok := s.programToken()
	return tok, tok != s.token && tok != s.failedToken
}

// pruneHandoffs 只留近一小时内的接力时刻。
func pruneHandoffs(list []time.Time, now time.Time) []time.Time {
	var out []time.Time
	for _, t := range list {
		if now.Sub(t) < time.Hour {
			out = append(out, t)
		}
	}
	return out
}

// refreshEnabled 报告这个看护有没有启用接力：给了钩子，清单里的程序是绝对路径，并且本进程不是 1 号进程
// （容器里的 1 号进程一退出整个容器就没了，没法把职责交出去）。
func (s *supervisor) refreshEnabled() bool {
	h := s.opt.Refresh
	return h != nil && h.Argv != nil && h.Check != nil && len(s.m.Argv) > 0 && filepath.IsAbs(s.m.Argv[0]) && getpid() != 1
}

// refreshArgv 返回按当前清单推出的新看护命令行；没启用、或这份清单不接力时 ok 为 false。
func (s *supervisor) refreshArgv() ([]string, bool) {
	if !s.refreshEnabled() {
		return nil, false
	}
	argv, ok := s.opt.Refresh.Argv(s.m, s.manifestPath)
	if !ok || len(argv) == 0 {
		return nil, false
	}
	return argv, true
}

// noteHandoff 把最近一次接力（或接力判断）的结局记进状态（由调用方保存）。
func (s *supervisor) noteHandoff(text string) {
	s.st.LastHandoff, s.st.LastHandoffAt = text, s.opt.Now().UTC()
}

// relaySignal 处理接力过程中收到的信号：终止类返回 true；SIGHUP 忽略；SIGUSR1 此刻没有子进程可重启，也只记一笔；
// SIGUSR2（升级器请求）记下来，等接力有了结果再处理。
func (s *supervisor) relaySignal(sig os.Signal) (stop bool) {
	switch sig {
	case syscall.SIGHUP:
	case syscall.SIGUSR1:
		s.logf("收到重启请求：此刻没有子进程在运行，接力之后会照常拉起新的")
	case syscall.SIGUSR2:
		s.usr2 = true
	default:
		s.logf("收到 %v：停止接力，退出看护", sig)
		return true
	}
	return false
}

// startRefreshCheck 在后台对清单里的程序做接力前自检；结果从 s.chk 送出。已经有一次在跑就不再起。
func (s *supervisor) startRefreshCheck(tok string) {
	if s.chk != nil {
		return
	}
	h := s.opt.Refresh
	m := s.m // 清单整个替换、从不原地修改：自检期间 reloadManifest 不会影响这份拷贝
	ch := make(chan refreshCheckResult, 1)
	s.chk = ch
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), h.checkTimeout())
		defer cancel()
		tag, err := h.Check(ctx, m)
		ch <- refreshCheckResult{token: tok, tag: tag, err: err}
	}()
}

// chkDone 供 watch / sleep 的 select 使用：没有自检在跑时 s.chk 是 nil 通道，在 select 里永远不会就绪。
func (s *supervisor) chkDone() <-chan refreshCheckResult { return s.chk }

// acceptCheck 处理一次自检的结果；返回 true 表示这份程序值得接力（候选已记下），调用方应当尽快走到重启点。
func (s *supervisor) acceptCheck(r refreshCheckResult) bool {
	s.chk = nil
	switch {
	case r.err != nil:
		s.failedToken = r.token
		s.logf("接力自检没有通过，这份程序不再尝试接力：%v", r.err)
		s.noteHandoff("没有接力：新程序没有通过接力自检（" + briefError(r.err) + "）")
		s.save()
		return false
	case r.tag != "" && r.tag == s.opt.Version:
		// 程序文件换过，但版本标识与自己完全相同（内容一样的重装、升级失败后还原）：不需要接力，记下新令牌免得反复检查。
		s.token = r.token
		s.logf("程序文件换过，但版本没有变化（%s）：不需要接力", r.tag)
		return false
	}
	s.cand = &refreshCand{token: r.token, tag: r.tag}
	return true
}

// afterUpdaterExit 在升级器结束之后判断要不要造一个重启点：只有正常结束（升级已经收尾、验证窗口已经关闭）、清单里的程序换过、
// 又没有新的升级在进行时，才去做接力前自检（后台，不挡 Agent 与信号）；自检通过由 acceptCheck 让 watch / sleep 走到重启点。
// 异常结束的升级器不在这里接力，等下一个自然的重启点。
func (s *supervisor) afterUpdaterExit(err error) {
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return
	}
	if s.upd != nil || s.updaterPending() {
		return
	}
	if _, ok := s.refreshArgv(); !ok { // 没启用接力、或这份清单不接力：到此为止，连程序文件都不去看
		return
	}
	if tok, ok := s.refreshableToken(); ok {
		s.startRefreshCheck(tok)
	}
}

// awaitCheck 等对 tok 这份程序的接力自检出结果（没有在跑就起一个），期间照常响应停止请求。
// 自检有硬性上限（钩子不理会 ctx 也不能把看护卡在这里）；超时按「没通过」处理。
func (s *supervisor) awaitCheck(ctx context.Context, sigs <-chan os.Signal, tok string) (refreshCheckResult, refreshOutcome) {
	limit := time.NewTimer(s.opt.Refresh.checkTimeout() + handoffCheckSlack)
	defer limit.Stop()
	for {
		s.startRefreshCheck(tok) // 已经有一次在跑就什么都不做
		select {
		case r := <-s.chk:
			s.chk = nil
			if r.token != tok {
				continue // 后台那次自检是对更早的程序做的：作废，对现在这份重来
			}
			return r, refreshNone
		case <-limit.C:
			s.chk = nil
			return refreshCheckResult{token: tok, err: errors.New("自检没有在时限内返回")}, refreshNone
		case sig := <-sigs:
			if s.relaySignal(sig) {
				return refreshCheckResult{}, refreshStop
			}
		case <-ctx.Done():
			s.logf("收到停止请求：停止接力，退出看护")
			return refreshCheckResult{}, refreshStop
		}
	}
}

// guardAllows 是防循环：近一小时内接力（含失败的尝试）已经达到上限就暂停。
func (s *supervisor) guardAllows(now time.Time) bool {
	s.handoffs = pruneHandoffs(s.handoffs, now)
	limit := s.opt.Refresh.maxPerHour()
	if len(s.handoffs) < limit {
		s.guardLogged = false
		return true
	}
	if !s.guardLogged {
		s.guardLogged = true
		s.logf("近一小时内已经接力 %d 次（上限 %d 次），暂停接力以防循环；之后的重启点再试", len(s.handoffs), limit)
		s.noteHandoff(fmt.Sprintf("暂停接力：近一小时内已经接力 %d 次（上限 %d 次）", len(s.handoffs), limit))
		s.save()
	}
	return false
}

// maybeRefresh 在重启点（子进程不在运行）判断要不要把看护换成清单里的新程序。
// 返回 refreshHandedOff 表示新看护已经就绪并接手，调用方必须直接退出；refreshStop 表示期间收到了停止请求。
func (s *supervisor) maybeRefresh(ctx context.Context, sigs <-chan os.Signal) (out refreshOutcome) {
	if s.upd != nil || s.updaterPending() {
		return refreshNone
	}
	argv, ok := s.refreshArgv() // 没启用接力、或这份清单不接力：到此为止，连程序文件都不去看
	if !ok {
		return refreshNone
	}
	tok, ok := s.refreshableToken()
	if !ok {
		return refreshNone
	}
	defer func() {
		// 等待期间收到过升级器请求：接力没有成功（成功的话请求文件留给新看护）就照常处理。
		if out == refreshNone && s.usr2 {
			s.usr2 = false
			s.onUpdaterSignal()
		}
	}()

	cand := s.cand
	if cand == nil || cand.token != tok {
		r, o := s.awaitCheck(ctx, sigs, tok)
		if o != refreshNone {
			return o
		}
		if !s.acceptCheck(r) {
			return refreshNone
		}
		if s.upd != nil || s.updaterPending() { // 自检期间升级器被拉起来了：重启点已经不在
			return refreshNone
		}
		cand = s.cand
	}
	return s.relay(ctx, sigs, argv, tok, cand.tag)
}

// relay 拉起新看护并等它就绪；成功时旧看护（本进程）只剩「退出」这一件事。
func (s *supervisor) relay(ctx context.Context, sigs <-chan os.Signal, argv []string, tok, tag string) refreshOutcome {
	now := s.opt.Now()
	if !s.guardAllows(now) {
		return refreshNone
	}
	// 先记账再动手：新看护读状态文件里的记录继续计数，失败的尝试也算一次。
	s.handoffs = append(s.handoffs, now.UTC())
	s.st.Handoffs = slices.Clone(s.handoffs)
	s.save()

	from := s.opt.Version
	if from == "" {
		from = "未记录版本"
	}
	s.logf("看护比当前程序旧（%s → %s）：在重启点接力给新程序（%s）", from, tag, s.m.Argv[0])
	res, pid, why := s.spawnNew(ctx, sigs, argv, s.opt.Refresh.readyTimeout())
	switch res {
	case relayReady:
		s.handedOff = true
		s.logf("接力完成：新看护（pid %d）已就绪并接手，本看护（pid %d）退出；单实例锁没有松开", pid, os.Getpid())
		return refreshHandedOff
	case relayStopped:
		return refreshStop
	}
	s.failedToken, s.cand = tok, nil
	s.logf("接力失败：%s；继续由本看护运行，这份程序不再尝试接力", why)
	s.noteHandoff("接力失败（" + why + "），继续由旧看护运行")
	s.save() // 新看护若写过状态文件，这里把它改回自己的
	return refreshNone
}

type relayResult int

const (
	relayReady   relayResult = iota // 新看护就绪，已放行
	relayFailed                     // 新看护没能就绪（已经杀掉并收走）
	relayStopped                    // 等待期间收到停止请求（新看护已经杀掉并收走）
)

// spawnNew 拉起新看护并等它的就绪信号。就绪之前的任何失败都会杀掉新看护的整个进程组并等它被收走，
// 所以返回失败 / 停止时，世上只剩旧看护，锁与状态都还是它的。
func (s *supervisor) spawnNew(ctx context.Context, sigs <-chan os.Signal, argv []string, timeout time.Duration) (relayResult, int, string) {
	readyR, readyW, err := os.Pipe()
	if err != nil {
		return relayFailed, 0, "无法创建就绪管道：" + err.Error()
	}
	defer readyR.Close()
	gateR, gateW, err := os.Pipe()
	if err != nil {
		_ = readyW.Close()
		return relayFailed, 0, "无法创建放行管道：" + err.Error()
	}
	defer gateW.Close()
	// 新看护自己的启动报错（只有它起来之前才会有）落在这个文件里，与 Start 一样：不用管道，免得本进程退出后它写 stderr 吃到 SIGPIPE。
	errFile, err := os.OpenFile(s.ref.StartErrPath(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		_ = readyW.Close()
		_ = gateR.Close()
		return relayFailed, 0, "无法打开启动报错文件：" + err.Error()
	}
	defer errFile.Close()

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), EnvHandoff+"=from="+strconv.Itoa(os.Getpid()))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, errFile
	// ExtraFiles 的第 i 项成为新进程的第 3+i 号描述符：锁 3、就绪管道写端 4、放行管道读端 5。
	cmd.ExtraFiles = []*os.File{s.lock.f, readyW, gateR}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // 自成会话：旧看护退出、终端关闭都不会牵连它
	err = cmd.Start()
	// 本进程手里交给对方的两端不再需要：新看护崩了，读端才能看到 EOF。
	_ = readyW.Close()
	_ = gateR.Close()
	if err != nil {
		return relayFailed, 0, "无法拉起新看护：" + err.Error()
	}
	pid := cmd.Process.Pid
	s.logf("已拉起新看护（pid %d），等它就绪（最多 %s）", pid, FormatDuration(timeout))
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	ready := make(chan error, 1)
	go func() {
		var b [1]byte
		_, err := io.ReadFull(readyR, b[:])
		if err == nil && b[0] != handoffReadyByte {
			err = fmt.Errorf("就绪信号不对（%#x）", b[0])
		}
		ready <- err
	}()
	kill := func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = syscall.Kill(pid, syscall.SIGKILL)
		select {
		case <-exited:
		case <-time.After(handoffKillWait):
		}
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case err := <-ready:
			if err != nil {
				kill()
				reason := "没有就绪就关掉了就绪管道"
				if !errors.Is(err, io.EOF) {
					reason = "给出的就绪信号有问题：" + err.Error() // 不是 EOF 就是读到了不对的字节，如实说出来
				}
				return relayFailed, pid, fmt.Sprintf("新看护（pid %d）%s", pid, reason) + startErrSuffix(s.ref)
			}
			// 放行：写一个字节再关掉（deferred 的 gateW.Close）；新看护读到字节或 EOF 都会开始拉子进程。
			if _, err := gateW.Write([]byte{handoffGoByte}); err != nil {
				kill()
				return relayFailed, pid, fmt.Sprintf("无法放行新看护（pid %d）：%v", pid, err)
			}
			return relayReady, pid, ""
		case err := <-exited:
			// 先于就绪退出，或就绪之后立刻退出：都不能把职责交给一个已经不在的进程。
			return relayFailed, pid, fmt.Sprintf("新看护（pid %d）在接手之前就退出了（%s）", pid, describeExit(err)) + startErrSuffix(s.ref)
		case <-timer.C:
			kill()
			return relayFailed, pid, fmt.Sprintf("新看护（pid %d）在 %s 内没有就绪，已结束它", pid, FormatDuration(timeout))
		case sig := <-sigs:
			if s.relaySignal(sig) {
				kill()
				return relayStopped, pid, ""
			}
		case <-ctx.Done():
			s.logf("收到停止请求：结束新看护，退出看护")
			kill()
			return relayStopped, pid, ""
		}
	}
}

// startErrSuffix 把新看护写在启动报错文件里的话（没有就是空）接在原因后面。
func startErrSuffix(ref Ref) string {
	data, _ := os.ReadFile(ref.StartErrPath())
	text := strings.ToValidUTF8(strings.TrimSpace(string(data)), "")
	if text == "" {
		return ""
	}
	if r := []rune(text); len(r) > 200 {
		text = "…" + string(r[len(r)-200:])
	}
	return "：" + text
}

// briefError 把错误压成一行，免得长报错把状态文件里的说明撑得很长。
func briefError(err error) string {
	text := strings.Join(strings.Fields(err.Error()), " ")
	if r := []rune(text); len(r) > 160 {
		text = string(r[:160]) + "…"
	}
	return text
}

// ---- 新看护一侧 ----

// handoffIn 是新看护从旧看护手里接过来的东西。
type handoffIn struct {
	lock  *instanceLock
	ready *os.File // 就绪管道的写端
	gate  *os.File // 放行管道的读端
	from  int      // 旧看护的进程号
}

// adoptHandoff 核对并接管旧看护递过来的描述符：父进程确实是环境变量里说的旧看护，3 号是这个实例的锁文件，4、5 号是管道。
// 任何一项对不上都拒绝（比如有人手工设了环境变量），宁可起不来也不能拿一个来历不明的描述符当锁。
// 三个描述符立刻重新设上 close-on-exec：本进程之后拉起的子进程（Agent、升级器）绝不能带着锁，
// 否则看护死了、孤儿子进程还攥着锁，新的看护就永远起不来（acquireLock 的注释里写的就是这个教训）。
func adoptHandoff(ref Ref, value string) (*handoffIn, error) {
	pid, err := parseHandoffEnv(value)
	if err != nil {
		return nil, err
	}
	if ppid := os.Getppid(); ppid != pid {
		return nil, fmt.Errorf("旧看护（pid %d）不是本进程的父进程（%d）", pid, ppid)
	}
	var lockSt, pathSt syscall.Stat_t
	if err := syscall.Fstat(handoffLockFD, &lockSt); err != nil {
		return nil, fmt.Errorf("没有收到锁文件描述符：%w", err)
	}
	if err := syscall.Stat(ref.LockPath(), &pathSt); err != nil {
		return nil, fmt.Errorf("读不到锁文件：%w", err)
	}
	if lockSt.Dev != pathSt.Dev || lockSt.Ino != pathSt.Ino || lockSt.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return nil, errors.New("收到的锁文件描述符不是这个实例的锁文件")
	}
	for _, fd := range []int{handoffReadyFD, handoffGateFD} {
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil {
			return nil, fmt.Errorf("没有收到管道描述符 %d：%w", fd, err)
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
			return nil, fmt.Errorf("描述符 %d 不是管道", fd)
		}
	}
	for _, fd := range []int{handoffLockFD, handoffReadyFD, handoffGateFD} {
		syscall.CloseOnExec(fd)
	}
	// 确认锁真的握在这个描述上：同一个打开的文件描述上再要一次同类型的锁是空操作；
	// 被另一个描述握着（拿不到）说明这不是一次正常的接力，拒绝。
	if err := syscall.Flock(handoffLockFD, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("锁不在收到的描述符手里：%w", err)
	}
	return &handoffIn{
		lock:  &instanceLock{f: os.NewFile(uintptr(handoffLockFD), ref.LockPath())},
		ready: os.NewFile(uintptr(handoffReadyFD), "supervise-ready"),
		gate:  os.NewFile(uintptr(handoffGateFD), "supervise-gate"),
		from:  pid,
	}, nil
}

// parseHandoffEnv 解析 EnvHandoff 的值（"from=<旧看护的进程号>"）。
func parseHandoffEnv(v string) (int, error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(v), "from=")
	if !ok {
		return 0, fmt.Errorf("接力参数格式不对：%q", v)
	}
	pid, err := strconv.Atoi(rest)
	if err != nil || pid <= 1 {
		return 0, fmt.Errorf("接力参数里的进程号不对：%q", rest)
	}
	return pid, nil
}

// confirmHandoff 是新看护在状态文件写好、信号处理装好之后做的事：告诉旧看护「就绪」，再等旧看护放行（或它已经不在）才去拉子进程——
// 两个看护绝不同时拉 Agent，否则两个 Agent 会抢同一个连接。返回 false 表示等待期间收到停止请求（或旧看护已经放弃），本看护应当直接退出。
func (s *supervisor) confirmHandoff(ctx context.Context, sigs <-chan os.Signal) bool {
	in := s.in
	if _, err := in.ready.Write([]byte{handoffReadyByte}); err != nil {
		s.logf("通知旧看护（pid %d）就绪失败：%v；它已经放弃接力，本看护退出", in.from, err)
		return false
	}
	_ = in.ready.Close()

	gate := make(chan error, 1)
	go func() {
		var b [1]byte
		_, err := io.ReadFull(in.gate, b[:])
		gate <- err
	}()
	timer := time.NewTimer(handoffGateTimeout)
	defer timer.Stop()
wait:
	for {
		select {
		case err := <-gate:
			// 读到放行字节，或读到 EOF（旧看护已经不在了）：锁在我手里，我就是唯一的看护。
			if err != nil && !errors.Is(err, io.EOF) {
				s.logf("读取放行信号出错：%v；按已放行处理", err)
			}
			break wait
		case <-timer.C:
			s.logf("旧看护（pid %d）在 %s 内没有放行，继续按新看护运行", in.from, FormatDuration(handoffGateTimeout))
			break wait
		case sig := <-sigs:
			if s.relaySignal(sig) {
				return false
			}
		case <-ctx.Done():
			s.logf("收到停止请求：退出看护")
			return false
		}
	}
	_ = in.gate.Close()

	from := s.opt.Version
	if from == "" {
		from = "未记录版本"
	}
	s.logf("接力完成：已接替看护 pid %d（程序版本 %s）；单实例锁没有松开", in.from, from)
	s.noteHandoff(fmt.Sprintf("接力成功：看护 pid %d → %d，现在运行的程序版本 %s", in.from, os.Getpid(), from))
	s.save()
	// 旧看护等待期间若有升级器请求送到（请求文件在，信号发给了旧看护的进程号）：这里补处理，幂等。
	if _, err := os.Lstat(s.ref.RequestPath()); err == nil || s.usr2 {
		s.usr2 = false
		s.onUpdaterSignal()
	}
	return true
}
