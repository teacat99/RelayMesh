// 页面抖动取证（#305）的纯逻辑：把浏览器报的「版面偏移」整理成能直接读的证据。
// 属于诊断模式（lib/pageDiag.ts 的 jank 开关）的一部分：抖动定位并修复之后随诊断设施一并拿掉。
//
// 用户的话是「打开会话页面，信息还是会抖」。抖动 = 页面上已经画出来的内容，因为别处的尺寸变了（晚到的数据、骨架换成内容、
// 字体 / 图片加载、工具条换行……）被推着挪了位置。浏览器把每一次这样的挪动记成一条 layout-shift：一个分数（挪了多远 × 影响多大一块）
// 加上「是哪几个元素挪了、挪之前和之后在哪」。光有分数不够——要知道是哪个元素、挪了多少像素、同一时刻页面上新增 / 摘掉了什么、
// 离页面打开（或离上一次路由切换）过了多久，才能对着代码找到「谁在晚到」。这里只做整理；采集（浏览器监听器）在 lib/jankRecorder.ts，
// 这个文件不碰 DOM，便于单元测试。只记数字、标签名、类名与 data-testid，不记任何文字内容。

export const JANK_VERSION = 1

/** 内存里留多少条偏移明细（满了就挤掉分数最小的；开头 JANK_REPORT_FIRST 条受保护）。 */
export const JANK_DETAIL_KEEP = 400
/** 上报时：最开头这几条（页面刚打开的阶段）无论大小都按时间顺序留下。 */
export const JANK_REPORT_FIRST = 15
/** 上报的偏移明细条数上限（开头几条 + 其余里分数最大的）。 */
export const JANK_REPORT_MAX = 60
/** 上报的「贡献榜」最多几项。 */
export const JANK_CULPRIT_MAX = 12
/** 内存里最多统计多少个不同的元素描述（超过就挤掉得分最低的）。 */
export const JANK_CULPRIT_TRACK = 200
/** 一次偏移最多记几个挪位的元素（浏览器本身最多给 5 个）。 */
export const JANK_SRC_MAX = 3
/** 一次偏移最多附几条「同时页面上新增 / 摘掉了什么」。 */
export const JANK_MUT_MAX = 4
/** 偏移发生前多久之内的 DOM 增删算「同时」（ms）。 */
export const JANK_MUT_WINDOW_MS = 300
/** DOM 增删记录环形缓冲的容量。 */
export const JANK_MUT_RING = 160
export const JANK_ROUTE_MAX = 12
/** 低于它的偏移肉眼看不出：只计数，不留明细。 */
export const JANK_NOISE = 0.0005
/** 「明显」的一次偏移：单次分数不小于它。 */
export const JANK_BIG = 0.01
/** 浏览器的 CLS 口径：相邻偏移不超过 1 s、整个窗口不超过 5 s 的算一个「会话窗口」，取最大那个窗口的分数之和。 */
export const JANK_WINDOW_GAP_MS = 1000
export const JANK_WINDOW_MAX_MS = 5000
/** 元素描述 / 增删描述的长度上限（上报体积）。 */
export const JANK_DESC_MAX = 80
export const JANK_MUT_DESC_MAX = 48

/** [x, y, 宽, 高]：视口坐标，单位 px。 */
export type Rect = readonly [number, number, number, number]

export interface ShiftSourceIn {
  /** 元素描述（data-testid 或 标签.类名；元素已被摘掉时由采集端写成「(已移除)」）。 */
  d: string
  prev: Rect
  cur: Rect
}

/** 会话滚动容器此刻的状态：scrollTop / scrollHeight / clientHeight。 */
export interface ScrollState {
  st: number
  sh: number
  ch: number
}

