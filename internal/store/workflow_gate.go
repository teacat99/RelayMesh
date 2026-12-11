package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 严格收尾门（#232 D2，决策 D-375；#376 起收尾只看事实，不再有回复窗口，决策 D-571）。
//
// 用户的要求是「做完所有非搁置任务再结束会话」。收尾门把口径定成「本会话名下还有多少个没做完的任务」：
//   - 范围：待办 / 进行中 / 验证中，不按时间截断；已完成 / 已搁置 / 评审不算（暂缓与评审是「放下」的两个正规出口：
//     决定先不做的置暂缓，球在用户手里、等拍板的置评审，#325）；
//   - 「本会话名下」按指派关系判定，避免两个会话互相等对方而死锁（见 gateWhere 的逐条注释与单测矩阵）；
//   - 门关着（StrictWrapupOff）时未完成任务不挡收尾；放行（GateReleased）时允许带着它们收尾，但界面仍能看到被放行的任务。
//
// 「现在能不能收尾」的完整判定（任务 + 收件箱未读 + 没接上的答复）在 WrapupStatus，回执、stop hook 与 Web 都读它。

// gateWhere 是「挡着 @wf 这个会话收尾的任务」的查询条件。三类状态、四种归属：
//
//	待办 / 进行中：谁该动手谁挡着——
//	  · 没有指派：创建它的会话；
//	  · 已指派（含已派未接、已接取）：承接者；
//	  · 承接者拒绝（declined）：回到派发者手里等重派，此时挡着的是派发者而不是拒绝的人；
//	验证中（review）：谁该验收谁挡着——
//	  · 没有指派 / 自己派给自己：自己；
//	  · 协作指派（派发者 ≠ 承接者）：已交付待验收，挡着的是派发者；人在 Web 上派的（派发者为空）没有 Agent 要验收，不挡任何会话。
//
// 整个条件外面再包一层括号，免得与调用方追加的条件组合时被 OR 截断。
const gateWhere = `(
	(state IN ('todo','doing') AND (
		(assignee_workflow_id = '' AND workflow_id = @wf)
		OR (assignee_workflow_id = @wf AND claim_state <> 'declined')
		OR (claim_state = 'declined' AND assigned_by_workflow_id = @wf)
	))
	OR (state = 'review' AND (
		(assignee_workflow_id = '' AND workflow_id = @wf)
		OR (assignee_workflow_id = @wf AND assigned_by_workflow_id = @wf)
		OR (assignee_workflow_id <> '' AND assignee_workflow_id <> assigned_by_workflow_id AND assigned_by_workflow_id = @wf)
	))
)`

// gateTasks 返回挡着 wf 收尾的任务：total 是总数，tasks 是按编号升序的前 limit 个。
// 数总数出错时返回错误：调用方按「放行」处理（宁可放行也不把会话钉死，G5），但要如实说出来、不能装成清零；
// 总数拿到了、只是列名单出错时返回总数与空名单，不算失败（名单为空时回执只报个数）。
func (s *Store) gateTasks(ctx context.Context, wf string, limit int) (tasks []asyncmode.GateTask, total int, err error) {
	q := func() *gorm.DB {
		return s.db.WithContext(ctx).Model(&model.WorkItem{}).Where(gateWhere, sql.Named("wf", wf))
	}
	var n int64
	if err := q().Count(&n).Error; err != nil {
		return nil, 0, err
	}
	if n == 0 {
		return nil, 0, nil
	}
	total = int(n)
	var rows []model.WorkItem
	if err := q().Select("id", "seq", "state", "title").Order("seq ASC, id ASC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, total, nil
	}
	tasks = make([]asyncmode.GateTask, 0, len(rows))
	for _, r := range rows {
		tasks = append(tasks, asyncmode.GateTask{ID: r.ID, Seq: r.Seq, State: r.State, Title: r.Title})
	}
	return tasks, total, nil
}

