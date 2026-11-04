//go:build linux

package guiwake

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 集成测试：真 Chrome（无头）+ 假「Cursor Agents」页面（testdata/fake-agents.html）。
// 断言两层：执行器的返回值（Outcome / Code / Evidence），和假页面里「真正发出去了什么」（window.__state().sent）。
// 后者才是最终判据——返回 sent 而页面什么都没收到，或返回 not_sent 而页面其实收到了，都是严重缺陷。

func selectedIs(st fakeState, id string) bool { return st.Selected != nil && *st.Selected == id }

// selectedStr 把假页面里「当前选中的会话」写成能读的字符串（Selected 是指针，直接 %v 只会打出地址）。
func selectedStr(st fakeState) string {
	if st.Selected == nil {
		return "<无>"
	}
	return *st.Selected
}

func TestProbe_Snapshot(t *testing.T) {
	s := newScene(t, map[string]any{"convs": convsCfg(idA, idB), "selected": idB})
	res := s.probe("")
	mustOutcome(t, res, termproto.GuiOutcomeRead, "")
	p := res.Probe
	if p == nil || !p.Reachable || p.Pages != 1 || p.RowsTotal != 2 || len(p.Rows) != 2 {
		t.Fatalf("快照不对：%+v", p)
	}
	if p.Selected != idB {
		t.Fatalf("选中的会话应是 B：%+v", p)
	}
	for _, c := range p.Checks {
		if !c.OK {
			t.Fatalf("自检项 %s 不通过：%+v", c.Name, c)
		}
	}
	if p.Selectors != SelectorsVersion {
		t.Fatalf("选择器版本没有带回：%q", p.Selectors)
	}
	if len(s.state().Sent) != 0 || !selectedIs(s.state(), idB) {
		t.Fatal("probe 不该发送任何东西，也不该改变选中的会话")
	}
}

func TestProbe_OneConversationState(t *testing.T) {
	s := newScene(t, map[string]any{"convs": []map[string]any{{"id": idA, "state": "running"}, {"id": idB}}, "selected": idB})
	res := s.probe(idA)
	mustOutcome(t, res, termproto.GuiOutcomeRead, "")
	if res.State != termproto.GuiStateRunning {
		t.Fatalf("A 在运行中：%q", res.State)
	}
	if len(res.Probe.Rows) != 1 || res.Probe.Rows[0].ID != idA {
		t.Fatalf("conv 非空时只返回那一行：%+v", res.Probe.Rows)
	}
}

// probe 的自检第一条就是「侧栏容器恰好 1 个」：0 个和 2 个都必须报不通过——客户端改版之后最先漂移的往往就是它。
func TestProbe_SidebarCountSelfCheck(t *testing.T) {
	for _, n := range []int{0, 1, 2} {
		// 每个场景一个子测试：页面在子测试结束时才关，否则前面的页面还开着，会被当成「多个页面同时匹配」。
		t.Run(fmt.Sprintf("sidebars_%d", n), func(t *testing.T) {
			s := newScene(t, map[string]any{"convs": convsCfg(idA, idB), "selected": idB, "sidebars": n})
			res := s.probe("")
			mustOutcome(t, res, termproto.GuiOutcomeRead, "")
			var got *termproto.GuiCheck
			for i := range res.Probe.Checks {
				if res.Probe.Checks[i].Name == "sidebar" {
					got = &res.Probe.Checks[i]
				}
			}
			if got == nil {
				t.Fatalf("自检里缺少 sidebar 一项：%+v", res.Probe.Checks)
			}
			if got.Got != n || got.OK != (n == 1) {
				t.Fatalf("自检结果不对：%+v", *got)
			}
		})
	}
}

