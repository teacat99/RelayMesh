package embedding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

const testKey = "sk-TESTKEY-abcdef0123456789"

// relaxedCfg 指向本地假服务（允许 http 与回环地址），其余取默认。
func relaxedCfg(srvURL string) Config {
	c := DefaultConfig()
	c.BaseURL = srvURL + "/v1"
	c.AllowPrivate = true
	return c
}

type captured struct {
	method, path, auth, ctype, ua string
	body                          map[string]any
}

// fakeEmbedServer 返回一个 OpenAI 兼容的假服务；handler 为 nil 时按输入条数回向量（顺序故意倒过来，考验按 index 排序）。
func fakeEmbedServer(t *testing.T, dims int, h func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *atomic.Int64, *atomic.Value) {
	t.Helper()
	var hits atomic.Int64
	var last atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw)) // 处理器（如 tokenHandler）还要再读一遍请求体
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		last.Store(captured{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), ctype: r.Header.Get("Content-Type"), ua: r.Header.Get("User-Agent"), body: body})
		if h != nil {
			h(w, r)
			return
		}
		inputs, _ := body["input"].([]any)
		type item struct {
			Object    string    `json:"object"`
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		data := make([]item, 0, len(inputs))
		for i := len(inputs) - 1; i >= 0; i-- {
			vec := make([]float32, dims)
			for j := range vec {
				vec[j] = float32(i+1) * 0.01 * float32(j%7+1)
			}
			data = append(data, item{Object: "embedding", Index: i, Embedding: vec})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list", "model": "fake-model", "data": data,
			"usage": map[string]any{"prompt_tokens": 3 * len(inputs), "total_tokens": 3 * len(inputs)},
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &hits, &last
}

func newTestClient(t *testing.T, cfg Config) *Client {
	t.Helper()
	c, err := NewClient(cfg, testKey, "RelayMesh/test")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestClientEmbedSuccessShape(t *testing.T) {
	srv, hits, last := fakeEmbedServer(t, 16, nil)
	cfg := relaxedCfg(srv.URL)
	cfg.Dimensions = 16
	res, err := newTestClient(t, cfg).Embed(context.Background(), []string{"第一条", "second", "third"})
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("应只发一次请求: %d", hits.Load())
	}
	got := last.Load().(captured)
	if got.method != http.MethodPost || got.path != "/v1/embeddings" {
		t.Fatalf("请求行不对: %s %s", got.method, got.path)
	}
	if got.auth != "Bearer "+testKey || got.ctype != "application/json" || got.ua != "RelayMesh/test" {
		t.Fatalf("请求头不对: %+v", got)
	}
	if got.body["model"] != DefaultModel || got.body["encoding_format"] != "float" || got.body["dimensions"] != float64(16) {
		t.Fatalf("请求体不对: %+v", got.body)
	}
	in, _ := got.body["input"].([]any)
	if len(in) != 3 || in[0] != "第一条" || in[2] != "third" {
		t.Fatalf("input 应原样、按序带上: %+v", in)
	}
	// 服务把向量倒序返回，客户端必须按 index 排回输入顺序。
	if len(res.Vectors) != 3 || res.Dimensions != 16 {
		t.Fatalf("向量数 / 维度不对: %d %d", len(res.Vectors), res.Dimensions)
	}
	for i, v := range res.Vectors {
		if want := float32(i+1) * 0.01; v[0] != want {
			t.Fatalf("向量 #%d 的顺序不对（首元素 %v，应为 %v）", i, v[0], want)
		}
	}
	if res.Tokens != 9 || !res.Reported || res.Model != "fake-model" || res.Status != 200 || res.Latency <= 0 {
		t.Fatalf("用量 / 元数据不对: %+v", res)
	}
}

func TestClientOmitsDimensionsWhenZero(t *testing.T) {
	srv, _, last := fakeEmbedServer(t, 4, nil)
	cfg := relaxedCfg(srv.URL)
	cfg.Dimensions = 0
	if _, err := newTestClient(t, cfg).Embed(context.Background(), []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if _, has := last.Load().(captured).body["dimensions"]; has {
		t.Fatalf("维度为 0 时不应带 dimensions 参数")
	}
}

func TestClientEstimatesTokensWhenServiceOmitsUsage(t *testing.T) {
	srv, _, _ := fakeEmbedServer(t, 4, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[0.1,0.2,0.3,0.4]}]}`))
	})
	res, err := newTestClient(t, relaxedCfg(srv.URL)).Embed(context.Background(), []string{"你好世界 hello"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Reported || res.Tokens != utf8.RuneCountInString("你好世界 hello") {
		t.Fatalf("服务没报用量时应按字符数保守估计: %+v", res)
	}
}

func TestClientRejectsBadInputsBeforeSending(t *testing.T) {
	srv, hits, _ := fakeEmbedServer(t, 4, nil)
	c := newTestClient(t, relaxedCfg(srv.URL))
	var ce *CallError
	if _, err := c.Embed(context.Background(), nil); !errors.As(err, &ce) || ce.Kind != KindBadRequest {
		t.Fatalf("空输入: %v", err)
	}
	if _, err := c.Embed(context.Background(), make([]string, MaxBatchSize+1)); !errors.As(err, &ce) || ce.Kind != KindBadRequest {
		t.Fatalf("超过批上限: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("无效输入不应发出请求")
	}
	if _, err := NewClient(relaxedCfg(srv.URL), "", ""); err == nil {
		t.Fatalf("没有密钥不应能创建客户端")
	}
	bad := relaxedCfg(srv.URL)
	bad.BatchSize = 0
	if _, err := NewClient(bad, testKey, ""); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("配置不合法不应能创建客户端: %v", err)
	}
}

func TestClientClassifiesHTTPStatuses(t *testing.T) {
	cases := []struct {
		status    int
		body      string
		header    map[string]string
		kind      ErrKind
		retryable bool
		contains  string
	}{
		{401, `{"error":{"message":"Incorrect API key provided","code":"invalid_api_key"}}`, nil, KindAuth, false, "鉴权失败"},
		{403, `{"code":"AccessDenied","message":"no permission"}`, nil, KindAuth, false, "no permission"},
		{404, `{"error":{"message":"model not found"}}`, nil, KindNotFound, false, "model not found"},
		{429, `{"error":{"message":"rate limit"}}`, map[string]string{"Retry-After": "7"}, KindRateLimited, true, "限流"},
		{500, `oops`, nil, KindServer, true, "HTTP 500"},
		{503, ``, map[string]string{"Retry-After": "2"}, KindServer, true, "HTTP 503"},
		{400, `{"error":{"message":"dimensions 99999 is not supported"}}`, nil, KindBadRequest, false, "dimensions 99999"},
		{422, `{"message":"input too long"}`, nil, KindBadRequest, false, "input too long"},
		{418, ``, nil, KindBadRequest, false, "HTTP 418"},
		{301, ``, map[string]string{"Location": "https://elsewhere.invalid/"}, KindRedirect, false, "重定向"},
		{307, ``, map[string]string{"Location": "https://elsewhere.invalid/"}, KindRedirect, false, "已拒绝跟随"},
		{408, ``, nil, KindTimeout, true, "408"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			srv, hits, _ := fakeEmbedServer(t, 4, func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.header {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			_, err := newTestClient(t, relaxedCfg(srv.URL)).Embed(context.Background(), []string{"x"})
			var ce *CallError
			if !errors.As(err, &ce) {
				t.Fatalf("应返回 *CallError: %v", err)
			}
			if ce.Kind != tc.kind || ce.Status != tc.status || ce.Retryable() != tc.retryable {
				t.Fatalf("分类不对: %+v（期望 %s retryable=%v）", ce, tc.kind, tc.retryable)
			}
			if !strings.Contains(ce.Message, tc.contains) {
				t.Fatalf("提示应含 %q: %s", tc.contains, ce.Message)
			}
			if hits.Load() != 1 {
				t.Fatalf("不重试：应恰好 1 次请求，实际 %d", hits.Load())
			}
			if strings.Contains(ce.Message, testKey) {
				t.Fatalf("提示里不得含密钥")
			}
		})
	}
}

func TestClientRetryAfter(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"", 0}, {"abc", 0}, {"0", 0}, {"7", 7 * time.Second}, {"-5", 0}, {"99999", maxRetryAfter},
		{now.Add(30 * time.Second).Format(http.TimeFormat), 30 * time.Second},
		{now.Add(-time.Hour).Format(http.TimeFormat), 0},
		{now.Add(48 * time.Hour).Format(http.TimeFormat), maxRetryAfter},
	}
	for _, tc := range cases {
		if got := parseRetryAfter(tc.in, now); got != tc.want {
			t.Errorf("parseRetryAfter(%q) = %v，应为 %v", tc.in, got, tc.want)
		}
	}
	srv, _, _ := fakeEmbedServer(t, 4, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "12")
		w.WriteHeader(429)
	})
	_, err := newTestClient(t, relaxedCfg(srv.URL)).Embed(context.Background(), []string{"x"})
	var ce *CallError
	if !errors.As(err, &ce) || ce.RetryAfter != 12*time.Second {
		t.Fatalf("429 应带上 Retry-After: %+v", ce)
	}
}

// 服务把密钥原样回显在错误里（有的网关会这样）：提示里必须打码，含 URL / JSON 转义形式。
func TestClientScrubsKeyEchoedByServer(t *testing.T) {
	trickyKey := `sk-AB/CD+EF"GH\IJ&KL=MN-0123456789`
	forms := []string{trickyKey, url.QueryEscape(trickyKey), url.PathEscape(trickyKey)}
	if b, err := json.Marshal(trickyKey); err == nil {
		forms = append(forms, strings.Trim(string(b), `"`))
	}
	srv, _, _ := fakeEmbedServer(t, 4, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
		msg := fmt.Sprintf("bad key %s / %s / %s / Bearer %s / also sk-LEAKEDSECRETVALUE99", forms[0], forms[1], forms[2], "abcdefghijklmnop")
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": msg}})
	})
	c, err := NewClient(relaxedCfg(srv.URL), trickyKey, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Embed(context.Background(), []string{"x"})
	var ce *CallError
	if !errors.As(err, &ce) {
		t.Fatalf("%v", err)
	}
	for _, f := range forms {
		if strings.Contains(ce.Message, f) {
			t.Fatalf("提示里残留了密钥的一种形式 %q: %s", f, ce.Message)
		}
	}
	for _, s := range []string{"LEAKEDSECRET", "abcdefghijklmnop"} {
		if strings.Contains(ce.Message, s) {
			t.Fatalf("sk-… / Bearer … 形态的串也应被打码（%s）: %s", s, ce.Message)
		}
	}
	if !strings.Contains(ce.Message, "***") {
		t.Fatalf("应有打码标记: %s", ce.Message)
	}
}

