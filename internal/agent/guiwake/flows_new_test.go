//go:build linux

package guiwake

import (
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// new 动作（在指定仓库下新建会话并发送第一条消息）的集成测试：真 Chrome（无头）+ 假「Cursor Agents」页面。
// 与 flows_test.go 一样断言两层：执行器的返回值，和假页面里「真正发出去了什么」（window.__state().sent）——后者是最终判据。
//
// 假页面里新会话的编号是 00000000-0000-4000-8000-00000000000N（N 是页面里造出的第几个）。

const (
	fakeNew1      = "00000000-0000-4000-8000-000000000001"
	typedNewText  = "帮我看看这个仓库里最近的改动"
	elsewhereRepo = "repo:github.com/other/elsewhere"
)

// newBase：两个已完成的会话，用户正停在 B 上；extra 里的键覆盖或追加页面配置。
func newBase(extra map[string]any) map[string]any {
	cfg := map[string]any{"convs": convsCfg(idA, idB), "selected": idB}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

// 输入框里的新会话草稿（假页面用 __new 作为键）。
func newDraft(st fakeState) string { return st.Drafts["__new"] }

func TestNew_EditorMode_HappyPath(t *testing.T) {
	s := newScene(t, newBase(nil))
	res := s.newConv(testRepo, typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
	if !hasEvidence(res, "new_agent_clicked", "new_composer_editor", "focused", "typed", "text_verified", "send_ready", "send_clicked", "draft_cleared", "new_row") {
		t.Fatalf("证据不全：%v", res.Evidence)
	}
	if res.Conv != fakeNew1 {
		t.Fatalf("结果里应带新会话的编号：%q", res.Conv)
	}
	if res.State != termproto.GuiStateRunning {
		t.Fatalf("新会话刚发出就在运行：%q", res.State)
	}
	st := s.state()
	if len(st.Sent) != 1 || st.Sent[0].Conv != "new" || st.Sent[0].Repo != testRepo || st.Sent[0].Text != typedNewText {
		t.Fatalf("页面最终收到的不对：%+v", st.Sent)
	}
	// 默认不把选中的会话还原：新会话留在眼前（所有者可以在同意文件里打开 restore_after_new）
	if !selectedIs(st, fakeNew1) || hasEvidence(res, "restored") {
		t.Fatalf("新会话应留在眼前：selected=%v evidence=%v", selectedStr(st), res.Evidence)
	}
	if newDraft(st) != "" {
		t.Fatalf("发出之后输入框应已清空：%q", newDraft(st))
	}
}

func TestNew_RowMode_HappyPath(t *testing.T) {
	// 点 New Agent 立刻出现一个已选中的新行（判据 B）
	s := newScene(t, newBase(map[string]any{"newMode": "row"}))
	res := s.newConv(testRepo, typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
	if !hasEvidence(res, "new_agent_clicked", "new_composer_row", "text_verified", "send_clicked", "draft_cleared", "new_row") {
		t.Fatalf("证据不全：%v", res.Evidence)
	}
	if res.Conv != fakeNew1 {
		t.Fatalf("结果里应带新会话的编号：%q", res.Conv)
	}
	st := s.state()
	if len(st.Sent) != 1 || st.Sent[0].Conv != fakeNew1 || st.Sent[0].Text != typedNewText {
		t.Fatalf("页面最终收到的不对：%+v", st.Sent)
	}
}

func TestNew_RestoreAfterNewWhenOwnerAsks(t *testing.T) {
	s := newScene(t, newBase(nil))
	on := true
	s.writeConsent(Consent{Enabled: true, Allow: []string{termproto.GuiOpNew}, RestoreAfterNew: &on})
	res := s.newConv(testRepo, typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
	if st := s.state(); !selectedIs(st, idB) || !hasEvidence(res, "restored") {
		t.Fatalf("所有者打开了 restore_after_new，应把原来选中的会话（B）选回来：selected=%v evidence=%v", selectedStr(st), res.Evidence)
	}
	if res.Conv != fakeNew1 {
		t.Fatalf("还原选中之后结果里仍应带新会话的编号：%q", res.Conv)
	}
}

func TestNew_RepoMatchIgnoresCase(t *testing.T) {
	s := newScene(t, newBase(nil))
	res := s.newConv("repo:"+strings.ToUpper(strings.TrimPrefix(testRepo, "repo:")), typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
	if st := s.state(); len(st.Sent) != 1 || st.Sent[0].Repo != testRepo {
		t.Fatalf("仓库名大小写不同也应落在同一个仓库分组：%+v", st.Sent)
	}
}

func TestNew_NewRowInAnotherRepoIsReported(t *testing.T) {
	s := newScene(t, newBase(map[string]any{"newRowRepo": elsewhereRepo}))
	res := s.newConv(testRepo, typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
	if res.Conv != fakeNew1 || !hasEvidence(res, "repo_differs") || !strings.Contains(res.Msg, "另一个仓库") {
		t.Fatalf("新会话出现在别的仓库分组下，应如实提示：conv=%q msg=%q evidence=%v", res.Conv, res.Msg, res.Evidence)
	}
}

// 页面上已经有一个编号属性为空的新会话输入框：无法确认它属于哪个仓库，不使用、不碰它。
func TestNew_ExistingEmptyComposerIsNotUsed(t *testing.T) {
	s := newScene(t, newBase(nil))
	s.eval(`(() => { document.querySelector('[aria-label="New Agent"]').click(); return true })()`, new(bool))
	if st := s.state(); st.NewComposer == nil {
		t.Fatal("测试前提：页面上应已有一个新会话输入框")
	}
	res := s.newConv(testRepo, typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeNotSent, termproto.GuiErrDraftPresent)
	st := s.state()
	if len(st.Sent) != 0 || newDraft(st) != "" || st.NewComposer == nil {
		t.Fatalf("不该碰已有的输入框：sent=%v draft=%q composer=%v", st.Sent, newDraft(st), st.NewComposer)
	}
	if hasEvidence(res, "new_agent_clicked") {
		t.Fatalf("已有输入框时不该再点 New Agent：%v", res.Evidence)
	}
}

// 没动手或动手之后失败：一律 not_sent，页面什么都没收到；别人的草稿不动；我们输入的文字被清掉；点过 New Agent 就把原来选中的会话选回来。
func TestNew_Rejections(t *testing.T) {
	type tc struct {
		name         string
		cfg          map[string]any
		repo         string
		code         string
		clicksNew    bool   // 是否应该点过 New Agent（点过才有「恢复」）
		typed        bool   // 是否应该已经往输入框里输入过文字（false = 必须在输入之前就停下，页面一个输入事件都没收到）
		draftOf      string // 指定会话的草稿应仍是这个值（别人的草稿绝不动）
		draftOfValue string
	}
	cases := []tc{
		{name: "repo_not_found", cfg: newBase(nil), repo: elsewhereRepo, code: termproto.GuiErrRepoNotFound},
		{name: "new_agent_missing", cfg: newBase(map[string]any{"newAgentButtons": 0}), code: termproto.GuiErrNewAgentMissing},
		{name: "new_agent_ambiguous", cfg: newBase(map[string]any{"newAgentButtons": 2}), code: termproto.GuiErrNewAgentAmbiguous},
		{name: "new_agent_disabled", cfg: newBase(map[string]any{"newAgentDisabled": true}), code: termproto.GuiErrNewAgentDisabled},
		{name: "dialog_open", cfg: newBase(map[string]any{"blocker": true}), code: termproto.GuiErrBlockedDialog},
		{name: "foreground_draft", cfg: newBase(map[string]any{"drafts": map[string]string{idB: "typing now"}}),
			code: termproto.GuiErrForegroundDraft, draftOf: idB, draftOfValue: "typing now"},
		{name: "two_rows_selected", cfg: newBase(map[string]any{"extraSelected": idA}), code: termproto.GuiErrSelectorAmbiguous},
		{name: "click_does_nothing", cfg: newBase(map[string]any{"newMode": "none"}), code: termproto.GuiErrNewComposerMissing, clicksNew: true},
		{name: "input_swallowed", cfg: newBase(map[string]any{"rejectInput": true}), code: termproto.GuiErrInputFailed, clicksNew: true, typed: true},
		{name: "send_button_disabled", cfg: newBase(map[string]any{"sendDisabled": true}), code: termproto.GuiErrSendDisabled, clicksNew: true, typed: true},
		{name: "send_button_covered", cfg: newBase(map[string]any{"coverSubmit": true}), code: termproto.GuiErrSendDisabled, clicksNew: true, typed: true},
		{name: "dialog_after_typing", cfg: newBase(map[string]any{"blockerAfterType": true}), code: termproto.GuiErrBlockedDialog, clicksNew: true, typed: true},
		// 侧栏容器不是恰好 1 个：选择器已经失准，什么都不点。0 个时的错误码要是「选择器缺失」，不能被当成「找不到仓库分组」。
		{name: "sidebar_missing", cfg: newBase(map[string]any{"sidebars": 0}), code: termproto.GuiErrSelectorMissing},
		{name: "sidebar_ambiguous", cfg: newBase(map[string]any{"sidebars": 2}), code: termproto.GuiErrSelectorMissing},
		// 点 New Agent 之后出现的新输入框里已经有别人留下的内容：不覆盖、不追加，也不动它。
		{name: "new_composer_already_has_content", cfg: newBase(map[string]any{"newDraft": "left by someone"}), code: termproto.GuiErrDraftPresent,
			clicksNew: true, draftOf: "__new", draftOfValue: "left by someone"},
		// 输入框只留下了一部分文字：核对不过，并且必须把这半截文字清掉。
		{name: "input_truncated_is_cleaned_up", cfg: newBase(map[string]any{"truncateInput": 3}), code: termproto.GuiErrInputFailed, clicksNew: true, typed: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newScene(t, c.cfg)
			repo := c.repo
			if repo == "" {
				repo = testRepo
			}
			res := s.newConv(repo, typedNewText)
			mustOutcome(t, res, termproto.GuiOutcomeNotSent, c.code)
			if !termproto.ValidGuiErr(res.Code) || res.Msg == "" {
				t.Fatalf("错误码必须是稳定码且带说明：%+v", res)
			}
			if !res.SafeToFallback() {
				t.Fatal("not_sent 才允许 Hub 回退到别的唤醒方式")
			}
			if res.Probe == nil {
				t.Fatal("失败结果应带页面快照，便于校准选择器")
			}
			st := s.state()
			if len(st.Sent) != 0 {
				t.Fatalf("not_sent 却有消息发出去了：%+v", st.Sent)
			}
			for id, draft := range st.Drafts {
				if id == c.draftOf {
					if draft != c.draftOfValue {
						t.Fatalf("别人的草稿被动了：%q → %q", c.draftOfValue, draft)
					}
				} else if draft != "" {
					t.Fatalf("输入框 %s 里留下了我们输入的文字 %q（证据 %v）", id, draft, res.Evidence)
				}
			}
			if !selectedIs(st, idB) {
				t.Fatalf("原来选中的会话（B）应当还是选中：%v（证据 %v）", selectedStr(st), res.Evidence)
			}
			if c.clicksNew != hasEvidence(res, "new_agent_clicked") {
				t.Fatalf("是否点过 New Agent：want %t，证据 %v", c.clicksNew, res.Evidence)
			}
			if c.clicksNew && !hasEvidence(res, "restored") {
				t.Fatalf("点过 New Agent 之后失败，应把原来选中的会话选回来：%v", res.Evidence)
			}
			if c.typed != (st.Inputs > 0) {
				t.Fatalf("是否输入过文字：want %t，页面收到 %d 个输入事件（证据 %v）——该停的地方要在输入之前就停", c.typed, st.Inputs, res.Evidence)
			}
		})
	}
}

// 新会话输入框里输入文字的那一刻，页面改选了别的会话（用户在中途切走）：输入框随即消失，输入核对不过，not_sent，绝不发送。
// 选中状态以用户为准：他切到哪里就停在哪里，不再点回「原来的会话」（记 restore_skipped）；输入框已经不在了，清不掉的文字如实报 draft_left。
func TestNew_UserMovesOnAfterTyping_SelectionIsLeftAlone(t *testing.T) {
	s := newScene(t, newBase(map[string]any{"switchAfterType": idA}))
	on := true
	s.writeConsent(Consent{Enabled: true, Allow: []string{termproto.GuiOpNew}, RestoreAfterNew: &on})
	res := s.newConv(testRepo, typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeNotSent, termproto.GuiErrInputFailed)
	st := s.state()
	if len(st.Sent) != 0 {
		t.Fatalf("not_sent 却有消息发出去了：%+v", st.Sent)
	}
	if !hasEvidence(res, "typed") || hasEvidence(res, "send_clicked") {
		t.Fatalf("应当输入过文字、但没有点发送：%v", res.Evidence)
	}
	if !selectedIs(st, idA) {
		t.Fatalf("选中状态应停在用户切到的会话（A），实际 %s（证据 %v）", selectedStr(st), res.Evidence)
	}
	if hasEvidence(res, "restored") || !hasEvidence(res, "restore_skipped", "selection_moved_on") {
		t.Fatalf("用户已经切走：不该点回原来的会话，应记 restore_skipped：%v", res.Evidence)
	}
	if newDraft(st) != "" && !hasEvidence(res, "cleanup_failed", "draft_left") {
		t.Fatalf("新会话草稿里留下了我们的文字 %q，却没有如实报告：%v", newDraft(st), res.Evidence)
	}
}

// 发出去了，但侧栏始终没有新行：unknown（保留 new_id_unresolved，让 Hub 知道「发出去了、只是认不出新会话」），绝不回退、不重试。
func TestNew_SentButNoNewRowIsUnknownWithUnresolvedCode(t *testing.T) {
	s := newScene(t, newBase(map[string]any{"newRows": 0}))
	res := s.newConv(testRepo, typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeUnknown, termproto.GuiErrNewIDUnresolved)
	if res.SafeToFallback() {
		t.Fatal("unknown 绝不能回退到别的唤醒方式")
	}
	if res.Conv != "" || !hasEvidence(res, "send_clicked") {
		t.Fatalf("没有新行就不该有会话编号：conv=%q evidence=%v", res.Conv, res.Evidence)
	}
	if !strings.Contains(res.Msg, "点了发送之后出错") {
		t.Fatalf("说明里应标明这是点了发送之后：%q", res.Msg)
	}
	if st := s.state(); len(st.Sent) != 1 || st.Sent[0].Text != typedNewText {
		t.Fatalf("页面其实收到了这条消息：%+v", st.Sent)
	}
}

// 同时出现多个新行：发出去了（sent），但不按列表顺序猜是哪一个，编号留空。
func TestNew_TwoNewRowsIsSentWithoutConv(t *testing.T) {
	s := newScene(t, newBase(map[string]any{"newRows": 2}))
	res := s.newConv(testRepo, typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeSent, termproto.GuiErrNewIDAmbiguous)
	if res.Conv != "" {
		t.Fatalf("不确定是哪一个就不报编号：%q", res.Conv)
	}
	if !strings.Contains(res.Msg, "2") {
		t.Fatalf("说明里应写出新行的个数：%q", res.Msg)
	}
	if st := s.state(); len(st.Sent) != 1 {
		t.Fatalf("页面最终收到的不对：%+v", st.Sent)
	}
}

// 第二个新行比第一个晚一点才出现：等一小段时间（Settle）再下结论，不能看到第一个就把它当成「那个新会话」。
func TestNew_ASecondRowThatAppearsLateIsStillSeen(t *testing.T) {
	s := newScene(t, newBase(map[string]any{"newRows": 2, "newRowMs": 40, "lateRowMs": 60}))
	res := s.newConv(testRepo, typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeSent, termproto.GuiErrNewIDAmbiguous)
	if res.Conv != "" {
		t.Fatalf("后到的第二个新行也算：不能凭先到的那一个报编号：%q", res.Conv)
	}
}

// 唯一的新行，但编号不是 UUID 形态：同样不报编号。
func TestNew_NewRowWithoutUUIDIsSentWithoutConv(t *testing.T) {
	s := newScene(t, newBase(map[string]any{"newRowBadId": true}))
	res := s.newConv(testRepo, typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeSent, termproto.GuiErrNewIDAmbiguous)
	if res.Conv != "" {
		t.Fatalf("编号不合法就不报：%q", res.Conv)
	}
}

// 点了发送之后没有证据（点击被吞 / 点了之后输入框没清空）：unknown——不重试、不回退、不清草稿、不抢着还原选中。
func TestNew_AfterClickWithoutEvidenceIsUnknown(t *testing.T) {
	cases := []struct {
		name      string
		cfg       map[string]any
		wantSent  int // 页面是否真的收到了（返回 unknown 并不意味着没发出去）
		wantDraft string
	}{
		{"click_ignored", newBase(map[string]any{"dropSend": true}), 0, typedNewText},
		{"input_not_cleared", newBase(map[string]any{"noClear": true}), 1, typedNewText},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newScene(t, c.cfg)
			on := true
			s.writeConsent(Consent{Enabled: true, Allow: []string{termproto.GuiOpNew}, RestoreAfterNew: &on})
			res := s.newConv(testRepo, typedNewText)
			mustOutcome(t, res, termproto.GuiOutcomeUnknown, termproto.GuiErrOutcomeUnknown)
			if res.SafeToFallback() {
				t.Fatal("unknown 绝不能回退到别的唤醒方式")
			}
			st := s.state()
			if len(st.Sent) != c.wantSent {
				t.Fatalf("页面收到的条数：want %d got %d", c.wantSent, len(st.Sent))
			}
			if hasEvidence(res, "restored") || selectedIs(st, idB) {
				t.Fatalf("结果不明时保持现状（即使所有者打开了还原），便于人去核对：selected=%v evidence=%v", selectedStr(st), res.Evidence)
			}
			if newDraft(st) != c.wantDraft {
				t.Fatalf("点了发送之后不再清理输入框：%q", newDraft(st))
			}
		})
	}
}

// 点了发送之后撞上总时限：unknown，错误码保留为 timeout。
func TestNew_TotalTimeoutAfterSendIsUnknownTimeout(t *testing.T) {
	s := newScene(t, newBase(map[string]any{"newRowMs": 10000}))
	tm := fastTiming()
	tm.Total, tm.NewRow = 2500*time.Millisecond, 10*time.Second
	s.ex = New(Options{DataDir: s.dir, Timing: tm})
	res := s.newConv(testRepo, typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeUnknown, termproto.GuiErrTimeout)
	if res.SafeToFallback() {
		t.Fatal("unknown 绝不能回退到别的唤醒方式")
	}
	if st := s.state(); len(st.Sent) != 1 {
		t.Fatalf("页面其实已经收到了：%+v", st.Sent)
	}
}

// 点发送之前撞上总时限：not_sent，并把原来选中的会话选回来。
func TestNew_TotalTimeoutBeforeSendIsNotSentAndRestores(t *testing.T) {
	// 点 New Agent 之后什么都不出现，直到总时限
	s := newScene(t, newBase(map[string]any{"newMode": "none"}))
	tm := fastTiming()
	tm.Total, tm.NewComposer = 150*time.Millisecond, 5*time.Second
	s.ex = New(Options{DataDir: s.dir, Timing: tm})
	res := s.newConv(testRepo, typedNewText)
	mustOutcome(t, res, termproto.GuiOutcomeNotSent, termproto.GuiErrTimeout)
	st := s.state()
	if len(st.Sent) != 0 || !selectedIs(st, idB) {
		t.Fatalf("超时之后不该留下痕迹：sent=%v selected=%v evidence=%v", st.Sent, selectedStr(st), res.Evidence)
	}
}
