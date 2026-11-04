package embedding

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ErrKind 是一次外呼失败的分类；界面按它给出可操作的提示，流水线按它决定重试还是停下。
type ErrKind string

const (
	KindBlocked     ErrKind = "blocked"      // 拨号检查拒绝了目标地址（内网 / 本机 / 保留段）
	KindNetwork     ErrKind = "network"      // 域名解析失败、连接被拒、连接中断
	KindTimeout     ErrKind = "timeout"      // 超时
	KindTLS         ErrKind = "tls"          // 证书校验失败
	KindAuth        ErrKind = "auth"         // 401 / 403：服务拒绝了这把 key
	KindNotFound    ErrKind = "not_found"    // 404：地址或模型不对
	KindRateLimited ErrKind = "rate_limited" // 429
	KindBadRequest  ErrKind = "bad_request"  // 400 / 422 等：请求本身有问题（维度不被支持、文本太长……）
	KindServer      ErrKind = "server"       // 5xx
	KindRedirect    ErrKind = "redirect"     // 3xx：不跟随
	KindBadResponse ErrKind = "bad_response" // 响应格式不对 / 向量不合法
	KindCanceled    ErrKind = "canceled"     // 调用方取消
)

// CallError 是一次外呼的失败。Message 面向用户、已打码（不含密钥），可以直接展示与写入审计。
type CallError struct {
	Kind       ErrKind
	Status     int
	Message    string
	RetryAfter time.Duration // 仅 429 / 503：服务建议的等待时间（已限幅）
}

func (e *CallError) Error() string { return e.Message }

// Retryable 报告这类失败是否值得稍后重试（流水线用）。
func (e *CallError) Retryable() bool {
	switch e.Kind {
	case KindRateLimited, KindServer, KindNetwork, KindTimeout:
		return true
	}
	return false
}

// blockedError 带着被拒绝的地址，让提示能说清楚「解析到了哪个地址」。
type blockedError struct{ addr string }

func (e *blockedError) Error() string { return errBlockedAddr.Error() + ": " + e.addr }
func (e *blockedError) Unwrap() error { return errBlockedAddr }

const (
	maxResponseBytes  = 16 << 20 // 一批向量的 JSON 远小于此；超过就是对端异常
	maxErrorBodyBytes = 8 << 10
	maxMessageRunes   = 200
	maxRetryAfter     = 300 * time.Second
)

// EmbedResult 是一次成功的 /embeddings 调用。
type EmbedResult struct {
	Vectors    [][]float32   // 与输入一一对应、已按 index 排好序
	Dimensions int           // 实际维度
	Tokens     int           // 服务报告的 token 数；服务没报时是保守估计
	Reported   bool          // Tokens 是否来自服务
	Model      string        // 服务回报的模型名（可能为空）
	Status     int           // HTTP 状态码
	Latency    time.Duration // 从发出请求到解析完响应
}

// Client 只服务一个固定配置与一把密钥；用完即弃（连接池很小，空闲 30 秒回收）。
type Client struct {
	cfg       Config
	base      *url.URL
	key       string
	http      *http.Client
	userAgent string
}

// NewClient 校验配置并创建客户端。key 只存在这个对象里，不会被日志或错误信息带出。
func NewClient(cfg Config, key, userAgent string) (*Client, error) {
	cfg = cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if key == "" {
		return nil, errors.New("缺少 API Key")
	}
	base, err := ParseBaseURL(cfg.BaseURL, cfg.AllowPrivate)
	if err != nil {
		return nil, fmt.Errorf("%w：%s", ErrInvalidConfig, err.Error())
	}
	if userAgent == "" {
		userAgent = "RelayMesh"
	}
	return &Client{cfg: cfg, base: base, key: key, http: newHTTPClient(cfg), userAgent: userAgent}, nil
}

type embedRequest struct {
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	Dimensions     int      `json:"dimensions,omitempty"`
	EncodingFormat string   `json:"encoding_format"`
}

