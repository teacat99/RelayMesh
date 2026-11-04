// 可选语义检索「运行」部分的纯逻辑（#266 第 2 步 · 2b；便于单元测试，不依赖 Vue 与网络）：
// 状态的文字与色调、体积 / 覆盖率的格式、勾选范围的草稿与「勾上之后会多发多少」的估算、确认弹窗的文字。
//
// 原则：任何会让内容离开本机的改动（新增项目、新增内容类型）都要在确认弹窗里写清「发什么、发到哪、预计花多少 token」；
// 撤回同意（取消勾选、清除）要写清「会立即删除向量」。估算一律是上限，写成「最多」。

import type { SearchKind } from '../api/search'
import type {
  SemanticIncomplete,
  SemanticIncompleteItem,
  SemanticIncompleteReason,
  SemanticProjectStatus,
  SemanticRunState,
  SemanticStatus
} from '../api/searchSemantic'
import { costSuffix, costText, type PriceSetting } from './searchSemanticCost'

export const KIND_ORDER: readonly SearchKind[] = ['doc', 'task', 'confirm', 'session', 'message', 'chat']

export const KIND_LABEL: Readonly<Record<SearchKind, string>> = {
  doc: '文档',
  task: '任务',
  confirm: '确认项',
  session: '会话',
  message: '用户追加',
  chat: '群消息'
}

/** 每类内容具体会发出哪些文字（设置页逐类说明；「会话」指会话里每一轮的摘要与回复，不含终端输出与进度流）。 */
export const KIND_HINT: Readonly<Record<SearchKind, string>> = {
  doc: '项目文档的标题、路径、标签与正文',
  task: '任务的标题与描述',
  confirm: '确认项的标题与正文',
  session: '会话每一轮的标题与摘要',
  message: '你在智能体工作期间追加的话（智能体读取之后才发出，撤回的会删除向量）',
  chat: '群聊消息正文（按每 200 条一段）'
}

/** 把字符数估成 token 数的系数；与服务端 internal/semantic 的 tokensPerChar 一致（偏保守的上限，英文实际更少）。 */
export const TOKENS_PER_CHAR = 0.8

export function tokensFromChars(chars: number): number {
  return Math.floor(Math.max(0, chars) * TOKENS_PER_CHAR)
}

// ---------------------------------------------------------------------------
// 格式
// ---------------------------------------------------------------------------

export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return '0 B'
  if (n < 1024) return `${Math.round(n)} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let v = n / 1024
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)} ${units[i]}`
}

/** token 数的短写：1,234 → 约 1.2 千；123456 → 约 12.3 万。给人看的预估，不是精确值。 */
export function formatTokens(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return '0'
  if (n < 10_000) return Math.round(n).toLocaleString('zh-CN')
  if (n < 100_000_000) return `${(n / 10_000).toFixed(n < 100_000 ? 1 : 0)} 万`
  return `${(n / 100_000_000).toFixed(1)} 亿`
}

/** 覆盖率（0–100 的整数）；没有任何条目时返回 null（不显示「100%」这种空话）。 */
export function coveragePercent(covered: number, total: number): number | null {
  if (!Number.isFinite(total) || total <= 0) return null
  const p = Math.floor((Math.max(0, covered) / total) * 100)
  return Math.min(100, p)
}

// ---------------------------------------------------------------------------
// 状态
// ---------------------------------------------------------------------------

export type StateTone = 'none' | 'ok' | 'busy' | 'warn' | 'bad'

export interface StateDescription {
  tone: StateTone
  /** 徽标上的短词。 */
  label: string
  /** 一两句说明。 */
  detail: string
}

type StateSource = Pick<SemanticStatus, 'state' | 'reason'> & Partial<Pick<SemanticStatus, 'covered' | 'eligible' | 'progress_done' | 'progress_total' | 'stale_entries'>>

