package agent

import (
	"context"
	"fmt"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/holder"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 守护进程空闲换新（#337 / M4，Agent 升级改造 #333）。
//
// 为什么要有它：Agent 升级只重启 Agent；会话由独立的守护进程持有，守护进程为了「重启 Agent 不丢会话」而特意不跟着换，
// 于是升级之后它一直是旧版本的代码，直到有人在本机手动 `holder restart`。这在没人盯着的机器上等于永远不换。
// 换它的代价是它持有的会话与模型命令——所以只在它「完全空闲」的时候换：没有一个运行中的会话，也没有一个模型命令。
//
// 这是一项会让进程退出的能力，所以：
//
//   - 默认关闭，要主机所有者在本机明确开启（holder auto-renew enable，同意只在本机的 holder-renew.json 里，Hub 开不了）；
//   - 判定在 Agent 本机做出，用的是守护进程自己的报告，Hub 既不能替它判断、也不能让它跳过；
//   - 空闲要「连续」成立满设定的时长；动手前还要再取一次最新的状态，确认那一刻仍然空闲；
//   - 守护进程较新（声明了 drain_ctl）时，请求是「条件式排空」：守护进程在同一把锁内核对「没有会话、没有命令」，满足才进入排空，
//     并且这一刻起不再接受新会话——Agent 看到空闲、到请求送达之间到来的会话，要么先进来（于是请求被拒、一切照旧），要么被挡在门外
//     （排空之后立刻退出）。不存在「会话进来了却被带走」的缝隙；
//   - 较旧的守护进程不认条件式排空，只能退而求其次：取到最新状态确认空闲后发一个普通排空——这时有一道毫秒级的缝隙
//     （状态应答到排空请求之间恰好有会话进来），而旧守护进程撤销不了排空。这是第一次给旧守护进程换新时才会有的风险，
//     换上新的之后就是条件式的了；这条路径要连续空闲，这个缝隙的概率可以忽略，但并非零，status 里会如实写出；
//   - 只在守护进程由服务管理器托管（systemd，退出后会被拉起，Restart=always）、并且磁盘上的程序通过核对
//     （能运行、自报版本与正在运行的 Agent 一致）时才动手：被拉起的就是那份已核对的程序，不会换完没有守护进程；
//   - 同一个目标最多请求两次；请求之后等新的守护进程起来并核对版本，没起来或仍是旧版本就如实记成失败，不无限重试；
//   - 排空超时（默认 30 分钟）仍没退出：守护进程较新就撤销排空、恢复接受新会话；较旧撤销不了，如实标成「卡住」并给出恢复办法。
//     只撤销自己发起的排空（记录里有、且进程号对得上）；
//   - 守护进程内嵌在 Agent 里（会话与 Agent 同生共死）、状态里没有模型命令数的旧守护进程、读不清状态：一律不动。
//
// 守护进程「新旧」的判断与 Hub 对 Agent 的判断同一个口径：先比 Agent 侧代码指纹（termproto.CompareAgentRev），
// 指纹不可用时回退到版本号（termproto.RelateAgentVersion）；只有能确定守护进程比 Agent 旧才换，分不出新旧不动。

// HolderRenewTiming 是各个等待的时长；零值取默认。
type HolderRenewTiming struct {
	// Initial 是 Agent 启动后第一次检查前的等待（让它先连上守护进程与 Hub）。
	Initial time.Duration
	// Every 是没有事要做时两次检查的间隔。
	Every time.Duration
	// Off 是没有同意时重读同意文件的间隔（开启之后最多这么久生效）。
	Off time.Duration
	// Slow 是前提不满足（不受托管、程序没通过核对、已试满、内嵌）时的检查间隔：这些状态不会自己好起来，不必勤查。
	Slow time.Duration
	// DrainPoll 是已请求排空、守护进程还没退出时的复查间隔。
	DrainPoll time.Duration
	// IdleRecheck 是等空闲期间两次复查的间隔；0 表示按空闲时长折算（见 autoCheckTiming.idleRecheck）。
	IdleRecheck time.Duration
	// RestartWait 是请求排空之后等新的守护进程起来的最长时间；RestartPoll 是等待期间的轮询间隔。
	RestartWait time.Duration
	RestartPoll time.Duration
}

func (t HolderRenewTiming) withDefaults() HolderRenewTiming {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&t.Initial, 20*time.Second)
	def(&t.Every, 5*time.Minute)
	def(&t.Off, 30*time.Second)
	def(&t.Slow, 15*time.Minute)
	def(&t.DrainPoll, 10*time.Second)
	def(&t.RestartWait, 90*time.Second)
	def(&t.RestartPoll, 500*time.Millisecond)
	return t
}

