package asyncmode

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// ---- 收尾判定（#376，取代回复窗口）----
//
// 回复窗口（#123）按「时间」决定什么时候收尾：智能体每发一条新消息窗口加几分钟，任务清零后还要等窗口走完，
// 收尾与任务的事实脱钩，还逼着智能体为等回复而空等（用户 #19949 第 4 点）。现在收尾只看事实：
// 本会话没有挡着收尾的任务、收件箱没有未读、确认卡的答复都已接上，就「可以收尾」，发最终汇报即可结束，不再等任何计时。
//
// 这一份判定同时供三处使用，口径只在这里：
//   - 回执里的 wrapup: 行（WrapupLine）；
//   - stop hook 在智能体准备结束一轮时的追问（PlanStopFollowup）——这是堵住「智能体不再调用工具、直接结束」的关键，
//     回执文字只有在它调用 RelayMesh 工具时才看得到；
//   - Web 的收尾门徽标与弹层（REST 的 wrapup 对象）。

// 追问轮数：stop hook 每次被问到（loop_count = 已追问过几次）由服务端决定还要不要再拦一次。
const (
	// StopRoundsPending 是还有「要做完才能收尾」的事（未完成任务、没接上的答复）时最多追问的轮数；第二轮是最后一次提醒。
	StopRoundsPending = 2
	// StopRoundsInbox 是只有收件箱未读时最多追问的轮数：读一下就行，不需要第二次。
	StopRoundsInbox = 1
)

// StopListMax 是追问文案里最多逐个写出标题的任务数（回执只点名编号，追问要让智能体一眼知道做什么）。
const StopListMax = 5

// stopTitleRunes 是追问文案里每个任务标题最多保留的字数。
const stopTitleRunes = 24

// WrapupState 是收尾判定的三种结论。
type WrapupState string

const (
	// WrapupReady 没有任何东西挡着：任务清零（或收尾门关着）、收件箱已读完、答复都已接上。
	WrapupReady WrapupState = "ready"
	// WrapupBlocked 还有东西挡着：收件箱有未读、有未完成任务、有答复没接上。
	WrapupBlocked WrapupState = "blocked"
	// WrapupReleased 可以收尾，但这是用户「本次放行」（或收尾门查询出错）的结果：未完成的任务并没有清零。
	WrapupReleased WrapupState = "released"
)

// Wrapup 是此刻「能不能收尾」的全部事实。字段全由存储层读出，这里只管判定与文案。
type Wrapup struct {
	// Strict 表示这个会话的收尾门开着（用户没有关掉）。门关着时未完成任务与答复未接都不挡收尾，只剩收件箱未读。
	Strict bool
	// Tasks 是挡着收尾的任务（Strict 时有值，至多 GateViewMax 个、按编号升序）；Total 是总数（≥ len(Tasks)）。
	// 被放行后这两项仍如实给出（界面要显示「放行中，仍有 N 个未完成」），只是不再挡收尾。
	Tasks []GateTask
	Total int
	// Released 表示用户点了「本次放行」：允许带着未完成的任务（与没接上的答复）收尾。
	Released bool
	// QueryFailed 表示收尾门的任务查询出错：按放行处理（宁可放行也不把会话钉死），但要如实说出来，别让人以为是真的清零了。
	QueryFailed bool
	// Unread 是收件箱里还没读到的条数（追加指令 + 确认项答复 + 分支消息），UnreadAnswers 是其中确认项答复的条数。
	Unread        int
	UnreadAnswers int
	// Answered 是「确认卡已答复、挂着它的任务却还停在评审 / 暂缓、答复后没人动过」的任务（至多 GateListMax 个），
	// AnsweredTotal 是总数。它防的是答复被漏处理；门开着时算挡着收尾的一类。
	Answered      []AnsweredTask
	AnsweredTotal int
}

// TaskBlockers 是挡着收尾的未完成任务数：收尾门关着、被放行、查询出错时都是 0。
func (w Wrapup) TaskBlockers() int {
	if !w.Strict || w.Released || w.QueryFailed || w.Total < 0 {
		return 0
	}
	return w.Total
}

// AnswerBlockers 是挡着收尾的「答复没接上」数：收尾门关着、被放行时是 0（门关着时它只是 tasks: 行里的软提醒）。
func (w Wrapup) AnswerBlockers() int {
	if !w.Strict || w.Released || w.AnsweredTotal < 0 {
		return 0
	}
	return w.AnsweredTotal
}

// Pending 是「要做完事情才能收尾」的那一类阻塞数（未完成任务 + 答复没接上）；收件箱未读另算，读一下就行。
func (w Wrapup) Pending() int { return w.TaskBlockers() + w.AnswerBlockers() }

// Waived 是被放行（或查询出错按放行处理）而没有挡着收尾的未完成项数：界面要告诉用户「放行中，仍有 N 个」。
func (w Wrapup) Waived() int {
	if !w.Strict {
		return 0
	}
	if w.Released {
		return maxInt(w.Total, 0) + maxInt(w.AnsweredTotal, 0)
	}
	return 0
}

