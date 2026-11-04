// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { SearchKind } from '../api/search'
import type { SemanticIncomplete, SemanticIncompleteItem, SemanticKindStat, SemanticProjectStatus, SemanticStatus } from '../api/searchSemantic'
import {
  INCOMPLETE_REASON_LABEL,
  INCOMPLETE_REASON_ORDER,
  KIND_ORDER,
  TOKENS_PER_CHAR,
  clearConfirmLines,
  coveragePercent,
  daysToFinish,
  describeState,
  enableBlocker,
  enableConfirmLines,
  formatBytes,
  formatTokens,
  hostLabel,
  incompleteCount,
  incompleteMoreNote,
  incompleteProjects,
  incompleteReasonText,
  incompleteSummary,
  isBusyState,
  mergeStatus,
  normalizeKinds,
  planScopeChange,
  projectLine,
  rebuildConfirmLines,
  scopeConfirmLines,
  scopeDirty,
  sendsNewContent,
  toggleKind,
  toggleProject,
  tokensFromChars,
  totalEstTokens
} from './searchSemanticRun'

const zero: SemanticKindStat = { count: 0, chars: 0 }

function project(id: number, name: string, enabled: boolean, kinds: Partial<Record<SearchKind, SemanticKindStat>>, extra: Partial<SemanticProjectStatus> = {}): SemanticProjectStatus {
  return {
    id,
    name,
    slug: name,
    enabled,
    eligible: 0,
    covered: 0,
    chars: 0,
    est_tokens: 0,
    pending_tokens: 0,
    kinds: { doc: zero, task: zero, confirm: zero, session: zero, message: zero, chat: zero, ...kinds },
    ...extra
  }
}

const projects = [
  project(1, '甲', true, { doc: { count: 10, chars: 10_000 }, task: { count: 5, chars: 1_000 } }, { eligible: 15, covered: 15, est_tokens: 8800 }),
  project(2, '乙', false, { doc: { count: 20, chars: 50_000 }, chat: { count: 3, chars: 2_000 } }),
  project(3, '丙', false, {})
]

function status(over: Partial<SemanticStatus> = {}): SemanticStatus {
  return {
    state: 'idle',
    enabled: true,
    paused: false,
    kinds: [...KIND_ORDER],
    project_ids: [1],
    sig: 'm|1024',
    entries: 0,
    skipped: 0,
    failed: 0,
    stale_entries: 0,
    truncated: 0,
    chunks: 0,
    vec_bytes: 0,
    max_chunks: 200_000,
    eligible: 0,
    covered: 0,
    pending: 0,
    pending_tokens: 0,
    progress_done: 0,
    progress_total: 0,
    index_loaded: false,
    index_entries: 0,
    index_chunks: 0,
    index_bytes: 0,
    chunks_per_minute: 1000,
    queries_per_minute: 30,
    min_score: 0.5,
    all_kinds: [...KIND_ORDER],
    ...over
  }
}

describe('格式', () => {
  it('formatBytes 在各量级上取合适的单位与位数', () => {
    assert.equal(formatBytes(0), '0 B')
    assert.equal(formatBytes(-5), '0 B')
    assert.equal(formatBytes(Number.NaN), '0 B')
    assert.equal(formatBytes(512), '512 B')
    assert.equal(formatBytes(1024), '1.00 KB')
    assert.equal(formatBytes(1536), '1.50 KB')
    assert.equal(formatBytes(10 * 1024 * 1024), '10.0 MB')
    assert.equal(formatBytes(250 * 1024 * 1024), '250 MB')
    assert.equal(formatBytes(3 * 1024 ** 3), '3.00 GB')
  })

  it('formatTokens：小数字原样，万以上用「万」，亿以上用「亿」', () => {
    assert.equal(formatTokens(0), '0')
    assert.equal(formatTokens(-1), '0')
    assert.equal(formatTokens(999), '999')
    assert.equal(formatTokens(9_999), (9_999).toLocaleString('zh-CN'))
    assert.equal(formatTokens(12_345), '1.2 万')
    assert.equal(formatTokens(2_500_000), '250 万')
    assert.equal(formatTokens(250_000_000), '2.5 亿')
  })

  it('coveragePercent：没有条目时是 null，不会超过 100，向下取整', () => {
    assert.equal(coveragePercent(0, 0), null)
    assert.equal(coveragePercent(5, 0), null)
    assert.equal(coveragePercent(0, 10), 0)
    assert.equal(coveragePercent(1, 3), 33)
    assert.equal(coveragePercent(99, 100), 99)
    assert.equal(coveragePercent(120, 100), 100)
    assert.equal(coveragePercent(-3, 10), 0)
  })

  it('tokensFromChars 与服务端的系数一致，且是向下取整的非负数', () => {
    assert.equal(TOKENS_PER_CHAR, 0.8)
    assert.equal(tokensFromChars(1000), 800)
    assert.equal(tokensFromChars(7), 5)
    assert.equal(tokensFromChars(-10), 0)
  })
})

