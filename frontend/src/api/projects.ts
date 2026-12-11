// 项目知识库的 REST 封装（#114，对应 internal/api/projects.go）。只有登录的「人」能调用。

import { api } from './client'
import { workErrorMessage } from './workItems'
import { archiveFilename, decodeBlobErrorBody } from '../lib/projectArchive'

export type ACLMode = 'off' | 'audit' | 'enforce'

export interface ProjectStats {
  dirs: number
  modules: number
  docs: number
  workflows: number
}

export interface Project {
  id: number
  slug: string
  name: string
  description?: string
  acl_mode: ACLMode
  created_at: string
  updated_at: string
  archived_at?: string | null
  stats?: ProjectStats
}

export interface ProjectDir {
  id: number
  project_id: number
  host_name: string
  project_directory: string
  branch_hint?: string
  added_by: string
  added_at: string
}

export interface ProjectModule {
  id: number
  project_id: number
  path: string
  title: string
  description?: string
  owner_identity_id?: number
  created_at: string
}

export interface ProjectDetail {
  project: Project
  dirs: ProjectDir[]
  modules: ProjectModule[]
  workflows: string[]
}

/** 项目相关的一张任务板（#291，对应 internal/store/project_boards.go 的 ProjectBoardView）。 */
export interface ProjectBoard {
  /** 板的键：项目板是 `p<项目编号>`，工作流的独立板是 `w:<工作流编号>`。 */
  board_key: string
  kind: 'project' | 'standalone'
  /** 这是这个项目自己的项目板。 */
  own: boolean
  /** 项目板才有；别的项目的板（成员工作流从那边带来的任务）带项目名，页面据此起名。 */
  project_id?: number
  project_name?: string
  /** 代表这张板的工作流（任务接口按它解析到板）；项目板还没有任何任务、成员又都不在这张板上时为空。 */
  workflow_id: string
  /** 项目成员里「有任务、且任务在这张板上」的工作流。 */
  workflows: string[]
  total: number
  active: number
  doing: number
  review: number
  /** 评审中（等你评审 / 拍板，或评估中）；旧版本的服务端不带这一项，按 0 处理。 */
  user_review?: number
  updated_at: string
}

export interface ProjectBoardList {
  /** 项目自己的板排第一（即使还没有任务），其余按最近有动静排。 */
  boards: ProjectBoard[]
  /** 页面默认打开的板（board_key）。 */
  default_board: string
}

export interface ProjectSuggestion {
  host_name: string
  project_directory: string
  suggested_name: string
  suggested_slug?: string
  workflows: string[]
  docs: number
}

export interface MigrationMove {
  doc_id: number
  workflow_id: string
  from_path: string
  to_path: string
  reason: 'sheet' | 'conflict' | string
}

/** 迁移预览里的每一篇待并入文档（路径不变的也在内；reason 为空 = 路径不变）。 */
export interface MigrationItem {
  doc_id: number
  workflow_id: string
  from_path: string
  to_path: string
  title: string
  reason?: 'sheet' | 'conflict' | string
}

export interface MigrationReport {
  project_id: number
  workflows: string[]
  docs: number
  assigned: number
  moves: MigrationMove[]
  /** 全部待并入文档（含路径不变的）；老后端没有这个字段。 */
  items?: MigrationItem[]
  already: number
  unplaceable?: string[]
  hash: string
  applied: boolean
}

/** 项目里一篇文档的元数据（不含正文）。 */
export interface KbDoc {
  id: number
  workflow_id: string
  path: string
  title: string
  kind: string
  status: string
  render?: string
  updated_at: string
  tags?: string[]
  module_path?: string
}

export interface KbSearchHit {
  path: string
  title: string
  score: number
  snippet: string
  anchor?: string
  doc_id: number
  workflow_id: string
  module_path?: string
  kind: string
  status: string
  render?: string
  updated_at: string
}

export interface ModuleTask {
  workflow_id: string
  seq: number
  title: string
  state: string
}

export interface ModulePageData {
  module: ProjectModule
  children: ProjectModule[]
  owner_label?: string
  index?: KbDoc | null
  design?: KbDoc | null
  decisions: KbDoc[]
  artifacts: KbDoc[]
  docs: KbDoc[]
  recent: KbDoc[]
  tasks: ModuleTask[]
}

export interface BlueprintItem {
  path: string
  title: string
  hint: string
  present: boolean
  suggested_kind?: string
  template?: string
}

