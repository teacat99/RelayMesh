import { REPORT_MAX_BYTES, byteLength, diag, type Crumb, type DiagRuntime } from './pageDiag'
import {
  BURST_IDLE_MS,
  SETTLE_MS,
  burstCrumb,
  classifyFocusTarget,
  createBurstTracker,
  dockPosition,
  type BurstSummary,
  type FocusClass,
  type VpSample,
  type VpSource,
} from './viewportRhythm'
import { readInteractiveWidget } from './viewportMode'
import type { ImeTargetLike } from './imeGuard'

// 卡顿「录制」（#290 诊断模式的一部分，随诊断设施一并拿掉；#296 / 用户 #3819：记录页面变化与检测日志，用户直接提交）。
//
// 面包屑环形缓冲（lib/pageDiag.ts）只有 160 条、也看不出一帧里时间花在哪，所以这里补一个「用户点开始 → 照常操作 → 点停止并上报」的录制：
//   · 每一帧的节奏（rAF 间隔分布与最差的几帧）；
//   · Chrome 的 Long Animation Frame（LoAF）：哪一帧慢、慢在脚本 / 样式与布局 / 渲染，前几名脚本来自哪里；
//   · 长任务、慢交互（Event Timing：输入延迟 / 处理 / 呈现延迟）；
//   · 视口怎么变（逐事件 + 一次 burst 的摘要）、焦点落在哪一类元素、输入栏有没有让位、输入栏与会话列表的尺寸变化；
//   · DOM 变动量（每 250 ms 一桶：增 / 删 / class·style 改）；
//   · 运行中的动画清单（名称 + 元素的类名 + 数量；document.getAnimations()）、DOM 节点数、待处理确认卡数、会话列表滚动尺寸；
//   · 这段时间里的面包屑（去掉滚动，免得挤掉有用的）。
// 只记数字、类名、标签名与时间：不记文字内容、不记选区、不记输入的字符；探针只读页面，不写任何样式 / 属性 / 状态。
// 录制只在用户点了开始之后才挂监听器，点停止（或到时间）就全部摘掉；默认（没点开始）一个监听器都不挂。
//
// 这里的纯逻辑与录制状态机经 RecEnv 注入环境（单测里换成假的时钟与假的事件源）；挂监听器的浏览器胶水在文件末尾的 browserRecEnv，
// 由 e2e/diag-mode.mjs 在真浏览器里验。

/** payload 的格式版本。 */
export const REC_VERSION = 1
/** 一次录制最长多久：到点自动停止（不自动上报，等用户点）。 */
export const REC_MAX_MS = 90_000
/** 上报体积上限（与手动上报一致，服务端的 payload 上限是 128 KB）。 */
export const REC_MAX_BYTES = REPORT_MAX_BYTES
/** 视口原始事件最多留几条（一次键盘动画就可能几十条；burst 摘要另外留）。 */
export const REC_RAW_VP_MAX = 120
/** 输入栏 / 会话列表的尺寸变化最多留几条（键盘动画期间每帧都变，不封顶会把 burst 与焦点事件挤掉）。 */
export const REC_RSZ_MAX = 80
/** 其余事件（焦点、让位、burst……）最多留几条。 */
export const REC_EVENT_MAX = 200
export const REC_LOAF_MAX = 40
export const REC_TASK_MAX = 40
export const REC_EVT_MAX = 30
/** 屏幕快照（开始 / 每次稳定后 / 结束）最多几份。 */
export const REC_SNAP_MAX = 12
export const REC_WORST_FRAMES = 12
export const REC_MUT_BUCKET_MS = 250
export const REC_MUT_BUCKET_MAX = 60
export const REC_CRUMB_MAX = 80
/** Event Timing 只报比这更慢的交互（ms；Chrome 的下限是 16）。 */
export const REC_SLOW_EVENT_MS = 40
/** 超过这么久的帧间隔当成「页面被切到后台」，不计入帧节奏。 */
export const REC_BACKGROUND_GAP_MS = 5_000
/** 一次 burst 或焦点变化之后，等这么久再拍屏幕快照（比 SETTLE_MS 略短的一档用于 burst：键盘动画刚结束）。 */
export const REC_BURST_SNAP_MS = 300

const clip = (s: unknown, n: number): string => String(s ?? '').slice(0, n)
const r0 = (x: number): number => Math.round(x)
const r1 = (x: number): number => Math.round(x * 10) / 10

// ---- 纯逻辑：元素描述 / 动画清单 / LoAF / 帧节奏 / DOM 变动 ----

/** 看起来与动画有关的类名排在前面（Tailwind 的 animate-pulse / transition-all 等），其余按原顺序。 */
const HOT_CLASS = /(anim|pulse|spin|ping|bounce|transition|shimmer|blink|fade|slide|braille|loader|indicator|dot)/i

/** 元素的简短描述：标签名 + 至多三个类名（只记类名，不记 id、属性、文字）。 */
export function describeEl(el: { tagName?: string; className?: unknown } | null | undefined): string {
  if (!el) return ''
  const tag = String(el.tagName ?? '').toLowerCase()
  const cn = typeof el.className === 'string' ? el.className : ''
  const classes = cn.split(/\s+/).filter(Boolean).map(c => clip(c, 28))
  const picked = [...classes.filter(c => HOT_CLASS.test(c)), ...classes.filter(c => !HOT_CLASS.test(c))].slice(0, 3)
  return clip([tag, ...picked].join('.'), 80)
}

export interface AnimLike {
  /** Animation.playState。 */
  playState: string
  /** CSSAnimation.animationName / CSSTransition.transitionProperty；纯 Web Animations API 创建的没有名字。 */
  name: string
  /** effect.getComputedTiming().iterations（无限循环是 Infinity）。 */
  iterations: number
  target: { sel: string; visible: boolean } | null
}

