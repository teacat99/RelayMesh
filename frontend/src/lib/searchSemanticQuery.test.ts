// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { SearchHit } from '../api/search'
import type { SemanticHit, SemanticRunState, SemanticStatus } from '../api/searchSemantic'
import {
  SEMANTIC_DEBOUNCE_MS,
  SEMANTIC_MIN_QUERY_RUNES,
  dedupeAgainst,
  footerFromResult,
  footerFromStatus,
  runeLength,
  semanticQueryKey,
  semanticUsable,
  shouldQuerySemantic
} from './searchSemanticQuery'

function hit(kind: SearchHit['kind'], ref: string, score?: number): SemanticHit {
  return { kind, ref, title: ref, snippet: '', updated_at: '2026-10-26T00:00:00Z', title_match: false, score: score ?? 0.5 } as SemanticHit
}

function st(state: SemanticRunState, enabled = true): Pick<SemanticStatus, 'state' | 'enabled' | 'reason'> {
  return { state, enabled }
}

describe('要不要发语义查询', () => {
  it('常量符合约定：至少 4 个字符，防抖比词法（220 ms）更长', () => {
    assert.equal(SEMANTIC_MIN_QUERY_RUNES, 4)
    assert.ok(SEMANTIC_DEBOUNCE_MS > 220)
  })

  it('runeLength 按字符数，不按 UTF-16 码元', () => {
    assert.equal(runeLength('数据库备份'), 5)
    assert.equal(runeLength('a😀b'), 3)
    assert.equal(runeLength(''), 0)
  })

  it('总开关关着、没有状态、或处于不可用状态时一律不发', () => {
    assert.equal(semanticUsable(null), false)
    assert.equal(semanticUsable(undefined), false)
    assert.equal(semanticUsable(st('idle', false)), false)
    for (const s of ['off', 'no_project', 'no_kinds', 'paused', 'attention', 'no_key', 'needs_dims', 'needs_rebuild'] as const) {
      assert.equal(semanticUsable(st(s)), false, s)
    }
    for (const s of ['idle', 'running', 'retry', 'budget', 'full'] as const) {
      assert.equal(semanticUsable(st(s)), true, s)
    }
  })

  it('检索词太短不发；够长（去掉首尾空白后）才发', () => {
    assert.equal(shouldQuerySemantic('备份', st('idle')), false)
    assert.equal(shouldQuerySemantic('  备份  ', st('idle')), false)
    assert.equal(shouldQuerySemantic('怎么备份', st('idle')), true)
    assert.equal(shouldQuerySemantic('怎么备份', st('off')), false)
    assert.equal(shouldQuerySemantic('怎么备份', null), false)
    assert.equal(shouldQuerySemantic('abcd', st('running')), true)
    assert.equal(shouldQuerySemantic('abc', st('running')), false)
  })
})

describe('去重', () => {
  it('语义命中里与词法同类型同引用的被去掉，其余顺序不变，语义自己内部重复也只留一条', () => {
    const lexical = [hit('doc', '1'), hit('task', '7')] as SearchHit[]
    const semantic = [hit('doc', '1'), hit('doc', '2'), hit('task', '8'), hit('doc', '2'), hit('chat', 'g/0')]
    const out = dedupeAgainst(lexical, semantic)
    assert.deepEqual(out.map(h => `${h.kind}:${h.ref}`), ['doc:2', 'task:8', 'chat:g/0'])
  })

  it('同一个引用在不同类型下是两条不同的内容', () => {
    const out = dedupeAgainst([hit('doc', '5')] as SearchHit[], [hit('task', '5')])
    assert.equal(out.length, 1)
  })

  it('词法为空时语义原样保留', () => {
    const s = [hit('doc', '1'), hit('doc', '2')]
    assert.deepEqual(dedupeAgainst([], s), s)
  })
})

describe('结果指纹', () => {
  it('检索词的首尾空白与类型的顺序不影响指纹；范围或类型变了指纹就变', () => {
    const a = semanticQueryKey(' 备份怎么做 ', ['task', 'doc'], 'all')
    assert.equal(a, semanticQueryKey('备份怎么做', ['doc', 'task'], 'all'))
    assert.notEqual(a, semanticQueryKey('备份怎么做', ['doc'], 'all'))
    assert.notEqual(a, semanticQueryKey('备份怎么做', ['doc', 'task'], 'p:3'))
    assert.notEqual(a, semanticQueryKey('备份怎么做吗', ['doc', 'task'], 'all'))
  })
})

describe('页脚', () => {
  it('ok：写覆盖率；没有内容时写「范围内暂无内容」；没覆盖满时悬停里带已覆盖条数', () => {
    assert.equal(footerFromResult({ state: 'ok', covered: 80, total: 100 }).text, '语义 · 覆盖 80%')
    assert.match(footerFromResult({ state: 'ok', covered: 80, total: 100 }).title, /已覆盖 80\/100 条/)
    assert.doesNotMatch(footerFromResult({ state: 'ok', covered: 100, total: 100 }).title, /已覆盖 100\/100/)
    assert.equal(footerFromResult({ state: 'ok', covered: 0, total: 0 }).text, '语义 · 范围内暂无内容')
    assert.equal(footerFromResult({ state: 'ok', covered: 3, total: 3 }).tone, 'muted')
  })

  it('降级与限流：一句话说明原因，警示色', () => {
    const d = footerFromResult({ state: 'degraded', reason: '嵌入服务暂时不可用', covered: 0, total: 0 })
    assert.match(d.text, /暂时不可用：嵌入服务暂时不可用/)
    assert.equal(d.tone, 'warn')
    assert.match(footerFromResult({ state: 'degraded', covered: 0, total: 0 }).text, /语义检索暂时不可用$/)
    assert.match(footerFromResult({ state: 'throttled', covered: 0, total: 0 }).text, /太频繁/)
  })

  it('其余状态按状态标签说明「未生效」', () => {
    const f = footerFromResult({ state: 'needs_rebuild', covered: 0, total: 0 })
    assert.equal(f.text, '语义检索未生效：需要重建')
    assert.equal(f.tone, 'warn')
    assert.match(footerFromResult({ state: 'project_off', covered: 0, total: 0 }).text, /没有勾选/)
    assert.match(footerFromResult({ state: 'empty', covered: 0, total: 0 }).text, /还没有向量/)
  })

  it('footerFromStatus：关着不显示；可用也不显示（等有结果再写覆盖率）；开着但不能用时说一声', () => {
    assert.equal(footerFromStatus(null), null)
    assert.equal(footerFromStatus(st('off')), null)
    assert.equal(footerFromStatus(st('idle', false)), null)
    assert.equal(footerFromStatus(st('idle')), null)
    assert.equal(footerFromStatus(st('running')), null)
    assert.equal(footerFromStatus(st('paused'))?.text, '语义检索未生效：已暂停')
    assert.equal(footerFromStatus({ state: 'attention', enabled: true, reason: '密钥被服务拒绝' })?.title.includes('密钥被服务拒绝'), true)
  })
})
