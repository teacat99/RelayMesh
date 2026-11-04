// 智能体检索（MCP 的只读工具 search，#274）设置卡片的纯逻辑：开关的说明文字、和「全文索引 / 语义检索」两个总开关的联动提示，
// 以及「每分钟额度」（#303 C）的取值校验与费用估算。
// 不依赖 Vue 与网络，便于单测；组件只负责取数据、画界面。

import { costText, type PriceSetting } from './searchSemanticCost'

export interface AgentSearchAccess {
  /** 允许智能体用全文检索（只读本机索引，没有外发）。默认开。 */
  keyword: boolean
  /** 允许智能体用语义检索（每次查询都会外发给嵌入服务）。默认关。 */
  semantic: boolean
}

/** 开关依赖的两个总开关的状态；读不到时是 null（界面不据此给提示，不是「关」）。 */
export interface AgentSearchDeps {
  /** 全文索引的总开关。 */
  indexEnabled: boolean | null
  /** 全文索引现在能不能用（开了但这套 SQLite 不支持等）。 */
  indexAvailable: boolean | null
  /** 语义检索的总开关。 */
  semanticEnabled: boolean | null
  /** 语义检索已勾选的项目数。 */
  semanticProjects: number | null
}

export interface AgentSearchNote {
  tone: 'warn' | 'info'
  text: string
}

/** 令牌限额的出厂默认值（与服务端 internal/store/search_agent_quota.go 一致）；用户可以在设置里改（#303 C），界面上显示的是当前生效的值。 */
export const AGENT_SEARCH_KEYWORD_PER_MINUTE = 60
export const AGENT_SEARCH_SEMANTIC_PER_MINUTE = 6
export const AGENT_SEARCH_SEMANTIC_GLOBAL_PER_MINUTE = 30

export const DEFAULT_AGENT_SEARCH_ACCESS: AgentSearchAccess = { keyword: true, semantic: false }

/** 把服务端返回的开关值收成两个布尔；缺项取默认（全文开、语义关）。 */
export function normalizeAgentAccess(raw: unknown): AgentSearchAccess {
  const r = (raw ?? {}) as Partial<Record<keyof AgentSearchAccess, unknown>>
  return {
    keyword: typeof r.keyword === 'boolean' ? r.keyword : DEFAULT_AGENT_SEARCH_ACCESS.keyword,
    semantic: typeof r.semantic === 'boolean' ? r.semantic : DEFAULT_AGENT_SEARCH_ACCESS.semantic,
  }
}

/** 卡片右上角的一句话状态。 */
export function agentSearchSummary(a: AgentSearchAccess): string {
  if (a.keyword && a.semantic) return '全文、语义都已开放'
  if (a.keyword) return '只开放全文'
  if (a.semantic) return '只开放语义'
  return '都已关闭'
}

/** 全文开关下面的提示：开着但依赖没满足 → 警告；关着 → 说明后果。 */
export function keywordNote(a: AgentSearchAccess, d: AgentSearchDeps): AgentSearchNote | null {
  if (!a.keyword) {
    return { tone: 'info', text: '已关闭：智能体用 search 的关键词模式会得到「全文检索没有开放给智能体」的回复，project_docs 等原有工具不受影响。' }
  }
  if (d.indexEnabled === false) {
    return { tone: 'warn', text: '全文索引目前是关闭的，智能体的全文检索暂时用不了——到上面的「全文索引」里开启后才生效。' }
  }
  if (d.indexAvailable === false) {
    return { tone: 'warn', text: '全文索引目前不可用（见上面的「全文索引」），智能体的全文检索暂时用不了。' }
  }
  return null
}

