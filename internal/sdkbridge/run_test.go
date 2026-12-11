//go:build unix

package sdkbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 这一组测试把 Run 当成「垫片」整个跑起来：真的启动一个假桥进程（测试二进制自己）、说真的 Connect 协议，
// 断言的是垫片对外的全部可观察行为——stdout 的每一行、stderr 的末行、退出码、发给桥的每个请求体、桥进程的下场。

const (
	mListModels = "SdkCursorService/ListModels"
	mCreate     = "SdkAgentService/CreateAgent"
	mResume     = "SdkAgentService/ResumeAgent"
	mSend       = "SdkAgentService/Send"
	mObserve    = "SdkAgentService/ObserveRun"
	mCancel     = "SdkAgentService/CancelRun"
	mClose      = "SdkAgentService/CloseAgent"
	mList       = "SdkAgentService/ListAgents"
	mShutdown   = "SdkBridgeControlService/Shutdown"

	testKey = "key_RUNLAB0123456789abcdefghij"
)

// syncBuf 是并发安全的缓冲区：Run 在它自己的 goroutine 里写，测试在轮询里读。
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

// runLab 在 fakeLab 之上多了垫片自己的状态目录与输出缓冲。
type runLab struct {
	*fakeLab
	shimState string
	out, errb *syncBuf
}

func newRunLab(t *testing.T, sc fakebridge.Scenario) *runLab {
	t.Helper()
	l := &runLab{fakeLab: newLab(t, sc), out: &syncBuf{}, errb: &syncBuf{}}
	l.shimState = filepath.Join(l.dir, "shim-state")
	if err := os.MkdirAll(l.shimState, 0o700); err != nil {
		t.Fatal(err)
	}
	return l
}

// cfg 给出一份能直接跑的配置：桥是测试二进制自己（靠环境变量变身成假桥），环境只透传变身与场景需要的几个变量。
func (l *runLab) cfg(prompt string) RunConfig {
	lc := l.fakeLab.config()
	return RunConfig{
		Prompt: prompt, Workspace: l.ws, Model: "composer-2", APIKey: testKey, KeyInEnv: true,
		PassEnv:   []string{envAsFake, fakebridge.EnvScenario, fakebridge.EnvLog, "GORACE"},
		BaseEnv:   lc.Env,
		Home:      l.home,
		Getenv:    func(string) string { return "" },
		BridgeBin: lc.BinPath, StateDir: l.shimState,
		StartTimeout: 15 * time.Second, ShutdownGrace: time.Second,
		CancelDrain: 5 * time.Second, WatchEvery: 40 * time.Millisecond,
		Stdout: l.out, Stderr: l.errb,
	}
}

func (l *runLab) run(prompt string) int { return l.runCfg(l.cfg(prompt)) }

func (l *runLab) runCfg(cfg RunConfig) int { return l.runCtx(context.Background(), cfg) }

// runCtx 跑一次并等它返回；90 秒还不返回就当作挂死，直接让测试失败（并留下 goroutine 现场给 -timeout 的转储）。
func (l *runLab) runCtx(ctx context.Context, cfg RunConfig) int {
	l.t.Helper()
	done := make(chan int, 1)
	go func() { done <- Run(ctx, cfg) }()
	select {
	case c := <-done:
		return c
	case <-time.After(90 * time.Second):
		l.t.Fatalf("Run 90 秒没有返回\nstdout:\n%s\nstderr:\n%s", l.out.String(), l.errb.String())
		return -1
	}
}

// methods 按顺序返回桥收到的 RPC 方法名（去掉握手用的 Ping / GetVersion）。
func (l *runLab) methods() []string {
	var out []string
	for _, r := range l.records() {
		if r["kind"] != "rpc" {
			continue
		}
		m, _ := r["method"].(string)
		if strings.HasSuffix(m, "/Ping") || strings.HasSuffix(m, "/GetVersion") {
			continue
		}
		out = append(out, m)
	}
	return out
}

func (l *runLab) count(method string) int {
	n := 0
	for _, m := range l.methods() {
		if m == method {
			n++
		}
	}
	return n
}

