package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
)

// Key 由 Hub 保管时的送达方式（#384 二期，Q347 选 a）：Hub 签发一张一次性票据，命令行只带 `--key-ticket <票据> --key-url <Hub 地址>`，
// 垫片启动时用票据向 Hub 兑换 Key，Key 只放进内存（与读文件得到的 Key 走同一条路：只经请求参数交给桥，不写盘、不进环境、不进输出）。
//
//   - 兑换：POST <Hub 地址>/sdk/cursor/key，票据放在 Authorization: Bearer 头里（不放进地址，免得出现在各种访问日志里）；
//     成功回 200 + {"key":"…"}。票据一次有效、几分钟内过期，兑换过就作废。
//   - 传输：只认 https；环回地址（127.0.0.0/8、::1、localhost）允许 http，给本机实验室用。证书走系统信任库，不提供跳过校验的开关
//     （局域网自签名证书的 Hub：先把证书装进这台主机的系统信任库）。不跟随任何跳转（跳转可能把票据交给别的地址）。
//   - 优先级：给了票据就只用票据——明确选择了「Hub 保管」却取不到时直接报错，不悄悄退回本机的 Key 文件（那样会让用户以为用的是 Hub 里的 Key）。
//   - 任何错误信息都不含票据与 Key。

const (
	envKeyTicket = "RELAYMESH_SDK_KEY_TICKET"
	envKeyURL    = "RELAYMESH_SDK_KEY_URL"

	// keyTicketPath 是 Hub 上兑换 Key 的路径（能力 key-ticket-v1 的一部分，由垫片拼上去，Hub 地址里不带）。
	keyTicketPath = "/sdk/cursor/key"
	// keyTicketTimeout 是一次兑换的总时限。
	keyTicketTimeout = 15 * time.Second
	// maxKeyResponseBytes 是兑换响应的体积上限（一把 Key 不超过 maxKeyBytes）。
	maxKeyResponseBytes = 16 << 10
	maxKeyURLLength     = 512
)

// ticketRe 是票据的合法写法：Hub 签发的是 base64url 的随机串；这里只要求它能安全地放进 HTTP 头。
var ticketRe = regexp.MustCompile(`^[A-Za-z0-9_-]{16,256}$`)

// checkTicketShape 校验票据的写法；错误文字不含票据。
func checkTicketShape(t string) error {
	if !ticketRe.MatchString(t) {
		return errors.New("不是 Hub 签发的一次性票据（应当是 16～256 个字母、数字、下划线或连字符）")
	}
	return nil
}

// normalizeKeyURL 校验并规范 Hub 的地址：https（环回地址允许 http）、有主机名、不带账号 / 查询串 / 片段；去掉末尾的斜杠，保留路径前缀
// （Hub 放在反向代理的子路径下时用得上）。
func normalizeKeyURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("不能为空")
	}
	if len(raw) > maxKeyURLLength {
		return "", fmt.Errorf("太长了（超过 %d 个字符）", maxKeyURLLength)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return "", errors.New("不是一个有效的地址（写成 https://主机名[:端口]）")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "?#") {
		return "", errors.New("不能带账号、查询串或片段")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return "", errors.New("只认 https（环回地址除外）：票据与 Key 不能走明文")
		}
	default:
		return "", errors.New("只认 https 地址")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), nil
}

// isLoopbackHost：localhost（含 *.localhost）或环回 IP 字面量。
func isLoopbackHost(h string) bool {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}

