package asyncmode

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func gateTasksOf(state string, seqs ...int) []GateTask {
	out := make([]GateTask, 0, len(seqs))
	for _, s := range seqs {
		out = append(out, GateTask{ID: uint(s) + 1000, Seq: s, State: state, Title: "任务标题"})
	}
	return out
}

func TestWrapupState(t *testing.T) {
	two := gateTasksOf("doing", 4, 9)
	cases := []struct {
		name        string
		w           Wrapup
		state       WrapupState
		taskBlock   int
		answerBlock int
		waived      int
	}{
		{"收尾门关着、什么都没有", Wrapup{}, WrapupReady, 0, 0, 0},
		{"收尾门开着、任务清零", Wrapup{Strict: true}, WrapupReady, 0, 0, 0},
		{"有未完成任务就还不能收尾", Wrapup{Strict: true, Tasks: two, Total: 2}, WrapupBlocked, 2, 0, 0},
		{"收尾门关着：未完成任务不挡收尾", Wrapup{Tasks: two, Total: 2}, WrapupReady, 0, 0, 0},
		{"被本次放行：可以收尾，但要如实标出放行了几项", Wrapup{Strict: true, Released: true, Tasks: two, Total: 2}, WrapupReleased, 0, 0, 2},
		{"放行了但本来就没有任务：算清零，不是放行", Wrapup{Strict: true, Released: true}, WrapupReady, 0, 0, 0},
		{"收件箱有未读：门关着也不能收尾", Wrapup{Unread: 1}, WrapupBlocked, 0, 0, 0},
		{"放行不豁免收件箱未读", Wrapup{Strict: true, Released: true, Tasks: two, Total: 2, Unread: 3, UnreadAnswers: 1}, WrapupBlocked, 0, 0, 2},
		{"答复没接上：门开着挡收尾", Wrapup{Strict: true, AnsweredTotal: 1, Answered: []AnsweredTask{{Seq: 7, Ref: "Q3"}}}, WrapupBlocked, 0, 1, 0},
		{"答复没接上：门关着只是软提醒，不挡", Wrapup{AnsweredTotal: 1, Answered: []AnsweredTask{{Seq: 7, Ref: "Q3"}}}, WrapupReady, 0, 0, 0},
		{"答复没接上：被放行", Wrapup{Strict: true, Released: true, AnsweredTotal: 1, Answered: []AnsweredTask{{Seq: 7, Ref: "Q3"}}}, WrapupReleased, 0, 0, 1},
		{"任务查询出错：按放行处理，但不是 ready", Wrapup{Strict: true, QueryFailed: true}, WrapupReleased, 0, 0, 0},
		{"任务查询出错时门关着：就是 ready", Wrapup{QueryFailed: true}, WrapupReady, 0, 0, 0},
		{"负数当 0，不能崩", Wrapup{Strict: true, Total: -1, AnsweredTotal: -2}, WrapupReady, 0, 0, 0},
	}
	for _, tc := range cases {
		if got := tc.w.State(); got != tc.state {
			t.Errorf("%s：State=%s，期望 %s", tc.name, got, tc.state)
		}
		if got := tc.w.TaskBlockers(); got != tc.taskBlock {
			t.Errorf("%s：TaskBlockers=%d，期望 %d", tc.name, got, tc.taskBlock)
		}
		if got := tc.w.AnswerBlockers(); got != tc.answerBlock {
			t.Errorf("%s：AnswerBlockers=%d，期望 %d", tc.name, got, tc.answerBlock)
		}
		if got := tc.w.Waived(); got != tc.waived {
			t.Errorf("%s：Waived=%d，期望 %d", tc.name, got, tc.waived)
		}
		if tc.w.Pending() != tc.taskBlock+tc.answerBlock {
			t.Errorf("%s：Pending 应是两类阻塞之和", tc.name)
		}
	}
}

