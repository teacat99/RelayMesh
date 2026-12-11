package asyncmode

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestEvaluate(t *testing.T) {
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		in         Input
		effective  bool
		ever       bool
		reason     Reason
		wantedMode string
	}{
		{"从未开启", Input{Now: now}, false, false, ReasonNone, Sync},
		{"从未开启但 hook 在线：没有降级可言", Input{HookSeen: now.Add(-time.Minute), Now: now}, false, false, ReasonNone, Sync},
		{"开启且 hook 刚出现", Input{Enabled: true, HookSeen: now.Add(-time.Second), Now: now}, true, true, ReasonNone, Async},
		{"开启且 hook 恰好 60 分钟前：仍有效", Input{Enabled: true, HookSeen: now.Add(-HookFreshness), Now: now}, true, true, ReasonNone, Async},
		{"开启但 hook 超过 60 分钟", Input{Enabled: true, HookSeen: now.Add(-HookFreshness - time.Second), Now: now}, false, true, ReasonHookStale, Sync},
		{"开启但从没见过 hook", Input{Enabled: true, Now: now}, false, true, ReasonNoHook, Sync},
		{"开启过现已关闭（hook 在线）", Input{Ever: true, HookSeen: now, Now: now}, false, true, ReasonDisabled, Sync},
		{"开启过现已关闭（hook 过期）", Input{Ever: true, HookSeen: now.Add(-5 * time.Hour), Now: now}, false, true, ReasonDisabled, Sync},
		{"未标记 Ever 但开着：一定算开启过", Input{Enabled: true, HookSeen: now, Now: now}, true, true, ReasonNone, Async},
		{"hook 时间在未来（时钟漂移）按新鲜处理", Input{Enabled: true, HookSeen: now.Add(2 * time.Minute), Now: now}, true, true, ReasonNone, Async},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Evaluate(tc.in)
			if got.Effective != tc.effective || got.Ever != tc.ever || got.Reason != tc.reason || got.Mode() != tc.wantedMode {
				t.Fatalf("Evaluate(%+v) = %+v（mode %s），期望 effective=%v ever=%v reason=%q mode=%s",
					tc.in, got, got.Mode(), tc.effective, tc.ever, tc.reason, tc.wantedMode)
			}
		})
	}
}

func TestContractFitsBudgetAndKeepsIrreversibleRule(t *testing.T) {
	// 上限从 600 放宽到 760：写进了「等用户的事一律发确认卡」与「长耗时命令默认后台跑」两条工作方式（#221，Q73 选 a）
	if n := utf8.RuneCountInString(Contract); n > 760 {
		t.Fatalf("async 契约 %d 字，超过 760 字上限", n)
	}
	if !strings.HasPrefix(Contract, "async: ") {
		t.Fatalf("契约必须以 async: 开头")
	}
	// INV-3：不可逆操作（L2）发确认卡、不阻断推进，但批准前绝不执行；这几句话不能在改文案时被删掉
	for _, must := range []string{"wait:false", "async_ask", "inbox", "部署", "推送远端", "删除数据", "改动凭据", "不可逆迁移",
		`risk:"L2"`, "确认卡", "不要停下来等", "批准前绝不执行", "没有答复就是不批准"} {
		if !strings.Contains(Contract, must) {
			t.Errorf("契约缺少关键词 %q", must)
		}
	}
}

// #373：契约是异步智能体在异步模式下唯一的行为说明，里面不能出现只属于同步 1:1 的回执标记与步骤
// （同步回执的 === 等待回执 === 等标记、阶段提示词、continue_feedback_session 轮询、【收尾宽限】）；
// 阶段这一条必须是「无需切换阶段、只按 auth: 行的授权做事」，与连接指引第 4 条的异步分支一致。
func TestContractHasNoSyncOnlyVocabulary(t *testing.T) {
	for _, w := range []string{
		"=== 等待回执 ===", "=== 用户反馈 ===", "=== 反馈超时 ===", "phase_prompt", "continue_feedback_session", "【收尾宽限】",
	} {
		if strings.Contains(Contract, w) {
			t.Errorf("异步契约里不该出现同步专属的 %q", w)
		}
	}
	for _, must := range []string{"无需切换阶段", "phase 可不传", "auth: 行的授权"} {
		if !strings.Contains(Contract, must) {
			t.Errorf("异步契约的阶段一条缺少 %q（要与连接指引第 4 条的异步分支一致）", must)
		}
	}
}

