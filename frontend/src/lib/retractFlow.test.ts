// 运行：pnpm --dir frontend run test:unit
// 撤回的流程与适配器（#382）：确定成功 / 确定被拒 / 不确定三类结果要分清；不确定的要记下来自动对账，直到拿到确定的答复。
// 整条流程用假存储、假输入区、假服务端直接测，包括复现用户报告的那个 bug（撤回其实成功了，响应没回来）。
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { RevokedFeedbackResult } from '../api/types'
import type { DraftStorage } from './localDraft'
import { RETRACT_FORCE_MIN_GAP_MS, RETRACT_STALE_MS, retractId, retractList, retractRetryDelay, type RetractEntry, type RetractInput } from './retractPending'
import { contentOfRevoked, retractAdapterFor, type RetractApis } from './retractAdapters'
import {
  classifyRetractError,
  nextRetractCheck,
  reconcileRetracts,
  retractReason,
  runRetract,
  type RetractAdapter,
  type RetractContent,
  type RetractEnv,
} from './retractFlow'
import type { RestoredContent } from './sendOutboxFlow'

class MemStorage implements DraftStorage {
  private m = new Map<string, string>()
  get length() {
    return this.m.size
  }
  key(i: number) {
    return [...this.m.keys()][i] ?? null
  }
  getItem(k: string) {
    return this.m.get(k) ?? null
  }
  setItem(k: string, v: string) {
    this.m.set(k, v)
  }
  removeItem(k: string) {
    this.m.delete(k)
  }
}

const T0 = 1_800_000_000_000
const netErr = () => Object.assign(new Error('Network Error'), { code: 'ERR_NETWORK' })
const timeoutErr = () => Object.assign(new Error('timeout of 15000ms exceeded'), { code: 'ECONNABORTED' })
const httpErr = (status: number, error = '') => Object.assign(new Error(`Request failed with status code ${status}`), { response: { status, data: { error } } })

const input = (over: Partial<RetractInput> = {}): RetractInput => ({
  kind: 'queued',
  targetId: 7,
  workflowId: 'wf-a',
  text: '撤回的话',
  presets: ['继续'],
  imageCount: 0,
  ...over,
})
const content = (over: Partial<RetractContent> = {}): RetractContent => ({ text: '服务端给的话', presets: ['继续'], images: [], ...over })

/** 一个可调的假时钟与环境。 */
function world(store: MemStorage | null = new MemStorage(), owner = 'page-1') {
  const clock = { now: T0 }
  const env: RetractEnv = { store, owner, now: () => clock.now, busy: new Set() }
  const restored: RestoredContent[] = []
  let restoreOK = true
  const restore = (c: RestoredContent) => {
    if (!restoreOK) return false
    restored.push(c)
    return true
  }
  return { clock, env, store, restored, restore, setRestoreOK: (v: boolean) => (restoreOK = v) }
}

/** 假适配器：按脚本依次返回 / 抛出。 */
function adapter(opts: { attempt?: Array<RetractContent | Error>; reconcile?: Array<{ revoked: true; content: RetractContent } | { revoked: false; reason: string } | Error> }) {
  const calls = { attempt: 0, reconcile: 0, entries: [] as RetractEntry[] }
  const a: RetractAdapter = {
    attempt: async () => {
      const r = (opts.attempt ?? [])[calls.attempt++]
      if (r instanceof Error) throw r
      if (!r) throw new Error('脚本里没有更多的 attempt 结果')
      return r
    },
    reconcile: async entry => {
      calls.entries.push(entry)
      const r = (opts.reconcile ?? [])[calls.reconcile++]
      if (r instanceof Error) throw r
      if (!r) throw new Error('脚本里没有更多的 reconcile 结果')
      return r
    },
  }
  return { a, calls }
}

