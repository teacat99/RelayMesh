package termproto

import (
	"regexp"
	"time"
)

// 设备日志读取（#427 第二增量）：Hub 经 Agent 取回设备端持久日志的最近几行。目前只有 Android App 里的 Agent 提供
// （App 把日志文件的路径与开关文件交给 Agent 库），桌面主机与旧版本不声明这项能力。
//
// 与终端记录读取同一种做法：请求—应答，内容只在请求时从设备经 Agent 流过 Hub 的内存，Hub 不落盘。
// 是否允许完全由设备所有者在本机的开关决定：Meta.LogRead 只是给界面的提示，每次请求 Agent 仍重读开关；Hub 没有任何办法远程打开它。
const (
	TLogRead   = "log_read"   // Hub→Agent：读取某个来源最近的若干行
	TLogData   = "log_data"   // Agent→Hub：日志内容
	TLogDenied = "log_denied" // Agent→Hub：拒绝（开关没开、没有这个来源、忙、读取失败）
)

// Meta.LogRead 的取值；空串是不支持（旧版本、桌面主机、临时身份）。
const (
	LogReadOff = "off" // 支持，但设备所有者没有在本机打开「允许 Hub 读取」
	LogReadOn  = "on"  // 支持，且已打开
)

// 日志来源（LogRead.Src / LogData.Src）；请求里省略 Src 等于 LogSrcDevice。
const (
	LogSrcDevice = "device" // App 的生命周期、保活巡检、退出记录、宿主状态（设备端自己写的 device.log）
	LogSrcAgent  = "agent"  // Agent 库的连接与会话日志（agent.log）
)

// 拒绝原因（LogDenied.Reason）。
const (
	LogDeniedOff         = "off"         // 设备所有者没有打开「允许 Hub 读取」
	LogDeniedUnsupported = "unsupported" // 这台设备没有提供这个来源（没配置日志文件）
	LogDeniedBusy        = "busy"        // Agent 正在读上一份
	LogDeniedBad         = "bad_request" // 请求的形状不对
	LogDeniedError       = "error"       // 读文件失败
)

// 尺寸与频率约束。
const (
	DefaultLogLines = 200
	MaxLogLines     = 500
	// MaxLogLineRunes 是单行的字数上限（设备端每行本来就带长度上限，这里是兜底）。
	MaxLogLineRunes = 1000
	// MaxLogDataBytes 是一条 log_data 序列化后的字节上限：Hub 的读取端对超过 MaxControlFrame（64 KiB）的帧直接断开连接，
	// 所以 Agent 放不下时丢最早的行（并标 Truncated），而不是发一个超限的帧。
	MaxLogDataBytes = 48 << 10
	// LogReadMinInterval 是 Hub 对同一台主机两次读取的最小间隔：设备日志只在人排查问题时看，不需要更快；限频同时也挡住了脚本的刷读。
	LogReadMinInterval = 5 * time.Second
)

// LogRead 请求读取一个来源最近的 Max 行（0 = DefaultLogLines，上限 MaxLogLines）。
type LogRead struct {
	T   string `json:"t"`
	Req uint32 `json:"req"`
	Src string `json:"src,omitempty"`
	Max int    `json:"max,omitempty"`
}

// ValidLogSrc 报告 s 是不是已知的日志来源（空串按默认来源处理，不在这里判）。
func ValidLogSrc(s string) bool { return s == LogSrcDevice || s == LogSrcAgent }

// Problem 返回请求形状上的问题（空串 = 没有）。Agent 收到不合规的请求回 bad_request，Hub 自己构造的请求不会有问题。
func (m LogRead) Problem() string {
	if m.Src != "" && !ValidLogSrc(m.Src) {
		return "unknown log source"
	}
	if m.Max < 0 || m.Max > MaxLogLines {
		return "max out of range"
	}
	return ""
}

// Source 返回生效的来源（省略时是设备日志）。
func (m LogRead) Source() string {
	if m.Src == "" {
		return LogSrcDevice
	}
	return m.Src
}

// Lines 返回生效的行数。
func (m LogRead) Lines() int {
	if m.Max <= 0 {
		return DefaultLogLines
	}
	return min(m.Max, MaxLogLines)
}

