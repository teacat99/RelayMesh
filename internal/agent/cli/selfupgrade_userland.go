package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 用户态看护（没有 systemd 的 Linux，比如 Android 上的 proot）的 Web 一键升级（#359 第一期）。
//
// 这类主机的 Agent 是看护（supervise）的子进程，看护又不认识升级器，所以 Web 升级一直被拒绝（#347）。launchd / procd 的做法是
// 交接时现建一个一次性的服务单元去运行专用升级器（selfupgrade_posix.go）；用户态看护没有「单元」，这里让看护自己来拉起：
//
//   - 交接（userlandLauncher.handoff）：把执行参数补写进作业单，再通过 supervise.RequestUpdater 把请求交给看护（写请求文件 + SIGUSR2），
//     然后等升级器认领作业，等不到就撤销，已安装的程序一个字节没动——与 launchd / procd 一致；
//   - 看护按请求文件校验之后，用「由它自己的清单推出的命令行」拉起升级器（userlandUpdaterArgv，请求里不带任何命令行）：
//     升级器是看护的侧子进程，自成进程组，Agent 被重启时不会连累它；
//   - 升级器（userlandUpdaterDriver）执行的就是 `upgrade --auto-rollback` 那套事务（posixUpdaterDriver.Run），重启 Agent 的办法是
//     「supervise up」让看护重新拉起它；升级器被杀或看护重启而事务没收尾时，由 Rerun 接手收拾（复用 agent.TxnRecovery）。
//
// 能力靠看护自己亮出来（状态文件里的 Caps）：旧看护认不得 SIGUSR2，收到会直接退出，所以 Agent 与 web-upgrade on 在动手之前都要先确认
// 看护亮了能力。看护进程用的是它启动时的程序，升级换了程序文件之后要重启看护（supervise stop 再 supervise up）才会换成新的——
// 这一期不自动做这件事（看护自我刷新留到第二期）。
//
// 闸门 userlandSelfUpgradeStage 默认关闭：这一期只做了实验室验证，没有真机验证；关着时 SIGUSR2 通道不启用，一切与以前一致。

// userlandSelfUpgradeStage 是用户态看护 Web 一键升级的能力闸门；构建时可以用 -ldflags -X 改写，打开之前要有真机验证并经所有者批准。
// 只开「Web 一键升级」：自动升级另有自己的闸门 userlandAutoUpgradeStage（#359 第二期），默认关着。
var userlandSelfUpgradeStage = "off"

// 用户态看护「自动升级」的闸门取值（#359 第二期）。
const (
	userlandAutoStageOff    = "off"    // 默认：不支持自动升级（与第一期一致）
	userlandAutoStageNotify = "notify" // 只放开「只提示」模式：Agent 会检查新版本并告诉 Hub，不下载、不安装
	userlandAutoStageOn     = "on"     // 再放开「静默」模式（沿用时间段、空闲升级、尝试记录与受信公钥那一整套）
)

// userlandAutoFailureBackoff 是用户态主机上静默升级失败（含还原）之后，对同一个版本再试之前至少要隔的时间（#359 第二期 B2）：
// 手机一类主机上的失败多半是暂时的（休眠、断网、被系统回收），隔过一个夜晚再试，比 15 分钟之后原地重撞更有机会成功；
// 与「同一个版本最多试两次」一起，保证无人值守时不会连环重试。
const userlandAutoFailureBackoff = 6 * time.Hour

// userlandAutoUpgradeStage 是用户态看护自动升级的能力闸门，与 Web 一键升级的闸门（userlandSelfUpgradeStage）各管各的：
// 自动升级的检查与升级都要经过看护的升级器通道，所以两道闸门都打开、并且看护亮着 updater-v1 才会真的生效。
// 构建时可以用 -ldflags -X 改写；不认识的取值一律按 off 处理。打开之前要有真机验证并经所有者批准（默认值改成非 off 是另一次提交）。
var userlandAutoUpgradeStage = userlandAutoStageOff

