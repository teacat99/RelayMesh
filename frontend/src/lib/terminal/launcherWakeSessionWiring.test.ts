// 运行：pnpm --dir frontend run test:unit
// 预设表单里「留空时跟随的是哪个会话」一行（#410，确认项 Q360 a）的接线防线：说明文字的纯逻辑在 lib/wakePrompts.test.ts，
// 这里只守表单这一侧的三件事——
//   ① 预览按「当前这一类（续聊 / 新开对话）」取回，并把 Hub 返回的 session 与它对应的 kind 一起存下来；
//   ② 只有预览是针对「当前编号 + 当前这一类」算出来的才显示（刚改编号 / 切了类型、新预览还没回来的那一小段时间，
//      旧结果不能挂在新编号 / 新类型下面，否则会短暂地说出错误的「写了 / 没写」）；
//   ③ 只在没有自己写提示词时显示（写了提示词，唤醒词模板根本不参与，这一行就是噪音）。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'terminal', 'launcherWakeSessionWiring.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const FORM = readFileSync(join(srcDir(), 'components', 'terminal', 'launcher', 'LauncherForm.vue'), 'utf8')
const ENABLE = readFileSync(join(srcDir(), 'components', 'terminal', 'EnableAgentDialog.vue'), 'utf8')

describe('预设表单：留空时跟随的是哪个会话（#410）', () => {
  it('预览取回的 session 与它对应的 kind 一起存下来', () => {
    assert.match(FORM, /const wakeNow = ref<\{[^}]*kind: string;[^}]*session\?: WakeSessionInfo[^}]*\} \| null>\(null\)/)
    assert.match(FORM, /const kind = runWakeKind\.value\s+try \{\s+const res = await wakePromptsApi\.preview\(\{ kind, /)
    assert.match(FORM, /wakeNow\.value = \{ layer: String\(res\.layer\), template: res\.template, kind, session: res\.session \}/)
  })

  it('只有预览对应「当前编号 + 当前这一类」才显示，否则整行不出现', () => {
    assert.match(FORM, /s\.workflow_id !== wf/, '编号对不上（刚改了编号、预览还没回来）不能显示')
    assert.match(FORM, /now\.kind !== runWakeKind\.value/, '类型对不上（刚切了续聊 / 新开对话、预览还没回来）不能显示')
    assert.match(FORM, /return wakeSessionNote\(runWakeKind\.value, now\.layer, s\)/)
  })

  it('说明行只在没写提示词时出现，认不出会话时用琥珀色', () => {
    assert.match(FORM, /v-if="wakeSessionLine && !form\.run\.prompt\.trim\(\)"/)
    assert.match(FORM, /data-testid="run-wake-session"/)
    assert.match(FORM, /wakeSessionLine\.state === 'unknown' \? 'text-amber-700 dark:text-amber-400'/)
  })
})

describe('「启用 Agent」弹窗：留空时发出的是哪一份（#410）', () => {
  it('提示词留空且 Hub 给了层，才在提示词框下写明（旧版 Hub 没有 default_prompt_layer 就不显示）', () => {
    assert.match(ENABLE, /v-if="!draft\.prompt\.trim\(\) && preview\?\.default_prompt_layer"/)
    assert.match(ENABLE, /data-testid="enable-agent-wake-layer"/)
    assert.match(ENABLE, /:data-layer="preview\.default_prompt_layer"/)
  })

  it('层的名字与说明用同一份文案（wakeLayerLabel / wakeLayerHint），不在弹窗里另写一套', () => {
    assert.match(ENABLE, /import \{ wakeLayerHint, wakeLayerLabel \} from '@\/lib\/wakePrompts'/)
    assert.match(ENABLE, /「\{\{ wakeLayerLabel\(preview\.default_prompt_layer\) \}\}」：\{\{ wakeLayerHint\(preview\.default_prompt_layer\) \}\}/)
  })
})
