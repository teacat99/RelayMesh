package embedding

import (
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// 出站防护（SSRF）。
//
// 威胁：一个能改服务地址的人，让 Hub 去连本机 / 内网 / 云元数据服务，或者把已保存的密钥发给别人的服务。
// 对策分三层，缺一不可：
//  1. 地址校验（ParseBaseURL）：早报错、给用户看得懂的原因——但它只是体验，不是防线；
//  2. 拨号检查（guardControl）：在真正 connect 之前检查「DNS 解析之后的实际 IP」，所以域名重绑定、多 IP 轮询、重定向到内网都绕不过；
//  3. 密钥绑定主机（见 vault.go）：就算有人把地址改成自己的 https 服务，已保存的密钥也不会被送过去。
//
// 「允许 http 与内网地址」（Config.AllowPrivate）是显式的高级开关，打开后 1、2 放开，并且按环境变量走代理。

// errBlockedAddr 是被拨号钩子拒绝时的底层错误；客户端据此识别 KindBlocked。
var errBlockedAddr = errors.New("目标地址被禁止")

// blockedPrefixes 是 netip 的内置判断（回环 / 私网 / 链路本地 / 组播 / 未指定）之外还要挡的专用地址段。
var blockedPrefixes = mustPrefixes(
	"0.0.0.0/8",       // 「本网络」
	"100.64.0.0/10",   // 运营商级 NAT（共享地址空间），云上常用作内部网络
	"192.0.0.0/24",    // IETF 协议分配
	"192.0.2.0/24",    // 文档用 TEST-NET-1
	"198.18.0.0/15",   // 基准测试
	"198.51.100.0/24", // 文档用 TEST-NET-2
	"203.0.113.0/24",  // 文档用 TEST-NET-3
	"240.0.0.0/4",     // 保留（含广播 255.255.255.255）
	"::/8",            // IPv6 保留（含 IPv4 兼容地址 ::a.b.c.d；v4 映射地址先转成 v4 再判断，不走这里）
	"100::/64",        // IPv6 黑洞前缀
	"2001::/23",       // IETF 协议分配（含 Teredo 2001::/32：隧道地址里嵌着任意 IPv4）
	"2001:db8::/32",   // 文档用
	"3fff::/20",       // 文档用（RFC 9637）
	"fec0::/10",       // 站点本地（已弃用，历史上等同私网）
)

func mustPrefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

var (
	nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour   = netip.MustParsePrefix("2002::/16")
)

// blockedAddr 判断一个实际要连接的地址是否应被严格模式拒绝：只放行「全球单播」的公网地址。
func blockedAddr(a netip.Addr) bool {
	a = a.Unmap() // ::ffff:10.0.0.1 这类 v4 映射地址按 v4 判断
	if !a.IsValid() {
		return true
	}
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() || !a.IsGlobalUnicast() {
		return true
	}
	// NAT64（64:ff9b::/96）与 6to4（2002::/16）把一个 IPv4 地址嵌在里面：嵌着内网地址就挡，嵌着公网地址不误伤。
	// 必须排在下面的前缀表之前：64:ff9b:: 的首字节是 0x00，会被 ::/8 一并挡掉。
	if nat64Prefix.Contains(a) {
		b := a.As16()
		return blockedAddr(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
	}
	if sixToFour.Contains(a) {
		b := a.As16()
		return blockedAddr(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
	}
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// parseIPLiteral 解析地址里写的字面 IP（含 [::1] 与带 zone 的写法）；不是 IP 则 ok=false。
func parseIPLiteral(host string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return a.WithZone(""), true
}

// guardControl 是 net.Dialer.Control：连接建立之前由系统以「实际要连的 ip:port」调用，拒绝则连接不会发出。
func guardControl(network, address string, _ syscall.RawConn) error {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return errBlockedAddr
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return errBlockedAddr
	}
	if blockedAddr(ap.Addr()) {
		return &blockedError{addr: ap.Addr().Unmap().String()}
	}
	return nil
}

// newHTTPClient 按配置造一个只用于这一个服务的 HTTP 客户端。
//   - 严格模式（默认）：拨号时检查实际 IP；不读 HTTP(S)_PROXY（经代理时拨号的是代理，检查不到最终目标）；
//   - 宽松模式（AllowPrivate）：不检查，并按环境变量走代理；
//   - 两种模式都不跟随重定向（POST 被改写、密钥被转交都是不可接受的），重定向按失败处理。
func newHTTPClient(cfg Config) *http.Client {
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = DefaultTimeoutSeconds * time.Second
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
	}
	if cfg.AllowPrivate {
		tr.Proxy = http.ProxyFromEnvironment
	} else {
		dialer.Control = guardControl
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
