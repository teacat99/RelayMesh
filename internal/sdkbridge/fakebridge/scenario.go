// Package fakebridge 是官方 SDK 桥（cursor-sdk-bridge）的行为级替身，只给测试与 e2e 用；垫片本身不引用它。
//
// 它在回环上说 Connect 协议（JSON 编码，HTTP/1.1；服务端流用 application/connect+json 的信封），按「场景」（Scenario）演戏：
// 启动（ready 行、令牌文件）、握手、模型目录、CreateAgent / ResumeAgent / ListAgents、Send / ObserveRun 流、CancelRun、Shutdown。
// 每个 RPC 的请求体追加到请求日志（apiKey 与 MCP 的 env / headers 的值已抹掉），供测试断言「垫片到底发了什么」。
// 本地智能体的状态落在 --state-root 下（跨桥进程保留，像真桥一样），所以 --resume / --continue 能跨运行验证。
//
// 注意这是替身：协议细节来自官方文档与 proto（/ sdk.v1），真实桥的行为（工具名词汇、Max 参数的 id、usage 的口径……）
// 要等 P2 用真实账号核对，这里的数据都是编的。
package fakebridge

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// EarlyExit 让假桥在打出 ready 行之前就退出。
type EarlyExit struct {
	Code   int    `json:"code"`
	Stderr string `json:"stderr,omitempty"`
}

// ParamValue / Param / Model 是模型目录。
type ParamValue struct {
	Value       string `json:"value"`
	DisplayName string `json:"displayName,omitempty"`
}

// Param 是模型的一个参数定义。
type Param struct {
	ID          string       `json:"id"`
	DisplayName string       `json:"displayName,omitempty"`
	Values      []ParamValue `json:"values,omitempty"`
}

// VariantParam 是变体里的一个参数取值。
type VariantParam struct {
	ID    string `json:"id"`
	Value string `json:"value"`
}

// Variant 是模型的一个变体：官方桥的 ListModels 给 params / displayName / isDefault，不给 isMaxMode
// （Max 标记只有公开 REST 目录才有，所以假桥也不带）。
type Variant struct {
	DisplayName string         `json:"displayName,omitempty"`
	Params      []VariantParam `json:"params,omitempty"`
	IsDefault   bool           `json:"isDefault,omitempty"`
}

// Model 是模型目录里的一项。
type Model struct {
	ID          string    `json:"id"`
	DisplayName string    `json:"displayName,omitempty"`
	Parameters  []Param   `json:"parameters,omitempty"`
	Variants    []Variant `json:"variants,omitempty"`
}

// ErrSpec 描述一个要返回的 Connect 错误（带 SDK 详情）。
type ErrSpec struct {
	Code       string `json:"code"`                 // Connect 错误码，小写下划线
	Message    string `json:"message,omitempty"`    // Connect 的 message
	SDKCode    string `json:"sdkCode,omitempty"`    // SdkErrorCode 名字，如 RATE_LIMIT_EXCEEDED
	SDKMessage string `json:"sdkMessage,omitempty"` // 详情里的 message
	RequestID  string `json:"requestId,omitempty"`
	RetryAfter string `json:"retryAfter,omitempty"` // 如 "3s"
}

// ResultSpec 是一次运行的终局。
type ResultSpec struct {
	Status       string `json:"status,omitempty"` // FINISHED（默认）/ ERROR / CANCELLED / EXPIRED
	Text         string `json:"text,omitempty"`
	DurationMs   int64  `json:"durationMs,omitempty"`
	ErrorCode    string `json:"errorCode,omitempty"`
	ErrorMessage string `json:"errorMessage,omitempty"`
	RequestID    string `json:"requestId,omitempty"`
	InputTokens  int64  `json:"inputTokens,omitempty"`
	OutputTokens int64  `json:"outputTokens,omitempty"`
}

