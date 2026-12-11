package main

import (
	"bufio"
	"crypto/tls"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// #366 H3：Hub 对外 HTTP / HTTPS 服务的统一参数。常驻服务与 stdio 直驱共用 newHubServer，参数写在一处。
func TestNewHubServer_Limits(t *testing.T) {
	srv := newHubServer("127.0.0.1:0", http.NotFoundHandler(), nil)
	if srv.ReadHeaderTimeout != serverReadHeaderTimeout || srv.ReadHeaderTimeout <= 0 {
		t.Fatalf("应设置读请求头期限（防慢速发头占连接），实际 %v", srv.ReadHeaderTimeout)
	}
	if srv.ReadHeaderTimeout >= srv.ReadTimeout {
		t.Fatalf("读请求头期限 %v 应短于整体读期限 %v", srv.ReadHeaderTimeout, srv.ReadTimeout)
	}
	if srv.ReadTimeout != serverReadTimeout || srv.WriteTimeout != serverWriteTimeout || srv.IdleTimeout != serverIdleTimeout {
		t.Fatalf("读 / 写 / 空闲期限应取统一常量：%v %v %v", srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes != serverMaxHeaderBytes || srv.MaxHeaderBytes >= http.DefaultMaxHeaderBytes {
		t.Fatalf("请求头总大小上限应小于 Go 默认的 1 MiB，实际 %d", srv.MaxHeaderBytes)
	}
	if srv.TLSConfig != nil {
		t.Fatalf("明文服务不应带 TLS 配置")
	}
	cfg := hubTLSConfig(tls.Certificate{})
	if cfg.MinVersion < tls.VersionTLS12 || len(cfg.Certificates) != 1 {
		t.Fatalf("HTTPS 最低应为 TLS 1.2 并带上证书：%+v", cfg)
	}
	if got := newHubServer("127.0.0.1:0", http.NotFoundHandler(), cfg); got.TLSConfig != cfg {
		t.Fatalf("HTTPS 服务应使用传入的 TLS 配置")
	}
}

// 行为验证：超过上限的请求头被 431 拒绝，正常大小的请求不受影响。
func TestNewHubServer_RejectsOversizedHeaders(t *testing.T) {
	srv := newHubServer("", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }), nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	send := func(padBytes int) int {
		t.Helper()
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		req := "GET / HTTP/1.1\r\nHost: x\r\nX-Pad: " + strings.Repeat("a", padBytes) + "\r\n\r\n"
		if _, err := conn.Write([]byte(req)); err != nil {
			t.Fatalf("写请求: %v", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("读响应: %v", err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := send(1024); code != http.StatusNoContent {
		t.Fatalf("正常大小的请求头应放行，实际 %d", code)
	}
	if code := send(serverMaxHeaderBytes + 4096); code != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("超过上限的请求头应返回 431，实际 %d", code)
	}
}
