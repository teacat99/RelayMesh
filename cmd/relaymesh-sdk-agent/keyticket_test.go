//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

const (
	testTicket  = "tkt_AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"
	hubTestKey  = "key_HUBHELD0123456789abcdefghijklmnop"
	otherTicket = "tkt_ZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"
)

// fakeHub 是 Hub 上 /sdk/cursor/key 的替身：记录每次请求，按设定回应。
type fakeHub struct {
	srv *httptest.Server

	mu       sync.Mutex
	status   int            // 0 = 正常：票据对就 200 + Key
	body     string         // 非空：200 时回这段原文
	delay    time.Duration  // 响应前先等
	wantPath string         // 默认 /sdk/cursor/key
	redeemed map[string]int // 票据 → 兑换次数
	reqs     []hubReq
}

type hubReq struct {
	Method, Path, RawQuery, Auth, UA, ContentLength string
}

func newFakeHub(t *testing.T, tls bool) *fakeHub {
	t.Helper()
	h := &fakeHub{wantPath: keyTicketPath, redeemed: map[string]int{}}
	if tls {
		h.srv = httptest.NewTLSServer(h)
	} else {
		h.srv = httptest.NewServer(h)
	}
	t.Cleanup(h.srv.Close)
	return h
}

func (h *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.reqs = append(h.reqs, hubReq{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("User-Agent"), fmt.Sprint(r.ContentLength)})
	status, body, delay, wantPath := h.status, h.body, h.delay, h.wantPath
	h.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path != wantPath || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	if status != 0 {
		if status >= 300 && status < 400 {
			w.Header().Set("Location", "http://evil.example/steal")
		}
		w.WriteHeader(status)
		return
	}
	ticket := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	h.mu.Lock()
	h.redeemed[ticket]++
	n := h.redeemed[ticket]
	h.mu.Unlock()
	if ticket != testTicket || n > 1 { // 一次性：第二次兑换同一张票据就是 401
		http.Error(w, `{"error":"invalid ticket"}`, http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if body != "" {
		_, _ = w.Write([]byte(body))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"key": hubTestKey})
}

func (h *fakeHub) set(f func(*fakeHub)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(h)
}

func (h *fakeHub) requests() []hubReq {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hubReq(nil), h.reqs...)
}

