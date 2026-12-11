// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { RecordEncryptionView, RunUsageView } from '@/api/terminal'
import { capRule, fmtCount, keyCustodyHint, oldestLine, sealedLine, summarizeEncryption, summarizeHostCoverage, toneClass, usageLine } from './runStorage'

const off: RecordEncryptionView = { switch: false, state: 'off', source: '', key_id: '', seal_failures: 0 }
const active: RecordEncryptionView = {
  switch: true,
  state: 'active',
  source: 'file',
  key_id: 'AB12-CD34-EF56-0789',
  file: 'keys/records.key',
  seal_failures: 0,
}
const usage = (total: number, sealed: number, active = 0, oldest?: string): RunUsageView => ({ total, sealed, active, oldest })

describe('fmtCount', () => {
  it('千分位分隔', () => {
    assert.equal(fmtCount(0), '0')
    assert.equal(fmtCount(100000), '100,000')
    assert.equal(fmtCount(1234.9), '1,234')
  })
})

describe('usageLine / capRule', () => {
  it('统计失败时如实说明', () => {
    assert.equal(usageLine(undefined, 100000), '暂时无法统计')
  })
  it('带上限与进行中的条数', () => {
    assert.equal(usageLine(usage(1234, 0, 2), 100000), '1,234 条（上限 100,000 条），其中 2 条进行中或待批准')
    assert.equal(usageLine(usage(5, 0), 0), '5 条（不限条数）')
  })
  it('清理规则：有上限时说明只删已结束的、进行中的不删；无上限时指向环境变量', () => {
    const capped = capRule(5000, 30)
    assert.match(capped, /超过 5,000 条/)
    assert.match(capped, /进行中与待批准的永远不删/)
    assert.match(capped, /30 天/)
    assert.match(capRule(0, 30), /RELAYMESH_TERMINAL_RUN_MAX/)
  })
})

describe('oldestLine', () => {
  it('没有或无法解析时给「—」', () => {
    assert.equal(oldestLine(undefined), '—')
    assert.equal(oldestLine(usage(0, 0)), '—')
    assert.equal(oldestLine(usage(1, 0, 0, 'not a date')), '—')
  })
  it('按本地时区给到分钟', () => {
    assert.match(oldestLine(usage(1, 0, 0, '2026-11-10T08:05:09Z')), /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$/)
  })
})

describe('sealedLine', () => {
  it('空库、全明文、全加密、新旧混合', () => {
    assert.equal(sealedLine(undefined, off), '暂时无法统计')
    assert.equal(sealedLine(usage(0, 0), active), '还没有运行记录')
    assert.equal(sealedLine(usage(10, 0), off), '没有已加密的记录')
    assert.match(sealedLine(usage(10, 0), active), /开启加密之前写入的，不会被改写/)
    assert.equal(sealedLine(usage(10, 10), active), '全部 10 条已加密')
    assert.equal(sealedLine(usage(10, 4), active), '4 条已加密，6 条是明文（开启加密之前写入的，不会被改写）')
  })
})

