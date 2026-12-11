// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import {
  CAPSULE_FALLBACK_LIMITS,
  WEEKDAY_BUTTONS,
  addFixedTime,
  browserTimeZone,
  capsuleFallbackDefaults,
  capsuleFallbackLimits,
  describeWeekdays,
  formatClock,
  isEmptyOverride,
  isKnownTimeZone,
  minutesLabel,
  normalizeCapsuleLimits,
  normalizeCapsuleOverride,
  normalizeCapsuleOverrides,
  normalizeCapsuleSettings,
  normalizeFixedTimes,
  normalizeWeekdays,
  parseClock,
  parseIntInRange,
  parseWindow,
  removeFixedTime,
  sameCapsuleSettings,
  summarizeCapsule,
  timeZoneChoices,
  toggleWeekday,
  windowEndToInput,
} from './capsuleSettings'

const L = capsuleFallbackLimits()
const D = capsuleFallbackDefaults()

describe('回退值与服务端出厂默认一致', () => {
  it('默认配置：总开关开、时间 / 轮数 / 事件规则开、定点关；只有智能体渠道开', () => {
    assert.equal(D.enabled, true)
    assert.deepEqual([D.interval_on, D.interval_minutes, D.turns_on, D.turns, D.fixed_on, D.event_on], [true, 120, true, 8, false, true])
    assert.deepEqual([D.window_on, D.window_from, D.window_to, D.timezone, D.cooldown_minutes], [false, '08:00', '24:00', '', 30])
    assert.deepEqual([D.agent_on, D.user_on, D.ntfy_on], [true, false, false])
    assert.deepEqual(D.weekdays, [0, 1, 2, 3, 4, 5, 6])
    assert.deepEqual(D.fixed_times, [])
  })

  it('取值范围与 internal/capsule 的常量一致', () => {
    assert.deepEqual(CAPSULE_FALLBACK_LIMITS.interval_minutes, { min: 15, max: 1440, default: 120 })
    assert.deepEqual(CAPSULE_FALLBACK_LIMITS.turns, { min: 2, max: 200, default: 8 })
    assert.deepEqual(CAPSULE_FALLBACK_LIMITS.cooldown_minutes, { min: 5, max: 720, default: 30 })
    assert.equal(CAPSULE_FALLBACK_LIMITS.max_fixed_times, 8)
    assert.equal(CAPSULE_FALLBACK_LIMITS.max_overrides, 200)
    assert.equal(CAPSULE_FALLBACK_LIMITS.snooze_max_minutes, 10080)
    assert.equal(CAPSULE_FALLBACK_LIMITS.event_settle_minutes, 10)
  })

  it('每次给的都是副本：改了不会污染回退值', () => {
    const a = capsuleFallbackDefaults()
    a.weekdays.push(9)
    a.fixed_times.push('09:00')
    assert.deepEqual(capsuleFallbackDefaults().weekdays, [0, 1, 2, 3, 4, 5, 6])
    assert.deepEqual(capsuleFallbackDefaults().fixed_times, [])
    const l = capsuleFallbackLimits()
    l.turns.max = 1
    assert.equal(CAPSULE_FALLBACK_LIMITS.turns.max, 200)
  })
})

