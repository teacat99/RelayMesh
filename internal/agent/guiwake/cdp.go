package guiwake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// 一个最小的 Chrome DevTools Protocol（CDP）客户端：只做 GUI 唤醒用得到的几件事。
//
//   - HTTP：GET /json/version、GET /json/list（只连 127.0.0.1:<同意文件里的端口>，不跟随重定向，不走代理）；
//   - WebSocket：连页面的 webSocketDebuggerUrl（必须是同一端口的 ws://127.0.0.1/devtools/page/…；**不发 Origin**，
//     所以不需要 --remote-allow-origins=*）；
//   - 方法：Runtime.evaluate、Input.insertText、Input.dispatchMouseEvent。
//
// 每次动作开一条连接、结束关闭，不常驻。

const (
	maxListBytes  = 1 << 20 // /json/list 与 /json/version 响应的读取上限
	maxCDPMessage = 4 << 20 // 单条 CDP 消息的读取上限
)

// errNoEndpoint 表示端点连不上（Cursor 没有用调试端口启动，或端口不对）。
var errNoEndpoint = errors.New("端点连不上")

// Target 是 /json/list 里的一项。
type Target struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	Title                string `json:"title"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// endpoint 是对一个本机调试端口的 HTTP 访问。
type endpoint struct {
	port int
	hc   *http.Client
}

func newEndpoint(port int) *endpoint {
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true, ResponseHeaderTimeout: 4 * time.Second}
	return &endpoint{
		port: port,
		hc: &http.Client{
			Transport:     tr,
			Timeout:       6 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (e *endpoint) hostPort() string { return "127.0.0.1:" + strconv.Itoa(e.port) }

func (e *endpoint) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+e.hostPort()+path, nil)
	if err != nil {
		return err
	}
	resp, err := e.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %v", errNoEndpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("调试端点返回 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxListBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxListBytes {
		return errors.New("调试端点的响应过大")
	}
	return json.Unmarshal(data, out)
}

// version 返回 /json/version 里的 Browser（如 Chrome/148.0.7778.280）；失败返回空串。
func (e *endpoint) version(ctx context.Context) (string, error) {
	var v struct {
		Browser string `json:"Browser"`
	}
	if err := e.get(ctx, "/json/version", &v); err != nil {
		return "", err
	}
	return v.Browser, nil
}

func (e *endpoint) list(ctx context.Context) ([]Target, error) {
	var ts []Target
	if err := e.get(ctx, "/json/list", &ts); err != nil {
		return nil, err
	}
	return ts, nil
}

// pageWSPath 是页面调试地址允许的路径：/devtools/page/<id>，id 只含字母数字与 _ -（Chromium 给的是 32 位十六进制）。
// 不接受多余的路径段、点段（..）与转义：地址来自浏览器自己的列表，这里仍然当作不可信输入核对。
var pageWSPath = regexp.MustCompile(`^/devtools/page/[A-Za-z0-9_-]{1,128}$`)

// checkWSURL 要求页面的调试地址是同一回环端口上的 ws://127.0.0.1:<端口>/devtools/page/<id>，没有用户信息、查询串与片段。
func (e *endpoint) checkWSURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("页面的调试地址无法解析")
	}
	if u.Scheme != "ws" || u.Host != e.hostPort() || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawFragment != "" || !pageWSPath.MatchString(u.Path) || (u.RawPath != "" && u.RawPath != u.Path) {
		return errors.New("页面的调试地址不是同一回环端口上的 ws://127.0.0.1/devtools/page/<id>")
	}
	return nil
}

// ---- WebSocket 上的 CDP ----

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpError) Error() string { return fmt.Sprintf("CDP 错误 %d: %s", e.Code, e.Message) }

// jsError 是页面脚本抛出的异常。
type jsError struct{ Text string }

func (e *jsError) Error() string { return "页面脚本异常: " + e.Text }

type cdpMsg struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *cdpError       `json:"error"`
}

type cdpConn struct {
	ws          *websocket.Conn
	callTimeout time.Duration
	// write 写一条文本消息。单独成字段只为让测试能确定性地断言「写用的 ctx 与调用方无关」（见 call 的第二条不变量）。
	write func(ctx context.Context, raw []byte) error

	mu      sync.Mutex
	next    int
	pending map[int]chan cdpMsg
	done    chan struct{}
	err     error
	cancel  context.CancelFunc
}

// dialCDP 连页面的调试地址。不发 Origin；读上限 maxCDPMessage。
func dialCDP(ctx context.Context, wsURL string, callTimeout time.Duration) (*cdpConn, error) {
	dctx, dcancel := context.WithTimeout(ctx, 5*time.Second)
	defer dcancel()
	ws, _, err := websocket.Dial(dctx, wsURL, &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: &http.Transport{Proxy: nil}},
	})
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(maxCDPMessage)
	rctx, rcancel := context.WithCancel(context.Background())
	c := &cdpConn{ws: ws, callTimeout: callTimeout, pending: map[int]chan cdpMsg{}, done: make(chan struct{}), cancel: rcancel}
	c.write = func(ctx context.Context, raw []byte) error { return ws.Write(ctx, websocket.MessageText, raw) }
	go c.readLoop(rctx)
	return c, nil
}

func (c *cdpConn) readLoop(ctx context.Context) {
	for {
		_, data, err := c.ws.Read(ctx)
		if err != nil {
			c.mu.Lock()
			c.err = err
			close(c.done)
			c.mu.Unlock()
			return
		}
		var m cdpMsg
		if json.Unmarshal(data, &m) != nil || m.ID == 0 {
			continue // 事件（没有 id）与无法解析的消息：这里不关心
		}
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
}

// call 发一条 CDP 命令并等应答；单次不超过 callTimeout，也不超过 ctx。
//
// 两条不变量（都来自 coder/websocket 的行为：写操作的 ctx 一旦到期——哪怕在写开始之前就已经到期——整条连接会被关掉）：
//  1. ctx 已经结束就不再发命令。否则带着过期 ctx 的写会随机地把连接关掉，一次轮询超时就会连带毁掉后面的
//     「清掉我们输入的草稿」与「还原原来选中的会话」（它们靠同一条连接）；同时也保证截止之后不会再有新的界面动作。
//  2. 写与调用方的 ctx 脱钩，只受 callTimeout 约束：调用方的截止时间恰好落在写的过程里，只会让这次调用等不到应答
//     而返回，不会关连接。写本身卡住超过 callTimeout 才算连接坏了，由库关掉连接。
func (c *cdpConn) call(ctx context.Context, method string, params, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, c.callTimeout)
	defer cancel()
	ch := make(chan cdpMsg, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		err := c.err
		c.mu.Unlock()
		return fmt.Errorf("CDP 连接已断开: %w", err)
	default:
	}
	c.next++
	id := c.next
	c.pending[id] = ch
	c.mu.Unlock()
	drop := func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}
	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		drop()
		return err
	}
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), c.callTimeout)
	werr := c.write(wctx, raw)
	wcancel()
	if werr != nil {
		drop()
		return werr
	}
	finish := func(m cdpMsg) error {
		if m.Error != nil {
			return m.Error
		}
		if out != nil && len(m.Result) > 0 {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	}
	select {
	case m := <-ch:
		return finish(m)
	case <-ctx.Done():
		drop()
		return ctx.Err()
	case <-c.done:
		// 应答与断线可能紧挨着到：readLoop 先把应答放进 ch、再读到 EOF 关掉 done，等这里被调度到时两个分支都就绪，
		// select 在就绪的分支里随机挑，会把已经到手的应答丢掉、报「连接已断开」。应答先到的就该算数，所以先把 ch 清一遍。
		select {
		case m := <-ch:
			return finish(m)
		default:
		}
		drop()
		return fmt.Errorf("CDP 连接已断开: %w", c.err)
	}
}

// evaluate 在页面里求值一段脚本（returnByValue），把结果解到 out。脚本是源码里的常量，参数只以 JSON 字面量出现。
func (c *cdpConn) evaluate(ctx context.Context, expr string, out any) error {
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := c.call(ctx, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, &r); err != nil {
		return err
	}
	if r.ExceptionDetails != nil {
		text := r.ExceptionDetails.Exception.Description
		if text == "" {
			text = r.ExceptionDetails.Text
		}
		return &jsError{Text: truncateRunes(text, 200)}
	}
	if out == nil {
		return nil
	}
	if len(r.Result.Value) == 0 {
		return errors.New("页面脚本没有返回值")
	}
	return json.Unmarshal(r.Result.Value, out)
}

// insertText 把文字插入当前获得焦点的元素（Input.insertText，等价于输入法提交；文字不经过任何脚本）。
func (c *cdpConn) insertText(ctx context.Context, text string) error {
	return c.call(ctx, "Input.insertText", map[string]any{"text": text}, nil)
}

// click 在视口坐标 (x, y) 处做一次鼠标左键单击（移动 → 按下 → 抬起），产生的是受信任的输入事件。
//
// 只在开始之前看一次 ctx：已经结束就什么都不发；一旦开始，三个事件一气呵成，不受调用方中途到期的影响（每个事件仍各自受
// callTimeout 约束，所以最坏也只是 3 × callTimeout），并且「按下」之后无论成败都要发「抬起」——应答丢了不等于没按下，
// 漏掉抬起会让用户的 Cursor 窗口里留下一个没松开的鼠标键。
func (c *cdpConn) click(ctx context.Context, x, y float64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ictx := context.WithoutCancel(ctx)
	ev := func(typ string, buttons int) map[string]any {
		m := map[string]any{"type": typ, "x": x, "y": y}
		if typ != "mouseMoved" {
			m["button"], m["buttons"], m["clickCount"] = "left", buttons, 1
		}
		return m
	}
	if err := c.call(ictx, "Input.dispatchMouseEvent", ev("mouseMoved", 0), nil); err != nil {
		return err
	}
	pressErr := c.call(ictx, "Input.dispatchMouseEvent", ev("mousePressed", 1), nil)
	releaseErr := c.call(ictx, "Input.dispatchMouseEvent", ev("mouseReleased", 0), nil)
	if pressErr != nil {
		return pressErr
	}
	return releaseErr
}

// close 关闭连接并结束读循环。
func (c *cdpConn) close() {
	_ = c.ws.CloseNow() // CDP 不需要关闭握手；CloseNow 立刻断开，不会等对端回应
	c.cancel()
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
