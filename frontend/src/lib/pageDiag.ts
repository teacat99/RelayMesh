// 网页「诊断模式」（#290）——排查 Windows Edge 渲染进程崩溃（STATUS_BREAKPOINT）用的诊断设施。
// 用户复测稳定后决定保留（#5190），之后出问题还用它采集。将来真要拿掉，需要一起拿掉：本文件、components/DiagBadge.vue、各处 diag.on(…) / diag.crumb(…)、api 里的 diagApi，以及服务端的 /api/v1/diag/page-reports。
//
// 它做两件事：
// 1. 开关（灰度）：#287 / #288 一起上线之后，用户的 Edge 在打开 idcm-core 会话约 2 秒后渲染进程崩溃（#290），而退回这两项之前的版本不崩。
//    怀疑的几处新行为各配一个开关，起初默认全关 = 生产上已验证不崩的旧行为（现在的默认值见下面「默认值」一段）；用户在网址后加 ?rm_diag=tail 之类自己逐个打开测试，崩了就知道是哪一个。
//      tail      = tailbar + tailfill（#287 会话页末尾「有界前瞻」整套）
//      tailbar   = 窗口顶部「更早还有 N 条未展开」的细条（多出一个 DOM 节点，补齐完成时又被摘掉）
//      tailfill  = 有界前瞻的补齐逻辑（空闲补齐受限、只有向上滚才触发、钉锚点后更新基线）
//      ime       = 手机输入法弹起时输入区让位的守卫（#288；主指针不是触屏时本来就什么都不做）
//      trace     = 只记面包屑、不改行为
//      vv        = 软键盘弹起时只缩可视视口、不缩布局视口（viewport meta 追加 interactive-widget=resizes-visual，#296 / P2，见 lib/viewportMode.ts）。
//                  这不是 #290 的怀疑对象，所以不在 all 里：要用就单独写（?rm_diag=vv，或 all,vv）
//      jank      = 页面抖动取证（#305，见 lib/jank.ts / lib/jankRecorder.ts）：记浏览器报的每一次版面偏移（哪个元素、挪了多少像素、同时页面上增删了什么、
//                  离页面打开 / 路由切换过了多久），手动上报时附在报告的 jank 字段里。只记不改行为；同样不在 all 里（它与崩溃排查无关，还会挂 DOM 增删监听）。
//    写法：?rm_diag=tail,ime（也可以 all）；?rm_diag=off 清除。设置存在 localStorage，刷新、换页、重新打开都保留，页面右上角有个小徽标提醒当前开着什么。
//    ime / vv / trace 打开时，另外记「视口节奏」面包屑（软键盘弹起 / 收起时视口怎么变、逐帧还是一步、输入栏有没有被顶起，#296 / P0-4，见 lib/viewportRhythm.ts）。
//    默认值：所有设备默认打开 tail（末尾有界渲染 + 窗口顶部细条，不加任何参数也走）；主指针是手指（pointer: coarse）的设备另外默认打开 ime
//    （焦点在输入区之外时输入栏让位）。来历：触屏设备自 #296（用户 Q179 / Q180 = a）起默认 tail + ime；桌面（主指针是鼠标）起初一个默认开关都没有
//    （#290 的崩溃嫌疑期，行为与旧版相同），用户在两个重型会话里用「诊断版」录制验证后（#5339：帧间隔平稳、没有版面抖动、窗口内元素有界）
//    批准桌面也默认有界渲染（#317，用户 Q205 = a）。默认值只是「行为」，不是诊断模式：diag.active 仍只看显式写的开关
//    （没有徽标、没有面包屑、没有崩溃标记）；显式写的开关叠加在默认值之上（?rm_diag=trace = 默认行为 + trace，便于录到默认行为）；
//    同一族的显式开关（tail / tailbar / tailfill）接管这一族：?rm_diag=tailbar 只要细条、?rm_diag=tailfill 只要有界补齐，不会再被默认的 tail 补成整套（崩溃排查时拆开试用）；
//    ?rm_diag=off 把默认值也整体关掉（回到 #290 之前的旧行为），并且记成 off 存起来，之后不带参数的加载也保持关闭；
//    ?rm_diag=default 清掉存储里的设置、回到这台设备的默认（徽标上的「关闭诊断」用的就是它：关的是诊断，不顺带关掉默认的有界渲染）。
// 2. 面包屑（崩溃取证）：任何一个开关打开时，页面把「最近发生了什么」（补齐批次、滚动位置、JS 堆与 DOM 节点数、长任务、错误）
//    连同一个「页面还活着」的标记不停写进 localStorage。渲染进程崩溃时页面来不及做任何事，但已经写出去的 localStorage 在浏览器进程里，
//    所以下一次打开（同一标签页重新加载，或另开一个标签页）发现上一个实例留下的标记没有被正常退出（pagehide）清掉，就把面包屑整理成一份报告，
//    交给服务端留存（POST /api/v1/diag/page-reports；没登录 / 失败时留在本地，下次再试，徽标上也能直接复制）。
//
// 这里只放纯逻辑与可注入环境的运行时（测试里换成假的存储与时钟）；挂监听器的浏览器胶水在 installDiagBrowserHooks。