// userlandAutoStage 是归一化之后的自动升级闸门：不认识的取值按关闭处理（宁可不开，不能因为写错一个字母就放开静默升级）。
func userlandAutoStage() string {
	switch userlandAutoUpgradeStage {
	case userlandAutoStageNotify, userlandAutoStageOn:
		return userlandAutoUpgradeStage
	}
	return userlandAutoStageOff
}

// userlandAutoPlatformError 判断用户态看护上能不能用某个自动升级模式；mode 为空表示「任何一种」（status 只想知道这个平台给不给）。
// 能则返回 nil；不能的说明都属于「平台限制」（isPlatformNoSelf），不是临时故障。
func userlandAutoPlatformError(mode string) error {
	switch userlandAutoStage() {
	case userlandAutoStageOn:
		return nil
	case userlandAutoStageNotify:
		if mode == termproto.AutoUpgradeSilent {
			return errUserlandNoSilent
		}
		return nil
	}
	return errUserlandNoAuto
}

// userlandAutoFooterText 是安装结尾对「自动升级」的一句话说明（闸门关着时与第一期的措辞逐字相同）。
func userlandAutoFooterText(bin string) string {
	switch userlandAutoStage() {
	case userlandAutoStageNotify:
		return "自动升级目前只支持「只提示」模式（执行 " + bin + " auto-upgrade enable --mode notify 开启：Agent 会检查新版本并告诉 Hub，不会替你升级），静默升级暂不支持"
	case userlandAutoStageOn:
		return "自动升级可用（执行 " + bin + " auto-upgrade enable --mode notify 只提示，或加 --mode silent 静默；开启前看护要是当前的程序）"
	}
	return "暂不支持自动升级"
}

// userlandClampAutoMode 把本机同意文件里的模式压到闸门允许的范围，Agent 声明与执行的都是压过的值：
// 同意文件可以被手工写成静默，但闸门没放开静默时，它不会生效（这是 Agent 一侧的最后一道防线，不依赖命令行的检查）。
func userlandClampAutoMode(mode string) string {
	switch userlandAutoStage() {
	case userlandAutoStageOn:
		return mode
	case userlandAutoStageNotify:
		if mode == termproto.AutoUpgradeSilent {
			return termproto.AutoUpgradeNotify
		}
		return mode
	}
	return termproto.AutoUpgradeOff
}

// 看护接力（#359 第二期 A2）：看护发现清单里的程序换过，就在重启点把自己换成新程序，不再需要所有者手工停掉再拉起（设计见 supervise/refresh.go）。
const (
	userlandRefreshStageOff = "off" // 默认：看护不检查程序文件，行为与以前一致
	userlandRefreshStageOn  = "on"  // 看护在重启点发现程序换过，自检通过就接力给新程序
)

// userlandRefreshStage 是看护接力的能力闸门，与 Web 一键升级、自动升级的闸门各管各的：接力只改变「看护用哪份程序」，
// 不碰升级本身。构建时可以用 -ldflags -X 改写；不认识的取值一律按 off 处理。
// 打开之前要有真机验证并经所有者批准（默认值改成 on 是另一次提交）。
var userlandRefreshStage = userlandRefreshStageOff

// superviseRefreshHooks 是 supervise run 交给看护的接力钩子：闸门没打开时返回 nil（看护不亮能力、不检查程序文件，与以前完全一致）。
func superviseRefreshHooks() *supervise.RefreshHooks {
	if userlandRefreshStage != userlandRefreshStageOn {
		return nil
	}
	return &supervise.RefreshHooks{Argv: userlandRefreshArgv, Check: userlandRefreshCheck}
}

