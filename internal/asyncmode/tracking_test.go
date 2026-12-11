package asyncmode

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// 追踪块（#330 R1）的文案：只测形状与上限，不钉整句话（措辞以后还会调）。

func TestStaleText(t *testing.T) {
	if got := StaleText(nil, 0, TrackStaleDefault); got != "" {
		t.Fatalf("没有久未更新的任务应返回空串: %q", got)
	}
	items := []StaleTask{
		{Seq: 12, State: "doing", Title: "甲", Progress: "做到第三步\n下一步是联调", Idle: 5 * time.Hour},
		{Seq: 15, State: "review", Title: "乙", Progress: "", Idle: 4 * time.Hour},
		{Seq: 18, State: "doing", Title: "丙", Progress: strings.Repeat("长", 200), Idle: 3*time.Hour + 5*time.Minute},
		{Seq: 21, State: "doing", Title: "丁", Idle: 3 * time.Hour},
	}
	got := StaleText(items, 6, 3*time.Hour)
	for _, want := range []string{"超过 3 小时", "#12 进行中 5 小时没更新", "#15 验证中 4 小时没更新", "#18 进行中 3 小时没更新", "等共 6 个"} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q：%s", want, got)
		}
	}
	if strings.Contains(got, "#21") {
		t.Errorf("只点名前 %d 个：%s", TrackNameMax, got)
	}
	if strings.Contains(got, "\n") {
		t.Errorf("进展里的换行要压成一行：%q", got)
	}
	if !strings.Contains(got, "〔现做到：做到第三步 下一步是联调〕") {
		t.Errorf("应带恢复锚点（换行压成空格）：%s", got)
	}
	// 没写进展的任务不带锚点括号；过长的进展被截断
	if strings.Count(got, "〔现做到：") != 2 {
		t.Errorf("只有写了进展的任务带锚点：%s", got)
	}
	if strings.Contains(got, strings.Repeat("长", TrackAnchorRunes+1)) {
		t.Errorf("恢复锚点应截断到 %d 字：%s", TrackAnchorRunes, got)
	}
}

func TestOrphanText(t *testing.T) {
	if got := OrphanText(nil, 0); got != "" {
		t.Fatalf("没有孤儿应返回空串: %q", got)
	}
	items := []OrphanParent{
		{Seq: 692, State: "doing", Kind: OrphanAllDone, Total: 9, Done: 9},
		{Seq: 334, State: "doing", Kind: OrphanLastOne, Total: 9, Done: 8, OpenSeq: 340},
		{Seq: 401, State: "todo", Kind: OrphanIdle, Total: 9, Done: 3, Idle: 2 * 24 * time.Hour},
		{Seq: 402, State: "doing", Kind: OrphanAllDone, Total: 2, Done: 2},
	}
	got := OrphanText(items, 5)
	for _, want := range []string{
		"#692 的 9 个子任务已全部完成、可以完成父任务（自己还是进行中）",
		"#334 只剩 1 个子任务 #340 没完成（8/9）",
		"#401 的未完成子任务 2 天没人动（3/9）",
		"等共 5 个",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q：%s", want, got)
		}
	}
	if strings.Contains(got, "#402") {
		t.Errorf("只点名前 %d 个：%s", TrackNameMax, got)
	}

	// 子任务里有搁置的：全部「结束」但不是全部「完成」，不能提示「可以完成父任务」；子任务全被废弃（Total 为 0，#424）单独一句。
	mixed := OrphanText([]OrphanParent{
		{Seq: 10, State: "doing", Kind: OrphanAllDone, Total: 4, Done: 3},
		{Seq: 11, State: "todo", Kind: OrphanAllDone, Total: 0, Done: 0},
	}, 2)
	for _, want := range []string{"#10 的 4 个子任务已全部结束（完成 3）、自己还是进行中", "#11 的子任务已全部废弃、自己还是待办", "不做了就置废弃"} {
		if !strings.Contains(mixed, want) {
			t.Errorf("缺少 %q：%s", want, mixed)
		}
	}
	if strings.Contains(mixed, "可以完成父任务") {
		t.Errorf("有搁置 / 全废弃的子任务时不该提示「可以完成父任务」：%s", mixed)
	}
}

