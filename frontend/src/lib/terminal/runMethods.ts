// 页头「运行」面板的纯逻辑（#383，便于单元测试）：有哪些启动方式、打开时落在哪一个、每个方式在左栏上显示的一行实时状态。
//
// 页头原来有「终端」（其实是续聊预设）与「GUI 唤醒」两个相邻的入口，用户要先猜点哪个；再加 Cursor SDK 就是第三个（#384）。
// 现在只有一个「运行」按钮，点开是一个设置页风格的面板：左栏列出启动方式、每项一行状态，右栏是该方式的内容。
// 方式清单是数据驱动的：以后加一种启动方式只在 RUN_METHODS 里加一项并提供它的内容页，不再动页头。
//
// 这里的状态只用已经在手里的数据算（会话的预设视图、GUI 目标配置、主机清单、本地冷却），不发请求、不轮询。

import type { GuiWakeConfig, HostView, LauncherEngine, SessionLauncherView, SessionLaunchersView } from '@/api/terminal'
import { guiHostChoices, ownTarget } from './guiWake'
import type { RunTone } from './launcherRun'

export type RunMethodId = 'preset' | 'sdk' | 'gui'
export type RunSegmentId = 'run' | 'settings'

export interface RunSegment {
  id: RunSegmentId
  label: string
}

export interface RunMethod {
  id: RunMethodId
  /** 左栏 / 手机分段上的名字。三个方式统一写成「Cursor CLI / Cursor SDK / Cursor GUI」（用户追加 #20783 指定），按它们各自驱动的 Cursor 入口命名。 */
  label: string
  /** 页头的一句话：这种方式做什么。 */
  summary: string
  /** 内容页的分段（运行 / 设置）；没有分段的方式为空。 */
  segments: readonly RunSegment[]
  /** 需要会话的工作流编号（GUI 目标是按工作流配的）；没有它就不出现在清单里。 */
  needsWorkflow: boolean
  /** 作用范围徽标（对齐设置页每个区块标题旁的徽标）：这个方式的配置存在哪、影响谁。 */
  scope: string
}

export const RUN_METHODS: readonly RunMethod[] = [
  {
    id: 'preset',
    label: 'Cursor CLI',
    summary: '「非交互续聊」预设点「运行」：由 Hub 在预设的主机和目录里用 Cursor CLI 接着原对话运行一次，不开终端，结果显示在预设下面。',
    segments: [],
    needsWorkflow: false,
    scope: '所有项目 · 保存在 Hub',
  },
  {
    id: 'sdk',
    label: 'Cursor SDK',
    summary:
      '同样是「非交互续聊」预设，只是由主机上的 relaymesh-sdk-agent 垫片（Cursor SDK）运行：可以选模式、MCP 范围、设置层、模型参数，运行时显示桥的资源占用与 SDK 会话编号。SDK 会话与 CLI 会话互不通用。' +
      '「环境与设置」管理主机上的垫片与官方桥（检测、安装、更新、回退）和 Hub 保管的 Key。',
    segments: [
      { id: 'run', label: '运行' },
      { id: 'settings', label: '环境与设置' },
    ],
    needsWorkflow: false,
    scope: '所有项目 · 保存在 Hub',
  },
  {
    id: 'gui',
    label: 'Cursor GUI',
    summary: '把唤醒词输进装着 Cursor 的主机上「Agents」窗口：续聊是输进这个会话，新开会话是在仓库分组下新建一个会话。只在你点「发送一次」时发生一次。',
    segments: [
      { id: 'run', label: '运行' },
      { id: 'settings', label: '目标设置' },
    ],
    needsWorkflow: true,
    scope: '按会话设目标 · 可设默认',
  },
]

export interface RunMethodContext {
  /** 打开面板的那个会话有没有工作流编号。 */
  hasWorkflow: boolean
}

/** 此刻能选的启动方式（按清单顺序）。 */
export function visibleMethods(ctx: RunMethodContext): RunMethod[] {
  return RUN_METHODS.filter(m => !m.needsWorkflow || ctx.hasWorkflow)
}

export function isMethodId(v: unknown): v is RunMethodId {
  return RUN_METHODS.some(m => m.id === v)
}

export function methodOf(id: string | undefined): RunMethod | undefined {
  return RUN_METHODS.find(m => m.id === id)
}

/**
 * 打开时落在哪个方式：明确指定且此刻可选的最优先；其次是上次在这个浏览器里选过的；都没有就是清单里的第一个。
 * 指定了一个不可选的方式（比如没有工作流时指定 GUI）不报错，退回到后面两档。
 */
