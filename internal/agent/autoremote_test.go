package agent

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// Hub 远程设置自动升级「模式」的 Agent 一侧（#362，用户 Q294 / Q299）：
//   - 只改模式，所有者在本机写下的时间段、空闲参数与钉住的公钥原样保留（即使当前模式是 notify 或 off）；
//   - 关闭（收紧）永远允许；打开 silent 要满足与本机 enable 一样的条件（设置没问题、至少一把可信公钥）；
//   - 读不懂的同意文件不替所有者猜；写入的同意带 source=hub；
//   - 只有同时提供自动升级与远程设置通道的 Agent 才在握手里声明 Meta.AutoUpgradeRemote。

var remoteNow = time.Date(2026, 12, 2, 10, 30, 0, 0, time.UTC)

// embeddedKeys 是测试里「编进程序的发布公钥」。
func embeddedKeys(seeds ...byte) []ed25519.PublicKey {
	var out []ed25519.PublicKey
	for _, s := range seeds {
		pub, _ := testKeyPair(s)
		out = append(out, pub)
	}
	return out
}

func writeRawConsent(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(AutoUpgradePath(dir), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readRawConsent(t *testing.T, dir string) (map[string]any, []byte) {
	t.Helper()
	data, err := os.ReadFile(AutoUpgradePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("同意文件不是合规的 JSON: %v\n%s", err, data)
	}
	return m, data
}

func wantRemoteErr(t *testing.T, err error, code string) {
	t.Helper()
	var re *RemoteAutoError
	if !errors.As(err, &re) || re.Code != code {
		t.Fatalf("应被拒绝且代码为 %q，得到 %v", code, err)
	}
	if strings.TrimSpace(re.Message) == "" {
		t.Fatal("拒绝时必须带一句给人看的说明")
	}
}

func TestRemoteAutoOffWithoutConsentWritesNothing(t *testing.T) {
	dir := t.TempDir()
	res, err := applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeOff, remoteNow, embeddedKeys(1))
	if err != nil || res.From != termproto.AutoUpgradeOff || res.To != termproto.AutoUpgradeOff {
		t.Fatalf("本来就是关的：应成功且前后都是 off，得到 %+v %v", res, err)
	}
	if _, err := os.Lstat(AutoUpgradePath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("没有同意文件时关闭不应凭空创建一个: %v", err)
	}
}

func TestRemoteAutoNotifyCreatesConsentMarkedAsFromTheHub(t *testing.T) {
	dir := t.TempDir()
	res, err := applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeNotify, remoteNow, embeddedKeys(1))
	if err != nil || res.From != termproto.AutoUpgradeOff || res.To != termproto.AutoUpgradeNotify {
		t.Fatalf("应成功地从 off 变为 notify，得到 %+v %v", res, err)
	}
	raw, _ := readRawConsent(t, dir)
	if raw["mode"] != "notify" || raw["source"] != AutoSourceHub || int64(raw["at"].(float64)) != remoteNow.Unix() {
		t.Fatalf("同意文件应记下模式、来源（hub）与写入时刻: %v", raw)
	}
	for _, k := range []string{"window", "trust_keys", "idle", "idle_minutes", "max_defer_days"} {
		if _, ok := raw[k]; ok {
			t.Fatalf("远程设置不应凭空写下 %s（这些只由所有者在本机决定）: %v", k, raw)
		}
	}
	if cfg, ok := ReadAutoUpgrade(dir); !ok || cfg.Mode != termproto.AutoUpgradeNotify || cfg.Source != AutoSourceHub {
		t.Fatalf("ReadAutoUpgrade = %+v %v", cfg, ok)
	}
	if got := AutoUpgradeMode(dir); got != termproto.AutoUpgradeNotify {
		t.Fatalf("握手声明的模式应是 notify: %q", got)
	}
}

