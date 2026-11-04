import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  REC_CRUMB_MAX,
  REC_EVENT_MAX,
  REC_LOAF_MAX,
  REC_RAW_VP_MAX,
  REC_RSZ_MAX,
  REC_SNAP_MAX,
  compactLoaf,
  createFrameMeter,
  createMutationMeter,
  createRecorder,
  describeEl,
  keepLongest,
  recordHeadline,
  summarizeAnimations,
  trimRecord,
  urlTail,
  type AnimLike,
  type RecContext,
  type RecEnv,
  type RecHandlers,
  type RecMeta,
  type RecordPayload,
  type RecSupport,
  type ScreenSnap,
} from './diagRecorder'
import { SETTLE_MS, type VpSample } from './viewportRhythm'
import type { Crumb } from './pageDiag'

// 卡顿录制（#296 / 用户 #3819）的纯逻辑与状态机。浏览器里的监听器、LoAF / Event Timing / MutationObserver 的真实行为靠 e2e/diag-mode.mjs 验；
// 这里用假时钟、假事件源把「录什么、不录什么、什么时候停、体积怎么收」钉死。

// ---- 假环境 ----

interface Fake {
  env: RecEnv
  /** 录制器挂上的处理函数（start 之后才有）。 */
  h: () => RecHandlers
  now: () => number
  advance(ms: number): void
  vp: VpSample
  counts: { attach: number; detach: number; screen: number }
  /** 下一次 screen() 要不要抛异常。 */
  failScreen: boolean
  failSample: boolean
  snapOverrides: Partial<ScreenSnap>
  crumbs: Crumb[]
}

const SUPPORT: RecSupport = { loaf: true, evt: true, task: true, mut: true, rsz: true, anim: true }
const META: RecMeta = { dpr: 2.75, w: 360, h: 700, cores: 8, devmem: 4, coarse: true, rm: false, vvapi: true, vis: 'visible', iw: '-' }

function emptySnap(vp: VpSample): ScreenSnap {
  return {
    nodes: 3000,
    anim: { total: 12, running: 9, infinite: 6, offscreen: 2, top: [{ n: 'pulse', sel: 'span.animate-pulse', c: 6, inf: 6, run: 6, off: 0 }] },
    confirm: 1,
    dockH: 128,
    dockBot: 0,
    susp: false,
    listSh: 9000,
    listCh: 500,
    listSt: 8500,
    listN: 2400,
    turns: 40,
    tailHid: -1,
    vp,
    focus: 'none',
  }
}

function makeFake(): Fake {
  let clock = 1000
  let handlers: RecHandlers | null = null
  let rafSeq = 0
  let timerSeq = 0
  let rafQ = new Map<number, (t: number) => void>()
  const timers = new Map<number, { at: number; cb: () => void }>()
  const f: Fake = {
    env: undefined as unknown as RecEnv,
    h: () => {
      assert.ok(handlers, '还没有挂上处理函数（没 start？）')
      return handlers
    },
    now: () => clock,
    advance(ms) {
      const end = clock + ms
      while (clock < end) {
        clock = Math.min(end, clock + 16)
        for (const [id, t] of [...timers]) {
          if (t.at <= clock) {
            timers.delete(id)
            t.cb()
          }
        }
        const q = rafQ
        rafQ = new Map()
        for (const cb of q.values()) cb(clock)
      }
    },
    vp: { ih: 700, iw: 360, vh: 700, vt: 0 },
    counts: { attach: 0, detach: 0, screen: 0 },
    failScreen: false,
    failSample: false,
    snapOverrides: {},
    crumbs: [],
  }
  f.env = {
    now: () => clock,
    wall: () => 1_700_000_000_000 + clock,
    raf: cb => {
      const id = ++rafSeq
      rafQ.set(id, cb)
      return id
    },
    caf: id => {
      rafQ.delete(id)
    },
    timeout: (cb, ms) => {
      const id = ++timerSeq
      timers.set(id, { at: clock + ms, cb })
      return id
    },
    clear: id => {
      timers.delete(id)
    },
    sample: () => {
      if (f.failSample) throw new Error('sample boom')
      return { ...f.vp }
    },
    screen: () => {
      f.counts.screen++
      if (f.failScreen) throw new Error('screen boom')
      return { ...emptySnap({ ...f.vp }), ...f.snapOverrides }
    },
    meta: () => META,
    context: (sinceT): RecContext => ({ flags: ['tail', 'ime'], build: 'index-TEST.js', path: '/feedback', crumbs: f.crumbs.filter(c => c.t >= sinceT) }),
    attach: h => {
      f.counts.attach++
      handlers = h
      return {
        detach: () => {
          f.counts.detach++
        },
        support: SUPPORT,
      }
    },
  }
  return f
}

