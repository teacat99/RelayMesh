package terminal

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/bridgeinst"
	"github.com/teacat99/RelayMesh/v2/internal/sdkshimver"
	"github.com/teacat99/RelayMesh/v2/internal/termexec"
)

// ---------- 夹具：真实垫片输出（testdata/sdk）与用真实类型生成的输出 ----------

func readFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "sdk", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func okRun(stdout string) sdkRunOutcome {
	return sdkRunOutcome{RunID: "r1", State: model.RunSucceeded, ExitCode: intp(0), Stdout: stdout}
}

var testEnvDerive = sdkDeriveEnv{HubShimVersion: sdkshimver.Version, CanInstallShim: true}

// shimEnvelope 用垫片真正的输出器（bridgeinst.Emitter）写一行 status 的 done，桥那一栏用真实类型——
// 字段名对不上时，这里的测试会立刻失败，而不是等到生产环境才发现界面全是空的。
func shimEnvelope(t *testing.T, bridge bridgeinst.BridgeStatus, mut func(m map[string]any)) string {
	t.Helper()
	res := map[string]any{
		"shim": map[string]any{
			"version": sdkshimver.Version, "path": "/home/dev/.local/bin/relaymesh-sdk-agent", "os": "linux", "arch": "amd64",
			"protocol": "sdk.v1", "verified_bridge": "1.0.0",
		},
		"state_dir":    "/home/dev/.local/state/relaymesh-sdk-agent",
		"bridge":       bridge,
		"key":          map[string]any{"ready": true, "source": "file"},
		"resources":    map[string]any{"max_runs": 0, "slots_in_use": -1, "rss_limit_mb": 4096},
		"hazards":      []bridgeinst.Hazard{},
		"capabilities": []string{"bridge-install-v1", "key-ticket-v1", "agents-list-v1"},
	}
	if mut != nil {
		mut(res)
	}
	var buf bytes.Buffer
	bridgeinst.NewEmitter(&buf, true, nil).Done("status", res, "")
	return buf.String()
}

func installedBridge() bridgeinst.BridgeStatus {
	return bridgeinst.BridgeStatus{
		Found: true, Source: bridgeinst.SourceInstalled, Path: "/home/dev/.local/state/relaymesh-sdk-agent/bridge/current/cursor-sdk-bridge",
		Version: "1.0.0", Executable: true, Size: 42 << 20, Integrity: "ok", ManifestOK: true,
		Current: "1.0.0", CurrentState: "ok", Previous: "0.9.0", PreviousState: "ok",
		Installed: []bridgeinst.InstalledInfo{
			{Version: "1.0.0", Current: true, Size: 42 << 20, Source: "github", InstalledAt: "2026-12-01T10:00:00Z"},
			{Version: "0.9.0", Previous: true, Size: 40 << 20, Source: "fast", InstalledAt: "2026-11-01T10:00:00Z"},
		},
	}
}

// ---------- parseSDKOutput ----------

func TestParseSDKOutputReadsProbesFinalLinesAndProgress(t *testing.T) {
	t.Run("没有垫片的探针", func(t *testing.T) {
		o := parseSDKOutput(`{"rm_probe":"no_shim"}` + "\n")
		if o.Probe != "no_shim" || o.Final != nil || o.Junk != 0 {
			t.Fatalf("%+v", o)
		}
	})
	t.Run("旧垫片：探针 + 版本行", func(t *testing.T) {
		o := parseSDKOutput("{\"rm_probe\":\"status_failed\",\"exit\":2}\nrelaymesh-sdk-agent 0.2.0-p2（实验版）\n协议：sdk.v1\n")
		if o.Probe != "status_failed" || o.ProbeExit != 2 || len(o.Trailer) != 2 || o.Trailer[0] != "relaymesh-sdk-agent 0.2.0-p2（实验版）" {
			t.Fatalf("%+v", o)
		}
	})
	t.Run("过程事件取最近一条，最后一行取最后的 done / error", func(t *testing.T) {
		in := strings.Join([]string{
			`{"event":"phase","phase":"resolve","message":"查询官方最新版本"}`,
			`{"event":"phase","phase":"download","message":"下载 1.0.0"}`,
			`{"event":"progress","phase":"download","bytes":1048576,"total":4194304,"source":"github"}`,
			`{"event":"progress","phase":"download","bytes":2097152,"total":4194304,"source":"github"}`,
			`{"event":"info","kind":"x"}`,
			`{"action":"install","event":"error","code":"no_network","message":"连不上"}`,
			`{"action":"install","event":"done","result":{"version":"1.0.0"}}`,
		}, "\n")
		o := parseSDKOutput(in)
		if o.Phase != "download" || o.PhaseMsg != "下载 1.0.0" {
			t.Fatalf("phase=%q %q", o.Phase, o.PhaseMsg)
		}
		if o.Progress == nil || o.Progress.Bytes != 2097152 || o.Progress.Total != 4194304 || o.Progress.Source != "github" {
			t.Fatalf("progress=%+v", o.Progress)
		}
		if o.Final == nil || o.Final.Event != "done" || o.Final.Action != "install" {
			t.Fatalf("final=%+v", o.Final)
		}
	})
	t.Run("CRLF 与空行不影响", func(t *testing.T) {
		o := parseSDKOutput("\r\n{\"action\":\"check\",\"event\":\"error\",\"code\":\"busy\",\"message\":\"m\"}\r\n\r\n")
		if o.Final == nil || o.Final.Code != "busy" {
			t.Fatalf("%+v", o)
		}
	})
}

