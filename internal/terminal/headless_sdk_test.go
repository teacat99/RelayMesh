package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agentstate"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// Cursor SDK 引擎在 Hub 这一侧（#384）：命令的拼法（CLI 一个字节不变）、注入防护、预设存取与校验、
// 运行记录里的引擎判断与资源数据（rm_stats / peak_mb）、会话页预设列表。

func sdkBool(b bool) *bool { return &b }

// ---------- 命令 ----------

// CLI 引擎（SDK 为空）的命令与加这个功能之前一个字节都不变。
func TestHeadlessCmdCLIBytesUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    headlessCmd
		want string
	}{
		{"续聊", headlessCmd{Bin: "agent", ChatID: "chat-1", Dir: "/w", Prompt: "hi"},
			"agent -p --resume chat-1 --approve-mcps --trust --workspace '/w' --output-format stream-json 'hi'"},
		{"续聊带模型与 force", headlessCmd{Bin: "agent", ChatID: "chat-1", Dir: "/w", Prompt: "hi", Model: "m-1", Posture: store.HeadlessPostureForce},
			"agent -p --resume chat-1 --approve-mcps --trust --model 'm-1' --force --workspace '/w' --output-format stream-json 'hi'"},
		{"新会话", headlessCmd{Bin: "/opt/agent", New: true, Dir: "/w", Prompt: "hi"},
			"/opt/agent -p --approve-mcps --trust --workspace '/w' --output-format stream-json 'hi'"},
		{"最近会话", headlessCmd{Bin: "agent", Continue: true, Dir: "/w", Prompt: "hi"},
			"agent -p --continue --approve-mcps --trust --workspace '/w' --output-format stream-json 'hi'"},
		{"提示词与目录里有单引号", headlessCmd{Bin: "agent", ChatID: "c", Dir: "/o'b", Prompt: "it's"},
			`agent -p --resume c --approve-mcps --trust --workspace '/o'\''b' --output-format stream-json 'it'\''s'`},
	} {
		got, err := tc.c.build()
		if err != nil || got != tc.want {
			t.Errorf("%s：\n got %q (%v)\nwant %q", tc.name, got, err, tc.want)
		}
	}
}

func TestHeadlessCmdSDKGolden(t *testing.T) {
	const (
		bin  = "~/.local/bin/relaymesh-sdk-agent"
		head = "-p --resume chat-1 --approve-mcps --trust --workspace '/work/app' --output-format stream-json"
	)
	base := headlessCmd{Bin: bin, ChatID: "chat-1", Dir: "/work/app", Prompt: "hello"}
	for _, tc := range []struct {
		name string
		sdk  store.HeadlessSDK
		want string
	}{
		{"全默认（没有工作流编号：不带 --name）", store.HeadlessRun{Engine: "sdk"}.EffectiveSDK(),
			bin + " " + head + " --mode agent --mcp all --settings on --sub-agents off --rss-limit-mb 4096 'hello'"},
		{"按工作流派生智能体名", store.HeadlessRun{Engine: "sdk", WorkflowID: "wf-1"}.EffectiveSDK(),
			bin + " " + head + " --mode agent --mcp all --settings on --sub-agents off --rss-limit-mb 4096 --name 'RelayMesh wf-1' 'hello'"},
		{"规划模式", store.HeadlessSDK{Mode: "plan"},
			bin + " " + head + " --mode plan --mcp all --settings on --sub-agents off --rss-limit-mb 4096 'hello'"},
		{"只转 RelayMesh 自己的 MCP", store.HeadlessSDK{MCP: "workflow"},
			bin + " " + head + " --mode agent --mcp workflow --settings on --sub-agents off --rss-limit-mb 4096 'hello'"},
		{"MCP 全关", store.HeadlessSDK{MCP: "off"},
			bin + " " + head + " --mode agent --mcp off --settings on --sub-agents off --rss-limit-mb 4096 'hello'"},
		{"关掉设置层", store.HeadlessSDK{Settings: sdkBool(false)},
			bin + " " + head + " --mode agent --mcp all --settings off --sub-agents off --rss-limit-mb 4096 'hello'"},
		{"设置层显式开", store.HeadlessSDK{Settings: sdkBool(true)},
			bin + " " + head + " --mode agent --mcp all --settings on --sub-agents off --rss-limit-mb 4096 'hello'"},
		{"允许子 Agent", store.HeadlessSDK{SubAgents: true},
			bin + " " + head + " --mode agent --mcp all --settings on --sub-agents on --rss-limit-mb 4096 'hello'"},
		{"Max 与模型参数", store.HeadlessSDK{Max: true, ModelParams: []string{"effort=high", "ctx=1m"}},
			bin + " " + head + " --mode agent --mcp all --settings on --sub-agents off --rss-limit-mb 4096 --max on --model-param 'effort=high' --model-param 'ctx=1m' 'hello'"},
		{"名称里有单引号与空格（单引号包裹）", store.HeadlessSDK{Name: "O'Brien's agent $HOME"},
			bin + " " + head + ` --mode agent --mcp all --settings on --sub-agents off --rss-limit-mb 4096 --name 'O'\''Brien'\''s agent $HOME' 'hello'`},
		{"桥内存上限调高", store.HeadlessSDK{RSSLimitMB: intp(8192)},
			bin + " " + head + " --mode agent --mcp all --settings on --sub-agents off --rss-limit-mb 8192 'hello'"},
		{"桥内存不限（0 要明写，不能被当成没设）", store.HeadlessSDK{RSSLimitMB: intp(0)},
			bin + " " + head + " --mode agent --mcp all --settings on --sub-agents off --rss-limit-mb 0 'hello'"},
		{"桥内存上限与别的开关并存", store.HeadlessSDK{Max: true, RSSLimitMB: intp(2048), Name: "n"},
			bin + " " + head + " --mode agent --mcp all --settings on --sub-agents off --rss-limit-mb 2048 --max on --name 'n' 'hello'"},
		{"全部开关一起", store.HeadlessSDK{Mode: "plan", MCP: "workflow", Settings: sdkBool(false), SubAgents: true, Max: true, ModelParams: []string{"a=1"}, Name: "n", RSSLimitMB: intp(1024)},
			bin + " " + head + " --mode plan --mcp workflow --settings off --sub-agents on --rss-limit-mb 1024 --max on --model-param 'a=1' --name 'n' 'hello'"},
	} {
		c := base
		sdk := tc.sdk
		c.SDK = &sdk
		got, err := c.build()
		if err != nil || got != tc.want {
			t.Errorf("%s：\n got %q (%v)\nwant %q", tc.name, got, err, tc.want)
		}
	}
}

// SDK 参数只插在 `--output-format stream-json` 与提示词之间：去掉它们，剩下的与 CLI 引擎的命令完全相同；
// 三种接对话的方式（续聊 / 新会话 / 最近会话）与 --model / --force 都照旧。
func TestHeadlessCmdSDKOnlyInsertsBeforePrompt(t *testing.T) {
	sdk := store.HeadlessRun{Engine: "sdk", WorkflowID: "wf"}.EffectiveSDK()
	for _, base := range []headlessCmd{
		{Bin: "x", ChatID: "chat-1", Dir: "/w", Prompt: "p q", Model: "m-1", Posture: store.HeadlessPostureForce},
		{Bin: "x", New: true, Dir: "/w", Prompt: "p"},
		{Bin: "x", Continue: true, Dir: "/w", Prompt: "p", Model: "m"},
	} {
		cli, err := base.build()
		if err != nil {
			t.Fatal(err)
		}
		c := base
		c.SDK = &sdk
		got, err := c.build()
		if err != nil {
			t.Fatal(err)
		}
		const marker = " --output-format stream-json "
		i := strings.Index(cli, marker)
		if i < 0 {
			t.Fatalf("CLI 命令里没有 %q：%s", marker, cli)
		}
		wantPrefix := cli[:i+len(marker)] + "--mode agent --mcp all --settings on --sub-agents off --rss-limit-mb 4096 --name 'RelayMesh wf' "
		if got != wantPrefix+cli[i+len(marker):] {
			t.Errorf("SDK 命令应是 CLI 命令在提示词前插入 SDK 参数：\n got %s\nwant %s", got, wantPrefix+cli[i+len(marker):])
		}
	}
}

