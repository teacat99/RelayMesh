import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { JANK_MUT_DESC_MAX } from './jank'
import {
  JANK_MUT_COLLAPSE,
  JANK_MUT_PER_BATCH,
  JANK_NOTIFY_MS,
  createJankRecorder,
  describeMutations,
  entryToShift,
  installJankRecorder,
  type DomNodeLike,
  type JankHost,
  type LayoutShiftLike,
  type MutationLike,
  type RectLike,
} from './jankRecorder'
import type { DiagFlag, DiagRuntime } from './pageDiag'

// 页面抖动取证（#305）的采集端：用假的浏览器接口验证「版面偏移条目 → 收集器」的转换与采集器的生命周期。
// 真浏览器里的监听器靠 e2e/diag-mode.mjs 验。

const node = (tag: string, cls: string, testid?: string, parent?: DomNodeLike): DomNodeLike => ({
  tagName: tag,
  className: cls,
  nodeType: 1,
  parentElement: parent ?? null,
  getAttribute: (n: string) => (n === 'data-testid' ? (testid ?? null) : null),
})
const text = (): DomNodeLike => ({ nodeType: 3 })
const rect = (x: number, y: number, w: number, h: number): RectLike => ({ x, y, width: w, height: h })
const entry = (t: number, v: number, srcs: Array<[DomNodeLike | null, RectLike, RectLike]>, input = false): LayoutShiftLike => ({
  startTime: t,
  value: v,
  hadRecentInput: input,
  sources: srcs.map(([n, p, c]) => ({ node: n, previousRect: p, currentRect: c })),
})
const rec = (added: DomNodeLike[], removed: DomNodeLike[] = [], target: DomNodeLike | null = null, type = 'childList'): MutationLike => ({
  type,
  target,
  addedNodes: added,
  removedNodes: removed,
})

interface FakeState {
  shiftCb: ((e: readonly LayoutShiftLike[]) => void) | null
  domCb: ((r: readonly MutationLike[]) => void) | null
  timers: Array<{ id: number; cb: () => void; ms: number }>
  cleared: number[]
  scrollCalls: number
  now: number
  detaches: number
  shiftAttaches: number
  domAttaches: number
}

function fakeHost(over: Partial<JankHost> = {}): { host: JankHost; st: FakeState } {
  const st: FakeState = { shiftCb: null, domCb: null, timers: [], cleared: [], scrollCalls: 0, now: 1000, detaches: 0, shiftAttaches: 0, domAttaches: 0 }
  let seq = 0
  const host: JankHost = {
    now: () => st.now,
    supported: () => true,
    observeShifts: cb => {
      st.shiftAttaches++
      st.shiftCb = cb
      return () => {
        st.shiftCb = null
        st.detaches++
      }
    },
    observeDom: cb => {
      st.domAttaches++
      st.domCb = cb
      return () => {
        st.domCb = null
        st.detaches++
      }
    },
    scroll: () => {
      st.scrollCalls++
      return { st: 10, sh: 100, ch: 50 }
    },
    env: () => ({ w: 1000, h: 800, dpr: 1 }),
    timeout: (cb, ms) => {
      const id = ++seq
      st.timers.push({ id, cb, ms })
      return id
    },
    clear: id => {
      st.cleared.push(id as number)
      st.timers = st.timers.filter(t => t.id !== id)
    },
    ...over,
  }
  return { host, st }
}

