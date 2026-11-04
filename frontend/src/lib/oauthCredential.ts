/**
 * OAuth 授权创建的凭据（#286）在「MCP 与安全」凭据列表里的纯逻辑。
 *
 * 连接器（ChatGPT / Claude 的自定义连接器等）每获得一次 OAuth 授权，服务端就为它建一条凭据：权限、主机授权、
 * 执行模式上限、有效期、来源限制和启停都存在这条记录上，每次调用重新读取——所以在凭据列表里改它，连接器下一次调用就生效。
 * 它和手动令牌的差别只有三点（服务端口径见 internal/api/credentials_oauth.go）：
 *   - 没有可查看 / 复制 / 重新生成的令牌（连接器持有的是它自己的访问令牌）；
 *   - 「删除」的含义是撤销授权（连接器要重新走一遍授权）；
 *   - 不能开「项目归档导出」，也没有「绑定主机名」。
 * 与组件分开是为了能单元测试。
 */
import type { CredentialInput, MCPCredential, OAuthCredentialInfo } from '../api/client'
import { formatLocalMinute } from './oauthSetup'
import { relativeTime } from './terminal/format'

/** 这条凭据是不是 OAuth 授权创建的。 */
export function isOAuthCredential(c: Pick<MCPCredential, 'oauth'> | null | undefined): boolean {
  return !!c?.oauth
}

/** 连接器名；服务端没拿到名字时给一个说得清的占位。 */
export function oauthClientName(info: Pick<OAuthCredentialInfo, 'client_name'>): string {
  return info.client_name?.trim() || '未命名的连接器'
}

/** 列表里代替「令牌」的一行：「OAuth 授权 · ChatGPT · 授权于 2026-10-22 12:30」。 */
export function oauthSourceText(info: Pick<OAuthCredentialInfo, 'client_name' | 'granted_at'>): string {
  return `OAuth 授权 · ${oauthClientName(info)} · 授权于 ${formatLocalMinute(info.granted_at)}`
}

/**
 * 连接器何时需要重新授权：有绝对到期就以它为准（硬上限），否则看刷新令牌的闲置到期（每次刷新都会顺延）；都不限时返回空串。
 * 已经过了的到期时间说「已过期」：连接器下次来刷新会被拒绝，需要重新授权。
 */
export function oauthRenewalText(
  info: Pick<OAuthCredentialInfo, 'refresh_expires_at' | 'absolute_expires_at'>,
  nowMs: number = Date.now()
): string {
  const abs = info.absolute_expires_at ? Date.parse(info.absolute_expires_at) : NaN
  const idle = info.refresh_expires_at ? Date.parse(info.refresh_expires_at) : NaN
  if (Number.isFinite(abs)) {
    return abs <= nowMs ? '授权已过期，连接器需要重新授权' : `最迟 ${formatLocalMinute(info.absolute_expires_at)} 后需要重新授权`
  }
  if (Number.isFinite(idle)) {
    return idle <= nowMs ? '授权已过期，连接器需要重新授权' : `到 ${formatLocalMinute(info.refresh_expires_at)} 仍未刷新则需要重新授权`
  }
  return ''
}

/**
 * 这条凭据最近一次被使用的一句话（#311）：撤销前让管理员看到它是不是还在用。
 * 从没用过说「还没有被使用过」；时间解析不出来时不说（宁可少说，不误导）。
 */
export function lastUsedSentence(lastUsedAt: string | null | undefined, nowMs: number = Date.now()): string {
  if (!lastUsedAt) return '它还没有被使用过。'
  if (!Number.isFinite(Date.parse(lastUsedAt))) return ''
  return `它最近一次使用是 ${relativeTime(lastUsedAt, nowMs)}（${formatLocalMinute(lastUsedAt)}）。`
}

/**
 * 点「撤销授权」时的确认文案：说清后果（令牌立即失效、命令被断开、需要重新授权、不可恢复），
 * 并写明它最近一次使用是什么时候——ChatGPT 这类连接器往往低频使用，「最近没用」不代表不再需要（#311）。
 */
export function oauthRevokeConfirmText(c: Pick<MCPCredential, 'name' | 'oauth' | 'last_used_at'>, nowMs: number = Date.now()): string {
  const who = c.oauth ? oauthClientName(c.oauth) : c.name
  return (
    `确认撤销「${who}」的 OAuth 授权？${lastUsedSentence(c.last_used_at, nowMs)}` +
    '它的访问令牌会立即失效，正在进行的命令会被断开，仍在用这条授权的连接器需要重新走一遍授权才能继续使用。' +
    'ChatGPT 这类连接器往往低频使用，「最近没用」不代表不再需要。此操作不可撤销。'
  )
}

export function oauthRevokedToast(c: Pick<MCPCredential, 'name' | 'oauth'>): string {
  const who = c.oauth ? oauthClientName(c.oauth) : c.name
  return `已撤销「${who}」的授权`
}

/** 编辑 OAuth 凭据时表单顶部的说明。 */
export const OAUTH_EDIT_NOTICE =
  '这条凭据由 OAuth 授权自动创建。改动会在连接器的下一次调用生效（不需要它重新授权）；令牌由连接器自己持有，这里不能查看或重新生成——要让它彻底失效，请撤销授权。'

/**
 * 更新凭据的请求体。OAuth 凭据没有「绑定主机名」（连接器不属于某台机器，服务端也会忽略它），不发送，免得表单里的空值被当成修改；
 * 其余字段与普通凭据一致。policy 是 payloadFromForm 的结果。
 */
export function credentialUpdatePayload(
  target: { oauth: boolean },
  form: { name: string; host_name: string; note: string; is_active: boolean },
  policy: CredentialInput
): CredentialInput {
  const base: CredentialInput = { name: form.name, note: form.note, is_active: form.is_active }
  if (!target.oauth) base.host_name = form.host_name
  return { ...base, ...policy }
}