func TestHeadlessCmdSDKRejectsBadValues(t *testing.T) {
	base := headlessCmd{Bin: "x", ChatID: "c", Dir: "/w", Prompt: "p"}
	for _, tc := range []struct {
		name string
		sdk  store.HeadlessSDK
		want string
	}{
		{"模式注入", store.HeadlessSDK{Mode: "agent; touch /tmp/pwn"}, "模式"},
		{"模式未知", store.HeadlessSDK{Mode: "ask"}, "模式"},
		{"MCP 注入", store.HeadlessSDK{MCP: "all`id`"}, "MCP"},
		{"MCP 未知", store.HeadlessSDK{MCP: "none"}, "MCP"},
		{"模型参数注入（分号）", store.HeadlessSDK{ModelParams: []string{"a=b;id"}}, "模型参数"},
		{"模型参数注入（命令替换）", store.HeadlessSDK{ModelParams: []string{"a=$(id)"}}, "模型参数"},
		{"模型参数注入（引号）", store.HeadlessSDK{ModelParams: []string{"a='x'"}}, "模型参数"},
		{"模型参数没有等号", store.HeadlessSDK{ModelParams: []string{"effort"}}, "模型参数"},
		{"模型参数过多", store.HeadlessSDK{ModelParams: []string{"a=1", "b=1", "c=1", "d=1", "e=1", "f=1", "g=1", "h=1", "i=1"}}, "模型参数"},
		{"名称含换行", store.HeadlessSDK{Name: "a\nb"}, "控制字符"},
		{"名称含 NUL", store.HeadlessSDK{Name: "a\x00b"}, "控制字符"},
		{"名称超长", store.HeadlessSDK{Name: strings.Repeat("x", 81)}, "最长"},
		{"桥内存上限为负", store.HeadlessSDK{RSSLimitMB: intp(-1)}, "桥内存上限"},
		{"桥内存上限过小", store.HeadlessSDK{RSSLimitMB: intp(10)}, "桥内存上限"},
		{"桥内存上限过大", store.HeadlessSDK{RSSLimitMB: intp(store.MaxSDKRSSLimitMB + 1)}, "桥内存上限"},
	} {
		c := base
		sdk := tc.sdk
		c.SDK = &sdk
		got, err := c.build()
		if err == nil || got != "" {
			t.Errorf("%s：应当拒绝，得到 %q (%v)", tc.name, got, err)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s：错误应提到 %q：%v", tc.name, tc.want, err)
		}
		if strings.Contains(err.Error(), store.ErrInvalidLauncher.Error()) {
			t.Errorf("%s：面向用户的错误不该带内部前缀：%v", tc.name, err)
		}
	}
	// 其余的前置校验照旧（CLI 引擎一样）：可执行文件、对话编号、目录。
	bad := base
	bad.SDK = &store.HeadlessSDK{}
	bad.Bin = "x; id"
	if _, err := bad.build(); err == nil {
		t.Error("SDK 命令的可执行文件也要校验")
	}
}

func TestHeadlessCmdSDKRefusesWindowsHost(t *testing.T) {
	sdk := store.HeadlessRun{Engine: "sdk"}.EffectiveSDK()
	got, err := headlessCmd{Windows: true, Bin: `C:\bin\agent.cmd`, ChatID: "c", Dir: `C:\w`, Prompt: "p", SDK: &sdk}.build()
	if err == nil || got != "" || !strings.Contains(err.Error(), "Windows") {
		t.Fatalf("Windows 主机上的 SDK 引擎应当被拒绝并说明原因：%q %v", got, err)
	}
	// CLI 引擎在 Windows 主机上照旧。
	if got, err := (headlessCmd{Windows: true, Bin: `C:\bin\agent.cmd`, ChatID: "c", Dir: `C:\w`, Prompt: "p"}).build(); err != nil || !strings.HasPrefix(got, "& ") {
		t.Fatalf("Windows 上的 CLI 命令不该变：%q %v", got, err)
	}
}

func TestSDKOptionsAndEngineHelpers(t *testing.T) {
	if sdkOptionsOf(store.HeadlessRun{WorkflowID: "w"}) != nil || engineTag(store.HeadlessRun{WorkflowID: "w"}) != "" {
		t.Fatal("CLI 引擎不该有 SDK 开关与引擎标记")
	}
	run := store.HeadlessRun{WorkflowID: "wf-9", Engine: "sdk", SDK: &store.HeadlessSDK{Mode: "plan"}}
	s := sdkOptionsOf(run)
	if s == nil || s.Mode != "plan" || s.MCP != "all" || !s.SettingsOn() || s.Name != "RelayMesh wf-9" || engineTag(run) != "sdk" {
		t.Fatalf("SDK 引擎的开关应补齐默认值：%+v", s)
	}
	s.Mode = "agent" // 改返回值不影响预设
	if run.SDK.Mode != "plan" {
		t.Fatal("sdkOptionsOf 不该共享预设的内存")
	}

	for cmd, want := range map[string]bool{
		"~/.local/bin/relaymesh-sdk-agent -p --resume c --approve-mcps --trust --workspace '/w' --output-format stream-json --mode agent --mcp all --settings on --sub-agents off 'x'": true,
		"agent -p --resume c --approve-mcps --trust --workspace '/w' --output-format stream-json 'x'":                                                                                  false,
		"agent -p --resume c --workspace '/w' --output-format stream-json 'say --sub-agents --settings'":                                                                               false, // 提示词里提到不算
		"agent -p --resume c --workspace '/w' --output-format stream-json 'a --sub-agents b --settings c'":                                                                             false,
		"agent -p --resume c --workspace '/w' --output-format stream-json 'x --output-format stream-json --mode agent --settings on --sub-agents off'":                                 false, // 提示词里整段照抄也骗不了
		"~/bin/sdk -p --workspace '/w' --output-format stream-json --mode plan --mcp off --settings off --sub-agents on 'x'":                                                           true,
		"": false,
	} {
		if got := isSDKCommand(cmd); got != want {
			t.Errorf("isSDKCommand(%q) = %v，想要 %v", cmd, got, want)
		}
	}
}

// ---------- 流解析 ----------

const (
	lnStats1 = `{"type":"system","subtype":"rm_stats","session_id":"s","t":1700000000123,"rss_mb":321,"procs":4,"cpu_pct":12.5,"peak_mb":400}`
	lnStats2 = `{"type":"system","subtype":"rm_stats","session_id":"s","t":1700000005123,"rss_mb":350,"procs":5,"cpu_pct":3,"peak_mb":420}`
)

// rm_stats 是旁路数据：不产生任何状态信号，只留最新一条给运行监视取走。
func TestStreamParserRMStatsIsSideChannel(t *testing.T) {
	var p streamParser
	if sigs := p.Feed([]byte(lnStats1 + "\n")); len(sigs) != 0 {
		t.Fatalf("rm_stats 不该产生状态信号：%+v", sigs)
	}
	st := p.takeStats()
	if st == nil || st.T != 1700000000123 || st.RSSMB != 321 || st.Procs != 4 || st.CPUPct != 12.5 || st.PeakMB != 400 {
		t.Fatalf("rm_stats 解析不对：%+v", st)
	}
	if p.takeStats() != nil {
		t.Fatal("takeStats 取走之后应当清空")
	}

	// 一次喂入多条：最新一条胜出；夹在中间的真实信号照常产生。
	sigs := p.Feed([]byte(lnStats1 + "\n" + lnThink + "\n" + lnStats2 + "\n"))
	if len(sigs) != 1 || sigs[0].Name != agentstate.EvThought {
		t.Fatalf("夹在 rm_stats 之间的 thinking 应当照常产生信号：%+v", sigs)
	}
	if st := p.takeStats(); st == nil || st.RSSMB != 350 || st.Procs != 5 {
		t.Fatalf("最新一条应胜出：%+v", st)
	}

	// 半行留在缓冲里，补上换行才算；末尾没有换行的最后一行要 Flush。
	p.Feed([]byte(lnStats1[:40]))
	if p.takeStats() != nil {
		t.Fatal("半行不该产生资源数据")
	}
	p.Feed([]byte(lnStats1[40:] + "\n"))
	if st := p.takeStats(); st == nil || st.RSSMB != 321 {
		t.Fatalf("补全之后应当读到：%+v", st)
	}
	p.Feed([]byte(lnStats2))
	if p.takeStats() != nil {
		t.Fatal("没有换行的行在 Flush 之前不算")
	}
	p.Flush()
	if st := p.takeStats(); st == nil || st.RSSMB != 350 {
		t.Fatalf("Flush 之后应当读到末尾那行：%+v", st)
	}
}

