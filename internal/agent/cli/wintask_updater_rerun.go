package cli

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// Windows 升级器的补跑（#343 F4）。
//
// 实测（Windows 虚拟机，W4b，系统级）：升级到一个起不来的新版本，升级器在写完 restarted 后被杀，随后主机重启——
// 开机后 Agent 任务的开机触发把新程序拉起来、它立刻退出，每 5 分钟再试一次，没有任何一方去执行「新版本没连上 → 还原」：
// 升级器已经死了，Agent 的恢复要靠新程序跑起来才能工作。主机停在坏版本上，直到有人手动把 .prev 放回去。
//
// 补救：升级器任务带一个开机（用户级为登录）触发器（见 startWinUpdater）。升级途中升级器被杀、主机又重启时，它在开机后
// 把升级器再拉起来；这次启动不是为一次全新的交接而来的——认领文件还在，说明上一个升级器认领过作业却没有走完（新的交接由
// WriteUpgradeJob 清掉旧认领）。补跑的升级器就走这里，而不是照作业单把升级重做一遍：
//   - 它从不开始新的升级：BeginUpgradeTxn 在「程序已被替换、负责人没了」时本来就拒绝，认领也只在认领者已经不在时才接手；
//   - 事务没收尾：交给 agent.TxnRecovery 判断与收尾，与 Agent 自己的启动恢复是同一套代码（以磁盘上程序的 SHA-256 为准，
//     不信日志；新版本连上了就确认，窗口内没连上就还原备份并校验，只还原校验过的备份）。区别只有两点：窗口比 Agent 自己的
//     多一分钟（Agent 能起来时由它先处理，结论一致），还原之后由本进程把 Agent 任务启动起来而不是退出进程；
//   - 事务已经是终态、或根本没有事务：什么都不改，只把升级器自己的任务与映像删掉——开机触发器随任务一起消失。
//     这是触发器的退场机制：升级器正常走完时 Finish 就删了；被杀后 Agent 自己把事务收了尾的，下次开机补跑时清掉；
//   - 没能收尾（窗口 + 还原超过预算）就放手：事务、任务与认领都留着，触发器下次开机再试。认领不能撤：它是「这份作业认领过
//     却没走完」的记号，撤掉的话，作业单若还有效，下次开机拉起的升级器会把这当成一次全新的交接。
//
// 升级器参数取自事务日志里的副本（作业单 15 分钟后就作废）；两边都没有、或与事务里的程序路径对不上时什么都不做。
// 「负责人还活着吗」不能只看进程号（Windows 没有开机标识，重启后进程号会被重用），见 imageLiveness。

const (
	// winRerunConfirmWindow 是补跑等新版本自己连上 Hub 的上限：比 Agent 自己的恢复窗口多留一分钟。
	winRerunConfirmWindow = agent.DefaultTxnConfirmWindow + time.Minute
	// winRerunBudget 是补跑最多干多久：等窗口 + 还原 + 余量；超过就放手，下次开机再试。
	winRerunBudget = winRerunConfirmWindow + 5*time.Minute
	// winRerunPoll 是补跑查看事务进展的间隔。
	winRerunPoll = 5 * time.Second
	// winUnknownOldVersion 是升级前的版本号未知（手动升级没给 --from）而磁盘上已是旧程序时，交给恢复判断「运行的是旧版本」用的占位。
	winUnknownOldVersion = "(旧版本)"
)

