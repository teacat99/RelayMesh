// 「重点」级进度通知（#275）的前端纯逻辑。
//
// 智能体用 interactive_feedback(wait:false, level:"key") 发的通知，网页上要用户滑动确认「已收到」：
// 会话行带 notice_level = 'key'，确认之后带 acked_at。确认是静默回执（#377）：不进收件箱、不计未读、不影响智能体等待与收尾；
// 异步对话里智能体的下一次工具调用会读到一行 ack:（只一次，只表示已读到，不等于批准），服务端随后记下 ack_told_at 并广播，
// 卡片据此从「已确认」换成「已确认 · 智能体已知晓」（聊天软件式的单勾 / 双勾）；同步对话不告知，一直停在单勾。
// 这里放判定（是不是重点 / 待不待确认 / 智能体知不知道）、摘要条与徽标的文字、侧栏按工作流存的待确认条数（与 lib/workflowRounds.ts 同一做法）。
// 全是纯函数，组件与 store 只负责接线。
import type { FeedbackSession } from '../api/types'

/** 判定用到的会话字段（FeedbackSession 的子集，便于测试）。 */
export type KeyNoticeLike = Pick<FeedbackSession, 'kind' | 'notice_level' | 'acked_at' | 'ack_told_at' | 'status'>

/** 卡片头部的徽标文字。 */
export const KEY_NOTICE_BADGE_TEXT = '重点'

/** 是不是重点通知（不论是否已确认）：只有 kind = notice 且 notice_level = key。 */
export function isKeyNotice(s: Pick<FeedbackSession, 'kind' | 'notice_level'> | null | undefined): boolean {
  return s?.kind === 'notice' && s.notice_level === 'key'
}

/** 是不是「还要用户确认」的重点通知：重点、没有 acked_at、所在的工作流没归档（归档的不再催）。 */
export function isUnackedKeyNotice(s: KeyNoticeLike | null | undefined): boolean {
  return !!s && isKeyNotice(s) && !s.acked_at && s.status !== 'archived'
}

/** 是不是已经确认过的重点通知。 */
export function isAckedKeyNotice(s: KeyNoticeLike | null | undefined): boolean {
  return !!s && isKeyNotice(s) && !!s.acked_at
}

/** 已确认、且智能体也已被静默告知（ack_told_at）的重点通知：卡片显示双勾与「智能体已知晓」。 */
export function isAgentToldKeyNotice(s: KeyNoticeLike | null | undefined): boolean {
  return !!s && isAckedKeyNotice(s) && !!s.ack_told_at
}

/** 一批会话里还要确认的重点通知，按发布时间从早到晚（时间解析不了的排最前）。 */
export function unackedKeyNotices<T extends KeyNoticeLike & Pick<FeedbackSession, 'created_at'>>(list: readonly T[] | null | undefined): T[] {
  if (!list || list.length === 0) return []
  const t = (s: T) => {
    const ms = Date.parse(s.created_at)
    return Number.isFinite(ms) ? ms : 0
  }
  return list.filter(isUnackedKeyNotice).sort((a, b) => t(a) - t(b))
}

/** 摘要条的文字：「N 条重点通知待确认」。 */
export function keyNoticeBarText(n: number): string {
  return `${Math.max(0, Math.floor(n))} 条重点通知待确认`
}

/** 卡片上已确认后的文字：「已确认 · 10:32」；没有时间时只写「已确认」。timeText 是调用方按自己的口径格式化好的时间。 */
export function keyNoticeAckedText(timeText: string): string {
  const t = timeText.trim()
  return t ? `已确认 · ${t}` : '已确认'
}

/** 「智能体已知晓」：接在「已确认 · 时间」后面的文字（窄屏隐藏，只靠双勾图标表达）。 */
export const KEY_NOTICE_TOLD_TEXT = '智能体已知晓'

/** 已确认标签接在时间后的后缀：「· 智能体已知晓」（与前面的「已确认 · 时间」之间的空格由模板里的空白节点提供）。 */
export function keyNoticeToldSuffix(): string {
  return `· ${KEY_NOTICE_TOLD_TEXT}`
}

