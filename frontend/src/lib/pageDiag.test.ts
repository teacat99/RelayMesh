import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  ALL_FLAGS,
  CRASH_CONTEXT_BYTES,
  CRUMB_MAX,
  DEFAULT_FLAGS,
  DIAG_FLAGS,
  DIAG_STORAGE_KEY,
  PENDING_MAX,
  REPORT_MAX_BYTES,
  STALE_OTHER_TAB_MS,
  TOUCH_DEFAULT_FLAGS,
  TOUCH_EXTRA_FLAGS,
  applyDiagSelection,
  buildReport,
  byteLength,
  createCrashContext,
  createDiagRuntime,
  defaultFlagsFor,
  flagOn,
  parseDiagFlags,
  pushCrumb,
  resolveDiagFlags,
  trimReportToBytes,
  type Crumb,
  type CrashReportApiLike,
  type DiagEnv,
  type DiagMarker,
  type StorageLike,
} from './pageDiag'
import type { JankReport } from './jank'

// 网页诊断模式（#290）：开关的解析、面包屑环形缓冲、崩溃嫌疑的识别（上一个实例没有走正常退出）与报告的整理。
// 浏览器里的监听器（installDiagBrowserHooks）靠 e2e/diag-mode.mjs 验；这里用假的存储与时钟跑运行时的状态机。

class FakeStorage implements StorageLike {
  private m = new Map<string, string>()
  get length() {
    return this.m.size
  }
  getItem(k: string) {
    return this.m.has(k) ? (this.m.get(k) as string) : null
  }
  setItem(k: string, v: string) {
    this.m.set(k, v)
  }
  removeItem(k: string) {
    this.m.delete(k)
  }
  key(i: number) {
    return [...this.m.keys()][i] ?? null
  }
  keys() {
    return [...this.m.keys()]
  }
}

interface Clock {
  wall: number
  perf: number
}

let randSeq = 0
function mkEnv(local: FakeStorage, session: FakeStorage, clock: Clock, search = '', over: Partial<DiagEnv> = {}): DiagEnv {
  return {
    search,
    local,
    session,
    now: () => clock.wall,
    perf: () => clock.perf,
    path: () => '/s/idcm-core',
    vis: () => 'visible',
    mem: withNodes => ({ heap: 120, limit: 4096, ...(withNodes ? { nodes: 3000 } : {}) }),
    env: () => ({ dpr: 1, w: 1920, h: 1080, cores: 16, coarse: false }),
    build: () => 'index-abc123.js',
    rand: () => 'r' + ++randSeq,
    ...over,
  }
}