func TestRemoteAutoSilentNeedsATrustedKeyAndPinnedKeysCount(t *testing.T) {
	// 没有编进程序的公钥、所有者也没钉：静默没有办法验证新版本，不能开（与本机 enable 的要求一致）；文件不会被创建。
	dir := t.TempDir()
	res, err := applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeSilent, remoteNow, nil)
	wantRemoteErr(t, err, termproto.AutoSetNoKeys)
	if res.To != termproto.AutoUpgradeOff {
		t.Fatalf("被拒绝时回执里的模式应是现状 off: %+v", res)
	}
	if _, serr := os.Lstat(AutoUpgradePath(dir)); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("被拒绝时不应留下文件: %v", serr)
	}

	// 编进程序的公钥够用。
	dir = t.TempDir()
	if res, err = applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeSilent, remoteNow, embeddedKeys(1)); err != nil || res.To != termproto.AutoUpgradeSilent {
		t.Fatalf("有编进程序的公钥时应能打开: %+v %v", res, err)
	}

	// 所有者钉住的公钥同样算数：休眠标记里的 trust_keys 在重新打开时被沿用。
	dir = t.TempDir()
	writeRawConsent(t, dir, fmt.Sprintf(`{"mode":"off","trust_keys":[%q],"source":"hub","at":1}`, pubText(7)))
	if res, err = applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeSilent, remoteNow, nil); err != nil || res.To != termproto.AutoUpgradeSilent {
		t.Fatalf("所有者钉住了公钥时应能打开: %+v %v", res, err)
	}
	if cfg, ok := ReadAutoUpgrade(dir); !ok || len(cfg.TrustKeys) != 1 || cfg.TrustKeys[0] != pubText(7) {
		t.Fatalf("钉住的公钥必须原样保留: %+v %v", cfg, ok)
	}
}

func TestRemoteAutoKeepsTheOwnersSettingsAcrossModeChanges(t *testing.T) {
	dir := t.TempDir()
	noIdle := false
	owner := AutoUpgradeConfig{
		Mode: termproto.AutoUpgradeSilent, Window: "03:00-05:00", TrustKeys: []string{pubText(7)},
		Idle: &noIdle, MaxDeferDays: 3,
	}
	if err := WriteAutoUpgrade(dir, owner); err != nil {
		t.Fatal(err)
	}
	_ = WriteAutoCheckNote(dir, AutoCheckNote{At: 1, Status: termproto.AutoOfferAvailable, Latest: "9.9.9"})
	keep := func(step string, cfg AutoUpgradeConfig) {
		t.Helper()
		if cfg.Window != "03:00-05:00" || len(cfg.TrustKeys) != 1 || cfg.TrustKeys[0] != pubText(7) ||
			cfg.Idle == nil || *cfg.Idle || cfg.MaxDeferDays != 3 {
			t.Fatalf("%s：所有者的时间段 / 公钥 / 空闲参数必须原样保留: %+v", step, cfg)
		}
	}

	// 静默 → 提示（收紧）：silent 专属的设置依然留在文件里。
	if res, err := applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeNotify, remoteNow, nil); err != nil || res.From != termproto.AutoUpgradeSilent || res.To != termproto.AutoUpgradeNotify {
		t.Fatalf("静默 → 提示: %+v %v", res, err)
	}
	cfg, ok := ReadAutoUpgrade(dir)
	if !ok || cfg.Mode != termproto.AutoUpgradeNotify || cfg.Source != AutoSourceHub {
		t.Fatalf("提示模式下的同意: %+v %v", cfg, ok)
	}
	keep("静默 → 提示", cfg)

	// 提示 → 关闭：休眠标记。它不算同意（旧版本程序读到它也一样），但所有者的设置还在。
	if res, err := applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeOff, remoteNow.Add(time.Minute), nil); err != nil || res.To != termproto.AutoUpgradeOff {
		t.Fatalf("提示 → 关闭: %+v %v", res, err)
	}
	if _, ok := ReadAutoUpgrade(dir); ok {
		t.Fatal("休眠标记不是同意：ReadAutoUpgrade 必须当作没有同意")
	}
	if got := AutoUpgradeMode(dir); got != termproto.AutoUpgradeOff {
		t.Fatalf("握手声明的模式应是 off: %q", got)
	}
	dormant, ok := ReadAutoUpgradeFile(dir)
	if !ok || dormant.Mode != termproto.AutoUpgradeOff || dormant.Source != AutoSourceHub || dormant.At != remoteNow.Add(time.Minute).Unix() {
		t.Fatalf("休眠标记应记下 off、来源与时刻: %+v %v", dormant, ok)
	}
	keep("提示 → 关闭", dormant)
	if _, ok := ReadAutoCheckNote(dir); ok {
		t.Fatal("关闭之后不应留着过时的检查结果")
	}

	// 关闭 → 静默：沿用所有者原来的设置。
	if res, err := applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeSilent, remoteNow.Add(2*time.Minute), nil); err != nil || res.To != termproto.AutoUpgradeSilent {
		t.Fatalf("关闭 → 静默: %+v %v", res, err)
	}
	cfg, ok = ReadAutoUpgrade(dir)
	if !ok || cfg.Mode != termproto.AutoUpgradeSilent {
		t.Fatalf("静默模式下的同意: %+v %v", cfg, ok)
	}
	keep("关闭 → 静默", cfg)
}

