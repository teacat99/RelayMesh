//go:build !windows

package cli

// 升级器被打断（关机、被杀、被安全软件结束）之后，由 Agent 一侧的启动恢复（agent.TxnRecovery）接手。
// 这里把两半接起来测：真实的引擎在某一步「被杀」，留下它真实留下的现场（事务日志、磁盘上的映像、备份），
// 再让「被任务计划程序拉起来的 Agent」用 Windows 注入的还原函数（agent.RestoreRunningBinary）去收尾。
// 单独测引擎、单独测恢复，都发现不了两边对「路径 / SHA-256 / 状态」的理解不一致；这条缝要接起来测。

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// crashAt 让引擎在第 n 次 ev（"end" / "run"）命令处「被杀」：那条命令还没有生效，引擎的 goroutine 直接消失，
// 事务日志与磁盘停在那一刻。（Goexit 会执行 defer，所以暂存文件的清理会照常发生——这是与真实被杀的一点小偏差，
// 不影响要验证的事：事务日志、映像与备份。）
func (r *winRig) crashAt(ev string, n int) {
	r.hook = func(e string, k int) {
		if e == ev && k == n {
			runtime.Goexit()
		}
	}
}

// updateUntilCrash 在单独的 goroutine 里跑引擎，等它结束（正常返回或被 crashAt 杀掉）。
func (r *winRig) updateUntilCrash() {
	r.t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.update()
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		r.t.Fatal("引擎没有在预期的时间内结束或被打断")
	}
}

// restartedAgent 是升级器消失之后、被任务计划程序（看门狗）重新拉起来的 Agent 的启动恢复。
// version 是它运行的版本（取决于磁盘上此刻是哪个映像），clock 由测试推进。注入的还原函数与真实 Windows 一致。
func (r *winRig) restartedAgent(version string, clock *time.Time) *agent.TxnRecovery {
	return &agent.TxnRecovery{
		TxnEnv:        agent.TxnEnv{Now: func() time.Time { return *clock }, PidAlive: func(int) bool { return false }},
		DataDir:       r.dataDir,
		Version:       version,
		ConfirmWindow: time.Minute,
		Restore:       agent.RestoreRunningBinary,
	}
}

func TestWinUpgradeKilledAfterTheSwapIsRolledBackByTheRestartedAgent(t *testing.T) {
	r := newWinRig(t)
	oldGUI := r.sha(r.agentImg)
	r.crashAt("run", 1) // 换上新程序之后、启动之前，升级器被杀；Agent 的任务已被它停掉
	r.updateUntilCrash()

	// 现场：事务已记到「重启」这一步（启动命令还没生效），磁盘上已是新程序，备份是旧程序，Agent 没在运行。
	tx := r.txn()
	if tx.State != agent.TxnRestarted || tx.Terminal() {
		t.Fatalf("应停在 restarted: %+v", tx)
	}
	if r.tagAt(r.agentImg) != winNewTag || r.sha(r.agentImg+prevSuffix) != oldGUI {
		t.Fatal("现场：已安装的应是新程序，备份是旧程序的原样副本")
	}
	if r.running {
		t.Fatal("现场：Agent 的任务已被停掉")
	}
	if tx.BinPath != r.agentImg || tx.PrevPath != r.agentImg+prevSuffix {
		t.Fatalf("日志里的路径要能让 Agent 侧的恢复直接用: %+v", tx)
	}

	// 看门狗拉起的是磁盘上的新程序：新版本起来了，但一直没有连上服务端（没有上线标记）。
	clock := time.Now()
	rec := r.restartedAgent(winNewVersion, &clock)
	if active, err := rec.Step(); err != nil || !active {
		t.Fatalf("窗口内应继续等新版本自己连上: active=%v err=%v", active, err)
	}
	if r.tagAt(r.agentImg) != winNewTag {
		t.Fatal("窗口还没过，不能动程序")
	}
	clock = clock.Add(2 * time.Minute)
	if _, err := rec.Step(); !errors.Is(err, agent.ErrUpgradeRestart) {
		t.Fatalf("窗口过了应还原并要求进程退出: %v", err)
	}
	// 运行中的映像被「改名挪开」后放回了备份：磁盘上又是旧程序的原样，新程序留在 .old 里等下次清理。
	if r.sha(r.agentImg) != oldGUI {
		t.Fatal("还原后已安装的无窗口版应是旧程序的原样")
	}
	if r.tagAt(r.agentImg+".old") != winNewTag {
		t.Fatal("被换下的新程序应改名留在 .old（运行中的映像不能被覆盖）")
	}
	if got := r.txn().State; got != agent.TxnRollingBack {
		t.Fatalf("进程退出之前事务应停在 rolling_back: %s", got)
	}
	// 控制台版不在 Agent 侧恢复的范围内（计划任务不使用它）；它的备份还在，需要时可以手动换回。
	if r.tagAt(r.consoleImg+prevSuffix) != winOldTag {
		t.Fatal("控制台版旧程序的备份应还在")
	}

	// 退出后看门狗拉起旧程序：旧版本的启动恢复把事务收尾。
	old := r.restartedAgent(winOldVersion, &clock)
	if _, err := old.Step(); err != nil {
		t.Fatal(err)
	}
	tx = r.txn()
	if tx.State != agent.TxnRolledBack || !tx.Terminal() {
		t.Fatalf("旧版本运行起来后事务应收在 rolled_back: %+v", tx)
	}
	if n := r.note(); n.Outcome != termproto.UpgradeOutcomeRolledBack || n.To != winNewVersion {
		t.Fatalf("应给 Hub 留下回滚的结果: %+v", n)
	}
}