// HolderRenewOptions 是守护进程空闲换新的本机一侧：这个 Agent 知道怎么判断守护进程是否由服务管理器托管、
// 怎么核对磁盘上的程序。由命令行按平台构造（目前只有 Linux + systemd）；nil 表示这个 Agent 不做换新。
type HolderRenewOptions struct {
	// DataDir 是本机数据目录：同意文件与记录都在这里。
	DataDir string
	// Managed 报告守护进程（进程号 pid）是否由服务管理器托管、并且退出后会被自动拉起。不能确认就返回 false 并说明原因。
	Managed func(ctx context.Context, pid int) (ok bool, why string)
	// Installed 核对「服务管理器拉起新守护进程时会运行的那份程序」：必须能运行，自报的版本必须是 version（正在运行的 Agent 的版本）。
	// 没通过返回错误（原因会写进记录）。
	Installed func(ctx context.Context, version string) error

	// 以下供测试注入。
	Timing HolderRenewTiming
	Now    func() time.Time
}

// holderRenewer 是换新的执行者。一个 Agent 一个；run 在后台常驻，step 是一个检查周期（测试直接调它）。
type holderRenewer struct {
	opts    HolderRenewOptions
	src     adminDialer
	version string
	rev     string
	logf    func(string, ...any)
	now     func() time.Time
	t       HolderRenewTiming

	idle idleTracker

	state HolderRenewState // 本轮检查开始时从磁盘读到的记录，周期内的修改都在它上面做

	// memTarget / memAttempts 是内存里的备份计数：记录文件读不清或丢了，同一个进程也不会对同一个目标无限重试。
	memTarget   string
	memAttempts int

	// 日志与落盘的节流：同一个结论不要每个周期都写一遍。
	loggedCode string
	loggedAt   time.Time
	savedKey   string
	savedAt    time.Time
}

func newHolderRenewer(opts HolderRenewOptions, src adminDialer, version, rev string, logf func(string, ...any)) *holderRenewer {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &holderRenewer{
		opts: opts, src: src, version: version, rev: rev, logf: logf, now: now,
		t: opts.Timing.withDefaults(),
	}
}

// run 常驻到 ctx 结束。
func (r *holderRenewer) run(ctx context.Context) {
	if !sleepCtx(ctx, r.t.Initial) {
		return
	}
	for {
		if !sleepCtx(ctx, r.step(ctx)) {
			return
		}
	}
}

// sleepCtx 等 d，ctx 先结束则提前返回 false。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-tm.C:
		return true
	}
}

func (t *idleTracker) reset() {
	t.mu.Lock()
	t.since, t.last = time.Time{}, time.Time{}
	t.mu.Unlock()
}

