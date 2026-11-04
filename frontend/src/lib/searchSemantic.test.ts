// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { SemanticConfig, SemanticKeyView, SemanticLimits, SemanticUsageView } from '../api/searchSemantic'
import {
  TEST_SENTENCE,
  buildUpdate,
  describeKey,
  describeTest,
  dayCost,
  describeUsage,
  formFromConfig,
  formWithDefaults,
  formatCount,
  isDirty,
  normalizeUrl,
  parseCount,
  parseDecimal,
  parsePrice,
  riskNotes,
  testHeadline,
  testKindLabel,
  validateForm,
  validateKeyInput
} from './searchSemantic'

const saved: SemanticConfig = {
  base_url: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
  model: 'qwen3.7-text-embedding',
  dimensions: 1024,
  batch_size: 10,
  timeout_seconds: 60,
  daily_token_cap: 1_000_000,
  allow_private: false,
  min_score: 0.5,
  price_per_million: 0,
  price_currency: ''
}

const limits: SemanticLimits = {
  min_dimensions: 16,
  max_dimensions: 4096,
  max_batch_size: 25,
  min_timeout_seconds: 5,
  max_timeout_seconds: 300,
  min_daily_token_cap: 1000,
  max_daily_token_cap: 10_000_000_000,
  min_key_len: 8,
  max_key_len: 512,
  min_min_score: 0.2,
  max_min_score: 0.9,
  max_price_per_million: 1_000_000,
  max_currency_len: 8
}

const keyBase: SemanticKeyView = { state: 'none', has_key: false, vault_available: true }