export function resolveMethod(wanted: string | undefined, remembered: string | undefined, visible: readonly RunMethod[]): RunMethodId {
  const ok = (id: string | undefined): id is RunMethodId => !!id && visible.some(m => m.id === id)
  if (ok(wanted)) return wanted
  if (ok(remembered)) return remembered
  return visible[0]?.id ?? 'preset'
}

/** 方式里的分段：指定的分段这个方式没有就回到「运行」。 */
export function resolveSegment(method: RunMethodId, wanted: string | undefined): RunSegmentId {
  const m = methodOf(method)
  return m?.segments.some(s => s.id === wanted) ? (wanted as RunSegmentId) : 'run'
}

// ---------- 左栏的一行状态 ----------

export interface MethodStatus {
  text: string
  tone: RunTone
  /** 悬停提示（可选）：一行写不下的原因。没有就不带这个字段（不是 undefined）。 */
  hint?: string
}

/** 会话里已经有智能体在运行、预设暂时不能运行时，左栏那一行的说法（悬停提示里是服务端给的完整原因）。 */
const LIVE_SESSION_TEXT = '会话占用中'
const LIVE_SESSION_HINT = '这个会话里已经有智能体在运行：预设暂时不能运行（Hub 不会再接入第二个），等它停下来、或者掉线之后再运行'

/**
 * 续聊预设的状态：这个会话有几个对应的预设、几个正在运行。
 * view 是会话的预设视图（输入区的「运行」按钮在轮询它，面板直接用）；读不到时用 knownPresets（全部预设的个数）兜底。
 *
 * 「运行中」只数预设自己的运行。会话里的智能体正在工作（Cursor 里那个对话）会让每个预设都 busy，但那不是预设在运行——
 * 没有任何预设运行过时写「运行中」是错的（#384 用户反馈），这种情况单独写成「会话占用中」。
 */
export function presetStatus(input: { view: SessionLaunchersView | null | undefined; knownPresets: number; gateOpen: boolean; engine?: LauncherEngine }): MethodStatus {
  if (!input.gateOpen) return { text: '终端功能未开启', tone: 'bad' }
  const v = input.view
  if (!v) return { text: input.knownPresets > 0 ? `${input.knownPresets} 个预设` : '还没有预设', tone: 'neutral' }
  // 两个引擎各是一个方式（#384）：各数各的预设，页面里列的也是各自的。不给 engine 就是 CLI（SDK 预设不计入）。
  const engine = input.engine ?? 'cli'
  const n = v.presets.filter(p => presetEngine(p) === engine).length
  if (n === 0) return { text: v.suggest ? '可一键创建预设' : '还没有预设', tone: 'neutral' }
  const running = runningCount(v, engine)
  if (running > 0) return { text: `${n} 个预设 · ${running} 个运行中`, tone: 'good' }
  const blocked = v.presets.find(p => presetEngine(p) === engine && liveBlocked(p))
  if (blocked) return { text: `${n} 个预设 · ${LIVE_SESSION_TEXT}`, tone: 'neutral', hint: liveBlockReason(blocked) }
  return { text: `${n} 个预设`, tone: 'neutral' }
}

/** 会话预设视图里一条预设用的引擎：没写（旧版 Hub、CLI 预设）就是 CLI。 */
export function presetEngine(p: Pick<SessionLauncherView, 'engine'>): LauncherEngine {
  return p.engine === 'sdk' ? 'sdk' : 'cli'
}

/**
 * 这条预设自己的运行在进行：最近一次运行还没结束（含「待批准」），或服务端说它上一次运行没结束（run_active）。
 * 注意不含 busy 本身：busy 还包括「会话里的智能体在工作」（conversation_live），那不是这条预设在运行。
 */
export function ownRunActive(p: Pick<SessionLauncherView, 'last_run' | 'issues'>): boolean {
  return !!p.last_run?.active || !!p.issues?.some(i => i.code === 'run_active')
}

/**
 * 这条预设现在不能运行、却不是因为它自己在运行：服务端把「会话里已经有智能体在工作 / 等你」算成 busy（conversation_live），
 * 防的是同一个工作流被接入第二个智能体。busy 只会由 run_active 与 conversation_live 两个原因置位，去掉前者就是后者。
 */
export function liveBlocked(p: Pick<SessionLauncherView, 'busy' | 'last_run' | 'issues'>): boolean {
  return !!p.busy && !ownRunActive(p)
}

/** 被会话占用的原因：服务端给的原话（带智能体的状态：工作中 / 等你回答 / 等你批准），没有就用通用的一句。 */
export function liveBlockReason(p: Pick<SessionLauncherView, 'issues'>): string {
  return p.issues?.find(i => i.code === 'conversation_live')?.message || LIVE_SESSION_HINT
}

