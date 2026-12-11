package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

// 重接口分道（#350，Q260 b / Q262 a，2026-12-01 用户批准）。
//
// 背景：生产机的虚拟盘被别的任务（每晚 00:10 的整盘云备份、同机其它租户）占满时，网页启动要取的那几个「重」GET
// （收件箱、会话摘要、任务清单、分支……每个都要扫一批表）会把数据库连接占满，连登录状态、未读数、hook 这些几毫秒的轻量请求
// 也得排在后面；网页端 15 秒超时放弃后立刻重来，又给服务端加了一倍的活（备份窗口的日志里 5xx 几乎全是这样来的）。
//
// 做法（三件事，同在这个文件里）：
//  1. 分道：只对「重 GET」（heavyGETRoutes 白名单，按 Gin 的路由模板匹配）限并发——同时在跑的上限是 Slots（默认 = 读连接数 − 1，
//     没开读池时 2），所以轻量请求永远有一条空连接可用；超过上限的重请求排队，排队等不到槽位（WaitMax，默认 12 秒）就回 503 + Retry-After，
//     客户端在排队期间走了就立刻退出队列、不占位。其它请求（轻量读、所有写、/mcp、SSE、终端）完全不经过这里。
//  2. 队列里合并：同一个令牌、同一个 URL（含条件请求头）的重 GET，在领头请求「还排在队里没开始执行」时合并成一次查询、结果共享；
//     领头请求一开始执行就不再接受合并。正确性来自这条规则：每个请求拿到的结果，都来自一次「开始时刻不早于它到达时刻」的查询，
//     所以不会读到比它自己到达之前已经提交的写更旧的数据（不需要版本号、不需要缓存失效）。领头的客户端中途走了、或结果是 5xx / 太大时，
//     等待者不共享，各自重新来过（受各自的排队预算约束），不会被连累失败。
//  3. 可观测：Snapshot() 给诊断接口与测试；排队过久 / 减载时限频记一行日志（带两个连接池的等待统计）。
//
// 开关：RELAYMESH_HEAVY_LANE=off 关闭（回到现行为）；RELAYMESH_HEAVY_LANE_SLOTS 指定上限（1~64）；RELAYMESH_HEAVY_LANE_WAIT_SECONDS 指定排队上限（1~120 秒）。

const (
	// HeavyLaneEnv 控制分道：off / 0 / false / no / disable(d) 关闭；其它（含不设）开启。
	HeavyLaneEnv = "RELAYMESH_HEAVY_LANE"
	// HeavyLaneSlotsEnv 是重道同时在跑的上限（1~64）；不设或非法 = 自动（读连接数 − 1，至少 1；没开读池时 2）。
	HeavyLaneSlotsEnv = "RELAYMESH_HEAVY_LANE_SLOTS"
	// HeavyLaneWaitEnv 是重请求排队等槽位的上限（秒，1~120，默认 12）。
	HeavyLaneWaitEnv = "RELAYMESH_HEAVY_LANE_WAIT_SECONDS"

	defaultLaneWait     = 12 * time.Second
	maxLaneSlots        = 64
	laneNoReadPoolSlots = 2
	// laneShareMaxBytes 是领头请求响应正文被录下来共享的上限；超过就不共享（等待者各自重来），免得一次大响应在内存里多留一份。
	laneShareMaxBytes = 8 << 20
	// laneRetryAfterSeconds 是 503 里给网页的建议等待秒数（网页会在它的基础上加抖动）。
	laneRetryAfterSeconds = 5
	// statusClientClosed 记在访问日志里的「客户端在排队期间走了」（沿用 nginx 的 499）：与 handler 自己失败的 5xx 区分开，响应本身没人收。
	statusClientClosed = 499
	// laneLogEvery 是「排队过久 / 减载」日志的最小间隔。
	laneLogEvery = 30 * time.Second
	// laneSlowQueue 是一次排队超过它就算「排队过久」，值得记一行（限频）。
	laneSlowQueue = 5 * time.Second
)

