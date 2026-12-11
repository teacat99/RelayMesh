package termproto

import (
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// GUI 唤醒（#295）协议：Hub 经 Agent 在装着 Cursor 客户端的 Windows 主机上，通过本机回环的 Chromium 调试接口（CDP）
// 操作「Cursor Agents」窗口，做三件固定的事——只读探测（probe）、在旧会话里输入唤醒词并发送（resume）、新建会话并发送（new）。
// 设计稿：.cursor/planning/2026-10-30-295-gui-wake-design.md（文档库 design/gui-wake-295.md）。
//
// 信任边界：
//   - 是否允许 GUI 动作、连哪个本机端口、允许哪些动作，由主机所有者在主机本地决定（数据目录里的 gui-wake.json），Hub 无法替他选；
//     Agent 在握手里声明这个开关的状态（Meta.GuiWake），每次请求仍重读同意文件，声明只是提示。
//   - Hub 只下发「动作 + 目标 + 文本」，**没有任何字段能带脚本**；页面里执行的全是 Agent 源码里的固定函数，要输入的文字走 Input.insertText。
//   - 应答来自 Agent，全部字段都不可信：Hub 只用 Sanitized 之后的值。
//
// 结果语义（Outcome）是整个协议最重要的一条：它决定 Hub 能不能「回退到 CLI 唤醒」。
//   - sent     点了发送，并且取到了发送证据；
//   - not_sent 点发送**之前**就失败，窗口里没有留下我们输入的草稿——只有这一种可以安全回退，否则同一个会话可能被叫醒两次；
//   - unknown  点了发送但没有取到证据（或应答本身不可信）：Hub 与 Agent 都不重试、不回退，交给人到窗口里核对；
//   - read     只读动作（probe）成功。
const (
	TGuiReq = "gui_req" // Hub→Agent：GUI 动作请求
	TGuiRes = "gui_res" // Agent→Hub：GUI 动作应答（成功与失败）
)

// GUI 动作。
const (
	GuiOpProbe  = "probe"  // 只读：端点可达性、页面候选、选择器自检、侧栏会话行与输入框摘要
	GuiOpResume = "resume" // 旧会话：选中它、输入唤醒词、发送
	GuiOpNew    = "new"    // 新会话：在指定仓库分组里点 New Agent、输入唤醒词、发送
)

// GuiOps 是全部动作，按规范顺序排列（Meta.GuiWakeOps 与同意文件的 allow 都按这个顺序写）。
var GuiOps = []string{GuiOpProbe, GuiOpResume, GuiOpNew}

// ValidGuiOp 判断动作名是否为已知值。
func ValidGuiOp(op string) bool {
	switch op {
	case GuiOpProbe, GuiOpResume, GuiOpNew:
		return true
	}
	return false
}

// CanonGuiOps 把逗号分隔的动作清单规整为规范形式：只留已知动作、去重、按 GuiOps 的顺序；没有任何已知动作返回空串。
func CanonGuiOps(s string) string {
	have := map[string]bool{}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); ValidGuiOp(p) {
			have[p] = true
		}
	}
	var out []string
	for _, op := range GuiOps {
		if have[op] {
			out = append(out, op)
		}
	}
	return strings.Join(out, ",")
}

// Meta.GuiWake 的取值。空串表示这个 Agent 不支持（旧版本、非 Windows 构建之外的暂不支持情形）。
const (
	GuiWakeOff = "off" // 支持，但主机所有者没有在本机开启
	GuiWakeOn  = "on"  // 支持，且主机所有者已在本机开启
)

// GuiRes.Outcome 的取值（语义见文件头）。
const (
	GuiOutcomeSent    = "sent"
	GuiOutcomeNotSent = "not_sent"
	GuiOutcomeUnknown = "unknown"
	GuiOutcomeRead    = "read"
)

// GuiRes.State 的取值：目标会话此刻在窗口里的状态。unknown 不等于已停止——读不到就是读不到。
const (
	GuiStateRunning = "running"
	GuiStateStopped = "stopped"
	GuiStateUnknown = "unknown"
)

