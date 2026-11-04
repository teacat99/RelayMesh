// 全局搜索里「意思相近」那一组的纯逻辑（#266 第 2 步 · 2b；不依赖 Vue / DOM / 网络，便于单元测试）。
//
// 约定（Q146）：词法结果先出、不等语义；语义结果单独成组放在词法结果之后（词法没有命中时放在最前），
// 与词法重复的条目只留词法那条；不做分数融合。页脚如实写「语义 · 覆盖 N%」，不能用时一句话说明原因。

import type { SearchHit, SearchKind } from '../api/search'
import type { SemanticHit, SemanticQueryResult, SemanticRunState, SemanticStatus } from '../api/searchSemantic'
import { coveragePercent, describeState } from './searchSemanticRun'

/** 检索词至少这么多个字符才发语义查询：太短的词没有「意思」可言，也不值得花一次嵌入。 */
export const SEMANTIC_MIN_QUERY_RUNES = 4

/** 语义查询的防抖（比词法的 220 ms 更长：语义查询要走一次在线嵌入，连着敲字时不该每个字都发）。 */
export const SEMANTIC_DEBOUNCE_MS = 450

/** 一次语义查询最多要几条。 */
export const SEMANTIC_LIMIT = 10

/** 按字符（不是 UTF-16 码元）数长度，表情等代理对算一个。 */
export function runeLength(s: string): number {
  return Array.from(s).length
}

/** 这些状态下语义检索不会给出结果：不发请求（也不会有外呼），页脚按需提示一句。 */
const UNUSABLE: ReadonlySet<SemanticRunState> = new Set<SemanticRunState>([
  'off',
  'no_project',
  'no_kinds',
  'paused',
  'attention',
  'no_key',
  'needs_dims',
  'needs_rebuild'
])

/** 语义检索现在有没有可能给出结果（据设置页同一份状态）：总开关开着，且不在上面那些状态里。 */
export function semanticUsable(st: Pick<SemanticStatus, 'state' | 'enabled'> | null | undefined): boolean {
  if (!st || !st.enabled) return false
  return !UNUSABLE.has(st.state)
}

/** 这个检索词、这个状态下要不要发语义查询。 */
export function shouldQuerySemantic(q: string, st: Pick<SemanticStatus, 'state' | 'enabled'> | null | undefined): boolean {
  return semanticUsable(st) && runeLength(q.trim()) >= SEMANTIC_MIN_QUERY_RUNES
}

/** 语义命中去掉与词法命中重复的（同类型同引用），顺序不变。 */
export function dedupeAgainst(lexical: readonly SearchHit[], semantic: readonly SemanticHit[]): SemanticHit[] {
  const seen = new Set(lexical.map(h => `${h.kind}:${h.ref}`))
  const out: SemanticHit[] = []
  for (const h of semantic) {
    const key = `${h.kind}:${h.ref}`
    if (seen.has(key)) continue
    seen.add(key)
    out.push(h)
  }
  return out
}

/** 一次语义结果的指纹：检索词 + 类型 + 范围。对话框关掉再打开时，用它判断留着的语义结果还算不算数。 */
export function semanticQueryKey(q: string, kinds: readonly SearchKind[], scopeKey: string): string {
  return `${q.trim()}\u0000${[...kinds].sort().join(',')}\u0000${scopeKey}`
}

export interface SemanticFooter {
  /** 页脚上的短句。 */
  text: string
  /** 悬停说明。 */
  title: string
  tone: 'muted' | 'warn'
}

const COVERAGE_TITLE =
  '语义检索按意思找相近的内容。覆盖率 = 范围内已经完成语义嵌入的内容占比；还没覆盖到的内容只能靠字面匹配找到。'

/** 一次语义查询之后的页脚。 */
export function footerFromResult(r: Pick<SemanticQueryResult, 'state' | 'reason' | 'covered' | 'total'>): SemanticFooter {
  const reason = (r.reason ?? '').trim()
  switch (r.state) {
    case 'ok': {
      const pct = coveragePercent(r.covered, r.total)
      if (pct === null) return { text: '语义 · 范围内暂无内容', title: COVERAGE_TITLE, tone: 'muted' }
      return { text: `语义 · 覆盖 ${pct}%`, title: pct < 100 ? `${COVERAGE_TITLE}（还在补全中，已覆盖 ${r.covered}/${r.total} 条）` : COVERAGE_TITLE, tone: 'muted' }
    }
    case 'empty':
      return { text: '语义 · 范围内还没有向量', title: reason || COVERAGE_TITLE, tone: 'muted' }
    case 'throttled':
      return { text: '语义检索：查询太频繁，稍后再试', title: reason || '语义查询有每分钟次数上限，稍等一下再搜。', tone: 'warn' }
    case 'project_off':
      return { text: '语义检索：当前范围的项目没有勾选', title: reason || '这个项目没有在「设置 → 搜索 → 语义检索」里勾选，所以不参与语义检索。', tone: 'muted' }
    case 'degraded':
      return { text: reason ? `语义检索暂时不可用：${reason}` : '语义检索暂时不可用', title: reason || '嵌入服务没有响应，已退回字面匹配的结果。', tone: 'warn' }
    default: {
      const d = describeState({ state: r.state as SemanticRunState, reason })
      return { text: `语义检索未生效：${d.label}`, title: d.detail, tone: 'warn' }
    }
  }
}

/** 还没发查询时，按状态探测给的页脚：总开关关着什么都不显示；开着但没法工作时说一声。 */
export function footerFromStatus(st: Pick<SemanticStatus, 'state' | 'enabled' | 'reason'> | null | undefined): SemanticFooter | null {
  if (!st || !st.enabled || st.state === 'off') return null
  if (semanticUsable(st)) return null
  const d = describeState(st)
  return { text: `语义检索未生效：${d.label}`, title: d.detail, tone: 'warn' }
}