describe('诊断开关的解析（#290）', () => {
  it('逗号分隔、大小写不敏感、去重、丢掉不认识的名字；all = #290 的怀疑对象 + trace（不含 vv）', () => {
    assert.deepEqual(parseDiagFlags('tail, IME,bogus,tail'), ['tail', 'ime'])
    assert.deepEqual(parseDiagFlags('all'), [...ALL_FLAGS])
    assert.deepEqual(parseDiagFlags('all'), ['tail', 'tailbar', 'tailfill', 'ime', 'trace'])
    assert.deepEqual(parseDiagFlags(''), [])
    assert.deepEqual(parseDiagFlags(null), [])
    assert.deepEqual(parseDiagFlags('bogus'), [])
  })

  it('vv（#296 / P2，软键盘只缩可视视口）是独立的实验：all 不会顺带打开它，要用就单独写或写 all,vv', () => {
    assert.ok(DIAG_FLAGS.includes('vv'))
    assert.ok(!ALL_FLAGS.includes('vv'))
    assert.deepEqual(parseDiagFlags('VV'), ['vv'])
    assert.deepEqual(parseDiagFlags('all,vv'), [...ALL_FLAGS, 'vv'])
    assert.deepEqual(parseDiagFlags('vv,all'), ['vv', ...ALL_FLAGS])
    assert.deepEqual(resolveDiagFlags('?rm_diag=vv', null), { flags: ['vv'], persist: 'vv', off: false })
    assert.equal(flagOn(['vv'], 'ime'), false, 'vv 不隐含守卫')
    assert.equal(flagOn(['ime'], 'vv'), false, 'ime 不隐含 vv')
  })

  it('jank（#305，页面抖动取证）和 vv 一样独立：all 不会顺带打开它，要用就单独写或写 all,jank；它不是行为开关', () => {
    assert.ok(DIAG_FLAGS.includes('jank'))
    assert.ok(!ALL_FLAGS.includes('jank'))
    assert.deepEqual(parseDiagFlags('JANK'), ['jank'])
    assert.deepEqual(parseDiagFlags('trace,jank'), ['trace', 'jank'])
    assert.deepEqual(parseDiagFlags('all,jank'), [...ALL_FLAGS, 'jank'])
    assert.deepEqual(resolveDiagFlags('?rm_diag=trace,jank', null), { flags: ['trace', 'jank'], persist: 'trace,jank', off: false })
    assert.equal(flagOn(['jank'], 'trace'), false, 'jank 不隐含 trace')
    assert.equal(flagOn(['trace'], 'jank'), false, 'trace 不隐含 jank')
    assert.ok(!TOUCH_DEFAULT_FLAGS.includes('jank'), '触屏默认不带 jank')
  })

  it('开关名与个数在服务端的校验范围内（internal/api/page_diag.go：每个 ^[a-z0-9_-]{1,16}$、最多 8 个、拼起来 ≤ 64）', () => {
    for (const f of DIAG_FLAGS) assert.match(f, /^[a-z0-9_-]{1,16}$/, f)
    assert.ok(DIAG_FLAGS.length <= 8)
    assert.ok(DIAG_FLAGS.join(',').length <= 64, '全部开关拼起来也不超过服务端上限')
  })

  it('网址里的 rm_diag 优先并写入存储；off / 空 = 显式全关（存成 off，触屏默认值也不要）；写错了名字当没写，不动已有设置', () => {
    assert.deepEqual(resolveDiagFlags('?rm_diag=tail,ime', null), { flags: ['tail', 'ime'], persist: 'tail,ime', off: false })
    assert.deepEqual(resolveDiagFlags('?x=1&rm_diag=tailbar', 'ime'), { flags: ['tailbar'], persist: 'tailbar', off: false })
    for (const off of ['?rm_diag=off', '?rm_diag=', '?rm_diag=none', '?rm_diag=0', '?rm_diag=OFF']) {
      assert.deepEqual(resolveDiagFlags(off, 'tail'), { flags: [], persist: 'off', off: true }, off)
    }
    assert.deepEqual(resolveDiagFlags('?rm_diag=tial', 'ime'), { flags: ['ime'], persist: null, off: false })
  })

  it('没有网址参数就用存储里的（off = 显式全关）；两处都没有 = 没有显式开关（桌面就是旧行为，触屏另有默认值）', () => {
    assert.deepEqual(resolveDiagFlags('', 'tail,trace'), { flags: ['tail', 'trace'], persist: null, off: false })
    assert.deepEqual(resolveDiagFlags('?foo=bar', null), { flags: [], persist: null, off: false })
    assert.deepEqual(resolveDiagFlags('', 'garbage'), { flags: [], persist: null, off: false })
    assert.deepEqual(resolveDiagFlags('', 'off'), { flags: [], persist: null, off: true })
    assert.deepEqual(resolveDiagFlags('', ' OFF '), { flags: [], persist: null, off: true })
    // 网址里显式写开关盖过存储里的 off
    assert.deepEqual(resolveDiagFlags('?rm_diag=trace', 'off'), { flags: ['trace'], persist: 'trace', off: false })
  })

  it('default / auto / reset = 清掉存储里的设置、回到设备默认（不是 off）：徽标上的「关闭诊断」用它', () => {
    for (const w of ['default', 'auto', 'reset', 'DEFAULT']) {
      assert.deepEqual(resolveDiagFlags(`?rm_diag=${w}`, 'tail,trace'), { flags: [], persist: '', off: false }, w)
      assert.deepEqual(resolveDiagFlags(`?rm_diag=${w}`, 'off'), { flags: [], persist: '', off: false }, `${w}（盖过存储里的 off）`)
    }
  })

  it('tail 是 tailbar + tailfill 的合写；单写 tailbar 不带 tailfill', () => {
    assert.equal(flagOn(['tail'], 'tailbar'), true)
    assert.equal(flagOn(['tail'], 'tailfill'), true)
    assert.equal(flagOn(['tailbar'], 'tailfill'), false)
    assert.equal(flagOn(['tailfill'], 'tailbar'), false)
    assert.equal(flagOn([], 'tail'), false)
    assert.equal(flagOn(['ime'], 'tail'), false)
  })
})

describe('面包屑与报告（#290）', () => {
  it('环形缓冲：超过上限丢最旧的', () => {
    const ring: Crumb[] = []
    for (let i = 0; i < CRUMB_MAX + 25; i++) pushCrumb(ring, { t: i, k: 'x' })
    assert.equal(ring.length, CRUMB_MAX)
    assert.equal(ring[0].t, 25)
    assert.equal(ring[ring.length - 1].t, CRUMB_MAX + 24)
  })

  it('报告超过字节上限时从最旧的面包屑开始丢，最近的留着', () => {
    const marker: DiagMarker = { v: 1, tab: 't1', inst: 'i1', t0: 1000, hb: 6000, flags: ['tail'], path: '/s/x', vis: 'visible' }
    const crumbs: Crumb[] = Array.from({ length: 400 }, (_, i) => ({ t: i, k: 'fill:begin', d: { note: 'x'.repeat(600), i } }))
    const full = buildReport(marker, crumbs, 'same-tab', 9000, {})
    assert.ok(byteLength(JSON.stringify(full)) <= 100 * 1024)
    assert.ok(full.crumbs.length < crumbs.length, '应当丢了一部分')
    assert.equal(full.crumbs[full.crumbs.length - 1].t, 399, '最近的一条要留着')
    const tiny = trimReportToBytes(full, 4096)
    assert.ok(byteLength(JSON.stringify(tiny)) <= 4096)
    assert.equal(tiny.crumbs[tiny.crumbs.length - 1].t, 399)
  })

  it('报告的时间与存活时长：started_at / last_beat_at 是 ISO，alive_sec 是最后一次心跳距开始的秒数', () => {
    const marker: DiagMarker = { v: 1, tab: 't1', inst: 'i1', t0: Date.UTC(2026, 9, 29, 8, 0, 0), hb: Date.UTC(2026, 9, 29, 8, 0, 12, 300), flags: ['ime'], path: '/', vis: 'hidden', build: 'b.js' }
    const r = buildReport(marker, [], 'manual', Date.UTC(2026, 9, 29, 8, 5, 0), { w: 1 })
    assert.equal(r.started_at, '2026-10-29T08:00:00.000Z')
    assert.equal(r.last_beat_at, '2026-10-29T08:00:12.300Z')
    assert.equal(r.alive_sec, 12.3)
    assert.equal(r.last_vis, 'hidden')
    assert.equal(r.build, 'b.js')
  })
})