func TestScrubSanitizesText(t *testing.T) {
	long := strings.Repeat("字", 500)
	if got := scrub(long, ""); utf8.RuneCountInString(got) != maxMessageRunes+1 || !strings.HasSuffix(got, "…") {
		t.Fatalf("应截断到 %d 字并加省略号: %d", maxMessageRunes, utf8.RuneCountInString(got))
	}
	if got := scrub("a\x00b\x1b[31mc\n\td  e", ""); strings.ContainsAny(got, "\x00\x1b\n\t") || got != "a b [31mc d e" {
		t.Fatalf("控制字符与多余空白应被整理: %q", got)
	}
	if scrub("", testKey) != "" {
		t.Fatalf("空串仍是空串")
	}
}

func TestClientRejectsMalformedResponses(t *testing.T) {
	cases := map[string]string{
		"不是 JSON":      `<html>gateway</html>`,
		"条数不符":         `{"data":[{"index":0,"embedding":[0.1,0.2]}]}`,
		"index 越界":     `{"data":[{"index":5,"embedding":[0.1,0.2]},{"index":1,"embedding":[0.1,0.2]}]}`,
		"index 重复":     `{"data":[{"index":0,"embedding":[0.1,0.2]},{"index":0,"embedding":[0.1,0.2]}]}`,
		"index 为负":     `{"data":[{"index":-1,"embedding":[0.1,0.2]},{"index":1,"embedding":[0.1,0.2]}]}`,
		"空向量":          `{"data":[{"index":0,"embedding":[]},{"index":1,"embedding":[]}]}`,
		"维度不一致":        `{"data":[{"index":0,"embedding":[0.1,0.2]},{"index":1,"embedding":[0.1]}]}`,
		"没有 data":      `{"usage":{"total_tokens":1}}`,
		"向量里是字符串":      `{"data":[{"index":0,"embedding":["a","b"]},{"index":1,"embedding":["a","b"]}]}`,
		"维度大得离谱（8193）": `{"data":[{"index":0,"embedding":[` + strings.TrimSuffix(strings.Repeat("0.1,", 8193), ",") + `]},{"index":1,"embedding":[` + strings.TrimSuffix(strings.Repeat("0.1,", 8193), ",") + `]}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			srv, _, _ := fakeEmbedServer(t, 4, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
			_, err := newTestClient(t, relaxedCfg(srv.URL)).Embed(context.Background(), []string{"a", "b"})
			var ce *CallError
			if !errors.As(err, &ce) || ce.Kind != KindBadResponse || ce.Status != 200 {
				t.Fatalf("应判为 bad_response: %v", err)
			}
		})
	}
}

func TestBuildResultRejectsNonFiniteValues(t *testing.T) {
	c := &Client{key: testKey}
	for _, bad := range []float32{float32(nan()), float32(inf())} {
		out := &embedResponse{}
		out.Data = append(out.Data, struct {
			Index     *int      `json:"index"`
			Embedding []float32 `json:"embedding"`
		}{Embedding: []float32{0.1, bad}})
		if _, cerr := c.buildResult(out, 1, []string{"x"}); cerr == nil || cerr.Kind != KindBadResponse {
			t.Fatalf("非有限数值必须拒绝: %v", cerr)
		}
	}
}

func TestClientResponseBodyCap(t *testing.T) {
	srv, _, _ := fakeEmbedServer(t, 4, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[`))
		chunk := []byte(strings.Repeat("0.5,", 1<<16))
		for written := 0; written <= maxResponseBytes; written += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	_, err := newTestClient(t, relaxedCfg(srv.URL)).Embed(context.Background(), []string{"x"})
	var ce *CallError
	if !errors.As(err, &ce) || ce.Kind != KindBadResponse || !strings.Contains(ce.Message, "过大") {
		t.Fatalf("超大响应应被丢弃: %v", err)
	}
}

