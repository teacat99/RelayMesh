import { diag, flagOn, type DiagRuntime } from './pageDiag'
import { KEYBOARD_MIN_PX, inModal, isImeTarget, type ImeTargetLike } from './imeGuard'
import { readInteractiveWidget } from './viewportMode'

// 「视口节奏」观测探针（#296 / P0-4）。诊断模式（#290）的一部分：随诊断设施一并拿掉（见 lib/pageDiag.ts 的清单）。
//
// 要回答的问题只有真机知道（无头浏览器没有虚拟键盘，量不到）：
//   1. 手机输入法弹起 / 收起时，视口是「一步到位」还是「逐帧缩」？——一个 burst 里有几次 resize、最大一步多少 px、持续多久；
//   2. 缩的是布局视口（window.innerHeight 变：resizes-content，页面被挤压重排）还是只缩可视视口（只有 visualViewport 变：resizes-visual）？
//      ?rm_diag=vv 想要的就是后一种，这里能看出它有没有生效；
//   3. 这段时间每一帧的节奏：帧数、最长帧间隔、超过 50 ms 的帧数；
//   4. 焦点落在哪一类元素上（输入栏里 / 别处的文本框 / 对话框里的文本框 / 别的），键盘稳定下来之后输入栏在哪（被顶上来、被盖住、让位收成 0）。
// 记成面包屑（lib/pageDiag.ts 的环形缓冲），随「上报当前记录」或崩溃报告一起上送。只记数字与类别：不记文字内容、id、选择器、选区。
// 开关：ime / vv / trace 任一打开才装；全关时一个监听器都不挂（生产默认）。
//
// 这里的纯逻辑（分类、burst 聚合）可单测；挂监听器的浏览器胶水在文件末尾的 installViewportRhythm，由 e2e/diag-mode.mjs 在真浏览器里验。

/** 一次 burst 的结束判据：这么久没有新的视口事件。输入法动画的相邻两帧事件间隔远小于它。 */
export const BURST_IDLE_MS = 150
/** 帧间隔超过这个值记为「慢帧」。 */
export const SLOW_FRAME_MS = 50
/** 焦点变化后等这么久再量一次「键盘稳定后」的状态（比 imeGuard 的宽限期 KEYBOARD_GRACE_MS 略长）。 */
export const SETTLE_MS = 900

/** 一个时刻的视口读数。vh / vt 在没有 visualViewport 的浏览器里是 -1。 */
export interface VpSample {
  /** window.innerHeight（布局视口高度）。 */
  ih: number
  /** window.innerWidth。 */
  iw: number
  /** visualViewport.height（可视视口高度，取整）。 */
  vh: number
  /** visualViewport.offsetTop（可视视口相对布局视口顶部的位移，取整）：浏览器把页面「抬升」就体现在这里。 */
  vt: number
}

/** w = window 的 resize；v = visualViewport 的 resize；s = visualViewport 的 scroll（可视视口被平移）。 */
export type VpSource = 'w' | 'v' | 's'

export type ShrinkKind = 'layout-shrink' | 'layout-grow' | 'visual-shrink' | 'visual-grow' | 'none'

/**
 * 这一串事件（从第一次读数到最后一次）整体上是怎么变的：
 * 布局视口变了 ≥ 键盘量级 → layout（resizes-content 的行为）；布局视口没变、可视视口变了 → visual（resizes-visual 的行为）；都没到 → none。
 * 键盘量级沿用输入栏让位守卫的阈值（KEYBOARD_MIN_PX）：浏览器地址栏收放只有几十 px，不当成键盘。
 */
export function classifyChange(first: VpSample, last: VpSample, minPx: number = KEYBOARD_MIN_PX): ShrinkKind {
  const dIh = last.ih - first.ih
  if (Math.abs(dIh) >= minPx) return dIh < 0 ? 'layout-shrink' : 'layout-grow'
  if (first.vh >= 0 && last.vh >= 0) {
    const dVh = last.vh - first.vh
    if (Math.abs(dVh) >= minPx) return dVh < 0 ? 'visual-shrink' : 'visual-grow'
  }
  return 'none'
}