describe('诊断运行时的状态机（#290）', () => {
  it('没开诊断：不写任何存储（读开关那一次除外）、面包屑什么都不做（默认的 tail 是行为，不是诊断，#317）', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const clock = { wall: 1_000_000, perf: 50 }
    const rt = createDiagRuntime(mkEnv(local, session, clock))
    assert.equal(rt.active, false)
    assert.equal(rt.on('tail'), true, '桌面默认就是有界渲染（#317）')
    assert.equal(rt.on('trace'), false, '诊断类开关仍然默认关')
    rt.start()
    rt.crumb('fill:begin', { n: 1 }, true)
    rt.beat()
    rt.stop()
    assert.deepEqual(local.keys(), [])
    assert.deepEqual(session.keys(), [])
  })

  it('网址参数写进存储，之后没有参数的加载也沿用；?rm_diag=off 关掉（存成 off）', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const clock = { wall: 1_000_000, perf: 0 }
    const a = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=tail,trace'))
    assert.deepEqual([...a.flags], ['tail', 'trace'])
    assert.equal(local.getItem('rm_diag'), 'tail,trace')
    const b = createDiagRuntime(mkEnv(local, session, clock, ''))
    assert.equal(b.on('tailfill'), true)
    assert.equal(b.active, true)
    const c = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=off'))
    assert.equal(c.active, false)
    assert.equal(local.getItem('rm_diag'), 'off')
    assert.equal(createDiagRuntime(mkEnv(local, session, clock, '')).active, false, '之后不带参数仍是关的')
  })

  it('正常退出（pagehide → stop）撤掉标记与面包屑：下一次加载不会误报崩溃', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const clock = { wall: 1_000_000, perf: 100 }
    const a = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=tail'))
    a.start()
    a.crumb('fill:begin', { tail: 12 }, true)
    assert.ok(local.keys().some(k => k.startsWith('rm_diag_alive:')), '开着的时候有存活标记')
    assert.ok(local.keys().some(k => k.startsWith('rm_diag_crumbs:')))
    a.stop()
    assert.deepEqual(local.keys().filter(k => k.startsWith('rm_diag_alive:') || k.startsWith('rm_diag_crumbs:')), [])
    const b = createDiagRuntime(mkEnv(local, session, { wall: 1_005_000, perf: 80 }, ''))
    b.start()
    assert.deepEqual(b.pending(), [])
  })

  it('同一个标签页：上一个实例没有正常退出（崩溃）→ 下一次加载整理出报告，带着崩溃前的面包屑与最后一次心跳', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const clock = { wall: 2_000_000, perf: 200 }
    const a = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=tail'))
    a.start()
    clock.perf = 900
    a.crumb('fill:begin', { tail: 12, nodes: 5000 }, true)
    clock.wall += 7000
    clock.perf += 7000
    a.beat()
    clock.perf += 100
    a.crumb('fill:begin', { tail: 24, nodes: 9000 }, true) // 最后一条：崩溃发生在这一批里
    // —— 渲染进程崩溃：没有 pagehide，什么都没清 ——
    const later = { wall: clock.wall + 4000, perf: 150 }
    const b = createDiagRuntime(mkEnv(local, session, later, ''))
    b.start()
    const list = b.pending()
    assert.equal(list.length, 1)
    const p = list[0].payload
    assert.equal(p.reason, 'same-tab')
    assert.deepEqual(p.flags, ['tail'])
    assert.equal(p.path, '/s/idcm-core')
    assert.equal(p.build, 'index-abc123.js')
    assert.equal(p.alive_sec, 7.2, '开始（墙钟 − 页面已加载的毫秒）到最后一次心跳')
    assert.deepEqual(p.crumbs.map(c => c.k), ['start', 'fill:begin', 'fill:begin'])
    assert.deepEqual(p.crumbs[p.crumbs.length - 1].d, { tail: 24, nodes: 9000 })
    assert.equal(p.mem?.nodes, 3000, '心跳里的内存快照随标记留下')
    assert.equal(local.keys().filter(k => k.startsWith('rm_diag_pending')).length, 1, '报告落在本地，等发给服务端')
    assert.equal(p.env.w, 1920)
    // 发出去之后撤掉；再下一次加载不会重复
    b.settle(list[0].id)
    assert.deepEqual(b.pending(), [])
    assert.equal(local.getItem('rm_diag_pending'), null)
  })

  it('另开了标签页：别的标签页的标记心跳停了很久才算崩溃，刚刚还在跳的不算', () => {
    const local = new FakeStorage()
    const clock = { wall: 3_000_000, perf: 10 }
    const a = createDiagRuntime(mkEnv(local, new FakeStorage(), clock, '?rm_diag=tail'))
    a.start()
    a.crumb('probe', { need: 'now' }, true)
    // 另一个标签页（独立的 sessionStorage）几秒后打开：A 还活着的可能性很大，不报
    const fresh = createDiagRuntime(mkEnv(local, new FakeStorage(), { wall: clock.wall + 5000, perf: 10 }, ''))
    fresh.start()
    assert.deepEqual(fresh.pending(), [])
    assert.ok(local.keys().some(k => k.startsWith('rm_diag_alive:')), '别人的标记原样留着')
    fresh.stop() // 这个标签页正常关掉了：它的标记不该再被当成崩溃
    // 过了很久还没有心跳：当作崩溃，从任何一个后来打开的标签页里都能取走
    const late = createDiagRuntime(mkEnv(local, new FakeStorage(), { wall: clock.wall + STALE_OTHER_TAB_MS + 1000, perf: 10 }, '?rm_diag=trace'))
    late.start()
    const list = late.pending()
    assert.equal(list.length, 1)
    assert.equal(list[0].payload.reason, 'other-tab')
    assert.deepEqual(list[0].payload.crumbs.map(c => c.k), ['start', 'probe'])
  })

  it('诊断已经关掉了，崩溃留下的报告也还能取到并发出去', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const clock = { wall: 4_000_000, perf: 5 }
    const a = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=ime'))
    a.start()
    const b = createDiagRuntime(mkEnv(local, session, { wall: clock.wall + 3000, perf: 5 }, '?rm_diag=ime'))
    b.start()
    assert.equal(b.pending().length, 1)
    // 用户随手 ?rm_diag=off：诊断关了，报告还在
    const c = createDiagRuntime(mkEnv(local, session, { wall: clock.wall + 9000, perf: 5 }, '?rm_diag=off'))
    c.start()
    assert.equal(c.active, false)
    assert.equal(c.pending().length, 1)
  })

  it('本地最多攒 PENDING_MAX 份，留最新的', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    let wall = 5_000_000
    let last = createDiagRuntime(mkEnv(local, session, { wall, perf: 1 }, '?rm_diag=trace'))
    last.start()
    for (let i = 0; i < PENDING_MAX + 2; i++) {
      wall += 1000
      last = createDiagRuntime(mkEnv(local, session, { wall, perf: 1 }, ''))
      last.start()
    }
    const list = last.pending()
    assert.equal(list.length, PENDING_MAX)
    assert.ok(list.every(p => p.payload.reason === 'same-tab'))
  })

  it('stop 只撤自己写的标记（复制标签页会让两个实例共用标签页编号）', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const clock = { wall: 6_000_000, perf: 1 }
    const a = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=trace'))
    a.start()
    const a2 = createDiagRuntime(mkEnv(local, session, { wall: clock.wall + 1000, perf: 1 }, ''))
    a2.start()
    a.stop() // 老实例晚退出：不该把 a2 的标记删掉
    assert.ok(local.keys().some(k => k.startsWith('rm_diag_alive:')), 'a2 的标记还在')
    a2.stop()
    assert.deepEqual(local.keys().filter(k => k.startsWith('rm_diag_alive:')), [])
  })

  it('手动快照：当前实例此刻的面包屑，reason = manual，不动存储里的报告', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const clock = { wall: 7_000_000, perf: 40 }
    const rt = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=tailfill'))
    rt.start()
    rt.crumb('scroll', { top: 100 })
    const snap = rt.snapshot()
    assert.equal(snap.reason, 'manual')
    assert.deepEqual(snap.crumbs.map(c => c.k), ['start', 'scroll'])
    assert.deepEqual(rt.pending(), [])
    rt.stop()
  })

  it('手动快照可以带额外记录（setExtra，#305 的抖动记录）：每次快照现取；撤掉 / 返回 null / 抛错都当没有；崩溃嫌疑报告不带它', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const clock = { wall: 7_100_000, perf: 40 }
    const rt = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=trace,jank'))
    rt.start()
    assert.equal('jank' in rt.snapshot(), false, '没登记就没有这个字段')
    let n = 0
    const report = (): JankReport => ({
      v: 1,
      at: 100,
      ok: true,
      total: 0.02 * n,
      cls: 0.02 * n,
      count: n,
      big: 0,
      worst: 0.02,
      inputN: 0,
      inputSum: 0,
      clsAt: 0,
      shifts: [],
      dropped: 0,
      culprits: [],
      routes: [],
      vp: { w: 1, h: 1, dpr: 1 },
    })
    rt.setExtra('jank', () => report())
    n = 1
    assert.equal(rt.snapshot().jank?.count, 1)
    n = 5
    assert.equal(rt.snapshot().jank?.count, 5, '每次快照都重新取')
    assert.equal(rt.snapshot().reason, 'manual')
    rt.setExtra('jank', () => null)
    assert.equal('jank' in rt.snapshot(), false)
    rt.setExtra('jank', () => {
      throw new Error('boom')
    })
    assert.doesNotThrow(() => rt.snapshot())
    assert.equal('jank' in rt.snapshot(), false)
    rt.setExtra('jank', () => report())
    rt.setExtra('jank', null)
    assert.equal('jank' in rt.snapshot(), false, '传 null 撤掉')
    rt.stop()
  })

  it('额外记录占的体积算在上限里：报告超了裁的是最旧的面包屑，额外记录本身不动', () => {
    const marker: DiagMarker = {
      v: 1,
      tab: 't',
      inst: 'i',
      t0: 1,
      hb: 2,
      flags: ['jank'],
      path: '/',
      vis: 'visible',
    }
    const crumbs: Crumb[] = Array.from({ length: 150 }, (_, i) => ({ t: i, k: 'x', d: { pad: 'p'.repeat(600) } }))
    const extra = { jank: { v: 1, at: 1, ok: true, shifts: [{ pad: 'q'.repeat(30 * 1024) }] } as unknown as JankReport }
    const plain = buildReport(marker, crumbs, 'manual', 5, {})
    const withExtra = buildReport(marker, crumbs, 'manual', 5, {}, extra)
    assert.ok(byteLength(JSON.stringify(withExtra)) <= REPORT_MAX_BYTES, '带着额外记录也不超上限')
    assert.ok(withExtra.crumbs.length < plain.crumbs.length, '额外记录占了位置，面包屑被多裁了一些')
    assert.deepEqual(withExtra.jank, extra.jank, '额外记录原样保留')
    // 面包屑的保留顺序：丢最旧的，最近的留着
    assert.equal(withExtra.crumbs[withExtra.crumbs.length - 1].t, 149)
  })

  it('合并写盘：普通面包屑先进内存，flush 才写；now = true 立即写', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const rt = createDiagRuntime(mkEnv(local, session, { wall: 8_000_000, perf: 1 }, '?rm_diag=trace'))
    rt.start()
    const crumbsKey = () => local.keys().find(k => k.startsWith('rm_diag_crumbs:')) as string
    rt.crumb('a')
    assert.deepEqual((JSON.parse(local.getItem(crumbsKey()) as string) as Crumb[]).map(c => c.k), ['start'])
    rt.flush()
    assert.deepEqual((JSON.parse(local.getItem(crumbsKey()) as string) as Crumb[]).map(c => c.k), ['start', 'a'])
    rt.crumb('b', undefined, true)
    assert.deepEqual((JSON.parse(local.getItem(crumbsKey()) as string) as Crumb[]).map(c => c.k), ['start', 'a', 'b'])
    rt.stop()
  })
})