describe('classifyRetractError / retractReason', () => {
  test('没有响应（断网、超时、取消、页面重连）与服务端暂时不行都是「不确定」', () => {
    for (const e of [netErr(), timeoutErr(), new Error('x'), null, undefined, 'oops', { response: {} }, { response: { status: '400' } }]) {
      assert.equal(classifyRetractError(e), 'unknown', String(e))
    }
    for (const s of [500, 502, 503, 504, 408, 425, 429]) assert.equal(classifyRetractError(httpErr(s)), 'unknown', String(s))
  })

  test('服务端明确回答的 4xx 是「确定被拒」', () => {
    for (const s of [400, 401, 403, 404, 409, 413, 422]) assert.equal(classifyRetractError(httpErr(s)), 'rejected', String(s))
  })

  test('原因：认得的换成中文，其余原样（去掉内部前缀）', () => {
    assert.match(retractReason(httpErr(400, 'conflict: queued feedback 7 cannot be revoked (status: consumed)')), /已经读取并确认/)
    assert.match(retractReason(httpErr(400, 'conflict: session "s" cannot be revoked (status: completed, consumed: true)')), /已经读取并确认/)
    assert.match(retractReason(httpErr(400, 'conflict: queued feedback 7 cannot be revoked (status: expired)')), /已经过期/)
    assert.match(retractReason(httpErr(400, 'not_found: queued feedback 7 not found')), /已经不存在/)
    assert.equal(retractReason(httpErr(400, 'conflict: 确认项答复提交后不能撤回')), '确认项答复提交后不能撤回')
    assert.equal(retractReason(httpErr(400, 'something odd')), 'something odd')
    assert.equal(retractReason(httpErr(400, '')), 'Request failed with status code 400', '没有 error 字段时用错误自带的消息')
    assert.equal(retractReason(new Error('')), '服务端没有说明原因。')
  })
})