import type { JankReport } from './jank'

export type DiagFlag = 'tail' | 'tailbar' | 'tailfill' | 'ime' | 'trace' | 'vv' | 'jank'
export const DIAG_FLAGS: readonly DiagFlag[] = ['tail', 'tailbar', 'tailfill', 'ime', 'trace', 'vv', 'jank']
/**
 * all 展开成的集合：#290 的怀疑对象 + trace。
 * vv 是另一个实验（#296），改变的是视口行为；jank 是另一件事的取证（#305，页面抖动，见 lib/jank.ts），会在整个页面上挂 DOM 增删监听、
 * 与崩溃排查无关：两者都不能被「全开」顺带打开。
 */
export const ALL_FLAGS: readonly DiagFlag[] = DIAG_FLAGS.filter(f => f !== 'vv' && f !== 'jank')

/**
 * 所有设备默认打开的行为开关（触屏自 #296 起，用户 Q179 / Q180 = a；桌面自 #317 起，用户 Q205 = a）：
 *   tail = 末尾有界渲染 + 窗口顶部细条（把整条时间线一次画出来是 2～4 万个元素：手机上输入法 / 滚动卡到秒级，真机上报与实测见
 *          .cursor/planning/2026-10-30-296-height-perf-report.md；桌面上则是打开重型会话时整页重排与版面抖动，#5339 的两份录制对照）。
 * 不含 ime（手机输入法的事，见 TOUCH_EXTRA_FLAGS）、vv（不是 #290 的怀疑对象，也已实测无效）和 trace（诊断，不改行为）。
 */
export const DEFAULT_FLAGS: readonly DiagFlag[] = ['tail']

/**
 * 触屏设备（主指针是手指）在 DEFAULT_FLAGS 之外多带的默认行为开关（#296，用户 Q180 = a）：
 *   ime = 焦点在输入区之外的输入框（确认卡的备注框、搜索框……）时，软键盘弹起不把底部输入栏顶起（#288；主指针不是触屏时本来就什么都不做，所以桌面不带）。
 */
export const TOUCH_EXTRA_FLAGS: readonly DiagFlag[] = ['ime']

/** 触屏设备的默认开关全集 = DEFAULT_FLAGS + TOUCH_EXTRA_FLAGS（= tail + ime）。 */
export const TOUCH_DEFAULT_FLAGS: readonly DiagFlag[] = [...DEFAULT_FLAGS, ...TOUCH_EXTRA_FLAGS]

/** 有界渲染这一族：tail 是 tailbar + tailfill 的合写，显式写了其中任何一个就由显式开关接管这一族（见 defaultFlagsFor）。 */
const TAIL_FAMILY: readonly DiagFlag[] = ['tail', 'tailbar', 'tailfill']

export const DIAG_PARAM = 'rm_diag'
export const DIAG_STORAGE_KEY = 'rm_diag'
/** 存储里记「显式全关」用的值（每台设备都有默认开关，光清除存储等于重新用默认值，所以关要记下来）。 */
export const DIAG_OFF_VALUE = 'off'
const ALIVE_PREFIX = 'rm_diag_alive:'
const CRUMBS_PREFIX = 'rm_diag_crumbs:'
const PENDING_KEY = 'rm_diag_pending'
const TAB_KEY = 'rm_diag_tab'

/** 环形缓冲最多留多少条面包屑。 */
export const CRUMB_MAX = 160
/** 一份报告序列化后的字节上限（服务端 payload 上限是 128 KB，这里留余量）。 */
export const REPORT_MAX_BYTES = 100 * 1024
/** 最多在本地攒几份没发出去的报告。 */
export const PENDING_MAX = 3
/** 别的标签页留下的标记，心跳停了这么久才当作崩溃嫌疑（后台标签页的定时器会被浏览器节流到每分钟一次，所以取得宽）。 */
export const STALE_OTHER_TAB_MS = 180_000
/** 心跳间隔：更新标记里的时间戳、可见性与内存快照。 */
export const BEAT_MS = 5_000
/** 面包屑写盘的合并间隔（关键点用 now 立刻写）。 */
export const FLUSH_MS = 400

export interface DiagResolution {
  /** 显式写的开关（网址或存储里的）；不含默认值。 */
  flags: DiagFlag[]
  /** 需要写回存储的值：null = 不动；'' = 清除（回到设备默认）；其余 = 写入这个字符串（'off' = 显式全关）。 */
  persist: string | null
  /** 显式全关（?rm_diag=off，或存储里记着 off）：触屏设备的默认值也不要。 */
  off: boolean
}

