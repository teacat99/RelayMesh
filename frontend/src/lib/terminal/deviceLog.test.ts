// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import { LOG_OFF_NOTE, LOG_OFF_STEPS, LOG_SOURCES, deviceLogEntry, deviceLogError, logCopyText, logLevel, logLevelClass, logMetaText, logReadAt, logSourceHint } from './deviceLog'

describe('deviceLogEntry', () => {
  it('Agent 自报了能力且在线才给入口：开着与没开都给，没开时说明怎么打开', () => {
    const on = deviceLogEntry({ online: true, log_read: 'on' })
    assert.equal(on?.state, 'on')
    assert.match(on!.title, /审计/)
    const off = deviceLogEntry({ online: true, log_read: 'off' })
    assert.equal(off?.state, 'off')
    assert.match(off!.title, /手机上/)
  })
  it('没有能力、不在线、不认识的取值都没有入口', () => {
    assert.equal(deviceLogEntry({ online: true }), null)
    assert.equal(deviceLogEntry({ online: true, log_read: '' }), null)
    assert.equal(deviceLogEntry({ online: true, log_read: 'maybe' }), null)
    assert.equal(deviceLogEntry({ online: false, log_read: 'on' }), null)
    assert.equal(deviceLogEntry(null), null)
    assert.equal(deviceLogEntry(undefined), null)
  })
})

describe('日志来源', () => {
  it('两个来源各有说法，认得出各自的内容', () => {
    assert.deepEqual(LOG_SOURCES.map(s => s.id), ['device', 'agent'])
    assert.match(logSourceHint('device'), /保活巡检/)
    assert.match(logSourceHint('agent'), /连接/)
  })
})

describe('deviceLogError', () => {
  it('没有允许：给出 off 形态，并有手机上的步骤', () => {
    const e = deviceLogError('log_read_off', '原话')
    assert.equal(e.kind, 'off')
    assert.match(e.text, /还没有允许/)
    assert.ok(LOG_OFF_STEPS.length >= 3)
    assert.match(LOG_OFF_NOTE, /只能在手机上打开/)
  })
  it('限频：按服务端给的秒数提示，缺省 5 秒，小数向上取整', () => {
    assert.deepEqual(deviceLogError('rate_limited', '', 4), { kind: 'wait', text: '读得太频繁了，4 秒后再读。', retryAfter: 4 })
    assert.equal(deviceLogError('rate_limited', '').retryAfter, 5)
    assert.equal(deviceLogError('rate_limited', '', 2.2).retryAfter, 3)
    assert.equal(deviceLogError('rate_limited', '', -1).retryAfter, 5)
    assert.equal(deviceLogError('log_busy', '').kind, 'wait')
  })
  it('离线、不提供、超时、读取失败各有各的说法', () => {
    assert.equal(deviceLogError('host_offline', '').kind, 'offline')
    assert.equal(deviceLogError('log_unsupported', '').kind, 'unsupported')
    assert.match(deviceLogError('log_timeout', '').text, /后台被系统限速/)
    assert.match(deviceLogError('log_read_failed', '').text, /读取日志文件失败/)
    assert.match(deviceLogError('agent_refused', '').text, /版本/)
    assert.equal(deviceLogError('network', '').kind, 'error')
  })
  it('不认识的代码回落到服务端的原话，没有原话也有兜底', () => {
    assert.equal(deviceLogError('weird', '服务端说的话').text, '服务端说的话')
    assert.equal(deviceLogError('weird', '').text, '读取失败。')
    assert.equal(deviceLogError('weird', '服务端说的话').kind, 'error')
  })
})

describe('logLevel', () => {
  it('认设备日志的行首等级，F 当 E', () => {
    assert.equal(logLevel('07-12 10:00:05.123 I/KeepAlive: 巡检'), 'I')
    assert.equal(logLevel('07-12 10:00:05.123 W/PrivSupervisor: 授权被拒'), 'W')
    assert.equal(logLevel('07-12 10:00:05 E/AgentService: 启动失败'), 'E')
    assert.equal(logLevel('07-12 10:00:05.123 F/Boom: 崩了'), 'E')
    assert.equal(logLevel('07-12 10:00:05.123 D/X: d'), 'D')
  })
  it('Agent 日志与别的格式没有等级', () => {
    assert.equal(logLevel('2026/12/10 23:45:01 连接 Hub 成功'), '')
    assert.equal(logLevel('任意一行'), '')
    assert.equal(logLevel(''), '')
    assert.equal(logLevel('xx 07-12 10:00:05.123 E/Tag: msg'), '') // 等级只认行首
  })
  it('等级对应颜色：错误红、警告琥珀、调试灰、其余默认', () => {
    assert.match(logLevelClass('E'), /destructive/)
    assert.match(logLevelClass('W'), /amber/)
    assert.match(logLevelClass('D'), /muted/)
    assert.equal(logLevelClass('I'), '')
    assert.equal(logLevelClass(''), '')
  })
})

describe('读取时刻与摘要', () => {
  it('时刻按本地时区写成 HH:mm:ss，没有或不合理返回空串', () => {
    const d = new Date(2026, 11, 10, 9, 5, 7)
    assert.equal(logReadAt(d.getTime()), '09:05:07')
    assert.equal(logReadAt(0), '')
    assert.equal(logReadAt(undefined), '')
    assert.equal(logReadAt(Number.NaN), '')
  })
  it('摘要：行数、是否截断、设备时钟', () => {
    const at = new Date(2026, 11, 10, 23, 59, 1).getTime()
    assert.equal(logMetaText({ lines: ['a', 'b'], truncated: false, at }), '最近 2 行 · 设备时钟 23:59:01')
    assert.equal(logMetaText({ lines: ['a'], truncated: true, at: 0 }), '最近 1 行 · 更早的内容没有显示')
  })
  it('复制用的文本每行一条，没有多余的结尾换行', () => {
    assert.equal(logCopyText(['a', 'b', 'c']), 'a\nb\nc')
    assert.equal(logCopyText([]), '')
  })
})
