package sdkbridge

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// SDKErrorDetails 是桥附在 Connect 错误上的结构化详情（sdk.v1.SdkErrorDetails）。
type SDKErrorDetails struct {
	RequestID  string
	Code       string // SDK 错误码的名字，去掉 SDK_ERROR_CODE_ 前缀（RATE_LIMIT_EXCEEDED……）；未分类为空
	Message    string
	HelpURL    string
	Provider   string
	RetryAfter time.Duration
}

// sdkErrorCodeNames 是 SdkErrorCode 枚举的数字到名字（sdk_errors.proto；将来新增的数字认不出就当未分类）。
var sdkErrorCodeNames = map[int]string{
	1: "UNAUTHORIZED", 2: "API_KEY_NOT_FOUND", 3: "PLAN_REQUIRED", 4: "ROLE_FORBIDDEN", 5: "FEATURE_UNAVAILABLE",
	6: "AGENT_NOT_FOUND", 7: "RUN_NOT_FOUND", 8: "VALIDATION_ERROR", 9: "INVALID_MODEL", 10: "INVALID_BRANCH_NAME",
	11: "REPOSITORY_REQUIRED", 12: "REPOSITORY_ACCESS", 13: "PR_RESOLUTION_FAILED", 14: "USAGE_LIMIT_EXCEEDED",
	15: "AGENT_BUSY", 16: "AGENT_ARCHIVED", 17: "RUN_NOT_CANCELLABLE", 18: "RATE_LIMIT_EXCEEDED",
	19: "UPSTREAM_ERROR", 20: "INTERNAL_ERROR", 21: "CLIENT_CANCELLED",
}

// normalizeSDKCode 把「SDK_ERROR_CODE_RATE_LIMIT_EXCEEDED」「rate_limit_exceeded」「18」都归一成 RATE_LIMIT_EXCEEDED；
// 认不出（含 UNSPECIFIED）返回空串。
func normalizeSDKCode(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "SDK_ERROR_CODE_")
	if s == "" || s == "UNSPECIFIED" || s == "0" {
		return ""
	}
	if n, err := strconv.Atoi(s); err == nil {
		return sdkErrorCodeNames[n]
	}
	for _, name := range sdkErrorCodeNames {
		if name == s {
			return s
		}
	}
	return ""
}

// decodeSDKErrorDetails 先看 details[].debug（桥已经解开的 JSON），没有可用的错误码再解 details[].value（未补齐的 base64 的 protobuf）。
func decodeSDKErrorDetails(debug json.RawMessage, value string) (SDKErrorDetails, bool) {
	var d SDKErrorDetails
	got := false
	if len(debug) > 0 {
		if o, ok := parseObj(debug); ok {
			d.Code = normalizeSDKCode(o.str("sdkErrorCode", "sdk_error_code"))
			if d.Code == "" {
				if v, ok := o.raw("sdkErrorCode", "sdk_error_code"); ok {
					d.Code = normalizeSDKCode(strings.Trim(string(v), `" `))
				}
			}
			d.Message = o.str("message")
			d.RequestID = o.str("requestId", "request_id")
			d.HelpURL = o.str("helpUrl", "help_url")
			d.Provider = o.str("provider")
			d.RetryAfter = parseDurationJSON(o, "retryAfter", "retry_after")
			got = d.Code != "" || d.Message != "" || d.RequestID != ""
		}
	}
	if d.Code == "" && value != "" {
		if raw, err := decodeBase64Loose(value); err == nil {
			if p, ok := decodeSDKErrorDetailsProto(raw); ok {
				// debug 里已经拿到的字段优先，protobuf 补缺。
				if d.Code == "" {
					d.Code = p.Code
				}
				d.Message = firstNonEmpty(d.Message, p.Message)
				d.RequestID = firstNonEmpty(d.RequestID, p.RequestID)
				d.HelpURL = firstNonEmpty(d.HelpURL, p.HelpURL)
				d.Provider = firstNonEmpty(d.Provider, p.Provider)
				if d.RetryAfter == 0 {
					d.RetryAfter = p.RetryAfter
				}
				got = true
			}
		}
	}
	return d, got
}

