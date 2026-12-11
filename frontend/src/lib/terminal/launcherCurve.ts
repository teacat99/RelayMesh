import type { CurvePoint, CurveViewId, LauncherCurve } from '../../api/terminal'
import { fmtMegabytes } from './launcherRun'

/**
 * 预设资源占用曲线（SDK 预设 #401；开了「记录资源占用」的 CLI 预设 #407）的纯逻辑：服务端已经把分钟数据聚合成不超过 180 / 288 / 336 个点（每点 1 / 5 / 30 分钟），
 * 这里把它们变成图上的坐标、刻度、折线路径与文字。组件只负责画；坐标换算、断点（一段时间没数据就断线，不拿线连过去）、
 * 「好看的」刻度、悬停取点、摘要文字都在这里，由单测钉住。没有任何第三方图表库（手写 SVG）。
 */

// ---------- 视图 ----------

export interface CurveViewChoice {
  id: CurveViewId
  label: string
  /** 一个点代表多长时间，写在按钮的悬停说明里。 */
  step: string
}

export const CURVE_VIEWS: readonly CurveViewChoice[] = [
  { id: '3h', label: '3 小时', step: '每个点 1 分钟' },
  { id: '24h', label: '24 小时', step: '每个点 5 分钟' },
  { id: '7d', label: '7 日', step: '每个点 30 分钟' },
]
export const CURVE_DEFAULT_VIEW: CurveViewId = '3h'
/** 各视图的点数上限（窗口 / 步长，与服务端一致）。 */
export const CURVE_POINT_LIMIT: Record<CurveViewId, number> = { '3h': 180, '24h': 288, '7d': 336 }
/** 数据保存天数（服务端会随接口返回，没有时用它）。 */
export const CURVE_RETENTION_DAYS = 7
/** 打开着的曲线多久重新读一次（有运行在进行时曲线在往前长）。 */
export const CURVE_REFRESH_MS = 30_000

export function isCurveView(v: unknown): v is CurveViewId {
  return v === '3h' || v === '24h' || v === '7d'
}

// ---------- 数字与时间的写法 ----------

const round = (n: number) => Math.round(n * 1e6) / 1e6
const round1 = (n: number) => Math.round(n * 10) / 10
const pad2 = (n: number) => String(n).padStart(2, '0')

