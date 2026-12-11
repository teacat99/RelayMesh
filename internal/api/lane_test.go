package api

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// 重接口分道（#350）的行为锁：并发上限、轻量请求不受影响、排队超时减载、客户端中途退出不占位、
// 队列里合并（不读旧数据、领头走了不连累、5xx / 大响应不共享、不同令牌不合并）、响应头重放、panic 不漏槽位。

// laneRig 是一个带可控 handler 的测试引擎：GET /api/v1/workflows/:workflow_id/inbox 是重接口（白名单里），
// GET /api/v1/auth/status 是轻量接口；每个 workflow_id 有自己的闸门与执行计数，便于精确控制谁在跑、谁在排队。
type laneRig struct {
	t      *testing.T
	lane   *Lane
	engine *gin.Engine

	mu     sync.Mutex
	gates  map[string]chan struct{} // 闸门：handler 进来后等它关闭才返回
	execs  map[string]int           // 每个 id 的执行次数
	cur    int
	maxCur int
	status map[string]int // 指定 id 返回的状态码（缺省 200）
	panics map[string]bool
	order  []string // handler 开始执行的先后顺序
}

func newLaneRig(t *testing.T, cfg LaneConfig) *laneRig {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := &laneRig{t: t, gates: map[string]chan struct{}{}, execs: map[string]int{}, status: map[string]int{}, panics: map[string]bool{}}
	r.lane = NewLane(cfg)
	e := gin.New()
	e.Use(gin.Recovery())
	v1 := e.Group("/api/v1")
	// 模拟鉴权中间件在分道之前给每个请求自己加的响应头（令牌续期）
	v1.Use(func(c *gin.Context) {
		if rt := c.GetHeader("X-Test-RT"); rt != "" {
			c.Header("X-Renewed-Token", rt)
		}
		c.Next()
	})
	v1.Use(r.lane.Middleware())
	h := func(c *gin.Context) {
		id := c.Param("workflow_id")
		if id == "" {
			id = c.Query("ids") // 会话摘要路由没有路径参数：用 ids 查询参数当作「这是谁」
		}
		r.mu.Lock()
		r.execs[id]++
		r.order = append(r.order, id)
		n := r.execs[id]
		r.cur++
		if r.cur > r.maxCur {
			r.maxCur = r.cur
		}
		gate := r.gates[id]
		code := r.status[id]
		doPanic := r.panics[id]
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			r.cur--
			r.mu.Unlock()
		}()
		if gate != nil {
			<-gate
		}
		if doPanic {
			panic("boom")
		}
		if code == 0 {
			code = http.StatusOK
		}
		c.Header("ETag", `"v-`+id+`"`)
		c.Header("X-Custom", "hi")
		if id == "hdr" {
			// 这些头由各自的响应链 / 各自的请求决定，不能随结果重放给别的请求
			c.Header("Content-Length", "999")
			c.Header("Content-Encoding", "br")
			c.Header("Transfer-Encoding", "chunked")
			c.Header("Connection", "close")
			c.Header("Vary", "Accept-Encoding")
			c.Header("X-Renewed-Token", "handler-token")
			c.Writer.Header().Add("Set-Cookie", "sid=leader")
		}
		c.JSON(code, gin.H{"id": id, "n": n, "q": c.Query("q")})
	}
	v1.GET("/workflows/:workflow_id/inbox", h)
	v1.POST("/workflows/:workflow_id/inbox", h)
	v1.GET("/conversation-summaries", h) // 完整摘要是重的，unread_only 变体是轻的（isLightVariant）
	v1.GET("/auth/status", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	r.engine = e
	return r
}

func (r *laneRig) gate(id string) chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	g := make(chan struct{})
	r.gates[id] = g
	return g
}

func (r *laneRig) execCount(id string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.execs[id]
}

func (r *laneRig) setStatus(id string, code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status[id] = code
}

func (r *laneRig) maxConcurrent() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.maxCur
}

type laneResp struct {
	code   int
	body   string
	header http.Header
	done   chan struct{}
	cancel context.CancelFunc
}

// do 在后台发一个请求并返回句柄（done 关闭 = 响应已写完）。
func (r *laneRig) do(method, target string, hdr map[string]string) *laneResp {
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(method, target, nil).WithContext(ctx)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	lr := &laneResp{done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(lr.done)
		r.engine.ServeHTTP(w, req)
		lr.code = w.Code
		lr.body = w.Body.String()
		lr.header = w.Header()
	}()
	return lr
}