// GUI 动作的稳定错误码（GuiRes.Code）。
const (
	GuiErrBadRequest    = "bad_request"    // 请求的形状不合规
	GuiErrDisabled      = "gui_disabled"   // 本机没有开启 GUI 唤醒（同意文件不存在 / enabled=false / 损坏）
	GuiErrOpNotAllowed  = "op_not_allowed" // 同意文件没有允许这个动作
	GuiErrDenied        = "denied_by_host" // 本机一票否决（--deny-model-exec）
	GuiErrBusy          = "busy_host"      // 本机已有一个 GUI 动作在进行
	GuiErrBadEndpoint   = "bad_endpoint"   // 同意文件里的端点不是 http://127.0.0.1:<端口>，或页面的调试地址不在同一回环端口
	GuiErrNoEndpoint    = "no_endpoint"    // 端点连不上（Cursor 没有用调试端口启动）
	GuiErrNoPage        = "no_page"        // 端点上没有「Cursor Agents」页面
	GuiErrAmbiguousPage = "ambiguous_page" // 有多个「Cursor Agents」页面，不挑第一个

	GuiErrSelectorInvalid   = "selector_invalid"   // 选择器覆盖的写法不对
	GuiErrSelectorMissing   = "selector_missing"   // 必需的元素没有匹配到
	GuiErrSelectorAmbiguous = "selector_ambiguous" // 应该唯一的元素匹配到多个（不挑第一个）

	GuiErrNoSuchConversation = "no_such_conversation" // 侧栏里没有这个会话编号
	GuiErrRepoMismatch       = "repo_mismatch"        // 会话所在的仓库分组与请求不一致
	GuiErrRepoNotFound       = "repo_not_found"       // 侧栏里没有这个仓库分组
	GuiErrNotSelected        = "not_selected"         // 点了行但没有变成选中
	GuiErrShellNotMounted    = "shell_not_mounted"    // 选中后会话面板（或输入框）没有在时限内挂载

	GuiErrConversationBusy         = "conversation_busy"          // 会话在运行
	GuiErrConversationStateUnknown = "conversation_state_unknown" // 读不到会话状态（不当作已停止）
	GuiErrDraftPresent             = "draft_present"              // 目标会话的输入框已有草稿
	GuiErrForegroundDraft          = "foreground_draft"           // 当前正在看的另一个会话的输入框有草稿（人可能正在打字）
	GuiErrBlockedDialog            = "blocked_dialog"             // 窗口里有未关闭的对话框 / 确认 / 错误提示

	GuiErrFocusFailed  = "focus_failed"  // 输入框没能获得焦点
	GuiErrInputFailed  = "input_failed"  // 输入的文字与期望不一致
	GuiErrSendDisabled = "send_disabled" // 提交按钮没有变成「可发送」

	GuiErrNewAgentMissing    = "new_agent_missing"    // 仓库分组里没有 New Agent 按钮
	GuiErrNewAgentAmbiguous  = "new_agent_ambiguous"  // 仓库分组里有多个 New Agent 按钮
	GuiErrNewAgentDisabled   = "new_agent_disabled"   // New Agent 按钮不可用
	GuiErrNewComposerMissing = "new_composer_missing" // 点了 New Agent 但没有出现新的输入框
	GuiErrNewIDUnresolved    = "new_id_unresolved"    // 发送了，但没有出现新的会话行（Outcome=unknown）
	GuiErrNewIDAmbiguous     = "new_id_ambiguous"     // 发送了，但新会话行不止一个，不按列表顺序猜（Outcome=sent，Conv 为空）

	GuiErrLocalIO = "local_io" // 本机文件读写失败（幂等表写不进去时宁可不动手）

	GuiErrOutcomeUnknown = "outcome_unknown" // 点了发送，但没有取到发送证据
	GuiErrDuplicate      = "duplicate"       // 同一幂等键的请求正在处理中（Outcome 固定为 unknown，不回退）
	GuiErrTimeout        = "timeout"         // 动作总时限到了
	GuiErrCDP            = "cdp_error"       // CDP 通道出错（连接 / 协议 / 页面脚本异常）
)

