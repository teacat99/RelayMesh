//go:build unix

package sdkbridge

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 这组测试用「测试二进制自己」当假桥：TestMain 看到环境变量就改走 fakebridge.Main，
// 所以 Launch 启动的是一个真进程、说真的 Connect 协议、打真的 ready 行——除了桥本身是编的，整条链路都是真的。

const (
	envAsFake     = "SDKBRIDGE_TEST_AS_FAKE"
	envAsLauncher = "SDKBRIDGE_TEST_AS_LAUNCHER"
	envHelperCfg  = "SDKBRIDGE_HELPER_CFG"
)

func TestMain(m *testing.M) {
	switch {
	case os.Getenv(envAsFake) == "1":
		os.Exit(fakebridge.Main(os.Args[1:]))
	case os.Getenv(envAsLauncher) == "1":
		os.Exit(launcherHelperMain())
	case os.Getenv(envAsSlotHolder) == "1":
		os.Exit(slotHolderMain())
	}
	os.Exit(m.Run())
}

// launcherHelperMain 是「垫片」的替身：启动一个桥，把桥的 pid 打到标准输出，然后一直挂着（等着被 kill -9）。
func launcherHelperMain() int {
	raw, err := os.ReadFile(os.Getenv(envHelperCfg))
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper:", err)
		return 3
	}
	var hc struct {
		Bin, Workspace, StateRoot string
		Env                       []string
	}
	if err := json.Unmarshal(raw, &hc); err != nil {
		fmt.Fprintln(os.Stderr, "helper:", err)
		return 3
	}
	b, err := Launch(context.Background(), LaunchConfig{BinPath: hc.Bin, Workspace: hc.Workspace, StateRoot: hc.StateRoot, Env: hc.Env, StartTimeout: 15 * time.Second})
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper: launch:", err)
		return 3
	}
	fmt.Printf("bridge-pid=%d\n", b.PID())
	select {}
}

