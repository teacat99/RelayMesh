package sdkbridge

import (
	"encoding/json"
	"strconv"
	"strings"
)

// 线上的 JSON 是 proto3 的规范 JSON：字段名 lowerCamelCase（解析端必须同时接受原始的 snake_case），
// 枚举是名字（也可能是数字），int64 / uint64 是字符串（也可能是数字）。这里的解析器对这三点都宽容，
// 并且忽略一切不认识的字段——`sdk.v1` 只增不改，新增字段随时可能出现。

// obj 是一个宽松的 JSON 对象视图：按多个候选键名取值（camelCase 与 snake_case 都认）。
type obj map[string]json.RawMessage

// parseObj 把一段 JSON 解成对象视图；不是对象（含 null）返回 false。
func parseObj(b []byte) (obj, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil || m == nil {
		return nil, false
	}
	return obj(m), true
}

// raw 按候选键名取第一个存在的原始值。
func (o obj) raw(keys ...string) (json.RawMessage, bool) {
	for _, k := range keys {
		if v, ok := o[k]; ok {
			return v, true
		}
	}
	return nil, false
}

// str 取字符串值；键不存在或不是 JSON 字符串返回空串。
func (o obj) str(keys ...string) string {
	v, ok := o.raw(keys...)
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) != nil {
		return ""
	}
	return s
}

// boolean 取布尔值；键不存在或不是 JSON 布尔都当 false（proto3 的 JSON 里默认值 false 的字段会整个省略，所以缺失就是 false）。
func (o obj) boolean(keys ...string) bool {
	v, ok := o.raw(keys...)
	if !ok {
		return false
	}
	var b bool
	if json.Unmarshal(v, &b) != nil {
		return false
	}
	return b
}

// num 取整数值：接受 JSON 数字与 proto3 的「int64 写成字符串」；其他返回 0。
func (o obj) num(keys ...string) int64 {
	v, ok := o.raw(keys...)
	if !ok {
		return 0
	}
	return flexInt(v)
}

// sub 取子对象；不存在或不是对象返回 nil。
func (o obj) sub(keys ...string) obj {
	v, ok := o.raw(keys...)
	if !ok {
		return nil
	}
	m, _ := parseObj(v)
	return m
}

// flexInt 解析 JSON 数字或带引号的整数；解析失败返回 0。
func flexInt(b []byte) int64 {
	s := strings.TrimSpace(string(b))
	s = strings.Trim(s, `"`)
	if s == "" || s == "null" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int64(f)
	}
	return 0
}

// RunStatus 是运行的生命周期状态：去掉 RUN_LIFECYCLE_STATUS_ 前缀的大写名。
type RunStatus string

const (
	StatusUnknown   RunStatus = ""
	StatusCreating  RunStatus = "CREATING"
	StatusRunning   RunStatus = "RUNNING"
	StatusFinished  RunStatus = "FINISHED"
	StatusError     RunStatus = "ERROR"
	StatusCancelled RunStatus = "CANCELLED"
	StatusExpired   RunStatus = "EXPIRED"
)

var runStatusByNumber = map[int64]RunStatus{
	1: StatusCreating, 2: StatusRunning, 3: StatusFinished, 4: StatusError, 5: StatusCancelled, 6: StatusExpired,
}

// parseRunStatus 认枚举名（带或不带前缀、任意大小写）与枚举数字；认不出返回 StatusUnknown。
func parseRunStatus(v json.RawMessage) RunStatus {
	if len(v) == 0 {
		return StatusUnknown
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		s = strings.ToUpper(strings.TrimSpace(s))
		s = strings.TrimPrefix(s, "RUN_LIFECYCLE_STATUS_")
		switch RunStatus(s) {
		case StatusCreating, StatusRunning, StatusFinished, StatusError, StatusCancelled, StatusExpired:
			return RunStatus(s)
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return runStatusByNumber[n]
		}
		return StatusUnknown
	}
	return runStatusByNumber[flexInt(v)]
}

// Terminal 表示这个状态之后运行不会再变。
func (s RunStatus) Terminal() bool {
	switch s {
	case StatusFinished, StatusError, StatusCancelled, StatusExpired:
		return true
	}
	return false
}

// TokenUsage 是一次运行（或累计）的 token 用量。
type TokenUsage struct {
	Input      int64 `json:"inputTokens"`
	Output     int64 `json:"outputTokens"`
	CacheRead  int64 `json:"cacheReadTokens"`
	CacheWrite int64 `json:"cacheWriteTokens"`
	Total      int64 `json:"totalTokens"`
	Reasoning  int64 `json:"reasoningTokens,omitempty"`
}

// IsZero 表示一个数都没有。
func (u TokenUsage) IsZero() bool { return u == TokenUsage{} }

// Add 累加。
func (u *TokenUsage) Add(o TokenUsage) {
	u.Input += o.Input
	u.Output += o.Output
	u.CacheRead += o.CacheRead
	u.CacheWrite += o.CacheWrite
	u.Total += o.Total
	u.Reasoning += o.Reasoning
}

