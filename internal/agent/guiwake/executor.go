// Package guiwake 是 Agent 里的「GUI 唤醒」执行器：通过 Cursor 客户端的本机调试端口（CDP），
// 在它的「Agents」窗口里新建会话，或在旧会话的输入框里输入文字并发送。
//
// 安全边界（设计稿 §4，D-445）：
//   - 只连同意文件里写明的 127.0.0.1:<端口>；同意文件在本机、由主机所有者写，Hub 改不了；
//   - Hub 只能发「动作 + 目标 + 文字」，页面里执行的脚本全是本包的常量；
//   - 每次动作前后都有明确的判据：发之前 not_sent 才能回退到 CLI 唤醒，点了发送之后只有 sent / unknown；
//   - 同一个幂等键最多动手一次；每次请求都写本机审计日志（只记长度与指纹）。
package guiwake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// Timing 是各个等待的时限。零值字段取默认；测试里缩短。
type Timing struct {
	Total       time.Duration // 一次请求的总时限
	Call        time.Duration // 单次 CDP 调用
	Select      time.Duration // 点击会话行之后等面板挂载
	Poll        time.Duration // 轮询间隔
	Input       time.Duration // 文字出现在输入框里
	SendReady   time.Duration // 提交按钮变成「可发送」
	Evidence    time.Duration // 点发送之后等证据
	NewComposer time.Duration // 点 New Agent 之后等新输入框
	NewRow      time.Duration // 点发送之后等新会话行出现
	Settle      time.Duration // 看到新行之后再观察一小会儿，确认没有第二行
}

// DefaultTiming 是设计稿 §5.4 的取值。
func DefaultTiming() Timing {
	return Timing{
		Total: 45 * time.Second, Call: 8 * time.Second, Select: 8 * time.Second, Poll: 100 * time.Millisecond,
		Input: 2 * time.Second, SendReady: 3 * time.Second, Evidence: 12 * time.Second,
		NewComposer: 8 * time.Second, NewRow: 20 * time.Second, Settle: 600 * time.Millisecond,
	}
}

func (t Timing) withDefaults() Timing {
	d := DefaultTiming()
	pick := func(v *time.Duration, def time.Duration) {
		if *v <= 0 {
			*v = def
		}
	}
	pick(&t.Total, d.Total)
	pick(&t.Call, d.Call)
	pick(&t.Select, d.Select)
	pick(&t.Poll, d.Poll)
	pick(&t.Input, d.Input)
	pick(&t.SendReady, d.SendReady)
	pick(&t.Evidence, d.Evidence)
	pick(&t.NewComposer, d.NewComposer)
	pick(&t.NewRow, d.NewRow)
	pick(&t.Settle, d.Settle)
	return t
}

// Options 是构造执行器的参数。
type Options struct {
	DataDir string // Agent 数据目录：同意文件、幂等表、审计日志都放这里
	Timing  Timing
	Now     func() time.Time

	// 进程指标（#320 阶段 1）：只有同意文件里 maintain=observe 才会用到，否则一个进程都不读。三项都可以留空取默认值，供测试注入。
	Procs        ProcSource    // 读本机进程表的来源；缺省读真实的进程表
	ProcInterval time.Duration // 后台采样间隔；缺省 60 秒
	ProcWindow   time.Duration // CPU 平均值的窗口；缺省 20 分钟
}

// Executor 执行 GUI 唤醒请求。同一时刻只做一件事（第二个请求得到 busy_host）。
type Executor struct {
	dataDir string
	t       Timing
	now     func() time.Time
	gate    chan struct{}
	state   *stateStore
	audit   *auditLog
	proc    *procSampler // 进程指标的采样器；只有 maintain=observe 时才有数据
}

// New 构造执行器。
func New(o Options) *Executor {
	now := o.Now
	if now == nil {
		now = time.Now
	}
	procs := o.Procs
	if procs == nil {
		procs = systemProcSource()
	}
	return &Executor{
		dataDir: o.DataDir, t: o.Timing.withDefaults(), now: now,
		gate:  make(chan struct{}, 1),
		state: newStateStore(o.DataDir, now),
		audit: newAuditLog(o.DataDir),
		proc:  newProcSampler(procs, now, o.ProcInterval, o.ProcWindow),
	}
}

// Status 返回 hello 里要自报的内容：同意文件有效且启用时是 on + 允许的动作；否则 off。
func Status(dataDir string) (mode, ops string) {
	cfg, err := LoadConsent(dataDir)
	if err != nil {
		return termproto.GuiWakeOff, ""
	}
	return termproto.GuiWakeOn, cfg.AllowList()
}

