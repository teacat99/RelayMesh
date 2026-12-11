//go:build !windows

package cli

// 用户态看护升级器的补跑（#359）：升级器被杀、或看护启动时发现事务没收尾而再拉起一个升级器，它不能照作业单把升级重做一遍，
// 只能收拾摊子。要钉住的几件事：
//   - 事务已经是终态或根本没有事务：什么都不改（只清没人负责的认领）；
//   - 事务日志读不懂 / 找不到对应的看护清单：宁可什么都不做，也不凭猜测动程序文件；
//   - 别的升级器还活着：走开，不抢它的事务；
//   - 替换之前就中断的：收尾为 interrupted，已安装的程序没动，不重启；
//   - 替换之后新版本连上了：确认；窗口内没连上：还原备份，并请求看护只把 Agent 重新拉起（会话守护进程不能动）；
//   - 预算内收不了尾：放手，但认领留着（是「这份作业认领过却没走完」的记号）；收成 failed 时报错退出。

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

func (r *ulRig) driver() userlandUpdaterDriver {
	return userlandUpdaterDriver{
		posixUpdaterDriver: posixUpdaterDriver{env: r.env, s: r.h.sys},
		clock:              func() time.Time { return r.now },
	}
}

func (r *ulRig) rerun() int {
	r.t.Helper()
	return r.driver().Rerun(context.Background(), r.env, r.cfg.dataDir)
}

// beginTxn 建一份事务日志。升级进程是本测试进程；假进程表（r.live）里没有它，就是「升级进程已经不在了」。
func (r *ulRig) beginTxn(onlineTimeout, rollbackTimeout time.Duration) *agent.TxnLog {
	r.t.Helper()
	bin := r.h.sys.p(r.bin)
	l, err := agent.BeginUpgradeTxn(r.cfg.dataDir, agent.UpgradeTxn{From: "1.7.0-test", To: "1.8.0", BinPath: bin, PrevPath: bin + prevSuffix},
		onlineTimeout, rollbackTimeout, r.h.sys.txnEnv)
	if err != nil {
		r.t.Fatal(err)
	}
	return l
}

// swapTxn 把事务推进到「程序已经换成新版本」：磁盘上是新程序，旧程序在备份里，日志里记着两份的摘要。
func (r *ulRig) swapTxn(l *agent.TxnLog) {
	r.t.Helper()
	bin := r.h.sys.p(r.bin)
	prev := bin + prevSuffix
	if err := os.WriteFile(prev, []byte(oldAgentBody), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte(newAgentBody), 0o755); err != nil {
		r.t.Fatal(err)
	}
	prevSHA, err := agent.FileSHA256(prev)
	if err != nil {
		r.t.Fatal(err)
	}
	newSHA, err := agent.FileSHA256(bin)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := l.Update(func(t *agent.UpgradeTxn) { t.PrevSHA, t.NewSHA, t.State = prevSHA, newSHA, agent.TxnSwapped }); err != nil {
		r.t.Fatal(err)
	}
}

func (r *ulRig) txn() agent.UpgradeTxn {
	r.t.Helper()
	t, ok, err := agent.ReadUpgradeTxn(r.cfg.dataDir)
	if !ok || err != nil {
		r.t.Fatalf("应有事务日志: %v %v", ok, err)
	}
	return t
}

func (r *ulRig) wantNoCommands() {
	r.t.Helper()
	if len(r.h.cmds) != 0 {
		r.t.Fatalf("不该执行任何命令，实际 %v", r.h.cmds)
	}
}

