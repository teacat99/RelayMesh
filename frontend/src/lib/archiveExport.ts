// 设置 → 备份与导出里「项目归档导出」导出中心的纯逻辑（#306）：默认选哪个项目、导出完成的提示、最近的导出记录、
// 带「项目归档导出」权限的令牌概览。不依赖 Vue / DOM，方便单测（lib/archiveExport.test.ts）。
import type { AuditEvent } from '../api/projects'
import type { MCPCredential } from '../api/client'
import { archiveScopeSummary } from './credentialPolicy'
import { relativeTime } from './terminal/format'
import { archiveProgressText } from './projectArchive'
import type { ArchiveEntryRow } from './exportEntry'

/** 浏览器里记住「上次在设置里导出的是哪个项目」的键。 */
export const ARCHIVE_LAST_PROJECT_KEY = 'relaymesh_archive_last_project'

/** 默认选中的项目：上次导出过的（还在列表里）优先，否则列表第一个；没有项目返回 null。 */
export function pickDefaultProject(rows: readonly ArchiveEntryRow[], lastId: number | null | undefined): number | null {
  if (rows.length === 0) return null
  if (lastId && rows.some(r => r.id === lastId)) return lastId
  return rows[0].id
}

/** 从 localStorage 取回的字符串变成项目编号；不是正整数一律当没有。 */
export function parseLastProject(raw: string | null | undefined): number | null {
  if (!raw) return null
  const n = Number(raw)
  return Number.isInteger(n) && n > 0 ? n : null
}

/** 导出完成后的一句话：文件名与大小。 */
export function exportDoneText(filename: string, bytes: number): string {
  return `归档已导出（${archiveProgressText(bytes)}）：${filename}`
}

export interface ExportHistoryRow {
  id: number
  /** 「3 分钟前」之类；完整时间放在 title 里 */
  atText: string
  at: string
  project: string
  /** 网页（登录的人点的）还是令牌（MCP 脚本 / 智能体） */
  viaText: '网页' | '令牌'
  ok: boolean
  resultText: string
  /** 包的大小（成功或中断的导出才有）；没有就是空串 */
  sizeText: string
  /** 包里各类记录的条数，导出前后核对用：「3 个工作流 · 41 轮会话 …」；没有就是空串 */
  countsText: string
  /** 被拒绝时服务端记下的原因代码（给 title 看，不翻译） */
  code: string
}

/** 清单里各类记录条数 → 一句话（只写非 0 的；顺序固定）。不是对象或没有任何非 0 项返回空串。 */
export function archiveCountsText(counts: unknown): string {
  if (!counts || typeof counts !== 'object' || Array.isArray(counts)) return ''
  const c = counts as Record<string, unknown>
  const parts: [string, string][] = [
    ['workflows', '个工作流'],
    ['sessions', '轮会话'],
    ['groups', '个群'],
    ['group_messages', '条群消息'],
    ['tasks', '个任务'],
    ['confirms', '个确认项'],
    ['inbox', '条追加'],
    ['docs', '篇文档'],
  ]
  const out: string[] = []
  for (const [key, unit] of parts) {
    const n = c[key]
    if (typeof n === 'number' && Number.isFinite(n) && n > 0) out.push(`${n} ${unit}`)
  }
  return out.join(' · ')
}

function parseDetail(detail: string | undefined): Record<string, unknown> {
  if (!detail) return {}
  try {
    const v: unknown = JSON.parse(detail)
    return v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : {}
  } catch {
    return {}
  }
}

/**
 * 最近的导出记录：只取 project.export 审计，按时间从新到旧；没有 detail.via 的旧记录都是网页导出。
 * 被拒绝（result=deny）的也列出来，标明「被拒绝」，这样「令牌导出被拦」能在这里直接看到。
 */
export function exportHistoryRows(
  events: readonly AuditEvent[],
  nameOf: (projectId: number | undefined) => string,
  nowMs: number = Date.now(),
  limit = 8,
): ExportHistoryRow[] {
  return events
    .filter(e => e.action === 'project.export')
    .slice()
    .sort((a, b) => Date.parse(b.at) - Date.parse(a.at) || b.id - a.id)
    .slice(0, limit)
    .map(e => {
      const d = parseDetail(e.detail)
      const denied = e.result === 'deny'
      // 旧记录没有 complete 字段：放行的当作成功；有字段且为 false 是中途断了的导出（包不完整）
      const complete = d.complete !== false
      const ok = e.result === 'allow' && complete
      const bytes = typeof d.bytes === 'number' && d.bytes > 0 ? d.bytes : 0
      return {
        id: e.id,
        at: e.at,
        atText: relativeTime(e.at, nowMs),
        project: nameOf(e.project_id),
        viaText: d.via === 'mcp' ? '令牌' : '网页',
        ok,
        resultText: ok ? '成功' : denied ? '被拒绝' : '未完成',
        sizeText: bytes > 0 ? archiveProgressText(bytes) : '',
        countsText: ok ? archiveCountsText(d.counts) : '',
        code: denied && typeof d.code === 'string' ? d.code : '',
      }
    })
}

export interface BackupCredentialRow {
  id: number
  name: string
  /** 「归档导出：1 个项目（名称）」 */
  scope: string
  lastUsedText: string
  /** 现在为什么用不了；空数组表示配置上没有问题 */
  problems: string[]
}

/** 带「项目归档导出」权限的令牌概览：每把一行，附带它此刻为什么可能用不了。 */
export function backupCredentialRows(
  creds: readonly MCPCredential[],
  nameOf: (projectId: number) => string,
  nowMs: number = Date.now(),
): BackupCredentialRow[] {
  return creds
    .filter(c => !!c.permissions?.archive)
    .map(c => {
      const problems: string[] = []
      if (!c.is_active) problems.push('已停用')
      if (c.expires_at && Date.parse(c.expires_at) <= nowMs) problems.push('已过期')
      if ((c.archive_projects ?? []).length === 0) problems.push('没有勾选允许导出的项目')
      if (c.token_weakness) problems.push('令牌强度不足，需要重新生成')
      if (c.oauth) problems.push('OAuth 授权的凭据不能做归档导出')
      if (c.capability) problems.push('能力 URL 凭据不能做归档导出')
      return {
        id: c.id,
        name: c.name,
        scope: archiveScopeSummary(c, nameOf),
        lastUsedText: c.last_used_at ? relativeTime(c.last_used_at, nowMs) : '从未使用',
        problems,
      }
    })
    .sort((a, b) => a.name.localeCompare(b.name, 'zh-Hans-CN') || a.id - b.id)
}
