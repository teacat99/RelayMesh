//go:build unix

package sdkbridge

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 一期（#384）的运行选项：设置层、子 Agent、模式、名称、MCP 转发范围、资源行、传输故障识别。
// 和 run_test.go 一样把 Run 整个跑起来，断言发给桥的每个请求体与对外的每一行输出。

// createOptions 取桥收到的第一个 CreateAgent 的 options。
func createOptions(t *testing.T, lab *runLab) map[string]any {
	t.Helper()
	bodies := lab.rpcBodies(mCreate)
	if len(bodies) == 0 {
		t.Fatalf("桥没有收到 CreateAgent：%v", lab.methods())
	}
	opts, _ := dig(bodies[0], "options").(map[string]any)
	if opts == nil {
		t.Fatalf("CreateAgent 没有 options：%v", bodies[0])
	}
	return opts
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// 零值配置下请求体里一个新字段都不能多：老调用方不会因为加了开关而悄悄变样。
func TestRunOptionsZeroValueSendsNothingNew(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	if code := lab.run("hi"); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	opts := createOptions(t, lab)
	if got := sortedKeys(opts); !reflect.DeepEqual(got, []string{"apiKey", "disallowedTools", "local", "model"}) {
		t.Errorf("零值配置的 CreateAgent options 键 = %v", got)
	}
	if got := sortedKeys(dig(opts, "local").(map[string]any)); !reflect.DeepEqual(got, []string{"cwd"}) {
		t.Errorf("零值配置的 local 键 = %v（不能有 settingSources）", got)
	}
	send := lab.rpcBodies(mSend)[0]
	if got := sortedKeys(send); !reflect.DeepEqual(got, []string{"agentId", "message"}) {
		t.Errorf("零值配置的 Send 键 = %v（没设模式就不能带 options）", got)
	}
	if res := resultLine(t, lab.out.String()); res["peak_mb"] != nil {
		t.Errorf("没开资源统计时 result 不该有 peak_mb：%v", res)
	}
	for _, l := range parseLines(t, lab.out.String()) {
		if l["subtype"] == "rm_stats" {
			t.Errorf("没开资源统计时不该有 rm_stats 行：%v", l)
		}
	}
	if !strings.Contains(lab.errb.String(), "运行选项：模式 不传；设置层 关；子 Agent 关；MCP all") {
		t.Errorf("诊断里应有运行选项一行：\n%s", lab.errb.String())
	}
}

func TestRunSettingSourcesAndSubAgents(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	cfg := lab.cfg("hi")
	cfg.SettingSources = []string{"project", "user"}
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	opts := createOptions(t, lab)
	local, _ := opts["local"].(map[string]any)
	if got := sortedKeys(local); !reflect.DeepEqual(got, []string{"cwd", "settingSources"}) {
		t.Fatalf("local 的键 = %v，想要 cwd + settingSources", got)
	}
	if !reflect.DeepEqual(local["settingSources"], []any{"SETTING_SOURCE_PROJECT", "SETTING_SOURCE_USER"}) {
		t.Errorf("settingSources = %v，想要 [SETTING_SOURCE_PROJECT SETTING_SOURCE_USER]（枚举名，顺序照配置）", local["settingSources"])
	}
	if !reflect.DeepEqual(local["cwd"], []any{lab.ws}) {
		t.Errorf("cwd 不该变：%v", local["cwd"])
	}
	// 设置层打开不等于允许子 Agent：task 工具仍然被禁用。
	if !reflect.DeepEqual(opts["disallowedTools"], []any{"task"}) {
		t.Errorf("设置层 on、子 Agent off 时 disallowedTools = %v，想要 [task]", opts["disallowedTools"])
	}
	if _, has := opts["agents"]; has {
		t.Errorf("任何时候都不该自己传 agents：%v", opts["agents"])
	}
	if !strings.Contains(lab.errb.String(), "运行选项：模式 不传；设置层 project,user；子 Agent 关；MCP 由设置层决定") {
		t.Errorf("诊断里的运行选项不对（设置层开着时 MCP 一栏应写由设置层决定）：\n%s", lab.errb.String())
	}
}

func TestRunSubAgentsOnDropsTheDisallowedTools(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	cfg := lab.cfg("hi")
	cfg.SubAgents = true
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	opts := createOptions(t, lab)
	if _, has := opts["disallowedTools"]; has {
		t.Errorf("子 Agent on 时不该禁用任何工具：%v", opts["disallowedTools"])
	}
	if got := sortedKeys(opts); !reflect.DeepEqual(got, []string{"apiKey", "local", "model"}) {
		t.Errorf("options 键 = %v", got)
	}
	if !strings.Contains(lab.errb.String(), "子 Agent 开") {
		t.Errorf("诊断里应写明子 Agent 开：\n%s", lab.errb.String())
	}
}

func TestRunModeAndNameOnEveryRequest(t *testing.T) {
	for _, tc := range []struct {
		mode AgentMode
		enum string
	}{{ModePlan, "AGENT_MODE_OPTION_PLAN"}, {ModeAgent, "AGENT_MODE_OPTION_AGENT"}} {
		t.Run(string(tc.mode), func(t *testing.T) {
			lab := newRunLab(t, fakebridge.Scenario{})
			cfg := lab.cfg("hi")
			cfg.Mode, cfg.Name = tc.mode, "  任务 #12 · 修 \"引号\" bug  "
			if code := lab.runCfg(cfg); code != ExitOK {
				t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
			}
			opts := createOptions(t, lab)
			if opts["mode"] != tc.enum {
				t.Errorf("CreateAgent 的 mode = %v，想要 %s", opts["mode"], tc.enum)
			}
			if opts["name"] != "任务 #12 · 修 \"引号\" bug" {
				t.Errorf("CreateAgent 的 name = %q（应去掉首尾空白、其余原样）", opts["name"])
			}
			send := lab.rpcBodies(mSend)[0]
			if got := sortedKeys(send); !reflect.DeepEqual(got, []string{"agentId", "message", "options"}) {
				t.Fatalf("Send 的键 = %v", got)
			}
			if !reflect.DeepEqual(send["options"], map[string]any{"mode": tc.enum}) {
				t.Errorf("Send 的 options = %v，想要只有 mode=%s", send["options"], tc.enum)
			}
			if digStr(send, "message", "text") != "hi" {
				t.Errorf("Send 的消息被改了：%v", send)
			}
			if !strings.Contains(lab.errb.String(), "模式 "+string(tc.mode)) || !strings.Contains(lab.errb.String(), "名称 任务 #12") {
				t.Errorf("诊断里的运行选项不对：\n%s", lab.errb.String())
			}
		})
	}
}

// 续接时选项要原样再传一遍，而且模式可以切回去：预设从 plan 改回 agent 之后，续聊必须显式发 agent，桥才不会沿用上次的 plan。
func TestRunResumeRepeatsOptionsAndCanSwitchMode(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	full := func(prompt string) RunConfig {
		cfg := lab.cfg(prompt)
		cfg.SettingSources = []string{"project", "user"}
		cfg.SubAgents = true
		cfg.Mode, cfg.Name = ModePlan, "长期会话"
		return cfg
	}
	if code := lab.runCfg(full("第一轮")); code != ExitOK {
		t.Fatalf("第一轮退出码 = %d\n%s", code, lab.errb.String())
	}
	agent := initSession(t, lab.out.String())

	lab.out, lab.errb = &syncBuf{}, &syncBuf{}
	cfg := full("第二轮")
	cfg.Resume = agent
	cfg.Mode = ModeAgent
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("第二轮退出码 = %d\n%s", code, lab.errb.String())
	}
	createOpts := dig(lab.rpcBodies(mCreate)[0], "options").(map[string]any)
	resumeOpts := dig(lab.rpcBodies(mResume)[0], "options").(map[string]any)
	if createOpts["mode"] != "AGENT_MODE_OPTION_PLAN" || resumeOpts["mode"] != "AGENT_MODE_OPTION_AGENT" {
		t.Errorf("模式应跟着各自的配置：create=%v resume=%v", createOpts["mode"], resumeOpts["mode"])
	}
	// 除了模式，其余选项一模一样（含 settingSources、name、没有 disallowedTools）。
	delete(createOpts, "mode")
	delete(resumeOpts, "mode")
	if !reflect.DeepEqual(createOpts, resumeOpts) {
		t.Errorf("续接丢了或改了选项：\ncreate=%v\nresume=%v", createOpts, resumeOpts)
	}
	for _, k := range []string{"name", "local"} {
		if resumeOpts[k] == nil {
			t.Errorf("续接时丢了 %s", k)
		}
	}
	sends := lab.rpcBodies(mSend)
	if len(sends) != 2 {
		t.Fatalf("应有两次 Send：%v", lab.methods())
	}
	if !reflect.DeepEqual(sends[0]["options"], map[string]any{"mode": "AGENT_MODE_OPTION_PLAN"}) ||
		!reflect.DeepEqual(sends[1]["options"], map[string]any{"mode": "AGENT_MODE_OPTION_AGENT"}) {
		t.Errorf("每次 Send 都要带上自己这一轮的模式：%v / %v", sends[0]["options"], sends[1]["options"])
	}
}

