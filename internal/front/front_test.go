package front

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---- 测试脚手架 ----

// logSink 收集前置门的日志行，测试里按内容断言。
type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (l *logSink) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logSink) has(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func (l *logSink) find(sub string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			return s
		}
	}
	return ""
}

func (l *logSink) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// upstream 是可以「晚点再起来」的假 Hub：先占一个地址再释放，需要时在同一地址上重新监听。
type upstream struct {
	t       *testing.T
	addr    string
	handler http.Handler
	hits    atomic.Int64

	mu  sync.Mutex
	srv *http.Server
}

// reserveAddr 挑一个回环地址交给「晚点再起来」的上游，并立刻释放（之后 start() 在同一地址重新监听）。
//
// 端口优先从内核自动分配（临时端口，Linux 默认 32768~60999）的范围之外挑。临时端口范围里，本机其他进程的
// Listen(":0") 与回环外连的源端口随时在抢：释放到重新监听之间有几百毫秒的空窗，被别人拿走并占住超过
// start() 的重试时间，就会一直 EADDRINUSE（整套回归里出现过一次；用一个持续占用临时端口的进程能复现，
// 30 次里约 2 次）。范围之外没有「自动分配」的竞争者，只有显式绑定同一个端口的进程才会撞上。
// 挑不到（范围里 200 次都被占）才退回内核分配，行为与旧版一致。
func reserveAddr(t *testing.T) string {
	t.Helper()
	for i := 0; i < 200; i++ {
		addr := fmt.Sprintf("127.0.0.1:%d", 20000+rand.IntN(10000))
		if l, err := net.Listen("tcp", addr); err == nil {
			_ = l.Close()
			return addr
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func newUpstream(t *testing.T, h http.Handler) *upstream {
	t.Helper()
	u := &upstream{t: t, addr: reserveAddr(t)}
	u.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		h.ServeHTTP(w, r)
	})
	t.Cleanup(u.stop)
	return u
}

func (u *upstream) start() {
	u.t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.srv != nil {
		return
	}
	var ln net.Listener
	var err error
	for i := 0; i < 50; i++ { // 端口刚释放，偶尔要重试
		if ln, err = net.Listen("tcp", u.addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		u.t.Fatalf("上游重新监听失败: %v", err)
	}
	u.srv = &http.Server{Handler: u.handler}
	go u.srv.Serve(ln)
}

func (u *upstream) stop() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.srv != nil {
		_ = u.srv.Close()
		u.srv = nil
	}
}

// startFront 起一个前置门（测试用的小间隔 / 小等待），返回它与对外地址。
func startFront(t *testing.T, up *upstream, hold time.Duration, mut func(*Options)) (*Front, *httptest.Server, *logSink) {
	t.Helper()
	sink := &logSink{}
	opts := Options{
		Upstream:     up.addr,
		DefaultHold:  hold,
		DialInterval: 10 * time.Millisecond,
		DialTimeout:  300 * time.Millisecond,
		Logf:         sink.logf,
	}
	if mut != nil {
		mut(&opts)
	}
	f, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(f)
	t.Cleanup(func() {
		srv.Close()
		f.Close()
	})
	return f, srv, sink
}

var noKeepAliveClient = &http.Client{
	Timeout:   15 * time.Second,
	Transport: &http.Transport{DisableKeepAlives: true, DisableCompression: true},
}

// doPost 不碰 *testing.T，可以放心在子 goroutine 里调用；主 goroutine 用下面的 post。
func doPost(url, path, body string, hdr map[string]string) (*http.Response, []byte, error) {
	req, err := http.NewRequest(http.MethodPost, url+path, strings.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := noKeepAliveClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b, nil
}

func post(t *testing.T, url, path, body string, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	resp, b, err := doPost(url, path, body, hdr)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

func get(t *testing.T, url, path string, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := noKeepAliveClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func waitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

func echoHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"method": r.Method,
			"host":   r.Host,
			"path":   r.URL.Path,
			"query":  r.URL.RawQuery,
			"body":   string(body),
			"xff":    r.Header.Get("X-Forwarded-For"),
			"xfp":    r.Header.Get("X-Forwarded-Proto"),
			"xfh":    r.Header.Get("X-Forwarded-Host"),
			"xri":    r.Header.Get("X-Real-IP"),
			"ae":     r.Header.Get("Accept-Encoding"),
			"cl":     r.ContentLength,
		})
	})
}

