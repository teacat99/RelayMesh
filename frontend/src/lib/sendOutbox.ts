// 发送队列（#345「崩溃导致草稿区丢失」的网页侧补强）。
//
// 背景：会话页的输入区（FeedbackInputDock）提交时是「先清空输入框与草稿、再发请求」——为了即时反馈，也为了让用户能马上写下一条。
// 但请求一旦失败（Hub 重启窗口、网络切换、5xx、超时），文字已经从输入框与草稿里消失，而错误只是一个没人处理的异常，
// 用户连提示都看不到；页面在请求途中被刷新 / 崩溃，同样丢。生产卡的时候请求在服务器里排十几秒，用户等不及刷新，
// 正好撞上这个窗口（2026-11-30 16:01 的 `POST …/append` 记成 499 就是这一种）。
//
// 做法：提交时先把用户的**原始输入**（不是拼上追加规则之后的发送文本，否则放回去会重复追加）写进本机队列，再清空、发请求：
//   - 服务器确认收到（POST 返回）→ 立刻从队列移除；
//   - 请求失败 → 调用方把内存里的内容放回输入框（图片对象还在内存里，不受大小限制）并提示；
//   - 页面中途死亡 / 被刷新 → 下次打开对应的工作流时放回输入框并提示：队列里「不属于当前页面」且已经超过 OUTBOX_STALE_MS 的条目
//     才算被中断（一个页面实例里还在途的请求不算；另一个标签页里还在途的也不该被抢走——所以要等够时间）。
//
// 存储复用本机草稿库（lib/localDraft.ts：同一套过期 / 配额 / 淘汰与损坏处理），每条是 `outbox:<id>` 一份。
// 纯逻辑（存储可注入，便于单测）；接线在 views/FeedbackView.vue。
import { UNEVICTABLE_SCOPE_PREFIX, clearDraft, listDrafts, readDraft, writeDraft, type DraftStorage } from './localDraft'

export const OUTBOX_SCOPE_PREFIX = UNEVICTABLE_SCOPE_PREFIX
/** 条目属于别的页面实例、且距提交超过这么久，才当作「被中断」放回输入框。 */
export const OUTBOX_STALE_MS = 45_000
/** 队列条目的保留时长：超过一周没人认领就作废（别让它永远留着）。 */
export const OUTBOX_TTL_MS = 7 * 24 * 60 * 60 * 1000
/** 单条队列项序列化后的字符数上限（含图片）；超出时先丢图片只保文字。 */
export const OUTBOX_MAX_CHARS = 1_400_000
/** 队列里最多留几条 / 总共多少字符：超出时丢最旧的（理论上只有一堆条目都没人认领才会发生），免得它们占满 localStorage 的额度、挤掉别的写入。 */
export const OUTBOX_MAX_ENTRIES = 30
export const OUTBOX_MAX_TOTAL_CHARS = 2_500_000
/** 图片正文（base64）总字符预算：超出的图片不进队列（只影响页面中途死亡后的恢复，页面存活时的失败恢复不受限）。 */
export const OUTBOX_IMAGE_BUDGET_CHARS = 1_000_000

/** 提交里的一张图片：整个对象原样存（只剔除仅用于传输的引用字段）；正文在 data 里。SessionImage 与它结构兼容。 */
export interface OutboxImage {
  data?: string
}

export interface OutboxEntry {
  id: string
  /** 提交它的页面实例；同一个页面实例里还在途的不算中断。 */
  owner: string
  /** 放回哪个工作流的输入区（输入区就是按它绑定草稿的）。 */
  workflowId: string
  /** 提交时间（毫秒时间戳）。 */
  at: number
  text: string
  presets: string[]
  images: OutboxImage[]
  /** 因超出预算 / 没有正文而没能存进队列的图片张数。 */
  droppedImages: number
  /** 请求已经失败、但当时没法放回输入框（输入区已切到别的工作流）：不用等 staleMs，下次打开它的工作流就放回去。 */
  failed?: boolean
}

