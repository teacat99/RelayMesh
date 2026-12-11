// 全局搜索（#266）界面用的纯逻辑：类型筛选、请求参数、命中怎么跳转、片段高亮、各类命中的标题与说明行。
// 不依赖 Vue / DOM / axios（只引类型），便于单元测试；接口封装在 api/search.ts，状态在 stores/globalSearch.ts。
import type { SearchHit, SearchIndexStatus, SearchKind, SearchParams } from '../api/search'
import { linkRefHref } from './linkRefs'

/** 六类内容的固定顺序：筛选条、分组、状态页都按这个顺序排。 */
export const SEARCH_KIND_ORDER: readonly SearchKind[] = ['doc', 'task', 'confirm', 'session', 'message', 'chat']

export const SEARCH_KIND_LABEL: Readonly<Record<SearchKind, string>> = {
  doc: '文档',
  task: '任务',
  confirm: '确认项',
  session: '会话',
  message: '用户追加',
  chat: '群消息',
}

/** 命中左侧类型徽标的配色：每类一种色相，扫一眼就能分辨。 */
export const SEARCH_KIND_TONE: Readonly<Record<SearchKind, string>> = {
  doc: 'bg-sky-500/10 text-sky-700 dark:text-sky-300 border-sky-500/30',
  task: 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 border-emerald-500/30',
  confirm: 'bg-amber-500/10 text-amber-700 dark:text-amber-300 border-amber-500/30',
  session: 'bg-violet-500/10 text-violet-700 dark:text-violet-300 border-violet-500/30',
  message: 'bg-cyan-500/10 text-cyan-700 dark:text-cyan-300 border-cyan-500/30',
  chat: 'bg-rose-500/10 text-rose-700 dark:text-rose-300 border-rose-500/30',
}

/** 每类内容的一句话说明（筛选条的悬停提示）。 */
export const SEARCH_KIND_HINT: Readonly<Record<SearchKind, string>> = {
  doc: '项目文档与会话文档的标题、路径、标签与正文',
  task: '任务的标题、标签、说明、进展与结论',
  confirm: '确认项的提问、选项与回答',
  session: '会话各轮的汇报、你的回复与追加指令',
  message: '你在智能体工作期间追加的话（智能体读取之后才进入检索，撤回的不在其中）',
  chat: '项目群里的消息',
}

// ---------------------------------------------------------------------------
// 请求参数
// ---------------------------------------------------------------------------

/** 查询参数 → axios params：空值一律不带，类型列表用逗号连接，布尔用 1；项目与会话互斥（项目优先）。 */
export function searchRequestParams(p: SearchParams): Record<string, string | number> {
  const out: Record<string, string | number> = { q: p.q }
  if (p.kinds && p.kinds.length > 0) out.kinds = p.kinds.join(',')
  if (p.project_id && p.project_id > 0) out.project_id = p.project_id
  else if (p.workflow_id) out.workflow_id = p.workflow_id
  if (p.include_archived) out.include_archived = 1
  if (p.limit && p.limit > 0) out.limit = p.limit
  if (p.cursor) out.cursor = p.cursor
  return out
}

/**
 * 点一个类型筛选：空数组表示「全部类型」。
 * 全部状态下点某一类 = 只看这一类；之后再点是加入 / 移出；移空或凑齐六类都回到「全部」。
 */
export function toggleKind(selected: readonly SearchKind[], kind: SearchKind): SearchKind[] {
  if (selected.length === 0) return [kind]
  const next = selected.includes(kind) ? selected.filter(k => k !== kind) : [...selected, kind]
  if (next.length === 0 || next.length >= SEARCH_KIND_ORDER.length) return []
  return SEARCH_KIND_ORDER.filter(k => next.includes(k))
}

// ---------------------------------------------------------------------------
// 范围：跟着当前页面
// ---------------------------------------------------------------------------

export interface SearchContext {
  /** 当前页面所在的项目（0 = 没有）。 */
  projectId: number
  /** 当前页面所在的会话（空串 = 没有）。 */
  workflowId: string
}