/** 解析逗号分隔的开关串：大小写不敏感、去重、丢掉不认识的名字；all = ALL_FLAGS（不含 vv，要的话写 all,vv）。 */
export function parseDiagFlags(raw: string | null | undefined): DiagFlag[] {
  if (!raw) return []
  const out: DiagFlag[] = []
  const add = (f: DiagFlag) => {
    if (!out.includes(f)) out.push(f)
  }
  for (const part of raw.split(',')) {
    const name = part.trim().toLowerCase()
    if (name === 'all') ALL_FLAGS.forEach(add)
    else if ((DIAG_FLAGS as readonly string[]).includes(name)) add(name as DiagFlag)
  }
  return out
}

const OFF_WORDS: readonly string[] = ['', 'off', 'none', '0']
const RESET_WORDS: readonly string[] = ['default', 'auto', 'reset']

/**
 * 决定这一次页面加载生效的（显式）开关：网址里的 rm_diag 优先，没有就用存储里的（off = 显式全关；其余按开关串解析）。
 *   写开关（?rm_diag=tail,ime）= 写入存储；
 *   off / none / 0 / 空 = 显式全关（默认值也不要），存成 off；
 *   default / auto / reset = 清掉存储里的设置、回到这台设备的默认（桌面 tail，触屏 tail + ime）——徽标上的「关闭诊断」用它：
 *     关的是诊断，不该顺带把默认的有界渲染也永久关掉；
 *   写错了名字当没写，不动已有设置。
 * 网址参数在路由跳转（比如被重定向到登录页）时会丢，所以第一次读到就存下来。
 * 显式全关为什么要存成 off 而不是清除：每台设备都有默认开关（DEFAULT_FLAGS / TOUCH_DEFAULT_FLAGS），清除存储 = 回到默认值，
 * 用户明确关掉的东西不能下一次加载又悄悄回来。
 */
export function resolveDiagFlags(search: string, stored: string | null): DiagResolution {
  let q: URLSearchParams | null = null
  try {
    q = new URLSearchParams(search)
  } catch {
    q = null
  }
  if (q && q.has(DIAG_PARAM)) {
    const raw = (q.get(DIAG_PARAM) ?? '').trim().toLowerCase()
    if (OFF_WORDS.includes(raw)) return { flags: [], persist: DIAG_OFF_VALUE, off: true }
    if (RESET_WORDS.includes(raw)) return { flags: [], persist: '', off: false }
    const flags = parseDiagFlags(raw)
    if (flags.length > 0) return { flags, persist: flags.join(','), off: false }
  }
  if (stored !== null && stored.trim().toLowerCase() === DIAG_OFF_VALUE) return { flags: [], persist: null, off: true }
  return { flags: parseDiagFlags(stored), persist: null, off: false }
}

/**
 * 这台设备的默认行为开关：没有显式全关时，触屏（coarse）= TOUCH_DEFAULT_FLAGS，其余（桌面）= DEFAULT_FLAGS，再去掉显式写过的那些；显式全关 = 空。
 * 显式写的开关叠加在默认值之上，所以这里去掉已经显式写过的（报告里据此区分「用户写的」和「默认带的」）；
 * 有界渲染这一族（tail / tailbar / tailfill）例外：显式写了其中任何一个就接管整一族，默认的 tail 不再补上——
 * 否则崩溃排查时拆开试的 ?rm_diag=tailbar（只要细条）会被默认的 tail 补成整套，隔离不出是细条还是补齐逻辑。
 */
export function defaultFlagsFor(coarse: boolean, explicit: readonly DiagFlag[], off: boolean): DiagFlag[] {
  if (off) return []
  const familyTaken = explicit.some(e => TAIL_FAMILY.includes(e))
  return (coarse ? TOUCH_DEFAULT_FLAGS : DEFAULT_FLAGS).filter(f => !explicit.includes(f) && !(familyTaken && TAIL_FAMILY.includes(f)))
}

/** tail 是 tailbar + tailfill 的合写。 */
export function flagOn(flags: readonly DiagFlag[], name: DiagFlag): boolean {
  if (flags.includes(name)) return true
  return (name === 'tailbar' || name === 'tailfill') && flags.includes('tail')
}

/**
 * 设置 → 诊断里勾选开关之后的存法（和网址 ?rm_diag= 写的是同一个存储键，下一次加载页面时生效）：
 * 一个都没勾 = 清掉存储里的设置、回到这台设备的默认（等于 ?rm_diag=default，徽标上的「关闭诊断」也是它：关的是诊断，不顺带关掉默认的有界渲染）；
 * 其余按固定顺序去重后用逗号连起来写入。认不出的名字会被丢掉。返回实际写入的值（空串 = 已清除）。
 */
export function applyDiagSelection(local: StorageLike | null, selected: readonly string[]): string {
  const wanted = new Set(selected.map(s => s.trim().toLowerCase()))
  const flags = DIAG_FLAGS.filter(f => wanted.has(f))
  const value = flags.join(',')
  try {
    if (value === '') local?.removeItem(DIAG_STORAGE_KEY)
    else local?.setItem(DIAG_STORAGE_KEY, value)
  } catch {
    // 存储不可用（隐私模式等）：写不进去就当没写，调用方通过重新读取来确认
  }
  return value
}

