package capsule

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAgentText(t *testing.T) {
	now := tm(1, 15, 30)
	cfg := baseCfg()
	cfg.FixedOn, cfg.FixedTimes = true, []string{"15:00"}

	t.Run("有胶囊：现状 + 原因 + 该做什么", func(t *testing.T) {
		f := facts(now.Add(-3*time.Hour-10*time.Minute), 9)
		f.AnchorMoved = true
		d := Decide(cfg, f, State{}, now)
		got := AgentText(f, d, now)
		for _, want := range []string{"恢复胶囊 r12 已 3 小时没更新", "自保存起 9 轮", "交付锚点已变", "定点 15:00", `workflow_context(action: "checkpoint_save")`, "保存一份新的", "保存后本提示自动消失"} {
			if !strings.Contains(got, want) {
				t.Errorf("缺少 %q：%s", want, got)
			}
		}
		if strings.Contains(got, "\n") {
			t.Errorf("必须是一行：%q", got)
		}
	})
	t.Run("间隔类理由不重复列出（开头已经写了「已 N 没更新」）", func(t *testing.T) {
		f := facts(now.Add(-3*time.Hour), 1)
		d := Decide(baseCfg(), f, State{}, now)
		got := AgentText(f, d, now)
		if strings.Contains(got, "超过") {
			t.Errorf("不该把间隔理由原文再抄一遍：%s", got)
		}
	})
	t.Run("没有胶囊", func(t *testing.T) {
		f := Facts{FirstActivityAt: now.Add(-5 * time.Hour), TurnsSince: 14}
		d := Decide(baseCfg(), f, State{}, now)
		got := AgentText(f, d, now)
		for _, want := range []string{"这个会话还没有恢复胶囊", "首次汇报在 5 小时前", "已汇报 14 轮", "保存第一份"} {
			if !strings.Contains(got, want) {
				t.Errorf("缺少 %q：%s", want, got)
			}
		}
		if strings.Contains(got, "r0") || strings.Contains(got, "没更新") {
			t.Errorf("没有胶囊时不该出现版本号或「没更新」：%s", got)
		}
	})
	t.Run("轮数里有主分消息：点明其中几条（#404）", func(t *testing.T) {
		f := facts(now.Add(-3*time.Hour), 9)
		f.BranchTurns = 6
		d := Decide(baseCfg(), f, State{}, now)
		if got := AgentText(f, d, now); !strings.Contains(got, "自保存起 9 轮，其中主分消息 6 条") {
			t.Errorf("缺少主分消息说明：%s", got)
		}
		nocap := Facts{FirstActivityAt: now.Add(-5 * time.Hour), TurnsSince: 4, BranchTurns: 2}
		d = Decide(baseCfg(), nocap, State{}, now)
		if got := AgentText(nocap, d, now); !strings.Contains(got, "已汇报 4 轮，其中主分消息 2 条") {
			t.Errorf("没有胶囊时的主分消息说明：%s", got)
		}
		// 没有主分消息：文案与从前逐字相同。
		plain := facts(now.Add(-3*time.Hour), 9)
		d = Decide(baseCfg(), plain, State{}, now)
		if got := AgentText(plain, d, now); strings.Contains(got, "主分消息") {
			t.Errorf("没有主分消息时不该提：%s", got)
		}
	})
	t.Run("一轮汇报都没有但 Agent 仍在干活：说清为什么现在提醒（#404）", func(t *testing.T) {
		f := facts(now.Add(-4*time.Hour), 0)
		f.AgentActive = true
		d := Decide(baseCfg(), f, State{}, now)
		if d.Status != StatusDue {
			t.Fatalf("应到点：%+v", d)
		}
		for name, got := range map[string]string{"智能体": AgentText(f, d, now), "用户": UserText(f, d, now)} {
			if !strings.Contains(got, "智能体仍在干活、没有新汇报") || !strings.Contains(got, "恢复胶囊 r12 已 4 小时没更新") {
				t.Errorf("%s文案缺少现状或原因：%s", name, got)
			}
			if strings.Contains(got, "轮") {
				t.Errorf("%s文案里没有汇报轮数可说：%s", name, got)
			}
		}
	})
	t.Run("阶段切换标签", func(t *testing.T) {
		f := facts(now.Add(-20*time.Minute), 2)
		f.PhaseSwitched = true
		cfg2 := baseCfg()
		d := Decide(cfg2, f, State{}, now)
		if got := AgentText(f, d, now); !strings.Contains(got, "阶段已切换") {
			t.Errorf("缺少阶段标签：%s", got)
		}
	})
	t.Run("字数上限与 rune 安全", func(t *testing.T) {
		if got := truncateRunes(strings.Repeat("提", 400), LineMaxRunes); utf8.RuneCountInString(got) != LineMaxRunes || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) {
			t.Errorf("截断：%d %v", utf8.RuneCountInString(got), utf8.ValidString(got))
		}
		if got := truncateRunes("短", LineMaxRunes); got != "短" {
			t.Errorf("不够长不该截断：%q", got)
		}
		// 实际文案远小于上限。
		f := facts(now.Add(-100*time.Hour), 250)
		f.AnchorMoved, f.PhaseSwitched = true, true
		d := Decide(cfg, f, State{}, now)
		if n := utf8.RuneCountInString(AgentText(f, d, now)); n > LineMaxRunes {
			t.Errorf("超出上限：%d", n)
		}
	})
}