// userlandProgramPrefix 从看护清单推出「怎么运行这个程序」的命令行前缀：程序本身，主程序形态（relaymesh agent …）再带上 agent。
// 与 userlandUpdaterArgv 一样只认绝对路径的程序，命令行只能从清单推出（清单不能多一个旧版本不认识的字段）。
func userlandProgramPrefix(m supervise.Manifest) ([]string, bool) {
	if m.Name != supervise.NameAgent && m.Name != supervise.NameHolder {
		return nil, false
	}
	if len(m.Argv) == 0 || !filepath.IsAbs(m.Argv[0]) {
		return nil, false
	}
	prefix := []string{m.Argv[0]}
	if len(m.Argv) > 1 && m.Argv[1] == "agent" {
		prefix = append(prefix, "agent")
	}
	return prefix, true
}

// userlandRefreshArgv 是新看护的命令行：<程序> [agent] supervise run --manifest <清单>，与 supervise up 拉起看护用的完全一样。
// Agent 与会话守护的看护都接力；别的清单不接力。
func userlandRefreshArgv(m supervise.Manifest, manifestPath string) ([]string, bool) {
	prefix, ok := userlandProgramPrefix(m)
	if !ok || !filepath.IsAbs(manifestPath) {
		return nil, false
	}
	return append(prefix, "supervise", "run", "--manifest", manifestPath), true
}

// userlandRefreshCheck 是接力前对清单里的程序（此刻已是新内容）做的自检：运行它的 selfcheck --no-probe（只读、不连服务端、不留痕），
// 它必须在结果行里报出认识的接力协议版本与自己的版本标识。旧程序没有 selfcheck 或没有这两项，降级之后的程序也一样，都会被这里挡住。
// ctx 的超时由看护给（超时就杀掉它）。
func userlandRefreshCheck(ctx context.Context, m supervise.Manifest) (string, error) {
	prefix, ok := userlandProgramPrefix(m)
	if !ok {
		return "", errors.New("清单里的程序不是绝对路径，无法自检")
	}
	cmd := exec.CommandContext(ctx, prefix[0], append(append([]string{}, prefix[1:]...), "selfcheck", "--no-probe")...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, io.Discard
	cmd.WaitDelay = 2 * time.Second
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return "", fmt.Errorf("selfcheck 超时：%w", ctx.Err())
	}
	rep, ok := parseSelfcheck(out.String())
	switch {
	case !ok && runErr != nil:
		return "", fmt.Errorf("selfcheck 没有给出结果行（%v）：多半是不带这个命令的旧程序", runErr)
	case !ok:
		return "", errors.New("selfcheck 没有给出结果行")
	case runErr != nil || rep.Class != "":
		return "", fmt.Errorf("selfcheck 没有通过：%s", strings.TrimSpace(rep.summary()))
	case rep.Handoff < supervise.HandoffProto:
		return "", errors.New("新程序不认识看护接力协议（版本太旧，或是降级之后的程序）")
	case strings.TrimSpace(rep.Tag) == "":
		return "", errors.New("新程序没有报出版本标识")
	}
	return rep.Tag, nil
}

// 与看护通信的两个动作；变量只为测试能替换：真实实现要有真正的看护进程才测得起来（那部分由 supervise 包用真实进程测试）。
var (
	userlandUpdaterReady   = supervise.UpdaterReady
	userlandUpdaterRequest = supervise.RequestUpdater
)

const (
	// userlandUpdaterJob 是作业单 posix 部分里的「单元名」：用户态看护没有一次性单元，它只是个固定的名字，供交接方与升级器互相核对。
	userlandUpdaterJob = "supervise"

	// 补跑（Rerun）的时间：与 Windows 的补跑同一套口径（比 Agent 自己的恢复窗口多留一分钟，再给还原与余量）。
	userlandRerunConfirmWindow = agent.DefaultTxnConfirmWindow + time.Minute
	userlandRerunBudget        = userlandRerunConfirmWindow + 5*time.Minute
	userlandRerunPoll          = 5 * time.Second
)

