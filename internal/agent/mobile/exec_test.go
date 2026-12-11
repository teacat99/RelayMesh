package mobile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/cli"
)

// ---------- 测试用的时钟、假 Runner、事件接收 ----------

// fakeClock 是手动推进的时钟。Advance 先改时间、再阻塞地交一个 tick（循环取走之后才返回），
// 所以连着两次 Advance 之间，前一个 tick 一定已经处理完——Sync（不改时间的 Advance）就是「处理完了」的屏障。
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
	tk  *fakeTicker
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) NewTicker(time.Duration) execTicker {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tk = &fakeTicker{ch: make(chan time.Time), stopped: make(chan struct{})}
	return c.tk
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now, tk := c.now, c.tk
	c.mu.Unlock()
	tk.fire(now)
}

func (c *fakeClock) Sync() { c.Advance(0) }

type fakeTicker struct {
	ch      chan time.Time
	stopped chan struct{}
	once    sync.Once
}

func (f *fakeTicker) C() <-chan time.Time { return f.ch }
func (f *fakeTicker) Stop()               { f.once.Do(func() { close(f.stopped) }) }

// fire 交一个 tick；循环已经退出（定时器停了）就直接返回，不会卡住测试。
func (f *fakeTicker) fire(t time.Time) {
	select {
	case f.ch <- t:
	case <-f.stopped:
	}
}

// fakeExecRunner 代替 *Runner：日志环用真的 ring（序号语义与生产一致），每次 Start 换一个新环，和 Runner 一样。
type fakeExecRunner struct {
	mu        sync.Mutex
	logs      *ring
	st        Status
	running   bool
	startCfgs []Config
	startErr  error
	stopCalls []time.Duration
	stopErr   error
	bootLines []string // 每次 Start 一开始就写进新日志环的行（Agent 刚起来就会打日志）
}

func (f *fakeExecRunner) Start(cfg Config) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return f.startErr
	}
	if f.running {
		return errRunning
	}
	f.running = true
	f.startCfgs = append(f.startCfgs, cfg)
	f.logs = newRing(nil)
	for _, l := range f.bootLines {
		fmt.Fprintln(f.logs, l)
	}
	f.st = Status{State: StateStarting, Since: 1}
	return nil
}

func (f *fakeExecRunner) setBoot(lines ...string) {
	f.mu.Lock()
	f.bootLines = lines
	f.mu.Unlock()
}

func (f *fakeExecRunner) Stop(timeout time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCalls = append(f.stopCalls, timeout)
	f.running = false
	f.st = Status{State: StateStopped, Detail: "已停止", Exit: "已停止", Since: 9}
	return f.stopErr
}

func (f *fakeExecRunner) Status() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}

func (f *fakeExecRunner) LogsSince(seq uint64) ([]string, uint64, uint64) {
	f.mu.Lock()
	lg := f.logs
	f.mu.Unlock()
	if lg == nil {
		return nil, 0, 0
	}
	return lg.Since(seq)
}

func (f *fakeExecRunner) logf(format string, a ...any) {
	f.mu.Lock()
	lg := f.logs
	f.mu.Unlock()
	fmt.Fprintf(lg, format+"\n", a...)
}

func (f *fakeExecRunner) setStatus(st Status) {
	f.mu.Lock()
	f.st = st
	f.mu.Unlock()
}

// agentExited 模拟 Agent 自己退出（崩溃 / 报错退出）：驱动进程还在，Runner 已经停了。
func (f *fakeExecRunner) agentExited(why string) {
	f.mu.Lock()
	f.running = false
	f.st = Status{State: StateStopped, Detail: why, Exit: why, Since: 5}
	f.mu.Unlock()
}

func (f *fakeExecRunner) calls() (starts []Config, stops []time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Config(nil), f.startCfgs...), append([]time.Duration(nil), f.stopCalls...)
}

// eventSink 是驱动的标准输出：每个写入都是一行协议 JSON，严格解码后交给测试。failAfter > 0 时写满这么多次之后开始报错（模拟管道断了）。
type eventSink struct {
	t         *testing.T
	ch        chan ExecEvent
	mu        sync.Mutex
	n         int
	failAfter int
}