func TestUserlandRerunWithNothingToHealChangesNothing(t *testing.T) {
	t.Run("没有事务：只清没人负责的认领", func(t *testing.T) {
		r := newUlRig(t, false)
		r.foreignClaim(r.jobID, 424242) // 上一个升级器认领之后死了（假进程表里没有它）
		if code := r.rerun(); code != 0 {
			t.Fatalf("退出码 = %d\n%s%s", code, out(r.env), errOut(r.env))
		}
		if !strings.Contains(out(r.env), "没有未收尾的升级事务") {
			t.Fatalf("应说明没有要收拾的事务: %s", out(r.env))
		}
		if _, ok := agent.ReadUpgradeClaim(r.stage); ok {
			t.Fatal("没人负责的认领应被清掉，否则下一个升级器会把作业单当成已认领过")
		}
		r.wantNoCommands()
		if got := r.h.read(t, r.bin); got != oldAgentBody {
			t.Fatalf("已安装的程序不能动: %q", got)
		}
	})
	t.Run("没有事务：认领者还活着就不能抽掉它的认领", func(t *testing.T) {
		r := newUlRig(t, false)
		r.foreignClaim(r.jobID, 424242)
		r.live[424242] = true // 它正在收尾
		if code := r.rerun(); code != 0 {
			t.Fatalf("退出码 = %d", code)
		}
		if c, ok := agent.ReadUpgradeClaim(r.stage); !ok || c.PID != 424242 {
			t.Fatalf("活着的认领者的认领必须保留: %+v %v", c, ok)
		}
	})
	t.Run("事务已经是终态", func(t *testing.T) {
		r := newUlRig(t, false)
		l := r.beginTxn(time.Minute, time.Minute)
		if err := l.Advance(agent.TxnConfirmed, "ok"); err != nil {
			t.Fatal(err)
		}
		before := r.txn()
		if code := r.rerun(); code != 0 {
			t.Fatalf("退出码 = %d", code)
		}
		if after := r.txn(); after != before {
			t.Fatalf("终态的事务不能再改: %+v → %+v", before, after)
		}
		// 终态的事务走的是「什么都不用改」这条路，而不是「接手收尾」：后者会去认领作业、重新走一遍恢复。
		if text := out(r.env); !strings.Contains(text, "没有未收尾的升级事务") || strings.Contains(text, "接手收尾") {
			t.Fatalf("终态的事务应直接说不用改: %s", text)
		}
		r.wantNoCommands()
	})
}