/** 相邻两次读数之间的最大单步变化（布局视口与可视视口里大的那个）。 */
export function stepOf(a: VpSample, b: VpSample): number {
  const layout = Math.abs(a.ih - b.ih)
  const visual = a.vh >= 0 && b.vh >= 0 ? Math.abs(a.vh - b.vh) : 0
  return Math.max(layout, visual)
}

export interface BurstSummary {
  /** resize 事件总数（window + visualViewport）：1～2 = 一步到位；≥ 5 = 逐帧。 */
  nr: number
  /** 其中 window.resize 的次数（只缩可视视口的浏览器里是 0 或很少）。 */
  nw: number
  /** visualViewport.scroll 的次数（浏览器平移可视视口）。 */
  ns: number
  /** 第一个到最后一个事件相隔的毫秒数。 */
  ms: number
  /** 相邻两次 resize 读数之间最大的单步变化（px）。 */
  step: number
  /** 布局视口的净变化（px，负 = 缩小）。 */
  dih: number
  /** 可视视口的净变化（px，-1 读数不参与，记 0）。 */
  dvh: number
  kind: ShrinkKind
  /** 结束时的读数。 */
  end: VpSample
  /** burst 期间 rAF 的回调次数。 */
  fr: number
  /** 最长的帧间隔（ms）。 */
  gmax: number
  /** 帧间隔超过 SLOW_FRAME_MS 的次数。 */
  slow: number
}

interface BurstState {
  t0: number
  lastEventAt: number
  first: VpSample
  prev: VpSample
  nr: number
  nw: number
  ns: number
  step: number
  fr: number
  gmax: number
  slow: number
  lastFrame: number | null
}

export interface BurstTracker {
  /** 有一个 burst 正在进行。 */
  readonly active: boolean
  /** 记一个视口事件（时间用调用方的单调时钟，毫秒）。 */
  event(src: VpSource, sample: VpSample, now: number): void
  /** 记一次 rAF 回调；没有进行中的 burst 时忽略。 */
  frame(now: number): void
  /** 距上一个事件已经安静了 idleMs：收尾并返回摘要（并开始等下一个 burst）；还没安静就返回 null。 */
  flushIfIdle(now: number): BurstSummary | null
}

/**
 * 把一串密集的视口事件聚合成一条摘要，避免一次键盘动画的几十个事件挤爆面包屑的环形缓冲。
 *
 * initial = 安装探针时的视口读数。浏览器的 resize 事件是在视口变完之后才触发的，事件处理函数里读到的已经是新值，
 * 所以一个 burst 的起点必须是「第一个事件之前」的读数（上一个 burst 的末读数，第一次就是 initial），
 * 否则一步到位的 700 → 400 会被记成「净变化 0、单步 0、none」，逐帧缩也会少算第一步。
 * 不给 initial 时第一个事件只能当起点（仅第一个 burst 的第一步丢失，其余不受影响）。
 */
export function createBurstTracker(idleMs: number = BURST_IDLE_MS, initial: VpSample | null = null): BurstTracker {
  let b: BurstState | null = null
  let last: VpSample | null = initial
  return {
    get active() {
      return b !== null
    },
    event(src, sample, now) {
      if (!b) {
        const from = last ?? sample
        b = { t0: now, lastEventAt: now, first: from, prev: from, nr: 0, nw: 0, ns: 0, step: 0, fr: 0, gmax: 0, slow: 0, lastFrame: null }
      }
      b.lastEventAt = now
      if (src === 's') {
        b.ns++
      } else {
        b.nr++
        if (src === 'w') b.nw++
        b.step = Math.max(b.step, stepOf(b.prev, sample))
      }
      b.prev = sample
      last = sample
    },
    frame(now) {
      if (!b) return
      b.fr++
      if (b.lastFrame !== null) {
        const gap = now - b.lastFrame
        if (gap > b.gmax) b.gmax = gap
        if (gap > SLOW_FRAME_MS) b.slow++
      }
      b.lastFrame = now
    },
    flushIfIdle(now) {
      if (!b || now - b.lastEventAt < idleMs) return null
      const s = b
      b = null
      return {
        nr: s.nr,
        nw: s.nw,
        ns: s.ns,
        ms: Math.round(s.lastEventAt - s.t0),
        step: s.step,
        dih: s.prev.ih - s.first.ih,
        dvh: s.first.vh >= 0 && s.prev.vh >= 0 ? s.prev.vh - s.first.vh : 0,
        kind: classifyChange(s.first, s.prev),
        end: s.prev,
        fr: s.fr,
        gmax: Math.round(s.gmax),
        slow: s.slow,
      }
    },
  }
}

