package mcp

import (
	"strconv"
	"sync"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// search 工具的限流（#274）。
//
// 两种检索的成本差得很远，所以限额也分开（下面是出厂默认值，用户可以在「设置 → 搜索 → 智能体检索额度」里改，#303 C）：
//   - 全文：只读本机的索引，没有外发，每个令牌每分钟 60 次，足够一个智能体在循环里反复查；
//   - 语义：每次未命中缓存的查询都会把查询词外发给嵌入服务（花钱、有延迟），每个令牌每分钟 6 次，
//     另有一条全体令牌共用的全局窗口（每分钟 30 次），防止一堆令牌各自「合规」地把额度刷穿。
//
// 额度的当前值由 handleSearch 在每次调用开头从设置里读出来、用 setLimits 换上，所以改了立即生效、不需要重启。
//
// 超限不是错误：工具返回 throttled 回执（带多久之后能再试），智能体可以改用全文或稍后再来。
// 窗口是滑动窗口（记录窗口内每次调用的时刻），不会出现「整点放行一批」的突发；被挡回的调用不占额度。
// 内存有界：每个窗口最多保存「限额」个时间戳；键（令牌）一分钟没动静就会被清掉，总数也有上限（V6）。
const (
	searchKeywordPerMinute        = store.DefaultAgentKeywordPerMinute
	searchSemanticPerMinute       = store.DefaultAgentSemanticPerMinute
	searchSemanticGlobalPerMinute = store.DefaultAgentSemanticGlobalPerMinute
	searchLimiterWindow           = time.Minute
	searchLimiterMaxKeys          = 2048
	searchLimiterOverflowKey      = "~overflow"
)

type searchLimitKind int

const (
	limitKeyword searchLimitKind = iota
	limitSemantic
)

// 限流命中的是哪一层，写进回执与审计。
const (
	throttleToken  = "token"
	throttleGlobal = "global"
)

type searchLimiter struct {
	mu  sync.Mutex
	now func() time.Time

	window                         time.Duration
	keywordMax, semanticMax, glMax int

	keyword   map[string][]time.Time
	semantic  map[string][]time.Time
	global    []time.Time
	lastSweep time.Time
}

func newSearchLimiter() *searchLimiter {
	return &searchLimiter{
		now: time.Now, window: searchLimiterWindow,
		keywordMax: searchKeywordPerMinute, semanticMax: searchSemanticPerMinute, glMax: searchSemanticGlobalPerMinute,
		keyword: map[string][]time.Time{}, semantic: map[string][]time.Time{},
	}
}

// setLimits 换上用户设置的额度（每次 search 调用开头调用一次；值没变就等于什么也没做）。已经记下的时间戳不动：
// 调大立刻多出名额；调小之后，窗口里已有的调用数可能已经超过新额度，新的调用会被挡到老的滑出窗口为止。
// 小于 1 的值不可能来自设置（存储层有范围校验），这里仍然忽略，免得一个坏值把限流变成「全拒」。
func (l *searchLimiter) setLimits(q store.AgentSearchQuota) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if q.KeywordPerMinute >= 1 {
		l.keywordMax = q.KeywordPerMinute
	}
	if q.SemanticPerMinute >= 1 {
		l.semanticMax = q.SemanticPerMinute
	}
	if q.SemanticGlobalPerMinute >= 1 {
		l.glMax = q.SemanticGlobalPerMinute
	}
}

// pruneWindow 去掉窗口之外的时间戳（原地复用底层数组）。
func pruneWindow(ts []time.Time, cutoff time.Time) []time.Time {
	i := 0
	for i < len(ts) && !ts[i].After(cutoff) {
		i++
	}
	if i == 0 {
		return ts
	}
	return append(ts[:0], ts[i:]...)
}

func retryIn(oldest, now time.Time, window time.Duration) time.Duration {
	d := oldest.Add(window).Sub(now)
	if d < time.Second {
		d = time.Second
	}
	return d
}

// sweepLocked 清掉已经没有任何有效时间戳的键；每个窗口最多做一次。
func (l *searchLimiter) sweepLocked(now time.Time) {
	if now.Sub(l.lastSweep) < l.window {
		return
	}
	l.lastSweep = now
	cutoff := now.Add(-l.window)
	for _, m := range []map[string][]time.Time{l.keyword, l.semantic} {
		for k, ts := range m {
			if ts = pruneWindow(ts, cutoff); len(ts) == 0 {
				delete(m, k)
			} else {
				m[k] = ts
			}
		}
	}
}

func (l *searchLimiter) keyFor(m map[string][]time.Time, key string) string {
	if _, ok := m[key]; ok || len(m) < searchLimiterMaxKeys {
		return key
	}
	return searchLimiterOverflowKey
}

// take 尝试占一个名额。允许时返回 ok；被挡回时 which 是命中的层（token / global），retryAfter 是最早能再试的等待时长。
// 被挡回的调用不占任何额度；语义调用要同时过令牌窗口与全局窗口，两个都有名额才会各占一个。
func (l *searchLimiter) take(kind searchLimitKind, key string) (ok bool, which string, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cutoff := now.Add(-l.window)
	l.sweepLocked(now)

	m, max := l.keyword, l.keywordMax
	if kind == limitSemantic {
		m, max = l.semantic, l.semanticMax
	}
	k := l.keyFor(m, key)
	ts := pruneWindow(m[k], cutoff)

	tokenFull := len(ts) >= max
	var globalFull bool
	if kind == limitSemantic {
		l.global = pruneWindow(l.global, cutoff)
		globalFull = len(l.global) >= l.glMax
	}
	if tokenFull || globalFull {
		var wait time.Duration
		switch {
		case tokenFull && globalFull:
			which = throttleToken
			wait = retryIn(ts[0], now, l.window)
			if g := retryIn(l.global[0], now, l.window); g > wait {
				wait, which = g, throttleGlobal
			}
		case tokenFull:
			which, wait = throttleToken, retryIn(ts[0], now, l.window)
		default:
			which, wait = throttleGlobal, retryIn(l.global[0], now, l.window)
		}
		if len(ts) == 0 {
			delete(m, k)
		} else {
			m[k] = ts
		}
		return false, which, wait
	}
	m[k] = append(ts, now)
	if kind == limitSemantic {
		l.global = append(l.global, now)
	}
	return true, "", 0
}

// limiterKeyFor 给一个调用方凭据算限流键：数据库凭据按编号，环境变量令牌 / 开放访问 / stdio 各自共用一个键。
// 不用令牌字符串本身：限流表里不该留着密钥。
func limiterKeyFor(c *CredentialContext) string {
	if c == nil {
		return "anon"
	}
	if c.CredentialID != 0 {
		return "cred:" + strconv.FormatUint(uint64(c.CredentialID), 10)
	}
	if c.Source != "" {
		return "src:" + c.Source
	}
	return "anon"
}
