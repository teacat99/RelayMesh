// 全文检索的 REST 封装（#266，对应 internal/api/search.go）。只有登录的「人」能调用。
//
// 一次搜六类内容：文档、任务、确认项、会话轮次、用户追加、群消息。服务端用 SQLite FTS5 做词法检索，索引只负责「提名候选」，
// 每条命中都会回源再核对一遍文字与归属，所以这里拿到的命中不会是已删除 / 已改走的内容。

import { api } from './client'
import { normalizeAgentAccess, normalizeAgentQuotaInfo, type AgentSearchAccess, type AgentSearchQuota, type AgentSearchQuotaInfo } from '../lib/agentSearch'
import { normalizeSearchHintsInfo, type SearchHintsConfig, type SearchHintsInfo } from '../lib/searchHints'
import { normalizeIndexStatus, searchRequestParams } from '../lib/searchUi'

export type SearchKind = 'doc' | 'task' | 'confirm' | 'session' | 'message' | 'chat'

export interface SearchHit {
  kind: SearchKind
  /** 该类内容在服务端的主键：文档 / 任务 / 确认项 / 用户追加 / 群消息是数据库编号的字符串（用户追加的编号就是「追加 #12」里的 12），会话是会话编号。 */
  ref: string
  title: string
  /** 命中处的上下文（纯文本，已截短）；高亮靠响应里的 terms 在前端完成。 */
  snippet?: string
  workflow_id?: string
  /** 文档 / 任务所属项目；没有归属项目时缺省。 */
  project_id?: number
  /** 群消息所在的群（对话）编号。 */
  conversation_id?: string
  /** 文档编号内序号 / 任务板内序号（#N）/ 确认项序号（Q<N>）/ 群消息序号。 */
  seq?: number
  /** 文档路径。 */
  path?: string
  status?: string
  /** 子类型：文档种类 / 任务种类 / 确认项种类 / 会话种类。 */
  sub?: string
  /** 群消息发送者。 */
  actor?: string
  archived?: boolean
  /** 命中落在标题（含路径 / 标签）里；标题命中排在只有正文命中的前面。 */
  title_match: boolean
  updated_at: string
}

export interface SearchResult {
  hits: SearchHit[]
  /** 还有更多时的续翻游标；原样传回 cursor 即可。 */
  next_cursor?: string
  /** 这一页扫描量触顶：结果可能不完整，用 next_cursor 继续往后找。 */
  truncated?: boolean
  /** 索引还在回填（刚升级或刚打开）：结果可能不完整。 */
  building?: boolean
  /** 检索词里能走索引的部分不够（例如只有单个汉字）：没有做检索。 */
  too_short?: boolean
  /** 归一化后的检索词，用来在片段里高亮。 */
  terms?: string[]
}

export interface SearchParams {
  q: string
  /** 只搜这些类型；空 / 缺省 = 六类都搜。 */
  kinds?: readonly SearchKind[]
  /** 只搜某个项目（含它的成员会话与群）；与 workflow_id 互斥。 */
  project_id?: number
  /** 只搜某个会话；与 project_id 互斥。 */
  workflow_id?: string
  include_archived?: boolean
  limit?: number
  cursor?: string
}

/** 全文索引不可用的原因：disabled 手动关了 / env_off 环境变量强制关 / unsupported 这套 SQLite 不支持 / error 其它故障。 */
export type SearchUnavailableReason = 'disabled' | 'env_off' | 'unsupported' | 'error'

/** 服务端回 503 search_unavailable：不是故障，界面据原因给出说明（或提供「开启」）。 */
export class SearchUnavailableError extends Error {
  readonly reason: SearchUnavailableReason
  readonly detail: string
  constructor(reason: SearchUnavailableReason, detail = '', message = '') {
    super(message || `全文索引不可用（${reason}）`)
    this.name = 'SearchUnavailableError'
    this.reason = reason
    this.detail = detail
  }
}

export interface SearchKindStatus {
  kind: SearchKind
  /** 索引里已有条目的行数。 */
  indexed: number
  /** 源表里应当被索引的行数。 */
  source: number
  /** 完成回填的时间（Unix 毫秒）；0 = 还没回填完。 */
  ready_at: number
}

export interface SearchIndexStatus {
  enabled: boolean
  available: boolean
  reason?: SearchUnavailableReason
  detail?: string
  /** 还有类型没回填完。 */
  building: boolean
  rebuilding: boolean
  schema_version: number
  stale: number
  pending: number
  last_sync_ms: number
  kinds: SearchKindStatus[]
  /** 设置里「页面搜索走全文索引」的开关（#266 / 1c）：关着时各页面（见 page_index_pages）回到原来的搜索。 */
  page_index: boolean
  /** 已经接入这个开关的页面代码（work_items 任务页 / docs 文档 / conversation 会话与群聊面板）；还没有页面接入时是空数组。 */
  page_index_pages: string[]
}