// keyTicketClient 造兑换用的 HTTP 客户端：不跟随跳转、不复用连接、总时限固定；证书走系统信任库。
func keyTicketClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 8 * time.Second}).DialContext,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		DisableKeepAlives:     true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       keyTicketTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// redeemKeyTicket 向 Hub 兑换 Key。hubURL 已经过 normalizeKeyURL；client 为 nil 时用 keyTicketClient（测试可以换）。
func redeemKeyTicket(ctx context.Context, hubURL, ticket string, client *http.Client) (string, error) {
	if client == nil {
		client = keyTicketClient()
		defer client.CloseIdleConnections()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hubURL+keyTicketPath, nil)
	if err != nil {
		return "", fmt.Errorf("%w：Hub 地址不合法", sdkbridge.ErrKeyTicketDenied)
	}
	req.Header.Set("Authorization", "Bearer "+ticket)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "relaymesh-sdk-agent/"+sdkbridge.ShimVersion)
	req.Header.Set("Cache-Control", "no-store")
	resp, err := client.Do(req)
	if err != nil {
		return "", keyTicketNetError(ctx, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return "", fmt.Errorf("%w：票据被拒绝（已经用过、已经过期或无效）；Hub 在下一次启动时会签发新的票据", sdkbridge.ErrKeyTicketDenied)
	case resp.StatusCode == http.StatusNotFound:
		return "", fmt.Errorf("%w：Hub 里没有可取的 Key（还没有保存，或这个 Hub 的版本不支持由 Hub 保管 Key）", sdkbridge.ErrKeyTicketDenied)
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return "", fmt.Errorf("%w：Hub 的 Key 地址发来了跳转（HTTP %d），为免票据被转交别处不跟随；请把 --key-url 写成 Hub 的最终地址", sdkbridge.ErrKeyTicketDenied, resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests:
		return "", fmt.Errorf("%w：Hub 限制了取 Key 的频率（HTTP 429），稍后再试", sdkbridge.ErrKeyTicketUnavailable)
	case resp.StatusCode >= 500:
		return "", fmt.Errorf("%w：Hub 出错了（HTTP %d）", sdkbridge.ErrKeyTicketUnavailable, resp.StatusCode)
	default:
		return "", fmt.Errorf("%w：Hub 不接受这次请求（HTTP %d）", sdkbridge.ErrKeyTicketDenied, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxKeyResponseBytes+1))
	if err != nil {
		return "", keyTicketNetError(ctx, err)
	}
	if len(body) > maxKeyResponseBytes {
		return "", fmt.Errorf("%w：Hub 的响应太大，不像一把 Key", sdkbridge.ErrKeyTicketDenied)
	}
	var out struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("%w：Hub 的响应不是预期的 JSON（地址是不是指到了别的服务？）", sdkbridge.ErrKeyTicketDenied)
	}
	key := strings.TrimSpace(out.Key)
	if key == "" {
		return "", fmt.Errorf("%w：Hub 的响应里没有 Key", sdkbridge.ErrKeyTicketDenied)
	}
	if err := checkKeyShape(key); err != nil {
		return "", fmt.Errorf("%w：Hub 给出的内容%v", sdkbridge.ErrKeyTicketDenied, err)
	}
	return key, nil
}

// keyTicketNetError 把网络层的错误翻成人话。错误里的地址不含票据（票据在头里），但仍然只给种类、不给原文。
func keyTicketNetError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return context.Canceled
	}
	var (
		cve *tls.CertificateVerificationError
		ua  x509.UnknownAuthorityError
		he  x509.HostnameError
		ci  x509.CertificateInvalidError
	)
	switch {
	case errors.As(err, &cve), errors.As(err, &ua), errors.As(err, &he), errors.As(err, &ci):
		return fmt.Errorf("%w：Hub 的 TLS 证书不被这台主机信任（自签名证书的 Hub 要先把证书装进系统信任库；证书的名字也要与 --key-url 的主机名一致）", sdkbridge.ErrKeyTicketDenied)
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return fmt.Errorf("%w：连接 Hub 超时（%d 秒内没有拿到响应）", sdkbridge.ErrKeyTicketUnavailable, int(keyTicketTimeout/time.Second))
	}
	var ue *url.Error
	reason := "网络不通"
	if errors.As(err, &ue) {
		var op *net.OpError
		var dns *net.DNSError
		switch {
		case errors.As(err, &dns):
			reason = "解析不了 Hub 的主机名"
		case errors.As(err, &op):
			reason = "连不上 Hub（" + op.Op + " 失败）"
		}
	}
	return fmt.Errorf("%w：%s", sdkbridge.ErrKeyTicketUnavailable, reason)
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// resolveRunKey 是运行（与 models）取 Key 的入口：给了票据就只用票据（见文件头的说明），否则走本机的 Key 文件 / 环境变量 / 默认文件。
func resolveRunKey(ctx context.Context, o *options, getenv func(string) string, home string) (string, error) {
	if o.keyTicket != "" {
		return redeemKeyTicket(ctx, o.keyURL, o.keyTicket, nil)
	}
	return resolveKey(o.keyFile, getenv, home)
}
