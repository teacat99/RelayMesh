//go:build !windows

package cli

// Windows 升级器的补跑（#343 F4，用户 Q278 选 a）。实测（Windows 虚拟机，W4b）：升级器在写完 restarted 后被杀、新程序起不来、
// 主机重启——开机后没有任何人再去执行「新版本没连上 → 还原」，主机停在坏版本上。补救是让升级器任务带开机触发器，
// 开机时再拉起一个升级器去收拾摊子。现场不是手工摆的：用真实的引擎走到某一步再把它「杀掉」（crashAt），留下它真实留下的
// 事务日志、映像与备份，再加上升级器真实留下的认领，然后让「开机拉起的升级器」（runUpdater）去收拾。要钉住的几件事：
//   - 它从不重做升级：认领文件还在（或作业单没了）就走补跑；事务没收尾时交给 TxnRecovery（与 Agent 自己的启动恢复同一套代码），
//     已经是终态或没有事务时只清理升级器自己的任务与映像（触发器随任务消失）；
//   - 方向永远是回到已知良好的状态：新版本窗口内连上了就确认；窗口过了没连上就停掉它、还原两个映像、把 Agent 任务启动起来；
//     磁盘上已经是备份的内容时不再停 Agent；备份本身一个字节都不动；
//   - 升级器参数取自事务日志里的副本（作业单 15 分钟后就作废）；两边都没有、或路径对不上时什么都不动；
//   - 没收尾就放手：事务、任务与认领都留着，下次开机再试；认领者还活着时什么都不碰；
//   - 终态之后的收尾：删任务（触发器随之消失）、挪开映像、删暂存的新程序、撤认领；failed 的终态如实返回非零。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// rerunClock 是假时钟：升级器每「睡」一次它就前进一次，所以 6 分钟的窗口在测试里瞬间走完。
type rerunClock struct{ now time.Time }