/** 面包屑只收 number / string / boolean：这里把摘要拍平。 */
export function burstCrumb(s: BurstSummary): Record<string, number | string> {
  return {
    kind: s.kind,
    nr: s.nr,
    nw: s.nw,
    ns: s.ns,
    ms: s.ms,
    step: s.step,
    dih: s.dih,
    dvh: s.dvh,
    ih: s.end.ih,
    vh: s.end.vh,
    vt: s.end.vt,
    fr: s.fr,
    gmax: s.gmax,
    slow: s.slow,
  }
}

/** 焦点落在哪一类元素上（与输入栏让位守卫的判定同一套口径，见 lib/imeGuard.ts）。 */
export type FocusClass = 'dock' | 'ime-other' | 'modal' | 'other' | 'none'

/**
 * dock = 输入栏里的任何元素；ime-other = 输入栏之外、会唤起软键盘的文本框（守卫要让位的就是这一类）；
 * modal = 对话框里的文本框（页面后面的输入栏怎么动用户都看不见，守卫不管）；other = 不唤起键盘的元素；none = 没有焦点。
 */
export function classifyFocusTarget(target: ImeTargetLike | null | undefined, dock: ImeTargetLike | null | undefined): FocusClass {
  if (!target) return 'none'
  if (dock?.contains?.(target)) return 'dock'
  if (!isImeTarget(target)) return 'other'
  return inModal(target) ? 'modal' : 'ime-other'
}

export interface DockPosition {
  /** 输入栏此刻的高度（px，取整）：让位时是 0。 */
  dh: number
  /**
   * 输入栏下沿减去「当前能看见的区域」的下沿（px）：≈ 0 = 输入栏正好贴在键盘上沿（被顶上来了）；
   * 大于 0 = 输入栏有这么多被键盘（或屏幕下沿）盖住；小于 0 = 浮在可见区域下沿之上。
   */
  dbot: number
}

/** 能看见的区域下沿：有可视视口取它（offsetTop + height），没有就取布局视口高度。 */
export function dockPosition(
  rect: { bottom: number; height: number } | null | undefined,
  vv: { offsetTop: number; height: number } | null | undefined,
  innerHeight: number,
): DockPosition | null {
  if (!rect) return null
  const visibleBottom = vv ? vv.offsetTop + vv.height : innerHeight
  return { dh: Math.round(rect.height), dbot: Math.round(rect.bottom - visibleBottom) }
}

/**
 * ime / vv / trace 任一被「显式」打开才装探针。看显式开关（rt.flags）而不是生效开关（rt.on）：触屏设备默认带着 ime（#296，行为默认值），
 * 它不该顺带把诊断探针也挂上——默认的手机页面不挂探针；显式写了别的开关（比如 ?rm_diag=tail）也不会因为默认的 ime 而多出探针。
 */
export function rhythmEnabled(rt: Pick<DiagRuntime, 'flags'>): boolean {
  return flagOn(rt.flags, 'ime') || flagOn(rt.flags, 'vv') || flagOn(rt.flags, 'trace')
}

const DOCK_SELECTOR = '[data-testid="feedback-dock"]'
let installed = false

/**
 * 在浏览器里挂上探针（整个页面只装一次）。没开相关开关、没有 window 就什么都不做。
 * 事件只读视口读数，不写任何样式、不改任何状态；rAF 循环只在 burst 进行期间转，安静下来就停。
 */
