package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// Windows 的事务式升级引擎（#338 / M5 切片 B）。
//
// 与 Linux 的 `upgrade --auto-rollback`（doUpgradeWith）同一套事务语义：先建账、先留旧程序的备份并记下 SHA-256、再动手，
// 每前进一步先写事务日志；替换后等新版本真的连上 Hub（数据目录里的上线标记），等不到就还原旧程序再启动旧版本。
// 区别只在「怎么停、怎么换、怎么起」：
//   - Windows 上正在运行的 exe 不能被覆盖，所以必须先停掉 Agent 的计划任务并等进程退出，再换文件；
//   - 执行升级的是交接时从旧程序复制出来的升级器映像（<名>-updaterw.exe，由一个一次性计划任务启动），
//     它不是 Agent 任务的子进程，Agent 被停掉时它不受影响；
//   - 被替换的是两个映像：无窗口版 <名>w.exe（计划任务实际运行的，事务日志里的 BinPath）与控制台版 <名>.exe；
//     会话守护进程的映像不动（里面有正在运行的会话；与 Linux 一样，守护进程由所有者另行换新）。
//
// 动手前能失败的事都排在停 Agent 之前（备份、生成新程序的无窗口版本并取 SHA-256、写日志）：它们失败时旧 Agent
// 一直在跑、一个字节没动。一旦停了 Agent，之后任何失败都要把 Agent 重新起来（旧程序已就位就起旧的）。
//
// 流程与平台无关（真实的系统调用由 winOps 注入），所以能在任何平台上用假的系统与真实的文件做单元测试。

const (
	// winUpdaterTaskSuffix 是升级器一次性计划任务相对于 Agent 任务名的后缀（与远程卸载的 -Uninstall 同一做法）。
	winUpdaterTaskSuffix = "-Updater"
	// winUpdaterImageSuffix 是升级器映像的文件名后缀：<名>-updaterw.exe。
	winUpdaterImageSuffix = "-updaterw.exe"
	// winNewImageSuffix 是新程序的无窗口版本在换上之前的临时名字（与 AgentImage 同目录，换上用改名）。
	winNewImageSuffix = ".new"
	// winStopWait 是停掉 Agent 任务后等进程退出的上限。
	winStopWait = 8 * time.Second
)

func winUpdaterTaskName(scope winScope) string { return scope.taskName + winUpdaterTaskSuffix }

func winUpdaterImagePath(scope winScope, name string) string {
	return filepath.Join(scope.binDir, name+winUpdaterImageSuffix)
}

type winUpdateResult struct {
	// Confirmed 表示新版本已确认连上了服务端。
	Confirmed bool
	Commands  []string
	Notes     []string
}

// winUpdate 是一次 Windows 事务式升级的输入与可注入的环境。
type winUpdate struct {
	env Env
	w   winOps
	// host 用来判断主机是不是正在关机（顺延而不是硬上）。
	host *agent.HostProbe
	// txnEnv 注入事务日志的环境（进程是否存活、时钟、开机标识）。
	txnEnv agent.TxnEnv
	job    agent.UpgradeJob
	// rep 是进度上报器（可为 nil）。
	rep *agent.UpgradeReporter
	// timeout 是等新版本上线的上限；零值取 defaultOnlineTimeout。
	timeout time.Duration
}

type winUpgradeRun struct {
	winUpdate
	ctx  context.Context
	spec agent.UpdaterSpec
	win  agent.WinUpdaterSpec
	res  winUpdateResult
	txn  *agent.TxnLog

	expect, from  string
	prevAgent     string // <AgentImage>.prev
	prevConsole   string // <ConsoleImage>.prev
	newAgent      string // <AgentImage>.new：新程序的无窗口版本（换上之前）
	hasConsole    bool
	newSHA        string
	agentSwapped  bool // AgentImage 已经是新程序
	stagedRemoved bool
}

