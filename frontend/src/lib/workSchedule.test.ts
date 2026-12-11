import { test, describe } from 'node:test'
import assert from 'node:assert/strict'
import {
  SCHEDULE_BLOCKER_MAX,
  blockerStates,
  blockersToText,
  checkSchedule,
  dueLeftLabel,
  emptyScheduleDraft,
  formatScheduleTime,
  hasSchedule,
  isoToLocalInput,
  localInputToIso,
  parseBlockerInput,
  scheduleBadges,
  scheduleDraftOf,
} from './workSchedule'
import type { WorkItem } from './workItems'

const MIN = 60 * 1000
const HOUR = 60 * MIN
const DAY = 24 * HOUR
// 固定的「现在」：本机时区的 2026-11-10 12:00，测试在任何时区下都一样
const NOW = new Date(2026, 10, 10, 12, 0, 0).getTime()

function item(over: Partial<WorkItem> = {}): WorkItem {
  return {
    id: 1,
    workflow_id: 'wf',
    seq: 1,
    title: '任务',
    kind: 'feature',
    labels: [],
    state: 'todo',
    progress: '',
    conclusion: '',
    refs: [],
    created_at: '2026-11-01T00:00:00Z',
    updated_at: '2026-11-01T00:00:00Z',
    ...over,
  } as unknown as WorkItem
}

const at = (ms: number) => new Date(ms).toISOString()

describe('时间输入框与 RFC3339 互转', () => {
  test('往返不丢：本机时区的 datetime-local ↔ UTC', () => {
    const iso = new Date(2026, 10, 12, 18, 30).toISOString()
    assert.equal(isoToLocalInput(iso), '2026-11-12T18:30')
    assert.equal(localInputToIso('2026-11-12T18:30'), iso)
    assert.equal(localInputToIso(isoToLocalInput(iso)), iso)
  })
  test('空与无效都是空串，不抛错', () => {
    for (const v of ['', '   ', '不是时间', undefined, null]) {
      assert.equal(isoToLocalInput(v as string), '')
    }
    assert.equal(localInputToIso(''), '')
    assert.equal(localInputToIso('下周五'), '')
  })
  test('清单里的时间：同一年省略年份', () => {
    assert.equal(formatScheduleTime(new Date(2026, 10, 12, 9, 5).toISOString(), NOW), '11-12 09:05')
    assert.equal(formatScheduleTime(new Date(2027, 0, 3, 18, 0).toISOString(), NOW), '2027-01-03 18:00')
    assert.equal(formatScheduleTime(undefined, NOW), '')
  })
})

describe('距截止的说法与追踪行一致', () => {
  const cases: [number, string][] = [
    [-30 * 1000, '刚逾期'],
    [-MIN, '已逾期 1 分钟'],
    [-3 * HOUR - 1000, '已逾期 3 小时'],
    [-50 * HOUR, '已逾期 2 天'],
    [0, '即将到期'],
    [59 * 1000, '即将到期'],
    [MIN, '还剩 1 分钟'],
    [5 * HOUR + 20 * MIN, '还剩 5 小时'],
    [26 * HOUR, '还剩 1 天'],
  ]
  for (const [left, want] of cases) {
    test(`${left} ms → ${want}`, () => assert.equal(dueLeftLabel(left), want))
  }
})

describe('前置清单', () => {
  test('# / 数字 / Q / q 都认，规整并去重，保持输入顺序', () => {
    const p = parseBlockerInput('#12 Q23, 12 q23、#7；#12')
    assert.deepEqual(p.refs, ['#12', 'Q23', '#7'])
    assert.deepEqual(p.invalid, [])
    assert.equal(p.tooMany, false)
  })
  test('看不懂的片段单独列出，不丢进 refs', () => {
    const p = parseBlockerInput('#0 Q0 abc #3 #Q4 12a')
    assert.deepEqual(p.refs, ['#3'])
    assert.deepEqual(p.invalid, ['#0', 'Q0', 'abc', '#Q4', '12a'])
  })
  test('超过上限给出 tooMany', () => {
    const many = Array.from({ length: SCHEDULE_BLOCKER_MAX + 1 }, (_, i) => `#${i + 1}`).join(' ')
    assert.equal(parseBlockerInput(many).tooMany, true)
    assert.equal(parseBlockerInput(many.split(' ').slice(0, SCHEDULE_BLOCKER_MAX).join(' ')).tooMany, false)
  })
  test('空输入 = 没有前置', () => {
    assert.deepEqual(parseBlockerInput('  ，、 ').refs, [])
    assert.equal(blockersToText(undefined), '')
    assert.equal(blockersToText(['#1', 'Q2']), '#1 Q2')
  })
})

