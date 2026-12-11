package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
)

// 命令行契约（方案 §13.2）。Hub 拼出来的命令固定是
//
//	<bin> -p [--continue | --resume <id>] --approve-mcps --trust [--model '<m>'] [--force] --workspace '<dir>' --output-format stream-json '<prompt>'
//
// 而 <bin> 只能是一个路径、不能带参数，所以垫片自己的设置（Max 开关、模型参数、桥的位置、上限）走环境变量；
// 手工 / 调试时同样可以用命令行。不认识的参数一律退出码 2，不悄悄忽略。

const (
	// 并发默认不设上限（用户 #20291：至少支持 8 路，不设硬上限，出问题再反馈）；RELAYMESH_SDK_MAX_RUNS=N 是用户自己设的软上限，
	// 超出的排队。每个运行仍有自己的内存看门狗（defaultRSSLimitMB）与 oom_score_adj，一个运行出问题只取消它自己。
	defaultMaxRuns = 0
	// defaultRSSLimitMB 是单个运行的桥内存上限默认值（#400，用户 #20749：先保证运行、资源的优化按后续实际占用观测再定）。
	// 与 Hub 预设里的默认（store.DefaultSDKRSSLimitMB）一致；Hub 发起的运行总是明写 --rss-limit-mb，不依赖这个默认。
	defaultRSSLimitMB = 4096
	defaultOOMAdj     = 800
	// 资源行（system/rm_stats）的采样间隔：变化够大才写，所以每个运行的行数很少；库的零值是不统计。
	defaultStatsEvery = 5 * time.Second
)

type command int

const (
	cmdRun command = iota
	cmdModels
	cmdAgents // #406：列出工作目录里的本地 SDK 会话（agents_cmd.go）
	cmdVersion
	cmdHelp
)

// options 是命令行加环境解析出来的结果。
type options struct {
	cmd       command
	prompt    string
	workspace string
	model     string
	max       sdkbridge.MaxMode
	params    []sdkbridge.ModelParam
	resume    string
	cont      bool
	keyFile   string
	keyTicket string // Hub 保管 Key 时的一次性票据与 Hub 地址（见 keyticket.go）；给了票据就只用票据
	keyURL    string
	bridgeBin string
	bridgeSHA string
	stateDir  string
	maxRuns   int
	rssMB     int
	passEnv   []string
	keyInEnv  bool

	maxCheck   sdkbridge.MaxCheck
	backendURL string

	// 一期（#384）的运行选项。命令行层的默认值：MCP 全转、设置层 on（项目层 + 用户层）、子 Agent off、模式 agent、不命名。
	// 注意 mcp 只在设置层 off 时生效：设置层 on 时 SDK 自己读 mcp.json，垫片不再转发，--mcp 被忽略（见 sdkbridge 的 run）。
	mcp            sdkbridge.MCPMode
	settingsOn     bool
	settingSources []string // 设置层打开时读哪些来源（环境变量 RELAYMESH_SDK_SETTING_SOURCES；没有开关参数）
	subAgents      bool
	mode           sdkbridge.AgentMode
	name           string

	// agents 子命令（#406）专用：--json 输出与 bridge 子命令同一套事件行；--limit 是最多列几个（空 = 默认）。
	json     bool
	limit    int
	limitSet bool
}

// argError 是用法错误（退出码 2）。
type argError struct{ msg string }

func (e *argError) Error() string { return e.msg }

func argErrorf(format string, args ...any) error { return &argError{msg: fmt.Sprintf(format, args...)} }

// flagKind 描述一个参数：是否带值。
type flagKind int

const (
	kindBool  flagKind = iota // 不带值
	kindValue                 // 带一个值（--x v 或 --x=v）
)

