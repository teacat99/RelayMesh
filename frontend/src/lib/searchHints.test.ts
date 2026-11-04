import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import {
  DEFAULT_SEARCH_HINTS,
  DEFAULT_SEARCH_HINTS_LIMITS,
  HINTS_NUM_FIELDS,
  HINTS_THRESHOLD_FIELDS,
  hintChips,
  hintKindLabel,
  hintOutcomeLabel,
  hintsDraftDirty,
  hintsDraftProblems,
  hintsEstimateLine,
  hintsFromDraft,
  hintsHeadline,
  hintsLateTitle,
  hintsNote,
  hintsOutcomeRows,
  hintsPatch,
  hintsReadLate,
  hintsStatsLines,
  hintsSwitchToastText,
  hintsToDraft,
  hintsToastText,
  isHintsThresholdField,
  normalizeSearchHintsInfo,
  sameSearchHints,
  type HintsDraft,
  type SearchHint,
  type SearchHintsConfig,
  type SearchHintsInfo,
} from './searchHints'

const limits = DEFAULT_SEARCH_HINTS_LIMITS

describe('normalizeSearchHintsInfo', () => {
  it('服务端的完整返回收成界面结构', () => {
    const info = normalizeSearchHintsInfo({
      enabled: false,
      max: 5,
      threshold: 0.75,
      session_threshold: 0.85,
      per_hour: 12,
      defaults: { enabled: true, max: 3, threshold: 0.6, session_threshold: 0.7, per_hour: 30 },
      limits: { max: { min: 1, max: 5 }, threshold: { min: 0.3, max: 0.95 }, session_threshold: { min: 0.3, max: 0.95 }, per_hour: { min: 1, max: 600 } },
      is_default: false,
      agent_semantic: true,
      stats: { since: '2026-11-03T10:00:00Z', total: 7, outcomes: { hits: 3, none: 2, short: 2, zero: 0 }, used_last_hour: 5, samples: 5, p50_ms: 280, p90_ms: 390, max_ms: 450 },
    })
    assert.deepEqual(info.config, { enabled: false, max: 5, threshold: 0.75, session_threshold: 0.85, per_hour: 12 })
    assert.deepEqual(info.limits.session_threshold, { min: 0.3, max: 0.95 })
    assert.deepEqual(info.defaults, DEFAULT_SEARCH_HINTS)
    assert.equal(info.isDefault, false)
    assert.equal(info.agentSemantic, true)
    assert.deepEqual(info.stats.outcomes, { hits: 3, none: 2, short: 2 }, '次数为 0 的结局不留')
    assert.equal(info.stats.usedLastHour, 5)
    assert.equal(info.stats.p90Ms, 390)
  })

  it('什么都读不到时取默认值，不抛错', () => {
    for (const raw of [undefined, null, {}, 'oops', 42, []]) {
      const info = normalizeSearchHintsInfo(raw)
      assert.deepEqual(info.config, DEFAULT_SEARCH_HINTS)
      assert.deepEqual(info.limits, DEFAULT_SEARCH_HINTS_LIMITS)
      assert.equal(info.isDefault, true)
      assert.equal(info.agentSemantic, false, '没明说开着就当没开：不据此报「已就绪」')
      assert.equal(info.stats.total, 0)
    }
  })

  it('类型不对的项按默认，不把脏值带进界面', () => {
    const info = normalizeSearchHintsInfo({
      enabled: 'yes',
      max: 2.5,
      threshold: '0.8',
      session_threshold: 'high',
      per_hour: null,
      limits: { max: { min: 5, max: 1 }, threshold: 'x', session_threshold: { min: 0.9, max: 0.1 } },
      stats: { outcomes: { hits: 'a', none: -3, short: 1.9 } },
    })
    assert.deepEqual(info.config, DEFAULT_SEARCH_HINTS)
    assert.deepEqual(info.limits.max, DEFAULT_SEARCH_HINTS_LIMITS.max, '范围上下颠倒用默认范围')
    assert.deepEqual(info.limits.threshold, DEFAULT_SEARCH_HINTS_LIMITS.threshold)
    assert.deepEqual(info.limits.session_threshold, DEFAULT_SEARCH_HINTS_LIMITS.session_threshold)
    assert.deepEqual(info.stats.outcomes, { short: 1 })
  })

  it('老服务端没有会话类下限这一项：取默认 0.70，不当成 0', () => {
    const info = normalizeSearchHintsInfo({
      enabled: true,
      max: 3,
      threshold: 0.6,
      per_hour: 30,
      defaults: { enabled: true, max: 3, threshold: 0.6, per_hour: 30 },
      limits: { max: { min: 1, max: 5 }, threshold: { min: 0.3, max: 0.95 }, per_hour: { min: 1, max: 600 } },
    })
    assert.equal(info.config.session_threshold, 0.7)
    assert.equal(info.defaults.session_threshold, 0.7)
    assert.deepEqual(info.limits.session_threshold, { min: 0.3, max: 0.95 })
  })

  it('没给 is_default 时按与默认值比较推出', () => {
    assert.equal(normalizeSearchHintsInfo({ enabled: true, max: 3, threshold: 0.6, session_threshold: 0.7, per_hour: 30 }).isDefault, true)
    assert.equal(normalizeSearchHintsInfo({ enabled: true, max: 4, threshold: 0.6, session_threshold: 0.7, per_hour: 30 }).isDefault, false)
    assert.equal(normalizeSearchHintsInfo({ enabled: true, max: 3, threshold: 0.6, session_threshold: 0.8, per_hour: 30 }).isDefault, false, '只改会话类下限也算自定义')
  })
})