// probe 的结果与审计日志里都不能有聊天内容、会话标题和我们发送的文字。
func TestPrivacy_NoChatTitlesOrTextInResultsOrLog(t *testing.T) {
	secretChat, sentText := "SECRET-CHAT-LINE-9X", "只发这一句话-7Q"
	s := newScene(t, map[string]any{
		"convs": []map[string]any{
			{"id": idA, "bubbles": []map[string]any{{"role": "user", "text": secretChat}, {"role": "assistant", "text": secretChat}}},
			{"id": idB},
		},
		"selected": idB,
	})
	pr := s.probe("")
	res := s.resume(idA, sentText)
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
	for _, r := range []termproto.GuiRes{pr, res} {
		raw, _ := json.Marshal(r)
		for _, secret := range []string{secretChat, sentText, "conversation "} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("结果里不该出现 %q：%s", secret, raw)
			}
		}
	}
	logb, err := os.ReadFile(filepath.Join(s.dir, auditFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logb), sentText) || strings.Contains(string(logb), secretChat) {
		t.Fatalf("审计日志里不该出现文字内容：%s", logb)
	}
	if !strings.Contains(string(logb), "text_len=") || !strings.Contains(string(logb), "op=resume") || !strings.Contains(string(logb), "conv="+idA[:8]) {
		t.Fatalf("审计日志缺少应有的字段：%s", logb)
	}
	if st := s.state(); len(st.Sent) != 1 || st.Sent[0].Text != sentText {
		t.Fatalf("页面最终收到的不对：%+v", st.Sent)
	}
}

func TestResume_HappyPath(t *testing.T) {
	s := newScene(t, map[string]any{"convs": convsCfg(idA, idB), "selected": idB})
	res := s.resume(idA, "继续")
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
	if !hasEvidence(res, "row_clicked", "selected", "state_stopped", "focused", "typed", "text_verified", "send_ready", "send_clicked", "draft_cleared") {
		t.Fatalf("证据不全：%v", res.Evidence)
	}
	st := s.state()
	if len(st.Sent) != 1 || st.Sent[0].Conv != idA || st.Sent[0].Text != "继续" {
		t.Fatalf("页面最终收到的不对：%+v", st.Sent)
	}
	if res.Conv != idA {
		t.Fatalf("结果里的会话编号：%q", res.Conv)
	}
	if !selectedIs(st, idB) || !hasEvidence(res, "restored") {
		t.Fatalf("发送完应把用户原来选中的会话（B）选回来：selected=%v evidence=%v", selectedStr(st), res.Evidence)
	}
}

func TestResume_AlreadySelectedDoesNotClick(t *testing.T) {
	s := newScene(t, map[string]any{"convs": convsCfg(idA, idB), "selected": idA})
	res := s.resume(idA, "继续")
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
	if hasEvidence(res, "row_clicked") || hasEvidence(res, "restored") {
		t.Fatalf("目标本来就选中：不该点行也不用恢复：%v", res.Evidence)
	}
	if st := s.state(); len(st.Sent) != 1 || !selectedIs(st, idA) {
		t.Fatalf("页面最终状态不对：%+v", st)
	}
}

func TestResume_PanelNotMountedYet(t *testing.T) {
	// A 的面板要选中后才挂载（本次实测只有一部分会话的面板常驻 DOM）
	s := newScene(t, map[string]any{"convs": convsCfg(idA, idB), "selected": idB, "mounted": []string{idB}, "mountMs": 120})
	res := s.resume(idA, "继续")
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
	if st := s.state(); len(st.Sent) != 1 || st.Sent[0].Conv != idA {
		t.Fatalf("页面最终收到的不对：%+v", st.Sent)
	}
}

func TestResume_TextIsInsertedVerbatim(t *testing.T) {
	// 文字走 Input.insertText，不拼进脚本：引号、反引号、${}、尖括号与反斜杠都按字面输入
	s := newScene(t, map[string]any{"convs": convsCfg(idA), "selected": idA})
	text := "继续 \"q\" 'q' `b` ${1+1} <b>x</b> \\n </script>"
	res := s.resume(idA, text)
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
	if st := s.state(); len(st.Sent) != 1 || st.Sent[0].Text != text {
		t.Fatalf("页面收到的文字与要发送的不一致：%+v", st.Sent)
	}
}

func TestResume_CollapsedWhitespaceStillVerifies(t *testing.T) {
	// 页面里比较的是折叠空白之后的文字；多个空格不该被误判成「输入不一致」
	s := newScene(t, map[string]any{"convs": convsCfg(idA), "selected": idA})
	res := s.resume(idA, "继续    一下   好吗")
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
}

func TestResume_ConversationFinishesQuickly(t *testing.T) {
	// 点发送之后会话很快又变回已完成：消息数增加仍是证据
	s := newScene(t, map[string]any{"convs": convsCfg(idA), "selected": idA, "finishMs": 20, "assistantReply": true})
	res := s.resume(idA, "继续")
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
	if !hasEvidence(res, "bubble_seen") {
		t.Fatalf("应有消息增加的证据：%v", res.Evidence)
	}
}

