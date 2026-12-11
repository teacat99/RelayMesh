import { beforeEach, describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { cacheStatsSnapshot, resetCacheStats } from './cacheStats'
import { createEpochCache, type EpochCache } from './epochCache'

/** 可控的时钟：测试里手动拨动，不依赖真实时间。 */
function makeClock(start = 1_000_000) {
  let t = start
  return { clock: () => t, advance: (ms: number) => (t += ms) }
}

function remember<V>(cache: EpochCache<V>, key: string, value: V): boolean {
  return cache.remember(key, value, cache.epoch(), cache.now())
}

describe('世代 + 有效期缓存（createEpochCache）', () => {
  it('记下之后在有效期内、世代没变就命中，取到的是同一份', () => {
    const { clock, advance } = makeClock()
    const cache = createEpochCache<{ n: number }>({ ttlMs: 60_000, max: 3, clock })
    const value = { n: 1 }
    assert.equal(cache.get('wf-a'), undefined)
    assert.equal(remember(cache, 'wf-a', value), true)
    advance(59_999)
    assert.equal(cache.get('wf-a'), value)
    advance(1)
    assert.equal(cache.get('wf-a'), value, '恰好等于有效期仍然命中')
  })

  it('超过有效期就失效，并顺手清掉（不占容量）', () => {
    const { clock, advance } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock })
    remember(cache, 'wf-a', 'A')
    advance(60_001)
    assert.equal(cache.get('wf-a'), undefined)
    assert.equal(cache.size(), 0)
  })

  it('有效期按「发起请求的时刻」算，而不是数据到达的时刻', () => {
    const { clock, advance } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock })
    const startedAt = cache.now()
    const startedEpoch = cache.epoch()
    advance(40_000) // 请求慢，40 秒后才回来
    assert.equal(cache.remember('wf-a', 'A', startedEpoch, startedAt), true)
    advance(20_001) // 距离发起已经 60.001 秒
    assert.equal(cache.get('wf-a'), undefined)
  })

  it('invalidate 之后所有旧缓存都作废；之后新记的照常命中', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock })
    remember(cache, 'wf-a', 'A')
    remember(cache, 'wf-b', 'B')
    cache.invalidate()
    assert.equal(cache.get('wf-a'), undefined)
    assert.equal(cache.get('wf-b'), undefined)
    assert.equal(remember(cache, 'wf-a', 'A2'), true)
    assert.equal(cache.get('wf-a'), 'A2')
    assert.equal(cache.get('wf-b'), undefined, '失效是全局的，不按键区分')
  })

  it('请求在途期间世代变了：回来的那一份不能当作最新的，不记', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock })
    const startedEpoch = cache.epoch()
    const startedAt = cache.now()
    cache.invalidate() // 请求发出后服务端又推来一个事件
    assert.equal(cache.remember('wf-a', '旧快照', startedEpoch, startedAt), false)
    assert.equal(cache.get('wf-a'), undefined)
    assert.equal(cache.size(), 0)
  })

  it('容量有限：挤掉最久没用到的；命中会把它标成最近用到的', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock })
    remember(cache, 'a', 'A')
    remember(cache, 'b', 'B')
    remember(cache, 'c', 'C')
    assert.equal(cache.get('a'), 'A') // a 变成最近用到的，最久没用的是 b
    remember(cache, 'd', 'D')
    assert.equal(cache.size(), 3)
    assert.equal(cache.get('b'), undefined, 'b 被挤掉')
    assert.equal(cache.get('a'), 'A')
    assert.equal(cache.get('c'), 'C')
    assert.equal(cache.get('d'), 'D')
  })

  it('同一个键重复记下：覆盖旧的，不重复占容量', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 2, clock })
    remember(cache, 'a', 'A1')
    remember(cache, 'b', 'B')
    remember(cache, 'a', 'A2')
    remember(cache, 'c', 'C')
    assert.equal(cache.size(), 2)
    assert.equal(cache.get('b'), undefined, '覆盖 a 时 a 变成最近的，b 才是最久没用的')
    assert.equal(cache.get('a'), 'A2')
    assert.equal(cache.get('c'), 'C')
  })

  it('clear 清空并作废（在途请求回来也不记）；max 小于 1 时至少留 1 份', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 0, clock })
    const startedEpoch = cache.epoch()
    const startedAt = cache.now()
    remember(cache, 'a', 'A')
    remember(cache, 'b', 'B')
    assert.equal(cache.size(), 1, 'max=0 按 1 处理')
    cache.clear()
    assert.equal(cache.size(), 0)
    assert.equal(cache.get('b'), undefined)
    assert.equal(cache.remember('c', 'C', startedEpoch, startedAt), false, 'clear 之前发起的请求不记')
  })
})