var guiErrCodes = map[string]struct{}{
	GuiErrBadRequest: {}, GuiErrDisabled: {}, GuiErrOpNotAllowed: {}, GuiErrDenied: {}, GuiErrBusy: {},
	GuiErrBadEndpoint: {}, GuiErrNoEndpoint: {}, GuiErrNoPage: {}, GuiErrAmbiguousPage: {},
	GuiErrSelectorInvalid: {}, GuiErrSelectorMissing: {}, GuiErrSelectorAmbiguous: {},
	GuiErrNoSuchConversation: {}, GuiErrRepoMismatch: {}, GuiErrRepoNotFound: {}, GuiErrNotSelected: {}, GuiErrShellNotMounted: {},
	GuiErrConversationBusy: {}, GuiErrConversationStateUnknown: {}, GuiErrDraftPresent: {}, GuiErrForegroundDraft: {}, GuiErrBlockedDialog: {},
	GuiErrFocusFailed: {}, GuiErrInputFailed: {}, GuiErrSendDisabled: {},
	GuiErrNewAgentMissing: {}, GuiErrNewAgentAmbiguous: {}, GuiErrNewAgentDisabled: {}, GuiErrNewComposerMissing: {},
	GuiErrNewIDUnresolved: {}, GuiErrNewIDAmbiguous: {},
	GuiErrLocalIO: {}, GuiErrOutcomeUnknown: {}, GuiErrDuplicate: {}, GuiErrTimeout: {}, GuiErrCDP: {},
}

// ValidGuiErr 判断错误码是否为已知值。
func ValidGuiErr(code string) bool {
	_, ok := guiErrCodes[code]
	return ok
}

// GUI 动作的尺寸限制。
const (
	MaxGuiText      = 4000 // 唤醒词的字符数上限（rune）
	MaxGuiRepoBytes = 200  // 仓库标识的字节上限
	GuiIdemMin      = 16   // 幂等键长度下限
	GuiIdemMax      = 64   // 幂等键长度上限

	MaxGuiProbeRows      = 100 // probe 最多返回多少个会话行
	MaxGuiProbeRepos     = 20  // probe 最多返回多少个仓库分组
	MaxGuiProbeChecks    = 40  // probe 最多返回多少条选择器自检
	MaxGuiProbeComposers = 20  // probe 最多返回多少个输入框摘要
	MaxGuiEvidence       = 16  // 一次应答最多带多少条证据
	MaxGuiMsgRunes       = 300 // 应答 Msg 的字符数上限
	MaxGuiEvidenceRunes  = 160 // 单条证据的字符数上限
	maxGuiLabelRunes     = 120 // 来自界面的文案（按钮 / 状态）的字符数上限
	maxGuiCount          = 1_000_000
	maxGuiMs             = 10 * 60 * 1000

	// MaxGuiResBytes 是一条 GuiRes 序列化后的字节上限，留出余量低于 MaxControlFrame（64 KiB）：Hub 的读取端对超限的帧直接断开连接，
	// 所以诚实的 Agent 必须在发送前保证不超限——Sanitized 的最后一步（fit）会按「行 → 输入框摘要 → 仓库分组 → 自检 → 证据 → 快照」的顺序削减。
	MaxGuiResBytes = 48 << 10
)

var (
	guiConvPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	guiIdemPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// ValidGuiConv 判断是否为小写 UUID（Cursor 的对话编号写法）。
func ValidGuiConv(s string) bool { return guiConvPattern.MatchString(s) }

// ValidGuiIdem 判断幂等键是否为 16–64 位 [A-Za-z0-9_-]。
func ValidGuiIdem(s string) bool {
	return len(s) >= GuiIdemMin && len(s) <= GuiIdemMax && guiIdemPattern.MatchString(s)
}

// GuiRepoProblem 检查仓库标识（Cursor 侧栏分组的 data-agent-drop-section-id，形如 repo:github.com/owner/name）的写法；空串表示合法。
// 只看字符串：必须以 repo: 开头且后面有内容，不超过 MaxGuiRepoBytes，没有空白、控制字符与格式字符。
func GuiRepoProblem(s string) string {
	switch {
	case !strings.HasPrefix(s, "repo:") || len(s) == len("repo:"):
		return "must start with repo:"
	case len(s) > MaxGuiRepoBytes:
		return "too long"
	case !utf8.ValidString(s):
		return "invalid utf-8"
	case strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }):
		return "whitespace or control character"
	}
	return ""
}

