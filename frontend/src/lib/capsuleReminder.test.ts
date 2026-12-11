// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import {
  SNOOZE_OPTIONS,
  agoLabel,
  barEligible,
  clockLabel,
  describeFacts,
  describeOverride,
  describeStatus,
  draftToOverride,
  normalizeReminderList,
  normalizeReminderView,
  nudgeMessage,
  overrideToDraft,
  showsBar,
  snoozeBody,
  type CapsuleReminderView,
  type OverrideDraft,
} from './capsuleReminder'
import { capsuleFallbackDefaults, capsuleFallbackLimits } from './capsuleSettings'

const D = capsuleFallbackDefaults()
const L = capsuleFallbackLimits()

// 用本地时间构造，断言「口语化的钟点」时不受运行机器的时区影响。
const NOW = new Date(2026, 9, 14, 13, 0, 0).getTime()
const at = (h: number, m = 0, dayOffset = 0) => new Date(2026, 9, 14 + dayOffset, h, m, 0).toISOString()
const minsAgo = (m: number) => new Date(NOW - m * 60_000).toISOString()

function rawView(over: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    workflow_id: 'wf-a',
    status: 'fresh',
    agent: false,
    user: false,
    ntfy: false,
    facts: { has_capsule: true, revision: 3, saved_at: minsAgo(90), turns_since: 2 },
    state: {},
    effective: D,
    ...over,
  }
}

function view(over: Record<string, unknown> = {}): CapsuleReminderView {
  const v = normalizeReminderView(rawView(over), D, L)
  assert.ok(v, '应能解析')
  return v
}

describe('normalizeReminderView', () => {
  it('最小的合法响应', () => {
    const v = view()
    assert.equal(v.workflow_id, 'wf-a')
    assert.equal(v.status, 'fresh')
    assert.deepEqual(v.reasons, [])
    assert.equal(v.hold, '')
    assert.equal(v.override, null)
    assert.equal(v.user_text, '')
    assert.equal(v.facts.revision, 3)
    assert.equal(v.facts.turns_since, 2)
    assert.equal(v.next_at, '')
  })

  it('非对象 / 没有工作流 / 状态不认识：丢弃，不抛错', () => {
    for (const raw of [null, undefined, 3, 'x', [], {}, { workflow_id: '', status: 'due' }, { workflow_id: 'wf', status: 'weird' }, { workflow_id: 'wf' }]) {
      assert.equal(normalizeReminderView(raw, D, L), null)
    }
  })

  it('原因只留有文字的；不认识的 hold 当作没有', () => {
    const v = view({
      status: 'due',
      hold: 'mystery',
      reasons: [{ rule: 'turns', text: '累计 9 轮' }, { rule: 'x', text: '' }, null, 5, { rule: 'interval' }],
    })
    assert.deepEqual(v.reasons, [{ rule: 'turns', text: '累计 9 轮' }])
    assert.equal(v.hold, '')
  })

  it('三个渠道的标志只认严格的 true', () => {
    const v = view({ status: 'due', agent: 'yes', user: 1, ntfy: 'true' })
    assert.deepEqual([v.agent, v.user, v.ntfy], [false, false, false])
    const on = view({ status: 'due', agent: true, user: true, ntfy: true })
    assert.deepEqual([on.agent, on.user, on.ntfy], [true, true, true])
    // 缺字段（旧服务端 / 残缺响应）也是「不出声」，不是默认出声
    const missing = view({ status: 'due', agent: undefined, user: undefined, ntfy: undefined })
    assert.deepEqual([missing.agent, missing.user, missing.ntfy], [false, false, false])
  })

  it('覆盖与生效配置按服务端范围整理', () => {
    const v = view({ override: { turns: 5, interval_minutes: 5 }, effective: { turns: 5, user_on: true } })
    assert.deepEqual(v.override, { turns: 5 })
    assert.equal(v.effective.turns, 5)
    assert.equal(v.effective.user_on, true)
    assert.equal(v.effective.interval_minutes, D.interval_minutes)
  })

  it('负数 / 小数的轮数、版本号当作 0', () => {
    const v = view({ facts: { has_capsule: true, revision: -2, turns_since: 1.5 } })
    assert.equal(v.facts.revision, 0)
    assert.equal(v.facts.turns_since, 0)
    const edge = view({ facts: { has_capsule: true, revision: -1, turns_since: -1 } })
    assert.equal(edge.facts.revision, 0)
    assert.equal(edge.facts.turns_since, 0)
  })
})

