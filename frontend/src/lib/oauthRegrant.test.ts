// 运行：pnpm --dir frontend run test:unit
// 同一个应用再次授权（#294）：授权页「沿用旧设置」「批准后撤销旧授权」的默认值与请求体。
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { MCPPermissions, OAuthPreviousGrant } from '../api/client'
import {
  buildApproveBody,
  decisionErrorInfo,
  defaultInheritSource,
  INHERIT_HELP,
  NO_INHERIT_HELP,
  NO_SOURCE_HELP,
  NO_SUPERSEDE_HELP,
  notInheritedNotes,
  previousSettingsText,
  previousStateText,
  previousUsageText,
  regrantDefaults,
  STALE_PREVIOUS_CODE,
  STALE_PREVIOUS_MESSAGE,
  SUPERSEDE_HELP,
  supersedeIds,
  supersedeLabel,
  supersedeRiskText,
} from './oauthRegrant'

const PERMS: MCPPermissions = {
  feedback: true,
  sessions: true,
  system_info: true,
  skills: true,
  configure: true,
  execute: true,
  terminal: true,
  terminal_files: false,
  terminal_compat: false,
  launcher: false,
  archive: false,
} as MCPPermissions

function prev(grantId: number, over: Partial<OAuthPreviousGrant> = {}): OAuthPreviousGrant {
  return {
    grant_id: grantId,
    credential_id: grantId + 100,
    created_at: '2026-10-29T07:46:00Z',
    last_used_at: null,
    live: true,
    is_active: true,
    terminal_hosts: ['dev-box'],
    terminal_mode_cap: 'auto',
    permissions: PERMS,
    expires_at: null,
    has_limits: false,
    allowed_cidr_count: 0,
    whole_fs: false,
    ...over,
  }
}

describe('默认沿用哪一条旧授权', () => {
  it('取列表里第一条连接器已经取过令牌的（新的在前）', () => {
    const list = [prev(5, { live: false }), prev(4), prev(3)]
    assert.equal(defaultInheritSource(list)?.grant_id, 4)
  })

  it('全是半成品授权时没有可沿用的来源', () => {
    assert.equal(defaultInheritSource([prev(5, { live: false }), prev(4, { live: false })]), null)
  })

  it('没有旧授权时也没有', () => {
    assert.equal(defaultInheritSource([]), null)
  })

  it('已停用但取过令牌的旧授权仍可沿用（设置是管理员调好的，停用只是开关）', () => {
    assert.equal(defaultInheritSource([prev(4, { is_active: false })])?.grant_id, 4)
  })
})

describe('两个勾选框的默认值', () => {
  it('有在用的旧授权：默认沿用，但默认不撤销（#311：低频使用的连接器可能还握着旧授权）', () => {
    assert.deepEqual(regrantDefaults([prev(4), prev(3)]), { inherit: true, supersede: false })
  })

  it('不按「多久没用过」猜：旧授权很久没用、从没被调用过，默认也不撤销', () => {
    assert.deepEqual(regrantDefaults([prev(4, { last_used_at: '2020-01-01T00:00:00Z' })]), { inherit: true, supersede: false })
    assert.deepEqual(regrantDefaults([prev(4, { last_used_at: null })]), { inherit: true, supersede: false })
    assert.deepEqual(regrantDefaults([prev(4, { is_active: false })]), { inherit: true, supersede: false })
  })

  it('半成品与在用的并存：只要有一条在用的，就不默认撤销（不顺手清掉半成品，免得误撤）', () => {
    assert.deepEqual(regrantDefaults([prev(5, { live: false }), prev(4)]), { inherit: true, supersede: false })
  })

  it('只有半成品旧授权：不沿用（没有价值），默认撤销它们（没有任何东西在用）', () => {
    assert.deepEqual(regrantDefaults([prev(4, { live: false })]), { inherit: false, supersede: true })
    assert.deepEqual(regrantDefaults([prev(5, { live: false }), prev(4, { live: false })]), { inherit: false, supersede: true })
  })

  it('第一次授权这个应用：两个都不勾（页面也不显示这一块）', () => {
    assert.deepEqual(regrantDefaults([]), { inherit: false, supersede: false })
  })

  it('撤销的编号是列出的全部旧授权，顺序不变', () => {
    assert.deepEqual(supersedeIds([prev(5, { live: false }), prev(4), prev(3)]), [5, 4, 3])
  })
})

