import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { nextTick, reactive, watchEffect } from 'vue'
import { TOAST_ANCHOR_VARS, setToastAnchor, toastAnchor, toastAnchorStyle, type ToastAnchorState } from './toastAnchor'

// 提示条的三个锚点量（#296）：状态与样式的纯逻辑。它们写在提示条自己的根元素上而不是 <html> 上，
// 为什么见 toastAnchor.ts 的开头；「不许再写到根上」由 perfGuards.test.ts 守着。

const blank = (): ToastAnchorState => reactive<ToastAnchorState>({ dockHeight: null, floatingOffset: null, sidebarWidth: null })

describe('提示条锚点样式（#296）', () => {
  it('什么都没量到：没有样式（让 globals.css 里 var() 的回落值生效）', () => {
    assert.equal(toastAnchorStyle(blank()), undefined)
  })

  it('量到哪个写哪个，变量名与 globals.css 的使用方一致', () => {
    assert.deepEqual(toastAnchorStyle({ dockHeight: 128, floatingOffset: null, sidebarWidth: null }), { '--input-dock-height': '128px' })
    assert.deepEqual(toastAnchorStyle({ dockHeight: 160, floatingOffset: 56, sidebarWidth: '20rem' }), {
      '--input-dock-height': '160px',
      '--input-dock-floating-offset': '56px',
      '--sidebar-current-width': '20rem',
    })
    assert.deepEqual(Object.values(TOAST_ANCHOR_VARS).sort(), ['--input-dock-floating-offset', '--input-dock-height', '--sidebar-current-width'])
  })

  it('0 是合法的量（侧栏收起 = 0px、悬浮条为空 = 0）：不能当成「没有」丢掉', () => {
    assert.deepEqual(toastAnchorStyle({ dockHeight: 0, floatingOffset: 0, sidebarWidth: '0px' }), {
      '--input-dock-height': '0px',
      '--input-dock-floating-offset': '0px',
      '--sidebar-current-width': '0px',
    })
  })

  it('不合规的值不进样式：负数、NaN、Infinity、带别的单位或夹带别的声明的字符串', () => {
    assert.equal(toastAnchorStyle({ dockHeight: -1, floatingOffset: Number.NaN, sidebarWidth: null }), undefined)
    assert.equal(toastAnchorStyle({ dockHeight: Number.POSITIVE_INFINITY, floatingOffset: null, sidebarWidth: null }), undefined)
    for (const bad of ['', 'auto', '20', '20em', '20rem; color:red', 'calc(1px)', 'url(x)', '-3px']) {
      assert.equal(toastAnchorStyle({ dockHeight: null, floatingOffset: null, sidebarWidth: bad }), undefined, bad)
    }
  })

  it('小数取整：高度来自 ResizeObserver 的 contentRect，可能带小数', () => {
    assert.deepEqual(toastAnchorStyle({ dockHeight: 127.6, floatingOffset: 48.2, sidebarWidth: null }), {
      '--input-dock-height': '128px',
      '--input-dock-floating-offset': '48px',
    })
  })
})

describe('提示条锚点状态（#296）', () => {
  it('只改给了的字段；undefined 不动、null 清掉', () => {
    const s = blank()
    setToastAnchor({ dockHeight: 160, sidebarWidth: '16rem' }, s)
    assert.deepEqual({ ...s }, { dockHeight: 160, floatingOffset: null, sidebarWidth: '16rem' })
    setToastAnchor({ floatingOffset: 48, dockHeight: undefined }, s)
    assert.deepEqual({ ...s }, { dockHeight: 160, floatingOffset: 48, sidebarWidth: '16rem' })
    setToastAnchor({ sidebarWidth: null }, s)
    assert.equal(s.sidebarWidth, null)
  })

  it('值没变就不触发依赖它的副作用：窗口 resize 事件很密，不能每次都让提示条重新渲染', async () => {
    const s = blank()
    let runs = 0
    const stop = watchEffect(() => {
      void toastAnchorStyle(s)
      runs++
    })
    assert.equal(runs, 1)
    setToastAnchor({ sidebarWidth: '20rem' }, s)
    await nextTick()
    assert.equal(runs, 2)
    for (let i = 0; i < 20; i++) setToastAnchor({ sidebarWidth: '20rem', dockHeight: null }, s)
    await nextTick()
    assert.equal(runs, 2, '同样的值重复写不应再触发')
    setToastAnchor({ sidebarWidth: '16rem' }, s)
    await nextTick()
    assert.equal(runs, 3)
    stop()
  })

  it('页面共用的那一份是响应式的，初始什么都没量', () => {
    assert.deepEqual({ ...toastAnchor }, { dockHeight: null, floatingOffset: null, sidebarWidth: null })
  })
})