type embedResponse struct {
	Data []struct {
		Index     *int      `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
	Model string `json:"model"`
	Usage struct {
		PromptTokens int `json:"prompt_tokens"`
		TotalTokens  int `json:"total_tokens"`
	} `json:"usage"`
}

// Embed 为 inputs 里的每条文本取一个向量。失败时返回 *CallError。不重试：重试与退避由调用方（流水线）决定。
func (c *Client) Embed(ctx context.Context, inputs []string) (*EmbedResult, error) {
	if len(inputs) == 0 {
		return nil, &CallError{Kind: KindBadRequest, Message: "没有要嵌入的文本"}
	}
	if len(inputs) > MaxBatchSize {
		return nil, &CallError{Kind: KindBadRequest, Message: fmt.Sprintf("一批最多 %d 条文本", MaxBatchSize)}
	}
	body, err := json.Marshal(embedRequest{Model: c.cfg.Model, Input: inputs, Dimensions: c.cfg.Dimensions, EncodingFormat: "float"})
	if err != nil {
		return nil, &CallError{Kind: KindBadRequest, Message: "请求无法编码"}
	}
	endpoint := c.base.String() + "/embeddings"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, &CallError{Kind: KindBadRequest, Message: "服务地址无法构造请求"}
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	start := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, c.classifyTransport(ctx, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, c.classifyStatus(resp)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, c.classifyTransport(ctx, err)
	}
	if len(raw) > maxResponseBytes {
		return nil, &CallError{Kind: KindBadResponse, Status: resp.StatusCode, Message: "响应体过大，已丢弃"}
	}
	var out embedResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, &CallError{Kind: KindBadResponse, Status: resp.StatusCode, Message: "响应不是有效的 JSON（这个地址是不是 OpenAI 兼容的 /embeddings？）"}
	}
	res, cerr := c.buildResult(&out, len(inputs), inputs)
	if cerr != nil {
		cerr.Status = resp.StatusCode
		return nil, cerr
	}
	res.Status = resp.StatusCode
	res.Latency = time.Since(start)
	return res, nil
}

func (c *Client) buildResult(out *embedResponse, want int, inputs []string) (*EmbedResult, *CallError) {
	if len(out.Data) != want {
		return nil, &CallError{Kind: KindBadResponse, Message: fmt.Sprintf("返回了 %d 条向量，应为 %d 条", len(out.Data), want)}
	}
	type item struct {
		idx int
		vec []float32
	}
	items := make([]item, 0, want)
	seen := make(map[int]bool, want)
	for i, d := range out.Data {
		idx := i
		if d.Index != nil {
			idx = *d.Index
		}
		if idx < 0 || idx >= want || seen[idx] {
			return nil, &CallError{Kind: KindBadResponse, Message: "向量的 index 不合法或重复"}
		}
		seen[idx] = true
		items = append(items, item{idx: idx, vec: d.Embedding})
	}
	sort.Slice(items, func(a, b int) bool { return items[a].idx < items[b].idx })
	dims := len(items[0].vec)
	if dims == 0 {
		return nil, &CallError{Kind: KindBadResponse, Message: "返回的向量是空的"}
	}
	if dims > 8192 {
		return nil, &CallError{Kind: KindBadResponse, Message: fmt.Sprintf("向量维度异常（%d）", dims)}
	}
	vectors := make([][]float32, len(items))
	for i, it := range items {
		if len(it.vec) != dims {
			return nil, &CallError{Kind: KindBadResponse, Message: "同一批向量的维度不一致"}
		}
		for _, f := range it.vec {
			if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
				return nil, &CallError{Kind: KindBadResponse, Message: "向量里有非有限数值"}
			}
		}
		vectors[i] = it.vec
	}
	tokens, reported := out.Usage.TotalTokens, true
	if tokens <= 0 {
		tokens = out.Usage.PromptTokens
	}
	if tokens <= 0 {
		tokens, reported = EstimateTokens(inputs), false
	}
	return &EmbedResult{Vectors: vectors, Dimensions: dims, Tokens: tokens, Reported: reported, Model: scrub(out.Model, c.key)}, nil
}

// classifyTransport 把传输层错误翻译成分类明确的 CallError；原始错误文字只在打码、截断之后才会出现。
func (c *Client) classifyTransport(ctx context.Context, err error) *CallError {
	var blocked *blockedError
	switch {
	case errors.As(err, &blocked):
		return &CallError{Kind: KindBlocked, Message: fmt.Sprintf("出于安全，拒绝连接到本机、内网或保留地址（%s）。如果这是你自己的内网服务，请先打开「允许 http 与内网地址」", blocked.addr)}
	case errors.Is(err, errBlockedAddr):
		return &CallError{Kind: KindBlocked, Message: "出于安全，拒绝连接到本机、内网或保留地址。如果这是你自己的内网服务，请先打开「允许 http 与内网地址」"}
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		return &CallError{Kind: KindCanceled, Message: "已取消"}
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return &CallError{Kind: KindTimeout, Message: fmt.Sprintf("超时：%d 秒内没有得到响应", c.cfg.TimeoutSeconds)}
	}
	var (
		unknownAuth x509.UnknownAuthorityError
		hostErr     x509.HostnameError
		certInvalid x509.CertificateInvalidError
		verifyErr   *tls.CertificateVerificationError
		recordErr   tls.RecordHeaderError
	)
	if errors.As(err, &unknownAuth) || errors.As(err, &hostErr) || errors.As(err, &certInvalid) || errors.As(err, &verifyErr) || errors.As(err, &recordErr) {
		return &CallError{Kind: KindTLS, Message: "TLS 证书校验失败（证书不受信任、已过期或与主机名不符，或对端不是 https 服务）"}
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return &CallError{Kind: KindNetwork, Message: "域名无法解析，请检查服务地址"}
	}
	msg := "连接失败"
	if detail := scrub(unwrapTransportText(err), c.key); detail != "" {
		msg += "：" + detail
	}
	return &CallError{Kind: KindNetwork, Message: msg}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// unwrapTransportText 取传输错误最内层的文字，去掉 url.Error 带的整条 URL（里面没有密钥，但没必要展示）。
func unwrapTransportText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err.Error()
	}
	return err.Error()
}

type providerError struct {
	Error *struct {
		Message string `json:"message"`
		Code    any    `json:"code"`
	} `json:"error"`
	Message string `json:"message"`
	Code    any    `json:"code"`
}

// classifyStatus 处理非 2xx 响应。服务返回的说明文字先去控制字符、截断、打码，再放进提示。
func (c *Client) classifyStatus(resp *http.Response) *CallError {
	st := resp.StatusCode
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	detail := ""
	var pe providerError
	if json.Unmarshal(raw, &pe) == nil {
		switch {
		case pe.Error != nil && pe.Error.Message != "":
			detail = pe.Error.Message
		case pe.Message != "":
			detail = pe.Message
		}
	}
	detail = scrub(detail, c.key)
	withDetail := func(base string) string {
		if detail == "" {
			return base
		}
		return base + "：" + detail
	}
	switch {
	case st >= 300 && st <= 399:
		return &CallError{Kind: KindRedirect, Status: st, Message: fmt.Sprintf("服务返回了重定向（HTTP %d），已拒绝跟随（避免把密钥转交给别的地址）；请把服务地址改成最终地址", st)}
	case st == http.StatusUnauthorized || st == http.StatusForbidden:
		return &CallError{Kind: KindAuth, Status: st, Message: withDetail(fmt.Sprintf("鉴权失败（HTTP %d）：服务拒绝了这把密钥，请检查密钥是否正确、是否已启用，以及是否属于这个服务地址", st))}
	case st == http.StatusNotFound:
		return &CallError{Kind: KindNotFound, Status: st, Message: withDetail("找不到接口或模型（HTTP 404）：请检查服务地址是否填到 /v1 为止、模型名是否正确")}
	case st == http.StatusTooManyRequests:
		return &CallError{Kind: KindRateLimited, Status: st, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()), Message: withDetail("被限流（HTTP 429）：请求太频繁或额度用完，稍后再试")}
	case st == http.StatusRequestTimeout:
		return &CallError{Kind: KindTimeout, Status: st, Message: "服务端报告请求超时（HTTP 408）"}
	case st >= 500:
		return &CallError{Kind: KindServer, Status: st, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()), Message: withDetail(fmt.Sprintf("服务端出错（HTTP %d）", st))}
	case st >= 400:
		return &CallError{Kind: KindBadRequest, Status: st, Message: withDetail(fmt.Sprintf("请求被拒绝（HTTP %d）", st))}
	}
	return &CallError{Kind: KindBadResponse, Status: st, Message: fmt.Sprintf("意外的响应状态（HTTP %d）", st)}
}

// parseRetryAfter 解析 Retry-After（秒数或 HTTP 日期），限幅到 5 分钟；解析不了返回 0。
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	var d time.Duration
	if n, err := strconv.Atoi(v); err == nil {
		d = time.Duration(n) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	}
	if d < 0 {
		return 0
	}
	if d > maxRetryAfter {
		return maxRetryAfter
	}
	return d
}

var (
	skPattern     = regexp.MustCompile(`sk-[A-Za-z0-9_\-]{6,}`)
	bearerPattern = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=\-]{6,}`)
)