func TestStreamParserRMStatsOnlyFromSystemRMStats(t *testing.T) {
	var p streamParser
	for _, ln := range []string{
		`{"type":"result","subtype":"success","is_error":false,"result":"ok","peak_mb":900,"rss_mb":1}`, // result 里的峰值不是采样行
		`{"type":"assistant","subtype":"x","rss_mb":5,"procs":1}`,
		`{"type":"system","subtype":"init","session_id":"s","rss_mb":5}`,
		`{"type":"system","subtype":"future_thing","rss_mb":5}`,  // 不认识的 system 子类型照旧忽略
		`{"type":"system","subtype":"rm_stats","rss_mb":"lots"}`, // 数字类型不对：整行当没看见
		`not json {"type":"system","subtype":"rm_stats","rss_mb":1}`,
	} {
		p.Feed([]byte(ln + "\n"))
		if st := p.takeStats(); st != nil {
			t.Errorf("%s 不该产生资源数据：%+v", ln, st)
		}
	}
	// init 仍然给出 prompt 信号与对话编号；未知 system 子类型不产生信号。
	sigs := p.Feed([]byte(`{"type":"system","subtype":"init","session_id":"conv-7"}` + "\n" + `{"type":"system","subtype":"future_thing"}` + "\n"))
	if len(sigs) != 1 || sigs[0].Conv != "conv-7" {
		t.Fatalf("init 应照旧给出信号，未知子类型不给：%+v", sigs)
	}
	// 缺口之后的残行作废，也不留资源数据。
	p.Resync()
	p.Feed([]byte(lnStats1 + "\n")) // 被丢弃的残行
	if p.takeStats() != nil {
		t.Fatal("缺口后的残行不该产生资源数据")
	}
	p.Feed([]byte(lnStats2 + "\n"))
	if st := p.takeStats(); st == nil || st.RSSMB != 350 {
		t.Fatalf("残行之后的下一行应恢复：%+v", st)
	}
}

func TestExtractRunSDK(t *testing.T) {
	result := func(peak int) string {
		return `{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s","peak_mb":` + itoa(peak) + `}`
	}
	for _, tc := range []struct {
		name string
		in   string
		want *RunSDKView // nil = 没有数据
	}{
		{"没有任何数据", lnInit + "\n" + lnResultOK + "\n", nil},
		{"空输出", "", nil},
		{"只有 result 的峰值", lnInit + "\n" + result(512) + "\n", &RunSDKView{PeakMB: 512}},
		{"最后一条采样 + result 峰值取较大者", lnStats1 + "\n" + lnStats2 + "\n" + result(900) + "\n",
			&RunSDKView{RSSMB: 350, Procs: 5, CPUPct: 3, PeakMB: 900}},
		{"采样行的峰值更大", lnStats2 + "\n" + result(100) + "\n", &RunSDKView{RSSMB: 350, Procs: 5, CPUPct: 3, PeakMB: 420}},
		{"没有 result（被取消 / 预览截断）：只看采样", lnStats1 + "\n", &RunSDKView{RSSMB: 321, Procs: 4, CPUPct: 12.5, PeakMB: 400}},
		{"预览开头是半行、结尾是半行", `e":"rm_stats","rss_mb":1}` + "\n" + lnStats1 + "\n" + `{"type":"result","peak_mb":9`, &RunSDKView{RSSMB: 321, Procs: 4, CPUPct: 12.5, PeakMB: 400}},
		{"最后一个 result 之前的更大峰值也算", result(700) + "\n" + result(300) + "\n", &RunSDKView{PeakMB: 700}},
		{"非 JSON 行与别的 JSON 行", "Error: boom\n{\"type\":\"assistant\"}\n" + lnStats2 + "\n", &RunSDKView{RSSMB: 350, Procs: 5, CPUPct: 3, PeakMB: 420}},
		// 只认 type=system 的 rm_stats 与 type=result 的 peak_mb：别的类型即使带了同名字段也不算。
		{"别的类型叫 rm_stats 不算采样", `{"type":"assistant","subtype":"rm_stats","rss_mb":999,"procs":9,"cpu_pct":99}` + "\n", nil},
		{"非 result 行里的 peak_mb 不算", `{"type":"system","subtype":"init","session_id":"s","peak_mb":999}` + "\n" + `{"type":"assistant","peak_mb":888}` + "\n", nil},
		{"别的类型的字段不改写已有数据", lnStats1 + "\n" + `{"type":"assistant","subtype":"rm_stats","rss_mb":999}` + "\n" + `{"type":"user","peak_mb":5000}` + "\n",
			&RunSDKView{RSSMB: 321, Procs: 4, CPUPct: 12.5, PeakMB: 400}},
	} {
		got := extractRunSDK(tc.in)
		switch {
		case tc.want == nil:
			if got != nil {
				t.Errorf("%s：应没有数据，得到 %+v", tc.name, got)
			}
		case got == nil:
			t.Errorf("%s：应有数据 %+v，得到 nil", tc.name, tc.want)
		default:
			g := *got
			if g.Live {
				t.Errorf("%s：终局数据不该标 live", tc.name)
			}
			g.At = nil
			if g != *tc.want {
				t.Errorf("%s：\n got %+v\nwant %+v", tc.name, g, *tc.want)
			}
		}
	}
	// 有采样行时带采样时间（垫片时钟）；只有 result 峰值时没有。
	if v := extractRunSDK(lnStats1 + "\n"); v == nil || v.At == nil || v.At.UnixMilli() != 1700000000123 {
		t.Fatalf("采样时间应取行里的 t：%+v", v)
	}
	if v := extractRunSDK(result(10) + "\n"); v == nil || v.At != nil {
		t.Fatalf("只有 result 峰值时不该编一个采样时间：%+v", v)
	}
}

