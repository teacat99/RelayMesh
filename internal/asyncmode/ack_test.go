package asyncmode

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// 重点消息「已确认」静默回执的文案（#377，D-568）。

func TestAckLineSingleAndBatchMergeIntoOneLine(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)

	if got := AckLine(nil, now); got != "" {
		t.Fatalf("没有确认时不输出这一行: %q", got)
	}

	one := AckLine([]AckItem{{Title: "部署完成", At: now.Add(-3 * time.Minute)}}, now)
	const wantOne = "ack: 用户已确认 1 条重点消息：「部署完成」（3 分钟前）；只表示用户已读到，不等于批准，也无需回复。"
	if one != wantOne {
		t.Fatalf("单条文案不对:\n got: %s\nwant: %s", one, wantOne)
	}

	// 批量确认合并成一行：总数在开头，逐条点名用顿号隔开，时间从早到晚（调用方的顺序）
	two := AckLine([]AckItem{
		{Title: "部署完成", At: now.Add(-3 * time.Minute)},
		{Title: "迁移通过", At: now.Add(-20 * time.Second)},
	}, now)
	const wantTwo = "ack: 用户已确认 2 条重点消息：「部署完成」（3 分钟前）、「迁移通过」（不到 1 分钟前）；只表示用户已读到，不等于批准，也无需回复。"
	if two != wantTwo {
		t.Fatalf("批量文案不对:\n got: %s\nwant: %s", two, wantTwo)
	}
	if strings.Count(two, "\n") != 0 {
		t.Fatalf("回执行必须单行: %q", two)
	}
}

func TestAckLineNamesAtMostThreeAndKeepsTheTotal(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
	var items []AckItem
	for i, name := range []string{"一", "二", "三", "四", "五"} {
		items = append(items, AckItem{Title: "标题" + name, At: now.Add(-time.Duration(5-i) * time.Hour)})
	}
	got := AckLine(items, now)
	if !strings.Contains(got, "用户已确认 5 条重点消息（列出前 3 条）") {
		t.Fatalf("开头应写总数并说明只列前几条: %s", got)
	}
	for _, in := range []string{"标题一", "标题二", "标题三"} {
		if !strings.Contains(got, "「"+in+"」") {
			t.Errorf("前三条应点名 %s: %s", in, got)
		}
	}
	for _, out := range []string{"标题四", "标题五"} {
		if strings.Contains(got, out) {
			t.Errorf("第四条起不点名 %s: %s", out, got)
		}
	}
	if !strings.Contains(got, "5 小时前") || !strings.Contains(got, "3 小时前") {
		t.Errorf("时间应折成「N 小时前」: %s", got)
	}
}

// 标题进回执前要压成一小段：折叠空白与换行（不能把回执行拆成两行）、超长截断、空标题给占位、时钟倒退不出现负数。
func TestAckLineSanitizesTitlesAndClockSkew(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
	got := AckLine([]AckItem{
		{Title: "多行\n标题\t带  空白", At: now.Add(-time.Minute)},
		{Title: "   ", At: now.Add(-time.Minute)},
		{Title: strings.Repeat("长", 80), At: now.Add(time.Minute)}, // 确认时间比现在还晚（时钟漂移）
	}, now)
	if strings.ContainsAny(got, "\r\n\t") {
		t.Fatalf("回执行里不能有换行与制表符: %q", got)
	}
	for _, want := range []string{"「多行 标题 带 空白」", "「（无标题）」", "「" + strings.Repeat("长", AckTitleRunes) + "…」", "（不到 1 分钟前）"} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %s: %s", want, got)
		}
	}
	if strings.Contains(got, "-") && strings.Contains(got, "分钟前") && strings.Contains(got, "-1") {
		t.Errorf("时钟倒退时不该出现负数: %s", got)
	}
}

// 最坏情况（点名三条、标题都写满、时间都是最长的）也塞得进字数上限，而且整行仍以「不等于批准」的说明收尾，
// 不会因为截断把这句安全说明丢掉（INV-3：已读确认不是对不可逆操作的放行）。
func TestAckLineWorstCaseFitsBudgetAndKeepsTheSafetyClause(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
	items := make([]AckItem, 0, 40)
	for i := 0; i < 40; i++ {
		items = append(items, AckItem{Title: strings.Repeat("字", 200), At: now.Add(-23*time.Hour - 59*time.Minute)})
	}
	got := AckLine(items, now)
	if n := utf8.RuneCountInString(got); n > AckLineRunes {
		t.Fatalf("最坏情况 %d 字，超过上限 %d: %s", n, AckLineRunes, got)
	}
	if !strings.HasSuffix(got, "只表示用户已读到，不等于批准，也无需回复。") {
		t.Fatalf("最坏情况下也要以安全说明收尾（不能被截断吞掉）: %s", got)
	}
	if !strings.HasPrefix(got, AckPrefix+"用户已确认 40 条重点消息") {
		t.Fatalf("开头应写总数: %s", got)
	}
}

// 文案本身守住两个语义：只是知悉（无需回复），且不等于批准。改措辞时这两点不能被悄悄删掉。
func TestAckLineSaysItIsNotAnApprovalAndNeedsNoReply(t *testing.T) {
	got := AckLine([]AckItem{{Title: "x", At: time.Now()}}, time.Now())
	for _, must := range []string{"不等于批准", "无需回复", "已读到", AckPrefix} {
		if !strings.Contains(got, must) {
			t.Errorf("确认回执缺少 %q: %s", must, got)
		}
	}
}
