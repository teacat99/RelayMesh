// 运行：pnpm --dir frontend run test:unit
// 撤回待确认队列（#382）的存取与对账节奏：先落盘、保留期从第一次点撤回算、别的页面实例的条目要等够久才接手、按工作流与在途过滤、退避。
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { UNEVICTABLE_SCOPE_PREFIXES, listDrafts, pruneDrafts, readDraft, storageKey, writeDraft, type DraftStorage } from './localDraft'
import {
  RETRACT_FORCE_MIN_GAP_MS,
  RETRACT_MAX_ENTRIES,
  RETRACT_RETRY_BASE_MS,
  RETRACT_RETRY_MAX_MS,
  RETRACT_SCOPE_PREFIX,
  RETRACT_STALE_MS,
  RETRACT_TTL_MS,
  retractBegin,
  retractDone,
  retractDue,
  retractId,
  retractList,
  retractNextCheckIn,
  retractRetryDelay,
  retractScope,
  retractTrim,
  retractUpdate,
  type RetractEntry,
  type RetractInput,
} from './retractPending'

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

const NOW = 1_800_000_000_000
const input = (over: Partial<RetractInput> = {}): RetractInput => ({
  kind: 'queued',
  targetId: 5,
  workflowId: 'wf-a',
  text: '撤回响应丢了也要找回的话',
  presets: ['继续'],
  imageCount: 0,
  ...over,
})
const entry = (over: Partial<RetractEntry> = {}): RetractEntry => ({
  id: 'queued-5',
  kind: 'queued',
  targetId: '5',
  workflowId: 'wf-a',
  owner: 'page-1',
  at: NOW,
  lastTriedAt: NOW,
  attempts: 1,
  text: 't',
  presets: [],
  imageCount: 0,
  ...over,
})

describe('retractBegin / retractList：先落盘', () => {
  test('落盘到 retract:<种类>-<编号>，内容与负责人齐全', () => {
    const s = new MemStorage()
    const { entry: e, persisted } = retractBegin(s, 'page-1', input(), NOW)
    assert.equal(persisted, true)
    assert.equal(e.id, 'queued-5')
    assert.equal(retractScope(e.id), 'retract:queued-5')
    assert.ok(s.getItem(storageKey('retract:queued-5')), '本机存储里应有这一条')
    assert.deepEqual(retractList(s, NOW), [
      { id: 'queued-5', kind: 'queued', targetId: '5', workflowId: 'wf-a', owner: 'page-1', at: NOW, lastTriedAt: NOW, attempts: 0, text: '撤回响应丢了也要找回的话', presets: ['继续'], imageCount: 0 },
    ])
  })

  test('种类 + 编号唯一：追加 5 与会话 5 是两份条目', () => {
    const s = new MemStorage()
    retractBegin(s, 'p', input({ kind: 'queued', targetId: 5 }), NOW)
    retractBegin(s, 'p', input({ kind: 'session', targetId: '5' }), NOW + 1)
    assert.deepEqual(retractList(s, NOW + 1).map(e => e.id).sort(), ['queued-5', 'session-5'])
    assert.equal(retractId('session', 'abc'), 'session-abc')
  })

  test('重复点撤回沿用起点与次数，负责人换成当前页面', () => {
    const s = new MemStorage()
    const first = retractBegin(s, 'page-1', input(), NOW).entry
    retractUpdate(s, first, { attempts: 3, lastTriedAt: NOW + 1000 }, NOW + 1000)
    const again = retractBegin(s, 'page-2', input({ text: '新的副本' }), NOW + 5000).entry
    assert.equal(again.at, NOW, '起点不变（保留期从第一次点撤回算）')
    assert.equal(again.attempts, 3)
    assert.equal(again.owner, 'page-2')
    assert.equal(again.lastTriedAt, NOW + 5000)
    assert.equal(again.text, '新的副本')
    assert.equal(retractList(s, NOW + 5000).length, 1, '仍然只有一份')
  })

  test('服务端已经确认撤回生效的条目：再点撤回不会用此刻（列表里已经没了的）内容覆盖它记下的内容', () => {
    const s = new MemStorage()
    const first = retractBegin(s, 'page-1', input(), NOW).entry
    retractUpdate(s, first, { revoked: true, text: '服务端给的内容', presets: ['a', 'b'], imageCount: 2 }, NOW + 10)
    const again = retractBegin(s, 'page-1', input({ text: '', presets: [], imageCount: 0 }), NOW + 20).entry
    assert.equal(again.revoked, true)
    assert.equal(again.text, '服务端给的内容')
    assert.deepEqual(again.presets, ['a', 'b'])
    assert.equal(again.imageCount, 2)
  })

  test('没有本机存储：照样返回条目，只是没落盘', () => {
    const r = retractBegin(null, 'p', input(), NOW)
    assert.equal(r.persisted, false)
    assert.equal(r.entry.text, '撤回响应丢了也要找回的话')
    assert.deepEqual(retractList(null, NOW), [])
  })

  test('超长的内容不落盘（persisted=false），也不抛', () => {
    const s = new MemStorage()
    const r = retractBegin(s, 'p', input({ text: 'x'.repeat(500_000) }), NOW)
    assert.equal(r.persisted, false)
    assert.equal(retractList(s, NOW).length, 0)
  })

  test('retractDone 移除；不存在的编号什么都不做', () => {
    const s = new MemStorage()
    retractBegin(s, 'p', input(), NOW)
    retractDone(s, 'queued-999')
    assert.equal(retractList(s, NOW).length, 1)
    retractDone(s, 'queued-5')
    assert.equal(retractList(s, NOW).length, 0)
    retractDone(null, 'queued-5')
  })
})