// Do 处理一个请求。它不会 panic、不会返回未净化的结果；每次调用都写一行审计日志。
func (e *Executor) Do(ctx context.Context, req termproto.GuiReq) (res termproto.GuiRes) {
	start := e.now()
	var o *op
	registered := false // 幂等表里已有这个键的「已开始」条目
	defer func() {
		if r := recover(); r != nil {
			code, outcome := termproto.GuiErrCDP, termproto.GuiOutcomeNotSent
			if o != nil && o.submitted {
				code, outcome = termproto.GuiErrOutcomeUnknown, termproto.GuiOutcomeUnknown
			}
			res = termproto.GuiRes{Outcome: outcome, Code: code, Msg: "执行器内部异常"}
		}
		res.T, res.Req = termproto.TGuiRes, req.Req
		res.Ms = e.now().Sub(start).Milliseconds()
		res = res.Sanitized()
		if registered {
			e.state.finish(req.Idem, res)
		}
		_ = e.audit.write(auditEntry{At: start, Idem: req.Idem, Op: req.Op, Conv: firstNonEmpty(res.Conv, req.Conv),
			Text: req.Text, Outcome: res.Outcome, Code: res.Code, Ms: res.Ms})
	}()

	if msg := req.Problem(); msg != "" {
		return notSent(termproto.GuiErrBadRequest, msg)
	}
	cfg, err := LoadConsent(e.dataDir)
	if err != nil {
		var ce *ConsentError
		if errors.As(err, &ce) {
			return notSent(ce.Code, ce.Msg)
		}
		return notSent(termproto.GuiErrDisabled, err.Error())
	}
	if !cfg.Allows(req.Op) {
		return notSent(termproto.GuiErrOpNotAllowed, fmt.Sprintf("同意文件没有允许 %s（allow=%s）", req.Op, cfg.AllowList()))
	}

	if req.Op != termproto.GuiOpProbe {
		// 先登记「已开始」，再碰界面：之后无论发生什么，同一个键都不会再动手第二次。
		prev, started, serr := e.state.begin(req.Idem, req.Op)
		if serr != nil {
			return notSent(termproto.GuiErrLocalIO, serr.Error())
		}
		if !started {
			return replayed(prev)
		}
		registered = true
	}

	select {
	case e.gate <- struct{}{}:
		defer func() { <-e.gate }()
	default:
		return notSent(termproto.GuiErrBusy, "这台主机上有另一个 GUI 唤醒正在进行")
	}

	ctx, cancel := context.WithTimeout(ctx, e.t.Total)
	defer cancel()
	o = newOp(e, cfg, req)
	return o.run(ctx)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func notSent(code, msg string) termproto.GuiRes {
	return termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: code, Msg: msg}
}

// replayed 把幂等表里的旧条目变成这次请求的结果：做完了就原样返回（带 replayed 证据），没做完则 unknown/duplicate。
func replayed(prev *stateEntry) termproto.GuiRes {
	if prev != nil && prev.Done && prev.Res != nil {
		r := *prev.Res
		r.Evidence = append(append([]string(nil), r.Evidence...), "replayed")
		return r
	}
	return termproto.GuiRes{Outcome: termproto.GuiOutcomeUnknown, Code: termproto.GuiErrDuplicate,
		Msg: "同一个幂等键的请求已经开始过，结果不明（可能仍在进行，或 Agent 中途重启过）；不会再动手"}
}

// ---- 一次请求的运行上下文 ----

type selectorError struct{ name string }

func (e *selectorError) Error() string { return "选择器写法不对：" + e.name }

type op struct {
	e   *Executor
	cfg *Resolved
	req termproto.GuiReq

	conn    *cdpConn
	browser string
	pages   int

	ours   string // 归一化后的文字（折叠空白）
	prefix string // ours 的前若干个字符，用来在页面里认出「我们的文字」

	evidence  []string
	submitted bool   // 已点下发送：此后失败一律是 unknown，不再是 not_sent
	state     string // 最近一次判定的会话状态
	last      *snapshot
	conv      string // 结果里回报的会话编号

	// rowsBefore 是 new 动作点 New Agent 之前侧栏里已有的会话行：收尾时靠它认出「现在选中的是不是我们新建的那一行」。
	rowsBefore map[string]bool
}

const prefixRunes = 20

func newOp(e *Executor, cfg *Resolved, req termproto.GuiReq) *op {
	ours := normText(req.Text)
	return &op{e: e, cfg: cfg, req: req, ours: ours, prefix: firstRunes(ours, prefixRunes), conv: req.Conv}
}

