// 任务页的服务端检索（#279）：与 internal/store/work_search.go 对应的类型，以及一组纯函数
// （状态按钮的选法、命中片段的栏目名、结果说明文字、响应的容错整理）。没有任何副作用，方便单测。
//
// 任务页的搜索框原来只在「已载入的清单」里本地过滤（清单最多 500 条、已结束的只载入近 30 天），更早的任务搜不到。
// 现在搜索时整页换成服务端检索结果视图：搜的是这张任务板的全部任务，规则与全局搜索一致。

import { WORK_FILTER_ORDER, WORK_STATES, isWorkState, type TaskRow, type WorkItem, type WorkState } from './workItems'

/** 检索结果一页的条数（服务端默认也是 50，上限 100）。 */
export const WORK_SEARCH_PAGE_SIZE = 50
/** 服务端对一页条数的上限；刷新时一次取回已加载的那么多条，每次最多取这么多。 */
export const WORK_SEARCH_MAX_PAGE = 100

/** 命中片段来自任务的哪一栏（与服务端 WorkSnippet* 常量一致）。标题命中不出片段。 */
export type WorkSnippetField = 'description' | 'progress' | 'conclusion' | 'labels' | 'module' | 'workflow'

export interface WorkSearchHit {
  /** 完整的任务（与任务清单里的一条一样）。 */
  item: WorkItem
  /** 第一个带命中词的栏里取出的片段；只有标题命中时没有。 */
  snippet?: string
  snippet_field?: WorkSnippetField | string
  /** 标题就满足了全部检索词（或含整个检索词）。 */
  title_match?: boolean
  /** 检索词就是这条任务的编号（#12 / 12）。 */
  seq_match?: boolean
}

/** 检索结果里一行要多画的东西：高亮用的词、命中片段与它来自哪一栏、是不是按编号命中（任务行的 search 属性）。 */
export interface WorkRowSearch {
  terms: readonly string[]
  snippet?: string
  snippetField?: string
  seqMatch?: boolean
}

/** 这次检索是走索引还是回退成了整串匹配（reason 见 internal/store/search_candidates.go）。 */
export interface WorkSearchInfo {
  mode: 'index' | 'legacy'
  reason?: string
}

export interface WorkSearchResult {
  hits: WorkSearchHit[]
  /** 按状态 / 类型筛选之后的命中总数。 */
  total: number
  /** 这张任务板一共有多少个任务（不论命中与否）：「在 N 个任务里找到 M 个」的 N。 */
  scope_total: number
  /** 各状态的命中数：受类型筛选影响、不受状态筛选影响（与列表页的状态按钮同口径）。 */
  facets: { states: Record<WorkState, number> }
  /** 归一后的检索词（小写、全角转半角），高亮用。 */
  terms: string[]
  search: WorkSearchInfo
  /** 还有更多命中时是下一页的偏移；没有更多时为空。 */
  next_offset: number | null
}

export interface WorkSearchRequest {
  workflow_id: string
  q: string
  /** 空 = 全部状态。 */
  state?: WorkState[]
  /** 空 = 全部类型。 */
  kind?: string[]
  limit?: number
  offset?: number
}

const SNIPPET_LABEL: Record<WorkSnippetField, string> = {
  description: '说明',
  progress: '进度',
  conclusion: '结论',
  labels: '标签',
  module: '模块',
  workflow: '工作流',
}

/** 命中片段来自哪一栏的中文名；没有片段或不认识的栏返回空串（界面就不写栏名）。 */
export function snippetFieldLabel(field: string | undefined | null): string {
  return field && Object.prototype.hasOwnProperty.call(SNIPPET_LABEL, field) ? SNIPPET_LABEL[field as WorkSnippetField] : ''
}

/** 搜索框里有没有检索词（只有空白不算）：有就进入检索结果视图。 */
export function isWorkSearchQuery(raw: string | null | undefined): boolean {
  return (raw ?? '').trim().length > 0
}

/**
 * 点一个状态按钮：空数组表示「全部状态」（六个按钮都亮着）。
 * 全部状态下点某一个 = 只看这一个；之后再点是加入 / 移出；移空或凑齐六个都回到「全部」。
 * 与全局搜索的类型筛选同一个手感（searchUi.toggleKind）。
 */
export function toggleWorkState(selected: readonly WorkState[], state: WorkState): WorkState[] {
  if (selected.length === 0) return [state]
  const next = selected.includes(state) ? selected.filter(s => s !== state) : [...selected, state]
  if (next.length === 0 || next.length >= WORK_STATES.length) return []
  return WORK_FILTER_ORDER.filter(s => next.includes(s))
}

/** 状态按钮此刻是不是亮着：没有选择（全部）时六个都亮。 */
export function isStateOn(selected: readonly WorkState[], state: WorkState): boolean {
  return selected.length === 0 || selected.includes(state)
}

/** 任务页保存的状态筛选记录的版本：2 = 状态芯片里有「评审」（#325）。 */
export const SAVED_FILTER_VERSION = 2

/**
 * 旧版本（没有评审芯片）存下的状态筛选补上「评审」：那份筛选是用户没见过评审时存下的，不代表「不想看评审」，
 * 不补的话升级后评审任务会在任务页悄悄看不见。已经是新版本、本来就带评审、或是空（= 用默认）的原样返回。
 * 补完仍按芯片的排列顺序给出。
 */
export function migrateSavedStates(states: readonly WorkState[] | undefined, version: number | undefined): WorkState[] | undefined {
  if (!Array.isArray(states) || states.length === 0) return states as WorkState[] | undefined
  if ((version ?? 1) >= SAVED_FILTER_VERSION || states.includes('user_review')) return states as WorkState[]
  return WORK_FILTER_ORDER.filter(s => s === 'user_review' || states.includes(s))
}