// 采样时间的来源：行里的 t（垫片的时钟）优先；行里没有就用读到它的时间（实时视图）；两者都没有（终局提取）就不编一个。
func TestSDKRMStatsViewSamplingTime(t *testing.T) {
	now := time.Unix(1700000500, 0)
	if v := (rmStats{T: 1700000000123, RSSMB: 5}).view(true, now); v.At == nil || v.At.UnixMilli() != 1700000000123 || !v.Live {
		t.Fatalf("行里有 t 时取行里的：%+v", v)
	}
	if v := (rmStats{RSSMB: 5}).view(true, now); v.At == nil || !v.At.Equal(now) {
		t.Fatalf("行里没有 t 时用读到它的时间：%+v", v)
	}
	if v := (rmStats{RSSMB: 5}).view(false, time.Time{}); v.At != nil {
		t.Fatalf("行里没有 t、也没有读到时间时不该编一个：%+v", v)
	}
	// t 是负数同样当没有（不是 1970 年之前的采样）。
	if v := (rmStats{T: -5}).view(true, now); v.At == nil || !v.At.Equal(now) {
		t.Fatalf("负的 t 当没有：%+v", v)
	}
	// 终局提取：采样行没有 t 时，视图里也没有采样时间。
	if v := extractRunSDK(`{"type":"system","subtype":"rm_stats","rss_mb":5,"procs":1,"cpu_pct":0}` + "\n"); v == nil || v.At != nil || v.RSSMB != 5 {
		t.Fatalf("没有 t 的采样行：%+v", v)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// ---------- 预设存取与运行（经 REST、假主机） ----------

func TestSDKPresetSaveNormalizesAndRejects(t *testing.T) {
	f := newExecFixture(t)
	// 全是默认值：引擎规整成 sdk、SDK 开关收成空；CLI 预设不带这两个字段。
	f.saveLauncher(t, "p1", "SDK 默认", map[string]any{"workflow_id": "w", "engine": " SDK ", "sdk": map[string]any{"mode": "AGENT", "mcp": "all", "settings": true}})
	run := f.presetRun(t, "p1")
	if run.Engine != "sdk" || run.SDK != nil || run.EffectiveBin() != store.DefaultSDKBin {
		t.Fatalf("全默认的 SDK 预设存成：%+v", run)
	}
	f.saveLauncher(t, "p2", "SDK 改过", map[string]any{"workflow_id": "w", "engine": "sdk", "sdk": map[string]any{"mode": "Plan", "settings": false, "model_params": []string{" effort=high "}}})
	run = f.presetRun(t, "p2")
	if run.SDK == nil || run.SDK.Mode != "plan" || run.SDK.Settings == nil || *run.SDK.Settings || len(run.SDK.ModelParams) != 1 || run.SDK.ModelParams[0] != "effort=high" {
		t.Fatalf("改过的开关应规整后存下：%+v", run.SDK)
	}
	f.saveLauncher(t, "p3", "CLI", map[string]any{"workflow_id": "w", "engine": "cli", "sdk": map[string]any{"mode": "plan"}})
	if run = f.presetRun(t, "p3"); run.Engine != "" || run.SDK != nil {
		t.Fatalf("CLI 预设不该留下 SDK 配置：%+v", run)
	}
	// 桥内存上限（#400）：与默认相同的收成空；0 = 不限要保留；别的值原样存。
	f.saveLauncher(t, "p4", "上限=默认", map[string]any{"workflow_id": "w", "engine": "sdk", "sdk": map[string]any{"rss_limit_mb": store.DefaultSDKRSSLimitMB}})
	if run = f.presetRun(t, "p4"); run.SDK != nil {
		t.Fatalf("与默认相同的上限不该留在存档里：%+v", run.SDK)
	}
	f.saveLauncher(t, "p5", "上限=不限", map[string]any{"workflow_id": "w", "engine": "sdk", "sdk": map[string]any{"rss_limit_mb": 0}})
	if run = f.presetRun(t, "p5"); run.SDK == nil || run.SDK.RSSLimitMB == nil || *run.SDK.RSSLimitMB != 0 {
		t.Fatalf("0 = 不限应存下：%+v", run.SDK)
	}
	f.saveLauncher(t, "p6", "上限=16 GB", map[string]any{"workflow_id": "w", "engine": "sdk", "sdk": map[string]any{"rss_limit_mb": 16384}})
	if run = f.presetRun(t, "p6"); run.SDK == nil || run.SDK.RSSLimitMB == nil || *run.SDK.RSSLimitMB != 16384 || run.EffectiveSDK().EffectiveRSSLimitMB() != 16384 {
		t.Fatalf("自定的上限应原样存下并生效：%+v", run.SDK)
	}

	for name, body := range map[string]map[string]any{
		"不认识的引擎":  {"workflow_id": "w", "engine": "codex"},
		"模式写错":    {"workflow_id": "w", "engine": "sdk", "sdk": map[string]any{"mode": "ask"}},
		"名称含换行":   {"workflow_id": "w", "engine": "sdk", "sdk": map[string]any{"name": "a\nb"}},
		"参数注入":    {"workflow_id": "w", "engine": "sdk", "sdk": map[string]any{"model_params": []string{"a=b;id"}}},
		"桥内存上限过小": {"workflow_id": "w", "engine": "sdk", "sdk": map[string]any{"rss_limit_mb": 10}},
		"桥内存上限为负": {"workflow_id": "w", "engine": "sdk", "sdk": map[string]any{"rss_limit_mb": -5}},
	} {
		res := f.env.putLauncher("/api/v1/terminal/launchers/bad", map[string]any{
			"name": "x", "host": f.a.code, "dir": "/work/app", "kind": "headless", "run": body,
		}, f.adm...)
		if res.Status != 400 {
			t.Errorf("%s：应返回 400，得到 %d %s", name, res.Status, res.Raw)
		}
	}
}

// 预设运行：SDK 引擎的命令里带上全部开关；CLI 引擎的命令里一个都没有；白名单提示只给 CLI。
func TestSDKPresetRunSubmitsSDKCommand(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{
		"workflow_id": launcherWF, "engine": "sdk", "model": "composer-2",
		"sdk": map[string]any{"mode": "plan", "mcp": "workflow", "settings": false, "sub_agents": true, "max": true, "model_params": []string{"effort=high"}, "name": "我的 agent", "rss_limit_mb": 8192},
	})
	// SDK 只接自己记的对话（#396）：夹具里 hook 汇报的 chat-9 是编辑器 / CLI 的对话，与它无关。
	f.rememberSDKConv(t, launcherWF, "agent-sdk-7")
	f.completeWith(launcherResultOut)
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Engine != "sdk" || plan.ConversationID != "agent-sdk-7" || plan.Posture != store.HeadlessPostureAllowlist {
		t.Fatalf("运行计划不对：%+v", plan)
	}
	for _, w := range plan.Warnings {
		if strings.Contains(w, "--force") || strings.Contains(w, "permissions.allow") {
			t.Errorf("白名单提示是 CLI 的概念，SDK 运行不该带：%s", w)
		}
	}
	rec := f.dbRun(t, plan.RunID)
	const wantHead = "~/.local/bin/relaymesh-sdk-agent -p --resume agent-sdk-7 --approve-mcps --trust --model 'composer-2' --workspace '/work/app' " +
		"--output-format stream-json --mode plan --mcp workflow --settings off --sub-agents on --rss-limit-mb 8192 --max on --model-param 'effort=high' --name '我的 agent' '"
	if !strings.HasPrefix(rec.Command, wantHead) || !strings.HasSuffix(rec.Command, "'") {
		t.Fatalf("提交给主机的命令不对：\n%s\n想要开头：%s", rec.Command, wantHead)
	}
	if strings.Count(rec.Command, "--mode ") != 1 || strings.Contains(rec.Command, "--force") {
		t.Errorf("开关只能出现一次，白名单姿态不带 --force：%s", rec.Command)
	}
	f.waitRunFinal(t, plan.RunID)
}

func TestSDKPresetRunDefaultsAreExplicitInCommand(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF, "engine": "sdk", "posture": "force", "conversation_id": "chat-9"})
	f.completeWith(launcherResultOut)
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	rec := f.dbRun(t, plan.RunID)
	const wantHead = "~/.local/bin/relaymesh-sdk-agent -p --resume chat-9 --approve-mcps --trust --force --workspace '/work/app' " +
		"--output-format stream-json --mode agent --mcp all --settings on --sub-agents off --rss-limit-mb 4096 --name 'RelayMesh wf-launch' '"
	if !strings.HasPrefix(rec.Command, wantHead) {
		t.Fatalf("默认开关也要明写在命令里：\n%s", rec.Command)
	}
	f.waitRunFinal(t, plan.RunID)
}

func TestCLIPresetRunHasNoSDKFlagsAndKeepsAllowlistWarning(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF})
	f.completeWith(launcherResultOut)
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	rec := f.dbRun(t, plan.RunID)
	for _, flag := range []string{"--mode", "--mcp", "--settings", "--sub-agents", "--rss-limit-mb", "--name", "--model-param", "--max"} {
		if strings.Contains(rec.Command, " "+flag+" ") {
			t.Errorf("CLI 命令里不该有 SDK 开关 %s：%s", flag, rec.Command)
		}
	}
	if !strings.HasPrefix(rec.Command, "agent -p --resume chat-9 ") || plan.Engine != "" {
		t.Fatalf("CLI 预设运行变了：%q engine=%q", rec.Command, plan.Engine)
	}
	warned := false
	for _, w := range plan.Warnings {
		warned = warned || strings.Contains(w, "permissions.allow")
	}
	if !warned {
		t.Errorf("CLI 的白名单提示应保留：%v", plan.Warnings)
	}
	f.waitRunFinal(t, plan.RunID)
	// 运行现状的 JSON 里没有 engine / sdk 键：旧界面与旧脚本看到的和以前完全一样。
	rv := f.env.hub.guardian.runViewOf(context.Background(), *f.dbRun(t, plan.RunID), time.Now())
	b, _ := json.Marshal(rv)
	if strings.Contains(string(b), `"engine"`) || strings.Contains(string(b), `"sdk"`) {
		t.Fatalf("CLI 运行的现状里不该出现 engine / sdk：%s", b)
	}
	b, _ = json.Marshal(plan)
	if strings.Contains(string(b), `"engine"`) {
		t.Fatalf("CLI 的运行计划里不该出现 engine：%s", b)
	}
}