func TestClientTimeoutAndCancel(t *testing.T) {
	release := make(chan struct{})
	srv, _, _ := fakeEmbedServer(t, 4, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(release) })

	c := newTestClient(t, relaxedCfg(srv.URL))
	c.http.Timeout = 150 * time.Millisecond
	start := time.Now()
	_, err := c.Embed(context.Background(), []string{"x"})
	var ce *CallError
	if !errors.As(err, &ce) || ce.Kind != KindTimeout || !ce.Retryable() {
		t.Fatalf("应判为 timeout: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("超时应及时返回")
	}

	c2 := newTestClient(t, relaxedCfg(srv.URL))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(80 * time.Millisecond); cancel() }()
	_, err = c2.Embed(ctx, []string{"x"})
	if !errors.As(err, &ce) || ce.Kind != KindCanceled {
		t.Fatalf("调用方取消应判为 canceled: %v", err)
	}
}

func TestClientStrictModeBlocksLocalServerWithClearMessage(t *testing.T) {
	srv, hits, _ := fakeEmbedServer(t, 4, nil)
	// 绕过 ParseBaseURL 的早期拦截：把地址直接塞给客户端，验证拨号钩子这道真正的防线。
	cfg := DefaultConfig()
	cfg.BaseURL = "https://example.com/v1"
	c := newTestClient(t, cfg)
	c.base, _ = url.Parse(srv.URL + "/v1")
	_, err := c.Embed(context.Background(), []string{"x"})
	var ce *CallError
	if !errors.As(err, &ce) || ce.Kind != KindBlocked {
		t.Fatalf("应判为 blocked: %v", err)
	}
	if !strings.Contains(ce.Message, "127.0.0.1") || !strings.Contains(ce.Message, "允许 http 与内网地址") {
		t.Fatalf("提示应说清楚地址与出路: %s", ce.Message)
	}
	if hits.Load() != 0 {
		t.Fatalf("服务端不应收到请求")
	}
}