describe('表单与改动', () => {
  it('formFromConfig 把数字变成字符串，且不含密钥', () => {
    const f = formFromConfig(saved)
    assert.deepEqual(f, {
      baseUrl: saved.base_url,
      model: saved.model,
      dimensions: '1024',
      batchSize: '10',
      timeoutSeconds: '60',
      dailyTokenCap: '1000000',
      allowPrivate: false,
      minScore: '0.5',
      pricePerMillion: '',
      priceCurrency: ''
    })
    assert.ok(!Object.keys(f).some(k => /key|secret|token$/i.test(k) && k !== 'dailyTokenCap'), '表单里不应有密钥字段')
  })

  it('parseCount 只接受十进制非负整数', () => {
    assert.equal(parseCount('0'), 0)
    assert.equal(parseCount(' 512 '), 512)
    assert.equal(parseCount('007'), 7)
    for (const bad of ['', ' ', '-1', '1.5', '1e3', '0x10', 'abc', '١٢٣', '1 2', '9'.repeat(16)]) {
      assert.equal(parseCount(bad), null, JSON.stringify(bad))
    }
  })

  it('normalizeUrl 去首尾空白与末尾斜杠', () => {
    assert.equal(normalizeUrl('  https://a.com/v1/// '), 'https://a.com/v1')
    assert.equal(normalizeUrl('https://a.com'), 'https://a.com')
  })

  it('没改动时 buildUpdate 为空、不脏', () => {
    const f = formFromConfig(saved)
    assert.deepEqual(buildUpdate(f, saved), {})
    assert.equal(isDirty(f, saved), false)
  })

  it('只提交改动的字段', () => {
    const f = formFromConfig(saved)
    f.model = ' text-embedding-v4 '
    f.dimensions = '512'
    f.allowPrivate = true
    assert.deepEqual(buildUpdate(f, saved), { model: 'text-embedding-v4', dimensions: 512, allow_private: true })
    assert.equal(isDirty(f, saved), true)
  })

  it('多敲的末尾斜杠和空白不算改动', () => {
    const f = formFromConfig(saved)
    f.baseUrl = ` ${saved.base_url}/ `
    f.model = ` ${saved.model} `
    f.batchSize = ' 10 '
    assert.deepEqual(buildUpdate(f, saved), {})
    assert.equal(isDirty(f, saved), false)
  })

  it('还没法解析的数字：不进更新，但表单算脏（要让人看见有改动没保存）', () => {
    const f = formFromConfig(saved)
    f.dimensions = 'abc'
    assert.deepEqual(buildUpdate(f, saved), {})
    assert.equal(isDirty(f, saved), true)
  })

  it('0 是合法取值（用服务默认维度 / 不限额度），能被提交', () => {
    const f = formFromConfig(saved)
    f.dimensions = '0'
    f.dailyTokenCap = '0'
    assert.deepEqual(buildUpdate(f, saved), { dimensions: 0, daily_token_cap: 0 })
  })

  it('相似度下限与单价：改了才提交，0.5 与 0.50 是同一个数，没设单价时输入框留空', () => {
    const f = formFromConfig(saved)
    assert.equal(f.minScore, '0.5')
    assert.equal(f.pricePerMillion, '')
    f.minScore = '0.50'
    assert.deepEqual(buildUpdate(f, saved), {}, '0.50 与 0.5 相同')
    assert.equal(isDirty(f, saved), false)
    f.minScore = ' 0.62 '
    f.pricePerMillion = '0.5'
    f.priceCurrency = ' ¥ '
    assert.deepEqual(buildUpdate(f, saved), { min_score: 0.62, price_per_million: 0.5, price_currency: '¥' })
    assert.equal(isDirty(f, saved), true)
  })

  it('已设单价后：清空输入框 = 把单价改回 0；币种单独改也能提交', () => {
    const priced: SemanticConfig = { ...saved, price_per_million: 0.5, price_currency: '¥' }
    const f = formFromConfig(priced)
    assert.equal(f.pricePerMillion, '0.5')
    assert.equal(f.priceCurrency, '¥')
    assert.deepEqual(buildUpdate(f, priced), {})
    assert.equal(isDirty(f, priced), false)
    f.pricePerMillion = ''
    assert.deepEqual(buildUpdate(f, priced), { price_per_million: 0 })
    assert.equal(isDirty(f, priced), true)
    const g = formFromConfig(priced)
    g.priceCurrency = '$'
    assert.deepEqual(buildUpdate(g, priced), { price_currency: '$' })
  })

  it('下限与单价没法解析时：不进更新，但表单算脏', () => {
    for (const [field, bad] of [['minScore', 'abc'], ['minScore', '0,5'], ['pricePerMillion', '-1'], ['pricePerMillion', '1e3']] as const) {
      const f = formFromConfig(saved)
      f[field] = bad
      assert.deepEqual(buildUpdate(f, saved), {}, `${field}=${bad}`)
      assert.equal(isDirty(f, saved), true, `${field}=${bad}`)
    }
  })

  it('parseDecimal / parsePrice：非负小数、最多 6 位小数；价格留空算 0', () => {
    assert.equal(parseDecimal('0.5'), 0.5)
    assert.equal(parseDecimal(' 12 '), 12)
    assert.equal(parseDecimal('0.000001'), 0.000001)
    for (const bad of ['', '.5', '5.', '-0.1', '1e2', '0,5', '0.1234567', 'abc', '1 2', '9'.repeat(10)]) {
      assert.equal(parseDecimal(bad), null, JSON.stringify(bad))
    }
    assert.equal(parsePrice(''), 0)
    assert.equal(parsePrice('   '), 0)
    assert.equal(parsePrice('2.5'), 2.5)
    assert.equal(parsePrice('x'), null)
  })

  it('formWithDefaults 回到出厂默认（含关闭 allow_private），但不是保存', () => {
    const defaults = { ...saved }
    const f = formWithDefaults(defaults)
    assert.deepEqual(f, formFromConfig(defaults))
    const custom = { ...saved, model: 'x', allow_private: true }
    assert.equal(isDirty(f, custom), true)
  })
})

