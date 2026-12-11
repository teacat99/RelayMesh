package main

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
)

// 一期（#384）的运行选项：--mcp / --settings / --sub-agents / --mode / --name 与对应的环境变量。

func TestParseArgsRunOptionDefaults(t *testing.T) {
	o, err := parseArgs(hubArgs(), envOf())
	if err != nil {
		t.Fatal(err)
	}
	if o.mcp != sdkbridge.MCPAll {
		t.Errorf("MCP 默认应全转：%q", o.mcp)
	}
	if !o.settingsOn || !reflect.DeepEqual(o.settingSources, []string{"project", "user"}) {
		t.Errorf("设置层默认应 on，读项目层与用户层：%v %v", o.settingsOn, o.settingSources)
	}
	if o.subAgents {
		t.Errorf("子 Agent 默认应 off")
	}
	if o.mode != sdkbridge.ModeAgent {
		t.Errorf("模式默认应是 agent：%q", o.mode)
	}
	if o.name != "" {
		t.Errorf("名称默认应为空：%q", o.name)
	}
}

func TestParseArgsRunOptionFlags(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		chk  func(o *options) bool
	}{
		{"--mcp workflow", hubArgs("--mcp", "workflow"), func(o *options) bool { return o.mcp == sdkbridge.MCPWorkflow }},
		{"--mcp=off", hubArgs("--mcp=off"), func(o *options) bool { return o.mcp == sdkbridge.MCPOff }},
		{"--mcp all", hubArgs("--mcp", "ALL"), func(o *options) bool { return o.mcp == sdkbridge.MCPAll }},
		{"--settings off", hubArgs("--settings", "off"), func(o *options) bool { return !o.settingsOn }},
		{"--settings=on", hubArgs("--settings=on"), func(o *options) bool { return o.settingsOn }},
		{"--settings false", hubArgs("--settings", "false"), func(o *options) bool { return !o.settingsOn }},
		{"--sub-agents on", hubArgs("--sub-agents", "on"), func(o *options) bool { return o.subAgents }},
		{"--sub-agents=off", hubArgs("--sub-agents=off"), func(o *options) bool { return !o.subAgents }},
		{"--mode plan", hubArgs("--mode", "plan"), func(o *options) bool { return o.mode == sdkbridge.ModePlan }},
		{"--mode=agent", hubArgs("--mode=agent"), func(o *options) bool { return o.mode == sdkbridge.ModeAgent }},
		{"--name", hubArgs("--name", "  任务 #12 · 修 bug  "), func(o *options) bool { return o.name == "任务 #12 · 修 bug" }},
		{"--name=", hubArgs("--name="), func(o *options) bool { return o.name == "" }},
		{"全部一起", hubArgs("--mcp", "workflow", "--settings", "off", "--sub-agents", "on", "--mode", "plan", "--name", "n1"), func(o *options) bool {
			return o.mcp == sdkbridge.MCPWorkflow && !o.settingsOn && o.subAgents && o.mode == sdkbridge.ModePlan && o.name == "n1"
		}},
	} {
		o, err := parseArgs(tc.args, envOf())
		if err != nil {
			t.Errorf("%s：%v", tc.name, err)
			continue
		}
		if !tc.chk(o) {
			t.Errorf("%s：解析结果不对：%+v", tc.name, o)
		}
		// 这些参数不能影响别的东西：提示词、模型、工作目录照常。
		if o.prompt != "修一下 bug" || o.model != "composer-2" || o.workspace != "/ws/proj" {
			t.Errorf("%s：别的参数被带歪了：%+v", tc.name, o)
		}
	}
}