// GuiTextProblem 检查要输入的唤醒词；空串表示合法：非空白、不超过 MaxGuiText 个字符、合法 UTF-8，
// 没有控制字符（含换行、制表）、格式字符（双向控制符、零宽字符）与行 / 段分隔符。唤醒词由 Hub 渲染现有模板（可信来源），
// 这里是第二道关：Agent 不信任任何来自网络的文字。
func GuiTextProblem(s string) string {
	switch {
	case strings.TrimSpace(s) == "":
		return "empty"
	case !utf8.ValidString(s):
		return "invalid utf-8"
	case utf8.RuneCountInString(s) > MaxGuiText:
		return "too long"
	}
	for _, r := range s {
		switch {
		case unicode.IsControl(r):
			return "control character"
		case unicode.Is(unicode.Cf, r):
			return "format character"
		case r == '\u2028' || r == '\u2029':
			return "line separator"
		}
	}
	return ""
}

// GuiReq 是 Hub→Agent 的 GUI 动作请求。字段含义见各动作；授权与界面检查全在 Agent 上完成。
type GuiReq struct {
	T   string `json:"t"`
	Req uint32 `json:"req"`
	Op  string `json:"op"`
	// Idem 是幂等键：同一个键最多动手一次（Agent 把近 30 分钟的结果持久化）。resume / new 必填；probe 可空。
	Idem string `json:"idem,omitempty"`
	// Conv 是目标会话的编号：resume 必填；probe 可选（限定到一行）；new 必须为空。
	Conv string `json:"conv,omitempty"`
	// Repo 是仓库分组标识：new 必填；resume 可选（给了就核对行所在的分组）；probe 必须为空。
	Repo string `json:"repo,omitempty"`
	// Text 是要输入的唤醒词：resume / new 必填；probe 必须为空。
	Text string `json:"text,omitempty"`
}

// Problem 检查请求的结构是否合法，返回问题描述；合法返回空串。它只管形状（长度、字符、必填与互斥），不做授权与界面检查。
func (r GuiReq) Problem() string {
	if !ValidGuiOp(r.Op) {
		return "unknown gui operation"
	}
	if r.Idem != "" && !ValidGuiIdem(r.Idem) {
		return "bad idem"
	}
	if r.Conv != "" && !ValidGuiConv(r.Conv) {
		return "bad conv"
	}
	if r.Repo != "" {
		if bad := GuiRepoProblem(r.Repo); bad != "" {
			return "repo: " + bad
		}
	}
	switch r.Op {
	case GuiOpProbe:
		if r.Repo != "" || r.Text != "" {
			return "probe takes no repo or text"
		}
	case GuiOpResume:
		switch {
		case r.Idem == "":
			return "missing idem"
		case r.Conv == "":
			return "missing conv"
		}
		if bad := GuiTextProblem(r.Text); bad != "" {
			return "text: " + bad
		}
	case GuiOpNew:
		switch {
		case r.Idem == "":
			return "missing idem"
		case r.Conv != "":
			return "new takes no conv"
		case r.Repo == "":
			return "missing repo"
		}
		if bad := GuiTextProblem(r.Text); bad != "" {
			return "text: " + bad
		}
	}
	return ""
}

// GuiCheck 是选择器自检的一项：这一类元素在页面里匹配到几个，期望是什么。偏离一眼能看出来，便于在 Cursor 改版后校准。
type GuiCheck struct {
	Name string `json:"name"`
	Want string `json:"want"` // 期望的写法：=1、>=0 …
	Got  int    `json:"got"`
	OK   bool   `json:"ok"`
}