func TestSDKPresetOnWindowsHostIsRefused(t *testing.T) {
	f := newExecFixture(t)
	win, wsim := f.addWindowsHost(t, "powershell")
	f.savePresetOn(t, "pw", win.code, `C:\work\app`, map[string]any{"workflow_id": launcherWF, "engine": "sdk"})
	f.rememberSDKConv(t, launcherWF, "agent-sdk-7") // SDK 预设要有它自己记的对话才走到「拼命令」这一步，拒绝的原因才是 Windows
	_, err := f.runLauncher("pw")
	var we *wakeError
	if !errors.As(err, &we) || we.Code != "headless_command" || !strings.Contains(we.Message, "Windows") {
		t.Fatalf("Windows 主机上的 SDK 预设应被拒绝并说明原因：%v", err)
	}
	time.Sleep(50 * time.Millisecond) // 给「万一提交了」的运行一点到达时间
	if wsim.runCount() != 0 {
		t.Fatalf("被拒绝的运行不该到达主机：%d", wsim.runCount())
	}
}

const sdkRunOut = `{"type":"system","subtype":"init","session_id":"agent-sdk-1"}` + "\n" +
	lnStats1 + "\n" + lnStats2 + "\n" +
	`{"type":"result","subtype":"success","is_error":false,"result":"做完了","session_id":"agent-sdk-1","peak_mb":436}` + "\n"

// 结束后的运行现状：引擎、对话编号（SDK 的 agentId）与资源数据（最后一条采样 + 峰值）。
func TestRunViewShowsSDKEngineAndResources(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF, "engine": "sdk", "posture": "force", "conversation_id": "chat-9"})
	f.completeWith(sdkRunOut)
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	rec := f.waitRunFinal(t, plan.RunID)
	rv := f.env.hub.guardian.runViewOf(context.Background(), *rec, time.Now())
	if rv.Engine != "sdk" || rv.SDK == nil {
		t.Fatalf("SDK 运行的现状应带引擎与资源：%+v", rv)
	}
	if rv.SDK.RSSMB != 350 || rv.SDK.Procs != 5 || rv.SDK.CPUPct != 3 || rv.SDK.PeakMB != 436 || rv.SDK.Live || rv.SDK.At == nil {
		t.Fatalf("资源数据不对：%+v", rv.SDK)
	}
	if rv.Reply != "做完了" || rv.Conversation != "chat-9" {
		t.Fatalf("回复与对话编号照旧：%q %q", rv.Reply, rv.Conversation)
	}
	b, _ := json.Marshal(rv)
	if !strings.Contains(string(b), `"engine":"sdk"`) || !strings.Contains(string(b), `"sdk":{"rss_mb":350,"procs":5,"cpu_pct":3,"peak_mb":436,`) {
		t.Fatalf("现状的 JSON 形态不对：%s", b)
	}

	// 预设清单里「最近一次运行」同样带上。
	views, err := f.env.hub.guardian.launcherRunViews(context.Background(), time.Now())
	if err != nil || views[id].Engine != "sdk" || views[id].SDK == nil || views[id].SDK.PeakMB != 436 {
		t.Fatalf("预设清单的最近一次运行应带资源：%+v %v", views[id], err)
	}
}

// 没有采样（非 Linux 主机、取消得太早）的 SDK 运行：有引擎标记，没有资源数据，也不报错。
func TestRunViewSDKWithoutStats(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF, "engine": "sdk", "posture": "force", "conversation_id": "chat-9"})
	f.completeWith(launcherResultOut)
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	rv := f.env.hub.guardian.runViewOf(context.Background(), *f.waitRunFinal(t, plan.RunID), time.Now())
	if rv.Engine != "sdk" || rv.SDK != nil {
		t.Fatalf("没有采样数据时只该有引擎标记：%+v", rv)
	}
}

// 会话页的预设列表：SDK 预设带引擎标记，不给白名单提示；CLI 预设照旧。
func TestSessionLaunchersShowEngine(t *testing.T) {
	f := sessionFixture(t) // 工作流 wf-session：对话 chat-s1、主机 exec-host、目录 /work/app
	// SDK 预设只接固定的编号或它自己记的对话，不看 hook 汇报的对话（#396）；这里固定成 chat-s1，预览命令才好与 CLI 预设对照。
	f.saveLauncherAt(t, "psdk", "SDK 预设", f.a.code, "/work/app", map[string]any{"workflow_id": sessWF, "engine": "sdk", "conversation_id": sessConv})
	f.saveLauncherAt(t, "pcli", "CLI 预设", f.a.code, "/work/app", map[string]any{"workflow_id": sessWF})
	v := f.sessionLaunchers(t, sessWF)
	byID := map[string]SessionLauncherView{}
	for _, p := range v.Presets {
		byID[p.ID] = p
	}
	sdk, cli := byID["psdk"], byID["pcli"]
	if sdk.ID == "" || cli.ID == "" {
		t.Fatalf("两条预设都应出现：%+v", v.Presets)
	}
	if sdk.Engine != "sdk" || cli.Engine != "" {
		t.Fatalf("引擎标记不对：sdk=%q cli=%q", sdk.Engine, cli.Engine)
	}
	if !strings.Contains(sdk.Command, "--resume chat-s1 ") || !strings.Contains(sdk.Command, " --mode agent --mcp all --settings on --sub-agents off ") || strings.Contains(cli.Command, " --mode ") {
		t.Fatalf("预览命令不对：\nsdk=%s\ncli=%s", sdk.Command, cli.Command)
	}
	has := func(ws []string) bool {
		for _, w := range ws {
			if strings.Contains(w, "permissions.allow") {
				return true
			}
		}
		return false
	}
	if has(sdk.Warnings) || !has(cli.Warnings) {
		t.Fatalf("白名单提示只该给 CLI 预设：sdk=%v cli=%v", sdk.Warnings, cli.Warnings)
	}
}

// ---------- 运行中的实时资源数据（运行监视取走 rm_stats） ----------