// assertBridgesGone：每个启动过的桥进程都已经没了（Run 返回之前一定收拾干净）。
func (l *runLab) assertBridgesGone() {
	l.t.Helper()
	for _, r := range l.records() {
		if r["kind"] != "start" {
			continue
		}
		pid, _ := r["pid"].(float64)
		if pid > 0 && !waitProcGone(int(pid), 5*time.Second) {
			l.t.Errorf("桥进程 %d 在 Run 返回之后还活着", int(pid))
		}
	}
}

func (l *runLab) assertNoBridgeStarted() {
	l.t.Helper()
	if l.first("start") != nil {
		l.t.Errorf("不该启动桥，但假桥的日志里有 start 记录")
	}
}

// ---------- 小工具 ----------

// dig 沿着路径取嵌套值；任何一层不是对象就返回 nil。
func dig(v any, path ...string) any {
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

func digStr(v any, path ...string) string {
	s, _ := dig(v, path...).(string)
	return s
}

// parseLines 把 stdout 解成 JSON 行；任何一行不是 JSON 对象、没有 type、或是空行都算失败。
func parseLines(t *testing.T, s string) []map[string]any {
	t.Helper()
	if s == "" {
		return nil
	}
	if !strings.HasSuffix(s, "\n") {
		t.Errorf("stdout 的最后一行没有换行：%q", s[max(0, len(s)-80):])
	}
	var out []map[string]any
	for i, ln := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		if strings.TrimSpace(ln) == "" {
			t.Errorf("stdout 第 %d 行是空行", i+1)
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("stdout 第 %d 行不是合法 JSON：%q（%v）", i+1, ln, err)
		}
		if _, ok := m["type"].(string); !ok {
			t.Errorf("stdout 第 %d 行没有 type：%s", i+1, ln)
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

var errLineRe = regexp.MustCompile(`(?m)^(RetriableError|ActionRequiredError|NonRetriableError):`)

func assertNoErrorLine(t *testing.T, stderr string) {
	t.Helper()
	if errLineRe.MatchString(stderr) {
		t.Errorf("成功 / 取消的运行不该有错误行，stderr：\n%s", stderr)
	}
}

// wantErrorLine 断言 stderr 末行以 prefix 开头（形如 "RetriableError: [unavailable]"）并包含 contains。
func wantErrorLine(t *testing.T, stderr, prefix string, contains ...string) {
	t.Helper()
	last := lastLine(stderr)
	if !strings.HasPrefix(last, prefix) {
		t.Errorf("stderr 末行 = %q，想要以 %q 开头\n完整 stderr：\n%s", last, prefix, stderr)
	}
	for _, c := range contains {
		if !strings.Contains(last, c) {
			t.Errorf("stderr 末行 %q 应包含 %q", last, c)
		}
	}
}

// initSession 取 stdout 第一行 system/init 的 session_id。
func initSession(t *testing.T, out string) string {
	t.Helper()
	lines := parseLines(t, out)
	if len(lines) == 0 || lines[0]["type"] != "system" || lines[0]["subtype"] != "init" {
		t.Fatalf("stdout 第一行应是 system/init：%s", out)
	}
	id, _ := lines[0]["session_id"].(string)
	if id == "" {
		t.Fatalf("init 行没有 session_id：%s", out)
	}
	return id
}

func resultLine(t *testing.T, out string) map[string]any {
	t.Helper()
	lines := parseLines(t, out)
	if len(lines) == 0 || lines[len(lines)-1]["type"] != "result" {
		t.Fatalf("stdout 最后一行应是 result：%s", out)
	}
	return lines[len(lines)-1]
}

// ---------- 场景里常用的消息 ----------

// 场景搭建的小工具在 fakebridge 包里（cmd 的测试与 e2e 也用）；这里只是缩短名字。
func sdkEmit(typ string, msg map[string]any) fakebridge.Step { return fakebridge.SDKMessage(typ, msg) }
func initStep() fakebridge.Step                              { return fakebridge.InitMessage() }
func assistantStep(text string) fakebridge.Step              { return fakebridge.AssistantMessage(text) }
func scripted(steps ...fakebridge.Step) fakebridge.Scenario  { return fakebridge.Scripted(steps...) }
func resultStep(spec fakebridge.ResultSpec) fakebridge.Step  { return fakebridge.ResultOf(spec) }

// ---------- 成功路径 ----------

func TestRunSuccessEndToEnd(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	prompt := "修复 \"引号\" 与\n换行 \\ 反斜杠 ${HOME} $(rm -rf /) 'q' <tag> 😀 --help"
	cfg := lab.cfg(prompt)
	cfg.RSSLimitKB = 4 << 20 // 4 GB：远高于假桥的常驻内存，不该误触发看门狗
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\nstderr:\n%s", code, lab.errb.String())
	}
	out, errs := lab.out.String(), lab.errb.String()

	// stdout：init → assistant（提示词原样回显）→ result，全是合法 JSON，session_id 一致。
	lines := parseLines(t, out)
	if len(lines) != 3 {
		t.Fatalf("stdout 应有 init / assistant / result 三行，实际 %d 行：\n%s", len(lines), out)
	}
	agent := initSession(t, out)
	if lines[0]["model"] != "composer-2" || lines[0]["cwd"] != lab.ws {
		t.Errorf("init 行的 model / cwd 不对：%v", lines[0])
	}
	blocks, _ := dig(lines[1], "message", "content").([]any)
	if lines[1]["type"] != "assistant" || len(blocks) != 1 || digStr(blocks[0], "text") != prompt {
		t.Errorf("assistant 行应原样回显提示词（含引号 / 换行 / 反斜杠 / $ / emoji），得到 %v", lines[1])
	}
	res := lines[2]
	if res["subtype"] != "success" || res["is_error"] != false || res["result"] != prompt {
		t.Errorf("result 行不对：%v", res)
	}
	for i, l := range lines {
		if l["session_id"] != agent {
			t.Errorf("第 %d 行的 session_id = %v，想要 %s", i+1, l["session_id"], agent)
		}
	}

	// stderr：没有错误行；Linux 上有内存峰值诊断。
	assertNoErrorLine(t, errs)
	if runtime.GOOS == "linux" && !strings.Contains(errs, "桥进程组内存峰值") {
		t.Errorf("stderr 应有内存峰值诊断：\n%s", errs)
	}

	// 请求序列与请求体。
	want := []string{mListModels, mCreate, mSend, mClose, mShutdown}
	if got := lab.methods(); !reflect.DeepEqual(got, want) {
		t.Fatalf("桥收到的请求序列 = %v，想要 %v", got, want)
	}
	maskedKey := fmt.Sprintf("<set len=%d>", len(testKey))
	if got := digStr(lab.rpcBodies(mListModels)[0], "options", "apiKey"); got != maskedKey {
		t.Errorf("ListModels 的 apiKey = %q，想要 %q", got, maskedKey)
	}
	create := lab.rpcBodies(mCreate)[0]
	opts, _ := dig(create, "options").(map[string]any)
	keys := make([]string, 0, len(opts))
	for k := range opts {
		keys = append(keys, k)
	}
	wantKeys := map[string]bool{"model": true, "local": true, "disallowedTools": true, "apiKey": true}
	for _, k := range keys {
		if !wantKeys[k] {
			t.Errorf("CreateAgent 的 options 里不该有 %q（agents / settingSources / mode / tools 都不能传）", k)
		}
	}
	if len(opts) != len(wantKeys) {
		t.Errorf("CreateAgent 的 options 键 = %v，想要 %v", keys, wantKeys)
	}
	if !reflect.DeepEqual(dig(opts, "model"), map[string]any{"id": "composer-2", "params": []any{map[string]any{"id": "max", "value": "false"}}}) {
		t.Errorf("model 选项不对（Max 必须显式关闭）：%v", dig(opts, "model"))
	}
	local, _ := dig(opts, "local").(map[string]any)
	if len(local) != 1 || !reflect.DeepEqual(local["cwd"], []any{lab.ws}) {
		t.Errorf("local 只该有 cwd=[工作目录]（不能开 settingSources / 沙箱 / 自定义存储）：%v", local)
	}
	if !reflect.DeepEqual(opts["disallowedTools"], []any{"task"}) {
		t.Errorf("disallowedTools = %v，想要 [task]（禁用子 Agent）", opts["disallowedTools"])
	}
	if opts["apiKey"] != maskedKey {
		t.Errorf("apiKey 选项 = %v", opts["apiKey"])
	}
	send := lab.rpcBodies(mSend)[0]
	if send["agentId"] != agent || digStr(send, "message", "text") != prompt {
		t.Errorf("Send 的请求体不对：%v", send)
	}
	if lab.rpcBodies(mClose)[0]["agentId"] != agent {
		t.Errorf("CloseAgent 应带上这个智能体")
	}

	// 桥：拿到了 Key（环境里一份）、优雅退出、进程已经没了。
	start := lab.first("start")
	if start["keyInEnv"] != true || start["keyLen"] != float64(len(testKey)) {
		t.Errorf("桥的环境应带 CURSOR_API_KEY：%v", start)
	}
	if ex := lab.first("exit"); ex == nil || ex["reason"] != "shutdown" {
		t.Errorf("桥应该是被 Shutdown 请求优雅关掉的：%v", ex)
	}
	lab.assertBridgesGone()
}

func TestRunKeyOptionStillSentWhenNotInEnv(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	cfg := lab.cfg("hi")
	cfg.KeyInEnv = false
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	if start := lab.first("start"); start["keyInEnv"] != false {
		t.Errorf("KeyInEnv=false 时桥的环境里不该有 CURSOR_API_KEY：%v", start)
	}
	maskedKey := fmt.Sprintf("<set len=%d>", len(testKey))
	if got := digStr(lab.rpcBodies(mCreate)[0], "options", "apiKey"); got != maskedKey {
		t.Errorf("Key 仍要通过 apiKey 选项显式传给桥：%q", got)
	}
}

// ---------- Max 开关与模型 ----------

func TestRunMaxModes(t *testing.T) {
	maxParam := func(v string) map[string]any { return map[string]any{"id": "max", "value": v} }
	cases := []struct {
		name   string
		model  string
		max    MaxMode
		params []ModelParam
		want   []any // nil = 不带 params 键
	}{
		{"默认关闭 Max", "composer-2", MaxOff, nil, []any{maxParam("false")}},
		{"显式打开 Max", "composer-2", MaxOn, nil, []any{maxParam("true")}},
		{"model-param 显式指定 Max", "composer-2", MaxOn, []ModelParam{{ID: "max", Value: "true"}}, []any{maxParam("true")}},
		{"其他参数照传并按 id 排序", "composer-2", MaxOff, []ModelParam{{ID: "effort", Value: "high"}}, []any{map[string]any{"id": "effort", "value": "high"}, maxParam("false")}},
		{"没有 Max 参数的模型", "plain-model", MaxOff, nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newRunLab(t, fakebridge.Scenario{})
			cfg := lab.cfg("hi")
			cfg.Model, cfg.Max, cfg.Params = tc.model, tc.max, tc.params
			if code := lab.runCfg(cfg); code != ExitOK {
				t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
			}
			model, _ := dig(lab.rpcBodies(mCreate)[0], "options", "model").(map[string]any)
			if model["id"] != tc.model {
				t.Errorf("model.id = %v", model["id"])
			}
			got, has := model["params"]
			switch {
			case tc.want == nil && has:
				t.Errorf("没有参数时不该带 params 键：%v", got)
			case tc.want != nil && !reflect.DeepEqual(got, any(tc.want)):
				t.Errorf("model.params = %v，想要 %v", got, tc.want)
			}
		})
	}
}

func TestRunModelRejections(t *testing.T) {
	cases := []struct {
		name     string
		mut      func(*RunConfig)
		contains string
	}{
		{"没有 Max 参数的模型却要求打开", func(c *RunConfig) { c.Model, c.Max = "plain-model", MaxOn }, "没有 Max 参数"},
		{"模型不存在", func(c *RunConfig) { c.Model = "no-such-model" }, "no-such-model"},
		{"没有指定模型（垫片不替用户猜）", func(c *RunConfig) { c.Model = "" }, "没有指定模型"},
		{"显式 Max 参数与 --max 冲突", func(c *RunConfig) { c.Params = []ModelParam{{ID: "max", Value: "true"}} }, "冲突"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newRunLab(t, fakebridge.Scenario{})
			cfg := lab.cfg("hi")
			tc.mut(&cfg)
			if code := lab.runCfg(cfg); code != ExitUsage {
				t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitUsage, lab.errb.String())
			}
			wantErrorLine(t, lab.errb.String(), "NonRetriableError: [invalid_argument] ", tc.contains)
			if lab.out.String() != "" {
				t.Errorf("还没开始运行，stdout 应为空：%q", lab.out.String())
			}
			if n := lab.count(mCreate) + lab.count(mResume) + lab.count(mSend); n != 0 {
				t.Errorf("不该创建 / 续接智能体或发消息，却收到 %d 个请求", n)
			}
			lab.assertBridgesGone()
		})
	}
}

