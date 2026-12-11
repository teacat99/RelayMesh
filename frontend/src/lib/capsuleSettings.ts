// 恢复胶囊主动提醒（#348）的「配置」部分：类型、出厂回退值、容错整理与输入校验。对应 internal/capsule/config.go。
//
// 默认值与取值范围由服务端给出（prefs 里的 capsule_defaults / capsule_limits），界面不抄；这里的回退值只在第一次取到之前、
// 或服务端缺字段（旧版本、回滚）时顶替，免得界面出现 NaN 或空白。整理一律容错、绝不抛错：读到的是什么就尽量用，
// 不认识的取值落回默认。用户输入则相反：越界一律给出明确的提示而不是悄悄收进边界（与服务端 Validate 的口径一致）。
// 纯函数，不依赖 Vue，便于单元测试。

export interface CapsuleRange {
  min: number
  max: number
  default: number
}

/** 设置页与接口校验共用的取值范围（internal/capsule.Limits）。 */
export interface CapsuleLimits {
  interval_minutes: CapsuleRange
  turns: CapsuleRange
  cooldown_minutes: CapsuleRange
  /** 定点时刻的个数上限。 */
  max_fixed_times: number
  /** 「单个会话覆盖」的条数上限。 */
  max_overrides: number
  /** 「稍后提醒」一次最长能推多久（分钟）。 */
  snooze_max_minutes: number
  /** 「事件」规则的沉淀时间（分钟，只读）：保存胶囊之后不满这么久发生的锚点变化 / 阶段切换不算「保存之后又变了」。 */
  event_settle_minutes: number
}

/** 全局配置（internal/capsule.Settings）：每一项都有显式的值。 */
export interface CapsuleSettings {
  /** 总开关：关闭后不再给任何渠道提醒。 */
  enabled: boolean
  interval_on: boolean
  interval_minutes: number
  turns_on: boolean
  turns: number
  fixed_on: boolean
  /** 每天的定点时刻 "HH:MM"，升序、去重。 */
  fixed_times: string[]
  event_on: boolean
  window_on: boolean
  window_from: string
  /** "24:00" 表示当天结束；比起点小表示跨午夜。 */
  window_to: string
  /** 生效的星期（0 = 周日 … 6 = 周六），升序；服务端把「空」读成每天，这里总是非空。 */
  weekdays: number[]
  /** IANA 时区名；空 = 服务器本地时区。 */
  timezone: string
  cooldown_minutes: number
  agent_on: boolean
  user_on: boolean
  ntfy_on: boolean
}

/**
 * 单个会话对全局的覆盖：只有出现的字段才覆盖。interval_minutes / turns 出现就表示「这个会话按这个数值启用该规则」，
 * 即使全局把这条规则关着；其余的时间安排（时段 / 星期 / 冷却 / 定点 / 事件）一律用全局的。
 */
export interface CapsuleOverride {
  enabled?: boolean
  interval_minutes?: number
  turns?: number
  agent_on?: boolean
  user_on?: boolean
  ntfy_on?: boolean
}

export const ALL_WEEKDAYS: readonly number[] = [0, 1, 2, 3, 4, 5, 6]

export const CAPSULE_WINDOW_DEFAULT_FROM = '08:00'
export const CAPSULE_WINDOW_DEFAULT_TO = '24:00'

export const CAPSULE_FALLBACK_LIMITS: CapsuleLimits = {
  interval_minutes: { min: 15, max: 24 * 60, default: 120 },
  turns: { min: 2, max: 200, default: 8 },
  cooldown_minutes: { min: 5, max: 12 * 60, default: 30 },
  max_fixed_times: 8,
  max_overrides: 200,
  snooze_max_minutes: 7 * 24 * 60,
  event_settle_minutes: 10,
}

/** 出厂默认的回退值（与 internal/capsule.Defaults() 一致；真正的默认以服务端给的 capsule_defaults 为准）。 */
export function capsuleFallbackDefaults(): CapsuleSettings {
  return {
    enabled: true,
    interval_on: true,
    interval_minutes: 120,
    turns_on: true,
    turns: 8,
    fixed_on: false,
    fixed_times: [],
    event_on: true,
    window_on: false,
    window_from: CAPSULE_WINDOW_DEFAULT_FROM,
    window_to: CAPSULE_WINDOW_DEFAULT_TO,
    weekdays: [...ALL_WEEKDAYS],
    timezone: '',
    cooldown_minutes: 30,
    agent_on: true,
    user_on: false,
    ntfy_on: false,
  }
}

