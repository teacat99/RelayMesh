package embedding

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBlockedAddrTable(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.8.9.10", "10.0.0.1", "10.255.255.255", "172.16.0.1", "172.31.255.255", "192.168.1.1",
		"169.254.169.254", "169.254.0.1", "100.64.0.1", "100.127.255.255", "0.0.0.0", "0.1.2.3",
		"224.0.0.1", "239.255.255.250", "255.255.255.255", "240.0.0.1", "192.0.0.8", "192.0.2.1",
		"198.18.0.1", "198.19.255.255", "198.51.100.7", "203.0.113.9",
		"::1", "::", "fe80::1", "fc00::1", "fd12:3456::1", "ff02::1",
		"::ffff:10.0.0.1", "::ffff:127.0.0.1", "::ffff:169.254.169.254",
		"::10.0.0.1", "::a00:1", // IPv4 兼容地址（已弃用）
		"64:ff9b::a00:1", "64:ff9b::7f00:1", // NAT64 嵌着 10.0.0.1 / 127.0.0.1
		"2002:a00:1::1", "2002:7f00:1::1", // 6to4 嵌着 10.0.0.1 / 127.0.0.1
		"2001::1", "2001:0:4136:e378:8000:63bf:3fff:fdd2", // Teredo
		"2001:db8::1", "3fff::1", "fec0::1", "100::1",
	}
	for _, s := range blocked {
		if !blockedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s 应当被拒绝", s)
		}
	}
	allowed := []string{
		"8.8.8.8", "1.1.1.1", "47.93.0.1", "100.63.255.255", "100.128.0.1", "172.15.255.255", "172.32.0.1", "192.167.1.1", "192.169.0.1",
		"198.17.255.255", "198.20.0.1", "223.255.255.255",
		"2606:4700:4700::1111", "2001:4860:4860::8888", "2400:3200::1", "2a00:1450:4001::1",
		"::ffff:8.8.8.8",
		"64:ff9b::808:808", // NAT64 嵌着 8.8.8.8：公网，不误伤
		"2002:808:808::1",  // 6to4 嵌着 8.8.8.8
		"2001:200::1",      // APNIC 的真实分配（紧挨着被挡的 2001::/23，不能误伤）
	}
	for _, s := range allowed {
		if blockedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s 是公网地址，不应被拒绝", s)
		}
	}
	if !blockedAddr(netip.Addr{}) {
		t.Errorf("无效地址必须拒绝")
	}
}

func TestParseIPLiteral(t *testing.T) {
	if a, ok := parseIPLiteral("127.0.0.1"); !ok || a.String() != "127.0.0.1" {
		t.Fatalf("v4 字面量应解析: %v %v", a, ok)
	}
	if a, ok := parseIPLiteral("fe80::1%eth0"); !ok || a.Zone() != "" {
		t.Fatalf("zone 应被去掉: %v %v", a, ok)
	}
	if _, ok := parseIPLiteral("example.com"); ok {
		t.Fatalf("域名不是字面 IP")
	}
}

func TestGuardControl(t *testing.T) {
	if err := guardControl("tcp", "8.8.8.8:443", nil); err != nil {
		t.Fatalf("公网地址应放行: %v", err)
	}
	if err := guardControl("tcp6", "[2606:4700:4700::1111]:443", nil); err != nil {
		t.Fatalf("公网 v6 应放行: %v", err)
	}
	for _, addr := range []string{"127.0.0.1:80", "10.0.0.1:443", "[::1]:443", "169.254.169.254:80"} {
		err := guardControl("tcp", addr, nil)
		var be *blockedError
		if !errors.As(err, &be) || !errors.Is(err, errBlockedAddr) {
			t.Fatalf("%s 应返回 blockedError: %v", addr, err)
		}
	}
	for _, network := range []string{"udp", "unix", "ip4", ""} {
		if err := guardControl(network, "8.8.8.8:443", nil); !errors.Is(err, errBlockedAddr) {
			t.Fatalf("网络类型 %q 不应放行: %v", network, err)
		}
	}
	if err := guardControl("tcp", "not-an-addr", nil); !errors.Is(err, errBlockedAddr) {
		t.Fatalf("解析不了的地址必须拒绝: %v", err)
	}
}

