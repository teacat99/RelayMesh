// 运行：pnpm --dir frontend run test:unit
// 收尾门两步确认（#387）的接线防线：纯逻辑在 gateConfirm.ts（有单测），但「按钮是不是真的走了两步确认」是模板里的接线——
// 有人把 @click 改回 review(t) / shelve(t) / onRelease，vue-tsc 不会报错、页面上又变回「点一下就生效」。这里读源码，让这种改动在单测里就挂掉。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, test } from 'node:test'

function frontendDir(): string {
  for (const base of [process.cwd(), join(process.cwd(), 'frontend')]) {
    if (existsSync(join(base, 'index.html')) && existsSync(join(base, 'src'))) return base
  }
  throw new Error('找不到 frontend 目录，请在仓库根目录或 frontend 目录下运行测试')
}

const read = (...parts: string[]) => readFileSync(join(frontendDir(), 'src', ...parts), 'utf8')
const stripComments = (s: string) => s.replace(/<!--[\s\S]*?-->/g, '')
const templateOf = (sfc: string) => stripComments(sfc.slice(sfc.indexOf('<template>'), sfc.lastIndexOf('</template>') + '</template>'.length))

describe('收尾门面板：「评审」「暂缓」「本次放行」必须走两步确认', () => {
  const panel = read('components', 'feedback', 'WrapupGatePanel.vue')
  const tpl = templateOf(panel)

  test('模板里不再有直接调用动作函数的 @click（点一下就生效）', () => {
    for (const raw of [/@click="review\(/, /@click="shelve\(/, /@click="onRelease/]) {
      assert.ok(!raw.test(tpl), `模板里不该再有 ${raw}：三个动作都要经过 press() 两步确认`)
    }
  })

  test('三个动作的按钮都经 press() 接线，并保持原来的 data-testid', () => {
    for (const [tid, call] of [
      ['wrapup-gate-review', "press('review', $event, t)"],
      ['wrapup-gate-shelve', "press('shelve', $event, t)"],
      ['wrapup-gate-release', "press('release', $event)"],
    ] as const) {
      assert.ok(tpl.includes(`data-testid="${tid}"`), `缺少 ${tid}`)
      assert.ok(tpl.includes(`@click="${call}"`), `${tid} 应调用 ${call}`)
    }
    assert.ok(tpl.includes('data-testid="wrapup-gate-switch"'), '开关的 testid 不能丢（它不在两步确认范围内）')
  })

  test('三个按钮都包在 DropdownMenuItem（as-child）里，且 @select.prevent：键盘走得到、激活后弹层不关', () => {
    const items = tpl.match(/<DropdownMenuItem as-child[^>]*@select\.prevent>/g) ?? []
    assert.equal(items.length, 3, '每个动作按钮各包一层 DropdownMenuItem')
  })

  test('每个动作按钮都带上膛属性与确认文字，说明那一行固定存在且是 status 区域', () => {
    for (const a of ['review', 'shelve', 'release']) {
      assert.ok(tpl.includes(`confirmProps('${a}'`), `${a} 应通过 confirmProps 标出上膛状态`)
      assert.ok(tpl.includes(`gateConfirmLabel('${a}'`), `${a} 的按钮文字应随上膛变成「确认…」`)
    }
    assert.ok(/data-testid="wrapup-gate-confirm-hint"[\s\S]{0,200}role="status"/.test(tpl), '说明行应是 role=status 的固定区域')
    // 说明行高度固定：所有可能的文字作为看不见的量尺叠在同一格（grid 同一单元格），格子取最高的那条；
    // 手机上全局规则把 10 px 的字放到 12 px，同一句话折几行随屏宽变，光靠「文字够短」不行——折成三行会把按钮挤得挪位
    assert.ok(/<div v-if="hintShown" class="mx-1 mt-1 grid">/.test(tpl), '说明行放在 grid 容器里')
    assert.ok(/v-for="\(text, i\) in hintSizers"[\s\S]{0,120}aria-hidden="true"[\s\S]{0,80}class="invisible col-start-1 row-start-1/.test(tpl), '量尺：aria-hidden、invisible、与说明行同在 col-start-1 row-start-1')
    assert.ok(/data-testid="wrapup-gate-confirm-hint"[\s\S]{0,260}class="col-start-1 row-start-1/.test(tpl), '真正的说明行也在同一格里（stretch 撑满）')
    assert.ok(panel.includes('const hintSizers = gateConfirmHintVariants()'), '量尺文字来自 gateConfirmHintVariants（单测守着它覆盖所有说明）')
    assert.ok(!tpl.includes('min-h-9'), '不再靠固定的 min-h 凑高度')
  })

  test('脚本：Esc 先取消的出口、点别处取消、键盘走开取消、卸载清理都在', () => {
    assert.ok(panel.includes('defineExpose({ cancelConfirm })'), '要把 cancelConfirm 暴露给弹层（Esc 先取消确认再关弹层）')
    assert.ok(panel.includes("document.addEventListener('pointerdown', onDocPointerDown, true)"), '上膛后要监听别处的按下')
    assert.ok(panel.includes("document.removeEventListener('pointerdown', onDocPointerDown, true)"), '取消 / 卸载后要摘掉监听')
    assert.ok(panel.includes('@keydown.capture="onKeydownCapture"'), '根节点要拦长按连发与键盘走开')
    assert.ok(/onBeforeUnmount\(\(\) => \{\s*disarm\(\)/.test(panel), '弹层关闭（卸载）时要取消上膛并清掉定时器')
    assert.ok(panel.includes('GATE_CONFIRM_MS'), '超时用 gateConfirm 的常量')
  })

  test('上膛之后的有效性监听：收尾门开关、放行是否可用、清单各行的状态，任一变化都重新判定，失效就取消', () => {
    const m = panel.match(/watch\(\s*\(\) => \[([^\]]*)\] as const,\s*\(\) => \{([\s\S]*?)\n {2}\},\s*\)/)
    assert.ok(m, '找不到上膛有效性的 watch（来源数组 + 回调）')
    const [, sources, body] = m
    assert.ok(/\bon\.value\b/.test(sources), '来源里要有收尾门开关（关了就作废）')
    assert.ok(sources.includes('release.value.can'), '来源里要有「放行此刻可用」（别处已放行就作废；清单没变时只有它能触发）')
    assert.ok(/list\.value\.shown\.map\(t => `\$\{t\.id\}:\$\{t\.state\}`\)/.test(sources), '来源里要有清单各行的 id:state（行没了 / 被别人改了状态就作废）')
    assert.ok(
      /armed\.value && !gateConfirmStillValid\(armed\.value, \{[^}]*on: on\.value[^}]*releaseCan: release\.value\.can[^}]*tasks: list\.value\.shown[^}]*\}\)\) disarm\(\)/.test(body),
      '回调里要用 gateConfirmStillValid 判定（带上门开关 / 放行可用 / 清单），失效就 disarm()',
    )
  })

  test('倒计时条：动画名与关键帧一致，减少动态效果时不播', () => {
    const style = panel.slice(panel.indexOf('<style scoped>'))
    assert.ok(style.includes('animation-name: gate-confirm-countdown'), '条要用 gate-confirm-countdown 动画')
    assert.ok(/@keyframes gate-confirm-countdown\s*\{/.test(style), '缺少 @keyframes gate-confirm-countdown')
    assert.ok(/@media \(prefers-reduced-motion: reduce\)\s*\{\s*\.gate-confirm-bar\s*\{\s*animation:\s*none/.test(style), '减少动态效果时不播动画')
  })
})

describe('「收尾」芯片的弹层：Esc 先取消确认', () => {
  const chip = read('components', 'feedback', 'WrapupChip.vue')
  const tpl = templateOf(chip)

  test('弹层内容转发 escape-key-down，面板挂了 ref，处理函数只在确实取消了确认时 preventDefault', () => {
    assert.ok(tpl.includes('@escape-key-down="onMenuEscape"'), '弹层内容要接 @escape-key-down')
    assert.ok(tpl.includes('ref="gatePanel"'), '面板要有 ref，Esc 才找得到它')
    assert.ok(/function onMenuEscape\(e: KeyboardEvent\)\s*\{\s*if \(gatePanel\.value\?\.cancelConfirm\(\)\) e\.preventDefault\(\)\s*\}/.test(chip), '只有确实取消了上膛才拦住弹层关闭')
  })
})