// submitWatchedSDK 与 submitWatched 相同，只是提交的是 SDK 引擎拼的命令。
func (f *execFixture) submitWatchedSDK(t *testing.T) (*watchOut, string) {
	t.Helper()
	out := &watchOut{f: f}
	idCh := make(chan string, 1)
	f.sim.onRun = func(s *hostSim, m termproto.Run) {
		out.setID(m.ID)
		s.started(m.ID)
		idCh <- m.ID
	}
	sdk := store.HeadlessRun{Engine: "sdk", WorkflowID: watchWF}.EffectiveSDK()
	cmd, err := headlessCmd{Bin: store.DefaultSDKBin, ChatID: watchConv, Dir: "/work/app", Posture: store.HeadlessPostureForce, Prompt: "continue", SDK: &sdk}.build()
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.submitHeadless(context.Background(), headlessSubmit{
		Caller: launcherRunCaller, UserAgent: "test", Machine: f.a.code, Workflow: watchWF, Conversation: watchConv,
		Cwd: "/work/app", Command: cmd, Description: "watch sdk test",
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-idCh:
		if id != res.RunID {
			t.Fatalf("run id mismatch %s vs %s", id, res.RunID)
		}
	case <-time.After(slowMachineWait):
		t.Fatal("假主机没有收到运行")
	}
	return out, res.RunID
}

func TestRunWatchKeepsLatestSDKStatsAndViewShowsThemLive(t *testing.T) {
	f := watchFixture(t)
	out, runID := f.submitWatchedSDK(t)
	if v := f.svc.watch.sdkView(runID); v != nil {
		t.Fatalf("还没有输出时不该有资源数据：%+v", v)
	}

	out.add(jsonLine("system", "init"), lnStats1)
	var live *RunSDKView
	eventually(t, 3*time.Second, "读到第一条资源数据", func() bool {
		live = f.svc.watch.sdkView(runID)
		return live != nil
	})
	if live.RSSMB != 321 || live.Procs != 4 || live.CPUPct != 12.5 || live.PeakMB != 400 || !live.Live || live.At == nil || live.At.UnixMilli() != 1700000000123 {
		t.Fatalf("实时资源数据不对：%+v", live)
	}

	// 运行中的现状带上它；引擎从命令里判断。
	rec := f.dbRun(t, runID)
	rv := f.env.hub.guardian.runViewOf(context.Background(), *rec, time.Now())
	if !rv.Active || rv.Engine != "sdk" || rv.SDK == nil || rv.SDK.RSSMB != 321 || !rv.SDK.Live {
		t.Fatalf("运行中的现状应带实时资源：%+v", rv)
	}

	// 久未收尾的「运行中」记录（已超过判活上限）多半是僵尸：不再显示实时数字，免得冻住的数字误导人。
	if st := f.env.hub.guardian.runViewOf(context.Background(), *rec, time.Now().Add(60*24*time.Hour)); st.Active || st.SDK != nil || st.Engine != "sdk" {
		t.Fatalf("超过判活上限的记录不该再显示实时资源：%+v", st)
	}

	// 更新的一条覆盖旧的。
	out.add(lnStats2)
	eventually(t, 3*time.Second, "读到更新的资源数据", func() bool {
		v := f.svc.watch.sdkView(runID)
		return v != nil && v.RSSMB == 350
	})

	// 资源数据不影响状态信号：监视照常工作（init 之后这个对话在工作中）。
	f.waitView(t, "init 之后对话在工作", func(v store.AgentSessionView) bool { return v.State == "working" })

	// 结束：监视退出、实时数据随之消失；终局的资源数据来自运行记录里的输出预览。
	out.add(`{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"` + watchConv + `","peak_mb":436}`)
	out.finishRun(termproto.RunExited, 0)
	eventually(t, 4*time.Second, "监视退出", func() bool { return !f.svc.watch.watching(runID) })
	if v := f.svc.watch.sdkView(runID); v != nil {
		t.Fatalf("监视退出之后不该再有实时数据：%+v", v)
	}
}

func TestSDKViewOfUnknownRunIsNil(t *testing.T) {
	f := newExecFixture(t)
	if f.svc.watch.sdkView("") != nil || f.svc.watch.sdkView("no-such-run") != nil {
		t.Fatal("没有在监视的运行不该有资源数据")
	}
	var nilWatcher *runWatcher
	if nilWatcher.sdkView("x") != nil {
		t.Fatal("空的 runWatcher 不该 panic")
	}
}

// ---------- 审计、失败原因的程序名、自动续跑 ----------

func TestLauncherRunDetail(t *testing.T) {
	for _, c := range []struct {
		preset, posture, engine string
		keyHub                  bool
		extra, want             string
	}{
		{"p1", "allowlist", "", false, "", "preset=p1 posture=allowlist"},
		{"p1", "force", "sdk", false, "", "preset=p1 posture=force engine=sdk"},
		{"p1", "allowlist", "", false, "via=gui_fallback", "preset=p1 posture=allowlist via=gui_fallback"},
		{"p1", "allowlist", "sdk", false, "via=gui_fallback", "preset=p1 posture=allowlist engine=sdk via=gui_fallback"},
		// Key 由 Hub 保管：多一段 key=hub，排在引擎之后、附注之前。
		{"p1", "force", "sdk", true, "", "preset=p1 posture=force engine=sdk key=hub"},
		{"p1", "allowlist", "sdk", true, "via=gui_fallback", "preset=p1 posture=allowlist engine=sdk key=hub via=gui_fallback"},
	} {
		if got := launcherRunDetail(c.preset, c.posture, c.engine, c.keyHub, c.extra); got != c.want {
			t.Errorf("launcherRunDetail(%q,%q,%q,%t,%q) = %q，想要 %q", c.preset, c.posture, c.engine, c.keyHub, c.extra, got, c.want)
		}
	}
}

// 人点「运行」的审计：SDK 预设多写一段 engine=sdk，CLI 预设的审计行与以前一字不差；两者都不含命令、提示词、对话编号。
func TestLauncherRunRESTAuditNamesTheEngine(t *testing.T) {
	for _, c := range []struct {
		name string
		run  map[string]any
		want string
	}{
		{"SDK", map[string]any{"workflow_id": launcherWF, "engine": "sdk", "conversation_id": "chat-9"}, "preset=p1 posture=allowlist engine=sdk"},
		{"CLI", map[string]any{"workflow_id": launcherWF}, "preset=p1 posture=allowlist"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, id := launcherFixture(t, c.run)
			f.completeWith(launcherResultOut)
			res := f.env.call("POST", "/api/v1/terminal/launchers/"+id+"/run", nil, f.adm...)
			if res.Status != 200 {
				t.Fatalf("运行失败：%d %s", res.Status, res.Raw)
			}
			run, _ := res.Body["run"].(map[string]any)
			if (c.name == "SDK") != (run["engine"] == "sdk") {
				t.Fatalf("响应里的 engine 不对：%s", res.Raw)
			}
			logs := f.env.auditEvents(EvLauncherRun)
			if len(logs) != 1 || logs[0].Detail != c.want || logs[0].RunID != run["run_id"] {
				t.Fatalf("launcher_run 审计应是 %q：%+v", c.want, logs)
			}
			f.waitRunFinal(t, run["run_id"].(string))
		})
	}
}

// GUI 唤醒回退到 SDK 预设：同样在审计里写明引擎（并带 via=gui_fallback），命令是 SDK 引擎拼的。
func TestGuiWakeFallbackToSDKPresetNamesTheEngine(t *testing.T) {
	g := newGuiFixture(t)
	g.saveLauncherAt(t, "p1", "续聊", g.a.code, "/work/app", map[string]any{"workflow_id": guiWF, "engine": "sdk"})
	g.rememberSDKConv(t, guiWF, "agent-sdk-7") // 回退到 SDK 预设时，它只接自己记的对话（#396），不接 GUI 里那个编辑器对话
	g.completeWith(launcherResultOut)
	g.gs.on(guiNotSent(termproto.GuiErrSelectorMissing))

	res := g.mustRun(t, guiWF, "resume", true)
	if res.Fallback == nil || !res.Fallback.OK || res.Fallback.PresetID != "p1" {
		t.Fatalf("应回退到 SDK 预设并成功：%+v", res.Fallback)
	}
	eventually(t, 2*time.Second, "假主机收到回退的运行", func() bool { return g.sim.runCount() >= 1 })
	rows := g.guiAudits(t, EvLauncherRun)
	if len(rows) != 1 || rows[0].Detail != "preset=p1 posture=allowlist engine=sdk via=gui_fallback" {
		t.Fatalf("回退运行的审计不对：%+v", rows)
	}
	if cmd := g.sim.lastRun().Cmd; !isSDKCommand(cmd) || !strings.HasPrefix(cmd, store.DefaultSDKBin+" ") {
		t.Fatalf("回退运行应是 SDK 引擎的命令：%s", cmd)
	}
}