describe('状态说明', () => {
  it('每个状态都有标签、说明与色调；出错类状态把服务端给的原因带进说明', () => {
    const states = ['off', 'no_project', 'no_kinds', 'paused', 'attention', 'no_key', 'needs_dims', 'needs_rebuild', 'idle', 'running', 'retry', 'budget', 'full'] as const
    for (const s of states) {
      const d = describeState({ state: s })
      assert.ok(d.label.length > 0 && d.detail.length > 0, s)
    }
    assert.match(describeState({ state: 'attention', reason: '密钥被服务拒绝（401）' }).detail, /密钥被服务拒绝/)
    assert.equal(describeState({ state: 'attention', reason: '密钥被服务拒绝' }).tone, 'bad')
    assert.equal(describeState({ state: 'off' }).tone, 'none')
    assert.equal(describeState({ state: 'idle' }).tone, 'ok')
    assert.equal(describeState({ state: 'running', progress_done: 3, progress_total: 10 }).detail, '正在嵌入：本轮 3/10 条。')
    assert.equal(describeState({ state: 'budget' }).tone, 'warn')
  })

  it('isBusyState 只有嵌入中与等待重试算后台在忙', () => {
    assert.equal(isBusyState('running'), true)
    assert.equal(isBusyState('retry'), true)
    assert.equal(isBusyState('idle'), false)
    assert.equal(isBusyState('off'), false)
  })

  it('enableBlocker：没有密钥 / 密钥不可用 / 维度没填 都不能打开，三项都好才放行', () => {
    assert.match(enableBlocker({ keyState: 'none', hasKey: false, dimensions: 1024 }), /API Key/)
    assert.match(enableBlocker({ keyState: 'host_mismatch', hasKey: true, dimensions: 1024 }), /用不了/)
    assert.match(enableBlocker({ keyState: 'ok', hasKey: true, dimensions: 0 }), /维度/)
    assert.equal(enableBlocker({ keyState: 'ok', hasKey: true, dimensions: 1024 }), '')
  })
})

describe('范围草稿', () => {
  it('normalizeKinds 按固定顺序去重并丢掉未知类型；toggleKind / toggleProject 保持顺序', () => {
    assert.deepEqual(normalizeKinds(['chat', 'doc', 'doc', 'nope', 'task']), ['doc', 'task', 'chat'])
    // 「用户追加」排在会话与群消息之间；它不在默认外发范围里，勾上才会发出
    assert.deepEqual(normalizeKinds(['chat', 'message', 'doc']), ['doc', 'message', 'chat'])
    assert.deepEqual(toggleKind(['doc', 'chat'], 'message'), ['doc', 'message', 'chat'])
    assert.deepEqual(toggleKind(['doc', 'chat'], 'task'), ['doc', 'task', 'chat'])
    assert.deepEqual(toggleKind(['doc', 'task'], 'doc'), ['task'])
    assert.deepEqual(toggleKind([], 'session'), ['session'])
    assert.deepEqual(toggleProject([3, 1], 2), [1, 2, 3])
    assert.deepEqual(toggleProject([1, 2, 3], 2), [1, 3])
  })

  it('scopeDirty 与顺序无关', () => {
    const a = { kinds: ['doc', 'task'] as SearchKind[], projectIds: [1, 2] }
    assert.equal(scopeDirty(a, { kinds: ['task', 'doc'], projectIds: [2, 1] }), false)
    assert.equal(scopeDirty(a, { kinds: ['doc'], projectIds: [1, 2] }), true)
    assert.equal(scopeDirty(a, { kinds: ['doc', 'task'], projectIds: [1] }), true)
  })
})

