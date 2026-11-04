package guiwake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// ---- /json/list 与 /json/version（HTTP 部分） ----

func portOfURL(t *testing.T, raw string) int {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func httpEndpoint(t *testing.T, h http.HandlerFunc) *endpoint {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return newEndpoint(portOfURL(t, srv.URL))
}

func TestCheckWSURL(t *testing.T) {
	ep := newEndpoint(9222)
	good := []string{
		"ws://127.0.0.1:9222/devtools/page/8A6E0C7B1B5F5D7B2E4C0A2C6A3F6E1D",
		"ws://127.0.0.1:9222/devtools/page/abc_DEF-123",
		"ws://127.0.0.1:9222/devtools/page/" + strings.Repeat("A", 128),
	}
	for _, raw := range good {
		if err := ep.checkWSURL(raw); err != nil {
			t.Errorf("%q 应当被接受：%v", raw, err)
		}
	}
	bad := []string{
		"", "%%%", "not a url",
		"ws://localhost:9222/devtools/page/AB",                 // 主机名
		"ws://127.0.0.1:9223/devtools/page/AB",                 // 端口不同
		"ws://127.0.0.1/devtools/page/AB",                      // 没有端口
		"wss://127.0.0.1:9222/devtools/page/AB",                // 协议
		"http://127.0.0.1:9222/devtools/page/AB",               // 协议
		"ws://[::1]:9222/devtools/page/AB",                     // IPv6
		"ws://192.168.1.5:9222/devtools/page/AB",               // 非回环
		"ws://user:pw@127.0.0.1:9222/devtools/page/AB",         // 用户信息
		"ws://127.0.0.1:9222/devtools/page/AB?x=1",             // 查询串
		"ws://127.0.0.1:9222/devtools/page/AB?",                // 空查询串
		"ws://127.0.0.1:9222/devtools/page/AB#f",               // 片段
		"ws://127.0.0.1:9222/devtools/browser/AB",              // 浏览器级端点：能关整个浏览器
		"ws://127.0.0.1:9222/devtools/page/",                   // 没有 id
		"ws://127.0.0.1:9222/devtools/page",                    // 没有 id
		"ws://127.0.0.1:9222/devtools/page/AB/extra",           // 多余路径段
		"ws://127.0.0.1:9222/devtools/page/AB/../../browser/X", // 点段
		"ws://127.0.0.1:9222/devtools/page/%2e%2e/browser",     // 转义的点段
		"ws://127.0.0.1:9222/devtools/page/a%2Fb",              // 转义的斜杠
		"ws://127.0.0.1:9222//devtools/page/AB",                // 多余斜杠
		"ws://127.0.0.1:9222/devtools/page/A B",                // 空白
		"ws://127.0.0.1:9222/devtools/page/" + strings.Repeat("A", 129),
		"ws:127.0.0.1:9222/devtools/page/AB", // 不透明形式
	}
	for _, raw := range bad {
		if err := ep.checkWSURL(raw); err == nil {
			t.Errorf("%q 应当被拒绝", raw)
		}
	}
}

func TestEndpoint_ListAndVersion(t *testing.T) {
	ep := httpEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json/list":
			_, _ = w.Write([]byte(`[{"id":"P1","type":"page","title":"Cursor Agents","url":"vscode-file://x","webSocketDebuggerUrl":"ws://127.0.0.1:1/devtools/page/P1","extra":"ignored"},{"id":"P2","type":"service_worker"}]`))
		case "/json/version":
			_, _ = w.Write([]byte(`{"Browser":"Chrome/148.0.7778.280","Protocol-Version":"1.3"}`))
		default:
			http.NotFound(w, r)
		}
	})
	ts, err := ep.list(context.Background())
	if err != nil || len(ts) != 2 || ts[0].ID != "P1" || ts[0].Title != "Cursor Agents" || ts[0].Type != "page" || ts[1].Type != "service_worker" {
		t.Fatalf("list=%+v err=%v", ts, err)
	}
	v, err := ep.version(context.Background())
	if err != nil || v != "Chrome/148.0.7778.280" {
		t.Fatalf("version=%q err=%v", v, err)
	}
}

