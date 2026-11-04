import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  JANK_BIG,
  JANK_CULPRIT_MAX,
  JANK_CULPRIT_TRACK,
  JANK_DESC_MAX,
  JANK_DETAIL_KEEP,
  JANK_MUT_DESC_MAX,
  JANK_MUT_MAX,
  JANK_NOISE,
  JANK_REPORT_FIRST,
  JANK_REPORT_MAX,
  JANK_ROUTE_MAX,
  JANK_SRC_MAX,
  JANK_TESTID_UP,
  JANK_VERSION,
  createJankCollector,
  culpritLine,
  describeNode,
  fmtScore,
  jankBadgeText,
  jankHeadline,
  jankLine,
  jankRating,
  jankRatingText,
  parseJankReport,
  selectShifts,
  sharesOf,
  sourceOut,
  unionArea,
  type JankShift,
  type NodeLike,
  type Rect,
  type ShiftIn,
  type ShiftSourceIn,
} from './jank'

// 页面抖动取证（#305）的纯逻辑：偏移分数的分摊、会话窗口（CLS 口径）、贡献榜、上报体积、元素描述。浏览器采集端见 jankRecorder.test.ts。

const VP = { w: 1000, h: 800 }
const src = (d: string, prev: Rect, cur: Rect): ShiftSourceIn => ({ d, prev, cur })
const shift = (t: number, v: number, srcs: ShiftSourceIn[] = [src('div.a', [0, 0, 100, 100], [0, 30, 100, 100])], extra: Partial<ShiftIn> = {}): ShiftIn => ({
  t,
  v,
  input: false,
  src: srcs,
  ...extra,
})
const env = { ok: true, w: 1000, h: 800, dpr: 1 }

describe('unionArea / sharesOf：把一次偏移的分数分摊给挪位的元素', () => {
  it('unionArea：挪之前与挪之后的外框面积；限制在视口内；视口外为 0', () => {
    assert.equal(unionArea([0, 0, 100, 100], [0, 30, 100, 100]), 100 * 130)
    assert.equal(unionArea([0, 0, 100, 100], [0, 0, 100, 100]), 100 * 100)
    // 外框超出视口的部分不算
    assert.equal(unionArea([0, 700, 100, 100], [0, 760, 100, 100], VP), 100 * 100)
    assert.equal(unionArea([-50, 0, 100, 100], [-50, 0, 100, 100], VP), 50 * 100, '左边出了视口的一半不算')
    assert.equal(unionArea([0, 900, 100, 100], [0, 950, 100, 100], VP), 0)
    assert.equal(unionArea([0, 0, 0, 0], [0, 0, 0, 0]), 0)
  })

  it('sharesOf：按面积比例分摊，之和等于总分；面积都是 0 就平分；空列表返回空', () => {
    const big = src('big', [0, 0, 400, 400], [0, 0, 400, 400])
    const small = src('small', [0, 0, 100, 100], [0, 0, 100, 100])
    const sh = sharesOf([big, small], 0.17, VP)
    assert.equal(sh.length, 2)
    assert.ok(Math.abs(sh[0] + sh[1] - 0.17) < 1e-12)
    assert.ok(Math.abs(sh[0] / sh[1] - 16) < 1e-9, '面积比 16:1')
    const zero = sharesOf([src('a', [0, 0, 0, 0], [0, 0, 0, 0]), src('b', [5, 5, 0, 0], [5, 5, 0, 0])], 0.2, VP)
    assert.deepEqual(zero, [0.1, 0.1])
    assert.deepEqual(sharesOf([], 0.2, VP), [])
    // 没给视口：不限制面积
    const noVp = sharesOf([src('a', [0, 0, 10, 10], [0, 0, 10, 10]), src('b', [0, 5000, 10, 10], [0, 5000, 10, 10])], 0.1)
    assert.ok(Math.abs(noVp[0] - 0.05) < 1e-12)
  })

  it('sourceOut：挪动量按取整后的坐标算，为 0 的不写；描述截断', () => {
    assert.deepEqual(sourceOut(src('div.a', [0, 0, 100, 100], [0, 30.4, 100, 100])), { d: 'div.a', y: 30, h: 100, dy: 30 })
    assert.deepEqual(sourceOut(src('x', [10, 20, 100, 50], [12, 20, 90, 60])), { d: 'x', y: 20, h: 60, dx: 2, dh: 10, dw: -10 })
    assert.deepEqual(sourceOut(src('same', [1, 2, 3, 4], [1, 2, 3, 4])), { d: 'same', y: 2, h: 4 })
    assert.equal(sourceOut(src('d'.repeat(500), [0, 0, 1, 1], [0, 0, 1, 1])).d.length, JANK_DESC_MAX)
    // 不是数字的坐标当 0，不产生 NaN
    const bad = sourceOut(src('n', [NaN, 0, 0, 0] as unknown as Rect, [Infinity, 0, 0, 0] as unknown as Rect))
    assert.ok(Object.values(bad).every(v => typeof v === 'string' || Number.isFinite(v)))
  })
})