describe('世代 + 有效期缓存的计数（#365 零期）', () => {
  beforeEach(() => resetCacheStats())

  it('没给名字就不计数（默认行为与以前完全一致）', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock })
    cache.get('a')
    remember(cache, 'a', 'A')
    cache.get('a')
    cache.invalidate('server-event')
    assert.deepEqual(cacheStatsSnapshot(), {})
  })

  it('命中与三种未命中：从没记过 / 过期 / 世代变了，分别计数', () => {
    const { clock, advance } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock, name: 'feed' })
    cache.get('a') // 没有
    remember(cache, 'a', 'A')
    cache.get('a') // 命中
    cache.get('a') // 命中
    advance(60_001)
    cache.get('a') // 过期
    remember(cache, 'b', 'B')
    cache.invalidate('server-event')
    cache.get('b') // 世代变了
    const c = cacheStatsSnapshot().feed
    assert.equal(c.hit, 2)
    assert.deepEqual(c.miss, { empty: 1, expired: 1, epoch: 1 })
  })

  it('既过期又世代变了：记作世代变了（真正的原因是被事件冲掉，不是放太久）', () => {
    const { clock, advance } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock, name: 'feed' })
    remember(cache, 'a', 'A')
    cache.invalidate('local-write')
    advance(120_000)
    cache.get('a')
    assert.deepEqual(cacheStatsSnapshot().feed.miss, { empty: 0, expired: 0, epoch: 1 })
  })

  it('记下 / 拒绝（在途期间世代变了）/ 挤掉分别计数；覆盖同一个键不算挤掉', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 2, clock, name: 'feed' })
    remember(cache, 'a', 'A1')
    remember(cache, 'a', 'A2') // 覆盖：不挤掉
    remember(cache, 'b', 'B')
    remember(cache, 'c', 'C') // 超容量：挤掉 1 份
    const startedEpoch = cache.epoch()
    const startedAt = cache.now()
    cache.invalidate('server-event')
    cache.remember('d', 'D', startedEpoch, startedAt) // 被拒绝
    const c = cacheStatsSnapshot().feed
    assert.equal(c.remembered, 4)
    assert.equal(c.rejected, 1)
    assert.equal(c.evicted, 1)
  })

  it('作废按原因计数；没给原因记作 unspecified；clear 记作 clear', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock, name: 'feed' })
    cache.invalidate('server-event')
    cache.invalidate('server-event')
    cache.invalidate('reconnect')
    cache.invalidate()
    cache.clear()
    assert.deepEqual(cacheStatsSnapshot().feed.invalidated, { 'server-event': 2, reconnect: 1, unspecified: 1, clear: 1 })
  })

  it('两个缓存各记各的，互不串', () => {
    const { clock } = makeClock()
    const a = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock, name: 'a' })
    const b = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock, name: 'b' })
    remember(a, 'x', 'X')
    a.get('x')
    b.get('x')
    const snap = cacheStatsSnapshot()
    assert.equal(snap.a.hit, 1)
    assert.equal(snap.a.miss.empty, 0)
    assert.equal(snap.b.hit, 0)
    assert.equal(snap.b.miss.empty, 1)
  })
})

