package model

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"time"
)

// 任务队列视图（#378，决策 D-563 的一期第二项）的纯逻辑：不加列、不查库，只从任务现有的字段
// （状态、类型、截止 / 不早于 / 前置、模块规划顺序、更新时间）派生出「现在 / 等你 / 下一步 / 排队 / 受阻 / 稍后 / 暂缓 / 最近完成」
// 八个分段，以及待办里「下一个该做什么、为什么」。
//
// 排序规则只定义在这里一份：任务页的「队列」视图与异步回执里的 `next:` 行都取这份结果（界面不再自己排一遍，不会漂移）。
// 规则表与测试向量见 testdata/work_queue_vectors.json；改规则要同时改向量并在决策记录里写明理由。
//
// 先后只来自用户已经在用的信号：截止时间、类型、规划树里的顺序、编号——不新增「优先级」字段，也不做完成时间预测（没有数据支撑）。

// 队列分段（WorkQueueEntry.Seg）。
const (
	QueueSegNow      = "now"       // 现在：进行中 / 验证中
	QueueSegWaitUser = "wait_user" // 等你：评审，球在用户手里
	QueueSegNext     = "next"      // 下一步：可以开工的待办里排在最前的 QueueNextMax 个
	QueueSegQueued   = "queued"    // 排队：其余可以开工的待办（名次接着「下一步」往下排）
	QueueSegBlocked  = "blocked"   // 受阻：前置（任务 / 确认项）还没满足
	QueueSegLater    = "later"     // 稍后：设了「不早于」、还没到点
	QueueSegShelved  = "shelved"   // 暂缓：决定先不做
	QueueSegRecent   = "recent"    // 最近完成：QueueRecentWindow 之内完成的
)

// QueueSegs 按界面展示顺序列出全部分段。
var QueueSegs = []string{
	QueueSegNow, QueueSegWaitUser, QueueSegNext, QueueSegQueued,
	QueueSegBlocked, QueueSegLater, QueueSegShelved, QueueSegRecent,
}

const (
	// QueueNextMax 是「下一步」分段放几个：再多就不是「下一步」而是排队了。
	QueueNextMax = 5
	// QueueRecentWindow 是「最近完成」的时间窗。
	QueueRecentWindow = 24 * time.Hour
	// QueueStaleAfter：进行中 / 验证中的任务超过这么久没有更新，标「陈旧」（Stale）。
	QueueStaleAfter = 3 * time.Hour
)

// WorkQueueEntry 是队列视图里一条任务的位置与理由；只在请求队列视图（GET /work-items?queue=1）时才随任务返回。
type WorkQueueEntry struct {
	// Seg 是所在分段（QueueSeg*）。
	Seg string `json:"seg"`
	// Rank 是段内名次，从 1 起；「下一步」与「排队」共用一套名次（排队从 QueueNextMax+1 起）。
	Rank int `json:"rank"`
	// Why 是一句话理由：为什么排在这里（命中了哪条规则）、在等什么、被谁挡着。
	Why string `json:"why,omitempty"`
	// Stale：「现在」段里超过 QueueStaleAfter 没有更新。
	Stale bool `json:"stale,omitempty"`
}

// 类型权重：缺陷最先，其次改进（已有功能的打磨），再是新功能、运维，调研最后；不认识的类型排在所有已知类型之后。
var queueKindWeight = map[string]int{
	WorkKindBug: 0, WorkKindImprove: 1, WorkKindFeature: 2, WorkKindOps: 3, WorkKindResearch: 4,
}

const queueKindUnknown = 5

func queueKindRank(kind string) int {
	if w, ok := queueKindWeight[kind]; ok {
		return w
	}
	return queueKindUnknown
}

// 「下一步 / 排队」里每个类型对应的那句理由（截止规则命中时用截止的那句，见 queueReadyWhy）。
var queueKindWhy = map[string]string{
	WorkKindBug:      "缺陷优先",
	WorkKindImprove:  "改进排在新功能前",
	WorkKindFeature:  "按规划顺序",
	WorkKindOps:      "运维排在功能之后",
	WorkKindResearch: "调研排在最后",
}

