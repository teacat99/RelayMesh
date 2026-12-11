package terminal

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 远程设置自动升级模式（#362）的几道边缘防线——变异检查里存活过的分支，各补一个测试把它钉住：
//   - SSH 主机没有 Agent，要说「这是 SSH 主机」，而不是含糊的「不在线」；
//   - 库里是已启用的持久主机，但在线的那条连接是临时身份 / 尚未启用时，也不发任何帧；
//   - 管理员在等回执时关了页面（请求被取消）：审计仍然要落下来，用的是 Hub 自己的上下文。

func TestAutoUpgradeSetSaysSSHHostsHaveNoAgent(t *testing.T) {
	f := newRemoteFixture(t, nil)
	code, err := termproto.RandomMachineCode()
	if err != nil {
		t.Fatal(err)
	}
	rec := &model.TerminalHost{MachineCode: code, Kind: model.HostKindSSH, Status: termproto.HostStatusEnabled, Hostname: "ssh-box", AllowModel: true}
	if err := f.env.store.CreateSSHHost(context.Background(), rec); err != nil {
		t.Fatalf("前提：登记 SSH 主机: %v", err)
	}
	res := f.env.call("POST", "/api/v1/terminal/hosts/"+code+"/auto-upgrade", map[string]any{"mode": termproto.AutoUpgradeNotify}, f.env.admin()...)
	if res.Status != http.StatusConflict || res.Body["code"] != autoSetErrNotAgent {
		t.Fatalf("SSH 主机应 409 not_agent（而不是含糊的 not_online）: %d %s", res.Status, res.Raw)
	}
	if n := len(f.setFrames()); n != 0 {
		t.Fatalf("SSH 主机的请求不应让任何 Agent 收到帧，收到 %d 个", n)
	}
}

func TestAutoUpgradeSetOnlyReachesAnEnabledPersistentConnection(t *testing.T) {
	flip := func(set func(a *agentConn, on bool)) func(a *agentConn) func() {
		return func(a *agentConn) func() {
			set(a, true)
			return func() { set(a, false) }
		}
	}
	cases := []struct {
		name string
		do   func(a *agentConn) (restore func())
	}{
		{"在线的是临时身份", flip(func(a *agentConn, on bool) { a.mu.Lock(); a.temp = on; a.mu.Unlock() })},
		{"在线的连接尚未启用", flip(func(a *agentConn, on bool) { a.mu.Lock(); a.enabled = !on; a.mu.Unlock() })},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRemoteFixture(t, nil)
			a := f.env.hub.onlineAgent(f.agent.code)
			if a == nil {
				t.Fatal("前提：Agent 在线")
			}
			restore := tc.do(a)
			res := f.setMode(termproto.AutoUpgradeNotify)
			if res.Status != http.StatusConflict || res.Body["code"] != autoSetErrNotOnline {
				t.Fatalf("%s：应 409 not_online: %d %s", tc.name, res.Status, res.Raw)
			}
			if n := len(f.setFrames()); n != 0 {
				t.Fatalf("%s：不应发出任何帧，发出了 %d 个", tc.name, n)
			}
			restore()
			// 还原之后同一个请求就能成功：说明上面的拒绝确实是这个状态造成的，而不是别的原因。
			if res := f.setMode(termproto.AutoUpgradeNotify); res.Status != http.StatusOK {
				t.Fatalf("还原之后应能设置: %d %s", res.Status, res.Raw)
			}
		})
	}
}

func TestAutoUpgradeSetStillAuditsWhenTheRequestIsCanceled(t *testing.T) {
	f := newRemoteFixture(t, nil)
	f.agent.mu.Lock()
	f.agent.autoSetHook = func(termproto.AutoUpgradeSet) *termproto.AutoUpgradeSetResult { return nil } // 不回执：让请求一直等着
	f.agent.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan *autoSetError, 1)
	go func() {
		_, serr := f.env.hub.setAgentAutoUpgrade(ctx, f.agent.code, "tester", "203.0.113.9", termproto.AutoUpgradeNotify)
		done <- serr
	}()
	eventually(t, 3*time.Second, "设置帧已送达 Agent", func() bool { return len(f.setFrames()) == 1 })
	cancel() // 管理员关了页面

	select {
	case serr := <-done:
		if serr == nil || serr.code != autoSetErrTimeout {
			t.Fatalf("取消之后应以「结果未知」的 timeout 类错误返回: %+v", serr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("请求被取消之后应当很快返回，而不是继续等 Agent")
	}
	eventually(t, 3*time.Second, "取消也有审计", func() bool {
		logs := f.env.auditEvents(EvAutoUpgradeSet)
		return len(logs) == 1 && logs[0].Result == ResultFail && strings.Contains(logs[0].Detail, "result=canceled") &&
			logs[0].Actor == "tester" && logs[0].IP == "203.0.113.9"
	})
}
