// 设置 → 诊断（#290）的纯逻辑：开关的预设与勾选、这个浏览器的环境信息、浏览器自报崩溃能不能工作的判断、上报条目的摘要。
// 和 lib/pageDiag.ts、DiagBadge.vue 同属排查页面崩溃 / 抖动的诊断设施：用户复测稳定后决定保留（#5190），之后出问题还用它采集。
// 界面在 components/settings/DiagnosticsSettings.vue；这里不碰 DOM、不发请求，便于单元测试。

import { jankHeadline, parseJankReport } from './jank'
import { ALL_FLAGS, DIAG_FLAGS, type DiagFlag } from './pageDiag'

export interface FlagChoice {
  flag: DiagFlag
  label: string
  help: string
  /** 放进「高级」折叠区的（tail 已经包含它们，一般不用单独选）。 */
  advanced?: boolean
}

/** 设置页里能勾的开关。说明用大白话：用户不需要知道 #287 / #288 是什么。 */
export const FLAG_CHOICES: readonly FlagChoice[] = [
  {
    flag: 'trace',
    label: '只记录（trace）',
    help: '后台记下最近发生的事：补齐批次、滚动位置、JS 堆与 DOM 节点数、长任务、错误。不改变任何页面行为；万一崩溃，重新打开页面后自动上报。',
  },
  {
    flag: 'tail',
    label: '会话页末尾有界渲染（tail）',
    help: '长会话只渲染最近一段，向上滚时再补齐。桌面和手机默认都是开着的，不用勾；勾上只是把它写成「诊断开关」，页面会开始记录并显示徽标。想回到旧的整段渲染，地址栏加 ?rm_diag=off。',
  },
  {
    flag: 'ime',
    label: '输入法让位守卫（ime）',
    help: '手机软键盘弹起时，输入区之外的输入框不把底部输入栏顶起。只对触屏设备有效；同时记「视口节奏」。',
  },
  {
    flag: 'vv',
    label: '软键盘只缩可视视口（vv）',
    help: '键盘弹起时页面整体上抬而不是被挤压（一个已实测无效的实验，不属于崩溃嫌疑；不在「全部怀疑项」里）。',
  },
  {
    flag: 'jank',
    label: '页面抖动记录（jank）',
    help: '记下页面上每一次「内容被推着挪位」：哪个元素、挪了多少像素、同时页面上增删了什么、离打开页面过了多久。只记不改行为；打开会话页等十来秒，再在左下角徽标里上报。不在「全部怀疑项」里。',
  },
  { flag: 'tailbar', label: '窗口顶部「更早还有 N 条」细条（tailbar）', help: '多出一个 DOM 节点，补齐完成时摘掉。', advanced: true },
  { flag: 'tailfill', label: '有界渲染的补齐逻辑（tailfill）', help: '空闲补齐受限、只有向上滚才触发、钉锚点后更新基线。', advanced: true },
]

export type DiagPresetId = 'record' | 'jank' | 'suspects' | 'clear'

export interface DiagPreset {
  id: DiagPresetId
  label: string
  hint: string
  flags: readonly DiagFlag[]
}

export const DIAG_PRESETS: readonly DiagPreset[] = [
  { id: 'record', label: '只记录', hint: '先用这个：不改行为，只留证据', flags: ['trace'] },
  { id: 'jank', label: '抖动排查', hint: '页面内容会抖时用：记每一次版面偏移 + 面包屑，不改行为', flags: ['trace', 'jank'] },
  { id: 'suspects', label: '全部怀疑项 + 记录', hint: '把怀疑的新行为都打开，用来复现崩溃', flags: ALL_FLAGS },
  { id: 'clear', label: '全部取消', hint: '回到这台设备的默认', flags: [] },
]

/** 按固定顺序排好（和 DIAG_FLAGS 一致），去重、丢掉不认识的。 */
export function normalizeSelection(selected: readonly string[]): DiagFlag[] {
  const wanted = new Set(selected.map(s => s.trim().toLowerCase()))
  return DIAG_FLAGS.filter(f => wanted.has(f))
}

/** 勾上 / 取消一个开关，返回新的选择（不改入参）。 */
export function toggleFlag(selected: readonly DiagFlag[], flag: DiagFlag, on: boolean): DiagFlag[] {
  const set = new Set<string>(selected)
  if (on) set.add(flag)
  else set.delete(flag)
  return normalizeSelection([...set])
}

/** 两个选择是不是同一组开关（顺序无关）。 */
export function sameSelection(a: readonly string[], b: readonly string[]): boolean {
  const x = normalizeSelection(a)
  const y = normalizeSelection(b)
  return x.length === y.length && x.every((f, i) => f === y[i])
}

