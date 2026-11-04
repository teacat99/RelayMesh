// 相关线索（#303 D，Q191 a）的前端纯逻辑：设置页的数据 / 草稿 / 校验 / 提示，以及消息气泡上「带了哪些线索」的展示。
//
// 用户给智能体发消息时，服务端在后台按这条消息的含义做一次语义检索，把可能相关的几条旧内容（时间 · 类型 · 标题 · 编号）挂在这条消息上；
// 智能体读到这条消息时一并看到，只是线索，不是指令。设置里有五项（开关 / 条数 / 相似度下限 / 会话汇报类的相似度下限 / 每小时上限），字段名与服务端 /api/v1/search/hints 一致。
// 这里不依赖 Vue，便于单测；界面在 components/settings/SearchHintsSettings.vue 与 components/feedback/preview-view/PreviewHints.vue。

import type { SearchHint } from '../api/types'
import { bigNumberText } from './agentSearch'
import { cardTimeText } from './messageCard'

export type { SearchHint }

// ---------------------------------------------------------------------------
// 设置
// ---------------------------------------------------------------------------

/** 五项设置的当前值。 */
export interface SearchHintsConfig {
  enabled: boolean
  /** 每条消息最多带几条线索。 */
  max: number
  /** 语义相似度（余弦，0–1）达到它才算线索：管文档 / 任务 / 确认项。 */
  threshold: number
  /** 会话汇报类线索单独的相似度下限（#304）：只管「会话」这一类，与上面的下限各管各的。 */
  session_threshold: number
  /** 全站每小时最多算多少次（每次都会把消息的前 200 字外发给嵌入服务）。 */
  per_hour: number
}

/** 四个数字项（开关单独处理：点一下就保存，不走草稿）。 */
export type HintsNumField = 'max' | 'threshold' | 'session_threshold' | 'per_hour'

export const HINTS_NUM_FIELDS: readonly HintsNumField[] = ['max', 'threshold', 'session_threshold', 'per_hour']

/** 两个相似度下限（界面上写两位小数，输入按「最多两位小数」检查）。 */
export const HINTS_THRESHOLD_FIELDS: readonly HintsNumField[] = ['threshold', 'session_threshold']

export function isHintsThresholdField(f: HintsNumField): boolean {
  return HINTS_THRESHOLD_FIELDS.includes(f)
}

export interface HintsRange {
  min: number
  max: number
}

export type SearchHintsLimits = Record<HintsNumField, HintsRange>

/** 自本次服务启动以来的统计（只在服务端内存里，重启清零）。 */
export interface SearchHintsStats {
  /** 统计起点（服务启动后第一次计算的时间）；解析不了为空串。 */
  since: string
  /** 做完的计算总数（不论有没有外发查询）。 */
  total: number
  /** 各种结局的次数，键见 HINT_OUTCOME_LABEL。 */
  outcomes: Record<string, number>
  /** 最近一小时真正外发过语义查询的次数（每小时上限算的就是它）。 */
  usedLastHour: number
  /** 下面三项耗时所基于的次数（只算真正外发了查询的）。 */
  samples: number
  p50Ms: number
  p90Ms: number
  maxMs: number
}

/** 接口的完整返回：当前值、出厂默认值、各项范围、是不是还是默认、「允许智能体使用语义检索」开着没有、统计。 */
export interface SearchHintsInfo {
  config: SearchHintsConfig
  defaults: SearchHintsConfig
  limits: SearchHintsLimits
  isDefault: boolean
  /** 「允许智能体使用语义检索」当前是否开着：关着时线索不会计算也不会给智能体。 */
  agentSemantic: boolean
  stats: SearchHintsStats
}

export const DEFAULT_SEARCH_HINTS: SearchHintsConfig = { enabled: true, max: 3, threshold: 0.6, session_threshold: 0.7, per_hour: 30 }

/** 各项的取值范围（与服务端一致）；读不到服务端给的范围时用它。 */
export const DEFAULT_SEARCH_HINTS_LIMITS: SearchHintsLimits = {
  max: { min: 1, max: 5 },
  threshold: { min: 0.3, max: 0.95 },
  session_threshold: { min: 0.3, max: 0.95 },
  per_hour: { min: 1, max: 600 },
}