// doUpgradeWindowsTxn 执行一次事务式升级。返回的错误都是给人看的整句话；Confirmed 为真时 err 为 nil。
func doUpgradeWindowsTxn(ctx context.Context, u winUpdate) (winUpdateResult, error) {
	r := &winUpgradeRun{winUpdate: u, ctx: ctx}
	if u.job.Updater == nil || u.job.Updater.Win == nil {
		return r.res, errors.New("作业单里没有 Windows 升级器的参数，无法升级")
	}
	r.spec, r.win = *u.job.Updater, *u.job.Updater.Win
	r.expect, r.from = u.job.ToVersion, u.job.FromVersion
	if r.from == "" {
		r.from = u.env.Version
	}
	if !termproto.ValidAgentVersion(r.expect) {
		return r.res, r.refuse("作业单里的目标版本号不合规，无法判断新版本是否上线")
	}
	if r.timeout <= 0 {
		r.timeout = defaultOnlineTimeout
	}
	r.prevAgent = r.win.AgentImage + prevSuffix
	r.prevConsole = r.win.ConsoleImage + prevSuffix
	r.newAgent = r.win.AgentImage + winNewImageSuffix

	if r.spec.RemoveSource {
		// 暂存的新程序用完即删，不论成败。validate 已把它限定在升级目录里；这里再确认一次它不是已安装的程序。
		defer r.removeStaged()
	}
	// 先跑完再取结果：return r.res, r.run() 会在 run 之前就把 r.res 复制出去。
	err := r.run()
	return r.res, err
}

func (r *winUpgradeRun) removeStaged() {
	if r.stagedRemoved {
		return
	}
	r.stagedRemoved = true
	a, errA := os.Stat(r.spec.Staged)
	if errA != nil {
		return
	}
	for _, installed := range []string{r.win.AgentImage, r.win.ConsoleImage} {
		if b, errB := os.Stat(installed); errB == nil && os.SameFile(a, b) {
			return
		}
	}
	_ = os.Remove(r.spec.Staged)
}

func (r *winUpgradeRun) sch(args ...string) (string, error) {
	r.res.Commands = append(r.res.Commands, "schtasks "+strings.Join(args, " "))
	return r.w.run("schtasks", args...)
}

func (r *winUpgradeRun) note(outcome, detail string) {
	_ = agent.WriteUpgradeNote(r.spec.DataDir, termproto.UpgradeNote{
		Outcome: outcome, From: r.from, To: r.expect, At: time.Now().Unix(), Detail: detail,
	})
}

// advance 把日志前进一步。写不下去只提醒、不中断：替换之后更不能因为日志写不下去就放弃收尾。
func (r *winUpgradeRun) advance(state, reason string) {
	if r.txn == nil {
		return
	}
	if err := r.txn.Advance(state, reason); err != nil {
		r.env.errorf("警告：无法更新升级事务日志（%s）: %v\n", state, err)
	}
}

// abort 在替换程序之前放弃升级：已安装的程序没有被改动，日志收成 interrupted。
func (r *winUpgradeRun) abort(detail string) {
	r.advance(agent.TxnInterrupted, detail)
	r.note(termproto.UpgradeOutcomeFailed, detail)
}

func (r *winUpgradeRun) waitOnline(timeout time.Duration, accept func(agent.OnlineMarker) bool) bool {
	attempts := int(timeout / onlinePollInterval)
	if attempts < 1 {
		attempts = 1
	}
	for i := 0; i < attempts; i++ {
		if m, ok := agent.ReadOnlineMarker(r.spec.DataDir); ok && accept(m) {
			return true
		}
		r.w.wait(onlinePollInterval)
	}
	m, ok := agent.ReadOnlineMarker(r.spec.DataDir)
	return ok && accept(m)
}

// stopAgent 停掉 Agent 的计划任务并等进程退出。ok 为 false 时 why 是原因。
func (r *winUpgradeRun) stopAgent() (ok bool, why string) {
	out, err := r.sch("/End", "/TN", r.win.AgentTask)
	if r.w.waitGone(r.win.AgentImage, winStopWait) {
		return true, ""
	}
	why = fmt.Sprintf("Agent 进程没有在 %d 秒内退出", int(winStopWait/time.Second))
	if err != nil {
		why += fmt.Sprintf("（停止计划任务时返回: %v %s）", err, strings.TrimSpace(out))
	}
	return false, why
}

// startAgent 启动 Agent 的计划任务并等进程出现；没等到就再启动一次，最多 winUpgradeRunAttempts 次（理由见 startAgentTask）。
// 第一次 /Run 本身失败返回错误（任务不存在、没权限等）；之后的重试失败不致命，看门狗会兜底。
func (r *winUpgradeRun) startAgent() error {
	for attempt := 1; attempt <= winUpgradeRunAttempts; attempt++ {
		out, err := r.sch("/Run", "/TN", r.win.AgentTask)
		if err != nil {
			if attempt == 1 {
				return fmt.Errorf("启动计划任务失败: %v %s", err, strings.TrimSpace(out))
			}
			r.res.Notes = append(r.res.Notes, fmt.Sprintf("第 %d 次启动计划任务失败（%v）；之后由计划任务的看门狗在下一个触发点拉起 Agent。", attempt, err))
			return nil
		}
		if r.w.waitStarted(r.win.AgentImage) {
			if attempt > 1 {
				r.res.Notes = append(r.res.Notes, fmt.Sprintf("计划任务前 %d 次启动没有拉起进程（刚停掉旧实例时，任务计划程序有时会忽略马上到来的启动请求），已自动再启动，第 %d 次成功。", attempt-1, attempt))
			}
			return nil
		}
	}
	return nil
}

