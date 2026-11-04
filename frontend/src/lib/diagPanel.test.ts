import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  DIAG_PRESETS,
  FLAG_CHOICES,
  collectDiagEnvInfo,
  crashReportStatus,
  describeCurrent,
  envForCopy,
  envRows,
  normalizeSelection,
  presetMatching,
  reasonLabel,
  reportForCopy,
  reportKindLabel,
  sameSelection,
  summarizeReport,
  toggleFlag,
  urlTail,
  type DiagReportItem,
  type EnvSource,
} from './diagPanel'
import { ALL_FLAGS, DIAG_FLAGS } from './pageDiag'

// 设置 → 诊断（#290）的纯逻辑：预设与勾选、环境信息、浏览器自报崩溃能不能工作、上报条目的摘要。

describe('开关的选择', () => {
  it('每个能勾的开关都是 pageDiag 认识的，且不重复', () => {
    const flags = FLAG_CHOICES.map(c => c.flag)
    assert.equal(new Set(flags).size, flags.length)
    for (const f of flags) assert.ok((DIAG_FLAGS as readonly string[]).includes(f), f)
    // 开关一个不少（含 #305 的 jank）：设置页是唯一不用手写网址的入口
    assert.deepEqual([...flags].sort(), [...DIAG_FLAGS].sort())
    for (const c of FLAG_CHOICES) {
      assert.ok(c.label.trim() && c.help.trim(), `${c.flag} 缺名称或说明`)
    }
  })

  it('normalizeSelection：固定顺序、去重、大小写不敏感、丢掉不认识的', () => {
    assert.deepEqual(normalizeSelection(['IME', 'trace', 'tail', 'ime', 'nope', ' vv ']), ['tail', 'ime', 'trace', 'vv'])
    assert.deepEqual(normalizeSelection([]), [])
  })

  it('toggleFlag 不改入参，勾上 / 取消都按固定顺序', () => {
    const base = ['ime'] as const
    const on = toggleFlag(base, 'trace', true)
    assert.deepEqual(on, ['ime', 'trace'])
    assert.deepEqual(base, ['ime'])
    assert.deepEqual(toggleFlag(on, 'ime', false), ['trace'])
    assert.deepEqual(toggleFlag(on, 'trace', true), ['ime', 'trace'])
    assert.deepEqual(toggleFlag([], 'tail', false), [])
  })

  it('sameSelection 与顺序无关', () => {
    assert.ok(sameSelection(['ime', 'trace'], ['trace', 'ime']))
    assert.ok(sameSelection([], []))
    assert.ok(!sameSelection(['ime'], ['ime', 'trace']))
    assert.ok(!sameSelection(['ime'], ['tail']))
  })

  it('预设：只记录 = trace；抖动排查 = trace + jank；全部怀疑项 = all（不含 vv / jank）；全部取消 = 空；presetMatching 能认回来', () => {
    const by = Object.fromEntries(DIAG_PRESETS.map(p => [p.id, p.flags]))
    assert.deepEqual([...by.record], ['trace'])
    assert.deepEqual([...by.jank], ['trace', 'jank'])
    assert.deepEqual([...by.suspects], [...ALL_FLAGS])
    assert.ok(!by.suspects.includes('vv'), '全部怀疑项不能顺带打开 vv（它不是 #290 的嫌疑，改变的是视口行为）')
    assert.ok(!by.suspects.includes('jank'), '全部怀疑项不能顺带打开 jank（它与崩溃排查无关，还会挂 DOM 增删监听）')
    assert.deepEqual([...by.clear], [])
    assert.equal(presetMatching(['trace']), 'record')
    assert.equal(presetMatching(['jank', 'trace']), 'jank')
    assert.equal(presetMatching(['jank']), null)
    assert.equal(presetMatching(['trace', 'tail', 'tailfill', 'tailbar', 'ime']), 'suspects')
    assert.equal(presetMatching([]), 'clear')
    assert.equal(presetMatching(['tail']), null)
  })

  it('describeCurrent：开着 / 只有默认（桌面 tail、触屏 tail + ime）/ 默认也被显式关掉，三种说法', () => {
    assert.deepEqual(describeCurrent({ flags: ['trace'], defaulted: [], active: true }), { on: true, text: '诊断记录已开启：trace' })
    const withDefault = describeCurrent({ flags: ['trace'], defaulted: ['tail', 'ime'], active: true })
    assert.ok(withDefault.on && withDefault.text.includes('默认还带着 tail、ime'))
    const onlyDefault = describeCurrent({ flags: [], defaulted: ['tail', 'ime'], active: false })
    assert.ok(!onlyDefault.on && onlyDefault.text.includes('不是诊断'))
    const desktopDefault = describeCurrent({ flags: [], defaulted: ['tail'], active: false })
    assert.ok(!desktopDefault.on && desktopDefault.text.includes('默认带着 tail') && desktopDefault.text.includes('不是诊断'), '桌面也有默认（tail），不再说「桌面没有任何默认」')
    assert.ok(!desktopDefault.text.includes('触屏'), '桌面的说法里不提触屏')
    const off = describeCurrent({ flags: [], defaulted: [], active: false })
    assert.ok(!off.on && off.text.includes('显式关掉') && off.text.includes('?rm_diag=default'), '显式全关：说明关了，并给出恢复默认的写法')
  })

  it('设置页里 tail 的说明：桌面和手机默认都开着，不再说「桌面默认关着」', () => {
    const tail = FLAG_CHOICES.find(c => c.flag === 'tail')
    assert.ok(tail, '有 tail 这一项')
    assert.ok(tail.help.includes('桌面和手机默认都是开着') && tail.help.includes('?rm_diag=off'))
    assert.ok(!tail.help.includes('桌面默认是关着'))
  })
})

