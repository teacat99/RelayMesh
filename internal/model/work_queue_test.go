package model

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 规则表驱动：testdata/work_queue_vectors.json 里每个 case 一组任务与期望的位置。
// 改排序规则就是改这份向量——向量与实现不一致时，这里会指出是哪个 case、哪条任务。

type vecItem struct {
	ID        uint       `json:"id"`
	Seq       int        `json:"seq"`
	State     string     `json:"state"`
	Kind      string     `json:"kind"`
	ModuleID  *uint      `json:"module_id"`
	DueAt     *time.Time `json:"due_at"`
	NotBefore *time.Time `json:"not_before"`
	BlockedBy []string   `json:"blocked_by"`
	Unmet     []string   `json:"unmet"`
	UpdatedAt *time.Time `json:"updated_at"`
	ClosedAt  *time.Time `json:"closed_at"`
	Progress  string     `json:"progress"`
}

type vecExpect struct {
	Seg   string `json:"seg"`
	Rank  int    `json:"rank"`
	Why   string `json:"why"`
	Stale bool   `json:"stale"`
}

type vecCase struct {
	Name        string                `json:"name"`
	ModuleOrder map[string]int        `json:"module_order"`
	Items       []vecItem             `json:"items"`
	Expect      map[string]*vecExpect `json:"expect"`
}

type vecFile struct {
	Now   time.Time `json:"now"`
	Cases []vecCase `json:"cases"`
}

func loadQueueVectors(t *testing.T) vecFile {
	t.Helper()
	raw, err := os.ReadFile("testdata/work_queue_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var f vecFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("解析测试向量: %v", err)
	}
	if len(f.Cases) == 0 {
		t.Fatal("测试向量里没有 case")
	}
	return f
}

// buildVecItems 把向量里的原始字段变成任务，并按 now 套好计划字段的派生状态（与读库时一致）。
func buildVecItems(c vecCase, now time.Time) []*WorkItem {
	out := make([]*WorkItem, 0, len(c.Items))
	for _, v := range c.Items {
		it := &WorkItem{
			ID: v.ID, Seq: v.Seq, State: v.State, Kind: v.Kind, ModuleID: v.ModuleID,
			DueAt: v.DueAt, NotBefore: v.NotBefore, ClosedAt: v.ClosedAt,
			BlockedBy: StringArray(v.BlockedBy), Progress: v.Progress,
		}
		if v.UpdatedAt != nil {
			it.UpdatedAt = *v.UpdatedAt
		}
		it.ApplySchedule(now, v.Unmet)
		out = append(out, it)
	}
	return out
}

func moduleOrderOf(c vecCase) map[uint]int {
	m := map[uint]int{}
	for k, v := range c.ModuleOrder {
		n, err := strconv.Atoi(k)
		if err != nil {
			panic(err)
		}
		m[uint(n)] = v
	}
	return m
}

func checkQueue(t *testing.T, c vecCase, items []*WorkItem, got map[uint]WorkQueueEntry) {
	t.Helper()
	for idStr, want := range c.Expect {
		n, _ := strconv.Atoi(idStr)
		g, ok := got[uint(n)]
		if want == nil {
			if ok {
				t.Errorf("[%s] #%s 不该在队列里，却被放进了 %q 第 %d 位", c.Name, idStr, g.Seg, g.Rank)
			}
			continue
		}
		if !ok {
			t.Errorf("[%s] #%s 应在 %q 第 %d 位，却不在队列里", c.Name, idStr, want.Seg, want.Rank)
			continue
		}
		if g.Seg != want.Seg || g.Rank != want.Rank || g.Why != want.Why || g.Stale != want.Stale {
			t.Errorf("[%s] #%s\n  期望 seg=%s rank=%d why=%q stale=%v\n  实际 seg=%s rank=%d why=%q stale=%v",
				c.Name, idStr, want.Seg, want.Rank, want.Why, want.Stale, g.Seg, g.Rank, g.Why, g.Stale)
		}
	}
	// 向量里没写的任务不该凭空出现在队列里（防止规则悄悄多收了东西）。
	for _, it := range items {
		if _, listed := c.Expect[strconv.Itoa(int(it.ID))]; !listed {
			if g, ok := got[it.ID]; ok {
				t.Errorf("[%s] #%d 没写期望，却被放进了 %q 第 %d 位", c.Name, it.ID, g.Seg, g.Rank)
			}
		}
	}
}

func TestBuildWorkQueueVectors(t *testing.T) {
	f := loadQueueVectors(t)
	for _, c := range f.Cases {
		items := buildVecItems(c, f.Now)
		got := BuildWorkQueue(items, moduleOrderOf(c), f.Now)
		checkQueue(t, c, items, got)
	}
}

// 结果只取决于任务本身，与传入顺序无关（所有比较最后都落到编号上）：倒序、轮转后再算一遍，必须一模一样。
func TestBuildWorkQueueIgnoresInputOrder(t *testing.T) {
	f := loadQueueVectors(t)
	for _, c := range f.Cases {
		base := BuildWorkQueue(buildVecItems(c, f.Now), moduleOrderOf(c), f.Now)
		rev := buildVecItems(c, f.Now)
		for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
			rev[i], rev[j] = rev[j], rev[i]
		}
		checkQueue(t, c, rev, BuildWorkQueue(rev, moduleOrderOf(c), f.Now))
		if len(rev) > 2 {
			src := buildVecItems(c, f.Now)
			rot := append(append([]*WorkItem{}, src[2:]...), src[:2]...)
			got := BuildWorkQueue(rot, moduleOrderOf(c), f.Now)
			if len(got) != len(base) {
				t.Errorf("[%s] 轮转后队列条数 %d ≠ %d", c.Name, len(got), len(base))
			}
			for id, e := range base {
				if got[id] != e {
					t.Errorf("[%s] #%d 轮转输入顺序后结果变了：%+v → %+v", c.Name, id, e, got[id])
				}
			}
		}
	}
}

