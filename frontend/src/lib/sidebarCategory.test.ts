// 运行：pnpm --dir frontend run test:unit
// 侧栏分类（#403，用户 #20850）的纯逻辑：路由 → 分类、搜索与列表过滤、群聊格角标、任务清单入口的窄屏概览、列表上的时间写法。
// 组件接线与样式的防线在 sidebarCategoryWiring.test.ts。
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import {
  SIDEBAR_CATEGORIES,
  capCount,
  categoryForRoute,
  compactWorkSummary,
  groupsBadge,
  matchesQuery,
  searchPlaceholder,
  visibleGroups,
  visibleProjects
} from './sidebarCategory'
import { formatSidebarTime } from './sidebarTime'

describe('侧栏分类：三格与路由对齐（#403）', () => {
  it('分类栏从左到右是 会话 / 群聊 / 项目，每格都有悬停说明', () => {
    assert.deepEqual(SIDEBAR_CATEGORIES.map(c => c.id), ['sessions', 'groups', 'projects'])
    assert.deepEqual(SIDEBAR_CATEGORIES.map(c => c.label), ['会话', '群聊', '项目'])
    for (const c of SIDEBAR_CATEGORIES) assert.ok(c.title.startsWith(c.label), `${c.id} 的说明以名字开头`)
  })

  it('群聊页 → 群聊；项目页与项目里的文档页 → 项目', () => {
    assert.equal(categoryForRoute('group'), 'groups')
    assert.equal(categoryForRoute('projects'), 'projects')
    assert.equal(categoryForRoute('project-doc'), 'projects')
  })

  it('其余页面（会话页、任务清单、设置、归档库、没有名字的路由）都归会话', () => {
    for (const name of ['home', 'work', 'settings', 'archive', 'exec', 'exec-session', '', 'unknown']) {
      assert.equal(categoryForRoute(name), 'sessions', String(name))
    }
    for (const odd of [undefined, null, Symbol('x'), 0, {}]) assert.equal(categoryForRoute(odd), 'sessions')
  })
})

describe('侧栏分类：搜索框随分类换占位文字、过滤对应的列表（#403）', () => {
  it('占位文字说明现在搜的是什么', () => {
    assert.equal(searchPlaceholder('sessions'), '搜索 Workflow / 工单...')
    assert.equal(searchPlaceholder('groups'), '搜索群聊...')
    assert.equal(searchPlaceholder('projects'), '搜索项目...')
  })

  it('matchesQuery：空查询（含只有空白）全部匹配；不分大小写；任一字段命中；空字段不炸', () => {
    assert.equal(matchesQuery('', ['x']), true)
    assert.equal(matchesQuery('   ', []), true)
    assert.equal(matchesQuery('API', ['relay api gateway']), true)
    assert.equal(matchesQuery('gateway', [undefined, null, '', 'relay api gateway']), true)
    assert.equal(matchesQuery('nope', ['a', 'b', undefined]), false)
    assert.equal(matchesQuery('nope', []), false)
  })

  it('matchesQuery：查询首尾的空白不参与匹配（输入法里多敲了个空格不该让列表变空）', () => {
    assert.equal(matchesQuery(' relay ', ['relay-mesh']), true)
  })

  const groups = Array.from({ length: 12 }, (_, i) => ({ title: `群 ${i + 1}`, archived: false, preview: i === 7 ? '讨论发布窗口' : '' }))

  it('群聊列表：不再只露 5 个，12 个群都在；保持服务端给的顺序', () => {
    const out = visibleGroups(groups, '')
    assert.equal(out.length, 12)
    assert.deepEqual(out.map(g => g.title), groups.map(g => g.title))
  })

  it('群聊列表：已归档的不列；搜索看群名与最近一条消息的预览', () => {
    const list = [...groups, { title: '老群', archived: true, preview: '' }]
    assert.equal(visibleGroups(list, '').length, 12)
    assert.equal(visibleGroups(list, '老群').length, 0, '归档的群搜也搜不到（归档库里找）')
    assert.deepEqual(visibleGroups(list, '群 3').map(g => g.title), ['群 3'])
    assert.deepEqual(visibleGroups(list, '发布窗口').map(g => g.title), ['群 8'])
  })

  const projects = [
    { name: 'RelayMesh', slug: 'relaymesh', description: '智能体协同中枢', archived_at: null },
    { name: '旧项目', slug: 'old', description: '', archived_at: '2026-01-01T00:00:00Z' },
    { name: 'Docs', slug: 'docs-site', description: undefined, archived_at: undefined }
  ]

  it('项目列表：已归档的不列；搜索看名字、标识与说明', () => {
    assert.deepEqual(visibleProjects(projects, '').map(p => p.name), ['RelayMesh', 'Docs'])
    assert.deepEqual(visibleProjects(projects, 'docs-site').map(p => p.name), ['Docs'])
    assert.deepEqual(visibleProjects(projects, '协同').map(p => p.name), ['RelayMesh'])
    assert.equal(visibleProjects(projects, '旧项目').length, 0)
  })
})