func TestLine(t *testing.T) {
	if Line("") != "" || Line("  \n ") != "" {
		t.Fatal("空正文应返回空串")
	}
	if got := Line(" hello "); got != "capsule: hello" {
		t.Fatalf("前缀：%q", got)
	}
	if LinePrefix != "capsule: " {
		t.Fatal("前缀被改动：回执里的解析与文档都依赖它")
	}
}

func TestUserAndNudgeText(t *testing.T) {
	now := tm(1, 15, 30)
	f := facts(now.Add(-3*time.Hour), 9)
	d := Decide(baseCfg(), f, State{}, now)
	u := UserText(f, d, now)
	if !strings.HasPrefix(u, "恢复胶囊 r12 已 3 小时没更新") || !strings.HasSuffix(u, "要提醒智能体存一份吗？") || !strings.Contains(u, "自保存起 9 轮") {
		t.Fatalf("黄条文案：%s", u)
	}
	n := NudgeText(f, now)
	for _, want := range []string{"【恢复胶囊提醒】", "r12", "3 小时没更新", `checkpoint_save`, "task_revision", "不用特意回复"} {
		if !strings.Contains(n, want) {
			t.Errorf("追加指令缺少 %q：%s", want, n)
		}
	}
	nf := Facts{FirstActivityAt: now.Add(-2 * time.Hour), TurnsSince: 4}
	nd := Decide(baseCfg(), nf, State{}, now)
	if got := UserText(nf, nd, now); !strings.HasPrefix(got, "这个会话还没有恢复胶囊") {
		t.Fatalf("没有胶囊的黄条：%s", got)
	}
	if got := NudgeText(nf, now); !strings.Contains(got, "还没有恢复胶囊") {
		t.Fatalf("没有胶囊的追加指令：%s", got)
	}
	// 一行：追加指令进收件箱是一条消息，可以多句但不该带换行。
	if strings.Contains(n, "\n") || strings.Contains(u, "\n") {
		t.Fatal("文案不该带换行")
	}
}