function cloneLimits(l: CapsuleLimits): CapsuleLimits {
  return {
    ...l,
    interval_minutes: { ...l.interval_minutes },
    turns: { ...l.turns },
    cooldown_minutes: { ...l.cooldown_minutes },
  }
}

export function capsuleFallbackLimits(): CapsuleLimits {
  return cloneLimits(CAPSULE_FALLBACK_LIMITS)
}

function isObject(v: unknown): v is Record<string, unknown> {
  return !!v && typeof v === 'object' && !Array.isArray(v)
}

function posInt(v: unknown, fallback: number): number {
  return typeof v === 'number' && Number.isInteger(v) && v > 0 ? v : fallback
}

function boolOr(v: unknown, fallback: boolean): boolean {
  return typeof v === 'boolean' ? v : fallback
}

function rangeOf(v: unknown, fb: CapsuleRange): CapsuleRange {
  if (!isObject(v)) return { ...fb }
  const min = posInt(v.min, fb.min)
  const max = posInt(v.max, fb.max)
  const def = posInt(v.default, fb.default)
  // 范围自相矛盾（旧服务端、手改的响应）：整段回退，免得下拉框 / 校验出现「最小大于最大」
  if (min > max || def < min || def > max) return { ...fb }
  return { min, max, default: def }
}

/** 把接口里的取值范围整理成界面用的形状：缺字段 / 自相矛盾的段落退回回退值，绝不抛错。 */
export function normalizeCapsuleLimits(raw: unknown): CapsuleLimits {
  const fb = CAPSULE_FALLBACK_LIMITS
  if (!isObject(raw)) return cloneLimits(fb)
  return {
    interval_minutes: rangeOf(raw.interval_minutes, fb.interval_minutes),
    turns: rangeOf(raw.turns, fb.turns),
    cooldown_minutes: rangeOf(raw.cooldown_minutes, fb.cooldown_minutes),
    max_fixed_times: posInt(raw.max_fixed_times, fb.max_fixed_times),
    max_overrides: posInt(raw.max_overrides, fb.max_overrides),
    snooze_max_minutes: posInt(raw.snooze_max_minutes, fb.snooze_max_minutes),
    event_settle_minutes: posInt(raw.event_settle_minutes, fb.event_settle_minutes),
  }
}

function intIn(v: unknown, r: CapsuleRange, fallback: number): number {
  return typeof v === 'number' && Number.isInteger(v) && v >= r.min && v <= r.max ? v : fallback
}

/**
 * 解析 "HH:MM" 为当天的第几分钟（00:00~23:59）；allow24 为真时也接受 "24:00"（= 1440，只用于生效时段的结束）。
 * 与服务端 capsule.ParseClock 同口径：必须正好五个字符、冒号在中间。
 */
export function parseClock(s: unknown, allow24 = false): number | null {
  if (typeof s !== 'string') return null
  const t = s.trim()
  if (t.length !== 5 || t[2] !== ':') return null
  const hs = t.slice(0, 2)
  const ms = t.slice(3)
  if (!/^\d\d$/.test(hs) || !/^\d\d$/.test(ms)) return null
  const h = Number(hs)
  const m = Number(ms)
  if (m > 59) return null
  if (h === 24 && m === 0 && allow24) return 24 * 60
  if (h > 23) return null
  return h * 60 + m
}

/** 把当天的第几分钟写成 "HH:MM"（1440 写成 "24:00"）。 */
export function formatClock(min: number): string {
  const h = Math.floor(min / 60)
  const m = min % 60
  return `${h < 10 ? '0' : ''}${h}:${m < 10 ? '0' : ''}${m}`
}

/** 定点时刻：丢掉非法的、去重、升序、截到上限。 */
export function normalizeFixedTimes(raw: unknown, max: number): string[] {
  if (!Array.isArray(raw)) return []
  const mins = new Set<number>()
  for (const t of raw) {
    const m = parseClock(t, false)
    if (m !== null) mins.add(m)
  }
  return [...mins].sort((a, b) => a - b).slice(0, max).map(formatClock)
}