// knownFlags 是全部认识的参数（长短写法）。
var knownFlags = map[string]flagKind{
	"-p": kindBool, "--print": kindBool,
	"--approve-mcps": kindBool, "--trust": kindBool,
	"--force": kindBool, "-f": kindBool,
	"--continue": kindBool,
	"--help":     kindBool, "-h": kindBool,
	"--version": kindBool,
	"--json":    kindBool, // 只给 agents 子命令用（parseArgs 里校验）

	"--model": kindValue, "-m": kindValue,
	"--workspace":     kindValue,
	"--output-format": kindValue,
	"--resume":        kindValue,
	"--max":           kindValue,
	"--model-param":   kindValue,
	"--bridge-bin":    kindValue,
	"--key-file":      kindValue,
	"--key-ticket":    kindValue,
	"--key-url":       kindValue,
	"--state-dir":     kindValue,
	"--max-runs":      kindValue,
	"--rss-limit-mb":  kindValue,
	"--mcp":           kindValue,
	"--settings":      kindValue,
	"--sub-agents":    kindValue,
	"--mode":          kindValue,
	"--name":          kindValue,
	"--limit":         kindValue, // 只给 agents 子命令用（parseArgs 里校验）
}

// looksLikeFlag：像参数的词（以 - 开头、不是单独的 -、里面没有空白）。带空白的「-xxx yyy」只可能是提示词。
func looksLikeFlag(a string) bool {
	return len(a) > 1 && a[0] == '-' && !strings.ContainsAny(a, " \t\r\n")
}

func boolEnv(name, val string, def bool) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "":
		return def, nil
	case "1", "true", "on", "yes":
		return true, nil
	case "0", "false", "off", "no":
		return false, nil
	}
	return false, argErrorf("%s 的值 %q 不认识：写 on / off", name, val)
}

func intValue(name, val string, min int) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(val))
	if err != nil || n < min {
		return 0, argErrorf("%s 的值 %q 不是 >= %d 的整数", name, val, min)
	}
	return n, nil
}

// applyEnv 读环境变量里的默认值（命令行再覆盖它们）。
func (o *options) applyEnv(getenv func(string) string) error {
	o.model = strings.TrimSpace(getenv("RELAYMESH_SDK_MODEL"))
	if v := getenv("RELAYMESH_SDK_MAX"); strings.TrimSpace(v) != "" {
		m, err := sdkbridge.ParseMaxMode(v)
		if err != nil {
			return argErrorf("RELAYMESH_SDK_MAX：%v", err)
		}
		o.max = m
	}
	if v := getenv("RELAYMESH_SDK_MODEL_PARAMS"); strings.TrimSpace(v) != "" {
		ps, err := sdkbridge.ParseModelParams(v)
		if err != nil {
			return argErrorf("RELAYMESH_SDK_MODEL_PARAMS：%v", err)
		}
		o.params = ps
	}
	o.bridgeBin = strings.TrimSpace(getenv("RELAYMESH_SDK_BRIDGE_BIN"))
	o.bridgeSHA = strings.TrimSpace(getenv("RELAYMESH_SDK_BRIDGE_SHA256"))
	o.keyFile = strings.TrimSpace(getenv("RELAYMESH_SDK_KEY_FILE"))
	o.keyTicket = strings.TrimSpace(getenv(envKeyTicket))
	o.keyURL = strings.TrimSpace(getenv(envKeyURL))
	o.stateDir = strings.TrimSpace(getenv("RELAYMESH_SDK_STATE_DIR"))
	o.maxRuns, o.rssMB = defaultMaxRuns, defaultRSSLimitMB
	if v := getenv("RELAYMESH_SDK_MAX_RUNS"); strings.TrimSpace(v) != "" {
		n, err := intValue("RELAYMESH_SDK_MAX_RUNS", v, 0)
		if err != nil {
			return err
		}
		o.maxRuns = n
	}
	if v := getenv("RELAYMESH_SDK_RSS_LIMIT_MB"); strings.TrimSpace(v) != "" {
		n, err := intValue("RELAYMESH_SDK_RSS_LIMIT_MB", v, 0)
		if err != nil {
			return err
		}
		o.rssMB = n
	}
	o.passEnv = sdkbridge.ParsePassEnv(getenv("RELAYMESH_SDK_PASS_ENV"))
	// Key 默认只经请求参数（options.apiKey）交给桥：模型执行的 shell 命令继承桥的环境，放进环境里它们（以及被提示注入的模型）
	// 一条 env 就能读到。P2 在真桥上验证过不放进环境照常能跑（列模型、新建、续接、取消都通）；要旧写法设 RELAYMESH_SDK_KEY_IN_ENV=on。
	keyInEnv, err := boolEnv("RELAYMESH_SDK_KEY_IN_ENV", getenv("RELAYMESH_SDK_KEY_IN_ENV"), false)
	if err != nil {
		return err
	}
	o.keyInEnv = keyInEnv
	// Max 状态默认在发请求之前用公开目录核对（官方桥的目录不带 Max 标记，见 internal/sdkbridge/catalog_rest.go）；
	// RELAYMESH_SDK_MAX_CHECK=off 跳过，RELAYMESH_SDK_BACKEND_URL 换目录地址（Key 会发给它，所以只认 https）。
	mc, err := sdkbridge.ParseMaxCheck(getenv(sdkbridge.EnvMaxCheck))
	if err != nil {
		return argErrorf("%v", err)
	}
	o.maxCheck = mc
	o.backendURL = strings.TrimSpace(getenv(sdkbridge.EnvBackendURL))
	if o.backendURL == "" {
		o.backendURL = sdkbridge.DefaultBackendURL
	}
	return o.applyRunOptionsEnv(getenv)
}