// Step 是运行脚本的一步（每步只填一个字段）。
type Step struct {
	// Emit 是一条流消息（RunStreamMessage，不含 offset）；字符串里的 {{agent}} / {{run}} 会被替换。
	Emit json.RawMessage `json:"emit,omitempty"`
	// EchoPrompt 发一条 assistant 消息，文字是收到的提示词原文（验证提示词没被改动）。
	EchoPrompt bool `json:"echoPrompt,omitempty"`
	// SleepMs 暂停。
	SleepMs int `json:"sleepMs,omitempty"`
	// Drop：Send 流在此处断开（不带结束帧）；运行继续，ObserveRun 仍能看到后面的事件。
	Drop bool `json:"drop,omitempty"`
	// ErrorEnd：Send 流以带错误的结束帧收尾；运行继续。
	ErrorEnd *ErrSpec `json:"errorEnd,omitempty"`
	// WaitCancel 阻塞到收到 CancelRun。
	WaitCancel bool `json:"waitCancel,omitempty"`
	// Result 写终局（result + done）并结束运行。没有写时脚本末尾自动补一个 FINISHED。
	Result *ResultSpec `json:"result,omitempty"`
	// Crash 以此退出码立即退出（模拟桥崩溃）。
	Crash int `json:"crash,omitempty"`
	// AllocMB 申请并触碰这么多 MB 内存（并一直持有）。
	AllocMB int `json:"allocMB,omitempty"`
	// Spawn 起一个子进程（留在桥的进程组里），pid 写进日志。
	Spawn []string `json:"spawn,omitempty"`
	// Hang 此后不再产出任何东西（也不理 CancelRun），直到进程被杀。
	Hang bool `json:"hang,omitempty"`
	// Raw 把这个字符串原样当作一帧发出（可以是坏 JSON 或非对象），用来测试对怪帧的容忍；它也进运行日志，重放时同样发出。
	Raw string `json:"raw,omitempty"`
}

// ScriptRule 按提示词选脚本：第一个 Match（子串）命中的规则；Match 为空匹配一切。
type ScriptRule struct {
	Match string `json:"match,omitempty"`
	Steps []Step `json:"steps"`
}

// Scenario 是假桥的全部行为设定。
type Scenario struct {
	BridgeVersion string   `json:"bridgeVersion,omitempty"` // 默认 1.0.0-fake
	Protocol      string   `json:"protocol,omitempty"`      // 默认 sdk.v1
	Capabilities  []string `json:"capabilities,omitempty"`  // 空 = 官方全套 12 项；["-"] = 声明为空

	// 启动阶段。
	ReadyDelayMs   int            `json:"readyDelayMs,omitempty"`
	NoReady        bool           `json:"noReady,omitempty"`
	EarlyExit      *EarlyExit     `json:"earlyExit,omitempty"`
	Ready          map[string]any `json:"ready,omitempty"`     // 覆盖 ready JSON 的字段；值为 null 表示删除该字段
	TokenMode      string         `json:"tokenMode,omitempty"` // missing / loose / group / empty / spaced / huge / inline / symlink
	IgnoreSigterm  bool           `json:"ignoreSigterm,omitempty"`
	IgnoreShutdown bool           `json:"ignoreShutdown,omitempty"`
	KeepaliveMs    int            `json:"keepaliveMs,omitempty"` // 流里每隔这么久发一个空信封
	// HoldAfterDone：终局与 done 帧发完之后不结束流，一直挂到客户端断开（客户端得自己认 done）。
	HoldAfterDone bool `json:"holdAfterDone,omitempty"`

	// 目录与账号。
	Models      []Model  `json:"models,omitempty"`
	ModelsError *ErrSpec `json:"modelsError,omitempty"`

	// 智能体。
	CreateError *ErrSpec `json:"createError,omitempty"`
	ResumeError *ErrSpec `json:"resumeError,omitempty"`
	SendError   *ErrSpec `json:"sendError,omitempty"` // Send 在开流之前就被拒绝（如智能体正忙）
	// CreateNoID：CreateAgent 成功却不返回 agentId（一个不合格的桥）。
	CreateNoID bool `json:"createNoID,omitempty"`
	// ListIgnoresCwd：ListAgents 不理会请求里的 cwd 筛选（垫片自己要再筛一遍）。
	ListIgnoresCwd bool `json:"listIgnoresCwd,omitempty"`
	// ListPageSize > 0：ListAgents 分页，每页这么多条；nextCursor 是下一页的起点。
	ListPageSize int `json:"listPageSize,omitempty"`
	// ListError：ListAgents 直接返回这个错误（#406：Key 无效、桥不支持等，agents 子命令要原样分类而不是当成空列表）。
	ListError *ErrSpec `json:"listError,omitempty"`
	// ObserveIgnoresAfterOffset：ObserveRun 不理会 afterOffset，永远从头重放（模拟不认这个参数的桥；
	// 垫片的翻译器还得靠偏移高水位把重放帧丢掉）。
	ObserveIgnoresAfterOffset bool `json:"observeIgnoresAfterOffset,omitempty"`

	// 运行脚本；没有匹配时用默认脚本（init + 一句回复 + 完成）。
	Scripts []ScriptRule `json:"scripts,omitempty"`
}