func (lr *laneResp) wait(t *testing.T) {
	t.Helper()
	select {
	case <-lr.done:
	case <-time.After(5 * time.Second):
		t.Fatalf("请求 5 秒内没有结束")
	}
}

func inbox(id string) string { return "/api/v1/workflows/" + id + "/inbox" }

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(3 * time.Millisecond)
	}
	t.Fatalf("3 秒内没有等到：%s", what)
}

func cfgOf(slots int, wait time.Duration) LaneConfig {
	return LaneConfig{Enabled: true, Slots: slots, WaitMax: wait}
}

func TestLaneLimitsConcurrentHeavy(t *testing.T) {
	r := newLaneRig(t, cfgOf(2, 5*time.Second))
	release := make(chan struct{})
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		r.mu.Lock()
		r.gates[id] = release
		r.mu.Unlock()
	}
	var rs []*laneResp
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		rs = append(rs, r.do("GET", inbox(id), nil))
	}
	eventually(t, "两个在跑、三个排队", func() bool {
		s := r.lane.Snapshot()
		return s.Inflight == 2 && s.Waiting == 3
	})
	close(release)
	for _, x := range rs {
		x.wait(t)
		if x.code != 200 {
			t.Fatalf("状态码 %d，期望 200", x.code)
		}
	}
	if m := r.maxConcurrent(); m != 2 {
		t.Fatalf("同时执行的最大数 %d，期望 2", m)
	}
	if s := r.lane.Snapshot(); s.Served != 5 || s.Inflight != 0 || s.Waiting != 0 || s.MaxInflight != 2 {
		t.Fatalf("统计不对：%+v", s)
	}
}

func TestLaneLightRequestsBypass(t *testing.T) {
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	// 槽位满了：轻量请求与同模板的 POST 都不受影响
	start := time.Now()
	light := r.do("GET", "/api/v1/auth/status", nil)
	light.wait(t)
	if light.code != 200 || time.Since(start) > 3*time.Second {
		t.Fatalf("轻量请求被拖住：%d / %v", light.code, time.Since(start))
	}
	post := r.do("POST", inbox("p"), nil)
	post.wait(t)
	if post.code != 200 {
		t.Fatalf("POST 被限流了：%d", post.code)
	}
	close(g)
	held.wait(t)
}

// 会话摘要的 unread_only 变体（侧栏徽标，只算未读数）不是重请求：重道槽位被占满时照样立刻返回、不计入分道统计；
// 完整摘要（不带，或带别的取值）仍然排队；同名参数加在别的重接口上也不算数（只有摘要接口有这个变体）。
// 实验室备份窗口仿真里，把它当重请求时侧栏探针的 p95 反而比不开分道还差，所以要锁住。
func TestLaneUnreadOnlySummariesBypass(t *testing.T) {
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	g := r.gate("held")
	held := r.do("GET", "/api/v1/conversation-summaries?ids=held", nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })

	for _, tc := range []struct{ id, q string }{
		{"u1", "1"}, {"u2", "true"}, {"u3", "TRUE"}, {"u4", "%201%20"}, {"u5", "True"},
	} {
		start := time.Now()
		lr := r.do("GET", "/api/v1/conversation-summaries?ids="+tc.id+"&unread_only="+tc.q, nil)
		lr.wait(t)
		if lr.code != 200 || time.Since(start) > 3*time.Second {
			t.Fatalf("unread_only=%q 被拖住：%d / %v", tc.q, lr.code, time.Since(start))
		}
		if n := r.execCount(tc.id); n != 1 {
			t.Fatalf("unread_only=%q 执行了 %d 次，期望 1", tc.q, n)
		}
	}
	if s := r.lane.Snapshot(); s.Inflight != 1 || s.Waiting != 0 || s.Served != 1 || s.Merged != 0 || s.Shed != 0 {
		t.Fatalf("轻量变体不该动分道统计（只有占着槽位的那一个）：%+v", s)
	}

	targets := []string{
		"/api/v1/conversation-summaries?ids=h0&unread_only=0",
		"/api/v1/conversation-summaries?ids=h1&unread_only=false",
		"/api/v1/conversation-summaries?ids=h2&unread_only=",
		"/api/v1/conversation-summaries?ids=h3&unread_only=yes",
		"/api/v1/conversation-summaries?ids=h4",
		inbox("h5") + "?unread_only=1",
	}
	var queued []*laneResp
	for _, u := range targets {
		queued = append(queued, r.do("GET", u, nil))
	}
	eventually(t, "这几个都是重请求，全部排队", func() bool { return r.lane.Snapshot().Waiting == int64(len(targets)) })
	close(g)
	held.wait(t)
	for i, x := range queued {
		x.wait(t)
		if x.code != 200 {
			t.Fatalf("%s 状态码 %d，期望 200", targets[i], x.code)
		}
	}
}

