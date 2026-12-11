package mobile

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/cli"
)

// fakeRun 代替 cli.Run：按脚本发事件、写日志、等 ctx 取消。
type fakeRun struct {
	mu    sync.Mutex
	calls [][]string
	body  func(ctx context.Context, args []string, env cli.Env) int
}

func (f *fakeRun) run(ctx context.Context, args []string, env cli.Env) int {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	f.mu.Unlock()
	if f.body == nil {
		<-ctx.Done()
		return 0
	}
	return f.body(ctx, args, env)
}

func (f *fakeRun) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type envRecorder struct {
	mu sync.Mutex
	kv map[string]string
}

func (e *envRecorder) set(k, v string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.kv == nil {
		e.kv = map[string]string{}
	}
	e.kv[k] = v
	return nil
}

func newTestRunner(t *testing.T, f *fakeRun) (*Runner, *envRecorder) {
	t.Helper()
	rec := &envRecorder{}
	r := NewRunner("v-test", "0123456789ab")
	r.run = f.run
	r.setenv = rec.set
	return r, rec
}

func testConfig(t *testing.T) Config {
	t.Helper()
	return Config{Server: "https://hub.example.com", DataDir: filepath.Join(t.TempDir(), "agent")}
}

// waitState 轮询等待状态达到 want（超时让测试失败并带上当前状态）。
func waitState(t *testing.T, r *Runner, want string) Status {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := r.Status()
		if st.State == want {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待状态 %q 超时，当前 %+v", want, st)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestConfigNormalize(t *testing.T) {
	abs := t.TempDir()
	cases := []struct {
		name string
		cfg  Config
		want string // 错误里应包含的文字；空表示应通过
	}{
		{"最小配置", Config{Server: "https://hub.example.com", DataDir: abs}, ""},
		{"没有协议默认 https", Config{Server: "hub.example.com", DataDir: abs}, ""},
		{"缺服务端", Config{DataDir: abs}, "缺少服务端地址"},
		{"服务端写错协议", Config{Server: "ftp://hub", DataDir: abs}, "不支持的协议"},
		{"明文必须显式允许", Config{Server: "http://10.0.2.2:18792", DataDir: abs}, "拒绝使用明文"},
		{"显式允许明文", Config{Server: "http://10.0.2.2:18792", Insecure: true, DataDir: abs}, ""},
		{"数据目录必须是绝对路径", Config{Server: "https://h", DataDir: "relative/dir"}, "绝对路径"},
		{"没有数据目录", Config{Server: "https://h"}, "绝对路径"},
		{"会话上限不能为负", Config{Server: "https://h", DataDir: abs, MaxSessions: -1}, "不能为负数"},
		{"指纹写法错误", Config{Server: "https://h", DataDir: abs, Pins: []string{"not-a-pin"}}, "无效"},
		{"不认识的提供者", Config{Server: "https://h", DataDir: abs, Provider: "root-me"}, "不认识的权限提供者"},
		{"home 必须绝对", Config{Server: "https://h", DataDir: abs, HomeDir: "rel"}, "必须是绝对路径"},
		{"日志文件必须绝对", Config{Server: "https://h", DataDir: abs, LogFile: "agent.log"}, "log_file"},
		{"设备日志文件必须绝对", Config{Server: "https://h", DataDir: abs, DeviceLogFile: "logs/device.log"}, "device_log_file"},
		{"两个日志文件都是绝对路径", Config{Server: "https://h", DataDir: abs, LogFile: abs + "/agent.log", DeviceLogFile: abs + "/device.log"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.cfg.normalize()
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("应通过，实际: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("应报含 %q 的错误，实际: %v", tc.want, err)
			}
		})
	}
	got, _ := (Config{Server: "https://h", DataDir: abs}).normalize()
	if got.HomeDir != filepath.Join(abs, "home") || got.TmpDir != filepath.Join(abs, "tmp") {
		t.Fatalf("HOME / TMPDIR 缺省应在数据目录下: %q %q", got.HomeDir, got.TmpDir)
	}
}

func TestArgsMapToTheRunCommandOnly(t *testing.T) {
	pin := "sha256:" + strings.Repeat("ab", 32)
	cfg := Config{
		Server: "https://hub.example.com", DataDir: "/data/agent", Pins: []string{pin},
		Insecure: true, DenyModelExec: true, NoRecord: true, NoSSHGateway: true, MaxSessions: 8,
	}
	want := []string{"run", "--server", "https://hub.example.com", "--data-dir", "/data/agent", "--holder", "embedded",
		"--pin", pin, "--insecure", "--deny-model-exec", "--no-record", "--no-ssh-gateway", "--max-sessions", "8"}
	if got := cfg.args(); !reflect.DeepEqual(got, want) {
		t.Fatalf("参数不符:\n got %v\nwant %v", got, want)
	}
	// 缺省：只有必需的参数，不带任何一票否决 / 网关开关（沿用 Agent 的默认：网关开启、记录开启、模型执行由服务端授权）。
	min := Config{Server: "https://h", DataDir: "/d"}.args()
	if !reflect.DeepEqual(min, []string{"run", "--server", "https://h", "--data-dir", "/d", "--holder", "embedded"}) {
		t.Fatalf("最小参数不符: %v", min)
	}
	// 永远固定 embedded：App 进程一死整组进程被系统收走，持久守护进程不成立（#355 S0）。
	for _, a := range [][]string{cfg.args(), min} {
		if a[0] != "run" || !containsPair(a, "--holder", "embedded") {
			t.Fatalf("必须是 run + --holder embedded: %v", a)
		}
	}
}

func containsPair(a []string, k, v string) bool {
	for i := 0; i+1 < len(a); i++ {
		if a[i] == k && a[i+1] == v {
			return true
		}
	}
	return false
}

func TestEnvIsApplied(t *testing.T) {
	f := &fakeRun{}
	r, rec := newTestRunner(t, f)
	cfg := testConfig(t)
	cfg.DeviceName, cfg.DeviceInfo = "Pixel 7", "Android 14 (API 34)"
	cfg.LogFile = filepath.Join(cfg.DataDir, "agent.log")
	cfg.DeviceLogFile = filepath.Join(cfg.DataDir, "logs", "device.log")
	if err := r.Start(cfg); err != nil {
		t.Fatal(err)
	}
	waitState(t, r, StateStarting)
	if err := r.Stop(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"HOME":               filepath.Join(cfg.DataDir, "home"),
		"TMPDIR":             filepath.Join(cfg.DataDir, "tmp"),
		agent.EnvAndroidName: "Pixel 7",
		agent.EnvAndroidInfo: "Android 14 (API 34)",
		agent.EnvProvider:    "native",
		// 设备日志读取的两个来源（#427）：外壳给的路径原样交给 Agent。
		agent.EnvDeviceLog: filepath.Join(cfg.DataDir, "logs", "device.log"),
		agent.EnvAgentLog:  filepath.Join(cfg.DataDir, "agent.log"),
	}
	for k, v := range want {
		if rec.kv[k] != v {
			t.Errorf("环境变量 %s = %q，期望 %q", k, rec.kv[k], v)
		}
	}
	for _, d := range []string{want["HOME"], want["TMPDIR"]} {
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			t.Errorf("目录 %s 应已创建: %v", d, err)
		}
	}
	// 第二次启动（设备信息被清空）要覆盖第一次的值，而不是沿用。
	cfg.DeviceName, cfg.DeviceInfo, cfg.DeviceLogFile = "", "", ""
	if err := r.Start(cfg); err != nil {
		t.Fatal(err)
	}
	_ = r.Stop(2 * time.Second)
	if rec.kv[agent.EnvAndroidName] != "" || rec.kv[agent.EnvAndroidInfo] != "" || rec.kv[agent.EnvDeviceLog] != "" {
		t.Fatalf("重启时应覆盖旧的设备信息与日志路径: %v", rec.kv)
	}
}

