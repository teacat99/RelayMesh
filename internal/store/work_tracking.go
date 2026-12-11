package store

import (
	"context"
	"database/sql"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// ---- 追踪块的派生查询（#330 R1）----
//
// 三个只读查询，全部由现有表派生，不加列、不写库：
//   - StaleWorking：本会话名下「进行中 / 验证中」、很久没更新进展的任务（updated_at 就是最近一次进展；
//     只改描述 / 调整归属不动它，见 model.WorkItem.Description 的注释）；
//   - OrphanParents：「父任务还开着、子任务却早已做完 / 只剩一个没开工 / 久没人动」的孤儿父任务。
//     父任务的状态不会随子任务自动前进（只有完成度会汇总），所以这类遗留此前没有任何提醒；
//   - PendingAsks：还在等用户答复的确认卡（编号、标题、已等多久）。
//
// 它们和 UserReviewWaiting / ParkedAfterAnswer 一样是「软提醒」：查询出错时返回空，查不出来就不提醒，
// 绝不能因此拖垮回执。归属口径沿用收尾门（gateWhere）与评审（userReviewWhere）：没有指派归创建者，已指派归承接者。

// trackOwnerWhere 是「@wf 名下」的任务，不限状态。
const trackOwnerWhere = `((assignee_workflow_id = '' AND workflow_id = @wf) OR assignee_workflow_id = @wf)`

// trackScanMax 是单次查询最多取回的行数：追踪块只点名前几个，总数在这个量级以内已经足够说明问题。
const trackScanMax = 200

// StaleWorking 返回 wf 名下进行中 / 验证中、且已经 after 没有更新的任务（最久没动的在前，最多 limit 个）；
// total 是符合条件的总数。「名下」按收尾门口径（gateWhere）：挡着 wf 收尾的任务才算它自己的。
func (s *Store) StaleWorking(ctx context.Context, workflowID string, now time.Time, after time.Duration, limit int) (items []asyncmode.StaleTask, total int) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" || after <= 0 || limit <= 0 {
		return nil, 0
	}
	var rows []model.WorkItem
	if err := s.db.WithContext(ctx).Model(&model.WorkItem{}).
		Select("id", "seq", "state", "title", "progress", "updated_at").
		Where(gateWhere, sql.Named("wf", wf)).
		Where("state IN ? AND updated_at <= ?", []string{model.WorkStateDoing, model.WorkStateReview}, now.Add(-after)).
		Order("updated_at ASC, seq ASC").Limit(trackScanMax).Find(&rows).Error; err != nil {
		return nil, 0
	}
	for _, r := range rows {
		total++
		if len(items) < limit {
			idle := now.Sub(r.UpdatedAt)
			if idle < 0 {
				idle = 0
			}
			items = append(items, asyncmode.StaleTask{Seq: r.Seq, State: r.State, Title: r.Title, Progress: r.Progress, Idle: idle})
		}
	}
	return items, total
}

// orphanOpenStates 是「子任务还没结束」的状态：评审（球在用户手里）也算没结束。
var orphanOpenStates = map[string]bool{
	model.WorkStateTodo: true, model.WorkStateUserReview: true, model.WorkStateDoing: true, model.WorkStateReview: true,
}

// orphanRank 决定点名次序：最该收口的在前。
var orphanRank = map[string]int{asyncmode.OrphanAllDone: 0, asyncmode.OrphanLastOne: 1, asyncmode.OrphanIdle: 2}