func TestLaneShedsAfterWaitBudget(t *testing.T) {
	r := newLaneRig(t, cfgOf(1, 150*time.Millisecond))
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	start := time.Now()
	shed := r.do("GET", inbox("b"), nil)
	shed.wait(t)
	if shed.code != http.StatusServiceUnavailable {
		t.Fatalf("状态码 %d，期望 503", shed.code)
	}
	if el := time.Since(start); el < 120*time.Millisecond || el > 2*time.Second {
		t.Fatalf("减载耗时 %v 不在预算附近", el)
	}
	if shed.header.Get("Retry-After") != "5" {
		t.Fatalf("Retry-After=%q", shed.header.Get("Retry-After"))
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(shed.body), &body); err != nil || body["error"] != "server_busy" {
		t.Fatalf("503 正文不对：%q %v", shed.body, err)
	}
	if r.execCount("b") != 0 {
		t.Fatalf("被减载的请求不该执行")
	}
	if s := r.lane.Snapshot(); s.Shed != 1 {
		t.Fatalf("减载计数 %d，期望 1", s.Shed)
	}
	close(g)
	held.wait(t)
	// 槽位没漏：之后的重请求照常执行
	next := r.do("GET", inbox("c"), nil)
	next.wait(t)
	if next.code != 200 {
		t.Fatalf("槽位释放后请求失败：%d", next.code)
	}
}

func TestLaneQueuedClientLeavingFreesTheQueue(t *testing.T) {
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	q := r.do("GET", inbox("b"), nil)
	eventually(t, "b 在排队", func() bool { return r.lane.Snapshot().Waiting == 1 })
	q.cancel()
	q.wait(t)
	if q.code != statusClientClosed {
		t.Fatalf("走掉的客户端应记 %d，实际 %d", statusClientClosed, q.code)
	}
	if s := r.lane.Snapshot(); s.Abandoned != 1 || s.Waiting != 0 {
		t.Fatalf("统计不对：%+v", s)
	}
	close(g)
	held.wait(t)
	if r.execCount("b") != 0 {
		t.Fatalf("走掉的请求不该执行")
	}
	next := r.do("GET", inbox("c"), nil)
	next.wait(t)
	if next.code != 200 {
		t.Fatalf("槽位漏了：%d", next.code)
	}
}

func TestLaneMergesQueuedDuplicates(t *testing.T) {
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	hdr := map[string]string{"Authorization": "Bearer t1"}
	x1 := r.do("GET", inbox("x")+"?limit=5", hdr)
	eventually(t, "x1 领头排队", func() bool { return r.lane.Snapshot().Waiting == 1 })
	x2 := r.do("GET", inbox("x")+"?limit=5", hdr)
	x3 := r.do("GET", inbox("x")+"?limit=5", hdr)
	eventually(t, "两个跟随者", func() bool { return r.lane.Snapshot().Following == 2 })
	close(g)
	held.wait(t)
	for _, x := range []*laneResp{x1, x2, x3} {
		x.wait(t)
		if x.code != 200 || x.body != x1.body {
			t.Fatalf("合并后的响应不一致：%d %q vs %q", x.code, x.body, x1.body)
		}
	}
	if n := r.execCount("x"); n != 1 {
		t.Fatalf("x 执行了 %d 次，期望 1（合并）", n)
	}
	if s := r.lane.Snapshot(); s.Merged != 2 || s.Served != 2 {
		t.Fatalf("统计不对：%+v", s)
	}
}

