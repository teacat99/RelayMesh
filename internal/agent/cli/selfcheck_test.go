package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// selfcheck（#336 / M3）：升级前预演里由 Agent 对新程序运行的自检。要钉住的几件事：
//   - 结果只认输出里的 RM-SELFCHECK 行（JSON），成败都打；
//   - 只读：不生成身份、不改任何本机文件；
//   - 探测握手发给 Hub 之前先看版本，版本不对不去打扰 Hub；
//   - 旧版 Hub（挑战里没有 caps）一个 Hello 也不发。

// selfcheckHub 是一个假 Hub：caps 决定它是否声明探测能力；answer 在收到 Hello 后给出应答（nil 表示不应答直接关闭 4409）。
type selfcheckHub struct {
	srv    *httptest.Server
	hellos atomic.Int32
	probes atomic.Int32 // 收到的 probe=true 的 hello 数
	conns  atomic.Int32
}

func newSelfcheckHub(t *testing.T, caps []string, answer func(h termproto.Hello, code string) any) *selfcheckHub {
	t.Helper()
	hub := &selfcheckHub{}
	hub.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{termproto.SubprotocolAgent}, CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		hub.conns.Add(1)
		ctx := r.Context()
		nonce, _ := termproto.NewNonce()
		b, _ := json.Marshal(termproto.Challenge{T: termproto.TChallenge, V: termproto.ProtocolVersion, Nonce: termproto.EncodeKey(nonce), Caps: caps})
		if ws.Write(ctx, websocket.MessageText, b) != nil {
			return
		}
		rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, data, err := ws.Read(rctx)
		if err != nil {
			return
		}
		var h termproto.Hello
		if json.Unmarshal(data, &h) != nil || h.T != termproto.THello {
			return
		}
		hub.hellos.Add(1)
		if h.Probe {
			hub.probes.Add(1)
		}
		pub, _ := termproto.DecodeKey(h.Pub, 32)
		code := termproto.MachineCode(pub)
		if answer == nil {
			_ = ws.Close(websocket.StatusCode(termproto.CloseDisabled), "disabled")
			return
		}
		out, _ := json.Marshal(answer(h, code))
		_ = ws.Write(ctx, websocket.MessageText, out)
		_ = ws.Close(websocket.StatusNormalClosure, "")
	}))
	t.Cleanup(hub.srv.Close)
	return hub
}

func probeOKAnswer(status string) func(termproto.Hello, string) any {
	return func(_ termproto.Hello, code string) any {
		return termproto.ProbeOK{T: termproto.TProbeOK, Status: status, MachineCode: code}
	}
}

// runSelfcheck 运行 selfcheck 并取出结果行。
func runSelfcheck(t *testing.T, args ...string) (int, selfcheckReport, Env) {
	t.Helper()
	code, env := runCLI(t, append([]string{"selfcheck"}, args...), nil)
	rep, ok := parseSelfcheck(out(env))
	if !ok && code != 2 {
		t.Fatalf("输出里没有 %q 结果行（code=%d）:\n%s\nstderr=%s", selfcheckMarker, code, out(env), errOut(env))
	}
	return code, rep, env
}

