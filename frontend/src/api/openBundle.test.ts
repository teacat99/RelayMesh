// 运行：pnpm --dir frontend run test:unit
// 会话切换的合并请求（#365 三期 S9）：把同一个窗口里同一个工作流的小 GET 打成一个包，包里每一项还原成与单独请求同形状的响应。
// 用真实的 axios 实例 + 假适配器（它同时扮演「服务端」：按项返回 200 / 304 / 失败），所以拦截器、transformResponse、AxiosError 的形状都是真的；
// 计时器、时钟、灰度开关存储全部注入，测试不真等。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { beforeEach, describe, it } from 'node:test'

import axios, { AxiosError, AxiosHeaders } from 'axios'
import type { AxiosAdapter, AxiosInstance, AxiosResponse, InternalAxiosRequestConfig } from 'axios'

import {
  BREAKER_LONG_MS,
  BREAKER_SHORT_MS,
  BUNDLE_MAX_ETAG,
  BUNDLE_MAX_PARTS,
  BUNDLE_MAX_SUB_QUERY,
  BUNDLE_MAX_URL_LENGTH,
  BUNDLE_PART_NAMES,
  BUNDLE_SWITCH_KEY,
  bundleStatsSnapshot,
  bundleTargetOf,
  installBundleStats,
  installOpenBundle,
  isBundleSafeQuery,
  resetBundleStats,
  type BundleStatsHandle,
  type OpenBundleHandle,
  type OpenBundleOptions,
} from './openBundle'
import { installResilience } from './resilience'

// ── 夹具 ───────────────────────────────────────────────────

interface Call {
  kind: 'bundle' | 'single'
  /** 单独请求：地址（含查询串）；包：包地址。 */
  uri: string
  /** 包里各项（p = 子路径[?查询]，e = 页面带的 ETag）。 */
  q?: Array<{ p: string; e?: string }>
  config: InternalAxiosRequestConfig
}

interface ServerPart {
  /** 空串 = 这一项没有 ETag（永远 200）。 */
  etag: string
  body: unknown
}

type BundleFailure = 'network' | 400 | 403 | 404 | 405 | 500 | 401 | 'garbage' | 'badVersion' | 'shortParts' | 'badPart' | 'throwOnData'

interface FakeServer {
  parts: Map<string, ServerPart>
  /** 这些项在包里回指定状态码（单独请求仍正常）。 */
  partStatus: Map<string, number>
  /** 这些项在包里原样回这个对象（构造畸形的项）。 */
  partRaw: Map<string, unknown>
  /** 前这么多个单独请求回 500。 */
  failSingles: number
  bundleFailure?: BundleFailure
  /** 包的响应头（如 x-renewed-token）。 */
  bundleHeaders: Record<string, string>
  /** 设了就让包的响应停在「已发出、没回来」，直到它 resolve。 */
  holdBundle?: Promise<void>
  /** 设了就让每个单独请求停在「服务端处理中」，直到它 resolve（用来量并发）。 */
  holdSingle?: () => Promise<void>
  inFlight: number
  maxInFlight: number
}

function okRes(config: InternalAxiosRequestConfig, data: unknown, headers: Record<string, string> = {}): AxiosResponse {
  return { data: JSON.stringify(data), status: 200, statusText: 'OK', headers: new AxiosHeaders(headers), config, request: {} }
}

function httpErr(config: InternalAxiosRequestConfig, status: number): AxiosError {
  const response = { data: '', status, statusText: '', headers: new AxiosHeaders(), config }
  return new AxiosError(`Request failed with status code ${status}`, status >= 500 ? AxiosError.ERR_BAD_RESPONSE : AxiosError.ERR_BAD_REQUEST, config, {}, response)
}

interface Timer {
  id: number
  fn: () => void
  ms: number
  cleared: boolean
  fired: boolean
}

interface Rig {
  api: AxiosInstance
  handle: OpenBundleHandle
  server: FakeServer
  calls: Call[]
  timers: Timer[]
  /** 触发所有还没触发也没取消的计时器（窗口结束）。 */
  fire(): void
  advance(ms: number): void
  storage: { value: string | null }
}