// queueModuleLast 是「没有归类 / 模块不在规划树里」的任务在规划顺序上的名次：排在所有有模块的任务之后。
const queueModuleLast = int(^uint(0) >> 1)

// BuildWorkQueue 给 items 算出队列位置，返回「任务主键 → 位置」。
//
//   - items 必须已经按 now 套好计划字段的派生状态（ApplySchedule：Waiting / BlockedOn / DueState / DueInSec / Ready）；
//   - moduleOrder 是「模块编号 → 规划顺序」（越小越靠前，由调用方按规划树先序给出）；缺项 = 没归类，排在最后；
//   - 已完成的任务只有在 QueueRecentWindow 之内完成才有位置，更早完成的不在队列里（返回里没有它）；
//     已废弃的任务（#424）永远不在队列里：决定不做了，不该占「下一步」，也不该出现在「暂缓」里充数；
//   - 同一份输入、同一个 now，结果完全确定（所有比较最后都落到编号上）。
func BuildWorkQueue(items []*WorkItem, moduleOrder map[uint]int, now time.Time) map[uint]WorkQueueEntry {
	out := make(map[uint]WorkQueueEntry, len(items))
	var doing, review, waitUser, ready, blocked, later, shelved, recent []*WorkItem
	for _, it := range items {
		if it == nil {
			continue
		}
		switch it.State {
		case WorkStateDoing:
			doing = append(doing, it)
		case WorkStateReview:
			review = append(review, it)
		case WorkStateUserReview:
			waitUser = append(waitUser, it)
		case WorkStateTodo:
			switch {
			case len(it.BlockedOn) > 0:
				blocked = append(blocked, it)
			case it.Waiting:
				later = append(later, it)
			default:
				ready = append(ready, it)
			}
		case WorkStateShelved:
			shelved = append(shelved, it)
		case WorkStateDone:
			if t := queueClosedAt(it); !t.IsZero() && now.Sub(t) <= QueueRecentWindow {
				recent = append(recent, it)
			}
		}
	}

	// 现在：进行中在前、验证中在后；各自最近更新的在前。
	byUpdatedDesc := func(list []*WorkItem) {
		sort.SliceStable(list, func(i, j int) bool {
			if !list[i].UpdatedAt.Equal(list[j].UpdatedAt) {
				return list[i].UpdatedAt.After(list[j].UpdatedAt)
			}
			return list[i].Seq < list[j].Seq
		})
	}
	byUpdatedDesc(doing)
	byUpdatedDesc(review)
	rank := 0
	for _, list := range [][]*WorkItem{doing, review} {
		for _, it := range list {
			rank++
			out[it.ID] = WorkQueueEntry{Seg: QueueSegNow, Rank: rank, Stale: now.Sub(it.UpdatedAt) > QueueStaleAfter}
		}
	}

	// 等你：等得最久的在前（一直没人理的最该被看见）。
	sort.SliceStable(waitUser, func(i, j int) bool {
		if !waitUser[i].UpdatedAt.Equal(waitUser[j].UpdatedAt) {
			return waitUser[i].UpdatedAt.Before(waitUser[j].UpdatedAt)
		}
		return waitUser[i].Seq < waitUser[j].Seq
	})
	for i, it := range waitUser {
		out[it.ID] = WorkQueueEntry{Seg: QueueSegWaitUser, Rank: i + 1, Why: queueWaitUserWhy(it)}
	}

	// 下一步 / 排队：同一套名次，前 QueueNextMax 个是「下一步」。
	sort.SliceStable(ready, func(i, j int) bool { return queueReadyLess(ready[i], ready[j], moduleOrder) })
	for i, it := range ready {
		seg := QueueSegQueued
		if i < QueueNextMax {
			seg = QueueSegNext
		}
		out[it.ID] = WorkQueueEntry{Seg: seg, Rank: i + 1, Why: queueReadyWhy(it)}
	}

	// 受阻 / 稍后 / 暂缓：按编号。
	bySeq := func(list []*WorkItem) {
		sort.SliceStable(list, func(i, j int) bool { return list[i].Seq < list[j].Seq })
	}
	bySeq(blocked)
	for i, it := range blocked {
		why := "等 " + joinRefs(it.BlockedOn)
		if len(it.BlockedAbandoned) > 0 {
			// 前置已废弃：它永远不会「完成」，等它就是永远等下去（#424）；点明出路，不悄悄放行。
			why = "前置 " + joinRefs(it.BlockedAbandoned) + " 已废弃，要改前置或一并废弃"
		}
		out[it.ID] = WorkQueueEntry{Seg: QueueSegBlocked, Rank: i + 1, Why: why}
	}
	// 稍后：最先到点的在前。
	sort.SliceStable(later, func(i, j int) bool {
		// 「稍后」的任务一定带着不早于；仍防一手 nil，免得一条脏数据让整个回执 panic。
		if a, b := later[i].NotBefore, later[j].NotBefore; a != nil && b != nil && !a.Equal(*b) {
			return a.Before(*b)
		}
		return later[i].Seq < later[j].Seq
	})
	for i, it := range later {
		why := "还没到「不早于」的时间"
		if it.NotBefore != nil {
			why = "不早于 " + it.NotBefore.In(now.Location()).Format("01-02 15:04")
		}
		out[it.ID] = WorkQueueEntry{Seg: QueueSegLater, Rank: i + 1, Why: why}
	}
	byUpdatedDesc(shelved)
	for i, it := range shelved {
		out[it.ID] = WorkQueueEntry{Seg: QueueSegShelved, Rank: i + 1}
	}
	// 最近完成：最近完成的在前。
	sort.SliceStable(recent, func(i, j int) bool {
		a, b := queueClosedAt(recent[i]), queueClosedAt(recent[j])
		if !a.Equal(b) {
			return a.After(b)
		}
		return recent[i].Seq < recent[j].Seq
	})
	for i, it := range recent {
		out[it.ID] = WorkQueueEntry{Seg: QueueSegRecent, Rank: i + 1}
	}
	return out
}