func TestRemoteAutoIsIdempotentAndLeavesTheFileAlone(t *testing.T) {
	dir := t.TempDir()
	if err := WriteAutoUpgrade(dir, AutoUpgradeConfig{Mode: termproto.AutoUpgradeNotify, At: 42}); err != nil {
		t.Fatal(err)
	}
	_, before := readRawConsent(t, dir)
	res, err := applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeNotify, remoteNow, nil)
	if err != nil || res.From != termproto.AutoUpgradeNotify || res.To != termproto.AutoUpgradeNotify {
		t.Fatalf("已经是 notify：应成功且不变，得到 %+v %v", res, err)
	}
	if _, after := readRawConsent(t, dir); string(after) != string(before) {
		t.Fatalf("已经是请求的模式时不应改动文件（来源仍是所有者）:\n%s\n%s", before, after)
	}

	// 关了又关：休眠标记也不重写（保留第一次关闭的时刻）。
	if _, err := applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeOff, remoteNow, nil); err != nil {
		t.Fatal(err)
	}
	_, first := readRawConsent(t, dir)
	if _, err := applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeOff, remoteNow.Add(time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	if _, second := readRawConsent(t, dir); string(second) != string(first) {
		t.Fatalf("重复关闭不应改写休眠标记:\n%s\n%s", first, second)
	}
}

func TestRemoteAutoRefusesToGuessAtAnUnreadableConsentFile(t *testing.T) {
	broken := map[string]func(t *testing.T, dir string){
		"不是 JSON": func(t *testing.T, dir string) { writeRawConsent(t, dir, "mode=notify") },
		"模式不认识":   func(t *testing.T, dir string) { writeRawConsent(t, dir, `{"mode":"loud"}`) },
		"没有模式":    func(t *testing.T, dir string) { writeRawConsent(t, dir, `{}`) },
		"过大": func(t *testing.T, dir string) {
			writeRawConsent(t, dir, `{"mode":"notify","pad":"`+strings.Repeat("x", maxAutoUpgradeFileBytes)+`"}`)
		},
		"不是普通文件（目录）": func(t *testing.T, dir string) { _ = os.Mkdir(AutoUpgradePath(dir), 0o700) },
	}
	for name, setup := range broken {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			setup(t, dir)
			snapshot := func() string {
				st, err := os.Lstat(AutoUpgradePath(dir))
				if err != nil {
					return "missing"
				}
				if st.IsDir() {
					return "dir"
				}
				data, _ := os.ReadFile(AutoUpgradePath(dir))
				return string(data)
			}
			before := snapshot()
			for _, mode := range []string{termproto.AutoUpgradeNotify, termproto.AutoUpgradeSilent} {
				res, err := applyRemoteAutoUpgrade(dir, mode, remoteNow, embeddedKeys(1))
				wantRemoteErr(t, err, termproto.AutoSetBrokenFile)
				if res.To != termproto.AutoUpgradeOff {
					t.Fatalf("读不懂的同意文件按没有同意处理，回执里的模式应是 off: %+v", res)
				}
			}
			// 关闭永远允许：它本来就是关的（读不懂按「没有同意」处理），文件也不去动它。
			if res, err := applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeOff, remoteNow, embeddedKeys(1)); err != nil || res.To != termproto.AutoUpgradeOff {
				t.Fatalf("读不懂的同意文件上关闭应成功: %+v %v", res, err)
			}
			if after := snapshot(); after != before {
				t.Fatalf("被拒绝（或本来就关着）时不应改动文件:\n%q\n%q", before, after)
			}
		})
	}
}