// OrphanParents 返回 wf 名下「待收口」的父任务（全部结束的在前，其次只剩一个没开工的，再次久没动的；同类按编号升序，最多 limit 个），
// total 是总数。判定（子任务只有一层，所以父任务就是有子任务的任务）：
//   - 父任务必须是 wf 名下、待办 / 进行中 / 验证中。「评审」的父任务不算：球在用户手里，开着是有意的；已完成 / 已搁置的当然不算；
//   - 子任务全部结束（完成或搁置；已废弃的不计）而父任务还开着 → all_done（全部完成时提示「可以完成父任务」；子任务全被废弃时 Total 为 0）；
//   - 只剩一个子任务没结束，而且它还是待办（没人动手；进行中的正在做、评审的在等用户，都不催）→ last_one；
//   - 否则只要还有没结束的子任务，且它们与父任务都已 idleAfter 没有更新 → idle。
func (s *Store) OrphanParents(ctx context.Context, workflowID string, now time.Time, idleAfter time.Duration, limit int) (items []asyncmode.OrphanParent, total int) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" || limit <= 0 {
		return nil, 0
	}
	var parents []model.WorkItem
	if err := s.db.WithContext(ctx).Model(&model.WorkItem{}).
		Select("id", "seq", "title", "state", "updated_at").
		Where(trackOwnerWhere, sql.Named("wf", wf)).
		Where("state IN ?", []string{model.WorkStateTodo, model.WorkStateDoing, model.WorkStateReview}).
		Order("seq ASC, id ASC").Limit(trackScanMax).Find(&parents).Error; err != nil || len(parents) == 0 {
		return nil, 0
	}
	ids := make([]uint, 0, len(parents))
	for _, p := range parents {
		ids = append(ids, p.ID)
	}
	var kids []model.WorkItem
	if err := s.db.WithContext(ctx).Model(&model.WorkItem{}).
		Select("id", "parent_id", "seq", "state", "updated_at").
		Where("parent_id IN ?", ids).Find(&kids).Error; err != nil || len(kids) == 0 {
		return nil, 0
	}
	byParent := make(map[uint][]model.WorkItem, len(parents))
	for _, k := range kids {
		if k.ParentID != nil {
			byParent[*k.ParentID] = append(byParent[*k.ParentID], k)
		}
	}
	var found []asyncmode.OrphanParent
	for _, p := range parents {
		ch := byParent[p.ID]
		if len(ch) == 0 {
			continue
		}
		var open []model.WorkItem
		done, total := 0, 0
		for _, c := range ch {
			if c.State == model.WorkStateAbandoned { // 已废弃的子任务不计入（#424）：不进分母，也不算「没结束」
				continue
			}
			total++
			if c.State == model.WorkStateDone {
				done++
			}
			if orphanOpenStates[c.State] {
				open = append(open, c)
			}
		}
		o := asyncmode.OrphanParent{Seq: p.Seq, Title: p.Title, State: p.State, Total: total, Done: done}
		idleOf := func() time.Duration {
			last := p.UpdatedAt
			for _, c := range open {
				if c.UpdatedAt.After(last) {
					last = c.UpdatedAt
				}
			}
			if d := now.Sub(last); d > 0 {
				return d
			}
			return 0
		}
		switch {
		case len(open) == 0:
			o.Kind = asyncmode.OrphanAllDone
		case len(open) == 1 && open[0].State == model.WorkStateTodo:
			o.Kind, o.OpenSeq = asyncmode.OrphanLastOne, open[0].Seq
		case idleAfter > 0 && idleOf() >= idleAfter && !allWaitingForUser(open):
			o.Kind, o.Idle = asyncmode.OrphanIdle, idleOf()
		default:
			continue
		}
		found = append(found, o)
	}
	sort.SliceStable(found, func(i, j int) bool {
		if ri, rj := orphanRank[found[i].Kind], orphanRank[found[j].Kind]; ri != rj {
			return ri < rj
		}
		return found[i].Seq < found[j].Seq
	})
	total = len(found)
	if len(found) > limit {
		found = found[:limit]
	}
	return found, total
}

// ShelvedWatchResult 是暂缓任务里值得看一眼的三类（#424）；每类的 Total 是总数，列表最多 limit 个（编号升序）。
type ShelvedWatchResult struct {
	// Recoverable：设了前置 / 「不早于」，而且全部满足（前置任务已完成、确认项已有结果、到点了）——可以恢复了。
	Recoverable      []asyncmode.ShelvedTask
	RecoverableTotal int
	// ReviewDue：文字恢复条件没人替你盯，放久了要有人再看一眼——只有文字条件（没有前置 / 不早于）且超过 WorkShelvedReviewAfterDays 天没动；
	// 或者前置已经被废弃（永远等不到，必须有人处理）。Why 里是文字条件，或「前置 #N 已废弃」。
	ReviewDue      []asyncmode.ShelvedTask
	ReviewDueTotal int
	// NoCondition：没有任何恢复条件的暂缓任务（#424 之前就暂缓的旧任务，不追溯；新的暂缓必须写明怎么回来）。
	NoCondition      []asyncmode.ShelvedTask
	NoConditionTotal int
}

// Empty 表示三类都没有。
func (r ShelvedWatchResult) Empty() bool {
	return r.RecoverableTotal == 0 && r.ReviewDueTotal == 0 && r.NoConditionTotal == 0
}

