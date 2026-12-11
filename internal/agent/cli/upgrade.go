package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/holder"
	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// upgrade：把已经装好的常驻服务换成「当前正在运行的这个（新）可执行文件」，并只重启 Agent 服务。
//
// 与 install 的区别：
//   - install 会按命令行参数重写服务配置；upgrade 完全不碰服务配置（服务端地址、数据目录、各种开关都保持原样），
//     所以它不需要、也不接受那些参数——对「已经不记得当初装的参数」的主机尤其稳妥。
//   - 会话守护进程不会被重启（那会结束其中正在运行的会话）；它在下次重启时才换上新版本。
//   - 身份（机器码）与启用状态都不变，不需要在 Web 上重新启用。
//
// 典型用法是 Web「主机」里点「升级」得到的命令：脚本从服务端下载新版本并运行它的 `upgrade`。
//
// 另有一种由 Agent 自己发起的用法（Web 一键升级，见 selfupgrade.go）：已安装的旧程序用
// `upgrade --from <下载好的新程序> --auto-rollback --expect-version <版本> …` 替换自己；重启后等新版本真的连上服务端，
// 等不到就把旧程序还原回来再重启——这样一次失败的升级不会让一台远程主机永远失联。

var (
	errUpgradeNeedRoot  = errors.New("这台机器上的服务是系统级安装的，升级需要管理员权限：请用 sudo 运行（已是 root 则直接运行）")
	errNothingToUpgrade = errors.New("没有检测到已安装的 RelayMesh Agent 常驻服务，无法升级。首次接入请使用 Web「接入主机」里的安装命令（install）")
)

const (
	// defaultOnlineTimeout 是等新版本连上服务端的默认上限。新进程通常几秒内就连上；服务启动失败时 systemd 每 5 秒重试一次，
	// 90 秒足够它连续失败多次，也不会让一次失败的升级拖太久。
	defaultOnlineTimeout = 90 * time.Second
	// rollbackOnlineTimeout 是还原之后等旧版本重新上线的上限。
	rollbackOnlineTimeout = 60 * time.Second
	// onlinePollInterval 是等上线时查看标记的间隔。
	onlinePollInterval = time.Second
	// reportCloseWait 是升级进程收尾时最多等多久，让最后几步的进度汇报送出去（Hub 不可达时就是一次请求的超时）。
	reportCloseWait = 6 * time.Second
	// prevSuffix 是升级时留下的旧程序副本的后缀：自动回滚靠它，管理员需要时也可以手动换回。
	prevSuffix = ".prev"
)

type upgradeResult struct {
	BinPath  string
	UnitPath string
	User     bool
	Commands []string
	// State 是重启后服务状态的整理结果（只有 Linux 取得到）。
	State string
	// HolderUnit 表示这台机器装了独立的会话守护进程服务。
	HolderUnit bool
	Notes      []string
	// PrevPath 是留下的旧程序副本（只有 --auto-rollback 才留）。
	PrevPath string
	// Confirmed 表示新版本已确认连上服务端（只有 --auto-rollback 才会等）。
	Confirmed bool
	// ServiceDataDir 是已安装的服务单元里写明的数据目录（装服务时指定过 --data-dir 才有；systemd 单元才读得到，其余为空）。
	// 使用者没有给 --data-dir 时，升级之后要写的同意文件、要问的守护进程都以它为准——服务读的就是那个目录。
	ServiceDataDir string
}

// upgradeOptions 是 upgrade 的可选行为。零值就是原来的「手动升级」：用当前运行的程序、重启后不等上线、不回滚。
type upgradeOptions struct {
	// wantUser 只升级当前用户级安装的服务。
	wantUser bool
	// from 是新程序的路径；空表示用当前正在运行的这个。
	from string
	// autoRollback 为 true 时：替换前先留一份旧程序；重启后等新版本上线（数据目录里的上线标记），
	// 超时就还原旧程序并重启。
	autoRollback bool
	// expect 是期望的新版本号，autoRollback 靠它识别「新版本上线了」。
	expect string
	// dataDir 是 Agent 的数据目录（上线标记与结果文件在这里）；autoRollback 时必填。
	dataDir string
	// timeout 是等新版本上线的上限。
	timeout time.Duration
	// removeSource 为 true 时，升级结束后删除 from——它只是下载的暂存文件。只允许用于数据目录的 upgrade/ 下的文件。
	removeSource bool
	// reporter 是调用方已经创建好的进度上报器（专用升级器 updater run 先创建了它）。非空时 doUpgradeWith 直接用它、
	// 也不负责关闭；为空时按作业单自己创建。这样升级进度队列始终只有一个写入者。
	reporter *agent.UpgradeReporter
	// yes 表示升级前的身份核对（guardUpgradeIdentity）提示过风险时也继续升级（#371 / Q321）；只用于手动升级。
	yes bool
}