// GateInfo 是某个会话此刻的收尾门状态（Web 弹层与 task_board overview 用）。
type GateInfo struct {
	// Strict 门开着（用户没关）；Released 已被用户「本次放行」。
	Strict   bool
	Released bool
	// Total 是挡着收尾的任务总数，Tasks 是其中按编号升序的前 asyncmode.GateViewMax 个。
	Total int
	Tasks []asyncmode.GateTask
	// QueryFailed 表示任务查询出错：Total / Tasks 不可信，调用方按放行处理并如实说明。
	QueryFailed bool
}

// WorkflowGate 读取某个会话的收尾门状态。没有模式行（从未开启过异步）时全为零值：没有门可言。
func (s *Store) WorkflowGate(ctx context.Context, workflowID string) (GateInfo, error) {
	wf := strings.TrimSpace(workflowID)
	var g GateInfo
	if wf == "" {
		return g, nil
	}
	var row model.WorkflowMode
	if err := s.db.WithContext(ctx).Where("workflow_id = ?", wf).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return g, nil
		}
		return g, err
	}
	g.Strict = !row.StrictWrapupOff
	if !g.Strict {
		return g, nil
	}
	g.Released = row.GateReleased
	tasks, total, err := s.gateTasks(ctx, wf, asyncmode.GateViewMax)
	if err != nil {
		g.QueryFailed = true
		return g, nil
	}
	g.Tasks, g.Total = tasks, total
	return g, nil
}

// WrapupStatus 是 asyncmode.Wrapup 判定加上界面要显示的「收尾追问已用完」记录：回执的 wrapup: 行、stop hook 的追问、
// Web 的收尾门徽标读的都是它，口径只有这一份（#376）。
type WrapupStatus struct {
	asyncmode.Wrapup
	// StopNoteAt 不为空：stop hook 的追问已经用完，而本会话仍有没做完的事；StopNoteLeft 是此刻还剩几项。
	StopNoteAt   *time.Time
	StopNoteLeft int
}

// WrapupStatus 读取某个会话此刻的收尾判定。没有模式行（从未开启过异步）时是零值：没有收尾判定可言。
func (s *Store) WrapupStatus(ctx context.Context, workflowID string, now time.Time) (WrapupStatus, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return WrapupStatus{}, nil
	}
	var row model.WorkflowMode
	if err := s.db.WithContext(ctx).Where("workflow_id = ?", wf).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return WrapupStatus{}, nil
		}
		return WrapupStatus{}, err
	}
	return s.WrapupStatusOf(ctx, row, now)
}

// WrapupStatusOf 同 WrapupStatus，但用调用方已经读到的模式行（回执热路径上不再多读一次）。
// 顺带做两件「自动复位」：未完成项清零时，上一轮的「本次放行」与「收尾追问已用完」记录到此为止，不留到下一批任务上。
// 复位是尽力而为的写入，失败不影响判定。
func (s *Store) WrapupStatusOf(ctx context.Context, row model.WorkflowMode, now time.Time) (WrapupStatus, error) {
	wf := strings.TrimSpace(row.WorkflowID)
	var st WrapupStatus
	if wf == "" {
		return st, nil
	}
	w := &st.Wrapup
	w.Strict = !row.StrictWrapupOff
	w.Released = w.Strict && row.GateReleased // 门关着没有「放行」一说
	if w.Strict {
		tasks, total, err := s.gateTasks(ctx, wf, asyncmode.GateViewMax)
		if err != nil {
			w.QueryFailed = true
		} else {
			w.Tasks, w.Total = tasks, total
		}
	}
	// 答复没接上是软查询（出错当没有）；门关着时只当 tasks: 行里的软提醒用，不进判定（见 Wrapup.AnswerBlockers）。
	w.Answered, w.AnsweredTotal = s.ParkedAfterAnswer(ctx, wf, now, asyncmode.GateListMax)

	sum, err := s.InboxSummary(ctx, wf, now)
	if err != nil {
		return st, err
	}
	w.Unread, w.UnreadAnswers = sum.Unread, sum.UnreadAnswers

	left := 0
	if w.Strict {
		left = w.Total + w.AnsweredTotal
	}
	known := !w.Strict || !w.QueryFailed // 查询出错时不知道是不是清零，不能据此复位
	if known && left == 0 {
		upd := map[string]any{}
		if row.GateReleased {
			upd["gate_released"] = false
			w.Released = false
		}
		if row.StopNoteAt != nil {
			upd["stop_note_at"], upd["stop_note_n"] = nil, 0
		}
		if len(upd) > 0 {
			_ = s.db.WithContext(ctx).Model(&model.WorkflowMode{}).Where("workflow_id = ?", wf).Updates(upd).Error
		}
	} else if row.StopNoteAt != nil && known {
		st.StopNoteAt, st.StopNoteLeft = row.StopNoteAt, left
	}
	return st, nil
}

