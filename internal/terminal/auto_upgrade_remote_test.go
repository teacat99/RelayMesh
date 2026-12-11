package terminal

import (
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 管理员在 Web 上远程设置主机的自动升级模式（#362）的 Hub 一侧：
//   - 只向声明了 Meta.AutoUpgradeRemote 的在线、已启用 Agent 发一个只带模式的帧，等它的回执；
//   - 需要刚刚解锁；前提不成立（旧 Agent、不在线、未启用、模式不合规）一律不发帧；
//   - Agent 的拒绝原样说清楚；超时 / 回执对不上 / 同时第二个请求都不会被混淆；
//   - 每次结果都记审计（谁、哪台主机、什么模式、原模式、结果），总闸状态随结果返回。

var setIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// newRemoteFixture 造一台接受远程设置的主机：主人没有开启（off），Agent 声明了 Meta.AutoUpgradeRemote。
func newRemoteFixture(t *testing.T, mutate func(*termproto.Meta)) *autoUpgradeFixture {
	t.Helper()
	return newAutoUpgradeFixture(t, func(m *termproto.Meta) {
		m.AutoUpgrade = termproto.AutoUpgradeOff
		m.AutoUpgradeRemote = termproto.AutoUpgradeRemoteAllowed
		if mutate != nil {
			mutate(m)
		}
	})
}

func (f *autoUpgradeFixture) setModePath() string {
	return "/api/v1/terminal/hosts/" + f.agent.code + "/auto-upgrade"
}

// setMode 以管理员（登录加解锁）身份请求把主机的自动升级模式设为 mode。
func (f *autoUpgradeFixture) setMode(mode string) apiResult {
	return f.env.call("POST", f.setModePath(), map[string]any{"mode": mode}, f.env.admin()...)
}

func (f *autoUpgradeFixture) setFrames() []termproto.AutoUpgradeSet {
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	return append([]termproto.AutoUpgradeSet(nil), f.agent.autoSets...)
}

func autoSetBody(t *testing.T, res apiResult) map[string]any {
	t.Helper()
	m, _ := res.Body["auto_upgrade"].(map[string]any)
	if m == nil {
		t.Fatalf("响应里应有 auto_upgrade: %s", res.Raw)
	}
	return m
}

func TestAutoUpgradeSetSendsOnlyTheModeAndReturnsTheAgentsReceipt(t *testing.T) {
	f := newRemoteFixture(t, nil)
	for _, mode := range []string{termproto.AutoUpgradeNotify, termproto.AutoUpgradeSilent, termproto.AutoUpgradeOff} {
		before := len(f.setFrames())
		res := f.setMode(mode)
		if res.Status != http.StatusOK {
			t.Fatalf("设为 %s: %d %s", mode, res.Status, res.Raw)
		}
		body := autoSetBody(t, res)
		if body["mode"] != mode || body["gate"] != false {
			t.Fatalf("响应应带回 Agent 回执里的模式与总闸状态（默认关）: %v", body)
		}
		frames := f.setFrames()
		if len(frames) != before+1 || frames[len(frames)-1].Mode != mode || frames[len(frames)-1].T != termproto.TAutoUpgradeSet {
			t.Fatalf("应向 Agent 发出一个带 %s 的 auto_upgrade_set: %+v", mode, frames)
		}
		if !setIDRe.MatchString(frames[len(frames)-1].ID) {
			t.Fatalf("帧的标识应是 32 位十六进制随机数: %q", frames[len(frames)-1].ID)
		}
		f.agent.mu.Lock()
		raw := f.agent.autoSetRaw[len(f.agent.autoSetRaw)-1]
		f.agent.mu.Unlock()
		var generic map[string]any
		if err := json.Unmarshal([]byte(raw), &generic); err != nil {
			t.Fatal(err)
		}
		keys := make([]string, 0, len(generic))
		for k := range generic {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if strings.Join(keys, ",") != "id,mode,t" {
			t.Fatalf("帧里只能有 t / id / mode，别的（时间段、公钥、地址……）一概不在其中: %s", raw)
		}
	}

	// 总闸打开后，响应里如实带上。
	f.setSwitch(t, true)
	res := f.setMode(termproto.AutoUpgradeNotify)
	if res.Status != http.StatusOK || autoSetBody(t, res)["gate"] != true {
		t.Fatalf("总闸打开后响应里的 gate 应为 true: %d %s", res.Status, res.Raw)
	}

	// 每次都记审计：谁、哪台主机、请求的模式、原模式（握手声明的）与结果。
	logs := f.env.auditEvents(EvAutoUpgradeSet)
	if len(logs) != 4 {
		t.Fatalf("四次设置应写四条审计: %+v", logs)
	}
	last := logs[0] // 最新的在前
	if last.MachineCode != f.agent.code || last.Result != ResultOK || last.Actor == "" ||
		!strings.Contains(last.Detail, "mode=notify from=off result=ok effective=notify") {
		t.Fatalf("审计内容: %+v", last)
	}
	for _, l := range logs {
		if strings.Contains(l.Detail, "ticket") || strings.Contains(l.Detail, "key") {
			t.Fatalf("审计里不应出现任何票据或公钥: %q", l.Detail)
		}
	}
}

func TestAutoUpgradeSetNeedsTheUnlockToken(t *testing.T) {
	f := newRemoteFixture(t, nil)
	body := map[string]any{"mode": termproto.AutoUpgradeSilent}
	if res := f.env.call("POST", f.setModePath(), body); res.Status != http.StatusUnauthorized && res.Status != http.StatusForbidden {
		t.Fatalf("未登录不应能远程设置: %d %s", res.Status, res.Raw)
	}
	if res := f.env.call("POST", f.setModePath(), body, "Authorization", humanAuth(testUser)); res.Status == http.StatusOK {
		t.Fatal("只登录、没有解锁令牌时不应能远程设置（它会改变主机上自动升级的同意）")
	}
	if n := len(f.setFrames()); n != 0 {
		t.Fatalf("被拒绝的请求不应向 Agent 发出任何帧: %d", n)
	}
	if n := len(f.env.auditEvents(EvAutoUpgradeSet)); n != 0 {
		t.Fatalf("没有受理的请求不写这条审计: %d", n)
	}
}

func TestAutoUpgradeSetOnlyReachesAgentsThatDeclaredTheChannel(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*termproto.Meta)
	}{
		{"旧版本 Agent（不声明远程设置）", func(m *termproto.Meta) { m.AutoUpgradeRemote = "" }},
		{"声明了远程设置却没有声明自动升级（握手时被净化掉）", func(m *termproto.Meta) { m.AutoUpgrade = "" }},
		{"声明里是不认识的取值（握手时被净化掉）", func(m *termproto.Meta) { m.AutoUpgradeRemote = "yes" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRemoteFixture(t, tc.mutate)
			if v := hostViewOf(t, f.env, f.agent.code); v["auto_upgrade_remote"] == true {
				t.Fatalf("主机卡片不应提供远程设置: %v", v["auto_upgrade_remote"])
			}
			res := f.setMode(termproto.AutoUpgradeNotify)
			if res.Status != http.StatusConflict || res.Body["code"] != autoSetErrUnsupported {
				t.Fatalf("应 409 not_supported: %d %s", res.Status, res.Raw)
			}
			if n := len(f.setFrames()); n != 0 {
				t.Fatalf("没有声明能力的 Agent 不应收到任何帧: %d", n)
			}
		})
	}
}

