// Package front 是 RelayMesh 的「升级前置门」（#341 / Q249）：一个常驻、很薄的反向代理，坐在外部反代与 Hub 之间。
//
// 问题：热更新时 Hub 容器要停一停再起（十几秒），这段时间 Hub 的端口没人监听，外部反代只能回一个光秃秃的 502，
// MCP 客户端把它当成「调用失败 / 服务失联」。
//
// 做法：前置门常驻不动（升级只重启 Hub，不重启它）。Hub 不在时，到达的请求不回 502，而是被「按住」：
// 前置门每 0.2 秒试一次连接 Hub，一旦连上就把请求原样转发过去 —— 客户端只觉得这一次调用慢了一点，什么都没丢。
// 等了设置里的时长（默认 30 秒，可调）Hub 还没起来，才回一条「升级中，约 N 秒后再试（本次调用未执行）」的回执。
//
// 正确性要点：请求只在「已经和 Hub 建立好连接」之后才发送，所以每个请求最多送达一次，不存在重放；
// 连接建立前的失败对请求是透明的（还没发出一个字节）。
package front

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Options 是前置门的运行参数；零值字段取默认值。
type Options struct {
	// Upstream 是 Hub 的 host:port（compose 里是 "relaymesh:18775"，走容器网络直连，不经宿主端口映射 ——
	// 经宿主映射的话，端口代理会替没起来的 Hub 先接下连接，「连上了」就不再代表 Hub 已就绪）。
	Upstream string
	// ConfigPath 是 Hub 写的动态配置文件；空 = 不读文件，始终用 DefaultHold。
	ConfigPath string
	// DefaultHold 是配置文件缺失 / 损坏时请求最多被按住的时长；零值取 DefaultHoldSeconds 秒。
	DefaultHold time.Duration
	// DialInterval 是两次连接尝试的间隔；默认 200ms。
	DialInterval time.Duration
	// DialTimeout 是单次连接尝试的上限；默认 1s。
	DialTimeout time.Duration
	// MaxHeld 是同时被按住的请求数上限；默认 1000。超过的请求不再按住，试一次连不上就直接回执，防止异常时堆积连接与内存。
	MaxHeld int
	// MaxBufferedBody 是 MCP POST 请求体的缓存上限（为了超时回执能原样回显 id）；默认 2 MiB，更大的不缓存、流式转发。
	MaxBufferedBody int64
	// PollInterval 是配置文件的轮询间隔；默认 2s。
	PollInterval time.Duration
	// DefaultRetryHint 是还没观测到任何一次升级时回执里建议的重试秒数；默认 15 秒。
	DefaultRetryHint time.Duration
	// AllowOfflink 为 true 时，不再检查「上游名字解析出的地址是否在本机直连的网络里」。默认（false）会检查：
	// 上游写的是容器网络里的名字（relaymesh），Hub 容器停掉后这个名字在 Docker 内置 DNS 里就消失了，
	// 查询会被转发给宿主的外部 DNS；个别网络（运营商劫持 NXDOMAIN、代理软件的 fake-IP DNS 等）会为任何名字
	// 返回一个「连得上的假地址」，前置门若真去连，就连上了一个根本不是 Hub 的东西、请求发出去才被掐断 ——
	// 既没有按住、又让客户端看到「可能已执行」。地址不在直连网络里就当作「Hub 还没起来」继续按住。
	// 上游写成 IP 字面量（操作者明确指定的地址）或解析到回环地址时不检查。
	AllowOfflink bool
	// Logf 是日志函数；默认 log.Printf。日志里不出现请求路径（MCP 令牌可能在路径里）。
	Logf func(format string, args ...any)

	// onLink 仅供测试注入：判断一个解析出的地址是否在直连网络里；nil = 读本机网卡（回环地址永远算在内）。
	onLink func(netip.Addr) bool
}