// heavyGETRoutes 是「重 GET」白名单（Gin 路由模板，只对 GET 生效）。依据是 2026-11-30 备份窗口里生产日志的聚合：
// 慢请求与 5xx 几乎全在这些接口上（它们要扫收件箱 / 会话 / 任务 / 分支等大表，或是整表列表）。
// 判断标准：一次请求会读一整批行（列表 / 摘要 / 搜索），而不是按主键取一行或读一个计数。
// 登录状态、群列表、agent-sessions、草稿、检查点等小请求故意不在里面——它们要的是「永远有连接可用」，不是被限流；
// 未读摘要（conversation-summaries?unread_only=1）与完整摘要共用一个路由，所以按请求参数放行，见 isLightVariant。
// 前端有一份对应的清单（frontend/src/api/resilience.ts 的 HEAVY_GET_PATTERNS），两边要一起改；白名单里的模板必须真实存在（lane_test.go 锁住）。
var heavyGETRoutes = map[string]struct{}{
	"/api/v1/sessions":                               {},
	"/api/v1/branches":                               {},
	"/api/v1/conversation-summaries":                 {},
	"/api/v1/conversations/:id/messages":             {},
	"/api/v1/work-items":                             {},
	"/api/v1/tasks":                                  {},
	"/api/v1/search":                                 {},
	"/api/v1/workflows/:workflow_id/inbox":           {},
	"/api/v1/workflows/:workflow_id/work-updates":    {},
	"/api/v1/workflows/:workflow_id/branch-feed":     {},
	"/api/v1/workflows/:workflow_id/sessions":        {},
	"/api/v1/workflows/:workflow_id/sessions/bodies": {},
	"/api/v1/workflows/:workflow_id/confirms":        {},
	"/api/v1/workflows/:workflow_id/confirms/board":  {},
	"/api/v1/workflows/:workflow_id/docs":            {},
	"/api/v1/capsule-reminders":                      {}, // 恢复胶囊提醒的设置页清单：逐个工作流现算事实（#348）
}

// LaneConfig 是分道的运行参数。
type LaneConfig struct {
	Enabled bool
	// Slots 是重道同时在跑的上限（≥1）。
	Slots int
	// WaitMax 是一个重请求在队里等槽位的上限（从它到达算起）；超过就 503。
	WaitMax time.Duration
}

// LaneConfigFromEnv 读环境变量；readConns 是只读连接组的条数（0 = 没启用），用来算自动的 Slots。
func LaneConfigFromEnv(readConns int) LaneConfig {
	cfg := LaneConfig{Enabled: true, WaitMax: defaultLaneWait}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(HeavyLaneEnv))) {
	case "off", "0", "false", "no", "disable", "disabled":
		cfg.Enabled = false
	}
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(HeavyLaneSlotsEnv))); err == nil && n >= 1 {
		if n > maxLaneSlots {
			n = maxLaneSlots
		}
		cfg.Slots = n
	}
	if cfg.Slots == 0 {
		cfg.Slots = autoLaneSlots(readConns)
	}
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(HeavyLaneWaitEnv))); err == nil && n >= 1 {
		if n > 120 {
			n = 120
		}
		cfg.WaitMax = time.Duration(n) * time.Second
	}
	return cfg
}

// autoLaneSlots：读池 N 条 → N−1（给轻量请求至少留一条）；没开读池（单连接）→ 2（轻量请求最多排在两个重请求后面，而不是所有重请求后面）。
func autoLaneSlots(readConns int) int {
	if readConns <= 0 {
		return laneNoReadPoolSlots
	}
	if readConns <= 2 {
		return 1
	}
	return readConns - 1
}

// LaneStats 是分道自进程启动以来的统计。
type LaneStats struct {
	Enabled     bool    `json:"enabled"`
	Slots       int     `json:"slots"`
	WaitMaxSec  float64 `json:"wait_max_seconds"`
	Inflight    int64   `json:"inflight"`
	Waiting     int64   `json:"waiting"`   // 在队里等槽位的领头请求
	Following   int64   `json:"following"` // 搭在某个排队中的领头请求后面、等它结果的请求
	MaxInflight int64   `json:"max_inflight"`
	MaxWaiting  int64   `json:"max_waiting"`
	Served      int64   `json:"served"`    // 拿到槽位并执行过的重请求
	Merged      int64   `json:"merged"`    // 搭了别人的结果、自己没有执行的重请求
	Shed        int64   `json:"shed"`      // 排队超时被拒绝（503）
	Abandoned   int64   `json:"abandoned"` // 排队 / 等待期间客户端走了
	WaitTotalMs int64   `json:"wait_total_ms"`
	WaitMaxMs   int64   `json:"wait_max_ms"`
}

// Lane 是重接口分道（见文件头）。零值不可用，用 NewLane。
type Lane struct {
	cfg LaneConfig
	sem chan struct{}

	mu      sync.Mutex
	flights map[string]*laneFlight

	inflight, waiting, following atomic.Int64
	maxInflight, maxWaiting      atomic.Int64
	served, merged, shed         atomic.Int64
	abandoned                    atomic.Int64
	waitTotalNs, waitMaxNs       atomic.Int64
	lastLog                      atomic.Int64 // 上一次记日志的时刻（UnixNano）
	poolStats                    func() string
	now                          func() time.Time // 测试用
	shareMax                     int              // 响应正文共享的大小上限（测试里调小）
}