describe('范围改动的估算', () => {
  const all = [...KIND_ORDER]

  it('新勾选项目：新增的是它在允许类型里的全部内容，已勾选的项目不重复算', () => {
    const saved = { kinds: all, projectIds: [1] }
    const draft = { kinds: all, projectIds: [1, 2] }
    const c = planScopeChange(projects, saved, draft)
    assert.equal(c.changed, true)
    assert.deepEqual(c.addedProjects.map(p => p.id), [2])
    assert.deepEqual(c.removedProjects, [])
    // 乙：20 篇文档 5 万字 + 3 条群消息 2 千字
    assert.equal(c.newEntries, 23)
    assert.equal(c.newChars, 52_000)
    assert.equal(c.newTokens, 41_600)
    assert.equal(c.deletesVectors, false)
    assert.equal(sendsNewContent(c), true)
  })

  it('新增内容类型：只算已勾选项目在新类型上的内容', () => {
    const saved = { kinds: ['doc'] as SearchKind[], projectIds: [1, 2] }
    const draft = { kinds: ['doc', 'chat'] as SearchKind[], projectIds: [1, 2] }
    const c = planScopeChange(projects, saved, draft)
    assert.deepEqual(c.addedKinds, ['chat'])
    assert.equal(c.newEntries, 3) // 只有乙有群消息
    assert.equal(c.newChars, 2_000)
    assert.equal(sendsNewContent(c), true)
    assert.equal(c.deletesVectors, false)
  })

  it('同时加项目又加类型：不重复计「新项目 × 旧类型」「旧项目 × 新类型」「新项目 × 新类型」三块', () => {
    const saved = { kinds: ['doc'] as SearchKind[], projectIds: [1] }
    const draft = { kinds: ['doc', 'task'] as SearchKind[], projectIds: [1, 2] }
    const c = planScopeChange(projects, saved, draft)
    // 甲×任务 5 条 1000 字（新类型）+ 乙×文档 20 条 5 万字（新项目）+ 乙×任务 0 条
    assert.equal(c.newEntries, 25)
    assert.equal(c.newChars, 51_000)
  })

  it('取消项目或类型会删除向量，但不新增外发', () => {
    const saved = { kinds: all, projectIds: [1, 2] }
    let c = planScopeChange(projects, saved, { kinds: all, projectIds: [1] })
    assert.deepEqual(c.removedProjects.map(p => p.id), [2])
    assert.equal(c.deletesVectors, true)
    assert.equal(sendsNewContent(c), false)
    assert.equal(c.newEntries, 0)

    c = planScopeChange(projects, saved, { kinds: ['doc'], projectIds: [1, 2] })
    assert.deepEqual(c.removedKinds, ['task', 'confirm', 'session', 'message', 'chat'])
    assert.equal(c.deletesVectors, true)
  })

  it('没有勾选任何项目时取消类型不算删除向量；没有改动时 changed 为 false', () => {
    let c = planScopeChange(projects, { kinds: all, projectIds: [] }, { kinds: ['doc'], projectIds: [] })
    assert.equal(c.deletesVectors, false)
    assert.equal(c.changed, true)
    c = planScopeChange(projects, { kinds: all, projectIds: [1] }, { kinds: all, projectIds: [1] })
    assert.equal(c.changed, false)
    assert.equal(sendsNewContent(c), false)
  })

  it('勾了一个当前列表里没有的项目：不报错，也不估算它', () => {
    const c = planScopeChange(projects, { kinds: all, projectIds: [] }, { kinds: all, projectIds: [99] })
    assert.equal(c.newEntries, 0)
    assert.equal(c.addedProjects.length, 0)
  })

  it('daysToFinish：今天剩的先用，之后每天一整份；不限额当天；没有内容是 0 天', () => {
    assert.equal(daysToFinish(0, 1000, 500), 0)
    assert.equal(daysToFinish(400, 1000, 500), 1)
    assert.equal(daysToFinish(500, 1000, 500), 1)
    assert.equal(daysToFinish(501, 1000, 500), 2)
    assert.equal(daysToFinish(2500, 1000, 500), 3)
    assert.equal(daysToFinish(2500, 1000, null), 3)
    assert.equal(daysToFinish(999_999, 0, 0), 1)
    assert.equal(daysToFinish(1500, 1000, 0), 3)
  })
})

