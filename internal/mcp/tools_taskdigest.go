package mcp

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// task_board 的只读动作 digest（#330 R1，据 idcm-core 问卷的 S5）：把任务板按模块输出成一份确定性的 Markdown 摘要，
// 可直接当 STATE / OPEN 文档的生成来源，或「按小时汇报」的底稿——此前这类摘要只能靠智能体手写，四处各写一遍就会不一致。
//
// 「确定」的含义：同一份任务数据，无论什么时候生成、谁来生成，结果逐字一致——所以摘要里没有「生成时间」「已闲置多久」这类
// 随时间变化的内容，只有任务自己的最后更新时间（绝对时间，Hub 本地时区）；排序是 模块顺序 → 状态（评审 > 进行中 > 验证中 > 待办，
// 已关闭靠后）→ 任务编号。随时间变化的提示（久未更新、父任务久没动）留给 overview 与追踪行。
// 摘要里的提示都由任务数据派生：父任务的子任务已全部结束 / 只剩一个没开工（待收口），进展或引用里写了 Q<N> 且那张卡还在等用户（等 Q<N>）。

const (
	taskDigestDefaultLimit = 200
	taskDigestMaxLimit     = 500
	taskDigestTextMax      = 200
)

// digestStateLabel 是摘要里的状态中文名。
var digestStateLabel = map[string]string{
	model.WorkStateTodo:       "待办",
	model.WorkStateUserReview: "评审",
	model.WorkStateDoing:      "进行中",
	model.WorkStateReview:     "验证中",
	model.WorkStateDone:       "完成",
	model.WorkStateShelved:    "暂缓",
	model.WorkStateAbandoned:  "废弃",
}

// digestQRef 匹配进展 / 引用里的确认卡编号（Q229）。
var digestQRef = regexp.MustCompile(`\bQ\d{1,6}\b`)

// digestOneLine 把可能带换行的文字压成一行（进展、结论里常有换行，会把 Markdown 的列表拆乱）。
func digestOneLine(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\u3000", " ")), " ")
}

// digestWaitingRefs 返回任务进展与引用里写到的、且仍在等用户答复的确认卡编号（按出现次序、去重）。
func digestWaitingRefs(it *model.WorkItem, pending map[string]bool) []string {
	if len(pending) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	scan := func(text string) {
		for _, ref := range digestQRef.FindAllString(text, -1) {
			if pending[ref] && !seen[ref] {
				seen[ref] = true
				out = append(out, ref)
			}
		}
	}
	scan(it.Progress)
	for _, r := range it.Refs {
		scan(r)
	}
	return out
}

// digestBlockers 把前置清单写成「#12（未满足） Q23（已满足）」；已结束的任务没有派生状态，只列编号。
func digestBlockers(it *model.WorkItem) string {
	if it.IsClosed() {
		return strings.Join(it.BlockedBy, " ")
	}
	unmet := make(map[string]bool, len(it.BlockedOn))
	for _, b := range it.BlockedOn {
		unmet[b] = true
	}
	parts := make([]string, 0, len(it.BlockedBy))
	for _, b := range it.BlockedBy {
		if unmet[b] {
			parts = append(parts, b+"（未满足）")
		} else {
			parts = append(parts, b+"（已满足）")
		}
	}
	return strings.Join(parts, " ")
}