describe('草稿：转换、校验、改动', () => {
  const saved: SearchHintsConfig = { enabled: true, max: 3, threshold: 0.6, session_threshold: 0.7, per_hour: 30 }

  it('草稿与配置互转', () => {
    assert.deepEqual(hintsToDraft(saved), { max: '3', threshold: '0.6', session_threshold: '0.7', per_hour: '30' })
    assert.deepEqual(hintsFromDraft(hintsToDraft(saved), limits, false), { enabled: false, max: 3, threshold: 0.6, session_threshold: 0.7, per_hour: 30 }, '开关沿用传入的值')
  })

  it('合法的边界值都能存', () => {
    for (const d of [
      { max: '1', threshold: '0.30', session_threshold: '0.30', per_hour: '1' },
      { max: '5', threshold: '0.95', session_threshold: '0.95', per_hour: '600' },
      { max: ' 2 ', threshold: ' 0.5 ', session_threshold: ' 0.8 ', per_hour: ' 100 ' },
    ] as HintsDraft[]) {
      assert.deepEqual(hintsDraftProblems(d, limits), {}, JSON.stringify(d))
      assert.ok(hintsFromDraft(d, limits, true))
    }
  })

  it('每一项的问题分别指出，并写清范围', () => {
    const bad = { max: '6', threshold: '0.96', session_threshold: '0.29', per_hour: '0' }
    const p = hintsDraftProblems(bad, limits)
    assert.match(p.max ?? '', /1–5/)
    assert.match(p.threshold ?? '', /0\.30–0\.95/)
    assert.match(p.session_threshold ?? '', /0\.30–0\.95/, '会话汇报类的下限单独检查、单独指出')
    assert.match(p.per_hour ?? '', /1–600/)
    assert.equal(hintsFromDraft(bad, limits, true), null)
    // 只有会话类下限有问题时，别的项不受牵连
    assert.deepEqual(Object.keys(hintsDraftProblems({ ...bad, max: '3', threshold: '0.6', per_hour: '30' }, limits)), ['session_threshold'])
  })

  it('格式不对：空、非数字、小数条数、三位小数、负数、科学计数法', () => {
    const ok = { max: '3', threshold: '0.6', session_threshold: '0.7', per_hour: '30' }
    for (const bad of ['', '  ', 'abc', '2.5', '-1', '1e1', '0x3']) {
      assert.ok(hintsDraftProblems({ ...ok, max: bad }, limits).max, `max=${JSON.stringify(bad)}`)
      assert.ok(hintsDraftProblems({ ...ok, per_hour: bad }, limits).per_hour, `per_hour=${JSON.stringify(bad)}`)
    }
    for (const bad of ['', 'x', '0.555', '.6', '-0.5', '1e-1', '0,6']) {
      assert.ok(hintsDraftProblems({ ...ok, threshold: bad }, limits).threshold, `threshold=${JSON.stringify(bad)}`)
      assert.ok(hintsDraftProblems({ ...ok, session_threshold: bad }, limits).session_threshold, `session_threshold=${JSON.stringify(bad)}`)
    }
    // 整数写成「0.6」「3.0」对条数不合法；相似度写成整数「1」超范围
    assert.ok(hintsDraftProblems({ ...ok, max: '3.0', threshold: '1' }, limits).max)
    assert.match(hintsDraftProblems({ ...ok, threshold: '1' }, limits).threshold ?? '', /0\.30–0\.95/)
    assert.match(hintsDraftProblems({ ...ok, session_threshold: '1' }, limits).session_threshold ?? '', /0\.30–0\.95/)
  })

  it('v-model 绑 type=number 时草稿里混进数字也不抛错', () => {
    const d = { max: 4, threshold: 0.8, session_threshold: 0.9, per_hour: 50 } as unknown as HintsDraft
    assert.deepEqual(hintsDraftProblems(d, limits), {})
    assert.deepEqual(hintsFromDraft(d, limits, true), { enabled: true, max: 4, threshold: 0.8, session_threshold: 0.9, per_hour: 50 })
    assert.equal(hintsDraftDirty(d, saved), true)
  })

  it('只发改动的那几项', () => {
    const next: SearchHintsConfig = { enabled: false, max: 5, threshold: 0.6, session_threshold: 0.7, per_hour: 12 }
    assert.deepEqual(hintsPatch(next, saved), { max: 5, per_hour: 12 }, '开关不在数字项的补丁里（它点一下就单独保存）')
    assert.deepEqual(hintsPatch(saved, saved), {})
    assert.deepEqual(hintsPatch({ ...saved, session_threshold: 0.82 }, saved), { session_threshold: 0.82 }, '只改会话类下限就只发它')
    assert.deepEqual([...HINTS_NUM_FIELDS], ['max', 'threshold', 'session_threshold', 'per_hour'])
  })

  it('两个相似度下限按两位小数处理，条数与小时上限不是', () => {
    assert.deepEqual([...HINTS_THRESHOLD_FIELDS], ['threshold', 'session_threshold'])
    assert.equal(isHintsThresholdField('threshold'), true)
    assert.equal(isHintsThresholdField('session_threshold'), true)
    assert.equal(isHintsThresholdField('max'), false)
    assert.equal(isHintsThresholdField('per_hour'), false)
  })

  it('草稿有没有改动：解析不了也算改动', () => {
    assert.equal(hintsDraftDirty(hintsToDraft(saved), saved), false)
    const ok = { max: '3', threshold: '0.6', session_threshold: '0.7', per_hour: '30' }
    assert.equal(hintsDraftDirty({ ...ok, threshold: '0.60', session_threshold: '0.70' }, saved), false, '0.60 与 0.6、0.70 与 0.7 是同一个数')
    assert.equal(hintsDraftDirty({ ...ok, max: '4' }, saved), true)
    assert.equal(hintsDraftDirty({ ...ok, max: '' }, saved), true)
    assert.equal(hintsDraftDirty({ ...ok, per_hour: 'x' }, saved), true)
    assert.equal(hintsDraftDirty({ ...ok, session_threshold: '0.8' }, saved), true, '只改会话类下限也算有改动')
    assert.equal(hintsDraftDirty({ ...ok, session_threshold: '' }, saved), true)
  })

  it('同一性与提示语', () => {
    assert.equal(sameSearchHints(saved, { ...saved }), true)
    assert.equal(sameSearchHints(saved, { ...saved, enabled: false }), false)
    assert.equal(sameSearchHints(saved, { ...saved, session_threshold: 0.8 }), false)
    assert.equal(
      hintsToastText({ enabled: true, max: 5, threshold: 0.75, session_threshold: 0.85, per_hour: 12 }),
      '相关线索已更新：每条消息最多 5 条，相似度 ≥ 0.75（会话汇报类 ≥ 0.85），每小时最多算 12 次',
    )
    assert.match(hintsSwitchToastText(true), /已打开/)
    assert.match(hintsSwitchToastText(false), /已关闭/)
  })
})

