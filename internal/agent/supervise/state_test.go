package supervise

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestFormatDuration(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{0, "不到 1 秒"},
		{999 * time.Millisecond, "不到 1 秒"},
		{-5 * time.Second, "不到 1 秒"},
		{time.Second, "1 秒"},
		{59*time.Second + 900*time.Millisecond, "59 秒"},
		{time.Minute, "1 分钟"},
		{59*time.Minute + 59*time.Second, "59 分钟"},
		{time.Hour, "1 小时"},
		{47*time.Hour + 59*time.Minute, "47 小时"},
		{48 * time.Hour, "2 天"},
		{100 * time.Hour, "4 天"},
	}
	for _, c := range cases {
		if got := FormatDuration(c.in); got != c.want {
			t.Errorf("FormatDuration(%v) = %q，应为 %q", c.in, got, c.want)
		}
	}
}

func TestStatusDescribe(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	running := State{Name: "agent", SupervisorPID: 100, ChildPID: 200, ChildStartedAt: now.Add(-5 * time.Minute)}
	cases := []struct {
		name string
		st   Status
		want []string // 都要出现
		not  []string // 都不能出现
	}{
		{"正在启动", Status{Starting: true}, []string{"正在启动"}, nil},
		{"没在运行", Status{}, []string{"未运行"}, nil},
		{"运行中", Status{Running: true, ChildAlive: true, State: running}, []string{"运行中", "看护 pid 100", "agent pid 200", "5 分钟"}, []string{"重新拉起"}},
		{"运行中且重启过", Status{Running: true, ChildAlive: true, State: State{Name: "agent", SupervisorPID: 1, ChildPID: 2, ChildStartedAt: now.Add(-time.Second), Restarts: 3}}, []string{"重新拉起 3 次"}, nil},
		{"退避等待（上次退出）", Status{Running: true, State: State{Name: "agent", SupervisorPID: 100, LastExit: "exit status 3", RetryAt: now.Add(8 * time.Second)}}, []string{"没在运行", "上次退出（exit status 3）", "8 秒后重新拉起"}, nil},
		{"退避等待（拉起失败）", Status{Running: true, State: State{Name: "agent", SupervisorPID: 100, LastError: "no such file", LastExit: "exit status 3", RetryAt: now.Add(2 * time.Minute)}}, []string{"上次拉起失败（no such file）", "2 分钟后重新拉起"}, []string{"上次退出"}},
		{"退避已到点", Status{Running: true, State: State{Name: "agent", SupervisorPID: 100, LastExit: "x", RetryAt: now.Add(-time.Second)}}, []string{"马上重新拉起"}, nil},
		{"在运行但子进程不在、也没有退避", Status{Running: true, State: State{Name: "agent", SupervisorPID: 100}}, []string{"看护在运行", "没在运行"}, []string{"重新拉起"}},
		// 看不到状态（常见的是普通用户看管理员目录里的看护）：不能说「未运行」，那会把人带去重装一个已经在跑的服务。
		{"读不到状态（没有权限）", Status{Err: fmt.Errorf("open /var/lib/x/agent.lock: %w", os.ErrPermission)}, []string{"读不到状态", "没有权限", "sudo"}, []string{"未运行"}},
		{"读不到状态（别的原因）", Status{Err: errors.New("boom")}, []string{"读不到状态：boom"}, []string{"未运行", "sudo"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.st.Describe(now)
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("应含 %q：%s", w, got)
				}
			}
			for _, n := range c.not {
				if strings.Contains(got, n) {
					t.Errorf("不应含 %q：%s", n, got)
				}
			}
		})
	}
}

func TestStateRoundTripAndRejects(t *testing.T) {
	ref := Ref{Name: "agent", StateDir: t.TempDir()}
	if _, ok := ReadState(ref); ok {
		t.Fatal("没有状态文件时应返回 false")
	}
	in := State{SupervisorPID: 10, SupervisorStart: 777, StartedAt: time.Now().UTC().Truncate(time.Second), ChildPID: 11, ChildStart: 888, Restarts: 2, LastExit: "exit status 1"}
	if err := writeState(ref, in); err != nil {
		t.Fatal(err)
	}
	got, ok := ReadState(ref)
	if !ok {
		t.Fatal("应能读回")
	}
	if got.Proto != stateProto || got.Name != "agent" || got.SupervisorPID != 10 || got.SupervisorStart != 777 || got.ChildPID != 11 || got.ChildStart != 888 || got.Restarts != 2 || got.LastExit != "exit status 1" {
		t.Fatalf("读回的内容不对：%+v", got)
	}
	// 格式版本不对 / 内容损坏：当作没有状态，而不是 panic 或乱读。
	if err := os.WriteFile(ref.StatePath(), []byte(`{"proto":99,"supervisor_pid":10}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadState(ref); ok {
		t.Error("格式版本不认识应返回 false")
	}
	if err := os.WriteFile(ref.StatePath(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadState(ref); ok {
		t.Error("内容损坏应返回 false")
	}
}

func TestChildRecordRoundTrip(t *testing.T) {
	ref := Ref{Name: "holder", StateDir: t.TempDir()}
	if _, ok := readChild(ref); ok {
		t.Fatal("没有记录时应返回 false")
	}
	if err := writeChild(ref, childRecord{PID: 42, Start: 9, Argv0: "/bin/x"}); err != nil {
		t.Fatal(err)
	}
	c, ok := readChild(ref)
	if !ok || c.PID != 42 || c.Start != 9 || c.Argv0 != "/bin/x" {
		t.Fatalf("读回不对：%+v %v", c, ok)
	}
	removeChild(ref)
	if _, ok := readChild(ref); ok {
		t.Error("删除之后不应再读到")
	}
	// 进程号不合法（0 / 负数）与损坏内容都当作没有记录：绝不能拿 0 或负数去 kill（kill(0) 是给自己整个进程组发信号）。
	for _, body := range []string{`{"pid":0}`, `{"pid":-3}`, `garbage`} {
		if err := os.WriteFile(ref.ChildPath(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := readChild(ref); ok {
			t.Errorf("%q 应被当作没有记录", body)
		}
	}
}
