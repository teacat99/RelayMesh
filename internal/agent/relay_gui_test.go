package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/teacat99/RelayMesh/v2/internal/agent/guiwake"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// GUI 唤醒在 relay 这一层的关卡与帧路径：形状校验 → 本机一票否决 → 有没有执行器 → 并发约束 → 执行器（同意文件与界面检查）。
// 执行器自己的行为（真 Chrome + 假页面）由 internal/agent/guiwake 的测试覆盖；这里用一个只会回「没有页面」的假调试端点，
// 就足以证明请求确实走完了整条路：读同意文件 → 连端点 → 应答帧回到 Hub。

// fakeCursor 是一个只回「有浏览器、没有任何页面」的调试端点：/json/version 与 /json/list。
type fakeCursor struct {
	URL   string // http://127.0.0.1:<端口>
	hits  atomic.Int32
	delay time.Duration
}

func newFakeCursor(t *testing.T, delay time.Duration) *fakeCursor {
	t.Helper()
	c := &fakeCursor{delay: delay}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.hits.Add(1)
		if c.delay > 0 {
			select {
			case <-time.After(c.delay):
			case <-r.Context().Done():
				return
			}
		}
		switch r.URL.Path {
		case "/json/version":
			_, _ = w.Write([]byte(`{"Browser":"Chrome/148.0.0.0"}`))
		case "/json/list":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c.URL = srv.URL
	return c
}

// enableGuiWake 模拟主机所有者执行了 `gui-wake enable`。
func enableGuiWake(t *testing.T, dir, endpoint string, allow ...string) {
	t.Helper()
	if err := guiwake.WriteConsent(dir, guiwake.Consent{Enabled: true, Endpoint: endpoint, Allow: allow}); err != nil {
		t.Fatal(err)
	}
}

// newGuiRig 在 relay 上装一个以 dir 为数据目录的执行器。
func newGuiRig(t *testing.T, dir string) *relayRig {
	t.Helper()
	g := newRelayRig(t, nil)
	g.r.setGui(guiwake.New(guiwake.Options{DataDir: dir}))
	return g
}

func (g *relayRig) sendGui(m termproto.GuiReq) {
	g.t.Helper()
	m.T = termproto.TGuiReq
	data, err := json.Marshal(m)
	if err != nil {
		g.t.Fatal(err)
	}
	g.r.handleText(data)
}

func (g *relayRig) guiRes() termproto.GuiRes {
	g.t.Helper()
	typ, data := g.next()
	if typ != websocket.MessageText {
		g.t.Fatalf("期望文本帧，收到二进制帧")
	}
	var res termproto.GuiRes
	if err := json.Unmarshal(data, &res); err != nil || res.T != termproto.TGuiRes {
		g.t.Fatalf("不是 gui_res: %s (%v)", data, err)
	}
	return res
}

// onlyTheConsentFile 断言数据目录里除了同意文件什么都没有（没有审计日志、没有幂等表）。
func onlyTheConsentFile(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != guiwake.ConsentFileName {
			t.Fatalf("数据目录里不该有 %q（请求没有走到执行器）", e.Name())
		}
	}
}

func TestRelayGuiBadRequestIsRejectedBeforeAnythingElse(t *testing.T) {
	dir := t.TempDir()
	cur := newFakeCursor(t, 0)
	enableGuiWake(t, dir, cur.URL, "probe", "resume")
	g := newGuiRig(t, dir)

	g.sendGui(termproto.GuiReq{Req: 7, Op: termproto.GuiOpResume}) // 没有幂等键、会话编号与唤醒词
	res := g.guiRes()
	if res.Req != 7 || res.OK || res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrBadRequest || res.Msg == "" {
		t.Fatalf("形状不对应得到 bad_request / not_sent，并回显 req: %+v", res)
	}
	g.sendGui(termproto.GuiReq{Req: 8, Op: "reboot"})
	if res := g.guiRes(); res.Req != 8 || res.Code != termproto.GuiErrBadRequest {
		t.Fatalf("未知动作: %+v", res)
	}
	if cur.hits.Load() != 0 {
		t.Fatal("形状不对的请求不该碰调试端点")
	}
	onlyTheConsentFile(t, dir)
}