func (o *Options) fill() {
	if o.DefaultHold <= 0 {
		o.DefaultHold = DefaultHoldSeconds * time.Second
	}
	if o.DialInterval <= 0 {
		o.DialInterval = 200 * time.Millisecond
	}
	if o.DialTimeout <= 0 {
		o.DialTimeout = time.Second
	}
	if o.MaxHeld <= 0 {
		o.MaxHeld = 1000
	}
	if o.MaxBufferedBody <= 0 {
		o.MaxBufferedBody = 2 << 20
	}
	if o.PollInterval <= 0 {
		o.PollInterval = 2 * time.Second
	}
	if o.DefaultRetryHint <= 0 {
		o.DefaultRetryHint = 15 * time.Second
	}
	if o.Logf == nil {
		o.Logf = log.Printf
	}
}

// errHoldExpired：按住的时间用完了，上游仍然连不上。
var errHoldExpired = errors.New("front: 等待上游恢复超时")

// outage 是一次「上游不可达」期间的统计。被按住的请求在第一次连接失败时记下它的指针，
// 即使上游已经恢复、统计行已经开始倒计时输出，后到的请求也能把自己记到正确的那一次里。
type outage struct {
	start     time.Time
	end       time.Time
	delayed   atomic.Int64 // 被按住之后成功送达的请求数
	expired   atomic.Int64 // 等满时长后拿到「升级中」回执的请求数
	maxWaitNs atomic.Int64 // 被按住最久的一个请求从到达到结束（送达或回执）的时长
}

func (o *outage) bumpMax(d time.Duration) {
	for {
		cur := o.maxWaitNs.Load()
		if int64(d) <= cur || o.maxWaitNs.CompareAndSwap(cur, int64(d)) {
			return
		}
	}
}

// holdState 是单个请求的按住状态，经 context 传给 Transport 的拨号函数。
type holdState struct {
	start    time.Time
	deadline time.Time
	// reqCtx 是入站请求自己的 context。Go 的 http.Transport 把拨号与请求的取消「脱钩」（请求取消了拨号仍会继续，
	// 因为连接说不定能留给后来的请求用），所以拨号循环必须自己盯着它：客户端走了就别再按住、别再拨号。
	reqCtx   context.Context
	body     []byte // 缓存的 MCP POST 请求体（nil = 没缓存）；超时回执要从里面取 JSON-RPC 的 id
	waiting  atomic.Bool
	o        atomic.Pointer[outage] // 第一次连接失败时所处的那次不可达期
	waitedNs atomic.Int64           // 送达时记下的总等待时长（> 0 表示这个请求被按住过）
}

type holdKey struct{}

func stateFrom(ctx context.Context) *holdState {
	st, _ := ctx.Value(holdKey{}).(*holdState)
	return st
}

// Front 是前置门本体，实现 http.Handler。
type Front struct {
	opts Options
	tr   *http.Transport
	rp   *httputil.ReverseProxy

	hold atomic.Int64 // 当前生效的等待时长（纳秒）
	held atomic.Int64 // 此刻正在被按住的请求数

	guardLink bool // 拨号时检查解析出的地址是否在直连网络里（上游是名字且没开 AllowOfflink）
	linkMu    sync.Mutex
	linkAt    time.Time
	linkNets  []netip.Prefix // 本机各网卡的直连网段（缓存 2 秒，网卡很少变）

	mu      sync.Mutex
	cur     *outage         // 正在进行的不可达期；nil = 上游可达
	history []time.Duration // 最近几次不可达时长（最多 5 次），用来估「还要多久」

	cfgMu      sync.Mutex
	cfgState   string // 上一次读配置的结果摘要，只在变化时打日志
	lastErrLog atomic.Int64

	stop     chan struct{}
	stopOnce sync.Once
}

