// 运行：pnpm --dir frontend run test:unit
// 阅读位置记忆（#402）的纯逻辑：挑锚点、到达策略、记忆表。接线（PreviewMessageList / FeedbackView）的源码结构测试在
// readingMemoryWiring.test.ts，真实浏览器里的还原精度在 scripts/e2e-terminal/e2e/preview-switch-restore.mjs。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  MAX_REMEMBERED_READINGS,
  READING_BOTTOM_PX,
  createReadingMemory,
  isAtBottom,
  latestPendingId,
  pickAnchor,
  planArrival,
  type AnchorCandidate,
  type ReadingSnap,
} from './readingMemory'

const cand = (key: string, top: number, bottom: number, kind: 'round' | 'block' = 'block', ms = 0): AnchorCandidate => ({ kind, key, ms, top, bottom })

const snap = (over: Partial<ReadingSnap> = {}): ReadingSnap => ({
  wf: 'wf-a',
  atBottom: false,
  anchor: { kind: 'round', key: 's1', ms: 1 },
  offset: -40,
  pendingId: null,
  awayMs: null,
  savedAt: 0,
  ...over,
})

describe('pickAnchor：视口顶边所在的条目', () => {
  it('条目盖着顶边：取它，偏移 = 条目顶边 - 视口顶边（在上方为负）', () => {
    const r = pickAnchor([cand('a', -900, -300), cand('b', -300, 500), cand('c', 500, 900)], 0)
    assert.deepEqual(r?.anchor.key, 'b')
    assert.equal(r?.offset, -300)
  })

  it('条目很高（一张几万 px 的待答复卡）：偏移就是很大的负数，原样记下', () => {
    const r = pickAnchor([cand('card', -20227, 2800, 'round')], 0)
    assert.equal(r?.anchor.kind, 'round')
    assert.equal(r?.offset, -20227)
  })

  it('嵌套：一轮里夹着间隙块，取最里层盖着顶边的那个（文档顺序里最后一个）', () => {
    const items = [
      cand('s-round', -5000, 3000, 'round'),
      cand('blk1', -4000, -3500),
      cand('blk2', -100, 200), // 盖着顶边
      cand('blk3', 200, 700),
    ]
    const r = pickAnchor(items, 0)
    assert.equal(r?.anchor.key, 'blk2')
    assert.equal(r?.offset, -100)
  })

  it('嵌套：顶边落在内层块之后、外层轮的后半段：取外层的轮（不取很远的下一个条目）', () => {
    const items = [cand('r', -5000, 3000, 'round'), cand('blk', -4000, -3500), cand('next', 3000, 3400)]
    const r = pickAnchor(items, 0)
    assert.equal(r?.anchor.key, 'r')
    assert.equal(r?.offset, -5000)
  })

  it('顶边落在条目之间的空隙里：取顶边下面的第一个条目（偏移为正）', () => {
    const r = pickAnchor([cand('a', -500, -20), cand('b', 24, 400), cand('c', 424, 900)], 0)
    assert.equal(r?.anchor.key, 'b')
    assert.equal(r?.offset, 24)
  })

  it('顶边在第一个条目之上（列表顶部有留白）：取第一个条目', () => {
    const r = pickAnchor([cand('a', 32, 400), cand('b', 424, 900)], 0)
    assert.equal(r?.anchor.key, 'a')
    assert.equal(r?.offset, 32)
  })

  it('顶边在所有条目之下（内容比视口短 / 已滚过最后一个条目）：取最后一个', () => {
    const r = pickAnchor([cand('a', -900, -600), cand('b', -600, -200)], 0)
    assert.equal(r?.anchor.key, 'b')
    assert.equal(r?.offset, -600)
  })

  it('上一个条目的底边恰好落在顶边上：不算盖着，取下一个条目（偏移 0）', () => {
    const r = pickAnchor([cand('a', -400, 0), cand('b', 0, 300)], 0)
    assert.equal(r?.anchor.key, 'b')
    assert.equal(r?.offset, 0)
  })

  it('亚像素误差：上一个条目的底边只越过顶边 0.6px，下一个条目的顶边在 0.6px：取下一个（更贴近视口顶）', () => {
    const r = pickAnchor([cand('a', -400, 0.6), cand('b', 0.6, 300)], 0)
    assert.equal(r?.anchor.key, 'b')
    assert.equal(r?.offset, 0.6)
  })

  it('没有高度的条目不参与（display:none 的矩形坐标是 0）', () => {
    const r = pickAnchor([cand('ghost', 0, 0), cand('a', -50, 300)], 0)
    assert.equal(r?.anchor.key, 'a')
  })

  it('一个条目都量不到：null', () => {
    assert.equal(pickAnchor([], 0), null)
    assert.equal(pickAnchor([cand('ghost', 10, 10)], 0), null)
  })

  it('记下条目的种类与时间', () => {
    const r = pickAnchor([cand('stack-x', -10, 300, 'block', 1700000000000)], 0)
    assert.deepEqual(r?.anchor, { kind: 'block', key: 'stack-x', ms: 1700000000000 })
  })
})