describe('showsBar', () => {
  it('只有「到点」且服务端说该给用户看（user）时才显示', () => {
    assert.equal(showsBar(view({ status: 'due', user: true })), true)
    assert.equal(showsBar(view({ status: 'due', user: false })), false)
    assert.equal(showsBar(view({ status: 'fresh', user: true })), false)
    assert.equal(showsBar(view({ status: 'off', user: true })), false)
    assert.equal(showsBar(null), false)
    assert.equal(showsBar(undefined), false)
  })
})

describe('barEligible', () => {
  const prefs = (g: { enabled?: boolean; user_on?: boolean }, ov: Record<string, object> = {}) => ({
    capsule: { enabled: g.enabled ?? true, user_on: g.user_on ?? false },
    capsule_overrides: ov,
  })

  it('默认配置（黄条渠道关）：任何会话都不必取判定', () => {
    assert.equal(barEligible(prefs({}), 'wf-a'), false)
  })

  it('全局打开黄条：所有会话都要取；总开关关着则不要', () => {
    assert.equal(barEligible(prefs({ user_on: true }), 'wf-a'), true)
    assert.equal(barEligible(prefs({ user_on: true, enabled: false }), 'wf-a'), false)
  })

  it('覆盖优先：单独打开 / 单独关闭黄条，单独打开 / 关闭总开关', () => {
    assert.equal(barEligible(prefs({}, { 'wf-a': { user_on: true } }), 'wf-a'), true)
    assert.equal(barEligible(prefs({}, { 'wf-a': { user_on: true } }), 'wf-b'), false)
    assert.equal(barEligible(prefs({ user_on: true }, { 'wf-a': { user_on: false } }), 'wf-a'), false)
    assert.equal(barEligible(prefs({ user_on: true }, { 'wf-a': { enabled: false } }), 'wf-a'), false)
    // 全局总开关关着，某个会话单独打开总开关并继承全局的黄条渠道
    assert.equal(barEligible(prefs({ enabled: false, user_on: true }, { 'wf-a': { enabled: true } }), 'wf-a'), true)
  })

  it('没有工作流编号：不取', () => {
    assert.equal(barEligible(prefs({ user_on: true }), ''), false)
  })
})

describe('时间的口语化', () => {
  it('agoLabel：向下取整，不到一分钟写「刚刚」', () => {
    assert.equal(agoLabel(minsAgo(0), NOW), '刚刚')
    assert.equal(agoLabel(new Date(NOW - 59_000).toISOString(), NOW), '刚刚')
    assert.equal(agoLabel(minsAgo(1), NOW), '1 分钟前')
    assert.equal(agoLabel(minsAgo(59), NOW), '59 分钟前')
    assert.equal(agoLabel(minsAgo(60), NOW), '1 小时前')
    assert.equal(agoLabel(minsAgo(60 * 23 + 59), NOW), '23 小时前')
    assert.equal(agoLabel(minsAgo(60 * 24), NOW), '1 天前')
    assert.equal(agoLabel(minsAgo(60 * 24 * 3 + 5), NOW), '3 天前')
  })

  it('agoLabel：未来的时间（时钟偏差）按「刚刚」；空与乱写返回空串', () => {
    assert.equal(agoLabel(new Date(NOW + 5 * 60_000).toISOString(), NOW), '刚刚')
    assert.equal(agoLabel('', NOW), '')
    assert.equal(agoLabel('not a date', NOW), '')
  })

  it('clockLabel：当天只写钟点，次日写「明天」，更远写月/日', () => {
    assert.equal(clockLabel(at(15, 5), NOW), '15:05')
    assert.equal(clockLabel(at(9, 0, 1), NOW), '明天 09:00')
    assert.equal(clockLabel(at(9, 0, 2), NOW), '10/16 09:00')
    assert.equal(clockLabel(at(9, 0, 3), NOW), '10/17 09:00')
    assert.equal(clockLabel('', NOW), '')
    assert.equal(clockLabel('x', NOW), '')
  })
})

