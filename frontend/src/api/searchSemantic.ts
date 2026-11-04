// 可选语义检索设置的 REST 封装（#266 第 2 步，对应 internal/api/search_semantic.go）。只有登录的「人」能调用。
//
// API Key「只写不读」：服务端永远不返回它，只告诉界面是否已保存（has_key）、末四位（密钥够长时）、
// 它绑定到哪台服务主机（bound_host）以及能不能用（state）。本文件也不在任何地方缓存或记录密钥。

import { api } from './client'
import type { SearchHit, SearchKind } from './search'

/** 持久化的非机密配置（与服务端 embedding.Config 一一对应）。 */
export interface SemanticConfig {
  /** 嵌入服务地址，填到 /v1 为止，不带 /embeddings。 */
  base_url: string
  model: string
  /** 向量维度；0 = 用服务默认。 */
  dimensions: number
  /** 一次请求最多带几条文本。 */
  batch_size: number
  /** 单次请求的总超时（秒）。 */
  timeout_seconds: number
  /** 每天最多花多少 token（Hub 本地日期）；0 = 不限。 */
  daily_token_cap: number
  /** 允许 http 与回环 / 内网地址（自建服务用）；默认关。 */
  allow_private: boolean
  /** 相似度下限：低于它的语义结果不显示；改完立即生效，不用重建向量。默认 0.50，范围见 limits。 */
  min_score: number
  /** 每百万 token 的价格，只用来在界面上估算费用（不预置任何价格，由用户按官方信息填）；0 = 不估算。不影响额度与外呼。 */
  price_per_million: number
  /** 价格的币种标记（¥、$、元……）；单价大于 0 时必填。 */
  price_currency: string
}

/** 已保存密钥的状态：none 没有 / ok 可用 / host_mismatch 服务地址的主机换了 / unreadable 主密钥缺失、无效或密文被改动。 */
export type SemanticKeyState = 'none' | 'ok' | 'host_mismatch' | 'unreadable'

export type SemanticKeyReason = 'no_master_key' | 'bad_master_key' | 'cannot_open'

export interface SemanticKeyView {
  state: SemanticKeyState
  has_key: boolean
  /** 末四位；只有密钥够长（≥16 个字符）时才给，短密钥不给，免得泄露过多。 */
  last4?: string
  /** 密钥只会发给这台主机（主机:端口）。 */
  bound_host?: string
  updated_at?: string
  /** 能不能保存密钥：运行方式没有持久数据目录（例如内存库）时为 false。 */
  vault_available: boolean
  reason?: SemanticKeyReason
}

export interface SemanticUsageDay {
  /** YYYY-MM-DD（Hub 本地日期）。 */
  day: string
  requests: number
  tokens: number
  errors: number
}

export interface SemanticUsageTotals {
  requests: number
  tokens: number
  errors: number
}

export interface SemanticUsageView {
  day: string
  today: SemanticUsageDay
  /** 每日 token 上限；0 = 不限。 */
  cap: number
  /** 今天还剩多少 token；null = 不限。 */
  remaining: number | null
  totals: SemanticUsageTotals
}

/** 各数字字段的合法范围（服务端给，界面不另存一份）。 */
export interface SemanticLimits {
  min_dimensions: number
  max_dimensions: number
  max_batch_size: number
  min_timeout_seconds: number
  max_timeout_seconds: number
  min_daily_token_cap: number
  max_daily_token_cap: number
  min_key_len: number
  max_key_len: number
  /** 相似度下限的合法范围。 */
  min_min_score: number
  max_min_score: number
  /** 单价（每百万 token）的上限，与币种标记的最大长度（按字符数）。 */
  max_price_per_million: number
  max_currency_len: number
}

export interface SemanticView {
  config: SemanticConfig
  key: SemanticKeyView
  usage: SemanticUsageView
  /** 出厂默认值（只在服务端存一份）。 */
  defaults: SemanticConfig
  limits: SemanticLimits
  /** 出站防护模式：strict 只许 https 且拒绝内网 / 本机 / 保留地址；relaxed 是「允许 http 与内网地址」。 */
  guard: { mode: 'strict' | 'relaxed' }
}