func TestParseSDKOutputTreatsHostTextAsUntrusted(t *testing.T) {
	huge := `{"event":"phase","phase":"x","message":"` + strings.Repeat("a", sdkMaxLineBytes+10) + `"}`
	for name, in := range map[string]string{
		"超长的行":      huge,
		"不是 JSON":   "hello\nworld",
		"半截 JSON":   `{"event":"done","action":"status","result":{"shim"`,
		"字段类型不对":    `{"event":"progress","bytes":"many","total":true}`,
		"未知的探针值":    `{"rm_probe":"pwned"}`,
		"探针退出码是负数":  `{"rm_probe":"status_failed","exit":-5}`,
		"数组而不是对象":   `[1,2,3]`,
		"进度数值荒谬":    `{"event":"progress","bytes":-1,"total":9223372036854775807}`,
		"只有一个大括号":   `{`,
		"NUL 与控制字符": "{\x00\x01\x02}\n\x1b[31m{}",
	} {
		o := parseSDKOutput(in) // 不能 panic
		if o.Final != nil {
			t.Errorf("%s：不该读出最后一行：%+v", name, o.Final)
		}
		if o.Probe == "pwned" {
			t.Errorf("%s：不认识的探针值不能被采纳", name)
		}
		if o.Progress != nil {
			t.Errorf("%s：荒谬的进度不能被采纳：%+v", name, o.Progress)
		}
	}
	if o := parseSDKOutput(`{"rm_probe":"status_failed","exit":-5}`); o.ProbeExit != 0 {
		t.Errorf("退出码范围外应当忽略，得到 %d", o.ProbeExit)
	}
	// 文字被净化并限长：控制字符与方向控制符不会进到视图里。
	o := parseSDKOutput(`{"event":"phase","phase":"download\u202e","message":"` + strings.Repeat("长", 1000) + `\u0007"}`)
	if strings.ContainsAny(o.Phase, "\u202e\u0007") || strings.ContainsRune(o.PhaseMsg, '\u0007') || len([]rune(o.PhaseMsg)) > sdkMaxTextRunes {
		t.Errorf("phase=%q msg 长度=%d", o.Phase, len([]rune(o.PhaseMsg)))
	}
	// 非 JSON 行只有在探针标记之后才被留作尾部，且最多 sdkMaxTrailer 行。
	many := `{"rm_probe":"status_failed","exit":2}` + strings.Repeat("\nline", 20)
	if o := parseSDKOutput(many); len(o.Trailer) != sdkMaxTrailer {
		t.Errorf("尾部行数 = %d", len(o.Trailer))
	}
	if o := parseSDKOutput("line\n" + `{"rm_probe":"no_shim"}`); len(o.Trailer) != 0 {
		t.Errorf("探针之前的行不是尾部：%v", o.Trailer)
	}
}

// ---------- 真实输出 → 状态 ----------