func TestSelfcheck_ProbePassesAndLeavesTheDataDirAlone(t *testing.T) {
	dir := t.TempDir()
	id, err := agent.LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	hub := newSelfcheckHub(t, []string{termproto.CapProbe}, probeOKAnswer(termproto.WelcomeEnabled))

	code, rep, env := runSelfcheck(t, "--server", hub.srv.URL, "--insecure", "--data-dir", dir, "--expect-version", "1.7.0-test")
	if code != 0 {
		t.Fatalf("应通过: code=%d rep=%+v stderr=%s", code, rep, errOut(env))
	}
	if rep.V != 1 || rep.Version != "1.7.0-test" || rep.Probe != selfcheckProbeOK || rep.Status != termproto.WelcomeEnabled ||
		rep.MachineCode != id.MachineCode() || rep.Class != "" || rep.Protocol != termproto.ProtocolVersion || rep.OS == "" || rep.Arch == "" {
		t.Fatalf("结果不对: %+v", rep)
	}
	if hub.probes.Load() != 1 || hub.hellos.Load() != 1 {
		t.Fatalf("应只发一次探测 hello: hellos=%d probes=%d", hub.hellos.Load(), hub.probes.Load())
	}
	if !strings.Contains(out(env), "探测握手通过") {
		t.Errorf("应有一句给人看的结论: %q", out(env))
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "identity.key" {
		t.Fatalf("selfcheck 不该在数据目录里留下任何东西: %v %v", entries, err)
	}
}

func TestSelfcheck_LegacyHubGetsNoHello(t *testing.T) {
	dir := t.TempDir()
	if _, err := agent.LoadOrCreateIdentity(dir); err != nil {
		t.Fatal(err)
	}
	hub := newSelfcheckHub(t, nil, probeOKAnswer(termproto.WelcomeEnabled)) // 旧版 Hub：挑战里没有 caps

	code, rep, _ := runSelfcheck(t, "--server", hub.srv.URL, "--insecure", "--data-dir", dir)
	if code != 0 || rep.Probe != selfcheckProbeReachable || rep.Class != "" {
		t.Fatalf("旧版 Hub 应按「可达」通过: code=%d %+v", code, rep)
	}
	// 给假 Hub 一点时间处理关闭，再确认它从没收到 Hello。
	time.Sleep(200 * time.Millisecond)
	if hub.hellos.Load() != 0 {
		t.Fatalf("不能给没有声明探测能力的 Hub 发 Hello: %d", hub.hellos.Load())
	}
}

func TestSelfcheck_WrongVersionFailsWithoutBotheringTheHub(t *testing.T) {
	dir := t.TempDir()
	if _, err := agent.LoadOrCreateIdentity(dir); err != nil {
		t.Fatal(err)
	}
	hub := newSelfcheckHub(t, []string{termproto.CapProbe}, probeOKAnswer(termproto.WelcomeEnabled))

	code, rep, _ := runSelfcheck(t, "--server", hub.srv.URL, "--insecure", "--data-dir", dir, "--expect-version", "9.9.9")
	if code != 1 || rep.Class != selfcheckClassVersion || !strings.Contains(rep.Detail, "9.9.9") || rep.Version != "1.7.0-test" {
		t.Fatalf("版本不符应失败: code=%d %+v", code, rep)
	}
	if hub.conns.Load() != 0 {
		t.Fatalf("版本都不对，不该去连 Hub: %d", hub.conns.Load())
	}
}

func TestSelfcheck_MissingIdentityIsReportedNotCreated(t *testing.T) {
	dir := t.TempDir()
	hub := newSelfcheckHub(t, []string{termproto.CapProbe}, probeOKAnswer(termproto.WelcomeEnabled))

	code, rep, _ := runSelfcheck(t, "--server", hub.srv.URL, "--insecure", "--data-dir", dir)
	if code != 1 || rep.Probe != selfcheckProbeFailed || rep.Class != string(agent.ProbeIdentity) {
		t.Fatalf("没有身份文件应是 identity 失败: code=%d %+v", code, rep)
	}
	if _, err := agent.LoadIdentity(dir); err == nil {
		t.Fatal("selfcheck 绝不能替这台主机生成身份")
	}
	if hub.conns.Load() != 0 {
		t.Fatal("没有身份就不该去连 Hub")
	}
}

func TestSelfcheck_HubRejectionKeepsClassAndCode(t *testing.T) {
	dir := t.TempDir()
	if _, err := agent.LoadOrCreateIdentity(dir); err != nil {
		t.Fatal(err)
	}
	hub := newSelfcheckHub(t, []string{termproto.CapProbe}, nil) // 收到 Hello 后以 4409（停用）关闭

	code, rep, _ := runSelfcheck(t, "--server", hub.srv.URL, "--insecure", "--data-dir", dir)
	if code != 1 || rep.Probe != selfcheckProbeFailed || rep.Class != string(agent.ProbeRejected) || rep.Code != termproto.CloseDisabled {
		t.Fatalf("被 Hub 拒绝应是 rejected + 关闭码: code=%d %+v", code, rep)
	}
}

func TestSelfcheck_UnreachableHubIsAConnectFailure(t *testing.T) {
	dir := t.TempDir()
	if _, err := agent.LoadOrCreateIdentity(dir); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()

	code, rep, _ := runSelfcheck(t, "--server", url, "--insecure", "--data-dir", dir, "--timeout", "3s")
	if code != 1 || rep.Class != string(agent.ProbeConnect) || rep.Detail == "" {
		t.Fatalf("连不上应是 connect: code=%d %+v", code, rep)
	}
}

func TestSelfcheck_PlaintextNeedsInsecureJustLikeARealConnection(t *testing.T) {
	dir := t.TempDir()
	if _, err := agent.LoadOrCreateIdentity(dir); err != nil {
		t.Fatal(err)
	}
	hub := newSelfcheckHub(t, []string{termproto.CapProbe}, probeOKAnswer(termproto.WelcomeEnabled))

	code, rep, _ := runSelfcheck(t, "--server", hub.srv.URL, "--data-dir", dir) // 没有 --insecure
	if code != 1 || rep.Class != string(agent.ProbeConnect) || !strings.Contains(rep.Detail, "--insecure") {
		t.Fatalf("预演不能比正式连接更宽松: code=%d %+v", code, rep)
	}
}

func TestSelfcheck_WithoutServerOnlyChecksTheVersion(t *testing.T) {
	for name, args := range map[string][]string{
		"没给服务端地址":    {"--expect-version", "1.7.0-test"},
		"--no-probe": {"--server", "https://hub.example.com", "--no-probe", "--expect-version", "1.7.0-test"},
	} {
		t.Run(name, func(t *testing.T) {
			code, rep, env := runSelfcheck(t, args...)
			if code != 0 || rep.Probe != selfcheckProbeSkipped || rep.Class != "" {
				t.Fatalf("code=%d %+v", code, rep)
			}
			if !strings.Contains(out(env), "没有做探测握手") {
				t.Errorf("应说明没有探测: %q", out(env))
			}
		})
	}
}

func TestSelfcheck_BadFlagsExitWithUsageError(t *testing.T) {
	code, env := runCLI(t, []string{"selfcheck", "--no-such-flag"}, nil)
	if code != 2 {
		t.Fatalf("code=%d stderr=%q", code, errOut(env))
	}
	if code, _ := runCLI(t, []string{"selfcheck", "extra-arg"}, nil); code != 2 {
		t.Fatalf("多余的参数应是参数错误: %d", code)
	}
}

// 结果行解析：前面有别的输出也只认带标记的那一行；有多行取最后一行；坏 JSON 当没有。
func TestParseSelfcheck(t *testing.T) {
	good := `{"v":1,"version":"2.0.0","protocol":3,"os":"linux","arch":"amd64","probe":"probe_ok","status":"enabled"}`
	rep, ok := parseSelfcheck("some noise\nselfcheck: 版本 2.0.0\n" + selfcheckMarker + good + "\ntrailing\n")
	if !ok || rep.Version != "2.0.0" || rep.Probe != selfcheckProbeOK {
		t.Fatalf("%v %+v", ok, rep)
	}
	later := `{"v":1,"version":"2.0.1","probe":"skipped"}`
	rep, ok = parseSelfcheck(selfcheckMarker + good + "\n" + selfcheckMarker + later + "\n")
	if !ok || rep.Version != "2.0.1" {
		t.Fatalf("多行应取最后一行: %v %+v", ok, rep)
	}
	if _, ok := parseSelfcheck(selfcheckMarker + "{not json}\n"); ok {
		t.Fatal("坏 JSON 不该算结果")
	}
	if _, ok := parseSelfcheck("no marker here"); ok {
		t.Fatal("没有标记不该算结果")
	}
}
