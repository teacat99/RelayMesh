// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { AgentRunPrefsView, TerminalPrefsLimits, TerminalPrefsView } from '../../api/terminal'
import {
  AGENT_RUN_SPECS,
  AUTO_RESUME_BUILTIN_MAX,
  RUN_LIMIT_GROUPS,
  agentRunDefaultText,
  agentRunDoneText,
  agentRunRange,
  autoResumeCap,
  defaultValue,
  effectiveValue,
  gapText,
  limitValueText,
  overrideOf,
  parseAgentRunLimit,
  supportsAgentRunEdit,
  supportsWakeResumeEdit,
  visibleRunLimitSpecs,
  type AgentRunLimitSpec,
} from './agentRunLimits'
import { auditEventLabel } from './format'

const spec = (key: AgentRunLimitSpec['key']): AgentRunLimitSpec => {
  const s = AGENT_RUN_SPECS.find(x => x.key === key)
  assert.ok(s, key)
  return s
}

// 后端 internal/store/terminal_prefs.go 的默认值（单测里写死一份，改了后端就要同步改这里与兜底）。
const DEFAULTS = { max_concurrent: 5, max_per_hour: 20, max_per_day: 100, preset_gap_seconds: 120 }
// 追加的两项（GUI 唤醒每日次数、自动续跑次数；Q325 选 b）的默认值：与后端 store.DefaultGuiWakeDaily / DefaultAutoResumeMax 一致。
const WAKE_RESUME_DEFAULTS = { gui_wake_daily_max: 20, auto_resume_max: 3 }
const ALL_DEFAULTS: Record<AgentRunLimitSpec['key'], number> = { ...DEFAULTS, ...WAKE_RESUME_DEFAULTS }

const serverLimits: TerminalPrefsLimits = {
  fixed_cols_min: 40,
  fixed_cols_max: 400,
  record_max_lines_min: 1000,
  record_max_lines_max: 1000000,
  agent_run_concurrent_min: 1,
  agent_run_concurrent_max: 10,
  agent_run_per_hour_min: 1,
  agent_run_per_hour_max: 60,
  agent_run_per_day_min: 1,
  agent_run_per_day_max: 300,
  agent_run_gap_seconds_min: 30,
  agent_run_gap_seconds_max: 3600,
  gui_wake_daily_min: 1,
  gui_wake_daily_max: 100,
  auto_resume_count_min: 1,
  auto_resume_count_max: 10,
}

const view = (over: Partial<AgentRunPrefsView> = {}): AgentRunPrefsView => ({
  max_concurrent: null,
  max_per_hour: null,
  max_per_day: null,
  preset_gap_seconds: null,
  effective: { ...DEFAULTS },
  defaults: { ...DEFAULTS },
  gui_wake_daily_max: null,
  auto_resume_max: null,
  wake_resume_effective: { ...WAKE_RESUME_DEFAULTS },
  wake_resume_defaults: { ...WAKE_RESUME_DEFAULTS },
  ...over,
})

// 只有前四项的 Hub（#385 第一版）：没有追加两项的任何字段。
const fourOnly = (over: Partial<AgentRunPrefsView> = {}): AgentRunPrefsView => {
  const v = view(over) as Partial<AgentRunPrefsView>
  delete v.gui_wake_daily_max
  delete v.auto_resume_max
  delete v.wake_resume_effective
  delete v.wake_resume_defaults
  return v as AgentRunPrefsView
}

const prefsOf = (agent_run?: AgentRunPrefsView): TerminalPrefsView => ({
  fixed_cols: 0,
  record_max_lines: 0,
  limits: serverLimits,
  agent_run,
})