func (s *eventSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failAfter > 0 && s.n >= s.failAfter {
		return 0, io.ErrClosedPipe
	}
	if !bytes.HasSuffix(p, []byte("\n")) || bytes.Count(p, []byte("\n")) != 1 {
		s.t.Errorf("每次写入应恰好是一行协议行: %q", p)
	}
	var ev ExecEvent
	dec := json.NewDecoder(bytes.NewReader(p))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ev); err != nil {
		s.t.Errorf("协议行不是合法的 ExecEvent: %v: %q", err, p)
	}
	s.n++
	s.ch <- ev
	return len(p), nil
}

type execHarness struct {
	t      *testing.T
	clk    *fakeClock
	pr     *io.PipeReader
	in     *io.PipeWriter
	events chan ExecEvent
	sink   *eventSink
	runner *fakeExecRunner
	done   chan int
	cancel context.CancelFunc
}

const testStartCmd = `{"cmd":"start","config":{"server":"https://hub.example.com","data_dir":"/data/local/tmp/relaymesh-su/agent","deny_model_exec":true}}`

func newExecHarness(t *testing.T, mut func(*ExecOptions, *eventSink)) *execHarness {
	t.Helper()
	h := &execHarness{t: t, clk: newFakeClock(), runner: &fakeExecRunner{}, done: make(chan int, 1)}
	h.events = make(chan ExecEvent, 512)
	h.sink = &eventSink{t: t, ch: h.events}
	h.pr, h.in = io.Pipe()
	o := ExecOptions{In: h.pr, Out: h.sink, Runner: h.runner, Version: "v-test", Rev: "0123456789ab", Uid: 0, Pid: 4242, clock: h.clk}
	if mut != nil {
		mut(&o, h.sink)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- RunExec(ctx, o) }()
	t.Cleanup(func() {
		cancel()
		_ = h.pr.Close()
		_ = h.in.Close()
		select {
		case <-h.done:
		case <-time.After(5 * time.Second):
			t.Error("RunExec 在测试结束后 5 秒内没有退出")
		}
	})
	return h
}

// send 写一行命令；写入会阻塞到读命令的 goroutine 取走，所以返回时这一行至少已经交到读取方手里。
func (h *execHarness) send(line string) {
	h.t.Helper()
	if _, err := io.WriteString(h.in, line+"\n"); err != nil {
		h.t.Fatalf("写标准输入失败: %v", err)
	}
}

func (h *execHarness) next() ExecEvent {
	h.t.Helper()
	select {
	case ev := <-h.events:
		return ev
	case <-time.After(5 * time.Second):
		h.t.Fatal("等事件超时")
		return ExecEvent{}
	}
}

func (h *execHarness) expect(kind string) ExecEvent {
	h.t.Helper()
	ev := h.next()
	if ev.Ev != kind {
		h.t.Fatalf("期望事件 %q，实际 %+v", kind, ev)
	}
	return ev
}

// untilBye 取事件直到 bye，返回此前的全部事件与 bye 本身。
func (h *execHarness) untilBye() (before []ExecEvent, bye ExecEvent) {
	h.t.Helper()
	for {
		ev := h.next()
		if ev.Ev == "bye" {
			return before, ev
		}
		before = append(before, ev)
	}
}

func (h *execHarness) wait() int {
	h.t.Helper()
	select {
	case code := <-h.done:
		h.done <- code // 让 Cleanup 也能读到
		return code
	case <-time.After(5 * time.Second):
		h.t.Fatal("等 RunExec 返回超时")
		return -1
	}
}

// quiet 在 Sync 屏障之后断言：没有新事件、进程还活着。
func (h *execHarness) quiet() {
	h.t.Helper()
	h.clk.Sync()
	select {
	case ev := <-h.events:
		h.t.Fatalf("不该有事件，实际 %+v", ev)
	default:
	}
	select {
	case code := <-h.done:
		h.t.Fatalf("进程不该退出，实际返回 %d", code)
	default:
	}
}

// startAgent 发 start 并读掉 started 与第一条 status。
func (h *execHarness) startAgent() {
	h.t.Helper()
	h.expect("hello")
	h.send(testStartCmd)
	h.expect("started")
	if st := h.expect("status"); st.Status == nil || st.Status.State != StateStarting {
		h.t.Fatalf("start 之后的第一条状态应是 starting: %+v", st)
	}
}

func intp(n int) *int { return &n }

// ---------- 握手、启动、流式日志与状态 ----------