/** 浏览器的 Crash Report API（window.crashReport，Chromium ≥ 一定版本才有）：渲染进程崩溃时，浏览器会把这里最后一次写入的键值对附在崩溃通知里。 */
export interface CrashReportApiLike {
  initialize?: (length: number) => Promise<unknown> | unknown
  set?: (key: string, value: string) => void
}

/** 崩溃现场的键值对在浏览器侧占的字节数（规范上限 5 MB；这里只放几个短键值，2 KB 够了）。 */
export const CRASH_CONTEXT_BYTES = 2048

export interface CrashContext {
  /** 这个浏览器有没有 Crash Report API（探测一次，之后不变）。 */
  readonly available: boolean
  /** 把一组键值对写进去（心跳里调用）；还没初始化完就先攒着，初始化完补写；任何失败都吞掉，诊断不能反过来拖垮页面。 */
  sync(values: Record<string, string | number | boolean | undefined>): void
}

/**
 * 崩溃现场（#290）：诊断模式开着时，每次心跳把当前路径、可见性、开关、JS 堆、DOM 节点数写给浏览器；
 * 万一渲染进程内存不足 / 无响应 / 崩溃，浏览器自报的崩溃通知里就带着最后一次写入的值（服务端存在 payload.crash_report_api 里）。
 * 没有 Crash Report API 的浏览器什么都不做（available = false）。
 */
export function createCrashContext(getApi: () => CrashReportApiLike | undefined | null): CrashContext {
  const api = safe(getApi, undefined)
  const available = !!api && typeof api.initialize === 'function' && typeof api.set === 'function'
  let ready = false
  let failed = false
  let started = false
  let latest: Record<string, string> = {}

  function write() {
    if (!ready || failed || !api?.set) return
    for (const [k, v] of Object.entries(latest)) {
      try {
        api.set(k, v)
      } catch {
        failed = true // 写失败一次就停：不反复刷浏览器的异常
        return
      }
    }
  }

  return {
    available,
    sync(values) {
      if (!available || failed) return
      const next: Record<string, string> = {}
      for (const [k, v] of Object.entries(values)) {
        if (v !== undefined) next[k] = String(v).slice(0, 200)
      }
      latest = next
      if (!started) {
        started = true
        try {
          Promise.resolve(api?.initialize?.(CRASH_CONTEXT_BYTES)).then(
            () => {
              ready = true
              write()
            },
            () => {
              failed = true
            },
          )
        } catch {
          failed = true
        }
        return
      }
      write()
    },
  }
}

export interface Crumb {
  /** 页面加载起的毫秒数（performance.now，取整）。 */
  t: number
  k: string
  d?: Record<string, number | string | boolean>
}

export function pushCrumb(ring: Crumb[], c: Crumb, max: number = CRUMB_MAX): void {
  ring.push(c)
  if (ring.length > max) ring.splice(0, ring.length - max)
}

export interface MemSnap {
  /** JS 堆已用（MB）。 */
  heap?: number
  /** JS 堆上限（MB）。 */
  limit?: number
  /** DOM 元素个数。 */
  nodes?: number
}

export interface DiagReportEnv {
  dpr?: number
  w?: number
  h?: number
  cores?: number
  devmem?: number
  coarse?: boolean
}

/** 页面还活着的标记：每个标签页一份，正常退出（pagehide）时删掉；留在存储里 = 上一个实例没有走完正常退出。 */
export interface DiagMarker {
  v: 1
  tab: string
  inst: string
  /** 这个实例的页面开始加载的墙钟时间（毫秒）。面包屑的 t 加上它就是绝对时间。 */
  t0: number
  /** 最近一次心跳的墙钟时间。 */
  hb: number
  /** 生效的开关（显式写的 + 默认带的）：报告里看到的就是页面这一次真正按什么行为在跑。 */
  flags: DiagFlag[]
  /** 其中不是用户写的、而是默认带的那些（触屏 #296，桌面 #317）；没有就不写这个字段。 */
  dflags?: DiagFlag[]
  path: string
  vis: string
  mem?: MemSnap
  build?: string
}

export type DiagReportReason = 'same-tab' | 'other-tab' | 'manual'

/** 手动上报时附带的、只在页面内存里的额外记录（崩溃嫌疑报告是下一次加载才整理的，带不上它们）。 */
export interface DiagReportExtra {
  /** 页面抖动记录（#305，开关 jank；见 lib/jank.ts）。 */
  jank?: JankReport
}

export type DiagExtraName = keyof DiagReportExtra