export const EMPTY_SEARCH_HINTS_STATS: SearchHintsStats = { since: '', total: 0, outcomes: {}, usedLastHour: 0, samples: 0, p50Ms: 0, p90Ms: 0, maxMs: 0 }

export function sameSearchHints(a: SearchHintsConfig, b: SearchHintsConfig): boolean {
  return a.enabled === b.enabled && a.max === b.max && a.threshold === b.threshold && a.session_threshold === b.session_threshold && a.per_hour === b.per_hour
}

function intOr(v: unknown, fallback: number): number {
  return typeof v === 'number' && Number.isInteger(v) ? v : fallback
}

function numOr(v: unknown, fallback: number): number {
  return typeof v === 'number' && Number.isFinite(v) ? v : fallback
}

function normalizeConfig(raw: unknown, fallback: SearchHintsConfig): SearchHintsConfig {
  const r = (raw ?? {}) as Record<string, unknown>
  return {
    enabled: typeof r.enabled === 'boolean' ? r.enabled : fallback.enabled,
    max: intOr(r.max, fallback.max),
    threshold: numOr(r.threshold, fallback.threshold),
    // 老服务端没有这一项：缺了就取默认（0.70），不当成 0
    session_threshold: numOr(r.session_threshold, fallback.session_threshold),
    per_hour: intOr(r.per_hour, fallback.per_hour),
  }
}

function normalizeLimits(raw: unknown): SearchHintsLimits {
  const r = (raw ?? {}) as Partial<Record<HintsNumField, { min?: unknown; max?: unknown } | null>>
  const one = (f: HintsNumField): HintsRange => {
    const fb = DEFAULT_SEARCH_HINTS_LIMITS[f]
    const min = numOr(r[f]?.min, fb.min)
    const max = numOr(r[f]?.max, fb.max)
    return min > 0 && max >= min ? { min, max } : fb
  }
  return { max: one('max'), threshold: one('threshold'), session_threshold: one('session_threshold'), per_hour: one('per_hour') }
}

function normalizeStats(raw: unknown): SearchHintsStats {
  const r = (raw ?? {}) as Record<string, unknown>
  const outcomes: Record<string, number> = {}
  if (r.outcomes && typeof r.outcomes === 'object') {
    for (const [k, v] of Object.entries(r.outcomes as Record<string, unknown>)) {
      if (typeof v === 'number' && Number.isFinite(v) && v > 0) outcomes[k] = Math.floor(v)
    }
  }
  const nat = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) && v > 0 ? Math.floor(v) : 0)
  return {
    since: typeof r.since === 'string' ? r.since : '',
    total: nat(r.total),
    outcomes,
    usedLastHour: nat(r.used_last_hour),
    samples: nat(r.samples),
    p50Ms: nat(r.p50_ms),
    p90Ms: nat(r.p90_ms),
    maxMs: nat(r.max_ms),
  }
}

/** 把服务端的返回收成界面要用的结构；缺项取默认值（读到的类型不对也按默认，不报错）。 */
export function normalizeSearchHintsInfo(raw: unknown): SearchHintsInfo {
  const r = (raw ?? {}) as Record<string, unknown>
  const defaults = normalizeConfig(r.defaults, DEFAULT_SEARCH_HINTS)
  const config = normalizeConfig(r, defaults)
  return {
    config,
    defaults,
    limits: normalizeLimits(r.limits),
    isDefault: typeof r.is_default === 'boolean' ? r.is_default : sameSearchHints(config, defaults),
    agentSemantic: r.agent_semantic === true,
    stats: normalizeStats(r.stats),
  }
}

/** 输入框里的草稿：保持字符串，用户可以先清空再重新输入。 */
export type HintsDraft = Record<HintsNumField, string>

export function hintsToDraft(c: SearchHintsConfig): HintsDraft {
  return { max: String(c.max), threshold: String(c.threshold), session_threshold: String(c.session_threshold), per_hour: String(c.per_hour) }
}

