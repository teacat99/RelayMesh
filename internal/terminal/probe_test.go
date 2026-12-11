package terminal

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 探测握手（#336）：升级器在替换程序之前，用新程序向 Hub 预演一次握手。
// 这组测试锁住三件事：① 探测与真握手用同一套身份与主机状态判断；② 探测绝不改变任何状态（尤其不顶掉还在线的旧进程）；
// ③ Hub 只在挑战里声明了能力时探测方才会发 probe（旧 Hub 的降级路径在 agent 包里测）。

// probeResult 是一次探测握手的结果：要么拿到 probe_ok（并随后被正常关闭），要么被以某个关闭码拒绝。
type probeResult struct {
	chal termproto.Challenge
	ok   *termproto.ProbeOK
	code websocket.StatusCode // 被拒时的关闭码；通过时是 probe_ok 之后那次关闭的状态码
	raw  string               // 收到的非预期帧（调试用）
}

// probe 以探测握手拨号：读挑战 → 发带 probe:true 的 hello → 读应答。mutate 可在发出前改动 hello（制造签名 / 版本错误）。
func (e *testEnv) probe(priv ed25519.PrivateKey, meta termproto.Meta, mutate func(*termproto.Hello)) probeResult {
	e.t.Helper()
	a, _, err := e.dialAgent(priv, meta, nil)
	if err != nil {
		e.t.Fatalf("拨号失败: %v", err)
	}
	defer a.close()
	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
	defer cancel()

	_, data, err := a.ws.Read(ctx)
	if err != nil {
		e.t.Fatalf("读挑战失败: %v", err)
	}
	var res probeResult
	if err := json.Unmarshal(data, &res.chal); err != nil || res.chal.T != termproto.TChallenge {
		e.t.Fatalf("期望 challenge，得到 %s", data)
	}
	nonce, err := termproto.DecodeKey(res.chal.Nonce, 32)
	if err != nil {
		e.t.Fatal(err)
	}
	hello := termproto.Hello{
		T: termproto.THello, V: termproto.ProtocolVersion,
		Pub:   termproto.EncodeKey(a.pub),
		Sig:   termproto.EncodeKey(termproto.SignChallenge(a.priv, nonce)),
		Meta:  meta,
		Probe: true,
	}
	if mutate != nil {
		mutate(&hello)
	}
	b, _ := json.Marshal(hello)
	if err := a.ws.Write(ctx, websocket.MessageText, b); err != nil {
		e.t.Fatalf("发 hello 失败: %v", err)
	}

	_, data, err = a.ws.Read(ctx)
	if err != nil {
		res.code = websocket.CloseStatus(err)
		return res
	}
	var ok termproto.ProbeOK
	if json.Unmarshal(data, &ok) != nil || ok.T != termproto.TProbeOK {
		res.raw = string(data)
		return res
	}
	res.ok = &ok
	// 应答之后 Hub 要干净地结束这条连接：既不能留着它，也不能把它当成 Agent 继续读帧。
	_, _, err = a.ws.Read(ctx)
	res.code = websocket.CloseStatus(err)
	return res
}

func (e *testEnv) onlineCount() int {
	e.hub.mu.RLock()
	defer e.hub.mu.RUnlock()
	return len(e.hub.agents)
}

