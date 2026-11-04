// 运行：pnpm --dir frontend run test:unit
// 侧栏手动顺序（#318）的纯函数：新条目在最前、不再自动改序（含跨天）、置顶分组、移动 / 落点换算、同级兄弟、写回整理、
// 409 重放、看不见的「在等你」提醒统计。界面接线（拖动手势、整理模式、菜单、边缘提示）由 e2e 套件 sidebar-order 守住。
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import {
  SIDEBAR_ORDER_MAX_KEYS,
  applyMove,
  composeFullOrder,
  legacyCompare,
  legacySnapshotKeys,
  normalizeForSave,
  orderKey,
  planDrop,
  planMove,
  replayMoves,
  indicatorY,
  siblingsOf,
  slotFromPointer,
  sortByManualOrder,
  summarizeAttentionEdges,
  type AttentionRow,
  type DisplayRow,
  type OrderItem,
} from './sidebarOrder'

function item(id: string, created: string, first?: string, type: 'feedback' | 'task' = 'feedback'): OrderItem {
  return { id, type, created_at: created, first_created_at: first }
}
const none = () => false
const ids = (xs: OrderItem[]) => xs.map(x => x.id)

// 本地时区的一天里的几个时刻（用本地构造避免 UTC 偏移让测试依赖机器时区）
const at = (day: number, hour: number, min = 0) => new Date(2026, 10, day, hour, min, 0).toISOString()

describe('orderKey', () => {
  it('类型前缀 + 编号，两类条目共用一张表不会撞', () => {
    assert.equal(orderKey({ type: 'feedback', id: 'wf-1' }), 'feedback:wf-1')
    assert.equal(orderKey({ type: 'task', id: '12' }), 'task:12')
    assert.notEqual(orderKey({ type: 'feedback', id: '12' }), orderKey({ type: 'task', id: '12' }))
  })
})

describe('legacyCompare / legacySnapshotKeys（升级当天的一次性快照，沿用 D-141 的口径）', () => {
  it('最新一轮所在的自然日越新越靠前；同日按初次创建倒序；再按最新一轮倒序', () => {
    const today1 = item('a', at(4, 9), at(4, 9))
    const today2 = item('b', at(4, 15), at(4, 8)) // 同一天里更早创建、但最近有新一轮
    const yesterdayRevived = item('c', at(4, 1), at(3, 10)) // 昨天创建、今天凌晨来了新一轮
    const older = item('d', at(2, 12), at(2, 12))
    const keys = legacySnapshotKeys([older, today1, yesterdayRevived, today2])
    // 今天：a（first 09:00）排在 b（first 08:00）之前，c（今天 01:00 的新一轮，first 昨天）在今天之内排在 first 更晚的之后
    assert.deepEqual(keys, ['feedback:a', 'feedback:b', 'feedback:c', 'feedback:d'])
  })

  it('同时刻时按键升序兜底，结果与输入顺序无关', () => {
    const a = item('a', at(4, 9), at(4, 9))
    const b = item('b', at(4, 9), at(4, 9))
    assert.deepEqual(legacySnapshotKeys([b, a]), legacySnapshotKeys([a, b]))
    assert.ok(legacyCompare(a, b) < 0)
  })

  it('已归档等「当前看不见」的条目也在快照里（它们要有位置）、重复条目只留一个', () => {
    const keys = legacySnapshotKeys([item('x', at(4, 9)), item('x', at(4, 9)), item('y', at(3, 9), undefined, 'task')])
    assert.deepEqual(keys, ['feedback:x', 'task:y'])
  })

  it('缺少 / 无法解析的时间当作最旧，不抛错', () => {
    const keys = legacySnapshotKeys([item('bad', 'not-a-date'), item('ok', at(4, 9))])
    assert.deepEqual(keys, ['feedback:ok', 'feedback:bad'])
  })
})

