package mcp

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 追踪块在 MCP 层的落点（#330 R1，据 idcm-core 的问卷；判定与文案在 internal/asyncmode/tracking.go，
// 查询在 internal/store/work_tracking.go）：
//   - 反馈回执头里的 track: 行（放在 resident: 之前，上下文被压缩后的智能体每次汇报都会读到）；
//   - workflow_context(inbox) 返回的最前面（读收件箱时第一眼就能看到哪些任务久没更新、在等用户什么）；
//   - task_board overview 里的结构化块（stale_working / due_watch / ready_tasks / orphan_parents / pending_asks）与 warnings。
//
// 只对异步生效的工作流输出：同步会话与没配置过异步的工作流，回执、收件箱与概览逐字节不变（INV-2）。
// 通知偏好里的 track_off 能整体关掉，track_stale_minutes 调「久未更新」的门槛。
// 这是软提示：查询出错就当没有，不能因此拖垮回执。

// trackingSettings 判定追踪块要不要出（异步生效、且用户没关），并给出「久未更新」的生效门槛。
// 读偏好失败时按默认门槛继续：少一行提示比让回执出错更糟。
func (s *Server) trackingSettings(ctx context.Context, workflowID string, now time.Time) (staleAfter time.Duration, ok bool) {
	info, err := s.store.WorkflowModeInfo(ctx, workflowID, now)
	if err != nil || !info.State.Effective {
		return 0, false
	}
	prefs, err := s.store.GetNotifyPrefs(ctx)
	if err != nil {
		return asyncmode.TrackStaleDefault, true
	}
	if prefs.TrackOff {
		return 0, false
	}
	return prefs.TrackStaleAfter(), true
}

// trackingLines 构建追踪块：几行以 track: 开头的短行，没有任何可说的（或不该出）时返回 nil。
// forInbox 为真时「在等用户」一行还带上评审任务；反馈回执的 tasks: 行已经点名评审任务，所以回执里不重复。
func (s *Server) trackingLines(ctx context.Context, workflowID string, now time.Time, forInbox bool) []string {
	staleAfter, ok := s.trackingSettings(ctx, workflowID, now)
	if !ok {
		return nil
	}
	var lines []string
	stale, staleTotal := s.store.StaleWorking(ctx, workflowID, now, staleAfter, asyncmode.GateListMax)
	lines = append(lines, asyncmode.TrackLine(asyncmode.StaleText(stale, staleTotal, staleAfter)))
	due, dueTotal, ready, readyTotal := s.store.ScheduleWatch(ctx, workflowID, now, asyncmode.GateListMax)
	lines = append(lines, asyncmode.TrackLine(asyncmode.DueText(due, dueTotal)), asyncmode.TrackLine(asyncmode.ReadyText(ready, readyTotal)))
	orphans, orphanTotal := s.store.OrphanParents(ctx, workflowID, now, asyncmode.TrackOrphanIdleAfter, asyncmode.GateListMax)
	lines = append(lines, asyncmode.TrackLine(asyncmode.OrphanText(orphans, orphanTotal)))

	// 暂缓任务该看一眼（#424）：可恢复的、该复评的（口径是名下；没有恢复条件的旧任务只在 overview 的警告里点名，不在回执里反复说）。
	w := s.store.ShelvedWatch(ctx, workflowID, false, now, asyncmode.GateListMax)
	lines = append(lines, asyncmode.TrackLine(asyncmode.ShelvedText(w.Recoverable, w.RecoverableTotal, w.ReviewDue, w.ReviewDueTotal, model.WorkShelvedReviewAfterDays)))

	asks, askTotal, askLongest := s.store.PendingAsks(ctx, workflowID, now, asyncmode.GateListMax)
	var (
		reviews       []asyncmode.ReviewTask
		reviewTotal   int
		reviewLongest time.Duration
	)
	if forInbox {
		reviews, reviewTotal, reviewLongest = s.store.UserReviewWaiting(ctx, workflowID, now, asyncmode.GateListMax)
	}
	lines = append(lines, asyncmode.TrackLine(asyncmode.WaitingText(asks, askTotal, askLongest, reviews, reviewTotal, reviewLongest)))
	return asyncmode.TrackBlock(lines)
}

// shelvedRows 把暂缓盘点的一类写成 overview 里的任务行：{ref, title, idle, why?}。
func shelvedRows(items []asyncmode.ShelvedTask) []map[string]any {
	rows := make([]map[string]any, 0, len(items))
	for _, it := range items {
		row := map[string]any{"ref": fmt.Sprintf("#%d", it.Seq), "title": trimTo(it.Title, 60), "idle": asyncmode.FormatIdle(it.Idle)}
		if it.Why != "" {
			row["why"] = trimTo(it.Why, model.WorkResumeWhenMax)
		}
		rows = append(rows, row)
	}
	return rows
}