// holderStale 判断守护进程是否落后于 Agent：stale 为 true 才值得换新；否则 code 与 why 说明为什么不需要（或为什么没法判断）。
func holderStale(agentVersion, agentRev string, h holder.IPCHello) (stale bool, code, why string) {
	hv := h.Holder
	if hv == "" {
		hv = "（版本未知）"
	}
	if agentVersion == "" {
		return false, renewCodeUnknown, "这个 Agent 没有自报版本（不是发布构建），不判断守护进程是否落后"
	}
	same, known := termproto.CompareAgentRev(h.Rev, agentRev)
	if known && same {
		return false, renewCodeCurrent, fmt.Sprintf("守护进程 %s 与 Agent %s 是同一份代码，不需要换新", hv, agentVersion)
	}
	switch termproto.RelateAgentVersion(h.Holder, agentVersion) {
	case termproto.VersionOlder:
		return true, "", fmt.Sprintf("守护进程 %s 比 Agent %s 旧", hv, agentVersion)
	case termproto.VersionDiffers:
		return false, renewCodeUnknown, fmt.Sprintf("守护进程版本 %s 与 Agent 版本 %s 不同，但分不出新旧，不自动换新", hv, agentVersion)
	}
	if known {
		return false, renewCodeCurrent, fmt.Sprintf("守护进程 %s 的代码指纹与 Agent %s 不同，但它的版本不比 Agent 旧，不换新", hv, agentVersion)
	}
	return false, renewCodeCurrent, fmt.Sprintf("守护进程 %s 不比 Agent %s 旧，不需要换新", hv, agentVersion)
}

// target 是尝试预算对应的目标：Agent 的版本与代码指纹。Agent 升级到新的版本，目标就变了，预算从头算。
func (r *holderRenewer) target() string { return r.version + "|" + r.rev }

// attempts 是对当前目标已经请求过几次换新（取记录与内存备份里大的那个）。
func (r *holderRenewer) attempts() int {
	n := 0
	if r.state.Target == r.target() {
		n = r.state.Attempts
	}
	if r.memTarget == r.target() && r.memAttempts > n {
		n = r.memAttempts
	}
	return n
}

// dialStatus 以管理端身份连守护进程取一次状态。成功时调用方负责关闭 cli.Conn。
func (r *holderRenewer) dialStatus(ctx context.Context) (*holder.Client, holder.IPCStatusReply, error) {
	pctx, cancel := context.WithTimeout(ctx, workProbeTimeout)
	defer cancel()
	cli, err := r.src.DialAdmin(pctx)
	if err != nil {
		return nil, holder.IPCStatusReply{}, err
	}
	st, err := holder.Status(pctx, cli)
	if err != nil {
		_ = cli.Conn.Close()
		return nil, st, err
	}
	return cli, st, nil
}