// validate 检查选项之间的搭配；goos 是要升级的系统。
func (o *upgradeOptions) validate(goos string) error {
	if o.expect != "" && !o.autoRollback {
		return errors.New("--expect-version 只与 --auto-rollback 合用")
	}
	if o.removeSource && o.from == "" {
		return errors.New("--remove-source 需要同时给出 --from")
	}
	if o.from != "" {
		abs, err := filepath.Abs(o.from)
		if err != nil {
			return fmt.Errorf("--from 的路径无效: %w", err)
		}
		o.from = abs
	}
	if o.removeSource {
		// 只允许删 Agent 自己下载的暂存文件，免得手滑指向别的文件时把它删掉。
		if o.dataDir == "" {
			o.dataDir = agent.DefaultDataDir()
		}
		stage, err := filepath.Abs(agent.UpgradeDir(o.dataDir))
		if err != nil || filepath.Dir(o.from) != stage {
			return fmt.Errorf("--remove-source 只能删除数据目录的暂存目录 %s 里的文件", agent.UpgradeDir(o.dataDir))
		}
	}
	if !o.autoRollback {
		return nil
	}
	if goos != "linux" && goos != "darwin" {
		return errors.New("--auto-rollback 只支持 Linux 与 macOS（Windows 有自己的升级器）")
	}
	if !termproto.ValidAgentVersion(o.expect) {
		return errors.New("--auto-rollback 需要用 --expect-version 给出新版本号（它是判断新版本是否真的上线的依据）")
	}
	if o.dataDir == "" {
		o.dataDir = agent.DefaultDataDir()
	}
	if o.timeout <= 0 {
		o.timeout = defaultOnlineTimeout
	}
	return nil
}

// installedScope 找出已经装了服务的范围。
// wantUser 为 true 时只看当前用户级；否则 root 先看系统级再看用户级，普通用户看用户级——
// 只发现了系统级安装时明确提示需要管理员权限，而不是笼统地说「没装」。
func (s sysOps) installedScope(wantUser bool) (serviceScope, error) {
	if _, ok := s.systemScope(); !ok {
		return serviceScope{}, errNoSystem
	}
	if wantUser && s.onProcdHost() {
		return serviceScope{}, errProcdNoUser
	}
	installed := func(sc serviceScope) bool {
		_, err := os.Stat(s.p(sc.unitPath))
		return err == nil
	}
	system, _ := s.systemScope()
	systemInstalled := installed(system)

	if !wantUser && s.euid == 0 && systemInstalled {
		return system, nil
	}
	if user, err := s.scopeFor(true); err == nil && installed(user) {
		return user, nil
	}
	if !wantUser && systemInstalled {
		return serviceScope{}, errUpgradeNeedRoot
	}
	return serviceScope{}, errNothingToUpgrade
}

// systemctlArgs 拼出 systemctl 的命令行（用户级服务带 --user）。
func systemctlArgs(scope serviceScope, args ...string) []string {
	argv := []string{"systemctl"}
	if scope.user {
		argv = append(argv, "--user")
	}
	return append(argv, args...)
}

// waitOnline 等 Agent 在数据目录里留下满足 accept 的上线标记，最多等 timeout；等到返回 true。
func (s sysOps) waitOnline(dataDir string, timeout time.Duration, accept func(agent.OnlineMarker) bool) bool {
	attempts := int(timeout / onlinePollInterval)
	if attempts < 1 {
		attempts = 1
	}
	for i := 0; i < attempts; i++ {
		if m, ok := agent.ReadOnlineMarker(dataDir); ok && accept(m) {
			return true
		}
		s.wait(onlinePollInterval)
	}
	m, ok := agent.ReadOnlineMarker(dataDir)
	return ok && accept(m)
}

