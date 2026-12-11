package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
)

// supervise run 把当前程序的版本标识写进看护的状态文件（#359 第二期 A4）：真起一个看护（子进程是 sleep），
// 读它的状态，确认写进去的就是 programVersionTag(env)——升级换了程序文件之后，status 才拿得出「看护比程序旧」的证据。
func TestSuperviseRunWritesTheProgramVersionIntoTheStateFile(t *testing.T) {
	dir := t.TempDir()
	m := supervise.Manifest{
		Version:  supervise.ManifestVersion,
		Name:     supervise.NameAgent,
		Argv:     []string{"/bin/sh", "-c", "exec sleep 300"},
		StateDir: filepath.Join(dir, "state"),
	}
	data, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "agent.supervise.json")
	if err := os.WriteFile(manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}

	env := testEnv(t)
	env.Version, env.Rev = "v9.9.9-test", "abc123def456"
	const want = "v9.9.9-test (rev abc123def456)"

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- superviseRun(ctx, []string{"--manifest", manifest}, env) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("superviseRun 没有在 20 秒内返回")
		}
	})

	ref := m.Ref()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if st := supervise.Check(ref); st.Running && st.Version != "" {
			if st.Version != want {
				t.Fatalf("状态文件里的版本应是 %q，实际 %q", want, st.Version)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("10 秒内没有看到看护记下版本：%+v", supervise.Check(ref))
		}
		time.Sleep(20 * time.Millisecond)
	}

	// supervise status 拿它与「当前程序」比：同一个版本不说话；程序换了（这里用另一个版本号模拟升级）就说看护旧了，并给出命令。
	target := superviseTarget{ref: ref, manifest: manifest}
	status := func(version, rev string) string {
		e := testEnv(t)
		e.Version, e.Rev = version, rev
		superviseStatusOne(e, target)
		return out(e)
	}
	if text := status("v9.9.9-test", "abc123def456"); strings.Contains(text, "看护程序:") {
		t.Fatalf("看护与当前程序同一版本，status 不该说它旧:\n%s", text)
	}
	text := status("v10.0.0-test", "fff000fff000")
	for _, w := range []string{
		"看护程序: " + want + "；当前程序是 v10.0.0-test (rev fff000fff000)",
		"supervise stop --name agent --state-dir " + ref.StateDir,
		"supervise up --manifest " + manifest,
	} {
		if !strings.Contains(text, w) {
			t.Errorf("程序比看护新时 status 应有 %q:\n%s", w, text)
		}
	}

	// 状态文件里有最近一次接力的结局时，status 要把它说出来（#359 第二期 A2）；没有记录就一个字不提。
	if text := status("v9.9.9-test", "abc123def456"); strings.Contains(text, "接力:") {
		t.Fatalf("没有接力记录，status 不该提接力:\n%s", text)
	}
	setHandoffNote(t, ref, "接力失败（新看护没有就绪），继续由旧看护运行", time.Now().Add(-3*time.Minute))
	if text := status("v9.9.9-test", "abc123def456"); !strings.Contains(text, "  接力: 接力失败（新看护没有就绪），继续由旧看护运行（3 分钟前）") {
		t.Fatalf("status 应说出最近一次接力的结局与多久之前:\n%s", text)
	}
}

// setHandoffNote 直接改看护状态文件里的「最近一次接力」两项（看护此刻空闲、不会同时写它）：status 只读这个文件，
// 用它就能在不真的接力一次的情况下，走通 supervise status 这条命令的输出。
func setHandoffNote(t *testing.T, ref supervise.Ref, note string, at time.Time) {
	t.Helper()
	data, err := os.ReadFile(ref.StatePath())
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	raw["last_handoff"] = note
	raw["last_handoff_at"] = at.UTC().Format(time.RFC3339Nano)
	patched, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	tmp := ref.StatePath() + ".test"
	if err := os.WriteFile(tmp, patched, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, ref.StatePath()); err != nil {
		t.Fatal(err)
	}
}