func ctxShort(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestNormalizeKeyURL(t *testing.T) {
	ok := map[string]string{
		"https://hub.example.com":           "https://hub.example.com",
		"https://hub.example.com/":          "https://hub.example.com",
		"  https://hub.example.com:8443// ": "https://hub.example.com:8443",
		"https://hub.example.com/relay/":    "https://hub.example.com/relay",
		"http://127.0.0.1:18775":            "http://127.0.0.1:18775",
		"http://localhost:18775/":           "http://localhost:18775",
		"http://[::1]:18775":                "http://[::1]:18775",
		"http://hub.localhost:18775":        "http://hub.localhost:18775",
		"http://127.1.2.3":                  "http://127.1.2.3",
	}
	for in, want := range ok {
		got, err := normalizeKeyURL(in)
		if err != nil || got != want {
			t.Errorf("%q → %q, %v（应为 %q）", in, got, err, want)
		}
	}
	bad := []string{
		"", "   ", "hub.example.com", "//hub.example.com", "https://", "https:hub.example.com",
		"http://hub.example.com",    // 非环回的明文
		"http://192.168.1.10:18775", // 局域网 IP 也不是环回
		"ftp://hub.example.com", "file:///etc/passwd", "ws://hub.example.com", "javascript:alert(1)",
		"https://user:pass@hub.example.com",  // 账号
		"https://hub.example.com/?token=abc", // 查询串
		"https://hub.example.com/#frag",      // 片段
		"https://hub.example.com/path?",      // 空查询串也不要
		"https://" + strings.Repeat("a", 600) + ".example.com",
	}
	for _, in := range bad {
		if got, err := normalizeKeyURL(in); err == nil {
			t.Errorf("%q 应当被拒绝，得到 %q", in, got)
		}
	}
}

func TestCheckTicketShape(t *testing.T) {
	for _, ok := range []string{testTicket, strings.Repeat("a", 16), strings.Repeat("Z9_-", 64)} {
		if err := checkTicketShape(ok); err != nil {
			t.Errorf("%q 应当合法：%v", ok, err)
		}
	}
	for _, bad := range []string{"", "short", strings.Repeat("a", 15), strings.Repeat("a", 257), "has space 0123456789abcdef", "line\nbreak0123456789abcdef", "semi;colon0123456789abcdef", "quote\"0123456789abcdef", "中文票据中文票据中文票据中文票据"} {
		err := checkTicketShape(bad)
		if err == nil {
			t.Errorf("%q 应当被拒绝", bad)
		} else if bad != "" && strings.Contains(err.Error(), bad) {
			t.Errorf("错误信息回显了票据：%v", err)
		}
	}
}

func TestRedeemKeyTicketHappyPath(t *testing.T) {
	hub := newFakeHub(t, false)
	key, err := redeemKeyTicket(ctxShort(t), hub.srv.URL, testTicket, nil)
	if err != nil || key != hubTestKey {
		t.Fatalf("key=%q err=%v", key, err)
	}
	reqs := hub.requests()
	if len(reqs) != 1 {
		t.Fatalf("应当只请求一次：%v", reqs)
	}
	r := reqs[0]
	if r.Method != http.MethodPost || r.Path != keyTicketPath || r.RawQuery != "" || r.Auth != "Bearer "+testTicket || r.ContentLength != "0" ||
		r.UA != "relaymesh-sdk-agent/"+sdkbridge.ShimVersion {
		t.Errorf("请求不对：%+v", r)
	}
	// 票据绝不进地址。
	if strings.Contains(r.Path+r.RawQuery, testTicket) {
		t.Error("票据出现在了地址里")
	}
	// 一次性：同一张票据第二次兑换被拒绝（Hub 替身模拟）。
	_, err = redeemKeyTicket(ctxShort(t), hub.srv.URL, testTicket, nil)
	if !errors.Is(err, sdkbridge.ErrKeyTicketDenied) {
		t.Errorf("第二次兑换应当被拒绝：%v", err)
	}
}

func TestRedeemKeyTicketKeepsHubPathPrefix(t *testing.T) {
	hub := newFakeHub(t, false)
	hub.set(func(h *fakeHub) { h.wantPath = "/relay" + keyTicketPath })
	url, err := normalizeKeyURL(hub.srv.URL + "/relay/")
	if err != nil {
		t.Fatal(err)
	}
	if key, err := redeemKeyTicket(ctxShort(t), url, testTicket, nil); err != nil || key != hubTestKey {
		t.Fatalf("带路径前缀：key=%q err=%v", key, err)
	}
}

func TestRedeemKeyTicketFailureClasses(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		denied    bool // true：要人处理；false：暂时的
		wantInMsg string
	}{
		{"401", 401, "", true, "票据被拒绝"},
		{"403", 403, "", true, "票据被拒绝"},
		{"404", 404, "", true, "没有可取的 Key"},
		{"跳转 302", 302, "", true, "不跟随"},
		{"跳转 308", 308, "", true, "不跟随"},
		{"其它 4xx", 418, "", true, "HTTP 418"},
		{"限频 429", 429, "", false, "限制了取 Key 的频率"},
		{"500", 500, "", false, "HTTP 500"},
		{"502", 502, "", false, "HTTP 502"},
		{"503", 503, "", false, "HTTP 503"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub := newFakeHub(t, false)
			hub.set(func(h *fakeHub) { h.status = tc.status })
			key, err := redeemKeyTicket(ctxShort(t), hub.srv.URL, testTicket, nil)
			if err == nil || key != "" {
				t.Fatalf("应当失败：key=%q err=%v", key, err)
			}
			if got := errors.Is(err, sdkbridge.ErrKeyTicketDenied); got != tc.denied || errors.Is(err, sdkbridge.ErrKeyTicketUnavailable) == tc.denied {
				t.Errorf("分类不对：denied=%v err=%v", got, err)
			}
			if !strings.Contains(err.Error(), tc.wantInMsg) {
				t.Errorf("错误说明里应当有 %q：%v", tc.wantInMsg, err)
			}
			if strings.Contains(err.Error(), testTicket) {
				t.Error("错误信息回显了票据")
			}
			f := sdkbridge.Classify(err)
			if tc.denied && (f.Category != sdkbridge.CatActionRequired || f.Code != sdkbridge.CodeKeyTicketDenied) {
				t.Errorf("要人处理的失败应当是 ActionRequired/key_ticket_rejected：%+v", f)
			}
			if !tc.denied && (f.Category != sdkbridge.CatRetriable || f.Code != "unavailable") {
				t.Errorf("暂时的失败应当是 Retriable/unavailable：%+v", f)
			}
			// 跳转绝不跟随：Hub 替身只应当见到一次请求。
			if n := len(hub.requests()); n != 1 {
				t.Errorf("不该跟随跳转或重试：%d 次请求", n)
			}
		})
	}
}