// #221（用户 #859 / #834，Q73 选 a）：两条工作方式写进内置契约，改文案时不能被悄悄删掉——
// (1) 等用户答复或拍板的事一律发成确认卡，不只写在汇报里（汇报里的等待项容易被漏看）；
// (7) 长耗时命令默认后台启动、等待时先做不依赖结果的事、等待只用计时器分片，片间用 inbox_peek 看未读（#389：inbox 每次都带整段常驻规则，不拿它当轮询）。
func TestContractKeepsConfirmCardAndLongCommandPractices(t *testing.T) {
	item := func(from, to string) string {
		i := strings.Index(Contract, from)
		if i < 0 {
			t.Fatalf("契约里找不到 %s 条目", from)
		}
		if to == "" {
			return Contract[i:]
		}
		j := strings.Index(Contract, to)
		if j < i {
			t.Fatalf("契约里 %s 应在 %s 之前", from, to)
		}
		return Contract[i:j]
	}
	item1 := item("(1)", "(2)")
	for _, must := range []string{"汇报只讲进展与结论", "凡是在等用户答复或拍板的事", "一律发成确认卡（async_ask）", "不要只写在汇报里", "避免被漏看"} {
		if !strings.Contains(item1, must) {
			t.Errorf("(1) 缺少 %q：%s", must, item1)
		}
	}
	item7 := item("(7)", "")
	for _, must := range []string{"长耗时命令", "构建、测试、e2e、部署", "默认后台启动", "先做不依赖结果的事", "计时器分片", "每片 ≤2 分钟", "片间用 inbox_peek", "unread>0 才用 inbox 读全文"} {
		if !strings.Contains(item7, must) {
			t.Errorf("(7) 缺少 %q：%s", must, item7)
		}
	}
	// 新增两条没有挤掉原有的条目：编号 (1)～(7) 各出现一次，且顺序递增
	last := -1
	for _, no := range []string{"(1)", "(2)", "(3)", "(4)", "(5)", "(6)", "(7)"} {
		if strings.Count(Contract, no) != 1 {
			t.Errorf("契约里 %s 应恰好出现一次，实际 %d 次", no, strings.Count(Contract, no))
		}
		at := strings.Index(Contract, no)
		if at <= last {
			t.Errorf("契约条目 %s 的顺序不对（位置 %d，上一条在 %d）", no, at, last)
		}
		last = at
	}
}

// #217：L2 不再「阻塞确认」，契约里不能留下旧的阻塞说法，否则同一段文字里前后矛盾（发卡又要停下来等）。
func TestContractNoLongerTellsAgentToBlockOnL2(t *testing.T) {
	for _, stale := range []string{"阻塞确认", "不能用 async_ask 绕过", "不带 wait:false 的 interactive_feedback"} {
		if strings.Contains(Contract, stale) {
			t.Errorf("契约还留着旧的阻塞说法 %q", stale)
		}
	}
	// L2 的条目要在 (4) 里讲完整：发卡、不执行、没批准置评审（#325 起；原为暂缓）并写明等的编号
	i, j := strings.Index(Contract, "(4)"), strings.Index(Contract, "(5)")
	if i < 0 || j < i {
		t.Fatalf("契约里找不到 (4)(5) 条目")
	}
	item4 := Contract[i:j]
	for _, must := range []string{"（L2）", `risk:"L2"`, "批准前绝不执行", "没有答复就是不批准", "「评审」", "Q<N>"} {
		if !strings.Contains(item4, must) {
			t.Errorf("(4) 缺少 %q：%s", must, item4)
		}
	}
}