// step 是一个检查周期，返回距下一个周期的间隔。
func (r *holderRenewer) step(ctx context.Context) time.Duration {
	dataDir := r.opts.DataDir
	cfg, ok := ReadHolderRenew(dataDir)
	if !ok {
		r.idle.reset()
		return r.t.Off
	}
	set := cfg.Settings()
	r.state, _ = ReadHolderRenewState(dataDir) // 没有记录就是零值；重新 enable 清掉记录之后，这里自然从头开始
	now := r.now()
	if set.Problem != "" {
		r.idle.reset()
		r.conclude(now, renewCodeProblem, "同意文件里的设置不合规，不会换新："+set.Problem, nil)
		return r.t.Off
	}

	cli, st, err := r.dialStatus(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return r.t.Every
		}
		r.idle.reset()
		detail := "会话守护进程连不上或没有回答：" + oneLine(err)
		if r.state.DrainSince != 0 {
			detail = "已请求守护进程换新，现在还连不上守护进程（服务管理器应在几秒内拉起新的）：" + oneLine(err)
		}
		r.conclude(now, renewCodeNoHolder, detail, nil)
		return r.t.Every
	}
	defer func() { _ = cli.Conn.Close() }()
	hello := st.Hello

	if !hello.Persistent {
		r.idle.reset()
		r.conclude(now, renewCodeEmbedded, "会话由 Agent 进程自己持有（内嵌模式），没有独立的守护进程需要换新", &hello)
		return r.t.Slow
	}

	// 上一轮（或上一个 Agent 进程）发起的换新还没有定论：先把它接上。
	if r.state.DrainSince != 0 {
		if d, handled := r.resume(ctx, cli, st, set, now); handled {
			return d
		}
	}

	stale, code, why := holderStale(r.version, r.rev, hello)
	if !stale {
		r.idle.reset()
		r.conclude(now, code, why, &hello)
		return r.t.Every
	}
	if st.Draining {
		// 守护进程在排空，却不是我们发起的（我们发起的在上面 resume 里已经接上）：它的会话结束后会自己退出并被拉起，不插手，
		// 更不会去撤销——撤销只对自己发起的排空。
		r.idle.reset()
		r.conclude(now, renewCodeForeign, "守护进程已经在排空（不是这个 Agent 发起的）：它的会话和命令结束后会自己退出并被拉起，不插手", &hello)
		return r.t.Every
	}
	if n := r.attempts(); n >= maxRenewAttempts {
		r.idle.reset()
		r.conclude(now, renewCodePaused, fmt.Sprintf("%s；对这个 Agent 版本已经请求过 %d 次换新都没有成功，不再自动重试："+
			"出现更新的 Agent 版本、或重新执行 holder auto-renew enable 会再试；也可以在本机手动 holder restart", why, n), &hello)
		return r.t.Slow
	}
	if sig, busy := PendingUpgradeTxn(dataDir, TxnEnv{}); busy {
		r.idle.reset()
		r.conclude(now, renewCodeUpgrading, "Agent 的升级事务还在进行，等它收尾之后再换新："+sig.Detail, &hello)
		return r.t.Every
	}

	// 严格空闲：要「连续」满 IdleFor。
	sample := sampleFromStatus(st)
	busy := sample.busyForRenew()
	recheck := autoCheckTiming{IdleRecheck: r.t.IdleRecheck}.idleRecheck(set.IdleFor)
	idleFor := r.idle.observe(now, busy == "", 3*recheck)
	if busy != "" || idleFor < set.IdleFor {
		var detail string
		if busy != "" {
			detail = fmt.Sprintf("%s：%s；暂不换新——要等它连续完全空闲满 %s（每 %s复查一次；换新会结束它持有的会话，所以有会话时绝不动手）",
				why, busy, describeSpan(set.IdleFor), describeSpan(recheck))
		} else {
			detail = fmt.Sprintf("%s；守护进程现在完全空闲，正在观察是否连续空闲满 %s，满了就换新（每 %s复查一次）",
				why, describeSpan(set.IdleFor), describeSpan(recheck))
		}
		r.conclude(now, renewCodeWaiting, detail, &hello)
		return recheck
	}

	// 动手之前的核对：要执行外部命令，所以排在空闲判断之后（忙的时候不白白每个周期跑一遍）。
	if code, detail, ok := r.preflight(ctx, hello.PID); !ok {
		r.idle.reset()
		r.conclude(now, code, detail, &hello)
		return r.t.Slow
	}
	return r.renew(ctx, cli, hello, set, recheck, now)
}

// preflight 核对「换完之后守护进程一定能被拉起、拉起的是对的程序」。ok 为 false 时 code / detail 是不动手的原因。
func (r *holderRenewer) preflight(ctx context.Context, pid int) (code, detail string, ok bool) {
	if r.opts.Managed == nil {
		return renewCodeUnmanaged, "这个 Agent 没有判断守护进程是否由服务管理器托管的途径，不自动换新", false
	}
	managed, why := r.opts.Managed(ctx, pid)
	if !managed {
		return renewCodeUnmanaged, "守护进程不是由服务管理器托管的（" + why + "），它退出后不会被拉起，所以不自动换新；需要时在本机手动换", false
	}
	if r.opts.Installed == nil {
		return renewCodeInstalled, "这个 Agent 没有核对磁盘上程序的途径，不自动换新", false
	}
	if err := r.opts.Installed(ctx, r.version); err != nil {
		return renewCodeInstalled, "磁盘上将被拉起的程序没有通过核对，守护进程暂不换新（换了它也起不来，或起来仍是旧版本）：" + oneLine(err), false
	}
	return "", "", true
}