/** 部分更新：没给的字段保持原值。 */
export type SemanticUpdate = Partial<SemanticConfig>

export interface SemanticTestResult {
  ok: boolean
  /** ok / auth / not_found / rate_limited / timeout / tls / network / blocked / bad_request / server / redirect / bad_response / canceled / no_key / host_mismatch / unreadable / vault_unavailable */
  kind: string
  message: string
  warning?: string
  http_status?: number
  latency_ms?: number
  dimensions?: number
  tokens?: number
  model?: string
  host?: string
}

export interface SemanticTestResponse {
  result: SemanticTestResult
  usage?: SemanticUsageView
  key?: SemanticKeyView
}

// ---------------------------------------------------------------------------
// 运行（2b）：总开关、范围、状态、查询（对应 internal/api/search_semantic_ctl.go）
// ---------------------------------------------------------------------------

/**
 * 运行状态。off 总开关关 / no_project 开了但没勾项目 / no_kinds 没有允许外发的类型 / paused 用户暂停 / attention 自动暂停（需要处理，见 reason）/
 * no_key 密钥不可用 / needs_dims 维度为 0 / needs_rebuild 模型或维度变了、旧向量已停用 / idle 已追平 / running 嵌入中 / retry 等待重试 /
 * budget 今日额度用完 / full 向量块数到达上限。
 */
export type SemanticRunState =
  | 'off'
  | 'no_project'
  | 'no_kinds'
  | 'paused'
  | 'attention'
  | 'no_key'
  | 'needs_dims'
  | 'needs_rebuild'
  | 'idle'
  | 'running'
  | 'retry'
  | 'budget'
  | 'full'

/** 某个项目里一种内容类型的体量（与当前是否允许外发这种类型无关）。 */
export interface SemanticKindStat {
  count: number
  chars: number
}

export interface SemanticProjectStatus {
  id: number
  name: string
  slug: string
  archived?: boolean
  /** 是否已勾选。 */
  enabled: boolean
  /** 以下三项按「当前允许的内容类型」统计。 */
  eligible: number
  covered: number
  chars: number
  est_tokens: number
  pending_tokens: number
  /** 各类内容各自的体量（不论当前是否允许）：设置页据此估算「勾上之后会多发多少」。 */
  kinds: Record<SearchKind, SemanticKindStat>
}

export interface SemanticStatus {
  state: SemanticRunState
  reason?: string
  enabled: boolean
  paused: boolean
  kinds: SearchKind[]
  project_ids: number[]
  /** 向量库签名（模型|维度）。 */
  sig: string
  entries: number
  skipped: number
  failed: number
  stale_entries: number
  truncated: number
  chunks: number
  vec_bytes: number
  max_chunks: number
  eligible: number
  covered: number
  pending: number
  pending_tokens: number
  snapshot_at?: string
  progress_done: number
  progress_total: number
  retry_at?: string
  last_error?: string
  last_error_at?: string
  index_loaded: boolean
  index_entries: number
  index_chunks: number
  index_bytes: number
  chunks_per_minute: number
  queries_per_minute: number
  min_score: number
  /** 只有 detail=1 时才有。 */
  projects?: SemanticProjectStatus[]
  all_kinds: SearchKind[]
}

export interface SemanticScopeResult {
  added: number[]
  removed: number[]
  deleted_entries: number
}

/**
 * 条目没有被完整嵌入的原因（与服务端 internal/semantic/incomplete.go 的取值一致）：
 * truncated 内容超过单条上限，只嵌入了前面一部分；tail_rejected 补后半部分时被嵌入服务拒绝，保留了前面已嵌好的部分；
 * rejected 整条被嵌入服务拒绝；too_short 内容太短，不嵌入。
 */
export type SemanticIncompleteReason = 'truncated' | 'tail_rejected' | 'rejected' | 'too_short'