func TestHostViewTellsWhetherTheAgentTakesRemoteSettings(t *testing.T) {
	f := newRemoteFixture(t, nil)
	if v := hostViewOf(t, f.env, f.agent.code); v["auto_upgrade_remote"] != true || v["auto_upgrade"] != termproto.AutoUpgradeOff {
		t.Fatalf("声明了能力的主机卡片应带 auto_upgrade_remote=true: %v", v)
	}
}

func TestAutoUpgradeSetValidatesTheRequest(t *testing.T) {
	f := newRemoteFixture(t, nil)
	for _, bad := range []string{"", "loud", "Silent", "on", "silent "} {
		res := f.setMode(bad)
		if res.Status != http.StatusBadRequest || res.Body["code"] != autoSetErrBadMode {
			t.Fatalf("模式 %q 应 400 bad_mode: %d %s", bad, res.Status, res.Raw)
		}
	}
	// 没有请求体、或类型不对：400，不发帧。
	if res := f.env.call("POST", f.setModePath(), nil, f.env.admin()...); res.Status != http.StatusBadRequest {
		t.Fatalf("没有请求体应 400: %d %s", res.Status, res.Raw)
	}
	if res := f.env.call("POST", f.setModePath(), map[string]any{"mode": 7}, f.env.admin()...); res.Status != http.StatusBadRequest {
		t.Fatalf("模式类型不对应 400: %d %s", res.Status, res.Raw)
	}
	// 不存在的主机（机器码格式合规）：404。
	stranger, err := termproto.RandomMachineCode()
	if err != nil {
		t.Fatal(err)
	}
	res := f.env.call("POST", "/api/v1/terminal/hosts/"+stranger+"/auto-upgrade", map[string]any{"mode": "notify"}, f.env.admin()...)
	if res.Status != http.StatusNotFound || res.Body["code"] != autoSetErrNotFound {
		t.Fatalf("不存在的主机应 404 host_not_found: %d %s", res.Status, res.Raw)
	}
	// 机器码格式不对：400。
	res = f.env.call("POST", "/api/v1/terminal/hosts/not-a-code/auto-upgrade", map[string]any{"mode": "notify"}, f.env.admin()...)
	if res.Status != http.StatusBadRequest {
		t.Fatalf("机器码格式不对应 400: %d %s", res.Status, res.Raw)
	}
	if n := len(f.setFrames()); n != 0 {
		t.Fatalf("请求不合规时不应发出任何帧: %d", n)
	}
}