export interface DiagReportPayload extends DiagReportExtra {
  v: 1
  reason: DiagReportReason
  tab: string
  build: string
  flags: DiagFlag[]
  /** 其中由默认带的开关（触屏 #296，桌面 #317）；没有就不带这个字段。 */
  dflags?: DiagFlag[]
  path: string
  started_at: string
  last_beat_at: string
  detected_at: string
  /** 从页面开始加载到最后一次心跳，大约活了多少秒。 */
  alive_sec: number
  last_vis: string
  mem?: MemSnap
  env: DiagReportEnv
  crumbs: Crumb[]
}

export interface PendingReport {
  id: string
  created: number
  payload: DiagReportPayload
}

const iso = (ms: number) => new Date(ms).toISOString()

/** 序列化后的字节数（UTF-8）。 */
export function byteLength(s: string): number {
  if (typeof TextEncoder !== 'undefined') return new TextEncoder().encode(s).length
  return s.length * 3
}

/** 报告太大就从最旧的面包屑开始丢，直到不超过上限（最近的才是崩溃前一刻）。 */
export function trimReportToBytes(r: DiagReportPayload, maxBytes: number = REPORT_MAX_BYTES): DiagReportPayload {
  let crumbs = r.crumbs
  let out = r
  while (crumbs.length > 0 && byteLength(JSON.stringify(out)) > maxBytes) {
    crumbs = crumbs.slice(Math.max(1, Math.ceil(crumbs.length / 10)))
    out = { ...r, crumbs }
  }
  return out
}

export function buildReport(
  marker: DiagMarker,
  crumbs: Crumb[],
  reason: DiagReportReason,
  detectedAt: number,
  env: DiagReportEnv,
  extra: DiagReportExtra = {},
): DiagReportPayload {
  // extra 先并进去再裁：额外记录占的体积要算在上限里，超了裁的是最旧的面包屑，不是额外记录本身
  return trimReportToBytes({
    ...extra,
    v: 1,
    reason,
    tab: marker.tab,
    build: marker.build ?? '',
    flags: marker.flags,
    ...(marker.dflags && marker.dflags.length > 0 ? { dflags: marker.dflags } : {}),
    path: marker.path,
    started_at: iso(marker.t0),
    last_beat_at: iso(marker.hb),
    detected_at: iso(detectedAt),
    alive_sec: Math.max(0, Math.round((marker.hb - marker.t0) / 100) / 10),
    last_vis: marker.vis,
    mem: marker.mem,
    env,
    crumbs,
  })
}

/** 别的标签页留下的标记：心跳停了很久才算（同一个标签页重新加载留下的标记不看新旧：崩溃后马上点「重新加载」是最常见的路径）。 */
export function isStaleOtherTab(m: DiagMarker, now: number, staleMs: number = STALE_OTHER_TAB_MS): boolean {
  return now - m.hb > staleMs
}

// ---- 可注入环境的运行时 ----

export interface StorageLike {
  readonly length: number
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem(key: string): void
  key(index: number): string | null
}

export interface DiagEnv {
  /** 地址栏的 ?… 部分。 */
  search: string
  local: StorageLike | null
  session: StorageLike | null
  /** 墙钟（毫秒）。 */
  now: () => number
  /** 页面加载起的毫秒数（performance.now）。 */
  perf: () => number
  /** 当前路径（不含查询串）。 */
  path: () => string
  /** document.visibilityState。 */
  vis: () => string
  mem: (withNodes: boolean) => MemSnap
  env: () => DiagReportEnv
  /** 主指针是不是触屏（pointer: coarse）。没有就当不是——触屏才多带的默认开关（TOUCH_EXTRA_FLAGS = ime）只在这里返回 true 时才生效。 */
  coarse?: () => boolean
  build: () => string
  /** 短随机串（标签页 / 实例 / 报告的编号）。 */
  rand: () => string
}

export interface DiagRuntime {
  /** 显式写的开关（网址或存储里的）。徽标显示的、active 依据的都是它；不含默认值。 */
  readonly flags: readonly DiagFlag[]
  /** 这台设备默认带的开关里没被显式写过的那些（触屏 #296，桌面 #317）；显式全关时为空。 */
  readonly defaulted: readonly DiagFlag[]
  /** 真正生效的开关 = 显式的 + 默认带的。 */
  readonly effective: readonly DiagFlag[]
  /** 显式写的开关里有任何一个 = 诊断模式开着（记面包屑、显示徽标）。只靠默认值不算：默认值是行为，不是诊断。 */
  readonly active: boolean
  /** 这个行为开关此刻是否生效（显式的或默认带的）。 */
  on(flag: DiagFlag): boolean
  /** 追加一条面包屑；没开诊断时什么都不做。now = 立刻写进本地存储（可能是崩溃前的最后一条），否则合并一小会儿再写。 */
  crumb(k: string, d?: Crumb['d'], now?: boolean): void
  /** 当前的内存快照（拍平成面包屑可用的数字）。 */
  mem(withNodes?: boolean): Record<string, number>
  /** 开始守护：读出上一个实例留下的标记（崩溃嫌疑）、写下这个实例的标记。可重复调用。 */
  start(): void
  /** 心跳：刷新标记里的时间 / 可见性 / 内存；返回这次量到的内存快照（拍平的数字，没开诊断时是空对象），好让调用方复用、不必再量一遍 DOM 节点数。 */
  beat(): Record<string, number>
  /** 把缓冲写进本地存储。 */
  flush(): void
  /** 正常退出（pagehide）：撤掉标记与面包屑。 */
  stop(): void
  /** 从往返缓存恢复（pageshow persisted）：重新写下标记与面包屑。 */
  resume(): void
  /** 还没发给服务端的报告（上一个实例崩溃留下的）。 */
  pending(): PendingReport[]
  /** 报告已交给服务端（或用户不要了）：从本地撤掉。 */
  settle(id: string): void
  /** 当前实例此刻的快照（手动上报 / 复制用）；带上 setExtra 登记过的额外记录。 */
  snapshot(): DiagReportPayload
  /**
   * 登记 / 撤掉一份「手动上报时附带」的额外记录（只在页面内存里的东西，比如抖动记录）：提供者在每次 snapshot 时被调用；
   * 它抛错或返回 null 就当没有这份记录。
   */
  setExtra<K extends DiagExtraName>(name: K, provider: (() => DiagReportExtra[K] | null) | null): void
  readonly tabId: string
}