func TestWrapupLineReady(t *testing.T) {
	line := WrapupLine(Wrapup{Strict: true})
	for _, want := range []string{"wrapup: 可以收尾", "没有挡着收尾的任务", "收件箱已读完", "wait:false", "不必再等用户回复"} {
		if !strings.Contains(line, want) {
			t.Fatalf("缺少 %q：%s", want, line)
		}
	}
	if strings.Contains(line, "\n") {
		t.Fatalf("回执行必须是单行：%q", line)
	}
	// 严格收尾门关着：任务不挡收尾，但不能谎称「没有任务」——如实说门关着。
	off := WrapupLine(Wrapup{Strict: false})
	for _, want := range []string{"wrapup: 可以收尾", "收件箱已读完", "严格收尾门关着", "未完成的任务不挡收尾", "不必再等用户回复"} {
		if !strings.Contains(off, want) {
			t.Fatalf("门关着缺少 %q：%s", want, off)
		}
	}
	if strings.Contains(off, "没有挡着收尾的任务") || strings.Contains(off, "已清零") {
		t.Fatalf("门关着不能说成任务没有了：%s", off)
	}
}

func TestWrapupLineBlockedNamesEverythingThatBlocks(t *testing.T) {
	w := Wrapup{
		Strict: true, Tasks: gateTasksOf("doing", 2, 5, 8), Total: 3,
		Unread: 2, UnreadAnswers: 1,
		Answered: []AnsweredTask{{Seq: 164, Ref: "Q89"}}, AnsweredTotal: 1,
	}
	line := WrapupLine(w)
	for _, want := range []string{
		"wrapup: 还不能收尾——",
		"收件箱 2 条未读（含 1 条确认卡答复）", "workflow_context action:\"inbox\"",
		"3 个未完成任务挡着（#2 #5 #8）", "做完置完成", "确认卡（async_ask）", "「评审」", "Q<N>", "「暂缓」",
		// #389：暂缓的完整定义只在这一行里写（两种情形：决定先不做、有明确外部等待条件），并要求写明恢复条件。
		"决定先不做、或有明确外部等待条件（时间 / 外部事件）的置「暂缓」并写明恢复条件",
		"确认卡已答复、任务还在评审 / 暂缓 Q89→#164", AnsweredNote,
		"处理完再收尾",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("缺少 %q：%s", want, line)
		}
	}
	if strings.Contains(line, "\n") {
		t.Fatalf("回执行必须是单行：%q", line)
	}
	// 三类阻塞的顺序固定：先收件箱（读一下就行），再任务，最后答复。
	i, j, k := strings.Index(line, "收件箱"), strings.Index(line, "未完成任务"), strings.Index(line, "确认卡已答复")
	if !(i < j && j < k) {
		t.Fatalf("顺序应是 收件箱 → 任务 → 答复：%d %d %d", i, j, k)
	}
}

func TestWrapupLineOnlyMentionsWhatBlocks(t *testing.T) {
	onlyUnread := WrapupLine(Wrapup{Strict: true, Unread: 1})
	if !strings.Contains(onlyUnread, "收件箱 1 条未读") || strings.Contains(onlyUnread, "未完成任务") || strings.Contains(onlyUnread, "确认卡已答复") || strings.Contains(onlyUnread, "含") {
		t.Fatalf("只有未读时不该提任务与答复，也不该写「含」：%s", onlyUnread)
	}
	onlyTasks := WrapupLine(Wrapup{Strict: true, Tasks: gateTasksOf("todo", 1), Total: 1})
	if strings.Contains(onlyTasks, "收件箱") || !strings.Contains(onlyTasks, "1 个未完成任务挡着（#1）") {
		t.Fatalf("只有任务时不该提收件箱：%s", onlyTasks)
	}
	// 积压很多时只点名前 GateListMax 个
	many := WrapupLine(Wrapup{Strict: true, Tasks: gateTasksOf("todo", 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12), Total: 14})
	if !strings.Contains(many, "#8 等共 14 个") || strings.Contains(many, "#9") {
		t.Fatalf("应只点名前 %d 个：%s", GateListMax, many)
	}
	// 查任务失败导致没有名单时不能出现空括号
	if l := WrapupLine(Wrapup{Strict: true, Total: 2}); strings.Contains(l, "（）") {
		t.Fatalf("名单为空时不能出现空括号：%s", l)
	}
}