describe('hintsNote', () => {
  const base = (over: Partial<SearchHintsInfo> = {}, cfg: Partial<SearchHintsConfig> = {}): SearchHintsInfo => ({
    config: { ...DEFAULT_SEARCH_HINTS, ...cfg },
    defaults: DEFAULT_SEARCH_HINTS,
    limits,
    isDefault: true,
    agentSemantic: true,
    stats: normalizeSearchHintsInfo({}).stats,
    ...over,
  })

  it('开着而且智能体语义开关也开着：不用提醒', () => {
    assert.equal(hintsNote(base()), null)
  })
  it('开着但智能体语义没开：警告，并指出是哪个开关', () => {
    const n = hintsNote(base({ agentSemantic: false }))
    assert.equal(n?.tone, 'warn')
    assert.match(n?.text ?? '', /允许智能体使用语义检索/)
  })
  it('关着：只是说明，不警告', () => {
    const n = hintsNote(base({ agentSemantic: false }, { enabled: false }))
    assert.equal(n?.tone, 'info')
    assert.match(n?.text ?? '', /已关闭/)
  })
})

describe('统计', () => {
  it('结局按固定顺序排，未知结局排最后', () => {
    const stats = normalizeSearchHintsInfo({ stats: { total: 10, outcomes: { error: 1, mystery: 2, hits: 4, short: 3, none: 1 } } }).stats
    assert.deepEqual(
      hintsOutcomeRows(stats).map((r) => r.key),
      ['hits', 'none', 'short', 'error', 'mystery'],
    )
    assert.equal(hintOutcomeLabel('hits'), '有线索')
    assert.equal(hintOutcomeLabel('mystery'), 'mystery')
  })

  it('没有计算过：只说明还没有', () => {
    const lines = hintsStatsLines(normalizeSearchHintsInfo({}).stats, 30)
    assert.equal(lines.length, 1)
    assert.match(lines[0], /还没有计算过/)
  })

  it('有计算：总数、小时用量与上限、耗时（有外发才有）', () => {
    const stats = normalizeSearchHintsInfo({ stats: { total: 7, outcomes: { hits: 3, none: 2, short: 2 }, used_last_hour: 5, samples: 5, p50_ms: 280, p90_ms: 390, max_ms: 450 } }).stats
    const lines = hintsStatsLines(stats, 30)
    assert.equal(lines.length, 3)
    assert.match(lines[0], /共计算 7 次：有线索 3、没有够格的 2、消息太短 2/)
    assert.match(lines[1], /5 次语义查询（每小时上限 30）/)
    assert.match(lines[2], /中位 280 毫秒，90% 在 390 毫秒内，最慢 450 毫秒/)
    const noQuery = hintsStatsLines(normalizeSearchHintsInfo({ stats: { total: 2, outcomes: { off: 2 } } }).stats, 30)
    assert.equal(noQuery.length, 2, '没有外发过查询就没有耗时那一行')
  })
})

