package asyncmode

import (
	"fmt"
	"strings"
	"time"
)

// ---- 追踪块（#330 R1，据 idcm-core 的问卷）----
//
// 智能体是「拉取式」的：服务端没法把消息推给它，只能在它下一次调用任何 RelayMesh 工具时让它一定看得到。
// 追踪块就是这样一组服务端算好、随回执送达的短行（track: 开头），回答四件事：
//   - 我名下进行中 / 验证中的任务有没有哪个很久没更新进展（上下文被压缩后，最容易丢的就是「现在做到哪」）；
//   - 有没有任务已逾期 / 临近截止、有没有任务的前置都满足了可以开工（#330 R2：任务的截止 / 不早于 / 前置，由服务端按时间与依赖现算）；
//   - 有没有「父任务还开着、子任务却早已做完 / 只剩一个 / 没人动」的孤儿（状态不会自动前进，也没人提醒）；
//   - 我在等什么、已经等了多久（待答的确认卡；在 inbox 里还有评审任务）。
//
// 全部由现有数据派生，不改库；只在异步会话里出现（同步会话与没配置的工作流回执逐字节不变，INV-2）。
// 每行与整个块都有硬性上限，超出折叠成一句「另有 N 条」，不会反过来撑爆回执。

const (
	// TrackStaleDefault 是进行中 / 验证中的任务「久未更新」的默认门槛；通知偏好里可调。
	TrackStaleDefault = 3 * time.Hour
	// TrackOrphanIdleAfter 是「还有未完成子任务的父任务」多久没人动才算「久没动」。
	TrackOrphanIdleAfter = 24 * time.Hour
	// TrackNameMax 是一行里逐个点名的最大个数；久未更新的任务点名时还带一句截断的进展（恢复锚点）。
	TrackNameMax = 3
	// TrackAnchorRunes 是恢复锚点（进展截断）的字数。
	TrackAnchorRunes = 60
	// TrackTitleRunes 是截止 / 可开工两行里任务标题的字数上限（#330 R2）。
	TrackTitleRunes = 24
	// TrackShelvedWhyRunes 是暂缓行里每个任务那句「恢复条件 / 前置已废弃」的字数上限（#424）。
	TrackShelvedWhyRunes = 20
	// TrackBlockLines 是追踪块的最大行数；TrackLineRunes 是单行的最大字数。
	// 六行：久未更新 / 截止 / 可开工 / 待收口 / 暂缓该看一眼（#424）/ 在等用户。
	TrackBlockLines = 6
	TrackLineRunes  = 320
	// TrackAskStaleAfter 是待答确认卡「等得有点久」的门槛：超过它，追踪行提醒在汇报里点名催一下。
	TrackAskStaleAfter = 24 * time.Hour
)

// TrackPrefix 是追踪行的统一开头。
const TrackPrefix = "track: "

// StaleTask 是一个久未更新的进行中 / 验证中任务；Idle 是距上次更新的时长。
type StaleTask struct {
	Seq      int
	State    string
	Title    string
	Progress string
	Idle     time.Duration
}

// 孤儿父任务的三种形态。
const (
	OrphanAllDone = "all_done" // 子任务全部结束，父任务还开着
	OrphanLastOne = "last_one" // 只剩一个子任务没结束
	OrphanIdle    = "idle"     // 还有未完成子任务，但它们与父任务都很久没人动
)

// OrphanParent 是一个「待收口」的父任务。Total / Done 都不含已废弃的子任务（#424）。
type OrphanParent struct {
	Seq   int
	Title string
	State string
	Kind  string
	Total int // 子任务总数（不含已废弃的）
	Done  int // 其中已完成的个数
	// OpenSeq 只在 OrphanLastOne 时有值：唯一没结束的那个子任务的序号。
	OpenSeq int
	// Idle 只在 OrphanIdle 时有值：未完成子任务与父任务里最近一次更新距今的时长。
	Idle time.Duration
}

// PendingAsk 是一张还在等用户答复的确认卡。
type PendingAsk struct {
	Ref   string // Q229
	Title string
	Risk  string
	Age   time.Duration // 已等多久
}