describe('批准请求体', () => {
  it('沿用 + 撤销：只带 inherit_from 与 supersede，不发主机和模式上限（发了会盖掉旧值）', () => {
    const body = buildApproveBody('req-1', [prev(4), prev(3)], { inherit: true, supersede: true })
    assert.deepEqual(body, { approve: true, nonce: 'req-1', inherit_from: 4, supersede: [4, 3] })
    assert.equal('terminal_hosts' in body, false)
    assert.equal('terminal_mode_cap' in body, false)
  })

  it('不沿用：与以前一模一样，全部主机、approve 模式', () => {
    const body = buildApproveBody('req-1', [prev(4)], { inherit: false, supersede: false })
    assert.deepEqual(body, { approve: true, nonce: 'req-1', terminal_hosts: ['*'], terminal_mode_cap: 'approve' })
  })

  it('沿用但不撤销：旧授权全部保留', () => {
    const body = buildApproveBody('req-1', [prev(4)], { inherit: true, supersede: false })
    assert.equal(body.inherit_from, 4)
    assert.equal('supersede' in body, false)
  })

  it('不沿用但撤销：新授权用默认设置，旧授权在拿到令牌后撤销', () => {
    const body = buildApproveBody('req-1', [prev(4)], { inherit: false, supersede: true })
    assert.deepEqual(body, { approve: true, nonce: 'req-1', terminal_hosts: ['*'], terminal_mode_cap: 'approve', supersede: [4] })
  })

  it('第一次授权：没有旧授权就什么都不带，与旧版页面发的请求体一致', () => {
    const body = buildApproveBody('req-1', [], { inherit: true, supersede: true })
    assert.deepEqual(body, { approve: true, nonce: 'req-1', terminal_hosts: ['*'], terminal_mode_cap: 'approve' })
  })

  it('勾了沿用但没有可沿用的来源（列表在两次读取之间变了）：按不沿用处理，不发必然被拒的编号', () => {
    const body = buildApproveBody('req-1', [prev(4, { live: false })], { inherit: true, supersede: true })
    assert.equal('inherit_from' in body, false)
    assert.deepEqual(body.terminal_hosts, ['*'])
    assert.deepEqual(body.supersede, [4])
  })
})

describe('旧授权的展示文字', () => {
  it('状态：使用中 / 已停用 / 半成品', () => {
    assert.equal(previousStateText({ live: true, is_active: true }), '正在使用中')
    assert.equal(previousStateText({ live: true, is_active: false }), '已停用')
    assert.equal(previousStateText({ live: false, is_active: true }), '批准了但连接器没来取过令牌')
  })

  it('设置：主机与模式上限来自旧凭据现在的值', () => {
    const text = previousSettingsText(prev(4))
    assert.match(text, /dev-box/)
    assert.match(text, /执行模式上限/)
  })

  it('设置：没有限额 / 有效期 / 来源限制时不多说', () => {
    const text = previousSettingsText(prev(4))
    assert.doesNotMatch(text, /有限额|有效期至|限定来源/)
  })

  it('设置：限额、有效期、来源限制都有就都说出来', () => {
    const text = previousSettingsText(prev(4, { has_limits: true, expires_at: '2099-01-02T03:04:00Z', allowed_cidr_count: 2 }))
    assert.match(text, /有限额/)
    assert.match(text, /有效期至 \d{4}-\d{2}-\d{2} \d{2}:\d{2}/)
    assert.match(text, /限定来源 2/)
  })

  it('使用情况：用过说多久之前，没用过说尚未使用', () => {
    const now = Date.parse('2026-10-29T10:00:00Z')
    assert.match(previousUsageText(prev(4, { last_used_at: '2026-10-29T08:00:00Z' }), now), /最近使用 2 小时前/)
    assert.match(previousUsageText(prev(4), now), /尚未使用/)
    assert.match(previousUsageText(prev(4), now), /^授权于 \d{4}-\d{2}-\d{2} \d{2}:\d{2}/)
  })

  it('撤销编号串：#4、#3', () => {
    assert.equal(supersedeLabel([prev(4), prev(3)]), '#4、#3')
    assert.equal(supersedeLabel([]), '')
  })
})