// #124：收尾规则「非阻断任务做完才能结束会话」与对档位已授权交付动作的让路，改文案时不能被悄悄删掉。
// #376：回复窗口退役，收尾口径交给回执的 wrapup: 行；契约只留「看 wrapup: 行、能收尾就不再等用户、评审与暂缓不挡收尾」。
// #389（Q357 选 5，S6）：契约不再复述出路的定义——评审与暂缓各是什么、什么时候用，只在 wrapup: 行里写一遍
// （审计里「暂缓」被定义了 8 次、只有 2 次完整，复述会漂移）；契约里只点出三种出路的名字与「后两者不挡收尾」，并指向那一行。
func TestContractKeepsClosingRuleAndAuthCarveOut(t *testing.T) {
	for _, must := range []string{"收尾看 wrapup: 行", "可以收尾", "不必再等用户", "还不能", "出路（完成 / 评审 / 暂缓，后两者不挡收尾）以那一行为准"} {
		if !strings.Contains(Contract, must) {
			t.Errorf("契约缺少收尾规则关键词 %q", must)
		}
	}
	for _, redefined := range []string{"决定先不做", "外部等待条件", "恢复条件", "先发确认卡（async_ask）再置"} {
		if strings.Contains(Contract, redefined) {
			t.Errorf("契约不该再复述评审 / 暂缓的定义（%q）：完整说法只在 wrapup: 行里", redefined)
		}
	}
	for _, stale := range []string{"window: 行", "等窗口走完", "收件箱为空才收尾"} {
		if strings.Contains(Contract, stale) {
			t.Errorf("回复窗口已退役，契约不该再留着 %q", stale)
		}
	}
	// (4) 的让路只给 auth: 行已授权的可回滚交付动作；删数据、改凭据、不可逆迁移仍在必须阻塞的清单里
	i := strings.Index(Contract, "(4)")
	j := strings.Index(Contract, "(5)")
	if i < 0 || j < i {
		t.Fatalf("契约里找不到 (4)(5) 条目")
	}
	item4 := Contract[i:j]
	for _, must := range []string{"auth: 行已授权的推私有库、热更生产除外", "删除数据", "改动凭据", "不可逆迁移"} {
		if !strings.Contains(item4, must) {
			t.Errorf("(4) 缺少 %q：%s", must, item4)
		}
	}
	for _, mustNot := range []string{"除外：删除", "删除数据除外", "改动凭据除外", "不可逆迁移除外"} {
		if strings.Contains(item4, mustNot) {
			t.Errorf("(4) 不该给不可逆操作让路：%s", item4)
		}
	}
}

func TestReasonTextCoversEveryReason(t *testing.T) {
	for _, r := range []Reason{ReasonDisabled, ReasonNoHook, ReasonHookStale} {
		if ReasonText(r) == "" {
			t.Errorf("降级原因 %q 没有文案", r)
		}
	}
	if ReasonText(ReasonNone) != "" {
		t.Errorf("没有降级时不应有原因文案")
	}
}

// 排查提示只在与 hook 有关的两种原因下出现，并且两种可能（没装 / 主机换成了 Grok）都要写明（#411）；回执文案不受影响。
func TestReasonHintOnlyForHookReasons(t *testing.T) {
	for _, r := range []Reason{ReasonNoHook, ReasonHookStale} {
		hint := ReasonHint(r)
		for _, want := range []string{"relaymesh-hook status", "agent --version", "install --grok"} {
			if !strings.Contains(hint, want) {
				t.Errorf("原因 %q 的排查提示缺少 %q: %s", r, want, hint)
			}
		}
	}
	for _, r := range []Reason{ReasonNone, ReasonDisabled} {
		if got := ReasonHint(r); got != "" {
			t.Errorf("原因 %q 不该有排查提示: %s", r, got)
		}
	}
	if strings.Contains(ReasonText(ReasonNoHook), "--grok") || strings.Contains(ReasonText(ReasonHookStale), "--grok") {
		t.Error("排查提示只给界面，不进回执用的原因文案")
	}
}

