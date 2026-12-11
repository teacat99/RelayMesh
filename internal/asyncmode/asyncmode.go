// Package asyncmode 是「异步对话模式」的纯逻辑：有效模式的判定、降级原因、写给智能体的回执文案。
//
// 这里不碰数据库也不碰网络：Store 与 MCP / REST 层把当前状态（用户开关、hook 最近出现的时间）传进来，
// 拿回判定结果与要写进回执的行。这样判定规则与文案可以脱离其余系统穷举测试，也只有一处定义。
package asyncmode

import (
	"fmt"
	"hash/crc32"
	"strings"
	"time"
	"unicode/utf8"
)

// 模式名。
const (
	Sync  = "sync"
	Async = "async"
)

// HookFreshness 是「最近见过 hook」的有效窗口：异步模式靠 hook 把追加指令与答复在工作期间送到智能体手里，
// hook 太久没出现，就说明这条通路已经不可靠，此时继续让智能体「发了就走」会让用户的话没人听见，所以自动降级。
const HookFreshness = 60 * time.Minute

// Reason 是异步没有生效时的原因（生效时为空）。
type Reason string

const (
	ReasonNone      Reason = ""
	ReasonDisabled  Reason = "disabled"   // 用户开启过，现在关了
	ReasonNoHook    Reason = "no_hook"    // 开着，但这个工作流还没见过 hook
	ReasonHookStale Reason = "hook_stale" // 开着，但 hook 太久没出现
)

// Input 是判定所需的全部事实。
type Input struct {
	Enabled  bool      // 用户当前是否开着
	Ever     bool      // 是否曾经开启过
	HookSeen time.Time // 最近一次见到 hook 的时间；零值表示没见过
	Now      time.Time
}

// State 是判定结果。
type State struct {
	Enabled   bool   // 用户当前是否开着
	Ever      bool   // 是否曾经开启过（开着一定算开启过）
	Effective bool   // 真正生效：开着 且 hook 在线
	Reason    Reason // 没生效的原因；从未开启过的工作流为空
}

// Evaluate 判定有效模式：用户开启 且 最近一小时内见过 hook 才是异步；否则同步，并给出原因。
// 从未开启过的工作流不产生原因（Reason 为空）——它没有「降级」可言。
func Evaluate(in Input) State {
	st := State{Enabled: in.Enabled, Ever: in.Ever || in.Enabled}
	switch {
	case !in.Enabled:
		if st.Ever {
			st.Reason = ReasonDisabled
		}
	case in.HookSeen.IsZero():
		st.Reason = ReasonNoHook
	case in.Now.Sub(in.HookSeen) > HookFreshness:
		st.Reason = ReasonHookStale
	default:
		st.Effective = true
	}
	return st
}

// Mode 返回有效模式名。
func (s State) Mode() string {
	if s.Effective {
		return Async
	}
	return Sync
}

// ReasonText 是降级原因的人话（回执与界面共用）。
func ReasonText(r Reason) string {
	switch r {
	case ReasonDisabled:
		return "用户已关闭异步对话"
	case ReasonNoHook:
		return "异步对话已开启，等这个工作流的编辑器 hook 接入后自动生效：现在还没收到它的事件，追加指令与答复暂时无法在你工作时实时送达"
	case ReasonHookStale:
		return "异步对话已开启但暂未生效：编辑器 hook 已超过 60 分钟没有出现，追加指令与答复可能送不到你手里"
	default:
		return ""
	}
}

// ReasonHint 是异步「暂未生效」时给用户的排查提示（只给界面，不进回执：智能体没法替用户装 hook）。
// 只有两种原因与 hook 有关：没见过 hook / hook 太久没出现，其余原因返回空串。
// 为什么写成两条排查项：Hub 分不出「项目里没装 hook」与「这台主机的 agent 已换成 Grok」——Grok 不执行 Cursor 格式的 hook，
// 但它的 stream-json 与 Cursor CLI 的一模一样（#411），所以两种情况看起来都是「hook 没来」，只能把两种可能都写明。
func ReasonHint(r Reason) string {
	switch r {
	case ReasonNoHook, ReasonHookStale:
		return "排查：① 这个工作流的项目里装了 hook 吗（在项目里运行 relaymesh-hook status 看）；" +
			"② 如果这台主机上的 agent 已经换成 Grok（agent --version 显示 grok），Cursor 格式的 hook 不会被执行，" +
			"要在主机上再运行一次 relaymesh-hook install --grok（用户级，一台机器一次；装好后新开或续跑的会话才会带上）。"
	default:
		return ""
	}
}

