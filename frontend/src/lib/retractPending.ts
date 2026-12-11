// 撤回待确认队列（#382「撤回显示失败，但其实已经生效，内容既不显示也没放回输入框」的网页侧补强）。
//
// 背景：点「撤回」之后，网页先发请求、拿到响应才把内容放回输入框。请求在服务端已经成功、响应却没回来（页面正在重连、
// 15 秒超时、反代断开），网页只看到「撤回失败」：服务端那条追加已经撤回了（列表里没了），内容却从来没到输入框——文字就这样不见了。
//
// 做法：发请求之前先把「撤回哪一条、内容是什么」记在本机；拿到确定答复才移除——
//   - 成功 → 放回输入框 → 移除；
//   - 服务端明确拒绝（已被智能体确认、不存在……）→ 没撤回 → 移除；
//   - 没拿到答复（无响应、超时、5xx）→ 条目留着，之后自动对账（重连 / 恢复在线 / 页面重新可见 / 定时退避 / 重新打开页面）：
//     追加类靠服务端对已撤回的追加幂等重放（再发一次同样的撤回，拿回同一份内容）；
//     会话回复类服务端撤回之后就清空了回复，靠先查会话状态（回到待答复 = 撤回已生效）+ 本机副本放回。
//
// 存储复用本机草稿库（lib/localDraft.ts），每条是 `retract:<种类>-<编号>` 一份，不参与「按条数淘汰」。
// 本文件只管存取与「该不该现在对账」的规则：纯逻辑（存储与时钟可注入，便于单测）；流程在 lib/retractFlow.ts，接线在 views/FeedbackView.vue。
import { clearDraft, listDrafts, readDraft, writeDraft, type DraftStorage } from './localDraft'

export const RETRACT_SCOPE_PREFIX = 'retract:'
/** 条目的最长保留时间（从第一次点撤回算起）：超过一天没能对账出结果就作废，不无限期留着，也不在很久以后才突然补一次撤回。 */
export const RETRACT_TTL_MS = 24 * 60 * 60 * 1000
/** 条目属于别的页面实例时，要等它这么久没有动静（它还活着就会不断刷新 lastTriedAt）才接手。 */
export const RETRACT_STALE_MS = 45_000
/** 自己的条目：第 n 次没拿到答复之后，等 BASE × 2^(n-1) 再对账一次，最多等 MAX。 */
export const RETRACT_RETRY_BASE_MS = 3_000
export const RETRACT_RETRY_MAX_MS = 60_000
/** 重连 / 恢复在线 / 页面重新可见这类「现在值得再试」的触发：距上次尝试至少隔这么久，免得连接抖动时连环请求。 */
export const RETRACT_FORCE_MIN_GAP_MS = 2_000
/** 队列里最多留几条（理论上只有一堆撤回都没能确认才会发生），超出时丢最旧的。 */
export const RETRACT_MAX_ENTRIES = 30
/** 单条序列化后的字符数上限（只存文字与快捷标签，不存图片）。 */
export const RETRACT_MAX_CHARS = 400_000

export type RetractKind = 'queued' | 'session'

export interface RetractEntry {
  /** `<种类>-<编号>`：同一条撤回目标只有一份条目（重复点撤回沿用它）。 */
  id: string
  kind: RetractKind
  /** queued：追加的编号；session：会话编号（都是字符串）。 */
  targetId: string
  /** 放回哪个工作流的输入区。 */
  workflowId: string
  /** 当前负责对账的页面实例；别的页面实例只在它很久没动静时才接手。 */
  owner: string
  /** 第一次点撤回的时间（毫秒时间戳），保留期从这里算。 */
  at: number
  /** 最近一次尝试（含对账）的时间。 */
  lastTriedAt: number
  /** 已经有几次没拿到确定答复。 */
  attempts: number
  /** 撤回前本机看到的内容（撤回成功时以服务端给的为准）。 */
  text: string
  presets: string[]
  /** 撤回的内容里有几张图片：图片不进本机存储，页面中途死亡后只有服务端能重放的（追加类）才找得回来。 */
  imageCount: number
  /** 服务端已经确认撤回生效，只差放回输入框（当时输入区不在这个工作流上）。 */
  revoked?: boolean
}