// writeMCPServers 在工作目录里写一份 mcp.json：RelayMesh 自己的入口（带 Authorization 头）与一个带令牌环境变量的 stdio 服务器。
const (
	secretHeader = "Bearer HDRSECRET0123456789abcdefghijkl"
	secretEnv    = "ENVSECRET0123456789abcdefghijklmn"
)

func writeMCPServers(t *testing.T, lab *runLab) {
	t.Helper()
	mcp := `{"mcpServers":{
		"user-relaymesh":{"url":"https://hub.example.test/mcp","headers":{"Authorization":"` + secretHeader + `"}},
		"files":{"command":"npx","args":["-y","srv"],"env":{"API_TOKEN":"` + secretEnv + `"}}}}`
	if err := os.MkdirAll(filepath.Join(lab.ws, ".cursor"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lab.ws, ".cursor", "mcp.json"), []byte(mcp), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunMCPModes(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mode        MCPMode
		wantServers []string // 空 = 不该有 mcpServers 键
		wantDiag    string   // 空 = 不该有「没有转给 SDK」的诊断
	}{
		{"零值等于全转", "", []string{"files", "user-relaymesh"}, ""},
		{"all", MCPAll, []string{"files", "user-relaymesh"}, ""},
		{"workflow 只转 RelayMesh 自己的", MCPWorkflow, []string{"user-relaymesh"}, "MCP（workflow）：没有转给 SDK 的服务器：files"},
		{"off 一个都不转", MCPOff, nil, "MCP（off）：没有转给 SDK 的服务器：files、user-relaymesh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 提示词里带着两个机密：被筛掉的服务器的机密也必须被抹掉（设置层打开时 SDK 自己也会读 mcp.json，输出里可能带出它们）。
			lab := newRunLab(t, scripted(initStep(), fakebridge.Step{EchoPrompt: true}))
			writeMCPServers(t, lab)
			cfg := lab.cfg("看看 " + secretHeader + " 和 " + secretEnv)
			cfg.MCP = tc.mode
			if code := lab.runCfg(cfg); code != ExitOK {
				t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
			}
			opts := createOptions(t, lab)
			servers, has := opts["mcpServers"].(map[string]any)
			if len(tc.wantServers) == 0 {
				if has {
					t.Errorf("不该有 mcpServers：%v", opts["mcpServers"])
				}
			} else if got := sortedKeys(servers); !reflect.DeepEqual(got, tc.wantServers) {
				t.Errorf("mcpServers = %v，想要 %v", got, tc.wantServers)
			}
			errs, out := lab.errb.String(), lab.out.String()
			if tc.wantDiag == "" && strings.Contains(errs, "没有转给 SDK") {
				t.Errorf("全转时不该有「没有转给 SDK」的诊断：\n%s", errs)
			}
			if tc.wantDiag != "" && !strings.Contains(errs, tc.wantDiag) {
				t.Errorf("诊断里应有 %q：\n%s", tc.wantDiag, errs)
			}
			for _, secret := range []string{secretHeader, strings.TrimPrefix(secretHeader, "Bearer "), secretEnv} {
				if strings.Contains(out, secret) || strings.Contains(errs, secret) {
					t.Errorf("机密 %q 出现在输出里（不管那个服务器有没有转给 SDK）\nstdout:\n%s\nstderr:\n%s", secret, out, errs)
				}
			}
			if !strings.Contains(errs, "MCP "+orDefault(string(tc.mode), "all")) {
				t.Errorf("运行选项一行应写明 MCP 模式：\n%s", errs)
			}
		})
	}
}