func decodeBase64Loose(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "=")); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// parseDurationJSON 解 proto3 JSON 的 Duration：字符串 "3.5s"，或 {seconds,nanos}。
func parseDurationJSON(o obj, keys ...string) time.Duration {
	v, ok := o.raw(keys...)
	if !ok {
		return 0
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		s = strings.TrimSuffix(strings.TrimSpace(s), "s")
		if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 {
			return time.Duration(f * float64(time.Second))
		}
		return 0
	}
	if m, ok := parseObj(v); ok {
		return time.Duration(m.num("seconds"))*time.Second + time.Duration(m.num("nanos"))
	}
	return 0
}

// decodeSDKErrorDetailsProto 手写的最小 protobuf 解码：只认 SdkErrorDetails 的字段，其余按线型跳过；坏数据返回 false。
func decodeSDKErrorDetailsProto(b []byte) (SDKErrorDetails, bool) {
	var d SDKErrorDetails
	ok := false
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			return d, ok
		}
		b = b[n:]
		field, wire := tag>>3, tag&7
		switch wire {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return d, ok
			}
			b = b[n:]
			if field == 2 {
				d.Code = sdkErrorCodeNames[int(v)]
				ok = true
			}
		case 1:
			if len(b) < 8 {
				return d, ok
			}
			b = b[8:]
		case 5:
			if len(b) < 4 {
				return d, ok
			}
			b = b[4:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || uint64(len(b)-n) < l {
				return d, ok
			}
			data := b[n : n+int(l)]
			b = b[n+int(l):]
			switch field {
			case 1:
				d.RequestID, ok = string(data), true
			case 3:
				d.Message, ok = string(data), true
			case 4:
				d.HelpURL = string(data)
			case 5:
				d.Provider = string(data)
			case 6:
				d.RetryAfter = decodeDurationProto(data)
			}
		default:
			return d, ok
		}
	}
	return d, ok
}

func decodeDurationProto(b []byte) time.Duration {
	var secs, nanos int64
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			break
		}
		b = b[n:]
		if tag&7 != 0 {
			break
		}
		v, n := binary.Uvarint(b)
		if n <= 0 {
			break
		}
		b = b[n:]
		switch tag >> 3 {
		case 1:
			secs = int64(v)
		case 2:
			nanos = int64(v)
		}
	}
	return time.Duration(secs)*time.Second + time.Duration(nanos)
}

// ---------- 失败分类 ----------

// 垫片打在标准错误末行的三类（与 internal/terminal/run_exit.go 的 cliErrRe 一致）。
const (
	CatRetriable      = "RetriableError"      // 值得退避之后自动续跑
	CatActionRequired = "ActionRequiredError" // 要人处理，重试没有用
	CatNonRetriable   = "NonRetriableError"   // 不重试
)

// 垫片自造的本地原因码（小写下划线）：Hub 会显示成「错误码 xxx：说明」。
const (
	CodeBridgeMissing    = "bridge_missing"
	CodeBridgeIncompat   = "bridge_incompatible"
	CodeBridgeCrashed    = "bridge_crashed"
	CodeMemoryLimit      = "local_memory_limit"
	CodeQueueTimeout     = "local_queue_timeout"
	CodeKeyMissing       = "unauthenticated"
	CodeKeyFileInvalid   = "invalid_key_file"
	CodeKeyTicketDenied  = "key_ticket_rejected"
	CodeLocalIO          = "local_io_error"
	CodeInterruptedCause = "canceled"
)

