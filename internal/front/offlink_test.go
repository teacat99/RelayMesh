package front

import (
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 「网络外地址」守卫（#341 本机实验室的发现）：Hub 容器停掉后，容器网络里的名字会被 Docker 内置 DNS 转给外部 DNS，
// 个别网络（运营商劫持、代理软件的 fake-IP）会为任何名字返回一个连得上的假地址。前置门若真去连，请求就发给了
// 一个根本不是 Hub 的东西、随即被掐断：既没有按住，又让客户端看到「可能已执行」。守卫在发起连接之前就拒绝这类地址。

// nameUpstream 把假 Hub 的 127.0.0.1:port 改写成 localhost:port —— 上游写成「名字」，守卫才会生效。
func nameUpstream(up *upstream) string {
	_, port, _ := net.SplitHostPort(up.addr)
	return "localhost:" + port
}

func TestOfflinkGuardHoldsInsteadOfConnectingToFakeHub(t *testing.T) {
	up := newUpstream(t, echoHandler())
	up.start() // Hub 其实在跑；但名字解析出的地址被判为「不在直连网络里」，就不该去连
	_, srv, sink := startFront(t, up, 400*time.Millisecond, func(o *Options) {
		o.Upstream = nameUpstream(up)
		o.onLink = func(netip.Addr) bool { return false }
	})

	t0 := time.Now()
	_, b := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"x"}}`, nil)
	waited := time.Since(t0)

	if !strings.Contains(string(b), "升级中，约") || !strings.Contains(string(b), "本次调用未执行") {
		t.Fatalf("应等满时长后回「升级中」回执（而不是「可能已执行」）: %s", b)
	}
	if waited < 350*time.Millisecond {
		t.Errorf("应被按住到时长用完，实际只等了 %s", waited)
	}
	if n := up.hits.Load(); n != 0 {
		t.Errorf("假地址不能被连上：上游收到了 %d 个请求", n)
	}
	if !sink.has("不在本机直连的网络里") {
		t.Errorf("应当留一条说明原因的日志: %s", sink.all())
	}
}

func TestOfflinkGuardAllowsOnLinkAddress(t *testing.T) {
	up := newUpstream(t, echoHandler())
	up.start()
	_, srv, _ := startFront(t, up, 400*time.Millisecond, func(o *Options) {
		o.Upstream = nameUpstream(up)
		o.onLink = func(netip.Addr) bool { return true }
	})
	resp, b := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"method":"POST"`) {
		t.Fatalf("在直连网络里的地址应当正常转发: %d %s", resp.StatusCode, b)
	}
	if n := up.hits.Load(); n != 1 {
		t.Errorf("上游应恰好收到 1 个请求，实际 %d", n)
	}
}

func TestOfflinkGuardSkippedForIPLiteral(t *testing.T) {
	up := newUpstream(t, echoHandler())
	up.start()
	_, srv, _ := startFront(t, up, 400*time.Millisecond, func(o *Options) {
		// 上游是 IP 字面量（操作者明确指定的地址）：不做检查，哪怕注入的判断说「不在网络里」。
		o.onLink = func(netip.Addr) bool { return false }
	})
	resp, _ := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`, nil)
	if resp.StatusCode != 200 || up.hits.Load() != 1 {
		t.Fatalf("IP 字面量的上游不应被守卫拦下: %d hits=%d", resp.StatusCode, up.hits.Load())
	}
}

func TestAllowOfflinkOptionDisablesGuard(t *testing.T) {
	up := newUpstream(t, echoHandler())
	up.start()
	_, srv, _ := startFront(t, up, 400*time.Millisecond, func(o *Options) {
		o.Upstream = nameUpstream(up)
		o.AllowOfflink = true
		o.onLink = func(netip.Addr) bool { return false }
	})
	resp, _ := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`, nil)
	if resp.StatusCode != 200 || up.hits.Load() != 1 {
		t.Fatalf("AllowOfflink 应关掉守卫: %d hits=%d", resp.StatusCode, up.hits.Load())
	}
}