func TestExecHelloStartStreamsLogsAndStatus(t *testing.T) {
	h := newExecHarness(t, nil)
	hello := h.expect("hello")
	if hello.Proto != ExecProto || hello.Version != "v-test" || hello.Rev != "0123456789ab" || hello.Provider != "su" ||
		hello.Uid == nil || *hello.Uid != 0 || hello.Pid != 4242 {
		t.Fatalf("hello 不符: %+v", hello)
	}
	h.send(testStartCmd)
	h.expect("started")
	h.expect("status")

	starts, _ := h.runner.calls()
	if len(starts) != 1 || starts[0].Provider != "su" || !starts[0].DenyModelExec || starts[0].DataDir != "/data/local/tmp/relaymesh-su/agent" {
		t.Fatalf("交给 Runner 的配置不符（权限提供者应由执行文件补上）: %+v", starts)
	}

	h.runner.logf("第一行")
	h.runner.logf("second <line> & \"quoted\"")
	h.clk.Advance(time.Second)
	lg := h.expect("log")
	if len(lg.Lines) != 2 || lg.Lines[0] != "第一行" || lg.Lines[1] != `second <line> & "quoted"` || lg.Next != 2 || lg.Dropped != 0 {
		t.Fatalf("log 事件不符: %+v", lg)
	}
	h.quiet() // 状态没变、心跳没到：不重复发

	h.runner.setStatus(Status{State: "online", Machine: demoMachine, Since: 7})
	h.clk.Advance(time.Second)
	if st := h.expect("status"); st.Status == nil || st.Status.State != "online" || st.Status.Machine != demoMachine {
		t.Fatalf("状态变化应立刻发出: %+v", st)
	}
	// 状态不变：每个心跳间隔（5 秒）重复一次，其间保持安静
	for i := 0; i < 4; i++ {
		h.clk.Advance(time.Second)
		h.quiet()
	}
	h.clk.Advance(time.Second)
	if st := h.expect("status"); st.Status == nil || st.Status.State != "online" {
		t.Fatalf("到了心跳间隔应重复发一次状态: %+v", st)
	}
}

func TestExecLogChunkingAndDropped(t *testing.T) {
	h := newExecHarness(t, nil)
	h.startAgent()

	for i := 0; i < 130; i++ {
		h.runner.logf("l%d", i)
	}
	h.clk.Advance(time.Second)
	var sizes []int
	var nexts []uint64
	var all []string
	for len(all) < 130 {
		ev := h.expect("log")
		sizes, nexts, all = append(sizes, len(ev.Lines)), append(nexts, ev.Next), append(all, ev.Lines...)
		if ev.Dropped != 0 {
			t.Fatalf("没有丢行: %+v", ev)
		}
	}
	if fmt.Sprint(sizes) != "[50 50 30]" || fmt.Sprint(nexts) != "[50 100 130]" || all[0] != "l0" || all[129] != "l129" {
		t.Fatalf("应按 50 行一批、序号连续: 批 %v next %v", sizes, nexts)
	}
	h.quiet() // 状态没变、离心跳还早：日志发完就安静
}

func TestExecLogDroppedWhenRingOverflowsBetweenTicks(t *testing.T) {
	h := newExecHarness(t, nil)
	h.startAgent()
	for i := 0; i < 130; i++ {
		h.runner.logf("a%d", i)
	}
	h.clk.Advance(time.Second)
	for got := 0; got < 130; {
		got += len(h.expect("log").Lines)
	}
	// 两个 tick 之间写了 250 行：日志环只留 200 行，最早的 50 行从来没发出去过
	for i := 0; i < 250; i++ {
		h.runner.logf("b%d", i)
	}
	h.clk.Advance(time.Second)
	first := h.expect("log")
	if first.Dropped != 50 || len(first.Lines) != 50 || first.Lines[0] != "b50" {
		t.Fatalf("第一批应声明丢了 50 行，并从 b50 开始: %+v", first)
	}
	lines := append([]string(nil), first.Lines...)
	for len(lines) < 200 {
		ev := h.expect("log")
		if ev.Dropped != 0 {
			t.Fatalf("Dropped 只在第一批里说一次: %+v", ev)
		}
		lines = append(lines, ev.Lines...)
	}
	if lines[len(lines)-1] != "b249" || len(lines) != 200 {
		t.Fatalf("应连续到 b249: 共 %d 行，尾 %q", len(lines), lines[len(lines)-1])
	}
}

