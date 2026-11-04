package guiwake

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 三个动作的流程。判据与步骤见设计稿 §5.4。
//
// 原则：只要有一步拿不准，就在点发送之前 not_sent 地停下来（附上页面快照，便于校准选择器）；
// 点了发送之后，只有「有证据」才报 sent，没证据一律 unknown——绝不重试，也不回退到别的唤醒方式。

// probe：只读。返回页面快照摘要与选择器自检。conv 非空时顺带判断该会话的状态。
func (o *op) probe(ctx context.Context) termproto.GuiRes {
	s, err := o.snap(ctx, "")
	if err != nil {
		return o.errRes(err)
	}
	if conv := o.req.Conv; conv != "" {
		if rows := s.rowsFor(conv); len(rows) == 1 {
			var sub *snapSubmit
			if eds := s.editorsFor(conv); len(eds) == 1 {
				sub = eds[0].Submit
			}
			o.state = judgeState(o.cfg.Selectors, rows[0].State, sub)
		}
	}
	return o.result(termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, Probe: probeOf(s, o.cfg.Selectors, o.pages, o.browser, o.req.Conv)})
}

// ---- resume：在旧会话里输入文字并发送 ----

func (o *op) resume(ctx context.Context) termproto.GuiRes {
	var prev string
	var changedSelection bool
	res := o.resumeSteps(ctx, &prev, &changedSelection)
	// 收尾：把用户原来选中的会话选回来。没发出去就一定还原；发出去了按同意文件的选项；结果不明时保持现状便于人工查看。
	if changedSelection && prev != "" && prev != o.req.Conv {
		if res.Outcome == termproto.GuiOutcomeNotSent || (res.Outcome == termproto.GuiOutcomeSent && o.cfg.RestoreAfterResume) {
			n := len(o.evidence)
			// 我们留下的样子：选中的恰好是目标会话。
			o.restore(prev, func(cur []snapRow) bool { return len(cur) == 1 && cur[0].ID == o.req.Conv })
			res.Evidence = append(res.Evidence, o.evidence[n:]...)
		}
	}
	return res
}

