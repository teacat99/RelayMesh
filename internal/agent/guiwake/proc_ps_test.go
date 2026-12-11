package guiwake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParsePsDuration(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"5", 5 * time.Second, true},
		{"00:05", 5 * time.Second, true},
		{"12:34", 12*time.Minute + 34*time.Second, true},
		{"1:02:03", time.Hour + 2*time.Minute + 3*time.Second, true},
		{"0:12.34", 12*time.Second + 340*time.Millisecond, true},
		{"1:02:03.45", time.Hour + 2*time.Minute + 3*time.Second + 450*time.Millisecond, true},
		{"1-02:03:04", 24*time.Hour + 2*time.Hour + 3*time.Minute + 4*time.Second, true},
		{"12-03:04:05", 12*24*time.Hour + 3*time.Hour + 4*time.Minute + 5*time.Second, true},
		{"", 0, false},
		{"abc", 0, false},
		{"1:xx", 0, false},
		{"-5", 0, false},
		{"1-", 0, false},
		{"1:2:3:4", 0, false},
		{"1:-2", 0, false},
	}
	for _, c := range cases {
		got, ok := parsePsDuration(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("parsePsDuration(%q) = %v, %v；期望 %v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

const psFixture = `    1     0 12-03:04:05    0:12.34   8192 /sbin/launchd
  500     1    05:12:30   12:34.56 204800 /Applications/Cursor.app/Contents/MacOS/Cursor --remote-debugging-port=9222 --foo
  501   500       05:11 1:02:03.45  51200 /Applications/Cursor.app/Contents/Frameworks/Cursor Helper (Renderer).app/Contents/MacOS/Cursor Helper (Renderer) --type=renderer
  502   500       05:10    0:00.01   1024
garbage line
12 1 00:05
  PID  PPID ELAPSED TIME RSS COMMAND
  503   500       05:09    0:00.00     x /bin/true
`

func TestParsePsOutput(t *testing.T) {
	procs := parsePsOutput(psFixture, t0)
	byPID := map[int]RawProc{}
	for _, p := range procs {
		byPID[p.PID] = p
	}
	if len(procs) != 4 {
		t.Fatalf("解析出 %d 个进程，期望 4（表头、乱码、被截断与内存列不是数字的行都要跳过）：%+v", len(procs), procs)
	}
	launchd := byPID[1]
	if launchd.PPID != 0 || launchd.RSS != 8192<<10 || launchd.CPU != 12340*time.Millisecond ||
		!launchd.Start.Equal(t0.Add(-(12*24*time.Hour + 3*time.Hour + 4*time.Minute + 5*time.Second))) || launchd.DebugPort != 0 {
		t.Errorf("进程 1 = %+v", launchd)
	}
	root := byPID[500]
	if root.PPID != 1 || root.DebugPort != 9222 || root.RSS != 204800<<10 || root.CPU != 12*time.Minute+34*time.Second+560*time.Millisecond ||
		!root.Start.Equal(t0.Add(-(5*time.Hour + 12*time.Minute + 30*time.Second))) {
		t.Errorf("主进程 = %+v", root)
	}
	helper := byPID[501]
	if helper.PPID != 500 || helper.DebugPort != 0 || helper.RSS != 51200<<10 || helper.CPU != time.Hour+2*time.Minute+3*time.Second+450*time.Millisecond {
		t.Errorf("带括号与空格的命令行 = %+v", helper)
	}
	noCmd := byPID[502]
	if noCmd.PPID != 500 || noCmd.DebugPort != 0 || noCmd.RSS != 1024<<10 {
		t.Errorf("没有命令行的行 = %+v", noCmd)
	}
	if _, ok := byPID[503]; ok {
		t.Error("内存列不是数字的行应当被跳过")
	}
}

func TestPsSourceUsesInjectedRunner(t *testing.T) {
	src := psSource{
		run: func(context.Context) ([]byte, error) { return []byte(psFixture), nil },
		now: func() time.Time { return t0 },
	}
	procs, err := src.List(context.Background())
	if err != nil || len(procs) != 4 {
		t.Fatalf("List = %d 个进程，err=%v", len(procs), err)
	}
	// 命令行只用来取端口：RawProc 里没有任何字段能带出路径与参数
	for _, p := range procs {
		if strings.Contains(strings.ToLower(fmt.Sprintf("%+v", p)), "cursor.app") {
			t.Errorf("RawProc 不该带命令行：%+v", p)
		}
	}

	boom := errors.New("ps 失败")
	src.run = func(context.Context) ([]byte, error) { return nil, boom }
	if _, err := src.List(context.Background()); !errors.Is(err, boom) {
		t.Errorf("err = %v，期望原样返回", err)
	}
}

// 用 ps 读到的进程表接上采样器：主进程带端口、子进程不带，进程树按父进程号组起来。
func TestPsSourceFeedsSampler(t *testing.T) {
	clk := &fakeClock{t: t0}
	src := psSource{run: func(context.Context) ([]byte, error) { return []byte(psFixture), nil }, now: clk.now}
	s := newProcSampler(src, clk.now, time.Minute, 20*time.Minute)
	got := s.summary(context.Background(), 9222)
	if got.Procs != 3 || got.RSSMB != 200+50+1 { // 500、501、502（503 被跳过）
		t.Errorf("= %+v，期望 3 个进程、251 MB", got)
	}
}
