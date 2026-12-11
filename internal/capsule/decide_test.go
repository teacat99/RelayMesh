package capsule

import (
	"reflect"
	"testing"
	"time"
)

var sh = func() *time.Location {
	l, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		panic(err)
	}
	return l
}()

// 2026-12-01 是周二。下面的时刻都以上海时间写。
func tm(day, hh, mm int) time.Time { return time.Date(2026, 12, day, hh, mm, 0, 0, sh) }

func baseCfg() Settings {
	c := Defaults()
	c.Timezone = "Asia/Shanghai"
	return c
}

// facts 造一份「有胶囊」的事实：保存在 saved，之后 turns 轮。
func facts(saved time.Time, turns int) Facts {
	return Facts{HasCapsule: true, Revision: 12, SavedAt: saved, TurnsSince: turns}
}

func ruleNames(d Decision) []string {
	var out []string
	for _, r := range d.Reasons {
		out = append(out, r.Rule)
	}
	return out
}

func TestDecideStatus(t *testing.T) {
	now := tm(1, 10, 0)
	off := baseCfg()
	off.Enabled = false

	allRulesOff := baseCfg()
	allRulesOff.IntervalOn, allRulesOff.TurnsOn, allRulesOff.FixedOn, allRulesOff.EventOn = false, false, false, false

	cases := []struct {
		name  string
		cfg   Settings
		f     Facts
		want  Status
		rules []string
	}{
		{"总开关关着", off, facts(now.Add(-5*time.Hour), 30), StatusOff, nil},
		{"自上次保存以来一轮都没有：idle（哪怕很久了）", baseCfg(), facts(now.Add(-48*time.Hour), 0), StatusIdle, nil},
		{"没有胶囊也没有任何活动：idle", baseCfg(), Facts{}, StatusIdle, nil},
		{"没有胶囊、有轮数但没有最早活动时间：idle（没有起点就不谈间隔）", baseCfg(), Facts{TurnsSince: 20}, StatusIdle, nil},
		{"有活动但没到点", baseCfg(), facts(now.Add(-30*time.Minute), 3), StatusFresh, nil},
		{"间隔刚好到（>=）", baseCfg(), facts(now.Add(-120*time.Minute), 1), StatusDue, []string{RuleInterval}},
		{"间隔差一秒不到", baseCfg(), facts(now.Add(-120*time.Minute+time.Second), 1), StatusFresh, nil},
		{"轮次刚好到（>=）", baseCfg(), facts(now.Add(-10*time.Minute), 8), StatusDue, []string{RuleTurns}},
		{"轮次差一轮不到", baseCfg(), facts(now.Add(-10*time.Minute), 7), StatusFresh, nil},
		{"间隔与轮次同时满足，理由都列出（顺序固定）", baseCfg(), facts(now.Add(-3*time.Hour), 9), StatusDue, []string{RuleInterval, RuleTurns}},
		{"四条规则全关：永远 fresh", allRulesOff, Facts{HasCapsule: true, Revision: 1, SavedAt: now.Add(-100 * time.Hour), TurnsSince: 500, AnchorMoved: true, PhaseSwitched: true}, StatusFresh, nil},
	}
	for _, c := range cases {
		d := Decide(c.cfg, c.f, State{}, now)
		if d.Status != c.want {
			t.Errorf("%s：状态 %s，想要 %s（%+v）", c.name, d.Status, c.want, d)
		}
		if c.rules != nil && !reflect.DeepEqual(ruleNames(d), c.rules) {
			t.Errorf("%s：理由 %v，想要 %v", c.name, ruleNames(d), c.rules)
		}
		if c.want != StatusDue && (d.Agent || d.User || d.Ntfy || d.Show()) {
			t.Errorf("%s：没到点不该出声：%+v", c.name, d)
		}
	}
}

func TestDecideRuleSwitches(t *testing.T) {
	now := tm(1, 10, 0)
	old := facts(now.Add(-5*time.Hour), 20)
	// 每条规则单独关掉，其余的照常。
	cfg := baseCfg()
	cfg.IntervalOn = false
	if d := Decide(cfg, old, State{}, now); !reflect.DeepEqual(ruleNames(d), []string{RuleTurns}) {
		t.Fatalf("关间隔后：%v", ruleNames(d))
	}
	cfg = baseCfg()
	cfg.TurnsOn = false
	if d := Decide(cfg, old, State{}, now); !reflect.DeepEqual(ruleNames(d), []string{RuleInterval}) {
		t.Fatalf("关轮次后：%v", ruleNames(d))
	}
	// 数值生效：间隔 300 分钟时 5 小时刚好到点，299 则到不了（上面 old 是 300 分钟）。
	cfg = baseCfg()
	cfg.TurnsOn = false
	cfg.IntervalMinutes = 301
	if d := Decide(cfg, old, State{}, now); d.Status != StatusFresh {
		t.Fatalf("间隔 301 分钟时 300 分钟不该到点：%+v", d)
	}
	cfg.IntervalMinutes = 300
	if d := Decide(cfg, old, State{}, now); d.Status != StatusDue {
		t.Fatalf("间隔 300 分钟时 300 分钟应到点：%+v", d)
	}
	cfg = baseCfg()
	cfg.IntervalOn = false
	cfg.Turns = 21
	if d := Decide(cfg, old, State{}, now); d.Status != StatusFresh {
		t.Fatalf("轮次 21 时 20 轮不该到点：%+v", d)
	}
	// 配置在判定内部被规整：间隔 1 分钟按下界 15 分钟算。
	cfg = baseCfg()
	cfg.TurnsOn = false
	cfg.IntervalMinutes = 1
	if d := Decide(cfg, facts(now.Add(-10*time.Minute), 1), State{}, now); d.Status != StatusFresh {
		t.Fatalf("越界配置应先规整：%+v", d)
	}
	if d := Decide(cfg, facts(now.Add(-16*time.Minute), 1), State{}, now); d.Status != StatusDue {
		t.Fatalf("规整后的下界 15 分钟应生效：%+v", d)
	}
}