function fakeWindow(over: Partial<EnvSource> = {}): EnvSource {
  const stored = new Map<string, string>()
  return {
    navigator: { userAgent: 'Mozilla/5.0 Edg/150', platform: 'Win32', language: 'zh-CN', hardwareConcurrency: 16, deviceMemory: 8 },
    location: { origin: 'https://hub.example', protocol: 'https:' },
    isSecureContext: true,
    innerWidth: 1280,
    innerHeight: 720,
    devicePixelRatio: 1.5,
    screen: { width: 2560, height: 1440 },
    matchMedia: () => ({ matches: false }),
    performance: { memory: { usedJSHeapSize: 120 * 1048576, jsHeapSizeLimit: 4096 * 1048576 } },
    ReportingObserver: class {},
    crashReport: { set() {}, initialize() {} },
    localStorage: { setItem: (k, v) => void stored.set(k, v), removeItem: k => void stored.delete(k) },
    document: { getElementsByTagName: () => ({ length: 4321 }), querySelector: () => ({ getAttribute: () => '/assets/index-abc123.js' }) },
    ...over,
  }
}

describe('环境信息', () => {
  it('完整的浏览器：各项读出来，探测用的存储键用完就清掉', () => {
    const e = collectDiagEnvInfo(fakeWindow())
    assert.equal(e.secure, true)
    assert.equal(e.https, true)
    assert.equal(e.reportingApi, true)
    assert.equal(e.crashReportApi, true)
    assert.equal(e.viewport, '1280×720 @1.5x')
    assert.equal(e.screen, '2560×1440')
    assert.equal(e.cores, 16)
    assert.equal(e.deviceMemoryGB, 8)
    assert.equal(e.heapMB, 120)
    assert.equal(e.heapLimitMB, 4096)
    assert.equal(e.nodes, 4321)
    assert.equal(e.build, 'index-abc123.js')
    assert.equal(e.storageOk, true)
    assert.equal(e.coarse, false)
  })

  it('探测用的存储键写一次、用完就清掉（不在用户的存储里留痕）', () => {
    const stored = new Map<string, string>()
    let writes = 0
    const e = collectDiagEnvInfo({
      localStorage: {
        setItem: (k, v) => {
          writes++
          stored.set(k, v)
        },
        removeItem: k => void stored.delete(k),
      },
    })
    assert.equal(writes, 1)
    assert.equal(stored.size, 0)
    assert.equal(e.storageOk, true)
  })

  it('什么都没有的环境（旧浏览器 / 隐私模式）：不抛错，缺的项给空值', () => {
    const e = collectDiagEnvInfo({
      isSecureContext: false,
      localStorage: {
        setItem() {
          throw new Error('denied')
        },
        removeItem() {},
      },
      document: {
        getElementsByTagName() {
          throw new Error('x')
        },
        querySelector() {
          throw new Error('y')
        },
      },
      matchMedia() {
        throw new Error('z')
      },
    })
    assert.equal(e.secure, false)
    assert.equal(e.https, false)
    assert.equal(e.reportingApi, false)
    assert.equal(e.crashReportApi, false)
    assert.equal(e.storageOk, false)
    assert.equal(e.nodes, 0)
    assert.equal(e.build, '')
    assert.equal(e.cores, null)
    assert.equal(e.heapMB, null)
    assert.equal(e.coarse, false)
    // 整理成行 / 复制文本时也不会因为空值出错
    assert.ok(envRows(e).length >= 10)
    assert.ok(envForCopy(e).includes('这个浏览器不提供'))
  })

  it('crashReport 只有 set 才算支持；触屏被识别', () => {
    assert.equal(collectDiagEnvInfo(fakeWindow({ crashReport: {} })).crashReportApi, false)
    assert.equal(collectDiagEnvInfo(fakeWindow({ matchMedia: () => ({ matches: true }) })).coarse, true)
  })

  it('envRows 的键固定、值都是非空字符串', () => {
    const rows = envRows(collectDiagEnvInfo(fakeWindow()))
    assert.deepEqual(rows.map(r => r.key), ['ua', 'platform', 'https', 'secure', 'reporting', 'crashctx', 'viewport', 'hw', 'heap', 'nodes', 'build', 'storage'])
    for (const r of rows) assert.ok(r.value.trim() !== '', r.key)
  })
})

