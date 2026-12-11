package sdkbridge

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseMCPMode(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want MCPMode
	}{
		{"", MCPAll}, {"   ", MCPAll}, {"all", MCPAll}, {"ALL", MCPAll},
		{"workflow", MCPWorkflow}, {" Workflow ", MCPWorkflow},
		{"off", MCPOff}, {"OFF", MCPOff},
	} {
		got, err := ParseMCPMode(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseMCPMode(%q) = %q, %v；想要 %q", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"none", "on", "relaymesh", "all,off", "0"} {
		_, err := ParseMCPMode(bad)
		var me *ModelError
		if err == nil || !errors.As(err, &me) {
			t.Errorf("ParseMCPMode(%q) 应返回用法错误，得到 %v", bad, err)
			continue
		}
		if !strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "workflow") {
			t.Errorf("错误信息应点名坏值并列出可选值：%v", err)
		}
	}
}

func TestParseAgentMode(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want AgentMode
	}{{"", ModeAgent}, {"agent", ModeAgent}, {" AGENT ", ModeAgent}, {"plan", ModePlan}, {"Plan", ModePlan}} {
		got, err := ParseAgentMode(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseAgentMode(%q) = %q, %v；想要 %q", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"ask", "debug", "plan,agent", "1"} {
		if _, err := ParseAgentMode(bad); err == nil || !strings.Contains(err.Error(), bad) {
			t.Errorf("ParseAgentMode(%q) 应报错并点名坏值：%v", bad, err)
		}
	}
}

// 桥协议里的枚举名是按 .proto 写死的（AGENT_MODE_OPTION_*）：改了名字桥会拒绝整个请求，所以逐字钉住。
func TestAgentModeProtoEnum(t *testing.T) {
	if got := ModeAgent.protoEnum(); got != "AGENT_MODE_OPTION_AGENT" {
		t.Errorf("agent 的枚举名 = %q", got)
	}
	if got := ModePlan.protoEnum(); got != "AGENT_MODE_OPTION_PLAN" {
		t.Errorf("plan 的枚举名 = %q", got)
	}
	if !AgentMode("").valid() || !ModeAgent.valid() || !ModePlan.valid() || AgentMode("ask").valid() {
		t.Errorf("AgentMode.valid 的判断不对")
	}
	if !MCPMode("").valid() || !MCPAll.valid() || !MCPWorkflow.valid() || !MCPOff.valid() || MCPMode("some").valid() {
		t.Errorf("MCPMode.valid 的判断不对")
	}
}

func TestParseSettingSources(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", []string{"project", "user"}},
		{"  ", []string{"project", "user"}},
		{",,", []string{"project", "user"}},
		{"project", []string{"project"}},
		{"user,project", []string{"user", "project"}}, // 保持写的顺序
		{" Project , USER ", []string{"project", "user"}},
		{"project,user,project", []string{"project", "user"}}, // 去重
		{"team,mdm,plugins", []string{"team", "mdm", "plugins"}},
		{"all", []string{"all"}},
	} {
		got, err := ParseSettingSources(tc.in)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ParseSettingSources(%q) = %v, %v；想要 %v", tc.in, got, err, tc.want)
		}
	}
	for _, tc := range []struct{ in, contains string }{
		{"workspace", "workspace"},
		{"project,home", "home"},
		{"all,user", "all"},
		{"user,all", "all"},
	} {
		if _, err := ParseSettingSources(tc.in); err == nil || !strings.Contains(err.Error(), tc.contains) {
			t.Errorf("ParseSettingSources(%q) 应报错并提到 %q：%v", tc.in, tc.contains, err)
		}
	}
	// 默认值是副本：调用方改它不能影响下一次。
	a := DefaultSettingSources()
	a[0] = "tampered"
	if b := DefaultSettingSources(); b[0] != "project" {
		t.Errorf("DefaultSettingSources 应每次返回新切片：%v", b)
	}
}

func TestSettingSourceProto(t *testing.T) {
	got, ok := settingSourceProto([]string{"project", "USER", " team ", "mdm", "plugins", "all"})
	want := []string{"SETTING_SOURCE_PROJECT", "SETTING_SOURCE_USER", "SETTING_SOURCE_TEAM", "SETTING_SOURCE_MDM", "SETTING_SOURCE_PLUGINS", "SETTING_SOURCE_ALL"}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("settingSourceProto = %v, %v；想要 %v", got, ok, want)
	}
	if got, ok := settingSourceProto(nil); !ok || len(got) != 0 {
		t.Errorf("空列表应是 ok 且为空：%v %v", got, ok)
	}
	if _, ok := settingSourceProto([]string{"project", "nope"}); ok {
		t.Errorf("有认不出的来源应返回 false")
	}
}