// 探测一台已启用且正在线的主机：回 probe_ok(enabled)，在线的旧连接毫发无损，主机记录与升级窗口都不被触动。
func TestProbeOnEnabledHostDoesNotDisturbTheOnlineAgent(t *testing.T) {
	dir, _, _ := newDistDir(t)
	writeDistVersion(t, dir, "v1.7.0")
	e := newTestEnv(t, withAgentDist(dir))
	m := testMeta("probe-box")
	m.Ver = "v1.6.0"
	a := e.enrollAgent(m, "探测对象")
	e.call("DELETE", "/api/v1/terminal/discovery", nil, e.admin()...)
	res := e.call("POST", "/api/v1/terminal/hosts/"+a.code+"/upgrade-window", nil, e.admin()...)
	ticket, _ := res.Body["upgrade_window"].(map[string]any)["ticket"].(string)
	if ticket == "" {
		t.Fatalf("没开成升级窗口: %s", res.Raw)
	}
	online := e.hub.onlineAgent(a.code)
	if online == nil {
		t.Fatal("旧 Agent 应已在线")
	}
	before, err := e.store.GetTerminalHost(t.Context(), a.code)
	if err != nil || before == nil {
		t.Fatalf("读主机记录失败: %v", err)
	}

	// 新程序带着新版本来探测。
	nm := m
	nm.Ver = "v1.7.0"
	r := e.probe(a.priv, nm, nil)
	if !r.chal.Has(termproto.CapProbe) {
		t.Fatalf("Hub 的挑战里应声明认识探测握手: %+v", r.chal)
	}
	if r.ok == nil || r.ok.Status != termproto.WelcomeEnabled || r.ok.MachineCode != a.code {
		t.Fatalf("已启用主机应得到 probe_ok(enabled): %+v 关闭码 %d 帧 %q", r.ok, r.code, r.raw)
	}
	if r.code != websocket.StatusNormalClosure {
		t.Fatalf("应答之后应被正常关闭，实际 %d", r.code)
	}

	// 1) 旧连接没被顶掉：既没收到关闭帧，登记的也还是它。
	time.Sleep(200 * time.Millisecond)
	select {
	case <-a.done:
		t.Fatalf("探测把在线的旧 Agent 顶下线了（关闭码 %d）", a.waitClosed(time.Second))
	default:
	}
	if got := e.hub.onlineAgent(a.code); got != online {
		t.Fatal("在线登记被替换了：探测不应登记任何连接")
	}
	if n := e.onlineCount(); n != 1 {
		t.Fatalf("在线连接数应仍为 1，实际 %d", n)
	}

	// 2) 主机记录没被刷新：版本、最后在线时间都还是探测之前的样子。
	after, err := e.store.GetTerminalHost(t.Context(), a.code)
	if err != nil || after == nil {
		t.Fatalf("读主机记录失败: %v", err)
	}
	if after.AgentVersion != before.AgentVersion || after.AgentVersion != "v1.6.0" {
		t.Fatalf("探测不得把新版本写进主机记录: 前 %q 后 %q", before.AgentVersion, after.AgentVersion)
	}
	if (before.LastSeenAt == nil) != (after.LastSeenAt == nil) || (before.LastSeenAt != nil && !before.LastSeenAt.Equal(*after.LastSeenAt)) {
		t.Fatalf("探测不得刷新最后在线时间: 前 %v 后 %v", before.LastSeenAt, after.LastSeenAt)
	}

	// 3) 升级窗口没被当成「主机已带着新版本回来」而提前关闭——否则 Web 上的升级会在替换之前就被宣布完成。
	if upgradeWindowOf(t, e, a.code) == nil {
		t.Fatal("探测不得关闭升级窗口（升级还没发生）")
	}
	if st, _, _ := e.callRaw("GET", "/i/"+ticket+"/install.sh"); st != http.StatusOK {
		t.Fatalf("升级票据应仍有效: %d", st)
	}

	// 对照：同一身份的**真握手**带着新版本回来，会顶掉旧连接并关闭升级窗口——说明上面的断言是有区分力的。
	e.connectEnabled(a.priv, nm)
	if code := a.waitClosed(3 * time.Second); code != termproto.CloseSuperseded {
		t.Fatalf("对照：真握手应顶掉旧连接: %d", code)
	}
	eventually(t, 2*time.Second, "对照：真握手后升级窗口关闭", func() bool { return upgradeWindowOf(t, e, a.code) == nil })
}