func TestWinUpgradeKilledAfterTheSwapIsConfirmedWhenTheNewAgentConnects(t *testing.T) {
	r := newWinRig(t)
	r.crashAt("run", 1)
	r.updateUntilCrash()
	if got := r.txn().State; got != agent.TxnRestarted {
		t.Fatalf("应停在 restarted: %s", got)
	}
	// 看门狗拉起新程序，这次它连上了服务端（新版本写下上线标记）。
	if err := agent.WriteOnlineMarker(r.dataDir, winNewVersion, time.Now()); err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	if _, err := r.restartedAgent(winNewVersion, &clock).Step(); err != nil {
		t.Fatalf("新版本已连上，应确认而不是还原: %v", err)
	}
	tx := r.txn()
	if tx.State != agent.TxnConfirmed {
		t.Fatalf("应确认: %+v", tx)
	}
	if r.tagAt(r.agentImg) != winNewTag {
		t.Fatal("确认后已安装的应还是新程序")
	}
	if n := r.note(); n.Outcome != termproto.UpgradeOutcomeOK {
		t.Fatalf("应给 Hub 留下成功的结果: %+v", n)
	}
}

func TestWinUpgradeKilledBeforeTheSwapLeavesTheOldProgramAndIsClosedOut(t *testing.T) {
	r := newWinRig(t)
	oldGUI := r.sha(r.agentImg)
	r.crashAt("end", 1) // 备份做完、停 Agent 之前（日志在 backed_up）升级器被杀
	r.updateUntilCrash()

	tx := r.txn()
	if tx.State != agent.TxnBackedUp {
		t.Fatalf("应停在 backed_up: %+v", tx)
	}
	if tx.NewSHA == "" || tx.NewSHA == tx.PrevSHA {
		t.Fatalf("备份完成时就要把新程序的 SHA-256 记进日志（恢复靠它判断磁盘上是新还是旧）: %+v", tx)
	}
	if r.sha(r.agentImg) != oldGUI {
		t.Fatal("还没动手，已安装的程序应原封不动")
	}
	// 旧 Agent 一直在跑（或被看门狗重新拉起来的还是旧程序）：恢复把事务收成 interrupted，什么文件都不改。
	clock := time.Now()
	if _, err := r.restartedAgent(winOldVersion, &clock).Step(); err != nil {
		t.Fatal(err)
	}
	if got := r.txn(); got.State != agent.TxnInterrupted || !strings.Contains(got.Reason, "没有被改动") {
		t.Fatalf("应收成 interrupted 并说明没有改动程序: %+v", got)
	}
	if r.sha(r.agentImg) != oldGUI {
		t.Fatal("恢复不该改动已安装的程序")
	}
}