func TestLaneDoesNotMergeOnceLeaderStarted(t *testing.T) {
	// 领头一开始执行，新来的相同请求就不能再搭它的结果：它的快照可能早于新请求到达之前已提交的写。
	r := newLaneRig(t, cfgOf(2, 5*time.Second))
	g := r.gate("x")
	x1 := r.do("GET", inbox("x"), nil)
	eventually(t, "x1 开始执行", func() bool { return r.execCount("x") == 1 })
	x2 := r.do("GET", inbox("x"), nil)
	eventually(t, "x2 也在独立执行", func() bool { return r.execCount("x") == 2 })
	close(g)
	x1.wait(t)
	x2.wait(t)
	if x1.body == x2.body {
		t.Fatalf("两次执行的结果应各自独立（n 不同）：%q", x1.body)
	}
	if s := r.lane.Snapshot(); s.Merged != 0 {
		t.Fatalf("不该合并：%+v", s)
	}
}

func TestLaneLeaderLeavingDoesNotFailFollowers(t *testing.T) {
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	x1 := r.do("GET", inbox("x"), nil)
	eventually(t, "x1 领头排队", func() bool { return r.lane.Snapshot().Waiting == 1 })
	x2 := r.do("GET", inbox("x"), nil)
	x3 := r.do("GET", inbox("x"), nil)
	eventually(t, "两个跟随者", func() bool { return r.lane.Snapshot().Following == 2 })
	x1.cancel()
	x1.wait(t)
	if x1.code != statusClientClosed {
		t.Fatalf("x1 应记 %d：%d", statusClientClosed, x1.code)
	}
	// 领头走了：其余两个重新来过，一个领头、一个跟随
	eventually(t, "新的领头在排队、另一个跟随", func() bool {
		s := r.lane.Snapshot()
		return s.Waiting == 1 && s.Following == 1
	})
	close(g)
	held.wait(t)
	x2.wait(t)
	x3.wait(t)
	if x2.code != 200 || x3.code != 200 || x2.body != x3.body {
		t.Fatalf("跟随者被连累：%d %d %q %q", x2.code, x3.code, x2.body, x3.body)
	}
	if n := r.execCount("x"); n != 1 {
		t.Fatalf("x 执行了 %d 次，期望 1（走了的领头没执行，剩下两个合并）", n)
	}
}

func TestLaneDoesNotShare5xx(t *testing.T) {
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	r.setStatus("x", http.StatusInternalServerError)
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	x1 := r.do("GET", inbox("x"), nil)
	eventually(t, "x1 领头排队", func() bool { return r.lane.Snapshot().Waiting == 1 })
	x2 := r.do("GET", inbox("x"), nil)
	eventually(t, "一个跟随者", func() bool { return r.lane.Snapshot().Following == 1 })
	close(g)
	held.wait(t)
	x1.wait(t)
	x2.wait(t)
	if x1.code != 500 || x2.code != 500 {
		t.Fatalf("状态码 %d %d", x1.code, x2.code)
	}
	if n := r.execCount("x"); n != 2 {
		t.Fatalf("5xx 不该共享：x 应各自执行（2 次），实际 %d", n)
	}
	if s := r.lane.Snapshot(); s.Merged != 0 {
		t.Fatalf("不该合并：%+v", s)
	}
}

func TestLaneDoesNotShareOversizedResponses(t *testing.T) {
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	r.lane.shareMax = 4 // 正文比 4 字节长
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	x1 := r.do("GET", inbox("x"), nil)
	eventually(t, "x1 领头排队", func() bool { return r.lane.Snapshot().Waiting == 1 })
	x2 := r.do("GET", inbox("x"), nil)
	eventually(t, "一个跟随者", func() bool { return r.lane.Snapshot().Following == 1 })
	close(g)
	held.wait(t)
	x1.wait(t)
	x2.wait(t)
	if x1.code != 200 || x2.code != 200 {
		t.Fatalf("状态码 %d %d", x1.code, x2.code)
	}
	if n := r.execCount("x"); n != 2 {
		t.Fatalf("太大不共享：x 应各自执行（2 次），实际 %d", n)
	}
}