describe('composeFullOrder（新条目在最前、键表原样）', () => {
  it('不在键表里的新条目按创建时间倒序排在最前，后面接键表', () => {
    const items = [item('old1', at(1, 9)), item('old2', at(1, 8)), item('new1', at(4, 9)), item('new2', at(4, 10))]
    const full = composeFullOrder(items, ['feedback:old2', 'feedback:old1'])
    assert.deepEqual(full, ['feedback:new2', 'feedback:new1', 'feedback:old2', 'feedback:old1'])
  })

  it('键表里当前看不见的键（已归档 / 回收站）原地保留，回来时回到原来的位置', () => {
    const keys = ['feedback:a', 'feedback:gone', 'feedback:b']
    const full = composeFullOrder([item('a', at(4, 9)), item('b', at(4, 8))], keys)
    assert.deepEqual(full, ['feedback:a', 'feedback:gone', 'feedback:b'])
    // gone 回来了：仍在 a 与 b 之间
    const back = composeFullOrder([item('a', at(4, 9)), item('gone', at(1, 1)), item('b', at(4, 8))], keys)
    assert.deepEqual(back, ['feedback:a', 'feedback:gone', 'feedback:b'])
  })

  it('键表里的重复键只留第一个；条目重复也只算一次', () => {
    const full = composeFullOrder([item('a', at(4, 9)), item('a', at(4, 9))], ['feedback:b', 'feedback:b'])
    assert.deepEqual(full, ['feedback:a', 'feedback:b'])
  })

  it('空键表：全部都是新条目，按创建时间倒序', () => {
    const full = composeFullOrder([item('x', at(1, 9)), item('y', at(4, 9))], [])
    assert.deepEqual(full, ['feedback:y', 'feedback:x'])
  })
})

describe('sortByManualOrder（不再自动改序）', () => {
  const base = [item('a', at(4, 9), at(4, 9)), item('b', at(4, 8), at(4, 8)), item('c', at(3, 9), at(3, 9))]
  const keys = ['feedback:c', 'feedback:a', 'feedback:b'] // 用户手动摆成 c, a, b

  it('按键表排，与时间无关', () => {
    assert.deepEqual(ids(sortByManualOrder(base, keys, none)), ['c', 'a', 'b'])
  })

  it('旧条目来了新一轮（含跨天）位置不变——这是 #5342 的核心', () => {
    const revived = [item('a', at(4, 9), at(4, 9)), item('b', at(4, 8), at(4, 8)), item('c', at(5, 23, 59), at(3, 9))]
    assert.deepEqual(ids(sortByManualOrder(revived, keys, none)), ['c', 'a', 'b'])
    const nextDay = [item('a', at(4, 9), at(4, 9)), item('b', at(6, 8), at(4, 8)), item('c', at(3, 9), at(3, 9))]
    assert.deepEqual(ids(sortByManualOrder(nextDay, keys, none)), ['c', 'a', 'b'])
  })

  it('新会话默认在最上面（置顶组之下），且之后顺序稳定', () => {
    const withNew = [...base, item('n', at(5, 9), at(5, 9))]
    assert.deepEqual(ids(sortByManualOrder(withNew, keys, none)), ['n', 'c', 'a', 'b'])
    // 新条目自己后来来了新一轮、比谁都新，也不再动
    const later = withNew.map(x => (x.id === 'n' ? { ...x, created_at: at(9, 9) } : x))
    assert.deepEqual(ids(sortByManualOrder(later, keys, none)), ['n', 'c', 'a', 'b'])
  })

  it('置顶是展示分组：置顶在前，两组各自保持完整顺序里的相对次序，不改键表', () => {
    const pinned = (id: string) => id === 'b'
    assert.deepEqual(ids(sortByManualOrder(base, keys, pinned)), ['b', 'c', 'a'])
  })

  it('结果与输入顺序无关（确定性）', () => {
    const shuffled = [base[2], base[0], base[1]]
    assert.deepEqual(ids(sortByManualOrder(shuffled, keys, none)), ids(sortByManualOrder(base, keys, none)))
  })

  it('不修改入参', () => {
    const copy = JSON.stringify(base)
    const keysCopy = [...keys]
    sortByManualOrder(base, keys, none)
    assert.equal(JSON.stringify(base), copy)
    assert.deepEqual(keys, keysCopy)
  })

  it('任务条目与会话条目共用一张键表', () => {
    const mixed = [item('1', at(4, 9), undefined, 'task'), item('1', at(4, 8)), item('2', at(4, 7), undefined, 'task')]
    const order = ['task:2', 'feedback:1', 'task:1']
    const sorted = sortByManualOrder(mixed, order, none)
    assert.deepEqual(sorted.map(orderKey), order)
  })
})

