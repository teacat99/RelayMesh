// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import { buildAndroidConnect } from './androidConnect'

const PIN = `sha256:${'ab'.repeat(32)}`

describe('buildAndroidConnect', () => {
  it('内置 HTTPS：地址 + 指纹', () => {
    const r = buildAndroidConnect({ cert: 'pinned', host: '192.168.1.20', port: '18776', pin: PIN })
    assert.equal(r.ok, true)
    assert.equal(r.serverUrl, 'https://192.168.1.20:18776')
    assert.equal(r.text, `--server https://192.168.1.20:18776 --pin ${PIN}`)
    assert.deepEqual(r.errors, [])
    assert.deepEqual(r.warnings, [])
  })

  it('受信任证书：只有地址，端口可省', () => {
    const r = buildAndroidConnect({ cert: 'trusted', host: 'relay.example.com', port: '', pin: '' })
    assert.equal(r.ok, true)
    assert.equal(r.text, '--server https://relay.example.com')
  })

  it('明文：带 --insecure，并提醒风险与 App 里要勾选', () => {
    const r = buildAndroidConnect({ cert: 'insecure', host: '10.0.0.5', port: '18775', pin: '' })
    assert.equal(r.ok, true)
    assert.equal(r.text, '--server http://10.0.0.5:18775 --insecure')
    assert.equal(r.warnings.length, 1)
    assert.match(r.warnings[0]!, /允许明文连接/)
  })

  it('IPv6 字面量带方括号', () => {
    const r = buildAndroidConnect({ cert: 'trusted', host: 'fd00::1', port: '8443', pin: '' })
    assert.equal(r.text, '--server https://[fd00::1]:8443')
  })

  it('回环地址能生成，但提醒手机连不上', () => {
    for (const host of ['localhost', '127.0.0.1', '::1']) {
      const r = buildAndroidConnect({ cert: 'trusted', host, port: '', pin: '' })
      assert.equal(r.ok, true, host)
      assert.ok(r.warnings.some(w => /回环地址/.test(w)), host)
    }
  })

  it('内置 HTTPS 没有合规指纹就不给接入信息', () => {
    for (const pin of ['', 'sha256:xyz', PIN.toUpperCase(), `sha256:${'ab'.repeat(31)}`]) {
      const r = buildAndroidConnect({ cert: 'pinned', host: 'hub.lan', port: '18776', pin })
      assert.equal(r.ok, false, pin)
      assert.equal(r.text, '', pin)
      assert.ok(r.errors.some(e => /证书指纹/.test(e)), pin)
    }
  })

  it('主机名与端口不合法就报错，不会拼出可疑的内容', () => {
    const badHosts = ['', 'a b', 'host;rm -rf /', 'http://evil', 'x'.repeat(300), 'a%b']
    for (const host of badHosts) {
      const r = buildAndroidConnect({ cert: 'trusted', host, port: '', pin: '' })
      assert.equal(r.ok, false, host)
      assert.equal(r.text, '', host)
    }
    for (const port of ['0', '65536', '-1', '12a', '1e3', ' 99999 ']) {
      const r = buildAndroidConnect({ cert: 'trusted', host: 'hub.lan', port, pin: '' })
      assert.equal(r.ok, false, port)
      assert.ok(r.errors.some(e => /端口/.test(e)), port)
    }
    assert.equal(buildAndroidConnect({ cert: 'trusted', host: 'hub.lan', port: ' 8443 ', pin: '' }).text, '--server https://hub.lan:8443')
  })

  it('指纹只在内置 HTTPS 时才进输出', () => {
    assert.ok(!buildAndroidConnect({ cert: 'trusted', host: 'hub.lan', port: '', pin: PIN }).text.includes('--pin'))
    assert.ok(!buildAndroidConnect({ cert: 'insecure', host: 'hub.lan', port: '', pin: PIN }).text.includes('--pin'))
  })
})
