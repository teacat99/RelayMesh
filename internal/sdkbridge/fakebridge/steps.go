package fakebridge

import "encoding/json"

// 搭建场景的小工具（测试与 e2e 用）：把常见的流消息与脚本拼起来，省得到处手写 JSON。

// SDKMessage 造一条 sdkMessage 流消息（RunStreamMessage 的 sdkMessage 信封）；msg 里字符串的 {{agent}} / {{run}} 由假桥替换。
func SDKMessage(typ string, msg map[string]any) Step {
	b, err := json.Marshal(map[string]any{"sdkMessage": map[string]any{"type": typ, "message": msg}})
	if err != nil {
		panic(err) // 只可能是调用方传了不能序列化的值：搭场景时的编程错误
	}
	return Step{Emit: b}
}

// InitMessage 是真桥那样带 run id 的第一条消息：垫片靠它学到 run id（取消与断流续追都要用）。
func InitMessage() Step {
	return SDKMessage("system", map[string]any{"subtype": "init", "agent_id": "{{agent}}", "run_id": "{{run}}"})
}

// AssistantMessage 是一条助手文字。
func AssistantMessage(text string) Step {
	return SDKMessage("assistant", map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}})
}

// ResultOf 是写终局的一步。
func ResultOf(spec ResultSpec) Step { return Step{Result: &spec} }

// Scripted 造一个只有一条（匹配一切的）脚本的场景。
func Scripted(steps ...Step) Scenario {
	return Scenario{Scripts: []ScriptRule{{Steps: steps}}}
}