export interface OutboxInput {
  workflowId: string
  text: string
  presets: string[]
  images: OutboxImage[]
}

export interface OutboxTicket {
  id: string
  /** 是否真的写进了本机存储（存储不可用 / 写满时为 false：页面存活时的失败恢复仍然可用）。 */
  persisted: boolean
  /** 没能存进队列的图片张数。 */
  droppedImages: number
}

/** 只用于传输的字段：放回输入区时不能带（输入区自己维护云端引用）。 */
const TRANSPORT_ONLY_FIELDS = ['draft_key', 'draft_workflow_id'] as const

export function outboxScope(id: string): string {
  return OUTBOX_SCOPE_PREFIX + id
}

/** 页面实例的标识：每次载入页面生成一个，用来区分「自己还在途的」与「上一个页面留下的」。 */
export function newOutboxOwner(): string {
  return `o${Date.now().toString(36)}${Math.random().toString(36).slice(2, 10)}`
}

function newId(now: number): string {
  return `${now.toString(36)}-${Math.random().toString(36).slice(2, 8)}`
}

/** 去掉只用于传输的字段（放回输入区的图片、存进队列的图片都要先过一遍）。 */
export function stripTransport(img: OutboxImage): OutboxImage {
  const out: Record<string, unknown> = { ...img }
  for (const f of TRANSPORT_ONLY_FIELDS) delete out[f]
  return out as OutboxImage
}

/** 在字符预算内挑出能存的图片：没有正文的（只有云端引用 / 链接）和超出预算的不存，并统计张数。 */
export function packImages(images: readonly OutboxImage[], budgetChars: number = OUTBOX_IMAGE_BUDGET_CHARS): { kept: OutboxImage[]; dropped: number } {
  const kept: OutboxImage[] = []
  let used = 0
  let dropped = 0
  for (const img of images) {
    const len = typeof img.data === 'string' ? img.data.length : 0
    if (len === 0 || used + len > budgetChars) {
      dropped++
      continue
    }
    used += len
    kept.push(stripTransport(img))
  }
  return { kept, dropped }
}

/**
 * 提交之前先落盘。存储不可用 / 写满时也返回票据（persisted=false）：调用方照常发请求，只是页面中途死亡时没有恢复的保险。
 * 整条超长时先丢图片只保文字再试一次。
 */
export function outboxBegin(store: DraftStorage | null, owner: string, input: OutboxInput, now: number): OutboxTicket {
  const id = newId(now)
  if (!store) return { id, persisted: false, droppedImages: input.images.length }
  const packed = packImages(input.images)
  const build = (images: OutboxImage[], droppedImages: number): OutboxEntry => ({
    id,
    owner,
    workflowId: input.workflowId,
    at: now,
    text: input.text,
    presets: [...input.presets],
    images,
    droppedImages,
  })
  let result = writeDraft(store, outboxScope(id), build(packed.kept, packed.dropped), now, OUTBOX_MAX_CHARS)
  let dropped = packed.dropped
  if (result === 'too_large' || result === 'failed') {
    // 图片可能就是超大的那一块：丢图片只保文字再试一次（文字才是丢不起的）
    dropped = input.images.length
    result = writeDraft(store, outboxScope(id), build([], dropped), now, OUTBOX_MAX_CHARS)
  }
  if (result === 'saved') outboxTrim(store)
  return { id, persisted: result === 'saved', droppedImages: dropped }
}

/** 总量超限时丢最旧的条目（新写入的那条最新，不会被丢）；返回丢掉几条。 */
export function outboxTrim(store: DraftStorage | null): number {
  if (!store) return 0
  const infos = listDrafts(store)
    .filter(i => i.valid && i.scope.startsWith(OUTBOX_SCOPE_PREFIX))
    .sort((a, b) => b.t - a.t)
  let total = 0
  let removed = 0
  infos.forEach((info, i) => {
    total += info.size
    if (i >= OUTBOX_MAX_ENTRIES || total > OUTBOX_MAX_TOTAL_CHARS) {
      clearDraft(store, info.scope)
      removed++
    }
  })
  return removed
}