// 设置层开着时 MCP 完全由设置层决定（#384 Q331 a）：SDK 自己读项目层与用户层的 mcp.json，垫片再内联转发一份，
// 同一个服务器就会被启动两次。所以不管 --mcp 写什么都不转，只写一行说明；没转发的服务器的机密仍要脱敏
// （SDK 自己读 mcp.json 时，这些值可能出现在它的输出里）。
func TestRunSettingsOnLeavesMCPToTheSettingsLayer(t *testing.T) {
	for _, mode := range []MCPMode{"", MCPAll, MCPWorkflow, MCPOff} {
		t.Run(orDefault(string(mode), "零值"), func(t *testing.T) {
			lab := newRunLab(t, scripted(initStep(), fakebridge.Step{EchoPrompt: true}))
			writeMCPServers(t, lab)
			cfg := lab.cfg("看看 " + secretHeader + " 和 " + secretEnv)
			cfg.MCP = mode
			cfg.SettingSources = []string{"project", "user"}
			if code := lab.runCfg(cfg); code != ExitOK {
				t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
			}
			opts := createOptions(t, lab)
			if _, has := opts["mcpServers"]; has {
				t.Errorf("设置层开着时垫片不该转发任何 MCP：%v", opts["mcpServers"])
			}
			local, _ := opts["local"].(map[string]any)
			if !reflect.DeepEqual(local["settingSources"], []any{"SETTING_SOURCE_PROJECT", "SETTING_SOURCE_USER"}) {
				t.Errorf("设置来源应照常传给 SDK（MCP 就靠它）：%v", local["settingSources"])
			}
			errs, out := lab.errb.String(), lab.out.String()
			if n := strings.Count(errs, "MCP：设置层开着（project,user）"); n != 1 {
				t.Errorf("说明应正好一行，实际 %d 行：\n%s", n, errs)
			}
			if mode == MCPOff {
				// 一个都不转与设置层开着并不冲突，没有什么被忽略（#392：Hub 里新建的预设默认就是这个组合，
				// 每次运行都写「被忽略」像在报警）；只有 all / workflow 与设置层相冲突才提醒。
				if strings.Contains(errs, "被忽略") {
					t.Errorf("--mcp off 与设置层开着并不冲突，不该写「被忽略」：\n%s", errs)
				}
				if want := "垫片不内联转发（--mcp off）"; !strings.Contains(errs, want) {
					t.Errorf("说明里应写明垫片不转发（%q）：\n%s", want, errs)
				}
			} else if want := "--mcp " + orDefault(string(mode), "all") + " 被忽略"; !strings.Contains(errs, want) {
				t.Errorf("说明里应写明被忽略的 --mcp 值（%q）：\n%s", want, errs)
			}
			for _, bad := range []string{"没有转给 SDK", "内联 MCP 服务器"} {
				if strings.Contains(errs, bad) {
					t.Errorf("没转发任何服务器时不该有 %q：\n%s", bad, errs)
				}
			}
			if !strings.Contains(errs, "MCP 由设置层决定") {
				t.Errorf("运行选项一行 MCP 一栏应写由设置层决定：\n%s", errs)
			}
			for _, secret := range []string{secretHeader, strings.TrimPrefix(secretHeader, "Bearer "), secretEnv} {
				if strings.Contains(out, secret) || strings.Contains(errs, secret) {
					t.Errorf("机密 %q 出现在输出里（没转发的服务器也要脱敏）\nstdout:\n%s\nstderr:\n%s", secret, out, errs)
				}
			}
		})
	}
}