describe('normalizeCapsuleLimits', () => {
  it('空值 / 非对象 / 缺字段：用回退值，不抛错', () => {
    for (const raw of [null, undefined, 42, 'x', [], {}]) {
      assert.deepEqual(normalizeCapsuleLimits(raw), CAPSULE_FALLBACK_LIMITS)
    }
  })

  it('采用服务端给的范围（以后调整范围界面跟着走）', () => {
    const got = normalizeCapsuleLimits({
      interval_minutes: { min: 10, max: 600, default: 90 },
      turns: { min: 3, max: 50, default: 10 },
      cooldown_minutes: { min: 1, max: 60, default: 20 },
      max_fixed_times: 4,
      max_overrides: 50,
      snooze_max_minutes: 1440,
      event_settle_minutes: 15,
    })
    assert.deepEqual(got.interval_minutes, { min: 10, max: 600, default: 90 })
    assert.deepEqual(got.turns, { min: 3, max: 50, default: 10 })
    assert.equal(got.max_fixed_times, 4)
    assert.equal(got.event_settle_minutes, 15)
  })

  it('自相矛盾的段落整段回退，别的段落不受影响', () => {
    const got = normalizeCapsuleLimits({
      interval_minutes: { min: 500, max: 100, default: 200 }, // 最小大于最大
      turns: { min: 2, max: 20, default: 99 }, // 默认值在范围外
      cooldown_minutes: { min: 5, max: 60, default: 15 },
    })
    assert.deepEqual(got.interval_minutes, CAPSULE_FALLBACK_LIMITS.interval_minutes)
    assert.deepEqual(got.turns, CAPSULE_FALLBACK_LIMITS.turns)
    assert.deepEqual(got.cooldown_minutes, { min: 5, max: 60, default: 15 })
  })

  it('默认值低于最小值也算自相矛盾；最小等于最大是合法范围（只有一个取值）', () => {
    const below = normalizeCapsuleLimits({ interval_minutes: { min: 100, max: 200, default: 50 } })
    assert.deepEqual(below.interval_minutes, CAPSULE_FALLBACK_LIMITS.interval_minutes)
    const single = normalizeCapsuleLimits({ turns: { min: 5, max: 5, default: 5 } })
    assert.deepEqual(single.turns, { min: 5, max: 5, default: 5 })
  })

  it('非正整数的标量取回退值', () => {
    const got = normalizeCapsuleLimits({ max_fixed_times: 0, max_overrides: -1, snooze_max_minutes: 1.5, event_settle_minutes: 'x' })
    assert.equal(got.max_fixed_times, 8)
    assert.equal(got.max_overrides, 200)
    assert.equal(got.snooze_max_minutes, 10080)
    assert.equal(got.event_settle_minutes, 10)
  })
})

describe('parseClock / formatClock', () => {
  it('合法时刻', () => {
    assert.equal(parseClock('00:00'), 0)
    assert.equal(parseClock('09:05'), 545)
    assert.equal(parseClock('23:59'), 1439)
    assert.equal(parseClock(' 18:30 '), 1110)
  })

  it('非法写法', () => {
    for (const bad of ['9:05', '09:5', '0905', '09-05', '24:01', '25:00', '12:60', 'ab:cd', '', ' ', null, undefined, 905, '09:05:00']) {
      assert.equal(parseClock(bad), null, String(bad))
    }
  })

  it('24:00 只在 allow24 时合法', () => {
    assert.equal(parseClock('24:00'), null)
    assert.equal(parseClock('24:00', true), 1440)
    assert.equal(parseClock('24:01', true), null)
  })

  it('formatClock 与 parseClock 互逆，1440 写成 24:00', () => {
    for (const m of [0, 1, 59, 60, 545, 1439]) assert.equal(parseClock(formatClock(m)), m)
    assert.equal(formatClock(1440), '24:00')
    assert.equal(formatClock(545), '09:05')
    // 补零只补个位数：9 分补成 09，10 分不补
    assert.equal(formatClock(9), '00:09')
    assert.equal(formatClock(10), '00:10')
    assert.equal(formatClock(9 * 60 + 9), '09:09')
  })
})

describe('normalizeFixedTimes / normalizeWeekdays', () => {
  it('定点时刻：去掉非法的、去重、升序、截到上限', () => {
    assert.deepEqual(normalizeFixedTimes(['18:00', '09:00', '09:00', 'bad', '24:00', '07:30'], 8), ['07:30', '09:00', '18:00'])
    assert.deepEqual(normalizeFixedTimes(['01:00', '02:00', '03:00'], 2), ['01:00', '02:00'])
    assert.deepEqual(normalizeFixedTimes(null, 8), [])
    assert.deepEqual(normalizeFixedTimes('09:00', 8), [])
  })

  it('星期：只留 0~6、去重、升序；空 / 全非法读成每天', () => {
    assert.deepEqual(normalizeWeekdays([3, 1, 1, 9, -1, 1.5, '2']), [1, 3])
    // 6 是周六、7 不是星期（上边界）；0 是周日（下边界）
    assert.deepEqual(normalizeWeekdays([7, 6, 0]), [0, 6])
    assert.deepEqual(normalizeWeekdays([]), [0, 1, 2, 3, 4, 5, 6])
    assert.deepEqual(normalizeWeekdays([9, 10]), [0, 1, 2, 3, 4, 5, 6])
    assert.deepEqual(normalizeWeekdays(null), [0, 1, 2, 3, 4, 5, 6])
  })
})

