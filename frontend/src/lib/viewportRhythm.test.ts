import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  BURST_IDLE_MS,
  SLOW_FRAME_MS,
  burstCrumb,
  classifyChange,
  classifyFocusTarget,
  createBurstTracker,
  dockPosition,
  rhythmEnabled,
  stepOf,
  type VpSample,
} from './viewportRhythm'
import { createDiagRuntime, type DiagFlag } from './pageDiag'
import type { ImeTargetLike } from './imeGuard'

// 视口节奏探针（#296 / P0-4）的纯逻辑：分类与 burst 聚合。浏览器里的监听器靠 e2e/diag-mode.mjs 验；
// 真机上「一步还是逐帧、缩的是哪个视口」就是读这里算出来的字段。

const vp = (ih: number, vh: number = ih, vt = 0): VpSample => ({ ih, iw: 360, vh, vt })

describe('视口变化的分类（#296）', () => {
  it('布局视口缩小了键盘那么多：layout（resizes-content，页面被挤压重排）', () => {
    assert.equal(classifyChange(vp(700), vp(400)), 'layout-shrink')
    assert.equal(classifyChange(vp(400), vp(700)), 'layout-grow')
  })

  it('布局视口没变、只有可视视口缩小：visual（resizes-visual，页面整体上抬）', () => {
    assert.equal(classifyChange(vp(700, 700), vp(700, 400, 300)), 'visual-shrink')
    assert.equal(classifyChange(vp(700, 400, 300), vp(700, 700, 0)), 'visual-grow')
  })

  it('地址栏收放这种几十 px 的变化不当成键盘：none', () => {
    assert.equal(classifyChange(vp(700), vp(650)), 'none')
    assert.equal(classifyChange(vp(700, 700), vp(700, 640)), 'none')
  })

  it('没有 visualViewport（读数 -1）：只能看布局视口', () => {
    assert.equal(classifyChange(vp(700, -1), vp(700, -1)), 'none')
    assert.equal(classifyChange(vp(700, -1), vp(400, -1)), 'layout-shrink')
  })

  it('两个视口同时缩（resizes-content 下 visualViewport 也跟着缩）：以布局视口为准', () => {
    assert.equal(classifyChange(vp(700, 700), vp(420, 420)), 'layout-shrink')
  })

  it('单步变化取两个视口里大的那个；没有可视视口的读数不参与', () => {
    assert.equal(stepOf(vp(700, 700), vp(670, 700)), 30)
    assert.equal(stepOf(vp(700, 700), vp(700, 640)), 60)
    assert.equal(stepOf(vp(700, -1), vp(660, -1)), 40)
    assert.equal(stepOf(vp(700, -1), vp(700, 100)), 0)
  })
})