describe('浏览器自报崩溃：条件齐不齐', () => {
  const ok = { https: true, reportingApi: true, origin: 'https://hub.example' }
  it('服务端关着 → off，不管浏览器怎样', () => {
    assert.equal(crashReportStatus(ok, false).tone, 'off')
    assert.equal(crashReportStatus({ ...ok, https: false }, false).tone, 'off')
  })
  it('不是 https 页面 → warn，并点名当前地址；localhost 的 http 也不行（实测 Chrome 148 在 http://127.0.0.1 上什么报告都不发）', () => {
    const s = crashReportStatus({ ...ok, https: false, origin: 'http://192.168.1.5:18775' }, true)
    assert.equal(s.tone, 'warn')
    assert.ok(s.text.includes('http://192.168.1.5:18775') && s.text.includes('https'))
    const local = crashReportStatus({ ...ok, https: false, origin: 'http://localhost:5173' }, true)
    assert.equal(local.tone, 'warn')
    assert.ok(local.text.includes('localhost'), local.text)
  })
  it('浏览器不支持 → warn；都齐 → ok，并讲明「不报不等于没崩」', () => {
    assert.equal(crashReportStatus({ ...ok, reportingApi: false }, true).tone, 'warn')
    const s = crashReportStatus(ok, true)
    assert.equal(s.tone, 'ok')
    assert.ok(s.text.includes('不代表没崩'))
  })
})

function item(kind: string, payload: Record<string, unknown>, flags: string[] = []): DiagReportItem {
  return { id: 7, created_at: '2026-11-03T08:00:00Z', kind, flags, user_agent: 'ua', payload }
}

