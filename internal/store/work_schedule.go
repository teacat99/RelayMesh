package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"gorm.io/gorm"
)

// 任务计划字段（#330 R2）：截止时间 / 不早于 / 前置 的解析、校验，以及读出来时派生状态（逾期、临近、等待、被阻塞、可开工）的批量计算。
// 三个字段都是可空的，空 = 与以前完全一样；它们是计划信息而不是进展，单独改它们不动 updated_at、不写时间线（见 model.WorkItem.DueAt）。

// workTimeLayouts 是计划时间接受的写法，按顺序试。带时区的 RFC3339 最准确，智能体应优先用它；
// 不带时区的写法（给人在网页 / 命令里写的）按 Hub 所在时区理解。
var workTimeLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02T15:04",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02",
}

// workBlockerScanMax 是环检测最多沿着依赖链走过的任务数：再长就说明这条链本身不正常，宁可拒绝也不无限查库。
const workBlockerScanMax = 500

// ParseWorkTime 解析一个计划时间：空串 = nil（不设 / 清除）。只写日期时，截止（endOfDay）取当天 23:59:59，不早于取当天 00:00:00。
// 结果统一成 UTC、精确到秒；年份必须在 2000–2100 之间，挡住 0001 年与手滑写出的 20260 年。
func ParseWorkTime(field, raw string, endOfDay bool) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var (
		t        time.Time
		ok       bool
		dateOnly bool
	)
	for i, layout := range workTimeLayouts {
		var err error
		if i == 0 {
			t, err = time.Parse(layout, raw)
		} else {
			t, err = time.ParseInLocation(layout, raw, time.Local)
		}
		if err == nil {
			ok, dateOnly = true, layout == "2006-01-02"
			break
		}
	}
	if !ok {
		return nil, NewInvalidInputError(fmt.Sprintf("%s「%s」写法不对：用 2026-11-12 18:00（按 Hub 所在时区）、只写日期 2026-11-12，或带时区的 2026-11-12T18:00:00+08:00；留空表示清除", field, truncateRunes(raw, 30)))
	}
	if dateOnly && endOfDay {
		y, m, d := t.Date()
		t = time.Date(y, m, d, 23, 59, 59, 0, time.Local)
	}
	// 年份按写出来的样子判（换成 UTC 之前），否则时区会把 2101-01-01 00:00 换成 2100 年而放行。
	if y := t.Year(); y < 2000 || y > 2100 {
		return nil, NewInvalidInputError(fmt.Sprintf("%s超出合理范围（只接受 2000–2100 年），收到 %s", field, truncateRunes(raw, 30)))
	}
	t = t.Truncate(time.Second).UTC()
	return &t, nil
}