// countingServer 记录收到的请求数；strictClient 是默认（严格）配置的客户端。
func countingServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if h != nil {
			h(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func TestStrictClientBlocksLoopbackServer(t *testing.T) {
	srv, hits := countingServer(t, nil)
	cl := newHTTPClient(DefaultConfig())
	_, err := cl.Get(srv.URL)
	var be *blockedError
	if !errors.As(err, &be) {
		t.Fatalf("严格模式应在拨号时拒绝回环服务: %v", err)
	}
	if be.addr != "127.0.0.1" {
		t.Fatalf("应报告被拒绝的实际地址: %q", be.addr)
	}
	if hits.Load() != 0 {
		t.Fatalf("被拒绝的连接不应到达服务端，实际 %d 个请求", hits.Load())
	}
}

// 域名解析到回环地址：等价于 DNS 重绑定——地址校验（只看字面量）拦不住，拨号钩子必须拦。
func TestStrictClientBlocksHostnameResolvingToLoopback(t *testing.T) {
	srv, hits := countingServer(t, nil)
	u, _ := url.Parse(srv.URL)
	target := "http://localhost:" + u.Port() + "/"
	_, err := newHTTPClient(DefaultConfig()).Get(target)
	if !errors.Is(err, errBlockedAddr) {
		t.Fatalf("解析到回环的域名必须在拨号时被拦下: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("服务端不应收到请求")
	}
}

func TestRelaxedClientReachesLoopback(t *testing.T) {
	srv, hits := countingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	cfg := DefaultConfig()
	cfg.AllowPrivate = true
	resp, err := newHTTPClient(cfg).Get(srv.URL)
	if err != nil {
		t.Fatalf("允许内网时应能连上: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || hits.Load() != 1 {
		t.Fatalf("状态 %d，请求数 %d", resp.StatusCode, hits.Load())
	}
}

// 重定向一律不跟随：第二个地址收不到任何请求，Authorization 头也就不会被转交。
func TestClientDoesNotFollowRedirects(t *testing.T) {
	var gotAuth atomic.Value
	other, otherHits := countingServer(t, func(_ http.ResponseWriter, r *http.Request) { gotAuth.Store(r.Header.Get("Authorization")) })
	first, firstHits := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
	})
	cfg := DefaultConfig()
	cfg.AllowPrivate = true
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, first.URL, strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer sk-secret-value-123456")
	resp, err := newHTTPClient(cfg).Do(req)
	if err != nil {
		t.Fatalf("不跟随重定向时应直接拿到 3xx 响应: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("应收到 307，实际 %d", resp.StatusCode)
	}
	if firstHits.Load() != 1 || otherHits.Load() != 0 {
		t.Fatalf("第一个地址 1 次、第二个地址 0 次，实际 %d / %d", firstHits.Load(), otherHits.Load())
	}
	if v, _ := gotAuth.Load().(string); v != "" {
		t.Fatalf("Authorization 不得转交给重定向目标: %q", v)
	}
}

func TestProxyEnvironmentOnlyInRelaxedMode(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	strict := newHTTPClient(DefaultConfig()).Transport.(*http.Transport)
	if strict.Proxy != nil {
		t.Fatalf("严格模式不得使用代理环境变量（经代理时拨号检查看不到最终目标）")
	}
	cfg := DefaultConfig()
	cfg.AllowPrivate = true
	relaxed := newHTTPClient(cfg).Transport.(*http.Transport)
	if relaxed.Proxy == nil {
		t.Fatalf("宽松模式应按环境变量走代理")
	}
}

func TestHTTPClientHardening(t *testing.T) {
	cl := newHTTPClient(DefaultConfig())
	tr := cl.Transport.(*http.Transport)
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion < 0x0303 {
		t.Fatalf("TLS 最低版本应为 1.2")
	}
	if tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatalf("绝不跳过证书校验")
	}
	if cl.Timeout != DefaultTimeoutSeconds*1e9 {
		t.Fatalf("默认总超时应为 %d 秒: %v", DefaultTimeoutSeconds, cl.Timeout)
	}
	cfg := DefaultConfig()
	cfg.TimeoutSeconds = 7
	if got := newHTTPClient(cfg).Timeout.Seconds(); got != 7 {
		t.Fatalf("应使用配置的超时: %v", got)
	}
}