func TestLaneDoesNotMergeDifferentIdentitiesOrConditionalHeaders(t *testing.T) {
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	x1 := r.do("GET", inbox("x"), map[string]string{"Authorization": "Bearer one"})
	x2 := r.do("GET", inbox("x"), map[string]string{"Authorization": "Bearer two"})
	x3 := r.do("GET", inbox("x"), map[string]string{"Authorization": "Bearer one", "If-None-Match": `"abc"`})
	eventually(t, "三个各自排队", func() bool { return r.lane.Snapshot().Waiting == 3 })
	if f := r.lane.Snapshot().Following; f != 0 {
		t.Fatalf("不同令牌 / 不同条件头不该合并，Following=%d", f)
	}
	close(g)
	held.wait(t)
	x1.wait(t)
	x2.wait(t)
	x3.wait(t)
	if n := r.execCount("x"); n != 3 {
		t.Fatalf("应各自执行 3 次，实际 %d", n)
	}
}

func TestLaneReplaysHandlerHeadersButNotPerRequestOnes(t *testing.T) {
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	// 同一个 URL、同一个令牌，所以会合并；令牌续期头由各自的鉴权中间件按请求加（这里用不参与合并键的测试头模拟）
	x1 := r.do("GET", inbox("x"), map[string]string{"X-Test-RT": "tok-leader"})
	eventually(t, "x1 领头排队", func() bool { return r.lane.Snapshot().Waiting == 1 })
	x2 := r.do("GET", inbox("x"), map[string]string{"X-Test-RT": "tok-follower"})
	eventually(t, "一个跟随者", func() bool { return r.lane.Snapshot().Following == 1 })
	close(g)
	held.wait(t)
	x1.wait(t)
	x2.wait(t)
	if n := r.execCount("x"); n != 1 {
		t.Fatalf("应合并成一次执行，实际 %d", n)
	}
	if x2.header.Get("ETag") != `"v-x"` || x2.header.Get("X-Custom") != "hi" {
		t.Fatalf("handler 加的响应头没有重放：%v", x2.header)
	}
	if !strings.Contains(x2.header.Get("Content-Type"), "application/json") {
		t.Fatalf("Content-Type 没有重放：%v", x2.header)
	}
	// 令牌续期头是每个请求自己的：跟随者只带它自己的鉴权中间件加的那一份，没有被领头的覆盖或重复
	if got := x2.header.Values("X-Renewed-Token"); len(got) != 1 || got[0] != "tok-follower" {
		t.Fatalf("续期头应只有跟随者自己的一份：%v", got)
	}
	if got := x1.header.Values("X-Renewed-Token"); len(got) != 1 || got[0] != "tok-leader" {
		t.Fatalf("领头的续期头不对：%v", got)
	}
}

func TestLaneDisabledPassesEverythingThrough(t *testing.T) {
	cfg := cfgOf(1, time.Second)
	cfg.Enabled = false
	r := newLaneRig(t, cfg)
	release := make(chan struct{})
	for _, id := range []string{"a", "b", "c"} {
		r.mu.Lock()
		r.gates[id] = release
		r.mu.Unlock()
	}
	var rs []*laneResp
	for _, id := range []string{"a", "b", "c"} {
		rs = append(rs, r.do("GET", inbox(id), nil))
	}
	eventually(t, "三个同时在跑", func() bool { return r.maxConcurrent() == 3 })
	close(release)
	for _, x := range rs {
		x.wait(t)
	}
	if s := r.lane.Snapshot(); s.Served != 0 || s.Enabled {
		t.Fatalf("关闭时不该有统计：%+v", s)
	}
}

func TestLaneHandlerPanicDoesNotLeakSlot(t *testing.T) {
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	r.mu.Lock()
	r.panics["boom"] = true
	r.mu.Unlock()
	bad := r.do("GET", inbox("boom"), nil)
	bad.wait(t)
	if bad.code != http.StatusInternalServerError {
		t.Fatalf("panic 应变成 500：%d", bad.code)
	}
	eventually(t, "槽位已释放", func() bool { return r.lane.Snapshot().Inflight == 0 })
	next := r.do("GET", inbox("ok"), nil)
	next.wait(t)
	if next.code != 200 {
		t.Fatalf("panic 之后槽位漏了：%d", next.code)
	}
}