var (
	// errUserlandNoAuto 是用户态看护的 Web 一键升级闸门打开、而自动升级闸门（userlandAutoUpgradeStage）仍关着时的说明：
	// 只有「Web 一键升级」，自动升级（静默 / 只提示）暂不支持。
	errUserlandNoAuto = errors.New("这台主机没有 systemd，常驻服务由程序自带的看护管理：暂不支持自动升级；" +
		"升级可以用 Web 一键升级（先在主机上执行 relaymesh-agent web-upgrade on 允许），或继续手动升级（relaymesh-agent upgrade）")
	// errUserlandNoSilent 是自动升级闸门只开到「只提示」时，对静默模式的说明（#359 第二期）。
	errUserlandNoSilent = errors.New("这台主机没有 systemd，常驻服务由程序自带的看护管理：自动升级目前只支持「只提示」模式（--mode notify），静默升级暂不支持；" +
		"要升级可以用 Web 一键升级（先在主机上执行 relaymesh-agent web-upgrade on 允许），或继续手动升级（relaymesh-agent upgrade）")
	errUserlandSupDown = errors.New("这台主机的看护没有在运行（桌面还没登录，或被停掉了）：" +
		"先执行 relaymesh-agent supervise up 启动它，再重试")
	errUserlandSupOld = errors.New("这台主机正在运行的看护是旧版本（或没有启用升级器通道），认不得升级请求：" +
		"先执行 relaymesh-agent supervise status，按它给出的两条命令让 Agent 的看护换成当前的程序（Agent 会离线几秒；" +
		"只动 Agent 的看护，会话守护与里面的终端会话不受影响——不带选项的 supervise stop 会连会话守护一起停），然后再重试")
)

// userlandUpdaterArgv 按看护清单推出升级器的命令行：程序与 Agent 是同一个（清单里的第一项），数据目录取清单里的 data_dir，
// 日志写进数据目录里的升级器日志。只认 Agent 的清单（命令行形如 <程序> [agent] run …）：会话守护的看护不接受升级请求。
// 命令行只能从清单推出、不能另加清单字段：旧版本读清单时不认识的字段会报错，回滚后的旧程序就读不了新清单了。
func userlandUpdaterArgv(m supervise.Manifest) ([]string, bool) {
	if m.Name != supervise.NameAgent || !filepath.IsAbs(m.DataDir) || len(m.Argv) < 2 || !filepath.IsAbs(m.Argv[0]) {
		return nil, false
	}
	argv := []string{m.Argv[0]}
	rest := m.Argv[1:]
	if rest[0] == "agent" { // 主程序形态：relaymesh agent run …
		argv = append(argv, "agent")
		rest = rest[1:]
	}
	if len(rest) == 0 || rest[0] != "run" {
		return nil, false
	}
	return append(argv, "updater", "run", "--data-dir", m.DataDir, "--log-file", filepath.Join(m.DataDir, posixUpdaterLogName)), true
}

// userlandUpdaterPending 报告数据目录里有没有没收尾的升级事务（看护据此决定要不要补跑升级器）。
func userlandUpdaterPending(dataDir string) bool {
	t, ok, _ := agent.ReadUpgradeTxn(dataDir)
	return ok && !t.Terminal()
}

// superviseUpdaterHooks 是 supervise run 交给看护的钩子：闸门没打开时返回 nil（看护不启用升级器通道，行为与以前一致）。
func superviseUpdaterHooks() *supervise.UpdaterHooks {
	if userlandSelfUpgradeStage != posixSelfUpgradeStageOn {
		return nil
	}
	// MaxRuntime 与补跑的预算挂钩：补跑最久会等「确认窗口 + 余量」，看护的硬上限必须比它长，否则补跑到一半被看护掐掉。
	return &supervise.UpdaterHooks{Argv: userlandUpdaterArgv, Pending: userlandUpdaterPending, MaxRuntime: userlandRerunBudget + 3*time.Minute}
}