func TestClientConnectionRefusedAndTLS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	_, err = newTestClient(t, relaxedCfg("http://"+addr)).Embed(context.Background(), []string{"x"})
	var ce *CallError
	if !errors.As(err, &ce) || ce.Kind != KindNetwork || !ce.Retryable() {
		t.Fatalf("连接被拒绝应判为 network: %v", err)
	}
	if strings.Contains(ce.Message, testKey) {
		t.Fatalf("不得带出密钥")
	}

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(tlsSrv.Close)
	_, err = newTestClient(t, relaxedCfg(tlsSrv.URL)).Embed(context.Background(), []string{"x"})
	if !errors.As(err, &ce) || ce.Kind != KindTLS {
		t.Fatalf("自签名证书应判为 tls（不跳过校验）: %v", err)
	}
}

func TestClassifyTransportDNSAndGenericErrors(t *testing.T) {
	c := &Client{key: testKey, cfg: DefaultConfig()}
	dns := &url.Error{Op: "Post", URL: "https://x.invalid/v1/embeddings", Err: &net.DNSError{Err: "no such host", Name: "x.invalid", IsNotFound: true}}
	if ce := c.classifyTransport(context.Background(), dns); ce.Kind != KindNetwork || !strings.Contains(ce.Message, "域名无法解析") {
		t.Fatalf("DNS 失败: %+v", ce)
	}
	generic := &url.Error{Op: "Post", URL: "https://x.invalid/v1", Err: errors.New("boom " + testKey)}
	ce := c.classifyTransport(context.Background(), generic)
	if ce.Kind != KindNetwork || strings.Contains(ce.Message, testKey) || strings.Contains(ce.Message, "x.invalid/v1") {
		t.Fatalf("一般错误应打码并去掉 URL: %+v", ce)
	}
}