func TestDeriveSDKStatusFromRealShimOutput(t *testing.T) {
	cases := []struct {
		file       string
		state      string
		reason     string
		keyReady   bool
		msgHas     string
		bridgeFlag bool
	}{
		{"status-nobridge.json", SDKStateNoBridge, "", false, "还没有官方桥", true},
		{"status-keyenv.json", SDKStateNoBridge, "", true, "还没有官方桥", true},
		{"status-envbridge.json", SDKStateReady, "", false, "环境变量指定的", true},
		{"status-flagmissing.json", SDKStateBridgeBroken, "bridge_missing", false, "桥文件不存在", true},
	}
	for _, c := range cases {
		v := deriveSDKStatus(okRun(readFixture(t, c.file)), testEnvDerive)
		if v.State != c.state || v.Reason != c.reason || !strings.Contains(v.Message, c.msgHas) {
			t.Errorf("%s：state=%s reason=%s msg=%q", c.file, v.State, v.Reason, v.Message)
			continue
		}
		if v.Shim == nil || v.Shim.Version != sdkshimver.Version || v.Shim.OS != "linux" || v.Shim.Arch != "amd64" || v.Shim.UpdateAvailable {
			t.Errorf("%s：垫片信息不对 %+v", c.file, v.Shim)
		}
		if v.Shim != nil && (len(v.Shim.Capabilities) != 3 || v.Shim.Capabilities[0] != "bridge-install-v1" || v.Shim.HubVersion != sdkshimver.Version) {
			t.Errorf("%s：能力 / Hub 版本不对 %+v", c.file, v.Shim)
		}
		if v.Key == nil || v.Key.Ready != c.keyReady {
			t.Errorf("%s：Key = %+v", c.file, v.Key)
		}
		if v.Bridge == nil || v.Resources == nil || v.Resources.SlotsInUse != -1 || v.Resources.RSSLimitMB != 4096 {
			t.Errorf("%s：桥 / 资源 = %+v %+v", c.file, v.Bridge, v.Resources)
		}
		if v.RunID != "r1" {
			t.Errorf("%s：RunID = %q", c.file, v.RunID)
		}
	}
	// 视图里没有 Key 的值（垫片从不输出它；这里确认翻译也不会把环境变量里的东西带出来）。
	raw, _ := json.Marshal(deriveSDKStatus(okRun(readFixture(t, "status-keyenv.json")), testEnvDerive))
	if strings.Contains(string(raw), "crsr_") {
		t.Errorf("视图里不该出现 Key：%s", raw)
	}
	// 没有桥时 Key 的「没就绪」说明保留给界面。
	v := deriveSDKStatus(okRun(readFixture(t, "status-nobridge.json")), testEnvDerive)
	if v.Key.Source != "none" || v.Key.Problem == "" {
		t.Errorf("Key = %+v", v.Key)
	}
}