// 哨兵错误：垫片侧的失败原因，Classify 据此给出类别与码。
var (
	ErrBridgeMissing  = errors.New("找不到 SDK Bridge 可执行文件")
	ErrBridgeIncompat = errors.New("SDK Bridge 与本垫片不兼容")
	ErrBridgeExited   = errors.New("SDK Bridge 进程意外退出")
	ErrMemoryLimit    = errors.New("SDK Bridge 的内存超过上限")
	ErrQueueTimeout   = errors.New("排队等待并发名额超时")
	ErrNoKey          = errors.New("没有 Cursor API Key")
	ErrKeyFile        = errors.New("API Key 文件不安全或不可读")
	// 从 Hub 取 Key（#384 二期：Key 由 Hub 保管，经一次性票据送达）失败的两类：Denied = 要人处理（票据被拒、Hub 没有可取的 Key、
	// 证书不被信任、地址被跳转），重试没有用；Unavailable = 暂时的（网络、超时、限频、Hub 5xx），值得退避之后重来。
	ErrKeyTicketDenied      = errors.New("Hub 没有给出 Key")
	ErrKeyTicketUnavailable = errors.New("暂时从 Hub 取不到 Key")
	ErrNoPreviousChats      = errors.New("No previous chats found.")
	// ErrSessionNotFound：--resume 指定的 SDK 会话不存在。不降级成新会话（Hub 对 --resume 的运行不会更新对话编号，
	// 静默分叉会让上下文悄悄丢掉），而是明确失败并告诉用户怎么办。
	ErrSessionNotFound = errors.New("找不到要续接的 SDK 会话")
)

// Failure 是一次失败的分类结果。
type Failure struct {
	// Category 是 CatRetriable / CatActionRequired / CatNonRetriable；空串 = 认不出原因（不打印类别行，Hub 当「未知」只通知、不自动续跑）。
	Category string
	// Code 是括号里的码：最接近的 Connect 码（Hub 的 cliCodeText 只认这 16 个），或本地原因码。
	Code string
	// Message 是一行说明（SDK 原码写在里面）。
	Message string
	// Cancelled 表示这次是被取消（退出码 130），不算失败。
	Cancelled bool
}

// ErrorLine 是打在 stderr 末行的文本；没有类别时就是说明本身。
func (f Failure) ErrorLine() string {
	msg := oneLine(f.Message)
	if f.Category == "" {
		return msg
	}
	if f.Code == "" {
		return f.Category + ": " + msg
	}
	return f.Category + ": [" + f.Code + "] " + msg
}

// sdkCodeClass 是 SDK 错误码到（类别，最接近的 Connect 码）的映射（方案 §13.4 第 1 条）。
var sdkCodeClass = map[string][2]string{
	"UNAUTHORIZED":         {CatActionRequired, "unauthenticated"},
	"API_KEY_NOT_FOUND":    {CatActionRequired, "unauthenticated"},
	"PLAN_REQUIRED":        {CatActionRequired, "permission_denied"},
	"ROLE_FORBIDDEN":       {CatActionRequired, "permission_denied"},
	"FEATURE_UNAVAILABLE":  {CatActionRequired, "permission_denied"},
	"USAGE_LIMIT_EXCEEDED": {CatActionRequired, "resource_exhausted"},
	"VALIDATION_ERROR":     {CatNonRetriable, "invalid_argument"},
	"INVALID_MODEL":        {CatNonRetriable, "invalid_argument"},
	"INVALID_BRANCH_NAME":  {CatNonRetriable, "invalid_argument"},
	"REPOSITORY_REQUIRED":  {CatNonRetriable, "failed_precondition"},
	"REPOSITORY_ACCESS":    {CatNonRetriable, "failed_precondition"},
	"PR_RESOLUTION_FAILED": {CatNonRetriable, "failed_precondition"},
	"AGENT_NOT_FOUND":      {CatNonRetriable, "not_found"},
	"RUN_NOT_FOUND":        {CatNonRetriable, "not_found"},
	"AGENT_ARCHIVED":       {CatNonRetriable, "failed_precondition"},
	"AGENT_BUSY":           {CatNonRetriable, "failed_precondition"},
	"RUN_NOT_CANCELLABLE":  {CatNonRetriable, "failed_precondition"},
	"RATE_LIMIT_EXCEEDED":  {CatRetriable, "resource_exhausted"},
	"UPSTREAM_ERROR":       {CatRetriable, "unavailable"},
	"INTERNAL_ERROR":       {CatRetriable, "internal"},
}

