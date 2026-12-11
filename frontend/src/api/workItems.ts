// 任务清单的 REST 封装（对应 internal/api/work_items.go）。
// 这里的「任务」是独立于会话的工作清单（WorkItem），与托管自驾的 tasksApi 无关。

import { api } from './client'
import { buildWorkItemListParams, normalizeBoardWhy, type BoardWhy, type WorkItemListQuery } from '../lib/workItems'
import type {
  WorkCounts,
  WorkImproveDelivery,
  WorkItem,
  WorkKind,
  WorkModule,
  WorkModuleStats,
  WorkOffered,
  WorkSessionLink,
  WorkStage,
  WorkState,
  WorkflowStat,
} from '../lib/workItems'
import { normalizeWorkSearchResult, type WorkSearchRequest, type WorkSearchResult } from '../lib/workSearch'

// 查询条件的类型与「条件 → 请求参数」的纯函数在 lib/workItems.ts（便于单测）；这里转出类型，外部引用不变。
export type { WorkItemListQuery }

export interface WorkItemList {
  items: WorkItem[]
  counts: WorkCounts
  workflows: WorkflowStat[]
  /** 指定了 workflow_id 时才有：该工作流的规划树（树序的扁平列表）与未归类任务的汇总。 */
  modules: WorkModule[]
  unassigned: WorkModuleStats | null
  /** 指定了 workflow_id 时才有：这个工作流所在的任务板（同一个项目的工作流共用一张板）。 */
  board_key: string
  /** 任务被钉在与目录归属不同的板上时才有（服务端平常不带这个字段）；没有时为 null。 */
  board_why: BoardWhy | null
  /** 清单按最近更新取前 N 条，条数顶到上限时为 true：更早更新的可能被略去了（页面据此如实说明）。 */
  truncated: boolean
  /** 只有 with_links 时才有：这个工作流里哪个会话涉及哪个任务、做了什么。 */
  links: WorkSessionLink[]
  /** 各工作流手上待接取的协作任务个数与最早派出时间（全局口径，不随过滤变）；没有待接取的指派时是空数组（服务端此时不带这个字段）。侧栏徽标用（#180 B3b）。 */
  offered: WorkOffered[]
}

export interface WorkItemCreate {
  workflow_id: string
  title: string
  kind?: WorkKind
  /** 阶段；不传 = 未标注（界面按类型推导一个默认值）。 */
  stage?: WorkStage
  state?: WorkState
  labels?: string[]
  refs?: string[]
  /** 任务内容的说明：这件事是什么、做到什么算完成（最长 1000 字）。 */
  description?: string
  progress?: string
  note?: string
  parent_id?: number
  /** 归入的模块 / 功能；不传 = 未归类。 */
  module_id?: number
  /** 显式完成度 0–100；不传 = 由子任务 / 状态推导。 */
  percent?: number
  /** 直接指派给同一张任务板上的另一个工作流；不传 = 不指派。 */
  assignee_workflow_id?: string
  /** 计划字段（#330 R2）：截止与「不早于」（RFC3339）、前置（`#12` 任务 / `Q23` 确认卡，最多 10 个）；不传 = 不设。 */
  due_at?: string
  not_before?: string
  blocked_by?: string[]
  /** 暂缓任务的恢复条件（#424，一句话，≤ 300 字）；新建时直接置搁置要带它（或前置 / 不早于）。 */
  resume_when?: string
}

/** 缺省的字段保持不变；parent_id 传 0 表示解除父任务，module_id 传 0 表示取消归类，percent 传 -1 表示清除显式值，stage 传空串表示清除标注。 */
export interface WorkItemPatch {
  title?: string
  kind?: WorkKind
  stage?: WorkStage | ''
  state?: WorkState
  labels?: string[]
  refs?: string[]
  /** 传空串 = 清除；只改描述不算进展（不动「最近进展」时间、不占时间线）。 */
  description?: string
  progress?: string
  conclusion?: string
  parent_id?: number
  module_id?: number
  percent?: number
  note?: string
  /** 指派 / 改派 / 撤销：不传 = 不动，空串 = 撤销指派，非空 = 指派给这个工作流（共享任务板）。 */
  assignee_workflow_id?: string
  /** 协作动作；网页上人通常不用（直接改状态即可），不能和 assignee_workflow_id 同时给。 */
  claim?: 'accept' | 'decline' | 'deliver' | 'accept_delivery' | 'reject_delivery'
  /** 计划字段（#330 R2）：不传 = 不动，空串 / 空数组 = 清除；只改它们不算进展（不动「最近进展」时间、不占时间线）。 */
  due_at?: string
  not_before?: string
  blocked_by?: string[]
  /** 暂缓任务的恢复条件：不传 = 不动，空串 = 清除；置 shelved 必须写明怎么回来（它 / 前置 / 不早于至少一项）。 */
  resume_when?: string
}

