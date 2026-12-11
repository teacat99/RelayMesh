package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// txnFixture 把升级事务的外部世界都换成可控的假值：时钟、进程存活、开机标识、「磁盘」（路径 → 内容标识，
// 内容标识就当作它的 SHA-256）、上线标记、升级结果与尝试记录。这样每一种「事务状态 × 运行版本 × 磁盘现状 × 负责人」
// 的组合都能直接摆出来，逐个核对恢复的结论。
type txnFixture struct {
	t   *testing.T
	dir string

	now        time.Time
	ownerAlive bool
	boot       string

	disk     map[string]string
	marker   *OnlineMarker
	note     *termproto.UpgradeNote
	notes    []termproto.UpgradeNote
	forgot   []string
	restores []string
	removed  int
	logs     []string
	reports  []string // 立刻报给 Hub 的终态步骤，形如 "目标版本|步骤|说明"（#343 F5）

	restoreErr error
}

const (
	fxBin  = "/opt/relaymesh/relaymesh-agent"
	fxPrev = "/opt/relaymesh/relaymesh-agent.prev"
	fxOld  = "v1.0.0"
	fxNew  = "v1.1.0"
)

func newTxnFixture(t *testing.T) *txnFixture {
	t.Helper()
	return &txnFixture{
		t:          t,
		dir:        t.TempDir(),
		now:        time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC),
		ownerAlive: true,
		boot:       "boot-1",
		disk:       map[string]string{fxBin: "old", fxPrev: "old"},
	}
}

func (f *txnFixture) env() TxnEnv {
	return TxnEnv{
		Now:      func() time.Time { return f.now },
		PidAlive: func(pid int) bool { return pid == os.Getpid() && f.ownerAlive },
		BootID:   func() string { return f.boot },
		Logf:     func(format string, args ...any) { f.logs = append(f.logs, format) },
	}
}

// journal 建一份处于 state 的事务日志（负责人是本测试进程）。
func (f *txnFixture) journal(state string) UpgradeTxn {
	f.t.Helper()
	l, err := BeginUpgradeTxn(f.dir, UpgradeTxn{
		From: fxOld, To: fxNew, BinPath: fxBin, PrevPath: fxPrev, PrevSHA: "old", NewSHA: "new",
	}, 90*time.Second, 60*time.Second, f.env())
	if err != nil {
		f.t.Fatalf("BeginUpgradeTxn: %v", err)
	}
	if state != TxnPrepared {
		if err := l.Advance(state, ""); err != nil {
			f.t.Fatalf("Advance(%s): %v", state, err)
		}
	}
	return l.Txn()
}

func (f *txnFixture) recovery(version string) *TxnRecovery {
	return &TxnRecovery{
		TxnEnv:        f.env(),
		DataDir:       f.dir,
		Version:       version,
		BinPath:       fxBin,
		ConfirmWindow: 5 * time.Minute,
		Poll:          time.Millisecond,
		PollIdle:      time.Millisecond,
		Online: func() (OnlineMarker, bool) {
			if f.marker == nil {
				return OnlineMarker{}, false
			}
			return *f.marker, true
		},
		FileSHA: func(path string) (string, error) {
			if s, ok := f.disk[path]; ok {
				return s, nil
			}
			return "", os.ErrNotExist
		},
		Restore: func(src, dst string) error {
			if f.restoreErr != nil {
				return f.restoreErr
			}
			s, ok := f.disk[src]
			if !ok {
				return os.ErrNotExist
			}
			f.disk[dst] = s
			f.restores = append(f.restores, src+"->"+dst)
			return nil
		},
		WriteNote: func(n termproto.UpgradeNote) error {
			f.note = &n
			f.notes = append(f.notes, n)
			return nil
		},
		ReadNote:      func() *termproto.UpgradeNote { return f.note },
		ForgetAttempt: func(v string) error { f.forgot = append(f.forgot, v); return nil },
		RemoveOnline:  func() { f.removed++; f.marker = nil },
		Report: func(to, step, detail string) {
			f.reports = append(f.reports, to+"|"+step+"|"+detail)
		},
	}
}

func (f *txnFixture) read() UpgradeTxn {
	f.t.Helper()
	tx, ok, err := ReadUpgradeTxn(f.dir)
	if err != nil || !ok {
		f.t.Fatalf("ReadUpgradeTxn = %v %v", ok, err)
	}
	return tx
}

func (f *txnFixture) lastNote() termproto.UpgradeNote {
	f.t.Helper()
	if len(f.notes) == 0 {
		f.t.Fatal("没有留下升级结果")
	}
	return f.notes[len(f.notes)-1]
}

// ---------- 事务日志本身 ----------