export type GrantRole = 'read' | 'comment' | 'edit'
// tasks = 项目管理 Agent（#175 B2c）：scope_ref 就是项目编号，角色只能是 edit，只能由用户在「任务管理」里授予。
export type GrantScopeKind = 'project' | 'module' | 'doc' | 'workflow' | 'tasks'

export interface AclGrant {
  id: number
  project_id: number
  principal_kind: 'identity' | 'group'
  principal_ref: string
  scope_kind: GrantScopeKind
  scope_ref: string
  role: GrantRole | 'manage'
  granted_by_kind: string
  granted_by_ref: string
  granted_by_label?: string
  expires_at?: string | null
  created_at: string
  revoked_at?: string | null
  note?: string
}

export interface AuditEvent {
  id: number
  at: string
  project_id?: number
  actor_kind: string
  actor_ref: string
  actor_label?: string
  action: string
  scope_kind?: string
  scope_ref?: string
  target?: string
  result: 'allow' | 'deny' | 'assumed' | string
  detail?: string
}

export interface AuditQuery {
  project?: number
  actor?: string
  action?: string
  result?: string
  scope?: string
  since?: string
  until?: string
  before?: number
  limit?: number
}

function clean<T extends Record<string, unknown>>(q: T): Record<string, string | number> {
  const out: Record<string, string | number> = {}
  for (const [k, v] of Object.entries(q)) {
    if (v === undefined || v === null || v === '' || v === 0) continue
    out[k] = v as string | number
  }
  return out
}

async function workflowProject(workflowId: string): Promise<{ project: Project | null; boardKey: string }> {
  const { data } = await api.get<{ project: Project | null; board_key?: string }>(`/workflows/${encodeURIComponent(workflowId)}/project`)
  return { project: data?.project ?? null, boardKey: typeof data?.board_key === 'string' ? data.board_key : '' }
}

