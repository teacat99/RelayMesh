// 运行：pnpm --dir frontend run test:unit
// 发送队列（#345）：提交先落盘、服务器确认后移除；页面中途死亡后只恢复「别的页面留下的、已经超过 45 秒」的条目；
// 存储写满 / 不可用 / 条目损坏都不影响提交本身。
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { DRAFT_PREFIX, type DraftStorage } from './localDraft'
import {
  OUTBOX_IMAGE_BUDGET_CHARS,
  OUTBOX_MAX_CHARS,
  OUTBOX_MAX_ENTRIES,
  OUTBOX_MAX_TOTAL_CHARS,
  OUTBOX_SCOPE_PREFIX,
  OUTBOX_STALE_MS,
  OUTBOX_TTL_MS,
  outboxBegin,
  outboxDone,
  outboxList,
  outboxNextStaleIn,
  outboxRecoverable,
  outboxScope,
  outboxTrim,
  packImages,
  type OutboxEntry,
  type OutboxImage,
} from './sendOutbox'

/** 内存版 localStorage：可限制总字符数模拟配额满。 */
class MemStorage implements DraftStorage {
  private m = new Map<string, string>()
  quota = Infinity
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
    let total = v.length
    for (const [kk, vv] of this.m) if (kk !== k) total += vv.length
    if (total > this.quota) throw new Error('QuotaExceededError')
    this.m.set(k, v)
  }
  removeItem(k: string) {
    this.m.delete(k)
  }
}

const NOW = 1_800_000_000_000
const input = (over: Partial<Parameters<typeof outboxBegin>[2]> = {}) => ({
  workflowId: 'wf-a',
  text: '这是一条还没发出去的话',
  presets: ['请继续'],
  images: [] as OutboxImage[],
  ...over,
})
const png = (n: number, extra: Record<string, unknown> = {}): OutboxImage => ({ data: 'x'.repeat(n), format: 'png', ...extra }) as OutboxImage
const field = (img: OutboxImage, name: string): unknown => (img as Record<string, unknown>)[name]

describe('outboxBegin / outboxDone：提交先落盘，确认后移除', () => {
  test('落盘后能列出，字段原样保存；done 之后没有了', () => {
    const s = new MemStorage()
    const t = outboxBegin(s, 'owner-1', input(), NOW)
    assert.equal(t.persisted, true)
    assert.equal(t.droppedImages, 0)
    const list = outboxList(s, NOW + 1000)
    assert.equal(list.length, 1)
    assert.equal(list[0].id, t.id)
    assert.equal(list[0].owner, 'owner-1')
    assert.equal(list[0].workflowId, 'wf-a')
    assert.equal(list[0].text, '这是一条还没发出去的话')
    assert.deepEqual(list[0].presets, ['请继续'])
    assert.equal(list[0].at, NOW)
    outboxDone(s, t.id)
    assert.deepEqual(outboxList(s, NOW + 2000), [])
  })

  test('存的是原始输入：调用方给什么就存什么（不替它拼追加规则）', () => {
    const s = new MemStorage()
    outboxBegin(s, 'o', input({ text: '只有我手打的部分', presets: [] }), NOW)
    assert.equal(outboxList(s, NOW)[0].text, '只有我手打的部分')
  })

  test('多条按提交时间从早到晚；done 只移除自己的那一条', () => {
    const s = new MemStorage()
    const a = outboxBegin(s, 'o', input({ text: 'A' }), NOW)
    const b = outboxBegin(s, 'o', input({ text: 'B' }), NOW + 5)
    assert.deepEqual(outboxList(s, NOW + 10).map(e => e.text), ['A', 'B'])
    outboxDone(s, a.id)
    assert.deepEqual(outboxList(s, NOW + 10).map(e => e.text), ['B'])
    outboxDone(s, b.id)
    assert.deepEqual(outboxList(s, NOW + 10), [])
  })

  test('存储不可用：返回票据（persisted=false），图片全算没存下，不抛异常', () => {
    const t = outboxBegin(null, 'o', input({ images: [png(10), png(10)] }), NOW)
    assert.equal(t.persisted, false)
    assert.equal(t.droppedImages, 2)
    assert.doesNotThrow(() => outboxDone(null, t.id))
    assert.deepEqual(outboxList(null, NOW), [])
  })

  test('配额写满：persisted=false，且不影响调用方（不抛异常）', () => {
    const s = new MemStorage()
    s.quota = 10
    const t = outboxBegin(s, 'o', input(), NOW)
    assert.equal(t.persisted, false)
    assert.deepEqual(outboxList(s, NOW), [])
  })

  test('传输用的引用字段不进队列（放回输入区时由输入区自己维护云端引用）', () => {
    const s = new MemStorage()
    outboxBegin(s, 'o', input({ images: [png(5, { draft_key: 'k1', draft_workflow_id: 'wf-a', key: 'content-key' })] }), NOW)
    const img = outboxList(s, NOW)[0].images[0]
    assert.equal(field(img, 'draft_key'), undefined)
    assert.equal(field(img, 'draft_workflow_id'), undefined)
    assert.equal(field(img, 'key'), 'content-key')
    assert.equal(img.data, 'xxxxx')
  })

  test('整条超长：丢图片只保文字再试一次，文字不丢', () => {
    const s = new MemStorage()
    // 单张图正好在图片预算之内，但加上文字后整条超过 OUTBOX_MAX_CHARS：第一次写 too_large，第二次只写文字
    const big = png(OUTBOX_IMAGE_BUDGET_CHARS)
    const text = 'y'.repeat(OUTBOX_MAX_CHARS - OUTBOX_IMAGE_BUDGET_CHARS + 100)
    const t = outboxBegin(s, 'o', input({ text, images: [big] }), NOW)
    assert.equal(t.persisted, true)
    assert.equal(t.droppedImages, 1)
    const e = outboxList(s, NOW)[0]
    assert.equal(e.text.length, text.length)
    assert.deepEqual(e.images, [])
    assert.equal(e.droppedImages, 1)
  })
})