function safe<T>(fn: () => T, fallback: T): T {
  try {
    return fn()
  } catch {
    return fallback
  }
}

export function createDiagRuntime(env: DiagEnv): DiagRuntime {
  const storedFlags = safe(() => env.local?.getItem(DIAG_STORAGE_KEY) ?? null, null)
  const resolved = resolveDiagFlags(env.search, storedFlags)
  if (resolved.persist !== null) {
    safe(() => {
      if (resolved.persist === '') env.local?.removeItem(DIAG_STORAGE_KEY)
      else env.local?.setItem(DIAG_STORAGE_KEY, resolved.persist as string)
    }, undefined)
  }
  const flags: readonly DiagFlag[] = resolved.flags
  // 默认值（触屏 #296，桌面 #317）：只影响 on() 与报告里的 flags / dflags；active 仍只看显式写的开关，所以默认的页面（手机与桌面）没有徽标、没有面包屑、没有崩溃标记
  const defaulted: readonly DiagFlag[] = defaultFlagsFor(
    safe(() => env.coarse?.() === true, false),
    flags,
    resolved.off,
  )
  const effective: readonly DiagFlag[] = [...flags, ...defaulted]
  const active = flags.length > 0

  const ring: Crumb[] = []
  /** setExtra 登记的「手动上报时附带」的提供者。 */
  const extraProviders: { [K in DiagExtraName]?: () => DiagReportExtra[K] | null } = {}
  let started = false
  let stopped = false
  let tab = ''
  let inst = ''
  let t0 = 0
  let lastMem: MemSnap | undefined
  let pendingList: PendingReport[] = []
  let flushTimer: ReturnType<typeof setTimeout> | null = null

  const aliveKey = () => ALIVE_PREFIX + tab
  const crumbsKey = () => CRUMBS_PREFIX + tab

  function readJSON<T>(key: string, storage: StorageLike | null = env.local): T | null {
    return safe(() => {
      const raw = storage?.getItem(key)
      return raw ? (JSON.parse(raw) as T) : null
    }, null)
  }
  function writeJSON(key: string, value: unknown) {
    safe(() => env.local?.setItem(key, JSON.stringify(value)), undefined)
  }
  function removeKey(key: string) {
    safe(() => env.local?.removeItem(key), undefined)
  }
  function keysWithPrefix(prefix: string): string[] {
    return safe(() => {
      const out: string[] = []
      const n = env.local?.length ?? 0
      for (let i = 0; i < n; i++) {
        const k = env.local?.key(i)
        if (k && k.startsWith(prefix)) out.push(k)
      }
      return out
    }, [] as string[])
  }

  function loadPending() {
    const list = readJSON<PendingReport[]>(PENDING_KEY)
    pendingList = Array.isArray(list) ? list.filter(p => p && typeof p.id === 'string' && p.payload) : []
  }
  function savePending() {
    if (pendingList.length === 0) removeKey(PENDING_KEY)
    else writeJSON(PENDING_KEY, pendingList)
  }

  function marker(): DiagMarker {
    const m: DiagMarker = {
      v: 1,
      tab,
      inst,
      t0,
      hb: env.now(),
      flags: [...effective],
      ...(defaulted.length > 0 ? { dflags: [...defaulted] } : {}),
      path: env.path(),
      vis: env.vis(),
      build: env.build(),
    }
    if (lastMem) m.mem = lastMem
    return m
  }

  function captureCrash(m: DiagMarker, reason: DiagReportReason) {
    const crumbs = readJSON<Crumb[]>(CRUMBS_PREFIX + m.tab) ?? []
    const payload = buildReport(m, Array.isArray(crumbs) ? crumbs : [], reason, env.now(), safe(() => env.env(), {}))
    pendingList.push({ id: env.rand(), created: env.now(), payload })
    if (pendingList.length > PENDING_MAX) pendingList = pendingList.slice(pendingList.length - PENDING_MAX)
    removeKey(ALIVE_PREFIX + m.tab)
    removeKey(CRUMBS_PREFIX + m.tab)
  }

  function readTab(): string {
    const existing = safe(() => env.session?.getItem(TAB_KEY) ?? null, null)
    if (existing) return existing
    const id = 't' + env.rand()
    safe(() => env.session?.setItem(TAB_KEY, id), undefined)
    return id
  }

  function flush() {
    if (!active || !started || stopped) return
    if (flushTimer) {
      clearTimeout(flushTimer)
      flushTimer = null
    }
    writeJSON(crumbsKey(), ring)
  }

  function scheduleFlush() {
    if (flushTimer || !active || !started || stopped) return
    flushTimer = setTimeout(() => {
      flushTimer = null
      flush()
    }, FLUSH_MS)
  }

  function memFlat(withNodes = false): Record<string, number> {
    const m = safe(() => env.mem(withNodes), {} as MemSnap)
    lastMem = { ...lastMem, ...m }
    const out: Record<string, number> = {}
    if (m.heap !== undefined) out.heap = m.heap
    if (m.nodes !== undefined) out.nodes = m.nodes
    return out
  }

  const rt: DiagRuntime = {
    flags,
    defaulted,
    effective,
    active,
    on: (f: DiagFlag) => flagOn(effective, f),
    get tabId() {
      return tab
    },
    crumb(k, d, now = false) {
      if (!active || !started || stopped) return
      pushCrumb(ring, d ? { t: Math.round(env.perf()), k, d } : { t: Math.round(env.perf()), k })
      if (now) flush()
      else scheduleFlush()
    },
    mem: memFlat,
    start() {
      // 上一个实例留下的报告不管诊断开没开都要能取到（用户可能崩溃后顺手关掉了诊断）
      if (started) return
      loadPending()
      if (!active) {
        savePending()
        return
      }
      started = true
      safe(() => {
        tab = readTab()
        inst = env.rand()
        const own = readJSON<DiagMarker>(ALIVE_PREFIX + tab)
        if (own && own.v === 1) captureCrash(own, 'same-tab')
        else if (own) removeKey(ALIVE_PREFIX + tab)
        for (const key of keysWithPrefix(ALIVE_PREFIX)) {
          if (key === ALIVE_PREFIX + tab) continue
          const m = readJSON<DiagMarker>(key)
          if (!m || m.v !== 1) {
            removeKey(key)
            continue
          }
          if (isStaleOtherTab(m, env.now())) captureCrash(m, 'other-tab')
        }
        // 标记已不在的孤儿面包屑：清掉
        for (const key of keysWithPrefix(CRUMBS_PREFIX)) {
          if (key !== crumbsKey() && !readJSON<DiagMarker>(ALIVE_PREFIX + key.slice(CRUMBS_PREFIX.length))) removeKey(key)
        }
        savePending()
        t0 = env.now() - Math.round(env.perf())
        memFlat(true)
        writeJSON(aliveKey(), marker())
        writeJSON(crumbsKey(), ring)
      }, undefined)
      rt.crumb('start', { flags: flags.join(','), tab, path: env.path() }, true)
    },
    beat() {
      if (!active || !started || stopped) return {}
      const flat = memFlat(true)
      writeJSON(aliveKey(), marker())
      return flat
    },
    flush,
    stop() {
      if (!active || !started || stopped) return
      stopped = true
      if (flushTimer) {
        clearTimeout(flushTimer)
        flushTimer = null
      }
      // 只撤自己写的标记：同一个标签页被「复制标签页」时两个实例共用标签页编号
      const m = readJSON<DiagMarker>(aliveKey())
      if (!m || m.inst === inst) {
        removeKey(aliveKey())
        removeKey(crumbsKey())
      }
    },
    resume() {
      if (!active || !started || !stopped) return
      stopped = false
      memFlat(true)
      writeJSON(aliveKey(), marker())
      writeJSON(crumbsKey(), ring)
    },
    pending: () => pendingList.slice(),
    settle(id) {
      pendingList = pendingList.filter(p => p.id !== id)
      savePending()
    },
    snapshot() {
      const extra: DiagReportExtra = {}
      for (const name of Object.keys(extraProviders) as DiagExtraName[]) {
        const provider = extraProviders[name]
        const value = provider ? safe(provider, null) : null
        if (value) Object.assign(extra, { [name]: value })
      }
      return buildReport(marker(), ring.slice(), 'manual', env.now(), safe(() => env.env(), {}), extra)
    },
    setExtra(name, provider) {
      if (provider) extraProviders[name] = provider as () => DiagReportExtra[DiagExtraName] | null
      else delete extraProviders[name]
    },
  }
  return rt
}