// transientHints 是错误文字里「像是网络 / 上游暂时出问题」的特征（桥把网络失败包成没有分类的 internal 错误）。
var transientHints = []string{
	"network request failed", "fetch failed", "econnreset", "econnrefused", "etimedout", "enotfound",
	"socket hang up", "connection reset", "connection refused", "timed out", "timeout", "temporarily unavailable",
	"try again", "overloaded",
}

// transientHTTPRe 认文字里单独出现的 502 / 503 / 504（带单词边界，免得把「request 15031234」当成网关错误）。
var transientHTTPRe = regexp.MustCompile(`(^|[^0-9A-Za-z])50[234]([^0-9A-Za-z]|$)`)

// ClassifySDK 按 SDK 错误码（名字，可带前缀，可为空）与文字给运行失败分类：码认得就按表，
// 不认得但文字像是瞬时网络故障就按「可重试」，其余认不出（Category 为空）。
func ClassifySDK(code, message string, retryAfter time.Duration) Failure {
	name := normalizeSDKCode(code)
	msg := strings.TrimSpace(message)
	if cls, ok := sdkCodeClass[name]; ok {
		text := name
		if msg != "" {
			text += ": " + msg
		}
		if retryAfter > 0 && cls[0] == CatRetriable {
			text += fmt.Sprintf("（建议等 %s 后重试）", retryAfter.Round(time.Second))
		}
		return Failure{Category: cls[0], Code: cls[1], Message: text}
	}
	if name == "CLIENT_CANCELLED" {
		return Failure{Cancelled: true, Message: "CLIENT_CANCELLED: " + msg}
	}
	low := strings.ToLower(msg)
	transient := transientHTTPRe.MatchString(low)
	for _, h := range transientHints {
		if transient {
			break
		}
		transient = strings.Contains(low, h)
	}
	if transient {
		return Failure{Category: CatRetriable, Code: "unavailable", Message: firstNonEmpty(msg, "网络或上游暂时不可用")}
	}
	return Failure{Message: firstNonEmpty(msg, "SDK 报告运行失败，没有给出原因")}
}

// 传输层故障的文字特征（#384 §3.2）：桥会把「和服务器通讯失败」包成没有错误码的 ERROR 终局，人话的原因只出现在文字里
// （最近的 status 消息，或助手的最后一段文字）。官方 CLI 遇到这种故障会自己重试，垫片把它们分成「可重试」，Hub 才会退避后接着续跑。
var (
	transportConnectRe   = regexp.MustCompile(`(?i)ConnectError:\s*\[(unavailable|aborted|deadline_exceeded)\]`)
	transportRetriableRe = regexp.MustCompile(`(?i)\bRetriableError\b(?::\s*\[([a-z_]+)\])?`)
	transportCommRe      = regexp.MustCompile(`(?i)something went wrong communicating with the server`)
)

// transportRetriableCodes 是 RetriableError 方括号里认的码；别的（或没写）一律按 unavailable。
var transportRetriableCodes = map[string]bool{
	"unavailable": true, "aborted": true, "deadline_exceeded": true, "resource_exhausted": true, "internal": true,
}

// maxTransportScan 是只看文字末尾多少字节：故障说明总在最后，别在一整段长回复上跑正则。
const maxTransportScan = 8 << 10