// renew 取最新的状态再确认一次空闲，然后请求换新，并等新的守护进程起来。
func (r *holderRenewer) renew(ctx context.Context, cli *holder.Client, prev holder.IPCHello, set HolderRenewSettings, recheck time.Duration, now time.Time) time.Duration {
	pctx, cancel := context.WithTimeout(ctx, workProbeTimeout)
	defer cancel()
	st, err := holder.Status(pctx, cli)
	if err != nil {
		r.idle.reset()
		r.conclude(now, renewCodeNoHolder, "动手前最后一次取守护进程状态没有成功，这次不换："+oneLine(err), &prev)
		return r.t.Every
	}
	hello := st.Hello
	if hello.PID != prev.PID {
		// 核对期间守护进程已经换过了进程：下一个周期重新判断。
		return r.t.RestartPoll
	}
	if why := sampleFromStatus(st).busyForRenew(); why != "" {
		r.idle.reset()
		r.conclude(now, renewCodeWaiting, "动手前最后一次确认时守护进程已经不空闲（"+why+"），这次不换，等它重新空闲", &hello)
		return recheck
	}

	conditional := holder.HasCap(cli.Hello.Caps, holder.CapDrainCtl) // 与 RequestDrainIfIdle 自己核对的是同一份（握手时对方声明的）能力
	// 记账要在请求之前：Agent 在中途崩溃，这次尝试也不会丢；记不下账就不动手。
	r.state.Target, r.state.Attempts = r.target(), r.attempts()+1
	r.memTarget, r.memAttempts = r.target(), r.state.Attempts
	r.state.DrainSince, r.state.DrainPID, r.state.DrainCancelable = now.Unix(), hello.PID, conditional
	if err := r.persist(now, renewCodeDraining, "正在请求守护进程换新", &hello, true); err != nil {
		r.undoAttempt()
		r.state.DrainSince, r.state.DrainPID, r.state.DrainCancelable = 0, 0, false
		r.idle.reset()
		r.conclude(now, renewCodeFailed, "记录文件写不进去，记不下账就不动手："+oneLine(err), &hello)
		return r.t.Slow
	}
	how := "条件式排空（守护进程自己再核对一次「没有会话、没有命令」）"
	if !conditional {
		how = "普通排空（守护进程较旧，不认条件式排空，也无法撤销）"
	}
	r.logf("守护进程 %s（进程 %d）已连续空闲满 %s，Agent 是 %s：请求它换新（%s，第 %d/%d 次）",
		hello.Holder, hello.PID, describeSpan(set.IdleFor), r.version, how, r.state.Attempts, maxRenewAttempts)

	if conditional {
		reply, err := holder.RequestDrainIfIdle(pctx, cli)
		switch {
		case err != nil:
			// 请求可能已经生效、只是应答丢了：不下结论，交给后面按「进程号变没变、是否在排空」判断。
			r.logf("请求守护进程条件式排空时出错（可能已生效，稍后按状态判断）：%v", err)
		case !reply.Accepted:
			r.undoAttempt()
			r.state.DrainSince, r.state.DrainPID, r.state.DrainCancelable = 0, 0, false
			r.idle.reset()
			switch reply.Reason {
			case holder.DrainBusy:
				r.conclude(now, renewCodeWaiting, fmt.Sprintf("动手的最后一刻守护进程有了会话或命令（%d 个会话、%d 个命令），"+
					"它没有进入排空，一切照旧；等它重新空闲", reply.Sessions, reply.Runs), &hello)
			case holder.DrainAlready:
				r.conclude(now, renewCodeForeign, "守护进程已经在排空（不是这个 Agent 发起的），不插手", &hello)
			default:
				r.conclude(now, renewCodeFailed, "守护进程没有接受换新请求："+reply.Reason, &hello)
			}
			return recheck
		}
	} else if err := holder.SendShutdown(pctx, cli.Conn, holder.ShutdownDrain); err != nil {
		r.logf("向守护进程发排空请求时出错（可能已生效，稍后按状态判断）：%v", err)
	}

	r.conclude(now, renewCodeDraining, "已请求守护进程换新，等它退出并被服务管理器拉起", &hello)
	newHello, ok := r.awaitNewHolder(ctx, hello.PID)
	if ctx.Err() != nil {
		return r.t.Every
	}
	if !ok {
		r.conclude(r.now(), renewCodeDraining, fmt.Sprintf("已请求守护进程换新，等了 %s还没有看到新的守护进程；之后每 %s复查一次，"+
			"超过 %s还没有结果就撤销排空（较旧的守护进程撤销不了）", describeSpan(r.t.RestartWait), describeSpan(r.t.DrainPoll), describeSpan(set.DrainTimeout)), &hello)
		return r.t.DrainPoll
	}
	return r.finish(r.now(), newHello)
}