func TestRemoteAutoSilentRefusesBrokenSettingsButTighteningStillWorks(t *testing.T) {
	dir := t.TempDir()
	writeRawConsent(t, dir, `{"mode":"silent","window":"whenever"}`) // 时间段写法不对：静默不会进行
	// 收紧永远允许：从有问题的静默切到提示，坏掉的设置原样留着（等所有者处理）。
	if res, err := applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeNotify, remoteNow, embeddedKeys(1)); err != nil || res.From != termproto.AutoUpgradeSilent || res.To != termproto.AutoUpgradeNotify {
		t.Fatalf("有问题的静默 → 提示应成功: %+v %v", res, err)
	}
	raw, _ := readRawConsent(t, dir)
	if raw["mode"] != "notify" || raw["window"] != "whenever" {
		t.Fatalf("只改模式，坏掉的设置原样留着: %v", raw)
	}
	// 但不能在有问题的设置上重新打开静默。
	res, err := applyRemoteAutoUpgrade(dir, termproto.AutoUpgradeSilent, remoteNow, embeddedKeys(1))
	wantRemoteErr(t, err, termproto.AutoSetBrokenConfig)
	if res.To != termproto.AutoUpgradeNotify {
		t.Fatalf("被拒绝时回执里的模式应是现状 notify: %+v", res)
	}
	if after, _ := readRawConsent(t, dir); after["mode"] != "notify" {
		t.Fatalf("被拒绝时不应改动文件: %v", after)
	}
}

func TestRemoteAutoRejectsUnknownModesAndMissingDataDir(t *testing.T) {
	dir := t.TempDir()
	for _, mode := range []string{"", "loud", "Silent", "on"} {
		_, err := applyRemoteAutoUpgrade(dir, mode, remoteNow, embeddedKeys(1))
		wantRemoteErr(t, err, termproto.AutoSetBadMode)
	}
	_, err := applyRemoteAutoUpgrade("", termproto.AutoUpgradeNotify, remoteNow, embeddedKeys(1))
	wantRemoteErr(t, err, termproto.AutoSetNotSupported)
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("被拒绝的请求不应留下任何文件: %v", entries)
	}
}

// 休眠标记（mode 为 off）与旧版本程序的读法兼容：当作没有同意；所有者在本机 enable 会整份换掉它（来源清空），disable 会删掉它。
func TestDormantMarkerIsNotConsentAndTheOwnerCanReplaceOrRemoveIt(t *testing.T) {
	dir := t.TempDir()
	writeRawConsent(t, dir, `{"mode":"off","window":"03:00-05:00","source":"hub","at":5}`)
	if _, ok := ReadAutoUpgrade(dir); ok {
		t.Fatal("休眠标记不是同意")
	}
	if got := AutoUpgradeMode(dir); got != termproto.AutoUpgradeOff {
		t.Fatalf("模式应是 off: %q", got)
	}
	if err := WriteAutoUpgrade(dir, AutoUpgradeConfig{Mode: termproto.AutoUpgradeNotify}); err != nil {
		t.Fatal(err)
	}
	cfg, ok := ReadAutoUpgrade(dir)
	if !ok || cfg.Source != "" || cfg.Window != "" {
		t.Fatalf("所有者在本机 enable 应整份替换休眠标记（来源清空、旧设置不再沿用）: %+v %v", cfg, ok)
	}

	writeRawConsent(t, dir, `{"mode":"off","source":"hub","at":5}`)
	if err := RemoveAutoUpgrade(dir); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadAutoUpgradeFile(dir); ok {
		t.Fatal("disable 应连休眠标记一起删掉")
	}
}

// ---------- relay：帧路径 ----------