// NewLane 按配置建一个分道；cfg.Enabled=false 时 Middleware 直接放行。
func NewLane(cfg LaneConfig) *Lane {
	if cfg.Slots < 1 {
		cfg.Slots = 1
	}
	if cfg.WaitMax <= 0 {
		cfg.WaitMax = defaultLaneWait
	}
	return &Lane{
		cfg:      cfg,
		sem:      make(chan struct{}, cfg.Slots),
		flights:  make(map[string]*laneFlight),
		now:      time.Now,
		shareMax: laneShareMaxBytes,
	}
}

// SetPoolStatsReporter 接上「两个连接池的等待统计」的一行文字，记日志时带上它（可不设）。
func (l *Lane) SetPoolStatsReporter(f func() string) { l.poolStats = f }

// Config 返回生效的配置。
func (l *Lane) Config() LaneConfig { return l.cfg }

// Snapshot 返回统计快照。
func (l *Lane) Snapshot() LaneStats {
	if l == nil {
		return LaneStats{}
	}
	return LaneStats{
		Enabled:     l.cfg.Enabled,
		Slots:       l.cfg.Slots,
		WaitMaxSec:  l.cfg.WaitMax.Seconds(),
		Inflight:    l.inflight.Load(),
		Waiting:     l.waiting.Load(),
		Following:   l.following.Load(),
		MaxInflight: l.maxInflight.Load(),
		MaxWaiting:  l.maxWaiting.Load(),
		Served:      l.served.Load(),
		Merged:      l.merged.Load(),
		Shed:        l.shed.Load(),
		Abandoned:   l.abandoned.Load(),
		WaitTotalMs: l.waitTotalNs.Load() / int64(time.Millisecond),
		WaitMaxMs:   l.waitMaxNs.Load() / int64(time.Millisecond),
	}
}

// laneFlight 是同一个 key 上的一次「领头执行」：followers 等它的结果。
type laneFlight struct {
	startedCh chan struct{} // 领头拿到槽位、开始执行时关闭：此后不再接受新的合并
	done      chan struct{} // 领头结束（有结果或放弃）时关闭
	started   bool          // 受 Lane.mu 保护
	res       *laneResult   // done 关闭之前写好；nil = 没有可共享的结果，等待者各自重来
}

// laneResult 是可共享的响应：状态码、handler 自己加的响应头与正文。
type laneResult struct {
	status int
	header http.Header
	body   []byte
}

// isHeavy 判断一个路由模板是不是重 GET。
func isHeavyGETRoute(fullPath string) bool {
	_, ok := heavyGETRoutes[fullPath]
	return ok
}

// summariesRoute 是会话摘要的路由模板：同一个接口有两种查法——完整摘要（每个会话合并六路消息流，四十多条查询，是重的）
// 与 unread_only 变体（只算未读数，侧栏徽标用的，几个计数查询）。
const summariesRoute = "/api/v1/conversation-summaries"

// isLightVariant 判断白名单里的路由上，这一个请求是不是轻量变体：是就不进分道。
// 侧栏在每个实时事件之后都会重取未读数，它要的是「永远有连接可用」；让它排在三个重请求后面，等于把分道想保护的东西丢了
// （实验室备份窗口仿真里，分道开着时这个探针的 p95 比不开还差，见 D-510）。
// 判断与处理函数共用 unreadOnlyRequested，网页端 resilience.ts 的 isHeavyGetRequest 也有对应的一份。
func isLightVariant(c *gin.Context) bool {
	return c.FullPath() == summariesRoute && unreadOnlyRequested(c)
}

// laneKeyHeaders 参与合并键的请求头：令牌不同、条件请求头不同（ETag / 304 的结果取决于它们）的请求不合并。
var laneKeyHeaders = []string{"Authorization", "X-Terminal-Unlock", "If-None-Match", "If-Modified-Since"}

func laneKey(c *gin.Context) string {
	h := sha256.New()
	for _, name := range laneKeyHeaders {
		_, _ = h.Write([]byte(c.GetHeader(name)))
		_, _ = h.Write([]byte{0})
	}
	_, _ = h.Write([]byte(c.Request.Method))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(c.Request.URL.RequestURI()))
	return hex.EncodeToString(h.Sum(nil))
}

