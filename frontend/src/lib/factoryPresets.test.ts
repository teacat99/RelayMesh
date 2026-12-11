// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import { FACTORY_PLAN_FIRST_TEXT } from './factoryPresets'
import {
  SCOPE_NAMES,
  emptyVersions,
  entrySignature,
  keyOf,
  reconcile,
  resolveConflicts,
  type PresetVersions,
  type ScopeItem,
  type ScopeLists,
} from './presetVersions'

// 出厂「实施规范」改文案（#374）：旧文案是 1:1 的闸门「汇报后等待二次确认」，新文案是异步里的方案卡。
// 改出厂文案会触发版本留存的三方比较：没改过旧文案的自动换新（旧版留存），改过的由用户选，绝不覆盖。
const OLD_TEXT = '应先阐述对当前问题的理解，不修改代码，汇报后等待二次确认。'
const NOW = '2026-12-05T00:00:00.000Z'

// 与 stores/settings.ts 里出厂条目同形状：通用预设 qp-3（与 qp-5 互斥）、快捷回复预设 qp-on-3（与 qp-on-5 互斥）。
const plan = (id: string, content: string, mutexTarget: string): ScopeItem => ({
  id,
  title: '实施规范',
  content,
  allowAppend: true,
  appendTitle: '实施规范',
  isAppendActive: false,
  isMutex: true,
  mutexTargets: [mutexTarget],
})
const lists = (content: string): ScopeLists => ({
  phase: [],
  'status:online': [plan('qp-on-3', content, 'qp-on-5')],
  general: [plan('qp-3', content, 'qp-5')],
})
// 用户当初采用的是旧出厂文案：基线是旧文案的签名。
const baselineOf = (content: string): PresetVersions => ({
  ...emptyVersions(),
  baseline: {
    [keyOf('general', 'qp-3')]: entrySignature('general', plan('qp-3', content, 'qp-5')),
    [keyOf('status:online', 'qp-on-3')]: entrySignature('status:online', plan('qp-on-3', content, 'qp-on-5')),
  },
})

describe('新的出厂文案', () => {
  it('说的是异步里的做法（方案卡），不再是 1:1 的「等待二次确认」', () => {
    for (const must of ['先阐述', '不修改代码', 'async_ask', 'kind=plan', '等待批准']) assert.ok(FACTORY_PLAN_FIRST_TEXT.includes(must), `应写明 ${must}`)
    assert.ok(!FACTORY_PLAN_FIRST_TEXT.includes('二次确认'))
    assert.notEqual(FACTORY_PLAN_FIRST_TEXT, OLD_TEXT)
    assert.ok(FACTORY_PLAN_FIRST_TEXT.length < 120, '预设正文应简短')
  })

  it('快捷回复预设的显示名就是「快捷回复预设」（存储键 status:online 不动）', () => {
    assert.equal(SCOPE_NAMES['status:online'], '快捷回复预设')
    assert.equal(keyOf('status:online', 'qp-on-3'), 'status:online|qp-on-3')
  })
})

