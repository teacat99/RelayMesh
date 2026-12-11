//go:build unix

package sdkbridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// 并发槽（用户约束 4：多线程时内存不出问题）：状态目录下 slots/slot-<n>.lock，flock 独占，同时最多 max 个垫片在跑。
// flock 随进程退出由内核自动释放，所以崩溃、被 kill -9 都不会留下死锁；文件描述符是 close-on-exec，桥拿不到它。

const slotPollInterval = 400 * time.Millisecond

// AcquireSlot 抢一个并发名额。max <= 0 表示不限制。满了就排队（轮询重试），直到 ctx 结束或等够 wait（wait <= 0 不限时）：
// 超时返回 ErrQueueTimeout。onWait 在第一次发现满了的时候调用一次，让调用方告诉用户在排队。
// 返回的 release 可以重复调用。
func AcquireSlot(ctx context.Context, dir string, max int, wait time.Duration, onWait func(max int)) (func(), error) {
	if max <= 0 {
		return func() {}, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("sdkbridge: 建并发槽目录失败：%w", err)
	}
	var deadline time.Time
	if wait > 0 {
		deadline = time.Now().Add(wait)
	}
	notified := false
	for {
		if f := tryLockAny(dir, max); f != nil {
			var once sync.Once
			return func() { once.Do(func() { _ = f.Close() }) }, nil // 关闭描述符即释放 flock
		}
		if !notified {
			notified = true
			if onWait != nil {
				onWait(max)
			}
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return nil, fmt.Errorf("%w（已等 %s，同时最多 %d 个）", ErrQueueTimeout, wait.Round(time.Second), max)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(slotPollInterval):
		}
	}
}

// tryLockAny 依次尝试 max 个槽，抢到一个就返回持有它的文件（调用方关闭即释放）。
func tryLockAny(dir string, max int) *os.File {
	for i := 0; i < max; i++ {
		f, err := os.OpenFile(filepath.Join(dir, "slot-"+strconv.Itoa(i)+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			continue
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = f.Close()
			continue
		}
		_ = f.Truncate(0)
		_, _ = f.WriteString(strconv.Itoa(os.Getpid()) + "\n") // 仅供排查：谁占着这个槽
		return f
	}
	return nil
}

// SlotsInUse 数一数 dir 下 slot-0 … slot-(max-1) 里有几个正被别的垫片占着：对每个槽文件试一次非阻塞 flock，抢到就立刻放掉。
// 探测的瞬间这个槽会对别人「忙」一下（微秒级；排队的一方本来就在轮询重试），所以无碍。目录或文件不存在算空闲。
// max <= 0（不限并发）没有槽可数，返回 -1。
func SlotsInUse(dir string, max int) int {
	if max <= 0 {
		return -1
	}
	used := 0
	for i := 0; i < max; i++ {
		f, err := os.OpenFile(filepath.Join(dir, "slot-"+strconv.Itoa(i)+".lock"), os.O_RDWR, 0)
		if err != nil {
			continue // 不存在 = 从没被用过
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			used++
		} else {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		}
		_ = f.Close()
	}
	return used
}