const vpAt = (ih: number, vh: number = ih): VpSample => ({ ih, iw: 360, vh, vt: 0 })

/** 模拟键盘弹起：布局视口逐帧缩小，每帧一个 window.resize（再安静一会儿让 burst 收尾）。 */
function keyboardUp(f: Fake, from = 700, to = 400, step = 50): void {
  for (let ih = from - step; ih >= to; ih -= step) {
    f.vp = vpAt(ih)
    f.h().viewport('w')
    f.advance(16)
  }
}

function loafEntry(start: number, dur: number, scripts: { d: number; inv?: string }[] = []) {
  return {
    startTime: start,
    duration: dur,
    blockingDuration: Math.max(0, dur - 50),
    renderStart: start + dur * 0.7,
    styleAndLayoutStart: start + dur * 0.8,
    scripts: scripts.map(s => ({ duration: s.d, invokerType: 'event-listener', invoker: s.inv ?? 'BUTTON.onclick', sourceURL: 'https://h/assets/index-X.js?v=1', sourceFunctionName: 'fn', sourceCharPosition: 12345 })),
  }
}

// ---- 纯逻辑 ----

describe('元素描述（只记标签与类名，不记 id / 文字）', () => {
  it('标签小写；类名至多 3 个；动画相关的类名排在前面', () => {
    assert.equal(describeEl({ tagName: 'SPAN', className: 'inline-block h-1 w-1 rounded-full animate-pulse bg-primary' }), 'span.animate-pulse.inline-block.h-1')
    assert.equal(describeEl({ tagName: 'DIV', className: 'flex items-center gap-2 transition-all' }), 'div.transition-all.flex.items-center')
  })

  it('空 / 缺失 / SVG 的对象型 className：不抛、不乱记', () => {
    assert.equal(describeEl(null), '')
    assert.equal(describeEl(undefined), '')
    assert.equal(describeEl({ tagName: 'svg', className: { baseVal: 'x' } }), 'svg')
    assert.equal(describeEl({ tagName: 'P', className: '' }), 'p')
  })

  it('过长的类名被截断，整串不超过 80 字符', () => {
    const s = describeEl({ tagName: 'DIV', className: 'a'.repeat(100) + ' ' + 'b'.repeat(100) + ' ' + 'c'.repeat(100) })
    assert.ok(s.length <= 80, s)
    assert.ok(!s.includes('a'.repeat(29)), '单个类名只留前 28 个字符')
  })
})

describe('动画清单', () => {
  const a = (name: string, sel: string, over: Partial<AnimLike> = {}): AnimLike => ({ playState: 'running', name, iterations: Infinity, target: { sel, visible: true }, ...over })

  it('数出总数 / 在跑 / 无限循环 / 屏幕外', () => {
    const s = summarizeAnimations([
      a('pulse', 'span.animate-pulse'),
      a('pulse', 'span.animate-pulse'),
      a('spin', 'svg', { target: { sel: 'svg', visible: false } }),
      a('opacity', 'div.transition-all', { playState: 'finished', iterations: 1 }),
      a('', '', { target: null, iterations: 1 }),
    ])
    assert.equal(s.total, 5)
    assert.equal(s.running, 4)
    assert.equal(s.infinite, 3)
    assert.equal(s.offscreen, 1)
  })

  it('按「名字 + 元素」分组，个数多的在前；没有名字记 (api)；topN 封顶', () => {
    const s = summarizeAnimations(
      [a('pulse', 'span.animate-pulse'), a('pulse', 'span.animate-pulse'), a('pulse', 'span.animate-pulse'), a('spin', 'svg'), a('', 'i')],
      2,
    )
    assert.equal(s.top.length, 2)
    assert.deepEqual(s.top[0], { n: 'pulse', sel: 'span.animate-pulse', c: 3, inf: 3, run: 3, off: 0 })
    assert.equal(s.top[1].c, 1)
    assert.equal(summarizeAnimations([a('', 'i')]).top[0].n, '(api)')
  })

  it('无限循环的组排在前面：一次性过渡个数再多也不挤掉它们；组里数出在跑的与屏幕外的', () => {
    const transitions = Array.from({ length: 12 }, (_, i) => a('padding-left', `button.t${i}`, { iterations: 1 }))
    const s = summarizeAnimations([
      ...transitions,
      ...transitions,
      a('spin', 'svg.spin', { target: { sel: 'svg.spin', visible: false } }),
      a('spin', 'svg.spin', { playState: 'paused' }),
    ])
    assert.equal(s.top[0].n, 'spin')
    assert.deepEqual(s.top[0], { n: 'spin', sel: 'svg.spin', c: 2, inf: 2, run: 1, off: 1 })
    assert.equal(s.top.length, 10)
    assert.ok(s.top.slice(1).every(g => g.inf === 0))
  })

  it('同名但落在不同元素上要分开记', () => {
    const s = summarizeAnimations([a('pulse', 'span.a'), a('pulse', 'div.b')])
    assert.equal(s.top.length, 2)
  })

  it('空列表：全 0', () => {
    assert.deepEqual(summarizeAnimations([]), { total: 0, running: 0, infinite: 0, offscreen: 0, top: [] })
  })
})