/** 当前选择恰好是哪个预设（都不是返回 null）。 */
export function presetMatching(selected: readonly string[]): DiagPresetId | null {
  for (const p of DIAG_PRESETS) if (sameSelection(selected, p.flags)) return p.id
  return null
}

export interface CurrentDiagInput {
  /** 显式写的开关（网址或存储里的）。 */
  flags: readonly DiagFlag[]
  /** 这台设备默认带的、没被显式写过的开关（桌面 tail，触屏 tail + ime；显式全关时为空）。 */
  defaulted: readonly DiagFlag[]
  active: boolean
}

/** 一句话说清这个页面此刻的诊断状态。 */
export function describeCurrent(c: CurrentDiagInput): { on: boolean; text: string } {
  if (c.active) {
    const base = `诊断记录已开启：${c.flags.join('、')}`
    return { on: true, text: c.defaulted.length > 0 ? `${base}（这台设备默认还带着 ${c.defaulted.join('、')}）` : base }
  }
  if (c.defaulted.length > 0) {
    return { on: false, text: `诊断记录没有开启。这台设备默认带着 ${c.defaulted.join('、')}：那是页面行为，不是诊断。` }
  }
  return { on: false, text: '诊断记录没有开启，默认的有界渲染也被显式关掉了（地址栏加 ?rm_diag=default 可恢复这台设备的默认）。' }
}

// ---- 环境信息 ----

export interface DiagEnvInfo {
  ua: string
  platform: string
  language: string
  /** 页面是否运行在安全上下文里（https 或 localhost）；Crash Report API（window.crashReport）要求它。 */
  secure: boolean
  /**
   * 页面是不是 https。浏览器只在 https 页面上投递崩溃自报：实测 Chrome 148 在 http://127.0.0.1 上连 CSP 违规这类最普通的报告都不发，
   * 换成 https（自签名证书也行）立刻就发；所以判断「能不能自报」看的是这一项，不是 secure。
   */
  https: boolean
  origin: string
  reportingApi: boolean
  crashReportApi: boolean
  viewport: string
  screen: string
  cores: number | null
  deviceMemoryGB: number | null
  coarse: boolean
  heapMB: number | null
  heapLimitMB: number | null
  nodes: number
  build: string
  storageOk: boolean
}

/** collectDiagEnvInfo 需要的浏览器对象（测试里换成假的）。 */
export interface EnvSource {
  navigator?: { userAgent?: string; platform?: string; language?: string; hardwareConcurrency?: number; deviceMemory?: number }
  location?: { origin?: string; protocol?: string }
  isSecureContext?: boolean
  innerWidth?: number
  innerHeight?: number
  devicePixelRatio?: number
  screen?: { width?: number; height?: number }
  matchMedia?: (q: string) => { matches: boolean }
  performance?: { memory?: { usedJSHeapSize?: number; jsHeapSizeLimit?: number } }
  ReportingObserver?: unknown
  crashReport?: unknown
  localStorage?: { setItem(k: string, v: string): void; removeItem(k: string): void }
  document?: { getElementsByTagName(n: string): { length: number }; querySelector(s: string): { getAttribute(n: string): string | null } | null }
}

const mb = (n: number | undefined) => (typeof n === 'number' && Number.isFinite(n) ? Math.round(n / 1048576) : null)

export function collectDiagEnvInfo(w: EnvSource): DiagEnvInfo {
  const nav = w.navigator ?? {}
  let storageOk = false
  try {
    w.localStorage?.setItem('rm_diag_probe', '1')
    w.localStorage?.removeItem('rm_diag_probe')
    storageOk = !!w.localStorage
  } catch {
    storageOk = false
  }
  let nodes = 0
  try {
    nodes = w.document?.getElementsByTagName('*').length ?? 0
  } catch {
    nodes = 0
  }
  let build = ''
  try {
    const s = w.document?.querySelector('script[type="module"][src*="assets/"]')
    build = s ? (s.getAttribute('src') ?? '').split('/').pop() ?? '' : ''
  } catch {
    build = ''
  }
  let coarse = false
  try {
    coarse = w.matchMedia?.('(pointer: coarse)').matches === true
  } catch {
    coarse = false
  }
  const dpr = w.devicePixelRatio ?? 1
  const mem = w.performance?.memory
  return {
    ua: nav.userAgent ?? '',
    platform: nav.platform ?? '',
    language: nav.language ?? '',
    secure: w.isSecureContext === true,
    https: w.location?.protocol === 'https:',
    origin: w.location?.origin ?? '',
    reportingApi: typeof w.ReportingObserver === 'function',
    crashReportApi: !!w.crashReport && typeof (w.crashReport as { set?: unknown }).set === 'function',
    viewport: `${w.innerWidth ?? 0}×${w.innerHeight ?? 0} @${dpr}x`,
    screen: `${w.screen?.width ?? 0}×${w.screen?.height ?? 0}`,
    cores: typeof nav.hardwareConcurrency === 'number' ? nav.hardwareConcurrency : null,
    deviceMemoryGB: typeof nav.deviceMemory === 'number' ? nav.deviceMemory : null,
    coarse,
    heapMB: mb(mem?.usedJSHeapSize),
    heapLimitMB: mb(mem?.jsHeapSizeLimit),
    nodes,
    build,
    storageOk,
  }
}