describe('entryToShift：浏览器的一条 layout-shift → 收集器的输入', () => {
  it('分数、时刻、输入标记、矩形与滚动状态原样带过去；元素用「标签.类名 @testid / ^祖先testid」描述', () => {
    const dock = node('div', 'dock', 'feedback-dock')
    const chip = node('button', 'chip rounded', undefined, dock)
    const out = entryToShift(entry(1234.5, 0.0421, [[chip, rect(0, 10, 100, 20), rect(0, 40, 100, 20)]], true), { st: 1, sh: 2, ch: 3 })
    assert.equal(out.t, 1234.5)
    assert.equal(out.v, 0.0421)
    assert.equal(out.input, true)
    assert.deepEqual(out.sc, { st: 1, sh: 2, ch: 3 })
    assert.deepEqual(out.src, [{ d: 'button.chip.rounded ^feedback-dock', prev: [0, 10, 100, 20], cur: [0, 40, 100, 20] }])
  })

  it('元素已被摘掉（node 为 null）写「(已移除)」；描述不出来写「(未知元素)」；没有 sources 就是空列表', () => {
    const out = entryToShift(entry(1, 0.01, [[null, rect(0, 0, 1, 1), rect(0, 5, 1, 1)], [{} as DomNodeLike, rect(0, 0, 1, 1), rect(0, 5, 1, 1)]]), null)
    assert.deepEqual(
      out.src.map(s => s.d),
      ['(已移除)', '(未知元素)'],
    )
    assert.equal(out.sc, null)
    assert.equal(out.input, false)
    assert.deepEqual(entryToShift({ startTime: 1, value: 0.01, hadRecentInput: false }, null).src, [])
  })

  it('hadRecentInput 不是严格的 true 就不算输入（浏览器没给这个字段时）', () => {
    assert.equal(entryToShift({ startTime: 1, value: 0.01 } as unknown as LayoutShiftLike, null).input, false)
  })
})

describe('describeMutations：一批 DOM 变动 → 「+描述 / -描述」', () => {
  it('只看 childList 里的元素节点：文字节点、属性变化都不记', () => {
    const a = node('div', 'card', 'sidebar-card')
    assert.deepEqual(describeMutations([rec([a, text()]), rec([node('x', '')], [], null, 'attributes'), rec([], [text()])]), ['+div.card @sidebar-card'])
  })

  it('增删各用 + / -；一条记录里增删的元素超过 JANK_MUT_COLLAPSE 个就合成「+N× 容器」', () => {
    const box = node('section', 'list', 'pv-column')
    const added = Array.from({ length: JANK_MUT_COLLAPSE + 2 }, (_, i) => node('div', `row${i}`))
    const out = describeMutations([rec(added, [node('p', 'old')], box)])
    assert.deepEqual(out, [`+${JANK_MUT_COLLAPSE + 2}× section.list @pv-column`, '-p.old'])
    // 容器没给 / 描述不出来：写「(容器)」
    assert.deepEqual(describeMutations([rec(added, [], null)]), [`+${JANK_MUT_COLLAPSE + 2}× (容器)`])
    // 刚好 JANK_MUT_COLLAPSE 个：逐个写
    assert.equal(describeMutations([rec(added.slice(0, JANK_MUT_COLLAPSE), [], box)]).length, JANK_MUT_COLLAPSE)
  })

  it('一次回调最多 JANK_MUT_PER_BATCH 条（超出的不再处理）；每条描述不超过 JANK_MUT_DESC_MAX', () => {
    const many = Array.from({ length: 50 }, (_, i) => rec([node('div', `c${i}`)]))
    assert.equal(describeMutations(many).length, JANK_MUT_PER_BATCH)
    assert.equal(describeMutations(many, 3).length, 3)
    const long = describeMutations([rec([node('div', 'a'.repeat(100) + ' ' + 'b'.repeat(100), 't'.repeat(100))])])
    assert.ok(long[0].length <= JANK_MUT_DESC_MAX)
  })

  it('空输入返回空数组', () => {
    assert.deepEqual(describeMutations([]), [])
  })
})