describe('applyMove', () => {
  const full = ['k:a', 'k:b', 'k:c', 'k:d', 'k:e']

  it('放到某个邻居之前 / 之后', () => {
    assert.deepEqual(applyMove(full, { key: 'k:e', anchor: 'k:b', where: 'before' }), ['k:a', 'k:e', 'k:b', 'k:c', 'k:d'])
    assert.deepEqual(applyMove(full, { key: 'k:a', anchor: 'k:c', where: 'after' }), ['k:b', 'k:c', 'k:a', 'k:d', 'k:e'])
  })

  it('anchor 为 null：before = 最前，after = 最后', () => {
    assert.deepEqual(applyMove(full, { key: 'k:c', anchor: null, where: 'before' }), ['k:c', 'k:a', 'k:b', 'k:d', 'k:e'])
    assert.deepEqual(applyMove(full, { key: 'k:c', anchor: null, where: 'after' }), ['k:a', 'k:b', 'k:d', 'k:e', 'k:c'])
  })

  it('只动被移动的那一个键：隐藏的键相对位置不变', () => {
    const withHidden = ['k:a', 'h:1', 'k:b', 'h:2', 'k:c']
    // 看得见的是 a b c；把 c 放到 a 之前，h:1 / h:2 仍保持 h:1 在 b 之前、h:2 在 b 之后
    assert.deepEqual(applyMove(withHidden, { key: 'k:c', anchor: 'k:a', where: 'before' }), ['k:c', 'k:a', 'h:1', 'k:b', 'h:2'])
  })

  it('键不在表里或锚点找不到：原样返回副本，不猜位置', () => {
    assert.deepEqual(applyMove(full, { key: 'k:zzz', anchor: 'k:a', where: 'before' }), full)
    assert.deepEqual(applyMove(full, { key: 'k:a', anchor: 'k:zzz', where: 'before' }), full)
    assert.deepEqual(applyMove(full, { key: 'k:a', anchor: 'k:a', where: 'before' }), full)
    assert.notEqual(applyMove(full, { key: 'k:zzz', anchor: null, where: 'before' }), full)
  })

  it('不修改入参', () => {
    const copy = [...full]
    applyMove(full, { key: 'k:e', anchor: 'k:a', where: 'before' })
    assert.deepEqual(full, copy)
  })
})

describe('planMove（菜单：上移 / 下移 / 移到最上 / 最下）', () => {
  const sib = ['s:1', 's:2', 's:3', 's:4']

  it('上移 / 下移是相邻交换', () => {
    const op = planMove(sib, 's:3', 'up')!
    assert.deepEqual(applyMove(sib, op), ['s:1', 's:3', 's:2', 's:4'])
    const op2 = planMove(sib, 's:2', 'down')!
    assert.deepEqual(applyMove(sib, op2), ['s:1', 's:3', 's:2', 's:4'])
  })

  it('移到最上 / 最下', () => {
    assert.deepEqual(applyMove(sib, planMove(sib, 's:3', 'top')!), ['s:3', 's:1', 's:2', 's:4'])
    assert.deepEqual(applyMove(sib, planMove(sib, 's:2', 'bottom')!), ['s:1', 's:3', 's:4', 's:2'])
  })

  it('在边界上、兄弟不足两个、键不在兄弟里：返回 null', () => {
    assert.equal(planMove(sib, 's:1', 'up'), null)
    assert.equal(planMove(sib, 's:1', 'top'), null)
    assert.equal(planMove(sib, 's:4', 'down'), null)
    assert.equal(planMove(sib, 's:4', 'bottom'), null)
    assert.equal(planMove(['s:1'], 's:1', 'down'), null)
    assert.equal(planMove(sib, 's:99', 'up'), null)
  })
})

describe('planDrop（拖动落点换算）', () => {
  const sib = ['s:1', 's:2', 's:3', 's:4']

  it('落在「去掉自己之后」的第 slot 个缝', () => {
    // 把 s:1 拖到 s:3 和 s:4 之间：rest = [2,3,4]，缝 2
    assert.deepEqual(applyMove(sib, planDrop(sib, 's:1', 2)!), ['s:2', 's:3', 's:1', 's:4'])
    // 拖到最前 / 最后
    assert.deepEqual(applyMove(sib, planDrop(sib, 's:3', 0)!), ['s:3', 's:1', 's:2', 's:4'])
    assert.deepEqual(applyMove(sib, planDrop(sib, 's:2', 3)!), ['s:1', 's:3', 's:4', 's:2'])
  })

  it('放回原位返回 null（不产生写入）', () => {
    assert.equal(planDrop(sib, 's:2', 1), null)
    assert.equal(planDrop(sib, 's:1', 0), null)
    assert.equal(planDrop(sib, 's:4', 3), null)
  })

  it('slot 越界时收到边界；只有自己一个兄弟时返回 null', () => {
    assert.deepEqual(applyMove(sib, planDrop(sib, 's:1', 99)!), ['s:2', 's:3', 's:4', 's:1'])
    assert.deepEqual(applyMove(sib, planDrop(sib, 's:4', -5)!), ['s:4', 's:1', 's:2', 's:3'])
    assert.equal(planDrop(['s:1'], 's:1', 0), null)
    assert.equal(planDrop(sib, 's:99', 0), null)
  })

  it('任意次拖动之后键表始终是同一批键的排列（不丢、不重）', () => {
    let full = ['a', 'b', 'c', 'd', 'e', 'f']
    const universe = [...full].sort()
    let seed = 7
    const rand = (n: number) => {
      seed = (seed * 1103515245 + 12345) & 0x7fffffff
      return seed % n
    }
    for (let i = 0; i < 300; i++) {
      const key = full[rand(full.length)]
      const op = planDrop(full, key, rand(full.length))
      if (op) full = applyMove(full, op)
      assert.deepEqual([...full].sort(), universe)
    }
  })
})