func TestBeginUpgradeTxnWritesDurableJournal(t *testing.T) {
	f := newTxnFixture(t)
	tx := f.journal(TxnPrepared)
	if tx.State != TxnPrepared || tx.Rev != 1 || tx.ID == "" {
		t.Fatalf("初始日志不对: %+v", tx)
	}
	if tx.OwnerPID != os.Getpid() || tx.BootID != "boot-1" {
		t.Fatalf("负责人 / 开机标识没记: %+v", tx)
	}
	wantDeadline := f.now.Add(90*time.Second + 60*time.Second + txnDeadlineMargin).Unix()
	if tx.StartedAt != f.now.Unix() || tx.Deadline != wantDeadline {
		t.Fatalf("时间 / 截止时间不对: started=%d deadline=%d want %d", tx.StartedAt, tx.Deadline, wantDeadline)
	}
	st, err := os.Stat(UpgradeTxnPath(f.dir))
	if err != nil {
		t.Fatal(err)
	}
	// Windows 没有 POSIX 权限位（文件报 0666、目录报 0777），私有性靠目录 ACL；权限位只在其它系统上核对。
	if perm := st.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("事务日志权限 = %o，应当是 600", perm)
	}
	if st, err := os.Stat(UpgradeDir(f.dir)); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o700) {
		t.Fatalf("升级目录权限不对: %v %v", st, err)
	}
	if got := f.read(); got != tx {
		t.Fatalf("读回的与内存里的不一致:\n got %+v\nwant %+v", got, tx)
	}
	if left, _ := filepath.Glob(filepath.Join(UpgradeDir(f.dir), ".tmp-*")); len(left) != 0 {
		t.Fatalf("不应残留临时文件: %v", left)
	}
}

func TestTxnLogAdvanceAndUpdatePersistEveryStep(t *testing.T) {
	f := newTxnFixture(t)
	l, err := BeginUpgradeTxn(f.dir, UpgradeTxn{From: fxOld, To: fxNew, BinPath: fxBin, PrevPath: fxPrev}, time.Minute, time.Minute, f.env())
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(7 * time.Second)
	if err := l.Update(func(tx *UpgradeTxn) { tx.PrevSHA, tx.NewSHA = "p", "n" }); err != nil {
		t.Fatal(err)
	}
	if err := l.Advance(TxnBackedUp, ""); err != nil {
		t.Fatal(err)
	}
	if err := l.Advance(TxnFailed, "磁盘满了"); err != nil {
		t.Fatal(err)
	}
	got := f.read()
	if got.Rev != 4 || got.State != TxnFailed || got.Reason != "磁盘满了" || got.PrevSHA != "p" || got.NewSHA != "n" {
		t.Fatalf("每一步都应落盘: %+v", got)
	}
	if got.UpdatedAt != f.now.Unix() {
		t.Fatalf("UpdatedAt = %d，应是最近一次写入的时刻 %d", got.UpdatedAt, f.now.Unix())
	}
	if !got.Terminal() {
		t.Fatal("failed 是终态")
	}
}

