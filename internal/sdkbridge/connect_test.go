package sdkbridge

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ---------- 测试用的桥：手写 Connect 帧 ----------

const (
	flagEnd        = 0x02
	flagCompressed = 0x01
)

func frameBytes(flags byte, payload string) []byte {
	b := make([]byte, 5+len(payload))
	b[0] = flags
	binary.BigEndian.PutUint32(b[1:5], uint32(len(payload)))
	copy(b[5:], payload)
	return b
}

func writeFrame(w http.ResponseWriter, flags byte, payload string) {
	_, _ = w.Write(frameBytes(flags, payload))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// drainBody 读完请求体：Go 的 HTTP/1 服务端要读完请求体才会开始监视客户端断开，
// 不读的话处理协程里等 r.Context().Done() 永远等不到（只能靠 waitGone 的 5 秒保险）。
func drainBody(r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }

func streamHandler(h func(w http.ResponseWriter, r *http.Request)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		drainBody(r)
		w.Header().Set("Content-Type", "application/connect+json")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		h(w, r)
	})
}

// waitGone 阻塞到客户端断开（或 5 秒保险），避免处理协程泄漏。
func waitGone(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(5 * time.Second):
	}
}

func newClient(srv *httptest.Server) *Client {
	c := NewClient(srv.URL, "tok-123")
	c.IdleTimeout = 2 * time.Second
	return c
}

func collect() (*[]string, func(json.RawMessage) error) {
	var got []string
	return &got, func(m json.RawMessage) error {
		got = append(got, string(m))
		return nil
	}
}

// ---------- 一元调用 ----------

func TestUnarySuccessAndHeaders(t *testing.T) {
	var gotPath, gotAuth, gotCT, gotProto, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotCT, gotProto = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.Header.Get("Connect-Protocol-Version")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"count":"5","ignoredNewField":{"x":1}}`))
	}))
	defer srv.Close()
	var resp struct {
		OK    bool   `json:"ok"`
		Count string `json:"count"`
	}
	err := newClient(srv).Unary(context.Background(), "SdkAgentService", "Ping", map[string]string{"hello": "world"}, &resp)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/sdk.v1.SdkAgentService/Ping" || gotAuth != "Bearer tok-123" || gotCT != "application/json" || gotProto != "1" {
		t.Errorf("请求头 / 路径不对：path=%s auth=%s ct=%s proto=%s", gotPath, gotAuth, gotCT, gotProto)
	}
	if gotBody != `{"hello":"world"}` {
		t.Errorf("请求体 = %s", gotBody)
	}
	if !resp.OK || resp.Count != "5" {
		t.Errorf("响应 = %+v", resp)
	}
}

func TestUnaryNilRequestSendsEmptyObjectAndNilResponseOK(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	if err := newClient(srv).Unary(context.Background(), "S", "M", nil, nil); err != nil {
		t.Fatal(err)
	}
	if gotBody != "{}" {
		t.Errorf("nil 请求应发空对象，得到 %q", gotBody)
	}
}

func TestUnaryConnectErrorWithSDKDetails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":"resource_exhausted","message":"too many","details":[` +
			`{"type":"sdk.v1.SdkErrorDetails","value":"AAAA","debug":{"requestId":"req-5","sdkErrorCode":"SDK_ERROR_CODE_RATE_LIMIT_EXCEEDED","message":"slow down","retryAfter":"2s"}}]}`))
	}))
	defer srv.Close()
	err := newClient(srv).Unary(context.Background(), "S", "M", nil, nil)
	var ce *ConnectError
	if !errors.As(err, &ce) {
		t.Fatalf("应返回 *ConnectError，得到 %T %v", err, err)
	}
	if ce.HTTPStatus != 429 || ce.Code != "resource_exhausted" || ce.Message != "too many" {
		t.Errorf("错误体：%+v", ce)
	}
	if ce.SDK == nil || ce.SDK.Code != "RATE_LIMIT_EXCEEDED" || ce.SDK.RequestID != "req-5" || ce.SDK.RetryAfter != 2*time.Second {
		t.Errorf("SDK 详情：%+v", ce.SDK)
	}
	if !strings.Contains(ce.Error(), "resource_exhausted/RATE_LIMIT_EXCEEDED") {
		t.Errorf("Error() 应带两个码：%s", ce.Error())
	}
}