// ---------- 续接 ----------

func TestRunResumeResendsOptions(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	mcp := `{"mcpServers":{"files":{"command":"npx","args":["-y","srv","${workspaceFolder}"]}}}`
	if err := os.MkdirAll(filepath.Join(lab.ws, ".cursor"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lab.ws, ".cursor", "mcp.json"), []byte(mcp), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := lab.cfg("第一轮")
	cfg.Max = MaxOn
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("第一轮退出码 = %d\n%s", code, lab.errb.String())
	}
	agent := initSession(t, lab.out.String())

	lab.out, lab.errb = &syncBuf{}, &syncBuf{}
	cfg = lab.cfg("第二轮")
	cfg.Max, cfg.Resume = MaxOn, agent
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("第二轮退出码 = %d\n%s", code, lab.errb.String())
	}
	if got := initSession(t, lab.out.String()); got != agent {
		t.Errorf("续接后的 session_id = %s，想要 %s", got, agent)
	}
	if lab.count(mCreate) != 1 || lab.count(mResume) != 1 {
		t.Fatalf("应该是 1 次 Create 加 1 次 Resume：%v", lab.methods())
	}
	resume := lab.rpcBodies(mResume)[0]
	if resume["agentId"] != agent {
		t.Errorf("ResumeAgent 的 agentId = %v", resume["agentId"])
	}
	// 续接时必须把同样的选项再传一遍：model（含 Max）、disallowedTools、MCP、local 都不能丢（SDK 不记这些）。
	createOpts, resumeOpts := dig(lab.rpcBodies(mCreate)[0], "options"), dig(resume, "options")
	if !reflect.DeepEqual(createOpts, resumeOpts) {
		t.Errorf("Resume 的选项与 Create 不一致：\ncreate=%v\nresume=%v", createOpts, resumeOpts)
	}
	if dig(resumeOpts, "mcpServers", "files", "stdio", "command") != "npx" {
		t.Errorf("续接时丢了 MCP 配置：%v", resumeOpts)
	}
	if send := lab.rpcBodies(mSend); len(send) != 2 || send[1]["agentId"] != agent {
		t.Errorf("第二次 Send 应该发给被续接的智能体：%v", send)
	}
}