func setFrame(t *testing.T, id, mode string) []byte {
	t.Helper()
	b, err := termproto.Marshal(termproto.AutoUpgradeSet{T: termproto.TAutoUpgradeSet, ID: id, Mode: mode})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (g *relayRig) setResult() termproto.AutoUpgradeSetResult {
	g.t.Helper()
	typ, data := g.next()
	var res termproto.AutoUpgradeSetResult
	if typ != websocket.MessageText || json.Unmarshal(data, &res) != nil || res.T != termproto.TAutoUpgradeSetResult {
		g.t.Fatalf("不是 auto_upgrade_set_result: %s", data)
	}
	return res
}

const setID = "7f3a9c01d2e84b56a1c0f9e8d7b6a5c4"

func TestRelayAnswersAnAutoUpgradeSetFrame(t *testing.T) {
	g := newRelayRig(t, nil)
	var calls []string
	g.r.autoRemote = func(mode string) (RemoteAutoResult, error) {
		calls = append(calls, mode)
		return RemoteAutoResult{From: termproto.AutoUpgradeOff, To: mode}, nil
	}
	g.r.handleText(setFrame(t, setID, termproto.AutoUpgradeNotify))
	res := g.setResult()
	if !res.OK || res.ID != setID || res.Mode != termproto.AutoUpgradeNotify || res.Reason != "" {
		t.Fatalf("成功的回执应带请求的标识与生效的模式: %+v", res)
	}
	if len(calls) != 1 || calls[0] != termproto.AutoUpgradeNotify {
		t.Fatalf("应以帧里的模式调用一次: %v", calls)
	}
}

func TestRelayReportsWhyAnAutoUpgradeSetWasRefused(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantReason string
	}{
		{"本机拒绝（没有可信公钥）", &RemoteAutoError{Code: termproto.AutoSetNoKeys, Message: "没有可信的发布公钥"}, termproto.AutoSetNoKeys},
		{"被包装过的拒绝仍认得出代码", fmt.Errorf("外层: %w", &RemoteAutoError{Code: termproto.AutoSetBrokenFile, Message: "读不懂"}), termproto.AutoSetBrokenFile},
		{"别的错误按写入失败处理", errors.New("disk full"), termproto.AutoSetWriteFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newRelayRig(t, nil)
			g.r.autoRemote = func(string) (RemoteAutoResult, error) {
				return RemoteAutoResult{From: termproto.AutoUpgradeNotify, To: termproto.AutoUpgradeNotify}, tc.err
			}
			g.r.handleText(setFrame(t, setID, termproto.AutoUpgradeSilent))
			res := g.setResult()
			if res.OK || res.ID != setID || res.Reason != tc.wantReason || strings.TrimSpace(res.Detail) == "" {
				t.Fatalf("拒绝的回执应带标识、稳定代码与说明: %+v", res)
			}
			if res.Mode != termproto.AutoUpgradeNotify {
				t.Fatalf("拒绝时回执里的模式应是现状，界面才能说「仍是 …」: %+v", res)
			}
		})
	}
}

func TestRelayWithoutTheRemoteChannelRefusesAndNeverTouchesAnything(t *testing.T) {
	g := newRelayRig(t, nil) // autoRemote 为 nil：这个 Agent 没有声明能力
	g.r.handleText(setFrame(t, setID, termproto.AutoUpgradeSilent))
	res := g.setResult()
	if res.OK || res.Reason != termproto.AutoSetNotSupported || res.ID != setID {
		t.Fatalf("没有远程设置通道时应回 not_supported: %+v", res)
	}
}

func TestRelayIgnoresMalformedOrEarlyAutoUpgradeSetFrames(t *testing.T) {
	g := newRelayRig(t, nil)
	var calls atomic.Int32
	g.r.autoRemote = func(mode string) (RemoteAutoResult, error) {
		calls.Add(1)
		return RemoteAutoResult{From: termproto.AutoUpgradeOff, To: mode}, nil
	}
	for name, frame := range map[string][]byte{
		"标识格式不对":  setFrame(t, "x", termproto.AutoUpgradeNotify),
		"没有标识":    setFrame(t, "", termproto.AutoUpgradeNotify),
		"模式不认识":   setFrame(t, setID, "loud"),
		"没有模式":    setFrame(t, setID, ""),
		"模式大小写不对": setFrame(t, setID, "Silent"),
		"不是 JSON": []byte(`{"t":"auto_upgrade_set","id":`),
	} {
		g.r.handleText(frame)
		g.silent()
		if calls.Load() != 0 {
			t.Fatalf("%s：形状不对的帧不应触发设置", name)
		}
	}

	// 待启用的连接：Hub 在批准之前不会回答任何业务帧，设置帧同样一律忽略。
	g.r.enabled.Store(false)
	g.r.handleText(setFrame(t, setID, termproto.AutoUpgradeNotify))
	g.silent()
	if calls.Load() != 0 {
		t.Fatal("待启用的连接不应处理设置帧")
	}
}