describe('LoAF 压缩', () => {
  it('URL 只留文件名（去掉查询串与片段）；非 URL 原样截断', () => {
    assert.equal(urlTail('https://h/assets/index-AbC.js?v=1#x'), 'index-AbC.js')
    assert.equal(urlTail(''), '')
    assert.equal(urlTail(undefined), '')
    assert.equal(urlTail('TimerHandler:setTimeout'), 'TimerHandler:setTimeout'.slice(0, 40))
    assert.equal(urlTail('x'.repeat(100)).length, 40)
  })

  it('时间相对录制开始；渲染 / 样式布局起点相对帧起点；脚本取耗时最长的前三个', () => {
    const rec = compactLoaf(loafEntry(5000, 400, [{ d: 10 }, { d: 200, inv: 'DIV.onscroll' }, { d: 90 }, { d: 150 }]), 1000)
    assert.equal(rec.t, 4000)
    assert.equal(rec.d, 400)
    assert.equal(rec.b, 350)
    assert.equal(rec.rs, 280)
    assert.equal(rec.sl, 320)
    assert.deepEqual(
      rec.sc.map(s => s.d),
      [200, 150, 90],
    )
    assert.equal(rec.sc[0].inv, 'DIV.onscroll')
    assert.equal(rec.sc[0].u, 'index-X.js')
    assert.equal(rec.sc[0].cp, 12345)
  })

  it('invoker 是 URL 时只留文件名；缺字段按 0 / 空处理', () => {
    const rec = compactLoaf({ startTime: 10, duration: 60, scripts: [{ duration: 5, invoker: 'https://h/a/b.js?x=1' }] }, 0)
    assert.equal(rec.sc[0].inv, 'b.js')
    assert.equal(rec.sc[0].cp, -1)
    assert.equal(compactLoaf({ startTime: 0, duration: 60, scripts: [{ duration: 5, sourceCharPosition: -1 }] }, 0).sc[0].cp, -1)
    assert.equal(rec.b, 0)
    assert.equal(rec.rs, 0)
    assert.equal(rec.sl, 0)
    assert.deepEqual(compactLoaf({ startTime: 0, duration: 51 }, 0).sc, [])
  })
})

describe('只留最长的 N 个', () => {
  it('满了挤掉当前最短的；不会因为后来的更短而丢掉长的', () => {
    const list: { d: number; id: string }[] = []
    for (const [id, d] of [['a', 10], ['b', 50], ['c', 30], ['d', 40], ['e', 5], ['f', 60]] as const) keepLongest(list, { id, d }, 3)
    assert.deepEqual(list.map(x => x.id).sort(), ['b', 'd', 'f'])
  })
})

describe('帧节奏', () => {
  it('统计帧间隔：个数、最大、分位、超过 33 / 50 / 100 / 250 ms 的次数', () => {
    const m = createFrameMeter()
    let t = 0
    m.tick(t)
    for (const g of [16, 16, 16, 40, 16, 120, 16, 300, 16, 16]) m.tick((t += g))
    const s = m.stats(0)
    assert.equal(s.n, 10)
    assert.equal(s.max, 300)
    assert.equal(s.o33, 3)
    assert.equal(s.o50, 2)
    assert.equal(s.o100, 2)
    assert.equal(s.o250, 1)
    assert.equal(s.p50, 16)
    assert.equal(m.count(), 10)
  })

  it('最差的几个按时间排序、数量封顶；t 相对录制开始', () => {
    const m = createFrameMeter(2)
    m.tick(100)
    m.tick(200) // 100
    m.tick(500) // 300
    m.tick(520) // 20
    m.tick(900) // 380
    const s = m.stats(100)
    assert.deepEqual(s.worst, [
      { t: 400, g: 300 },
      { t: 800, g: 380 },
    ])
  })

  it('切到后台那种超长间隔不计入；break() 之后的第一个回调不算间隔', () => {
    const m = createFrameMeter()
    m.tick(0)
    m.tick(16)
    m.tick(16 + 60_000) // 后台
    m.tick(16 + 60_016)
    assert.equal(m.stats(0).n, 2)
    m.break()
    m.tick(100_000)
    assert.equal(m.stats(0).n, 2, 'break 后第一次回调只是重新起点')
    m.tick(100_016)
    assert.equal(m.stats(0).n, 3)
  })

  it('一次回调都没有：全 0，不抛', () => {
    const s = createFrameMeter().stats(0)
    assert.equal(s.n, 0)
    assert.equal(s.max, 0)
    assert.equal(s.p95, 0)
    assert.deepEqual(s.worst, [])
  })
})