function makeRig(opts: OpenBundleOptions = {}, install?: (api: AxiosInstance) => void): Rig {
  const server: FakeServer = { parts: new Map(), partStatus: new Map(), partRaw: new Map(), failSingles: 0, bundleHeaders: {}, inFlight: 0, maxInFlight: 0 }
  const calls: Call[] = []
  let api!: AxiosInstance
  const adapter: AxiosAdapter = async config => {
    const uri = api.getUri(config)
    if (String(config.url).includes('/open-bundle?q=')) {
      const raw = decodeURIComponent(uri.slice(uri.indexOf('?q=') + 3))
      const q = JSON.parse(raw) as Array<{ p: string; e?: string }>
      calls.push({ kind: 'bundle', uri, q, config })
      if (server.holdBundle) await server.holdBundle
      switch (server.bundleFailure) {
        case 'network':
          throw new AxiosError('Network Error', AxiosError.ERR_NETWORK, config, {})
        case 400:
        case 401:
        case 403:
        case 404:
        case 405:
        case 500:
          throw httpErr(config, server.bundleFailure)
        case 'garbage':
          return { data: 'not json at all', status: 200, statusText: 'OK', headers: new AxiosHeaders(), config, request: {} }
        case 'badVersion':
          return okRes(config, { v: 2, parts: q.map(() => ({ s: 200, b: '{}' })) })
        case 'shortParts':
          return okRes(config, { v: 1, parts: q.slice(1).map(() => ({ s: 200, b: '{}' })) })
        case 'badPart':
          return okRes(config, { v: 1, parts: q.map(() => ({ s: '200', b: '{}' })) })
        default:
      }
      // 适配器会就地改请求头（真实的 XHR 适配器就是这样）：包的请求头必须是副本，不能是调用方那份
      config.headers.set('X-Adapter-Touched', '1')
      const parts = q.map(r => {
        if (server.partRaw.has(r.p)) return server.partRaw.get(r.p) as object
        const forced = server.partStatus.get(r.p)
        if (forced !== undefined) return forced === 503 ? { s: 503, ra: '2' } : { s: forced }
        const sp = server.parts.get(r.p)
        if (!sp) return { s: 404 }
        if (sp.etag !== '' && r.e === sp.etag) return { s: 304, e: sp.etag }
        return sp.etag !== '' ? { s: 200, e: sp.etag, b: JSON.stringify(sp.body) } : { s: 200, b: JSON.stringify(sp.body) }
      })
      const res = okRes(config, { v: 1, parts }, server.bundleHeaders)
      if (server.bundleFailure === 'throwOnData') {
        return Object.defineProperty({ ...res }, 'data', {
          get() {
            throw new Error('boom')
          },
        }) as AxiosResponse
      }
      return res
    }
    calls.push({ kind: 'single', uri, config })
    server.inFlight++
    server.maxInFlight = Math.max(server.maxInFlight, server.inFlight)
    try {
      if (server.holdSingle) await server.holdSingle()
    } finally {
      server.inFlight--
    }
    if (server.failSingles > 0) {
      server.failSingles--
      throw httpErr(config, 500)
    }
    const key = uri.replace(/^\/api\/v1\/workflows\/[^/]+\//, '')
    const sp = server.parts.get(key)
    if (!sp) throw httpErr(config, 404)
    return okRes(config, sp.body, sp.etag ? { etag: sp.etag } : {})
  }
  api = axios.create({ baseURL: '/api/v1', timeout: 15000, adapter })
  installResilience(api, { sleep: async () => {}, random: () => 0.5 })
  install?.(api)

  const timers: Timer[] = []
  let clock = 1_000_000
  const storage = { value: null as string | null }
  const handle = installOpenBundle(api, {
    now: () => clock,
    setTimer: (fn, ms) => {
      const t: Timer = { id: timers.length + 1, fn, ms, cleared: false, fired: false }
      timers.push(t)
      return t.id
    },
    clearTimer: h => {
      const t = timers.find(x => x.id === h)
      if (t) t.cleared = true
    },
    storage: { getItem: k => (k === BUNDLE_SWITCH_KEY ? storage.value : null) },
    ...opts,
  })
  return {
    api,
    handle,
    server,
    calls,
    timers,
    fire() {
      for (const t of timers) {
        if (!t.cleared && !t.fired) {
          t.fired = true
          t.fn()
        }
      }
    },
    advance(ms) {
      clock += ms
    },
    storage,
  }
}

/** 让所有已排好的微任务与 setImmediate 回调都跑完（请求拦截器是异步链，适配器要过几轮才会被调用）。 */
async function settle(rounds = 8) {
  for (let i = 0; i < rounds; i++) await new Promise<void>(r => setImmediate(r))
}

const W = '/workflows/wf1'

function seed(rig: Rig, entries: Record<string, ServerPart>) {
  for (const [k, v] of Object.entries(entries)) rig.server.parts.set(k, v)
}

const bundleCalls = (rig: Rig) => rig.calls.filter(c => c.kind === 'bundle')
const singleCalls = (rig: Rig) => rig.calls.filter(c => c.kind === 'single')

async function rejection(p: Promise<unknown>): Promise<unknown> {
  try {
    await p
  } catch (e) {
    return e
  }
  assert.fail('应当失败却成功了')
}

beforeEach(() => {
  resetBundleStats()
})

// ── 哪些请求能进包 ─────────────────────────────────────────────

describe('bundleTargetOf：哪些请求能进包', () => {
  const api = axios.create({ baseURL: '/api/v1' })
  const cfg = (c: Record<string, unknown>) => ({ method: 'get', baseURL: '/api/v1', headers: new AxiosHeaders({ Authorization: 'Bearer t' }), ...c }) as unknown as InternalAxiosRequestConfig

  it('白名单里的子资源（含查询串 / params / 带斜杠的名字）都认', () => {
    for (const name of BUNDLE_PART_NAMES) {
      const t = bundleTargetOf(api, cfg({ url: `/workflows/wf1/${name}` }))
      assert.ok(t, name)
      assert.equal(t.name, name)
      assert.equal(t.workflow, 'wf1')
      assert.equal(t.query, '')
      assert.equal(t.part, name)
    }
    const a = bundleTargetOf(api, cfg({ url: '/workflows/wf1/work-updates', params: { limit: 60, after: 'x y' } }))
    assert.equal(a?.query, 'limit=60&after=x+y')
    assert.equal(a?.part, 'work-updates?limit=60&after=x+y')
    const b = bundleTargetOf(api, cfg({ url: '/workflows/wf1/checkpoints?limit=5' }))
    assert.equal(b?.query, 'limit=5')
    const c = bundleTargetOf(api, cfg({ url: `/workflows/${encodeURIComponent('a/b c')}/docs` }))
    assert.equal(c?.workflow, 'a%2Fb%20c')
  })

  it('隔离键里有 baseURL、工作流与 Authorization', () => {
    const other = bundleTargetOf(api, cfg({ url: '/workflows/wf1/docs', baseURL: '/other/v2' }))
    assert.ok(other, '换了 baseURL 仍然认')
    assert.notEqual(other.scope, bundleTargetOf(api, cfg({ url: '/workflows/wf1/docs' }))?.scope, 'baseURL 不同的请求不进同一个包')
    const t1 = bundleTargetOf(api, cfg({ url: '/workflows/wf1/docs' }))
    const t2 = bundleTargetOf(api, cfg({ url: '/workflows/wf2/docs' }))
    const t3 = bundleTargetOf(api, cfg({ url: '/workflows/wf1/docs', headers: new AxiosHeaders({ Authorization: 'Bearer other' }) }))
    assert.notEqual(t1?.scope, t2?.scope)
    assert.notEqual(t1?.scope, t3?.scope)
    assert.equal(t1?.scope, bundleTargetOf(api, cfg({ url: '/workflows/wf1/docs' }))?.scope)
  })

  it('不在白名单 / 不是 GET / 要取消 / 自带条件头 / 自定义状态判定 / 二进制响应 / 绝对地址：都不进包', () => {
    const no = (c: Record<string, unknown>, why: string) => assert.equal(bundleTargetOf(api, cfg(c)), null, why)
    no({ url: '/workflows/wf1/work-items' }, '不在白名单')
    no({ url: '/workflows/wf1/sessions' }, '会话整表不进包')
    no({ url: '/workflows/wf1/sessions/bodies' }, 'bodies 不进包')
    no({ url: '/workflows/wf1/docs/content' }, '名字只认完整匹配')
    no({ url: '/workflows/wf1/docs/export.zip' }, '导出不进包')
    no({ url: '/workflows/wf1/draft-images/abc' }, '单张草稿图不进包')
    no({ url: '/workflows/wf1/docs/search' }, '搜索不进包')
    no({ url: '/workflows/wf1/Docs' }, '大小写敏感')
    no({ url: '/workflows/wf1/open-bundle' }, '包自己不进包')
    no({ url: '/workflows/wf1' }, '没有子路径')
    no({ url: '/workflows//docs' }, '工作流为空')
    no({ url: '/groups' }, '别的接口')
    no({ url: '/workflows/wf1/docs', method: 'post' }, 'POST')
    no({ url: '/workflows/wf1/docs', method: 'delete' }, 'DELETE')
    no({ url: '/workflows/wf1/docs', data: { a: 1 } }, '带请求体')
    no({ url: '/workflows/wf1/docs', signal: new AbortController().signal }, '可取消')
    no({ url: '/workflows/wf1/docs', onDownloadProgress: () => {} }, '有进度回调')
    no({ url: '/workflows/wf1/docs', onUploadProgress: () => {} }, '有上传进度回调')
    no({ url: '/workflows/wf1/docs', cancelToken: axios.CancelToken.source().token }, '用旧式取消令牌')
    no({ url: '/zzz/workflows/wf1/docs' }, '路径必须从 /workflows 开头')
    no({ url: '/workflows/wf1/docs', headers: new AxiosHeaders({ 'If-Modified-Since': 'Wed, 21 Oct 2015 07:28:00 GMT' }) }, '自己带 If-Modified-Since')
    no({ url: '/workflows/wf1/docs', responseType: 'blob' }, '二进制响应')
    no({ url: '/workflows/wf1/docs', responseType: 'arraybuffer' }, '二进制响应')
    no({ url: '/workflows/wf1/docs', validateStatus: () => true }, '自定义状态判定')
    no({ url: '/workflows/wf1/docs', headers: new AxiosHeaders({ 'If-None-Match': 'W/"x"' }) }, '自己带 If-None-Match')
    no({ url: '/workflows/wf1/docs', headers: new AxiosHeaders({ 'X-Terminal-Unlock': 'u' }) }, '带终端解锁头')
    no({ url: 'https://other.example.com/api/v1/workflows/wf1/docs' }, '别的域名')
    no({ url: '//other.example.com/api/v1/workflows/wf1/docs' }, '协议相对地址')
  })

  it('responseType 为 json / text 仍然认；自定义状态判定等于实例默认值也认', () => {
    assert.ok(bundleTargetOf(api, cfg({ url: '/workflows/wf1/docs', responseType: 'json' })))
    assert.ok(bundleTargetOf(api, cfg({ url: '/workflows/wf1/docs', responseType: 'text' })))
    assert.ok(bundleTargetOf(api, cfg({ url: '/workflows/wf1/docs', validateStatus: api.defaults.validateStatus })))
  })

  it('查询串不安全（空白 / 井号 / 分号 / 坏转义 / 太长）不进包', () => {
    assert.equal(isBundleSafeQuery('a=1&b=%E4%B8%AD'), true)
    assert.equal(isBundleSafeQuery(''), true)
    assert.equal(isBundleSafeQuery('a=b c'), false)
    assert.equal(isBundleSafeQuery('a=b#c'), false)
    assert.equal(isBundleSafeQuery('a=1;b=2'), false)
    assert.equal(isBundleSafeQuery('a=%zz'), false)
    assert.equal(isBundleSafeQuery('a=%4'), false)
    assert.equal(isBundleSafeQuery('a=\u0001'), false)
    assert.equal(isBundleSafeQuery('a=中文'), false)
    assert.equal(isBundleSafeQuery('a=\u007f'), false)
    assert.equal(isBundleSafeQuery('a=' + 'x'.repeat(BUNDLE_MAX_SUB_QUERY - 2)), true, '恰好在上限上')
    assert.equal(isBundleSafeQuery('a=' + 'x'.repeat(BUNDLE_MAX_SUB_QUERY - 1)), false, '超过上限一个字符')
    assert.equal(bundleTargetOf(api, cfg({ url: '/workflows/wf1/docs?q=a;b' })), null)
    assert.equal(bundleTargetOf(api, cfg({ url: '/workflows/wf1/docs', params: { q: '%zz' } }))?.query, 'q=%25zz', 'axios 会把 % 编码掉，所以是安全的')
  })
})

// ── 打包与还原 ─────────────────────────────────────────────────

describe('合并请求：窗口内的小 GET 打成一个包', () => {
  it('窗口内两项以上 → 只发一个包；每个调用方各拿到自己解析的一份、形状与单独请求相同', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: 'W/"d1"', body: { items: [{ id: 1 }] } }, prompts: { etag: '', body: { prompts: ['a'] } } })
    const pa = rig.api.get(`${W}/docs`)
    const pb = rig.api.get(`${W}/prompts`)
    await settle()
    assert.equal(rig.calls.length, 0, '窗口没结束之前什么都不发')
    assert.equal(rig.timers.length, 1)
    assert.equal(rig.timers[0].ms, 10)
    rig.fire()
    const [a, b] = await Promise.all([pa, pb])
    assert.equal(bundleCalls(rig).length, 1)
    assert.equal(singleCalls(rig).length, 0)
    assert.deepEqual(bundleCalls(rig)[0].q, [{ p: 'docs' }, { p: 'prompts' }])
    assert.deepEqual(a.data, { items: [{ id: 1 }] })
    assert.deepEqual(b.data, { prompts: ['a'] })
    assert.equal(a.status, 200)
    assert.equal(a.headers.etag, 'W/"d1"')
    assert.equal(b.headers.etag, undefined)
    assert.equal(a.config.url, `${W}/docs`, '响应里的 config 是各自的')
    assert.equal(b.config.url, `${W}/prompts`)
    const st = bundleStatsSnapshot()
    assert.equal(st.batches, 1)
    assert.equal(st.parts, 2)
    assert.equal(st.saved, 1)
    assert.equal(st.fresh, 2)
  })

  it('窗口里只有一项 → 原样单独发（没有合并的收益）', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: 'W/"d1"', body: { items: [] } } })
    const p = rig.api.get(`${W}/docs`)
    await settle()
    rig.fire()
    const r = await p
    assert.deepEqual(r.data, { items: [] })
    assert.equal(bundleCalls(rig).length, 0)
    assert.equal(singleCalls(rig).length, 1)
    assert.equal(bundleStatsSnapshot().lone, 1)
  })

  it('同一个窗口里同一地址的重复请求合成一项；每个调用方拿到的是各自的对象（改一个不影响另一个）', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: 'W/"d1"', body: { items: [{ id: 1 }] } }, prompts: { etag: '', body: { prompts: [] } } })
    const p1 = rig.api.get(`${W}/docs`)
    const p2 = rig.api.get(`${W}/docs`)
    const p3 = rig.api.get(`${W}/prompts`)
    await settle()
    rig.fire()
    const [r1, r2, r3] = await Promise.all([p1, p2, p3])
    assert.equal(bundleCalls(rig)[0].q?.length, 2, '重复的 docs 合成一项')
    assert.deepEqual(r1.data, r2.data)
    assert.notEqual(r1.data, r2.data, '不是同一个对象')
    ;(r1.data as { items: Array<{ id: number }> }).items.push({ id: 99 })
    assert.equal((r2.data as { items: unknown[] }).items.length, 1)
    assert.deepEqual(r3.data, { prompts: [] })
    const st = bundleStatsSnapshot()
    assert.equal(st.merged, 1)
    assert.equal(st.saved, 2, '三个调用方只花了一个包')
  })

  it('只有重复请求（同一项）→ 单独发一次、结果各自解析，响应里是各自的 config', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: 'W/"d1"', body: { items: [1] } } })
    const p1 = rig.api.get(`${W}/docs`, { headers: { 'X-Tag': 'one' } })
    const p2 = rig.api.get(`${W}/docs`, { headers: { 'X-Tag': 'two' } })
    await settle()
    rig.fire()
    const [r1, r2] = await Promise.all([p1, p2])
    assert.equal(singleCalls(rig).length, 1)
    assert.deepEqual(r1.data, r2.data)
    assert.notEqual(r1.data, r2.data)
    assert.equal(r1.config.headers.get('X-Tag'), 'one')
    assert.equal(r2.config.headers.get('X-Tag'), 'two')
  })

  it('只有重复请求、领头的单独请求失败：失败只属于领头，搭车的各自再发一次', async () => {
    const rig = makeRig()
    seed(rig, { prompts: { etag: '', body: { p: 1 } } }) // prompts 不是重 GET，抗压层不会替它重试
    rig.server.failSingles = 1
    const p1 = rig.api.get(`${W}/prompts`)
    const p2 = rig.api.get(`${W}/prompts`)
    await settle()
    rig.fire()
    const e = (await rejection(p1)) as AxiosError
    assert.equal(e.response?.status, 500)
    assert.deepEqual((await p2).data, { p: 1 })
    assert.equal(singleCalls(rig).length, 2)
    assert.equal(bundleStatsSnapshot().fallback, 1)
  })

  it('查询串（含 params）原样进包；不同查询串是不同的项', async () => {
    const rig = makeRig()
    seed(rig, {
      'work-updates?limit=60': { etag: 'W/"w1"', body: { updates: [] } },
      'work-updates?limit=5': { etag: 'W/"w2"', body: { updates: [1] } },
    })
    const pa = rig.api.get(`${W}/work-updates`, { params: { limit: 60 } })
    const pb = rig.api.get(`${W}/work-updates?limit=5`)
    await settle()
    rig.fire()
    const [a, b] = await Promise.all([pa, pb])
    assert.deepEqual(bundleCalls(rig)[0].q?.map(r => r.p), ['work-updates?limit=60', 'work-updates?limit=5'])
    assert.deepEqual(a.data, { updates: [] })
    assert.deepEqual(b.data, { updates: [1] })
  })

  it('不同的人 / 不同的工作流永远不进同一个包', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: '', body: 1 }, prompts: { etag: '', body: 2 } })
    const ps = [
      rig.api.get('/workflows/wf1/docs'),
      rig.api.get('/workflows/wf1/prompts'),
      rig.api.get('/workflows/wf2/docs'),
      rig.api.get('/workflows/wf2/prompts'),
      rig.api.get('/workflows/wf1/docs', { headers: { Authorization: 'Bearer other' } }),
      rig.api.get('/workflows/wf1/prompts', { headers: { Authorization: 'Bearer other' } }),
    ]
    await settle()
    rig.fire()
    await Promise.all(ps)
    const bs = bundleCalls(rig)
    assert.equal(bs.length, 3, '三个范围各一个包')
    assert.equal(singleCalls(rig).length, 0)
    const urls = bs.map(b => b.uri.split('/open-bundle')[0]).sort()
    assert.deepEqual(urls, ['/api/v1/workflows/wf1', '/api/v1/workflows/wf1', '/api/v1/workflows/wf2'])
    const auths = bs.map(b => String(b.config.headers.get('Authorization') ?? '')).sort()
    assert.deepEqual(auths, ['', '', 'Bearer other'])
  })

  it('一个包最多 BUNDLE_MAX_PARTS 项：满了立刻发，多出来的进下一个包', async () => {
    const rig = makeRig()
    for (let i = 1; i <= BUNDLE_MAX_PARTS + 1; i++) seed(rig, { [`work-updates?limit=${i}`]: { etag: '', body: i } })
    const ps: Array<Promise<AxiosResponse>> = []
    for (let i = 1; i <= BUNDLE_MAX_PARTS + 1; i++) ps.push(rig.api.get(`${W}/work-updates`, { params: { limit: i } }))
    await settle()
    assert.equal(bundleCalls(rig).length, 1, '满 16 项不等窗口')
    assert.equal(bundleCalls(rig)[0].q?.length, BUNDLE_MAX_PARTS)
    rig.fire()
    const rs = await Promise.all(ps)
    assert.deepEqual(rs.map(r => r.data), Array.from({ length: BUNDLE_MAX_PARTS + 1 }, (_, i) => i + 1))
    assert.equal(singleCalls(rig).length, 1, '第 17 项自己一个窗口，只有一项就单独发')
    assert.equal(bundleCalls(rig).length, 1, '满了立刻发的那个包不会因为窗口计时器又发一遍')
  })

  it('包的请求头是副本、不带调用方的取消 / 进度 / 请求体；超时用包自己的', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: '', body: 1 }, prompts: { etag: '', body: 2 } })
    const p1 = rig.api.get(`${W}/docs`, { headers: { 'X-Tag': 'one' } })
    const p2 = rig.api.get(`${W}/prompts`, { headers: { 'X-Tag': 'two' } })
    await settle()
    rig.fire()
    const [r1, r2] = await Promise.all([p1, p2])
    const cfg = bundleCalls(rig)[0].config
    assert.equal(cfg.method, 'get')
    assert.equal(cfg.params, undefined)
    assert.equal(cfg.data, undefined)
    assert.equal(cfg.timeout, 35_000)
    assert.equal(cfg.signal, undefined)
    assert.equal(r1.config.headers.get('X-Tag'), 'one', '各调用方的 config 不被包改写')
    assert.equal(r1.config.headers.get('X-Adapter-Touched'), undefined, '适配器就地改的是包自己的请求头副本')
    assert.equal(r2.config.headers.get('X-Adapter-Touched'), undefined)
    assert.equal(r2.config.headers.get('X-Tag'), 'two')
  })

  it('滑动续期的新令牌头（x-renewed-token）随每一项的响应交给拦截器', async () => {
    const seen: string[] = []
    const rig = makeRig({}, api => {
      api.interceptors.response.use(r => {
        const t = (r.headers as AxiosHeaders).get('x-renewed-token')
        if (t) seen.push(String(t))
        return r
      })
    })
    rig.server.bundleHeaders['x-renewed-token'] = 'new-token'
    seed(rig, { docs: { etag: '', body: 1 }, prompts: { etag: '', body: 2 } })
    const ps = [rig.api.get(`${W}/docs`), rig.api.get(`${W}/prompts`)]
    await settle()
    rig.fire()
    await Promise.all(ps)
    assert.deepEqual(seen, ['new-token', 'new-token'])
  })

  it('响应拦截器与请求拦截器照常对每个调用方各走一遍（包不影响拦截器的记账）', async () => {
    let req = 0
    let res = 0
    const rig = makeRig({}, api => {
      api.interceptors.request.use(c => {
        req++
        return c
      })
      api.interceptors.response.use(r => {
        res++
        return r
      })
    })
    seed(rig, { docs: { etag: '', body: 1 }, prompts: { etag: '', body: 2 }, inbox: { etag: '', body: 3 } })
    const ps = [rig.api.get(`${W}/docs`), rig.api.get(`${W}/prompts`), rig.api.get(`${W}/inbox`)]
    await settle()
    rig.fire()
    await Promise.all(ps)
    assert.equal(req, 3)
    assert.equal(res, 3)
    assert.equal(bundleCalls(rig).length, 1)
  })
})