func TestExecRestartResetsLogSequence(t *testing.T) {
	h := newExecHarness(t, nil)
	h.startAgent()
	h.runner.logf("run1-a")
	h.runner.logf("run1-b")
	h.clk.Advance(time.Second)
	if ev := h.expect("log"); len(ev.Lines) != 2 || ev.Next != 2 {
		t.Fatalf("第一次运行的日志: %+v", ev)
	}

	h.runner.agentExited("Agent 退出，退出码 2")
	h.clk.Advance(time.Second)
	if st := h.expect("status"); st.Status == nil || st.Status.State != StateStopped || st.Status.Exit == "" {
		t.Fatalf("Agent 自己退出后状态应变成 stopped 并带原因: %+v", st)
	}
	h.quiet() // 进程不因为 Agent 退出而退出：App 决定重启还是停

	// 新一轮刚起来就有 3 行日志（旧序号是 2）：序号不从 0 重数，头两行就被当成「已经发过」吞掉
	h.runner.setBoot("run2-boot-0", "run2-boot-1", "run2-boot-2")
	h.send(testStartCmd)
	h.expect("started")
	if ev := h.expect("log"); len(ev.Lines) != 3 || ev.Lines[0] != "run2-boot-0" || ev.Next != 3 {
		t.Fatalf("重新启动后日志序号要从 0 重数，否则新一轮的头几行会被吞掉: %+v", ev)
	}
	h.expect("status")
	h.runner.logf("run2-a")
	h.clk.Advance(time.Second)
	if ev := h.expect("log"); len(ev.Lines) != 1 || ev.Lines[0] != "run2-a" || ev.Next != 4 {
		t.Fatalf("接着取新一轮的日志: %+v", ev)
	}
}

// ---------- 防孤儿：启动超时、租约、EOF ----------

func TestExecStartTimeoutWithoutStart(t *testing.T) {
	h := newExecHarness(t, nil)
	h.expect("hello")
	h.clk.Advance(19 * time.Second)
	h.quiet()
	h.clk.Advance(time.Second)
	bye := h.expect("bye")
	if bye.Reason != execReasonStartTimeout || bye.Code == nil || *bye.Code != ExecExitLease || bye.Status != nil {
		t.Fatalf("bye 不符: %+v", bye)
	}
	if code := h.wait(); code != ExecExitLease {
		t.Fatalf("退出码 %d", code)
	}
	if starts, stops := h.runner.calls(); len(starts) != 0 || len(stops) != 0 {
		t.Fatalf("没有 start 就不该碰 Runner: %v %v", starts, stops)
	}
}

func TestExecLeaseExpiresWithoutPing(t *testing.T) {
	h := newExecHarness(t, nil)
	h.startAgent()
	h.clk.Advance(119 * time.Second)
	h.expect("status") // 距上一条状态已超过心跳间隔
	h.quiet()
	h.clk.Advance(time.Second)
	before, bye := h.untilBye()
	_ = before
	if bye.Reason != execReasonLease || bye.Code == nil || *bye.Code != ExecExitLease || bye.Status == nil || bye.Status.State != StateStopped {
		t.Fatalf("bye 不符（租约到期应先停掉 Agent 再说再见）: %+v", bye)
	}
	if code := h.wait(); code != ExecExitLease {
		t.Fatalf("退出码 %d", code)
	}
	if _, stops := h.runner.calls(); len(stops) != 1 || stops[0] != 8*time.Second {
		t.Fatalf("应以 8 秒的等待时间停一次 Agent: %v", stops)
	}
}

func TestExecPingExtendsLease(t *testing.T) {
	h := newExecHarness(t, nil)
	h.startAgent()
	h.clk.Advance(100 * time.Second)
	h.expect("status")
	h.send(`{"cmd":"ping"}`)
	h.expect("pong")
	// 100 秒时续了租：到 219 秒仍然活着，220 秒到期
	h.clk.Advance(119 * time.Second)
	h.expect("status")
	h.quiet()
	h.clk.Advance(time.Second)
	_, bye := h.untilBye()
	if bye.Reason != execReasonLease {
		t.Fatalf("bye 不符: %+v", bye)
	}
}

func TestExecAnyCommandRefreshesTheLeaseButOnlyAfterStart(t *testing.T) {
	h := newExecHarness(t, nil)
	h.expect("hello")
	// 启动之前 ping 不影响「等 start」的期限
	h.clk.Advance(10 * time.Second)
	h.send(`{"cmd":"ping"}`)
	h.expect("pong")
	h.clk.Advance(10 * time.Second)
	if bye := h.expect("bye"); bye.Reason != execReasonStartTimeout {
		t.Fatalf("启动前的 ping 不该延长等 start 的期限: %+v", bye)
	}
}