// DueTask 是一个已逾期或临近截止的任务（#330 R2）；Left 是距截止的时长，小于 0 表示已逾期了这么久。
type DueTask struct {
	Seq   int
	State string
	Title string
	Left  time.Duration
}

// ReadyTask 是一个「可开工」的任务（#330 R2）：待办、设了「不早于」或前置，而且条件都已满足。
type ReadyTask struct {
	Seq   int
	Title string
}

func workStateLabel(state string) string {
	switch state {
	case "shelved":
		return "已搁置"
	case "abandoned":
		return "已废弃"
	case "doing":
		return "进行中"
	case "review":
		return "验证中"
	case "todo":
		return "待办"
	case "user_review":
		return "评审"
	}
	return state
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if max <= 0 || len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// oneLine 把可能带换行的文字压成一行（进展里常有换行，放进追踪行会把它拆成多行）。
func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\u3000", " ")), " ")
}

// StaleText 是「进行中久未更新」那一行的正文（不含 track: 前缀）：点名最久没动的前 TrackNameMax 个，
// 每个带一句截断的进展作为恢复锚点；没有这样的任务时返回空串。after 是生效的门槛，只用于文案。
// total 是总数（≥ len(items)）。
func StaleText(items []StaleTask, total int, after time.Duration) string {
	if total <= 0 || len(items) == 0 {
		return ""
	}
	n := len(items)
	if n > TrackNameMax {
		n = TrackNameMax
	}
	parts := make([]string, 0, n)
	for _, it := range items[:n] {
		p := fmt.Sprintf("#%d %s %s没更新", it.Seq, workStateLabel(it.State), FormatIdle(it.Idle))
		if a := truncateRunes(oneLine(it.Progress), TrackAnchorRunes); a != "" {
			p += "〔现做到：" + a + "〕"
		}
		parts = append(parts, p)
	}
	out := fmt.Sprintf("进行中久未更新（超过 %s）：%s", FormatIdle(after), strings.Join(parts, "；"))
	if total > n {
		out += fmt.Sprintf(" 等共 %d 个", total)
	}
	return out + "——补一句进展（现做到哪、下一步），做不下去的置评审 / 暂缓"
}

// OrphanText 是「父任务待收口」那一行的正文：全部结束 / 只剩一个 / 久没动三种形态各一句，最多点名 TrackNameMax 个。
func OrphanText(items []OrphanParent, total int) string {
	if total <= 0 || len(items) == 0 {
		return ""
	}
	n := len(items)
	if n > TrackNameMax {
		n = TrackNameMax
	}
	parts := make([]string, 0, n)
	for _, it := range items[:n] {
		switch it.Kind {
		case OrphanAllDone:
			switch {
			case it.Total == 0: // 子任务全被废弃（#424）：没有还要做的事了
				parts = append(parts, fmt.Sprintf("#%d 的子任务已全部废弃、自己还是%s", it.Seq, workStateLabel(it.State)))
			case it.Done == it.Total:
				parts = append(parts, fmt.Sprintf("#%d 的 %d 个子任务已全部完成、可以完成父任务（自己还是%s）", it.Seq, it.Total, workStateLabel(it.State)))
			default:
				parts = append(parts, fmt.Sprintf("#%d 的 %d 个子任务已全部结束（完成 %d）、自己还是%s", it.Seq, it.Total, it.Done, workStateLabel(it.State)))
			}
		case OrphanLastOne:
			parts = append(parts, fmt.Sprintf("#%d 只剩 1 个子任务 #%d 没完成（%d/%d）", it.Seq, it.OpenSeq, it.Done, it.Total))
		default:
			parts = append(parts, fmt.Sprintf("#%d 的未完成子任务 %s没人动（%d/%d）", it.Seq, FormatIdle(it.Idle), it.Done, it.Total))
		}
	}
	out := "父任务待收口：" + strings.Join(parts, "；")
	if total > n {
		out += fmt.Sprintf(" 等共 %d 个", total)
	}
	return out + "——该置完成的置完成（不做了就置废弃），或补上还要做的子任务"
}

