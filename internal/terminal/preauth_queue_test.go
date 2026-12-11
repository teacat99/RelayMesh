package terminal

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// #398 预认证排队：并发名额满时按先进先出排队，而不是立刻 429。
// 这些测试守的是排队的边界——先进先出、来源自己名额满时不堵别人、超时 / 取消不占名额不留幽灵、
// 速率超限不排队、队列有上限、高并发下名额不泄漏也不超发——以及它接进握手入口之后的行为。

// newTestLimiter 造一个上限很小的限流器：不必真开十几条连接，速率上限放到不碍事。
func newTestLimiter(maxConns, maxPerIP int, wait time.Duration) *preAuthLimiter {
	l := newPreAuthLimiter(time.Now, wait)
	l.maxConns, l.maxPerIP = maxConns, maxPerIP
	l.ratePerMin = 1 << 30
	return l
}

type acquireOutcome struct {
	res    preAuthResult
	waited time.Duration
}

// goAcquire 在后台取名额（会排队），结果从通道里拿。
func goAcquire(l *preAuthLimiter, ctx context.Context, ip string) <-chan acquireOutcome {
	ch := make(chan acquireOutcome, 1)
	go func() {
		res, waited := l.acquire(ctx, ip)
		ch <- acquireOutcome{res, waited}
	}()
	return ch
}

// waitQueued 等到队列里正好有 n 个人：用它保证几个等待者进队的先后次序是确定的。
func waitQueued(t *testing.T, l *preAuthLimiter, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for l.queueLen() != n {
		if time.Now().After(deadline) {
			t.Fatalf("队列里应有 %d 个等待者，实际 %d", n, l.queueLen())
		}
		time.Sleep(time.Millisecond)
	}
}

func mustResult(t *testing.T, name string, ch <-chan acquireOutcome) acquireOutcome {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(3 * time.Second):
		t.Fatalf("%s：3 秒内没有结果", name)
		return acquireOutcome{}
	}
}

func mustPending(t *testing.T, name string, ch <-chan acquireOutcome) {
	t.Helper()
	select {
	case r := <-ch:
		t.Fatalf("%s：还不该有结果，得到 %+v", name, r)
	case <-time.After(60 * time.Millisecond):
	}
}

func mustAdmit(t *testing.T, l *preAuthLimiter, ip string) {
	t.Helper()
	if res, waited := l.acquire(context.Background(), ip); res != preAuthAdmitted || waited != 0 {
		t.Fatalf("%s 应立刻放行：res=%v waited=%v", ip, res, waited)
	}
}

// assertIdle 断言名额、来源计数、队列都回到空：任何泄漏都会留下非零的计数。
func assertIdle(t *testing.T, l *preAuthLimiter) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total != 0 || len(l.perIP) != 0 || len(l.queue) != 0 || len(l.queuedPerIP) != 0 {
		t.Fatalf("限流器应回到空闲：total=%d perIP=%v queue=%d queuedPerIP=%v", l.total, l.perIP, len(l.queue), l.queuedPerIP)
	}
}

func TestPreAuthQueueGrantsInArrivalOrder(t *testing.T) {
	l := newTestLimiter(2, 2, 5*time.Second)
	ctx := context.Background()
	mustAdmit(t, l, "a")
	mustAdmit(t, l, "b") // 全局 2 个名额占满

	c := goAcquire(l, ctx, "c")
	waitQueued(t, l, 1)
	d := goAcquire(l, ctx, "d")
	waitQueued(t, l, 2)
	e := goAcquire(l, ctx, "e")
	waitQueued(t, l, 3)
	mustPending(t, "c", c)
	mustPending(t, "d", d)
	mustPending(t, "e", e)

	l.release("a")
	if r := mustResult(t, "c", c); r.res != preAuthAdmitted || r.waited <= 0 {
		t.Fatalf("先到的 c 应先放行且记下等了多久: %+v", r)
	}
	mustPending(t, "d", d)
	mustPending(t, "e", e)

	l.release("b")
	if r := mustResult(t, "d", d); r.res != preAuthAdmitted {
		t.Fatalf("d 应第二个放行: %+v", r)
	}
	mustPending(t, "e", e)

	l.release("c")
	if r := mustResult(t, "e", e); r.res != preAuthAdmitted {
		t.Fatalf("e 应最后放行: %+v", r)
	}
	l.release("d")
	l.release("e")
	assertIdle(t, l)
}

