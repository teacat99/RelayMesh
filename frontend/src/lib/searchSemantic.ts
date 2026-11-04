// 可选语义检索设置页的纯逻辑（#266 第 2 步 · 2a；便于单元测试，不依赖 Vue 与网络）。
//
// 原则：默认值与取值范围只在服务端存一份（GET 里的 defaults / limits），这里不另存；
// 服务地址、模型名这类规则复杂的字段，客户端只做「非空」检查，其余交给服务端并原样展示它的提示，免得两边悄悄漂移。
// API Key 在这里只有「输入框里的临时字符串」：不放进表单对象、不参与脏检查、不进任何持久存储。

import type {
  SemanticConfig,
  SemanticKeyView,
  SemanticLimits,
  SemanticTestResult,
  SemanticUpdate,
  SemanticUsageDay,
  SemanticUsageView
} from '../api/searchSemantic'
import { costText, type PriceSetting } from './searchSemanticCost'

// ---------------------------------------------------------------------------
// 表单
// ---------------------------------------------------------------------------

/** 编辑中的表单：数字字段用字符串，方便输入过程中出现空串 / 半截数字。不含 API Key。 */
export interface SemanticForm {
  baseUrl: string
  model: string
  dimensions: string
  batchSize: string
  timeoutSeconds: string
  dailyTokenCap: string
  allowPrivate: boolean
  /** 相似度下限（小数，如 0.5）。 */
  minScore: string
  /** 每百万 token 的单价（小数）；留空 = 不估算费用。 */
  pricePerMillion: string
  /** 单价的币种标记。 */
  priceCurrency: string
}

export function formFromConfig(c: SemanticConfig): SemanticForm {
  return {
    baseUrl: c.base_url,
    model: c.model,
    dimensions: String(c.dimensions),
    batchSize: String(c.batch_size),
    timeoutSeconds: String(c.timeout_seconds),
    dailyTokenCap: String(c.daily_token_cap),
    allowPrivate: c.allow_private,
    minScore: String(c.min_score),
    // 没设单价（0）时输入框留空，免得一个孤零零的「0」让人以为填过
    pricePerMillion: c.price_per_million > 0 ? String(c.price_per_million) : '',
    priceCurrency: c.price_currency ?? ''
  }
}

/** 严格解析非负整数：只接受十进制数字（可带首尾空白）；空串、小数、负数、科学计数法、超长数字都不行。 */
export function parseCount(s: string): number | null {
  const t = (s ?? '').trim()
  if (!/^\d{1,15}$/.test(t)) return null
  return Number(t)
}

/** 严格解析非负小数：整数部分最多 9 位、小数部分最多 6 位（与服务端的取整一致）；空串、负数、科学计数法、逗号小数都不行。 */
export function parseDecimal(s: string): number | null {
  const t = (s ?? '').trim()
  if (!/^\d{1,9}(\.\d{1,6})?$/.test(t)) return null
  return Number(t)
}

/** 单价输入框：留空（或只有空白）= 0（不估算）；否则按小数解析，解析不了返回 null。 */
export function parsePrice(s: string): number | null {
  if (!(s ?? '').trim()) return 0
  return parseDecimal(s)
}

/** 两个小数是不是同一个数（避免「0.5」与「0.50」被当成改动）。 */
function sameNumber(a: number, b: number): boolean {
  return Math.abs(a - b) < 1e-9
}

/** 与服务端的整理一致：去首尾空白与末尾斜杠（避免「多敲了个斜杠」被当成改动）。 */
export function normalizeUrl(s: string): string {
  return (s ?? '').trim().replace(/\/+$/, '')
}