// Contract 是异步生效时回执里的 async: 契约（不超过 760 字，测试里卡死）。
// 它是智能体在异步模式下唯一的行为说明，所以把「不可逆操作（L2）批准前绝不执行」（INV-3）写成独立的一条：
// 用 async_ask 发 L2 确认卡、不阻断其余工作，没有答复就是不批准（#217，Q68 方案 A）。
// 上限从 600 放宽到 760，是为了写进两条工作方式（#221，用户 #859 / #834，确认项 Q73 选 a）：
// 等用户的事一律发成确认卡、不只写在汇报里（(1) 的后半句）；长耗时命令默认后台跑、等待用计时器分片（(7)）。
// #376 起没有回复窗口：(6) 的收尾口径交给回执里的 wrapup: 行（见 wrapup.go），字数与改前持平。
// #389（用户确认项 Q357）：(6) 不再复述「评审 / 暂缓」的出路——完整说法只在 wrapup: 行里写一遍（暂缓有两种含义：决定先不做、
// 或有明确外部等待条件，复述会漂移，审计里「暂缓」被定义了 8 次、只有 2 次完整）；(7) 的「片间读收件箱」改成先用 inbox_peek
// 看未读（≈46 token），因为 inbox 每次都带整段常驻规则（≈1,000 token），纯等待的一小时可以差 20 倍。
const Contract = `async: 异步对话已生效，工作时不要为了问话而停下来等回复。
(1) 进度、阶段结论和对用户提问的回答：用 interactive_feedback 且 wait:false 发布，发完立刻继续干活。汇报只讲进展与结论；凡是在等用户答复或拍板的事，一律发成确认卡（async_ask），不要只写在汇报里，避免被漏看。
(2) 需要用户拍板、但有默认值且可回滚的事：用 async_ask 带 default_option 提问，先按默认值做；大改动先用 async_ask（kind:"plan"，带 task_id）发计划，批准前只做只读准备。
(3) 用户的追加与答复由 hook 在工具调用之间送达；回执出现 inbox: 行或想主动确认时，调用 workflow_context(action:"inbox") 读取。
(4) 部署、推送远端、删除数据、改动凭据、不可逆迁移（L2）：用 async_ask（risk:"L2"）发确认卡，不要停下来等，先做别的；批准前绝不执行，没有答复就是不批准，相关任务置「评审」并写明在等 Q<N>；auth: 行已授权的推私有库、热更生产除外。
(5) 无需切换阶段（phase 可不传），只按 auth: 行的授权做事：先读收件箱，进度用 notice 汇报，做完发总结。
(6) 收尾看 wrapup: 行：说「可以收尾」就发总结并结束，不必再等用户；说「还不能」就先办它点名的事，出路（完成 / 评审 / 暂缓，后两者不挡收尾）以那一行为准。
(7) 长耗时命令（构建、测试、e2e、部署）默认后台启动，等待时先做不依赖结果的事；等待只用计时器分片（每片 ≤2 分钟），片间用 inbox_peek 看有没有未读（unread>0 才用 inbox 读全文）。`

// AuthLineMax 是 auth: 行的字数上限（含前缀、档位名与等级）。
const AuthLineMax = 300

// Profile 是回执 auth: 行需要的档位信息。
type Profile struct {
	Name  string
	Level string
	Rules string
}

// normalized 去掉名称、规则首尾的空白，等级缺省按 L1：AuthLine 与设置页预览共用同一种口径。
func (p Profile) normalized() Profile {
	p.Name = strings.TrimSpace(p.Name)
	p.Rules = strings.TrimSpace(p.Rules)
	p.Level = strings.TrimSpace(p.Level)
	if p.Level == "" {
		p.Level = "L1"
	}
	return p
}

// AuthLine 把档位写成回执里的 auth: 行；超过 AuthLineMax 时截断规则并以省略号收尾。
func AuthLine(p Profile) string {
	line, _ := authLineCut(p)
	return line
}

// AuthLineWithCut 是 AuthLine 加上「规则有没有被截断」：会话授权对话框的预览要标出来（#388），口径与回执同一处。
func AuthLineWithCut(p Profile) (line string, cut bool) { return authLineCut(p) }

// authLineCut 是 AuthLine 的实现，同时告诉调用方规则有没有被截断（设置页的预览要标出来）。
// 「有没有截断」必须由同一处判断，而不是事后看行尾是不是省略号：规则本来就以「…」结尾时，行尾也是省略号。
func authLineCut(p Profile) (line string, cut bool) {
	p = p.normalized()
	head := fmt.Sprintf("auth: %s [%s] ", p.Name, p.Level)
	rules := p.Rules
	room := AuthLineMax - utf8.RuneCountInString(head)
	if room < 1 {
		room = 1
	}
	if utf8.RuneCountInString(rules) > room {
		rules = string([]rune(rules)[:room-1]) + "…"
		cut = true
	}
	return head + rules, cut
}