// Rerun 实现 updaterRerunner：处理一次「不是为全新交接而来」的升级器启动，返回进程退出码。
func (d winUpdaterDriver) Rerun(ctx context.Context, env Env, dataDir string) int {
	stage := agent.UpgradeDir(dataDir)
	txn, hasTxn, txnErr := agent.ReadUpgradeTxn(dataDir)
	job, jobOK := agent.ReadUpgradeJob(stage, d.w.clock())

	// 升级器参数：事务日志里的副本优先（不会作废），其次是还有效的作业单。先于认领：参数不可信就什么都不碰。
	var spec *agent.UpdaterSpec
	switch {
	case hasTxn && txn.Updater != nil:
		spec = txn.Updater
	case jobOK && job.Updater != nil:
		spec = job.Updater
	}
	if spec == nil || spec.Win == nil {
		env.errorf("升级器补跑：事务日志与作业单里都没有 Windows 升级器的参数，什么都不做（升级器的任务与映像留给下次升级或卸载清理）\n")
		return 1
	}
	if !samePath(spec.DataDir, dataDir) {
		env.errorf("升级器补跑：命令行的数据目录（%s）与升级器参数里的（%s）不一致，拒绝执行\n", dataDir, spec.DataDir)
		return 1
	}
	ws := *spec.Win
	if hasTxn && !samePath(ws.AgentImage, txn.BinPath) {
		env.errorf("升级器补跑：事务里的程序（%s）与升级器参数里的（%s）对不上，拒绝执行\n", txn.BinPath, ws.AgentImage)
		return 1
	}
	d.txnEnv = d.imageLiveness(ws) // 认领与恢复判断「负责人还活着吗」都用它（理由见 imageLiveness）

	// 认领：与别的升级器互斥。认领者还活着就退出（它在干活）；已经不在了才接手。标识沿用上一个认领的。
	claimID := "rerun"
	switch c, ok := agent.ReadUpgradeClaim(stage); {
	case ok:
		claimID = c.ID
	case jobOK:
		claimID = job.ID
	case hasTxn:
		claimID = txn.ID
	}
	if _, err := agent.ClaimUpgradeJob(stage, claimID, d.txnEnv); err != nil {
		if errors.Is(err, agent.ErrUpgradeClaimed) {
			env.printf("另一个升级器还在处理这次升级，本进程退出\n")
			return 0
		}
		env.errorf("无法认领升级作业: %v\n", err)
		return 1
	}
	// 认领只在补跑收拾完（升级器自己的任务与映像都删了）之后才撤：没收尾就放手时认领要留着，它是「这份作业认领过却没走完」的
	// 记号——撤掉的话，作业单若还有效，下次开机拉起的升级器会当成一次全新的交接，照作业单把升级重做一遍。

	code := 0
	switch {
	case txnErr != nil:
		// 读不懂就不动程序：什么都判断不了。但这个任务再留着也没有用，清掉它，别让触发器每次开机都白跑。
		env.errorf("升级器补跑：事务日志读不懂（%v），不改动任何程序；请人工检查 Agent 是否正常\n", txnErr)
		code = 1
	case hasTxn && !txn.Terminal():
		env.printf("升级器补跑：上一次升级（%s → %s）停在 %s，接手收尾\n", orUnknown(txn.From), txn.To, txn.State)
		if !d.healTxn(ctx, env, dataDir, stage, ws, winRerunBudget) {
			env.errorf("升级器补跑：升级事务没有在 %d 分钟内收尾，已放手；升级器任务保留，下次开机再试\n", int(winRerunBudget/time.Minute))
			return 1
		}
		if t, ok, _ := agent.ReadUpgradeTxn(dataDir); ok && t.State == agent.TxnFailed {
			env.errorf("升级器补跑：事务收尾为 failed：%s；需要人工检查（旧程序的备份保存在 %s）\n", t.Reason, ws.AgentImage+prevSuffix)
			code = 1
		}
	default:
		env.printf("升级器补跑：没有未收尾的升级事务，只清理升级器自己的任务与映像\n")
	}
	// 暂存的新程序用完即删（升级器被杀时来不及删）；它在升级目录里，不会是已安装的程序，removeStaged 也会再核对一次。
	if spec.RemoveSource {
		(&winUpgradeRun{win: ws, spec: *spec}).removeStaged()
	}
	d.Finish(agent.UpgradeJob{Updater: spec})
	agent.RemoveUpgradeClaim(stage)
	return code
}

// imageLiveness 返回补跑用的「负责人还活着吗」判断：进程号存在，并且那个进程运行的是本次安装的升级器或控制台程序映像。
//
// 不能只看进程号。Windows 取不到开机标识（HostProbe.BootID 恒为空），而补跑恰恰发生在主机重启之后：认领文件与事务日志里
// 记的是重启前那个升级器的进程号，开机早期它很可能已经被别的进程重用。只看进程号会把「已经死了的升级器」误判成还活着：
// 认领被当成别人的而直接退出（触发器只在开机触发一次，主机就停在坏版本上），事务也要白等一个停滞上限才肯接手。
// 对上映像就排除了这种巧合；本进程自己不在 runningImages 的结果里（它不含自己），认领里写的若恰好就是本进程的进程号，
// ClaimUpgradeJob 会当成自己的认领。没有提供进程列表函数时（只有测试里会这样）退回只看进程号。
// 真正的并发由任务计划程序兜着：升级器任务是 IgnoreNew，同一个任务的第二个实例起不来。
func (d winUpdaterDriver) imageLiveness(ws agent.WinUpdaterSpec) agent.TxnEnv {
	env := d.txnEnv
	if d.w.procs == nil {
		return env
	}
	env.PidAlive = func(pid int) bool {
		for _, image := range []string{ws.UpdaterImage, ws.ConsoleImage} {
			if image == "" {
				continue
			}
			for _, p := range d.w.procs(image) {
				if p == pid {
					return true
				}
			}
		}
		return false
	}
	return env
}