/** 语义开关下面的提示。 */
export function semanticNote(
  a: AgentSearchAccess,
  d: AgentSearchDeps,
  quota: Pick<AgentSearchQuota, 'semantic_per_minute' | 'semantic_global_per_minute'> = {
    semantic_per_minute: AGENT_SEARCH_SEMANTIC_PER_MINUTE,
    semantic_global_per_minute: AGENT_SEARCH_SEMANTIC_GLOBAL_PER_MINUTE,
  },
): AgentSearchNote | null {
  if (!a.semantic) {
    return { tone: 'info', text: '默认关闭：智能体用 search 的语义模式会得到「语义未开启」的回复，mode=both 时只返回全文结果。' }
  }
  if (d.semanticEnabled === false) {
    return { tone: 'warn', text: '语义检索的总开关目前是关闭的，智能体的语义检索暂时用不了——到上面的「语义检索」里配置并开启后才生效。' }
  }
  if (d.semanticEnabled === true && d.semanticProjects === 0) {
    return { tone: 'warn', text: '语义检索还没有勾选任何项目，智能体的语义检索不会有结果——到上面的「语义检索」里勾选项目。' }
  }
  return {
    tone: 'info',
    text: `已放开：智能体每次语义查询都会把查询词发给你配置的嵌入服务（计入用量，凭据样式的内容会先被遮蔽）。限额：每个令牌每分钟 ${quota.semantic_per_minute} 次，全体令牌合计每分钟 ${quota.semantic_global_per_minute} 次（下面可以调）。`,
  }
}

/** 开关变化后的提示语。 */
export function accessToastText(which: keyof AgentSearchAccess, next: boolean): string {
  if (which === 'keyword') return next ? '已允许智能体使用全文检索' : '已关闭智能体的全文检索'
  return next ? '已允许智能体使用语义检索（每次查询会外发查询词，计入用量）' : '已关闭智能体的语义检索'
}

// ---------------------------------------------------------------------------
// 每分钟额度（#303 C）：search 工具每个令牌每分钟最多查几次
// ---------------------------------------------------------------------------

/** 三个额度（次 / 分钟），字段名与服务端 /api/v1/search/agent-quota 一致。 */
export interface AgentSearchQuota {
  /** 全文检索：每个令牌每分钟最多几次（只读本机索引，没有外发）。 */
  keyword_per_minute: number
  /** 语义检索：每个令牌每分钟最多几次（每次未命中缓存的查询都会外发给嵌入服务）。 */
  semantic_per_minute: number
  /** 语义检索：全体令牌合计每分钟最多几次；也是语义「查询向量外发」的总限速（网页搜索框与智能体共用）。 */
  semantic_global_per_minute: number
}

export type AgentQuotaField = keyof AgentSearchQuota

export const AGENT_QUOTA_FIELDS: readonly AgentQuotaField[] = ['keyword_per_minute', 'semantic_per_minute', 'semantic_global_per_minute']

export interface AgentQuotaRange {
  min: number
  max: number
}

export type AgentSearchQuotaLimits = Record<AgentQuotaField, AgentQuotaRange>

/** 接口的完整返回：当前值、出厂默认值、各项范围、是不是还是默认。 */
export interface AgentSearchQuotaInfo {
  quota: AgentSearchQuota
  defaults: AgentSearchQuota
  limits: AgentSearchQuotaLimits
  isDefault: boolean
}

export const DEFAULT_AGENT_SEARCH_QUOTA: AgentSearchQuota = {
  keyword_per_minute: AGENT_SEARCH_KEYWORD_PER_MINUTE,
  semantic_per_minute: AGENT_SEARCH_SEMANTIC_PER_MINUTE,
  semantic_global_per_minute: AGENT_SEARCH_SEMANTIC_GLOBAL_PER_MINUTE,
}

/** 各项的取值范围（与服务端一致）；读不到服务端给的范围时用它。 */
export const DEFAULT_AGENT_SEARCH_QUOTA_LIMITS: AgentSearchQuotaLimits = {
  keyword_per_minute: { min: 1, max: 600 },
  semantic_per_minute: { min: 1, max: 120 },
  semantic_global_per_minute: { min: 1, max: 600 },
}

