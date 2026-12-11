package capsule

import (
	"fmt"
	"time"
)

// Facts 是判定需要的、由存储层现算的事实（每个工作流一份）。判定本身不查库、不看时钟，所以可以用表驱动单测钉住。
type Facts struct {
	// HasCapsule 为假表示这个工作流从没保存过恢复胶囊。
	HasCapsule bool `json:"has_capsule"`
	// Revision 与 SavedAt 是最近一份胶囊的版本与保存时间（HasCapsule 为真时有值）。
	Revision int       `json:"revision,omitempty"`
	SavedAt  time.Time `json:"saved_at,omitzero"`
	// FirstActivityAt 是这个工作流最早一次汇报 / 交互的时间：还没有胶囊时，它就是「距上一次保存」的起点。零值 = 一次活动都没有。
	FirstActivityAt time.Time `json:"first_activity_at,omitzero"`
	// TurnsSince 是自基线（有胶囊取保存时间，没有取最早活动）以来的汇报 / 交互轮数；包含不阻塞的进度气泡，
	// 也包含 BranchTurns（本工作流自己发出的主会话 ↔ 分支消息，#404）。
	TurnsSince int `json:"turns_since"`
	// BranchTurns 是 TurnsSince 里「主会话 ↔ 分支互发的消息」的那一部分（只数本工作流自己发出去的、基线之后的条数；收到的不算）。
	// 单列出来只为文案与诊断能把「汇报」与「主分互动」分开说；判定一律看 TurnsSince。
	BranchTurns int `json:"branch_turns,omitempty"`
	// AgentActive 为真表示基线之后（有胶囊时要晚于保存时间 EventSettle，免得保存动作自己的动静被算成新活动）这个工作流的 Agent 仍有
	// hook / MCP 动静——哪怕一轮汇报都没有（靠 chat、分支消息、任务板干活，或 Hub 发起的非交互运行，#404）。
	// 它只负责把「无新进展」改成「有活动」，让间隔 / 定点 / 事件规则照常检查；「轮数」规则仍只看 TurnsSince。
	AgentActive bool `json:"agent_active,omitempty"`
	// AnchorMoved 为真表示胶囊保存之后交付锚点（commit）又变了（与 checkpoint_verify 同源）；AnchorFrom / AnchorTo 只用于文案。
	AnchorMoved bool   `json:"anchor_moved,omitempty"`
	AnchorFrom  string `json:"anchor_from,omitempty"`
	AnchorTo    string `json:"anchor_to,omitempty"`
	// PhaseSwitched 为真表示胶囊保存之后工作流的阶段切换过（讨论 / 方案 / 开发）；PhaseFrom 是最近一次切换之前的阶段（可能为空），PhaseTo 是现在的阶段。
	// 只用于文案；判定只看 PhaseSwitched。
	PhaseSwitched bool   `json:"phase_switched,omitempty"`
	PhaseFrom     string `json:"phase_from,omitempty"`
	PhaseTo       string `json:"phase_to,omitempty"`
}

// Baseline 是「距上一次保存」的起点：有胶囊取保存时间，没有取最早一次活动；都没有返回零值。
func (f Facts) Baseline() time.Time {
	if f.HasCapsule {
		return f.SavedAt
	}
	return f.FirstActivityAt
}

// State 是每个工作流的提醒状态（Tracker 管理）。零值 = 从没提醒过。
type State struct {
	// AgentAt 是最近一次给智能体出 capsule: 行的时间；NtfyAt 是最近一次 ntfy 推送的时间。两个渠道各算各的冷却。
	AgentAt time.Time `json:"agent_at,omitzero"`
	NtfyAt  time.Time `json:"ntfy_at,omitzero"`
	// SnoozeUntil 之前这个工作流的所有渠道都不提醒（「稍后提醒 / 今天不再提醒」，也是「已提醒智能体」之后的静默期）。
	SnoozeUntil time.Time `json:"snooze_until,omitzero"`
}