describe('DOM 变动量', () => {
  it('按 250 ms 一桶累加；没有变动的桶不记；总量不受桶数封顶影响', () => {
    const m = createMutationMeter(250, 60)
    m.add(5, 1, 2, 1000)
    m.add(3, 0, 0, 1100) // 同一桶
    m.add(0, 0, 4, 1300) // 新桶（>= 250 ms）
    m.add(0, 0, 0, 2000) // 全 0 的桶：不记
    const r = m.result(2500, 1000)
    assert.equal(r.add, 8)
    assert.equal(r.rem, 1)
    assert.equal(r.attr, 6)
    assert.deepEqual(r.buckets, [
      { t: 0, a: 8, r: 1, c: 2, d: 11 },
      { t: 300, a: 0, r: 0, c: 4, d: 4 },
    ])
  })

  it('距桶起点 249 ms 仍是同一桶，恰好 250 ms 就换桶', () => {
    const m = createMutationMeter(250, 60)
    m.add(1, 0, 0, 0)
    m.add(1, 0, 0, 249)
    m.add(1, 0, 0, 250)
    const r = m.result(2000, 0)
    assert.deepEqual(
      r.buckets.map(b => [b.t, b.a]),
      [
        [0, 2],
        [250, 1],
      ],
    )
  })

  it('桶数超过上限时留变动最大的，输出按时间排序', () => {
    const m = createMutationMeter(100, 2)
    m.add(1, 0, 0, 0)
    m.add(9, 0, 0, 200)
    m.add(5, 0, 0, 400)
    m.add(2, 0, 0, 600)
    const r = m.result(1000, 0)
    assert.deepEqual(
      r.buckets.map(b => [b.t, b.d]),
      [
        [200, 9],
        [400, 5],
      ],
    )
    assert.equal(r.add, 17, '总量不受封顶影响')
  })
})

// ---- 体积收敛 ----

function bigPayload(): RecordPayload {
  const crumbs: Crumb[] = Array.from({ length: 80 }, (_, i) => ({ t: i, k: 'x', d: { pad: 'p'.repeat(200) } }))
  const events = Array.from({ length: 300 }, (_, i) => ({ t: i, k: i % 3 === 0 ? 'w' : 'focus', ih: 600, vh: 600, vt: 0, pad: 'e'.repeat(60) }))
  return {
    v: 1,
    build: 'b',
    flags: ['tail'],
    path: '/feedback',
    started_at: '2026-10-30T00:00:00.000Z',
    ms: 30000,
    why: 'stop',
    env: META,
    support: SUPPORT,
    inputs: 4,
    scrolls: 9,
    frames: { n: 1800, max: 800, p50: 16.7, p95: 40, o33: 90, o50: 40, o100: 12, o250: 3, worst: [{ t: 1, g: 800 }] },
    loaf: {
      n: 60,
      sum: 5000,
      max: 900,
      top: Array.from({ length: 40 }, (_, i) => ({ t: i, d: 100 + i, b: 50, rs: 70, sl: 80, sc: Array.from({ length: 3 }, () => ({ ty: 'event-listener', inv: 'BUTTON.onclick', fn: 'fn', u: 'x.js', cp: 100, d: 30, fs: 5, ps: 0 })) })),
    },
    tasks: { n: 50, sum: 4000, max: 700, top: Array.from({ length: 40 }, (_, i) => ({ t: i, d: 60 + i })) },
    evt: { n: 30, top: Array.from({ length: 30 }, (_, i) => ({ t: i, n: 'input', d: 80 + i, ip: 20, pr: 30, pd: 30 })) },
    mut: { add: 900, rem: 800, attr: 700, buckets: Array.from({ length: 60 }, (_, i) => ({ t: i * 250, a: 9, r: 8, c: 7, d: 24 })) },
    events,
    dropped: { vp: 0, rsz: 0, ev: 0 },
    snaps: [{ ...emptySnap(vpAt(700)), t: 0, why: 'start', ms: 6 }, { ...emptySnap(vpAt(400)), t: 29000, why: 'stop', ms: 7 }],
    crumbs,
    err: 0,
  }
}

