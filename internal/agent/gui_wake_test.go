package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/teacat99/RelayMesh/v2/internal/agent/guiwake"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 握手里声明 GUI 唤醒的状态，同意文件变了 Agent 自己重连，以及经真实握手后的 gui_req → gui_res。

// guiHub 是一个只做握手的假 Hub：读到 hello 就交给 onHello，回 welcome(enabled)；之后交给 after（nil 则一直读到连接结束）。
func guiHub(t *testing.T, onHello func(termproto.Hello), after func(ctx context.Context, ws *websocket.Conn)) ServerTarget {
	t.Helper()
	return stubHub(t, func(ctx context.Context, ws *websocket.Conn, _ *http.Request) {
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
		onHello(hello)
		pub, _ := termproto.DecodeKey(hello.Pub, 32)
		sendJSON(t, ctx, ws, termproto.Welcome{
			T: termproto.TWelcome, Status: termproto.WelcomeEnabled, MachineCode: termproto.MachineCode(pub),
			Policy: termproto.Policy{Terminal: true},
		})
		if after != nil {
			after(ctx, ws)
			return
		}
		for {
			if _, _, err := ws.Read(ctx); err != nil {
				return
			}
		}
	})
}

// writeGuiConsentRaw 直接写同意文件的原文（用来造无效内容）。
func writeGuiConsentRaw(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(guiwake.ConsentPath(dir), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestHelloAdvertisesGuiWake(t *testing.T) {
	cases := []struct {
		name      string
		options   func(dir string) *GuiWakeOptions
		consent   func(t *testing.T, dir string)
		temporary bool
		wantMode  string
		wantOps   string
	}{
		{"没有提供 GUI 唤醒（不声明）", func(string) *GuiWakeOptions { return nil }, nil, false, "", ""},
		{"没有数据目录（不声明）", func(string) *GuiWakeOptions { return &GuiWakeOptions{} }, nil, false, "", ""},
		{"常驻身份，所有者没有开启", func(d string) *GuiWakeOptions { return &GuiWakeOptions{DataDir: d} }, nil, false, termproto.GuiWakeOff, ""},
		{"常驻身份，所有者开启了 probe 与 resume", func(d string) *GuiWakeOptions { return &GuiWakeOptions{DataDir: d} },
			func(t *testing.T, d string) { enableGuiWake(t, d, "http://127.0.0.1:9222", "resume", "probe") }, false, termproto.GuiWakeOn, "probe,resume"},
		{"同意文件无效按未开启声明", func(d string) *GuiWakeOptions { return &GuiWakeOptions{DataDir: d} },
			func(t *testing.T, d string) {
				writeGuiConsentRaw(t, d, `{"enabled":true,"endpoint":"http://localhost:9222"}`)
			}, false, termproto.GuiWakeOff, ""},
		{"临时身份即使提供了也不声明", func(d string) *GuiWakeOptions { return &GuiWakeOptions{DataDir: d} },
			func(t *testing.T, d string) { enableGuiWake(t, d, "http://127.0.0.1:9222", "probe") }, true, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.consent != nil {
				tc.consent(t, dir)
			}
			hellos := make(chan termproto.Hello, 1)
			target := guiHub(t, func(h termproto.Hello) { hellos <- h }, func(ctx context.Context, ws *websocket.Conn) {
				_ = ws.Close(websocket.StatusNormalClosure, "done")
			})
			a := newAgentFor(t, target, func(o *Options) {
				o.GuiWake = tc.options(dir)
				if !tc.temporary {
					o.Identity = persistentIdentity(t)
				}
			})
			connectWith(t, a)
			hello := <-hellos
			if hello.Meta.GuiWake != tc.wantMode || hello.Meta.GuiWakeOps != tc.wantOps {
				t.Fatalf("hello.meta.gui_wake = %q / ops %q，期望 %q / %q", hello.Meta.GuiWake, hello.Meta.GuiWakeOps, tc.wantMode, tc.wantOps)
			}
			if (a.gui != nil) != (tc.wantMode != "") {
				t.Fatalf("执行器是否存在应与是否声明一致：gui=%v 声明=%q", a.gui != nil, tc.wantMode)
			}
		})
	}
}

// 所有者在本机执行 `gui-wake enable / disable`（或改了允许的动作）之后，Agent 在几秒内自己重新握手，Hub 随即看到新状态；
// 没有变化时不会无谓地重连。
func TestAgentReconnectsWhenTheGuiWakeConsentChanges(t *testing.T) {
	old := guiWakeWatchInterval
	guiWakeWatchInterval = 20 * time.Millisecond
	t.Cleanup(func() { guiWakeWatchInterval = old })

	dir := t.TempDir()
	hellos := make(chan termproto.Hello, 16)
	target := guiHub(t, func(h termproto.Hello) { hellos <- h }, nil)
	a := newAgentFor(t, target, func(o *Options) {
		o.Identity = persistentIdentity(t)
		o.GuiWake = &GuiWakeOptions{DataDir: dir}
		o.MinBackoff = 10 * time.Millisecond
		o.MaxBackoff = 20 * time.Millisecond
		o.SlowRetry = time.Minute // 开关变化引起的重连若被当成故障，会落到这个慢节奏上，测试就会超时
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

	wait := func() termproto.Hello {
		t.Helper()
		select {
		case h := <-hellos:
			return h
		case <-time.After(10 * time.Second):
			t.Fatal("没有等到 Agent 的 hello")
			return termproto.Hello{}
		}
	}
	if h := wait(); h.Meta.GuiWake != termproto.GuiWakeOff || h.Meta.GuiWakeOps != "" {
		t.Fatalf("起初应声明 off: %q / %q", h.Meta.GuiWake, h.Meta.GuiWakeOps)
	}
	select {
	case h := <-hellos:
		t.Fatalf("同意文件没有变化，不该重新握手: %+v", h.Meta)
	case <-time.After(300 * time.Millisecond):
	}

	enableGuiWake(t, dir, "http://127.0.0.1:9222", "probe", "resume") // `gui-wake enable --allow probe,resume`
	if h := wait(); h.Meta.GuiWake != termproto.GuiWakeOn || h.Meta.GuiWakeOps != "probe,resume" {
		t.Fatalf("所有者开启之后，Agent 应自己重新握手并声明 on（不必重启服务）: %q / %q", h.Meta.GuiWake, h.Meta.GuiWakeOps)
	}
	enableGuiWake(t, dir, "http://127.0.0.1:9222", "probe") // 收窄允许的动作
	if h := wait(); h.Meta.GuiWake != termproto.GuiWakeOn || h.Meta.GuiWakeOps != "probe" {
		t.Fatalf("允许的动作变了也要重新声明: %q / %q", h.Meta.GuiWake, h.Meta.GuiWakeOps)
	}
	if err := guiwake.RemoveConsent(dir); err != nil { // `gui-wake disable`
		t.Fatal(err)
	}
	if h := wait(); h.Meta.GuiWake != termproto.GuiWakeOff || h.Meta.GuiWakeOps != "" {
		t.Fatalf("所有者关闭之后应声明 off: %q / %q", h.Meta.GuiWake, h.Meta.GuiWakeOps)
	}
}

// 经真实握手的完整一趟：Hub 在守护进程就绪之后发 gui_req，Agent 读同意文件、连调试端点，把 gui_res 发回 Hub。
func TestAgentServesAGuiRequestFromTheHub(t *testing.T) {
	dir := t.TempDir()
	cur := newFakeCursor(t, 0)
	enableGuiWake(t, dir, cur.URL, "probe")

	results := make(chan termproto.GuiRes, 4)
	target := guiHub(t, func(termproto.Hello) {}, func(ctx context.Context, ws *websocket.Conn) {
		sent := false
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var head struct {
				T string `json:"t"`
			}
			if json.Unmarshal(data, &head) != nil {
				continue
			}
			switch head.T {
			case termproto.THolder: // 守护进程就绪之后本机策略才算确认：这时发请求才不会被「尚未就绪」拦下
				if !sent {
					sent = true
					sendJSON(t, ctx, ws, termproto.GuiReq{T: termproto.TGuiReq, Req: 41, Op: termproto.GuiOpProbe})
				}
			case termproto.TGuiRes:
				var res termproto.GuiRes
				if json.Unmarshal(data, &res) == nil {
					results <- res
					_ = ws.Close(websocket.StatusNormalClosure, "done")
					return
				}
			}
		}
	})
	a := newAgentFor(t, target, func(o *Options) {
		o.Identity = persistentIdentity(t)
		o.GuiWake = &GuiWakeOptions{DataDir: dir}
	})
	connectWith(t, a)

	select {
	case res := <-results:
		if res.Req != 41 || res.Code != termproto.GuiErrNoPage || res.Outcome != termproto.GuiOutcomeNotSent || res.Probe == nil || !res.Probe.Reachable {
			t.Fatalf("应答: %+v", res)
		}
	default:
		t.Fatal("Hub 没有收到 gui_res")
	}
}

// 本机的一票否决（--deny-model-exec）对 GUI 唤醒同样有效：经真实握手也一样，而且不碰调试端点。
func TestAgentRefusesAGuiRequestWhenTheOwnerVetoedModelAccess(t *testing.T) {
	dir := t.TempDir()
	cur := newFakeCursor(t, 0)
	enableGuiWake(t, dir, cur.URL, "probe", "resume", "new")

	results := make(chan termproto.GuiRes, 4)
	target := guiHub(t, func(termproto.Hello) {}, func(ctx context.Context, ws *websocket.Conn) {
		sent := false
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var head struct {
				T string `json:"t"`
			}
			if json.Unmarshal(data, &head) != nil {
				continue
			}
			switch head.T {
			case termproto.THolder:
				if !sent {
					sent = true
					sendJSON(t, ctx, ws, termproto.GuiReq{T: termproto.TGuiReq, Req: 5, Op: termproto.GuiOpProbe})
				}
			case termproto.TGuiRes:
				var res termproto.GuiRes
				if json.Unmarshal(data, &res) == nil {
					results <- res
					_ = ws.Close(websocket.StatusNormalClosure, "done")
					return
				}
			}
		}
	})
	a := newAgentFor(t, target, func(o *Options) {
		o.Identity = persistentIdentity(t)
		o.GuiWake = &GuiWakeOptions{DataDir: dir}
		o.Exec.DenyExec = true
	})
	connectWith(t, a)

	select {
	case res := <-results:
		if res.Req != 5 || res.Code != termproto.GuiErrDenied || res.Outcome != termproto.GuiOutcomeNotSent {
			t.Fatalf("应答: %+v", res)
		}
	default:
		t.Fatal("Hub 没有收到 gui_res")
	}
	if cur.hits.Load() != 0 {
		t.Fatal("被否决的请求不该碰调试端点")
	}
}

// countingProcSource 数读了多少次进程表（只读进程表的那条路径，不依赖本机开没开 Cursor）。
type countingProcSource struct{ n atomic.Int64 }

func (c *countingProcSource) List(context.Context) ([]guiwake.RawProc, error) {
	c.n.Add(1)
	return []guiwake.RawProc{{PID: 100, PPID: 1, DebugPort: 9222, Start: time.Now().Add(-time.Hour), CPU: time.Second, RSS: 1 << 20}}, nil
}

// Agent.Run 在后台起维护循环（#320 阶段 1）：同意文件里 maintain=observe 才读进程表，默认 off 与没有同意文件时一个进程都不读，
// 改了文件（不必重启服务）几个采样间隔之内就跟上，Run 结束时循环一并退出。
func TestAgentRunsTheMaintainLoopOnlyWhenObserving(t *testing.T) {
	dir := t.TempDir()
	src := &countingProcSource{}
	target := guiHub(t, func(termproto.Hello) {}, nil)
	a := newAgentFor(t, target, func(o *Options) {
		o.Identity = persistentIdentity(t)
		o.GuiWake = &GuiWakeOptions{DataDir: dir, Procs: src, ProcInterval: 10 * time.Millisecond}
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
	waitCalls := func(what string, atLeast int64) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); src.n.Load() < atLeast; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("等待超时：%s（读了 %d 次）", what, src.n.Load())
			}
		}
	}

	// 没有同意文件 / 启用了但档位是缺省：不读
	time.Sleep(100 * time.Millisecond)
	enableGuiWake(t, dir, "http://127.0.0.1:9222", "probe")
	time.Sleep(100 * time.Millisecond)
	if n := src.n.Load(); n != 0 {
		t.Fatalf("没有 observe 时不该读进程表：%d", n)
	}

	// 所有者打开 observe（`gui-wake enable --maintain observe`）：开始采样
	observe := guiwake.Consent{Enabled: true, Endpoint: "http://127.0.0.1:9222", Allow: []string{termproto.GuiOpProbe}, Maintain: guiwake.MaintainObserve}
	if err := guiwake.WriteConsent(dir, observe); err != nil {
		t.Fatal(err)
	}
	waitCalls("observe 之后开始采样", 3)

	// 改回 off：停止
	observe.Maintain = guiwake.MaintainOff
	if err := guiwake.WriteConsent(dir, observe); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	n1 := src.n.Load()
	time.Sleep(150 * time.Millisecond)
	if n2 := src.n.Load(); n2 != n1 {
		t.Errorf("改回 off 之后应停止读进程表：%d → %d", n1, n2)
	}
}