/** 星期：只留 0~6 的整数、去重、升序；空（或全被丢掉）读成每天，与服务端 Normalize 一致。 */
export function normalizeWeekdays(raw: unknown): number[] {
  const days = new Set<number>()
  if (Array.isArray(raw)) {
    for (const d of raw) if (typeof d === 'number' && Number.isInteger(d) && d >= 0 && d <= 6) days.add(d)
  }
  const out = [...days].sort((a, b) => a - b)
  return out.length ? out : [...ALL_WEEKDAYS]
}

/**
 * 把接口里的全局配置整理成界面用的形状：缺字段（旧服务端、回滚、以后新增字段）落在 defaults 上，不认识的取值也落在 defaults 上，绝不抛错。
 * 数值按服务端给的范围检查（越界不是「收到边界」，而是视为损坏、用默认值），免得界面显示一个服务端不会接受的数。
 */
export function normalizeCapsuleSettings(raw: unknown, defaults: CapsuleSettings, limits: CapsuleLimits): CapsuleSettings {
  const d = defaults
  if (!isObject(raw)) return { ...d, fixed_times: [...d.fixed_times], weekdays: [...d.weekdays] }
  const from = parseClock(raw.window_from, false)
  const to = parseClock(raw.window_to, true)
  const windowOk = from !== null && to !== null && from !== to
  return {
    enabled: boolOr(raw.enabled, d.enabled),
    interval_on: boolOr(raw.interval_on, d.interval_on),
    interval_minutes: intIn(raw.interval_minutes, limits.interval_minutes, d.interval_minutes),
    turns_on: boolOr(raw.turns_on, d.turns_on),
    turns: intIn(raw.turns, limits.turns, d.turns),
    fixed_on: boolOr(raw.fixed_on, d.fixed_on),
    fixed_times: 'fixed_times' in raw ? normalizeFixedTimes(raw.fixed_times, limits.max_fixed_times) : [...d.fixed_times],
    event_on: boolOr(raw.event_on, d.event_on),
    window_on: boolOr(raw.window_on, d.window_on),
    window_from: windowOk ? formatClock(from) : d.window_from,
    window_to: windowOk ? formatClock(to) : d.window_to,
    weekdays: 'weekdays' in raw ? normalizeWeekdays(raw.weekdays) : [...d.weekdays],
    timezone: typeof raw.timezone === 'string' ? raw.timezone.trim() : d.timezone,
    cooldown_minutes: intIn(raw.cooldown_minutes, limits.cooldown_minutes, d.cooldown_minutes),
    agent_on: boolOr(raw.agent_on, d.agent_on),
    user_on: boolOr(raw.user_on, d.user_on),
    ntfy_on: boolOr(raw.ntfy_on, d.ntfy_on),
  }
}

/** 单个覆盖：只保留类型对、范围内的字段；整条为空返回 null（调用方应丢掉它）。 */
export function normalizeCapsuleOverride(raw: unknown, limits: CapsuleLimits): CapsuleOverride | null {
  if (!isObject(raw)) return null
  const out: CapsuleOverride = {}
  if (typeof raw.enabled === 'boolean') out.enabled = raw.enabled
  if (typeof raw.interval_minutes === 'number' && Number.isInteger(raw.interval_minutes)) {
    const r = limits.interval_minutes
    if (raw.interval_minutes >= r.min && raw.interval_minutes <= r.max) out.interval_minutes = raw.interval_minutes
  }
  if (typeof raw.turns === 'number' && Number.isInteger(raw.turns)) {
    const r = limits.turns
    if (raw.turns >= r.min && raw.turns <= r.max) out.turns = raw.turns
  }
  if (typeof raw.agent_on === 'boolean') out.agent_on = raw.agent_on
  if (typeof raw.user_on === 'boolean') out.user_on = raw.user_on
  if (typeof raw.ntfy_on === 'boolean') out.ntfy_on = raw.ntfy_on
  return isEmptyOverride(out) ? null : out
}

export function isEmptyOverride(o: CapsuleOverride | null | undefined): boolean {
  return !o || Object.keys(o).length === 0
}

/** 整张覆盖表（键是工作流编号）：丢掉空的与键不合法的。 */
export function normalizeCapsuleOverrides(raw: unknown, limits: CapsuleLimits): Record<string, CapsuleOverride> {
  const out: Record<string, CapsuleOverride> = {}
  if (!isObject(raw)) return out
  for (const [wf, v] of Object.entries(raw)) {
    if (!wf.trim()) continue
    const ov = normalizeCapsuleOverride(v, limits)
    if (ov) out[wf] = ov
  }
  return out
}