describe('保留期、损坏与总量', () => {
  test('保留期从第一次点撤回算：反复更新不续期，到期的在读取时被清掉', () => {
    const s = new MemStorage()
    const e = retractBegin(s, 'p', input(), NOW).entry
    // 每隔一段时间对账一次（每次都重写条目），也不能因此永不过期
    let cur = e
    for (let t = NOW; t < NOW + RETRACT_TTL_MS; t += 6 * 60 * 60 * 1000) cur = retractUpdate(s, cur, { lastTriedAt: t }, t)
    assert.equal(retractList(s, NOW + RETRACT_TTL_MS - 1000).length, 1, '到期之前还在')
    assert.equal(retractList(s, NOW + RETRACT_TTL_MS + 1000).length, 0, '过了保留期作废')
    assert.equal(s.getItem(storageKey('retract:queued-5')), null, '作废时顺手删掉')
  })

  test('损坏 / 形状不对的条目被清掉，不影响好的', () => {
    const s = new MemStorage()
    retractBegin(s, 'p', input({ targetId: 1 }), NOW)
    s.setItem(storageKey('retract:queued-2'), '{坏掉的 json')
    writeDraft(s, 'retract:queued-3', { id: 'queued-3', kind: 'other' }, NOW)
    writeDraft(s, 'retract:queued-4', { ...entry({ id: 'queued-4', targetId: '4' }), attempts: 'many' }, NOW)
    writeDraft(s, 'retract:other-8', { ...entry({ id: 'other-8', targetId: '8' }), kind: 'other' }, NOW) // 其余字段都对，只有种类不认识
    assert.deepEqual(retractList(s, NOW).map(e => e.id), ['queued-1'])
    for (const id of ['queued-2', 'queued-3', 'queued-4', 'other-8']) assert.equal(s.getItem(storageKey('retract:' + id)), null, id + ' 应被清掉')
  })

  test('保留期的边界：恰好满 24 小时还有效，再多 1 毫秒作废', () => {
    const s = new MemStorage()
    retractBegin(s, 'p', input(), NOW)
    assert.equal(retractList(s, NOW + RETRACT_TTL_MS).length, 1, '恰好满保留期还算有效')
    assert.equal(retractList(s, NOW + RETRACT_TTL_MS + 1).length, 0, '多 1 毫秒就作废')
  })

  test('retractList 按第一次点撤回的时间从早到晚（与写入顺序无关）', () => {
    const s = new MemStorage()
    retractBegin(s, 'p', input({ targetId: 3 }), NOW + 2000)
    retractBegin(s, 'p', input({ targetId: 1 }), NOW)
    retractBegin(s, 'p', input({ targetId: 2 }), NOW + 1000)
    assert.deepEqual(retractList(s, NOW + 5000).map(e => e.id), ['queued-1', 'queued-2', 'queued-3'])
  })

  test('retractList 只读 retract: 开头的条目：别的草稿（哪怕名字拼起来像）既不会被读成撤回条目，也不会被清掉', () => {
    const s = new MemStorage()
    retractBegin(s, 'p', input({ targetId: 5 }), NOW)
    // 别的草稿的名字去掉前 8 个字符之后恰好与撤回条目的编号相同
    writeDraft(s, 'abcdefghqueued-5', { x: 1 }, NOW - 10_000)
    writeDraft(s, 'doc-edit:wf:a', { y: 2 }, NOW - 20_000)
    assert.deepEqual(retractList(s, NOW).map(e => e.id), ['queued-5'], '只有一条，不会因为名字拼起来像而重复')
    assert.ok(readDraft(s, 'abcdefghqueued-5', NOW), '别的草稿没被清掉')
    assert.ok(readDraft(s, 'doc-edit:wf:a', NOW))
  })

  test('retractTrim 只丢撤回条目：别的草稿再多、再旧也不碰', () => {
    const s = new MemStorage()
    for (let i = 0; i < 5; i++) writeDraft(s, `doc-edit:wf:${i}`, { i }, NOW - 100_000 - i)
    for (let i = 0; i < RETRACT_MAX_ENTRIES; i++) retractBegin(s, 'p', input({ targetId: i }), NOW + i)
    assert.equal(retractTrim(s), 0, '撤回条目正好在上限内，不丢任何东西')
    assert.equal(listDrafts(s).filter(i => i.scope.startsWith('doc-edit:')).length, 5, '别的草稿原样留着')
    assert.equal(retractList(s, NOW + 100).length, RETRACT_MAX_ENTRIES)
  })

  test('条数超限只丢最旧的', () => {
    const s = new MemStorage()
    for (let i = 0; i < RETRACT_MAX_ENTRIES + 2; i++) retractBegin(s, 'p', input({ targetId: i }), NOW + i)
    const ids = retractList(s, NOW + 100).map(e => e.id)
    assert.equal(ids.length, RETRACT_MAX_ENTRIES)
    assert.ok(!ids.includes('queued-0') && !ids.includes('queued-1'), '最旧的两条被丢')
    assert.ok(ids.includes(`queued-${RETRACT_MAX_ENTRIES + 1}`), '最新的在')
    assert.equal(retractTrim(s), 0, '再裁一次没有可丢的')
  })

  test('草稿库按条数淘汰时不碰 retract: 开头的条目（发送队列同理）', () => {
    assert.ok(UNEVICTABLE_SCOPE_PREFIXES.includes(RETRACT_SCOPE_PREFIX), 'retract: 必须在不淘汰的前缀里')
    assert.ok(UNEVICTABLE_SCOPE_PREFIXES.includes('outbox:'))
    const s = new MemStorage()
    retractBegin(s, 'p', input(), NOW)
    writeDraft(s, 'doc-edit:wf:a', { x: 1 }, NOW)
    pruneDrafts(s, NOW, { maxEntries: 0, maxTotalChars: 0 })
    assert.deepEqual(listDrafts(s).map(i => i.scope), ['retract:queued-5'], '普通草稿被淘汰，撤回待确认的留着')
    assert.ok(readDraft(s, 'retract:queued-5', NOW))
  })
})

