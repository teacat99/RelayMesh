// 运行：pnpm --dir frontend run test:unit
// 页头「运行」按钮上的徽标（#383 二期）的源码级防线。规则本身（什么时候显示、绿还是琥珀）在 runMethods.test.ts 的 runBadge 里测；
// 这里钉住「靠它们成立」的接线（单测不能挂载 Vue 组件，真实的显示由 e2e run-panel / launcher-run / gui-wake 套件量）：
//   1. 数据只用手里已有的：输入区「运行」按钮在轮询的预设视图（sessionLaunchers.views）+ 本标签页 sessionStorage 里的 GUI 冷却，不新增请求、不新增轮询；
//   2. 冷却到期用一次性的定时器重算（每次最多睡 60 秒，防止存储里被写进离谱的远期时间而睡过头或空转），不用每秒一跳的时钟——页头不为它每秒重画；
//   3. 面板每开 / 关一次就重读一次冷却（GUI 页是在面板里写入它的）、换会话时重读；卸载时清掉定时器；
//   4. 模板：徽标贴在「运行」按钮里（手机在右上角），有数字时是数字（绿 / 琥珀）、没有数字时是琥珀小点，带 data-tone / data-count；按钮的悬停提示带上徽标的话；
//   5. 冷却存储只有一份实现（lockStorage），运行面板与 GUI 页都用它，不各抄一份。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'sessionHeaderRunBadge.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')
const squash = (s: string) => s.replace(/\s+/g, ' ').trim()

const HEADER = read('components/feedback/SessionHeader.vue')
const SCRIPT = squash(HEADER.slice(0, HEADER.indexOf('\n<template>')))
const TPL = HEADER.slice(HEADER.indexOf('\n<template>'))

/** 模板里「运行」按钮从开标签到闭标签的全部内容（属性与子节点压成一行）。 */
function runButton(): string {
  const at = TPL.indexOf('data-testid="session-run-entry"')
  assert.ok(at > 0, '模板里找不到「运行」按钮')
  const start = TPL.lastIndexOf('<button', at)
  const end = TPL.indexOf('</button>', at)
  return squash(TPL.slice(start, end + '</button>'.length))
}

