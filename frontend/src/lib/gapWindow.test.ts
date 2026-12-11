import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  PIN_ALL,
  blockIndexOfEntry,
  gapStart,
  hiddenEntryCount,
  inheritPin,
  initialPin,
  lightNoticeIds,
  makePin,
  pickFillTarget,
  snapshotTail,
  tailMovedAway,
  type GapProbe,
} from './gapWindow'
import { TAIL_FINISH_BLOCKS, TAIL_INITIAL_BLOCKS, TAIL_PROBE_PX, tailAheadPx } from './tailWindow'
import { groupBlocks, type TimelineBlock, type TimelineEntry } from './timeline'

const noticeEntry = (n: number, light = false): TimelineEntry => ({
  kind: 'notice',
  key: `notice-${n}`,
  at: `t${String(n).padStart(4, '0')}`,
  session: { session_id: `s${n}`, ...(light ? { body_omitted: true } : {}) } as never,
})
const taskEntry = (id: string): TimelineEntry => ({ kind: 'task', key: `task-${id}`, at: `t${id}`, card: {} as never })

/** n 张通知（各自成块：通知是「话」，不叠摞）。 */
function notices(n: number, from = 0, light = false): TimelineBlock[] {
  const entries: TimelineEntry[] = []
  for (let i = from; i < from + n; i++) entries.push(noticeEntry(i, light))
  return groupBlocks(entries)
}