export function describeState(st: StateSource): StateDescription {
  const reason = (st.reason ?? '').trim()
  switch (st.state) {
    case 'off':
      return { tone: 'none', label: '已关闭', detail: '默认关闭：不会发出任何内容。打开总开关并勾选项目之后才开始嵌入。' }
    case 'no_project':
      return { tone: 'none', label: '未勾选项目', detail: '总开关已打开，但还没有勾选任何项目——此刻不会发出任何内容。' }
    case 'no_kinds':
      return { tone: 'none', label: '未选内容类型', detail: '没有允许外发的内容类型——此刻不会发出任何内容。' }
    case 'paused':
      return { tone: 'warn', label: '已暂停', detail: '后台嵌入与语义查询都已停止；已有的向量保留。点「继续」恢复。' }
    case 'attention':
      return { tone: 'bad', label: '需要处理', detail: reason ? `已自动暂停：${reason}。处理好之后点「继续」。` : '已自动暂停，处理好之后点「继续」。' }
    case 'no_key':
      return { tone: 'bad', label: '没有可用密钥', detail: reason || '没有可用的 API Key，后台已停止。' }
    case 'needs_dims':
      return { tone: 'bad', label: '需要填维度', detail: reason || '向量维度为 0 时无法确定向量库签名，请填一个具体维度。' }
    case 'needs_rebuild':
      return { tone: 'warn', label: '需要重建', detail: reason || '嵌入模型或维度变了，旧向量已停用；确认重建后会重新嵌入（会花 token）。' }
    case 'running': {
      const total = st.progress_total ?? 0
      const done = st.progress_done ?? 0
      return { tone: 'busy', label: '嵌入中', detail: total > 0 ? `正在嵌入：本轮 ${done}/${total} 条。` : '正在嵌入。' }
    }
    case 'retry':
      return { tone: 'warn', label: '等待重试', detail: reason ? `嵌入服务暂时不可用：${reason}。会自动重试。` : '嵌入服务暂时不可用，会自动重试。' }
    case 'budget':
      return { tone: 'warn', label: '额度用完', detail: reason || '今日 token 额度已用完，明天（或调高额度后）继续。' }
    case 'full':
      return { tone: 'warn', label: '已达上限', detail: reason || '向量块数已达上限；请减少勾选的项目或内容类型。' }
    case 'idle':
    default:
      return { tone: 'ok', label: '已追平', detail: '范围内的内容都已嵌入；新增或修改的内容会在几分钟内自动跟上。' }
  }
}

/** 这个状态下后台还在工作（界面需要更频繁地刷新）。 */
export function isBusyState(state: SemanticRunState): boolean {
  return state === 'running' || state === 'retry'
}

export const STATE_TONE_CLASS: Readonly<Record<StateTone, string>> = {
  none: 'border-border/70 text-muted-foreground',
  ok: 'border-primary/40 bg-primary/10 text-primary',
  busy: 'border-sky-500/40 bg-sky-500/10 text-sky-600 dark:text-sky-400',
  warn: 'border-amber-500/40 bg-amber-500/10 text-amber-600 dark:text-amber-400',
  bad: 'border-destructive/40 bg-destructive/10 text-destructive'
}

/**
 * 能不能打开总开关：密钥可用、维度已填。返回不能的原因（空串 = 可以）。服务端会再查一遍，这里只是让按钮提前说明白。
 */
export function enableBlocker(opts: { keyState: string; hasKey: boolean; dimensions: number }): string {
  if (!opts.hasKey) return '先在上面保存 API Key'
  if (opts.keyState !== 'ok') return '已保存的 API Key 现在用不了，请先在上面处理'
  if (opts.dimensions <= 0) return '先在上面把「向量维度」填成具体的数字（不能是 0）'
  return ''
}

// ---------------------------------------------------------------------------
// 范围草稿与估算
// ---------------------------------------------------------------------------

export interface ScopeDraft {
  kinds: SearchKind[]
  projectIds: number[]
}

/** 按固定顺序去重，只留合法类型。 */
export function normalizeKinds(kinds: readonly string[]): SearchKind[] {
  const set = new Set(kinds)
  return KIND_ORDER.filter(k => set.has(k))
}