func TestExecEOFStopsAgentAndFlushesLastWords(t *testing.T) {
	h := newExecHarness(t, nil)
	h.startAgent()
	h.runner.logf("last words")
	_ = h.in.Close()
	before, bye := h.untilBye()
	var sawLog bool
	for _, ev := range before {
		if ev.Ev == "log" && len(ev.Lines) == 1 && ev.Lines[0] == "last words" {
			sawLog = true
		}
	}
	if !sawLog {
		t.Fatalf("停止前应把没发出去的日志发完: %+v", before)
	}
	if bye.Reason != execReasonEOF || bye.Code == nil || *bye.Code != ExecExitStopped || bye.Status == nil || bye.Status.State != StateStopped {
		t.Fatalf("bye 不符: %+v", bye)
	}
	if h.wait() != ExecExitStopped {
		t.Fatal("EOF 是正常停止，退出码应为 0")
	}
	if _, stops := h.runner.calls(); len(stops) != 1 {
		t.Fatalf("应停一次 Agent: %v", stops)
	}
}

func TestExecEOFBeforeStartIsACleanExit(t *testing.T) {
	h := newExecHarness(t, nil)
	h.expect("hello")
	_ = h.in.Close()
	if bye := h.expect("bye"); bye.Reason != execReasonEOF || bye.Code == nil || *bye.Code != 0 || bye.Status != nil {
		t.Fatalf("bye 不符: %+v", bye)
	}
	if h.wait() != 0 {
		t.Fatal("退出码应为 0")
	}
	if starts, stops := h.runner.calls(); len(starts) != 0 || len(stops) != 0 {
		t.Fatalf("没起过就不该停: %v %v", starts, stops)
	}
}

// ---------- stop / 信号 / 管道断了 ----------

func TestExecStopCommand(t *testing.T) {
	h := newExecHarness(t, nil)
	h.startAgent()
	h.send(`{"cmd":"stop"}`)
	_, bye := h.untilBye()
	if bye.Reason != execReasonStop || bye.Code == nil || *bye.Code != 0 || bye.Status == nil || bye.Status.Exit != "已停止" {
		t.Fatalf("bye 不符: %+v", bye)
	}
	if h.wait() != 0 {
		t.Fatal("stop 的退出码应为 0")
	}
}

func TestExecContextCancelIsASignalStop(t *testing.T) {
	h := newExecHarness(t, nil)
	h.startAgent()
	h.cancel()
	_, bye := h.untilBye()
	if bye.Reason != execReasonSignal || bye.Code == nil || *bye.Code != 0 {
		t.Fatalf("bye 不符: %+v", bye)
	}
	if h.wait() != 0 {
		t.Fatal("信号停止的退出码应为 0")
	}
	if _, stops := h.runner.calls(); len(stops) != 1 {
		t.Fatalf("应停一次 Agent: %v", stops)
	}
}

func TestExecStopTimeoutIsReportedButExitContinues(t *testing.T) {
	h := newExecHarness(t, nil)
	h.runner.stopErr = errors.New("停止超时（8s）：Agent 还在收尾")
	h.startAgent()
	h.send(`{"cmd":"stop"}`)
	before, bye := h.untilBye()
	var warned bool
	for _, ev := range before {
		if ev.Ev == "warn" && strings.Contains(ev.Msg, "停止超时") {
			warned = true
		}
	}
	if !warned || bye.Reason != execReasonStop {
		t.Fatalf("停止超时要告诉 App，退出照常: warn=%v bye=%+v", warned, bye)
	}
}

func TestExecBrokenStdoutStopsAgent(t *testing.T) {
	h := newExecHarness(t, func(_ *ExecOptions, s *eventSink) { s.failAfter = 2 }) // hello、started 写得出去，之后管道断了
	h.expect("hello")
	h.send(testStartCmd)
	h.expect("started")
	if code := h.wait(); code != ExecExitStopped {
		t.Fatalf("标准输出断了按正常停止退出，实际 %d", code)
	}
	if starts, stops := h.runner.calls(); len(starts) != 1 || len(stops) != 1 {
		t.Fatalf("App 没了就必须把 Agent 停掉: starts=%d stops=%d", len(starts), len(stops))
	}
}

// ---------- start 失败与协议容错 ----------