export function installViewportRhythm(rt: DiagRuntime = diag): void {
  if (installed || typeof window === 'undefined' || !rt.active || !rhythmEnabled(rt)) return
  installed = true

  const vv = window.visualViewport
  const sample = (): VpSample => ({
    ih: window.innerHeight,
    iw: window.innerWidth,
    vh: vv ? Math.round(vv.height) : -1,
    vt: vv ? Math.round(vv.offsetTop) : -1,
  })
  const dockEl = (): HTMLElement | null => document.querySelector<HTMLElement>(DOCK_SELECTOR)

  const s0 = sample()
  const vk = (navigator as unknown as { virtualKeyboard?: { overlaysContent?: boolean } }).virtualKeyboard
  rt.crumb(
    'vp:init',
    {
      ih: s0.ih,
      iw: s0.iw,
      vh: s0.vh,
      vt: s0.vt,
      // 页面此刻 viewport meta 里的 interactive-widget（'-' = 没写）：?rm_diag=vv 有没有改上去
      meta: readInteractiveWidget(document.querySelector('meta[name="viewport"]')?.getAttribute('content')) ?? '-',
      vvapi: vv !== null && vv !== undefined,
      vkapi: vk !== undefined,
      ovl: vk?.overlaysContent === true,
    },
    true,
  )

  const tracker = createBurstTracker(BURST_IDLE_MS, s0)
  let idleTimer: number | undefined
  let rafId = 0

  const loop = (t: number) => {
    rafId = 0
    if (!tracker.active) return
    tracker.frame(t)
    rafId = requestAnimationFrame(loop)
  }
  const finish = () => {
    idleTimer = undefined
    const done = tracker.flushIfIdle(performance.now())
    if (done) rt.crumb('vp:burst', burstCrumb(done))
    else if (tracker.active) idleTimer = window.setTimeout(finish, BURST_IDLE_MS)
  }
  const onViewport = (src: VpSource) => {
    tracker.event(src, sample(), performance.now())
    if (!rafId) rafId = requestAnimationFrame(loop)
    if (idleTimer === undefined) idleTimer = window.setTimeout(finish, BURST_IDLE_MS)
  }
  window.addEventListener('resize', () => onViewport('w'), { passive: true })
  vv?.addEventListener('resize', () => onViewport('v'), { passive: true })
  vv?.addEventListener('scroll', () => onViewport('s'), { passive: true })

  // 焦点变化：记一条「落在哪一类」，等键盘动画结束再量一次稳定后的状态（连续的 focusout → focusin 只量最后一次）
  let settleTimer: number | undefined
  const scheduleSettle = (to: FocusClass) => {
    if (settleTimer !== undefined) clearTimeout(settleTimer)
    settleTimer = window.setTimeout(() => {
      settleTimer = undefined
      const s = sample()
      const dock = dockEl()
      const r = dock ? dock.getBoundingClientRect() : null
      const pos = dockPosition(r, vv ?? null, s.ih)
      rt.crumb('vp:settle', {
        to,
        ih: s.ih,
        vh: s.vh,
        vt: s.vt,
        dh: pos?.dh ?? -1,
        dbot: pos?.dbot ?? 0,
        // 输入栏是否处于「让位」状态（#288 守卫；默认不挂时恒为 false）
        susp: dock?.classList.contains('dock-ime-suspended') === true,
      })
    }, SETTLE_MS)
  }
  document.addEventListener(
    'focusin',
    e => {
      const target = e.target instanceof Element ? e.target : null
      const to = classifyFocusTarget(target as ImeTargetLike | null, dockEl() as ImeTargetLike | null)
      const s = sample()
      rt.crumb('vp:focus', { to, tag: (target?.tagName ?? '').toLowerCase(), ih: s.ih, vh: s.vh })
      scheduleSettle(to)
    },
    true,
  )
  document.addEventListener(
    'focusout',
    () => {
      const s = sample()
      rt.crumb('vp:blur', { ih: s.ih, vh: s.vh })
      scheduleSettle('none')
    },
    true,
  )
}