// 探测一台离线的已启用主机：回 probe_ok，但不登记它上线。
func TestProbeOnOfflineEnabledHostDoesNotBringItOnline(t *testing.T) {
	e := newTestEnv(t)
	a := e.enrollAgent(testMeta("probe-offline"), "")
	a.close()
	eventually(t, 2*time.Second, "旧 Agent 离线", func() bool { return e.hub.onlineAgent(a.code) == nil })

	r := e.probe(a.priv, testMeta("probe-offline"), nil)
	if r.ok == nil || r.ok.Status != termproto.WelcomeEnabled {
		t.Fatalf("离线的已启用主机也应得到 probe_ok(enabled): %+v 关闭码 %d", r.ok, r.code)
	}
	time.Sleep(150 * time.Millisecond)
	if e.hub.onlineAgent(a.code) != nil {
		t.Fatal("探测不得让主机显示为在线")
	}
}

// 未知机器且发现窗口关闭：与真握手一样以 4405 拒绝。
func TestProbeFromUnknownMachineIsRejectedLikeARealHandshake(t *testing.T) {
	e := newTestEnv(t)
	_, priv := newFakeIdentity(t)
	r := e.probe(priv, testMeta("stranger"), nil)
	if r.ok != nil || r.code != termproto.CloseUnknownMachine {
		t.Fatalf("未知机器应以 4405 被拒: ok=%+v 关闭码 %d", r.ok, r.code)
	}
	if len(e.hub.pending.snapshot()) != 0 {
		t.Fatal("被拒的探测不得留下待启用条目")
	}
}

// 发现窗口里的未知机器：探测回 probe_ok(pending)，但**不**进待启用列表（探测不改状态）。
func TestProbeDuringDiscoveryAnswersPendingWithoutEnrolling(t *testing.T) {
	e := newTestEnv(t)
	e.openDiscovery(e.admin())
	_, priv := newFakeIdentity(t)
	r := e.probe(priv, testMeta("newcomer"), nil)
	if r.ok == nil || r.ok.Status != termproto.WelcomePending {
		t.Fatalf("发现窗口内的未知机器应得到 probe_ok(pending): %+v 关闭码 %d", r.ok, r.code)
	}
	time.Sleep(150 * time.Millisecond)
	if n := len(e.hub.pending.snapshot()); n != 0 {
		t.Fatalf("探测不得把主机加进待启用列表，实际 %d 条", n)
	}
	if recs, _ := e.store.ListTerminalHosts(t.Context()); len(recs) != 0 {
		t.Fatalf("探测不得写入主机记录: %d", len(recs))
	}
}

// 被停用的主机：探测以 4409 被拒，原因与真握手相同。
func TestProbeOnDisabledHostIsRejected(t *testing.T) {
	e := newTestEnv(t)
	a := e.enrollAgent(testMeta("probe-disabled"), "")
	if res := e.call("POST", "/api/v1/terminal/hosts/"+a.code+"/disable", nil, e.admin()...); res.Status != 200 {
		t.Fatalf("停用失败: %d %s", res.Status, res.Raw)
	}
	if code := a.waitClosed(3 * time.Second); code != termproto.CloseDisabled {
		t.Fatalf("停用应断开旧连接: %d", code)
	}
	r := e.probe(a.priv, testMeta("probe-disabled"), nil)
	if r.ok != nil || r.code != termproto.CloseDisabled {
		t.Fatalf("被停用的主机应以 4409 被拒: ok=%+v 关闭码 %d", r.ok, r.code)
	}
}

// 签名不对、协议版本不对：和真握手一样以 4401 拒绝——探测不是绕过验证的捷径。
func TestProbeWithBadSignatureOrVersionIsRejected(t *testing.T) {
	e := newTestEnv(t)
	a := e.enrollAgent(testMeta("probe-bad"), "")
	cases := map[string]func(*termproto.Hello){
		"签名是别人的": func(h *termproto.Hello) {
			_, other := newFakeIdentity(t)
			nonce := make([]byte, 32)
			h.Sig = termproto.EncodeKey(termproto.SignChallenge(other, nonce))
		},
		"协议版本不符": func(h *termproto.Hello) { h.V = termproto.ProtocolVersion + 1 },
		"公钥是别人的": func(h *termproto.Hello) {
			pub, _ := newFakeIdentity(t)
			h.Pub = termproto.EncodeKey(pub)
		},
	}
	for name, mutate := range cases {
		r := e.probe(a.priv, testMeta("probe-bad"), mutate)
		if r.ok != nil || r.code != termproto.CloseInvalidHandshake {
			t.Fatalf("%s：应以 4401 被拒: ok=%+v 关闭码 %d", name, r.ok, r.code)
		}
	}
	// 被拒的探测同样不影响在线的旧连接。
	time.Sleep(150 * time.Millisecond)
	select {
	case <-a.done:
		t.Fatal("被拒的探测也不应影响在线的旧 Agent")
	default:
	}
}