/** 把表单与已保存的配置对比，只返回改动了的字段（部分更新）。无法解析的数字字段被跳过——先用 validateForm 拦下。 */
export function buildUpdate(form: SemanticForm, saved: SemanticConfig): SemanticUpdate {
  const upd: SemanticUpdate = {}
  const url = normalizeUrl(form.baseUrl)
  if (url !== saved.base_url) upd.base_url = url
  const model = form.model.trim()
  if (model !== saved.model) upd.model = model
  const dims = parseCount(form.dimensions)
  if (dims !== null && dims !== saved.dimensions) upd.dimensions = dims
  const batch = parseCount(form.batchSize)
  if (batch !== null && batch !== saved.batch_size) upd.batch_size = batch
  const timeout = parseCount(form.timeoutSeconds)
  if (timeout !== null && timeout !== saved.timeout_seconds) upd.timeout_seconds = timeout
  const cap = parseCount(form.dailyTokenCap)
  if (cap !== null && cap !== saved.daily_token_cap) upd.daily_token_cap = cap
  if (form.allowPrivate !== saved.allow_private) upd.allow_private = form.allowPrivate
  const minScore = parseDecimal(form.minScore)
  if (minScore !== null && !sameNumber(minScore, saved.min_score)) upd.min_score = minScore
  const price = parsePrice(form.pricePerMillion)
  if (price !== null && !sameNumber(price, saved.price_per_million)) upd.price_per_million = price
  const currency = form.priceCurrency.trim()
  if (currency !== (saved.price_currency ?? '')) upd.price_currency = currency
  return upd
}

/** 小数输入框与已保存的数有没有差别：能解析就按数值比（0.5 与 0.50 一样），解析不了就按文字比（填了「abc」也算有改动）。 */
function decimalDiffers(text: string, saved: number, parse: (s: string) => number | null, savedText: string): boolean {
  const v = parse(text)
  return v === null ? text.trim() !== savedText : !sameNumber(v, saved)
}

/** 表单与已保存的配置有没有差别（按文字比较，所以填了「abc」这类还没法解析的值也算有改动）。 */
export function isDirty(form: SemanticForm, saved: SemanticConfig): boolean {
  const s = formFromConfig(saved)
  return (
    normalizeUrl(form.baseUrl) !== s.baseUrl ||
    form.model.trim() !== s.model ||
    form.dimensions.trim() !== s.dimensions ||
    form.batchSize.trim() !== s.batchSize ||
    form.timeoutSeconds.trim() !== s.timeoutSeconds ||
    form.dailyTokenCap.trim() !== s.dailyTokenCap ||
    form.allowPrivate !== s.allowPrivate ||
    decimalDiffers(form.minScore, saved.min_score, parseDecimal, s.minScore) ||
    decimalDiffers(form.pricePerMillion, saved.price_per_million, parsePrice, s.pricePerMillion) ||
    form.priceCurrency.trim() !== s.priceCurrency
  )
}

/** 保存 / 测试之前的本地检查：返回第一个问题（空串 = 没问题）。范围来自服务端的 limits。 */
export function validateForm(form: SemanticForm, limits: SemanticLimits): string {
  if (!normalizeUrl(form.baseUrl)) return '服务地址不能为空'
  if (!form.model.trim()) return '模型名不能为空'

  const dims = parseCount(form.dimensions)
  if (dims === null) return '向量维度要填整数（0 表示用服务默认）'
  if (dims !== 0 && (dims < limits.min_dimensions || dims > limits.max_dimensions)) {
    return `向量维度要么填 0（用服务默认），要么在 ${limits.min_dimensions}–${limits.max_dimensions} 之间`
  }

  const batch = parseCount(form.batchSize)
  if (batch === null || batch < 1 || batch > limits.max_batch_size) {
    return `批大小要在 1–${limits.max_batch_size} 之间`
  }

  const timeout = parseCount(form.timeoutSeconds)
  if (timeout === null || timeout < limits.min_timeout_seconds || timeout > limits.max_timeout_seconds) {
    return `超时要在 ${limits.min_timeout_seconds}–${limits.max_timeout_seconds} 秒之间`
  }

  const cap = parseCount(form.dailyTokenCap)
  if (cap === null) return '每日 token 上限要填整数（0 表示不限）'
  if (cap !== 0 && (cap < limits.min_daily_token_cap || cap > limits.max_daily_token_cap)) {
    return `每日 token 上限要么填 0（不限），要么在 ${formatCount(limits.min_daily_token_cap)}–${formatCount(limits.max_daily_token_cap)} 之间`
  }

  const minScore = parseDecimal(form.minScore)
  if (minScore === null || minScore < limits.min_min_score || minScore > limits.max_min_score) {
    return `相似度下限要填 ${limits.min_min_score.toFixed(2)}–${limits.max_min_score.toFixed(2)} 之间的小数（例如 0.50）`
  }

  const price = parsePrice(form.pricePerMillion)
  if (price === null || price > limits.max_price_per_million) {
    return `单价要填 0–${formatCount(limits.max_price_per_million)} 之间的数字，最多 6 位小数（留空或 0 表示不估算费用）`
  }
  const currency = form.priceCurrency.trim()
  if ([...currency].length > limits.max_currency_len) return `币种标记最多 ${limits.max_currency_len} 个字符（如 ¥ 或 $）`
  if (/[\s\u0000-\u001f\u007f]/.test(currency)) return '币种标记里不能有空白或控制字符'
  if (price > 0 && !currency) return '填了单价，请同时填币种标记（如 ¥ 或 $）'
  return ''
}

