import { describe, test } from 'node:test'
import assert from 'node:assert/strict'
import type { AsyncModeView, GateTask, WrapupView } from '../api/types'
import {
  GATE_HEAVY,
  GATE_LIST_SHOWN,
  GATE_REVIEW_PROGRESS,
  GATE_SHELVE_PROGRESS,
  gateBreakdown,
  gateHeadline,
  gateHeavy,
  gateKnown,
  gateOn,
  gateReleaseState,
  gateShown,
  gateSwitchTitle,
  gateTaskTarget,
  gateTotal,
  wrapupChip,
} from './wrapupGate'

const t = (seq: number, state: string): GateTask => ({ id: seq + 1000, seq, state, title: `任务${seq}` })
/** 一份收尾判定（缺省是「3 个未完成任务挡着」）。 */
const wrap = (over: Partial<WrapupView> = {}): WrapupView => ({
  state: 'blocked', line: 'wrapup: 还不能收尾——…', pending: 3, task_total: 3, tasks: [t(1, 'todo'), t(2, 'doing'), t(3, 'review')], ...over,
})
const mode = (strict: boolean | undefined, w?: WrapupView): Pick<AsyncModeView, 'strict_wrapup' | 'wrapup'> => ({ strict_wrapup: strict, wrapup: w })

