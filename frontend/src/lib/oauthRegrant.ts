/**
 * 同一个应用再次授权（#294）：授权页上「沿用旧设置」「批准后撤销旧授权」的纯逻辑。
 *
 * 连接器（ChatGPT / Claude 的自定义连接器等）每走一遍授权，Hub 就新建一条授权加一条凭据，旧的并不会消失，
 * 管理员在凭据管理里为旧凭据调好的主机、执行模式上限、限额、有效期、来源限制与权限，对新凭据一概不适用。
 * 授权页因此在批准之前列出「这个应用名下还没撤销的授权」，让管理员选两件事（服务端口径见 internal/oauth/previous.go）：
 *   - 沿用：新凭据以旧凭据现在的设置为底；
 *   - 撤销旧授权：等新授权真正发出令牌之后才撤销（连接器批准了却没来取令牌时，旧授权不会动）。
 * 与组件分开是为了能单元测试。
 */
import type { OAuthPreviousGrant } from '../api/client'
import { formatLocalMinute, grantPermissionText } from './oauthSetup'
import { relativeTime } from './terminal/format'

/** 授权页上的两个勾选框。 */
export interface RegrantChoice {
  inherit: boolean
  supersede: boolean
}

/**
 * 默认沿用哪一条旧授权：列表里（新的在前）第一条连接器已经取过令牌的。
 * 没取过令牌的半成品授权，它的设置只是批准页的默认值，没有沿用的价值。没有则返回 null（页面不显示「沿用」选项）。
 */
export function defaultInheritSource(previous: readonly OAuthPreviousGrant[]): OAuthPreviousGrant | null {
  return previous.find(p => p.live) ?? null
}

/** 勾选「撤销旧授权」时撤销哪些：列出的全部（它们都是同一个应用名下还没撤销的授权，没取过令牌的半成品也一并清掉）。 */
export function supersedeIds(previous: readonly OAuthPreviousGrant[]): number[] {
  return previous.map(p => p.grant_id)
}

/**
 * 两个勾选框的默认值：
 *   - 沿用：有可沿用的（连接器取过令牌的）旧授权就沿用；
 *   - 撤销旧授权：**只有旧授权全是「半成品」（连接器从没取过令牌，没有任何东西在用它们）时才默认勾上**，清掉没用的残留。
 *     只要有一条在用的旧授权，默认就**不**撤销（#311）：ChatGPT 这类连接器往往低频使用，同一个应用也可能在不同的会话或设备上各握着一份授权，
 *     「最近没用」不代表不再需要；误撤的后果是它下次调用时才发现授权没了、只能重新连接（#309：重新授权时默认撤旧授权，
 *     连着重连几次就一路撤下去，另一份仍握着旧授权的连接器因此被要求重新连接）。要撤销，由管理员自己勾——不按「多久没用过」去猜。
 */
export function regrantDefaults(previous: readonly OAuthPreviousGrant[]): RegrantChoice {
  const anyLive = previous.some(p => p.live)
  return { inherit: defaultInheritSource(previous) !== null, supersede: previous.length > 0 && !anyLive }
}

/**
 * 有在用的旧授权时，撤销勾选框下面的提醒；没有在用的（没有旧授权，或全是半成品）返回空串。
 * 只陈述事实与代价：有几条在用、最近一次使用是什么时候、撤销后仍在用它的连接器要重新连接；不替管理员判断该不该撤。
 */
export function supersedeRiskText(
  previous: readonly Pick<OAuthPreviousGrant, 'grant_id' | 'live' | 'last_used_at'>[],
  nowMs: number = Date.now()
): string {
  const live = previous.filter(p => p.live)
  if (live.length === 0) return ''
  let latest: { id: number; at: string; t: number } | null = null
  for (const p of live) {
    const t = p.last_used_at ? Date.parse(p.last_used_at) : NaN
    if (p.last_used_at && Number.isFinite(t) && (latest === null || t > latest.t)) latest = { id: p.grant_id, at: p.last_used_at, t }
  }
  const head = live.length === 1 ? `旧授权 #${live[0].grant_id} 是在用的授权` : `有 ${live.length} 条旧授权是在用的授权`
  const usage = latest
    ? `最近一次使用是 ${relativeTime(latest.at, nowMs)}（#${latest.id}）`
    : live.length === 1
      ? '它还没有被调用过'
      : '它们都还没有被调用过'
  return `${head}，${usage}。ChatGPT 这类连接器往往低频使用；同一个应用也可能在不同的会话或设备上各握着一份授权，「最近没用」不代表不再需要；撤销后仍在用它的连接器要重新连接，所以默认没有勾选——确认它们都已经换成新授权再勾。`
}

/** 批准请求体。 */
export interface ApproveBody {
  approve: true
  nonce: string
  terminal_hosts?: string[]
  terminal_mode_cap?: string
  inherit_from?: number
  supersede?: number[]
}

/**
 * 批准请求体。
 * - 沿用时不发主机 / 模式上限：页面上没有这两个选项，沿用的就是旧凭据的（发了会盖掉旧值）；
 * - 不沿用时与以前一模一样：全部主机、approve 模式；
 * - 勾选撤销时带上列出的全部旧授权编号。
 * 勾了「沿用」但没有可沿用的来源（列表在两次读取之间变了）按「不沿用」处理，不发一个服务端必然拒绝的编号。
 */
