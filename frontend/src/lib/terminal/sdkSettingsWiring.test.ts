// 「Cursor SDK → 环境与设置」页（#384 二期）的接线检查。
// 页面的判断与文案在 sdkBridge.test.ts 里测了；这里守住 .vue 文件里单靠类型检查发现不了的几处约定：
//   · 分段挂到哪个页面、Esc / 点外面交给谁；
//   · 所有写操作（安装 / 回退 / 装垫片 / 保存设置 / 设置或清除 Key）都包在 terminal.sdkWrite 里（先弹密码框，不白挨一次 403 与一条拒绝审计），读操作没有；
//   · Key 只出不进：输入框是密码型、不在 <form> 里、不进日志 / 存储 / 事件，卸载时清空；
//   · 服务端错误文字里点名的界面标签（「环境与设置」「Hub 保管的 Key」「Hub 对外地址」「更新垫片」）在界面上真的有，服务端文字里也真的在用；
//   · e2e 要用的 data-testid 没被改名；预设表单与清单里的 Key 来源接线。
// 单测是编译到缓存目录里跑的，只能按源码文本检查；真实的交互由 e2e（sdk-bridge-ui 套件）覆盖。
import assert from 'node:assert/strict'
import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'terminal', 'sdkSettingsWiring.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

/** 去掉注释（HTML 注释、块注释、整行 / 行尾的 // 注释），只留下会渲染、会执行的部分：注释里会提到要禁用的字眼，不算数。 */
function codeOnly(s: string): string {
  return s
    .replace(/<!--[\s\S]*?-->/g, '')
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/(^|[\s;,{}()])\/\/.*$/gm, '$1')
}

const RUN = 'components/terminal/run/'
const PAGE_FILES = ['RunSdkSettingsPage.vue', 'SdkHostCard.vue', 'SdkKeyCard.vue', 'SdkHubSettingsCard.vue'] as const
const sources = Object.fromEntries(PAGE_FILES.map(f => [f, read(RUN + f)])) as Record<(typeof PAGE_FILES)[number], string>
const allUi = Object.values(sources).join('\n')

function goSdkSources(): string {
  for (const base of [join(process.cwd(), 'internal', 'terminal'), join(process.cwd(), '..', 'internal', 'terminal')]) {
    if (!existsSync(base)) continue
    return readdirSync(base)
      .filter(f => f.startsWith('sdk_') && f.endsWith('.go') && !f.endsWith('_test.go'))
      .map(f => readFileSync(join(base, f), 'utf8'))
      .join('\n')
  }
  throw new Error('找不到 internal/terminal，请在仓库根目录或 frontend 目录下运行测试')
}

describe('RunPanel：Cursor SDK 的「环境与设置」分段', () => {
  const panel = read(RUN + 'RunPanel.vue')

  it('分段挂到 RunSdkSettingsPage；「运行」分段（和续聊预设）仍是预设页', () => {
    assert.match(panel, /import RunSdkSettingsPage from '\.\/RunSdkSettingsPage\.vue'/)
    assert.match(panel, /<RunSdkSettingsPage[^>]*v-if="store\.method === 'sdk' && store\.segment === 'settings'"/)
    assert.match(panel, /<RunPresetsPage[^>]*v-else-if="store\.method === 'preset' \|\| store\.method === 'sdk'"/)
    assert.match(panel, /<RunGuiWakePage[^>]*v-else-if="store\.method === 'gui' && store\.workflowId"/)
  })

  it('Esc 与点外面：在「环境与设置」页时交给它，其余页面的老行为不变', () => {
    assert.match(panel, /sdkPage\.value\?\.onEscape\(e\)/)
    assert.match(panel, /sdkPage\.value\?\.onOutside\(e\)/)
    assert.match(panel, /presetPage\.value\?\.onEscape\(e\)/)
    assert.match(panel, /guiPage\.value\?\.onEscape\(e\)/)
    // 同一个 method === 'sdk'：「环境与设置」页的判断要排在预设页之前，否则 Esc 会被预设页抢走
    for (const fn of ['onEscape', 'onOutside']) {
      const start = panel.indexOf(`function ${fn}(`)
      assert.ok(start >= 0, `找不到 function ${fn}`)
      const body = panel.slice(start, panel.indexOf('\n}', start))
      assert.ok(body.indexOf('sdkPage') >= 0 && body.indexOf('sdkPage') < body.indexOf('presetPage'), `${fn} 里要先判断「环境与设置」页`)
    }
  })

  it('页面暴露 onEscape / onOutside', () => {
    assert.match(sources['RunSdkSettingsPage.vue'], /defineExpose\(\{ onEscape, onOutside \}\)/)
  })
})