func TestRunResumeNotFoundDoesNotFallBack(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	cfg := lab.cfg("hi")
	cfg.Resume = "agent-doesnotexist"
	if code := lab.runCfg(cfg); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d", code, ExitFailure)
	}
	wantErrorLine(t, lab.errb.String(), "ActionRequiredError: [not_found] ", "agent-doesnotexist", "新会话")
	if n := lab.count(mCreate); n != 0 {
		t.Errorf("续接失败不能悄悄降级成新会话（上下文会静默丢失），却收到 %d 次 CreateAgent", n)
	}
	if lab.count(mSend) != 0 || lab.out.String() != "" {
		t.Errorf("不该发出消息，也不该有 stdout：%q", lab.out.String())
	}
	lab.assertBridgesGone()
}

func TestRunContinuePicksNewestAgentOfWorkspace(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	var ids []string
	for i := 0; i < 2; i++ {
		lab.out, lab.errb = &syncBuf{}, &syncBuf{}
		if code := lab.run(fmt.Sprintf("第 %d 轮", i+1)); code != ExitOK {
			t.Fatalf("第 %d 轮退出码 = %d\n%s", i+1, code, lab.errb.String())
		}
		ids = append(ids, initSession(t, lab.out.String()))
		time.Sleep(15 * time.Millisecond) // lastModified 要严格递增
	}
	if ids[0] == ids[1] {
		t.Fatalf("两个新会话应该有不同的 id：%v", ids)
	}

	lab.out, lab.errb = &syncBuf{}, &syncBuf{}
	cfg := lab.cfg("续接")
	cfg.Continue = true
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("--continue 退出码 = %d\n%s", code, lab.errb.String())
	}
	if got := initSession(t, lab.out.String()); got != ids[1] {
		t.Errorf("--continue 续的是 %s，应该是最近的 %s", got, ids[1])
	}
	if lab.count(mCreate) != 2 || lab.count(mResume) != 1 {
		t.Errorf("应是 2 次 Create + 1 次 Resume：%v", lab.methods())
	}
	list := lab.rpcBodies(mList)
	if len(list) != 1 || digStr(list[0], "options", "cwd") != lab.ws {
		t.Errorf("ListAgents 应按工作目录过滤：%v", list)
	}
	if !strings.Contains(lab.errb.String(), ids[1]) {
		t.Errorf("stderr 应说明续的是哪个会话：\n%s", lab.errb.String())
	}
}