type RouteLike = {
  name?: unknown
  params?: Record<string, string | string[] | undefined | null>
  query?: Record<string, unknown>
}

function firstString(v: unknown): string {
  const x = Array.isArray(v) ? v[0] : v
  return typeof x === 'string' ? x.trim() : ''
}

/**
 * 从当前路由读出「在哪个项目 / 哪个会话里」：项目页与项目内文档页有 projectId，任务页 / 文档页有 workflowId（路径参数）。
 * 会话页（首页）看的是侧栏里选中的会话 selectedWorkflowId：会话有了自己的地址（?wf=，#353 C1）之后，地址是从选中状态派生的、
 * 写入是异步的，刚点了另一张会话卡片的那一瞬间地址还是旧的，所以首页不能再「地址里有就以地址为准」。
 * 只有一种情况以地址为准：深链刚到、目标还没选中（pendingWorkflowId，来自 usePendingDeepLinkWf），此时选中的只是占位的默认会话。
 * 首页上什么都没选中时，退回地址里的 wf。都读不到就是空上下文，对话框里不提供「当前项目 / 当前会话」两个范围。
 */
export function searchContextFromRoute(route: RouteLike, selectedWorkflowId = '', pendingWorkflowId = ''): SearchContext {
  const pid = Number(firstString(route.params?.projectId))
  const projectId = Number.isInteger(pid) && pid > 0 ? pid : 0
  const fromParams = firstString(route.params?.workflowId)
  const fromQuery = firstString(route.query?.wf)
  let workflowId: string
  if (fromParams) workflowId = fromParams
  else if (route.name === 'home') workflowId = pendingWorkflowId.trim() || selectedWorkflowId.trim() || fromQuery
  else workflowId = fromQuery
  return { projectId, workflowId }
}

export type SearchScopeMode = 'all' | 'project' | 'workflow'

/** 范围选择落到请求参数；选了上下文里没有的范围时按「全部」处理。 */
export function scopeParams(mode: SearchScopeMode, ctx: SearchContext): Pick<SearchParams, 'project_id' | 'workflow_id'> {
  if (mode === 'project' && ctx.projectId > 0) return { project_id: ctx.projectId }
  if (mode === 'workflow' && ctx.workflowId) return { workflow_id: ctx.workflowId }
  return {}
}

/** 当前上下文里能选的范围（「全部」永远在，且排第一）。 */
export function availableScopes(ctx: SearchContext): SearchScopeMode[] {
  const out: SearchScopeMode[] = ['all']
  if (ctx.projectId > 0) out.push('project')
  if (ctx.workflowId) out.push('workflow')
  return out
}

/**
 * 「这批结果是按哪个范围搜出来的」的指纹：对话框关掉后又在别的页面打开时，用它判断留着的结果还算不算数。
 * 范围是「全部」（或选的范围在这个页面里不成立、实际按全部搜）时与页面无关，换页面不用重搜。
 */
export function searchScopeKey(mode: SearchScopeMode, ctx: SearchContext): string {
  const p = scopeParams(mode, ctx)
  if (p.project_id) return `p:${p.project_id}`
  if (p.workflow_id) return `w:${p.workflow_id}`
  return 'all'
}

// ---------------------------------------------------------------------------
// 命中 → 跳转
// ---------------------------------------------------------------------------

export type SearchTarget =
  /** 文档：交给 openDoc（属于项目就进项目内的文档页）。 */
  | { type: 'doc'; workflowId: string; path: string; projectId?: number }
  /** 站内地址：router.push。 */
  | { type: 'href'; href: string }
  /** 信息不足，没地方可去（旧数据缺字段）。 */
  | { type: 'none' }

/**
 * 每类命中的落点（与正文里的引用链接同一套深链，见 lib/linkRefs.ts 的 linkRefHref）：
 *   文档 → 文档页；任务 → 任务页并弹出详情；确认项 → 会话页并点名那张卡；会话轮次 → 会话页并选中那一轮；
 *   用户追加 → 它所属的会话页（追加不是会话里的一「轮」，没有更细的落点）；
 *   群消息 → 群页（群页还不支持按消息定位，先进到这个群）。
 */
