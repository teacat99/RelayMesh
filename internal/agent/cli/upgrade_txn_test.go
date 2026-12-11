//go:build !windows

// 升级进程与事务日志的联动测试：升级进程每前进一步都要先落日志；被关机 / 重启 / 崩溃打断后，Agent 的启动恢复
// （agent.TxnRecovery）要能靠这份日志把真实文件落回「新版本已确认」或「旧版本」。这里用真实文件（假主机的根目录）
// 与真实的 SHA-256，只把「进程还活着吗」「时钟」这类环境换成可控的假值。

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

func sha256hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (a *autoUpgrade) txn(t *testing.T) agent.UpgradeTxn {
	t.Helper()
	tx, ok, err := agent.ReadUpgradeTxn(a.dataDir)
	if err != nil || !ok {
		t.Fatalf("应当有事务日志: ok=%v err=%v", ok, err)
	}
	return tx
}

// crashAtRestart 模拟升级进程在「刚发出重启服务命令」时被杀死（OOM / 断电 / 关机）：panic 一路穿出，之后什么也不会再做。
// 此时日志停在 restarted，磁盘上已经是新程序。
func (a *autoUpgrade) crashAtRestart() {
	a.onRestart(func(int) { panic("simulated crash of the upgrade process") })
	func() {
		defer func() { _ = recover() }()
		_, _ = a.run()
	}()
}

// recovery 造一个 Agent 的启动恢复：version 是此刻运行的 Agent 版本，负责的升级进程已经不在了。
func (a *autoUpgrade) recovery(version string, clock *time.Time) *agent.TxnRecovery {
	return &agent.TxnRecovery{
		TxnEnv: agent.TxnEnv{
			PidAlive: func(int) bool { return false },
			Now:      func() time.Time { return *clock },
		},
		DataDir:       a.dataDir,
		Version:       version,
		ConfirmWindow: 5 * time.Minute,
	}
}

func healthyProbe() *agent.HostProbe {
	return &agent.HostProbe{
		GOOS: "linux", Systemd: true,
		ReadFile: func(string) ([]byte, error) { return nil, os.ErrNotExist },
		Run: func(context.Context, string, ...string) (string, error) {
			return "running\n", nil
		},
		Uptime: func() (time.Duration, bool) { return 24 * time.Hour, true },
		Now:    time.Now,
	}
}

func stoppingProbe() *agent.HostProbe {
	p := healthyProbe()
	p.Run = func(_ context.Context, _ string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "is-system-running" {
			return "stopping\n", errors.New("exit status 1")
		}
		return "", nil
	}
	return p
}

// ---------- 日志随升级进程一步步前进 ----------

func TestAutoUpgradeJournalsEveryStepAndEndsConfirmed(t *testing.T) {
	a := newAutoUpgrade(t)
	a.onRestart(func(int) { a.markOnline(t, "1.8.0") })
	if _, err := a.run(); err != nil {
		t.Fatal(err)
	}
	tx := a.txn(t)
	if tx.State != agent.TxnConfirmed || !tx.Terminal() {
		t.Fatalf("成功的升级应收在 confirmed: %+v", tx)
	}
	if tx.From != "1.7.0-test" || tx.To != "1.8.0" || tx.OwnerPID != os.Getpid() {
		t.Fatalf("日志内容不对: %+v", tx)
	}
	// 准备 → 已备份 → 已替换 → 已重启 → 已确认：每一步都落过盘。
	if tx.Rev < 5 {
		t.Fatalf("Rev = %d，五个状态应至少写五次", tx.Rev)
	}
	if tx.PrevSHA != sha256hex(oldAgentBody) || tx.NewSHA != sha256hex(newAgentBody) {
		t.Fatalf("日志里的 SHA-256 不对:\nprev=%s\nnew=%s", tx.PrevSHA, tx.NewSHA)
	}
	if tx.BinPath != a.h.sys.p(sysAgentBin) || tx.PrevPath != a.h.sys.p(sysAgentBin+".prev") {
		t.Fatalf("日志里的路径不对: %+v", tx)
	}
	if st, err := os.Stat(agent.UpgradeTxnPath(a.dataDir)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("日志权限不对: %v %v", st, err)
	}
	if left, _ := filepath.Glob(filepath.Join(agent.UpgradeDir(a.dataDir), ".tmp-*")); len(left) != 0 {
		t.Fatalf("不应残留临时文件: %v", left)
	}
}

