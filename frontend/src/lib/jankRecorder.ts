// 页面抖动取证（#305）的采集端：把浏览器的版面偏移记录（Layout Instability API 的 layout-shift）与页面上的 DOM 增删喂给 lib/jank.ts 的收集器。
// 只在诊断开关 jank 打开时才挂监听器（installJankRecorder）；监听器是 PerformanceObserver / MutationObserver，只读，不改变页面的任何行为。
// 抖动定位并修复之后随诊断设施一并拿掉：本文件、lib/jank.ts、pageDiag 的 jank 开关与 setExtra、DiagBadge 里的抖动段、设置 → 诊断里的「抖动排查」预设。
//
// 这里的浏览器接口都收在 JankHost 里（测试里换成假的）：采集器本身不碰 window / document。

import { diag, type DiagRuntime } from './pageDiag'
import {
  JANK_MUT_DESC_MAX,
  createJankCollector,
  describeNode,
  type JankCulprit,
  type JankEnvIn,
  type JankReport,
  type JankStats,
  type NodeLike,
  type Rect,
  type ScrollState,
  type ShiftIn,
} from './jank'

/** 浏览器 DOMRectReadOnly 里用得到的字段。 */
export interface RectLike {
  x: number
  y: number
  width: number
  height: number
}

/** LayoutShiftAttribution：挪位的元素与它挪之前、挪之后的位置（元素已被摘掉时 node 是 null）。 */
export interface ShiftSourceLike {
  node?: NodeLike | null
  previousRect: RectLike
  currentRect: RectLike
}

/** LayoutShift（performance entry 的 layout-shift）。 */
export interface LayoutShiftLike {
  startTime: number
  value: number
  hadRecentInput: boolean
  sources?: readonly ShiftSourceLike[]
}

export interface DomNodeLike extends NodeLike {
  nodeType?: number
}

/** MutationRecord 里用得到的字段。 */
export interface MutationLike {
  type: string
  target?: NodeLike | null
  addedNodes: ArrayLike<DomNodeLike>
  removedNodes: ArrayLike<DomNodeLike>
}

const rect = (r: RectLike): Rect => [r.x, r.y, r.width, r.height]

/** 浏览器的一条 layout-shift → 收集器认的输入。 */
export function entryToShift(e: LayoutShiftLike, scroll: ScrollState | null): ShiftIn {
  return {
    t: e.startTime,
    v: e.value,
    input: e.hadRecentInput === true,
    src: (e.sources ?? []).map(s => ({
      d: s.node ? describeNode(s.node) || '(未知元素)' : '(已移除)',
      prev: rect(s.previousRect),
      cur: rect(s.currentRect),
    })),
    sc: scroll,
  }
}

/** 一次回调最多记几条增删描述（一次补齐常常一下子加上百个节点，没必要逐个记）。 */
export const JANK_MUT_PER_BATCH = 8
/** 一条记录里新增 / 摘掉的元素超过这么多就合成一条「+N× 在哪里」。 */
export const JANK_MUT_COLLAPSE = 3

/**
 * 一批 DOM 变动 → 「+描述 / -描述」（只看元素节点的增删；文字节点、属性变化不记）。一条记录里增删得多就合成「+120× 容器描述」，
 * 说清「往哪里加了一批」比逐个写下来有用。
 */
export function describeMutations(records: readonly MutationLike[], max: number = JANK_MUT_PER_BATCH): string[] {
  const out: string[] = []
  const push = (s: string): void => {
    if (s && out.length < max) out.push(s.slice(0, JANK_MUT_DESC_MAX))
  }
  for (const r of records) {
    if (r.type !== 'childList') continue
    const sides: Array<[string, ArrayLike<DomNodeLike>]> = [
      ['+', r.addedNodes],
      ['-', r.removedNodes],
    ]
    for (const [sign, list] of sides) {
      const els: DomNodeLike[] = []
      for (let i = 0; i < list.length; i++) if (list[i]?.nodeType === 1) els.push(list[i])
      if (els.length === 0) continue
      if (els.length > JANK_MUT_COLLAPSE) push(`${sign}${els.length}× ${describeNode(r.target) || '(容器)'}`)
      else for (const el of els) push(`${sign}${describeNode(el)}`)
    }
    if (out.length >= max) break
  }
  return out
}

/** 采集器要的浏览器接口。 */
export interface JankHost {
  now(): number
  /** 这个浏览器记不记版面偏移（没有 layout-shift 条目类型就是 false）。 */
  supported(): boolean
  /** 开始监听版面偏移（包括页面打开以来已经发生的）；返回停止函数，挂不上返回 null。 */
  observeShifts(cb: (entries: readonly LayoutShiftLike[]) => void): (() => void) | null
  /** 开始监听页面上的 DOM 增删；返回停止函数，挂不上返回 null。 */
  observeDom(cb: (records: readonly MutationLike[]) => void): (() => void) | null
  /** 会话页滚动容器此刻的状态；不在会话页返回 null。 */
  scroll(): ScrollState | null
  env(): Omit<JankEnvIn, 'ok'>
  timeout(cb: () => void, ms: number): unknown
  clear(id: unknown): void
}

/** 实时数字最多这么久通知一次界面（徽标上的小数字不必逐次刷新）。 */
export const JANK_NOTIFY_MS = 1000