func parseUsage(o obj) (TokenUsage, bool) {
	if o == nil {
		return TokenUsage{}, false
	}
	u := TokenUsage{
		Input:      o.num("inputTokens", "input_tokens"),
		Output:     o.num("outputTokens", "output_tokens"),
		CacheRead:  o.num("cacheReadTokens", "cache_read_tokens"),
		CacheWrite: o.num("cacheWriteTokens", "cache_write_tokens"),
		Total:      o.num("totalTokens", "total_tokens"),
		Reasoning:  o.num("reasoningTokens", "reasoning_tokens"),
	}
	return u, true
}

// RunResult 是运行终局的结果（`RunStreamResult.result`）。
type RunResult struct {
	RunID        string
	AgentID      string
	Status       RunStatus
	Text         string // 最终回复文本
	Model        string
	DurationMs   int64
	Usage        *TokenUsage
	ErrorCode    string
	ErrorMessage string
	RequestID    string
}

func parseRunResult(o obj) RunResult {
	r := RunResult{
		RunID:        o.str("runId", "run_id"),
		AgentID:      o.str("agentId", "agent_id"),
		Status:       parseRunStatusOf(o, "status"),
		Text:         o.str("result"),
		DurationMs:   o.num("durationMs", "duration_ms"),
		ErrorCode:    o.str("errorCode", "error_code"),
		ErrorMessage: o.str("errorMessage", "error_message"),
		RequestID:    o.str("requestId", "request_id"),
	}
	if m := o.sub("model"); m != nil {
		r.Model = m.str("id")
	}
	if u, ok := parseUsage(o.sub("usage")); ok {
		r.Usage = &u
	}
	return r
}

func parseRunStatusOf(o obj, key string) RunStatus {
	v, ok := o.raw(key)
	if !ok {
		return StatusUnknown
	}
	return parseRunStatus(v)
}

// StreamResult 是流里的终局信封（`RunStreamMessage.result`）。
type StreamResult struct {
	AgentID   string
	RunID     string
	Status    RunStatus
	ErrorCode string
	Result    RunResult
}

// StreamKind 是一个流消息的种类。
type StreamKind int

const (
	// KindEmpty 是保活：什么信封都没有（也没有偏移）。必须当没看见，不是错误也不是结束。
	KindEmpty StreamKind = iota
	// KindSDK 是高层的对话消息（sdk_message）。
	KindSDK
	// KindResult 是运行终局。
	KindResult
	// KindDone 是流结束标记。
	KindDone
	// KindOther 是我们没有请求的信封（interaction_update / step）或将来新增的信封：忽略。
	KindOther
)

// StreamMessage 是解开的一条流消息。
type StreamMessage struct {
	Kind    StreamKind
	SDKType string // Kind == KindSDK：sdk_message.type
	SDK     obj    // Kind == KindSDK：sdk_message.message
	Result  StreamResult
	RunID   string // done / result / sdk_message 里带的 run_id（有就填）
	AgentID string
	Offset  string
}

// ParseStreamMessage 解开一条 RunStreamMessage。JSON 本身坏掉才返回错误；认不出的信封返回 KindOther。
func ParseStreamMessage(raw []byte) (StreamMessage, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return StreamMessage{}, err
	}
	o := obj(top)
	m := StreamMessage{Offset: o.str("offset")}
	if v, ok := o.raw("sdkMessage", "sdk_message"); ok {
		inner, _ := parseObj(v)
		m.Kind = KindSDK
		m.SDKType = inner.str("type")
		m.SDK = inner.sub("message")
		m.RunID = m.SDK.str("runId", "run_id")
		m.AgentID = m.SDK.str("agentId", "agent_id")
		return m, nil
	}
	if v, ok := o.raw("result"); ok {
		inner, _ := parseObj(v)
		m.Kind = KindResult
		m.Result = StreamResult{
			AgentID:   inner.str("agentId", "agent_id"),
			RunID:     inner.str("runId", "run_id"),
			Status:    parseRunStatusOf(inner, "status"),
			ErrorCode: inner.str("errorCode", "error_code"),
		}
		if r := inner.sub("result"); r != nil {
			m.Result.Result = parseRunResult(r)
		}
		// 终局信封里的状态缺失时，用嵌套结果里的。
		if m.Result.Status == StatusUnknown {
			m.Result.Status = m.Result.Result.Status
		}
		m.RunID, m.AgentID = m.Result.RunID, m.Result.AgentID
		return m, nil
	}
	if v, ok := o.raw("done"); ok {
		inner, _ := parseObj(v)
		m.Kind = KindDone
		m.RunID = inner.str("runId", "run_id")
		m.AgentID = inner.str("agentId", "agent_id")
		return m, nil
	}
	for k := range o {
		if k != "offset" {
			m.Kind = KindOther
			return m, nil
		}
	}
	m.Kind = KindEmpty
	return m, nil
}