// normText 与页面里的 norm 一致：去零宽字符、折叠空白、去首尾空白。
func normText(s string) string {
	s = strings.NewReplacer("\u200b", "", "\ufeff", "").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

func firstRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func (o *op) ev(tokens ...string) { o.evidence = append(o.evidence, tokens...) }

func (o *op) result(r termproto.GuiRes) termproto.GuiRes {
	r.Conv = firstNonEmpty(r.Conv, o.conv)
	if r.State == "" {
		r.State = o.state
	}
	r.Evidence = append(append([]string(nil), o.evidence...), r.Evidence...)
	return r
}

// keepsCodeAfterSubmit：点了发送之后仍然如实保留的错误码。timeout / cdp_error 说明「没拿到结果」；
// new_id_unresolved 说明「发出去了，但认不出新会话」（Hub 据此知道该去客户端里找，而不是当成普通的结果不明）。
// 其余的码（send_disabled、blocked_dialog、focus_failed……）的意思都是「还没发」，点了发送之后再报会误导，统一成 outcome_unknown。
func keepsCodeAfterSubmit(code string) bool {
	switch code {
	case termproto.GuiErrTimeout, termproto.GuiErrCDP, termproto.GuiErrNewIDUnresolved:
		return true
	}
	return false
}

// fail 返回失败结果：还没点发送 → not_sent；点了 → unknown（code 按 keepsCodeAfterSubmit 保留或改成 outcome_unknown，便于排查）。失败时附上最近的页面快照，便于校准选择器。
func (o *op) fail(code, msg string) termproto.GuiRes {
	r := termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: code, Msg: msg}
	if o.submitted {
		r.Outcome = termproto.GuiOutcomeUnknown
		r.Msg = strings.TrimSpace("点了发送之后出错：" + msg)
		if !keepsCodeAfterSubmit(code) {
			r.Code = termproto.GuiErrOutcomeUnknown
		}
	}
	if o.last != nil {
		conv := ""
		if len(o.last.rowsFor(o.req.Conv)) == 1 {
			conv = o.req.Conv
		}
		r.Probe = o.probeSummary(o.last, conv)
	}
	return o.result(r)
}

// errRes 把底层错误映射成结果。
func (o *op) errRes(err error) termproto.GuiRes {
	var se *selectorError
	switch {
	case errors.As(err, &se):
		return o.fail(termproto.GuiErrSelectorInvalid, se.Error())
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return o.fail(termproto.GuiErrTimeout, "超过总时限")
	default:
		return o.fail(termproto.GuiErrCDP, truncateRunes(err.Error(), 200))
	}
}

func (o *op) run(ctx context.Context) termproto.GuiRes {
	if r, ok := o.open(ctx); !ok {
		return r
	}
	defer o.conn.close()
	switch o.req.Op {
	case termproto.GuiOpProbe:
		return o.probe(ctx)
	case termproto.GuiOpResume:
		return o.resume(ctx)
	case termproto.GuiOpNew:
		return o.newConv(ctx)
	}
	return notSent(termproto.GuiErrBadRequest, "未知动作")
}

// open 找到唯一一个目标页面并连上。
func (o *op) open(ctx context.Context) (termproto.GuiRes, bool) {
	ep := newEndpoint(o.cfg.Port)
	targets, err := ep.list(ctx)
	if err != nil {
		if errors.Is(err, errNoEndpoint) {
			r := notSent(termproto.GuiErrNoEndpoint, fmt.Sprintf("连不上 %s：Cursor 没有用 --remote-debugging-port 启动，或端口不对", o.cfg.Endpoint))
			r.Probe = &termproto.GuiProbe{Reachable: false, Selectors: o.cfg.Selectors.Version}
			return o.result(r), false
		}
		return o.errRes(err), false
	}
	o.browser, _ = ep.version(ctx)
	var match []Target
	for _, t := range targets {
		if t.Type == "page" && t.Title == o.cfg.Title && o.cfg.URLRegexp.MatchString(t.URL) {
			match = append(match, t)
		}
	}
	o.pages = len(match)
	switch len(match) {
	case 0:
		r := notSent(termproto.GuiErrNoPage, fmt.Sprintf("端点可达，但没有标题为 %q 的页面（共 %d 个目标）", o.cfg.Title, len(targets)))
		r.Probe = &termproto.GuiProbe{Reachable: true, Browser: o.browser, Pages: 0, Selectors: o.cfg.Selectors.Version}
		return o.result(r), false
	case 1:
	default:
		r := notSent(termproto.GuiErrAmbiguousPage, fmt.Sprintf("有 %d 个页面同时匹配，无法确定该操作哪一个", len(match)))
		r.Probe = &termproto.GuiProbe{Reachable: true, Browser: o.browser, Pages: len(match), Selectors: o.cfg.Selectors.Version}
		return o.result(r), false
	}
	if err := ep.checkWSURL(match[0].WebSocketDebuggerURL); err != nil {
		return o.fail(termproto.GuiErrCDP, err.Error()), false
	}
	conn, err := dialCDP(ctx, match[0].WebSocketDebuggerURL, o.e.t.Call)
	if err != nil {
		return o.errRes(err), false
	}
	o.conn = conn
	return termproto.GuiRes{}, true
}