describe('createJankRecorder：采集器的生命周期', () => {
  it('浏览器不支持版面偏移：start 返回 false，什么监听器都不挂，报告写明 ok = false', () => {
    const { host, st } = fakeHost({ supported: () => false })
    const r = createJankRecorder(host)
    assert.equal(r.supported, false)
    assert.equal(r.start(), false)
    assert.equal(r.running, false)
    assert.equal(st.shiftAttaches + st.domAttaches, 0)
    const rep = r.report()
    assert.equal(rep.ok, false)
    assert.equal(rep.count, 0)
  })

  it('版面偏移监听挂不上（返回 null）：start 返回 false，也不去挂 DOM 监听', () => {
    const { host, st } = fakeHost({ observeShifts: () => null })
    const r = createJankRecorder(host)
    assert.equal(r.start(), false)
    assert.equal(r.running, false)
    assert.equal(st.domAttaches, 0)
  })

  it('DOM 监听挂不上不影响采集（只是没有「同时增删」）', () => {
    const { host, st } = fakeHost({ observeDom: () => null })
    const r = createJankRecorder(host)
    assert.equal(r.start(), true)
    st.shiftCb?.([entry(1000, 0.03, [[node('div', 'a'), rect(0, 0, 10, 10), rect(0, 5, 10, 10)]])])
    assert.equal(r.stats().count, 1)
    assert.equal(r.report().shifts[0].mut, undefined)
  })

  it('start 可重复调用：只挂一次监听器；stop 把两个监听器都摘掉、清掉未触发的定时器', () => {
    const { host, st } = fakeHost()
    const r = createJankRecorder(host)
    r.onChange(() => undefined)
    assert.equal(r.start(), true)
    assert.equal(r.start(), true)
    assert.equal(st.shiftAttaches, 1)
    assert.equal(st.domAttaches, 1)
    assert.equal(r.running, true)
    st.shiftCb?.([entry(1000, 0.03, [[node('div', 'a'), rect(0, 0, 10, 10), rect(0, 5, 10, 10)]])])
    assert.equal(st.timers.length, 1)
    r.stop()
    assert.equal(r.running, false)
    assert.equal(st.detaches, 2)
    assert.equal(st.shiftCb, null)
    assert.equal(st.domCb, null)
    assert.equal(st.timers.length, 0, '未触发的通知定时器被清掉')
    assert.equal(r.report().ok, false, '停了就不是采集中')
    assert.equal(r.report().count, 1, '停了数字还在')
  })

  it('一批偏移：滚动状态只量一次、写进每条明细；数字与贡献榜更新；报告 ok = true 带视口', () => {
    const { host, st } = fakeHost()
    const r = createJankRecorder(host)
    r.start()
    const strip = node('div', 'strip', 'task-strip')
    const card = node('div', 'card', 'sidebar-card')
    st.now = 2000
    st.shiftCb?.([
      entry(1000, 0.02, [[strip, rect(0, 0, 1000, 30), rect(0, 30, 1000, 30)]]),
      entry(1100, 0.04, [[card, rect(0, 100, 200, 100), rect(0, 272, 200, 100)]]),
    ])
    assert.equal(st.scrollCalls, 1, '一批只量一次滚动状态')
    const s = r.stats()
    assert.equal(s.count, 2)
    assert.equal(s.total, 0.06)
    const rep = r.report()
    assert.equal(rep.ok, true)
    assert.equal(rep.at, 2000)
    assert.deepEqual(rep.vp, { w: 1000, h: 800, dpr: 1 })
    assert.deepEqual(rep.shifts[0].sc, { st: 10, sh: 100, ch: 50 })
    assert.equal(r.top(1)[0].d, 'div.card @sidebar-card')
    assert.equal(rep.culprits.length, 2)
  })

  it('DOM 增删先于偏移到达：附在偏移的明细里；路由切换让明细写明「离切换过了多久」', () => {
    const { host, st } = fakeHost()
    const r = createJankRecorder(host)
    r.start()
    st.now = 500
    r.route('/s/x')
    st.now = 960
    st.domCb?.([rec([node('div', 'banner', 'late-banner')])])
    st.shiftCb?.([entry(1000, 0.05, [[node('div', 'content'), rect(0, 0, 500, 500), rect(0, 60, 500, 500)]])])
    const sh = r.report().shifts[0]
    assert.deepEqual(sh.mut, ['+div.banner @late-banner'])
    assert.equal(sh.p, '/s/x')
    assert.equal(sh.rs, 500)
  })

  it('没有可记的 DOM 增删（只有文字节点）就不写进收集器', () => {
    const { host, st } = fakeHost()
    const r = createJankRecorder(host)
    r.start()
    st.domCb?.([rec([text()])])
    st.shiftCb?.([entry(1000, 0.05, [[node('div', 'c'), rect(0, 0, 5, 5), rect(0, 5, 5, 5)]])])
    assert.equal(r.report().shifts[0].mut, undefined)
  })

  it('reset 清零重记（不停止采集）并通知界面', () => {
    const { host, st } = fakeHost()
    const r = createJankRecorder(host)
    let calls = 0
    r.onChange(() => calls++)
    r.start()
    st.shiftCb?.([entry(1000, 0.05, [[node('div', 'c'), rect(0, 0, 5, 5), rect(0, 5, 5, 5)]])])
    assert.equal(r.stats().count, 1)
    r.reset()
    assert.equal(r.stats().count, 0)
    assert.equal(r.running, true)
    assert.equal(st.shiftCb !== null, true)
    // reset 也要通知（界面上的数字回到 0）；上一个定时器还没触发，不重复排
    assert.equal(st.timers.length, 1)
    st.timers[0].cb()
    assert.equal(calls, 1)
  })

  it('onChange 节流：一段时间里不管来多少批偏移，只排一个 JANK_NOTIFY_MS 的定时器；触发后再来才再排', () => {
    const { host, st } = fakeHost()
    const r = createJankRecorder(host)
    let calls = 0
    r.onChange(() => calls++)
    r.start()
    const e = entry(1000, 0.01, [[node('div', 'c'), rect(0, 0, 5, 5), rect(0, 5, 5, 5)]])
    for (let i = 0; i < 5; i++) st.shiftCb?.([e])
    assert.equal(st.timers.length, 1)
    assert.equal(st.timers[0].ms, JANK_NOTIFY_MS)
    st.timers[0].cb()
    assert.equal(calls, 1)
    assert.equal(st.timers.length, 1, 'cb 不会自己从假的定时器列表里消失，这里只验证已触发过一次')
    st.timers = []
    st.shiftCb?.([e])
    assert.equal(st.timers.length, 1, '触发之后再来新的偏移才再排')
  })

  it('没有订阅者时不排定时器；取消订阅后不再被通知；一个订阅者抛错不影响其余', () => {
    const { host, st } = fakeHost()
    const r = createJankRecorder(host)
    r.start()
    const e = entry(1000, 0.01, [[node('div', 'c'), rect(0, 0, 5, 5), rect(0, 5, 5, 5)]])
    st.shiftCb?.([e])
    assert.equal(st.timers.length, 0, '没有订阅者就不排')
    const got: string[] = []
    const off1 = r.onChange(() => {
      throw new Error('boom')
    })
    const off2 = r.onChange(() => got.push('b'))
    st.shiftCb?.([e])
    st.timers[0].cb()
    assert.deepEqual(got, ['b'])
    off1()
    off2()
    st.timers = []
    st.shiftCb?.([e])
    assert.equal(st.timers.length, 0, '都取消订阅了')
  })
})

