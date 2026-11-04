// Package semantic 是可选语义检索的第二部分（#266 步骤 2b）：切块、向量量化、凭据隐去、内存向量索引、
// 后台嵌入流水线与语义查询。
//
// 它站在 internal/embedding（配置、密钥、外呼、预算）与 internal/store（条目与向量的持久化）之上：
// 所有出站请求只走 embedding.Service.Embed，所有数据库读写只走 store 的导出方法。
//
// 不变量（设计稿 .cursor/planning/2026-10-26-266-step2b-vector-pipeline-design.md 第 0 节）：
//
//	V1 关闭 = 零：没有后台协程、没有出站、没有内存缓存。
//	V2 同意范围：只有「已勾选项目 ∩ 允许类型」的内容会出站。
//	V3 凭据隐去：出站文本里的凭据特征先替换成 Redacted。
//	V4 回源校验：语义命中要重新读源行、重算文本哈希，对不上就丢弃。
//	V5 预算：出站只走 Service.Embed。
//	V6 资源有界：块数上限、单条最多 MaxChunks 块、出站期间不占数据库连接。
//	V7 签名一致：向量只和同一个 model|dims 签名的向量比较。
//	V8 撤回即删：取消勾选项目，该项目的向量立即删除。
package semantic

import "regexp"

// Redacted 是被隐去内容的替换文字。
const Redacted = "[已隐去]"

type redactRule struct {
	name string
	re   *regexp.Regexp
	repl string
}

// redactRules 是凭据特征表。顺序有意义：先替换形状最确定的，最后才是「键 = 值」的通用规则。
// 它是第二道防线（第一道是「按项目勾选、只发知识型内容」），不保证识别所有格式；手册里写明。
var redactRules = []redactRule{
	{"private-key", regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|\z)`), Redacted},
	{"url-userinfo", regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.\-]*://[^\s/:@]+:)[^\s/@]+(@)`), "${1}" + Redacted + "${2}"},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`), Redacted},
	{"auth-header", regexp.MustCompile(`(?i)\b(bearer|basic)(\s+)[A-Za-z0-9._~+/=\-]{16,}`), "${1}${2}" + Redacted},
	{"sk-token", regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{16,}`), Redacted},
	{"aws-key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), Redacted},
	{"github-token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,})`), Redacted},
	{"slack-token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9\-]{10,}`), Redacted},
	{"google-key", regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{30,}`), Redacted},
	{"long-hex", regexp.MustCompile(`\b[0-9a-fA-F]{48,}\b`), Redacted},
	{"assignment", regexp.MustCompile("(?i)((?:pass(?:word|wd)?|secret|api[_\\-]?key|access[_\\-]?key|(?:access|auth|refresh|bearer|session)[_\\-]?token|token|private[_\\-]?key|passphrase|密码|口令|密钥|令牌)\\s*[:=：]\\s*[\"'`]?)[^\\s\"'`,;，；]{6,}"), "${1}" + Redacted},
}

// Redact 把凭据特征替换成 Redacted。纯函数、确定性、幂等：嵌入时与回源校验时用的是同一个，
// 所以隐去不会让文本哈希对不上。
func Redact(s string) string {
	for _, r := range redactRules {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}
