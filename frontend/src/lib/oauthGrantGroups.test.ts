// 运行：pnpm --dir frontend run test:unit
// 同一个应用的多条 OAuth 授权在凭据列表里的归拢（#294）。
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { MCPCredential, MCPPermissions, OAuthGrantRow } from '../api/client'
import {
  groupBarText,
  groupOAuthCredentials,
  IDLE_DAYS,
  idleBadgeText,
  isIdle,
  newerGrantIndex,
  olderBadgeText,
  planCredentialRows,
  revokeOlderConfirmText,
  revokeOlderResultText,
  usedRecently,
} from './oauthGrantGroups'

const NOW = Date.parse('2026-10-29T12:00:00Z')
const DAY = 24 * 60 * 60 * 1000
const iso = (msAgo: number) => new Date(NOW - msAgo).toISOString()

const PERMS = { terminal: true } as MCPPermissions

function oauthCred(id: number, grantId: number, key: string, over: Partial<MCPCredential> = {}, name = 'ChatGPT'): MCPCredential {
  return {
    id,
    name: `OAuth: ${name} · ${grantId}`,
    token: '',
    host_name: '',
    is_active: true,
    permissions: PERMS,
    note: '',
    created_at: iso(40 * DAY),
    updated_at: iso(40 * DAY),
    last_used_at: null,
    oauth: {
      grant_id: grantId,
      client_name: name,
      client_key: key,
      scopes: ['exec'],
      granted_at: iso(40 * DAY),
      refresh_expires_at: null,
      absolute_expires_at: null,
    },
    ...over,
  }
}

function plainCred(id: number): MCPCredential {
  return { id, name: `token-${id}`, token: 'rm-xxxx', host_name: '', is_active: true, permissions: PERMS, note: '', created_at: iso(DAY), updated_at: iso(DAY), oauth: null }
}

const kinds = (rows: ReturnType<typeof planCredentialRows>) => rows.map(r => `${r.role}:${r.cred.id}`)

describe('最近使用与闲置', () => {
  it('用过：IDLE_DAYS 天内算最近使用，满 IDLE_DAYS 天不算', () => {
    assert.equal(usedRecently({ last_used_at: iso((IDLE_DAYS - 1) * DAY) }, NOW), true)
    assert.equal(usedRecently({ last_used_at: iso(IDLE_DAYS * DAY) }, NOW), false)
    assert.equal(usedRecently({ last_used_at: null }, NOW), false)
    assert.equal(usedRecently({ last_used_at: 'not-a-date' }, NOW), false)
  })

  it('低频使用的连接器（#311）：隔十几天才调一次，不算「最近无使用」', () => {
    // 界线从 7 天放宽到 30 天：ChatGPT 这类连接器往往低频使用，几周没调用很正常
    assert.ok(IDLE_DAYS >= 30)
    assert.equal(usedRecently({ last_used_at: iso(9 * DAY) }, NOW), true)
    assert.equal(usedRecently({ last_used_at: iso(20 * DAY) }, NOW), true)
    assert.equal(isIdle({ ...oauthCred(1, 1, 'k'), last_used_at: iso(20 * DAY) }, NOW), false)
  })

  it('闲置：用过的看最近一次使用，没用过的看授权时间', () => {
    const base = oauthCred(1, 1, 'k')
    assert.equal(isIdle({ ...base, last_used_at: iso((IDLE_DAYS + 1) * DAY) }, NOW), true)
    assert.equal(isIdle({ ...base, last_used_at: iso(DAY) }, NOW), false)
    assert.equal(isIdle(base, NOW), true) // 授权 40 天、从没用过
    const fresh = oauthCred(2, 2, 'k', { oauth: { ...base.oauth!, granted_at: iso(2 * DAY) } })
    assert.equal(isIdle(fresh, NOW), false) // 刚授权不久没来得及用，不算闲置
    const weeks = oauthCred(3, 3, 'k', { oauth: { ...base.oauth!, granted_at: iso(20 * DAY) } })
    assert.equal(isIdle(weeks, NOW), false) // 授权了三周还没调用过：低频连接器，不算闲置
  })

  it('时间解析不出来：不闲置（宁可少提示）', () => {
    const base = oauthCred(1, 1, 'k')
    assert.equal(isIdle({ ...base, last_used_at: 'x', oauth: { ...base.oauth!, granted_at: 'y' } }, NOW), false)
  })

  it('徽标文字只在闲置时有', () => {
    assert.equal(idleBadgeText(oauthCred(1, 1, 'k'), NOW), `最近 ${IDLE_DAYS} 天无使用`)
    assert.equal(idleBadgeText(oauthCred(1, 1, 'k', { last_used_at: iso(1000) }), NOW), '')
  })
})

