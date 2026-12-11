// SDK 预设「MCP 转发」新建默认「一个都不转」（#392）的接线检查：
// 草稿 ↔ 提交内容的转换在 launcher.test.ts 里测了；这里守住表单里的那几处文字与默认值的接线——
// 下拉选项上的「（默认）」标在错的选项上、新建草稿没从 blankSdkDraft 取起点，页面上都只会表现为「默认值与说明对不上」，
// 单靠类型检查发现不了。单测是编译到缓存目录里跑的，只能按源码文本检查；真实的交互由 e2e（sdk-launcher-ui 套件）覆盖。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'terminal', 'sdkMcpDefaultWiring.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

describe('SDK 预设「MCP 转发」新建默认「一个都不转」（#392）接线', () => {
  const form = read('components/terminal/launcher/LauncherForm.vue')
  const launcher = read('lib/terminal/launcher.ts')
  const sessionLaunchers = read('lib/terminal/sessionLaunchers.ts')

  /** 取表单里「MCP 转发」下拉的选项清单（SDK_MCP_OPTIONS 的方括号内容）。 */
  function mcpOptions(): { value: string; label: string }[] {
    const m = form.match(/const SDK_MCP_OPTIONS[^=]*=\s*\[([\s\S]*?)\n\]/)
    assert.ok(m, '找不到 SDK_MCP_OPTIONS')
    const out = [...m[1].matchAll(/\{\s*value:\s*'([a-z]+)',\s*label:\s*'([^']*)'\s*\}/g)].map(x => ({ value: x[1], label: x[2] }))
    assert.equal(out.length, 3, '「MCP 转发」应有三个选项: ' + JSON.stringify(out))
    return out
  }

  it('下拉里「（默认）」标在「一个都不转」上，「全部转发」不再标默认', () => {
    const opts = mcpOptions()
    assert.deepEqual(opts.map(o => o.value), ['all', 'workflow', 'off'])
    const label = (v: string) => opts.find(o => o.value === v)?.label ?? ''
    assert.equal(label('off'), '一个都不转（默认）')
    assert.equal(label('all'), '全部转发')
    assert.equal(label('workflow'), '只转 RelayMesh')
    assert.equal(opts.filter(o => /默认/.test(o.label)).length, 1, '「默认」只该出现在一个选项上')
  })

  it('新建草稿的起点来自 blankSdkDraft（mcp 为 off），不在表单里另写一份默认值', () => {
    assert.match(launcher, /export const blankSdkDraft = \(\): SdkDraft => \(\{ mode: 'agent', mcp: 'off', settings: true,/)
    assert.match(launcher, /if \(to === 'sdk' && !r\.sdk\) r\.sdk = blankSdkDraft\(\)/)
    assert.match(sessionLaunchers, /run\.sdk = blankSdkDraft\(\)/)
    assert.doesNotMatch(form, /mcp:\s*'(all|off)'\s*[,}]/, '表单里不该自己写 mcp 的默认值（只认 blankSdkDraft）')
  })

  it('旧预设里没写 mcp 仍读成 all（行为不变），所以 sdkDraftOf 的兜底值不能跟着起点一起改', () => {
    assert.match(launcher, /mcp: s\?\.mcp === 'workflow' \|\| s\?\.mcp === 'off' \? s\.mcp : 'all',/)
  })
})