export function searchHitTarget(hit: SearchHit): SearchTarget {
  const wf = hit.workflow_id ?? ''
  switch (hit.kind) {
    case 'doc':
      if (!wf || !hit.path) return { type: 'none' }
      return { type: 'doc', workflowId: wf, path: hit.path, ...(hit.project_id ? { projectId: hit.project_id } : {}) }
    case 'task':
      if (!wf || !hit.seq) return { type: 'none' }
      return { type: 'href', href: linkRefHref({ kind: 'task', key: String(hit.seq) }, wf) }
    case 'confirm':
      if (!wf || !hit.seq) return { type: 'none' }
      return { type: 'href', href: linkRefHref({ kind: 'confirm', key: `Q${hit.seq}` }, wf) }
    case 'session':
      if (!wf || !hit.ref) return { type: 'none' }
      return { type: 'href', href: linkRefHref({ kind: 'session', key: hit.ref }, wf) }
    case 'message':
      if (!wf) return { type: 'none' }
      return { type: 'href', href: `/?wf=${encodeURIComponent(wf)}` }
    case 'chat':
      if (!hit.conversation_id) return { type: 'none' }
      return { type: 'href', href: `/group/${encodeURIComponent(hit.conversation_id)}` }
  }
}

// ---------------------------------------------------------------------------
// 命中的标题与说明行
// ---------------------------------------------------------------------------

const TASK_STATE_LABEL: Readonly<Record<string, string>> = {
  todo: '待办',
  doing: '进行中',
  review: '验证中',
  done: '已完成',
  deferred: '暂缓',
  blocked: '受阻',
}

/** 用户追加的状态：只有智能体读到过的追加才进索引，所以只会是这三种。 */
const MESSAGE_STATE_LABEL: Readonly<Record<string, string>> = {
  acked: '已确认',
  delivered: '已读取，未确认',
  expired: '已过期',
}

/** 一条命中的标题：任务带 #N、确认项带 Q<N>、用户追加带「追加 #N」，群消息写所在群的名字；服务端没给标题时有兜底。 */
export function hitHeadline(hit: SearchHit): string {
  const title = (hit.title ?? '').trim()
  switch (hit.kind) {
    case 'doc':
      return title || hit.path || '（无标题文档）'
    case 'task':
      return `${hit.seq ? `#${hit.seq} ` : ''}${title || '（无标题任务）'}`
    case 'confirm':
      return `${hit.seq ? `Q${hit.seq} ` : ''}${title || '（无标题确认项）'}`
    case 'session':
      return title || '（会话）'
    case 'message':
      return `${hit.ref ? `追加 #${hit.ref} ` : ''}${title || '（追加）'}`
    case 'chat':
      return title || '（群）'
  }
}

/** 标题下面的一行小字（短、可省略）：文档路径、任务状态、会话编号、发送者等。 */
export function hitMeta(hit: SearchHit): string[] {
  const out: string[] = []
  switch (hit.kind) {
    case 'doc':
      if (hit.path && hit.path !== hit.title) out.push(hit.path)
      break
    case 'task':
      if (hit.status) out.push(TASK_STATE_LABEL[hit.status] ?? hit.status)
      break
    case 'confirm':
    case 'session':
      if (hit.workflow_id) out.push(hit.workflow_id)
      break
    case 'message':
      if (hit.status) out.push(MESSAGE_STATE_LABEL[hit.status] ?? hit.status)
      if (hit.workflow_id) out.push(hit.workflow_id)
      break
    case 'chat':
      if (hit.actor) out.push(hit.actor)
      break
  }
  if (hit.archived) out.push('已归档')
  return out
}

// ---------------------------------------------------------------------------
// 片段高亮
// ---------------------------------------------------------------------------

export interface HighlightPart {
  text: string
  hit: boolean
}