func TestLaneRetryDoesNotResetTheWaitBudget(t *testing.T) {
	// 领头排队超时被减载时，跟随者回头重来也只能用剩下的预算（不是再等一整个预算）。
	// 预算取 600ms：正确实现总耗时约 600ms，预算被重置则约 1200ms，阈值放在中间，留出宿主机忙时的调度抖动。
	r := newLaneRig(t, cfgOf(1, 600*time.Millisecond))
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	start := time.Now()
	x1 := r.do("GET", inbox("x"), nil)
	eventually(t, "x1 领头排队", func() bool { return r.lane.Snapshot().Waiting == 1 })
	x2 := r.do("GET", inbox("x"), nil)
	x1.wait(t)
	x2.wait(t)
	if x1.code != 503 || x2.code != 503 {
		t.Fatalf("两个都应被减载：%d %d", x1.code, x2.code)
	}
	if el := time.Since(start); el < 500*time.Millisecond || el > 900*time.Millisecond {
		t.Fatalf("总耗时应约等于一个预算（600ms），实际 %v（超过 900ms 说明预算被重置了）", el)
	}
	close(g)
	held.wait(t)
}

func TestLaneFIFOOrder(t *testing.T) {
	// 排队的重请求按到达顺序拿槽位（Go 的通道发送队列是先进先出）。
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	var rs []*laneResp
	for i, id := range []string{"b", "c", "d"} {
		rs = append(rs, r.do("GET", inbox(id), nil))
		want := int64(i + 1)
		eventually(t, id+" 入队", func() bool { return r.lane.Snapshot().Waiting == want })
	}
	close(g)
	held.wait(t)
	for _, x := range rs {
		x.wait(t)
	}
	r.mu.Lock()
	got := strings.Join(r.order, "")
	r.mu.Unlock()
	if got != "abcd" {
		t.Fatalf("应按到达顺序开始执行：%q", got)
	}
}

func TestHeavyGETRoutesExistInServer(t *testing.T) {
	// 白名单里的每个模板都必须真的是 server.go 里注册的 GET 路由（改名 / 删除时这里会红，而不是悄悄失效）。
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	for tpl := range heavyGETRoutes {
		if !strings.HasPrefix(tpl, "/api/v1") {
			t.Errorf("模板 %q 不是 /api/v1 开头", tpl)
			continue
		}
		reg := `v1.GET("` + strings.TrimPrefix(tpl, "/api/v1") + `"`
		if !strings.Contains(text, reg) {
			t.Errorf("白名单模板 %q 在 server.go 里没有对应的 %s", tpl, reg)
		}
	}
	// 反过来：这几个必须是轻量的，不能被误列进去（它们要的是永远有连接可用）
	for _, light := range []string{"/api/v1/auth/status", "/api/v1/groups", "/api/v1/agent-sessions", "/api/v1/workflows/:workflow_id/drafts", "/api/v1/events", "/mcp"} {
		if isHeavyGETRoute(light) {
			t.Errorf("%q 不该是重接口", light)
		}
	}
}

func TestLaneConfigFromEnv(t *testing.T) {
	for _, tc := range []struct {
		readConns int
		slots     string
		wait      string
		off       string
		wantOn    bool
		wantSlots int
		wantWait  time.Duration
	}{
		{0, "", "", "", true, 2, 12 * time.Second},
		{1, "", "", "", true, 1, 12 * time.Second},
		{2, "", "", "", true, 1, 12 * time.Second},
		{4, "", "", "", true, 3, 12 * time.Second},
		{8, "", "", "", true, 7, 12 * time.Second},
		{4, "5", "20", "", true, 5, 20 * time.Second},
		{4, "0", "0", "", true, 3, 12 * time.Second},
		{4, "x", "y", "", true, 3, 12 * time.Second},
		{4, "999", "999", "", true, 64, 120 * time.Second},
		{4, "", "", "off", false, 3, 12 * time.Second},
		{4, "", "", "FALSE", false, 3, 12 * time.Second},
		{4, "", "", "no", false, 3, 12 * time.Second},
		{4, "", "", "on", true, 3, 12 * time.Second},
	} {
		t.Setenv(HeavyLaneEnv, tc.off)
		t.Setenv(HeavyLaneSlotsEnv, tc.slots)
		t.Setenv(HeavyLaneWaitEnv, tc.wait)
		got := LaneConfigFromEnv(tc.readConns)
		if got.Enabled != tc.wantOn || got.Slots != tc.wantSlots || got.WaitMax != tc.wantWait {
			t.Errorf("读池 %d slots=%q wait=%q off=%q：得到 %+v，期望 on=%v slots=%d wait=%v", tc.readConns, tc.slots, tc.wait, tc.off, got, tc.wantOn, tc.wantSlots, tc.wantWait)
		}
	}
}