// 失败原因里的程序名跟着引擎走：SDK 垫片的错误行与 CLI 同格式，但出错的不是 CLI；旧记录（没有命令）与提示词里的字样骗不了它。
func TestRunFailureTextNamesTheProgramThatFailed(t *testing.T) {
	const tail = "RetriableError: [resource_exhausted] Error\n"
	sdk := store.HeadlessRun{Engine: "sdk", WorkflowID: "w"}.EffectiveSDK()
	sdkCmd, err := headlessCmd{Bin: store.DefaultSDKBin, ChatID: "chat-1", Dir: "/work/app", Posture: store.HeadlessPostureForce, Prompt: "hi", SDK: &sdk}.build()
	if err != nil {
		t.Fatal(err)
	}
	cliCmd, err := headlessCmd{Bin: "agent", ChatID: "chat-1", Dir: "/work/app", Posture: store.HeadlessPostureForce, Prompt: "hi"}.build()
	if err != nil {
		t.Fatal(err)
	}
	spoofCmd, err := headlessCmd{Bin: "agent", ChatID: "chat-1", Dir: "/work/app", Posture: store.HeadlessPostureForce, Prompt: "x --output-format stream-json --mode plan y"}.build()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, cmd, want string }{
		{"SDK 引擎", sdkCmd, "Cursor SDK 报了「可重试」的错误：服务端限流，或额度 / 容量用尽（resource_exhausted）"},
		{"CLI 引擎", cliCmd, "Cursor CLI 报了「可重试」的错误：服务端限流，或额度 / 容量用尽（resource_exhausted）"},
		{"提示词里写了 SDK 的开关", spoofCmd, "Cursor CLI 报了「可重试」的错误：服务端限流，或额度 / 容量用尽（resource_exhausted）"},
		{"旧记录没有命令", "", "Cursor CLI 报了「可重试」的错误：服务端限流，或额度 / 容量用尽（resource_exhausted）"},
	} {
		rec := failedRun(tail, 1)
		rec.Command = c.cmd
		e := classifyRunExit(rec)
		if e.Class != ExitRetriable || !e.Retry || !strings.HasPrefix(e.Text, c.want) {
			t.Errorf("%s：%+v，文字应以 %q 开头", c.name, e, c.want)
		}
	}
}

// 自动续跑：出事之后用同一条命令续跑——SDK 的每一个开关都在；失败原因写的是 Cursor SDK。
func TestAutoResumeKeepsEverySDKSwitchAndNamesTheSDK(t *testing.T) {
	f, id := autoFixture(t, map[string]any{
		"engine": "sdk", "posture": "force",
		"sdk": map[string]any{"mode": "plan", "mcp": "off", "settings": false, "max": true, "model_params": []string{"effort=high"}},
	})
	ctx, g, clock := context.Background(), f.env.hub.guardian, f.env.clock
	f.rememberSDKConv(t, launcherWF, "agent-sdk-7") // 续的是 SDK 自己记的对话（#396）
	f.failWith(autoRetriableErr)

	first, err := f.runAt(id)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, autoWait, "假主机收到运行", func() bool { return f.sim.runCount() == 1 })
	firstCmd := f.sim.lastRun().Cmd
	const wantFlags = " --output-format stream-json --mode plan --mcp off --settings off --sub-agents off --rss-limit-mb 4096 --max on --model-param 'effort=high' --name 'RelayMesh "
	if !isSDKCommand(firstCmd) || !strings.Contains(firstCmd, wantFlags) {
		t.Fatalf("首次运行的命令不对：%s", firstCmd)
	}
	if r := f.waitAutoRecords(t, id, 1)[0]; r.FromRun != first.RunID || r.State != store.AutoResumePending || r.Code != "resource_exhausted" {
		t.Fatalf("排期不对：%+v", r)
	}
	texts := f.waitChat(t, "聊天里有结束行与排期行", func(x []string) bool { return chatHas(x, "系统计划 5 分钟后自动续跑") })
	if !chatHas(texts, "已结束：失败", "原因：Cursor SDK 报了「可重试」的错误：服务端限流") || chatHas(texts, "Cursor CLI 报了") {
		t.Fatalf("结束行应写 Cursor SDK 的失败原因：%q", texts)
	}

	f.completeWith(launcherResultOut)
	clock.Advance(5 * time.Minute)
	g.autoResumeTick(ctx, clock.Now())
	eventually(t, autoWait, "假主机收到第二次运行", func() bool { return f.sim.runCount() == 2 })
	if cmd := f.sim.lastRun().Cmd; cmd != firstCmd {
		t.Fatalf("自动续跑的命令应与首次运行完全一样（含全部 SDK 开关）：\n got %s\nwant %s", cmd, firstCmd)
	}
	r := f.autoPreset(t, id).AutoResumes[0]
	if r.State != store.AutoResumeStarted || r.RunID == "" {
		t.Fatalf("开跑后的登记不对：%+v", r)
	}
	f.waitRunFinal(t, r.RunID)
}

// 引擎只看命令：CLI 命令的运行，输出里即使有 rm_stats 这样的行（#407 之后守护进程会写；或者手工包了一层垫片），现状里也不出 engine；
// 资源数据只看输出（有资源行就带），与引擎无关。
func TestRunViewDecidesEngineFromCommandOnly(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF, "posture": "force"})
	f.completeWith(sdkRunOut)
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	rv := f.env.hub.guardian.runViewOf(context.Background(), *f.waitRunFinal(t, plan.RunID), time.Now())
	if rv.Engine != "" {
		t.Fatalf("CLI 运行不该有引擎标记（引擎只看命令）：%+v", rv)
	}
	if rv.SDK == nil || rv.SDK.RSSMB != 350 || rv.SDK.PeakMB != 436 {
		t.Fatalf("输出里的资源行与 result 峰值照常进现状（资源数据只看输出）：%+v", rv.SDK)
	}
}

// 没有执行服务的 Hub（只有预设与界面）上，运行中的 SDK 记录照样能整理成现状：没有实时数据，也不 panic。
func TestRunViewOfActiveSDKRunWithoutExecService(t *testing.T) {
	// 另造一个没有执行服务的空壳 Hub 来测，不去改夹具里正在服务的那一个：夹具里的 Agent 连接收尾时，
	// 服务端协程会并发读 hub.exec，运行中把它改成 nil 再改回来是数据竞争（-race 下还会连累同时在跑的并行用例）。
	g := &guardService{h: &Hub{}}

	sdk := store.HeadlessRun{Engine: "sdk", WorkflowID: "w"}.EffectiveSDK()
	cmd, err := headlessCmd{Bin: store.DefaultSDKBin, ChatID: "chat-1", Dir: "/work/app", Posture: store.HeadlessPostureForce, Prompt: "hi", SDK: &sdk}.build()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rec := model.TerminalRun{RunID: "r-live", State: model.RunRunning, Command: cmd, CreatedAt: now, StartedAt: &now}
	rv := g.runViewOf(context.Background(), rec, now)
	if !rv.Active || rv.Engine != "sdk" || rv.SDK != nil {
		t.Fatalf("没有执行服务时应只有引擎标记：%+v", rv)
	}
}