// FormatDueLeft 把距截止的时长写成「已逾期 2 小时」「还剩 5 小时」；差不到一分钟时写「刚逾期」「即将到期」。
func FormatDueLeft(left time.Duration) string {
	switch {
	case left < 0 && -left < time.Minute:
		return "刚逾期"
	case left < 0:
		return "已逾期 " + FormatIdle(-left)
	case left < time.Minute:
		return "即将到期"
	}
	return "还剩 " + FormatIdle(left)
}

// DueText 是「截止」那一行的正文：点名逾期最久 / 最快到期的前 TrackNameMax 个（编号、状态、标题、距截止多久）；
// 没有这样的任务时返回空串。items 应已按「最紧的在前」排好，total 是总数（≥ len(items)）。
// 承接者不能自己改截止（那是任务本身的设定，归创建者 / 管理 Agent），所以提示里让它在备注里说明、请创建者改期。
func DueText(items []DueTask, total int) string {
	if total <= 0 || len(items) == 0 {
		return ""
	}
	n := len(items)
	if n > TrackNameMax {
		n = TrackNameMax
	}
	parts := make([]string, 0, n)
	for _, it := range items[:n] {
		parts = append(parts, fmt.Sprintf("#%d %s「%s」%s", it.Seq, workStateLabel(it.State), truncateRunes(oneLine(it.Title), TrackTitleRunes), FormatDueLeft(it.Left)))
	}
	out := "截止：" + strings.Join(parts, "；")
	if total > n {
		out += fmt.Sprintf(" 等共 %d 个", total)
	}
	return out + "——先做它；来不及就在备注（note）里写清原因，请创建者 / 管理 Agent 改期"
}

// ReadyText 是「可开工」那一行的正文：前置都已满足 / 已到「不早于」的待办任务，最多点名 TrackNameMax 个；没有时返回空串。
func ReadyText(items []ReadyTask, total int) string {
	if total <= 0 || len(items) == 0 {
		return ""
	}
	n := len(items)
	if n > TrackNameMax {
		n = TrackNameMax
	}
	parts := make([]string, 0, n)
	for _, it := range items[:n] {
		parts = append(parts, fmt.Sprintf("#%d「%s」", it.Seq, truncateRunes(oneLine(it.Title), TrackTitleRunes)))
	}
	out := "可开工（前置都已满足 / 已到点）：" + strings.Join(parts, "；")
	if total > n {
		out += fmt.Sprintf(" 等共 %d 个", total)
	}
	return out + "——可以开始了（开工就置进行中）"
}

// ShelvedTask 是暂缓任务里值得看一眼的一条（#424）。Why 是一句话说明：可恢复时是文字恢复条件（可空），
// 该复评时是文字恢复条件，或「前置 #N 已废弃」（前置被废弃的暂缓任务永远等不到条件，必须有人处理）。Idle 是距上次更新的时长。
type ShelvedTask struct {
	Seq   int
	Title string
	Why   string
	Idle  time.Duration
}

// shelvedNames 把暂缓任务写成「#12「标题」〔恢复条件〕、#14「标题」」：最多点名 TrackNameMax 个，超出写「等共 N 个」。
func shelvedNames(items []ShelvedTask, total int) string {
	n := len(items)
	if n > TrackNameMax {
		n = TrackNameMax
	}
	parts := make([]string, 0, n)
	for _, it := range items[:n] {
		p := fmt.Sprintf("#%d「%s」", it.Seq, truncateRunes(oneLine(it.Title), TrackTitleRunes))
		if w := truncateRunes(oneLine(it.Why), TrackShelvedWhyRunes); w != "" {
			p += "〔" + w + "〕"
		}
		parts = append(parts, p)
	}
	out := strings.Join(parts, "、")
	if total > n {
		out += fmt.Sprintf(" 等共 %d 个", total)
	}
	return out
}