describe('packImages：图片预算', () => {
  test('预算内全保留；没有正文的图片（只有云端引用或链接）不存', () => {
    const { kept, dropped } = packImages([png(10), { url: 'https://x/y.png' } as OutboxImage, { data: '' }, png(20)], 1000)
    assert.equal(kept.length, 2)
    assert.equal(dropped, 2)
  })

  test('超出预算的图片不存，前面的照常保留（按给出顺序占预算）', () => {
    const { kept, dropped } = packImages([png(600), png(600), png(300)], 1000)
    assert.deepEqual(kept.map(i => (i.data as string).length), [600, 300])
    assert.equal(dropped, 1)
  })
})

describe('outboxRecoverable：哪些算「被中断」', () => {
  const mk = (over: Partial<OutboxEntry>): OutboxEntry => ({
    id: 'i', owner: 'old-page', workflowId: 'wf-a', at: NOW, text: 't', presets: [], images: [], droppedImages: 0, ...over,
  })

  test('别的页面留下的、超过 45 秒的才算；自己页面里还在途的永远不算', () => {
    const entries = [
      mk({ id: 'mine', owner: 'me', at: NOW - 10 * 60_000 }),
      mk({ id: 'fresh', owner: 'other', at: NOW - 10_000 }),
      mk({ id: 'stale', owner: 'other', at: NOW - OUTBOX_STALE_MS }),
    ]
    assert.deepEqual(outboxRecoverable(entries, 'me', NOW).map(e => e.id), ['stale'])
  })

  test('只恢复对应工作流的；别的工作流留着等用户打开它', () => {
    const entries = [mk({ id: 'a', workflowId: 'wf-a', at: NOW - 60_000 }), mk({ id: 'b', workflowId: 'wf-b', at: NOW - 60_000 })]
    assert.deepEqual(outboxRecoverable(entries, 'me', NOW, 'wf-b').map(e => e.id), ['b'])
    assert.deepEqual(outboxRecoverable(entries, 'me', NOW).map(e => e.id), ['a', 'b'])
  })

  test('outboxNextStaleIn：最近一条「还没到点」的别页条目还要多久；没有就是 null', () => {
    const entries = [
      mk({ id: 'mine', owner: 'me', at: NOW - 1000 }),
      mk({ id: 'o1', owner: 'other', at: NOW - 40_000 }),
      mk({ id: 'o2', owner: 'other', at: NOW - 10_000 }),
      mk({ id: 'already', owner: 'other', at: NOW - 90_000 }),
      mk({ id: 'wrongwf', owner: 'other', workflowId: 'wf-z', at: NOW - 44_000 }),
    ]
    assert.equal(outboxNextStaleIn(entries, 'me', NOW, 'wf-a'), 5000)
    assert.equal(outboxNextStaleIn(entries, 'me', NOW, 'wf-z'), 1000)
    assert.equal(outboxNextStaleIn([mk({ id: 'x', owner: 'me' })], 'me', NOW), null)
    assert.equal(outboxNextStaleIn([], 'me', NOW), null)
  })
})

