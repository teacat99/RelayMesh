package guiwake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

func TestParseDebugPort(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"没有", []string{"cursor", "--type=renderer"}, 0},
		{"主进程", []string{"/usr/share/cursor/cursor", "--remote-debugging-port=9222", "--no-sandbox"}, 9222},
		{"端口不是数字", []string{"--remote-debugging-port=abc"}, 0},
		{"端口为零", []string{"--remote-debugging-port=0"}, 0},
		{"端口越界", []string{"--remote-debugging-port=70000"}, 0},
		{"空值", []string{"--remote-debugging-port="}, 0},
		{"空格分隔不认", []string{"--remote-debugging-port", "9222"}, 0},
		{"前缀不对", []string{"x--remote-debugging-port=9222"}, 0},
		{"取第一个合法的", []string{"--remote-debugging-port=bad", "--remote-debugging-port=9333"}, 9333},
	}
	for _, c := range cases {
		if got := parseDebugPort(c.args); got != c.want {
			t.Errorf("%s：parseDebugPort(%q) = %d，期望 %d", c.name, c.args, got, c.want)
		}
	}
}

func TestPortFromCommandLine(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
		want int
	}{
		{"没有", `"C:\Program Files\cursor\Cursor.exe" --type=gpu-process`, 0},
		{"带引号的程序路径", `"C:\Users\me\AppData\Local\Programs\cursor\Cursor.exe" --remote-debugging-port=9222`, 9222},
		{"开关在引号里", `Cursor.exe "--remote-debugging-port=9222" --foo`, 9222},
		{"后面还有参数", `/Applications/Cursor.app/Contents/MacOS/Cursor --remote-debugging-port=9333 --user-data-dir=/tmp/x`, 9333},
		{"在词中间不认", `Cursor.exe --foo--remote-debugging-port=9222`, 0},
		{"路径里带开关文字不认", `C:\x\--remote-debugging-port=1\a.exe`, 0},
		{"值不合法再往后找", `Cursor.exe --remote-debugging-port=x --remote-debugging-port=9444`, 9444},
		{"值为零", `Cursor.exe --remote-debugging-port=0`, 0},
		{"值越界", `Cursor.exe --remote-debugging-port=99999`, 0},
		{"空命令行", ``, 0},
	}
	for _, c := range cases {
		if got := portFromCommandLine(c.cmd); got != c.want {
			t.Errorf("%s：portFromCommandLine(%q) = %d，期望 %d", c.name, c.cmd, got, c.want)
		}
	}
}

var t0 = time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

func TestPickTree(t *testing.T) {
	const port = 9222
	all := []RawProc{
		{PID: 1, PPID: 0},
		{PID: 100, PPID: 1, DebugPort: port, Start: t0.Add(-10 * time.Minute)},
		{PID: 101, PPID: 100, Start: t0.Add(-9 * time.Minute)},
		{PID: 102, PPID: 101, Start: t0.Add(-8 * time.Minute)},
		{PID: 103, PPID: 100, DebugPort: port, Start: t0.Add(-9 * time.Minute)}, // 子进程也带着同一个端口：它不是主进程
		{PID: 200, PPID: 1},
		{PID: 201, PPID: 200, DebugPort: 9333}, // 别的端口
	}
	tree, st := pickTree(all, port)
	if st != termproto.GuiProcRunning {
		t.Fatalf("状态 = %s，期望 running", st)
	}
	var ids []int
	for _, p := range tree {
		ids = append(ids, p.PID)
	}
	want := map[int]bool{100: true, 101: true, 102: true, 103: true}
	if tree[0].PID != 100 || len(ids) != len(want) {
		t.Fatalf("进程树 = %v，期望以 100 开头、共 4 个", ids)
	}
	for _, id := range ids {
		if !want[id] {
			t.Errorf("进程 %d 不该在树里", id)
		}
	}

	// 没有任何进程带着这个端口
	if _, st := pickTree(all, 9999); st != termproto.GuiProcNotFound {
		t.Errorf("端口没人用：状态 = %s，期望 not_found", st)
	}
	// 端口为 0 永远找不到（进程的 DebugPort 默认就是 0，不能被当成匹配）
	if _, st := pickTree(all, 0); st != termproto.GuiProcNotFound {
		t.Errorf("端口 0：状态 = %s，期望 not_found", st)
	}
	// 两个互不相干的主进程：不挑一个
	two := append(append([]RawProc(nil), all...), RawProc{PID: 300, PPID: 1, DebugPort: port})
	if _, st := pickTree(two, port); st != termproto.GuiProcAmbiguous {
		t.Errorf("两个主进程：状态 = %s，期望 ambiguous", st)
	}
}