describe('AGENT_RUN_SPECS', () => {
  it('六项齐全、键与 testid 不重复，顺序是「同时 → 每小时 → 每天 → 间隔 → GUI 唤醒每日 → 自动续跑」', () => {
    assert.deepEqual(AGENT_RUN_SPECS.map(s => s.key), ['max_concurrent', 'max_per_hour', 'max_per_day', 'preset_gap_seconds', 'gui_wake_daily_max', 'auto_resume_max'])
    assert.deepEqual(AGENT_RUN_SPECS.map(s => s.testid), ['concurrent', 'per-hour', 'per-day', 'gap', 'gui-wake-daily', 'auto-resume'])
    assert.equal(new Set(AGENT_RUN_SPECS.map(s => s.testid)).size, 6)
    assert.equal(new Set(AGENT_RUN_SPECS.map(s => s.key)).size, 6)
  })

  it('分三组：智能体发起的运行四项、GUI 唤醒一项、自动续跑一项；每项都写明改完从什么时候起生效', () => {
    assert.deepEqual(AGENT_RUN_SPECS.map(s => s.group), ['agent', 'agent', 'agent', 'agent', 'wake', 'resume'])
    assert.deepEqual(RUN_LIMIT_GROUPS.map(g => g.id), ['agent', 'wake', 'resume'])
    assert.deepEqual(RUN_LIMIT_GROUPS.map(g => g.title), ['智能体发起的运行', 'GUI 唤醒', '自动续跑'])
    for (const g of RUN_LIMIT_GROUPS) assert.ok(g.intro.length > 20, g.id)
    assert.match(RUN_LIMIT_GROUPS[0].intro, /preset_run/)
    for (const s of AGENT_RUN_SPECS) {
      assert.ok(RUN_LIMIT_GROUPS.some(g => g.id === s.group), `${s.key} 的分组应存在`)
      assert.ok(s.applies.length > 0, s.key)
    }
    assert.equal(spec('max_concurrent').applies, '下一次调用')
    assert.equal(spec('gui_wake_daily_max').applies, '下一次 GUI 唤醒')
    assert.equal(spec('auto_resume_max').applies, '下一次自动续跑的判断')
  })

  it('兜底范围的下限都是正数（没有「不限」这一档），默认值与快捷值都落在范围内', () => {
    for (const s of AGENT_RUN_SPECS) {
      assert.ok(s.fallback.min >= 1, `${s.key} 下限必须是正数`)
      assert.ok(s.fallback.min < s.fallback.max, s.key)
      const def = ALL_DEFAULTS[s.key]
      assert.ok(def >= s.fallback.min && def <= s.fallback.max, `${s.key} 的默认值 ${def} 应在范围内`)
      assert.ok(s.presets.includes(def), `${s.key} 的快捷值里应有默认值 ${def}`)
      for (const n of s.presets) assert.ok(n >= s.fallback.min && n <= s.fallback.max, `${s.key} 的快捷值 ${n} 越界`)
      assert.deepEqual([...s.presets].sort((a, b) => a - b), s.presets, `${s.key} 的快捷值应从小到大`)
    }
  })

  it('兜底范围与后端常量逐项一致（数字写死在这里：改后端常量要同步改这里与文档）', () => {
    assert.deepEqual(
      AGENT_RUN_SPECS.map(s => s.fallback),
      [{ min: 1, max: 10 }, { min: 1, max: 60 }, { min: 1, max: 300 }, { min: 30, max: 3600 }, { min: 1, max: 100 }, { min: 1, max: 10 }],
    )
  })

  it('每一项都有「管什么」与「调大调小的后果」的说明；同时进行一项提示了 SDK 垫片自己的并发槽', () => {
    for (const s of AGENT_RUN_SPECS) {
      assert.ok(s.what.length > 10 && s.tune.length > 10, s.key)
    }
    assert.match(spec('max_concurrent').tune, /--max-runs/)
    assert.match(spec('max_per_day').tune, /最后一道刹车/)
  })

  it('追加两项的说明点明各自管什么、哪些不受这里管', () => {
    assert.match(spec('gui_wake_daily_max').what, /24 小时/)
    assert.match(spec('gui_wake_daily_max').what, /预览 \/ 探查不算/)
    assert.match(spec('gui_wake_daily_max').tune, /至少隔 1 分钟/)
    assert.match(spec('gui_wake_daily_max').tune, /冷却 5 分钟/)
    assert.match(spec('auto_resume_max').what, /24 小时内最多自动续跑这么多次/)
    assert.match(spec('auto_resume_max').tune, /5 \/ 20 \/ 60 分钟/)
    assert.match(spec('auto_resume_max').tune, /熔断/)
  })
})

