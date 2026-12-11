package bridgeinst

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 下载源的种类：官方只许跳到 GitHub 自己的域名，镜像允许跳到它自己的 CDN 但不许跳到 IP / 本机 / 内网名字。
type sourceKind int

const (
	kindOfficial sourceKind = iota
	kindMirror
)

const maxRedirects = 5

var (
	errTooManyRedirects = errors.New("重定向太多")
	errRedirectNotHTTPS = errors.New("重定向到了非 https 地址")
)

// defaultTransport 遵守 HTTPS_PROXY / NO_PROXY（Go 默认的 ProxyFromEnvironment），不复用全局默认传输（不被别处的改动影响）。
func defaultTransport() http.RoundTripper {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		DisableCompression:    true, // 要的是原始字节：压缩包自己就是 gzip
	}
}

// newClient 造一个按种类限制重定向的客户端；超时由调用方用 context 管。
func (c Config) newClient(kind sourceKind) *http.Client {
	tr := c.Transport
	if tr == nil {
		tr = defaultTransport()
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errTooManyRedirects
			}
			if req.URL.Scheme != "https" && !(c.AllowHTTP && req.URL.Scheme == "http") {
				return errRedirectNotHTTPS
			}
			host := req.URL.Hostname()
			switch kind {
			case kindOfficial:
				if !hostAllowed(c.OfficialHosts, host) {
					return fmt.Errorf("重定向到了不在白名单里的主机 %s", host)
				}
			default:
				if !c.AllowHTTP && !publicHostname(host) {
					return fmt.Errorf("重定向到了 IP 地址或本机 / 内网名字 %s", host)
				}
			}
			return nil
		},
	}
}

// netError 把网络错误压成一句脱敏的话：只写请求的主机（不写路径与查询串——镜像的令牌可能在那里），并保留可判断原因的部分。
func (c Config) netError(err error, what string) error {
	if err == nil {
		return nil
	}
	var be *Error
	if errors.As(err, &be) {
		return err
	}
	where := ""
	var ue *url.Error
	if errors.As(err, &ue) {
		where = hostOf(ue.URL)
		err = ue.Err
	}
	msg := c.Out.red.Scrub(err.Error())
	if where != "" {
		msg = where + "：" + msg
	}
	return wrapf(CodeNoNetwork, err, "%s失败（%s）", what, msg)
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}

// userAgentRequest 造请求并带上 User-Agent。
func (c Config) newRequest(ctx context.Context, method, rawURL string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.UserAgent)
	return req, nil
}

// checkScheme 拒绝非 https 的地址（测试配置了 AllowHTTP 才放行 http）。
func (c Config) checkScheme(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return errf(CodeInvalidArgument, "地址不合法")
	}
	if u.Scheme == "https" || (c.AllowHTTP && u.Scheme == "http") {
		return nil
	}
	return errf(CodeInvalidArgument, "只接受 https 地址（%s）", hostOf(rawURL))
}

// 简单的字符串辅助。
func lowerTrim(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