// State 给出结论：有阻塞 = blocked；没有阻塞、但是靠放行 / 查询出错才没有 = released；其余 = ready。
func (w Wrapup) State() WrapupState {
	switch {
	case w.Unread > 0 || w.Pending() > 0:
		return WrapupBlocked
	case w.Waived() > 0 || (w.Strict && w.QueryFailed):
		return WrapupReleased
	default:
		return WrapupReady
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// unreadLabel 把未读数写成「2 条未读」「3 条未读（含 1 条确认卡答复）」。
func unreadLabel(unread, answers int) string {
	if answers > 0 && answers <= unread {
		return fmt.Sprintf("%d 条未读（含 %d 条确认卡答复）", unread, answers)
	}
	return fmt.Sprintf("%d 条未读", unread)
}

// WrapupLine 是回执里的 wrapup: 行：一眼说清「现在能不能收尾、为什么」。同一个函数的结论也是 stop hook 追问的依据。
// 只在异步生效的会话里出现；同步会话的回执不含这一行（由调用方保证）。
func WrapupLine(w Wrapup) string {
	switch w.State() {
	case WrapupBlocked:
		var parts []string
		if w.Unread > 0 {
			parts = append(parts, fmt.Sprintf("收件箱 %s（先 workflow_context action:\"inbox\" 读完）", unreadLabel(w.Unread, w.UnreadAnswers)))
		}
		if n := w.TaskBlockers(); n > 0 {
			parts = append(parts, fmt.Sprintf("%d 个未完成任务挡着%s：做完置完成，要等用户拍板的先发确认卡（async_ask）再置「评审」并写明 Q<N>，决定先不做、或有明确外部等待条件（时间 / 外部事件）的置「暂缓」并写明恢复条件（resume_when / blocked_by / not_before 至少一项），决定不做了的置「已废弃」并写结论", n, parens(GateNames(w.Tasks, n))))
		}
		if n := w.AnswerBlockers(); n > 0 {
			parts = append(parts, fmt.Sprintf("确认卡已答复、任务还在评审 / 暂缓%s（%s）", spaced(AnsweredNames(w.Answered, n)), AnsweredNote))
		}
		return "wrapup: 还不能收尾——" + strings.Join(parts, "；") + "。处理完再收尾，不用为等回复而停下来。"
	case WrapupReleased:
		if w.QueryFailed && w.Waived() == 0 {
			return "wrapup: 可以收尾——这次没能查到收尾门的任务（按放行处理）、收件箱已读完；手头确有没做完的事就先做完，再发最终汇报并结束本轮。"
		}
		return fmt.Sprintf("wrapup: 可以收尾——用户已「本次放行」，仍有 %d 个未完成项%s保持原样；发最终汇报并结束本轮，不必再等用户回复。", w.Waived(), parens(waivedNames(w)))
	default:
		if !w.Strict {
			return "wrapup: 可以收尾——收件箱已读完（本会话的严格收尾门关着，未完成的任务不挡收尾）。发最终汇报（interactive_feedback，wait:false）并结束本轮，不必再等用户回复。"
		}
		return "wrapup: 可以收尾——没有挡着收尾的任务、收件箱已读完。发最终汇报（interactive_feedback，wait:false）并结束本轮，不必再等用户回复。"
	}
}

// parens 把名单包进全角括号；名单为空（查名单失败、只剩个数）时返回空串，免得写出「（）」。
func parens(names string) string {
	if names == "" {
		return ""
	}
	return "（" + names + "）"
}

// spaced 在名单前补一个空格；名单为空时返回空串。
func spaced(names string) string {
	if names == "" {
		return ""
	}
	return " " + names
}

// waivedNames 写出被放行的那些项：先是任务 #12 #15，再是答复没接上的 Q89→#164。
func waivedNames(w Wrapup) string {
	var parts []string
	if w.Strict && w.Total > 0 {
		parts = append(parts, GateNames(w.Tasks, w.Total))
	}
	if w.AnsweredTotal > 0 {
		parts = append(parts, AnsweredNames(w.Answered, w.AnsweredTotal))
	}
	return strings.Join(parts, " ")
}

// ---- stop hook 追问 ----

// StopFollowup 是 stop hook 这一次的追问结果。
type StopFollowup struct {
	// Message 是要交还给编辑器、作为下一条用户消息自动提交的追问文案；空 = 不追问，放行。
	Message string `json:"message"`
	// Round 是这一轮的序号（从 1 起，= loop_count + 1）；MaxRounds 是这类阻塞最多追问几轮。
	Round     int `json:"round"`
	MaxRounds int `json:"max_rounds"`
	// Reason 是追问的原因：inbox（只有未读）/ pending（有没做完的事）/ both。没有阻塞时为空。
	Reason string `json:"reason,omitempty"`
	// Exhausted 表示轮数用完、「没做完的事」仍在：这次放行了，调用方要留一条可见的记录（带着未完成任务结束）。
	// 只有一类阻塞会让它为真：Pending() > 0。仅收件箱未读时放行不算失败，不记。
	Exhausted bool `json:"exhausted,omitempty"`
}

// PlanStopFollowup 决定 stop hook 此刻要不要再拦一次。loopCount 是编辑器报告的「已追问过几次」（缺省按 0）。
// inboxText 是收件箱未读的追问文案（由 mcp 层按未读类型写好，包含读取命令）；没有未读时可以传空。
//
// 规则：有「要做完才能收尾」的事 → 最多 StopRoundsPending 轮（第二轮是最后一次提醒）；只有收件箱未读 → StopRoundsInbox 轮；
// 两者都有 → 按前者算，文案先说收件箱再说任务；什么都没有 → 不拦。轮数用完仍有「没做完的事」就放行并标 Exhausted。
func PlanStopFollowup(w Wrapup, loopCount int, inboxText string) StopFollowup {
	if loopCount < 0 {
		loopCount = 0
	}
	pending := w.Pending()
	inbox := w.Unread > 0
	f := StopFollowup{Round: loopCount + 1}
	switch {
	case pending > 0 && inbox:
		f.Reason = "both"
	case pending > 0:
		f.Reason = "pending"
	case inbox:
		f.Reason = "inbox"
	default:
		f.MaxRounds = StopRoundsInbox
		return f
	}
	f.MaxRounds = StopRoundsInbox
	if pending > 0 {
		f.MaxRounds = StopRoundsPending
	}
	if f.Round > f.MaxRounds {
		f.Exhausted = pending > 0
		return f
	}
	var msg []string
	if inbox && strings.TrimSpace(inboxText) != "" {
		msg = append(msg, strings.TrimSpace(inboxText))
	}
	if pending > 0 {
		msg = append(msg, stopPendingText(w, f.Round, f.MaxRounds, inbox))
	}
	f.Message = strings.Join(msg, "\n")
	return f
}

// stopTaskList 把挡着收尾的任务写成「#12 进行中「标题」、#15 待办「标题」」：最多 StopListMax 个，其余只给总数。
func stopTaskList(tasks []GateTask, total int) string {
	n := len(tasks)
	if n > StopListMax {
		n = StopListMax
	}
	if n == 0 {
		return ""
	}
	parts := make([]string, 0, n)
	for _, t := range tasks[:n] {
		parts = append(parts, fmt.Sprintf("#%d %s「%s」", t.Seq, gateStateLabel(t.State), trimRunes(t.Title, stopTitleRunes)))
	}
	out := strings.Join(parts, "、")
	if total > n {
		out += fmt.Sprintf(" 等共 %d 个", total)
	}
	return out
}

// gateStateLabel 是挡着收尾的三种任务状态的中文名。
func gateStateLabel(state string) string {
	switch state {
	case "todo":
		return "待办"
	case "doing":
		return "进行中"
	case "review":
		return "验证中"
	}
	return state
}

// trimRunes 按字数截断，超出加省略号。
func trimRunes(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// stopPendingText 是「还有没做完的事」的追问文案：第 1 轮说清楚做什么，最后一轮明说「这是最后一次、之后用户会看到」。
// mixed 为真表示前面已经写了收件箱未读的追问，这一段接在后面。
func stopPendingText(w Wrapup, round, max int, mixed bool) string {
	var what []string
	if n := w.TaskBlockers(); n > 0 {
		what = append(what, fmt.Sprintf("本会话还有 %d 个未完成任务挡着收尾%s", n, parens(stopTaskList(w.Tasks, n))))
	}
	if n := w.AnswerBlockers(); n > 0 {
		what = append(what, fmt.Sprintf("确认卡已答复、任务还停在评审 / 暂缓%s（%s）", spaced(AnsweredNames(w.Answered, n)), AnsweredNote))
	}
	body := strings.Join(what, "；")
	last := round >= max
	switch {
	case last:
		return fmt.Sprintf("最后一次提醒：%s。确实做不下去（缺信息、等外部条件），就把它们置「评审」（先发确认卡、进展里写明 Q<N>）、「暂缓」（写明恢复条件）或「已废弃」（写结论），再发最终汇报收尾；这次之后不会再追问，用户会在网页上看到你是带着没做完的事结束的。", body)
	case mixed:
		return fmt.Sprintf("另外，%s。读完收件箱后继续做完并置「完成」；必须等用户拍板的，先发确认卡（async_ask）再置「评审」并写明在等 Q<N>；等外部条件或决定先不做的置「暂缓」并写明恢复条件（resume_when 等）；决定不做了的置「已废弃」并写结论。", body)
	default:
		return fmt.Sprintf("在你准备结束这一轮之前：%s。请继续做完并置「完成」；必须等用户拍板的，先发确认卡（async_ask）再置「评审」并写明在等 Q<N>；等外部条件或决定先不做的置「暂缓」并写明恢复条件（resume_when 等）；决定不做了的置「已废弃」并写结论。都处理好再发最终汇报。", body)
	}
}
