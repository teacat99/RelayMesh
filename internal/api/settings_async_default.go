package api

import (
	"context"
	"errors"
)

// 「异步下默认不阻塞」开关（#369 / E1，Q303 a）在保存设置时的两条规则。
//
// 开关是全局设置里的一个布尔键 asyncDefaultNonBlocking：开着（默认）时，异步对话已生效的工作流里 interactive_feedback
// 没写 wait 就发成不阻塞的通知；关掉就回到「一律阻塞」。它是这次改动的退路，所以必须保证「关了就一直关着」：
//
//  1. 设置是整份覆盖保存的（store.SaveSettings），没带这个键的客户端（旧版网页缓存、第三方脚本）保存别的设置时，
//     不能把用户关掉的开关悄悄丢回默认——没带键就沿用库里现有的值（同 upgradeHoldSeconds，#341）；
//  2. 键的类型错了（字符串 "false"、数字）不能进库：它会让整份全局设置反序列化失败。必须是布尔；null 表示恢复默认（开），
//     把键删掉，让读取方走默认值。
const asyncDefaultSettingKey = "asyncDefaultNonBlocking"

var errBadAsyncDefault = errors.New("asyncDefaultNonBlocking 应为 true 或 false（null 表示恢复默认：开）")

// normalizeAsyncDefault 校验并规整 payload 里的 asyncDefaultNonBlocking，返回这个键是否出现在请求里（null 也算出现）。
func normalizeAsyncDefault(payload map[string]any) (present bool, err error) {
	raw, ok := payload[asyncDefaultSettingKey]
	if !ok {
		return false, nil
	}
	if raw == nil {
		delete(payload, asyncDefaultSettingKey)
		return true, nil
	}
	if _, isBool := raw.(bool); !isBool {
		return true, errBadAsyncDefault
	}
	return true, nil
}

// keepAsyncDefault 在保存请求没带 asyncDefaultNonBlocking 时，把库里现有的值带进 payload（库里没设过就什么都不加）。
func (h *APIHandler) keepAsyncDefault(ctx context.Context, payload map[string]any) {
	cur, err := h.store.GetSettings(ctx)
	if err != nil {
		return
	}
	if v, ok := cur[asyncDefaultSettingKey]; ok {
		payload[asyncDefaultSettingKey] = v
	}
}
