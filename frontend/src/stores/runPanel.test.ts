// 运行：pnpm --dir frontend run test:unit
// 页头「运行」面板的开关与落点（#383）：打开 / 关闭、落在哪个方式与分段、记住上次选的方式。
import assert from 'node:assert/strict'
import { afterEach, beforeEach, describe, it } from 'node:test'
import { createPinia, setActivePinia } from 'pinia'
import { useRunPanelStore } from './runPanel'

const WF = 'wf-web-20261019-abc123'
const KEY = 'rm_run_method'

// Node 里没有 localStorage：每个用例换一个内存版，测完还原
type FakeStorage = { map: Map<string, string>; getItem(k: string): string | null; setItem(k: string, v: string): void }
function fakeStorage(seed: Record<string, string> = {}): FakeStorage {
  const map = new Map(Object.entries(seed))
  return { map, getItem: k => (map.has(k) ? map.get(k)! : null), setItem: (k, v) => void map.set(k, v) }
}

const g = globalThis as unknown as { localStorage?: unknown }
let saved: unknown
let hadOwn = false

beforeEach(() => {
  hadOwn = Object.prototype.hasOwnProperty.call(g, 'localStorage')
  saved = g.localStorage
  setActivePinia(createPinia())
})

afterEach(() => {
  if (hadOwn) g.localStorage = saved
  else delete g.localStorage
})

describe('runPanel store：打开与关闭', () => {
  it('初始是关着的；openRun 打开并记下工作流，close 关上', () => {
    g.localStorage = fakeStorage()
    const s = useRunPanelStore()
    assert.equal(s.open, false)
    s.openRun({ workflowId: WF })
    assert.equal(s.open, true)
    assert.equal(s.workflowId, WF)
    s.close()
    assert.equal(s.open, false)
    assert.equal(s.workflowId, WF, '关上后工作流编号还在：关闭动画期间内容不能突然变空')
  })

  it('不带参数也能打开（没有工作流的会话）：只有续聊预设', () => {
    g.localStorage = fakeStorage()
    const s = useRunPanelStore()
    s.openRun()
    assert.equal(s.open, true)
    assert.equal(s.workflowId, '')
    assert.equal(s.method, 'preset')
    assert.equal(s.segment, 'run')
  })
})

describe('runPanel store：打开时落在哪', () => {
  it('没记过、没指定：落在清单第一个（续聊预设）', () => {
    g.localStorage = fakeStorage()
    const s = useRunPanelStore()
    s.openRun({ workflowId: WF })
    assert.equal(s.method, 'preset')
    assert.equal(s.segment, 'run')
  })

  it('指定方式与分段：直接落在那里；明确指定不改写「上次选的」', () => {
    const ls = fakeStorage()
    g.localStorage = ls
    const s = useRunPanelStore()
    s.openRun({ workflowId: WF, method: 'gui', segment: 'settings' })
    assert.equal(s.method, 'gui')
    assert.equal(s.segment, 'settings')
    assert.equal(ls.map.has(KEY), false, '外部入口（比如分支面板）指定的方式不算用户的偏好')
  })

  it('没指定就用浏览器里记着的上一次', () => {
    g.localStorage = fakeStorage({ [KEY]: 'gui' })
    const s = useRunPanelStore()
    s.openRun({ workflowId: WF })
    assert.equal(s.method, 'gui')
    assert.equal(s.segment, 'run')
  })

  it('记着的方式此刻不可选（这个会话没有工作流）：退回第一个', () => {
    g.localStorage = fakeStorage({ [KEY]: 'gui' })
    const s = useRunPanelStore()
    s.openRun()
    assert.equal(s.method, 'preset')
  })

  it('指定了不存在的方式 / 分段：不报错，退回记着的 / 「运行」', () => {
    g.localStorage = fakeStorage({ [KEY]: 'gui' })
    const s = useRunPanelStore()
    s.openRun({ workflowId: WF, method: 'future', segment: 'nope' })
    assert.equal(s.method, 'gui')
    assert.equal(s.segment, 'run')
    s.openRun({ workflowId: WF, method: 'preset', segment: 'settings' })
    assert.equal(s.method, 'preset')
    assert.equal(s.segment, 'run', '续聊预设没有「目标设置」分段')
  })

  it('Cursor SDK（#384）：可以被指定、被记住；不依赖工作流，没有工作流的会话也能落在它上面', () => {
    const ls = fakeStorage({ [KEY]: 'sdk' })
    g.localStorage = ls
    const s = useRunPanelStore()
    s.openRun({ workflowId: WF })
    assert.equal(s.method, 'sdk', '记着的上一次是 Cursor SDK')
    s.openRun({ workflowId: WF, method: 'preset' })
    assert.equal(s.method, 'preset', '明确指定的优先')
    s.openRun({ workflowId: WF, method: 'sdk', segment: 'settings' })
    assert.equal(s.method, 'sdk')
    assert.equal(s.segment, 'settings', 'Cursor SDK 有「环境与设置」分段（#384 二期）：外部入口可以直接落在它上面')
    s.openRun({ workflowId: WF, method: 'sdk', segment: 'nope' })
    assert.equal(s.segment, 'run', '不认识的分段退回「运行」')
    s.openRun()
    assert.equal(s.method, 'sdk', '没有工作流：GUI 不可选，SDK 仍可选，记着的就用它')
  })

  it('再次打开会重新决定落点（上一次的分段不残留）', () => {
    g.localStorage = fakeStorage()
    const s = useRunPanelStore()
    s.openRun({ workflowId: WF, method: 'gui', segment: 'settings' })
    s.close()
    s.openRun({ workflowId: WF })
    assert.equal(s.method, 'preset')
    assert.equal(s.segment, 'run')
  })
})