// doUpgrade 是手动升级：用当前运行的程序替换已安装的可执行文件并重启 Agent 服务（Linux systemd / OpenWrt procd / macOS launchd）。
func doUpgrade(env Env, s sysOps, wantUser bool) (upgradeResult, error) {
	return doUpgradeWith(env, s, upgradeOptions{wantUser: wantUser})
}

// doUpgradeWith 替换已安装的可执行文件并重启 Agent 服务；选项见 upgradeOptions。
func doUpgradeWith(env Env, s sysOps, o upgradeOptions) (upgradeResult, error) {
	var res upgradeResult
	if err := o.validate(s.goos); err != nil {
		return res, err
	}
	if o.removeSource {
		// 暂存的新程序用完即删，不论成败。validate 已把它限定在数据目录的暂存目录里；这里再确认一次它不是已安装的程序，
		// 免得任何一个疏漏把正在用的程序删掉。
		defer func() {
			if a, errA := os.Stat(o.from); errA == nil && res.BinPath != "" {
				if b, errB := os.Stat(s.p(res.BinPath)); errB == nil && os.SameFile(a, b) {
					return
				}
			}
			_ = os.Remove(o.from)
		}()
	}
	scope, err := s.installedScope(o.wantUser)
	if err != nil {
		return res, err
	}
	scope = scope.withEnv(env)
	mgr := s.manager()
	if mgr == nil {
		return res, errNoSystem
	}
	// launchd / procd 上的事务式升级（--auto-rollback）是给专用升级器用的：对应平台的能力闸门
	// （launchdSelfUpgradeStage / procdSelfUpgradeStage）关着时手动执行也不开放，关着的平台行为与以前一致。systemd 从来没有拦阻。
	if o.autoRollback {
		if err := mgr.selfUpgradeBlocker(); err != nil {
			if errors.Is(err, errUserlandNoSelf) {
				// 没有 systemd 的主机上这是平台限制，不是「还没验证」。
				return res, fmt.Errorf("--auto-rollback 在这个系统上不可用: %w", err)
			}
			return res, fmt.Errorf("--auto-rollback 在这个系统上还不开放（还没有在真机上验证）: %w", err)
		}
	}
	res.User, res.UnitPath = scope.user, scope.unitPath
	res.BinPath = filepath.Join(scope.binDir, installedName(env))

	// 先确认服务配置确实指向我们要替换的文件：否则可能换掉了一个没人用的文件，服务却还跑着旧版本。
	unit, err := os.ReadFile(s.p(scope.unitPath))
	if err != nil {
		return res, fmt.Errorf("读取服务配置 %s 失败: %w", scope.unitPath, err)
	}
	if !strings.Contains(string(unit), res.BinPath) {
		return res, fmt.Errorf("服务配置 %s 里引用的程序路径不是 %s，无法确定该替换哪个文件，所以没有做任何改动。"+
			"请重新安装（参数与首次安装时相同）：%s", scope.unitPath, res.BinPath, cmdLine(env.Prog+" install …"))
	}
	res.ServiceDataDir = systemdUnitDataDir(string(unit))
	if mgr.kind() == svcUserland {
		// 看护清单是 JSON，数据目录有专门的字段（而不是藏在命令行里）。
		if m, err := supervise.ParseManifest(unit); err == nil {
			res.ServiceDataDir = m.DataDir
		}
	}

	// 新程序从哪来：默认是当前正在运行的这个；--from 指定一个下载好的文件。
	src := s.exe
	if o.from != "" {
		src = o.from
		if _, err := os.Stat(src); err != nil {
			return res, fmt.Errorf("找不到要换上的新程序 %s: %w", src, err)
		}
	}
	if a, errA := os.Stat(src); errA == nil {
		if b, errB := os.Stat(s.p(res.BinPath)); errB == nil && os.SameFile(a, b) {
			if o.from != "" {
				return res, errors.New("--from 指向的就是已安装的程序本身，没有新版本可以换上")
			}
			return res, errors.New("当前运行的就是已安装的程序本身，没有新版本可以换上：请先获取新版本的 " + installedName(env) +
				"（例如用 Web「主机」里「升级」给出的命令），再用新版本执行 upgrade")
		}
	}

	// 旧版本号：自动升级由已安装的旧程序执行，所以 env.Version 就是升级前的版本。
	fromVersion := ""
	if o.from != "" {
		fromVersion = env.Version
	}
	// 升级进度上报（#338 / M5）：Web / 自动升级交接出来的升级，Agent 在交接前留下了作业单（票据、Hub 地址、信任方式）；
	// 这里每前进一步就把这一步告诉 Hub（先落盘、再尽力送出），Hub 因此不必干等新版本的握手。
	// 没有作业单（手动升级、作业单过期或与这次升级对不上）时 rep 为 nil，所有调用都是空操作。
	rep := o.reporter // 调用方给的上报器由调用方关闭
	if rep == nil && o.autoRollback && o.expect != "" && o.dataDir != "" {
		logf := func(format string, args ...any) { env.errorf("升级进度汇报: "+format+"\n", args...) }
		if r := agent.NewUpgradeReporter(agent.UpgradeDir(o.dataDir), agent.ReporterOptions{Logf: logf}); r != nil && r.ToVersion() == o.expect {
			rep = r
			defer rep.Close(reportCloseWait)
		}
	}
	note := func(outcome, detail string) {
		if !o.autoRollback {
			return
		}
		_ = agent.WriteUpgradeNote(o.dataDir, termproto.UpgradeNote{
			Outcome: outcome, From: fromVersion, To: o.expect, At: time.Now().Unix(), Detail: detail,
		})
	}

	// 升级事务日志（只有自动回滚模式有）：每前进一步先落盘再做下一步，这样升级进程自己被关机、重启、OOM 打断时，
	// Agent 的启动恢复（agent.TxnRecovery）知道磁盘上是什么、该回到哪里。见 internal/agent/upgradetxn.go。
	var txn *agent.TxnLog
	// advance 把日志前进一步。写不下去只提醒、不中断：替换之后更不能因为日志写不下去就放弃收尾。
	advance := func(state, reason string) {
		if txn == nil {
			return
		}
		if err := txn.Advance(state, reason); err != nil {
			env.errorf("警告：无法更新升级事务日志（%s）: %v\n", state, err)
		}
	}
	// abort 在替换程序之前放弃升级：已安装的程序没有被改动，日志收成 interrupted。
	abort := func(detail string) {
		advance(agent.TxnInterrupted, detail)
		note(termproto.UpgradeOutcomeFailed, detail)
	}
	newSHA := ""

	if o.autoRollback {
		res.PrevPath = res.BinPath + prevSuffix
		bin, prev := s.p(res.BinPath), s.p(res.PrevPath)

		// 主机正在关机 / 即将重启：什么都还没改，直接顺延。顺延不是新版本的错，退还 Agent 已经记下的那次尝试。
		if sig, busy := s.host.Imminent(context.Background()); busy {
			msg := "主机正在关机或即将重启，本次升级已顺延（没有改动任何东西）：" + sig.Detail
			_ = agent.ForgetAutoAttempt(o.dataDir, o.expect, time.Now())
			note(termproto.UpgradeOutcomeFailed, msg)
			rep.Report(termproto.UpgradeStepInterrupted, msg)
			return res, errors.New(msg)
		}

		// 先建账：事务日志写不下去就不开始——没有日志就没有恢复保障，此时什么都还没改。
		var err error
		txn, err = agent.BeginUpgradeTxn(o.dataDir, agent.UpgradeTxn{From: fromVersion, To: o.expect, BinPath: bin, PrevPath: prev},
			o.timeout, rollbackOnlineTimeout, s.txnEnv)
		if err != nil {
			note(termproto.UpgradeOutcomeFailed, "无法建立升级事务日志，升级已放弃（没有改动任何东西）: "+err.Error())
			rep.Report(termproto.UpgradeStepInterrupted, "无法建立升级事务日志，升级已放弃（没有改动任何东西）: "+err.Error())
			return res, fmt.Errorf("无法建立升级事务日志，升级已放弃（没有改动任何东西）: %w", err)
		}
		// 事务状态每变一次就向 Hub 汇报一次：日志是唯一的状态迁移入口，所以不会漏报任何一步。
		// 成功（confirmed）不汇报：Hub 以新版本自己的握手为准，这里只让上报器把作业单清掉。
		txn.OnState(func(state, reason string) {
			if state == agent.TxnConfirmed {
				rep.Complete()
				return
			}
			rep.Report(state, reason)
		})
		rep.Report(agent.TxnPrepared, "")
		// 上次被杀时遗留的临时文件（安装 / 备份写到一半）。
		agent.SweepStaleTemp(filepath.Dir(bin), agent.TempPrefix(bin), time.Hour, time.Now())
		agent.SweepStaleTemp(filepath.Dir(prev), agent.TempPrefix(prev), time.Hour, time.Now())

		// 再留一份旧程序：新版本起不来时靠它还原。留不下来就不要开始——此时什么都还没改。
		if err := installBinary(bin, prev); err != nil {
			abort("无法保存旧版本，升级已放弃: " + err.Error())
			return res, fmt.Errorf("无法把旧程序保存为 %s，升级已放弃（没有改动任何东西）: %w", res.PrevPath, err)
		}
		// 备份必须与被备份的程序一模一样（SHA-256），并连同新程序的 SHA-256 一起记进日志：
		// 恢复时靠它们分辨磁盘上现在是旧程序还是新程序，而不是相信日志「应该」走到了哪一步。
		var prevSHA string
		if prevSHA, newSHA, err = upgradeFingerprints(bin, prev, src); err != nil {
			abort("无法确认旧版本的备份完好，升级已放弃: " + err.Error())
			return res, fmt.Errorf("无法确认旧版本的备份完好，升级已放弃（没有改动任何东西）: %w", err)
		}
		if err := txn.Update(func(t *agent.UpgradeTxn) { t.PrevSHA, t.NewSHA, t.State = prevSHA, newSHA, agent.TxnBackedUp }); err != nil {
			abort("无法写下升级事务日志，升级已放弃: " + err.Error())
			return res, fmt.Errorf("无法写下升级事务日志，升级已放弃（没有改动任何东西）: %w", err)
		}
		// 清掉旧标记：升级之后才出现的标记才算数。
		agent.RemoveOnlineMarker(o.dataDir)
	}

	if err := installBinary(src, s.p(res.BinPath)); err != nil {
		// 改名成功之后同步目录失败也会报错：以磁盘为准，别把「其实已经换上了」当成没换。
		if sha, errSHA := agent.FileSHA256(s.p(res.BinPath)); o.autoRollback && errSHA == nil && sha == newSHA {
			env.errorf("警告：程序已经换成新版本，但落盘时报错（%v），继续升级\n", err)
		} else {
			abort("替换程序失败，旧版本没有被改动: " + err.Error())
			return res, fmt.Errorf("替换 %s 失败: %w", res.BinPath, err)
		}
	}
	advance(agent.TxnSwapped, "")
	if _, err := os.Stat(s.p(scope.holderUnitPath)); err == nil {
		res.HolderUnit = true
	}

	// 只重启 Agent。守护进程不动：它里面有正在运行的会话。
	advance(agent.TxnRestarted, "")
	restartFailure := ""
	for _, cmd := range mgr.upgradeRestartCmds(s, scope) {
		res.Commands = append(res.Commands, strings.Join(cmd.argv, " "))
		out, err := s.run(cmd.argv[0], cmd.argv[1:]...)
		if err == nil || cmd.ignoreErr {
			continue
		}
		msg := fmt.Sprintf("可执行文件已经换成新版本，但下面这条命令执行失败：%s\n失败原因: %v\n%s", cmdLine(strings.Join(cmd.argv, " ")), err, strings.TrimSpace(out))
		if hint := serviceFailureHint(env.Prog, s.goos, scope.user, out); hint != "" {
			msg += "\n\n" + hint
		}
		if !o.autoRollback {
			return res, errors.New(msg + "\n\n服务还在运行旧版本（或已停止）；排除问题后可手动重启服务，或重新执行升级。")
		}
		restartFailure = msg
		break
	}

	if o.autoRollback {
		return o.settle(env, s, mgr, scope, res, fromVersion, restartFailure, note, advance)
	}

	// 给新进程一点时间起来，再看一眼状态：能立刻发现「换上去就崩」的情况，而不是报喜不报忧。
	state, hint := mgr.afterUpgradeCheck(s, scope)
	res.State = state
	if hint != "" {
		res.Notes = append(res.Notes, hint)
	}
	return res, nil
}

