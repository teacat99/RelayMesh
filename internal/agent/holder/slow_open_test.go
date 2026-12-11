package holder

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/ptyhost"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// #426：手机上一次新建会话被拖了约 29 秒，设备日志里却什么都没有。这里验证两件事：
//   - 新建会话慢到门槛（slowOpenLogAfter）以上时，分段耗时进日志；快的新建一行日志都不留；
//   - 一次卡住的新建不会堵住控制连接的读循环（输入、确认、其他会话的帧照常流动）。

// logCollector 收集 Logf 输出（并发安全）。
type logCollector struct {
	mu    sync.Mutex
	lines []string
}

func (c *logCollector) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	c.mu.Lock()
	c.lines = append(c.lines, line)
	c.mu.Unlock()
}

func (c *logCollector) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.lines...)
}

// delaySpawner 在 Spawn 里睡 d，模拟慢设备上创建进程很慢。
type delaySpawner struct {
	inner *ptyhost.FakeSpawner
	d     time.Duration
}

// stageDuration 从「…（准备 shell 0s、启动进程 82ms、建记录 0s）」这样的日志里取出某一段的耗时。
func stageDuration(t *testing.T, line, stage string) time.Duration {
	t.Helper()
	i := strings.Index(line, stage+" ")
	if i < 0 {
		t.Fatalf("日志里没有 %q 这一段: %s", stage, line)
	}
	rest := line[i+len(stage)+1:]
	end := strings.IndexAny(rest, "、）")
	if end < 0 {
		t.Fatalf("无法解析 %q 的耗时: %s", stage, line)
	}
	d, err := time.ParseDuration(rest[:end])
	if err != nil {
		t.Fatalf("无法解析 %q 的耗时 %q: %v", stage, rest[:end], err)
	}
	return d
}

func (s *delaySpawner) Spawn(spec ptyhost.Spec) (ptyhost.Terminal, error) {
	time.Sleep(s.d)
	return s.inner.Spawn(spec)
}

func withSlowOpenThreshold(t *testing.T, d time.Duration) {
	t.Helper()
	prev := slowOpenLogAfter
	slowOpenLogAfter = d
	t.Cleanup(func() { slowOpenLogAfter = prev })
}

func newLoggedManager(t *testing.T, sp ptyhost.Spawner, c *logCollector) *Manager {
	t.Helper()
	mgr := NewManager(ManagerOptions{
		Spawner: sp,
		Shell: func(rows, cols uint16) (ptyhost.Spec, error) {
			return ptyhost.Spec{Path: "/bin/fakeshell", Rows: rows, Cols: cols}, nil
		},
		Logf: c.logf,
	})
	t.Cleanup(func() { mgr.Shutdown(2 * time.Second) })
	return mgr
}

func TestSlowOpenLogsStageTimings(t *testing.T) {
	withSlowOpenThreshold(t, 30*time.Millisecond)
	var c logCollector
	mgr := newLoggedManager(t, &delaySpawner{inner: &ptyhost.FakeSpawner{}, d: 80 * time.Millisecond}, &c)

	if _, err := mgr.Open("slow", 24, 80); err != nil {
		t.Fatalf("Open: %v", err)
	}
	lines := c.snapshot()
	if len(lines) != 1 {
		t.Fatalf("慢的新建应恰好留一行日志: %q", lines)
	}
	if !strings.Contains(lines[0], "新建会话耗时") {
		t.Fatalf("日志应说明是新建会话耗时: %s", lines[0])
	}
	// 慢在启动进程这一段（Spawn 里睡了 80ms），而不是被算进别的段。
	if d := stageDuration(t, lines[0], "启动进程"); d < 80*time.Millisecond {
		t.Fatalf("启动进程一段应不少于 Spawn 里睡的 80ms: %s", lines[0])
	}
	if d := stageDuration(t, lines[0], "准备 shell"); d >= 40*time.Millisecond {
		t.Fatalf("准备 shell 一段不该被算进 Spawn 的耗时: %s", lines[0])
	}
	_ = stageDuration(t, lines[0], "建记录") // 这一段必须存在（没有录制时为 0s）
}

func TestFastOpenLeavesNoLog(t *testing.T) {
	withSlowOpenThreshold(t, time.Hour)
	var c logCollector
	mgr := newLoggedManager(t, &delaySpawner{inner: &ptyhost.FakeSpawner{}, d: 40 * time.Millisecond}, &c)

	if _, err := mgr.Open("fast", 24, 80); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if lines := c.snapshot(); len(lines) != 0 {
		t.Fatalf("没达到门槛的新建不应留任何日志: %q", lines)
	}
}

// blockNthSpawner 让第 blockOn 次 Spawn 停在里面，直到测试放行：用来把一次新建会话卡在「正在启动进程」的位置。
type blockNthSpawner struct {
	inner   *ptyhost.FakeSpawner
	blockOn int
	entered chan struct{}
	release chan struct{}

	mu    sync.Mutex
	calls int
}

func (s *blockNthSpawner) Spawn(spec ptyhost.Spec) (ptyhost.Terminal, error) {
	s.mu.Lock()
	s.calls++
	hit := s.calls == s.blockOn
	s.mu.Unlock()
	if hit {
		close(s.entered)
		<-s.release
	}
	return s.inner.Spawn(spec)
}

func TestStuckOpenDoesNotBlockTheControlConnection(t *testing.T) {
	inner := &ptyhost.FakeSpawner{}
	bs := &blockNthSpawner{inner: inner, blockOn: 2, entered: make(chan struct{}), release: make(chan struct{})}
	h, err := NewHost(HostOptions{
		Manager: ManagerOptions{
			Spawner: bs,
			Shell: func(rows, cols uint16) (ptyhost.Spec, error) {
				return ptyhost.Spec{Path: "/bin/fakeshell", Rows: rows, Cols: cols}, nil
			},
		},
		Version: "1.0-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	h.Start()
	t.Cleanup(func() { h.Close(false) })
	e := &hostEnv{host: h, spawn: inner}
	p := e.dial(t, RoleController)
	p.expect(termproto.TSessions)

	info := p.open("first") // 第 1 次 Spawn：不拦
	p.attach(1, info.SID, 0)
	term := inner.Terminals()[0]

	// 第 2 次新建停在 Spawn 里……
	p.sendJSON(termproto.Open{T: termproto.TOpen, Req: "r2", Name: "second", Rows: 24, Cols: 80})
	select {
	case <-bs.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("第二次新建应走到启动进程这一步")
	}
	// ……期间同一条控制连接上的输入照常到达第一个会话的终端（读循环没有被堵住）。
	p.sendBinary(termproto.EncodeInput(1, []byte("ls\n")))
	eventually(t, "卡住的新建不应堵住读循环：输入照常到达", func() bool { return string(term.Input()) == "ls\n" })

	close(bs.release)
	var m termproto.Opened
	if err := json.Unmarshal(p.expect(termproto.TOpened), &m); err != nil || m.Req != "r2" || m.Session.Name != "second" {
		t.Fatalf("放行后应收到第二个会话的 opened: %+v %v", m, err)
	}
}