export function toggleKind(kinds: readonly SearchKind[], kind: SearchKind): SearchKind[] {
  return normalizeKinds(kinds.includes(kind) ? kinds.filter(k => k !== kind) : [...kinds, kind])
}

export function toggleProject(ids: readonly number[], id: number): number[] {
  return ids.includes(id) ? ids.filter(x => x !== id) : [...ids, id].sort((a, b) => a - b)
}

function sameSet<T>(a: readonly T[], b: readonly T[]): boolean {
  if (a.length !== b.length) return false
  const s = new Set(a)
  return b.every(x => s.has(x))
}

export function scopeDirty(saved: ScopeDraft, draft: ScopeDraft): boolean {
  return !sameSet(saved.kinds, draft.kinds) || !sameSet(saved.projectIds, draft.projectIds)
}

export interface ScopeChange {
  changed: boolean
  addedProjects: SemanticProjectStatus[]
  removedProjects: SemanticProjectStatus[]
  addedKinds: SearchKind[]
  removedKinds: SearchKind[]
  /** 这次改动之后「新增外发」的条目数与字符数：草稿范围里有、已保存范围里没有的（项目 × 类型）组合；已经嵌入过的不重复算。 */
  newEntries: number
  newChars: number
  /** 预计最多多花多少 token（上限估算）。 */
  newTokens: number
  /** 这次改动会立即删除一部分向量（取消了项目或类型）。 */
  deletesVectors: boolean
}

/**
 * 比较「已保存的范围」与「草稿」，算出这次改动会新增外发多少、会删除什么。
 * 新增外发 = 草稿范围里有、已保存范围里没有的（项目 × 类型）组合的体量之和。
 */
export function planScopeChange(projects: readonly SemanticProjectStatus[], saved: ScopeDraft, draft: ScopeDraft): ScopeChange {
  const byId = new Map(projects.map(p => [p.id, p]))
  const addedIds = draft.projectIds.filter(id => !saved.projectIds.includes(id))
  const removedIds = saved.projectIds.filter(id => !draft.projectIds.includes(id))
  const addedKinds = draft.kinds.filter(k => !saved.kinds.includes(k))
  const removedKinds = saved.kinds.filter(k => !draft.kinds.includes(k))

  let newEntries = 0
  let newChars = 0
  for (const id of draft.projectIds) {
    const p = byId.get(id)
    if (!p) continue
    for (const kind of draft.kinds) {
      if (saved.projectIds.includes(id) && saved.kinds.includes(kind)) continue
      const ks = p.kinds?.[kind]
      if (!ks) continue
      newEntries += ks.count
      newChars += ks.chars
    }
  }
  const pick = (ids: number[]) => ids.map(id => byId.get(id)).filter((p): p is SemanticProjectStatus => !!p)
  return {
    changed: scopeDirty(saved, draft),
    addedProjects: pick(addedIds),
    removedProjects: pick(removedIds),
    addedKinds,
    removedKinds,
    newEntries,
    newChars,
    newTokens: tokensFromChars(newChars),
    // 只要有勾选的项目被取消、或某个类型被取消（而且还有项目勾着），就会有向量被删
    deletesVectors: removedIds.length > 0 || (removedKinds.length > 0 && saved.projectIds.length > 0)
  }
}

/** 这个范围改动会让内容离开本机（新增了项目，或在已勾选的项目上新增了类型）。 */
export function sendsNewContent(c: ScopeChange): boolean {
  return c.newEntries > 0 || c.addedProjects.length > 0
}

/** 需要几天才能嵌完：今天剩余额度先用，之后每天一整份；不限额时当天。 */
export function daysToFinish(tokens: number, cap: number, remainingToday: number | null): number {
  if (tokens <= 0) return 0
  if (cap <= 0) return 1
  const remaining = Math.max(0, remainingToday ?? cap)
  if (tokens <= remaining) return 1
  return 1 + Math.ceil((tokens - remaining) / cap)
}

export interface ConfirmLine {
  tone: 'info' | 'warn'
  text: string
}