export interface ShiftIn {
  /** 偏移发生的时刻（performance.now 口径，ms）。 */
  t: number
  /** 浏览器给的分数。 */
  v: number
  /** 偏移前不久有用户输入（点击 / 按键）：浏览器不把这种算进 CLS，这里也不算进总分。 */
  input: boolean
  src: readonly ShiftSourceIn[]
  sc?: ScrollState | null
}

/** 上报里的一个挪位元素：y / h = 挪之后的位置与高度，d* = 挪动量（为 0 的不写，省体积）。 */
export interface JankSrc {
  d: string
  y: number
  h: number
  dy?: number
  dx?: number
  dh?: number
  dw?: number
}

export interface JankShift {
  /** 发生时刻（页面开始加载起的 ms）。 */
  t: number
  /** 分数（4 位小数）。 */
  v: number
  /** 偏移前不久有用户输入：不算进总分。 */
  in?: 1
  /** 当时所在的路径（pathname，不含查询串）。 */
  p?: string
  /** 距这个路径被切到的时刻过了多久（ms）；页面一打开就在这个路径上时是距页面开始加载。 */
  rs?: number
  src: JankSrc[]
  /** 同时（之前 300 ms 内）页面上新增（+）/ 摘掉（-）的元素。 */
  mut?: string[]
  sc?: ScrollState
}

export interface JankCulprit {
  d: string
  /** 参与偏移的次数。 */
  n: number
  /** 分摊到它身上的分数之和（4 位小数）。 */
  s: number
  /** 单次挪动的最大垂直距离（px，取绝对值）。 */
  my: number
  /** 第一次 / 最近一次参与的时刻（ms）。 */
  t1: number
  t2: number
}

export interface JankRoute {
  t: number
  p: string
}

/** 实时数字（徽标上显示）。 */
export interface JankStats {
  /** 所有（没有用户输入的）偏移的分数之和。 */
  total: number
  /** 浏览器的 CLS 口径：最大的会话窗口的分数之和。 */
  cls: number
  /** 偏移次数（没有用户输入的、分数大于 0 的）。 */
  count: number
  /** 其中单次分数 ≥ JANK_BIG 的次数。 */
  big: number
  /** 最大的一次。 */
  worst: number
  /** 因为偏移前不久有用户输入而没算进去的次数。 */
  inputN: number
  /** 这些没算进去的偏移的分数之和（点开会话后头 500 ms 内的偏移都在这里：它们不进抖动分，但用户看到的正是它们）。 */
  inputSum: number
}

export interface JankEnvIn {
  /** 这个浏览器能不能记版面偏移（没有 Layout Instability API 就是 false：报告里的数字全是 0 不代表稳）。 */
  ok: boolean
  w: number
  h: number
  dpr: number
  /** 字体全部就绪的时刻（ms）；没有 = 还没就绪 / 不支持。 */
  fonts?: number
}

export interface JankReport extends JankStats {
  v: typeof JANK_VERSION
  /** 生成这份报告的时刻（页面开始加载起的 ms）。 */
  at: number
  ok: boolean
  /** 最大会话窗口的起点（ms）。 */
  clsAt: number
  shifts: JankShift[]
  /** 没有放进 shifts 的偏移个数（太小、太多或不算输入的那些）。 */
  dropped: number
  culprits: JankCulprit[]
  routes: JankRoute[]
  vp: { w: number; h: number; dpr: number }
  fonts?: number
}

const r0 = (x: number): number => Math.round(x)
const r4 = (x: number): number => Math.round(x * 10000) / 10000
const clip = (s: unknown, n: number): string => String(s ?? '').slice(0, n)
const fin = (x: unknown): number => (typeof x === 'number' && Number.isFinite(x) ? x : 0)