func TestRedeemKeyTicketRejectsBadSuccessBodies(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"不是 JSON", "<html>captive portal</html>", "不是预期的 JSON"},
		{"空对象", `{}`, "没有 Key"},
		{"Key 为空", `{"key":""}`, "没有 Key"},
		{"Key 只有空白", `{"key":"   "}`, "没有 Key"},
		{"Key 里有空白", `{"key":"key with space"}`, "空白或控制字符"},
		{"Key 里有换行", `{"key":"key\nline"}`, "空白或控制字符"},
		{"Key 是数字", `{"key":123}`, "不是预期的 JSON"},
		{"太长的 Key", `{"key":"` + strings.Repeat("k", maxKeyBytes+1) + `"}`, "太长了"},
		// Key 本身合法、只是响应体被塞得很大：体积上限要独立生效（换成别的服务或被中间人塞内容时不去解析它）。
		{"响应体太大", `{"key":"` + hubTestKey + `","pad":"` + strings.Repeat("x", maxKeyResponseBytes) + `"}`, "响应太大"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newFakeHub(t, false)
			hub.set(func(h *fakeHub) { h.body = tc.body })
			key, err := redeemKeyTicket(ctxShort(t), hub.srv.URL, testTicket, nil)
			if err == nil || key != "" || !errors.Is(err, sdkbridge.ErrKeyTicketDenied) {
				t.Fatalf("应当按「要人处理」拒绝：key=%q err=%v", key, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("拒绝的原因应当是 %q：%v", tc.want, err)
			}
			if strings.Contains(err.Error(), testTicket) {
				t.Error("错误信息回显了票据")
			}
		})
	}
	// 带多余字段、Key 前后有空白：照收。
	hub := newFakeHub(t, false)
	hub.set(func(h *fakeHub) {
		h.body = `{"key":"  ` + hubTestKey + `\n","expires_at":"2026-12-08T00:00:00Z","extra":{"a":1}}`
	})
	if key, err := redeemKeyTicket(ctxShort(t), hub.srv.URL, testTicket, nil); err != nil || key != hubTestKey {
		t.Errorf("多余字段与前后空白应当被容忍：key=%q err=%v", key, err)
	}
}

func TestRedeemKeyTicketNetworkFailures(t *testing.T) {
	// 连不上（端口没人听）：暂时的。
	_, err := redeemKeyTicket(ctxShort(t), "http://127.0.0.1:1", testTicket, nil)
	if !errors.Is(err, sdkbridge.ErrKeyTicketUnavailable) || strings.Contains(err.Error(), testTicket) {
		t.Errorf("连不上应当是暂时的失败且不含票据：%v", err)
	}
	// 超时：暂时的（用较短的上下文时限代替 15 秒）。
	hub := newFakeHub(t, false)
	hub.set(func(h *fakeHub) { h.delay = 5 * time.Second })
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	_, err = redeemKeyTicket(ctx, hub.srv.URL, testTicket, nil)
	if !errors.Is(err, sdkbridge.ErrKeyTicketUnavailable) || !strings.Contains(err.Error(), "超时") {
		t.Errorf("超时应当是暂时的失败：%v", err)
	}
	if time.Since(t0) > 4*time.Second {
		t.Errorf("没有按上下文时限返回：%v", time.Since(t0))
	}
	// 被取消：就是取消，不是失败。
	hub.set(func(h *fakeHub) { h.delay = 5 * time.Second })
	cctx, ccancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, ccancel)
	_, err = redeemKeyTicket(cctx, hub.srv.URL, testTicket, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("取消应当原样返回 context.Canceled：%v", err)
	}
	if f := sdkbridge.Classify(err); !f.Cancelled {
		t.Errorf("Classify 应当认作取消：%+v", f)
	}
}