func TestEndpoint_Failures(t *testing.T) {
	ctx := context.Background()

	t.Run("非 200", func(t *testing.T) {
		ep := httpEndpoint(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) })
		_, err := ep.list(ctx)
		if err == nil || errors.Is(err, errNoEndpoint) || !strings.Contains(err.Error(), "500") {
			t.Fatalf("应当是 HTTP 500 的普通错误（不是「连不上」）：%v", err)
		}
	})

	t.Run("不是 JSON", func(t *testing.T) {
		ep := httpEndpoint(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>hello</html>")) })
		_, err := ep.list(ctx)
		if err == nil || errors.Is(err, errNoEndpoint) {
			t.Fatalf("应当是解析错误：%v", err)
		}
		if strings.Contains(err.Error(), "hello") {
			t.Fatalf("错误信息不应回显响应内容：%v", err)
		}
	})

	t.Run("响应过大", func(t *testing.T) {
		ep := httpEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("[" + strings.Repeat(" ", maxListBytes+10) + "]"))
		})
		if _, err := ep.list(ctx); err == nil || !strings.Contains(err.Error(), "过大") {
			t.Fatalf("应当因响应过大而拒绝：%v", err)
		}
	})

	t.Run("不跟随重定向", func(t *testing.T) {
		var elsewhere atomic.Int32
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			elsewhere.Add(1)
			_, _ = w.Write([]byte(`[]`))
		}))
		defer other.Close()
		ep := httpEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/json/list", http.StatusFound)
		})
		_, err := ep.list(ctx)
		if err == nil || !strings.Contains(err.Error(), "302") {
			t.Fatalf("重定向应当被当作错误：%v", err)
		}
		if elsewhere.Load() != 0 {
			t.Fatal("不应当去访问重定向的目标")
		}
	})

	t.Run("端口上没有服务", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
		if _, err := newEndpoint(port).list(ctx); !errors.Is(err, errNoEndpoint) {
			t.Fatalf("应当是「连不上」：%v", err)
		}
		if _, err := newEndpoint(port).version(ctx); !errors.Is(err, errNoEndpoint) {
			t.Fatalf("version 也应当是「连不上」：%v", err)
		}
	})

	t.Run("调用方取消", func(t *testing.T) {
		started := make(chan struct{})
		ep := httpEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
			close(started)
			<-r.Context().Done()
		})
		cctx, cancel := context.WithCancel(ctx)
		go func() {
			<-started
			cancel()
		}()
		_, err := ep.list(cctx)
		if !errors.Is(err, context.Canceled) || errors.Is(err, errNoEndpoint) {
			t.Fatalf("取消应当原样返回 context.Canceled（不要报成连不上）：%v", err)
		}
	})
}

// ---- WebSocket 上的 CDP ----