// undoAttempt 把刚记的一次尝试还回去（请求被守护进程拒绝，什么都没有发生）。
func (r *holderRenewer) undoAttempt() {
	if r.state.Attempts > 0 {
		r.state.Attempts--
	}
	if r.memAttempts > 0 {
		r.memAttempts--
	}
}

// awaitNewHolder 等进程号不是 oldPID 的守护进程出现，最多等 RestartWait。
func (r *holderRenewer) awaitNewHolder(ctx context.Context, oldPID int) (holder.IPCHello, bool) {
	deadline := time.Now().Add(r.t.RestartWait)
	for {
		if !sleepCtx(ctx, r.t.RestartPoll) {
			return holder.IPCHello{}, false
		}
		if cli, st, err := r.dialStatus(ctx); err == nil {
			_ = cli.Conn.Close()
			if st.Hello.PID != oldPID {
				return st.Hello, true
			}
		}
		if !time.Now().Before(deadline) {
			return holder.IPCHello{}, false
		}
	}
}

// finish 核对换完之后的守护进程：不再落后于 Agent 才算成功；进程换了却仍是旧版本，如实记成失败（尝试次数保留）。
func (r *holderRenewer) finish(now time.Time, h holder.IPCHello) time.Duration {
	r.state.DrainSince, r.state.DrainPID, r.state.DrainCancelable = 0, 0, false
	if stale, _, why := holderStale(r.version, r.rev, h); stale {
		r.conclude(now, renewCodeFailed, "守护进程已经重启，但新的进程仍然是旧版本（"+why+"）：磁盘上被拉起的程序可能不是 Agent 现在这一份；"+
			"请检查服务单元的 ExecStart 与已安装的程序", &h)
		return r.t.Slow
	}
	r.state.Target, r.state.Attempts = "", 0
	r.memTarget, r.memAttempts = "", 0
	r.state.RenewedAt, r.state.RenewedTo = now.Unix(), h.Holder
	r.conclude(now, renewCodeRenewed, fmt.Sprintf("守护进程已换新到 %s（进程 %d），与 Agent %s 一致", h.Holder, h.PID, r.version), &h)
	r.logf("守护进程已换新到 %s（进程 %d）", h.Holder, h.PID)
	return r.t.Every
}