// ClassifyTransportText 认传输层故障的文字：认得就返回「可重试」与最接近的 Connect 码，认不得返回 false。
// 只该在运行以 ERROR 终局、且按错误码 / 文字都没分出类别时才调用——成功的运行里助手随便提到这些词不算故障。
func ClassifyTransportText(text string) (Failure, bool) {
	if len(text) > maxTransportScan {
		text = text[len(text)-maxTransportScan:]
	}
	var (
		code string
		at   int
	)
	switch {
	case transportConnectRe.MatchString(text):
		m := transportConnectRe.FindStringSubmatchIndex(text)
		code, at = strings.ToLower(text[m[2]:m[3]]), m[0]
	case transportRetriableRe.MatchString(text):
		m := transportRetriableRe.FindStringSubmatchIndex(text)
		code, at = "unavailable", m[0]
		if m[2] >= 0 { // 第 1 个捕获组：方括号里的码（没写就是 -1）
			if c := strings.ToLower(text[m[2]:m[3]]); transportRetriableCodes[c] {
				code = c
			}
		}
	case transportCommRe.MatchString(text):
		code, at = "unavailable", transportCommRe.FindStringIndex(text)[0]
	default:
		return Failure{}, false
	}
	return Failure{Category: CatRetriable, Code: code, Message: lineAround(text, at)}, true
}

// transportContext 是匹配位置之前最多带多少字节的同行上下文：一行很长时，别让限长把真正的故障说明挤掉。
const transportContext = 60

// lineAround 取 text 里 at 位置所在的那一行（压成单行并限长）；匹配之前的内容最多保留 transportContext 字节。
func lineAround(text string, at int) string {
	start := strings.LastIndexByte(text[:at], '\n') + 1
	if at-start > transportContext {
		start = at - transportContext
		for start < at && !utf8.RuneStart(text[start]) {
			start++ // 别把多字节字符从中间切开
		}
	}
	end := len(text)
	if i := strings.IndexByte(text[at:], '\n'); i >= 0 {
		end = at + i
	}
	return oneLine(text[start:end])
}

// Classify 把任何失败变成 Failure：垫片侧的哨兵错误、桥的 Connect 错误、网络错误、取消。
func Classify(err error) Failure {
	if err == nil {
		return Failure{}
	}
	var ce *ConnectError
	var te *TransportError
	var me *ModelError
	var mce *MaxCheckError
	var re *RESTError
	switch {
	case errors.Is(err, context.Canceled):
		return Failure{Cancelled: true, Message: "已取消"}
	case errors.As(err, &me):
		return Failure{Category: CatNonRetriable, Code: "invalid_argument", Message: me.Msg}
	case errors.As(err, &mce):
		// 核对 Max 状态失败：分类跟随底层原因，说明里补上怎么跳过这项检查。
		f := Classify(mce.Err)
		f.Message = fmt.Sprintf("无法核对 Max 状态：%s（设 %s=off 可以跳过这项检查，Max 状态之后由 SDK 自己判断）", f.Message, EnvMaxCheck)
		return f
	case errors.As(err, &re):
		return classifyREST(re)
	case errors.Is(err, ErrBridgeMissing):
		return Failure{Category: CatActionRequired, Code: CodeBridgeMissing, Message: err.Error()}
	case errors.Is(err, ErrBridgeIncompat):
		return Failure{Category: CatNonRetriable, Code: CodeBridgeIncompat, Message: err.Error()}
	case errors.Is(err, ErrNoKey):
		return Failure{Category: CatActionRequired, Code: CodeKeyMissing, Message: err.Error()}
	case errors.Is(err, ErrKeyFile):
		return Failure{Category: CatActionRequired, Code: CodeKeyFileInvalid, Message: err.Error()}
	case errors.Is(err, ErrKeyTicketDenied):
		return Failure{Category: CatActionRequired, Code: CodeKeyTicketDenied, Message: err.Error()}
	case errors.Is(err, ErrKeyTicketUnavailable):
		return Failure{Category: CatRetriable, Code: "unavailable", Message: err.Error()}
	case errors.Is(err, ErrMemoryLimit):
		// 可重试（#400，用户 #20758）：被看门狗取消的运行，续跑是接着原对话、重新启动桥，内存回到正常值，一般续得上；
		// 以前归「不可重试」是按「原样重跑同一个任务」想的，对 Hub 的续跑口径不对。真的每次都超，Hub 的续跑次数与熔断上限会拦住。
		return Failure{Category: CatRetriable, Code: CodeMemoryLimit, Message: err.Error()}
	case errors.Is(err, ErrQueueTimeout):
		return Failure{Category: CatRetriable, Code: CodeQueueTimeout, Message: err.Error()}
	case errors.Is(err, ErrNoPreviousChats):
		// 不带类别与码：Hub 认的是裸的「No previous chats found.」一行（配合 --continue 才给出专门的处理建议，
		// internal/terminal/run_exit.go 的 hasNoPreviousChats），和 Cursor CLI 的行为一致。
		return Failure{Message: ErrNoPreviousChats.Error()}
	case errors.Is(err, ErrSessionNotFound):
		return Failure{Category: CatActionRequired, Code: "not_found", Message: err.Error()}
	case errors.Is(err, ErrBridgeExited):
		return Failure{Category: CatRetriable, Code: CodeBridgeCrashed, Message: err.Error()}
	case errors.Is(err, ErrBridgeStartTimeout):
		return Failure{Category: CatRetriable, Code: CodeBridgeStartTimeout, Message: err.Error()}
	case errors.Is(err, ErrStreamTruncated), errors.Is(err, ErrStreamIdle):
		return Failure{Category: CatRetriable, Code: "unavailable", Message: err.Error()}
	case errors.Is(err, ErrFrameTooLarge), errors.Is(err, ErrCompressedFrame), errors.Is(err, ErrBadContentType):
		return Failure{Category: CatNonRetriable, Code: CodeBridgeIncompat, Message: err.Error()}
	case errors.As(err, &ce):
		return classifyConnect(ce)
	case errors.As(err, &te):
		return Failure{Category: CatRetriable, Code: "unavailable", Message: te.Error()}
	}
	var ne net.Error
	if errors.As(err, &ne) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return Failure{Category: CatRetriable, Code: "unavailable", Message: err.Error()}
	}
	return Failure{Message: err.Error()}
}

