// 「会话规范」设置页合并与异步气泡清理（#422 改进，用户 #21945 / #21951）的结构性检查：
// 设置里只有一个「会话规范」页（三个页签）、异步气泡里没有任何授权内容、授权的选择只在会话弹窗的「授权」页签里。
// 与其它结构测试一样读源码做断言，防止以后把重复的授权入口又加回去。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'sessionRulesSettings.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string): string => readFileSync(join(srcDir(), rel), 'utf8')

describe('设置 → 会话规范：一个页、三个页签', () => {
  const FORM = read('components/SettingsForm.vue')
  const PAGE = read('components/settings/SessionRulesSettings.vue')
  const UI = read('stores/settingsUi.ts')

  it('设置外壳只有一个入口 sessionRules，旧的两页组件不再被直接挂载', () => {
    assert.match(FORM, /<SessionRulesSettings v-else-if="ui\.category === 'sessionRules'" \/>/)
    assert.ok(!/AuthProfileSettings|SessionPromptSettings/.test(FORM), '外壳里不应再直接引用旧的两页')
    assert.ok(!existsSync(join(srcDir(), 'components/settings/SessionPromptSettings.vue')), '「会话提示词」页已并入，文件改名为 ResidentTemplateSettings')
  })

  it('三个页签各自挂载一块内容，第一次点开才挂载、之后用 v-show 保留没保存的文字', () => {
    assert.match(PAGE, /<AuthProfileSettings \/>/)
    assert.match(PAGE, /<ResidentTemplateSettings \/>/)
    assert.match(PAGE, /<WakeTemplateSettings \/>/)
    for (const t of ['auth', 'resident', 'wake']) {
      assert.match(PAGE, new RegExp(`v-if="seen\\.${t}" v-show="ui\\.rulesTab === '${t}'"`), `${t} 页签要懒挂载 + v-show`)
    }
    assert.match(PAGE, /ui\.rulesTab = tab/)
  })

  it('当前页签存在设置界面状态里：深链用 openRules 指定，旧分类 id 带上对应页签', () => {
    assert.match(UI, /const rulesTab = ref<SessionRulesTab>\('auth'\)/)
    assert.match(UI, /function openRules\(tab: SessionRulesTab\) \{\s*rulesTab\.value = tab\s*enter\('relay', 'sessionRules'\)\s*\}/)
    assert.match(UI, /legacyCategory\(id\)/)
    assert.match(UI, /return \{[^}]*\brulesTab\b[^}]*\bopenRules\b/)
  })

  it('各处深链都走 openRules，不再写旧的分类 id', () => {
    assert.match(read('components/feedback/AuthRulesPanel.vue'), /settingsUi\.openRules\('auth'\)/)
    assert.match(read('components/settings/AsyncContractPreview.vue'), /settingsUi\.openRules\('auth'\)/)
    for (const rel of ['components/feedback/AuthRulesPanel.vue', 'components/settings/AsyncContractPreview.vue', 'components/SettingsForm.vue']) {
      assert.ok(!read(rel).includes("'authProfiles'") && !read(rel).includes("'sessionPrompts'"), `${rel} 还在用旧分类 id`)
    }
  })
})

describe('授权的选择只剩会话弹窗的「授权」页签一个地方', () => {
  const INBOX = read('components/feedback/InboxPanel.vue')
  const AUTH = read('components/feedback/AuthRulesPanel.vue')

  it('异步气泡里只留开关与状态，没有授权档位下拉与档位原文', () => {
    assert.match(INBOX, /data-testid="async-mode-switch"/)
    assert.match(INBOX, /data-testid="async-mode-status"/)
    assert.ok(!/async-mode-profile/.test(INBOX), '气泡里不应再有授权档位下拉或档位原文')
    assert.ok(!/selectProfile|loadProfiles|profileOptionLabel/.test(INBOX), '气泡里不再读写档位')
    assert.ok(!/授权档位<\/span>/.test(INBOX))
  })

  it('「授权」页签顶部有「默认版本取自」下拉，换档走与以前同一个接口', () => {
    assert.match(AUTH, /data-testid="auth-base-select"/)
    assert.match(AUTH, /asyncStore\.selectProfile\(props\.workflowId, id\)/)
    assert.match(AUTH, /v-if="profiles\.length > 1"/)
  })
})
