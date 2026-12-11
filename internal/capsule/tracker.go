package capsule

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// 提醒状态的边界：状态要落进一个设置项的 JSON 里，不能无限长大。
const (
	// MaxTracked 是同时记着的工作流条数上限；超出时丢最久没动的。
	MaxTracked = 500
	// StateRetention 是一条状态在没有任何有效内容（冷却早已过期、稍后提醒早已结束）之后还保留多久：过了就丢。
	StateRetention = 14 * 24 * time.Hour
)

// Tracker 管理每个工作流的提醒状态（冷却、稍后提醒）。全部在内存里、并发安全；落盘由调用方负责——
// 改动之后 Dirty 返回真，调用方（防抖地）取 Snapshot 存起来，启动时用 Load 灌回来。
type Tracker struct {
	mu    sync.Mutex
	m     map[string]State
	dirty bool
	// onDirty 在状态有了需要落盘的改动之后被调用（在锁外、同步调用）：调用方在里面安排一次防抖的落盘，必须很快返回、不能回头调用本 Tracker。
	onDirty func()
}

// SetOnDirty 登记「有改动需要落盘」的回调；传 nil 取消。
func (t *Tracker) SetOnDirty(fn func()) {
	t.mu.Lock()
	t.onDirty = fn
	t.mu.Unlock()
}

// NewTracker 返回一个空的 Tracker。
func NewTracker() *Tracker { return &Tracker{m: map[string]State{}} }

func validID(wf string) bool { return strings.TrimSpace(wf) != "" && len(wf) <= 200 }

// Get 返回某个工作流的状态（没有记录时是零值）。
func (t *Tracker) Get(wf string) State {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.m[wf]
}

func (t *Tracker) update(wf string, now time.Time, fn func(s *State)) {
	if !validID(wf) {
		return
	}
	t.mu.Lock()
	s := t.m[wf]
	fn(&s)
	t.m[wf] = s
	t.dirty = true
	t.trimLocked(now)
	cb := t.onDirty
	t.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// MarkAgent 记下给智能体出过 capsule: 行（冷却从此刻起算）。
func (t *Tracker) MarkAgent(wf string, at time.Time) {
	t.update(wf, at, func(s *State) { s.AgentAt = at })
}

// MarkNtfy 记下 ntfy 推送过（冷却从此刻起算）。
func (t *Tracker) MarkNtfy(wf string, at time.Time) {
	t.update(wf, at, func(s *State) { s.NtfyAt = at })
}

// Snooze 让这个工作流的所有渠道在 until 之前都不提醒；until 不晚于 now 等于取消稍后提醒。
// 已有的静默期更长时，不会被更短的盖掉（「刚提醒过智能体」不应缩短用户选的「今天不再提醒」）。
func (t *Tracker) Snooze(wf string, until, now time.Time) {
	t.update(wf, now, func(s *State) {
		if !until.After(now) {
			s.SnoozeUntil = time.Time{}
			return
		}
		if until.After(s.SnoozeUntil) {
			s.SnoozeUntil = until
		}
	})
}

// SetSnooze 把这个工作流的静默期设成恰好 until（不论之前的更长还是更短）；until 不晚于 now 等于清除。
// 用户明确选的时间用它：Snooze 只延长不缩短，是给「刚提醒过智能体」这类系统自己记的静默用的。
func (t *Tracker) SetSnooze(wf string, until, now time.Time) {
	t.update(wf, now, func(s *State) {
		if !until.After(now) {
			s.SnoozeUntil = time.Time{}
			return
		}
		s.SnoozeUntil = until
	})
}

// Unsnooze 取消稍后提醒（用户在设置页的清单里点了「恢复提醒」）。
func (t *Tracker) Unsnooze(wf string, now time.Time) {
	t.update(wf, now, func(s *State) { s.SnoozeUntil = time.Time{} })
}

// Forget 丢掉某个工作流的状态（工作流被删除时调用）。
func (t *Tracker) Forget(wf string) {
	t.mu.Lock()
	var cb func()
	if _, ok := t.m[wf]; ok {
		delete(t.m, wf)
		t.dirty = true
		cb = t.onDirty
	}
	t.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// last 是一条状态里最近的一个时间点，用于判断「多久没动」。
func (s State) last() time.Time {
	l := s.AgentAt
	if s.NtfyAt.After(l) {
		l = s.NtfyAt
	}
	if s.SnoozeUntil.After(l) {
		l = s.SnoozeUntil
	}
	return l
}

// trimLocked 丢掉过期的条目，并把总数压到 MaxTracked（丢最久没动的）。调用方持有锁。
func (t *Tracker) trimLocked(now time.Time) {
	for id, s := range t.m {
		if l := s.last(); l.IsZero() || now.Sub(l) > StateRetention {
			delete(t.m, id)
		}
	}
	if len(t.m) <= MaxTracked {
		return
	}
	type kv struct {
		id string
		at time.Time
	}
	all := make([]kv, 0, len(t.m))
	for id, s := range t.m {
		all = append(all, kv{id, s.last()})
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].at.Equal(all[j].at) {
			return all[i].at.Before(all[j].at)
		}
		return all[i].id < all[j].id
	})
	for _, e := range all[:len(all)-MaxTracked] {
		delete(t.m, e.id)
	}
}

// Dirty 报告自上次 Snapshot 以来有没有改动；调用它不会清除标记。
func (t *Tracker) Dirty() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.dirty
}

// Snapshot 返回当前全部状态的副本，并清除脏标记（调用方随后负责把它存下来；存失败时用 MarkDirty 重新标记）。
func (t *Tracker) Snapshot(now time.Time) map[string]State {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.trimLocked(now)
	out := make(map[string]State, len(t.m))
	for k, v := range t.m {
		out[k] = v
	}
	t.dirty = false
	return out
}

// MarkDirty 把状态重新标记为「有改动没落盘」（落盘失败时调用，下一轮防抖会再试）。
func (t *Tracker) MarkDirty() {
	t.mu.Lock()
	t.dirty = true
	cb := t.onDirty
	t.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// Load 用落盘的内容替换当前状态（启动时调用）；非法的条目与已过期的条目丢掉，不标脏。
func (t *Tracker) Load(m map[string]State, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.m = make(map[string]State, len(m))
	for id, s := range m {
		if validID(id) {
			t.m[id] = s
		}
	}
	t.trimLocked(now)
	t.dirty = false
}

// Len 返回当前记着的条数（测试与诊断用）。
func (t *Tracker) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.m)
}