// LogData 是读取的结果：Lines 按时间从旧到新，每行一条，已去掉控制字符并抹掉令牌样式的内容。
type LogData struct {
	T     string   `json:"t"`
	Req   uint32   `json:"req"`
	Src   string   `json:"src"`
	Lines []string `json:"lines"`
	// Truncated 为 true 表示比这些行更早的内容还有，只是受行数 / 字节上限放不下。
	Truncated bool `json:"truncated,omitempty"`
	// At 是 Agent 时钟的 Unix 毫秒，仅供展示（和日志行首的时间对一下设备时钟有没有跑偏）。
	At int64 `json:"at,omitempty"`
}

// LogDenied 是拒绝应答。
type LogDenied struct {
	T      string `json:"t"`
	Req    uint32 `json:"req"`
	Reason string `json:"reason"`
}

// Sanitized 净化 Agent 发来的应答（不可信输入）：来源只认已知值，行数与单行长度封顶，每行重新去控制字符并抹令牌。
// 条目放不下时保留最新的（尾部）。
func (m LogData) Sanitized() LogData {
	out := LogData{T: TLogData, Req: m.Req, Src: LogSrcDevice, Truncated: m.Truncated, At: m.At}
	if ValidLogSrc(m.Src) {
		out.Src = m.Src
	}
	lines := m.Lines
	if len(lines) > MaxLogLines {
		lines = lines[len(lines)-MaxLogLines:]
		out.Truncated = true
	}
	out.Lines = make([]string, 0, len(lines))
	for _, l := range lines {
		if l = SanitizeLogLine(l); l != "" {
			out.Lines = append(out.Lines, l)
		}
	}
	return out
}

// Sanitized 净化拒绝原因：只认已知取值，别的一律当作 error。
func (m LogDenied) Sanitized() LogDenied {
	out := LogDenied{T: TLogDenied, Req: m.Req, Reason: LogDeniedError}
	switch m.Reason {
	case LogDeniedOff, LogDeniedUnsupported, LogDeniedBusy, LogDeniedBad, LogDeniedError:
		out.Reason = m.Reason
	}
	return out
}

// SanitizeLogLine 把一行日志规整成可安全展示的纯文本（控制字符、双向控制符、零宽字符一律去除，连续空白折叠，
// 单行最多 MaxLogLineRunes 个字），并抹掉令牌样式的内容。Agent 发出前与 Hub 收到后各做一遍——抹令牌是幂等的。
func SanitizeLogLine(s string) string {
	return RedactLogLine(SanitizeText(s, MaxLogLineRunes))
}

// 令牌样式的内容：设备日志本来就不写密钥（见 App 的 DeviceLog），这是再加的一道防线，宁可多抹、但不抹普通的词
// （比如「basic settings」「token expired」都不动，只抹键名后面 = / : 连着的值）。
var (
	// Bearer 令牌。
	reBearer = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	// key=value / key: value / "key":"value" 里键是令牌、口令、密钥、cookie 一类的；值前面可以有一个认证方案词（Authorization: Basic xxx）。
	reSecretKV = regexp.MustCompile(`(?i)\b(token|secret|passw(?:or)?d|passwd|api[_-]?key|authorization|cookie|session[_-]?id|private[_-]?key)("?\s*[=:]\s*)("?)(?:(?:bearer|basic|digest)\s+)?[^\s"',;]{4,}`)
	// URL 里的 user:password@。
	reURLUserinfo = regexp.MustCompile(`(?i)(://)[^\s/@:]+:[^\s/@]+@`)
	// 长而不透明的串（base64url / 十六进制 / JWT 的某一段）：40 个以上连续的 [A-Za-z0-9+_-]。路径里的 / 与 . 会把它截断，不会误抹长路径。
	reOpaque = regexp.MustCompile(`[A-Za-z0-9+_-]{40,}={0,2}`)
)

// RedactLogLine 抹掉一行日志里令牌样式的内容（保留键名与周围文字，值换成 ***）。幂等。
func RedactLogLine(s string) string {
	if s == "" {
		return s
	}
	s = reBearer.ReplaceAllString(s, "Bearer ***")
	s = reSecretKV.ReplaceAllString(s, "$1$2$3***")
	s = reURLUserinfo.ReplaceAllString(s, "$1***@")
	if len(s) >= 40 {
		s = reOpaque.ReplaceAllString(s, "***")
	}
	return s
}
