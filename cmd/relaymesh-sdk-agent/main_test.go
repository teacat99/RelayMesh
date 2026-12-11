//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 垫片的端到端测试：垫片本身（realMain 或作为子进程）+ 真的假桥进程。
// 测试二进制有三种身份（TestMain 按环境变量切换）：普通测试、垫片、假桥。桥靠一个 shell 脚本包装——
// 脚本里 exec env <变身变量>=1 <测试二进制>，这样「垫片」的环境里不用带变身变量，它启动的桥才变身成假桥。

const (
	envAsFake = "SDKAGENT_TEST_AS_FAKE"
	envAsShim = "SDKAGENT_TEST_AS_SHIM"

	e2eKey = "key_SHIMLAB0123456789abcdefghijk"
)

func TestMain(m *testing.M) {
	switch {
	case os.Getenv(envAsFake) == "1":
		os.Exit(fakebridge.Main(os.Args[1:]))
	case os.Getenv(envAsShim) == "1":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		code := realMain(ctx, os.Args[1:], os.Environ(), os.Stdout, os.Stderr)
		stop()
		os.Exit(code)
	}
	os.Exit(m.Run())
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

type shimLab struct {
	t                                 *testing.T
	dir, ws, home, state, tmp, binDir string
	keyFile, bridge, logPath, scPath  string
}

func newShimLab(t *testing.T, sc fakebridge.Scenario) *shimLab {
	t.Helper()
	dir := t.TempDir()
	l := &shimLab{t: t, dir: dir, ws: filepath.Join(dir, "ws"), home: filepath.Join(dir, "home"), state: filepath.Join(dir, "state"),
		tmp: filepath.Join(dir, "tmp"), binDir: filepath.Join(dir, "bin")}
	for _, d := range []string{l.ws, l.home, l.tmp, l.binDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	l.keyFile = filepath.Join(dir, "api-key")
	if err := os.WriteFile(l.keyFile, []byte(e2eKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l.logPath, l.scPath = filepath.Join(dir, "fake.log"), filepath.Join(dir, "scenario.json")
	b, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.scPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l.bridge = filepath.Join(l.binDir, "cursor-sdk-bridge")
	script := "#!/bin/sh\nexec env " + envAsFake + "=1 GORACE=atexit_sleep_ms=0 " +
		fakebridge.EnvScenario + "=" + shellQuote(l.scPath) + " " + fakebridge.EnvLog + "=" + shellQuote(l.logPath) + " " + shellQuote(exe) + " \"$@\"\n"
	if err := os.WriteFile(l.bridge, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return l
}

// env 给垫片的环境：最小集合 + 一组让它开箱即用的 RELAYMESH_SDK_*；over 里的覆盖（空串表示删掉这个变量）。
func (l *shimLab) env(over map[string]string) []string {
	m := map[string]string{
		"PATH": os.Getenv("PATH"), "HOME": l.home, "TMPDIR": l.tmp, "GORACE": "atexit_sleep_ms=0",
		"RELAYMESH_SDK_STATE_DIR": l.state, "RELAYMESH_SDK_BRIDGE_BIN": l.bridge,
		"RELAYMESH_SDK_KEY_FILE": l.keyFile, "RELAYMESH_SDK_MODEL": "composer-2",
		// 测试默认不碰网络：不核对 Max（真实公开目录在 https://api.cursor.com，测试用的 Key 是假的也不该发过去），
		// 地址也指向一个没人听的回环端口——万一某个测试把核对打开却忘了换地址，只会得到「连接被拒」。
		// 要测核对本身的用例自己覆盖这两个变量（RELAYMESH_SDK_MAX_CHECK 覆盖成空串 = 删掉 = 用命令行默认 strict）。
		"RELAYMESH_SDK_MAX_CHECK": "off", "RELAYMESH_SDK_BACKEND_URL": "http://127.0.0.1:1",
	}
	for k, v := range over {
		if v == "" {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	var out []string
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

// hub 拼出与 Hub 一致的命令行。
func (l *shimLab) hub(prompt string, extra ...string) []string {
	args := []string{"-p"}
	args = append(args, extra...)
	return append(args, "--approve-mcps", "--trust", "--model", "composer-2", "--force", "--workspace", l.ws, "--output-format", "stream-json", prompt)
}

// inproc 在本进程里跑 realMain。
func (l *shimLab) inproc(args []string, over map[string]string) (int, string, string) {
	l.t.Helper()
	var out, errb syncBuf
	done := make(chan int, 1)
	go func() { done <- realMain(context.Background(), args, l.env(over), &out, &errb) }()
	select {
	case c := <-done:
		return c, out.String(), errb.String()
	case <-time.After(90 * time.Second):
		l.t.Fatalf("realMain 90 秒没有返回\nstdout:\n%s\nstderr:\n%s", out.String(), errb.String())
		return -1, "", ""
	}
}

type shimProc struct {
	cmd       *exec.Cmd
	out, errb *syncBuf
	done      chan struct{}
	code      int
}

// spawn 把测试二进制当垫片起成子进程（真正的进程边界：退出码、信号、命令行）。
func (l *shimLab) spawn(args []string, over map[string]string) *shimProc {
	l.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		l.t.Fatal(err)
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(l.env(over), envAsShim+"=1")
	p := &shimProc{cmd: cmd, out: &syncBuf{}, errb: &syncBuf{}, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = p.out, p.errb
	if err := cmd.Start(); err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	})
	go func() {
		err := cmd.Wait()
		var ee *exec.ExitError
		switch {
		case err == nil:
			p.code = 0
		case errors.As(err, &ee):
			p.code = ee.ExitCode()
		default:
			p.code = -1
		}
		close(p.done)
	}()
	return p
}

func (p *shimProc) wait(t *testing.T, d time.Duration) int {
	t.Helper()
	select {
	case <-p.done:
		return p.code
	case <-time.After(d):
		_ = p.cmd.Process.Kill()
		t.Fatalf("垫片 %s 内没有退出\nstdout:\n%s\nstderr:\n%s", d, p.out.String(), p.errb.String())
		return -1
	}
}

func (l *shimLab) records() []map[string]any {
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

func (l *shimLab) rpc(method string) []map[string]any {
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

func (l *shimLab) first(kind string) map[string]any {
	for _, r := range l.records() {
		if r["kind"] == kind {
			return r
		}
	}
	return nil
}

func (l *shimLab) bridgesGone() {
	l.t.Helper()
	for _, r := range l.records() {
		if r["kind"] != "start" {
			continue
		}
		pid, _ := r["pid"].(float64)
		deadline := time.Now().Add(5 * time.Second)
		for pidAlive(int(pid)) && time.Now().Before(deadline) {
			time.Sleep(25 * time.Millisecond)
		}
		if pidAlive(int(pid)) {
			l.t.Errorf("桥进程 %d 还活着", int(pid))
		}
	}
}

// pidAlive：进程存在且不是僵尸。
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return false
		}
		s := string(b)
		i := strings.LastIndexByte(s, ')')
		return i >= 0 && i+2 < len(s) && s[i+2] != 'Z' && s[i+2] != 'X'
	}
	return syscall.Kill(pid, 0) == nil
}

func jsonLines(t *testing.T, s string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for i, ln := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		if ln == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("stdout 第 %d 行不是合法 JSON：%q", i+1, ln)
		}
		out = append(out, m)
	}
	return out
}

func lastLine(s string) string {
	s = strings.TrimRight(s, "\n")
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// assertKeyAbsent 在输出与目录树里找 Key 的任一写法；skip 里的文件（Key 文件本身、含机密的场景）除外。
func assertKeyAbsent(t *testing.T, key string, texts map[string]string, root string, skip ...string) {
	t.Helper()
	for name, s := range texts {
		if strings.Contains(s, key) {
			t.Errorf("Key 出现在 %s 里：\n%s", name, s)
		}
	}
	skipSet := map[string]bool{}
	for _, s := range skip {
		skipSet[s] = true
	}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || skipSet[path] || !d.Type().IsRegular() {
			return nil
		}
		if b, rerr := os.ReadFile(path); rerr == nil && bytes.Contains(b, []byte(key)) {
			t.Errorf("Key 出现在文件 %s 里", path)
		}
		return nil
	})
}

// ---------- 测试 ----------

func TestShimRunsLikeHubDoesAndNeverLeaksKey(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	prompt := "改一下 \"README\"\n并且别动 $HOME 'x'"
	args := lab.hub(prompt)
	p := lab.spawn(args, nil)
	if code := p.wait(t, 60*time.Second); code != 0 {
		t.Fatalf("退出码 = %d\nstderr:\n%s", code, p.errb.String())
	}
	lines := jsonLines(t, p.out.String())
	if len(lines) != 3 || lines[0]["subtype"] != "init" || lines[2]["type"] != "result" || lines[2]["subtype"] != "success" {
		t.Fatalf("stdout 应是 init / assistant / result：\n%s", p.out.String())
	}
	create := lab.rpc("SdkAgentService/CreateAgent")
	if len(create) != 1 {
		t.Fatalf("应创建一个智能体")
	}
	opts, _ := create[0]["options"].(map[string]any)
	model, _ := opts["model"].(map[string]any)
	params, _ := model["params"].([]any)
	if model["id"] != "composer-2" || len(params) != 1 {
		t.Errorf("默认应关闭 Max：%v", model)
	}
	if !strings.Contains(fmt.Sprint(opts["disallowedTools"]), "task") {
		t.Errorf("应禁用子 Agent：%v", opts["disallowedTools"])
	}
	start := lab.first("start")
	if start["keyInEnv"] != false {
		t.Errorf("默认不该把 Key 放进桥的环境（模型跑的命令会继承桥的环境）：%v", start)
	}
	if got, _ := opts["apiKey"].(string); got != fmt.Sprintf("<set len=%d>", len(e2eKey)) {
		t.Errorf("Key 应经 apiKey 选项交给桥：%q", got)
	}
	argv, _ := start["args"].([]any)
	for _, a := range argv {
		if s, _ := a.(string); strings.Contains(s, e2eKey) {
			t.Errorf("桥的命令行里出现了 Key：%v", argv)
		}
	}
	assertKeyAbsent(t, e2eKey, map[string]string{
		"垫片的命令行": strings.Join(args, "\x00"), "stdout": p.out.String(), "stderr": p.errb.String(),
	}, lab.dir, lab.keyFile, lab.scPath)
	lab.bridgesGone()
}

func TestShimExitCodes(t *testing.T) {
	t.Run("version 退出码 0", func(t *testing.T) {
		lab := newShimLab(t, fakebridge.Scenario{})
		p := lab.spawn([]string{"version"}, nil)
		if code := p.wait(t, 30*time.Second); code != 0 || !strings.Contains(p.out.String(), "relaymesh-sdk-agent") {
			t.Errorf("code=%d stdout=%q", code, p.out.String())
		}
	})
	t.Run("不认识的参数退出码 2", func(t *testing.T) {
		lab := newShimLab(t, fakebridge.Scenario{})
		p := lab.spawn(lab.hub("hi", "--sandbox"), nil)
		if code := p.wait(t, 30*time.Second); code != 2 {
			t.Fatalf("退出码 = %d，想要 2", code)
		}
		if got := lastLine(p.errb.String()); !strings.HasPrefix(got, "NonRetriableError: [invalid_argument] ") {
			t.Errorf("stderr 末行 = %q", got)
		}
		if p.out.String() != "" || lab.first("start") != nil {
			t.Errorf("参数错误时不该有输出，也不该启动桥")
		}
	})
	t.Run("没有 Key 退出码 1", func(t *testing.T) {
		lab := newShimLab(t, fakebridge.Scenario{})
		p := lab.spawn(lab.hub("hi"), map[string]string{"RELAYMESH_SDK_KEY_FILE": ""})
		if code := p.wait(t, 30*time.Second); code != 1 {
			t.Fatalf("退出码 = %d，想要 1\n%s", code, p.errb.String())
		}
		if got := lastLine(p.errb.String()); !strings.HasPrefix(got, "ActionRequiredError: [unauthenticated] ") {
			t.Errorf("stderr 末行 = %q", got)
		}
		if lab.first("start") != nil {
			t.Errorf("没有 Key 不该启动桥")
		}
	})
	t.Run("运行失败退出码 1 且末行可被 Hub 分类", func(t *testing.T) {
		lab := newShimLab(t, fakebridge.Scripted(fakebridge.InitMessage(),
			fakebridge.ResultOf(fakebridge.ResultSpec{Status: "ERROR", ErrorCode: "RATE_LIMIT_EXCEEDED", ErrorMessage: "slow down"})))
		p := lab.spawn(lab.hub("hi"), nil)
		if code := p.wait(t, 60*time.Second); code != 1 {
			t.Fatalf("退出码 = %d，想要 1\n%s", code, p.errb.String())
		}
		if got := lastLine(p.errb.String()); !strings.HasPrefix(got, "RetriableError: [resource_exhausted] ") || !strings.Contains(got, "slow down") {
			t.Errorf("stderr 末行 = %q", got)
		}
	})
}

func TestShimSIGTERMCancelsTheRun(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scripted(fakebridge.InitMessage(), fakebridge.AssistantMessage("working"),
		fakebridge.Step{WaitCancel: true}, fakebridge.ResultOf(fakebridge.ResultSpec{Status: "CANCELLED"})))
	args := lab.hub("hi")
	p := lab.spawn(args, nil)
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(p.out.String(), "working") {
		if time.Now().After(deadline) {
			t.Fatalf("垫片没有产出 working\nstderr:\n%s", p.errb.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 运行中：垫片与桥的命令行里都不能有 Key（Linux 上看 /proc）。
	if runtime.GOOS == "linux" {
		pids := []int{p.cmd.Process.Pid}
		if s := lab.first("start"); s != nil {
			if pid, ok := s["pid"].(float64); ok {
				pids = append(pids, int(pid))
			}
		}
		for _, pid := range pids {
			b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
			if err == nil && bytes.Contains(b, []byte(e2eKey)) {
				t.Errorf("进程 %d 的命令行里有 Key", pid)
			}
		}
	}

	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := p.wait(t, 30*time.Second); code != 130 {
		t.Fatalf("SIGTERM 之后退出码 = %d，想要 130\nstderr:\n%s", code, p.errb.String())
	}
	lines := jsonLines(t, p.out.String())
	if res := lines[len(lines)-1]; res["type"] != "result" || res["subtype"] != "cancelled" {
		t.Errorf("result 行应是 cancelled：%v", res)
	}
	if strings.Contains(p.errb.String(), "RetriableError") || strings.Contains(p.errb.String(), "NonRetriableError") ||
		strings.Contains(p.errb.String(), "ActionRequiredError") {
		t.Errorf("取消不该有错误行：\n%s", p.errb.String())
	}
	if len(lab.rpc("SdkAgentService/CancelRun")) != 1 {
		t.Errorf("应发一次 CancelRun")
	}
	lab.bridgesGone()
}

// 内存上限（MB）一路换算成 KB 交给看门狗：1 MB 的上限必然被超过，桥进程组会被取消，说明里的数字是原样的 1 MB。
func TestShimMemoryLimitCancelsRunAndExplainsUnits(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("内存看门狗只在 Linux 上按进程组统计")
	}
	lab := newShimLab(t, fakebridge.Scripted(fakebridge.InitMessage(), fakebridge.AssistantMessage("working"),
		fakebridge.Step{WaitCancel: true}, fakebridge.ResultOf(fakebridge.ResultSpec{Status: "CANCELLED"})))
	code, out, errs := lab.inproc(lab.hub("hi"), map[string]string{"RELAYMESH_SDK_RSS_LIMIT_MB": "1"})
	if code != 1 {
		t.Fatalf("退出码 = %d，想要 1\nstderr:\n%s", code, errs)
	}
	got := lastLine(errs)
	if !strings.HasPrefix(got, "RetriableError: [local_memory_limit] ") || !strings.Contains(got, "超过上限 1 MB") {
		t.Errorf("stderr 末行 = %q", got)
	}
	lines := jsonLines(t, out)
	if res := lines[len(lines)-1]; res["type"] != "result" || res["subtype"] != "error" {
		t.Errorf("内存超限的 result 应是 error 而不是 cancelled：%v", res)
	}
	lab.bridgesGone()
}

func TestShimModelsHelpAndVersion(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	code, out, errs := lab.inproc([]string{"models", "--workspace", lab.ws}, nil)
	if code != 0 {
		t.Fatalf("models 退出码 = %d\n%s", code, errs)
	}
	for _, want := range []string{"composer-2", "[Max]", "plain-model"} {
		if !strings.Contains(out, want) {
			t.Errorf("models 输出应包含 %q：\n%s", want, out)
		}
	}
	if strings.Contains(out, e2eKey) || strings.Contains(errs, e2eKey) {
		t.Errorf("models 输出里有 Key")
	}
	lab.bridgesGone()

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--help"}, "退出码"},
		{[]string{"help"}, "不认识的参数一律退出码 2"},
		{[]string{"version"}, "实验版"},
		{[]string{"--version"}, "协议：sdk.v1"},
	} {
		code, out, _ := lab.inproc(tc.args, map[string]string{"RELAYMESH_SDK_KEY_FILE": ""})
		if code != 0 || !strings.Contains(out, tc.want) {
			t.Errorf("%v：code=%d out=%q，应包含 %q", tc.args, code, out, tc.want)
		}
	}
}

func TestShimSettingsReachTheBridge(t *testing.T) {
	maxParam := func(lab *shimLab) string {
		create := lab.rpc("SdkAgentService/CreateAgent")
		if len(create) == 0 {
			t.Fatalf("没有 CreateAgent 请求")
		}
		model, _ := create[len(create)-1]["options"].(map[string]any)["model"].(map[string]any)
		for _, p := range model["params"].([]any) {
			if pm := p.(map[string]any); pm["id"] == "max" {
				return fmt.Sprint(pm["value"])
			}
		}
		return ""
	}
	t.Run("环境变量打开 Max，命令行再关掉", func(t *testing.T) {
		lab := newShimLab(t, fakebridge.Scenario{})
		if code, _, errs := lab.inproc(lab.hub("hi"), map[string]string{"RELAYMESH_SDK_MAX": "on"}); code != 0 {
			t.Fatalf("code=%d\n%s", code, errs)
		}
		if got := maxParam(lab); got != "true" {
			t.Errorf("RELAYMESH_SDK_MAX=on 应打开 Max：%q", got)
		}
		if code, _, errs := lab.inproc(lab.hub("hi", "--max", "off"), map[string]string{"RELAYMESH_SDK_MAX": "on"}); code != 0 {
			t.Fatalf("code=%d\n%s", code, errs)
		}
		if got := maxParam(lab); got != "false" {
			t.Errorf("--max off 应覆盖环境变量：%q", got)
		}
	})
	t.Run("RELAYMESH_SDK_KEY_IN_ENV=on 才把 Key 放进桥的环境，Key 仍经 apiKey 选项传", func(t *testing.T) {
		lab := newShimLab(t, fakebridge.Scenario{})
		if code, _, errs := lab.inproc(lab.hub("hi"), map[string]string{"RELAYMESH_SDK_KEY_IN_ENV": "on"}); code != 0 {
			t.Fatalf("code=%d\n%s", code, errs)
		}
		if s := lab.first("start"); s["keyInEnv"] != true || s["keyLen"] != float64(len(e2eKey)) {
			t.Errorf("on 时桥的环境里应有 Key（长度 %d）：%v", len(e2eKey), s)
		}
		body := lab.rpc("SdkCursorService/ListModels")[0]
		if got, _ := body["options"].(map[string]any)["apiKey"].(string); got != fmt.Sprintf("<set len=%d>", len(e2eKey)) {
			t.Errorf("Key 仍应通过 apiKey 选项传给桥：%q", got)
		}
	})
	t.Run("CURSOR_API_KEY 在没有文件时被采用，文件优先", func(t *testing.T) {
		lab := newShimLab(t, fakebridge.Scenario{})
		envKey := "key_FROMENVIRONMENT0123456789abcdefghijklmnop"
		if code, _, errs := lab.inproc(lab.hub("hi"), map[string]string{"RELAYMESH_SDK_KEY_FILE": "", "CURSOR_API_KEY": envKey}); code != 0 {
			t.Fatalf("code=%d\n%s", code, errs)
		}
		// Key 默认不放进桥的环境，所以看请求里的 apiKey 选项（假桥只记长度）：采用的是哪一把 Key，长度对得上就是它。
		keyLenSent := func() string {
			reqs := lab.rpc("SdkCursorService/ListModels")
			if len(reqs) == 0 {
				t.Fatalf("没有 ListModels 请求")
			}
			got, _ := reqs[0]["options"].(map[string]any)["apiKey"].(string)
			return got
		}
		if got := keyLenSent(); got != fmt.Sprintf("<set len=%d>", len(envKey)) {
			t.Errorf("应采用环境变量里的 Key：%q（想要长度 %d）", got, len(envKey))
		}
		_ = os.Remove(lab.logPath)
		if code, _, errs := lab.inproc(lab.hub("hi"), map[string]string{"CURSOR_API_KEY": envKey}); code != 0 {
			t.Fatalf("code=%d\n%s", code, errs)
		}
		if got := keyLenSent(); got != fmt.Sprintf("<set len=%d>", len(e2eKey)) {
			t.Errorf("文件应优先于环境变量：%q（想要长度 %d）", got, len(e2eKey))
		}
	})
}

func TestShimBridgeLocation(t *testing.T) {
	t.Run("没有指定也不在 PATH 里：说清楚缺什么", func(t *testing.T) {
		lab := newShimLab(t, fakebridge.Scenario{})
		t.Setenv("PATH", lab.binDir+"-nonexistent")
		code, _, errs := lab.inproc(lab.hub("hi"), map[string]string{"RELAYMESH_SDK_BRIDGE_BIN": "", "PATH": "/nonexistent-path"})
		if code != 1 {
			t.Fatalf("退出码 = %d", code)
		}
		if got := lastLine(errs); !strings.HasPrefix(got, "ActionRequiredError: [bridge_missing] ") || !strings.Contains(got, "RELAYMESH_SDK_BRIDGE_BIN") {
			t.Errorf("stderr 末行 = %q", got)
		}
	})
	t.Run("在 PATH 里找到 cursor-sdk-bridge", func(t *testing.T) {
		lab := newShimLab(t, fakebridge.Scenario{})
		t.Setenv("PATH", lab.binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		code, _, errs := lab.inproc(lab.hub("hi"), map[string]string{"RELAYMESH_SDK_BRIDGE_BIN": ""})
		if code != 0 {
			t.Fatalf("退出码 = %d\n%s", code, errs)
		}
	})
	t.Run("相对路径的桥按当前目录转成绝对路径", func(t *testing.T) {
		lab := newShimLab(t, fakebridge.Scenario{})
		// 当前目录换成放桥的目录、用 ./ 开头的相对路径：桥是在工作目录里被启动的，相对路径不转成绝对就会找不到。
		t.Chdir(lab.binDir)
		code, _, errs := lab.inproc(lab.hub("hi"), map[string]string{"RELAYMESH_SDK_BRIDGE_BIN": "./cursor-sdk-bridge"})
		if code != 0 {
			t.Fatalf("退出码 = %d\n%s", code, errs)
		}
	})
}

func TestShimConfigErrorExitsWithUsageCode(t *testing.T) {
	// 取不到当前目录（被删了）、又给了相对路径的桥：这是配置错误，退出码 2（用法），不是 1（运行失败）。
	lab := newShimLab(t, fakebridge.Scenario{})
	gone := filepath.Join(lab.dir, "gone")
	if err := os.Mkdir(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Skipf("删不掉当前目录：%v", err)
	}
	if _, err := os.Getwd(); err == nil {
		t.Skip("本平台删掉当前目录之后仍然取得到当前目录")
	}
	code, out, errs := lab.inproc(lab.hub("hi"), map[string]string{"RELAYMESH_SDK_BRIDGE_BIN": "./relative-bridge"})
	if code != 2 {
		t.Fatalf("退出码 = %d，想要 2\n%s", code, errs)
	}
	if got := lastLine(errs); !strings.HasPrefix(got, "NonRetriableError: [invalid_argument] ") {
		t.Errorf("stderr 末行 = %q", got)
	}
	if out != "" || lab.first("start") != nil {
		t.Errorf("配置错误时不该有输出，也不该启动桥")
	}
}

func TestShimBadKeyFileExplainsAndStartsNothing(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	if err := os.Chmod(lab.keyFile, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := lab.inproc(lab.hub("hi"), map[string]string{"CURSOR_API_KEY": "key_SHOULDNOTBEUSEDinstead0123456789"})
	if code != 1 || out != "" {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if got := lastLine(errs); !strings.HasPrefix(got, "ActionRequiredError: [") || !strings.Contains(got, "chmod 600") || strings.Contains(got, e2eKey) {
		t.Errorf("stderr 末行 = %q", got)
	}
	if lab.first("start") != nil {
		t.Errorf("Key 文件不安全时不该启动桥，更不能退回环境变量里的 Key")
	}
}