// 聊天系统行里「什么权限」「最近会话由谁决定」的说法按引擎：SDK 没有白名单 / --force 这套姿态，不能写「只放行白名单」；
// CLI 的每一句都和以前一个字不差。
func TestSDKPlanSummaryAndAutoLineNameTheEngine(t *testing.T) {
	cases := []struct {
		name string
		plan LauncherRunPlan
		want string
	}{
		{"CLI 白名单续聊", LauncherRunPlan{Posture: store.HeadlessPostureAllowlist, Model: "m-1", ConversationID: "chat-1234567890"},
			"非交互续聊 · 接着对话 chat-123… · m-1 · 只放行白名单内的操作"},
		{"CLI force 新会话", LauncherRunPlan{Posture: store.HeadlessPostureForce, NewConversation: true},
			"非交互续聊 · 新开对话 · 默认模型 · 放开全部命令（--force）"},
		{"CLI 最近会话", LauncherRunPlan{Posture: store.HeadlessPostureAllowlist, Continue: true, Model: "m-1"},
			"非交互续聊 · 接着最近的对话（由 Cursor CLI 决定） · m-1 · 只放行白名单内的操作"},
		{"SDK 续聊", LauncherRunPlan{Engine: "sdk", Posture: store.HeadlessPostureAllowlist, Model: "m-1", ConversationID: "agent-123456"},
			"非交互续聊 · 接着对话 agent-12… · m-1 · Cursor SDK 引擎"},
		{"SDK 带着 force 姿态也不写 --force", LauncherRunPlan{Engine: "sdk", Posture: store.HeadlessPostureForce, NewConversation: true},
			"非交互续聊 · 新开对话 · 默认模型 · Cursor SDK 引擎"},
		{"SDK 最近会话", LauncherRunPlan{Engine: "sdk", Posture: store.HeadlessPostureAllowlist, Continue: true, Model: "m-1"},
			"非交互续聊 · 接着最近的对话（由 SDK 垫片 决定） · m-1 · Cursor SDK 引擎"},
		{"SDK 设了时限", LauncherRunPlan{Engine: "sdk", ConversationID: "c1", MaxRunSeconds: 1800},
			"非交互续聊 · 接着对话 c1 · 默认模型 · Cursor SDK 引擎 · 最长运行 30 分钟"},
	}
	for _, c := range cases {
		if got := launcherPlanSummary(c.plan); got != c.want {
			t.Errorf("%s：\n got %q\nwant %q", c.name, got, c.want)
		}
		// 手动运行、项目管理 Agent 运行、会话页运行共用同一段（后者只有 CLI）；自动续跑的系统行自己拼，但权限与最近会话的说法必须一致。
		if got := launcherRunLineText(c.plan); !strings.HasSuffix(got, c.want+"）") {
			t.Errorf("%s：手动运行行 %q 应以 %q 收尾", c.name, got, c.want+"）")
		}
		if got := launcherAgentLineText(c.plan, "项目 Agent"); !strings.HasSuffix(got, c.want+"）") {
			t.Errorf("%s：Agent 运行行 %q 应以 %q 收尾", c.name, got, c.want+"）")
		}
		auto := launcherAutoLineText(c.plan, autoRunInfo{Attempt: 1, Max: 3})
		wantPosture := planPostureText(c.plan)
		if !strings.Contains(auto, " · "+wantPosture+"）") || strings.Contains(auto, "Cursor SDK 引擎") != (c.plan.Engine == "sdk") {
			t.Errorf("%s：自动续跑行 %q 的权限说法应是 %q", c.name, auto, wantPosture)
		}
		if c.plan.Continue && !strings.Contains(auto, convPhrase(c.plan)) {
			t.Errorf("%s：自动续跑行 %q 里应有 %q", c.name, auto, convPhrase(c.plan))
		}
	}
	// 会话页「运行」只有 CLI 引擎：行里的权限说法与以前一字不差。
	if got := sessionRunLineText(LauncherRunPlan{Posture: store.HeadlessPostureAllowlist, Model: "m-1", ConversationID: "chat-1234567890"}); got !=
		"你在会话页运行了非交互续聊（接着对话 chat-123… · m-1 · 只放行白名单内的操作）" {
		t.Errorf("会话页运行行变了：%q", got)
	}
}

// SDK 预设运行时聊天里的发起行：写引擎名，不写「白名单 / --force」（预设里存着什么姿态都一样）。
func TestSDKPresetRunLineDoesNotClaimAnAllowlist(t *testing.T) {
	for _, posture := range []string{"allowlist", "force"} {
		f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF, "engine": "sdk", "posture": posture, "model": "composer-2", "conversation_id": "chat-9"})
		f.completeWith(launcherResultOut)
		plan, err := f.runLauncher(id)
		if err != nil {
			t.Fatal(err)
		}
		f.waitRunFinal(t, plan.RunID)
		var texts []string
		eventually(t, 3*time.Second, "聊天里出现发起行", func() bool {
			texts = f.chatTexts(launcherWF)
			return len(texts) >= 1
		})
		const want = "你手动运行了预设「续聊」（非交互续聊 · 接着对话 chat-9 · composer-2 · Cursor SDK 引擎）"
		if texts[0] != want {
			t.Errorf("姿态 %s：发起行不对：\n got %q\nwant %q", posture, texts[0], want)
		}
		for _, s := range texts {
			if strings.Contains(s, "白名单") || strings.Contains(s, "--force") {
				t.Errorf("姿态 %s：SDK 运行的系统行里不该有白名单 / --force：%q", posture, s)
			}
		}
	}
}

// 最近会话（--continue）的 SDK 运行：发起行与「接上了对话」那一行里决定者都是 SDK 垫片，不是 Cursor CLI；
// 重启后按命令接回的监视也认得出 SDK（restore 那条路）。
func TestSDKContinueRunNamesTheShimAsDecider(t *testing.T) {
	f, id := sourceFixture(t, map[string]any{"source": "continue", "new_conversation": false, "engine": "sdk", "model": "composer-2"})
	f.completeReadable(otherConvOut)
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Continue || plan.Engine != "sdk" {
		t.Fatalf("应是最近会话的 SDK 运行：%+v", plan)
	}
	var texts []string
	eventually(t, 3*time.Second, "聊天里有发起行与「接上了对话」的说明", func() bool {
		texts = f.chatTexts(newConvWF)
		return containsText(texts, "这次运行接上了对话 chat-oth")
	})
	f.waitRunFinal(t, plan.RunID)
	if !containsText(texts, "你手动运行了预设「启用 Agent」（非交互续聊 · 接着最近的对话（由 SDK 垫片 决定） · composer-2 · Cursor SDK 引擎）") {
		t.Errorf("发起行不对：%q", texts)
	}
	if !containsText(texts, "（最近会话：由 SDK 垫片 决定，不一定是这个工作流的）") {
		t.Errorf("「接上了对话」行里决定者应是 SDK 垫片：%q", texts)
	}
	for _, s := range texts {
		if strings.Contains(s, "Cursor CLI") {
			t.Errorf("SDK 运行的系统行里不该写 Cursor CLI：%q", s)
		}
	}

	// restore：Hub 重启后按未结束的运行记录接回监视，目标里的 SDK 标记来自命令，不依赖内存里的状态。
	sdk := store.HeadlessRun{Engine: "sdk", WorkflowID: newConvWF}.EffectiveSDK()
	sdkCmd, err := headlessCmd{Bin: store.DefaultSDKBin, Continue: true, Dir: "/work/app", Prompt: "x", SDK: &sdk}.build()
	if err != nil {
		t.Fatal(err)
	}
	cliCmd, err := headlessCmd{Bin: "agent", Continue: true, Dir: "/work/app", Prompt: "x"}.build()
	if err != nil {
		t.Fatal(err)
	}
	if !isSDKCommand(sdkCmd) || isSDKCommand(cliCmd) {
		t.Fatalf("按命令判断引擎：sdk=%v cli=%v", isSDKCommand(sdkCmd), isSDKCommand(cliCmd))
	}
	for _, c := range []struct {
		name string
		cmd  string
		sdk  bool
	}{{"SDK", sdkCmd, true}, {"CLI", cliCmd, false}} {
		tgt, ok := restoreTarget(model.TerminalRun{RunID: "r-" + c.name, Target: f.a.code, WorkflowID: newConvWF, CredentialName: launcherRunCaller, Command: c.cmd, TimeoutSec: 60})
		if !ok || tgt.SDK != c.sdk || !tgt.Peek || tgt.Learn || tgt.Conversation != "" || !tgt.Restored {
			t.Errorf("%s：接回的监视目标不对：%+v ok=%v", c.name, tgt, ok)
		}
	}
	if _, ok := restoreTarget(model.TerminalRun{RunID: "r-x", Target: f.a.code, WorkflowID: newConvWF, CredentialName: "someone", Command: sdkCmd}); ok {
		t.Error("不是系统发起的非交互运行不该接回监视")
	}
}

// 「最近会话」又固定了对话编号：保存时被拒绝，原因里决定者按引擎写（SDK 垫片 / Cursor CLI）。
func TestSDKContinuePresetRejectionNamesTheShim(t *testing.T) {
	f := newExecFixture(t)
	for _, c := range []struct {
		engine, want, wantNot string
	}{
		{"sdk", "由 SDK 垫片 决定接哪个对话", "Cursor CLI"},
		{"cli", "由 Cursor CLI 决定接哪个对话", "SDK 垫片"},
	} {
		res := f.env.putLauncher("/api/v1/terminal/launchers/bad-"+c.engine, map[string]any{
			"name": "x", "host": f.a.code, "dir": "/work/app", "kind": "headless",
			"run": map[string]any{"workflow_id": "w", "engine": c.engine, "source": "continue", "conversation_id": "chat-1"},
		}, f.adm...)
		if res.Status != 400 || !strings.Contains(res.Raw, c.want) || strings.Contains(res.Raw, c.wantNot) {
			t.Errorf("%s：应返回 400 并写明 %q（且不含 %q）：%d %s", c.engine, c.want, c.wantNot, res.Status, res.Raw)
		}
	}
}
