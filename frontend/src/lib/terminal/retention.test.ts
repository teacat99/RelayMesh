// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { PrunePreview, RecordEncryptionView, RetentionView } from '../../api/terminal'
import {
  DAYS_FALLBACK,
  encryptionSourceLine,
  fmtWhen,
  parseDays,
  parsePruneConfirmRequired,
  pruneConfirmDescription,
  prunePreviewText,
  recordDaysDefaultText,
  recordDaysText,
  runDaysDefaultText,
  shortenRunDaysDescription,
  sourceBadge,
  supportsEncryptSwitch,
  supportsRetentionEdit,
  tightenRecordDaysDescription,
  tightensRecordDays,
} from './retention'

const lim = { min: 1, max: 3650 }

describe('parseDays', () => {
  it('接受范围内的整数，容忍千分位逗号与空格', () => {
    assert.deepEqual(parseDays('30', lim, false), { ok: true, value: 30 })
    assert.deepEqual(parseDays(' 1,000 ', lim, false), { ok: true, value: 1000 })
    assert.deepEqual(parseDays('1', lim, false), { ok: true, value: 1 })
    assert.deepEqual(parseDays('3650', lim, false), { ok: true, value: 3650 })
  })

  it('0 只在 allowZero 时合法', () => {
    assert.deepEqual(parseDays('0', lim, true), { ok: true, value: 0 })
    assert.deepEqual(parseDays('00', lim, true), { ok: true, value: 0 })
    const r = parseDays('0', lim, false)
    assert.equal(r.ok, false)
    if (!r.ok) assert.ok(!r.message.includes('填 0'), r.message)
  })

  it('拒绝越界、小数、负数、空与非数字', () => {
    for (const bad of ['3651', '5000', '1.5', '-3', '', '   ', 'abc', '1e3', '0x10', '３０']) {
      assert.equal(parseDays(bad, lim, true).ok, false, JSON.stringify(bad))
      assert.equal(parseDays(bad, lim, false).ok, false, JSON.stringify(bad))
    }
    assert.equal(parseDays('99999999999999999999', lim, true).ok, false)
  })

  it('越界的提示里写明范围；allowZero 时说明 0 的含义，并可换说法', () => {
    const a = parseDays('3651', lim, false)
    assert.ok(!a.ok && a.message === '应在 1–3650 天之间', JSON.stringify(a))
    const b = parseDays('3651', lim, true)
    assert.ok(!b.ok && b.message === '应在 1–3650 天之间，或填 0 表示不额外限制', JSON.stringify(b))
    const c = parseDays('3651', lim, true, '所有已结束的记录')
    assert.ok(!c.ok && c.message === '应在 1–3650 天之间，或填 0 表示所有已结束的记录', JSON.stringify(c))
    const d = parseDays('x', lim, true)
    assert.ok(!d.ok && d.message === '请输入整数', JSON.stringify(d))
  })

  it('兜底范围与后端一致', () => {
    assert.deepEqual(DAYS_FALLBACK, { min: 1, max: 3650 })
  })
})

describe('tightensRecordDays', () => {
  it('从不额外限制改成有限、或把天数调小，都算收紧（主机会丢更早的记录）', () => {
    assert.equal(tightensRecordDays(0, 30), true)
    assert.equal(tightensRecordDays(0, 3650), true)
    assert.equal(tightensRecordDays(30, 7), true)
    assert.equal(tightensRecordDays(30, 29), true)
  })

  it('不变、放宽、取消限制都不算收紧', () => {
    assert.equal(tightensRecordDays(30, 30), false)
    assert.equal(tightensRecordDays(30, 31), false)
    assert.equal(tightensRecordDays(30, 90), false)
    assert.equal(tightensRecordDays(30, 0), false)
    assert.equal(tightensRecordDays(0, 0), false)
  })
})

describe('来源与默认值的文案', () => {
  it('sourceBadge：界面里设置的与默认的分开；旧版没有来源字段按默认处理', () => {
    assert.deepEqual(sourceBadge('ui'), { text: '在这里设置', fromUi: true })
    assert.deepEqual(sourceBadge('env'), { text: '默认', fromUi: false })
    assert.deepEqual(sourceBadge(undefined), { text: '默认', fromUi: false })
  })

  it('recordDaysText 与 recordDaysDefaultText', () => {
    assert.equal(recordDaysText(30), '30 天（上限）')
    assert.ok(recordDaysText(0).includes('不额外限制'))
    assert.ok(recordDaysDefaultText(14).startsWith('14 天'))
    assert.ok(recordDaysDefaultText(14).includes('RELAYMESH_TERMINAL_RECORD_DAYS'))
    assert.equal(recordDaysDefaultText(0), '不额外限制（环境变量没有设置）')
    assert.equal(runDaysDefaultText(30), '30 天（内置默认）')
  })

  it('tightenRecordDaysDescription 写明天数与无法恢复', () => {
    const t = tightenRecordDaysDescription(7)
    assert.ok(t.includes('7 天'), t)
    assert.ok(t.includes('永久删除') && t.includes('无法恢复'), t)
  })
})