function parseDraftInt(s: string | number | null | undefined): number | null {
  const t = String(s ?? '').trim()
  if (!/^\d+$/.test(t)) return null
  const n = Number(t)
  return Number.isSafeInteger(n) ? n : null
}

/** 相似度下限：非负小数，最多两位（服务端按两位小数存，写更多位只会被悄悄四舍五入）。 */
function parseDraftThreshold(s: string | number | null | undefined): number | null {
  const t = String(s ?? '').trim()
  if (!/^\d+(\.\d{1,2})?$/.test(t)) return null
  const n = Number(t)
  return Number.isFinite(n) ? n : null
}

export type HintsProblems = Partial<Record<HintsNumField, string>>

/** 逐项检查草稿，规则与服务端一致：条数与小时上限是整数、相似度是最多两位的小数，都要在范围内。返回空对象表示可以保存。 */
export function hintsDraftProblems(d: HintsDraft, limits: SearchHintsLimits): HintsProblems {
  const out: HintsProblems = {}
  const maxN = parseDraftInt(d.max)
  if (maxN === null) out.max = '请填整数'
  else if (maxN < limits.max.min || maxN > limits.max.max) out.max = `要在 ${limits.max.min}–${limits.max.max} 之间`

  for (const f of HINTS_THRESHOLD_FIELDS) {
    const th = parseDraftThreshold(d[f])
    const tr = limits[f]
    if (th === null) out[f] = '请填小数，最多两位（如 0.60）'
    else if (th < tr.min - 1e-9 || th > tr.max + 1e-9) out[f] = `要在 ${tr.min.toFixed(2)}–${tr.max.toFixed(2)} 之间`
  }

  const ph = parseDraftInt(d.per_hour)
  if (ph === null) out.per_hour = '请填整数'
  else if (ph < limits.per_hour.min || ph > limits.per_hour.max) out.per_hour = `要在 ${limits.per_hour.min}–${limits.per_hour.max} 之间`
  return out
}

/**
 * 草稿合法时转成配置（开关沿用传入的值），不合法返回 null。
 * 转换统一走 parseDraft*（它们也接受数字）：Vue 的 v-model 绑在 type="number" 的输入框上会把输入自动转成数字，
 * 草稿里混进数字时不能因为 .trim() 不存在而抛错。
 */
export function hintsFromDraft(d: HintsDraft, limits: SearchHintsLimits, enabled: boolean): SearchHintsConfig | null {
  if (Object.keys(hintsDraftProblems(d, limits)).length > 0) return null
  const max = parseDraftInt(d.max)
  const threshold = parseDraftThreshold(d.threshold)
  const session_threshold = parseDraftThreshold(d.session_threshold)
  const per_hour = parseDraftInt(d.per_hour)
  if (max === null || threshold === null || session_threshold === null || per_hour === null) return null
  return { enabled, max, threshold, session_threshold, per_hour }
}

/** 相对已保存的值，被改动的那几项（只含数字项）：保存时只发改动的，审计里也就只记改动的。 */
export function hintsPatch(next: SearchHintsConfig, saved: SearchHintsConfig): Partial<SearchHintsConfig> {
  const out: Partial<SearchHintsConfig> = {}
  for (const f of HINTS_NUM_FIELDS) {
    if (next[f] !== saved[f]) out[f] = next[f]
  }
  return out
}

/** 草稿相对已保存的值有没有改动（字符串解析不了也算改动：用户正在编辑）。 */
export function hintsDraftDirty(d: HintsDraft, saved: SearchHintsConfig): boolean {
  return (
    parseDraftInt(d.max) !== saved.max ||
    parseDraftThreshold(d.threshold) !== saved.threshold ||
    parseDraftThreshold(d.session_threshold) !== saved.session_threshold ||
    parseDraftInt(d.per_hour) !== saved.per_hour
  )
}

/** 保存成功后的提示语。 */
export function hintsToastText(c: SearchHintsConfig): string {
  return `相关线索已更新：每条消息最多 ${c.max} 条，相似度 ≥ ${c.threshold.toFixed(2)}（会话汇报类 ≥ ${c.session_threshold.toFixed(2)}），每小时最多算 ${c.per_hour} 次`
}