export interface ConfirmContext {
  /** 嵌入服务的主机（主机:端口）；空串时写「你配置的嵌入服务」。 */
  host: string
  /** 每日 token 上限；0 = 不限。 */
  cap: number
  /** 今天还剩多少 token；null = 不限。 */
  remainingToday: number | null
  /** 用户设置的单价（#273）；有就在 token 估算后面补一句估算费用，没有（或没传）就和原来一样。只是展示，不影响额度。 */
  price?: PriceSetting | null
}

/** 嵌入服务的主机：密钥已绑定就用绑定的主机，否则取服务地址里的主机；都取不到返回空串。 */
export function hostLabel(boundHost: string | undefined, baseUrl: string): string {
  const bound = (boundHost ?? '').trim()
  if (bound) return bound
  try {
    return new URL((baseUrl ?? '').trim()).host
  } catch {
    return ''
  }
}

/** 「发什么、发到哪」：每个会让内容离开本机的确认都要有这一行。 */
function sendLine(host: string): ConfirmLine {
  return {
    tone: 'warn',
    text: `这些内容会被切成片段、隐去疑似密钥与令牌之后发送到 ${host || '你配置的嵌入服务'}。终端输出与进度流永远不会发送。`
  }
}

/** 「预计花多少」：条数、token 上限、预计几天嵌完。 */
function costLine(entries: number, tokens: number, ctx: ConfirmContext, already = ''): ConfirmLine {
  const days = daysToFinish(tokens, ctx.cap, ctx.remainingToday)
  return {
    tone: 'info',
    text:
      `预计新增 ${entries.toLocaleString('zh-CN')} 条内容，最多约 ${formatTokens(tokens)} token（上限估算，实际以服务回报的用量为准${already}）` +
      costSuffix(tokens, ctx.price ?? null) +
      (ctx.cap > 0 ? `；每日上限 ${formatTokens(ctx.cap)} token，预计 ${days} 天内嵌完（额度用完当天会停，次日自动继续）。` : '；每日不限额。')
  }
}

/** 确认弹窗里的说明行：发什么、发到哪、预计花多少、什么会被删除。 */
export function scopeConfirmLines(change: ScopeChange, ctx: ConfirmContext): ConfirmLine[] {
  const lines: ConfirmLine[] = []
  if (sendsNewContent(change)) {
    const names = change.addedProjects.map(p => `「${p.name}」`).join('、')
    if (change.addedProjects.length > 0) lines.push({ tone: 'info', text: `新勾选的项目：${names}。它们已有的内容与以后新增的内容都会被嵌入。` })
    if (change.addedKinds.length > 0) lines.push({ tone: 'info', text: `新允许的内容类型：${change.addedKinds.map(k => KIND_LABEL[k]).join('、')}。` })
    lines.push(sendLine(ctx.host))
    lines.push(costLine(change.newEntries, change.newTokens, ctx))
  }
  if (change.deletesVectors) {
    const parts: string[] = []
    if (change.removedProjects.length > 0) parts.push(`项目 ${change.removedProjects.map(p => `「${p.name}」`).join('、')}`)
    if (change.removedKinds.length > 0) parts.push(`类型 ${change.removedKinds.map(k => KIND_LABEL[k]).join('、')}`)
    lines.push({ tone: 'warn', text: `取消 ${parts.join('、')} 的勾选会立即删除对应的向量；以后再勾选会重新嵌入（重新花 token）。` })
  }
  if (lines.length === 0) lines.push({ tone: 'info', text: '这次修改不会发出新的内容，也不会删除向量。' })
  return lines
}

/**
 * 打开总开关前的确认（已经勾着项目时才需要：它们的内容会立刻开始被嵌入）。
 * pending 是还没嵌入的部分（条数、token 上限）；向量库里已经有的不会重复发送。
 */