func TestUnaryNonJSONErrorBodyMappedFromHTTPStatus(t *testing.T) {
	cases := map[int]string{400: "internal", 401: "unauthenticated", 403: "permission_denied", 404: "unimplemented", 429: "unavailable", 502: "unavailable", 503: "unavailable", 504: "unavailable", 500: "unknown", 418: "unknown"}
	for status, want := range cases {
		status := status
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "plain text failure", status)
		}))
		err := newClient(srv).Unary(context.Background(), "S", "M", nil, nil)
		srv.Close()
		var ce *ConnectError
		if !errors.As(err, &ce) || ce.Code != want || ce.HTTPStatus != status || !strings.Contains(ce.Message, "plain text failure") {
			t.Errorf("HTTP %d → %+v，期望码 %s", status, ce, want)
		}
	}
}

func TestUnaryTransportErrorWhenBridgeGone(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	c := newClient(srv)
	srv.Close()
	err := c.Unary(context.Background(), "S", "M", nil, nil)
	var te *TransportError
	if !errors.As(err, &te) || te.Op != "S/M" {
		t.Fatalf("应返回 *TransportError：%T %v", err, err)
	}
	if f := Classify(err); f.Category != CatRetriable {
		t.Errorf("连不上桥应可重试：%+v", f)
	}
}

func TestUnaryDefaultTimeoutApplies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { drainBody(r); waitGone(r) }))
	defer srv.Close()
	c := newClient(srv)
	c.UnaryTimeout = 150 * time.Millisecond
	start := time.Now()
	err := c.Unary(context.Background(), "S", "M", nil, nil)
	if err == nil {
		t.Fatal("应超时")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("超时过慢：%v", d)
	}
	var te *TransportError
	if !errors.As(err, &te) {
		t.Errorf("超时应归为传输错误：%T", err)
	}
}

// ---------- 流式调用 ----------

func TestStreamDeliversMessagesThenEnds(t *testing.T) {
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		writeFrame(w, 0, `{"sdkMessage":{"type":"system"}}`)
		writeFrame(w, 0, `{"sdkMessage":{"type":"assistant"}}`)
		writeFrame(w, 0, `{"done":{}}`)
		writeFrame(w, flagEnd, `{}`)
	}))
	defer srv.Close()
	got, on := collect()
	if err := newClient(srv).Stream(context.Background(), "S", "Send", map[string]string{"a": "b"}, on); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 3 || !strings.Contains((*got)[1], "assistant") {
		t.Errorf("消息 = %q", *got)
	}
}

func TestStreamRequestIsEnveloped(t *testing.T) {
	var flags byte
	var length uint32
	var payload, ct, accept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// HTTP/1.x：必须先读完请求体，再写响应（写响应之后 Go 的服务端不保证还能读请求体）。
		b, _ := io.ReadAll(r.Body)
		if len(b) >= 5 {
			flags = b[0]
			length = binary.BigEndian.Uint32(b[1:5])
			payload = string(b[5:])
		}
		ct, accept = r.Header.Get("Content-Type"), r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "application/connect+json")
		writeFrame(w, flagEnd, `{}`)
	}))
	defer srv.Close()
	if err := newClient(srv).Stream(context.Background(), "S", "Send", map[string]int{"n": 1}, func(json.RawMessage) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if ct != "application/connect+json" || flags != 0 || int(length) != len(payload) || payload != `{"n":1}` {
		t.Errorf("请求信封不对：ct=%s flags=%d len=%d payload=%s", ct, flags, length, payload)
	}
	if strings.Contains(accept, "gzip") {
		t.Errorf("不应声明支持压缩：%q", accept)
	}
}