describe('agentRunRange', () => {
  it('服务端给了范围就用服务端的', () => {
    assert.deepEqual(agentRunRange(spec('max_per_day'), { ...serverLimits, agent_run_per_day_min: 5, agent_run_per_day_max: 500 }), { min: 5, max: 500 })
    assert.deepEqual(agentRunRange(spec('preset_gap_seconds'), serverLimits), { min: 30, max: 3600 })
  })

  it('缺失、非正数、下限大于上限、非整数时整体退回兜底', () => {
    const fb = spec('max_concurrent').fallback
    assert.deepEqual(agentRunRange(spec('max_concurrent'), undefined), fb)
    assert.deepEqual(agentRunRange(spec('max_concurrent'), null), fb)
    const base = { fixed_cols_min: 1, fixed_cols_max: 2, record_max_lines_min: 1, record_max_lines_max: 2 }
    assert.deepEqual(agentRunRange(spec('max_concurrent'), base), fb)
    assert.deepEqual(agentRunRange(spec('max_concurrent'), { ...base, agent_run_concurrent_min: 0, agent_run_concurrent_max: 10 }), fb)
    assert.deepEqual(agentRunRange(spec('max_concurrent'), { ...base, agent_run_concurrent_min: 8, agent_run_concurrent_max: 3 }), fb)
    assert.deepEqual(agentRunRange(spec('max_concurrent'), { ...base, agent_run_concurrent_min: 1.5, agent_run_concurrent_max: 9 }), fb)
  })

  it('追加两项各读各的范围字段（不会串到别的项）', () => {
    const lim = { ...serverLimits, gui_wake_daily_min: 2, gui_wake_daily_max: 90, auto_resume_count_min: 3, auto_resume_count_max: 9 }
    assert.deepEqual(agentRunRange(spec('gui_wake_daily_max'), lim), { min: 2, max: 90 })
    assert.deepEqual(agentRunRange(spec('auto_resume_max'), lim), { min: 3, max: 9 })
    // 其余四项不受影响。
    assert.deepEqual(agentRunRange(spec('max_per_day'), lim), { min: 1, max: 300 })
  })

  it('追加两项：旧版 Hub 没给范围时退回兜底；非法范围同样整体退回', () => {
    assert.deepEqual(agentRunRange(spec('gui_wake_daily_max'), undefined), { min: 1, max: 100 })
    assert.deepEqual(agentRunRange(spec('auto_resume_max'), { ...serverLimits, auto_resume_count_min: 0, auto_resume_count_max: 10 }), { min: 1, max: 10 })
    assert.deepEqual(agentRunRange(spec('gui_wake_daily_max'), { ...serverLimits, gui_wake_daily_min: 50, gui_wake_daily_max: 10 }), { min: 1, max: 100 })
  })

  it('下限等于上限也是合法范围（只剩一个可选值）', () => {
    assert.deepEqual(
      agentRunRange(spec('max_concurrent'), { ...serverLimits, agent_run_concurrent_min: 4, agent_run_concurrent_max: 4 }),
      { min: 4, max: 4 },
    )
  })

  it('返回的是副本，改它不会污染兜底', () => {
    const r = agentRunRange(spec('max_concurrent'), undefined)
    r.max = 999
    assert.equal(spec('max_concurrent').fallback.max, 10)
  })
})