// 未读里有确认卡的答复时点明「含 N 条确认卡答复」（智能体该先读它们）；数据不一致（答复数比未读总数还多）时
// 只报未读总数，不能编造一个比总数还大的「含 N 条」。
func TestWrapupLineUnreadLabelNeverClaimsMoreAnswersThanUnread(t *testing.T) {
	if l := WrapupLine(Wrapup{Strict: true, Unread: 3, UnreadAnswers: 1}); !strings.Contains(l, "收件箱 3 条未读（含 1 条确认卡答复）") {
		t.Fatalf("一致的数据应点明含几条答复：%s", l)
	}
	if l := WrapupLine(Wrapup{Strict: true, Unread: 3, UnreadAnswers: 3}); !strings.Contains(l, "3 条未读（含 3 条确认卡答复）") {
		t.Fatalf("答复数等于未读数（全是答复）也该点明：%s", l)
	}
	l := WrapupLine(Wrapup{Strict: true, Unread: 1, UnreadAnswers: 3})
	if strings.Contains(l, "含") || !strings.Contains(l, "收件箱 1 条未读") {
		t.Fatalf("答复数比未读总数还多是脏数据，只报总数：%s", l)
	}
}

func TestWrapupLineReleased(t *testing.T) {
	line := WrapupLine(Wrapup{Strict: true, Released: true, Tasks: gateTasksOf("doing", 1, 2, 3), Total: 3})
	for _, want := range []string{"wrapup: 可以收尾", "用户已「本次放行」", "仍有 3 个未完成项（#1 #2 #3）保持原样", "不必再等用户回复"} {
		if !strings.Contains(line, want) {
			t.Fatalf("缺少 %q：%s", want, line)
		}
	}
	// 任务与答复都被放行：两类都点名
	both := WrapupLine(Wrapup{Strict: true, Released: true, Tasks: gateTasksOf("doing", 1), Total: 1, Answered: []AnsweredTask{{Seq: 7, Ref: "Q3"}}, AnsweredTotal: 1})
	if !strings.Contains(both, "仍有 2 个未完成项（#1 Q3→#7）") {
		t.Fatalf("放行的任务与答复都该点名：%s", both)
	}
	// 查询出错：不能说「任务已清零」，要如实说「没能查到」
	failed := WrapupLine(Wrapup{Strict: true, QueryFailed: true})
	if !strings.Contains(failed, "没能查到收尾门的任务") || strings.Contains(failed, "已清零") {
		t.Fatalf("查询出错要如实说，不能装成清零：%s", failed)
	}
}

func TestWrapupLinesNeverMentionTheRetiredWindow(t *testing.T) {
	ws := []Wrapup{
		{Strict: true},
		{Strict: true, Tasks: gateTasksOf("doing", 1), Total: 1},
		{Strict: true, Unread: 2},
		{Strict: true, Released: true, Tasks: gateTasksOf("doing", 1), Total: 1},
		{Strict: true, QueryFailed: true},
	}
	for _, w := range ws {
		if l := WrapupLine(w); strings.Contains(l, "窗口") || strings.Contains(l, "AwaitShell") || strings.Contains(l, "window:") {
			t.Errorf("回复窗口已退役，回执行里不该再出现：%s", l)
		}
	}
	if strings.Contains(Contract, "window:") || strings.Contains(Contract, "窗口") || !strings.Contains(Contract, "wrapup:") {
		t.Fatalf("契约应指向 wrapup: 行、不再提回复窗口：%s", Contract)
	}
}