describe('selectShifts：上报的偏移明细', () => {
  const mk = (n: number): JankShift[] => Array.from({ length: n }, (_, i) => ({ t: i * 10, v: ((i * 7) % 13) / 1000 + 0.001, src: [] }))
  it('不超过上限就全给（复制一份，不改原数组），按时间排好', () => {
    const list = mk(10)
    const out = selectShifts(list)
    assert.deepEqual(out, list)
    assert.notEqual(out, list)
    const shuffled = [list[3], list[0], list[2], list[1]]
    assert.deepEqual(selectShifts(shuffled).map(s => s.t), [0, 10, 20, 30])
    assert.deepEqual(shuffled.map(s => s.t), [30, 0, 20, 10], '入参的顺序不动')
  })

  it('超过上限：开头 first 条无论大小都留，其余按分数取最大的，最后按时间排好', () => {
    const list = mk(200)
    const out = selectShifts(list, 5, 20)
    assert.equal(out.length, 20)
    assert.deepEqual(out.slice(0, 5), list.slice(0, 5), '开头五条原样在最前面（页面刚打开的阶段）')
    assert.deepEqual(
      out.map(s => s.t),
      [...out.map(s => s.t)].sort((a, b) => a - b),
      '按时间排好',
    )
    const rest = out.slice(5)
    const minKept = Math.min(...rest.map(s => s.v))
    const dropped = list.slice(5).filter(s => !rest.includes(s))
    assert.ok(dropped.every(s => s.v <= minKept), '被丢掉的都不比留下的大')
  })
})

describe('展示用的小函数', () => {
  it('jankRating 三档（web.dev：< 0.1 好、< 0.25 需要改进、其余差）与说法', () => {
    assert.equal(jankRating(0), 'good')
    assert.equal(jankRating(0.0999), 'good')
    assert.equal(jankRating(0.1), 'mid')
    assert.equal(jankRating(0.2499), 'mid')
    assert.equal(jankRating(0.25), 'bad')
    assert.deepEqual(['good', 'mid', 'bad'].map(r => jankRatingText(r as 'good')), ['较小', '有点抖', '很抖'])
  })

  it('fmtScore：小于 0.1 三位小数，否则两位；非数字当 0', () => {
    assert.equal(fmtScore(0), '0.000')
    assert.equal(fmtScore(0.0312), '0.031')
    assert.equal(fmtScore(0.1), '0.10')
    assert.equal(fmtScore(1.234), '1.23')
    assert.equal(fmtScore(NaN), '0.000')
    assert.equal(fmtScore(undefined as unknown as number), '0.000')
  })

  const stats = { total: 0.1342, cls: 0.1342, count: 7, big: 3, worst: 0.0612, inputN: 0, inputSum: 0 }
  it('徽标一小段与一句话摘要', () => {
    assert.equal(jankBadgeText({ ...stats, cls: 0.031, count: 12 }), '抖 0.031 · 12 次')
    assert.equal(jankLine(stats), '抖动分 0.13（有点抖），共 7 次偏移、明显的 3 次，最大一次 0.061')
    assert.equal(jankLine({ ...stats, count: 0, big: 0, cls: 0, worst: 0 }), '还没有记到版面偏移')
  })

  it('点击 / 按键之后的偏移单独说：浏览器不把它们算进抖动分，但用户看到的正是它们', () => {
    const withInput = { ...stats, inputN: 2, inputSum: 0.2 }
    assert.ok(jankLine(withInput).endsWith('；另有 2 次（合计 0.20）紧跟在点击 / 按键之后，没有算进去'), jankLine(withInput))
    const onlyInput = { ...stats, count: 0, big: 0, cls: 0, worst: 0, inputN: 3, inputSum: 0.08 }
    assert.equal(jankLine(onlyInput), '还没有自己发生的版面偏移（有 3 次（合计 0.080）紧跟在点击 / 按键之后，浏览器不把它们算进抖动分）')
  })

  it('culpritLine / jankHeadline', () => {
    assert.equal(culpritLine({ d: 'div.a ^x', n: 3, s: 0.09, my: 30, t1: 1, t2: 2 }), 'div.a ^x ×3，得分 0.090，单次最多挪 30px')
    const c = { d: 'div.a ^x', n: 3, s: 0.09, my: 30, t1: 1, t2: 2 }
    assert.equal(jankHeadline({ ...stats, ok: true, culprits: [c] }), `${jankLine(stats)}；挪得最多的是 div.a ^x`)
    assert.equal(jankHeadline({ ...stats, ok: true, culprits: [] }), jankLine(stats))
    assert.equal(jankHeadline({ ...stats, count: 0, ok: true, culprits: [c] }), '还没有记到版面偏移')
    assert.ok(jankHeadline({ ...stats, ok: false, culprits: [] }).includes('不提供版面偏移记录'))
  })
})