func TestStreamEndFrameCarriesConnectError(t *testing.T) {
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		writeFrame(w, 0, `{"sdkMessage":{"type":"system"}}`)
		writeFrame(w, flagEnd, `{"error":{"code":"unavailable","message":"model overloaded","details":[{"type":"sdk.v1.SdkErrorDetails","debug":{"sdkErrorCode":19,"requestId":"r1"}}]},"metadata":{}}`)
	}))
	defer srv.Close()
	got, on := collect()
	err := newClient(srv).Stream(context.Background(), "S", "Send", nil, on)
	var ce *ConnectError
	if !errors.As(err, &ce) || ce.Code != "unavailable" || ce.SDK == nil || ce.SDK.Code != "UPSTREAM_ERROR" {
		t.Fatalf("结束帧的错误：%T %v", err, err)
	}
	if len(*got) != 1 {
		t.Errorf("错误之前的消息应已交付：%q", *got)
	}
}

func TestStreamEndFrameVariantsAreSuccess(t *testing.T) {
	for _, end := range []string{``, `{}`, `{"error":null}`, `{"metadata":{"a":["b"]}}`} {
		end := end
		srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) { writeFrame(w, flagEnd, end) }))
		err := newClient(srv).Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil })
		srv.Close()
		if err != nil {
			t.Errorf("结束帧 %q 应算成功：%v", end, err)
		}
	}
}

func TestStreamEndFrameNotJSONIsError(t *testing.T) {
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) { writeFrame(w, flagEnd, `not json`) }))
	defer srv.Close()
	if err := newClient(srv).Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil }); err == nil {
		t.Fatal("坏的结束帧应报错")
	}
}

func TestStreamTruncatedAtFrameBoundaryAndMidFrame(t *testing.T) {
	// 帧边界上断流：结束帧没到。
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		writeFrame(w, 0, `{"sdkMessage":{"type":"system"}}`)
	}))
	err := newClient(srv).Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil })
	srv.Close()
	if !errors.Is(err, ErrStreamTruncated) {
		t.Errorf("边界断流：%v", err)
	}
	// 帧中间断流：头里说 20 字节，只给 4 个。
	srv = httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		hdr := frameBytes(0, strings.Repeat("x", 20))[:5]
		_, _ = w.Write(append(hdr, []byte("abcd")...))
	}))
	err = newClient(srv).Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil })
	srv.Close()
	if !errors.Is(err, ErrStreamTruncated) {
		t.Errorf("帧中断流：%v", err)
	}
	// 帧头只到一半。
	srv = httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte{0, 0, 0}) }))
	err = newClient(srv).Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil })
	srv.Close()
	if !errors.Is(err, ErrStreamTruncated) {
		t.Errorf("帧头断流：%v", err)
	}
}

func TestStreamOversizedFrameRejectedWithoutAllocating(t *testing.T) {
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		hdr := make([]byte, 5)
		binary.BigEndian.PutUint32(hdr[1:], 1<<30) // 声称 1 GiB
		_, _ = w.Write(hdr)
		w.(http.Flusher).Flush()
		waitGone(r)
	}))
	defer srv.Close()
	c := newClient(srv)
	c.MaxFrame = 1024
	start := time.Now()
	err := c.Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil })
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("应报帧过大：%v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("应当立刻拒绝，而不是等数据")
	}
}

func TestStreamFrameAtLimitIsAccepted(t *testing.T) {
	payload := `"` + strings.Repeat("a", 1022) + `"` // 正好 1024 字节
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		writeFrame(w, 0, payload)
		writeFrame(w, flagEnd, `{}`)
	}))
	defer srv.Close()
	c := newClient(srv)
	c.MaxFrame = 1024
	got, on := collect()
	if err := c.Stream(context.Background(), "S", "Send", nil, on); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 || len((*got)[0]) != 1024 {
		t.Errorf("恰好等于上限的帧应被接受")
	}
}

func TestStreamLargeFrameWithinDefaultLimit(t *testing.T) {
	payload := `"` + strings.Repeat("z", 1<<20) + `"`
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		writeFrame(w, 0, payload)
		writeFrame(w, flagEnd, `{}`)
	}))
	defer srv.Close()
	got, on := collect()
	if err := newClient(srv).Stream(context.Background(), "S", "Send", nil, on); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 || len((*got)[0]) != len(payload) {
		t.Errorf("1 MiB 的帧应完整收到")
	}
}