/** 「恢复默认」：把表单填成服务端给的出厂默认值（含「允许 http 与内网地址」回到关闭）。只改表单，不保存，也不动已保存的密钥。 */
export function formWithDefaults(defaults: SemanticConfig): SemanticForm {
  return formFromConfig(defaults)
}

/** 表单上方的风险提示（不拦截，只让人看清楚自己在做什么）。 */
export function riskNotes(form: SemanticForm): string[] {
  const notes: string[] = []
  const url = normalizeUrl(form.baseUrl).toLowerCase()
  if (form.allowPrivate) {
    notes.push('已允许 http 与内网地址：API Key 可能以明文经过网络链路，Hub 也不再检查目标地址是不是内网或本机。只对自建、可信的服务打开。')
  } else if (url.startsWith('http://')) {
    notes.push('服务地址是 http://：默认只允许 https，保存会被拒绝。自建服务请打开下面的「允许 http 与内网地址」。')
  }
  return notes
}

// ---------------------------------------------------------------------------
// API Key
// ---------------------------------------------------------------------------

/** 粘贴的密钥的本地检查（服务端会再查一遍）：返回问题（空串 = 没问题）。不回显密钥内容。 */
export function validateKeyInput(raw: string, limits: Pick<SemanticLimits, 'min_key_len' | 'max_key_len'>): string {
  const key = (raw ?? '').trim()
  if (!key) return '请先粘贴 API Key'
  if (key.length < limits.min_key_len) return `密钥太短（至少 ${limits.min_key_len} 个字符）`
  if (key.length > limits.max_key_len) return `密钥太长（最多 ${limits.max_key_len} 个字符）`
  if (/[^\x21-\x7e]/.test(key)) return '密钥里有空白、中文或不可见字符，请重新复制（只应含字母、数字和常见符号）'
  return ''
}

export type KeyTone = 'none' | 'ok' | 'warn' | 'bad'

export interface KeyDescription {
  tone: KeyTone
  /** 状态胶囊上的短词。 */
  label: string
  /** 一两句说明。 */
  detail: string
}

/** 已保存密钥的状态说明。永远不含明文；末四位只在服务端给了才显示。 */
export function describeKey(key: SemanticKeyView): KeyDescription {
  if (!key.has_key) {
    if (!key.vault_available) {
      return { tone: 'warn', label: '无法保存', detail: '当前运行方式没有持久数据目录（例如内存数据库），无法加密保存密钥。用数据库文件启动 Hub 后再来。' }
    }
    return { tone: 'none', label: '未保存', detail: '还没有保存 API Key。密钥加密存放在服务端，只写不读：保存后界面不再显示它。' }
  }
  const host = key.bound_host || '原来的服务主机'
  switch (key.state) {
    case 'ok':
      return {
        tone: 'ok',
        label: key.last4 ? `已保存 ••••${key.last4}` : '已保存',
        detail: `加密存放在服务端，只会发给 ${host}；界面不会再显示它。`
      }
    case 'host_mismatch':
      return {
        tone: 'warn',
        label: '主机不一致',
        detail: `已保存的密钥属于 ${host}，与当前服务地址的主机不一致。为防止密钥发给别的服务，它不会被使用——请重新粘贴这个服务的密钥，或把服务地址改回去。`
      }
    default:
      switch (key.reason) {
        case 'no_master_key':
          return { tone: 'bad', label: '无法解开', detail: '数据目录里的主密钥文件（master.key）不存在——换过机器，或只恢复了数据库？已保存的密钥解不开，请重新粘贴密钥。' }
        case 'bad_master_key':
          return { tone: 'bad', label: '无法解开', detail: '主密钥文件（master.key）内容无效，已保存的密钥解不开。请检查或删除该文件后重新粘贴密钥。' }
        default:
          return { tone: 'bad', label: '无法解开', detail: '已保存的密钥解不开（主密钥不匹配或密文被改动）。请重新粘贴密钥。' }
      }
  }
}

