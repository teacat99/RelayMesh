// 运行：pnpm --dir frontend run test:unit
// Agent 自动升级界面的源码级防线——这些是产品承诺，不能被「顺手加个按钮」悄悄破坏：
//   · 同意由主机保管：Web 上能做的只有两件事——改服务端总闸，和请「支持远程设置」的 Agent 改「模式」（#362，用户 Q294 / Q299 拍板）。
//     API 层与自动升级相关的端点就这两个，按主机的那个请求体里只有 mode，时间段 / 公钥 / 空闲条件之类的细节只能在主机上改；
//   · 两个改动都要重新验证密码（解锁）：store 里的动作必须经过 withUnlock；
//   · 组件只通过 store 的动作改，不直接碰 API；
//   · 切到静默要多确认一步（它是「无人值守时自己升级」的方向）；
//   · 主机卡片上的标签与展开里的说明只是展示：不是按钮、没有点击处理；
//   · 新装主机默认静默、升级已装主机默认保持现状：写在安装命令表单的默认值里；不可用时选项绝不进命令。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'terminal', 'autoUpgradeSource.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

/** 取出以某个 data-testid 标记的那个元素的整段开始标签（到第一个 `>` 为止，属性可能跨行）。 */
function openingTag(source: string, testid: string): string {
  const at = source.indexOf(`data-testid="${testid}"`)
  assert.ok(at >= 0, `找不到 data-testid="${testid}"`)
  const start = source.lastIndexOf('<', at)
  const end = source.indexOf('>', at)
  return source.slice(start, end + 1)
}

/** 取出 `function name(...) {` 的函数体（到下一个缩进相同的 `}` 为止）。 */
function functionBody(source: string, name: string, indent: string): string {
  const m = source.match(new RegExp(`(?:async )?function ${name}\\([^)]*\\)[^{]*\\{([\\s\\S]*?)\\n${indent}\\}`))
  assert.ok(m, `找不到函数 ${name}`)
  return m[1]
}

