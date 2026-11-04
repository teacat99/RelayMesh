import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import {
  KEYBOARD_GRACE_MS,
  KEYBOARD_MIN_PX,
  dockSuspended,
  inModal,
  isImeTarget,
  keyboardInset,
  keyboardOpen,
  shouldSuspendDock,
  type ImeTargetLike,
} from './imeGuard'

const el = (over: Partial<ImeTargetLike> = {}): ImeTargetLike => ({ tagName: 'TEXTAREA', ...over })

describe('isImeTarget', () => {
  it('文本域、文本类 input、可编辑区域会唤起软键盘', () => {
    assert.equal(isImeTarget(el()), true)
    assert.equal(isImeTarget(el({ tagName: 'INPUT', type: 'text' })), true)
    assert.equal(isImeTarget(el({ tagName: 'INPUT' })), true) // type 缺省按 text
    for (const type of ['search', 'email', 'url', 'tel', 'password', 'number']) {
      assert.equal(isImeTarget(el({ tagName: 'INPUT', type })), true)
    }
    assert.equal(isImeTarget({ tagName: 'DIV', isContentEditable: true }), true)
  })
  it('选择器、开关、按钮、文件框不会', () => {
    for (const type of ['checkbox', 'radio', 'button', 'submit', 'range', 'file', 'color', 'date', 'time', 'hidden']) {
      assert.equal(isImeTarget(el({ tagName: 'INPUT', type })), false)
    }
    assert.equal(isImeTarget({ tagName: 'BUTTON' }), false)
    assert.equal(isImeTarget({ tagName: 'DIV' }), false)
    assert.equal(isImeTarget(null), false)
    assert.equal(isImeTarget(undefined), false)
  })
  it('只读、禁用、inputmode=none 的不会', () => {
    assert.equal(isImeTarget(el({ readOnly: true })), false)
    assert.equal(isImeTarget(el({ disabled: true })), false)
    assert.equal(isImeTarget(el({ inputMode: 'none' })), false)
    assert.equal(isImeTarget(el({ inputMode: 'numeric' })), true)
  })
})

describe('inModal', () => {
  it('包在对话框里算模态', () => {
    assert.equal(inModal(el({ closest: sel => (sel.includes('[role="dialog"]') ? {} : null) })), true)
    assert.equal(inModal(el({ closest: () => null })), false)
    assert.equal(inModal(el()), false) // 没有 closest 方法
  })
})

describe('shouldSuspendDock', () => {
  const dock: ImeTargetLike = { contains: other => other === inDock }
  const inDock = el({ tagName: 'TEXTAREA' })
  const card = el({ tagName: 'TEXTAREA' })

  it('触屏上焦点在输入区之外的文本框 → 输入区让位', () => {
    assert.equal(shouldSuspendDock({ target: card, dock, touch: true }), true)
  })
  it('焦点在输入区自己的输入框里 → 不让位（它本来就该跟着键盘）', () => {
    assert.equal(shouldSuspendDock({ target: inDock, dock, touch: true }), false)
  })
  it('桌面（非触屏）不动输入区', () => {
    assert.equal(shouldSuspendDock({ target: card, dock, touch: false }), false)
  })
  it('焦点不在文本框（按钮、没有焦点）→ 不让位', () => {
    assert.equal(shouldSuspendDock({ target: { tagName: 'BUTTON' }, dock, touch: true }), false)
    assert.equal(shouldSuspendDock({ target: null, dock, touch: true }), false)
  })
  it('模态对话框里的文本框不管输入区', () => {
    const inDialog = el({ closest: () => ({}) })
    assert.equal(shouldSuspendDock({ target: inDialog, dock, touch: true }), false)
  })
  it('输入区还没渲染（dock 为 null）时按「不在输入区里」处理', () => {
    assert.equal(shouldSuspendDock({ target: card, dock: null, touch: true }), true)
  })
})

describe('keyboardInset / keyboardOpen', () => {
  it('布局视口缩小的浏览器：看 innerHeight 比见过的最大值缩了多少', () => {
    assert.equal(keyboardInset({ innerHeight: 400, maxInnerHeight: 700 }), 300)
    assert.equal(keyboardOpen({ innerHeight: 400, maxInnerHeight: 700 }), true)
  })
  it('只缩可视视口的浏览器：看 visualViewport', () => {
    assert.equal(keyboardInset({ innerHeight: 700, maxInnerHeight: 700, visualHeight: 380 }), 320)
    assert.equal(keyboardOpen({ innerHeight: 700, maxInnerHeight: 700, visualHeight: 380 }), true)
  })
  it('URL 栏收放的几十 px 不算键盘', () => {
    assert.equal(keyboardOpen({ innerHeight: 650, maxInnerHeight: 700 }), false)
    assert.equal(keyboardOpen({ innerHeight: 700, maxInnerHeight: 700, visualHeight: 640 }), false)
  })
  it('innerHeight 比记下的最大值还大时不会算出负数', () => {
    assert.equal(keyboardInset({ innerHeight: 800, maxInnerHeight: 700 }), 0)
    assert.equal(keyboardInset({ innerHeight: 700, maxInnerHeight: 700, visualHeight: 900 }), 0)
  })
  it('阈值可调、边界含等号', () => {
    assert.equal(keyboardOpen({ innerHeight: 700 - KEYBOARD_MIN_PX, maxInnerHeight: 700 }), true)
    assert.equal(keyboardOpen({ innerHeight: 700 - KEYBOARD_MIN_PX + 1, maxInnerHeight: 700 }), false)
    assert.equal(keyboardOpen({ innerHeight: 600, maxInnerHeight: 700 }, 50), true)
  })
})