// digestTaskLines 把一个任务写成摘要里的一条列表项（有进展 / 结论时再跟一行缩进的说明）。
func digestTaskLines(it *model.WorkItem, viewer string, pending map[string]bool, orphans map[int]asyncmode.OrphanParent) []string {
	label := digestStateLabel[it.State]
	if label == "" {
		label = it.State
	}
	var meta []string
	if it.Stage != "" {
		meta = append(meta, "阶段 "+it.Stage)
	}
	if it.ProgressPct > 0 {
		meta = append(meta, fmt.Sprintf("%d%%", it.ProgressPct))
	}
	meta = append(meta, "更新 "+it.UpdatedAt.Local().Format("2006-01-02 15:04"))
	if it.ParentID != nil && it.ParentSeq > 0 {
		meta = append(meta, fmt.Sprintf("父 #%d", it.ParentSeq))
	}
	if it.ChildTotal > 0 || it.ChildAbandoned > 0 {
		kids := fmt.Sprintf("子任务 %d/%d", it.ChildDone, it.ChildTotal)
		if it.ChildAbandoned > 0 { // 废弃的子任务不进分母（#424）
			kids += fmt.Sprintf("（另有 %d 个已废弃）", it.ChildAbandoned)
		}
		meta = append(meta, kids)
	}
	if o, ok := orphans[it.Seq]; ok {
		switch o.Kind {
		case asyncmode.OrphanAllDone:
			switch {
			case o.Total == 0:
				meta = append(meta, "⚠ 子任务已全部废弃，父任务待收口")
			case o.Done == o.Total:
				meta = append(meta, "⚠ 子任务已全部完成，可以完成父任务")
			default:
				meta = append(meta, "⚠ 子任务已全部结束，父任务待收口")
			}
		case asyncmode.OrphanLastOne:
			meta = append(meta, fmt.Sprintf("⚠ 只剩子任务 #%d 没完成", o.OpenSeq))
		}
	}
	// 计划字段（#330 R2）：只写绝对时间与前置的满足情况，它们不随时钟变化，同一份数据多次生成结果一致；
	// 逾期 / 临近 / 到点这类随时间变化的判断看 overview 与回执里的 track: 行。
	if it.DueAt != nil {
		meta = append(meta, "截止 "+it.DueAt.Local().Format("2006-01-02 15:04"))
	}
	if it.NotBefore != nil {
		meta = append(meta, "不早于 "+it.NotBefore.Local().Format("2006-01-02 15:04"))
	}
	if len(it.BlockedBy) > 0 {
		meta = append(meta, "前置 "+digestBlockers(it))
	}
	if len(it.BlockedAbandoned) > 0 { // 前置已废弃：永远等不到，要改前置或一并废弃（#424）
		meta = append(meta, "⚠ 前置 "+strings.Join(it.BlockedAbandoned, " ")+" 已废弃")
	}
	if r := trimTo(digestOneLine(it.ResumeWhen), taskDigestTextMax); r != "" {
		meta = append(meta, "恢复条件 "+r)
	}
	if qs := digestWaitingRefs(it, pending); len(qs) > 0 {
		meta = append(meta, "等 "+strings.Join(qs, " "))
	}
	// 共享板：别的工作流创建的任务标出归属；已指派的标出承接者与接取状态。
	if viewer != "" && it.WorkflowID != "" && it.WorkflowID != viewer {
		meta = append(meta, "归属 "+it.WorkflowID)
	}
	if it.AssigneeWorkflowID != "" {
		meta = append(meta, fmt.Sprintf("指派给 %s（%s）", it.AssigneeWorkflowID, it.ClaimState))
	}
	lines := []string{fmt.Sprintf("- #%d [%s] %s — %s", it.Seq, label, digestOneLine(it.Title), strings.Join(meta, " · "))}
	if p := trimTo(digestOneLine(it.Progress), taskDigestTextMax); p != "" {
		lines = append(lines, "  进展："+p)
	}
	if it.IsClosed() {
		if c := trimTo(digestOneLine(it.Conclusion), taskDigestTextMax); c != "" {
			lines = append(lines, "  结论："+c)
		}
	}
	return lines
}