describe('createJankCollector：实时数字', () => {
  it('每次偏移都记；分数不是正数的忽略；总分 / 次数 / 明显次数 / 最大一次', () => {
    const c = createJankCollector({ vp: () => VP })
    c.shift(shift(100, 0))
    c.shift(shift(110, -1))
    c.shift(shift(120, NaN))
    assert.equal(c.stats().count, 0)
    c.shift(shift(200, 0.004))
    c.shift(shift(300, JANK_BIG))
    c.shift(shift(400, 0.05))
    const s = c.stats()
    assert.equal(s.count, 3)
    assert.equal(s.big, 2, '单次不小于 JANK_BIG 的算明显')
    assert.equal(s.worst, 0.05)
    assert.equal(s.total, 0.064)
    assert.equal(s.inputN, 0)
  })

  it('用户输入之后的偏移：不算进总分 / 次数 / 贡献榜，但计数、求和，并在明细里标 in', () => {
    const c = createJankCollector({ vp: () => VP })
    c.shift(shift(100, 0.2, undefined, { input: true }))
    c.shift(shift(900, 0.03))
    const s = c.stats()
    assert.equal(s.count, 1)
    assert.equal(s.total, 0.03)
    assert.equal(s.cls, 0.03)
    assert.equal(s.inputN, 1)
    assert.equal(s.inputSum, 0.2)
    const r = c.report(env, 1000)
    assert.equal(r.shifts.length, 2)
    assert.equal(r.shifts[0].in, 1)
    assert.equal(r.shifts[1].in, undefined)
    assert.equal(c.top()[0].n, 1, '贡献榜只算没有输入的那次')
  })

  it('CLS 口径：相邻不超过 1 s 的归一个窗口，取最大窗口的和（不是总和）', () => {
    const c = createJankCollector({ vp: () => VP })
    // 窗口 1：t = 100 / 600 / 1500（相邻间隔都 ≤ 1 s）→ 0.01 + 0.02 + 0.03
    c.shift(shift(100, 0.01))
    c.shift(shift(600, 0.02))
    c.shift(shift(1500, 0.03))
    // 间隔 > 1 s：窗口 2
    c.shift(shift(4000, 0.04))
    const s = c.stats()
    assert.equal(s.total, 0.1)
    assert.equal(s.cls, 0.06, '最大窗口是前三次')
    assert.equal(c.report(env, 5000).clsAt, 100)
    // 窗口 2 后来居上
    c.shift(shift(4500, 0.05))
    assert.equal(c.stats().cls, 0.09)
    assert.equal(c.report(env, 5000).clsAt, 4000)
  })

  it('CLS 口径：一个窗口最长 5 s，即使相邻偏移都很近也要切开', () => {
    const c = createJankCollector({ vp: () => VP })
    for (let t = 0; t <= 6000; t += 900) c.shift(shift(t, 0.01)) // t = 0、900、……、5400，共 7 次
    // 前 6 次（0～4500）在 5 s 内；第 7 次（5400）超过窗口上限，另起一个窗口
    const s = c.stats()
    assert.equal(s.count, 7)
    assert.equal(s.cls, 0.06)
    assert.equal(s.total, 0.07)
  })

  it('噪声：低于 JANK_NOISE 的偏移只计数，不留明细', () => {
    const c = createJankCollector({ vp: () => VP })
    c.shift(shift(100, JANK_NOISE / 2))
    c.shift(shift(200, JANK_NOISE))
    const r = c.report(env, 300)
    assert.equal(r.count, 2)
    assert.equal(r.shifts.length, 1)
    assert.equal(r.dropped, 1)
  })
})