// 垫片对 mcp.json 的解析意见只在垫片真的转发时才输出：设置层开着时它们与这次运行无关，写出来会被误会成「转发出了问题」。
func TestRunMCPWarningsOnlyWhenTheShimForwards(t *testing.T) {
	for _, tc := range []struct {
		name         string
		settings     []string
		wantWarning  bool
		wantExplains bool
	}{
		{"设置层关着：照旧输出警告", nil, true, false},
		{"设置层开着：不输出警告，只有那一行说明", []string{"project", "user"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lab := newRunLab(t, fakebridge.Scenario{})
			// 用户级的 mcp.json 是个目录：读不了，加载时记一条警告。
			if err := os.MkdirAll(filepath.Join(lab.home, ".cursor", "mcp.json"), 0o700); err != nil {
				t.Fatal(err)
			}
			cfg := lab.cfg("hi")
			cfg.SettingSources = tc.settings
			if code := lab.runCfg(cfg); code != ExitOK {
				t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
			}
			errs := lab.errb.String()
			if got := strings.Contains(errs, "读不了用户级 mcp.json"); got != tc.wantWarning {
				t.Errorf("警告输出 = %v，想要 %v：\n%s", got, tc.wantWarning, errs)
			}
			if got := strings.Contains(errs, "垫片不再内联转发"); got != tc.wantExplains {
				t.Errorf("说明行 = %v，想要 %v：\n%s", got, tc.wantExplains, errs)
			}
		})
	}
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// 不合法的选项在启动桥之前就拒绝：用法错误（退出码 2）、没有 stdout、没有任何请求。
func TestRunOptionValidation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tweak    func(*RunConfig)
		contains string
	}{
		{"MCP 模式认不出", func(c *RunConfig) { c.MCP = "some" }, "--mcp"},
		{"模式认不出", func(c *RunConfig) { c.Mode = "ask" }, "--mode"},
		{"设置来源认不出", func(c *RunConfig) { c.SettingSources = []string{"project", "nope"} }, "设置来源"},
		{"名称带换行", func(c *RunConfig) { c.Name = "a\nb" }, "控制字符"},
		{"名称太长", func(c *RunConfig) { c.Name = strings.Repeat("长", 81) }, "太长"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lab := newRunLab(t, fakebridge.Scenario{})
			cfg := lab.cfg("hi")
			tc.tweak(&cfg)
			if code := lab.runCfg(cfg); code != ExitUsage {
				t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitUsage, lab.errb.String())
			}
			wantErrorLine(t, lab.errb.String(), "NonRetriableError: [invalid_argument] ", tc.contains)
			if lab.out.String() != "" {
				t.Errorf("还没开始运行，stdout 应为空：%q", lab.out.String())
			}
			lab.assertNoBridgeStarted()
		})
	}
}