// ---- 正常转发 ----

func TestForwardsWhenUp(t *testing.T) {
	up := newUpstream(t, echoHandler())
	up.start()
	_, srv, _ := startFront(t, up, time.Second, nil)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp/tok-123?a=1&b=2", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Host = "hub.example.com"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "hub.example.com")
	req.Header.Set("X-Real-IP", "203.0.113.9")
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := noKeepAliveClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("状态码 %d", resp.StatusCode)
	}
	if got["host"] != "hub.example.com" {
		t.Errorf("Host 头被改写: %v", got["host"])
	}
	if got["path"] != "/mcp/tok-123" || got["query"] != "a=1&b=2" {
		t.Errorf("路径或查询串被改写: %v %v", got["path"], got["query"])
	}
	if got["body"] != `{"jsonrpc":"2.0","id":1,"method":"ping"}` {
		t.Errorf("请求体被改写: %v", got["body"])
	}
	if got["xfp"] != "https" || got["xfh"] != "hub.example.com" || got["xri"] != "203.0.113.9" {
		t.Errorf("X-Forwarded-Proto/Host 或 X-Real-IP 被改写: %v", got)
	}
	// X-Forwarded-For：保留原有链，末尾追加对端（这里是回环）。
	if got["xff"] != "203.0.113.9, 127.0.0.1" {
		t.Errorf("X-Forwarded-For 应是原链 + 对端，实际 %v", got["xff"])
	}
	if got["ae"] != "gzip" {
		t.Errorf("Accept-Encoding 应原样透传，实际 %v", got["ae"])
	}
	if resp.Header.Get("X-Relaymesh-Delayed-Ms") != "" {
		t.Errorf("没被按住的请求不应带延迟头")
	}
	if up.hits.Load() != 1 {
		t.Errorf("上游应恰好收到 1 次，实际 %d", up.hits.Load())
	}
}

func TestForwardsXFFWhenNoneProvided(t *testing.T) {
	up := newUpstream(t, echoHandler())
	up.start()
	_, srv, _ := startFront(t, up, time.Second, nil)
	_, b := get(t, srv.URL, "/x", nil)
	var got map[string]any
	_ = json.Unmarshal(b, &got)
	if got["xff"] != "127.0.0.1" {
		t.Errorf("没有原链时应写入对端 IP，实际 %v", got["xff"])
	}
}

// ---- 按住 → 送达 ----