// userlandScopes 列出这台主机上可能的两个安装位置：系统级（root 安装）与当前用户级。
func userlandScopes(s sysOps) []serviceScope {
	scopes := []serviceScope{s.userlandSystemScope()}
	if u, err := s.userlandUserScope(); err == nil {
		scopes = append(scopes, u)
	}
	return scopes
}

// userlandScopeOfRef 找出状态目录就是 ref.StateDir 的那个安装位置；都对不上返回 false。
func userlandScopeOfRef(s sysOps, ref supervise.Ref) (serviceScope, bool) {
	for _, sc := range userlandScopes(s) {
		if filepath.Clean(s.p(sc.stateDir)) == filepath.Clean(ref.StateDir) {
			return sc, true
		}
	}
	return serviceScope{}, false
}

// userlandScopeOfDataDir 找出清单里的数据目录就是 dataDir 的那个安装位置（升级器的补跑只有数据目录可依据）。
func userlandScopeOfDataDir(s sysOps, dataDir string) (serviceScope, bool) {
	for _, sc := range userlandScopes(s) {
		if m, err := supervise.ReadManifest(s.p(sc.unitPath)); err == nil && samePath(m.DataDir, dataDir) {
			return sc, true
		}
	}
	return serviceScope{}, false
}

// userlandSelfUpgrader 返回用户态看护上的 agent.Options.SelfUpgrade：当前进程必须是已安装的、由看护直接拉起的 Agent，
// 并且看护亮出了升级器能力；否则（前台运行、旧看护、没有看护……）返回 nil，Agent 不声明升级能力。闸门由调用方（posixSelfUpgrader）先查。
func userlandSelfUpgrader(s sysOps, facts posixFacts, env Env, cfg resolved) *agent.SelfUpgrade {
	if facts.getenv == nil || facts.ppid == nil {
		return nil
	}
	ref, ok := supervise.RefFromEnv(facts.getenv)
	if !ok || ref.Name != supervise.NameAgent {
		return nil
	}
	scope, ok := userlandScopeOfRef(s, ref)
	if !ok {
		return nil
	}
	scope = scope.withEnv(env)
	if _, err := os.Stat(s.p(scope.unitPath)); err != nil {
		return nil
	}
	if !sameFile(s.p(scope.binPath), s.exe) {
		return nil
	}
	ppid := facts.ppid()
	if ppid <= 1 {
		return nil // 不是看护直接拉起的（看护是它的父进程）
	}
	if userlandUpdaterReady(ref, ppid) != nil {
		return nil
	}
	clock := facts.now
	if clock == nil {
		clock = time.Now
	}
	l := userlandLauncher{s: s, scope: scope, ref: ref, dataDir: cfg.dataDir, ppid: ppid, clock: clock}
	su := selfUpgradeBase(cfg.dataDir, clock, s.host)
	if userlandAutoStage() == userlandAutoStageOff {
		// 自动升级的闸门关着（默认）：这台主机不声明自动升级能力，Web 上显示「没有声明能力」，
		// 而不是一个按下去只会被拒绝的「支持」；同意文件里有什么都不会被执行（Agent 没有自动升级的那条循环）。
		su.AutoMode, su.AutoChecked, su.AutoSettings, su.AutoAttempts, su.AutoAttempted = nil, nil, nil, nil, nil
	} else {
		// 自动升级的模式按闸门压到允许的范围（#359 第二期）：握手声明的、检查与执行用的都是压过的值，
		// 所以同意文件被手工写成静默、而闸门只放开了「只提示」时，Agent 不会静默升级。
		fileMode := su.AutoMode
		su.AutoMode = func() string { return userlandClampAutoMode(fileMode()) }
		// 无人值守的加固（#359 第二期 B2）。①失败退避：对同一个版本，上一次尝试之后至少隔 userlandAutoFailureBackoff 才再试；
		// ②看护就绪：静默升级开始之前（以及下载完成、交接之前，不占尝试次数）先确认看护此刻接得了升级器的活——看护没在运行、
		// 被换成了不亮能力的旧程序，交接只会失败，而那时尝试已经记下了；现在改成顺延，等看护恢复再说。
		// su.HostBusy 由 selfUpgradeBase 保证非空；Web 上手动点的升级走 HostImminent，不受这里影响（它在交接时自己会报错）。
		su.AutoFailureBackoff = userlandAutoFailureBackoff
		baseBusy := su.HostBusy
		su.HostBusy = func(ctx context.Context) (agent.HostSignal, bool) {
			if err := userlandUpdaterReady(ref, ppid); err != nil {
				return agent.HostSignal{Kind: agent.HostSupervisorNotReady, Detail: "看护此刻接不了升级器的活（" + err.Error() + "）"}, true
			}
			return baseBusy(ctx)
		}
	}
	// 升级器被打断（被杀、整棵进程树被系统杀掉）而 Agent 一直活着，或新版本起来后升级器已不在时，由 Agent 接手没有人负责的事务。
	su.Recover = &agent.TxnRecovery{DataDir: cfg.dataDir}
	su.Handoff = func(_ context.Context, newBinary, version string) error {
		return l.handoff(newBinary, version)
	}
	su.Rehearse = func(ctx context.Context, newBinary, version string, logf func(string, ...any)) error {
		return rehearseNewBinary(ctx, selfOps{run: s.run}, cfg, newBinary, version, logf)
	}
	return su
}

