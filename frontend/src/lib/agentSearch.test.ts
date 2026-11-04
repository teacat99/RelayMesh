import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import {
  AGENT_QUOTA_FIELDS,
  AGENT_SEARCH_KEYWORD_PER_MINUTE,
  AGENT_SEARCH_SEMANTIC_GLOBAL_PER_MINUTE,
  AGENT_SEARCH_SEMANTIC_PER_MINUTE,
  DEFAULT_AGENT_SEARCH_ACCESS,
  DEFAULT_AGENT_SEARCH_QUOTA,
  DEFAULT_AGENT_SEARCH_QUOTA_LIMITS,
  accessToastText,
  agentQuotaEstimate,
  agentQuotaEstimateLines,
  agentSearchSummary,
  bigNumberText,
  keywordNote,
  normalizeAgentAccess,
  normalizeAgentQuotaInfo,
  quotaDraftDirty,
  quotaDraftProblems,
  quotaFromDraft,
  quotaPatch,
  quotaToDraft,
  quotaToastText,
  sameAgentQuota,
  semanticNote,
  type AgentQuotaDraft,
  type AgentSearchDeps,
} from './agentSearch'

const okDeps: AgentSearchDeps = { indexEnabled: true, indexAvailable: true, semanticEnabled: true, semanticProjects: 2 }
const unknownDeps: AgentSearchDeps = { indexEnabled: null, indexAvailable: null, semanticEnabled: null, semanticProjects: null }

describe('智能体检索开关（#274）', () => {
  it('默认值：全文开、语义关；与服务端一致', () => {
    assert.deepEqual(DEFAULT_AGENT_SEARCH_ACCESS, { keyword: true, semantic: false })
    assert.deepEqual(normalizeAgentAccess(undefined), { keyword: true, semantic: false })
    assert.deepEqual(normalizeAgentAccess(null), { keyword: true, semantic: false })
    assert.deepEqual(normalizeAgentAccess({}), { keyword: true, semantic: false })
  })

  it('只认布尔：别的类型回退默认，不把字符串当真值', () => {
    assert.deepEqual(normalizeAgentAccess({ keyword: false, semantic: true }), { keyword: false, semantic: true })
    assert.deepEqual(normalizeAgentAccess({ keyword: 'false', semantic: 'true' }), { keyword: true, semantic: false })
    assert.deepEqual(normalizeAgentAccess({ keyword: 0, semantic: 1 }), { keyword: true, semantic: false })
    assert.deepEqual(normalizeAgentAccess({ keyword: false }), { keyword: false, semantic: false })
  })

  it('限额常量与服务端一致（60 / 6 / 30）', () => {
    assert.equal(AGENT_SEARCH_KEYWORD_PER_MINUTE, 60)
    assert.equal(AGENT_SEARCH_SEMANTIC_PER_MINUTE, 6)
    assert.equal(AGENT_SEARCH_SEMANTIC_GLOBAL_PER_MINUTE, 30)
  })

  it('状态一句话覆盖四种组合', () => {
    assert.equal(agentSearchSummary({ keyword: true, semantic: true }), '全文、语义都已开放')
    assert.equal(agentSearchSummary({ keyword: true, semantic: false }), '只开放全文')
    assert.equal(agentSearchSummary({ keyword: false, semantic: true }), '只开放语义')
    assert.equal(agentSearchSummary({ keyword: false, semantic: false }), '都已关闭')
  })

  it('全文开关的提示：依赖没满足是警告，关闭是说明，一切正常没有提示', () => {
    assert.equal(keywordNote({ keyword: true, semantic: false }, okDeps), null)
    assert.equal(keywordNote({ keyword: true, semantic: false }, unknownDeps), null, '读不到依赖状态时不乱报警')
    const idxOff = keywordNote({ keyword: true, semantic: false }, { ...okDeps, indexEnabled: false })
    assert.equal(idxOff?.tone, 'warn')
    assert.match(idxOff?.text ?? '', /全文索引目前是关闭的/)
    const unavailable = keywordNote({ keyword: true, semantic: false }, { ...okDeps, indexAvailable: false })
    assert.equal(unavailable?.tone, 'warn')
    assert.match(unavailable?.text ?? '', /不可用/)
    const off = keywordNote({ keyword: false, semantic: false }, { ...okDeps, indexEnabled: false })
    assert.equal(off?.tone, 'info', '开关本身关着时只说明后果，不再叠加依赖警告')
    assert.match(off?.text ?? '', /没有开放给智能体/)
  })

  it('语义开关的提示：关闭说明后果；开着先看总开关，再看有没有勾项目，最后是外发提醒', () => {
    const off = semanticNote({ keyword: true, semantic: false }, okDeps)
    assert.equal(off?.tone, 'info')
    assert.match(off?.text ?? '', /语义未开启/)

    const masterOff = semanticNote({ keyword: true, semantic: true }, { ...okDeps, semanticEnabled: false })
    assert.equal(masterOff?.tone, 'warn')
    assert.match(masterOff?.text ?? '', /总开关目前是关闭的/)

    const noProject = semanticNote({ keyword: true, semantic: true }, { ...okDeps, semanticProjects: 0 })
    assert.equal(noProject?.tone, 'warn')
    assert.match(noProject?.text ?? '', /还没有勾选任何项目/)

    const ready = semanticNote({ keyword: true, semantic: true }, okDeps)
    assert.equal(ready?.tone, 'info')
    assert.match(ready?.text ?? '', /发给你配置的嵌入服务/)
    assert.match(ready?.text ?? '', /每个令牌每分钟 6 次/)
    assert.match(ready?.text ?? '', /合计每分钟 30 次/)

    // 读不到依赖状态：不报警，只给外发提醒
    const unknown = semanticNote({ keyword: true, semantic: true }, unknownDeps)
    assert.equal(unknown?.tone, 'info')
    // 总开关读不到、却读到「0 个项目」：只有总开关明确是开着的才说「没勾项目」，读不到就不下结论
    const masterUnknown = semanticNote({ keyword: true, semantic: true }, { ...okDeps, semanticEnabled: null, semanticProjects: 0 })
    assert.equal(masterUnknown?.tone, 'info')
    assert.doesNotMatch(masterUnknown?.text ?? '', /还没有勾选任何项目/)
    // 总开关关着时，没勾项目的提示不该抢先出现
    const both = semanticNote({ keyword: true, semantic: true }, { ...okDeps, semanticEnabled: false, semanticProjects: 0 })
    assert.match(both?.text ?? '', /总开关/)
  })

  it('开关后的提示语区分开关与方向，语义放开时点明会外发', () => {
    assert.equal(accessToastText('keyword', true), '已允许智能体使用全文检索')
    assert.equal(accessToastText('keyword', false), '已关闭智能体的全文检索')
    assert.match(accessToastText('semantic', true), /外发查询词/)
    assert.equal(accessToastText('semantic', false), '已关闭智能体的语义检索')
  })

  it('语义提示里的限额跟着传入的额度走（默认值时与出厂一致）', () => {
    const ready = semanticNote({ keyword: true, semantic: true }, okDeps, { semantic_per_minute: 20, semantic_global_per_minute: 90 })
    assert.match(ready?.text ?? '', /每个令牌每分钟 20 次/)
    assert.match(ready?.text ?? '', /合计每分钟 90 次/)
    assert.doesNotMatch(ready?.text ?? '', /每个令牌每分钟 6 次/)
  })
})