describe('parseAgentRunLimit', () => {
  const r = { min: 1, max: 10 }

  it('接受范围内的整数，含上下限本身，容忍千分位逗号与空格', () => {
    assert.deepEqual(parseAgentRunLimit('5', r, '条'), { ok: true, value: 5 })
    assert.deepEqual(parseAgentRunLimit('1', r, '条'), { ok: true, value: 1 })
    assert.deepEqual(parseAgentRunLimit('10', r, '条'), { ok: true, value: 10 })
    assert.deepEqual(parseAgentRunLimit(' 1,0 ', r, '条'), { ok: true, value: 10 })
    assert.deepEqual(parseAgentRunLimit('3,600', { min: 30, max: 3600 }, '秒'), { ok: true, value: 3600 })
  })

  it('越界一个单位就不行，提示里写明范围与单位', () => {
    const hi = parseAgentRunLimit('11', r, '条')
    assert.equal(hi.ok, false)
    if (!hi.ok) assert.equal(hi.message, '应在 1–10 条之间')
    const lo = parseAgentRunLimit('29', { min: 30, max: 3600 }, '秒')
    assert.equal(lo.ok, false)
    if (!lo.ok) assert.equal(lo.message, '应在 30–3600 秒之间')
  })

  it('0 不行，并且点明没有「不限」这一档；负数、小数、字母、空串都当不是整数', () => {
    const zero = parseAgentRunLimit('0', r, '条')
    assert.equal(zero.ok, false)
    if (!zero.ok) assert.match(zero.message, /没有「不限」这一档/)
    const zeros = parseAgentRunLimit('000', r, '条')
    assert.equal(zeros.ok, false)
    for (const bad of ['-1', '1.5', '1e1', 'abc', '', ' ', '5条', '０']) {
      const x = parseAgentRunLimit(bad, r, '条')
      assert.equal(x.ok, false, `「${bad}」应被拒绝`)
      if (!x.ok) assert.equal(x.message, '请输入整数', bad)
    }
  })

  it('追加两项：用各自的范围与单位解析，提示写明范围', () => {
    assert.deepEqual(parseAgentRunLimit('100', { min: 1, max: 100 }, '次'), { ok: true, value: 100 })
    const hi = parseAgentRunLimit('101', { min: 1, max: 100 }, '次')
    assert.equal(hi.ok, false)
    if (!hi.ok) assert.equal(hi.message, '应在 1–100 次之间')
    const zero = parseAgentRunLimit('0', { min: 1, max: 10 }, '次')
    assert.equal(zero.ok, false)
    if (!zero.ok) assert.match(zero.message, /没有「不限」这一档/)
  })

  it('特别大的数字不会被当成合法值（超出安全整数也回到范围提示）', () => {
    const big = parseAgentRunLimit('99999999999999999999', r, '条')
    assert.equal(big.ok, false)
    if (!big.ok) assert.equal(big.message, '应在 1–10 条之间')
  })
})

describe('gapText / limitValueText', () => {
  it('间隔写成口语', () => {
    assert.equal(gapText(30), '30 秒')
    assert.equal(gapText(59), '59 秒')
    assert.equal(gapText(60), '1 分钟')
    assert.equal(gapText(120), '2 分钟')
    assert.equal(gapText(90), '1 分 30 秒')
    assert.equal(gapText(3600), '60 分钟')
    assert.equal(gapText(-5), '0 秒')
  })

  it('小数秒四舍五入，不是直接截掉', () => {
    assert.equal(gapText(59.6), '1 分钟')
    assert.equal(gapText(89.6), '1 分 30 秒')
    assert.equal(gapText(29.4), '29 秒')
  })

  it('间隔用口语，其余带单位', () => {
    assert.equal(limitValueText(spec('preset_gap_seconds'), 120), '2 分钟')
    assert.equal(limitValueText(spec('max_concurrent'), 5), '5 条')
    assert.equal(limitValueText(spec('max_per_hour'), 20), '20 次')
    assert.equal(limitValueText(spec('max_per_day'), 100), '100 次')
    assert.equal(limitValueText(spec('gui_wake_daily_max'), 20), '20 次')
    assert.equal(limitValueText(spec('auto_resume_max'), 3), '3 次')
  })
})

describe('supportsAgentRunEdit', () => {
  it('旧版 Hub（没有 agent_run）整块隐藏', () => {
    assert.equal(supportsAgentRunEdit(null), false)
    assert.equal(supportsAgentRunEdit(undefined), false)
    assert.equal(supportsAgentRunEdit(prefsOf(undefined)), false)
  })

  it('生效值与默认值齐全才认', () => {
    assert.equal(supportsAgentRunEdit(prefsOf(view())), true)
    assert.equal(supportsAgentRunEdit(prefsOf(view({ effective: { ...DEFAULTS, max_per_day: 0 } }))), false)
    const noDefaults = { ...view() } as Partial<AgentRunPrefsView>
    delete noDefaults.defaults
    assert.equal(supportsAgentRunEdit(prefsOf(noDefaults as AgentRunPrefsView)), false)
    // 缺生效值也不认（只有默认值不够）。
    const noEffective = { ...view() } as Partial<AgentRunPrefsView>
    delete noEffective.effective
    assert.equal(supportsAgentRunEdit(prefsOf(noEffective as AgentRunPrefsView)), false)
  })

  it('生效值必须是数字：字符串形式的数字也不认', () => {
    const asString = view({ effective: { ...DEFAULTS, max_per_day: '5' as unknown as number } })
    assert.equal(supportsAgentRunEdit(prefsOf(asString)), false)
  })
})

