package hookcli

import (
	"io"
	"os"
	"strings"
)

// Grok 主机方言（#411）。
//
// 2026-12-08 起，本机（以及 Cursor 的 grok-switch 管到的机器）上的 agent / cursor-agent 被换成了 Grok 主机（grok 2.x）。
// Grok 不运行 Cursor 格式的 hook 登记（只在特定开关下跑 preToolUse，也不转交 additional_context），
// 但它自己的 hook 体系（~/.grok/hooks/*.json，Claude 兼容的 matcher group 格式）在无头 `agent -p` 里照常工作，
// 载荷里有对话编号（session_id，与 stream-json 里、--resume 用的一致）、工作区、工具名与耗时，
// PostToolUse / Stop 返回的 hookSpecificOutput.additionalContext 也会交给模型（真实运行验证过，见 #411）。
//
// 做法是「翻译层」，上报内容与白名单（buildEventReport / sanitizeReport）一字不改，Hub 侧也不用动：
//
//	relaymesh-hook --grok <事件子命令>
//
// 1. 输入：把 Grok 的载荷翻译成 Cursor 形状的载荷（只挑需要的字段，其余内容一个字都不带），交给原来的 runHookPayload；
// 2. 输出：把原来的结果（additional_context / followup_message）翻译成 Grok 的输出格式。
//
// 铁律不变：只报「发生了什么」，从不报内容。tool_input / tool_response / lastAssistantMessage 等字段在翻译时就丢掉，
// 有测试守着（grok_test.go）。

// grokFlag 是 Grok 方言的命令行开关：relaymesh-hook --grok <事件>、relaymesh-hook install --grok。
const grokFlag = "--grok"

// grokVersionLabel 是 Grok 主机上报的 cursor_version：hook 拿不到 Grok 的版本号（载荷与环境变量里都没有），
// 只能给一个能认出主机类型的标签；Hub 用它区分「Cursor CLI」与「Grok 主机」。
const grokVersionLabel = "grok"

// grokEvent 是 Grok hook 配置里的事件名与 relaymesh-hook 子命令的对应。顺序就是登记与展示的顺序。
type grokEvent struct {
	Grok string // Grok hook 文件里的事件名
	Sub  string // relaymesh-hook 的子命令（--grok 之后）
}

// Core 报告这个事件是不是收件箱本身就要用的（工具调用后提醒、结束前追问）；其余只为状态上报。
func (e grokEvent) Core() bool { return e.Sub == "post-tool-use" || e.Sub == "stop" }

// grokEvents 列出登记到 Grok 的事件。Grok 没有 afterAgentThought / afterAgentResponse（我们用它们补「思考中」信号），
// 所以比 Cursor 少两类；CLI 运行的状态本来就由运行输出识别兜底（#409），不受影响。
// StopCancelled（用户打断 / 被拒绝 / 达到轮数上限）与 StopFailure（API 错误）是 Grok 独有的回合结束事件，
// 分别按 aborted / error 的 stop 上报，让 Hub 不会把被打断的回合一直当成「在工作」。
var grokEvents = []grokEvent{
	{"PostToolUse", "post-tool-use"},
	{"Stop", "stop"},
	{"SessionStart", "session-start"},
	{"SessionEnd", "session-end"},
	{"UserPromptSubmit", "before-submit-prompt"},
	{"PreToolUse", "pre-tool-use"},
	{"PostToolUseFailure", "post-tool-use-failure"},
	{"PreCompact", "pre-compact"},
	{"StopCancelled", "stop-cancelled"},
	{"StopFailure", "stop-failure"},
}

// grokOnlySpecs 是 Grok 独有的事件（Cursor 没有），上报名沿用 stop，状态由翻译层写进载荷。观察型事件：不需要回包。
var grokOnlySpecs = []eventSpec{
	{Sub: "stop-cancelled", Wire: "stop", Async: true},
	{Sub: "stop-failure", Wire: "stop", Async: true},
}

func grokSpecForSub(sub string) *eventSpec {
	for i := range grokOnlySpecs {
		if grokOnlySpecs[i].Sub == sub {
			return &grokOnlySpecs[i]
		}
	}
	return specForSub(sub)
}

// firstString 返回第一个非空（去掉首尾空白后）的字符串。
func firstString(vals ...any) string {
	for _, v := range vals {
		if s, ok := v.(string); ok {
			if s = strings.TrimSpace(s); s != "" {
				return s
			}
		}
	}
	return ""
}