// restartOld 在「停了 Agent 却没能换上新程序」时把旧 Agent 重新起来（尽力而为：起不来有看门狗兜底）。
func (r *winUpgradeRun) restartOld() {
	if err := r.startAgent(); err != nil {
		r.res.Notes = append(r.res.Notes, "旧版本的 Agent 没能立即重新启动（"+err.Error()+"）；计划任务的看门狗最迟约 5 分钟内会把它拉起。")
	}
}

// refuse 在建账之前就放弃：什么都没改，但 Hub 正等着结果，所以照样留下升级结果并汇报（不然只能等到超时）。
func (r *winUpgradeRun) refuse(msg string) error {
	if termproto.ValidAgentVersion(r.expect) { // 目标版本号本身不合规时没有可写的「结果」，只汇报
		r.note(termproto.UpgradeOutcomeFailed, msg)
	}
	r.rep.Report(termproto.UpgradeStepInterrupted, msg)
	return errors.New(msg)
}

func (r *winUpgradeRun) run() error {
	w := r.win
	r.hasConsole = fileExists(w.ConsoleImage)
	if !fileExists(w.AgentImage) {
		return r.refuse(fmt.Sprintf("找不到已安装的无窗口版程序 %s，无法升级（没有改动任何东西）", w.AgentImage))
	}
	if !fileExists(r.spec.Staged) {
		return r.refuse(fmt.Sprintf("找不到要换上的新程序 %s（没有改动任何东西）", r.spec.Staged))
	}
	if a, errA := os.Stat(r.spec.Staged); errA == nil {
		for _, installed := range []string{w.AgentImage, w.ConsoleImage} {
			if b, errB := os.Stat(installed); errB == nil && os.SameFile(a, b) {
				return r.refuse("要换上的新程序就是已安装的程序本身，没有新版本可以换上（没有改动任何东西）")
			}
		}
	}

	// 主机正在关机 / 即将重启：什么都还没改，直接顺延。顺延不是新版本的错，退还 Agent 已经记下的那次尝试。
	if sig, busy := r.host.Imminent(r.ctx); busy {
		msg := "主机正在关机或即将重启，本次升级已顺延（没有改动任何东西）：" + sig.Detail
		_ = agent.ForgetAutoAttempt(r.spec.DataDir, r.expect, time.Now())
		r.note(termproto.UpgradeOutcomeFailed, msg)
		r.rep.Report(termproto.UpgradeStepInterrupted, msg)
		return errors.New(msg)
	}

	// 先建账：事务日志写不下去就不开始——没有日志就没有恢复保障，此时什么都还没改。
	// 升级器参数的副本一起记进事务日志（不含票据）：升级器被杀、主机重启后，开机触发拉起的升级器靠它找到该停哪个任务、
	// 该还原哪个映像、该删哪个单元，不依赖 15 分钟后就作废的作业单（#343 F4，见 Rerun）。
	txn, err := agent.BeginUpgradeTxn(r.spec.DataDir, agent.UpgradeTxn{From: r.from, To: r.expect, BinPath: w.AgentImage, PrevPath: r.prevAgent, Updater: &r.spec},
		r.timeout, rollbackOnlineTimeout, r.txnEnv)
	if err != nil {
		msg := "无法建立升级事务日志，升级已放弃（没有改动任何东西）: " + err.Error()
		r.note(termproto.UpgradeOutcomeFailed, msg)
		r.rep.Report(termproto.UpgradeStepInterrupted, msg)
		return errors.New(msg)
	}
	r.txn = txn
	// 事务状态每变一次就向 Hub 汇报一次：日志是唯一的状态迁移入口，所以不会漏报任何一步。
	// 成功（confirmed）不汇报：Hub 以新版本自己的握手为准，这里只让上报器把作业单清掉。
	txn.OnState(func(state, reason string) {
		if state == agent.TxnConfirmed {
			r.rep.Complete()
			return
		}
		r.rep.Report(state, reason)
	})
	r.rep.Report(agent.TxnPrepared, "")

	// 上次被杀时遗留的临时文件（安装 / 备份 / 生成无窗口版本写到一半）。
	for _, p := range []string{w.AgentImage, r.prevAgent, w.ConsoleImage, r.prevConsole} {
		agent.SweepStaleTemp(filepath.Dir(p), agent.TempPrefix(p), time.Hour, time.Now())
	}
	// 留旧程序：新版本起不来时靠它还原。留不下来就不要开始——此时什么都还没改。
	if err := installBinary(w.AgentImage, r.prevAgent); err != nil {
		r.abort("无法保存旧版本，升级已放弃: " + err.Error())
		return fmt.Errorf("无法把旧程序保存为 %s，升级已放弃（没有改动任何东西）: %w", r.prevAgent, err)
	}
	if r.hasConsole {
		if err := installBinary(w.ConsoleImage, r.prevConsole); err != nil {
			r.abort("无法保存旧版本的控制台程序，升级已放弃: " + err.Error())
			return fmt.Errorf("无法把控制台版旧程序保存为 %s，升级已放弃（没有改动任何东西）: %w", r.prevConsole, err)
		}
	}
	// 生成新程序的无窗口版本：事务日志里的 NewSHA 是它的 SHA-256（计划任务运行的就是它，不是暂存的原件）。
	if err := copyAsGUI(r.spec.Staged, r.newAgent); err != nil {
		r.abort("无法生成新程序的无窗口版本，升级已放弃: " + err.Error())
		return fmt.Errorf("无法生成新程序的无窗口版本，升级已放弃（没有改动任何东西）: %w", err)
	}
	defer func() {
		if !r.agentSwapped {
			_ = os.Remove(r.newAgent)
		}
	}()
	// 备份必须与被备份的程序一模一样，并连同新程序的 SHA-256 一起记进日志：
	// 恢复时靠它们分辨磁盘上现在是旧程序还是新程序，而不是相信日志「应该」走到了哪一步。
	var prevSHA string
	if prevSHA, r.newSHA, err = upgradeFingerprints(w.AgentImage, r.prevAgent, r.newAgent); err != nil {
		r.abort("无法确认旧版本的备份完好，升级已放弃: " + err.Error())
		return fmt.Errorf("无法确认旧版本的备份完好，升级已放弃（没有改动任何东西）: %w", err)
	}
	if err := txn.Update(func(t *agent.UpgradeTxn) { t.PrevSHA, t.NewSHA, t.State = prevSHA, r.newSHA, agent.TxnBackedUp }); err != nil {
		r.abort("无法写下升级事务日志，升级已放弃: " + err.Error())
		return fmt.Errorf("无法写下升级事务日志，升级已放弃（没有改动任何东西）: %w", err)
	}
	// 清掉旧标记：升级之后才出现的标记才算数。
	agent.RemoveOnlineMarker(r.spec.DataDir)

	// 停 Agent：正在运行的映像无法被替换。守护进程不在此列，它有自己的映像和任务。
	if ok, why := r.stopAgent(); !ok {
		r.abort("无法停掉旧的 Agent，升级已放弃: " + why)
		r.restartOld()
		return fmt.Errorf("无法停掉旧的 Agent，升级已放弃，旧版本没有被改动: %s", why)
	}
	cleanStaleBinaries(filepath.Dir(w.AgentImage))

	// 换上。无窗口版先换（计划任务运行的就是它），换不上就到此为止：旧程序原封不动，把旧 Agent 重新起来。
	if err := renameReplace(r.newAgent, w.AgentImage); err != nil {
		// 改名成功之后才报错的情形以磁盘为准，别把「其实已经换上了」当成没换。
		if sha, errSHA := agent.FileSHA256(w.AgentImage); errSHA == nil && sha == r.newSHA {
			r.env.errorf("警告：程序已经换成新版本，但落盘时报错（%v），继续升级\n", err)
		} else {
			r.abort("替换程序失败，旧版本没有被改动: " + err.Error())
			r.restartOld()
			return fmt.Errorf("替换 %s 失败，旧版本没有被改动，已把旧 Agent 重新启动: %w", w.AgentImage, err)
		}
	}
	r.agentSwapped = true
	// 控制台版（手动命令行用）跟着换；换不上（比如有人正开着它）不影响计划任务运行的新版本，只记一条提示。
	if r.hasConsole {
		if err := installBinary(r.spec.Staged, w.ConsoleImage); err != nil {
			r.res.Notes = append(r.res.Notes, fmt.Sprintf("控制台版程序 %s 没能换上新版本（%v）；计划任务运行的无窗口版已经是新版本，不影响 Agent。", w.ConsoleImage, err))
		}
	}
	r.advance(agent.TxnSwapped, "")

	// 只启动 Agent 的任务。守护进程不动：它里面有正在运行的会话。
	r.advance(agent.TxnRestarted, "")
	restartFailure := ""
	if err := r.startAgent(); err != nil {
		restartFailure = "可执行文件已经换成新版本，但" + err.Error()
	}
	return r.settle(restartFailure)
}