// ---------------------------------------------------------------------------
// 测试连接
// ---------------------------------------------------------------------------

const KIND_LABELS: Readonly<Record<string, string>> = {
  ok: '连接成功',
  auth: '鉴权失败',
  not_found: '地址或模型不对',
  rate_limited: '被限流',
  timeout: '超时',
  tls: '证书错误',
  network: '网络不通',
  blocked: '地址被拦截',
  bad_request: '请求被拒绝',
  server: '服务端故障',
  redirect: '被重定向',
  bad_response: '响应不合法',
  canceled: '已取消',
  no_key: '没有密钥',
  host_mismatch: '主机不一致',
  unreadable: '密钥无法解开',
  vault_unavailable: '无法保存密钥'
}

export function testKindLabel(kind: string): string {
  return KIND_LABELS[kind] ?? (kind ? `失败（${kind}）` : '失败')
}

export interface TestDescription {
  ok: boolean
  /** 一个短标签：连接成功 / 鉴权失败 …… */
  label: string
  /** 服务端给的完整说明（不含密钥）。 */
  text: string
  warning: string
}

export function describeTest(res: SemanticTestResult): TestDescription {
  return {
    ok: !!res.ok,
    label: testKindLabel(res.ok ? 'ok' : res.kind),
    text: res.message?.trim() || (res.ok ? '连接成功' : '测试失败，原因未知'),
    warning: res.warning?.trim() ?? ''
  }
}

/** 结果条上的那一句：服务端的说明已经以标签开头（如「连接成功：返回 …」）时不再重复标签。 */
export function testHeadline(d: Pick<TestDescription, 'label' | 'text'>): string {
  const text = d.text.trim()
  return text.startsWith(d.label) ? text : `${d.label}：${text}`
}

/** 测试连接发出去的只有这一句固定的英文（不含任何用户内容）；界面如实写出来。 */
export const TEST_SENTENCE = 'RelayMesh embedding connection test'

// ---------------------------------------------------------------------------
// 用量
// ---------------------------------------------------------------------------

export function formatCount(n: number): string {
  return Number.isFinite(n) ? Math.trunc(n).toLocaleString('zh-CN') : '0'
}

export interface UsageDescription {
  today: string
  quota: string
  totals: string
  /** 今天已用占上限的百分比（0–100）；不限额时为 null。 */
  percent: number | null
  /** 今天额度已用尽。 */
  exhausted: boolean
  /** 估算费用（已设置单价时才有，否则为空串）：今天与累计，写法如「约 ¥1.62」。已经写进上面的 today / totals 里，单独给出便于界面另行展示。 */
  costToday: string
  costTotals: string
}

/**
 * 用量的文字说明。给了单价（已保存的）时，今天与累计两行末尾带上估算费用；没给就和原来一模一样。
 * 费用只是展示：额度（每日上限、剩余）永远只按 token 数算。
 */
export function describeUsage(u: SemanticUsageView, price: PriceSetting | null = null): UsageDescription {
  const t = u.today
  const failed = t.errors > 0 ? `，其中失败 ${formatCount(t.errors)} 次` : ''
  const costToday = costText(t.tokens, price)
  const costTotals = costText(u.totals.tokens, price)
  const today = `今天（${u.day}）：${formatCount(t.requests)} 次请求 · ${formatCount(t.tokens)} token${failed}` + (costToday ? ` · ${costToday}` : '')
  const unlimited = u.cap <= 0
  const quota = unlimited
    ? '每日上限：不限'
    : `每日上限 ${formatCount(u.cap)} token，今天还剩 ${formatCount(u.remaining ?? Math.max(0, u.cap - t.tokens))}`
  const totals =
    `累计：${formatCount(u.totals.requests)} 次请求 · ${formatCount(u.totals.tokens)} token` +
    (u.totals.errors > 0 ? `，失败 ${formatCount(u.totals.errors)} 次` : '') +
    (costTotals ? ` · ${costTotals}` : '')
  const percent = unlimited ? null : Math.max(0, Math.min(100, Math.round((t.tokens / u.cap) * 100)))
  return { today, quota, totals, percent, exhausted: !unlimited && t.tokens >= u.cap, costToday, costTotals }
}

/** 逐日用量表里某一天的估算费用；没有单价返回空串。 */
export function dayCost(d: Pick<SemanticUsageDay, 'tokens'>, price: PriceSetting | null): string {
  return costText(d.tokens, price)
}