describe('createJankCollector：贡献榜', () => {
  it('按元素描述聚合：次数、分摊的分数、单次最大垂直挪动、第一次 / 最近一次的时刻；按得分从高到低', () => {
    const c = createJankCollector({ vp: () => VP })
    const strip = src('div.strip @task-strip', [0, 0, 1000, 30], [0, 30, 1000, 30])
    const card = src('div.card ^sidebar', [0, 100, 200, 100], [0, 272, 200, 100])
    c.shift(shift(1000, 0.02, [strip]))
    c.shift(shift(2000, 0.05, [card]))
    c.shift(shift(3000, 0.03, [strip, card]))
    const top = c.top()
    assert.equal(top.length, 2)
    const by = Object.fromEntries(top.map(x => [x.d, x]))
    assert.equal(by['div.strip @task-strip'].n, 2)
    assert.equal(by['div.strip @task-strip'].my, 30)
    assert.equal(by['div.strip @task-strip'].t1, 1000)
    assert.equal(by['div.strip @task-strip'].t2, 3000)
    assert.equal(by['div.card ^sidebar'].my, 172)
    // 分摊之和 = 总分
    assert.ok(Math.abs(top.reduce((a, x) => a + x.s, 0) - 0.1) < 1e-3)
    assert.deepEqual(
      top.map(x => x.s),
      [...top.map(x => x.s)].sort((a, b) => b - a),
    )
    assert.equal(c.top(1).length, 1)
  })

  it('一次偏移最多记 JANK_SRC_MAX 个元素；描述截断到 JANK_DESC_MAX', () => {
    const c = createJankCollector({ vp: () => VP })
    const many = Array.from({ length: 6 }, (_, i) => src(`el${i}`, [0, i * 10, 10, 10], [0, i * 10 + 5, 10, 10]))
    c.shift(shift(100, 0.02, many))
    assert.equal(c.report(env, 200).shifts[0].src.length, JANK_SRC_MAX)
    assert.equal(c.top().length, JANK_SRC_MAX)
    c.reset()
    c.shift(shift(100, 0.02, [src('x'.repeat(400), [0, 0, 10, 10], [0, 5, 10, 10])]))
    assert.equal(c.top()[0].d.length, JANK_DESC_MAX)
  })

  it('跟踪的不同元素数有上限：满了挤掉得分最低的（新来的不被误删）', () => {
    const c = createJankCollector({ vp: () => VP })
    for (let i = 0; i < JANK_CULPRIT_TRACK + 30; i++) {
      c.shift(shift(i, 0.001 + i * 1e-6, [src(`el-${i}`, [0, 0, 10, 10], [0, 5, 10, 10])]))
    }
    const all = c.top(1000)
    assert.ok(all.length <= JANK_CULPRIT_TRACK)
    assert.ok(all.some(x => x.d === `el-${JANK_CULPRIT_TRACK + 29}`), '最后来的那个还在')
    assert.ok(!all.some(x => x.d === 'el-0'), '得分最低（最早的）被挤掉了')
    assert.equal(c.top().length, JANK_CULPRIT_MAX)
  })
})