// healTxn 让没收尾的事务收尾，返回 true 表示事务已经是终态；budget 之内没收尾（或被要求停止）返回 false。
func (d winUpdaterDriver) healTxn(ctx context.Context, env Env, dataDir, stage string, ws agent.WinUpdaterSpec, budget time.Duration) bool {
	run := &winUpgradeRun{winUpdate: winUpdate{env: env, w: d.w, host: d.host, txnEnv: d.txnEnv}, ctx: ctx, win: ws}
	defer func() {
		for _, n := range run.res.Notes {
			env.printf("提示：%s\n", n)
		}
	}()
	logf := func(format string, args ...any) { env.errorf("升级进度汇报: "+format+"\n", args...) }
	rec := &agent.TxnRecovery{
		TxnEnv:        d.txnEnv,
		DataDir:       dataDir,
		BinPath:       ws.AgentImage,
		VersionLabel:  "已安装程序的版本", // 补跑的升级器是旧程序的副本，不是被还原的那个进程；Version 是从磁盘判断出来的
		ConfirmWindow: winRerunConfirmWindow,
		Restore:       func(src, dst string) error { return d.restoreForRerun(run, env, ws, src, dst) },
		Restart:       run.startAgent,
		Report:        func(to, step, detail string) { agent.ReportRecoveryStep(stage, to, step, detail, logf) },
	}
	settled := func() bool {
		t, ok, _ := agent.ReadUpgradeTxn(dataDir)
		return !ok || t.Terminal()
	}
	deadline := d.w.clock().Add(budget)
	for {
		t, ok, _ := agent.ReadUpgradeTxn(dataDir)
		if !ok || t.Terminal() {
			return true
		}
		rec.Version = installedVersionOf(t, ws.AgentImage)
		if _, err := rec.Step(); err != nil {
			// 设了 Restart 就不会有 ErrUpgradeRestart；走到这里是没预料到的错误：放手，不硬来。
			env.errorf("升级器补跑：恢复出错: %v\n", err)
			return settled()
		}
		if settled() {
			return true
		}
		if ctx.Err() != nil || !d.w.clock().Before(deadline) {
			return false
		}
		d.w.wait(winRerunPoll)
	}
}

// installedVersionOf 按磁盘上已安装的程序判断「现在会运行的是哪个版本」，交给恢复去分辨该确认还是该还原：
// 与备份一致的是旧版本（还原做完了、只是事务没来得及收尾）；其余按新版本算（等它连上，等不到就还原）。
func installedVersionOf(t agent.UpgradeTxn, image string) string {
	if sha, err := agent.FileSHA256(image); err == nil && t.PrevSHA != "" && sha == t.PrevSHA {
		if t.From != "" {
			return t.From
		}
		return winUnknownOldVersion
	}
	return t.To
}

// restoreForRerun 是补跑时「把备份放回已安装位置」的实现。
func (d winUpdaterDriver) restoreForRerun(run *winUpgradeRun, env Env, ws agent.WinUpdaterSpec, src, dst string) error {
	// 磁盘上已经是备份的内容（还原做完了，只是事务没来得及收尾）：不用停 Agent，更不能把一个好好运行的旧版本再停一次。
	if a, errA := agent.FileSHA256(src); errA == nil {
		if b, errB := agent.FileSHA256(dst); errB == nil && a == b {
			return nil
		}
	}
	// 新版本可能被开机触发或看门狗拉起、正在反复崩溃或卡住，占着映像：先停掉它再还原。
	if ok, why := run.stopAgent(); !ok {
		return errors.New("无法停掉新版本的 Agent: " + why)
	}
	if err := agent.RestoreRunningBinary(src, dst); err != nil {
		return err
	}
	// RestoreRunningBinary 为了应付「映像正在运行」，总是先把现有的映像改名挪成 .old 再放入备份。这里 Agent 已经停了
	// （上面等到了进程退出），挪开的坏版本不再被占用，顺手删掉，免得它留在程序目录里等下次升级或卸载（真机实测留下过）；
	// 删不掉（被安全软件占着等）就算了，下次升级或卸载照旧会清理。
	_ = os.Remove(dst + ".old")
	// 控制台版（手动命令行用）跟着还原；失败不影响计划任务运行的无窗口版。
	if prev := ws.ConsoleImage + prevSuffix; fileExists(prev) {
		if err := installBinary(prev, ws.ConsoleImage); err != nil {
			env.printf("提示：控制台版程序 %s 没能还原（%v）；计划任务运行的无窗口版已经还原，不影响 Agent。\n", ws.ConsoleImage, err)
		}
	}
	return nil
}
