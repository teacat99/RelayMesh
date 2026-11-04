// 会话回收站（#292）的纯逻辑：确认名核对、能不能提交、范围与剩余天数的文字、提示文字。
// 不依赖 Vue 与网络，便于单元测试；界面（删除确认框、归档库的「最近删除」）与 store 只负责接线。

import type { GroupTrashGrant, GroupTrashItem, GroupTrashPreview, GroupTrashRestoreResult, TrashItem, TrashPreview, TrashRestoreResult } from '../api/trash'
import { dateLabel } from './dateLabel'
import { grantRoleLabel, grantScopeLabel } from './projects'
import { formatBytes } from './searchSemanticRun'

/**
 * 确认名核对：与服务端一致——去掉首尾空白后逐字相等。
 * 要求的名字为空时永远不通过（避免「空对空」放行；服务端的名字至少会退到工作流编号，不会为空）。
 */
export function confirmNameMatches(typed: string, expected: string): boolean {
  const want = expected.trim()
  return want !== '' && typed.trim() === want
}

/** 能不能点「移入回收站」：预览已取到、没有拦着不让删的原因、名字输对、没有正在提交。 */
export function canSubmitTrash(preview: TrashPreview | null, typed: string, busy: boolean): boolean {
  if (!preview || busy) return false
  if (preview.blockers.length > 0) return false
  return confirmNameMatches(typed, preview.confirm_name)
}

interface TrashScope {
  rounds: number
  images: number
  queued: number
  bytes: number
}

/** 「会进回收站的是什么」的一句话：共 N 轮对话 · M 张截图 · K 条待投递消息 · 约 X（没有的项不写）。 */
export function trashScopeText(s: TrashScope): string {
  const parts = [`共 ${s.rounds} 轮对话`]
  if (s.images > 0) parts.push(`${s.images} 张截图`)
  if (s.queued > 0) parts.push(`${s.queued} 条待投递消息`)
  parts.push(`约 ${formatBytes(s.bytes)}`)
  return parts.join(' · ')
}

/** 回收站里一条的范围文字（字段名与预览不同，换算后复用同一句话）。 */
export function trashItemScopeText(item: Pick<TrashItem, 'rounds' | 'images' | 'queued' | 'size_bytes'>): string {
  return trashScopeText({ rounds: item.rounds, images: item.images, queued: item.queued, bytes: item.size_bytes })
}

/** 确认按钮上的字：把「保留多久、能恢复」写在按钮上，点之前就看得见。 */
export function trashConfirmLabel(retentionDays: number): string {
  return `移入回收站（保留 ${retentionDays} 天，可恢复）`
}

/** 离自动清理还有几天：0 天写「今天到期」，其余「还剩 N 天」。 */
export function daysLeftText(daysLeft: number): string {
  const d = Math.max(0, Math.floor(daysLeft))
  return d === 0 ? '今天到期' : `还剩 ${d} 天`
}

export type DaysLeftTone = 'danger' | 'warn' | 'muted'

/** 剩余天数的醒目程度：1 天内红、一周内黄，其余常规。 */
export function daysLeftTone(daysLeft: number): DaysLeftTone {
  if (daysLeft <= 1) return 'danger'
  if (daysLeft <= 7) return 'warn'
  return 'muted'
}

/** 删除时间：今天 14:30 / 昨天 09:05 / 10月16日 08:00 / 2025年10月16日 08:00；时间不合法返回空串。 */
export function trashedAtText(iso: string, now: Date): string {
  const at = new Date(iso)
  if (Number.isNaN(at.getTime())) return ''
  const hh = String(at.getHours()).padStart(2, '0')
  const mm = String(at.getMinutes()).padStart(2, '0')
  return `${dateLabel(at, now)} ${hh}:${mm}`
}

/** 回收站条目的显示名：标题优先，没有标题退到工作流编号。 */
export function trashItemName(item: Pick<TrashItem, 'title' | 'workflow_id'>): string {
  return item.title.trim() || item.workflow_id
}