// ApplyWorkQueue 把 BuildWorkQueue 的结果写到每条任务的 Queue 上（不在队列里的任务 Queue 置空）。
func ApplyWorkQueue(items []*WorkItem, moduleOrder map[uint]int, now time.Time) {
	pos := BuildWorkQueue(items, moduleOrder, now)
	for _, it := range items {
		if it == nil {
			continue
		}
		if e, ok := pos[it.ID]; ok {
			c := e
			it.Queue = &c
		} else {
			it.Queue = nil
		}
	}
}

// NextWorkItem 返回队列里的「下一个」：可以开工的待办里排第一的那条；没有就返回 nil。
// 回执里的 `next:` 行与任务页「下一步」分段的第一项是同一个结果。
func NextWorkItem(items []*WorkItem, moduleOrder map[uint]int, now time.Time) (*WorkItem, WorkQueueEntry) {
	pos := BuildWorkQueue(items, moduleOrder, now)
	for _, it := range items {
		if it == nil {
			continue
		}
		if e, ok := pos[it.ID]; ok && e.Seg == QueueSegNext && e.Rank == 1 {
			return it, e
		}
	}
	return nil, WorkQueueEntry{}
}

// queueReadyLess 是可开工待办的比较：已逾期（逾期最久的在前）→ 临近截止（最快到期的在前）→ 类型权重 → 规划顺序 → 编号。
func queueReadyLess(a, b *WorkItem, moduleOrder map[uint]int) bool {
	if ga, gb := queueDueGroup(a), queueDueGroup(b); ga != gb {
		return ga < gb
	} else if ga < 2 {
		// 同一组内按截止先后：逾期组里 DueInSec 越负（逾期越久）越靠前，临近组里越小越靠前——都是升序。
		if sa, sb := queueDueSec(a), queueDueSec(b); sa != sb {
			return sa < sb
		}
	}
	if ka, kb := queueKindRank(a.Kind), queueKindRank(b.Kind); ka != kb {
		return ka < kb
	}
	if ma, mb := queueModuleRank(a, moduleOrder), queueModuleRank(b, moduleOrder); ma != mb {
		return ma < mb
	}
	if a.Seq != b.Seq {
		return a.Seq < b.Seq
	}
	return a.ID < b.ID
}