// classifyConnect 先看桥附带的 SDK 详情，再看 Connect 码与文字。
func classifyConnect(ce *ConnectError) Failure {
	if ce.SDK != nil && ce.SDK.Code != "" {
		msg := firstNonEmpty(ce.SDK.Message, ce.Message)
		f := ClassifySDK(ce.SDK.Code, msg, ce.SDK.RetryAfter)
		if f.Category != "" || f.Cancelled {
			if ce.SDK.RequestID != "" {
				f.Message += "（request_id " + ce.SDK.RequestID + "）"
			}
			return f
		}
	}
	msg := firstNonEmpty(ce.Message, sdkMessage(ce.SDK))
	switch ce.Code {
	case "unauthenticated":
		return Failure{Category: CatActionRequired, Code: "unauthenticated", Message: firstNonEmpty(msg, "未通过认证")}
	case "permission_denied":
		return Failure{Category: CatActionRequired, Code: "permission_denied", Message: firstNonEmpty(msg, "没有权限")}
	case "invalid_argument", "not_found", "failed_precondition", "out_of_range", "already_exists", "unimplemented":
		return Failure{Category: CatNonRetriable, Code: ce.Code, Message: firstNonEmpty(msg, ce.Code)}
	case "resource_exhausted", "unavailable", "deadline_exceeded", "aborted":
		return Failure{Category: CatRetriable, Code: ce.Code, Message: firstNonEmpty(msg, ce.Code)}
	case "canceled", "cancelled":
		return Failure{Cancelled: true, Message: firstNonEmpty(msg, "已取消")}
	}
	f := ClassifySDK("", msg, 0) // internal / unknown：只有文字像瞬时网络故障才算可重试
	if f.Category == "" {
		f.Message = fmt.Sprintf("桥返回 %s：%s", firstNonEmpty(ce.Code, "unknown"), firstNonEmpty(msg, "没有说明"))
	}
	return f
}

// oneLine 把文本压成一行并限长（stderr 末行必须是单行，且别把整段回复灌进去）。
func oneLine(s string) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " ")), " ")
	return clip(s, 400)
}