// settle 是换上之后的收尾：等新版本真的连上服务端；等不到（或根本没能启动）就还原旧程序。
func (r *winUpgradeRun) settle(restartFailure string) error {
	if restartFailure == "" {
		onNew := func(m agent.OnlineMarker) bool { return m.Version == r.expect }
		if r.waitOnline(r.timeout, onNew) {
			r.res.Confirmed = true
			r.note(termproto.UpgradeOutcomeOK, "")
			r.advance(agent.TxnConfirmed, "新版本已连上服务端")
			return nil
		}
	}

	reason := fmt.Sprintf("新版本 %s 没有在 %d 秒内连上服务端", r.expect, int(r.timeout/time.Second))
	if restartFailure != "" {
		reason = "替换后无法启动计划任务"
		// 启动被拒绝多半是因为主机正在关机 / 重启：这不是新版本的错，不占用「同一版本最多试两次」的预算。
		if sig, busy := r.host.Imminent(r.ctx); busy {
			reason += "（主机正在关机或即将重启：" + sig.Detail + "）"
			_ = agent.ForgetAutoAttempt(r.spec.DataDir, r.expect, time.Now())
		}
	}
	r.advance(agent.TxnRollingBack, reason)

	// 先停掉新版本再还原：它可能已被看门狗拉起、正在反复崩溃，占着映像文件。
	if ok, why := r.stopAgent(); !ok {
		detail := reason + "，而且无法停掉新版本的 Agent 去还原旧版本: " + why
		r.note(termproto.UpgradeOutcomeFailed, detail)
		r.advance(agent.TxnFailed, detail)
		return fmt.Errorf("%s。旧程序保存在 %s，请在任务管理器里结束它后手动换回", detail, r.prevAgent)
	}
	if err := installBinary(r.prevAgent, r.win.AgentImage); err != nil {
		detail := reason + "，而且还原旧版本失败: " + err.Error()
		r.note(termproto.UpgradeOutcomeFailed, detail)
		r.advance(agent.TxnFailed, detail)
		return fmt.Errorf("%s；还原旧版本也失败了。旧程序保存在 %s，请手动换回并启动计划任务 %s", reason, r.prevAgent, r.win.AgentTask)
	}
	if r.hasConsole && fileExists(r.prevConsole) {
		if err := installBinary(r.prevConsole, r.win.ConsoleImage); err != nil {
			r.res.Notes = append(r.res.Notes, fmt.Sprintf("控制台版程序 %s 没能还原（%v）；计划任务运行的无窗口版已经还原，不影响 Agent。", r.win.ConsoleImage, err))
		}
	}
	rolledBack := fmt.Sprintf("%s，已还原为旧版本 %s", reason, orUnknown(r.from))
	r.note(termproto.UpgradeOutcomeRolledBack, rolledBack)
	agent.RemoveOnlineMarker(r.spec.DataDir)

	if err := r.startAgent(); err != nil {
		r.note(termproto.UpgradeOutcomeFailed, reason+"，已还原旧版本，但启动计划任务失败: "+err.Error())
		// 磁盘上已经是旧程序：日志收成 rolled_back，计划任务下次（重新）启动起来的就是旧版本。
		r.advance(agent.TxnRolledBack, reason+"，已还原旧版本，但启动计划任务失败: "+err.Error())
		return fmt.Errorf("%s；旧版本已还原，但启动计划任务失败: %v", reason, err)
	}
	onOld := func(m agent.OnlineMarker) bool {
		if r.from != "" {
			return m.Version == r.from
		}
		return m.Version != r.expect
	}
	if !r.waitOnline(rollbackOnlineTimeout, onOld) {
		r.note(termproto.UpgradeOutcomeFailed, reason+"；已还原旧版本，但它也没有连上服务端")
		r.advance(agent.TxnFailed, reason+"；已还原旧版本，但它也没有连上服务端，需要人工检查")
		return fmt.Errorf("%s；已还原旧版本，但它也没有在 %d 秒内连上服务端：请在主机上查看 Agent 的日志（数据目录里的 agent.log）",
			reason, int(rollbackOnlineTimeout/time.Second))
	}
	r.advance(agent.TxnRolledBack, reason+"，已还原为旧版本并确认它重新连上了服务端")
	return fmt.Errorf("%s，已还原为旧版本并确认它重新连上了服务端", reason)
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}