// GuiProbeRow 是侧栏里的一个会话行。不含标题与聊天内容：标题是用户的私人信息，唤醒用不着。
type GuiProbeRow struct {
	ID       string `json:"id"`
	Repo     string `json:"repo,omitempty"`
	State    string `json:"state,omitempty"` // 行上的状态文案原样（如 In progress / Completed），已净化
	Selected bool   `json:"selected,omitempty"`
	Mounted  bool   `json:"mounted,omitempty"` // 这个会话的面板是否常驻 DOM
}

// GuiProbeRepo 是侧栏里的一个仓库分组。
type GuiProbeRepo struct {
	Repo      string `json:"repo"`
	Rows      int    `json:"rows"`
	NewAgents int    `json:"new_agents"` // 分组里 New Agent 按钮的个数
	// NewEnabled 是其中当前可用（没有被禁用）的 New Agent 按钮个数。只有 GuiProbe.Level >= 1 的 Agent 才会报：
	// 旧 Agent 缺这个字段，0 在那里不代表「全被禁用」，读的人必须先看 Level。
	NewEnabled int `json:"new_enabled,omitempty"`
}

// GuiProbeComposer 是一个已挂载会话的输入框摘要：只有「有没有草稿」与提交按钮的文案 / 状态，不含草稿内容。
type GuiProbeComposer struct {
	Conv        string `json:"conv,omitempty"`
	Draft       bool   `json:"draft,omitempty"`
	Submit      string `json:"submit,omitempty"`       // 提交按钮的 aria-label（如 Send message / Stop generation / Start voice chat）
	SubmitState string `json:"submit_state,omitempty"` // 提交按钮的 data-state（如 active / stop）
}

// GuiProbe 是 probe 的只读快照。**不含标题与聊天内容。**
type GuiProbe struct {
	Reachable bool   `json:"reachable"`           // 端点可达
	Browser   string `json:"browser,omitempty"`   // /json/version 的 Browser（如 Chrome/148.0.7778.280）
	Pages     int    `json:"pages"`               // 符合条件的「Cursor Agents」页面个数（应为 1）
	Selectors string `json:"selectors,omitempty"` // 选择器表的版本标识
	Selected  string `json:"selected,omitempty"`  // 当前选中行的会话编号
	Blockers  int    `json:"blockers,omitempty"`  // 窗口里可见的对话框个数

	// Level 是摘要的详细程度：缺省（0）= 只有基础字段的旧 Agent；1 起额外报告新建会话就绪度要用的事实
	// （分组的 NewEnabled 与 ReposTotal、orphan_editors 和 foreground_draft 两项自检、Running）。
	// Hub 据此区分「没有问题」与「这个 Agent 不报这一项」：后者只能是未知，不能当作通过。
	Level int `json:"level,omitempty"`

	Checks     []GuiCheck         `json:"checks,omitempty"`
	RowsTotal  int                `json:"rows_total,omitempty"`  // 侧栏里的会话行总数（Rows 可能被截断到 MaxGuiProbeRows）
	ReposTotal int                `json:"repos_total,omitempty"` // 侧栏里的仓库分组总数（Repos 可能被截断到 MaxGuiProbeRepos；Level 1 起才报）
	Running    int                `json:"running,omitempty"`     // 行上状态文案是「运行中」的会话行个数（Level 1 起才报）
	Rows       []GuiProbeRow      `json:"rows,omitempty"`
	Repos      []GuiProbeRepo     `json:"repos,omitempty"`
	Composers  []GuiProbeComposer `json:"composers,omitempty"`

	// Proc 是 Cursor 进程树的只读指标：只在主机所有者于同意文件里开了 maintain=observe 时才有。
	Proc *GuiProc `json:"proc,omitempty"`
}

// GuiProbeLevel 是当前 Agent 报告的摘要详细程度（见 GuiProbe.Level）。
const GuiProbeLevel = 1

// 进程指标的状态（GuiProc.State）。
const (
	GuiProcRunning     = "running"     // 找到了 Cursor 主进程，指标有效
	GuiProcWarming     = "warming"     // 找到了，但采样还不够一个区间：CPU 还算不出来
	GuiProcNotFound    = "not_found"   // 没有进程带着同意文件里那个调试端口（Cursor 没开，或没用调试端口启动）
	GuiProcAmbiguous   = "ambiguous"   // 有多个这样的主进程，不挑一个
	GuiProcUnsupported = "unsupported" // 这个平台读不了进程信息
	GuiProcError       = "error"       // 读进程信息时出错
)

