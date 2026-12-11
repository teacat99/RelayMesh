package store

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// Cursor SDK 引擎（#384）：预设的引擎与 SDK 开关的规整、校验、默认值与存档形态。

// sdkRun 是一份合法的 SDK 引擎运行配置（工作流编号必填）。
func sdkRun(s *HeadlessSDK) HeadlessRun {
	return HeadlessRun{WorkflowID: "wf-sdk", Engine: HeadlessEngineSDK, SDK: s}
}

func TestNormalizeHeadlessRunEngine(t *testing.T) {
	for _, tc := range []struct {
		name       string
		in         HeadlessRun
		wantEngine string
		wantSDKNil bool
		wantErr    string
	}{
		{"没设引擎就是 CLI", HeadlessRun{WorkflowID: "w"}, "", true, ""},
		{"cli 规整成空串（存档形态不变）", HeadlessRun{WorkflowID: "w", Engine: " CLI "}, "", true, ""},
		{"CLI 引擎清掉残留的 SDK 开关", HeadlessRun{WorkflowID: "w", Engine: "cli", SDK: &HeadlessSDK{Mode: "plan"}}, "", true, ""},
		{"空引擎也清掉 SDK 开关", HeadlessRun{WorkflowID: "w", SDK: &HeadlessSDK{Max: true}}, "", true, ""},
		{"sdk 转小写去空白", HeadlessRun{WorkflowID: "w", Engine: " SDK "}, "sdk", true, ""},
		{"sdk 带非默认开关", HeadlessRun{WorkflowID: "w", Engine: "sdk", SDK: &HeadlessSDK{Mode: "PLAN"}}, "sdk", false, ""},
		{"不认识的引擎被拒绝", HeadlessRun{WorkflowID: "w", Engine: "codex"}, "codex", true, "引擎只能是"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeHeadlessRun(tc.in)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("应当报错含 %q，得到 %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Engine != tc.wantEngine || (got.SDK == nil) != tc.wantSDKNil {
				t.Fatalf("Engine=%q SDK=%+v，想要 Engine=%q SDK==nil:%v", got.Engine, got.SDK, tc.wantEngine, tc.wantSDKNil)
			}
		})
	}
}

// 存档里只留「改过的」：与默认相同的值抹掉，全默认就收成 nil。
func TestNormalizeSDKCollapsesDefaults(t *testing.T) {
	got, err := NormalizeHeadlessRun(sdkRun(&HeadlessSDK{Mode: " Agent ", MCP: "ALL", Settings: boolp(true), ModelParams: []string{"  ", ""}}))
	if err != nil {
		t.Fatal(err)
	}
	if got.SDK != nil {
		t.Fatalf("全是默认值，SDK 应收成 nil：%+v", got.SDK)
	}
	// 只要有一项不是默认，就整份保留（并且只保留那一项）。
	for name, s := range map[string]HeadlessSDK{
		"模式": {Mode: "plan"}, "MCP": {MCP: "off"}, "设置层": {Settings: boolp(false)}, "子 Agent": {SubAgents: true},
		"Max": {Max: true}, "模型参数": {ModelParams: []string{"a=1"}}, "名称": {Name: "n"},
	} {
		got, err := NormalizeHeadlessRun(sdkRun(&s))
		if err != nil {
			t.Fatalf("%s：%v", name, err)
		}
		if got.SDK == nil || !reflect.DeepEqual(*got.SDK, s) {
			t.Errorf("%s：改过的开关应原样保留：%+v", name, got.SDK)
		}
	}
}