// ---- 浏览器里的实例与监听器 ----

function randomToken(): string {
  return Math.random().toString(36).slice(2, 8) + Date.now().toString(36).slice(-4)
}

export function browserEnv(): DiagEnv {
  const hasWindow = typeof window !== 'undefined'
  const pick = (get: () => Storage): StorageLike | null => safe(get, null as Storage | null)
  return {
    search: hasWindow ? window.location.search : '',
    local: hasWindow ? pick(() => window.localStorage) : null,
    session: hasWindow ? pick(() => window.sessionStorage) : null,
    now: () => Date.now(),
    perf: () => (typeof performance !== 'undefined' ? performance.now() : 0),
    path: () => (hasWindow ? window.location.pathname : ''),
    vis: () => (typeof document !== 'undefined' ? document.visibilityState : ''),
    mem: withNodes => {
      const m: MemSnap = {}
      safe(() => {
        const pm = (performance as unknown as { memory?: { usedJSHeapSize: number; jsHeapSizeLimit: number } }).memory
        if (pm) {
          m.heap = Math.round(pm.usedJSHeapSize / 1048576)
          m.limit = Math.round(pm.jsHeapSizeLimit / 1048576)
        }
        if (withNodes) m.nodes = document.getElementsByTagName('*').length
      }, undefined)
      return m
    },
    env: () => {
      const e: DiagReportEnv = {}
      safe(() => {
        e.dpr = window.devicePixelRatio
        e.w = window.innerWidth
        e.h = window.innerHeight
        e.cores = navigator.hardwareConcurrency
        e.devmem = (navigator as unknown as { deviceMemory?: number }).deviceMemory
        e.coarse = window.matchMedia?.('(pointer: coarse)').matches === true
      }, undefined)
      return e
    },
    // 页面脚本的文件名里带内容哈希：能对上是哪一次构建
    coarse: () => hasWindow && window.matchMedia?.('(pointer: coarse)').matches === true,
    build: () =>
      safe(() => {
        const s = document.querySelector('script[type="module"][src*="assets/"]') as HTMLScriptElement | null
        return s ? (s.getAttribute('src') ?? '').split('/').pop() ?? '' : ''
      }, ''),
    rand: randomToken,
  }
}