/** 两份配置是否相同（界面用来判断「有没有改动」，不依赖键的顺序）。 */
export function sameCapsuleSettings(a: CapsuleSettings, b: CapsuleSettings): boolean {
  return (
    a.enabled === b.enabled &&
    a.interval_on === b.interval_on &&
    a.interval_minutes === b.interval_minutes &&
    a.turns_on === b.turns_on &&
    a.turns === b.turns &&
    a.fixed_on === b.fixed_on &&
    a.event_on === b.event_on &&
    a.window_on === b.window_on &&
    a.window_from === b.window_from &&
    a.window_to === b.window_to &&
    a.timezone === b.timezone &&
    a.cooldown_minutes === b.cooldown_minutes &&
    a.agent_on === b.agent_on &&
    a.user_on === b.user_on &&
    a.ntfy_on === b.ntfy_on &&
    a.fixed_times.length === b.fixed_times.length &&
    a.fixed_times.every((t, i) => t === b.fixed_times[i]) &&
    a.weekdays.length === b.weekdays.length &&
    a.weekdays.every((d, i) => d === b.weekdays[i])
  )
}

// —— 输入校验（用户在表单里敲的值）——

export interface Parsed<T> {
  value?: T
  /** 给用户看的一句话；没有错误时为空。 */
  error: string
}

/** 把输入框里的文字解析成范围内的整数；空、小数、越界都给出明确的提示（不悄悄收进边界）。 */
export function parseIntInRange(text: string, range: CapsuleRange, unit: string): Parsed<number> {
  const t = text.trim()
  const hint = `应在 ${range.min}~${range.max} ${unit}之间（整数）`
  if (!/^\d+$/.test(t)) return { error: hint }
  const n = Number(t)
  if (!Number.isSafeInteger(n) || n < range.min || n > range.max) return { error: hint }
  return { value: n, error: '' }
}

/** 添加一个定点时刻：格式不对、重复、超过个数上限都给出提示；成功返回新的升序列表。 */
export function addFixedTime(times: readonly string[], input: string, max: number): Parsed<string[]> {
  const m = parseClock(input, false)
  if (m === null) return { error: '时刻应写成 HH:MM（00:00~23:59）' }
  const label = formatClock(m)
  if (times.includes(label)) return { error: `${label} 已经添加过了` }
  if (times.length >= max) return { error: `定点时刻最多 ${max} 个` }
  const next = [...times, label].sort()
  return { value: next, error: '' }
}

export function removeFixedTime(times: readonly string[], time: string): string[] {
  return times.filter(t => t !== time)
}

/**
 * 生效时段的两个端点（来自两个时间输入框）：起点必须是 00:00~23:59，终点可以是 24:00，且不能与起点相同。
 * 终点 "00:00" 与 "24:00" 是同一个意思（到当天结束），统一存成 "24:00"——起点不是 00:00 时二者等价；
 * 起点也是 00:00 就成了「全天」，等于没开时段，按「起点与终点不能相同」处理。
 */
export function parseWindow(fromText: string, toText: string): Parsed<{ window_from: string; window_to: string }> {
  const from = parseClock(fromText, false)
  let to = parseClock(toText, true)
  if (from === null || to === null) return { error: '生效时段应写成 HH:MM' }
  if (to === 0) to = 24 * 60
  if (from === to || (from === 0 && to === 24 * 60)) return { error: '生效时段的起点与终点不能相同' }
  return { value: { window_from: formatClock(from), window_to: formatClock(to) }, error: '' }
}

/** 时间输入框（type=time，值恒为 24 小时制 HH:MM）显示用：24:00 显示成 00:00。 */
export function windowEndToInput(to: string): string {
  return to === '24:00' ? '00:00' : to
}

/** 星期的显示顺序（周一在前）与名字。 */
export const WEEKDAY_BUTTONS: ReadonlyArray<{ day: number; label: string; long: string }> = [
  { day: 1, label: '一', long: '周一' },
  { day: 2, label: '二', long: '周二' },
  { day: 3, label: '三', long: '周三' },
  { day: 4, label: '四', long: '周四' },
  { day: 5, label: '五', long: '周五' },
  { day: 6, label: '六', long: '周六' },
  { day: 0, label: '日', long: '周日' },
]

/**
 * 切换某一天；会让选中集合变空时返回 null（调用方忽略这次点击）：服务端把「空」读成每天，
 * 界面上「全部取消」却意味着「一天都不要」，两种理解会让人以为设置反了。
 */
