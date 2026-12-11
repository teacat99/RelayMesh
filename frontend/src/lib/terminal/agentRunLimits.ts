// 「运行频率限额」小节的六项（#385，Hub 全局设置：所有项目、所有管理 Agent 共用同一组数）：
//   - 智能体发起的运行四项：管理 Agent 经 MCP 的 preset_run 运行预设时的四道刹车（同时进行 / 每小时 / 每天合计 / 同一个预设的最小间隔）；
//   - GUI 唤醒每日次数：同一个工作流 24 小时内最多用 GUI 唤醒叫醒几次；
//   - 自动续跑次数：同一个预设 24 小时内最多自动续跑几次（Q325 选 b 追加）。
// 纯函数：六项的说明与取值范围兜底、输入框的解析、数字的口语写法、「这台 Hub 认不认识这项设置」的判断、保存后的提示文案。
//
// 取值范围与默认值以服务端为准（GET /terminal/prefs 带 limits、agent_run.defaults 与 agent_run.wake_resume_defaults）；
// 这里的兜底只在服务端没给的时候用，与后端 internal/store/terminal_prefs.go 的常量一致（有单测核对「默认值落在范围内」）。
// 没有「不限」这一档：这几个数是「两个管理 Agent 互相唤醒形成循环」「失败的任务无休止地自动重来」的刹车，不能一不小心整个关掉。

import type {
  AgentRunLimitsValues,
  AgentRunPrefsView,
  TerminalPrefsLimits,
  TerminalPrefsView,
  WakeResumeLimitsValues,
} from '@/api/terminal'

/** 追加的两项（GUI 唤醒每日次数、自动续跑次数）的键。 */
export type WakeResumeLimitKey = keyof WakeResumeLimitsValues
export type AgentRunLimitKey = keyof AgentRunLimitsValues | WakeResumeLimitKey

/** 小节里的三组：智能体发起的运行（四项）、GUI 唤醒（一项）、自动续跑（一项）。 */
export type RunLimitGroupId = 'agent' | 'wake' | 'resume'

export interface AgentRunRange {
  min: number
  max: number
}

export interface AgentRunLimitSpec {
  key: AgentRunLimitKey
  /** 属于小节里的哪一组。 */
  group: RunLimitGroupId
  /** data-testid 的中缀：pref-agent-run-<testid>-input 等。 */
  testid: 'concurrent' | 'per-hour' | 'per-day' | 'gap' | 'gui-wake-daily' | 'auto-resume'
  title: string
  /** 数字后面的单位：条 / 次 / 秒。 */
  unit: string
  /** 输入框下面的「常用」快捷值。 */
  presets: number[]
  /** 服务端没带取值范围时的兜底（旧版 Hub 不会走到这里：它没有这几项，界面整块不显示）。 */
  fallback: AgentRunRange
  /** 管什么（一句话）。 */
  what: string
  /** 调大 / 调小的后果。 */
  tune: string
  /** 改完从什么时候起生效（写进保存成功的提示里）。 */
  applies: string
}

/** 小节里每一组的标题与导语（界面按这个顺序分组；某一组一项都不显示时整组隐藏）。 */
export const RUN_LIMIT_GROUPS: readonly { id: RunLimitGroupId; title: string; intro: string }[] = [
  {
    id: 'agent',
    title: '智能体发起的运行',
    intro:
      '项目里的管理 Agent 经 MCP 的 preset_run 运行预设、唤醒子会话时，要先过下面四道刹车。它们防的是「两个管理 Agent 互相唤醒形成循环」，不是为了限制正常使用；你在网页上手动点「运行」、会话页的「启用 Agent」不受这四项管。',
  },
  {
    id: 'wake',
    title: 'GUI 唤醒',
    intro: '用 GUI 唤醒（把唤醒词输进主机上 Cursor 窗口里的会话）叫醒会话，只在你点了「运行」时发生；这一项管同一个工作流一天最多能点几次。',
  },
  {
    id: 'resume',
    title: '自动续跑',
    intro: '预设里打开了「异常退出时自动续跑」之后，可重试的错误会让 Hub 退避一段时间再续聊一次；这一项管同一个预设一天最多续跑几次。',
  },
]

