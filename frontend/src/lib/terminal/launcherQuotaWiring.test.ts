// 运行：pnpm --dir frontend run test:unit
// 预设数量不再有额度显示（#399，用户 #20738）的接线防线：界面平时不写「x / N 个预设」、也不提「到上限」，
// 只有顶到安全阀（limits.max）时「新建」置灰并给一句话（launcherValveText）。纯逻辑在 launcher.test.ts。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'terminal', 'launcherQuotaWiring.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const LIST = readFileSync(join(srcDir(), 'components', 'terminal', 'launcher', 'LauncherList.vue'), 'utf8')

describe('预设清单：没有额度显示（#399）', () => {
  it('没有「x / N 个预设」的写法，也没有「最多 N 个预设」的按钮提示', () => {
    assert.doesNotMatch(LIST, /\/ \{\{ limits\.max \}\}/, '不能再写 {{ n }} / {{ limits.max }}')
    assert.doesNotMatch(LIST, /最多 \$\{limits\.max\} 个预设/, '按钮提示不能再是「最多 N 个预设」')
  })

  it('平时只写「共 N 个预设」，顶到安全阀才写 launcherValveText 那一句', () => {
    assert.match(LIST, /共 \{\{ totalPresets \}\} 个预设/)
    assert.match(LIST, /v-else-if="atLimit"[^>]*data-testid="launcher-valve"[^>]*>\{\{ valveText \}\}/)
    assert.match(LIST, /const valveText = computed\(\(\) => launcherValveText\(totalPresets\.value, props\.limits\.max\)\)/)
  })

  it('三处「新建」按钮置灰时都用同一句 valveText', () => {
    const uses = LIST.match(/atLimit \? valveText/g) ?? []
    assert.equal(uses.length, 3, '建议卡里的「创建」、空状态的「新建」、清单尾部的「新建」各一处')
  })
})