describe('退避与到点规则', () => {
  test('retractRetryDelay：第 n 次没拿到答复后等 BASE×2^(n-1)，封顶 MAX，不溢出', () => {
    assert.equal(RETRACT_RETRY_BASE_MS, 3000)
    assert.deepEqual([0, 1, 2, 3, 4, 5, 6, 7].map(retractRetryDelay), [3000, 3000, 6000, 12000, 24000, 48000, 60000, 60000])
    assert.equal(retractRetryDelay(1_000_000), RETRACT_RETRY_MAX_MS)
  })

  test('自己的条目：到退避点才算到点；force 只看最小间隔', () => {
    const e = entry({ attempts: 3, lastTriedAt: NOW }) // 退避 12 秒
    const o = { owner: 'page-1', workflowId: 'wf-a' }
    assert.equal(retractDue([e], { ...o, now: NOW + 11_999 }).length, 0)
    assert.equal(retractDue([e], { ...o, now: NOW + 12_000 }).length, 1)
    assert.equal(retractDue([e], { ...o, now: NOW + RETRACT_FORCE_MIN_GAP_MS - 1, force: true }).length, 0, 'force 也要隔最小间隔')
    assert.equal(retractDue([e], { ...o, now: NOW + RETRACT_FORCE_MIN_GAP_MS, force: true }).length, 1, 'force 不等退避')
  })

  test('别的页面实例的条目：它还有动静就不抢，force 也不行；够久没动静才接手', () => {
    const e = entry({ owner: 'page-other', attempts: 1, lastTriedAt: NOW })
    const o = { owner: 'page-1', workflowId: 'wf-a' }
    assert.equal(retractDue([e], { ...o, now: NOW + RETRACT_STALE_MS - 1, force: true }).length, 0)
    assert.equal(retractDue([e], { ...o, now: NOW + RETRACT_STALE_MS }).length, 1)
  })

  test('接手别的页面实例的条目的「够久没动静」阈值可以调（staleMs）', () => {
    const e = entry({ owner: 'page-other', lastTriedAt: NOW })
    const o = { owner: 'page-1', workflowId: 'wf-a', staleMs: 1000 }
    assert.equal(retractDue([e], { ...o, now: NOW + 999 }).length, 0)
    assert.equal(retractDue([e], { ...o, now: NOW + 1000 }).length, 1, '用传入的阈值，不是默认的 45 秒')
    assert.equal(retractNextCheckIn([e], { ...o, now: NOW + 400 }), 600)
  })

  test('只看当前工作流的；本页面正在处理的不重复处理', () => {
    const mine = entry({ lastTriedAt: NOW - 100_000 })
    const other = entry({ id: 'queued-6', targetId: '6', workflowId: 'wf-b', lastTriedAt: NOW - 100_000 })
    const o = { owner: 'page-1', now: NOW }
    assert.deepEqual(retractDue([mine, other], { ...o, workflowId: 'wf-a' }).map(e => e.id), ['queued-5'])
    assert.deepEqual(retractDue([mine, other], o).map(e => e.id), ['queued-5', 'queued-6'], '不指定工作流就都看')
    assert.equal(retractDue([mine], { ...o, workflowId: 'wf-a', busy: new Set(['queued-5']) }).length, 0)
  })

  test('retractNextCheckIn：最近的一条还要等多久；到点的、在途的、别的工作流的不算；force 不影响定时', () => {
    const a = entry({ attempts: 2, lastTriedAt: NOW }) // 6 秒
    const b = entry({ id: 'queued-6', targetId: '6', attempts: 4, lastTriedAt: NOW }) // 24 秒
    const o = { owner: 'page-1', workflowId: 'wf-a' }
    assert.equal(retractNextCheckIn([a, b], { ...o, now: NOW + 1000 }), 5000)
    assert.equal(retractNextCheckIn([a, b], { ...o, now: NOW + 1000, force: true }), 5000)
    assert.equal(retractNextCheckIn([a, b], { ...o, now: NOW + 7000 }), 17_000, '第一条已到点，只剩第二条')
    assert.equal(retractNextCheckIn([a], { ...o, now: NOW + 6000 }), null, '恰好到点的归对账处理，不再排 0 毫秒的定时')
    assert.equal(retractNextCheckIn([a, b], { ...o, now: NOW + 1000, busy: new Set(['queued-5']) }), 23_000)
    assert.equal(retractNextCheckIn([a, b], { ...o, now: NOW + 1000, workflowId: 'wf-z' }), null)
    assert.equal(retractNextCheckIn([], { ...o, now: NOW }), null)
    const stranger = entry({ owner: 'page-other', lastTriedAt: NOW })
    assert.equal(retractNextCheckIn([stranger], { ...o, now: NOW + 5000 }), RETRACT_STALE_MS - 5000, '别人的按「够久没动静」算')
  })
})