export const AGENT_RUN_SPECS: readonly AgentRunLimitSpec[] = [
  {
    key: 'max_concurrent',
    group: 'agent',
    testid: 'concurrent',
    title: '同时进行的运行',
    unit: '条',
    presets: [1, 2, 3, 5, 8, 10],
    fallback: { min: 1, max: 10 },
    what: '同一个管理 Agent 自己发起、此刻还在进行的运行达到这个条数，它再发起新的就会被拒绝，要等其中一条结束。',
    tune: '调大：它能同时唤醒更多子会话（主机上的资源与模型额度也被同时占用更多）；调小：更保守。主机上的 SDK 垫片另有自己的并发槽（--max-runs，默认不限）：那是「这台主机上这个垫片同时跑几条」，与这里互不推导、各管各的。',
    applies: '下一次调用',
  },
  {
    key: 'max_per_hour',
    group: 'agent',
    testid: 'per-hour',
    title: '每小时发起的运行',
    unit: '次',
    presets: [5, 10, 20, 30, 60],
    fallback: { min: 1, max: 60 },
    what: '同一个管理 Agent 在过去一小时里发起的运行次数达到这个数，它再发起的会被拒绝，要等一小时的窗口滑过去。',
    tune: '调小：失控的循环更早被刹住；调大：适合一个管理 Agent 要轮流唤醒很多子会话的项目。',
    applies: '下一次调用',
  },
  {
    key: 'max_per_day',
    group: 'agent',
    testid: 'per-day',
    title: '每天合计的运行',
    unit: '次',
    presets: [20, 50, 100, 200, 300],
    fallback: { min: 1, max: 300 },
    what: '所有管理 Agent 加在一起、过去 24 小时里发起的运行次数达到这个数，谁都不能再发起（与调用方无关，是最后一道刹车）。',
    tune: '这是防止智能体之间互相唤醒形成循环的最后一道刹车：调大之前先想想，一个失控的循环一天最多会烧掉多少次运行。',
    applies: '下一次调用',
  },
  {
    key: 'preset_gap_seconds',
    group: 'agent',
    testid: 'gap',
    title: '同一个预设的最小间隔',
    unit: '秒',
    presets: [30, 60, 120, 300, 600, 1800, 3600],
    fallback: { min: 30, max: 3600 },
    what: '同一个预设两次由管理 Agent 发起的运行之间至少要隔这么久（你在网页上手动点「运行」不受这个限制）。',
    tune: '调小：同一个子会话可以被更频繁地叫醒；调大：更慢但更稳。',
    applies: '下一次调用',
  },
  {
    key: 'gui_wake_daily_max',
    group: 'wake',
    testid: 'gui-wake-daily',
    title: '每个工作流每天的 GUI 唤醒',
    unit: '次',
    presets: [5, 10, 20, 50, 100],
    fallback: { min: 1, max: 100 },
    what: '同一个工作流在过去 24 小时里开始的 GUI 唤醒次数（失败与结果不确定的也算，只读的预览 / 探查不算）达到这个数，再点「运行」会被拒绝，要等较早的记录滑出 24 小时。',
    tune: '调小：更保守；调大：适合一个工作流要被频繁叫醒的场景。同一个工作流两次尝试之间仍至少隔 1 分钟、结果不确定之后仍冷却 5 分钟，这两条不受这里管；记录太多数不清时（约 250 次以上）会保守地拒绝。',
    applies: '下一次 GUI 唤醒',
  },
  {
    key: 'auto_resume_max',
    group: 'resume',
    testid: 'auto-resume',
    title: '每个预设 24 小时内的自动续跑',
    unit: '次',
    presets: [1, 2, 3, 5, 10],
    fallback: { min: 1, max: 10 },
    what: '同一个预设在 24 小时内最多自动续跑这么多次；用完就放弃并在聊天里写明原因。续跑出来的运行连续跑满判定时长（预设里可调，默认 10 分钟）就算成功，次数清零。',
    tune: '退避是 5 / 20 / 60 分钟，连续 2 次续跑都没有进展会提前熔断，所以调大不会变成死循环；调小：更早放弃并通知你。已经排好的续跑，到点时按当时的设置判断。',
    applies: '下一次自动续跑的判断',
  },
]