func TestAutoUpgradeJournalsRollbackAndItsOutcome(t *testing.T) {
	a := newAutoUpgrade(t)
	a.opts.timeout = 3 * time.Second
	a.onRestart(func(n int) {
		if n == 2 {
			a.markOnline(t, a.env.Version)
		}
	})
	if _, err := a.run(); err == nil {
		t.Fatal("回滚应返回错误")
	}
	tx := a.txn(t)
	if tx.State != agent.TxnRolledBack || !strings.Contains(tx.Reason, "没有在 3 秒内连上服务端") || !strings.Contains(tx.Reason, "确认它重新连上了服务端") {
		t.Fatalf("回滚并确认旧版本回来后应收在 rolled_back: %+v", tx)
	}
	if got := a.h.read(t, sysAgentBin); got != oldAgentBody {
		t.Fatalf("应还原为旧程序: %q", got)
	}
}

func TestAutoUpgradeJournalsFailureWhenTheRolledBackVersionStaysOffline(t *testing.T) {
	a := newAutoUpgrade(t)
	a.opts.timeout = 2 * time.Second
	if _, err := a.run(); err == nil {
		t.Fatal("应返回错误")
	}
	if tx := a.txn(t); tx.State != agent.TxnFailed || !strings.Contains(tx.Reason, "需要人工检查") {
		t.Fatalf("旧版本也没上线要收在 failed（需要人工）: %+v", tx)
	}
}

func TestAutoUpgradeJournalsRestartFailureAsRolledBack(t *testing.T) {
	a := newAutoUpgrade(t)
	a.h.runErr["systemctl restart"] = errors.New("exit status 1")
	a.h.runOut["systemctl restart"] = "Failed to restart relaymesh-agent.service: Unit is masked."
	if _, err := a.run(); err == nil {
		t.Fatal("应返回错误")
	}
	// 磁盘上已经是旧程序；服务下次（重新）启动起来的就是旧版本。
	if tx := a.txn(t); tx.State != agent.TxnRolledBack || !strings.Contains(tx.Reason, "重启服务失败") {
		t.Fatalf("还原后重启失败应收在 rolled_back: %+v", tx)
	}
}