// settle 是自动回滚模式下重启之后的收尾：等新版本真的连上服务端；等不到（或根本没能重启）就还原旧程序。
func (o upgradeOptions) settle(env Env, s sysOps, mgr svcManager, scope serviceScope, res upgradeResult, fromVersion, restartFailure string, note func(outcome, detail string), advance func(state, reason string)) (upgradeResult, error) {
	if restartFailure == "" {
		onNew := func(m agent.OnlineMarker) bool { return m.Version == o.expect }
		if s.waitOnline(o.dataDir, o.timeout, onNew) {
			res.Confirmed = true
			res.State = "新版本已连上服务端"
			note(termproto.UpgradeOutcomeOK, "")
			advance(agent.TxnConfirmed, "新版本已连上服务端")
			return res, nil
		}
	}

	reason := fmt.Sprintf("新版本 %s 没有在 %d 秒内连上服务端", o.expect, int(o.timeout/time.Second))
	if restartFailure != "" {
		reason = "替换后无法重启服务"
		// 重启被拒绝多半是因为主机正在关机 / 重启（systemd 在关机事务里不接受别的单元重启）：
		// 这不是新版本的错，不占用「同一版本最多试两次」的预算。
		if sig, busy := s.host.Imminent(context.Background()); busy {
			reason += "（主机正在关机或即将重启：" + sig.Detail + "）"
			_ = agent.ForgetAutoAttempt(o.dataDir, o.expect, time.Now())
		}
	}
	advance(agent.TxnRollingBack, reason)
	// 还原旧程序。先把结果写好再重启：旧版本上线后的第一次握手就会把「已回滚及原因」带给 Hub。
	if err := installBinary(s.p(res.PrevPath), s.p(res.BinPath)); err != nil {
		note(termproto.UpgradeOutcomeFailed, reason+"，而且还原旧版本失败: "+err.Error())
		advance(agent.TxnFailed, reason+"，而且还原旧版本失败: "+err.Error())
		return res, fmt.Errorf("%s；还原旧版本也失败了（%v）。旧程序保存在 %s，请手动换回并重启服务", reason, err, res.PrevPath)
	}
	rolledBack := fmt.Sprintf("%s，已还原为旧版本 %s", reason, orUnknown(fromVersion))
	note(termproto.UpgradeOutcomeRolledBack, rolledBack)
	agent.RemoveOnlineMarker(o.dataDir)

	// 重新拉起服务的命令由服务管理器给出：systemd 要先清掉新版本反复崩溃留下的失败状态（否则重启会被启动频率限制拒绝），
	// launchd / procd 没有这回事。
	for _, cmd := range mgr.rollbackRestartCmds(s, scope) {
		res.Commands = append(res.Commands, strings.Join(cmd.argv, " "))
		out, err := s.run(cmd.argv[0], cmd.argv[1:]...)
		if err == nil || cmd.ignoreErr {
			continue
		}
		note(termproto.UpgradeOutcomeFailed, reason+"，已还原旧版本，但重启服务失败: "+err.Error())
		// 磁盘上已经是旧程序：日志收成 rolled_back，服务下次（重新）启动起来的就是旧版本。
		advance(agent.TxnRolledBack, reason+"，已还原旧版本，但重启服务失败: "+err.Error())
		return res, fmt.Errorf("%s；旧版本已还原，但重启服务失败: %v\n%s", reason, err, strings.TrimSpace(out))
	}

	onOld := func(m agent.OnlineMarker) bool {
		if fromVersion != "" {
			return m.Version == fromVersion
		}
		return m.Version != o.expect
	}
	if !s.waitOnline(o.dataDir, rollbackOnlineTimeout, onOld) {
		note(termproto.UpgradeOutcomeFailed, reason+"；已还原旧版本，但它也没有连上服务端")
		advance(agent.TxnFailed, reason+"；已还原旧版本，但它也没有连上服务端，需要人工检查")
		return res, fmt.Errorf("%s；已还原旧版本，但它也没有在 %d 秒内连上服务端：请在主机上查看日志：%s",
			reason, int(rollbackOnlineTimeout/time.Second), cmdLine(mgr.logHint(scope)))
	}
	advance(agent.TxnRolledBack, reason+"，已还原为旧版本并确认它重新连上了服务端")
	return res, fmt.Errorf("%s，已还原为旧版本并确认它重新连上了服务端", reason)
}