// Chromium 系在 Linux 上：zygote 自己不带开关，它 fork 出来的渲染进程却带着（真实的无头 Chrome 上量到的形状）。
// 渲染进程不是主进程，不能因此判成「有多个主进程」。
func TestPickTreeFlaggedDescendantBehindUnflaggedParent(t *testing.T) {
	const port = 9222
	all := []RawProc{
		{PID: 100, PPID: 1, DebugPort: port, Start: t0.Add(-10 * time.Minute)},
		{PID: 101, PPID: 100, Start: t0.Add(-9 * time.Minute)},                  // zygote：不带开关
		{PID: 102, PPID: 101, DebugPort: port, Start: t0.Add(-8 * time.Minute)}, // 渲染进程：带着开关，父进程不带
		{PID: 103, PPID: 102, Start: t0.Add(-7 * time.Minute)},
		{PID: 104, PPID: 101, DebugPort: port}, // 启动时间读不到：照样认它是子孙
	}
	tree, st := pickTree(all, port)
	if st != termproto.GuiProcRunning {
		t.Fatalf("状态 = %s，期望 running（渲染进程不是第二个主进程）", st)
	}
	got := map[int]bool{}
	for _, p := range tree {
		got[p.PID] = true
	}
	if tree[0].PID != 100 || len(got) != 5 {
		t.Errorf("进程树 = %v，期望以 100 开头、共 5 个", got)
	}
}

// 祖先链上的父进程号被复用（「父进程」比子进程启动得更晚）：不把它当祖先，孤儿自己算一个主进程——两个互不相干的主进程，不挑一个。
func TestPickTreeAncestorWalkStopsAtReusedPID(t *testing.T) {
	const port = 9222
	all := []RawProc{
		{PID: 100, PPID: 1, DebugPort: port, Start: t0.Add(-5 * time.Minute)},
		{PID: 150, PPID: 100, DebugPort: port, Start: t0.Add(-2 * time.Hour)}, // 比 100 早得多：100 是后来复用了这个号的新进程
	}
	if _, st := pickTree(all, port); st != termproto.GuiProcAmbiguous {
		t.Errorf("状态 = %s，期望 ambiguous", st)
	}
}