/** 两个矩形的并集外框，限制在视口内的面积（没给视口就不限制）。 */
export function unionArea(prev: Rect, cur: Rect, vp?: { w: number; h: number }): number {
  const x1 = Math.min(prev[0], cur[0])
  const y1 = Math.min(prev[1], cur[1])
  const x2 = Math.max(prev[0] + prev[2], cur[0] + cur[2])
  const y2 = Math.max(prev[1] + prev[3], cur[1] + cur[3])
  const cx1 = Math.max(0, x1)
  const cy1 = Math.max(0, y1)
  const cx2 = vp ? Math.min(vp.w, x2) : x2
  const cy2 = vp ? Math.min(vp.h, y2) : y2
  return Math.max(0, cx2 - cx1) * Math.max(0, cy2 - cy1)
}

/**
 * 把一次偏移的分数分摊给挪位的元素：按「挪之前与挪之后覆盖的视口面积」比例；面积都是 0（或没有视口）就平分。
 * 浏览器只给总分，分摊只是为了排「谁挪得最多」，不是浏览器的口径。返回值之和等于 v。
 */
export function sharesOf(srcs: readonly ShiftSourceIn[], v: number, vp?: { w: number; h: number }): number[] {
  if (srcs.length === 0) return []
  const w = srcs.map(s => unionArea(s.prev, s.cur, vp))
  const sum = w.reduce((a, b) => a + b, 0)
  if (sum <= 0) return srcs.map(() => v / srcs.length)
  return w.map(x => (v * x) / sum)
}

export function sourceOut(s: ShiftSourceIn): JankSrc {
  const [px, py, pw, ph] = s.prev
  const [cx, cy, cw, ch] = s.cur
  const out: JankSrc = { d: clip(s.d, JANK_DESC_MAX), y: r0(fin(cy)), h: r0(fin(ch)) }
  const dy = r0(fin(cy) - fin(py))
  const dx = r0(fin(cx) - fin(px))
  const dh = r0(fin(ch) - fin(ph))
  const dw = r0(fin(cw) - fin(pw))
  if (dy) out.dy = dy
  if (dx) out.dx = dx
  if (dh) out.dh = dh
  if (dw) out.dw = dw
  return out
}

/** 明细满了就挤掉分数最小的（开头 protect 条不动）。 */
function keepDetail(list: JankShift[], item: JankShift, max: number, protect: number): void {
  list.push(item)
  if (list.length <= max) return
  let mi = -1
  for (let i = Math.min(protect, list.length - 1); i < list.length; i++) {
    if (mi < 0 || list[i].v < list[mi].v) mi = i
  }
  if (mi >= 0) list.splice(mi, 1)
}

/** 上报用的明细：不超过上限就全给；超过就「开头 first 条 + 其余里分数最大的」，按时间排好。 */
export function selectShifts(list: readonly JankShift[], first: number = JANK_REPORT_FIRST, max: number = JANK_REPORT_MAX): JankShift[] {
  if (list.length <= max) return [...list].sort((a, b) => a.t - b.t)
  const head = list.slice(0, first)
  const rest = list
    .slice(first)
    .map((s, i) => ({ s, i }))
    .sort((a, b) => b.s.v - a.s.v || a.i - b.i)
    .slice(0, max - first)
    .map(x => x.s)
  return [...head, ...rest].sort((a, b) => a.t - b.t)
}

export type JankRating = 'good' | 'mid' | 'bad'

/** web.dev 对 CLS 的三档：< 0.1 好、< 0.25 需要改进、其余差。 */
export function jankRating(cls: number): JankRating {
  if (cls < 0.1) return 'good'
  if (cls < 0.25) return 'mid'
  return 'bad'
}

/** 「较小」而不是「稳」：分数低于 0.1 只是浏览器认为可以接受，用户照样能看见挪位（一行 30 px 的偏移分数也只有零点零几）。 */
export function jankRatingText(r: JankRating): string {
  return r === 'good' ? '较小' : r === 'mid' ? '有点抖' : '很抖'
}

export function fmtScore(v: number): string {
  const x = fin(v)
  return x >= 0.1 ? x.toFixed(2) : x.toFixed(3)
}

