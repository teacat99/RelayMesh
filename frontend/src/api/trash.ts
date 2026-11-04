// 会话回收站的 REST 封装（#292，对应 internal/api/workflow_trash.go）。
// 已归档的会话可以删除：整条（所有轮次、待投递消息、阶段状态、草稿、会话名）移进回收站，保留期内可以恢复，
// 到期后服务端自动彻底清除。只有网页登录会话能用——智能体（MCP 令牌）拿到 403，删会话是人的决定。

import { api } from './client'

/** 删除之前的预览：范围有多大、现在能不能删、确认框要输入什么名字。 */
export interface TrashPreview {
  workflow_id: string
  /** 确认框要求手动输入的名字（自定义会话名 > 最近一轮的标题 > 工作流编号）；服务端删除时按它核对。 */
  confirm_name: string
  rounds: number
  queued: number
  images: number
  /** 正文与截图的大致体积（原始文本长度之和，只是估计）。 */
  bytes: number
  /** 非空表示现在不能删；每条都是写给人看的原因与解决办法。 */
  blockers: string[]
  retention_days: number
}

/** 回收站里的一条（不含快照正文）。 */
export interface TrashItem {
  id: number
  workflow_id: string
  title: string
  project_directory?: string
  host_name?: string
  rounds: number
  queued: number
  images: number
  size_bytes: number
  trashed_at: string
  expires_at: string
  /** 离自动清理还有几天（向上取整，最少 0）。 */
  days_left: number
}

export interface TrashList {
  items: TrashItem[]
  retention_days: number
}

export interface TrashRestoreResult {
  workflow_id: string
  title: string
  rounds: number
  queued: number
  /** 恢复时这个工作流编号已经有新的会话了：老轮次按原来的时间并回去，已有的阶段状态 / 草稿 / 会话名保留。 */
  merged: boolean
}

function workflowBase(workflowId: string): string {
  return `/workflows/${encodeURIComponent(workflowId)}`
}

export const trashApi = {
  /** 只读：算出删除范围并检查有没有拦着不让删的原因。 */
  async preview(workflowId: string): Promise<TrashPreview> {
    const { data } = await api.get<TrashPreview>(`${workflowBase(workflowId)}/trash-preview`)
    return { ...data, blockers: data.blockers ?? [] }
  },

  /** 移进回收站；confirm_name 必须与预览里的名字一致（去掉首尾空白后比较），否则 400。现在不能删时 409 并说明原因。 */
  async trash(workflowId: string, confirmName: string): Promise<TrashItem> {
    const { data } = await api.post<{ trash: TrashItem }>(`${workflowBase(workflowId)}/trash`, { confirm_name: confirmName })
    return data.trash
  },

  async list(): Promise<TrashList> {
    const { data } = await api.get<{ items?: TrashItem[]; retention_days?: number }>('/trash/workflows')
    return { items: data?.items ?? [], retention_days: data?.retention_days ?? 30 }
  },

  /** 从回收站恢复：轮次按原来的时间回到归档库（仍是已归档状态）。 */
  async restore(id: number): Promise<TrashRestoreResult> {
    const { data } = await api.post<{ result: TrashRestoreResult }>(`/trash/workflows/${id}/restore`)
    return data.result
  },
}

// ---- 群聊回收站（#321，对应 internal/api/group_trash.go）----
// 已归档的群聊可以删除：整个群（群行、成员关系、全部消息、你的已读位置）移进回收站，保留期内可以恢复，到期后服务端自动彻底清除。
// 项目与会话本身从不被删；群级授权被撤销且恢复时不会自动还原。同样只有网页登录会话能用（MCP 令牌 403）。

/** 随群删除而被撤销（或将被撤销）的一条群级授权。 */
export interface GroupTrashGrant {
  id: number
  project_id: number
  project_name?: string
  scope_kind: string
  scope_ref: string
  role: string
  expires_at?: string
}