describe('describeFacts', () => {
  it('存过：多久前、第几版、之后又汇报几轮', () => {
    const v = view()
    assert.equal(describeFacts(v.facts, NOW), '1 小时前存过（第 3 版），之后又汇报了 2 轮')
  })

  it('没存过：写明还没存过，并带上已汇报轮数', () => {
    const v = view({ facts: { has_capsule: false, turns_since: 4 } })
    assert.equal(describeFacts(v.facts, NOW), '还没存过恢复胶囊，已汇报 4 轮')
  })

  it('存过但之后没有新轮次：不写「之后又汇报」', () => {
    const v = view({ facts: { has_capsule: true, revision: 1, saved_at: minsAgo(5), turns_since: 0 } })
    assert.equal(describeFacts(v.facts, NOW), '5 分钟前存过（第 1 版）')
  })

  it('保存时间缺失 / 无法解析：不写「多久前」，仍写版本', () => {
    const v = view({ facts: { has_capsule: true, revision: 2, saved_at: 'bad', turns_since: 0 } })
    assert.equal(describeFacts(v.facts, NOW), '存过第 2 版')
  })

  it('轮数里有主会话 ↔ 分支消息：分开说「其中主分消息 N 条」（#404）', () => {
    const v = view({ facts: { has_capsule: true, revision: 3, saved_at: minsAgo(90), turns_since: 7, branch_turns: 5 } })
    assert.equal(describeFacts(v.facts, NOW), '1 小时前存过（第 3 版），之后又汇报了 7 轮（其中主分消息 5 条）')
    const fresh = view({ facts: { has_capsule: false, turns_since: 3, branch_turns: 3 } })
    assert.equal(describeFacts(fresh.facts, NOW), '还没存过恢复胶囊，已汇报 3 轮（其中主分消息 3 条）')
  })

  it('一轮汇报都没有、Agent 仍在干活：说「智能体仍在干活」，不装作没动静（#404）', () => {
    const v = view({ facts: { has_capsule: true, revision: 11, saved_at: minsAgo(420), turns_since: 0, agent_active: true } })
    assert.equal(describeFacts(v.facts, NOW), '7 小时前存过（第 11 版），之后没有新汇报，但智能体仍在干活')
    const nocap = view({ facts: { has_capsule: false, turns_since: 0, agent_active: true } })
    assert.equal(describeFacts(nocap.facts, NOW), '还没存过恢复胶囊，没有汇报，但智能体仍在干活')
    // 有汇报时不再重复说「仍在干活」。
    const both = view({ facts: { has_capsule: true, revision: 1, saved_at: minsAgo(30), turns_since: 1, agent_active: true } })
    assert.equal(describeFacts(both.facts, NOW), '30 分钟前存过（第 1 版），之后又汇报了 1 轮')
  })
})

describe('normalizeReminderView 的 #404 新字段', () => {
  it('branch_turns / agent_active：缺省为 0 / false，脏值按安全值处理', () => {
    const v = view()
    assert.equal(v.facts.branch_turns, 0)
    assert.equal(v.facts.agent_active, false)
    const ok = view({ facts: { has_capsule: true, turns_since: 4, branch_turns: 3, agent_active: true } })
    assert.equal(ok.facts.branch_turns, 3)
    assert.equal(ok.facts.agent_active, true)
    const dirty = view({ facts: { has_capsule: true, turns_since: 4, branch_turns: -2, agent_active: 'yes' } })
    assert.equal(dirty.facts.branch_turns, 0)
    assert.equal(dirty.facts.agent_active, false)
  })
})