export function toggleWeekday(days: readonly number[], day: number): number[] | null {
  const next = days.includes(day) ? days.filter(d => d !== day) : [...days, day]
  if (next.length === 0) return null
  return next.sort((a, b) => a - b)
}

/** 星期集合的一句话：每天 / 工作日 / 周末 / 逐个列出。 */
export function describeWeekdays(days: readonly number[]): string {
  const set = new Set(days)
  if (set.size === 0 || set.size === 7) return '每天'
  const work = [1, 2, 3, 4, 5]
  if (set.size === 5 && work.every(d => set.has(d))) return '工作日'
  if (set.size === 2 && set.has(0) && set.has(6)) return '周末'
  return WEEKDAY_BUTTONS.filter(b => set.has(b.day))
    .map(b => b.long)
    .join('、')
}

/** 时长的写法：整小时写「N 小时」，其余写「N 分钟」（与「指派久无人接」的阈值同一种写法）。 */
export function minutesLabel(minutes: number): string {
  return minutes >= 60 && minutes % 60 === 0 ? `${minutes / 60} 小时` : `${minutes} 分钟`
}

/** 浏览器所在的时区（IANA 名）；取不到返回空串。 */
export function browserTimeZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || ''
  } catch {
    return ''
  }
}

const COMMON_TIME_ZONES: readonly string[] = [
  'Asia/Shanghai',
  'Asia/Hong_Kong',
  'Asia/Taipei',
  'Asia/Tokyo',
  'Asia/Seoul',
  'Asia/Singapore',
  'Asia/Kolkata',
  'Asia/Dubai',
  'Europe/London',
  'Europe/Paris',
  'Europe/Berlin',
  'America/New_York',
  'America/Chicago',
  'America/Los_Angeles',
  'Australia/Sydney',
  'UTC',
]

/** 时区输入框的候选：浏览器支持时给全量 IANA 名，否则给一份常用清单。 */
export function timeZoneChoices(): string[] {
  try {
    const f = (Intl as unknown as { supportedValuesOf?: (key: string) => string[] }).supportedValuesOf
    const all = typeof f === 'function' ? f.call(Intl, 'timeZone') : []
    if (Array.isArray(all) && all.length > 0) return all.includes('UTC') ? all : [...all, 'UTC']
  } catch {
    // 落到常用清单
  }
  return [...COMMON_TIME_ZONES]
}

/** 这个名字浏览器认不认（只用来给输入框一个即时的提示；最终以服务端校验为准）。 */
export function isKnownTimeZone(name: string): boolean {
  if (!name.trim()) return true
  try {
    new Intl.DateTimeFormat('en-US', { timeZone: name.trim() })
    return true
  } catch {
    return false
  }
}

/**
 * 一条配置的一句话摘要（设置卡片顶部）：满足哪些规则就提醒、提醒谁、什么时段与星期生效。
 * 不展示的东西不写（没开的规则、没打开的时段限制），免得一句话里满是「关」。
 */
export function summarizeCapsule(c: CapsuleSettings): string {
  if (!c.enabled) return '恢复胶囊提醒已关闭'
  const rules: string[] = []
  if (c.interval_on) rules.push(`距上次保存超过 ${minutesLabel(c.interval_minutes)}`)
  if (c.turns_on) rules.push(`累计 ${c.turns} 轮`)
  if (c.fixed_on && c.fixed_times.length > 0) rules.push(`每天 ${c.fixed_times.join('、')} 之后还没保存`)
  if (c.event_on) rules.push('阶段切换 / 交付锚点变化')
  const channels: string[] = []
  if (c.agent_on) channels.push('智能体')
  if (c.user_on) channels.push('网页黄条')
  if (c.ntfy_on) channels.push('手机推送')
  const parts: string[] = []
  parts.push(rules.length ? `满足任一条即提醒：${rules.join('、')}` : '没有开启任何触发规则')
  parts.push(channels.length ? `提醒：${channels.join('、')}` : '没有打开任何提醒渠道')
  const when: string[] = []
  if (c.window_on) when.push(`${c.window_from}–${c.window_to}`)
  const days = describeWeekdays(c.weekdays)
  if (days !== '每天') when.push(days)
  if (when.length) parts.push(`仅在 ${when.join('、')}`)
  return parts.join(' · ')
}