// userlandLauncher 做用户态看护上的交接。
type userlandLauncher struct {
	s       sysOps
	scope   serviceScope
	ref     supervise.Ref
	dataDir string
	// ppid 是看护的进程号（Agent 的父进程）。
	ppid  int
	clock func() time.Time
}

// handoff 把升级交给看护拉起的升级器：写好执行参数 → 请求看护 → 等升级器认领作业。
// 返回 nil 表示升级器已经接手（Agent 随后会被它重启成新版本）；返回错误表示什么都没有发生：已安装的程序一个字节没动，请求文件已撤掉。
func (l userlandLauncher) handoff(newBinary, version string) error {
	stage := agent.UpgradeDir(l.dataDir)
	job, ok := agent.ReadUpgradeJob(stage, l.clock())
	if !ok {
		return errors.New("没有有效的升级作业单，无法交接给升级器")
	}
	if job.ToVersion != version {
		return fmt.Errorf("作业单里的目标版本（%s）与要升级的版本（%s）不一致，不交接", job.ToVersion, version)
	}
	// 同一时刻只能有一个升级器：认领者还活着就不再请求第二个，否则两个升级器会互相覆盖事务日志与程序文件。
	if c, held := agent.UpgradeClaimHeld(stage, l.s.txnEnv); held {
		return fmt.Errorf("已经有一个升级器（进程 %d，作业 %s）在处理升级，不再起第二个", c.PID, c.ID)
	}
	spec := agent.UpdaterSpec{
		Staged: newBinary, RemoveSource: true, DataDir: l.dataDir, User: l.scope.user,
		Posix: &agent.PosixUpdaterSpec{Manager: agent.PosixManagerUserland, Job: userlandUpdaterJob, JobFile: l.ref.RequestPath()},
	}
	if err := agent.AttachUpdaterSpec(stage, spec, l.clock()); err != nil {
		return fmt.Errorf("无法把升级器的执行参数写进作业单: %w", err)
	}
	if err := userlandUpdaterRequest(l.ref, job.ID, l.ppid, l.clock()); err != nil {
		return fmt.Errorf("无法把升级交给看护（已安装的程序没有被改动）: %w", err)
	}
	// 请求送达不等于升级器真的起来了：等它认领作业。等不到就撤销，旧程序一个字节没动。
	if !agent.WaitUpgradeClaim(stage, job.ID, posixUpdaterClaimWait, posixUpdaterClaimPoll, l.clock, l.s.wait) {
		if c, ok := agent.ReadUpgradeClaim(stage); ok && c.ID == job.ID {
			return nil // 恰好在超时的瞬间认领了：不能把一个已经在干活的升级器掐掉
		}
		supervise.RemoveUpdaterRequest(l.ref)
		return fmt.Errorf("升级器没有在 %d 秒内接手作业（请求已撤销，已安装的程序没有被改动）：看护的日志是 %s，升级器的日志在数据目录里的 %s",
			int(posixUpdaterClaimWait/time.Second), l.ref.LogPath(), posixUpdaterLogName)
	}
	return nil
}

