/**
 * 同一个应用的多条 OAuth 授权在凭据列表里怎么归拢（#294）。
 *
 * 连接器每走一遍授权，Hub 就新建一条授权加一条凭据；批准时没勾「撤销旧授权」、或旧版本留下的，
 * 同一个应用在「MCP 与安全」里就会排出好几行（OAuth: ChatGPT · 3 / · 4 …），管理员分不清哪条是现在在用的，
 * 在旧凭据上调好的权限也不再生效（连接器用的是最新那条）。
 *
 * 归拢规则：
 *   - 只归 OAuth 凭据，且服务端给了 client_key（同一个应用的不透明分组键）；没有就各自一行；
 *   - 同组里授权编号最大的是「当前」：授权页上批准的新授权，连接器取令牌之后就是它在用（凭据列表只有连接器取过令牌的授权）；
 *   - 其余是「较早的授权」：默认折叠在当前行下面的一条说明条里，展开才看到各行；
 *   - 组的位置固定在「当前」那一行原来的位置，其余行的相对顺序不变。
 * 只做展示上的归拢，不替管理员决定撤销谁：撤销一律是管理员点按钮并确认。
 * 与组件分开是为了能单元测试。
 */
import type { MCPCredential, OAuthGrantRow } from '../api/client'
import { oauthClientName } from './oauthCredential'

/**
 * 「最近无使用」的界线。ChatGPT 这类连接器往往低频使用（几周才调一次很正常），所以放宽到 30 天（#311，原来是 7 天）；
 * 它只是展示上的提示，从不据此撤销任何授权，撤销一律是管理员点按钮并确认。
 */
export const IDLE_DAYS = 30
const DAY_MS = 24 * 60 * 60 * 1000

/** 一个应用的授权组（至少两条）。 */
export interface OAuthGroup {
  key: string
  clientName: string
  /** 当前（授权编号最大）的凭据。 */
  current: MCPCredential
  /** 较早的授权，新的在前。 */
  older: MCPCredential[]
  /** 较早的授权里最近 IDLE_DAYS 天内用过的条数。 */
  recentUseCount: number
}

/**
 * 凭据列表里的一行。故意做成扁平结构（cred 恒不为空），模板里可以直接解构 `{ cred, role, group, expanded }`。
 *   - plain：普通凭据，或只有一条授权的应用；
 *   - current：成组应用的当前授权，行下面带一条说明条（展开 / 收起、撤销其余旧授权）；
 *   - older：展开后才出现的较早授权。
 */
export interface CredentialListRow {
  cred: MCPCredential
  role: 'plain' | 'current' | 'older'
  group: OAuthGroup | null
  /** current 行：这个应用是否展开了较早的授权（older 行恒为 true，plain 行恒为 false）。 */
  expanded: boolean
}

function ms(iso: string | null | undefined): number {
  if (!iso) return NaN
  return Date.parse(iso)
}

/** 最近 IDLE_DAYS 天内用过。 */
export function usedRecently(c: Pick<MCPCredential, 'last_used_at'>, nowMs: number = Date.now()): boolean {
  const t = ms(c.last_used_at)
  return Number.isFinite(t) && nowMs - t < IDLE_DAYS * DAY_MS
}

/**
 * 「最近无使用」：用过的看最近一次使用，没用过的看授权时间——刚授权不久的没来得及用，不算闲置。
 * 时间解析不出来时按「不闲置」处理（宁可少提示，不误导）。
 */
export function isIdle(c: Pick<MCPCredential, 'last_used_at' | 'oauth'>, nowMs: number = Date.now()): boolean {
  const last = ms(c.last_used_at)
  if (Number.isFinite(last)) return nowMs - last >= IDLE_DAYS * DAY_MS
  const granted = ms(c.oauth?.granted_at)
  return Number.isFinite(granted) && nowMs - granted >= IDLE_DAYS * DAY_MS
}

/** 把凭据按应用分组，只返回有较早授权的组（key → 组）。 */
export function groupOAuthCredentials(creds: readonly MCPCredential[], nowMs: number = Date.now()): Map<string, OAuthGroup> {
  const byKey = new Map<string, MCPCredential[]>()
  for (const c of creds) {
    const key = c.oauth?.client_key
    if (!c.oauth || !key) continue
    const list = byKey.get(key)
    if (list) list.push(c)
    else byKey.set(key, [c])
  }
  const groups = new Map<string, OAuthGroup>()
  for (const [key, list] of byKey) {
    if (list.length < 2) continue
    const sorted = [...list].sort((a, b) => (b.oauth?.grant_id ?? 0) - (a.oauth?.grant_id ?? 0))
    const [current, ...older] = sorted
    groups.set(key, {
      key,
      clientName: oauthClientName(current.oauth!),
      current,
      older,
      recentUseCount: older.filter(c => usedRecently(c, nowMs)).length,
    })
  }
  return groups
}