export interface SemanticIncompleteItem {
  kind: SearchKind
  ref: string
  title: string
  /** 条目所属的、已勾选的项目名。 */
  projects: string[]
  reason: SemanticIncompleteReason
  /** 已嵌入的块数。 */
  chunks: number
  /** 嵌入时的单条上限（truncated / tail_rejected 才有）。 */
  chunk_cap?: number
  /** truncated：单条上限已经提高，后半部分正在或即将补上。 */
  redo?: boolean
}

/** 「未完整嵌入的条目」明细：只有登录的人读得到（智能体令牌 403）；最多 200 条，总数与各原因的条数另给。 */
export interface SemanticIncomplete {
  total: number
  counts: Record<SemanticIncompleteReason, number>
  items: SemanticIncompleteItem[]
  /** 还有没列出来的（total > items.length）。 */
  more: boolean
  /** 现行的单条块数上限。 */
  entry_max_chunks: number
  /** 内容太短的判定线：去掉空白与隐去内容之后少于这么多个字符。 */
  min_runes: number
}

export interface SemanticHit extends SearchHit {
  /** 余弦相似度（0–1）。 */
  score: number
}

/** 语义查询的回执：state 不是 ok 时 hits 为空、reason 说明原因（界面退回词法结果并给一句话）。 */
export type SemanticQueryState =
  | 'ok'
  | 'project_off'
  | 'throttled'
  | 'degraded'
  | 'empty'
  | SemanticRunState

export interface SemanticQueryResult {
  state: SemanticQueryState
  reason?: string
  hits: SemanticHit[]
  /** 查询范围内已追平的条目数 / 条目总数（覆盖率）。 */
  covered: number
  total: number
}

export interface SemanticQueryParams {
  q: string
  kinds?: readonly SearchKind[]
  project_id?: number
  workflow_id?: string
  limit?: number
}

