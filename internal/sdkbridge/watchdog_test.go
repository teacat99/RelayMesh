package sdkbridge

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemWatchBreachFiresOnce(t *testing.T) {
	var samples, calls atomic.Int64
	breached := make(chan int64, 4)
	w := &MemWatch{
		PGID: 1, LimitKB: 1000, Every: 10 * time.Millisecond,
		Sample:   func(int) (int64, bool) { return samples.Add(1) * 400, true }, // 400, 800, 1200, ...
		OnBreach: func(kb int64) { calls.Add(1); breached <- kb },
	}
	if !w.Start(context.Background()) {
		t.Fatal("Sample 可用时 Start 应该返回 true")
	}
	select {
	case kb := <-breached:
		if kb != 1200 {
			t.Errorf("第一次越线应该是第 3 次采样的 1200，得到 %d", kb)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("没有触发 OnBreach")
	}
	atBreach := samples.Load()
	time.Sleep(100 * time.Millisecond)
	w.Stop()
	if calls.Load() != 1 {
		t.Errorf("OnBreach 只能触发一次：%d", calls.Load())
	}
	if got := samples.Load(); got != atBreach {
		t.Errorf("越线之后看门狗应该收工、不再采样：越线时共采 %d 次，之后又到 %d 次", atBreach, got)
	}
	if w.PeakKB() < 1200 {
		t.Errorf("峰值应该至少是 1200：%d", w.PeakKB())
	}
}

func TestMemWatchExactlyAtLimitIsNotABreach(t *testing.T) {
	var calls atomic.Int64
	w := &MemWatch{PGID: 1, LimitKB: 1000, OnBreach: func(int64) { calls.Add(1) }}
	if w.check(1000) || calls.Load() != 0 {
		t.Errorf("恰好等于上限不算超限（上限是允许的最大值）")
	}
	if !w.check(1001) || calls.Load() != 1 {
		t.Errorf("超过上限 1 KB 就算超限")
	}
}

func TestMemWatchBreachOnFirstSample(t *testing.T) {
	var calls atomic.Int64
	w := &MemWatch{PGID: 1, LimitKB: 100, Sample: func(int) (int64, bool) { return 500, true }, OnBreach: func(int64) { calls.Add(1) }}
	if !w.Start(context.Background()) {
		t.Fatal("Start 应该返回 true")
	}
	if calls.Load() != 1 {
		t.Errorf("第一次采样就越线时，OnBreach 应该在 Start 返回前触发：%d", calls.Load())
	}
	w.Stop()
	w.Stop() // 可重复
}

func TestMemWatchUnsupportedPlatform(t *testing.T) {
	w := &MemWatch{PGID: 1, LimitKB: 100, Sample: func(int) (int64, bool) { return 0, false }, OnBreach: func(int64) { t.Error("不该触发") }}
	if w.Start(context.Background()) {
		t.Fatal("采不了样时 Start 应该返回 false")
	}
	w.Stop() // 没启动过也安全
}

func TestMemWatchWithoutLimitOnlyRecordsPeak(t *testing.T) {
	var n atomic.Int64
	w := &MemWatch{
		PGID: 1, LimitKB: 0, Every: 5 * time.Millisecond,
		// 先升后降：峰值不能随之下降。
		Sample:   func(int) (int64, bool) { return []int64{100, 900, 300, 200}[min(n.Add(1)-1, 3)], true },
		OnBreach: func(int64) { t.Error("没有上限时不该触发 OnBreach") },
	}
	w.Start(context.Background())
	time.Sleep(120 * time.Millisecond)
	w.Stop()
	if w.PeakKB() != 900 {
		t.Errorf("峰值应该是 900：%d", w.PeakKB())
	}
}

func TestMemWatchStopsWhenSamplingFails(t *testing.T) {
	var n atomic.Int64
	w := &MemWatch{PGID: 1, Every: 5 * time.Millisecond, Sample: func(int) (int64, bool) { return 10, n.Add(1) <= 2 }}
	w.Start(context.Background())
	done := make(chan struct{})
	go func() { w.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("采样失败后协程应该退出，Stop 才不会卡住")
	}
}

func TestMemWatchContextCancelStopsIt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var n atomic.Int64
	w := &MemWatch{PGID: 1, Every: 5 * time.Millisecond, Sample: func(int) (int64, bool) { n.Add(1); return 1, true }}
	w.Start(ctx)
	cancel()
	w.Stop()
	after := n.Load()
	time.Sleep(60 * time.Millisecond)
	if n.Load() != after {
		t.Error("上下文取消后不应再采样")
	}
}