func TestLaneNilAndDisabledMiddlewareAreNoops(t *testing.T) {
	var l *Lane
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(l.Middleware())
	var hit atomic.Bool
	e.GET("/api/v1/workflows/:workflow_id/inbox", func(c *gin.Context) { hit.Store(true); c.Status(200) })
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("GET", inbox("x"), nil))
	if w.Code != 200 || !hit.Load() {
		t.Fatalf("nil Lane 应原样放行：%d", w.Code)
	}
	if s := l.Snapshot(); s.Served != 0 {
		t.Fatalf("nil Lane 的统计应为零：%+v", s)
	}
}

func TestLaneDifferentQueryDoesNotMerge(t *testing.T) {
	// 同一个路径、查询串不同的请求不能合并（结果不同）：合并键必须含完整的 RequestURI。
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	q1 := r.do("GET", inbox("x")+"?q=1", nil)
	eventually(t, "q=1 排队", func() bool { return r.lane.Snapshot().Waiting == 1 })
	q2 := r.do("GET", inbox("x")+"?q=2", nil)
	eventually(t, "q=2 也排队（没有搭 q=1）", func() bool { return r.lane.Snapshot().Waiting == 2 })
	if f := r.lane.Snapshot().Following; f != 0 {
		t.Fatalf("不同查询串不该有跟随者：%d", f)
	}
	close(g)
	held.wait(t)
	q1.wait(t)
	q2.wait(t)
	if !strings.Contains(q1.body, `"q":"1"`) || !strings.Contains(q2.body, `"q":"2"`) {
		t.Fatalf("各自拿到自己的结果：%s / %s", q1.body, q2.body)
	}
	if n := r.execCount("x"); n != 2 {
		t.Fatalf("两个查询应各执行一次，实际 %d", n)
	}
}

func TestLaneNeverReplaysPerRequestHeaders(t *testing.T) {
	// 长度 / 编码 / 连接类头与 Cookie、令牌续期头不随结果重放；ETag 等业务头照放。
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	g := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	lead := r.do("GET", inbox("hdr"), nil)
	eventually(t, "领头排队", func() bool { return r.lane.Snapshot().Waiting == 1 })
	follow := r.do("GET", inbox("hdr"), nil)
	eventually(t, "跟随者", func() bool { return r.lane.Snapshot().Following == 1 })
	close(g)
	held.wait(t)
	lead.wait(t)
	follow.wait(t)
	if r.execCount("hdr") != 1 {
		t.Fatalf("应合并成一次执行：%d", r.execCount("hdr"))
	}
	for _, name := range []string{"Content-Length", "Content-Encoding", "Transfer-Encoding", "Connection", "Vary", "Set-Cookie", "X-Renewed-Token"} {
		if v := follow.header.Values(name); len(v) != 0 {
			t.Fatalf("%s 不该随结果重放给跟随者：%v", name, v)
		}
		if len(lead.header.Values(name)) == 0 {
			t.Fatalf("领头自己的响应应保留 %s", name)
		}
	}
	if follow.header.Get("ETag") != `"v-hdr"` || follow.header.Get("X-Custom") != "hi" {
		t.Fatalf("业务响应头应重放：%v", follow.header)
	}
}

func TestLaneLeaderLeavingMidExecutionDoesNotShare(t *testing.T) {
	// 领头已经开始执行、客户端却走了：它的结果不共享，已经在等它的人各自重新来过。
	r := newLaneRig(t, cfgOf(1, 5*time.Second))
	ga := r.gate("a")
	held := r.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r.lane.Snapshot().Inflight == 1 })
	gx := r.gate("x")
	lead := r.do("GET", inbox("x"), nil)
	eventually(t, "领头排队", func() bool { return r.lane.Snapshot().Waiting == 1 })
	follow := r.do("GET", inbox("x"), nil)
	eventually(t, "跟随者", func() bool { return r.lane.Snapshot().Following == 1 })
	close(ga)
	held.wait(t)
	eventually(t, "领头开始执行", func() bool { return r.execCount("x") == 1 })
	lead.cancel() // 领头的客户端走了
	close(gx)     // handler 照常写完 200
	lead.wait(t)
	follow.wait(t)
	if follow.code != http.StatusOK || !strings.Contains(follow.body, `"id":"x"`) {
		t.Fatalf("跟随者应拿到自己的结果：%d %s", follow.code, follow.body)
	}
	if n := r.execCount("x"); n != 2 {
		t.Fatalf("领头的客户端已走，结果不能共享，跟随者应自己再执行一次：%d", n)
	}
}