describe('normalizeCapsuleSettings', () => {
  it('非对象：给出默认配置的副本', () => {
    for (const raw of [null, undefined, 3, 'x', []]) {
      const got = normalizeCapsuleSettings(raw, D, L)
      assert.deepEqual(got, D)
      assert.notEqual(got.weekdays, D.weekdays)
    }
  })

  it('缺字段落在默认上（旧服务端 / 以后新增字段不需要迁移）', () => {
    const got = normalizeCapsuleSettings({ user_on: true, turns: 12 }, D, L)
    assert.equal(got.user_on, true)
    assert.equal(got.turns, 12)
    assert.deepEqual({ ...got, user_on: false, turns: 8 }, D)
  })

  it('保留合法值', () => {
    const got = normalizeCapsuleSettings(
      {
        enabled: false,
        interval_on: false,
        interval_minutes: 45,
        turns_on: false,
        turns: 20,
        fixed_on: true,
        fixed_times: ['18:00', '09:00'],
        event_on: false,
        window_on: true,
        window_from: '22:00',
        window_to: '06:00',
        weekdays: [1, 2, 3, 4, 5],
        timezone: ' Asia/Shanghai ',
        cooldown_minutes: 60,
        agent_on: false,
        user_on: true,
        ntfy_on: true,
      },
      D,
      L,
    )
    assert.equal(got.enabled, false)
    assert.equal(got.interval_minutes, 45)
    assert.deepEqual(got.fixed_times, ['09:00', '18:00'])
    assert.deepEqual([got.window_on, got.window_from, got.window_to], [true, '22:00', '06:00'])
    assert.deepEqual(got.weekdays, [1, 2, 3, 4, 5])
    assert.equal(got.timezone, 'Asia/Shanghai')
    assert.deepEqual([got.agent_on, got.user_on, got.ntfy_on], [false, true, true])
  })

  it('越界 / 类型不对的取值落回默认，不是收到边界', () => {
    const got = normalizeCapsuleSettings(
      { interval_minutes: 5, turns: 1000, cooldown_minutes: 1.5, enabled: 'yes', user_on: 1, window_from: '8:00', window_to: '18:00' },
      D,
      L,
    )
    assert.equal(got.interval_minutes, D.interval_minutes)
    assert.equal(got.turns, D.turns)
    assert.equal(got.cooldown_minutes, D.cooldown_minutes)
    assert.equal(got.enabled, D.enabled)
    assert.equal(got.user_on, D.user_on)
    // 起点不合法：时段两端一起回退
    assert.deepEqual([got.window_from, got.window_to], [D.window_from, D.window_to])
  })

  it('取值恰在范围两端时原样保留，差一就落回默认', () => {
    const lo = normalizeCapsuleSettings({ interval_minutes: 15, turns: 2, cooldown_minutes: 5 }, D, L)
    assert.deepEqual([lo.interval_minutes, lo.turns, lo.cooldown_minutes], [15, 2, 5])
    const hi = normalizeCapsuleSettings({ interval_minutes: 1440, turns: 200, cooldown_minutes: 720 }, D, L)
    assert.deepEqual([hi.interval_minutes, hi.turns, hi.cooldown_minutes], [1440, 200, 720])
    const under = normalizeCapsuleSettings({ interval_minutes: 14, turns: 1, cooldown_minutes: 4 }, D, L)
    assert.deepEqual([under.interval_minutes, under.turns, under.cooldown_minutes], [D.interval_minutes, D.turns, D.cooldown_minutes])
    const over = normalizeCapsuleSettings({ interval_minutes: 1441, turns: 201, cooldown_minutes: 721 }, D, L)
    assert.deepEqual([over.interval_minutes, over.turns, over.cooldown_minutes], [D.interval_minutes, D.turns, D.cooldown_minutes])
  })

  it('时段只有一端不合法：两端一起回退，不会只收下合法的一端', () => {
    const badEnd = normalizeCapsuleSettings({ window_from: '08:30', window_to: 'bogus' }, D, L)
    assert.deepEqual([badEnd.window_from, badEnd.window_to], [D.window_from, D.window_to])
    const badStart = normalizeCapsuleSettings({ window_from: 'bogus', window_to: '18:30' }, D, L)
    assert.deepEqual([badStart.window_from, badStart.window_to], [D.window_from, D.window_to])
    // 终点 24:00 合法（到当天结束）
    const ok = normalizeCapsuleSettings({ window_from: '08:30', window_to: '24:00' }, D, L)
    assert.deepEqual([ok.window_from, ok.window_to], ['08:30', '24:00'])
  })

  it('时段起点与终点相同视为损坏，一起回退', () => {
    const got = normalizeCapsuleSettings({ window_from: '09:00', window_to: '09:00' }, D, L)
    assert.deepEqual([got.window_from, got.window_to], [D.window_from, D.window_to])
  })

  it('范围用服务端给的，不是回退常量', () => {
    const limits = normalizeCapsuleLimits({ interval_minutes: { min: 10, max: 30, default: 20 } })
    assert.equal(normalizeCapsuleSettings({ interval_minutes: 25 }, D, limits).interval_minutes, 25)
    // 100 在回退范围（15~1440）里、但在服务端给的范围（10~30）外：应落回默认，而不是原样保留
    assert.equal(normalizeCapsuleSettings({ interval_minutes: 100 }, D, limits).interval_minutes, D.interval_minutes)
  })

  it('null 的定点时刻 / 星期按「空」处理（Go 把空切片序列化成 null 时也不会炸）', () => {
    const got = normalizeCapsuleSettings({ fixed_times: null, weekdays: null }, D, L)
    assert.deepEqual(got.fixed_times, [])
    assert.deepEqual(got.weekdays, [0, 1, 2, 3, 4, 5, 6])
  })
})

