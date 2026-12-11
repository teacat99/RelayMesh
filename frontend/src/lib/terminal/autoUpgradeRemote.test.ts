// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { AutoUpgradeMode } from '../../api/terminal'
import { AUTO_UPGRADE_ENABLE_COMMAND, AUTO_UPGRADE_SILENT_COMMAND, AUTO_UPGRADE_SWITCH_PLACE } from './autoUpgrade'
import {
  AUTO_MODE_CHOICES,
  HOST_ONLY_COMMANDS,
  REMOTE_SCOPE_NOTE,
  SILENT_CONFIRM_TEXT,
  autoCurrentSentence,
  autoDialogExplain,
  autoDialogKind,
  autoSetErrorText,
  gateNotice,
  type AutoDialogHost,
} from './autoUpgradeRemote'

function host(over: Partial<AutoDialogHost> = {}): AutoDialogHost {
  return { online: true, auto_upgrade: 'off', auto_upgrade_remote: true, ...over }
}

describe('autoDialogKind', () => {
  it('在线、声明了自动升级与远程设置：可以在这里改', () => {
    assert.equal(autoDialogKind(host()), 'remote')
    assert.equal(autoDialogKind(host({ auto_upgrade: 'silent' })), 'remote')
  })

  it('在线、支持自动升级但没有声明远程设置（较早的 Agent）：只能在主机上设置', () => {
    assert.equal(autoDialogKind(host({ auto_upgrade_remote: undefined })), 'host-only')
    assert.equal(autoDialogKind(host({ auto_upgrade_remote: false })), 'host-only')
  })

  it('在线、没有声明自动升级：不支持（旧版本 / 前台运行 / 系统暂不支持）', () => {
    assert.equal(autoDialogKind(host({ auto_upgrade: undefined, auto_upgrade_remote: undefined })), 'unsupported')
    // 防御：只有远程声明没有自动升级声明（服务端握手时已净化掉，不该出现）也不能让人去点。
    assert.equal(autoDialogKind(host({ auto_upgrade: undefined })), 'unsupported')
  })

  it('离线永远优先：离线主机卡片上残留的声明不能让人去点', () => {
    assert.equal(autoDialogKind(host({ online: false })), 'offline')
    assert.equal(autoDialogKind(host({ online: false, auto_upgrade: undefined })), 'offline')
  })
})

describe('AUTO_MODE_CHOICES', () => {
  it('按「关闭 → 提示 → 静默」排列，说法不重复，静默的说明提到发布签名', () => {
    assert.deepEqual(
      AUTO_MODE_CHOICES.map(c => c.id),
      ['off', 'notify', 'silent'],
    )
    assert.equal(new Set(AUTO_MODE_CHOICES.map(c => c.label)).size, 3)
    const silent = AUTO_MODE_CHOICES.find(c => c.id === 'silent')!
    assert.match(silent.hint, /发布签名/)
    assert.match(silent.hint, /没有签名或签名不对的版本一律不安装/)
    const notify = AUTO_MODE_CHOICES.find(c => c.id === 'notify')!
    assert.match(notify.hint, /不下载、不升级/)
  })
})

describe('autoCurrentSentence', () => {
  it('三种取值各一句，未知为空', () => {
    assert.match(autoCurrentSentence('off'), /关闭/)
    assert.match(autoCurrentSentence('notify'), /提示新版本/)
    assert.match(autoCurrentSentence('silent'), /静默升级/)
    assert.equal(autoCurrentSentence(undefined), '')
  })
})

describe('gateNotice', () => {
  it('总闸打开、或读不到：不提醒', () => {
    for (const mode of ['off', 'notify', 'silent', undefined] as Array<AutoUpgradeMode | undefined>) {
      assert.equal(gateNotice(true, mode), null)
      assert.equal(gateNotice(undefined, mode), null)
    }
  })

  it('总闸关着、主机已设成提示 / 静默：醒目提醒，说清设置不会生效、去哪里打开', () => {
    for (const [mode, word] of [
      ['notify', '提示'],
      ['silent', '静默'],
    ] as const) {
      const n = gateNotice(false, mode)!
      assert.equal(n.tone, 'warn')
      assert.match(n.text, /总闸现在是关着的/)
      assert.ok(n.text.includes(`${word}模式`), n.text)
      assert.ok(n.text.includes(AUTO_UPGRADE_SWITCH_PLACE), n.text)
      assert.match(n.text, /不会回答它的检查、也不会批准升级/)
    }
  })

  it('总闸关着、主机是关闭：只是预先告知（还没有什么会落空）', () => {
    const n = gateNotice(false, 'off')!
    assert.equal(n.tone, 'muted')
    assert.ok(n.text.includes(AUTO_UPGRADE_SWITCH_PLACE), n.text)
    assert.match(n.text, /设成提示或静默之后/)
  })
})