// DefaultModels 是 Scenario.Models 为空时的目录：一个带 Max 开关的模型与一个没有参数的模型。
func DefaultModels() []Model {
	return []Model{
		{ID: "composer-2", DisplayName: "Composer 2", Parameters: []Param{{
			ID: "max", DisplayName: "Max Mode",
			Values: []ParamValue{{Value: "true", DisplayName: "On"}, {Value: "false", DisplayName: "Off"}},
		}}},
		{ID: "plain-model", DisplayName: "Plain"},
	}
}

// DefaultCapabilities 是官方桥当前报告的 12 项能力。
func DefaultCapabilities() []string {
	return []string{"agent.create", "agent.resume", "agent.send", "run.observe", "run.wait", "run.cancel", "run.steer",
		"agent.management", "cursor.catalog", "artifacts.chunked", "agent.usage", "agent.summarize"}
}

// LoadScenario 读场景：spec 以 { 开头按内联 JSON 解析，否则当文件路径；空串返回零值场景。
func LoadScenario(spec string) (Scenario, error) {
	var sc Scenario
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return sc, nil
	}
	data := []byte(spec)
	if !strings.HasPrefix(spec, "{") {
		b, err := os.ReadFile(spec)
		if err != nil {
			return sc, fmt.Errorf("fakebridge: 读场景文件失败：%w", err)
		}
		data = b
	}
	if err := json.Unmarshal(data, &sc); err != nil {
		return sc, fmt.Errorf("fakebridge: 场景不是合法 JSON：%w", err)
	}
	return sc, nil
}

func (sc Scenario) bridgeVersion() string {
	if sc.BridgeVersion != "" {
		return sc.BridgeVersion
	}
	return "1.0.0-fake"
}

func (sc Scenario) protocol() string {
	if sc.Protocol != "" {
		return sc.Protocol
	}
	return "sdk.v1"
}

func (sc Scenario) capabilities() []string {
	switch {
	case len(sc.Capabilities) == 0:
		return DefaultCapabilities()
	case len(sc.Capabilities) == 1 && sc.Capabilities[0] == "-":
		return []string{}
	}
	return sc.Capabilities
}

func (sc Scenario) models() []Model {
	if len(sc.Models) == 0 {
		return DefaultModels()
	}
	return sc.Models
}

// scriptFor 选出提示词对应的脚本。
func (sc Scenario) scriptFor(prompt string) []Step {
	for _, r := range sc.Scripts {
		if r.Match == "" || strings.Contains(prompt, r.Match) {
			return r.Steps
		}
	}
	return []Step{
		{Emit: json.RawMessage(`{"sdkMessage":{"type":"system","message":{"subtype":"init","agent_id":"{{agent}}","run_id":"{{run}}"}}}`)},
		{EchoPrompt: true},
	}
}