/** 服务器确认收到（或失败后已由调用方放回输入框）：从队列移除。 */
export function outboxDone(store: DraftStorage | null, id: string): void {
  if (store) clearDraft(store, outboxScope(id))
}

/**
 * 请求失败、但输入区不在它所属的工作流（用户已经切走）：条目留在队列里并标记失败，
 * 下次打开那个工作流时立刻放回输入框。条目不存在（已被别处认领）时什么都不做。
 */
export function outboxMarkFailed(store: DraftStorage | null, id: string, now: number): void {
  if (!store) return
  const entry = readDraft<OutboxEntry>(store, outboxScope(id), now, { ttlMs: OUTBOX_TTL_MS, validate: isOutboxEntry })
  if (!entry || entry.failed) return
  writeDraft(store, outboxScope(id), { ...entry, failed: true }, now, OUTBOX_MAX_CHARS)
}

function isOutboxEntry(d: unknown): d is OutboxEntry {
  if (!d || typeof d !== 'object') return false
  const e = d as Record<string, unknown>
  return (
    typeof e.id === 'string' &&
    typeof e.owner === 'string' &&
    typeof e.workflowId === 'string' &&
    typeof e.at === 'number' &&
    typeof e.text === 'string' &&
    Array.isArray(e.presets) &&
    e.presets.every(p => typeof p === 'string') &&
    Array.isArray(e.images) &&
    typeof e.droppedImages === 'number' &&
    (e.failed === undefined || typeof e.failed === 'boolean')
  )
}

/** 队列里全部有效条目（按提交时间从早到晚）；损坏 / 过期 / 形状不对的会顺手清掉。 */
export function outboxList(store: DraftStorage | null, now: number): OutboxEntry[] {
  if (!store) return []
  const out: OutboxEntry[] = []
  for (const info of listDrafts(store)) {
    if (!info.scope.startsWith(OUTBOX_SCOPE_PREFIX)) continue
    const entry = readDraft<OutboxEntry>(store, info.scope, now, { ttlMs: OUTBOX_TTL_MS, validate: isOutboxEntry })
    if (entry) out.push(entry)
  }
  return out.sort((a, b) => a.at - b.at)
}

/**
 * 哪些条目该放回输入框：
 *  - 已经标记失败的（请求失败时输入区不在它所属的工作流）：任何页面实例、立刻；
 *  - 或者不属于当前页面实例、并且已经超过 staleMs（上一个页面在请求途中死了 / 被刷新）。
 * workflowId 给了就只看这个工作流的（条目要放回的是这个工作流的输入区，别的工作流的留着，等用户打开它）。
 * 自己页面里还在途的永远不算——它们由 sendWithOutbox 自己收尾。
 */
export function outboxRecoverable(
  entries: readonly OutboxEntry[],
  owner: string,
  now: number,
  workflowId?: string,
  staleMs: number = OUTBOX_STALE_MS,
): OutboxEntry[] {
  return entries.filter(e => {
    if (workflowId !== undefined && e.workflowId !== workflowId) return false
    if (e.failed) return true
    return e.owner !== owner && now - e.at >= staleMs
  })
}

/** 距离下一条「别的页面留下、但还没到 staleMs」的条目变成可恢复还有多久（毫秒）；没有这样的条目返回 null。 */
export function outboxNextStaleIn(
  entries: readonly OutboxEntry[],
  owner: string,
  now: number,
  workflowId?: string,
  staleMs: number = OUTBOX_STALE_MS,
): number | null {
  let next: number | null = null
  for (const e of entries) {
    if (e.owner === owner || e.failed) continue
    if (workflowId !== undefined && e.workflowId !== workflowId) continue
    const wait = e.at + staleMs - now
    if (wait <= 0) continue
    if (next === null || wait < next) next = wait
  }
  return next
}