/** 每一项在服务端 limits 里的下限 / 上限字段名。 */
const LIMIT_KEYS: Record<AgentRunLimitKey, [keyof TerminalPrefsLimits, keyof TerminalPrefsLimits]> = {
  max_concurrent: ['agent_run_concurrent_min', 'agent_run_concurrent_max'],
  max_per_hour: ['agent_run_per_hour_min', 'agent_run_per_hour_max'],
  max_per_day: ['agent_run_per_day_min', 'agent_run_per_day_max'],
  preset_gap_seconds: ['agent_run_gap_seconds_min', 'agent_run_gap_seconds_max'],
  gui_wake_daily_max: ['gui_wake_daily_min', 'gui_wake_daily_max'],
  auto_resume_max: ['auto_resume_count_min', 'auto_resume_count_max'],
}

/** 一项的取值范围：服务端给的优先；缺失、非正数或下限大于上限时整体退回兜底。 */
export function agentRunRange(spec: AgentRunLimitSpec, limits: TerminalPrefsLimits | null | undefined): AgentRunRange {
  const [lo, hi] = LIMIT_KEYS[spec.key]
  const min = limits?.[lo]
  const max = limits?.[hi]
  if (typeof min === 'number' && typeof max === 'number' && Number.isInteger(min) && Number.isInteger(max) && min > 0 && min <= max) {
    return { min, max }
  }
  return { ...spec.fallback }
}

/** 解析输入框：允许千分位逗号与空格；必须是落在范围内的整数（0 与负数一律不行——没有「不限」这一档）。 */
export function parseAgentRunLimit(
  raw: string,
  range: AgentRunRange,
  unit: string,
): { ok: true; value: number } | { ok: false; message: string } {
  const text = raw.replace(/[,\s]/g, '')
  if (!/^\d+$/.test(text)) return { ok: false, message: '请输入整数' }
  const value = Number(text)
  const base = `应在 ${range.min}–${range.max} ${unit}之间`
  // 超出安全整数（甚至 Infinity）的数字不用单独拦：范围上限是个小整数，下面的越界判断自然把它挡掉、给出同一句范围提示。
  if (value === 0) return { ok: false, message: `${base}（没有「不限」这一档）` }
  if (value < range.min || value > range.max) return { ok: false, message: base }
  return { ok: true, value }
}

/** 秒数的口语写法：不足 1 分钟写秒，整分钟写分钟，其余写「N 分 M 秒」。 */
export function gapText(seconds: number): string {
  const s = Math.max(0, Math.round(seconds))
  if (s < 60) return `${s} 秒`
  if (s % 60 === 0) return `${s / 60} 分钟`
  return `${Math.floor(s / 60)} 分 ${s % 60} 秒`
}

/** 一项的数字加单位；间隔写成口语（120 秒 → 2 分钟）。 */
export function limitValueText(spec: AgentRunLimitSpec, n: number): string {
  return spec.key === 'preset_gap_seconds' ? gapText(n) : `${n} ${spec.unit}`
}

/** 这台 Hub 认不认识「频率限额可在界面里改」：旧版没有 agent_run，界面据此整块隐藏。 */
export function supportsAgentRunEdit(p: TerminalPrefsView | null | undefined): boolean {
  const e = p?.agent_run?.effective
  if (!e || !p?.agent_run?.defaults) return false
  return [e.max_concurrent, e.max_per_hour, e.max_per_day, e.preset_gap_seconds].every(n => typeof n === 'number' && n > 0)
}