describe('体积收敛', () => {
  it('没超上限：原样返回，不带 trim', () => {
    const p = bigPayload()
    const out = trimRecord(p, 10_000_000)
    assert.equal(out, p)
    assert.equal(out.trim, undefined)
  })

  it('超了就按固定次序削减到放得下；先丢面包屑与视口原始事件，写明削减了哪些；摘要字段保留', () => {
    const p = bigPayload()
    const full = JSON.stringify(p).length
    const limit = Math.floor(full * 0.8)
    const out = trimRecord(p, limit)
    assert.ok(JSON.stringify(out).length <= limit, '应放得下')
    assert.ok(out.trim && out.trim.length > 0)
    assert.equal(out.trim?.[0], 'crumbs:40', '最先削的是面包屑')
    assert.ok(!out.trim?.includes('events:60'), '这点削减量用不着动事件')
    assert.deepEqual(out.frames, p.frames)
    assert.equal(out.loaf.n, 60)
    assert.equal(out.tasks.n, 50)
    assert.equal(p.crumbs.length, 80, '不改输入')
    assert.equal(out.snaps.length, 2)
  })

  it('极端：上限小到怎么削都放不下，也只是走完所有步骤、不死循环，且摘要仍在', () => {
    const p = bigPayload()
    const out = trimRecord(p, 500)
    assert.ok(out.trim && out.trim.length >= 10)
    assert.deepEqual(out.frames, p.frames)
    assert.equal(out.loaf.max, 900)
    assert.equal(out.crumbs.length, 0)
    assert.ok(out.events.length <= 20)
  })

  it('视口原始事件先于其它事件被削', () => {
    const p = bigPayload()
    const out = trimRecord(p, Math.floor(JSON.stringify(p).length * 0.6))
    const raw = out.events.filter(e => e.k === 'w').length
    const focus = out.events.filter(e => e.k === 'focus').length
    assert.ok(raw < p.events.filter(e => e.k === 'w').length, '视口原始事件被削')
    assert.ok(focus >= Math.min(60, p.events.filter(e => e.k === 'focus').length) || out.trim?.includes('events:60'), 'focus 事件在 events:60 之前不动')
  })
})

// ---- 录制状态机 ----

