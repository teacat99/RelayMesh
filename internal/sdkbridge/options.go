package sdkbridge

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// 一期（#384）的运行选项：MCP 转发范围、设置层、子 Agent、模式、名称。
//
// 库层（RunConfig）的零值就是 #381 原来的行为：不开设置层、禁用子 Agent、MCP 全转、不传 mode / name、不输出资源行；
// 命令行层再给出产品默认值（设置层 on、子 Agent off、模式 agent、MCP all，见 cmd/relaymesh-sdk-agent），
// 这样库的老调用方与老测试不会因为加了开关而悄悄变样。

// MCPMode 决定把哪些 MCP 服务器转给 SDK。
type MCPMode string

const (
	// MCPAll 把 mcp.json 里读到的全部服务器转给 SDK（零值也按它处理）。
	MCPAll MCPMode = "all"
	// MCPWorkflow 只转 RelayMesh 自己的那一项：名字里含 relaymesh（不分大小写，忽略 - _ . 与空格）。
	MCPWorkflow MCPMode = "workflow"
	// MCPOff 一个都不转。
	MCPOff MCPMode = "off"
)

// ParseMCPMode 解析 --mcp / RELAYMESH_SDK_MCP：空串 = all。错误信息不带参数名，由调用方加。
func ParseMCPMode(s string) (MCPMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "all":
		return MCPAll, nil
	case "workflow":
		return MCPWorkflow, nil
	case "off":
		return MCPOff, nil
	}
	return MCPAll, modelErrorf("值 %q 不认识：写 all、workflow 或 off", s)
}

func (m MCPMode) valid() bool {
	switch m {
	case "", MCPAll, MCPWorkflow, MCPOff:
		return true
	}
	return false
}

var relayMeshNameCleaner = strings.NewReplacer("-", "", "_", "", ".", "", " ", "")

// isRelayMeshServer 判断服务器名是不是 RelayMesh 自己的 MCP 入口（relaymesh / RelayMesh / user-relay-mesh / relaymesh-private 都算）。
func isRelayMeshServer(name string) bool {
	return strings.Contains(relayMeshNameCleaner.Replace(strings.ToLower(name)), "relaymesh")
}

// FilterMCP 按模式筛出要转给 SDK 的服务器；dropped 是被丢掉的服务器名（排序，写进诊断）。
// 警告与来源原样保留。机密仍要从**完整**的 load 里登记脱敏：设置层打开时 SDK 自己也会读 mcp.json，它的输出里可能带出这些值。
// 认不出的模式一律按「不转」处理（宁可少转，不可多转）；RunConfig 校验会先把它拒掉。
func FilterMCP(load MCPLoad, mode MCPMode) (kept MCPLoad, dropped []string) {
	if mode == "" || mode == MCPAll {
		return load, nil
	}
	kept = MCPLoad{Servers: map[string]MCPServer{}, Warnings: load.Warnings, Sources: load.Sources}
	for _, name := range load.Names() {
		if mode == MCPWorkflow && isRelayMeshServer(name) {
			kept.Servers[name] = load.Servers[name]
			continue
		}
		dropped = append(dropped, name)
	}
	return kept, dropped
}

// AgentMode 是智能体的工作模式（AgentOptions.mode / SendOptions.mode）。
type AgentMode string

const (
	ModeAgent AgentMode = "agent"
	ModePlan  AgentMode = "plan"
)

// ParseAgentMode 解析 --mode / RELAYMESH_SDK_MODE：空串 = agent。
func ParseAgentMode(s string) (AgentMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "agent":
		return ModeAgent, nil
	case "plan":
		return ModePlan, nil
	}
	return ModeAgent, modelErrorf("值 %q 不认识：写 agent 或 plan", s)
}

func (m AgentMode) valid() bool { return m == "" || m == ModeAgent || m == ModePlan }

// protoEnum 是桥协议里的枚举名（sdk.v1 AgentModeOption）。
func (m AgentMode) protoEnum() string {
	if m == ModePlan {
		return "AGENT_MODE_OPTION_PLAN"
	}
	return "AGENT_MODE_OPTION_AGENT"
}

// settingSourceEnums 是设置来源到桥协议枚举名的对照（sdk.v1 SettingSource）。
var settingSourceEnums = map[string]string{
	"project": "SETTING_SOURCE_PROJECT",
	"user":    "SETTING_SOURCE_USER",
	"team":    "SETTING_SOURCE_TEAM",
	"mdm":     "SETTING_SOURCE_MDM",
	"plugins": "SETTING_SOURCE_PLUGINS",
	"all":     "SETTING_SOURCE_ALL",
}

// DefaultSettingSources 是设置层打开时默认读取的来源：项目层（.cursor/ 下的规则、skills、hook、子 Agent）与用户层（~/.cursor/ 下的同类）。
func DefaultSettingSources() []string { return []string{"project", "user"} }

// ParseSettingSources 解析逗号分隔的来源列表（project、user、team、mdm、plugins、all）：小写、去重、保持顺序；
// 空串 = 默认来源。all 已包含全部，不能和别的来源一起写。
func ParseSettingSources(s string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		if name == "" {
			continue
		}
		if _, ok := settingSourceEnums[name]; !ok {
			return nil, modelErrorf("设置来源 %q 不认识：可写 project、user、team、mdm、plugins、all（逗号分隔）", strings.TrimSpace(part))
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return DefaultSettingSources(), nil
	}
	if seen["all"] && len(out) > 1 {
		return nil, modelErrorf("设置来源 all 已包含全部来源，不要和别的来源一起写")
	}
	return out, nil
}

// settingSourceProto 把来源名换成桥协议的枚举名；有认不出的返回 false。
func settingSourceProto(names []string) ([]string, bool) {
	out := make([]string, 0, len(names))
	for _, n := range names {
		e, ok := settingSourceEnums[strings.ToLower(strings.TrimSpace(n))]
		if !ok {
			return nil, false
		}
		out = append(out, e)
	}
	return out, true
}

// maxAgentNameRunes 是智能体名称的长度上限（字符数）。
const maxAgentNameRunes = 80

// NormalizeAgentName 校验并规整智能体名称：去首尾空白；不能有控制字符（换行会破坏日志与 Hub 的单行显示）；不超过 80 个字符。
func NormalizeAgentName(s string) (string, error) {
	s = strings.TrimSpace(s)
	switch {
	case !utf8.ValidString(s):
		return "", modelErrorf("名称不是合法的 UTF-8")
	case utf8.RuneCountInString(s) > maxAgentNameRunes:
		return "", modelErrorf("名称太长（最多 %d 个字符）", maxAgentNameRunes)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", modelErrorf("名称里不能有控制字符（换行、制表符等）")
		}
	}
	return s, nil
}