describe('上报条目的摘要', () => {
  it('reason 翻成人话；未知的原样带出', () => {
    assert.equal(reasonLabel('oom'), '内存不足（oom）')
    assert.equal(reasonLabel('unresponsive'), '页面无响应（unresponsive）')
    assert.equal(reasonLabel('unspecified'), '崩溃（浏览器没说原因）')
    assert.equal(reasonLabel(undefined), '崩溃（浏览器没说原因）')
    assert.equal(reasonLabel('other:weird'), '崩溃（weird）')
    assert.equal(reasonLabel('x'), '崩溃（x）')
  })

  it('kind 的名称；不认识的 kind 原样显示', () => {
    assert.equal(reportKindLabel('browser-crash'), '浏览器自报：崩溃')
    assert.equal(reportKindLabel('crash-suspect'), '页面自查：疑似崩溃')
    assert.equal(reportKindLabel('future-kind'), 'future-kind')
  })

  it('urlTail 只留路径与 wf', () => {
    assert.equal(urlTail('https://hub.example/s/idcm-core?wf=idcm&x=1'), '/s/idcm-core（会话 idcm）')
    assert.equal(urlTail('https://hub.example/'), '/')
    assert.equal(urlTail(''), '')
    assert.equal(urlTail('not a url'), 'not a url')
  })

  it('浏览器自报：标题带原因与页面，细节带崩溃现场', () => {
    const s = summarizeReport(
      item('browser-crash', {
        reason: 'oom',
        url: 'https://hub.example/s/idcm-core?wf=idcm-core',
        age_ms: 62000,
        is_top_level: true,
        visibility_state: 'visible',
        stack: 'at x',
        crash_report_api: { heap: '812', nodes: '48210', alive: '321' },
        extra_keys: ['future'],
      }),
    )
    assert.equal(s.tone, 'bad')
    assert.equal(s.kindLabel, '浏览器自报：崩溃')
    assert.equal(s.headline, '内存不足（oom） · /s/idcm-core（会话 idcm-core）')
    for (const part of ['崩溃后约 62 秒才发出', '页面可见', '最后记录的堆 812 MB', 'DOM 48210 个', '页面已开 321 秒', '带调用栈', '另有 1 个没收录的字段']) {
      assert.ok(s.detail.includes(part), `${part}：${s.detail}`)
    }
  })

  it('同一次崩溃常报多份：后退缓存里的旧页面（hidden）要说清楚它是什么，预渲染也有说法；不是顶层页面要点明', () => {
    const hidden = summarizeReport(item('browser-crash', { reason: 'unspecified', url: 'https://hub.example/settings', visibility_state: 'hidden', is_top_level: true }))
    assert.ok(hidden.detail.includes('页面在后台（常是后退缓存里的旧页面，随同一个进程一起没的）'), hidden.detail)
    assert.ok(summarizeReport(item('browser-crash', { visibility_state: 'prerender' })).detail.includes('页面在预渲染'))
    assert.ok(summarizeReport(item('browser-crash', { is_top_level: false })).detail.includes('不是顶层页面（内嵌框架）'))
    assert.equal(summarizeReport(item('browser-crash', { visibility_state: 'weird' })).detail, '', '不认识的可见性值不说')
  })

  it('浏览器自报：什么现场都没有时也有可读的标题（不是空白）', () => {
    const s = summarizeReport(item('browser-crash', { reason: 'unspecified', url: '' }))
    assert.equal(s.headline, '崩溃（浏览器没说原因） · 未知页面')
    assert.equal(s.detail, '')
  })

  it('页面自查：存活时间、开关、内存与面包屑条数', () => {
    const s = summarizeReport(
      item('crash-suspect', { reason: 'same-tab', alive_sec: 2.4, path: '/s/idcm-core', mem: { heap: 700, nodes: 52000 }, crumbs: [1, 2, 3] }, ['trace', 'tail']),
    )
    assert.equal(s.tone, 'bad')
    assert.equal(s.headline, '同一个标签页没有正常收尾 · /s/idcm-core')
    for (const part of ['页面存活约 2.4 秒', '开关 trace、tail', '堆 700 MB', 'DOM 52000 个', '面包屑 3 条']) assert.ok(s.detail.includes(part), `${part}：${s.detail}`)
    assert.ok(summarizeReport(item('crash-suspect', { reason: 'other-tab' })).headline.includes('另一个标签页'))
  })

  it('手动上报带抖动记录（#305）：摘要写抖动程度与挪得最多的元素；格式不对的 jank 字段当没有', () => {
    const jank = {
      v: 1,
      at: 12000,
      ok: true,
      total: 0.1342,
      cls: 0.1342,
      count: 7,
      big: 3,
      worst: 0.0612,
      inputN: 0,
      inputSum: 0,
      clsAt: 1800,
      shifts: [],
      dropped: 0,
      culprits: [{ d: 'div.flex.gap-2 ^task-strip', n: 3, s: 0.09, my: 30, t1: 1800, t2: 2400 }],
      routes: [],
      vp: { w: 1280, h: 720, dpr: 1 },
    }
    const s = summarizeReport(item('manual', { path: '/s/x', alive_sec: 12, jank }, ['trace', 'jank']))
    assert.equal(s.tone, 'info')
    assert.equal(s.kindLabel, '手动上报（含抖动记录）')
    assert.ok(s.headline.includes('抖动分 0.13（有点抖）'), s.headline)
    assert.ok(s.headline.includes('共 7 次偏移'), s.headline)
    assert.ok(s.headline.includes('挪得最多的是 div.flex.gap-2 ^task-strip'), s.headline)
    assert.ok(s.detail.includes('页面 /s/x') && s.detail.includes('开关 trace、jank'), s.detail)
    // 版本不对 / 不是对象：按普通手动上报写
    for (const bad of [null, 'x', 3, [], { v: 2 }]) {
      const n = summarizeReport(item('manual', { path: '/s/x', jank: bad }))
      assert.equal(n.kindLabel, '手动上报', JSON.stringify(bad))
      assert.equal(n.headline, '/s/x')
    }
    // 只有 manual 才认 jank 字段
    assert.equal(summarizeReport(item('crash-suspect', { reason: 'same-tab', jank })).kindLabel, '页面自查：疑似崩溃')
    // 浏览器不支持版面偏移时，摘要直说记不了
    const off = summarizeReport(item('manual', { jank: { ...jank, ok: false, count: 0, cls: 0, culprits: [] } }))
    assert.ok(off.headline.includes('不提供版面偏移记录'), off.headline)
  })

  it('手动上报不算崩溃（tone = info）；payload 不是对象 / 缺字段也不抛错', () => {
    assert.equal(summarizeReport(item('manual', { path: '/' })).tone, 'info')
    const weird = { ...item('manual', {}), payload: null as unknown as Record<string, unknown> }
    assert.doesNotThrow(() => summarizeReport(weird))
    assert.doesNotThrow(() => summarizeReport(item('browser-crash', { crash_report_api: 'x', extra_keys: 'y', age_ms: 'z' })))
  })

  it('reportForCopy 是完整条目的 JSON', () => {
    const r = item('browser-crash', { reason: 'oom' })
    assert.deepEqual(JSON.parse(reportForCopy(r)), r)
  })
})
