// 会话级常驻提示词的 REST 封装（对应 internal/api/workflow_prompts.go，#232）。
// 写入口只有 Web 登录态：智能体只能在每次回执里读到它（resident: 行），改不了。

import { api } from './client'
import { workErrorMessage } from './workItems'

/** 常驻提示词的一个历史版本。 */
export interface ResidentRevision {
  id: number
  rev: number
  text: string
  actor?: string
  created_at: string
}

/** 授权规则的一个历史版本（#388）：text 为空表示那一版是「恢复默认」。 */
export interface AuthRevision {
  id: number
  rev: number
  text: string
  level?: 'L0' | 'L1'
  actor?: string
  created_at: string
}

/** 会话授权里「默认版本」：工作流选用的档位（没选则默认档位）。 */
export interface AuthBase {
  id: number
  name: string
  level: 'L0' | 'L1'
  rules: string
  is_default: boolean
  /** 工作流自己选的档位编号；0 = 没选、跟随默认档位。 */
  selected_id: number
}

/** 回执里 auth: 行此刻的样子（已套上自定义覆盖）。 */
export interface AuthEffective {
  name: string
  level: 'L0' | 'L1'
  rules: string
  /** auth: 行原文（含前缀）。 */
  line: string
  /** 规则太长，回执里被截断了。 */
  cut: boolean
}

/** 会话自己的授权规则（#388）：档位是默认版本，这里是自定义覆盖与它的历史。 */
export interface WorkflowAuthView {
  /** 有自定义覆盖（rules 不为空）。 */
  custom: boolean
  rules: string
  level: '' | 'L0' | 'L1'
  /** 自定义的版本号；0 表示从没自定义过。 */
  rev: number
  /** 自定义规则的字数上限与 auth: 行整行的字数上限（以服务端为准）。 */
  max: number
  line_max: number
  base: AuthBase
  effective: AuthEffective
  /** 最近的历史版本，新的在前（服务端只留最近 10 个）。 */
  revisions: AuthRevision[]
}

/** 某个工作流的常驻提示词设置。 */
export interface WorkflowPromptsView {
  workflow_id: string
  resident: string
  /** 当前版本号；0 表示从没配置过。 */
  resident_rev: number
  /** 智能体是否已经在回执里见到当前版本；从没配置过也算已见（没有什么要告诉它的）。 */
  told: boolean
  told_rev: number
  updated_at?: string
  updated_by?: string
  /** 字数上限（以服务端为准）。 */
  max: number
  /** 最近的历史版本，新的在前（服务端只留最近 10 个）。 */
  revisions: ResidentRevision[]
  /**
   * 这个会话自己的唤醒词模板（#232 D3）：续聊 / 新开对话。空串 = 没写，用全局覆盖或内置默认。
   * 旧版 Hub 没有这几项（界面据此判断要不要显示「唤醒词」页签）；它们在界面里没有历史版本（后台留着最近 10 份记录）。
   */
  wake_resume?: string
  wake_new?: string
  /** 唤醒词模板的字数上限（以服务端为准）。 */
  wake_max?: number
  /** 会话自己的授权规则（#388）。老版 Hub 没有这一项（界面据此降级成只显示档位）。 */
  auth?: WorkflowAuthView
}

/** 保存唤醒词模板时要改的项：只带有变化的，空串 = 清除（回到全局覆盖 / 内置默认）。 */
export interface WakeTemplatePatch {
  wake_resume?: string
  wake_new?: string
}

/** 预览：智能体在回执里实际看到的样子（服务端用与回执头同一个格式化函数生成）。 */
export interface ResidentPreview {
  preview: string
  /** 整理之后文字为空：回执里不会出现 resident: 行。 */
  empty: boolean
  length: number
  max: number
  /** 保存之后会得到的版本号（文字没变就是当前版本）。 */
  rev: number
}

