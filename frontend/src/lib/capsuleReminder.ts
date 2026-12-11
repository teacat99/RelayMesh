// 恢复胶囊主动提醒（#348）的「判定视图」部分：接口返回的每个会话此刻的判定、一句话状态、黄条的取值、稍后提醒的选项与覆盖草稿。
// 对应 internal/api/capsule_reminder.go（接口）与 internal/capsule/decide.go（判定）。配置本身见 capsuleSettings.ts。
//
// 「现在该不该提醒」的裁决在服务端（Decide，同一份事实与同一个「现在」永远得到同一结果）；界面只负责把它翻译成人话、
// 在黄条与设置页里呈现，并发出「提醒智能体 / 稍后 / 今天不再提醒」。纯函数，不依赖 Vue，便于单元测试。

import {
  isEmptyOverride,
  minutesLabel,
  normalizeCapsuleOverride,
  normalizeCapsuleSettings,
  type CapsuleLimits,
  type CapsuleOverride,
  type CapsuleSettings,
} from './capsuleSettings'

export type CapsuleStatus = 'off' | 'idle' | 'fresh' | 'due'
export type CapsuleHold = '' | 'snoozed' | 'weekday' | 'outside_window'

export interface CapsuleReason {
  /** interval / turns / fixed / event_anchor / event_phase。 */
  rule: string
  /** 服务端写好的一句话（如「累计 9 轮汇报 / 交互（达到 8 轮）」）。 */
  text: string
}

export interface CapsuleFacts {
  has_capsule: boolean
  revision: number
  saved_at: string
  first_activity_at: string
  /** 汇报 / 进度气泡的轮数，加上本工作流自己发出的主会话 ↔ 分支消息（branch_turns）。 */
  turns_since: number
  /** turns_since 里「主会话 ↔ 分支互发的消息」的那一部分（只数自己发出去的，#404）。 */
  branch_turns: number
  /** 保存之后 Agent 仍有 hook / MCP 动静——哪怕一轮汇报都没有（靠 chat / 分支消息 / 后台运行干活，#404）。 */
  agent_active: boolean
  anchor_moved: boolean
  phase_switched: boolean
}

export interface CapsuleState {
  agent_at: string
  ntfy_at: string
  snooze_until: string
}

/** 一个会话此刻的判定（服务端 capsuleReminderView）。时间字段缺省为空串。 */
export interface CapsuleReminderView {
  workflow_id: string
  status: CapsuleStatus
  reasons: CapsuleReason[]
  hold: CapsuleHold
  /** 三个渠道此刻要不要出声：agent = 回执里的 capsule: 行；user = 会话页黄条；ntfy = 手机推送。 */
  agent: boolean
  user: boolean
  ntfy: boolean
  agent_cooldown_until: string
  ntfy_cooldown_until: string
  hold_until: string
  next_at: string
  facts: CapsuleFacts
  state: CapsuleState
  /** 此刻生效的配置（全局 + 它自己的覆盖）。 */
  effective: CapsuleSettings
  override: CapsuleOverride | null
  /** 到点时给用户看的一句话（黄条与推送的正文）。 */
  user_text: string
}

const STATUSES: readonly string[] = ['off', 'idle', 'fresh', 'due']
const HOLDS: readonly string[] = ['snoozed', 'weekday', 'outside_window']

function isObject(v: unknown): v is Record<string, unknown> {
  return !!v && typeof v === 'object' && !Array.isArray(v)
}

function str(v: unknown): string {
  return typeof v === 'string' ? v : ''
}

function nonNegInt(v: unknown): number {
  return typeof v === 'number' && Number.isInteger(v) && v >= 0 ? v : 0
}

/** 整理接口里的一条判定；没有工作流编号或状态不认识时返回 null（调用方丢掉它）。绝不抛错。 */
export function normalizeReminderView(
  raw: unknown,
  defaults: CapsuleSettings,
  limits: CapsuleLimits,
): CapsuleReminderView | null {
  if (!isObject(raw)) return null
  const wf = str(raw.workflow_id).trim()
  const status = str(raw.status)
  if (!wf || !STATUSES.includes(status)) return null
  const facts = isObject(raw.facts) ? raw.facts : {}
  const state = isObject(raw.state) ? raw.state : {}
  const reasons: CapsuleReason[] = []
  if (Array.isArray(raw.reasons)) {
    for (const r of raw.reasons) {
      if (isObject(r) && typeof r.text === 'string' && r.text) reasons.push({ rule: str(r.rule), text: r.text })
    }
  }
  const hold = str(raw.hold)
  return {
    workflow_id: wf,
    status: status as CapsuleStatus,
    reasons,
    hold: HOLDS.includes(hold) ? (hold as CapsuleHold) : '',
    agent: raw.agent === true,
    user: raw.user === true,
    ntfy: raw.ntfy === true,
    agent_cooldown_until: str(raw.agent_cooldown_until),
    ntfy_cooldown_until: str(raw.ntfy_cooldown_until),
    hold_until: str(raw.hold_until),
    next_at: str(raw.next_at),
    facts: {
      has_capsule: facts.has_capsule === true,
      revision: nonNegInt(facts.revision),
      saved_at: str(facts.saved_at),
      first_activity_at: str(facts.first_activity_at),
      turns_since: nonNegInt(facts.turns_since),
      branch_turns: nonNegInt(facts.branch_turns),
      agent_active: facts.agent_active === true,
      anchor_moved: facts.anchor_moved === true,
      phase_switched: facts.phase_switched === true,
    },
    state: { agent_at: str(state.agent_at), ntfy_at: str(state.ntfy_at), snooze_until: str(state.snooze_until) },
    effective: normalizeCapsuleSettings(raw.effective, defaults, limits),
    override: normalizeCapsuleOverride(raw.override, limits),
    user_text: str(raw.user_text),
  }
}