func TestStreamCompressedFrameRejected(t *testing.T) {
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		writeFrame(w, flagCompressed, `whatever`)
		waitGone(r)
	}))
	defer srv.Close()
	err := newClient(srv).Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil })
	if !errors.Is(err, ErrCompressedFrame) {
		t.Fatalf("应拒绝压缩帧：%v", err)
	}
}

func TestStreamKeepaliveFramesAreDeliveredAsIs(t *testing.T) {
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		writeFrame(w, 0, `{}`) // 保活：空信封
		writeFrame(w, 0, ``)   // 零长度帧
		writeFrame(w, 0, `{"offset":"3"}`)
		writeFrame(w, flagEnd, `{}`)
	}))
	defer srv.Close()
	got, on := collect()
	if err := newClient(srv).Stream(context.Background(), "S", "Send", nil, on); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 3 || (*got)[0] != `{}` || (*got)[1] != `` {
		t.Errorf("保活帧应原样交给上层判断：%q", *got)
	}
}

func TestStreamPartialWritesAreReassembled(t *testing.T) {
	frame := frameBytes(0, `{"sdkMessage":{"type":"assistant"}}`)
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		f := w.(http.Flusher)
		for i := 0; i < len(frame); i += 3 { // 每次只写 3 个字节
			end := i + 3
			if end > len(frame) {
				end = len(frame)
			}
			_, _ = w.Write(frame[i:end])
			f.Flush()
			time.Sleep(2 * time.Millisecond)
		}
		writeFrame(w, flagEnd, `{}`)
	}))
	defer srv.Close()
	got, on := collect()
	if err := newClient(srv).Stream(context.Background(), "S", "Send", nil, on); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 || !strings.Contains((*got)[0], "assistant") {
		t.Errorf("碎片写入应被拼回一帧：%q", *got)
	}
}

func TestStreamIdleTimeoutWhenBridgeHangsMidStream(t *testing.T) {
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		writeFrame(w, 0, `{"sdkMessage":{"type":"system"}}`)
		waitGone(r)
	}))
	defer srv.Close()
	c := newClient(srv)
	c.IdleTimeout = 150 * time.Millisecond
	start := time.Now()
	got, on := collect()
	err := c.Stream(context.Background(), "S", "Send", nil, on)
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("应报空闲超时：%v", err)
	}
	if d := time.Since(start); d < 100*time.Millisecond || d > 3*time.Second {
		t.Errorf("空闲超时的时间不对：%v", d)
	}
	if len(*got) != 1 {
		t.Errorf("超时之前的消息应已交付")
	}
}

func TestStreamKeepaliveResetsIdleTimer(t *testing.T) {
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 6; i++ {
			writeFrame(w, 0, `{}`)
			time.Sleep(60 * time.Millisecond)
		}
		writeFrame(w, flagEnd, `{}`)
	}))
	defer srv.Close()
	c := newClient(srv)
	c.IdleTimeout = 200 * time.Millisecond // 总时长 360ms 超过它，但每帧间隔都在它之内
	if err := c.Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil }); err != nil {
		t.Fatalf("保活帧应不断重置空闲计时：%v", err)
	}
}

func TestStreamFirstByteTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { drainBody(r); waitGone(r) })) // 迟迟不回响应头
	defer srv.Close()
	c := newClient(srv)
	c.IdleTimeout, c.FirstByteTimeout = 100*time.Millisecond, 100*time.Millisecond
	start := time.Now()
	err := c.Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil })
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("等不到响应头应报空闲超时：%v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("超时过慢")
	}
}

func TestStreamResumeGivesUpWhenBridgePushesNothingAfterHeaders(t *testing.T) {
	// 续追（ObserveRun）：响应头回了、之后什么都不推（连保活都没有）。Send 的首字节上限是五分钟（新运行首帧实测要 4~75 秒），
	// 续追不该套用它——按空闲超时放弃这一次，否则续追最多 3 次就是十几分钟的空等。
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) { waitGone(r) }))
	defer srv.Close()
	c := newClient(srv)
	c.IdleTimeout, c.FirstByteTimeout = 150*time.Millisecond, time.Minute
	start := time.Now()
	err := c.StreamResume(context.Background(), "S", "ObserveRun", nil, func(json.RawMessage) error { return nil })
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("续追什么都收不到应报空闲超时：%v", err)
	}
	if d := time.Since(start); d < 100*time.Millisecond || d > 5*time.Second {
		t.Errorf("续追的放弃时间应在空闲超时（150ms）上下，不是首字节上限（一分钟）：%v", d)
	}
}