describe('supportsWakeResumeEdit / visibleRunLimitSpecs', () => {
  it('追加两项要生效值与内置默认都齐全才认；缺一个、是 0、是字符串都不认', () => {
    assert.equal(supportsWakeResumeEdit(prefsOf(view())), true)
    assert.equal(supportsWakeResumeEdit(null), false)
    assert.equal(supportsWakeResumeEdit(undefined), false)
    assert.equal(supportsWakeResumeEdit(prefsOf(undefined)), false)
    assert.equal(supportsWakeResumeEdit(prefsOf(fourOnly())), false)
    assert.equal(supportsWakeResumeEdit(prefsOf(view({ wake_resume_effective: undefined }))), false)
    assert.equal(supportsWakeResumeEdit(prefsOf(view({ wake_resume_defaults: undefined }))), false)
    assert.equal(supportsWakeResumeEdit(prefsOf(view({ wake_resume_effective: { ...WAKE_RESUME_DEFAULTS, auto_resume_max: 0 } }))), false)
    assert.equal(supportsWakeResumeEdit(prefsOf(view({ wake_resume_defaults: { ...WAKE_RESUME_DEFAULTS, gui_wake_daily_max: 0 } }))), false)
    assert.equal(supportsWakeResumeEdit(prefsOf(view({ wake_resume_effective: { ...WAKE_RESUME_DEFAULTS, gui_wake_daily_max: '20' as unknown as number } }))), false)
  })

  it('旧版 Hub 什么都不显示；只有前四项的 Hub 只显示前四项；新版显示六项（顺序不变）', () => {
    assert.deepEqual(visibleRunLimitSpecs(null), [])
    assert.deepEqual(visibleRunLimitSpecs(prefsOf(undefined)), [])
    assert.deepEqual(visibleRunLimitSpecs(prefsOf(fourOnly())).map(x => x.key), ['max_concurrent', 'max_per_hour', 'max_per_day', 'preset_gap_seconds'])
    assert.deepEqual(visibleRunLimitSpecs(prefsOf(view())).map(x => x.key), AGENT_RUN_SPECS.map(x => x.key))
  })

  it('前四项本身不认（生效值坏了）时，追加两项也不单独显示', () => {
    const broken = view({ effective: { ...DEFAULTS, max_per_hour: 0 } })
    assert.deepEqual(visibleRunLimitSpecs(prefsOf(broken)), [])
  })

  it('追加两项的数据坏了时，前四项照常显示', () => {
    const half = view({ wake_resume_effective: { ...WAKE_RESUME_DEFAULTS, auto_resume_max: 0 } })
    assert.deepEqual(visibleRunLimitSpecs(prefsOf(half)).map(x => x.key), ['max_concurrent', 'max_per_hour', 'max_per_day', 'preset_gap_seconds'])
  })
})