export interface EnvRow {
  key: string
  label: string
  value: string
}

/** 环境信息整理成「名称：值」的行（面板显示与复制共用）。 */
export function envRows(e: DiagEnvInfo): EnvRow[] {
  const yn = (b: boolean) => (b ? '是' : '否')
  return [
    { key: 'ua', label: '浏览器', value: e.ua || '读不出' },
    { key: 'platform', label: '系统 / 语言', value: `${e.platform || '?'} / ${e.language || '?'}` },
    { key: 'https', label: 'https 页面（浏览器只在 https 页面上投递崩溃自报）', value: yn(e.https) },
    { key: 'secure', label: '安全上下文（https 或 localhost）', value: yn(e.secure) },
    { key: 'reporting', label: '支持浏览器自报（Reporting API）', value: yn(e.reportingApi) },
    { key: 'crashctx', label: '支持崩溃现场（Crash Report API）', value: yn(e.crashReportApi) },
    { key: 'viewport', label: '窗口 / 屏幕', value: `${e.viewport}；屏幕 ${e.screen}；${e.coarse ? '主指针是手指' : '主指针是鼠标'}` },
    { key: 'hw', label: '处理器核数 / 设备内存', value: `${e.cores ?? '读不出'} 核 / ${e.deviceMemoryGB !== null ? e.deviceMemoryGB + ' GB（浏览器取整后的参考值）' : '读不出'}` },
    { key: 'heap', label: 'JS 堆（已用 / 上限）', value: e.heapMB !== null ? `${e.heapMB} MB / ${e.heapLimitMB ?? '?'} MB` : '这个浏览器不提供' },
    { key: 'nodes', label: '页面 DOM 元素个数', value: String(e.nodes) },
    { key: 'build', label: '页面构建', value: e.build || '读不出' },
    { key: 'storage', label: '本地存储可用', value: yn(e.storageOk) },
  ]
}

// ---- 浏览器自报崩溃：能不能工作 ----

export type CrashReportTone = 'ok' | 'warn' | 'off'

/**
 * 综合判断「浏览器自报崩溃」现在能不能用：服务端开关、https 页面、浏览器支持。
 * 注意它只回答「条件齐不齐」：浏览器按「打开页面那一次的响应头」决定往哪里报，所以刚改完服务端开关的页面要重新打开才算数。
 */
export function crashReportStatus(e: Pick<DiagEnvInfo, 'https' | 'reportingApi' | 'origin'>, serverOn: boolean): { tone: CrashReportTone; text: string } {
  if (!serverOn) return { tone: 'off', text: '服务端已关闭：首页不再带上报地址，也不再收崩溃通知。打开后要重新加载页面才对这个页面生效。' }
  if (!e.https) {
    return {
      tone: 'warn',
      text: `当前页面不是 https（${e.origin || '未知地址'}）：浏览器只在 https 页面上投递崩溃自报，http 页面（包括 localhost 与局域网地址）一律不发。请改用 https 地址打开再试。`,
    }
  }
  if (!e.reportingApi) return { tone: 'warn', text: '这个浏览器不支持崩溃自报（没有 Reporting API）：只能靠页面自己的诊断记录。' }
  return {
    tone: 'ok',
    text: '条件齐了：服务端开着、是 https 页面、浏览器支持。页面崩溃后，浏览器会在几秒到一分钟左右、联网的时候自己把崩溃报回来（有的崩溃浏览器不报，下面「最近上报」里没有不代表没崩）。',
  }
}

// ---- 上报条目的摘要 ----

export interface DiagReportItem {
  id: number
  created_at: string
  kind: string
  flags: string[]
  user_agent: string
  payload: Record<string, unknown>
}

export const REPORT_KIND_LABEL: Record<string, string> = {
  'crash-suspect': '页面自查：疑似崩溃',
  manual: '手动上报',
  record: '卡顿录制',
  'browser-crash': '浏览器自报：崩溃',
}

export function reportKindLabel(kind: string): string {
  return REPORT_KIND_LABEL[kind] ?? kind
}