describe('智能体检索额度（#303 C）：取值整理', () => {
  it('出厂默认与取值范围和服务端一致', () => {
    assert.deepEqual(DEFAULT_AGENT_SEARCH_QUOTA, { keyword_per_minute: 60, semantic_per_minute: 6, semantic_global_per_minute: 30 })
    assert.deepEqual(DEFAULT_AGENT_SEARCH_QUOTA_LIMITS, {
      keyword_per_minute: { min: 1, max: 600 },
      semantic_per_minute: { min: 1, max: 120 },
      semantic_global_per_minute: { min: 1, max: 600 },
    })
  })

  it('完整返回：当前值、默认值、范围、是否默认原样收下', () => {
    const info = normalizeAgentQuotaInfo({
      keyword_per_minute: 150,
      semantic_per_minute: 20,
      semantic_global_per_minute: 80,
      defaults: { keyword_per_minute: 60, semantic_per_minute: 6, semantic_global_per_minute: 30 },
      limits: { keyword_per_minute: { min: 1, max: 600 }, semantic_per_minute: { min: 1, max: 120 }, semantic_global_per_minute: { min: 2, max: 500 } },
      is_default: false,
    })
    assert.deepEqual(info.quota, { keyword_per_minute: 150, semantic_per_minute: 20, semantic_global_per_minute: 80 })
    assert.deepEqual(info.defaults, DEFAULT_AGENT_SEARCH_QUOTA)
    assert.deepEqual(info.limits.semantic_global_per_minute, { min: 2, max: 500 })
    assert.equal(info.isDefault, false)
  })

  it('读不到或不对的内容回退默认，不抛错', () => {
    for (const raw of [undefined, null, {}, 'x', 5, []]) {
      const info = normalizeAgentQuotaInfo(raw)
      assert.deepEqual(info.quota, DEFAULT_AGENT_SEARCH_QUOTA)
      assert.deepEqual(info.limits, DEFAULT_AGENT_SEARCH_QUOTA_LIMITS)
      assert.equal(info.isDefault, true)
    }
    // 不是整数（字符串 / 小数 / null）的项取默认值，别的项照收
    const bad = normalizeAgentQuotaInfo({ keyword_per_minute: '100', semantic_per_minute: 6.5, semantic_global_per_minute: 40 })
    assert.deepEqual(bad.quota, { keyword_per_minute: 60, semantic_per_minute: 6, semantic_global_per_minute: 40 })
    assert.equal(bad.isDefault, false, '没给 is_default 时按与默认值的比较推算')
    // 范围写反了：整项退回默认范围
    const limits = normalizeAgentQuotaInfo({ limits: { keyword_per_minute: { min: 10, max: 5 }, semantic_per_minute: { min: 0, max: 5 } } }).limits
    assert.deepEqual(limits.keyword_per_minute, DEFAULT_AGENT_SEARCH_QUOTA_LIMITS.keyword_per_minute)
    assert.deepEqual(limits.semantic_per_minute, DEFAULT_AGENT_SEARCH_QUOTA_LIMITS.semantic_per_minute)
  })

  it('sameAgentQuota 逐项比较', () => {
    assert.equal(sameAgentQuota(DEFAULT_AGENT_SEARCH_QUOTA, { ...DEFAULT_AGENT_SEARCH_QUOTA }), true)
    assert.equal(sameAgentQuota(DEFAULT_AGENT_SEARCH_QUOTA, { ...DEFAULT_AGENT_SEARCH_QUOTA, semantic_global_per_minute: 31 }), false)
  })

  it('草稿与数字互转，只发改动的项', () => {
    const d = quotaToDraft({ keyword_per_minute: 150, semantic_per_minute: 20, semantic_global_per_minute: 80 })
    assert.deepEqual(d, { keyword_per_minute: '150', semantic_per_minute: '20', semantic_global_per_minute: '80' })
    const next = quotaFromDraft({ ...d, semantic_per_minute: ' 25 ' }, DEFAULT_AGENT_SEARCH_QUOTA_LIMITS)
    assert.deepEqual(next, { keyword_per_minute: 150, semantic_per_minute: 25, semantic_global_per_minute: 80 })
    assert.deepEqual(quotaPatch(next!, { keyword_per_minute: 150, semantic_per_minute: 20, semantic_global_per_minute: 80 }), { semantic_per_minute: 25 })
    assert.deepEqual(quotaPatch(next!, next!), {})
    assert.equal(quotaFromDraft({ ...d, keyword_per_minute: '' }, DEFAULT_AGENT_SEARCH_QUOTA_LIMITS), null, '不合法的草稿转不成数字')
  })

  it('草稿里混进数字也不抛错（v-model 绑在 type="number" 的输入框上会把输入转成数字）', () => {
    const mixed = { keyword_per_minute: 5, semantic_per_minute: 2, semantic_global_per_minute: 3 } as unknown as AgentQuotaDraft
    assert.deepEqual(quotaFromDraft(mixed, DEFAULT_AGENT_SEARCH_QUOTA_LIMITS), { keyword_per_minute: 5, semantic_per_minute: 2, semantic_global_per_minute: 3 })
    assert.deepEqual(quotaDraftProblems(mixed, DEFAULT_AGENT_SEARCH_QUOTA_LIMITS), {})
    assert.equal(quotaDraftDirty(mixed, { keyword_per_minute: 5, semantic_per_minute: 2, semantic_global_per_minute: 3 }), false)
    const bad = { ...mixed, semantic_per_minute: 7.5 } as unknown as AgentQuotaDraft
    assert.equal(quotaFromDraft(bad, DEFAULT_AGENT_SEARCH_QUOTA_LIMITS), null)
    assert.equal(quotaDraftProblems(bad, DEFAULT_AGENT_SEARCH_QUOTA_LIMITS).semantic_per_minute, '请填整数')
  })

  it('是否有未保存的改动：数字不同或还没填完都算', () => {
    const saved = DEFAULT_AGENT_SEARCH_QUOTA
    assert.equal(quotaDraftDirty(quotaToDraft(saved), saved), false)
    assert.equal(quotaDraftDirty({ ...quotaToDraft(saved), keyword_per_minute: '61' }, saved), true)
    assert.equal(quotaDraftDirty({ ...quotaToDraft(saved), keyword_per_minute: ' 60 ' }, saved), false, '空白不算改动')
    assert.equal(quotaDraftDirty({ ...quotaToDraft(saved), semantic_per_minute: '' }, saved), true, '清空了输入框是在编辑')
  })

  it('保存后的提示写出三个数', () => {
    assert.equal(quotaToastText({ keyword_per_minute: 150, semantic_per_minute: 20, semantic_global_per_minute: 80 }), '智能体检索额度已更新：全文每令牌 150/分钟，语义每令牌 20/分钟、合计 80/分钟')
  })
})

