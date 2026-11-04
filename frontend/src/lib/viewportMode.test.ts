import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { applyViewportMode, readInteractiveWidget, withInteractiveWidget, type ViewportDocLike, type ViewportMetaLike } from './viewportMode'

// viewport meta 的 interactive-widget（#296 / P2，?rm_diag=vv）：只测纯函数与最小结构类型。浏览器里生效与否靠 e2e/diag-mode.mjs 与真机探针。

// frontend/index.html 里现在的写法
const PROD = 'width=device-width, initial-scale=1.0, maximum-scale=1.0, user-scalable=no, viewport-fit=cover'

describe('withInteractiveWidget（#296）', () => {
  it('没有就追加到末尾，其余键值原样、顺序不变', () => {
    assert.equal(withInteractiveWidget(PROD, 'resizes-visual'), `${PROD}, interactive-widget=resizes-visual`)
  })

  it('已经写了就原地改（保持位置），不追加第二份', () => {
    const c = 'width=device-width, interactive-widget=resizes-content, viewport-fit=cover'
    assert.equal(withInteractiveWidget(c, 'resizes-visual'), 'width=device-width, interactive-widget=resizes-visual, viewport-fit=cover')
  })

  it('键名不分大小写；重复写了多遍的只留第一处；分号分隔也认', () => {
    assert.equal(withInteractiveWidget('width=device-width;Interactive-Widget=overlays-content;initial-scale=1;interactive-widget=resizes-content', 'resizes-visual'), 'width=device-width, interactive-widget=resizes-visual, initial-scale=1')
  })

  it('重复调用结果不变（幂等）', () => {
    const once = withInteractiveWidget(PROD, 'resizes-visual')
    assert.equal(withInteractiveWidget(once, 'resizes-visual'), once)
  })

  it('没有 content（或空串）：只剩这一项', () => {
    assert.equal(withInteractiveWidget('', 'resizes-visual'), 'interactive-widget=resizes-visual')
    assert.equal(withInteractiveWidget(null, 'resizes-content'), 'interactive-widget=resizes-content')
    assert.equal(withInteractiveWidget(undefined, 'overlays-content'), 'interactive-widget=overlays-content')
  })

  it('没有等号的碎片也原样保留，不吞掉', () => {
    assert.equal(withInteractiveWidget('width=device-width, weird', 'resizes-visual'), 'width=device-width, weird, interactive-widget=resizes-visual')
  })
})

describe('readInteractiveWidget（#296）', () => {
  it('读出值（小写）；没写、没有值、空内容都是 null', () => {
    assert.equal(readInteractiveWidget(PROD), null)
    assert.equal(readInteractiveWidget(`${PROD}, interactive-widget=Resizes-Visual`), 'resizes-visual')
    assert.equal(readInteractiveWidget('interactive-widget='), null)
    assert.equal(readInteractiveWidget('interactive-widget'), null)
    assert.equal(readInteractiveWidget(''), null)
    assert.equal(readInteractiveWidget(undefined), null)
  })
})

class FakeMeta implements ViewportMetaLike {
  writes = 0
  constructor(private content: string | null) {}
  getAttribute(name: string): string | null {
    return name === 'content' ? this.content : null
  }
  setAttribute(name: string, value: string): void {
    if (name !== 'content') throw new Error(`unexpected attribute ${name}`)
    this.content = value
    this.writes++
  }
}

function docWith(meta: FakeMeta | null): ViewportDocLike & { selectors: string[] } {
  const selectors: string[] = []
  return {
    selectors,
    querySelector(selector: string) {
      selectors.push(selector)
      return meta
    },
  }
}

describe('applyViewportMode（#296）', () => {
  it('改写页面里的 viewport meta，返回生效后的 content', () => {
    const meta = new FakeMeta(PROD)
    const doc = docWith(meta)
    assert.equal(applyViewportMode(doc, 'resizes-visual'), `${PROD}, interactive-widget=resizes-visual`)
    assert.equal(meta.getAttribute('content'), `${PROD}, interactive-widget=resizes-visual`)
    assert.deepEqual(doc.selectors, ['meta[name="viewport"]'])
  })

  it('已经是这个值就不写（浏览器对 meta 的每次改写都要重新处理视口）', () => {
    const meta = new FakeMeta(`${PROD}, interactive-widget=resizes-visual`)
    assert.equal(applyViewportMode(docWith(meta), 'resizes-visual'), `${PROD}, interactive-widget=resizes-visual`)
    assert.equal(meta.writes, 0)
  })

  it('页面里没有 viewport meta：什么都不做，返回 null', () => {
    assert.equal(applyViewportMode(docWith(null), 'resizes-visual'), null)
  })

  it('meta 没有 content 属性：当作空，写成只有这一项', () => {
    const meta = new FakeMeta(null)
    assert.equal(applyViewportMode(docWith(meta), 'resizes-visual'), 'interactive-widget=resizes-visual')
  })
})