func TestStreamSendKeepsTheLongFirstByteAllowance(t *testing.T) {
	// 对照：Send 的首帧可以来得很晚（头回了、第一帧迟迟不到），按首字节上限算，不能被空闲超时误杀。
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		writeFrame(w, 0, `{"sdkMessage":{"type":"status"}}`)
		writeFrame(w, flagEnd, `{}`)
	}))
	defer srv.Close()
	c := newClient(srv)
	c.IdleTimeout, c.FirstByteTimeout = 150*time.Millisecond, time.Minute
	got, on := collect()
	if err := c.Stream(context.Background(), "S", "Send", nil, on); err != nil {
		t.Fatalf("新运行的首帧晚到（400ms > 空闲 150ms）应等得到：%v", err)
	}
	if len(*got) != 1 {
		t.Errorf("首帧应已交付：%v", *got)
	}
	// 同样的延迟放到续追上就该放弃。
	got2, on2 := collect()
	err := c.StreamResume(context.Background(), "S", "ObserveRun", nil, on2)
	if !errors.Is(err, ErrStreamIdle) || len(*got2) != 0 {
		t.Errorf("续追的首帧按空闲超时算，晚到 400ms 应放弃：err=%v got=%v", err, *got2)
	}
}

func TestStreamFirstByteTimeoutNeverShorterThanIdle(t *testing.T) {
	c := &Client{IdleTimeout: 10 * time.Second, FirstByteTimeout: time.Second}
	if got := c.firstByteTimeout(); got != 10*time.Second {
		t.Errorf("首字节超时不应短于空闲超时，得到 %v", got)
	}
	if got := (&Client{}).firstByteTimeout(); got != defaultFirstByteTimeout {
		t.Errorf("默认首字节超时 = %v", got)
	}
}

func TestStreamErrStopEndsNormallyAndOtherErrorsPropagate(t *testing.T) {
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		writeFrame(w, 0, `{"n":1}`)
		writeFrame(w, 0, `{"n":2}`)
		waitGone(r)
	}))
	defer srv.Close()
	var seen int
	err := newClient(srv).Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error {
		seen++
		return ErrStop
	})
	if err != nil || seen != 1 {
		t.Errorf("ErrStop 应当作正常结束：err=%v seen=%d", err, seen)
	}
	boom := errors.New("boom")
	err = newClient(srv).Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return boom })
	if !errors.Is(err, boom) {
		t.Errorf("回调的其他错误应原样返回：%v", err)
	}
}

func TestStreamContextCancelReturnsContextError(t *testing.T) {
	srv := httptest.NewServer(streamHandler(func(w http.ResponseWriter, r *http.Request) {
		writeFrame(w, 0, `{"n":1}`)
		waitGone(r)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := newClient(srv).Stream(ctx, "S", "Send", nil, func(json.RawMessage) error {
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消应返回 context.Canceled：%v", err)
	}
	var te *TransportError
	if errors.As(err, &te) {
		t.Errorf("调用方取消是取消，不是传输层故障（不能包成 TransportError）：%v", err)
	}
	if f := Classify(err); !f.Cancelled {
		t.Errorf("应分类为取消：%+v", f)
	}
}

func TestUnaryEmptyBodyWithResponseTargetIsFine(t *testing.T) {
	// 桥对某些调用回 200 空体：带着响应目标也不能当成解析失败。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		drainBody(r)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	var resp struct{ OK bool }
	if err := newClient(srv).Unary(context.Background(), "S", "M", nil, &resp); err != nil {
		t.Fatalf("空响应体不该报错：%v", err)
	}
	if resp.OK {
		t.Errorf("响应目标不该被改动：%+v", resp)
	}
}

func TestNewClientNeverUsesProxy(t *testing.T) {
	// 桥只在回环上，环境里的 HTTP(S)_PROXY 一概不理（否则机密与流量会绕到代理上）。
	tr, ok := NewClient("http://127.0.0.1:1", "t").HTTP.Transport.(*http.Transport)
	if !ok {
		t.Fatal("传输层不是 *http.Transport")
	}
	if tr.Proxy != nil {
		t.Errorf("传输层不该配置代理")
	}
}

func TestStreamNon200AndBadContentType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) }))
	err := newClient(srv).Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil })
	srv.Close()
	var ce *ConnectError
	if !errors.As(err, &ce) || ce.HTTPStatus != 503 || ce.Code != "unavailable" {
		t.Errorf("非 200：%T %v", err, err)
	}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	err = newClient(srv).Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil })
	srv.Close()
	if !errors.Is(err, ErrBadContentType) {
		t.Errorf("Content-Type 不对：%v", err)
	}
}