// 「已 不到 1 分钟没更新」读着别扭：带单位的数字前留一个空格，「不到」直接贴上。
func TestSpanLeadReadsNaturally(t *testing.T) {
	now := tm(1, 15, 30)
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"已保存·不到一分钟", subject(Facts{HasCapsule: true, Revision: 3, SavedAt: now.Add(-10 * time.Second)}, now), "恢复胶囊 r3 已不到 1 分钟没更新"},
		{"已保存·几小时", subject(Facts{HasCapsule: true, Revision: 3, SavedAt: now.Add(-3 * time.Hour)}, now), "恢复胶囊 r3 已 3 小时没更新"},
		{"没有胶囊·不到一分钟", subject(Facts{FirstActivityAt: now.Add(-5 * time.Second)}, now), "这个会话还没有恢复胶囊（首次汇报在不到 1 分钟前）"},
		{"没有胶囊·几小时", subject(Facts{FirstActivityAt: now.Add(-2 * time.Hour)}, now), "这个会话还没有恢复胶囊（首次汇报在 2 小时前）"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s：得到 %q，想要 %q", c.name, c.got, c.want)
		}
	}
	if got := NudgeText(Facts{HasCapsule: true, Revision: 5, SavedAt: now.Add(-20 * time.Second)}, now); !strings.Contains(got, "当前最新是 r5，已不到 1 分钟没更新") {
		t.Errorf("追加指令里的时长：%s", got)
	}
	cfg := baseCfg()
	cfg.IntervalMinutes = 15
	f := Facts{HasCapsule: true, Revision: 2, SavedAt: now.Add(-16 * time.Minute), TurnsSince: 1}
	d := Decide(cfg, f, State{}, now)
	if len(d.Reasons) == 0 || d.Reasons[0].Text != "距上一次保存已 16 分钟（超过 15 分钟）" {
		t.Errorf("间隔规则的理由：%+v", d.Reasons)
	}
}

// 截断的边界：恰好等于上限不动，多一个字才截成「上限 − 1 个字 + …」；上限不是正数表示不设上限（只去首尾空白）。
func TestTruncateRunesBoundaries(t *testing.T) {
	if got := truncateRunes("一二三四五", 5); got != "一二三四五" {
		t.Errorf("恰好等于上限不该截断：%q", got)
	}
	if got := truncateRunes("一二三四五六", 5); got != "一二三四…" {
		t.Errorf("多一个字应截成上限 − 1 个字加省略号：%q", got)
	}
	for _, max := range []int{0, -1} {
		if got := truncateRunes("  一二三  ", max); got != "一二三" {
			t.Errorf("上限 %d 表示不设上限，只去首尾空白：%q", max, got)
		}
	}
}

// 括号里的标签要短、不编造：定点理由只留「定点 15:00」，不抄「已过……之后还没有保存过新的胶囊」那半句；
// 没有积累轮数就不写「0 轮」；没有任何活动时间时不写「首次汇报在……前」。
func TestAgentTextTagsAndSubjectEdges(t *testing.T) {
	now := tm(1, 15, 30)
	fixedReason := Decision{Reasons: []Reason{{Rule: RuleFixed, Text: "已过定点 15:00，之后还没有保存过新的胶囊"}}}

	t.Run("定点标签只留时刻", func(t *testing.T) {
		got := AgentText(facts(now.Add(-40*time.Minute), 0), fixedReason, now)
		if !strings.Contains(got, "（定点 15:00）") || strings.Contains(got, "之后还没有保存") {
			t.Errorf("定点理由应只剩「定点 15:00」，并且没有轮数标签：%s", got)
		}
	})
	t.Run("零轮不写轮数标签", func(t *testing.T) {
		for name, f := range map[string]Facts{
			"有胶囊": facts(now.Add(-40*time.Minute), 0),
			"没胶囊": {FirstActivityAt: now.Add(-time.Hour)},
		} {
			if got := AgentText(f, fixedReason, now); strings.Contains(got, " 0 轮") {
				t.Errorf("%s：零轮不该写「0 轮」：%s", name, got)
			}
			if got := UserText(f, fixedReason, now); strings.Contains(got, " 0 轮") {
				t.Errorf("%s：黄条里零轮也不该写「0 轮」：%s", name, got)
			}
		}
	})
	t.Run("没有活动时间不编造首次汇报", func(t *testing.T) {
		got := AgentText(Facts{}, Decision{}, now)
		if strings.Contains(got, "首次汇报") || !strings.HasPrefix(got, "这个会话还没有恢复胶囊——") {
			t.Errorf("没有胶囊也没有活动时间：只说还没有胶囊，不写首次汇报：%s", got)
		}
	})
}