describe('burst 聚合（#296）', () => {
  // 浏览器的 resize 事件在视口变完之后才触发：事件里读到的已经是新值，起点要靠探针安装时的读数（initial）。
  // 这里喂给 tracker 的每个读数都是「事件触发时」的读数，和真浏览器一致。
  it('一步到位：一个 resize（window + visualViewport 各一次）、单步 = 键盘高度，起点是事件之前的读数', () => {
    const t = createBurstTracker(BURST_IDLE_MS, vp(700))
    t.event('w', vp(400), 1000)
    t.event('v', vp(400), 1004)
    assert.equal(t.active, true)
    assert.equal(t.flushIfIdle(1004 + BURST_IDLE_MS - 1), null, '还没安静够')
    const s = t.flushIfIdle(1004 + BURST_IDLE_MS)
    assert.ok(s)
    assert.equal(s.nr, 2)
    assert.equal(s.nw, 1)
    assert.equal(s.step, 300, '一步 300 px 不能被记成 0')
    assert.equal(s.dih, -300)
    assert.equal(s.kind, 'layout-shrink', '一步到位的缩小也要被认出来，不是 none')
    assert.equal(s.ms, 4)
    assert.deepEqual(s.end, vp(400))
    assert.equal(t.active, false, '收尾后等下一个 burst')
    assert.equal(t.flushIfIdle(99999), null)
  })

  it('逐帧缩：十步，每步 30 px、相隔约 16 ms —— 事件多、单步小，一个 burst，十步一步不少', () => {
    const t = createBurstTracker(BURST_IDLE_MS, vp(700))
    let h = 700
    for (let i = 1; i <= 10; i++) {
      h -= 30
      t.event('w', vp(h), i * 16)
    }
    const s = t.flushIfIdle(10 * 16 + BURST_IDLE_MS)
    assert.ok(s)
    assert.equal(s.nr, 10)
    assert.equal(s.step, 30)
    assert.equal(s.dih, -300, '第一步也算在内')
    assert.equal(s.ms, 144)
    assert.equal(s.kind, 'layout-shrink')
  })

  it('浏览器把相邻几步合并成一次 resize：单步按实际读数算（60），净变化不丢', () => {
    const t = createBurstTracker(BURST_IDLE_MS, vp(700))
    t.event('w', vp(670), 16)
    t.event('w', vp(610), 32) // 两步合并
    t.event('w', vp(580), 48)
    const s = t.flushIfIdle(48 + BURST_IDLE_MS)
    assert.ok(s)
    assert.equal(s.nr, 3)
    assert.equal(s.step, 60)
    assert.equal(s.dih, -120)
  })

  it('只缩可视视口：window.resize 为 0，可视视口 resize + scroll（浏览器平移）', () => {
    const t = createBurstTracker(BURST_IDLE_MS, vp(700, 700, 0))
    t.event('v', vp(700, 400, 0), 10)
    t.event('s', vp(700, 400, 300), 20)
    t.event('s', vp(700, 400, 300), 40)
    const s = t.flushIfIdle(40 + BURST_IDLE_MS)
    assert.ok(s)
    assert.equal(s.nw, 0)
    assert.equal(s.nr, 1)
    assert.equal(s.ns, 2)
    assert.equal(s.step, 300)
    assert.equal(s.dih, 0)
    assert.equal(s.dvh, -300)
    assert.equal(s.kind, 'visual-shrink')
    assert.equal(s.end.vt, 300, '平移后的位移也带出来：页面上抬了多少')
  })

  it('scroll 事件不算 resize 步长（只是位移变了）', () => {
    const t = createBurstTracker(BURST_IDLE_MS, vp(700, 400, 0))
    t.event('s', vp(700, 400, 300), 5)
    const s = t.flushIfIdle(5 + BURST_IDLE_MS)
    assert.ok(s)
    assert.equal(s.nr, 0)
    assert.equal(s.ns, 1)
    assert.equal(s.step, 0)
    assert.equal(s.dvh, 0)
    assert.equal(s.kind, 'none')
  })

  it('事件间隔小于安静阈值就是同一个 burst；超过了先收尾再开新的，新的 burst 从上一个的末读数起算', () => {
    const t = createBurstTracker(BURST_IDLE_MS, vp(700))
    t.event('w', vp(600), 0)
    t.event('w', vp(500), BURST_IDLE_MS - 1)
    assert.equal(t.flushIfIdle(BURST_IDLE_MS), null, '第二个事件续上了同一个 burst')
    const first = t.flushIfIdle(BURST_IDLE_MS - 1 + BURST_IDLE_MS)
    assert.ok(first)
    assert.equal(first.nr, 2)
    assert.equal(first.step, 100)
    assert.equal(first.dih, -200)
    t.event('w', vp(700), 1000)
    const second = t.flushIfIdle(1000 + BURST_IDLE_MS)
    assert.ok(second)
    assert.equal(second.nr, 1)
    assert.equal(second.step, 200, '起点是上一个 burst 的末读数 500，不是这一个事件自己')
    assert.equal(second.dih, 200)
    assert.equal(second.kind, 'layout-grow')
  })

  it('没有 initial（探针没拿到安装时读数）：第一个事件只能当起点，之后的变化照常记', () => {
    const t = createBurstTracker()
    t.event('w', vp(400), 0)
    const first = t.flushIfIdle(BURST_IDLE_MS)
    assert.ok(first)
    assert.equal(first.step, 0)
    assert.equal(first.kind, 'none')
    t.event('w', vp(700), 1000)
    const second = t.flushIfIdle(1000 + BURST_IDLE_MS)
    assert.ok(second)
    assert.equal(second.step, 300)
    assert.equal(second.kind, 'layout-grow')
  })

  it('帧节奏：帧数、最长间隔、慢帧数；没有进行中的 burst 时忽略帧', () => {
    const t = createBurstTracker(BURST_IDLE_MS, vp(800))
    t.frame(5) // 没有 burst：忽略
    t.event('w', vp(700), 100)
    t.frame(110)
    t.frame(126)
    t.frame(126 + SLOW_FRAME_MS + 20) // 一个慢帧
    t.frame(126 + SLOW_FRAME_MS + 36)
    t.frame(126 + SLOW_FRAME_MS + 36 + SLOW_FRAME_MS) // 恰好 = 阈值：不算慢
    const s = t.flushIfIdle(100 + 5 * BURST_IDLE_MS)
    assert.ok(s)
    assert.equal(s.fr, 5)
    assert.equal(s.gmax, SLOW_FRAME_MS + 20)
    assert.equal(s.slow, 1)
  })

  it('摘要拍平成面包屑：只有 number / string，没有 NaN / undefined / null', () => {
    const t = createBurstTracker(BURST_IDLE_MS, vp(700, -1))
    t.event('w', vp(400, -1), 8)
    const s = t.flushIfIdle(8 + BURST_IDLE_MS)
    assert.ok(s)
    const crumb = burstCrumb(s)
    for (const [k, v] of Object.entries(crumb)) {
      assert.ok(typeof v === 'string' || (typeof v === 'number' && Number.isFinite(v)), `${k} = ${String(v)}`)
    }
    assert.equal(crumb.kind, 'layout-shrink')
    assert.equal(crumb.dvh, 0, '没有可视视口时 dvh 记 0，不是 NaN')
    assert.deepEqual(Object.keys(crumb).sort(), ['dih', 'dvh', 'fr', 'gmax', 'ih', 'kind', 'ms', 'nr', 'nw', 'ns', 'slow', 'step', 'vh', 'vt'].sort())
  })
})

