package agent

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 探测握手（#336 / M3）的 Agent 一侧：与一个脚本化的假 Hub 对话。
// 与真实 Hub 的对接（探测不登记、不顶掉在线连接）见 internal/terminal/probe_live_test.go。

func probeTestIdentity(t *testing.T) *Identity {
	t.Helper()
	id, err := NewTemporaryIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func probeOpts(target ServerTarget, id *Identity) ProbeOptions {
	return ProbeOptions{Server: target, Trust: TrustOptions{Insecure: true}, Identity: id, Version: "9.9.9-probe", Timeout: 5 * time.Second}
}

// sendProbeChallenge 发出挑战；caps 为空相当于旧版 Hub（没有 caps 字段）。
func sendProbeChallenge(t *testing.T, ctx context.Context, ws *websocket.Conn, version int, caps ...string) []byte {
	t.Helper()
	ch, nonce := challenge(t, version)
	ch.Caps = caps
	sendJSON(t, ctx, ws, ch)
	return nonce
}

// readHelloFrame 读一帧并按 Hello 解码；读不到（对端已关闭）返回 false。
func readHelloFrame(t *testing.T, ctx context.Context, ws *websocket.Conn) (termproto.Hello, bool) {
	t.Helper()
	_, data, err := ws.Read(ctx)
	if err != nil {
		return termproto.Hello{}, false
	}
	var h termproto.Hello
	if err := json.Unmarshal(data, &h); err != nil || h.T != termproto.THello {
		t.Errorf("期望收到 hello，得到 %q", data)
		return termproto.Hello{}, false
	}
	return h, true
}

func asProbeError(t *testing.T, err error) *ProbeError {
	t.Helper()
	pe, ok := err.(*ProbeError)
	if !ok {
		t.Fatalf("期望 *ProbeError，得到 %T: %v", err, err)
	}
	return pe
}

func TestProbe_PassesWithASignedProbeHello(t *testing.T) {
	id := probeTestIdentity(t)
	var got atomic.Pointer[termproto.Hello]
	sigOK := make(chan bool, 1)
	target := stubHub(t, func(ctx context.Context, ws *websocket.Conn, _ *http.Request) {
		nonce := sendProbeChallenge(t, ctx, ws, termproto.ProtocolVersion, termproto.CapProbe)
		h, ok := readHelloFrame(t, ctx, ws)
		if !ok {
			return
		}
		got.Store(&h)
		pub, err1 := termproto.DecodeKey(h.Pub, ed25519.PublicKeySize)
		sig, err2 := termproto.DecodeKey(h.Sig, ed25519.SignatureSize)
		sigOK <- err1 == nil && err2 == nil && termproto.VerifyChallenge(ed25519.PublicKey(pub), nonce, sig)
		sendJSON(t, ctx, ws, termproto.ProbeOK{T: termproto.TProbeOK, Status: termproto.WelcomeEnabled, MachineCode: id.MachineCode()})
		_ = ws.Close(websocket.StatusNormalClosure, "")
	})

	res, err := Probe(context.Background(), probeOpts(target, id))
	if err != nil {
		t.Fatalf("探测应通过: %v", err)
	}
	if res.Mode != ProbeModeOK || res.Status != termproto.WelcomeEnabled || res.MachineCode != id.MachineCode() {
		t.Fatalf("结果不对: %+v", res)
	}
	h := got.Load()
	if h == nil {
		t.Fatal("假 Hub 没有收到 hello")
	}
	if !h.Probe || h.V != termproto.ProtocolVersion || len(h.Sessions) != 0 {
		t.Fatalf("探测 hello 的内容不对: %+v", h)
	}
	if h.Meta.Ver != "9.9.9-probe" {
		t.Fatalf("hello 里应带自报的版本，得到 %q", h.Meta.Ver)
	}
	select {
	case ok := <-sigOK:
		if !ok {
			t.Fatal("hello 的签名应能用挑战的 nonce 验证通过")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("没有验证签名")
	}
}

func TestProbe_PendingStatusIsAPass(t *testing.T) {
	id := probeTestIdentity(t)
	target := stubHub(t, func(ctx context.Context, ws *websocket.Conn, _ *http.Request) {
		sendProbeChallenge(t, ctx, ws, termproto.ProtocolVersion, termproto.CapProbe)
		if _, ok := readHelloFrame(t, ctx, ws); !ok {
			return
		}
		sendJSON(t, ctx, ws, termproto.ProbeOK{T: termproto.TProbeOK, Status: termproto.WelcomePending, MachineCode: id.MachineCode()})
	})
	res, err := Probe(context.Background(), probeOpts(target, id))
	if err != nil || res.Mode != ProbeModeOK || res.Status != termproto.WelcomePending {
		t.Fatalf("发现窗口里的 pending 也算通过: %+v %v", res, err)
	}
}

// 旧版 Hub 没有 caps：不认识探测握手，会把任何 Hello 当真 Agent 登记并顶掉在线连接——所以一个 Hello 也不能发。
func TestProbe_LegacyHubIsNeverSentAHello(t *testing.T) {
	id := probeTestIdentity(t)
	var helloSent atomic.Bool
	closed := make(chan websocket.StatusCode, 1)
	target := stubHub(t, func(ctx context.Context, ws *websocket.Conn, _ *http.Request) {
		sendProbeChallenge(t, ctx, ws, termproto.ProtocolVersion) // 没有 caps
		rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, _, err := ws.Read(rctx)
		if err == nil {
			helloSent.Store(true)
			closed <- -1
			return
		}
		closed <- websocket.CloseStatus(err)
	})

	res, err := Probe(context.Background(), probeOpts(target, id))
	if err != nil {
		t.Fatalf("旧版 Hub 应按「可达」通过: %v", err)
	}
	if res.Mode != ProbeModeReachable || res.MachineCode != id.MachineCode() {
		t.Fatalf("结果不对: %+v", res)
	}
	select {
	case code := <-closed:
		if helloSent.Load() {
			t.Fatal("对没有声明探测能力的 Hub 不能发 Hello")
		}
		if code != websocket.StatusNormalClosure {
			t.Fatalf("应正常关闭（1000），得到 %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("假 Hub 没有观察到关闭")
	}
}

func TestProbe_HubRejectionsKeepTheirCloseCode(t *testing.T) {
	for name, code := range map[string]int{
		"握手无效":  termproto.CloseInvalidHandshake,
		"陌生主机":  termproto.CloseUnknownMachine,
		"主机被停用": termproto.CloseDisabled,
		"限流":    termproto.CloseRateLimited,
	} {
		t.Run(name, func(t *testing.T) {
			id := probeTestIdentity(t)
			target := stubHub(t, func(ctx context.Context, ws *websocket.Conn, _ *http.Request) {
				sendProbeChallenge(t, ctx, ws, termproto.ProtocolVersion, termproto.CapProbe)
				if _, ok := readHelloFrame(t, ctx, ws); !ok {
					return
				}
				_ = ws.Close(websocket.StatusCode(code), "no")
			})
			_, err := Probe(context.Background(), probeOpts(target, id))
			pe := asProbeError(t, err)
			if pe.Class != ProbeRejected || pe.Code != code {
				t.Fatalf("应是 rejected + 关闭码 %d: %+v", code, pe)
			}
			if want := describeClose(websocket.StatusCode(code)); pe.Detail != want {
				t.Fatalf("原因应翻译成管理员能照做的提示：want %q got %q", want, pe.Detail)
			}
		})
	}
}

func TestProbe_ProtocolMismatchIsRejectedBeforeAnyHello(t *testing.T) {
	id := probeTestIdentity(t)
	var helloSent atomic.Bool
	done := make(chan struct{})
	target := stubHub(t, func(ctx context.Context, ws *websocket.Conn, _ *http.Request) {
		defer close(done)
		sendProbeChallenge(t, ctx, ws, termproto.ProtocolVersion+1, termproto.CapProbe)
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if _, _, err := ws.Read(rctx); err == nil {
			helloSent.Store(true)
		}
	})
	_, err := Probe(context.Background(), probeOpts(target, id))
	pe := asProbeError(t, err)
	if pe.Class != ProbeRejected || !strings.Contains(pe.Detail, "协议版本不兼容") {
		t.Fatalf("协议版本不一致应是 rejected: %+v", pe)
	}
	<-done
	if helloSent.Load() {
		t.Fatal("协议版本都不一致，不该再发 Hello")
	}
}

func TestProbe_RejectsInconsistentOrUnrecognisedAnswers(t *testing.T) {
	id := probeTestIdentity(t)
	cases := map[string]struct {
		answer any
		want   string
	}{
		"机器码对不上": {termproto.ProbeOK{T: termproto.TProbeOK, Status: termproto.WelcomeEnabled, MachineCode: "AAAA-AAAA-AAAA"}, "机器码与本机不一致"},
		"状态不认识":  {termproto.ProbeOK{T: termproto.TProbeOK, Status: "weird", MachineCode: id.MachineCode()}, "未知的状态"},
		"当成了真上线": {termproto.Welcome{T: termproto.TWelcome, MachineCode: id.MachineCode(), Status: termproto.WelcomeEnabled}, "当成了真正的上线"},
		"别的帧":    {map[string]string{"t": "policy"}, "无法识别服务端对探测握手的应答"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			target := stubHub(t, func(ctx context.Context, ws *websocket.Conn, _ *http.Request) {
				sendProbeChallenge(t, ctx, ws, termproto.ProtocolVersion, termproto.CapProbe)
				if _, ok := readHelloFrame(t, ctx, ws); !ok {
					return
				}
				sendJSON(t, ctx, ws, c.answer)
			})
			_, err := Probe(context.Background(), probeOpts(target, id))
			pe := asProbeError(t, err)
			if pe.Class != ProbeRejected || !strings.Contains(pe.Detail, c.want) {
				t.Fatalf("want rejected 含 %q: %+v", c.want, pe)
			}
		})
	}
}

func TestProbe_UnreadableChallengeIsRejected(t *testing.T) {
	id := probeTestIdentity(t)
	target := stubHub(t, func(ctx context.Context, ws *websocket.Conn, _ *http.Request) {
		_ = ws.Write(ctx, websocket.MessageText, []byte("not json"))
		_, _, _ = ws.Read(ctx)
	})
	_, err := Probe(context.Background(), probeOpts(target, id))
	pe := asProbeError(t, err)
	if pe.Class != ProbeRejected || !strings.Contains(pe.Detail, "无法识别服务端的挑战") {
		t.Fatalf("%+v", pe)
	}
}

func TestProbe_UnreachableServerIsAConnectFailure(t *testing.T) {
	id := probeTestIdentity(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	target, err := ParseServer(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	srv.Close() // 端口已经没人听
	_, err = Probe(context.Background(), probeOpts(target, id))
	pe := asProbeError(t, err)
	if pe.Class != ProbeConnect || pe.Code != 0 || pe.Detail == "" {
		t.Fatalf("连不上应是 connect: %+v", pe)
	}
}

func TestProbe_GateRefusalsAtTheDoorAreRejections(t *testing.T) {
	id := probeTestIdentity(t)
	for status, wantCode := range map[int]int{
		http.StatusForbidden:       termproto.CloseGateClosed,
		http.StatusTooManyRequests: termproto.CloseRateLimited,
		http.StatusNotFound:        termproto.CloseInvalidHandshake,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", status) }))
		target, err := ParseServer(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Probe(context.Background(), probeOpts(target, id))
		srv.Close()
		pe := asProbeError(t, err)
		if pe.Class != ProbeRejected || pe.Code != wantCode {
			t.Fatalf("HTTP %d 应是 rejected + %d: %+v", status, wantCode, pe)
		}
	}
}

func TestProbe_SilentHubTimesOut(t *testing.T) {
	id := probeTestIdentity(t)
	target := stubHub(t, func(ctx context.Context, ws *websocket.Conn, _ *http.Request) {
		<-ctx.Done() // 什么都不发
	})
	o := probeOpts(target, id)
	o.Timeout = 300 * time.Millisecond
	start := time.Now()
	_, err := Probe(context.Background(), o)
	pe := asProbeError(t, err)
	if pe.Class != ProbeConnect || !strings.Contains(pe.Detail, "超时") {
		t.Fatalf("没有应答应是 connect 超时: %+v", pe)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("应按 Timeout 及时放弃，用了 %v", time.Since(start))
	}
}

func TestProbe_RejectsUnusableOptions(t *testing.T) {
	id := probeTestIdentity(t)
	target := stubHub(t, func(context.Context, *websocket.Conn, *http.Request) {})

	if _, err := Probe(context.Background(), ProbeOptions{Server: target, Trust: TrustOptions{Insecure: true}}); asProbeError(t, err).Class != ProbeIdentity {
		t.Fatalf("没有身份应是 identity: %v", err)
	}
	if _, err := Probe(context.Background(), ProbeOptions{Trust: TrustOptions{Insecure: true}, Identity: id}); asProbeError(t, err).Class != ProbeConnect {
		t.Fatalf("没有服务端地址应是 connect: %v", err)
	}
	// 明文 ws:// 必须显式 --insecure：探测与正式连接的信任规则一致，不能因为只是探测就放宽。
	pe := asProbeError(t, func() error {
		_, err := Probe(context.Background(), ProbeOptions{Server: target, Identity: id})
		return err
	}())
	if pe.Class != ProbeConnect || pe.Detail == "" {
		t.Fatalf("明文且没有 insecure 应被信任规则拒绝: %+v", pe)
	}
}