func TestAuthLine(t *testing.T) {
	p := Profile{Name: "标准授权", Level: "L1", Rules: "读与分析直接做；部署先问。"}
	if got, want := AuthLine(p), "auth: 标准授权 [L1] 读与分析直接做；部署先问。"; got != want {
		t.Fatalf("auth 行 = %q，期望 %q", got, want)
	}
	// 等级为空按 L1 处理
	if got := AuthLine(Profile{Name: "x", Rules: "y"}); !strings.Contains(got, "[L1]") {
		t.Fatalf("空等级应按 L1 展示: %q", got)
	}
	// 过长的规则被截断，整行恰好不超过上限，并以省略号收尾
	long := Profile{Name: "很长的档位", Level: "L0", Rules: strings.Repeat("规", 1000)}
	line := AuthLine(long)
	if n := utf8.RuneCountInString(line); n != AuthLineMax {
		t.Fatalf("截断后应恰好 %d 字，实际 %d", AuthLineMax, n)
	}
	if !strings.HasSuffix(line, "…") {
		t.Fatalf("被截断时应以省略号收尾")
	}
	// 档位名异常长到占满整行时也不能越界或 panic
	huge := Profile{Name: strings.Repeat("名", 400), Level: "L1", Rules: "规则"}
	if n := utf8.RuneCountInString(AuthLine(huge)); n < 1 {
		t.Fatalf("不应为空")
	}
}

// AuthLineWithCut 与 AuthLine 是同一个实现：行逐字相同，并如实说出规则有没有被截断（会话授权对话框的预览用它标「太长会被截断」，#388）。
func TestAuthLineWithCut(t *testing.T) {
	short := Profile{Name: "标准授权·自定义", Level: "L0", Rules: "只做分析。"}
	if line, cut := AuthLineWithCut(short); line != AuthLine(short) || cut {
		t.Fatalf("没超长不该标截断，行也应与 AuthLine 相同: %q %v", line, cut)
	}
	long := Profile{Name: "标准授权", Level: "L1", Rules: strings.Repeat("规", 1000)}
	if line, cut := AuthLineWithCut(long); line != AuthLine(long) || !cut || utf8.RuneCountInString(line) != AuthLineMax {
		t.Fatalf("超长应标截断、整行恰好 %d 字、与 AuthLine 相同: %d 字 cut=%v", AuthLineMax, utf8.RuneCountInString(line), cut)
	}
	// 规则本来就以省略号结尾、而且没被截断：行尾是省略号不等于被截断，不能误报
	if _, cut := AuthLineWithCut(Profile{Name: "x", Level: "L1", Rules: "只做分析…"}); cut {
		t.Fatalf("规则自带的省略号不是截断")
	}
	// 恰好填满整行：不算截断；多一个字才截断
	head := utf8.RuneCountInString("auth: x [L1] ")
	exact := Profile{Name: "x", Level: "L1", Rules: strings.Repeat("规", AuthLineMax-head)}
	if _, cut := AuthLineWithCut(exact); cut {
		t.Fatalf("恰好填满整行不算截断")
	}
	over := Profile{Name: "x", Level: "L1", Rules: strings.Repeat("规", AuthLineMax-head+1)}
	if _, cut := AuthLineWithCut(over); !cut {
		t.Fatalf("多一个字就该截断")
	}
}

func TestReceiptLines(t *testing.T) {
	prof := Profile{Name: "标准授权", Level: "L1", Rules: "规则"}

	// INV-2：从没开启过的工作流什么都不输出
	if mode, auth := ReceiptLines(State{}, prof); mode != nil || auth != "" {
		t.Fatalf("从未开启时回执应为空: %v %q", mode, auth)
	}
	// 从未开启但 hook 在线、没有降级原因：同样不输出
	if mode, auth := ReceiptLines(Evaluate(Input{HookSeen: time.Now(), Now: time.Now()}), prof); mode != nil || auth != "" {
		t.Fatalf("从未开启时回执应为空: %v %q", mode, auth)
	}

	now := time.Now()
	// 生效：mode + 契约 + auth
	mode, auth := ReceiptLines(Evaluate(Input{Enabled: true, HookSeen: now, Now: now}), prof)
	if len(mode) != 2 || mode[0] != "mode: async" || mode[1] != Contract || auth != AuthLine(prof) {
		t.Fatalf("异步生效的回执不对: %v %q", mode, auth)
	}

	// 降级：一行 mode: sync + 原因，没有 auth（阶段提示词照旧）
	for _, tc := range []struct {
		in   Input
		want Reason
	}{
		{Input{Enabled: true, Now: now}, ReasonNoHook},
		{Input{Enabled: true, HookSeen: now.Add(-2 * time.Hour), Now: now}, ReasonHookStale},
		{Input{Ever: true, HookSeen: now, Now: now}, ReasonDisabled},
	} {
		mode, auth := ReceiptLines(Evaluate(tc.in), prof)
		if len(mode) != 1 || !strings.HasPrefix(mode[0], "mode: sync（") || !strings.Contains(mode[0], ReasonText(tc.want)) || auth != "" {
			t.Fatalf("%q 降级的回执不对: %v %q", tc.want, mode, auth)
		}
	}
}