func TestPlanStopFollowupNothingToSay(t *testing.T) {
	for _, w := range []Wrapup{
		{},
		{Strict: true},
		{Tasks: gateTasksOf("doing", 1), Total: 1},                                                      // 收尾门关着
		{Strict: true, Released: true, Tasks: gateTasksOf("doing", 1), Total: 1},                        // 已放行
		{Strict: true, QueryFailed: true},                                                               // 查询出错放行
		{AnsweredTotal: 1, Answered: []AnsweredTask{{Seq: 1, Ref: "Q1"}}},                               // 门关着：答复只是软提醒
		{Strict: true, Released: true, AnsweredTotal: 1, Answered: []AnsweredTask{{Seq: 1, Ref: "Q1"}}}, // 已放行
	} {
		f := PlanStopFollowup(w, 0, "ignored")
		if f.Message != "" || f.Exhausted || f.Reason != "" {
			t.Errorf("没有阻塞就不该追问：%#v → %#v", w, f)
		}
	}
}

func TestPlanStopFollowupPendingTwoRounds(t *testing.T) {
	w := Wrapup{Strict: true, Tasks: []GateTask{
		{Seq: 12, State: "doing", Title: "会话级常驻提示词"},
		{Seq: 15, State: "todo", Title: "另一个任务"},
		{Seq: 18, State: "review", Title: "验证中的任务"},
	}, Total: 3}

	r1 := PlanStopFollowup(w, 0, "")
	if r1.Round != 1 || r1.MaxRounds != StopRoundsPending || r1.Reason != "pending" || r1.Exhausted {
		t.Fatalf("第 1 轮：%#v", r1)
	}
	for _, want := range []string{
		"在你准备结束这一轮之前", "3 个未完成任务挡着收尾",
		"#12 进行中「会话级常驻提示词」", "#15 待办「另一个任务」", "#18 验证中「验证中的任务」",
		"置「完成」", "确认卡（async_ask）", "「评审」", "Q<N>", "「暂缓」", "最终汇报",
	} {
		if !strings.Contains(r1.Message, want) {
			t.Errorf("第 1 轮缺少 %q：%s", want, r1.Message)
		}
	}
	if strings.Contains(r1.Message, "最后一次提醒") {
		t.Errorf("第 1 轮不是最后一次：%s", r1.Message)
	}

	r2 := PlanStopFollowup(w, 1, "")
	if r2.Round != 2 || r2.MaxRounds != 2 || r2.Exhausted {
		t.Fatalf("第 2 轮：%#v", r2)
	}
	for _, want := range []string{"最后一次提醒", "3 个未完成任务", "「评审」", "「暂缓」", "不会再追问", "网页上看到"} {
		if !strings.Contains(r2.Message, want) {
			t.Errorf("第 2 轮缺少 %q：%s", want, r2.Message)
		}
	}
	if strings.Contains(r2.Message, "在你准备结束这一轮之前") {
		t.Errorf("两轮文案要不同：%s", r2.Message)
	}

	r3 := PlanStopFollowup(w, 2, "")
	if r3.Message != "" || !r3.Exhausted || r3.Round != 3 || r3.MaxRounds != 2 {
		t.Fatalf("轮数用完：不追问、标放行：%#v", r3)
	}
	// 之后更大的 loop_count 也一样
	if r9 := PlanStopFollowup(w, 9, ""); r9.Message != "" || !r9.Exhausted {
		t.Fatalf("loop_count 再大也不追问：%#v", r9)
	}
	// 缺省 / 负数当 0
	if rn := PlanStopFollowup(w, -4, ""); rn.Round != 1 || rn.Message == "" {
		t.Fatalf("负数按 0 算：%#v", rn)
	}
}

func TestPlanStopFollowupInboxOnlyOneRound(t *testing.T) {
	w := Wrapup{Strict: true, Unread: 2}
	const inbox = "在你准备结束这一轮之前：用户有 2 条追加指令你还没读到。"
	r1 := PlanStopFollowup(w, 0, inbox)
	if r1.Message != inbox || r1.Reason != "inbox" || r1.Round != 1 || r1.MaxRounds != StopRoundsInbox || r1.Exhausted {
		t.Fatalf("只有未读：第 1 轮直接用收件箱文案：%#v", r1)
	}
	r2 := PlanStopFollowup(w, 1, inbox)
	if r2.Message != "" || r2.Exhausted {
		t.Fatalf("只有未读：只追问一轮，放行不算失败：%#v", r2)
	}
}

