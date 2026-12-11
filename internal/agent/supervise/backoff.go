package supervise

import "time"

// 退避的默认参数：第一次崩溃 1 秒后拉起，之后每次翻倍，最长 60 秒；子进程连续跑满 60 秒就算「稳定」，下次崩溃重新从 1 秒算起。
// 这样「马上又崩」不会把机器拖成每秒一次的重启风暴，而偶发的一次崩溃也不会让下一次拉起等很久。
const (
	DefaultBackoffMin    = time.Second
	DefaultBackoffMax    = 60 * time.Second
	DefaultBackoffStable = 60 * time.Second
)

// Backoff 计算子进程退出之后到下一次拉起之前要等多久。零值可用（按默认参数）。
type Backoff struct {
	Min, Max, Stable time.Duration
	cur              time.Duration
}

func (b *Backoff) bounds() (min, max, stable time.Duration) {
	min, max, stable = b.Min, b.Max, b.Stable
	if min <= 0 {
		min = DefaultBackoffMin
	}
	if max < min {
		max = DefaultBackoffMax
		if max < min {
			max = min
		}
	}
	if stable <= 0 {
		stable = DefaultBackoffStable
	}
	return min, max, stable
}

// Next 返回这次要等多久。ranFor 是刚退出的那个子进程运行了多久：跑满「稳定」时长就把退避清零。
func (b *Backoff) Next(ranFor time.Duration) time.Duration {
	min, max, stable := b.bounds()
	if ranFor >= stable {
		b.cur = 0
	}
	switch {
	case b.cur <= 0:
		b.cur = min
	case b.cur >= max:
		b.cur = max
	default:
		b.cur *= 2
		if b.cur > max {
			b.cur = max
		}
	}
	return b.cur
}

// Reset 清零退避（用户明确要求「重启」时用：不该让他等上一轮崩溃留下的退避）。
func (b *Backoff) Reset() { b.cur = 0 }