/** 恢复成功后的提示：说清回到了哪里；编号被新会话占用并回去的情况单独说明。 */
export function restoreToastText(r: TrashRestoreResult): string {
  const name = r.title.trim() || r.workflow_id
  const base = `已恢复「${name}」（共 ${r.rounds} 轮），回到了归档库`
  return r.merged ? `${base}。这个编号后来又有了新会话，旧轮次已按原来的时间并回去，新会话的状态没有被改动` : base
}

// ---------------------------------------------------------------------------
// 群聊回收站（#321）：与会话回收站同一套确认与提示口径，范围文字与「会发生什么」按群聊的口径写。
// ---------------------------------------------------------------------------

/** 能不能点「移入回收站」（群聊）：预览已取到、没有拦着不让删的原因（还没归档等）、群名输对、没有正在提交。 */
export function canSubmitGroupTrash(preview: GroupTrashPreview | null, typed: string, busy: boolean): boolean {
  if (!preview || busy) return false
  if (preview.blockers.length > 0) return false
  return confirmNameMatches(typed, preview.confirm_name)
}

interface GroupTrashScope {
  messages: number
  members: number
  active_members: number
  bytes: number
}

/**
 * 「会进回收站的群是什么」的一句话：共 N 条消息 · M 个成员（K 个会话仍在群里）· 正文约 X。
 * 成员数含「你」与已离开的成员；仍在群里的是工作流（会话）成员，K 为 0 时明说没有会话还在群里。
 * 体积有两种口径，写在措辞里免得前后对不上：删除前的预览是消息正文的长度之和（「正文约」），
 * 回收站里是整个压缩快照在库里占的空间（「占用约」，含消息编号、时间、发送者等元数据，小群里比正文大、大群里被压缩后可能比正文小）。
 */
export function groupTrashScopeText(s: GroupTrashScope, sizeWord: '正文约' | '占用约' = '正文约'): string {
  const active = s.active_members > 0 ? `${s.active_members} 个会话仍在群里` : '没有会话还在群里'
  return `共 ${s.messages} 条消息 · ${s.members} 个成员（${active}） · ${sizeWord} ${formatBytes(s.bytes)}`
}

/** 回收站里一条群聊的范围文字（字段名与预览不同，换算后复用同一句话；体积是快照占用的空间，措辞与预览区分开）。 */
export function groupTrashItemScopeText(item: Pick<GroupTrashItem, 'messages' | 'members' | 'active_members' | 'size_bytes'>): string {
  return groupTrashScopeText({ messages: item.messages, members: item.members, active_members: item.active_members, bytes: item.size_bytes }, '占用约')
}

/** 回收站里一条群聊的显示名：群名优先，没有群名退到群编号。 */
export function groupTrashItemName(item: Pick<GroupTrashItem, 'title' | 'group_id'>): string {
  return item.title.trim() || item.group_id
}

/** 一条群级授权的一行描述：项目「X」· 只读 · 整个项目。项目名取不到时退到项目编号。 */
export function groupGrantLine(g: GroupTrashGrant): string {
  const name = (g.project_name ?? '').trim()
  const project = name ? `项目「${name}」` : `项目 #${g.project_id}`
  return `${project} · ${grantRoleLabel(g.role)} · ${grantScopeLabel(g.scope_kind, g.scope_ref)}`
}

/** 回收站里一条群聊被撤销的授权说明；没有授权被撤销时返回空串。 */
export function groupTrashItemGrantNote(item: Pick<GroupTrashItem, 'revoked_grants'>): string {
  const n = Math.max(0, Math.floor(item.revoked_grants))
  return n === 0 ? '' : `删除时撤销了 ${n} 条群授权，恢复后不会自动还原`
}

/**
 * 删除确认框里「会发生什么」的逐条说明（预览取到、没有拦截时显示）：
 * 说清哪些随群移走、哪些不动（项目与会话本身）、授权与未读提醒的处理、保留多久与能否恢复。
 */
