package sdkbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// Connect 协议（https://connectrpc.com/docs/protocol）的最小客户端：JSON 编码，HTTP/1.1，只做官方桥用到的两种调用——
// 一元（POST /sdk.v1.<Service>/<Method>）与服务端流（Content-Type: application/connect+json，1 字节标志 + 4 字节大端长度 + 载荷）。
// 经典 gRPC（HTTP/2）桥不支持，所以也不碰。

const (
	// DefaultMaxFrame 是流里单帧载荷的默认上限（8 MiB）：超过就报错而不是去分配。
	DefaultMaxFrame = 8 << 20

	defaultIdleTimeout      = 120 * time.Second // 保活约 15 秒一帧；两分钟没有任何帧就当桥挂住了
	defaultFirstByteTimeout = 5 * time.Minute
	defaultUnaryTimeout     = 60 * time.Second

	maxErrorBody = 1 << 20
	maxUnaryBody = 32 << 20

	ctUnary  = "application/json"
	ctStream = "application/connect+json"
)

var (
	// ErrFrameTooLarge：流里有一帧的长度超过上限。
	ErrFrameTooLarge = errors.New("sdkbridge: 流里有一帧超过大小上限")
	// ErrStreamTruncated：流在结束帧之前就断了（连接被切断、桥崩溃……）。运行可能还在跑，要用 ObserveRun 追上。
	ErrStreamTruncated = errors.New("sdkbridge: 流在结束帧之前就断了")
	// ErrStreamIdle：太久没有任何帧（连保活空信封都没有）。
	ErrStreamIdle = errors.New("sdkbridge: 流太久没有任何帧")
	// ErrCompressedFrame：收到压缩帧，而我们没有声明支持任何压缩。
	ErrCompressedFrame = errors.New("sdkbridge: 收到压缩帧，本客户端没有声明支持压缩")
	// ErrBadContentType：流式调用的响应不是 connect+json。
	ErrBadContentType = errors.New("sdkbridge: 流式响应的 Content-Type 不对")
	// ErrStop 由 onMessage 返回，表示「已经拿到想要的，停止读流」；Stream 把它当正常结束。
	ErrStop = errors.New("sdkbridge: stop")
)

// TransportError 是网络层的失败（连不上、被重置、读超时……），与桥返回的 Connect 错误区分开。
type TransportError struct {
	Op  string
	Err error
}

func (e *TransportError) Error() string {
	return fmt.Sprintf("sdkbridge: 调用 %s 失败：%v", e.Op, e.Err)
}
func (e *TransportError) Unwrap() error { return e.Err }

// ConnectError 是桥返回的 Connect 错误（一元调用的非 200 响应，或流的结束帧里的 error）。
type ConnectError struct {
	HTTPStatus int
	Code       string           // Connect 错误码（小写下划线：unauthenticated、internal……）
	Message    string           // 服务端的说明（可能为空）
	SDK        *SDKErrorDetails // 桥附带的结构化详情；没有就为 nil
}

func (e *ConnectError) Error() string {
	s := "sdkbridge: 桥返回错误 " + e.Code
	if e.SDK != nil && e.SDK.Code != "" {
		s += "/" + e.SDK.Code
	}
	if m := firstNonEmpty(e.Message, sdkMessage(e.SDK)); m != "" {
		s += "：" + clip(m, 300)
	}
	return s
}

func sdkMessage(d *SDKErrorDetails) string {
	if d == nil {
		return ""
	}
	return d.Message
}

// Client 是一个已经握手过的桥的 Connect 客户端。零值不可用，用 NewClient。
type Client struct {
	BaseURL string // http://127.0.0.1:端口
	Token   string // Bearer 令牌
	HTTP    *http.Client
	// MaxFrame 是流里单帧载荷的上限；0 = DefaultMaxFrame。
	MaxFrame int
	// IdleTimeout 是流里允许的最长无帧时间；0 = 默认两分钟。
	IdleTimeout time.Duration
	// UnaryTimeout 是一元调用在调用方没有给截止时间时的超时；0 = 默认一分钟。
	UnaryTimeout time.Duration
	// FirstByteTimeout 是发出流式请求后等第一个响应字节的最长时间；0 = 默认五分钟
	// （桥可能直到模型吐出第一个事件才回响应头，所以比 IdleTimeout 宽）。小于 IdleTimeout 时按 IdleTimeout 算。
	FirstByteTimeout time.Duration
}