describe('确认弹窗的文字', () => {
  const ctx = { host: 'dashscope.aliyuncs.com', cap: 1_000_000, remainingToday: 1_000_000 }
  const all = [...KIND_ORDER]

  it('新增外发：写清发到哪台主机、预计条数与 token、终端输出永不发送', () => {
    const c = planScopeChange(projects, { kinds: all, projectIds: [1] }, { kinds: all, projectIds: [1, 2] })
    const text = scopeConfirmLines(c, ctx).map(l => l.text).join('\n')
    assert.match(text, /「乙」/)
    assert.match(text, /dashscope\.aliyuncs\.com/)
    assert.match(text, /隐去疑似密钥与令牌/)
    assert.match(text, /终端输出与进度流永远不会发送/)
    assert.match(text, /23 条/)
    assert.match(text, /4\.2 万 token/)
    assert.match(text, /1 天内嵌完/)
    assert.equal(scopeConfirmLines(c, ctx).some(l => l.tone === 'warn'), true)
  })

  it('没有配置主机时不留空：用「你配置的嵌入服务」', () => {
    const c = planScopeChange(projects, { kinds: all, projectIds: [] }, { kinds: all, projectIds: [2] })
    const text = scopeConfirmLines(c, { ...ctx, host: '' }).map(l => l.text).join('\n')
    assert.match(text, /你配置的嵌入服务/)
  })

  it('不限额时不写「每日上限」', () => {
    const c = planScopeChange(projects, { kinds: all, projectIds: [] }, { kinds: all, projectIds: [2] })
    const text = scopeConfirmLines(c, { host: 'h', cap: 0, remainingToday: null }).map(l => l.text).join('\n')
    assert.match(text, /每日不限额/)
    assert.doesNotMatch(text, /每日上限/)
  })

  it('取消勾选：写明立即删除向量、以后再勾会重新花 token；只取消时不出现「发送」', () => {
    const c = planScopeChange(projects, { kinds: all, projectIds: [1, 2] }, { kinds: all, projectIds: [1] })
    const lines = scopeConfirmLines(c, ctx)
    const text = lines.map(l => l.text).join('\n')
    assert.match(text, /立即删除对应的向量/)
    assert.match(text, /「乙」/)
    assert.doesNotMatch(text, /发送到/)
  })

  it('什么都不变时有一句说明，不返回空数组', () => {
    const c = planScopeChange(projects, { kinds: all, projectIds: [1] }, { kinds: all, projectIds: [1] })
    const lines = scopeConfirmLines(c, ctx)
    assert.equal(lines.length, 1)
    assert.match(lines[0].text, /不会发出新的内容/)
  })

  it('设了单价：新增外发的确认在 token 估算后面补一句估算费用；没设单价时文字不变', () => {
    const c = planScopeChange(projects, { kinds: all, projectIds: [1] }, { kinds: all, projectIds: [1, 2] })
    const plain = scopeConfirmLines(c, ctx).map(l => l.text).join('\n')
    assert.doesNotMatch(plain, /单价|¥/)
    assert.equal(scopeConfirmLines(c, { ...ctx, price: null }).map(l => l.text).join('\n'), plain)
    const priced = scopeConfirmLines(c, { ...ctx, price: { perMillion: 2, currency: '¥' } }).map(l => l.text).join('\n')
    // 4.2 万 token × ¥2/百万 = ¥0.084 → 约 ¥0.08；费用写在 token 估算与「每日上限」之间
    assert.match(priced, /4\.2 万 token（上限估算，实际以服务回报的用量为准），按你设置的单价约 ¥0\.08；每日上限/)
  })

  it('设了单价：打开总开关、清除、重建的确认也带估算费用', () => {
    const price = { perMillion: 0.5, currency: '$' }
    const en = enableConfirmLines([projects[0]], ['doc'], { entries: 30, tokens: 700_000 }, { host: 'h', cap: 1_000_000, remainingToday: 400_000, price })
    assert.match(en.map(l => l.text).join('\n'), /70 万 token（上限估算，实际以服务回报的用量为准；向量库里已经有的不会重复发送），按你设置的单价约 \$0\.35；每日上限/)
    const clear = clearConfirmLines({ entries: 1200, chunks: 3400, eligible: 1500, pending_tokens: 0 }, 250_000, price)
    assert.match(clear[1].text, /25 万 token，按你设置的单价约 \$0\.13。$/)
    const rebuild = rebuildConfirmLines({ stale_entries: 80, sig: 'qwen|1024' }, 9_000, price)
    assert.match(rebuild[1].text, /9,000 token（上限估算），按你设置的单价不到 \$0\.01；每日额度/)
    // 不给单价：与原来一样
    assert.doesNotMatch(clearConfirmLines({ entries: 1, chunks: 1, eligible: 1, pending_tokens: 0 }, 250_000)[1].text, /单价/)
  })

  it('清除与重建的说明带数量与 token 上限', () => {
    const clear = clearConfirmLines({ entries: 1200, chunks: 3400, eligible: 1500, pending_tokens: 0 }, 250_000)
    assert.match(clear[0].text, /1,200 个条目/)
    assert.match(clear[0].text, /勾选与设置保留/)
    assert.match(clear[1].text, /25 万 token/)
    const rebuild = rebuildConfirmLines({ stale_entries: 80, sig: 'qwen|1024' }, 9_000)
    assert.match(rebuild[0].text, /80 个条目/)
    assert.match(rebuild[0].text, /qwen\|1024/)
    assert.match(rebuild[1].text, /9,000 token/)
  })
})

