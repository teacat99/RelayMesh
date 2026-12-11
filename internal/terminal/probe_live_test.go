//go:build !windows

package terminal

// 握手预演的两端接起来（#336 / M3，Agent 升级改造 #333）：
// probe_test.go 用手写的伪客户端锁住了 Hub 一侧；agent 包的单测用桩 Hub 锁住了 Agent 一侧。
// 这里让**真实的** agent.Probe 与 `selfcheck` 命令对着**真实的** Hub 与**真实在线的 Agent** 走一遍——
// 两侧各自测得再好，帧的字段、签名的口径、关闭码的含义对不上，也只有接起来才看得出来。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/cli"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// liveProbe 用 id 的身份对测试 Hub 做一次探测握手（真实的 agent.Probe，走与正式连接相同的拨号路径）。
func (e *testEnv) liveProbe(id *agent.Identity) (agent.ProbeResult, error) {
	e.t.Helper()
	target, err := agent.ParseServer(e.srv.URL)
	if err != nil {
		e.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), liveWait)
	defer cancel()
	return agent.Probe(ctx, agent.ProbeOptions{
		Server:   target,
		Trust:    agent.TrustOptions{Insecure: true},
		Identity: id,
		Version:  "v9.9.9-probe-live",
		Timeout:  liveWait,
	})
}

// dirState 是目录里每个文件的名字、大小与修改时间：用来证明「只读、不留痕」。
func dirState(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, ent := range ents {
		info, err := ent.Info()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s %d %d\n", ent.Name(), info.Size(), info.ModTime().UnixNano())
	}
	return b.String()
}

// 真实在线的 Agent 与同一份身份的探测并存：探测拿到 probe_ok(enabled)，在线的 Agent 毫发无损——没被顶掉、没有重连、
// 登记的还是原来那条连接。这是预演能放心在升级时运行的前提。
func TestLiveProbe_OnlineAgentIsNotDisturbed(t *testing.T) {
	dir := t.TempDir()
	e, la, _ := liveSetup(t, liveOpts{dir: dir})
	online := e.hub.onlineAgent(la.code)
	if online == nil {
		t.Fatal("真实 Agent 应已在线")
	}
	before, err := e.store.GetTerminalHost(t.Context(), la.code)
	if err != nil || before == nil {
		t.Fatalf("读主机记录失败: %v", err)
	}
	mark := la.mark()

	id, err := agent.LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.liveProbe(id)
	if err != nil {
		t.Fatalf("探测应当通过，得到错误: %v", err)
	}
	if res.Mode != agent.ProbeModeOK || res.Status != termproto.WelcomeEnabled || res.MachineCode != la.code {
		t.Fatalf("应得到 probe_ok(enabled) 与本机机器码，实际 %+v", res)
	}

	time.Sleep(300 * time.Millisecond)
	if got := e.hub.onlineAgent(la.code); got != online {
		t.Fatal("在线登记被换掉了：探测不应登记任何连接")
	}
	if n := e.onlineCount(); n != 1 {
		t.Fatalf("在线连接数应仍为 1，实际 %d", n)
	}
	if evs := la.snapshot(mark); len(evs) != 0 {
		t.Fatalf("探测期间真实 Agent 不应有任何状态变化（被顶掉会重连），实际: %s", briefEvents(evs, 4))
	}
	after, err := e.store.GetTerminalHost(t.Context(), la.code)
	if err != nil || after == nil {
		t.Fatalf("读主机记录失败: %v", err)
	}
	if (before.LastSeenAt == nil) != (after.LastSeenAt == nil) || (before.LastSeenAt != nil && !before.LastSeenAt.Equal(*after.LastSeenAt)) {
		t.Fatalf("探测不得刷新最后在线时间: 前 %v 后 %v", before.LastSeenAt, after.LastSeenAt)
	}
	if after.AgentVersion != before.AgentVersion {
		t.Fatalf("探测自报的版本不得写进主机记录: 前 %q 后 %q", before.AgentVersion, after.AgentVersion)
	}
}

// 陌生主机、发现窗口关着：与真握手一样以 4405 被拒；类别是「被服务端拒绝」，不是「连不上」；也不留任何记录。
func TestLiveProbe_UnknownMachineIsRejectedAndNotRecorded(t *testing.T) {
	e := newTestEnv(t)
	id, err := agent.NewTemporaryIdentity()
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.liveProbe(id)
	var pe *agent.ProbeError
	if !errors.As(err, &pe) {
		t.Fatalf("应得到 *agent.ProbeError，实际 %v", err)
	}
	if pe.Class != agent.ProbeRejected || pe.Code != termproto.CloseUnknownMachine {
		t.Fatalf("陌生主机应以 4405 被拒（rejected），实际 class=%s code=%d detail=%s", pe.Class, pe.Code, pe.Detail)
	}
	if !strings.Contains(pe.Detail, "接入主机") {
		t.Fatalf("原因应指引管理员开发现窗口: %s", pe.Detail)
	}
	if n := len(e.hub.pending.snapshot()); n != 0 {
		t.Fatalf("被拒的探测不得留下待启用条目，实际 %d", n)
	}
}

