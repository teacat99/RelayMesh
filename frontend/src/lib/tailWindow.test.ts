import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  TAIL_AHEAD_MIN_PX,
  TAIL_AHEAD_VIEWPORTS,
  TAIL_BATCH_BLOCKS,
  TAIL_CHAIN_BATCHES,
  TAIL_EXPLICIT_MUTE_MS,
  TAIL_FINISH_BLOCKS,
  TAIL_INITIAL_BLOCKS,
  TAIL_JUMP_BLOCKS,
  TAIL_PROBE_PX,
  TAIL_REVEAL_SLACK,
  blockFirstEntryKey,
  effectiveTailStart,
  initialTailStart,
  nextTailStart,
  resolvePinnedIndex,
  revealTailStart,
  TAIL_BOTTOM_PX,
  shouldFillNow,
  shouldHoldFirst,
  tailAheadPx,
  tailFillNeed,
  tailHoldMode,
  tailJumpDetail,
} from './tailWindow'
import { groupBlocks, type TimelineBlock, type TimelineEntry } from './timeline'

describe('末尾渐进渲染的窗口规则（#169 第三期）', () => {
  it('块数不超过 TAIL_INITIAL_BLOCKS：起点是 0，一块都不延后（行为与以前完全一样）', () => {
    for (const n of [0, 1, TAIL_INITIAL_BLOCKS - 1, TAIL_INITIAL_BLOCKS]) assert.equal(initialTailStart(n), 0, `n=${n}`)
  })

  it('超过之后：只先渲染最新的 TAIL_INITIAL_BLOCKS 块', () => {
    assert.equal(initialTailStart(TAIL_INITIAL_BLOCKS + 1), 1)
    assert.equal(initialTailStart(131), 131 - TAIL_INITIAL_BLOCKS)
  })

  it('钉住之后：新通知追加在尾部，起点不动，窗口只会变长（不滑动）', () => {
    const pinned = initialTailStart(131)
    assert.equal(effectiveTailStart(pinned, 131), pinned)
    assert.equal(effectiveTailStart(pinned, 132), pinned)
    assert.equal(effectiveTailStart(pinned, 140), pinned)
  })

  it('没钉住（null）时按当前总数取最新 TAIL_INITIAL_BLOCKS 块', () => {
    assert.equal(effectiveTailStart(null, 10), 0)
    assert.equal(effectiveTailStart(null, 131), 131 - TAIL_INITIAL_BLOCKS)
  })

  it('总数缩水（重新分摞、条目被收走）：起点被压回「最新 TAIL_INITIAL_BLOCKS 块」的位置以内，末尾不会渲染成空', () => {
    assert.equal(effectiveTailStart(100, 60), 60 - TAIL_INITIAL_BLOCKS)
    assert.equal(effectiveTailStart(100, TAIL_INITIAL_BLOCKS), 0) // 缩水到刚好一窗：全部渲染
    assert.equal(effectiveTailStart(100, TAIL_INITIAL_BLOCKS - 5), 0)
    assert.equal(effectiveTailStart(100, 0), 0)
  })

  it('补齐一批：起点往前挪 TAIL_BATCH_BLOCKS 块，到 0 为止，不会出负数', () => {
    assert.equal(nextTailStart(101), 101 - TAIL_BATCH_BLOCKS)
    assert.equal(nextTailStart(TAIL_BATCH_BLOCKS + 1), 1)
    assert.equal(nextTailStart(TAIL_BATCH_BLOCKS), 0)
    assert.equal(nextTailStart(3), 0)
    assert.equal(nextTailStart(0), 0)
  })

  it('从总数 N 一路补齐：批数是确定的，最后一定落在 0', () => {
    let start = initialTailStart(131)
    let batches = 0
    while (start > 0) {
      start = nextTailStart(start)
      batches++
      assert.ok(batches < 100, '补齐没有收敛')
    }
    assert.equal(batches, Math.ceil((131 - TAIL_INITIAL_BLOCKS) / TAIL_BATCH_BLOCKS))
  })

  it('被点名要看某一块：起点退到它前面 TAIL_REVEAL_SLACK 块；已经渲染的不动；无效下标不动', () => {
    assert.equal(revealTailStart(101, 40), 40 - TAIL_REVEAL_SLACK)
    assert.equal(revealTailStart(101, 1), 0)
    assert.equal(revealTailStart(101, 0), 0)
    assert.equal(revealTailStart(40, 120), 40, '目标在已渲染部分里：起点不变')
    assert.equal(revealTailStart(40, 40), 40 - TAIL_REVEAL_SLACK, '目标正好是已渲染的第一块：再往前留几块')
    assert.equal(revealTailStart(40, -1), 40)
  })

  it('用户向上够到已渲染的第一块（顶边离视口顶边不到 TAIL_PROBE_PX）才不等空闲、立刻补齐', () => {
    assert.equal(shouldFillNow(-5000), false, '还远在视口上方')
    assert.equal(shouldFillNow(-TAIL_PROBE_PX), false, '刚好在边界上：还不算')
    assert.equal(shouldFillNow(-TAIL_PROBE_PX + 1), true)
    assert.equal(shouldFillNow(0), true)
    assert.equal(shouldFillNow(400), true, '已经在视口里了')
  })

  it('补齐时钉住第一块的条件：它在视口顶边或更上面（视口整个在插入点之下）；在视口里面 / 下面就不钉', () => {
    assert.equal(shouldHoldFirst(-3000), true, '用户停在底部：第一块远在视口上方')
    assert.equal(shouldHoldFirst(0), true)
    assert.equal(shouldHoldFirst(1), false)
    assert.equal(shouldHoldFirst(600), false, '用户正在看插入点上面的轮次：不能把视口推走')
  })

  // #252：生产长会话冷开后停在底部上方 296～4400px——补齐的钉锚点与贴底先后写 scrollTop，钉锚点写得最晚
  describe('补齐一批时用什么保住视口：停在底部走贴底，不钉锚点（#252）', () => {
    it('停在底部（含容差）：贴底——不论第一块在哪（停在底部时它远在视口上方）', () => {
      assert.equal(tailHoldMode(-24000, 0), 'bottom')
      assert.equal(tailHoldMode(-24000, TAIL_BOTTOM_PX), 'bottom', '正好在容差边上算贴底')
      assert.equal(tailHoldMode(-24000, -3), 'bottom', 'iOS 回弹等负数离底也算贴底')
      assert.equal(tailHoldMode(0, 0), 'bottom', '内容刚好只有一屏：第一块在视口顶边，也先认贴底')
    })

    it('没贴底、但视口在已渲染的第一块或它下面：钉第一块（视口里的内容纹丝不动，与以前一致）', () => {
      assert.equal(tailHoldMode(-3000, TAIL_BOTTOM_PX + 1), 'anchor')
      assert.equal(tailHoldMode(-1, 400), 'anchor')
      assert.equal(tailHoldMode(0, 5000), 'anchor')
    })

    it('用户正在看插入点上面的轮次：不钉也不贴底，免得把视口推走', () => {
      assert.equal(tailHoldMode(1, 5000), 'none')
      assert.equal(tailHoldMode(600, 12000), 'none')
    })

    it('用户刚表达过向上看时，调用方传 Infinity：按没贴底算（他正要离开底部），钉锚点保住他正在看的内容', () => {
      assert.equal(tailHoldMode(-24000, Number.POSITIVE_INFINITY), 'anchor')
      assert.equal(tailHoldMode(300, Number.POSITIVE_INFINITY), 'none')
    })

    it('容差与贴底判定同值（lib/stickBottom.PIN_TOLERANCE_PX = 4）', () => {
      assert.equal(TAIL_BOTTOM_PX, 4)
    })
  })
})