// scrub 让一段来自对端或系统的文字可以安全地展示给用户：去控制字符、压缩空白、截断到 200 字，
// 并把密钥本身（含 URL 转义与 JSON 转义形式）以及 sk-… / Bearer … 形态的串替换成 ***。
func scrub(s, key string) string {
	if s == "" {
		return ""
	}
	if key != "" {
		for _, form := range keyForms(key) {
			s = strings.ReplaceAll(s, form, "***")
		}
	}
	s = skPattern.ReplaceAllString(s, "sk-***")
	s = bearerPattern.ReplaceAllString(s, "Bearer ***")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxMessageRunes {
		s = string([]rune(s)[:maxMessageRunes]) + "…"
	}
	return s
}

func keyForms(key string) []string {
	forms := []string{key}
	if esc := url.QueryEscape(key); esc != key {
		forms = append(forms, esc)
	}
	if esc := url.PathEscape(key); esc != key {
		forms = append(forms, esc)
	}
	if b, err := json.Marshal(key); err == nil {
		if inner := strings.Trim(string(b), `"`); inner != key {
			forms = append(forms, inner)
		}
	}
	// 先替换长的，避免短的形式把长的切碎。
	sort.Slice(forms, func(i, j int) bool { return len(forms[i]) > len(forms[j]) })
	return forms
}

// EstimateTokens 是发出请求之前的保守估计：一个字符按一个 token 算（中文约 1–1.5 字 / token，英文约 4 字符 / token，
// 所以这个估计对英文偏高，对预算检查是安全的一侧）。
func EstimateTokens(inputs []string) int {
	n := 0
	for _, s := range inputs {
		n += utf8.RuneCountInString(s)
	}
	if n < 1 {
		n = 1
	}
	return n
}