describe('默认行为开关（触屏 #296，用户 Q179 / Q180 = a；桌面 #317，用户 Q205 = a）', () => {
  const coarse = () => true

  it('默认集合：所有设备 tail，触屏另带 ime（= tail + ime）；都不含 vv（已实测无效）、trace（诊断）、jank（取证）', () => {
    assert.deepEqual([...DEFAULT_FLAGS], ['tail'])
    assert.deepEqual([...TOUCH_EXTRA_FLAGS], ['ime'])
    assert.deepEqual([...TOUCH_DEFAULT_FLAGS], ['tail', 'ime'])
    for (const set of [DEFAULT_FLAGS, TOUCH_DEFAULT_FLAGS]) {
      assert.ok(!set.includes('vv') && !set.includes('trace') && !set.includes('jank'))
    }
    assert.ok(!DEFAULT_FLAGS.includes('ime'), '桌面不带 ime：它只对触屏有意义，桌面不该有任何输入法相关的默认')
  })

  it('defaultFlagsFor：没显式全关就有（触屏 tail + ime，桌面 tail）；显式写过的不重复；全关为空', () => {
    assert.deepEqual(defaultFlagsFor(true, [], false), ['tail', 'ime'])
    assert.deepEqual(defaultFlagsFor(true, ['tail'], false), ['ime'])
    assert.deepEqual(defaultFlagsFor(true, ['ime', 'trace'], false), ['tail'])
    assert.deepEqual(defaultFlagsFor(true, ['tail', 'ime'], false), [])
    assert.deepEqual(defaultFlagsFor(false, [], false), ['tail'])
    assert.deepEqual(defaultFlagsFor(false, ['trace'], false), ['tail'], '不同族的显式开关叠加在默认之上')
    assert.deepEqual(defaultFlagsFor(false, ['ime'], false), ['tail'], '桌面显式写 ime 也不会让默认多出别的')
    assert.deepEqual(defaultFlagsFor(false, ['tail'], false), [])
    assert.deepEqual(defaultFlagsFor(true, [], true), [])
    assert.deepEqual(defaultFlagsFor(false, [], true), [])
  })

  it('defaultFlagsFor：同族（tail / tailbar / tailfill）的显式开关接管这一族，默认的 tail 不再补成整套；触屏的 ime 照补', () => {
    for (const one of ['tailbar', 'tailfill', 'tail'] as const) {
      assert.deepEqual(defaultFlagsFor(false, [one], false), [], `桌面显式写 ${one}：不再补默认的 tail`)
      assert.deepEqual(defaultFlagsFor(true, [one], false), ['ime'], `触屏显式写 ${one}：只补 ime`)
    }
    assert.deepEqual(defaultFlagsFor(false, ['tailbar', 'trace'], false), [])
    assert.deepEqual(defaultFlagsFor(true, ['tailfill', 'trace'], false), ['ime'])
    assert.deepEqual(defaultFlagsFor(false, ['trace', 'jank'], false), ['tail'], '没写同族开关才补')
  })

  it('触屏、没有任何参数：行为开关生效（tail / tailbar / tailfill / ime），但不是诊断模式——没有徽标、没有面包屑、不写任何存储', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const rt = createDiagRuntime(mkEnv(local, session, { wall: 9_000_000, perf: 10 }, '', { coarse }))
    for (const f of ['tail', 'tailbar', 'tailfill', 'ime'] as const) assert.equal(rt.on(f), true, f)
    for (const f of ['trace', 'vv'] as const) assert.equal(rt.on(f), false, f)
    assert.equal(rt.active, false, '默认值不是诊断模式')
    assert.deepEqual([...rt.flags], [])
    assert.deepEqual([...rt.defaulted], ['tail', 'ime'])
    assert.deepEqual([...rt.effective], ['tail', 'ime'])
    rt.start()
    rt.crumb('fill:begin', { n: 1 }, true)
    rt.beat()
    rt.stop()
    assert.deepEqual(local.keys(), [], '默认值不写存储、不留存活标记')
    assert.deepEqual(session.keys(), [])
  })

  it('桌面（主指针不是触屏，或不报告）、没有任何参数：默认只有有界渲染（tail / tailbar / tailfill），没有 ime，也不是诊断模式——没有徽标、没有面包屑、不写任何存储（#317）', () => {
    for (const over of [{}, { coarse: () => false }, { coarse: () => { throw new Error('boom') } }] as Partial<DiagEnv>[]) {
      const local = new FakeStorage()
      const session = new FakeStorage()
      const rt = createDiagRuntime(mkEnv(local, session, { wall: 9_100_000, perf: 10 }, '', over))
      for (const f of ['tail', 'tailbar', 'tailfill'] as const) assert.equal(rt.on(f), true, f)
      for (const f of ['ime', 'trace', 'vv', 'jank'] as const) assert.equal(rt.on(f), false, f)
      assert.deepEqual([...rt.flags], [])
      assert.deepEqual([...rt.defaulted], ['tail'])
      assert.deepEqual([...rt.effective], ['tail'])
      assert.equal(rt.active, false, '默认值不是诊断模式')
      rt.start()
      rt.crumb('fill:begin', { n: 1 }, true)
      rt.beat()
      rt.stop()
      assert.deepEqual(local.keys(), [], '默认值不写存储、不留存活标记')
      assert.deepEqual(session.keys(), [])
    }
  })

  it('桌面 ?rm_diag=off：把默认的有界渲染也整体关掉（回到旧的整段渲染），记成 off，之后不带参数的加载仍是关的；?rm_diag=default 解除', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const clock = { wall: 9_150_000, perf: 5 }
    const off = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=off'))
    for (const f of DIAG_FLAGS) assert.equal(off.on(f), false, f)
    assert.equal(local.getItem('rm_diag'), 'off')
    const later = createDiagRuntime(mkEnv(local, session, clock, ''))
    for (const f of DIAG_FLAGS) assert.equal(later.on(f), false, `重新加载后 ${f}`)
    assert.deepEqual([...later.defaulted], [])
    const back = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=default'))
    assert.equal(local.getItem('rm_diag'), null)
    assert.equal(back.on('tailfill'), true, 'default 之后默认的有界渲染回来')
  })

  it('桌面的同族显式开关接管：?rm_diag=tailbar 只有细条、?rm_diag=tailfill 只有有界补齐（崩溃排查时拆开试用，不被默认的 tail 补成整套）', () => {
    const bar = createDiagRuntime(mkEnv(new FakeStorage(), new FakeStorage(), { wall: 9_160_000, perf: 1 }, '?rm_diag=tailbar'))
    assert.equal(bar.on('tailbar'), true)
    assert.equal(bar.on('tailfill'), false)
    assert.deepEqual([...bar.defaulted], [])
    const fill = createDiagRuntime(mkEnv(new FakeStorage(), new FakeStorage(), { wall: 9_160_000, perf: 1 }, '?rm_diag=tailfill'))
    assert.equal(fill.on('tailfill'), true)
    assert.equal(fill.on('tailbar'), false)
    const phone = createDiagRuntime(mkEnv(new FakeStorage(), new FakeStorage(), { wall: 9_160_000, perf: 1 }, '?rm_diag=tailbar', { coarse }))
    assert.equal(phone.on('tailfill'), false, '触屏上同样由显式的同族开关接管')
    assert.equal(phone.on('ime'), true, '触屏的 ime 默认仍在')
    assert.deepEqual([...phone.defaulted], ['ime'])
  })

  it('?rm_diag=off 把默认值也整体关掉，并且记下来：之后不带参数的加载仍是关的（逃生口）', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const clock = { wall: 9_200_000, perf: 5 }
    const off = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=off', { coarse }))
    for (const f of DIAG_FLAGS) assert.equal(off.on(f), false, f)
    assert.equal(local.getItem('rm_diag'), 'off')
    const later = createDiagRuntime(mkEnv(local, session, clock, '', { coarse }))
    for (const f of DIAG_FLAGS) assert.equal(later.on(f), false, `重新加载后 ${f}`)
    assert.deepEqual([...later.defaulted], [])
    // 想回到默认：显式写别的开关会盖过 off；要纯默认，清掉 localStorage 的 rm_diag 即可
    const back = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=trace', { coarse }))
    assert.equal(back.on('tailfill'), true)
    assert.equal(back.on('trace'), true)
  })

  it('?rm_diag=default 清掉存储：回到设备默认（触屏 tail + ime，桌面 tail），也能把 off 解除', () => {
    for (const [isCoarse, want] of [[true, ['tail', 'ime']], [false, ['tail']]] as const) {
      const local = new FakeStorage()
      local.setItem('rm_diag', 'trace,tail')
      const clock = { wall: 9_250_000, perf: 5 }
      const rt = createDiagRuntime(mkEnv(local, new FakeStorage(), clock, '?rm_diag=default', { coarse: () => isCoarse }))
      assert.equal(local.getItem('rm_diag'), null, '存储被清掉')
      assert.equal(rt.active, false, '诊断关了')
      assert.deepEqual([...rt.effective], want)
      // 之前显式 off 的设备：default 把 off 解除，默认值回来
      local.setItem('rm_diag', 'off')
      const again = createDiagRuntime(mkEnv(local, new FakeStorage(), clock, '?rm_diag=default', { coarse: () => isCoarse }))
      assert.equal(local.getItem('rm_diag'), null)
      assert.deepEqual([...again.effective], want)
    }
  })

  it('显式写的开关叠加在默认值之上：?rm_diag=trace 在手机上 = tail + ime + trace（录到的就是默认行为）', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const clock = { wall: 9_300_000, perf: 20 }
    const rt = createDiagRuntime(mkEnv(local, session, clock, '?rm_diag=trace', { coarse }))
    assert.equal(rt.active, true)
    assert.deepEqual([...rt.flags], ['trace'])
    assert.deepEqual([...rt.defaulted], ['tail', 'ime'])
    assert.deepEqual([...rt.effective], ['trace', 'tail', 'ime'])
    for (const f of ['tailbar', 'tailfill', 'ime', 'trace'] as const) assert.equal(rt.on(f), true, f)
    assert.equal(rt.on('vv'), false)
    rt.start()
    const snap = rt.snapshot()
    assert.deepEqual(snap.flags, ['trace', 'tail', 'ime'], '报告里的 flags 是真正生效的开关')
    assert.deepEqual(snap.dflags, ['tail', 'ime'], 'dflags 标明哪些是默认带的、不是用户写的')
    assert.ok(snap.flags.length <= 8 && snap.flags.join(',').length <= 64, '仍在服务端对 flags 的校验范围内')
    rt.stop()
  })

  it('显式写了 tail：默认里只再补 ime；显式写了 ime：只再补 tail；写错名字当没写，仍是默认值', () => {
    const a = createDiagRuntime(mkEnv(new FakeStorage(), new FakeStorage(), { wall: 9_400_000, perf: 1 }, '?rm_diag=tail', { coarse }))
    assert.deepEqual([...a.defaulted], ['ime'])
    assert.equal(a.on('ime'), true)
    const local = new FakeStorage()
    local.setItem('rm_diag', 'ime')
    const b = createDiagRuntime(mkEnv(local, new FakeStorage(), { wall: 9_400_000, perf: 1 }, '', { coarse }))
    assert.deepEqual([...b.defaulted], ['tail'])
    assert.equal(b.on('tailfill'), true)
    const c = createDiagRuntime(mkEnv(new FakeStorage(), new FakeStorage(), { wall: 9_400_000, perf: 1 }, '?rm_diag=tial', { coarse }))
    assert.deepEqual([...c.defaulted], ['tail', 'ime'])
    assert.equal(c.active, false)
  })

  it('桌面显式写 trace 的报告：flags 是生效的开关（trace + 默认的 tail），dflags 标明 tail 是默认带的（#317）；仍在服务端对 flags 的校验范围内', () => {
    const rt = createDiagRuntime(mkEnv(new FakeStorage(), new FakeStorage(), { wall: 9_500_000, perf: 1 }, '?rm_diag=trace'))
    rt.start()
    const snap = rt.snapshot()
    assert.deepEqual(snap.flags, ['trace', 'tail'])
    assert.deepEqual(snap.dflags, ['tail'])
    assert.ok(snap.flags.length <= 8 && snap.flags.join(',').length <= 64)
    rt.stop()
  })

  it('桌面显式写了全套开关（all）的报告：默认没有可补的，不带 dflags 字段', () => {
    const rt = createDiagRuntime(mkEnv(new FakeStorage(), new FakeStorage(), { wall: 9_500_000, perf: 1 }, '?rm_diag=all'))
    rt.start()
    const snap = rt.snapshot()
    assert.equal('dflags' in snap, false)
    assert.deepEqual([...snap.flags].sort(), [...ALL_FLAGS].sort())
    rt.stop()
  })

  it('触屏上崩溃留下的报告：flags 是生效的开关，dflags 标明默认带的', () => {
    const local = new FakeStorage()
    const session = new FakeStorage()
    const a = createDiagRuntime(mkEnv(local, session, { wall: 9_600_000, perf: 5 }, '?rm_diag=trace', { coarse }))
    a.start()
    a.crumb('fill:begin', { tail: 12 }, true)
    const b = createDiagRuntime(mkEnv(local, session, { wall: 9_604_000, perf: 5 }, '', { coarse }))
    b.start()
    const p = b.pending()[0].payload
    assert.deepEqual(p.flags, ['trace', 'tail', 'ime'])
    assert.deepEqual(p.dflags, ['tail', 'ime'])
  })
})