func TestAutoUpgradeSetNeedsAnEnabledOnlineHost(t *testing.T) {
	// 已停用的主机：先于「在不在线」判断。
	f := newRemoteFixture(t, nil)
	if res := f.env.call("POST", "/api/v1/terminal/hosts/"+f.agent.code+"/disable", nil, f.env.admin()...); res.Status != http.StatusOK {
		t.Fatalf("前提：停用主机: %d %s", res.Status, res.Raw)
	}
	res := f.setMode(termproto.AutoUpgradeNotify)
	if res.Status != http.StatusConflict || res.Body["code"] != autoSetErrNotEnabled {
		t.Fatalf("已停用的主机应 409 host_not_enabled: %d %s", res.Status, res.Raw)
	}

	// 已启用但 Agent 不在线。
	g := newRemoteFixture(t, nil)
	g.agent.close()
	eventually(t, 3*time.Second, "主机显示为离线", func() bool { return hostViewOf(t, g.env, g.agent.code)["online"] != true })
	res = g.setMode(termproto.AutoUpgradeNotify)
	if res.Status != http.StatusConflict || res.Body["code"] != autoSetErrNotOnline {
		t.Fatalf("不在线的主机应 409 not_online: %d %s", res.Status, res.Raw)
	}
	if len(f.setFrames())+len(g.setFrames()) != 0 {
		t.Fatal("前提不成立时不应发出任何帧")
	}
}

