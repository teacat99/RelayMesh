// 运行：pnpm --dir frontend run test:unit
// 侧栏未读摘要的重取调度（#346）：事件点名了谁就只取谁，整批只留给「第一次关注 / 实时流重连」，
// 防抖窗口里的多个请求合并成一次，「整批」吞掉「个别」；关注列表只是换了顺序时不重取。
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'

import { planWatch, SummaryQueue } from './summaryQueue'

interface FakeTimer {
  fn: () => void
  ms: number
}

function rig(initial: string[]) {
  const timers: FakeTimer[] = []
  const fetched: string[][] = []
  let watched = initial
  const queue = new SummaryQueue({
    watched: () => watched,
    fetch: async ids => {
      fetched.push(ids)
    },
    setTimer: (fn, ms) => {
      const t = { fn, ms }
      timers.push(t)
      return t
    },
    clearTimer: h => {
      const i = timers.indexOf(h as FakeTimer)
      if (i >= 0) timers.splice(i, 1)
    },
  })
  return {
    queue,
    fetched,
    timers,
    setWatched: (w: string[]) => {
      watched = w
    },
    /** 让还没触发的计时器触发（防抖窗口到了），并等取数完成。 */
    async fire() {
      const pending = timers.splice(0)
      for (const t of pending) t.fn()
      await Promise.resolve()
      await Promise.resolve()
    },
  }
}

describe('SummaryQueue', () => {
  it('事件点名了谁就只取谁，不取其他关注的会话', async () => {
    const r = rig(['wf-a', 'wf-b', 'wf-c'])
    r.queue.scheduleFor('wf-b')
    await r.fire()
    assert.deepEqual(r.fetched, [['wf-b']])
  })

  it('防抖窗口里的多个事件合并成一次请求，带上全部被点名的会话（按关注顺序）', async () => {
    const r = rig(['wf-a', 'wf-b', 'wf-c'])
    r.queue.scheduleFor('wf-c')
    r.queue.scheduleFor('wf-a')
    r.queue.scheduleFor('wf-c')
    assert.equal(r.timers.length, 1, '重复排期只留最后一个计时器')
    await r.fire()
    assert.deepEqual(r.fetched, [['wf-a', 'wf-c']])
  })

  it('整批吞掉个别：先排了整批，之后的个别事件不改变结果（仍是全部关注的会话）', async () => {
    const r = rig(['wf-a', 'wf-b'])
    r.queue.scheduleAll(0)
    r.queue.scheduleFor('wf-a')
    await r.fire()
    assert.deepEqual(r.fetched, [['wf-a', 'wf-b']])
  })

  it('先个别、后整批：同一窗口里整批生效', async () => {
    const r = rig(['wf-a', 'wf-b'])
    r.queue.scheduleFor('wf-a')
    r.queue.scheduleAll(0)
    await r.fire()
    assert.deepEqual(r.fetched, [['wf-a', 'wf-b']])
  })

  it('发出请求之后状态清空：下一个窗口只取新点名的', async () => {
    const r = rig(['wf-a', 'wf-b'])
    r.queue.scheduleAll(0)
    await r.fire()
    r.queue.scheduleFor('wf-b')
    await r.fire()
    assert.deepEqual(r.fetched, [['wf-a', 'wf-b'], ['wf-b']])
  })

  it('点名的会话已经不在关注列表里：什么都不取', async () => {
    const r = rig(['wf-a'])
    r.queue.scheduleFor('wf-gone')
    await r.fire()
    assert.deepEqual(r.fetched, [])
    r.setWatched([])
    r.queue.scheduleAll(0)
    await r.fire()
    assert.deepEqual(r.fetched, [], '没有关注任何会话时整批也不发请求')
  })

  it('排期的延迟按调用方给的值走：事件默认防抖 400 ms，整批可以传 0', () => {
    const r = rig(['wf-a'])
    r.queue.scheduleFor('wf-a')
    assert.equal(r.timers[0].ms, 400)
    r.queue.scheduleAll(0)
    assert.equal(r.timers.length, 1)
    assert.equal(r.timers[0].ms, 0)
  })

  it('cancel：丢掉还没发出的请求', async () => {
    const r = rig(['wf-a'])
    r.queue.scheduleFor('wf-a')
    r.queue.cancel()
    assert.equal(r.timers.length, 0)
    await r.fire()
    assert.deepEqual(r.fetched, [])
  })
})

describe('planWatch', () => {
  it('第一次关注：全是新增，且标记 first', () => {
    const p = planWatch([], ['wf-a', 'wf-b', '', 'wf-a'])
    assert.deepEqual(p.watched, ['wf-a', 'wf-b'])
    assert.deepEqual(p.added, ['wf-a', 'wf-b'])
    assert.equal(p.first, true)
  })

  it('只是换了顺序：没有新增（侧栏顺序随会话活动不停变化，不该因此重取）', () => {
    const p = planWatch(['wf-a', 'wf-b', 'wf-c'], ['wf-c', 'wf-a', 'wf-b'])
    assert.deepEqual(p.watched, ['wf-c', 'wf-a', 'wf-b'])
    assert.deepEqual(p.added, [])
    assert.equal(p.first, false)
  })

  it('有会话被移出：不算新增；新出现的才算', () => {
    const p = planWatch(['wf-a', 'wf-b'], ['wf-b', 'wf-d'])
    assert.deepEqual(p.watched, ['wf-b', 'wf-d'])
    assert.deepEqual(p.added, ['wf-d'])
    assert.equal(p.first, false)
  })

  it('清空关注再重新关注：重新算第一次', () => {
    const p = planWatch([], ['wf-a'])
    assert.equal(p.first, true)
  })
})