// applyRunOptionsEnv 读一期（#384）运行选项的环境变量；没设的取命令行层的默认值（MCP 全转、设置层 on、子 Agent off、模式 agent）。
func (o *options) applyRunOptionsEnv(getenv func(string) string) error {
	var err error
	if o.mcp, err = sdkbridge.ParseMCPMode(getenv("RELAYMESH_SDK_MCP")); err != nil {
		return argErrorf("RELAYMESH_SDK_MCP：%v", err)
	}
	if o.settingsOn, err = boolEnv("RELAYMESH_SDK_SETTINGS", getenv("RELAYMESH_SDK_SETTINGS"), true); err != nil {
		return err
	}
	if o.settingSources, err = sdkbridge.ParseSettingSources(getenv("RELAYMESH_SDK_SETTING_SOURCES")); err != nil {
		return argErrorf("RELAYMESH_SDK_SETTING_SOURCES：%v", err)
	}
	if o.subAgents, err = boolEnv("RELAYMESH_SDK_SUB_AGENTS", getenv("RELAYMESH_SDK_SUB_AGENTS"), false); err != nil {
		return err
	}
	if o.mode, err = sdkbridge.ParseAgentMode(getenv("RELAYMESH_SDK_MODE")); err != nil {
		return argErrorf("RELAYMESH_SDK_MODE：%v", err)
	}
	if o.name, err = sdkbridge.NormalizeAgentName(getenv("RELAYMESH_SDK_NAME")); err != nil {
		return argErrorf("RELAYMESH_SDK_NAME：%v", err)
	}
	return nil
}

// applyRunOption 应用一个枚举型的运行选项参数（--mcp / --settings / --sub-agents / --mode），值已确认非空。
func (o *options) applyRunOption(flag, val string) error {
	var err error
	switch flag {
	case "--mcp":
		o.mcp, err = sdkbridge.ParseMCPMode(val)
	case "--mode":
		o.mode, err = sdkbridge.ParseAgentMode(val)
	case "--settings":
		o.settingsOn, err = boolEnv(flag, val, true)
		return err
	case "--sub-agents":
		o.subAgents, err = boolEnv(flag, val, false)
		return err
	}
	if err != nil {
		return argErrorf("%s：%v", flag, err)
	}
	return nil
}