// Status 是胶囊相对「该不该提醒」的状态。
type Status string

const (
	StatusOff   Status = "off"   // 总开关关着
	StatusIdle  Status = "idle"  // 自上次保存以来智能体没有活动：没有新进展要保存
	StatusFresh Status = "fresh" // 有活动，但还没到点
	StatusDue   Status = "due"   // 到点了（有没有真的提醒，还要看 Hold 与冷却）
)

// Hold 是「到点了但现在不出声」的原因。
type Hold string

const (
	HoldNone    Hold = ""
	HoldSnooze  Hold = "snoozed"        // 稍后提醒 / 今天不再提醒 / 刚提醒过智能体
	HoldWeekday Hold = "weekday"        // 今天不在生效的星期里
	HoldWindow  Hold = "outside_window" // 不在生效时段里
)

// 触发规则的名字（Reason.Rule）。
const (
	RuleInterval    = "interval"
	RuleTurns       = "turns"
	RuleFixed       = "fixed"
	RuleEventAnchor = "event_anchor"
	RuleEventPhase  = "event_phase"
)

// Reason 是一条触发理由：Rule 是规则名，Text 是一句人话（已含具体数字）。
type Reason struct {
	Rule string `json:"rule"`
	Text string `json:"text"`
}

// Decision 是一次判定的结果。
type Decision struct {
	Status  Status   `json:"status"`
	Reasons []Reason `json:"reasons,omitempty"`
	Hold    Hold     `json:"hold,omitempty"`

	// Agent / User / Ntfy：此刻是否该给这个渠道出提醒（已综合 Hold、渠道开关与冷却）。
	// User 是会话页的黄条：只要到点且没被静默就一直显示，不受冷却约束（冷却管的是「出声」）。
	Agent bool `json:"agent"`
	User  bool `json:"user"`
	Ntfy  bool `json:"ntfy"`

	// AgentCooldownUntil / NtfyCooldownUntil 非零表示该渠道还在冷却，到这个时间才能再出声。
	AgentCooldownUntil time.Time `json:"agent_cooldown_until,omitzero"`
	NtfyCooldownUntil  time.Time `json:"ntfy_cooldown_until,omitzero"`
	// HoldUntil 是静默（稍后提醒 / 星期 / 时段）预计结束的时间，只在 Hold 非空时有值。
	HoldUntil time.Time `json:"hold_until,omitzero"`
	// NextAt 是「还没到点」时，按时间推算最早会到点的时刻（间隔届满或下一个定点）；没有时间类规则或已到点时为零。
	NextAt time.Time `json:"next_at,omitzero"`
}

// Show 报告这次判定是否有任何渠道要出声（用于「现在是不是到点」的汇总）。
func (d Decision) Show() bool { return d.Agent || d.User || d.Ntfy }

// FormatSpan 把时长写成「5 天」「7 小时」「20 分钟」；不到一分钟写「不到 1 分钟」。
func FormatSpan(d time.Duration) string {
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

// minuteOfDay 返回 t（已在目标时区）当天的第几分钟。
func minuteOfDay(t time.Time) int { return t.Hour()*60 + t.Minute() }

// at 返回 day 所在日期在 loc 里 minute 分钟处的时刻（minute 可以是 1440 = 次日零点）。
func at(day time.Time, minute int, loc *time.Location) time.Time {
	y, m, d := day.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc).Add(time.Duration(minute) * time.Minute)
}

// inWindow 报告 now 是否落在生效时段里；from > to 表示跨午夜（如 22:00~06:00）。
func inWindow(nowMin, from, to int) bool {
	if from < to {
		return nowMin >= from && nowMin < to
	}
	return nowMin >= from || nowMin < to
}

func weekdayAllowed(days []int, wd time.Weekday) bool {
	if len(days) == 0 {
		return true
	}
	for _, d := range days {
		if d == int(wd) {
			return true
		}
	}
	return false
}