func TestLifecycleAndEvents(t *testing.T) {
	events := make(chan struct{})
	f := &fakeRun{body: func(ctx context.Context, args []string, env cli.Env) int {
		env.OnAgentEvent(agent.Event{State: agent.StateConnecting})
		env.OnAgentEvent(agent.Event{State: agent.StatePending, Detail: "abcd-efgh-ijkl"})
		fmt.Fprintln(env.Stderr, "已连上，等待管理员启用")
		<-events
		env.OnAgentEvent(agent.Event{State: agent.StateOnline})
		env.OnAgentEvent(agent.Event{State: agent.StateRetrying, Detail: "服务端关闭了连接（1001）", Code: 1001, Retry: 3 * time.Second})
		<-ctx.Done()
		return 0
	}}
	r, _ := newTestRunner(t, f)
	if st := r.Status(); st.State != StateStopped {
		t.Fatalf("初始应是 stopped: %+v", st)
	}
	if err := r.Start(testConfig(t)); err != nil {
		t.Fatal(err)
	}
	st := waitState(t, r, string(agent.StatePending))
	if st.Machine != "abcd-efgh-ijkl" {
		t.Fatalf("待启用时应带上机器码: %+v", st)
	}
	close(events)
	st = waitState(t, r, string(agent.StateRetrying))
	if st.Detail != "服务端关闭了连接（1001）" || st.Code != 1001 || st.RetryMs != 3000 || st.Machine != "abcd-efgh-ijkl" {
		t.Fatalf("重试状态应带原因 / 关闭码 / 等待时长，并保留机器码: %+v", st)
	}
	if logs := r.LogsText(0); !strings.Contains(logs, "已连上，等待管理员启用") {
		t.Fatalf("Agent 的输出应进日志环: %q", logs)
	}
	started := time.Now()
	if err := r.Stop(3 * time.Second); err != nil {
		t.Fatal(err)
	}
	if time.Since(started) > time.Second {
		t.Fatalf("Stop 应很快返回（Agent 响应 ctx 取消）: %v", time.Since(started))
	}
	st = r.Status()
	if st.State != StateStopped || st.Exit != "已停止" || st.Detail != "已停止" || st.Machine != "abcd-efgh-ijkl" {
		t.Fatalf("停止后的状态不符: %+v", st)
	}
	if err := r.Stop(time.Second); err != nil {
		t.Fatalf("没在运行时 Stop 应立即成功: %v", err)
	}
}