// 回执里的 next: 与任务页「下一步」第一项是同一个结果：向量里有「下一步 / 第 1 名」就必须是它，没有就是 nil。
func TestNextWorkItemMatchesFirstOfNext(t *testing.T) {
	f := loadQueueVectors(t)
	for _, c := range f.Cases {
		items := buildVecItems(c, f.Now)
		want := uint(0)
		for idStr, e := range c.Expect {
			if e != nil && e.Seg == QueueSegNext && e.Rank == 1 {
				n, _ := strconv.Atoi(idStr)
				want = uint(n)
			}
		}
		it, e := NextWorkItem(items, moduleOrderOf(c), f.Now)
		switch {
		case want == 0 && it != nil:
			t.Errorf("[%s] 不该有「下一个」，却给了 #%d", c.Name, it.ID)
		case want != 0 && it == nil:
			t.Errorf("[%s] 应该给出 #%d，却没有「下一个」", c.Name, want)
		case want != 0 && it.ID != want:
			t.Errorf("[%s] 「下一个」应是 #%d，实际 #%d", c.Name, want, it.ID)
		}
		if it != nil && (e.Seg != QueueSegNext || e.Rank != 1) {
			t.Errorf("[%s] 「下一个」的位置应是 next/1，实际 %s/%d", c.Name, e.Seg, e.Rank)
		}
	}
}

func TestApplyWorkQueueSetsAndClearsQueue(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	items := []*WorkItem{
		{ID: 1, Seq: 1, State: WorkStateTodo, Kind: WorkKindBug},
		{ID: 2, Seq: 2, State: WorkStateDone, Kind: WorkKindBug, ClosedAt: &old, UpdatedAt: old},
		nil,
		{ID: 3, Seq: 3, State: WorkStateTodo, Kind: WorkKindBug, Queue: &WorkQueueEntry{Seg: "stale", Rank: 99}},
	}
	ApplyWorkQueue(items, nil, now)
	if items[0].Queue == nil || items[0].Queue.Seg != QueueSegNext || items[0].Queue.Rank != 1 {
		t.Fatalf("#1 应在 next/1：%+v", items[0].Queue)
	}
	if items[1].Queue != nil {
		t.Fatalf("三天前完成的不在队列里，Queue 应为空：%+v", items[1].Queue)
	}
	if items[3].Queue == nil || items[3].Queue.Seg != QueueSegNext || items[3].Queue.Rank != 2 {
		t.Fatalf("旧的 Queue 要被新结果覆盖：%+v", items[3].Queue)
	}
}

// 平常的响应里不能多出 queue 字段：没请求队列视图时，任务的 JSON 与以前逐字节一致。
func TestWorkItemJSONOmitsQueueByDefault(t *testing.T) {
	raw, err := json.Marshal(WorkItem{ID: 1, Seq: 1, State: WorkStateTodo})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"queue"`) {
		t.Fatalf("没有请求队列视图时不该有 queue 字段：%s", raw)
	}
	raw, _ = json.Marshal(WorkItem{ID: 1, Queue: &WorkQueueEntry{Seg: QueueSegNext, Rank: 1, Why: "缺陷优先"}})
	if !strings.Contains(string(raw), `"queue":{"seg":"next","rank":1,"why":"缺陷优先"}`) {
		t.Fatalf("queue 字段形态不对：%s", raw)
	}
}

func TestQueueDurBoundaries(t *testing.T) {
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{
		{0, "不到 1 小时"},
		{59*time.Minute + 59*time.Second, "不到 1 小时"},
		{time.Hour, "1 小时"},
		{47*time.Hour + 59*time.Minute, "47 小时"},
		{48 * time.Hour, "2 天"},
		{99*24*time.Hour + time.Hour, "99 天"},
		{-90 * time.Minute, "1 小时"},
	} {
		if got := queueDur(tc.d); got != tc.want {
			t.Errorf("queueDur(%v) = %q，期望 %q", tc.d, got, tc.want)
		}
	}
}

// 分段表与常量必须一致：界面按这个顺序展示，漏一个分段就会有任务在队列视图里消失。
func TestQueueSegsCoverEverySegmentOnce(t *testing.T) {
	want := map[string]bool{
		QueueSegNow: true, QueueSegWaitUser: true, QueueSegNext: true, QueueSegQueued: true,
		QueueSegBlocked: true, QueueSegLater: true, QueueSegShelved: true, QueueSegRecent: true,
	}
	if len(QueueSegs) != len(want) {
		t.Fatalf("QueueSegs 有 %d 项，期望 %d 项", len(QueueSegs), len(want))
	}
	for _, s := range QueueSegs {
		if !want[s] {
			t.Errorf("QueueSegs 里有意外的分段 %q", s)
		}
		delete(want, s)
	}
	if len(want) != 0 {
		t.Errorf("QueueSegs 漏了：%v", want)
	}
}