describe('智能体检索额度（#303 C）：输入校验与服务端规则一致', () => {
  const limits = DEFAULT_AGENT_SEARCH_QUOTA_LIMITS
  const draftOf = (over: Partial<AgentQuotaDraft> = {}): AgentQuotaDraft => ({ ...quotaToDraft(DEFAULT_AGENT_SEARCH_QUOTA), ...over })

  it('默认值与边界值合法', () => {
    assert.deepEqual(quotaDraftProblems(draftOf(), limits), {})
    assert.deepEqual(quotaDraftProblems({ keyword_per_minute: '1', semantic_per_minute: '1', semantic_global_per_minute: '1' }, limits), {})
    assert.deepEqual(quotaDraftProblems({ keyword_per_minute: '600', semantic_per_minute: '120', semantic_global_per_minute: '600' }, limits), {})
    assert.deepEqual(quotaDraftProblems(draftOf({ semantic_per_minute: '30' }), limits), {}, '合计等于每令牌也允许')
  })

  it('不是整数一律拒绝：空、小数、负数、科学计数法、字母', () => {
    for (const bad of ['', '  ', '6.5', '-1', '1e3', 'abc', '０', '1,000', '+5']) {
      const p = quotaDraftProblems(draftOf({ keyword_per_minute: bad }), limits)
      assert.equal(p.keyword_per_minute, '请填整数', `输入 ${JSON.stringify(bad)}`)
    }
  })

  it('越界给出范围，且逐项独立', () => {
    const p = quotaDraftProblems({ keyword_per_minute: '0', semantic_per_minute: '121', semantic_global_per_minute: '601' }, limits)
    assert.equal(p.keyword_per_minute, '要在 1–600 之间')
    assert.equal(p.semantic_per_minute, '要在 1–120 之间')
    assert.equal(p.semantic_global_per_minute, '要在 1–600 之间')
  })

  it('语义合计不能小于每个令牌的额度，说明写在合计那一项上', () => {
    const p = quotaDraftProblems(draftOf({ semantic_per_minute: '50' }), limits)
    assert.deepEqual(Object.keys(p), ['semantic_global_per_minute'])
    assert.match(p.semantic_global_per_minute ?? '', /不能小于每个令牌的额度（50）/)
    // 两项一起调到合法组合就没问题
    assert.deepEqual(quotaDraftProblems(draftOf({ semantic_per_minute: '50', semantic_global_per_minute: '60' }), limits), {})
    // 某一项本身就不合法时不叠加「合计小于单令牌」的说明（先把那一项改对）
    const only = quotaDraftProblems(draftOf({ semantic_per_minute: '', semantic_global_per_minute: '1' }), limits)
    assert.equal(only.semantic_per_minute, '请填整数')
    assert.equal(only.semantic_global_per_minute, undefined)
  })

  it('范围按服务端给的来（读到的范围与出厂不同也照用）', () => {
    const custom = { ...limits, keyword_per_minute: { min: 5, max: 100 } }
    assert.equal(quotaDraftProblems(draftOf({ keyword_per_minute: '4' }), custom).keyword_per_minute, '要在 5–100 之间')
    assert.equal(quotaDraftProblems(draftOf({ keyword_per_minute: '101' }), custom).keyword_per_minute, '要在 5–100 之间')
  })

  it('三个字段都在校验里，没有漏项', () => {
    assert.deepEqual([...AGENT_QUOTA_FIELDS], ['keyword_per_minute', 'semantic_per_minute', 'semantic_global_per_minute'])
  })
})

