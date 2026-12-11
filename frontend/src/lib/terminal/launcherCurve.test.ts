// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { CurvePoint, LauncherCurve } from '../../api/terminal'
import {
  CURVE_DEFAULT_VIEW,
  CURVE_POINT_LIMIT,
  CURVE_VIEWS,
  bandPaths,
  buildChart,
  buildCharts,
  cpuScale,
  curveIntro,
  emptyText,
  fmtAxisMB,
  fmtClock,
  fmtDay,
  fmtDayClock,
  fmtMinutes,
  gapNote,
  hoverText,
  isCurveView,
  limitInScale,
  limitNote,
  memScale,
  niceScale,
  peakOf,
  pointAt,
  procsScale,
  retentionNote,
  seriesPaths,
  sortedPoints,
  splitSegments,
  stepMsOf,
  summarize,
  summaryLines,
  timeTicks,
  xOf,
  yOf,
  type ChartBox,
} from './launcherCurve'

const MIN = 60_000
// 用本地时间构造，断言里的钟点在任何时区都成立
const at = (h: number, m = 0, d = 8) => new Date(2026, 11, d, h, m, 0, 0).getTime()

const box: ChartBox = { w: 400, h: 200, left: 40, right: 10, top: 10, bottom: 20 }

function pt(t: number, over: Partial<CurvePoint> = {}): CurvePoint {
  return { t, peak_mb: 400, avg_mb: 300, procs: 3, cpu_avg: 10, cpu_peak: 40, ...over }
}

function curve(over: Partial<LauncherCurve> = {}): LauncherCurve {
  const from = at(12)
  return {
    launcher_id: 'l1',
    view: '3h',
    step_min: 1,
    from,
    to: from + 179 * MIN,
    engine: 'sdk',
    limit_mb: 0,
    points: [],
    runs: [],
    gap_minutes: 0,
    retention_days: 7,
    ...over,
  }
}

describe('视图与点数上限', () => {
  it('三个视图：3 小时 / 24 小时 / 7 日，默认 3 小时，点数上限 180 / 288 / 336', () => {
    assert.deepEqual(CURVE_VIEWS.map(v => v.id), ['3h', '24h', '7d'])
    assert.deepEqual(CURVE_VIEWS.map(v => v.label), ['3 小时', '24 小时', '7 日'])
    assert.equal(CURVE_DEFAULT_VIEW, '3h')
    assert.deepEqual(CURVE_POINT_LIMIT, { '3h': 180, '24h': 288, '7d': 336 })
    assert.ok(isCurveView('24h'))
    assert.ok(!isCurveView('1h'))
    assert.ok(!isCurveView(undefined))
  })
})

describe('数字与时间的写法', () => {
  it('内存轴：不到 1 GB 写 MB，再大写 GB（整数不带小数点，最多两位）', () => {
    assert.equal(fmtAxisMB(0), '0 MB')
    assert.equal(fmtAxisMB(512), '512 MB')
    assert.equal(fmtAxisMB(1024), '1 GB')
    assert.equal(fmtAxisMB(1280), '1.25 GB')
    assert.equal(fmtAxisMB(3072), '3 GB')
    assert.equal(fmtAxisMB(-1), '—')
    assert.equal(fmtAxisMB(Number.NaN), '—')
  })
  it('分钟数的口语写法', () => {
    assert.equal(fmtMinutes(0), '0 分钟')
    assert.equal(fmtMinutes(45), '45 分钟')
    assert.equal(fmtMinutes(120), '2 小时')
    assert.equal(fmtMinutes(125), '2 小时 5 分钟')
    assert.equal(fmtMinutes(-3), '0 分钟')
  })
  it('时钟与日期：补零、月/日不补零', () => {
    assert.equal(fmtClock(at(9, 5)), '09:05')
    assert.equal(fmtDay(at(9, 5)), '12/8')
    assert.equal(fmtDayClock(at(23, 30, 9)), '12/9 23:30')
  })
})