describe('hintsEstimateLine', () => {
  it('默认每小时 30 次：一天 720 次，约 5.8 万 token（写满时 21.6 万）', () => {
    const line = hintsEstimateLine(30)
    assert.match(line, /每小时上限 30 次/)
    assert.match(line, /一天最多约 720 次查询/)
    assert.match(line, /约 5\.8 万 token/)
    assert.match(line, /写满 200 字时约 22 万/)
    assert.match(line, /走缓存/)
  })
  it('上限 1 次：数字小时原样写；0 或负数不出现负值', () => {
    assert.match(hintsEstimateLine(1), /一天最多约 24 次查询，约 1,920 token（消息写满 200 字时约 7,200）/)
    assert.match(hintsEstimateLine(0), /一天最多约 0 次查询，约 0 token/)
    assert.doesNotMatch(hintsEstimateLine(-5), /-/)
  })
})

describe('hintChips', () => {
  const fmt = (iso: string | undefined) => (iso ? `T(${iso.slice(5, 10)})` : '')
  const hints: SearchHint[] = [
    { kind: 'doc', ref: 'design/login.md', raw_ref: '12', title: '登录页设计', at: '2026-10-21T08:00:00Z', score: 0.83 },
    { kind: 'task', ref: '#274', raw_ref: 't1', title: '修复首屏闪烁', at: '2026-10-22T08:00:00Z', score: 0.741 },
    { kind: 'confirm', ref: 'Q151', raw_ref: 'c1', title: '是否采用方案 A', score: 0.66 },
    { kind: 'session', ref: 'sess-1a2b3c4d', raw_ref: 'sess-1a2b3c4d-xxxx', title: '', at: '2026-10-23T08:00:00Z', score: 0.62 },
  ]

  it('保持服务端顺序，带类型名、标题、引用、时间与悬浮说明', () => {
    const chips = hintChips(hints, fmt)
    assert.equal(chips.length, 4)
    assert.deepEqual(chips.map((c) => c.kindLabel), ['文档', '任务', '确认项', '会话'])
    assert.equal(chips[0].title, '登录页设计')
    assert.equal(chips[0].ref, 'design/login.md')
    assert.equal(chips[0].timeText, 'T(10-21)')
    assert.equal(chips[0].tooltip, '文档：登录页设计\n引用 design/login.md\n更新于 T(10-21)\n相似度 0.83')
    assert.equal(chips[1].tooltip.endsWith('相似度 0.74'), true, '相似度留两位')
    assert.equal(chips[2].timeText, '', '没有更新时间就不显示时间')
    assert.equal(chips[2].tooltip, '确认项：是否采用方案 A\n引用 Q151\n相似度 0.66')
  })

  it('没有标题时拿引用当标题，引用不重复显示', () => {
    const c = hintChips(hints, fmt)[3]
    assert.equal(c.title, 'sess-1a2b3c4d')
    assert.equal(c.ref, '')
    assert.equal(c.tooltip, '会话：sess-1a2b3c4d\n更新于 T(10-23)\n相似度 0.62')
  })

  it('各条的 key 不重复（同一类型下不同引用）', () => {
    const keys = hintChips(hints, fmt).map((c) => c.key)
    assert.equal(new Set(keys).size, keys.length)
  })

  it('脏数据不抛错：不是数组、条目不是对象、标题与引用都空、分数不是数字', () => {
    assert.deepEqual(hintChips(undefined), [])
    assert.deepEqual(hintChips(null), [])
    assert.deepEqual(hintChips('x' as unknown as SearchHint[]), [])
    const chips = hintChips([null, 7, { kind: 'doc', ref: '', title: '  ', score: 1 }, { kind: 'doc', ref: 'a.md', title: 'A', score: 'high' }, { kind: '???', ref: 'x', title: 'X', score: 0.5 }] as unknown as SearchHint[], fmt)
    assert.equal(chips.length, 2)
    assert.equal(chips[0].title, 'A')
    assert.equal(chips[0].tooltip.includes('相似度'), false, '分数不是数字就不写相似度')
    assert.equal(chips[1].kindLabel, '???', '不认识的类型原样显示')
  })

  it('默认的时间格式化来自卡片的短时间写法', () => {
    const chips = hintChips([{ kind: 'doc', ref: 'a.md', title: 'A', at: '2020-01-02T03:04:00Z', score: 0.7 }])
    assert.match(chips[0].timeText, /^\d{4}·\d{2}-\d{2}·\d{2}:\d{2}$/)
  })

  it('类型名', () => {
    assert.equal(hintKindLabel('doc'), '文档')
    assert.equal(hintKindLabel('task'), '任务')
    assert.equal(hintKindLabel('confirm'), '确认项')
    assert.equal(hintKindLabel('session'), '会话')
    assert.equal(hintKindLabel('wat'), 'wat')
    assert.equal(hintsHeadline(3), '相关线索 3 条')
  })
})