func TestDecideNoCapsule(t *testing.T) {
	now := tm(1, 10, 0)
	cfg := baseCfg()
	// 没有胶囊：起点是最早一次活动。
	d := Decide(cfg, Facts{FirstActivityAt: now.Add(-3 * time.Hour), TurnsSince: 2}, State{}, now)
	if d.Status != StatusDue || !reflect.DeepEqual(ruleNames(d), []string{RuleInterval}) {
		t.Fatalf("没有胶囊、首次汇报已 3 小时：%+v", d)
	}
	if got := d.Reasons[0].Text; got == "" || !contains(got, "自首次汇报起") {
		t.Fatalf("没有胶囊时间隔理由应说「自首次汇报起」：%q", got)
	}
	// 事件规则要求有胶囊：没有胶囊时锚点 / 阶段事实被忽略。
	d = Decide(cfg, Facts{FirstActivityAt: now.Add(-10 * time.Minute), TurnsSince: 2, AnchorMoved: true, PhaseSwitched: true}, State{}, now)
	if d.Status != StatusFresh {
		t.Fatalf("没有胶囊时不该触发事件规则：%+v", d)
	}
	// 没有胶囊时轮次照常算。
	d = Decide(cfg, Facts{FirstActivityAt: now.Add(-10 * time.Minute), TurnsSince: 8}, State{}, now)
	if !reflect.DeepEqual(ruleNames(d), []string{RuleTurns}) {
		t.Fatalf("没有胶囊时轮次应生效：%v", ruleNames(d))
	}
}

// 一轮汇报都没有、但 Agent 仍在干活（靠 chat / 分支消息 / Hub 发起的后台运行；#404）：算「有活动」，间隔 / 定点 / 事件规则照常检查，
// 「轮数」规则仍只看 TurnsSince（它是 0，不会满足）。
func TestDecideAgentActiveWithoutReports(t *testing.T) {
	now := tm(1, 10, 0)
	cfg := baseCfg()
	active := func(saved time.Time) Facts {
		f := facts(saved, 0)
		f.AgentActive = true
		return f
	}

	// 对照：没有任何活动 → idle（哪怕保存了很久）。
	if d := Decide(cfg, facts(now.Add(-48*time.Hour), 0), State{}, now); d.Status != StatusIdle {
		t.Fatalf("没有汇报也没有 Agent 动静应是 idle：%+v", d)
	}
	// Agent 有动静、还没到间隔：fresh（有活动，但还没到点），并给出下一次到点的时间。
	d := Decide(cfg, active(now.Add(-30*time.Minute)), State{}, now)
	if d.Status != StatusFresh || d.NextAt.IsZero() {
		t.Fatalf("Agent 在干活、没到间隔应是 fresh 且有下次时间：%+v", d)
	}
	// 间隔到了：due，理由只有间隔（轮数是 0，轮数规则不触发）。
	d = Decide(cfg, active(now.Add(-3*time.Hour)), State{}, now)
	if d.Status != StatusDue || !reflect.DeepEqual(ruleNames(d), []string{RuleInterval}) {
		t.Fatalf("Agent 在干活、保存已 3 小时：应按间隔到点：%+v", d)
	}
	if !d.Agent {
		t.Fatalf("智能体渠道默认开，到点就该出声：%+v", d)
	}
	// 事件规则同样照常：交付锚点变了 / 阶段切换，哪怕一轮汇报都没有。
	f := active(now.Add(-20 * time.Minute))
	f.AnchorMoved, f.PhaseSwitched = true, true
	d = Decide(cfg, f, State{}, now)
	if d.Status != StatusDue || !reflect.DeepEqual(ruleNames(d), []string{RuleEventAnchor, RuleEventPhase}) {
		t.Fatalf("Agent 在干活时事件规则应照常生效：%+v", d)
	}
	// 总开关关着依旧是 off；没有起点（没有胶囊也没有最早活动）依旧是 idle。
	off := baseCfg()
	off.Enabled = false
	if d := Decide(off, active(now.Add(-3*time.Hour)), State{}, now); d.Status != StatusOff {
		t.Fatalf("总开关关着：%+v", d)
	}
	if d := Decide(cfg, Facts{AgentActive: true}, State{}, now); d.Status != StatusIdle {
		t.Fatalf("没有起点就不谈间隔：%+v", d)
	}
	// 没有胶囊：起点是最早活动，Agent 在干活照样按「自首次汇报起」的间隔提醒。
	d = Decide(cfg, Facts{FirstActivityAt: now.Add(-5 * time.Hour), AgentActive: true}, State{}, now)
	if d.Status != StatusDue || !contains(d.Reasons[0].Text, "自首次汇报起") {
		t.Fatalf("没有胶囊时也应按间隔提醒：%+v", d)
	}
}

