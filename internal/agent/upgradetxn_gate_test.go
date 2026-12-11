package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Agent 在受理升级请求之前自查事务日志（PendingUpgradeTxn），升级进程开始时又会建账（BeginUpgradeTxn）。
// 两边必须对「这份日志是否挡着新的升级」给出同一个答案：Agent 放行而升级进程拒绝，用户看到的就是一个交接出去之后
// 迟迟没有结果的升级（真实 systemd 端到端演练里撞见过：上一次升级的进程还在收尾，下一次请求已经到了）。
func TestPendingUpgradeTxnAgreesWithWhatBeginWouldRefuse(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	base := UpgradeTxn{From: "1.0.0", To: "1.1.0", BinPath: "/x/agent", PrevPath: "/x/agent.prev"}
	const inProgress, unfinished = "已经有一次升级事务在进行", "还没有收尾"
	cases := []struct {
		name    string
		state   string        // 建账后推进到的状态；空表示没有日志
		alive   bool          // 检查时负责的升级进程还在吗
		later   time.Duration // 检查时离建账过去了多久
		blocked bool
		reason  string
	}{
		{"没有日志", "", false, 0, false, ""},
		{"升级进程在进行中（准备）", TxnPrepared, true, time.Second, true, inProgress},
		{"升级进程在进行中（已重启）", TxnRestarted, true, time.Second, true, inProgress},
		{"进程没了、还没动过程序（准备）", TxnPrepared, false, time.Second, false, ""},
		{"进程没了、还没动过程序（已备份）", TxnBackedUp, false, time.Second, false, ""},
		{"进程没了、程序已替换", TxnSwapped, false, time.Second, true, unfinished},
		{"进程没了、新版本已重启", TxnRestarted, false, time.Second, true, unfinished},
		{"进程没了、还原做到一半", TxnRollingBack, false, time.Second, true, unfinished},
		{"进程还在但过了截止时间、没动过程序", TxnBackedUp, true, 24 * time.Hour, false, ""},
		{"进程还在但过了截止时间、程序已替换", TxnSwapped, true, 24 * time.Hour, true, unfinished},
		{"已确认", TxnConfirmed, false, time.Second, false, ""},
		{"已还原", TxnRolledBack, false, time.Second, false, ""},
		{"已中断", TxnInterrupted, false, time.Second, false, ""},
		{"失败（留给人看的，不挡下一次升级）", TxnFailed, false, time.Second, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			now := t0
			env := TxnEnv{
				Now:      func() time.Time { return now },
				PidAlive: func(int) bool { return true },
				BootID:   func() string { return "boot-1" },
			}
			if c.state != "" {
				l, err := BeginUpgradeTxn(dir, base, time.Minute, time.Minute, env)
				if err != nil {
					t.Fatal(err)
				}
				if c.state != TxnPrepared {
					if err := l.Advance(c.state, "x"); err != nil {
						t.Fatal(err)
					}
				}
			}
			now = t0.Add(c.later)
			env.PidAlive = func(int) bool { return c.alive }

			sig, busy := PendingUpgradeTxn(dir, env)
			if busy != c.blocked {
				t.Fatalf("自查 busy = %v，期望 %v（%+v）", busy, c.blocked, sig)
			}
			if busy && (sig.Kind != HostUpgradeTxn || !strings.Contains(sig.Detail, c.reason)) {
				t.Fatalf("自查给出的信号不对: %+v，原因应含 %q", sig, c.reason)
			}
			_, err := BeginUpgradeTxn(dir, base, time.Minute, time.Minute, env)
			if (err != nil) != c.blocked {
				t.Fatalf("建账 err = %v，期望被拒绝 = %v——与 Agent 自查的结论不一致", err, c.blocked)
			}
			if err != nil && !strings.Contains(err.Error(), c.reason) {
				t.Fatalf("建账的拒绝原因应含 %q: %v", c.reason, err)
			}
		})
	}
}

func TestPendingUpgradeTxnIgnoresAnUnreadableJournal(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(UpgradeTxnPath(dir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(UpgradeTxnPath(dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sig, busy := PendingUpgradeTxn(dir, TxnEnv{}); busy {
		t.Fatalf("读不懂的日志无从判断，不该挡升级（建账会覆盖它）: %+v", sig)
	}
	if _, err := BeginUpgradeTxn(dir, UpgradeTxn{From: "1.0.0", To: "1.1.0", BinPath: "/x/a", PrevPath: "/x/a.prev"}, time.Minute, time.Minute, TxnEnv{}); err != nil {
		t.Fatalf("读不懂的日志应被新的事务覆盖: %v", err)
	}
	if sig, busy := PendingUpgradeTxn("", TxnEnv{}); busy {
		t.Fatalf("没有数据目录就没有日志: %+v", sig)
	}
}