// GuiProc 是 Cursor 进程树的指标。**不含命令行、路径与任何参数。**
// 主进程 = 命令行带 --remote-debugging-port=端口号（端口取自同意文件）且父进程没有带它的那个；进程树 = 主进程与它的全部后代。
type GuiProc struct {
	State     string `json:"state"`
	Procs     int    `json:"procs,omitempty"`      // 进程树里的进程个数（含主进程）
	UptimeSec int64  `json:"uptime_sec,omitempty"` // 主进程已经运行了多少秒
	// CPUNow 是最近一个采样区间里整棵树的 CPU 使用率，CPUAvg 是窗口内的平均值；单位是「占一个逻辑核的百分比」（和 top 一样，可以超过 100）。
	CPUNow    float64 `json:"cpu_now,omitempty"`
	CPUAvg    float64 `json:"cpu_avg,omitempty"`
	WindowSec int     `json:"window_sec,omitempty"` // CPUAvg 实际覆盖了多少秒（刚开始采样时小于配置的窗口）
	Samples   int     `json:"samples,omitempty"`    // 窗口内的采样个数
	RSSMB     int     `json:"rss_mb,omitempty"`     // 整棵树的常驻内存（MiB）
	Note      string  `json:"note,omitempty"`       // 给人看的一句备注（已净化）
}

// GuiRes 是 Agent→Hub 的 GUI 动作应答。Outcome 是权威字段，OK 只是它的派生（sent / read 为真）。
type GuiRes struct {
	T       string `json:"t"`
	Req     uint32 `json:"req"`
	OK      bool   `json:"ok"`
	Outcome string `json:"outcome"`
	Code    string `json:"code,omitempty"`
	Msg     string `json:"msg,omitempty"`

	Conv     string    `json:"conv,omitempty"`     // new 成功时的新会话编号；resume 时回显目标
	State    string    `json:"state,omitempty"`    // 目标会话此刻的状态
	Evidence []string  `json:"evidence,omitempty"` // 发送证据与观察到的情况（短词，不含文字内容）
	Probe    *GuiProbe `json:"probe,omitempty"`    // probe 的快照；失败的动作也可以带一份（用于校准）
	Ms       int64     `json:"ms,omitempty"`       // Agent 侧的动作耗时（毫秒）
}

// SafeToFallback 报告这次结果是否允许 Hub 回退到 CLI 唤醒：只有「点发送之前就失败」才可以。
// 点过发送的 sent / unknown、只读的 read，以及同键正在处理中的 duplicate（Outcome 为 unknown）都不回退。
// 只对 Sanitized 之后的值有意义。
func (r GuiRes) SafeToFallback() bool {
	return r.Outcome == GuiOutcomeNotSent && r.Code != GuiErrDuplicate
}