describe('siblingsOf', () => {
  const rows: DisplayRow[] = [
    { key: 'f:p1', pinned: true, parentKey: null },
    { key: 'f:p2', pinned: true, parentKey: null },
    { key: 'f:m1', pinned: false, parentKey: null },
    { key: 'f:b1', pinned: false, parentKey: 'f:m1' },
    { key: 'f:b2', pinned: false, parentKey: 'f:m1' },
    { key: 'f:m2', pinned: false, parentKey: null },
    { key: 'f:b3', pinned: false, parentKey: 'f:m2' },
  ]

  it('顶层条目的兄弟是同一置顶组里的顶层行（拖动不能跨过两组的界线）', () => {
    assert.deepEqual(siblingsOf(rows, 'f:p1'), ['f:p1', 'f:p2'])
    assert.deepEqual(siblingsOf(rows, 'f:m2'), ['f:m1', 'f:m2'])
  })

  it('分支的兄弟只是同一个主会话下的分支', () => {
    assert.deepEqual(siblingsOf(rows, 'f:b1'), ['f:b1', 'f:b2'])
    assert.deepEqual(siblingsOf(rows, 'f:b3'), ['f:b3'])
  })

  it('同一个主会话下，置顶的分支与没置顶的分支也是两组（置顶永远在前，跨组的移动看不出变化）', () => {
    const withPinnedBranch: DisplayRow[] = [
      { key: 'f:m', pinned: false, parentKey: null },
      { key: 'f:bp', pinned: true, parentKey: 'f:m' },
      { key: 'f:b1', pinned: false, parentKey: 'f:m' },
      { key: 'f:b2', pinned: false, parentKey: 'f:m' },
    ]
    assert.deepEqual(siblingsOf(withPinnedBranch, 'f:bp'), ['f:bp'])
    assert.deepEqual(siblingsOf(withPinnedBranch, 'f:b2'), ['f:b1', 'f:b2'])
  })

  it('键不在展示行里（被折叠 / 被过滤）返回空数组', () => {
    assert.deepEqual(siblingsOf(rows, 'f:nope'), [])
  })
})