func TestNormalizeSDKKeepsOnlyChangedFields(t *testing.T) {
	got, err := NormalizeHeadlessRun(sdkRun(&HeadlessSDK{
		Mode: "Plan", MCP: " Workflow ", Settings: boolp(false), SubAgents: true, Max: true,
		ModelParams: []string{" effort=high ", "fast=true"}, Name: "  我的智能体  ",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := &HeadlessSDK{Mode: "plan", MCP: "workflow", Settings: boolp(false), SubAgents: true, Max: true, ModelParams: []string{"effort=high", "fast=true"}, Name: "我的智能体"}
	if !reflect.DeepEqual(got.SDK, want) {
		t.Fatalf("规整结果不对：\n got %+v\nwant %+v", got.SDK, want)
	}
	// 只改一项：别的字段都不出现在存档里。
	got, err = NormalizeHeadlessRun(sdkRun(&HeadlessSDK{Mode: "plan", MCP: "all", Settings: boolp(true)}))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got.SDK)
	if string(b) != `{"mode":"plan"}` {
		t.Fatalf("存档里只应有改过的字段：%s", b)
	}
}

// 规整不能改动调用方传进来的结构（指针与切片都是共享的）。
func TestNormalizeSDKDoesNotMutateCaller(t *testing.T) {
	on := true
	in := &HeadlessSDK{Mode: "PLAN", Settings: &on, ModelParams: []string{" a=b ", " "}}
	_, err := NormalizeHeadlessRun(sdkRun(in))
	if err != nil {
		t.Fatal(err)
	}
	if in.Mode != "PLAN" || in.Settings != &on || !on || !reflect.DeepEqual(in.ModelParams, []string{" a=b ", " "}) {
		t.Fatalf("调用方的 SDK 配置被改动了：%+v on=%v", in, on)
	}
	off := false
	in2 := &HeadlessSDK{Settings: &off, Mode: "plan"}
	got, err := NormalizeHeadlessRun(sdkRun(in2))
	if err != nil {
		t.Fatal(err)
	}
	if got.SDK.Settings == &off {
		t.Fatal("规整结果不该和调用方共用同一个 *bool")
	}
	off = true // 改调用方的变量，规整结果不受影响
	if got.SDK.Settings == nil || *got.SDK.Settings {
		t.Fatal("规整结果的 settings 应保持 false")
	}
}

func TestValidateSDK(t *testing.T) {
	long := strings.Repeat("长", MaxSDKNameRunes+1)
	many := make([]string, MaxSDKModelParams+1)
	for i := range many {
		many[i] = "p" + string(rune('a'+i)) + "=1"
	}
	for _, tc := range []struct {
		name    string
		sdk     HeadlessSDK
		wantErr string // 空 = 合法
	}{
		{"全默认", HeadlessSDK{}, ""},
		{"模式 plan", HeadlessSDK{Mode: "plan"}, ""},
		{"模式写错", HeadlessSDK{Mode: "ask"}, "模式只能是"},
		{"模式注入", HeadlessSDK{Mode: "agent; rm -rf /"}, "模式只能是"},
		{"MCP workflow", HeadlessSDK{MCP: "workflow"}, ""},
		{"MCP off", HeadlessSDK{MCP: "off"}, ""},
		{"MCP 写错", HeadlessSDK{MCP: "none"}, "MCP 转发范围只能是"},
		{"MCP 单个字符", HeadlessSDK{MCP: "x"}, "MCP 转发范围只能是"},
		{"MCP 组合写法不认", HeadlessSDK{MCP: "workflow,off"}, "MCP 转发范围只能是"},
		{"MCP 大小写与首尾空白规整后合法", HeadlessSDK{MCP: " OFF "}, ""},
		{"模式单个字符", HeadlessSDK{Mode: "x"}, "模式只能是"},
		{"模式两个词不认", HeadlessSDK{Mode: "agent plan"}, "模式只能是"},
		{"模式大小写规整后合法", HeadlessSDK{Mode: "PLAN"}, ""},
		{"名称恰好上限", HeadlessSDK{Name: strings.Repeat("长", MaxSDKNameRunes)}, ""},
		{"名称超长", HeadlessSDK{Name: long}, "最长 80 个字"},
		{"名称含换行", HeadlessSDK{Name: "a\nb"}, "控制字符"},
		{"名称含 NUL", HeadlessSDK{Name: "a\x00b"}, "控制字符"},
		{"名称含制表符", HeadlessSDK{Name: "a\tb"}, "控制字符"},
		{"名称含引号与美元（由命令层单引号包裹）", HeadlessSDK{Name: `it's $HOME "x"`}, ""},
		{"名称不是合法 UTF-8", HeadlessSDK{Name: "a\xffb"}, "控制字符"},
		{"模型参数合法", HeadlessSDK{ModelParams: []string{"effort=high", "ctx=1m", "fast=true", "temp=0.5", "a.b_c:d=x/y+z-1"}}, ""},
		{"模型参数没有等号", HeadlessSDK{ModelParams: []string{"effort"}}, "不合法"},
		{"模型参数值为空", HeadlessSDK{ModelParams: []string{"effort="}}, "不合法"},
		{"模型参数 id 为空", HeadlessSDK{ModelParams: []string{"=high"}}, "不合法"},
		{"模型参数 id 以符号开头", HeadlessSDK{ModelParams: []string{"-x=1"}}, "不合法"},
		{"模型参数值有空格", HeadlessSDK{ModelParams: []string{"a=b c"}}, "不合法"},
		{"模型参数值有分号", HeadlessSDK{ModelParams: []string{"a=b;c"}}, "不合法"},
		{"模型参数值有反引号", HeadlessSDK{ModelParams: []string{"a=`id`"}}, "不合法"},
		{"模型参数值有引号", HeadlessSDK{ModelParams: []string{"a='x'"}}, "不合法"},
		{"模型参数值有换行", HeadlessSDK{ModelParams: []string{"a=b\nc"}}, "不合法"},
		{"模型参数值以符号开头", HeadlessSDK{ModelParams: []string{"a=-1"}}, "不合法"},
		{"模型参数值过长", HeadlessSDK{ModelParams: []string{"a=" + strings.Repeat("x", 65)}}, "不合法"},
		{"模型参数 id 过长", HeadlessSDK{ModelParams: []string{strings.Repeat("x", 65) + "=1"}}, "不合法"},
		{"模型参数 id 重复（不分大小写）", HeadlessSDK{ModelParams: []string{"Effort=high", "effort=low"}}, "不止一次"},
		{"模型参数个数上限", HeadlessSDK{ModelParams: many[:MaxSDKModelParams]}, ""},
		{"模型参数个数超限", HeadlessSDK{ModelParams: many}, "最多 8 个"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NormalizeHeadlessRun(sdkRun(&tc.sdk))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("应当合法：%v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("应当报错含 %q，得到 %v", tc.wantErr, err)
			}
			if strings.Contains(err.Error(), ErrInvalidLauncher.Error()) {
				t.Fatalf("面向用户的错误不该带内部前缀：%v", err)
			}
		})
	}
}

// 直接调用 validate（不经规整）时，CLI 引擎带 SDK 开关是不一致的配置。
func TestValidateRejectsSDKSettingsWithoutSDKEngine(t *testing.T) {
	r := HeadlessRun{WorkflowID: "w", SDK: &HeadlessSDK{Mode: "plan"}}
	if err := r.validate(); err == nil || !strings.Contains(err.Error(), "只有 SDK 引擎") {
		t.Fatalf("CLI 引擎带 SDK 设置应被拒绝：%v", err)
	}
	if err := (HeadlessRun{WorkflowID: "w", Engine: "sdk", SDK: &HeadlessSDK{Mode: "plan"}}).validate(); err != nil {
		t.Fatal(err)
	}
}

func TestEffectiveEngineAndBin(t *testing.T) {
	cli := HeadlessRun{WorkflowID: "w"}
	sdk := sdkRun(nil)
	if cli.IsSDK() || cli.EffectiveEngine() != HeadlessEngineCLI || cli.EffectiveBin() != DefaultHeadlessBin {
		t.Fatalf("CLI 预设的默认不对：%v %q %q", cli.IsSDK(), cli.EffectiveEngine(), cli.EffectiveBin())
	}
	if !sdk.IsSDK() || sdk.EffectiveEngine() != HeadlessEngineSDK || sdk.EffectiveBin() != DefaultSDKBin {
		t.Fatalf("SDK 预设的默认不对：%v %q %q", sdk.IsSDK(), sdk.EffectiveEngine(), sdk.EffectiveBin())
	}
	// 只认 sdk：写成 cli、或是没见过的引擎串，都当 CLI（规整之前的原始值也一样）。
	for _, e := range []string{HeadlessEngineCLI, "codex", "SDK", " sdk"} {
		r := HeadlessRun{WorkflowID: "w", Engine: e}
		if r.IsSDK() || r.EffectiveEngine() != HeadlessEngineCLI || r.EffectiveBin() != DefaultHeadlessBin {
			t.Fatalf("引擎 %q 不该当 SDK：%v %q %q", e, r.IsSDK(), r.EffectiveEngine(), r.EffectiveBin())
		}
	}
	// 手填的可执行文件优先，两个引擎一样。
	cli.Bin, sdk.Bin = "/opt/agent", "/opt/sdk-agent"
	if cli.EffectiveBin() != "/opt/agent" || sdk.EffectiveBin() != "/opt/sdk-agent" {
		t.Fatalf("手填的可执行文件应优先：%q %q", cli.EffectiveBin(), sdk.EffectiveBin())
	}
	// 默认位置必须通过自己的校验（headlessBinRe 允许 ~ 与 /）。
	if !ValidHeadlessBin(DefaultSDKBin) || IsHeadlessPrefixCmd(DefaultSDKBin) {
		t.Fatalf("垫片默认位置 %q 通不过可执行文件校验", DefaultSDKBin)
	}
}

func TestEffectiveSDKFillsDefaults(t *testing.T) {
	r := sdkRun(nil)
	got := r.EffectiveSDK()
	if got.Mode != SDKModeAgent || got.MCP != SDKMCPAll || got.Settings == nil || !*got.Settings || got.SubAgents || got.Max || len(got.ModelParams) != 0 {
		t.Fatalf("默认值不对：%+v", got)
	}
	if got.Name != "RelayMesh wf-sdk" {
		t.Fatalf("没填智能体名应按工作流派生：%q", got.Name)
	}
	if !got.SettingsOn() {
		t.Fatal("设置层默认应是开")
	}

	// 填了的原样带过来；名字不再派生。
	r.SDK = &HeadlessSDK{Mode: "plan", MCP: "off", Settings: boolp(false), SubAgents: true, Max: true, ModelParams: []string{"a=1"}, Name: "我的"}
	got = r.EffectiveSDK()
	if got.Mode != "plan" || got.MCP != "off" || got.SettingsOn() || !got.SubAgents || !got.Max || !reflect.DeepEqual(got.ModelParams, []string{"a=1"}) || got.Name != "我的" {
		t.Fatalf("填了的开关应原样生效：%+v", got)
	}

	// 返回的是副本：改它不能影响预设。
	got.ModelParams[0] = "x=9"
	*got.Settings = true
	if r.SDK.ModelParams[0] != "a=1" || *r.SDK.Settings {
		t.Fatalf("EffectiveSDK 的结果不该与预设共享内存：%+v", r.SDK)
	}

	// 没有工作流编号（只固定了对话编号）：不派生名字。
	if n := (HeadlessRun{ConversationID: "c1", Engine: "sdk"}).EffectiveSDK().Name; n != "" {
		t.Fatalf("没有工作流编号时不应派生智能体名：%q", n)
	}
	// CLI 引擎也能调用（得到全默认的一份）。
	if m := (HeadlessRun{WorkflowID: "w"}).EffectiveSDK(); m.Mode != "agent" || m.MCP != "all" {
		t.Fatalf("CLI 引擎调用 EffectiveSDK 应得到默认值：%+v", m)
	}
}

func TestEffectiveSDKModeOnlyPlanIsPlan(t *testing.T) {
	for in, want := range map[string]string{"": "agent", "agent": "agent", "plan": "plan", "PLAN": "agent", "ask": "agent"} {
		if got := (HeadlessSDK{Mode: in}).EffectiveMode(); got != want {
			t.Errorf("EffectiveMode(%q) = %q，想要 %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"": "all", "all": "all", "workflow": "workflow", "off": "off", "none": "all"} {
		if got := (HeadlessSDK{MCP: in}).EffectiveMCP(); got != want {
			t.Errorf("EffectiveMCP(%q) = %q，想要 %q", in, got, want)
		}
	}
	if !(HeadlessSDK{}).SettingsOn() || !(HeadlessSDK{Settings: boolp(true)}).SettingsOn() || (HeadlessSDK{Settings: boolp(false)}).SettingsOn() {
		t.Fatal("SettingsOn：nil 与 true 是开，false 是关")
	}
}

func TestSDKAgentName(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"wf-1", "RelayMesh wf-1"},
		{"", ""},
		{"   ", ""},
		{" wf 1\t", "RelayMesh wf1"}, // 空白与控制字符直接去掉
		{"工作流-甲", "RelayMesh 工作流-甲"},
		{"a\x00b\nc", "RelayMesh abc"},
	} {
		if got := SDKAgentName(tc.in); got != tc.want {
			t.Errorf("SDKAgentName(%q) = %q，想要 %q", tc.in, got, tc.want)
		}
	}
	// 超长的工作流编号：按字符数（不是字节）截到上限，且仍是合法 UTF-8。
	got := SDKAgentName(strings.Repeat("长", 200))
	if n := utf8.RuneCountInString(got); n != MaxSDKNameRunes || !utf8.ValidString(got) {
		t.Fatalf("超长名字应截到 %d 个字且是合法 UTF-8：%d %v", MaxSDKNameRunes, n, utf8.ValidString(got))
	}
	// 派生出来的名字必须通得过 Validate（否则命令层会拒绝）。
	if err := (HeadlessSDK{Name: got}).Validate(); err != nil {
		t.Fatalf("派生的名字通不过校验：%v", err)
	}
	// 上限的边界：加上「RelayMesh 」前缀恰好 80 个字不截；多一个字就截掉最后那一个。
	prefix := utf8.RuneCountInString("RelayMesh ")
	exact := strings.Repeat("长", MaxSDKNameRunes-prefix)
	if got := SDKAgentName(exact); got != "RelayMesh "+exact || utf8.RuneCountInString(got) != MaxSDKNameRunes {
		t.Fatalf("恰好 %d 个字不该被截：%d 个字", MaxSDKNameRunes, utf8.RuneCountInString(got))
	}
	if got := SDKAgentName(exact + "短"); got != "RelayMesh "+exact {
		t.Fatalf("多一个字应截到 %d 个字：%q（%d 个字）", MaxSDKNameRunes, got, utf8.RuneCountInString(got))
	}
}

// 存档形态：CLI 预设的 JSON 里没有 engine / sdk 字段；旧存档（没有这两个字段）读出来就是 CLI；回滚到旧版本时多出来的字段被忽略。
func TestHeadlessRunJSONShape(t *testing.T) {
	cli, err := NormalizeHeadlessRun(HeadlessRun{WorkflowID: "w", Engine: "cli", Posture: "force"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(cli)
	if strings.Contains(string(b), "engine") || strings.Contains(string(b), `"sdk"`) {
		t.Fatalf("CLI 预设的存档里不该出现 engine / sdk：%s", b)
	}
	if string(b) != `{"posture":"force","workflow_id":"w"}` {
		t.Fatalf("CLI 预设的存档形态变了：%s", b)
	}

	var old HeadlessRun
	if err := json.Unmarshal([]byte(`{"bin":"agent","workflow_id":"w","auto_resume":true}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.IsSDK() || old.SDK != nil || old.EffectiveBin() != "agent" {
		t.Fatalf("旧存档应读成 CLI 预设：%+v", old)
	}

	sdk, err := NormalizeHeadlessRun(sdkRun(&HeadlessSDK{Mode: "plan", Settings: boolp(false)}))
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(sdk)
	if string(b) != `{"workflow_id":"wf-sdk","engine":"sdk","sdk":{"mode":"plan","settings":false}}` {
		t.Fatalf("SDK 预设的存档形态不对：%s", b)
	}
	var back HeadlessRun
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, sdk) {
		t.Fatalf("存取不一致：\n got %+v\nwant %+v", back, sdk)
	}
	// settings 的三种状态：缺省（开）、显式 false（关）都能存取，显式 true 被收成缺省。
	for in, wantNil := range map[string]bool{`{}`: true, `{"settings":true}`: true} {
		var s HeadlessSDK
		if err := json.Unmarshal([]byte(in), &s); err != nil {
			t.Fatal(err)
		}
		r, err := NormalizeHeadlessRun(sdkRun(&s))
		if err != nil {
			t.Fatal(err)
		}
		if (r.SDK == nil) != wantNil {
			t.Fatalf("%s：SDK==nil 应为 %v：%+v", in, wantNil, r.SDK)
		}
	}
}

// SDK 引擎不放宽别的校验：工作流 / 对话编号、可执行文件、对话来源的规则照旧。
func TestSDKEngineKeepsOtherValidation(t *testing.T) {
	if _, err := NormalizeHeadlessRun(HeadlessRun{Engine: "sdk"}); err == nil || !strings.Contains(err.Error(), "工作流编号") {
		t.Fatalf("SDK 预设也要填工作流编号或对话编号：%v", err)
	}
	if _, err := NormalizeHeadlessRun(HeadlessRun{WorkflowID: "w", Engine: "sdk", Bin: "bash"}); err == nil {
		t.Fatal("SDK 预设的可执行文件也不能是 bash 这样的前缀命令")
	}
	if _, err := NormalizeHeadlessRun(HeadlessRun{WorkflowID: "w", Engine: "sdk", Bin: "x; id"}); err == nil {
		t.Fatal("SDK 预设的可执行文件不能带 shell 元字符")
	}
	for _, src := range []string{HeadlessSourceNew, HeadlessSourceContinue, HeadlessSourceResume} {
		if _, err := NormalizeHeadlessRun(HeadlessRun{WorkflowID: "w", Engine: "sdk", Source: src}); err != nil {
			t.Fatalf("SDK 引擎应支持对话来源 %s：%v", src, err)
		}
	}
	if _, err := NormalizeHeadlessRun(HeadlessRun{WorkflowID: "w", Engine: "sdk", AutoResume: true, MaxRunMinutes: 30}); err != nil {
		t.Fatalf("SDK 引擎应支持自动续跑与最长运行时间：%v", err)
	}
}

// Key 来源（#384 二期）：默认「主机上的 Key」不进存档（旧预设与明写 host 的预设与以前一字不差）；只有「Hub 保管」才留下 key_source。
func TestSDKKeySourceNormalizeValidateAndShape(t *testing.T) {
	for _, tc := range []struct {
		in      string
		wantSDK bool
		want    string
	}{
		{"", false, ""}, {"host", false, ""}, {" HOST ", false, ""},
		{"hub", true, "hub"}, {" Hub ", true, "hub"}, {"HUB", true, "hub"},
	} {
		got, err := NormalizeHeadlessRun(sdkRun(&HeadlessSDK{KeySource: tc.in}))
		if err != nil {
			t.Fatalf("%q：%v", tc.in, err)
		}
		if (got.SDK != nil) != tc.wantSDK {
			t.Fatalf("%q：SDK = %+v，想要有无 = %v", tc.in, got.SDK, tc.wantSDK)
		}
		if got.SDK != nil {
			if got.SDK.KeySource != tc.want {
				t.Fatalf("%q：KeySource = %q，想要 %q", tc.in, got.SDK.KeySource, tc.want)
			}
			if b, _ := json.Marshal(got.SDK); string(b) != `{"key_source":"hub"}` {
				t.Fatalf("%q：存档 = %s", tc.in, b)
			}
		}
	}

	// 与别的开关并存：两项都留着，别的开关不受影响。
	got, err := NormalizeHeadlessRun(sdkRun(&HeadlessSDK{Mode: "plan", KeySource: "hub"}))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(got.SDK); string(b) != `{"mode":"plan","key_source":"hub"}` {
		t.Fatalf("存档 = %s", b)
	}

	// 写错的来源被拒绝，面向用户的错误说清楚可选值，不带内部前缀。
	for _, bad := range []string{"vault", "env", "hub;id", "hub\n x", "ＨＵＢ", "Hub Key"} {
		_, err := NormalizeHeadlessRun(sdkRun(&HeadlessSDK{KeySource: bad}))
		if err == nil || !strings.Contains(err.Error(), "Key 来源") || !strings.Contains(err.Error(), "hub") {
			t.Errorf("%q：应当拒绝并说明可选值，得到 %v", bad, err)
		}
	}

	// 只有 SDK 引擎才有 Key 来源：CLI 预设上残留的会被清掉，不会留下一份「只有 key_source」的 SDK 配置。
	cli, err := NormalizeHeadlessRun(HeadlessRun{WorkflowID: "w", SDK: &HeadlessSDK{KeySource: "hub"}})
	if err != nil || cli.SDK != nil || cli.Engine != "" {
		t.Fatalf("CLI 预设不该留下 Key 来源：%+v %v", cli, err)
	}

	// 生效值：只有明确写 hub 才是 hub，其余（含没规整过的怪值）一律当主机上的 Key。
	for in, want := range map[string]string{"": SDKKeyFromHost, "host": SDKKeyFromHost, "hub": SDKKeyFromHub, "HUB": SDKKeyFromHost, "x": SDKKeyFromHost} {
		if got := (HeadlessSDK{KeySource: in}).EffectiveKeySource(); got != want {
			t.Errorf("EffectiveKeySource(%q) = %q，想要 %q", in, got, want)
		}
	}
	if (HeadlessRun{Engine: "sdk"}).EffectiveSDK().EffectiveKeySource() != SDKKeyFromHost {
		t.Error("没设 SDK 开关的预设，Key 来源应是主机上的 Key")
	}
}

// 旧预设的存档与以前一个字节都不差：加了 key_source 字段之后，没设它的 SDK 预设序列化结果里没有这个键。
func TestSDKKeySourceAbsentFromLegacyShapes(t *testing.T) {
	for name, r := range map[string]HeadlessRun{
		"CLI":      {WorkflowID: "w"},
		"SDK 全默认":  {WorkflowID: "w", Engine: "sdk"},
		"SDK 改过模式": {WorkflowID: "w", Engine: "sdk", SDK: &HeadlessSDK{Mode: "plan"}},
		"SDK 明写主机": {WorkflowID: "w", Engine: "sdk", SDK: &HeadlessSDK{Mode: "plan", KeySource: "host"}},
	} {
		got, err := NormalizeHeadlessRun(r)
		if err != nil {
			t.Fatalf("%s：%v", name, err)
		}
		if b, _ := json.Marshal(got); strings.Contains(string(b), "key_source") {
			t.Errorf("%s：存档里不该有 key_source：%s", name, b)
		}
	}
}
