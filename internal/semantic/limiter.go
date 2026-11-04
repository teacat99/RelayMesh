package semantic

import (
	"container/list"
	"sync"
	"time"
)

// bucket 是令牌桶：容量 = 每分钟额度（允许一次满额突发），按每秒 perMinute/60 补充。
// reserve 用「预支」模型：先扣、可以欠账，返回需要等多久才算还清；tryTake 不欠账。
type bucket struct {
	mu     sync.Mutex
	cap    float64
	perSec float64
	tokens float64
	last   time.Time
	now    func() time.Time
}

func newBucket(perMinute int, now func() time.Time) *bucket {
	if perMinute < 1 {
		perMinute = 1
	}
	if now == nil {
		now = time.Now
	}
	return &bucket{cap: float64(perMinute), perSec: float64(perMinute) / 60, tokens: float64(perMinute), last: now(), now: now}
}

// setPerMinute 改每分钟额度，立即生效（#303 C：设置页调了「智能体检索额度」里的合计，查询向量外发的限速跟着走）。
// 先按旧速率结算到现在；调大时把多出来的容量立刻补成可用令牌（刚调大就该马上能用），调小时把现有令牌压到新容量以内。
// reserve 预支欠下的账（tokens 为负）不动。
func (b *bucket) setPerMinute(perMinute int) {
	if perMinute < 1 {
		perMinute = 1
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refillLocked()
	newCap := float64(perMinute)
	if newCap > b.cap {
		b.tokens += newCap - b.cap
	}
	b.cap = newCap
	b.perSec = newCap / 60
	if b.tokens > b.cap {
		b.tokens = b.cap
	}
}

// perMinute 是当前的每分钟额度。
func (b *bucket) perMinute() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return int(b.cap)
}

func (b *bucket) refillLocked() {
	t := b.now()
	if dt := t.Sub(b.last).Seconds(); dt > 0 {
		b.tokens += dt * b.perSec
		if b.tokens > b.cap {
			b.tokens = b.cap
		}
	}
	b.last = t
}

// reserve 预支 n 个令牌，返回调用方应当等待的时间（0 = 立即可用）。
func (b *bucket) reserve(n int) time.Duration {
	if n <= 0 {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refillLocked()
	b.tokens -= float64(n)
	if b.tokens >= 0 {
		return 0
	}
	return time.Duration(-b.tokens / b.perSec * float64(time.Second))
}

// tryTake 只在够用时才扣，不够就不扣并返回 false。
func (b *bucket) tryTake(n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refillLocked()
	if b.tokens < float64(n) {
		return false
	}
	b.tokens -= float64(n)
	return true
}

// vecCache 是查询向量的 LRU 缓存（定长、带过期）：同一个查询在输入框里反复出现不会反复外发。
type vecCache struct {
	mu  sync.Mutex
	max int
	ttl time.Duration
	now func() time.Time
	ll  *list.List
	m   map[string]*list.Element
}

type vecCacheItem struct {
	key  string
	vec  []float32
	born time.Time
}

func newVecCache(max int, ttl time.Duration, now func() time.Time) *vecCache {
	if now == nil {
		now = time.Now
	}
	return &vecCache{max: max, ttl: ttl, now: now, ll: list.New(), m: map[string]*list.Element{}}
}

func (c *vecCache) get(key string) ([]float32, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.m[key]
	if !ok {
		return nil, false
	}
	it := el.Value.(*vecCacheItem)
	if c.now().Sub(it.born) > c.ttl {
		c.ll.Remove(el)
		delete(c.m, key)
		return nil, false
	}
	c.ll.MoveToFront(el)
	return it.vec, true
}

func (c *vecCache) put(key string, vec []float32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.m[key]; ok {
		it := el.Value.(*vecCacheItem)
		it.vec, it.born = vec, c.now()
		c.ll.MoveToFront(el)
		return
	}
	c.m[key] = c.ll.PushFront(&vecCacheItem{key: key, vec: vec, born: c.now()})
	for c.ll.Len() > c.max {
		last := c.ll.Back()
		c.ll.Remove(last)
		delete(c.m, last.Value.(*vecCacheItem).key)
	}
}

func (c *vecCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ll.Init()
	c.m = map[string]*list.Element{}
}

func (c *vecCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}