describe('覆盖的整理', () => {
  it('只保留类型对、范围内的字段；全空返回 null', () => {
    assert.deepEqual(normalizeCapsuleOverride({ enabled: true, turns: 5, user_on: false }, L), { enabled: true, turns: 5, user_on: false })
    assert.deepEqual(normalizeCapsuleOverride({ interval_minutes: 5, turns: 500, agent_on: 'x' }, L), null)
    assert.deepEqual(normalizeCapsuleOverride({ interval_minutes: 30, turns: 1.5 }, L), { interval_minutes: 30 })
    for (const raw of [null, undefined, 3, 'x', [], {}]) assert.equal(normalizeCapsuleOverride(raw, L), null)
  })

  it('覆盖里的数值恰在范围两端时保留，差一就丢弃', () => {
    assert.deepEqual(normalizeCapsuleOverride({ interval_minutes: 15, turns: 2 }, L), { interval_minutes: 15, turns: 2 })
    assert.deepEqual(normalizeCapsuleOverride({ interval_minutes: 1440, turns: 200 }, L), { interval_minutes: 1440, turns: 200 })
    for (const raw of [{ interval_minutes: 14 }, { interval_minutes: 1441 }, { turns: 1 }, { turns: 201 }]) {
      assert.equal(normalizeCapsuleOverride(raw, L), null, JSON.stringify(raw))
    }
  })

  it('覆盖里显式的 false 也要保留（单独关闭 ≠ 没有覆盖）', () => {
    assert.deepEqual(normalizeCapsuleOverride({ enabled: false }, L), { enabled: false })
    assert.deepEqual(
      normalizeCapsuleOverride({ agent_on: false, user_on: false, ntfy_on: false }, L),
      { agent_on: false, user_on: false, ntfy_on: false },
    )
  })

  it('整张表：丢掉空覆盖与空键', () => {
    const got = normalizeCapsuleOverrides({ 'wf-a': { ntfy_on: true }, 'wf-b': {}, '': { ntfy_on: true }, 'wf-c': 5 }, L)
    assert.deepEqual(got, { 'wf-a': { ntfy_on: true } })
    assert.deepEqual(normalizeCapsuleOverrides(null, L), {})
  })

  it('isEmptyOverride', () => {
    assert.equal(isEmptyOverride(null), true)
    assert.equal(isEmptyOverride(undefined), true)
    assert.equal(isEmptyOverride({}), true)
    assert.equal(isEmptyOverride({ enabled: false }), false)
  })
})