describe('按应用分组', () => {
  it('同一个应用两条以上：授权编号最大的是当前，其余是较早的（新的在前）', () => {
    const creds = [oauthCred(10, 3, 'a'), oauthCred(11, 5, 'a'), oauthCred(12, 4, 'a')]
    const g = groupOAuthCredentials(creds, NOW).get('a')!
    assert.equal(g.current.id, 11)
    assert.deepEqual(g.older.map(c => c.id), [12, 10])
    assert.equal(g.clientName, 'ChatGPT')
  })

  it('单条授权、普通令牌、没有分组键的授权都不成组', () => {
    const noKey = oauthCred(3, 3, '')
    noKey.oauth!.client_key = undefined
    const groups = groupOAuthCredentials([oauthCred(1, 1, 'solo'), plainCred(2), noKey, oauthCred(4, 4, '')], NOW)
    assert.equal(groups.size, 0)
  })

  it('不同应用各自成组，互不影响', () => {
    const creds = [oauthCred(1, 1, 'a'), oauthCred(2, 2, 'a'), oauthCred(3, 3, 'b', {}, 'Claude'), oauthCred(4, 4, 'b', {}, 'Claude')]
    const groups = groupOAuthCredentials(creds, NOW)
    assert.deepEqual([...groups.keys()].sort(), ['a', 'b'])
    assert.equal(groups.get('b')!.clientName, 'Claude')
  })

  it('较早授权里最近 IDLE_DAYS 天内用过的条数', () => {
    const creds = [
      oauthCred(1, 1, 'a', { last_used_at: iso(DAY) }),
      oauthCred(2, 2, 'a', { last_used_at: iso(9 * DAY) }), // 低频连接器隔了 9 天才调一次：仍算最近使用
      oauthCred(3, 3, 'a', { last_used_at: iso((IDLE_DAYS + 10) * DAY) }),
      oauthCred(4, 4, 'a', { last_used_at: iso(60 * 1000) }), // 当前行自己的使用不计入「较早的」
    ]
    assert.equal(groupOAuthCredentials(creds, NOW).get('a')!.recentUseCount, 2)
  })
})

describe('凭据列表的渲染顺序', () => {
  const creds = [plainCred(1), oauthCred(10, 3, 'a'), plainCred(2), oauthCred(11, 5, 'a'), oauthCred(12, 4, 'a'), oauthCred(13, 6, 'solo')]

  it('折叠：较早的授权不出现，只剩当前行（带说明条）；其余行的相对顺序不变', () => {
    assert.deepEqual(kinds(planCredentialRows(creds, new Set(), NOW)), ['plain:1', 'plain:2', 'current:11', 'plain:13'])
  })

  it('展开：较早的授权（新的在前）紧跟在当前行后面', () => {
    assert.deepEqual(kinds(planCredentialRows(creds, new Set(['a']), NOW)), ['plain:1', 'plain:2', 'current:11', 'older:12', 'older:10', 'plain:13'])
  })

  it('当前行带着组与展开状态；较早的行恒为展开；普通行没有组', () => {
    const open = planCredentialRows(creds, new Set(['a']), NOW)
    const cur = open.find(r => r.role === 'current')!
    assert.equal(cur.expanded, true)
    assert.equal(cur.group?.key, 'a')
    assert.ok(open.filter(r => r.role === 'older').every(r => r.expanded === true && r.group?.key === 'a'))
    assert.ok(open.filter(r => r.role === 'plain').every(r => r.group === null && r.expanded === false))
    assert.equal(planCredentialRows(creds, new Set(), NOW).find(r => r.role === 'current')!.expanded, false)
  })

  it('没有任何成组的授权：原样输出', () => {
    const plain = [plainCred(1), oauthCred(2, 2, 'x'), plainCred(3)]
    assert.deepEqual(kinds(planCredentialRows(plain, new Set(), NOW)), ['plain:1', 'plain:2', 'plain:3'])
  })

  it('每一条凭据最多出现一次：全部展开时数量与输入一致', () => {
    const rows = planCredentialRows(creds, new Set(['a']), NOW)
    assert.equal(rows.length, creds.length)
    assert.equal(new Set(rows.map(r => r.cred.id)).size, creds.length)
  })

  it('当前行不在列表最前面时，组仍锚定在当前行的位置', () => {
    const list = [oauthCred(10, 5, 'a'), plainCred(1), oauthCred(11, 3, 'a')]
    assert.deepEqual(kinds(planCredentialRows(list, new Set(), NOW)), ['current:10', 'plain:1'])
    assert.deepEqual(kinds(planCredentialRows(list, new Set(['a']), NOW)), ['current:10', 'older:11', 'plain:1'])
  })

  it('展开状态按应用各记各的', () => {
    const two = [oauthCred(1, 1, 'a'), oauthCred(2, 2, 'a'), oauthCred(3, 3, 'b', {}, 'Claude'), oauthCred(4, 4, 'b', {}, 'Claude')]
    assert.deepEqual(kinds(planCredentialRows(two, new Set(['b']), NOW)), ['current:2', 'current:4', 'older:3'])
  })
})