export interface AnimGroup {
  /** 动画名 / 过渡的属性名。 */
  n: string
  /** 目标元素的描述（describeEl）。 */
  sel: string
  c: number
  /** 其中无限循环的个数。 */
  inf: number
  /** 其中正在跑的个数（playState = running）。 */
  run: number
  /** 其中目标元素不在屏幕内的个数。 */
  off: number
}

export interface AnimSummary {
  total: number
  running: number
  infinite: number
  /** 目标元素不在屏幕内的动画数（看不见还在跑 = 白耗）。 */
  offscreen: number
  top: AnimGroup[]
}

export function summarizeAnimations(list: readonly AnimLike[], topN = 10): AnimSummary {
  let running = 0
  let infinite = 0
  let offscreen = 0
  const groups = new Map<string, AnimGroup>()
  for (const a of list) {
    const inf = a.iterations === Infinity
    if (a.playState === 'running') running++
    if (inf) infinite++
    if (a.target && !a.target.visible) offscreen++
    const n = clip(a.name || '(api)', 40)
    const sel = a.target?.sel ?? ''
    const key = `${n}|${sel}`
    let g = groups.get(key)
    if (!g) {
      g = { n, sel, c: 0, inf: 0, run: 0, off: 0 }
      groups.set(key, g)
    }
    g.c++
    if (inf) g.inf++
    if (a.playState === 'running') g.run++
    if (a.target && !a.target.visible) g.off++
  }
  // 无限循环的排在前面（它们是持续的负载；一次性的过渡个数再多也只是一瞬间），同类里个数多的在前
  const top = [...groups.values()].sort((a, b) => b.inf - a.inf || b.c - a.c || a.n.localeCompare(b.n)).slice(0, topN)
  return { total: list.length, running, infinite, offscreen, top }
}