func TestDeriveSDKStatusBridgeStates(t *testing.T) {
	mutate := func(f func(b *bridgeinst.BridgeStatus)) string {
		b := installedBridge()
		f(&b)
		return shimEnvelope(t, b, nil)
	}
	cases := []struct {
		name   string
		out    string
		state  string
		reason string
	}{
		{"装好了、校验通过", mutate(func(b *bridgeinst.BridgeStatus) {}), SDKStateReady, ""},
		{"没有安装记录但清单有效：仍可用（记录缺失只是提示）", mutate(func(b *bridgeinst.BridgeStatus) { b.Integrity = "no_record" }), SDKStateReady, ""},
		{"没有安装记录、清单也无效", mutate(func(b *bridgeinst.BridgeStatus) { b.Integrity = "no_record"; b.ManifestOK = false }), SDKStateBridgeBroken, "manifest_bad"},
		{"没做校验（--quick）：不判坏", mutate(func(b *bridgeinst.BridgeStatus) { b.Integrity = "not_checked" }), SDKStateReady, ""},
		{"校验不符", mutate(func(b *bridgeinst.BridgeStatus) { b.Integrity = "mismatch" }), SDKStateBridgeBroken, "integrity_mismatch"},
		{"清单无效", mutate(func(b *bridgeinst.BridgeStatus) { b.ManifestOK = false }), SDKStateBridgeBroken, "manifest_bad"},
		{"没有执行权限", mutate(func(b *bridgeinst.BridgeStatus) { b.Executable = false }), SDKStateBridgeBroken, "not_executable"},
		{"文件不在", mutate(func(b *bridgeinst.BridgeStatus) { b.Found = false; b.Executable = false }), SDKStateBridgeBroken, "bridge_missing"},
		{"没有桥", mutate(func(b *bridgeinst.BridgeStatus) {
			*b = bridgeinst.BridgeStatus{Source: bridgeinst.SourceNone, Integrity: "not_installed", Installed: []bridgeinst.InstalledInfo{}}
		}), SDKStateNoBridge, ""},
		{"PATH 里找到的桥（不是垫片装的）可用", mutate(func(b *bridgeinst.BridgeStatus) {
			*b = bridgeinst.BridgeStatus{Found: true, Source: bridgeinst.SourcePath, Path: "/usr/local/bin/cursor-sdk-bridge", Executable: true, Size: 1 << 20, Integrity: "not_installed"}
		}), SDKStateReady, ""},
	}
	for _, c := range cases {
		v := deriveSDKStatus(okRun(c.out), testEnvDerive)
		if v.State != c.state || v.Reason != c.reason {
			t.Errorf("%s：state=%s reason=%s msg=%q，期望 %s/%s", c.name, v.State, v.Reason, v.Message, c.state, c.reason)
		}
	}
	// 已装版本清单与回退目标被完整翻译。
	v := deriveSDKStatus(okRun(shimEnvelope(t, installedBridge(), nil)), testEnvDerive)
	if v.State != SDKStateReady || !strings.Contains(v.Message, "1.0.0") || !strings.Contains(v.Message, "垫片安装的") {
		t.Fatalf("ready 的说明：%q", v.Message)
	}
	b := v.Bridge
	if b.Version != "1.0.0" || b.Current != "1.0.0" || b.Previous != "0.9.0" || len(b.Installed) != 2 || !b.Installed[0].Current || !b.Installed[1].Previous || b.Installed[1].Source != "fast" {
		t.Fatalf("桥 = %+v", b)
	}
	// 没有 Key 时给出提示，但状态仍是 ready（Key 就绪不是桥的问题，Hub 保管的 Key 不依赖主机）。
	noKey := shimEnvelope(t, installedBridge(), func(m map[string]any) {
		m["key"] = map[string]any{"ready": false, "source": "none", "problem": "没有 Cursor API Key"}
	})
	if v := deriveSDKStatus(okRun(noKey), testEnvDerive); v.State != SDKStateReady || !strings.Contains(v.Next, "Key") || v.Key.Ready {
		t.Fatalf("无 Key：%+v", v)
	}
	// 隐患原样带出（被净化与限长）。
	hz := shimEnvelope(t, installedBridge(), func(m map[string]any) {
		m["hazards"] = []bridgeinst.Hazard{{Code: "write_guard_unresolved_parent", Message: "对 /private/etc/ssl 没有访问权限"}}
	})
	if v := deriveSDKStatus(okRun(hz), testEnvDerive); len(v.Hazards) != 1 || v.Hazards[0].Code != "write_guard_unresolved_parent" {
		t.Fatalf("隐患 = %+v", v.Hazards)
	}
}

func TestDeriveSDKStatusShimVersionAndCapabilities(t *testing.T) {
	// 垫片比 Hub 自带的旧：提示可以更新，但只要有桥管理能力，桥的状态照常判断。
	older := shimEnvelope(t, installedBridge(), func(m map[string]any) {
		m["shim"].(map[string]any)["version"] = "0.3.0-p1"
	})
	v := deriveSDKStatus(okRun(older), testEnvDerive)
	if v.State != SDKStateReady || !v.Shim.UpdateAvailable {
		t.Fatalf("旧版垫片：%+v %+v", v, v.Shim)
	}
	// 垫片比 Hub 自带的新（Hub 还没升级）：不提示更新。
	newer := shimEnvelope(t, installedBridge(), func(m map[string]any) {
		m["shim"].(map[string]any)["version"] = "9.9.9"
	})
	if v := deriveSDKStatus(okRun(newer), testEnvDerive); v.Shim.UpdateAvailable {
		t.Fatalf("更新的垫片不该提示更新：%+v", v.Shim)
	}
	// 版本号读不懂：不猜，不提示。
	weird := shimEnvelope(t, installedBridge(), func(m map[string]any) {
		m["shim"].(map[string]any)["version"] = "nightly"
	})
	if v := deriveSDKStatus(okRun(weird), testEnvDerive); v.Shim.UpdateAvailable || v.State != SDKStateReady {
		t.Fatalf("读不懂的版本：%+v", v)
	}
	// 没有声明桥管理能力：当作旧垫片。
	nocap := shimEnvelope(t, installedBridge(), func(m map[string]any) { m["capabilities"] = []string{"something-else"} })
	if v := deriveSDKStatus(okRun(nocap), testEnvDerive); v.State != SDKStateShimOld || v.Reason != "no_bridge_capability" {
		t.Fatalf("没有能力：%+v", v)
	}
	// 缺 shim.version：当作读不懂。
	bad := shimEnvelope(t, installedBridge(), func(m map[string]any) { delete(m, "shim") })
	if v := deriveSDKStatus(okRun(bad), testEnvDerive); v.State != SDKStateError || v.Reason != "unparseable" {
		t.Fatalf("缺 shim：%+v", v)
	}
	// 没有分发包时，「下一步」不再叫人点按钮。
	noDist := deriveSDKStatus(okRun(nocap), sdkDeriveEnv{HubShimVersion: sdkshimver.Version})
	if strings.Contains(noDist.Next, "点「") || !strings.Contains(noDist.Next, "手动") {
		t.Fatalf("没有分发包时的下一步：%q", noDist.Next)
	}
}