func TestRedeemKeyTicketTLSUsesSystemRoots(t *testing.T) {
	hub := newFakeHub(t, true)
	// 默认客户端只信系统信任库：测试服务器的自签名证书不在里面 → 要人处理（装证书），且不会悄悄跳过校验。
	_, err := redeemKeyTicket(ctxShort(t), hub.srv.URL, testTicket, nil)
	if !errors.Is(err, sdkbridge.ErrKeyTicketDenied) || !strings.Contains(err.Error(), "TLS 证书") {
		t.Fatalf("自签名证书应当被拒绝并指路：%v", err)
	}
	if n := len(hub.requests()); n != 0 {
		t.Errorf("证书校验失败时不该把票据发出去：%d 次请求", n)
	}
	// 证书被信任（把测试服务器的证书交给客户端）：正常兑换。
	key, err := redeemKeyTicket(ctxShort(t), hub.srv.URL, testTicket, hub.srv.Client())
	if err != nil || key != hubTestKey {
		t.Errorf("信任证书之后应当成功：key=%q err=%v", key, err)
	}
}

func TestRedeemKeyTicketClientHardening(t *testing.T) {
	c := keyTicketClient()
	if c.Timeout != keyTicketTimeout || c.CheckRedirect == nil {
		t.Fatalf("客户端配置不对：%+v", c)
	}
	if err := c.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("不跟随跳转：%v", err)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok || !tr.DisableKeepAlives || tr.TLSClientConfig == nil || tr.TLSClientConfig.InsecureSkipVerify || tr.TLSClientConfig.MinVersion < 0x0303 {
		t.Errorf("传输层配置不对：%+v", tr)
	}
}

// ---------- 命令行与环境 ----------

func ticketArgs(extra ...string) []string {
	return append([]string{"-p", "--model", "composer-2", "--workspace", "/w", "--output-format", "stream-json"}, append(extra, "做点事")...)
}

func TestParseArgsKeyTicket(t *testing.T) {
	envOf := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	// 命令行。
	o, err := parseArgs(ticketArgs("--key-ticket", testTicket, "--key-url", "https://hub.example.com/"), envOf())
	if err != nil || o.keyTicket != testTicket || o.keyURL != "https://hub.example.com" {
		t.Fatalf("命令行：%+v %v", o, err)
	}
	// 环境变量；命令行盖过环境。
	env := envOf(envKeyTicket, otherTicket, envKeyURL, "https://env.example.com")
	o, err = parseArgs(ticketArgs(), env)
	if err != nil || o.keyTicket != otherTicket || o.keyURL != "https://env.example.com" {
		t.Fatalf("环境变量：%+v %v", o, err)
	}
	o, err = parseArgs(ticketArgs("--key-ticket="+testTicket, "--key-url=https://flag.example.com"), env)
	if err != nil || o.keyTicket != testTicket || o.keyURL != "https://flag.example.com" {
		t.Fatalf("命令行盖过环境：%+v %v", o, err)
	}
	// models 子命令同样接受。
	o, err = parseArgs([]string{"models", "--key-ticket", testTicket, "--key-url", "http://127.0.0.1:18775"}, envOf())
	if err != nil || o.cmd != cmdModels || o.keyTicket != testTicket || o.keyURL != "http://127.0.0.1:18775" {
		t.Fatalf("models：%+v %v", o, err)
	}
	// 只给地址：不算错，也没有票据。
	o, err = parseArgs(ticketArgs("--key-url", "https://hub.example.com"), envOf())
	if err != nil || o.keyTicket != "" {
		t.Fatalf("只给地址：%+v %v", o, err)
	}
	// 帮助与版本不做这些校验。
	if o, err = parseArgs([]string{"--help", "--key-ticket", "x"}, envOf()); err != nil || o.cmd != cmdHelp {
		t.Errorf("--help 不该校验票据：%+v %v", o, err)
	}
}