// ── 页面自己的 ETag 缓存 ─────────────────────────────────────────

describe('ETag：下一次打包带上、服务端确认没变才复用', () => {
  async function round(rig: Rig, names: string[]): Promise<AxiosResponse[]> {
    const ps = names.map(n => rig.api.get(`${W}/${n}`))
    await settle()
    rig.fire()
    return Promise.all(ps)
  }

  it('第二次带上 ETag；服务端回 304 就用手里那份文本（每次都是新解析的对象）；变了就拿新的', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: 'W/"d1"', body: { v: 1 } }, prompts: { etag: '', body: { p: 1 } }, checkpoints: { etag: 'W/"c1"', body: { c: 1 } } })
    const [d1] = await round(rig, ['docs', 'prompts', 'checkpoints'])
    assert.deepEqual(bundleCalls(rig)[0].q, [{ p: 'docs' }, { p: 'prompts' }, { p: 'checkpoints' }], '第一次没有可带的 ETag')

    const [d2, p2, c2] = await round(rig, ['docs', 'prompts', 'checkpoints'])
    assert.deepEqual(bundleCalls(rig)[1].q, [{ p: 'docs', e: 'W/"d1"' }, { p: 'prompts' }, { p: 'checkpoints', e: 'W/"c1"' }], '只给有 ETag 的项带')
    assert.deepEqual(d2.data, { v: 1 })
    assert.notEqual(d2.data, d1.data, '304 复用的是文本，对象是新解析的')
    assert.deepEqual(p2.data, { p: 1 })
    assert.deepEqual(c2.data, { c: 1 })
    assert.equal(d2.headers.etag, 'W/"d1"')
    assert.equal(bundleStatsSnapshot().reused, 2)

    rig.server.parts.set('docs', { etag: 'W/"d2"', body: { v: 2 } })
    const [d3] = await round(rig, ['docs', 'prompts', 'checkpoints'])
    assert.deepEqual(bundleCalls(rig)[2].q?.[0], { p: 'docs', e: 'W/"d1"' })
    assert.deepEqual(d3.data, { v: 2 }, '内容变了不能再用旧的')
    assert.equal(d3.headers.etag, 'W/"d2"')
    const [d4] = await round(rig, ['docs', 'prompts', 'checkpoints'])
    assert.deepEqual(bundleCalls(rig)[3].q?.[0], { p: 'docs', e: 'W/"d2"' }, '下一次带的是最新的 ETag')
    assert.deepEqual(d4.data, { v: 2 })
    assert.equal(bundleStatsSnapshot().reused, 5, '第 2 轮复用 2 项；第 3 轮只有 checkpoints 复用（docs 变了、prompts 没有 ETag）；第 4 轮复用 docs 与 checkpoints')
  })

  it('不同的人 / 不同的工作流各有各的缓存，互不串用', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: 'W/"d1"', body: { v: 1 } }, prompts: { etag: '', body: 0 } })
    await round(rig, ['docs', 'prompts'])
    // 另一个工作流：不带 e
    const ps = [rig.api.get('/workflows/wf2/docs'), rig.api.get('/workflows/wf2/prompts')]
    await settle()
    rig.fire()
    await Promise.all(ps)
    assert.deepEqual(bundleCalls(rig)[1].q, [{ p: 'docs' }, { p: 'prompts' }])
    // 另一个人：不带 e
    const qs = [rig.api.get(`${W}/docs`, { headers: { Authorization: 'Bearer other' } }), rig.api.get(`${W}/prompts`, { headers: { Authorization: 'Bearer other' } })]
    await settle()
    rig.fire()
    await Promise.all(qs)
    assert.deepEqual(bundleCalls(rig)[2].q, [{ p: 'docs' }, { p: 'prompts' }])
  })

  it('304 只认发出时手里的那份：回包前缓存被清掉也照常还原', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: 'W/"d1"', body: { v: 1 } }, prompts: { etag: '', body: 0 } })
    await round(rig, ['docs', 'prompts'])
    const ps = [rig.api.get(`${W}/docs`), rig.api.get(`${W}/prompts`)]
    await settle()
    rig.fire()
    rig.handle.clearCache()
    const [d] = await Promise.all(ps)
    assert.deepEqual(d.data, { v: 1 })
    assert.equal(bundleStatsSnapshot().reused, 1)
  })

  it('服务端回 304 但 ETag 对不上（或页面压根没带）→ 不信，回退成单独请求', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: 'W/"d1"', body: { v: 1 } }, prompts: { etag: '', body: 0 } })
    rig.server.partStatus.set('docs', 304)
    const [d] = await round(rig, ['docs', 'prompts'])
    assert.deepEqual(d.data, { v: 1 })
    assert.equal(singleCalls(rig).length, 1, 'docs 没有可对的 ETag，这次 304 不被信任，走单独请求')
    assert.equal(bundleStatsSnapshot().fallback, 1)
  })

  it('ETag 太长（超过上限）的不带、不记；恰好在上限上的照常带', async () => {
    const rig = makeRig()
    const exact = `W/"${'x'.repeat(BUNDLE_MAX_ETAG - 4)}"`
    const tooLong = `W/"${'y'.repeat(BUNDLE_MAX_ETAG - 3)}"`
    assert.equal(exact.length, BUNDLE_MAX_ETAG)
    assert.equal(tooLong.length, BUNDLE_MAX_ETAG + 1)
    seed(rig, { docs: { etag: exact, body: 1 }, confirms: { etag: tooLong, body: 2 }, prompts: { etag: '', body: 3 } })
    await round(rig, ['docs', 'confirms', 'prompts'])
    await round(rig, ['docs', 'confirms', 'prompts'])
    assert.deepEqual(bundleCalls(rig)[1].q, [{ p: 'docs', e: exact }, { p: 'confirms' }, { p: 'prompts' }])
  })

  it('最近用过的不先丢：打包时被带上的 ETag 算「刚用过」', async () => {
    const rig = makeRig({ maxEntries: 2 })
    seed(rig, { docs: { etag: 'W/"d"', body: 1 }, confirms: { etag: 'W/"c"', body: 2 }, checkpoints: { etag: 'W/"k"', body: 3 } })
    await round(rig, ['docs', 'confirms']) // 缓存：docs, confirms
    await round(rig, ['docs', 'checkpoints']) // docs 被用到 → confirms 成了最久没用的；checkpoints 进来时挤掉它
    const third = await round(rig, ['docs', 'confirms', 'checkpoints'])
    assert.deepEqual(third.map(r => r.data), [1, 2, 3])
    assert.deepEqual(bundleCalls(rig)[2].q, [{ p: 'docs', e: 'W/"d"' }, { p: 'confirms' }, { p: 'checkpoints', e: 'W/"k"' }])
  })

  it('这一项这次没有 ETag 了（200 且不带）→ 旧的 ETag 作废，下次不再带', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: 'W/"d1"', body: 1 }, prompts: { etag: '', body: 2 } })
    await round(rig, ['docs', 'prompts'])
    rig.server.parts.set('docs', { etag: '', body: 11 })
    const second = await round(rig, ['docs', 'prompts'])
    assert.equal(second[0].data, 11)
    assert.deepEqual(bundleCalls(rig)[1].q?.[0], { p: 'docs', e: 'W/"d1"' })
    await round(rig, ['docs', 'prompts'])
    assert.deepEqual(bundleCalls(rig)[2].q?.[0], { p: 'docs' }, '没有 ETag 的项不带旧的')
  })

  it('页面带了 ETag、服务端回 304 却没有回同一个 ETag → 不信，回退成单独请求', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: 'W/"d1"', body: { v: 1 } }, prompts: { etag: '', body: 0 } })
    await round(rig, ['docs', 'prompts'])
    rig.server.partStatus.set('docs', 304)
    const [d] = await round(rig, ['docs', 'prompts'])
    assert.deepEqual(d.data, { v: 1 })
    assert.equal(singleCalls(rig).length, 1)
    assert.equal(bundleStatsSnapshot().reused, 0)
    assert.equal(bundleStatsSnapshot().fallback, 1)
  })

  it('页面没带 ETag、服务端却回了 304（哪怕 ETag 是空串）→ 没有可复用的，回退成单独请求，不出错', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: '', body: { v: 1 } }, prompts: { etag: '', body: 0 } })
    rig.server.partRaw.set('docs', { s: 304, e: '' })
    const [d] = await round(rig, ['docs', 'prompts'])
    assert.deepEqual(d.data, { v: 1 })
    assert.equal(singleCalls(rig).length, 1)
    assert.equal(bundleStatsSnapshot().failed, 0, '这是正常的回退，不是处理出错')
    assert.equal(bundleStatsSnapshot().fallback, 1)
  })

  it('覆盖同一项时旧的字符数要扣掉（不会越记越多、把自己挤掉）', async () => {
    const rig = makeRig({ maxChars: 30 })
    seed(rig, { prompts: { etag: '', body: 0 } })
    for (let i = 1; i <= 4; i++) {
      rig.server.parts.set('docs', { etag: `W/"v${i}"`, body: 'abcdefghij' }) // 正文文本 12 个字符
      await round(rig, ['docs', 'prompts'])
      assert.deepEqual(rig.handle.cacheSize(), { entries: 1, chars: 12 }, `第 ${i} 轮`)
    }
  })

  it('总字符数超过上限时，较早的先丢（哪怕每一份都不超过上限）', async () => {
    const rig = makeRig({ maxChars: 20 })
    seed(rig, {
      docs: { etag: 'W/"d"', body: 'abcdefghij' },
      confirms: { etag: 'W/"c"', body: 'abcdefghij' },
    })
    await round(rig, ['docs', 'confirms'])
    assert.deepEqual(rig.handle.cacheSize(), { entries: 1, chars: 12 }, '两份共 24 个字符超过 20：只留后来的')
    await round(rig, ['docs', 'confirms'])
    assert.deepEqual(bundleCalls(rig)[1].q, [{ p: 'docs' }, { p: 'confirms', e: 'W/"c"' }])
  })

  it('服务端回 200 却没有正文 → 回退成单独请求（不会交出空数据）', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: '', body: { v: 1 } }, prompts: { etag: '', body: 0 } })
    rig.server.partStatus.set('docs', 200)
    const [d] = await round(rig, ['docs', 'prompts'])
    assert.deepEqual(d.data, { v: 1 })
    assert.equal(singleCalls(rig).length, 1)
  })

  it('缓存有条数与总字符两道上限，最久没用的先丢', async () => {
    const rig = makeRig({ maxEntries: 2 })
    seed(rig, {
      docs: { etag: 'W/"d"', body: 1 },
      confirms: { etag: 'W/"c"', body: 2 },
      checkpoints: { etag: 'W/"k"', body: 3 },
    })
    await round(rig, ['docs', 'confirms', 'checkpoints'])
    assert.equal(rig.handle.cacheSize().entries, 2)
    await round(rig, ['docs', 'confirms', 'checkpoints'])
    // docs 最久没用，已被挤掉：第二次不带它的 e，带另外两项的
    assert.deepEqual(bundleCalls(rig)[1].q, [{ p: 'docs' }, { p: 'confirms', e: 'W/"c"' }, { p: 'checkpoints', e: 'W/"k"' }])

    const rig2 = makeRig({ maxChars: 12 })
    seed(rig2, { docs: { etag: 'W/"d"', body: 'x'.repeat(30) }, prompts: { etag: 'W/"p"', body: 1 } })
    await round(rig2, ['prompts', 'docs']) // 先记小的、后来的大的不能把它挤掉
    assert.equal(rig2.handle.cacheSize().entries, 1, '单份超过总上限的不记')
    assert.ok(rig2.handle.cacheSize().chars <= 12)
  })
})