func TestUserlandRerunRefusesToGuessWhenItCannotTrustTheTransaction(t *testing.T) {
	t.Run("事务日志读不懂", func(t *testing.T) {
		r := newUlRig(t, false)
		path := agent.UpgradeTxnPath(r.cfg.dataDir)
		if err := os.MkdirAll(r.stage, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{坏了"), 0o600); err != nil {
			t.Fatal(err)
		}
		if code := r.rerun(); code != 1 {
			t.Fatalf("读不懂事务日志应以失败退出，得到 %d", code)
		}
		if !strings.Contains(errOut(r.env), "读不懂") {
			t.Fatalf("应说明原因: %s", errOut(r.env))
		}
		if raw, _ := os.ReadFile(path); string(raw) != "{坏了" {
			t.Fatalf("读不懂的事务日志不能被改动: %q", raw)
		}
		r.wantNoCommands()
	})
	t.Run("找不到数据目录对应的看护清单：不知道怎么重启 Agent", func(t *testing.T) {
		r := newUlRig(t, false)
		other := t.TempDir()
		if _, err := agent.BeginUpgradeTxn(other, agent.UpgradeTxn{From: "1.7.0-test", To: "1.8.0", BinPath: "/x/bin", PrevPath: "/x/bin.prev"},
			time.Minute, time.Minute, r.h.sys.txnEnv); err != nil {
			t.Fatal(err)
		}
		if code := r.driver().Rerun(context.Background(), r.env, other); code != 1 {
			t.Fatalf("应以失败退出，得到 %d", code)
		}
		if !strings.Contains(errOut(r.env), "看护清单") {
			t.Fatalf("应说明找不到清单: %s", errOut(r.env))
		}
		if txn, ok, _ := agent.ReadUpgradeTxn(other); !ok || txn.State != agent.TxnPrepared {
			t.Fatalf("什么都不做：事务应原样: %+v", txn)
		}
		r.wantNoCommands()
	})
}

func TestUserlandRerunLeavesAnUpdaterThatIsStillWorking(t *testing.T) {
	r := newUlRig(t, false)
	r.beginTxn(time.Minute, time.Minute)
	r.foreignClaim(r.jobID, 424242)
	r.live[424242] = true
	before := r.txn()
	if code := r.rerun(); code != 0 {
		t.Fatalf("别的升级器在干活时应安静走开，退出码 = %d\n%s", code, errOut(r.env))
	}
	if !strings.Contains(out(r.env), "另一个升级器") {
		t.Fatalf("应说明为什么走开: %s", out(r.env))
	}
	if after := r.txn(); after != before {
		t.Fatalf("不能动别人正在处理的事务: %+v → %+v", before, after)
	}
	if c, ok := agent.ReadUpgradeClaim(r.stage); !ok || c.PID != 424242 {
		t.Fatalf("别人的认领必须原样保留: %+v %v", c, ok)
	}
	r.wantNoCommands()
}

func TestUserlandRerunSettlesAnAbandonedTransactionBeforeTheSwap(t *testing.T) {
	r := newUlRig(t, false)
	r.beginTxn(time.Minute, time.Minute) // prepared：已安装的程序还没动，升级进程就没了
	r.foreignClaim(r.jobID, 424242)      // 它认领过作业
	if code := r.rerun(); code != 0 {
		t.Fatalf("退出码 = %d\n%s%s", code, out(r.env), errOut(r.env))
	}
	if txn := r.txn(); txn.State != agent.TxnInterrupted {
		t.Fatalf("替换之前中断的事务应收尾为 interrupted，实际 %s", txn.State)
	}
	if got := r.h.read(t, r.bin); got != oldAgentBody {
		t.Fatalf("已安装的程序不能动: %q", got)
	}
	r.wantNoCommands() // 程序没换过，Agent 一直在跑旧版本，不需要重启
	if _, ok := agent.ReadUpgradeClaim(r.stage); ok {
		t.Fatal("收拾完要撤掉认领")
	}
	r.hub.wantSteps("interrupted:1") // 升级进程没了，没有人替这次升级向 Hub 报终态：补跑的升级器报
}

func TestUserlandRerunConfirmsANewVersionThatCameOnline(t *testing.T) {
	r := newUlRig(t, false)
	r.swapTxn(r.beginTxn(time.Minute, time.Minute))
	if err := agent.WriteOnlineMarker(r.cfg.dataDir, "1.8.0", r.now); err != nil {
		t.Fatal(err)
	}
	if code := r.rerun(); code != 0 {
		t.Fatalf("退出码 = %d\n%s%s", code, out(r.env), errOut(r.env))
	}
	if txn := r.txn(); txn.State != agent.TxnConfirmed {
		t.Fatalf("新版本已连上 Hub，应确认，实际 %s", txn.State)
	}
	if got := r.h.read(t, r.bin); got != newAgentBody {
		t.Fatalf("确认之后新程序要留着: %q", got)
	}
	r.wantNoCommands()
	r.hub.wantSteps() // 成功不是一个步骤，以新版本自己的握手为准
	if _, ok := agent.ReadUpgradeClaim(r.stage); ok {
		t.Fatal("收拾完要撤掉认领")
	}
}

func TestUserlandRerunRollsBackANewVersionThatNeverCameOnlineAndRestartsOnlyTheAgent(t *testing.T) {
	r := newUlRig(t, false)
	r.swapTxn(r.beginTxn(90*time.Second, 90*time.Second))
	start := r.now
	spawnsBefore := map[string]int{"agent": r.sim.spawns["agent"], "holder": r.sim.spawns["holder"]}

	if code := r.rerun(); code != 0 {
		t.Fatalf("退出码 = %d\n%s%s", code, out(r.env), errOut(r.env))
	}
	if waited := r.now.Sub(start); waited < userlandRerunConfirmWindow || waited > userlandRerunBudget {
		t.Fatalf("应当等满确认窗口 %s 才还原（且不超过预算 %s），实际等了 %s", userlandRerunConfirmWindow, userlandRerunBudget, waited)
	}
	if txn := r.txn(); txn.State != agent.TxnRolledBack {
		t.Fatalf("新版本没连上，应还原并收尾为 rolled_back，实际 %s（%s）", txn.State, txn.Reason)
	}
	if got := r.h.read(t, r.bin); got != oldAgentBody {
		t.Fatalf("已安装的程序应还原成旧版本: %q", got)
	}
	// 还原之后由升级器请求看护把 Agent 重新拉起；会话守护进程里有正在运行的会话，绝不能动。
	var restarts []string
	for _, c := range r.h.cmds {
		if strings.Contains(c, " supervise up ") {
			restarts = append(restarts, c)
		}
	}
	if len(restarts) != 1 || !strings.Contains(restarts[0], r.manifest) || strings.Contains(restarts[0], ulSystemHolder) {
		t.Fatalf("应只执行一条重启 Agent 的命令，实际 %v（全部命令 %v）", restarts, r.h.cmds)
	}
	if r.sim.spawns["agent"] != spawnsBefore["agent"]+1 || r.sim.spawns["holder"] != spawnsBefore["holder"] || slices.Contains(r.sim.stopped, "holder") {
		t.Fatalf("只有 Agent 该被重新拉起一次: agent %d→%d holder %d→%d stopped=%v",
			spawnsBefore["agent"], r.sim.spawns["agent"], spawnsBefore["holder"], r.sim.spawns["holder"], r.sim.stopped)
	}
	if n := agent.ReadUpgradeNote(r.cfg.dataDir); n == nil || n.Outcome != termproto.UpgradeOutcomeRolledBack || n.To != "1.8.0" {
		t.Fatalf("应给 Hub 留下「已还原」的升级结果: %+v", n)
	}
	r.hub.wantSteps("rolled_back:1")
	if _, ok := agent.ReadUpgradeClaim(r.stage); ok {
		t.Fatal("收拾完要撤掉认领")
	}
}

func TestUserlandRerunGivesUpAfterTheBudgetButKeepsTheClaim(t *testing.T) {
	r := newUlRig(t, false)
	// 负责的升级进程还活着、也没有卡住（截止时间跨度比预算长）：补跑不抢它的事务，等满预算后放手。
	r.beginTxn(10*time.Minute, 10*time.Minute)
	r.live[os.Getpid()] = true
	start := r.now
	if code := r.rerun(); code != 1 {
		t.Fatalf("预算内收不了尾应以失败退出，得到 %d", code)
	}
	if waited := r.now.Sub(start); waited < userlandRerunBudget {
		t.Fatalf("应当等满预算 %s 才放手，实际 %s", userlandRerunBudget, waited)
	}
	if !strings.Contains(errOut(r.env), "已放手") {
		t.Fatalf("应说明已放手: %s", errOut(r.env))
	}
	if txn := r.txn(); txn.State != agent.TxnPrepared {
		t.Fatalf("事务不该被改动: %s", txn.State)
	}
	// 认领留着：它是「这份作业认领过却没走完」的记号；撤掉的话，有效的作业单会被下一个升级器当成一次全新的交接。
	if c, ok := agent.ReadUpgradeClaim(r.stage); !ok || c.ID != r.jobID {
		t.Fatalf("放手时认领必须保留: %+v %v", c, ok)
	}
	r.wantNoCommands()
}

func TestUserlandRerunReportsAFailedTransactionAsAnError(t *testing.T) {
	r := newUlRig(t, false)
	l := r.beginTxn(90*time.Second, 90*time.Second)
	r.swapTxn(l)
	// 备份的摘要对不上：还原会拒绝动手（不能拿一份损坏的备份覆盖现在的程序）。
	if err := l.Update(func(t *agent.UpgradeTxn) { t.PrevSHA = strings.Repeat("0", 64) }); err != nil {
		t.Fatal(err)
	}
	if code := r.rerun(); code != 1 {
		t.Fatalf("事务收尾为 failed 应以失败退出，得到 %d\n%s%s", code, out(r.env), errOut(r.env))
	}
	if txn := r.txn(); txn.State != agent.TxnFailed {
		t.Fatalf("应收尾为 failed，实际 %s", txn.State)
	}
	if !strings.Contains(errOut(r.env), "需要人工检查") {
		t.Fatalf("应提示人工检查: %s", errOut(r.env))
	}
	if got := r.h.read(t, r.bin); got != newAgentBody {
		t.Fatalf("没有可信的备份时不能动已安装的程序: %q", got)
	}
	r.wantNoCommands()
}