function retentionView(over: Partial<RetentionView> = {}): RetentionView {
  return {
    record_off: false,
    record_days: 30,
    record_session_mb: 0,
    record_host_mb: 0,
    index_days: 30,
    run_days: 30,
    ...over,
  } as RetentionView
}

function encView(over: Partial<RecordEncryptionView> = {}): RecordEncryptionView {
  return { switch: false, state: 'off', source: '', key_id: '', seal_failures: 0, ...over }
}

describe('旧版 Hub 的识别', () => {
  it('supportsRetentionEdit 需要两个来源字段都在', () => {
    assert.equal(supportsRetentionEdit(null), false)
    assert.equal(supportsRetentionEdit(undefined), false)
    assert.equal(supportsRetentionEdit(retentionView()), false)
    assert.equal(supportsRetentionEdit(retentionView({ record_days_source: 'env' })), false)
    assert.equal(supportsRetentionEdit(retentionView({ run_days_source: 'ui' })), false)
    assert.equal(supportsRetentionEdit(retentionView({ record_days_source: 'env', run_days_source: 'ui' })), true)
  })

  it('supportsEncryptSwitch 看状态里有没有 overridden（false 也算有）', () => {
    assert.equal(supportsEncryptSwitch(null), false)
    assert.equal(supportsEncryptSwitch(undefined), false)
    assert.equal(supportsEncryptSwitch(encView()), false)
    assert.equal(supportsEncryptSwitch(encView({ overridden: false })), true)
    assert.equal(supportsEncryptSwitch(encView({ overridden: true })), true)
  })
})

describe('encryptionSourceLine', () => {
  it('在界面里设置的：写明当前状态与环境变量的默认', () => {
    const a = encryptionSourceLine(encView({ switch: true, overridden: true, env_default: false }))
    assert.ok(a.includes('在这里设置为开启') && a.includes('默认是关闭'), a)
    const b = encryptionSourceLine(encView({ switch: false, overridden: true, env_default: true }))
    assert.ok(b.includes('在这里设置为关闭') && b.includes('默认是开启'), b)
  })

  it('没覆盖：按环境变量', () => {
    assert.equal(encryptionSourceLine(encView({ switch: true, overridden: false, env_default: true })), '按环境变量 RELAYMESH_RECORD_ENCRYPT（开启）')
    assert.equal(encryptionSourceLine(encView({ switch: false, overridden: false, env_default: false })), '按环境变量 RELAYMESH_RECORD_ENCRYPT（关闭）')
  })
})

describe('fmtWhen', () => {
  it('没有或无法解析给破折号', () => {
    assert.equal(fmtWhen(undefined), '—')
    assert.equal(fmtWhen(null), '—')
    assert.equal(fmtWhen(''), '—')
    assert.equal(fmtWhen('not a date'), '—')
  })

  it('按本地时区精确到分钟', () => {
    const iso = '2026-03-04T05:06:07Z'
    const d = new Date(iso)
    const p2 = (n: number) => String(n).padStart(2, '0')
    assert.equal(fmtWhen(iso), `${d.getFullYear()}-${p2(d.getMonth() + 1)}-${p2(d.getDate())} ${p2(d.getHours())}:${p2(d.getMinutes())}`)
  })
})

function preview(over: Partial<PrunePreview> = {}): PrunePreview {
  return { older_than_days: 7, cutoff: '2026-12-01T00:00:00Z', count: 3, sealed: 0, oldest: '2026-11-01T00:00:00Z', newest: '2026-11-20T00:00:00Z', total: 6, active: 2, ...over }
}