export function sameAgentQuota(a: AgentSearchQuota, b: AgentSearchQuota): boolean {
  return AGENT_QUOTA_FIELDS.every((f) => a[f] === b[f])
}

function intOr(v: unknown, fallback: number): number {
  return typeof v === 'number' && Number.isInteger(v) ? v : fallback
}

function normalizeQuota(raw: unknown, fallback: AgentSearchQuota): AgentSearchQuota {
  const r = (raw ?? {}) as Partial<Record<AgentQuotaField, unknown>>
  return {
    keyword_per_minute: intOr(r.keyword_per_minute, fallback.keyword_per_minute),
    semantic_per_minute: intOr(r.semantic_per_minute, fallback.semantic_per_minute),
    semantic_global_per_minute: intOr(r.semantic_global_per_minute, fallback.semantic_global_per_minute),
  }
}

function normalizeLimits(raw: unknown): AgentSearchQuotaLimits {
  const r = (raw ?? {}) as Partial<Record<AgentQuotaField, { min?: unknown; max?: unknown } | null>>
  const one = (f: AgentQuotaField): AgentQuotaRange => {
    const fb = DEFAULT_AGENT_SEARCH_QUOTA_LIMITS[f]
    const min = intOr(r[f]?.min, fb.min)
    const max = intOr(r[f]?.max, fb.max)
    return min >= 1 && max >= min ? { min, max } : fb
  }
  return { keyword_per_minute: one('keyword_per_minute'), semantic_per_minute: one('semantic_per_minute'), semantic_global_per_minute: one('semantic_global_per_minute') }
}

/** 把服务端的返回收成界面要用的结构；缺项取默认值（读到的不是整数也按默认，不报错）。 */
export function normalizeAgentQuotaInfo(raw: unknown): AgentSearchQuotaInfo {
  const r = (raw ?? {}) as Record<string, unknown>
  const defaults = normalizeQuota(r.defaults, DEFAULT_AGENT_SEARCH_QUOTA)
  const quota = normalizeQuota(r, defaults)
  const limits = normalizeLimits(r.limits)
  return { quota, defaults, limits, isDefault: typeof r.is_default === 'boolean' ? r.is_default : sameAgentQuota(quota, defaults) }
}

/** 输入框里的草稿：保持字符串，用户可以先清空再重新输入。 */
export type AgentQuotaDraft = Record<AgentQuotaField, string>

export function quotaToDraft(q: AgentSearchQuota): AgentQuotaDraft {
  return {
    keyword_per_minute: String(q.keyword_per_minute),
    semantic_per_minute: String(q.semantic_per_minute),
    semantic_global_per_minute: String(q.semantic_global_per_minute),
  }
}

function parseDraftInt(s: string | number | null | undefined): number | null {
  const t = String(s ?? '').trim()
  if (!/^\d+$/.test(t)) return null
  const n = Number(t)
  return Number.isSafeInteger(n) ? n : null
}

export type AgentQuotaProblems = Partial<Record<AgentQuotaField, string>>

/** 逐项检查草稿，规则与服务端一致：整数、在范围内、语义合计不小于每个令牌的额度。返回空对象表示可以保存。 */
export function quotaDraftProblems(d: AgentQuotaDraft, limits: AgentSearchQuotaLimits): AgentQuotaProblems {
  const out: AgentQuotaProblems = {}
  const nums: Partial<Record<AgentQuotaField, number>> = {}
  for (const f of AGENT_QUOTA_FIELDS) {
    const n = parseDraftInt(d[f])
    const r = limits[f]
    if (n === null) out[f] = '请填整数'
    else if (n < r.min || n > r.max) out[f] = `要在 ${r.min}–${r.max} 之间`
    else nums[f] = n
  }
  const per = nums.semantic_per_minute
  const glob = nums.semantic_global_per_minute
  if (per !== undefined && glob !== undefined && glob < per) {
    out.semantic_global_per_minute = `不能小于每个令牌的额度（${per}）：合计比单个令牌还少，单个令牌的额度就永远用不满`
  }
  return out
}