func TestDeriveSDKStatusFromProbesAndRunFailures(t *testing.T) {
	cases := []struct {
		name   string
		o      sdkRunOutcome
		state  string
		reason string
		has    string
	}{
		{"没有垫片", okRun(`{"rm_probe":"no_shim"}`), SDKStateNoShim, "", "没有 SDK 垫片"},
		{"一期垫片（认不得 bridge）", okRun("{\"rm_probe\":\"status_failed\",\"exit\":2}\nrelaymesh-sdk-agent 0.2.0-p2（实验版）\n协议：sdk.v1\n"), SDKStateShimOld, "no_bridge_command", "0.2.0-p2"},
		{"垫片版本行读不出来", okRun("{\"rm_probe\":\"status_failed\",\"exit\":126}\n"), SDKStateError, "shim_failed", "126"},
		{"垫片版本行是乱码", okRun("{\"rm_probe\":\"status_failed\",\"exit\":1}\n垃圾 乱码\n"), SDKStateError, "shim_failed", "读不出"},
		{"垫片自己报错", okRun(`{"event":"error","action":"status","code":"local_io_error","message":"读状态目录失败"}`), SDKStateError, "local_io_error", "读状态目录失败"},
		{"垫片报了不认识的码", okRun(`{"event":"error","action":"status","code":"brand_new_code","message":"新问题"}`), SDKStateError, "brand_new_code", "brand_new_code"},
		{"输出是别的东西", okRun("Segmentation fault\n"), SDKStateError, "unparseable", "没能读懂"},
		{"输出为空且退出码非 0", sdkRunOutcome{State: model.RunFailed, ExitCode: intp(3)}, SDKStateError, "unparseable", "退出码 3"},
		{"等批准", sdkRunOutcome{RunID: "r", State: model.RunAwaitingApproval, Pending: true}, SDKStatePending, "awaiting_approval", "批准"},
		{"还在跑", sdkRunOutcome{RunID: "r", State: model.RunRunning, Pending: true}, SDKStatePending, "running", "进行"},
		{"被拒绝", sdkRunOutcome{State: model.RunDenied, Message: "被本机策略拒绝"}, SDKStateBlocked, model.RunDenied, "被拒绝"},
		{"批准超时", sdkRunOutcome{State: model.RunRejected}, SDKStateBlocked, model.RunRejected, "批准超时"},
		{"被取消", sdkRunOutcome{State: model.RunCancelled}, SDKStateError, model.RunCancelled, "取消"},
		{"结果丢了", sdkRunOutcome{State: model.RunLost}, SDKStateError, model.RunLost, "无法确认"},
		{"超时", sdkRunOutcome{State: model.RunTimedOut}, SDKStateError, model.RunTimedOut, "超时"},
		{"闸门：没开模型访问", sdkRunOutcome{Err: &termexec.Error{Code: termexec.CodeHostOff, Message: blockMessage(termexec.CodeHostOff)}}, SDKStateBlocked, termexec.CodeHostOff, "模型访问"},
		{"闸门：离线", sdkRunOutcome{Err: &termexec.Error{Code: termexec.CodeHostOffline, Message: blockMessage(termexec.CodeHostOffline)}}, SDKStateBlocked, termexec.CodeHostOffline, "不在线"},
		{"提交失败：内部错误", sdkRunOutcome{Err: &termexec.Error{Code: termexec.CodeInternal, Message: "无法记录这次运行"}}, SDKStateError, termexec.CodeInternal, "无法记录"},
	}
	for _, c := range cases {
		v := deriveSDKStatus(c.o, testEnvDerive)
		if v.State != c.state || v.Reason != c.reason || !strings.Contains(v.Message, c.has) {
			t.Errorf("%s：state=%s reason=%s msg=%q，期望 %s/%s 含 %q", c.name, v.State, v.Reason, v.Message, c.state, c.reason, c.has)
		}
		if v.Message == "" {
			t.Errorf("%s：说明为空", c.name)
		}
	}
	// 旧垫片的下一步指向「更新垫片」，并带上 Hub 自带的版本。
	v := deriveSDKStatus(okRun("{\"rm_probe\":\"status_failed\",\"exit\":2}\nrelaymesh-sdk-agent 0.2.0-p2（实验版）\n"), testEnvDerive)
	if v.Shim == nil || v.Shim.Version != "0.2.0-p2" || !v.Shim.UpdateAvailable || v.Shim.HubVersion != sdkshimver.Version || !strings.Contains(v.Next, "更新垫片") {
		t.Fatalf("旧垫片视图：%+v %q", v.Shim, v.Next)
	}
	// 被闸门挡住时给出可执行的下一步。
	for code, want := range map[string]string{
		termexec.CodeHostOff: "模型访问", termexec.CodePaused: "恢复", termexec.CodeHostOffline: "上线", termexec.CodeReadonly: "只读", termexec.CodeHostLegacy: "升级", termexec.CodeDisabled: "RELAYMESH_TERMINAL_EXEC",
	} {
		if n := blockedNext(code); !strings.Contains(n, want) {
			t.Errorf("%s 的下一步 %q 应含 %q", code, n, want)
		}
	}
}

