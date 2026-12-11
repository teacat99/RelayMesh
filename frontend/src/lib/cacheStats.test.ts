import { beforeEach, describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  UNSPECIFIED_REASON,
  cacheStatsSnapshot,
  describeCacheCounters,
  installCacheStats,
  recordCacheEvict,
  recordCacheHit,
  recordCacheInvalidate,
  recordCacheMiss,
  recordCacheRemember,
  resetCacheStats,
  type CacheStatsHandle,
} from './cacheStats'

describe('缓存计数器（cacheStats，#365 零期）', () => {
  beforeEach(() => resetCacheStats())

  it('没记过任何东西时快照是空表', () => {
    assert.deepEqual(cacheStatsSnapshot(), {})
  })

  it('命中、三种未命中、记下 / 拒绝、挤掉都按缓存名分别计数', () => {
    recordCacheHit('a')
    recordCacheHit('a')
    recordCacheMiss('a', 'empty')
    recordCacheMiss('a', 'expired')
    recordCacheMiss('a', 'epoch')
    recordCacheMiss('a', 'epoch')
    recordCacheRemember('a', true)
    recordCacheRemember('a', false)
    recordCacheRemember('a', false)
    recordCacheEvict('a')
    recordCacheEvict('a', 2)
    recordCacheHit('b')
    const snap = cacheStatsSnapshot()
    assert.deepEqual(snap.a, {
      hit: 2,
      miss: { empty: 1, expired: 1, epoch: 2 },
      remembered: 1,
      rejected: 2,
      evicted: 3,
      invalidated: {},
    })
    assert.equal(snap.b.hit, 1)
    assert.equal(snap.b.miss.empty, 0)
  })

  it('挤掉 0 份或负数不记（容量没超时不应该出现假的挤掉记录）', () => {
    recordCacheEvict('a', 0)
    recordCacheEvict('a', -1)
    assert.deepEqual(cacheStatsSnapshot(), {})
  })

  it('作废按原因分；没给原因记在 unspecified 下，空白原因同样', () => {
    recordCacheInvalidate('a', 'server-event')
    recordCacheInvalidate('a', 'server-event')
    recordCacheInvalidate('a', 'reconnect')
    recordCacheInvalidate('a')
    recordCacheInvalidate('a', '   ')
    recordCacheInvalidate('a', '')
    assert.deepEqual(cacheStatsSnapshot().a.invalidated, { 'server-event': 2, reconnect: 1, [UNSPECIFIED_REASON]: 3 })
  })

  it('快照是深拷贝：改快照不影响登记表，之后的记数也不会改已经取走的快照', () => {
    recordCacheHit('a')
    recordCacheInvalidate('a', 'x')
    const first = cacheStatsSnapshot()
    first.a.hit = 99
    first.a.miss.empty = 99
    first.a.invalidated.x = 99
    const second = cacheStatsSnapshot()
    assert.equal(second.a.hit, 1)
    assert.equal(second.a.miss.empty, 0)
    assert.equal(second.a.invalidated.x, 1)
    recordCacheHit('a')
    assert.equal(second.a.hit, 1, '取走的快照不随后续记数变化')
    assert.equal(cacheStatsSnapshot().a.hit, 2)
  })

  it('reset 清零，之后按名字现查现记（不会写到旧表里）', () => {
    recordCacheHit('a')
    resetCacheStats()
    assert.deepEqual(cacheStatsSnapshot(), {})
    recordCacheHit('a')
    assert.equal(cacheStatsSnapshot().a.hit, 1)
  })

  it('installCacheStats 把 snapshot / reset 挂到目标对象上，且与模块里的登记表是同一张', () => {
    const target: { __rmCacheStats?: CacheStatsHandle } = {}
    const handle = installCacheStats(target)
    assert.equal(target.__rmCacheStats, handle)
    recordCacheHit('a')
    assert.equal(target.__rmCacheStats?.snapshot().a.hit, 1)
    target.__rmCacheStats?.reset()
    assert.deepEqual(cacheStatsSnapshot(), {})
  })

  it('describeCacheCounters：命中率、未命中原因、作废原因按次数从多到少，同次数按名字', () => {
    recordCacheHit('feed')
    recordCacheHit('feed')
    recordCacheHit('feed')
    recordCacheMiss('feed', 'epoch')
    recordCacheRemember('feed', true)
    recordCacheInvalidate('feed', 'local-write')
    recordCacheInvalidate('feed', 'server-event')
    recordCacheInvalidate('feed', 'server-event')
    const line = describeCacheCounters('feed', cacheStatsSnapshot().feed)
    assert.match(line, /取 4 次，命中 3（75%）/)
    assert.match(line, /世代变了 1/)
    assert.match(line, /作废 server-event×2 local-write×1/)
  })

  it('describeCacheCounters：一次都没取过时命中率显示 —，没有作废显示 0', () => {
    recordCacheRemember('feed', true)
    const line = describeCacheCounters('feed', cacheStatsSnapshot().feed)
    assert.match(line, /取 0 次，命中 0（—）/)
    assert.match(line, /作废 0$/)
  })
})