// ShelvedText 是「暂缓任务该看一眼」那一行的正文（#424）：可恢复（前置都已满足 / 已到「不早于」）与该复评
// （只有文字条件、超过 reviewAfterDays 天没人动；或前置已被废弃）各点名前 TrackNameMax 个；两样都没有时返回空串。
// 暂缓任务的文字恢复条件没人替你盯，所以放久了要有人再看一眼：条件还在就留着，不在了就恢复，不会回来就废弃。
func ShelvedText(recoverable []ShelvedTask, recoverTotal int, review []ShelvedTask, reviewTotal int, reviewAfterDays int) string {
	var parts []string
	if recoverTotal > 0 && len(recoverable) > 0 {
		parts = append(parts, "可恢复（前置都已满足 / 已到点）："+shelvedNames(recoverable, recoverTotal))
	}
	if reviewTotal > 0 && len(review) > 0 {
		parts = append(parts, fmt.Sprintf("该复评（只有文字条件且超过 %d 天没动，或前置已废弃）：%s", reviewAfterDays, shelvedNames(review, reviewTotal)))
	}
	if len(parts) == 0 {
		return ""
	}
	return "暂缓任务该看一眼：" + strings.Join(parts, "；") + "——能做的置回待办 / 进行中，条件不会再来的置废弃（abandoned，写结论）"
}

// AskNames 把待答确认卡写成「Q229（已等 12 分钟）、Q232（L2，已等 3 分钟）」：最多点名 TrackNameMax+1 个。
func AskNames(items []PendingAsk, total int) string {
	n := len(items)
	if n > TrackNameMax+1 {
		n = TrackNameMax + 1
	}
	if n == 0 {
		return ""
	}
	parts := make([]string, 0, n)
	for _, it := range items[:n] {
		tag := "已等 " + FormatIdle(it.Age)
		if it.Risk == "L2" {
			tag = "L2，" + tag
		}
		parts = append(parts, fmt.Sprintf("%s（%s）", it.Ref, tag))
	}
	out := strings.Join(parts, "、")
	if total > n {
		out += fmt.Sprintf(" 等共 %d 张", total)
	}
	return out
}

// WaitingText 是「在等用户」那一行的正文：待答确认卡（编号 + 已等多久），以及——在 inbox 里——评审任务。
// 反馈回执的 tasks: 行已经点名评审任务，所以调用方在回执里传空的 reviews，避免重复。两样都没有时返回空串。
// asks 的 longest 是全部待答卡里最久的等待时长（不只是被点名的）；超过 TrackAskStaleAfter 时提醒在汇报里点名催一下。
func WaitingText(asks []PendingAsk, askTotal int, askLongest time.Duration, reviews []ReviewTask, reviewTotal int, reviewLongest time.Duration) string {
	var parts []string
	if askTotal > 0 && len(asks) > 0 {
		parts = append(parts, "确认卡 "+AskNames(asks, askTotal))
	}
	if reviewTotal > 0 && len(reviews) > 0 {
		p := "评审任务 " + ReviewNames(reviews, reviewTotal)
		if reviewLongest >= time.Hour {
			p += "（最久 " + FormatIdle(reviewLongest) + "没动）"
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return ""
	}
	out := "在等用户：" + strings.Join(parts, "；")
	if askLongest >= TrackAskStaleAfter {
		out += "——最久一张已等 " + FormatIdle(askLongest) + "，下次汇报里点名催一下"
	}
	return out
}

// TrackLine 给正文加上 track: 前缀；正文为空时返回空串。
func TrackLine(body string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return ""
	}
	return TrackPrefix + body
}

// TrackBlock 把若干追踪行整理成最终的块：丢掉空行、每行截断到 TrackLineRunes、整块不超过 TrackBlockLines 行
// （超出的折叠成最后一句「另有 N 条」）。没有任何行时返回 nil。
func TrackBlock(lines []string) []string {
	var out []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		out = append(out, truncateRunes(l, TrackLineRunes))
	}
	if len(out) > TrackBlockLines {
		extra := len(out) - (TrackBlockLines - 1)
		out = append(out[:TrackBlockLines-1], TrackLine(fmt.Sprintf("另有 %d 条追踪提示未列出（task_board overview 查看）", extra)))
	}
	return out
}