// New 创建前置门。有配置文件路径时先同步读一次，再启动后台轮询；用完调用 Close。
func New(opts Options) (*Front, error) {
	if opts.Upstream == "" {
		return nil, errors.New("front: 缺少上游地址")
	}
	opts.fill()
	f := &Front{opts: opts, stop: make(chan struct{})}
	f.hold.Store(int64(opts.DefaultHold))
	if host, _, err := net.SplitHostPort(opts.Upstream); err == nil && !opts.AllowOfflink {
		if _, perr := netip.ParseAddr(host); perr != nil {
			f.guardLink = true // 上游是名字，不是 IP 字面量
		}
	}

	f.tr = &http.Transport{
		DialContext: f.dialHold,
		// 每个请求单独拨号、不复用连接：保证「连上了才发」对每个请求都成立，
		// 也避免复用到一条在升级切换时已经半死的旧连接。
		DisableKeepAlives: true,
		// 压缩与否原样交给 Hub 与客户端协商，前置门不解压、不重压。
		DisableCompression: true,
		// 明确不读环境变量里的代理设置（容器里常有 HTTP_PROXY），上游就是上游。
		Proxy: nil,
	}
	f.rp = &httputil.ReverseProxy{
		// 用 Director 而不是 Rewrite：Director 模式保留 Host、X-Forwarded-Proto 等所有请求头原样不动，
		// 只在 X-Forwarded-For 末尾追加对端 IP；Hub 的客户端 IP 解析（可信代理链）语义因此不变。
		Director: func(req *http.Request) {
			req.URL.Scheme = "http"
			req.URL.Host = opts.Upstream
		},
		Transport:      &retryTransport{f: f},
		FlushInterval:  -1, // SSE / 流式响应：来多少转多少
		ErrorHandler:   f.errorHandler,
		ModifyResponse: f.modifyResponse,
	}

	if opts.ConfigPath != "" {
		f.reloadConfig()
		go f.pollConfig()
	}
	return f, nil
}

// Close 停止后台轮询。
func (f *Front) Close() {
	f.stopOnce.Do(func() { close(f.stop) })
}

// CurrentHold 返回当前生效的等待时长。
func (f *Front) CurrentHold() time.Duration { return time.Duration(f.hold.Load()) }

// Held 返回此刻正在被按住的请求数。
func (f *Front) Held() int { return int(f.held.Load()) }

// ServeHTTP 转发一个请求。
func (f *Front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hold := f.CurrentHold()
	if f.held.Load() >= int64(f.opts.MaxHeld) {
		hold = 0
	}
	now := time.Now()
	st := &holdState{start: now, deadline: now.Add(hold), reqCtx: r.Context()}
	r = r.WithContext(context.WithValue(r.Context(), holdKey{}, st))

	// MCP 调用的请求体先缓存下来：拨号失败时 Transport 会关掉请求体，而超时回执需要从里面取出 JSON-RPC 的 id。
	if r.Method == http.MethodPost && isMCPPath(r.URL.Path) && r.Body != nil && r.Body != http.NoBody {
		f.bufferBody(r, st)
	}
	f.rp.ServeHTTP(w, r)
}

// bufferBody 读入最多 MaxBufferedBody 字节；更大的不缓存，已读部分与剩余部分拼回去继续流式转发。
func (f *Front) bufferBody(r *http.Request, st *holdState) {
	limit := f.opts.MaxBufferedBody
	orig := r.Body
	buf, err := io.ReadAll(io.LimitReader(orig, limit+1))
	if err != nil {
		// 读失败（客户端中途断开等）：把已读到的部分与原 Body 拼回去，让转发路径自己去面对同样的错误。
		r.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(buf), orig), Closer: orig}
		return
	}
	if int64(len(buf)) > limit {
		r.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(buf), orig), Closer: orig}
		return
	}
	_ = orig.Close()
	st.body = buf
	r.Body = io.NopCloser(bytes.NewReader(buf))
	// 长度已知了：转发时统一用 Content-Length，不再沿用入站可能的 chunked 编码。
	r.ContentLength = int64(len(buf))
	r.TransferEncoding = nil
	r.GetBody = nil
}

type readCloser struct {
	io.Reader
	io.Closer
}