describe('runPanel store：切换', () => {
  it('setMethod：换方式、分段回到「运行」、记进浏览器', () => {
    const ls = fakeStorage()
    g.localStorage = ls
    const s = useRunPanelStore()
    s.openRun({ workflowId: WF, method: 'gui', segment: 'settings' })
    s.setMethod('preset')
    assert.equal(s.method, 'preset')
    assert.equal(s.segment, 'run')
    assert.equal(ls.map.get(KEY), 'preset')
    s.setMethod('gui')
    assert.equal(s.method, 'gui')
    assert.equal(ls.map.get(KEY), 'gui')
    // 下一次不指定就落在它上面
    s.close()
    s.openRun({ workflowId: WF })
    assert.equal(s.method, 'gui')
  })

  it('setMethod 可以切到 Cursor SDK 并记住它（#384）', () => {
    const ls = fakeStorage()
    g.localStorage = ls
    const s = useRunPanelStore()
    s.openRun({ workflowId: WF, method: 'gui', segment: 'settings' })
    s.setMethod('sdk')
    assert.equal(s.method, 'sdk')
    assert.equal(s.segment, 'run')
    assert.equal(ls.map.get(KEY), 'sdk')
    s.openRun() // 没有工作流时仍可选
    s.setMethod('preset')
    s.setMethod('sdk')
    assert.equal(s.method, 'sdk')
  })

  it('setMethod 忽略：不认识的方式、当前已是它的、此刻不可选的（没有工作流时的 GUI）', () => {
    const ls = fakeStorage()
    g.localStorage = ls
    const s = useRunPanelStore()
    s.openRun({ workflowId: WF, method: 'gui', segment: 'settings' })
    s.setMethod('future' as never)
    s.setMethod('gui')
    assert.equal(s.method, 'gui')
    assert.equal(s.segment, 'settings', '点当前方式不动分段')
    assert.equal(ls.map.has(KEY), false, '忽略的切换不写偏好')

    s.openRun() // 没有工作流
    s.setMethod('gui')
    assert.equal(s.method, 'preset')
    assert.equal(ls.map.has(KEY), false)
  })

  it('setSegment：方式有这个分段才换，否则回到「运行」', () => {
    g.localStorage = fakeStorage()
    const s = useRunPanelStore()
    s.openRun({ workflowId: WF, method: 'gui' })
    s.setSegment('settings')
    assert.equal(s.segment, 'settings')
    s.setSegment('bogus')
    assert.equal(s.segment, 'run')
    s.setMethod('preset')
    s.setSegment('settings')
    assert.equal(s.segment, 'run', '续聊预设没有分段')
  })
})

describe('runPanel store：浏览器存不了 / 读不了也不影响使用', () => {
  it('没有 localStorage（Node / 被禁用）：照常打开与切换', () => {
    delete g.localStorage
    const s = useRunPanelStore()
    s.openRun({ workflowId: WF })
    assert.equal(s.method, 'preset')
    s.setMethod('gui')
    assert.equal(s.method, 'gui')
  })

  it('读写都抛异常（隐私模式）：当作没有，不往外抛', () => {
    g.localStorage = {
      getItem() {
        throw new Error('denied')
      },
      setItem() {
        throw new Error('denied')
      },
    }
    const s = useRunPanelStore()
    assert.doesNotThrow(() => s.openRun({ workflowId: WF }))
    assert.equal(s.method, 'preset')
    assert.doesNotThrow(() => s.setMethod('gui'))
    assert.equal(s.method, 'gui')
  })
})

describe('runPanel store：目标会话的名字（分支面板里为某个分支配启动方式，#383 二期 B1）', () => {
  it('给了 label 就记下（去掉首尾空白）；没给是空串——页头按钮打开的就是当前会话，标题栏什么都不多写', () => {
    g.localStorage = fakeStorage()
    const s = useRunPanelStore()
    assert.equal(s.label, '')
    s.openRun({ workflowId: 'wf-branch-1', method: 'preset', label: '  分支「接口联调」 ' })
    assert.equal(s.label, '分支「接口联调」')
    assert.equal(s.workflowId, 'wf-branch-1')
    s.openRun({ workflowId: WF })
    assert.equal(s.label, '', '下一次打开不带 label 就清掉，不残留上一次的分支名')
    s.openRun()
    assert.equal(s.label, '')
  })

  it('关上后 label 还在（关闭动画期间标题不能突然变），与工作流编号同一个规矩', () => {
    g.localStorage = fakeStorage()
    const s = useRunPanelStore()
    s.openRun({ workflowId: 'wf-branch-1', label: '分支「X」' })
    s.close()
    assert.equal(s.open, false)
    assert.equal(s.label, '分支「X」')
  })

  it('label 只是显示用：不影响落点，也不改写「上次选的方式」', () => {
    const ls = fakeStorage({ [KEY]: 'gui' })
    g.localStorage = ls
    const s = useRunPanelStore()
    s.openRun({ workflowId: 'wf-branch-1', method: 'preset', label: '分支「X」' })
    assert.equal(s.method, 'preset')
    assert.equal(ls.map.get(KEY), 'gui')
  })
})
