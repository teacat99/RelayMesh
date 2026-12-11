package sdkbridge

import (
	"bytes"
	"encoding/json"
	"hash/fnv"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/procstats"
)

// 事件翻译：把 SDK 的流消息翻成与 `agent -p --output-format stream-json` 同形的行，Hub 的 streamParser 原样认得
// （internal/terminal/streamjson.go：system/init、thinking、assistant、tool_call 的 started/completed、result）。
//
// 载荷里只有 type / call_id / name / status 是稳定的（官方明说 tool_call 的 args / result 形状不稳定），所以：
//   - 翻译只依赖这几个字段，载荷一律当 unknown 防御性处理——限长（过长的换成一个说明对象）、脱敏（Redactor）；
//   - 认不出的消息类型、信封、字段全部忽略；缺了字段不报错。

// Line 是翻译出的一行 stream-json（不含换行）。
type Line []byte

const (
	defaultMaxText    = 32 << 10
	defaultMaxPayload = 8 << 10
	defaultThinkEvery = time.Second
	defaultFlushEvery = 250 * time.Millisecond
	defaultFlushBytes = 2 << 10
	truncatedNote     = "…[已截断]"
)

// knownToolKinds 是 SDK 里已知的小写工具名到 Cursor CLI 事件里「<种类>ToolCall」键的映射（只收没有歧义的几个）；
// 其余用通用的 {"function":{"name":…}} 写法。真实的工具名词汇要等 P2 抓到样本再校准（方案 R3）。
var knownToolKinds = map[string]string{
	"shell": "shellToolCall", "read": "readToolCall", "edit": "editToolCall", "write": "writeToolCall",
	"delete": "deleteToolCall", "grep": "grepToolCall", "glob": "globToolCall", "ls": "lsToolCall",
}

// TranslatorConfig 是翻译器的设置。
type TranslatorConfig struct {
	SessionID  string // SDK 智能体编号：写进每一行的 session_id，Hub 靠 init 里的它学到对话编号
	Model      string
	Cwd        string
	ThinkEvery time.Duration // 思考心跳的最短间隔；0 = 1 秒（思考增量一秒几十条，状态机只要知道「还在想」）
	Now        func() time.Time
	MaxText    int // 单段文本上限（字节）；0 = 32 KiB
	MaxPayload int // 单个工具参数 / 结果的 JSON 上限（字节）；0 = 8 KiB
	// FlushEvery / FlushBytes：真桥的助手文字是 token 级增量（一条 2~3 个字符，实测一分钟几千条），
	// 逐条输出一行既浪费又刷屏；攒到「满 FlushBytes 字节」或「从第一个增量起满 FlushEvery」就合成一行输出。
	// 遇到别的会出行的事件（工具调用等）与运行结束时也会先把攒着的交出去，先后顺序不变。0 = 默认（250 毫秒 / 2 KiB）。
	FlushEvery time.Duration
	FlushBytes int
	MaxTurn    int // 一个回合累计的文字上限（字节，终局缺文本时兜底用）；0 = 4 × MaxText
	Redact     *Redactor
}

// Translator 把一次运行的流消息翻成输出行。不是并发安全的，一个运行一个。
type Translator struct {
	cfg       TranslatorConfig
	inited    bool
	lastThink time.Time
	seen      map[string]struct{} // 已经翻译过的工具调用事件（重放去重用，键是 call id + 子类型）
	usage     *TokenUsage         // 最近一条 usage 消息
	lastStat  string              // 最近一条带文字的 status 消息（运行失败时文字在这里）
	ignored   int                 // 忽略掉的消息数（未知类型 / 未知信封 / 保活）

	// 流偏移的高水位：重放（从头 ObserveRun、或桥不认 afterOffset）时偏移不超过它的帧一律丢弃。
	// 去重必须按偏移而不是按内容：真桥的助手文字是 token 级增量，「 is」「 number」「\n」会重复无数次。
	hiOff    uint64
	haveOff  bool
	replayed int

	pend    strings.Builder // 还没输出的助手文字增量
	pendAt  time.Time       // pend 里第一个增量的到达时间
	turn    strings.Builder // 当前回合（到下一次工具调用开始为止）累计的助手文字：终局缺文本时兜底
	turnCut bool            // turn 已经到上限，后面的不再累计
}

