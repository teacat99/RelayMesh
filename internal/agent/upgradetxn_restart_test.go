package agent

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 升级器补跑的两块地基（#343 F4）。实测（Windows 虚拟机，W4b）：升级器在写完 restarted 后被杀、新程序起不来、主机重启——
// 开机后没有任何人再去执行「新版本没连上 → 还原」，主机停在坏版本上。补救的办法是让升级器任务带一个开机触发器，
// 开机时再拉起一个升级器去跑恢复；它需要：
//   - 事务日志自己带一份升级器参数（作业单 15 分钟后就作废了，事务日志不会），读出来时校验，不合规的整份丢弃；
//   - 恢复在「还原了旧程序之后」不退出进程，而是由调用方（升级器）自己把 Agent 拉起来，随后把事务收尾为 rolled_back。

func TestRecoveryRestartHookTakesOverTheRestartAndClosesTheBook(t *testing.T) {
	f := newTxnFixture(t)
	f.journal(TxnRestarted)
	f.disk[fxBin] = "new"
	f.ownerAlive = false
	r := f.recovery(fxNew)
	restarts := 0
	r.Restart = func() error {
		restarts++
		if f.disk[fxBin] != "old" {
			t.Errorf("拉起之前必须已经还原成旧程序: %v", f.disk)
		}
		if got := f.read(); got.State != TxnRollingBack {
			t.Errorf("拉起的时候日志应停在 rolling_back（还没收尾），实际 %s", got.State)
		}
		return nil
	}

	if active, err := r.Step(); err != nil || !active {
		t.Fatalf("第一次: %v %v，应当先等新版本自己连上", active, err)
	}
	if restarts != 0 || len(f.restores) != 0 {
		t.Fatalf("窗口内不得还原也不得拉起: restarts=%d restores=%v", restarts, f.restores)
	}
	f.now = f.now.Add(5*time.Minute + time.Second)
	if _, err := r.Step(); err != nil {
		t.Fatalf("设了 Restart 就由调用方拉起，不该再要求进程退出: %v", err)
	}
	if restarts != 1 {
		t.Fatalf("还原之后应当拉起一次，实际 %d 次", restarts)
	}
	if got := f.read(); got.State != TxnRolledBack || !strings.Contains(got.Reason, "没有连上") {
		t.Fatalf("事务应直接收尾为 rolled_back 并写明原因: %+v", got)
	}
	if f.removed != 1 {
		t.Fatalf("还原后应清掉上线标记，removed = %d", f.removed)
	}
	if len(f.notes) != 1 || f.notes[0].Outcome != termproto.UpgradeOutcomeRolledBack {
		t.Fatalf("同一次升级只留一份结果: %+v", f.notes)
	}
	f.wantReports(termproto.UpgradeStepRolledBack) // 收尾为没有成功的终态：立刻报给 Hub（F5）

	// 收尾之后再来一次是空操作。
	if active, err := r.Step(); err != nil || active {
		t.Fatalf("终态之后应当什么都不做: %v %v", active, err)
	}
	if restarts != 1 {
		t.Fatalf("终态之后不得再拉起: %d", restarts)
	}
}

func TestRecoveryRestartHookFailureStillClosesTheBook(t *testing.T) {
	f := newTxnFixture(t)
	f.journal(TxnRestarted)
	f.disk[fxBin] = "new"
	f.ownerAlive = false
	r := f.recovery(fxNew)
	r.Restart = func() error { return errors.New("计划任务启动被拒绝") }

	if _, err := r.Step(); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(5*time.Minute + time.Second)
	if _, err := r.Step(); err != nil {
		t.Fatalf("拉起失败不影响收尾，也不该返回错误: %v", err)
	}
	if got := f.read(); got.State != TxnRolledBack {
		t.Fatalf("磁盘上已经是旧程序，事务应收尾为 rolled_back，实际 %s", got.State)
	}
	if f.disk[fxBin] != "old" {
		t.Fatalf("旧程序必须已经还原: %v", f.disk)
	}
	joined := strings.Join(f.logs, "\n")
	if !strings.Contains(joined, "启动旧版本失败") {
		t.Fatalf("拉起失败要记进日志: %q", joined)
	}
}

// 没有设 Restart（Agent 的启动恢复）时行为不变：还原之后要求进程退出，日志停在 rolling_back，由重新拉起的旧版本收尾。
// 完整的断言在 TestRecoveryNewRunningWaitsThenRollsBack；这里只钉「默认值没有被新字段改掉」。
func TestRecoveryWithoutARestartHookStillAsksTheProcessToExit(t *testing.T) {
	f := newTxnFixture(t)
	f.journal(TxnRestarted)
	f.disk[fxBin] = "new"
	f.ownerAlive = false
	r := f.recovery(fxNew)
	if r.Restart != nil {
		t.Fatal("fixture 默认不应设 Restart")
	}
	if _, err := r.Step(); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(5*time.Minute + time.Second)
	if _, err := r.Step(); !errors.Is(err, ErrUpgradeRestart) {
		t.Fatalf("err = %v，没有 Restart 时应当要求进程退出", err)
	}
	if got := f.read(); got.State != TxnRollingBack {
		t.Fatalf("退出前日志应停在 rolling_back，实际 %s", got.State)
	}
}

func TestUpgradeTxnKeepsTheUpdaterSpecAndDropsAnInvalidOne(t *testing.T) {
	dataDir, _, spec := updaterFixture(t)
	f := newTxnFixture(t)
	begin := func(sp *UpdaterSpec) UpgradeTxn {
		t.Helper()
		l, err := BeginUpgradeTxn(dataDir, UpgradeTxn{From: fxOld, To: fxNew, BinPath: fxBin, PrevPath: fxPrev, Updater: sp},
			90*time.Second, 60*time.Second, f.env())
		if err != nil {
			t.Fatal(err)
		}
		return l.Txn()
	}

	begin(&spec)
	got, ok, err := ReadUpgradeTxn(dataDir)
	if err != nil || !ok {
		t.Fatalf("ReadUpgradeTxn = %v %v", ok, err)
	}
	if got.Updater == nil || got.Updater.Win == nil || *got.Updater.Win != *spec.Win ||
		got.Updater.DataDir != spec.DataDir || got.Updater.Staged != spec.Staged {
		t.Fatalf("合规的升级器参数应原样读回: %+v", got.Updater)
	}

	// 升级器会据它停任务、换程序、删单元：不合规的（相对路径、任务名带空格……）整份丢弃，事务本身照常读出。
	f.ownerAlive = false // 上一份事务的负责人没了（还停在 prepared），新的才能覆盖它
	bad := spec
	badWin := *spec.Win
	badWin.AgentImage = "relative/relaymesh-agentw.exe"
	bad.Win = &badWin
	begin(&bad)
	got, ok, err = ReadUpgradeTxn(dataDir)
	if err != nil || !ok {
		t.Fatalf("参数不合规不该让事务读不出来: %v %v", ok, err)
	}
	if got.Updater != nil {
		t.Fatalf("不合规的升级器参数应当丢弃: %+v", got.Updater)
	}
	if got.State != TxnPrepared || got.From != fxOld || got.To != fxNew {
		t.Fatalf("事务本身应原样读出: %+v", got)
	}

	// 没有升级器参数的事务（Linux 的升级进程、旧版本留下的）读出来仍然是 nil。
	begin(nil)
	if got, _, _ = ReadUpgradeTxn(dataDir); got.Updater != nil {
		t.Fatalf("没有填的就是 nil: %+v", got.Updater)
	}
}
