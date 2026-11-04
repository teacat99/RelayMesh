import { describe, test } from 'node:test'
import assert from 'node:assert/strict'
import type { AuditEvent } from '../api/projects'
import type { MCPCredential } from '../api/client'
import {
  archiveCountsText,
  backupCredentialRows,
  exportDoneText,
  exportHistoryRows,
  parseLastProject,
  pickDefaultProject,
} from './archiveExport'

const NOW = Date.parse('2026-11-04T08:00:00Z')

function ev(over: Partial<AuditEvent> & { id: number }): AuditEvent {
  return {
    at: '2026-11-04T07:58:00Z',
    actor_kind: 'user',
    actor_ref: 'u1',
    action: 'project.export',
    result: 'allow',
    project_id: 1,
    ...over,
  }
}

function cred(over: Partial<MCPCredential> & { id: number; name: string }): MCPCredential {
  return {
    token: '',
    host_name: '',
    is_active: true,
    permissions: { archive: true } as MCPCredential['permissions'],
    note: '',
    created_at: '2026-11-01T00:00:00Z',
    updated_at: '2026-11-01T00:00:00Z',
    archive_projects: [1],
    ...over,
  }
}

const nameOf = (id: number | undefined) => (id === 1 ? 'alpha' : id === 2 ? 'beta' : `项目 ${id}`)

describe('导出中心：默认项目与记忆（#306）', () => {
  const rows = [
    { id: 4, name: 'a', slug: 'a' },
    { id: 7, name: 'b', slug: 'b' },
  ]

  test('上次导出的项目还在列表里就选它，否则选第一个，没有项目是 null', () => {
    assert.equal(pickDefaultProject(rows, 7), 7)
    assert.equal(pickDefaultProject(rows, 99), 4)
    assert.equal(pickDefaultProject(rows, null), 4)
    assert.equal(pickDefaultProject(rows, undefined), 4)
    assert.equal(pickDefaultProject([], 7), null)
  })

  test('取回的记忆值只有正整数才算数', () => {
    assert.equal(parseLastProject('12'), 12)
    assert.equal(parseLastProject(null), null)
    assert.equal(parseLastProject(''), null)
    assert.equal(parseLastProject('0'), null)
    assert.equal(parseLastProject('-3'), null)
    assert.equal(parseLastProject('1.5'), null)
    assert.equal(parseLastProject('abc'), null)
  })

  test('导出完成的提示带文件名和大小', () => {
    const text = exportDoneText('project-1-archive.zip', 2048)
    assert.ok(text.includes('project-1-archive.zip'))
    assert.ok(text.startsWith('归档已导出（'))
  })
})

describe('导出中心：清单条数的一句话（#306）', () => {
  test('只写非 0 的类别，顺序固定', () => {
    assert.equal(
      archiveCountsText({ docs: 2, sessions: 41, workflows: 3, groups: 0, tasks: 5 }),
      '3 个工作流 · 41 轮会话 · 5 个任务 · 2 篇文档',
    )
  })

  test('不是对象、数组、全 0 都返回空串，非数字的值被忽略', () => {
    assert.equal(archiveCountsText(undefined), '')
    assert.equal(archiveCountsText(null), '')
    assert.equal(archiveCountsText('x'), '')
    assert.equal(archiveCountsText([1, 2]), '')
    assert.equal(archiveCountsText({ workflows: 0, sessions: 0 }), '')
    assert.equal(archiveCountsText({ workflows: '3', sessions: NaN }), '')
  })
})