export const fmtClock = (ms: number): string => {
  const d = new Date(ms)
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`
}
export const fmtDay = (ms: number): string => {
  const d = new Date(ms)
  return `${d.getMonth() + 1}/${d.getDate()}`
}
export const fmtDayClock = (ms: number): string => `${fmtDay(ms)} ${fmtClock(ms)}`

/** 内存轴刻度的写法：不到 1 GB 写 MB，再大写 GB（最多两位小数，整数不带小数点）。 */
export function fmtAxisMB(v: number): string {
  if (!Number.isFinite(v) || v < 0) return '—'
  if (v >= 1024) return `${Math.round((v / 1024) * 100) / 100} GB`
  return `${Math.round(v)} MB`
}

/** 分钟数的口语写法：「45 分钟」「2 小时」「2 小时 5 分钟」。 */
export function fmtMinutes(min: number): string {
  const m = Math.max(0, Math.round(min))
  if (m < 60) return `${m} 分钟`
  const h = Math.floor(m / 60)
  const r = m % 60
  return r === 0 ? `${h} 小时` : `${h} 小时 ${r} 分钟`
}

// ---------- 刻度 ----------

export interface Scale1D {
  max: number
  ticks: number[]
}

const MEM_STEPS = [32, 64, 128, 256, 512, 1024, 2048, 4096, 8192, 16384, 32768, 65536]

/** 内存轴（MB）：刻度间隔取 2 的幂，最大值向上取到刻度上，刻度线（不含 0）不超过 5 条。 */
export function memScale(maxMB: number): Scale1D {
  const m = Number.isFinite(maxMB) && maxMB > 0 ? maxMB : 0
  const step = MEM_STEPS.find(s => Math.ceil(m / s) <= 5) ?? MEM_STEPS[MEM_STEPS.length - 1]!
  const n = Math.max(1, Math.ceil(m / step))
  return { max: n * step, ticks: Array.from({ length: n + 1 }, (_, i) => i * step) }
}

/** 通用的「好看的」刻度：间隔取 1 / 2 / 5 × 10^k；integer 时间隔不小于 1（进程个数）。 */
export function niceScale(max: number, maxTicks = 3, integer = false): Scale1D {
  const m = Number.isFinite(max) && max > 0 ? max : 0
  const floor = integer ? 1 : 1e-6
  const raw = Math.max(m, floor) / Math.max(1, maxTicks)
  const pow = Math.pow(10, Math.floor(Math.log10(raw)))
  const f = raw / pow
  let step = (f <= 1 ? 1 : f <= 2 ? 2 : f <= 5 ? 5 : 10) * pow
  if (integer) step = Math.max(1, step)
  const n = Math.max(1, Math.ceil(m / step - 1e-9))
  return { max: round(n * step), ticks: Array.from({ length: n + 1 }, (_, i) => round(i * step)) }
}

/** CPU 轴：一个核满载 = 100%；至少画到 100%，免得空闲时的小波动被放大成一座山。 */
export function cpuScale(maxPct: number): Scale1D {
  return niceScale(Math.max(Number.isFinite(maxPct) ? maxPct : 0, 100), 2)
}

/** 进程数轴：整数刻度，至少画到 2。 */
export function procsScale(maxProcs: number): Scale1D {
  return niceScale(Math.max(Number.isFinite(maxProcs) ? maxProcs : 0, 2), 3, true)
}

// ---------- 时间轴 ----------

export interface TimeTick {
  t: number
  label: string
}

/** 每个视图可选的刻度间隔（分钟，由密到疏）；窄屏放不下就换更疏的。 */
const TICK_STEPS: Record<CurveViewId, number[]> = {
  '3h': [30, 60, 120],
  '24h': [120, 240, 360, 720],
  '7d': [1440, 2880],
}

/** 起点之后（含）按本地时钟对齐的刻度：不到一天的间隔对齐到本地 0 点起的整间隔，一天及以上对齐到本地 0 点。 */
function alignedTicks(from: number, to: number, stepMin: number): number[] {
  const out: number[] = []
  if (!(to >= from)) return out
  if (stepMin >= 1440) {
    const d = new Date(from)
    d.setHours(0, 0, 0, 0)
    if (d.getTime() < from) d.setDate(d.getDate() + 1)
    const days = Math.max(1, Math.round(stepMin / 1440))
    while (d.getTime() <= to && out.length < 64) {
      out.push(d.getTime())
      d.setDate(d.getDate() + days)
    }
    return out
  }
  const d = new Date(from)
  d.setSeconds(0, 0)
  const mins = d.getHours() * 60 + d.getMinutes()
  d.setMinutes(d.getMinutes() + ((stepMin - (mins % stepMin)) % stepMin))
  if (d.getTime() < from) d.setMinutes(d.getMinutes() + stepMin)
  while (d.getTime() <= to && out.length < 256) {
    out.push(d.getTime())
    d.setMinutes(d.getMinutes() + stepMin)
  }
  return out
}

/** 时间轴刻度：取最密、又不超过 maxCount 个的那一档；0 点那一格写日期（M/D），其余写时钟（HH:mm），7 日视图都写日期。 */
export function timeTicks(view: CurveViewId, from: number, to: number, maxCount = 7): TimeTick[] {
  const steps = TICK_STEPS[view] ?? TICK_STEPS['3h']
  let picked = steps[steps.length - 1]!
  let ticks: number[] = []
  for (const s of steps) {
    picked = s
    ticks = alignedTicks(from, to, s)
    if (ticks.length <= Math.max(2, maxCount)) break
  }
  return ticks.map(t => {
    const d = new Date(t)
    const midnight = d.getHours() === 0 && d.getMinutes() === 0
    return { t, label: picked >= 1440 || midnight ? fmtDay(t) : fmtClock(t) }
  })
}

// ---------- 点、段与路径 ----------

export interface ChartBox {
  w: number
  h: number
  left: number
  right: number
  top: number
  bottom: number
}

export const plotW = (b: ChartBox): number => Math.max(1, b.w - b.left - b.right)
export const plotH = (b: ChartBox): number => Math.max(1, b.h - b.top - b.bottom)

export function xOf(box: ChartBox, from: number, to: number, t: number): number {
  const span = Math.max(1, to - from)
  const r = Math.min(1, Math.max(0, (t - from) / span))
  return round1(box.left + r * plotW(box))
}

export function yOf(box: ChartBox, max: number, v: number): number {
  const r = max > 0 && Number.isFinite(v) ? Math.min(1, Math.max(0, v / max)) : 0
  return round1(box.top + (1 - r) * plotH(box))
}

export function stepMsOf(c: Pick<LauncherCurve, 'step_min'>): number {
  return Math.max(1, c.step_min || 1) * 60_000
}

/** 按时间升序整理（服务端本来就是升序，这里防御一下），并去掉没有数字的点。 */
export function sortedPoints(points: readonly CurvePoint[] | null | undefined): CurvePoint[] {
  return (points ?? []).filter(p => Number.isFinite(p.t)).slice().sort((a, b) => a.t - b.t)
}

/** 切成连续的段：相邻两点相隔超过 1.5 个步长就断开——中间没有数据，不拿线连过去。 */
export function splitSegments(points: readonly CurvePoint[], stepMs: number): CurvePoint[][] {
  const out: CurvePoint[][] = []
  let cur: CurvePoint[] = []
  for (const p of points) {
    const last = cur[cur.length - 1]
    if (last && p.t - last.t > stepMs * 1.5) {
      out.push(cur)
      cur = []
    }
    cur.push(p)
  }
  if (cur.length) out.push(cur)
  return out
}

export interface Dot {
  x: number
  y: number
}
export interface SeriesPaths {
  /** 每个连续段一条折线（两个点以上才有）。 */
  lines: string[]
  /** 孤立的单点（段里只有一个点）：折线画不出来，画成小圆点。 */
  dots: Dot[]
}

export function seriesPaths(segs: readonly (readonly CurvePoint[])[], x: (p: CurvePoint) => number, y: (p: CurvePoint) => number): SeriesPaths {
  const lines: string[] = []
  const dots: Dot[] = []
  for (const seg of segs) {
    if (seg.length === 1) {
      dots.push({ x: x(seg[0]!), y: y(seg[0]!) })
      continue
    }
    if (seg.length > 1) lines.push(seg.map((p, i) => `${i === 0 ? 'M' : 'L'}${x(p)} ${y(p)}`).join(' '))
  }
  return { lines, dots }
}

/** 两条线之间的色带（峰值与平均之间）：每个连续段一个闭合多边形，上沿正向、下沿反向。 */
export function bandPaths(segs: readonly (readonly CurvePoint[])[], x: (p: CurvePoint) => number, yTop: (p: CurvePoint) => number, yBottom: (p: CurvePoint) => number): string[] {
  const out: string[] = []
  for (const seg of segs) {
    if (seg.length < 2) continue
    const up = seg.map((p, i) => `${i === 0 ? 'M' : 'L'}${x(p)} ${yTop(p)}`)
    const down = [...seg].reverse().map(p => `L${x(p)} ${yBottom(p)}`)
    out.push(`${up.join(' ')} ${down.join(' ')} Z`)
  }
  return out
}

// ---------- 一张图 ----------

export type ChartId = 'mem' | 'procs' | 'cpu'

export interface ChartSpec {
  id: ChartId
  /** 上沿：内存峰值 / 进程数（峰值）/ CPU 峰值。 */
  top: (p: CurvePoint) => number
  /** 中线：内存平均 / CPU 平均；没有就只画上沿。 */
  mid?: (p: CurvePoint) => number
  scale: (max: number) => Scale1D
  label: (v: number) => string
  /** 水平参考线（内存上限）；落在刻度范围之内才画。 */
  ref?: { v: number; label: string } | null
}

export interface Chart {
  id: ChartId
  box: ChartBox
  yMax: number
  yTicks: { v: number; y: number; label: string }[]
  xTicks: { t: number; x: number; label: string }[]
  top: SeriesPaths
  mid: SeriesPaths | null
  band: string[]
  ref: { v: number; y: number; label: string } | null
  runs: { t: number; x: number; runId: string }[]
  empty: boolean
}

export function buildChart(c: LauncherCurve, box: ChartBox, spec: ChartSpec): Chart {
  const pts = sortedPoints(c.points)
  const stepMs = stepMsOf(c)
  const segs = splitSegments(pts, stepMs)
  const x = (p: CurvePoint) => xOf(box, c.from, c.to, p.t)
  const ref = spec.ref && spec.ref.v > 0 ? spec.ref : null
  const maxTop = pts.reduce((m, p) => Math.max(m, spec.top(p)), 0)
  const scale = spec.scale(Math.max(maxTop, ref ? ref.v : 0) * 1.05)
  const y = (v: number) => yOf(box, scale.max, v)
  const maxTicks = Math.max(2, Math.floor(plotW(box) / 56))
  return {
    id: spec.id,
    box,
    yMax: scale.max,
    yTicks: scale.ticks.map(v => ({ v, y: y(v), label: spec.label(v) })),
    xTicks: timeTicks(c.view, c.from, c.to, maxTicks).map(k => ({ t: k.t, x: xOf(box, c.from, c.to, k.t), label: k.label })),
    top: seriesPaths(segs, x, p => y(spec.top(p))),
    mid: spec.mid ? seriesPaths(segs, x, p => y(spec.mid!(p))) : null,
    band: spec.mid ? bandPaths(segs, x, p => y(spec.top(p)), p => y(spec.mid!(p))) : [],
    ref: ref ? { v: ref.v, y: y(ref.v), label: ref.label } : null,
    runs: (c.runs ?? []).filter(r => r.t >= c.from && r.t <= c.to).map(r => ({ t: r.t, x: xOf(box, c.from, c.to, r.t), runId: r.run_id })),
    empty: pts.length === 0,
  }
}

/**
 * 内存上限这条线要不要画进刻度：上限在这段时间峰值的 4 倍以内才画（再远，画进去只会把曲线压成贴底的一条线），
 * 画不进去的用一句话写在图下面（limitNote）。
 */
export function limitInScale(limitMB: number, peakMB: number): boolean {
  return limitMB > 0 && (peakMB <= 0 || limitMB <= peakMB * 4)
}

export function peakOf(c: Pick<LauncherCurve, 'points'>): number {
  return sortedPoints(c.points).reduce((m, p) => Math.max(m, p.peak_mb), 0)
}

/** 这条曲线要画的三张图（内存 / 进程数 / CPU）。boxes 给每张图的尺寸。 */
export function buildCharts(c: LauncherCurve, boxes: Record<ChartId, ChartBox>): Chart[] {
  const peak = peakOf(c)
  const ref = limitInScale(c.limit_mb, peak) ? { v: c.limit_mb, label: `上限 ${fmtAxisMB(c.limit_mb)}` } : null
  return [
    buildChart(c, boxes.mem, { id: 'mem', top: p => p.peak_mb, mid: p => p.avg_mb, scale: memScale, label: fmtAxisMB, ref }),
    buildChart(c, boxes.procs, { id: 'procs', top: p => p.procs, scale: procsScale, label: v => String(v) }),
    buildChart(c, boxes.cpu, { id: 'cpu', top: p => p.cpu_peak, mid: p => p.cpu_avg, scale: cpuScale, label: v => `${v}%` }),
  ]
}

// ---------- 悬停 ----------

/** 横坐标 → 离它最近的点的下标；离得超过一个步长（落在没有数据的空档里）返回 -1。 */
export function pointAt(c: Pick<LauncherCurve, 'points' | 'step_min' | 'from' | 'to'>, box: ChartBox, px: number): number {
  const pts = sortedPoints(c.points)
  if (!pts.length) return -1
  const t = c.from + ((px - box.left) / plotW(box)) * (c.to - c.from)
  const stepMs = stepMsOf(c)
  let best = -1
  let bestD = Infinity
  for (let i = 0; i < pts.length; i++) {
    const d = Math.abs(pts[i]!.t - t)
    if (d < bestD) {
      bestD = d
      best = i
    }
  }
  return bestD <= stepMs ? best : -1
}

export interface HoverText {
  head: string
  body: string[]
}

export function hoverText(p: CurvePoint, c: Pick<LauncherCurve, 'view' | 'step_min' | 'limit_mb' | 'engine'>): HoverText {
  const when = c.view === '3h' ? fmtClock(p.t) : fmtDayClock(p.t)
  const head = c.step_min > 1 ? `${when} 起 ${c.step_min} 分钟` : when
  const body = [
    `内存峰值 ${fmtMegabytes(p.peak_mb)} · 平均 ${fmtMegabytes(p.avg_mb)}`,
    `${p.procs} 个进程 · CPU 平均 ${Math.round(p.cpu_avg)}% · 峰值 ${Math.round(p.cpu_peak)}%`,
  ]
  if (c.limit_mb > 0 && p.peak_mb > 0) body[0] += `（上限的 ${Math.round((p.peak_mb / c.limit_mb) * 100)}%）`
  if (p.filled) body.push(`${c.engine === 'cli' ? '主机' : '垫片'}这一段没有写新行，按上一行补齐的，不是真实采样`)
  return { head, body }
}

// ---------- 摘要与说明 ----------

export interface CurveSummary {
  peakMB: number
  peakAt: number
  avgMB: number
  maxProcs: number
  cpuAvg: number
  cpuPeak: number
  limitMB: number
  /** 峰值占内存上限的百分比；没有上限时为 null。 */
  limitPct: number | null
  /** ok：离上限还远；warn：峰值到了上限的 80% 以上；bad：碰到或超过上限。 */
  level: 'ok' | 'warn' | 'bad'
}

export function summarize(c: Pick<LauncherCurve, 'points' | 'limit_mb'>): CurveSummary | null {
  const pts = sortedPoints(c.points)
  if (!pts.length) return null
  let peakMB = 0
  let peakAt = pts[0]!.t
  let sumAvg = 0
  let sumCpu = 0
  let maxProcs = 0
  let cpuPeak = 0
  for (const p of pts) {
    if (p.peak_mb > peakMB) {
      peakMB = p.peak_mb
      peakAt = p.t
    }
    sumAvg += p.avg_mb
    sumCpu += p.cpu_avg
    maxProcs = Math.max(maxProcs, p.procs)
    cpuPeak = Math.max(cpuPeak, p.cpu_peak)
  }
  const limitMB = c.limit_mb > 0 ? c.limit_mb : 0
  const limitPct = limitMB > 0 ? (peakMB / limitMB) * 100 : null
  return {
    peakMB,
    peakAt,
    avgMB: sumAvg / pts.length,
    maxProcs,
    cpuAvg: sumCpu / pts.length,
    cpuPeak,
    limitMB,
    limitPct,
    level: limitPct === null ? 'ok' : limitPct >= 100 ? 'bad' : limitPct >= 80 ? 'warn' : 'ok',
  }
}

export interface SummaryRow {
  text: string
  /** normal：平常；warn：峰值到了上限的 80% 以上；bad：碰到或超过上限。只有「与上限的关系」那一句会变色。 */
  tone: 'normal' | 'warn' | 'bad'
}

/** 摘要的几句话：内存、与上限的关系、进程与 CPU。没有数据返回空数组。 */
export function summaryRows(c: Pick<LauncherCurve, 'points' | 'limit_mb' | 'view' | 'engine'>): SummaryRow[] {
  const s = summarize(c)
  if (!s) return []
  const at = c.view === '3h' ? fmtClock(s.peakAt) : fmtDayClock(s.peakAt)
  const rows: SummaryRow[] = [{ text: `内存峰值 ${fmtMegabytes(s.peakMB)}（${at}）· 平均 ${fmtMegabytes(s.avgMB)}`, tone: 'normal' }]
  if (s.limitMB > 0 && s.limitPct !== null) rows.push({ text: `峰值是桥内存上限 ${fmtMegabytes(s.limitMB)} 的 ${Math.round(s.limitPct)}%`, tone: s.level === 'ok' ? 'normal' : s.level })
  else if (c.engine === 'sdk') rows.push({ text: '这个预设没有桥内存上限', tone: 'normal' })
  rows.push({ text: `最多 ${s.maxProcs} 个进程 · CPU 平均 ${Math.round(s.cpuAvg)}%，峰值 ${Math.round(s.cpuPeak)}%`, tone: 'normal' })
  return rows
}

export function summaryLines(c: Pick<LauncherCurve, 'points' | 'limit_mb' | 'view' | 'engine'>): string[] {
  return summaryRows(c).map(r => r.text)
}

/** 上限没画进图里（离峰值太远）、或没有上限时，图下面写的一句话；画进去了就不需要。 */
export function limitNote(c: Pick<LauncherCurve, 'points' | 'limit_mb' | 'engine'>): string {
  const peak = peakOf(c)
  if (c.limit_mb > 0) return limitInScale(c.limit_mb, peak) ? '' : `桥内存上限 ${fmtMegabytes(c.limit_mb)}，远高于这段时间的峰值（${fmtMegabytes(peak)}），没有画进图里`
  return c.engine === 'sdk' ? '这个预设没有桥内存上限（设成了 0）' : ''
}

/** 窗口里「同一次运行内」缺的分钟数的说明；没有缺就不说。 */
export function gapNote(c: Pick<LauncherCurve, 'gap_minutes'>): string {
  if (!(c.gap_minutes > 0)) return ''
  return `运行期间有 ${fmtMinutes(c.gap_minutes)}的数据没取回来（主机日志被截断或 Hub 与主机的连接断过），曲线在那里断开`
}

/**
 * 没有数据时说什么：区分「这个视图里没有」与「整个预设还没有」做不到（接口只给这个视图），所以引导去看更长的视图。
 * CLI 预设（#407，engine = cli）的原因不同：采样靠主机上的守护进程，要 Agent 升级到带这个功能的版本，运行还要有工作流编号才会被监视。
 */
export function emptyText(view: CurveViewId, engine?: string): string {
  if (view === '7d') {
    return engine === 'cli'
      ? '最近 7 天没有这个预设的资源数据：预设还没有运行过（开关是后来打开的，之前的运行不采样），或主机上的 Agent 还没升级到带资源采样的版本，或主机不是 Linux，或运行没有工作流编号（不被监视就没有曲线）。'
      : '最近 7 天没有这个预设的资源数据：预设还没有运行过，或运行它的垫片太旧（不写资源采样），或主机不是 Linux。'
  }
  return `这 ${view === '3h' ? '3 小时' : '24 小时'}里没有采到资源数据；可以切到更长的视图看看。`
}

/** 曲线弹窗标题下的一句话：谁在采、量的是什么（#407：CLI 预设量的是整棵运行进程树，由主机守护进程采）。 */
export function curveIntro(engine: 'sdk' | 'cli'): string {
  return engine === 'cli'
    ? '运行进程树（Cursor CLI 与它启动的所有子进程）的内存、进程数与 CPU：主机上的守护进程每隔几秒采样，Hub 按分钟存下来（只有 Linux 主机采样）。'
    : '桥进程组的内存、进程数与 CPU：垫片每隔几秒采样，Hub 按分钟存下来（只有 Linux 主机采样）。'
}

/** 页脚的一句说明：数据存在 Hub 上、保存几天、随预设删除。 */
export function retentionNote(c: Pick<LauncherCurve, 'retention_days'> | null | undefined): string {
  const d = c && c.retention_days > 0 ? c.retention_days : CURVE_RETENTION_DAYS
  return `数据保存在 Hub 上，只留最近 ${d} 天，更早的自动丢弃；删除预设时一并删除。竖虚线 = 新的一次运行（续跑、重启、再次运行）的开始。`
}