class ThrowingStorage extends FakeStorage {
  setItem(): void {
    throw new Error('QuotaExceededError')
  }
  removeItem(): void {
    throw new Error('SecurityError')
  }
}

describe('设置页保存开关（#290 applyDiagSelection）', () => {
  it('勾了几个写几个：固定顺序、去重、大小写不敏感、丢掉不认识的；下一次加载与手写网址走同一条解析', () => {
    const local = new FakeStorage()
    const value = applyDiagSelection(local, ['trace', 'IME', 'tail', 'ime', 'nope'])
    assert.equal(value, 'tail,ime,trace')
    assert.equal(local.getItem(DIAG_STORAGE_KEY), 'tail,ime,trace')
    const next = resolveDiagFlags('', local.getItem(DIAG_STORAGE_KEY))
    assert.deepEqual(next.flags, ['tail', 'ime', 'trace'])
    assert.equal(next.off, false)
  })

  it('一个都没勾 = 清掉存储里的设置、回到设备默认；连「显式全关」(off) 也一并解除；全是不认识的名字等于没勾', () => {
    const local = new FakeStorage()
    local.setItem(DIAG_STORAGE_KEY, 'off')
    assert.equal(applyDiagSelection(local, []), '')
    assert.equal(local.getItem(DIAG_STORAGE_KEY), null)
    assert.equal(resolveDiagFlags('', local.getItem(DIAG_STORAGE_KEY)).off, false)
    local.setItem(DIAG_STORAGE_KEY, 'trace')
    assert.equal(applyDiagSelection(local, ['nope']), '')
    assert.equal(local.getItem(DIAG_STORAGE_KEY), null)
  })

  it('覆盖已有的选择；vv 单独选就只写 vv（all 不含它，设置页也不会替用户加）', () => {
    const local = new FakeStorage()
    applyDiagSelection(local, ['trace'])
    assert.equal(local.getItem(DIAG_STORAGE_KEY), 'trace')
    applyDiagSelection(local, ['vv'])
    assert.equal(local.getItem(DIAG_STORAGE_KEY), 'vv')
    assert.deepEqual(parseDiagFlags(applyDiagSelection(local, ALL_FLAGS)), [...ALL_FLAGS])
  })

  it('存储不可用（隐私模式 / 写入抛错）或没有存储时不抛错，照常返回要写的值', () => {
    assert.doesNotThrow(() => applyDiagSelection(new ThrowingStorage(), ['trace']))
    assert.equal(applyDiagSelection(new ThrowingStorage(), ['trace']), 'trace')
    assert.equal(applyDiagSelection(new ThrowingStorage(), []), '')
    assert.equal(applyDiagSelection(null, ['ime']), 'ime')
  })
})