export function buildApproveBody(
  reqId: string,
  previous: readonly OAuthPreviousGrant[],
  choice: RegrantChoice
): ApproveBody {
  const body: ApproveBody = { approve: true, nonce: reqId }
  const source = choice.inherit ? defaultInheritSource(previous) : null
  if (source) {
    body.inherit_from = source.grant_id
  } else {
    body.terminal_hosts = ['*']
    body.terminal_mode_cap = 'approve'
  }
  if (choice.supersede && previous.length > 0) body.supersede = supersedeIds(previous)
  return body
}

/** 旧授权所处的状态，一句话。 */
export function previousStateText(p: Pick<OAuthPreviousGrant, 'live' | 'is_active'>): string {
  if (!p.live) return '批准了但连接器没来取过令牌'
  return p.is_active ? '正在使用中' : '已停用'
}

/** 旧授权「现在」的设置：主机与模式、权限，再加上限额 / 有效期 / 来源限制的概况。 */
export function previousSettingsText(p: OAuthPreviousGrant): string {
  const parts = [
    grantPermissionText({ terminal_hosts: p.terminal_hosts, terminal_mode_cap: p.terminal_mode_cap, permissions: p.permissions }),
  ]
  if (p.has_limits) parts.push('有限额')
  if (p.expires_at) parts.push(`有效期至 ${formatLocalMinute(p.expires_at)}`)
  if (p.allowed_cidr_count > 0) parts.push(`限定来源 ${p.allowed_cidr_count}`)
  return parts.join(' · ')
}

/** 「授权于 … · 最近使用 …」。 */
export function previousUsageText(p: Pick<OAuthPreviousGrant, 'created_at' | 'last_used_at'>, nowMs: number = Date.now()): string {
  const used = p.last_used_at ? `最近使用 ${relativeTime(p.last_used_at, nowMs)}` : '尚未使用'
  return `授权于 ${formatLocalMinute(p.created_at)} · ${used}`
}

/** 勾选框旁边「撤销旧授权（#4、#3）」里的编号串。 */
export function supersedeLabel(previous: readonly OAuthPreviousGrant[]): string {
  return previous.map(p => `#${p.grant_id}`).join('、')
}

/**
 * 沿用时有哪些东西不会带过来（服务端有意收紧的两处，见 inheritCredentialSettings）：
 * 「允许整个文件系统」开关要刚刚重新验证密码并写审计才能开启，不能借批准页悄悄带过去。
 */
export function notInheritedNotes(source: Pick<OAuthPreviousGrant, 'whole_fs'> | null): string[] {
  if (!source) return []
  const notes: string[] = []
  if (source.whole_fs) {
    notes.push('它开着「允许整个文件系统」，这一项不会带过来（开启它要重新验证密码）；需要的话批准后在「MCP 与安全」里重新开启。')
  }
  return notes
}

/** 勾选「沿用」时勾选框下面的说明：带过来什么。 */
export const INHERIT_HELP = '主机、执行模式上限、权限、限额、有效期、来源限制与备注都照旧，你在「MCP 与安全」里调好的不会丢。'

/** 没勾「沿用」时的说明：新授权用默认设置。 */
export const NO_INHERIT_HELP = '不沿用：新授权按默认设置创建（全部主机、需人工批准），要调整得在「MCP 与安全」里重新设置。'

/** 旧授权全是半成品（连接器没取过令牌）时，没有「沿用」选项，页面改写这一句。 */
export const NO_SOURCE_HELP = '旧授权里没有连接器取过令牌的，没有可沿用的设置；新授权按默认设置创建（全部主机、需人工批准）。'

/** 勾选「撤销旧授权」时的说明：什么时候撤、没来取令牌会怎样。 */
export const SUPERSEDE_HELP = '等新授权真正拿到令牌之后才撤销；连接器没来取令牌的话，旧授权不会动。撤销后仍在用旧授权的连接器会立刻失效。'

/** 没勾「撤销」时的说明：旧授权全部保留。 */
export const NO_SUPERSEDE_HELP = '不撤销：旧授权全部保留，「MCP 与安全」里这个应用会多出一条。'

/** 服务端因旧授权状态变化（已被撤销、不属于这个应用）拒绝批准时的提示。 */
export const STALE_PREVIOUS_MESSAGE = '旧授权的状态变了（可能刚被撤销），已重新读取，请确认后再批准。'

/** 服务端对「旧授权不可用」的错误码（internal/api/oauth_handlers.go）。 */
export const STALE_PREVIOUS_CODE = 'invalid_previous_grant'

/**
 * 取出批准失败时服务端给的 code 与说明文字。两种形状都要认：
 *   - axios 的原始错误：服务端的 code / error 在 response.data 里；
 *   - 经过 terminal.withUnlock 之后的 TerminalApiError：它把服务端的 code / error 归一成了自己的 code / message
 *     （批准要走 withUnlock，所以页面实际收到的是这一种——只认前一种就会把「旧授权不可用」当成普通失败，整页报错）。
 * 都没有就退回错误自己的 message，再退回兜底文字。
 */
export function decisionErrorInfo(e: unknown, fallback: string): { code: string; message: string } {
  const err = e as { code?: unknown; response?: { data?: { error?: unknown; code?: unknown } } } | null
  const data = err?.response?.data
  const code = typeof data?.code === 'string' ? data.code : typeof err?.code === 'string' ? err.code : ''
  const serverMessage = typeof data?.error === 'string' ? data.error : ''
  const message = serverMessage || (e instanceof Error ? e.message : '') || fallback
  return { code, message }
}