func TestRunContinueWithoutHistoryReportsNoPreviousChats(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	cfg := lab.cfg("hi")
	cfg.Continue = true
	if code := lab.runCfg(cfg); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d", code, ExitFailure)
	}
	// 与 Cursor CLI 一样的裸句子（没有类别行）：Hub 的 hasNoPreviousChats 靠它给出「没有历史会话」的建议。
	if got := lastLine(lab.errb.String()); got != "No previous chats found." {
		t.Errorf("stderr 末行 = %q", got)
	}
	if lab.count(mCreate) != 0 || lab.out.String() != "" {
		t.Errorf("--continue 找不到会话时不能新建会话：%v / %q", lab.methods(), lab.out.String())
	}
	lab.assertBridgesGone()
}

// ---------- 参数与前置条件 ----------

func TestRunValidationErrors(t *testing.T) {
	cases := []struct {
		name     string
		mut      func(*runLab, *RunConfig)
		contains string
	}{
		{"空提示词", func(_ *runLab, c *RunConfig) { c.Prompt = " \n\t" }, "提示词不能为空"},
		{"相对路径的工作目录", func(_ *runLab, c *RunConfig) { c.Workspace = "rel/dir" }, "绝对路径"},
		{"resume 与 continue 同时给", func(_ *runLab, c *RunConfig) { c.Resume, c.Continue = "agent-x", true }, "不能同时"},
		{"没有状态目录", func(_ *runLab, c *RunConfig) { c.StateDir = "" }, "状态目录"},
		{"工作目录不存在", func(l *runLab, c *RunConfig) { c.Workspace = filepath.Join(l.dir, "nope") }, "不是已存在的目录"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newRunLab(t, fakebridge.Scenario{})
			cfg := lab.cfg("hi")
			tc.mut(lab, &cfg)
			if code := lab.runCfg(cfg); code != ExitUsage {
				t.Fatalf("退出码 = %d，想要 %d", code, ExitUsage)
			}
			wantErrorLine(t, lab.errb.String(), "NonRetriableError: [invalid_argument] ", tc.contains)
			if lab.out.String() != "" {
				t.Errorf("stdout 应为空：%q", lab.out.String())
			}
			lab.assertNoBridgeStarted()
		})
	}
}