/**
 * 凭据列表的渲染顺序：普通凭据与单条授权原样；每个多条授权的应用在「当前」那一行的位置放当前行（带说明条），
 * 较早的授权行只在该应用展开时紧跟其后出现（新的在前）。其余行的相对顺序不变。
 */
export function planCredentialRows(
  creds: readonly MCPCredential[],
  expanded: ReadonlySet<string>,
  nowMs: number = Date.now()
): CredentialListRow[] {
  const groups = groupOAuthCredentials(creds, nowMs)
  const olderIds = new Set<number>()
  for (const g of groups.values()) for (const c of g.older) olderIds.add(c.id)

  const out: CredentialListRow[] = []
  for (const c of creds) {
    if (olderIds.has(c.id)) continue
    const key = c.oauth?.client_key
    const group = key ? groups.get(key) : undefined
    if (group && group.current.id === c.id) {
      const open = expanded.has(group.key)
      out.push({ cred: c, role: 'current', group, expanded: open })
      if (open) for (const o of group.older) out.push({ cred: o, role: 'older', group, expanded: true })
    } else {
      out.push({ cred: c, role: 'plain', group: null, expanded: false })
    }
  }
  return out
}

/** 说明条上的一句话：「同一应用还有 2 条较早的授权，其中 1 条最近 30 天内还在使用」（天数 = IDLE_DAYS）。 */
export function groupBarText(g: Pick<OAuthGroup, 'older' | 'recentUseCount'>): string {
  const n = g.older.length
  const base = `同一应用还有 ${n} 条较早的授权`
  return g.recentUseCount > 0
    ? `${base}，其中 ${g.recentUseCount} 条最近 ${IDLE_DAYS} 天内还在使用`
    : `${base}，最近 ${IDLE_DAYS} 天都没有使用`
}

/** 较早授权行上的标记：指向当前的那一条。 */
export function olderBadgeText(g: Pick<OAuthGroup, 'current'>): string {
  return `较早的授权 · 当前是 #${g.current.oauth?.grant_id ?? '?'}`
}

/** 「最近无使用」徽标文字：只在闲置时有。 */
export function idleBadgeText(c: Pick<MCPCredential, 'last_used_at' | 'oauth'>, nowMs: number = Date.now()): string {
  return isIdle(c, nowMs) ? `最近 ${IDLE_DAYS} 天无使用` : ''
}

/** 点「撤销其余旧授权」的确认文案：撤销哪几条、保留哪条、有几条还在用。 */
export function revokeOlderConfirmText(g: OAuthGroup): string {
  const ids = g.older.map(c => `#${c.oauth?.grant_id ?? '?'}`).join('、')
  const still = g.recentUseCount > 0 ? `其中 ${g.recentUseCount} 条最近 ${IDLE_DAYS} 天内还在使用，请先确认连接器已经换成了当前的授权。` : ''
  return (
    `确认撤销「${g.clientName}」较早的 ${g.older.length} 条授权（${ids}）？保留当前的授权 #${g.current.oauth?.grant_id ?? '?'}。` +
    `被撤销的授权访问令牌会立即失效，正在使用它们的连接器需要重新授权。${still}` +
    '「最近无使用」不代表不再需要：低频使用的连接器（如 ChatGPT）可能只是还没到下次调用。此操作不可撤销。'
  )
}

/** 撤销完成后的提示。failed 非空时说明哪几条没成功。 */
export function revokeOlderResultText(clientName: string, done: number, failed: number): string {
  if (failed === 0) return `已撤销「${clientName}」较早的 ${done} 条授权`
  if (done === 0) return `撤销「${clientName}」较早的授权失败（${failed} 条）`
  return `已撤销 ${done} 条，另有 ${failed} 条撤销失败，请重试`
}

/**
 * 「已授权的应用」列表（设置 → OAuth 授权）里标出较早的授权：同一个应用有更新的、连接器取过令牌的授权时，
 * 返回 旧授权编号 → 最新授权编号。已撤销与还在等连接器取令牌的授权不参与（前者不算「在用」，后者还没生效）。
 */
export function newerGrantIndex(
  grants: readonly Pick<OAuthGrantRow, 'id' | 'client_key' | 'revoked' | 'live'>[]
): Map<number, number> {
  const newest = new Map<string, number>()
  for (const g of grants) {
    if (!g.client_key || g.revoked || g.live === false) continue
    if ((newest.get(g.client_key) ?? 0) < g.id) newest.set(g.client_key, g.id)
  }
  const out = new Map<number, number>()
  for (const g of grants) {
    if (!g.client_key || g.revoked || g.live === false) continue
    const top = newest.get(g.client_key) ?? 0
    if (top > g.id) out.set(g.id, top)
  }
  return out
}