describe('summarizeEncryption', () => {
  it('未开启：说明明文保存与开启办法，只影响之后写入的记录', () => {
    const s = summarizeEncryption(off, 0)
    assert.equal(s.tone, 'muted')
    assert.equal(s.badge, '未开启')
    assert.match(s.detail, /RELAYMESH_RECORD_ENCRYPT/)
    assert.match(s.detail, /之后写入/)
  })
  it('未开启且 Hub 认识设置页开关（#363）：指向设置页里的开关，不再让人改环境变量重启', () => {
    for (const overridden of [false, true]) {
      const s = summarizeEncryption({ ...off, overridden, env_default: false }, 0)
      assert.equal(s.badge, '未开启')
      assert.match(s.detail, /记录加密开关/)
      assert.match(s.detail, /不用重启服务/)
      assert.doesNotMatch(s.detail, /RELAYMESH_RECORD_ENCRYPT/)
      assert.match(s.detail, /之后写入/)
    }
  })
  it('已开启且正常：给来源与指纹', () => {
    const s = summarizeEncryption(active, 3)
    assert.equal(s.tone, 'ok')
    assert.equal(s.badge, '已开启')
    assert.match(s.detail, /keys\/records\.key/)
    assert.match(s.detail, /AB12-CD34-EF56-0789/)
    assert.match(summarizeEncryption({ ...active, source: 'env', file: undefined }, 0).detail, /RELAYMESH_RECORD_KEY/)
  })
  it('有加密失败：提醒查日志并降级为警告', () => {
    const s = summarizeEncryption({ ...active, seal_failures: 2 }, 3)
    assert.equal(s.tone, 'warn')
    assert.match(s.detail, /2 次加密失败/)
  })
  it('开着但没有密钥 / 密钥无效：如实说新记录仍是明文，并给修复办法', () => {
    const noKey = summarizeEncryption({ ...off, switch: true, state: 'no_key', error: '没有可用的终端记录密钥' }, 0)
    assert.equal(noKey.tone, 'warn')
    assert.match(noKey.detail, /仍是明文/)
    assert.match(noKey.detail, /没有可用的终端记录密钥/)
    const bad = summarizeEncryption({ ...off, switch: true, state: 'key_error', error: '终端记录密钥无效' }, 5)
    assert.equal(bad.tone, 'warn')
    assert.equal(bad.badge, '密钥无效')
    assert.match(bad.detail, /不要用新密钥覆盖旧密钥/)
  })
  it('关着但库里有密文：密钥在则旧记录仍可读，密钥不在则提示放回密钥', () => {
    const readable = summarizeEncryption({ ...off, source: 'file', key_id: 'AB12-CD34-EF56-0789', file: 'keys/records.key' }, 7)
    assert.equal(readable.tone, 'muted')
    assert.equal(readable.badge, '已关闭（旧记录仍可读）')
    assert.match(readable.detail, /7 条/)
    const lost = summarizeEncryption(off, 7)
    assert.equal(lost.tone, 'warn')
    assert.equal(lost.badge, '已关闭，且密钥缺失')
    assert.match(lost.detail, /无法解开/)
    const badOff = summarizeEncryption({ ...off, error: '终端记录密钥无效' }, 7)
    assert.equal(badOff.tone, 'warn')
  })
  it('说明里永远不含密钥内容（只有指纹）', () => {
    const s = summarizeEncryption(active, 1)
    assert.doesNotMatch(s.detail, /[A-Za-z0-9+/]{40,}/)
  })
})

describe('keyCustodyHint', () => {
  it('文件来源强调不在数据库文件里、要另外保管', () => {
    const h = keyCustodyHint(active)
    assert.match(h, /不在数据库文件里/)
    assert.match(h, /另外保管/)
  })
  it('环境变量来源提醒自行保管；没有密钥不显示', () => {
    assert.match(keyCustodyHint({ ...active, source: 'env' }), /自行保管/)
    assert.equal(keyCustodyHint(off), '')
  })
})

describe('toneClass', () => {
  it('三种语气三套样式', () => {
    assert.notEqual(toneClass('ok'), toneClass('warn'))
    assert.notEqual(toneClass('ok'), toneClass('muted'))
    assert.match(toneClass('warn'), /amber/)
  })
})

describe('summarizeHostCoverage', () => {
  it('全部在线主机都已启用：绿色，如实写数量', () => {
    const s = summarizeHostCoverage({ online: 3, enabled: 3, unsupported: 0 })
    assert.equal(s.tone, 'ok')
    assert.equal(s.badge, '3/3 台已启用')
    assert.match(s.detail, /全部 3 台在线主机都在加密/)
    assert.match(s.detail, /会话记录与命令输出/)
  })
  it('有主机没升级：警告，说明它们的新记录仍是明文，以及升级后自动加密', () => {
    const s = summarizeHostCoverage({ online: 4, enabled: 1, unsupported: 3 })
    assert.equal(s.tone, 'warn')
    assert.equal(s.badge, '1/4 台已启用')
    assert.match(s.detail, /3 台的 Agent 还没升级/)
    assert.match(s.detail, /仍是明文/)
    assert.match(s.detail, /命令输出/)
    assert.match(s.detail, /自动加密/)
  })
  it('没有在线主机：不报警，也不假装有覆盖', () => {
    const s = summarizeHostCoverage({ online: 0, enabled: 0, unsupported: 0 })
    assert.equal(s.tone, 'muted')
    assert.equal(s.badge, '没有在线主机')
  })
  it('一台都没启用时数量照实写，不写成「全部」', () => {
    const s = summarizeHostCoverage({ online: 2, enabled: 0, unsupported: 2 })
    assert.equal(s.tone, 'warn')
    assert.equal(s.badge, '0/2 台已启用')
    assert.doesNotMatch(s.detail, /全部/)
  })
})