func TestRunWithoutKeyFailsBeforeStartingBridge(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	cfg := lab.cfg("hi")
	cfg.APIKey = "  "
	if code := lab.runCfg(cfg); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d", code, ExitFailure)
	}
	wantErrorLine(t, lab.errb.String(), "ActionRequiredError: [unauthenticated] ")
	lab.assertNoBridgeStarted()
	if lab.out.String() != "" {
		t.Errorf("stdout 应为空：%q", lab.out.String())
	}
}

func TestRunBridgeStartFailures(t *testing.T) {
	cases := []struct {
		name   string
		sc     fakebridge.Scenario
		mut    func(*runLab, *RunConfig)
		prefix string
	}{
		{"桥的可执行文件不存在", fakebridge.Scenario{}, func(l *runLab, c *RunConfig) { c.BridgeBin = filepath.Join(l.dir, "no-such-bridge") },
			"ActionRequiredError: [bridge_missing] "},
		{"协议不兼容", fakebridge.Scenario{Protocol: "sdk.v9"}, nil, "NonRetriableError: [bridge_incompatible] "},
		{"迟迟不打 ready 行", fakebridge.Scenario{NoReady: true}, func(_ *runLab, c *RunConfig) { c.StartTimeout = 400 * time.Millisecond },
			"RetriableError: [bridge_start_timeout] "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newRunLab(t, tc.sc)
			cfg := lab.cfg("hi")
			if tc.mut != nil {
				tc.mut(lab, &cfg)
			}
			if code := lab.runCfg(cfg); code != ExitFailure {
				t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
			}
			wantErrorLine(t, lab.errb.String(), tc.prefix)
			if lab.out.String() != "" {
				t.Errorf("stdout 应为空：%q", lab.out.String())
			}
			lab.assertBridgesGone()
		})
	}
}