// 父进程号绕成环（进程号复用的极端情形）：不死循环，也不把进程当成自己的祖先。
func TestPickTreeAncestorCycleTerminates(t *testing.T) {
	const port = 9222
	all := []RawProc{
		{PID: 10, PPID: 11},
		{PID: 11, PPID: 12},
		{PID: 12, PPID: 10, DebugPort: port},
	}
	done := make(chan string, 1)
	go func() {
		_, st := pickTree(all, port)
		done <- st
	}()
	select {
	case st := <-done:
		if st != termproto.GuiProcRunning {
			t.Errorf("状态 = %s，期望 running（环里唯一带开关的进程就是主进程）", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pickTree 在环形的父进程号上没有返回")
	}
}

func TestPickTreeIgnoresReusedPIDOrphans(t *testing.T) {
	const port = 9222
	// 进程 150 的「父进程号」是 100，但它比 100 启动得更早：Windows 不更新父进程号，100 是后来复用了这个号的新进程，150 是孤儿。
	all := []RawProc{
		{PID: 100, PPID: 1, DebugPort: port, Start: t0.Add(-5 * time.Minute)},
		{PID: 150, PPID: 100, Start: t0.Add(-2 * time.Hour)},
		{PID: 151, PPID: 100, Start: t0.Add(-4 * time.Minute)},
		{PID: 152, PPID: 100}, // 启动时间读不到：照常算进树（宁可多算一个，不因为读不到就丢）
	}
	tree, st := pickTree(all, port)
	if st != termproto.GuiProcRunning {
		t.Fatalf("状态 = %s", st)
	}
	got := map[int]bool{}
	for _, p := range tree {
		got[p.PID] = true
	}
	if got[150] || !got[151] || !got[152] || !got[100] {
		t.Errorf("进程树 = %v，期望含 100 / 151 / 152、不含孤儿 150", got)
	}
}

func TestCPUBetween(t *testing.T) {
	a, b, c := procKey{pid: 1, start: 10}, procKey{pid: 2, start: 20}, procKey{pid: 3, start: t0.Add(30 * time.Second).UnixNano()}
	prev := procSample{at: t0, cpu: map[procKey]time.Duration{a: 10 * time.Second, b: 5 * time.Second}}
	cur := procSample{at: t0.Add(60 * time.Second), cpu: map[procKey]time.Duration{
		a:                         16 * time.Second, // +6
		b:                         5 * time.Second,  // +0
		c:                         3 * time.Second,  // 新进程，启动于区间内：整段都算
		procKey{pid: 4, start: 5}: 90 * time.Second, // 新进入进树的老进程（启动早于上次采样）：不算
		procKey{pid: 5}:           40 * time.Second, // 启动时间读不到：不算
	}}
	cpu, wall := cpuBetween(prev, cur)
	if wall != 60*time.Second || cpu != 9*time.Second {
		t.Errorf("cpu=%v wall=%v，期望 9s / 60s", cpu, wall)
	}
	// 累计值倒退（进程号复用没被钥匙区分开的极端情形）：不产生负数
	back := procSample{at: t0.Add(120 * time.Second), cpu: map[procKey]time.Duration{a: time.Second}}
	if cpu, _ := cpuBetween(cur, back); cpu < 0 {
		t.Errorf("倒退时 cpu = %v，不该为负", cpu)
	}
	// 时间没往前走：不给任何数
	if cpu, wall := cpuBetween(cur, cur); cpu != 0 || wall != 0 {
		t.Errorf("同一时刻 cpu=%v wall=%v，期望都是 0", cpu, wall)
	}
}

// ---- 假进程来源与假时钟 ----

type procStep struct {
	procs []RawProc
	err   error
}

// scriptedProcs 按顺序给出预设的进程表；用完了就一直重复最后一份。
type scriptedProcs struct {
	mu    sync.Mutex
	steps []procStep
	calls int
}

func (s *scriptedProcs) List(context.Context) ([]RawProc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.calls
	if i >= len(s.steps) {
		i = len(s.steps) - 1
	}
	s.calls++
	st := s.steps[i]
	return append([]RawProc(nil), st.procs...), st.err
}

func (s *scriptedProcs) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

const mb = 1 << 20

// cursorTree 造一份 Cursor 进程表：主进程 100（带端口）、子进程 101 / 102，外加一个无关进程 200。
func cursorTree(port int, rootStart time.Time, cpu100, cpu101, cpu102 time.Duration, extra ...RawProc) []RawProc {
	all := []RawProc{
		{PID: 1, PPID: 0},
		{PID: 100, PPID: 1, DebugPort: port, Start: rootStart, CPU: cpu100, RSS: 100 * mb},
		{PID: 101, PPID: 100, Start: rootStart.Add(time.Minute), CPU: cpu101, RSS: 50 * mb},
		{PID: 102, PPID: 101, Start: rootStart.Add(2 * time.Minute), CPU: cpu102, RSS: 25 * mb},
		{PID: 200, PPID: 1, CPU: time.Hour, RSS: 999 * mb},
	}
	return append(all, extra...)
}

func near(a, b float64) bool { d := a - b; return d > -0.001 && d < 0.001 }

func TestProcSamplerLifecycle(t *testing.T) {
	const port = 9222
	clk := &fakeClock{t: t0}
	rootStart := t0.Add(-10 * time.Minute)
	src := &scriptedProcs{steps: []procStep{
		{procs: cursorTree(port, rootStart, 10*time.Second, 5*time.Second, time.Second)},
		{procs: cursorTree(port, rootStart, 16*time.Second, 8*time.Second, time.Second)},
		// 第三次：多了一个在区间内启动的新子进程 103，累计 CPU 3 秒
		{procs: cursorTree(port, rootStart, 16*time.Second, 8*time.Second, time.Second,
			RawProc{PID: 103, PPID: 100, Start: t0.Add(100 * time.Second), CPU: 3 * time.Second, RSS: 10 * mb})},
	}}
	s := newProcSampler(src, clk.now, time.Minute, 20*time.Minute)
	ctx := context.Background()

	s.sample(ctx, port)
	got := s.summary(ctx, port)
	if got.State != termproto.GuiProcWarming || got.Procs != 3 || got.RSSMB != 175 || got.Samples != 1 {
		t.Fatalf("第一次采样后 = %+v，期望 warming / 3 个进程 / 175 MB / 1 份采样", got)
	}
	if src.Calls() != 1 {
		t.Fatalf("summary 在数据新鲜时不该再读进程表：读了 %d 次", src.Calls())
	}

	clk.advance(60 * time.Second)
	s.sample(ctx, port)
	got = s.summary(ctx, port)
	if got.State != termproto.GuiProcRunning || !near(got.CPUNow, 15) || !near(got.CPUAvg, 15) || got.Samples != 2 || got.WindowSec != 60 {
		t.Fatalf("第二次采样后 = %+v，期望 running / now=15%% / avg=15%% / 2 份 / 窗口 60 秒", got)
	}
	if got.UptimeSec != int64((10*time.Minute+time.Minute)/time.Second) {
		t.Errorf("运行时长 = %d 秒，期望 660", got.UptimeSec)
	}

	clk.advance(60 * time.Second)
	s.sample(ctx, port)
	got = s.summary(ctx, port)
	// 这一段只有新进程 103 的 3 秒：3/60 = 5%；两段合计 12 秒 / 120 秒 = 10%
	if got.State != termproto.GuiProcRunning || !near(got.CPUNow, 5) || !near(got.CPUAvg, 10) || got.Procs != 4 || got.WindowSec != 120 || got.Samples != 3 {
		t.Fatalf("第三次采样后 = %+v，期望 now=5%% / avg=10%% / 4 个进程 / 窗口 120 秒 / 3 份", got)
	}
	if got.RSSMB != 185 {
		t.Errorf("内存 = %d MB，期望 185", got.RSSMB)
	}
}

func TestProcSamplerSurvivesStartTimeJitter(t *testing.T) {
	// 同一个进程两次读到的启动时刻差一秒（校时、ps 的 etime 只到秒）：不能把它当成两个进程，否则 CPU 增量全丢。
	const port = 9222
	clk := &fakeClock{t: t0}
	base := t0.Add(-10 * time.Minute)
	src := &scriptedProcs{steps: []procStep{
		{procs: cursorTree(port, base, 10*time.Second, 5*time.Second, time.Second)},
		{procs: cursorTree(port, base.Add(time.Second), 16*time.Second, 8*time.Second, time.Second)},
		{procs: cursorTree(port, base.Add(-time.Second), 22*time.Second, 11*time.Second, time.Second)},
	}}
	s := newProcSampler(src, clk.now, time.Minute, 20*time.Minute)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		s.sample(ctx, port)
		clk.advance(60 * time.Second)
	}
	clk.advance(-60 * time.Second) // 回到最后一次采样的时刻，让 summary 不再补采
	got := s.summary(ctx, port)
	if got.State != termproto.GuiProcRunning || !near(got.CPUAvg, 15) {
		t.Fatalf("启动时刻抖动一秒后 = %+v，期望 running 且 avg=15%%（每段 +9 秒）", got)
	}
}

func TestProcSamplerDetectsRestart(t *testing.T) {
	const port = 9222
	clk := &fakeClock{t: t0}
	src := &scriptedProcs{steps: []procStep{
		{procs: cursorTree(port, t0.Add(-10*time.Minute), 100*time.Second, 50*time.Second, 10*time.Second)},
		{procs: cursorTree(port, t0.Add(-10*time.Minute), 106*time.Second, 53*time.Second, 10*time.Second)},
		// Cursor 重启了：主进程号不变（被复用）但启动时刻是新的，累计 CPU 从头算
		{procs: cursorTree(port, t0.Add(90*time.Second), 2*time.Second, time.Second, 0)},
	}}
	s := newProcSampler(src, clk.now, time.Minute, 20*time.Minute)
	ctx := context.Background()
	s.sample(ctx, port)
	clk.advance(60 * time.Second)
	s.sample(ctx, port)
	clk.advance(60 * time.Second)
	s.sample(ctx, port)
	got := s.summary(ctx, port)
	if got.State != termproto.GuiProcWarming || got.Samples != 1 {
		t.Fatalf("重启之后 = %+v，期望回到 warming（只有 1 份新的采样，旧的作废）", got)
	}
	if got.UptimeSec != 30 {
		t.Errorf("重启之后的运行时长 = %d 秒，期望 30（从新的启动时刻算）", got.UptimeSec)
	}
}

func TestProcSamplerStates(t *testing.T) {
	const port = 9222
	clk := &fakeClock{t: t0}
	ctx := context.Background()

	// 没有进程带着端口
	s := newProcSampler(&scriptedProcs{steps: []procStep{{procs: []RawProc{{PID: 1}, {PID: 2, PPID: 1}}}}}, clk.now, time.Minute, time.Hour)
	got := s.summary(ctx, port)
	if got.State != termproto.GuiProcNotFound || !strings.Contains(got.Note, "9222") || got.Procs != 0 {
		t.Errorf("not_found：%+v", got)
	}

	// 两个互不相干的主进程
	s = newProcSampler(&scriptedProcs{steps: []procStep{{procs: []RawProc{
		{PID: 10, DebugPort: port}, {PID: 11, DebugPort: port}, {PID: 12, PPID: 10},
	}}}}, clk.now, time.Minute, time.Hour)
	got = s.summary(ctx, port)
	if got.State != termproto.GuiProcAmbiguous || !strings.Contains(got.Note, "2") {
		t.Errorf("ambiguous：%+v", got)
	}

	// 平台读不了（包了一层错误也要认出来）
	s = newProcSampler(&scriptedProcs{steps: []procStep{{err: fmt.Errorf("读取失败：%w", ErrProcUnsupported)}}}, clk.now, time.Minute, time.Hour)
	if got = s.summary(ctx, port); got.State != termproto.GuiProcUnsupported {
		t.Errorf("unsupported：%+v", got)
	}

	// 读取出错
	s = newProcSampler(&scriptedProcs{steps: []procStep{{err: errors.New("boom")}}}, clk.now, time.Minute, time.Hour)
	if got = s.summary(ctx, port); got.State != termproto.GuiProcError {
		t.Errorf("error：%+v", got)
	}
	// 出错时备注里不能带底层错误文本（可能含路径或命令行）
	if strings.Contains(got.Note, "boom") {
		t.Errorf("备注里带了底层错误：%q", got.Note)
	}
}

func TestProcSamplerResetsOnPortChangeAndReset(t *testing.T) {
	clk := &fakeClock{t: t0}
	src := &scriptedProcs{steps: []procStep{
		{procs: cursorTree(9222, t0.Add(-time.Hour), 10*time.Second, 0, 0)},
		{procs: cursorTree(9222, t0.Add(-time.Hour), 20*time.Second, 0, 0)},
	}}
	s := newProcSampler(src, clk.now, time.Minute, time.Hour)
	ctx := context.Background()
	s.sample(ctx, 9222)
	clk.advance(time.Minute)
	s.sample(ctx, 9222)
	if got := s.summary(ctx, 9222); got.State != termproto.GuiProcRunning {
		t.Fatalf("前置：%+v", got)
	}
	// 同意文件里换了端口：旧端口的采样作废；新端口上没有进程
	if got := s.summary(ctx, 9333); got.State != termproto.GuiProcNotFound {
		t.Errorf("换端口后 = %+v，期望 not_found", got)
	}
	// reset 之后什么都不留
	s.reset()
	s.mu.Lock()
	left := len(s.samples)
	s.mu.Unlock()
	if left != 0 {
		t.Errorf("reset 之后还剩 %d 份采样", left)
	}
}

func TestProcSamplerWindowTrimsOldSamples(t *testing.T) {
	const port = 9222
	clk := &fakeClock{t: t0}
	steps := make([]procStep, 0, 40)
	for i := 0; i < 40; i++ {
		cpu := time.Duration(10+6*i) * time.Second
		steps = append(steps, procStep{procs: cursorTree(port, t0.Add(-time.Hour), cpu, 0, 0)})
	}
	s := newProcSampler(&scriptedProcs{steps: steps}, clk.now, time.Minute, 10*time.Minute)
	ctx := context.Background()
	for i := 0; i < 40; i++ {
		s.sample(ctx, port)
		clk.advance(time.Minute)
	}
	clk.advance(-time.Minute)
	got := s.summary(ctx, port)
	if got.State != termproto.GuiProcRunning || got.WindowSec > 600 || got.WindowSec < 540 {
		t.Fatalf("窗口 10 分钟：%+v，期望 window_sec 在 540 ～ 600 之间", got)
	}
	if !near(got.CPUAvg, 10) { // 每分钟 +6 秒 CPU = 10%
		t.Errorf("avg = %.2f，期望 10", got.CPUAvg)
	}
	s.mu.Lock()
	kept := len(s.samples)
	s.mu.Unlock()
	if kept > 13 {
		t.Errorf("窗口外的采样没有丢：还留着 %d 份", kept)
	}
}

func TestProcSamplerSummarySamplesWhenStale(t *testing.T) {
	const port = 9222
	clk := &fakeClock{t: t0}
	src := &scriptedProcs{steps: []procStep{{procs: cursorTree(port, t0.Add(-time.Hour), time.Second, 0, 0)}}}
	s := newProcSampler(src, clk.now, time.Minute, time.Hour)
	ctx := context.Background()
	s.summary(ctx, port) // 没有任何采样：先补采
	if src.Calls() != 1 {
		t.Fatalf("第一次 summary 该补采一次，读了 %d 次", src.Calls())
	}
	clk.advance(10 * time.Second) // 小于半个间隔：用现成的
	s.summary(ctx, port)
	if src.Calls() != 1 {
		t.Errorf("数据还新鲜却又读了进程表：%d 次", src.Calls())
	}
	clk.advance(40 * time.Second) // 距上次 50 秒，超过半个间隔：补采
	s.summary(ctx, port)
	if src.Calls() != 2 {
		t.Errorf("数据过期该补采：读了 %d 次", src.Calls())
	}
}

func TestProcSamplerDefaults(t *testing.T) {
	s := newProcSampler(&scriptedProcs{steps: []procStep{{}}}, nil, 0, 0)
	if s.interval != defaultProcInterval || s.window != defaultProcWindow || s.now == nil {
		t.Errorf("默认值没生效：%+v", s)
	}
}

func TestFiletimeConversions(t *testing.T) {
	// 2026-11-04 12:00:00 UTC 对应的 FILETIME
	want := t0
	v := want.UnixNano()/100 + windowsEpochToUnix
	high, low := uint32(v>>32), uint32(v&0xffffffff)
	if got := filetimeTime(high, low); !got.Equal(want) {
		t.Errorf("filetimeTime = %v，期望 %v", got, want)
	}
	if !filetimeTime(0, 0).IsZero() {
		t.Error("0 应当是零值（读不到）")
	}
	// 时长：12.5 秒 = 125,000,000 个 100 纳秒
	d := int64(125000000)
	if got := filetimeDuration(uint32(d>>32), uint32(d&0xffffffff)); got != 12500*time.Millisecond {
		t.Errorf("filetimeDuration = %v，期望 12.5s", got)
	}
	// 高位非零的时长（超过 2^32 个 100 纳秒 ≈ 7 分钟）
	big := int64(1) << 33 // 8589934592 × 100ns ≈ 14.3 分钟
	if got := filetimeDuration(uint32(big>>32), uint32(big&0xffffffff)); got != time.Duration(big)*100 {
		t.Errorf("高位时长 = %v", got)
	}
}