export function emptyStateCounts(): Record<WorkState, number> {
  return { todo: 0, user_review: 0, doing: 0, review: 0, done: 0, shelved: 0, abandoned: 0 }
}

function count(v: unknown): number {
  return typeof v === 'number' && Number.isFinite(v) && v > 0 ? Math.floor(v) : 0
}

/**
 * 把服务端的响应整理成前端要的形状：缺字段（旧版本服务端、被代理改写）时给出安全的默认值，
 * 不认识的状态键丢掉，不会让界面因为一个字段读不出来而整页报错。
 */
export function normalizeWorkSearchResult(raw: unknown): WorkSearchResult {
  const r = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  const hits: WorkSearchHit[] = []
  if (Array.isArray(r.hits)) {
    for (const h of r.hits) {
      const hit = h as Partial<WorkSearchHit> | null
      if (hit && typeof hit === 'object' && hit.item && typeof hit.item === 'object') hits.push(hit as WorkSearchHit)
    }
  }
  const states = emptyStateCounts()
  const rawStates = ((r.facets as { states?: unknown } | undefined)?.states ?? {}) as Record<string, unknown>
  for (const key of Object.keys(rawStates)) if (isWorkState(key)) states[key] = count(rawStates[key])
  const search = (r.search ?? {}) as { mode?: unknown; reason?: unknown }
  const next = r.next_offset
  return {
    hits,
    total: count(r.total),
    scope_total: count(r.scope_total),
    facets: { states },
    terms: Array.isArray(r.terms) ? r.terms.filter((t): t is string => typeof t === 'string' && t !== '') : [],
    search: {
      mode: search.mode === 'legacy' ? 'legacy' : 'index',
      ...(typeof search.reason === 'string' && search.reason ? { reason: search.reason } : {}),
    },
    next_offset: typeof next === 'number' && Number.isInteger(next) && next > 0 ? next : null,
  }
}

/** 把命中变成列表行（检索结果是平铺的：没有子任务缩进，也没有折叠）。 */
export function hitRows(hits: readonly WorkSearchHit[]): TaskRow[] {
  return hits.map(h => ({ item: h.item, depth: 0, childCount: 0, collapsed: false }))
}

/** 每条命中交给任务行的检索属性（与 hitRows 一一对应）。 */
export function hitRowSearch(hits: readonly WorkSearchHit[], terms: readonly string[]): WorkRowSearch[] {
  return hits.map(h => ({
    terms,
    ...(h.snippet ? { snippet: h.snippet } : {}),
    ...(h.snippet_field ? { snippetField: h.snippet_field } : {}),
    ...(h.seq_match ? { seqMatch: true } : {}),
  }))
}

/** 按任务编号合并两批命中（翻页追加、刷新时重叠）：先出现的位置保留，后来的覆盖内容，不会出现同一个任务两行。 */
export function mergeHits(prev: readonly WorkSearchHit[], next: readonly WorkSearchHit[]): WorkSearchHit[] {
  const out: WorkSearchHit[] = []
  const at = new Map<number, number>()
  for (const h of [...prev, ...next]) {
    const id = h.item.id
    const i = at.get(id)
    if (i === undefined) {
      at.set(id, out.length)
      out.push(h)
    } else {
      out[i] = h
    }
  }
  return out
}

/**
 * 结果区顶上的一句话：「找到 3 个任务（这张任务板共 520 个）」。
 * 状态 / 类型筛选把命中缩小了时，说明是在「全部命中」里筛出来的几个，免得人以为只搜到这么多。
 */
export function searchSummaryText(total: number, scopeTotal: number, narrowedBy: boolean): string {
  const scope = scopeTotal > 0 ? `（这张任务板共 ${scopeTotal} 个任务）` : ''
  if (total <= 0) return narrowedBy ? '按当前的状态 / 类型筛选没有命中' : '没有命中'
  return narrowedBy ? `筛选后有 ${total} 个任务${scope}` : `找到 ${total} 个任务${scope}`
}

/**
 * 这次检索走了什么路的一句补充说明：只有对用户有意义的才写——
 * 索引还在建立（结果以后可能不同）、索引出错回退。开关关了 / 词太短 / 命中太多 / 一条都没有，都是正常的回退，不打扰。
 */
export function searchModeNote(info: WorkSearchInfo | null | undefined): string {
  if (!info || info.mode !== 'legacy') return ''
  switch (info.reason) {
    case 'building':
      return '搜索索引还在建立，这次按整串文字匹配；建好后多词、英文前缀等搜法会更准'
    case 'error':
      return '全文索引暂时不可用，这次按整串文字匹配'
    default:
      return ''
  }
}

/** 没有命中时的建议：区分「筛选太窄」「词太具体」两种情况。 */
export function emptyResultHint(narrowedBy: boolean): string {
  return narrowedBy
    ? '当前的状态 / 类型筛选可能把命中藏起来了：点上面的状态按钮或把类型改回「全部类型」，再看看。'
    : '换一个更短或更常见的词试试；多个词用空格隔开，要求都包含；也可以直接输入 #编号。'
}

/** 检索失败、退回本地筛选时的提示（原因由调用方给）。 */
export function degradedNotice(reason: string): string {
  const why = reason.trim() ? `（${reason.trim()}）` : ''
  return `服务端检索暂时不可用${why}，已改为只在已加载的任务里筛选，可能不全。`
}