func TestSignatureTracksModeReasonAndProfile(t *testing.T) {
	now := time.Now()
	prof := Profile{Name: "标准授权", Level: "L1", Rules: "可回滚的直接做"}
	if got := Signature(Evaluate(Input{Now: now}), 1, prof); got != "" {
		t.Fatalf("从未开启时没有签名: %q", got)
	}
	async := Evaluate(Input{Enabled: true, HookSeen: now, Now: now})
	stale := Evaluate(Input{Enabled: true, HookSeen: now.Add(-3 * time.Hour), Now: now})
	off := Evaluate(Input{Ever: true, HookSeen: now, Now: now})
	edited := prof
	edited.Rules = "只读，写入先问"
	sigs := map[string]bool{
		Signature(async, 1, prof):   true,
		Signature(async, 2, prof):   true, // 换了档位
		Signature(async, 1, edited): true, // 同一档位被改了规则
		Signature(stale, 1, prof):   true,
		Signature(off, 1, prof):     true,
	}
	if len(sigs) != 5 {
		t.Fatalf("模式 / 原因 / 档位 / 档位内容不同，签名必须不同: %v", sigs)
	}
	if Signature(async, 1, prof) != Signature(Evaluate(Input{Enabled: true, HookSeen: now.Add(-time.Minute), Now: now}), 1, prof) {
		t.Fatalf("同样的状态签名必须相同（hook 时间的细小变化不算变化）")
	}
	if n := len(Signature(Evaluate(Input{Enabled: true, HookSeen: now.Add(-3 * time.Hour), Now: now}), 4294967295, prof)); n > 64 {
		t.Fatalf("签名要能放进 64 字符的列: %d", n)
	}
}

// ---- 严格收尾门（#232 D2）----

func gateTasksN(seqs ...int) []GateTask {
	out := make([]GateTask, 0, len(seqs))
	for _, s := range seqs {
		out = append(out, GateTask{Seq: s, State: "todo", Title: "任务"})
	}
	return out
}

func TestGateNames(t *testing.T) {
	if got := GateNames(nil, 0); got != "" {
		t.Fatalf("没有任务应为空串: %q", got)
	}
	if got := GateNames(gateTasksN(3, 5), 2); got != "#3 #5" {
		t.Fatalf("总数等于点名数时不加「等共」: %q", got)
	}
	many := gateTasksN(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12)
	got := GateNames(many, 14)
	if got != "#1 #2 #3 #4 #5 #6 #7 #8 等共 14 个" {
		t.Fatalf("最多点名 %d 个其余只给总数: %q", GateListMax, got)
	}
}

func TestShelveMarker(t *testing.T) {
	if ShelveMarker(nil, 0) != "" {
		t.Fatal("没有未写缘由的暂缓就不该提醒")
	}
	m := ShelveMarker(gateTasksN(7), 1)
	for _, want := range []string{"评审 / 暂缓未写缘由 #7", "async_ask", "Q<N>"} {
		if !strings.Contains(m, want) {
			t.Fatalf("缺少 %q: %s", want, m)
		}
	}
}

func TestAnsweredNames(t *testing.T) {
	if got := AnsweredNames(nil, 0); got != "" {
		t.Fatalf("空列表应返回空串：%q", got)
	}
	items := []AnsweredTask{{Seq: 164, Ref: "Q89"}, {Seq: 170, Ref: "Q90"}}
	if got := AnsweredNames(items, 2); got != "Q89→#164 Q90→#170" {
		t.Fatalf("got %q", got)
	}
	if got := AnsweredNames(items, 5); got != "Q89→#164 Q90→#170 等共 5 个" {
		t.Fatalf("总数多于点名数时应补「等共」：%q", got)
	}
	many := make([]AnsweredTask, 12)
	for i := range many {
		many[i] = AnsweredTask{Seq: i + 1, Ref: "Q1"}
	}
	got := AnsweredNames(many, 12)
	if strings.Count(got, "→") != GateListMax || !strings.HasSuffix(got, "等共 12 个") {
		t.Fatalf("最多点名 %d 个：%q", GateListMax, got)
	}
}