const REASONS: readonly string[] = ['disabled', 'env_off', 'unsupported', 'error']

/** 把 axios 错误里的 503 search_unavailable / 409 翻成 SearchUnavailableError；不是的原样抛回。 */
function asUnavailable(error: unknown): never {
  const resp = (error as { response?: { status?: number; data?: { error?: string; reason?: string; detail?: string; message?: string } } })?.response
  const data = resp?.data
  if ((resp?.status === 503 && data?.error === 'search_unavailable') || (resp?.status === 409 && data?.reason)) {
    const reason = REASONS.includes(data?.reason ?? '') ? (data?.reason as SearchUnavailableReason) : 'error'
    throw new SearchUnavailableError(reason, data?.detail ?? '', data?.message ?? data?.error ?? '')
  }
  throw error
}

export const searchApi = {
  async search(params: SearchParams, signal?: AbortSignal): Promise<SearchResult> {
    try {
      const res = await api.get('/search', { params: searchRequestParams(params), signal })
      const data = res.data as SearchResult
      return { ...data, hits: Array.isArray(data?.hits) ? data.hits : [] }
    } catch (error) {
      return asUnavailable(error)
    }
  },

  async status(): Promise<SearchIndexStatus> {
    const res = await api.get('/search/status')
    return normalizeIndexStatus(res.data)
  },

  /** 打开 / 关闭全文索引：立即生效并持久化；环境变量强制关闭时打开会被拒绝（SearchUnavailableError env_off）。 */
  async setIndexEnabled(enabled: boolean): Promise<SearchIndexStatus> {
    try {
      const res = await api.put('/search/settings', { index_enabled: enabled })
      return normalizeIndexStatus(res.data?.index)
    } catch (error) {
      return asUnavailable(error)
    }
  },

  /** 打开 / 关闭「页面搜索走全文索引」（#266 / 1c）：立即生效并持久化；只管页面里的搜索，不影响全局搜索与索引本身。 */
  async setPageIndexEnabled(enabled: boolean): Promise<SearchIndexStatus> {
    const res = await api.put('/search/settings', { page_index_enabled: enabled })
    return normalizeIndexStatus(res.data?.index)
  },

  /** 智能体检索开关（#274）：MCP 的 search 工具能不能用全文 / 语义检索。只有网页登录的用户能读写；智能体令牌调用会得到 403。 */
  async getAgentAccess(): Promise<AgentSearchAccess> {
    const res = await api.get('/search/agent-access')
    return normalizeAgentAccess(res.data)
  },

  /** 改智能体检索开关：只传要改的那一项，另一项不动；立即生效，返回改完后的两项。 */
  async setAgentAccess(patch: Partial<AgentSearchAccess>): Promise<AgentSearchAccess> {
    const res = await api.put('/search/agent-access', patch)
    return normalizeAgentAccess(res.data)
  },

  /** 智能体检索额度（#303 C）：search 工具每个令牌每分钟最多查几次，连同默认值与取值范围。只有网页登录的用户能读写。 */
  async getAgentQuota(): Promise<AgentSearchQuotaInfo> {
    const res = await api.get('/search/agent-quota')
    return normalizeAgentQuotaInfo(res.data)
  },

  /** 改额度：只传要改的那几项；服务端整体校验（范围 + 语义合计不小于每个令牌的额度），不合法返回 400 与说明；立即生效。 */
  async setAgentQuota(patch: Partial<AgentSearchQuota>): Promise<AgentSearchQuotaInfo> {
    const res = await api.put('/search/agent-quota', patch)
    return normalizeAgentQuotaInfo(res.data)
  },

  /** 恢复默认额度（60 / 6 / 30）。 */
  async resetAgentQuota(): Promise<AgentSearchQuotaInfo> {
    const res = await api.put('/search/agent-quota', { reset: true })
    return normalizeAgentQuotaInfo(res.data)
  },

  /** 相关线索（#303 D）：用户发消息时后台按含义找几条可能相关的旧内容挂在消息上。读设置、取值范围、默认值与自本次启动以来的统计；只有网页登录的用户能读写。 */
  async getHints(): Promise<SearchHintsInfo> {
    const res = await api.get('/search/hints')
    return normalizeSearchHintsInfo(res.data)
  },

  /** 改相关线索设置：只传要改的那几项（开关 / 条数 / 相似度下限 / 每小时上限）；服务端逐项校验范围，不合法返回 400 与说明；立即生效。 */
  async setHints(patch: Partial<SearchHintsConfig>): Promise<SearchHintsInfo> {
    const res = await api.put('/search/hints', patch)
    return normalizeSearchHintsInfo(res.data)
  },

  /** 恢复默认（开 / 3 条 / 0.60 / 每小时 30 次）。 */
  async resetHints(): Promise<SearchHintsInfo> {
    const res = await api.put('/search/hints', { reset: true })
    return normalizeSearchHintsInfo(res.data)
  },
}