/**
 * 这个会话的有效配置会不会打开黄条（总开关与「黄条」渠道，都算上它自己的覆盖）：不会就不必向服务端取判定——
 * 默认配置下（黄条渠道默认关）打开任何会话都不产生请求。判据与服务端 CapsuleFor 的合并同口径（覆盖里出现的字段优先）。
 */
export function barEligible(
  p: { capsule: Pick<CapsuleSettings, 'enabled' | 'user_on'>; capsule_overrides: Record<string, CapsuleOverride> },
  workflowId: string,
): boolean {
  if (!workflowId) return false
  const o = p.capsule_overrides[workflowId]
  return (o?.enabled ?? p.capsule.enabled) && (o?.user_on ?? p.capsule.user_on)
}

/** 黄条要不要显示：服务端已经把渠道开关、稍后提醒、星期与时段都算进了 user 标志，这里只认它（加上必须是「到点」）。 */
export function showsBar(v: CapsuleReminderView | null | undefined): boolean {
  return !!v && v.status === 'due' && v.user
}

function ms(iso: string): number | null {
  if (!iso) return null
  const t = Date.parse(iso)
  return Number.isFinite(t) ? t : null
}

/** 「N 分钟前」：不到一分钟写「刚刚」，与服务端 FormatSpan 同一种取整（向下）。now 是服务端认为的现在。 */
export function agoLabel(iso: string, nowMs: number): string {
  const t = ms(iso)
  if (t === null) return ''
  // 时钟偏差让时间落在「未来」时差是负的，向下取整后同样小于 1 分钟，也写「刚刚」（不必另外夹零）
  const min = Math.floor((nowMs - t) / 60_000)
  if (min < 1) return '刚刚'
  if (min < 60) return `${min} 分钟前`
  const hours = Math.floor(min / 60)
  if (hours < 24) return `${hours} 小时前`
  return `${Math.floor(hours / 24)} 天前`
}

function pad2(n: number): string {
  return n < 10 ? `0${n}` : String(n)
}

/** 一个未来时刻的口语化写法（按本机时区）：当天只写钟点，次日写「明天」，更远的写月/日。 */
export function clockLabel(iso: string, nowMs: number): string {
  const t = ms(iso)
  if (t === null) return ''
  const at = new Date(t)
  const clock = `${pad2(at.getHours())}:${pad2(at.getMinutes())}`
  const startOfDay = (d: Date) => new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime()
  const days = Math.round((startOfDay(at) - startOfDay(new Date(nowMs))) / 86_400_000)
  if (days <= 0) return clock
  if (days === 1) return `明天 ${clock}`
  return `${at.getMonth() + 1}/${at.getDate()} ${clock}`
}

export type StatusTone = 'muted' | 'ok' | 'warn' | 'due'

export interface StatusLine {
  /** 状态短语：已关闭 / 无新进展 / 未到点 / 已到点 …… */
  label: string
  tone: StatusTone
  /** 补充说明（事实与原因、下一次什么时候），可能为空。 */
  detail: string
}

/**
 * 事实的一句话：存过没有、之后又汇报了几轮。
 * 轮数里有主会话 ↔ 分支互发的消息时分开说（「其中主分消息 N 条」）；一轮汇报都没有、Agent 仍在干活时说「智能体仍在干活」，
 * 不能让用户看到一行「没有新进展」而实际上它一直在忙（#404）。
 */