func TestPreAuthQueueSkipsASourceAtItsOwnCapWithoutBlockingOthers(t *testing.T) {
	l := newTestLimiter(4, 1, 5*time.Second)
	ctx := context.Background()
	for _, ip := range []string{"a", "b", "c", "d"} {
		mustAdmit(t, l, ip) // 全局占满，且每个来源都到了单来源上限 1
	}
	a2 := goAcquire(l, ctx, "a") // 来源 a 自己的名额满了，排在最前
	waitQueued(t, l, 1)
	e := goAcquire(l, ctx, "e")
	waitQueued(t, l, 2)

	l.release("b") // 全局空出 1 个：a2 的来源仍到顶，必须被跳过；排在它后面的 e 先放行
	if r := mustResult(t, "e", e); r.res != preAuthAdmitted {
		t.Fatalf("e 不该被排在前面但自己来源已满的 a2 堵住: %+v", r)
	}
	mustPending(t, "a2", a2)

	l.release("a") // a 自己的名额释放了，a2 才轮到
	if r := mustResult(t, "a2", a2); r.res != preAuthAdmitted {
		t.Fatalf("a 释放后 a2 应放行: %+v", r)
	}
	for _, ip := range []string{"a", "c", "d", "e"} {
		l.release(ip)
	}
	assertIdle(t, l)
}

func TestPreAuthQueueTimesOutAndLeavesNoTrace(t *testing.T) {
	l := newTestLimiter(1, 1, 80*time.Millisecond)
	mustAdmit(t, l, "a")

	res, waited := l.acquire(context.Background(), "b")
	if res != preAuthBusy {
		t.Fatalf("等到期限也没有空位应返回 Busy: %v", res)
	}
	if waited < 70*time.Millisecond || waited > 2*time.Second {
		t.Fatalf("应等满约 80ms 才拒绝: %v", waited)
	}
	if n := l.queueLen(); n != 0 {
		t.Fatalf("超时的等待者必须从队列里摘掉: %d", n)
	}
	l.mu.Lock()
	leftover := len(l.queuedPerIP)
	l.mu.Unlock()
	if leftover != 0 {
		t.Fatalf("超时的等待者不能留下来源队位计数: %d", leftover)
	}

	// 没有幽灵：a 释放后，名额不会被已经走掉的 b 占着
	l.release("a")
	mustAdmit(t, l, "c")
	l.release("c")
	assertIdle(t, l)
}

func TestPreAuthQueueGivesUpWhenTheRequestIsCanceled(t *testing.T) {
	l := newTestLimiter(1, 1, 30*time.Second)
	mustAdmit(t, l, "a")
	cctx, cancel := context.WithCancel(context.Background())
	b := goAcquire(l, cctx, "b")
	waitQueued(t, l, 1)

	start := time.Now()
	cancel()
	r := mustResult(t, "b", b)
	if r.res != preAuthCanceled {
		t.Fatalf("排队期间请求断开应返回 Canceled，得到 %v", r.res)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("取消后应立刻放弃等待，而不是等满 30 秒: %v", time.Since(start))
	}
	if n := l.queueLen(); n != 0 {
		t.Fatalf("取消的等待者必须从队列里摘掉: %d", n)
	}
	l.release("a")
	assertIdle(t, l)
}

func TestPreAuthQueueDoesNotQueueRateLimitedAttempts(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	l := newPreAuthLimiter(func() time.Time { return now }, 30*time.Second)
	l.maxConns, l.maxPerIP = 16, 16 // 并发不是瓶颈，要碰到的是每分钟的速率上限
	ctx := context.Background()
	for i := 0; i < preAuthRatePerMinute; i++ {
		if res, _ := l.acquire(ctx, "a"); res != preAuthAdmitted {
			t.Fatalf("第 %d 次应放行: %v", i+1, res)
		}
		l.release("a")
	}
	start := time.Now()
	res, waited := l.acquire(ctx, "a")
	if res != preAuthRateLimited || waited != 0 || time.Since(start) > time.Second {
		t.Fatalf("速率超限应立刻拒绝、不排队（等也没用）: res=%v waited=%v 用时 %v", res, waited, time.Since(start))
	}
	if n := l.queueLen(); n != 0 {
		t.Fatalf("速率超限的请求不得进队: %d", n)
	}
	// 其他来源不受影响；窗口过去后本来源恢复
	mustAdmit(t, l, "b")
	l.release("b")
	now = now.Add(61 * time.Second)
	mustAdmit(t, l, "a")
	l.release("a")
	assertIdle(t, l)
}