// processGone：进程不存在，或已经是没被收尸的僵尸（Pdeathsig 杀掉的桥会变成僵尸，等 init 收）。
func processGone(pid int) bool {
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return true
		}
		s := string(b)
		i := strings.LastIndexByte(s, ')')
		if i < 0 || i+2 >= len(s) {
			return false
		}
		return s[i+2] == 'Z' || s[i+2] == 'X'
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func waitProcGone(pid int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if processGone(pid) {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return processGone(pid)
}

// fakeLab 是一次测试的假桥实验室：独立的工作目录、状态目录、TMPDIR、场景文件与请求日志。
type fakeLab struct {
	t       *testing.T
	dir     string
	tmp     string
	ws      string
	state   string
	home    string
	logPath string
	scPath  string
}

func newLab(t *testing.T, sc fakebridge.Scenario) *fakeLab {
	t.Helper()
	dir := t.TempDir()
	l := &fakeLab{t: t, dir: dir, tmp: filepath.Join(dir, "tmp"), ws: filepath.Join(dir, "ws"), state: filepath.Join(dir, "state"),
		home: filepath.Join(dir, "home"), logPath: filepath.Join(dir, "fake.log"), scPath: filepath.Join(dir, "scenario.json")}
	for _, d := range []string{l.tmp, l.ws, l.home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	b, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.scPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l *fakeLab) config() LaunchConfig {
	exe, err := os.Executable()
	if err != nil {
		l.t.Fatal(err)
	}
	return LaunchConfig{
		BinPath: exe, Workspace: l.ws, StateRoot: l.state,
		Env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + l.home, "TMPDIR=" + l.tmp,
			// -race 构建的进程退出时默认要睡 1 秒（让后台线程报告竞争），每个假桥都慢 1 秒；测试里不需要。
			"GORACE=atexit_sleep_ms=0",
			envAsFake + "=1", fakebridge.EnvScenario + "=" + l.scPath, fakebridge.EnvLog + "=" + l.logPath},
		StartTimeout: 15 * time.Second, ShutdownGrace: time.Second,
		Redact: NewRedactor(),
	}
}

// launch 启动成功的桥，测试结束时自动关闭。
func (l *fakeLab) launch() *Bridge {
	l.t.Helper()
	b, err := Launch(context.Background(), l.config())
	if err != nil {
		l.t.Fatalf("Launch: %v", err)
	}
	l.t.Cleanup(func() { _ = b.Close() })
	return b
}

// records 读假桥的请求日志。
func (l *fakeLab) records() []map[string]any {
	l.t.Helper()
	f, err := os.Open(l.logPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for sc.Scan() {
		var m map[string]any
		if json.Unmarshal(sc.Bytes(), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func (l *fakeLab) first(kind string) map[string]any {
	for _, r := range l.records() {
		if r["kind"] == kind {
			return r
		}
	}
	return nil
}

func (l *fakeLab) fakePID() int {
	r := l.first("start")
	if r == nil {
		return 0
	}
	f, _ := r["pid"].(float64)
	return int(f)
}

// rpcBodies 返回某个方法的全部（已脱敏的）请求体。
func (l *fakeLab) rpcBodies(method string) []map[string]any {
	var out []map[string]any
	for _, r := range l.records() {
		if r["kind"] == "rpc" && r["method"] == method {
			if body, ok := r["body"].(map[string]any); ok {
				out = append(out, body)
			}
		}
	}
	return out
}

// launchFail 启动一个注定失败的桥，核对：返回了错误、桥进程已经被收拾干净；返回错误。
func launchFail(t *testing.T, sc fakebridge.Scenario, tweak func(*LaunchConfig)) (error, *fakeLab) {
	t.Helper()
	lab := newLab(t, sc)
	cfg := lab.config()
	if tweak != nil {
		tweak(&cfg)
	}
	b, err := Launch(context.Background(), cfg)
	if err == nil {
		_ = b.Close()
		t.Fatalf("Launch 应该失败，却成功了")
	}
	if pid := lab.fakePID(); pid != 0 && !waitProcGone(pid, 5*time.Second) {
		t.Errorf("Launch 失败后桥进程 %d 还活着", pid)
	}
	return err, lab
}

func TestLaunchHandshakeOK(t *testing.T) {
	lab := newLab(t, fakebridge.Scenario{})
	cfg := lab.config()
	b, err := Launch(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	pid := b.PID()
	if pid <= 0 || !b.Alive() || b.ExitErr() != nil {
		t.Fatalf("桥应该在跑：pid=%d alive=%v exit=%v", pid, b.Alive(), b.ExitErr())
	}
	if b.Version.Protocol != "sdk.v1" || b.Version.Bridge != "1.0.0-fake" || len(b.Version.Capabilities) != 12 {
		t.Errorf("版本信息不对：%+v", b.Version)
	}
	if !strings.HasPrefix(b.Info.URL, "http://127.0.0.1:") || b.Info.AuthTokenFile == "" || b.Info.SchemaVersion != 1 {
		t.Errorf("发现信息不对：%+v", b.Info)
	}
	// 令牌握手后登记进抹除器：之后桥的输出里出现它会被抹掉。
	if got := cfg.Redact.String("token=" + b.Client.Token); strings.Contains(got, b.Client.Token) {
		t.Errorf("令牌没有登记进 Redactor：%q", got)
	}
	// 桥拿到的命令行是严格的：只有这几个参数，顺序固定。
	start := lab.first("start")
	args, _ := start["args"].([]any)
	want := []string{"--host", "127.0.0.1", "--port", "0", "--workspace", lab.ws, "--state-root", lab.state}
	if len(args) != len(want) {
		t.Fatalf("桥的参数不对：%v", args)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Errorf("参数 %d = %v，想要 %s", i, args[i], want[i])
		}
	}
	if start["cwd"] != lab.ws {
		t.Errorf("桥的工作目录应该是工作区：%v", start["cwd"])
	}
	if info, err := os.Stat(lab.state); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("状态目录应该存在且是 0700：%v %v", info, err)
	}

	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if b.Alive() || !processGone(pid) {
		t.Errorf("Close 之后桥还活着")
	}
	if m, _ := filepath.Glob(filepath.Join(lab.tmp, tokenDirPrefix+"*")); len(m) != 0 {
		t.Errorf("令牌目录没有被清理：%v", m)
	}
	if err := b.Close(); err != nil {
		t.Errorf("第二次 Close 应该返回同样的结果：%v", err)
	}
	// 桥是被 Shutdown RPC 请走的（不是被信号杀的）。
	if r := lab.first("exit"); r == nil || r["reason"] != "shutdown" {
		t.Errorf("桥应该是因 Shutdown 退出：%v", r)
	}
}

// 桥只看得到白名单里的环境变量；Key 只在 keyInEnv 时作为 CURSOR_API_KEY 出现（长度可核对，值绝不进日志）。
func TestBridgeSeesOnlyWhitelistedEnv(t *testing.T) {
	const key = "key_test_value_0123456789abcdef"
	t.Setenv("SDKBRIDGE_PLANTED_SECRET", "zzz-planted")
	t.Setenv("CURSOR_API_KEY", "key_from_parent_env_0123456789")

	run := func(keyInEnv bool) (names []any, rec map[string]any) {
		lab := newLab(t, fakebridge.Scenario{})
		cfg := lab.config()
		cfg.Env = BuildBridgeEnv(append(os.Environ(), cfg.Env...), key, keyInEnv,
			[]string{envAsFake, fakebridge.EnvScenario, fakebridge.EnvLog, "GORACE"})
		b, err := Launch(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		_ = b.Close()
		rec = lab.first("start")
		names, _ = rec["envNames"].([]any)
		return names, rec
	}
	has := func(names []any, n string) bool {
		for _, x := range names {
			if x == n {
				return true
			}
		}
		return false
	}

	names, rec := run(true)
	if has(names, "SDKBRIDGE_PLANTED_SECRET") {
		t.Error("父环境里没点名的变量不该传给桥")
	}
	for _, want := range []string{"CURSOR_API_KEY", "CURSOR_SDK_CLIENT_LANGUAGE", "PATH", envAsFake} {
		if !has(names, want) {
			t.Errorf("桥的环境里应该有 %s：%v", want, names)
		}
	}
	if rec["keyInEnv"] != true || rec["keyLen"] != float64(len(key)) {
		t.Errorf("桥拿到的 Key 应该是我们给的那个（长度 %d）：%v / %v", len(key), rec["keyInEnv"], rec["keyLen"])
	}

	names, rec = run(false)
	if has(names, "CURSOR_API_KEY") || rec["keyInEnv"] != false {
		t.Errorf("keyInEnv=false 时桥的环境里不该有 CURSOR_API_KEY（连父环境里的也不行）：%v", names)
	}
}

func TestLaunchReadyTimeout(t *testing.T) {
	err, _ := launchFail(t, fakebridge.Scenario{NoReady: true}, func(c *LaunchConfig) { c.StartTimeout = 500 * time.Millisecond })
	if !errors.Is(err, ErrBridgeStartTimeout) {
		t.Fatalf("应该是启动超时：%v", err)
	}
	if f := Classify(err); f.Category != CatRetriable || f.Code != CodeBridgeStartTimeout {
		t.Errorf("启动超时应该归为可重试的 %s：%+v", CodeBridgeStartTimeout, f)
	}
}

func TestLaunchContextCancel(t *testing.T) {
	lab := newLab(t, fakebridge.Scenario{NoReady: true})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	_, err := Launch(ctx, lab.config())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("应该是 context.Canceled：%v", err)
	}
	if pid := lab.fakePID(); pid != 0 && !waitProcGone(pid, 5*time.Second) {
		t.Errorf("取消后桥进程 %d 还活着", pid)
	}
}

func TestLaunchEarlyExitCarriesRedactedStderr(t *testing.T) {
	const key = "sk-test-0123456789abcdef"
	err, _ := launchFail(t, fakebridge.Scenario{EarlyExit: &fakebridge.EarlyExit{Code: 3, Stderr: "boom: auth failed for " + key}}, func(c *LaunchConfig) {
		c.Redact.Add(key)
	})
	if !errors.Is(err, ErrBridgeExited) {
		t.Fatalf("应该是桥提前退出：%v", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "exit status 3") || !strings.Contains(msg, "boom: auth failed for ***") {
		t.Errorf("错误里应带退出码与（已脱敏的）stderr：%s", msg)
	}
	if strings.Contains(msg, key) {
		t.Errorf("错误里泄漏了 Key：%s", msg)
	}
	if f := Classify(err); f.Category != CatRetriable || f.Code != CodeBridgeCrashed {
		t.Errorf("提前退出应归为可重试的 %s：%+v", CodeBridgeCrashed, f)
	}
}

func TestLaunchRejectsBadReady(t *testing.T) {
	tests := []struct {
		name  string
		ready map[string]any
		want  string
	}{
		{"schemaVersion", map[string]any{"schemaVersion": 2}, "schemaVersion=2"},
		{"transport", map[string]any{"transport": "unix"}, `transport="unix"`},
		{"protocol", map[string]any{"protocol": "grpc"}, `protocol="grpc"`},
		{"non-loopback", map[string]any{"host": "203.0.113.9", "url": "http://203.0.113.9:4000"}, "不是回环"},
		{"userinfo-url", map[string]any{"url": "http://u:p@127.0.0.1:9"}, "不是 http://主机:端口"},
		{"https-url", map[string]any{"url": "https://127.0.0.1:9"}, "不是 http://主机:端口"},
		{"url-with-path", map[string]any{"url": "http://127.0.0.1:9/evil"}, "不是 http://主机:端口"},
		{"no-token-file", map[string]any{"authTokenFile": nil}, "没有令牌文件"},
		{"relative-token-file", map[string]any{"authTokenFile": "token"}, "不是绝对路径"},
		{"port-too-big", map[string]any{"url": "http://127.0.0.1:70000"}, "端口不对"},
		{"port-zero", map[string]any{"url": "http://127.0.0.1:0"}, "端口不对"},
		{"port-missing", map[string]any{"url": "http://127.0.0.1"}, "端口不对"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err, _ := launchFail(t, fakebridge.Scenario{Ready: tc.ready}, nil)
			if !errors.Is(err, ErrBridgeIncompat) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("想要 ErrBridgeIncompat 且含 %q：%v", tc.want, err)
			}
			if f := Classify(err); f.Category != CatNonRetriable || f.Code != CodeBridgeIncompat {
				t.Errorf("不兼容应该归为不重试的 %s：%+v", CodeBridgeIncompat, f)
			}
		})
	}
}

func TestLaunchRaisesTheBridgesOOMScoreAdj(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("oom_score_adj 只有 Linux 有")
	}
	lab := newLab(t, fakebridge.Scenario{})
	cfg := lab.config()
	cfg.OOMScoreAdj = 700
	b, err := Launch(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/oom_score_adj", b.PID()))
	if err != nil || strings.TrimSpace(string(raw)) != "700" {
		t.Errorf("内存吃紧时要先杀桥，桥的 oom_score_adj = %q（%v），想要 700", raw, err)
	}
}

func TestLaunchTokenFileProblems(t *testing.T) {
	// 每一种问题都要在拿令牌之前就被点名；不能靠「令牌不对所以握手失败」来碰巧拒绝。
	for _, tc := range []struct{ mode, want string }{
		{"missing", "不存在或读不了"},
		{"loose", "属主或权限不安全"},
		{"group", "属主或权限不安全"}, // 只有组可读（0640）也不行：令牌是登录凭据，不能让同组的人读到
		{"empty", "大小不合理"},
		{"huge", "大小不合理"},
		{"spaced", "内容不对"},
		{"symlink", "不是普通文件"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			err, _ := launchFail(t, fakebridge.Scenario{TokenMode: tc.mode}, nil)
			if !errors.Is(err, ErrBridgeIncompat) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("令牌文件问题 %s 应该是 ErrBridgeIncompat 且含 %q：%v", tc.mode, tc.want, err)
			}
		})
	}
}

func TestLaunchInlineTokenAndReadyLineNeverBuffered(t *testing.T) {
	lab := newLab(t, fakebridge.Scenario{TokenMode: "inline"})
	b := lab.launch()
	if b.Client.Token == "" || b.Info.AuthToken != b.Client.Token {
		t.Fatalf("内联令牌应该被采用")
	}
	// ready 行原文（老版本桥会内联令牌）绝不进缓冲。
	tail := b.StderrTail(100)
	if strings.Contains(tail, b.Client.Token) || strings.Contains(tail, "ready") {
		t.Errorf("ready 行不应该出现在输出缓冲里：%q", tail)
	}
}

func TestLaunchUnauthenticated(t *testing.T) {
	err, _ := launchFail(t, fakebridge.Scenario{TokenMode: "inline", Ready: map[string]any{"authToken": "definitely-wrong-token-value"}}, nil)
	if !errors.Is(err, ErrBridgeIncompat) || !strings.Contains(err.Error(), "拒绝了它自己给出的令牌") {
		t.Fatalf("令牌被拒应该是 ErrBridgeIncompat：%v", err)
	}
	if strings.Contains(err.Error(), "definitely-wrong-token-value") {
		t.Errorf("错误里泄漏了令牌：%v", err)
	}
}

func TestLaunchProtocolAndCapabilityGate(t *testing.T) {
	t.Run("protocol-mismatch", func(t *testing.T) {
		err, _ := launchFail(t, fakebridge.Scenario{Protocol: "sdk.v2"}, nil)
		if !errors.Is(err, ErrBridgeIncompat) || !strings.Contains(err.Error(), "协议版本") {
			t.Fatalf("协议不符应该拒绝：%v", err)
		}
	})
	t.Run("missing-capabilities", func(t *testing.T) {
		err, _ := launchFail(t, fakebridge.Scenario{Capabilities: []string{"agent.create"}}, nil)
		if !errors.Is(err, ErrBridgeIncompat) || !strings.Contains(err.Error(), "agent.resume") {
			t.Fatalf("缺能力应该拒绝并点名：%v", err)
		}
	})
	t.Run("empty-capabilities-allowed", func(t *testing.T) {
		lab := newLab(t, fakebridge.Scenario{Capabilities: []string{"-"}})
		b := lab.launch()
		if len(b.Version.Capabilities) != 0 {
			t.Errorf("应该是空能力清单：%v", b.Version.Capabilities)
		}
	})
}

func TestLaunchBinaryChecks(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("not executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(dir, "broken")
	if err := os.WriteFile(broken, []byte("#!/nonexistent/interpreter\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, bin, want string }{
		{"empty", "", "没有指定桥的位置"},
		{"nonexistent", filepath.Join(dir, "nope"), "nope"},
		{"directory", dir, "不是普通文件"},
		{"no-exec-bit", plain, "没有执行权限"},
		{"unrunnable", broken, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Launch(context.Background(), LaunchConfig{BinPath: tc.bin, Env: []string{"PATH=" + os.Getenv("PATH")}})
			if !errors.Is(err, ErrBridgeMissing) {
				t.Fatalf("应该是 ErrBridgeMissing：%v", err)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("错误说明应包含 %q（要在启动之前就说清楚，不能等到 exec 失败）：%v", tc.want, err)
			}
			if f := Classify(err); f.Category != CatActionRequired {
				t.Errorf("找不到桥应该归为需要人处理：%+v", f)
			}
		})
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	good := hex.EncodeToString(sum[:])
	t.Run("hash-mismatch", func(t *testing.T) {
		lab := newLab(t, fakebridge.Scenario{})
		cfg := lab.config()
		cfg.BinSHA256 = strings.Repeat("0", 64)
		_, err := Launch(context.Background(), cfg)
		if !errors.Is(err, ErrBridgeIncompat) || !strings.Contains(err.Error(), "SHA256") {
			t.Fatalf("哈希不符应该拒绝：%v", err)
		}
		if lab.first("start") != nil {
			t.Errorf("哈希不符时不应该启动桥")
		}
	})
	t.Run("hash-match", func(t *testing.T) {
		lab := newLab(t, fakebridge.Scenario{})
		cfg := lab.config()
		cfg.BinSHA256 = strings.ToUpper(good) // 不分大小写
		b, err := Launch(context.Background(), cfg)
		if err != nil {
			t.Fatalf("哈希匹配应该放行：%v", err)
		}
		_ = b.Close()
	})
}

func TestCloseEscalation(t *testing.T) {
	oldSlack, oldTerm, oldKill := shutdownSlack, termWait, killWait
	shutdownSlack, termWait, killWait = 300*time.Millisecond, 300*time.Millisecond, 3*time.Second
	t.Cleanup(func() { shutdownSlack, termWait, killWait = oldSlack, oldTerm, oldKill })

	tests := []struct {
		name string
		sc   fakebridge.Scenario
		exit string // 假桥日志里 exit 记录的原因；空串表示没有（被 SIGKILL）
	}{
		{"shutdown-rpc", fakebridge.Scenario{}, "shutdown"},
		{"sigterm", fakebridge.Scenario{IgnoreShutdown: true}, "terminated"},
		{"sigkill", fakebridge.Scenario{IgnoreShutdown: true, IgnoreSigterm: true}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lab := newLab(t, tc.sc)
			cfg := lab.config()
			cfg.ShutdownGrace = 100 * time.Millisecond
			b, err := Launch(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			pid := b.PID()
			if err := b.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if b.Alive() || !processGone(pid) {
				t.Fatalf("桥没有被关掉")
			}
			r := lab.first("exit")
			switch {
			case tc.exit == "" && r != nil:
				t.Errorf("被 SIGKILL 的桥不该留下 exit 记录：%v", r)
			case tc.exit != "" && (r == nil || r["reason"] != tc.exit):
				t.Errorf("退出原因应该是 %q：%v", tc.exit, r)
			}
		})
	}
}

// 桥起的子进程（模型要求跑的命令）和桥在同一个进程组里：Close 要一并清掉。
func TestCloseKillsWholeProcessGroup(t *testing.T) {
	sc := fakebridge.Scenario{Scripts: []fakebridge.ScriptRule{{Steps: []fakebridge.Step{
		{Spawn: []string{"sleep", "300"}}, {Hang: true},
	}}}}
	lab := newLab(t, sc)
	b := lab.launch()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var created struct {
		AgentID string `json:"agentId"`
	}
	if err := b.Client.Unary(ctx, "SdkAgentService", "CreateAgent", map[string]any{"options": map[string]any{"name": "t"}}, &created); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = b.Client.Stream(ctx, "SdkAgentService", "Send", map[string]any{"agentId": created.AgentID, "message": map[string]any{"text": "go"}},
			func(json.RawMessage) error { return nil })
	}()

	child := 0
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && child == 0 {
		if r := lab.first("spawn"); r != nil {
			f, _ := r["childPid"].(float64)
			child = int(f)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if child == 0 {
		t.Fatal("假桥没有起子进程")
	}
	if processGone(child) {
		t.Fatal("子进程应该还活着")
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if !waitProcGone(child, 5*time.Second) {
		t.Errorf("桥的子进程 %d 在 Close 之后还活着", child)
	}
}

func TestBridgeCrashIsObservable(t *testing.T) {
	sc := fakebridge.Scenario{Scripts: []fakebridge.ScriptRule{{Steps: []fakebridge.Step{{Crash: 7}}}}}
	lab := newLab(t, sc)
	b := lab.launch()
	ctx := context.Background()
	var created struct {
		AgentID string `json:"agentId"`
	}
	if err := b.Client.Unary(ctx, "SdkAgentService", "CreateAgent", map[string]any{"options": map[string]any{}}, &created); err != nil {
		t.Fatal(err)
	}
	err := b.Client.Stream(ctx, "SdkAgentService", "Send", map[string]any{"agentId": created.AgentID, "message": map[string]any{"text": "go"}},
		func(json.RawMessage) error { return nil })
	if err == nil {
		t.Fatal("桥崩溃时流应该报错")
	}
	select {
	case <-b.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("桥崩溃后 Done 应该关闭")
	}
	if b.Alive() || b.ExitErr() == nil || !strings.Contains(b.ExitErr().Error(), "exit status 7") {
		t.Errorf("退出原因不对：alive=%v err=%v", b.Alive(), b.ExitErr())
	}
	if err := b.Close(); err != nil {
		t.Errorf("崩溃后的 Close 应该是干净的：%v", err)
	}
}

// 垫片被 kill -9 时，桥必须跟着死（Linux 的 Pdeathsig）：不留孤儿桥，也就不留吃内存的 Node 进程。
func TestOrphanBridgeDiesWithLauncher(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Pdeathsig 只有 Linux 有")
	}
	lab := newLab(t, fakebridge.Scenario{})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := lab.config()
	hc, _ := json.Marshal(map[string]any{"Bin": cfg.BinPath, "Workspace": cfg.Workspace, "StateRoot": cfg.StateRoot, "Env": cfg.Env})
	hcPath := filepath.Join(lab.dir, "helper.json")
	if err := os.WriteFile(hcPath, hc, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), envAsLauncher+"=1", envHelperCfg+"="+hcPath)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	helperDone := false
	t.Cleanup(func() {
		if !helperDone {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("读不到桥的 pid：%v", err)
	}
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(line), "bridge-pid=%d", &pid); err != nil || pid <= 0 {
		t.Fatalf("桥的 pid 不对：%q", line)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) }) // 万一没死，别留着
	if processGone(pid) {
		t.Fatal("桥应该在跑")
	}
	_ = cmd.Process.Kill() // kill -9 垫片
	_, _ = cmd.Process.Wait()
	helperDone = true
	if !waitProcGone(pid, 5*time.Second) {
		t.Fatalf("垫片被杀后桥 %d 还活着（Pdeathsig 没生效）", pid)
	}
	_, _ = io.Copy(io.Discard, out)
}

func TestParseReadyRejectsNonObject(t *testing.T) {
	for _, s := range []string{"[1,2]", "{", "", "null", `"str"`} {
		if _, err := ParseReady(s); !errors.Is(err, ErrBridgeIncompat) {
			t.Errorf("ParseReady(%q) 应该是 ErrBridgeIncompat：%v", s, err)
		}
	}
	info, err := ParseReady(`{"schemaVersion":1,"serverVersion":"x","pid":7,"transport":"tcp","protocol":"connect","host":"127.0.0.1","port":8,"url":"http://127.0.0.1:8","authTokenFile":"/tmp/a","maxConcurrentAgents":4,"future":"ignored"}`)
	if err != nil || info.PID != 7 || info.Port != 8 || info.MaxConcurrentAgents != 4 || info.ServerVersion != "x" {
		t.Errorf("解析不对：%+v %v", info, err)
	}
	// 蛇形命名也认。
	info, err = ParseReady(`{"schema_version":1,"auth_token_file":"/tmp/b","max_message_bytes":9}`)
	if err != nil || info.SchemaVersion != 1 || info.AuthTokenFile != "/tmp/b" || info.MaxMessageBytes != 9 {
		t.Errorf("蛇形解析不对：%+v %v", info, err)
	}
}

func TestIsLoopbackHost(t *testing.T) {
	for h, want := range map[string]bool{
		"127.0.0.1": true, "127.5.5.5": true, "::1": true, "[::1]": true, "localhost": true, "LOCALHOST": true,
		"0.0.0.0": false, "192.168.1.5": false, "203.0.113.9": false, "example.com": false, "": false,
	} {
		if got := isLoopbackHost(h); got != want {
			t.Errorf("isLoopbackHost(%q) = %v，想要 %v", h, got, want)
		}
	}
}

func TestStateRootFor(t *testing.T) {
	a := StateRootFor("/var/lib/x", "/home/u/proj-a")
	b := StateRootFor("/var/lib/x", "/home/u/proj-b")
	if a == b {
		t.Fatal("不同工作目录必须有不同的状态目录（每个项目独立的智能体内存）")
	}
	if StateRootFor("/var/lib/x", "/home/u/proj-a/") != a || StateRootFor("/var/lib/x", "/home/u/./proj-a") != a {
		t.Error("等价路径应该落在同一个状态目录")
	}
	if !strings.HasPrefix(a, filepath.Join("/var/lib/x", "store")+string(filepath.Separator)) {
		t.Errorf("状态目录应该在 store/ 下：%s", a)
	}
}

func TestScanLinesLimitsLongLines(t *testing.T) {
	long := strings.Repeat("x", 200_000)
	input := "first\n" + long + "\n\nlast-without-newline"
	var got []string
	scanLines(strings.NewReader(input), 1000, func(s string) { got = append(got, s) })
	if len(got) != 4 {
		t.Fatalf("应该是 4 行（含空行）：%d", len(got))
	}
	if got[0] != "first" || len(got[1]) != 1000 || got[2] != "" || got[3] != "last-without-newline" {
		t.Errorf("行内容不对：%q %d %q %q", got[0], len(got[1]), got[2], got[3])
	}
}

func TestLineRingKeepsNewest(t *testing.T) {
	r := &lineRing{max: 3}
	for i := 1; i <= 5; i++ {
		r.add(fmt.Sprintf("l%d", i))
	}
	if got := r.Tail(0); got != "l3\nl4\nl5" {
		t.Errorf("环应该只留最新 3 行：%q", got)
	}
	if got := r.Tail(2); got != "l4\nl5" {
		t.Errorf("Tail(2) = %q", got)
	}
}

// 假桥的 ObserveRun 自己也要有测试：afterOffset 是「续追不重放」的前提，
// ObserveIgnoresAfterOffset 是翻译器去重兜底测试的前提（假桥若悄悄不再重放，兜底测试就空转了）。
func TestFakeBridgeObserveRunAfterOffset(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ignore bool
		after  string
		first  string
	}{
		{"不带 afterOffset：从头", false, "", "1"},
		{"afterOffset=2：从第 3 帧起", false, "2", "3"},
		{"桥不认 afterOffset：照样从头", true, "2", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc := fakebridge.Scripted(fakebridge.InitMessage(), fakebridge.AssistantMessage("a"), fakebridge.AssistantMessage("b"),
				fakebridge.ResultOf(fakebridge.ResultSpec{Text: "ab"}))
			sc.ObserveIgnoresAfterOffset = tc.ignore
			lab := newLab(t, sc)
			b := lab.launch()
			ctx := context.Background()
			var created struct {
				AgentID string `json:"agentId"`
			}
			if err := b.Client.Unary(ctx, "SdkAgentService", "CreateAgent", map[string]any{"options": map[string]any{}}, &created); err != nil {
				t.Fatal(err)
			}
			runID := ""
			err := b.Client.Stream(ctx, "SdkAgentService", "Send", map[string]any{"agentId": created.AgentID, "message": map[string]any{"text": "go"}},
				func(raw json.RawMessage) error {
					if m, err := ParseStreamMessage(raw); err == nil && m.RunID != "" {
						runID = m.RunID
					}
					return nil
				})
			if err != nil || runID == "" {
				t.Fatalf("Send 流应正常结束并带出 run id：err=%v runID=%q", err, runID)
			}
			req := map[string]any{"runId": runID}
			if tc.after != "" {
				req["afterOffset"] = tc.after
			}
			var offs []string
			err = b.Client.Stream(ctx, "SdkAgentService", "ObserveRun", req, func(raw json.RawMessage) error {
				if m, err := ParseStreamMessage(raw); err == nil && m.Offset != "" {
					offs = append(offs, m.Offset)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("ObserveRun: %v", err)
			}
			if len(offs) < 2 || offs[0] != tc.first {
				t.Fatalf("ObserveRun 的第一帧偏移应是 %s：%v", tc.first, offs)
			}
			for i := 1; i < len(offs); i++ {
				if a, b := atoiOr(offs[i-1]), atoiOr(offs[i]); b != a+1 {
					t.Errorf("偏移应逐帧加一：%v", offs)
					break
				}
			}
		})
	}
}

func atoiOr(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}
