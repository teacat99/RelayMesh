package capsule

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTrackerBasics(t *testing.T) {
	now := tm(1, 10, 0)
	tr := NewTracker()
	if tr.Dirty() || tr.Len() != 0 {
		t.Fatal("新 Tracker 应是空的、不脏")
	}
	if s := tr.Get("wf-a"); s != (State{}) {
		t.Fatalf("没记录时应是零值：%+v", s)
	}

	tr.MarkAgent("wf-a", now)
	tr.MarkNtfy("wf-a", now.Add(time.Minute))
	s := tr.Get("wf-a")
	if !s.AgentAt.Equal(now) || !s.NtfyAt.Equal(now.Add(time.Minute)) || !s.SnoozeUntil.IsZero() {
		t.Fatalf("标记：%+v", s)
	}
	if !tr.Dirty() {
		t.Fatal("改动后应脏")
	}
	if tr.Get("wf-b") != (State{}) {
		t.Fatal("别的工作流不受影响")
	}

	// 非法 id 不记录。
	tr.MarkAgent("", now)
	tr.MarkAgent("   ", now)
	tr.MarkAgent(strings.Repeat("x", 201), now)
	if tr.Len() != 1 {
		t.Fatalf("非法 id 不该被记录：%d", tr.Len())
	}
}

func TestTrackerSnooze(t *testing.T) {
	now := tm(1, 10, 0)
	tr := NewTracker()
	tr.Snooze("wf", now.Add(time.Hour), now)
	if got := tr.Get("wf").SnoozeUntil; !got.Equal(now.Add(time.Hour)) {
		t.Fatalf("稍后提醒：%v", got)
	}
	// 更短的静默不会盖掉更长的（刚提醒过智能体不应缩短「今天不再提醒」）。
	tr.Snooze("wf", now.Add(10*time.Minute), now)
	if got := tr.Get("wf").SnoozeUntil; !got.Equal(now.Add(time.Hour)) {
		t.Fatalf("更短的静默盖掉了更长的：%v", got)
	}
	// 更长的会延长。
	tr.Snooze("wf", now.Add(3*time.Hour), now)
	if got := tr.Get("wf").SnoozeUntil; !got.Equal(now.Add(3 * time.Hour)) {
		t.Fatalf("更长的静默应延长：%v", got)
	}
	// until 不晚于 now = 取消。
	tr.Snooze("wf", now, now)
	if !tr.Get("wf").SnoozeUntil.IsZero() {
		t.Fatal("until <= now 应取消稍后提醒")
	}
	tr.Snooze("wf", now.Add(time.Hour), now)
	tr.Unsnooze("wf", now)
	if !tr.Get("wf").SnoozeUntil.IsZero() {
		t.Fatal("Unsnooze 应取消")
	}
	// 取消后如果没有别的内容，条目被清掉，不留空壳。
	if tr.Len() != 0 {
		t.Fatalf("空条目应被清掉：%d", tr.Len())
	}
	// Snooze 保留其它字段。
	tr.MarkAgent("wf", now)
	tr.Snooze("wf", now.Add(time.Hour), now)
	s := tr.Get("wf")
	if !s.AgentAt.Equal(now) || !s.SnoozeUntil.Equal(now.Add(time.Hour)) {
		t.Fatalf("Snooze 不该清掉冷却时间：%+v", s)
	}
}

func TestTrackerForgetAndSnapshot(t *testing.T) {
	now := tm(1, 10, 0)
	tr := NewTracker()
	tr.MarkAgent("a", now)
	tr.MarkAgent("b", now)
	snap := tr.Snapshot(now)
	if len(snap) != 2 || tr.Dirty() {
		t.Fatalf("快照应包含全部并清除脏标记：%d %v", len(snap), tr.Dirty())
	}
	// 快照是副本。
	snap["c"] = State{AgentAt: now}
	delete(snap, "a")
	if tr.Len() != 2 {
		t.Fatalf("改快照不该影响 Tracker：%d", tr.Len())
	}
	tr.Forget("a")
	if tr.Len() != 1 || !tr.Dirty() {
		t.Fatalf("Forget：%d %v", tr.Len(), tr.Dirty())
	}
	tr.Snapshot(now)
	tr.Forget("never-existed")
	if tr.Dirty() {
		t.Fatal("忘记一个不存在的条目不该标脏")
	}
	tr.MarkDirty()
	if !tr.Dirty() {
		t.Fatal("MarkDirty")
	}
}

