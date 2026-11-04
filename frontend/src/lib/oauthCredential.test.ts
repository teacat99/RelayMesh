// 运行：pnpm --dir frontend run test:unit
// OAuth 授权创建的凭据在「MCP 与安全」凭据列表里的纯逻辑（#286）：来源行、重新授权时间、撤销确认文案、更新请求体。
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { CredentialInput, OAuthCredentialInfo } from '../api/client'
import {
  OAUTH_EDIT_NOTICE,
  credentialUpdatePayload,
  isOAuthCredential,
  lastUsedSentence,
  oauthClientName,
  oauthRenewalText,
  oauthRevokeConfirmText,
  oauthRevokedToast,
  oauthSourceText
} from './oauthCredential'
import { formatLocalMinute } from './oauthSetup'

const info = (over: Partial<OAuthCredentialInfo> = {}): OAuthCredentialInfo => ({
  grant_id: 7,
  client_name: 'ChatGPT',
  scopes: ['exec'],
  granted_at: '2026-10-22T04:30:00Z',
  refresh_expires_at: null,
  absolute_expires_at: null,
  ...over
})

describe('isOAuthCredential：凭据是不是 OAuth 授权创建的', () => {
  it('带 oauth 信息才算；普通令牌、旧后端、空值都不算', () => {
    assert.equal(isOAuthCredential({ oauth: info() }), true)
    assert.equal(isOAuthCredential({ oauth: null }), false)
    assert.equal(isOAuthCredential({}), false)
    assert.equal(isOAuthCredential(null), false)
    assert.equal(isOAuthCredential(undefined), false)
  })
})

describe('来源行', () => {
  it('「OAuth 授权 · 连接器名 · 授权于 本地时间」', () => {
    assert.equal(oauthSourceText(info()), `OAuth 授权 · ChatGPT · 授权于 ${formatLocalMinute('2026-10-22T04:30:00Z')}`)
  })

  it('连接器没有名字时给说得清的占位，不留空', () => {
    assert.equal(oauthClientName(info({ client_name: '' })), '未命名的连接器')
    assert.equal(oauthClientName(info({ client_name: '   ' })), '未命名的连接器')
    assert.match(oauthSourceText(info({ client_name: '' })), /^OAuth 授权 · 未命名的连接器 · 授权于 /)
  })
})

describe('oauthRenewalText：连接器何时需要重新授权', () => {
  const now = Date.parse('2026-10-29T00:00:00Z')

  it('有绝对到期就以它为准（硬上限），即使闲置到期更晚', () => {
    const t = oauthRenewalText(info({ absolute_expires_at: '2026-11-28T12:00:00Z', refresh_expires_at: '2027-01-01T00:00:00Z' }), now)
    assert.equal(t, `最迟 ${formatLocalMinute('2026-11-28T12:00:00Z')} 后需要重新授权`)
  })

  it('没有绝对到期时看刷新令牌的闲置到期', () => {
    const t = oauthRenewalText(info({ refresh_expires_at: '2026-11-20T00:00:00Z' }), now)
    assert.equal(t, `到 ${formatLocalMinute('2026-11-20T00:00:00Z')} 仍未刷新则需要重新授权`)
  })

  it('已经过了的到期时间说「已过期」，不再写未来式', () => {
    assert.equal(oauthRenewalText(info({ absolute_expires_at: '2026-10-01T00:00:00Z' }), now), '授权已过期，连接器需要重新授权')
    assert.equal(oauthRenewalText(info({ refresh_expires_at: '2026-10-01T00:00:00Z' }), now), '授权已过期，连接器需要重新授权')
  })

  it('都不限时返回空串；无法解析的时间当作没有', () => {
    assert.equal(oauthRenewalText(info(), now), '')
    assert.equal(oauthRenewalText(info({ refresh_expires_at: '不是时间', absolute_expires_at: '也不是' }), now), '')
  })
})