describe('effectiveValue / defaultValue', () => {
  it('前四项读 effective / defaults，追加两项读 wake_resume_effective / wake_resume_defaults', () => {
    const v = view({
      effective: { ...DEFAULTS, max_per_hour: 7 },
      defaults: { ...DEFAULTS, max_per_hour: 21 },
      wake_resume_effective: { gui_wake_daily_max: 33, auto_resume_max: 4 },
      wake_resume_defaults: { gui_wake_daily_max: 22, auto_resume_max: 2 },
    })
    assert.equal(effectiveValue(v, 'max_per_hour'), 7)
    assert.equal(defaultValue(v, 'max_per_hour'), 21)
    assert.equal(effectiveValue(v, 'gui_wake_daily_max'), 33)
    assert.equal(effectiveValue(v, 'auto_resume_max'), 4)
    assert.equal(defaultValue(v, 'gui_wake_daily_max'), 22)
    assert.equal(defaultValue(v, 'auto_resume_max'), 2)
  })

  it('旧版 Hub 没有追加两项：读不到就是 null，不是 0 也不是 undefined', () => {
    assert.equal(effectiveValue(fourOnly(), 'gui_wake_daily_max'), null)
    assert.equal(defaultValue(fourOnly(), 'auto_resume_max'), null)
    assert.equal(effectiveValue(fourOnly(), 'max_concurrent'), 5)
  })

  it('不是数字的值读成 null', () => {
    assert.equal(effectiveValue(view({ wake_resume_effective: { gui_wake_daily_max: '5' as unknown as number, auto_resume_max: 3 } }), 'gui_wake_daily_max'), null)
    assert.equal(defaultValue(view({ defaults: { ...DEFAULTS, max_per_day: '5' as unknown as number } }), 'max_per_day'), null)
  })
})

describe('autoResumeCap', () => {
  it('有生效值就用生效值（表单与「启用 Agent」的说明跟着设置走）', () => {
    assert.equal(autoResumeCap(prefsOf(view({ wake_resume_effective: { gui_wake_daily_max: 20, auto_resume_max: 7 } }))), 7)
    assert.equal(autoResumeCap(prefsOf(view())), 3)
  })

  it('旧版 Hub、没读到、不是正整数时按内置默认 3', () => {
    assert.equal(AUTO_RESUME_BUILTIN_MAX, 3)
    assert.equal(autoResumeCap(null), 3)
    assert.equal(autoResumeCap(undefined), 3)
    assert.equal(autoResumeCap(prefsOf(undefined)), 3)
    assert.equal(autoResumeCap(prefsOf(fourOnly())), 3)
    assert.equal(autoResumeCap(prefsOf(view({ wake_resume_effective: { gui_wake_daily_max: 20, auto_resume_max: 0 } }))), 3)
    assert.equal(autoResumeCap(prefsOf(view({ wake_resume_effective: { gui_wake_daily_max: 20, auto_resume_max: 2.5 } }))), 3)
    assert.equal(autoResumeCap(prefsOf(view({ wake_resume_effective: { gui_wake_daily_max: 20, auto_resume_max: '9' as unknown as number } }))), 3)
  })
})

describe('overrideOf', () => {
  it('null / 缺失 = 没设置过；数字原样', () => {
    assert.equal(overrideOf(view(), 'max_concurrent'), null)
    assert.equal(overrideOf(view({ max_concurrent: 3 }), 'max_concurrent'), 3)
    assert.equal(overrideOf(view({ preset_gap_seconds: 600 }), 'preset_gap_seconds'), 600)
    const missing = { ...view() } as Partial<AgentRunPrefsView>
    delete missing.max_per_hour
    assert.equal(overrideOf(missing as AgentRunPrefsView, 'max_per_hour'), null)
  })

  it('不是数字的值不当成设置过', () => {
    assert.equal(overrideOf(view({ max_concurrent: '3' as unknown as number }), 'max_concurrent'), null)
  })

  it('追加两项：没设置过 / 旧版没有这两个字段都是 null，设置过读出数字', () => {
    assert.equal(overrideOf(view(), 'gui_wake_daily_max'), null)
    assert.equal(overrideOf(view(), 'auto_resume_max'), null)
    assert.equal(overrideOf(view({ gui_wake_daily_max: 50 }), 'gui_wake_daily_max'), 50)
    assert.equal(overrideOf(view({ auto_resume_max: 6 }), 'auto_resume_max'), 6)
    assert.equal(overrideOf(fourOnly(), 'gui_wake_daily_max'), null)
    assert.equal(overrideOf(view({ gui_wake_daily_max: 50 }), 'auto_resume_max'), null)
  })
})