func TestWinUpgradeKilledWhileRollingBackFinishesTheRollbackFromTheRunningNewAgent(t *testing.T) {
	r := newWinRig(t)
	oldGUI := r.sha(r.agentImg)
	r.connectsAs[winNewTag] = false // 新版本起来了但连不上，升级器开始还原
	r.crashAt("end", 2)             // 还原时停新 Agent 之前，升级器被杀；新 Agent 还活着
	r.updateUntilCrash()

	tx := r.txn()
	if tx.State != agent.TxnRollingBack {
		t.Fatalf("应停在 rolling_back: %+v", tx)
	}
	if r.tagAt(r.agentImg) != winNewTag {
		t.Fatal("现场：还没来得及还原，已安装的仍是新程序")
	}
	// 运行中的新 Agent（版本是新的）接手：日志已经在还原中，直接继续还原，不再等窗口。
	clock := time.Now()
	if _, err := r.restartedAgent(winNewVersion, &clock).Step(); !errors.Is(err, agent.ErrUpgradeRestart) {
		t.Fatalf("还原被打断时应继续还原并要求进程退出: %v", err)
	}
	if r.sha(r.agentImg) != oldGUI {
		t.Fatal("还原后已安装的无窗口版应是旧程序的原样")
	}
	if _, err := r.restartedAgent(winOldVersion, &clock).Step(); err != nil {
		t.Fatal(err)
	}
	if got := r.txn().State; got != agent.TxnRolledBack {
		t.Fatalf("旧版本运行起来后应收在 rolled_back: %s", got)
	}
}

func TestWinUpgradeKilledBetweenTheRenameAndTheLogTrustsTheDiskNotTheLog(t *testing.T) {
	// 「换上新程序」与「记下 swapped」之间被杀：日志还停在 backed_up，磁盘上其实已是新程序。恢复要靠日志里记下的
	// NewSHA（引擎记的是新程序的无窗口版本的 SHA-256）认出这一点；认不出就会把已换上的新程序当成「没动过」，
	// 看门狗拉起新版本后既不确认也不还原，新版本连不上服务端时没有人收拾。
	r := newWinRig(t)
	oldGUI := r.sha(r.agentImg)
	r.crashAt("end", 1) // 先停在 backed_up
	r.updateUntilCrash()
	tx := r.txn()
	if tx.State != agent.TxnBackedUp || tx.NewSHA == "" {
		t.Fatalf("前提：应停在 backed_up 且已记下 NewSHA: %+v", tx)
	}
	// 补上「改名已经发生」的那半：用引擎同一个函数生成新程序的无窗口版本，放到已安装的位置。
	staged := r.staged + ".redo"
	if err := os.WriteFile(staged, winImage(peSubsystemCUI, winNewTag), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := copyAsGUI(staged, r.agentImg); err != nil {
		t.Fatal(err)
	}
	if r.sha(r.agentImg) != tx.NewSHA {
		t.Fatal("前提：引擎记下的 NewSHA 应等于新程序无窗口版的 SHA-256")
	}

	clock := time.Now()
	rec := r.restartedAgent(winNewVersion, &clock) // 看门狗拉起的是磁盘上的新程序，它没有连上服务端
	if active, err := rec.Step(); err != nil || !active {
		t.Fatalf("应识别出已经换上、并在窗口内等新版本连上: active=%v err=%v", active, err)
	}
	if got := r.txn(); got.State != agent.TxnBackedUp {
		t.Fatalf("窗口内不该改日志: %+v", got)
	}
	clock = clock.Add(2 * time.Minute)
	if _, err := rec.Step(); !errors.Is(err, agent.ErrUpgradeRestart) {
		t.Fatalf("窗口过了应还原并要求进程退出: %v", err)
	}
	if r.sha(r.agentImg) != oldGUI {
		t.Fatal("应还原成旧程序的原样")
	}
}
