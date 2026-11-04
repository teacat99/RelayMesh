// 设置 → 备份与导出：把「整个项目的导出」入口指给用户（#306）。
// 背景：设置里的「备份与导出」原来只有「导出配置 JSON」，而整项目归档（含各分支会话、群聊、任务、汇报、文档）的按钮
// 在「项目页 → 管理 → 设置 → 导出归档」里，用户在设置页找不到。这里放纯逻辑（不依赖 Vue / DOM），方便单测（lib/exportEntry.test.ts）。
import { projectTabQuery } from './projectTabs'

/** 项目设置页里「导出归档」区块的锚点（ProjectSettingsTab 的 id；设置页的入口卡带着它跳过去）。 */
export const ARCHIVE_EXPORT_ANCHOR = 'project-archive-export'

export interface ArchiveEntryProject {
  id: number
  name: string
  slug: string
  archived_at?: string | null
}

export interface ArchiveEntryRow {
  id: number
  name: string
  slug: string
}

/** 入口卡里列出的项目：已归档的不列，按名称排序（名称相同按编号），没有名称的用 slug / 编号兜底。 */
export function archiveEntryRows(list: readonly ArchiveEntryProject[]): ArchiveEntryRow[] {
  return list
    .filter(p => !p.archived_at)
    .map(p => ({ id: p.id, name: (p.name || '').trim() || p.slug || `项目 ${p.id}`, slug: p.slug }))
    .sort((a, b) => a.name.localeCompare(b.name, 'zh-Hans-CN') || a.id - b.id)
}

/** 去某个项目的「管理 → 设置 → 导出归档」：vue-router 的 location 对象（落在导出区块）。 */
export function archiveExportLocation(projectId: number) {
  return {
    name: 'projects',
    params: { projectId: String(projectId) },
    query: projectTabQuery('settings'),
    hash: `#${ARCHIVE_EXPORT_ANCHOR}`,
  }
}

/** 路由 hash 是不是指向导出区块（项目设置页据此滚动到它）。 */
export function wantsArchiveExport(hash: string | null | undefined): boolean {
  return (hash ?? '') === `#${ARCHIVE_EXPORT_ANCHOR}`
}

/** 导出归档里有什么、没有什么：入口卡与项目页共用同一句，避免两处说法不一致。 */
export const ARCHIVE_CONTENT_TEXT =
  '工作流（含各分支会话的汇报与你的答复）、群聊、任务、确认项、你发过的追加指令和项目文档，打成一个 zip；' +
  '不含图片原件、终端与执行日志，也不含任何密钥。每次导出都会写进审计。'

/** 授予「项目归档导出」后要告诉用户的事：客户端不会自动刷新工具列表，所以工具不会马上出现。 */
export const ARCHIVE_RECONNECT_TEXT =
  '授权之后，客户端需要重新连接 MCP（Cursor：设置 → MCP 里把 relaymesh 关掉再打开，或重新加载窗口），project_archive 工具才会出现；' +
  'Hub 的 MCP 是无状态的，不能主动通知客户端刷新。'

/** 这条路适合谁：下载要在请求头里带取得下载网址的同一把令牌，所以它面向「自己带着令牌的备份脚本」，而不是编辑器里的智能体。 */
export const ARCHIVE_MCP_AUDIENCE_TEXT =
  '下载地址要用取得它的同一把令牌访问，并且要连得上 Hub：定时备份脚本可以做到；Cursor 里的智能体通常拿不到令牌，需要备份时请直接在网页导出。'