describe('清理预览的文案', () => {
  it('没有可清理的：说明库里总数与不会被清理的进行中记录', () => {
    const t = prunePreviewText(preview({ count: 0, oldest: null, newest: null }))
    assert.ok(t.startsWith('没有已结束且超过 7 天的运行记录'), t)
    assert.ok(t.includes('库里共 6 条') && t.includes('2 条进行中或待批准'), t)
  })

  it('有可清理的：条数、范围、最早与最晚、不受影响的条数', () => {
    const t = prunePreviewText(preview())
    assert.ok(t.startsWith('将永久删除 3 条已结束且超过 7 天的运行记录'), t)
    assert.ok(t.includes(`最早 ${fmtWhen('2026-11-01T00:00:00Z')}`) && t.includes(`最晚 ${fmtWhen('2026-11-20T00:00:00Z')}`), t)
    assert.ok(t.includes('库里共 6 条') && t.includes('2 条不受影响'), t)
    assert.ok(!t.includes('已加密'), t)
  })

  it('有已加密的：带上条数', () => {
    assert.ok(prunePreviewText(preview({ sealed: 2 })).includes('，其中 2 条已加密'))
  })

  it('0 天 = 所有已结束的，不写「超过」', () => {
    const t = prunePreviewText(preview({ older_than_days: 0, count: 4 }))
    assert.ok(t.startsWith('将永久删除 4 条已结束的运行记录'), t)
    assert.ok(!t.includes('超过'), t)
    assert.ok(prunePreviewText(preview({ older_than_days: 0, count: 0 })).startsWith('没有已结束的运行记录'))
  })

  it('二次确认的文案写明条数、范围与无法恢复', () => {
    const t = pruneConfirmDescription(preview({ sealed: 1 }))
    assert.ok(t.includes('3 条已结束且超过 7 天的模型运行记录'), t)
    assert.ok(t.includes('（其中 1 条已加密）'), t)
    assert.ok(t.includes('无法恢复') && t.includes('进行中与待批准'), t)
    assert.ok(!pruneConfirmDescription(preview()).includes('已加密'))
  })
})

describe('parsePruneConfirmRequired', () => {
  const body = { would_delete: 3, sealed: 1, oldest: '2026-11-01T00:00:00Z', newest: '2026-11-20T00:00:00Z', run_days: 7, cutoff: '2026-11-26T00:00:00Z' }

  it('只认 prune_confirm_required', () => {
    assert.equal(parsePruneConfirmRequired('unlock_required', body), null)
    assert.equal(parsePruneConfirmRequired('', body), null)
    assert.equal(parsePruneConfirmRequired('prune_changed', body), null)
  })

  it('取出条数、天数与时间范围', () => {
    assert.deepEqual(parsePruneConfirmRequired('prune_confirm_required', body), {
      runDays: 7,
      wouldDelete: 3,
      sealed: 1,
      oldest: '2026-11-01T00:00:00Z',
      newest: '2026-11-20T00:00:00Z',
    })
  })

  it('缺字段、条数不是正数、天数不是数字都当作不是这种响应', () => {
    assert.equal(parsePruneConfirmRequired('prune_confirm_required', {}), null)
    assert.equal(parsePruneConfirmRequired('prune_confirm_required', { ...body, would_delete: 0 }), null)
    assert.equal(parsePruneConfirmRequired('prune_confirm_required', { ...body, would_delete: -2 }), null)
    assert.equal(parsePruneConfirmRequired('prune_confirm_required', { ...body, would_delete: 'x' }), null)
    assert.equal(parsePruneConfirmRequired('prune_confirm_required', { ...body, run_days: 'x' }), null)
    const { run_days: _omit, ...noDays } = body
    assert.equal(parsePruneConfirmRequired('prune_confirm_required', noDays), null)
  })

  it('没有 sealed 与时间时给 0 与 null', () => {
    assert.deepEqual(parsePruneConfirmRequired('prune_confirm_required', { would_delete: 2, run_days: 14 }), {
      runDays: 14,
      wouldDelete: 2,
      sealed: 0,
      oldest: null,
      newest: null,
    })
    const c = parsePruneConfirmRequired('prune_confirm_required', { would_delete: 2, run_days: 14, oldest: 5, newest: '' })
    assert.ok(c && c.oldest === null && c.newest === null)
  })

  it('缩短保留期的确认文案写明新天数、条数、时间范围与立刻删除', () => {
    const c = parsePruneConfirmRequired('prune_confirm_required', body)
    assert.ok(c)
    const t = shortenRunDaysDescription(c)
    assert.ok(t.includes('改成 7 天后') && t.includes('3 条已结束的模型运行记录'), t)
    assert.ok(t.includes('（其中 1 条已加密）'), t)
    assert.ok(t.includes(fmtWhen('2026-11-01T00:00:00Z')) && t.includes(fmtWhen('2026-11-20T00:00:00Z')), t)
    assert.ok(t.includes('立刻永久删除') && t.includes('无法恢复'), t)
    const plain = parsePruneConfirmRequired('prune_confirm_required', { ...body, sealed: 0 })
    assert.ok(plain && !shortenRunDaysDescription(plain).includes('已加密'))
  })
})