// ---------- 资源行 ----------

func TestRunStatsLinesAreSparseAndOrdered(t *testing.T) {
	// 假桥的脚本跑 0.9 秒；统计每 40 毫秒采一次。采样序列：基线与前两次一样（只有第一次采样会写行），第 4 次起内存 / 进程数变大一次。
	lab := newRunLab(t, scripted(initStep(), fakebridge.Step{SleepMs: 900}, assistantStep("done")))
	cfg := lab.cfg("hi")
	cfg.StatsEvery = 40 * time.Millisecond
	var calls atomic.Int64
	cfg.StatsSampler = func(pgid int) (GroupStats, bool) {
		if calls.Add(1) >= 4 {
			return GroupStats{RSSKB: 300 << 10, Procs: 3, CPUTicks: 0}, true
		}
		return GroupStats{RSSKB: 100 << 10, Procs: 1, CPUTicks: 0}, true
	}
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	lines := parseLines(t, lab.out.String())
	agent := initSession(t, lab.out.String())
	var stats []map[string]any
	for i, l := range lines {
		if l["subtype"] != "rm_stats" {
			continue
		}
		if i == 0 {
			t.Errorf("rm_stats 不该排在 init 前面")
		}
		stats = append(stats, l)
	}
	if len(stats) != 2 {
		t.Fatalf("应有 2 行 rm_stats（第一次采样 + 变化那一次，没变的都跳过），实际 %d 行：\n%s", len(stats), lab.out.String())
	}
	first, second := stats[0], stats[1]
	if first["type"] != "system" || first["session_id"] != agent || second["session_id"] != agent {
		t.Errorf("rm_stats 行的 type / session_id 不对：%v %v", first, second)
	}
	if first["rss_mb"] != float64(100) || first["procs"] != float64(1) || first["peak_mb"] != float64(100) || first["cpu_pct"] != float64(0) {
		t.Errorf("第一行 rm_stats = %v，想要 rss 100 / procs 1 / peak 100 / cpu 0", first)
	}
	if second["rss_mb"] != float64(300) || second["procs"] != float64(3) || second["peak_mb"] != float64(300) {
		t.Errorf("第二行 rm_stats = %v，想要 rss 300 / procs 3 / peak 300", second)
	}
	if ta, tb := first["t"].(float64), second["t"].(float64); ta <= 0 || tb < ta {
		t.Errorf("t 应是递增的 Unix 毫秒：%v %v", ta, tb)
	}
	res := lines[len(lines)-1]
	if res["type"] != "result" {
		t.Fatalf("最后一行应是 result（rm_stats 不能排在它后面）：%v", res)
	}
	if res["peak_mb"] != float64(300) {
		t.Errorf("result 的 peak_mb = %v，想要 300（看门狗与统计循环谁见到的大用谁）", res["peak_mb"])
	}
}