type cdpReq struct {
	ID     int            `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

func readReq(ctx context.Context, c *websocket.Conn) (cdpReq, error) {
	var r cdpReq
	_, data, err := c.Read(ctx)
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(data, &r)
}

func writeJSON(ctx context.Context, c *websocket.Conn, v any) {
	raw, _ := json.Marshal(v)
	_ = c.Write(ctx, websocket.MessageText, raw)
}

func evalReply(id int, value any) map[string]any {
	return map[string]any{"id": id, "result": map[string]any{"result": map[string]any{"value": value}}}
}

// startWS 起一个假的 CDP 页面端点，返回它的 ws 地址。serve 在每个连接上运行，返回时连接关闭。
func startWS(t *testing.T, serve func(r *http.Request, c *websocket.Conn)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		serve(r, c)
	}))
	t.Cleanup(srv.Close)
	return "ws://" + strings.TrimPrefix(srv.URL, "http://") + "/devtools/page/TEST"
}

func dialTest(t *testing.T, wsURL string, callTimeout time.Duration) *cdpConn {
	t.Helper()
	c, err := dialCDP(context.Background(), wsURL, callTimeout)
	if err != nil {
		t.Fatalf("连不上假页面：%v", err)
	}
	t.Cleanup(c.close)
	return c
}

func TestCDP_DoesNotSendAnOriginHeader(t *testing.T) {
	var origin atomic.Value
	origin.Store("unset")
	url := startWS(t, func(r *http.Request, c *websocket.Conn) {
		origin.Store(r.Header.Get("Origin"))
		req, err := readReq(r.Context(), c)
		if err == nil {
			writeJSON(r.Context(), c, evalReply(req.ID, 1))
		}
	})
	c := dialTest(t, url, 2*time.Second)
	var v int
	if err := c.evaluate(context.Background(), "1", &v); err != nil || v != 1 {
		t.Fatalf("v=%d err=%v", v, err)
	}
	if got := origin.Load().(string); got != "" {
		t.Fatalf("不应发 Origin（否则 Chrome 需要 --remote-allow-origins=*）：%q", got)
	}
}

func TestCDP_ErrorsAreMapped(t *testing.T) {
	url := startWS(t, func(r *http.Request, c *websocket.Conn) {
		for {
			req, err := readReq(r.Context(), c)
			if err != nil {
				return
			}
			switch {
			case req.Method == "Input.insertText":
				writeJSON(r.Context(), c, map[string]any{"id": req.ID, "error": map[string]any{"code": -32000, "message": "No focused element"}})
			case req.Params["expression"] == "throw":
				writeJSON(r.Context(), c, map[string]any{"id": req.ID, "result": map[string]any{
					"exceptionDetails": map[string]any{"text": "Uncaught", "exception": map[string]any{"description": "TypeError: x is null " + strings.Repeat("y", 500)}}}})
			case req.Params["expression"] == "throw-text-only":
				writeJSON(r.Context(), c, map[string]any{"id": req.ID, "result": map[string]any{"exceptionDetails": map[string]any{"text": "Uncaught"}}})
			default:
				writeJSON(r.Context(), c, map[string]any{"id": req.ID, "result": map[string]any{"result": map[string]any{"type": "undefined"}}})
			}
		}
	})
	c := dialTest(t, url, 2*time.Second)
	ctx := context.Background()

	var ce *cdpError
	if err := c.insertText(ctx, "x"); !errors.As(err, &ce) || ce.Code != -32000 || !strings.Contains(ce.Message, "No focused") {
		t.Fatalf("应当是 *cdpError：%v", err)
	}
	var je *jsError
	err := c.evaluate(ctx, "throw", nil)
	if !errors.As(err, &je) || !strings.HasPrefix(je.Text, "TypeError: x is null") || len([]rune(je.Text)) > 200 {
		t.Fatalf("应当是被截断的 *jsError：%v", err)
	}
	if err := c.evaluate(ctx, "throw-text-only", nil); !errors.As(err, &je) || je.Text != "Uncaught" {
		t.Fatalf("没有 description 时退回 text：%v", err)
	}
	// 没有返回值：要结果的调用方得到明确的错误；不要结果的调用方不受影响
	var v int
	if err := c.evaluate(ctx, "nothing", &v); err == nil || !strings.Contains(err.Error(), "没有返回值") {
		t.Fatalf("缺少返回值应当报错：%v", err)
	}
	if err := c.evaluate(ctx, "nothing", nil); err != nil {
		t.Fatalf("不要结果时不应报错：%v", err)
	}
}

func TestCDP_EventsAndStrayMessagesAreIgnored(t *testing.T) {
	url := startWS(t, func(r *http.Request, c *websocket.Conn) {
		req, err := readReq(r.Context(), c)
		if err != nil {
			return
		}
		writeJSON(r.Context(), c, map[string]any{"method": "Runtime.executionContextCreated", "params": map[string]any{}}) // 事件：没有 id
		writeJSON(r.Context(), c, map[string]any{"id": 987654, "result": map[string]any{}})                                // 没人等的应答
		_ = c.Write(r.Context(), websocket.MessageText, []byte("this is not json"))
		writeJSON(r.Context(), c, evalReply(req.ID, "the-real-answer"))
	})
	c := dialTest(t, url, 2*time.Second)
	var s string
	if err := c.evaluate(context.Background(), "x", &s); err != nil || s != "the-real-answer" {
		t.Fatalf("s=%q err=%v", s, err)
	}
}

// 应答与断线几乎同时到时，已经到手的应答必须算数。服务端答完立刻断开（Chrome 对 Browser.close 之类的命令就是这样）：
// readLoop 先把应答放进等待者的通道、再读到 EOF 关掉 done；call 被调度到时两个分支都就绪，select 在就绪的分支里随机挑，
// 过去有一半的概率把已经到手的应答丢掉、报「连接已断开」——全量回归（机器负载高、call 的 goroutine 被晚调度）里
// TestCDP_EventsAndStrayMessagesAreIgnored 偶尔失败的根因就是它（#290 / #303 回归中第二次见到）。
// 这里在命令写出之后、call 进入等待之前，等到 readLoop 把应答交出去并读到 EOF，把「两个分支一定都就绪」固定下来，不靠负载碰运气；
// 修好之后每轮都稳稳拿到应答，没修好时每轮各有一半概率失败，16 轮全过的概率不到十万分之二。
func TestCDP_AnAnswerThatArrivedBeforeTheDisconnectStillCounts(t *testing.T) {
	for i := 0; i < 16; i++ {
		url := startWS(t, func(r *http.Request, c *websocket.Conn) {
			req, err := readReq(r.Context(), c)
			if err != nil {
				return
			}
			writeJSON(r.Context(), c, evalReply(req.ID, "answered-then-gone")) // 返回 → startWS 立刻 CloseNow：答完马上断
		})
		c := dialTest(t, url, 2*time.Second)
		realWrite := c.write
		c.write = func(wctx context.Context, raw []byte) error {
			err := realWrite(wctx, raw)
			select {
			case <-c.done:
			case <-time.After(2 * time.Second):
			}
			return err
		}
		var s string
		if err := c.evaluate(context.Background(), "x", &s); err != nil || s != "answered-then-gone" {
			t.Fatalf("第 %d 轮：应答先于断线到达，应当算数：s=%q err=%v", i, s, err)
		}
	}
}

func TestCDP_ACallTimesOutAndLeavesNothingPending(t *testing.T) {
	url := startWS(t, func(r *http.Request, c *websocket.Conn) {
		for {
			if _, err := readReq(r.Context(), c); err != nil {
				return
			}
			// 从不回答
		}
	})
	c := dialTest(t, url, 80*time.Millisecond)
	start := time.Now()
	err := c.evaluate(context.Background(), "x", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("应当超时：%v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("单次调用的时限没有生效：%v", d)
	}
	c.mu.Lock()
	pending := len(c.pending)
	c.mu.Unlock()
	if pending != 0 {
		t.Fatalf("超时之后不应残留等待项：%d", pending)
	}
	// 调用方自己的 ctx 更短时以它为准
	cctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	long := dialTest(t, url, 5*time.Second)
	start = time.Now()
	if err := long.evaluate(cctx, "x", nil); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("应当以调用方的 ctx 为准：%v（%v）", err, time.Since(start))
	}
}

func TestCDP_AConnectionDropFailsPendingAndLaterCalls(t *testing.T) {
	url := startWS(t, func(r *http.Request, c *websocket.Conn) {
		if _, err := readReq(r.Context(), c); err == nil {
			_ = c.CloseNow()
		}
	})
	c := dialTest(t, url, 5*time.Second)
	start := time.Now()
	if err := c.evaluate(context.Background(), "x", nil); err == nil {
		t.Fatal("连接被对端断开，调用应当失败")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("连接断开后应当立刻失败，而不是等到调用时限")
	}
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		t.Fatal("读循环应当结束并标记连接已断开")
	}
	start = time.Now()
	err := c.evaluate(context.Background(), "again", nil)
	if err == nil || !strings.Contains(err.Error(), "断开") || time.Since(start) > time.Second {
		t.Fatalf("断开之后的调用应当立刻返回「已断开」：%v", err)
	}
}

func TestCDP_BigRepliesAreAcceptedUpToTheLimitAndDropTheConnectionBeyondIt(t *testing.T) {
	url := startWS(t, func(r *http.Request, c *websocket.Conn) {
		n := 0
		for {
			req, err := readReq(r.Context(), c)
			if err != nil {
				return
			}
			n++
			size := 1 << 20 // 1 MiB：远大于库的默认读取上限（32 KiB），但在我们的上限之内（页面快照可以很大）
			if n == 2 {
				size = maxCDPMessage + 1024 // 超过上限
			}
			writeJSON(r.Context(), c, evalReply(req.ID, strings.Repeat("a", size)))
		}
	})
	c := dialTest(t, url, 5*time.Second)
	var got string
	if err := c.evaluate(context.Background(), "big", &got); err != nil || len(got) != 1<<20 {
		t.Fatalf("上限之内的大消息应当被接受：len=%d err=%v", len(got), err)
	}
	start := time.Now()
	if err := c.evaluate(context.Background(), "too big", nil); err == nil {
		t.Fatal("超过读取上限的消息不应被接受")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("应当很快失败")
	}
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		t.Fatal("超限之后连接应当被丢弃")
	}
}

func TestCDP_ConcurrentCallsAreMatchedByID(t *testing.T) {
	url := startWS(t, func(r *http.Request, c *websocket.Conn) {
		var wg sync.WaitGroup
		defer wg.Wait()
		for {
			req, err := readReq(r.Context(), c)
			if err != nil {
				return
			}
			wg.Add(1)
			go func() { // 乱序、随机延迟地回答，值取自请求本身
				defer wg.Done()
				time.Sleep(time.Duration(rand.Intn(15)) * time.Millisecond)
				writeJSON(r.Context(), c, evalReply(req.ID, req.Params["expression"]))
			}()
		}
	})
	c := dialTest(t, url, 5*time.Second)
	var wg sync.WaitGroup
	errs := make(chan string, 64)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			want := fmt.Sprintf("call-%02d", i)
			var got string
			if err := c.evaluate(context.Background(), want, &got); err != nil || got != want {
				errs <- fmt.Sprintf("第 %d 个调用得到 %q，err=%v", i, got, err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}

func TestCDP_ClickAndInsertTextSendOnlyTrustedInput(t *testing.T) {
	var mu sync.Mutex
	var got []cdpReq
	url := startWS(t, func(r *http.Request, c *websocket.Conn) {
		for {
			req, err := readReq(r.Context(), c)
			if err != nil {
				return
			}
			mu.Lock()
			got = append(got, req)
			mu.Unlock()
			writeJSON(r.Context(), c, map[string]any{"id": req.ID, "result": map[string]any{}})
		}
	})
	c := dialTest(t, url, 2*time.Second)
	ctx := context.Background()
	if err := c.click(ctx, 10.5, 20.25); err != nil {
		t.Fatal(err)
	}
	if err := c.insertText(ctx, "你好，世界"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 4 {
		t.Fatalf("应当恰好 4 条命令：%+v", got)
	}
	wantTypes := []string{"mouseMoved", "mousePressed", "mouseReleased"}
	for i, typ := range wantTypes {
		if got[i].Method != "Input.dispatchMouseEvent" || got[i].Params["type"] != typ || got[i].Params["x"] != 10.5 || got[i].Params["y"] != 20.25 {
			t.Fatalf("第 %d 条应是 %s：%+v", i, typ, got[i])
		}
	}
	if got[1].Params["button"] != "left" || got[1].Params["clickCount"] != float64(1) || got[2].Params["button"] != "left" || got[2].Params["clickCount"] != float64(1) {
		t.Fatalf("按下/抬起应是左键单击：%+v %+v", got[1], got[2])
	}
	if got[3].Method != "Input.insertText" || got[3].Params["text"] != "你好，世界" {
		t.Fatalf("文字应当经 Input.insertText 原样输入：%+v", got[3])
	}
}

// echoWS 起一个对每条命令都立刻回一个空结果的假页面，并记下收到的命令。
func echoWS(t *testing.T, onReq func(cdpReq)) (url string, received func() []cdpReq) {
	t.Helper()
	var mu sync.Mutex
	var got []cdpReq
	url = startWS(t, func(r *http.Request, c *websocket.Conn) {
		for {
			req, err := readReq(r.Context(), c)
			if err != nil {
				return
			}
			mu.Lock()
			got = append(got, req)
			mu.Unlock()
			if onReq != nil {
				onReq(req)
			}
			writeJSON(r.Context(), c, evalReply(req.ID, 1))
		}
	})
	return url, func() []cdpReq {
		mu.Lock()
		defer mu.Unlock()
		return append([]cdpReq(nil), got...)
	}
}

// 回归（#295 S2 间歇失败的根因）：coder/websocket 在写操作的 ctx 到期时会把整条连接关掉——哪怕 ctx 在写开始之前就已经到期。
// 轮询的截止时间 ctx 曾一路传到写，于是每次轮询超时都有一定概率毁掉后面「清草稿 / 还原选中」要用的同一条连接。
// 已经结束的 ctx：既不能发出任何命令（截止之后不再有新的界面动作），也不能弄坏连接。
func TestCDP_AFinishedContextSendsNothingAndNeverBreaksTheConnection(t *testing.T) {
	url, received := echoWS(t, nil)
	c := dialTest(t, url, 2*time.Second)
	dead, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 400; i++ {
		var v int
		if err := c.evaluate(dead, "1", &v); !errors.Is(err, context.Canceled) {
			t.Fatalf("第 %d 次 evaluate：已结束的 ctx 应直接返回 context.Canceled：%v", i, err)
		}
		if err := c.click(dead, 1, 2); !errors.Is(err, context.Canceled) {
			t.Fatalf("第 %d 次 click：%v", i, err)
		}
		if err := c.insertText(dead, "x"); !errors.Is(err, context.Canceled) {
			t.Fatalf("第 %d 次 insertText：%v", i, err)
		}
	}
	var v int
	if err := c.evaluate(context.Background(), "1", &v); err != nil || v != 1 {
		t.Fatalf("已结束的 ctx 不该弄坏连接：v=%d err=%v", v, err)
	}
	if got := received(); len(got) != 1 {
		t.Fatalf("已结束的 ctx 不该发出任何命令，服务端只应收到最后那一条：%d 条 %+v", len(got), got)
	}
}

// 回归：调用方的截止时间落在一次调用的任何位置（写之前、写之中、等应答时），都只会让这次调用成功或超时，
// 不会让同一条连接上之后的调用失败。时限取 0～1.5 ms 的随机值，让到期点扫过一次调用的各个阶段。
func TestCDP_DeadlinesLandingAnywhereInACallNeverKillTheConnection(t *testing.T) {
	url, _ := echoWS(t, nil)
	c := dialTest(t, url, 2*time.Second)
	rnd := rand.New(rand.NewSource(295))
	var timedOut, ok int
	for i := 0; i < 800; i++ {
		d := time.Duration(rnd.Intn(1500)) * time.Microsecond
		cctx, cancel := context.WithTimeout(context.Background(), d)
		var v int
		err := c.evaluate(cctx, "1", &v)
		cancel()
		switch {
		case err == nil:
			ok++
		case errors.Is(err, context.DeadlineExceeded):
			timedOut++
		default:
			t.Fatalf("第 %d 次（时限 %v）：只应成功或超时，不应因连接被关而失败：%v", i, d, err)
		}
	}
	var v int
	if err := c.evaluate(context.Background(), "1", &v); err != nil || v != 1 {
		t.Fatalf("到期点落在调用里不该弄坏连接（成功 %d 超时 %d）：v=%d err=%v", ok, timedOut, v, err)
	}
	if ok == 0 || timedOut == 0 {
		t.Logf("提示：到期点没有同时覆盖成功与超时两种结果（成功 %d 超时 %d），覆盖面偏窄", ok, timedOut)
	}
}

// 确定性地守住「写用的 ctx 与调用方无关」：调用方的 ctx 恰好在写的时候到期，传给写的 ctx 不能跟着到期
// （否则 coder/websocket 会关掉连接）。上面那个随机时限的测试只能概率性地碰到这个窗口，所以另用接缝断言。
func TestCDP_TheWriteContextIsIndependentOfTheCallers(t *testing.T) {
	url, _ := echoWS(t, nil)
	c := dialTest(t, url, 2*time.Second)
	realWrite := c.write
	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var sawCanceled atomic.Bool
	c.write = func(wctx context.Context, raw []byte) error {
		cancel() // 调用方的 ctx 恰好在写的时候到期
		if wctx.Err() != nil {
			sawCanceled.Store(true)
		}
		return realWrite(wctx, raw)
	}
	var v int
	_ = c.evaluate(cctx, "1", &v) // 命令已经写出，调用方又取消了：拿到应答或返回 ctx 错误都可以
	if sawCanceled.Load() {
		t.Fatal("传给写的 ctx 跟着调用方的 ctx 一起结束了：coder/websocket 会因此关掉整条连接")
	}
	c.write = realWrite
	if err := c.evaluate(context.Background(), "1", &v); err != nil || v != 1 {
		t.Fatalf("调用方在写的时候到期，不该弄坏连接：v=%d err=%v", v, err)
	}
}

// 点击一旦开始就一气呵成：调用方的 ctx 恰好在「按下」之后结束，「抬起」仍然要发，页面里不能留下没松开的鼠标键。
func TestCDP_AClickThatHasStartedAlwaysReleasesTheButton(t *testing.T) {
	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	url, received := echoWS(t, func(req cdpReq) {
		if req.Params["type"] == "mousePressed" {
			cancel()
		}
	})
	c := dialTest(t, url, 2*time.Second)
	if err := c.click(cctx, 5, 6); err != nil {
		t.Fatalf("已经开始的点击应当完成：%v", err)
	}
	var types []string
	for _, r := range received() {
		typ, _ := r.Params["type"].(string)
		types = append(types, typ)
	}
	if strings.Join(types, ",") != "mouseMoved,mousePressed,mouseReleased" {
		t.Fatalf("按下之后必须抬起：%v", types)
	}
}

// 「按下」的应答丢了（命令可能已经送达页面）：仍然要发「抬起」，并把按下的错误如实返回。
func TestCDP_AClickWhosePressReplyIsLostStillReleases(t *testing.T) {
	var mu sync.Mutex
	var types []string
	url := startWS(t, func(r *http.Request, c *websocket.Conn) {
		for {
			req, err := readReq(r.Context(), c)
			if err != nil {
				return
			}
			typ, _ := req.Params["type"].(string)
			mu.Lock()
			types = append(types, typ)
			mu.Unlock()
			if typ == "mousePressed" {
				continue // 不回应：模拟应答丢失
			}
			writeJSON(r.Context(), c, evalReply(req.ID, 1))
		}
	})
	c := dialTest(t, url, 150*time.Millisecond)
	err := c.click(context.Background(), 5, 6)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("应当如实返回按下的超时：%v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(types, ",") != "mouseMoved,mousePressed,mouseReleased" {
		t.Fatalf("按下的应答丢了也必须发抬起：%v", types)
	}
}

func TestDialCDP_FailsFastWhenNothingListens(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	start := time.Now()
	if _, err := dialCDP(context.Background(), fmt.Sprintf("ws://127.0.0.1:%d/devtools/page/X", port), time.Second); err == nil {
		t.Fatal("应当连不上")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("连不上应当很快失败")
	}
}

func TestTruncateRunes(t *testing.T) {
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{{"abc", 5, "abc"}, {"abcdef", 3, "abc"}, {"你好世界", 2, "你好"}, {"", 3, ""}, {"abc", 0, ""}} {
		if got := truncateRunes(c.in, c.n); got != c.want {
			t.Errorf("truncateRunes(%q,%d)=%q，想要 %q", c.in, c.n, got, c.want)
		}
	}
}