describe('runRetract：一次撤回', () => {
  test('成功：先落盘再发请求；拿到内容放回输入框；条目移除', async () => {
    const w = world()
    let listedDuringCall = -1
    const a: RetractAdapter = {
      attempt: async () => {
        listedDuringCall = retractList(w.store, T0).length
        return content()
      },
      reconcile: async () => ({ revoked: false, reason: 'unused' }),
    }
    const r = await runRetract(w.env, input(), a, w.restore)
    assert.equal(listedDuringCall, 1, '请求发出时条目已经在本机（页面这时死了也能恢复）')
    assert.equal(r.outcome.status, 'restored')
    assert.equal(r.outcome.status === 'restored' && r.outcome.viaReconcile, false)
    assert.deepEqual(w.restored, [{ workflowId: 'wf-a', text: '服务端给的话', presets: ['继续'], images: [] }], '放回去的是服务端给的内容，放进它所属的工作流')
    assert.equal(retractList(w.store, T0).length, 0)
    assert.equal(w.env.busy.size, 0)
  })

  test('不确定（没有响应）：不当失败——条目留着、次数 +1、不放回输入框', async () => {
    for (const err of [netErr(), timeoutErr(), httpErr(502), httpErr(503, 'upgrading')]) {
      const w = world()
      w.clock.now = T0
      const { a } = adapter({ attempt: [err] })
      const r = await runRetract(w.env, input(), a, w.restore)
      assert.equal(r.outcome.status, 'pending', String(err))
      const [e] = retractList(w.store, T0)
      assert.equal(e.attempts, 1)
      assert.equal(e.text, '撤回的话', '本机副本留着')
      assert.equal(w.restored.length, 0)
      assert.equal(w.env.busy.size, 0)
    }
  })

  test('确定被拒（已读取并确认 / 不存在）：条目移除，原因给用户，不放回输入框', async () => {
    const w = world()
    const { a } = adapter({ attempt: [httpErr(400, 'conflict: queued feedback 7 cannot be revoked (status: consumed)')] })
    const r = await runRetract(w.env, input(), a, w.restore)
    assert.equal(r.outcome.status, 'rejected')
    assert.match(r.outcome.status === 'rejected' ? r.outcome.reason : '', /已经读取并确认/)
    assert.equal(retractList(w.store, T0).length, 0)
    assert.equal(w.restored.length, 0)
  })

  test('撤回已生效但输入区不在这个工作流：记成已生效、留着，回到那个工作流再放回（不再重复撤回）', async () => {
    const w = world()
    w.setRestoreOK(false)
    const { a } = adapter({ attempt: [content({ text: '服务端给的话', images: [{ data: 'AAA' }, { data: 'BBB' }] })] })
    const r = await runRetract(w.env, input(), a, w.restore)
    assert.equal(r.outcome.status, 'parked')
    const [e] = retractList(w.store, T0)
    assert.equal(e.revoked, true)
    assert.equal(e.text, '服务端给的话')
    assert.equal(e.imageCount, 2)
    assert.equal(e.attempts, 1, '次数 +1：放不进去时对账按退避越隔越久')

    // 回到那个工作流：对账时输入区放得回去了
    w.setRestoreOK(true)
    w.clock.now = T0 + 60_000
    const { a: a2, calls } = adapter({ reconcile: [{ revoked: true, content: content({ text: '服务端给的话' }) }] })
    const res = await reconcileRetracts(w.env, () => a2, w.restore)
    assert.equal(calls.reconcile, 1)
    assert.equal(res.reports[0].outcome.status, 'restored')
    assert.equal(w.restored.length, 1)
    assert.equal(retractList(w.store, w.clock.now).length, 0)
  })

  test('放回输入框时抛异常也按「放不回去」处理，内容不丢', async () => {
    const w = world()
    const { a } = adapter({ attempt: [content()] })
    const r = await runRetract(w.env, input(), a, () => {
      throw new Error('输入区还没就绪')
    })
    assert.equal(r.outcome.status, 'parked')
    assert.equal(retractList(w.store, T0)[0].revoked, true)
  })

  test('连点：同一条正在处理时第二次返回 busy，不发第二个请求、不重复放回', async () => {
    const w = world()
    let release: (c: RetractContent) => void = () => {}
    let attempts = 0
    const a: RetractAdapter = {
      attempt: () => {
        attempts++
        return new Promise<RetractContent>(res => (release = res))
      },
      reconcile: async () => ({ revoked: false, reason: '' }),
    }
    const first = runRetract(w.env, input(), a, w.restore)
    const second = await runRetract(w.env, input(), a, w.restore)
    assert.equal(second.outcome.status, 'busy')
    assert.equal(attempts, 1)
    release(content())
    const r = await first
    assert.equal(r.outcome.status, 'restored')
    assert.equal(w.restored.length, 1, '只放回一次')
    assert.equal(w.env.busy.size, 0)
  })

  test('连点不改条目：busy 时不重写本机条目', async () => {
    const w = world()
    let release: (c: RetractContent) => void = () => {}
    const a: RetractAdapter = { attempt: () => new Promise<RetractContent>(res => (release = res)), reconcile: async () => ({ revoked: false, reason: '' }) }
    const first = runRetract(w.env, input({ text: '原文' }), a, w.restore)
    w.clock.now = T0 + 5000
    await runRetract(w.env, input({ text: '' }), a, w.restore)
    const [e] = retractList(w.store, w.clock.now)
    assert.equal(e.text, '原文')
    assert.equal(e.lastTriedAt, T0)
    release(content())
    await first
  })

  test('没有本机存储也能撤回（只是没有页面中途死亡时的保险）', async () => {
    const w = world(null)
    const { a } = adapter({ attempt: [content()] })
    const r = await runRetract(w.env, input(), a, w.restore)
    assert.equal(r.outcome.status, 'restored')
    const { a: a2 } = adapter({ attempt: [netErr()] })
    const r2 = await runRetract(w.env, input({ targetId: 8 }), a2, w.restore)
    assert.equal(r2.outcome.status, 'pending')
  })

  test('第一次没拿到答复、用户又点一次成功：沿用条目，成功后移除', async () => {
    const w = world()
    const { a } = adapter({ attempt: [netErr(), content({ replay: true })] })
    const r1 = await runRetract(w.env, input(), a, w.restore)
    assert.equal(r1.outcome.status, 'pending')
    w.clock.now = T0 + 1000
    const r2 = await runRetract(w.env, input(), a, w.restore)
    assert.equal(r2.outcome.status, 'restored')
    assert.equal(retractList(w.store, w.clock.now).length, 0)
    assert.equal(w.restored.length, 1)
  })
})

