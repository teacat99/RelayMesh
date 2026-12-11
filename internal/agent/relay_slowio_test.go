package agent

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// #426：向 Hub / 会话守护进程写一帧卡了很久时，设备日志里要有一行（限频），否则「请求过了很久才被处理」分不清是网络卡了还是别的。

type slowLogSink struct {
	mu    sync.Mutex
	lines []string
}

func (s *slowLogSink) logf(format string, args ...any) {
	s.mu.Lock()
	s.lines = append(s.lines, fmt.Sprintf(format, args...))
	s.mu.Unlock()
}

func (s *slowLogSink) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.lines...)
}

func TestNoteSlowIOLogsOnlySlowWritesAndIsRateLimited(t *testing.T) {
	var sink slowLogSink
	r := &relay{logf: sink.logf}

	r.noteSlowIO("向 Hub 发送一帧", 5*time.Millisecond, nil)
	if got := sink.all(); len(got) != 0 {
		t.Fatalf("正常速度的写入不该留日志: %q", got)
	}

	r.noteSlowIO("向 Hub 发送一帧", 3*time.Second, nil)
	got := sink.all()
	if len(got) != 1 || !strings.Contains(got[0], "向 Hub 发送一帧用了 3s") {
		t.Fatalf("卡顿的写入应留一行，带上耗时: %q", got)
	}

	// 上行卡住时同时有许多帧在排队：限频，十秒内只留一行。
	for i := 0; i < 20; i++ {
		r.noteSlowIO("向 Hub 发送一帧", 3*time.Second, nil)
	}
	if got := sink.all(); len(got) != 1 {
		t.Fatalf("限频窗口内不应再留日志: %q", got)
	}

	// 窗口过后又能留一行（把「上次」拨到窗口之外）。
	r.slowLogAt.Store(time.Now().Add(-2 * slowIOLogEvery).UnixNano())
	r.noteSlowIO("转发一帧给会话守护进程", 2*time.Second, errors.New("broken pipe"))
	got = sink.all()
	if len(got) != 2 || !strings.Contains(got[1], "转发一帧给会话守护进程用了 2s 才失败") || !strings.Contains(got[1], "broken pipe") {
		t.Fatalf("窗口过后应再留一行，失败时带上错误: %q", got)
	}
}

func TestNoteSlowIOWithoutLoggerIsHarmless(t *testing.T) {
	r := &relay{}
	r.noteSlowIO("向 Hub 发送一帧", time.Minute, errors.New("x")) // 不得 panic
}