describe('installJankRecorder：只在开关 jank 打开时才起作用', () => {
  function fakeRt(flags: DiagFlag[]): { rt: DiagRuntime; extras: Array<{ name: string; provider: unknown }> } {
    const extras: Array<{ name: string; provider: unknown }> = []
    const rt = {
      flags,
      setExtra: (name: string, provider: unknown) => {
        extras.push({ name, provider })
      },
    } as unknown as DiagRuntime
    return { rt, extras }
  }

  it('没开 jank：什么都不做（不登记附件、不挂监听器）', () => {
    const { host, st } = fakeHost()
    const { rt, extras } = fakeRt(['trace'])
    assert.equal(installJankRecorder(rt, createJankRecorder(host)), false)
    assert.equal(extras.length, 0)
    assert.equal(st.shiftAttaches, 0)
  })

  it('开了 jank：登记「jank」附件（每次现取报告）并开始采集', () => {
    const { host, st } = fakeHost()
    const { rt, extras } = fakeRt(['trace', 'jank'])
    const r = createJankRecorder(host)
    assert.equal(installJankRecorder(rt, r), true)
    assert.equal(st.shiftAttaches, 1)
    assert.equal(extras.length, 1)
    assert.equal(extras[0].name, 'jank')
    const provider = extras[0].provider as () => { count: number; ok: boolean }
    assert.equal(provider().count, 0)
    st.shiftCb?.([entry(1000, 0.03, [[node('div', 'a'), rect(0, 0, 10, 10), rect(0, 5, 10, 10)]])])
    assert.equal(provider().count, 1, '附件每次现取')
    assert.equal(provider().ok, true)
  })

  it('开了 jank 但浏览器不支持：返回 false，附件仍登记（报告里写明 ok = false，数字全是 0 不代表页面稳）', () => {
    const { host } = fakeHost({ supported: () => false })
    const { rt, extras } = fakeRt(['jank'])
    assert.equal(installJankRecorder(rt, createJankRecorder(host)), false)
    assert.equal(extras.length, 1)
    assert.equal((extras[0].provider as () => { ok: boolean })().ok, false)
  })
})