func TestParseArgsKeyTicketRejections(t *testing.T) {
	getenv := func(string) string { return "" }
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"票据没有地址", ticketArgs("--key-ticket", testTicket), "一起用"},
		{"票据太短", ticketArgs("--key-ticket", "short", "--key-url", "https://h.example.com"), "一次性票据"},
		{"票据里有空白", ticketArgs("--key-ticket", "has space inside 0123456789", "--key-url", "https://h.example.com"), "一次性票据"},
		{"地址是明文", ticketArgs("--key-ticket", testTicket, "--key-url", "http://hub.example.com"), "--key-url"},
		{"地址带查询串", ticketArgs("--key-ticket", testTicket, "--key-url", "https://hub.example.com/?t=1"), "--key-url"},
		{"地址带账号", ticketArgs("--key-ticket", testTicket, "--key-url", "https://u:p@hub.example.com"), "--key-url"},
		{"缺少值", []string{"models", "--key-ticket"}, "缺少值"},
	}
	for _, tc := range cases {
		_, err := parseArgs(tc.args, getenv)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s：应当报「%s」：%v", tc.name, tc.want, err)
			continue
		}
		var ae *argError
		if !errors.As(err, &ae) {
			t.Errorf("%s：应当是用法错误：%T", tc.name, err)
		}
		for _, secret := range []string{testTicket, "has space inside", "u:p@", "?t=1"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s：错误信息回显了 %q：%v", tc.name, secret, err)
			}
		}
	}
	// 拼错的参数名：错误信息不回显「=」之后的值（票据可能就在里面）。
	_, err := parseArgs(ticketArgs("--key-tiket="+testTicket), getenv)
	if err == nil || strings.Contains(err.Error(), testTicket) || !strings.Contains(err.Error(), "--key-tiket") {
		t.Errorf("拼错的参数应当被拒绝且不回显取值：%v", err)
	}
}

func TestShimCapabilitiesDeclareKeyTicket(t *testing.T) {
	var found bool
	for _, c := range shimCapabilities {
		found = found || c == "key-ticket-v1"
	}
	if !found {
		t.Errorf("垫片应当声明 key-ticket-v1：%v", shimCapabilities)
	}
	for _, want := range []string{"--key-ticket", "--key-url", envKeyTicket, envKeyURL} {
		if !strings.Contains(usageText, want) {
			t.Errorf("usage 文本里没有 %q", want)
		}
	}
}

// ---------- 端到端：垫片 + Hub 替身 + 假桥 ----------

func TestShimRedeemsTicketAndNeverLeaksKeyOrTicket(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	hub := newFakeHub(t, false)
	args := lab.hub("改一下 README", "--key-ticket", testTicket, "--key-url", hub.srv.URL)
	// 本机既有 Key 文件又有环境变量：给了票据就只用票据。
	over := map[string]string{"CURSOR_API_KEY": "key_LOCAL_ENV_SHOULD_NOT_BE_USED_0123456789"}
	p := lab.spawn(args, over)
	if code := p.wait(t, 60*time.Second); code != 0 {
		t.Fatalf("退出码 %d\nstdout:\n%s\nstderr:\n%s", code, p.out.String(), p.errb.String())
	}
	if n := len(hub.requests()); n != 1 {
		t.Errorf("Hub 应当恰好被兑换一次：%d", n)
	}
	start := lab.first("start")
	if start == nil {
		t.Fatal("假桥没有被启动")
	}
	// Key 默认不进桥的环境（只经请求参数）；假桥只记 apiKey 的长度：三把 Key（Hub 的、本机文件的、本机环境变量的）长度各不相同，
	// 长度对得上 Hub 的那把，就说明用的是兑换来的 Key。
	if start["keyInEnv"] != false {
		t.Errorf("Key 不该进桥的环境：%v", start["keyInEnv"])
	}
	create := lab.rpc("SdkAgentService/CreateAgent")
	if len(create) != 1 {
		t.Fatalf("应创建一个智能体：%v", create)
	}
	if got, _ := create[0]["options"].(map[string]any)["apiKey"].(string); got != fmt.Sprintf("<set len=%d>", len(hubTestKey)) {
		t.Errorf("应当用 Hub 兑换来的 Key（长度 %d）：%q", len(hubTestKey), got)
	}
	assertKeyAbsent(t, hubTestKey, map[string]string{"stdout": p.out.String(), "stderr": p.errb.String()}, lab.dir)
	assertKeyAbsent(t, testTicket, map[string]string{"stdout": p.out.String(), "stderr": p.errb.String()}, lab.dir)
	assertKeyAbsent(t, "key_LOCAL_ENV_SHOULD_NOT_BE_USED_0123456789", map[string]string{"stdout": p.out.String(), "stderr": p.errb.String()}, lab.dir)
	lab.bridgesGone()
}