// ReceiptLines 返回回执头里的 mode 相关行与 auth 行。
//
//   - 没开启过异步的工作流：全部为空（INV-2，回执与升级之前逐字一致）；
//   - 异步生效：mode: async + 契约，auth 行取代阶段提示词；
//   - 开启过、但现在是同步：一行 mode: sync（原因），阶段提示词照旧。
func ReceiptLines(st State, p Profile) (mode []string, auth string) {
	if !st.Ever {
		return nil, ""
	}
	if st.Effective {
		return []string{"mode: async", Contract}, AuthLine(p)
	}
	line := "mode: sync"
	if text := ReasonText(st.Reason); text != "" {
		line += "（" + text + "）"
	}
	return []string{line}, ""
}

// Signature 把「智能体该知道的模式状态」压成一个短串：有效模式、降级原因、实际生效的档位（编号 + 内容摘要）。
// 它变了、而智能体还没被告知，就在下一次工具回执里补一段说明（见 mcp 层的 modeNoticeBlock）。
// 档位内容也算在内：用户改了档位的规则、换了默认档位、删掉了工作流选用的档位（回落到默认），智能体都该知道。
func Signature(st State, profileID uint, p Profile) string {
	if !st.Ever {
		return ""
	}
	h := crc32.ChecksumIEEE([]byte(p.Name + "\x00" + p.Level + "\x00" + p.Rules))
	return fmt.Sprintf("%s|%s|%d|%08x", st.Mode(), st.Reason, profileID, h)
}

// ---- 严格收尾门（#232 D2；#376 起没有回复窗口，收尾判定与文案在 wrapup.go）----
//
// 「做完所有非搁置任务再结束会话」：开着收尾门的会话，本会话名下只要还有未完成（待办 / 进行中 / 验证中）的任务就不能收尾
// （回执的 wrapup: 行说「还不能收尾」，stop hook 在智能体结束一轮时追问）；做不下去、要等用户拍板的置「评审」（#325），
// 等外部证据 / 决定先不做的置「暂缓」（必须写明怎么回来，#424），决定不做了的置「已废弃」（写结论），它们不挡收尾。
// 谁的任务算「本会话名下」由存储层按指派关系判定（见 store.gateTasks），这里只管文案与数据形状。

// GateListMax 是回执里最多逐个点名的未完成任务数；更多的只给总数，避免一个积压很多的会话把每条回执撑得很长。
const GateListMax = 8

// GateViewMax 是 Web 界面里最多列出的未完成任务数（界面可以比回执长得多）。
const GateViewMax = 20

// GateTask 是挡着收尾的一个任务。
type GateTask struct {
	// ID 是任务的全局主键（REST 用，Web 上的「暂缓」快捷按钮要它）；回执里只用 Seq（#12）。
	ID    uint   `json:"id"`
	Seq   int    `json:"seq"`
	State string `json:"state"`
	Title string `json:"title"`
}

// GateNames 把挡着收尾的任务写成「#12 #15 #18 等共 11 个」：最多点名 GateListMax 个，其余只给总数。
// total 是未完成任务总数（≥ len(tasks)）；tasks 为空时返回空串。
func GateNames(tasks []GateTask, total int) string {
	n := len(tasks)
	if n > GateListMax {
		n = GateListMax
	}
	if n == 0 {
		return ""
	}
	parts := make([]string, 0, n)
	for _, t := range tasks[:n] {
		parts = append(parts, fmt.Sprintf("#%d", t.Seq))
	}
	out := strings.Join(parts, " ")
	if total > n {
		out += fmt.Sprintf(" 等共 %d 个", total)
	}
	return out
}

// ShelveNote 是「评审 / 暂缓要写明缘由」的软提醒正文（不含任务编号）：回执 tasks: 行与 task_board overview 共用同一句话。
const ShelveNote = "等用户拍板的先发确认卡（async_ask），进展里写 Q<N>；等别的条件写明等什么、预计何时"

// ShelveMarker 是回执 tasks: 行末尾的软提醒：刚置「评审」或「暂缓」、进展里却没写在等哪张确认卡 / 等什么的任务。
// 没有这样的任务时返回空串。
func ShelveMarker(tasks []GateTask, total int) string {
	if total <= 0 || len(tasks) == 0 {
		return ""
	}
	return fmt.Sprintf(" ｜ 评审 / 暂缓未写缘由 %s（%s）", GateNames(tasks, total), ShelveNote)
}