// NormalizeWorkBlockers 把前置清单规整成规范写法（任务「#12」、确认项「Q23」），去重并保持顺序，校验写法与数量。
// 只看写法，不查库；引用的对象是否存在、会不会形成环由 checkWorkBlockers 在事务里查。
func NormalizeWorkBlockers(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, raw := range in {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		ref, ok := model.ParseWorkBlockerRef(raw)
		if !ok {
			return nil, NewInvalidInputError(fmt.Sprintf("前置「%s」写法不对：任务写 #12（或 12），确认项写 Q23", truncateRunes(raw, 20)))
		}
		key := ref.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	if len(out) > model.WorkBlockedByMax {
		return nil, NewInvalidInputError(fmt.Sprintf("一个任务最多 %d 个前置；前置这么多通常说明任务该拆开", model.WorkBlockedByMax))
	}
	return out, nil
}

// sameTimePtr 判断两个可空时间是不是同一时刻（都为空也算相同）。
func sameTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// validateWorkWindow 校验「不早于」不晚于截止时间：到点才能开工、却要在开工之前就截止，是写错了。
func validateWorkWindow(notBefore, dueAt *time.Time) error {
	if notBefore != nil && dueAt != nil && notBefore.After(*dueAt) {
		return NewInvalidInputError("「不早于」不能晚于截止时间：到了「不早于」才能开工，截止却在那之前")
	}
	return nil
}

// workScheduleChanged 判断两份任务的计划字段是否不同（任务级权限据此把它算作「改了任务本身的设定」，见 workFieldsDiff）。
func workScheduleChanged(before, after *model.WorkItem) bool {
	return !sameTimePtr(before.DueAt, after.DueAt) ||
		!sameTimePtr(before.NotBefore, after.NotBefore) ||
		!sameStrings(before.BlockedBy, after.BlockedBy)
}

// applyWorkSchedulePatch 把补丁里的计划字段落到 item 上（只改内存，不写库），返回是否有变化。
// 前置只对「本次新加的」查存在与环：之前已经悬空的引用（对象被删了）不能卡住后续对别的字段的修改。
func applyWorkSchedulePatch(tx *gorm.DB, item *model.WorkItem, patch WorkItemPatch, boardOf func() (string, error)) (bool, error) {
	changed, windowTouched := false, false
	if patch.DueAt != nil {
		due, err := ParseWorkTime("截止时间", *patch.DueAt, true)
		if err != nil {
			return false, err
		}
		if !sameTimePtr(due, item.DueAt) {
			item.DueAt, changed = due, true
		}
		windowTouched = true
	}
	if patch.NotBefore != nil {
		nb, err := ParseWorkTime("「不早于」时间", *patch.NotBefore, false)
		if err != nil {
			return false, err
		}
		if !sameTimePtr(nb, item.NotBefore) {
			item.NotBefore, changed = nb, true
		}
		windowTouched = true
	}
	if windowTouched {
		if err := validateWorkWindow(item.NotBefore, item.DueAt); err != nil {
			return false, err
		}
	}
	if patch.BlockedBy != nil {
		refs, err := NormalizeWorkBlockers(*patch.BlockedBy)
		if err != nil {
			return false, err
		}
		if !sameStrings(refs, item.BlockedBy) {
			if added := addedStrings(refs, item.BlockedBy); len(added) > 0 {
				bk, err := boardOf()
				if err != nil {
					return false, err
				}
				if err := checkWorkBlockers(tx, bk, item.WorkflowID, item.Seq, added); err != nil {
					return false, err
				}
			}
			item.BlockedBy, changed = model.StringArray(refs), true
		}
	}
	return changed, nil
}

// addedStrings 返回 next 里有、prev 里没有的元素（保持 next 的顺序）。
func addedStrings(next, prev []string) []string {
	had := make(map[string]bool, len(prev))
	for _, p := range prev {
		had[p] = true
	}
	var out []string
	for _, n := range next {
		if !had[n] {
			out = append(out, n)
		}
	}
	return out
}

// checkWorkBlockers 校验新加的前置（规范写法）：引用的任务在同一张板上、确认项属于创建这条任务的工作流，
// 两者都必须存在；任务不能等自己；也不能让依赖连成环（环里的任务永远等不到彼此）。
// selfSeq 是被改任务的板内序号，新建任务时为 0（它还没有序号，也不可能已被别人引用）。
func checkWorkBlockers(tx *gorm.DB, boardKey, workflowID string, selfSeq int, added []string) error {
	var taskSeqs, askSeqs []int
	for _, raw := range added {
		ref, ok := model.ParseWorkBlockerRef(raw)
		if !ok {
			return NewInvalidInputError(fmt.Sprintf("前置「%s」写法不对：任务写 #12，确认项写 Q23", truncateRunes(raw, 20)))
		}
		switch {
		case ref.Ask:
			askSeqs = append(askSeqs, ref.N)
		case selfSeq > 0 && ref.N == selfSeq:
			return NewInvalidInputError("任务不能等自己")
		default:
			taskSeqs = append(taskSeqs, ref.N)
		}
	}
	if len(taskSeqs) > 0 {
		var found []int
		if err := tx.Model(&model.WorkItem{}).Where("board_key = ? AND seq IN ?", boardKey, taskSeqs).Pluck("seq", &found).Error; err != nil {
			return err
		}
		if missing := missingSeqs(taskSeqs, found, "#"); len(missing) > 0 {
			return NewInvalidInputError(fmt.Sprintf("前置任务 %s 不存在（序号以这张任务板为准，用 task_list 核对）", strings.Join(missing, "、")))
		}
	}
	if len(askSeqs) > 0 {
		var found []int
		if err := tx.Model(&model.ConfirmItem{}).Where("workflow_id = ? AND seq IN ?", workflowID, askSeqs).Pluck("seq", &found).Error; err != nil {
			return err
		}
		if missing := missingSeqs(askSeqs, found, "Q"); len(missing) > 0 {
			return NewInvalidInputError(fmt.Sprintf("前置确认项 %s 不存在：只能引用创建这条任务的工作流（%s）自己发出的确认项", strings.Join(missing, "、"), workflowID))
		}
	}
	if selfSeq > 0 && len(taskSeqs) > 0 {
		return checkWorkBlockerCycle(tx, boardKey, selfSeq, taskSeqs)
	}
	return nil
}

// missingSeqs 返回 want 里不在 have 里的序号（加上前缀、去重、从小到大）。
func missingSeqs(want, have []int, prefix string) []string {
	got := make(map[int]bool, len(have))
	for _, h := range have {
		got[h] = true
	}
	seen := map[int]bool{}
	var miss []int
	for _, w := range want {
		if !got[w] && !seen[w] {
			seen[w] = true
			miss = append(miss, w)
		}
	}
	sort.Ints(miss)
	out := make([]string, len(miss))
	for i, m := range miss {
		out[i] = fmt.Sprintf("%s%d", prefix, m)
	}
	return out
}

// checkWorkBlockerCycle 判断「给任务 selfSeq 新加前置 roots」会不会让依赖连成环：
// 只要从某个新前置出发、沿着任务之间的前置关系能走回 selfSeq，就是环。按层广度优先，每层一次查询。
func checkWorkBlockerCycle(tx *gorm.DB, boardKey string, selfSeq int, roots []int) error {
	parent := map[int]int{} // 走到这个任务是从哪个任务来的（根的来源是 selfSeq），用来还原链条
	frontier := make([]int, 0, len(roots))
	for _, r := range roots {
		if _, dup := parent[r]; !dup {
			parent[r] = selfSeq
			frontier = append(frontier, r)
		}
	}
	for len(frontier) > 0 {
		if len(parent) > workBlockerScanMax {
			return NewInvalidInputError(fmt.Sprintf("依赖链太长（走过 %d 个任务仍没走完），无法确认没有环；请先把链上的前置理一理", len(parent)))
		}
		var rows []model.WorkItem
		if err := tx.Select("seq", "blocked_by").Where("board_key = ? AND seq IN ?", boardKey, frontier).Find(&rows).Error; err != nil {
			return err
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Seq < rows[j].Seq }) // 让报错里的链条稳定
		var next []int
		for _, r := range rows {
			for _, raw := range r.BlockedBy {
				ref, ok := model.ParseWorkBlockerRef(raw)
				if !ok || ref.Ask {
					continue
				}
				if ref.N == selfSeq {
					return NewInvalidInputError("会形成循环等待：" + workBlockerChain(parent, selfSeq, r.Seq))
				}
				if _, seen := parent[ref.N]; !seen {
					parent[ref.N] = r.Seq
					next = append(next, ref.N)
				}
			}
		}
		frontier = next
	}
	return nil
}