/**
 * 草稿合法时转成数字，不合法返回 null。
 * 转换统一走 parseDraftInt（它也接受数字）：Vue 的 v-model 绑在 type="number" 的输入框上会把输入自动转成数字，
 * 草稿里混进数字时不能因为 .trim() 不存在而抛错。
 */
export function quotaFromDraft(d: AgentQuotaDraft, limits: AgentSearchQuotaLimits): AgentSearchQuota | null {
  if (Object.keys(quotaDraftProblems(d, limits)).length > 0) return null
  const keyword = parseDraftInt(d.keyword_per_minute)
  const semantic = parseDraftInt(d.semantic_per_minute)
  const global = parseDraftInt(d.semantic_global_per_minute)
  if (keyword === null || semantic === null || global === null) return null
  return { keyword_per_minute: keyword, semantic_per_minute: semantic, semantic_global_per_minute: global }
}

/** 相对已保存的值，被改动的那几项：保存时只发改动的，审计里也就只记改动的。 */
export function quotaPatch(next: AgentSearchQuota, saved: AgentSearchQuota): Partial<AgentSearchQuota> {
  const out: Partial<AgentSearchQuota> = {}
  for (const f of AGENT_QUOTA_FIELDS) {
    if (next[f] !== saved[f]) out[f] = next[f]
  }
  return out
}

/** 草稿相对已保存的值有没有改动（字符串解析不了也算改动：用户正在编辑）。 */
export function quotaDraftDirty(d: AgentQuotaDraft, saved: AgentSearchQuota): boolean {
  return AGENT_QUOTA_FIELDS.some((f) => parseDraftInt(d[f]) !== saved[f])
}

/** 保存成功后的提示语。 */
export function quotaToastText(q: AgentSearchQuota): string {
  return `智能体检索额度已更新：全文每令牌 ${q.keyword_per_minute}/分钟，语义每令牌 ${q.semantic_per_minute}/分钟、合计 ${q.semantic_global_per_minute}/分钟`
}

// ---- 费用估算 ----

/** 一次语义查询花多少 token（只用于设置页的估算）：查询词最多 300 字；典型的一句话约 60 个 token，最长的 300 字按每字最多 1.5 个 token 算约 450 个。 */
export const AGENT_SEMANTIC_QUERY_TOKENS_TYPICAL = 60
export const AGENT_SEMANTIC_QUERY_TOKENS_MAX = 450
const MINUTES_PER_DAY = 24 * 60

export interface AgentQuotaEstimateInput {
  /** 每日 token 上限（语义检索设置里的 daily_token_cap）；0 = 不限；读不到用 null。 */
  dailyTokenCap: number | null
  /** 每百万 token 的单价；没设置用 null（只显示 token，不显示金额）。 */
  price: PriceSetting | null
}

export interface AgentQuotaEstimate {
  /** 全体令牌合计每分钟额度 → 一天最多多少次语义查询。 */
  queriesPerDay: number
  /** 一天全部用满：按典型查询 / 按最长查询各多少 token（未计每日上限）。 */
  dayTypicalTokens: number
  dayMaxTokens: number
  /** 每日 token 上限（0 = 不限，null = 读不到）与封顶之后的最坏情况。 */
  dailyTokenCap: number | null
  actualMaxTokens: number
}

/** 按「语义合计额度」估算一天最多花多少：这是上限推算，不是预测；缓存命中的重复查询不花钱，实际通常远低于它。 */
export function agentQuotaEstimate(quota: Pick<AgentSearchQuota, 'semantic_global_per_minute'>, input: Pick<AgentQuotaEstimateInput, 'dailyTokenCap'>): AgentQuotaEstimate {
  const queriesPerDay = Math.max(0, quota.semantic_global_per_minute) * MINUTES_PER_DAY
  const dayTypicalTokens = queriesPerDay * AGENT_SEMANTIC_QUERY_TOKENS_TYPICAL
  const dayMaxTokens = queriesPerDay * AGENT_SEMANTIC_QUERY_TOKENS_MAX
  const cap = input.dailyTokenCap
  const actualMaxTokens = cap !== null && cap > 0 ? Math.min(cap, dayMaxTokens) : dayMaxTokens
  return { queriesPerDay, dayTypicalTokens, dayMaxTokens, dailyTokenCap: cap, actualMaxTokens }
}