export interface WorkModuleCreate {
  workflow_id: string
  /** 0 / 不传 = 顶层模块；否则在这个模块下建功能。 */
  parent_id?: number
  name: string
  description?: string
}

export interface WorkModulePlan {
  modules: WorkModule[]
  unassigned: WorkModuleStats | null
}

export interface WorkModuleDeleted {
  path: string
  /** 回到上一级（或变成未归类）的任务数。 */
  moved_tasks: number
  /** 一起删除的功能数（删除顶层模块时）。 */
  removed_features: number
}

/** 会话时间线上的一条任务进展（智能体写的一次更新），对应 GET /workflows/:id/work-updates。 */
export interface WorkflowUpdate {
  id: number
  seq: number
  title: string
  /** 任务现在的状态（不是这次更新当时的状态，当时的看 to_state）。 */
  state: string
  from_state?: string
  to_state?: string
  text?: string
  actor_kind: string
  created_at: string
}

/** GET /work-items 的响应整理成 WorkItemList：缺的字段补默认值，调用方不必区分「没带」与「没有」。 */
function normalizeWorkItemList(raw: unknown): WorkItemList {
  const data = (raw || {}) as Record<string, any>
  return {
    items: data.items || [],
    counts: data.counts || {},
    workflows: data.workflows || [],
    modules: data.modules || [],
    unassigned: data.unassigned || null,
    board_key: data.board_key || '',
    board_why: normalizeBoardWhy(data.board_why),
    truncated: data.truncated === true,
    links: data.links || [],
    // 没有待接取的指派时服务端不带这个字段：统一成空数组
    offered: Array.isArray(data.offered) ? data.offered : [],
  }
}

/** 响应头里的 ETag（没有 = 空串）。axios 1.x 的 headers 是 AxiosHeaders，键统一小写；两种取法都试，免得换版本时悄悄丢掉。 */
function etagOf(headers: unknown): string {
  const h = headers as { get?: (name: string) => unknown; etag?: unknown } | null | undefined
  const v = h?.get?.('etag') ?? h?.etag
  return typeof v === 'string' ? v : ''
}

function statusOf(err: unknown): number | undefined {
  return (err as { response?: { status?: number } } | null | undefined)?.response?.status
}