// RecordStopNote 记下「stop hook 的追问已经用完，本会话仍有 n 项没做完」（#376）：Web 上据此显示一条可见的提示。
// 只更新已有的工作流行（没有行说明从未开启过异步）；用户回复、改收尾门开关或这些项清零时复位。
func (s *Store) RecordStopNote(ctx context.Context, workflowID string, n int, now time.Time) error {
	wf := strings.TrimSpace(workflowID)
	if wf == "" || n <= 0 {
		return nil
	}
	return s.db.WithContext(ctx).Model(&model.WorkflowMode{}).Where("workflow_id = ?", wf).
		Updates(map[string]any{"stop_note_at": now, "stop_note_n": n}).Error
}

// ReleaseGate 「本次放行」：允许智能体带着未完成的任务（与没接上的答复）收尾，任务本身一概不动（#376）。
// 下一次用户回复、改收尾门开关、或这些项清零时自动复位。门已关、或本来就没有东西挡着时放行没有意义，返回冲突并说明。
func (s *Store) ReleaseGate(ctx context.Context, workflowID string, now time.Time) error {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return NewInvalidInputError("workflow_id 不能为空")
	}
	var row model.WorkflowMode
	if err := s.db.WithContext(ctx).Where("workflow_id = ?", wf).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return NewNotFoundError("这个会话还没有开启过异步对话，没有收尾门可放行")
		}
		return err
	}
	if row.StrictWrapupOff {
		return NewConflictError("这个会话的收尾门已经关闭，不需要放行", 0)
	}
	_, total, err := s.gateTasks(ctx, wf, 1)
	if err != nil {
		return err
	}
	_, answered := s.ParkedAfterAnswer(ctx, wf, now, 1)
	if total == 0 && answered == 0 {
		return NewConflictError("现在没有未完成任务挡着收尾，不需要放行", 0)
	}
	if row.GateReleased && row.StopNoteAt == nil {
		return nil
	}
	// 放行也是用户对「追问已用完」那条记录的回应：一并清掉，不再留着提示。
	return s.db.WithContext(ctx).Model(&model.WorkflowMode{}).Where("workflow_id = ?", wf).
		Updates(map[string]any{"gate_released": true, "stop_note_at": nil, "stop_note_n": 0}).Error
}

// ---- 评审 / 暂缓要写明缘由（#232 D2 的软提醒；#325 起覆盖评审）----
//
// 收尾门把「暂缓」变成放下任务的正规出口，也就多了一条偷懒的路：把做不完的统统置暂缓、什么也不写。
// #325 起，要等用户拍板的任务有了自己的位置「评审」，这两个「停靠」状态（评审 / 暂缓，见 model.IsParkedWorkState）
// 共用同一套软提醒：用户（Q84）的要求是「需要我决策的全部使用确认卡」，所以刚置评审或暂缓的任务，
// 进展里应当写明在等哪张确认卡（Q<N>）或在等什么别的条件；没写的，回执 tasks: 行与 task_board overview
// 会温和地提醒一次。只是提醒，不拦截。

// ParkNagWindow 是「刚停靠」的时间范围：只提醒最近这段时间内置的评审 / 暂缓，历史上早已搁置的任务不翻旧账。
const ParkNagWindow = 24 * time.Hour