/** 整个页面共用的诊断运行时：模块加载时就按地址栏 / 存储解析好开关（路由跳转会丢掉地址栏参数，所以越早读越好）。 */
export const diag: DiagRuntime = createDiagRuntime(browserEnv())

let hooksInstalled = false

/** 开始守护并挂上浏览器监听器：心跳、页面退出、往返缓存恢复、可见性、错误、长任务。没开诊断时什么都不做。 */
export function installDiagBrowserHooks(rt: DiagRuntime = diag): void {
  rt.start()
  if (!rt.active || hooksInstalled || typeof window === 'undefined') return
  hooksInstalled = true
  // 浏览器自报崩溃的「现场」（#290）：每次心跳把路径、可见性、开关、堆与节点数写给浏览器，崩溃通知里会带着最后一次的值
  const crashCtx = createCrashContext(() => (window as unknown as { crashReport?: CrashReportApiLike }).crashReport)
  const beatAndSync = () => {
    const mem = rt.beat()
    crashCtx.sync({
      path: window.location.pathname,
      vis: document.visibilityState,
      flags: rt.effective.join(','),
      alive: Math.round(performance.now() / 1000),
      heap: mem.heap,
      nodes: mem.nodes,
    })
  }
  window.setInterval(beatAndSync, BEAT_MS)
  beatAndSync()
  window.addEventListener('pagehide', e => {
    rt.crumb('pagehide', { persisted: e.persisted === true }, true)
    rt.stop()
  })
  window.addEventListener('pageshow', e => {
    if (e.persisted) {
      rt.resume()
      rt.crumb('pageshow', { persisted: true }, true)
    }
  })
  document.addEventListener('visibilitychange', () => rt.crumb('vis', { v: document.visibilityState }, true))
  window.addEventListener('error', e => rt.crumb('err', { m: String(e.message ?? '').slice(0, 120) }, true))
  window.addEventListener('unhandledrejection', e => {
    const r = e.reason as { message?: unknown } | string | undefined
    rt.crumb('rej', { m: String(typeof r === 'string' ? r : (r?.message ?? '')).slice(0, 120) }, true)
  })
  try {
    // Chrome 把超过 50 ms 的主线程任务报成 longtask；只记 150 ms 以上的，免得把有用的面包屑挤出环形缓冲
    const po = new PerformanceObserver(list => {
      for (const entry of list.getEntries()) {
        if (entry.duration >= 150) rt.crumb('lt', { dur: Math.round(entry.duration), at: Math.round(entry.startTime) })
      }
    })
    po.observe({ type: 'longtask', buffered: true } as PerformanceObserverInit)
  } catch {
    // 不支持 longtask 的浏览器：没有这一类面包屑，其余照常
  }
}