// dialHold 是 Transport 的拨号函数：连得上就返回；连不上就每隔 DialInterval 重试，直到这个请求的等待期限到了。
// 请求在连接建立之前不会发出任何字节，所以这里的反复重试对请求是透明的。
func (f *Front) dialHold(ctx context.Context, _, _ string) (net.Conn, error) {
	st := stateFrom(ctx)
	defer func() {
		if st != nil && st.waiting.CompareAndSwap(true, false) {
			f.held.Add(-1)
		}
	}()
	if st != nil && st.reqCtx != nil {
		// 把「请求自己的取消」并进拨号的 context：客户端一走，正在进行的拨号与等待立刻结束。
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(st.reqCtx, cancel)()
	}
	for {
		timeout := f.opts.DialTimeout
		if st != nil {
			if rem := time.Until(st.deadline); rem > 0 && rem < timeout {
				timeout = rem
				if timeout < 100*time.Millisecond {
					timeout = 100 * time.Millisecond
				}
			}
		}
		d := net.Dialer{Timeout: timeout}
		if f.guardLink {
			d.Control = f.controlLink
		}
		c, err := d.DialContext(ctx, "tcp", f.opts.Upstream)
		if err == nil {
			f.onDialOK(st)
			return c, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var off *offLinkError
		if errors.As(err, &off) {
			f.logLimited("[front] 上游名字 %s 解析到了 %s：它不在本机直连的网络里，不像是 Hub，按「Hub 还没起来」处理（确要连网络外的地址，用 --allow-offlink）",
				f.opts.Upstream, off.ip)
		}
		f.onDialFail(st)
		if st == nil {
			return nil, err
		}
		wait := time.Until(st.deadline)
		if wait <= 0 {
			return nil, errHoldExpired
		}
		if wait > f.opts.DialInterval {
			wait = f.opts.DialInterval
		}
		if st.waiting.CompareAndSwap(false, true) {
			f.held.Add(1)
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
}

// offLinkError：名字解析出的地址不在本机直连的网络里，拨号在发出连接之前就被拒绝。
type offLinkError struct{ ip netip.Addr }

func (e *offLinkError) Error() string {
	return "front: 上游解析到 " + e.ip.String() + "，不在本机直连的网络里（不像是 Hub 容器）"
}

// controlLink 是拨号的 Control 钩子：在对某个已解析的地址发起连接之前被调用，地址不在直连网络里就拒绝，
// 这个请求于是继续被按住，而不是连上一个「假 Hub」。
func (f *Front) controlLink(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return nil
	}
	ip = ip.Unmap().WithZone("")
	if f.onLinkAddr(ip) {
		return nil
	}
	return &offLinkError{ip: ip}
}

func (f *Front) onLinkAddr(ip netip.Addr) bool {
	if f.opts.onLink != nil {
		return f.opts.onLink(ip)
	}
	if ip.IsLoopback() {
		return true
	}
	return prefixesContain(f.localPrefixes(), ip)
}

// localPrefixes 返回本机各网卡的直连网段；读网卡有点开销，缓存 2 秒。
func (f *Front) localPrefixes() []netip.Prefix {
	f.linkMu.Lock()
	defer f.linkMu.Unlock()
	if f.linkNets != nil && time.Since(f.linkAt) < 2*time.Second {
		return f.linkNets
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		// 读不到网卡就不做检查（宁可放行，也不要把 Hub 拒之门外）。
		f.linkNets = []netip.Prefix{netip.PrefixFrom(netip.IPv4Unspecified(), 0), netip.PrefixFrom(netip.IPv6Unspecified(), 0)}
	} else {
		f.linkNets = prefixesOf(addrs)
	}
	f.linkAt = time.Now()
	return f.linkNets
}

// prefixesOf 把网卡地址列表转成网段列表（IPv4 的 16 字节写法会还原成 4 字节）。
func prefixesOf(addrs []net.Addr) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(addrs))
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		ones, bits := ipn.Mask.Size()
		if bits == 128 && ip.Is4() {
			ones -= 96
		}
		if ones < 0 {
			continue
		}
		p := netip.PrefixFrom(ip, ones)
		if !p.IsValid() {
			continue
		}
		out = append(out, p.Masked())
	}
	return out
}