// userlandWebUpgradeReady 是 web-upgrade on 的自查：看护必须在运行并且亮出了升级器能力，否则开启开关只会造成「以为开了」的错觉。
func userlandWebUpgradeReady(s sysOps, scope serviceScope) error {
	err := userlandUpdaterReady(userlandRef(s, scope, supervise.NameAgent), 0)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, supervise.ErrNotRunning):
		return errUserlandSupDown
	case errors.Is(err, supervise.ErrNoUpdaterCap):
		return errUserlandSupOld
	}
	return fmt.Errorf("无法确认看护能不能接升级器的活: %w", err)
}

// ---------- 升级器一侧（updater run） ----------

// userlandUpdaterDriver 是用户态看护升级器的驱动：在 posixUpdaterDriver 的基础上多一个补跑（Rerun）。
type userlandUpdaterDriver struct {
	posixUpdaterDriver
	clock func() time.Time // nil 用真实时钟
}

func (d userlandUpdaterDriver) now() time.Time {
	if d.clock != nil {
		return d.clock()
	}
	return time.Now()
}

// Rerun 实现 updaterRerunner：升级器不是为一次全新的交接而启动的（认领文件还在 = 上一个升级器认领过作业却没走完；
// 或没有有效的作业单）。比如升级器被杀，或看护启动时发现事务没收尾。这时不能照作业单把升级重做一遍，只能收拾摊子：
// 事务没收尾就交给 agent.TxnRecovery（与 Agent 自己的启动恢复是同一套代码：以磁盘上程序的 SHA-256 为准，新版本连上了就确认，
// 窗口内没连上就还原备份），还原之后由本进程请求看护把 Agent 重新拉起；事务已经是终态或根本没有事务，什么都不改。
// 参数取自命令行的数据目录与对应的看护清单；认领不上（别的升级器还活着）就退出。
func (d userlandUpdaterDriver) Rerun(ctx context.Context, env Env, dataDir string) int {
	stage := agent.UpgradeDir(dataDir)
	txn, hasTxn, txnErr := agent.ReadUpgradeTxn(dataDir)
	switch {
	case txnErr != nil:
		env.errorf("升级器补跑：事务日志读不懂（%v），不改动任何程序；请人工检查 Agent 是否正常\n", txnErr)
		return 1
	case !hasTxn || txn.Terminal():
		env.printf("升级器补跑：没有未收尾的升级事务，什么都不用改\n")
		// 只清已经没有人负责的认领：认领者若还活着，它正在收尾，不能抽掉它的认领。
		if _, held := agent.UpgradeClaimHeld(stage, d.s.txnEnv); !held {
			agent.RemoveUpgradeClaim(stage)
		}
		return 0
	}
	scope, ok := userlandScopeOfDataDir(d.s, dataDir)
	if !ok {
		env.errorf("升级器补跑：找不到数据目录 %s 对应的看护清单，不知道怎么重启 Agent，什么都不做\n", dataDir)
		return 1
	}
	scope = scope.withEnv(env)

	// 认领：与别的升级器互斥。认领者还活着就退出（它在干活）；已经不在了才接手。标识沿用上一个认领的。
	claimID := txn.ID
	if c, ok := agent.ReadUpgradeClaim(stage); ok {
		claimID = c.ID
	} else if job, ok := agent.ReadUpgradeJob(stage, d.now()); ok {
		claimID = job.ID
	}
	if _, err := agent.ClaimUpgradeJob(stage, claimID, d.s.txnEnv); err != nil {
		if errors.Is(err, agent.ErrUpgradeClaimed) {
			env.printf("另一个升级器还在处理这次升级，本进程退出\n")
			return 0
		}
		env.errorf("无法认领升级作业: %v\n", err)
		return 1
	}
	// 认领只在补跑收拾完之后才撤：没收尾就放手时要留着，它是「这份作业认领过却没走完」的记号——
	// 撤掉的话，作业单若还有效，下一个升级器会把它当成一次全新的交接，照作业单把升级重做一遍。

	env.printf("升级器补跑：上一次升级（%s → %s）停在 %s，接手收尾\n", orUnknown(txn.From), txn.To, txn.State)
	if !d.heal(ctx, env, dataDir, stage, scope, userlandRerunBudget) {
		env.errorf("升级器补跑：升级事务没有在 %d 分钟内收尾，已放手；下次看护启动或升级器再起来时会继续\n", int(userlandRerunBudget/time.Minute))
		return 1
	}
	agent.RemoveUpgradeClaim(stage)
	if t, ok, _ := agent.ReadUpgradeTxn(dataDir); ok && t.State == agent.TxnFailed {
		env.errorf("升级器补跑：事务收尾为 failed：%s；需要人工检查（旧程序的备份是 %s）\n", t.Reason, t.PrevPath)
		return 1
	}
	return 0
}