describe('describeStatus', () => {
  it('已关闭 / 无新进展', () => {
    assert.deepEqual(describeStatus(view({ status: 'off' }), NOW), { label: '已关闭', tone: 'muted', detail: '这个会话的恢复胶囊提醒已关闭' })
    const idle = describeStatus(view({ status: 'idle' }), NOW)
    assert.equal(idle.label, '无新进展')
    assert.equal(idle.tone, 'muted')
    assert.match(idle.detail, /自那以后智能体没有新的活动/)
  })

  it('没存过胶囊又无新进展：说智能体还没有任何活动，不说「自那以后」', () => {
    const v = view({ status: 'idle', facts: { has_capsule: false } })
    assert.equal(describeStatus(v, NOW).detail, '智能体还没有任何活动')
  })

  it('未到点且智能体在干活却没汇报：事实里写明，不落在「无新进展」（#404）', () => {
    const v = view({ status: 'fresh', next_at: at(15, 30), facts: { has_capsule: true, revision: 11, saved_at: minsAgo(30), turns_since: 0, agent_active: true } })
    const s = describeStatus(v, NOW)
    assert.equal(s.label, '未到点')
    assert.match(s.detail, /之后没有新汇报，但智能体仍在干活/)
    assert.match(s.detail, /最早 15:30 到点/)
  })

  it('未到点：带上最早到点的时刻', () => {
    const s = describeStatus(view({ status: 'fresh', next_at: at(15, 30) }), NOW)
    assert.equal(s.label, '未到点')
    assert.equal(s.tone, 'ok')
    assert.match(s.detail, /最早 15:30 到点/)
  })

  it('未到点且没有下一次时刻：只写事实', () => {
    const s = describeStatus(view({ status: 'fresh' }), NOW)
    assert.doesNotMatch(s.detail, /最早/)
    assert.match(s.detail, /存过/)
  })

  it('到点且各渠道在出声：列出渠道与原因', () => {
    const s = describeStatus(
      view({ status: 'due', agent: true, user: true, ntfy: false, reasons: [{ rule: 'turns', text: '累计 9 轮（达到 8 轮）' }] }),
      NOW,
    )
    assert.equal(s.label, '已到点')
    assert.equal(s.tone, 'due')
    assert.match(s.detail, /累计 9 轮（达到 8 轮）/)
    assert.match(s.detail, /正在提醒：智能体、黄条/)
    // 三个渠道都会被点名，手机推送也不例外
    const p = describeStatus(view({ status: 'due', ntfy: true }), NOW)
    assert.match(p.detail, /正在提醒：手机推送/)
    const all = describeStatus(view({ status: 'due', agent: true, user: true, ntfy: true }), NOW)
    assert.match(all.detail, /正在提醒：智能体、黄条、手机推送/)
  })

  it('到点但各渠道都在冷却：明确说在冷却，而不是「正在提醒」', () => {
    const s = describeStatus(view({ status: 'due' }), NOW)
    assert.match(s.detail, /各渠道都在冷却中/)
    assert.doesNotMatch(s.detail, /正在提醒/)
  })

  it('到点但一个渠道都没打开：说没有打开渠道，不说冷却', () => {
    const s = describeStatus(view({ status: 'due', effective: { ...D, agent_on: false, user_on: false, ntfy_on: false } }), NOW)
    assert.match(s.detail, /没有打开任何提醒渠道/)
    assert.doesNotMatch(s.detail, /冷却/)
  })

  it('被稍后提醒压住：写到几点，并标为静默', () => {
    const s = describeStatus(view({ status: 'due', hold: 'snoozed', hold_until: at(17, 0) }), NOW)
    assert.equal(s.label, '已到点 · 静默中')
    assert.equal(s.tone, 'warn')
    assert.match(s.detail, /稍后提醒到 17:00/)
  })

  it('被星期 / 时段压住：写什么时候再提醒', () => {
    const w = describeStatus(view({ status: 'due', hold: 'weekday', hold_until: at(0, 0, 1) }), NOW)
    assert.equal(w.label, '已到点 · 今天不提醒')
    assert.match(w.detail, /明天 00:00 起再提醒/)
    const o = describeStatus(view({ status: 'due', hold: 'outside_window', hold_until: at(8, 0, 1) }), NOW)
    assert.equal(o.label, '已到点 · 不在时段内')
    assert.match(o.detail, /明天 08:00 起再提醒/)
  })

  it('被压住但没有结束时间：也有说明', () => {
    assert.match(describeStatus(view({ status: 'due', hold: 'snoozed' }), NOW).detail, /稍后提醒中/)
    assert.match(describeStatus(view({ status: 'due', hold: 'weekday' }), NOW).detail, /不在生效的星期里/)
    assert.match(describeStatus(view({ status: 'due', hold: 'outside_window' }), NOW).detail, /不在生效时段里/)
  })
})