export function enableConfirmLines(
  ticked: readonly SemanticProjectStatus[],
  kinds: readonly SearchKind[],
  pending: { entries: number; tokens: number },
  ctx: ConfirmContext
): ConfirmLine[] {
  const names = ticked.map(p => `「${p.name}」`).join('、')
  const lines: ConfirmLine[] = [
    { tone: 'info', text: `打开后会开始嵌入已勾选的 ${ticked.length} 个项目（${names}）里的${kinds.map(k => KIND_LABEL[k]).join('、')}。` },
    sendLine(ctx.host)
  ]
  if (pending.entries > 0) lines.push(costLine(pending.entries, pending.tokens, ctx, '；向量库里已经有的不会重复发送'))
  else lines.push({ tone: 'info', text: '范围内的内容都已嵌入，打开后只会处理以后新增与修改的内容。' })
  return lines
}

/** 清除全部向量的说明（重新嵌入需要花多少）。 */
export function clearConfirmLines(
  st: Pick<SemanticStatus, 'entries' | 'chunks' | 'eligible' | 'pending_tokens'>,
  totalEstTokens: number,
  price: PriceSetting | null = null
): ConfirmLine[] {
  return [
    { tone: 'warn', text: `会立即删除全部 ${st.entries.toLocaleString('zh-CN')} 个条目、${st.chunks.toLocaleString('zh-CN')} 个向量块，并暂停语义检索；勾选与设置保留。` },
    { tone: 'info', text: `想恢复时点「继续」会重新嵌入范围内的全部内容，最多约 ${formatTokens(totalEstTokens)} token${costSuffix(totalEstTokens, price)}。` }
  ]
}

/** 重建的说明：旧向量作废，按新模型 / 维度重新嵌入。 */
export function rebuildConfirmLines(st: Pick<SemanticStatus, 'stale_entries' | 'sig'>, totalEstTokens: number, price: PriceSetting | null = null): ConfirmLine[] {
  return [
    { tone: 'warn', text: `模型或维度变了，旧向量（${st.stale_entries.toLocaleString('zh-CN')} 个条目）无法与新向量比较，已停用。确认后会删除它们并按新设置（${st.sig}）重新嵌入。` },
    { tone: 'info', text: `预计最多约 ${formatTokens(totalEstTokens)} token（上限估算）${costSuffix(totalEstTokens, price)}；每日额度用完当天会停，次日自动继续。` }
  ]
}

/** 范围内全部内容的 token 估算（已勾选项目、允许类型）。 */
export function totalEstTokens(projects: readonly SemanticProjectStatus[]): number {
  return projects.filter(p => p.enabled).reduce((sum, p) => sum + p.est_tokens, 0)
}

/** 项目行上的一句话：未勾选时给「勾上之后会有多大」，已勾选时给覆盖情况。 */
export function projectLine(p: SemanticProjectStatus, kinds: readonly SearchKind[], enabled: boolean, price: PriceSetting | null = null): string {
  let count = 0
  let chars = 0
  for (const k of kinds) {
    const ks = p.kinds?.[k]
    if (!ks) continue
    count += ks.count
    chars += ks.chars
  }
  if (count === 0) return '范围内还没有内容'
  const tokens = tokensFromChars(chars)
  const cost = costText(tokens, price)
  const est = `约 ${count.toLocaleString('zh-CN')} 条 · 最多 ${formatTokens(tokens)} token${cost ? ` · ${cost}` : ''}`
  if (!enabled || !p.enabled) return est
  const pct = coveragePercent(p.covered, p.eligible)
  return pct === null ? est : `已追平 ${p.covered.toLocaleString('zh-CN')}/${p.eligible.toLocaleString('zh-CN')}（${pct}%） · ${est}`
}

// ---------------------------------------------------------------------------
// 未完整嵌入的条目（「进度与存储」里的「查看明细」，#276）
// ---------------------------------------------------------------------------

/** 原因的顺序（与服务端明细的排序一致）：先说「有一部分嵌进去了」的，再说「完全没嵌」的。 */
export const INCOMPLETE_REASON_ORDER: readonly SemanticIncompleteReason[] = ['truncated', 'tail_rejected', 'rejected', 'too_short']

/** 每种原因的短名（汇总行用）。 */
export const INCOMPLETE_REASON_LABEL: Readonly<Record<SemanticIncompleteReason, string>> = {
  truncated: '因过长只嵌入了前面一部分',
  tail_rejected: '补后半部分时被服务拒绝',
  rejected: '整条被服务拒绝',
  too_short: '内容太短'
}