// parkedWhere 是「@wf 名下的评审 / 暂缓任务」：没有指派归创建者，已指派归承接者（与 gateWhere 的待办 / 进行中同口径）。
const parkedWhere = `(state IN ('shelved','user_review') AND (
	(assignee_workflow_id = '' AND workflow_id = @wf)
	OR assignee_workflow_id = @wf
))`

// userReviewWhere 是「@wf 名下评审中的任务」，归属口径与 parkedWhere 相同。
const userReviewWhere = `(state = 'user_review' AND (
	(assignee_workflow_id = '' AND workflow_id = @wf)
	OR assignee_workflow_id = @wf
))`

var parkReasonRe = regexp.MustCompile(`Q\d+`)

// ParkExplained 判断一个评审 / 暂缓任务有没有写明缘由：进展 / 引用里带确认卡编号（Q<N>），或写了「等…」，
// 或已经有结论（说明是收尾性的搁置，不是在等谁）；暂缓任务写了恢复条件 / 前置 / 「不早于」（#424）本身就是缘由。
func ParkExplained(it model.WorkItem) bool {
	if strings.TrimSpace(it.Conclusion) != "" {
		return true
	}
	if it.State == model.WorkStateShelved && it.HasResumePath() {
		return true
	}
	text := it.Progress + "\n" + strings.Join(it.Refs, "\n")
	return parkReasonRe.MatchString(text) || strings.Contains(text, "等")
}

// ParkedUnexplained 返回 wf 名下、最近 ParkNagWindow 内置为评审 / 暂缓、却没写明缘由的任务（按编号升序，最多 limit 个），
// total 是总数。查询出错时返回空（提醒是软的，查不出来就不提醒）。
func (s *Store) ParkedUnexplained(ctx context.Context, workflowID string, now time.Time, limit int) (tasks []asyncmode.GateTask, total int) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return nil, 0
	}
	var rows []model.WorkItem
	if err := s.db.WithContext(ctx).Model(&model.WorkItem{}).
		Where(parkedWhere, sql.Named("wf", wf)).
		Where("updated_at >= ?", now.Add(-ParkNagWindow)).
		Order("seq ASC, id ASC").Limit(200).Find(&rows).Error; err != nil {
		return nil, 0
	}
	for _, r := range rows {
		if ParkExplained(r) {
			continue
		}
		total++
		if len(tasks) < limit {
			tasks = append(tasks, asyncmode.GateTask{ID: r.ID, Seq: r.Seq, State: r.State, Title: r.Title})
		}
	}
	return tasks, total
}

// UserReviewWaiting 返回 wf 名下评审中的任务（按编号升序，最多 limit 个）、评审任务总数，
// 以及全部评审任务里最久没人动过的闲置时长（距最近一次更新，#325）。
// 它回答「有哪些事在等用户、等了多久」：回执 tasks: 行与 task_board overview 共用，防止评审任务悄悄没人理。
// 查询出错时返回空（提醒是软的，查不出来就不提醒）。
func (s *Store) UserReviewWaiting(ctx context.Context, workflowID string, now time.Time, limit int) (items []asyncmode.ReviewTask, total int, longest time.Duration) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return nil, 0, 0
	}
	var rows []model.WorkItem
	if err := s.db.WithContext(ctx).Model(&model.WorkItem{}).
		Select("id", "seq", "title", "updated_at").
		Where(userReviewWhere, sql.Named("wf", wf)).
		Order("seq ASC, id ASC").Limit(200).Find(&rows).Error; err != nil {
		return nil, 0, 0
	}
	for _, r := range rows {
		idle := now.Sub(r.UpdatedAt)
		if idle < 0 {
			idle = 0
		}
		total++
		if idle > longest {
			longest = idle
		}
		if len(items) < limit {
			items = append(items, asyncmode.ReviewTask{ID: r.ID, Seq: r.Seq, Title: r.Title, Idle: idle})
		}
	}
	return items, total, longest
}