func TestOfflinkGuardKeepsHoldingUntilAddressIsOnLink(t *testing.T) {
	up := newUpstream(t, echoHandler())
	up.start()
	var onLink atomic.Bool // 先「不在网络里」（名字还在被转发出去），150ms 后 Hub 回来、名字解析回直连网络
	_, srv, _ := startFront(t, up, 5*time.Second, func(o *Options) {
		o.Upstream = nameUpstream(up)
		o.onLink = func(netip.Addr) bool { return onLink.Load() }
	})
	time.AfterFunc(150*time.Millisecond, func() { onLink.Store(true) })

	t0 := time.Now()
	resp, b := post(t, srv.URL, "/mcp", `{"jsonrpc":"2.0","id":2,"method":"tools/call"}`, nil)
	waited := time.Since(t0)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"method":"POST"`) {
		t.Fatalf("地址回到直连网络后应当送达: %d %s", resp.StatusCode, b)
	}
	if waited < 140*time.Millisecond || waited > 3*time.Second {
		t.Errorf("应被按住约 150ms 后送达，实际 %s", waited)
	}
	if n := up.hits.Load(); n != 1 {
		t.Errorf("恰好送达一次，实际 %d", n)
	}
	if resp.Header.Get("X-Relaymesh-Delayed-Ms") == "" {
		t.Errorf("被按住后送达的响应应带 X-Relaymesh-Delayed-Ms")
	}
}

func TestPrefixesOfAndContain(t *testing.T) {
	mustCIDR := func(s string) *net.IPNet {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip // InterfaceAddrs 返回的是「接口地址 + 掩码」，不是网络号
		return n
	}
	v4 := mustCIDR("192.168.240.2/20")
	// Linux 上 IPv4 地址是 16 字节写法 + 4 字节掩码；再造一个 16 字节掩码的写法，两种都要认。
	v4mapped := &net.IPNet{IP: net.ParseIP("10.8.0.5").To16(), Mask: net.CIDRMask(96+16, 128)}
	v6 := mustCIDR("fd00:1234::7/64")
	ps := prefixesOf([]net.Addr{v4, v4mapped, v6, &net.UnixAddr{Name: "x", Net: "unix"}})
	if len(ps) != 3 {
		t.Fatalf("应得到 3 个网段（非 IPNet 的忽略）: %v", ps)
	}

	cases := []struct {
		ip   string
		want bool
	}{
		{"192.168.240.2", true},
		{"192.168.255.254", true},  // /20 的末尾
		{"192.168.239.255", false}, // /20 之外
		{"198.18.0.168", false},    // fake-IP 段，不在容器的网络里
		{"10.8.200.1", true},       // 4in6 掩码还原后是 10.8.0.0/16
		{"10.9.0.1", false},
		{"fd00:1234::99", true},
		{"fd00:1235::1", false},
	}
	for _, c := range cases {
		if got := prefixesContain(ps, netip.MustParseAddr(c.ip)); got != c.want {
			t.Errorf("%s 在直连网络里 = %v，应为 %v", c.ip, got, c.want)
		}
	}
}

func TestOnLinkAddrDefaults(t *testing.T) {
	f, err := New(Options{Upstream: "relaymesh:18775", Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !f.guardLink {
		t.Fatal("上游是名字，默认应启用守卫")
	}
	for _, ip := range []string{"127.0.0.1", "127.1.2.3", "::1"} {
		if !f.onLinkAddr(netip.MustParseAddr(ip)) {
			t.Errorf("回环地址 %s 永远算在直连网络里", ip)
		}
	}
	// 本机真实网卡上的地址当然在直连网络里。
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLoopback() && !ipn.IP.IsLinkLocalUnicast() {
			ip, _ := netip.AddrFromSlice(ipn.IP)
			if !f.onLinkAddr(ip.Unmap()) {
				t.Errorf("本机网卡地址 %s 应当算在直连网络里", ipn.IP)
			}
			break
		}
	}
	// 文档保留的测试网段不可能挂在本机网卡上。
	if f.onLinkAddr(netip.MustParseAddr("203.0.113.77")) && !hasAddrIn("203.0.113.0/24") {
		t.Error("203.0.113.77 不在任何直连网段里，应被判为网络外地址")
	}
}

func hasAddrIn(cidr string) bool {
	_, n, _ := net.ParseCIDR(cidr)
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && n.Contains(ipn.IP) {
			return true
		}
	}
	return false
}

func TestGuardLinkDecidedByUpstreamForm(t *testing.T) {
	cases := []struct {
		upstream string
		allow    bool
		want     bool
	}{
		{"relaymesh:18775", false, true},
		{"hub.internal:18775", false, true},
		{"127.0.0.1:18775", false, false},
		{"10.1.2.3:18775", false, false},
		{"[::1]:18775", false, false},
		{"relaymesh:18775", true, false},
	}
	for _, c := range cases {
		f, err := New(Options{Upstream: c.upstream, AllowOfflink: c.allow, Logf: func(string, ...any) {}})
		if err != nil {
			t.Fatal(err)
		}
		if f.guardLink != c.want {
			t.Errorf("上游 %s（allow=%v）：guardLink = %v，应为 %v", c.upstream, c.allow, f.guardLink, c.want)
		}
		f.Close()
	}
}

func TestOfflinkErrorMessage(t *testing.T) {
	e := &offLinkError{ip: netip.MustParseAddr("198.18.0.168")}
	if !strings.Contains(e.Error(), "198.18.0.168") || !strings.Contains(e.Error(), "不在本机直连的网络里") {
		t.Errorf("错误信息不对: %s", e.Error())
	}
}