describe('稍后提醒与提醒智能体', () => {
  it('选项都在服务端允许的范围内，且最后一项是「今天不再提醒」', () => {
    const max = capsuleFallbackLimits().snooze_max_minutes
    for (const o of SNOOZE_OPTIONS) if (o.minutes !== null) assert.ok(o.minutes > 0 && o.minutes <= max, o.id)
    assert.equal(SNOOZE_OPTIONS[SNOOZE_OPTIONS.length - 1].minutes, null)
    assert.equal(new Set(SNOOZE_OPTIONS.map(o => o.id)).size, SNOOZE_OPTIONS.length)
    // 选项的具体取值：1 小时、4 小时、今天不再提醒
    assert.deepEqual(SNOOZE_OPTIONS.map(o => o.minutes), [60, 240, null])
  })

  it('请求体：minutes 与 until_end_of_day 二选一，不会两个都给', () => {
    assert.deepEqual(snoozeBody({ id: 'x', label: 'x', minutes: 60 }), { minutes: 60 })
    assert.deepEqual(snoozeBody({ id: 'y', label: 'y', minutes: null }), { until_end_of_day: true })
    for (const o of SNOOZE_OPTIONS) {
      const b = snoozeBody(o) as Record<string, unknown>
      assert.equal(Object.keys(b).length, 1)
    }
  })

  it('提醒智能体的反馈：区分「已送进会话」与「已留言」', () => {
    assert.match(nudgeMessage('session'), /已把提醒送给智能体/)
    assert.match(nudgeMessage('queued'), /下次回来时会看到/)
    assert.match(nudgeMessage(undefined), /下次回来时会看到/)
  })
})