func prefixesContain(ps []netip.Prefix, ip netip.Addr) bool {
	for _, p := range ps {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// onDialFail 记录一次连接失败：第一次失败标志着一次不可达期的开始。
func (f *Front) onDialFail(st *holdState) {
	now := time.Now()
	f.mu.Lock()
	if f.cur == nil {
		f.cur = &outage{start: now}
		f.opts.Logf("[front] 上游不可达，开始按住到达的请求（等待上限 %s）", f.CurrentHold())
	}
	o := f.cur
	f.mu.Unlock()
	if st != nil {
		st.o.CompareAndSwap(nil, o)
	}
}

// onDialOK 记录一次连接成功：若之前处于不可达期，这一刻就是恢复；若这个请求被按住过，记下它等了多久。
func (f *Front) onDialOK(st *holdState) {
	now := time.Now()
	f.mu.Lock()
	closed := f.cur
	if closed != nil {
		closed.end = now
		f.history = append(f.history, now.Sub(closed.start))
		if len(f.history) > 5 {
			f.history = f.history[len(f.history)-5:]
		}
		f.cur = nil
	}
	f.mu.Unlock()
	if closed != nil {
		// 恢复的这一刻，被按住的请求才刚开始陆续送达：稍等一下再汇总，后到的请求也能记进来。
		time.AfterFunc(1500*time.Millisecond, func() { f.logOutage(closed) })
	}
	if st != nil {
		if o := st.o.Load(); o != nil {
			wait := now.Sub(st.start)
			st.waitedNs.Store(int64(wait))
			o.delayed.Add(1)
			o.bumpMax(wait)
		}
	}
}

func (f *Front) logOutage(o *outage) {
	f.opts.Logf("[front] 上游恢复：不可达 %.1f 秒，期间被按住后送达 %d 个请求（最久 %.1f 秒），超时回执 %d 个",
		o.end.Sub(o.start).Seconds(), o.delayed.Load(), time.Duration(o.maxWaitNs.Load()).Seconds(), o.expired.Load())
}

// retryHint 估计「约多久之后再试」：取最近几次不可达时长的中位数，减去这次已经过去的时间；
// 已经超过预计时长还没好，就退回一个固定的 15 秒量级（不再假装知道还要多久）。
func (f *Front) retryHint() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	eta := f.opts.DefaultRetryHint
	if n := len(f.history); n > 0 {
		sorted := append([]time.Duration(nil), f.history...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		eta = sorted[n/2]
	}
	if f.cur != nil {
		if elapsed := time.Since(f.cur.start); elapsed < eta {
			eta -= elapsed
			if eta < 3*time.Second {
				eta = 3 * time.Second
			}
			return eta
		}
		return f.opts.DefaultRetryHint
	}
	return eta
}

func retrySeconds(d time.Duration) int {
	s := int((d + time.Second - 1) / time.Second)
	if s < 1 {
		s = 1
	}
	return s
}

// errorHandler 处理转发失败：等待超时回「升级中」回执；连接已接上却被掐断回「可能已执行」；客户端自己走了就什么也不写。
func (f *Front) errorHandler(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
	}
	st := stateFrom(r.Context())
	if errors.Is(err, errHoldExpired) {
		if st != nil {
			if o := st.o.Load(); o != nil {
				o.expired.Add(1)
				o.bumpMax(time.Since(st.start))
			}
		}
		secs := retrySeconds(f.retryHint())
		text := upgradingText(secs)
		if r.Method == http.MethodPost && isMCPPath(r.URL.Path) {
			var body []byte
			if st != nil {
				body = st.body
			}
			writeMCPReceipt(w, body, text, secs)
			return
		}
		writeWebReceipt(w, r, text, secs)
		return
	}

	f.logLimited("[front] 转发失败：%v", err)
	if r.Method == http.MethodPost && isMCPPath(r.URL.Path) {
		var body []byte
		if st != nil {
			body = st.body
		}
		writeMCPReceipt(w, body, interruptedText(), 5)
		return
	}
	http.Error(w, "upstream error", http.StatusBadGateway)
}

// logLimited 限流的错误日志：每秒最多一条。
func (f *Front) logLimited(format string, args ...any) {
	now := time.Now().UnixNano()
	last := f.lastErrLog.Load()
	if now-last < int64(time.Second) || !f.lastErrLog.CompareAndSwap(last, now) {
		return
	}
	f.opts.Logf(format, args...)
}

// modifyResponse：被按住过的请求，在响应头里带上等了多少毫秒（实验室验收与排查用，不含任何敏感信息）。
func (f *Front) modifyResponse(resp *http.Response) error {
	if st := stateFrom(resp.Request.Context()); st != nil {
		if ns := st.waitedNs.Load(); ns > 0 {
			resp.Header.Set("X-Relaymesh-Delayed-Ms", strconv.FormatInt(ns/int64(time.Millisecond), 10))
		}
	}
	return nil
}

// retryTransport 在 http.Transport 外面补一层：只对「连接已建立、但在收到响应头之前被掐断」且「不带请求体的 GET / HEAD」重试
// （这类请求重发没有副作用）。带请求体的请求（MCP 调用等）一概不重发，由 errorHandler 回「可能已执行」的回执。
type retryTransport struct{ f *Front }

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	for {
		resp, err := t.f.tr.RoundTrip(req)
		if err == nil {
			return resp, nil
		}
		if !safeToReplay(req) || !connBroken(err) || req.Context().Err() != nil {
			return nil, err
		}
		st := stateFrom(req.Context())
		if st == nil {
			return nil, err
		}
		wait := time.Until(st.deadline)
		if wait <= 0 {
			return nil, err
		}
		if wait > t.f.opts.DialInterval {
			wait = t.f.opts.DialInterval
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-req.Context().Done():
			timer.Stop()
			return nil, req.Context().Err()
		}
	}
}

