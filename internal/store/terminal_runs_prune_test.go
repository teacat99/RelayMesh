package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 手动清理模型运行记录（#363 第一步）：先预览、带着预览结果确认，预览与删除用同一个条件；
// 数据在预览之后变了就整笔回滚、一条不删。

// seedPruneRuns 建一组固定的记录：3 条早已结束（40 / 35 / 31 天前）、1 条刚结束、1 条运行中、1 条待批准。
// 运行中与待批准的创建时间也是很久以前——它们不能因为「老」而被清理。
func seedPruneRuns(t *testing.T, st *Store, now time.Time) {
	t.Helper()
	ctx := context.Background()
	ended := func(id string, ago time.Duration) {
		r := sampleRun(id, "t", "h", model.RunSucceeded)
		at := now.Add(-ago)
		r.EndedAt = &at
		r.CreatedAt = at.Add(-time.Minute)
		if err := st.CreateTerminalRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	ended("o40", 40*24*time.Hour)
	ended("o35", 35*24*time.Hour)
	ended("o31", 31*24*time.Hour)
	ended("fresh", time.Hour)
	for _, c := range []struct{ id, state string }{{"act", model.RunRunning}, {"wait", model.RunAwaitingApproval}} {
		r := sampleRun(c.id, "t", "h", c.state)
		r.CreatedAt = now.Add(-90 * 24 * time.Hour)
		if err := st.CreateTerminalRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
}

func runCount(t *testing.T, st *Store) int {
	t.Helper()
	runs, err := st.ListTerminalRuns(context.Background(), RunFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return len(runs)
}

func TestPreviewPruneTerminalRunsCountsExactlyWhatPruneWouldDeleteAndChangesNothing(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	now := time.Now()
	seedPruneRuns(t, st, now)
	cutoff := now.Add(-30 * 24 * time.Hour)

	v, err := st.PreviewPruneTerminalRuns(ctx, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if v.Count != 3 || v.Sealed != 0 {
		t.Fatalf("应有 3 条早已结束的、0 条加密: %+v", v)
	}
	if v.Oldest == nil || v.Newest == nil {
		t.Fatalf("有记录时应带最早与最晚时间: %+v", v)
	}
	if d := v.Oldest.Sub(now.Add(-40 * 24 * time.Hour)).Abs(); d > time.Second {
		t.Fatalf("最早一条应是 40 天前，差 %v", d)
	}
	if d := v.Newest.Sub(now.Add(-31 * 24 * time.Hour)).Abs(); d > time.Second {
		t.Fatalf("最晚一条应是 31 天前，差 %v", d)
	}
	if n := runCount(t, st); n != 6 {
		t.Fatalf("预览不应删除任何记录: %d", n)
	}
	// 预览的数就是 PruneTerminalRuns 实际删掉的数。
	n, err := st.PruneTerminalRuns(ctx, cutoff)
	if err != nil || n != v.Count {
		t.Fatalf("预览 %d 条，实际删 %d 条 err=%v", v.Count, n, err)
	}
}

func TestPreviewPruneTerminalRunsEmptyAndBoundary(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if v, err := st.PreviewPruneTerminalRuns(ctx, time.Now()); err != nil || v.Count != 0 || v.Oldest != nil || v.Newest != nil {
		t.Fatalf("空库的预览应是 0 且没有时间: %+v %v", v, err)
	}
	now := time.Now()
	seedPruneRuns(t, st, now)
	// 截止时间早于所有已结束记录：没有东西可清。
	if v, err := st.PreviewPruneTerminalRuns(ctx, now.Add(-100*24*time.Hour)); err != nil || v.Count != 0 {
		t.Fatalf("截止时间很早应是 0: %+v %v", v, err)
	}
	// 截止时间落在「早已结束」与「刚结束」之间：只数前者，运行中与待批准的永远不数。
	if v, err := st.PreviewPruneTerminalRuns(ctx, now); err != nil || v.Count != 4 {
		t.Fatalf("截止到现在应数到 4 条已结束的（3 条早已结束 + 1 条刚结束）: %+v %v", v, err)
	}
}

func TestPreviewPruneTerminalRunsCountsSealedRows(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	st.SetRunTextCrypto(testKeeper(t, true, nil))
	now := time.Now()
	mk := func(id string, ago time.Duration) {
		r := fullRun(id)
		at := now.Add(-ago)
		r.State, r.EndedAt = model.RunSucceeded, &at
		if err := st.CreateTerminalRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	mk("s1", 50*24*time.Hour)
	mk("s2", 45*24*time.Hour)
	// 关掉开关之后新写入的是明文（旧密文照样读得出）：预览要把两种分开数。
	st.SetRunTextCrypto(testKeeper(t, false, nil))
	mk("p1", 40*24*time.Hour)

	v, err := st.PreviewPruneTerminalRuns(ctx, now.Add(-30*24*time.Hour))
	if err != nil || v.Count != 3 {
		t.Fatalf("应有 3 条: %+v %v", v, err)
	}
	if v.Sealed != 2 {
		t.Fatalf("其中 2 条是加密写入的: %+v", v)
	}
}

func TestPruneTerminalRunsExpectDeletesOnlyWhenPreviewStillMatches(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	now := time.Now()
	seedPruneRuns(t, st, now)
	cutoff := now.Add(-30 * 24 * time.Hour)

	v, err := st.PreviewPruneTerminalRuns(ctx, cutoff)
	if err != nil || v.Count != 3 {
		t.Fatalf("预览: %+v %v", v, err)
	}
	n, err := st.PruneTerminalRunsExpect(ctx, cutoff, v.Count)
	if err != nil || n != 3 {
		t.Fatalf("预览一致时应删 3 条: %d %v", n, err)
	}
	left, _ := st.ListTerminalRuns(ctx, RunFilter{Limit: 100})
	ids := map[string]bool{}
	for _, r := range left {
		ids[r.RunID] = true
	}
	for _, want := range []string{"fresh", "act", "wait"} {
		if !ids[want] {
			t.Errorf("%s 不该被清理: %v", want, ids)
		}
	}
	if len(ids) != 3 {
		t.Errorf("应只剩 3 条: %v", ids)
	}
	// 再来一次：已经没有东西可清，预览数 0 也一致。
	if n, err := st.PruneTerminalRunsExpect(ctx, cutoff, 0); err != nil || n != 0 {
		t.Fatalf("没有可清理的记录时，期望 0 条应成功且不删: %d %v", n, err)
	}
}

func TestPruneTerminalRunsExpectRollsBackWhenDataChangedSincePreview(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	now := time.Now()
	seedPruneRuns(t, st, now)
	cutoff := now.Add(-30 * 24 * time.Hour)

	v, _ := st.PreviewPruneTerminalRuns(ctx, cutoff)
	if v.Count != 3 {
		t.Fatalf("预览: %+v", v)
	}
	// 预览之后又有一条运行结束，落在清理范围里（模拟「预览与确认之间有数据变化」）。
	r := sampleRun("late", "t", "h", model.RunSucceeded)
	at := now.Add(-33 * 24 * time.Hour)
	r.EndedAt = &at
	if err := st.CreateTerminalRun(ctx, r); err != nil {
		t.Fatal(err)
	}

	before := runCount(t, st)
	n, err := st.PruneTerminalRunsExpect(ctx, cutoff, v.Count)
	var changed *RunPruneChangedError
	if !errors.As(err, &changed) || changed.Count != 4 || n != 0 {
		t.Fatalf("应返回「数据变了」且带当前条数 4: n=%d err=%v", n, err)
	}
	if after := runCount(t, st); after != before {
		t.Fatalf("回滚后一条都不该少: %d → %d", before, after)
	}
	// 带着新的预览结果重试就能成功。
	if n, err := st.PruneTerminalRunsExpect(ctx, cutoff, 4); err != nil || n != 4 {
		t.Fatalf("按新条数确认应成功: %d %v", n, err)
	}
	// 期望比实际多也一样拒绝（不是只防「多删」）。
	if _, err := st.PruneTerminalRunsExpect(ctx, now.Add(-100*24*time.Hour), 2); !errors.As(err, &changed) || changed.Count != 0 {
		t.Fatalf("期望 2 条但实际 0 条应拒绝: %v", err)
	}
}

func TestPruneTerminalRunsExpectNeverTouchesUnfinishedRuns(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	now := time.Now()
	seedPruneRuns(t, st, now)
	// 截止时间放到未来：已结束的全清，运行中与待批准的仍然不动。
	future := now.Add(24 * time.Hour)
	v, _ := st.PreviewPruneTerminalRuns(ctx, future)
	if v.Count != 4 {
		t.Fatalf("预览应只数已结束的 4 条: %+v", v)
	}
	if n, err := st.PruneTerminalRunsExpect(ctx, future, v.Count); err != nil || n != 4 {
		t.Fatalf("清理: %d %v", n, err)
	}
	left, _ := st.ListTerminalRuns(ctx, RunFilter{Limit: 100})
	if len(left) != 2 {
		t.Fatalf("运行中与待批准的两条必须还在: %+v", left)
	}
}

// 截止时间是「严格早于」：恰好在截止时间结束的那条不算（与每天的定时清理 PruneTerminalRuns 同一个口径），早一秒的才算。
// 预览与确认删除都要守这个边界，否则「预览 N 条」与「实际删 N 条」在边界上会差一条。
func TestPruneBoundaryIsStrictlyBeforeTheCutoffForPreviewAndDelete(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	cutoff := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	mk := func(id string, at time.Time) {
		r := sampleRun(id, "t", "h", model.RunSucceeded)
		r.EndedAt = &at
		r.CreatedAt = at.Add(-time.Minute)
		if err := st.CreateTerminalRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	mk("before", cutoff.Add(-time.Second))
	mk("exact", cutoff)
	mk("after", cutoff.Add(time.Second))

	v, err := st.PreviewPruneTerminalRuns(ctx, cutoff)
	if err != nil || v.Count != 1 {
		t.Fatalf("恰好在截止时间结束的不算，只数早一秒的那条: %+v %v", v, err)
	}
	if n, err := st.PruneTerminalRunsExpect(ctx, cutoff, 1); err != nil || n != 1 {
		t.Fatalf("确认删除也应只删早一秒的那条: %d %v", n, err)
	}
	left, _ := st.ListTerminalRuns(ctx, RunFilter{Limit: 100})
	ids := map[string]bool{}
	for _, r := range left {
		ids[r.RunID] = true
	}
	if len(ids) != 2 || !ids["exact"] || !ids["after"] {
		t.Fatalf("恰好在截止时间的与之后的都应保留: %v", ids)
	}
}

// 只有一条可清理的记录时，预览也要给出它是否加密、最早与最晚时间（两者相同）。
func TestPreviewPruneTerminalRunsSingleRowStillReportsSealedAndTimes(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	st.SetRunTextCrypto(testKeeper(t, true, nil))
	now := time.Now()
	r := fullRun("only")
	at := now.Add(-40 * 24 * time.Hour)
	r.State, r.EndedAt = model.RunSucceeded, &at
	if err := st.CreateTerminalRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	v, err := st.PreviewPruneTerminalRuns(ctx, now.Add(-30*24*time.Hour))
	if err != nil || v.Count != 1 {
		t.Fatalf("应有 1 条: %+v %v", v, err)
	}
	if v.Sealed != 1 {
		t.Fatalf("这一条是加密写入的: %+v", v)
	}
	if v.Oldest == nil || v.Newest == nil || !v.Oldest.Equal(*v.Newest) || v.Oldest.Sub(at).Abs() > time.Second {
		t.Fatalf("只有一条时最早与最晚应是同一个时间: %+v", v)
	}
}