func TestExecFirstStartFailureIsFatal(t *testing.T) {
	cases := []struct {
		name, line, want string
		runnerErr        error
	}{
		{"没有 config", `{"cmd":"start"}`, "start 缺少 config", nil},
		{"配置里有未知键", `{"cmd":"start","config":{"server":"https://h","data_dir":"/d","bogus":1}}`, "bogus", nil},
		{"配置不是对象", `{"cmd":"start","config":[1]}`, "配置不是合法的 JSON", nil},
		{"权限提供者不一致", `{"cmd":"start","config":{"server":"https://h","data_dir":"/d","provider":"shizuku"}}`, "不一致", nil},
		{"Runner 拒绝", testStartCmd, "boom", errors.New("boom")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newExecHarness(t, nil)
			h.runner.startErr = c.runnerErr
			h.expect("hello")
			h.send(c.line)
			ev := h.expect("error")
			if !strings.Contains(ev.Msg, c.want) {
				t.Fatalf("错误说明应含 %q: %q", c.want, ev.Msg)
			}
			bye := h.expect("bye")
			if bye.Reason != execReasonStartFailed || bye.Code == nil || *bye.Code != ExecExitFailed || bye.Status != nil {
				t.Fatalf("bye 不符: %+v", bye)
			}
			if h.wait() != ExecExitFailed {
				t.Fatal("退出码应为 3")
			}
			if _, stops := h.runner.calls(); len(stops) != 0 {
				t.Fatalf("没起来就不该停: %v", stops)
			}
		})
	}
}

func TestExecExplicitMatchingProviderIsAccepted(t *testing.T) {
	h := newExecHarness(t, func(o *ExecOptions, _ *eventSink) { o.Provider = "shizuku" })
	if hello := h.expect("hello"); hello.Provider != "shizuku" {
		t.Fatalf("hello: %+v", hello)
	}
	h.send(`{"cmd":"start","config":{"server":"https://h","data_dir":"/d","provider":"shizuku"}}`)
	h.expect("started")
}

func TestExecSecondStartWhileRunningIsReportedAndKeepsRunning(t *testing.T) {
	h := newExecHarness(t, nil)
	h.startAgent()
	h.send(testStartCmd)
	if ev := h.expect("error"); !strings.Contains(ev.Msg, "已在运行") {
		t.Fatalf("重复 start 应说明已在运行: %+v", ev)
	}
	h.send(`{"cmd":"ping"}`)
	h.expect("pong")
	h.quiet()
}

func TestExecGarbageIsWarnedAndIgnored(t *testing.T) {
	h := newExecHarness(t, nil)
	h.startAgent()
	for _, c := range []struct{ line, want string }{
		{`这不是 JSON`, "无法理解"},
		{`{"cmd":"dance"}`, "不认识的命令"},
		{`{"cmd":"ping","extra":1}`, "无法理解"}, // 未知键被拒绝，也就不算一次 ping
		{`[1,2]`, "无法理解"},
	} {
		h.send(c.line)
		if ev := h.expect("warn"); !strings.Contains(ev.Msg, c.want) {
			t.Fatalf("%q 的 warn 应含 %q: %+v", c.line, c.want, ev)
		}
	}
	h.send("")
	h.send("   ")
	h.send(`{"cmd":"ping"}`)
	h.expect("pong") // 空行被忽略，进程还在正常应答
}

func TestExecOversizedLineIsFatalProtocolError(t *testing.T) {
	h := newExecHarness(t, nil)
	h.expect("hello")
	go func() { // 读方在超限处停下，这个写会一直阻塞到测试清理时关管道
		_, _ = io.WriteString(h.in, `{"cmd":"`+strings.Repeat("a", execMaxLine+10))
	}()
	ev := h.expect("error")
	if !strings.Contains(ev.Msg, "超过") {
		t.Fatalf("错误说明: %+v", ev)
	}
	bye := h.expect("bye")
	if bye.Reason != execReasonProtocol || bye.Code == nil || *bye.Code != ExecExitFailed {
		t.Fatalf("bye 不符: %+v", bye)
	}
	if h.wait() != ExecExitFailed {
		t.Fatal("退出码应为 3")
	}
}

// ---------- 与真 Runner 联调 ----------