describe('表单草稿 → 要提交的字段', () => {
  test('新建：只带设了值的字段', () => {
    const r = checkSchedule({ due: '2026-11-12T18:00', notBefore: '', blockers: '12, q3', resumeWhen: '' })
    assert.equal(r.error, '')
    assert.equal(r.changed, true)
    assert.deepEqual(r.patch, { due_at: localInputToIso('2026-11-12T18:00'), blocked_by: ['#12', 'Q3'] })
    assert.deepEqual(checkSchedule(emptyScheduleDraft()).patch, {})
    assert.equal(checkSchedule(emptyScheduleDraft()).changed, false)
  })
  test('挡住服务端也会拒绝的写法', () => {
    assert.match(checkSchedule({ due: '2026-11-12T18:00', notBefore: '2026-11-13T09:00', blockers: '', resumeWhen: '' }).error, /不早于.*不能晚于截止/)
    assert.match(checkSchedule({ due: '', notBefore: '', blockers: '#3 周五', resumeWhen: '' }).error, /看不懂的前置：周五/)
    assert.match(checkSchedule({ due: '', notBefore: '', blockers: '#5', resumeWhen: '' }, null, 5).error, /不能等自己/)
    const many = Array.from({ length: SCHEDULE_BLOCKER_MAX + 1 }, (_, i) => `#${i + 2}`).join(' ')
    assert.match(checkSchedule({ due: '', notBefore: '', blockers: many, resumeWhen: '' }, null, 1).error, /最多 10 个/)
    assert.match(checkSchedule({ due: 'abc', notBefore: '', blockers: '', resumeWhen: '' }).error, /截止时间的格式不对/)
  })
  test('编辑：没动的字段不进 patch，精确到秒的时间不被悄悄改写', () => {
    const base = { due_at: new Date(2026, 10, 12, 23, 59, 59).toISOString(), not_before: undefined, blocked_by: ['#3'] }
    const same = checkSchedule(scheduleDraftOf(base), base, 9)
    assert.equal(same.changed, false)
    assert.deepEqual(same.patch, {})
  })
  test('编辑：清空 = 清除（空串 / 空数组），改了才提交', () => {
    const base = { due_at: new Date(2026, 10, 12, 18, 0).toISOString(), not_before: new Date(2026, 10, 11, 9, 0).toISOString(), blocked_by: ['#3', 'Q4'] }
    const cleared = checkSchedule({ due: '', notBefore: '2026-11-11T09:00', blockers: '', resumeWhen: '' }, base, 9)
    assert.deepEqual(cleared.patch, { due_at: '', blocked_by: [] })
    const moved = checkSchedule({ due: '2026-11-12T20:00', notBefore: '2026-11-11T09:00', blockers: 'Q4 #3', resumeWhen: '' }, base, 9)
    assert.deepEqual(moved.patch, { due_at: localInputToIso('2026-11-12T20:00'), blocked_by: ['Q4', '#3'] })
  })
  test('scheduleDraftOf 把任务字段摆进输入框', () => {
    const d = scheduleDraftOf({ due_at: new Date(2026, 10, 12, 18, 30).toISOString(), not_before: undefined, blocked_by: ['#12', 'Q23'] })
    assert.deepEqual(d, { due: '2026-11-12T18:30', notBefore: '', blockers: '#12 Q23', resumeWhen: '' })
    assert.deepEqual(scheduleDraftOf(null), emptyScheduleDraft())
    assert.equal(scheduleDraftOf({ due_at: undefined, not_before: undefined, blocked_by: [], resume_when: '等 #12 完成' }).resumeWhen, '等 #12 完成')
  })
  test('恢复条件（#424）：新建带上、编辑改了才提交、清空 = 清除；搁置的任务不能把怎么回来清光；超长拦住', () => {
    const blank = emptyScheduleDraft()
    assert.deepEqual(checkSchedule({ ...blank, resumeWhen: '  等 #12 完成 ' }).patch, { resume_when: '等 #12 完成' })
    const base = { due_at: undefined, not_before: undefined, blocked_by: [] as string[], resume_when: '等 #12 完成', state: 'shelved' as const }
    const same = checkSchedule(scheduleDraftOf(base), base, 9)
    assert.deepEqual([same.error, same.changed], ['', false])
    assert.deepEqual(checkSchedule({ ...blank, resumeWhen: '下个版本再看' }, base, 9).patch, { resume_when: '下个版本再看' })
    // 搁置中且只有这一条回来的路：清空 = 把路堵死，服务端会 400，这里先拦
    assert.match(checkSchedule(blank, base, 9).error, /要留着怎么回来/)
    // 补上前置（另一条路）再清空恢复条件是允许的
    assert.deepEqual(checkSchedule({ ...blank, blockers: '#3' }, base, 9).patch, { blocked_by: ['#3'], resume_when: '' })
    // 不是搁置中的任务清空它没有限制
    assert.deepEqual(checkSchedule(blank, { ...base, state: 'todo' as never }, 9).patch, { resume_when: '' })
    assert.match(checkSchedule({ ...blank, resumeWhen: '长'.repeat(301) }).error, /恢复条件最多 300 个字/)
  })
  test('hasSchedule：恢复条件只对搁置中的任务算计划（任务回到进行中后上次那句不再展示）', () => {
    assert.equal(hasSchedule({ due_at: undefined, not_before: undefined, blocked_by: [], resume_when: '等 #12', state: 'shelved' }), true)
    assert.equal(hasSchedule({ due_at: undefined, not_before: undefined, blocked_by: [], resume_when: '等 #12', state: 'doing' }), false)
  })
})