describe('dockSuspended', () => {
  const card = el({ tagName: 'TEXTAREA' })
  const dock: ImeTargetLike = { contains: () => false }
  const base = { target: card, dock, touch: true }

  it('键盘已弹起 → 让位', () => {
    assert.equal(dockSuspended(base, true, 10_000, 0), true)
  })
  it('刚聚焦、键盘动画还没开始：宽限期内先让位，过了宽限期还没弹起就恢复', () => {
    const grace = 10_000 + KEYBOARD_GRACE_MS
    assert.equal(dockSuspended(base, false, 10_100, grace), true)
    assert.equal(dockSuspended(base, false, grace, grace), false)
  })
  it('键盘收起而焦点还留在文本框里 → 输入区回来', () => {
    assert.equal(dockSuspended(base, false, 20_000, 10_700), false)
  })
  it('焦点不符合条件时，键盘弹没弹都不让位', () => {
    assert.equal(dockSuspended({ ...base, touch: false }, true, 0, Number.POSITIVE_INFINITY), false)
    assert.equal(dockSuspended({ ...base, target: { tagName: 'DIV' } }, true, 0, 0), false)
  })
})

// 源码级防线（#288）：事件与状态机在 composables/useImeFocusGuard.ts、挂载在 FeedbackView、样式在 globals.css；
// 真正的浏览器行为由 e2e/mobile-ime-card.mjs 验（真机档案 + 模拟键盘），这里只守住「结构不被改回去」。
function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'imeGuard.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

describe('软键盘与底部输入区（#288）：源码结构', () => {
  const guard = read('composables/useImeFocusGuard.ts')
  const view = read('views/FeedbackView.vue')
  const css = read('assets/globals.css')

  it('会话页挂上守卫，并把让位标记绑到输入区上', () => {
    assert.match(view, /useImeFocusGuard\(\)/)
    assert.match(view, /<FeedbackInputDock[\s\S]{0,400}?dock-ime-suspended/)
  })

  it('让位用 CSS 类收成零高度（不用 display:none：里面的尺寸观察器会读到 0、恢复时版面闪一下），点不到、不可见', () => {
    const rule = /\[data-testid='feedback-dock'\]\.dock-ime-suspended\s*\{([^}]*)\}/.exec(css)
    assert.ok(rule, 'globals.css 里应有 dock-ime-suspended 规则')
    assert.match(rule[1], /height:\s*0\s*!important/)
    assert.match(rule[1], /visibility:\s*hidden/)
    assert.match(rule[1], /pointer-events:\s*none/)
    assert.doesNotMatch(rule[1], /display:\s*none/)
  })

  it('只在触屏上判定、聚焦与视口变化时才立即评估，并且视口变化时把输入框滚回可视范围', () => {
    assert.match(guard, /matchMedia\?\.\('\(pointer: coarse\)'\)/)
    assert.match(guard, /function onResize\(\)\s*\{\s*evaluate\(true\)\s*\}/)
    assert.match(guard, /window\.addEventListener\('resize', onResize\)/)
    assert.match(guard, /window\.visualViewport\?\.addEventListener\('resize', onResize\)/)
    assert.match(guard, /function onFocusIn\(\)\s*\{[\s\S]*?evaluate\(true\)/)
  })

  it('兜底轮询、失焦后的评估与宽限到点的评估只管状态、不去滚动（不把正在看上文的用户拽回输入框）', () => {
    assert.match(guard, /setInterval\(\(\) => evaluate\(\), POLL_MS\)/)
    assert.match(guard, /outTimer = setTimeout\(\(\) => evaluate\(\), 80\)/)
    assert.match(guard, /graceTimer = setTimeout\(\(\) => evaluate\(\), KEYBOARD_GRACE_MS \+ 30\)/)
    assert.match(guard, /if \(reveal \|\| changed\) ensureVisible\(\)/)
    // 事件监听器里不能把事件对象当成 reveal 传进去（Event 是真值）：evaluate 只由包装函数调用
    assert.doesNotMatch(guard, /addEventListener\('(resize|focusin|focusout)', evaluate\)/)
  })

  it('「可见范围」要与外面会滚动的容器取交集（输入框滚到消息列表上沿之外，哪怕还在视口里也被页头遮住了）', () => {
    assert.match(guard, /function visibleBounds\(/)
    assert.match(guard, /overflowY/)
    assert.match(guard, /Math\.max\(top, r\.top\)/)
    assert.match(guard, /Math\.min\(bottom, r\.bottom\)/)
    assert.match(guard, /const \{ top, bottom \} = visibleBounds\(el\)/)
  })
})