// workBlockerChain 还原环的文字：「#12 → #20 → #31 → #12」，从被改任务出发、经过 last、回到被改任务。
func workBlockerChain(parent map[int]int, selfSeq, last int) string {
	chain := []int{last}
	for cur := last; ; {
		p := parent[cur]
		if p == selfSeq || p == 0 {
			break
		}
		chain = append(chain, p)
		cur = p
	}
	parts := []string{fmt.Sprintf("#%d", selfSeq)}
	for i := len(chain) - 1; i >= 0; i-- {
		parts = append(parts, fmt.Sprintf("#%d", chain[i]))
	}
	parts = append(parts, fmt.Sprintf("#%d", selfSeq))
	return strings.Join(parts, " → ")
}

// fillWorkSchedules 给一批任务补计划字段的派生状态（逾期 / 临近 / 等待 / 被阻塞 / 可开工），以当前时刻为准。
func (s *Store) fillWorkSchedules(ctx context.Context, items []*model.WorkItem) error {
	return s.fillWorkSchedulesAt(ctx, items, time.Now())
}

// fillWorkSchedulesAt 同 fillWorkSchedules，但时刻由调用方给（追踪块要和同一次回执里的其他行用同一个 now；测试也靠它固定时间）。
// 只有设置了前置、且任务还没关闭的才需要查库：整批按「板」和「工作流」合并成每类一次查询，不逐条查。
func (s *Store) fillWorkSchedulesAt(ctx context.Context, items []*model.WorkItem, now time.Time) error {
	ev, err := s.loadBlockerEval(ctx, items, func(it *model.WorkItem) bool { return it.HasSchedule() && !it.IsClosed() })
	if err != nil {
		return err
	}
	for _, it := range items {
		if !it.HasSchedule() {
			continue
		}
		var unmet, abandoned []string
		if !it.IsClosed() {
			if unmet, abandoned, err = ev.unmet(it); err != nil {
				return err
			}
		}
		it.ApplySchedule(now, unmet)
		it.BlockedAbandoned = abandoned
	}
	return nil
}

