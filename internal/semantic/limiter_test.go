package semantic

import (
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func TestBucketAllowsABurstThenRefillsOverTime(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	b := newBucket(60, clk.now) // 每秒 1 个，容量 60
	if !b.tryTake(60) {
		t.Fatal("满桶应允许一次满额突发")
	}
	if b.tryTake(1) {
		t.Fatal("用完之后不该再给")
	}
	clk.advance(3 * time.Second)
	if !b.tryTake(3) || b.tryTake(1) {
		t.Fatal("3 秒应补 3 个，不多不少")
	}
	clk.advance(10 * time.Minute)
	if !b.tryTake(60) || b.tryTake(1) {
		t.Fatal("补充不能超过容量")
	}
}

// 每分钟额度可以在运行中改（#303 C）：调大立刻多出名额、补充速度跟着变；调小把现有令牌压到新容量以内；0 / 负数当 1。
func TestBucketSetPerMinuteTopsUpOnRaiseAndClampsOnLower(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	b := newBucket(10, clk.now)
	if !b.tryTake(10) || b.tryTake(1) {
		t.Fatal("先把 10 个用完")
	}
	b.setPerMinute(30) // 容量 10 → 30：多出的 20 个立刻可用
	if got := b.perMinute(); got != 30 {
		t.Fatalf("额度应是 30：%d", got)
	}
	if !b.tryTake(20) || b.tryTake(1) {
		t.Fatal("调大后应立刻多出 20 个（不多不少）")
	}
	clk.advance(10 * time.Second) // 新速率每秒 0.5 个：10 秒补 5 个
	if !b.tryTake(5) || b.tryTake(1) {
		t.Fatal("调大后补充速度应是每秒 0.5 个")
	}
	clk.advance(10 * time.Minute) // 补满到 30
	b.setPerMinute(6)             // 调小：令牌压到 6，速率每秒 0.1 个
	if !b.tryTake(6) || b.tryTake(1) {
		t.Fatal("调小后现有令牌应压到新容量 6 以内")
	}
	clk.advance(10 * time.Second)
	if !b.tryTake(1) || b.tryTake(1) {
		t.Fatal("调小后补充速度应是每秒 0.1 个：10 秒补 1 个")
	}
	b.setPerMinute(0)
	if got := b.perMinute(); got != 1 {
		t.Fatalf("0 应按 1 处理：%d", got)
	}
	b.setPerMinute(-5)
	if got := b.perMinute(); got != 1 {
		t.Fatalf("负数应按 1 处理：%d", got)
	}
}

// 预支欠下的账（tokens 为负）在改额度时不被抹掉。
func TestBucketSetPerMinuteKeepsDebt(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	b := newBucket(60, clk.now)
	b.reserve(60)
	if d := b.reserve(10); d != 10*time.Second {
		t.Fatalf("欠 10 个应等 10 秒：%v", d)
	}
	b.setPerMinute(120) // 容量 +60 补进来，但欠的 10 个仍在：净额 50
	if !b.tryTake(50) || b.tryTake(1) {
		t.Fatal("调大后欠账应先抵扣：净可用 50 个")
	}
}

func TestBucketTryTakeDoesNotGoIntoDebt(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	b := newBucket(10, clk.now)
	if b.tryTake(11) {
		t.Fatal("超过容量的一次性请求不该成功")
	}
	if !b.tryTake(10) {
		t.Fatal("失败的 tryTake 不该扣掉令牌")
	}
}

func TestBucketReserveReturnsTheWaitToRepayDebt(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	b := newBucket(60, clk.now) // 每秒 1 个
	if d := b.reserve(60); d != 0 {
		t.Fatalf("容量之内不用等：%v", d)
	}
	if d := b.reserve(5); d != 5*time.Second {
		t.Fatalf("欠 5 个应等 5 秒：%v", d)
	}
	if d := b.reserve(0); d != 0 {
		t.Fatalf("0 个不用等：%v", d)
	}
	clk.advance(10 * time.Second) // 欠的 5 个还清，再多 5 个
	if d := b.reserve(5); d != 0 {
		t.Fatalf("还清之后应可用：%v", d)
	}
}

func TestVecCacheEvictsLeastRecentlyUsedAndExpires(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	c := newVecCache(2, time.Minute, clk.now)
	c.put("a", []float32{1})
	c.put("b", []float32{2})
	if _, ok := c.get("a"); !ok { // a 变成最近使用
		t.Fatal("a 应在缓存里")
	}
	c.put("c", []float32{3}) // 挤掉最久没用的 b
	if _, ok := c.get("b"); ok {
		t.Fatal("b 应已被挤出")
	}
	if _, ok := c.get("a"); !ok {
		t.Fatal("a 不该被挤出")
	}
	if c.len() != 2 {
		t.Fatalf("容量应守住：%d", c.len())
	}
	clk.advance(61 * time.Second)
	if _, ok := c.get("a"); ok {
		t.Fatal("过期之后不该再命中")
	}
	c.put("d", []float32{4})
	c.clear()
	if _, ok := c.get("d"); ok || c.len() != 0 {
		t.Fatal("clear 之后应为空")
	}
}

func TestVecCachePutRefreshesAnExistingKey(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	c := newVecCache(2, time.Minute, clk.now)
	c.put("a", []float32{1})
	clk.advance(50 * time.Second)
	c.put("a", []float32{9}) // 重新写入会刷新寿命
	clk.advance(50 * time.Second)
	v, ok := c.get("a")
	if !ok || v[0] != 9 {
		t.Fatalf("应命中新值：%v %v", v, ok)
	}
	if c.len() != 1 {
		t.Fatalf("同一个 key 不该重复占位：%d", c.len())
	}
}