// addShelvedOverview 在 task_board overview 里补「暂缓盘点」（#424）：暂缓不是垃圾桶，每次回到清单（开工、上下文重置）都该看一眼
// 暂缓里有没有满足条件、该恢复的。同步 / 异步会话都有，按整张板盘点；没有要看的暂缓任务时什么都不加，概览与以前一致。
//   - shelved_watch.recoverable：设了前置 / 「不早于」且全部满足的暂缓任务——可以恢复了；
//   - shelved_watch.review_due：只有文字恢复条件且超过 30 天没动的，或前置已被废弃的——该复评；
//   - shelved_watch.no_condition：没有任何恢复条件的旧暂缓任务（#424 之前写入，不追溯）；
//   - warnings：可恢复 / 该复评各一条（点名 + 怎么处理）；没有恢复条件的旧任务一条（补条件，或决定不做了就置废弃）。
func (s *Server) addShelvedOverview(ctx context.Context, wf string, out map[string]any) {
	w := s.store.ShelvedWatch(ctx, wf, true, time.Now(), asyncmode.GateListMax)
	if w.Empty() {
		return
	}
	block := map[string]any{}
	add := func(key string, total int, rows []map[string]any) {
		b := map[string]any{"total": total, "tasks": rows}
		if total > len(rows) {
			b["more"] = total - len(rows)
		}
		block[key] = b
	}
	if w.RecoverableTotal > 0 {
		add("recoverable", w.RecoverableTotal, shelvedRows(w.Recoverable))
	}
	if w.ReviewDueTotal > 0 {
		add("review_due", w.ReviewDueTotal, shelvedRows(w.ReviewDue))
	}
	var warnings []string
	if text := asyncmode.ShelvedText(w.Recoverable, w.RecoverableTotal, w.ReviewDue, w.ReviewDueTotal, model.WorkShelvedReviewAfterDays); text != "" {
		warnings = append(warnings, text+"。")
	}
	if w.NoConditionTotal > 0 {
		refs := make([]string, 0, len(w.NoCondition))
		for _, it := range w.NoCondition {
			refs = append(refs, fmt.Sprintf("#%d", it.Seq))
		}
		nb := map[string]any{"total": w.NoConditionTotal, "refs": refs}
		if w.NoConditionTotal > len(refs) {
			nb["more"] = w.NoConditionTotal - len(refs)
		}
		block["no_condition"] = nb
		names := strings.Join(refs, "、")
		if w.NoConditionTotal > len(refs) {
			names += fmt.Sprintf(" 等共 %d 个", w.NoConditionTotal)
		}
		warnings = append(warnings, fmt.Sprintf("有暂缓任务没有写恢复条件：%s——补上 resume_when（一句话）/ blocked_by / not_before；写不出回来的路，就置废弃（abandoned，写结论）。新的暂缓必须写明怎么回来。", names))
	}
	block["how"] = "暂缓 = 决定先不做、但有一条回来的路（resume_when / blocked_by / not_before）。可恢复：条件都满足了，置回待办 / 进行中；该复评：文字条件放久了没人盯，或前置已废弃——条件还在就在进展里记一句再看过，不会回来就置废弃（abandoned，写结论）。"
	out["shelved_watch"] = block
	prev, _ := out["warnings"].([]string)
	out["warnings"] = append(prev, warnings...)
}