describe('清单 / 详情上的徽标', () => {
  test('没设计划字段的任务没有徽标', () => {
    assert.equal(hasSchedule(item()), false)
    assert.deepEqual(scheduleBadges(item(), NOW), [])
  })
  test('已逾期：红色，写逾期多久', () => {
    const b = scheduleBadges(item({ due_at: at(NOW - 3 * HOUR) }), NOW)
    assert.equal(b.length, 1)
    assert.equal(b[0].key, 'overdue')
    assert.equal(b[0].tone, 'rose')
    assert.equal(b[0].label, '已逾期 3 小时')
  })
  test('临近：24 小时内到期，琥珀色；更远的不出徽标', () => {
    const soon = scheduleBadges(item({ due_at: at(NOW + 5 * HOUR) }), NOW)
    assert.deepEqual(soon.map(x => [x.key, x.tone, x.label]), [['soon', 'amber', '还剩 5 小时']])
    assert.deepEqual(scheduleBadges(item({ due_at: at(NOW + 3 * DAY) }), NOW), [])
    assert.equal(scheduleBadges(item({ due_at: at(NOW + DAY) }), NOW)[0]?.key, 'soon')
  })
  test('页面开着不刷新：逾期状态跟着时钟走，不信服务端那一刻的 due_state', () => {
    const it = item({ due_at: at(NOW + HOUR), due_state: 'soon' })
    assert.equal(scheduleBadges(it, NOW)[0].key, 'soon')
    assert.equal(scheduleBadges(it, NOW + 2 * HOUR)[0].key, 'overdue')
  })
  test('被阻塞：点名前两个未满足的前置，其余折成「等 N 项」', () => {
    const two = scheduleBadges(item({ blocked_by: ['#3', 'Q4'], blocked_on: ['#3', 'Q4'] }), NOW)
    assert.deepEqual(two.map(x => [x.key, x.label]), [['blocked', '等 #3 Q4']])
    const three = scheduleBadges(item({ blocked_by: ['#3', 'Q4', '#9'], blocked_on: ['#3', 'Q4', '#9'] }), NOW)
    assert.equal(three[0].label, '等 #3 Q4 等 3 项')
    assert.match(three[0].title, /#3 Q4 #9/)
    // 前置已全部满足、又不是待办：没有徽标
    assert.deepEqual(scheduleBadges(item({ state: 'doing', blocked_by: ['#3'], blocked_on: [] }), NOW), [])
  })
  test('待到点：还没到「不早于」', () => {
    const b = scheduleBadges(item({ not_before: at(NOW + 2 * DAY), waiting: true }), NOW)
    assert.deepEqual(b.map(x => x.key), ['waiting'])
    assert.match(b[0].label, /后开工$/)
  })
  test('可开工：待办 + 前置都满足 / 已到点', () => {
    const b = scheduleBadges(item({ blocked_by: ['#3'], blocked_on: [], ready: true }), NOW)
    assert.deepEqual(b.map(x => [x.key, x.tone, x.label]), [['ready', 'emerald', '可开工']])
    // 服务端读的时候还在等时间，页面开着时钟走过了「不早于」：本地也算可开工
    const passed = scheduleBadges(item({ not_before: at(NOW - MIN), waiting: true }), NOW)
    assert.deepEqual(passed.map(x => x.key), ['ready'])
    // 进行中的任务不报「可开工」
    assert.deepEqual(scheduleBadges(item({ state: 'doing', not_before: at(NOW - MIN), waiting: true }), NOW), [])
  })
  test('前置已被废弃：单独一个玫红徽标，不再和普通的「等前置」混在一起；任务自己结束后不出', () => {
    const it = item({ blocked_by: ['#3', 'Q4', '#5'], blocked_on: ['#3', 'Q4'], blocked_abandoned: ['#3'] })
    const badges = scheduleBadges(it, NOW)
    assert.deepEqual(badges.map(x => [x.key, x.tone, x.label]), [['blocked_abandoned', 'rose', '前置 #3 已废弃'], ['blocked', 'violet', '等 Q4']])
    assert.deepEqual(scheduleBadges(item({ blocked_by: ['#3', '#4', '#5'], blocked_on: ['#3', '#4', '#5'], blocked_abandoned: ['#3', '#4', '#5'] }), NOW).map(x => [x.key, x.label]), [['blocked_abandoned', '前置 #3 #4 等已废弃']])
    assert.deepEqual(scheduleBadges({ ...it, state: 'abandoned' }, NOW), [])
  })
  test('已结束的任务不出任何徽标', () => {
    for (const state of ['done', 'shelved', 'abandoned'] as const) {
      assert.deepEqual(scheduleBadges(item({ state, due_at: at(NOW - DAY), blocked_by: ['#3'], blocked_on: ['#3'] }), NOW), [])
    }
  })
  test('blockerStates 标出每个前置满足与否；已结束的任务一律算满足', () => {
    const it = item({ blocked_by: ['#3', 'Q4'], blocked_on: ['Q4'] })
    assert.deepEqual(blockerStates(it), [{ ref: '#3', unmet: false, abandoned: false }, { ref: 'Q4', unmet: true, abandoned: false }])
    assert.deepEqual(blockerStates({ ...it, state: 'done' }), [{ ref: '#3', unmet: false, abandoned: false }, { ref: 'Q4', unmet: false, abandoned: false }])
    assert.deepEqual(blockerStates(item()), [])
    // 被废弃的前置：仍算未满足（永远不会满足），另外打上 abandoned 让界面提示改前置
    const dead = item({ blocked_by: ['#3'], blocked_on: ['#3'], blocked_abandoned: ['#3'] })
    assert.deepEqual(blockerStates(dead), [{ ref: '#3', unmet: true, abandoned: true }])
    assert.deepEqual(blockerStates({ ...dead, state: 'abandoned' }), [{ ref: '#3', unmet: false, abandoned: false }])
  })
})