export const searchSemanticApi = {
  async get(): Promise<SemanticView> {
    const res = await api.get<SemanticView>('/search/semantic')
    return res.data
  },

  async update(upd: SemanticUpdate): Promise<SemanticView> {
    const res = await api.put<SemanticView>('/search/semantic', upd)
    return res.data
  },

  /** 保存（或替换）API Key：服务端校验、加密后存库，响应里没有明文。 */
  async setKey(apiKey: string): Promise<SemanticView> {
    const res = await api.put<SemanticView>('/search/semantic/key', { api_key: apiKey })
    return res.data
  },

  async clearKey(): Promise<SemanticView> {
    const res = await api.delete<SemanticView>('/search/semantic/key')
    return res.data
  },

  /**
   * 测试连接：服务端用已保存的密钥向服务发一句固定的英文。draft 是尚未保存的非机密字段（只对这一次测试有效，不保存）。
   * 服务端的各种失败都在 result 里（接口本身返回 200）；草稿不合法 400、太频繁 429 会作为错误抛出。
   */
  async test(draft?: SemanticUpdate): Promise<SemanticTestResponse> {
    const body = draft && Object.keys(draft).length > 0 ? { draft } : {}
    // 服务端的单次请求最长按配置的超时（最多 300 秒）；这里给出比默认的 15 秒宽松得多的上限，免得界面先放弃
    const res = await api.post<SemanticTestResponse>('/search/semantic/test', body, { timeout: 330000 })
    return res.data
  },

  /** 运行状态；detail 为 true 时再给每个项目的范围、覆盖率与预计 token（查询较重，设置页才用）。 */
  async status(detail = false): Promise<SemanticStatus> {
    const res = await api.get<SemanticStatus>('/search/semantic/status', { params: detail ? { detail: 1 } : undefined })
    return res.data
  },

  /** 总开关；打开前要求密钥可用且维度已填，否则 409 并给出原因（semanticErrorMessage 会原样取出）。 */
  async setEnabled(enabled: boolean): Promise<SemanticStatus> {
    const res = await api.put<SemanticStatus>('/search/semantic/enabled', { enabled })
    return res.data
  },

  /** 修改勾选范围（给哪个改哪个）。范围缩小时，范围外的向量在响应返回之前就已删除。 */
  async setScope(scope: { kinds?: readonly SearchKind[]; project_ids?: readonly number[] }): Promise<{ scope: SemanticScopeResult; status: SemanticStatus }> {
    const res = await api.put<{ scope: SemanticScopeResult; status: SemanticStatus }>('/search/semantic/scope', scope)
    return res.data
  },

  async pause(): Promise<SemanticStatus> {
    const res = await api.post<SemanticStatus>('/search/semantic/pause')
    return res.data
  },

  async resume(): Promise<SemanticStatus> {
    const res = await api.post<SemanticStatus>('/search/semantic/resume')
    return res.data
  },

  async rescan(): Promise<SemanticStatus> {
    const res = await api.post<SemanticStatus>('/search/semantic/rescan')
    return res.data
  },

  /** 模型 / 维度变了之后确认重建：删掉旧向量并按新设置重新嵌入（会花 token）。 */
  async rebuild(): Promise<{ rebuild: { dropped_entries: number }; status: SemanticStatus }> {
    const res = await api.post<{ rebuild: { dropped_entries: number }; status: SemanticStatus }>('/search/semantic/rebuild', { confirm: true })
    return res.data
  },

  /** 删除全部向量并暂停；勾选与设置保留。 */
  async clearVectors(): Promise<{ cleared: { entries: number; chunks: number }; status: SemanticStatus }> {
    const res = await api.delete<{ cleared: { entries: number; chunks: number }; status: SemanticStatus }>('/search/semantic/vectors', { params: { confirm: 1 } })
    return res.data
  },

  /** 语义查询。服务端的各种「暂时用不了」都在回执的 state 里（接口返回 200）；只有范围不合法等才抛错。 */
  async query(params: SemanticQueryParams, signal?: AbortSignal): Promise<SemanticQueryResult> {
    const query: Record<string, string | number> = { q: params.q }
    if (params.kinds && params.kinds.length > 0) query.kinds = params.kinds.join(',')
    if (params.project_id) query.project_id = params.project_id
    if (params.workflow_id) query.workflow_id = params.workflow_id
    if (params.limit) query.limit = params.limit
    const res = await api.get<SemanticQueryResult>('/search/semantic/query', { params: query, signal })
    const data = res.data
    return { ...data, hits: Array.isArray(data?.hits) ? data.hits : [] }
  },

  /** 没有被完整嵌入的条目明细（类型、标题、所属项目、原因）。只读；缺的字段补默认值，界面不用再判空。 */
  async incomplete(): Promise<SemanticIncomplete> {
    const res = await api.get<Partial<SemanticIncomplete>>('/search/semantic/incomplete')
    const d = res.data ?? {}
    const counts = { truncated: 0, tail_rejected: 0, rejected: 0, too_short: 0, ...(d.counts ?? {}) }
    const items = Array.isArray(d.items) ? d.items.map(it => ({ ...it, projects: Array.isArray(it.projects) ? it.projects : [] })) : []
    return {
      total: typeof d.total === 'number' ? d.total : items.length,
      counts,
      items,
      more: d.more === true,
      entry_max_chunks: typeof d.entry_max_chunks === 'number' ? d.entry_max_chunks : 0,
      min_runes: typeof d.min_runes === 'number' ? d.min_runes : 0
    }
  },

  async usage(days = 14): Promise<SemanticUsageDay[]> {
    const res = await api.get<{ days: SemanticUsageDay[] }>('/search/semantic/usage', { params: { days } })
    return Array.isArray(res.data?.days) ? res.data.days : []
  },
}

/** 取出接口错误里给用户看的那句话（服务端的 error 字段不含密钥）。 */
export function semanticErrorMessage(err: unknown, fallback = '操作失败，请稍后重试'): string {
  const e = err as { response?: { status?: number; data?: { error?: string } }; message?: string; code?: string }
  const server = e?.response?.data?.error
  if (typeof server === 'string' && server.trim()) return server.trim()
  if (e?.response?.status === 413) return '请求内容过大'
  if (e?.code === 'ECONNABORTED') return '等待超时，请稍后重试'
  if (typeof e?.message === 'string' && /network error/i.test(e.message)) return '网络连接失败，请检查网络后重试'
  return fallback
}
