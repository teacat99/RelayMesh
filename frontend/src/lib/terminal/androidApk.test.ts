// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import {
  APK_ARCH_HINT,
  APK_ARM64,
  APK_INSTALL_HINT,
  APK_TROUBLE_HINT,
  APK_UNIVERSAL,
  GITHUB_RELEASES_URL,
  chooseApkSource,
  formatApkSize,
  hubApks,
  type AndroidApk,
  type ApkSourceInput,
} from './androidApk'

const SHA_U = 'a1'.repeat(32)
const SHA_A = 'b2'.repeat(32)
const TICKET = 'c3'.repeat(16)

const universal: AndroidApk = { name: APK_UNIVERSAL, size: 19_600_000, sha256: SHA_U, abis: ['arm64-v8a', 'x86_64'] }
const arm64: AndroidApk = { name: APK_ARM64, size: 9_891_577, sha256: SHA_A, abis: ['arm64-v8a'] }

function input(over: Partial<ApkSourceInput> = {}): ApkSourceInput {
  return {
    cert: 'trusted',
    serverUrl: 'https://relay.example.com',
    install: { android: [arm64, universal], ticket: TICKET, version: 'v2.3.0' },
    windowActive: true,
    ...over,
  }
}

describe('chooseApkSource：受信任证书 + 服务端自带 APK → 服务端下载', () => {
  it('地址是 <服务端地址>/i/<票据>/<文件名>，通用包在前并推荐，带大小与校验和', () => {
    const r = chooseApkSource(input())
    assert.equal(r.kind, 'hub')
    assert.equal(r.kind === 'hub' && r.waiting, null)
    assert.deepEqual(
      r.downloads.map(d => [d.name, d.url, d.recommended, d.size, d.sha256]),
      [
        [APK_UNIVERSAL, `https://relay.example.com/i/${TICKET}/${APK_UNIVERSAL}`, true, 19_600_000, SHA_U],
        [APK_ARM64, `https://relay.example.com/i/${TICKET}/${APK_ARM64}`, false, 9_891_577, SHA_A],
      ],
    )
    assert.equal(r.fallbackUrl, `${GITHUB_RELEASES_URL}/tag/v2.3.0`)
    assert.match(r.note, /票据只在发现窗口开启期间有效/)
  })

  it('带端口的服务端地址原样用作前缀', () => {
    const r = chooseApkSource(input({ serverUrl: 'https://relay.example.com:8443' }))
    assert.equal(r.downloads[0]!.url, `https://relay.example.com:8443/i/${TICKET}/${APK_UNIVERSAL}`)
  })

  it('服务端只带了其中一个包：只列出它', () => {
    const r = chooseApkSource(input({ install: { android: [arm64], ticket: TICKET } }))
    assert.equal(r.kind, 'hub')
    assert.deepEqual(r.downloads.map(d => d.name), [APK_ARM64])
    assert.equal(r.downloads[0]!.recommended, false)
  })

  it('发现窗口没开：不给地址，说明要先开窗口（不管 /status 里还缓存着什么票据）', () => {
    const r = chooseApkSource(input({ windowActive: false }))
    assert.equal(r.kind, 'hub')
    assert.deepEqual(r.downloads, [])
    assert.equal(r.kind === 'hub' && r.waiting, 'window-closed')
    assert.match(r.note, /发现窗口/)
    assert.equal(r.fallbackUrl, `${GITHUB_RELEASES_URL}/tag/v2.3.0`)
  })

  it('窗口开着但还没有票据：等待', () => {
    const r = chooseApkSource(input({ install: { android: [universal], version: 'v2.3.0' } }))
    assert.equal(r.kind === 'hub' && r.waiting, 'ticket-pending')
    assert.deepEqual(r.downloads, [])
  })

  it('票据格式不对（不是 32 位小写十六进制）一律当作没有，不拼进链接', () => {
    for (const ticket of ['', 'abc', 'C3'.repeat(16), `${TICKET}/../x`, `${TICKET}?x=1`, 'g'.repeat(32), ` ${TICKET}`]) {
      const r = chooseApkSource(input({ install: { android: [universal], ticket } }))
      assert.equal(r.kind === 'hub' && r.waiting, 'ticket-pending', `ticket=${JSON.stringify(ticket)}`)
      assert.deepEqual(r.downloads, [])
    }
  })

  it('服务端地址还不合法（空串）：等待填写地址', () => {
    const r = chooseApkSource(input({ serverUrl: '' }))
    assert.equal(r.kind === 'hub' && r.waiting, 'bad-address')
    assert.deepEqual(r.downloads, [])
  })
})