describe('三方比较（presetVersions）', () => {
  it('用户没改过旧文案：两条都自动换成新文案，旧版进「版本留存」（原因：自动更新）', () => {
    const r = reconcile({ shipped: lists(FACTORY_PLAN_FIRST_TEXT), mine: lists(OLD_TEXT), versions: baselineOf(OLD_TEXT), now: NOW })
    assert.equal(r.upgraded, 2)
    assert.deepEqual(r.conflicts, [])
    assert.equal(r.lists.general[0].content, FACTORY_PLAN_FIRST_TEXT)
    assert.equal(r.lists['status:online'][0].content, FACTORY_PLAN_FIRST_TEXT)
    const arch = [...r.versions.archive].sort((a, b) => a.scope.localeCompare(b.scope))
    assert.deepEqual(
      arch.map(a => [a.scope, a.originId, a.kind, a.reason, a.payload.content]),
      [
        ['general', 'qp-3', 'old', 'auto-upgrade', OLD_TEXT],
        ['status:online', 'qp-on-3', 'old', 'auto-upgrade', OLD_TEXT],
      ],
    )
    // 基线对齐到新文案，再对一次账什么都不会变（不会来回换）
    const again = reconcile({ shipped: lists(FACTORY_PLAN_FIRST_TEXT), mine: r.lists, versions: r.versions, now: NOW })
    assert.equal(again.changed, false)
    assert.equal(again.upgraded, 0)
  })

  it('其余字段（互斥、可追加）不受影响，用户在输入区勾选的「追加」状态也保留', () => {
    const mine = lists(OLD_TEXT)
    mine.general[0].isAppendActive = true
    const r = reconcile({ shipped: lists(FACTORY_PLAN_FIRST_TEXT), mine, versions: baselineOf(OLD_TEXT), now: NOW })
    const it3 = r.lists.general[0]
    assert.deepEqual([it3.allowAppend, it3.isMutex, it3.mutexTargets, it3.isAppendActive], [true, true, ['qp-5'], true])
  })

  it('用户改过这两条：不覆盖，弹出对比让他选（均保留 / 使用最新 / 使用旧版）', () => {
    const MINE = '我自己改过的实施规范：先出方案再动手'
    const r = reconcile({ shipped: lists(FACTORY_PLAN_FIRST_TEXT), mine: lists(MINE), versions: baselineOf(OLD_TEXT), now: NOW })
    assert.equal(r.upgraded, 0)
    assert.equal(r.conflicts.length, 2)
    assert.equal(r.lists.general[0].content, MINE, '用户的内容原样保留')
    assert.equal(r.lists['status:online'][0].content, MINE)
    assert.deepEqual(r.conflicts.map(c => c.key).sort(), [keyOf('general', 'qp-3'), keyOf('status:online', 'qp-on-3')].sort())
    for (const c of r.conflicts) assert.deepEqual([c.mineText, c.latestText], [MINE, FACTORY_PLAN_FIRST_TEXT])
    assert.deepEqual(r.versions.archive, [], '没选之前不动留存区')

    // 选「使用最新」：换成新文案、用户的版本留存（原因：使用最新）；选「均保留」：另存一条带（新版）的
    const decisions = { [keyOf('general', 'qp-3')]: 'latest' as const, [keyOf('status:online', 'qp-on-3')]: 'both' as const }
    const done = resolveConflicts({ lists: r.lists, versions: r.versions, conflicts: r.conflicts, decisions, now: NOW })
    assert.equal(done.resolved, 2)
    assert.equal(done.lists.general[0].content, FACTORY_PLAN_FIRST_TEXT)
    assert.deepEqual(
      done.versions.archive.map(a => [a.scope, a.originId, a.kind, a.reason, a.payload.content]),
      [['general', 'qp-3', 'old', 'use-latest', MINE]],
    )
    assert.equal(done.lists['status:online'][0].content, MINE, '均保留：用户的不动')
    const copy = done.lists['status:online'].find(i => i.id === 'qp-on-3-new')
    assert.ok(copy && copy.content === FACTORY_PLAN_FIRST_TEXT && String(copy.title).endsWith('（新版）'), '均保留：最新版另存为一条')
  })

  it('新用户（没有基线）：不弹框，当前内容就是他的选择，基线记成新文案', () => {
    const r = reconcile({ shipped: lists(FACTORY_PLAN_FIRST_TEXT), mine: lists(FACTORY_PLAN_FIRST_TEXT), versions: undefined, now: NOW })
    assert.deepEqual(r.conflicts, [])
    assert.equal(r.upgraded, 0)
    assert.equal(r.versions.baseline[keyOf('general', 'qp-3')], entrySignature('general', plan('qp-3', FACTORY_PLAN_FIRST_TEXT, 'qp-5')))
  })
})

describe('接线（源码）', () => {
  function srcDir(): string {
    for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
      if (existsSync(join(base, 'lib', 'factoryPresets.test.ts'))) return base
    }
    throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
  }
  const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

  it('出厂的两条「实施规范」都用同一个常量，源码里没有留着旧句子', () => {
    const src = read('stores/settings.ts')
    assert.match(src, /import \{ FACTORY_PLAN_FIRST_TEXT \} from '@\/lib\/factoryPresets'/)
    assert.match(src, /\{ id: 'qp-3', title: '实施规范', content: FACTORY_PLAN_FIRST_TEXT, allowAppend: true,/)
    assert.match(src, /\{ id: 'qp-on-3', title: '实施规范', content: FACTORY_PLAN_FIRST_TEXT, allowAppend: true,/)
    assert.ok(!src.includes('二次确认'))
  })

  it('编辑弹框的示例文字也跟上，不再教人写「等待二次确认」', () => {
    const src = read('components/feedback/QuickPresetEditDialog.vue')
    assert.ok(!src.includes('二次确认'))
    assert.ok(src.includes('async_ask') && src.includes('kind=plan'))
  })
})