export function groupTrashEffectLines(p: GroupTrashPreview): string[] {
  const lines = [
    `整个群（${p.messages} 条消息、成员关系与你的已读位置）一起移走，保留 ${p.retention_days} 天；期间可在「归档库 → 最近删除」里恢复，到期后自动彻底清除，无法找回。`,
    p.project_name?.trim()
      ? `项目「${p.project_name.trim()}」与成员的会话本身都不会被删除；群与项目的绑定随群一起移走。`
      : '项目与成员的会话本身都不会被删除。',
    p.active_members > 0
      ? `${p.active_members} 个仍在群里的会话之后不再属于这个群，也不再收到它的消息与 @ 提醒。`
      : '没有会话还在群里，没有成员会受到影响。',
  ]
  if (p.grants.length > 0) {
    lines.push(`这个群持有的 ${p.grants.length} 条项目授权会被撤销，成员不再继承；之后从回收站恢复群聊也不会自动还原。`)
  }
  if (p.unread_mentions > 0) {
    lines.push(`成员收件箱里 ${p.unread_mentions} 条还没读的群聊 @ 提醒会被撤回。`)
  }
  return lines
}

/** 群聊移进回收站成功后的提示：说清保留多久、在哪恢复；有授权被撤销时一并说明。 */
export function groupTrashedToastText(title: string, groupId: string, retentionDays: number, revokedGrants: number): string {
  const name = title.trim() || groupId
  const base = `已移进回收站：「${name}」保留 ${retentionDays} 天，可在归档库的「最近删除」里恢复`
  return revokedGrants > 0 ? `${base}。随群撤销了 ${revokedGrants} 条群授权` : base
}

/** 恢复提示里最多逐条写几条被撤销的授权（再多就写总数，免得提示长得读不完）。 */
const MAX_RESTORE_TOAST_GRANTS = 5

/**
 * 群聊恢复成功后的提示：群仍是已归档状态；被撤销的授权不会自动还原（并列出清单）；
 * 绑定的项目已不存在 / 成员的会话已不存在时一并说明（对应服务端恢复时的两处调整）。
 */
export function groupRestoreToastText(r: GroupTrashRestoreResult): string {
  const name = r.title.trim() || r.group_id
  const parts = [`已恢复群聊「${name}」（${r.messages} 条消息），仍是已归档状态`]
  if (r.project_cleared) parts.push('它原来绑定的项目已经不存在，绑定已清空')
  if (r.left_members > 0) parts.push(`${r.left_members} 个成员的会话已经不存在，已记为离开群聊`)
  if (r.revoked_grants.length > 0) {
    // 清单直接写在提示里（只有恢复这一刻服务端才把被撤销的授权清单交回来）：要重新授权的人照着它去项目页「授权」小节
    const shown = r.revoked_grants.slice(0, MAX_RESTORE_TOAST_GRANTS).map(groupGrantLine)
    const more = r.revoked_grants.length > shown.length ? `；……共 ${r.revoked_grants.length} 条` : ''
    parts.push(`删除时撤销的 ${r.revoked_grants.length} 条群授权不会自动还原，需要的话请重新授权：${shown.join('；')}${more}`)
  }
  return parts.join('。')
}

// ---------------------------------------------------------------------------
// 回收站的统一视图：会话与群聊并在同一个列表（归档库的「最近删除」）。
// ---------------------------------------------------------------------------

/** 回收站里的一条：会话或群聊。key 在两张表之间唯一（两边的自增编号可能相同）。 */
export type TrashEntry =
  | { kind: 'workflow'; key: string; trashedAt: number; item: TrashItem }
  | { kind: 'group'; key: string; trashedAt: number; item: GroupTrashItem }

function trashTime(iso: string): number {
  const t = Date.parse(iso)
  return Number.isNaN(t) ? 0 : t
}

/** 把会话与群聊的回收站条目并成一个列表：按删除时间从新到旧；时间相同的按 key 排，保证顺序稳定。 */
export function mergeTrashEntries(workflows: readonly TrashItem[], groups: readonly GroupTrashItem[]): TrashEntry[] {
  const all: TrashEntry[] = [
    ...workflows.map((item): TrashEntry => ({ kind: 'workflow', key: `workflow:${item.id}`, trashedAt: trashTime(item.trashed_at), item })),
    ...groups.map((item): TrashEntry => ({ kind: 'group', key: `group:${item.id}`, trashedAt: trashTime(item.trashed_at), item })),
  ]
  return all.sort((a, b) => b.trashedAt - a.trashedAt || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0))
}