// 暂缓任务该看一眼（#424）：可恢复与该复评两类各点名前几个；两类都没有时不出这一行。
func TestShelvedText(t *testing.T) {
	if got := ShelvedText(nil, 0, nil, 0, 30); got != "" {
		t.Fatalf("没有可恢复也没有该复评应返回空串: %q", got)
	}
	rec := []ShelvedTask{{Seq: 12, Title: "把 holder 接口接到新协议上去并补齐全部相关测试与文档说明", Why: "有 Mac 环境"}, {Seq: 14, Title: "二期"}, {Seq: 15, Title: "三期"}, {Seq: 16, Title: "四期"}}
	rev := []ShelvedTask{{Seq: 7, Title: "KernelSU 适配", Why: "等上游发布"}, {Seq: 9, Title: "旧事", Why: "前置 #3 已废弃"}}
	got := ShelvedText(rec, 5, rev, 2, 30)
	for _, want := range []string{
		"暂缓任务该看一眼：",
		"可恢复（前置都已满足 / 已到点）：#12「把 holder", "…」〔有 Mac 环境〕", // 标题超长被截断，恢复条件跟在后面
		"#14「二期」", "#15「三期」", "等共 5 个",
		"该复评（只有文字条件且超过 30 天没动，或前置已废弃）：#7「KernelSU 适配」〔等上游发布〕、#9「旧事」〔前置 #3 已废弃〕",
		"置废弃（abandoned，写结论）",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q：%s", want, got)
		}
	}
	if strings.Contains(got, "#16") {
		t.Errorf("每类只点名前 %d 个：%s", TrackNameMax, got)
	}
	// 只有一类时另一类的小节不出现
	if only := ShelvedText(nil, 0, rev, 2, 30); strings.Contains(only, "可恢复") || !strings.Contains(only, "该复评") {
		t.Errorf("只有该复评时不该出现「可恢复」小节：%s", only)
	}
}

func TestWaitingText(t *testing.T) {
	if got := WaitingText(nil, 0, 0, nil, 0, 0); got != "" {
		t.Fatalf("什么都不在等应返回空串: %q", got)
	}
	asks := []PendingAsk{
		{Ref: "Q229", Age: 12 * time.Minute, Risk: "L1"},
		{Ref: "Q232", Age: 3 * time.Minute, Risk: "L2"},
	}
	got := WaitingText(asks, 2, 12*time.Minute, nil, 0, 0)
	if !strings.Contains(got, "确认卡 Q229（已等 12 分钟）、Q232（L2，已等 3 分钟）") {
		t.Errorf("确认卡应带编号与已等时长，L2 要标出：%s", got)
	}
	if strings.Contains(got, "评审任务") || strings.Contains(got, "点名催一下") {
		t.Errorf("没有评审任务、等得也不久，不应出现评审与催促：%s", got)
	}

	// 评审任务只在调用方传入时才出现（反馈回执的 tasks: 行已经点名它们）。
	reviews := []ReviewTask{{Seq: 324, Idle: 3 * 24 * time.Hour}, {Seq: 329, Idle: 2 * time.Hour}}
	got = WaitingText(asks, 2, 12*time.Minute, reviews, 2, 3*24*time.Hour)
	if !strings.Contains(got, "评审任务 #324 #329（最久 3 天没动）") {
		t.Errorf("应列出评审任务与最久闲置：%s", got)
	}

	// 等得太久：提醒点名催一下；多于点名上限时给总数。
	many := make([]PendingAsk, 0, 6)
	for i := 0; i < 6; i++ {
		many = append(many, PendingAsk{Ref: "Q" + string(rune('1'+i)), Age: 30 * time.Hour})
	}
	got = WaitingText(many, 9, 30*time.Hour, nil, 0, 0)
	if !strings.Contains(got, "等共 9 张") || !strings.Contains(got, "最久一张已等 1 天") || !strings.Contains(got, "点名催一下") {
		t.Errorf("应给总数并提醒催一下：%s", got)
	}
	if strings.Contains(got, "Q6") || strings.Contains(got, "Q5") {
		t.Errorf("只点名前 %d 张：%s", TrackNameMax+1, got)
	}
}

func TestTrackLineAndBlock(t *testing.T) {
	if TrackLine("") != "" || TrackLine("  ") != "" {
		t.Fatal("空正文不应生成追踪行")
	}
	if got := TrackLine("在等用户：x"); got != "track: 在等用户：x" {
		t.Fatalf("前缀不对: %q", got)
	}
	if TrackBlock(nil) != nil || TrackBlock([]string{"", "  "}) != nil {
		t.Fatal("没有内容时块应为 nil（回执逐字节不变）")
	}

	// 单行截断
	long := TrackLine(strings.Repeat("字", 1000))
	blk := TrackBlock([]string{long})
	if len(blk) != 1 || utf8.RuneCountInString(blk[0]) > TrackLineRunes+1 {
		t.Fatalf("单行应截断到 %d 字: %d", TrackLineRunes, utf8.RuneCountInString(blk[0]))
	}

	// 行数封顶：超出的折叠成最后一句
	var lines []string
	for i := 0; i < TrackBlockLines+3; i++ {
		lines = append(lines, TrackLine("行"+string(rune('A'+i))))
	}
	blk = TrackBlock(lines)
	if len(blk) != TrackBlockLines {
		t.Fatalf("块最多 %d 行，实际 %d", TrackBlockLines, len(blk))
	}
	if !strings.Contains(blk[len(blk)-1], "另有 4 条追踪提示未列出") {
		t.Fatalf("最后一行应折叠剩余的行: %q", blk[len(blk)-1])
	}
	if blk[0] != "track: 行A" || blk[TrackBlockLines-2] != "track: 行"+string(rune('A'+TrackBlockLines-2)) {
		t.Fatalf("前几行应保持原序: %v", blk)
	}
}