/** 数量的短写：1 万以内原样（带千分位）；万、亿用小数。给人看的预估，不是精确值。 */
export function bigNumberText(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return '0'
  if (n < 10_000) return Math.round(n).toLocaleString('zh-CN')
  if (n < 100_000_000) return `${(n / 10_000).toFixed(n < 100_000 ? 1 : 0)} 万`
  return `${(n / 100_000_000).toFixed(1)} 亿`
}

/** 次数的写法：4.3 万次、43 万次、1,440 次（数字与「万 / 亿」之间留空格，「万 / 亿」与「次」之间不留，读起来才不别扭）。 */
function timesText(n: number): string {
  const num = bigNumberText(n)
  return /[万亿]$/.test(num) ? `${num}次` : `${num} 次`
}

/** 两个费用写成一个区间：「约 ¥1.30～¥9.72」；两头相同（都是「不到 ¥0.01」之类）就只写一个。 */
function costRangeText(lo: number, hi: number, price: PriceSetting): string {
  const a = costText(lo, price)
  const b = costText(hi, price)
  if (a === b) return a
  return `${a}～${b.replace(/^约 /, '')}`
}

/** 设置页「额度」下面的估算说明：一句一行。没有单价就只给 token，并提示去哪里填单价；没有每日上限会明说「不封顶」。 */
export function agentQuotaEstimateLines(quota: Pick<AgentSearchQuota, 'semantic_global_per_minute'>, input: AgentQuotaEstimateInput): string[] {
  const est = agentQuotaEstimate(quota, input)
  const price = input.price
  const typ = AGENT_SEMANTIC_QUERY_TOKENS_TYPICAL
  const max = AGENT_SEMANTIC_QUERY_TOKENS_MAX
  const lines: string[] = []

  let first = `一次语义查询约 ${typ} 个 token（查询词最长 300 字，约 ${max} 个）；每 1000 次约 ${bigNumberText(1000 * typ)} token`
  if (price) first += `，按你设置的单价${costText(1000 * typ, price)}（最长${costText(1000 * max, price)}）`
  lines.push(`${first}。重复的查询走缓存，不会再花 token。`)

  let second = `按当前合计额度（每分钟 ${quota.semantic_global_per_minute} 次），一天最多约 ${timesText(est.queriesPerDay)}语义查询；全部用满的话，按典型查询约 ${bigNumberText(est.dayTypicalTokens)} token，按最长查询约 ${bigNumberText(est.dayMaxTokens)} token`
  if (price) second += `（${costRangeText(est.dayTypicalTokens, est.dayMaxTokens, price)}）`
  lines.push(`${second}。`)

  const cap = est.dailyTokenCap
  if (cap !== null && cap > 0) {
    if (est.dayMaxTokens <= cap) {
      lines.push(`这在你设的每日 token 上限（${bigNumberText(cap)}）之内，不会被封顶。`)
    } else {
      let third = `但嵌入服务每天最多花 ${bigNumberText(cap)} token（「语义检索」里设的每日上限，建立索引也共用它），所以一天实际最多花 ${bigNumberText(est.actualMaxTokens)} token`
      if (price) third += `，按你设置的单价${costText(est.actualMaxTokens, price)}`
      lines.push(`${third}；用完后语义查询会回报「今日 token 额度已用完」。`)
    }
  } else if (cap === 0) {
    lines.push('你没有设每日 token 上限，花费不会被封顶（可以在上面「语义检索」里设置）。')
  }
  if (!price) lines.push('在上面「语义检索」里填写每百万 token 的单价后，这里会换算成金额。')
  return lines
}