// nextAllowedStart 返回 now 之后第一个「生效」的时刻：下一个允许的星期里生效时段的起点（时段关闭时是那一天的零点）。
// 最多往后找 8 天；星期集合与时段都已规整，所以总能找到。
func nextAllowedStart(cfg Settings, now time.Time, loc *time.Location) time.Time {
	from := 0
	if cfg.WindowOn {
		if m, ok := ParseClock(cfg.WindowFrom, false); ok {
			from = m
		}
	}
	for i := 0; i <= 8; i++ {
		day := now.In(loc).AddDate(0, 0, i)
		cand := at(day, from, loc)
		if cand.After(now) && weekdayAllowed(cfg.Weekdays, cand.Weekday()) {
			return cand
		}
	}
	return time.Time{}
}

// latestFixed 返回不晚于 now 的最近一个定点时刻（今天没有就找昨天最晚的那个）；没有定点时刻返回零值。
func latestFixed(times []string, now time.Time, loc *time.Location) time.Time {
	var best time.Time
	for _, off := range []int{0, -1} {
		day := now.In(loc).AddDate(0, 0, off)
		for _, s := range times {
			m, ok := ParseClock(s, false)
			if !ok {
				continue
			}
			t := at(day, m, loc)
			if !t.After(now) && t.After(best) {
				best = t
			}
		}
		if !best.IsZero() {
			return best
		}
	}
	return best
}

// nextFixed 返回晚于 now 的下一个定点时刻（今天没有就找明天最早的那个）；没有定点时刻返回零值。
func nextFixed(times []string, now time.Time, loc *time.Location) time.Time {
	var best time.Time
	for _, off := range []int{0, 1} {
		day := now.In(loc).AddDate(0, 0, off)
		for _, s := range times {
			m, ok := ParseClock(s, false)
			if !ok {
				continue
			}
			t := at(day, m, loc)
			if t.After(now) && (best.IsZero() || t.Before(best)) {
				best = t
			}
		}
		if !best.IsZero() {
			return best
		}
	}
	return best
}