// 点发送之前的任何拒绝：not_sent、页面什么都没发出去、没有留下我们输入的文字、用户原来选中的会话被选回来。
func TestResume_Rejections(t *testing.T) {
	type tc struct {
		name         string
		cfg          map[string]any
		conv, repo   string
		code         string
		wantState    string
		clicksRow    bool   // 是否应该点过会话行（点过才有「恢复」）
		typed        bool   // 是否应该已经往输入框里输入过文字（false = 必须在输入之前就停下，页面一个输入事件都没收到）
		draftOf      string // 指定会话的草稿应仍是这个值（别人的草稿绝不动）
		draftOfValue string
	}
	two := convsCfg(idA, idB)
	cases := []tc{
		{name: "running", cfg: map[string]any{"convs": []map[string]any{{"id": idA, "state": "running"}, {"id": idB}}, "selected": idB},
			code: termproto.GuiErrConversationBusy, wantState: termproto.GuiStateRunning},
		{name: "unknown_state_text", cfg: map[string]any{"convs": []map[string]any{{"id": idA, "state": "Queued"}, {"id": idB}}, "selected": idB},
			code: termproto.GuiErrConversationStateUnknown, wantState: termproto.GuiStateUnknown, clicksRow: true},
		{name: "target_has_draft", cfg: map[string]any{"convs": two, "selected": idB, "drafts": map[string]string{idA: "half typed"}},
			code: termproto.GuiErrDraftPresent, clicksRow: true, draftOf: idA, draftOfValue: "half typed"},
		{name: "foreground_draft", cfg: map[string]any{"convs": two, "selected": idB, "drafts": map[string]string{idB: "typing now"}},
			code: termproto.GuiErrForegroundDraft, draftOf: idB, draftOfValue: "typing now"},
		{name: "dialog_open", cfg: map[string]any{"convs": two, "selected": idB, "blocker": true}, code: termproto.GuiErrBlockedDialog},
		{name: "no_such_conversation", cfg: map[string]any{"convs": two, "selected": idB}, conv: idC, code: termproto.GuiErrNoSuchConversation},
		{name: "repo_mismatch", cfg: map[string]any{"convs": two, "selected": idB}, repo: "repo:github.com/other/elsewhere", code: termproto.GuiErrRepoMismatch},
		{name: "duplicate_row", cfg: map[string]any{"convs": two, "selected": idB, "dupRow": idA}, code: termproto.GuiErrSelectorAmbiguous},
		{name: "two_rows_selected", cfg: map[string]any{"convs": two, "selected": idB, "extraSelected": idA}, code: termproto.GuiErrSelectorAmbiguous},
		{name: "panel_never_mounts", cfg: map[string]any{"convs": two, "selected": idB, "mounted": []string{idB}, "neverMount": []string{idA}},
			code: termproto.GuiErrShellNotMounted, clicksRow: true},
		{name: "input_swallowed", cfg: map[string]any{"convs": two, "selected": idB, "rejectInput": true},
			code: termproto.GuiErrInputFailed, clicksRow: true, typed: true},
		{name: "send_button_disabled", cfg: map[string]any{"convs": two, "selected": idB, "sendDisabled": true},
			code: termproto.GuiErrSendDisabled, clicksRow: true, typed: true},
		{name: "send_button_covered", cfg: map[string]any{"convs": two, "selected": idB, "coverSubmit": true},
			code: termproto.GuiErrSendDisabled, clicksRow: true, typed: true},
		{name: "dialog_after_typing", cfg: map[string]any{"convs": two, "selected": idB, "blockerAfterType": true},
			code: termproto.GuiErrBlockedDialog, clicksRow: true, typed: true},
		// 起点没有对话框，点了会话行之后才弹出来：必须在输入之前就停下（点过行，所以要还原选择；typed=false 保证一个字都没输）。
		{name: "dialog_after_selecting_the_row", cfg: map[string]any{"convs": two, "selected": idB, "blockerAfterSelect": true},
			code: termproto.GuiErrBlockedDialog, clicksRow: true},
		// 输入框只留下了一部分文字：核对不过，并且必须把这半截文字清掉（我们输入的前缀才清，别人的内容不动）。
		{name: "input_truncated_is_cleaned_up", cfg: map[string]any{"convs": two, "selected": idB, "truncateInput": 3},
			code: termproto.GuiErrInputFailed, clicksRow: true, typed: true},
		// 行上写着「已完成」，但选中之后会话自己的提交按钮是「停止」：以按钮为准，在输入之前就停下，不往运行中的会话里塞消息。
		{name: "stop_button_while_row_says_completed", cfg: map[string]any{"convs": two, "selected": idB, "stopButton": []string{idA}},
			code: termproto.GuiErrConversationBusy, wantState: termproto.GuiStateRunning, clicksRow: true},
		// 侧栏容器不是恰好 1 个：选择器已经失准，什么都不点。0 个时的错误码要是「选择器缺失」，不能被当成「会话不存在」。
		{name: "sidebar_missing", cfg: map[string]any{"convs": two, "selected": idB, "sidebars": 0}, code: termproto.GuiErrSelectorMissing},
		{name: "sidebar_ambiguous", cfg: map[string]any{"convs": two, "selected": idB, "sidebars": 2}, code: termproto.GuiErrSelectorMissing},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newScene(t, c.cfg)
			conv := c.conv
			if conv == "" {
				conv = idA
			}
			res := s.do(termproto.GuiReq{Op: termproto.GuiOpResume, Idem: s.idem(), Conv: conv, Repo: c.repo, Text: "继续这个任务"})
			mustOutcome(t, res, termproto.GuiOutcomeNotSent, c.code)
			if !termproto.ValidGuiErr(res.Code) || res.Msg == "" {
				t.Fatalf("错误码必须是稳定码且带说明：%+v", res)
			}
			if c.wantState != "" && res.State != c.wantState {
				t.Fatalf("会话状态：want %q got %q", c.wantState, res.State)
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
					t.Fatalf("会话 %s 里留下了我们输入的文字 %q（证据 %v）", id, draft, res.Evidence)
				}
			}
			if !selectedIs(st, idB) {
				t.Fatalf("原来选中的会话（B）应当还是选中：%v（证据 %v）", selectedStr(st), res.Evidence)
			}
			if c.clicksRow != hasEvidence(res, "row_clicked") {
				t.Fatalf("是否点过会话行：want %t，证据 %v", c.clicksRow, res.Evidence)
			}
			if c.clicksRow && !hasEvidence(res, "restored") {
				t.Fatalf("点过会话行之后失败，应把原来选中的会话选回来：%v", res.Evidence)
			}
			if c.typed != (st.Inputs > 0) {
				t.Fatalf("是否输入过文字：want %t，页面收到 %d 个输入事件（证据 %v）——该停的地方要在输入之前就停", c.typed, st.Inputs, res.Evidence)
			}
		})
	}
}