// resume 接上一次还没有定论的换新（记录里有 DrainSince）。handled 为 false 表示它已经收尾（记录已清），调用方继续做常规判断。
func (r *holderRenewer) resume(ctx context.Context, cli *holder.Client, st holder.IPCStatusReply, set HolderRenewSettings, now time.Time) (time.Duration, bool) {
	hello := st.Hello
	if hello.PID != r.state.DrainPID {
		return r.finish(now, hello), true
	}
	if !st.Draining {
		// 同一个守护进程，已经不在排空：被人撤销了，或那次请求根本没有生效。
		r.state.DrainSince, r.state.DrainPID, r.state.DrainCancelable = 0, 0, false
		r.logf("之前请求的守护进程换新没有留下结果：守护进程（进程 %d）没有在排空，按常规重新判断", hello.PID)
		return 0, false
	}

	sample := sampleFromStatus(st)
	since := time.Unix(r.state.DrainSince, 0)
	waited := now.Sub(since)
	if waited < 0 {
		waited = 0
	}
	if waited < set.DrainTimeout {
		r.conclude(now, renewCodeDraining, fmt.Sprintf("守护进程正在排空（已 %s）：还有 %d 个会话、%d 个模型命令在运行，它们结束后守护进程会退出并被拉起；"+
			"超过 %s还没结束就撤销排空", describeSpan(waited), sample.Running, sample.Runs, describeSpan(set.DrainTimeout)), &hello)
		return r.t.DrainPoll, true
	}

	// 超时。只撤销自己发起的排空（记录里有、进程号对得上），并且守护进程声明了撤销的能力。
	if r.state.DrainCancelable && holder.HasCap(cli.Hello.Caps, holder.CapDrainCtl) {
		pctx, cancel := context.WithTimeout(ctx, workProbeTimeout)
		defer cancel()
		reply, err := holder.CancelDrain(pctx, cli)
		switch {
		case err == nil && (reply.Accepted || reply.Reason == holder.DrainNotDraining):
			r.state.DrainSince, r.state.DrainPID, r.state.DrainCancelable = 0, 0, false
			r.idle.reset()
			r.conclude(now, renewCodeCancelled, fmt.Sprintf("守护进程排空了 %s仍没有结束（还有 %d 个会话、%d 个模型命令），已撤销排空，它恢复接受新会话和新命令；"+
				"这个 Agent 版本还可以再试 %d 次", describeSpan(waited), reply.Sessions, reply.Runs, maxRenewAttempts-r.attempts()), &hello)
			r.logf("守护进程换新超时（%s），已撤销排空", describeSpan(waited))
			return r.t.Every, true
		case err != nil:
			r.logf("撤销守护进程的排空时出错：%v", err)
		}
	}
	r.conclude(now, renewCodeStuck, fmt.Sprintf("守护进程排空了 %s仍有 %d 个会话、%d 个模型命令在运行：它在排空期间不接受新会话；"+
		"它的版本较旧、无法撤销排空，这些会话结束后它会自己退出并被拉起。想立刻恢复，在本机执行 holder restart（会结束这些会话）",
		describeSpan(waited), sample.Running, sample.Runs), &hello)
	return r.t.DrainPoll * 6, true
}

// conclude 记下本轮检查的结论：落盘（节流）并写日志（节流）。
func (r *holderRenewer) conclude(now time.Time, code, detail string, h *holder.IPCHello) {
	if err := r.persist(now, code, detail, h, false); err != nil {
		r.logf("守护进程换新：无法写记录文件 %s：%v", HolderRenewStatePath(r.opts.DataDir), err)
	}
	// 同一个结论不要每个周期都写一遍日志：结论变了才写，没变最多每小时一次。
	if code != r.loggedCode || now.Sub(r.loggedAt) >= time.Hour {
		r.loggedCode, r.loggedAt = code, now
		switch code {
		case renewCodeCurrent, renewCodeEmbedded, renewCodeNoHolder, renewCodeUnknown, renewCodeWaiting:
			// 这些是常态，不刷日志（status 里能看到）；只在日志里留下第一次碰到「等空闲」的原因。
			if code == renewCodeWaiting {
				r.logf("守护进程换新：%s", detail)
			}
		default:
			r.logf("守护进程换新：%s", detail)
		}
	}
}

// persist 把当前记录写盘。force 为 false 时节流：关键字段没变、且上次落盘不到 10 分钟就不写。
func (r *holderRenewer) persist(now time.Time, code, detail string, h *holder.IPCHello, force bool) error {
	s := r.state
	s.At, s.Code, s.Detail = now.Unix(), code, detail
	if h != nil {
		s.Holder, s.PID = h.Holder, h.PID
	}
	key := fmt.Sprintf("%s|%s|%d|%s|%d|%d|%d|%v|%d|%s", s.Code, s.Holder, s.PID, s.Target, s.Attempts,
		s.DrainSince, s.DrainPID, s.DrainCancelable, s.RenewedAt, s.Detail)
	if !force && key == r.savedKey && now.Sub(r.savedAt) < 10*time.Minute {
		r.state = s
		return nil
	}
	if err := WriteHolderRenewState(r.opts.DataDir, s); err != nil {
		return err
	}
	r.state, r.savedKey, r.savedAt = s, key, now
	return nil
}