export function describeFacts(f: CapsuleFacts, nowMs: number): string {
  const parts: string[] = []
  if (f.has_capsule) {
    const ago = agoLabel(f.saved_at, nowMs)
    parts.push(ago ? `${ago}存过（第 ${f.revision} 版）` : `存过第 ${f.revision} 版`)
  } else {
    parts.push('还没存过恢复胶囊')
  }
  if (f.turns_since > 0) {
    const turns = f.has_capsule ? `之后又汇报了 ${f.turns_since} 轮` : `已汇报 ${f.turns_since} 轮`
    parts.push(f.branch_turns > 0 ? `${turns}（其中主分消息 ${f.branch_turns} 条）` : turns)
  } else if (f.agent_active) {
    parts.push(f.has_capsule ? '之后没有新汇报，但智能体仍在干活' : '没有汇报，但智能体仍在干活')
  }
  return parts.join('，')
}

/**
 * 设置页实时清单里一个会话的状态：一个短语 + 一句补充。
 * 到点但被压住（稍后提醒 / 星期 / 时段）时说明为什么没出声、什么时候会再出声；没到点时说明下一次大约什么时候。
 */
export function describeStatus(v: CapsuleReminderView, nowMs: number): StatusLine {
  const facts = describeFacts(v.facts, nowMs)
  switch (v.status) {
    case 'off':
      return { label: '已关闭', tone: 'muted', detail: '这个会话的恢复胶囊提醒已关闭' }
    case 'idle':
      // 没存过胶囊又处于「无新进展」，说明这个会话里智能体根本还没有活动；存过的才有「自那以后」可言
      return { label: '无新进展', tone: 'muted', detail: v.facts.has_capsule ? `${facts}；自那以后智能体没有新的活动` : '智能体还没有任何活动' }
    case 'fresh': {
      const next = clockLabel(v.next_at, nowMs)
      return { label: '未到点', tone: 'ok', detail: [facts, next ? `最早 ${next} 到点` : ''].filter(Boolean).join('；') }
    }
    case 'due': {
      const why = v.reasons.map(r => r.text).join('；')
      const base = [facts, why].filter(Boolean).join('；')
      if (v.hold === 'snoozed') {
        const until = clockLabel(v.hold_until, nowMs)
        return { label: '已到点 · 静默中', tone: 'warn', detail: [base, until ? `稍后提醒到 ${until}` : '稍后提醒中'].filter(Boolean).join('；') }
      }
      if (v.hold === 'weekday') {
        const until = clockLabel(v.hold_until, nowMs)
        return { label: '已到点 · 今天不提醒', tone: 'warn', detail: [base, until ? `${until} 起再提醒` : '今天不在生效的星期里'].filter(Boolean).join('；') }
      }
      if (v.hold === 'outside_window') {
        const until = clockLabel(v.hold_until, nowMs)
        return { label: '已到点 · 不在时段内', tone: 'warn', detail: [base, until ? `${until} 起再提醒` : '不在生效时段里'].filter(Boolean).join('；') }
      }
      const channels = [v.agent ? '智能体' : '', v.user ? '黄条' : '', v.ntfy ? '手机推送' : ''].filter(Boolean)
      const e = v.effective
      // 没出声有两种原因：渠道本来就都关着，或者各渠道刚提醒过、还在冷却里；说错了会让人去找并不存在的冷却
      const quiet = e.agent_on || e.user_on || e.ntfy_on ? '各渠道都在冷却中' : '没有打开任何提醒渠道'
      return { label: '已到点', tone: 'due', detail: [base, channels.length ? `正在提醒：${channels.join('、')}` : quiet].filter(Boolean).join('；') }
    }
  }
}

export interface SnoozeOption {
  id: string
  label: string
  /** 推迟多少分钟；null = 今天不再提醒（until_end_of_day）。 */
  minutes: number | null
}

/** 黄条上「稍后」的选项（都在服务端允许的范围内）。 */
export const SNOOZE_OPTIONS: readonly SnoozeOption[] = [
  { id: '1h', label: '1 小时后再提醒', minutes: 60 },
  { id: '4h', label: '4 小时后再提醒', minutes: 240 },
  { id: 'today', label: '今天不再提醒', minutes: null },
]

/** 稍后提醒的请求体（服务端要求 minutes 与 until_end_of_day 二选一）。 */
export function snoozeBody(opt: SnoozeOption): { minutes: number } | { until_end_of_day: true } {
  return opt.minutes === null ? { until_end_of_day: true } : { minutes: opt.minutes }
}

/** 点「提醒智能体」之后的反馈：服务端说「已送进当前会话」还是「已排队等智能体下次取」。 */
export function nudgeMessage(delivered: unknown): string {
  return delivered === 'session' ? '已把提醒送给智能体' : '已留言给智能体，它下次回来时会看到'
}

// —— 覆盖编辑 ——

/** 三态：继承全局 / 开 / 关。 */
export type Tri = '' | 'on' | 'off'