// ---------- 握手：声明能力 ----------

func TestHelloAdvertisesTheRemoteChannelOnlyWithAutoUpgradeAndTheHook(t *testing.T) {
	mode := func(m string) func() string { return func() string { return m } }
	remote := func(string) (RemoteAutoResult, error) { return RemoteAutoResult{}, nil }
	cases := []struct {
		name      string
		upg       *SelfUpgrade
		temporary bool
		want      string
	}{
		{"没有升级能力", nil, false, ""},
		{"只有自动升级、没有远程设置通道（macOS / OpenWrt / Windows）", &SelfUpgrade{AutoMode: mode(termproto.AutoUpgradeOff)}, false, ""},
		{"自动升级加远程设置通道（Linux + systemd）", &SelfUpgrade{AutoMode: mode(termproto.AutoUpgradeOff), AutoRemote: remote}, false, termproto.AutoUpgradeRemoteAllowed},
		{"远程设置通道不依赖当前模式", &SelfUpgrade{AutoMode: mode(termproto.AutoUpgradeSilent), AutoRemote: remote}, false, termproto.AutoUpgradeRemoteAllowed},
		{"只有远程设置通道、没有自动升级：不声明（没有可设置的东西）", &SelfUpgrade{AutoRemote: remote}, false, ""},
		{"临时身份即使提供了也不声明", &SelfUpgrade{AutoMode: mode(termproto.AutoUpgradeOff), AutoRemote: remote}, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu  sync.Mutex
				got termproto.Hello
			)
			target := stubHub(t, func(ctx context.Context, ws *websocket.Conn, _ *http.Request) {
				ch, _ := challenge(t, termproto.ProtocolVersion)
				sendJSON(t, ctx, ws, ch)
				_, data, err := ws.Read(ctx)
				if err != nil {
					return
				}
				var hello termproto.Hello
				if json.Unmarshal(data, &hello) != nil {
					return
				}
				mu.Lock()
				got = hello
				mu.Unlock()
				pub, _ := termproto.DecodeKey(hello.Pub, 32)
				sendJSON(t, ctx, ws, termproto.Welcome{T: termproto.TWelcome, Status: termproto.WelcomePending, MachineCode: termproto.MachineCode(pub)})
				_ = ws.Close(websocket.StatusCode(termproto.CloseUnknownMachine), "bye")
			})
			a := newAgentFor(t, target, func(o *Options) {
				o.SelfUpgrade = tc.upg
				if !tc.temporary {
					o.Identity = persistentIdentity(t)
				}
			})
			connectWith(t, a)
			mu.Lock()
			defer mu.Unlock()
			if got.Meta.AutoUpgradeRemote != tc.want {
				t.Fatalf("hello.meta.auto_upgrade_remote = %q，期望 %q", got.Meta.AutoUpgradeRemote, tc.want)
			}
		})
	}
}

// ---------- 端到端：Hub 发帧 → 写同意文件 → 回执 → Agent 自己重新握手 ----------

