// 运行：pnpm --dir frontend run test:unit
// 分支面板「启动方式」的配置入口（#383 二期 B1）：
//   · 纯函数 launchConfigEntries / launchTargetLabel 的行为；
//   · 源码级防线（单测不能挂载 Vue 组件，与 branchStatus.test.ts 同一做法）：分支页的「启动方式」块里每种启动方式一个「配置…」按钮，
//     主会话页上每个进行中的分支行有一个「启动方式…」按钮，都走 configureLaunch——先关分支面板、等历史哨兵弹完、再 openRun（与 startNew 同一个顺序），
//     并且保留原来的只读芯片与说明（e2e branch-launch.mjs 与 branchStatus.test.ts 都靠它们）。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import type { BranchBrief } from '../api/branches'
import { launchConfigEntries, launchTargetLabel } from './branch'
import { RUN_METHODS, visibleMethods } from './terminal/runMethods'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'branchLaunchConfig.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')
const squash = (s: string) => s.replace(/\s+/g, ' ').trim()

/** 取出 `function name(` / `async function name(` 开头、到下一个顶层函数 / const / 注释块之前的源码。 */
function fnBody(src: string, name: string): string {
  const m = new RegExp(`(?:async )?function ${name}\\(`).exec(src)
  assert.ok(m, `找不到函数 ${name}`)
  const rest = src.slice(m.index + m[0].length)
  const next = /\n(?:async )?function \w+\(|\nconst \w+ = |\n\/\*\*|\n\/\/ -{3,}/.exec(rest)
  return rest.slice(0, next ? next.index : rest.length)
}

const launch = (presets: number): Pick<BranchBrief, 'launch'> => ({ launch: { open: true, presets } })

describe('launchConfigEntries：分支面板里的「配置…」按钮清单', () => {
  const methods = visibleMethods({ hasWorkflow: true })

  it('运行面板里此刻可选的每种启动方式一个按钮，顺序与清单一致；分支一定有工作流，所以 Cursor GUI 也在', () => {
    assert.deepEqual(
      launchConfigEntries(launch(2), methods).map(e => e.id),
      RUN_METHODS.map(m => m.id),
    )
    assert.deepEqual(
      launchConfigEntries(launch(2), methods).map(e => e.id),
      ['preset', 'sdk', 'gui'],
    )
  })

  it('Cursor CLI（续聊预设）写出已有几条（0 条也写——「一条都没有」正是人要来配置的原因）；别的方式不猜状态', () => {
    const [preset, sdk, gui] = launchConfigEntries(launch(3), methods)
    assert.equal(preset.text, 'Cursor CLI（3 条）…')
    assert.equal(sdk.text, 'Cursor SDK…', 'SDK 预设的条数这里不猜，由面板左栏自己写')
    assert.equal(gui.text, 'Cursor GUI…')
    assert.equal(launchConfigEntries(launch(0), methods)[0].text, 'Cursor CLI（0 条）…')
    assert.equal(launchConfigEntries(launch(1), methods)[0].text, 'Cursor CLI（1 条）…')
  })

  it('读不出预设列表（没有 launch 字段）：不假装「0 条」，只写方式名', () => {
    assert.equal(launchConfigEntries({ launch: undefined }, methods)[0].text, 'Cursor CLI…')
    assert.equal(launchConfigEntries({}, methods)[0].text, 'Cursor CLI…')
  })

  it('文字结尾都是省略号（点它会打开面板，不是立刻做什么）；悬停提示写明打开什么、配哪一种', () => {
    for (const e of launchConfigEntries(launch(1), methods)) {
      assert.ok(e.text.endsWith('…'), `${e.id} 的按钮文字以省略号结尾`)
      assert.match(e.title, /^打开运行面板，为这个分支配置「.+」$/)
    }
    assert.equal(launchConfigEntries(launch(1), methods)[1].title, '打开运行面板，为这个分支配置「Cursor SDK」')
    assert.equal(launchConfigEntries(launch(1), methods)[2].title, '打开运行面板，为这个分支配置「Cursor GUI」')
  })

  it('方式清单是数据驱动的：清单里多一种方式（#384 接入 Cursor SDK 时就是这样自动多出一个按钮的），这里不再改；没有方式就没有按钮', () => {
    const more = [...methods, { id: 'future', label: '以后的方式' }]
    const got = launchConfigEntries(launch(1), more)
    assert.equal(got.length, 4)
    assert.deepEqual(got[3], { id: 'future', text: '以后的方式…', title: '打开运行面板，为这个分支配置「以后的方式」' })
    assert.deepEqual(launchConfigEntries(launch(1), []), [])
  })
})

describe('launchTargetLabel：运行面板标题栏里写的「配的是谁」', () => {
  it('写成「分支「标题」」；标题两端的空白去掉', () => {
    assert.equal(launchTargetLabel({ title: '接口联调', branch_workflow_id: 'wf-b-1' }), '分支「接口联调」')
    assert.equal(launchTargetLabel({ title: '  接口联调 ', branch_workflow_id: 'wf-b-1' }), '分支「接口联调」')
  })

  it('没有标题（空 / 全空白）就退回分支的工作流编号，不留一对空的引号', () => {
    assert.equal(launchTargetLabel({ title: '', branch_workflow_id: 'wf-b-1' }), '分支「wf-b-1」')
    assert.equal(launchTargetLabel({ title: '   ', branch_workflow_id: 'wf-b-1' }), '分支「wf-b-1」')
  })
})

describe('分支面板的配置入口：界面接线（源码级）', () => {
  const panel = read('components/branch/BranchPanel.vue')
  const tpl = panel.slice(panel.indexOf('\n<template>'))

  it('前提与运行面板、页头的「运行」按钮一致：终端总闸开着；方式清单取 visibleMethods（分支一定有工作流）', () => {
    assert.match(squash(panel), /const canConfigureLaunch = computed\(\(\) => terminalStore\.gateOpen\)/)
    assert.match(squash(panel), /const launchMethods = computed\(\(\) => visibleMethods\(\{ hasWorkflow: true \}\)\)/)
  })

  it('configureLaunch：先关分支面板，等它的历史哨兵弹完，再 openRun（与 startNew 同一个顺序，两个弹窗的返回手势才不串）', () => {
    const body = squash(fnBody(panel, 'configureLaunch'))
    const order = [
      "emit('update:open', false)",
      'await nextTick()',
      'await settleDialogHistory()',
      'runPanel.openRun({ workflowId, method, label })',
    ].map(frag => {
      const at = body.indexOf(frag)
      assert.ok(at >= 0, `configureLaunch 里缺少 ${frag}`)
      return at
    })
    assert.deepEqual(order, [...order].sort((a, b) => a - b), '四步的顺序不能变')
    // startNew 也是这个顺序：这里两个函数的模式一致
    const startNew = squash(fnBody(panel, 'startNew'))
    assert.ok(startNew.indexOf("emit('update:open', false)") < startNew.indexOf('await settleDialogHistory()'))
  })

  it('分支页：「启动方式」块里有配置按钮——每种方式一个、点了落在那个方式上；标题栏不写名字（配的就是眼前这个会话）', () => {
    const block = squash(tpl.slice(tpl.indexOf('data-testid="branch-panel-launch-block"'), tpl.indexOf('data-testid="branch-panel-assign-block"')))
    assert.match(block, /v-if="canConfigureLaunch"[^>]*data-testid="branch-panel-launch-config"/)
    assert.match(block, /v-for="e in launchConfigEntries\(asBranch, launchMethods\)"/)
    assert.match(block, /:data-testid="`branch-panel-launch-config-\$\{e\.id\}`"/)
    assert.match(block, /@click="configureLaunch\(props\.workflowId, e\.id\)"/)
    assert.match(block, /\{\{ e\.text \}\}/)
    assert.match(block, /:title="e\.title"/)
    assert.doesNotMatch(block, /launchTargetLabel/, '分支页上配的是自己，不加「分支「X」」标签')
  })

  it('主会话页：每个进行中的分支行有「启动方式…」按钮，打开的是这个分支的面板，并带上「分支「X」」标签；已结束的分支没有', () => {
    const at = tpl.indexOf('branch-panel-launch-open-')
    assert.ok(at > 0, '模板里找不到行上的按钮')
    const start = tpl.lastIndexOf('<Button', at)
    const end = tpl.indexOf('</Button>', at)
    const btn = squash(tpl.slice(start, end))
    assert.match(btn, /v-if="b\.status === 'active' && canConfigureLaunch"/)
    assert.match(btn, /:data-testid="`branch-panel-launch-open-\$\{b\.branch_workflow_id\}`"/)
    assert.match(btn, /@click="configureLaunch\(b\.branch_workflow_id, undefined, launchTargetLabel\(b\)\)"/)
    assert.match(btn, /启动方式…/)
    // 方式不指定：落在浏览器记着的上一次（或第一个），主会话页上不替人选
    assert.doesNotMatch(btn, /configureLaunch\(b\.branch_workflow_id, '/)
  })

  it('原来的只读芯片与说明都还在（e2e branch-launch 与 branchStatus 单测靠它们）：配置入口是加在它们后面，不是替换', () => {
    for (const id of ['branch-panel-launch-block', 'branch-panel-launch-status', 'branch-panel-launch-hint']) {
      assert.ok(tpl.includes(`data-testid="${id}"`), `缺少 ${id}`)
    }
    assert.ok(tpl.includes('`branch-panel-launch-chip-${b.branch_workflow_id}`'), '主会话行里的启动芯片还在')
    const block = tpl.slice(tpl.indexOf('data-testid="branch-panel-launch-block"'), tpl.indexOf('data-testid="branch-panel-assign-block"'))
    assert.ok(block.indexOf('branch-panel-launch-hint') < block.indexOf('branch-panel-launch-config'), '配置按钮排在说明后面')
  })

  it('用的是运行面板的 store（页头统一挂载面板）：分支面板自己不挂运行面板', () => {
    assert.match(panel, /import \{ useRunPanelStore \} from '\.\.\/\.\.\/stores\/runPanel'/)
    assert.match(panel, /const runPanel = useRunPanelStore\(\)/)
    assert.doesNotMatch(panel, /import RunPanel\b|run\/RunPanel\.vue/, '分支面板不直接 import 运行面板')
  })
})

describe('运行面板：目标名字与作用范围徽标（源码级）', () => {
  const panel = read('components/terminal/run/RunPanel.vue')
  const tpl = panel.slice(panel.indexOf('\n<template>'))

  it('标题栏在「运行」后面写 store 里的 label（有才写），带 data-testid=run-panel-target 与悬停全文；「运行」两个字不收缩', () => {
    const at = tpl.indexOf('data-testid="run-panel-target"')
    assert.ok(at > 0, '模板里找不到 run-panel-target')
    const start = tpl.lastIndexOf('<span', at)
    const tag = squash(tpl.slice(start, tpl.indexOf('</span>', at) + 7))
    assert.match(tag, /v-if="store\.label"/)
    assert.match(tag, /:title="store\.label"/)
    assert.match(tag, /\{\{ store\.label \}\}/)
    assert.match(squash(tpl), /<span class="shrink-0">运行<\/span>/)
  })

  it('面板根节点带 data-workflow-id（e2e 与排错用：配的是哪个会话），没有工作流时不写这个属性', () => {
    assert.match(squash(tpl), /data-testid="run-panel" :data-method="store\.method" :data-segment="store\.segment" :data-workflow-id="store\.workflowId \|\| undefined"/)
  })

  it('方式标题旁有作用范围徽标，文字取自清单里当前方式的 scope（不在组件里写死）', () => {
    const at = tpl.indexOf('data-testid="run-method-scope"')
    assert.ok(at > 0, '模板里找不到 run-method-scope')
    const start = tpl.lastIndexOf('<span', at)
    const tag = squash(tpl.slice(start, tpl.indexOf('</span>', at) + 7))
    assert.match(tag, /\{\{ current\.scope \}\}/)
    assert.doesNotMatch(tag, /所有项目|按会话设目标/, '文字在 runMethods 的清单里，组件只显示它')
  })
})