func TestExecWithRealRunner(t *testing.T) {
	body := func(ctx context.Context, args []string, env cli.Env) int {
		// 先写日志、再报「已上线」：测试看到 online 时，这一行一定已经在日志环里
		fmt.Fprintln(env.Stdout, "agent 已连上")
		env.OnAgentEvent(agent.Event{State: agent.StateOnline})
		<-ctx.Done()
		return 0
	}
	f := &fakeRun{body: body}
	r, rec := newTestRunner(t, f)
	dataDir := filepath.Join(t.TempDir(), "agent")
	cfgJSON, err := json.Marshal(Config{Server: "https://hub.example.com", DataDir: dataDir, DenyModelExec: true})
	if err != nil {
		t.Fatal(err)
	}

	h := newExecHarness(t, func(o *ExecOptions, _ *eventSink) { o.Runner = r })
	h.expect("hello")
	h.send(`{"cmd":"start","config":` + string(cfgJSON) + `}`)
	h.expect("started")

	// started 之后立刻那一轮 flush 里能看到多少取决于假 Agent 跑得多快：不假定顺序，只要求最终两样都看到
	waitState(t, r, string(agent.StateOnline))
	h.clk.Advance(time.Second)
	var sawLog, sawOnline bool
	for !(sawLog && sawOnline) {
		ev := h.next()
		switch ev.Ev {
		case "log":
			for _, l := range ev.Lines {
				if l == "agent 已连上" {
					sawLog = true
				}
			}
		case "status":
			if ev.Status != nil && ev.Status.State == string(agent.StateOnline) {
				sawOnline = true
			}
		default:
			t.Fatalf("意外的事件: %+v", ev)
		}
	}
	if rec.kv[agent.EnvProvider] != "su" {
		t.Fatalf("特权宿主应让 Agent 以 su 身份握手: %q", rec.kv[agent.EnvProvider])
	}
	args := f.calls[0]
	if !containsPair(args, "--data-dir", dataDir) || !containsPair(args, "--holder", "embedded") {
		t.Fatalf("交给 cli 的命令行不符: %v", args)
	}

	h.send(`{"cmd":"stop"}`)
	_, bye := h.untilBye()
	if bye.Reason != execReasonStop || bye.Status == nil || bye.Status.State != StateStopped || bye.Status.Exit != "已停止" {
		t.Fatalf("bye 不符: %+v", bye)
	}
	if h.wait() != 0 {
		t.Fatal("退出码应为 0")
	}
}