describe('说明条与确认文案', () => {
  const g = groupOAuthCredentials(
    [oauthCred(1, 3, 'a', { last_used_at: iso(DAY) }), oauthCred(2, 4, 'a'), oauthCred(3, 5, 'a')],
    NOW
  ).get('a')!

  it('说明条：几条较早的授权、其中几条最近还在用', () => {
    assert.equal(groupBarText(g), `同一应用还有 2 条较早的授权，其中 1 条最近 ${IDLE_DAYS} 天内还在使用`)
    const idleOnly = groupOAuthCredentials([oauthCred(1, 3, 'a'), oauthCred(2, 4, 'a')], NOW).get('a')!
    assert.equal(groupBarText(idleOnly), `同一应用还有 1 条较早的授权，最近 ${IDLE_DAYS} 天都没有使用`)
  })

  it('较早授权行上指向当前的那一条', () => {
    assert.equal(olderBadgeText(g), '较早的授权 · 当前是 #5')
  })

  it('撤销确认：写清撤销哪几条、保留哪条、令牌立即失效，还在用的要提醒', () => {
    const text = revokeOlderConfirmText(g)
    assert.match(text, /「ChatGPT」较早的 2 条授权（#4、#3）/)
    assert.match(text, /保留当前的授权 #5/)
    assert.match(text, /立即失效/)
    assert.match(text, new RegExp(`其中 1 条最近 ${IDLE_DAYS} 天内还在使用`))
    assert.match(text, /不可撤销/)
  })

  it('撤销确认：没有还在用的就不提醒；但永远说明「最近无使用」不代表不再需要（#311）', () => {
    const idleOnly = groupOAuthCredentials([oauthCred(1, 3, 'a'), oauthCred(2, 4, 'a')], NOW).get('a')!
    const text = revokeOlderConfirmText(idleOnly)
    assert.doesNotMatch(text, /还在使用/)
    assert.match(text, /不代表不再需要/)
    assert.match(text, /低频使用/)
    assert.match(revokeOlderConfirmText(g), /不代表不再需要/)
  })

  it('撤销结果：全成功 / 全失败 / 部分失败', () => {
    assert.equal(revokeOlderResultText('ChatGPT', 2, 0), '已撤销「ChatGPT」较早的 2 条授权')
    assert.equal(revokeOlderResultText('ChatGPT', 0, 2), '撤销「ChatGPT」较早的授权失败（2 条）')
    assert.equal(revokeOlderResultText('ChatGPT', 1, 1), '已撤销 1 条，另有 1 条撤销失败，请重试')
  })
})

describe('设置页「已授权的应用」里标出较早的授权', () => {
  const row = (id: number, key: string, over: Partial<OAuthGrantRow> = {}) => ({ id, client_key: key, revoked: false, live: true, ...over }) as Pick<OAuthGrantRow, 'id' | 'client_key' | 'revoked' | 'live'>

  it('同一个应用有更新的在用授权：旧的指向最新的那一条', () => {
    const idx = newerGrantIndex([row(5, 'a'), row(4, 'a'), row(3, 'a')])
    assert.deepEqual([...idx.entries()].sort((x, y) => x[0] - y[0]), [[3, 5], [4, 5]])
  })

  it('已撤销的与还在等连接器取令牌的授权不参与：既不被标记，也不当「最新」', () => {
    const idx = newerGrantIndex([row(6, 'a', { live: false }), row(5, 'a'), row(4, 'a', { revoked: true }), row(3, 'a')])
    assert.deepEqual([...idx.entries()], [[3, 5]])
  })

  it('没有分组键 / 只有一条 / 不同应用：没有标记', () => {
    assert.equal(newerGrantIndex([row(2, ''), row(1, '')]).size, 0)
    assert.equal(newerGrantIndex([row(1, 'a')]).size, 0)
    assert.equal(newerGrantIndex([row(2, 'a'), row(1, 'b')]).size, 0)
  })
})