// upgradeFingerprints 算出备份与新程序的 SHA-256，并确认备份与已安装的程序一模一样。
func upgradeFingerprints(bin, prev, src string) (prevSHA, newSHA string, err error) {
	binSHA, err := agent.FileSHA256(bin)
	if err != nil {
		return "", "", fmt.Errorf("无法读取已安装的程序: %w", err)
	}
	if prevSHA, err = agent.FileSHA256(prev); err != nil {
		return "", "", fmt.Errorf("无法读取旧版本的备份: %w", err)
	}
	if prevSHA != binSHA {
		return "", "", errors.New("旧版本的备份与已安装的程序不一致（备份没有复制完整）")
	}
	if newSHA, err = agent.FileSHA256(src); err != nil {
		return "", "", fmt.Errorf("无法读取新程序: %w", err)
	}
	return prevSHA, newSHA, nil
}

func orUnknown(v string) string {
	if v == "" {
		return "（版本未知）"
	}
	return v
}

func cmdUpgrade(ctx context.Context, args []string, env Env) int {
	var o upgradeOptions
	var autoMode, autoWindow string
	fs := newFlagSet("upgrade", env)
	fs.BoolVar(&o.wantUser, "user", false, "升级当前用户级安装的服务（默认：root 先找系统级，再找当前用户级）")
	fs.StringVar(&o.from, "from", "", "用这个文件作为新版本，而不是当前正在运行的程序（Web 一键升级使用；通常不需要手动给）")
	fs.BoolVar(&o.autoRollback, "auto-rollback", false, "替换后等新版本真的连上服务端，等不到就还原旧程序并重启（需要 --expect-version；目前 Linux 的 systemd 可用，macOS 与 OpenWrt 要等真机验证后才开放）")
	fs.StringVar(&o.expect, "expect-version", "", "新版本的版本号，与 --auto-rollback 合用")
	fs.StringVar(&o.dataDir, "data-dir", env.Getenv(envDataDir), "Agent 的数据目录（与 --auto-rollback / --remove-source / --auto-upgrade 合用；默认按用户 / 系统区分，与服务使用的一致——装服务时指定过 --data-dir 的，这里要给同一个）")
	fs.DurationVar(&o.timeout, "online-timeout", defaultOnlineTimeout, "与 --auto-rollback 合用：等新版本连上服务端的时间上限")
	fs.BoolVar(&o.removeSource, "remove-source", false, "升级结束后删除 --from 指定的暂存文件（只能用于数据目录的暂存目录）")
	fs.BoolVar(&o.yes, "yes", false, "升级前核对出这台主机上有不止一个 Agent 身份（升级后在线的机器码可能换掉）时，核对过了也继续升级（没有终端时必须给；只对没有 systemd 的 Linux 主机有意义）")
	fs.StringVar(&autoMode, "auto-upgrade", "", "升级成功之后同时开启自动升级：notify（只提示新版本）或 silent（在允许的时间段内自己下载、验签、升级）；仅 Linux 的 systemd 常驻服务；已经开启时按这次给的模式与时间段更新，不给就保持现状；之后可用 auto-upgrade 命令修改或收回")
	fs.StringVar(&autoWindow, "auto-window", "", "配合 --auto-upgrade silent：允许开始升级的时间段 HH:MM-HH:MM（主机本地时间，可跨午夜；默认不限）")
	if err := parse(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage(env)
			return 0
		}
		env.errorf("参数错误: %v\n（upgrade 通常只认 --user，以及想顺便开启自动升级时的 --auto-upgrade / --auto-window；服务端地址等配置保持安装时的样子，不需要再给）\n", err)
		return 2
	}
	if err := o.validate(runtime.GOOS); err != nil {
		env.errorf("参数错误: %v\n", err)
		return 2
	}
	// 自动升级的同意只能由使用者在这台主机上亲手执行的升级命令写下（#349）：Web 一键升级的专用升级器（--from / --auto-rollback）
	// 不是「使用者的这一次同意」，不能顺带替他开启。两项都在动手升级之前校验，写错了不会升到一半才发现。
	autoOpts, err := upgradeAutoUpgradeOpts(autoMode, autoWindow, runtime.GOOS)
	if err != nil {
		env.errorf("参数错误: %v\n", err)
		return 2
	}
	if autoOpts.Mode != "" && (o.from != "" || o.autoRollback || o.removeSource) {
		env.errorf("参数错误: --auto-upgrade 只用于在这台主机上手动执行的升级命令，不能与 --from / --auto-rollback / --remove-source 合用（Web 一键升级不会替你同意自动升级）\n")
		return 2
	}
	s, err := upgradeRealSys()
	if err != nil {
		env.errorf("%v\n", err)
		return 1
	}
	return runUpgrade(ctx, env, s, o, autoOpts)
}