func TestTrackerLoadAndRetention(t *testing.T) {
	now := tm(10, 10, 0)
	tr := NewTracker()
	tr.MarkAgent("will-be-replaced", now)
	tr.Load(map[string]State{
		"fresh":        {AgentAt: now.Add(-time.Hour)},
		"old":          {AgentAt: now.Add(-StateRetention - time.Hour)},
		"snoozed-long": {SnoozeUntil: now.Add(48 * time.Hour)},
		"empty":        {},
		"":             {AgentAt: now},
	}, now)
	if tr.Dirty() {
		t.Fatal("Load 不该标脏")
	}
	if tr.Get("will-be-replaced") != (State{}) {
		t.Fatal("Load 应整体替换当前状态")
	}
	if tr.Get("fresh").AgentAt.IsZero() || tr.Get("snoozed-long").SnoozeUntil.IsZero() {
		t.Fatal("有效条目应保留")
	}
	if tr.Len() != 2 {
		t.Fatalf("过期 / 空 / 非法 id 的条目应丢掉：%d", tr.Len())
	}
	// 保留期之内的旧条目保留。
	tr.Load(map[string]State{"edge": {AgentAt: now.Add(-StateRetention + time.Minute)}}, now)
	if tr.Len() != 1 {
		t.Fatal("保留期之内的条目应保留")
	}
}

// 保留期的边界：恰好满保留期还留着（超过才丢），多一纳秒就丢。
func TestTrackerRetentionBoundary(t *testing.T) {
	now := tm(10, 10, 0)
	tr := NewTracker()
	tr.Load(map[string]State{
		"on-the-edge": {AgentAt: now.Add(-StateRetention)},
		"just-past":   {AgentAt: now.Add(-StateRetention - time.Nanosecond)},
	}, now)
	if tr.Get("on-the-edge").AgentAt.IsZero() {
		t.Fatal("恰好满保留期的条目应保留")
	}
	if !tr.Get("just-past").AgentAt.IsZero() {
		t.Fatal("超过保留期一纳秒的条目应丢掉")
	}
}

// 超限时同一时刻的条目按编号升序丢（结果要确定，不能看 map 的遍历顺序）。
func TestTrackerCapTieBreakIsDeterministic(t *testing.T) {
	now := tm(10, 10, 0)
	tr := NewTracker()
	for i := 0; i < MaxTracked+1; i++ {
		tr.MarkAgent(fmt.Sprintf("wf-%04d", i), now)
	}
	if tr.Len() != MaxTracked {
		t.Fatalf("应封顶在 %d：%d", MaxTracked, tr.Len())
	}
	if !tr.Get("wf-0000").AgentAt.IsZero() {
		t.Fatal("时间相同时编号最小的应先被丢")
	}
	if tr.Get(fmt.Sprintf("wf-%04d", MaxTracked)).AgentAt.IsZero() {
		t.Fatal("时间相同时编号最大的不该被丢")
	}
}

func TestTrackerCapKeepsNewest(t *testing.T) {
	now := tm(10, 10, 0)
	tr := NewTracker()
	for i := 0; i < MaxTracked+25; i++ {
		tr.MarkAgent(fmt.Sprintf("wf-%04d", i), now.Add(time.Duration(i)*time.Second))
	}
	if tr.Len() != MaxTracked {
		t.Fatalf("应封顶在 %d：%d", MaxTracked, tr.Len())
	}
	// 最旧的 25 个被丢，最新的保留。
	for i := 0; i < 25; i++ {
		if !tr.Get(fmt.Sprintf("wf-%04d", i)).AgentAt.IsZero() {
			t.Fatalf("最旧的 wf-%04d 应被丢掉", i)
		}
	}
	for i := 25; i < MaxTracked+25; i++ {
		if tr.Get(fmt.Sprintf("wf-%04d", i)).AgentAt.IsZero() {
			t.Fatalf("较新的 wf-%04d 不该被丢", i)
		}
	}
}