func TestPreAuthQueueIsBoundedInTotalAndPerSource(t *testing.T) {
	l := newTestLimiter(1, 1, 5*time.Second)
	l.queueMax, l.queuePerIP = 3, 2
	ctx := context.Background()
	mustAdmit(t, l, "hold")

	q1 := goAcquire(l, ctx, "x")
	waitQueued(t, l, 1)
	q2 := goAcquire(l, ctx, "x")
	waitQueued(t, l, 2)

	// 单来源占满队位（2）：x 再来立刻被拒，不排队
	start := time.Now()
	if res, waited := l.acquire(ctx, "x"); res != preAuthBusy || waited != 0 || time.Since(start) > time.Second {
		t.Fatalf("单来源队位满应立刻 Busy: res=%v waited=%v 用时 %v", res, waited, time.Since(start))
	}
	q3 := goAcquire(l, ctx, "y")
	waitQueued(t, l, 3)
	// 总队满（3）：别的来源也立刻被拒
	start = time.Now()
	if res, waited := l.acquire(ctx, "z"); res != preAuthBusy || waited != 0 || time.Since(start) > time.Second {
		t.Fatalf("队列满应立刻 Busy: res=%v waited=%v 用时 %v", res, waited, time.Since(start))
	}
	if n := l.queueLen(); n != 3 {
		t.Fatalf("被拒的请求不得改变队列: %d", n)
	}

	// 先进先出：hold 释放 → q1；q1（来源 x）释放 → q2（也是 x）；再释放 → q3
	l.release("hold")
	if r := mustResult(t, "q1", q1); r.res != preAuthAdmitted {
		t.Fatalf("q1: %+v", r)
	}
	mustPending(t, "q2", q2)
	l.release("x")
	if r := mustResult(t, "q2", q2); r.res != preAuthAdmitted {
		t.Fatalf("q2: %+v", r)
	}
	mustPending(t, "q3", q3)
	l.release("x")
	if r := mustResult(t, "q3", q3); r.res != preAuthAdmitted {
		t.Fatalf("q3: %+v", r)
	}
	l.release("y")
	assertIdle(t, l)
}

func TestPreAuthQueueDisabledKeepsTheOldImmediateRejection(t *testing.T) {
	l := newTestLimiter(1, 1, -1)
	mustAdmit(t, l, "a")
	start := time.Now()
	if res, waited := l.acquire(context.Background(), "b"); res != preAuthBusy || waited != 0 || time.Since(start) > time.Second {
		t.Fatalf("关闭排队时并发满应立刻 Busy: res=%v waited=%v 用时 %v", res, waited, time.Since(start))
	}
	l.release("a")
	assertIdle(t, l)
}

func TestPreAuthQueueDefaultsWait(t *testing.T) {
	// 8 秒的依据：一个名额占约 0.3～0.6 秒（含一个跨公网的往返），单来源 4 个名额，20 台排完要 2.5～3 秒，再留余量；
	// 又必须短于 Agent 拨号的整体期限（20 秒）。取回 3 秒会让队尾擦着期限吃 429、再被拖进 60～120 秒的慢重试。
	if l := newPreAuthLimiter(time.Now, 0); l.queueWait != defaultPreAuthQueueWait || defaultPreAuthQueueWait != 8*time.Second {
		t.Fatalf("零值应取默认 8 秒: %v", l.queueWait)
	}
	if l := newPreAuthLimiter(time.Now, -1); l.queueWait > 0 {
		t.Fatalf("负数应关闭排队: %v", l.queueWait)
	}
	l := newPreAuthLimiter(time.Now, 0)
	if l.maxConns != termproto.MaxPreAuthConns || l.maxPerIP != termproto.MaxPreAuthPerIP || l.ratePerMin != preAuthRatePerMinute {
		t.Fatalf("并发 / 速率上限必须原样取生产常量（排队不放松防护）: %d %d %d", l.maxConns, l.maxPerIP, l.ratePerMin)
	}
	if preAuthQueueMax != 64 || preAuthQueuePerIP != 32 || l.queueMax != 64 || l.queuePerIP != 32 {
		t.Fatalf("排队者总数上限应是 64、单个来源 32（方案卡 Q339 的口径）: %d / %d，限流器里 %d / %d", preAuthQueueMax, preAuthQueuePerIP, l.queueMax, l.queuePerIP)
	}
}