describe('撤销勾选框下面的提醒（#311）', () => {
  const now = Date.parse('2026-11-04T10:00:00Z')

  it('没有旧授权，或旧授权全是半成品：没有提醒', () => {
    assert.equal(supersedeRiskText([], now), '')
    assert.equal(supersedeRiskText([prev(5, { live: false }), prev(4, { live: false })], now), '')
  })

  it('一条在用的旧授权：写明编号、最近一次使用、低频使用与默认没勾选的原因', () => {
    const text = supersedeRiskText([prev(4, { last_used_at: '2026-11-04T08:00:00Z' })], now)
    assert.match(text, /旧授权 #4 是在用的授权/)
    assert.match(text, /最近一次使用是 2 小时前（#4）/)
    assert.match(text, /低频使用/)
    assert.match(text, /要重新连接/)
    assert.match(text, /默认没有勾选/)
  })

  it('几条在用的旧授权：数量写出来，最近一次使用取其中最近的那条（半成品不算）', () => {
    const text = supersedeRiskText(
      [
        prev(6, { live: false }),
        prev(5, { last_used_at: '2026-11-01T10:00:00Z' }),
        prev(4, { last_used_at: '2026-11-04T09:30:00Z' }),
        prev(3, { last_used_at: null }),
      ],
      now
    )
    assert.match(text, /有 3 条旧授权是在用的授权/)
    assert.match(text, /最近一次使用是 30 分钟前（#4）/)
  })

  it('在用但从没被调用过：单数说「它」，多数说「它们」', () => {
    assert.match(supersedeRiskText([prev(4)], now), /它还没有被调用过/)
    assert.match(supersedeRiskText([prev(4), prev(3)], now), /它们都还没有被调用过/)
  })

  it('使用时间解析不出来：当作没有，不报错', () => {
    assert.match(supersedeRiskText([prev(4, { last_used_at: 'not-a-date' })], now), /它还没有被调用过/)
  })

  it('提醒与默认值配套：有提醒时撤销默认不勾，没提醒（全是半成品）时默认勾', () => {
    for (const list of [[prev(4)], [prev(5, { live: false }), prev(4)], [prev(4, { is_active: false })]]) {
      assert.notEqual(supersedeRiskText(list, now), '')
      assert.equal(regrantDefaults(list).supersede, false)
    }
    for (const list of [[prev(4, { live: false })], [prev(5, { live: false }), prev(4, { live: false })]]) {
      assert.equal(supersedeRiskText(list, now), '')
      assert.equal(regrantDefaults(list).supersede, true)
    }
  })
})

describe('沿用时不会带过来的东西', () => {
  it('旧授权开着「允许整个文件系统」：明说不会沿用，并指路到「MCP 与安全」', () => {
    const notes = notInheritedNotes(prev(4, { whole_fs: true }))
    assert.equal(notes.length, 1)
    assert.match(notes[0], /整个文件系统/)
    assert.match(notes[0], /重新验证密码/)
    assert.match(notes[0], /MCP 与安全/)
  })

  it('没开就没有提示；没有来源也没有', () => {
    assert.deepEqual(notInheritedNotes(prev(4)), [])
    assert.deepEqual(notInheritedNotes(null), [])
  })

  it('旧授权状态变化的提示说清楚发生了什么、下一步做什么', () => {
    assert.match(STALE_PREVIOUS_MESSAGE, /已重新读取/)
    assert.match(STALE_PREVIOUS_MESSAGE, /再批准/)
  })
})

describe('勾选框下面的说明文字', () => {
  it('沿用：说清楚带过来什么；不沿用：说清楚是默认设置', () => {
    for (const word of ['主机', '执行模式上限', '权限', '限额', '有效期', '来源限制', '备注']) assert.ok(INHERIT_HELP.includes(word), word)
    assert.match(NO_INHERIT_HELP, /默认设置/)
    assert.match(NO_INHERIT_HELP, /全部主机/)
    assert.match(NO_INHERIT_HELP, /需人工批准/)
    assert.match(NO_SOURCE_HELP, /没有可沿用的设置/)
    assert.match(NO_SOURCE_HELP, /默认设置/)
  })

  it('撤销：写明是拿到令牌「之后」才撤，没来取令牌时旧授权不动；不撤销：旧授权全部保留', () => {
    assert.match(SUPERSEDE_HELP, /拿到令牌之后才撤销/)
    assert.match(SUPERSEDE_HELP, /没来取令牌/)
    assert.match(SUPERSEDE_HELP, /旧授权不会动/)
    assert.match(NO_SUPERSEDE_HELP, /旧授权全部保留/)
  })
})

describe('批准失败时的错误信息', () => {
  it('服务端给了 code 与 error：原样取出（旧授权不可用要能认出来）', () => {
    const e = Object.assign(new Error('Request failed with status code 400'), {
      response: { data: { error: 'previous grant is not available', code: STALE_PREVIOUS_CODE } },
    })
    assert.deepEqual(decisionErrorInfo(e, '提交失败'), { code: STALE_PREVIOUS_CODE, message: 'previous grant is not available' })
  })

  it('经过 withUnlock 归一后的错误（TerminalApiError：自带 code 与 message）也要认出来——页面实际收到的是这一种', () => {
    const e = Object.assign(new Error('previous grant is not available'), { status: 400, code: STALE_PREVIOUS_CODE })
    assert.deepEqual(decisionErrorInfo(e, '提交失败'), { code: STALE_PREVIOUS_CODE, message: 'previous grant is not available' })
  })

  it('axios 自己的错误码（ERR_BAD_REQUEST）不会盖过服务端给的 code', () => {
    const e = Object.assign(new Error('Request failed with status code 400'), {
      code: 'ERR_BAD_REQUEST',
      response: { data: { error: 'previous grant is not available', code: STALE_PREVIOUS_CODE } },
    })
    assert.equal(decisionErrorInfo(e, '提交失败').code, STALE_PREVIOUS_CODE)
  })

  it('没有 response（网络错误）：退回错误自己的文字', () => {
    assert.deepEqual(decisionErrorInfo(new Error('Network Error'), '提交失败'), { code: '', message: 'Network Error' })
  })

  it('什么都取不到：用兜底文字，不抛错', () => {
    assert.deepEqual(decisionErrorInfo(null, '提交失败'), { code: '', message: '提交失败' })
    assert.deepEqual(decisionErrorInfo('boom', '提交失败'), { code: '', message: '提交失败' })
    assert.deepEqual(decisionErrorInfo({ response: { data: { error: 42, code: 7 } } }, '提交失败'), { code: '', message: '提交失败' })
  })
})