/** 浏览器自报的 reason 翻成人话。 */
export function reasonLabel(reason: unknown): string {
  const r = typeof reason === 'string' ? reason : ''
  if (r === 'oom') return '内存不足（oom）'
  if (r === 'unresponsive') return '页面无响应（unresponsive）'
  if (r === 'unspecified' || r === '') return '崩溃（浏览器没说原因）'
  if (r.startsWith('other:')) return `崩溃（${r.slice(6)}）`
  return `崩溃（${r}）`
}

const num = (v: unknown): number | null => (typeof v === 'number' && Number.isFinite(v) ? v : null)
const str = (v: unknown): string => (typeof v === 'string' ? v : '')
const obj = (v: unknown): Record<string, unknown> => (v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : {})

/** 网址只显示「路径 + wf」（主机是自己的，不必重复）。 */
export function urlTail(raw: unknown): string {
  const s = str(raw)
  if (!s) return ''
  try {
    const u = new URL(s)
    const wf = u.searchParams.get('wf')
    return `${u.pathname}${wf ? `（会话 ${wf}）` : ''}`
  } catch {
    return s.slice(0, 80)
  }
}

export interface ReportSummary {
  kindLabel: string
  headline: string
  detail: string
  /** bad = 崩溃类（红）；info = 其它（手动上报等）。 */
  tone: 'bad' | 'info'
}

export function summarizeReport(r: DiagReportItem): ReportSummary {
  const p = obj(r.payload)
  const kindLabel = reportKindLabel(r.kind)
  if (r.kind === 'browser-crash') {
    const api = obj(p.crash_report_api)
    const bits: string[] = []
    const age = num(p.age_ms)
    if (age !== null) bits.push(`崩溃后约 ${Math.round(age / 1000)} 秒才发出`)
    if (p.is_top_level === false) bits.push('不是顶层页面（内嵌框架）')
    // 一次崩溃常报多份：浏览器给进程里每一个还活着的文档各报一份，包括后退缓存里的旧页面（它们是 hidden），所以要把可见性说清楚
    if (p.visibility_state === 'visible') bits.push('页面可见')
    else if (p.visibility_state === 'hidden') bits.push('页面在后台（常是后退缓存里的旧页面，随同一个进程一起没的）')
    else if (p.visibility_state === 'prerender') bits.push('页面在预渲染')
    if (str(api.heap)) bits.push(`最后记录的堆 ${str(api.heap)} MB`)
    if (str(api.nodes)) bits.push(`DOM ${str(api.nodes)} 个`)
    if (str(api.alive)) bits.push(`页面已开 ${str(api.alive)} 秒`)
    if (str(p.stack)) bits.push('带调用栈')
    const extra = Array.isArray(p.extra_keys) ? p.extra_keys.length : 0
    if (extra > 0) bits.push(`另有 ${extra} 个没收录的字段`)
    return { kindLabel, headline: `${reasonLabel(p.reason)} · ${urlTail(p.url) || '未知页面'}`, detail: bits.join('；'), tone: 'bad' }
  }
  const mem = obj(p.mem)
  const bits: string[] = []
  const alive = num(p.alive_sec)
  if (alive !== null) bits.push(`页面存活约 ${alive} 秒`)
  if (r.flags.length > 0) bits.push(`开关 ${r.flags.join('、')}`)
  const heap = num(mem.heap)
  if (heap !== null) bits.push(`堆 ${heap} MB`)
  const nodes = num(mem.nodes)
  if (nodes !== null) bits.push(`DOM ${nodes} 个`)
  const crumbs = Array.isArray(p.crumbs) ? p.crumbs.length : 0
  if (crumbs > 0) bits.push(`面包屑 ${crumbs} 条`)
  const path = str(p.path)
  // 手动上报里带着抖动记录（#305）：摘要直接写抖动程度与挪得最多的元素
  const jank = r.kind === 'manual' ? parseJankReport(p.jank) : null
  if (jank) {
    return {
      kindLabel: `${kindLabel}（含抖动记录）`,
      headline: jankHeadline(jank),
      detail: [path ? `页面 ${path}` : '', ...bits].filter(Boolean).join('；'),
      tone: 'info',
    }
  }
  const reasonText = r.kind === 'crash-suspect' ? (str(p.reason) === 'other-tab' ? '另一个标签页没有正常收尾' : '同一个标签页没有正常收尾') : ''
  return {
    kindLabel,
    headline: [reasonText, path].filter(Boolean).join(' · ') || kindLabel,
    detail: bits.join('；'),
    tone: r.kind === 'crash-suspect' ? 'bad' : 'info',
  }
}

/** 复制给 Agent 的整份内容：条目本身（含完整 payload）。 */
export function reportForCopy(r: DiagReportItem): string {
  return JSON.stringify(r, null, 1)
}

/** 「复制环境信息」的文本。 */
export function envForCopy(e: DiagEnvInfo): string {
  return envRows(e)
    .map(r => `${r.label}：${r.value}`)
    .join('\n')
}