// taskBoardDigest 生成摘要。参数：module（路径，含其下功能；「未归类」= 没有模块）、states（默认未结束的四个状态）、
// include_closed（同时列出已完成与暂缓；给了 states 时忽略）、limit（默认 200，最多 500）。返回 Markdown 文本。
func (s *Server) taskBoardDigest(ctx context.Context, args taskBoardArgs) (any, error) {
	wf := args.WorkflowID
	states := args.States
	if len(states) == 0 {
		if args.IncludeClosed {
			states = model.WorkStates
		} else {
			states = openWorkStates
		}
	}
	f := store.WorkItemFilter{WorkflowID: wf, States: states, Limit: taskDigestMaxLimit}
	scope := ""
	if label := strings.TrimSpace(args.Module); label != "" {
		switch strings.ToLower(label) {
		case taskBoardUnassignedIn, "unassigned", "(unassigned)", "none":
			f.Unassigned = true
			scope = taskBoardUnassignedIn
		default:
			m, err := s.store.ResolveWorkModule(ctx, wf, label)
			if err != nil {
				return nil, workToolError("task_board digest", err)
			}
			f.ModuleID = m.ID
			scope = m.Path
		}
	}
	items, err := s.store.ListWorkItems(ctx, f)
	if err != nil {
		return nil, workToolError("task_board digest", err)
	}
	// 排序：模块在规划树里的顺序 → 状态（评审最前、已关闭靠后）→ 任务编号；全是任务自己的数据，所以稳定、可复现。
	order := map[uint]int{}
	if list, lerr := s.store.ListWorkModules(ctx, wf); lerr == nil {
		for i, m := range list.Modules {
			order[m.ID] = i
		}
	}
	pos := func(it *model.WorkItem) int {
		if it.ModuleID == nil {
			return math.MaxInt32 // 未归类排最后
		}
		if p, ok := order[*it.ModuleID]; ok {
			return p
		}
		return math.MaxInt32
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := &items[i], &items[j]
		if pa, pb := pos(a), pos(b); pa != pb {
			return pa < pb
		}
		if ra, rb := workListRank[a.State], workListRank[b.State]; ra != rb {
			return ra < rb
		}
		return a.Seq < b.Seq
	})

	limit := int(args.Limit)
	if limit <= 0 {
		limit = taskDigestDefaultLimit
	}
	if limit > taskDigestMaxLimit {
		limit = taskDigestMaxLimit
	}
	total := len(items)
	var latest time.Time
	for i := range items {
		if items[i].UpdatedAt.After(latest) {
			latest = items[i].UpdatedAt
		}
	}
	if len(items) > limit {
		items = items[:limit]
	}

	// 提示的数据：待收口的父任务（只取与时间无关的两种）、还在等用户的确认卡。
	now := time.Now()
	orphans := map[int]asyncmode.OrphanParent{}
	if found, _ := s.store.OrphanParents(ctx, wf, now, 0, taskDigestMaxLimit); len(found) > 0 {
		for _, o := range found {
			orphans[o.Seq] = o
		}
	}
	pending := map[string]bool{}
	if asks, _, _ := s.store.PendingAsks(ctx, wf, now, taskDigestMaxLimit); len(asks) > 0 {
		for _, a := range asks {
			pending[a.Ref] = true
		}
	}
	counts, _ := s.store.CountBoardWorkItemsByState(ctx, wf) // 全板口径，与 overview / list 一致

	var b strings.Builder
	fmt.Fprintf(&b, "# 任务摘要 · %s\n\n", wf)
	if total > 0 {
		fmt.Fprintf(&b, "数据截至 %s（所列任务的最后更新时间，Hub 本地时区）。同一份数据多次生成结果一致，所以不含生成时间与闲置时长；久未更新的提示看 overview 与回执里的 track: 行。\n\n", latest.Local().Format("2006-01-02 15:04"))
	}
	open := counts[model.WorkStateTodo] + counts[model.WorkStateUserReview] + counts[model.WorkStateDoing] + counts[model.WorkStateReview]
	fmt.Fprintf(&b, "全板：未结束 %d（评审 %d · 进行中 %d · 验证中 %d · 待办 %d）· 暂缓 %d · 已完成 %d\n",
		open, counts[model.WorkStateUserReview], counts[model.WorkStateDoing], counts[model.WorkStateReview], counts[model.WorkStateTodo],
		counts[model.WorkStateShelved], counts[model.WorkStateDone])
	if n := counts[model.WorkStateAbandoned]; n > 0 { // 没有废弃任务时这一行与以前逐字一致
		fmt.Fprintf(&b, "已废弃 %d（不计入完成度）\n", n)
	}
	var filters []string
	if scope != "" {
		filters = append(filters, "模块 "+scope)
	}
	if len(args.States) > 0 || args.IncludeClosed {
		names := make([]string, 0, len(states))
		for _, st := range states {
			if l := digestStateLabel[st]; l != "" {
				names = append(names, l)
			} else {
				names = append(names, st)
			}
		}
		filters = append(filters, "状态 "+strings.Join(names, " / "))
	}
	if len(filters) > 0 {
		fmt.Fprintf(&b, "本摘要范围：%s\n", strings.Join(filters, "；"))
	}
	if total == 0 {
		b.WriteString("\n（没有符合条件的任务）\n")
		return b.String(), nil
	}

	// 按模块分组输出：items 已按模块顺序排好，同一模块的任务连在一起。
	var (
		group     string
		groupOpen bool
		count     = map[string]int{}
	)
	for i := range items {
		count[digestGroupName(&items[i])]++
	}
	for i := range items {
		it := &items[i]
		name := digestGroupName(it)
		if !groupOpen || name != group {
			fmt.Fprintf(&b, "\n## %s（%d 个）\n\n", name, count[name])
			group, groupOpen = name, true
		}
		for _, line := range digestTaskLines(it, wf, pending, orphans) {
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
	if total > len(items) {
		fmt.Fprintf(&b, "\n> 只列出前 %d 个，共 %d 个；用 module / states 缩小范围，或调大 limit（最多 %d）。\n", len(items), total, taskDigestMaxLimit)
	}
	return b.String(), nil
}

// digestGroupName 是任务在摘要里所属的小节名：模块路径，没有模块的归「未归类」。
func digestGroupName(it *model.WorkItem) string {
	if strings.TrimSpace(it.ModulePath) == "" {
		return taskBoardUnassignedIn
	}
	return strings.ReplaceAll(it.ModulePath, "/", " / ")
}