func TestHoldsThenDeliversExactlyOnce(t *testing.T) {
	up := newUpstream(t, echoHandler())
	_, srv, sink := startFront(t, up, 3*time.Second, nil)

	const n = 20
	type result struct {
		code    int
		body    string
		delayed string
		elapsed time.Duration
		err     error
	}
	results := make(chan result, n)
	t0 := time.Now()
	for i := 0; i < n; i++ {
		go func(i int) {
			s := time.Now()
			resp, b, err := doPost(srv.URL, "/mcp", fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call"}`, i), nil)
			if err != nil {
				results <- result{err: err}
				return
			}
			results <- result{resp.StatusCode, string(b), resp.Header.Get("X-Relaymesh-Delayed-Ms"), time.Since(s), nil}
		}(i)
	}
	time.Sleep(400 * time.Millisecond)
	up.start()

	seen := map[string]bool{}
	for i := 0; i < n; i++ {
		r := <-results
		if r.err != nil {
			t.Fatalf("请求失败: %v", r.err)
		}
		if r.code != 200 {
			t.Fatalf("按住后应送达并返回 200，实际 %d：%s", r.code, r.body)
		}
		if r.elapsed < 350*time.Millisecond {
			t.Errorf("请求应被按住到上游起来，实际只用了 %s", r.elapsed)
		}
		if r.delayed == "" {
			t.Errorf("被按住过的请求应带 X-Relaymesh-Delayed-Ms 头")
		}
		var got struct{ Body string }
		_ = json.Unmarshal([]byte(r.body), &got)
		seen[got.Body] = true
	}
	if len(seen) != n {
		t.Errorf("每个请求应恰好送达一次且互不混淆：收到 %d 种不同请求体，期望 %d", len(seen), n)
	}
	if up.hits.Load() != n {
		t.Errorf("上游收到 %d 次请求，期望恰好 %d 次（不重放、不丢失）", up.hits.Load(), n)
	}
	if time.Since(t0) > 3*time.Second {
		t.Errorf("总耗时过长: %s", time.Since(t0))
	}
	waitFor(t, "汇总日志", 4*time.Second, func() bool { return sink.has("上游恢复") })
	line := sink.find("上游恢复")
	if !strings.Contains(line, fmt.Sprintf("送达 %d 个请求", n)) || !strings.Contains(line, "超时回执 0 个") {
		t.Errorf("汇总行不符合预期: %s", line)
	}
	if f := sink.all(); strings.Contains(f, "/mcp") {
		t.Errorf("日志里不应出现请求路径: %s", f)
	}
}

// ---- 超时回执 ----

func decodeJSON(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("不是合法 JSON: %v: %s", err, b)
	}
	return m
}