describe('写操作都包在 terminal.sdkWrite 里；读操作没有', () => {
  const WRITES = ['sdkInstall', 'sdkRollback', 'sdkShimInstall', 'saveSdkSettings', 'setSdkKey', 'clearSdkKey']
  const READS = ['sdkHosts', 'sdkHost', 'sdkCheck', 'sdkSettings']
  const WRAPPED = /sdkWrite\(\s*\(\)\s*=>\s*$/

  function calls(name: string): { file: string; before: string }[] {
    const out: { file: string; before: string }[] = []
    for (const f of PAGE_FILES) {
      const src = sources[f]
      for (const m of src.matchAll(new RegExp(`terminalApi\\.${name}\\(`, 'g'))) {
        const at = m.index ?? 0
        out.push({ file: f, before: src.slice(Math.max(0, at - 48), at) })
      }
    }
    return out
  }

  for (const name of WRITES) {
    it(`terminalApi.${name} 只出现在 sdkWrite(() => …) 里`, () => {
      const all = calls(name)
      assert.ok(all.length >= 1, `页面里应当调用 ${name}`)
      for (const c of all) assert.match(c.before, WRAPPED, `${c.file} 里的 ${name} 要包在 terminal.sdkWrite(() => …) 里：${c.before}`)
    })
  }

  for (const name of READS) {
    it(`terminalApi.${name} 是读 / 不要求解锁的操作：不包 sdkWrite（不白弹密码框）`, () => {
      const all = calls(name)
      assert.ok(all.length >= 1, `页面里应当调用 ${name}`)
      for (const c of all) assert.doesNotMatch(c.before, WRAPPED, `${c.file} 里的 ${name} 不该包 sdkWrite`)
    })
  }

  it('取消解锁（UnlockCancelled）都是静默处理：三个会发写请求的组件各有一处识别', () => {
    for (const f of ['RunSdkSettingsPage.vue', 'SdkKeyCard.vue', 'SdkHubSettingsCard.vue'] as const) {
      assert.match(sources[f], /e instanceof UnlockCancelled\) return/, f)
    }
  })
})

