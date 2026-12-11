package capsule

import (
	"fmt"
	"strings"
	"time"
)

// LinePrefix 是给智能体的提醒行的统一开头（与 track: / board: 一样放在回执头里）。
const LinePrefix = "capsule: "

// LineMaxRunes 是 capsule: 行的字数上限：它只是一行软提示，不能反过来撑爆回执。
const LineMaxRunes = 320

const saveHint = `请在合适的节点调用 workflow_context(action: "checkpoint_save") 保存`

func truncateRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if max <= 0 || len(r) <= max {
		return string(r)
	}
	return string(r[:max-1]) + "…"
}

// shortTags 把触发理由写成括号里的短标签：间隔类理由与开头的「已 N 没更新」重复，不再列出；轮次总是带上实际轮数。
func shortTags(f Facts, d Decision) []string {
	var tags []string
	switch {
	case f.TurnsSince > 0:
		tag := fmt.Sprintf("已汇报 %d 轮", f.TurnsSince)
		if f.HasCapsule {
			tag = fmt.Sprintf("自保存起 %d 轮", f.TurnsSince)
		}
		// 轮数里有主会话 ↔ 分支互发的消息时点明（#404）：用户看到「3 轮」却只记得汇报过 1 次时，知道另外两轮是哪来的。
		if f.BranchTurns > 0 {
			tag += fmt.Sprintf("，其中主分消息 %d 条", f.BranchTurns)
		}
		tags = append(tags, tag)
	case f.AgentActive:
		// 一轮汇报都没有、但 Agent 仍在干活（靠 chat / 分支消息 / 后台运行）：说清「为什么现在提醒」而不是只剩一个时长（#404）。
		tags = append(tags, "智能体仍在干活、没有新汇报")
	}
	for _, r := range d.Reasons {
		switch r.Rule {
		case RuleFixed:
			tags = append(tags, strings.SplitN(strings.TrimPrefix(r.Text, "已过"), "，", 2)[0])
		case RuleEventAnchor:
			tags = append(tags, "交付锚点已变")
		case RuleEventPhase:
			tags = append(tags, "阶段已切换")
		}
	}
	return tags
}

// spanLead 把时长接在「已」「在」这类字后面：带单位的数字前补一个空格（「已 3 小时没更新」），
// 不到一分钟时直接贴上（「已不到 1 分钟没更新」，而不是「已 不到 1 分钟没更新」——后者读着别扭）。
func spanLead(d time.Duration) string {
	s := FormatSpan(d)
	if strings.HasPrefix(s, "不到") {
		return s
	}
	return " " + s
}

// subject 是提醒句子的开头：「恢复胶囊 r12 已 3 小时没更新」或「这个会话还没有恢复胶囊」。
func subject(f Facts, now time.Time) string {
	if f.HasCapsule {
		return fmt.Sprintf("恢复胶囊 r%d 已%s没更新", f.Revision, spanLead(now.Sub(f.SavedAt)))
	}
	if !f.FirstActivityAt.IsZero() {
		return fmt.Sprintf("这个会话还没有恢复胶囊（首次汇报在%s前）", spanLead(now.Sub(f.FirstActivityAt)))
	}
	return "这个会话还没有恢复胶囊"
}

// AgentText 是给智能体的 capsule: 行正文（不含前缀）：一句话说清「现状 + 为什么现在提醒 + 该做什么」。
func AgentText(f Facts, d Decision, now time.Time) string {
	var b strings.Builder
	b.WriteString(subject(f, now))
	if tags := shortTags(f, d); len(tags) > 0 {
		b.WriteString("（" + strings.Join(tags, "；") + "）")
	}
	b.WriteString("——" + saveHint)
	if f.HasCapsule {
		b.WriteString("一份新的；")
	} else {
		b.WriteString("第一份；")
	}
	b.WriteString("保存后本提示自动消失")
	return truncateRunes(b.String(), LineMaxRunes)
}

// Line 给正文加上 capsule: 前缀；正文为空时返回空串。
func Line(body string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return ""
	}
	return LinePrefix + body
}

// UserText 是网页黄条与 ntfy 推送的正文：同样先说现状与原因，再问要不要提醒智能体。
func UserText(f Facts, d Decision, now time.Time) string {
	var b strings.Builder
	b.WriteString(subject(f, now))
	if tags := shortTags(f, d); len(tags) > 0 {
		b.WriteString("（" + strings.Join(tags, "；") + "）")
	}
	b.WriteString("。要提醒智能体存一份吗？")
	return truncateRunes(b.String(), LineMaxRunes)
}

// NudgeText 是黄条上「提醒智能体」一键发出的追加指令（以用户的名义放进收件箱）。
func NudgeText(f Facts, now time.Time) string {
	var cur string
	if f.HasCapsule {
		cur = fmt.Sprintf("当前最新是 r%d，已%s没更新", f.Revision, spanLead(now.Sub(f.SavedAt)))
	} else {
		cur = "这个会话还没有恢复胶囊"
	}
	return fmt.Sprintf("【恢复胶囊提醒】%s。%s一份（基准照常写：task_revision / report_sequence / feedback_sequence / git_commit）；保存完不用特意回复。",
		cur, saveHint)
}