export interface RetractInput {
  kind: RetractKind
  targetId: string | number
  workflowId: string
  text: string
  presets: string[]
  imageCount: number
}

export function retractId(kind: RetractKind, targetId: string | number): string {
  return `${kind}-${targetId}`
}

export function retractScope(id: string): string {
  return RETRACT_SCOPE_PREFIX + id
}

function isRetractEntry(d: unknown): d is RetractEntry {
  if (!d || typeof d !== 'object') return false
  const e = d as Record<string, unknown>
  return (
    typeof e.id === 'string' &&
    (e.kind === 'queued' || e.kind === 'session') &&
    typeof e.targetId === 'string' &&
    typeof e.workflowId === 'string' &&
    typeof e.owner === 'string' &&
    typeof e.at === 'number' &&
    typeof e.lastTriedAt === 'number' &&
    typeof e.attempts === 'number' &&
    typeof e.text === 'string' &&
    Array.isArray(e.presets) &&
    e.presets.every(p => typeof p === 'string') &&
    typeof e.imageCount === 'number' &&
    (e.revoked === undefined || typeof e.revoked === 'boolean')
  )
}

/** 读一条；不存在、损坏、形状不对、超过保留期都返回 null（后三种顺手删掉）。保留期从第一次点撤回（at）算，不因为反复对账而续期。 */
function readEntry(store: DraftStorage, id: string, now: number): RetractEntry | null {
  const entry = readDraft<RetractEntry>(store, retractScope(id), now, { ttlMs: RETRACT_TTL_MS, validate: isRetractEntry })
  if (!entry) return null
  if (now - entry.at > RETRACT_TTL_MS) {
    clearDraft(store, retractScope(id))
    return null
  }
  return entry
}

/** 写一条；存储不可用 / 写满 / 超长时返回 false（页面存活时的对账仍然可用，只是页面中途死亡时没有恢复的保险）。 */
function saveEntry(store: DraftStorage | null, entry: RetractEntry, now: number): boolean {
  if (!store) return false
  return writeDraft(store, retractScope(entry.id), entry, now, RETRACT_MAX_CHARS) === 'saved'
}

/**
 * 发请求之前先落盘。同一目标已经有条目（上一次没拿到答复、用户又点了一次）就沿用它的起点与次数，
 * 并把负责人换成当前页面；已经确认撤回生效的条目保留它记下的内容（列表里那条早就没了，不能用此刻的空内容覆盖）。
 */
export function retractBegin(store: DraftStorage | null, owner: string, input: RetractInput, now: number): { entry: RetractEntry; persisted: boolean } {
  const id = retractId(input.kind, input.targetId)
  const prev = store ? readEntry(store, id, now) : null
  const keepPrev = prev?.revoked === true
  const entry: RetractEntry = {
    id,
    kind: input.kind,
    targetId: String(input.targetId),
    workflowId: input.workflowId,
    owner,
    at: prev?.at ?? now,
    lastTriedAt: now,
    attempts: prev?.attempts ?? 0,
    text: keepPrev ? prev.text : input.text,
    presets: keepPrev ? [...prev.presets] : [...input.presets],
    imageCount: keepPrev ? prev.imageCount : input.imageCount,
    ...(keepPrev ? { revoked: true } : {}),
  }
  const persisted = saveEntry(store, entry, now)
  if (persisted) retractTrim(store)
  return { entry, persisted }
}

/** 改一条的某些字段后写回（条目已被别处移除时照样写回：调用方手里的就是最新状态）。 */
export function retractUpdate(
  store: DraftStorage | null,
  entry: RetractEntry,
  patch: Partial<Pick<RetractEntry, 'owner' | 'lastTriedAt' | 'attempts' | 'text' | 'presets' | 'imageCount' | 'revoked'>>,
  now: number,
): RetractEntry {
  const next: RetractEntry = { ...entry, ...patch }
  saveEntry(store, next, now)
  return next
}