// Sanitized 返回净化后的副本：应答来自 Agent，全部字段都不可信。
//
// 保守规则：Outcome 不是已知值时按 unknown 处理（绝不当作 not_sent——那会让 Hub 回退到 CLI、把同一个会话叫醒两次）；
// OK 由 Outcome 推出，不信 Agent 自报的值；not_sent 带未知错误码时仍是 not_sent（回退只取决于 Outcome），错误码落到 cdp_error；
// sent 只允许带 new_id_ambiguous 一个提示码；read 不带错误码。
func (r GuiRes) Sanitized() GuiRes {
	out := GuiRes{T: TGuiRes, Req: r.Req}
	switch r.Outcome {
	case GuiOutcomeSent, GuiOutcomeNotSent, GuiOutcomeUnknown, GuiOutcomeRead:
		out.Outcome = r.Outcome
	default:
		out.Outcome = GuiOutcomeUnknown
		out.Code = GuiErrOutcomeUnknown
	}
	out.OK = out.Outcome == GuiOutcomeSent || out.Outcome == GuiOutcomeRead

	switch out.Outcome {
	case GuiOutcomeNotSent:
		out.Code = GuiErrCDP
		if ValidGuiErr(r.Code) {
			out.Code = r.Code
		}
	case GuiOutcomeUnknown:
		if out.Code == "" {
			out.Code = GuiErrOutcomeUnknown
			if ValidGuiErr(r.Code) {
				out.Code = r.Code
			}
		}
	case GuiOutcomeSent:
		if r.Code == GuiErrNewIDAmbiguous {
			out.Code = r.Code
		}
	}
	out.Msg = SanitizeText(r.Msg, MaxGuiMsgRunes)
	if ValidGuiConv(r.Conv) {
		out.Conv = r.Conv
	}
	switch r.State {
	case GuiStateRunning, GuiStateStopped, GuiStateUnknown:
		out.State = r.State
	}
	for _, e := range r.Evidence {
		if len(out.Evidence) >= MaxGuiEvidence {
			break
		}
		if e = SanitizeText(e, MaxGuiEvidenceRunes); e != "" {
			out.Evidence = append(out.Evidence, e)
		}
	}
	if r.Ms > 0 {
		out.Ms = min(r.Ms, maxGuiMs)
	}
	// 失败的动作也可以带一份快照（如 ambiguous_page 时的页面个数、selector_missing 时的自检）：它不含标题与聊天内容，是校准的依据。
	if r.Probe != nil {
		out.Probe = r.Probe.sanitized()
	}
	out.fit()
	return out
}

// fit 把应答削减到 MaxGuiResBytes 以内（见该常量的说明）。每一步减半，几步就收敛；削到只剩 Msg 仍超限时截断 Msg。
// RowsTotal 保持不变，所以读的人仍能看出「行被截断了」。
func (r *GuiRes) fit() {
	for {
		b, err := json.Marshal(r)
		if err == nil && len(b) <= MaxGuiResBytes {
			return
		}
		p := r.Probe
		switch {
		case p != nil && len(p.Rows) > 0:
			p.Rows = p.Rows[:len(p.Rows)/2]
		case p != nil && len(p.Composers) > 0:
			p.Composers = p.Composers[:len(p.Composers)/2]
		case p != nil && len(p.Repos) > 0:
			p.Repos = p.Repos[:len(p.Repos)/2]
		case p != nil && len(p.Checks) > 0:
			p.Checks = p.Checks[:len(p.Checks)/2]
		case len(r.Evidence) > 0:
			r.Evidence = r.Evidence[:len(r.Evidence)/2]
		case p != nil:
			r.Probe = nil
		default:
			r.Msg = SanitizeText(r.Msg, 100)
			return
		}
	}
}

func clampGuiCount(n int) int { return max(0, min(n, maxGuiCount)) }