/**
 * 按检索词把一段文字切成「普通 / 命中」交替的片段（不区分大小写；重叠与相邻的命中并成一段）。
 * 服务端给的是归一化后的词（小写、全角转半角）；折叠后长度变了的极少数字符（如连字）没法按位置对齐，宁可不高亮。
 */
export function splitHighlight(text: string, terms: readonly string[] | undefined): HighlightPart[] {
  if (!text) return []
  const needles = [...new Set((terms ?? []).map(t => t.toLowerCase()).filter(Boolean))]
  if (needles.length === 0) return [{ text, hit: false }]
  const hay = text.toLowerCase()
  if (hay.length !== text.length) return [{ text, hit: false }]

  const ranges: Array<[number, number]> = []
  for (const needle of needles) {
    for (let from = 0; from <= hay.length - needle.length; ) {
      const at = hay.indexOf(needle, from)
      if (at < 0) break
      ranges.push([at, at + needle.length])
      from = at + needle.length
    }
  }
  if (ranges.length === 0) return [{ text, hit: false }]

  ranges.sort((a, b) => a[0] - b[0] || b[1] - a[1])
  const merged: Array<[number, number]> = []
  for (const r of ranges) {
    const last = merged[merged.length - 1]
    if (last && r[0] <= last[1]) last[1] = Math.max(last[1], r[1])
    else merged.push([r[0], r[1]])
  }

  const parts: HighlightPart[] = []
  let cursor = 0
  for (const [a, b] of merged) {
    if (a > cursor) parts.push({ text: text.slice(cursor, a), hit: false })
    parts.push({ text: text.slice(a, b), hit: true })
    cursor = b
  }
  if (cursor < text.length) parts.push({ text: text.slice(cursor), hit: false })
  return parts
}

// ---------------------------------------------------------------------------
// 时间
// ---------------------------------------------------------------------------