describe('刻度', () => {
  it('内存轴：间隔取 2 的幂、最大值落在刻度上、刻度线不超过 5 条（不含 0）', () => {
    assert.deepEqual(memScale(0), { max: 32, ticks: [0, 32] })
    assert.deepEqual(memScale(436), { max: 512, ticks: [0, 128, 256, 384, 512] })
    assert.deepEqual(memScale(3225), { max: 4096, ticks: [0, 1024, 2048, 3072, 4096] })
    for (const v of [1, 50, 99, 700, 1500, 5000, 12000, 70000, 900000]) {
      const s = memScale(v)
      assert.ok(s.max >= Math.min(v, 65536 * 5), `${v} 的上界 ${s.max}`)
      assert.ok(s.ticks.length - 1 <= 5 || v > 65536 * 5, `${v} 的刻度线数 ${s.ticks.length - 1}`)
      assert.equal(s.ticks[0], 0)
      assert.equal(s.ticks[s.ticks.length - 1], s.max)
    }
    assert.deepEqual(memScale(Number.NaN), { max: 32, ticks: [0, 32] })
  })
  it('通用刻度取 1 / 2 / 5 × 10^k；整数刻度（进程数）间隔不小于 1', () => {
    assert.deepEqual(niceScale(100, 2), { max: 100, ticks: [0, 50, 100] })
    assert.deepEqual(niceScale(7, 3), { max: 10, ticks: [0, 5, 10] })
    assert.deepEqual(niceScale(0.8, 4), { max: 0.8, ticks: [0, 0.2, 0.4, 0.6, 0.8] })
    assert.ok(Number.isFinite(niceScale(Number.NaN, 3).max) && niceScale(Number.NaN, 3).max > 0, 'NaN 不让刻度坏掉')
    const ints = niceScale(1, 3, true)
    assert.deepEqual(ints, { max: 1, ticks: [0, 1] })
    for (const t of procsScale(8.4).ticks) assert.ok(Number.isInteger(t), `进程数刻度 ${t} 不是整数`)
    assert.deepEqual(procsScale(0), { max: 2, ticks: [0, 1, 2] })
    assert.deepEqual(procsScale(2.1), { max: 3, ticks: [0, 1, 2, 3] })
  })
  it('CPU 轴至少画到 100%（一个核满载），多核时往上放大', () => {
    assert.deepEqual(cpuScale(12), { max: 100, ticks: [0, 50, 100] })
    assert.deepEqual(cpuScale(0), { max: 100, ticks: [0, 50, 100] })
    const big = cpuScale(262)
    assert.ok(big.max >= 262)
    assert.equal(big.ticks[0], 0)
  })
})

describe('时间轴刻度', () => {
  it('3 小时视图：对齐到本地的整 30 分钟，窄屏放不下就换成整点', () => {
    const from = at(12, 12)
    const to = from + 179 * MIN
    const wide = timeTicks('3h', from, to, 8)
    assert.deepEqual(wide.map(t => t.label), ['12:30', '13:00', '13:30', '14:00', '14:30', '15:00'])
    for (const t of wide) assert.ok(t.t >= from && t.t <= to)
    const narrow = timeTicks('3h', from, to, 3)
    assert.deepEqual(narrow.map(t => t.label), ['13:00', '14:00', '15:00'])
  })
  it('24 小时视图：整 2 / 4 小时对齐，0 点那一格写日期', () => {
    const from = at(10, 3)
    const to = from + 24 * 60 * MIN
    const ticks = timeTicks('24h', from, to, 14)
    assert.ok(ticks.length >= 10 && ticks.length <= 13, `刻度数 ${ticks.length}`)
    assert.ok(ticks.some(t => t.label === '12/9'), `0 点要写日期：${ticks.map(t => t.label).join(' ')}`)
    const four = timeTicks('24h', from, to, 7)
    assert.ok(four.length <= 7)
    for (const t of four) assert.equal(new Date(t.t).getHours() % 4, 0)
  })
  it('7 日视图：本地 0 点，标签都是日期；放不下就隔天', () => {
    const from = at(10, 0, 2)
    const to = from + 7 * 24 * 60 * MIN
    const days = timeTicks('7d', from, to, 12)
    assert.deepEqual(days.map(t => t.label), ['12/3', '12/4', '12/5', '12/6', '12/7', '12/8', '12/9'])
    for (const t of days) assert.equal(new Date(t.t).getHours(), 0)
    const sparse = timeTicks('7d', from, to, 4)
    assert.deepEqual(sparse.map(t => t.label), ['12/3', '12/5', '12/7', '12/9'])
  })
  it('起点晚于终点或窗口里放不下任何刻度：不抛错、给空数组', () => {
    assert.deepEqual(timeTicks('3h', 10, 5), [])
    assert.deepEqual(timeTicks('3h', at(12, 1), at(12, 20)), [])
  })
})