describe('autoSetErrorText', () => {
  it('不是「Agent 拒绝」的错误（不在线、已有设置在进行、超时……）原样用服务端的说明', () => {
    for (const code of ['not_online', 'busy', 'timeout', 'not_supported', 'host_not_enabled', 'send_failed', '']) {
      assert.equal(autoSetErrorText(code, undefined, '服务端的说明'), '服务端的说明', code)
    }
    // 即使带着 reason 字段，只要不是 refused 就不解释它。
    assert.equal(autoSetErrorText('timeout', 'no_keys', '服务端的说明'), '服务端的说明')
  })

  it('Agent 拒绝：按原因给出下一步该做什么，不是只丢一个代码', () => {
    const noKeys = autoSetErrorText('refused', 'no_keys', 'x')
    assert.match(noKeys, /没有任何可信的发布公钥/)
    assert.ok(noKeys.includes('relaymesh-agent auto-upgrade enable --mode silent --trust-key rmpub1:<公钥>'), noKeys)

    const brokenFile = autoSetErrorText('refused', 'broken_file', 'x')
    assert.match(brokenFile, /读不懂/)
    assert.match(brokenFile, /auto-upgrade status/)
    assert.match(brokenFile, /不会在不知道原先设置的情况下覆盖/)

    const brokenConfig = autoSetErrorText('refused', 'broken_config', 'x')
    assert.match(brokenConfig, /时间段、信任公钥、空闲条件/)
    assert.match(brokenConfig, /auto-upgrade status/)

    assert.match(autoSetErrorText('refused', 'not_supported', 'x'), /systemd/)
    assert.match(autoSetErrorText('refused', 'write_failed', 'x'), /模式没有改变/)
  })

  it('原因读不懂（新版本 Agent 的新代码）：退回到 Agent 自己的说明，不让界面空着', () => {
    assert.equal(autoSetErrorText('refused', 'something_new', 'Agent 的说明'), 'Agent 的说明')
    assert.equal(autoSetErrorText('refused', undefined, 'Agent 的说明'), 'Agent 的说明')
  })
})

describe('说明文字', () => {
  it('远程能改什么、不能改什么，写得明白', () => {
    assert.match(REMOTE_SCOPE_NOTE, /只改「模式」/)
    assert.match(REMOTE_SCOPE_NOTE, /时间段/)
    assert.match(REMOTE_SCOPE_NOTE, /只能在主机上改/)
    assert.match(REMOTE_SCOPE_NOTE, /验签通过/)
    assert.match(REMOTE_SCOPE_NOTE, /auto-upgrade disable/)
  })

  it('静默的二次确认讲清它会做什么与怎么兜底', () => {
    assert.match(SILENT_CONFIRM_TEXT, /无人值守/)
    assert.match(SILENT_CONFIRM_TEXT, /发布签名/)
    assert.match(SILENT_CONFIRM_TEXT, /自动还原/)
  })

  it('三种不能设置的形态各有说明；可以设置的形态没有（直接给按钮）', () => {
    assert.match(autoDialogExplain('offline'), /不在线/)
    assert.match(autoDialogExplain('unsupported'), /没有声明自动升级能力/)
    assert.match(autoDialogExplain('unsupported'), /升级 Agent/)
    assert.match(autoDialogExplain('host-only'), /版本较早/)
    assert.equal(autoDialogExplain('remote'), '')
  })

  it('没有 systemd、由看护管理的主机不会被说成「升级 Agent 就能在这里设置」（#359 第二期）', () => {
    // 这类主机的模式一直只能在主机上设置（Agent 不声明远程设置通道），旧文案「版本较早，升级之后就可以在这里设置」对它们是错的。
    const hostOnly = autoDialogExplain('host-only')
    assert.match(hostOnly, /没有 systemd/)
    assert.match(hostOnly, /看护/)
    assert.match(hostOnly, /一直只能在主机上设置/)
    assert.match(hostOnly, /只支持「提示新版本」/)
    const unsupported = autoDialogExplain('unsupported')
    assert.match(unsupported, /没有 systemd/)
    assert.match(unsupported, /尚未开放/)
    // 升级 Agent 的出路只留给「版本较旧」这一种原因
    assert.match(unsupported, /如果是版本较旧/)
  })

  it('主机上的命令与设置页 / 卡片说明用的是同一组（不会各写各的）', () => {
    const byLabel = Object.fromEntries(HOST_ONLY_COMMANDS.map(c => [c.label, c.command]))
    assert.equal(byLabel['提示新版本'], AUTO_UPGRADE_ENABLE_COMMAND)
    assert.equal(byLabel['静默升级'], AUTO_UPGRADE_SILENT_COMMAND)
    assert.equal(byLabel['关闭'], 'relaymesh-agent auto-upgrade disable')
    assert.equal(byLabel['查看现状'], 'relaymesh-agent auto-upgrade status')
  })
})