// ---------- check / install / rollback ----------

func emit(t *testing.T, action string, result any) string {
	t.Helper()
	var buf bytes.Buffer
	bridgeinst.NewEmitter(&buf, true, nil).Done(action, result, "")
	return buf.String()
}

func emitFail(t *testing.T, action string, err error) string {
	t.Helper()
	var buf bytes.Buffer
	bridgeinst.NewEmitter(&buf, true, nil).Fail(action, err)
	return buf.String()
}

func TestDeriveSDKOpFromRealEmitterOutput(t *testing.T) {
	t.Run("check：有新版本", func(t *testing.T) {
		out := emit(t, "check", bridgeinst.CheckResult{
			Platform: "linux-amd64", Installed: "1.0.0", Latest: "1.5.5", UpdateAvailable: true, Verified: true,
			HashSources: []string{"builtin", "api"}, Via: "api", CheckedAt: "2026-12-08T10:00:00Z",
			Probe: []bridgeinst.ProbeResult{{Source: "github", OK: true, Millis: 120, Size: 65536}, {Source: "fast", OK: false, Message: "超时"}},
		})
		r := deriveSDKOp(sdkOpCheck, okRun(out))
		if !r.OK || r.Check == nil || !r.Check.UpdateAvailable || r.Check.Latest != "1.5.5" || !strings.Contains(r.Message, "有新版本 1.5.5") || !strings.Contains(r.Message, "当前 1.0.0") {
			t.Fatalf("%+v", r)
		}
		if len(r.Check.Probe) != 2 || !r.Check.Probe[0].OK || r.Check.Probe[0].LatencyMS != 120 || r.Check.Probe[1].Message != "超时" || r.Check.Via != "api" || len(r.Check.HashSources) != 2 {
			t.Fatalf("探测 = %+v", r.Check)
		}
	})
	t.Run("check：已是最新 / 还没装 / 不在内置清单", func(t *testing.T) {
		r := deriveSDKOp(sdkOpCheck, okRun(emit(t, "check", bridgeinst.CheckResult{Platform: "linux-amd64", Installed: "1.5.5", Latest: "1.5.5", Verified: true, HashSources: []string{"builtin"}})))
		if !r.OK || !strings.Contains(r.Message, "已经是最新版本 1.5.5") {
			t.Fatalf("%+v", r)
		}
		r = deriveSDKOp(sdkOpCheck, okRun(emit(t, "check", bridgeinst.CheckResult{Platform: "linux-amd64", Latest: "1.5.5", Verified: true, UpdateAvailable: true, HashSources: []string{"builtin"}})))
		if !r.OK || !strings.Contains(r.Message, "还没有安装") {
			t.Fatalf("%+v", r)
		}
		r = deriveSDKOp(sdkOpCheck, okRun(emit(t, "check", bridgeinst.CheckResult{Platform: "linux-amd64", Installed: "1.5.5", Latest: "1.5.5", HashSources: []string{}})))
		if !strings.Contains(r.Message, "内置的核对清单") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("install：成功", func(t *testing.T) {
		out := strings.Join([]string{
			`{"event":"phase","phase":"download","message":"下载"}`,
			`{"event":"progress","phase":"download","bytes":1048576,"total":2097152,"source":"github"}`,
			strings.TrimSpace(emit(t, "install", bridgeinst.InstallResult{
				Version: "1.5.5", Previous: "1.0.0", Source: "fast", HashSources: []string{"builtin", "api"}, Verified: true,
				ArchiveSHA256: "aa", ExeSHA256: "bb", ExeSize: 42 << 20, Downloaded: 30 << 20, ElapsedMS: 12345,
				SelfCheck: bridgeinst.SelfCheckResult{BridgeVersion: "1.5.5", Protocol: "bridge.v1", Millis: 321},
			})),
		}, "\n")
		r := deriveSDKOp(sdkOpInstall, okRun(out))
		i := r.Install
		if !r.OK || i == nil || i.Version != "1.5.5" || i.Previous != "1.0.0" || i.Source != "fast" || !i.Verified || i.DownloadedBytes != 30<<20 || i.ElapsedMS != 12345 || i.SelfCheck == nil || i.SelfCheck.StartMS != 321 {
			t.Fatalf("%+v %+v", r, i)
		}
		if !strings.Contains(r.Message, "1.5.5") || !strings.Contains(r.Message, "可以回退") {
			t.Fatalf("说明 = %q", r.Message)
		}
	})
	t.Run("rollback：成功", func(t *testing.T) {
		r := deriveSDKOp(sdkOpRollback, okRun(emit(t, "rollback", bridgeinst.RollbackResult{From: "1.5.5", To: "1.0.0", SelfCheck: bridgeinst.SelfCheckResult{BridgeVersion: "1.0.0"}})))
		if !r.OK || r.Rollback == nil || r.Rollback.To != "1.0.0" || r.Rollback.From != "1.5.5" || !strings.Contains(r.Message, "回退到桥 1.0.0") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("install：已经是最新不算失败", func(t *testing.T) {
		r := deriveSDKOp(sdkOpInstall, okRun(emitFail(t, "install", &bridgeinst.Error{Code: bridgeinst.CodeAlreadyLatest, Message: "已经是最新版本 1.5.5"})))
		if !r.OK || r.Code != "already_latest" || !strings.Contains(r.Message, "无需安装") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("结果与请求的操作对不上", func(t *testing.T) {
		r := deriveSDKOp(sdkOpInstall, okRun(emit(t, "rollback", bridgeinst.RollbackResult{To: "1.0.0"})))
		if r.OK || r.Code != "unparseable" {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("result 缺关键字段", func(t *testing.T) {
		for kind, out := range map[string]string{
			sdkOpCheck:    emit(t, "check", map[string]any{"platform": "x"}),
			sdkOpInstall:  emit(t, "install", map[string]any{"previous": "1"}),
			sdkOpRollback: emit(t, "rollback", map[string]any{"from": "1"}),
		} {
			if r := deriveSDKOp(kind, okRun(out)); r.OK || r.Code != "unparseable" {
				t.Errorf("%s：%+v", kind, r)
			}
		}
	})
}

// 垫片的每一个错误码都必须有人话与下一步：新增错误码却忘了写说明，这里会失败。
func TestEveryShimErrorCodeHasAGuide(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "sdkbridge", "bridgeinst", "events.go"))
	if err != nil {
		t.Fatal(err)
	}
	codes := regexp.MustCompile(`(?m)^\s+Code\w+\s+=\s+"([a-z_]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(codes) < 15 {
		t.Fatalf("只扫到 %d 个错误码，扫描规则可能失效了", len(codes))
	}
	for _, m := range codes {
		code := m[1]
		g, ok := sdkGuides[code]
		if !ok || g.Title == "" {
			t.Errorf("垫片错误码 %q 没有人话说明（sdkGuides）", code)
			continue
		}
		// 通过真实输出器走一遍，确认翻译落在这条说明上，并且保留垫片自带的原因。
		out := emitFail(t, "install", &bridgeinst.Error{Code: code, Message: "具体原因：xyz"})
		r := deriveSDKOp(sdkOpInstall, okRun(out))
		if r.Code != code || !strings.Contains(r.Message, g.Title) {
			t.Errorf("%s：%+v", code, r)
		}
		if code != "already_latest" && !strings.Contains(r.Message, "具体原因：xyz") {
			t.Errorf("%s：说明里丢了垫片自带的原因：%q", code, r.Message)
		}
		if code != "already_latest" && code != "cancelled" && g.Next == "" {
			t.Errorf("%s：没有下一步建议", code)
		}
	}
}

func TestDeriveSDKOpRunLevelFailures(t *testing.T) {
	cases := []struct {
		name string
		o    sdkRunOutcome
		code string
		has  string
	}{
		{"被闸门挡住", sdkRunOutcome{Err: &termexec.Error{Code: termexec.CodePaused, Message: blockMessage(termexec.CodePaused)}}, termexec.CodePaused, "暂停"},
		{"被拒绝", sdkRunOutcome{State: model.RunDenied}, "run_denied", "拒绝"},
		{"批准超时", sdkRunOutcome{State: model.RunRejected}, "run_denied", "拒绝"},
		{"被取消", sdkRunOutcome{State: model.RunCancelled}, "run_cancel", "取消"},
		{"丢了", sdkRunOutcome{State: model.RunLost}, "run_lost", "无法确认"},
		{"超时", sdkRunOutcome{State: model.RunTimedOut}, "run_timeout", "超时"},
		{"没有任何输出、退出 1", sdkRunOutcome{State: model.RunFailed, ExitCode: intp(1), Stderr: "boom: permission denied\n"}, "bad_shim_exit", "permission denied"},
		{"没有任何输出、退出 0", okRun(""), "unparseable", "没能读懂"},
		{"只有进度没有最后一行（被截断）", okRun(`{"event":"progress","bytes":1,"total":2}` + "\n"), "unparseable", "没能读懂"},
	}
	for _, c := range cases {
		r := deriveSDKOp(sdkOpInstall, c.o)
		if r.OK || r.Code != c.code || !strings.Contains(r.Message, c.has) {
			t.Errorf("%s：%+v", c.name, r)
		}
	}
}

func TestDeriveShimInstallUsesTheExitCode(t *testing.T) {
	if r := deriveSDKOp(sdkOpShimInstall, okRun("installed to ~/.local/bin\n")); !r.OK || !strings.Contains(r.Message, "垫片已安装") {
		t.Fatalf("成功：%+v", r)
	}
	r := deriveSDKOp(sdkOpShimInstall, sdkRunOutcome{State: model.RunFailed, ExitCode: intp(22), Stderr: "curl: (22) The requested URL returned error: 404\n"})
	if r.OK || r.Code != "shim_install_failed" || !strings.Contains(r.Message, "退出码 22") || !strings.Contains(r.Message, "404") || r.Next == "" {
		t.Fatalf("失败：%+v", r)
	}
	// 退出码缺失（信号结束）也算失败。
	if r := deriveSDKOp(sdkOpShimInstall, sdkRunOutcome{State: model.RunFailed}); r.OK {
		t.Fatalf("没有退出码不能算成功：%+v", r)
	}
}

func TestSDKFailureTextNeverInventsMeaning(t *testing.T) {
	g, msg := sdkFailureText("totally_new_code", "对方说了点什么")
	if !strings.Contains(g.Title, "totally_new_code") || !strings.Contains(msg, "对方说了点什么") || g.Next == "" {
		t.Fatalf("%+v %q", g, msg)
	}
	// 垫片消息与说明相同时不重复。
	g, msg = sdkFailureText("busy", sdkGuides["busy"].Title)
	if strings.Count(msg, sdkGuides["busy"].Title) != 1 {
		t.Fatalf("重复了：%q", msg)
	}
	_ = g
}