/** 取 URL 路径的最后一段（去掉查询串与片段）；不是 URL 的原样截断。 */
export function urlTail(u: string | undefined, max = 40): string {
  const s = String(u ?? '')
  if (!s) return ''
  const bare = s.replace(/[?#].*$/, '')
  const seg = /^[a-z][a-z0-9+.-]*:/i.test(bare) ? (bare.split('/').pop() ?? '') : bare
  return clip(seg, max)
}

export interface LoafScriptLike {
  invokerType?: string
  invoker?: string
  sourceURL?: string
  sourceFunctionName?: string
  /** 脚本在源文件里的字符偏移（生产包是压缩过的，函数名没意义，靠它到 web/dist 里的同名文件定位）。 */
  sourceCharPosition?: number
  duration: number
  forcedStyleAndLayoutDuration?: number
  pauseDuration?: number
}

export interface LoafLike {
  startTime: number
  duration: number
  blockingDuration?: number
  renderStart?: number
  styleAndLayoutStart?: number
  scripts?: readonly LoafScriptLike[]
}

export interface LoafScriptRec {
  /** invokerType（event-listener / user-callback / resolve-promise / classic-script …）。 */
  ty: string
  /** invoker（如 BUTTON.onclick、TimerHandler:setTimeout；URL 只留文件名）。 */
  inv: string
  fn: string
  /** 脚本文件名。 */
  u: string
  /** 脚本在该文件里的字符偏移（-1 = 浏览器没给）：生产包压缩过，函数名没意义，靠它到同名文件（web/dist/assets）里定位。 */
  cp: number
  /** 脚本自身耗时。 */
  d: number
  /** 其中强制同步样式 / 布局的耗时（读 offsetHeight 之类触发的）。 */
  fs: number
  /** 同步等待（alert / 同步 XHR）。 */
  ps: number
}

export interface LoafRec {
  /** 相对录制开始（ms）。 */
  t: number
  /** 整帧时长。 */
  d: number
  /** 阻塞时长（超过 50 ms 的那部分）。 */
  b: number
  /** 渲染开始相对帧开始的偏移：之前是脚本，之后是样式 / 布局 / 绘制（0 = 没有）。 */
  rs: number
  /** 样式与布局开始相对帧开始的偏移（0 = 没有）。 */
  sl: number
  /** 耗时最长的几个脚本。 */
  sc: LoafScriptRec[]
}

export function compactLoaf(e: LoafLike, t0: number, maxScripts = 3): LoafRec {
  const start = e.startTime
  const off = (x: number | undefined): number => (typeof x === 'number' && x > 0 ? Math.max(0, r0(x - start)) : 0)
  const scripts = [...(e.scripts ?? [])]
    .sort((a, b) => b.duration - a.duration)
    .slice(0, maxScripts)
    .map(s => ({
      ty: clip(s.invokerType, 24),
      inv: /^[a-z][a-z0-9+.-]*:\/\//i.test(String(s.invoker ?? '')) ? urlTail(s.invoker, 60) : clip(s.invoker, 60),
      fn: clip(s.sourceFunctionName, 40),
      u: urlTail(s.sourceURL),
      cp: typeof s.sourceCharPosition === 'number' && s.sourceCharPosition >= 0 ? Math.round(s.sourceCharPosition) : -1,
      d: r0(s.duration),
      fs: r0(s.forcedStyleAndLayoutDuration ?? 0),
      ps: r0(s.pauseDuration ?? 0),
    }))
  return { t: r0(start - t0), d: r0(e.duration), b: r0(e.blockingDuration ?? 0), rs: off(e.renderStart), sl: off(e.styleAndLayoutStart), sc: scripts }
}

/** 只保留耗时（d）最长的 max 个：满了就挤掉当前最短的。 */
export function keepLongest<T extends { d: number }>(list: T[], item: T, max: number): void {
  list.push(item)
  if (list.length <= max) return
  let mi = 0
  for (let i = 1; i < list.length; i++) if (list[i].d < list[mi].d) mi = i
  list.splice(mi, 1)
}

export interface FrameStats {
  /** 帧间隔的个数（帧数 − 1）。 */
  n: number
  max: number
  p50: number
  p95: number
  /** 帧间隔超过 33 / 50 / 100 / 250 ms 的次数。 */
  o33: number
  o50: number
  o100: number
  o250: number
  /** 最差的几个帧间隔：t = 相对录制开始（ms）、g = 间隔（ms）。 */
  worst: { t: number; g: number }[]
}

export interface FrameMeter {
  /** 记一次 rAF 回调（单调时钟，毫秒）。 */
  tick(now: number): void
  /** 页面被切到后台之类：下一次回调不算间隔。 */
  break(): void
  /** 已记下的帧间隔个数（给界面轮询用，不排序）。 */
  count(): number
  stats(t0: number): FrameStats
}

const MAX_GAPS = 20_000

export function createFrameMeter(worstN: number = REC_WORST_FRAMES): FrameMeter {
  const gaps: number[] = []
  const worst: { t: number; g: number }[] = []
  let last: number | null = null
  return {
    tick(now) {
      if (last !== null) {
        const g = now - last
        if (g > 0 && g <= REC_BACKGROUND_GAP_MS) {
          if (gaps.length < MAX_GAPS) gaps.push(g)
          if (worst.length < worstN || g > worst[worst.length - 1].g) {
            worst.push({ t: now, g })
            worst.sort((a, b) => b.g - a.g)
            if (worst.length > worstN) worst.length = worstN
          }
        }
      }
      last = now
    },
    break() {
      last = null
    },
    count() {
      return gaps.length
    },
    stats(t0) {
      const sorted = [...gaps].sort((a, b) => a - b)
      const pick = (q: number): number => (sorted.length === 0 ? 0 : r1(sorted[Math.min(sorted.length - 1, Math.floor(q * sorted.length))]))
      const over = (ms: number): number => sorted.reduce((n, g) => n + (g > ms ? 1 : 0), 0)
      return {
        n: sorted.length,
        max: sorted.length === 0 ? 0 : r1(sorted[sorted.length - 1]),
        p50: pick(0.5),
        p95: pick(0.95),
        o33: over(33),
        o50: over(50),
        o100: over(100),
        o250: over(250),
        worst: worst.map(w => ({ t: r0(w.t - t0), g: r1(w.g) })).sort((a, b) => a.t - b.t),
      }
    },
  }
}

export interface MutBucket {
  /** 桶的起点（相对录制开始，ms）。 */
  t: number
  /** 新增 / 删除的节点数、class·style 属性改动次数。 */
  a: number
  r: number
  c: number
  /** 合计（a + r + c）。 */
  d: number
}

export interface MutSummary {
  add: number
  rem: number
  attr: number
  buckets: MutBucket[]
}

export interface MutationMeter {
  add(a: number, r: number, c: number, now: number): void
  result(now: number, t0: number): MutSummary
}

export function createMutationMeter(bucketMs: number = REC_MUT_BUCKET_MS, maxBuckets: number = REC_MUT_BUCKET_MAX): MutationMeter {
  let start: number | null = null
  let cur = { a: 0, r: 0, c: 0 }
  let add = 0
  let rem = 0
  let attr = 0
  const buckets: MutBucket[] = []
  const close = (): void => {
    if (start === null) return
    const d = cur.a + cur.r + cur.c
    if (d > 0) keepLongest(buckets, { t: start, a: cur.a, r: cur.r, c: cur.c, d }, maxBuckets)
    start = null
    cur = { a: 0, r: 0, c: 0 }
  }
  return {
    add(a, r, c, now) {
      if (start !== null && now - start >= bucketMs) close()
      if (start === null) start = now
      cur.a += a
      cur.r += r
      cur.c += c
      add += a
      rem += r
      attr += c
    },
    result(_now, t0) {
      close()
      return { add, rem, attr, buckets: [...buckets].map(b => ({ ...b, t: r0(b.t - t0) })).sort((x, y) => x.t - y.t) }
    },
  }
}

// ---- 数据形状 ----

export interface FocusInfo {
  cls: FocusClass
  tag: string
  /** 焦点在待处理确认卡 / 时间线确认卡里。 */
  card: boolean
  /** 是可编辑元素（输入框 / 文本域 / contenteditable）。 */
  ed: boolean
}

/** 一条事件：t = 相对录制开始（ms），k = 种类，其余是该种类的数字 / 短字符串字段。 */
export type RecEvent = { t: number; k: string } & Record<string, number | string | boolean>

export interface ScreenSnap {
  /** DOM 元素个数。 */
  nodes: number
  heap?: number
  anim: AnimSummary
  /** 页面上待处理确认卡的个数（根节点）。 */
  confirm: number
  /** 输入栏高度（-1 = 页面上没有输入栏）。 */
  dockH: number
  /** 输入栏下沿相对可见区域下沿（≈0 = 贴着键盘上沿）。 */
  dockBot: number
  /** 输入栏是否处于「让位」状态（#288 守卫）。 */
  susp: boolean
  /** 会话滚动容器的 scrollHeight / clientHeight / scrollTop（-1 = 没找到）。 */
  listSh: number
  listCh: number
  listSt: number
  /** 会话滚动容器里的元素个数（-1 = 没找到）：和 nodes 对照，看元素是不是堆在会话列表里。 */
  listN: number
  /** 已渲染的轮次块（turn-group）个数。 */
  turns: number
  /** 末尾通知流里还没渲染的块数（data-tail-hidden；-1 = 页面上没有这个容器）。 */
  tailHid: number
  vp: VpSample
  /** 此刻焦点落在哪一类元素上。 */
  focus: FocusClass
}

/** 屏幕快照：t = 相对录制开始（ms）、why = 什么时候拍的、ms = 拍这一份自己花了多久（录制器自身的开销：这段时间附近的长任务 / 长帧有一部分是它造成的）。 */
export type RecSnap = ScreenSnap & { t: number; why: string; ms: number }

export interface RecMeta {
  dpr: number
  w: number
  h: number
  cores: number
  devmem: number
  coarse: boolean
  /** prefers-reduced-motion: reduce。 */
  rm: boolean
  vvapi: boolean
  vis: string
  /** viewport meta 里的 interactive-widget（'-' = 没写）。 */
  iw: string
}

/** 这次录制里各路数据源在这个浏览器上能不能用（不能用的那一路在报告里就是空的，不是「没发生」）。 */
export interface RecSupport {
  loaf: boolean
  evt: boolean
  task: boolean
  mut: boolean
  rsz: boolean
  anim: boolean
}

export interface EvtLike {
  name: string
  startTime: number
  duration: number
  processingStart?: number
  processingEnd?: number
}

export interface EvtRec {
  t: number
  /** 事件名（keydown / input / pointerdown / click …）。 */
  n: string
  /** 总时长（输入到下一次呈现，Chrome 取整到 8 ms）。 */
  d: number
  /** 输入延迟：事件发生到处理函数开始（主线程忙就大）。 */
  ip: number
  /** 处理函数耗时。 */
  pr: number
  /** 呈现延迟：处理结束到画面更新。 */
  pd: number
}

export interface RecordPayload {
  v: typeof REC_VERSION
  build: string
  flags: string[]
  path: string
  started_at: string
  /** 录制时长（ms）。 */
  ms: number
  why: 'stop' | 'auto'
  env: RecMeta
  support: RecSupport
  /** 录制期间 input 事件与滚动事件的个数（只数个数，不记内容）。 */
  inputs: number
  scrolls: number
  frames: FrameStats
  loaf: { n: number; sum: number; max: number; top: LoafRec[] }
  tasks: { n: number; sum: number; max: number; top: { t: number; d: number }[] }
  evt: { n: number; top: EvtRec[] }
  mut: MutSummary
  events: RecEvent[]
  /** 因为条数上限没留下的视口原始事件 / 尺寸变化 / 其它事件个数。 */
  dropped: { vp: number; rsz: number; ev: number }
  snaps: RecSnap[]
  crumbs: Crumb[]
  /** 录制器自己捕获的异常个数（> 0 说明有一路数据可能不完整）。 */
  err: number
  /** 为了不超过体积上限而削减了哪些部分。 */
  trim?: string[]
}

// ---- 体积收敛 ----

type Reducer = (p: RecordPayload) => RecordPayload

const isRawVp = (e: RecEvent): boolean => e.k === 'w' || e.k === 'v' || e.k === 's'

/** 削减的次序：先丢最不要紧的（面包屑、视口原始事件），最后才动摘要与快照。 */
const TRIM_STEPS: { name: string; run: Reducer }[] = [
  { name: 'crumbs:40', run: p => ({ ...p, crumbs: p.crumbs.slice(-40) }) },
  { name: 'vp-raw:60', run: p => ({ ...p, events: keepRawVp(p.events, 60) }) },
  { name: 'loaf-scripts:1', run: p => ({ ...p, loaf: { ...p.loaf, top: p.loaf.top.map(l => ({ ...l, sc: l.sc.slice(0, 1) })) } }) },
  { name: 'mut:20', run: p => ({ ...p, mut: { ...p.mut, buckets: p.mut.buckets.slice(0, 20) } }) },
  { name: 'crumbs:10', run: p => ({ ...p, crumbs: p.crumbs.slice(-10) }) },
  { name: 'vp-raw:20', run: p => ({ ...p, events: keepRawVp(p.events, 20) }) },
  { name: 'evt:10', run: p => ({ ...p, evt: { ...p.evt, top: p.evt.top.slice(0, 10) } }) },
  { name: 'tasks:15', run: p => ({ ...p, tasks: { ...p.tasks, top: p.tasks.top.slice(0, 15) } }) },
  { name: 'loaf:15', run: p => ({ ...p, loaf: { ...p.loaf, top: p.loaf.top.slice(0, 15).map(l => ({ ...l, sc: [] })) } }) },
  { name: 'snap-anim:3', run: p => ({ ...p, snaps: p.snaps.map(s => ({ ...s, anim: { ...s.anim, top: s.anim.top.slice(0, 3) } })) }) },
  { name: 'events:60', run: p => ({ ...p, events: p.events.slice(-60) }) },
  { name: 'crumbs:0', run: p => ({ ...p, crumbs: [] }) },
  { name: 'mut:0', run: p => ({ ...p, mut: { ...p.mut, buckets: [] } }) },
  { name: 'events:20', run: p => ({ ...p, events: p.events.slice(-20) }) },
]

function keepRawVp(events: RecEvent[], keep: number): RecEvent[] {
  let seen = 0
  return events.filter(e => {
    if (!isRawVp(e)) return true
    seen++
    return seen <= keep
  })
}

/** 报告超过体积上限就按固定次序逐项削减，直到放得下；写明削减了哪些（payload.trim）。 */
export function trimRecord(p: RecordPayload, maxBytes: number = REC_MAX_BYTES): RecordPayload {
  let out = p
  const done: string[] = []
  for (const step of TRIM_STEPS) {
    if (byteLength(JSON.stringify(out)) <= maxBytes) break
    out = step.run(out)
    done.push(step.name)
  }
  return done.length > 0 ? { ...out, trim: done } : out
}

// ---- 录制状态机 ----

export interface RecHandlers {
  viewport(src: VpSource): void
  focus(info: FocusInfo): void
  blur(): void
  visibility(v: string): void
  error(m: string): void
  loaf(e: LoafLike): void
  longtask(e: { startTime: number; duration: number }): void
  evt(e: EvtLike): void
  mutation(a: number, r: number, c: number): void
  suspend(on: boolean): void
  resize(el: 'dock' | 'list', w: number, h: number): void
  input(): void
  scroll(): void
}

export interface RecContext {
  flags: string[]
  build: string
  path: string
  crumbs: Crumb[]
}

export interface RecEnv {
  /** 单调时钟（performance.now，毫秒）。 */
  now(): number
  /** 墙钟（毫秒）。 */
  wall(): number
  raf(cb: (t: number) => void): number
  caf(id: number): void
  timeout(cb: () => void, ms: number): number
  clear(id: number): void
  sample(): VpSample
  screen(): ScreenSnap
  meta(): RecMeta
  /** sinceT：只要这个时刻之后的面包屑（单调时钟）。 */
  context(sinceT: number): RecContext
  /** 挂上所有监听器 / 观察器；返回摘掉它们的函数与各路数据源可用与否。 */
  attach(h: RecHandlers): { detach: () => void; support: RecSupport }
}

export type RecPhase = 'idle' | 'recording' | 'ready'

export interface RecStatus {
  phase: RecPhase
  /** 已录了多久（ms；ready 时是总时长）。 */
  elapsedMs: number
  /** 已记下的事件 / 长帧 / 帧间隔个数（给界面一个「在记」的信号）。 */
  events: number
  loaf: number
  frames: number
}

export interface Recorder {
  readonly phase: RecPhase
  /** 开始录制；已在录制中返回 false。 */
  start(): boolean
  /** 结束录制并生成报告（phase → ready）；不在录制中返回 null。 */
  stop(): RecordPayload | null
  /** 放弃：摘掉监听器，丢掉已记下的一切（phase → idle）。 */
  cancel(): void
  /** ready 时可取的报告。 */
  payload(): RecordPayload | null
  /** 把已上报 / 已复制的报告收起（phase → idle）。 */
  dismiss(): void
  status(): RecStatus
  /** 阶段变化（idle / recording / ready）时回调；返回取消订阅函数。 */
  onChange(cb: () => void): () => void
}

export interface RecorderOptions {
  maxMs?: number
  maxBytes?: number
}

export function createRecorder(env: RecEnv, opts: RecorderOptions = {}): Recorder {
  const maxMs = opts.maxMs ?? REC_MAX_MS
  const maxBytes = opts.maxBytes ?? REC_MAX_BYTES

  let phase: RecPhase = 'idle'
  let t0 = 0
  let wall0 = 0
  let endAt = 0
  let result: RecordPayload | null = null
  let detach: (() => void) | null = null
  let support: RecSupport = { loaf: false, evt: false, task: false, mut: false, rsz: false, anim: false }
  let rafId = 0
  let autoTimer = 0
  let snapTimer = 0
  let tracker = createBurstTracker(BURST_IDLE_MS, null)
  let meter = createFrameMeter()
  let muts = createMutationMeter()
  let events: RecEvent[] = []
  let snaps: RecSnap[] = []
  let loaf: LoafRec[] = []
  let loafN = 0
  let loafSum = 0
  let loafMax = 0
  let tasks: { t: number; d: number }[] = []
  let taskN = 0
  let taskSum = 0
  let taskMax = 0
  let evts: EvtRec[] = []
  let evtN = 0
  let inputs = 0
  let scrolls = 0
  let rawVp = 0
  let dropVp = 0
  let rszN = 0
  let dropRsz = 0
  let otherN = 0
  let dropEv = 0
  let errs = 0
  let susp = false
  const listeners = new Set<() => void>()

  const guard = (fn: () => void): void => {
    try {
      fn()
    } catch {
      errs++
    }
  }

  const rel = (now: number): number => r0(now - t0)
  /** 浏览器会把「观察器挂上之前已经结束、但还没来得及派发」的条目也递过来：结束在录制开始之前的不属于这次录制。 */
  const endedBefore = (e: { startTime: number; duration: number }): boolean => e.startTime + e.duration < t0
  const emit = (): void => {
    for (const cb of [...listeners]) {
      try {
        cb()
      } catch {
        // 订阅者的异常不影响录制
      }
    }
  }

  const resetData = (): void => {
    tracker = createBurstTracker(BURST_IDLE_MS, null)
    meter = createFrameMeter()
    muts = createMutationMeter()
    events = []
    snaps = []
    loaf = []
    loafN = loafSum = loafMax = 0
    tasks = []
    taskN = taskSum = taskMax = 0
    evts = []
    evtN = 0
    inputs = scrolls = rawVp = dropVp = rszN = dropRsz = otherN = dropEv = errs = 0
    susp = false
    result = null
  }

  /** 视口原始事件（rawVp）与尺寸变化（rszN）各有自己的额度；这里是其余事件的额度。 */
  const pushEvent = (e: RecEvent): void => {
    if (otherN >= REC_EVENT_MAX) {
      dropEv++
      return
    }
    otherN++
    events.push(e)
  }

  const addSnap = (why: string): void => {
    // 留一个位置给结束时的快照
    if (why !== 'stop' && snaps.length >= REC_SNAP_MAX - 1) return
    const c0 = env.now()
    const s = env.screen()
    const c1 = env.now()
    susp = s.susp
    snaps.push({ ...s, t: rel(c1), why, ms: r0(c1 - c0) })
  }

  const scheduleSnap = (ms: number): void => {
    if (snapTimer) env.clear(snapTimer)
    snapTimer = env.timeout(() => {
      snapTimer = 0
      guard(() => {
        if (phase === 'recording') addSnap('settle')
      })
    }, ms)
  }

  const onBurst = (b: BurstSummary, now: number): void => {
    pushEvent({ t: rel(now), k: 'burst', ...burstCrumb(b) })
    scheduleSnap(REC_BURST_SNAP_MS)
  }

  const loop = (t: number): void => {
    rafId = 0
    if (phase !== 'recording') return
    guard(() => {
      meter.tick(t)
      tracker.frame(t)
      const done = tracker.flushIfIdle(t)
      if (done) onBurst(done, t)
    })
    rafId = env.raf(loop)
  }

  const handlers: RecHandlers = {
    viewport(src) {
      if (phase !== 'recording') return
      guard(() => {
        const now = env.now()
        const s = env.sample()
        tracker.event(src, s, now)
        if (rawVp >= REC_RAW_VP_MAX) {
          dropVp++
          return
        }
        rawVp++
        events.push({ t: rel(now), k: src, ih: s.ih, vh: s.vh, vt: s.vt })
      })
    },
    focus(info) {
      if (phase !== 'recording') return
      guard(() => {
        pushEvent({ t: rel(env.now()), k: 'focus', cls: info.cls, tag: clip(info.tag, 16), card: info.card, ed: info.ed })
        scheduleSnap(SETTLE_MS)
      })
    },
    blur() {
      if (phase !== 'recording') return
      guard(() => {
        pushEvent({ t: rel(env.now()), k: 'blur' })
        scheduleSnap(SETTLE_MS)
      })
    },
    visibility(v) {
      if (phase !== 'recording') return
      guard(() => {
        meter.break()
        pushEvent({ t: rel(env.now()), k: 'vis', v: clip(v, 12) })
      })
    },
    error(m) {
      if (phase !== 'recording') return
      guard(() => pushEvent({ t: rel(env.now()), k: 'err', m: clip(m, 100) }))
    },
    loaf(e) {
      if (phase !== 'recording' || endedBefore(e)) return
      guard(() => {
        loafN++
        loafSum += e.duration
        loafMax = Math.max(loafMax, e.duration)
        keepLongest(loaf, compactLoaf(e, t0), REC_LOAF_MAX)
      })
    },
    longtask(e) {
      if (phase !== 'recording' || endedBefore(e)) return
      guard(() => {
        taskN++
        taskSum += e.duration
        taskMax = Math.max(taskMax, e.duration)
        keepLongest(tasks, { t: rel(e.startTime), d: r0(e.duration) }, REC_TASK_MAX)
      })
    },
    evt(e) {
      if (phase !== 'recording' || endedBefore(e)) return
      guard(() => {
        evtN++
        const ps = typeof e.processingStart === 'number' ? e.processingStart : e.startTime
        const pe = typeof e.processingEnd === 'number' ? e.processingEnd : ps
        keepLongest(
          evts,
          {
            t: rel(e.startTime),
            n: clip(e.name, 20),
            d: r0(e.duration),
            ip: Math.max(0, r0(ps - e.startTime)),
            pr: Math.max(0, r0(pe - ps)),
            pd: Math.max(0, r0(e.startTime + e.duration - pe)),
          },
          REC_EVT_MAX,
        )
      })
    },
    mutation(a, r, c) {
      if (phase !== 'recording') return
      guard(() => muts.add(a, r, c, env.now()))
    },
    suspend(on) {
      if (phase !== 'recording' || on === susp) return
      guard(() => {
        susp = on
        pushEvent({ t: rel(env.now()), k: 'susp', on })
      })
    },
    resize(el, w, h) {
      if (phase !== 'recording') return
      guard(() => {
        if (rszN >= REC_RSZ_MAX) {
          dropRsz++
          return
        }
        rszN++
        events.push({ t: rel(env.now()), k: 'rsz', el, w, h })
      })
    },
    input() {
      if (phase === 'recording') inputs++
    },
    scroll() {
      if (phase === 'recording') scrolls++
    },
  }

  const clearTimers = (): void => {
    if (rafId) env.caf(rafId)
    if (autoTimer) env.clear(autoTimer)
    if (snapTimer) env.clear(snapTimer)
    rafId = autoTimer = snapTimer = 0
  }

  const teardown = (): void => {
    clearTimers()
    try {
      detach?.()
    } catch {
      errs++
    }
    detach = null
  }

  const build = (why: 'stop' | 'auto'): RecordPayload => {
    const ctx = env.context(t0)
    const crumbs = ctx.crumbs.filter(c => c.k !== 'scroll').slice(-REC_CRUMB_MAX)
    const p: RecordPayload = {
      v: REC_VERSION,
      build: ctx.build,
      flags: ctx.flags,
      path: ctx.path,
      started_at: new Date(wall0).toISOString(),
      ms: r0(endAt - t0),
      why,
      env: env.meta(),
      support,
      inputs,
      scrolls,
      frames: meter.stats(t0),
      loaf: { n: loafN, sum: r0(loafSum), max: r0(loafMax), top: [...loaf].sort((a, b) => a.t - b.t) },
      tasks: { n: taskN, sum: r0(taskSum), max: r0(taskMax), top: [...tasks].sort((a, b) => a.t - b.t) },
      evt: { n: evtN, top: [...evts].sort((a, b) => a.t - b.t) },
      mut: muts.result(endAt, t0),
      events: [...events].sort((a, b) => a.t - b.t),
      dropped: { vp: dropVp, rsz: dropRsz, ev: dropEv },
      snaps,
      crumbs,
      err: errs,
    }
    return trimRecord(p, maxBytes)
  }

  const finish = (why: 'stop' | 'auto'): RecordPayload | null => {
    if (phase !== 'recording') return null
    guard(() => {
      endAt = env.now()
      // 还在进行的 burst 也收尾（强制）
      const done = tracker.flushIfIdle(endAt + BURST_IDLE_MS + 1)
      if (done) onBurst(done, endAt)
    })
    teardown()
    guard(() => addSnap('stop'))
    endAt = endAt || env.now()
    try {
      result = build(why)
    } catch {
      errs++
      result = null
    }
    phase = 'ready'
    emit()
    return result
  }

  return {
    get phase() {
      return phase
    },
    start() {
      if (phase === 'recording') return false
      teardown()
      resetData()
      t0 = env.now()
      wall0 = env.wall()
      phase = 'recording'
      try {
        tracker = createBurstTracker(BURST_IDLE_MS, env.sample())
        const a = env.attach(handlers)
        detach = a.detach
        support = a.support
        guard(() => addSnap('start'))
        rafId = env.raf(loop)
        autoTimer = env.timeout(() => {
          autoTimer = 0
          finish('auto')
        }, maxMs)
      } catch {
        errs++
        teardown()
        phase = 'idle'
        emit()
        return false
      }
      emit()
      return true
    },
    stop() {
      return finish('stop')
    },
    cancel() {
      if (phase === 'idle') return
      teardown()
      resetData()
      phase = 'idle'
      emit()
    },
    payload() {
      return phase === 'ready' ? result : null
    },
    dismiss() {
      if (phase !== 'ready') return
      resetData()
      phase = 'idle'
      emit()
    },
    status() {
      return {
        phase,
        elapsedMs: phase === 'recording' ? r0(env.now() - t0) : phase === 'ready' ? r0(endAt - t0) : 0,
        events: events.length,
        loaf: loafN,
        frames: phase === 'idle' ? 0 : meter.count(),
      }
    },
    onChange(cb) {
      listeners.add(cb)
      return () => {
        listeners.delete(cb)
      }
    },
  }
}

/** 一句话摘要（给「已录制，点上报」的界面）。 */
export function recordHeadline(p: RecordPayload): string {
  const parts = [`录了 ${r1(p.ms / 1000)} 秒`, `帧间隔最长 ${p.frames.max} ms（超过 50 ms 的 ${p.frames.o50} 次）`]
  if (p.support.loaf) parts.push(`长帧 ${p.loaf.n} 个、最长 ${p.loaf.max} ms`)
  else parts.push('此浏览器不提供长帧明细')
  const last = p.snaps[p.snaps.length - 1]
  if (last) parts.push(`结束时 ${last.anim.running} 个动画在跑、${last.nodes} 个节点`)
  return parts.join('；')
}

// ---- 浏览器胶水（真浏览器里由 e2e/diag-mode.mjs 验） ----

const DOCK_SELECTOR = '[data-testid="feedback-dock"]'
/** 会话滚动容器没有 testid：取会话列的父元素。 */
const COLUMN_SELECTOR = '[data-testid="pv-column"]'
const CARD_CLOSEST = '[data-testid^="confirm-Q"],[data-testid^="confirm-tl-"]'
const CARD_ROOT = /^confirm-Q\d+$/
const SUSPENDED_CLASS = 'dock-ime-suspended'
/** 一次快照里最多检查几个动画（getBoundingClientRect 会强制布局，数量要封顶）。 */
const ANIM_INSPECT_MAX = 400

const asLike = (el: Element | null): ImeTargetLike | null => el as unknown as ImeTargetLike | null

function isEditable(el: Element | null): boolean {
  if (!el) return false
  const tag = el.tagName.toLowerCase()
  return tag === 'input' || tag === 'textarea' || tag === 'select' || (el as HTMLElement).isContentEditable === true
}

function dockEl(): HTMLElement | null {
  return document.querySelector<HTMLElement>(DOCK_SELECTOR)
}

function listEl(): HTMLElement | null {
  return document.querySelector<HTMLElement>(COLUMN_SELECTOR)?.parentElement ?? null
}

function toAnimLike(a: Animation, vw: number, vh: number): AnimLike {
  let iterations = 1
  let target: AnimLike['target'] = null
  try {
    const timing = a.effect?.getComputedTiming?.()
    if (timing && typeof timing.iterations === 'number') iterations = timing.iterations
    const el = (a.effect as KeyframeEffect | null)?.target ?? null
    if (el) {
      const r = el.getBoundingClientRect()
      const visible = r.bottom > 0 && r.right > 0 && r.top < vh && r.left < vw && (r.width > 0 || r.height > 0)
      target = { sel: describeEl({ tagName: el.tagName, className: el.getAttribute('class') ?? '' }), visible }
    }
  } catch {
    // 个别动画读不到效果 / 目标：当作没有目标
  }
  const anyA = a as unknown as { animationName?: string; transitionProperty?: string }
  return { playState: a.playState, name: anyA.animationName ?? anyA.transitionProperty ?? '', iterations, target }
}

/** 末尾通知流容器上的 data-tail-hidden（还没渲染的块数）；没有这个容器 / 属性不是数字就是 -1。 */
function readTailHidden(): number {
  const v = Number(document.querySelector('[data-testid="timeline-tail"]')?.getAttribute('data-tail-hidden'))
  return Number.isFinite(v) ? v : -1
}

function browserScreen(): ScreenSnap {
  const vv = window.visualViewport
  const vp: VpSample = {
    ih: window.innerHeight,
    iw: window.innerWidth,
    vh: vv ? Math.round(vv.height) : -1,
    vt: vv ? Math.round(vv.offsetTop) : -1,
  }
  let anim: AnimSummary = { total: -1, running: 0, infinite: 0, offscreen: 0, top: [] }
  try {
    const all = document.getAnimations()
    anim = summarizeAnimations(all.slice(0, ANIM_INSPECT_MAX).map(a => toAnimLike(a, vp.iw, vp.ih)))
    anim.total = all.length
  } catch {
    // 没有 document.getAnimations 的浏览器：total = -1
  }
  const dock = dockEl()
  const pos = dockPosition(dock ? dock.getBoundingClientRect() : null, vv ?? null, vp.ih)
  const list = listEl()
  let confirm = 0
  for (const n of Array.from(document.querySelectorAll('[data-testid^="confirm-Q"]'))) {
    if (CARD_ROOT.test(n.getAttribute('data-testid') ?? '')) confirm++
  }
  const heapSrc = (performance as unknown as { memory?: { usedJSHeapSize: number } }).memory
  return {
    nodes: document.getElementsByTagName('*').length,
    heap: heapSrc ? Math.round(heapSrc.usedJSHeapSize / 1048576) : undefined,
    anim,
    confirm,
    dockH: pos?.dh ?? -1,
    dockBot: pos?.dbot ?? 0,
    susp: dock?.classList.contains(SUSPENDED_CLASS) === true,
    listSh: list ? list.scrollHeight : -1,
    listCh: list ? list.clientHeight : -1,
    listSt: list ? Math.round(list.scrollTop) : -1,
    listN: list ? list.getElementsByTagName('*').length : -1,
    turns: document.querySelectorAll('[data-testid="turn-group"]').length,
    tailHid: readTailHidden(),
    vp,
    focus: classifyFocusTarget(asLike(document.activeElement), asLike(dock)),
  }
}

function browserMeta(): RecMeta {
  const vv = window.visualViewport
  return {
    dpr: window.devicePixelRatio,
    w: window.innerWidth,
    h: window.innerHeight,
    cores: navigator.hardwareConcurrency ?? 0,
    devmem: (navigator as unknown as { deviceMemory?: number }).deviceMemory ?? 0,
    coarse: window.matchMedia?.('(pointer: coarse)').matches === true,
    rm: window.matchMedia?.('(prefers-reduced-motion: reduce)').matches === true,
    vvapi: vv !== null && vv !== undefined,
    vis: document.visibilityState,
    iw: readInteractiveWidget(document.querySelector('meta[name="viewport"]')?.getAttribute('content')) ?? '-',
  }
}

/** 挂上 / 摘掉监听器与观察器。个别 API 不可用就跳过，并在 support 里如实标出。 */
function browserAttach(h: RecHandlers): { detach: () => void; support: RecSupport } {
  const cleanups: Array<() => void> = []
  const support: RecSupport = { loaf: false, evt: false, task: false, mut: false, rsz: false, anim: typeof document.getAnimations === 'function' }
  const listen = (target: EventTarget, type: string, fn: (e: Event) => void, opts?: AddEventListenerOptions): void => {
    target.addEventListener(type, fn, opts)
    cleanups.push(() => target.removeEventListener(type, fn, opts))
  }
  const vv = window.visualViewport
  listen(window, 'resize', () => h.viewport('w'), { passive: true })
  if (vv) {
    listen(vv, 'resize', () => h.viewport('v'), { passive: true })
    listen(vv, 'scroll', () => h.viewport('s'), { passive: true })
  }
  listen(
    document,
    'focusin',
    e => {
      const el = e.target instanceof Element ? e.target : null
      h.focus({
        cls: classifyFocusTarget(asLike(el), asLike(dockEl())),
        tag: (el?.tagName ?? '').toLowerCase(),
        card: el?.closest(CARD_CLOSEST) != null,
        ed: isEditable(el),
      })
    },
    { capture: true },
  )
  listen(document, 'focusout', () => h.blur(), { capture: true })
  listen(document, 'visibilitychange', () => h.visibility(document.visibilityState))
  listen(window, 'error', e => h.error(String((e as ErrorEvent).message ?? '')))
  listen(document, 'input', () => h.input(), { capture: true, passive: true })
  listen(document, 'scroll', () => h.scroll(), { capture: true, passive: true })

  const supported = (type: string): boolean => {
    try {
      return PerformanceObserver.supportedEntryTypes?.includes(type) === true
    } catch {
      return false
    }
  }
  const observe = (type: string, cb: (entries: PerformanceEntryList) => void, extra: Record<string, unknown> = {}): boolean => {
    if (!supported(type)) return false
    try {
      const po = new PerformanceObserver(list => cb(list.getEntries()))
      po.observe({ type, buffered: false, ...extra } as PerformanceObserverInit)
      cleanups.push(() => po.disconnect())
      return true
    } catch {
      return false
    }
  }
  support.loaf = observe('long-animation-frame', es => es.forEach(e => h.loaf(e as unknown as LoafLike)))
  support.task = observe('longtask', es => es.forEach(e => h.longtask(e)))
  support.evt = observe('event', es => es.forEach(e => h.evt(e as unknown as EvtLike)), { durationThreshold: REC_SLOW_EVENT_MS })

  try {
    const mo = new MutationObserver(records => {
      let a = 0
      let r = 0
      let c = 0
      for (const m of records) {
        if (m.type === 'childList') {
          a += m.addedNodes.length
          r += m.removedNodes.length
        } else if (m.type === 'attributes') {
          c++
          const t = m.target as Element
          if (m.attributeName === 'class' && t.getAttribute?.('data-testid') === 'feedback-dock') h.suspend(t.classList.contains(SUSPENDED_CLASS))
        }
      }
      h.mutation(a, r, c)
    })
    mo.observe(document.body, { childList: true, subtree: true, attributes: true, attributeFilter: ['class', 'style'] })
    cleanups.push(() => mo.disconnect())
    support.mut = true
  } catch {
    support.mut = false
  }

  try {
    const dock = dockEl()
    const list = listEl()
    const ro = new ResizeObserver(entries => {
      for (const e of entries) h.resize(e.target === dock ? 'dock' : 'list', Math.round(e.contentRect.width), Math.round(e.contentRect.height))
    })
    if (dock) ro.observe(dock)
    if (list) ro.observe(list)
    cleanups.push(() => ro.disconnect())
    support.rsz = dock !== null || list !== null
  } catch {
    support.rsz = false
  }

  return {
    detach: () => {
      for (const fn of cleanups.splice(0)) {
        try {
          fn()
        } catch {
          // 摘不掉的个别监听器不影响其余
        }
      }
    },
    support,
  }
}

export function browserRecEnv(rt: DiagRuntime = diag): RecEnv {
  return {
    now: () => performance.now(),
    wall: () => Date.now(),
    raf: cb => window.requestAnimationFrame(cb),
    caf: id => window.cancelAnimationFrame(id),
    timeout: (cb, ms) => window.setTimeout(cb, ms),
    clear: id => window.clearTimeout(id),
    sample: () => {
      const vv = window.visualViewport
      return { ih: window.innerHeight, iw: window.innerWidth, vh: vv ? Math.round(vv.height) : -1, vt: vv ? Math.round(vv.offsetTop) : -1 }
    },
    screen: browserScreen,
    meta: browserMeta,
    context: sinceT => {
      const snap = rt.snapshot()
      return { flags: [...rt.flags], build: snap.build, path: snap.path, crumbs: snap.crumbs.filter(c => c.t >= sinceT) }
    },
    attach: browserAttach,
  }
}

/** 整个页面共用的录制器（只有诊断徽标会用到；没点开始之前不挂任何监听器）。 */
export const recorder: Recorder = createRecorder(browserRecEnv())