/** 拿到确定答复（放回输入框 / 被明确拒绝）：从队列移除。 */
export function retractDone(store: DraftStorage | null, id: string): void {
  if (store) clearDraft(store, retractScope(id))
}

/** 条数超限时丢最旧的（新写入的那条最新，不会被丢）；返回丢掉几条。 */
export function retractTrim(store: DraftStorage | null): number {
  if (!store) return 0
  const infos = listDrafts(store)
    .filter(i => i.scope.startsWith(RETRACT_SCOPE_PREFIX))
    .sort((a, b) => b.t - a.t)
  let removed = 0
  infos.forEach((info, i) => {
    if (i >= RETRACT_MAX_ENTRIES) {
      clearDraft(store, info.scope)
      removed++
    }
  })
  return removed
}

/** 队列里全部有效条目（按第一次点撤回的时间从早到晚）；损坏 / 过期 / 形状不对的会顺手清掉。 */
export function retractList(store: DraftStorage | null, now: number): RetractEntry[] {
  if (!store) return []
  const out: RetractEntry[] = []
  for (const info of listDrafts(store)) {
    if (!info.scope.startsWith(RETRACT_SCOPE_PREFIX)) continue
    const entry = readEntry(store, info.scope.slice(RETRACT_SCOPE_PREFIX.length), now)
    if (entry) out.push(entry)
  }
  return out.sort((a, b) => a.at - b.at)
}

/** 自己的条目第 attempts 次没拿到答复之后要等多久再对账。 */
export function retractRetryDelay(attempts: number): number {
  const n = Math.max(0, Math.floor(attempts) - 1)
  return Math.min(RETRACT_RETRY_MAX_MS, RETRACT_RETRY_BASE_MS * 2 ** Math.min(n, 16))
}

export interface DueOptions {
  /** 当前页面实例。 */
  owner: string
  now: number
  /** 只看这个工作流的条目（条目要放回的是它的输入区；别的工作流的留着，等用户打开它）。 */
  workflowId?: string
  /** 此刻本页面正在处理的条目（不重复处理）。 */
  busy?: ReadonlySet<string>
  /** 「现在值得再试」的触发（重连 / 恢复在线 / 页面可见）：自己的条目不等退避，只要距上次尝试够 FORCE_MIN_GAP。 */
  force?: boolean
  staleMs?: number
}

/** 距这条该对账还有多久（毫秒；<= 0 = 现在就该）。 */
function dueIn(e: RetractEntry, o: DueOptions): number {
  const since = o.now - e.lastTriedAt
  if (e.owner !== o.owner) return (o.staleMs ?? RETRACT_STALE_MS) - since
  return (o.force ? RETRACT_FORCE_MIN_GAP_MS : retractRetryDelay(e.attempts)) - since
}

function relevant(e: RetractEntry, o: DueOptions): boolean {
  if (o.workflowId !== undefined && e.workflowId !== o.workflowId) return false
  return !o.busy?.has(e.id)
}

/** 现在该对账的条目。 */
export function retractDue(entries: readonly RetractEntry[], o: DueOptions): RetractEntry[] {
  return entries.filter(e => relevant(e, o) && dueIn(e, o) <= 0)
}

/** 距离下一条条目到点还有多久（毫秒）；没有等着到点的条目返回 null。按正常退避算（force 只影响「现在该不该」，不影响定时）。 */
export function retractNextCheckIn(entries: readonly RetractEntry[], o: DueOptions): number | null {
  let next: number | null = null
  const normal: DueOptions = { ...o, force: false }
  for (const e of entries) {
    if (!relevant(e, normal)) continue
    const wait = dueIn(e, normal)
    if (wait <= 0) continue
    if (next === null || wait < next) next = wait
  }
  return next
}