describe('按键失效（#365 S2：任务清单按任务板缓存，事件带 board_key）', () => {
  beforeEach(() => resetCacheStats())

  it('带键失效只作废那一个键，别的键照常命中', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock })
    remember(cache, 'p1', 'P1')
    remember(cache, 'p2', 'P2')
    cache.invalidate('server-event', 'p1')
    assert.equal(cache.get('p1'), undefined)
    assert.equal(cache.get('p2'), 'P2', '别的板的事件不该冲掉这一份')
    assert.equal(remember(cache, 'p1', 'P1b'), true)
    assert.equal(cache.get('p1'), 'P1b', '失效之后新记的照常命中')
  })

  it('不带键（或键为空串）的失效仍然冲掉全部，包括之前带键失效过的键', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock })
    remember(cache, 'p1', 'P1')
    remember(cache, 'p2', 'P2')
    cache.invalidate('server-event', 'p1')
    remember(cache, 'p1', 'P1b')
    cache.invalidate('reconnect')
    assert.equal(cache.get('p1'), undefined)
    assert.equal(cache.get('p2'), undefined)
    remember(cache, 'p2', 'P2b')
    cache.invalidate('server-event', '')
    assert.equal(cache.get('p2'), undefined, '空串按「没给键」处理，宁可多冲也不留过期的')
  })

  it('请求在途期间：针对这个键的失效让它不记，针对别的键的失效不影响', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock })
    const e1 = cache.epoch()
    const t1 = cache.now()
    cache.invalidate('server-event', 'p2') // 别的板上的事件
    assert.equal(cache.remember('p1', 'P1', e1, t1), true, '别的键的失效不该让这一份白取')

    const e2 = cache.epoch()
    const t2 = cache.now()
    cache.invalidate('server-event', 'p1') // 这张板上的事件
    assert.equal(cache.remember('p1', 'P1 旧快照', e2, t2), false)
    assert.equal(cache.get('p1'), undefined)

    const e3 = cache.epoch()
    const t3 = cache.now()
    cache.invalidate('server-event') // 全局
    assert.equal(cache.remember('p3', 'P3 旧快照', e3, t3), false, '全局失效让任何键在途的请求都不记')
  })

  it('发起时不知道键也行：epoch() 是全局计数，带键失效之后才发起的请求可以记', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock })
    cache.invalidate('server-event', 'p1')
    cache.invalidate('server-event', 'p1')
    const e = cache.epoch()
    const t = cache.now()
    assert.equal(cache.remember('p1', 'P1', e, t), true)
    assert.equal(cache.get('p1'), 'P1')
  })

  it('全局失效之后，之前带键失效留下的线不会误作废新记的条目', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock })
    cache.invalidate('server-event', 'p1')
    cache.invalidate('reconnect')
    assert.equal(remember(cache, 'p1', 'P1'), true)
    assert.equal(cache.get('p1'), 'P1')
    cache.invalidate('server-event', 'p2')
    assert.equal(cache.get('p1'), 'P1', '只作废 p2')
  })

  it('clear 之后一切重来：带键的线也清掉了，在途请求不记', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock })
    cache.invalidate('server-event', 'p1')
    const e = cache.epoch()
    const t = cache.now()
    cache.clear()
    assert.equal(cache.remember('p1', '旧快照', e, t), false)
    assert.equal(remember(cache, 'p1', 'P1'), true)
    assert.equal(cache.get('p1'), 'P1')
  })

  it('计数：带键失效也按原因记，被它作废的条目记作「世代变了」', () => {
    const { clock } = makeClock()
    const cache = createEpochCache<string>({ ttlMs: 60_000, max: 3, clock, name: 'board' })
    remember(cache, 'p1', 'P1')
    remember(cache, 'p2', 'P2')
    cache.invalidate('server-event', 'p1')
    cache.get('p1')
    cache.get('p2')
    const c = cacheStatsSnapshot().board
    assert.deepEqual(c.invalidated, { 'server-event': 1 })
    assert.equal(c.hit, 1)
    assert.deepEqual(c.miss, { empty: 0, expired: 0, epoch: 1 })
  })
})