describe('hintsReadLate：线索在智能体读取之后才算好', () => {
  it('线索更晚才算「读取时还没算好」', () => {
    assert.equal(hintsReadLate('2026-11-03T10:00:00.100Z', '2026-11-03T10:00:00.400Z'), true)
  })
  it('线索更早或同时：不算', () => {
    assert.equal(hintsReadLate('2026-11-03T10:00:01Z', '2026-11-03T10:00:00Z'), false)
    assert.equal(hintsReadLate('2026-11-03T10:00:00Z', '2026-11-03T10:00:00Z'), false)
  })
  it('还没读（没有读取时间）、没有线索时间、时间解析不了：不算', () => {
    assert.equal(hintsReadLate(undefined, '2026-11-03T10:00:00Z'), false)
    assert.equal(hintsReadLate(null, '2026-11-03T10:00:00Z'), false)
    assert.equal(hintsReadLate('2026-11-03T10:00:00Z', undefined), false)
    assert.equal(hintsReadLate('not a time', '2026-11-03T10:00:00Z'), false)
    assert.equal(hintsReadLate('2026-11-03T10:00:00Z', 'nope'), false)
  })
  it('两种消息的说明不同：追加会补发，回复不补发', () => {
    assert.match(hintsLateTitle('append'), /补发/)
    assert.doesNotMatch(hintsLateTitle('reply'), /补发/)
    assert.match(hintsLateTitle('reply'), /会话历史/)
  })
})
