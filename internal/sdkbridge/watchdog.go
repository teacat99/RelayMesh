package sdkbridge

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// MemWatch 是内存看门狗（用户约束 4）：周期性采样桥的进程组（桥及其所有子进程）的常驻内存，
// 超过上限就调用 OnBreach（只调用一次）。同时记录峰值，运行结束时写进诊断，给「每个项目一个桥」的内存评估提供实测数据。
type MemWatch struct {
	// PGID 是桥的进程组号（= 桥的 pid，启动时 Setpgid）。
	PGID int
	// LimitKB 是上限（KB）；<= 0 表示只记录峰值、不设上限。
	LimitKB int64
	// Every 是采样间隔；0 = 3 秒。
	Every time.Duration
	// Sample 返回进程组的常驻内存（KB）；ok=false 表示本平台没法采样。nil = 用 groupRSSKB。
	Sample func(pgid int) (kb int64, ok bool)
	// OnBreach 在超限时调用一次（在看门狗的协程里，不要阻塞）。
	OnBreach func(rssKB int64)

	peak   atomic.Int64
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// PeakKB 返回观察到的峰值（KB）。
func (w *MemWatch) PeakKB() int64 { return w.peak.Load() }

func (w *MemWatch) sample() (int64, bool) {
	if w.Sample != nil {
		return w.Sample(w.PGID)
	}
	return groupRSSKB(w.PGID)
}

// Start 启动看门狗。先同步采一次：本平台采不了就返回 false（不启动协程），调用方在诊断里写明「内存看门狗不可用」。
func (w *MemWatch) Start(ctx context.Context) (supported bool) {
	first, ok := w.sample()
	if !ok {
		return false
	}
	w.record(first)
	every := w.Every
	if every <= 0 {
		every = 3 * time.Second
	}
	ctx, w.cancel = context.WithCancel(ctx)
	w.done = make(chan struct{})
	if w.check(first) {
		close(w.done)
		return true
	}
	go func() {
		defer close(w.done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				kb, ok := w.sample()
				if !ok {
					return
				}
				w.record(kb)
				if w.check(kb) {
					return
				}
			}
		}
	}()
	return true
}

func (w *MemWatch) record(kb int64) {
	for {
		cur := w.peak.Load()
		if kb <= cur || w.peak.CompareAndSwap(cur, kb) {
			return
		}
	}
}

// check 超限时触发 OnBreach 并返回 true（只触发一次）。
func (w *MemWatch) check(kb int64) bool {
	if w.LimitKB <= 0 || kb <= w.LimitKB {
		return false
	}
	w.once.Do(func() {
		if w.OnBreach != nil {
			w.OnBreach(kb)
		}
	})
	return true
}

// Stop 停掉看门狗并等协程退出；可重复调用，没启动过也安全。
func (w *MemWatch) Stop() {
	if w.cancel != nil {
		w.cancel()
	}
	if w.done != nil {
		<-w.done
	}
}
