import { test, describe } from 'node:test'
import assert from 'node:assert/strict'
import {
  DEFAULT_MANAGE_SECTION,
  DEFAULT_PROJECT_TAB,
  highlightedTab,
  isManageSection,
  MANAGE_SECTIONS,
  moveManageSection,
  PROJECT_TABS,
  projectTabQuery,
  resolveProjectTab,
} from './projectTabs'

describe('PROJECT_TABS（#291：三个概览页签在前，原有三个在后）', () => {
  test('六个页签，顺序固定：会话 / 群聊 / 任务 / 知识库 / 模块 / 管理', () => {
    assert.deepEqual(PROJECT_TABS.map(t => t.id), ['sessions', 'groups', 'tasks', 'kb', 'modules', 'manage'])
    assert.deepEqual(PROJECT_TABS.map(t => t.label), ['会话', '群聊', '任务', '知识库', '模块', '管理'])
  })

  test('默认页签是第一个（会话），知识库不再是默认', () => {
    assert.equal(DEFAULT_PROJECT_TAB, PROJECT_TABS[0].id)
    assert.notEqual(DEFAULT_PROJECT_TAB, 'kb')
  })

  test('手机一行放得下六个页签：标签最长 3 个字', () => {
    for (const t of PROJECT_TABS) assert.ok([...t.label].length <= 3, t.label)
  })
})

describe('resolveProjectTab（?tab= → 页签 + 管理分区；带明确取值的旧链接一个都不能断）', () => {
  test('没有 tab / 认不得的取值 → 默认页签（会话）', () => {
    for (const raw of [undefined, null, '', 'nope', 42, {}]) {
      assert.deepEqual(resolveProjectTab(raw), { tab: 'sessions', section: DEFAULT_MANAGE_SECTION })
    }
  })

  test('三个概览页签与知识库都认得自己的取值', () => {
    for (const t of ['sessions', 'groups', 'tasks', 'kb'] as const) {
      assert.deepEqual(resolveProjectTab(t), { tab: t, section: DEFAULT_MANAGE_SECTION })
    }
  })

  test('模块与单个模块页都落在「模块」', () => {
    assert.equal(resolveProjectTab('modules').tab, 'modules')
    assert.equal(resolveProjectTab('module').tab, 'module')
  })

  test('设置 / 迁移 / 授权 / 审计 四个旧取值统归「管理」，并指明分区', () => {
    for (const s of ['settings', 'migration', 'grants', 'audit'] as const) {
      assert.deepEqual(resolveProjectTab(s), { tab: 'manage', section: s })
    }
  })

  test('手输的 manage 落在默认分区（设置）', () => {
    assert.deepEqual(resolveProjectTab('manage'), { tab: 'manage', section: 'settings' })
  })

  test('同名参数出现多次时（数组）取第一个', () => {
    assert.deepEqual(resolveProjectTab(['audit', 'kb']), { tab: 'manage', section: 'audit' })
    assert.deepEqual(resolveProjectTab(['tasks', 'kb']), { tab: 'tasks', section: 'settings' })
    assert.deepEqual(resolveProjectTab([]), { tab: 'sessions', section: 'settings' })
  })
})

describe('highlightedTab（单个模块页归在「模块」下）', () => {
  test('module → modules，其余原样', () => {
    assert.equal(highlightedTab('module'), 'modules')
    for (const t of PROJECT_TABS) assert.equal(highlightedTab(t.id), t.id)
  })
})

describe('projectTabQuery（去某个页签时地址里的 query）', () => {
  test('默认页签不写 tab', () => {
    assert.deepEqual(projectTabQuery('sessions'), {})
  })

  test('知识库要明确写 tab=kb（它不再是默认）', () => {
    assert.deepEqual(projectTabQuery('kb'), { tab: 'kb' })
  })

  test('其余页签与管理分区写自己的取值', () => {
    for (const t of ['groups', 'tasks', 'modules', 'manage', 'settings', 'migration', 'grants', 'audit'] as const) {
      assert.deepEqual(projectTabQuery(t), { tab: t })
    }
  })

  test('单个模块页带上 m=<路径>；别的页签忽略路径', () => {
    assert.deepEqual(projectTabQuery('module', '终端/历史日志'), { tab: 'module', m: '终端/历史日志' })
    assert.deepEqual(projectTabQuery('module'), { tab: 'module' })
    assert.deepEqual(projectTabQuery('kb', 'x'), { tab: 'kb' })
  })

  test('写出去的 query 再解析回来是同一个页签（往返一致）', () => {
    for (const t of PROJECT_TABS) {
      assert.equal(resolveProjectTab(projectTabQuery(t.id).tab).tab, t.id)
    }
    for (const s of MANAGE_SECTIONS) {
      assert.deepEqual(resolveProjectTab(projectTabQuery(s.id).tab), { tab: 'manage', section: s.id })
    }
  })
})

describe('isManageSection', () => {
  test('只认四个分区', () => {
    assert.deepEqual(MANAGE_SECTIONS.map(s => s.id), ['settings', 'migration', 'grants', 'audit'])
    assert.equal(isManageSection('grants'), true)
    assert.equal(isManageSection('kb'), false)
    assert.equal(isManageSection(undefined), false)
  })
})

describe('moveManageSection（键盘在分区间移动）', () => {
  test('上 / 左往前，下 / 右往后，到头不循环', () => {
    assert.equal(moveManageSection('migration', 'ArrowDown'), 'grants')
    assert.equal(moveManageSection('migration', 'ArrowRight'), 'grants')
    assert.equal(moveManageSection('migration', 'ArrowUp'), 'settings')
    assert.equal(moveManageSection('migration', 'ArrowLeft'), 'settings')
    assert.equal(moveManageSection('settings', 'ArrowUp'), 'settings')
    assert.equal(moveManageSection('audit', 'ArrowDown'), 'audit')
  })

  test('Home / End 跳首尾；别的键不管', () => {
    assert.equal(moveManageSection('grants', 'Home'), 'settings')
    assert.equal(moveManageSection('grants', 'End'), 'audit')
    assert.equal(moveManageSection('grants', 'Enter'), null)
    assert.equal(moveManageSection('grants', 'a'), null)
  })
})