func TestFormatDueLeft(t *testing.T) {
	for _, c := range []struct {
		left time.Duration
		want string
	}{
		{-30 * time.Second, "刚逾期"},
		{-time.Minute, "已逾期 1 分钟"},
		{-3*time.Hour - time.Second, "已逾期 3 小时"},
		{-50 * time.Hour, "已逾期 2 天"},
		{0, "即将到期"},
		{59 * time.Second, "即将到期"},
		{time.Minute, "还剩 1 分钟"},
		{5*time.Hour + 20*time.Minute, "还剩 5 小时"},
		{26 * time.Hour, "还剩 1 天"},
	} {
		if got := FormatDueLeft(c.left); got != c.want {
			t.Errorf("FormatDueLeft(%v) = %q，想要 %q", c.left, got, c.want)
		}
	}
}

func TestDueText(t *testing.T) {
	if got := DueText(nil, 0); got != "" {
		t.Fatalf("没有逾期 / 临近的任务应返回空串: %q", got)
	}
	items := []DueTask{
		{Seq: 12, State: "doing", Title: "写迁移脚本", Left: -3 * time.Hour},
		{Seq: 15, State: "todo", Title: "联调\n接口", Left: 5 * time.Hour},
		{Seq: 18, State: "review", Title: strings.Repeat("长", 80), Left: 20 * time.Hour},
		{Seq: 21, State: "todo", Title: "第四个", Left: 21 * time.Hour},
	}
	got := DueText(items, 6)
	for _, want := range []string{"截止：", "#12 进行中「写迁移脚本」已逾期 3 小时", "#15 待办「联调 接口」还剩 5 小时", "#18 验证中「", "等共 6 个", "备注（note）", "改期"} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q：%s", want, got)
		}
	}
	if strings.Contains(got, "#21") {
		t.Errorf("只点名前 %d 个：%s", TrackNameMax, got)
	}
	if strings.Contains(got, "\n") {
		t.Errorf("标题里的换行要压成一行：%q", got)
	}
	if strings.Contains(got, strings.Repeat("长", TrackTitleRunes+1)) {
		t.Errorf("标题应截断到 %d 字：%s", TrackTitleRunes, got)
	}
	// 个数没超过上限时不写「等共」。
	if one := DueText(items[:1], 1); strings.Contains(one, "等共") {
		t.Errorf("总数等于点名个数时不写总数：%s", one)
	}
	// 一行的最终长度要受 TrackBlock 的硬上限约束，不会因为标题长撑爆。
	if n := utf8.RuneCountInString(TrackLine(got)); n > TrackLineRunes+10 {
		t.Errorf("整行过长（%d 字）：%s", n, got)
	}
}

func TestReadyText(t *testing.T) {
	if got := ReadyText(nil, 0); got != "" {
		t.Fatalf("没有可开工的任务应返回空串: %q", got)
	}
	items := []ReadyTask{{Seq: 3, Title: "甲"}, {Seq: 4, Title: "乙\n丙"}, {Seq: 5, Title: "丁"}, {Seq: 6, Title: "戊"}}
	got := ReadyText(items, 7)
	for _, want := range []string{"可开工（前置都已满足 / 已到点）：", "#3「甲」", "#4「乙 丙」", "#5「丁」", "等共 7 个", "置进行中"} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q：%s", want, got)
		}
	}
	if strings.Contains(got, "#6") || strings.Contains(got, "\n") {
		t.Errorf("只点名前 %d 个且压成一行：%q", TrackNameMax, got)
	}
}

// 五行追踪行正好放得下（久未更新 / 截止 / 可开工 / 待收口 / 在等用户），不会触发「另有 N 条」的折叠。
func TestTrackBlockFitsScheduleLines(t *testing.T) {
	lines := []string{
		TrackLine("进行中久未更新……"), TrackLine("截止：……"), TrackLine("可开工……"), TrackLine("父任务待收口……"), TrackLine("在等用户：……"),
	}
	got := TrackBlock(lines)
	if len(got) != 5 {
		t.Fatalf("5 行应原样保留: %d %v", len(got), got)
	}
	for _, l := range got {
		if strings.Contains(l, "另有") {
			t.Fatalf("不该折叠: %v", got)
		}
	}
}