func TestHoldExpiryReceipts(t *testing.T) {
	up := newUpstream(t, echoHandler()) // 始终不启动
	_, srv, _ := startFront(t, up, 250*time.Millisecond, nil)

	t.Run("tools/call 数字 id", func(t *testing.T) {
		resp, b := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"x"}}`, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("状态码 %d", resp.StatusCode)
		}
		m := decodeJSON(t, b)
		if m["id"] != float64(7) || m["jsonrpc"] != "2.0" {
			t.Errorf("id / jsonrpc 回显错误: %v", m)
		}
		res := m["result"].(map[string]any)
		if res["isError"] != true {
			t.Errorf("应是 isError 结果: %v", res)
		}
		text := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if !strings.Contains(text, "升级中，约") || !strings.Contains(text, "秒后再试") || !strings.Contains(text, "本次调用未执行") {
			t.Errorf("回执正文不对: %s", text)
		}
		if resp.Header.Get("Retry-After") == "" {
			t.Errorf("应带 Retry-After")
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("Content-Type: %s", ct)
		}
	})

	t.Run("字符串 id 与大整数 id 原样回显", func(t *testing.T) {
		_, b := post(t, srv.URL, "/mcp/c/abc", `{"jsonrpc":"2.0","id":"call-9f","method":"tools/call"}`, nil)
		if !bytes.Contains(b, []byte(`"id":"call-9f"`)) {
			t.Errorf("字符串 id 未原样回显: %s", b)
		}
		_, b = post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":12345678901234567890,"method":"tools/call"}`, nil)
		if !bytes.Contains(b, []byte(`"id":12345678901234567890`)) {
			t.Errorf("大整数 id 被改写（精度丢失）: %s", b)
		}
		_, b = post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":null,"method":"tools/call"}`, nil)
		if !bytes.Contains(b, []byte(`"id":null`)) {
			t.Errorf("null id 未原样回显: %s", b)
		}
	})

	t.Run("ping 回空结果", func(t *testing.T) {
		resp, b := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":3,"method":"ping"}`, nil)
		m := decodeJSON(t, b)
		if resp.StatusCode != 200 || m["id"] != float64(3) {
			t.Fatalf("ping 回执不对: %d %s", resp.StatusCode, b)
		}
		if res, ok := m["result"].(map[string]any); !ok || len(res) != 0 || m["error"] != nil {
			t.Errorf("ping 应回空结果（否则客户端会判定失联）: %s", b)
		}
	})

	t.Run("通知回 202 无正文", func(t *testing.T) {
		resp, b := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil)
		if resp.StatusCode != http.StatusAccepted || len(b) != 0 {
			t.Errorf("通知应回 202 且无正文: %d %q", resp.StatusCode, b)
		}
		resp, b = post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":4,"result":{}}`, nil)
		if resp.StatusCode != http.StatusAccepted || len(b) != 0 {
			t.Errorf("客户端应答报文应回 202 且无正文: %d %q", resp.StatusCode, b)
		}
	})

	t.Run("其它方法回 JSON-RPC 错误", func(t *testing.T) {
		_, b := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, nil)
		m := decodeJSON(t, b)
		e, ok := m["error"].(map[string]any)
		if !ok || e["code"] != float64(-32000) || !strings.Contains(e["message"].(string), "升级中") || m["id"] != float64(1) {
			t.Errorf("initialize 应回带原 id 的 JSON-RPC 错误: %s", b)
		}
	})

	t.Run("批量报文逐条回执、通知不回", func(t *testing.T) {
		resp, b := post(t, srv.URL, "/mcp", `[{"jsonrpc":"2.0","id":1,"method":"tools/call"},{"jsonrpc":"2.0","method":"notifications/x"},{"jsonrpc":"2.0","id":"p","method":"ping"}]`, nil)
		var arr []map[string]any
		if err := json.Unmarshal(b, &arr); err != nil || resp.StatusCode != 200 {
			t.Fatalf("批量回执应是数组: %d %s", resp.StatusCode, b)
		}
		if len(arr) != 2 || arr[0]["id"] != float64(1) || arr[1]["id"] != "p" {
			t.Errorf("批量回执条数 / id 不对: %s", b)
		}
	})

	t.Run("请求体不是合法 JSON", func(t *testing.T) {
		resp, b := post(t, srv.URL, "/mcp", `not json`, nil)
		m := decodeJSON(t, b)
		if resp.StatusCode != 503 || m["id"] != nil || m["error"] == nil {
			t.Errorf("无法确定 id 时应回 503 + id:null 的错误: %d %s", resp.StatusCode, b)
		}
	})

	t.Run("MCP 的 GET（SSE 通道）回 503", func(t *testing.T) {
		resp, _ := get(t, srv.URL, "/mcp", map[string]string{"Accept": "text/event-stream"})
		if resp.StatusCode != 503 || resp.Header.Get("Retry-After") == "" {
			t.Errorf("状态码 %d / Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
		}
	})

	t.Run("网页回 HTML 自动刷新页", func(t *testing.T) {
		resp, b := get(t, srv.URL, "/", map[string]string{"Accept": "text/html,application/xhtml+xml"})
		if resp.StatusCode != 503 || !strings.Contains(string(b), `http-equiv="refresh"`) || !strings.Contains(string(b), "升级中") {
			t.Errorf("网页应得到自动刷新的提示页: %d %s", resp.StatusCode, b)
		}
	})

	t.Run("API 回 JSON", func(t *testing.T) {
		resp, b := get(t, srv.URL, "/api/v1/auth/status", map[string]string{"Accept": "*/*"})
		m := decodeJSON(t, b)
		if resp.StatusCode != 503 || m["error"] != "upgrading" || m["retry_after_seconds"] == nil {
			t.Errorf("API 应回 503 JSON: %d %s", resp.StatusCode, b)
		}
	})

	t.Run("WebSocket 握手回 503", func(t *testing.T) {
		resp, _ := get(t, srv.URL, "/api/v1/terminal/ws", map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"})
		if resp.StatusCode != 503 {
			t.Errorf("状态码 %d", resp.StatusCode)
		}
	})

	// 关键：回执之后即使上游起来了，也绝不能把先前超时的请求补发过去。
	up.start()
	time.Sleep(200 * time.Millisecond)
	if up.hits.Load() != 0 {
		t.Errorf("超时回执过的请求不得再送达上游，上游却收到了 %d 次", up.hits.Load())
	}
}

func TestHoldZeroRepliesImmediately(t *testing.T) {
	up := newUpstream(t, echoHandler())
	f, srv, _ := startFront(t, up, time.Second, nil)
	f.hold.Store(0) // Options.DefaultHold<=0 表示「没设」，0 秒要经配置文件 / 设置下发；这里直接设生效值
	s := time.Now()
	resp, b := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`, nil)
	if d := time.Since(s); d > 400*time.Millisecond {
		t.Errorf("等待时长为 0 应立即回执，实际 %s", d)
	}
	if resp.StatusCode != 200 || !bytes.Contains(b, []byte("升级中")) {
		t.Errorf("回执不对: %d %s", resp.StatusCode, b)
	}
}

// ---- 配置文件 ----

func TestConfigReload(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/front/config.json"
	up := newUpstream(t, echoHandler())
	f, _, sink := startFront(t, up, 7*time.Second, func(o *Options) {
		o.ConfigPath = path
		o.PollInterval = 20 * time.Millisecond
	})
	if f.CurrentHold() != 7*time.Second {
		t.Fatalf("配置文件缺失时应取默认值，实际 %s", f.CurrentHold())
	}
	if !sink.has("没有配置文件") {
		t.Errorf("应记一条没有配置文件的日志")
	}

	if err := WriteConfig(path, Config{HoldSeconds: 45}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "改为 45 秒", 2*time.Second, func() bool { return f.CurrentHold() == 45*time.Second })

	if err := WriteConfig(path, Config{HoldSeconds: 0}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "改为 0 秒", 2*time.Second, func() bool { return f.CurrentHold() == 0 })

	// 内容损坏：保留上一次有效值
	if err := writeRaw(path, "{损坏"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if f.CurrentHold() != 0 {
		t.Errorf("配置损坏时应保留上一次有效值，实际 %s", f.CurrentHold())
	}
	if !sink.has("配置文件读取失败") {
		t.Errorf("配置损坏应记日志")
	}

	// 超上限被收敛
	if err := writeRaw(path, `{"hold_seconds": 9999}`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "收敛到上限", 2*time.Second, func() bool { return f.CurrentHold() == MaxHoldSeconds*time.Second })

	// 文件删除：回到默认值
	if err := removeFile(path); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "回到默认值", 2*time.Second, func() bool { return f.CurrentHold() == 7*time.Second })
}

func TestConfigChangeAppliesToNewRequests(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/config.json"
	up := newUpstream(t, echoHandler())
	f, srv, _ := startFront(t, up, 5*time.Second, func(o *Options) {
		o.ConfigPath = path
		o.PollInterval = 20 * time.Millisecond
	})
	if err := WriteConfig(path, Config{HoldSeconds: 0}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "改为 0 秒", 2*time.Second, func() bool { return f.CurrentHold() == 0 })
	s := time.Now()
	resp, _ := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`, nil)
	if d := time.Since(s); d > 400*time.Millisecond || resp.StatusCode != 200 {
		t.Errorf("设置改为 0 后新请求应立即回执: %s %d", d, resp.StatusCode)
	}
}