export interface OverrideDraft {
  enabled: Tri
  agent_on: Tri
  user_on: Tri
  ntfy_on: Tri
  /** 是否为这个会话单独指定间隔 / 轮数，以及指定的值（文本，便于编辑）。 */
  interval_on: boolean
  interval_minutes: string
  turns_on: boolean
  turns: string
}

function triOf(v: boolean | undefined): Tri {
  return v === undefined ? '' : v ? 'on' : 'off'
}

function boolOf(t: Tri): boolean | undefined {
  return t === '' ? undefined : t === 'on'
}

/** 从已有覆盖（和这个会话此刻的生效值）生成编辑草稿：没覆盖的数值项预填生效值，方便在它上面改。 */
export function overrideToDraft(ov: CapsuleOverride | null, effective: CapsuleSettings): OverrideDraft {
  return {
    enabled: triOf(ov?.enabled),
    agent_on: triOf(ov?.agent_on),
    user_on: triOf(ov?.user_on),
    ntfy_on: triOf(ov?.ntfy_on),
    interval_on: ov?.interval_minutes !== undefined,
    interval_minutes: String(ov?.interval_minutes ?? effective.interval_minutes),
    turns_on: ov?.turns !== undefined,
    turns: String(ov?.turns ?? effective.turns),
  }
}

export interface DraftResult {
  /** 可以提交的覆盖；整条为空（等于清除覆盖）时是 null。 */
  override: CapsuleOverride | null
  /** 给用户看的一句话；没有错误时为空。 */
  error: string
}

/** 草稿 → 覆盖：数值项按服务端范围严格校验（越界不悄悄收进边界）；全部是「继承」就是清除。 */
export function draftToOverride(d: OverrideDraft, limits: CapsuleLimits): DraftResult {
  const out: CapsuleOverride = {}
  const en = boolOf(d.enabled)
  if (en !== undefined) out.enabled = en
  const ag = boolOf(d.agent_on)
  if (ag !== undefined) out.agent_on = ag
  const us = boolOf(d.user_on)
  if (us !== undefined) out.user_on = us
  const nt = boolOf(d.ntfy_on)
  if (nt !== undefined) out.ntfy_on = nt
  if (d.interval_on) {
    const r = limits.interval_minutes
    const t = d.interval_minutes.trim()
    const n = /^\d+$/.test(t) ? Number(t) : NaN
    if (!Number.isSafeInteger(n) || n < r.min || n > r.max) return { override: null, error: `间隔应在 ${r.min}~${r.max} 分钟之间（整数）` }
    out.interval_minutes = n
  }
  if (d.turns_on) {
    const r = limits.turns
    const t = d.turns.trim()
    const n = /^\d+$/.test(t) ? Number(t) : NaN
    if (!Number.isSafeInteger(n) || n < r.min || n > r.max) return { override: null, error: `轮数应在 ${r.min}~${r.max} 之间（整数）` }
    out.turns = n
  }
  return { override: isEmptyOverride(out) ? null : out, error: '' }
}

/** 覆盖的一句话摘要（清单里「已覆盖」标签的悬停说明）；没有覆盖返回空串。 */
export function describeOverride(ov: CapsuleOverride | null): string {
  if (isEmptyOverride(ov) || !ov) return ''
  const parts: string[] = []
  if (ov.enabled !== undefined) parts.push(ov.enabled ? '单独开启' : '单独关闭')
  if (ov.interval_minutes !== undefined) parts.push(`间隔 ${minutesLabel(ov.interval_minutes)}`)
  if (ov.turns !== undefined) parts.push(`每 ${ov.turns} 轮`)
  const ch = (name: string, v: boolean | undefined) => (v === undefined ? '' : `${name}${v ? '开' : '关'}`)
  const channels = [ch('智能体', ov.agent_on), ch('黄条', ov.user_on), ch('推送', ov.ntfy_on)].filter(Boolean)
  if (channels.length) parts.push(channels.join('、'))
  return parts.join('；')
}

/** 实时清单的整理：接口返回的 items，丢掉解析不了的。 */
export function normalizeReminderList(
  raw: unknown,
  defaults: CapsuleSettings,
  limits: CapsuleLimits,
): { items: CapsuleReminderView[]; enabled: boolean; windowDays: number; nowMs: number | null } {
  const r = isObject(raw) ? raw : {}
  const items: CapsuleReminderView[] = []
  if (Array.isArray(r.items)) {
    for (const it of r.items) {
      const v = normalizeReminderView(it, defaults, limits)
      if (v) items.push(v)
    }
  }
  const nowMs = typeof r.now === 'string' ? Date.parse(r.now) : NaN
  return {
    items,
    enabled: r.enabled !== false,
    windowDays: nonNegInt(r.window_days),
    nowMs: Number.isFinite(nowMs) ? nowMs : null,
  }
}