/** 删除之前的预览：范围有多大、将发生什么、现在能不能删、确认框要输入什么名字。 */
export interface GroupTrashPreview {
  group_id: string
  /** 确认框要求手动输入的名字（群名）；服务端删除时按它核对。 */
  confirm_name: string
  archived: boolean
  /** 群绑定的项目（绑定随群消失，项目本身不变）。 */
  project_id?: string
  project_name?: string
  /** 消息数含系统行；成员数含「你」与已离开的；active_members 是仍在群里的工作流成员。 */
  messages: number
  members: number
  active_members: number
  /** 消息正文的大致体积（只是估计）。 */
  bytes: number
  /** 现在对这个群有效、删除时会被撤销的群级授权。 */
  grants: GroupTrashGrant[]
  /** 成员收件箱里还没读的「群聊 @ 提醒」条数（删除时被撤回）。 */
  unread_mentions: number
  /** 非空表示现在不能删；每条都是写给人看的原因与解决办法。 */
  blockers: string[]
  retention_days: number
}

/** 群聊回收站里的一条（不含快照正文）。 */
export interface GroupTrashItem {
  id: number
  group_id: string
  title: string
  project_id?: string
  members: number
  active_members: number
  messages: number
  /** 删除时被撤销的群级授权条数。 */
  revoked_grants: number
  size_bytes: number
  trashed_at: string
  expires_at: string
  /** 离自动清理还有几天（向上取整，最少 0）。 */
  days_left: number
}

export interface GroupTrashList {
  items: GroupTrashItem[]
  retention_days: number
}

/** 移进回收站的结果：回收站条目，加上这次被撤销的授权清单。 */
export interface GroupTrashResult {
  item: GroupTrashItem
  revoked_grants: GroupTrashGrant[]
}

export interface GroupTrashRestoreResult {
  group_id: string
  title: string
  messages: number
  members: number
  /** 恢复时工作流已经不存在、因此放回时记为已离开的成员数。 */
  left_members: number
  /** 删除时绑定的项目现在已经不存在：恢复时清空了绑定（cleared_project_id 是原来的绑定）。 */
  project_cleared: boolean
  cleared_project_id?: string
  /** 删除时被撤销的群级授权：恢复不会把它们还回去，由你决定要不要重新授权。 */
  revoked_grants: GroupTrashGrant[]
}

function groupBase(groupId: string): string {
  return `/groups/${encodeURIComponent(groupId)}`
}

export const groupTrashApi = {
  /** 只读：算出删除范围、将被撤销的授权，并检查有没有拦着不让删的原因（还没归档等）。 */
  async preview(groupId: string): Promise<GroupTrashPreview> {
    const { data } = await api.get<GroupTrashPreview>(`${groupBase(groupId)}/trash-preview`)
    return { ...data, grants: data.grants ?? [], blockers: data.blockers ?? [] }
  },

  /** 移进回收站；confirm_name 必须与预览里的群名一致（去掉首尾空白后比较），否则 400。现在不能删时 409 并说明原因。 */
  async trash(groupId: string, confirmName: string): Promise<GroupTrashResult> {
    const { data } = await api.post<{ trash: GroupTrashItem; revoked_grants?: GroupTrashGrant[] }>(`${groupBase(groupId)}/trash`, { confirm_name: confirmName })
    return { item: data.trash, revoked_grants: data.revoked_grants ?? [] }
  },

  /** 群聊的「最近删除」：按删除时间倒序。 */
  async list(): Promise<GroupTrashList> {
    const { data } = await api.get<{ items?: GroupTrashItem[]; retention_days?: number }>('/trash/groups')
    return { items: data?.items ?? [], retention_days: data?.retention_days ?? 30 }
  },

  /** 从回收站恢复：整个群原样回来（仍是已归档状态）；被撤销的授权不会还原。 */
  async restore(id: number): Promise<GroupTrashRestoreResult> {
    const { data } = await api.post<{ result: GroupTrashRestoreResult }>(`/trash/groups/${id}/restore`)
    return { ...data.result, revoked_grants: data.result.revoked_grants ?? [] }
  },
}