// ---- 客户端断开、并发上限 ----

func TestClientDisconnectStopsHolding(t *testing.T) {
	up := newUpstream(t, echoHandler())
	f, srv, _ := startFront(t, up, 10*time.Second, nil)
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`))
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := noKeepAliveClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
	}()
	waitFor(t, "请求被按住", 2*time.Second, func() bool { return f.Held() == 1 })
	cancel()
	<-done
	waitFor(t, "按住数归零", 2*time.Second, func() bool { return f.Held() == 0 })
	// 随后上游起来：被放弃的请求不得再送达
	up.start()
	time.Sleep(200 * time.Millisecond)
	if up.hits.Load() != 0 {
		t.Errorf("已断开的请求不得送达上游，实际收到 %d 次", up.hits.Load())
	}
}

func TestMaxHeldCap(t *testing.T) {
	up := newUpstream(t, echoHandler())
	f, srv, _ := startFront(t, up, 3*time.Second, func(o *Options) { o.MaxHeld = 2 })
	for i := 0; i < 2; i++ {
		go doPost(srv.URL, "/mcp", fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call"}`, i), nil)
	}
	waitFor(t, "两个请求被按住", 2*time.Second, func() bool { return f.Held() == 2 })
	s := time.Now()
	resp, b := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":99,"method":"tools/call"}`, nil)
	if d := time.Since(s); d > 600*time.Millisecond {
		t.Errorf("超过并发上限的请求应立即回执，实际等了 %s", d)
	}
	if resp.StatusCode != 200 || !bytes.Contains(b, []byte(`"id":99`)) {
		t.Errorf("回执不对: %d %s", resp.StatusCode, b)
	}
	up.start() // 放行前两个，避免清理时它们还在等
	waitFor(t, "按住数归零", 3*time.Second, func() bool { return f.Held() == 0 })
}