describe('validateForm', () => {
  const ok = () => formFromConfig(saved)

  it('合法的表单没有问题', () => {
    assert.equal(validateForm(ok(), limits), '')
  })

  it('服务地址与模型名不能为空；其余规则交给服务端', () => {
    let f = ok()
    f.baseUrl = '  /'
    assert.match(validateForm(f, limits), /服务地址不能为空/)
    f = ok()
    f.model = '  '
    assert.match(validateForm(f, limits), /模型名不能为空/)
    // 客户端不替服务端判断协议 / 内网：这些交给服务端给出准确的提示
    f = ok()
    f.baseUrl = 'http://example.com/v1'
    assert.equal(validateForm(f, limits), '')
  })

  it('维度：0 或在范围内', () => {
    for (const v of ['0', '16', '4096', '1024']) {
      const f = ok()
      f.dimensions = v
      assert.equal(validateForm(f, limits), '', v)
    }
    for (const v of ['1', '15', '4097', '-5']) {
      const f = ok()
      f.dimensions = v
      assert.match(validateForm(f, limits), /向量维度/, v)
    }
    const f = ok()
    f.dimensions = ''
    assert.match(validateForm(f, limits), /整数/)
  })

  it('批大小、超时、每日上限的范围取自服务端 limits', () => {
    let f = ok()
    f.batchSize = '0'
    assert.match(validateForm(f, limits), /批大小要在 1–25/)
    f = ok()
    f.batchSize = '26'
    assert.match(validateForm(f, limits), /批大小/)
    f = ok()
    f.timeoutSeconds = '4'
    assert.match(validateForm(f, limits), /超时要在 5–300/)
    f = ok()
    f.dailyTokenCap = '999'
    assert.match(validateForm(f, limits), /每日 token 上限/)
    f = ok()
    f.dailyTokenCap = '0'
    assert.equal(validateForm(f, limits), '')
    // 换一套范围，提示随之变化
    f = ok()
    f.batchSize = '11'
    assert.equal(validateForm(f, { ...limits, max_batch_size: 10 }).includes('1–10'), true)
  })

  it('相似度下限：范围取自服务端 limits，边界合法', () => {
    for (const v of ['0.2', '0.20', '0.5', '0.9', '0.90']) {
      const f = ok()
      f.minScore = v
      assert.equal(validateForm(f, limits), '', v)
    }
    for (const v of ['0.19', '0.91', '1', '0', '', 'abc', '-0.5']) {
      const f = ok()
      f.minScore = v
      assert.match(validateForm(f, limits), /相似度下限要填 0\.20–0\.90/, JSON.stringify(v))
    }
    const f = ok()
    f.minScore = '0.95'
    assert.equal(validateForm(f, { ...limits, max_min_score: 0.99 }), '', '换一套范围随之变化')
  })

  it('单价与币种：留空不估算；填了单价必须有币种；币种不能有空白、不能太长', () => {
    let f = ok()
    assert.equal(validateForm(f, limits), '', '默认（不估算）合法')
    f = ok()
    f.pricePerMillion = '0.5'
    assert.match(validateForm(f, limits), /填了单价，请同时填币种标记/)
    f.priceCurrency = '¥'
    assert.equal(validateForm(f, limits), '')
    f.pricePerMillion = '0'
    f.priceCurrency = ''
    assert.equal(validateForm(f, limits), '', '单价 0 时币种可以空')
    for (const v of ['-1', 'abc', '1000001', '1e3']) {
      f = ok()
      f.pricePerMillion = v
      f.priceCurrency = '$'
      assert.match(validateForm(f, limits), /单价要填 0–1,000,000/, v)
    }
    f = ok()
    f.pricePerMillion = '1'
    f.priceCurrency = 'A B'
    assert.match(validateForm(f, limits), /空白或控制字符/)
    f.priceCurrency = '人民币人民币人民币'
    assert.match(validateForm(f, limits), /币种标记最多 8 个字符/)
    f.priceCurrency = '人民币人民币人民'
    assert.equal(validateForm(f, limits), '', '恰好 8 个字符合法')
  })
})

describe('riskNotes', () => {
  it('默认没有提示', () => {
    assert.deepEqual(riskNotes(formFromConfig(saved)), [])
  })
  it('打开 allow_private 要警告明文与不再检查目标地址', () => {
    const f = formFromConfig(saved)
    f.allowPrivate = true
    const notes = riskNotes(f)
    assert.equal(notes.length, 1)
    assert.match(notes[0], /明文/)
    assert.match(notes[0], /内网或本机/)
  })
  it('地址是 http:// 而没打开 allow_private：提醒保存会被拒绝', () => {
    const f = formFromConfig(saved)
    f.baseUrl = 'HTTP://example.com/v1'
    assert.match(riskNotes(f)[0], /默认只允许 https/)
  })
})

describe('validateKeyInput', () => {
  it('合法的密钥通过（两端空白会被忽略）', () => {
    assert.equal(validateKeyInput('  sk-abcdef0123456789  ', limits), '')
  })
  it('空、太短、太长、含空白 / 中文 / 不可见字符都有各自的提示，且提示里不含密钥', () => {
    assert.match(validateKeyInput('', limits), /请先粘贴/)
    assert.match(validateKeyInput('   ', limits), /请先粘贴/)
    assert.match(validateKeyInput('short', limits), /太短（至少 8/)
    assert.match(validateKeyInput('a'.repeat(513), limits), /太长（最多 512/)
    const withSpace = 'sk-has space-inside-0123'
    const msg = validateKeyInput(withSpace, limits)
    assert.match(msg, /空白、中文或不可见字符/)
    assert.ok(!msg.includes('has space'), '提示不得回显密钥')
    assert.match(validateKeyInput('密钥密钥密钥密钥密钥', limits), /不可见字符/)
    assert.match(validateKeyInput('sk-abc\u200bdef01234', limits), /不可见字符/)
  })
})

