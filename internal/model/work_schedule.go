package model

import (
	"strconv"
	"strings"
	"time"
)

// 任务计划字段（#330 R2）的纯逻辑：引用写法的解析与「读出来时按现在现算」的派生状态。
// 这里不查库；被阻塞的判断要知道前置的当前状态，由调用方（store）查好后以 unmet 传入。

// 派生的截止状态（WorkItem.DueState）。
const (
	WorkDueOverdue = "overdue" // 已过截止
	WorkDueSoon    = "soon"    // 还没过，但距截止不到 WorkDueSoonWindow
)

// WorkBlockerRef 是 blocked_by 里的一条前置引用：Ask=false 是同一张板上的任务 #N，Ask=true 是确认项 Q<N>。
type WorkBlockerRef struct {
	Ask bool
	N   int
}

// ParseWorkBlockerRef 解析一条前置引用，接受「#12」「12」（任务）与「Q23」「q23」（确认项）；别的写法一律不认。
func ParseWorkBlockerRef(s string) (WorkBlockerRef, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return WorkBlockerRef{}, false
	}
	var ref WorkBlockerRef
	switch s[0] {
	case 'Q', 'q':
		ref.Ask = true
		s = s[1:]
	case '#':
		s = s[1:]
	}
	if s == "" || len(s) > 9 { // 9 位以内不会溢出 int
		return WorkBlockerRef{}, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return WorkBlockerRef{}, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return WorkBlockerRef{}, false
	}
	ref.N = n
	return ref, true
}

// String 返回规范写法：任务「#12」、确认项「Q23」。
func (r WorkBlockerRef) String() string {
	if r.Ask {
		return "Q" + strconv.Itoa(r.N)
	}
	return "#" + strconv.Itoa(r.N)
}

// HasSchedule 表示任务设置过任何计划字段（截止 / 不早于 / 前置）。
func (w *WorkItem) HasSchedule() bool {
	return w.DueAt != nil || w.NotBefore != nil || len(w.BlockedBy) > 0
}

// ApplySchedule 按 now 填好计划字段的派生状态（DueState / DueInSec / Waiting / BlockedOn / Ready），先清掉旧值。
// unmet 是调用方查好的「还没满足的前置」（写法同 BlockedBy）；已关闭（已完成 / 已搁置 / 已废弃）的任务不判，派生字段全为空。
// 其中已被废弃的前置由调用方另行填进 BlockedAbandoned（它也在 unmet 里：废弃的前置永远不会「完成」，所以任务仍是受阻的，只是该点明出路）。
func (w *WorkItem) ApplySchedule(now time.Time, unmet []string) {
	w.DueState, w.DueInSec, w.Waiting, w.BlockedOn, w.BlockedAbandoned, w.Ready = "", nil, false, nil, nil, false
	if IsClosedWorkState(w.State) {
		return
	}
	if w.DueAt != nil {
		left := w.DueAt.Sub(now)
		secs := int64(left / time.Second)
		w.DueInSec = &secs
		switch {
		case left < 0:
			w.DueState = WorkDueOverdue
		case left <= WorkDueSoonWindow:
			w.DueState = WorkDueSoon
		}
	}
	if w.NotBefore != nil && now.Before(*w.NotBefore) {
		w.Waiting = true
	}
	if len(unmet) > 0 {
		w.BlockedOn = append([]string(nil), unmet...)
	}
	// 没设过任何条件的待办不是「可以开工了」，只是普通待办；Ready 专指「等的条件都到了」。
	if w.State == WorkStateTodo && (w.NotBefore != nil || len(w.BlockedBy) > 0) && !w.Waiting && len(w.BlockedOn) == 0 {
		w.Ready = true
	}
}