// NewClient 造一个客户端。传输层不走代理（回环）、不协商压缩（流的压缩由 Connect 自己的头管，我们不声明）。
func NewClient(baseURL, token string) *Client {
	tr := &http.Transport{
		Proxy:                 nil,
		DisableCompression:    true,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: 0, // 流式调用的第一个字节可能要等很久（模型思考），由 IdleTimeout 与上下文管
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
	}
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, HTTP: &http.Client{Transport: tr}}
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) maxFrame() int {
	if c.MaxFrame > 0 {
		return c.MaxFrame
	}
	return DefaultMaxFrame
}

func (c *Client) idleTimeout() time.Duration {
	if c.IdleTimeout > 0 {
		return c.IdleTimeout
	}
	return defaultIdleTimeout
}

func (c *Client) firstByteTimeout() time.Duration {
	d := c.FirstByteTimeout
	if d <= 0 {
		d = defaultFirstByteTimeout
	}
	if idle := c.idleTimeout(); d < idle {
		d = idle
	}
	return d
}

func (c *Client) unaryTimeout() time.Duration {
	if c.UnaryTimeout > 0 {
		return c.UnaryTimeout
	}
	return defaultUnaryTimeout
}

func (c *Client) url(service, method string) string {
	return c.BaseURL + "/sdk.v1." + service + "/" + method
}

func (c *Client) setHeaders(r *http.Request, contentType string) {
	r.Header.Set("Content-Type", contentType)
	r.Header.Set("Connect-Protocol-Version", "1")
	if c.Token != "" {
		r.Header.Set("Authorization", "Bearer "+c.Token)
	}
}

func marshalReq(req any) ([]byte, error) {
	if req == nil {
		return []byte("{}"), nil
	}
	if raw, ok := req.(json.RawMessage); ok {
		return raw, nil
	}
	return json.Marshal(req)
}

// Unary 发一次一元调用：req 序列化成 JSON（nil = 空对象），resp 非 nil 时把响应解进去。
func (c *Client) Unary(ctx context.Context, service, method string, req, resp any) error {
	body, err := marshalReq(req)
	if err != nil {
		return fmt.Errorf("sdkbridge: 请求序列化失败：%w", err)
	}
	if _, has := ctx.Deadline(); !has {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.unaryTimeout())
		defer cancel()
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url(service, method), bytes.NewReader(body))
	if err != nil {
		return err
	}
	c.setHeaders(hreq, ctUnary)
	res, err := c.http().Do(hreq)
	if err != nil {
		return &TransportError{Op: service + "/" + method, Err: err}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		return decodeConnectError(res.StatusCode, data)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxUnaryBody))
	if err != nil {
		return &TransportError{Op: service + "/" + method, Err: err}
	}
	if resp != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, resp); err != nil {
			return fmt.Errorf("sdkbridge: 解析 %s/%s 的响应失败：%w", service, method, err)
		}
	}
	return nil
}

// Stream 发一次服务端流调用：每收到一条消息帧就把载荷交给 onMessage（保活的空信封也交，由上层判断）。
// 正常结束（收到无错误的结束帧）、或 onMessage 返回 ErrStop 时返回 nil；
// 结束帧带 error 返回 *ConnectError；流断了返回 ErrStreamTruncated；帧超限、压缩帧、空闲超时各有对应的哨兵错误；
// onMessage 返回的其他错误原样返回。
func (c *Client) Stream(ctx context.Context, service, method string, req any, onMessage func(json.RawMessage) error) error {
	return c.stream(ctx, service, method, req, c.firstByteTimeout(), onMessage)
}

// StreamResume 与 Stream 一样，只是「第一个字节」也按空闲超时算。用来续追一条早已在跑的运行（ObserveRun）：
// 运行已经开始，没有新运行那种模型冷启动的长等待（实测新运行首帧 4~75 秒不等，所以 Send 才给五分钟）；
// 续追时桥若什么都不推（连保活都没有）这一次就该放弃。按五分钟傻等的话，续追最多 3 次，就是十几分钟的空等。
func (c *Client) StreamResume(ctx context.Context, service, method string, req any, onMessage func(json.RawMessage) error) error {
	return c.stream(ctx, service, method, req, c.idleTimeout(), onMessage)
}