func TestBeginUpgradeTxnRefusals(t *testing.T) {
	t.Run("负责人还在的未完成事务：拒绝", func(t *testing.T) {
		f := newTxnFixture(t)
		f.journal(TxnPrepared)
		_, err := BeginUpgradeTxn(f.dir, UpgradeTxn{From: fxOld, To: "v1.2.0"}, time.Minute, time.Minute, f.env())
		if err == nil || !strings.Contains(err.Error(), "已经有一次升级事务在进行") {
			t.Fatalf("err = %v", err)
		}
		if got := f.read(); got.To != fxNew {
			t.Fatalf("拒绝时不得改动原事务: %+v", got)
		}
	})
	t.Run("已替换却没人负责：拒绝，等恢复处理", func(t *testing.T) {
		f := newTxnFixture(t)
		f.journal(TxnSwapped)
		f.ownerAlive = false
		_, err := BeginUpgradeTxn(f.dir, UpgradeTxn{From: fxOld, To: "v1.2.0"}, time.Minute, time.Minute, f.env())
		if err == nil || !strings.Contains(err.Error(), "还没有收尾") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("主机重启过也算没人负责", func(t *testing.T) {
		f := newTxnFixture(t)
		f.journal(TxnRestarted)
		f.boot = "boot-2"
		if _, err := BeginUpgradeTxn(f.dir, UpgradeTxn{From: fxOld, To: "v1.2.0"}, time.Minute, time.Minute, f.env()); err == nil {
			t.Fatal("重启后已替换的事务仍要等恢复，不得被覆盖")
		}
	})
	t.Run("没人负责但还没动过程序：可以覆盖", func(t *testing.T) {
		f := newTxnFixture(t)
		f.journal(TxnBackedUp)
		f.ownerAlive = false
		l, err := BeginUpgradeTxn(f.dir, UpgradeTxn{From: fxOld, To: "v1.2.0", BinPath: fxBin, PrevPath: fxPrev}, time.Minute, time.Minute, f.env())
		if err != nil {
			t.Fatalf("没动过程序的遗弃事务应当能覆盖: %v", err)
		}
		if l.Txn().To != "v1.2.0" || l.Txn().State != TxnPrepared {
			t.Fatalf("新事务不对: %+v", l.Txn())
		}
	})
	t.Run("终态事务：可以覆盖", func(t *testing.T) {
		f := newTxnFixture(t)
		l, _ := BeginUpgradeTxn(f.dir, UpgradeTxn{From: fxOld, To: fxNew}, time.Minute, time.Minute, f.env())
		_ = l.Advance(TxnConfirmed, "ok")
		if _, err := BeginUpgradeTxn(f.dir, UpgradeTxn{From: fxNew, To: "v1.2.0"}, time.Minute, time.Minute, f.env()); err != nil {
			t.Fatalf("终态事务不该挡路: %v", err)
		}
	})
	t.Run("负责人还在但已超过截止时间且没动过程序：可以覆盖", func(t *testing.T) {
		f := newTxnFixture(t)
		f.journal(TxnPrepared)
		f.now = f.now.Add(time.Hour)
		if _, err := BeginUpgradeTxn(f.dir, UpgradeTxn{From: fxOld, To: "v1.2.0"}, time.Minute, time.Minute, f.env()); err != nil {
			t.Fatalf("超时的遗弃事务应当能覆盖: %v", err)
		}
	})
	t.Run("数据目录为空", func(t *testing.T) {
		if _, err := BeginUpgradeTxn("", UpgradeTxn{}, time.Minute, time.Minute, TxnEnv{}); err == nil {
			t.Fatal("空数据目录必须报错")
		}
	})
}

func TestReadUpgradeTxnRejectsBadFiles(t *testing.T) {
	dir := t.TempDir()
	if _, ok, err := ReadUpgradeTxn(dir); ok || err != nil {
		t.Fatalf("没有文件应当是 (false, nil): %v %v", ok, err)
	}
	if _, ok, err := ReadUpgradeTxn(""); ok || err != nil {
		t.Fatalf("空目录应当是 (false, nil): %v %v", ok, err)
	}
	updir := UpgradeDir(dir)
	if err := os.MkdirAll(updir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := UpgradeTxnPath(dir)
	cases := map[string][]byte{
		"垃圾":    []byte("not json"),
		"缺字段":   []byte(`{"id":"","state":"swapped","to":"v1.1.0"}`),
		"版本不合规": []byte(`{"id":"x","state":"swapped","to":"not a version!"}`),
		"超大":    []byte(strings.Repeat("x", maxUpgradeTxnBytes+10)),
	}
	for name, data := range cases {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := ReadUpgradeTxn(dir); ok || err == nil {
			t.Fatalf("%s：应当报错而不是当成事务 (ok=%v err=%v)", name, ok, err)
		}
	}
	// 目录冒充文件
	_ = os.Remove(path)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ReadUpgradeTxn(dir); ok || err == nil {
		t.Fatalf("目录冒充事务日志应当报错 (ok=%v err=%v)", ok, err)
	}
}

func TestSweepStaleTempOnlyRemovesOldTempFiles(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	write := func(name string, age time.Duration) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	write(".tmp-relaymesh-agent-111", 3*time.Hour) // 旧的临时文件：删
	write(".tmp-relaymesh-agent-222", time.Minute) // 刚写的（可能正在写）：留
	write("relaymesh-agent", 3*time.Hour)          // 正式文件：留
	write("relaymesh-agent.prev", 3*time.Hour)     // 备份：留
	write(".tmp-other-333", 3*time.Hour)           // 别的前缀：留
	if err := os.Mkdir(filepath.Join(dir, ".tmp-relaymesh-agent-dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if n := SweepStaleTemp(dir, ".tmp-relaymesh-agent-", time.Hour, now); n != 1 {
		t.Fatalf("应当只删 1 个，实际 %d", n)
	}
	for name, want := range map[string]bool{
		".tmp-relaymesh-agent-111": false, ".tmp-relaymesh-agent-222": true, "relaymesh-agent": true,
		"relaymesh-agent.prev": true, ".tmp-other-333": true, ".tmp-relaymesh-agent-dir": true,
	} {
		_, err := os.Stat(filepath.Join(dir, name))
		if (err == nil) != want {
			t.Fatalf("%s 存在=%v，想要 %v", name, err == nil, want)
		}
	}
	if n := SweepStaleTemp(filepath.Join(dir, "nope"), ".tmp-", time.Hour, now); n != 0 {
		t.Fatalf("目录不存在应当什么也不做，实际 %d", n)
	}
}

// ---------- 启动恢复：事务状态 × 运行版本 × 磁盘现状 ----------

func TestRecoveryLeavesLiveProgressingOwnerAlone(t *testing.T) {
	f := newTxnFixture(t)
	f.journal(TxnRestarted)
	r := f.recovery(fxNew)
	active, err := r.Step()
	if err != nil || !active {
		t.Fatalf("Step = %v %v，负责人在、事务在前进，应当 (true, nil)", active, err)
	}
	if got := f.read(); got.State != TxnRestarted || len(f.notes) != 0 || len(f.restores) != 0 {
		t.Fatalf("不应有任何动作: state=%s notes=%v restores=%v", got.State, f.notes, f.restores)
	}
	// 日志每前进一步（Rev 变）就重新计时：总共过了 9 分钟，但每一步之间都没超过停滞上限。
	for i := 0; i < 3; i++ {
		f.now = f.now.Add(3 * time.Minute)
		l := &TxnLog{dataDir: f.dir, env: f.env(), t: f.read()}
		if err := l.Update(func(*UpgradeTxn) {}); err != nil {
			t.Fatal(err)
		}
		if active, err := r.Step(); err != nil || !active {
			t.Fatalf("第 %d 步：Step = %v %v", i, active, err)
		}
	}
	if len(f.notes) != 0 {
		t.Fatalf("事务在前进时不应接手: %+v", f.notes)
	}
}

func TestRecoveryTakesOverStalledOwner(t *testing.T) {
	f := newTxnFixture(t)
	f.journal(TxnBackedUp) // 磁盘仍是旧程序：停滞的负责人只是卡在了备份之后
	r := f.recovery(fxOld)
	if active, err := r.Step(); err != nil || !active {
		t.Fatalf("起点: Step = %v %v", active, err)
	}
	f.now = f.now.Add(150*time.Second + 59*time.Second) // 停滞上限 = 90 + 60 + 60 = 210 秒
	if _, err := r.Step(); err != nil || len(f.notes) != 0 {
		t.Fatalf("还没到停滞上限就接手了: %v %v", err, f.notes)
	}
	f.now = f.now.Add(2 * time.Second)
	if _, err := r.Step(); err != nil {
		t.Fatal(err)
	}
	if got := f.read(); got.State != TxnInterrupted {
		t.Fatalf("停滞超过上限应当接手收尾，状态 = %s", got.State)
	}
}

func TestRecoveryTerminalOrMissingJournalIsIdle(t *testing.T) {
	f := newTxnFixture(t)
	r := f.recovery(fxOld)
	if active, err := r.Step(); active || err != nil {
		t.Fatalf("没有日志: %v %v", active, err)
	}
	l, _ := BeginUpgradeTxn(f.dir, UpgradeTxn{From: fxOld, To: fxNew}, time.Minute, time.Minute, f.env())
	_ = l.Advance(TxnRolledBack, "done")
	if active, err := r.Step(); active || err != nil {
		t.Fatalf("终态: %v %v", active, err)
	}
	// 读不懂的日志：忽略并报告「没有活动」，不得因此挡住 Agent 运行。
	if err := os.WriteFile(UpgradeTxnPath(f.dir), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if active, err := r.Step(); active || err != nil {
		t.Fatalf("读不懂的日志应当被忽略: %v %v", active, err)
	}
}

func TestRecoveryBeforeSwapIsInterruptedAndNeverTouchesBinary(t *testing.T) {
	for _, state := range []string{TxnPrepared, TxnBackedUp} {
		t.Run(state, func(t *testing.T) {
			f := newTxnFixture(t)
			f.journal(state)
			f.ownerAlive = false
			if _, err := f.recovery(fxOld).Step(); err != nil {
				t.Fatalf("Step: %v", err)
			}
			got := f.read()
			if got.State != TxnInterrupted || !got.Terminal() {
				t.Fatalf("状态 = %s，想要 interrupted", got.State)
			}
			if len(f.restores) != 0 || f.disk[fxBin] != "old" {
				t.Fatalf("没换过程序就不该还原: %v", f.restores)
			}
			if n := f.lastNote(); n.Outcome != termproto.UpgradeOutcomeFailed || n.To != fxNew || !strings.Contains(n.Detail, "没有被改动") {
				t.Fatalf("结果不对: %+v", n)
			}
			if len(f.forgot) != 0 {
				t.Fatalf("进程自己死了（不是重启）要照常计入尝试次数: %v", f.forgot)
			}
		})
	}
}

func TestRecoveryRebootBeforeSwapForgivesTheAttempt(t *testing.T) {
	f := newTxnFixture(t)
	f.journal(TxnBackedUp)
	f.boot = "boot-2" // 主机重启过 ⇒ 负责人一定没了
	if _, err := f.recovery(fxOld).Step(); err != nil {
		t.Fatal(err)
	}
	if got := f.read(); got.State != TxnInterrupted {
		t.Fatalf("状态 = %s", got.State)
	}
	if len(f.forgot) != 1 || f.forgot[0] != fxNew {
		t.Fatalf("重启打断的升级不该耗掉尝试次数，forgot = %v", f.forgot)
	}
	if n := f.lastNote(); !strings.Contains(n.Detail, "重启") {
		t.Fatalf("结果里应当说明是重启打断的: %+v", n)
	}
}

func TestRecoveryRebootAfterSwapDoesNotForgive(t *testing.T) {
	// 替换之后才重启：新版本有没有问题还没验证过，尝试次数照常算。
	f := newTxnFixture(t)
	f.journal(TxnSwapped)
	f.disk[fxBin] = "new"
	f.boot = "boot-2"
	f.marker = &OnlineMarker{Version: fxNew}
	if _, err := f.recovery(fxNew).Step(); err != nil {
		t.Fatal(err)
	}
	if len(f.forgot) != 0 {
		t.Fatalf("替换之后的重启不应退还尝试次数: %v", f.forgot)
	}
}

func TestRecoveryBackedUpButDiskAlreadyNewIsTreatedAsReplaced(t *testing.T) {
	// 「换上新程序」与「记下 swapped」之间被打断：日志停在 backed_up，磁盘上其实已经是新程序，运行的是旧版本。
	f := newTxnFixture(t)
	f.journal(TxnBackedUp)
	f.disk[fxBin] = "new"
	f.ownerAlive = false
	if _, err := f.recovery(fxOld).Step(); err != nil {
		t.Fatalf("Step: %v（磁盘与运行的版本一致后不需要重启）", err)
	}
	if f.disk[fxBin] != "old" {
		t.Fatalf("应当把磁盘上的新程序还原成旧的，实际 %q", f.disk[fxBin])
	}
	if got := f.read(); got.State != TxnRolledBack {
		t.Fatalf("状态 = %s", got.State)
	}
	if n := f.lastNote(); n.Outcome != termproto.UpgradeOutcomeRolledBack {
		t.Fatalf("结果 = %+v", n)
	}
}

func TestRecoveryOldRunningWithNewOnDiskRestoresWithoutRestart(t *testing.T) {
	for _, state := range []string{TxnSwapped, TxnRestarted, TxnRollingBack} {
		t.Run(state, func(t *testing.T) {
			f := newTxnFixture(t)
			f.journal(state)
			f.disk[fxBin] = "new"
			f.ownerAlive = false
			if _, err := f.recovery(fxOld).Step(); err != nil {
				t.Fatalf("旧版本在运行、磁盘上是新版本：还原即可，不需要让进程退出，err = %v", err)
			}
			if f.disk[fxBin] != "old" || len(f.restores) != 1 || f.restores[0] != fxPrev+"->"+fxBin {
				t.Fatalf("还原不对: disk=%v restores=%v", f.disk, f.restores)
			}
			if got := f.read(); got.State != TxnRolledBack {
				t.Fatalf("状态 = %s", got.State)
			}
			if n := f.lastNote(); n.Outcome != termproto.UpgradeOutcomeRolledBack || n.From != fxOld || n.To != fxNew {
				t.Fatalf("结果 = %+v", n)
			}
		})
	}
}

func TestRecoveryOldRunningWithOldOnDiskJustClosesTheTxn(t *testing.T) {
	f := newTxnFixture(t) // 升级进程自己已经还原了磁盘，只是死在了写终态之前
	f.journal(TxnRollingBack)
	f.ownerAlive = false
	if _, err := f.recovery(fxOld).Step(); err != nil {
		t.Fatal(err)
	}
	if got := f.read(); got.State != TxnRolledBack || len(f.restores) != 0 {
		t.Fatalf("state=%s restores=%v", got.State, f.restores)
	}
}

func TestRecoveryOldRunningUnknownDiskNeedsAHuman(t *testing.T) {
	f := newTxnFixture(t)
	f.journal(TxnRestarted)
	f.disk[fxBin] = "hand-edited"
	f.ownerAlive = false
	if _, err := f.recovery(fxOld).Step(); err != nil {
		t.Fatal(err)
	}
	if got := f.read(); got.State != TxnFailed || len(f.restores) != 0 {
		t.Fatalf("磁盘上既不是旧也不是新：不得乱动，state=%s restores=%v", got.State, f.restores)
	}
	if n := f.lastNote(); n.Outcome != termproto.UpgradeOutcomeFailed || !strings.Contains(n.Detail, "人工") {
		t.Fatalf("结果 = %+v", n)
	}

	f2 := newTxnFixture(t)
	f2.journal(TxnSwapped)
	delete(f2.disk, fxBin)
	f2.ownerAlive = false
	if _, err := f2.recovery(fxOld).Step(); err != nil {
		t.Fatal(err)
	}
	if got := f2.read(); got.State != TxnFailed {
		t.Fatalf("读不到已安装的程序：state=%s", got.State)
	}
}

func TestRecoveryNewRunningConfirmsOnceItIsOnline(t *testing.T) {
	for _, state := range []string{TxnSwapped, TxnRestarted} {
		t.Run(state, func(t *testing.T) {
			f := newTxnFixture(t)
			f.journal(state)
			f.disk[fxBin] = "new"
			f.ownerAlive = false
			f.marker = &OnlineMarker{Version: fxNew, At: 1} // 时间戳故意写得很旧：不能拿时钟去比
			if _, err := f.recovery(fxNew).Step(); err != nil {
				t.Fatal(err)
			}
			if got := f.read(); got.State != TxnConfirmed {
				t.Fatalf("状态 = %s", got.State)
			}
			if n := f.lastNote(); n.Outcome != termproto.UpgradeOutcomeOK {
				t.Fatalf("结果 = %+v", n)
			}
			if len(f.restores) != 0 || f.removed != 0 {
				t.Fatalf("确认时不得还原: %v", f.restores)
			}
		})
	}
}

func TestRecoveryNewRunningWaitsThenRollsBack(t *testing.T) {
	f := newTxnFixture(t)
	f.journal(TxnRestarted)
	f.disk[fxBin] = "new"
	f.ownerAlive = false
	f.marker = &OnlineMarker{Version: fxOld} // 旧版本留下的标记不能算数
	r := f.recovery(fxNew)

	active, err := r.Step()
	if err != nil || !active {
		t.Fatalf("第一次: %v %v，应当先等", active, err)
	}
	f.now = f.now.Add(4*time.Minute + 59*time.Second)
	if _, err := r.Step(); err != nil || len(f.restores) != 0 {
		t.Fatalf("窗口内不得还原: err=%v restores=%v", err, f.restores)
	}
	// 窗口内新版本上线了：确认，不还原。
	f.marker = &OnlineMarker{Version: fxNew}
	if _, err := r.Step(); err != nil {
		t.Fatal(err)
	}
	if got := f.read(); got.State != TxnConfirmed {
		t.Fatalf("窗口内上线应当确认，状态 = %s", got.State)
	}

	// 另一次：始终没上线。
	f2 := newTxnFixture(t)
	f2.journal(TxnRestarted)
	f2.disk[fxBin] = "new"
	f2.ownerAlive = false
	r2 := f2.recovery(fxNew)
	if _, err := r2.Step(); err != nil {
		t.Fatal(err)
	}
	f2.now = f2.now.Add(5*time.Minute + time.Second)
	_, err = r2.Step()
	if !errors.Is(err, ErrUpgradeRestart) {
		t.Fatalf("err = %v，等不到上线应当还原并要求进程退出", err)
	}
	if f2.disk[fxBin] != "old" || len(f2.restores) != 1 {
		t.Fatalf("还原不对: %v %v", f2.disk, f2.restores)
	}
	if f2.removed != 1 {
		t.Fatalf("还原后应清掉上线标记，removed = %d", f2.removed)
	}
	if got := f2.read(); got.State != TxnRollingBack {
		t.Fatalf("退出前日志应停在 rolling_back（由下次启动收尾），实际 %s", got.State)
	}
	if n := f2.lastNote(); n.Outcome != termproto.UpgradeOutcomeRolledBack || !strings.Contains(n.Detail, fxOld) || !strings.Contains(n.Detail, "没有连上") {
		t.Fatalf("结果 = %+v", n)
	}

	// 退出后由服务管理器拉起旧版本：它看到「磁盘已是旧版本」，把事务收成 rolled_back，结果不重复。
	before := len(f2.notes)
	if _, err := f2.recovery(fxOld).Step(); err != nil {
		t.Fatal(err)
	}
	if got := f2.read(); got.State != TxnRolledBack {
		t.Fatalf("重启后状态 = %s，想要 rolled_back", got.State)
	}
	if len(f2.notes) != before {
		t.Fatalf("同一次升级的结果不应重复留下: %+v", f2.notes)
	}
}

func TestRecoveryAnnouncesTheTakeoverOnceAndCallsTheVersionWhatItIs(t *testing.T) {
	// 等新版本上线的窗口有几分钟，每次轮询都会再进 recover：接手的那句只说一次（Windows 真机的 updater.log 里曾被它刷满）；
	// 「版本」的称呼要据实——升级器的补跑不是被还原的那个进程，写「本进程版本」会误导。
	for _, tc := range []struct{ label, want string }{
		{"", "本进程版本 " + fxNew},
		{"已安装程序的版本", "已安装程序的版本 " + fxNew},
	} {
		t.Run(tc.want, func(t *testing.T) {
			f := newTxnFixture(t)
			f.journal(TxnRestarted)
			f.disk[fxBin] = "new"
			f.ownerAlive = false
			r := f.recovery(fxNew)
			r.VersionLabel = tc.label
			var lines []string
			r.Logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
			for i := 0; i < 5; i++ {
				if _, err := r.Step(); err != nil {
					t.Fatal(err)
				}
				f.now = f.now.Add(10 * time.Second)
			}
			n := 0
			for _, l := range lines {
				if strings.Contains(l, "接手一次没有人负责的升级事务") {
					n++
					if !strings.Contains(l, tc.want) {
						t.Errorf("接手的那句应写成 %q：%s", tc.want, l)
					}
				}
			}
			if n != 1 {
				t.Fatalf("5 次轮询只该说一次接手，实际 %d 次: %q", n, lines)
			}
		})
	}
}

func TestRecoveryRollingBackWithNewRunningResumesAtOnce(t *testing.T) {
	f := newTxnFixture(t)
	f.journal(TxnRollingBack)
	f.disk[fxBin] = "new"
	f.ownerAlive = false
	_, err := f.recovery(fxNew).Step()
	if !errors.Is(err, ErrUpgradeRestart) {
		t.Fatalf("err = %v，还原被打断应当立刻继续", err)
	}
	if f.disk[fxBin] != "old" {
		t.Fatalf("磁盘 = %v", f.disk)
	}
}

func TestRecoveryRefusesToRestoreFromBadBackup(t *testing.T) {
	cases := map[string]func(f *txnFixture){
		"备份文件不见了": func(f *txnFixture) { delete(f.disk, fxPrev) },
		"备份内容被改过": func(f *txnFixture) { f.disk[fxPrev] = "tampered" },
		"还原动作失败":  func(f *txnFixture) { f.restoreErr = errors.New("read-only file system") },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			f := newTxnFixture(t)
			f.journal(TxnRollingBack)
			f.disk[fxBin] = "new"
			f.ownerAlive = false
			mut(f)
			_, err := f.recovery(fxNew).Step()
			if err != nil {
				t.Fatalf("还原不了不应要求进程退出（退出也换不回旧版本）: %v", err)
			}
			if f.disk[fxBin] != "new" {
				t.Fatalf("不得在备份不可信时动已安装的程序: %v", f.disk)
			}
			if got := f.read(); got.State != TxnFailed {
				t.Fatalf("状态 = %s，想要 failed", got.State)
			}
			if n := f.lastNote(); n.Outcome != termproto.UpgradeOutcomeFailed {
				t.Fatalf("结果 = %+v", n)
			}
		})
	}
}

func TestRecoveryUnrelatedRunningVersionNeedsAHuman(t *testing.T) {
	f := newTxnFixture(t)
	f.journal(TxnRestarted)
	f.disk[fxBin] = "new"
	f.ownerAlive = false
	if _, err := f.recovery("v9.9.9").Step(); err != nil {
		t.Fatal(err)
	}
	if got := f.read(); got.State != TxnFailed || len(f.restores) != 0 {
		t.Fatalf("运行的版本既不是起点也不是目标：不得动任何文件。state=%s restores=%v", got.State, f.restores)
	}
}

func TestRecoverySameVersionReinstallFallsBackToBackupWhenNeverOnline(t *testing.T) {
	f := newTxnFixture(t)
	l, err := BeginUpgradeTxn(f.dir, UpgradeTxn{From: fxOld, To: fxOld, BinPath: fxBin, PrevPath: fxPrev, PrevSHA: "old", NewSHA: "rebuilt"},
		90*time.Second, 60*time.Second, f.env())
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Advance(TxnRestarted, "")
	f.disk[fxBin] = "rebuilt"
	f.ownerAlive = false
	r := f.recovery(fxOld)
	if _, err := r.Step(); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(6 * time.Minute)
	if _, err := r.Step(); !errors.Is(err, ErrUpgradeRestart) {
		t.Fatalf("原样重装等不到上线也要落回备份: %v", err)
	}
	if f.disk[fxBin] != "old" {
		t.Fatalf("disk = %v", f.disk)
	}
}

func TestRecoveryDoesNotDuplicateTheOwnersNote(t *testing.T) {
	f := newTxnFixture(t)
	tx := f.journal(TxnRollingBack)
	f.disk[fxBin] = "old" // 升级进程自己已经还原并留了结果，只是没来得及写终态
	f.note = &termproto.UpgradeNote{Outcome: termproto.UpgradeOutcomeRolledBack, From: fxOld, To: fxNew, At: tx.StartedAt + 30}
	f.ownerAlive = false
	if _, err := f.recovery(fxOld).Step(); err != nil {
		t.Fatal(err)
	}
	if len(f.notes) != 0 {
		t.Fatalf("负责人已经留过结果，不得重复: %+v", f.notes)
	}
	if got := f.read(); got.State != TxnRolledBack {
		t.Fatalf("状态 = %s", got.State)
	}

	// 上一次升级留下的旧结果（早于本次事务开始）不算数。
	f2 := newTxnFixture(t)
	tx2 := f2.journal(TxnRollingBack)
	f2.note = &termproto.UpgradeNote{Outcome: termproto.UpgradeOutcomeOK, From: "v0.9.0", To: fxNew, At: tx2.StartedAt - 3600}
	f2.ownerAlive = false
	if _, err := f2.recovery(fxOld).Step(); err != nil {
		t.Fatal(err)
	}
	if len(f2.notes) != 1 {
		t.Fatalf("旧结果不能顶替本次的结果，notes = %+v", f2.notes)
	}
}

func TestRecoveryRunStopsOnContextAndReturnsRestartError(t *testing.T) {
	t.Run("没有事务：ctx 结束就返回 nil", func(t *testing.T) {
		f := newTxnFixture(t)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if err := f.recovery(fxOld).Run(ctx); err != nil {
			t.Fatalf("Run = %v", err)
		}
	})
	t.Run("需要还原时返回 ErrUpgradeRestart", func(t *testing.T) {
		f := newTxnFixture(t)
		f.journal(TxnRollingBack)
		f.disk[fxBin] = "new"
		f.ownerAlive = false
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := f.recovery(fxNew).Run(ctx); !errors.Is(err, ErrUpgradeRestart) {
			t.Fatalf("Run = %v", err)
		}
	})
}

func TestTxnStallLimitFallsBackWhenDeadlineIsNonsense(t *testing.T) {
	cases := []struct {
		name string
		tx   UpgradeTxn
		want time.Duration
	}{
		{"正常跨度", UpgradeTxn{StartedAt: 100, Deadline: 100 + 210}, 210 * time.Second},
		{"没有截止时间", UpgradeTxn{StartedAt: 100}, defaultStallLimit},
		{"截止时间早于开始", UpgradeTxn{StartedAt: 100, Deadline: 50}, defaultStallLimit},
		{"跨度大得离谱", UpgradeTxn{StartedAt: 100, Deadline: 100 + 7*24*3600}, defaultStallLimit},
	}
	for _, c := range cases {
		if got := c.tx.stallLimit(); got != c.want {
			t.Errorf("%s: stallLimit = %v，想要 %v", c.name, got, c.want)
		}
	}
}

func TestProcessAliveRecognisesLiveAndDeadProcesses(t *testing.T) {
	if !processAlive(os.Getpid()) {
		t.Fatal("本进程应当是活的")
	}
	if processAlive(0) || processAlive(-1) {
		t.Fatal("非法 pid 不是活进程")
	}
	// 拉起一个立刻结束的子进程（重新运行测试二进制、不跑任何用例），等它结束后它的 pid 就不再是活进程。
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Skipf("无法拉起子进程: %v", err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatalf("子进程: %v", err)
	}
	if processAlive(pid) {
		t.Fatalf("已经结束并回收的子进程 %d 不应被当成活进程", pid)
	}
}

// 事务日志是升级状态迁移的唯一入口：观察者（把进度汇报给 Hub）挂在这里，就不会漏报任何一步。
func TestTxnLogOnStateFiresOncePerTransition(t *testing.T) {
	f := newTxnFixture(t)
	l, err := BeginUpgradeTxn(f.dir, UpgradeTxn{From: fxOld, To: fxNew, BinPath: fxBin, PrevPath: fxPrev}, time.Minute, time.Minute, f.env())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	l.OnState(func(state, reason string) { got = append(got, state+"|"+reason) })

	_ = l.Update(func(tx *UpgradeTxn) { tx.PrevSHA = "p" })       // 只改字段、状态没变：不通知
	_ = l.Update(func(tx *UpgradeTxn) { tx.State = TxnBackedUp }) // 经 Update 直接改状态（升级进程备份完成时就是这样）：要通知
	_ = l.Advance(TxnSwapped, "")
	_ = l.Advance(TxnSwapped, "again") // 状态没变：不通知
	_ = l.Advance(TxnRolledBack, "已还原")

	want := "backed_up| swapped| rolled_back|已还原"
	if have := strings.Join(got, " "); have != want {
		t.Fatalf("观察者收到 %q，期望 %q", have, want)
	}
}

// 落盘失败时状态迁移照样发生（升级不会因为日志写不下去而中断），观察者也要照常收到通知。
func TestTxnLogOnStateFiresEvenWhenThePersistFails(t *testing.T) {
	f := newTxnFixture(t)
	l, err := BeginUpgradeTxn(f.dir, UpgradeTxn{From: fxOld, To: fxNew, BinPath: fxBin, PrevPath: fxPrev}, time.Minute, time.Minute, f.env())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	l.OnState(func(state, reason string) { got = append(got, state) })
	if err := os.Remove(UpgradeTxnPath(f.dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(UpgradeTxnPath(f.dir), "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := l.Advance(TxnFailed, "磁盘坏了"); err == nil {
		t.Fatal("日志位置被占着，落盘应当失败")
	}
	if strings.Join(got, " ") != TxnFailed {
		t.Fatalf("落盘失败也应通知观察者: %v", got)
	}
}