// addTrackingOverview 在 task_board overview 里补追踪信息（#330 R1）；非异步会话什么都不加，概览与以前一致。
//   - stale_working：{total, after, tasks:[{ref, state, title, idle, progress}]}，名下久未更新的进行中 / 验证中任务；
//   - due_watch（#330 R2）：{total, tasks:[{ref, state, title, overdue_by | due_in}]}，名下已逾期 / 24 小时内到期的任务，最紧的在前；
//   - ready_tasks（#330 R2）：{total, tasks:[{ref, title}]}，前置都已满足 / 已到「不早于」的待办任务；
//   - orphan_parents：{total, parents:[{ref, title, kind, children, open?, idle?}]}，待收口的父任务；
//   - pending_asks：{total, asks:[{ref, title, risk, waiting}]}，还在等用户答复的确认卡；
//   - warnings：前几项各追加一条（点名 + 怎么处理），确认卡等了 24 小时以上再追加一条（追加在其他警告之后）。
func (s *Server) addTrackingOverview(ctx context.Context, wf string, out map[string]any) {
	now := time.Now()
	staleAfter, ok := s.trackingSettings(ctx, wf, now)
	if !ok {
		return
	}
	var warnings []string

	if items, total := s.store.StaleWorking(ctx, wf, now, staleAfter, asyncmode.GateListMax); total > 0 && len(items) > 0 {
		shown := make([]map[string]any, 0, len(items))
		for _, it := range items {
			row := map[string]any{
				"ref":   fmt.Sprintf("#%d", it.Seq),
				"state": it.State,
				"title": trimTo(it.Title, 60),
				"idle":  asyncmode.FormatIdle(it.Idle),
			}
			if p := trimTo(it.Progress, 120); p != "" {
				row["progress"] = p
			}
			shown = append(shown, row)
		}
		block := map[string]any{"total": total, "after": asyncmode.FormatIdle(staleAfter), "tasks": shown}
		if total > len(shown) {
			block["more"] = total - len(shown)
		}
		out["stale_working"] = block
		warnings = append(warnings, asyncmode.StaleText(items, total, staleAfter))
	}

	due, dueTotal, ready, readyTotal := s.store.ScheduleWatch(ctx, wf, now, asyncmode.GateListMax)
	if dueTotal > 0 && len(due) > 0 {
		shown := make([]map[string]any, 0, len(due))
		for _, it := range due {
			row := map[string]any{"ref": fmt.Sprintf("#%d", it.Seq), "state": it.State, "title": trimTo(it.Title, 60)}
			if it.Left < 0 {
				row["overdue_by"] = asyncmode.FormatIdle(-it.Left)
			} else {
				row["due_in"] = asyncmode.FormatIdle(it.Left)
			}
			shown = append(shown, row)
		}
		block := map[string]any{"total": dueTotal, "tasks": shown}
		if dueTotal > len(shown) {
			block["more"] = dueTotal - len(shown)
		}
		out["due_watch"] = block
		warnings = append(warnings, asyncmode.DueText(due, dueTotal))
	}
	if readyTotal > 0 && len(ready) > 0 {
		shown := make([]map[string]any, 0, len(ready))
		for _, it := range ready {
			shown = append(shown, map[string]any{"ref": fmt.Sprintf("#%d", it.Seq), "title": trimTo(it.Title, 60)})
		}
		block := map[string]any{"total": readyTotal, "tasks": shown}
		if readyTotal > len(shown) {
			block["more"] = readyTotal - len(shown)
		}
		out["ready_tasks"] = block
		warnings = append(warnings, asyncmode.ReadyText(ready, readyTotal))
	}

	if items, total := s.store.OrphanParents(ctx, wf, now, asyncmode.TrackOrphanIdleAfter, asyncmode.GateListMax); total > 0 && len(items) > 0 {
		shown := make([]map[string]any, 0, len(items))
		for _, it := range items {
			row := map[string]any{
				"ref":      fmt.Sprintf("#%d", it.Seq),
				"title":    trimTo(it.Title, 60),
				"state":    it.State,
				"kind":     it.Kind,
				"children": fmt.Sprintf("%d/%d", it.Done, it.Total),
			}
			switch it.Kind {
			case asyncmode.OrphanLastOne:
				row["open"] = fmt.Sprintf("#%d", it.OpenSeq)
			case asyncmode.OrphanIdle:
				row["idle"] = asyncmode.FormatIdle(it.Idle)
			}
			shown = append(shown, row)
		}
		block := map[string]any{"total": total, "parents": shown}
		if total > len(shown) {
			block["more"] = total - len(shown)
		}
		out["orphan_parents"] = block
		warnings = append(warnings, asyncmode.OrphanText(items, total))
	}

	if items, total, longest := s.store.PendingAsks(ctx, wf, now, asyncmode.GateListMax); total > 0 && len(items) > 0 {
		shown := make([]map[string]any, 0, len(items))
		for _, it := range items {
			shown = append(shown, map[string]any{
				"ref":     it.Ref,
				"title":   trimTo(it.Title, 60),
				"risk":    it.Risk,
				"waiting": asyncmode.FormatIdle(it.Age),
			})
		}
		block := map[string]any{"total": total, "asks": shown}
		if total > len(shown) {
			block["more"] = total - len(shown)
		}
		out["pending_asks"] = block
		if longest >= asyncmode.TrackAskStaleAfter {
			warnings = append(warnings, fmt.Sprintf("有确认卡已等 %s 没答复（%s）——下次汇报里点名催一下；确实不用等了就撤回（async_ask withdraw）。",
				asyncmode.FormatIdle(longest), asyncmode.AskNames(items, total)))
		}
	}

	if len(warnings) > 0 {
		prev, _ := out["warnings"].([]string)
		out["warnings"] = append(prev, warnings...)
	}
}