// sanitized 返回净化并限量后的副本：计数夹在合理范围，文案按纯文本净化，条目数封顶。
func (p *GuiProbe) sanitized() *GuiProbe {
	out := &GuiProbe{
		Reachable: p.Reachable,
		Browser:   SanitizeText(p.Browser, 80),
		Pages:     clampGuiCount(p.Pages),
		Selectors: SanitizeText(p.Selectors, 40),
		Selected:  guiProbeID(p.Selected),
		Blockers:  clampGuiCount(p.Blockers),
		RowsTotal: clampGuiCount(p.RowsTotal),

		Level:      max(0, min(p.Level, maxGuiProbeLevel)),
		ReposTotal: clampGuiCount(p.ReposTotal),
		Running:    clampGuiCount(p.Running),
		Proc:       p.Proc.sanitized(),
	}
	for _, c := range p.Checks {
		if len(out.Checks) >= MaxGuiProbeChecks {
			break
		}
		name := SanitizeText(c.Name, 40)
		if name == "" {
			continue
		}
		out.Checks = append(out.Checks, GuiCheck{Name: name, Want: SanitizeText(c.Want, 12), Got: clampGuiCount(c.Got), OK: c.OK})
	}
	for _, row := range p.Rows {
		if len(out.Rows) >= MaxGuiProbeRows {
			break
		}
		id := guiProbeID(row.ID)
		if id == "" {
			continue
		}
		out.Rows = append(out.Rows, GuiProbeRow{
			ID: id, Repo: SanitizeText(row.Repo, MaxGuiRepoBytes), State: SanitizeText(row.State, maxGuiLabelRunes),
			Selected: row.Selected, Mounted: row.Mounted,
		})
	}
	for _, repo := range p.Repos {
		if len(out.Repos) >= MaxGuiProbeRepos {
			break
		}
		name := SanitizeText(repo.Repo, MaxGuiRepoBytes)
		if name == "" {
			continue
		}
		out.Repos = append(out.Repos, GuiProbeRepo{
			Repo: name, Rows: clampGuiCount(repo.Rows), NewAgents: clampGuiCount(repo.NewAgents), NewEnabled: clampGuiCount(repo.NewEnabled),
		})
	}
	for _, c := range p.Composers {
		if len(out.Composers) >= MaxGuiProbeComposers {
			break
		}
		out.Composers = append(out.Composers, GuiProbeComposer{
			Conv: guiProbeID(c.Conv), Draft: c.Draft,
			Submit: SanitizeText(c.Submit, maxGuiLabelRunes), SubmitState: SanitizeText(c.SubmitState, 40),
		})
	}
	if out.RowsTotal < len(out.Rows) {
		out.RowsTotal = len(out.Rows)
	}
	if out.Level >= 1 && out.ReposTotal < len(out.Repos) {
		out.ReposTotal = len(out.Repos)
	}
	return out
}

// maxGuiProbeLevel 是 Hub 认得的最高详细程度；Agent 报更高的值按它处理（更新的 Agent 一定兼容旧字段）。
const maxGuiProbeLevel = GuiProbeLevel

// 进程指标各字段的合理上限：Agent 的值不可信，夹在范围内再给人看。
const (
	maxGuiProcCount  = 100000
	maxGuiProcUptime = 10 * 365 * 24 * 3600 // 十年
	maxGuiProcCPU    = 1e6                  // 占一个逻辑核的百分比；远超任何真实机器
	maxGuiProcWindow = 24 * 3600
	maxGuiProcRSSMB  = 16 << 20 // 16 TiB
)

// sanitized 返回净化后的副本（p 为 nil 时返回 nil）：状态落在已知集合里（未知的按 error 处理），数值夹在范围内，备注按纯文本净化。
func (p *GuiProc) sanitized() *GuiProc {
	if p == nil {
		return nil
	}
	out := &GuiProc{
		Procs:     max(0, min(p.Procs, maxGuiProcCount)),
		UptimeSec: max(0, min(p.UptimeSec, maxGuiProcUptime)),
		CPUNow:    clampGuiFloat(p.CPUNow, maxGuiProcCPU),
		CPUAvg:    clampGuiFloat(p.CPUAvg, maxGuiProcCPU),
		WindowSec: max(0, min(p.WindowSec, maxGuiProcWindow)),
		Samples:   max(0, min(p.Samples, maxGuiProcCount)),
		RSSMB:     max(0, min(p.RSSMB, maxGuiProcRSSMB)),
		Note:      SanitizeText(p.Note, 120),
	}
	switch p.State {
	case GuiProcRunning, GuiProcWarming, GuiProcNotFound, GuiProcAmbiguous, GuiProcUnsupported, GuiProcError:
		out.State = p.State
	default:
		out.State = GuiProcError
	}
	return out
}

// clampGuiFloat 把 v 夹在 [0, hi]；NaN 与无穷当作 0（它们既进不了 JSON，也说明数据不可信）。
func clampGuiFloat(v, hi float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	// 保留一位小数：界面只显示整数百分比，更多位数没有意义，还会让 JSON 变长
	return math.Round(min(v, hi)*10) / 10
}

// guiProbeID 净化 probe 里的行编号：Cursor 的对话编号是小写 UUID，其余写法（别的会话类型）只允许 [A-Za-z0-9_-]，限 64 个字符，不合规的丢弃。
func guiProbeID(s string) string {
	if s == "" || len(s) > 64 || !guiIdemPattern.MatchString(s) {
		return ""
	}
	return s
}