// checkKeyTicket 校验 Hub 保管 Key 的两个参数：给了票据就必须同时给 Hub 地址；只给地址不算错（它可以是环境里的长期设置，没有票据时不起作用）。
// 错误文字不回显票据。
func (o *options) checkKeyTicket() error {
	if o.keyTicket == "" {
		return nil
	}
	if err := checkTicketShape(o.keyTicket); err != nil {
		return argErrorf("--key-ticket（或 %s）%v", envKeyTicket, err)
	}
	if o.keyURL == "" {
		return argErrorf("--key-ticket 要和 --key-url（Hub 的地址）一起用")
	}
	u, err := normalizeKeyURL(o.keyURL)
	if err != nil {
		return argErrorf("--key-url：%v", err)
	}
	o.keyURL = u
	return nil
}

// mergeParams 合并模型参数：同一个 id 以后者为准，保持首次出现的顺序。
func mergeParams(base, over []sdkbridge.ModelParam) []sdkbridge.ModelParam {
	var out []sdkbridge.ModelParam
	index := map[string]int{}
	for _, list := range [][]sdkbridge.ModelParam{base, over} {
		for _, p := range list {
			if i, ok := index[p.ID]; ok {
				out[i] = p
				continue
			}
			index[p.ID] = len(out)
			out = append(out, p)
		}
	}
	return out
}

