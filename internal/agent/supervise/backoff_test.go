package supervise

import (
	"testing"
	"time"
)

func seq(b *Backoff, ranFor time.Duration, n int) []time.Duration {
	out := make([]time.Duration, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, b.Next(ranFor))
	}
	return out
}

func sameDurations(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestBackoffDoublesUpToMax(t *testing.T) {
	b := Backoff{Min: time.Second, Max: 8 * time.Second, Stable: time.Minute}
	got := seq(&b, 2*time.Second, 6)
	want := []time.Duration{1, 2, 4, 8, 8, 8}
	for i := range want {
		want[i] *= time.Second
	}
	if !sameDurations(got, want) {
		t.Fatalf("退避序列不对：%v，应为 %v", got, want)
	}
}

func TestBackoffResetsAfterStableRun(t *testing.T) {
	b := Backoff{Min: time.Second, Max: 30 * time.Second, Stable: time.Minute}
	seq(&b, time.Second, 4) // 1 2 4 8
	// 只差一点没跑满「稳定」时长：继续翻倍。
	if got := b.Next(time.Minute - time.Nanosecond); got != 16*time.Second {
		t.Fatalf("没跑满稳定时长应继续翻倍，得到 %v", got)
	}
	// 恰好跑满：清零，从最小值重来。
	if got := b.Next(time.Minute); got != time.Second {
		t.Fatalf("跑满稳定时长应清零，得到 %v", got)
	}
	if got := b.Next(time.Second); got != 2*time.Second {
		t.Fatalf("清零之后应重新翻倍，得到 %v", got)
	}
}

func TestBackoffResetMethod(t *testing.T) {
	b := Backoff{Min: time.Second, Max: time.Minute}
	seq(&b, 0, 3)
	b.Reset()
	if got := b.Next(0); got != time.Second {
		t.Fatalf("Reset 之后应回到最小值，得到 %v", got)
	}
}

func TestBackoffZeroValueUsesDefaults(t *testing.T) {
	var b Backoff
	got := seq(&b, 0, 8)
	want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60}
	for i := range want {
		want[i] *= time.Second
	}
	if !sameDurations(got, want) {
		t.Fatalf("零值应按默认参数（1 秒起、翻倍、最长 60 秒）：%v，应为 %v", got, want)
	}
	if got := b.Next(DefaultBackoffStable); got != DefaultBackoffMin {
		t.Fatalf("默认的稳定时长是 %v，跑满应清零，得到 %v", DefaultBackoffStable, got)
	}
}

func TestBackoffDegenerateBounds(t *testing.T) {
	// 最大值比最小值还小：最大值退回默认上限（60 秒）。
	b := Backoff{Min: 10 * time.Second, Max: 5 * time.Second}
	got := seq(&b, 0, 5)
	want := []time.Duration{10, 20, 40, 60, 60}
	for i := range want {
		want[i] *= time.Second
	}
	if !sameDurations(got, want) {
		t.Fatalf("最大值小于最小值时：%v，应为 %v", got, want)
	}
	// 最小值比默认上限还大：不能被默认上限压低。
	b = Backoff{Min: 5 * time.Minute}
	if got := seq(&b, 0, 3); !sameDurations(got, []time.Duration{5 * time.Minute, 5 * time.Minute, 5 * time.Minute}) {
		t.Fatalf("最小值大于默认上限时应恒为最小值：%v", got)
	}
	// 负数、零一律按未设置处理。
	b = Backoff{Min: -time.Second, Max: -time.Second, Stable: -time.Second}
	if got := b.Next(0); got != DefaultBackoffMin {
		t.Fatalf("负数应按默认处理，得到 %v", got)
	}
}