describe('覆盖草稿', () => {
  const eff = { ...D, interval_minutes: 90, turns: 12 }

  it('没有覆盖：全部继承，数值项预填生效值', () => {
    const d = overrideToDraft(null, eff)
    assert.deepEqual(d, {
      enabled: '',
      agent_on: '',
      user_on: '',
      ntfy_on: '',
      interval_on: false,
      interval_minutes: '90',
      turns_on: false,
      turns: '12',
    })
  })

  it('已有覆盖：三态与数值各就各位', () => {
    const d = overrideToDraft({ enabled: true, ntfy_on: false, turns: 5 }, eff)
    assert.equal(d.enabled, 'on')
    assert.equal(d.ntfy_on, 'off')
    assert.equal(d.user_on, '')
    assert.equal(d.turns_on, true)
    assert.equal(d.turns, '5')
    assert.equal(d.interval_on, false)
  })

  it('草稿 → 覆盖：往返不变', () => {
    for (const ov of [{ enabled: false }, { user_on: true, ntfy_on: true }, { interval_minutes: 30, turns: 4, agent_on: false }]) {
      const draft = overrideToDraft(ov, D)
      assert.deepEqual(draftToOverride(draft, L), { override: ov, error: '' })
    }
  })

  it('全部继承就是清除（override 为 null，不是空对象）', () => {
    const r = draftToOverride(overrideToDraft(null, D), L)
    assert.deepEqual(r, { override: null, error: '' })
  })

  it('数值项严格校验：越界 / 非整数 / 空都报错，且不产出覆盖', () => {
    const base: OverrideDraft = overrideToDraft(null, D)
    for (const bad of ['', '14', '1441', '1.5', 'abc', '-30', '1e2', '0x10']) {
      const r = draftToOverride({ ...base, interval_on: true, interval_minutes: bad }, L)
      assert.equal(r.override, null, bad)
      assert.equal(r.error, '间隔应在 15~1440 分钟之间（整数）', bad)
    }
    for (const bad of ['', '1', '201', '2.5', 'x', '1e1', '0x10']) {
      const r = draftToOverride({ ...base, turns_on: true, turns: bad }, L)
      assert.equal(r.override, null, bad)
      assert.equal(r.error, '轮数应在 2~200 之间（整数）', bad)
    }
  })

  it('没勾选的数值项不参与校验（里面的文字再乱也无所谓）', () => {
    const base = overrideToDraft(null, D)
    const r = draftToOverride({ ...base, interval_on: false, interval_minutes: 'garbage', turns_on: false, turns: '' }, L)
    assert.deepEqual(r, { override: null, error: '' })
  })

  it('用服务端给的范围校验', () => {
    const limits = { ...L, turns: { min: 3, max: 10, default: 5 } }
    const base = overrideToDraft(null, D)
    assert.equal(draftToOverride({ ...base, turns_on: true, turns: '2' }, limits).error, '轮数应在 3~10 之间（整数）')
    assert.deepEqual(draftToOverride({ ...base, turns_on: true, turns: '10' }, limits).override, { turns: 10 })
  })

  it('describeOverride：逐项写出，没有覆盖返回空串', () => {
    assert.equal(describeOverride(null), '')
    assert.equal(describeOverride({}), '')
    assert.equal(describeOverride({ enabled: false }), '单独关闭')
    assert.equal(describeOverride({ enabled: true, interval_minutes: 60, turns: 5 }), '单独开启；间隔 1 小时；每 5 轮')
    assert.equal(describeOverride({ agent_on: false, user_on: true, ntfy_on: true }), '智能体关、黄条开、推送开')
  })
})

describe('normalizeReminderList', () => {
  it('丢掉解析不了的条目，保留顺序；读出服务端的现在', () => {
    const got = normalizeReminderList(
      {
        now: new Date(NOW).toISOString(),
        enabled: true,
        window_days: 7,
        items: [rawView({ workflow_id: 'wf-1', status: 'due' }), { workflow_id: '', status: 'due' }, rawView({ workflow_id: 'wf-2' }), 5, null],
      },
      D,
      L,
    )
    assert.deepEqual(got.items.map(i => i.workflow_id), ['wf-1', 'wf-2'])
    assert.equal(got.enabled, true)
    assert.equal(got.windowDays, 7)
    assert.equal(got.nowMs, NOW)
  })

  it('总开关关着、或响应残缺：不抛错', () => {
    assert.equal(normalizeReminderList({ enabled: false, items: [] }, D, L).enabled, false)
    for (const raw of [null, undefined, 3, 'x', [], {}]) {
      const got = normalizeReminderList(raw, D, L)
      assert.deepEqual(got.items, [])
      assert.equal(got.enabled, true)
      assert.equal(got.nowMs, null)
    }
  })
})