func TestAutoUpgradeSetReportsTheAgentsRefusalAndFreesTheSlot(t *testing.T) {
	f := newRemoteFixture(t, nil)
	f.agent.mu.Lock()
	f.agent.autoSetHook = func(m termproto.AutoUpgradeSet) *termproto.AutoUpgradeSetResult {
		return &termproto.AutoUpgradeSetResult{
			T: termproto.TAutoUpgradeSetResult, ID: m.ID, OK: false, Mode: termproto.AutoUpgradeOff,
			Reason: termproto.AutoSetNoKeys, Detail: "这台主机没有可信的发布公钥，静默升级没有办法验证新版本，不能开启",
		}
	}
	f.agent.mu.Unlock()

	res := f.setMode(termproto.AutoUpgradeSilent)
	if res.Status != http.StatusConflict || res.Body["code"] != autoSetErrRefused ||
		res.Body["reason"] != termproto.AutoSetNoKeys || res.Body["mode"] != termproto.AutoUpgradeOff ||
		!strings.Contains(res.Body["error"].(string), "没有可信的发布公钥") {
		t.Fatalf("应 409 refused，并带上 Agent 的原因代码、现状模式与说明: %d %s", res.Status, res.Raw)
	}
	logs := f.env.auditEvents(EvAutoUpgradeSet)
	if len(logs) != 1 || logs[0].Result != ResultFail || !strings.Contains(logs[0].Detail, "mode=silent from=off result=refused reason=no_keys effective=off") {
		t.Fatalf("被拒绝也要记审计（结果为 fail）: %+v", logs)
	}

	// 被拒绝之后名额已释放：下一次（Agent 这回照办）正常完成。
	f.agent.mu.Lock()
	f.agent.autoSetHook = nil
	f.agent.mu.Unlock()
	if res := f.setMode(termproto.AutoUpgradeNotify); res.Status != http.StatusOK || autoSetBody(t, res)["mode"] != termproto.AutoUpgradeNotify {
		t.Fatalf("被拒绝之后应还能再设置: %d %s", res.Status, res.Raw)
	}
}

func TestAutoUpgradeSetTimesOutWithoutAReceiptAndIgnoresALateOne(t *testing.T) {
	// 改全局的等待期限：走 overrideGlobal（串行，不与并行用例重叠）。老写法在用例转入并行之前就改了全局、
	// 用例结束才还原，并行阶段里别的用例读到的是被改过的值，还与还原那一下撞车。
	overrideGlobal(t, &autoSetWait, 200*time.Millisecond)

	f := newRemoteFixture(t, nil)
	f.agent.mu.Lock()
	f.agent.autoSetHook = func(termproto.AutoUpgradeSet) *termproto.AutoUpgradeSetResult { return nil } // 卡死的 Agent：不回
	f.agent.mu.Unlock()

	res := f.setMode(termproto.AutoUpgradeSilent)
	if res.Status != http.StatusGatewayTimeout || res.Body["code"] != autoSetErrTimeout {
		t.Fatalf("没有回执应 504 timeout: %d %s", res.Status, res.Raw)
	}
	if logs := f.env.auditEvents(EvAutoUpgradeSet); len(logs) != 1 || logs[0].Result != ResultFail || !strings.Contains(logs[0].Detail, "result=timeout") {
		t.Fatalf("超时也要记审计: %+v", logs)
	}
	stale := f.setFrames()[0].ID

	// 迟到的回执（标识是上一次请求的）：没有人在等，丢弃；下一次请求不会被它混淆。
	f.agent.send(termproto.AutoUpgradeSetResult{T: termproto.TAutoUpgradeSetResult, ID: stale, OK: true, Mode: termproto.AutoUpgradeSilent})
	f.agent.mu.Lock()
	f.agent.autoSetHook = nil
	f.agent.mu.Unlock()
	res = f.setMode(termproto.AutoUpgradeNotify)
	if res.Status != http.StatusOK || autoSetBody(t, res)["mode"] != termproto.AutoUpgradeNotify {
		t.Fatalf("迟到的回执不应影响下一次请求: %d %s", res.Status, res.Raw)
	}
}