describe('reconcileRetracts：自动对账', () => {
  async function pendingEntryWorld(over: { owner?: string; attempts?: number } = {}) {
    const w = world(new MemStorage(), over.owner ?? 'page-1')
    const { a } = adapter({ attempt: [netErr()] })
    await runRetract(w.env, input(), a, w.restore)
    return w
  }

  test('用户报告的 bug：撤回在服务端其实成功了、响应没回来 → 对账重放拿回内容 → 放回输入框', async () => {
    // 假服务端：撤回会生效；第二次（重放）拿回同一份内容
    const server = { revoked: false, text: '撤回响应丢了也要找回的话', hits: 0 }
    const call = async (dropResponse: boolean): Promise<RetractContent> => {
      server.hits++
      const replay = server.revoked
      server.revoked = true
      if (dropResponse) throw timeoutErr()
      return content({ text: server.text, replay })
    }
    const w = world()
    const a: RetractAdapter = { attempt: () => call(true), reconcile: async () => ({ revoked: true, content: await call(false) }) }

    const r = await runRetract(w.env, input({ text: server.text }), a, w.restore)
    assert.equal(r.outcome.status, 'pending', '页面只看到「没拿到答复」，而不是撤回失败')
    assert.equal(server.revoked, true, '服务端其实已经撤回了')
    assert.equal(w.restored.length, 0)

    // 过一会儿（页面重连好了）对账
    w.clock.now = T0 + retractRetryDelay(1)
    const rec = await reconcileRetracts(w.env, () => a, w.restore)
    assert.equal(rec.reports.length, 1)
    assert.deepEqual(rec.reports[0].outcome, { status: 'restored', content: content({ text: server.text, replay: true }), viaReconcile: true })
    assert.deepEqual(w.restored, [{ workflowId: 'wf-a', text: server.text, presets: ['继续'], images: [] }])
    assert.equal(retractList(w.store, w.clock.now).length, 0)
    assert.equal(rec.nextCheckIn, null)
    assert.equal(server.hits, 2)
  })

  test('没到退避点不动；到点才对账；force 只等最小间隔', async () => {
    const w = await pendingEntryWorld()
    const { a, calls } = adapter({ reconcile: [{ revoked: true, content: content() }] })
    w.clock.now = T0 + retractRetryDelay(1) - 1
    let res = await reconcileRetracts(w.env, () => a, w.restore)
    assert.equal(calls.reconcile, 0)
    assert.equal(res.nextCheckIn, 1, '还差 1 毫秒到点')
    w.clock.now = T0 + RETRACT_FORCE_MIN_GAP_MS
    res = await reconcileRetracts(w.env, () => a, w.restore, { force: true })
    assert.equal(calls.reconcile, 1, '重连 / 恢复在线这类触发不等退避')
    assert.equal(res.reports[0].outcome.status, 'restored')
  })

  test('对账时仍联系不上：次数 +1、按更长的退避等；联系上之前内容一直留在本机', async () => {
    const w = await pendingEntryWorld()
    const { a } = adapter({ reconcile: [netErr(), httpErr(503), { revoked: true, content: content() }] })
    w.clock.now = T0 + retractRetryDelay(1)
    let res = await reconcileRetracts(w.env, () => a, w.restore)
    assert.equal(res.reports[0].outcome.status, 'pending')
    assert.equal(retractList(w.store, w.clock.now)[0].attempts, 2)
    assert.equal(res.nextCheckIn, retractRetryDelay(2))
    w.clock.now += retractRetryDelay(2)
    res = await reconcileRetracts(w.env, () => a, w.restore)
    assert.equal(retractList(w.store, w.clock.now)[0].attempts, 3)
    assert.equal(res.nextCheckIn, retractRetryDelay(3))
    assert.equal(retractList(w.store, w.clock.now)[0].text, '撤回的话')
    w.clock.now += retractRetryDelay(3)
    res = await reconcileRetracts(w.env, () => a, w.restore)
    assert.equal(res.reports[0].outcome.status, 'restored')
    assert.equal(retractList(w.store, w.clock.now).length, 0)
  })

  test('对账查清「没撤回」（被拒 / 适配器说没撤回）：条目移除，给原因', async () => {
    for (const script of [[httpErr(400, 'conflict: queued feedback 7 cannot be revoked (status: consumed)')], [{ revoked: false as const, reason: '智能体已经读取了这一轮的回复，不能再撤回。' }]]) {
      const w = await pendingEntryWorld()
      const { a } = adapter({ reconcile: script })
      w.clock.now = T0 + retractRetryDelay(1)
      const res = await reconcileRetracts(w.env, () => a, w.restore)
      assert.equal(res.reports[0].outcome.status, 'rejected')
      assert.match(res.reports[0].outcome.status === 'rejected' ? res.reports[0].outcome.reason : '', /已经读取/)
      assert.equal(retractList(w.store, w.clock.now).length, 0)
      assert.equal(w.restored.length, 0)
    }
  })

  test('别的页面实例的条目：它还有动静就不碰；够久没动静才接手并把负责人改成自己', async () => {
    const w = await pendingEntryWorld({ owner: 'page-dead' })
    const { a, calls } = adapter({ reconcile: [{ revoked: true, content: content() }] })
    const mine = { ...w.env, owner: 'page-new' }
    w.clock.now = T0 + RETRACT_STALE_MS - 1
    let res = await reconcileRetracts(mine, () => a, w.restore, { force: true })
    assert.equal(calls.reconcile, 0)
    assert.equal(res.nextCheckIn, 1)
    w.clock.now = T0 + RETRACT_STALE_MS
    res = await reconcileRetracts(mine, () => a, w.restore)
    assert.equal(calls.reconcile, 1)
    assert.equal(calls.entries[0].owner, 'page-new', '接手时已改成自己负责（别的页面就不会再抢）')
    assert.equal(res.reports[0].outcome.status, 'restored')
  })

  test('只处理指定工作流的条目；别的工作流的留着', async () => {
    const w = world()
    await runRetract(w.env, input({ targetId: 1, workflowId: 'wf-a' }), adapter({ attempt: [netErr()] }).a, w.restore)
    await runRetract(w.env, input({ targetId: 2, workflowId: 'wf-b' }), adapter({ attempt: [netErr()] }).a, w.restore)
    const { a, calls } = adapter({ reconcile: [{ revoked: true, content: content() }] })
    w.clock.now = T0 + 120_000
    const res = await reconcileRetracts(w.env, () => a, w.restore, { workflowId: 'wf-b' })
    assert.equal(calls.reconcile, 1)
    assert.equal(calls.entries[0].id, 'queued-2')
    assert.equal(res.reports.length, 1)
    assert.deepEqual(retractList(w.store, w.clock.now).map(e => e.id), ['queued-1'])
  })

  test('适配器给不出（返回 null）的条目跳过；在途的不重复处理', async () => {
    const w = await pendingEntryWorld()
    w.clock.now = T0 + 120_000
    let res = await reconcileRetracts(w.env, () => null, w.restore)
    assert.equal(res.reports.length, 0)
    w.env.busy.add('queued-7')
    const { a, calls } = adapter({ reconcile: [{ revoked: true, content: content() }] })
    res = await reconcileRetracts(w.env, () => a, w.restore)
    assert.equal(calls.reconcile, 0)
    w.env.busy.delete('queued-7')
    res = await reconcileRetracts(w.env, () => a, w.restore)
    assert.equal(calls.reconcile, 1)
  })

  test('对账期间条目被标记在途：并发的第二次对账不会重复处理同一条', async () => {
    const w = await pendingEntryWorld()
    w.clock.now = T0 + 120_000
    let release: (r: { revoked: true; content: RetractContent }) => void = () => {}
    let calls = 0
    const a: RetractAdapter = {
      attempt: async () => content(),
      reconcile: () => {
        calls++
        return new Promise(res => (release = res))
      },
    }
    const first = reconcileRetracts(w.env, () => a, w.restore)
    await Promise.resolve()
    const second = await reconcileRetracts(w.env, () => a, w.restore)
    assert.equal(second.reports.length, 0)
    release({ revoked: true, content: content() })
    await first
    assert.equal(calls, 1)
    assert.equal(w.restored.length, 1)
  })

  test('撤回已生效但输入区一直放不进去：每次对账都退避得更久（不会每几秒请求一次）', async () => {
    const w = world()
    w.setRestoreOK(false)
    const script = adapter({
      attempt: [content()],
      reconcile: [1, 2, 3].map(() => ({ revoked: true as const, content: content() })),
    })
    await runRetract(w.env, input(), script.a, w.restore)
    const delays: number[] = []
    for (let i = 0; i < 3; i++) {
      const next = nextRetractCheck(w.env)
      assert.notEqual(next, null)
      delays.push(next ?? -1)
      w.clock.now += next ?? 0
      const res = await reconcileRetracts(w.env, () => script.a, w.restore)
      assert.equal(res.reports[0].outcome.status, 'parked')
    }
    assert.deepEqual(delays, [retractRetryDelay(1), retractRetryDelay(2), retractRetryDelay(3)])
    assert.equal(script.calls.reconcile, 3)
    assert.equal(w.restored.length, 0)
    assert.equal(retractList(w.store, w.clock.now)[0].revoked, true, '内容一直留在本机')
  })

  test('nextRetractCheck：现在起多久之后值得再看一次', async () => {
    const w = await pendingEntryWorld()
    assert.equal(nextRetractCheck(w.env), retractRetryDelay(1))
    assert.equal(nextRetractCheck(w.env, { workflowId: 'wf-z' }), null)
    w.clock.now = T0 + 10_000
    assert.equal(nextRetractCheck(w.env), null, '已经到点的由对账处理，不再排定时')
  })
})