// ---- 评审：球在用户手里（#325）----
//
// 「评审」是等用户评审 / 拍板的任务（方案待批、结果待验收、要用户在场的操作）。它和暂缓一样不挡收尾，
// 所以要靠「一直被点名」来防止没人再看：回执 tasks: 行写出有几项、最久几天没人动，概览里单独列出，
// 超过 ReviewStaleAfter 没人动就警告智能体在汇报里点名一次或发确认卡催一下。

// ReviewStaleAfter 是评审任务「久未处理」的门槛：超过它，概览会警告、回执会提醒点名。
const ReviewStaleAfter = 72 * time.Hour

// ReviewTask 是评审中的一个任务；Idle 是它多久没人动过（距最近一次更新）。
type ReviewTask struct {
	ID    uint          `json:"id"`
	Seq   int           `json:"seq"`
	Title string        `json:"title"`
	Idle  time.Duration `json:"-"`
}

// FormatIdle 把闲置时长写成「5 天」「7 小时」「20 分钟」。
func FormatIdle(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%d 天", int(d/(24*time.Hour)))
	case d >= time.Hour:
		return fmt.Sprintf("%d 小时", int(d/time.Hour))
	case d >= time.Minute:
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	}
	return "不到 1 分钟"
}

// ReviewNames 把评审任务写成「#324 #69 等共 6 个」：最多点名 GateListMax 个，其余只给总数。
func ReviewNames(items []ReviewTask, total int) string {
	n := len(items)
	if n > GateListMax {
		n = GateListMax
	}
	if n == 0 {
		return ""
	}
	parts := make([]string, 0, n)
	for _, it := range items[:n] {
		parts = append(parts, fmt.Sprintf("#%d", it.Seq))
	}
	out := strings.Join(parts, " ")
	if total > n {
		out += fmt.Sprintf(" 等共 %d 个", total)
	}
	return out
}

// ReviewMarker 是回执 tasks: 行里的评审提示：有几项在等用户、点名前几个、最久几天没人动；
// 最久的超过 ReviewStaleAfter 时再提醒在汇报里点名一次或发确认卡催一下。没有评审任务时返回空串。
// longest 是全部评审任务里最久的闲置时长（不只是被点名的那几个）。
func ReviewMarker(items []ReviewTask, total int, longest time.Duration) string {
	if total <= 0 || len(items) == 0 {
		return ""
	}
	detail := ReviewNames(items, total)
	if longest >= time.Hour {
		detail += "，最久 " + FormatIdle(longest) + "没动"
	}
	out := fmt.Sprintf(" ｜ 评审 %d 项等用户（%s）", total, detail)
	if longest >= ReviewStaleAfter {
		out += "：已超 3 天，汇报里点名一次或发确认卡催一下"
	}
	return out
}

// AnsweredTask 是「反向」软提醒里的一项：确认卡已经答复，挂着它的任务却还在评审 / 暂缓、答复之后没人动过它。
type AnsweredTask struct {
	Seq   int    `json:"seq"`   // 任务编号（#12）
	Title string `json:"title"` // 任务标题
	Ref   string `json:"ref"`   // 已答复的确认卡（Q89）
}

// AnsweredNote 是「确认卡已答复、任务还在评审 / 暂缓」的软提醒正文（不含编号）：回执 tasks: 行与 task_board overview 共用。
const AnsweredNote = "答复已在收件箱 / 确认项里：按答复接着做并置进行中，或在进展里写明为什么仍要评审 / 暂缓"

// AnsweredNames 把这类任务写成「Q89→#164 Q90→#170 等共 5 个」：最多点名 GateListMax 个，其余只给总数。
func AnsweredNames(items []AnsweredTask, total int) string {
	n := len(items)
	if n > GateListMax {
		n = GateListMax
	}
	if n == 0 {
		return ""
	}
	parts := make([]string, 0, n)
	for _, it := range items[:n] {
		parts = append(parts, fmt.Sprintf("%s→#%d", it.Ref, it.Seq))
	}
	out := strings.Join(parts, " ")
	if total > n {
		out += fmt.Sprintf(" 等共 %d 个", total)
	}
	return out
}

// AnsweredMarker 是回执 tasks: 行末尾的反向软提醒：用户已经答复了确认卡，挂着它的任务却还停在「评审」或「暂缓」。
// 它防的是答复被漏处理（上下文被压缩、收件箱已读已确认却没接着做）；没有这样的任务时返回空串。
func AnsweredMarker(items []AnsweredTask, total int) string {
	if total <= 0 || len(items) == 0 {
		return ""
	}
	return fmt.Sprintf(" ｜ 确认卡已答复、任务还在评审 / 暂缓 %s（%s）", AnsweredNames(items, total), AnsweredNote)
}