/** 授权规则的预览：智能体在回执里实际看到的 auth: 行（服务端用与回执同一个函数生成）。 */
export interface AuthPreview {
  effective: AuthEffective
  /** 整理之后的规则与等级（规则为空 = 恢复默认，等级沿用现有）。 */
  rules: string
  level: '' | 'L0' | 'L1'
  empty: boolean
  length: number
  max: number
  /** 保存之后会得到的版本号（内容没变就是当前版本）。 */
  rev: number
  changed: boolean
}

function base(workflowId: string): string {
  return `/workflows/${encodeURIComponent(workflowId)}/prompts`
}

export const workflowPromptsApi = {
  async get(workflowId: string): Promise<WorkflowPromptsView> {
    const { data } = await api.get<{ prompts: WorkflowPromptsView }>(base(workflowId))
    return data.prompts
  },

  /** 保存（空串 = 清除）。文字没变不涨版本（changed=false）；超过上限后端返回 400 并写明字数。 */
  async save(workflowId: string, resident: string): Promise<{ prompts: WorkflowPromptsView; changed: boolean }> {
    const { data } = await api.put<{ prompts: WorkflowPromptsView; changed: boolean }>(base(workflowId), { resident })
    return { prompts: data.prompts, changed: !!data.changed }
  },

  /** 保存这个会话的唤醒词模板（#232 D3）。多项一起提交，其中一项不合规整个请求什么也不保存（400 并写明原因）。 */
  async saveWake(workflowId: string, patch: WakeTemplatePatch): Promise<{ prompts: WorkflowPromptsView; changed: boolean }> {
    const { data } = await api.put<{ prompts: WorkflowPromptsView; changed: boolean }>(base(workflowId), patch)
    return { prompts: data.prompts, changed: !!data.changed }
  },

  async preview(workflowId: string, resident: string): Promise<ResidentPreview> {
    const { data } = await api.post<ResidentPreview>(`${base(workflowId)}/preview`, { resident })
    return data
  },

  /**
   * 保存这个会话的自定义授权（#388）：rules 为空串 = 恢复默认（回到所选档位）；level 缺省时沿用现有自定义的等级。
   * 内容没变不涨版本（changed=false）；超过上限 / 等级不对后端返回 400 并写明原因。
   */
  async saveAuth(
    workflowId: string,
    rules: string,
    level?: 'L0' | 'L1',
  ): Promise<{ prompts: WorkflowPromptsView; changed: boolean }> {
    const body: { auth_rules: string; auth_level?: string } = { auth_rules: rules }
    if (level) body.auth_level = level
    const { data } = await api.put<{ prompts: WorkflowPromptsView; changed: boolean }>(base(workflowId), body)
    return { prompts: data.prompts, changed: !!data.changed }
  },

  async previewAuth(workflowId: string, rules: string, level?: 'L0' | 'L1'): Promise<AuthPreview> {
    const body: { auth_rules: string; auth_level?: string } = { auth_rules: rules }
    if (level) body.auth_level = level
    const { data } = await api.post<AuthPreview>(`${base(workflowId)}/auth/preview`, body)
    return data
  },

  /** 把授权历史里某个版本的规则与等级存成新的当前版本（空规则的版本就是恢复默认）。 */
  async restoreAuth(workflowId: string, revisionId: number): Promise<{ prompts: WorkflowPromptsView; changed: boolean }> {
    const { data } = await api.post<{ prompts: WorkflowPromptsView; changed: boolean }>(`${base(workflowId)}/auth/restore`, {
      revision_id: revisionId,
    })
    return { prompts: data.prompts, changed: !!data.changed }
  },

  /** 把某个历史版本的文字存成新的当前版本（版本号继续往前走，不会改写历史）。 */
  async restore(workflowId: string, revisionId: number): Promise<{ prompts: WorkflowPromptsView; changed: boolean }> {
    const { data } = await api.post<{ prompts: WorkflowPromptsView; changed: boolean }>(`${base(workflowId)}/restore`, {
      revision_id: revisionId,
    })
    return { prompts: data.prompts, changed: !!data.changed }
  },
}

/** 把接口错误翻译成可直接展示的话。 */
export function promptsErrorMessage(err: unknown, fallback = '操作失败，请稍后重试'): string {
  return workErrorMessage(err, fallback)
}