/** 命中的更新时间：一周内写「N 分钟前 / N 小时前 / N 天前」，更早写日期。解析不了返回空串。 */
export function searchTime(iso: string | undefined, now: number = Date.now()): string {
  if (!iso) return ''
  const t = Date.parse(iso)
  if (Number.isNaN(t)) return ''
  const sec = Math.max(0, Math.round((now - t) / 1000))
  if (sec < 60) return '刚刚'
  if (sec < 3600) return `${Math.floor(sec / 60)} 分钟前`
  if (sec < 86400) return `${Math.floor(sec / 3600)} 小时前`
  if (sec < 7 * 86400) return `${Math.floor(sec / 86400)} 天前`
  const d = new Date(t)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

// ---------------------------------------------------------------------------
// 错误
// ---------------------------------------------------------------------------

/** 请求被主动取消（连着敲字时取消上一次）：axios 的 CanceledError / 原生 AbortError。 */
export function isAbortError(e: unknown): boolean {
  const x = e as { code?: unknown; name?: unknown } | null | undefined
  return !!x && (x.code === 'ERR_CANCELED' || x.name === 'CanceledError' || x.name === 'AbortError')
}

/** 失败原因的一句话：优先用服务端给的说明，其次按网络错误归类，最后兜底。 */
export function searchErrorText(e: unknown): string {
  const x = e as { code?: unknown; message?: unknown; response?: { data?: { error?: unknown; message?: unknown } } } | null | undefined
  const server = x?.response?.data?.error ?? x?.response?.data?.message
  if (typeof server === 'string' && server.trim()) return server.trim()
  if (x?.code === 'ECONNABORTED') return '搜索超时：换更具体的词或缩小范围再试'
  if (typeof x?.message === 'string' && /network error/i.test(x.message)) return '网络连接失败，请检查网络后重试'
  return '搜索失败，请稍后再试'
}

// ---------------------------------------------------------------------------
// 索引状态
// ---------------------------------------------------------------------------

/** 「全文索引不可用」的原因说明（对话框里的空状态文案）。 */
export function unavailableText(reason: string, detail = ''): { title: string; hint: string; canEnable: boolean } {
  switch (reason) {
    case 'disabled':
      return { title: '全文索引已关闭', hint: '打开后会在后台建立索引（不影响正常使用），建好之前结果可能不完整。', canEnable: true }
    case 'env_off':
      return { title: '全文索引被环境变量关闭', hint: '服务启动时设置了 RELAYMESH_SEARCH_INDEX=off，网页上无法打开；去掉这个环境变量并重启后才能使用。', canEnable: false }
    case 'unsupported':
      return { title: '这个服务不支持全文索引', hint: detail || '服务端的 SQLite 缺少全文检索（FTS5）能力；各页面里原有的搜索仍可使用。', canEnable: false }
    default:
      return { title: '全文索引暂时不可用', hint: detail || '服务端报告了故障，稍后再试；各页面里原有的搜索仍可使用。', canEnable: false }
  }
}

/** 已接入「页面搜索走全文索引」的页面：服务端清单里的代码 → 界面上的名字（#266 / 1c）。 */
export const PAGE_SEARCH_LABEL: Readonly<Record<string, string>> = {
  work_items: '任务页',
  docs: '文档',
  conversation: '会话与群聊的搜索面板',
}

/** 设置页上「页面搜索走全文索引」下面的那行说明：哪些页面已经受这个开关管。 */
export function pageSearchWiredText(pages: readonly string[] | undefined): string {
  const names = (pages ?? []).map(p => PAGE_SEARCH_LABEL[p] ?? p)
  return names.length > 0 ? `已接入的页面：${names.join('、')}` : '已接入的页面：暂无（会分阶段接入）'
}

/** 状态响应补齐页面开关的两个字段：服务端没带（旧版本）按「开、没有页面接入」处理；清单里不是字符串的项丢掉。 */
export function normalizeIndexStatus(raw: unknown): SearchIndexStatus {
  const st = (raw ?? {}) as SearchIndexStatus
  return {
    ...st,
    page_index: st.page_index !== false,
    page_index_pages: Array.isArray(st.page_index_pages) ? st.page_index_pages.filter((p): p is string => typeof p === 'string') : [],
  }
}

/** 回填进度的一句话：「文档 3/10 · 任务 …」；全部完成返回空串。 */
export function buildProgressText(kinds: ReadonlyArray<{ kind: SearchKind; indexed: number; source: number; ready_at: number }> | undefined): string {
  const pending = (kinds ?? []).filter(k => k.ready_at === 0)
  if (pending.length === 0) return ''
  return pending.map(k => `${SEARCH_KIND_LABEL[k.kind] ?? k.kind} ${k.indexed}/${k.source}`).join(' · ')
}

// ---------------------------------------------------------------------------
// 全局快捷键
// ---------------------------------------------------------------------------

type ShortcutEvent = Pick<KeyboardEvent, 'key' | 'ctrlKey' | 'metaKey' | 'altKey' | 'shiftKey'> & { isComposing?: boolean; keyCode?: number }

/** 打开 / 关闭全局搜索的快捷键：Ctrl+K（macOS 是 ⌘K），不带 Alt / Shift；输入法组词过程中的按键不算。 */
export function isSearchShortcut(ev: ShortcutEvent): boolean {
  if (ev.isComposing || ev.keyCode === 229) return false
  if (!(ev.ctrlKey || ev.metaKey) || ev.altKey || ev.shiftKey) return false
  return typeof ev.key === 'string' && ev.key.toLowerCase() === 'k'
}

/** 这些地方自己要用 Ctrl+K（终端里是「删到行尾」）：全局快捷键让路；别处想让路时给元素加 data-global-shortcuts="off"。 */
export const SHORTCUT_OPT_OUT_SELECTOR = '.xterm, [data-global-shortcuts="off"]'

/** 事件目标落在需要让路的区域里。 */
export function shortcutOptedOut(target: { closest?: (selector: string) => unknown } | null | undefined): boolean {
  return !!target && typeof target.closest === 'function' && !!target.closest(SHORTCUT_OPT_OUT_SELECTOR)
}