// Middleware 返回 Gin 中间件：非重 GET 原样放行。要挂在鉴权中间件之后（未登录的请求不该占槽位）。
func (l *Lane) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if l == nil || !l.cfg.Enabled || c.Request.Method != http.MethodGet || !isHeavyGETRoute(c.FullPath()) || isLightVariant(c) {
			c.Next()
			return
		}
		l.serveHeavy(c)
	}
}

// serveHeavy 处理一个重 GET：合并 / 排队 / 执行 / 减载。
func (l *Lane) serveHeavy(c *gin.Context) {
	arrived := l.now()
	deadline := arrived.Add(l.cfg.WaitMax)
	key := laneKey(c)

	for {
		l.mu.Lock()
		f := l.flights[key]
		if f != nil && !f.started {
			l.mu.Unlock()
			switch l.follow(c, f, deadline) {
			case followShared, followGone, followShed:
				return
			}
			// followRetry：领头放弃了（客户端走了 / 超时 / 5xx / 太大），重新来过，预算不重置
			if !l.now().Before(deadline) {
				l.rejectBusy(c, arrived)
				return
			}
			continue
		}
		// 没有可加入的领头：自己领头（旧的、已开始执行的领头不受影响，它收尾时只删自己）
		nf := &laneFlight{startedCh: make(chan struct{}), done: make(chan struct{})}
		l.flights[key] = nf
		l.mu.Unlock()
		l.lead(c, key, nf, arrived, deadline)
		return
	}
}

type followOutcome int

const (
	followShared followOutcome = iota // 用了领头的结果，响应已写完
	followRetry                       // 领头没给结果，调用方重新来过
	followGone                        // 客户端走了
	followShed                        // 排队预算用完，已回 503
)

// follow 在领头请求排队期间等它：领头开始执行后无限期等结果（只受客户端取消约束，和自己执行一样）；领头开始之前预算用完就减载。
func (l *Lane) follow(c *gin.Context, f *laneFlight, deadline time.Time) followOutcome {
	ctx := c.Request.Context()
	l.following.Add(1)
	defer l.following.Add(-1)
	timer := time.NewTimer(deadline.Sub(l.now()))
	defer timer.Stop()
	select {
	case <-f.startedCh:
	case <-f.done:
	case <-ctx.Done():
		l.abandoned.Add(1)
		c.AbortWithStatus(statusClientClosed)
		return followGone
	case <-timer.C:
		l.rejectBusy(c, deadline.Add(-l.cfg.WaitMax))
		return followShed
	}
	select {
	case <-f.done:
	case <-ctx.Done():
		l.abandoned.Add(1)
		c.AbortWithStatus(statusClientClosed)
		return followGone
	}
	if f.res == nil {
		return followRetry
	}
	replay(c, f.res)
	l.merged.Add(1)
	return followShared
}

// lead 排队拿槽位、执行 handler 链，并把可共享的结果交给等待者。
func (l *Lane) lead(c *gin.Context, key string, f *laneFlight, arrived, deadline time.Time) {
	ctx := c.Request.Context()
	published := false
	publish := func(res *laneResult) {
		l.mu.Lock()
		if l.flights[key] == f {
			delete(l.flights, key)
		}
		f.res = res
		l.mu.Unlock()
		published = true
		close(f.done)
	}
	defer func() {
		if !published { // 排队失败 / handler panic：不留共享结果，等待者各自重来
			publish(nil)
		}
	}()

	// 排队拿槽位
	w := l.waiting.Add(1)
	bumpMax(&l.maxWaiting, w)
	timer := time.NewTimer(deadline.Sub(l.now()))
	acquired := false
	select {
	case l.sem <- struct{}{}:
		acquired = true
	case <-ctx.Done():
	case <-timer.C:
	}
	timer.Stop()
	l.waiting.Add(-1)
	if !acquired {
		if ctx.Err() != nil {
			l.abandoned.Add(1)
			c.AbortWithStatus(statusClientClosed)
			return
		}
		publish(nil)
		l.rejectBusy(c, arrived)
		return
	}
	queued := l.now().Sub(arrived)
	l.recordWait(queued)
	if queued >= laneSlowQueue {
		l.logLimited("重道排队过久", queued)
	}

	// 开始执行：此后不再接受合并
	l.mu.Lock()
	f.started = true
	l.mu.Unlock()
	close(f.startedCh)
	n := l.inflight.Add(1)
	bumpMax(&l.maxInflight, n)
	l.served.Add(1)
	defer func() {
		l.inflight.Add(-1)
		<-l.sem
	}()

	orig := c.Writer
	rec := &laneRecorder{ResponseWriter: orig, limit: l.shareMax}
	before := orig.Header().Clone()
	c.Writer = rec
	c.Next()
	c.Writer = orig

	status := orig.Status()
	// 可共享：领头的客户端还在（否则 handler 多半是因 context canceled 失败的）、不是 5xx、没超过大小上限
	if ctx.Err() == nil && status < http.StatusInternalServerError && !rec.overflow {
		publish(&laneResult{status: status, header: headerDiff(before, orig.Header()), body: append([]byte(nil), rec.buf.Bytes()...)})
	}
}