func (c *Client) stream(ctx context.Context, service, method string, req any, firstByte time.Duration, onMessage func(json.RawMessage) error) error {
	payload, err := marshalReq(req)
	if err != nil {
		return fmt.Errorf("sdkbridge: 请求序列化失败：%w", err)
	}
	body := make([]byte, 5+len(payload))
	binary.BigEndian.PutUint32(body[1:5], uint32(len(payload)))
	copy(body[5:], payload)

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hreq, err := http.NewRequestWithContext(sctx, http.MethodPost, c.url(service, method), bytes.NewReader(body))
	if err != nil {
		return err
	}
	c.setHeaders(hreq, ctStream)
	op := service + "/" + method

	var idleFired atomic.Bool
	idle := time.AfterFunc(firstByte, func() { idleFired.Store(true); cancel() })
	defer idle.Stop()

	res, err := c.http().Do(hreq)
	if err != nil {
		if idleFired.Load() {
			return ErrStreamIdle
		}
		return &TransportError{Op: op, Err: err}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		return decodeConnectError(res.StatusCode, data)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(strings.ToLower(ct), ctStream) {
		return fmt.Errorf("%w：%q", ErrBadContentType, ct)
	}

	br := bufio.NewReaderSize(res.Body, 64<<10)
	for {
		var hdr [5]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			return c.streamReadErr(ctx, &idleFired, op, err)
		}
		idle.Reset(c.idleTimeout())
		flags := hdr[0]
		size := binary.BigEndian.Uint32(hdr[1:])
		if flags&0x01 != 0 {
			return ErrCompressedFrame
		}
		if int64(size) > int64(c.maxFrame()) {
			return fmt.Errorf("%w（%d 字节，上限 %d）", ErrFrameTooLarge, size, c.maxFrame())
		}
		frame := make([]byte, size)
		if _, err := io.ReadFull(br, frame); err != nil {
			return c.streamReadErr(ctx, &idleFired, op, err)
		}
		idle.Reset(c.idleTimeout())
		if flags&0x02 != 0 {
			return decodeEndStream(frame)
		}
		if err := onMessage(frame); err != nil {
			if errors.Is(err, ErrStop) {
				return nil
			}
			return err
		}
	}
}

// streamReadErr 把读帧时的错误归类：空闲超时、调用方取消、流被截断（停在帧边界或帧中间都算——结束帧没到）、其余当网络错误。
func (c *Client) streamReadErr(ctx context.Context, idleFired *atomic.Bool, op string, err error) error {
	switch {
	case idleFired.Load():
		return ErrStreamIdle
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return ErrStreamTruncated
	}
	return &TransportError{Op: op, Err: err}
}

// decodeEndStream 解流的结束帧：`{"error":{...},"metadata":{...}}`；没有 error 就是成功。
func decodeEndStream(frame []byte) error {
	if len(bytes.TrimSpace(frame)) == 0 {
		return nil
	}
	o, ok := parseObj(frame)
	if !ok {
		return fmt.Errorf("sdkbridge: 结束帧不是 JSON 对象")
	}
	ev, has := o.raw("error")
	if !has || string(bytes.TrimSpace(ev)) == "null" {
		return nil
	}
	return decodeConnectError(0, ev)
}

// decodeConnectError 解 Connect 错误体：`{"code","message","details":[{"type","value","debug"}]}`。
// 体解不开时按 HTTP 状态码给一个近似的 Connect 码，原文（限长）当说明。
func decodeConnectError(status int, body []byte) *ConnectError {
	e := &ConnectError{HTTPStatus: status}
	o, ok := parseObj(body)
	if !ok {
		e.Code = connectCodeFromHTTP(status)
		e.Message = clip(strings.TrimSpace(string(body)), 300)
		return e
	}
	e.Code = strings.ToLower(o.str("code"))
	e.Message = o.str("message")
	if e.Code == "" {
		e.Code = connectCodeFromHTTP(status)
	}
	if dv, ok := o.raw("details"); ok {
		var details []json.RawMessage
		if json.Unmarshal(dv, &details) == nil {
			for _, d := range details {
				do, ok := parseObj(d)
				if !ok {
					continue
				}
				if t := do.str("type"); t != "" && !strings.HasSuffix(t, "SdkErrorDetails") {
					continue
				}
				debug, _ := do.raw("debug")
				if sd, ok := decodeSDKErrorDetails(debug, do.str("value")); ok {
					e.SDK = &sd
					break
				}
			}
		}
	}
	return e
}

// connectCodeFromHTTP 是 Connect 规范里 HTTP 状态码到错误码的映射（响应里没有 code 时用）。
func connectCodeFromHTTP(status int) string {
	switch status {
	case 400:
		return "internal"
	case 401:
		return "unauthenticated"
	case 403:
		return "permission_denied"
	case 404:
		return "unimplemented"
	case 429, 502, 503, 504:
		return "unavailable"
	case 0, 200:
		return "unknown"
	}
	return "unknown"
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// clip 把文本裁到最多 n 个字符（按 rune），超出加省略号。
func clip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