// 假元素：只实现守卫判定用到的那几个成员
function el(over: Partial<ImeTargetLike> = {}): ImeTargetLike {
  return { tagName: 'TEXTAREA', ...over }
}

describe('焦点类别（#296）：与输入栏让位守卫同一套口径', () => {
  const inside = el({ tagName: 'TEXTAREA' })
  const dock: ImeTargetLike = { tagName: 'DIV', contains: other => other === inside || other === button }
  const button = el({ tagName: 'BUTTON' })

  it('输入栏里的任何元素 = dock（包括里面的按钮）', () => {
    assert.equal(classifyFocusTarget(inside, dock), 'dock')
    assert.equal(classifyFocusTarget(button, dock), 'dock')
  })

  it('输入栏之外会唤起软键盘的文本框 = ime-other（守卫要让位的就是它）', () => {
    assert.equal(classifyFocusTarget(el({ tagName: 'TEXTAREA' }), dock), 'ime-other')
    assert.equal(classifyFocusTarget(el({ tagName: 'INPUT', type: 'text' }), dock), 'ime-other')
    assert.equal(classifyFocusTarget(el({ tagName: 'DIV', isContentEditable: true }), dock), 'ime-other')
  })

  it('对话框里的文本框 = modal；不唤起键盘的元素 = other；没有焦点 = none', () => {
    assert.equal(classifyFocusTarget(el({ tagName: 'INPUT', type: 'text', closest: () => ({}) }), dock), 'modal')
    assert.equal(classifyFocusTarget(el({ tagName: 'INPUT', type: 'checkbox' }), dock), 'other')
    assert.equal(classifyFocusTarget(el({ tagName: 'BUTTON' }), dock), 'other')
    assert.equal(classifyFocusTarget(el({ tagName: 'TEXTAREA', readOnly: true }), dock), 'other')
    assert.equal(classifyFocusTarget(null, dock), 'none')
    assert.equal(classifyFocusTarget(undefined, dock), 'none')
  })

  it('输入栏还没渲染（dock 为 null）：不会误判成 dock', () => {
    assert.equal(classifyFocusTarget(el(), null), 'ime-other')
  })
})