export interface JankRecorder {
  /** 开始采集；已经在采集返回 true；浏览器不支持 / 挂不上返回 false。 */
  start(): boolean
  stop(): void
  readonly running: boolean
  /** 这个浏览器能不能记版面偏移。 */
  readonly supported: boolean
  /** 记一次路由切换（以后的偏移会写明「离这次切换过了多久」）。 */
  route(path: string): void
  stats(): JankStats
  top(n?: number): JankCulprit[]
  /** 生成上报用的报告（不在采集中也能生成：数字是 0，ok = false）。 */
  report(): JankReport
  /** 清零重记（不停止采集）。 */
  reset(): void
  /** 订阅「数字变了」（节流到 JANK_NOTIFY_MS 一次）；返回取消订阅函数。 */
  onChange(cb: () => void): () => void
}

export function createJankRecorder(host: JankHost): JankRecorder {
  const collector = createJankCollector({
    vp: () => {
      const e = host.env()
      return { w: e.w, h: e.h }
    },
  })
  const subs = new Set<() => void>()
  let stops: Array<() => void> = []
  let running = false
  let timer: unknown = null

  function notify(): void {
    if (timer !== null || subs.size === 0) return
    timer = host.timeout(() => {
      timer = null
      for (const cb of [...subs]) {
        try {
          cb()
        } catch {
          // 一个订阅者出错不影响其余
        }
      }
    }, JANK_NOTIFY_MS)
  }

  const rec: JankRecorder = {
    start() {
      if (running) return true
      if (!host.supported()) return false
      const offShift = host.observeShifts(entries => {
        // 滚动状态一批只量一次：这批偏移是同一帧附近发生的
        const sc = host.scroll()
        for (const e of entries) collector.shift(entryToShift(e, sc))
        notify()
      })
      if (!offShift) return false
      stops.push(offShift)
      const offDom = host.observeDom(records => {
        const list = describeMutations(records)
        if (list.length > 0) collector.mutated(host.now(), list)
      })
      if (offDom) stops.push(offDom)
      running = true
      return true
    },
    stop() {
      for (const fn of stops) {
        try {
          fn()
        } catch {
          // 摘不掉的个别监听器不影响其余
        }
      }
      stops = []
      running = false
      if (timer !== null) {
        host.clear(timer)
        timer = null
      }
    },
    get running() {
      return running
    },
    get supported() {
      return host.supported()
    },
    route(path) {
      collector.route(host.now(), path)
    },
    stats: () => collector.stats(),
    top: n => collector.top(n),
    report: () => collector.report({ ...host.env(), ok: host.supported() && running }, host.now()),
    reset() {
      collector.reset()
      notify()
    },
    onChange(cb) {
      subs.add(cb)
      return () => {
        subs.delete(cb)
      }
    },
  }
  return rec
}

/** 会话页滚动容器：时间线列（pv-column）的父元素（与 diagRecorder 里的同一个定位办法）。 */
const COLUMN_SELECTOR = '[data-testid="pv-column"]'

export function browserJankHost(): JankHost {
  let fonts: number | undefined
  const supported = (): boolean => {
    try {
      return typeof PerformanceObserver !== 'undefined' && PerformanceObserver.supportedEntryTypes?.includes('layout-shift') === true
    } catch {
      return false
    }
  }
  return {
    now: () => performance.now(),
    supported,
    observeShifts: cb => {
      try {
        // 字体全部就绪的时刻：字体换上之后文字换行会变，也是常见的抖动来源（只在开始采集时才去问）
        if (fonts === undefined) {
          void document.fonts?.ready.then(() => {
            fonts = performance.now()
          })
        }
        const po = new PerformanceObserver(list => cb(list.getEntries() as unknown as LayoutShiftLike[]))
        // buffered：把页面开始加载以来已经发生的偏移也补上（采集是在应用挂载之后才开始的）
        po.observe({ type: 'layout-shift', buffered: true } as PerformanceObserverInit)
        return () => po.disconnect()
      } catch {
        return null
      }
    },
    observeDom: cb => {
      try {
        const mo = new MutationObserver(records => cb(records as unknown as MutationLike[]))
        mo.observe(document.body, { childList: true, subtree: true })
        return () => mo.disconnect()
      } catch {
        return null
      }
    },
    scroll: () => {
      try {
        const el = document.querySelector<HTMLElement>(COLUMN_SELECTOR)?.parentElement
        return el ? { st: el.scrollTop, sh: el.scrollHeight, ch: el.clientHeight } : null
      } catch {
        return null
      }
    },
    env: () => ({ w: window.innerWidth, h: window.innerHeight, dpr: window.devicePixelRatio || 1, fonts }),
    timeout: (cb, ms) => window.setTimeout(cb, ms),
    clear: id => window.clearTimeout(id as number),
  }
}

/** 整个页面共用的采集器（没调 start 之前不挂任何监听器）。 */
export const jankRecorder: JankRecorder = createJankRecorder(browserJankHost())

/**
 * 诊断开关 jank 打开时开始采集，并把抖动记录登记为手动上报的附件（报告的 jank 字段）；没开就什么都不做。可重复调用。
 * 返回是否开始了采集（false = 没开开关，或浏览器不支持：不支持时报告里 ok = false，数字全是 0 不代表页面稳）。
 */
export function installJankRecorder(rt: DiagRuntime = diag, rec: JankRecorder = jankRecorder): boolean {
  if (!rt.flags.includes('jank')) return false
  rt.setExtra('jank', () => rec.report())
  return rec.start()
}