func TestNormalizeAgentName(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""}, {"   ", ""}, {" 我的智能体 ", "我的智能体"}, {"relaymesh/任务 #12", "relaymesh/任务 #12"},
		{strings.Repeat("名", 80), strings.Repeat("名", 80)},
	} {
		got, err := NormalizeAgentName(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("NormalizeAgentName(%q) = %q, %v；想要 %q", tc.in, got, err, tc.want)
		}
	}
	for _, tc := range []struct{ name, in, contains string }{
		{"超长", strings.Repeat("名", 81), "太长"},
		{"换行", "第一行\n第二行", "控制字符"},
		{"制表符", "a\tb", "控制字符"},
		{"回车", "a\rb", "控制字符"},
		{"NUL", "a\x00b", "控制字符"},
		{"非法 UTF-8", "ab\xff\xfecd", "UTF-8"},
	} {
		if _, err := NormalizeAgentName(tc.in); err == nil || !strings.Contains(err.Error(), tc.contains) {
			t.Errorf("%s：NormalizeAgentName 应报错并提到 %q：%v", tc.name, tc.contains, err)
		}
	}
}

func TestIsRelayMeshServer(t *testing.T) {
	for _, name := range []string{"relaymesh", "RelayMesh", "RELAYMESH", "user-relaymesh", "relay-mesh", "relay_mesh", "Relay Mesh", "relaymesh-private", "my.relaymesh.hub"} {
		if !isRelayMeshServer(name) {
			t.Errorf("%q 应认作 RelayMesh 自己的 MCP 入口", name)
		}
	}
	for _, name := range []string{"files", "relay", "mesh", "relay-other-mesh", "github", ""} {
		if isRelayMeshServer(name) {
			t.Errorf("%q 不该被认作 RelayMesh 自己的 MCP 入口", name)
		}
	}
}

func TestFilterMCP(t *testing.T) {
	stdio := &MCPStdio{Command: "npx"}
	load := MCPLoad{
		Servers: map[string]MCPServer{
			"user-relaymesh": {HTTP: &MCPHTTP{Type: httpTransportHTTP, URL: "https://hub.example.test/mcp"}},
			"files":          {Stdio: stdio},
			"github":         {Stdio: stdio},
		},
		Warnings: []string{"一条警告"},
		Sources:  []string{"/home/u/.cursor/mcp.json"},
	}

	for _, mode := range []MCPMode{"", MCPAll} {
		kept, dropped := FilterMCP(load, mode)
		if !reflect.DeepEqual(kept.Names(), []string{"files", "github", "user-relaymesh"}) || len(dropped) != 0 {
			t.Errorf("模式 %q 应全转：kept=%v dropped=%v", mode, kept.Names(), dropped)
		}
	}

	kept, dropped := FilterMCP(load, MCPWorkflow)
	if !reflect.DeepEqual(kept.Names(), []string{"user-relaymesh"}) || !reflect.DeepEqual(dropped, []string{"files", "github"}) {
		t.Errorf("workflow 只该留 RelayMesh 自己的：kept=%v dropped=%v", kept.Names(), dropped)
	}
	if kept.Servers["user-relaymesh"].HTTP == nil || kept.Servers["user-relaymesh"].HTTP.URL != "https://hub.example.test/mcp" {
		t.Errorf("保留下来的服务器内容不能变：%+v", kept.Servers["user-relaymesh"])
	}
	if !reflect.DeepEqual(kept.Warnings, load.Warnings) || !reflect.DeepEqual(kept.Sources, load.Sources) {
		t.Errorf("警告与来源要原样保留：%+v", kept)
	}

	kept, dropped = FilterMCP(load, MCPOff)
	if len(kept.Servers) != 0 || kept.Servers == nil || !reflect.DeepEqual(dropped, []string{"files", "github", "user-relaymesh"}) {
		t.Errorf("off 一个都不转：kept=%v dropped=%v", kept.Names(), dropped)
	}
	if len(kept.Warnings) != 1 || len(kept.Sources) != 1 {
		t.Errorf("off 时警告与来源也要保留：%+v", kept)
	}

	// 认不出的模式宁可少转：一个都不转。
	kept, dropped = FilterMCP(load, MCPMode("bogus"))
	if len(kept.Servers) != 0 || len(dropped) != 3 {
		t.Errorf("认不出的模式应按 off 处理：kept=%v dropped=%v", kept.Names(), dropped)
	}

	// 不能改动传进来的 load。
	if len(load.Servers) != 3 {
		t.Errorf("FilterMCP 不该修改入参：%v", load.Names())
	}

	// workflow 模式下没有 RelayMesh 那一项：什么都不转，不报错。
	only := MCPLoad{Servers: map[string]MCPServer{"files": {Stdio: stdio}}}
	kept, dropped = FilterMCP(only, MCPWorkflow)
	if len(kept.Servers) != 0 || !reflect.DeepEqual(dropped, []string{"files"}) {
		t.Errorf("没有 RelayMesh 项时 workflow 应什么都不转：kept=%v dropped=%v", kept.Names(), dropped)
	}
}