// ── 失败一律回退 ─────────────────────────────────────────────────

describe('失败一律回退成单独请求', () => {
  async function round(rig: Rig, names: string[]): Promise<AxiosResponse[]> {
    const ps = names.map(n => rig.api.get(`${W}/${n}`))
    await settle()
    rig.fire()
    return Promise.all(ps)
  }

  it('某一项不是 200 / 304 → 只有这一项回退（走单独请求），其余照常从包里拿', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: '', body: { d: 1 } }, prompts: { etag: '', body: { p: 1 } }, inbox: { etag: '', body: { i: 1 } } })
    rig.server.partStatus.set('prompts', 503)
    const [d, p, i] = await round(rig, ['docs', 'prompts', 'inbox'])
    assert.deepEqual([d.data, p.data, i.data], [{ d: 1 }, { p: 1 }, { i: 1 }])
    assert.equal(bundleCalls(rig).length, 1)
    assert.deepEqual(singleCalls(rig).map(c => c.uri), ['/api/v1/workflows/wf1/prompts'])
    assert.equal(bundleStatsSnapshot().fallback, 1)
  })

  it('回退的单独请求如果也失败，调用方拿到的是单独请求自己的错误', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: '', body: 1 } }) // prompts 单独请求会 404
    rig.server.partStatus.set('prompts', 404)
    const ps = [rig.api.get(`${W}/docs`), rig.api.get(`${W}/prompts`)]
    await settle()
    rig.fire()
    const e = (await rejection(ps[1])) as AxiosError
    assert.equal(e.response?.status, 404)
    assert.equal((await ps[0]).data, 1)
  })

  it('包整体失败（网络 / 500）→ 全部回退；断路器 60 秒内不再打包，过期后再试', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: '', body: 1 }, prompts: { etag: '', body: 2 } })
    rig.server.bundleFailure = 500
    const rs = await round(rig, ['docs', 'prompts'])
    assert.deepEqual(rs.map(r => r.data), [1, 2], '调用方照样拿到数据')
    assert.equal(bundleCalls(rig).length, 1)
    assert.equal(singleCalls(rig).length, 2)
    assert.equal(rig.handle.breakerLeftMs(), BREAKER_SHORT_MS)
    let st = bundleStatsSnapshot()
    assert.equal(st.failed, 1)
    assert.equal(st.tripped, 1)

    // 断路器期间：根本不进窗口，直接单独发
    const timersBefore = rig.timers.length
    const rs2 = await Promise.all([rig.api.get(`${W}/docs`), rig.api.get(`${W}/prompts`)])
    assert.deepEqual(rs2.map(r => r.data), [1, 2])
    assert.equal(rig.timers.length, timersBefore, '没有窗口')
    assert.equal(bundleCalls(rig).length, 1)
    assert.equal(bundleStatsSnapshot().bypassed, 2)

    rig.advance(BREAKER_SHORT_MS - 1)
    assert.equal(rig.handle.breakerLeftMs(), 1)
    rig.advance(1)
    assert.equal(rig.handle.breakerLeftMs(), 0)
    rig.server.bundleFailure = undefined
    const rs3 = await round(rig, ['docs', 'prompts'])
    assert.deepEqual(rs3.map(r => r.data), [1, 2])
    assert.equal(bundleCalls(rig).length, 2, '过期后又试了包')
    st = bundleStatsSnapshot()
    assert.equal(st.fresh, 2)
  })

  it('网络错误同样回退并短跳闸', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: '', body: 1 }, prompts: { etag: '', body: 2 } })
    rig.server.bundleFailure = 'network'
    const rs = await round(rig, ['docs', 'prompts'])
    assert.deepEqual(rs.map(r => r.data), [1, 2])
    assert.equal(rig.handle.breakerLeftMs(), BREAKER_SHORT_MS)
  })

  it('服务端不认识这个接口（404）→ 回退并长跳闸（10 分钟）', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: '', body: 1 }, prompts: { etag: '', body: 2 } })
    rig.server.bundleFailure = 404
    const rs = await round(rig, ['docs', 'prompts'])
    assert.deepEqual(rs.map(r => r.data), [1, 2])
    assert.equal(rig.handle.breakerLeftMs(), BREAKER_LONG_MS)
  })

  for (const status of [401, 403] as const) {
    it(`${status} 是登录 / 权限状态的事：回退照常走单独请求（由它去触发「未登录」处理），不跳闸`, async () => {
      const rig = makeRig()
      seed(rig, { docs: { etag: '', body: 1 }, prompts: { etag: '', body: 2 } })
      rig.server.bundleFailure = status
      const rs = await round(rig, ['docs', 'prompts'])
      assert.deepEqual(rs.map(r => r.data), [1, 2])
      assert.equal(rig.handle.breakerLeftMs(), 0)
      assert.equal(bundleStatsSnapshot().tripped, 0)
    })
  }

  for (const status of [400, 404, 405] as const) {
    it(`${status}：服务端不认识这个请求 → 长跳闸`, async () => {
      const rig = makeRig()
      seed(rig, { docs: { etag: '', body: 1 }, prompts: { etag: '', body: 2 } })
      rig.server.bundleFailure = status
      await round(rig, ['docs', 'prompts'])
      assert.equal(rig.handle.breakerLeftMs(), BREAKER_LONG_MS)
    })
  }

  for (const failure of ['garbage', 'badVersion', 'shortParts', 'badPart'] as const) {
    it(`包的响应形状不对（${failure}）→ 全部回退并长跳闸，不会拿错位的数据`, async () => {
      const rig = makeRig()
      seed(rig, { docs: { etag: '', body: { d: 1 } }, prompts: { etag: '', body: { p: 1 } } })
      rig.server.bundleFailure = failure
      const rs = await round(rig, ['docs', 'prompts'])
      assert.deepEqual(rs.map(r => r.data), [{ d: 1 }, { p: 1 }])
      assert.equal(singleCalls(rig).length, 2)
      assert.equal(rig.handle.breakerLeftMs(), BREAKER_LONG_MS)
    })
  }

  it('处理包的结果时无论出什么错，调用方都不会悬住：兜底回退成单独请求', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: '', body: { d: 1 } }, prompts: { etag: '', body: { p: 1 } } })
    rig.server.bundleFailure = 'throwOnData'
    const rs = await round(rig, ['docs', 'prompts'])
    assert.deepEqual(rs.map(r => r.data), [{ d: 1 }, { p: 1 }])
    assert.equal(singleCalls(rig).length, 2)
    assert.equal(bundleStatsSnapshot().failed, 1)
  })

  it('回退的单独请求仍走抗压层：并发闸照旧（重 GET 最多同时 3 个）', async () => {
    const rig = makeRig()
    const release: Array<() => void> = []
    rig.server.holdSingle = () => new Promise<void>(r => release.push(r))
    const names = ['docs', 'confirms', 'confirms/board', 'work-updates', 'inbox', 'branch-feed']
    for (const n of names) seed(rig, { [n]: { etag: '', body: n } })
    rig.server.bundleFailure = 500
    const ps = names.map(n => rig.api.get(`${W}/${n}`))
    await settle()
    rig.fire()
    await settle(20)
    assert.equal(rig.server.maxInFlight, 3, `回退的重 GET 同时在飞的数量应正好顶到 3：${rig.server.maxInFlight}`)
    while (release.length) {
      release.shift()!()
      await settle(6)
    }
    const rs = await Promise.all(ps)
    assert.deepEqual(rs.map(r => r.data), names)
    assert.equal(rig.server.maxInFlight, 3)
  })
})