// #287：打开后的忙时与抖动时间曾随末尾块数线性增长（生产 508 块 ≈ 41 批、14～17 s），改为有界前瞻
describe('有界前瞻：空闲补齐只补到视口上方约两屏（#287）', () => {
  it('前瞻距离：取「下限」与「视口高 × 屏数」的较大者；视口高无效按 0 算', () => {
    assert.equal(TAIL_AHEAD_MIN_PX, 1800)
    assert.equal(TAIL_AHEAD_VIEWPORTS, 2)
    assert.equal(tailAheadPx(700), 1800, '矮视口（手机）：下限兜底')
    assert.equal(tailAheadPx(900), 1800, '正好等于下限')
    assert.equal(tailAheadPx(1200), 2400, '高视口：按两屏')
    assert.equal(tailAheadPx(0), 1800)
    assert.equal(tailAheadPx(Number.NaN), 1800)
    assert.equal(tailAheadPx(-50), 1800)
  })

  describe('tailFillNeed（块很多，超过「顺手补完」的上限）', () => {
    const H = 700
    const hidden = TAIL_FINISH_BLOCKS + 76 // 100 块
    const need = (firstTop: number, ch = H, h = hidden) => tailFillNeed(firstTop, ch, h)

    it('视口上方已经备好两屏以上：不补（打开后不再一路补到头）', () => {
      assert.equal(need(-5000), 'none')
      assert.equal(need(-1800), 'none', '刚好在前瞻边界上：够了')
      assert.equal(need(-24000), 'none')
    })

    it('在前瞻之内、还没到探测距离：空闲时预取', () => {
      assert.equal(need(-1799), 'idle')
      assert.equal(need(-TAIL_PROBE_PX), 'idle', '探测边界上还不算「正在够」')
      assert.equal(need(-1200), 'idle')
    })

    it('用户正在够它（离视口顶边不到 TAIL_PROBE_PX，含在视口里面）：立刻补', () => {
      assert.equal(need(-TAIL_PROBE_PX + 1), 'now')
      assert.equal(need(-1), 'now')
      assert.equal(need(0), 'now')
      assert.equal(need(H - 1), 'now', '第一块的顶边还在视口里')
    })

    it('第一块的顶边在视口底边或更下面（用户还在更早的轮次里，插入点没进视口）：不补', () => {
      assert.equal(need(H), 'none')
      assert.equal(need(H + 1), 'none')
      assert.equal(need(5000), 'none')
    })

    it('高视口按两屏算：1200px 视口的前瞻是 2400px', () => {
      assert.equal(need(-2399, 1200), 'idle')
      assert.equal(need(-2400, 1200), 'none')
    })

    it('视口高为 0（版面还没出来 / 页面被隐藏）：第一块的顶边落在 0 时不补，免得在看不见的页面里白占主线程', () => {
      assert.equal(need(0, 0), 'none')
    })
  })

  describe('剩下不多时顺手补完（不在页面上留一条小尾巴）', () => {
    it('没有可补的块：一律不补', () => {
      assert.equal(tailFillNeed(0, 700, 0), 'none')
      assert.equal(tailFillNeed(-100, 700, -3), 'none')
    })

    it('剩下 ≤ TAIL_FINISH_BLOCKS 块：原本判「不补」的位置（远在上方 / 远在下方）改为空闲补完', () => {
      assert.equal(tailFillNeed(-9000, 700, TAIL_FINISH_BLOCKS), 'idle')
      assert.equal(tailFillNeed(5000, 700, TAIL_FINISH_BLOCKS), 'idle')
      assert.equal(tailFillNeed(-9000, 700, 1), 'idle')
    })

    it('多一块就不顺手补了（边界）', () => {
      assert.equal(tailFillNeed(-9000, 700, TAIL_FINISH_BLOCKS + 1), 'none')
      assert.equal(tailFillNeed(5000, 700, TAIL_FINISH_BLOCKS + 1), 'none')
    })

    it('位置上本来就要补的（立刻 / 预取）不被它改动', () => {
      assert.equal(tailFillNeed(-100, 700, 5), 'now')
      assert.equal(tailFillNeed(-1200, 700, 5), 'idle')
    })

    it('TAIL_FINISH_BLOCKS 是两批：末尾不超过两三批的会话行为与以前完全一样', () => {
      assert.equal(TAIL_FINISH_BLOCKS, 2 * TAIL_BATCH_BLOCKS)
    })
  })

  it('一次触发之后空闲补齐的额度：足够位置判定自己收敛的常见情形（块很矮也在额度内），又远小于一路补到头', () => {
    assert.equal(TAIL_CHAIN_BATCHES, 4)
    assert.ok(TAIL_CHAIN_BATCHES * TAIL_BATCH_BLOCKS < 60, '额度补进来的块数有界，与总块数无关')
    assert.ok(TAIL_EXPLICIT_MUTE_MS >= 300 && TAIL_EXPLICIT_MUTE_MS <= 1500, '静默期够盖住自己滚细条产生的滚动事件，又不会吞掉用户随后的滚动')
  })

  describe('打开后的批数不随末尾块数增长（模拟：贴底打开、每块 blockPx 高、视口 viewportPx 高）', () => {
    function simulateOpen(total: number, blockPx: number, viewportPx: number) {
      let start = initialTailStart(total)
      let batches = 0
      while (start > 0) {
        // 贴底：视口底边 = 内容底边，已渲染的第一块的顶边 = 视口高 − 已渲染部分的总高
        const firstTop = viewportPx - (total - start) * blockPx
        if (tailFillNeed(firstTop, viewportPx, start) === 'none') break
        start = nextTailStart(start)
        batches++
        assert.ok(batches < 1000, '没有收敛')
      }
      return { start, batches }
    }

    it('总块数 60 / 100 / 508 / 5000：批数相同（块数一多就只补两屏）；以前是 ceil((N - 12) / 12) 批', () => {
      const results = [60, 100, 508, 5000].map(n => simulateOpen(n, 150, 900))
      for (const r of results) assert.equal(r.batches, results[0].batches)
      assert.ok(results[0].batches <= 3, `批数 ${results[0].batches}`)
      // 补完之后第一块离视口顶边已经 ≥ 前瞻
      const total = 508
      const { start } = simulateOpen(total, 150, 900)
      assert.ok(900 - (total - start) * 150 <= -tailAheadPx(900))
    })

    it('块很矮（每块 60px）：补得多一点，但仍然有界（只取决于前瞻距离，不取决于总数）', () => {
      const a = simulateOpen(300, 60, 900)
      const b = simulateOpen(3000, 60, 900)
      assert.equal(a.batches, b.batches)
      assert.ok(a.batches <= 6, `批数 ${a.batches}`)
    })

    it('末尾不超过两三批（≤ 36 块）：补到头，行为与以前完全一样', () => {
      for (const n of [5, 12, 20, 36]) assert.equal(simulateOpen(n, 400, 900).start, 0, `n=${n}`)
    })

    it('块很高（每块 600px，12 块已有七千多 px）：打开后一批都不补', () => {
      assert.equal(simulateOpen(508, 600, 900).batches, 0)
    })
  })
})