func TestRelayGuiVetoedRequestsNeverTouchTheConsentFileOrTheEndpoint(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(g *relayRig)
		wantMsg string
	}{
		{"Agent 自己的一票否决", func(g *relayRig) { g.r.denyExec = true }, "--deny-model-exec"},
		{"守护进程上的一票否决", func(g *relayRig) { g.r.holderDeny.Store(true) }, "--deny-model-exec"},
		{"还没见过守护进程：无法确认本机策略，按否决处理", func(g *relayRig) { g.r.holderKnown.Store(false) }, "尚未就绪"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cur := newFakeCursor(t, 0)
			enableGuiWake(t, dir, cur.URL, "probe", "resume", "new")
			g := newGuiRig(t, dir)
			tc.prepare(g)

			g.sendGui(termproto.GuiReq{Req: 1, Op: termproto.GuiOpProbe})
			res := g.guiRes()
			if res.OK || res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrDenied || !strings.Contains(res.Msg, tc.wantMsg) {
				t.Fatalf("被否决的请求: %+v", res)
			}
			if cur.hits.Load() != 0 {
				t.Fatal("被否决的请求不该碰调试端点")
			}
			onlyTheConsentFile(t, dir)
		})
	}
}

func TestRelayGuiWithoutAnExecutorIsDisabled(t *testing.T) {
	g := newRelayRig(t, nil) // 这台主机没有提供 GUI 唤醒（临时身份 / 不支持）
	g.sendGui(termproto.GuiReq{Req: 1, Op: termproto.GuiOpProbe})
	if res := g.guiRes(); res.OK || res.Code != termproto.GuiErrDisabled || res.Outcome != termproto.GuiOutcomeNotSent {
		t.Fatalf("没有执行器应得到 gui_disabled: %+v", res)
	}
}

func TestRelayGuiRequestsIgnoredUntilEnabled(t *testing.T) {
	dir := t.TempDir()
	cur := newFakeCursor(t, 0)
	enableGuiWake(t, dir, cur.URL, "probe")
	g := newGuiRig(t, dir)
	g.r.enabled.Store(false) // 还没被管理员启用的连接不该能操作本机界面
	g.sendGui(termproto.GuiReq{Req: 1, Op: termproto.GuiOpProbe})
	g.silent()
	if cur.hits.Load() != 0 {
		t.Fatal("待启用的连接不该触发任何动作")
	}
}

func TestRelayGuiTheConsentFileDecidesWhatRunsAndChangesApplyAtOnce(t *testing.T) {
	dir := t.TempDir()
	cur := newFakeCursor(t, 0)
	g := newGuiRig(t, dir)

	// 没有同意文件：默认关闭
	g.sendGui(termproto.GuiReq{Req: 1, Op: termproto.GuiOpProbe})
	if res := g.guiRes(); res.Code != termproto.GuiErrDisabled || res.Outcome != termproto.GuiOutcomeNotSent {
		t.Fatalf("没有同意文件应得到 gui_disabled: %+v", res)
	}
	if cur.hits.Load() != 0 {
		t.Fatal("没有同意文件时不该碰调试端点")
	}

	// 只允许 probe：resume 被拒，而且没碰端点
	enableGuiWake(t, dir, cur.URL, "probe")
	g.sendGui(termproto.GuiReq{Req: 2, Op: termproto.GuiOpResume, Idem: "idem-0123456789abcdef", Conv: "11111111-1111-4111-8111-111111111111", Text: "继续"})
	if res := g.guiRes(); res.Code != termproto.GuiErrOpNotAllowed || res.Outcome != termproto.GuiOutcomeNotSent {
		t.Fatalf("同意文件没有允许 resume: %+v", res)
	}
	if cur.hits.Load() != 0 {
		t.Fatal("没被允许的动作不该碰调试端点")
	}

	// probe 一路走通：读同意文件 → 连端点 → 应答帧带着请求编号回到 Hub
	g.sendGui(termproto.GuiReq{Req: 3, Op: termproto.GuiOpProbe})
	res := g.guiRes()
	if res.Req != 3 || res.Code != termproto.GuiErrNoPage || res.Probe == nil || !res.Probe.Reachable || res.Probe.Pages != 0 || res.Probe.Browser != "Chrome/148.0.0.0" {
		t.Fatalf("应当连上端点并报告没有 Cursor Agents 页面: %+v probe=%+v", res, res.Probe)
	}
	if cur.hits.Load() == 0 {
		t.Fatal("probe 应当连过调试端点")
	}

	// 所有者删掉同意文件：下一个请求立刻失效，不需要重启 Agent
	if err := guiwake.RemoveConsent(dir); err != nil {
		t.Fatal(err)
	}
	before := cur.hits.Load()
	g.sendGui(termproto.GuiReq{Req: 4, Op: termproto.GuiOpProbe})
	if res := g.guiRes(); res.Code != termproto.GuiErrDisabled {
		t.Fatalf("删掉同意文件之后应立刻关闭: %+v", res)
	}
	if cur.hits.Load() != before {
		t.Fatal("关闭之后不该再碰调试端点")
	}
}