describe('坐标换算', () => {
  it('xOf：窗口起点在左边界、终点在右边界，超出夹住', () => {
    assert.equal(xOf(box, 1000, 2000, 1000), 40)
    assert.equal(xOf(box, 1000, 2000, 2000), 390)
    assert.equal(xOf(box, 1000, 2000, 1500), 215)
    assert.equal(xOf(box, 1000, 2000, 0), 40)
    assert.equal(xOf(box, 1000, 2000, 9999), 390)
    assert.equal(xOf(box, 5, 5, 5), 40, '窗口长度为 0 不除零')
  })
  it('yOf：0 在底边、最大值在上边，负数 / NaN / 超出夹住', () => {
    assert.equal(yOf(box, 100, 0), 180)
    assert.equal(yOf(box, 100, 100), 10)
    assert.equal(yOf(box, 100, 50), 95)
    assert.equal(yOf(box, 100, -5), 180)
    assert.equal(yOf(box, 100, 500), 10)
    assert.equal(yOf(box, 100, Number.NaN), 180)
    assert.equal(yOf(box, 0, 5), 180)
  })
  it('stepMsOf：每点多少分钟换成毫秒，缺省按 1 分钟', () => {
    assert.equal(stepMsOf({ step_min: 5 }), 5 * MIN)
    assert.equal(stepMsOf({ step_min: 0 }), MIN)
  })
})

describe('点、段与路径', () => {
  it('sortedPoints：按时间升序、丢掉没有时间的点、不改原数组', () => {
    const src = [pt(3 * MIN), pt(1 * MIN), pt(Number.NaN), pt(2 * MIN)]
    const got = sortedPoints(src)
    assert.deepEqual(got.map(p => p.t), [MIN, 2 * MIN, 3 * MIN])
    assert.equal(src[0]!.t, 3 * MIN)
    assert.deepEqual(sortedPoints(null), [])
    assert.deepEqual(sortedPoints(undefined), [])
  })
  it('splitSegments：相隔超过 1.5 个步长就断开（缺一个点以内仍连着）', () => {
    const pts = [pt(0), pt(MIN), pt(2 * MIN), pt(4 * MIN), pt(10 * MIN), pt(11 * MIN)]
    const segs = splitSegments(pts, MIN)
    assert.deepEqual(segs.map(s => s.map(p => p.t / MIN)), [[0, 1, 2], [4], [10, 11]])
    assert.deepEqual(splitSegments([], MIN), [])
    const near = splitSegments([pt(0), pt(MIN * 1.5)], MIN)
    assert.equal(near.length, 1, '正好 1.5 个步长不断')
  })
  it('seriesPaths：每段一条折线，单点画成圆点', () => {
    const segs = [[pt(0), pt(MIN)], [pt(5 * MIN)]]
    const r = seriesPaths(segs, p => p.t / MIN, p => p.peak_mb)
    assert.deepEqual(r.lines, ['M0 400 L1 400'])
    assert.deepEqual(r.dots, [{ x: 5, y: 400 }])
    assert.deepEqual(seriesPaths([], () => 0, () => 0), { lines: [], dots: [] })
  })
  it('bandPaths：两个点以上的段才有色带，上沿正向、下沿反向并闭合', () => {
    const segs = [[pt(0), pt(MIN), pt(2 * MIN)], [pt(9 * MIN)]]
    const r = bandPaths(segs, p => p.t / MIN, () => 10, () => 20)
    assert.deepEqual(r, ['M0 10 L1 10 L2 10 L2 20 L1 20 L0 20 Z'])
  })
})