describe('项目行与合计', () => {
  it('totalEstTokens 只合计已勾选的项目', () => {
    assert.equal(totalEstTokens(projects), 8800)
  })

  it('projectLine：没内容、未勾选（给体量）、已勾选（给覆盖）', () => {
    assert.equal(projectLine(projects[2], KIND_ORDER, false), '范围内还没有内容')
    assert.match(projectLine(projects[1], ['doc'], false), /约 20 条 · 最多 4\.0 万 token/)
    assert.equal(projectLine(projects[1], ['task'], false), '范围内还没有内容')
    assert.match(projectLine(projects[0], KIND_ORDER, true), /已追平 15\/15（100%） · 约 15 条/)
  })

  it('projectLine：设了单价时在 token 后面补估算费用', () => {
    // 20 条、最多 4.0 万 token × ¥5/百万 = ¥0.20
    assert.match(projectLine(projects[1], ['doc'], false, { perMillion: 5, currency: '¥' }), /约 20 条 · 最多 4\.0 万 token · 约 ¥0\.20$/)
    assert.equal(projectLine(projects[2], KIND_ORDER, false, { perMillion: 5, currency: '¥' }), '范围内还没有内容')
    assert.doesNotMatch(projectLine(projects[1], ['doc'], false, null), /¥/)
  })
})