// ── 新鲜度与开关 ─────────────────────────────────────────────────

describe('新鲜度与开关', () => {
  it('不搭已经在飞的包：包发出之后新来的请求另开窗口、另发一个包', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: '', body: 1 }, prompts: { etag: '', body: 2 }, inbox: { etag: '', body: 3 }, drafts: { etag: '', body: 4 } })
    // 让第一个包停在「已发出、没回来」
    let release!: () => void
    rig.server.holdBundle = new Promise<void>(r => (release = r))
    const first = [rig.api.get(`${W}/docs`), rig.api.get(`${W}/prompts`)]
    await settle()
    rig.fire()
    await settle()
    assert.equal(bundleCalls(rig).length, 1, '第一个包已经发出、还没回来')
    const second = [rig.api.get(`${W}/inbox`), rig.api.get(`${W}/drafts`)]
    await settle()
    assert.equal(bundleCalls(rig).length, 1, '新请求不会搭进在飞的包，也不会立刻发')
    assert.equal(rig.timers.filter(t => !t.fired && !t.cleared).length, 1, '新请求有自己的窗口')
    rig.fire()
    await settle()
    assert.equal(bundleCalls(rig).length, 2, '窗口结束后另发一个包')
    release()
    await Promise.all([...first, ...second])
    assert.deepEqual(bundleCalls(rig)[0].q?.map(r => r.p), ['docs', 'prompts'])
    assert.deepEqual(bundleCalls(rig)[1].q?.map(r => r.p), ['inbox', 'drafts'])
  })

  it('灰度开关 relaymesh_open_bundle=0：完全不打包，行为与没装一样', async () => {
    const rig = makeRig()
    rig.storage.value = '0'
    seed(rig, { docs: { etag: '', body: 1 }, prompts: { etag: '', body: 2 } })
    const rs = await Promise.all([rig.api.get(`${W}/docs`), rig.api.get(`${W}/prompts`)])
    assert.deepEqual(rs.map(r => r.data), [1, 2])
    assert.equal(bundleCalls(rig).length, 0)
    assert.equal(singleCalls(rig).length, 2)
    assert.equal(rig.timers.length, 0)
    assert.equal(bundleStatsSnapshot().bypassed, 2)
    rig.storage.value = '1'
    const ps = [rig.api.get(`${W}/docs`), rig.api.get(`${W}/prompts`)]
    await settle()
    rig.fire()
    await Promise.all(ps)
    assert.equal(bundleCalls(rig).length, 1, '开关不是 0 就照常打包')
  })

  it('读存储抛异常（隐私模式等）按没关处理', async () => {
    const rig = makeRig({
      storage: {
        getItem() {
          throw new Error('denied')
        },
      },
    })
    seed(rig, { docs: { etag: '', body: 1 }, prompts: { etag: '', body: 2 } })
    const ps = [rig.api.get(`${W}/docs`), rig.api.get(`${W}/prompts`)]
    await settle()
    rig.fire()
    await Promise.all(ps)
    assert.equal(bundleCalls(rig).length, 1)
  })

  it('非白名单请求与写请求原样穿过，不进窗口', async () => {
    const rig = makeRig()
    seed(rig, { docs: { etag: '', body: 1 } })
    rig.server.parts.set('/api/v1/work-items', { etag: '', body: 'wi' }) // 非工作流子路径：单独请求的键是完整地址
    const r = await rig.api.get('/work-items')
    assert.equal(r.data, 'wi')
    assert.equal(rig.timers.length, 0)
    assert.equal(singleCalls(rig).length, 1)
    assert.equal(bundleStatsSnapshot().bypassed, 0, '不符合条件的请求不算被绕过')
  })

  it('包地址太长（很多项都带很长的查询串）→ 不打包，各自单独发', async () => {
    const rig = makeRig()
    const ps: Array<Promise<AxiosResponse>> = []
    for (let i = 0; i < 12; i++) {
      const q = `k=${String(i).padStart(2, '0')}${'x'.repeat(BUNDLE_MAX_SUB_QUERY - 6)}`
      seed(rig, { [`work-updates?${q}`]: { etag: '', body: i } })
      ps.push(rig.api.get(`${W}/work-updates?${q}`))
    }
    await settle()
    rig.fire()
    const rs = await Promise.all(ps)
    assert.deepEqual(rs.map(r => r.data), Array.from({ length: 12 }, (_, i) => i))
    assert.equal(bundleCalls(rig).length, 0)
    assert.equal(singleCalls(rig).length, 12)
    assert.ok(BUNDLE_MAX_URL_LENGTH < 8192)
  })
})