// 心跳（#401）：内存 / 进程数 / CPU 都没变，也至少隔一个心跳间隔写一行——Hub 把这些行按分钟聚合成资源曲线，
// 没有心跳的话，一个稳定运行的曲线上就只剩第一个点。
func TestRunStatsHeartbeatWritesUnchangedRows(t *testing.T) {
	lab := newRunLab(t, scripted(initStep(), fakebridge.Step{SleepMs: 800}, assistantStep("done")))
	cfg := lab.cfg("hi")
	cfg.StatsEvery = 20 * time.Millisecond
	cfg.StatsHeartbeat = 150 * time.Millisecond
	cfg.StatsSampler = func(pgid int) (GroupStats, bool) { return GroupStats{RSSKB: 100 << 10, Procs: 1}, true } // 恒定，什么都不变
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	var ts []float64
	for _, l := range parseLines(t, lab.out.String()) {
		if l["subtype"] == "rm_stats" {
			ts = append(ts, l["t"].(float64))
		}
	}
	// 0.8 秒的运行：第一次 tick 写一行，之后每 150 毫秒一行 → 理论 5 行；机器忙时可能少，但绝不会只有 1 行（那就是没有心跳）。
	if len(ts) < 3 {
		t.Fatalf("恒定的资源也应按心跳间隔写行（至少 3 行），实际 %d 行：\n%s", len(ts), lab.out.String())
	}
	for i := 1; i < len(ts); i++ {
		if d := ts[i] - ts[i-1]; d < 140 {
			t.Errorf("第 %d、%d 行相隔 %.0f 毫秒，短于心跳间隔 150 毫秒（心跳不该比变化触发更密）", i, i+1, d)
		}
	}
}

// 心跳可以关（负数）：回到「变化够大才写」的旧行为，恒定的资源整个运行里只有第一行。
func TestRunStatsHeartbeatOffKeepsTheOldSparseBehavior(t *testing.T) {
	lab := newRunLab(t, scripted(initStep(), fakebridge.Step{SleepMs: 500}, assistantStep("done")))
	cfg := lab.cfg("hi")
	cfg.StatsEvery = 20 * time.Millisecond
	cfg.StatsHeartbeat = -1
	cfg.StatsSampler = func(pgid int) (GroupStats, bool) { return GroupStats{RSSKB: 100 << 10, Procs: 1}, true }
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	n := 0
	for _, l := range parseLines(t, lab.out.String()) {
		if l["subtype"] == "rm_stats" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("关掉心跳、资源恒定：应只有第一行 rm_stats，实际 %d 行", n)
	}
}

func TestHeartbeatOf(t *testing.T) {
	for _, tc := range []struct{ in, want time.Duration }{
		{0, time.Minute}, {-1, 0}, {-time.Hour, 0}, {time.Second, time.Second}, {90 * time.Second, 90 * time.Second},
	} {
		if got := heartbeatOf(tc.in); got != tc.want {
			t.Errorf("heartbeatOf(%v) = %v，想要 %v", tc.in, got, tc.want)
		}
	}
}