describe('导出中心：最近的导出记录（#306）', () => {
  test('只取 project.export，按时间从新到旧；时间相同按编号大的在前', () => {
    const rows = exportHistoryRows(
      [
        ev({ id: 1, at: '2026-11-04T07:00:00Z' }),
        ev({ id: 2, at: '2026-11-04T07:30:00Z' }),
        ev({ id: 3, at: '2026-11-04T07:30:00Z' }),
        ev({ id: 4, action: 'archive.grant', at: '2026-11-04T07:59:00Z' }),
      ],
      nameOf,
      NOW,
    )
    assert.deepEqual(rows.map(r => r.id), [3, 2, 1])
    assert.equal(rows[0].project, 'alpha')
    assert.equal(rows[0].atText, '30 分钟前')
  })

  test('没有 via 的旧记录算网页导出；detail.via=mcp 是令牌导出', () => {
    const rows = exportHistoryRows(
      [
        ev({ id: 1, detail: JSON.stringify({ complete: true, bytes: 1000 }) }),
        ev({ id: 2, at: '2026-11-04T07:59:00Z', detail: JSON.stringify({ via: 'mcp', complete: true, bytes: 1000 }) }),
        ev({ id: 3, at: '2026-11-04T07:50:00Z' }),
      ],
      nameOf,
      NOW,
    )
    assert.equal(rows.find(r => r.id === 1)?.viaText, '网页')
    assert.equal(rows.find(r => r.id === 2)?.viaText, '令牌')
    assert.equal(rows.find(r => r.id === 3)?.viaText, '网页')
    assert.equal(rows.find(r => r.id === 3)?.ok, true)
  })

  test('成功带大小与各类条数；中途断掉的写「未完成」且不显示条数；被拒绝写「被拒绝」并带原因代码', () => {
    const rows = exportHistoryRows(
      [
        ev({
          id: 1,
          at: '2026-11-04T07:50:00Z',
          detail: JSON.stringify({ complete: true, bytes: 5 * 1024 * 1024, counts: { workflows: 2, sessions: 10, docs: 1 } }),
        }),
        ev({
          id: 2,
          at: '2026-11-04T07:40:00Z',
          detail: JSON.stringify({ complete: false, bytes: 1024, counts: { workflows: 2 }, error: 'x' }),
        }),
        ev({
          id: 3,
          at: '2026-11-04T07:30:00Z',
          result: 'deny',
          project_id: 2,
          detail: JSON.stringify({ via: 'mcp', code: 'project_not_allowed' }),
        }),
      ],
      nameOf,
      NOW,
    )
    const ok = rows.find(r => r.id === 1)!
    assert.equal(ok.ok, true)
    assert.equal(ok.resultText, '成功')
    assert.ok(ok.sizeText.length > 0)
    assert.equal(ok.countsText, '2 个工作流 · 10 轮会话 · 1 篇文档')

    const broken = rows.find(r => r.id === 2)!
    assert.equal(broken.ok, false)
    assert.equal(broken.resultText, '未完成')
    assert.equal(broken.countsText, '')

    const denied = rows.find(r => r.id === 3)!
    assert.equal(denied.ok, false)
    assert.equal(denied.resultText, '被拒绝')
    assert.equal(denied.code, 'project_not_allowed')
    assert.equal(denied.project, 'beta')
    assert.equal(denied.sizeText, '')
  })

  test('detail 不是合法 JSON 也不会出错；条数上限默认 8', () => {
    const many = Array.from({ length: 12 }, (_, i) =>
      ev({ id: i + 1, at: `2026-11-04T07:${String(10 + i).padStart(2, '0')}:00Z`, detail: i === 0 ? '{坏的' : undefined }),
    )
    const rows = exportHistoryRows(many, nameOf, NOW)
    assert.equal(rows.length, 8)
    assert.equal(rows[0].id, 12)
    assert.doesNotThrow(() => exportHistoryRows([ev({ id: 1, detail: '{坏的' })], nameOf, NOW))
  })
})

describe('导出中心：带归档权限的令牌概览（#306）', () => {
  test('只列带归档权限位的令牌，按名称排序', () => {
    const rows = backupCredentialRows(
      [
        cred({ id: 3, name: 'zeta' }),
        cred({ id: 2, name: 'no-archive', permissions: { archive: false } as MCPCredential['permissions'] }),
        cred({ id: 1, name: 'alpha' }),
      ],
      nameOf,
      NOW,
    )
    assert.deepEqual(rows.map(r => r.id), [1, 3])
  })

  test('配置没问题时 problems 为空；带上次使用时间与范围摘要', () => {
    const [row] = backupCredentialRows(
      [cred({ id: 1, name: 'bk', last_used_at: '2026-11-04T07:00:00Z', archive_projects: [1] })],
      nameOf,
      NOW,
    )
    assert.deepEqual(row.problems, [])
    assert.equal(row.lastUsedText, '1 小时前')
    assert.ok(row.scope.includes('alpha'))
  })

  test('从未使用、停用、过期、没选项目、令牌太弱、OAuth、能力 URL 都会列出原因', () => {
    const [row] = backupCredentialRows(
      [
        cred({
          id: 1,
          name: 'bad',
          is_active: false,
          expires_at: '2026-11-01T00:00:00Z',
          archive_projects: [],
          token_weakness: '太短',
          oauth: { client_name: 'x' } as unknown as MCPCredential['oauth'],
          capability: true,
        }),
      ],
      nameOf,
      NOW,
    )
    assert.equal(row.lastUsedText, '从未使用')
    assert.deepEqual(row.problems, [
      '已停用',
      '已过期',
      '没有勾选允许导出的项目',
      '令牌强度不足，需要重新生成',
      'OAuth 授权的凭据不能做归档导出',
      '能力 URL 凭据不能做归档导出',
    ])
  })

  test('还没到期的不算过期', () => {
    const [row] = backupCredentialRows([cred({ id: 1, name: 'ok', expires_at: '2026-12-01T00:00:00Z' })], nameOf, NOW)
    assert.deepEqual(row.problems, [])
  })
})