// 发现窗口里的陌生主机：探测得到 probe_ok(pending)——预演据此知道「这台主机会进待启用」——但不真的进待启用列表。
func TestLiveProbe_DiscoveryWindowAnswersPendingWithoutEnrolling(t *testing.T) {
	e := newTestEnv(t)
	e.openDiscovery(e.admin())
	id, err := agent.NewTemporaryIdentity()
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.liveProbe(id)
	if err != nil {
		t.Fatalf("探测应当通过，得到错误: %v", err)
	}
	if res.Mode != agent.ProbeModeOK || res.Status != termproto.WelcomePending {
		t.Fatalf("发现窗口内的陌生主机应得到 probe_ok(pending)，实际 %+v", res)
	}
	time.Sleep(150 * time.Millisecond)
	if n := len(e.hub.pending.snapshot()); n != 0 {
		t.Fatalf("探测不得把主机加进待启用列表，实际 %d 条", n)
	}
	if recs, _ := e.store.ListTerminalHosts(t.Context()); len(recs) != 0 {
		t.Fatalf("探测不得写入主机记录: %d", len(recs))
	}
	if n := e.onlineCount(); n != 0 {
		t.Fatalf("探测不得登记在线连接，实际 %d", n)
	}
}

// 真实的 `selfcheck` 命令（升级前预演对新程序运行的那一条）对着真实 Hub：退出码 0、结果行写明 probe_ok / enabled，
// 只读身份目录（文件一个字节、一个时间戳都不变，也不新建任何文件），在线的 Agent 照常在线。
func TestLiveSelfcheck_RealCommandAgainstRealHub(t *testing.T) {
	dir := t.TempDir()
	e, la, _ := liveSetup(t, liveOpts{dir: dir})
	online := e.hub.onlineAgent(la.code)
	if online == nil {
		t.Fatal("真实 Agent 应已在线")
	}
	mark := la.mark()
	state := dirState(t, dir)

	const version = "v9.9.9-selfcheck-live"
	var out, errOut bytes.Buffer
	code := cli.Run(t.Context(), []string{
		"selfcheck", "--server", e.srv.URL, "--insecure", "--data-dir", dir, "--expect-version", version,
	}, cli.Env{
		Version: version,
		Stdout:  &out,
		Stderr:  &errOut,
		Getenv:  func(string) string { return "" },
	})
	if code != 0 {
		t.Fatalf("selfcheck 应通过（退出码 0），实际 %d\nstdout: %s\nstderr: %s", code, out.String(), errOut.String())
	}
	for _, want := range []string{`RM-SELFCHECK `, `"probe":"probe_ok"`, `"status":"enabled"`, `"machine_code":"` + la.code + `"`, `"version":"` + version + `"`} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("结果里应含 %s:\n%s", want, out.String())
		}
	}

	if got := dirState(t, dir); got != state {
		t.Fatalf("selfcheck 必须只读、不留痕，身份目录变了:\n前:\n%s后:\n%s", state, got)
	}
	time.Sleep(300 * time.Millisecond)
	if e.hub.onlineAgent(la.code) != online || e.onlineCount() != 1 {
		t.Fatal("selfcheck 不得改变在线登记")
	}
	if evs := la.snapshot(mark); len(evs) != 0 {
		t.Fatalf("selfcheck 期间真实 Agent 不应有任何状态变化，实际: %s", briefEvents(evs, 4))
	}

	// 版本不符：没对 Hub 做任何事就失败，退出码 1，结果行里是 version 类。
	out.Reset()
	errOut.Reset()
	code = cli.Run(t.Context(), []string{
		"selfcheck", "--server", e.srv.URL, "--insecure", "--data-dir", dir, "--expect-version", "v0.0.1-not-me",
	}, cli.Env{Version: version, Stdout: &out, Stderr: &errOut, Getenv: func(string) string { return "" }})
	if code != 1 || !strings.Contains(out.String(), `"class":"version"`) {
		t.Fatalf("版本不符应以退出码 1 失败并报 version 类，实际 %d\n%s", code, out.String())
	}
}