/** 这台 Hub 认不认识追加的两项（GUI 唤醒每日次数、自动续跑次数）：旧版没有 wake_resume_*，这两项据此隐藏、前四项照常显示。 */
export function supportsWakeResumeEdit(p: TerminalPrefsView | null | undefined): boolean {
  const e = p?.agent_run?.wake_resume_effective
  const d = p?.agent_run?.wake_resume_defaults
  if (!e || !d) return false
  return [e.gui_wake_daily_max, e.auto_resume_max, d.gui_wake_daily_max, d.auto_resume_max].every(n => typeof n === 'number' && n > 0)
}

/** 界面里该显示哪几项（按小节里的顺序）：前四项要求 Hub 认识频率限额，追加的两项另要求认识 wake_resume_*。 */
export function visibleRunLimitSpecs(p: TerminalPrefsView | null | undefined): AgentRunLimitSpec[] {
  if (!supportsAgentRunEdit(p)) return []
  const wake = supportsWakeResumeEdit(p)
  return AGENT_RUN_SPECS.filter(s => s.group === 'agent' || wake)
}

function isWakeResumeKey(key: AgentRunLimitKey): key is WakeResumeLimitKey {
  return key === 'gui_wake_daily_max' || key === 'auto_resume_max'
}

/** 这一项此刻生效的值；服务端没给（旧版）时是 null。 */
export function effectiveValue(view: AgentRunPrefsView, key: AgentRunLimitKey): number | null {
  const v = isWakeResumeKey(key) ? view.wake_resume_effective?.[key] : view.effective[key]
  return typeof v === 'number' ? v : null
}

/** 这一项的内置默认；服务端没给（旧版）时是 null。 */
export function defaultValue(view: AgentRunPrefsView, key: AgentRunLimitKey): number | null {
  const v = isWakeResumeKey(key) ? view.wake_resume_defaults?.[key] : view.defaults[key]
  return typeof v === 'number' ? v : null
}

/** 自动续跑「24 小时内最多几次」在 Hub 里的内置默认（旧版 Hub 是固定的 3，没有可调项）。 */
export const AUTO_RESUME_BUILTIN_MAX = 3

/** 自动续跑「24 小时内最多几次」此刻的生效值（预设表单与「启用 Agent」的说明里要写出来）：服务端没给时按内置默认。 */
export function autoResumeCap(p: TerminalPrefsView | null | undefined): number {
  const n = p?.agent_run?.wake_resume_effective?.auto_resume_max
  return typeof n === 'number' && Number.isInteger(n) && n > 0 ? n : AUTO_RESUME_BUILTIN_MAX
}

/** 这一项在界面里设置过的值；null = 没设置过（用内置默认）。 */
export function overrideOf(view: AgentRunPrefsView, key: AgentRunLimitKey): number | null {
  const v = view[key]
  return typeof v === 'number' ? v : null
}

/** 保存成功后的提示：说清设成了什么、对下一次调用（或下一次 GUI 唤醒 / 自动续跑的判断）立刻生效。value = null 表示恢复默认。 */
export function agentRunDoneText(spec: AgentRunLimitSpec, value: number | null, view: AgentRunPrefsView): string {
  if (value === null) {
    const d = defaultValue(view, spec.key)
    return `已恢复默认：${spec.title}${d === null ? '' : ` ${limitValueText(spec, d)}`}（内置默认），对${spec.applies}立刻生效`
  }
  return `已设置：${spec.title} ${limitValueText(spec, value)}，对${spec.applies}立刻生效`
}

/** 「恢复默认」会回到什么，写在按钮旁边。 */
export function agentRunDefaultText(spec: AgentRunLimitSpec, view: AgentRunPrefsView): string {
  const d = defaultValue(view, spec.key)
  return d === null ? '内置默认' : `${limitValueText(spec, d)}（内置默认）`
}