// 文字输入进去之后，页面改选了别的会话（用户或客户端在中途切走）：目标不再是选中状态，发送按钮此时在一个看不见的面板里，绝不能点发送。
//
// 输入的文字留在那个看不见的输入框里，清不掉——不去强行把目标会话再选回来清（那是在用户刚操作过的窗口里再抢两次焦点），
// 而是如实报告 cleanup_failed + draft_left，由上层提示用户。选中状态一律以用户为准：他切到哪里就停在哪里，不再点回「原来的会话」。
func TestResume_SelectionChangesAfterTyping(t *testing.T) {
	cases := []struct {
		name     string
		to       string // 输入之后页面改选到哪个会话
		restored bool   // 改选到的恰好是用户原来的会话（B）：什么都不用点，记 restored；否则记 restore_skipped
	}{
		{"back_to_the_original_conversation", idB, true},
		{"to_a_third_conversation", idC, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newScene(t, map[string]any{"convs": convsCfg(idA, idB, idC), "selected": idB, "switchAfterType": c.to})
			res := s.resume(idA, "继续这个任务")
			mustOutcome(t, res, termproto.GuiOutcomeNotSent, termproto.GuiErrNotSelected)
			st := s.state()
			if len(st.Sent) != 0 {
				t.Fatalf("not_sent 却有消息发出去了：%+v", st.Sent)
			}
			if !hasEvidence(res, "typed") || hasEvidence(res, "send_clicked") {
				t.Fatalf("应当输入过文字、但没有点发送：%v", res.Evidence)
			}
			if !selectedIs(st, c.to) {
				t.Fatalf("选中状态应停在页面切到的地方（%s），实际 %s（证据 %v）", c.to, selectedStr(st), res.Evidence)
			}
			if hasEvidence(res, "restored") != c.restored || hasEvidence(res, "restore_skipped", "selection_moved_on") == c.restored {
				t.Fatalf("还原选中的证据不对（restored 应为 %t）：%v", c.restored, res.Evidence)
			}
			// 清不掉可以，但不许悄悄留下：只要目标会话里还有我们的文字，证据里就必须写明。
			if st.Drafts[idA] != "" && !hasEvidence(res, "cleanup_failed", "draft_left") {
				t.Fatalf("目标会话里留下了我们的文字 %q，却没有如实报告：%v", st.Drafts[idA], res.Evidence)
			}
			for id, d := range st.Drafts {
				if id != idA && d != "" {
					t.Fatalf("会话 %s 里不该有文字：%q", id, d)
				}
			}
		})
	}
}