// ---- 流式 / 升级 / 压缩透传 ----

func TestSSEPassthroughStreams(t *testing.T) {
	release := make(chan struct{})
	up := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		fl := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: first\n\n")
		fl.Flush()
		<-release
		_, _ = io.WriteString(w, "data: second\n\n")
		fl.Flush()
	}))
	up.start()
	_, srv, _ := startFront(t, up, time.Second, nil)

	resp, err := noKeepAliveClient.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 64)
	got := make(chan string, 1)
	go func() {
		n, _ := resp.Body.Read(buf)
		got <- string(buf[:n])
	}()
	select {
	case s := <-got:
		if !strings.Contains(s, "first") {
			t.Fatalf("首个事件内容不对: %q", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("上游尚未结束时就应当收到首个事件（流式透传）")
	}
	close(release)
}

func TestWebSocketUpgradePassthrough(t *testing.T) {
	up := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "not ws", 400)
			return
		}
		hj := w.(http.Hijacker)
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_ = rw.Flush()
		// 之后做字节回显
		buf := make([]byte, 128)
		n, _ := rw.Read(buf)
		_, _ = rw.Write(append([]byte("echo:"), buf[:n]...))
		_ = rw.Flush()
	}))
	up.start()
	_, srv, _ := startFront(t, up, time.Second, nil)

	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(conn, "GET /api/v1/terminal/ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
	br := bufioReader(conn)
	status, _ := br.ReadString('\n')
	if !strings.Contains(status, "101") {
		t.Fatalf("握手应返回 101，实际 %q", status)
	}
	for { // 读完响应头
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}
	_, _ = io.WriteString(conn, "hello")
	out := make([]byte, 64)
	n, err := br.Read(out)
	if err != nil || string(out[:n]) != "echo:hello" {
		t.Fatalf("升级后的双向字节流应畅通: %q %v", out[:n], err)
	}
}

func TestGzipPassesThroughUntouched(t *testing.T) {
	var raw bytes.Buffer
	zw := gzip.NewWriter(&raw)
	_, _ = zw.Write([]byte(strings.Repeat("RelayMesh ", 200)))
	_ = zw.Close()
	want := raw.Bytes()
	up := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(want)
	}))
	up.start()
	_, srv, _ := startFront(t, up, time.Second, nil)
	// 故意不带 Accept-Encoding：若前置门的 Transport 自己加上 gzip 协商，就会把响应解压后再转给客户端（这正是要防的）。
	resp, b := get(t, srv.URL, "/", nil)
	if resp.Header.Get("Content-Encoding") != "gzip" || !bytes.Equal(b, want) {
		t.Errorf("gzip 响应应原样透传（不解压不重压）：CE=%q 长度 %d / %d", resp.Header.Get("Content-Encoding"), len(b), len(want))
	}
}

// ---- 请求体缓存边界 ----