/** 徽标上的一小段：「抖 0.031 · 12 次」。 */
export function jankBadgeText(s: JankStats): string {
  return `抖 ${fmtScore(s.cls)} · ${s.count} 次`
}

/** 一句话说清当前的抖动程度（徽标面板、上报列表共用）。 */
export function jankLine(s: JankStats): string {
  const inputPart = s.inputN > 0 ? `${s.inputN} 次（合计 ${fmtScore(s.inputSum)}）紧跟在点击 / 按键之后` : ''
  if (s.count === 0) return inputPart ? `还没有自己发生的版面偏移（有 ${inputPart}，浏览器不把它们算进抖动分）` : '还没有记到版面偏移'
  const main = `抖动分 ${fmtScore(s.cls)}（${jankRatingText(jankRating(s.cls))}），共 ${s.count} 次偏移、明显的 ${s.big} 次，最大一次 ${fmtScore(s.worst)}`
  return inputPart ? `${main}；另有 ${inputPart}，没有算进去` : main
}

export function culpritLine(c: JankCulprit): string {
  return `${c.d} ×${c.n}，得分 ${fmtScore(c.s)}，单次最多挪 ${c.my}px`
}

/** 报告的一句话摘要（设置 → 诊断的上报列表用）。 */
export function jankHeadline(r: Pick<JankReport, 'ok' | 'culprits'> & JankStats): string {
  if (!r.ok) return '这个浏览器不提供版面偏移记录，记不了抖动（数字全是 0 不代表稳）'
  const top = r.culprits[0]
  return top && r.count > 0 ? `${jankLine(r)}；挪得最多的是 ${top.d}` : jankLine(r)
}

export interface JankCollectorOptions {
  /** 视口大小（分摊分数时用来限制面积）；不给就不限制。 */
  vp?: () => { w: number; h: number }
}

export interface JankCollector {
  /** 记一次版面偏移。 */
  shift(e: ShiftIn): void
  /** 记一批页面上的 DOM 增删（"+描述" / "-描述"），t = 发生时刻（ms）。 */
  mutated(t: number, list: readonly string[]): void
  /** 记一次路由切换。 */
  route(t: number, path: string): void
  /** 实时数字。 */
  stats(): JankStats
  /** 贡献榜前几项（得分从高到低）。 */
  top(n?: number): JankCulprit[]
  /** 生成上报用的报告。 */
  report(env: JankEnvIn, now: number): JankReport
  /** 清零重记。 */
  reset(): void
}

interface CulpritAcc {
  d: string
  n: number
  s: number
  my: number
  t1: number
  t2: number
}