describe('自动升级：Web 界面只做被许可的两件事', () => {
  it('API 层与「自动升级」相关的端点只有两个：服务端总闸，和按主机设置「模式」', () => {
    const api = read('api/terminal.ts')
    const urls = [...api.matchAll(/['"`]([^'"`\n]*auto-upgrade[^'"`\n]*)['"`]/g)].map(m => m[1])
    assert.deepEqual(urls, ['/terminal/prefs/auto-upgrade', '/terminal/hosts/${enc(code)}/auto-upgrade'], '再多一个端点就意味着多一种 Web 替主机做的决定，要先过拍板')
  })

  it('按主机设置的请求体里只有 mode：时间段、公钥这些细节只能在主机上改', () => {
    const api = read('api/terminal.ts')
    const m = api.match(/setAutoUpgrade:[^=]*=>\s*call\(api\.post<[^>]*>\(`[^`]*`,\s*(\{[^}]*\})\)\)/)
    assert.ok(m, '找不到 setAutoUpgrade 的请求')
    assert.equal(m[1].replace(/\s/g, ''), '{mode}')
  })

  it('总闸与按主机设置的改动都经过解锁（重新验证密码）', () => {
    const store = read('stores/terminal.ts')
    const gate = functionBody(store, 'saveAgentAutoUpgrade', '  ')
    assert.match(gate, /withUnlock\(/)
    assert.match(gate, /setAutoUpgradePrefs\(/)
    const hostSet = functionBody(store, 'setHostAutoUpgrade', '  ')
    assert.match(hostSet, /withUnlock\(/)
    assert.match(hostSet, /terminalApi\.setAutoUpgrade\(/)
    // 成败都要刷新主机清单：超时 / 被拒绝之后，界面要以主机实际声明的模式为准，而不是停在点击之前的样子
    assert.match(hostSet, /finally\s*\{[\s\S]*refreshHosts\(/)
  })

  it('设置组件只通过 store 的动作改总闸，不直接调用 API', () => {
    const pref = read('components/settings/AgentAutoUpgradePref.vue')
    assert.match(pref, /terminal\.saveAgentAutoUpgrade\(/)
    assert.doesNotMatch(pref, /terminalApi/, '组件不应直接调用 terminalApi（解锁在 store 的动作里）')
  })

  it('自动升级对话框只通过 store 的动作改模式，不直接调用 API', () => {
    const dlg = read('components/terminal/AutoUpgradeDialog.vue')
    assert.match(dlg, /store\.setHostAutoUpgrade\(/)
    assert.doesNotMatch(dlg, /terminalApi/, '组件不应直接调用 terminalApi（解锁在 store 的动作里）')
    assert.doesNotMatch(dlg, /v-html/, '说明文字里不要用 v-html')
  })

  it('切到静默要多确认一步：选中静默只展开确认，真正发请求要点确认按钮', () => {
    const dlg = read('components/terminal/AutoUpgradeDialog.vue')
    const choose = functionBody(dlg, 'choose', '')
    assert.match(choose, /m === 'silent'[\s\S]*confirming\.value = true[\s\S]*return/, '选中静默时应先展开确认并返回')
    assert.doesNotMatch(choose, /apply\('silent'\)/, 'choose 里不能直接对静默发请求')
    assert.match(openingTag(dlg, 'auto-silent-confirm'), /@click="apply\('silent'\)"/)
    assert.match(dlg, /SILENT_CONFIRM_TEXT/)
  })

  it('主机卡片上的标签与展开里的说明只是展示：不是按钮、没有点击处理', () => {
    const view = read('views/exec/ExecHostsView.vue')
    for (const id of ['auto-upgrade-chip', 'auto-upgrade-note']) {
      const tag = openingTag(view, id)
      assert.match(tag, /^<span\b/, `${id} 应是 span，不是按钮`)
      assert.doesNotMatch(tag, /@click|v-on:click|role="button"|tabindex/, `${id} 不应可点击`)
    }
  })

  it('入口只有一个：主机卡片动作行里的「自动升级…」按钮，打开对话框（不直接改任何东西）', () => {
    const view = read('views/exec/ExecHostsView.vue')
    const tag = openingTag(view, 'auto-upgrade-open-btn')
    assert.match(tag, /@click="openAutoUpgrade\(h\)"/)
    assert.match(view, /<AutoUpgradeDialog v-model:open="autoDlg\.open" :code="autoDlg\.code" \/>/)
    const open = functionBody(view, 'openAutoUpgrade', '')
    assert.doesNotMatch(open, /store\./, '打开对话框本身不应改任何东西')
  })

  it('设置页同时讲清提示与静默两种模式，并写明静默的硬性前提（发布签名）与「不降级」', () => {
    const pref = read('components/settings/AgentAutoUpgradePref.vue')
    assert.match(openingTag(pref, 'pref-auto-upgrade-notify'), /^<p\b/)
    assert.match(openingTag(pref, 'pref-auto-upgrade-silent'), /^<p\b/)
    const silent = pref.slice(pref.indexOf('data-testid="pref-auto-upgrade-silent"'))
    assert.match(silent, /没有发布签名的版本一律不安装/)
    assert.match(silent, /只升级、不降级/)
    assert.match(silent, /AUTO_UPGRADE_SILENT_COMMAND/)
    assert.doesNotMatch(pref, /v-html/, '说明文字里不要用 v-html')
  })

  it('纯逻辑文件只被主机页、设置组件与对话框引用（别的页面不该各自再解释一遍）', () => {
    for (const rel of ['views/exec/ExecHostsView.vue', 'components/settings/AgentAutoUpgradePref.vue', 'components/terminal/AutoUpgradeDialog.vue']) {
      assert.match(read(rel), /lib\/terminal\/autoUpgrade'/, `${rel} 应使用 lib/terminal/autoUpgrade`)
    }
    assert.match(read('components/terminal/AutoUpgradeDialog.vue'), /lib\/terminal\/autoUpgradeRemote'/)
  })
})

describe('自动升级：安装命令里的默认值', () => {
  it('新装默认静默、升级默认保持现状', () => {
    const install = read('components/terminal/InstallCommand.vue')
    assert.match(install, /autoMode: \(isUpgrade\.value \? 'off' : 'silent'\)/)
  })

  it('选项不可用（别的系统 / GitHub 来源）时绝不进命令：命令只认「显示出来的」模式', () => {
    const install = read('components/terminal/InstallCommand.vue')
    assert.match(install, /const autoModeShown = computed<[^>]*>\(\(\) => \(autoUpgradeUsable\.value \? form\.autoMode : 'off'\)\)/)
    assert.match(install, /autoUpgrade:\s*\n?\s*autoModeShown\.value !== 'off'/)
    // 命令的构造不再直接读表单里的原始值。
    const build = install.slice(install.indexOf('buildInstallCommand({'), install.indexOf('const showCommand'))
    assert.doesNotMatch(build, /form\.autoMode/)
  })
})