/**
 * 已确认标签的悬停说明：确认时间 + 智能体有没有读到。
 * 没读到时说清它什么时候会读到（异步对话里下一次调用工具时静默收到一行回执；同步对话不告知），免得用户以为智能体已经看到了。
 */
export function keyNoticeAckedTitle(ackedAt: string | undefined, toldAt: string | undefined): string {
  const acked = (ackedAt ?? '').trim()
  if (!acked) return ''
  const told = (toldAt ?? '').trim()
  if (told) return `确认于 ${acked}；智能体于 ${told} 读到。这只表示它读到了，不等于批准。`
  return `确认于 ${acked}。智能体还没读到这次确认：异步对话里，它下一次调用工具时会静默收到一行回执；同步对话不会告知。`
}

/** 时间线上这张通知卡的条目键（与 PreviewMessageList 里拼条目时一致），摘要条「跳到最早一条」靠它找卡。 */
export function keyNoticeEntryKey(sessionId: string): string {
  return `notice-${sessionId}`
}

// ---------- 侧栏：按工作流存待确认条数 ----------

/**
 * 键是工作流编号；count 是服务端给的待确认条数，patchedAt 是它最近一次被 key_notice_updated 事件校准的时间（毫秒，0 = 只来自会话列表）。
 * 单独存而不挂在会话行上（理由同 lib/workflowRounds.ts）：行会被各路事件按行补丁、被列表整体替换，计数是工作流级的。
 */
export type KeyNoticeCounts = Record<string, { count: number; patchedAt: number }>

/** 会话行里与待确认条数有关的字段。 */
export interface KeyNoticeCountRow {
  workflow_id?: string
  unacked_key_notices?: number
}

function sanitize(n: number): number {
  return Math.max(0, Math.floor(n))
}

/**
 * 把一批会话行里的待确认条数并进已有的表；没有变化返回 null（调用方就不必替换响应式对象）。
 * - 没有工作流编号、或没带 unacked_key_notices 的行（旧服务端 / 聚合失败 / 事件补丁出来的行 / 简略以外的行）跳过，保留手上已有的；
 * - requestStartedAt 是这次请求发出的时间：请求在途期间 key_notice_updated 事件已经校准过的数以事件为准，免得旧快照把它打回去。
 */
export function mergeKeyNoticeCounts(
  prev: KeyNoticeCounts,
  rows: readonly KeyNoticeCountRow[],
  requestStartedAt: number,
): KeyNoticeCounts | null {
  let next: KeyNoticeCounts | null = null
  const seen = new Set<string>()
  for (const row of rows) {
    const wf = row.workflow_id
    const n = row.unacked_key_notices
    if (!wf || seen.has(wf) || typeof n !== 'number' || !Number.isFinite(n) || n < 0) continue
    seen.add(wf)
    const cur = (next ?? prev)[wf]
    if (cur && cur.patchedAt > requestStartedAt) continue // 事件比这次请求的快照新
    const merged = { count: sanitize(n), patchedAt: 0 }
    if (cur && cur.count === merged.count && cur.patchedAt === merged.patchedAt) continue
    if (!next) next = { ...prev }
    next[wf] = merged
  }
  return next
}

/** key_notice_updated 事件 / 确认接口带来的权威待确认条数：直接覆盖，并记下校准时间。 */
export function patchKeyNoticeCount(prev: KeyNoticeCounts, workflowId: string, count: number, nowMs: number): KeyNoticeCounts {
  if (!workflowId || !Number.isFinite(count)) return prev
  return { ...prev, [workflowId]: { count: sanitize(count), patchedAt: nowMs } }
}

/** 某个工作流此刻待确认的重点通知条数；没有记录按 0。 */
export function keyNoticeCountOf(counts: KeyNoticeCounts, workflowId: string | undefined): number {
  if (!workflowId) return 0
  return counts[workflowId]?.count ?? 0
}