// upgradeRealSys 是 cmdUpgrade 取「真实系统」的入口。测试里把它换成一个必定报错的函数：
// 那些「应当在动手之前就被拒绝」的参数组合，万一哪天漏过了校验，也只会得到一个失败的退出码，
// 而不会真的去升级跑测试的这台机器上已安装的服务（那可能是使用者正在用的真实 Agent）。
var upgradeRealSys = realSys

// upgradeDefaultDataDir 是升级收尾时「使用者没给 --data-dir、服务单元里也没写」才会用到的默认数据目录。
// 测试里换成临时目录：要是哪天解析顺序出了错，写下的同意文件落在临时目录里被测试抓住，而不是落在这台机器真实的数据目录里。
var upgradeDefaultDataDir = agent.DefaultDataDir

// runUpgrade 是参数都校验完之后的升级本体：换程序、重启服务、打印结果，最后（要求时）开启自动升级。
// 从 cmdUpgrade 里拆出来，是为了能拿假系统直接测「升级成功才写同意」「写失败给补救命令并非零退出」这些行为。
func runUpgrade(ctx context.Context, env Env, s sysOps, o upgradeOptions, autoOpts autoUpgradeOpts) int {
	if s.goos == "windows" {
		if o.from != "" || o.autoRollback {
			env.errorf("参数错误: Windows 暂不支持 --from / --auto-rollback\n")
			return 2
		}
		return upgradeWindows(ctx, env, o.wantUser)
	}
	// 没有 systemd 的 Linux 主机上，原地升级可能让在线的机器码换掉：手动升级先核对身份，说清楚再动手（#371 / Q321）。
	if code, stop := guardUpgradeIdentity(env, s, o); stop {
		return code
	}
	res, err := doUpgradeWith(env, s, o)
	if err != nil {
		env.errorf("升级失败: %v\n", err)
		return 1
	}
	if res.Confirmed {
		env.printf("✅ 已升级 RelayMesh Agent 到 %s，新版本已连上服务端\n", o.expect)
	} else {
		env.printf("✅ 已升级 RelayMesh Agent 到 %s 并重启服务\n", env.Version)
	}
	env.printf("  可执行文件: %s\n", res.BinPath)
	env.printf("  服务配置 : %s（未改动）\n", res.UnitPath)
	if res.PrevPath != "" {
		env.printf("  旧版本   : %s（需要时可手动换回并重启服务）\n", res.PrevPath)
	}
	if res.State != "" {
		env.printf("  服务状态 : %s\n", res.State)
	}
	env.printf("机器码与启用状态不变，不需要在 Web 上重新启用；几秒后主机列表里的版本会更新。\n")
	for _, n := range res.Notes {
		env.printf("\n⚠ %s\n", n)
	}
	// 数据目录：使用者给的优先；没给就用服务单元里写明的（服务读的就是那个目录，装服务时指定过 --data-dir 的主机靠它）；都没有才是默认位置。
	dataDir := o.dataDir
	if dataDir == "" {
		dataDir = res.ServiceDataDir
	}
	if dataDir == "" {
		dataDir = upgradeDefaultDataDir()
	}
	if res.HolderUnit && o.from == "" {
		reportHolderVersion(ctx, env, s.invocation(), res.BinPath, holder.SocketPath(dataDir), "升级")
	}
	if autoOpts.Mode != "" {
		// 升级已经成功、服务已经换上新程序并在运行，这时才写同意（与 install --auto-upgrade 同一条路径）；
		// 写失败不回退升级，只告诉使用者补开的命令，并用非零退出码让脚本与使用者都注意到。
		if !enableAutoUpgradeAfter(env, s, autoOpts, dataDir, o.wantUser, autoStageUpgrade) {
			return 1
		}
	}
	return 0
}