// ---------- MCP ----------

func TestRunMCPInlinedWarnedAndRedacted(t *testing.T) {
	const (
		envSecret = "tok-SECRETVALUE-123456"
		hdrSecret = "hdr-SECRETHEADER-654321"
	)
	lab := newRunLab(t, scripted(
		initStep(),
		assistantStep("env="+envSecret+" header="+hdrSecret+" ok"),
	))
	mcp := `{"mcpServers":{
	  "files":{"command":"npx","args":["-y","srv","${workspaceFolder}"],"env":{"API_TOKEN":"` + envSecret + `","PLAIN":"x"}},
	  "web":{"url":"https://example.test/mcp","headers":{"Authorization":"Bearer ` + hdrSecret + `"}},
	  "broken":{"command":"x","url":"https://y.test"},
	  "needsenv":{"command":"x","env":{"A":"${env:MISSING_VAR}"}}
	}}`
	if err := os.MkdirAll(filepath.Join(lab.ws, ".cursor"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lab.ws, ".cursor", "mcp.json"), []byte(mcp), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := lab.run("hi"); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	out, errs := lab.out.String(), lab.errb.String()

	servers, _ := dig(lab.rpcBodies(mCreate)[0], "options", "mcpServers").(map[string]any)
	if len(servers) != 2 {
		t.Fatalf("应只内联 files 与 web 两项（另两项无效被跳过）：%v", servers)
	}
	if dig(servers, "files", "stdio", "command") != "npx" ||
		!reflect.DeepEqual(dig(servers, "files", "stdio", "args"), []any{"-y", "srv", lab.ws}) {
		t.Errorf("stdio 服务器转换不对（${workspaceFolder} 应已展开）：%v", servers["files"])
	}
	if dig(servers, "web", "http", "url") != "https://example.test/mcp" || dig(servers, "web", "http", "type") != "HTTP_MCP_TRANSPORT_TYPE_HTTP" {
		t.Errorf("http 服务器转换不对：%v", servers["web"])
	}
	for _, want := range []string{`"broken"`, `"needsenv"`, "MISSING_VAR", "files、web"} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr 应提到 %s：\n%s", want, errs)
		}
	}
	for _, secret := range []string{envSecret, hdrSecret} {
		if strings.Contains(out, secret) || strings.Contains(errs, secret) {
			t.Errorf("MCP 配置里的机密 %q 出现在输出里\nstdout:\n%s\nstderr:\n%s", secret, out, errs)
		}
	}
	if !strings.Contains(out, "env=*** header=*** ok") {
		t.Errorf("机密应被抹成 ***：\n%s", out)
	}
	// 机密本身只有桥拿得到（这是 MCP 服务器要用的），日志里是长度。
	if strings.Contains(string(mustRead(t, lab.logPath)), envSecret) {
		t.Errorf("假桥的请求日志不该含机密原文")
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