describe('createJankCollector：路由与同时发生的 DOM 增删', () => {
  it('明细里写明当时的路径与「离这个路径被切到过了多久」；路由列表有上限', () => {
    const c = createJankCollector({ vp: () => VP })
    c.shift(shift(50, 0.02))
    c.route(100, '/')
    c.route(1000, '/s/abc')
    c.shift(shift(1800, 0.02))
    const r = c.report(env, 2000)
    assert.equal(r.shifts[0].p, undefined, '还没有路由记录时不写')
    assert.equal(r.shifts[1].p, '/s/abc')
    assert.equal(r.shifts[1].rs, 800)
    for (let i = 0; i < JANK_ROUTE_MAX + 5; i++) c.route(3000 + i, `/p/${i}`)
    assert.equal(c.report(env, 4000).routes.length, JANK_ROUTE_MAX)
    assert.equal(c.report(env, 4000).routes.at(-1)?.p, `/p/${JANK_ROUTE_MAX + 4}`)
  })

  it('偏移前 300 ms 内的 DOM 增删附在明细里：去重、按发生顺序；更早的与更晚的不算', () => {
    const c = createJankCollector({ vp: () => VP })
    c.mutated(100, ['+div.old']) // 太早（> 300 ms 之前）
    c.mutated(900, ['-div.b'])
    c.mutated(920, ['+div.a'])
    c.mutated(950, ['+div.a']) // 重复
    c.mutated(960, ['+div.a']) // 重复
    c.mutated(980, ['+div.c'])
    c.mutated(1500, ['+div.future']) // 偏移之后
    c.shift(shift(1000, 0.02))
    assert.deepEqual(c.report(env, 2000).shifts[0].mut, ['-div.b', '+div.a', '+div.c'])
  })

  it('同时的增删多于 JANK_MUT_MAX 条：只留最近的那几条（按发生顺序）', () => {
    const c = createJankCollector({ vp: () => VP })
    c.mutated(900, ['+div.a', '-div.b'])
    c.mutated(980, ['+div.c', '+div.d', '+div.e'])
    c.shift(shift(1000, 0.02))
    const mut = c.report(env, 2000).shifts[0].mut
    assert.equal(mut?.length, JANK_MUT_MAX)
    assert.deepEqual(mut, ['-div.b', '+div.c', '+div.d', '+div.e'], '最近的四条，更早的 +div.a 被挤掉')
  })

  it('没有相关的增删就不写 mut；增删描述截断；环形缓冲有上限', () => {
    const c = createJankCollector({ vp: () => VP })
    c.shift(shift(1000, 0.02))
    assert.equal(c.report(env, 2000).shifts[0].mut, undefined)
    c.mutated(2000, ['+' + 'z'.repeat(300)])
    c.shift(shift(2100, 0.02))
    assert.equal(c.report(env, 3000).shifts[1].mut?.[0].length, JANK_MUT_DESC_MAX)
    for (let i = 0; i < 1000; i++) c.mutated(3000 + i, [`+n${i}`])
    c.shift(shift(4000, 0.02))
    const last = c.report(env, 5000).shifts.at(-1)?.mut ?? []
    assert.ok(last.length > 0 && last.every(m => m.startsWith('+n')))
  })

  it('滚动状态原样（取整）带进明细', () => {
    const c = createJankCollector({ vp: () => VP })
    c.shift(shift(100, 0.02, undefined, { sc: { st: 120.6, sh: 5000.2, ch: 700 } }))
    assert.deepEqual(c.report(env, 200).shifts[0].sc, { st: 121, sh: 5000, ch: 700 })
  })
})