// result 行写出之后不能再有行：采样卡在系统调用里、运行已经收尾，等它回来时必须丢掉这一行而不是追加在 result 后面。
func TestRunStatsNeverAfterResult(t *testing.T) {
	// 脚本里加一段停顿，保证统计循环的第一次 tick 落在运行途中；采样卡住的那一刻就是「运行收尾时循环还在采样」的场景。
	lab := newRunLab(t, scripted(initStep(), fakebridge.Step{SleepMs: 150}, assistantStep("done")))
	cfg := lab.cfg("hi")
	cfg.StatsEvery = 20 * time.Millisecond
	release := make(chan struct{})
	entered := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	var calls atomic.Int64
	cfg.StatsSampler = func(pgid int) (GroupStats, bool) {
		n := calls.Add(1)
		if n == 1 {
			return GroupStats{RSSKB: 10 << 10, Procs: 1}, true // 基线
		}
		if n == 2 {
			close(entered)
		}
		<-release // 第一次 tick 的采样卡住，直到运行收尾之后才放行
		return GroupStats{RSSKB: 500 << 10, Procs: 9}, true
	}
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	select {
	case <-entered:
	default:
		t.Fatal("场景没有成立：运行结束时统计循环并没有卡在采样里")
	}
	before := lab.out.String()
	if lines := parseLines(t, before); lines[len(lines)-1]["type"] != "result" {
		t.Fatalf("Run 返回时最后一行应是 result：%s", before)
	}
	close(release)
	time.Sleep(300 * time.Millisecond) // 给被放行的统计循环足够的时间（它该直接退出，什么都不写）
	if after := lab.out.String(); after != before {
		t.Errorf("运行收尾之后又写了行：\n之前：%s\n之后：%s", before, after)
	}
}

// result 的 peak_mb 取看门狗与统计循环见到的较大者：统计循环的数据再小，也不能把看门狗实测的峰值盖掉（只有 Linux 上的看门狗有数据）。
func TestRunStatsPeakTakesTheLargerOfWatchdogAndLoop(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("看门狗只在 Linux 上按进程组统计内存")
	}
	lab := newRunLab(t, scripted(initStep(), fakebridge.Step{SleepMs: 200}, assistantStep("done")))
	cfg := lab.cfg("hi")
	cfg.StatsEvery = 40 * time.Millisecond
	cfg.StatsSampler = func(pgid int) (GroupStats, bool) { return GroupStats{RSSKB: 1 << 10, Procs: 1}, true } // 恒定 1 MB
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	res := resultLine(t, lab.out.String())
	// 假桥是测试二进制自己，常驻内存远大于 4 MB；统计循环只报了 1 MB。
	if peak, _ := res["peak_mb"].(float64); peak < 4 {
		t.Errorf("peak_mb = %v，应取看门狗见到的真实峰值（≥ 4 MB），而不是统计循环的 1 MB", res["peak_mb"])
	}
}

// 统计循环采不到数据（本平台不支持 / 中途失败）：不写行、不影响运行。
func TestRunStatsSamplerUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(call int64) bool // 第几次采样失败
		want int                   // 期望的 rm_stats 行数
	}{
		{"基线就失败", func(n int64) bool { return n >= 1 }, 0},
		// 基线失败就当本平台不采样：循环不启动，不会因为后来碰巧能采了就开始写行。
		{"基线失败之后又能采", func(n int64) bool { return n == 1 }, 0},
		{"第二次 tick 才失败", func(n int64) bool { return n >= 3 }, 1}, // 第一次 tick 写了一行，第二次采样失败后循环退出
	} {
		lab := newRunLab(t, scripted(initStep(), fakebridge.Step{SleepMs: 500}, assistantStep("done")))
		cfg := lab.cfg("hi")
		cfg.StatsEvery = 40 * time.Millisecond
		var calls atomic.Int64
		cfg.StatsSampler = func(pgid int) (GroupStats, bool) {
			if tc.fail(calls.Add(1)) {
				return GroupStats{}, false
			}
			return GroupStats{RSSKB: 100 << 10, Procs: 1}, true
		}
		if code := lab.runCfg(cfg); code != ExitOK {
			t.Fatalf("%s：退出码 = %d\n%s", tc.name, code, lab.errb.String())
		}
		n := 0
		for _, l := range parseLines(t, lab.out.String()) {
			if l["subtype"] == "rm_stats" {
				n++
			}
		}
		if n != tc.want {
			t.Errorf("%s：rm_stats 行数 = %d，想要 %d", tc.name, n, tc.want)
		}
	}
}