func TestLargeBodyStreamsUnbuffered(t *testing.T) {
	var gotSum atomic.Value
	up := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := sha256.New()
		n, _ := io.Copy(h, r.Body)
		gotSum.Store(fmt.Sprintf("%d:%x", n, h.Sum(nil)))
		w.WriteHeader(200)
	}))
	up.start()
	_, srv, _ := startFront(t, up, time.Second, func(o *Options) { o.MaxBufferedBody = 1024 })

	payload := bytes.Repeat([]byte("0123456789abcdef"), 4096) // 64 KiB，远超缓存上限
	want := fmt.Sprintf("%d:%x", len(payload), sha256.Sum256(payload))
	resp, _ := post(t, srv.URL, "/mcp", string(payload), nil)
	if resp.StatusCode != 200 {
		t.Fatalf("状态码 %d", resp.StatusCode)
	}
	if gotSum.Load() != want {
		t.Errorf("超过缓存上限的请求体应完整、无损地流式转发：got %v want %s", gotSum.Load(), want)
	}
}

func TestLargeBodyExpiryFallsBackToNullIDError(t *testing.T) {
	up := newUpstream(t, echoHandler())
	_, srv, _ := startFront(t, up, 150*time.Millisecond, func(o *Options) { o.MaxBufferedBody = 64 })
	body := `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"pad":"` + strings.Repeat("x", 500) + `"}}`
	resp, b := post(t, srv.URL, "/mcp", body, nil)
	m := decodeJSON(t, b)
	if resp.StatusCode != 503 || m["id"] != nil || m["error"] == nil {
		t.Errorf("没缓存的大请求超时只能回 503 + id:null 的错误: %d %s", resp.StatusCode, b)
	}
}

// ---- 连接建立后被掐断 ----

// resetHandler 接下连接后不回响应直接断开，模拟升级切换时旧 Hub 在收到请求后被停掉。
func resetHandler(resets *atomic.Int64, failFirst int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if resets.Add(1) <= failFirst {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "ok")
	})
}

func TestMidFlightResetGivesInterruptedReceiptForMCP(t *testing.T) {
	var cnt atomic.Int64
	up := newUpstream(t, resetHandler(&cnt, 1<<30))
	up.start()
	_, srv, _ := startFront(t, up, time.Second, nil)
	resp, b := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":9,"method":"tools/call"}`, nil)
	m := decodeJSON(t, b)
	if resp.StatusCode != 200 || m["id"] != float64(9) {
		t.Fatalf("应回带原 id 的回执: %d %s", resp.StatusCode, b)
	}
	text := m["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "可能已执行") || strings.Contains(text, "未执行") {
		t.Errorf("已送出的请求被掐断，不能声称「未执行」: %s", text)
	}
	if cnt.Load() != 1 {
		t.Errorf("带请求体的调用不得重发，上游收到 %d 次", cnt.Load())
	}
}

func TestIdempotentGetIsReplayedAfterReset(t *testing.T) {
	var cnt atomic.Int64
	up := newUpstream(t, resetHandler(&cnt, 2))
	up.start()
	_, srv, _ := startFront(t, up, 3*time.Second, nil)
	resp, b := get(t, srv.URL, "/api/v1/auth/status", nil)
	if resp.StatusCode != 200 || string(b) != "ok" {
		t.Fatalf("GET 在连接被掐断后应自动重试直到成功: %d %q", resp.StatusCode, b)
	}
	if cnt.Load() != 3 {
		t.Errorf("上游应收到 3 次（前 2 次被掐断），实际 %d", cnt.Load())
	}
}

func TestNonIdempotentPostToWebIsNotReplayed(t *testing.T) {
	var cnt atomic.Int64
	up := newUpstream(t, resetHandler(&cnt, 1<<30))
	up.start()
	_, srv, _ := startFront(t, up, time.Second, nil)
	resp, _ := post(t, srv.URL, "/api/v1/sessions", `{"a":1}`, nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("网页 POST 被掐断应回 502: %d", resp.StatusCode)
	}
	if cnt.Load() != 1 {
		t.Errorf("POST 不得重发，上游收到 %d 次", cnt.Load())
	}
}

// ---- 重试建议 ----