// 无论走哪条失败路径，提示里都不能出现密钥。
func TestNoFailurePathLeaksKey(t *testing.T) {
	statuses := []int{301, 400, 401, 403, 404, 408, 422, 429, 500, 502, 503}
	for _, st := range statuses {
		srv, _, _ := fakeEmbedServer(t, 4, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(st)
			_, _ = w.Write([]byte(`{"error":{"message":"` + testKey + ` is invalid"}}`))
		})
		_, err := newTestClient(t, relaxedCfg(srv.URL)).Embed(context.Background(), []string{"x"})
		if err == nil || strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "TESTKEY") {
			t.Fatalf("HTTP %d: 提示里残留密钥: %v", st, err)
		}
	}
}

func TestCallErrorImplementsError(t *testing.T) {
	var err error = &CallError{Kind: KindAuth, Message: "鉴权失败"}
	if err.Error() != "鉴权失败" {
		t.Fatalf("Error() 应返回面向用户的提示: %q", err.Error())
	}
}

func TestEstimateTokens(t *testing.T) {
	if EstimateTokens(nil) != 1 || EstimateTokens([]string{""}) != 1 {
		t.Fatalf("至少算 1")
	}
	if got := EstimateTokens([]string{"你好", "abc"}); got != 5 {
		t.Fatalf("按字符数估计: %d", got)
	}
}

func nan() float64 { var z float64; return z / z }
func inf() float64 { var z float64; return 1 / z }