func (o *op) resumeSteps(ctx context.Context, prevOut *string, changed *bool) termproto.GuiRes {
	t, sel, conv := o.e.t, o.cfg.Selectors, o.req.Conv
	find := map[string]any{"by": "conv", "id": conv}

	s, err := o.snap(ctx, "")
	if err != nil {
		return o.errRes(err)
	}
	if s.Sidebars != 1 {
		return o.fail(termproto.GuiErrSelectorMissing, fmt.Sprintf("侧栏容器匹配了 %d 个（应为 1）", s.Sidebars))
	}
	rows := s.rowsFor(conv)
	switch len(rows) {
	case 0:
		return o.fail(termproto.GuiErrNoSuchConversation, "侧栏里没有这个会话（可能已被删除，或客户端还没有同步到）")
	case 1:
	default:
		return o.fail(termproto.GuiErrSelectorAmbiguous, fmt.Sprintf("同一个会话编号在侧栏里出现了 %d 行", len(rows)))
	}
	if o.req.Repo != "" && !strings.EqualFold(rows[0].Repo, o.req.Repo) {
		return o.fail(termproto.GuiErrRepoMismatch, "会话所在的仓库分组与请求里的仓库不一致")
	}
	if s.Blockers > 0 {
		return o.fail(termproto.GuiErrBlockedDialog, fmt.Sprintf("界面上有 %d 个对话框 / 确认框，不在它们上面操作", s.Blockers))
	}
	cur := s.selectedRows()
	if len(cur) > 1 {
		return o.fail(termproto.GuiErrSelectorAmbiguous, fmt.Sprintf("侧栏里有 %d 行同时处于选中状态", len(cur)))
	}
	if len(cur) == 1 {
		*prevOut = cur[0].ID
	}
	if s.foregroundDraft(conv) {
		return o.fail(termproto.GuiErrForegroundDraft, "用户正在前台的另一个输入框里写东西，不抢焦点")
	}
	if rows[0].State == sel.StateRunning {
		o.state = termproto.GuiStateRunning
		return o.fail(termproto.GuiErrConversationBusy, "会话正在运行，不往运行中的会话里塞消息")
	}

	// 1. 选中目标会话，等面板挂载
	if !rows[0].Selected {
		p, err := o.point(ctx, "row", map[string]any{"id": conv})
		if err != nil {
			return o.errRes(err)
		}
		if !p.OK {
			return o.pointFail(p, "会话行", termproto.GuiErrFocusFailed)
		}
		*changed = true
		if err := o.conn.click(ctx, p.X, p.Y); err != nil {
			return o.errRes(err)
		}
		o.ev("row_clicked")
	}
	var ready *snapshot
	ok, err := o.poll(ctx, t.Select, func(c context.Context) (bool, error) {
		sn, err := o.snap(c, "")
		if err != nil {
			return false, err
		}
		if sn.targetReady(conv) {
			ready = sn
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		return o.errRes(err)
	}
	if !ok {
		if o.last != nil {
			if rs := o.last.rowsFor(conv); len(rs) == 1 && rs[0].Selected {
				return o.fail(termproto.GuiErrShellNotMounted, "会话已选中，但它的面板与输入框没有出现（或匹配数不是 1）")
			}
		}
		return o.fail(termproto.GuiErrNotSelected, "点了会话行，但它没有变成选中状态")
	}
	o.ev("selected")

	// 2. 状态与草稿的复核（这次读的是挂载后的提交按钮）
	row, ed, shell := ready.rowsFor(conv)[0], ready.editorsFor(conv)[0], ready.shellsFor(conv)[0]
	o.state = judgeState(sel, row.State, ed.Submit)
	switch o.state {
	case termproto.GuiStateRunning:
		return o.fail(termproto.GuiErrConversationBusy, "会话正在运行，不往运行中的会话里塞消息")
	case termproto.GuiStateUnknown:
		return o.fail(termproto.GuiErrConversationStateUnknown, fmt.Sprintf("无法确认会话已停止（行状态 %q，提交按钮 %q）", row.State, submitLabel(ed.Submit)))
	}
	o.ev("state_stopped")
	if ed.Draft {
		return o.fail(termproto.GuiErrDraftPresent, "目标会话的输入框里已经有未发送的草稿，不覆盖")
	}
	if ready.Blockers > 0 {
		return o.fail(termproto.GuiErrBlockedDialog, fmt.Sprintf("界面上有 %d 个对话框 / 确认框", ready.Blockers))
	}

	// 3. 聚焦、输入、核对、等发送按钮可用
	if r, ok := o.typeAndVerify(ctx, find); !ok {
		return r
	}

	// 4. 点击前最后复核：仍选中、没有弹窗
	s2, err := o.snap(ctx, "")
	if err != nil {
		o.cleanup(find)
		return o.errRes(err)
	}
	if s2.Blockers > 0 {
		o.cleanup(find)
		return o.fail(termproto.GuiErrBlockedDialog, "输入之后出现了对话框")
	}
	if !s2.targetReady(conv) {
		o.cleanup(find)
		return o.fail(termproto.GuiErrNotSelected, "输入之后目标会话不再是选中状态")
	}
	if r, ok := o.clickSubmit(ctx, find); !ok {
		return r
	}

	// 5. 证据：输入框清空，并且（消息增加 或 会话进入运行中）
	bubblesBefore := shell.Bubbles
	var cleared, bubble, running bool
	ok, err = o.poll(ctx, t.Evidence, func(c context.Context) (bool, error) {
		sn, err := o.snap(c, conv)
		if err != nil {
			return false, err
		}
		eds := sn.editorsFor(conv)
		cleared = len(eds) == 1 && !eds[0].Draft
		shs := sn.shellsFor(conv)
		bubble = len(shs) == 1 && (shs[0].Bubbles > bubblesBefore || shs[0].LastStarts)
		rs := sn.rowsFor(conv)
		running = (len(rs) == 1 && rs[0].State == sel.StateRunning) ||
			(len(eds) == 1 && eds[0].Submit != nil && eds[0].Submit.Label == sel.SubmitStop)
		return cleared && (bubble || running), nil
	})
	if err != nil {
		return o.errRes(err)
	}
	if !ok {
		return o.fail(termproto.GuiErrOutcomeUnknown, fmt.Sprintf("点了发送，但没有取到证据（输入框已清空=%t 消息增加=%t 运行中=%t）", cleared, bubble, running))
	}
	o.ev("draft_cleared")
	if bubble {
		o.ev("bubble_seen")
	}
	if running {
		o.ev("running_seen")
		o.state = termproto.GuiStateRunning
	} else {
		o.state = termproto.GuiStateUnknown
	}
	return o.result(termproto.GuiRes{Outcome: termproto.GuiOutcomeSent})
}

func submitLabel(s *snapSubmit) string {
	if s == nil {
		return ""
	}
	return s.Label
}

// typeAndVerify：聚焦 → Input.insertText → 核对输入框文字 → 等发送按钮可用。任一步失败都会先清掉我们输入的文字再返回。
func (o *op) typeAndVerify(ctx context.Context, find map[string]any) (termproto.GuiRes, bool) {
	t, sel := o.e.t, o.cfg.Selectors
	fr, err := o.focus(ctx, find)
	if err != nil {
		return o.errRes(err), false
	}
	if !fr.OK {
		return o.fail(termproto.GuiErrFocusFailed, fmt.Sprintf("输入框没能获得焦点（匹配 %d 个，可见=%t）", fr.N, !fr.NotVisible)), false
	}
	o.ev("focused")
	if err := o.conn.insertText(ctx, o.req.Text); err != nil {
		o.cleanup(find)
		return o.errRes(err), false
	}
	o.ev("typed")

	var tr *textRes
	ok, err := o.poll(ctx, t.Input, func(c context.Context) (bool, error) {
		x, err := o.readText(c, find)
		if err != nil {
			return false, err
		}
		tr = x
		return x.N == 1 && x.Text == o.ours, nil
	})
	if err != nil {
		o.cleanup(find)
		return o.errRes(err), false
	}
	if !ok {
		o.cleanup(find)
		return o.fail(termproto.GuiErrInputFailed, "输入之后输入框里的文字与要发送的不一致"), false
	}
	o.ev("text_verified")

	ok, err = o.poll(ctx, t.SendReady, func(c context.Context) (bool, error) {
		x, err := o.readText(c, find)
		if err != nil {
			return false, err
		}
		tr = x
		return x.N == 1 && submitReady(sel, x.Submit), nil
	})
	if err != nil {
		o.cleanup(find)
		return o.errRes(err), false
	}
	if !ok {
		o.cleanup(find)
		label, state := "", ""
		if tr != nil && tr.Submit != nil {
			label, state = tr.Submit.Label, tr.Submit.State
		}
		return o.fail(termproto.GuiErrSendDisabled, fmt.Sprintf("发送按钮没有变成可用（文案 %q，状态 %q）", label, state)), false
	}
	o.ev("send_ready")
	return termproto.GuiRes{}, true
}

// clickSubmit 取发送按钮的坐标并点击。**点之前**把 submitted 置位：之后任何失败都是 unknown。
func (o *op) clickSubmit(ctx context.Context, find map[string]any) (termproto.GuiRes, bool) {
	p, err := o.point(ctx, "submit", map[string]any{"find": find})
	if err != nil {
		o.cleanup(find)
		return o.errRes(err), false
	}
	if !p.OK {
		o.cleanup(find)
		return o.pointFail(p, "发送按钮", termproto.GuiErrSendDisabled), false
	}
	o.submitted = true
	if err := o.conn.click(ctx, p.X, p.Y); err != nil {
		return o.errRes(err), false
	}
	o.ev("send_clicked")
	return termproto.GuiRes{}, true
}

// restoreWhy 把「取不到行坐标」的页面脚本错误码收敛成证据里的原因词（只认固定的几个，其余一律 other，
// 不把页面里来的任意字符串写进证据）。
func restoreWhy(code string) string {
	switch code {
	case "not_visible", "covered", "selector_missing", "selector_ambiguous", "bad_request":
		return "restore_point_" + code
	}
	return "restore_point_other"
}

// restore 点回用户原来选中的会话行（独立的短上下文，不受外层超时影响），只记证据，不改结果。
//
// 只在「选中状态仍是我们留下的样子」时才还原（ours 由调用方按动作给出）：这段时间里用户（或客户端自己）要是已经切到了别的会话，
// 他的选择优先，我们不去抢——此时记 restore_skipped + selection_moved_on，不点任何东西。
// 现在选中的本来就是原来的那一行：什么都不用点，记 restored。
//
// 失败时除了 restore_failed 还带一个原因词（restore_cdp_error / restore_point_* / restore_click_error / restore_not_selected），
// 真机上「没能还原」时靠它判断是找不到行、行被盖住、点击没生效还是点了但没选中。
func (o *op) restore(prev string, ours func(cur []snapRow) bool) {
	ctx, cancel := context.WithTimeout(context.Background(), o.e.t.Select+5*time.Second)
	defer cancel()
	s, err := o.snap(ctx, "")
	if err != nil {
		o.ev("restore_failed", "restore_cdp_error")
		return
	}
	switch cur := s.selectedRows(); {
	case len(cur) == 1 && cur[0].ID == prev:
		o.ev("restored")
		return
	case !ours(cur):
		o.ev("restore_skipped", "selection_moved_on")
		return
	}
	p, err := o.point(ctx, "row", map[string]any{"id": prev})
	if err != nil {
		o.ev("restore_failed", "restore_cdp_error")
		return
	}
	if !p.OK {
		o.ev("restore_failed", restoreWhy(p.Code))
		return
	}
	if err := o.conn.click(ctx, p.X, p.Y); err != nil {
		o.ev("restore_failed", "restore_click_error")
		return
	}
	ok, _ := o.poll(ctx, o.e.t.Select, func(c context.Context) (bool, error) {
		sn, err := o.snap(c, "")
		if err != nil {
			return false, err
		}
		rs := sn.rowsFor(prev)
		return len(rs) == 1 && rs[0].Selected, nil
	})
	if ok {
		o.ev("restored")
	} else {
		o.ev("restore_failed", "restore_not_selected")
	}
}

// ---- new：在指定仓库下新建会话并发送第一条消息 ----

func (o *op) newConv(ctx context.Context) termproto.GuiRes {
	var prev string
	var clicked bool
	res := o.newSteps(ctx, &prev, &clicked)
	if clicked && prev != "" {
		if res.Outcome == termproto.GuiOutcomeNotSent || (res.Outcome == termproto.GuiOutcomeSent && o.cfg.RestoreAfterNew) {
			n := len(o.evidence)
			// 我们留下的样子：没有选中任何会话行（停在新会话输入框上），或者选中的恰好是我们新建出来的那一行（点 New Agent 之前不存在的行）。
			o.restore(prev, func(cur []snapRow) bool {
				return len(cur) == 0 || (len(cur) == 1 && !o.rowsBefore[cur[0].ID])
			})
			res.Evidence = append(res.Evidence, o.evidence[n:]...)
		}
	}
	return res
}

func (o *op) newSteps(ctx context.Context, prevOut *string, clicked *bool) termproto.GuiRes {
	t, sel := o.e.t, o.cfg.Selectors
	repo := strings.ToLower(o.req.Repo)

	s, err := o.snap(ctx, "")
	if err != nil {
		return o.errRes(err)
	}
	if s.Sidebars != 1 {
		return o.fail(termproto.GuiErrSelectorMissing, fmt.Sprintf("侧栏容器匹配了 %d 个（应为 1）", s.Sidebars))
	}
	groups := s.repoGroups(repo)
	if len(groups) != 1 {
		return o.fail(termproto.GuiErrRepoNotFound, fmt.Sprintf("侧栏里该仓库分组出现了 %d 次（应为 1）", len(groups)))
	}
	switch g := groups[0]; {
	case g.NewAgents == 0:
		return o.fail(termproto.GuiErrNewAgentMissing, "该仓库分组里没有 New Agent 按钮")
	case g.NewAgents > 1:
		return o.fail(termproto.GuiErrNewAgentAmbiguous, fmt.Sprintf("该仓库分组里有 %d 个 New Agent 按钮", g.NewAgents))
	case g.NewEnabled == 0:
		return o.fail(termproto.GuiErrNewAgentDisabled, "该仓库分组里的 New Agent 按钮当前不可用")
	}
	if s.Blockers > 0 {
		return o.fail(termproto.GuiErrBlockedDialog, fmt.Sprintf("界面上有 %d 个对话框 / 确认框，不在它们上面操作", s.Blockers))
	}
	cur := s.selectedRows()
	if len(cur) > 1 {
		return o.fail(termproto.GuiErrSelectorAmbiguous, fmt.Sprintf("侧栏里有 %d 行同时处于选中状态", len(cur)))
	}
	if len(cur) == 1 {
		*prevOut = cur[0].ID
	}
	if s.foregroundDraft("") {
		return o.fail(termproto.GuiErrForegroundDraft, "用户正在前台的输入框里写东西，不抢焦点")
	}
	for _, e := range s.Editors {
		if e.ID == "" && e.Visible {
			return o.fail(termproto.GuiErrDraftPresent, "界面上已经有一个新会话输入框，无法确认它属于哪个仓库，不使用")
		}
	}
	beforeRows := map[string]bool{}
	for _, id := range s.rowIDs() {
		beforeRows[id] = true
	}
	o.rowsBefore = beforeRows
	beforeEds := []string{}
	beforeEdSet := map[string]bool{}
	for _, e := range s.Editors {
		if e.ID != "" && !beforeEdSet[e.ID] {
			beforeEdSet[e.ID] = true
			beforeEds = append(beforeEds, e.ID)
		}
	}

	// 1. 点 New Agent，等新输入框
	p, err := o.point(ctx, "newAgent", map[string]any{"repo": repo})
	if err != nil {
		return o.errRes(err)
	}
	if !p.OK {
		return o.pointFail(p, "New Agent 按钮", termproto.GuiErrFocusFailed)
	}
	*clicked = true
	if err := o.conn.click(ctx, p.X, p.Y); err != nil {
		return o.errRes(err)
	}
	o.ev("new_agent_clicked")

	var find map[string]any
	var via string
	var composer snapEditor
	ok, err := o.poll(ctx, t.NewComposer, func(c context.Context) (bool, error) {
		sn, err := o.snap(c, "")
		if err != nil {
			return false, err
		}
		// 判据 B：出现了新的、已选中的会话行，且它的输入框唯一可见
		for _, r := range sn.newRows(beforeRows) {
			if r.Selected {
				if eds := sn.editorsFor(r.ID); len(eds) == 1 && eds[0].Visible {
					find, via, composer = map[string]any{"by": "conv", "id": r.ID}, "row", eds[0]
					return true, nil
				}
			}
		}
		// 判据 A：恰好 1 个新的可见输入框（编号属性为空，或不在点击之前的集合里）
		if cands := sn.newEditorCandidates(beforeEdSet); len(cands) == 1 {
			find, via, composer = map[string]any{"by": "new", "before": beforeEds}, "editor", cands[0]
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		return o.errRes(err)
	}
	if !ok {
		n := 0
		if o.last != nil {
			n = len(o.last.newEditorCandidates(beforeEdSet))
		}
		return o.fail(termproto.GuiErrNewComposerMissing, fmt.Sprintf("点了 New Agent 之后没有恰好出现 1 个新的输入框（候选 %d 个）", n))
	}
	o.ev("new_composer_" + via)
	if composer.Draft {
		return o.fail(termproto.GuiErrDraftPresent, "新建的输入框里已经有内容，不覆盖")
	}

	// 2. 输入、核对、等发送按钮可用、点击前最后复核
	if r, ok := o.typeAndVerify(ctx, find); !ok {
		return r
	}
	s2, err := o.snap(ctx, "")
	if err != nil {
		o.cleanup(find)
		return o.errRes(err)
	}
	if s2.Blockers > 0 {
		o.cleanup(find)
		return o.fail(termproto.GuiErrBlockedDialog, "输入之后出现了对话框")
	}
	if r, ok := o.clickSubmit(ctx, find); !ok {
		return r
	}

	// 3. 证据：我们的文字不再出现在任何输入框里，并且出现了新的会话行
	var newRows []snapRow
	var cleared bool
	ok, err = o.poll(ctx, t.NewRow, func(c context.Context) (bool, error) {
		sn, err := o.snap(c, "")
		if err != nil {
			return false, err
		}
		cleared = !sn.anyOurs()
		newRows = sn.newRows(beforeRows)
		return cleared && len(newRows) >= 1, nil
	})
	if err != nil {
		return o.errRes(err)
	}
	if !ok {
		if !cleared {
			return o.fail(termproto.GuiErrOutcomeUnknown, "点了发送，但输入框里仍有我们输入的文字")
		}
		return o.fail(termproto.GuiErrNewIDUnresolved, "输入框已清空，但没有出现新的会话行，无法确认新会话的编号")
	}
	// 再观察一小会儿：第二个新行可能稍晚出现
	select {
	case <-time.After(t.Settle):
	case <-ctx.Done():
	}
	if sn, err := o.snap(ctx, ""); err == nil {
		newRows = sn.newRows(beforeRows)
		cleared = !sn.anyOurs()
	}
	o.ev("draft_cleared")

	res := termproto.GuiRes{Outcome: termproto.GuiOutcomeSent}
	switch {
	case len(newRows) == 1 && termproto.ValidGuiConv(newRows[0].ID):
		o.conv = newRows[0].ID
		o.ev("new_row")
		if !strings.EqualFold(newRows[0].Repo, o.req.Repo) {
			o.ev("repo_differs")
			res.Msg = "新会话出现在另一个仓库分组下，请到客户端里确认"
		}
		o.state = termproto.GuiStateUnknown
		if newRows[0].State == sel.StateRunning {
			o.state = termproto.GuiStateRunning
		}
	case len(newRows) == 1:
		res.Code, res.Msg = termproto.GuiErrNewIDAmbiguous, "新会话行的编号不是预期的 UUID 形态"
	default:
		res.Code, res.Msg = termproto.GuiErrNewIDAmbiguous, fmt.Sprintf("同时出现了 %d 个新的会话行，无法确定哪一个是新建的", len(newRows))
	}
	return o.result(res)
}
