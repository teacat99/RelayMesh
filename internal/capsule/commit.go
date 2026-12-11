package capsule

import "strings"

// SameCommit 判断两个提交哈希是否指向同一个提交：忽略大小写与首尾空白，长短不一时按前缀比较（7 位短哈希与 40 位全哈希算同一个）。
// 任一边为空返回 false——「没有锚点」不能被当成「与某个锚点相同」。
//
// checkpoint_verify（MCP）与恢复胶囊的「交付锚点变了」事件判定共用这一个定义，免得两边对「变没变」的口径不同。
func SameCommit(a, b string) bool {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if a == "" || b == "" {
		return false
	}
	return a == b || strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// ShortCommit 取提交哈希的前 7 位，用于文案；不足 7 位原样返回（已去掉首尾空白）。
func ShortCommit(h string) string {
	h = strings.TrimSpace(h)
	if len(h) > 7 {
		return h[:7]
	}
	return h
}