describe('侧栏分类：群聊格的角标（#403）', () => {
  it('有人点名您时「@N」优先于未读数（分类格窄，完整的「@我 N」只在群列表行里）', () => {
    assert.deepEqual(groupsBadge({ unread: 9, mentioned: 2 }), { kind: 'mentioned', text: '@2' })
    assert.deepEqual(groupsBadge({ unread: 0, mentioned: 120 }), { kind: 'mentioned', text: '@99+' })
  })

  it('没有点名时只写未读数，超过 99 写 99+', () => {
    assert.deepEqual(groupsBadge({ unread: 3, mentioned: 0 }), { kind: 'unread', text: '3' })
    assert.deepEqual(groupsBadge({ unread: 100, mentioned: 0 }), { kind: 'unread', text: '99+' })
    assert.equal(capCount(99), '99')
    assert.equal(capCount(100), '99+')
  })

  it('都没有就不画', () => {
    assert.equal(groupsBadge({ unread: 0, mentioned: 0 }), null)
  })
})

describe('任务清单入口：窄屏只留进行中的数量（#403）', () => {
  it('有进行中的写「N 进行中」，评审、验证中不抢位置', () => {
    assert.equal(compactWorkSummary({ user_review: 2, doing: 3, review: 4, todo: 5 }), '3 进行中')
  })

  it('没有进行中就退一步：评审 → 验证中 → 待办', () => {
    assert.equal(compactWorkSummary({ user_review: 1, doing: 0, review: 2 }), '1 评审')
    assert.equal(compactWorkSummary({ doing: 0, review: 2, todo: 9 }), '2 验证中')
    assert.equal(compactWorkSummary({ todo: 4 }), '4 待办')
  })

  it('什么都没有（或还没取到）就是空串，入口只剩名字', () => {
    assert.equal(compactWorkSummary({}), '')
    assert.equal(compactWorkSummary(null), '')
    assert.equal(compactWorkSummary(undefined), '')
  })
})

describe('侧栏列表上的时间写法（会话卡与群聊行共用）', () => {
  const now = '2026-12-08T12:00:00'

  it('今天只写时分；今年写月日 + 时分；更早写年月日', () => {
    assert.equal(formatSidebarTime('2026-12-08T09:05:00', now), '09:05')
    assert.equal(formatSidebarTime('2026-03-02T23:10:00', now), '03-02 23:10')
    assert.equal(formatSidebarTime('2025-12-31T23:59:00', now), '2025-12-31')
  })

  it('空、解析不了都不画', () => {
    assert.equal(formatSidebarTime('', now), '')
    assert.equal(formatSidebarTime(undefined, now), '')
    assert.equal(formatSidebarTime(null, now), '')
    assert.equal(formatSidebarTime('不是时间', now), '')
  })
})