function n0(n: number): string {
  return (Number.isFinite(n) ? n : 0).toLocaleString('zh-CN')
}

/** 一条没有被完整嵌入的条目为什么是这样：给出已嵌入多少、为什么、会不会自己好、对检索有什么影响。 */
export function incompleteReasonText(it: Pick<SemanticIncompleteItem, 'reason' | 'chunks' | 'chunk_cap' | 'redo'>, minRunes: number): string {
  switch (it.reason) {
    case 'truncated': {
      const cap = it.chunk_cap && it.chunk_cap > 0 ? `（单条上限 ${n0(it.chunk_cap)} 块）` : ''
      const base = `太长，只嵌入了前 ${n0(it.chunks)} 块${cap}，后面的内容语义检索找不到`
      return it.redo ? `${base}；上限已经提高，后半部分正在或即将补上` : base
    }
    case 'tail_rejected':
      return `只嵌入了前 ${n0(it.chunks)} 块：补后半部分时被嵌入服务拒绝（可能是内容安全拦截），前面的部分照常可用；内容改动后会重试`
    case 'rejected':
      return '整条被嵌入服务拒绝（可能是内容安全拦截），没有向量；内容改动后会重试'
    case 'too_short': {
      const line = minRunes > 0 ? `（去掉空白后少于 ${n0(minRunes)} 个字符）` : ''
      return `内容太短${line}，不嵌入；它仍然能被关键词检索找到`
    }
    default:
      return ''
  }
}

/** 明细上方的汇总：各原因的条数（0 的不写）。没有任何一条返回空串。 */
export function incompleteSummary(counts: Partial<Record<SemanticIncompleteReason, number>>): string {
  const parts: string[] = []
  for (const r of INCOMPLETE_REASON_ORDER) {
    const n = counts[r] ?? 0
    if (n > 0) parts.push(`${INCOMPLETE_REASON_LABEL[r]} ${n0(n)} 条`)
  }
  return parts.join(' · ')
}

/** 明细被截断时的说明；没截断返回空串。 */
export function incompleteMoreNote(list: Pick<SemanticIncomplete, 'total' | 'items' | 'more'>): string {
  if (!list.more && list.total <= list.items.length) return ''
  return `只列出前 ${n0(list.items.length)} 条，共 ${n0(list.total)} 条。`
}

/** 项目列：没有（不该发生）写「—」。 */
export function incompleteProjects(projects: readonly string[]): string {
  return projects.length > 0 ? projects.join('、') : '—'
}

/** 状态里「没完整嵌入」的条目数（截断 + 内容太短 + 被服务拒绝）；决定要不要显示「查看明细」。 */
export function incompleteCount(st: Pick<SemanticStatus, 'truncated' | 'skipped' | 'failed'>): number {
  return Math.max(0, st.truncated) + Math.max(0, st.skipped) + Math.max(0, st.failed)
}

/**
 * 把轮询得到的「轻量状态」并进已有的「详情状态」：保留项目列表；追平数字取两者里更新的那份
 * （轻量状态里的数字是后台上次对账时的快照，可能比详情里现算的更旧）。
 */
export function mergeStatus(prev: SemanticStatus | null, plain: SemanticStatus): SemanticStatus {
  if (!prev) return plain
  const merged: SemanticStatus = { ...plain, projects: prev.projects }
  const prevAt = prev.snapshot_at ? Date.parse(prev.snapshot_at) : NaN
  const plainAt = plain.snapshot_at ? Date.parse(plain.snapshot_at) : NaN
  const prevNewer = Number.isFinite(prevAt) && (!Number.isFinite(plainAt) || prevAt > plainAt)
  if (prevNewer) {
    merged.eligible = prev.eligible
    merged.covered = prev.covered
    merged.pending = prev.pending
    merged.pending_tokens = prev.pending_tokens
    merged.snapshot_at = prev.snapshot_at
  }
  return merged
}