func TestParseArgsRunOptionEnvAndOverride(t *testing.T) {
	env := envOf(
		"RELAYMESH_SDK_MCP", "workflow",
		"RELAYMESH_SDK_SETTINGS", "off",
		"RELAYMESH_SDK_SETTING_SOURCES", "user, team",
		"RELAYMESH_SDK_SUB_AGENTS", "on",
		"RELAYMESH_SDK_MODE", "plan",
		"RELAYMESH_SDK_NAME", "  环境里的名字 ",
	)
	o, err := parseArgs(hubArgs(), env)
	if err != nil {
		t.Fatal(err)
	}
	if o.mcp != sdkbridge.MCPWorkflow || o.settingsOn || !o.subAgents || o.mode != sdkbridge.ModePlan || o.name != "环境里的名字" {
		t.Errorf("环境变量没有生效：%+v", o)
	}
	if !reflect.DeepEqual(o.settingSources, []string{"user", "team"}) {
		t.Errorf("设置来源 = %v", o.settingSources)
	}
	// 命令行盖过环境变量。
	o, err = parseArgs(hubArgs("--mcp", "off", "--settings", "on", "--sub-agents", "off", "--mode", "agent", "--name", "命令行的名字"), env)
	if err != nil {
		t.Fatal(err)
	}
	if o.mcp != sdkbridge.MCPOff || !o.settingsOn || o.subAgents || o.mode != sdkbridge.ModeAgent || o.name != "命令行的名字" {
		t.Errorf("命令行没有盖过环境变量：%+v", o)
	}
	// 设置来源只有环境变量能改；--settings off 时来源保留但不会被用（buildRunConfig 里不传）。
	if !reflect.DeepEqual(o.settingSources, []string{"user", "team"}) {
		t.Errorf("设置来源不该被命令行改动：%v", o.settingSources)
	}
}

func TestParseArgsRunOptionErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		env      []string
		contains string
	}{
		{"--mcp 认不出", hubArgs("--mcp", "none"), nil, "--mcp"},
		{"--mcp 空值", hubArgs("--mcp="), nil, "--mcp 的值不能为空"},
		{"--mcp 缺值", []string{"--mcp"}, nil, "缺少值"},
		{"--settings 认不出", hubArgs("--settings", "maybe"), nil, "--settings"},
		{"--settings 空值", hubArgs("--settings="), nil, "--settings 的值不能为空"},
		{"--sub-agents 认不出", hubArgs("--sub-agents", "2"), nil, "--sub-agents"},
		{"--sub-agents 空值", hubArgs("--sub-agents", " "), nil, "--sub-agents 的值不能为空"},
		{"--mode 认不出", hubArgs("--mode", "ask"), nil, "--mode"},
		{"--mode 空值", hubArgs("--mode="), nil, "--mode 的值不能为空"},
		{"--name 带换行", hubArgs("--name", "a\nb"), nil, "--name"},
		{"--name 太长", hubArgs("--name", strings.Repeat("长", 81)), nil, "--name"},
		{"环境 MCP 认不出", hubArgs(), []string{"RELAYMESH_SDK_MCP", "some"}, "RELAYMESH_SDK_MCP"},
		{"环境 设置层认不出", hubArgs(), []string{"RELAYMESH_SDK_SETTINGS", "perhaps"}, "RELAYMESH_SDK_SETTINGS"},
		{"环境 设置来源认不出", hubArgs(), []string{"RELAYMESH_SDK_SETTING_SOURCES", "project,workspace"}, "RELAYMESH_SDK_SETTING_SOURCES"},
		{"环境 设置来源 all 与别的混写", hubArgs(), []string{"RELAYMESH_SDK_SETTING_SOURCES", "all,user"}, "RELAYMESH_SDK_SETTING_SOURCES"},
		{"环境 子 Agent 认不出", hubArgs(), []string{"RELAYMESH_SDK_SUB_AGENTS", "x"}, "RELAYMESH_SDK_SUB_AGENTS"},
		{"环境 模式认不出", hubArgs(), []string{"RELAYMESH_SDK_MODE", "debug"}, "RELAYMESH_SDK_MODE"},
		{"环境 名称带控制字符", hubArgs(), []string{"RELAYMESH_SDK_NAME", "a\tb"}, "RELAYMESH_SDK_NAME"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseArgs(tc.args, envOf(tc.env...))
			if err == nil {
				t.Fatalf("应报错")
			}
			if _, ok := err.(*argError); !ok {
				t.Errorf("应是用法错误（退出码 2），得到 %T", err)
			}
			if !strings.Contains(err.Error(), tc.contains) {
				t.Errorf("错误 %q 应包含 %q", err.Error(), tc.contains)
			}
		})
	}
}