describe('mergeStatus', () => {
  it('没有旧状态时原样返回；有旧状态时保留项目列表', () => {
    const plain = status({ state: 'running' })
    assert.equal(mergeStatus(null, plain), plain)
    const prev = status({ projects: [projects[0]] })
    assert.deepEqual(mergeStatus(prev, plain).projects, [projects[0]])
    assert.equal(mergeStatus(prev, plain).state, 'running')
  })

  it('追平数字取更新的那份：详情更新就保留详情，快照更新就用快照', () => {
    const detail = status({ eligible: 100, covered: 60, pending: 40, pending_tokens: 400, snapshot_at: '2026-10-26T10:00:30Z', projects: [] })
    const olderSnap = status({ eligible: 100, covered: 10, pending: 90, pending_tokens: 900, snapshot_at: '2026-10-26T10:00:00Z' })
    const m1 = mergeStatus(detail, olderSnap)
    assert.equal(m1.covered, 60)
    assert.equal(m1.pending_tokens, 400)

    const noSnap = status({ eligible: 0, covered: 0 })
    assert.equal(mergeStatus(detail, noSnap).covered, 60)

    const newerSnap = status({ eligible: 100, covered: 80, pending: 20, pending_tokens: 200, snapshot_at: '2026-10-26T10:01:00Z' })
    const m2 = mergeStatus(detail, newerSnap)
    assert.equal(m2.covered, 80)
    assert.equal(m2.snapshot_at, '2026-10-26T10:01:00Z')
  })
})

describe('打开总开关前的确认', () => {
  const ctx = { host: 'dashscope.aliyuncs.com', cap: 1_000_000, remainingToday: 400_000 }

  it('有未嵌入的内容：写清项目、类型、发到哪台主机、最多多少 token、已有的不重复发', () => {
    const lines = enableConfirmLines([projects[0], projects[1]], ['doc', 'task'], { entries: 30, tokens: 700_000 }, ctx)
    const text = lines.map(l => l.text).join('\n')
    assert.match(text, /2 个项目（「甲」、「乙」）里的文档、任务/)
    assert.match(text, /dashscope\.aliyuncs\.com/)
    assert.match(text, /30 条/)
    assert.match(text, /70 万 token/)
    assert.match(text, /不会重复发送/)
    assert.match(text, /2 天内嵌完/)
  })

  it('已全部嵌入：说明只处理新增与修改，不写预计花费', () => {
    const lines = enableConfirmLines([projects[0]], ['doc'], { entries: 0, tokens: 0 }, ctx)
    const text = lines.map(l => l.text).join('\n')
    assert.match(text, /只会处理以后新增与修改的内容/)
    assert.doesNotMatch(text, /预计新增/)
  })
})

describe('hostLabel', () => {
  it('密钥已绑定就用绑定的主机，否则取服务地址里的主机，取不到是空串', () => {
    assert.equal(hostLabel('api.example.com:8443', 'https://other.example.com/v1'), 'api.example.com:8443')
    assert.equal(hostLabel('', 'https://dashscope.aliyuncs.com/compatible-mode/v1'), 'dashscope.aliyuncs.com')
    assert.equal(hostLabel(undefined, 'http://127.0.0.1:9000/v1'), '127.0.0.1:9000')
    assert.equal(hostLabel(undefined, 'not a url'), '')
    assert.equal(hostLabel(undefined, ''), '')
  })
})