// 机器码对应了另一把公钥（数据损坏 / 恶意构造）：探测与真握手一样被拒，并记一条握手失败审计。
func TestProbeWithMismatchedKeyForKnownMachineIsRejected(t *testing.T) {
	e := newTestEnv(t)
	a := e.enrollAgent(testMeta("probe-key"), "")
	rec, err := e.store.GetTerminalHost(t.Context(), a.code)
	if err != nil || rec == nil {
		t.Fatalf("读主机记录失败: %v", err)
	}
	// 篡改库里的公钥，让「机器码 → 公钥」对不上（真实环境里只可能是数据损坏）。
	other, _ := newFakeIdentity(t)
	rec.PublicKey = termproto.EncodeKey(other)
	if err := e.store.DB().Save(rec).Error; err != nil {
		t.Fatalf("改库失败: %v", err)
	}
	r := e.probe(a.priv, testMeta("probe-key"), nil)
	if r.ok != nil || r.code != termproto.CloseDisabled {
		t.Fatalf("公钥与库里不一致应以 4409 被拒: ok=%+v 关闭码 %d", r.ok, r.code)
	}
	logs, err := e.store.ListTerminalAudit(t.Context(), 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range logs {
		if l.Event == EvAgentHandshakeBad && l.MachineCode == a.code && l.Detail == "public key mismatch" {
			found = true
		}
	}
	if !found {
		t.Fatal("探测遇到公钥不一致时应记一条握手失败审计")
	}
}

// 每台机器每分钟最多 probeRatePerMinute 次；到下一分钟恢复。限流不影响别的机器。
func TestProbeIsRateLimitedPerMachine(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	a := e.enrollAgent(testMeta("probe-rate"), "")
	b := e.enrollAgent(testMeta("probe-rate-2"), "")

	for i := 0; i < probeRatePerMinute; i++ {
		if r := e.probe(a.priv, testMeta("probe-rate"), nil); r.ok == nil {
			t.Fatalf("第 %d 次应通过: 关闭码 %d", i+1, r.code)
		}
	}
	if r := e.probe(a.priv, testMeta("probe-rate"), nil); r.ok != nil || r.code != termproto.CloseRateLimited {
		t.Fatalf("超过上限应以 4429 被拒: ok=%+v 关闭码 %d", r.ok, r.code)
	}
	if r := e.probe(b.priv, testMeta("probe-rate-2"), nil); r.ok == nil {
		t.Fatalf("别的机器不受影响: 关闭码 %d", r.code)
	}
	e.clock.Advance(61 * time.Second)
	if r := e.probe(a.priv, testMeta("probe-rate"), nil); r.ok == nil {
		t.Fatalf("过了一分钟应恢复: 关闭码 %d", r.code)
	}
}

// 限流只管探测：被限流的机器，真握手照常上线（升级之后的重连不能被探测的配额误伤）。
func TestProbeRateLimitDoesNotAffectRealHandshakes(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	a := e.enrollAgent(testMeta("probe-real"), "")
	for i := 0; i <= probeRatePerMinute; i++ {
		e.probe(a.priv, testMeta("probe-real"), nil)
	}
	b := e.connectEnabled(a.priv, testMeta("probe-real"))
	if code := a.waitClosed(3 * time.Second); code != termproto.CloseSuperseded {
		t.Fatalf("真握手应照常顶掉旧连接: %d", code)
	}
	eventually(t, 2*time.Second, "新连接在线", func() bool { return e.hub.onlineAgent(b.code) != nil })
}
