package main

import (
	"crypto/tls"
	"net/http"
	"time"
)

// Hub 对外 HTTP / HTTPS 服务的统一参数（#366）。常驻服务与 stdio 直驱两种运行方式共用，避免两处各写一份而漂移。
const (
	// serverReadHeaderTimeout：请求头必须在这么久内读完。此前只有整体的 ReadTimeout（30 秒），慢速发头的连接能占满 30 秒。
	serverReadHeaderTimeout = 10 * time.Second
	// serverReadTimeout：整个请求（含请求体）的读取期限。
	serverReadTimeout = 30 * time.Second
	// serverWriteTimeout 偏长是有意的：MCP 的交互式反馈要挂起等用户回复，下载与流式响应也依赖它。
	serverWriteTimeout = 600 * time.Second
	serverIdleTimeout  = 120 * time.Second
	// serverMaxHeaderBytes：请求头总大小上限（Go 默认 1 MiB）。JWT、MCP 令牌与 Cookie 加起来远小于它。
	serverMaxHeaderBytes = 64 << 10
)

// newHubServer 构造对外服务用的 http.Server，tlsConfig 为 nil 表示明文 HTTP。
func newHubServer(addr string, handler http.Handler, tlsConfig *tls.Config) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: serverReadHeaderTimeout,
		ReadTimeout:       serverReadTimeout,
		WriteTimeout:      serverWriteTimeout,
		IdleTimeout:       serverIdleTimeout,
		MaxHeaderBytes:    serverMaxHeaderBytes,
	}
}

// hubTLSConfig 是 HTTPS 的 TLS 配置：显式把最低版本写成 TLS 1.2（Go 1.22 起服务端默认也是 1.2，
// 但写出来就不会被 GODEBUG 之类的开关悄悄放宽）。
func hubTLSConfig(cert tls.Certificate) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
}