// ---- 钉住的起点在重新分块之后（#296，真机第 1 号上报：打开约 4 秒后「还没渲染」473 → 0，没有补齐面包屑） ----
// 这里用真实的 groupBlocks 造块，不手写块的键：块的键怎么随重新分摞而变，就是要测的东西。

const noticeEntry = (n: number): TimelineEntry => ({ kind: 'notice', key: `notice-${n}`, at: `t${String(n).padStart(4, '0')}`, session: {} as never })
const taskEntry = (id: string): TimelineEntry => ({ kind: 'task', key: `task-${id}`, at: `t${id}`, card: {} as never })

/** 30 张通知 + 一摞任务卡（或单张）+ 11 张通知：总共 42 块，首次钉住的起点 = 30 = 那一摞 / 那一张。 */
function mixed(taskIds: string[]): TimelineEntry[] {
  const out: TimelineEntry[] = []
  for (let i = 0; i < 30; i++) out.push(noticeEntry(i))
  for (const id of taskIds) out.push(taskEntry(id))
  for (let i = 30; i < 41; i++) out.push(noticeEntry(i))
  return out
}

/** 与 PreviewMessageList 的 pinTailStart 同一口径：钉「起点那一块」的键、它的第一条条目的键与下标。 */
function pinAt(blocks: ReadonlyArray<TimelineBlock>, index: number) {
  return { blockKey: blocks[index].key, entryKey: blockFirstEntryKey(blocks[index]), index }
}