func TestStreamUnauthorizedBeforeAnyFrame(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer right" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"unauthenticated","message":"bad token"}`))
			return
		}
		w.Header().Set("Content-Type", "application/connect+json")
		writeFrame(w, flagEnd, `{}`)
	}))
	defer srv.Close()
	c := newClient(srv)
	c.Token = "wrong"
	err := c.Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil })
	var ce *ConnectError
	if !errors.As(err, &ce) || ce.Code != "unauthenticated" {
		t.Fatalf("令牌错误：%v", err)
	}
	c.Token = "right"
	if err := c.Stream(context.Background(), "S", "Send", nil, func(json.RawMessage) error { return nil }); err != nil {
		t.Errorf("令牌对了应成功：%v", err)
	}
}

func TestStreamEveryRequestCarriesBearerOnEveryCall(t *testing.T) {
	var n, bad atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if r.Header.Get("Authorization") != "Bearer tok-123" {
			bad.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/Stream") {
			w.Header().Set("Content-Type", "application/connect+json")
			writeFrame(w, flagEnd, `{}`)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := newClient(srv)
	_ = c.Unary(context.Background(), "S", "A", nil, nil)
	_ = c.Stream(context.Background(), "S", "Stream", nil, func(json.RawMessage) error { return nil })
	_ = c.Unary(context.Background(), "S", "B", nil, nil)
	if n.Load() != 3 || bad.Load() != 0 {
		t.Errorf("每个调用都应带 Bearer：总数 %d，缺失 %d", n.Load(), bad.Load())
	}
}

// ---------- 错误体解码 ----------

func TestDecodeConnectErrorDetailsIgnoreOtherTypes(t *testing.T) {
	// 第一条是别的类型、但长得像 SDK 详情：必须被跳过，不能抢先被采用。
	body := []byte(`{"code":"INTERNAL","message":"m","details":[{"type":"google.rpc.ErrorInfo","debug":{"sdkErrorCode":"UNAUTHORIZED","message":"wrong one"}},{"type":"sdk.v1.SdkErrorDetails","debug":{"sdkErrorCode":"UPSTREAM_ERROR","message":"up"}}]}`)
	e := decodeConnectError(500, body)
	if e.Code != "internal" {
		t.Errorf("码应转小写：%s", e.Code)
	}
	if e.SDK == nil || e.SDK.Code != "UPSTREAM_ERROR" || e.SDK.Message != "up" {
		t.Errorf("应只认 SdkErrorDetails：%+v", e.SDK)
	}
}

func TestDecodeConnectErrorMissingCodeFallsBackToHTTPStatus(t *testing.T) {
	e := decodeConnectError(401, []byte(`{"message":"who are you"}`))
	if e.Code != "unauthenticated" || e.Message != "who are you" {
		t.Errorf("%+v", e)
	}
	long := bytes.Repeat([]byte("x"), 5000)
	e = decodeConnectError(502, long)
	if len([]rune(e.Message)) > 301 {
		t.Errorf("非 JSON 体的说明应限长：%d", len(e.Message))
	}
}

func TestConnectErrorStringClipsLongMessages(t *testing.T) {
	e := &ConnectError{Code: "internal", Message: strings.Repeat("长", 1000)}
	if n := len([]rune(e.Error())); n > 400 {
		t.Errorf("Error() 应限长，得到 %d 个字符", n)
	}
}