describe('智能体检索额度（#303 C）：费用估算', () => {
  const price = { perMillion: 0.5, currency: '¥' }

  it('大数的短写', () => {
    assert.equal(bigNumberText(0), '0')
    assert.equal(bigNumberText(Number.NaN), '0')
    assert.equal(bigNumberText(-3), '0')
    assert.equal(bigNumberText(999), '999')
    assert.equal(bigNumberText(9999), '9,999')
    assert.equal(bigNumberText(12_345), '1.2 万')
    assert.equal(bigNumberText(2_592_000), '259 万')
    assert.equal(bigNumberText(150_000_000), '1.5 亿')
  })

  it('按合计额度推算一天：次数 = 合计 × 1440，token = 次数 × 60 / 450，受每日上限封顶', () => {
    const e = agentQuotaEstimate({ semantic_global_per_minute: 30 }, { dailyTokenCap: 1_000_000 })
    assert.equal(e.queriesPerDay, 43_200)
    assert.equal(e.dayTypicalTokens, 2_592_000)
    assert.equal(e.dayMaxTokens, 19_440_000)
    assert.equal(e.actualMaxTokens, 1_000_000, '最坏情况被每日上限封顶')
    const un = agentQuotaEstimate({ semantic_global_per_minute: 30 }, { dailyTokenCap: 0 })
    assert.equal(un.actualMaxTokens, 19_440_000, '不限时不封顶')
    const unknown = agentQuotaEstimate({ semantic_global_per_minute: 30 }, { dailyTokenCap: null })
    assert.equal(unknown.actualMaxTokens, 19_440_000)
    const small = agentQuotaEstimate({ semantic_global_per_minute: 1 }, { dailyTokenCap: 1_000_000 })
    assert.equal(small.actualMaxTokens, 648_000, '没到上限就按实际')
  })

  it('有单价、有上限：每条都带金额，最后一句说明实际封顶', () => {
    const lines = agentQuotaEstimateLines({ semantic_global_per_minute: 30 }, { dailyTokenCap: 1_000_000, price })
    assert.equal(lines.length, 3)
    assert.match(lines[0], /一次语义查询约 60 个 token（查询词最长 300 字，约 450 个）/)
    assert.match(lines[0], /每 1000 次约 6.0 万 token，按你设置的单价约 ¥0.03（最长约 ¥0.23）/)
    assert.match(lines[0], /重复的查询走缓存/)
    assert.match(lines[1], /每分钟 30 次.*一天最多约 4.3 万次语义查询/)
    assert.match(lines[1], /典型查询约 259 万 token，按最长查询约 1944 万 token/)
    assert.match(lines[1], /约 ¥1.30～¥9.72/)
    assert.match(lines[2], /每天最多花 100 万 token/)
    assert.match(lines[2], /实际最多花 100 万 token，按你设置的单价约 ¥0.50/)
    assert.match(lines[2], /今日 token 额度已用完/)
  })

  it('额度小到不会触到每日上限时，明说不会被封顶', () => {
    const lines = agentQuotaEstimateLines({ semantic_global_per_minute: 1 }, { dailyTokenCap: 1_000_000, price })
    assert.equal(lines.length, 3)
    assert.match(lines[1], /一天最多约 1,440 次语义查询/, '不到一万的次数写成「1,440 次」')
    assert.match(lines[2], /之内，不会被封顶/)
    assert.doesNotMatch(lines.join('\n'), /今日 token 额度已用完/)
  })

  it('没有设每日上限：明说不封顶；读不到上限：不说这一句', () => {
    const none = agentQuotaEstimateLines({ semantic_global_per_minute: 30 }, { dailyTokenCap: 0, price })
    assert.match(none[2], /没有设每日 token 上限，花费不会被封顶/)
    const unknown = agentQuotaEstimateLines({ semantic_global_per_minute: 30 }, { dailyTokenCap: null, price })
    assert.equal(unknown.length, 2)
  })

  it('没有单价：只给 token，并提示去哪里填单价；不出现任何金额', () => {
    const lines = agentQuotaEstimateLines({ semantic_global_per_minute: 30 }, { dailyTokenCap: 1_000_000, price: null })
    const text = lines.join('\n')
    assert.doesNotMatch(text, /¥|按你设置的单价/)
    assert.match(lines[lines.length - 1], /填写每百万 token 的单价/)
    assert.match(text, /实际最多花 100 万 token/)
  })

  it('估算随合计额度变化', () => {
    const a = agentQuotaEstimateLines({ semantic_global_per_minute: 30 }, { dailyTokenCap: null, price: null })[1]
    const b = agentQuotaEstimateLines({ semantic_global_per_minute: 300 }, { dailyTokenCap: null, price: null })[1]
    assert.notEqual(a, b)
    assert.match(b, /每分钟 300 次.*一天最多约 43 万次/)
  })
})