describe('createJankCollector：上报', () => {
  it('报告的形状：版本、时刻、数字、窗口起点、明细、贡献榜、路由、视口；fonts 有才写', () => {
    const c = createJankCollector({ vp: () => VP })
    c.route(10, '/s/x')
    c.shift(shift(500, 0.0312))
    const r = c.report({ ok: true, w: 1280.4, h: 720, dpr: 1.25, fonts: 840.7 }, 12345.6)
    assert.equal(r.v, JANK_VERSION)
    assert.equal(r.at, 12346)
    assert.equal(r.ok, true)
    assert.equal(r.count, 1)
    assert.equal(r.cls, 0.0312)
    assert.equal(r.clsAt, 500)
    assert.deepEqual(r.vp, { w: 1280, h: 720, dpr: 1.25 })
    assert.equal(r.fonts, 841)
    assert.equal(r.routes.length, 1)
    assert.equal(c.report({ ok: false, w: 1, h: 1, dpr: 1 }, 1).fonts, undefined)
    assert.equal(c.report({ ok: false, w: 1, h: 1, dpr: 1 }, 1).ok, false)
    // 序列化往返不丢东西
    assert.deepEqual(JSON.parse(JSON.stringify(r)), r)
  })

  it('明细满了挤掉分数最小的，页面刚打开时的开头几条受保护', () => {
    const c = createJankCollector({ vp: () => VP })
    for (let i = 0; i < JANK_DETAIL_KEEP + 100; i++) c.shift(shift(i * 5, i < JANK_REPORT_FIRST ? 0.0006 : 0.001 + (i % 50) * 1e-4))
    const r = c.report(env, 1e6)
    assert.equal(r.count, JANK_DETAIL_KEEP + 100)
    assert.ok(r.shifts.length <= JANK_REPORT_MAX)
    const times = r.shifts.map(s => s.t)
    for (let i = 0; i < JANK_REPORT_FIRST; i++) assert.ok(times.includes(i * 5), `开头第 ${i} 条（分数很小）也要留着`)
    assert.equal(r.dropped, r.count + r.inputN - r.shifts.length)
  })

  it('最坏情况的体积：满额、描述写满，序列化后也远小于上报上限', () => {
    const c = createJankCollector({ vp: () => VP })
    const long = (k: string) => k.repeat(JANK_DESC_MAX)
    c.route(1, '/' + 'r'.repeat(200))
    for (let i = 0; i < 3000; i++) {
      c.mutated(i * 4, [long('m'), long('n'), long('o'), long('p')])
      c.shift(
        shift(i * 4 + 1, 0.001 + (i % 97) * 1e-4, [
          src(long('a') + i, [0, 0, 500, 500], [0, 40, 500, 500]),
          src(long('b') + i, [0, 0, 400, 400], [0, 40, 400, 400]),
          src(long('c') + i, [0, 0, 300, 300], [0, 40, 300, 300]),
        ], { sc: { st: 123456, sh: 9876543, ch: 800 } }),
      )
    }
    // 上报整体上限是 100 KB（pageDiag.REPORT_MAX_BYTES，服务端 128 KB）：抖动记录最坏情况要留一半以上给面包屑与环境信息
    const bytes = new TextEncoder().encode(JSON.stringify(c.report(env, 1e6))).length
    assert.ok(bytes < 50 * 1024, `最坏情况 ${bytes} 字节`)
  })

  it('reset 清零重记；之后的数字从头算，但「现在在哪个路由」留着', () => {
    const c = createJankCollector({ vp: () => VP })
    c.route(1, '/a')
    c.route(2, '/b')
    c.mutated(5, ['+x'])
    c.shift(shift(10, 0.1))
    c.shift(shift(20, 0.1, undefined, { input: true }))
    c.reset()
    assert.deepEqual(c.stats(), { total: 0, cls: 0, count: 0, big: 0, worst: 0, inputN: 0, inputSum: 0 })
    const r = c.report(env, 100)
    assert.deepEqual([r.shifts, r.culprits], [[], []])
    assert.deepEqual(r.routes, [{ t: 2, p: '/b' }], '只留当前所在的路由，历史清掉')
    c.shift(shift(30, 0.02))
    const after = c.report(env, 100).shifts[0]
    assert.equal(after.mut, undefined, '增删记录也清掉了')
    assert.equal(after.p, '/b', '清零之后的偏移仍知道自己在哪一页')
    assert.equal(after.rs, 28, '离路由切换多久照旧从切换那一刻算')
  })

  it('reset 前没有任何路由记录也不出错', () => {
    const c = createJankCollector({ vp: () => VP })
    c.reset()
    assert.deepEqual(c.report(env, 10).routes, [])
    c.shift(shift(5, 0.02))
    assert.equal(c.report(env, 10).shifts[0].p, undefined)
  })
})