func TestRunnerLogsSinceFollowsEachStartsFreshRing(t *testing.T) {
	var runs atomic.Int32
	f := &fakeRun{body: func(ctx context.Context, args []string, env cli.Env) int {
		n := runs.Add(1)
		fmt.Fprintf(env.Stdout, "run-%d-first\nrun-%d-second\n", n, n)
		<-ctx.Done()
		return 0
	}}
	r, _ := newTestRunner(t, f)
	cfg := testConfig(t)
	if err := r.Start(cfg); err != nil {
		t.Fatal(err)
	}
	var lines []string
	var next uint64
	deadline := time.Now().Add(5 * time.Second)
	for len(lines) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("等日志超时: %v", lines)
		}
		var got []string
		got, next, _ = r.LogsSince(next)
		lines = append(lines, got...)
		time.Sleep(2 * time.Millisecond)
	}
	if next != 2 || lines[0] != "run-1-first" {
		t.Fatalf("第一次运行的日志: %v next=%d", lines, next)
	}
	if err := r.Stop(3 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(cfg); err != nil {
		t.Fatal(err)
	}
	// 重新启动换了新的日志环：从 0 重数，才能拿到新一轮的日志；拿旧序号只会错过它们
	for {
		if time.Now().After(deadline) {
			t.Fatal("等第二次运行的日志超时")
		}
		if got, n, _ := r.LogsSince(0); len(got) == 2 {
			if n != 2 || got[0] != "run-2-first" {
				t.Fatalf("第二次运行的日志: %v next=%d", got, n)
			}
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	_ = r.Stop(3 * time.Second)
}

// ---------- 与 Kotlin 外壳共用的契约样例 ----------

// testdata/exec_event_*.json 是进程 → App 的协议行：本测试保证样例就是驱动真实写出的内容（UPDATE_GOLDEN=1 重新生成），
// Kotlin 的解析测试读同一批文件。testdata/exec_cmd_*.json 是 App → 进程的命令行：Kotlin 的测试保证它生成的内容与样例一致，
// 本测试保证驱动接受它们（严格解码，未知键会被拒绝）。
var execEventCases = []struct {
	name string
	ev   ExecEvent
}{
	{"hello", ExecEvent{Ev: "hello", Proto: ExecProto, Version: "v2.2.0-dev-20261204-demo", Rev: "9cbd7ba1483a", Provider: "su", Uid: intp(0), Pid: 4242}},
	{"started", ExecEvent{Ev: "started"}},
	{"status_online", ExecEvent{Ev: "status", Status: &Status{State: "online", Machine: demoMachine, Since: 1700000003000}}},
	{"log", ExecEvent{Ev: "log", Lines: []string{"agent 已连上", "服务端关闭连接 <code=1008> & \"quote\" \\ 😀"}, Next: 42, Dropped: 3}},
	{"pong", ExecEvent{Ev: "pong"}},
	{"warn", ExecEvent{Ev: "warn", Msg: "不认识的命令 \"dance\"（已忽略）"}},
	{"error", ExecEvent{Ev: "error", Msg: "配置不是合法的 JSON: json: unknown field \"bogus\""}},
	{"bye_stop", ExecEvent{Ev: "bye", Reason: execReasonStop, Code: intp(0), Status: &Status{State: StateStopped, Detail: "已停止", Exit: "已停止", Machine: demoMachine, Since: 1700000009000}}},
	{"bye_start_failed", ExecEvent{Ev: "bye", Reason: execReasonStartFailed, Code: intp(ExecExitFailed)}},
}

func encodeLikeTheDriver(t *testing.T, ev ExecEvent) string {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	l := &execLoop{enc: enc}
	l.emit(ev)
	if l.gone {
		t.Fatal("写事件失败")
	}
	return buf.String()
}

func TestExecEventGolden(t *testing.T) {
	update := os.Getenv("UPDATE_GOLDEN") == "1"
	for _, c := range execEventCases {
		t.Run(c.name, func(t *testing.T) {
			got := encodeLikeTheDriver(t, c.ev)
			file := "exec_event_" + c.name + ".json"
			if update {
				if err := os.WriteFile(filepath.Join("testdata", file), []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			if want := readGolden(t, file); got != want {
				t.Fatalf("驱动写出的协议行与样例 %s 不一致：\n  驱动：%q\n  样例：%q\n（改了协议字段就要同时更新样例与 Kotlin 的解析，UPDATE_GOLDEN=1 重新生成）", file, got, want)
			}
		})
	}
}

func TestExecEventGoldenFilesAreExactlyTheCases(t *testing.T) {
	want := map[string]bool{}
	for _, c := range execEventCases {
		want["exec_event_"+c.name+".json"] = true
	}
	files, err := filepath.Glob(filepath.Join("testdata", "exec_event_*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		if !want[name] {
			t.Errorf("样例 %s 没有对应的用例：Kotlin 会遍历到它，却没有 Go 侧保证它是真实输出", name)
		}
		delete(want, name)
	}
	for name := range want {
		t.Errorf("缺少样例文件 %s", name)
	}
}

func TestExecCommandFixturesAreAccepted(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "exec_cmd_*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("没有找到命令样例: %v %v", files, err)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Count(bytes.TrimRight(raw, "\n"), []byte("\n")) != 0 {
				t.Fatal("命令样例必须是单独的一行")
			}
			in := make(chan execInput, 4)
			done := make(chan struct{})
			defer close(done)
			go readCommands(bytes.NewReader(raw), in, done)
			it := <-in
			if it.warn != "" || it.fatal != "" || it.eof || it.cmd.Cmd == "" {
				t.Fatalf("驱动不接受样例 %s: %+v", filepath.Base(f), it)
			}
			if it.cmd.Cmd == "start" {
				if runtime.GOOS == "windows" {
					t.Skip("样例里的数据目录是 Android 的 POSIX 绝对路径，Windows 的 filepath.IsAbs 不认；这个库只在 Android 上用")
				}
				l := &execLoop{o: ExecOptions{Provider: "su"}}
				cfg, err := l.decodeConfig(it.cmd.Config)
				if err != nil {
					t.Fatalf("start 的配置不被接受: %v", err)
				}
				if _, err := cfg.normalize(); err != nil {
					t.Fatalf("start 的配置通不过校验: %v", err)
				}
				if cfg.Provider != "su" || !cfg.DenyModelExec {
					t.Fatalf("样例里的特权宿主应是 su 且默认拒绝模型执行: %+v", cfg)
				}
			}
		})
	}
}
