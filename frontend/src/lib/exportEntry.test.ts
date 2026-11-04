import { describe, test } from 'node:test'
import assert from 'node:assert/strict'
import {
  ARCHIVE_CONTENT_TEXT,
  ARCHIVE_EXPORT_ANCHOR,
  ARCHIVE_MCP_AUDIENCE_TEXT,
  ARCHIVE_RECONNECT_TEXT,
  archiveEntryRows,
  archiveExportLocation,
  wantsArchiveExport,
} from './exportEntry'
import { resolveProjectTab } from './projectTabs'

describe('设置页的项目归档导出入口（#306）', () => {
  test('入口卡不列已归档的项目，按名称排序，同名按编号', () => {
    const rows = archiveEntryRows([
      { id: 3, name: 'beta', slug: 'beta' },
      { id: 2, name: 'alpha', slug: 'alpha' },
      { id: 9, name: 'gone', slug: 'gone', archived_at: '2026-10-01T00:00:00Z' },
      { id: 1, name: 'alpha', slug: 'alpha-2' },
    ])
    assert.deepEqual(rows.map(r => r.id), [1, 2, 3])
  })

  test('没有名称时用 slug，再没有就用编号兜底；空列表给空数组', () => {
    const rows = archiveEntryRows([
      { id: 5, name: '   ', slug: 'only-slug' },
      { id: 6, name: '', slug: '' },
    ])
    assert.equal(rows.find(r => r.id === 5)?.name, 'only-slug')
    assert.equal(rows.find(r => r.id === 6)?.name, '项目 6')
    assert.deepEqual(archiveEntryRows([]), [])
  })

  test('跳转目标：项目页「管理 → 设置」并带上导出区块的锚点', () => {
    const loc = archiveExportLocation(42)
    assert.equal(loc.name, 'projects')
    assert.deepEqual(loc.params, { projectId: '42' })
    assert.equal(loc.hash, `#${ARCHIVE_EXPORT_ANCHOR}`)
    // 项目页据 ?tab= 解析：必须落在「管理」页签的「设置」分区，导出区块就在那里
    assert.deepEqual(resolveProjectTab(loc.query.tab), { tab: 'manage', section: 'settings' })
  })

  test('锚点与 wantsArchiveExport 互认，别的 hash 与空值都不触发滚动', () => {
    assert.equal(wantsArchiveExport(archiveExportLocation(1).hash), true)
    assert.equal(wantsArchiveExport('#other'), false)
    assert.equal(wantsArchiveExport(''), false)
    assert.equal(wantsArchiveExport(null), false)
    assert.equal(wantsArchiveExport(undefined), false)
  })

  test('说明文案讲清楚内容范围、重连要求与适用对象', () => {
    assert.match(ARCHIVE_CONTENT_TEXT, /分支会话/)
    assert.match(ARCHIVE_CONTENT_TEXT, /不含/)
    assert.match(ARCHIVE_RECONNECT_TEXT, /重新连接/)
    assert.match(ARCHIVE_RECONNECT_TEXT, /project_archive/)
    assert.match(ARCHIVE_MCP_AUDIENCE_TEXT, /同一把令牌/)
    assert.match(ARCHIVE_MCP_AUDIENCE_TEXT, /网页导出/)
  })
})