func TestLaneFollowerWaitsForRunningLeader(t *testing.T) {
	// 领头已经开始执行但还没写完时，排队期间搭上来的人要等它的结果，而不是自己另起一次查询。
	r := newLaneRig(t, cfgOf(2, 5*time.Second))
	gx := r.gate("x")
	lead := r.do("GET", inbox("x"), nil)
	eventually(t, "领头在执行", func() bool { return r.execCount("x") == 1 })
	// 领头已经在跑了：此时来的请求不能搭它（不读旧数据），会自己领头
	late := r.do("GET", inbox("x"), nil)
	eventually(t, "迟到的自己领头执行", func() bool { return r.execCount("x") == 2 })
	close(gx)
	lead.wait(t)
	late.wait(t)
	if m := r.lane.Snapshot().Merged; m != 0 {
		t.Fatalf("领头开始执行之后到的请求不该合并：%d", m)
	}

	// 排队期间搭上来的：领头开始执行后继续等，结果出来才一起返回，全程只执行一次
	r2 := newLaneRig(t, cfgOf(1, 5*time.Second))
	ga := r2.gate("a")
	held := r2.do("GET", inbox("a"), nil)
	eventually(t, "槽位被占", func() bool { return r2.lane.Snapshot().Inflight == 1 })
	gy := r2.gate("y")
	l2 := r2.do("GET", inbox("y"), nil)
	eventually(t, "领头排队", func() bool { return r2.lane.Snapshot().Waiting == 1 })
	f2 := r2.do("GET", inbox("y"), nil)
	eventually(t, "跟随者", func() bool { return r2.lane.Snapshot().Following == 1 })
	close(ga)
	held.wait(t)
	eventually(t, "领头开始执行", func() bool { return r2.execCount("y") == 1 })
	time.Sleep(80 * time.Millisecond)
	select {
	case <-f2.done:
		t.Fatalf("领头还没写完，跟随者不该提前返回")
	default:
	}
	if n := r2.execCount("y"); n != 1 {
		t.Fatalf("跟随者不该另起一次执行：%d", n)
	}
	close(gy)
	l2.wait(t)
	f2.wait(t)
	if r2.execCount("y") != 1 || f2.body != l2.body || r2.lane.Snapshot().Merged != 1 {
		t.Fatalf("应共享同一份结果：exec=%d merged=%d\n%s\n%s", r2.execCount("y"), r2.lane.Snapshot().Merged, l2.body, f2.body)
	}
}

func TestLaneLogIsRateLimited(t *testing.T) {
	// 排队过久 / 减载的日志每 30 秒至多一行，并带上连接池统计。
	var buf strings.Builder
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	l := NewLane(cfgOf(1, time.Second))
	cur := time.Unix(1_800_000_000, 0)
	l.now = func() time.Time { return cur }
	l.SetPoolStatsReporter(func() string { return "pool-stats-x" })
	lines := func() int { return strings.Count(buf.String(), "[lane]") }

	l.logLimited("第一次", time.Second)
	l.logLimited("第二次（同一时刻，应被限频）", time.Second)
	cur = cur.Add(laneLogEvery - time.Second)
	l.logLimited("第三次（不足 30 秒，应被限频）", time.Second)
	if lines() != 1 {
		t.Fatalf("30 秒内只应记一行，实际 %d：%q", lines(), buf.String())
	}
	cur = cur.Add(2 * time.Second)
	l.logLimited("第四次（超过 30 秒）", time.Second)
	if lines() != 2 {
		t.Fatalf("超过 30 秒应再记一行，实际 %d", lines())
	}
	if !strings.Contains(buf.String(), "pool-stats-x") {
		t.Fatalf("日志应带连接池统计：%q", buf.String())
	}
}