/**
 * 这个会话的预设里此刻正在运行的个数（左栏的状态与页头的徽标共用这一个口径）：只数预设自己的运行（ownRunActive）。
 * 不给 engine = 两个引擎合计（徽标）；给了就只数这个引擎的（左栏每个方式各数各的）。
 */
export function runningCount(view: SessionLaunchersView | null | undefined, engine?: LauncherEngine): number {
  return view ? view.presets.filter(p => (!engine || presetEngine(p) === engine) && ownRunActive(p)).length : 0
}

/** 冷却剩余时间在左栏上的短写法：「4:12」。 */
export function clockText(ms: number): string {
  const total = Math.max(0, Math.ceil(ms / 1000))
  const m = Math.floor(total / 60)
  const s = total % 60
  return `${m}:${String(s).padStart(2, '0')}`
}

export type GuiLoadState = 'loading' | 'ready' | 'unsupported' | 'error'

/**
 * GUI 唤醒的状态：冷却中最先说（人最需要知道现在不能再点）；其次是有没有目标、目标主机在不在线。
 * 它只回答「目标配了没有、主机在不在」，不替服务端回答「现在能不能发送」（那要读预览，只在 GUI 页里显示）。
 */
export function guiStatus(input: {
  load: GuiLoadState
  cfg: GuiWakeConfig | null | undefined
  workflowId: string
  hosts: readonly HostView[] | null | undefined
  lockedUntil: number
  now: number
}): MethodStatus {
  if (input.load === 'unsupported') return { text: 'Hub 版本不支持', tone: 'neutral' }
  if (input.load === 'error') return { text: '读取失败', tone: 'warn' }
  if (input.now < input.lockedUntil) return { text: `冷却 ${clockText(input.lockedUntil - input.now)}`, tone: 'warn' }
  if (input.load === 'loading') return { text: '读取中…', tone: 'neutral' }
  const target = ownTarget(input.cfg, input.workflowId) ?? input.cfg?.default ?? null
  if (!target || !target.host) return { text: '还没有目标', tone: 'neutral' }
  const host = guiHostChoices(input.hosts, target.host).find(c => c.code === target.host)
  return host?.online ? { text: '目标在线', tone: 'good' } : { text: '目标主机离线', tone: 'warn' }
}

// ---------- 页头「运行」按钮上的徽标（#383 二期） ----------

export interface RunBadge {
  /** 徽标上的数字：这个会话进行中的预设运行数；0 表示不写数字（只有冷却时是一个小点）。 */
  count: number
  /** warn = GUI 唤醒冷却中（刚发送过、或结果不确定）；good = 只有运行在进行。 */
  tone: 'good' | 'warn'
  /** 悬停提示：每一件事一句。 */
  title: string
}

/** 钟点 HH:MM:SS（本地时区）：徽标的提示写冷却「到几点」，不写倒计时——页头不为它每秒重画一次。 */
export function clockOfDay(ms: number): string {
  const d = new Date(ms)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

/**
 * 页头「运行」按钮上的徽标：一眼看出这个会话「有没有东西在跑 / 现在能不能再发 GUI 唤醒」，不用先点开面板。
 *   · 有预设在运行：显示运行个数，绿色；
 *   · GUI 唤醒冷却中（本标签页记着的锁：刚发送过、或结果不确定）：整个徽标变琥珀色——有运行时仍显示个数，没有运行时是一个小点；
 *   · 两者都没有，或终端功能没开：不显示。
 * 只用手里已有的数据（输入区的「运行」按钮在轮询的预设视图 + sessionStorage 里的冷却），不发请求、不轮询。
 */
export function runBadge(input: { view: SessionLaunchersView | null | undefined; gateOpen: boolean; lockedUntil: number; now: number }): RunBadge | null {
  if (!input.gateOpen) return null
  const running = runningCount(input.view)
  const cooling = input.now < input.lockedUntil
  if (running === 0 && !cooling) return null
  const parts: string[] = []
  // 两个引擎的预设分开说（#384）；只有 CLI 预设在运行时与以前一字不差。
  const sdkRunning = runningCount(input.view, 'sdk')
  if (running - sdkRunning > 0) parts.push(`${running - sdkRunning} 个续聊预设运行中`)
  if (sdkRunning > 0) parts.push(`${sdkRunning} 个 SDK 预设运行中`)
  if (cooling) parts.push(`GUI 唤醒冷却中，到 ${clockOfDay(input.lockedUntil)} 结束（刚发送过，或上次的结果不确定）`)
  return { count: running, tone: cooling ? 'warn' : 'good', title: parts.join('；') }
}