func TestAutoUpgradeSetIgnoresReceiptsThatDoNotMatch(t *testing.T) {
	f := newRemoteFixture(t, nil)
	// 没有请求在途时到达的回执：忽略。
	f.agent.send(termproto.AutoUpgradeSetResult{T: termproto.TAutoUpgradeSetResult, ID: strings.Repeat("a", 32), OK: true, Mode: termproto.AutoUpgradeSilent})

	// 请求在途时，先到一个标识对不上的回执，再到对的：只认对的。
	f.agent.mu.Lock()
	f.agent.autoSetHook = func(m termproto.AutoUpgradeSet) *termproto.AutoUpgradeSetResult {
		f.agent.send(termproto.AutoUpgradeSetResult{T: termproto.TAutoUpgradeSetResult, ID: strings.Repeat("f", 32), OK: true, Mode: termproto.AutoUpgradeSilent})
		return &termproto.AutoUpgradeSetResult{T: termproto.TAutoUpgradeSetResult, ID: m.ID, OK: true, Mode: m.Mode}
	}
	f.agent.mu.Unlock()
	res := f.setMode(termproto.AutoUpgradeNotify)
	if res.Status != http.StatusOK || autoSetBody(t, res)["mode"] != termproto.AutoUpgradeNotify {
		t.Fatalf("只应采纳标识对得上的回执（不能被陌生回执里的 silent 带偏）: %d %s", res.Status, res.Raw)
	}
}

// 「成功」却没有合规的模式的回执：整帧被净化丢弃，等同没有回执。要把等待期缩到 200 毫秒，所以单独成一个串行用例
// （从上面那个用例里拆出来：并行用例里不能再去改全局的等待期）。
func TestAutoUpgradeSetTreatsASuccessWithoutAValidModeAsNoReceipt(t *testing.T) {
	overrideGlobal(t, &autoSetWait, 200*time.Millisecond)
	f := newRemoteFixture(t, nil)
	f.agent.mu.Lock()
	f.agent.autoSetHook = func(m termproto.AutoUpgradeSet) *termproto.AutoUpgradeSetResult {
		return &termproto.AutoUpgradeSetResult{T: termproto.TAutoUpgradeSetResult, ID: m.ID, OK: true, Mode: "loud"}
	}
	f.agent.mu.Unlock()
	if res := f.setMode(termproto.AutoUpgradeSilent); res.Status != http.StatusGatewayTimeout {
		t.Fatalf("说不清模式的「成功」不能被当作成功: %d %s", res.Status, res.Raw)
	}
}

func TestAutoUpgradeSetAllowsOnlyOneInFlightPerHost(t *testing.T) {
	// 第一个请求要一直挂着，直到第二个请求被挡回、断言做完才放行：这一段在重负载下（-race、同时跑着一大堆包）
	// 曾经超过默认的 10 秒，第一个请求先 504 了。把等待期放宽到 60 秒（走 overrideGlobal：串行，不与并行用例互相影响）。
	overrideGlobal(t, &autoSetWait, 60*time.Second)
	f := newRemoteFixture(t, nil)
	release := make(chan struct{})
	f.agent.mu.Lock()
	f.agent.autoSetHook = func(m termproto.AutoUpgradeSet) *termproto.AutoUpgradeSetResult {
		<-release
		return &termproto.AutoUpgradeSetResult{T: termproto.TAutoUpgradeSetResult, ID: m.ID, OK: true, Mode: m.Mode}
	}
	f.agent.mu.Unlock()

	first := make(chan apiResult, 1)
	go func() { first <- f.setMode(termproto.AutoUpgradeNotify) }()
	eventually(t, 3*time.Second, "第一个请求的帧到达 Agent", func() bool { return len(f.setFrames()) == 1 })

	res := f.setMode(termproto.AutoUpgradeSilent)
	if res.Status != http.StatusConflict || res.Body["code"] != autoSetErrBusy {
		t.Fatalf("同一台主机上已有设置在途时应 409 busy: %d %s", res.Status, res.Raw)
	}
	if n := len(f.setFrames()); n != 1 {
		t.Fatalf("第二个请求不应发出帧: %d", n)
	}
	close(release)
	select {
	case res := <-first:
		if res.Status != http.StatusOK || autoSetBody(t, res)["mode"] != termproto.AutoUpgradeNotify {
			t.Fatalf("第一个请求应正常完成: %d %s", res.Status, res.Raw)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("第一个请求没有完成")
	}
	if res := f.setMode(termproto.AutoUpgradeOff); res.Status != http.StatusOK {
		t.Fatalf("完成之后名额应释放: %d %s", res.Status, res.Raw)
	}
}