describe('sameCapsuleSettings', () => {
  it('逐项比较，包括定点时刻与星期', () => {
    assert.equal(sameCapsuleSettings(D, capsuleFallbackDefaults()), true)
    const mutations: Array<(s: ReturnType<typeof capsuleFallbackDefaults>) => void> = [
      s => (s.enabled = false),
      s => (s.interval_on = false),
      s => (s.interval_minutes = 60),
      s => (s.turns_on = false),
      s => (s.turns = 9),
      s => (s.fixed_on = true),
      s => s.fixed_times.push('09:00'),
      s => (s.event_on = false),
      s => (s.window_on = true),
      s => (s.window_from = '09:00'),
      s => (s.window_to = '18:00'),
      s => (s.weekdays = [1, 2]),
      s => (s.timezone = 'UTC'),
      s => (s.cooldown_minutes = 31),
      s => (s.agent_on = false),
      s => (s.user_on = true),
      s => (s.ntfy_on = true),
    ]
    for (const [i, mutate] of mutations.entries()) {
      const s = capsuleFallbackDefaults()
      mutate(s)
      assert.equal(sameCapsuleSettings(D, s), false, `第 ${i} 项的差异应被发现`)
    }
  })
})

describe('sameCapsuleSettings：个数相同、内容不同', () => {
  it('定点时刻与星期换了内容、个数不变，也要被发现', () => {
    const a = capsuleFallbackDefaults()
    const b = capsuleFallbackDefaults()
    a.fixed_times = ['09:00']
    b.fixed_times = ['10:00']
    assert.equal(sameCapsuleSettings(a, b), false)
    const c = capsuleFallbackDefaults()
    const e = capsuleFallbackDefaults()
    c.weekdays = [1, 2]
    e.weekdays = [3, 4]
    assert.equal(sameCapsuleSettings(c, e), false)
  })
})

describe('parseIntInRange', () => {
  const r = { min: 15, max: 1440, default: 120 }
  it('范围内的整数', () => {
    assert.deepEqual(parseIntInRange('15', r, '分钟'), { value: 15, error: '' })
    assert.deepEqual(parseIntInRange(' 1440 ', r, '分钟'), { value: 1440, error: '' })
    assert.deepEqual(parseIntInRange('090', r, '分钟'), { value: 90, error: '' })
  })

  it('空、小数、负数、字母、越界都给出带范围的提示，且不带 value', () => {
    for (const bad of ['', ' ', '1.5', '-20', 'abc', '14', '1441', '1e3', '0x20', '9'.repeat(30)]) {
      const got = parseIntInRange(bad, r, '分钟')
      assert.equal(got.value, undefined, bad)
      assert.equal(got.error, '应在 15~1440 分钟之间（整数）', bad)
    }
  })
})