// ShelvedWatch 盘点暂缓任务（#424）：哪些可以恢复了、哪些该复评、哪些没有恢复条件。boardWide 为真时看 workflowID 所在整张板
// （概览用：每次启动都该看一眼暂缓里有没有满足条件的），否则只看 workflowID 名下（追踪行用，口径同 trackOwnerWhere）。
// 前置满足与否与计划字段的派生状态共用一份口径（blockerEval）。软提醒：查询出错时返回空，绝不能因此拖垮回执。
func (s *Store) ShelvedWatch(ctx context.Context, workflowID string, boardWide bool, now time.Time, limit int) ShelvedWatchResult {
	wf := strings.TrimSpace(workflowID)
	if wf == "" || limit <= 0 {
		return ShelvedWatchResult{}
	}
	q := s.db.WithContext(ctx).Model(&model.WorkItem{}).
		Select("id", "workflow_id", "board_key", "seq", "title", "updated_at", "not_before", "blocked_by", "resume_when").
		Where("state = ?", model.WorkStateShelved)
	if boardWide {
		bk, err := boardKeyOn(ctx, s.db, wf)
		if err != nil {
			return ShelvedWatchResult{}
		}
		q = q.Where("board_key = ?", bk)
	} else {
		q = q.Where(trackOwnerWhere, sql.Named("wf", wf))
	}
	var rows []model.WorkItem
	if err := q.Order("seq ASC, id ASC").Limit(trackScanMax).Find(&rows).Error; err != nil || len(rows) == 0 {
		return ShelvedWatchResult{}
	}
	ptrs := make([]*model.WorkItem, len(rows))
	for i := range rows {
		ptrs[i] = &rows[i]
	}
	ev, err := s.loadBlockerEval(ctx, ptrs, func(it *model.WorkItem) bool { return len(it.BlockedBy) > 0 })
	if err != nil {
		return ShelvedWatchResult{}
	}
	reviewAfter := time.Duration(model.WorkShelvedReviewAfterDays) * 24 * time.Hour
	var out ShelvedWatchResult
	add := func(list *[]asyncmode.ShelvedTask, total *int, t asyncmode.ShelvedTask) {
		*total++
		if len(*list) < limit {
			*list = append(*list, t)
		}
	}
	for _, it := range ptrs {
		idle := now.Sub(it.UpdatedAt)
		if idle < 0 {
			idle = 0
		}
		task := asyncmode.ShelvedTask{Seq: it.Seq, Title: it.Title, Why: strings.TrimSpace(it.ResumeWhen), Idle: idle}
		structured := len(it.BlockedBy) > 0 || it.NotBefore != nil
		if !structured {
			switch {
			case task.Why == "":
				add(&out.NoCondition, &out.NoConditionTotal, task)
			case idle >= reviewAfter:
				add(&out.ReviewDue, &out.ReviewDueTotal, task)
			}
			continue
		}
		unmet, abandoned, err := ev.unmet(it)
		if err != nil {
			return ShelvedWatchResult{}
		}
		switch {
		case len(abandoned) > 0: // 前置被废弃了：永远等不到，不是「还在等」
			task.Why = "前置 " + strings.Join(abandoned, "、") + " 已废弃"
			add(&out.ReviewDue, &out.ReviewDueTotal, task)
		case len(unmet) == 0 && (it.NotBefore == nil || !now.Before(*it.NotBefore)):
			add(&out.Recoverable, &out.RecoverableTotal, task)
		}
	}
	return out
}

// allWaitingForUser 报告这些子任务是否全都停在「评审」：球在用户手里，不算「久没人动」。
func allWaitingForUser(open []model.WorkItem) bool {
	if len(open) == 0 {
		return false
	}
	for _, c := range open {
		if c.State != model.WorkStateUserReview {
			return false
		}
	}
	return true
}

// PendingAsks 返回 wf 名下还在等用户答复的确认卡（按编号升序，最多 limit 张）、总数，
// 以及全部待答卡里等得最久的时长（距创建）。路由给主会话、还在等它定夺的请示（Addressee 非空）不算：那不是在等用户。
func (s *Store) PendingAsks(ctx context.Context, workflowID string, now time.Time, limit int) (items []asyncmode.PendingAsk, total int, longest time.Duration) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" || limit <= 0 {
		return nil, 0, 0
	}
	var rows []model.ConfirmItem
	if err := s.db.WithContext(ctx).Select("seq", "title", "risk", "created_at").
		Where("workflow_id = ? AND status = ? AND (addressee IS NULL OR addressee = '')", wf, model.ConfirmStatusPending).
		Order("seq ASC").Limit(trackScanMax).Find(&rows).Error; err != nil {
		return nil, 0, 0
	}
	for _, r := range rows {
		age := now.Sub(r.CreatedAt)
		if age < 0 {
			age = 0
		}
		total++
		if age > longest {
			longest = age
		}
		if len(items) < limit {
			items = append(items, asyncmode.PendingAsk{Ref: "Q" + strconv.Itoa(r.Seq), Title: r.Title, Risk: r.Risk, Age: age})
		}
	}
	return items, total, longest
}