describe('时间戳与并发（点击与对账互相不撞车）', () => {
  async function pendingWorld() {
    const w = world()
    await runRetract(w.env, input(), adapter({ attempt: [netErr()] }).a, w.restore)
    return w
  }

  test('没拿到答复：次数 +1，最近尝试时间记成「答复没到的那一刻」（退避从这一刻起算，不是从点击那一刻）', async () => {
    const w = world()
    const slow: RetractAdapter = {
      attempt: async () => {
        w.clock.now += 15_000 // 请求挂了 15 秒才超时
        throw timeoutErr()
      },
      reconcile: async () => ({ revoked: false, reason: 'x' }),
    }
    const r = await runRetract(w.env, input(), slow, w.restore)
    assert.equal(r.outcome.status, 'pending')
    const e = retractList(w.store, w.clock.now)[0]
    assert.equal(e.attempts, 1)
    assert.equal(e.lastTriedAt, T0 + 15_000)
    assert.equal(r.entry.lastTriedAt, T0 + 15_000)
    assert.equal(nextRetractCheck(w.env), retractRetryDelay(1), '下一次对账从超时那一刻起等一个退避')
  })

  test('对账进行中点同一条的撤回：得到 busy、不发第二个请求；对账结束后又可以点', async () => {
    const w = await pendingWorld()
    w.clock.now = T0 + 120_000
    let release: (r: { revoked: true; content: RetractContent }) => void = () => {}
    const blocking: RetractAdapter = { attempt: async () => content(), reconcile: () => new Promise(res => (release = res)) }
    const round = reconcileRetracts(w.env, () => blocking, w.restore)
    const click = adapter({ attempt: [content()] })
    const r = await runRetract(w.env, input(), click.a, w.restore)
    assert.equal(r.outcome.status, 'busy')
    assert.equal(click.calls.attempt, 0, '没有发第二个请求')
    release({ revoked: true, content: content() })
    await round
    assert.equal(w.restored.length, 1)
    const again = await runRetract(w.env, input(), adapter({ attempt: [content()] }).a, w.restore)
    assert.equal(again.outcome.status, 'restored', '对账结束后在途标记已清掉')
  })

  test('一轮对账里，后面的条目在等待期间被用户点击占用：这一轮跳过它，不与点击撞车', async () => {
    const w = world()
    await runRetract(w.env, input({ targetId: 1 }), adapter({ attempt: [netErr()] }).a, w.restore)
    w.clock.now = T0 + 1
    await runRetract(w.env, input({ targetId: 2 }), adapter({ attempt: [netErr()] }).a, w.restore)
    w.clock.now = T0 + 120_000
    let release: (r: { revoked: true; content: RetractContent }) => void = () => {}
    const seen: string[] = []
    const blocking: RetractAdapter = {
      attempt: async () => content(),
      reconcile: entry => {
        seen.push(entry.id)
        // 只有第一条卡住等放行；万一后面的条目也被处理了，让它立刻返回，断言失败而不是整个测试挂起
        if (seen.length > 1) return Promise.resolve({ revoked: true as const, content: content() })
        return new Promise(res => (release = res))
      },
    }
    const round = reconcileRetracts(w.env, () => blocking, w.restore)
    assert.deepEqual(seen, ['queued-1'], '先处理第一条，卡在它的请求上')
    w.env.busy.add('queued-2') // 这期间用户点了第二条的撤回（runRetract 开始处理它）
    release({ revoked: true, content: content() })
    const res = await round
    assert.deepEqual(seen, ['queued-1'], '第二条正被点击处理，这一轮不碰它')
    assert.equal(res.reports.length, 1)
    assert.deepEqual(retractList(w.store, w.clock.now).map(e => e.id), ['queued-2'], '第二条仍留在队列里等点击的结果')
  })

  test('nextRetractCheck 不算正在处理的条目（它处理完自己会重排定时）', async () => {
    const w = await pendingWorld()
    w.env.busy.add('queued-7')
    assert.equal(nextRetractCheck(w.env), null)
    w.env.busy.delete('queued-7')
    assert.equal(nextRetractCheck(w.env), retractRetryDelay(1))
  })
})