describe('一张图', () => {
  const pts = [pt(at(12), { peak_mb: 400, avg_mb: 300 }), pt(at(12, 1), { peak_mb: 800, avg_mb: 500 }), pt(at(12, 2), { peak_mb: 600, avg_mb: 450 })]

  it('内存图：刻度、上沿 / 平均线、色带、竖线都按窗口换算', () => {
    const c = curve({ points: pts, runs: [{ t: at(12, 1), run_id: 'run-b' }, { t: at(8), run_id: 'old' }] })
    const ch = buildChart(c, box, { id: 'mem', top: p => p.peak_mb, mid: p => p.avg_mb, scale: memScale, label: fmtAxisMB })
    assert.equal(ch.empty, false)
    assert.equal(ch.yMax, 1024)
    assert.deepEqual(ch.yTicks.map(t => t.label), ['0 MB', '256 MB', '512 MB', '768 MB', '1 GB'])
    assert.equal(ch.yTicks[0]!.y, 180)
    assert.equal(ch.yTicks[ch.yTicks.length - 1]!.y, 10)
    assert.equal(ch.top.lines.length, 1)
    assert.equal(ch.mid?.lines.length, 1)
    assert.equal(ch.band.length, 1)
    assert.equal(ch.ref, null)
    assert.deepEqual(ch.runs.map(r => r.runId), ['run-b'], '窗口之外的运行标记不画')
    assert.ok(ch.runs[0]!.x > 40 && ch.runs[0]!.x < 390)
    assert.ok(ch.xTicks.length >= 2)
    for (const k of ch.xTicks) assert.ok(k.x >= 40 && k.x <= 390)
  })
  it('内存上限在峰值的 4 倍以内：画进刻度并带一条参考线；更远就不画，改用一句话', () => {
    const near = curve({ points: pts, limit_mb: 1024 })
    const ch = buildCharts(near, { mem: box, procs: box, cpu: box })[0]!
    assert.equal(ch.id, 'mem')
    assert.equal(ch.ref?.v, 1024)
    assert.equal(ch.ref?.label, '上限 1 GB')
    assert.ok(ch.yMax >= 1024)
    assert.equal(limitNote(near), '')

    const far = curve({ points: pts, limit_mb: 4096 })
    const chFar = buildCharts(far, { mem: box, procs: box, cpu: box })[0]!
    assert.equal(chFar.ref, null)
    assert.equal(chFar.yMax, 1024, '上限不拉高刻度')
    assert.match(limitNote(far), /桥内存上限 4\.0 GB，远高于这段时间的峰值（800 MB），没有画进图里/)
  })
  it('参考线：上限是 0 就不画；上限比峰值高时刻度要把它包进去（线不能被夹在最上沿）', () => {
    const spec = { id: 'mem' as const, top: (p: CurvePoint) => p.peak_mb, mid: (p: CurvePoint) => p.avg_mb, scale: memScale, label: fmtAxisMB }
    assert.equal(buildChart(curve({ points: pts }), box, { ...spec, ref: { v: 0, label: '上限 0' } }).ref, null)
    const low = curve({ points: [pt(at(12), { peak_mb: 300, avg_mb: 200 })], limit_mb: 1000 })
    const ch = buildCharts(low, { mem: box, procs: box, cpu: box })[0]!
    assert.ok(ch.yMax >= 1000, `刻度要包住上限线：${ch.yMax}`)
    assert.ok(ch.ref !== null && ch.ref.y > box.top, '上限线落在绘图区里，不是被夹在最上沿')
  })
  it('limitInScale / peakOf', () => {
    assert.ok(limitInScale(1000, 300))
    assert.ok(limitInScale(1200, 300), '正好 4 倍画')
    assert.ok(!limitInScale(1201, 300))
    assert.ok(limitInScale(500, 0), '没有数据时有上限就画')
    assert.ok(!limitInScale(0, 300))
    assert.equal(peakOf(curve({ points: pts })), 800)
    assert.equal(peakOf(curve()), 0)
  })
  it('三张图：进程数一条线、CPU 峰值与平均之间有色带；没有数据都是空图', () => {
    const charts = buildCharts(curve({ points: pts }), { mem: box, procs: box, cpu: box })
    assert.deepEqual(charts.map(c => c.id), ['mem', 'procs', 'cpu'])
    assert.equal(charts[1]!.mid, null)
    assert.deepEqual(charts[1]!.band, [])
    assert.equal(charts[2]!.band.length, 1)
    assert.deepEqual(charts[2]!.yTicks.map(t => t.label), ['0%', '50%', '100%'])
    const empty = buildCharts(curve(), { mem: box, procs: box, cpu: box })
    assert.ok(empty.every(c => c.empty && c.top.lines.length === 0 && c.band.length === 0))
  })
  it('中间缺数据：线在那里断开，不连过去', () => {
    const gap = [pt(at(12)), pt(at(12, 1)), pt(at(12, 30)), pt(at(12, 31))]
    const ch = buildChart(curve({ points: gap }), box, { id: 'procs', top: p => p.procs, scale: procsScale, label: String })
    assert.equal(ch.top.lines.length, 2)
  })
  it('只有一个点：画成圆点，不抛错', () => {
    const ch = buildChart(curve({ points: [pt(at(12, 5))] }), box, { id: 'mem', top: p => p.peak_mb, mid: p => p.avg_mb, scale: memScale, label: fmtAxisMB })
    assert.equal(ch.top.lines.length, 0)
    assert.equal(ch.top.dots.length, 1)
    assert.equal(ch.mid?.dots.length, 1)
  })
})