describe('未完整嵌入的条目（#276）', () => {
  const item = (reason: SemanticIncompleteItem['reason'], extra: Partial<SemanticIncompleteItem> = {}): SemanticIncompleteItem => ({
    kind: 'doc',
    ref: 'a.md',
    title: '一份文档',
    projects: ['relaymesh'],
    reason,
    chunks: 0,
    ...extra
  })

  it('原因的顺序与短名齐全，先「嵌进去一部分」再「完全没嵌」', () => {
    assert.deepEqual([...INCOMPLETE_REASON_ORDER], ['truncated', 'tail_rejected', 'rejected', 'too_short'])
    for (const r of INCOMPLETE_REASON_ORDER) assert.ok(INCOMPLETE_REASON_LABEL[r].length > 0, r)
  })

  it('截断：写出已嵌入的块数与单条上限；上限提高后说明后半部分会补上', () => {
    const t = incompleteReasonText(item('truncated', { chunks: 200, chunk_cap: 200 }), 20)
    assert.match(t, /只嵌入了前 200 块/)
    assert.match(t, /单条上限 200 块/)
    assert.match(t, /语义检索找不到/)
    assert.doesNotMatch(t, /补上/)
    const redo = incompleteReasonText(item('truncated', { chunks: 200, chunk_cap: 200, redo: true }), 20)
    assert.match(redo, /上限已经提高/)
    assert.match(redo, /补上/)
    // 旧数据没有记录上限：不写「单条上限」，也不写成 0
    const legacy = incompleteReasonText(item('truncated', { chunks: 200 }), 20)
    assert.doesNotMatch(legacy, /单条上限/)
  })

  it('补后半部分被拒绝：前面的部分照常可用；整条被拒绝：没有向量；都说明内容改动后会重试', () => {
    const tail = incompleteReasonText(item('tail_rejected', { chunks: 200, chunk_cap: 600 }), 20)
    assert.match(tail, /只嵌入了前 200 块/)
    assert.match(tail, /前面的部分照常可用/)
    assert.match(tail, /内容改动后会重试/)
    const whole = incompleteReasonText(item('rejected'), 20)
    assert.match(whole, /整条被嵌入服务拒绝/)
    assert.match(whole, /没有向量/)
    assert.match(whole, /内容改动后会重试/)
  })

  it('内容太短：写出判定线，并说明关键词检索仍然找得到；判定线未知时不写括号', () => {
    const t = incompleteReasonText(item('too_short'), 20)
    assert.match(t, /少于 20 个字符/)
    assert.match(t, /关键词检索找到/)
    assert.doesNotMatch(incompleteReasonText(item('too_short'), 0), /少于/)
  })

  it('汇总：按固定顺序、0 条的不写，一条也没有就是空串', () => {
    assert.equal(incompleteSummary({ truncated: 8, tail_rejected: 0, rejected: 0, too_short: 1 }), '因过长只嵌入了前面一部分 8 条 · 内容太短 1 条')
    assert.equal(incompleteSummary({ too_short: 2, rejected: 1 }), '整条被服务拒绝 1 条 · 内容太短 2 条')
    assert.equal(incompleteSummary({ truncated: 1234 }), '因过长只嵌入了前面一部分 1,234 条')
    assert.equal(incompleteSummary({}), '')
    assert.equal(incompleteSummary({ truncated: 0, tail_rejected: 0, rejected: 0, too_short: 0 }), '')
  })

  it('列表被截断时给说明，没截断不给', () => {
    const base: SemanticIncomplete = {
      total: 3,
      counts: { truncated: 3, tail_rejected: 0, rejected: 0, too_short: 0 },
      items: [item('truncated'), item('truncated'), item('truncated')],
      more: false,
      entry_max_chunks: 600,
      min_runes: 20
    }
    assert.equal(incompleteMoreNote(base), '')
    assert.equal(incompleteMoreNote({ ...base, total: 250, items: base.items.slice(0, 2), more: true }), '只列出前 2 条，共 250 条。')
    // 服务端没带 more 但总数大于条数：也要提示，不能悄悄少一截
    assert.equal(incompleteMoreNote({ total: 5, items: base.items, more: false }), '只列出前 3 条，共 5 条。')
  })

  it('项目列：多个用顿号，没有写「—」', () => {
    assert.equal(incompleteProjects(['relaymesh', '其他项目']), 'relaymesh、其他项目')
    assert.equal(incompleteProjects([]), '—')
  })

  it('状态里的「没完整嵌入」合计 = 截断 + 太短 + 被拒绝；负数当 0', () => {
    assert.equal(incompleteCount({ truncated: 9, skipped: 1, failed: 0 }), 10)
    assert.equal(incompleteCount({ truncated: 0, skipped: 0, failed: 0 }), 0)
    assert.equal(incompleteCount({ truncated: -3, skipped: 2, failed: 1 }), 3)
  })
})