func TestStartWhileRunningOrStoppingIsRejected(t *testing.T) {
	release := make(chan struct{})
	f := &fakeRun{body: func(ctx context.Context, args []string, env cli.Env) int {
		<-ctx.Done()
		<-release // 模拟收尾很慢：ctx 取消后还要一会儿才返回
		return 0
	}}
	r, _ := newTestRunner(t, f)
	cfg := testConfig(t)
	if err := r.Start(cfg); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(cfg); err == nil || !strings.Contains(err.Error(), "已在运行") {
		t.Fatalf("运行中再 Start 应被拒绝: %v", err)
	}
	if err := r.Stop(50 * time.Millisecond); err == nil || !strings.Contains(err.Error(), "停止超时") {
		t.Fatalf("收尾很慢时 Stop 应超时返回: %v", err)
	}
	if st := r.Status(); st.State != StateStopping {
		t.Fatalf("超时后状态应保持 stopping: %+v", st)
	}
	if err := r.Start(cfg); err == nil || !strings.Contains(err.Error(), "正在停止") {
		t.Fatalf("停止中再 Start 应被拒绝: %v", err)
	}
	// 再次 Stop（比如外壳重试）不能重复取消出问题，并且在 Agent 真正停下后成功。
	go func() { time.Sleep(30 * time.Millisecond); close(release) }()
	if err := r.Stop(3 * time.Second); err != nil {
		t.Fatalf("Agent 停下后 Stop 应成功: %v", err)
	}
	if st := waitState(t, r, StateStopped); st.Exit != "已停止" {
		t.Fatalf("状态不符: %+v", st)
	}
	if err := r.Start(cfg); err != nil {
		t.Fatalf("停下之后应能再次启动: %v", err)
	}
	_ = r.Stop(time.Second)
}