// NewTranslator 造翻译器。
func NewTranslator(cfg TranslatorConfig) *Translator {
	if cfg.ThinkEvery <= 0 {
		cfg.ThinkEvery = defaultThinkEvery
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.MaxText <= 0 {
		cfg.MaxText = defaultMaxText
	}
	if cfg.MaxPayload <= 0 {
		cfg.MaxPayload = defaultMaxPayload
	}
	if cfg.FlushEvery <= 0 {
		cfg.FlushEvery = defaultFlushEvery
	}
	if cfg.FlushBytes <= 0 {
		cfg.FlushBytes = defaultFlushBytes
	}
	if cfg.MaxTurn <= 0 {
		cfg.MaxTurn = 4 * cfg.MaxText
	}
	return &Translator{cfg: cfg, seen: make(map[string]struct{})}
}

// Ignored 返回被忽略的消息数（排查用）。
func (t *Translator) Ignored() int { return t.ignored }

// FailureText 返回最近一条带文字的 status 消息：运行失败时，人话的原因在这里（终局的 error_code 可能为空）。
func (t *Translator) FailureText() string { return t.lastStat }

// Usage 返回最近一条 usage 消息里的用量；没有返回 nil。
func (t *Translator) Usage() *TokenUsage { return t.usage }

// LastText 返回当前回合（最近一次工具调用开始之后）累计的助手文字；终局缺文本（被取消、失败）时拿它兜底。
func (t *Translator) LastText() string {
	s := t.turn.String()
	if t.turnCut {
		s += truncatedNote
	}
	return s
}

// Replayed 先于 Message 对每一帧（任何种类）调用：数字偏移不超过已处理的最大偏移就是重放帧，返回 true，调用方丢弃它；
// 否则把偏移记为新的高水位并返回 false。偏移为空或不是数字的帧不参与去重（宁可重复，不可丢）。
func (t *Translator) Replayed(m StreamMessage) bool {
	off, ok := parseOffset(m.Offset)
	if !ok {
		return false
	}
	if t.haveOff && off <= t.hiOff {
		t.replayed++
		return true
	}
	t.hiOff, t.haveOff = off, true
	return false
}

// LastOffset 返回已处理的最大数字偏移（十进制字符串）；还没有返回 ""。ObserveRun 续追时带它作 afterOffset。
func (t *Translator) LastOffset() string {
	if !t.haveOff {
		return ""
	}
	return strconv.FormatUint(t.hiOff, 10)
}

// Replays 返回因偏移不超过高水位而丢掉的重放帧数（排查用）。
func (t *Translator) Replays() int { return t.replayed }

func parseOffset(s string) (uint64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

// Flush 把攒着的助手文字合成一行交出去（没有就返回 nil）。运行结束、写 result 行之前必须调用。
func (t *Translator) Flush() []Line { return t.flush() }

// FlushStale 只在攒着的文字已经等满 FlushEvery 时交出去：流暂时没有新帧（模型停顿、工具在跑）时，
// 由运行器的定时器调用，保证攒着的尾巴不会一直压着不出现。
func (t *Translator) FlushStale() []Line {
	if t.pend.Len() == 0 || t.cfg.Now().Sub(t.pendAt) < t.cfg.FlushEvery {
		return nil
	}
	return t.flush()
}

func (t *Translator) flush() []Line {
	if t.pend.Len() == 0 {
		return nil
	}
	text := t.pend.String()
	t.pend.Reset()
	if strings.TrimSpace(text) == "" {
		return nil // 只有空白的一段（比如工具调用前的换行）不值得一行
	}
	return []Line{t.line(lineAssistant{
		Type:      "assistant",
		Message:   assistantMessage{Role: "assistant", Content: []textBlock{{Type: "text", Text: t.limitText(text)}}},
		SessionID: t.cfg.SessionID,
	})}
}

// addTurn 把增量累计进当前回合（有上限，不切断 UTF-8 字符）。
func (t *Translator) addTurn(text string) {
	if t.turnCut {
		return
	}
	if room := t.cfg.MaxTurn - t.turn.Len(); len(text) > room {
		cut := room
		for cut > 0 && cut < len(text) && !utf8.RuneStart(text[cut]) {
			cut--
		}
		t.turn.WriteString(text[:cut])
		t.turnCut = true
		return
	}
	t.turn.WriteString(text)
}

// ---------- 输出行的形状（字段顺序固定，golden 才稳定） ----------

type lineInit struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
	Model     string `json:"model,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
}

type lineThinking struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
}

type textBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type assistantMessage struct {
	Role    string      `json:"role"`
	Content []textBlock `json:"content"`
}

type lineAssistant struct {
	Type      string           `json:"type"`
	Message   assistantMessage `json:"message"`
	SessionID string           `json:"session_id"`
}

type lineTool struct {
	Type      string         `json:"type"`
	Subtype   string         `json:"subtype"`
	CallID    string         `json:"call_id"`
	ToolCall  map[string]any `json:"tool_call"`
	SessionID string         `json:"session_id"`
}

type resultError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

type lineResult struct {
	Type       string       `json:"type"`
	Subtype    string       `json:"subtype"`
	IsError    bool         `json:"is_error"`
	DurationMs int64        `json:"duration_ms"`
	Result     string       `json:"result"`
	SessionID  string       `json:"session_id"`
	RequestID  string       `json:"request_id,omitempty"`
	Usage      *TokenUsage  `json:"usage,omitempty"`
	Error      *resultError `json:"error,omitempty"`
	PeakMB     int64        `json:"peak_mb,omitempty"` // 桥进程组的内存峰值；只有开了资源统计（RunConfig.StatsEvery > 0）且本平台能采样时才有
}

func marshalLine(v any) Line {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil
	}
	return Line(bytes.TrimRight(buf.Bytes(), "\n"))
}

// line 序列化一行并抹掉已登记的机密：所有输出行（含模型回复、工具参数与结果里意外带出的 Key）都从这一个口子出去。
// 机密的写法里包含 JSON 转义后的形式，抹掉后行仍是合法 JSON。
func (t *Translator) line(v any) Line {
	return Line(t.cfg.Redact.Bytes(marshalLine(v)))
}

// ---------- 翻译 ----------

// Init 返回运行开始的 system/init 行，只会返回一次（再调返回 nil）。Hub 靠它里面的 session_id 学到对话编号。
func (t *Translator) Init() []Line {
	if t.inited {
		return nil
	}
	t.inited = true
	return []Line{t.line(lineInit{Type: "system", Subtype: "init", SessionID: t.cfg.SessionID, Model: t.cfg.Model, Cwd: t.cfg.Cwd})}
}

// Message 翻译一条流消息。只处理 sdk_message；终局信封、保活、未知信封都不产出行（终局由 ResultLine 单独写）。
// 调用方应先用 Replayed 丢掉重放帧。助手文字增量会被合并（见 TranslatorConfig.FlushEvery）：一次调用可能返回 0 行、1 行或 2 行
// （攒着的文字 + 这条事件自己的行，文字在前）。
func (t *Translator) Message(m StreamMessage) []Line {
	if m.Kind != KindSDK {
		t.ignored++
		return nil
	}
	if m.SDKType == "assistant" {
		return t.assistant(m)
	}
	lines := t.other(m)
	if len(lines) == 0 {
		return nil
	}
	return append(t.flush(), lines...) // 这条事件要出行：先把攒着的文字交出去，先后顺序不变
}

func (t *Translator) other(m StreamMessage) []Line {
	switch m.SDKType {
	case "system":
		return nil // 我们自己在 Init 里写过一次，SDK 的 init 不再重复
	case "thinking":
		now := t.cfg.Now()
		if !t.lastThink.IsZero() && now.Sub(t.lastThink) < t.cfg.ThinkEvery {
			return nil
		}
		t.lastThink = now
		return []Line{t.line(lineThinking{Type: "thinking", Subtype: "delta", SessionID: t.cfg.SessionID})}
	case "tool_call":
		return t.toolCall(m)
	case "status":
		if msg := m.SDK.str("message"); strings.TrimSpace(msg) != "" {
			t.lastStat = msg
		}
		return nil
	case "usage":
		u, ok := parseUsage(m.SDK.sub("usage"))
		if !ok || u.IsZero() {
			u, ok = parseUsage(m.SDK) // 平铺写法：数字直接在消息里
		}
		if ok && !u.IsZero() {
			t.usage = &u
		}
		return nil
	case "user", "task", "request":
		return nil // 已知的类型：对状态没有意义
	}
	t.ignored++ // 未知类型：忽略（sdk.v1 只增不改，新类型随时会出现）
	return nil
}

// assistant 只收文字块；tool_use 块由 tool_call 事件体现。一条消息就是一个增量（可能只有一个空格或换行，不能丢）：
// 累计进当前回合，攒进待输出缓冲，满字节数或满时间才合成一行输出；不满就先攒着（后面的事件、或运行结束时的 Flush 会交出去）。
// 注意不能按内容去重：增量会重复无数次，重放要靠 Replayed 按偏移丢。
func (t *Translator) assistant(m StreamMessage) []Line {
	msg := m.SDK.sub("message")
	if msg == nil {
		msg = m.SDK
	}
	text := assistantText(msg)
	if text == "" {
		return nil
	}
	t.addTurn(text)
	now := t.cfg.Now()
	if t.pend.Len() == 0 {
		t.pendAt = now
	}
	t.pend.WriteString(text)
	if t.pend.Len() >= t.cfg.FlushBytes || now.Sub(t.pendAt) >= t.cfg.FlushEvery {
		return t.flush()
	}
	return nil
}

// assistantText 取一条助手消息里的文字：content 是块数组（取 type=text 的块，连起来），或者就是一个字符串。
func assistantText(msg obj) string {
	v, ok := msg.raw("content")
	if !ok {
		return msg.str("text")
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	var blocks []json.RawMessage
	if json.Unmarshal(v, &blocks) != nil {
		return ""
	}
	var sb strings.Builder
	for _, b := range blocks {
		bo, ok := parseObj(b)
		if !ok {
			continue
		}
		if bt := bo.str("type"); bt == "text" || bt == "" {
			sb.WriteString(bo.str("text"))
		}
	}
	return sb.String()
}

// toolCall 把 tool_call 消息翻成 started / completed 事件。状态 running → started；completed / error → completed
// （出错时结果对象里带 error 键，Hub 的 toolFailed 据此判失败）；认不出的状态忽略。
func (t *Translator) toolCall(m StreamMessage) []Line {
	callID := m.SDK.str("callId", "call_id", "id")
	name := m.SDK.str("name", "tool", "tool_name")
	status := strings.ToLower(m.SDK.str("status"))
	var subtype string
	switch status {
	case "running", "started", "in_progress", "pending":
		subtype = "started"
	case "completed", "complete", "success", "succeeded", "error", "failed", "failure":
		subtype = "completed"
	default:
		t.ignored++
		return nil
	}
	if !t.firstTime("tool:"+callID+":"+subtype) && callID != "" {
		return nil
	}
	if subtype == "started" {
		t.turn.Reset() // 工具调用开始：上一段助手文字到此为止，下一段是新回合
		t.turnCut = false
	}
	body := map[string]any{}
	if args, ok := m.SDK.raw("args", "arguments", "input"); ok {
		body["args"] = t.limitPayload(args)
	}
	if subtype == "completed" {
		body["result"] = t.toolResult(m.SDK, status)
	}
	kind, known := knownToolKinds[strings.ToLower(strings.TrimSpace(name))]
	call := map[string]any{}
	if known {
		call[kind] = body
	} else {
		if strings.TrimSpace(name) == "" {
			name = "tool"
		}
		body["name"] = name
		call["function"] = body
	}
	lines := []Line{t.line(lineTool{Type: "tool_call", Subtype: subtype, CallID: callID, ToolCall: call, SessionID: t.cfg.SessionID})}
	if isPlanTool(name) {
		lines = append(lines, t.planLines(callID, m.SDK)...)
	}
	return lines
}

// isPlanTool 判断是不是「出方案」的工具（createPlan；比较时忽略大小写与下划线）。
func isPlanTool(name string) bool {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "_", "") == "createplan"
}

// planText 取 createPlan 调用里的方案正文：参数（args / arguments / input）是对象，里面的 plan 是字符串；
// 参数也可能是「JSON 对象的字符串」写法，一并认。取不到返回空串。
func planText(sdk obj) string {
	raw, ok := sdk.raw("args", "arguments", "input")
	if !ok {
		return ""
	}
	if o, ok := parseObj(raw); ok {
		return strings.TrimSpace(o.str("plan"))
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if o, ok := parseObj(json.RawMessage(s)); ok {
			return strings.TrimSpace(o.str("plan"))
		}
	}
	return ""
}

// planLines 把 createPlan 里的方案正文翻成一条助手文字行，紧跟在工具调用行后面。
// 计划模式的产出是方案，而方案只在这个工具调用的参数里，Hub 能看到的回复（result）只有模型说的第一句话；
// 翻成助手文字，Hub 与聊天记录都不用改（#384 二期，真桥核对）。同一次调用的 started / completed 里重复出现的只出一次，
// 方案文字也计入当前回合（运行被取消时终局拿它兜底）；过长按单段文本上限截断，机密照常在 line 里抹掉。
func (t *Translator) planLines(callID string, sdk obj) []Line {
	plan := planText(sdk)
	if plan == "" {
		return nil
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(plan))
	if !t.firstTime("plan:" + callID + ":" + strconv.FormatUint(h.Sum64(), 16)) {
		return nil
	}
	t.addTurn(plan)
	return []Line{t.line(lineAssistant{
		Type:      "assistant",
		Message:   assistantMessage{Role: "assistant", Content: []textBlock{{Type: "text", Text: t.limitText(plan)}}},
		SessionID: t.cfg.SessionID,
	})}
}

// toolResult 构造结果对象：成功是 {"success":<载荷>}，失败是 {"error":{"message":…}}（键名与 Hub 的 toolFailed 约定一致）。
func (t *Translator) toolResult(sdk obj, status string) map[string]any {
	failed := status == "error" || status == "failed" || status == "failure"
	res, hasRes := sdk.raw("result", "output")
	if failed {
		msg := sdk.str("error", "message")
		if msg == "" && hasRes {
			var s string
			if json.Unmarshal(res, &s) == nil {
				msg = s
			} else if o, ok := parseObj(res); ok {
				msg = firstNonEmpty(o.str("message"), o.str("error"))
			}
		}
		return map[string]any{"error": map[string]any{"message": t.limitText(firstNonEmpty(msg, "工具调用失败"))}}
	}
	if !hasRes {
		return map[string]any{"success": map[string]any{}}
	}
	return map[string]any{"success": t.limitPayload(res)}
}

// limitPayload 把任意 JSON 载荷限长：合法且不超限原样保留（脱敏在输出层做），否则换成一个说明对象。
func (t *Translator) limitPayload(raw json.RawMessage) any {
	if len(raw) > t.cfg.MaxPayload || !json.Valid(raw) {
		return map[string]any{"truncated": true, "bytes": len(raw)}
	}
	return json.RawMessage(raw)
}

// limitText 把文本裁到上限（不切断 UTF-8 字符）。
func (t *Translator) limitText(s string) string {
	if len(s) <= t.cfg.MaxText {
		return s
	}
	cut := t.cfg.MaxText
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + truncatedNote
}

// firstTime 登记一个事件键；第一次见返回 true，重复（重放）返回 false。
func (t *Translator) firstTime(key string) bool {
	if _, dup := t.seen[key]; dup {
		return false
	}
	t.seen[key] = struct{}{}
	return true
}

// Outcome 是一次运行的终局，用来写最后的 result 行。
type Outcome struct {
	Status    RunStatus
	Result    RunResult
	Cancelled bool    // 被取消（我们取消的，或终局状态是 CANCELLED）
	Failure   Failure // 失败时的分类（用来写 error 对象）
	ErrorCode string  // SDK 给的错误码（可为空）
	PeakKB    int64   // 桥进程组的内存峰值（KB）；0 = 没有数据，result 行不带 peak_mb
}

// StatsLine 写一行资源行（system/rm_stats，#384 §3.3）。内存按 MB 取整（不足 1 MB 也记 1），CPU 保留一位小数。
// 行的格式在共用包里（procstats.Line，会话守护进程在 CLI 运行里写同样的行，#407）；这里照例过一遍脱敏口子。
func (t *Translator) StatsLine(s StatsSample) Line {
	return Line(t.cfg.Redact.Bytes(procstats.Line(s, t.cfg.SessionID)))
}

// ResultLine 写最后的 result 行：成功 subtype=success；其余 is_error=true，subtype 为 error / cancelled。
func (t *Translator) ResultLine(o Outcome) Line {
	text := o.Result.Text
	if strings.TrimSpace(text) == "" {
		text = t.LastText()
	}
	l := lineResult{
		Type:       "result",
		Subtype:    "success",
		DurationMs: o.Result.DurationMs,
		Result:     t.limitText(text),
		SessionID:  t.cfg.SessionID,
		RequestID:  o.Result.RequestID,
	}
	switch {
	case o.Cancelled || o.Status == StatusCancelled:
		l.Subtype, l.IsError = "cancelled", true
	case o.Status != StatusFinished:
		l.Subtype, l.IsError = "error", true
	}
	if l.IsError {
		code := firstNonEmpty(o.ErrorCode, o.Result.ErrorCode)
		l.Error = &resultError{Code: code, Message: oneLine(firstNonEmpty(o.Failure.Message, o.Result.ErrorMessage, t.lastStat))}
	}
	usage := o.Result.Usage
	if usage == nil {
		usage = t.usage
	}
	if usage != nil && !usage.IsZero() {
		l.Usage = usage
	}
	l.PeakMB = kbToMB(o.PeakKB)
	return t.line(l)
}