describe('撤销授权的文案', () => {
  const now = Date.parse('2026-11-04T10:00:00Z')

  it('确认文案说清后果：令牌立即失效、命令被断开、需要重新授权、不可撤销', () => {
    const text = oauthRevokeConfirmText({ name: '凭据名', oauth: info(), last_used_at: null }, now)
    assert.match(text, /「ChatGPT」/)
    assert.match(text, /立即失效/)
    assert.match(text, /断开/)
    assert.match(text, /重新走一遍授权/)
    assert.match(text, /不可撤销/)
  })

  it('确认文案写明最近一次使用（#311）：用过说多久之前和具体时间，没用过说没有被使用过', () => {
    const used = oauthRevokeConfirmText({ name: '凭据名', oauth: info(), last_used_at: '2026-11-04T08:00:00Z' }, now)
    assert.match(used, /它最近一次使用是 2 小时前（\d{4}-\d{2}-\d{2} \d{2}:\d{2}）。/)
    assert.match(oauthRevokeConfirmText({ name: '凭据名', oauth: info(), last_used_at: null }, now), /它还没有被使用过。/)
    assert.match(oauthRevokeConfirmText({ name: '凭据名', oauth: info() }, now), /它还没有被使用过。/)
  })

  it('确认文案提醒低频使用：「最近没用」不代表不再需要', () => {
    const text = oauthRevokeConfirmText({ name: '凭据名', oauth: info(), last_used_at: '2026-10-01T00:00:00Z' }, now)
    assert.match(text, /低频使用/)
    assert.match(text, /不代表不再需要/)
  })

  it('使用时间解析不出来：不写这句，也不报错', () => {
    const text = oauthRevokeConfirmText({ name: '凭据名', oauth: info(), last_used_at: 'not-a-date' }, now)
    assert.doesNotMatch(text, /最近一次使用|还没有被使用过/)
    assert.equal(lastUsedSentence('not-a-date', now), '')
  })

  it('lastUsedSentence：几天前说「N 天前」并附具体时间；没有记录说没被使用过', () => {
    assert.equal(lastUsedSentence('2026-11-01T10:00:00Z', now), `它最近一次使用是 3 天前（${formatLocalMinute('2026-11-01T10:00:00Z')}）。`)
    assert.equal(lastUsedSentence(undefined, now), '它还没有被使用过。')
  })

  it('用连接器名而不是凭据名；没有 oauth 信息时退回凭据名', () => {
    assert.match(oauthRevokeConfirmText({ name: '凭据名', oauth: info({ client_name: 'Claude' }) }), /「Claude」/)
    assert.match(oauthRevokeConfirmText({ name: '凭据名', oauth: null }), /「凭据名」/)
    assert.equal(oauthRevokedToast({ name: '凭据名', oauth: info() }), '已撤销「ChatGPT」的授权')
    assert.equal(oauthRevokedToast({ name: '凭据名' }), '已撤销「凭据名」的授权')
  })

  it('编辑说明讲明：下次调用生效、不用重新授权、没有令牌、撤销才能让它彻底失效', () => {
    assert.match(OAUTH_EDIT_NOTICE, /下一次调用生效/)
    assert.match(OAUTH_EDIT_NOTICE, /不需要它重新授权/)
    assert.match(OAUTH_EDIT_NOTICE, /不能查看或重新生成/)
    assert.match(OAUTH_EDIT_NOTICE, /撤销授权/)
  })
})

describe('credentialUpdatePayload：更新凭据的请求体', () => {
  const form = { name: 'ChatGPT', host_name: '', note: '备注', is_active: true }
  const policy: CredentialInput = { permissions: { feedback: false, sessions: false, system_info: false, skills: false, configure: false, execute: false, terminal: true } }

  it('普通凭据带 host_name，其余字段按原样合并', () => {
    const p = credentialUpdatePayload({ oauth: false }, { ...form, host_name: 'dev-box' }, policy)
    assert.equal(p.host_name, 'dev-box')
    assert.equal(p.name, 'ChatGPT')
    assert.equal(p.note, '备注')
    assert.equal(p.is_active, true)
    assert.deepEqual(p.permissions, policy.permissions)
  })

  it('OAuth 凭据不发送 host_name：空表单值不能被当成「清掉绑定」', () => {
    const p = credentialUpdatePayload({ oauth: true }, form, policy)
    assert.equal('host_name' in p, false)
    assert.equal(p.name, 'ChatGPT')
    assert.equal(p.is_active, true)
    assert.deepEqual(p.permissions, policy.permissions)
  })

  it('权限策略里的字段优先于基础字段（与展开顺序一致）', () => {
    const p = credentialUpdatePayload({ oauth: true }, form, { ...policy, is_active: false })
    assert.equal(p.is_active, false)
  })
})