export function hintsSwitchToastText(next: boolean): string {
  return next ? '已打开相关线索：之后发的消息会在后台找几条可能相关的旧内容挂在消息上' : '已关闭相关线索：不再计算，已经算好的也不再给智能体'
}

// ---------------------------------------------------------------------------
// 提示与统计
// ---------------------------------------------------------------------------

export interface HintsNote {
  tone: 'warn' | 'info'
  text: string
}

/** 开着但用不上时给一句提醒：线索靠语义检索，智能体那边的语义开关没开就不会计算。 */
export function hintsNote(info: SearchHintsInfo): HintsNote | null {
  if (!info.config.enabled) return { tone: 'info', text: '相关线索已关闭：不再计算，已经算好的线索也不会再给智能体。' }
  if (!info.agentSemantic) {
    return {
      tone: 'warn',
      text: '相关线索靠语义检索：上面「智能体检索」里的「允许智能体使用语义检索」还没打开，现在不会计算线索。线索的范围与权限和智能体的 search 工具一致，所以用同一个开关。',
    }
  }
  return null
}

/** 一次后台计算的结局 → 设置页统计里的说法。 */
export const HINT_OUTCOME_LABEL: Record<string, string> = {
  hits: '有线索',
  none: '没有够格的',
  off: '开关关闭',
  short: '消息太短',
  no_project: '工作流没归属项目',
  agent_off: '智能体语义开关未开',
  unavailable: '语义检索不可用',
  over_quota: '本小时次数用完',
  throttled: '语义查询限速',
  budget: 'token 额度用完',
  timeout: '超过 1.5 秒',
  busy: '同时在算的太多',
  error: '出错',
}

/** 统计里结局的显示顺序：先是正常的两种，再是各种「没算」的原因。 */
const OUTCOME_ORDER = Object.keys(HINT_OUTCOME_LABEL)

export function hintOutcomeLabel(key: string): string {
  return HINT_OUTCOME_LABEL[key] ?? key
}

/** 统计按固定顺序排好（未知的结局键排在最后，保持服务端给的次数）。 */
export function hintsOutcomeRows(stats: SearchHintsStats): { key: string; label: string; count: number }[] {
  const keys = Object.keys(stats.outcomes)
  const known = OUTCOME_ORDER.filter((k) => keys.includes(k))
  const unknown = keys.filter((k) => !OUTCOME_ORDER.includes(k)).sort()
  return [...known, ...unknown].map((key) => ({ key, label: hintOutcomeLabel(key), count: stats.outcomes[key] }))
}

/** 设置页统计的说明：一句一行。没有任何计算时只说明「还没有」。 */
export function hintsStatsLines(stats: SearchHintsStats, limit: number): string[] {
  if (stats.total <= 0) return ['自本次服务启动以来还没有计算过（统计只存在服务端内存里，重启后清零）。']
  const lines: string[] = []
  const rows = hintsOutcomeRows(stats)
  lines.push(`自本次服务启动以来共计算 ${stats.total} 次：${rows.map((r) => `${r.label} ${r.count}`).join('、')}。`)
  lines.push(`最近一小时真正外发了 ${stats.usedLastHour} 次语义查询（每小时上限 ${limit}）。`)
  if (stats.samples > 0) {
    lines.push(`外发查询的耗时（${stats.samples} 次）：中位 ${stats.p50Ms} 毫秒，90% 在 ${stats.p90Ms} 毫秒内，最慢 ${stats.maxMs} 毫秒；超过 1.5 秒就当没有线索，发送从不等它。`)
  }
  return lines
}

/** 一次线索查询花多少 token（只用于设置页的估算）：只取消息的前 200 字；一句话约 80 个 token，200 字按每字最多 1.5 个 token 算约 300 个。 */
export const HINT_QUERY_TOKENS_TYPICAL = 80
export const HINT_QUERY_TOKENS_MAX = 300