describe('定点时刻的增删', () => {
  it('添加后保持升序', () => {
    const a = addFixedTime(['18:00'], '09:30', 8)
    assert.deepEqual(a, { value: ['09:30', '18:00'], error: '' })
    assert.deepEqual(addFixedTime([], ' 07:05 ', 8).value, ['07:05'])
  })

  it('格式不对 / 重复 / 满了：给出提示，不改列表', () => {
    assert.match(addFixedTime([], '9:30', 8).error, /HH:MM/)
    assert.match(addFixedTime([], '24:00', 8).error, /HH:MM/)
    assert.match(addFixedTime(['09:30'], '09:30', 8).error, /已经添加过/)
    assert.match(addFixedTime(['09:30', '10:30'], '11:30', 2).error, /最多 2 个/)
    assert.equal(addFixedTime(['09:30'], '09:30', 8).value, undefined)
  })

  it('删除', () => {
    assert.deepEqual(removeFixedTime(['09:00', '18:00'], '09:00'), ['18:00'])
    assert.deepEqual(removeFixedTime(['09:00'], '10:00'), ['09:00'])
  })
})

describe('parseWindow', () => {
  it('普通时段与跨午夜时段', () => {
    assert.deepEqual(parseWindow('08:00', '22:00'), { value: { window_from: '08:00', window_to: '22:00' }, error: '' })
    assert.deepEqual(parseWindow('22:00', '06:00'), { value: { window_from: '22:00', window_to: '06:00' }, error: '' })
  })

  it('终点 00:00 与 24:00 是同一个意思，统一存成 24:00', () => {
    assert.deepEqual(parseWindow('08:00', '00:00').value, { window_from: '08:00', window_to: '24:00' })
    assert.deepEqual(parseWindow('08:00', '24:00').value, { window_from: '08:00', window_to: '24:00' })
  })

  it('起点终点相同、或二者合起来是全天：不接受', () => {
    assert.match(parseWindow('09:00', '09:00').error, /不能相同/)
    assert.match(parseWindow('00:00', '00:00').error, /不能相同/)
    assert.match(parseWindow('00:00', '24:00').error, /不能相同/)
  })

  it('写法不对：不接受（起点不能是 24:00）', () => {
    assert.match(parseWindow('24:00', '08:00').error, /HH:MM/)
    assert.match(parseWindow('8:00', '18:00').error, /HH:MM/)
    assert.match(parseWindow('08:00', '').error, /HH:MM/)
  })

  it('windowEndToInput：24:00 显示成 00:00', () => {
    assert.equal(windowEndToInput('24:00'), '00:00')
    assert.equal(windowEndToInput('18:00'), '18:00')
  })
})

describe('星期', () => {
  it('显示顺序周一在前、周日在最后，覆盖 0~6 各一次', () => {
    assert.deepEqual(WEEKDAY_BUTTONS.map(b => b.day), [1, 2, 3, 4, 5, 6, 0])
    assert.deepEqual([...WEEKDAY_BUTTONS.map(b => b.day)].sort(), [0, 1, 2, 3, 4, 5, 6])
  })

  it('toggleWeekday：取消 / 添加（保持升序）；会变空时返回 null', () => {
    assert.deepEqual(toggleWeekday([0, 1, 2, 3, 4, 5, 6], 0), [1, 2, 3, 4, 5, 6])
    assert.deepEqual(toggleWeekday([1, 3], 2), [1, 2, 3])
    assert.deepEqual(toggleWeekday([1, 3], 0), [0, 1, 3])
    assert.equal(toggleWeekday([3], 3), null)
  })

  it('toggleWeekday 不改动传入的数组', () => {
    const days = [1, 2, 3]
    toggleWeekday(days, 2)
    toggleWeekday(days, 5)
    assert.deepEqual(days, [1, 2, 3])
  })

  it('describeWeekdays', () => {
    assert.equal(describeWeekdays([0, 1, 2, 3, 4, 5, 6]), '每天')
    assert.equal(describeWeekdays([]), '每天')
    assert.equal(describeWeekdays([1, 2, 3, 4, 5]), '工作日')
    assert.equal(describeWeekdays([0, 6]), '周末')
    // 工作日 / 周末要整组吻合：多一天或夹了别的天，就逐个列出
    assert.equal(describeWeekdays([1, 2, 3, 4, 5, 6]), '周一、周二、周三、周四、周五、周六')
    assert.equal(describeWeekdays([0, 3, 6]), '周三、周六、周日')
    assert.equal(describeWeekdays([1, 3]), '周一、周三')
    assert.equal(describeWeekdays([0, 1]), '周一、周日')
  })
})

