package store

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 非交互续聊预设的「引擎」（HeadlessRun.Engine，#384）：点「运行」时命令交给谁执行。
const (
	// HeadlessEngineCLI 是默认引擎：Cursor CLI（`agent -p …`）。旧存档没有 engine 字段，都是它；存盘时规整成空串，所以 CLI 预设的存档与命令一个字节都不变。
	HeadlessEngineCLI = "cli"
	// HeadlessEngineSDK 是 Cursor SDK 引擎：命令由垫片 relaymesh-sdk-agent 执行。垫片的命令行与 CLI 兼容，
	// 外加几个 SDK 专属开关（HeadlessSDK）。SDK 会话与 CLI 会话互不通用：编号不能跨引擎接着用。
	HeadlessEngineSDK = "sdk"
	// DefaultSDKBin 是 SDK 引擎没填可执行文件时用的位置：垫片的约定安装位置（`~` 由主机上的 shell 展开，headlessBinRe 本来就允许）。
	DefaultSDKBin = "~/.local/bin/relaymesh-sdk-agent"
)

// SDK 引擎开关的取值（与垫片的 --mode / --mcp 一一对应）。
const (
	// SDKModeAgent 是默认模式：正常干活。SDKModePlan 是规划模式：只出方案、不改文件（由桥按 AgentOptions.mode 执行）。
	SDKModeAgent = "agent"
	SDKModePlan  = "plan"
	// SDKMCPAll 是「没写」时的含义（旧预设与接口的老行为，不能变）：mcp.json 里的服务器全部转给 SDK；SDKMCPWorkflow 只转 RelayMesh 自己那一项；SDKMCPOff 一个都不转。
	// 网页新建预设时默认选 off 并把它明写进存档（#392）；设置层开着时这一项不起作用，MCP 由设置层决定。
	SDKMCPAll      = "all"
	SDKMCPWorkflow = "workflow"
	SDKMCPOff      = "off"
)

// SDK 引擎的 Cursor API Key 来源（HeadlessSDK.KeySource，#384 二期，用户确认项 Q347 选 a）。
const (
	// SDKKeyFromHost 是默认来源：Key 在主机上（垫片读 ~/.config/relaymesh-sdk-agent/api-key 或环境变量），Hub 完全不知道它。
	// 旧预设与旧接口没有这一项，都是它；存盘时规整成空串，所以这些预设的存档与命令一个字节都不变。
	SDKKeyFromHost = "host"
	// SDKKeyFromHub 是 Hub 保管的 Key：运行启动时 Hub 签发一张一次性票据放进命令，主机上的垫片拿票据来 Hub 取 Key、只放内存
	// （命令里没有 Key 本身；Key 由「环境与设置」里的「Hub 保管的 Key」设置，见 internal/terminal/sdk_key.go）。
	SDKKeyFromHub = "hub"
)

// SDK 引擎开关的取值范围。
const (
	// MaxSDKNameRunes 是智能体名的最长字数（与垫片 --name 同一个上限）。
	MaxSDKNameRunes = 80
	// MaxSDKModelParams 是模型参数最多几个：模型的可调参数通常只有两三个，再多多半是写错了。
	MaxSDKModelParams = 8
	// DefaultSDKRSSLimitMB 是桥进程组常驻内存上限的默认值（MB，#400）：放得宽——先保证运行，资源的优化等以后按实际占用的观测再定具体数值
	// （用户 #20749：一次运行到过 1728 MB，超了垫片原来的默认 1536 就被取消）。Hub 总是把生效值明写进命令（--rss-limit-mb），
	// 所以已经装在主机上的旧垫片（默认 1536）也按这个值走，不用重装。
	DefaultSDKRSSLimitMB = 4096
	// MinSDKRSSLimitMB 是预设里能设的最小上限（0 = 不限不在此列）：再小连桥自己启动都不够，设了只会让每次运行都被取消。
	MinSDKRSSLimitMB = 256
	// MaxSDKRSSLimitMB 是预设里能设的最大上限（1 TB）：已经没有主机能到，主要是挡住手滑多敲的几个 0。
	MaxSDKRSSLimitMB = 1 << 20
)