describe('slotFromPointer / indicatorY（拖动落点的换算）', () => {
  // 三个兄弟（已去掉被拖的那一行），每个 40 高、间隔 4：[0,40] [44,84] [88,128]
  const boxes = [
    { top: 0, bottom: 40 },
    { top: 44, bottom: 84 },
    { top: 88, bottom: 128 },
  ]

  it('指针过了兄弟的中线才算越过它', () => {
    assert.equal(slotFromPointer(boxes, -10), 0)
    assert.equal(slotFromPointer(boxes, 19), 0)
    assert.equal(slotFromPointer(boxes, 21), 1)
    assert.equal(slotFromPointer(boxes, 63), 1)
    assert.equal(slotFromPointer(boxes, 65), 2)
    assert.equal(slotFromPointer(boxes, 107), 2)
    assert.equal(slotFromPointer(boxes, 109), 3)
    assert.equal(slotFromPointer(boxes, 5000), 3)
  })

  it('没有兄弟时永远是 0', () => {
    assert.equal(slotFromPointer([], 100), 0)
  })

  it('一个主会话连同它下面的分支算一个盒子：中线是整个范围的中点', () => {
    const group = [{ top: 0, bottom: 120 }, { top: 124, bottom: 164 }]
    assert.equal(slotFromPointer(group, 59), 0)
    assert.equal(slotFromPointer(group, 61), 1)
  })

  it('指示线画在缝之前那一行的上沿；最后一个缝画在最后一行的下沿', () => {
    assert.equal(indicatorY(boxes, 0), 0)
    assert.equal(indicatorY(boxes, 1), 44)
    assert.equal(indicatorY(boxes, 2), 88)
    assert.equal(indicatorY(boxes, 3), 128)
    assert.equal(indicatorY([], 0), null)
  })

  it('与 planDrop 配合：指针在被拖行自己身上时是「放回原位」（返回 null）', () => {
    // 被拖的是 b（兄弟列表 a b c d）；rest = a c d，盒子按展示位置（b 的原位仍在 44..84，不在 boxes 里）
    const rest = [{ top: 0, bottom: 40 }, { top: 88, bottom: 128 }, { top: 132, bottom: 172 }]
    const siblings = ['a', 'b', 'c', 'd']
    // 指针在 b 原位（y=64）：越过了 a 的中线，没越过 c 的中线 → slot 1 → 放回原位
    assert.equal(planDrop(siblings, 'b', slotFromPointer(rest, 64)), null)
    // 指针拖到最后 → 放到 d 之后
    assert.deepEqual(planDrop(siblings, 'b', slotFromPointer(rest, 400)), { key: 'b', anchor: 'd', where: 'after' })
    // 指针拖到最前 → 放到 a 之前
    assert.deepEqual(planDrop(siblings, 'b', slotFromPointer(rest, -5)), { key: 'b', anchor: 'a', where: 'before' })
  })
})

describe('normalizeForSave', () => {
  it('去重并保持顺序', () => {
    assert.deepEqual(normalizeForSave(['a', 'b', 'a', 'c'], new Set(['a', 'b', 'c'])), ['a', 'b', 'c'])
  })

  it('超过上限时先丢当前看不见的键（从尾部起），再不够才截尾；看得见的键尽量保住', () => {
    const full = ['p1', 'h1', 'p2', 'h2', 'p3']
    const present = new Set(['p1', 'p2', 'p3'])
    assert.deepEqual(normalizeForSave(full, present, 4), ['p1', 'h1', 'p2', 'p3'])
    assert.deepEqual(normalizeForSave(full, present, 3), ['p1', 'p2', 'p3'])
    assert.deepEqual(normalizeForSave(full, present, 2), ['p1', 'p2'])
  })

  it('没超限时绝不顺手清理看不见的键（它们是取消归档 / 恢复时回到原位的依据）', () => {
    const full = ['p1', 'h1', 'p2']
    assert.deepEqual(normalizeForSave(full, new Set(['p1', 'p2'])), full)
  })

  it('默认上限与服务端一致', () => {
    assert.equal(SIDEBAR_ORDER_MAX_KEYS, 5000)
    const many = Array.from({ length: 5003 }, (_, i) => `k${i}`)
    assert.equal(normalizeForSave(many, new Set()).length, 5000)
  })
})

describe('replayMoves（409 之后在服务器最新的键表上重做本地的移动）', () => {
  const items = [item('a', at(4, 1)), item('b', at(4, 2)), item('c', at(4, 3)), item('d', at(4, 4))]

  it('本地移动 + 别的设备的改动都保留', () => {
    // 本地依据的是 [a b c d]，用户把 d 拖到 a 之前；与此同时另一台设备把 c 拖到了最前，服务器键表变成 [c a b d]
    const ops = [{ key: 'feedback:d', anchor: 'feedback:a', where: 'before' as const }]
    const full = replayMoves(items, ['feedback:c', 'feedback:a', 'feedback:b', 'feedback:d'], ops)
    assert.deepEqual(full, ['feedback:c', 'feedback:d', 'feedback:a', 'feedback:b'])
  })

  it('多次移动按顺序重放，最后一次移动不丢', () => {
    const ops = [
      { key: 'feedback:a', anchor: null, where: 'after' as const },
      { key: 'feedback:b', anchor: 'feedback:a', where: 'after' as const },
    ]
    const full = replayMoves(items, ['feedback:a', 'feedback:b', 'feedback:c', 'feedback:d'], ops)
    assert.deepEqual(full, ['feedback:c', 'feedback:d', 'feedback:a', 'feedback:b'])
  })

  it('锚点已不存在的移动被跳过，不会把别的键搬走', () => {
    const ops = [{ key: 'feedback:d', anchor: 'feedback:zzz', where: 'before' as const }]
    const full = replayMoves(items, ['feedback:a', 'feedback:b', 'feedback:c', 'feedback:d'], ops)
    assert.deepEqual(full, ['feedback:a', 'feedback:b', 'feedback:c', 'feedback:d'])
  })

  it('服务器键表还是空的（别的设备还没写过）：新条目先按创建时间排，再套本地移动', () => {
    const full = replayMoves(items, [], [{ key: 'feedback:a', anchor: null, where: 'before' }])
    assert.deepEqual(full, ['feedback:a', 'feedback:d', 'feedback:c', 'feedback:b'])
  })
})