func TestAgentAppliesAHubSetAndReconnectsWithTheNewMode(t *testing.T) {
	old := upgradeGateInterval
	upgradeGateInterval = 20 * time.Millisecond
	t.Cleanup(func() { upgradeGateInterval = old })

	dir := t.TempDir()
	h := newUpgradeHarness(t, []byte("payload"), func(c *SelfUpgrade) {
		c.AutoMode = func() string { return AutoUpgradeMode(dir) }
		c.AutoRemote = func(mode string) (RemoteAutoResult, error) {
			return ApplyRemoteAutoUpgrade(dir, mode, time.Now())
		}
	})
	h.allowed.Store(false)

	hellos := make(chan termproto.Hello, 8)
	results := make(chan termproto.AutoUpgradeSetResult, 4)
	var conns atomic.Int32
	h.helloCapturingHub(t, func(hello termproto.Hello) { hellos <- hello }, func(ctx context.Context, ws *websocket.Conn) {
		// 第一条连接上请求「提示」，第二条连接上请求「关闭」；之后的连接只读。
		switch conns.Add(1) {
		case 1:
			sendJSON(t, ctx, ws, termproto.AutoUpgradeSet{T: termproto.TAutoUpgradeSet, ID: setID, Mode: termproto.AutoUpgradeNotify})
		case 2:
			sendJSON(t, ctx, ws, termproto.AutoUpgradeSet{T: termproto.TAutoUpgradeSet, ID: "0123456789abcdef0123456789abcdef", Mode: termproto.AutoUpgradeOff})
		}
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var res termproto.AutoUpgradeSetResult
			if json.Unmarshal(data, &res) == nil && res.T == termproto.TAutoUpgradeSetResult {
				results <- res
			}
		}
	})

	a := newAgentFor(t, h.target, func(o *Options) {
		o.Identity = persistentIdentity(t)
		o.Version = "1.0.0"
		o.SelfUpgrade = h.cfg
		o.MinBackoff = 10 * time.Millisecond
		o.MaxBackoff = 20 * time.Millisecond
		o.SlowRetry = time.Minute
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("Run 未在 ctx 取消后及时返回")
		}
	}()

	waitHello := func() termproto.Hello {
		t.Helper()
		select {
		case hello := <-hellos:
			return hello
		case <-time.After(10 * time.Second):
			t.Fatal("没有等到 Agent 的 hello")
			return termproto.Hello{}
		}
	}
	waitResult := func() termproto.AutoUpgradeSetResult {
		t.Helper()
		select {
		case res := <-results:
			return res
		case <-time.After(10 * time.Second):
			t.Fatal("没有等到 auto_upgrade_set_result")
			return termproto.AutoUpgradeSetResult{}
		}
	}

	first := waitHello()
	if first.Meta.AutoUpgrade != termproto.AutoUpgradeOff || first.Meta.AutoUpgradeRemote != termproto.AutoUpgradeRemoteAllowed {
		t.Fatalf("起初应声明 off 且接受远程设置: auto=%q remote=%q", first.Meta.AutoUpgrade, first.Meta.AutoUpgradeRemote)
	}
	if res := waitResult(); !res.OK || res.ID != setID || res.Mode != termproto.AutoUpgradeNotify {
		t.Fatalf("第一次设置（notify）的回执: %+v", res)
	}
	if cfg, ok := ReadAutoUpgrade(dir); !ok || cfg.Mode != termproto.AutoUpgradeNotify || cfg.Source != AutoSourceHub {
		t.Fatalf("同意文件应记下 notify 与来源 hub: %+v %v", cfg, ok)
	}
	// 不必重启服务：Agent 发现模式变了，自己重新握手，Hub 随即看到新的模式。
	second := waitHello()
	if second.Meta.AutoUpgrade != termproto.AutoUpgradeNotify || second.Meta.AutoUpgradeRemote != termproto.AutoUpgradeRemoteAllowed {
		t.Fatalf("设置后 Agent 应重新握手并声明 notify: auto=%q remote=%q", second.Meta.AutoUpgrade, second.Meta.AutoUpgradeRemote)
	}
	if res := waitResult(); !res.OK || res.Mode != termproto.AutoUpgradeOff {
		t.Fatalf("第二次设置（off）的回执: %+v", res)
	}
	if _, ok := ReadAutoUpgrade(dir); ok {
		t.Fatal("远程关闭之后不应还有同意")
	}
	if third := waitHello(); third.Meta.AutoUpgrade != termproto.AutoUpgradeOff {
		t.Fatalf("远程关闭后 Agent 应重新握手并声明 off: %q", third.Meta.AutoUpgrade)
	}
	if _, err := os.Lstat(filepath.Join(dir, "auto-upgrade.json")); err != nil {
		t.Fatalf("远程关闭留下的是休眠标记（保留所有者的设置），而不是删掉文件: %v", err)
	}
}