describe('chooseApkSource：其余情况去 GitHub', () => {
  it('自签名证书（内置 HTTPS + 指纹）：即使服务端有 APK 也去 GitHub，并说明原因', () => {
    const r = chooseApkSource(input({ cert: 'pinned', serverUrl: 'https://10.0.0.5:18776' }))
    assert.equal(r.kind, 'github')
    assert.equal(r.kind === 'github' && r.reason, 'self-signed')
    assert.match(r.note, /自签名证书/)
    assert.match(r.note, /手机需要能访问 GitHub/)
  })

  it('明文 HTTP：去 GitHub', () => {
    const r = chooseApkSource(input({ cert: 'insecure', serverUrl: 'http://10.0.0.5:18775' }))
    assert.equal(r.kind === 'github' && r.reason, 'plaintext')
    assert.match(r.note, /明文 HTTP/)
  })

  it('受信任证书但服务端没有附带 APK（或还没加载 /status）：去 GitHub', () => {
    for (const install of [null, undefined, {}, { android: [] }, { android: [{ ...universal, name: 'evil.apk' }] }]) {
      const r = chooseApkSource(input({ install }))
      assert.equal(r.kind, 'github')
      assert.equal(r.kind === 'github' && r.reason, 'no-hub-apk')
      assert.match(r.note, /没有附带 Android 安装包/)
    }
  })

  it('知道服务端的 Release 标签：直链固定到同一个版本（两个包都列出）', () => {
    const r = chooseApkSource(input({ cert: 'pinned', install: { android: [universal], version: 'v2.0.0-rc.3' } }))
    assert.deepEqual(
      r.downloads.map(d => [d.name, d.url, d.recommended]),
      [
        [APK_UNIVERSAL, `${GITHUB_RELEASES_URL}/download/v2.0.0-rc.3/${APK_UNIVERSAL}`, true],
        [APK_ARM64, `${GITHUB_RELEASES_URL}/download/v2.0.0-rc.3/${APK_ARM64}`, false],
      ],
    )
    assert.equal(r.fallbackUrl, `${GITHUB_RELEASES_URL}/tag/v2.0.0-rc.3`)
    assert.match(r.note, /GitHub Release v2\.0\.0-rc\.3（与这台服务端同一个版本）/)
    // GitHub 来源不知道大小与校验和，也不能编一个
    assert.ok(r.downloads.every(d => d.size === undefined && d.sha256 === undefined))
  })

  it('开发版 / 版本未知 / 标签不合法：只给 Releases 页面，不拼标签', () => {
    for (const version of [undefined, '', 'v2.2.0-dev-20261210-2b7d6a24', 'main', 'v2.0.0/../../x', 'v2.0.0 ; rm -rf /', 'v1.2.3-rc', 'V2.0.0']) {
      const r = chooseApkSource(input({ cert: 'insecure', install: { android: [], version } }))
      assert.ok(r.downloads.every(d => d.url === GITHUB_RELEASES_URL), `version=${JSON.stringify(version)}`)
      assert.equal(r.fallbackUrl, GITHUB_RELEASES_URL)
      assert.match(r.note, /Releases 页面/)
    }
  })
})

describe('hubApks：服务端给的值一律再校验', () => {
  it('名字不在白名单、大小 / 校验和不合法、重复的都丢掉；通用包排在 arm64 前面', () => {
    const bad: AndroidApk[] = [
      { ...universal, name: 'relaymesh-agent-android-x86_64.apk' },
      { ...universal, name: '../relaymesh-agent-android-universal.apk' },
      { ...universal, name: `${APK_UNIVERSAL}.sig` },
      { ...universal, size: 0 },
      { ...universal, size: Number.NaN },
      { ...universal, sha256: 'A1'.repeat(32) },
      { ...universal, sha256: 'a1'.repeat(31) },
      null as unknown as AndroidApk,
    ]
    const got = hubApks({ android: [arm64, ...bad, universal, { ...universal, sha256: SHA_A }] })
    assert.deepEqual(got.map(a => [a.name, a.sha256]), [[APK_UNIVERSAL, SHA_U], [APK_ARM64, SHA_A]])
  })

  it('没有 install / 没有 android 字段：空', () => {
    assert.deepEqual(hubApks(null), [])
    assert.deepEqual(hubApks({}), [])
  })
})

describe('formatApkSize', () => {
  it('十进制 MB、一位小数', () => {
    assert.equal(formatApkSize(9_891_577), '9.9 MB')
    assert.equal(formatApkSize(19_600_000), '19.6 MB')
    assert.equal(formatApkSize(1_000_000), '1.0 MB')
  })
  it('无效值给空串', () => {
    for (const v of [undefined, 0, -1, Number.NaN, Number.POSITIVE_INFINITY]) assert.equal(formatApkSize(v), '')
  })
})

describe('下载区的提示文字', () => {
  it('说明只支持 64 位与系统下限，32 位老手机明说不支持（Q366）', () => {
    assert.match(APK_ARCH_HINT, /64 位/)
    assert.match(APK_ARCH_HINT, /arm64/)
    assert.match(APK_ARCH_HINT, /x86_64/)
    assert.match(APK_ARCH_HINT, /Android 8\.0/)
    assert.match(APK_ARCH_HINT, /32 位老手机暂不支持/)
  })
  it('侧载安装提示点明「未知来源」', () => {
    assert.match(APK_INSTALL_HINT, /未知来源/)
  })
  it('装不上时的排查：指向架构与系统版本，并区分两个包带的架构', () => {
    assert.match(APK_TROUBLE_HINT, /装不上/)
    assert.match(APK_TROUBLE_HINT, /架构/)
    assert.match(APK_TROUBLE_HINT, /Android 8\.0/)
    assert.match(APK_TROUBLE_HINT, /通用包/)
    assert.match(APK_TROUBLE_HINT, /精简包/)
  })
})