describe('describeNode：元素的简短描述', () => {
  const el = (tag: string, cls: unknown, attrs: Record<string, string> = {}, parent: NodeLike | null = null): NodeLike => ({
    tagName: tag,
    className: cls,
    parentElement: parent,
    getAttribute: (n: string) => attrs[n] ?? null,
  })

  it('标签名 + 至多三个类名；自己有 data-testid 写 @名字', () => {
    assert.equal(describeNode(el('DIV', 'flex items-center gap-2 px-3 text-xs')), 'div.flex.items-center.gap-2')
    assert.equal(describeNode(el('SECTION', '', { 'data-testid': 'task-strip' })), 'section @task-strip')
    assert.equal(describeNode(el('span', '  a   b ')), 'span.a.b', '多余空白不产生空类名')
  })

  it('自己没有 data-testid：向上找最近的祖先，写 ^名字；超过 JANK_TESTID_UP 层不找', () => {
    const root = el('div', 'root', { 'data-testid': 'feedback-dock' })
    const l1 = el('div', 'l1', {}, root)
    const l2 = el('div', 'l2', {}, l1)
    assert.equal(describeNode(l2), 'div.l2 ^feedback-dock')
    let deep: NodeLike = root
    for (let i = 0; i < JANK_TESTID_UP + 1; i++) deep = el('div', `d${i}`, {}, deep)
    assert.equal(describeNode(deep), `div.d${JANK_TESTID_UP}`, '太远的祖先不算')
    // 最近的优先
    const near = el('div', 'near', { 'data-testid': 'near-box' }, root)
    assert.equal(describeNode(el('b', '', {}, near)), 'b ^near-box')
  })

  it('不记文字、id 与其它属性；SVG 的 className 是对象时当没有类名；取属性抛错也不崩', () => {
    const e = { tagName: 'svg', className: { baseVal: 'icon' }, getAttribute: () => { throw new Error('x') } } as unknown as NodeLike
    assert.equal(describeNode(e), 'svg')
    const withId = el('div', 'a', { id: 'secret-id', 'data-x': 'secret' })
    assert.equal(describeNode(withId), 'div.a')
    assert.equal(describeNode(null), '')
    assert.equal(describeNode(undefined), '')
    assert.equal(describeNode({}), '')
  })

  it('长度受限：类名各截 28 字符，整体不超过 JANK_DESC_MAX', () => {
    const d = describeNode(el('div', `${'a'.repeat(60)} ${'b'.repeat(60)} ${'c'.repeat(60)}`, { 'data-testid': 't'.repeat(100) }))
    assert.ok(d.length <= JANK_DESC_MAX)
    assert.ok(d.startsWith(`div.${'a'.repeat(28)}.${'b'.repeat(28)}`))
  })
})

describe('parseJankReport：从上报内容里取出抖动记录', () => {
  it('collector 生成的报告能原样读回；序列化往返后也一样', () => {
    const c = createJankCollector({ vp: () => VP })
    c.route(1, '/s/x')
    c.mutated(90, ['+div.a'])
    c.shift(shift(100, 0.05))
    const r = c.report({ ok: true, w: 1000, h: 800, dpr: 2, fonts: 50 }, 500)
    assert.deepEqual(parseJankReport(JSON.parse(JSON.stringify(r)))?.culprits, r.culprits)
    const back = parseJankReport(JSON.parse(JSON.stringify(r)))
    assert.ok(back)
    assert.equal(back.cls, r.cls)
    assert.equal(back.count, r.count)
    assert.equal(back.shifts.length, r.shifts.length)
    assert.deepEqual(back.vp, r.vp)
    assert.equal(back.fonts, 50)
  })

  it('版本不对 / 不是对象 / 数组都返回 null；缺的数字当 0；不信任内容里的类型', () => {
    for (const bad of [null, undefined, 'x', 3, [], {}, { v: 2 }, { v: '1' }]) assert.equal(parseJankReport(bad), null, JSON.stringify(bad))
    const r = parseJankReport({ v: 1, cls: '0.5', count: 4, culprits: [{ d: 7, n: 'x' }, 'nope', null], shifts: 'x', routes: [{ t: 1, p: 9 }], vp: 3 })
    assert.ok(r)
    assert.equal(r.cls, 0, '字符串不当数字')
    assert.equal(r.count, 4)
    assert.deepEqual(r.shifts, [])
    assert.equal(r.culprits.length, 1)
    assert.deepEqual(r.culprits[0], { d: '7', n: 0, s: 0, my: 0, t1: 0, t2: 0 })
    assert.deepEqual(r.routes, [{ t: 1, p: '9' }])
    assert.deepEqual(r.vp, { w: 0, h: 0, dpr: 1 })
    assert.equal(r.ok, true)
    assert.equal(parseJankReport({ v: 1, ok: false })?.ok, false)
  })
})