// 排队的尝试也算一次握手尝试：否则一个来源可以靠「不断排队」绕开每分钟的速率上限。
func TestPreAuthQueueAttemptsCountTowardTheRateLimit(t *testing.T) {
	l := newTestLimiter(1, 1, 30*time.Millisecond)
	l.ratePerMin = 3
	ctx := context.Background()
	mustAdmit(t, l, "a") // 第 1 次：占着唯一的名额
	for i := 2; i <= 3; i++ {
		if res, _ := l.acquire(ctx, "a"); res != preAuthBusy { // 第 2、3 次：排队，等到期限也没等到
			t.Fatalf("第 %d 次应排队后超时（Busy）: %v", i, res)
		}
	}
	start := time.Now()
	if res, waited := l.acquire(ctx, "a"); res != preAuthRateLimited || waited != 0 || time.Since(start) > time.Second {
		t.Fatalf("前面排过队的两次也要计入速率，第 4 次应立刻 RateLimited: res=%v waited=%v 用时 %v", res, waited, time.Since(start))
	}
	l.release("a")
	assertIdle(t, l)
}

// 争抢压力：很多请求同时取名额，一部分排队放行、一部分超时、一部分被取消。名额永远不超发，结束后一个不漏。
// 这是放行与超时 / 取消同时发生那种竞态的主要防线（配合 -race）。
func TestPreAuthQueueNeverLeaksOrOvercommitsUnderContention(t *testing.T) {
	const (
		maxConns = 3
		maxPerIP = 2
		sources  = 5
	)
	l := newTestLimiter(maxConns, maxPerIP, 3*time.Millisecond)
	var holders atomic.Int32
	var perSrc [sources]atomic.Int32
	var overCommit atomic.Int32
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for g := 0; g < 64; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			src := g % sources
			ip := fmt.Sprintf("10.0.0.%d", src)
			for i := 0; i < 40; i++ {
				ctx, cancel := context.WithCancel(context.Background())
				if (g+i)%7 == 0 { // 一部分请求在排队期间自己断开
					go func(d time.Duration) { time.Sleep(d); cancel() }(time.Duration((g+i)%3) * time.Millisecond)
				}
				res, _ := l.acquire(ctx, ip)
				cancel()
				if res != preAuthAdmitted {
					continue
				}
				admitted.Add(1)
				if holders.Add(1) > maxConns || perSrc[src].Add(1) > maxPerIP {
					overCommit.Add(1)
				}
				time.Sleep(time.Duration((g*31+i)%3) * 200 * time.Microsecond)
				perSrc[src].Add(-1)
				holders.Add(-1)
				l.release(ip)
			}
		}(g)
	}
	wg.Wait()
	if n := overCommit.Load(); n != 0 {
		t.Fatalf("名额被超发 %d 次（全局 %d / 单来源 %d）", n, maxConns, maxPerIP)
	}
	if admitted.Load() == 0 {
		t.Fatal("压力里一次都没放行，测试没有意义")
	}
	assertIdle(t, l)
}

// ---------- 接进握手入口之后 ----------

func withPreAuthQueueWait(d time.Duration) envOption {
	return func(o *Options, _ *testEnv) { o.PreAuthQueueWait = d }
}

type rawDial struct {
	ws   *websocket.Conn
	resp *http.Response
	err  error
}

// 一个来源的并发名额满了之后，后到的握手排队等空位、而不是吃 429；名额一腾出来就依次放行。
func TestPreAuthQueueAdmitsABurstFromOneAddressOnceSlotsFree(t *testing.T) {
	e := newTestEnv(t) // 默认排队等待（8 秒）
	const ip = "198.51.100.21"
	capN := termproto.MaxPreAuthPerIP

	holders := fillPreAuthSlots(t, e, ip)
	defer func() {
		for _, c := range holders {
			c.CloseNow()
		}
	}()

	burst := 2 * capN
	results := make(chan rawDial, burst)
	for i := 0; i < burst; i++ {
		go func() {
			ws, resp, err := e.dialRaw(xff(ip))
			results <- rawDial{ws, resp, err}
		}()
	}

	// 名额满着：后到的都在排队，既没有被接受、也没有吃 429
	select {
	case r := <-results:
		if r.ws != nil {
			r.ws.CloseNow()
		}
		t.Fatalf("并发名额满时，后到的握手应排队等待，不该立刻有结果: err=%v resp=%+v", r.err, r.resp)
	case <-time.After(300 * time.Millisecond):
	}

	// 先到的释放名额：排队的依次进来；每个进来的立刻关掉，把名额让给后面的
	for _, c := range holders {
		c.CloseNow()
	}
	holders = nil
	for i := 0; i < burst; i++ {
		select {
		case r := <-results:
			if r.err != nil || r.ws == nil {
				code := 0
				if r.resp != nil {
					code = r.resp.StatusCode
				}
				t.Fatalf("排队的握手应在名额腾出后被接受（第 %d 个，HTTP %d）: %v", i+1, code, r.err)
			}
			r.ws.CloseNow()
		case <-time.After(5 * time.Second):
			t.Fatalf("排队的握手 5 秒内没有全部通过，只过了 %d / %d", i, burst)
		}
	}
}