describe('输入栏相对可见区域的位置（#296）', () => {
  it('贴在键盘上沿（被顶上来了）：dbot ≈ 0', () => {
    // resizes-content：布局视口缩到 400，输入栏下沿 = 400，可视视口 0..400
    assert.deepEqual(dockPosition({ bottom: 400, height: 128 }, { offsetTop: 0, height: 400 }, 400), { dh: 128, dbot: 0 })
    // resizes-visual 且输入栏自己聚焦：浏览器把可视视口平移到 300..700，输入栏下沿仍是 700
    assert.deepEqual(dockPosition({ bottom: 700, height: 128 }, { offsetTop: 300, height: 400 }, 700), { dh: 128, dbot: 0 })
  })

  it('被键盘盖住：dbot > 0（resizes-visual 下焦点在别处，输入栏留在布局视口底部）', () => {
    assert.deepEqual(dockPosition({ bottom: 700, height: 128 }, { offsetTop: 0, height: 400 }, 700), { dh: 128, dbot: 300 })
  })

  it('让位（收成 0 高度）：dh = 0', () => {
    assert.deepEqual(dockPosition({ bottom: 400, height: 0 }, { offsetTop: 0, height: 400 }, 400), { dh: 0, dbot: 0 })
  })

  it('没有可视视口就用布局视口高度；没有输入栏（别的页面）返回 null；小数取整', () => {
    assert.deepEqual(dockPosition({ bottom: 640.4, height: 127.6 }, null, 700), { dh: 128, dbot: -60 })
    assert.equal(dockPosition(null, { offsetTop: 0, height: 400 }, 400), null)
    assert.equal(dockPosition(undefined, null, 400), null)
  })
})

describe('探针开关（#296）：ime / vv / trace 任一打开才装', () => {
  const on = (...flags: DiagFlag[]) => ({ flags })
  it('默认（全关）不装；tail 系只是 #290 的怀疑对象，不带探针', () => {
    assert.equal(rhythmEnabled(on()), false)
    assert.equal(rhythmEnabled(on('tail', 'tailbar', 'tailfill')), false)
  })
  it('ime、vv、trace 各自都装', () => {
    for (const f of ['ime', 'vv', 'trace'] as const) assert.equal(rhythmEnabled(on(f)), true, f)
  })
  it('只看显式开关：触屏默认带的 ime 不算（默认的手机页面、只显式写 tail 的手机页面都不挂探针）', () => {
    const env = (search: string, coarse: boolean) =>
      createDiagRuntime({
        search,
        local: null,
        session: null,
        now: () => 1,
        perf: () => 1,
        rand: () => 'x',
        path: () => '/',
        vis: () => 'visible',
        mem: () => ({}),
        env: () => ({}),
        build: () => 'b',
        coarse: () => coarse,
      })
    const phoneDefault = env('', true)
    assert.equal(phoneDefault.on('ime'), true, '触屏默认带着 ime（行为）')
    assert.equal(phoneDefault.active, false)
    assert.equal(rhythmEnabled(phoneDefault), false, '默认的手机页面不挂探针')
    const phoneTail = env('?rm_diag=tail', true)
    assert.equal(phoneTail.on('ime'), true)
    assert.equal(rhythmEnabled(phoneTail), false, '只显式写 tail：默认的 ime 不触发探针')
    assert.equal(rhythmEnabled(env('?rm_diag=trace', true)), true, '显式写了 trace 才挂')
    assert.equal(rhythmEnabled(env('?rm_diag=ime', false)), true, '桌面显式写 ime 也挂（与以前相同）')
  })
})