func TestPlanStopFollowupBothInboxAndPending(t *testing.T) {
	w := Wrapup{Strict: true, Tasks: gateTasksOf("doing", 3), Total: 1, Unread: 1}
	const inbox = "在你准备结束这一轮之前：用户有 1 条追加指令你还没读到。"
	r1 := PlanStopFollowup(w, 0, inbox)
	if r1.Reason != "both" || r1.MaxRounds != StopRoundsPending {
		t.Fatalf("两类都有按「任务」的轮数算：%#v", r1)
	}
	if !strings.HasPrefix(r1.Message, inbox+"\n另外，") || !strings.Contains(r1.Message, "#3 进行中「任务标题」") {
		t.Fatalf("先说收件箱，再说任务：%s", r1.Message)
	}
	if strings.Count(r1.Message, "在你准备结束这一轮之前") != 1 {
		t.Fatalf("开场白只能出现一次：%s", r1.Message)
	}
	r2 := PlanStopFollowup(w, 1, inbox)
	if !strings.Contains(r2.Message, "最后一次提醒") || !strings.HasPrefix(r2.Message, inbox) {
		t.Fatalf("第 2 轮：未读仍在就再提一遍，并给最后一次提醒：%s", r2.Message)
	}
}

func TestPlanStopFollowupAnsweredBlocks(t *testing.T) {
	w := Wrapup{Strict: true, AnsweredTotal: 1, Answered: []AnsweredTask{{Seq: 164, Ref: "Q89"}}}
	r1 := PlanStopFollowup(w, 0, "")
	if r1.Reason != "pending" || !strings.Contains(r1.Message, "确认卡已答复、任务还停在评审 / 暂缓 Q89→#164") || !strings.Contains(r1.Message, AnsweredNote) {
		t.Fatalf("答复没接上也要追问：%#v", r1)
	}
	if strings.Contains(r1.Message, "个未完成任务挡着收尾") {
		t.Fatalf("没有未完成任务就不该说有：%s", r1.Message)
	}
	if r3 := PlanStopFollowup(w, 2, ""); !r3.Exhausted {
		t.Fatalf("答复没接上也要记放行：%#v", r3)
	}
}

func TestStopTaskListLimitsAndTrims(t *testing.T) {
	var tasks []GateTask
	for i := 1; i <= 8; i++ {
		tasks = append(tasks, GateTask{Seq: i, State: "todo", Title: "标题"})
	}
	got := stopTaskList(tasks, 11)
	if strings.Count(got, "待办「标题」") != StopListMax || !strings.HasSuffix(got, "等共 11 个") || strings.Contains(got, "#6") {
		t.Fatalf("最多逐个写出 %d 个，其余只给总数：%s", StopListMax, got)
	}
	long := strings.Repeat("长", 40)
	if got := stopTaskList([]GateTask{{Seq: 1, State: "doing", Title: long}}, 1); utf8.RuneCountInString(got) > 60 || !strings.Contains(got, "…」") {
		t.Fatalf("长标题要截断并加省略号：%s", got)
	}
	// 标题里的换行、连续空白压成一个空格，不能把追问文案撑成多行
	if got := stopTaskList([]GateTask{{Seq: 1, State: "doing", Title: "第一行\n第二行\t  第三行"}}, 1); strings.ContainsAny(got, "\n\t") || !strings.Contains(got, "第一行 第二行 第三行") {
		t.Fatalf("标题里的空白要压成一个空格：%q", got)
	}
	if got := stopTaskList([]GateTask{{Seq: 1, State: "mystery", Title: "x"}}, 1); !strings.Contains(got, "mystery") {
		t.Fatalf("不认识的状态原样写出：%s", got)
	}
}