func TestTrackerConcurrent(t *testing.T) {
	now := tm(1, 10, 0)
	tr := NewTracker()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				wf := fmt.Sprintf("wf-%d", i%10)
				switch (i + g) % 5 {
				case 0:
					tr.MarkAgent(wf, now)
				case 1:
					tr.MarkNtfy(wf, now)
				case 2:
					tr.Snooze(wf, now.Add(time.Hour), now)
				case 3:
					_ = tr.Get(wf)
				default:
					_ = tr.Snapshot(now)
				}
			}
		}(g)
	}
	wg.Wait()
	if tr.Len() > 10 {
		t.Fatalf("只有 10 个工作流：%d", tr.Len())
	}
}

func TestTrackerOnDirtyCallback(t *testing.T) {
	now := tm(1, 10, 0)
	tr := NewTracker()
	var calls int
	tr.SetOnDirty(func() {
		calls++
		// 回调在锁外执行：回调里再调 Tracker 的方法不能死锁。
		_ = tr.Len()
		_ = tr.Get("wf-a")
	})
	want := func(label string, n int) {
		t.Helper()
		if calls != n {
			t.Fatalf("%s：回调次数应为 %d，实际 %d", label, n, calls)
		}
	}

	tr.MarkAgent("wf-a", now)
	want("MarkAgent", 1)
	tr.MarkNtfy("wf-a", now)
	want("MarkNtfy", 2)
	tr.Snooze("wf-a", now.Add(time.Hour), now)
	want("Snooze", 3)
	tr.Unsnooze("wf-a", now)
	want("Unsnooze", 4)
	tr.MarkDirty()
	want("MarkDirty", 5)

	// 不改状态的调用不触发。
	_ = tr.Get("wf-a")
	_ = tr.Len()
	_ = tr.Snapshot(now) // Snapshot 只清脏标记
	tr.Load(map[string]State{"wf-b": {AgentAt: now}}, now)
	want("只读/装载", 5)
	tr.Forget("wf-不存在")
	want("忘记一个不存在的", 5)
	tr.MarkAgent("", now) // 非法编号被忽略，也不该通知
	want("非法编号", 5)

	tr.Forget("wf-b")
	want("忘记一个存在的", 6)

	// 换掉或摘掉回调。
	tr.SetOnDirty(nil)
	tr.MarkAgent("wf-a", now)
	want("摘掉回调之后", 6)
}

func TestTrackerSetSnoozeOverrides(t *testing.T) {
	now := tm(1, 10, 0)
	tr := NewTracker()
	tr.Snooze("wf", now.Add(5*time.Hour), now)
	// Snooze 只延长不缩短；SetSnooze 以这次为准，无论更长还是更短。
	tr.Snooze("wf", now.Add(time.Hour), now)
	if got := tr.Get("wf").SnoozeUntil; !got.Equal(now.Add(5 * time.Hour)) {
		t.Fatalf("Snooze 不该缩短已有的静默：%v", got)
	}
	tr.SetSnooze("wf", now.Add(time.Hour), now)
	if got := tr.Get("wf").SnoozeUntil; !got.Equal(now.Add(time.Hour)) {
		t.Fatalf("SetSnooze 应缩短到这次选的时间：%v", got)
	}
	tr.SetSnooze("wf", now.Add(9*time.Hour), now)
	if got := tr.Get("wf").SnoozeUntil; !got.Equal(now.Add(9 * time.Hour)) {
		t.Fatalf("SetSnooze 应延长：%v", got)
	}
	tr.SetSnooze("wf", now, now) // 不晚于现在 = 清除
	if got := tr.Get("wf").SnoozeUntil; !got.IsZero() {
		t.Fatalf("应清除：%v", got)
	}
	// 清除之后这个工作流没有任何状态了：全零的条目会被 trim 掉，所以此刻一条都不剩。
	if tr.Len() != 0 {
		t.Fatalf("清除之后全零的条目应被丢掉：%d", tr.Len())
	}
	// 非法编号带着一个未来的静默期也不该留下状态：若被存了下来，它最近的时间点在未来、不会被 trim，Len 就成了 1。
	tr.SetSnooze("", now.Add(time.Hour), now)
	if tr.Len() != 0 {
		t.Fatalf("非法编号不该留下状态：%d", tr.Len())
	}
}