// fillPreAuthSlots 把一个来源的并发名额占满（原始 WebSocket 连接，不做应用层握手），返回这些连接。
func fillPreAuthSlots(t *testing.T, e *testEnv, ip string) []*websocket.Conn {
	t.Helper()
	var conns []*websocket.Conn
	for i := 0; i < termproto.MaxPreAuthPerIP; i++ {
		ws, _, err := e.dialRaw(xff(ip))
		if err != nil {
			for _, c := range conns {
				c.CloseNow()
			}
			t.Fatalf("第 %d 个预认证连接应被接受: %v", i+1, err)
		}
		conns = append(conns, ws)
	}
	return conns
}

// 排队中的客户端自己断开：服务端要把它从队列里摘掉，不能让它占着队位到期限，更不能之后白白占走一个刚腾出的名额。
func TestPreAuthQueuedHandshakeLeavesWhenTheClientHangsUp(t *testing.T) {
	e := newTestEnv(t, withPreAuthQueueWait(30*time.Second))
	const ip = "198.51.100.24"
	holders := fillPreAuthSlots(t, e, ip)
	defer func() {
		for _, c := range holders {
			c.CloseNow()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dialed := make(chan error, 1)
	go func() {
		_, _, err := websocket.Dial(ctx, e.agentURL(), &websocket.DialOptions{
			Subprotocols: []string{termproto.SubprotocolAgent},
			HTTPHeader:   xff(ip),
		})
		dialed <- err
	}()
	waitQueued(t, e.hub.pre, 1)

	cancel() // 客户端放弃
	select {
	case err := <-dialed:
		if err == nil {
			t.Fatal("客户端取消之后不该握手成功")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("客户端取消之后拨号没有返回")
	}
	waitQueued(t, e.hub.pre, 0) // 服务端一侧的等待者也要及时摘掉，而不是等满 30 秒

	// 没有幽灵：腾出一个名额后，新来的握手立刻被接受，而不是被已经走掉的那个占着
	holders[0].CloseNow()
	ws, _, err := e.dialRaw(xff(ip))
	if err != nil {
		t.Fatalf("名额腾出后新的握手应被接受: %v", err)
	}
	holders = append(holders, ws)
}

// Hub 开始关闭时（Shutdown 的第一步是取消 bgCtx）排队的握手要立刻放弃，并答复 503：
// 不拖住关停，也不让 Agent 吃到 429 触发的「慢重试」（Hub 重启时正是这批最需要尽快重连）。
func TestPreAuthQueuedHandshakeGivesUpWhenTheHubCloses(t *testing.T) {
	e := newTestEnv(t, withPreAuthQueueWait(30*time.Second))
	const ip = "198.51.100.25"
	holders := fillPreAuthSlots(t, e, ip)
	defer func() {
		for _, c := range holders {
			c.CloseNow()
		}
	}()

	result := make(chan rawDial, 1)
	go func() {
		ws, resp, err := e.dialRaw(xff(ip))
		result <- rawDial{ws, resp, err}
	}()
	waitQueued(t, e.hub.pre, 1)

	start := time.Now()
	e.hub.bgCancel()
	select {
	case r := <-result:
		if r.ws != nil {
			r.ws.CloseNow()
			t.Fatal("Hub 关闭时排队的握手不该被放行")
		}
		if r.resp == nil || r.resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("Hub 关闭时排队的握手应答复 503（不是 429）: err=%v resp=%+v", r.err, r.resp)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("应立刻放弃等待，而不是等满 30 秒: %v", time.Since(start))
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Hub 关闭后 4 秒内排队的握手仍没有结果")
	}
	waitQueued(t, e.hub.pre, 0)
}

// 排队有期限：等不到空位的请求才 429，并且是等满期限之后；别的来源不受影响。
func TestPreAuthQueueRejectsOnlyAfterTheWaitExpires(t *testing.T) {
	const wait = 250 * time.Millisecond
	e := newTestEnv(t, withPreAuthQueueWait(wait))
	const ip = "198.51.100.22"
	conns := fillPreAuthSlots(t, e, ip)
	defer func() {
		for _, c := range conns {
			c.CloseNow()
		}
	}()
	start := time.Now()
	_, resp, err := e.dialRaw(xff(ip))
	took := time.Since(start)
	if err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("名额一直满着，等满期限后应返回 429: err=%v resp=%+v", err, resp)
	}
	if took < wait-50*time.Millisecond {
		t.Fatalf("应先排队等满期限（%v）再 429，实际 %v 就被拒了", wait, took)
	}
	ws, _, err := e.dialRaw(xff("198.51.100.23"))
	if err != nil {
		t.Fatalf("其他来源应不受影响: %v", err)
	}
	conns = append(conns, ws)
}

// syncBuf 是并发安全的日志缓冲：测试里把全局日志接过来读，别的测试同时写日志也不会撕裂。
type syncBuf struct {
	mu sync.Mutex
	sb strings.Builder
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sb.Write(p)
}

// busyLines 取出缓冲里与「预认证并发上限拒绝」有关的日志行（别的测试写进来的无关日志不算）。
func (b *syncBuf) busyLines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, ln := range strings.Split(b.sb.String(), "\n") {
		if strings.Contains(ln, "预认证并发上限拒绝") {
			out = append(out, ln)
		}
	}
	return out
}

// 「握手被拒」日志的限频：窗口里第一次立刻记一行；其余被合并的次数在窗口结束时补一行汇总（不补的话，最后一批被合并的拒绝
// 永远等不到「下一条日志」来带出个数——实验里一次 5 台被拒只留下 1 行）；窗口过后的下一次被拒又是新窗口的第一行；
// 队列关闭时一律不记（保持旧行为）。
func TestPreAuthBusyLogIsThrottledAndSummarized(t *testing.T) {
	buf := &syncBuf{}
	prev := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	l := newTestLimiter(1, 1, 10*time.Millisecond)
	l.logEvery = 150 * time.Millisecond

	l.noteBusy("a", 8*time.Second)
	for i := 0; i < 4; i++ {
		l.noteBusy("a", 8*time.Second)
	}
	lines := buf.busyLines()
	if len(lines) != 1 || !strings.Contains(lines[0], "排队等了 8s 仍没有空位") || !strings.Contains(lines[0], "来源 a") {
		t.Fatalf("窗口里第一次被拒应立刻记且只记一行，实际 %d 行: %q", len(lines), lines)
	}

	eventually(t, 2*time.Second, "窗口结束时补一行汇总", func() bool { return len(buf.busyLines()) == 2 })
	lines = buf.busyLines()
	if !strings.Contains(lines[1], "另有 4 次被拒") {
		t.Fatalf("汇总行应带出被合并的 4 次: %q", lines[1])
	}

	// 窗口过后的下一次被拒是新窗口的第一行；窗口里再没有别的，就不会再有汇总行
	time.Sleep(60 * time.Millisecond)
	l.noteBusy("b", 0)
	lines = buf.busyLines()
	if len(lines) != 3 || !strings.Contains(lines[2], "来源 b") || !strings.Contains(lines[2], "排队人数已满，没有排队") {
		t.Fatalf("新窗口的第一次被拒应立刻再记一行（队满、没有排队）: %q", lines)
	}
	time.Sleep(l.logEvery + 100*time.Millisecond)
	if n := len(buf.busyLines()); n != 3 {
		t.Fatalf("没有被合并的拒绝时不该有汇总行，实际共 %d 行", n)
	}

	// 队列关闭（queueWait <= 0）：一律不记，也不挂汇总定时器
	off := newTestLimiter(1, 1, -1)
	off.logEvery = 20 * time.Millisecond
	off.noteBusy("c", 0)
	off.noteBusy("c", 0)
	time.Sleep(80 * time.Millisecond)
	if n := len(buf.busyLines()); n != 3 {
		t.Fatalf("队列关闭时不该记日志，实际共 %d 行", n)
	}
	off.logMu.Lock()
	pending := off.flushTimer != nil
	off.logMu.Unlock()
	if pending {
		t.Fatal("队列关闭时不该挂汇总定时器")
	}
}