describe('summarizeAttentionEdges（看不见的「在等你」提醒）', () => {
  // 滚动区可视范围 100–300，每行高 50
  const row = (key: string, level: AttentionRow['level'], top: number | null): AttentionRow => ({
    key,
    level,
    top,
    bottom: top === null ? null : top + 50,
  })

  it('看得见的行不算；上方、下方分开统计', () => {
    const rows = [row('r0', 'waiting', 0), row('r1', 'unread', 40), row('r2', 'waiting', 150), row('r3', 'waiting', 320), row('r4', 'unread', 400)]
    const edges = summarizeAttentionEdges(rows, 100, 300)
    assert.equal(edges.above.count, 2)
    assert.equal(edges.above.waiting, 1)
    assert.equal(edges.above.unread, 1)
    assert.equal(edges.below.count, 2)
    assert.equal(edges.below.waiting, 1)
    assert.equal(edges.below.unread, 1)
  })

  it('提示条的主色：有在等你取在等你，否则退一步取未读；点击目标是同档里离可视区最近的一行', () => {
    const rows = [
      row('r0', 'waiting', -200),
      row('r1', 'waiting', -100), // 上方最近的在等你
      row('r2', 'unread', 20), // 比 r1 更近，但档位低
      row('r5', 'unread', 320), // 下方最近的未读（下方没有在等你）
      row('r6', 'unread', 500),
    ]
    const edges = summarizeAttentionEdges(rows, 100, 300)
    assert.equal(edges.above.tone, 'waiting')
    assert.equal(edges.above.nearestKey, 'r1')
    assert.equal(edges.below.tone, 'unread')
    assert.equal(edges.below.nearestKey, 'r5')
  })

  it('下方的在等你：最靠前的那一行是目标', () => {
    const rows = [row('r4', 'waiting', 400), row('r5', 'waiting', 450)]
    assert.equal(summarizeAttentionEdges(rows, 100, 300).below.nearestKey, 'r4')
  })

  it('还没渲染的行（top / bottom 为 null）一律算在下面', () => {
    const rows = [row('r1', 'waiting', 150), row('r9', 'waiting', null)]
    const edges = summarizeAttentionEdges(rows, 100, 300)
    assert.equal(edges.above.count, 0)
    assert.equal(edges.below.count, 1)
    assert.equal(edges.below.nearestKey, 'r9')
  })

  it('可见部分不到一半算看不见，过半算看得见', () => {
    const half = summarizeAttentionEdges([row('r', 'waiting', 80)], 100, 300) // 可见 30/50 = 60%
    assert.equal(half.above.count + half.below.count, 0)
    const hidden = summarizeAttentionEdges([row('r', 'waiting', 60)], 100, 300) // 可见 10/50 = 20%
    assert.equal(hidden.above.count, 1)
    const bottomHidden = summarizeAttentionEdges([row('r', 'waiting', 290)], 100, 300) // 可见 10/50
    assert.equal(bottomHidden.below.count, 1)
  })

  it('没有提醒的行（level 为 null）不统计；没有任何提醒时两边都是空', () => {
    const edges = summarizeAttentionEdges([row('r0', null, -500), row('r1', null, 900)], 100, 300)
    assert.deepEqual(edges.above, { count: 0, waiting: 0, unread: 0, nearestKey: null, tone: null })
    assert.deepEqual(edges.below, { count: 0, waiting: 0, unread: 0, nearestKey: null, tone: null })
  })

  it('高度为 0 的行按位置判断，不除零', () => {
    const edges = summarizeAttentionEdges([{ key: 'z', level: 'waiting', top: 200, bottom: 200 }, { key: 'y', level: 'waiting', top: 50, bottom: 50 }], 100, 300)
    assert.equal(edges.above.count, 1)
    assert.equal(edges.below.count, 0)
  })
})
