import test from 'node:test'
import assert from 'node:assert/strict'
import { startPrefetch, takePrefetch } from './prefetch'

function clock(start = 1000) {
  let t = start
  return {
    now: () => t,
    advance: (ms: number) => {
      t += ms
    },
  }
}

test('startPrefetch：立刻调用 start（同步发出读取），并记下发出时刻', () => {
  const c = clock(5000)
  let called = 0
  const p = startPrefetch(() => {
    called++
    return Promise.resolve('x')
  }, c.now)
  assert.equal(called, 1, '必须在 startPrefetch 返回之前就已经发出')
  assert.equal(p.at, 5000)
})

test('startPrefetch：start 同步抛错原样抛给调用方', () => {
  assert.throws(() => startPrefetch(() => {
    throw new Error('boom')
  }), /boom/)
})

test('takePrefetch：年龄在上限内返回同一个 promise（不会再发第二次读取）', async () => {
  const c = clock()
  let called = 0
  const p = startPrefetch(() => {
    called++
    return Promise.resolve(42)
  }, c.now)
  c.advance(2999)
  const got = takePrefetch(p, 3000, c.now)
  assert.ok(got, '3 秒内应可用')
  assert.equal(await got, 42)
  assert.equal(called, 1)
})

test('takePrefetch：恰好等于上限仍可用，超过一毫秒就返回 null', () => {
  const c = clock()
  const p = startPrefetch(() => Promise.resolve(1), c.now)
  c.advance(3000)
  assert.ok(takePrefetch(p, 3000, c.now), '年龄 == 上限 → 可用')
  c.advance(1)
  assert.equal(takePrefetch(p, 3000, c.now), null, '年龄 > 上限 → 过期')
})

test('takePrefetch：没有提前读取（null / undefined）返回 null', () => {
  assert.equal(takePrefetch(null, 3000), null)
  assert.equal(takePrefetch(undefined, 3000), null)
})

test('takePrefetch：时钟回拨（年龄为负）当作不可信，返回 null', () => {
  const c = clock(10_000)
  const p = startPrefetch(() => Promise.resolve(1), c.now)
  c.advance(-500)
  assert.equal(takePrefetch(p, 3000, c.now), null)
})

test('失败的提前读取：没人等它时不产生未处理的拒绝；等它的人收到同样的拒绝', async () => {
  const unhandled: unknown[] = []
  const onUnhandled = (e: unknown) => unhandled.push(e)
  process.on('unhandledRejection', onUnhandled)
  try {
    // 没人等：放着不管
    startPrefetch(() => Promise.reject(new Error('lonely')))
    // 有人等：拿到的仍是原 promise，收到同样的拒绝
    const c = clock()
    const waited = startPrefetch(() => Promise.reject(new Error('awaited')), c.now)
    const got = takePrefetch(waited, 3000, c.now)
    assert.ok(got)
    await assert.rejects(got, /awaited/)
    // 让微任务与 unhandledRejection 事件有机会触发
    await new Promise(resolve => setImmediate(resolve))
    await new Promise(resolve => setImmediate(resolve))
    assert.deepEqual(unhandled, [], '没人等的失败读取不该变成未处理的拒绝')
  } finally {
    process.off('unhandledRejection', onUnhandled)
  }
})
