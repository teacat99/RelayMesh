// 会话主机固定的 REST 封装（#299，对应 internal/api/workflow_host.go）。
// 会话的主机平时由服务端每一轮重新算出来（凭据绑定 > 全局设置 > 环境变量 > 沿用 > 默认）；这里是你为「某一个会话」
// 明确指定主机的入口，优先级排在整条链的最前面。只有网页登录会话能用——智能体（MCP 令牌）拿到 403，
// 模型没有任何办法指定主机，「主机名由服务端决定」的前提不变。

import { api } from './client'

/** 工作流所属项目的简要引用。 */
export interface WorkflowProjectRef {
  id: number
  name: string
}

/** GET：这个会话现在的主机、你固定的主机，以及清除固定之后会重新参与计算的来源。 */
export interface WorkflowHostInfo {
  workflow_id: string
  /** 现在归属的主机（最近一轮会话的标签，侧栏按它分组）。 */
  host: string
  /** 你固定的主机；空串表示没有固定，主机按自动规则算。 */
  override: string
  /** 清除固定后参与计算的来源：会话所用凭据的名字与它绑定的主机、网页全局设置的主机名。 */
  credential_name?: string
  credential_host?: string
  global_host?: string
  /** 工作流最近一次带目录的汇报所在的目录；项目归属按（主机，目录）认。 */
  project_dir?: string
  /** 现在所属的项目；null = 不属于任何项目。 */
  project: WorkflowProjectRef | null
}

/** 一次改动（预演或已执行）的结果。 */
export interface WorkflowHostChange {
  workflow_id: string
  /** set = 固定为某个主机；clear = 清除固定、回到自动。 */
  op: 'set' | 'clear'
  from_host: string
  from_override: string
  /** 改后的固定值（clear 时为空串）。 */
  to_host: string
  /** 需要改写（预演）或已改写（执行）的会话行数与排队追加条数。 */
  sessions_to_move: number
  queued_to_move: number
  /** 仍在等你回复的轮次：只提示，不影响改动。 */
  pending: number
  project_dir?: string
  project_before: WorkflowProjectRef | null
  project_after: WorkflowProjectRef | null
  /** false（清除固定）时，改后的项目归属取决于下一轮汇报算出的主机，现在算不出来。 */
  project_after_known: boolean
  /** 改不改都一样：已经是这个固定值且行也都是这个主机，或清除一个本来就没有的固定。 */
  noop: boolean
  applied: boolean
}

function hostPath(workflowId: string): string {
  return `/workflows/${encodeURIComponent(workflowId)}/host`
}

export const workflowHostApi = {
  /** 只读：当前主机、固定值与来源。 */
  async get(workflowId: string): Promise<WorkflowHostInfo> {
    const { data } = await api.get<WorkflowHostInfo>(hostPath(workflowId))
    return { ...data, project: data.project ?? null }
  },

  /** 只读预演：将改写多少行、哪些轮仍在等回复、项目归属的前后对比。hostName 为空串 = 预演「清除固定」。 */
  async preview(workflowId: string, hostName: string): Promise<WorkflowHostChange> {
    const { data } = await api.post<{ preview: WorkflowHostChange }>(`${hostPath(workflowId)}/preview`, { host_name: hostName })
    return normalizeChange(data.preview)
  },

  /** 固定（或用空串清除）主机；固定时名下已有的会话与排队追加一并改成新主机。幂等：重复提交同样的值是空操作。 */
  async set(workflowId: string, hostName: string): Promise<WorkflowHostChange> {
    const { data } = await api.put<{ result: WorkflowHostChange }>(hostPath(workflowId), { host_name: hostName })
    return normalizeChange(data.result)
  },
}

function normalizeChange(c: WorkflowHostChange): WorkflowHostChange {
  return { ...c, project_before: c.project_before ?? null, project_after: c.project_after ?? null }
}