// 受理请求的协程不能卡住 Hub 连接的读循环：端点慢的时候，handleText 照样马上返回，应答稍后才到。
func TestRelayGuiARequestNeverBlocksTheReadLoop(t *testing.T) {
	dir := t.TempDir()
	cur := newFakeCursor(t, 300*time.Millisecond)
	enableGuiWake(t, dir, cur.URL, "probe")
	g := newGuiRig(t, dir)

	start := time.Now()
	g.sendGui(termproto.GuiReq{Req: 1, Op: termproto.GuiOpProbe})
	if d := time.Since(start); d > 150*time.Millisecond {
		t.Fatalf("handleText 被执行器拖住了 %v", d)
	}
	if res := g.guiRes(); res.Req != 1 || res.Code != termproto.GuiErrNoPage {
		t.Fatalf("应答: %+v", res)
	}
}

// 同一时刻真正动手的只有一个：第二个请求立刻得到 busy_host（执行器的单飞门），不排队、不并发。
func TestRelayGuiOnlyOneActionRunsAtATime(t *testing.T) {
	dir := t.TempDir()
	cur := newFakeCursor(t, 300*time.Millisecond)
	enableGuiWake(t, dir, cur.URL, "probe")
	g := newGuiRig(t, dir)

	g.sendGui(termproto.GuiReq{Req: 1, Op: termproto.GuiOpProbe})
	time.Sleep(60 * time.Millisecond) // 让第一个请求先拿到单飞门
	g.sendGui(termproto.GuiReq{Req: 2, Op: termproto.GuiOpProbe})
	first := g.guiRes()
	if first.Req != 2 || first.Code != termproto.GuiErrBusy || first.Outcome != termproto.GuiOutcomeNotSent {
		t.Fatalf("第二个请求应当马上得到 busy_host: %+v", first)
	}
	if second := g.guiRes(); second.Req != 1 || second.Code != termproto.GuiErrNoPage {
		t.Fatalf("第一个请求应当照常完成: %+v", second)
	}
}

// 受理名额有界：满了之后马上回 busy_host（不碰同意文件、不碰端点），释放一个名额后恢复。
func TestRelayGuiBackpressure(t *testing.T) {
	dir := t.TempDir()
	cur := newFakeCursor(t, 0)
	enableGuiWake(t, dir, cur.URL, "probe")
	g := newGuiRig(t, dir)
	for i := 0; i < cap(g.r.guiSem); i++ {
		g.r.guiSem <- struct{}{}
	}
	g.sendGui(termproto.GuiReq{Req: 1, Op: termproto.GuiOpProbe})
	if res := g.guiRes(); res.Code != termproto.GuiErrBusy || res.Outcome != termproto.GuiOutcomeNotSent {
		t.Fatalf("名额满时应返回 busy_host: %+v", res)
	}
	if cur.hits.Load() != 0 {
		t.Fatal("名额满时不该碰调试端点")
	}
	<-g.r.guiSem
	g.sendGui(termproto.GuiReq{Req: 2, Op: termproto.GuiOpProbe})
	if res := g.guiRes(); res.Code != termproto.GuiErrNoPage {
		t.Fatalf("释放一个名额后应恢复: %+v", res)
	}
}

// 受理名额在每个请求结束后归还（包括被执行器拒绝的）：连续发超过名额数的请求不会把名额耗尽。
func TestRelayGuiSlotsAreReturned(t *testing.T) {
	dir := t.TempDir() // 没有同意文件：每个请求都在执行器里被拒绝
	g := newGuiRig(t, dir)
	for i := 1; i <= cap(g.r.guiSem)*3; i++ {
		g.sendGui(termproto.GuiReq{Req: uint32(i), Op: termproto.GuiOpProbe})
		if res := g.guiRes(); res.Req != uint32(i) || res.Code != termproto.GuiErrDisabled {
			t.Fatalf("第 %d 个请求: %+v", i, res)
		}
	}
}