// ── 统计与与服务端的约定 ──────────────────────────────────────────

describe('统计与契约', () => {
  it('installBundleStats 把 snapshot / reset 挂到目标上；snapshot 是拷贝', () => {
    const target: { __rmBundleStats?: BundleStatsHandle } = {}
    const h = installBundleStats(target)
    assert.equal(target.__rmBundleStats, h)
    const s = bundleStatsSnapshot()
    s.batches = 99
    assert.equal(bundleStatsSnapshot().batches, 0)
    h.reset()
    assert.deepEqual(Object.values(bundleStatsSnapshot()).every(v => v === 0), true)
  })

  it('与服务端 internal/api/open_bundle.go 的白名单与上限一一对应（两边不一致就失败）', t => {
    const goPath = ['.', '..', join('..', '..')].map(rel => join(process.cwd(), rel, 'internal', 'api', 'open_bundle.go')).find(p => existsSync(p))
    if (!goPath) {
      t.skip('找不到 internal/api/open_bundle.go（只拿到了前端目录），跳过与服务端的核对')
      return
    }
    const src = readFileSync(goPath, 'utf8')
    const mapBody = /var bundleParts = map\[string\]struct\{\}\{([\s\S]*?)\n\}/.exec(src)
    assert.ok(mapBody, '找不到 bundleParts')
    const goNames = [...mapBody[1].matchAll(/"([^"]+)":/g)].map(m => m[1]).sort()
    assert.deepEqual([...BUNDLE_PART_NAMES].sort(), goNames, '白名单与服务端不一致')
    const num = (name: string): number => {
      const m = new RegExp(`${name}\\s*=\\s*([0-9<\\s]+)`).exec(src)
      assert.ok(m, `找不到 ${name}`)
      const [a, b] = m[1].split('<<').map(x => Number(x.trim()))
      return b === undefined ? a : a << b
    }
    assert.equal(num('bundleMaxParts'), BUNDLE_MAX_PARTS)
    assert.equal(num('bundleMaxSubQuery'), BUNDLE_MAX_SUB_QUERY)
    assert.equal(num('bundleMaxETag'), BUNDLE_MAX_ETAG)
    assert.equal(num('bundleVersion'), 1)
    assert.match(src, /bundleChildHeader = "X-Rm-Bundle-Child"/)
  })

  it('服务端的重接口清单里没有包本身（包是调度者，不占分道名额）', t => {
    const goPath = ['.', '..', join('..', '..')].map(rel => join(process.cwd(), rel, 'internal', 'api', 'lane.go')).find(p => existsSync(p))
    if (!goPath) {
      t.skip('找不到 internal/api/lane.go，跳过')
      return
    }
    assert.ok(!readFileSync(goPath, 'utf8').includes('open-bundle'))
  })
})