// blockerEval 是一批任务的前置当前状态（loadBlockerEval 按需整批查好），用来回答「这个任务的前置还有哪些没满足」。
type blockerEval struct {
	itemBoard func(*model.WorkItem) (string, error)
	taskState map[string]map[int]string // 板 → 序号 → 状态
	askStatus map[string]map[int]string // 工作流 → 序号 → 确认项状态
}

// loadBlockerEval 查出 items 里 need 为真的任务所引用的前置（任务 #N 与确认项 Q<N>）的当前状态：整批按「板」和「工作流」合并，每类一次查询。
// 暂缓任务的「可恢复」判定（ShelvedWatch）与计划字段的派生状态共用它，所以前置满足与否只有一份口径。
func (s *Store) loadBlockerEval(ctx context.Context, items []*model.WorkItem, need func(*model.WorkItem) bool) (*blockerEval, error) {
	db := s.db.WithContext(ctx)
	taskNeed := map[string]map[int]bool{} // 板 → 需要查的任务序号
	askNeed := map[string]map[int]bool{}  // 工作流 → 需要查的确认项序号
	boardOf := map[string]string{}        // 工作流 → 板（旧行没有 board_key 时才用）
	itemBoard := func(it *model.WorkItem) (string, error) {
		if it.BoardKey != "" {
			return it.BoardKey, nil
		}
		if k, ok := boardOf[it.WorkflowID]; ok {
			return k, nil
		}
		k, err := boardKeyOn(ctx, s.db, it.WorkflowID)
		if err != nil {
			return "", err
		}
		boardOf[it.WorkflowID] = k
		return k, nil
	}
	for _, it := range items {
		if !need(it) {
			continue
		}
		for _, raw := range it.BlockedBy {
			ref, ok := model.ParseWorkBlockerRef(raw)
			if !ok {
				continue
			}
			if ref.Ask {
				if askNeed[it.WorkflowID] == nil {
					askNeed[it.WorkflowID] = map[int]bool{}
				}
				askNeed[it.WorkflowID][ref.N] = true
				continue
			}
			bk, err := itemBoard(it)
			if err != nil {
				return nil, err
			}
			if taskNeed[bk] == nil {
				taskNeed[bk] = map[int]bool{}
			}
			taskNeed[bk][ref.N] = true
		}
	}
	ev := &blockerEval{itemBoard: itemBoard, taskState: map[string]map[int]string{}, askStatus: map[string]map[int]string{}}
	for bk, seqs := range taskNeed {
		var rows []model.WorkItem
		if err := db.Select("seq", "state").Where("board_key = ? AND seq IN ?", bk, intKeys(seqs)).Find(&rows).Error; err != nil {
			return nil, err
		}
		m := make(map[int]string, len(rows))
		for _, r := range rows {
			m[r.Seq] = r.State
		}
		ev.taskState[bk] = m
	}
	for wf, seqs := range askNeed {
		var rows []model.ConfirmItem
		if err := db.Select("seq", "status").Where("workflow_id = ? AND seq IN ?", wf, intKeys(seqs)).Find(&rows).Error; err != nil {
			return nil, err
		}
		m := make(map[int]string, len(rows))
		for _, r := range rows {
			m[r.Seq] = r.Status
		}
		ev.askStatus[wf] = m
	}
	return ev, nil
}