// Decide 是核心判定。cfg 是这个工作流生效的配置（全局叠上覆盖之后），f 是事实，st 是提醒状态，now 是「现在」。
//
// 规则：
//  1. 总开关关着 → off；
//  2. 自上次保存（没有胶囊时从最早一次活动）以来，智能体既没有一轮汇报 / 主分消息、Agent 也没有 hook / MCP 动静 → idle：
//     没有新进展要保存，什么规则都不触发；两者有一样（#404：靠分支消息或后台运行干活、很少汇报的会话同样算「有活动」）就继续往下检查；
//  3. 否则逐条检查开着的规则，任一条满足就是 due，并记下全部满足的理由；
//  4. due 之后还要过静默关：稍后提醒 > 星期 > 时段，被静默就是 Hold，各渠道都不出声；
//  5. 渠道各自再看自己的开关与冷却（胶囊在上次提醒之后保存过，冷却作废：那次提醒已经起了作用）。
func Decide(cfg Settings, f Facts, st State, now time.Time) Decision {
	cfg = cfg.Normalize()
	d := Decision{}
	if !cfg.Enabled {
		d.Status = StatusOff
		return d
	}
	base := f.Baseline()
	if (f.TurnsSince <= 0 && !f.AgentActive) || base.IsZero() {
		d.Status = StatusIdle
		return d
	}
	loc := cfg.Location()

	if cfg.IntervalOn {
		if age := now.Sub(base); age >= time.Duration(cfg.IntervalMinutes)*time.Minute {
			what := "距上一次保存"
			if !f.HasCapsule {
				what = "自首次汇报起"
			}
			d.Reasons = append(d.Reasons, Reason{RuleInterval, fmt.Sprintf("%s已%s（超过 %s）", what, spanLead(age), FormatSpan(time.Duration(cfg.IntervalMinutes)*time.Minute))})
		}
	}
	if cfg.TurnsOn && f.TurnsSince >= cfg.Turns {
		d.Reasons = append(d.Reasons, Reason{RuleTurns, fmt.Sprintf("累计 %d 轮汇报 / 交互（达到 %d 轮）", f.TurnsSince, cfg.Turns)})
	}
	if cfg.FixedOn {
		if t := latestFixed(cfg.FixedTimes, now, loc); !t.IsZero() && base.Before(t) {
			d.Reasons = append(d.Reasons, Reason{RuleFixed, fmt.Sprintf("已过定点 %s，之后还没有保存过新的胶囊", t.In(loc).Format("15:04"))})
		}
	}
	if cfg.EventOn && f.HasCapsule {
		if f.AnchorMoved {
			txt := "胶囊保存之后交付锚点又变了"
			if f.AnchorFrom != "" && f.AnchorTo != "" {
				txt = fmt.Sprintf("胶囊保存之后交付锚点变了（%s → %s）", f.AnchorFrom, f.AnchorTo)
			}
			d.Reasons = append(d.Reasons, Reason{RuleEventAnchor, txt})
		}
		if f.PhaseSwitched {
			txt := "胶囊保存之后阶段已切换"
			switch {
			case f.PhaseFrom != "" && f.PhaseTo != "":
				txt = fmt.Sprintf("胶囊保存之后阶段已切换（%s → %s）", f.PhaseFrom, f.PhaseTo)
			case f.PhaseTo != "":
				txt = fmt.Sprintf("胶囊保存之后阶段已切换（现在是 %s）", f.PhaseTo)
			}
			d.Reasons = append(d.Reasons, Reason{RuleEventPhase, txt})
		}
	}

	if len(d.Reasons) == 0 {
		d.Status = StatusFresh
		d.NextAt = nextDue(cfg, base, now, loc)
		return d
	}
	d.Status = StatusDue

	// 静默关。
	nowIn := now.In(loc)
	switch {
	case now.Before(st.SnoozeUntil):
		d.Hold, d.HoldUntil = HoldSnooze, st.SnoozeUntil
	case !weekdayAllowed(cfg.Weekdays, nowIn.Weekday()):
		d.Hold, d.HoldUntil = HoldWeekday, nextAllowedStart(cfg, now, loc)
	case cfg.WindowOn:
		from, _ := ParseClock(cfg.WindowFrom, false)
		to, _ := ParseClock(cfg.WindowTo, true)
		if !inWindow(minuteOfDay(nowIn), from, to) {
			d.Hold, d.HoldUntil = HoldWindow, nextAllowedStart(cfg, now, loc)
		}
	}
	if d.Hold != HoldNone {
		return d
	}

	cool := time.Duration(cfg.CooldownMinutes) * time.Minute
	// 胶囊在上次提醒之后又保存过：那次提醒已经起了作用，冷却不再拦着下一次。
	coolLeft := func(last time.Time) time.Time {
		if last.IsZero() || (f.HasCapsule && f.SavedAt.After(last)) {
			return time.Time{}
		}
		if until := last.Add(cool); until.After(now) {
			return until
		}
		return time.Time{}
	}
	d.AgentCooldownUntil = coolLeft(st.AgentAt)
	d.NtfyCooldownUntil = coolLeft(st.NtfyAt)
	d.Agent = cfg.AgentOn && d.AgentCooldownUntil.IsZero()
	d.User = cfg.UserOn
	d.Ntfy = cfg.NtfyOn && d.NtfyCooldownUntil.IsZero()
	return d
}

// nextDue 推算还没到点时，按时间最早会到点的时刻（间隔届满或下一个定点；轮次与事件不是时间类规则）。
func nextDue(cfg Settings, base, now time.Time, loc *time.Location) time.Time {
	var best time.Time
	consider := func(t time.Time) {
		if t.After(now) && (best.IsZero() || t.Before(best)) {
			best = t
		}
	}
	if cfg.IntervalOn {
		consider(base.Add(time.Duration(cfg.IntervalMinutes) * time.Minute))
	}
	if cfg.FixedOn {
		consider(nextFixed(cfg.FixedTimes, now, loc))
	}
	return best
}