// parseArgs 解析命令行（args 不含程序名）与环境默认值。
func parseArgs(args []string, getenv func(string) string) (*options, error) {
	o := &options{}
	if err := o.applyEnv(getenv); err != nil {
		return nil, err
	}
	rest := args
	if len(rest) > 0 {
		switch rest[0] {
		case "models":
			o.cmd, rest = cmdModels, rest[1:]
		case "agents":
			o.cmd, rest = cmdAgents, rest[1:]
		case "version":
			o.cmd, rest = cmdVersion, rest[1:]
		case "help":
			o.cmd, rest = cmdHelp, rest[1:]
		}
	}

	var (
		positional []string
		flagParams []sdkbridge.ModelParam
		outFormat  string
		maxSet     bool
		maxVal     sdkbridge.MaxMode
	)
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if a == "--" {
			positional = append(positional, rest[i+1:]...)
			break
		}
		name, val, hasVal := strings.Cut(a, "=")
		kind, known := knownFlags[name]
		if !known {
			if looksLikeFlag(a) {
				return nil, argErrorf("不认识的参数 %q（本垫片只接受文档里列出的参数；提示词以 - 开头时请放在 -- 之后）", clipArg(a))
			}
			positional = append(positional, a)
			continue
		}
		if kind == kindValue {
			if !hasVal {
				if i+1 >= len(rest) {
					return nil, argErrorf("参数 %s 缺少值", name)
				}
				i++
				val = rest[i]
			}
		} else if hasVal {
			return nil, argErrorf("参数 %s 不接受值（%q）", name, clipArg(a))
		}

		switch name {
		case "-p", "--print", "--approve-mcps", "--trust", "--force", "-f":
			// -p 是 headless 的标志；--approve-mcps / --trust 在 SDK 里没有对应概念（MCP 由设置层或垫片读 mcp.json 决定，见 --settings / --mcp）；
			// --force 与不带时行为完全相同（SDK 本地运行没有逐条审批）。都接受并忽略。
		case "--continue":
			o.cont = true
		case "--help", "-h":
			o.cmd = cmdHelp
		case "--version":
			o.cmd = cmdVersion
		case "--json":
			o.json = true
		case "--limit":
			n, err := intValue("--limit", val, 1)
			if err != nil {
				return nil, err
			}
			o.limit, o.limitSet = n, true
		case "--model", "-m":
			o.model = strings.TrimSpace(val)
		case "--workspace":
			o.workspace = val
		case "--output-format":
			outFormat = val
		case "--resume":
			o.resume = strings.TrimSpace(val)
			if o.resume == "" {
				return nil, argErrorf("--resume 的值不能为空")
			}
		case "--max":
			m, err := sdkbridge.ParseMaxMode(val)
			if err != nil {
				return nil, argErrorf("--max：%v", err)
			}
			maxSet, maxVal = true, m
		case "--model-param":
			p, err := sdkbridge.ParseModelParam(val)
			if err != nil {
				return nil, argErrorf("--model-param：%v", err)
			}
			flagParams = append(flagParams, p)
		case "--bridge-bin":
			o.bridgeBin = strings.TrimSpace(val)
		case "--key-file":
			o.keyFile = strings.TrimSpace(val)
		case "--key-ticket":
			o.keyTicket = strings.TrimSpace(val)
		case "--key-url":
			o.keyURL = strings.TrimSpace(val)
		case "--state-dir":
			o.stateDir = strings.TrimSpace(val)
		case "--max-runs":
			n, err := intValue("--max-runs", val, 0)
			if err != nil {
				return nil, err
			}
			o.maxRuns = n
		case "--rss-limit-mb":
			n, err := intValue("--rss-limit-mb", val, 0)
			if err != nil {
				return nil, err
			}
			o.rssMB = n
		case "--mcp", "--settings", "--sub-agents", "--mode":
			// 这四个是枚举：空值不是「用默认」，而是写错了（Hub 只会传校验过的值），一律拒绝。
			if strings.TrimSpace(val) == "" {
				return nil, argErrorf("%s 的值不能为空", name)
			}
			if err := o.applyRunOption(name, val); err != nil {
				return nil, err
			}
		case "--name":
			n, err := sdkbridge.NormalizeAgentName(val)
			if err != nil {
				return nil, argErrorf("--name：%v", err)
			}
			o.name = n
		}
	}
	if maxSet {
		o.max = maxVal
	}
	o.params = mergeParams(o.params, flagParams)

	if o.cmd == cmdHelp || o.cmd == cmdVersion {
		return o, nil
	}
	if err := o.checkKeyTicket(); err != nil {
		return nil, err
	}
	if outFormat != "" && outFormat != "stream-json" {
		return nil, argErrorf("--output-format %q 不支持：本垫片只输出 stream-json", outFormat)
	}
	if (o.json || o.limitSet) && o.cmd != cmdAgents {
		return nil, argErrorf("参数 --json / --limit 只用于 agents 子命令")
	}
	if o.cmd == cmdModels {
		if len(positional) > 0 {
			return nil, argErrorf("models 子命令不接受位置参数（%q）", positional[0])
		}
		return o, nil
	}
	if o.cmd == cmdAgents {
		if len(positional) > 0 {
			return nil, argErrorf("agents 子命令不接受位置参数（%q）", clipArg(positional[0]))
		}
		if o.limitSet && o.limit > sdkbridge.MaxAgentsLimit {
			return nil, argErrorf("--limit 最大 %d", sdkbridge.MaxAgentsLimit)
		}
		return o, nil
	}

	switch {
	case len(positional) == 0:
		return nil, argErrorf("缺少提示词：把提示词作为最后一个位置参数（整个加引号）")
	case len(positional) > 1:
		return nil, argErrorf("提示词只能有一个位置参数，实际有 %d 个：多个词请整个加引号", len(positional))
	case strings.TrimSpace(positional[0]) == "":
		return nil, argErrorf("提示词不能为空")
	}
	o.prompt = positional[0]
	switch {
	case o.resume != "" && o.cont:
		return nil, argErrorf("--resume 与 --continue 不能同时用")
	case o.workspace == "":
		return nil, argErrorf("缺少 --workspace（工作目录的绝对路径）")
	case o.model == "":
		return nil, argErrorf("没有指定模型：用 --model 或 RELAYMESH_SDK_MODEL（可以用 models 子命令看账号能用什么）")
	}
	return o, nil
}