// unmet 返回 it 还没满足的前置（保持 BlockedBy 的顺序），以及其中「已被废弃」的任务前置（后者一定也在前者里）。
//   - 确认项还待答才算没满足；已答复 / 撤回 / 过期 / 被忽略都算有结果了；查不到（被删）不拦着；
//   - 任务要「已完成」才算满足：已搁置不算（它停了，等它的任务也得停着）；已废弃同样不算——它永远不会完成，
//     所以等它的任务不会被悄悄放行，而是被点名「前置已废弃」，要改前置或一并废弃（#424）；查不到（被删）不拦着。
func (e *blockerEval) unmet(it *model.WorkItem) (unmet, abandoned []string, err error) {
	for _, raw := range it.BlockedBy {
		ref, ok := model.ParseWorkBlockerRef(raw)
		if !ok {
			continue
		}
		if ref.Ask {
			if st, found := e.askStatus[it.WorkflowID][ref.N]; found && st == model.ConfirmStatusPending {
				unmet = append(unmet, ref.String())
			}
			continue
		}
		bk, err := e.itemBoard(it)
		if err != nil {
			return nil, nil, err
		}
		if st, found := e.taskState[bk][ref.N]; found && st != model.WorkStateDone {
			unmet = append(unmet, ref.String())
			if st == model.WorkStateAbandoned {
				abandoned = append(abandoned, ref.String())
			}
		}
	}
	return unmet, abandoned, nil
}

func intKeys(m map[int]bool) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

// scheduleSetWhere 圈出「设了任何计划字段」的任务：有截止、有「不早于」，或前置清单非空（空清单存成 '[]'，老行是 NULL）。
const scheduleSetWhere = `(due_at IS NOT NULL OR not_before IS NOT NULL OR (blocked_by IS NOT NULL AND blocked_by NOT IN ('', '[]', 'null')))`

// ScheduleWatch 给追踪块用（#330 R2）：返回 wf 名下需要留意的计划状态。「名下」按收尾门口径（gateWhere：待办 / 进行中 / 验证中里挡着 wf 收尾的任务）；
//   - due：已逾期或 24 小时内到期的任务，逾期最久的在前、其次最快到期的在前（最多 limit 个），dueTotal 是总数；
//   - ready：「可开工」的任务（待办、设了「不早于」或前置，条件都已满足；编号升序，最多 limit 个），readyTotal 是总数。
//
// 「评审」的任务不在其中：球在用户手里，逾期不是智能体该自己催自己的事。
// 这是软提醒：查询出错时返回空，绝不能因此拖垮回执。
func (s *Store) ScheduleWatch(ctx context.Context, workflowID string, now time.Time, limit int) (due []asyncmode.DueTask, dueTotal int, ready []asyncmode.ReadyTask, readyTotal int) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" || limit <= 0 {
		return nil, 0, nil, 0
	}
	var rows []model.WorkItem
	if err := s.db.WithContext(ctx).Model(&model.WorkItem{}).
		Select("id", "workflow_id", "board_key", "seq", "state", "title", "due_at", "not_before", "blocked_by").
		Where(gateWhere, sql.Named("wf", wf)).
		Where(scheduleSetWhere).
		Order("seq ASC, id ASC").Limit(trackScanMax).Find(&rows).Error; err != nil || len(rows) == 0 {
		return nil, 0, nil, 0
	}
	ptrs := make([]*model.WorkItem, len(rows))
	for i := range rows {
		ptrs[i] = &rows[i]
	}
	if err := s.fillWorkSchedulesAt(ctx, ptrs, now); err != nil {
		return nil, 0, nil, 0
	}
	var dues []asyncmode.DueTask
	var readies []asyncmode.ReadyTask
	for _, r := range rows { // 已按编号升序
		if r.DueState != "" && r.DueAt != nil {
			dues = append(dues, asyncmode.DueTask{Seq: r.Seq, State: r.State, Title: r.Title, Left: r.DueAt.Sub(now)})
		}
		if r.Ready {
			readies = append(readies, asyncmode.ReadyTask{Seq: r.Seq, Title: r.Title})
		}
	}
	sort.SliceStable(dues, func(i, j int) bool { return dues[i].Left < dues[j].Left }) // 稳定排序：同一时刻按编号
	dueTotal, readyTotal = len(dues), len(readies)
	if len(dues) > limit {
		dues = dues[:limit]
	}
	if len(readies) > limit {
		readies = readies[:limit]
	}
	return dues, dueTotal, readies, readyTotal
}