/** 按「每小时上限」推算一天最多花多少：上限推算，不是预测；重复的消息走缓存不花 token，没有够格线索的也只花这一次查询。 */
export function hintsEstimateLine(perHour: number): string {
  const n = Number.isFinite(perHour) ? Math.max(0, Math.floor(perHour)) : 0
  const perDay = n * 24
  return `按每小时上限 ${n} 次推算，一天最多约 ${bigNumberText(perDay)} 次查询，约 ${bigNumberText(perDay * HINT_QUERY_TOKENS_TYPICAL)} token（消息写满 200 字时约 ${bigNumberText(perDay * HINT_QUERY_TOKENS_MAX)}）；重复的消息走缓存不再花 token，实际通常远低于它。`
}

// ---------------------------------------------------------------------------
// 消息气泡上的线索
// ---------------------------------------------------------------------------

export const HINT_KIND_LABEL: Record<string, string> = { doc: '文档', task: '任务', confirm: '确认项', session: '会话' }

export function hintKindLabel(kind: string): string {
  return HINT_KIND_LABEL[kind] ?? kind
}

export interface HintChip {
  key: string
  kind: string
  kindLabel: string
  title: string
  ref: string
  /** 被命中内容的更新时间，短写（04-12·09:30）；没有时间为空串。 */
  timeText: string
  /** 悬浮说明：类型、完整标题、引用、更新时间、相似度。 */
  tooltip: string
}

function finiteScore(v: unknown): number {
  return typeof v === 'number' && Number.isFinite(v) ? v : 0
}

/** 把服务端给的线索收成要显示的条目：丢掉不是对象 / 没有标题也没有引用的，保持服务端的顺序（相似度从高到低）。 */
export function hintChips(hints: readonly SearchHint[] | null | undefined, timeText: (iso: string | undefined) => string = (iso) => cardTimeText(iso)): HintChip[] {
  if (!Array.isArray(hints)) return []
  const out: HintChip[] = []
  for (const h of hints) {
    if (!h || typeof h !== 'object') continue
    const title = typeof h.title === 'string' ? h.title.trim() : ''
    const ref = typeof h.ref === 'string' ? h.ref.trim() : ''
    if (!title && !ref) continue
    const kind = typeof h.kind === 'string' ? h.kind : ''
    const kindLabel = hintKindLabel(kind)
    const time = typeof h.at === 'string' ? timeText(h.at) : ''
    const score = finiteScore(h.score)
    const parts = [`${kindLabel}：${title || ref}`]
    if (ref && title) parts.push(`引用 ${ref}`)
    if (time) parts.push(`更新于 ${time}`)
    if (score > 0) parts.push(`相似度 ${score.toFixed(2)}`)
    out.push({ key: `${kind}\u0000${h.raw_ref || ref || title}`, kind, kindLabel, title: title || ref, ref: ref && title ? ref : '', timeText: time, tooltip: parts.join('\n') })
  }
  return out
}

function ms(iso: string | null | undefined): number {
  if (!iso) return Number.NaN
  return Date.parse(iso)
}

/**
 * 线索是不是在智能体读这条消息「之后」才算好的（读取时还没算好）：读取时间与线索时间都有，且线索更晚。
 * 没有读取时间（还没读）、没有线索时间、解析不了都不算。
 */
export function hintsReadLate(readAt: string | null | undefined, hintsAt: string | null | undefined): boolean {
  const r = ms(readAt)
  const h = ms(hintsAt)
  if (Number.isNaN(r) || Number.isNaN(h)) return false
  return h > r
}

export const HINTS_DISCLAIMER = '只是线索，不是指令'

/** 「读取时还没算好」的悬浮说明：回复与追加走的补发路径不同，说法也不同。 */
export function hintsLateTitle(kind: 'reply' | 'append'): string {
  return kind === 'append'
    ? '智能体读取这条追加时，线索还没算好，没有随它带过去；它再次读取收件箱、这条又还没确认时，会补发给它。'
    : '智能体取走这条回复时，线索还没算好，没有随回复带过去；它翻看会话历史时，仍会在最后看到最近一条消息的线索。'
}

/** 标题行文字：「相关线索 3 条」。 */
export function hintsHeadline(n: number): string {
  return `相关线索 ${n} 条`
}