export function createJankCollector(opts: JankCollectorOptions = {}): JankCollector {
  let total = 0
  let count = 0
  let big = 0
  let worst = 0
  let inputN = 0
  let inputSum = 0
  // 会话窗口（CLS 口径）
  let winStart = 0
  let winLast = 0
  let winSum = 0
  let bestSum = 0
  let bestAt = 0
  let details: JankShift[] = []
  let muts: { t: number; s: string }[] = []
  let routes: JankRoute[] = []
  let culprits = new Map<string, CulpritAcc>()

  function addCulprit(d: string, share: number, dy: number, t: number): void {
    const key = clip(d, JANK_DESC_MAX)
    let c = culprits.get(key)
    if (!c) {
      c = { d: key, n: 0, s: 0, my: 0, t1: r0(t), t2: r0(t) }
      culprits.set(key, c)
      if (culprits.size > JANK_CULPRIT_TRACK) {
        let lowest: CulpritAcc | null = null
        for (const x of culprits.values()) if (x !== c && (!lowest || x.s < lowest.s)) lowest = x
        if (lowest) culprits.delete(lowest.d)
      }
    }
    c.n++
    c.s += share
    c.my = Math.max(c.my, Math.abs(dy))
    c.t2 = r0(t)
  }

  function nearbyMutations(t: number): string[] {
    const seen: string[] = []
    for (let i = muts.length - 1; i >= 0 && seen.length < JANK_MUT_MAX; i--) {
      const m = muts[i]
      if (m.t > t + 20) continue
      if (m.t < t - JANK_MUT_WINDOW_MS) break
      if (!seen.includes(m.s)) seen.push(m.s)
    }
    return seen.reverse()
  }

  const api: JankCollector = {
    shift(e) {
      const v = fin(e.v)
      if (v <= 0) return
      const t = fin(e.t)
      if (e.input) {
        inputN++
        inputSum += v
      } else {
        total += v
        count++
        if (v >= JANK_BIG) big++
        worst = Math.max(worst, v)
        if (winSum === 0 || t - winLast > JANK_WINDOW_GAP_MS || t - winStart > JANK_WINDOW_MAX_MS) {
          winStart = t
          winSum = 0
        }
        winSum += v
        winLast = t
        if (winSum > bestSum) {
          bestSum = winSum
          bestAt = winStart
        }
      }
      const srcs = e.src.slice(0, JANK_SRC_MAX)
      if (!e.input) {
        const vp = opts.vp?.()
        const shares = sharesOf(srcs, v, vp)
        srcs.forEach((s, i) => addCulprit(s.d, shares[i] ?? 0, fin(s.cur[1]) - fin(s.prev[1]), t))
      }
      if (v < JANK_NOISE) return
      const last = routes[routes.length - 1]
      const item: JankShift = { t: r0(t), v: r4(v), src: srcs.map(sourceOut) }
      if (e.input) item.in = 1
      if (last) {
        item.p = last.p
        item.rs = Math.max(0, r0(t - last.t))
      }
      const near = nearbyMutations(t)
      if (near.length > 0) item.mut = near
      if (e.sc) item.sc = { st: r0(fin(e.sc.st)), sh: r0(fin(e.sc.sh)), ch: r0(fin(e.sc.ch)) }
      keepDetail(details, item, JANK_DETAIL_KEEP, JANK_REPORT_FIRST)
    },
    mutated(t, list) {
      for (const s of list) {
        const text = clip(s, JANK_MUT_DESC_MAX)
        if (text) muts.push({ t: fin(t), s: text })
      }
      if (muts.length > JANK_MUT_RING) muts = muts.slice(muts.length - JANK_MUT_RING)
    },
    route(t, path) {
      routes.push({ t: r0(fin(t)), p: clip(path, 80) })
      if (routes.length > JANK_ROUTE_MAX) routes = routes.slice(routes.length - JANK_ROUTE_MAX)
    },
    stats() {
      return { total: r4(total), cls: r4(bestSum), count, big, worst: r4(worst), inputN, inputSum: r4(inputSum) }
    },
    top(n = JANK_CULPRIT_MAX) {
      return [...culprits.values()]
        .sort((a, b) => b.s - a.s || b.n - a.n || a.d.localeCompare(b.d))
        .slice(0, n)
        .map(c => ({ ...c, s: r4(c.s) }))
    },
    report(env, now) {
      const st = api.stats()
      const shifts = selectShifts(details)
      const out: JankReport = {
        v: JANK_VERSION,
        at: r0(fin(now)),
        ok: env.ok,
        ...st,
        clsAt: r0(bestAt),
        shifts,
        dropped: Math.max(0, count + inputN - shifts.length),
        culprits: api.top(JANK_CULPRIT_MAX),
        routes: [...routes],
        vp: { w: r0(fin(env.w)), h: r0(fin(env.h)), dpr: Math.round(fin(env.dpr) * 100) / 100 },
      }
      if (typeof env.fonts === 'number' && Number.isFinite(env.fonts)) out.fonts = r0(env.fonts)
      return out
    },
    reset() {
      total = 0
      count = 0
      big = 0
      worst = 0
      inputN = 0
      inputSum = 0
      winStart = 0
      winLast = 0
      winSum = 0
      bestSum = 0
      bestAt = 0
      details = []
      muts = []
      // 「现在在哪个路由」留着：清零重记之后的偏移还要知道自己在哪一页、离路由切换多久（e2e 抓到的：清零后 routes 全空，偏移明细就没了页面信息）
      routes = routes.slice(-1)
      culprits = new Map()
    },
  }
  return api
}