export const workItemsApi = {
  /** 一个工作流里智能体写下的任务进展，按提交时间升序（最新的 limit 条）。 */
  async workflowUpdates(workflowId: string, opts: { since?: string; limit?: number } = {}): Promise<WorkflowUpdate[]> {
    const params: Record<string, string | number> = {}
    if (opts.since) params.since = opts.since
    if (opts.limit) params.limit = opts.limit
    const res = await api.get(`/workflows/${encodeURIComponent(workflowId)}/work-updates`, { params })
    return res.data?.updates || []
  },

  async list(q: WorkItemListQuery = {}): Promise<WorkItemList> {
    const params = buildWorkItemListParams(q)
    const res = await api.get('/work-items', { params })
    return normalizeWorkItemList(res.data)
  },

  /**
   * 会话页的任务清单：这个工作流所在任务板上的全部任务 + 「会话 ↔ 任务」关联，瘦身形态（slim：不带说明、进度 / 结论截短，#365 S1）。
   * 整个仓库里只有这一处请求 slim——任务页的整表 / 计数 / 详情 / 子任务都要看全文。
   * 同时请求精简视图 view=feed（#365 S2b）：响应只含这张板自己的内容，不带任务页 / 侧栏用的汇总（含跨板的全局口径），
   * ETag 才只由这张板决定。会话页只读 items 与 links，两种视图对它没有区别。
   *
   * ifNoneMatch 非空时是手动的条件请求（#365 S2a）：同一张任务板上所有工作流的清单是同一份内容、同一个 ETag，
   * 所以拿上一份（哪怕是另一个工作流取的）的 ETag 来问，没变就回 304、无正文，调用方复用手里那份。
   * 页面显式带了 If-None-Match，浏览器就不再替我们做条件请求、而是把 304 原样交给页面。
   */
  async listFeed(workflowId: string, ifNoneMatch = ''): Promise<{ notModified: true } | { notModified: false; list: WorkItemList; etag: string }> {
    const params = buildWorkItemListParams({ workflow_id: workflowId, with_links: true, slim: true, view: 'feed' })
    try {
      const res = await api.get('/work-items', { params, headers: ifNoneMatch ? { 'If-None-Match': ifNoneMatch } : undefined })
      return { notModified: false, list: normalizeWorkItemList(res.data), etag: etagOf(res.headers) }
    } catch (err) {
      if (ifNoneMatch && statusOf(err) === 304) return { notModified: true }
      throw err
    }
  },

  /**
   * 任务页的服务端检索（#279）：搜这张任务板的全部任务（不受清单 500 条 / 已结束近 30 天的限制），
   * 命中按「编号 > 标题 > 其它」再按最近更新排好，带命中片段、各状态的命中数与下一页的偏移。
   * signal 用来在连着敲字时取消上一次请求。
   */
  async search(q: WorkSearchRequest, signal?: AbortSignal): Promise<WorkSearchResult> {
    const params: Record<string, string | number> = { workflow_id: q.workflow_id, q: q.q }
    if (q.state?.length) params.state = q.state.join(',')
    if (q.kind?.length) params.kind = q.kind.join(',')
    if (q.limit) params.limit = q.limit
    if (q.offset) params.offset = q.offset
    const res = await api.get('/work-items/search', { params, signal })
    return normalizeWorkSearchResult(res.data)
  },

  async get(id: number): Promise<WorkItem> {
    const res = await api.get(`/work-items/${id}`)
    return res.data.item
  },

  /**
   * 按「工作流 + 板内序号 #N」取任务：正文、汇报与链接里写的 #N 是板内序号（每张板各自从 1 数起，同一个项目的工作流共用一套），
   * 不是 get() 用的数据库编号——两者混用会打开别的任务（#242）。这张板上没有这个序号返回 null。
   */
  async getBySeq(workflowId: string, seq: number): Promise<WorkItem | null> {
    try {
      const res = await api.get('/work-items/by-seq', { params: { workflow_id: workflowId, seq } })
      return res.data.item ?? null
    } catch (err) {
      if ((err as { response?: { status?: number } })?.response?.status === 404) return null
      throw err
    }
  },

  /** 这个工作流所在的任务板上能被指派的工作流编号（项目板 = 项目里的全部工作流；独立板为空）：详情里「指派」下拉按需取。 */
  async assignees(workflowId: string): Promise<{ boardKey: string; members: string[] }> {
    const res = await api.get('/work-items/assignees', { params: { workflow_id: workflowId } })
    return { boardKey: res.data?.board_key || '', members: res.data?.members || [] }
  },

  async create(body: WorkItemCreate): Promise<WorkItem> {
    const res = await api.post('/work-items', body)
    return res.data.item
  },

  async update(id: number, patch: WorkItemPatch): Promise<{ item: WorkItem; changed: boolean }> {
    const res = await api.put(`/work-items/${id}`, patch)
    return { item: res.data.item, changed: Boolean(res.data.changed) }
  },

  async remove(id: number): Promise<void> {
    await api.delete(`/work-items/${id}`)
  },

  async linkSession(id: number, sessionId: string): Promise<WorkItem> {
    const res = await api.post(`/work-items/${id}/sessions`, { session_id: sessionId })
    return res.data.item
  },

  async unlinkSession(id: number, sessionId: string): Promise<WorkItem> {
    const res = await api.delete(`/work-items/${id}/sessions/${encodeURIComponent(sessionId)}`)
    return res.data.item
  },

  /**
   * 在任务上发起改进需求（发现问题 / 想改成别的样子）：任务回到进行中并标为「改进」阶段，
   * 同时把这段话交给工作流里的智能体。delivered 说明是作为它正在等的这一轮回复（session），还是放进了收件箱（queued）。
   */
  async improve(id: number, text: string): Promise<{ item: WorkItem; delivered: WorkImproveDelivery }> {
    const res = await api.post(`/work-items/${id}/improve`, { text })
    return { item: res.data.item, delivered: res.data.delivered === 'session' ? 'session' : 'queued' }
  },
}

/** 任务模块规划（internal/api/work_modules.go）：每个工作流一棵最多两层的树，模块 → 功能。 */
export const workModulesApi = {
  async list(workflowId: string): Promise<WorkModulePlan> {
    const res = await api.get('/work-modules', { params: { workflow_id: workflowId } })
    return { modules: res.data?.modules || [], unassigned: res.data?.unassigned || null }
  },

  async create(body: WorkModuleCreate): Promise<WorkModule> {
    const res = await api.post('/work-modules', body)
    return res.data.module
  },

  async update(id: number, patch: { name?: string; description?: string }): Promise<WorkModule> {
    const res = await api.put(`/work-modules/${id}`, patch)
    return res.data.module
  },

  /** 在同级里上移 / 下移一格，返回最新的规划树。 */
  async move(id: number, direction: 'up' | 'down'): Promise<WorkModulePlan> {
    const res = await api.post(`/work-modules/${id}/move`, { direction })
    return { modules: res.data?.modules || [], unassigned: res.data?.unassigned || null }
  },

  async remove(id: number): Promise<WorkModuleDeleted> {
    const res = await api.delete(`/work-modules/${id}`)
    return {
      path: res.data?.path || '',
      moved_tasks: res.data?.moved_tasks || 0,
      removed_features: res.data?.removed_features || 0,
    }
  },
}

/** 把接口错误翻译成可直接展示的一句话（后端对业务错误返回中文 error 字段）。 */
export function workErrorMessage(err: unknown, fallback = '操作失败，请稍后重试'): string {
  const e = err as { response?: { data?: { error?: string } }; message?: string }
  return e?.response?.data?.error || e?.message || fallback
}