describe('describeKey', () => {
  it('没有密钥', () => {
    const d = describeKey(keyBase)
    assert.equal(d.tone, 'none')
    assert.equal(d.label, '未保存')
    assert.match(d.detail, /只写不读/)
  })

  it('保管库不可用：说明原因，提示用数据库文件启动', () => {
    const d = describeKey({ ...keyBase, vault_available: false })
    assert.equal(d.tone, 'warn')
    assert.match(d.detail, /持久数据目录/)
  })

  it('可用：只显示服务端给的末四位，并写明密钥只会发给哪台主机', () => {
    const d = describeKey({ state: 'ok', has_key: true, last4: 'wxyz', bound_host: 'dashscope.aliyuncs.com:443', vault_available: true })
    assert.equal(d.tone, 'ok')
    assert.equal(d.label, '已保存 ••••wxyz')
    assert.match(d.detail, /dashscope\.aliyuncs\.com:443/)
    assert.match(d.detail, /不会再显示/)
    // 短密钥服务端不给末四位：界面也不显示任何尾巴
    assert.equal(describeKey({ state: 'ok', has_key: true, bound_host: 'a:443', vault_available: true }).label, '已保存')
  })

  it('主机不一致：警告，并说明密钥不会被使用', () => {
    const d = describeKey({ state: 'host_mismatch', has_key: true, last4: 'wxyz', bound_host: 'old.example.com:443', vault_available: true })
    assert.equal(d.tone, 'warn')
    assert.match(d.detail, /old\.example\.com:443/)
    assert.match(d.detail, /不会被使用/)
    assert.ok(!d.label.includes('wxyz'), '不可用的密钥不显示末四位')
  })

  it('无法解开：按原因给出不同的指引', () => {
    const base = { state: 'unreadable', has_key: true, vault_available: true } as const
    assert.match(describeKey({ ...base, reason: 'no_master_key' }).detail, /master\.key.*不存在/)
    assert.match(describeKey({ ...base, reason: 'bad_master_key' }).detail, /内容无效/)
    assert.match(describeKey({ ...base, reason: 'cannot_open' }).detail, /不匹配或密文被改动/)
    assert.equal(describeKey({ ...base }).tone, 'bad')
  })
})

describe('describeTest', () => {
  it('成功：用服务端的完整说明', () => {
    const d = describeTest({ ok: true, kind: 'ok', message: '连接成功：返回 1024 维向量，耗时 120 毫秒，用了 7 个 token' })
    assert.equal(d.ok, true)
    assert.equal(d.label, '连接成功')
    assert.match(d.text, /1024 维/)
    assert.equal(d.warning, '')
  })
  it('成功但有警告（维度不一致）', () => {
    const d = describeTest({ ok: true, kind: 'ok', message: 'm', warning: ' 服务返回的是 1024 维 ' })
    assert.equal(d.warning, '服务返回的是 1024 维')
  })
  it('失败：标签按类别，说明用服务端的话', () => {
    const d = describeTest({ ok: false, kind: 'auth', message: '鉴权失败（HTTP 401）' })
    assert.equal(d.ok, false)
    assert.equal(d.label, '鉴权失败')
    assert.equal(d.text, '鉴权失败（HTTP 401）')
  })
  it('没有说明时有兜底；不认识的类别也有标签', () => {
    assert.equal(describeTest({ ok: false, kind: 'auth', message: '  ' }).text, '测试失败，原因未知')
    assert.equal(testKindLabel('something_new'), '失败（something_new）')
    assert.equal(testKindLabel(''), '失败')
    for (const k of ['no_key', 'host_mismatch', 'unreadable', 'vault_unavailable', 'blocked', 'tls', 'timeout']) {
      assert.ok(!testKindLabel(k).startsWith('失败（'), k)
    }
  })
  it('结果条上的那一句：说明已经以标签开头就不再重复标签', () => {
    const ok = describeTest({ ok: true, kind: 'ok', message: '连接成功：返回 16 维向量，耗时 3 毫秒，用了 7 个 token' })
    assert.equal(testHeadline(ok), '连接成功：返回 16 维向量，耗时 3 毫秒，用了 7 个 token')
    const auth = describeTest({ ok: false, kind: 'auth', message: '服务拒绝了这把密钥（HTTP 401）' })
    assert.equal(testHeadline(auth), '鉴权失败：服务拒绝了这把密钥（HTTP 401）')
    const noKey = describeTest({ ok: false, kind: 'no_key', message: '还没有保存 API Key：先在上面粘贴并保存' })
    assert.equal(testHeadline(noKey), '没有密钥：还没有保存 API Key：先在上面粘贴并保存')
    assert.equal(testHeadline({ label: '超时', text: '  超时：等了 60 秒  ' }), '超时：等了 60 秒')
  })
  it('界面如实写出测试会发出的那一句话', () => {
    assert.equal(TEST_SENTENCE, 'RelayMesh embedding connection test')
  })
})