func TestExitReasonsAreExplained(t *testing.T) {
	t.Run("参数被 cli 拒绝", func(t *testing.T) {
		f := &fakeRun{body: func(ctx context.Context, args []string, env cli.Env) int {
			fmt.Fprintln(env.Stderr, "配置错误: --pin 无效")
			return 2
		}}
		r, _ := newTestRunner(t, f)
		if err := r.Start(testConfig(t)); err != nil {
			t.Fatal(err)
		}
		st := waitState(t, r, StateStopped)
		if !strings.Contains(st.Exit, "退出码 2") || !strings.Contains(st.Exit, "配置错误: --pin 无效") || st.Detail != st.Exit {
			t.Fatalf("应写明退出码与 cli 的原话: %+v", st)
		}
	})
	t.Run("自己退出（没人要求停止）", func(t *testing.T) {
		f := &fakeRun{body: func(ctx context.Context, args []string, env cli.Env) int { return 0 }}
		r, _ := newTestRunner(t, f)
		_ = r.Start(testConfig(t))
		if st := waitState(t, r, StateStopped); st.Exit != "Agent 已退出" {
			t.Fatalf("状态不符: %+v", st)
		}
	})
	t.Run("panic 不带倒进程，并写进日志", func(t *testing.T) {
		f := &fakeRun{body: func(ctx context.Context, args []string, env cli.Env) int { panic("boom") }}
		r, _ := newTestRunner(t, f)
		_ = r.Start(testConfig(t))
		st := waitState(t, r, StateStopped)
		if !strings.Contains(st.Exit, "异常终止: boom") || !strings.Contains(r.LogsText(0), "异常终止: boom") {
			t.Fatalf("状态 / 日志不符: %+v %q", st, r.LogsText(0))
		}
		// 之后还能再启动。
		f.body = nil
		if err := r.Start(testConfig(t)); err != nil {
			t.Fatalf("panic 之后应能再次启动: %v", err)
		}
		_ = r.Stop(time.Second)
	})
}

// 反复启停不泄漏 goroutine，也不会累积状态（#355 S0 没测过的「cli.Run 反复启停」的门面一侧）。
func TestRepeatedStartStopDoesNotLeak(t *testing.T) {
	f := &fakeRun{body: func(ctx context.Context, args []string, env cli.Env) int {
		env.OnAgentEvent(agent.Event{State: agent.StateConnecting})
		<-ctx.Done()
		return 0
	}}
	r, _ := newTestRunner(t, f)
	cfg := testConfig(t)
	runtime.GC()
	before := runtime.NumGoroutine()
	for i := 0; i < 300; i++ {
		if err := r.Start(cfg); err != nil {
			t.Fatalf("第 %d 次 Start: %v", i, err)
		}
		if err := r.Stop(2 * time.Second); err != nil {
			t.Fatalf("第 %d 次 Stop: %v", i, err)
		}
	}
	if f.callCount() != 300 {
		t.Fatalf("应运行了 300 次: %d", f.callCount())
	}
	time.Sleep(20 * time.Millisecond)
	runtime.GC()
	if after := runtime.NumGoroutine(); after > before+3 {
		t.Fatalf("goroutine 泄漏: %d → %d", before, after)
	}
}

func TestStartJSONIsStrict(t *testing.T) {
	f := &fakeRun{}
	r, _ := newTestRunner(t, f)
	for _, bad := range []string{``, `{`, `[]`, `{"server":"https://h","data_dir":"/d","surprise":1}`, `{"server":1}`} {
		if msg := r.StartJSON(bad); msg == "" {
			t.Errorf("坏配置 %q 应被拒绝", bad)
		}
	}
	if f.callCount() != 0 {
		t.Fatal("被拒绝的配置不应启动 Agent")
	}
	good := fmt.Sprintf(`{"server":"https://hub.example.com","data_dir":%q}`, filepath.Join(t.TempDir(), "d"))
	if msg := r.StartJSON(good); msg != "" {
		t.Fatalf("合法配置应成功: %s", msg)
	}
	if msg := r.StartJSON(good); !strings.Contains(msg, "已在运行") {
		t.Fatalf("运行中再次启动的错误文字不符: %q", msg)
	}
	if msg := r.StopMs(2000); msg != "" {
		t.Fatalf("停止应成功: %s", msg)
	}
	if !strings.HasPrefix(r.StatusJSON(), `{"state":"stopped"`) {
		t.Fatalf("状态 JSON 不符: %s", r.StatusJSON())
	}
}