func TestRetryHint(t *testing.T) {
	up := newUpstream(t, echoHandler())
	f, _, _ := startFront(t, up, time.Second, func(o *Options) { o.DefaultRetryHint = 15 * time.Second })

	if got := f.retryHint(); got != 15*time.Second {
		t.Errorf("没有历史时应取默认建议 15s，实际 %s", got)
	}
	f.mu.Lock()
	f.history = []time.Duration{10 * time.Second, 30 * time.Second, 20 * time.Second}
	f.mu.Unlock()
	if got := f.retryHint(); got != 20*time.Second {
		t.Errorf("应取历史中位数 20s，实际 %s", got)
	}
	f.mu.Lock()
	f.cur = &outage{start: time.Now().Add(-5 * time.Second)}
	f.mu.Unlock()
	if got := f.retryHint(); got < 14*time.Second || got > 16*time.Second {
		t.Errorf("已过 5s 应剩约 15s，实际 %s", got)
	}
	f.mu.Lock()
	f.cur = &outage{start: time.Now().Add(-19*time.Second - 500*time.Millisecond)}
	f.mu.Unlock()
	if got := f.retryHint(); got != 3*time.Second {
		t.Errorf("快到预计时间时至少建议 3s，实际 %s", got)
	}
	f.mu.Lock()
	f.cur = &outage{start: time.Now().Add(-60 * time.Second)}
	f.mu.Unlock()
	if got := f.retryHint(); got != 15*time.Second {
		t.Errorf("超过预计时长仍未恢复，应退回默认建议 15s，实际 %s", got)
	}
}

func TestRetrySecondsRoundsUp(t *testing.T) {
	cases := map[time.Duration]int{0: 1, time.Millisecond: 1, time.Second: 1, 1100 * time.Millisecond: 2, 15 * time.Second: 15}
	for d, want := range cases {
		if got := retrySeconds(d); got != want {
			t.Errorf("retrySeconds(%s)=%d 期望 %d", d, got, want)
		}
	}
}

// ---- 配置文件读写 ----

func TestConfigNormalizeReadWrite(t *testing.T) {
	for in, want := range map[int]int{-5: DefaultHoldSeconds, -1: DefaultHoldSeconds, 0: 0, 30: 30, 120: 120, 121: 120, 100000: 120} {
		if got := NormalizeHold(in); got != want {
			t.Errorf("NormalizeHold(%d)=%d 期望 %d", in, got, want)
		}
	}
	dir := t.TempDir()
	p := dir + "/a/b/config.json"
	if err := WriteConfig(p, Config{HoldSeconds: 999}); err != nil {
		t.Fatal(err)
	}
	c, err := ReadConfig(p)
	if err != nil || c.HoldSeconds != MaxHoldSeconds || c.UpdatedAt == "" {
		t.Fatalf("读回不对: %+v %v", c, err)
	}
	if err := writeRaw(p, `{}`); err != nil {
		t.Fatal(err)
	}
	if c, err := ReadConfig(p); err != nil || c.HoldSeconds != DefaultHoldSeconds {
		t.Errorf("缺少 hold_seconds 应视为没设过取默认值: %+v %v", c, err)
	}
	if err := writeRaw(p, `{"hold_seconds": 0, "future_field": true}`); err != nil {
		t.Fatal(err)
	}
	if c, err := ReadConfig(p); err != nil || c.HoldSeconds != 0 {
		t.Errorf("hold_seconds=0 是合法设置（立即回执），未知字段应被忽略: %+v %v", c, err)
	}
	if err := writeRaw(p, `{bad`); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadConfig(p); err == nil {
		t.Errorf("损坏的 JSON 应报错")
	}
	if _, err := ReadConfig(dir + "/nope.json"); err == nil {
		t.Errorf("文件不存在应报错")
	}
	if err := WriteConfig("", Config{}); err == nil {
		t.Errorf("路径为空应报错")
	}
	fi, err := statFile(dir + "/a/b/config.json")
	if err != nil || fi&0o044 != 0o044 {
		t.Errorf("配置文件应对所有人可读（前置门容器可能是另一个用户）: %o %v", fi, err)
	}
}

func TestNewRequiresUpstream(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Errorf("缺少上游地址应报错")
	}
}