func (c *rerunClock) Now() time.Time          { return c.now }
func (c *rerunClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// rerunRig 在 winRig 上换上假时钟，并能摆出「升级器被杀、主机重启之后」的现场。
type rerunRig struct {
	*winRig
	clk   *rerunClock
	boot  string
	alive map[int]bool // 哪些进程号还活着（默认全都死了，包括测试进程自己——事务与认领的主人就是它）
	// images 是「哪个映像正被哪些进程号运行」（假的进程列表，补跑靠它认出活着的是不是升级器）；Agent 的映像另由 running 决定。
	images map[string][]int
}

func newRerunRig(t *testing.T) *rerunRig {
	t.Helper()
	r := newWinRig(t)
	// 起点取真实的现在：带 Hub 的作业单是按真实时间写的（15 分钟有效），假时钟不能把它推到过期之后。
	rr := &rerunRig{winRig: r, clk: &rerunClock{now: time.Now()}, boot: "boot-1", alive: map[int]bool{}, images: map[string][]int{}}
	r.w.now, r.w.sleep = rr.clk.Now, rr.clk.Advance
	r.w.procs = func(image string) []int {
		if pids, ok := rr.images[image]; ok {
			return pids
		}
		return r.procs(image)
	}
	r.txnEnv = agent.TxnEnv{
		Now:      rr.clk.Now,
		PidAlive: func(pid int) bool { return rr.alive[pid] },
		BootID:   func() string { return rr.boot },
	}
	return rr
}

// windowsLike 让开机标识像真的 Windows 一样取不到（恒为空）：重启之后只能靠进程号判断旧进程还在不在。
func (rr *rerunRig) windowsLike() {
	rr.txnEnv.BootID = func() string { return "" }
}

func (rr *rerunRig) driver() winUpdaterDriver {
	return winUpdaterDriver{env: rr.env, w: rr.w, host: rr.host, txnEnv: rr.txnEnv, timeout: rr.timeout}
}

// rerun 走真正的入口 runUpdater：补跑与否由它按认领文件与作业单判断。
func (rr *rerunRig) rerun() int {
	return runUpdater(context.Background(), rr.env, rr.dataDir, rr.driver())
}

// withHub 让作业单带上一个测试用 Hub，引擎的每一步都会真的报上去。要在 killedAt 之前调用。
func (rr *rerunRig) withHub() *reportHub {
	rr.t.Helper()
	hub := newReportHub(rr.t)
	rr.attachReporter(rr.t, hub)
	return hub
}

// killedAt 让真实的引擎在第 n 次 ev（"end" / "run"）命令处被杀，摆出升级器被杀之后的现场：
// 事务停在那一步、映像与备份是引擎真实留下的样子、升级器的认领还在。还没有重启——要重启的测试自己调 reboot。
func (rr *rerunRig) killedAt(ev string, n int) {
	rr.t.Helper()
	rr.crashAt(ev, n)
	rr.updateUntilCrash()
	rr.hook = nil
	// 从这一刻起才算「补跑」：引擎自己执行过的命令不算。
	rr.cmds, rr.ends, rr.runs, rr.runningTags = nil, 0, 0, nil
	if rr.rep != nil {
		rr.rep.Close(5 * time.Second) // 被杀之前报出去的步骤早就到了 Hub
	}
	// 真被杀的进程不会跑 defer（引擎被 Goexit 时会），暂存的新程序因此还留在升级目录里。
	if err := os.WriteFile(rr.staged, winImage(peSubsystemCUI, winNewTag), 0o755); err != nil {
		rr.t.Fatal(err)
	}
	rr.claim()
}

// claim 落下认领：认领者是测试进程自己，是死是活由 alive 与开机标识决定。
func (rr *rerunRig) claim() {
	rr.t.Helper()
	if _, err := agent.ClaimUpgradeJob(rr.stage, rr.job.ID, rr.txnEnv); err != nil {
		rr.t.Fatal(err)
	}
}

// claimBy 把认领改成另一个进程的（用来模拟「别的升级器还在干活」）。
func (rr *rerunRig) claimBy(pid int) {
	rr.t.Helper()
	data, err := json.Marshal(agent.UpgradeClaim{ID: rr.job.ID, PID: pid, BootID: rr.boot, At: rr.clk.Now().Unix()})
	if err != nil {
		rr.t.Fatal(err)
	}
	if err := os.WriteFile(agent.UpgradeClaimPath(rr.stage), data, 0o600); err != nil {
		rr.t.Fatal(err)
	}
}

// reboot 模拟主机重启：开机标识变了，进程都没了，过了一会儿。
func (rr *rerunRig) reboot() {
	rr.boot = "boot-2"
	rr.running = false
	rr.clk.Advance(90 * time.Second)
}

// restoreOld 把两个映像放回备份的内容（模拟「还原其实做完了」）。
func (rr *rerunRig) restoreOld() {
	rr.t.Helper()
	for _, img := range []string{rr.agentImg, rr.consoleImg} {
		if err := installBinary(img+prevSuffix, img); err != nil {
			rr.t.Fatal(err)
		}
	}
}

// patchTxn 直接改写事务日志的 JSON（模拟旧版本留下的事务、被人改过的日志、Agent 已经收了尾的日志）。
func (rr *rerunRig) patchTxn(edit func(m map[string]any)) {
	rr.t.Helper()
	path := agent.UpgradeTxnPath(rr.dataDir)
	data, err := os.ReadFile(path)
	if err != nil {
		rr.t.Fatal(err)
	}
	m := map[string]any{}
	if err := json.Unmarshal(data, &m); err != nil {
		rr.t.Fatal(err)
	}
	edit(m)
	data, err = json.Marshal(m)
	if err != nil {
		rr.t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		rr.t.Fatal(err)
	}
}

func (rr *rerunRig) wantCmds(want ...string) {
	rr.t.Helper()
	if strings.Join(rr.cmds, "\n") != strings.Join(want, "\n") {
		rr.t.Fatalf("执行过的命令不对:\n 实际 %q\n 想要 %q", rr.cmds, want)
	}
}

func (rr *rerunRig) wantTidy() {
	rr.t.Helper()
	if fileExists(rr.updImg) {
		rr.t.Error("升级器自己的映像应已挪开")
	}
	if fileExists(rr.staged) {
		rr.t.Error("暂存的新程序应已删除")
	}
	if _, ok := agent.ReadUpgradeClaim(rr.stage); ok {
		rr.t.Error("收拾完之后应撤掉认领")
	}
}

func (rr *rerunRig) wantImages(tag string) {
	rr.t.Helper()
	if got := rr.tagAt(rr.agentImg); got != tag {
		rr.t.Fatalf("无窗口版应是 %q，实际 %q", tag, got)
	}
	if got := rr.tagAt(rr.consoleImg); got != tag {
		rr.t.Fatalf("控制台版应是 %q，实际 %q", tag, got)
	}
}

func (rr *rerunRig) wantBackupIntact(agentSHA, consoleSHA string) {
	rr.t.Helper()
	if rr.sha(rr.agentImg+prevSuffix) != agentSHA || rr.sha(rr.consoleImg+prevSuffix) != consoleSHA {
		rr.t.Fatal("旧程序的备份一个字节都不能动")
	}
}

// ---------- W4b：新程序起不来 + 升级器被杀 + 主机重启 ----------

func TestWinRerunRollsBackWhenTheNewProgramNeverComesOnlineAfterAReboot(t *testing.T) {
	rr := newRerunRig(t)
	hub := rr.withHub()
	oldGUI, oldConsole := rr.sha(rr.agentImg), rr.sha(rr.consoleImg)
	rr.killedAt("run", 1) // 换上新程序之后、启动之前被杀（升级器已把 Agent 任务停掉）
	rr.reboot()
	rr.connectsAs[winNewTag] = false // 新程序起不来（这里等价于一直没连上）
	before := rr.txn()
	if before.State != agent.TxnRestarted || before.Updater == nil {
		t.Fatalf("前提：事务应停在 restarted 并带着升级器参数: %+v", before)
	}
	start := rr.clk.now
	var logs []string
	rr.txnEnv.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	if code := rr.rerun(); code != 0 {
		t.Fatalf("补跑应成功收尾，退出 %d\n输出: %s\n错误: %s", code, out(rr.env), errOut(rr.env))
	}
	rr.wantImages(winOldTag)
	if rr.sha(rr.agentImg) != oldGUI || rr.sha(rr.consoleImg) != oldConsole {
		t.Fatal("两个映像都应还原成旧程序的原样")
	}
	// 还原时 RestoreRunningBinary 把坏版本映像挪成了 .old；Agent 已经停了它不再被占用，应当顺手删掉（真机实测留下过）。
	if fileExists(rr.agentImg + ".old") {
		t.Error("还原之后不该把挪开的坏版本映像（.old）留在程序目录里")
	}
	// 接手的那句日志只说一次（窗口里每次轮询都会再进恢复），且称呼据实：补跑的升级器不是被还原的那个进程。
	took := 0
	for _, l := range logs {
		if strings.Contains(l, "接手一次没有人负责的升级事务") {
			took++
			if !strings.Contains(l, "已安装程序的版本") || strings.Contains(l, "本进程版本") {
				t.Errorf("接手的那句应称「已安装程序的版本」: %s", l)
			}
		}
	}
	if took != 1 {
		t.Errorf("接手的那句应只说一次，实际 %d 次: %q", took, logs)
	}
	rr.wantBackupIntact(oldGUI, oldConsole)
	tx := rr.txn()
	if tx.ID != before.ID {
		t.Fatalf("补跑不能另开一份事务：%s → %s", before.ID, tx.ID)
	}
	if tx.State != agent.TxnRolledBack || !strings.Contains(tx.Reason, "没有连上") {
		t.Fatalf("应收在 rolled_back 并写明原因: %+v", tx)
	}
	if waited := rr.clk.now.Sub(start); waited < winRerunConfirmWindow || waited > winRerunBudget {
		t.Fatalf("应等满窗口（%v）再还原、且不超过预算（%v），实际 %v", winRerunConfirmWindow, winRerunBudget, waited)
	}
	// 顺序：先停（新程序可能卡着）→ 还原 → 启动旧版本 → 收尾删自己的任务。
	rr.wantCmds(
		"schtasks /End /TN "+rr.task,
		"schtasks /Run /TN "+rr.task,
		"schtasks /Delete /TN "+rr.updTask+" /F",
	)
	if !rr.running || rr.runningTags[len(rr.runningTags)-1] != winOldTag {
		t.Fatal("还原之后应把旧版本启动起来")
	}
	if m, ok := agent.ReadOnlineMarker(rr.dataDir); !ok || m.Version != winOldVersion {
		t.Fatalf("旧版本重新连上之后上线标记应是旧版本: %+v", m)
	}
	if n := rr.note(); n.Outcome != termproto.UpgradeOutcomeRolledBack || !strings.Contains(n.Detail, "已还原为旧版本 "+winOldVersion) {
		t.Fatalf("升级结果不对: %+v", n)
	}
	// 升级器已经死了，没人替这次升级向 Hub 报终态：补跑要报，序号接着被杀之前报过的往下排。
	hub.wantSteps("prepared:1", "backed_up:2", "swapped:3", "restarted:4", "rolled_back:5")
	rr.wantTidy()
}

func TestWinRerunStopsANewProgramThatIsRunningButNeverConnects(t *testing.T) {
	rr := newRerunRig(t)
	oldGUI, oldConsole := rr.sha(rr.agentImg), rr.sha(rr.consoleImg)
	rr.killedAt("run", 1)
	rr.reboot()
	rr.running = true // 开机触发拉起的新程序还活着（卡住、一直连不上），占着映像
	rr.connectsAs[winNewTag] = false

	if code := rr.rerun(); code != 0 {
		t.Fatalf("退出 %d: %s", code, errOut(rr.env))
	}
	rr.wantImages(winOldTag)
	rr.wantBackupIntact(oldGUI, oldConsole)
	if rr.ends != 1 || rr.runs != 1 {
		t.Fatalf("应是 停一次 → 启一次: ends=%d runs=%d", rr.ends, rr.runs)
	}
	if tx := rr.txn(); tx.State != agent.TxnRolledBack {
		t.Fatalf("应收在 rolled_back: %+v", tx)
	}
	rr.wantTidy()
}

func TestWinRerunConfirmsWithoutTouchingAnythingWhenTheNewProgramComesOnlineInTime(t *testing.T) {
	rr := newRerunRig(t)
	hub := rr.withHub()
	rr.killedAt("run", 1)
	rr.reboot()
	start := rr.clk.now
	// 新程序开机后慢慢才连上（网络、DNS 还在陆续就绪）：两分钟后上线标记出现。
	rr.w.sleep = func(d time.Duration) {
		rr.clk.Advance(d)
		if rr.clk.now.Sub(start) > 2*time.Minute {
			if err := agent.WriteOnlineMarker(rr.dataDir, winNewVersion, rr.clk.now); err != nil {
				t.Fatal(err)
			}
		}
	}

	if code := rr.rerun(); code != 0 {
		t.Fatalf("退出 %d: %s", code, errOut(rr.env))
	}
	rr.wantImages(winNewTag) // 新版本连上了，程序一个字节不动
	if tx := rr.txn(); tx.State != agent.TxnConfirmed {
		t.Fatalf("窗口内连上应确认: %+v", tx)
	}
	rr.wantCmds("schtasks /Delete /TN " + rr.updTask + " /F") // 不停、不启，只删自己的任务
	if n := rr.note(); n.Outcome != termproto.UpgradeOutcomeOK {
		t.Fatalf("结果应是成功: %+v", n)
	}
	hub.wantSteps("prepared:1", "backed_up:2", "swapped:3", "restarted:4") // 成功不是步骤，不报
	rr.wantTidy()
}

// ---------- 其余的现场 ----------

func TestWinRerunDoesNotStopTheAgentWhenTheDiskAlreadyHoldsTheBackup(t *testing.T) {
	// 还原其实做完了（磁盘上已经是旧程序），只是事务没来得及收尾：不用等窗口、更不能把 Agent 再停一次。
	rr := newRerunRig(t)
	oldGUI, oldConsole := rr.sha(rr.agentImg), rr.sha(rr.consoleImg)
	rr.killedAt("run", 1)
	rr.restoreOld()
	rr.reboot()
	start := rr.clk.now

	if code := rr.rerun(); code != 0 {
		t.Fatalf("退出 %d: %s", code, errOut(rr.env))
	}
	if tx := rr.txn(); tx.State != agent.TxnRolledBack {
		t.Fatalf("磁盘上已是旧程序，事务应收尾为 rolled_back: %+v", tx)
	}
	if waited := rr.clk.now.Sub(start); waited >= time.Minute {
		t.Fatalf("不该再等窗口: %v", waited)
	}
	rr.wantCmds("schtasks /Delete /TN " + rr.updTask + " /F")
	rr.wantImages(winOldTag)
	rr.wantBackupIntact(oldGUI, oldConsole)
	rr.wantTidy()
}

func TestWinRerunLeavesTheProgramsAloneWhenTheAgentAlreadyClosedTheTransaction(t *testing.T) {
	// 升级器被杀后，Agent 自己（新程序起得来、没连上）已经把事务收了尾：补跑只清理自己的任务与映像。
	rr := newRerunRig(t)
	oldGUI, oldConsole := rr.sha(rr.agentImg), rr.sha(rr.consoleImg)
	rr.killedAt("run", 1)
	rr.restoreOld()
	rr.patchTxn(func(m map[string]any) {
		m["state"], m["reason"] = agent.TxnRolledBack, "Agent 已还原"
	})
	rr.reboot()

	if code := rr.rerun(); code != 0 {
		t.Fatalf("退出 %d: %s", code, errOut(rr.env))
	}
	rr.wantCmds("schtasks /Delete /TN " + rr.updTask + " /F")
	rr.wantImages(winOldTag)
	rr.wantBackupIntact(oldGUI, oldConsole)
	if tx := rr.txn(); tx.State != agent.TxnRolledBack || tx.Reason != "Agent 已还原" {
		t.Fatalf("终态的事务不该被动: %+v", tx)
	}
	if !strings.Contains(out(rr.env), "没有未收尾的升级事务") {
		t.Fatalf("应说明只做清理: %q", out(rr.env))
	}
	rr.wantTidy()
}

func TestWinRerunClosesAnUpgradeThatWasInterruptedBeforeTheSwap(t *testing.T) {
	// 替换之前升级器就被杀了：已安装的程序没动，事务收成 interrupted，不还原任何东西，也不去启动什么。
	rr := newRerunRig(t)
	hub := rr.withHub()
	oldGUI, oldConsole := rr.sha(rr.agentImg), rr.sha(rr.consoleImg)
	rr.killedAt("end", 1) // 备份做完、停 Agent 之前
	rr.reboot()

	if code := rr.rerun(); code != 0 {
		t.Fatalf("退出 %d: %s", code, errOut(rr.env))
	}
	tx := rr.txn()
	if tx.State != agent.TxnInterrupted || !strings.Contains(tx.Reason, "没有被改动") {
		t.Fatalf("应收在 interrupted 并说明程序没有被改动: %+v", tx)
	}
	rr.wantImages(winOldTag)
	rr.wantBackupIntact(oldGUI, oldConsole)
	rr.wantCmds("schtasks /Delete /TN " + rr.updTask + " /F")
	hub.wantSteps("prepared:1", "backed_up:2", "interrupted:3")
	rr.wantTidy()
}

func TestWinRerunTakesTheUpdaterParametersFromTheJobWhenTheTransactionHasNone(t *testing.T) {
	// 旧版本留下的事务没有升级器参数：作业单还有效就用它的；路径与事务里的程序对得上才动手。
	rr := newRerunRig(t)
	hub := newReportHub(t)
	oldGUI, oldConsole := rr.sha(rr.agentImg), rr.sha(rr.consoleImg)
	rr.killedAt("run", 1)
	rr.patchTxn(func(m map[string]any) { delete(m, "updater") })
	job := agent.NewUpgradeJob(reportTestID, reportTestTicket, hub.srv.URL, agent.TrustOptions{Insecure: true}, winOldVersion, winNewVersion, rr.clk.Now())
	job.Updater = rr.job.Updater
	if err := agent.WriteUpgradeJob(rr.stage, job); err != nil { // 写作业单会清掉认领，所以在它之后重新认领
		t.Fatal(err)
	}
	rr.claim()
	rr.reboot()
	rr.connectsAs[winNewTag] = false

	if code := rr.rerun(); code != 0 {
		t.Fatalf("退出 %d: %s", code, errOut(rr.env))
	}
	rr.wantImages(winOldTag)
	rr.wantBackupIntact(oldGUI, oldConsole)
	if tx := rr.txn(); tx.State != agent.TxnRolledBack {
		t.Fatalf("应收在 rolled_back: %+v", tx)
	}
	hub.wantSteps("rolled_back:1") // 作业单里的票据照样能用来汇报
	rr.wantTidy()
}

func TestWinRerunRecognisesTheOldProgramEvenWhenTheOldVersionIsUnknown(t *testing.T) {
	// 手动升级没给 --from：事务里 From 为空。磁盘上已是旧程序时仍要认出「旧版本」，不再白等窗口。
	rr := newRerunRig(t)
	rr.killedAt("run", 1)
	rr.restoreOld()
	rr.patchTxn(func(m map[string]any) { m["from"] = "" })
	rr.reboot()
	start := rr.clk.now

	if code := rr.rerun(); code != 0 {
		t.Fatalf("退出 %d: %s", code, errOut(rr.env))
	}
	if tx := rr.txn(); tx.State != agent.TxnRolledBack {
		t.Fatalf("应收在 rolled_back: %+v", tx)
	}
	if waited := rr.clk.now.Sub(start); waited >= time.Minute {
		t.Fatalf("不该再等窗口: %v", waited)
	}
	rr.wantCmds("schtasks /Delete /TN " + rr.updTask + " /F")
	rr.wantImages(winOldTag)
}

func TestWinRerunDoesNotTouchTheProgramsWhenTheTransactionLogIsUnreadable(t *testing.T) {
	// 作业单（带升级器参数）还有效，事务日志却读不懂：什么程序都不动，只清掉自己的任务与映像（别让触发器每次开机都白跑），并让人去检查。
	rr := newRerunRig(t)
	rr.killedAt("run", 1)
	job := agent.NewUpgradeJob(reportTestID, reportTestTicket, "https://hub.example.com", agent.TrustOptions{Insecure: true}, winOldVersion, winNewVersion, rr.clk.Now())
	job.Updater = rr.job.Updater
	if err := agent.WriteUpgradeJob(rr.stage, job); err != nil {
		t.Fatal(err)
	}
	rr.claim()
	if err := os.WriteFile(agent.UpgradeTxnPath(rr.dataDir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	rr.reboot()

	if code := rr.rerun(); code != 1 {
		t.Fatalf("读不懂应返回非零，实际 %d", code)
	}
	rr.wantImages(winNewTag)
	rr.wantCmds("schtasks /Delete /TN " + rr.updTask + " /F")
	if !strings.Contains(errOut(rr.env), "读不懂") {
		t.Fatalf("应说明原因并让人检查: %q", errOut(rr.env))
	}
	rr.wantTidy()
}

func TestWinRerunRefusesWhenNeitherTheTransactionNorTheJobKnowsTheUpdaterParameters(t *testing.T) {
	rr := newRerunRig(t)
	rr.killedAt("run", 1)
	rr.patchTxn(func(m map[string]any) { delete(m, "updater") }) // 没有作业单（作废了），事务里也没有参数
	rr.reboot()

	if code := rr.rerun(); code != 1 {
		t.Fatalf("没有参数应拒绝（退出 1），实际 %d", code)
	}
	rr.wantCmds() // 一条命令都不能执行
	rr.wantImages(winNewTag)
	if tx := rr.txn(); tx.State != agent.TxnRestarted {
		t.Fatalf("事务不该被动: %+v", tx)
	}
	if _, ok := agent.ReadUpgradeClaim(rr.stage); !ok {
		t.Fatal("什么都没处理，认领不能撤")
	}
	if !strings.Contains(errOut(rr.env), "没有 Windows 升级器的参数") {
		t.Fatalf("应说明原因: %q", errOut(rr.env))
	}
}

func TestWinRerunRefusesWhenTheParametersDoNotMatchTheTransaction(t *testing.T) {
	rr := newRerunRig(t)
	rr.killedAt("run", 1)
	rr.reboot()
	// 事务里记的程序路径被改成了别处：参数与事务对不上，不据此做有特权的动作。
	rr.patchTxn(func(m map[string]any) { m["bin"] = rr.binDir + string(os.PathSeparator) + "other.exe" })

	if code := rr.rerun(); code != 1 {
		t.Fatalf("对不上应拒绝，实际退出 %d", code)
	}
	rr.wantCmds()
	rr.wantImages(winNewTag)
	if !strings.Contains(errOut(rr.env), "对不上") {
		t.Fatalf("应说明原因: %q", errOut(rr.env))
	}
}

func TestWinRerunRefusesWhenTheParametersBelongToAnotherDataDir(t *testing.T) {
	rr := newRerunRig(t)
	rr.killedAt("run", 1)
	rr.reboot()
	// 参数自洽（暂存程序在它自己的升级目录里，能通过读取时的校验），但数据目录不是这次命令行给的那个。
	other := filepath.Join(t.TempDir(), "other-data")
	rr.patchTxn(func(m map[string]any) {
		u := m["updater"].(map[string]any)
		u["data_dir"] = other
		u["staged"] = filepath.Join(agent.UpgradeDir(other), "relaymesh-agent.new")
	})
	if tx := rr.txn(); tx.Updater == nil || tx.Updater.DataDir != other {
		t.Fatalf("前提：改过的参数应能通过读取时的校验: %+v", tx.Updater)
	}

	if code := rr.rerun(); code != 1 {
		t.Fatalf("数据目录对不上应拒绝，实际退出 %d", code)
	}
	rr.wantCmds()
	rr.wantImages(winNewTag)
	if !strings.Contains(errOut(rr.env), "不一致") {
		t.Fatalf("应说明原因: %q", errOut(rr.env))
	}
}

func TestWinRerunWaitsLongerThanTheAgentsOwnRecoveryWindow(t *testing.T) {
	// 新程序能起来时由 Agent 自己先处理（窗口短），补跑只兜底「新程序连进程都起不来」：窗口必须比 Agent 的长，
	// 预算必须比窗口长（否则永远等不到还原）。
	if winRerunConfirmWindow <= agent.DefaultTxnConfirmWindow {
		t.Fatalf("补跑的窗口 %v 必须比 Agent 自己的 %v 长", winRerunConfirmWindow, agent.DefaultTxnConfirmWindow)
	}
	if winRerunBudget <= winRerunConfirmWindow {
		t.Fatalf("补跑的预算 %v 必须比窗口 %v 长，否则还没轮到还原就放手了", winRerunBudget, winRerunConfirmWindow)
	}
}

func TestWinRerunHealGivesUpWhenTheBudgetRunsOutBeforeTheWindowDoes(t *testing.T) {
	rr := newRerunRig(t)
	rr.killedAt("run", 1)
	rr.reboot()
	rr.connectsAs[winNewTag] = false
	ws := *rr.job.Updater.Win
	start := rr.clk.now

	if rr.driver().healTxn(context.Background(), rr.env, rr.dataDir, rr.stage, ws, 2*time.Minute) {
		t.Fatal("预算（2 分钟）比窗口短，应在还原之前放手")
	}
	if waited := rr.clk.now.Sub(start); waited < 2*time.Minute || waited > 2*time.Minute+winRerunPoll {
		t.Fatalf("应恰好用完预算再放手: %v", waited)
	}
	rr.wantCmds()
	rr.wantImages(winNewTag)
	if tx := rr.txn(); tx.State != agent.TxnRestarted {
		t.Fatalf("放手时事务原样: %+v", tx)
	}
}

func TestWinRerunRestoreDoesNotStopTheAgentWhenTheDiskAlreadyHoldsTheBackup(t *testing.T) {
	// 还原函数自己的保险：已安装的程序与备份一致时，什么都不做（不停 Agent、不改文件）。
	rr := newRerunRig(t)
	rr.killedAt("run", 1)
	rr.restoreOld()
	rr.running = true // 好好运行着的旧版本
	ws := *rr.job.Updater.Win
	run := &winUpgradeRun{winUpdate: winUpdate{env: rr.env, w: rr.w, host: rr.host, txnEnv: rr.txnEnv}, win: ws}

	if err := rr.driver().restoreForRerun(run, rr.env, ws, rr.agentImg+prevSuffix, rr.agentImg); err != nil {
		t.Fatal(err)
	}
	rr.wantCmds()
	if !rr.running {
		t.Fatal("不该把好好运行的旧版本停掉")
	}
}

func TestWinRerunTouchesNothingWhileTheOtherUpdaterIsStillAlive(t *testing.T) {
	rr := newRerunRig(t)
	rr.killedAt("run", 1)
	const other = 424242
	rr.claimBy(other)
	rr.alive[other] = true
	rr.images[rr.updImg] = []int{other} // 认领者还活着（正以升级器的身份运行着），主机也没有重启过：它在干活

	if code := rr.rerun(); code != 0 {
		t.Fatalf("另一个升级器在干活，本进程应安静退出（0），实际 %d: %s", code, errOut(rr.env))
	}
	rr.wantCmds()
	rr.wantImages(winNewTag)
	if tx := rr.txn(); tx.State != agent.TxnRestarted {
		t.Fatalf("事务不该被动: %+v", tx)
	}
	if c, ok := agent.ReadUpgradeClaim(rr.stage); !ok || c.PID != other {
		t.Fatalf("别人的认领不能撤、不能改: %+v %v", c, ok)
	}
	if !fileExists(rr.staged) || !fileExists(rr.updImg) {
		t.Fatal("别人还在用的暂存程序与升级器映像不能动")
	}
}

func TestWinRerunFallsBackToTheProcessNumberAloneWhenThereIsNoProcessList(t *testing.T) {
	// 没有进程列表函数时（只有测试会这样；与 wintask.go 里其余地方对 procs == nil 的宽容一致）退回只看进程号：
	// 认领者的进程号还活着，就别动。
	rr := newRerunRig(t)
	rr.killedAt("run", 1)
	const other = 424242
	rr.claimBy(other)
	rr.alive[other] = true
	rr.w.procs = nil

	if code := rr.rerun(); code != 0 {
		t.Fatalf("另一个升级器在干活，本进程应安静退出（0），实际 %d: %s", code, errOut(rr.env))
	}
	rr.wantCmds()
	if tx := rr.txn(); tx.State != agent.TxnRestarted {
		t.Fatalf("事务不该被动: %+v", tx)
	}
	if c, ok := agent.ReadUpgradeClaim(rr.stage); !ok || c.PID != other {
		t.Fatalf("别人的认领不能撤、不能改: %+v %v", c, ok)
	}
}

// ---------- 进程号重用（Windows 没有开机标识，补跑恰恰发生在重启之后） ----------

func TestWinRerunIgnoresAClaimWhoseProcessNumberNowBelongsToAnotherProgram(t *testing.T) {
	// 重启后，认领里那个升级器的进程号被别的程序占了（进程在、但不是升级器）：不能把它当成「别人在干活」而退出——
	// 触发器只在开机触发一次，退出就等于主机停在坏版本上。
	rr := newRerunRig(t)
	rr.windowsLike()
	oldGUI, oldConsole := rr.sha(rr.agentImg), rr.sha(rr.consoleImg)
	rr.killedAt("run", 1)
	const reused = 31337
	rr.claimBy(reused)
	rr.alive[reused] = true // 进程号被重用：那个进程在（只看进程号会误判），但运行的不是升级器（假的进程列表 rr.images 里没有它）
	rr.reboot()
	rr.connectsAs[winNewTag] = false

	if code := rr.rerun(); code != 0 {
		t.Fatalf("进程号被重用不该拦住补跑，退出 %d\n输出: %s\n错误: %s", code, out(rr.env), errOut(rr.env))
	}
	rr.wantImages(winOldTag)
	rr.wantBackupIntact(oldGUI, oldConsole)
	if tx := rr.txn(); tx.State != agent.TxnRolledBack {
		t.Fatalf("应收在 rolled_back: %+v", tx)
	}
	rr.wantTidy()
}

func TestWinRerunDoesNotWaitOutTheStallLimitWhenTheTransactionOwnersProcessNumberWasReused(t *testing.T) {
	// 事务日志里的负责人（死掉的升级器）的进程号被别的程序重用：恢复若信了「它还活着」，会白等一个停滞上限才肯接手。
	rr := newRerunRig(t)
	rr.windowsLike()
	rr.killedAt("run", 1)
	rr.claimBy(999) // 认领者已死
	// 事务的负责人（测试进程）的进程号被重用：那个进程在（只看进程号会误判），但运行的不是升级器（rr.images 里没有它）。
	rr.alive[os.Getpid()] = true
	rr.reboot()
	rr.connectsAs[winNewTag] = false
	start := rr.clk.now

	if code := rr.rerun(); code != 0 {
		t.Fatalf("退出 %d: %s", code, errOut(rr.env))
	}
	if tx := rr.txn(); tx.State != agent.TxnRolledBack {
		t.Fatalf("应收在 rolled_back: %+v", tx)
	}
	if waited := rr.clk.now.Sub(start); waited > winRerunConfirmWindow+30*time.Second {
		t.Fatalf("负责人的进程号被重用，不该再白等停滞上限：等了 %v（窗口 %v）", waited, winRerunConfirmWindow)
	}
}

func TestWinRerunLeavesALiveConsoleUpgradeItsStallLimitBeforeTakingOver(t *testing.T) {
	// 事务的负责人是手动运行的控制台程序（relaymesh-agent upgrade）且还活着：不是巧合重用，补跑要先让它干活，
	// 事务停滞满了上限才接手。
	rr := newRerunRig(t)
	rr.windowsLike()
	rr.killedAt("run", 1)
	rr.claimBy(999)
	rr.alive[os.Getpid()] = true
	rr.images[rr.consoleImg] = []int{os.Getpid()} // 事务的负责人（测试进程）正以控制台程序的身份运行着
	rr.reboot()
	rr.connectsAs[winNewTag] = false
	start := rr.clk.now

	if code := rr.rerun(); code != 0 {
		t.Fatalf("退出 %d: %s", code, errOut(rr.env))
	}
	if tx := rr.txn(); tx.State != agent.TxnRolledBack {
		t.Fatalf("停滞上限过后应接手并还原: %+v", tx)
	}
	if waited := rr.clk.now.Sub(start); waited < winRerunConfirmWindow+30*time.Second {
		t.Fatalf("负责人还活着，应先等它：只等了 %v（窗口 %v）", waited, winRerunConfirmWindow)
	}
}

func TestWinRerunGivesUpWithoutCleaningUpWhenItIsAskedToStop(t *testing.T) {
	// 没收尾就放手：事务、任务与认领都留着，下次开机再试。认领不能撤——撤掉的话，作业单若还有效，
	// 下次开机拉起的升级器会把它当成一次全新的交接。
	rr := newRerunRig(t)
	rr.killedAt("run", 1)
	rr.reboot()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if code := rr.driver().Rerun(ctx, rr.env, rr.dataDir); code != 1 {
		t.Fatalf("放手应返回非零，实际 %d", code)
	}
	rr.wantCmds()
	if tx := rr.txn(); tx.State != agent.TxnRestarted {
		t.Fatalf("事务应原样留着: %+v", tx)
	}
	if _, ok := agent.ReadUpgradeClaim(rr.stage); !ok {
		t.Fatal("放手时认领要留着")
	}
	if !fileExists(rr.updImg) || !fileExists(rr.staged) {
		t.Fatal("放手时升级器映像与暂存程序要留着")
	}
	if !strings.Contains(errOut(rr.env), "已放手") {
		t.Fatalf("应说明放手: %q", errOut(rr.env))
	}
}

func TestWinRerunEndsInFailedHonestlyWhenTheNewProgramCannotBeStopped(t *testing.T) {
	rr := newRerunRig(t)
	oldGUI, oldConsole := rr.sha(rr.agentImg), rr.sha(rr.consoleImg)
	rr.killedAt("run", 1)
	rr.reboot()
	rr.running = true
	rr.endNoKill = true // 新程序拒绝被停掉
	rr.connectsAs[winNewTag] = false

	if code := rr.rerun(); code != 1 {
		t.Fatalf("收尾为 failed 应返回非零，实际 %d", code)
	}
	tx := rr.txn()
	if tx.State != agent.TxnFailed || !strings.Contains(tx.Reason, "无法停掉") {
		t.Fatalf("应收在 failed 并写明原因: %+v", tx)
	}
	rr.wantImages(winNewTag) // 没停掉就没还原：映像原样
	rr.wantBackupIntact(oldGUI, oldConsole)
	if !strings.Contains(errOut(rr.env), rr.agentImg+prevSuffix) {
		t.Fatalf("要告诉人旧程序的备份在哪: %q", errOut(rr.env))
	}
	// 终态：触发器没有再留着的意义，任务与认领照常清掉；没还原成功就不去启动任何东西。
	rr.wantCmds("schtasks /End /TN "+rr.task, "schtasks /Delete /TN "+rr.updTask+" /F")
	rr.wantTidy()
}

// ---------- 入口与任务定义 ----------

type rerunnableDriver struct {
	*fakeUpdaterDriver
	reruns int
}

func (d *rerunnableDriver) Rerun(context.Context, Env, string) int {
	d.reruns++
	return 7
}

func TestRunUpdaterOnlyTakesTheRerunPathWhenThisIsNotAFreshHandoff(t *testing.T) {
	newDriver := func() *rerunnableDriver {
		return &rerunnableDriver{fakeUpdaterDriver: &fakeUpdaterDriver{txnEnv: agent.TxnEnv{BootID: func() string { return "b" }}}}
	}
	t.Run("全新的交接：作业单有效、没有认领 → 照常执行", func(t *testing.T) {
		dataDir := updaterJobFixture(t, "https://hub.example.com", time.Now())
		d := newDriver()
		if code := runUpdater(context.Background(), testEnv(t), dataDir, d); code != 0 || d.runs != 1 || d.reruns != 0 {
			t.Fatalf("应照常执行: code=%d runs=%d reruns=%d", code, d.runs, d.reruns)
		}
	})
	t.Run("认领文件还在 → 补跑，不照作业单重做", func(t *testing.T) {
		dataDir := updaterJobFixture(t, "https://hub.example.com", time.Now())
		if _, err := agent.ClaimUpgradeJob(agent.UpgradeDir(dataDir), reportTestID, agent.TxnEnv{BootID: func() string { return "b" }}); err != nil {
			t.Fatal(err)
		}
		d := newDriver()
		if code := runUpdater(context.Background(), testEnv(t), dataDir, d); code != 7 || d.runs != 0 || d.reruns != 1 {
			t.Fatalf("应走补跑并把退出码原样交回: code=%d runs=%d reruns=%d", code, d.runs, d.reruns)
		}
	})
	t.Run("没有作业单 → 补跑", func(t *testing.T) {
		d := newDriver()
		if code := runUpdater(context.Background(), testEnv(t), t.TempDir(), d); code != 7 || d.runs != 0 || d.reruns != 1 {
			t.Fatalf("没有作业单应走补跑: code=%d runs=%d reruns=%d", code, d.runs, d.reruns)
		}
	})
	t.Run("作业单里没有升级器参数 → 补跑（它不是为这个升级器写的）", func(t *testing.T) {
		dataDir := filepath.Join(t.TempDir(), "data")
		j := agent.NewUpgradeJob(reportTestID, reportTestTicket, "https://hub.example.com", agent.TrustOptions{}, "1", "2", time.Now())
		if err := agent.WriteUpgradeJob(agent.UpgradeDir(dataDir), j); err != nil {
			t.Fatal(err)
		}
		d := newDriver()
		if code := runUpdater(context.Background(), testEnv(t), dataDir, d); code != 7 || d.runs != 0 || d.reruns != 1 {
			t.Fatalf("没有升级器参数的作业单应走补跑: code=%d runs=%d reruns=%d", code, d.runs, d.reruns)
		}
	})
	t.Run("作业单已作废 → 补跑", func(t *testing.T) {
		dataDir := updaterJobFixture(t, "https://hub.example.com", time.Now().Add(-time.Hour))
		d := newDriver()
		if code := runUpdater(context.Background(), testEnv(t), dataDir, d); code != 7 || d.runs != 0 || d.reruns != 1 {
			t.Fatalf("作废的作业单应走补跑: code=%d runs=%d reruns=%d", code, d.runs, d.reruns)
		}
	})
	t.Run("驱动不支持补跑（launchd / procd）→ 行为不变：接手已死认领者的认领，照作业单执行", func(t *testing.T) {
		dataDir := updaterJobFixture(t, "https://hub.example.com", time.Now())
		stage := agent.UpgradeDir(dataDir)
		if _, err := agent.ClaimUpgradeJob(stage, reportTestID, agent.TxnEnv{BootID: func() string { return "old-boot" }}); err != nil {
			t.Fatal(err)
		}
		d := &fakeUpdaterDriver{txnEnv: agent.TxnEnv{BootID: func() string { return "new-boot" }}}
		if code := runUpdater(context.Background(), testEnv(t), dataDir, d); code != 0 || d.runs != 1 {
			t.Fatalf("不支持补跑的驱动应照旧接手执行: code=%d runs=%d", code, d.runs)
		}
	})
}

func TestRenderTaskXMLStartOnlyKeepsTheBootOrLogonTriggerButNotTheWatchdog(t *testing.T) {
	base := taskSpec{Description: "d", Command: `C:\x\a.exe`, Arguments: "updater run", Start: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}

	sys := base
	sys.System, sys.StartOnly = true, true
	x := renderTaskXML(sys)
	if !strings.Contains(x, "<BootTrigger>") || strings.Contains(x, "TimeTrigger") || strings.Contains(x, "Repetition") {
		t.Fatalf("系统级只该有开机触发器:\n%s", x)
	}

	usr := base
	usr.User, usr.StartOnly = `DESK\alice`, true
	x = renderTaskXML(usr)
	if !strings.Contains(x, "<LogonTrigger>") || strings.Contains(x, "BootTrigger") || strings.Contains(x, "TimeTrigger") || strings.Contains(x, "Repetition") {
		t.Fatalf("用户级只该有登录触发器:\n%s", x)
	}

	// 默认（Agent 自己的任务）仍然是 开机/登录 + 看门狗；OnDemand 仍然没有任何触发器，且优先于 StartOnly。
	sys.StartOnly = false
	if x = renderTaskXML(sys); !strings.Contains(x, "<BootTrigger>") || !strings.Contains(x, "<TimeTrigger>") {
		t.Fatalf("Agent 自己的任务应保留看门狗:\n%s", x)
	}
	sys.OnDemand, sys.StartOnly = true, true
	if x = renderTaskXML(sys); strings.Contains(x, "<Triggers>") {
		t.Fatalf("OnDemand 不该有任何触发器:\n%s", x)
	}
}