describe('录制状态机（假环境）', () => {
  it('没点开始之前什么都不挂；开始只挂一次，重复开始返回 false', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    assert.equal(f.counts.attach, 0)
    assert.equal(rec.phase, 'idle')
    assert.equal(rec.start(), true)
    assert.equal(rec.phase, 'recording')
    assert.equal(f.counts.attach, 1)
    assert.equal(rec.start(), false)
    assert.equal(f.counts.attach, 1)
    rec.cancel()
  })

  it('键盘弹起：视口原始事件 + 一条 burst 摘要 + 稳定后的屏幕快照 + 帧节奏', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    rec.start()
    f.advance(200)
    keyboardUp(f, 700, 400, 50) // 6 次 window.resize
    f.advance(1200)
    const p = rec.stop()
    assert.ok(p)
    const raw = p.events.filter(e => e.k === 'w')
    assert.equal(raw.length, 6)
    assert.equal(raw[0].ih, 650)
    const bursts = p.events.filter(e => e.k === 'burst')
    assert.equal(bursts.length, 1)
    assert.equal(bursts[0].nr, 6)
    assert.equal(bursts[0].kind, 'layout-shrink')
    assert.equal(bursts[0].dih, -300)
    assert.equal(bursts[0].step, 50)
    assert.deepEqual(
      p.snaps.map(s => s.why),
      ['start', 'settle', 'stop'],
    )
    assert.ok(p.frames.n > 60, `帧间隔应有记录: ${p.frames.n}`)
    assert.equal(p.why, 'stop')
    assert.equal(p.flags.join(','), 'tail,ime')
    assert.equal(p.build, 'index-TEST.js')
    assert.equal(p.env.coarse, true)
    assert.deepEqual(p.support, SUPPORT)
    assert.equal(p.v, 1)
    assert.ok(p.ms >= 1400)
  })

  it('停止时还在进行的 burst 也要收尾，不丢', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    rec.start()
    f.vp = vpAt(500)
    f.h().viewport('w')
    f.advance(16)
    const p = rec.stop()
    assert.equal(p?.events.filter(e => e.k === 'burst').length, 1)
  })

  it('焦点事件：记类别 / 标签 / 是否在确认卡里 / 是否可编辑；稳定 900 ms 后拍一份快照（连续变化只拍最后一次）', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    rec.start()
    f.advance(100)
    f.h().focus({ cls: 'ime-other', tag: 'textarea', card: true, ed: true })
    f.advance(100)
    f.h().blur()
    f.h().focus({ cls: 'dock', tag: 'textarea', card: false, ed: true })
    f.advance(SETTLE_MS + 200)
    const p = rec.stop()
    assert.ok(p)
    const focus = p.events.filter(e => e.k === 'focus')
    assert.equal(focus.length, 2)
    assert.deepEqual({ cls: focus[0].cls, tag: focus[0].tag, card: focus[0].card, ed: focus[0].ed }, { cls: 'ime-other', tag: 'textarea', card: true, ed: true })
    assert.equal(focus[1].cls, 'dock')
    assert.equal(p.events.filter(e => e.k === 'blur').length, 1)
    assert.equal(p.snaps.filter(s => s.why === 'settle').length, 1, '连续的 focus / blur 只拍最后一次')
  })

  it('只有一次焦点变化（没有 blur）：稳定 900 ms 后同样拍一份快照', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    rec.start()
    f.h().focus({ cls: 'dock', tag: 'textarea', card: false, ed: true })
    f.advance(SETTLE_MS - 100)
    assert.equal(f.counts.screen, 1, '还没到稳定时间：只有开始时那一份')
    f.advance(300)
    assert.equal(f.counts.screen, 2)
    assert.equal(rec.stop()?.snaps.map(s => s.why).join(), 'start,settle,stop')
  })

  it('LoAF / 长任务 / 慢交互：累计个数、总和、最大；明细只留最长的若干个并按时间排序', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    rec.start()
    const t0 = f.now()
    for (let i = 0; i < REC_LOAF_MAX + 20; i++) f.h().loaf(loafEntry(t0 + 100 + i * 10, 60 + i, [{ d: 20 + i }]))
    for (let i = 0; i < 5; i++) f.h().longtask({ startTime: t0 + 50 + i * 100, duration: 80 + i * 10 })
    f.h().evt({ name: 'input', startTime: t0 + 500, duration: 160, processingStart: t0 + 580, processingEnd: t0 + 600 })
    const p = rec.stop()
    assert.ok(p)
    assert.equal(p.loaf.n, REC_LOAF_MAX + 20)
    assert.equal(p.loaf.top.length, REC_LOAF_MAX)
    assert.equal(p.loaf.max, 60 + REC_LOAF_MAX + 19)
    assert.ok(p.loaf.top.every(l => l.d >= 60 + 20), '留下的是最长的那些')
    assert.deepEqual(
      p.loaf.top.map(l => l.t),
      [...p.loaf.top.map(l => l.t)].sort((a, b) => a - b),
    )
    assert.equal(p.tasks.n, 5)
    assert.equal(p.tasks.max, 120)
    assert.equal(p.tasks.sum, 80 + 90 + 100 + 110 + 120)
    assert.deepEqual(p.evt.top, [{ t: 500, n: 'input', d: 160, ip: 80, pr: 20, pd: 60 }])
  })

  it('结束在录制开始之前的 LoAF / 长任务 / 慢交互不算这次录制；跨过开始时刻的算', () => {
    const f = makeFake()
    f.advance(5000)
    const rec = createRecorder(f.env)
    rec.start()
    const t0 = f.now()
    f.h().loaf(loafEntry(t0 - 900, 400)) // 结束于 t0 - 500
    f.h().loaf(loafEntry(t0 - 100, 300)) // 跨过开始时刻：结束于 t0 + 200
    f.h().longtask({ startTime: t0 - 300, duration: 100 })
    f.h().longtask({ startTime: t0 - 50, duration: 100 })
    f.h().evt({ name: 'click', startTime: t0 - 400, duration: 80 })
    f.h().evt({ name: 'click', startTime: t0 - 10, duration: 80 })
    const p = rec.stop()
    assert.ok(p)
    assert.equal(p.loaf.n, 1)
    assert.equal(p.loaf.top[0].t, -100)
    assert.equal(p.tasks.n, 1)
    assert.equal(p.evt.n, 1)
  })

  it('视口原始事件、尺寸变化与其它事件各有上限：超出的只计数；尺寸变化再多也挤不掉 burst 与焦点', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    rec.start()
    for (let i = 0; i < REC_RAW_VP_MAX + 30; i++) {
      f.vp = vpAt(700 - (i % 100))
      f.h().viewport('v')
    }
    for (let i = 0; i < REC_RSZ_MAX + 7; i++) f.h().resize(i % 2 === 0 ? 'dock' : 'list', 360, 100 + i)
    for (let i = 0; i < REC_EVENT_MAX + 5; i++) f.h().focus({ cls: 'dock', tag: 'textarea', card: false, ed: true })
    const p = rec.stop() // 停止时还在进行的 burst 要收尾：它与 focus 同属「其它事件」，此时已满，只计数
    assert.ok(p)
    assert.equal(p.events.filter(e => e.k === 'v').length, REC_RAW_VP_MAX)
    assert.equal(p.dropped.vp, 30)
    assert.equal(p.events.filter(e => e.k === 'rsz').length, REC_RSZ_MAX)
    assert.equal(p.dropped.rsz, 7)
    assert.equal(p.events.filter(e => e.k === 'focus').length, REC_EVENT_MAX)
    assert.equal(p.dropped.ev, 5 + 1, '多出来的 5 个 focus + 停止时收尾的那条 burst')
  })

  it('尺寸变化占满自己的额度之后，burst 摘要与焦点事件照常记录', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    rec.start()
    for (let i = 0; i < REC_RSZ_MAX * 3; i++) f.h().resize('list', 360, 400 + i)
    f.vp = vpAt(500)
    f.h().viewport('w')
    f.advance(400)
    f.h().focus({ cls: 'dock', tag: 'textarea', card: false, ed: true })
    const p = rec.stop()
    assert.ok(p)
    assert.equal(p.events.filter(e => e.k === 'burst').length, 1)
    assert.equal(p.events.filter(e => e.k === 'focus').length, 1)
    assert.equal(p.dropped.ev, 0)
  })

  it('输入栏让位：状态变化才记；快照里已经是让位状态时同样的状态不重复记', () => {
    const f = makeFake()
    f.snapOverrides = { susp: true }
    const rec = createRecorder(f.env)
    rec.start() // 开始快照读到 susp = true
    f.h().suspend(true)
    f.h().suspend(false)
    f.h().suspend(false)
    f.h().suspend(true)
    const p = rec.stop()
    assert.deepEqual(
      p?.events.filter(e => e.k === 'susp').map(e => e.on),
      [false, true],
    )
  })

  it('输入与滚动只数个数，不记内容', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    rec.start()
    for (let i = 0; i < 7; i++) f.h().input()
    for (let i = 0; i < 3; i++) f.h().scroll()
    const p = rec.stop()
    assert.equal(p?.inputs, 7)
    assert.equal(p?.scrolls, 3)
    const text = JSON.stringify(p)
    assert.ok(!/"text"|"value"|"content"/.test(text), '报告里不该有任何文字内容字段')
  })

  it('面包屑：只取录制开始之后的、去掉滚动、至多 80 条', () => {
    const f = makeFake()
    f.crumbs = [{ t: 10, k: 'old' }]
    const rec = createRecorder(f.env)
    rec.start()
    const t0 = f.now()
    for (let i = 0; i < 100; i++) f.crumbs.push({ t: t0 + i, k: i % 2 === 0 ? 'scroll' : 'vp:burst' })
    const p = rec.stop()
    assert.ok(p)
    assert.ok(p.crumbs.every(c => c.k !== 'scroll' && c.t >= t0))
    assert.ok(p.crumbs.length <= REC_CRUMB_MAX)
    assert.equal(p.crumbs.length, 50)
  })

  it('到时间自动停止：phase 变 ready、摘掉监听器、不自动上报；之后来的事件不再进报告', () => {
    const f = makeFake()
    const rec = createRecorder(f.env, { maxMs: 1000 })
    let changes = 0
    rec.onChange(() => changes++)
    rec.start()
    const h = f.h()
    f.advance(1100)
    assert.equal(rec.phase, 'ready')
    assert.equal(f.counts.detach, 1)
    const p = rec.payload()
    assert.ok(p)
    assert.equal(p.why, 'auto')
    assert.ok(p.ms >= 1000 && p.ms <= 1100)
    const before = JSON.stringify(p)
    const st = rec.status()
    h.loaf(loafEntry(f.now(), 200))
    h.longtask({ startTime: f.now(), duration: 90 })
    h.focus({ cls: 'dock', tag: 'textarea', card: false, ed: true })
    h.viewport('w')
    h.input()
    f.advance(2000)
    assert.equal(JSON.stringify(rec.payload()), before, '停止后的事件不改报告')
    assert.deepEqual(rec.status(), st, '停止后的事件连内部计数都不该动（计数 / 事件数 / 帧数）')
    assert.equal(changes, 2, 'start + auto-stop 各一次')
  })

  it('stop / cancel / dismiss / 重新开始', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    assert.equal(rec.stop(), null, '没在录制时 stop 返回 null')
    assert.equal(rec.payload(), null)

    rec.start()
    f.h().focus({ cls: 'dock', tag: 'textarea', card: false, ed: true })
    rec.cancel()
    assert.equal(rec.phase, 'idle')
    assert.equal(f.counts.detach, 1)
    assert.equal(rec.payload(), null)
    assert.equal(rec.stop(), null)

    rec.start()
    const p1 = rec.stop()
    assert.ok(p1)
    assert.equal(rec.phase, 'ready')
    assert.equal(rec.payload(), p1)
    assert.equal(rec.stop(), null, '已停止不能再停')
    rec.dismiss()
    assert.equal(rec.phase, 'idle')
    assert.equal(rec.payload(), null)
    rec.dismiss() // idle 时 dismiss 无事发生

    rec.start()
    f.h().focus({ cls: 'dock', tag: 'textarea', card: false, ed: true })
    rec.stop()
    rec.start() // ready 状态下重新开始：旧数据清掉
    const p3 = rec.stop()
    assert.equal(p3?.events.filter(e => e.k === 'focus').length, 0)
  })

  it('录制器自己出错不波及页面：屏幕快照抛异常照样开始 / 停止，错误计数；处理函数里抛异常被吞掉', () => {
    const f = makeFake()
    f.failScreen = true
    const rec = createRecorder(f.env)
    assert.equal(rec.start(), true)
    f.failSample = true
    assert.doesNotThrow(() => f.h().viewport('w'))
    f.failSample = false
    const p = rec.stop()
    assert.ok(p)
    assert.ok(p.err >= 2, `应记下异常次数: ${p.err}`)
    assert.equal(p.snaps.length, 0)
  })

  it('挂监听器失败：回到 idle，返回 false，不留残余', () => {
    const f = makeFake()
    const env: RecEnv = {
      ...f.env,
      attach: () => {
        throw new Error('no api')
      },
    }
    const rec = createRecorder(env)
    assert.equal(rec.start(), false)
    assert.equal(rec.phase, 'idle')
    assert.equal(rec.start(), false, '可以再试')
  })

  it('每份屏幕快照记下拍它自己花了多久（录制器自身的开销，分析时据此扣除）', () => {
    const f = makeFake()
    const screen = f.env.screen
    f.env.screen = () => {
      const s = screen()
      f.advance(32) // 假装这一份拍了 32 ms（假时钟按 16 ms 一步走）
      return s
    }
    const rec = createRecorder(f.env)
    rec.start()
    const p = rec.stop()
    assert.ok(p)
    assert.deepEqual(
      p.snaps.map(s => s.ms),
      [32, 32],
    )
  })

  it('屏幕快照有数量上限，最后一个位置留给「结束」', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    rec.start()
    for (let i = 0; i < REC_SNAP_MAX + 5; i++) {
      f.h().blur()
      f.advance(SETTLE_MS + 50)
    }
    const p = rec.stop()
    assert.ok(p)
    assert.equal(p.snaps.length, REC_SNAP_MAX)
    assert.equal(p.snaps[p.snaps.length - 1].why, 'stop')
  })

  it('status：录制中给出已录时长与计数；ready 时是总时长；idle 全 0', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    assert.deepEqual(rec.status(), { phase: 'idle', elapsedMs: 0, events: 0, loaf: 0, frames: 0 })
    rec.start()
    f.advance(480)
    f.h().focus({ cls: 'dock', tag: 'textarea', card: false, ed: true })
    f.h().loaf(loafEntry(f.now(), 90))
    const s = rec.status()
    assert.equal(s.phase, 'recording')
    assert.ok(s.elapsedMs >= 480 && s.elapsedMs < 600)
    assert.equal(s.events, 1)
    assert.equal(s.loaf, 1)
    assert.ok(s.frames > 20)
    rec.stop()
    const done = rec.status()
    assert.equal(done.phase, 'ready')
    assert.equal(done.elapsedMs, rec.payload()?.ms)
  })

  it('onChange：开始 / 结束 / 取消 / 收起各通知一次；取消订阅后不再通知；订阅者抛异常不影响录制', () => {
    const f = makeFake()
    const rec = createRecorder(f.env)
    let n = 0
    const off = rec.onChange(() => n++)
    rec.onChange(() => {
      throw new Error('bad subscriber')
    })
    rec.start()
    rec.stop()
    rec.dismiss()
    rec.start()
    rec.cancel()
    assert.equal(n, 5)
    off()
    rec.start()
    assert.equal(n, 5)
    assert.equal(rec.phase, 'recording')
    rec.cancel()
  })

  it('报告体积超限时由 trimRecord 收敛，并写明削减了什么', () => {
    const f = makeFake()
    const rec = createRecorder(f.env, { maxBytes: 3000 })
    rec.start()
    for (let i = 0; i < 40; i++) f.h().loaf(loafEntry(f.now() + i, 100 + i, [{ d: 30 }, { d: 20 }]))
    const p = rec.stop()
    assert.ok(p)
    assert.ok(p.trim && p.trim.length > 0)
    assert.equal(p.loaf.n, 40, '累计数不因削减而变')
  })
})

describe('一句话摘要', () => {
  it('包含时长、最长帧间隔、长帧与动画数；浏览器没有 LoAF 时如实写出', () => {
    const p = bigPayload()
    const s = recordHeadline(p)
    assert.match(s, /录了 30 秒/)
    assert.match(s, /帧间隔最长 800 ms（超过 50 ms 的 40 次）/)
    assert.match(s, /长帧 60 个、最长 900 ms/)
    assert.match(s, /9 个动画在跑/)
    const none = recordHeadline({ ...p, support: { ...p.support, loaf: false } })
    assert.match(none, /此浏览器不提供长帧明细/)
  })
})