func TestAutoUpgradeJournalsAbortBeforeSwapAsInterrupted(t *testing.T) {
	a := newAutoUpgrade(t)
	if err := os.MkdirAll(filepath.Join(a.h.sys.p(sysAgentBin+".prev"), "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := a.run(); err == nil {
		t.Fatal("应在动手之前放弃")
	}
	tx := a.txn(t)
	if tx.State != agent.TxnInterrupted || !strings.Contains(tx.Reason, "无法保存旧版本") {
		t.Fatalf("替换之前放弃应收在 interrupted: %+v", tx)
	}
	if got := a.h.read(t, sysAgentBin); got != oldAgentBody {
		t.Fatalf("旧程序不应被改动: %q", got)
	}
}

func TestAutoUpgradeRefusesToStartWithoutAWritableJournal(t *testing.T) {
	a := newAutoUpgrade(t)
	// 事务日志的位置被一个目录占着：写不下日志，就不能开始——没有日志就没有恢复保障。
	if err := os.MkdirAll(filepath.Join(agent.UpgradeTxnPath(a.dataDir), "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := a.run()
	if err == nil || !strings.Contains(err.Error(), "无法建立升级事务日志") {
		t.Fatalf("写不了日志应当放弃: %v", err)
	}
	if got := a.h.read(t, sysAgentBin); got != oldAgentBody {
		t.Fatalf("旧程序不应被改动: %q", got)
	}
	if a.h.exists(sysAgentBin + ".prev") {
		t.Fatal("还没建账就不该备份")
	}
	if len(a.h.cmds) != 0 {
		t.Fatalf("不应重启服务: %v", a.h.cmds)
	}
}

// ---------- 撞上关机 / 重启 ----------

func TestAutoUpgradeDefersWhenTheHostIsShuttingDownAndGivesTheAttemptBack(t *testing.T) {
	a := newAutoUpgrade(t)
	a.h.sys.host = stoppingProbe()
	if err := agent.RecordAutoAttempt(a.dataDir, "1.8.0", time.Now()); err != nil { // Agent 在交接前记过一次
		t.Fatal(err)
	}
	_, err := a.run()
	if err == nil || !strings.Contains(err.Error(), "主机正在关机或即将重启，本次升级已顺延（没有改动任何东西）") {
		t.Fatalf("err = %v", err)
	}
	if got := a.h.read(t, sysAgentBin); got != oldAgentBody {
		t.Fatalf("旧程序不应被改动: %q", got)
	}
	if len(a.h.cmds) != 0 {
		t.Fatalf("不应重启服务: %v", a.h.cmds)
	}
	if _, ok, _ := agent.ReadUpgradeTxn(a.dataDir); ok {
		t.Fatal("顺延发生在建账之前，不该留下事务日志")
	}
	if n := a.note(t); n.Outcome != termproto.UpgradeOutcomeFailed || !strings.Contains(n.Detail, "stopping") {
		t.Fatalf("结果应说明是因为关机顺延: %+v", n)
	}
	if att := agent.ReadAutoAttempts(a.dataDir); att.Count != 0 || att.Unreadable {
		t.Fatalf("顺延不是新版本的错，应退还那次尝试: %+v", att)
	}
	if !a.stagedGone() {
		t.Fatal("暂存的新程序也应删除")
	}
}

func TestAutoUpgradeRestartRefusedDuringShutdownDoesNotBurnTheAttempt(t *testing.T) {
	a := newAutoUpgrade(t)
	shuttingDown := false
	probe := healthyProbe()
	probe.Run = func(_ context.Context, _ string, args ...string) (string, error) {
		if shuttingDown && len(args) > 0 && args[0] == "is-system-running" {
			return "stopping\n", errors.New("exit status 1")
		}
		return "running\n", nil
	}
	a.h.sys.host = probe
	// 替换之后、重启之前，关机事务开始了：systemd 拒绝重启服务。
	orig := a.h.sys.run
	a.h.sys.run = func(name string, args ...string) (string, error) {
		if name == "systemctl" && len(args) > 0 && args[0] == "restart" {
			shuttingDown = true
			return "Transaction for relaymesh-agent.service/restart is destructive (shutdown.target has 'start' job queued)", errors.New("exit status 1")
		}
		return orig(name, args...)
	}
	if err := agent.RecordAutoAttempt(a.dataDir, "1.8.0", time.Now()); err != nil {
		t.Fatal(err)
	}
	_, err := a.run()
	if err == nil || !strings.Contains(err.Error(), "主机正在关机或即将重启") {
		t.Fatalf("err = %v", err)
	}
	if got := a.h.read(t, sysAgentBin); got != oldAgentBody {
		t.Fatalf("重启被拒绝要把旧程序还原: %q", got)
	}
	if att := agent.ReadAutoAttempts(a.dataDir); att.Count != 0 {
		t.Fatalf("被关机顶掉的升级不该占用尝试次数: %+v", att)
	}
	if tx := a.txn(t); tx.State != agent.TxnRolledBack {
		t.Fatalf("日志应收在 rolled_back: %+v", tx)
	}
}

func TestAutoUpgradeDoesNotForgiveARestartFailureOnAHealthyHost(t *testing.T) {
	a := newAutoUpgrade(t)
	a.h.sys.host = healthyProbe()
	a.h.runErr["systemctl restart"] = errors.New("exit status 1")
	a.h.runOut["systemctl restart"] = "Failed to restart relaymesh-agent.service: Unit is masked."
	if err := agent.RecordAutoAttempt(a.dataDir, "1.8.0", time.Now()); err != nil {
		t.Fatal(err)
	}
	_, _ = a.run()
	if att := agent.ReadAutoAttempts(a.dataDir); att.Count != 1 {
		t.Fatalf("主机没在关机时的重启失败是真失败，照常计数: %+v", att)
	}
}

// ---------- 升级进程被打断之后，Agent 的启动恢复靠日志落回确定状态（真实文件） ----------

func TestCrashedUpgradeIsRolledBackByRecoveryWhenTheOldVersionIsStillRunning(t *testing.T) {
	a := newAutoUpgrade(t)
	a.crashAtRestart()
	if got := a.h.read(t, sysAgentBin); got != newAgentBody {
		t.Fatalf("崩溃时磁盘上已经是新程序: %q", got)
	}
	if tx := a.txn(t); tx.State != agent.TxnRestarted {
		t.Fatalf("日志应停在 restarted: %+v", tx)
	}

	clock := time.Now()
	rec := a.recovery(a.env.Version, &clock) // 重启根本没发生：旧版本还在运行
	if _, err := rec.Step(); err != nil {
		t.Fatalf("旧版本在运行、磁盘上是新版本：还原即可，不需要退出进程: %v", err)
	}
	if got := a.h.read(t, sysAgentBin); got != oldAgentBody {
		t.Fatalf("恢复应把磁盘上的程序还原成旧版本: %q", got)
	}
	if tx := a.txn(t); tx.State != agent.TxnRolledBack {
		t.Fatalf("状态 = %s", tx.State)
	}
	if n := a.note(t); n.Outcome != termproto.UpgradeOutcomeRolledBack || n.To != "1.8.0" {
		t.Fatalf("应给 Hub 留下回滚结果: %+v", n)
	}
	// 备份没有被动：下次升级还能再备份。
	if got := a.h.read(t, sysAgentBin+".prev"); got != oldAgentBody {
		t.Fatalf(".prev = %q", got)
	}
}

func TestCrashedUpgradeIsRolledBackWhenTheNewVersionNeverComesOnline(t *testing.T) {
	a := newAutoUpgrade(t)
	a.crashAtRestart()

	clock := time.Now()
	rec := a.recovery("1.8.0", &clock) // 服务已经被重启成新版本，但它没能连上 Hub
	if _, err := rec.Step(); err != nil {
		t.Fatalf("第一次只开始计时: %v", err)
	}
	if got := a.h.read(t, sysAgentBin); got != newAgentBody {
		t.Fatalf("窗口内不得还原: %q", got)
	}
	clock = clock.Add(5*time.Minute + time.Second)
	_, err := rec.Step()
	if !errors.Is(err, agent.ErrUpgradeRestart) {
		t.Fatalf("err = %v，应还原并要求进程退出", err)
	}
	if got := a.h.read(t, sysAgentBin); got != oldAgentBody {
		t.Fatalf("应还原为旧程序: %q", got)
	}
	if n := a.note(t); n.Outcome != termproto.UpgradeOutcomeRolledBack || !strings.Contains(n.Detail, "没有连上服务端") {
		t.Fatalf("结果 = %+v", n)
	}
	if _, ok := agent.ReadOnlineMarker(a.dataDir); ok {
		t.Fatal("还原后应清掉上线标记")
	}

	// 服务管理器拉起旧版本之后，它的恢复把事务收尾。
	if _, err := a.recovery(a.env.Version, &clock).Step(); err != nil {
		t.Fatal(err)
	}
	if tx := a.txn(t); tx.State != agent.TxnRolledBack {
		t.Fatalf("重启后应收在 rolled_back: %+v", tx)
	}
}

func TestCrashedUpgradeIsConfirmedWhenTheNewVersionIsOnline(t *testing.T) {
	a := newAutoUpgrade(t)
	a.crashAtRestart()
	a.markOnline(t, "1.8.0") // 新版本自己连上了 Hub，只是没人来确认
	clock := time.Now()
	if _, err := a.recovery("1.8.0", &clock).Step(); err != nil {
		t.Fatal(err)
	}
	if got := a.h.read(t, sysAgentBin); got != newAgentBody {
		t.Fatalf("确认时不得还原: %q", got)
	}
	if tx := a.txn(t); tx.State != agent.TxnConfirmed {
		t.Fatalf("状态 = %s", tx.State)
	}
	if n := a.note(t); n.Outcome != termproto.UpgradeOutcomeOK {
		t.Fatalf("结果 = %+v", n)
	}
}

func TestUnrecoveredSwapBlocksTheNextUpgrade(t *testing.T) {
	a := newAutoUpgrade(t)
	a.crashAtRestart()
	// 重启之后升级进程已经不在了（测试进程还活着，所以把「负责人还在吗」换成假值）。
	a.h.sys.txnEnv.PidAlive = func(int) bool { return false }
	if err := os.WriteFile(a.staged, []byte("#!/bin/sh\necho agent v3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	a.opts.expect = "1.9.0"
	_, err := a.run()
	if err == nil || !strings.Contains(err.Error(), "还没有收尾") {
		t.Fatalf("上一次升级已经替换却没收尾时，不能再开始新的（备份会把新版本当成旧版本留下）: %v", err)
	}
	if got := a.h.read(t, sysAgentBin); got != newAgentBody {
		t.Fatalf("拒绝时不得动已安装的程序: %q", got)
	}
	if got := a.h.read(t, sysAgentBin+".prev"); got != oldAgentBody {
		t.Fatalf("拒绝时不得覆盖旧程序的备份: %q", got)
	}
}

// ---------- 崩溃遗留的临时文件 ----------

func TestAutoUpgradeSweepsStaleTempFilesLeftByAKilledInstall(t *testing.T) {
	a := newAutoUpgrade(t)
	binDir := filepath.Dir(a.h.sys.p(sysAgentBin))
	stale := filepath.Join(binDir, ".tmp-relaymesh-agent-123456")
	stalePrev := filepath.Join(binDir, ".tmp-relaymesh-agent.prev-654321")
	fresh := filepath.Join(binDir, ".tmp-relaymesh-agent-999999")
	for _, p := range []string{stale, stalePrev, fresh} {
		if err := os.WriteFile(p, []byte("half-written"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-3 * time.Hour)
	for _, p := range []string{stale, stalePrev} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	a.onRestart(func(int) { a.markOnline(t, "1.8.0") })
	if _, err := a.run(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{stale, stalePrev} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s 是上次被杀时遗留的，应当被清掉", filepath.Base(p))
		}
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("刚写的临时文件可能正在被别的进程使用，不能删")
	}
}