describe('钉住的起点：块重新分摞之后仍找得到（#296）', () => {
  it('起点那一块的第一条条目的键：单条取它自己，一摞取第一张卡', () => {
    const blocks = groupBlocks(mixed(['a1', 'a2', 'a3']))
    assert.equal(blocks.length, 42)
    assert.equal(blocks[30].type, 'stack')
    assert.equal(blocks[30].key, 'stack-task-a1')
    assert.equal(blockFirstEntryKey(blocks[30]), 'task-a1')
    assert.equal(blockFirstEntryKey(blocks[0]), 'notice-0')
  })

  it('没变：按块的键找到，how = key', () => {
    const blocks = groupBlocks(mixed(['a1', 'a2', 'a3']))
    const pin = pinAt(blocks, initialTailStart(blocks.length))
    assert.deepEqual(resolvePinnedIndex(blocks, pin.blockKey, pin.entryKey, pin.index), { index: 30, how: 'key' })
  })

  it('晚到的卡片按时间排到摞的最前面：摞的键变了，按条目找回，起点不动（以前整段渲染）', () => {
    const before = groupBlocks(mixed(['a1', 'a2', 'a3']))
    const pin = pinAt(before, initialTailStart(before.length))
    const after = groupBlocks(mixed(['a0', 'a1', 'a2', 'a3']))
    assert.equal(after[30].key, 'stack-task-a0', '重新分摞之后摞的键确实变了')
    assert.ok(!after.some(b => b.key === pin.blockKey), '旧键找不到了')
    // 以前的口径：按键找不到 → findIndex = -1 → Math.max(0, -1) = 0 → 起点 0 = 整段渲染
    assert.equal(effectiveTailStart(Math.max(0, after.findIndex(b => b.key === pin.blockKey)), after.length), 0)
    // 现在：起点仍是 30
    const r = resolvePinnedIndex(after, pin.blockKey, pin.entryKey, pin.index)
    assert.deepEqual(r, { index: 30, how: 'entry' })
    assert.equal(effectiveTailStart(r.index, after.length), 30)
  })

  it('起点是一张单独的可叠卡片，前面晚到一张卡把它并成一摞：同样找得回', () => {
    const before = groupBlocks(mixed(['a1']))
    assert.equal(before[30].type, 'single')
    const pin = pinAt(before, initialTailStart(before.length))
    const after = groupBlocks(mixed(['a0', 'a1']))
    assert.equal(after[30].type, 'stack')
    const r = resolvePinnedIndex(after, pin.blockKey, pin.entryKey, pin.index)
    assert.deepEqual(r, { index: 30, how: 'entry' })
  })

  it('一摞被晚到的「话」隔成两摞：起点落在含第一条条目的那一块（前半摞）', () => {
    const before = groupBlocks(mixed(['a1', 'a2', 'a3']))
    const pin = pinAt(before, initialTailStart(before.length))
    const entries = mixed(['a1', 'a2', 'a3'])
    entries.splice(31, 0, noticeEntry(99)) // 夹在 a1 与 a2 之间
    const after = groupBlocks(entries)
    assert.ok(!after.some(b => b.key === pin.blockKey))
    const r = resolvePinnedIndex(after, pin.blockKey, pin.entryKey, pin.index)
    assert.equal(r.how, 'entry')
    assert.equal(r.index, 30)
    assert.equal(blockFirstEntryKey(after[r.index]), 'task-a1')
  })

  it('条目也被收走了：用钉住时的下标兜底，而不是 0（不整段渲染）', () => {
    const before = groupBlocks(mixed(['a1', 'a2', 'a3']))
    const pin = pinAt(before, initialTailStart(before.length))
    const after = groupBlocks(mixed([])) // 整摞卡片都没了：41 块
    assert.equal(after.length, 41)
    const r = resolvePinnedIndex(after, pin.blockKey, pin.entryKey, pin.index)
    assert.deepEqual(r, { index: 30, how: 'hint' })
    assert.equal(effectiveTailStart(r.index, after.length), 29, '再被 effectiveTailStart 夹到「最新 12 块」之内')
  })

  it('兜底下标无效 / 越界：夹在 [0, 块数]，永远给得出一个下标', () => {
    const blocks = groupBlocks(mixed(['a1', 'a2']))
    assert.equal(resolvePinnedIndex(blocks, 'nope', '', 9999).index, blocks.length)
    assert.equal(resolvePinnedIndex(blocks, 'nope', '', -5).index, 0)
    assert.equal(resolvePinnedIndex(blocks, 'nope', '', Number.NaN).index, 0)
    assert.deepEqual(resolvePinnedIndex([], 'x', 'y', 3), { index: 0, how: 'hint' })
  })

  it('块的键与条目的键同时在：先认块的键（最便宜、最常见）', () => {
    const blocks = groupBlocks(mixed(['a1', 'a2', 'a3']))
    assert.equal(resolvePinnedIndex(blocks, 'stack-task-a1', 'task-a1', 7).how, 'key')
    assert.equal(resolvePinnedIndex(blocks, 'stack-task-a1', '', 7).index, 30)
  })

  it('新通知追加在尾部：钉住的起点不动（窗口只变长）', () => {
    const before = groupBlocks(mixed(['a1', 'a2', 'a3']))
    const pin = pinAt(before, initialTailStart(before.length))
    const appended = mixed(['a1', 'a2', 'a3'])
    for (let i = 100; i < 110; i++) appended.push(noticeEntry(i))
    const after = groupBlocks(appended)
    const r = resolvePinnedIndex(after, pin.blockKey, pin.entryKey, pin.index)
    assert.deepEqual(r, { index: 30, how: 'key' })
    assert.equal(effectiveTailStart(r.index, after.length), 30)
  })
})