// rejectBusy 回 503 + Retry-After 并记一次减载。
func (l *Lane) rejectBusy(c *gin.Context, arrived time.Time) {
	l.shed.Add(1)
	l.logLimited("重道排队超时，已拒绝一个请求（503）", l.now().Sub(arrived))
	c.Header("Retry-After", strconv.Itoa(laneRetryAfterSeconds))
	c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
		"error":               "server_busy",
		"message":             "服务器此刻比较忙，请稍后重试",
		"retry_after_seconds": laneRetryAfterSeconds,
	})
}

func (l *Lane) recordWait(d time.Duration) {
	ns := d.Nanoseconds()
	l.waitTotalNs.Add(ns)
	for {
		cur := l.waitMaxNs.Load()
		if ns <= cur || l.waitMaxNs.CompareAndSwap(cur, ns) {
			return
		}
	}
}

func bumpMax(m *atomic.Int64, v int64) {
	for {
		cur := m.Load()
		if v <= cur || m.CompareAndSwap(cur, v) {
			return
		}
	}
}

// logLimited 限频地记一行（至多每 laneLogEvery 一行），带当前统计与两个连接池的等待情况。
func (l *Lane) logLimited(what string, d time.Duration) {
	nowNs := l.now().UnixNano()
	last := l.lastLog.Load()
	if last != 0 && nowNs-last < int64(laneLogEvery) {
		return
	}
	if !l.lastLog.CompareAndSwap(last, nowNs) {
		return
	}
	s := l.Snapshot()
	extra := ""
	if l.poolStats != nil {
		extra = "；" + l.poolStats()
	}
	log.Printf("[lane] %s（%.1f 秒）：上限 %d，在跑 %d，排队 %d，累计 执行 %d / 合并 %d / 减载 %d / 排队中走掉 %d%s",
		what, d.Seconds(), s.Slots, s.Inflight, s.Waiting, s.Served, s.Merged, s.Shed, s.Abandoned, extra)
}

// replay 把领头的结果写给一个等待者。
func replay(c *gin.Context, r *laneResult) {
	h := c.Writer.Header()
	for k, v := range r.header {
		h[k] = append([]string(nil), v...)
	}
	c.Writer.WriteHeader(r.status)
	if len(r.body) > 0 {
		_, _ = c.Writer.Write(r.body)
	}
	c.Abort()
}

// laneRecorder 一边写给真正的响应、一边录下正文（超过上限就放弃录，标记 overflow）。
type laneRecorder struct {
	gin.ResponseWriter
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (r *laneRecorder) Write(p []byte) (int, error) {
	n, err := r.ResponseWriter.Write(p)
	r.capture(p[:n])
	return n, err
}

func (r *laneRecorder) WriteString(s string) (int, error) {
	n, err := r.ResponseWriter.WriteString(s)
	r.capture([]byte(s[:n]))
	return n, err
}

func (r *laneRecorder) capture(p []byte) {
	if r.overflow || len(p) == 0 {
		return
	}
	if r.buf.Len()+len(p) > r.limit {
		r.overflow = true
		r.buf.Reset()
		return
	}
	r.buf.Write(p)
}

// replaySkipHeaders 不随结果重放的响应头：长度 / 编码由各自的响应链决定；令牌续期、Cookie 是每个请求自己的。
var replaySkipHeaders = map[string]struct{}{
	"Content-Length":    {},
	"Content-Encoding":  {},
	"Transfer-Encoding": {},
	"Connection":        {},
	"Vary":              {},
	"Set-Cookie":        {},
	"X-Renewed-Token":   {},
}

// headerDiff 返回 handler 执行期间新增 / 改动的响应头（去掉不重放的那几个）。
func headerDiff(before, after http.Header) http.Header {
	out := http.Header{}
	for k, v := range after {
		if _, skip := replaySkipHeaders[http.CanonicalHeaderKey(k)]; skip {
			continue
		}
		if !laneSameStrings(before[k], v) {
			out[k] = append([]string(nil), v...)
		}
	}
	return out
}

func laneSameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