// 主分消息只是并进 TurnsSince 的那部分：判定只看 TurnsSince，BranchTurns 不另起一套（#404）。
func TestDecideBranchTurnsCountAsTurns(t *testing.T) {
	now := tm(1, 10, 0)
	f := facts(now.Add(-10*time.Minute), 8)
	f.BranchTurns = 8
	d := Decide(baseCfg(), f, State{}, now)
	if d.Status != StatusDue || !reflect.DeepEqual(ruleNames(d), []string{RuleTurns}) {
		t.Fatalf("8 条主分消息（并进 8 轮）应触发轮数规则：%+v", d)
	}
	f.TurnsSince, f.BranchTurns = 7, 7
	if d := Decide(baseCfg(), f, State{}, now); d.Status != StatusFresh {
		t.Fatalf("差一轮不到：%+v", d)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestDecideFixedTimes(t *testing.T) {
	cfg := baseCfg()
	cfg.IntervalOn, cfg.TurnsOn, cfg.EventOn = false, false, false
	cfg.FixedOn = true
	cfg.FixedTimes = []string{"10:00", "15:00", "21:00"}

	cases := []struct {
		name  string
		now   time.Time
		saved time.Time
		turns int
		want  Status
	}{
		{"过了 15:00，上次保存在 10:05：到点", tm(1, 15, 30), tm(1, 10, 5), 2, StatusDue},
		{"过了 15:00，上次保存在 15:10：不到点", tm(1, 15, 30), tm(1, 15, 10), 2, StatusFresh},
		{"刚好 15:00 整（不晚于 now）：到点", tm(1, 15, 0), tm(1, 10, 5), 1, StatusDue},
		{"14:59:59：最近的定点是 10:00，保存在 10:05 之后：不到点", tm(1, 14, 59), tm(1, 10, 5), 1, StatusFresh},
		{"保存时间恰好等于定点：不算「之后还没保存」", tm(1, 15, 30), tm(1, 15, 0), 1, StatusFresh},
		{"今天还没到第一个定点：看昨天最晚的（21:00）；昨晚 20:00 保存的：到点", tm(1, 9, 0), tm(0, 20, 0), 1, StatusDue}, // day 0 = 11-30
		{"同上，昨晚 21:30 保存的：不到点", tm(1, 9, 0), tm(0, 21, 30), 1, StatusFresh},
		{"没有活动：idle（不提醒一份没有新内容的胶囊）", tm(1, 15, 30), tm(1, 10, 5), 0, StatusIdle},
	}
	for _, c := range cases {
		d := Decide(cfg, facts(c.saved, c.turns), State{}, c.now)
		if d.Status != c.want {
			t.Errorf("%s：状态 %s，想要 %s（%+v）", c.name, d.Status, c.want, d)
		}
		if c.want == StatusDue && !reflect.DeepEqual(ruleNames(d), []string{RuleFixed}) {
			t.Errorf("%s：理由 %v", c.name, ruleNames(d))
		}
	}
	// 定点时刻列表为空：规则开着也不触发。
	empty := cfg
	empty.FixedTimes = nil
	if d := Decide(empty, facts(tm(1, 1, 0), 3), State{}, tm(1, 15, 30)); d.Status != StatusFresh {
		t.Fatalf("没有定点时刻不该触发：%+v", d)
	}
	// 理由里写的是那个定点（上海时间 HH:MM）。
	d := Decide(cfg, facts(tm(1, 10, 5), 2), State{}, tm(1, 15, 30))
	if got := d.Reasons[0].Text; !contains(got, "15:00") {
		t.Fatalf("理由应点名定点 15:00：%q", got)
	}
}

func TestDecideEvents(t *testing.T) {
	now := tm(1, 10, 0)
	cfg := baseCfg()
	cfg.IntervalOn, cfg.TurnsOn = false, false

	f := facts(now.Add(-10*time.Minute), 2)
	f.AnchorMoved, f.AnchorFrom, f.AnchorTo = true, "abc1234", "def5678"
	d := Decide(cfg, f, State{}, now)
	if d.Status != StatusDue || !reflect.DeepEqual(ruleNames(d), []string{RuleEventAnchor}) || !contains(d.Reasons[0].Text, "abc1234 → def5678") {
		t.Fatalf("锚点变化：%+v", d)
	}

	f = facts(now.Add(-10*time.Minute), 2)
	f.PhaseSwitched, f.PhaseFrom, f.PhaseTo = true, "dev", "discuss"
	d = Decide(cfg, f, State{}, now)
	if d.Status != StatusDue || !reflect.DeepEqual(ruleNames(d), []string{RuleEventPhase}) || !contains(d.Reasons[0].Text, "dev → discuss") {
		t.Fatalf("阶段切换：%+v", d)
	}

	f.AnchorMoved = true
	d = Decide(cfg, f, State{}, now)
	if !reflect.DeepEqual(ruleNames(d), []string{RuleEventAnchor, RuleEventPhase}) {
		t.Fatalf("两个事件同时发生，理由顺序固定（锚点在前）：%v", ruleNames(d))
	}

	cfg.EventOn = false
	if d = Decide(cfg, f, State{}, now); d.Status != StatusFresh {
		t.Fatalf("事件规则关掉后不该触发：%+v", d)
	}
	// 缺少 from / to 时用没有括号的通用说法。
	cfg.EventOn = true
	g := facts(now.Add(-10*time.Minute), 2)
	g.AnchorMoved = true
	if d = Decide(cfg, g, State{}, now); !contains(d.Reasons[0].Text, "交付锚点又变了") {
		t.Fatalf("没有 from/to 的通用说法：%q", d.Reasons[0].Text)
	}

	// 阶段切换的措辞：两头都知道写「A → B」；只知道现在的阶段写「现在是 B」（存储层只记得最近一次切换前的阶段，旧数据没有）；都不知道用通用说法。
	phase := func(from, to string) string {
		h := facts(now.Add(-10*time.Minute), 2)
		h.PhaseSwitched, h.PhaseFrom, h.PhaseTo = true, from, to
		d := Decide(cfg, h, State{}, now)
		if len(d.Reasons) != 1 || d.Reasons[0].Rule != RuleEventPhase {
			t.Fatalf("阶段切换应当只有一条理由：%+v", d.Reasons)
		}
		return d.Reasons[0].Text
	}
	if got := phase("plan", "dev"); got != "胶囊保存之后阶段已切换（plan → dev）" {
		t.Fatalf("两头都知道：%q", got)
	}
	if got := phase("", "dev"); got != "胶囊保存之后阶段已切换（现在是 dev）" {
		t.Fatalf("只知道现在：%q", got)
	}
	if got := phase("", ""); got != "胶囊保存之后阶段已切换" {
		t.Fatalf("都不知道：%q", got)
	}
	if got := phase("plan", ""); got != "胶囊保存之后阶段已切换" {
		t.Fatalf("只知道之前（不会出现，但不能写出半截）：%q", got)
	}
}

func TestDecideAllReasonsOrder(t *testing.T) {
	now := tm(1, 15, 30)
	cfg := baseCfg()
	cfg.FixedOn = true
	cfg.FixedTimes = []string{"15:00"}
	f := facts(tm(1, 10, 0), 12)
	f.AnchorMoved, f.PhaseSwitched = true, true
	d := Decide(cfg, f, State{}, now)
	want := []string{RuleInterval, RuleTurns, RuleFixed, RuleEventAnchor, RuleEventPhase}
	if !reflect.DeepEqual(ruleNames(d), want) {
		t.Fatalf("理由顺序 %v，想要 %v", ruleNames(d), want)
	}
}

func TestDecideHolds(t *testing.T) {
	// 周二 2026-12-01 10:00，间隔已到点。
	dueFacts := func(now time.Time) Facts { return facts(now.Add(-3*time.Hour), 3) }

	t.Run("稍后提醒", func(t *testing.T) {
		now := tm(1, 10, 0)
		until := now.Add(40 * time.Minute)
		d := Decide(baseCfg(), dueFacts(now), State{SnoozeUntil: until}, now)
		if d.Status != StatusDue || d.Hold != HoldSnooze || !d.HoldUntil.Equal(until) || d.Agent || d.User || d.Ntfy {
			t.Fatalf("稍后提醒中：%+v", d)
		}
		// 到点那一刻静默就结束了（now 不早于 until）。
		d = Decide(baseCfg(), dueFacts(until), State{SnoozeUntil: until}, until)
		if d.Hold != HoldNone || !d.Agent {
			t.Fatalf("静默刚好结束：%+v", d)
		}
	})
	t.Run("星期", func(t *testing.T) {
		cfg := baseCfg()
		cfg.Weekdays = []int{1, 2, 3, 4, 5} // 周一到周五
		sat := tm(5, 10, 0)                 // 周六
		d := Decide(cfg, dueFacts(sat), State{}, sat)
		if d.Hold != HoldWeekday || d.Agent {
			t.Fatalf("周六不在生效星期里：%+v", d)
		}
		if want := tm(7, 0, 0); !d.HoldUntil.Equal(want) { // 下周一 12-07 零点
			t.Fatalf("静默结束应是下周一零点：%v", d.HoldUntil.In(sh))
		}
		tue := tm(1, 10, 0)
		if d := Decide(cfg, dueFacts(tue), State{}, tue); d.Hold != HoldNone || !d.Agent {
			t.Fatalf("周二应生效：%+v", d)
		}
		// 周日 = 0。
		cfg.Weekdays = []int{0}
		sun := tm(6, 10, 0)
		if d := Decide(cfg, dueFacts(sun), State{}, sun); d.Hold != HoldNone {
			t.Fatalf("周日 = 0 应生效：%+v", d)
		}
	})
	t.Run("生效时段（当天）", func(t *testing.T) {
		cfg := baseCfg()
		cfg.WindowOn = true // 08:00–24:00
		cases := []struct {
			now    time.Time
			hold   Hold
			holdTo time.Time
		}{
			{tm(1, 3, 0), HoldWindow, tm(1, 8, 0)},
			{tm(1, 7, 59), HoldWindow, tm(1, 8, 0)},
			{tm(1, 8, 0), HoldNone, time.Time{}},
			{tm(1, 23, 59), HoldNone, time.Time{}},
			{tm(2, 0, 0), HoldWindow, tm(2, 8, 0)}, // 24:00 即次日零点，不在时段内
		}
		for _, c := range cases {
			d := Decide(cfg, dueFacts(c.now), State{}, c.now)
			if d.Hold != c.hold || !d.HoldUntil.Equal(c.holdTo) {
				t.Errorf("%s：hold=%q until=%v，想要 %q %v", c.now.In(sh).Format("01-02 15:04"), d.Hold, d.HoldUntil.In(sh), c.hold, c.holdTo.In(sh))
			}
			if (c.hold == HoldNone) != d.Agent {
				t.Errorf("%s：Agent=%v 与静默不符", c.now.In(sh).Format("15:04"), d.Agent)
			}
		}
	})
	t.Run("生效时段（跨午夜）", func(t *testing.T) {
		cfg := baseCfg()
		cfg.WindowOn, cfg.WindowFrom, cfg.WindowTo = true, "22:00", "06:00"
		cases := []struct {
			now    time.Time
			hold   Hold
			holdTo time.Time
		}{
			{tm(1, 23, 0), HoldNone, time.Time{}},
			{tm(2, 5, 59), HoldNone, time.Time{}},
			{tm(2, 6, 0), HoldWindow, tm(2, 22, 0)},
			{tm(1, 12, 0), HoldWindow, tm(1, 22, 0)},
			{tm(1, 22, 0), HoldNone, time.Time{}},
			{tm(1, 21, 59), HoldWindow, tm(1, 22, 0)},
		}
		for _, c := range cases {
			d := Decide(cfg, dueFacts(c.now), State{}, c.now)
			if d.Hold != c.hold || !d.HoldUntil.Equal(c.holdTo) {
				t.Errorf("%s：hold=%q until=%v，想要 %q %v", c.now.In(sh).Format("01-02 15:04"), d.Hold, d.HoldUntil.In(sh), c.hold, c.holdTo.In(sh))
			}
		}
	})
	t.Run("时段与星期叠加：下一个生效点跳过不生效的星期", func(t *testing.T) {
		cfg := baseCfg()
		cfg.WindowOn = true
		cfg.Weekdays = []int{1} // 只有周一
		now := tm(1, 10, 0)     // 周二上午：星期不对
		d := Decide(cfg, dueFacts(now), State{}, now)
		if d.Hold != HoldWeekday || !d.HoldUntil.Equal(tm(7, 8, 0)) {
			t.Fatalf("应等到下周一 08:00：%v %v", d.Hold, d.HoldUntil.In(sh))
		}
	})
	t.Run("优先级：稍后提醒 > 星期 > 时段", func(t *testing.T) {
		cfg := baseCfg()
		cfg.WindowOn = true
		cfg.Weekdays = []int{1}
		now := tm(1, 3, 0) // 周二凌晨：星期与时段都不对
		d := Decide(cfg, dueFacts(now), State{SnoozeUntil: now.Add(time.Hour)}, now)
		if d.Hold != HoldSnooze {
			t.Fatalf("稍后提醒应排第一：%v", d.Hold)
		}
		if d = Decide(cfg, dueFacts(now), State{}, now); d.Hold != HoldWeekday {
			t.Fatalf("星期应排在时段前面：%v", d.Hold)
		}
	})
	t.Run("时区决定「现在」落在哪一天哪一刻", func(t *testing.T) {
		// 同一时刻：UTC 02:00 = 上海 10:00。时段 08:00–24:00 在上海里是「在内」，在 UTC 里是「在外」。
		now := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
		cfg := baseCfg()
		cfg.WindowOn = true
		if d := Decide(cfg, dueFacts(now), State{}, now); d.Hold != HoldNone {
			t.Fatalf("上海 10:00 应在时段内：%+v", d)
		}
		cfg.Timezone = "UTC"
		if d := Decide(cfg, dueFacts(now), State{}, now); d.Hold != HoldWindow {
			t.Fatalf("UTC 02:00 应在时段外：%+v", d)
		}
	})
	t.Run("静默只在到点时才有意义：没到点不带 Hold", func(t *testing.T) {
		now := tm(1, 10, 0)
		d := Decide(baseCfg(), facts(now.Add(-10*time.Minute), 1), State{SnoozeUntil: now.Add(time.Hour)}, now)
		if d.Status != StatusFresh || d.Hold != HoldNone {
			t.Fatalf("没到点不该带 Hold：%+v", d)
		}
	})
}

func TestDecideChannelsAndCooldown(t *testing.T) {
	now := tm(1, 10, 0)
	f := facts(now.Add(-3*time.Hour), 3)

	t.Run("默认：只有智能体侧", func(t *testing.T) {
		d := Decide(baseCfg(), f, State{}, now)
		if !d.Agent || d.User || d.Ntfy || !d.Show() {
			t.Fatalf("默认渠道：%+v", d)
		}
	})
	t.Run("渠道开关", func(t *testing.T) {
		cfg := baseCfg()
		cfg.AgentOn, cfg.UserOn, cfg.NtfyOn = false, true, true
		d := Decide(cfg, f, State{}, now)
		if d.Agent || !d.User || !d.Ntfy {
			t.Fatalf("渠道开关：%+v", d)
		}
		cfg.UserOn, cfg.NtfyOn = false, false
		d = Decide(cfg, f, State{}, now)
		if d.Show() || d.Status != StatusDue {
			t.Fatalf("三个渠道都关：仍是 due 但不出声：%+v", d)
		}
	})
	t.Run("智能体渠道的冷却", func(t *testing.T) {
		st := State{AgentAt: now.Add(-10 * time.Minute)}
		d := Decide(baseCfg(), f, st, now)
		if d.Agent || !d.AgentCooldownUntil.Equal(st.AgentAt.Add(30*time.Minute)) {
			t.Fatalf("10 分钟前提醒过：应在冷却中：%+v", d)
		}
		st = State{AgentAt: now.Add(-30 * time.Minute)} // 刚好满冷却
		if d = Decide(baseCfg(), f, st, now); !d.Agent || !d.AgentCooldownUntil.IsZero() {
			t.Fatalf("冷却刚好结束应放行：%+v", d)
		}
		st = State{AgentAt: now.Add(-31 * time.Minute)}
		if d = Decide(baseCfg(), f, st, now); !d.Agent {
			t.Fatalf("冷却已过应放行：%+v", d)
		}
	})
	t.Run("冷却时长取配置", func(t *testing.T) {
		cfg := baseCfg()
		cfg.CooldownMinutes = 60
		st := State{AgentAt: now.Add(-45 * time.Minute)}
		if d := Decide(cfg, f, st, now); d.Agent {
			t.Fatalf("冷却 60 分钟，45 分钟前提醒过应拦住：%+v", d)
		}
	})
	t.Run("两个渠道各算各的冷却；黄条不受冷却约束", func(t *testing.T) {
		cfg := baseCfg()
		cfg.UserOn, cfg.NtfyOn = true, true
		st := State{AgentAt: now.Add(-5 * time.Minute)}
		d := Decide(cfg, f, st, now)
		if d.Agent || !d.User || !d.Ntfy {
			t.Fatalf("智能体渠道在冷却，不影响黄条与 ntfy：%+v", d)
		}
		st = State{NtfyAt: now.Add(-5 * time.Minute)}
		d = Decide(cfg, f, st, now)
		if !d.Agent || !d.User || d.Ntfy || !d.NtfyCooldownUntil.Equal(st.NtfyAt.Add(30*time.Minute)) {
			t.Fatalf("ntfy 在冷却，不影响智能体与黄条：%+v", d)
		}
	})
	t.Run("提醒之后胶囊又保存过：冷却作废", func(t *testing.T) {
		// 10:00 提醒过；10:05 保存；现在（10:20）又因为轮次到点——不该被 30 分钟冷却拦着。
		saved := now.Add(-15 * time.Minute)
		ff := facts(saved, 9)
		st := State{AgentAt: now.Add(-20 * time.Minute), NtfyAt: now.Add(-20 * time.Minute)}
		cfg := baseCfg()
		cfg.NtfyOn = true
		d := Decide(cfg, ff, st, now)
		if d.Status != StatusDue || !d.Agent || !d.Ntfy || !d.AgentCooldownUntil.IsZero() {
			t.Fatalf("保存在提醒之后，冷却应作废：%+v", d)
		}
		// 反过来：保存在提醒之前，冷却照常。
		st = State{AgentAt: now.Add(-5 * time.Minute)}
		if d = Decide(cfg, ff, st, now); d.Agent {
			t.Fatalf("保存在提醒之前，冷却应照常：%+v", d)
		}
	})
	t.Run("没有胶囊时冷却照常算（没有保存时间可比）", func(t *testing.T) {
		nf := Facts{FirstActivityAt: now.Add(-3 * time.Hour), TurnsSince: 3}
		st := State{AgentAt: now.Add(-5 * time.Minute)}
		if d := Decide(baseCfg(), nf, st, now); d.Agent {
			t.Fatalf("没有胶囊也应受冷却约束：%+v", d)
		}
	})
	t.Run("被静默时各渠道都不出声，也不算冷却", func(t *testing.T) {
		cfg := baseCfg()
		cfg.UserOn, cfg.NtfyOn = true, true
		d := Decide(cfg, f, State{SnoozeUntil: now.Add(time.Hour)}, now)
		if d.Agent || d.User || d.Ntfy || !d.AgentCooldownUntil.IsZero() || !d.NtfyCooldownUntil.IsZero() {
			t.Fatalf("静默中：%+v", d)
		}
	})
}

func TestDecideNextAt(t *testing.T) {
	now := tm(1, 10, 0)
	cfg := baseCfg()
	cfg.TurnsOn, cfg.EventOn = false, false

	// 间隔：保存在 09:00，120 分钟 → 11:00。
	d := Decide(cfg, facts(tm(1, 9, 0), 1), State{}, now)
	if d.Status != StatusFresh || !d.NextAt.Equal(tm(1, 11, 0)) {
		t.Fatalf("NextAt 应是间隔届满：%+v", d)
	}
	// 再加定点 10:30：更早的取 10:30。
	cfg.FixedOn, cfg.FixedTimes = true, []string{"10:30"}
	d = Decide(cfg, facts(tm(1, 9, 0), 1), State{}, now)
	if !d.NextAt.Equal(tm(1, 10, 30)) {
		t.Fatalf("NextAt 应取更早的定点：%v", d.NextAt.In(sh))
	}
	// 今天的定点都过了：取明天最早的。
	cfg.FixedTimes = []string{"08:00", "09:30"}
	d = Decide(cfg, facts(tm(1, 9, 45), 1), State{}, now)
	if !d.NextAt.Equal(tm(1, 11, 45)) && !d.NextAt.Equal(tm(2, 8, 0)) {
		t.Fatalf("NextAt：%v", d.NextAt.In(sh))
	}
	if !d.NextAt.Equal(tm(1, 11, 45)) { // 间隔 11:45 比明天 08:00 更早
		t.Fatalf("NextAt 应取最早的 11:45：%v", d.NextAt.In(sh))
	}
	cfg.IntervalOn = false
	d = Decide(cfg, facts(tm(1, 9, 45), 1), State{}, now)
	if !d.NextAt.Equal(tm(2, 8, 0)) {
		t.Fatalf("只剩定点时应取明天 08:00：%v", d.NextAt.In(sh))
	}
	// 没有时间类规则：NextAt 为零。
	cfg.FixedOn = false
	if d = Decide(cfg, facts(tm(1, 9, 45), 1), State{}, now); !d.NextAt.IsZero() {
		t.Fatalf("没有时间类规则不该有 NextAt：%v", d.NextAt)
	}
	// 已到点或 idle 时没有 NextAt。
	cfg = baseCfg()
	if d = Decide(cfg, facts(tm(1, 5, 0), 1), State{}, now); !d.NextAt.IsZero() {
		t.Fatalf("已到点不该有 NextAt：%v", d.NextAt)
	}
	if d = Decide(cfg, facts(tm(1, 9, 0), 0), State{}, now); !d.NextAt.IsZero() {
		t.Fatalf("idle 不该有 NextAt：%v", d.NextAt)
	}
}

func TestDecideIsPureAndDeterministic(t *testing.T) {
	now := tm(1, 15, 30)
	cfg := baseCfg()
	cfg.FixedOn = true
	cfg.FixedTimes = []string{"21:00", "10:00"} // 故意乱序：Decide 内部规整，不能改动调用方的切片
	cfg.Weekdays = []int{5, 1, 2}
	cfg.UserOn = true
	f := facts(tm(1, 5, 0), 12)
	f.AnchorMoved = true
	st := State{AgentAt: tm(1, 9, 0)}

	a := Decide(cfg, f, st, now)
	b := Decide(cfg, f, st, now)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("同一输入两次结果不同：\n%+v\n%+v", a, b)
	}
	if cfg.FixedTimes[0] != "21:00" || cfg.Weekdays[0] != 5 {
		t.Fatalf("Decide 改动了调用方的配置：%+v", cfg)
	}
}

func TestFormatSpan(t *testing.T) {
	cases := map[time.Duration]string{
		0:                             "不到 1 分钟",
		59 * time.Second:              "不到 1 分钟",
		time.Minute:                   "1 分钟",
		59 * time.Minute:              "59 分钟",
		time.Hour:                     "1 小时",
		119 * time.Minute:             "1 小时",
		23*time.Hour + 59*time.Minute: "23 小时",
		24 * time.Hour:                "1 天",
		49 * time.Hour:                "2 天",
	}
	for d, want := range cases {
		if got := FormatSpan(d); got != want {
			t.Errorf("FormatSpan(%v) = %q 想要 %q", d, got, want)
		}
	}
}

func TestWindowAndWeekdayHelpers(t *testing.T) {
	if !inWindow(480, 480, 1440) || inWindow(479, 480, 1440) || !inWindow(1439, 480, 1440) {
		t.Fatal("当天时段边界不对")
	}
	if !inWindow(1320, 1320, 360) || !inWindow(0, 1320, 360) || !inWindow(359, 1320, 360) || inWindow(360, 1320, 360) || inWindow(1319, 1320, 360) {
		t.Fatal("跨午夜时段边界不对")
	}
	if !weekdayAllowed(nil, time.Sunday) || !weekdayAllowed([]int{0}, time.Sunday) || weekdayAllowed([]int{1}, time.Sunday) || !weekdayAllowed([]int{6}, time.Saturday) {
		t.Fatal("星期判断不对")
	}
}

// 同日时段：起点含、终点不含（09:00~18:00 在 18:00 整已经不算在时段内）。
func TestWindowEndIsExclusive(t *testing.T) {
	if inWindow(1080, 540, 1080) || !inWindow(1079, 540, 1080) || !inWindow(540, 540, 1080) || inWindow(539, 540, 1080) {
		t.Fatal("同日时段的终点应当不含、起点含")
	}
	// 判定里同样：18:00 整被「不在时段内」压住，17:59 不压。
	cfg := baseCfg()
	cfg.WindowOn, cfg.WindowFrom, cfg.WindowTo = true, "09:00", "18:00"
	f := facts(tm(1, 8, 0).Add(-10*time.Hour), 20)
	if d := Decide(cfg, f, State{}, tm(1, 18, 0)); d.Hold != HoldWindow {
		t.Fatalf("18:00 整应在时段外：%+v", d)
	}
	if d := Decide(cfg, f, State{}, tm(1, 17, 59)); d.Hold != HoldNone || !d.Agent {
		t.Fatalf("17:59 应在时段内：%+v", d)
	}
}

// 时段限制没打开时，时段字段（出厂是 08:00~24:00）不起作用：半夜到点也照常提醒。
func TestDecideWindowFieldsIgnoredWhenOff(t *testing.T) {
	now := tm(1, 3, 0)
	cfg := baseCfg()
	cfg.WindowOn, cfg.WindowFrom, cfg.WindowTo = false, "08:00", "24:00"
	f := facts(now.Add(-5*time.Hour), 20)
	if d := Decide(cfg, f, State{}, now); d.Status != StatusDue || d.Hold != HoldNone || !d.Agent {
		t.Fatalf("时段限制关着时半夜也该提醒：%+v", d)
	}
	cfg.WindowOn = true
	if d := Decide(cfg, f, State{}, now); d.Hold != HoldWindow {
		t.Fatalf("打开时段限制后 03:00 应在时段外：%+v", d)
	}
}

// 定点规则关着时，存下来的定点时刻不起作用。
func TestDecideFixedTimesIgnoredWhenOff(t *testing.T) {
	now := tm(1, 15, 0)
	cfg := baseCfg()
	cfg.IntervalOn, cfg.TurnsOn, cfg.EventOn = false, false, false
	cfg.FixedOn = false
	cfg.FixedTimes = []string{"09:00", "12:00"}
	f := facts(now.Add(-20*time.Hour), 3) // 两个定点都在保存之后
	if d := Decide(cfg, f, State{}, now); d.Status != StatusFresh {
		t.Fatalf("定点规则关着时不该到点：%+v", d)
	}
	cfg.FixedOn = true
	if d := Decide(cfg, f, State{}, now); d.Status != StatusDue || !reflect.DeepEqual(ruleNames(d), []string{RuleFixed}) {
		t.Fatalf("打开后应当因定点到点：%+v", d)
	}
}

// 交付锚点的前后只知道一端时，不写半截的箭头，用通用说法。
func TestDecideAnchorTextNeedsBothEnds(t *testing.T) {
	now := tm(1, 10, 0)
	cfg := baseCfg()
	cfg.IntervalOn, cfg.TurnsOn = false, false
	for _, ends := range [][2]string{{"abc1234", ""}, {"", "def5678"}} {
		f := facts(now.Add(-10*time.Minute), 2)
		f.AnchorMoved, f.AnchorFrom, f.AnchorTo = true, ends[0], ends[1]
		d := Decide(cfg, f, State{}, now)
		if len(d.Reasons) != 1 || d.Reasons[0].Text != "胶囊保存之后交付锚点又变了" {
			t.Fatalf("只知道一端（%q）时应当用通用说法：%+v", ends, d.Reasons)
		}
	}
}