describe('wrapupGate', () => {
  test('老服务端没有 strict_wrapup：当作没有收尾门，界面不出现相关元素', () => {
    assert.equal(gateKnown(undefined), false)
    assert.equal(gateKnown(null), false)
    assert.equal(gateKnown({}), false)
    assert.equal(gateOn({}), false)
    assert.equal(gateTotal({ wrapup: wrap() }), 0)
    assert.equal(gateKnown({ strict_wrapup: false }), true)
    assert.equal(gateOn({ strict_wrapup: false }), false)
    assert.equal(gateOn({ strict_wrapup: true }), true)
  })

  test('门关着时总数为 0（即使判定里还带着名单）', () => {
    assert.equal(gateTotal(mode(false, wrap({ task_total: 7 }))), 0)
    assert.equal(gateTotal(mode(true, wrap({ task_total: 7 }))), 7)
    assert.equal(gateTotal(mode(true)), 0)
    assert.equal(gateTotal(mode(true, wrap({ task_total: -3 }))), 0)
  })

  test('积压提醒的阈值：超过 8 个才提醒', () => {
    assert.equal(GATE_HEAVY, 8)
    assert.equal(gateHeavy(8), false)
    assert.equal(gateHeavy(9), true)
  })

  test('名单拆分：直接列出前几个，其余只给个数', () => {
    const tasks = Array.from({ length: 10 }, (_, i) => t(i + 1, 'todo'))
    const a = gateShown(tasks, 14)
    assert.equal(a.shown.length, GATE_LIST_SHOWN)
    assert.equal(a.more, 14 - GATE_LIST_SHOWN)
    assert.deepEqual(gateShown(tasks.slice(0, 2), 2), { shown: tasks.slice(0, 2), more: 0 })
    assert.deepEqual(gateShown(undefined, 0), { shown: [], more: 0 })
  })

  test('各状态个数：待办 / 进行中 / 验证中；名单不全时末尾加省略号', () => {
    const tasks = [t(1, 'todo'), t(2, 'todo'), t(3, 'doing'), t(4, 'review')]
    assert.equal(gateBreakdown(tasks, 4), '待办 2 · 进行中 1 · 验证中 1')
    assert.equal(gateBreakdown(tasks, 30), '待办 2 · 进行中 1 · 验证中 1 …')
    assert.equal(gateBreakdown([], 0), '')
    assert.equal(gateBreakdown(undefined, 0), '')
  })

  test('「本次放行」什么时候能点、不能点时为什么', () => {
    const blocked = mode(true, wrap())
    assert.equal(gateReleaseState(blocked).can, true)
    assert.match(gateReleaseState(blocked).why, /任务一概不动/)
    assert.match(gateReleaseState(blocked).why, /stop hook 不再追问/)

    const off = gateReleaseState(mode(false, wrap({ state: 'ready', pending: 0, task_total: 0 })))
    assert.deepEqual([off.can, /已关闭/.test(off.why)], [false, true])
    const done = gateReleaseState(mode(true, wrap({ state: 'released', pending: 0, waived: 3 })))
    assert.deepEqual([done.can, /已经放行/.test(done.why)], [false, true])
    const none = gateReleaseState(mode(true, wrap({ state: 'ready', pending: 0, task_total: 0, tasks: [] })))
    assert.deepEqual([none.can, /没有未完成任务/.test(none.why)], [false, true])
    // 只有没读的收件箱挡着：放行放不掉它，按钮不可用
    const onlyUnread = gateReleaseState(mode(true, wrap({ pending: 0, task_total: 0, tasks: [], unread: 2 })))
    assert.deepEqual([onlyUnread.can, /没有未完成任务/.test(onlyUnread.why)], [false, true])
    // 答复没接上也算挡着：可以放行
    assert.equal(gateReleaseState(mode(true, wrap({ pending: 1, task_total: 0, tasks: [], answered_total: 1 }))).can, true)
    // 没有判定（没开过异步 / 老服务端）：不能放行
    assert.equal(gateReleaseState(mode(true)).can, false)
    assert.equal(gateReleaseState(undefined).can, false)
  })

  test('收尾门一节的标题：关着 / 没有未完成项 / N 个未完成 / 已放行', () => {
    assert.equal(gateHeadline(mode(false, wrap())), '已关闭')
    assert.equal(gateHeadline(mode(true, wrap())), '3 个未完成')
    assert.equal(gateHeadline(mode(true, wrap({ state: 'ready', pending: 0 }))), '没有未完成项')
    assert.equal(gateHeadline(mode(true, wrap({ state: 'released', pending: 0, waived: 3 }))), '3 个未完成 · 已放行')
    assert.equal(gateHeadline(mode(true)), '')
  })

  test('点一行任务去任务页：?task= 带的是数据库编号（id），不是界面上写的 #N（seq）；不带任务只进任务页（#242）', () => {
    const task = t(2, 'doing') // id 1002、seq 2：两个数刻意不同
    const to = gateTaskTarget('wf-a', task)
    assert.deepEqual(to, { name: 'work', params: { workflowId: 'wf-a' }, query: { task: '1002' } })
    assert.notEqual(to.query?.task, String(task.seq), '把 #N 塞进 ?task= 会打开别的任务（数据库编号恰好等于它的那个）')
    // 「另有 N 个」：不带任务，只进这个工作流的任务页，不带 query
    assert.deepEqual(gateTaskTarget('wf-a'), { name: 'work', params: { workflowId: 'wf-a' } })
    // 不合法的编号（0、负数、小数、NaN）不带参数，免得打开不相干的任务
    for (const id of [0, -3, 1.5, Number.NaN]) {
      assert.equal(gateTaskTarget('wf-a', { id }).query, undefined, `id=${id}`)
    }
  })

  test('开关悬停说明讲清两种口径；替智能体置暂缓 / 评审时写的进展带「等」字（不再被「没写缘由」提醒）', () => {
    assert.match(gateSwitchTitle(true), /待办 \/ 进行中 \/ 验证中.*评审.*暂缓/)
    assert.match(gateSwitchTitle(true), /stop hook 会追问/)
    assert.match(gateSwitchTitle(false), /不挡收尾.*没读的收件箱挡/)
    assert.doesNotMatch(gateSwitchTitle(true) + gateSwitchTitle(false), /回复窗口|3 小时/)
    assert.ok(GATE_SHELVE_PROGRESS.includes('等'), '服务端用「等」字判断暂缓写了缘由')
    assert.ok(GATE_REVIEW_PROGRESS.includes('等'), '服务端用「等」字判断评审写了在等什么')
  })

  test('收尾门名单只数待办 / 进行中 / 验证中：评审是活跃任务但不挡收尾，不出现在各状态个数里', () => {
    const tasks = [t(1, 'todo'), t(2, 'user_review'), t(3, 'doing')]
    assert.equal(gateBreakdown(tasks, 3), '待办 1 · 进行中 1')
  })
  test('收尾芯片：可收尾 / 未完成 N / 未读 N / 已放行，文字里没有随时间变化的部分', () => {
    assert.equal(wrapupChip(undefined), null)
    assert.equal(wrapupChip(mode(true)), null)

    const ready = wrapupChip(mode(true, wrap({ state: 'ready', pending: 0, task_total: 0, tasks: [] })))!
    assert.deepEqual([ready.kind, ready.text, ready.pending, ready.unread, ready.noteLeft], ['ready', '可收尾', 0, 0, 0])
    assert.match(ready.title, /没有挡着收尾的任务/)

    const blocked = wrapupChip(mode(true, wrap({ pending: 5, task_total: 4, answered_total: 1, unread: 2 })))!
    assert.deepEqual([blocked.kind, blocked.text, blocked.pending, blocked.unread], ['blocked', '未完成 5', 5, 2])
    for (const part of ['4 个未完成任务', '1 项确认卡已答复', '收件箱 2 条未读', 'stop hook']) {
      assert.ok(blocked.title.includes(part), `悬停说明缺少「${part}」：${blocked.title}`)
    }

    const unread = wrapupChip(mode(true, wrap({ pending: 0, task_total: 0, tasks: [], unread: 3 })))!
    assert.deepEqual([unread.kind, unread.text], ['blocked', '未读 3'])
    assert.doesNotMatch(unread.title, /个未完成任务/)

    const released = wrapupChip(mode(true, wrap({ state: 'released', pending: 0, waived: 3 })))!
    assert.deepEqual([released.kind, released.text], ['released', '已放行'])
    assert.match(released.title, /本次放行.*仍有 3 个未完成项保持原样/)

    // 任何状态的文字都不含倒计时（旧的回复窗口每秒变一次，会让后面的芯片抖动）
    for (const v of [ready, blocked, unread, released]) assert.doesNotMatch(v.text, /\d:\d\d|倒计时/)
  })

  test('收尾芯片：门关着时如实说明；追问用完的记录显示在芯片与悬停说明里', () => {
    const off = wrapupChip(mode(false, wrap({ state: 'ready', pending: 0, task_total: 0, tasks: [] })))!
    assert.equal(off.text, '可收尾')
    assert.match(off.title, /严格收尾门关着，未完成的任务不挡收尾/)

    const noted = wrapupChip(mode(true, wrap({ stop_note_at: '2026-12-05T10:00:00Z', stop_note_left: 3 })))!
    assert.equal(noted.noteLeft, 3)
    assert.match(noted.title, /带着 3 项没做完的事结束过一轮.*追问已经用完/)
    // 记录里没带项数：至少算 1，免得芯片上不出现
    assert.equal(wrapupChip(mode(true, wrap({ stop_note_at: '2026-12-05T10:00:00Z' })))!.noteLeft, 1)
    assert.equal(wrapupChip(mode(true, wrap()))!.noteLeft, 0)

    const failed = wrapupChip(mode(true, wrap({ state: 'released', pending: 0, waived: 0, query_failed: true })))!
    assert.match(failed.title, /没能查到收尾门的任务，按放行处理/)
  })
})