describe('间隙窗口的纯规则（#353 A1）', () => {
  it('块数不超过初始窗口：整段渲染，没有任何延后（起点 0），初始钉子就是 PIN_ALL', () => {
    for (const n of [0, 1, TAIL_INITIAL_BLOCKS - 1, TAIL_INITIAL_BLOCKS]) {
      const blocks = notices(n)
      assert.equal(gapStart(blocks, null), 0, `n=${n} 无钉子`)
      assert.deepEqual(initialPin(blocks), PIN_ALL, `n=${n} 初始钉子`)
      assert.equal(gapStart(blocks, initialPin(blocks)), 0)
    }
  })

  it('超过之后：先只渲染最新的 TAIL_INITIAL_BLOCKS 块，起点钉在「块的键 + 条目的键 + 下标」上', () => {
    const blocks = notices(100)
    const pin = initialPin(blocks)
    assert.equal(gapStart(blocks, pin), 100 - TAIL_INITIAL_BLOCKS)
    assert.equal(pin.key, `notice-${100 - TAIL_INITIAL_BLOCKS}`)
    assert.equal(pin.entryKey, `notice-${100 - TAIL_INITIAL_BLOCKS}`)
    assert.equal(pin.index, 100 - TAIL_INITIAL_BLOCKS)
  })

  it('钉住之后：新条目追加在尾部，起点不动，窗口只会变长', () => {
    const pin = initialPin(notices(100))
    assert.equal(gapStart(notices(101), pin), 100 - TAIL_INITIAL_BLOCKS)
    assert.equal(gapStart(notices(130), pin), 100 - TAIL_INITIAL_BLOCKS)
  })

  it('钉子的块被重新分摞换了键：按条目找回；条目也不在了才用钉住时的下标，绝不退回整段渲染', () => {
    const before = notices(60)
    const pin = initialPin(before)
    assert.equal(pin.key, 'notice-48')
    // 键换了、条目还在：把 notice-48 与前一个任务卡并成别的块
    const regrouped = groupBlocks([...Array.from({ length: 48 }, (_, i) => noticeEntry(i)), taskEntry('a'), taskEntry('b'), ...Array.from({ length: 12 }, (_, i) => noticeEntry(48 + i))])
    assert.equal(blockIndexOfEntry(regrouped, 'notice-48') >= 0, true)
    assert.equal(gapStart(regrouped, pin), blockIndexOfEntry(regrouped, 'notice-48'))
    // 条目被收走：用下标兜底，且夹在「最新 12 块」的位置以内
    const shrunk = notices(40, 100)
    const s = gapStart(shrunk, pin)
    assert.ok(s > 0 && s <= 40 - TAIL_INITIAL_BLOCKS, `兜底起点 ${s}`)
  })

  it('旧路径（bounded=false，?rm_diag=off）：块的键找不到就整段渲染', () => {
    const pin = initialPin(notices(60))
    assert.equal(gapStart(notices(40, 100), pin, false), 0)
  })

  it('makePin：下标 ≤ 0 或越界就是整段渲染；刚好在边上的块也能钉', () => {
    const blocks = notices(30)
    assert.deepEqual(makePin(blocks, 0), PIN_ALL)
    assert.deepEqual(makePin(blocks, -3), PIN_ALL)
    assert.deepEqual(makePin(blocks, 30), PIN_ALL)
    assert.equal(makePin(blocks, 29).key, 'notice-29')
  })

  it('hiddenEntryCount：一摞卡片算多条；起点越界按整段数', () => {
    const blocks = groupBlocks([noticeEntry(0), taskEntry('a'), taskEntry('b'), taskEntry('c'), noticeEntry(1)])
    assert.equal(blocks.length, 3)
    assert.equal(hiddenEntryCount(blocks, 0), 0)
    assert.equal(hiddenEntryCount(blocks, 2), 4) // 1 条通知 + 一摞 3 张
    assert.equal(hiddenEntryCount(blocks, 99), 5)
  })

  describe('换名之后的钉子继承（新的一轮到来：原来的末尾变成这一轮之前的间隙）', () => {
    it('原来钉在某一块：新间隙钉在含那条条目的块，可见的内容一块都不少', () => {
      const tail = notices(100)
      const pin = initialPin(tail) // 起点 88
      const snap = snapshotTail(tail, pin)
      assert.ok(snap)
      // 原来的末尾整个搬进新间隙，并多了一张通知
      const gap = notices(101)
      const inherited = initialPin(gap, snap)
      assert.equal(gapStart(gap, inherited), 88)
    })

    it('原来整段展开（钉子是 PIN_ALL）：新间隙仍然整段，不缩回最新 12 块', () => {
      const tail = notices(100)
      const snap = snapshotTail(tail, PIN_ALL)
      const gap = notices(100)
      assert.deepEqual(initialPin(gap, snap), PIN_ALL)
      assert.equal(gapStart(gap, initialPin(gap, snap)), 0)
    })

    it('这个间隙里没有原来末尾的开头：不继承，按初始窗口钉', () => {
      const snap = snapshotTail(notices(100), initialPin(notices(100)))
      const other = notices(100, 500)
      assert.equal(inheritPin(other, snap), null)
      assert.equal(gapStart(other, initialPin(other, snap)), 100 - TAIL_INITIAL_BLOCKS)
    })

    it('钉住的条目不在这个间隙里（窗口边界落在别处）：不继承', () => {
      const tail = notices(100)
      const snap = snapshotTail(tail, initialPin(tail))
      const gapOnlyHead = notices(40) // 含开头 notice-0，但不含钉住的 notice-88
      assert.equal(inheritPin(gapOnlyHead, snap), null)
    })

    it('没有快照 / 没有块 / 没有钉子：什么都不继承', () => {
      assert.equal(inheritPin(notices(30), null), null)
      assert.equal(snapshotTail([], PIN_ALL), null)
      assert.equal(snapshotTail(notices(5), null), null)
    })

    it('快照里的钉子过期了（拍完快照之后用户又补了一批）：用换名那一刻的钉子继承，窗口不缩回最新 12 块', () => {
      const tail = notices(45)
      const stale = initialPin(tail) // 拍快照时：起点 33（只渲染最新 12 块）
      const snap = snapshotTail(tail, stale)
      assert.ok(snap)
      const live = makePin(tail, 21) // 之后点了「展开更多」：起点 21（24 块）
      // 拿过期的钉子继承 = 缩回 12 块（这就是 PreviewMessageList 里要在继承前换成现在的钉子的原因）
      assert.equal(gapStart(tail, initialPin(tail, snap)), 33)
      // 换成换名那一刻的钉子，窗口原样搬进新间隙
      assert.equal(gapStart(tail, initialPin(tail, { ...snap, pin: live })), 21)
    })
  })

  describe('末尾换名之后，留在末尾上的钉子作废（tailMovedAway）', () => {
    const TAIL = '__tail__'

    it('原来末尾的开头搬进了某个间隙、末尾里已经没有它：作废', () => {
      const old = notices(45)
      const snap = snapshotTail(old, initialPin(old))
      assert.equal(tailMovedAway({ [TAIL]: [], 'sess-new': old }, TAIL, snap), true, '末尾空了（新一轮刚到）')
      assert.equal(tailMovedAway({ [TAIL]: notices(3, 500), 'sess-new': old }, TAIL, snap), true, '换名之后又有新通知落在末尾')
    })

    it('原来末尾的开头还在末尾里：不作废（只是追加了新通知 / 回复之后搬走的是后面那一段）', () => {
      const old = notices(45)
      const snap = snapshotTail(old, initialPin(old))
      assert.equal(tailMovedAway({ [TAIL]: notices(50) }, TAIL, snap), false)
      assert.equal(tailMovedAway({ [TAIL]: notices(20), 'in:s1': notices(25, 20) }, TAIL, snap), false)
    })

    it('条目哪里都找不到（被收走了）/ 没有快照：不算搬走，钉子照旧按下标兜底', () => {
      const old = notices(45)
      const snap = snapshotTail(old, initialPin(old))
      assert.equal(tailMovedAway({ [TAIL]: notices(3, 500), 'sess-x': notices(10, 600) }, TAIL, snap), false)
      assert.equal(tailMovedAway({ [TAIL]: [], 'sess-new': old }, TAIL, null), false)
      assert.equal(tailMovedAway({}, TAIL, snap), false)
    })
  })

  describe('同时有好几个间隙有隐藏块时补哪一个', () => {
    const H = 900
    const probe = (key: string, firstTop: number, hidden = 100): GapProbe => ({ key, firstTop, hidden })

    it('都不需要补：null（插入点在视口下面，或视口上方已经备好两屏）', () => {
      assert.equal(pickFillTarget([], H), null)
      assert.equal(pickFillTarget([probe('a', H + 50), probe('b', -tailAheadPx(H) - 500)], H), null)
    })

    it('「立刻补」优先于「空闲预取」', () => {
      const idleTop = -(TAIL_PROBE_PX + 200) // 在前瞻距离之内：空闲预取
      const nowTop = -100
      const got = pickFillTarget([probe('idleOne', idleTop), probe('nowOne', nowTop)], H)
      assert.deepEqual(got, { key: 'nowOne', need: 'now' })
    })

    it('同级里取文档里最靠下的（firstTop 最大）：用户从底部往上读，先够到它的细条', () => {
      const got = pickFillTarget([probe('upper', -300), probe('lower', 400), probe('lowest', H + 10)], H)
      assert.deepEqual(got, { key: 'lower', need: 'now' })
    })

    it('剩下的块不多（TAIL_FINISH_BLOCKS 以内）时顺手补完：远在视口上方的也走空闲', () => {
      const far = -tailAheadPx(H) - 3000
      assert.equal(pickFillTarget([probe('a', far, TAIL_FINISH_BLOCKS + 1)], H), null)
      assert.deepEqual(pickFillTarget([probe('a', far, TAIL_FINISH_BLOCKS)], H), { key: 'a', need: 'idle' })
    })
  })

  describe('补齐 / 露出一段之前要先取回正文的通知', () => {
    const isLight = (s: { body_omitted?: boolean }) => s.body_omitted === true

    it('只挑区间 [from, to) 里还是轻量行的通知；摞里的卡片、已经有正文的通知不算', () => {
      const blocks = [...notices(5, 0, true), ...notices(5, 5, false), ...groupBlocks([taskEntry('x'), taskEntry('y')])]
      assert.deepEqual(lightNoticeIds(blocks, 0, 3, isLight), ['s0', 's1', 's2'])
      assert.deepEqual(lightNoticeIds(blocks, 3, 8, isLight), ['s3', 's4'])
      assert.deepEqual(lightNoticeIds(blocks, 5, 99, isLight), [])
      assert.deepEqual(lightNoticeIds(blocks, -5, 0, isLight), [])
    })
  })
})