export const projectsApi = {
  async list(archived = false): Promise<Project[]> {
    const { data } = await api.get<{ items: Project[] }>('/projects', { params: archived ? { archived: 1 } : undefined })
    return data?.items ?? []
  },
  async get(id: number): Promise<ProjectDetail> {
    const { data } = await api.get<ProjectDetail>(`/projects/${id}`)
    return data
  },
  /** 项目页「任务」页签（#291）：项目自己的任务板，加上成员工作流名下任务所在的其它板（只读，对应 GET /projects/:id/boards）。 */
  async boards(id: number): Promise<ProjectBoardList> {
    const { data } = await api.get<ProjectBoardList>(`/projects/${id}/boards`)
    return { boards: data?.boards ?? [], default_board: data?.default_board ?? '' }
  },
  async create(body: {
    name: string
    slug?: string
    description?: string
    acl_mode?: ACLMode
    dirs?: { host_name: string; project_directory: string; branch_hint?: string }[]
  }): Promise<{ project: Project; dir_errors?: string[] }> {
    const { data } = await api.post<{ project: Project; dir_errors?: string[] }>('/projects', body)
    return data
  },
  async update(id: number, body: { name?: string; description?: string; acl_mode?: ACLMode }): Promise<Project> {
    const { data } = await api.put<{ project: Project }>(`/projects/${id}`, body)
    return data.project
  },
  async archive(id: number): Promise<void> {
    await api.delete(`/projects/${id}`)
  },
  async suggestions(): Promise<ProjectSuggestion[]> {
    const { data } = await api.get<{ items: ProjectSuggestion[] }>('/projects/suggestions')
    return data?.items ?? []
  },
  async addDir(id: number, body: { host_name: string; project_directory: string; branch_hint?: string }): Promise<ProjectDir> {
    const { data } = await api.post<{ dir: ProjectDir }>(`/projects/${id}/dirs`, body)
    return data.dir
  },
  async removeDir(id: number, dirId: number): Promise<void> {
    await api.delete(`/projects/${id}/dirs/${dirId}`)
  },
  async upsertModule(id: number, body: { path: string; title: string; description?: string; owner_identity_id?: number }): Promise<ProjectModule> {
    const { data } = await api.put<{ module: ProjectModule }>(`/projects/${id}/modules`, body)
    return data.module
  },
  async deleteModule(id: number, path: string): Promise<void> {
    await api.delete(`/projects/${id}/modules`, { params: { path } })
  },
  async migrationDryRun(id: number): Promise<MigrationReport> {
    const { data } = await api.get<{ report: MigrationReport }>(`/projects/${id}/migration`)
    return data.report
  },
  async migrationApply(id: number, hash: string): Promise<MigrationReport> {
    const { data } = await api.post<{ report: MigrationReport }>(`/projects/${id}/migration`, { hash })
    return data.report
  },
  async exportZip(id: number): Promise<Blob> {
    const { data } = await api.get<Blob>(`/projects/${id}/docs/export.zip`, { responseType: 'blob' })
    return data
  },
  /**
   * 导出项目归档（#270）：一个 zip，服务端边打包边发送，总长事先不知道，进度只能报「已收到多少字节」。
   * 请求超时关掉（大项目要几十秒到几分钟，写入端自己有卡死保护）；调用方可用 signal 取消（离开页面时）。
   * 出错时服务端给的是 JSON，而这里按二进制接收：先把 Blob 里的 JSON 还原回 response.data，projectErrorMessage 才取得到那句话。
   */
  async exportArchive(
    id: number,
    opts: { signal?: AbortSignal; onProgress?: (bytes: number) => void } = {}
  ): Promise<{ blob: Blob; filename: string }> {
    try {
      const res = await api.get<Blob>(`/projects/${id}/archive`, {
        responseType: 'blob',
        timeout: 0,
        signal: opts.signal,
        onDownloadProgress: e => opts.onProgress?.(e.loaded),
      })
      return { blob: res.data, filename: archiveFilename(res.headers?.['content-disposition'], `project-${id}-archive.zip`) }
    } catch (err) {
      const resp = (err as { response?: { data?: unknown } })?.response
      if (resp) resp.data = await decodeBlobErrorBody(resp.data)
      throw err
    }
  },
  async docs(id: number, params?: { module?: string; kind?: string; status?: string; tag?: string; render?: string }): Promise<KbDoc[]> {
    const { data } = await api.get<{ items: KbDoc[] }>(`/projects/${id}/docs`, { params: params ? clean(params) : undefined })
    return data?.items ?? []
  },
  async search(id: number, params: { q?: string; module?: string; kind?: string; status?: string; tag?: string; render?: string; since?: string; limit?: number }): Promise<KbSearchHit[]> {
    const { data } = await api.get<{ items: KbSearchHit[] }>(`/projects/${id}/docs/search`, { params: clean(params) })
    return data?.items ?? []
  },
  async modulePage(id: number, path: string): Promise<ModulePageData> {
    const { data } = await api.get<{ page: ModulePageData }>(`/projects/${id}/module-page`, { params: { path } })
    return data.page
  },
  async blueprint(id: number, templates = false): Promise<{ items: BlueprintItem[]; gaps: number }> {
    const { data } = await api.get<{ items: BlueprintItem[]; gaps: number }>(`/projects/${id}/blueprint`, { params: templates ? { templates: 1 } : undefined })
    return data
  },
  async ofWorkflow(workflowId: string): Promise<Project | null> {
    return (await workflowProject(workflowId)).project
  },
  /** 同上，并带回这个工作流现在使用的任务板 board_key（旧服务端不带 = 空串）。#365 S2：会话页据此在发清单请求之前就按板命中缓存。 */
  ofWorkflowWithBoard(workflowId: string): Promise<{ project: Project | null; boardKey: string }> {
    return workflowProject(workflowId)
  },
  async grants(id: number, all = false): Promise<AclGrant[]> {
    const { data } = await api.get<{ items: AclGrant[] }>(`/projects/${id}/grants`, { params: all ? { all: 1 } : undefined })
    return data?.items ?? []
  },
  async createGrant(id: number, body: {
    principal_kind: 'identity' | 'group'
    principal_ref: string
    scope_kind: GrantScopeKind
    scope_ref?: string
    role: GrantRole
    expires_hours?: number
    note?: string
  }): Promise<AclGrant> {
    const { data } = await api.post<{ grant: AclGrant }>(`/projects/${id}/grants`, body)
    return data.grant
  },
  async revokeGrant(id: number, grantId: number): Promise<void> {
    await api.delete(`/projects/${id}/grants/${grantId}`)
  },
  async audit(q: AuditQuery): Promise<{ items: AuditEvent[]; next_before: number }> {
    const { data } = await api.get<{ items: AuditEvent[]; next_before: number }>('/audit', { params: clean(q as Record<string, unknown>) })
    return { items: data?.items ?? [], next_before: data?.next_before ?? 0 }
  },
  /** 导出 CSV：带登录凭据取回内容再触发下载（地址栏直接打开没有凭据）。 */
  async auditCsv(q: AuditQuery): Promise<Blob> {
    const { data } = await api.get<Blob>('/audit/export.csv', { params: clean(q as Record<string, unknown>), responseType: 'blob' })
    return data
  },
}

export function projectErrorMessage(err: unknown, fallback = '操作失败，请稍后重试'): string {
  return workErrorMessage(err, fallback)
}