describe('minutesLabel', () => {
  it('整小时写小时，其余写分钟', () => {
    assert.equal(minutesLabel(15), '15 分钟')
    assert.equal(minutesLabel(60), '1 小时')
    assert.equal(minutesLabel(90), '90 分钟')
    assert.equal(minutesLabel(120), '2 小时')
    assert.equal(minutesLabel(1440), '24 小时')
  })
})

describe('时区', () => {
  it('isKnownTimeZone：认识 IANA 名，空串算「未设置」，乱写的不认', () => {
    assert.equal(isKnownTimeZone('Asia/Shanghai'), true)
    assert.equal(isKnownTimeZone(' UTC '), true)
    assert.equal(isKnownTimeZone(''), true)
    assert.equal(isKnownTimeZone('Nope/Zone'), false)
  })

  it('timeZoneChoices 至少有常用时区与 UTC', () => {
    const all = timeZoneChoices()
    assert.ok(all.includes('UTC'))
    assert.ok(all.includes('Asia/Shanghai'))
  })

  it('browserTimeZone 返回字符串，且是认识的时区（或空）', () => {
    const tz = browserTimeZone()
    assert.equal(typeof tz, 'string')
    assert.equal(isKnownTimeZone(tz), true)
  })
})

describe('summarizeCapsule', () => {
  it('出厂默认：时间 / 轮数 / 事件三条规则，只提醒智能体', () => {
    assert.equal(summarizeCapsule(D), '满足任一条即提醒：距上次保存超过 2 小时、累计 8 轮、阶段切换 / 交付锚点变化 · 提醒：智能体')
  })

  it('总开关关着：只写已关闭', () => {
    assert.equal(summarizeCapsule({ ...D, enabled: false, user_on: true }), '恢复胶囊提醒已关闭')
  })

  it('定点时刻只在打开且有时刻时才写', () => {
    assert.ok(summarizeCapsule({ ...D, fixed_on: true, fixed_times: ['09:00', '18:00'] }).includes('每天 09:00、18:00 之后还没保存'))
    assert.ok(!summarizeCapsule({ ...D, fixed_on: true, fixed_times: [] }).includes('每天'))
    assert.ok(!summarizeCapsule({ ...D, fixed_on: false, fixed_times: ['09:00'] }).includes('每天'))
  })

  it('所有规则都关：明说没有开启任何触发规则；所有渠道都关：明说没有打开渠道', () => {
    const s = summarizeCapsule({ ...D, interval_on: false, turns_on: false, event_on: false, agent_on: false })
    assert.equal(s, '没有开启任何触发规则 · 没有打开任何提醒渠道')
  })

  it('渠道按「智能体、网页黄条、手机推送」的顺序列出', () => {
    assert.ok(summarizeCapsule({ ...D, user_on: true, ntfy_on: true }).endsWith('提醒：智能体、网页黄条、手机推送'))
  })

  it('时段与星期：限制才写，每天且不限时段什么都不写', () => {
    assert.ok(!summarizeCapsule(D).includes('仅在'))
    assert.ok(summarizeCapsule({ ...D, window_on: true, window_from: '09:00', window_to: '18:00' }).endsWith('仅在 09:00–18:00'))
    assert.ok(summarizeCapsule({ ...D, weekdays: [1, 2, 3, 4, 5] }).endsWith('仅在 工作日'))
    assert.ok(summarizeCapsule({ ...D, window_on: true, window_from: '22:00', window_to: '06:00', weekdays: [0, 6] }).endsWith('仅在 22:00–06:00、周末'))
    // 时段没打开时，里面存着的时刻不该出现
    assert.ok(!summarizeCapsule({ ...D, window_on: false, window_from: '09:00', window_to: '18:00' }).includes('09:00'))
  })
})