describe('悬停取点', () => {
  const c = curve({
    points: [pt(at(12)), pt(at(12, 1)), pt(at(12, 2)), pt(at(12, 30)), pt(at(12, 31), { filled: true })],
  })
  const px = (t: number) => xOf(box, c.from, c.to, t)

  it('落在点上取这个点；落在空档里是 -1', () => {
    assert.equal(pointAt(c, box, px(at(12))), 0)
    assert.equal(pointAt(c, box, px(at(12, 1))), 1)
    assert.equal(pointAt(c, box, px(at(12, 31))), 4)
    assert.equal(pointAt(c, box, px(at(12, 15))), -1, '12:15 夹在缺数据的空档里')
    assert.equal(pointAt(curve(), box, 100), -1, '没有点')
  })
  it('悬停的文字：时刻、内存峰值与平均、进程与 CPU；有上限时带占比；补齐的点会说明', () => {
    const h = hoverText(c.points[0]!, { view: '3h', step_min: 1, limit_mb: 0 })
    assert.equal(h.head, '12:00')
    assert.deepEqual(h.body, ['内存峰值 400 MB · 平均 300 MB', '3 个进程 · CPU 平均 10% · 峰值 40%'])
    const h2 = hoverText(c.points[4]!, { view: '24h', step_min: 5, limit_mb: 800 })
    assert.equal(h2.head, '12/8 12:31 起 5 分钟')
    assert.equal(h2.body[0], '内存峰值 400 MB · 平均 300 MB（上限的 50%）')
    assert.match(h2.body[2]!, /没有写新行/)
  })
  it('悬停的文字：补齐的点按引擎说是谁没写新行——SDK 是垫片，CLI 预设（#407）是主机', () => {
    const filled = pt(at(12), { peak_mb: 400, avg_mb: 300, filled: true })
    assert.match(hoverText(filled, { view: '3h', step_min: 1, limit_mb: 0, engine: 'sdk' }).body[2]!, /^垫片这一段没有写新行/)
    assert.match(hoverText(filled, { view: '3h', step_min: 1, limit_mb: 0 }).body[2]!, /^垫片这一段没有写新行/, '没给引擎照旧')
    assert.match(hoverText(filled, { view: '3h', step_min: 1, limit_mb: 0, engine: 'cli' }).body[2]!, /^主机这一段没有写新行/)
  })
  it('悬停的文字：峰值是 0（没有内存数据）时不写「上限的 0%」', () => {
    const h = hoverText(pt(at(12), { peak_mb: 0, avg_mb: 0 }), { view: '3h', step_min: 1, limit_mb: 800 })
    assert.equal(h.body[0], '内存峰值 0 MB · 平均 0 MB')
  })
})