describe('latestPendingId / isAtBottom', () => {
  it('取最新的待答复轮次；没有返回 null', () => {
    assert.equal(latestPendingId([{ session_id: 'a', status: 'completed' }, { session_id: 'b', status: 'pending' }, { session_id: 'c', status: 'completed' }]), 'b')
    assert.equal(latestPendingId([{ session_id: 'a', status: 'pending' }, { session_id: 'b', status: 'pending' }]), 'b')
    assert.equal(latestPendingId([{ session_id: 'a', status: 'completed' }]), null)
    assert.equal(latestPendingId([]), null)
  })

  it(`离底 ${READING_BOTTOM_PX}px 以内算停在底部，超过一点就不算`, () => {
    assert.equal(isAtBottom({ scrollHeight: 5000, scrollTop: 4337, clientHeight: 663 }), true) // 离底 0
    assert.equal(isAtBottom({ scrollHeight: 5000, scrollTop: 4337 - READING_BOTTOM_PX, clientHeight: 663 }), true)
    assert.equal(isAtBottom({ scrollHeight: 5000, scrollTop: 4337 - READING_BOTTOM_PX - 1, clientHeight: 663 }), false)
    assert.equal(isAtBottom({ scrollHeight: 300, scrollTop: 0, clientHeight: 663 }), true) // 内容比视口短
  })
})

describe('planArrival：切回会话怎么定位', () => {
  it('没有记忆：老规则（default）', () => {
    assert.equal(planArrival(undefined, null), 'default')
    assert.equal(planArrival(undefined, 'p1'), 'default')
  })

  it('离开时停在中间、没有新的待答复：还原', () => {
    assert.equal(planArrival(snap(), null), 'restore')
  })

  it('离开时停在中间、待答复的还是同一张：还原（不再飞到卡的开头）', () => {
    assert.equal(planArrival(snap({ pendingId: 'p1' }), 'p1'), 'restore')
  })

  it('离开时停在中间、现在有另一张待答复卡（没读过的新提问）：老规则（去那张卡的开头）', () => {
    assert.equal(planArrival(snap({ pendingId: 'p1' }), 'p2'), 'default')
    assert.equal(planArrival(snap({ pendingId: null }), 'p2'), 'default')
  })

  it('离开时停在中间、待答复卡已经处理掉了（现在没有待答复）：照样还原', () => {
    assert.equal(planArrival(snap({ pendingId: 'p1' }), null), 'restore')
  })

  it('离开时停在底部：回来仍贴底（含待答复还是同一张）', () => {
    assert.equal(planArrival(snap({ atBottom: true, anchor: null }), null), 'bottom')
    assert.equal(planArrival(snap({ atBottom: true, pendingId: 'p1' }), 'p1'), 'bottom')
  })

  it('离开时停在底部、现在有新的待答复卡：老规则（新提问要从头读）', () => {
    assert.equal(planArrival(snap({ atBottom: true, pendingId: null }), 'p9'), 'default')
  })

  it('不在底部却没有锚点（离开时一个条目都量不到）：老规则', () => {
    assert.equal(planArrival(snap({ anchor: null }), null), 'default')
  })
})

describe('记忆表', () => {
  it('记下、取回、忘掉', () => {
    const m = createReadingMemory()
    assert.equal(m.recall('wf-a'), undefined)
    m.remember(snap({ wf: 'wf-a', offset: -1 }))
    assert.equal(m.recall('wf-a')?.offset, -1)
    m.forget('wf-a')
    assert.equal(m.recall('wf-a'), undefined)
    assert.equal(m.size(), 0)
  })

  it('同一个会话再记一次是覆盖，不是新增', () => {
    const m = createReadingMemory()
    m.remember(snap({ offset: -1 }))
    m.remember(snap({ offset: -2 }))
    assert.equal(m.size(), 1)
    assert.equal(m.recall('wf-a')?.offset, -2)
  })

  it('超过上限丢最久没碰的；被取回（recall）算碰过', () => {
    const m = createReadingMemory(3)
    for (const wf of ['a', 'b', 'c']) m.remember(snap({ wf }))
    m.recall('a') // a 变成最新，b 成了最久没碰的
    m.remember(snap({ wf: 'd' }))
    assert.equal(m.size(), 3)
    assert.equal(m.recall('b'), undefined)
    assert.ok(m.recall('a') && m.recall('c') && m.recall('d'))
  })

  it('默认上限与常量一致，大量会话不会无限增长', () => {
    const m = createReadingMemory()
    for (let i = 0; i < MAX_REMEMBERED_READINGS + 50; i++) m.remember(snap({ wf: `wf-${i}` }))
    assert.equal(m.size(), MAX_REMEMBERED_READINGS)
    assert.equal(m.recall('wf-0'), undefined)
    assert.ok(m.recall(`wf-${MAX_REMEMBERED_READINGS + 49}`))
  })
})