// 点了发送之后没有（足够的）证据：一律 unknown——不重试、不回退、不清草稿、不抢着恢复原来选中的会话。
func TestResume_AfterClickWithoutEvidenceIsUnknown(t *testing.T) {
	cases := []struct {
		name     string
		cfg      map[string]any
		wantSent int // 页面是否真的收到了（返回 unknown 并不意味着没发出去）
	}{
		{"click_ignored", map[string]any{"convs": convsCfg(idA, idB), "selected": idB, "dropSend": true}, 0},
		{"input_not_cleared", map[string]any{"convs": convsCfg(idA, idB), "selected": idB, "noClear": true}, 1},
		{"cleared_but_nothing_changed", map[string]any{"convs": convsCfg(idA, idB), "selected": idB, "noBubble": true}, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newScene(t, c.cfg)
			res := s.resume(idA, "继续")
			mustOutcome(t, res, termproto.GuiOutcomeUnknown, termproto.GuiErrOutcomeUnknown)
			if res.SafeToFallback() {
				t.Fatal("unknown 绝不能回退到别的唤醒方式")
			}
			st := s.state()
			if len(st.Sent) != c.wantSent {
				t.Fatalf("页面收到的条数：want %d got %d", c.wantSent, len(st.Sent))
			}
			if !selectedIs(st, idA) || hasEvidence(res, "restored") {
				t.Fatalf("结果不明时保持现状，便于人去核对：selected=%v evidence=%v", selectedStr(st), res.Evidence)
			}
			if c.name == "click_ignored" && st.Drafts[idA] != "继续" {
				t.Fatalf("点了发送之后不再清理草稿：%q", st.Drafts[idA])
			}
		})
	}
}

func TestResume_RestoreCanBeTurnedOffByHostOwner(t *testing.T) {
	s := newScene(t, map[string]any{"convs": convsCfg(idA, idB), "selected": idB})
	off := false
	s.writeConsent(Consent{Enabled: true, Allow: []string{termproto.GuiOpResume}, RestoreAfterResume: &off})
	res := s.resume(idA, "继续")
	mustOutcome(t, res, termproto.GuiOutcomeSent, "")
	if st := s.state(); !selectedIs(st, idA) || hasEvidence(res, "restored") {
		t.Fatalf("所有者关掉了恢复：selected=%v evidence=%v", selectedStr(st), res.Evidence)
	}
}

func TestResume_TotalTimeoutIsNotSentAndRestores(t *testing.T) {
	s := newScene(t, map[string]any{"convs": convsCfg(idA, idB), "selected": idB, "mounted": []string{idB}, "mountMs": 700})
	tm := fastTiming()
	tm.Total, tm.Select = 200*time.Millisecond, 2*time.Second
	s.ex = New(Options{DataDir: s.dir, Timing: tm})
	res := s.resume(idA, "继续")
	mustOutcome(t, res, termproto.GuiOutcomeNotSent, termproto.GuiErrTimeout)
	st := s.state()
	if len(st.Sent) != 0 || !selectedIs(st, idB) {
		t.Fatalf("超时之后不该留下痕迹：sent=%v selected=%v evidence=%v", st.Sent, selectedStr(st), res.Evidence)
	}
}