func truthy(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

// grokPayload 把 Grok 的载荷翻译成 Cursor 形状的载荷（只带需要的字段）。ok=false 表示这个事件不该处理（静默放行）：
//   - 子智能体里发生的事件（载荷带 subagentType）：它不是主会话的，不上报、不提醒；
//   - 会话结束时额外触发的那一次 Stop（reason 是 shutdown / channel_closed，没有回合可追问）：会话结束由 SessionEnd 表达，
//     而且两者是同时触发的、先后不定，晚到的 stop 可能把已结束的会话误判回空闲。
func grokPayload(sub string, in map[string]any, getenv func(string) string) (map[string]any, bool) {
	if firstString(in["subagentType"], in["subagent_type"]) != "" {
		return nil, false
	}
	out := map[string]any{
		payloadClientKind: "cli",
		"cursor_version":  grokVersionLabel,
	}
	// 对话编号：session_id 与 stream-json 里的、--resume 用的对话编号一致。
	if cid := firstString(in["session_id"], in["sessionId"], getenv("GROK_SESSION_ID")); cid != "" {
		out["conversation_id"] = cid
	}
	// 工作区：workspaceRoot 当 Cursor 的 workspace_roots；cwd 原样带上（找配置、定项目目录都会用到）。
	if root := firstString(in["workspaceRoot"], getenv("GROK_WORKSPACE_ROOT")); root != "" {
		out["workspace_roots"] = []any{root}
	}
	if cwd := firstString(in["cwd"]); cwd != "" {
		out["cwd"] = cwd
	}
	if tool := firstString(in["tool_name"], in["toolName"]); tool != "" {
		out["tool_name"] = tool
	}
	for _, key := range []string{"duration_ms", "durationMs"} {
		if v, ok := in[key]; ok {
			out["duration_ms"] = v
			break
		}
	}
	switch sub {
	case "stop":
		reason := firstString(in["reason"])
		if reason != "" && reason != "end_turn" {
			return nil, false
		}
		// stopHookActive：智能体正在为「上一次 Stop hook 的拦截」继续工作。Grok 只给布尔值，数不到 2，
		// 所以宁少勿多：每个回合最多追问一次（Cursor 路径是两次）；再来的那一次只上报、不再拦（也避免和 Grok 自己的 8 次上限纠缠）。
		if truthy(in["stopHookActive"]) || truthy(in["stop_hook_active"]) {
			out["loop_count"] = float64(maxStopLoops)
		}
	case "stop-cancelled":
		out["status"] = "aborted"
	case "stop-failure":
		out["status"] = "error"
	case "session-end":
		if reason := firstString(in["reason"]); reason != "" {
			out["reason"] = reason
		}
	}
	return out, true
}

// grokOutput 把原来的结果（Cursor 形状）翻译成 Grok 的输出：
//   - 工具调用后的提醒：additional_context → PostToolUse 的 hookSpecificOutput.additionalContext（模型下一步就读到）；
//   - 结束前的追问：followup_message → Stop 的 hookSpecificOutput.additionalContext（「非错误反馈」：智能体再做一轮，不当作 hook 出错）；
//   - 其余事件一律 {}（Grok 把它当作「没有意见」；不能沿用 Cursor 的 {"continue": true} 之类）。
func grokOutput(sub string, res map[string]any) map[string]any {
	switch sub {
	case "post-tool-use":
		if msg, _ := res["additional_context"].(string); strings.TrimSpace(msg) != "" {
			return grokContext("PostToolUse", msg)
		}
	case "stop":
		if msg, _ := res["followup_message"].(string); strings.TrimSpace(msg) != "" {
			return grokContext("Stop", msg)
		}
	}
	return map[string]any{}
}

func grokContext(event, msg string) map[string]any {
	return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": event, "additionalContext": msg}}
}

// RunHookGrok 执行一个 Grok 事件（子命令名见 grokEvents）；任何异常都静默放行，输出 {}。
func RunHookGrok(sub string, stdin []byte) (out map[string]any) {
	out = map[string]any{}
	spec := grokSpecForSub(sub)
	if spec == nil {
		return out
	}
	defer func() {
		if recover() != nil {
			out = map[string]any{}
		}
	}()
	payload, ok := grokPayload(sub, readPayload(stdin), os.Getenv)
	if !ok {
		return out
	}
	return grokOutput(sub, runHookPayload(spec, payload))
}

// mainGrok 是 `relaymesh-hook --grok <事件>` 的入口，永远返回 0：
// Grok 把 Stop / PostToolUse 的退出码 2 当成「拦住这一次结束 / 把标准错误喂给模型」，
// 所以一次用法错误（比如配置里写错了子命令）也不能变成这种副作用——静默放行就好。
func mainGrok(args []string) int {
	if len(args) < 3 {
		return 0
	}
	stdin, _ := io.ReadAll(os.Stdin)
	EmitHookOutput(RunHookGrok(args[2], stdin))
	return 0
}
