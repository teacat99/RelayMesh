// 运行：pnpm --dir frontend run test:unit
// #426：Hub 对手机主机的新建会话最多等 10 + 20 = 30 秒；浏览器的请求超时必须比它长，
// 否则 Hub 的「没有应答」结论（504 + 原因）到不了界面，用户只看到一个笼统的网络超时。
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'

import { OPEN_TIMEOUT_MS, SSH_TIMEOUT_MS, openSessionTimeoutMs } from './terminalTimeouts'

const HUB_MAX_OPEN_WAIT_MS = 10_000 + 20_000
const AXIOS_DEFAULT_TIMEOUT_MS = 15_000

describe('新建会话请求的超时', () => {
  it('本机会话：比 Hub 对手机主机的最长等待还长，也比默认的 15 秒长', () => {
    const t = openSessionTimeoutMs({})
    assert.equal(t, OPEN_TIMEOUT_MS)
    assert.ok(t > HUB_MAX_OPEN_WAIT_MS, `${t} 应大于 ${HUB_MAX_OPEN_WAIT_MS}`)
    assert.ok(t > AXIOS_DEFAULT_TIMEOUT_MS)
  })

  it('SSH 会话：仍然用更长的 SSH 超时（网关要先拨号、认证）', () => {
    const t = openSessionTimeoutMs({ ssh_target: 'target-1' })
    assert.equal(t, SSH_TIMEOUT_MS)
    assert.ok(t > OPEN_TIMEOUT_MS)
    assert.ok(t > HUB_MAX_OPEN_WAIT_MS)
  })

  it('空的 ssh_target 当作本机会话', () => {
    assert.equal(openSessionTimeoutMs({ ssh_target: '' }), OPEN_TIMEOUT_MS)
  })
})