describe('窗口起点的大跳诊断（tail:jump，#296）', () => {
  it('门槛是两批补齐：正常补齐（一批 12 块、收尾一批最多 24 块）不记，超过才记', () => {
    assert.equal(TAIL_JUMP_BLOCKS, 2 * TAIL_BATCH_BLOCKS)
    assert.ok(TAIL_FINISH_BLOCKS <= TAIL_JUMP_BLOCKS, '收尾一次性补完的最大块数不会触发')
    assert.equal(tailJumpDetail(100, 100 - TAIL_BATCH_BLOCKS, 120, 'fill', 'key'), null)
    assert.equal(tailJumpDetail(100, 100 - TAIL_FINISH_BLOCKS, 120, 'fill', 'key'), null)
    assert.equal(tailJumpDetail(100, 100 - TAIL_JUMP_BLOCKS, 120, 'fill', 'key'), null, '刚好等于门槛不算')
    assert.deepEqual(tailJumpDetail(100, 100 - TAIL_JUMP_BLOCKS - 1, 120, 'fill', 'key'), {
      from: 100, to: 75, blocks: 25, total: 120, why: 'fill', pin: 'key',
    })
  })

  it('往后动（窗口变小）、原地不动、非法数字：都不算大跳', () => {
    assert.equal(tailJumpDetail(10, 80, 100, 'init', 'key'), null)
    assert.equal(tailJumpDetail(40, 40, 100, 'regroup', 'key'), null)
    assert.equal(tailJumpDetail(Number.NaN, 0, 100, 'regroup', 'lost'), null)
    assert.equal(tailJumpDetail(100, Number.NaN, 100, 'regroup', 'lost'), null)
  })

  it('钉子丢了（旧逻辑把起点当成 0）的那一下：why = regroup、pin = lost，一眼看出是谁把整段推开的', () => {
    const d = tailJumpDetail(473, 0, 520, 'regroup', 'lost')
    assert.deepEqual(d, { from: 473, to: 0, blocks: 473, total: 520, why: 'regroup', pin: 'lost' })
  })
})