describe('心跳返回内存快照（#290）：崩溃现场复用它，不必再量一遍 DOM 节点数', () => {
  it('诊断关着：什么都不量、返回空对象；开着：返回 heap 与 nodes；停了之后又是空', () => {
    let memCalls = 0
    const off = createDiagRuntime(
      mkEnv(new FakeStorage(), new FakeStorage(), { wall: 12_000_000, perf: 1 }, '', {
        mem: () => {
          memCalls++
          return { heap: 1 }
        },
      }),
    )
    off.start()
    assert.deepEqual(off.beat(), {})
    assert.equal(memCalls, 0)

    const rt = createDiagRuntime(mkEnv(new FakeStorage(), new FakeStorage(), { wall: 12_100_000, perf: 1 }, '?rm_diag=trace'))
    assert.deepEqual(rt.beat(), {}, '还没 start 不算')
    rt.start()
    assert.deepEqual(rt.beat(), { heap: 120, nodes: 3000 })
    rt.stop()
    assert.deepEqual(rt.beat(), {})
  })
})

describe('崩溃现场（#290 createCrashContext：window.crashReport）', () => {
  const tick = () => new Promise<void>(resolve => setTimeout(resolve, 0))

  class FakeApi implements CrashReportApiLike {
    inits: number[] = []
    sets: Array<[string, string]> = []
    initialize(n: number) {
      this.inits.push(n)
      return Promise.resolve()
    }
    set(k: string, v: string) {
      this.sets.push([k, v])
    }
  }

  it('没有 / 不完整的 API（旧浏览器）：available = false，sync 什么都不做也不抛错；探测本身抛错也一样', () => {
    for (const get of [() => undefined, () => null, () => ({ set() {} }), () => ({ initialize() {} }), () => ({})]) {
      const ctx = createCrashContext(get)
      assert.equal(ctx.available, false)
      assert.doesNotThrow(() => ctx.sync({ a: 1 }))
    }
    const boom = createCrashContext(() => {
      throw new Error('getter')
    })
    assert.equal(boom.available, false)
    assert.doesNotThrow(() => boom.sync({ a: 1 }))
  })

  it('第一次 sync 才初始化（只一次、2 KB），初始化完成后补写；之后的 sync 直接写', async () => {
    const api = new FakeApi()
    const ctx = createCrashContext(() => api)
    assert.equal(ctx.available, true)
    assert.deepEqual(api.inits, [], '创建时不初始化')
    ctx.sync({ a: 1 })
    assert.deepEqual(api.inits, [CRASH_CONTEXT_BYTES])
    assert.equal(CRASH_CONTEXT_BYTES, 2048)
    assert.deepEqual(api.sets, [], '初始化没完成之前不写')
    await tick()
    assert.deepEqual(api.sets, [['a', '1']], '初始化完成后补写最新一次的值')
    ctx.sync({ a: 2, b: 'x' })
    assert.deepEqual(api.sets.slice(1), [['a', '2'], ['b', 'x']])
    assert.equal(api.inits.length, 1, '不重复初始化')
  })

  it('初始化期间多次 sync：只补写最新一次；值转成字符串并截到 200 字符；undefined 的键不写', async () => {
    const api = new FakeApi()
    const ctx = createCrashContext(() => api)
    ctx.sync({ a: 'old' })
    ctx.sync({ a: 'new', n: 3, ok: true, long: 'x'.repeat(500), skip: undefined })
    await tick()
    assert.deepEqual(api.sets, [['a', 'new'], ['n', '3'], ['ok', 'true'], ['long', 'x'.repeat(200)]])
  })

  it('初始化被拒绝（或同步抛错）：之后什么都不写，也不抛错', async () => {
    const rejected: CrashReportApiLike & { sets: string[] } = {
      sets: [],
      initialize: () => Promise.reject(new Error('NotAllowed')),
      set(k) {
        this.sets.push(k)
      },
    }
    const a = createCrashContext(() => rejected)
    a.sync({ a: 1 })
    await tick()
    a.sync({ a: 2 })
    assert.deepEqual(rejected.sets, [])

    const throwing: CrashReportApiLike & { sets: string[] } = {
      sets: [],
      initialize: () => {
        throw new Error('sync boom')
      },
      set(k) {
        this.sets.push(k)
      },
    }
    const b = createCrashContext(() => throwing)
    assert.doesNotThrow(() => b.sync({ a: 1 }))
    await tick()
    b.sync({ a: 2 })
    assert.deepEqual(throwing.sets, [])
  })

  it('写入失败一次就停：不反复刷浏览器的异常', async () => {
    let calls = 0
    const api: CrashReportApiLike = {
      initialize: () => Promise.resolve(),
      set() {
        calls++
        throw new Error('set boom')
      },
    }
    const ctx = createCrashContext(() => api)
    ctx.sync({ a: 1, b: 2 })
    await tick()
    assert.equal(calls, 1, '第一个键就失败：同一轮里后面的键也不再写')
    ctx.sync({ a: 3 })
    ctx.sync({ a: 4 })
    assert.equal(calls, 1)
  })
})