func safeToReplay(req *http.Request) bool {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return false
	}
	return req.Body == nil || req.Body == http.NoBody
}

// connBroken 判断错误是不是「连接在收到响应前被对端掐断」。
func connBroken(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

// pollConfig 周期性读取配置文件，Hub 在设置里改了等待时长后几秒内生效。
func (f *Front) pollConfig() {
	t := time.NewTicker(f.opts.PollInterval)
	defer t.Stop()
	for {
		select {
		case <-f.stop:
			return
		case <-t.C:
			f.reloadConfig()
		}
	}
}

// reloadConfig 读一次配置文件并应用。文件缺失用默认值；内容损坏保留上一次的有效值；只在状态变化时打日志。
func (f *Front) reloadConfig() {
	f.cfgMu.Lock()
	defer f.cfgMu.Unlock()
	c, err := ReadConfig(f.opts.ConfigPath)
	var state string
	switch {
	case err == nil:
		d := time.Duration(c.HoldSeconds) * time.Second
		f.hold.Store(int64(d))
		state = "ok:" + strconv.Itoa(c.HoldSeconds)
		if state != f.cfgState {
			f.opts.Logf("[front] 等待时长已设为 %d 秒（来自配置文件）", c.HoldSeconds)
		}
	case errors.Is(err, fs.ErrNotExist):
		f.hold.Store(int64(f.opts.DefaultHold))
		state = "missing"
		if state != f.cfgState {
			f.opts.Logf("[front] 没有配置文件，等待时长用默认值 %s", f.opts.DefaultHold)
		}
	default:
		state = "bad:" + err.Error()
		if state != f.cfgState {
			f.opts.Logf("[front] 配置文件读取失败，保留当前等待时长 %s：%v", f.CurrentHold(), err)
		}
	}
	f.cfgState = state
}
