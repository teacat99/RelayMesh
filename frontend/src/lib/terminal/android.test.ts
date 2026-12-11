// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import { ANDROID_OFFLINE_HINT, ENV_ANDROID, androidBadge, androidOfflineHint, androidProvider, androidUpdateNote, isAndroidHost } from './android'

describe('isAndroidHost', () => {
  it('只认 env=android', () => {
    assert.equal(isAndroidHost({ env: ENV_ANDROID }), true)
    assert.equal(isAndroidHost({ env: 'ANDROID' }), false)
    assert.equal(isAndroidHost({ env: '' }), false)
    assert.equal(isAndroidHost({}), false)
    assert.equal(isAndroidHost(null), false)
    assert.equal(isAndroidHost(undefined), false)
  })
})

describe('androidProvider', () => {
  it('三种提供者各有说法，没报或不认识时按普通 App 权限', () => {
    assert.equal(androidProvider('native').label, '普通 App 权限')
    assert.equal(androidProvider('shizuku').label, 'Shizuku 权限')
    assert.equal(androidProvider('su').label, 'Root 权限（su）')
    assert.equal(androidProvider(undefined).label, '普通 App 权限')
    assert.equal(androidProvider('root-me-please').label, '普通 App 权限')
  })
  it('说明里写清楚各自的边界', () => {
    assert.match(androidProvider('native').title, /碰不到其他 App 的数据/)
    assert.match(androidProvider('su').title, /root/)
  })
})

describe('androidBadge', () => {
  it('不是 Android 就没有标签', () => {
    assert.equal(androidBadge({}), null)
    assert.equal(androidBadge({ env: '' , prov: 'su' }), null)
  })
  it('Android 的标签带着权限说明', () => {
    const b = androidBadge({ env: 'android', prov: 'su' })
    assert.ok(b)
    assert.equal(b.text, 'Android')
    assert.match(b.title, /Root 权限（su）/)
    assert.match(androidBadge({ env: 'android' })!.title, /普通 App 权限/)
  })
})

describe('androidOfflineHint', () => {
  it('只有离线的 Android 主机才有，说清原因与做法', () => {
    assert.equal(androidOfflineHint({ env: 'android', online: false }), ANDROID_OFFLINE_HINT)
    assert.equal(androidOfflineHint({ env: 'android', online: true }), null)
    assert.equal(androidOfflineHint({ online: false }), null)
    // 原因（系统停了 App 的后台连接）与做法（白名单 + 常驻通知）分开断言：只删其中一句也要被发现
    const [causes, action] = ANDROID_OFFLINE_HINT.split('请在手机上')
    assert.ok(action, '说明应当分「原因」与「做法」两句')
    assert.match(causes!, /省电/)
    assert.match(causes!, /自启动/)
    assert.match(causes!, /电池优化/)
    assert.match(action, /白名单/)
    assert.match(action, /常驻通知/)
  })
})

describe('androidUpdateNote', () => {
  it('Android 的 Agent 随 App 更新；别的主机没有这句话', () => {
    const n = androidUpdateNote({ env: 'android' })
    assert.ok(n)
    assert.equal(n.text, '随 App 更新')
    assert.match(n.title, /安装新版 App/)
    assert.equal(androidUpdateNote({}), null)
  })
})