// 空的环境变量等于没设（取默认值），不是错误：Hub 与脚本常把没用到的变量写成空串。
func TestParseArgsRunOptionEmptyEnvIsDefault(t *testing.T) {
	o, err := parseArgs(hubArgs(), envOf(
		"RELAYMESH_SDK_MCP", "", "RELAYMESH_SDK_SETTINGS", "", "RELAYMESH_SDK_SETTING_SOURCES", "  ",
		"RELAYMESH_SDK_SUB_AGENTS", "", "RELAYMESH_SDK_MODE", " ", "RELAYMESH_SDK_NAME", ""))
	if err != nil {
		t.Fatal(err)
	}
	if o.mcp != sdkbridge.MCPAll || !o.settingsOn || !reflect.DeepEqual(o.settingSources, []string{"project", "user"}) ||
		o.subAgents || o.mode != sdkbridge.ModeAgent || o.name != "" {
		t.Errorf("空串应取默认值：%+v", o)
	}
}

func TestBuildRunConfigCarriesRunOptions(t *testing.T) {
	build := func(args []string, env func(string) string) sdkbridge.RunConfig {
		t.Helper()
		o, err := parseArgs(args, env)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := buildRunConfig(o, "key_TEST0123456789abcdefghij", env, nil, t.TempDir(), &bytes.Buffer{}, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	// 命令行层的默认：设置层 on（项目层 + 用户层）、子 Agent off、模式 agent、MCP 全转、每 5 秒一次资源统计。
	cfg := build(hubArgs(), envOf())
	if cfg.MCP != sdkbridge.MCPAll || !reflect.DeepEqual(cfg.SettingSources, []string{"project", "user"}) || cfg.SubAgents ||
		cfg.Mode != sdkbridge.ModeAgent || cfg.Name != "" {
		t.Errorf("默认的 RunConfig 不对：MCP=%q 来源=%v 子Agent=%v 模式=%q 名称=%q", cfg.MCP, cfg.SettingSources, cfg.SubAgents, cfg.Mode, cfg.Name)
	}
	if cfg.StatsEvery != 5*time.Second || defaultStatsEvery != 5*time.Second {
		t.Errorf("资源统计的默认间隔应是 5 秒：%v", cfg.StatsEvery)
	}

	// --settings off：一个来源都不传（nil），不是空切片以外的别的东西；其余选项照传。
	cfg = build(hubArgs("--settings", "off", "--mcp", "workflow", "--sub-agents", "on", "--mode", "plan", "--name", "n"), envOf("RELAYMESH_SDK_SETTING_SOURCES", "user"))
	if len(cfg.SettingSources) != 0 {
		t.Errorf("设置层 off 时不该传任何来源：%v", cfg.SettingSources)
	}
	if cfg.MCP != sdkbridge.MCPWorkflow || !cfg.SubAgents || cfg.Mode != sdkbridge.ModePlan || cfg.Name != "n" {
		t.Errorf("RunConfig 没带上命令行选项：%+v", cfg)
	}

	// 设置层 on + 环境里改了来源。
	cfg = build(hubArgs(), envOf("RELAYMESH_SDK_SETTING_SOURCES", "user"))
	if !reflect.DeepEqual(cfg.SettingSources, []string{"user"}) {
		t.Errorf("来源应取环境变量：%v", cfg.SettingSources)
	}
}

// usage 文本是用户唯一的参考：每个新参数与环境变量都得写进去，免得文档和实现悄悄分叉。
func TestUsageTextMentionsRunOptions(t *testing.T) {
	for _, want := range []string{
		"--mcp all|workflow|off", "RELAYMESH_SDK_MCP",
		"--settings on|off", "RELAYMESH_SDK_SETTINGS", "RELAYMESH_SDK_SETTING_SOURCES",
		"--sub-agents on|off", "RELAYMESH_SDK_SUB_AGENTS",
		"--mode agent|plan", "RELAYMESH_SDK_MODE",
		"--name", "RELAYMESH_SDK_NAME",
		"rm_stats", "peak_mb",
	} {
		if !strings.Contains(usageText, want) {
			t.Errorf("usage 文本里没有 %q", want)
		}
	}
}