describe('页头「运行」徽标：数据只用手里已有的', () => {
  it('规则来自 runBadge（纯函数），页头只喂数据：预设视图、终端总闸、冷却时刻、此刻', () => {
    assert.match(SCRIPT, /import \{ runBadge \} from '\.\.\/\.\.\/lib\/terminal\/runMethods'/)
    assert.match(SCRIPT, /const runBadgeView = computed\(\(\) => runBadge\(\{ view: sessionWorkflowId\.value \? \(sessionLaunchers\.views\[sessionWorkflowId\.value\] \?\? null\) : null, gateOpen: terminalStore\.gateOpen, lockedUntil: guiLockedUntil\.value, now: badgeNow\.value, \}\), \)/)
  })

  it('不新增请求与轮询：不调用 refresh / startPolling / terminalApi，也没有 setInterval', () => {
    assert.doesNotMatch(SCRIPT, /sessionLaunchers\.(refresh|startPolling|run)\(/)
    assert.doesNotMatch(SCRIPT, /terminalApi|guiWakeTargets/)
    assert.doesNotMatch(HEADER, /setInterval/, '页头不为徽标开每秒一跳的时钟')
  })

  it('冷却记录读自本标签页 sessionStorage（loadLock + lockStorage），与运行面板、GUI 页同一份', () => {
    assert.match(SCRIPT, /import \{ loadLock, lockStorage \} from '\.\.\/\.\.\/lib\/terminal\/guiWake'/)
    assert.match(SCRIPT, /guiLockedUntil\.value = sessionWorkflowId\.value \? loadLock\(lockStorage\(\), sessionWorkflowId\.value\) : 0/)
    // 运行面板与 GUI 页（它写入冷却）都用共享的 lockStorage 读 / 写，不各抄一份 storage()
    const panel = read('components/terminal/run/RunPanel.vue')
    const page = read('components/terminal/run/RunGuiWakePage.vue')
    assert.match(panel, /loadLock\(lockStorage\(\), store\.workflowId\)/)
    assert.match(page, /saveLock\(lockStorage\(\), props\.workflowId, lockedUntil\.value\)/)
    assert.match(page, /loadLock\(lockStorage\(\), props\.workflowId\)/)
    for (const [f, src] of [['RunPanel.vue', panel], ['RunGuiWakePage.vue', page]] as const) {
      assert.doesNotMatch(src, /function storage\(\)/, `${f} 不再自己抄一份 storage()`)
    }
  })
})

describe('页头「运行」徽标：冷却到期的重算', () => {
  it('syncGuiLock 只在还没到期时挂一个一次性定时器，最多睡 60 秒再回来核对', () => {
    assert.match(SCRIPT, /const left = guiLockedUntil\.value - badgeNow\.value if \(left > 0\) guiLockTimer = setTimeout\(syncGuiLock, Math\.min\(left \+ 50, 60_000\)\)/)
    assert.match(SCRIPT, /if \(guiLockTimer\) clearTimeout\(guiLockTimer\) guiLockTimer = undefined guiLockedUntil\.value =/, '每次重读先清掉上一个定时器，不叠加')
  })

  it('什么时候重读：换会话（立即一次）、运行面板开 / 关；卸载时清定时器', () => {
    assert.match(SCRIPT, /watch\(sessionWorkflowId, syncGuiLock, \{ immediate: true \}\)/)
    assert.match(SCRIPT, /watch\(\(\) => runPanel\.open, syncGuiLock\)/)
    assert.match(SCRIPT, /onBeforeUnmount\(\(\) => \{ if \(guiLockTimer\) clearTimeout\(guiLockTimer\) guiLockTimer = undefined \}\)/)
  })

  it('原来「面板一开就保证它的分块挂上」的监听还在（别处直接 openRun 时面板才出得来）', () => {
    assert.match(SCRIPT, /watch\( \(\) => runPanel\.open, v => \{ if \(v\) void ensureRunPanel\(\) \}, \)/)
  })
})

describe('页头「运行」徽标：模板', () => {
  it('徽标在「运行」按钮里面，带 data-testid / data-tone / data-count', () => {
    const btn = runButton()
    assert.match(btn, /v-if="runBadgeView"/)
    assert.match(btn, /data-tone="[^"]*"|:data-tone="runBadgeView\.tone"/)
    assert.match(btn, /:data-count="runBadgeView\.count"/)
    assert.match(btn, /data-testid="session-run-badge"/)
    assert.match(btn, /:title="runBadgeView\.title"/)
  })

  it('有数字：数字徽标（与「任务」的数字同一个样式），冷却时琥珀、否则绿；没有数字：琥珀小点；手机一律贴右上角', () => {
    const btn = runButton()
    assert.match(btn, /runBadgeView\.count \?/)
    assert.match(btn, /runBadgeView\.tone === 'warn' \? TONE_CLASSES\.amber\.badge : TONE_CLASSES\.emerald\.badge/)
    assert.match(btn, /'size-2 rounded-full', TONE_CLASSES\.amber\.dot/)
    assert.match(btn, /max-md:absolute max-md:-right-1\.5 max-md:-top-1\.5/)
    assert.match(btn, /\{\{ runBadgeView\.count \|\| '' \}\}/)
  })

  it('按钮自己的悬停提示在有徽标时先说徽标的话，再说这个按钮是干什么的（手机没有悬停，靠颜色与数字）', () => {
    const btn = runButton()
    assert.match(btn, /:title="runBadgeView \? `\$\{runBadgeView\.title\}。\$\{runTitle\}` : runTitle"/)
  })

  it('入口出现的条件没变：只在终端总闸开着时才有「运行」按钮，徽标自然也只在那时才有', () => {
    assert.match(runButton(), /^<button v-if="terminalStore\.gateOpen"/)
  })
})