// queueDueGroup：0 = 已逾期，1 = 临近截止（24 小时内），2 = 其余（没设截止，或离截止还远）。
func queueDueGroup(it *WorkItem) int {
	switch it.DueState {
	case WorkDueOverdue:
		return 0
	case WorkDueSoon:
		return 1
	}
	return 2
}

func queueDueSec(it *WorkItem) int64 {
	if it.DueInSec == nil {
		return 0
	}
	return *it.DueInSec
}

func queueModuleRank(it *WorkItem, moduleOrder map[uint]int) int {
	if it.ModuleID == nil {
		return queueModuleLast
	}
	if r, ok := moduleOrder[*it.ModuleID]; ok {
		return r
	}
	return queueModuleLast
}

// queueReadyWhy 返回可开工待办的那句理由：命中截止规则就说截止，否则说类型规则；条件刚满足的补一句。
func queueReadyWhy(it *WorkItem) string {
	var why string
	switch it.DueState {
	case WorkDueOverdue:
		over := time.Duration(-queueDueSec(it)) * time.Second
		if over < time.Hour {
			why = "已逾期" + queueDur(over) // 已逾期不到 1 小时
		} else {
			why = "已逾期 " + queueDur(over)
		}
	case WorkDueSoon:
		// 向上取整：还剩 2 小时 40 分要说「3 小时内到期」（说 2 小时就是骗人）；不足 1 小时一律写 1 小时。
		// 逾期那边相反，向下取整（「已逾期 2 小时」= 至少逾期了 2 小时），两边都不会夸大紧迫程度。
		left := time.Duration(queueDueSec(it)) * time.Second
		hours := int((left + time.Hour - 1) / time.Hour)
		if hours < 1 {
			hours = 1
		}
		why = fmt.Sprintf("%d 小时内到期", hours)
	default:
		if w, ok := queueKindWhy[it.Kind]; ok {
			why = w
		} else {
			why = "按编号"
		}
	}
	if it.Ready {
		why += "；等的条件已满足"
	}
	return why
}

var queueAskRef = regexp.MustCompile(`\bQ(\d{1,9})\b`)

// queueWaitUserWhy：「等你」段的一句话——在等哪张确认卡（前置里的 Q<N> 优先，其次进展里写的 Q<N>），都没有就写等用户评审。
// 不带「已等多久」：那是时间相对的文字，放进列表内容会让它每分钟变一次（条件请求就永远拿不到 304）；界面按 updated_at 自己算。
func queueWaitUserWhy(it *WorkItem) string {
	for _, raw := range it.BlockedBy {
		if r, ok := ParseWorkBlockerRef(raw); ok && r.Ask {
			return "等 " + r.String()
		}
	}
	if m := queueAskRef.FindStringSubmatch(it.Progress); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return "等 Q" + strconv.Itoa(n)
		}
	}
	return "等用户评审"
}

func queueClosedAt(it *WorkItem) time.Time {
	if it.ClosedAt != nil {
		return *it.ClosedAt
	}
	return it.UpdatedAt
}

// queueDur 把时长写成「不到 1 小时 / N 小时 / N 天」：不到两天按小时、其余按天（向下取整）。
// 刻意不细到分钟：理由文字进了列表内容，按分钟变就会让条件请求（内容哈希做 ETag）每分钟失效一次，按小时变则基本不影响。
func queueDur(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	switch {
	case d < time.Hour:
		return "不到 1 小时"
	case d < 48*time.Hour:
		return fmt.Sprintf("%d 小时", int(d/time.Hour))
	default:
		return fmt.Sprintf("%d 天", int(d/(24*time.Hour)))
	}
}

func joinRefs(refs []string) string {
	out := ""
	for i, r := range refs {
		if i > 0 {
			out += "、"
		}
		out += r
	}
	return out
}