describe('describeUsage', () => {
  const usage = (p: Partial<SemanticUsageView> = {}): SemanticUsageView => ({
    day: '2026-10-26',
    today: { day: '2026-10-26', requests: 3, tokens: 250_000, errors: 1 },
    cap: 1_000_000,
    remaining: 750_000,
    totals: { requests: 12, tokens: 1_234_567, errors: 2 },
    ...p
  })

  it('有上限：给出今天、剩余、累计与百分比', () => {
    const d = describeUsage(usage())
    assert.match(d.today, /2026-10-26/)
    assert.match(d.today, /3 次请求/)
    assert.match(d.today, /250,000 token/)
    assert.match(d.today, /失败 1 次/)
    assert.match(d.quota, /1,000,000 token，今天还剩 750,000/)
    assert.match(d.totals, /12 次请求 · 1,234,567 token，失败 2 次/)
    assert.equal(d.percent, 25)
    assert.equal(d.exhausted, false)
  })

  it('不限额度：没有百分比', () => {
    const d = describeUsage(usage({ cap: 0, remaining: null }))
    assert.equal(d.quota, '每日上限：不限')
    assert.equal(d.percent, null)
    assert.equal(d.exhausted, false)
  })

  it('用尽：标记 exhausted，百分比封顶 100', () => {
    const d = describeUsage(usage({ today: { day: '2026-10-26', requests: 9, tokens: 1_500_000, errors: 0 }, remaining: 0 }))
    assert.equal(d.percent, 100)
    assert.equal(d.exhausted, true)
    assert.ok(!d.today.includes('失败'))
  })

  it('没设单价：不显示费用，文字与原来一模一样', () => {
    const d = describeUsage(usage())
    assert.equal(d.costToday, '')
    assert.equal(d.costTotals, '')
    assert.ok(!d.today.includes('¥') && !d.totals.includes('¥'))
    assert.deepEqual(describeUsage(usage(), null), d)
  })

  it('设了单价：今天与累计带上估算费用，额度仍按 token 算', () => {
    const price = { perMillion: 0.5, currency: '¥' }
    const d = describeUsage(usage(), price)
    assert.equal(d.costToday, '约 ¥0.13') // 250,000 token × ¥0.5/百万 = ¥0.125 → 两位小数
    assert.equal(d.costTotals, '约 ¥0.62') // 1,234,567 token × ¥0.5/百万 = ¥0.617
    assert.match(d.today, /250,000 token，其中失败 1 次 · 约 ¥0\.13$/)
    assert.match(d.totals, /1,234,567 token，失败 2 次 · 约 ¥0\.62$/)
    // 额度、百分比不受价格影响
    const plain = describeUsage(usage())
    assert.equal(d.quota, plain.quota)
    assert.equal(d.percent, plain.percent)
    assert.equal(d.exhausted, plain.exhausted)
  })

  it('dayCost：逐日用量的费用；没有单价为空', () => {
    assert.equal(dayCost({ tokens: 3_231_781 }, { perMillion: 0.5, currency: '¥' }), '约 ¥1.62')
    assert.equal(dayCost({ tokens: 3_231_781 }, null), '')
    assert.equal(dayCost({ tokens: 0 }, { perMillion: 0.5, currency: '$' }), '$0.00')
  })

  it('formatCount 容忍异常值', () => {
    assert.equal(formatCount(1234567), '1,234,567')
    assert.equal(formatCount(Number.NaN), '0')
    assert.equal(formatCount(12.9), '12')
  })
})