describe('Hub 保管的 Key 只出不进', () => {
  const key = sources['SdkKeyCard.vue']
  const code = codeOnly(key)

  it('输入框是密码型、关掉自动填充，不放在 <form> 里（免得浏览器弹「保存密码」/「建议强密码」）', () => {
    assert.match(code, /type="password"/)
    assert.match(code, /autocomplete="off"/)
    assert.doesNotMatch(code, /<form[\s>]/)
    assert.doesNotMatch(code, /autocomplete="(new-password|current-password)"/)
  })

  it('Key 不进日志、存储、路由与事件', () => {
    assert.doesNotMatch(code, /console\.|localStorage|sessionStorage|document\.cookie|useRoute|\$router|sentry|track\(/i)
    // 向上层只交出 saved(body)（只有状态）、busy、dirty 三种事件；任何一个都不带 draft / key
    const emits = [...code.matchAll(/\bemit\(\s*'([a-z]+)'\s*(?:,\s*([^)]*))?\)/g)]
    assert.ok(emits.length >= 4, '应当找到 saved / saved / busy / dirty 的 emit 调用')
    for (const m of emits) {
      assert.ok(['saved', 'busy', 'dirty'].includes(m[1]), `意外的事件 ${m[1]}`)
      assert.doesNotMatch(m[2] ?? '', /\b(draft|key)\b/, `事件 ${m[1]} 不能带 Key`)
    }
  })

  it('离开页面与保存成功都清空输入框；保存的是 trim 过的那份', () => {
    assert.match(key, /onBeforeUnmount\(\(\) => \{\s*draft\.value = ''/)
    assert.match(key, /draft\.value = ''\s*\n\s*emit\('saved', body\)/)
    assert.match(key, /const key = draft\.value\.trim\(\)/)
  })

  it('取舍写在明处：风险一句（HUB_KEY_RISK）常显，送达方式可展开；界面上没有「限定本机」的说法', () => {
    assert.match(code, /\{\{ HUB_KEY_RISK \}\}/)
    assert.match(code, /\{\{ HUB_KEY_HOW \}\}/)
    const shown = codeOnly(allUi + read('lib/terminal/sdkBridge.ts') + read('lib/terminal/launcher.ts') + read('components/terminal/launcher/LauncherForm.vue') + read('components/terminal/launcher/LauncherList.vue'))
    assert.doesNotMatch(shown, /限定本机|只限本机|仅限本机|仅本机/)
  })

  it('清除 Key 要二次确认（会让「Hub 保管」的预设无法运行）', () => {
    assert.match(code, /data-testid="sdk-key-clear"[^>]*@click="confirmClear = true"/)
    assert.match(code, /data-testid="sdk-key-clear-confirm"[^>]*@click="clearKey"/)
    assert.match(code, /data-testid="sdk-key-clear-cancel"[^>]*@click="confirmClear = false"/)
  })
})

describe('服务端错误文字点名的界面标签', () => {
  const go = goSdkSources()
  const ui = codeOnly(allUi + read('lib/terminal/runMethods.ts') + read('lib/terminal/sdkBridge.ts'))

  for (const label of ['环境与设置', 'Hub 保管的 Key', 'Hub 对外地址', '更新垫片']) {
    it(`「${label}」在界面上有，服务端文字里也在用`, () => {
      assert.ok(ui.includes(label), `界面里找不到「${label}」：改名要同时改服务端的提示文字`)
      assert.ok(go.includes(label), `服务端 sdk_*.go 里已经没有「${label}」：这条标签的断言可以去掉了`)
    })
  }

  it('Key 相关的服务端提示都带上到哪里去设置（SDK 页的「环境与设置」）', () => {
    const n = (go.match(/SDK 页的「环境与设置」里/g) ?? []).length
    assert.ok(n >= 5, `设置 Key / 重新设置 / 填 Hub 地址 / 改 https / 更新垫片，五处都要带路径，现在 ${n} 处`)
  })
})

describe('e2e 与测试用的 data-testid 没被改名', () => {
  const STATIC = [
    'sdk-settings-page', 'sdk-settings-body', 'sdk-settings-loading', 'sdk-settings-unsupported', 'sdk-settings-error', 'sdk-settings-retry',
    'sdk-host-section', 'sdk-host-select', 'sdk-hosts-reload', 'sdk-host-loading', 'sdk-hosts-empty',
    'sdk-host-card', 'sdk-host-name', 'sdk-host-online', 'sdk-host-badge', 'sdk-host-checked-at', 'sdk-host-message', 'sdk-host-next',
    'sdk-host-facts', 'sdk-host-hazards', 'sdk-host-check-result', 'sdk-host-job', 'sdk-job-title', 'sdk-job-message', 'sdk-job-progress',
    'sdk-job-results', 'sdk-job-code', 'sdk-host-actions', 'sdk-action-why', 'sdk-install-source', 'sdk-host-error',
    'sdk-shim-manual', 'sdk-shim-manual-toggle', 'sdk-shim-manual-command', 'sdk-shim-manual-copy',
    'sdk-hub-section', 'sdk-key-card', 'sdk-key-status', 'sdk-key-risk', 'sdk-key-input', 'sdk-key-save', 'sdk-key-clear', 'sdk-key-clear-confirm', 'sdk-key-error', 'sdk-key-notice',
    'sdk-hub-card', 'sdk-hub-url-input', 'sdk-hub-url-problem', 'sdk-hub-effective', 'sdk-detect-auto', 'sdk-detect-off', 'sdk-mirrors', 'sdk-mirror-add', 'sdk-hub-save', 'sdk-hub-reset', 'sdk-hub-error', 'sdk-hub-notice',
  ]
  const DYNAMIC = ['sdk-action-', 'sdk-fact-', 'sdk-mirror-row-', 'sdk-mirror-name-', 'sdk-mirror-prefix-', 'sdk-mirror-remove-', 'sdk-mirror-restore-']
  const code = codeOnly(allUi)

  it('静态的 testid 都在', () => {
    const missing = STATIC.filter(id => !code.includes(`data-testid="${id}"`))
    assert.deepEqual(missing, [])
  })

  it('带编号的 testid 前缀都在', () => {
    const missing = DYNAMIC.filter(p => !code.includes('`' + p + '${'))
    assert.deepEqual(missing, [])
  })
})

describe('预设表单与清单里的 Key 来源', () => {
  const form = read('components/terminal/launcher/LauncherForm.vue')
  const list = read('components/terminal/launcher/LauncherList.vue')

  it('表单：下拉绑在草稿的 keySource 上，两个选项的值是 host / hub，默认选项标「（默认）」', () => {
    assert.match(form, /v-model="form\.run\.sdk\.keySource"[^>]*data-testid="run-sdk-keysource"/)
    const m = form.match(/const SDK_KEY_SOURCE_OPTIONS[^=]*=\s*\[([\s\S]*?)\n\]/)
    if (!m) throw new Error('找不到 SDK_KEY_SOURCE_OPTIONS')
    const opts = [...m[1].matchAll(/\{\s*value:\s*'([a-z]+)',\s*label:\s*'([^']*)'\s*\}/g)].map(x => ({ value: x[1], label: x[2] }))
    assert.deepEqual(opts.map(o => o.value), ['host', 'hub'])
    assert.equal(opts.find(o => o.value === 'host')?.label, '主机上的 Key（默认）')
    assert.equal(opts.filter(o => /默认/.test(o.label)).length, 1)
    assert.match(form, /data-testid="run-sdk-keysource-hint"/)
  })

  it('表单里不自己写 keySource 的默认值（只认 blankSdkDraft）', () => {
    assert.doesNotMatch(codeOnly(form), /keySource:\s*'(host|hub)'/)
  })

  it('清单：只有明写 hub 的 SDK 预设才有「Key 由 Hub 保管」标签', () => {
    assert.match(list, /keyHub: isRun && isSdkPreset\(l\) && l\.run\?\.sdk\?\.key_source === 'hub'/)
    assert.match(list, /v-if="r\.keyHub"[\s\S]{0,700}data-testid="launcher-key-hub-badge"/)
  })
})

describe('会话栏（#406）的接线', () => {
  const page = sources['RunSdkSettingsPage.vue']
  const card = read(RUN + 'SdkSessionsCard.vue')
  const cardCode = codeOnly(card)
  const api = read('api/terminal.ts')
  const go = goSdkSources()

  it('设置页挂着会话栏；换主机就整个重建（key 是主机码），不把上一台的列表带过来', () => {
    assert.match(page, /import SdkSessionsCard from '\.\/SdkSessionsCard\.vue'/)
    assert.match(codeOnly(page), /<SdkSessionsCard\s+v-if="current"\s+:key="current\.machine_code"\s+:machine-code="current\.machine_code"\s+:workflow-id="workflowId"/)
  })

  it('terminalApi.sdkSessions 是读操作：不包 sdkWrite（不白弹密码框）', () => {
    const at = card.indexOf('terminalApi.sdkSessions(')
    assert.ok(at >= 0, '会话栏里应当调用 terminalApi.sdkSessions')
    assert.doesNotMatch(card.slice(Math.max(0, at - 48), at), /sdkWrite\(\s*\(\)\s*=>\s*$/)
    assert.doesNotMatch(cardCode, /sdkWrite/)
  })

  it('主机与服务端回来的文字都当文本显示：不用 v-html / innerHTML，不进存储与日志', () => {
    assert.doesNotMatch(cardCode, /v-html|innerHTML|insertAdjacentHTML/)
    assert.doesNotMatch(cardCode, /console\.|localStorage|sessionStorage|document\.cookie/)
  })

  it('请求路径与 Go 的路由一致；只传工作流、目录与 refresh 三个参数', () => {
    assert.match(api, /`\/terminal\/sdk\/hosts\/\$\{enc\(code\)\}\/sessions\$\{qs \? `\?\$\{qs\}` : ''\}`/)
    assert.ok(go.includes('"/sdk/hosts/:code/sessions"'), 'Go 的路由改了：前端的路径要一起改')
    for (const k of ['workflow', 'dir', 'refresh']) assert.match(api, new RegExp(`p\\.set\\('${k}'`))
    assert.ok(go.includes('c.Query("workflow")') && go.includes('c.Query("dir")') && go.includes('c.Query("refresh")'), 'Go 侧读的查询参数与前端传的不一致')
  })

  it('服务端提示里点名的「刷新」按钮在界面上有', () => {
    assert.ok(go.includes('点「刷新」'), '服务端已经不再说「点「刷新」」：这条断言可以去掉了')
    assert.match(read('lib/terminal/sdkSessions.ts'), /const label = '刷新'/)
  })

  it('SessionsView / Preset / Item 三个接口的字段名与 Go 的 JSON 标签一致（改了一边要改另一边）', () => {
    const goKeys = (name: string): string[] => {
      const m = new RegExp(`type ${name} struct \\{([\\s\\S]*?)\\n\\}`).exec(go)
      assert.ok(m, `找不到 Go 的 ${name}`)
      return [...m[1].matchAll(/`json:"([a-z_]+)(?:,omitempty)?"`/g)].map(x => x[1]).sort()
    }
    const tsKeys = (name: string): string[] => {
      const m = new RegExp(`export interface ${name} \\{([\\s\\S]*?)\\n\\}`).exec(api)
      assert.ok(m, `找不到 TS 的 ${name}`)
      return [...m[1].matchAll(/^ {2}([a-z_]+)\??:/gm)].map(x => x[1]).sort()
    }
    for (const [g, t] of [
      ['SDKSessionsView', 'SdkSessionsView'],
      ['SDKSessionPreset', 'SdkSessionPresetView'],
      ['SDKSessionItem', 'SdkSessionItemView'],
    ] as const) {
      assert.deepEqual(tsKeys(t), goKeys(g), `${t} 与 Go 的 ${g} 字段对不上`)
    }
  })

  it('Go 的会话栏状态与前端的 SdkSessionsState 一一对应', () => {
    const goStates = [...go.matchAll(/\bSDKSess[A-Z][A-Za-z]*\s*=\s*"([a-z_]+)"/g)].map(x => x[1]).sort()
    const m = /export type SdkSessionsState =([^\n]+)/.exec(api)
    assert.ok(m, '找不到 SdkSessionsState')
    const tsStates = [...m[1].matchAll(/'([a-z_]+)'/g)].map(x => x[1]).sort()
    assert.ok(goStates.length >= 10, `Go 里应有 11 个会话栏状态，现在 ${goStates.length}`)
    assert.deepEqual(tsStates, goStates)
  })

  it('e2e 要用的 data-testid 没被改名', () => {
    const STATIC = [
      'sdk-sessions-section', 'sdk-sessions-toggle', 'sdk-sessions-hint', 'sdk-sessions-refresh', 'sdk-sessions-error', 'sdk-sessions-dir', 'sdk-sessions-dir-text',
      'sdk-sessions-loading', 'sdk-sessions-notice', 'sdk-sessions-notice-detail', 'sdk-sessions-notice-next', 'sdk-sessions-notice-code',
      'sdk-sessions-presets', 'sdk-session-preset', 'sdk-sessions-hub-only', 'sdk-sessions-truncated', 'sdk-sessions-list', 'sdk-session-row',
      'sdk-session-name', 'sdk-session-id', 'sdk-session-copy', 'sdk-session-used', 'sdk-session-source', 'sdk-sessions-empty', 'sdk-sessions-footer', 'sdk-sessions-run-id',
    ]
    const missing = STATIC.filter(id => !cardCode.includes(`data-testid="${id}"`))
    assert.deepEqual(missing, [])
  })
})