// ---- 反向提醒：确认卡已答复、任务还在评审 / 暂缓（#232 D2；#325 起覆盖评审）----
//
// 「先发确认卡再置评审」的另一半是「答复来了要接着做」。答复会经 hook 与收件箱送达，但上下文被压缩、
// 收件箱读过确认过却没接着做的情况仍会发生，所以服务端再兜一层：最近被答复的确认卡，如果挂着它的任务
// 还停在「评审」或「暂缓」、而且答复之后没人动过这个任务（更新时间不晚于作答时间），就点名一次。只是提醒，不拦截；
// 任务一被更新（置进行中，或在进展里写明为什么仍要评审 / 暂缓）就自动消失。

// AnsweredNagWindow 是反向提醒的回看范围：只看最近这段时间内被答复的确认卡，更早的答复还没人处理，多半是有意搁置。
const AnsweredNagWindow = 7 * 24 * time.Hour

// answeredRefRe 取任务进展 / 引用里的确认卡编号 Q<N>（词边界：不把 FAQ12 之类当成卡号）。
var answeredRefRe = regexp.MustCompile(`\bQ(\d+)\b`)

// ParkedAfterAnswer 返回 wf 名下「所挂确认卡已被答复、答复后没人动过、却还在评审 / 暂缓」的任务（按任务编号升序，最多 limit 个），
// total 是总数。任务与确认卡的关联有两种：确认卡的 task_seq 指向该任务（计划卡），或任务的进展 / 引用里写了卡号 Q<N>。
// 一个任务挂着多张已答复的卡时，取最近答复的那一张。查询出错时返回空（提醒是软的，查不出来就不提醒）。
func (s *Store) ParkedAfterAnswer(ctx context.Context, workflowID string, now time.Time, limit int) (items []asyncmode.AnsweredTask, total int) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return nil, 0
	}
	var cards []model.ConfirmItem
	if err := s.db.WithContext(ctx).Select("seq", "task_seq", "answered_at").
		Where("workflow_id = ? AND status = ? AND answered_at IS NOT NULL AND answered_at >= ?",
			wf, model.ConfirmStatusAnswered, now.Add(-AnsweredNagWindow)).
		Order("seq ASC").Limit(200).Find(&cards).Error; err != nil || len(cards) == 0 {
		return nil, 0
	}
	cardBySeq := make(map[int]model.ConfirmItem, len(cards))
	cardsByTask := make(map[int][]model.ConfirmItem)
	for _, c := range cards {
		cardBySeq[c.Seq] = c
		if c.TaskSeq > 0 {
			cardsByTask[c.TaskSeq] = append(cardsByTask[c.TaskSeq], c)
		}
	}
	var rows []model.WorkItem
	if err := s.db.WithContext(ctx).Model(&model.WorkItem{}).
		Where(parkedWhere, sql.Named("wf", wf)).
		Order("seq ASC, id ASC").Limit(200).Find(&rows).Error; err != nil {
		return nil, 0
	}
	for _, r := range rows {
		var best *model.ConfirmItem
		consider := func(c model.ConfirmItem) {
			if c.AnsweredAt == nil || r.UpdatedAt.After(*c.AnsweredAt) {
				return // 答复之后任务已经被动过：当作已处理
			}
			if best == nil || c.AnsweredAt.After(*best.AnsweredAt) {
				cc := c
				best = &cc
			}
		}
		for _, c := range cardsByTask[r.Seq] {
			consider(c)
		}
		text := r.Progress + "\n" + strings.Join(r.Refs, "\n")
		for _, m := range answeredRefRe.FindAllStringSubmatch(text, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil {
				if c, ok := cardBySeq[n]; ok {
					consider(c)
				}
			}
		}
		if best == nil {
			continue
		}
		total++
		if len(items) < limit {
			items = append(items, asyncmode.AnsweredTask{Seq: r.Seq, Title: r.Title, Ref: fmt.Sprintf("Q%d", best.Seq)})
		}
	}
	return items, total
}