describe('outboxList：坏数据与过期', () => {
  test('损坏的 JSON、形状不对的条目被忽略并清掉，不影响好的条目', () => {
    const s = new MemStorage()
    outboxBegin(s, 'o', input({ text: '好的' }), NOW)
    s.setItem(DRAFT_PREFIX + outboxScope('bad1'), '{not json')
    s.setItem(DRAFT_PREFIX + outboxScope('bad2'), JSON.stringify({ v: 1, t: NOW, d: { id: 'bad2', text: 5 } }))
    const list = outboxList(s, NOW + 1)
    assert.deepEqual(list.map(e => e.text), ['好的'])
    assert.equal(s.getItem(DRAFT_PREFIX + outboxScope('bad1')), null)
    assert.equal(s.getItem(DRAFT_PREFIX + outboxScope('bad2')), null)
  })

  test('超过一周没人认领的条目作废', () => {
    const s = new MemStorage()
    outboxBegin(s, 'o', input(), NOW)
    assert.equal(outboxList(s, NOW + OUTBOX_TTL_MS - 1).length, 1)
    assert.equal(outboxList(s, NOW + OUTBOX_TTL_MS + 1).length, 0)
  })

  test('只看自己的作用域：别的本机草稿（确认卡备注等）不会被当成发送队列', () => {
    const s = new MemStorage()
    s.setItem(DRAFT_PREFIX + 'confirm:wf-a:Q9', JSON.stringify({ v: 1, t: NOW, d: { note: '备注' } }))
    outboxBegin(s, 'o', input(), NOW)
    assert.equal(outboxList(s, NOW).length, 1)
    assert.ok(s.getItem(DRAFT_PREFIX + 'confirm:wf-a:Q9'), '别的草稿原样保留')
    assert.ok(outboxScope('x').startsWith(OUTBOX_SCOPE_PREFIX))
  })
})

describe('队列自己的总量上限：不让没人认领的条目占满 localStorage', () => {
  test('超过条数上限：丢最旧的，新写入的那条一定在', () => {
    const s = new MemStorage()
    for (let i = 0; i <= OUTBOX_MAX_ENTRIES; i++) outboxBegin(s, 'o', input({ text: `第 ${i} 条` }), NOW + i)
    const list = outboxList(s, NOW + 1000)
    assert.equal(list.length, OUTBOX_MAX_ENTRIES)
    assert.equal(list[0].text, '第 1 条', '最旧的（第 0 条）被丢')
    assert.equal(list[list.length - 1].text, `第 ${OUTBOX_MAX_ENTRIES} 条`)
  })

  test('超过总字符上限：丢最旧的，直到回到上限内', () => {
    const s = new MemStorage()
    const big = (tag: string) => tag + 'y'.repeat(1_200_000)
    outboxBegin(s, 'o', input({ text: big('A') }), NOW)
    outboxBegin(s, 'o', input({ text: big('B') }), NOW + 1)
    assert.equal(outboxList(s, NOW + 10).length, 2, '两条 ≈2.4M 字符，没超过 ' + OUTBOX_MAX_TOTAL_CHARS)
    outboxBegin(s, 'o', input({ text: big('C') }), NOW + 2)
    assert.deepEqual(outboxList(s, NOW + 10).map(e => e.text[0]), ['B', 'C'])
  })

  test('outboxTrim 不碰别的草稿；存储不可用返回 0', () => {
    const s = new MemStorage()
    s.setItem(DRAFT_PREFIX + 'confirm:wf-a:Q9', JSON.stringify({ v: 1, t: NOW, d: { note: 'x'.repeat(500) } }))
    outboxBegin(s, 'o', input(), NOW)
    assert.equal(outboxTrim(s), 0)
    assert.ok(s.getItem(DRAFT_PREFIX + 'confirm:wf-a:Q9'))
    assert.equal(outboxTrim(null), 0)
  })
})