// heal 让没收尾的事务收尾，返回 true 表示事务已经是终态；budget 之内没收尾（或被要求停止）返回 false。
func (d userlandUpdaterDriver) heal(ctx context.Context, env Env, dataDir, stage string, scope serviceScope, budget time.Duration) bool {
	logf := func(format string, args ...any) { env.errorf("升级进度汇报: "+format+"\n", args...) }
	rec := &agent.TxnRecovery{
		TxnEnv:        d.s.txnEnv,
		DataDir:       dataDir,
		VersionLabel:  "已安装程序的版本", // 补跑的升级器不是被还原的那个进程；Version 是从磁盘判断出来的
		ConfirmWindow: userlandRerunConfirmWindow,
		Restart:       func() error { return d.restartAgent(scope) },
		Report:        func(to, step, detail string) { agent.ReportRecoveryStep(stage, to, step, detail, logf) },
	}
	settled := func() bool {
		t, ok, _ := agent.ReadUpgradeTxn(dataDir)
		return !ok || t.Terminal()
	}
	deadline := d.now().Add(budget)
	for {
		t, ok, _ := agent.ReadUpgradeTxn(dataDir)
		if !ok || t.Terminal() {
			return true
		}
		rec.Version = installedVersionOf(t, t.BinPath)
		if _, err := rec.Step(); err != nil {
			// 设了 Restart 就不会有 ErrUpgradeRestart；走到这里是没预料到的错误：放手，不硬来。
			env.errorf("升级器补跑：恢复出错: %v\n", err)
			return settled()
		}
		if settled() {
			return true
		}
		if ctx.Err() != nil || !d.now().Before(deadline) {
			return false
		}
		d.s.wait(userlandRerunPoll)
	}
}

// restartAgent 请求看护把 Agent 重新拉起（还原了旧程序之后用）：与升级、回滚时用的是同一条命令（supervise up）。
func (d userlandUpdaterDriver) restartAgent(scope serviceScope) error {
	mgr := d.s.manager()
	if mgr == nil {
		return errNoSystem
	}
	for _, c := range mgr.rollbackRestartCmds(d.s, scope) {
		out, err := d.s.run(c.argv[0], c.argv[1:]...)
		if err != nil && !c.ignoreErr {
			return fmt.Errorf("%s: %v %s", strings.Join(c.argv, " "), err, strings.TrimSpace(out))
		}
	}
	return nil
}