var (
	// sdkParamIDRe 与垫片的模型参数 id 同一个范围（internal/sdkbridge 的 paramIDRe）。
	sdkParamIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)
	// sdkParamValueRe 比垫片更严：模型参数的取值（high、1m、true、0.5 之类）只用字母、数字和 . _ : / + -，没有空白、引号与控制字符。
	sdkParamValueRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+-]{0,63}$`)
)

// HeadlessSDK 是「Cursor SDK」引擎（HeadlessRun.Engine = sdk）的专属开关；每个预设自己带一份（不同工作流要不同的模式 / 设置层）。
//
// 零值就是各开关的默认：模式 agent、MCP 全转、加载 Cursor 设置层（PROJECT + USER，含 hook / rules / skills）、不允许子 Agent、不选 Max 变体、
// 不带模型参数、智能体名由 Hub 按工作流派生。存盘时与默认相同的字段会被抹掉（见 normalize），存档里只有「改过的」。
// 命令里则总是把前四个开关与桥内存上限明写出来（headlessCmd.sdkArgs）：运行记录里一眼能看出这次到底开了什么，也不受主机上环境变量的影响。
type HeadlessSDK struct {
	// Mode 是智能体模式：agent（默认）或 plan。空 = agent。
	Mode string `json:"mode,omitempty"`
	// MCP 是转给 SDK 的 MCP 服务器范围：all / workflow（只转 RelayMesh 自己）/ off。空 = all（旧预设与接口的老行为；网页新建预设默认写 off，#392）。
	MCP string `json:"mcp,omitempty"`
	// Settings 表示是否加载 Cursor 设置层（含用户级 hook）：nil = 开（默认）；指向 false = 关。
	Settings *bool `json:"settings,omitempty"`
	// SubAgents 表示是否允许子 Agent（task 工具）：默认关。
	SubAgents bool `json:"sub_agents,omitempty"`
	// Max 表示选模型的 Max 变体：默认关。Max 只是模型变体的属性，不映射上下文档位。
	Max bool `json:"max,omitempty"`
	// ModelParams 是直接写进模型参数的 `id=value`（可重复）。
	ModelParams []string `json:"model_params,omitempty"`
	// Name 是智能体名（SDK 的会话列表里靠它认）；空 = 按工作流派生（SDKAgentName）。
	Name string `json:"name,omitempty"`
	// RSSLimitMB 是桥进程组的常驻内存上限（MB，#400）：超过就由垫片取消这次运行——垫片按「可重试」报，Hub 的续跑接着原对话。
	// nil = 默认（DefaultSDKRSSLimitMB）；指向 0 = 不限；其余收进 [MinSDKRSSLimitMB, MaxSDKRSSLimitMB]。只在 Linux 主机上生效（垫片只在那里采样）。
	RSSLimitMB *int `json:"rss_limit_mb,omitempty"`
	// KeySource 是 Cursor API Key 的来源：host（默认，空 = host）或 hub（Hub 保管，运行时凭一次性票据取）。
	// 只决定命令里带不带票据（headlessCmd.KeyTicket / KeyURL），不改变其他开关；设成 hub 的预设在 Hub 没保存 Key、没有 https 的对外地址时运行会被明确拒绝。
	KeySource string `json:"key_source,omitempty"`
}

// EffectiveMode 返回实际生效的模式：只有明确写 plan 才是 plan。
func (s HeadlessSDK) EffectiveMode() string {
	if s.Mode == SDKModePlan {
		return SDKModePlan
	}
	return SDKModeAgent
}

// EffectiveMCP 返回实际生效的 MCP 转发范围。
func (s HeadlessSDK) EffectiveMCP() string {
	switch s.MCP {
	case SDKMCPWorkflow, SDKMCPOff:
		return s.MCP
	}
	return SDKMCPAll
}

// EffectiveKeySource 返回实际生效的 Key 来源：只有明确写 hub 才是 hub，其余（含空与 host）都是主机上的 Key。
func (s HeadlessSDK) EffectiveKeySource() string {
	if s.KeySource == SDKKeyFromHub {
		return SDKKeyFromHub
	}
	return SDKKeyFromHost
}

// SettingsOn 返回是否加载 Cursor 设置层：没设就是开。
func (s HeadlessSDK) SettingsOn() bool { return s.Settings == nil || *s.Settings }

// EffectiveRSSLimitMB 返回实际生效的桥内存上限（MB）：没设就是默认；0 = 不限。
func (s HeadlessSDK) EffectiveRSSLimitMB() int {
	if s.RSSLimitMB == nil {
		return DefaultSDKRSSLimitMB
	}
	return *s.RSSLimitMB
}

// isZero 表示每个开关都是默认值（规整之后用来把整份配置收成 nil）。
func (s HeadlessSDK) isZero() bool {
	return s.Mode == "" && s.MCP == "" && s.Settings == nil && !s.SubAgents && !s.Max && len(s.ModelParams) == 0 && s.Name == "" && s.RSSLimitMB == nil && s.KeySource == ""
}

// normalize 规整各字段：枚举转小写；与默认相同的值抹掉（存档里只留改过的）；模型参数去空白、去空项。
func (s HeadlessSDK) normalize() HeadlessSDK {
	s.Mode = strings.ToLower(strings.TrimSpace(s.Mode))
	s.MCP = strings.ToLower(strings.TrimSpace(s.MCP))
	s.Name = strings.TrimSpace(s.Name)
	s.KeySource = strings.ToLower(strings.TrimSpace(s.KeySource))
	if s.KeySource == SDKKeyFromHost {
		s.KeySource = "" // 与默认相同的不留：旧预设与「明写 host」的预设存档一致
	}
	if s.Mode == SDKModeAgent {
		s.Mode = ""
	}
	if s.MCP == SDKMCPAll {
		s.MCP = ""
	}
	if s.Settings != nil {
		if *s.Settings {
			s.Settings = nil
		} else {
			off := false // 换成新的指针：不和调用方共用同一个变量
			s.Settings = &off
		}
	}
	var params []string
	for _, p := range s.ModelParams {
		if p = strings.TrimSpace(p); p != "" {
			params = append(params, p)
		}
	}
	s.ModelParams = params
	if s.RSSLimitMB != nil {
		if *s.RSSLimitMB == DefaultSDKRSSLimitMB {
			s.RSSLimitMB = nil // 与默认相同的不留：默认值以后调整时，没改过的预设跟着走
		} else {
			v := *s.RSSLimitMB // 换成新的指针：不和调用方共用同一个变量
			s.RSSLimitMB = &v
		}
	}
	return s
}

// Validate 检查一份（已规整的）SDK 开关；错误信息面向用户。命令拼出之前还会再调用一次（第二道关）。
func (s HeadlessSDK) Validate() error {
	switch s.Mode {
	case "", SDKModeAgent, SDKModePlan:
	default:
		return fmt.Errorf("%w：SDK 的模式只能是 %s 或 %s", ErrInvalidLauncher, SDKModeAgent, SDKModePlan)
	}
	switch s.MCP {
	case "", SDKMCPAll, SDKMCPWorkflow, SDKMCPOff:
	default:
		return fmt.Errorf("%w：SDK 的 MCP 转发范围只能是 %s、%s 或 %s", ErrInvalidLauncher, SDKMCPAll, SDKMCPWorkflow, SDKMCPOff)
	}
	switch s.KeySource {
	case "", SDKKeyFromHost, SDKKeyFromHub:
	default:
		return fmt.Errorf("%w：SDK 的 Key 来源只能是 %s（主机上的 Key，默认）或 %s（Hub 保管的 Key）", ErrInvalidLauncher, SDKKeyFromHost, SDKKeyFromHub)
	}
	if s.Name != "" {
		switch n := utf8.RuneCountInString(s.Name); {
		case n > MaxSDKNameRunes:
			return fmt.Errorf("%w：SDK 智能体名最长 %d 个字，现在是 %d 个字", ErrInvalidLauncher, MaxSDKNameRunes, n)
		case !utf8.ValidString(s.Name) || hasControlRune(s.Name):
			return fmt.Errorf("%w：SDK 智能体名里不能有控制字符或无法识别的字节", ErrInvalidLauncher)
		}
	}
	if s.RSSLimitMB != nil {
		if v := *s.RSSLimitMB; v < 0 || (v != 0 && (v < MinSDKRSSLimitMB || v > MaxSDKRSSLimitMB)) {
			return fmt.Errorf("%w：SDK 的桥内存上限要么填 0（不限），要么在 %d 到 %d MB 之间，现在是 %d", ErrInvalidLauncher, MinSDKRSSLimitMB, MaxSDKRSSLimitMB, v)
		}
	}
	if len(s.ModelParams) > MaxSDKModelParams {
		return fmt.Errorf("%w：SDK 的模型参数最多 %d 个", ErrInvalidLauncher, MaxSDKModelParams)
	}
	seen := make(map[string]bool, len(s.ModelParams))
	for _, p := range s.ModelParams {
		id, value, ok := strings.Cut(p, "=")
		if !ok || !sdkParamIDRe.MatchString(id) || !sdkParamValueRe.MatchString(value) {
			return fmt.Errorf("%w：SDK 的模型参数 %q 不合法：写成 id=值（id 与值只能含字母、数字和 . _ : / + -，值以字母或数字开头）", ErrInvalidLauncher, p)
		}
		key := strings.ToLower(id)
		if seen[key] {
			return fmt.Errorf("%w：SDK 的模型参数 %q 写了不止一次", ErrInvalidLauncher, id)
		}
		seen[key] = true
	}
	return nil
}

// SDKAgentName 是没填智能体名时，按工作流编号派生出的名字：在 SDK 的会话列表里一眼能看出是哪个工作流的。
// 没有工作流编号（预设只固定了对话编号）时返回空串——不带 --name，由 SDK 自己起名。
func SDKAgentName(workflowID string) string {
	id := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, workflowID)
	if id == "" {
		return ""
	}
	name := []rune("RelayMesh " + id)
	if len(name) > MaxSDKNameRunes {
		name = name[:MaxSDKNameRunes]
	}
	return string(name)
}

// IsSDK 表示这条运行配置用 Cursor SDK 引擎。
func (r HeadlessRun) IsSDK() bool { return r.Engine == HeadlessEngineSDK }

// EffectiveEngine 返回实际生效的引擎（HeadlessEngine*）：没设就是 CLI。
func (r HeadlessRun) EffectiveEngine() string {
	if r.IsSDK() {
		return HeadlessEngineSDK
	}
	return HeadlessEngineCLI
}

// EffectiveSDK 返回 SDK 引擎实际生效的开关：默认值全部补齐，智能体名没填就按工作流派生。返回的是副本，改它不会影响预设。
// 不是 SDK 引擎的预设也能调用，得到的是全默认的一份（调用方自己先看 IsSDK）。
func (r HeadlessRun) EffectiveSDK() HeadlessSDK {
	var s HeadlessSDK
	if r.SDK != nil {
		s = *r.SDK
	}
	s.Mode, s.MCP = s.EffectiveMode(), s.EffectiveMCP()
	on := s.SettingsOn()
	s.Settings = &on
	limit := s.EffectiveRSSLimitMB()
	s.RSSLimitMB = &limit
	s.ModelParams = append([]string(nil), s.ModelParams...)
	if s.Name == "" {
		s.Name = SDKAgentName(r.WorkflowID)
	}
	return s
}

// WantsResourceStats 报告这条预设的运行要不要记录资源占用（#407）：只有 CLI 引擎、且勾了「记录资源占用」。
// SDK 引擎的资源采样永远在垫片里做（预设里没有这个开关）；不认识的引擎也不算。
func (r HeadlessRun) WantsResourceStats() bool {
	return r.ResourceStats && (r.Engine == "" || r.Engine == HeadlessEngineCLI)
}

// normalizeEngine 规整引擎与 SDK 开关：CLI 引擎没有 SDK 开关，清掉，免得留着一份不起作用的配置；
// SDK 引擎的开关全是默认值时收成 nil，并清掉只属于 CLI 的「记录资源占用」；不认识的引擎原样留下，交给 validate 拒绝。
func (r HeadlessRun) normalizeEngine() HeadlessRun {
	r.Engine = strings.ToLower(strings.TrimSpace(r.Engine))
	switch r.Engine {
	case "", HeadlessEngineCLI:
		r.Engine, r.SDK = "", nil
	case HeadlessEngineSDK:
		r.ResourceStats = false
		if r.SDK != nil {
			s := r.SDK.normalize()
			if s.isZero() {
				r.SDK = nil
			} else {
				r.SDK = &s
			}
		}
	}
	return r
}

// validateEngine 检查引擎与 SDK 开关。
func (r HeadlessRun) validateEngine() error {
	switch r.Engine {
	case "", HeadlessEngineSDK:
	default:
		return fmt.Errorf("%w：引擎只能是 %s（Cursor CLI，默认）或 %s（Cursor SDK）", ErrInvalidLauncher, HeadlessEngineCLI, HeadlessEngineSDK)
	}
	// SDK 引擎的可执行文件是垫片的路径（Hub 还要用它探测垫片版本），不带环境变量前缀（#432）：要给垫片设变量，写进主机的 ~/.profile。
	if r.IsSDK() && HeadlessBinHasEnvPrefix(r.Bin) {
		return fmt.Errorf("%w：Cursor SDK 引擎的可执行文件只能是垫片的路径，不能带环境变量前缀；要给垫片设环境变量，请写进主机登录 shell 的启动文件（~/.profile）", ErrInvalidLauncher)
	}
	// 额外参数（#435）是给 CLI 的参数；SDK 引擎的命令行由 Hub 固定拼出（模式、MCP 范围等有自己的开关），明确拒绝，不默默丢掉。
	if r.IsSDK() && r.ExtraArgs != "" {
		return fmt.Errorf("%w：额外参数只用于 Cursor CLI 引擎；Cursor SDK 引擎的命令行由 Hub 固定拼出，请用 SDK 设置里的开关", ErrInvalidLauncher)
	}
	if r.SDK == nil {
		return nil
	}
	if !r.IsSDK() {
		return fmt.Errorf("%w：只有 SDK 引擎才有 SDK 设置", ErrInvalidLauncher)
	}
	return r.SDK.Validate()
}