describe('保存后的提示文案', () => {
  it('设置：说清设成了什么、立刻生效', () => {
    const t = agentRunDoneText(spec('max_concurrent'), 3, view())
    assert.match(t, /已设置/)
    assert.match(t, /同时进行的运行 3 条/)
    assert.match(t, /对下一次调用立刻生效/)
    assert.match(agentRunDoneText(spec('preset_gap_seconds'), 90, view()), /1 分 30 秒/)
  })

  it('恢复默认：写出默认值（间隔用口语）', () => {
    const t = agentRunDoneText(spec('preset_gap_seconds'), null, view())
    assert.match(t, /已恢复默认/)
    assert.match(t, /2 分钟（内置默认）/)
    assert.match(t, /对下一次调用立刻生效/)
    assert.match(agentRunDoneText(spec('max_per_day'), null, view()), /100 次（内置默认）/)
  })

  it('追加两项：提示里写明对「下一次 GUI 唤醒 / 下一次自动续跑的判断」立刻生效', () => {
    const set = agentRunDoneText(spec('gui_wake_daily_max'), 50, view())
    assert.match(set, /已设置：每个工作流每天的 GUI 唤醒 50 次/)
    assert.match(set, /对下一次 GUI 唤醒立刻生效/)
    const resumeSet = agentRunDoneText(spec('auto_resume_max'), 5, view())
    assert.match(resumeSet, /已设置：每个预设 24 小时内的自动续跑 5 次/)
    assert.match(resumeSet, /对下一次自动续跑的判断立刻生效/)
    const back = agentRunDoneText(spec('gui_wake_daily_max'), null, view())
    assert.match(back, /已恢复默认：每个工作流每天的 GUI 唤醒 20 次（内置默认）/)
    assert.match(back, /对下一次 GUI 唤醒立刻生效/)
    assert.match(agentRunDoneText(spec('auto_resume_max'), null, view()), /3 次（内置默认），对下一次自动续跑的判断立刻生效/)
  })

  it('追加两项：「默认」写的是内置默认，不是此刻生效的设置值', () => {
    const v = view({ auto_resume_max: 6, wake_resume_effective: { gui_wake_daily_max: 20, auto_resume_max: 6 } })
    assert.equal(agentRunDefaultText(spec('auto_resume_max'), v), '3 次（内置默认）')
    assert.equal(agentRunDefaultText(spec('gui_wake_daily_max'), view()), '20 次（内置默认）')
    assert.doesNotMatch(agentRunDoneText(spec('auto_resume_max'), null, v), /6 次/)
  })

  it('旧版没有追加两项的默认值时，文案不出现 undefined / NaN', () => {
    const old = fourOnly()
    assert.equal(agentRunDefaultText(spec('auto_resume_max'), old), '内置默认')
    const t = agentRunDoneText(spec('gui_wake_daily_max'), null, old)
    assert.doesNotMatch(t, /undefined|NaN/)
    assert.match(t, /已恢复默认/)
  })

  it('「恢复默认」旁边写明会回到什么', () => {
    assert.equal(agentRunDefaultText(spec('max_per_hour'), view()), '20 次（内置默认）')
    assert.equal(agentRunDefaultText(spec('preset_gap_seconds'), view()), '2 分钟（内置默认）')
  })

  it('已经设置过的时候，「默认」写的是内置默认，不是此刻生效的设置值', () => {
    const v = view({ preset_gap_seconds: 600, effective: { ...DEFAULTS, preset_gap_seconds: 600 } })
    assert.equal(agentRunDefaultText(spec('preset_gap_seconds'), v), '2 分钟（内置默认）')
    assert.match(agentRunDoneText(spec('preset_gap_seconds'), null, v), /2 分钟（内置默认）/)
    assert.doesNotMatch(agentRunDoneText(spec('preset_gap_seconds'), null, v), /10 分钟/)
  })
})

describe('审计里的事件名', () => {
  it('agent_run_limits 有白话说明，且点明「没有变化不记录」', () => {
    const t = auditEventLabel('agent_run_limits')
    assert.notEqual(t, 'agent_run_limits')
    assert.match(t, /频率限额/)
    assert.match(t, /没有变化不记录/)
    // 详情现在是六项（追加了 GUI 唤醒每日次数与自动续跑次数）。
    assert.match(t, /六项/)
    assert.match(t, /GUI 唤醒每日次数/)
    assert.match(t, /自动续跑次数/)
  })
})