describe('摘要与说明', () => {
  const pts = [pt(at(12), { peak_mb: 400, avg_mb: 300 }), pt(at(12, 1), { peak_mb: 900, avg_mb: 500, procs: 6, cpu_avg: 30, cpu_peak: 90 })]

  it('没有点：摘要是 null、没有摘要句', () => {
    assert.equal(summarize({ points: [], limit_mb: 0 }), null)
    assert.deepEqual(summaryLines(curve()), [])
  })
  it('峰值、平均、最多进程、CPU；有上限时算占比与告警档', () => {
    const s = summarize({ points: pts, limit_mb: 1000 })!
    assert.equal(s.peakMB, 900)
    assert.equal(s.peakAt, at(12, 1))
    assert.equal(s.avgMB, 400)
    assert.equal(s.maxProcs, 6)
    assert.equal(s.cpuAvg, 20)
    assert.equal(s.cpuPeak, 90)
    assert.equal(s.limitPct, 90)
    assert.equal(s.level, 'warn')
    assert.equal(summarize({ points: pts, limit_mb: 900 })!.level, 'bad')
    assert.equal(summarize({ points: pts, limit_mb: 4000 })!.level, 'ok')
    assert.equal(summarize({ points: pts, limit_mb: 0 })!.limitPct, null)
    assert.equal(summarize({ points: pts, limit_mb: 0 })!.level, 'ok')
  })
  it('告警档的边界：80% 起是 warn、100% 起是 bad，79% 仍是 ok；峰值并列时写最早出现的那个时刻', () => {
    const level = (peak: number, limit: number) => summarize({ points: [pt(at(12), { peak_mb: peak })], limit_mb: limit })!.level
    assert.equal(level(790, 1000), 'ok')
    assert.equal(level(800, 1000), 'warn')
    assert.equal(level(850, 1000), 'warn')
    assert.equal(level(999, 1000), 'warn')
    assert.equal(level(1000, 1000), 'bad')
    assert.equal(level(1500, 1000), 'bad')
    const tie = summarize({ points: [pt(at(12), { peak_mb: 700 }), pt(at(12, 1), { peak_mb: 700 }), pt(at(12, 2), { peak_mb: 500 })], limit_mb: 0 })!
    assert.equal(tie.peakAt, at(12), '峰值并列时写最早出现的那个时刻')
  })
  it('摘要句：写出峰值的时刻；有上限写占比，SDK 没上限写「没有上限」', () => {
    assert.deepEqual(summaryLines(curve({ points: pts, limit_mb: 1000 })), [
      '内存峰值 900 MB（12:01）· 平均 400 MB',
      '峰值是桥内存上限 1000 MB 的 90%',
      '最多 6 个进程 · CPU 平均 20%，峰值 90%',
    ])
    assert.equal(summaryLines(curve({ points: pts, limit_mb: 0 }))[1], '这个预设没有桥内存上限')
    assert.equal(summaryLines(curve({ points: pts, limit_mb: 0, engine: undefined }))[1], '最多 6 个进程 · CPU 平均 20%，峰值 90%')
    assert.match(summaryLines(curve({ view: '7d', points: pts }))[0]!, /内存峰值 900 MB（12\/8 12:01）/)
  })
  it('CLI 预设的曲线（#407）：没有内存上限的概念——摘要里不写「没有桥内存上限」，图下面也没有那句说明', () => {
    assert.deepEqual(summaryLines(curve({ points: pts, limit_mb: 0, engine: 'cli' })), [
      '内存峰值 900 MB（12:01）· 平均 400 MB',
      '最多 6 个进程 · CPU 平均 20%，峰值 90%',
    ])
    assert.equal(limitNote(curve({ points: pts, limit_mb: 0, engine: 'cli' })), '')
  })
  it('曲线弹窗标题下的一句话：SDK 量的是桥进程组（垫片采样），CLI 量的是运行进程树（主机守护进程采样）', () => {
    assert.match(curveIntro('sdk'), /^桥进程组的内存、进程数与 CPU：垫片每隔几秒采样/)
    assert.match(curveIntro('cli'), /^运行进程树（Cursor CLI 与它启动的所有子进程）/)
    assert.match(curveIntro('cli'), /主机上的守护进程每隔几秒采样/)
    assert.doesNotMatch(curveIntro('cli'), /垫片/)
    for (const e of ['sdk', 'cli'] as const) assert.match(curveIntro(e), /只有 Linux 主机采样/)
  })
  it('没有上限的说明、缺口说明、空状态说明、保存说明', () => {
    assert.equal(limitNote(curve({ points: pts, limit_mb: 0 })), '这个预设没有桥内存上限（设成了 0）')
    assert.equal(limitNote(curve({ points: pts, limit_mb: 0, engine: undefined })), '')
    assert.equal(gapNote({ gap_minutes: 0 }), '')
    assert.equal(gapNote({ gap_minutes: 7 }), '运行期间有 7 分钟的数据没取回来（主机日志被截断或 Hub 与主机的连接断过），曲线在那里断开')
    assert.equal(gapNote({ gap_minutes: 125 }).includes('2 小时 5 分钟'), true)
    assert.match(emptyText('3h'), /这 3 小时里没有采到资源数据/)
    assert.match(emptyText('24h'), /这 24 小时里没有采到资源数据/)
    assert.match(emptyText('7d'), /最近 7 天没有这个预设的资源数据/)
    assert.equal(emptyText('7d', 'sdk'), emptyText('7d'), 'SDK 的说法不变')
    assert.match(emptyText('7d'), /垫片太旧/)
    // CLI 预设（#407）：原因是开关后来才打开、Agent 还没升级、非 Linux、没有工作流编号；不提垫片
    const cli = emptyText('7d', 'cli')
    assert.match(cli, /最近 7 天没有这个预设的资源数据/)
    assert.match(cli, /Agent 还没升级/)
    assert.match(cli, /不是 Linux/)
    assert.match(cli, /工作流编号/)
    assert.doesNotMatch(cli, /垫片/)
    assert.equal(emptyText('3h', 'cli'), emptyText('3h'), '短视图的说法与引擎无关')
    assert.match(retentionNote({ retention_days: 7 }), /只留最近 7 天/)
    assert.match(retentionNote(null), /只留最近 7 天/)
    assert.match(retentionNote({ retention_days: 3 }), /只留最近 3 天/)
    assert.match(retentionNote(null), /删除预设时一并删除/)
    assert.match(retentionNote(null), /竖虚线/)
  })
})