describe('适配器', () => {
  const result = (over: Partial<RevokedFeedbackResult> = {}): RevokedFeedbackResult => ({ response_text: '正文', user_messages: ['快捷'], images: [], ...over })
  /** 假请求：默认实现可以按需覆盖；每次调用都按「方法名 参数」记进 log（覆盖了的也记）。 */
  function apis(over: Partial<RetractApis> = {}) {
    const log: string[] = []
    const impl: RetractApis = {
      revokeQueued: async () => result(),
      revokeSession: async () => result(),
      getSession: async () => ({ session: { status: 'pending' } }),
      refreshSessions: () => {},
      ...over,
    }
    const a: RetractApis = {
      revokeQueued: (id, wf) => (log.push(`revokeQueued ${id} ${wf}`), impl.revokeQueued(id, wf)),
      revokeSession: id => (log.push(`revokeSession ${id}`), impl.revokeSession(id)),
      getSession: id => (log.push(`getSession ${id}`), impl.getSession(id)),
      refreshSessions: () => (log.push('refreshSessions'), impl.refreshSessions()),
    }
    return { a, log }
  }
  const e = (over: Partial<RetractEntry> = {}): RetractEntry => ({
    id: retractId('session', 's1'), kind: 'session', targetId: 's1', workflowId: 'wf-a', owner: 'p', at: T0, lastTriedAt: T0, attempts: 1, text: '本机副本', presets: ['本机快捷'], imageCount: 0, ...over,
  })

  test('contentOfRevoked：字段映射；没有结果对象抛错（归为不确定，不能静默当成功）', () => {
    assert.deepEqual(contentOfRevoked(result({ delivered: true, agent_notified: true, already_revoked: true })), {
      text: '正文', presets: ['快捷'], images: [], delivered: true, agentNotified: true, replay: true,
    })
    assert.equal(contentOfRevoked(result()).replay, false)
    assert.deepEqual(contentOfRevoked({ response_text: '', user_messages: undefined, images: undefined } as unknown as RevokedFeedbackResult).presets, [])
    for (const bad of [undefined, null]) {
      // 要抛的是「响应格式不对」这条明确的错（不是读空对象字段时碰巧抛出的 TypeError）
      assert.throws(() => contentOfRevoked(bad), (err: unknown) => classifyRetractError(err) === 'unknown' && /撤回的响应格式不对/.test(String((err as Error).message)))
    }
  })

  test('contentOfRevoked：服务端给的图片原样带回（追加的图片靠它找回）', () => {
    const img = { name: 'a.png', format: 'png', data: 'AAAA' } as never
    assert.deepEqual(contentOfRevoked(result({ images: [img] })).images, [img])
    assert.deepEqual(contentOfRevoked(result({ images: undefined })).images, [])
  })

  test('追加：撤回与对账都是发同一个撤回（服务端幂等重放）', async () => {
    const { a, log } = apis()
    const ad = retractAdapterFor(a, 'queued', '12', 'wf-a')
    assert.equal((await ad.attempt()).text, '正文')
    const res = await ad.reconcile(e({ kind: 'queued', targetId: '12' }))
    assert.equal(res.revoked && res.content.text, '正文')
    assert.deepEqual(log, ['revokeQueued 12 wf-a', 'revokeQueued 12 wf-a'])
  })

  test('追加：响应不是预期的格式 → 抛出「不确定」的错误', async () => {
    const { a } = apis({ revokeQueued: async () => undefined })
    await assert.rejects(retractAdapterFor(a, 'queued', '12', 'wf').attempt(), (err: unknown) => classifyRetractError(err) === 'unknown')
  })

  test('会话回复：撤回直接发；对账先查状态', async () => {
    const { a, log } = apis()
    const ad = retractAdapterFor(a, 'session', 's1', 'wf-a')
    assert.equal((await ad.attempt()).text, '正文')
    assert.deepEqual(log, ['revokeSession s1'])
  })

  test('会话回复对账：回到待答复 = 撤回已生效 → 本机副本放回，并让界面对上状态', async () => {
    const { a, log } = apis()
    const res = await retractAdapterFor(a, 'session', 's1', 'wf-a').reconcile(e())
    assert.deepEqual(res, { revoked: true, content: { text: '本机副本', presets: ['本机快捷'], images: [] } })
    assert.deepEqual(log, ['getSession s1', 'refreshSessions'])
  })

  test('会话回复对账：仍是已完成且没被取走 = 撤回没到服务端 → 重新撤回，用服务端给的内容', async () => {
    const { a, log } = apis({ getSession: async () => ({ session: { status: 'completed', consumed_by_ai: false } }) })
    const res = await retractAdapterFor(a, 'session', 's1', 'wf-a').reconcile(e())
    assert.equal(res.revoked && res.content.text, '正文')
    assert.deepEqual(log, ['getSession s1', 'revokeSession s1'])
  })

  test('会话回复对账：被智能体取走 / 状态变了 = 撤回不了，说明原因', async () => {
    const consumed = apis({ getSession: async () => ({ session: { status: 'completed', consumed_by_ai: true } }) })
    let res = await retractAdapterFor(consumed.a, 'session', 's1', 'wf').reconcile(e())
    assert.deepEqual(res, { revoked: false, reason: '智能体已经读取了这一轮的回复，不能再撤回。' })
    const cancelled = apis({ getSession: async () => ({ session: { status: 'cancelled' } }) })
    res = await retractAdapterFor(cancelled.a, 'session', 's1', 'wf').reconcile(e())
    assert.equal(res.revoked, false)
    assert.match(res.revoked ? '' : res.reason, /cancelled/)
    assert.deepEqual(consumed.log, ['getSession s1'], '不会再发撤回')
  })

  test('会话回复对账：已确认生效的条目不再查服务端，直接用记下的内容', async () => {
    const { a, log } = apis()
    const res = await retractAdapterFor(a, 'session', 's1', 'wf-a').reconcile(e({ revoked: true, text: '服务端给过的内容', presets: [] }))
    assert.deepEqual(res, { revoked: true, content: { text: '服务端给过的内容', presets: [], images: [] } })
    assert.deepEqual(log, [])
  })

  test('会话回复对账：查状态联系不上 → 抛出（保持待确认）', async () => {
    const { a } = apis({ getSession: async () => Promise.reject(netErr()) })
    await assert.rejects(retractAdapterFor(a, 'session', 's1', 'wf').reconcile(e()), (err: unknown) => classifyRetractError(err) === 'unknown')
  })

  test('端到端（会话回复）：撤回成功了但响应没回来 → 对账查到已回到待答复 → 本机副本放回输入框', async () => {
    const w = world()
    let sessionStatus: 'completed' | 'pending' = 'completed'
    const { a } = apis({
      revokeSession: async () => {
        sessionStatus = 'pending' // 服务端已经撤回并清空了回复
        throw timeoutErr() // 响应丢了
      },
      getSession: async () => ({ session: { status: sessionStatus, consumed_by_ai: false } }),
    })
    const ad = retractAdapterFor(a, 'session', 's1', 'wf-a')
    const r = await runRetract(w.env, input({ kind: 'session', targetId: 's1', text: '对智能体的回复', presets: ['好'] }), ad, w.restore)
    assert.equal(r.outcome.status, 'pending')
    w.clock.now = T0 + retractRetryDelay(1)
    const rec = await reconcileRetracts(w.env, () => ad, w.restore)
    assert.equal(rec.reports[0].outcome.status, 'restored')
    assert.deepEqual(w.restored, [{ workflowId: 'wf-a', text: '对智能体的回复', presets: ['好'], images: [] }])
    assert.equal(retractList(w.store, w.clock.now).length, 0)
  })
})