func TestAnsweredMarker(t *testing.T) {
	if AnsweredMarker(nil, 0) != "" || AnsweredMarker([]AnsweredTask{{Seq: 1, Ref: "Q1"}}, 0) != "" {
		t.Fatal("没有这类任务时应返回空串，回执保持原样")
	}
	got := AnsweredMarker([]AnsweredTask{{Seq: 7, Ref: "Q3"}}, 1)
	for _, want := range []string{" ｜ 确认卡已答复、任务还在评审 / 暂缓 Q3→#7", AnsweredNote} {
		if !strings.Contains(got, want) {
			t.Fatalf("缺少 %q：%s", want, got)
		}
	}
}

func reviewTasksN(seqs ...int) []ReviewTask {
	out := make([]ReviewTask, 0, len(seqs))
	for _, s := range seqs {
		out = append(out, ReviewTask{Seq: s, Title: fmt.Sprintf("任务%d", s)})
	}
	return out
}

func TestFormatIdle(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{0, "不到 1 分钟"}, {59 * time.Second, "不到 1 分钟"}, {20 * time.Minute, "20 分钟"}, {59 * time.Minute, "59 分钟"},
		{time.Hour, "1 小时"}, {7*time.Hour + 40*time.Minute, "7 小时"}, {24 * time.Hour, "1 天"}, {5*24*time.Hour + 3*time.Hour, "5 天"},
	}
	for _, tc := range cases {
		if got := FormatIdle(tc.d); got != tc.want {
			t.Errorf("FormatIdle(%v) = %q，期望 %q", tc.d, got, tc.want)
		}
	}
}

func TestReviewNames(t *testing.T) {
	if ReviewNames(nil, 0) != "" {
		t.Fatal("空列表应返回空串")
	}
	if got := ReviewNames(reviewTasksN(324, 69), 2); got != "#324 #69" {
		t.Fatalf("got %q", got)
	}
	if got := ReviewNames(reviewTasksN(324, 69), 6); got != "#324 #69 等共 6 个" {
		t.Fatalf("总数多于点名数时应补「等共」：%q", got)
	}
	got := ReviewNames(reviewTasksN(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12), 12)
	if strings.Count(got, "#") != GateListMax || !strings.HasSuffix(got, "等共 12 个") {
		t.Fatalf("最多点名 %d 个：%q", GateListMax, got)
	}
}

// 评审（#325）不挡收尾，所以靠回执里一直被点名：有几项、点名前几个、最久几天没动，超过 3 天再催一句。
func TestReviewMarker(t *testing.T) {
	if ReviewMarker(nil, 0, 0) != "" || ReviewMarker(reviewTasksN(1), 0, time.Hour) != "" || ReviewMarker(nil, 2, time.Hour) != "" {
		t.Fatal("没有评审任务时应返回空串，回执保持原样")
	}
	fresh := ReviewMarker(reviewTasksN(324), 1, 20*time.Minute)
	if fresh != " ｜ 评审 1 项等用户（#324）" {
		t.Fatalf("刚进评审不提闲置、不催：%q", fresh)
	}
	idle := ReviewMarker(reviewTasksN(324, 69), 6, 30*time.Hour)
	for _, want := range []string{" ｜ 评审 6 项等用户（", "#324 #69 等共 6 个", "最久 1 天没动"} {
		if !strings.Contains(idle, want) {
			t.Fatalf("缺少 %q：%s", want, idle)
		}
	}
	if strings.Contains(idle, "已超 3 天") {
		t.Fatalf("不到 3 天不该催：%s", idle)
	}
	stale := ReviewMarker(reviewTasksN(324), 1, ReviewStaleAfter)
	for _, want := range []string{"最久 3 天没动", "已超 3 天", "点名一次", "确认卡"} {
		if !strings.Contains(stale, want) {
			t.Fatalf("缺少 %q：%s", want, stale)
		}
	}
	if !strings.HasPrefix(stale, " ｜ ") || strings.Contains(stale, "\n") {
		t.Fatalf("要能直接接在 tasks: 行后面，且不换行: %q", stale)
	}
}
