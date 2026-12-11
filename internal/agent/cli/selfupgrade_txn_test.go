//go:build !windows

package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// 上一次升级的事务还没收尾时，Agent 在受理请求之前就拒绝（Web 点击与静默升级都一样），而不是把请求交接出去、
// 让升级进程在后面悄悄拒绝：那样网页上看到的是一个迟迟没有结果的升级。
func TestLinuxSelfUpgraderRefusesWhileAnUpgradeTransactionIsOpen(t *testing.T) {
	f := newFakeSelfOps()
	dataDir := t.TempDir()
	su := linuxSelfUpgrader(f.ops(), testEnv(t), resolved{dataDir: dataDir})
	if su == nil {
		t.Fatal("应具备能力")
	}
	gates := map[string]func(context.Context) (agent.HostSignal, bool){"Web 点击": su.HostImminent, "静默自动": su.HostBusy}
	ctx := context.Background()
	txnBusy := func(gate func(context.Context) (agent.HostSignal, bool)) (agent.HostSignal, bool) {
		sig, busy := gate(ctx)
		return sig, busy && sig.Kind == agent.HostUpgradeTxn
	}

	for name, gate := range gates {
		if sig, busy := txnBusy(gate); busy {
			t.Fatalf("%s：没有事务日志时不该被事务挡住: %+v", name, sig)
		}
	}

	// 负责的升级进程（这里是测试进程自己）还在：两条路径都拒绝，并写明原因。
	l, err := agent.BeginUpgradeTxn(dataDir, agent.UpgradeTxn{From: "1.0.0", To: "1.1.0", BinPath: "/x/agent", PrevPath: "/x/agent.prev"},
		time.Minute, time.Minute, agent.TxnEnv{})
	if err != nil {
		t.Fatal(err)
	}
	for name, gate := range gates {
		sig, busy := txnBusy(gate)
		if !busy || !strings.Contains(sig.Detail, "已经有一次升级事务在进行") || !strings.Contains(sig.Detail, "1.0.0 → 1.1.0") {
			t.Fatalf("%s：升级事务在进行中应被拒绝并写明原因: %+v busy=%v", name, sig, busy)
		}
	}

	// 事务收了尾：不再挡。
	if err := l.Advance(agent.TxnConfirmed, ""); err != nil {
		t.Fatal(err)
	}
	for name, gate := range gates {
		if sig, busy := txnBusy(gate); busy {
			t.Fatalf("%s：事务已确认，不该再被挡住: %+v", name, sig)
		}
	}
}