func TestIdentityHelpers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent")
	if got := MachineCode(dir); got != "" {
		t.Fatalf("还没有身份时应返回空串（并且不创建身份）: %q", got)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("MachineCode 不应创建数据目录")
	}
	f := &fakeRun{}
	r, _ := newTestRunner(t, f)
	first := r.ResetIdentity(dir)
	if first == "" || strings.HasPrefix(first, "error:") {
		t.Fatalf("没有身份时 ResetIdentity 应直接生成: %q", first)
	}
	if got := MachineCode(dir); got != first {
		t.Fatalf("MachineCode 应读到刚生成的身份: %q != %q", got, first)
	}
	second := r.ResetIdentity(dir)
	if second == first || strings.HasPrefix(second, "error:") {
		t.Fatalf("撤销授权后机器码必须改变: %q → %q", first, second)
	}

	cfg := Config{Server: "https://h", DataDir: dir}
	if err := r.Start(cfg); err != nil {
		t.Fatal(err)
	}
	if msg := r.ResetIdentity(dir); !strings.HasPrefix(msg, "error:") || !strings.Contains(msg, "先停止") {
		t.Fatalf("运行中不能撤销授权: %q", msg)
	}
	if st := r.Status(); st.Machine != second {
		t.Fatalf("状态里应带数据目录里已有身份的机器码: %+v 期望 %s", st, second)
	}
	_ = r.Stop(time.Second)
}

func TestRingKeepsOnlyRecentBoundedLines(t *testing.T) {
	g := newRing(nil)
	for i := 0; i < ringLines+50; i++ {
		fmt.Fprintf(g, "line-%d\n", i)
	}
	all := g.Tail(0)
	if len(all) != ringLines || all[0] != "line-50" || all[len(all)-1] != fmt.Sprintf("line-%d", ringLines+49) {
		t.Fatalf("应只保留最近 %d 行: 共 %d，首 %q 尾 %q", ringLines, len(all), all[0], all[len(all)-1])
	}
	if got := g.Tail(3); len(got) != 3 || got[2] != all[len(all)-1] {
		t.Fatalf("Tail(3) 不符: %v", got)
	}

	g = newRing(nil)
	g.Write([]byte("半截"))
	g.Write([]byte("的一行\r\n后面还没有换行"))
	if got := g.Tail(0); !reflect.DeepEqual(got, []string{"半截的一行", "后面还没有换行"}) {
		t.Fatalf("跨 Write 的行与未换行的残片处理不符: %q", got)
	}
	if g.Last() != "后面还没有换行" {
		t.Fatalf("Last: %q", g.Last())
	}

	g = newRing(nil)
	g.Write([]byte(strings.Repeat("长", maxLineSize) + "\n"))
	line := g.Tail(0)[0]
	if len(line) > maxLineSize+len("…")+3 || !strings.HasSuffix(line, "…") {
		t.Fatalf("超长行应被截断并带省略号（长度 %d）", len(line))
	}
	g = newRing(nil)
	g.Write([]byte(strings.Repeat("x", 10*maxLineSize)))
	if got := g.Tail(0); len(got) != 1 || len(got[0]) > maxLineSize {
		t.Fatalf("一直不换行也不能无限增长: %d 行，首行 %d 字节", len(got), len(got[0]))
	}
	if newRing(nil).Last() != "" {
		t.Fatal("空日志的 Last 应为空串")
	}
}

func TestLogFileRotatesAndFailureIsHarmless(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("o", logFileMax+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	f := openLogFile(path)
	if f == nil {
		t.Fatal("应能打开日志文件")
	}
	g := newRing(f)
	fmt.Fprintln(g, "新的一行")
	_ = f.Close()
	if b, err := os.ReadFile(path); err != nil || string(b) != "新的一行\n" {
		t.Fatalf("超限的旧文件应改名为 .1，新文件只含新内容: %q %v", b, err)
	}
	if st, err := os.Stat(path + ".1"); err != nil || st.Size() != logFileMax+1 {
		t.Fatalf("旧文件应保留为 .1: %v", err)
	}
	// 文件写失败（已关闭）后日志环照常工作。
	fmt.Fprintln(g, "文件已关闭之后")
	if got := g.Last(); got != "文件已关闭之后" {
		t.Fatalf("文件写失败不应影响日志环: %q", got)
	}
	if openLogFile("") != nil || openLogFile(filepath.Join(t.TempDir(), "no", "such", "dir", "x.log")) != nil {
		t.Fatal("没有路径 / 打不开时应返回 nil（没有文件日志不影响运行）")
	}
}