func TestShimTicketFailuresExplainAndStartNothing(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		ticket     string
		wantCat    string
		wantCode   string
		wantInLine string
	}{
		{"票据被拒", 401, testTicket, "ActionRequiredError", "key_ticket_rejected", "票据被拒绝"},
		{"Hub 没有 Key", 404, testTicket, "ActionRequiredError", "key_ticket_rejected", "没有可取的 Key"},
		{"Hub 出错", 503, testTicket, "RetriableError", "unavailable", "HTTP 503"},
		{"限频", 429, testTicket, "RetriableError", "unavailable", "限制了取 Key 的频率"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newShimLab(t, fakebridge.Scenario{})
			hub := newFakeHub(t, false)
			hub.set(func(h *fakeHub) { h.status = tc.status })
			p := lab.spawn(lab.hub("x", "--key-ticket", tc.ticket, "--key-url", hub.srv.URL), nil)
			code := p.wait(t, 60*time.Second)
			if code != sdkbridge.ExitFailure {
				t.Fatalf("退出码应当是 1：%d\nstderr:\n%s", code, p.errb.String())
			}
			line := lastLine(p.errb.String())
			if !strings.HasPrefix(line, tc.wantCat+": ["+tc.wantCode+"]") || !strings.Contains(line, tc.wantInLine) {
				t.Errorf("stderr 末行不对：%q", line)
			}
			if strings.Contains(p.out.String()+p.errb.String(), tc.ticket) {
				t.Error("输出里出现了票据")
			}
			if recs := lab.records(); len(recs) != 0 {
				t.Errorf("取不到 Key 时不该启动桥：%v", recs)
			}
		})
	}
	// 本机有可用的 Key 文件也不退回：明确选择了 Hub 保管就报错，不悄悄换成本机的 Key。
	lab := newShimLab(t, fakebridge.Scenario{})
	hub := newFakeHub(t, false)
	hub.set(func(h *fakeHub) { h.status = 404 })
	p := lab.spawn(lab.hub("x", "--key-ticket", testTicket, "--key-url", hub.srv.URL), nil)
	if code := p.wait(t, 60*time.Second); code != sdkbridge.ExitFailure || len(lab.records()) != 0 {
		t.Errorf("不该退回本机的 Key 文件：code=%d records=%v\nstderr:\n%s", code, lab.records(), p.errb.String())
	}
}

func TestShimModelsAlsoRedeemsTicket(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	hub := newFakeHub(t, false)
	over := map[string]string{"RELAYMESH_SDK_KEY_FILE": ""} // 本机没有 Key：只有票据能让它跑
	p := lab.spawn([]string{"models", "--key-ticket", testTicket, "--key-url", hub.srv.URL}, over)
	if code := p.wait(t, 60*time.Second); code != 0 {
		t.Fatalf("退出码 %d\nstdout:\n%s\nstderr:\n%s", code, p.out.String(), p.errb.String())
	}
	if n := len(hub.requests()); n != 1 {
		t.Errorf("Hub 应当恰好被兑换一次：%d", n)
	}
	reqs := lab.rpc("SdkCursorService/ListModels")
	if len(reqs) == 0 {
		t.Fatal("没有 ListModels 请求")
	}
	if got, _ := reqs[0]["options"].(map[string]any)["apiKey"].(string); got != fmt.Sprintf("<set len=%d>", len(hubTestKey)) {
		t.Errorf("models 应当用 Hub 兑换来的 Key（长度 %d）：%q", len(hubTestKey), got)
	}
	assertKeyAbsent(t, hubTestKey, map[string]string{"stdout": p.out.String(), "stderr": p.errb.String()}, lab.dir)
	assertKeyAbsent(t, testTicket, map[string]string{"stdout": p.out.String(), "stderr": p.errb.String()}, lab.dir)
	lab.bridgesGone()
}

func TestShimBadTicketArgsAreUsageErrorsBeforeAnyNetwork(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	hub := newFakeHub(t, false)
	for name, extra := range map[string][]string{
		"票据没有地址": {"--key-ticket", testTicket},
		"明文远端地址": {"--key-ticket", testTicket, "--key-url", "http://hub.example.com"},
		"票据写法不对": {"--key-ticket", "short", "--key-url", hub.srv.URL},
	} {
		code, out, errb := lab.inproc(lab.hub("x", extra...), nil)
		if code != sdkbridge.ExitUsage {
			t.Errorf("%s：退出码应当是 2：%d\nstderr:\n%s", name, code, errb)
		}
		if strings.Contains(out+errb, testTicket) {
			t.Errorf("%s：输出里出现了票据", name)
		}
	}
	if n := len(hub.requests()); n != 0 {
		t.Errorf("参数不合法时不该联系 Hub：%d 次请求", n)
	}
}