/** describeNode 需要的元素字段（测试里换成假的；浏览器里就是 Element）。 */
export interface NodeLike {
  tagName?: string
  className?: unknown
  parentElement?: NodeLike | null
  getAttribute?(name: string): string | null
}

/** 自己没有 data-testid 时，向上最多找几层祖先。 */
export const JANK_TESTID_UP = 5

function testIdOf(el: NodeLike): string {
  try {
    return clip(el.getAttribute?.('data-testid') ?? '', 40)
  } catch {
    return ''
  }
}

/**
 * 元素的描述：标签名 + 至多三个类名；自己有 data-testid 就写成 `@名字`，否则写最近（向上 JANK_TESTID_UP 层内）的带 data-testid 的祖先 `^名字`——
 * 看到 `div.flex.gap-2 ^feedback-dock` 就知道它在输入区里面。只记标签、类名与 data-testid，不记文字内容、id 与其它属性。
 */
export function describeNode(el: NodeLike | null | undefined): string {
  if (!el) return ''
  const tag = String(el.tagName ?? '').toLowerCase()
  // SVG 元素的 className 是个对象，不是字符串：当作没有类名
  const cn = typeof el.className === 'string' ? el.className : ''
  const classes = cn
    .split(/\s+/)
    .filter(Boolean)
    .slice(0, 3)
    .map(c => clip(c, 28))
  let mark = ''
  const own = testIdOf(el)
  if (own) {
    mark = `@${own}`
  } else {
    let p = el.parentElement ?? null
    for (let i = 0; p && i < JANK_TESTID_UP; i++, p = p.parentElement ?? null) {
      const id = testIdOf(p)
      if (id) {
        mark = `^${id}`
        break
      }
    }
  }
  return clip([[tag, ...classes].join('.'), mark].filter(Boolean).join(' '), JANK_DESC_MAX)
}

const isObj = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v)

/** 从上报内容里取出抖动记录；格式不对返回 null（设置页的上报列表用它写摘要）。缺的数字当 0，不信任内容里的类型。 */
export function parseJankReport(v: unknown): JankReport | null {
  if (!isObj(v) || v.v !== JANK_VERSION) return null
  const n = (x: unknown): number => fin(x)
  const vp = isObj(v.vp) ? v.vp : {}
  const out: JankReport = {
    v: JANK_VERSION,
    at: n(v.at),
    ok: v.ok !== false,
    total: n(v.total),
    cls: n(v.cls),
    count: n(v.count),
    big: n(v.big),
    worst: n(v.worst),
    inputN: n(v.inputN),
    inputSum: n(v.inputSum),
    clsAt: n(v.clsAt),
    shifts: Array.isArray(v.shifts) ? (v.shifts.filter(isObj) as unknown as JankShift[]) : [],
    dropped: n(v.dropped),
    culprits: Array.isArray(v.culprits)
      ? v.culprits.filter(isObj).map(c => ({ d: clip(c.d, JANK_DESC_MAX), n: n(c.n), s: n(c.s), my: n(c.my), t1: n(c.t1), t2: n(c.t2) }))
      : [],
    routes: Array.isArray(v.routes) ? v.routes.filter(isObj).map(r => ({ t: n(r.t), p: clip(r.p, 80) })) : [],
    vp: { w: n(vp.w), h: n(vp.h), dpr: n(vp.dpr) || 1 },
  }
  if (typeof v.fonts === 'number' && Number.isFinite(v.fonts)) out.fonts = v.fonts
  return out
}