// ---------- 传输故障识别 ----------

func TestRunTransportFailureTextIsRetriable(t *testing.T) {
	errResult := func(code, msg string) fakebridge.Step {
		return resultStep(fakebridge.ResultSpec{Status: "ERROR", ErrorCode: code, ErrorMessage: msg})
	}
	for _, tc := range []struct {
		name      string
		steps     []fakebridge.Step
		wantCode  int
		prefix    string // 空 = 没有类别：stderr 末行就是说明本身
		contains  string
		wantExact string // 没有类别时的末行
	}{
		{"助手文字里的 RetriableError", []fakebridge.Step{initStep(), assistantStep("Error: RetriableError: [aborted] stream closed"), errResult("", "")},
			ExitFailure, "RetriableError: [aborted] ", "stream closed", ""},
		{"助手文字里的 ConnectError", []fakebridge.Step{initStep(), assistantStep("ConnectError: [deadline_exceeded] the operation timed out"), errResult("", "")},
			ExitFailure, "RetriableError: [deadline_exceeded] ", "timed out", ""},
		{"通讯失败的固定话术", []fakebridge.Step{initStep(), assistantStep("Something went wrong communicating with the server. Please try again."), errResult("", "")},
			ExitFailure, "RetriableError: [unavailable] ", "Something went wrong", ""},
		{"说明本身里的 ConnectError", []fakebridge.Step{initStep(), errResult("", "ConnectError: [aborted] rpc aborted")},
			ExitFailure, "RetriableError: [aborted] ", "rpc aborted", ""},
		{"有错误码时错误码说了算", []fakebridge.Step{initStep(), assistantStep("ConnectError: [unavailable] edge"), errResult("UNAUTHORIZED", "bad key")},
			ExitFailure, "ActionRequiredError: [unauthenticated] ", "bad key", ""},
		{"无关的文字不分类", []fakebridge.Step{initStep(), assistantStep("I could not finish the refactor"), errResult("", "")},
			ExitFailure, "", "", "SDK 报告运行失败，没有给出原因"},
		{"成功的运行里提到这些词不算故障", []fakebridge.Step{initStep(), assistantStep("文档里写着 ConnectError: [unavailable] 与 RetriableError，别担心")},
			ExitOK, "", "", ""},
		// 只有 ERROR 终局才看文字：过期不算，取消更不算（取消是退出码 130 的「已取消」，不是失败）。
		{"过期的运行不按传输故障算", []fakebridge.Step{initStep(), assistantStep("ConnectError: [unavailable] edge"), resultStep(fakebridge.ResultSpec{Status: "EXPIRED"})},
			ExitFailure, "", "", "运行已过期"},
		{"被取消的运行不按传输故障算", []fakebridge.Step{initStep(), assistantStep("ConnectError: [unavailable] edge"), errResult("CLIENT_CANCELLED", "")},
			ExitCancelled, "", "", ""},
		{"RetriableError 带 deadline_exceeded 码", []fakebridge.Step{initStep(), assistantStep("RetriableError: [deadline_exceeded] stalled"), errResult("", "")},
			ExitFailure, "RetriableError: [deadline_exceeded] ", "stalled", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lab := newRunLab(t, scripted(tc.steps...))
			if code := lab.run("hi"); code != tc.wantCode {
				t.Fatalf("退出码 = %d，想要 %d\n%s", code, tc.wantCode, lab.errb.String())
			}
			errs := lab.errb.String()
			switch {
			case tc.wantCode == ExitOK || tc.wantCode == ExitCancelled:
				assertNoErrorLine(t, errs)
			case tc.prefix != "":
				wantErrorLine(t, errs, tc.prefix, tc.contains)
			default:
				if got := lastLine(errs); got != tc.wantExact {
					t.Errorf("没有类别时 stderr 末行应是说明本身 %q，得到 %q", tc.wantExact, got)
				}
			}
		})
	}
}
