// 运行：pnpm --dir frontend run test:unit
// 重 GET 的网页端抗压层（#350，Q262 a）：退避重试、并发上限、在途合并，以及「合并不读旧数据」的安全阀。
// 用真实的 axios 实例 + 假适配器，所以拦截器、transformResponse、AxiosError 的形状都是真的；睡眠与随机数、时钟注入，测试不真等。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

import axios, { AxiosError, AxiosHeaders, CanceledError } from 'axios'
import type { AxiosAdapter, AxiosInstance, InternalAxiosRequestConfig } from 'axios'

import {
  DEFINITIVE_503_CODES,
  Gate,
  HEAVY_GET_PATTERNS,
  HEAVY_TIMEOUT_MS,
  MAX_HEAVY_CONCURRENCY,
  MAX_RETRIES,
  MAX_RETRY_DELAY_MS,
  MIN_ATTEMPT_MS,
  RETRY_BASE_MS,
  RETRY_TOTAL_BUDGET_MS,
  backoffDelayMs,
  classifyFailure,
  currentDataEpoch,
  installResilience,
  isHeavyGetRequest,
  noteDataChanged,
  normalizeApiPath,
  parseRetryAfter,
  type ResilienceHandle,
  type ResilienceOptions,
} from './resilience'

// ── 夹具 ──────────────────────────────────────────────────────────────────

interface Call {
  n: number
  url: string
  timeout: number | undefined
  method: string
}

function okRes(config: InternalAxiosRequestConfig, data: unknown) {
  return { data: JSON.stringify(data), status: 200, statusText: 'OK', headers: new AxiosHeaders(), config, request: {} }
}

/** data 默认是空串；给了就当响应体：真实适配器抛出的错误里 response.data 还是原始文本（axios 在适配器之后才解析），所以夹具也给文本。 */
function httpErr(config: InternalAxiosRequestConfig, status: number, headers: Record<string, string> = {}, data: unknown = '') {
  const response = { data, status, statusText: '', headers: new AxiosHeaders(headers), config }
  return new AxiosError(`Request failed with status code ${status}`, status >= 500 ? AxiosError.ERR_BAD_RESPONSE : AxiosError.ERR_BAD_REQUEST, config, {}, response)
}

function netErr(config: InternalAxiosRequestConfig, code: string = AxiosError.ERR_NETWORK) {
  return new AxiosError(code === 'ECONNABORTED' ? 'timeout of 15000ms exceeded' : 'Network Error', code, config, {})
}

type Script = (call: Call, config: InternalAxiosRequestConfig) => unknown

interface Rig {
  api: AxiosInstance
  handle: ResilienceHandle
  calls: Call[]
  sleeps: number[]
  counts: { req: number; res: number }
}

function makeRig(script: Script, opts: ResilienceOptions = {}): Rig {
  const calls: Call[] = []
  const adapter: AxiosAdapter = async config => {
    const call: Call = { n: calls.length + 1, url: String(config.url), timeout: config.timeout, method: String(config.method) }
    calls.push(call)
    return okRes(config, await script(call, config))
  }
  const api = axios.create({ baseURL: '/api/v1', timeout: 15000, adapter })
  const sleeps: number[] = []
  const handle = installResilience(api, {
    sleep: async ms => {
      sleeps.push(ms)
    },
    random: () => 0.5,
    ...opts,
  })
  const counts = { req: 0, res: 0 }
  api.interceptors.request.use(c => {
    counts.req++
    return c
  })
  api.interceptors.response.use(
    r => {
      counts.res++
      return r
    },
    e => {
      counts.res++
      return Promise.reject(e)
    }
  )
  return { api, handle, calls, sleeps, counts }
}

function deferred<T = unknown>() {
  let resolve!: (v: T) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<T>((a, b) => {
    resolve = a
    reject = b
  })
  return { promise, resolve, reject }
}

/** 让所有已排好的微任务与 setImmediate 回调都跑完。 */
async function flush(rounds = 6) {
  for (let i = 0; i < rounds; i++) await new Promise<void>(r => setImmediate(r))
}

async function rejection(p: Promise<unknown>): Promise<unknown> {
  try {
    await p
  } catch (e) {
    return e
  }
  assert.fail('应当失败却成功了')
}

const status503 = (config: InternalAxiosRequestConfig, retryAfter = '5') => httpErr(config, 503, { 'retry-after': retryAfter })

// ── 清单与路径 ─────────────────────────────────────────────────────────────

describe('重 GET 清单', () => {
  it('normalizeApiPath 去掉域名 / 查询串 / baseURL / 尾部斜杠', () => {
    assert.equal(normalizeApiPath('/sessions?brief=1&limit=50'), '/sessions')
    assert.equal(normalizeApiPath('/api/v1/sessions'), '/sessions')
    assert.equal(normalizeApiPath('https://hub.example.com/api/v1/workflows/a%2Fb/inbox/'), '/workflows/a%2Fb/inbox')
    assert.equal(normalizeApiPath('sessions'), '/sessions')
    assert.equal(normalizeApiPath(''), '/')
    assert.equal(normalizeApiPath(undefined), '/')
    assert.equal(normalizeApiPath('/api/v1'), '/')
    assert.equal(normalizeApiPath('/api/v1x/sessions'), '/api/v1x/sessions')
  })

  it('白名单里的接口是重 GET，其它不是', () => {
    const heavy = [
      '/sessions',
      '/branches',
      '/conversation-summaries',
      '/conversations/c-1/messages',
      '/work-items',
      '/tasks',
      '/search',
      '/workflows/wf-a/inbox',
      '/workflows/wf-a/work-updates',
      '/workflows/wf-a/branch-feed',
      '/workflows/wf-a/sessions',
      '/workflows/wf-a/sessions/bodies',
      '/workflows/wf-a/confirms',
      '/workflows/wf-a/confirms/board',
      '/workflows/wf-a/docs',
      '/sessions?brief=1',
      '/api/v1/workflows/wf-a/inbox',
    ]
    for (const p of heavy) assert.equal(isHeavyGetRequest('get', p), true, p)
    const light = [
      '/auth/status',
      '/sessions/current',
      '/sessions/abc',
      '/tasks/t-1',
      '/workflows/wf-a/queued',
      '/workflows/wf-a/drafts',
      '/workflows/wf-a/checkpoints',
      '/workflows/wf-a/sessions/s-1',
      '/workflows/wf-a/inbox/extra',
      '/groups',
      '/agent-sessions',
      '/diag/runtime',
    ]
    for (const p of light) assert.equal(isHeavyGetRequest('get', p), false, p)
  })

  it('只有 GET 才算（POST / PUT / DELETE 打到同一个路径不算）', () => {
    assert.equal(isHeavyGetRequest('post', '/sessions'), false)
    assert.equal(isHeavyGetRequest('PUT', '/workflows/wf-a/inbox'), false)
    assert.equal(isHeavyGetRequest('delete', '/tasks'), false)
    assert.equal(isHeavyGetRequest('GET', '/tasks'), true)
    assert.equal(isHeavyGetRequest(undefined, '/tasks'), true)
  })

  it('会话摘要的 unread_only 变体（侧栏徽标）是轻量请求，完整摘要仍是重的；别的接口上的同名参数不算', () => {
    const light: Array<[string, unknown]> = [
      ['/conversation-summaries', { ids: 'wf:a', unread_only: '1' }],
      ['/conversation-summaries', { ids: 'wf:a', unread_only: 1 }],
      ['/conversation-summaries', { unread_only: true }],
      ['/conversation-summaries', { unread_only: 'true' }],
      ['/conversation-summaries', { unread_only: 'TRUE' }],
      ['/conversation-summaries', { unread_only: ' 1 ' }],
      ['/conversation-summaries', new URLSearchParams({ ids: 'wf:a', unread_only: '1' })],
      ['/conversation-summaries?unread_only=1&ids=wf%3Aa', undefined],
      ['/conversation-summaries?ids=wf%3Aa&unread_only=true#top', undefined],
      ['/api/v1/conversation-summaries?unread_only=1', undefined],
      ['/conversation-summaries?unread_only=1', { ids: 'wf:a' }],
      ['/conversation-summaries?x=1', { unread_only: '1' }], // 地址里没有这个参数时再看 params
    ]
    for (const [url, params] of light) assert.equal(isHeavyGetRequest('get', url, undefined, params), false, `${url} ${JSON.stringify(params)}`)

    const heavy: Array<[string, unknown]> = [
      ['/conversation-summaries', undefined],
      ['/conversation-summaries', { ids: 'wf:a' }],
      ['/conversation-summaries', { unread_only: '0' }],
      ['/conversation-summaries', { unread_only: 0 }],
      ['/conversation-summaries', { unread_only: false }],
      ['/conversation-summaries', { unread_only: '' }],
      ['/conversation-summaries', { unread_only: 'yes' }],
      ['/conversation-summaries', { unread_only: ['1'] }], // 数组会被序列化成 unread_only[]，服务端看不到 unread_only
      ['/conversation-summaries', { unread_only: null }],
      ['/conversation-summaries?unread_only=0', { unread_only: '1' }], // 同名参数服务端取第一个：地址里的在前
      ['/conversation-summaries?unread_only=yes', undefined],
      ['/conversation-summaries', new URLSearchParams({ ids: 'wf:a' })],
      ['/tasks', { unread_only: '1' }],
      ['/workflows/wf-a/inbox', { unread_only: 'true' }],
      ['/workflows/wf-a/inbox?unread_only=1', undefined],
    ]
    for (const [url, params] of heavy) assert.equal(isHeavyGetRequest('get', url, undefined, params), true, `${url} ${JSON.stringify(params)}`)
    assert.equal(isHeavyGetRequest('post', '/conversation-summaries', undefined, { unread_only: '1' }), false, '写请求从来不算重 GET')
  })

  it('与服务端 internal/api/lane.go 的 heavyGETRoutes 一一对应（两边不一致就失败）', t => {
    const goPath = ['.', '..', join('..', '..')].map(rel => join(process.cwd(), rel, 'internal', 'api', 'lane.go')).find(p => existsSync(p))
    if (!goPath) {
      t.skip('找不到 internal/api/lane.go（只拿到了前端目录），跳过与服务端清单的核对')
      return
    }
    const src = readFileSync(goPath, 'utf8')
    const block = /var heavyGETRoutes = map\[string\]struct\{\}\{([\s\S]*?)\n\}/.exec(src)
    assert.ok(block, '找不到 heavyGETRoutes')
    const goTemplates = [...block[1].matchAll(/"(\/api\/v1\/[^"]+)":/g)].map(m => m[1].replace(/^\/api\/v1/, '').replace(/:[A-Za-z_]+/g, ':p'))
    assert.ok(goTemplates.length >= 10, `解析到的 Go 模板太少：${goTemplates.length}`)

    // 把前端的每条正则还原成同样写法的模板（[^/]+ → :p，(?:a|b) 展开），两边比集合
    const expand = (re: RegExp): string[] => {
      let s = re.source.replace(/^\^/, '').replace(/\$$/, '').replace(/\\\//g, '/').replace(/\[\^\/\]\+/g, ':p')
      const group = /\(\?:([^)]*)\)/.exec(s)
      if (!group) return [s]
      return group[1].split('|').map(alt => s.replace(group[0], alt))
    }
    const feTemplates = HEAVY_GET_PATTERNS.flatMap(expand)
    assert.deepEqual([...new Set(feTemplates)].sort(), [...new Set(goTemplates)].sort())
    // 反过来：服务端每个模板的样例路径，前端都判成重 GET
    for (const tpl of goTemplates) assert.equal(isHeavyGetRequest('get', tpl.replace(/:p/g, 'sample-1')), true, tpl)
  })
})

describe('参数', () => {
  it('产品参数钉死（改动要同时改文档与这里）', () => {
    assert.equal(HEAVY_TIMEOUT_MS, 40_000)
    assert.equal(MAX_HEAVY_CONCURRENCY, 3)
    assert.equal(MAX_RETRIES, 3)
    assert.equal(RETRY_BASE_MS, 1500)
    assert.equal(MAX_RETRY_DELAY_MS, 30_000)
    assert.equal(RETRY_TOTAL_BUDGET_MS, 75_000)
    assert.equal(MIN_ATTEMPT_MS, 5_000)
  })
})

// ── 纯函数：解析、判断、退避 ───────────────────────────────────────────────

describe('parseRetryAfter', () => {
  it('秒数、HTTP 日期、限幅、无效值', () => {
    const now = Date.parse('2026-12-01T00:00:00Z')
    assert.equal(parseRetryAfter({ 'retry-after': '5' }, now), 5000)
    assert.equal(parseRetryAfter(new AxiosHeaders({ 'Retry-After': '7' }), now), 7000)
    assert.equal(parseRetryAfter({ 'retry-after': '120' }, now), MAX_RETRY_DELAY_MS)
    assert.equal(parseRetryAfter({ 'retry-after': new Date(now + 10_000).toUTCString() }, now), 10_000)
    assert.equal(parseRetryAfter({ 'retry-after': new Date(now - 10_000).toUTCString() }, now), 0)
    assert.equal(parseRetryAfter({ 'retry-after': 'soon' }, now), undefined)
    assert.equal(parseRetryAfter({}, now), undefined)
    assert.equal(parseRetryAfter(undefined, now), undefined)
    assert.equal(parseRetryAfter(null, now), undefined)
  })
})

describe('classifyFailure', () => {
  const cfg = {} as InternalAxiosRequestConfig
  it('服务器忙 / 没连上 / 超时值得重试，并带上 Retry-After', () => {
    assert.deepEqual(classifyFailure(httpErr(cfg, 503, { 'retry-after': '5' })), { retry: true, retryAfterMs: 5000 })
    assert.deepEqual(classifyFailure(httpErr(cfg, 502)), { retry: true, retryAfterMs: undefined })
    assert.deepEqual(classifyFailure(httpErr(cfg, 504)), { retry: true, retryAfterMs: undefined })
    assert.equal(classifyFailure(netErr(cfg)).retry, true)
    assert.equal(classifyFailure(netErr(cfg, 'ECONNABORTED')).retry, true)
    assert.equal(classifyFailure(netErr(cfg, 'ETIMEDOUT')).retry, true)
  })
  it('取消、4xx、500、非 axios 错误不重试', () => {
    for (const s of [400, 401, 403, 404, 409, 429, 500, 501]) assert.equal(classifyFailure(httpErr(cfg, s)).retry, false, String(s))
    assert.equal(classifyFailure(new CanceledError('x')).retry, false)
    assert.equal(classifyFailure(new Error('boom')).retry, false)
    assert.equal(classifyFailure(undefined).retry, false)
    assert.equal(classifyFailure(new AxiosError('bad', AxiosError.ERR_BAD_REQUEST, cfg, {})).retry, false)
  })
  // #405：全文索引被关掉时，GET /search 回 503 + {"error":"search_unavailable"}——这是服务端对「现在能不能搜」的确定回答，不是过载。
  // 以前它和过载的 503 一起被退避重试 3 次（1.5 / 3 / 6 秒），搜索框要等 9~13 秒才显示「全文索引已关闭」。
  it('503 带 search_unavailable 是服务端的确定答案（索引关了 / 环境变量强制关闭 / 引擎不支持），不重试；响应体是原始文本还是已解析的对象都一样', () => {
    for (const reason of ['disabled', 'env_off', 'unsupported', 'error']) {
      const body = { detail: '', error: 'search_unavailable', message: '全文索引不可用', reason }
      assert.deepEqual(classifyFailure(httpErr(cfg, 503, {}, JSON.stringify(body))), { retry: false }, `文本 ${reason}`)
      assert.deepEqual(classifyFailure(httpErr(cfg, 503, {}, body)), { retry: false }, `对象 ${reason}`)
    }
    assert.deepEqual(classifyFailure(httpErr(cfg, 503, { 'retry-after': '5' }, JSON.stringify({ error: 'search_unavailable' }))), { retry: false }, '带 Retry-After 也是答案，不是让人等')
    assert.deepEqual(classifyFailure(httpErr(cfg, 503, {}, ` \n${JSON.stringify({ error: 'search_unavailable' })}\n`)), { retry: false }, '首尾有空白也认')
  })
  it('过载的 503 照旧重试：server_busy（带 Retry-After）、代理的网页、空响应体、不是 JSON / 没有 error 字段 / error 是别的码；不是 503 的状态不沾光', () => {
    assert.deepEqual(classifyFailure(httpErr(cfg, 503, { 'retry-after': '5' }, JSON.stringify({ error: 'server_busy', message: '服务繁忙' }))), { retry: true, retryAfterMs: 5000 })
    assert.deepEqual(classifyFailure(httpErr(cfg, 503, {}, '<html><body>503 Service Temporarily Unavailable</body></html>')), { retry: true, retryAfterMs: undefined })
    assert.equal(classifyFailure(httpErr(cfg, 503, {}, '')).retry, true)
    assert.equal(classifyFailure(httpErr(cfg, 503, {}, undefined)).retry, true, 'data 为 undefined')
    assert.equal(classifyFailure(httpErr(cfg, 503, {}, null)).retry, true, 'data 为 null')
    assert.equal(classifyFailure(httpErr(cfg, 503, {}, '{"error":"search_unavailable"')).retry, true, '没写完的 JSON 不当答案')
    assert.equal(classifyFailure(httpErr(cfg, 503, {}, `{"error":"search_unavailable","pad":"${'x'.repeat(8000)}"}`)).retry, true, '过长的响应体不解析（也就不当答案）')
    assert.equal(classifyFailure(httpErr(cfg, 503, {}, JSON.stringify({ message: 'search_unavailable' }))).retry, true, '只认 error 字段')
    assert.equal(classifyFailure(httpErr(cfg, 503, {}, JSON.stringify({ error: 'something_else' }))).retry, true)
    assert.equal(classifyFailure(httpErr(cfg, 503, {}, JSON.stringify(['search_unavailable']))).retry, true, '数组不是对象')
    assert.equal(classifyFailure(httpErr(cfg, 503, {}, { error: 42 })).retry, true, 'error 不是字符串')
    for (const s of [502, 504]) assert.equal(classifyFailure(httpErr(cfg, s, {}, JSON.stringify({ error: 'search_unavailable' }))).retry, true, `${s} 不是服务端给答案的状态码`)
  })
  it('与服务端对应（两边不一致就失败）：internal/api/search.go 的 503 错误码在「不重试」名单里，lane.go 的过载错误码不在', t => {
    const goFile = (name: string) => ['.', '..', join('..', '..')].map(rel => join(process.cwd(), rel, 'internal', 'api', name)).find(p => existsSync(p))
    const searchGo = goFile('search.go')
    const laneGo = goFile('lane.go')
    if (!searchGo || !laneGo) {
      t.skip('找不到 internal/api/search.go 或 lane.go（只拿到了前端目录），跳过与服务端的核对')
      return
    }
    const fn = /func respondSearchUnavailable\([^)]*\) bool \{[\s\S]*?\n\}/.exec(readFileSync(searchGo, 'utf8'))
    assert.ok(fn, '找不到 respondSearchUnavailable')
    assert.ok(fn[0].includes('http.StatusServiceUnavailable'), 'respondSearchUnavailable 应回 503')
    const code = /"error":\s*"([a-z_]+)"/.exec(fn[0])
    assert.ok(code, 'respondSearchUnavailable 应带 error 码')
    assert.ok(DEFINITIVE_503_CODES.includes(code[1]), `服务端的 503 错误码 ${code[1]} 不在前端「不重试」名单里：${DEFINITIVE_503_CODES.join(', ')}`)

    const busy = /func [^\n]*rejectBusy\([^)]*\) \{[\s\S]*?\n\}/.exec(readFileSync(laneGo, 'utf8'))
    assert.ok(busy, '找不到 lane.go 的 rejectBusy')
    assert.ok(busy[0].includes('http.StatusServiceUnavailable') && busy[0].includes('Retry-After'), 'rejectBusy 应回 503 + Retry-After')
    const busyCode = /"error":\s*"([a-z_]+)"/.exec(busy[0])
    assert.ok(busyCode, 'rejectBusy 应带 error 码')
    assert.ok(!DEFINITIVE_503_CODES.includes(busyCode[1]), `过载的 ${busyCode[1]} 绝不能进「不重试」名单：它正是要退避重试的那种 503`)
  })
})

describe('backoffDelayMs', () => {
  it('没有 Retry-After：1.5s / 3s / 6s，随机数 0.5 时正好是基准', () => {
    assert.equal(backoffDelayMs(1, undefined, () => 0.5), RETRY_BASE_MS)
    assert.equal(backoffDelayMs(2, undefined, () => 0.5), RETRY_BASE_MS * 2)
    assert.equal(backoffDelayMs(3, undefined, () => 0.5), RETRY_BASE_MS * 4)
  })
  it('抖动范围 [0.75, 1.25) 倍', () => {
    assert.equal(backoffDelayMs(1, undefined, () => 0), Math.round(RETRY_BASE_MS * 0.75))
    assert.ok(backoffDelayMs(1, undefined, () => 0.9999) <= Math.round(RETRY_BASE_MS * 1.25))
  })
  it('有 Retry-After：不会早于它，且带抖动（一群页面不会同一秒重来）', () => {
    assert.equal(backoffDelayMs(1, 5000, () => 0), 5000)
    assert.equal(backoffDelayMs(1, 5000, () => 0.5), 6250)
    assert.ok(backoffDelayMs(1, 5000, () => 0.9999) > 7000)
    // 基准比 Retry-After 大时取基准（第 3 次是 6s > 5s）
    assert.equal(backoffDelayMs(3, 5000, () => 0), 6000)
  })
  it('单次等待有上限', () => {
    assert.equal(backoffDelayMs(1, 30_000, () => 0.9999), MAX_RETRY_DELAY_MS)
    assert.equal(backoffDelayMs(10, undefined, () => 0.5), MAX_RETRY_DELAY_MS)
  })
})

// ── 并发闸 ────────────────────────────────────────────────────────────────

describe('Gate', () => {
  it('超过上限的排队，释放时先进先出；release 只有第一次有效', async () => {
    const g = new Gate(2)
    const r1 = await g.acquire()
    const r2 = await g.acquire()
    const order: string[] = []
    const p3 = g.acquire().then(r => {
      order.push('c')
      return r
    })
    const p4 = g.acquire().then(r => {
      order.push('d')
      return r
    })
    await flush()
    assert.deepEqual({ inUse: g.inUse, waiting: g.waiting, order }, { inUse: 2, waiting: 2, order: [] })
    r1()
    r1() // 重复释放不能多放一个名额
    await flush()
    assert.deepEqual({ inUse: g.inUse, waiting: g.waiting, order }, { inUse: 2, waiting: 1, order: ['c'] })
    r2()
    await flush()
    assert.deepEqual(order, ['c', 'd'])
    ;(await p3)()
    ;(await p4)()
    assert.deepEqual({ inUse: g.inUse, waiting: g.waiting }, { inUse: 0, waiting: 0 })
  })

  it('排队时被取消：退出队列、不占名额，名额照常交给后面的人', async () => {
    const g = new Gate(1)
    const hold = await g.acquire()
    const ac = new AbortController()
    const waiting = g.acquire(ac.signal)
    const next = g.acquire()
    await flush()
    assert.equal(g.waiting, 2)
    ac.abort()
    const err = await rejection(waiting)
    assert.equal(axios.isCancel(err), true)
    assert.equal(g.waiting, 1)
    hold()
    const release = await next
    assert.equal(g.inUse, 1)
    release()
    assert.equal(g.inUse, 0)
  })

  it('进来时信号已经取消：直接以取消结束，不占名额', async () => {
    const g = new Gate(1)
    const ac = new AbortController()
    ac.abort()
    assert.equal(axios.isCancel(await rejection(g.acquire(ac.signal))), true)
    assert.equal(g.inUse, 0)
  })
})

// ── 适配器：重试 ──────────────────────────────────────────────────────────

describe('重试', () => {
  it('轻量 GET 与写请求永远不重试', async () => {
    const light = makeRig((_c, cfg) => {
      throw status503(cfg)
    })
    const e1 = (await rejection(light.api.get('/auth/status'))) as AxiosError
    assert.equal(e1.response?.status, 503)
    assert.equal(light.calls.length, 1)
    assert.deepEqual(light.sleeps, [])
    assert.equal(light.calls[0].timeout, 15000, '轻量请求的超时不动')

    const post = makeRig((_c, cfg) => {
      throw status503(cfg)
    })
    await rejection(post.api.post('/sessions', {}))
    await rejection(post.api.put('/workflows/wf-a/inbox', {}))
    await rejection(post.api.delete('/tasks'))
    assert.equal(post.calls.length, 3, '三个写请求各发一次')
    assert.deepEqual(post.sleeps, [])
  })

  it('unread_only 摘要（轻量）名额满了也直接发出，不重试、不合并、超时不动；完整摘要照旧', async () => {
    const hold = deferred<unknown>()
    const r = makeRig(
      (call, cfg) => {
        if (call.url === '/workflows/hold/inbox') return hold.promise
        if (call.url === '/conversation-summaries') throw status503(cfg)
        return { ok: true }
      },
      { gate: new Gate(1) }
    )
    const blocker = r.api.get('/workflows/hold/inbox') // 占住唯一的名额
    await flush()
    const err = (await rejection(r.api.get('/conversation-summaries', { params: { ids: 'wf:a', unread_only: '1' } }))) as AxiosError
    assert.equal(err.response?.status, 503)
    const light = r.calls.filter(c => c.url === '/conversation-summaries')
    assert.equal(light.length, 1, '名额被占着也立刻发出，503 不重试')
    assert.equal(light[0].timeout, 15000, '轻量请求的超时不动')
    assert.deepEqual(r.sleeps, [])
    assert.equal(r.handle.gate.waiting, 0)
    hold.resolve({ ok: true })
    await blocker

    // 完整摘要是重请求：同样的 503 会被重试（与上面形成对照）
    const full = makeRig((call, cfg) => {
      if (call.n === 1) throw status503(cfg)
      return { ok: true }
    })
    await full.api.get('/conversation-summaries', { params: { ids: 'wf:a' } })
    assert.equal(full.calls.length, 2)
    assert.equal(full.calls[0].timeout, 40000)
  })

  it('两个相同的 unread_only 摘要同时发出不合并；两个相同的完整摘要合并', async () => {
    const holds = new Map<number, ReturnType<typeof deferred<unknown>>>()
    const r = makeRig(
      call => {
        const d = deferred<unknown>()
        holds.set(call.n, d)
        return d.promise
      },
      { gate: new Gate(10) }
    )
    const light1 = r.api.get('/conversation-summaries', { params: { ids: 'wf:a', unread_only: '1' } })
    const light2 = r.api.get('/conversation-summaries', { params: { ids: 'wf:a', unread_only: '1' } })
    await flush()
    assert.equal(r.calls.length, 2, '轻量请求各发各的')
    holds.get(1)!.resolve({ n: 1 })
    holds.get(2)!.resolve({ n: 2 })
    await Promise.all([light1, light2])
    assert.equal(r.handle.stats().deduped, 0)

    const full1 = r.api.get('/conversation-summaries', { params: { ids: 'wf:a' } })
    const full2 = r.api.get('/conversation-summaries', { params: { ids: 'wf:a' } })
    await flush()
    assert.equal(r.calls.length, 3, '完整摘要是重请求：第二个搭了第一个')
    holds.get(3)!.resolve({ n: 3 })
    await Promise.all([full1, full2])
    assert.equal(r.handle.stats().deduped, 1)
  })

  it('重 GET 遇到 503：按 Retry-After 退避后重试，最终成功；拦截器只各跑一次', async () => {
    const r = makeRig((call, cfg) => {
      if (call.n < 3) throw status503(cfg)
      return { ok: call.n }
    })
    const res = await r.api.get('/workflows/wf-a/inbox')
    assert.deepEqual(res.data, { ok: 3 })
    assert.equal(r.calls.length, 3)
    assert.deepEqual(r.sleeps, [6250, 6250]) // max(Retry-After 5s, 基准) × (1 + 0.5 × 0.5)
    assert.deepEqual(r.handle.stats(), { retries: 2, recovered: 1, gaveUp: 0, deduped: 0, gateWaits: 0, maxGateQueue: 0 })
    assert.deepEqual(r.counts, { req: 1, res: 1 }, '请求 / 响应拦截器对调用方各一次，netIdle 的 begin / end 才会成对')
  })

  it('重 GET 遇到 503 search_unavailable（全文索引关了）：确定的答案，不退避、不重试，响应体原样交给调用方；同一个地址上过载的 503 照旧重试（#405）', async () => {
    const body = JSON.stringify({ detail: '', error: 'search_unavailable', message: '全文索引已关闭', reason: 'disabled' })
    const r = makeRig((_c, cfg) => {
      throw httpErr(cfg, 503, {}, body)
    })
    const err = (await rejection(r.api.get('/search', { params: { q: 'abc' } }))) as AxiosError<{ error?: string; reason?: string }>
    assert.equal(err.response?.status, 503)
    assert.equal(err.response?.data?.error, 'search_unavailable', '响应体经 axios 解析之后交给调用方（searchApi 靠它翻成 SearchUnavailableError）')
    assert.equal(err.response?.data?.reason, 'disabled')
    assert.equal(r.calls.length, 1, '只发一次')
    assert.deepEqual(r.sleeps, [], '一次退避等待都没有')
    assert.deepEqual(r.handle.stats(), { retries: 0, recovered: 0, gaveUp: 0, deduped: 0, gateWaits: 0, maxGateQueue: 0 })
    assert.deepEqual(r.counts, { req: 1, res: 1 })

    // 对照：同一个地址，服务端过载的 503（server_busy + Retry-After）照旧退避重试
    const busy = makeRig((call, cfg) => {
      if (call.n === 1) throw httpErr(cfg, 503, { 'retry-after': '5' }, JSON.stringify({ error: 'server_busy' }))
      return { hits: [] }
    })
    const res = await busy.api.get('/search', { params: { q: 'abc' } })
    assert.deepEqual(res.data, { hits: [] })
    assert.equal(busy.calls.length, 2)
    assert.deepEqual(busy.sleeps, [6250])
  })

  it('断网与超时同样重试；502 / 504 也是', async () => {
    for (const make of [(c: InternalAxiosRequestConfig) => netErr(c), (c: InternalAxiosRequestConfig) => netErr(c, 'ECONNABORTED'), (c: InternalAxiosRequestConfig) => httpErr(c, 502), (c: InternalAxiosRequestConfig) => httpErr(c, 504)]) {
      const r = makeRig((call, cfg) => {
        if (call.n === 1) throw make(cfg)
        return { n: call.n }
      })
      const res = await r.api.get('/sessions')
      assert.deepEqual(res.data, { n: 2 })
      assert.deepEqual(r.sleeps, [RETRY_BASE_MS])
    }
  })

  it('用完重试次数仍失败：原样交出最后一次的错误，共 1 + MAX_RETRIES 次', async () => {
    const r = makeRig((_c, cfg) => {
      throw status503(cfg)
    })
    const err = (await rejection(r.api.get('/tasks'))) as AxiosError
    assert.equal(err.response?.status, 503)
    assert.equal(r.calls.length, 1 + MAX_RETRIES)
    assert.equal(r.sleeps.length, MAX_RETRIES)
    assert.deepEqual(r.handle.stats(), { retries: MAX_RETRIES, recovered: 0, gaveUp: 1, deduped: 0, gateWaits: 0, maxGateQueue: 0 })
    assert.deepEqual(r.counts, { req: 1, res: 1 })
  })

  it('不值得重试的错误只发一次：404 / 500 / 401', async () => {
    for (const status of [404, 500, 401]) {
      const r = makeRig((_c, cfg) => {
        throw httpErr(cfg, status)
      })
      const err = (await rejection(r.api.get('/work-items'))) as AxiosError
      assert.equal(err.response?.status, status)
      assert.equal(r.calls.length, 1, String(status))
      assert.deepEqual(r.sleeps, [])
    }
  })

  it('重 GET 的默认超时是 40 秒；调用方自己设的超时（含 0）不被改', async () => {
    const r = makeRig(() => ({ ok: true }))
    await r.api.get('/sessions')
    await r.api.get('/tasks', { timeout: 8000 })
    await r.api.get('/branches', { timeout: 0 })
    assert.deepEqual(
      r.calls.map(c => c.timeout),
      [HEAVY_TIMEOUT_MS, 8000, 0]
    )
  })

  it('总预算 75 秒：后面的尝试超时按剩余时间收紧，预算不够就不再发起', async () => {
    let t = 0
    const slept: number[] = []
    const r = makeRig(
      (call, cfg) => {
        t += call.timeout ?? 0 // 每次都是跑满超时才失败
        throw netErr(cfg, 'ECONNABORTED')
      },
      {
        now: () => t,
        sleep: async ms => {
          slept.push(ms)
          t += ms
        },
      }
    )
    const err = (await rejection(r.api.get('/sessions'))) as AxiosError
    assert.equal(err.code, 'ECONNABORTED')
    // 第一次 40s；等 1.5s；第二次的超时 = 75 − 41.5 = 33.5s，跑满后到 75s；再等 3s 就超预算了，放弃
    assert.deepEqual(
      r.calls.map(c => c.timeout),
      [HEAVY_TIMEOUT_MS, RETRY_TOTAL_BUDGET_MS - HEAVY_TIMEOUT_MS - RETRY_BASE_MS]
    )
    assert.deepEqual(slept, [RETRY_BASE_MS], '预算不够的那次不该白等一轮退避')
    assert.equal(r.handle.stats().gaveUp, 1)
  })

  it('排队等名额时把预算耗光了：不再发一次注定来不及的尝试，交出上一次的失败', async () => {
    let t = 0
    const blocker = deferred<unknown>()
    const sleepGate = deferred<void>()
    const r = makeRig(
      (call, cfg) => {
        if (call.url === '/workflows/blocker/inbox') return blocker.promise
        throw status503(cfg)
      },
      {
        gate: new Gate(1),
        now: () => t,
        sleep: async ms => {
          t += ms
          await sleepGate.promise
        },
      }
    )
    // a 先拿到唯一的名额，失败后进入退避（睡眠由测试放行）；退避期间 blocker 拿走名额，a 的重试只能排队
    const aResult = rejection(r.api.get('/workflows/a/inbox'))
    await flush()
    assert.equal(r.calls.length, 1)
    const b = r.api.get('/workflows/blocker/inbox')
    await flush()
    sleepGate.resolve()
    await flush()
    assert.equal(r.handle.gate.waiting, 1, 'a 的重试在排队等名额')
    t = RETRY_TOTAL_BUDGET_MS - 3000 // 排队期间时间过去了，只剩 3 秒预算（< 一次最短尝试）
    blocker.resolve({ ok: true })
    await b
    const err = (await aResult) as AxiosError
    assert.equal(err.response?.status, 503)
    assert.equal(r.calls.filter(c => c.url === '/workflows/a/inbox').length, 1, '剩余预算不够就不再发')
    assert.equal(r.handle.stats().gaveUp, 1)
  })

  it('等待期间调用方取消：立刻以取消结束，不再重试', async () => {
    const sleepGate = deferred<void>()
    const ac = new AbortController()
    const r = makeRig(
      (_c, cfg) => {
        throw status503(cfg)
      },
      {
        sleep: (_ms, signal) =>
          new Promise<void>((resolve, reject) => {
            signal?.addEventListener?.('abort', () => reject(new CanceledError('canceled')))
            void sleepGate.promise.then(resolve)
          }),
      }
    )
    const p = r.api.get('/search', { signal: ac.signal })
    await flush()
    assert.equal(r.calls.length, 1)
    ac.abort()
    assert.equal(axios.isCancel(await rejection(p)), true)
    sleepGate.resolve()
    await flush()
    assert.equal(r.calls.length, 1, '取消之后没有再发')
  })
})

// ── 适配器：并发上限 ──────────────────────────────────────────────────────

describe('并发上限', () => {
  it('同时在飞的重 GET 不超过上限，其余先进先出排队；轻量请求不受限', async () => {
    const pending = new Map<string, ReturnType<typeof deferred<unknown>>>()
    let heavyActive = 0
    let maxHeavy = 0
    const startedHeavy: string[] = []
    const startedAll: string[] = []
    const r = makeRig(async call => {
      const heavy = isHeavyGetRequest('get', call.url)
      startedAll.push(call.url)
      if (heavy) {
        heavyActive++
        maxHeavy = Math.max(maxHeavy, heavyActive)
        startedHeavy.push(call.url)
      }
      const d = deferred<unknown>()
      pending.set(call.url, d)
      try {
        return await d.promise
      } finally {
        if (heavy) heavyActive--
      }
    })
    const urls = ['/workflows/w1/inbox', '/workflows/w2/inbox', '/workflows/w3/inbox', '/workflows/w4/inbox', '/workflows/w5/inbox']
    const ps = urls.map(u => r.api.get(u))
    await flush()
    assert.equal(MAX_HEAVY_CONCURRENCY, 3)
    assert.deepEqual(startedHeavy, urls.slice(0, 3))
    assert.equal(r.handle.gate.waiting, 2)

    // 轻量请求不排队：重道满了它也立刻发出
    const lightP = r.api.get('/auth/status')
    await flush()
    assert.equal(startedAll.at(-1), '/auth/status')
    pending.get('/auth/status')!.resolve({ light: true })
    assert.deepEqual((await lightP).data, { light: true })

    pending.get(urls[0])!.resolve(1)
    await flush()
    assert.deepEqual(startedHeavy.slice(3), [urls[3]], '空出一个名额，队首进')
    pending.get(urls[1])!.resolve(2)
    await flush()
    assert.deepEqual(startedHeavy.slice(3), [urls[3], urls[4]])
    for (const u of urls.slice(2)) pending.get(u)!.resolve(0)
    await Promise.all(ps)
    assert.equal(maxHeavy, MAX_HEAVY_CONCURRENCY, '重 GET 同时在飞的峰值正好是上限')
    assert.deepEqual({ inUse: r.handle.gate.inUse, waiting: r.handle.gate.waiting }, { inUse: 0, waiting: 0 })
    const st = r.handle.stats()
    assert.equal(st.gateWaits, 2)
    assert.equal(st.maxGateQueue, 2)
  })

  it('在闸门前排队时调用方取消：立刻以取消结束，不发请求、不占队位', async () => {
    const hold = deferred<unknown>()
    const r = makeRig(
      call => {
        if (call.url === '/workflows/hold/inbox') return hold.promise
        return { ok: true }
      },
      { gate: new Gate(1) }
    )
    const blocker = r.api.get('/workflows/hold/inbox')
    await flush()
    const ac = new AbortController()
    const queued = rejection(r.api.get('/search', { params: { q: 'x' }, signal: ac.signal }))
    await flush()
    assert.equal(r.handle.gate.waiting, 1)
    ac.abort()
    assert.equal(axios.isCancel(await queued), true)
    assert.equal(r.handle.gate.waiting, 0)
    assert.equal(r.calls.some(c => c.url === '/search'), false, '没发出过请求')
    hold.resolve({ ok: true })
    await blocker
    assert.equal(r.handle.gate.inUse, 0)
  })

  it('退避等待期间不占名额：别的重 GET 可以先用', async () => {
    const sleepGate = deferred<void>()
    const r = makeRig(
      (call, cfg) => {
        if (call.url === '/workflows/a/inbox' && call.n === 1) throw status503(cfg)
        return { url: call.url, n: call.n }
      },
      { gate: new Gate(1), sleep: () => sleepGate.promise }
    )
    const a = r.api.get('/workflows/a/inbox')
    await flush()
    assert.deepEqual(
      r.calls.map(c => c.url),
      ['/workflows/a/inbox'],
      'a 失败后在退避'
    )
    const b = await r.api.get('/workflows/b/inbox') // 名额只有一个：a 在睡觉时 b 能直接过
    assert.deepEqual(b.data, { url: '/workflows/b/inbox', n: 2 })
    sleepGate.resolve()
    assert.deepEqual((await a).data, { url: '/workflows/a/inbox', n: 3 })
  })
})

// ── 适配器：在途合并 ───────────────────────────────────────────────────────

describe('在途合并', () => {
  /** 脚本：同一个 URL 的请求都挂在同一个手动控制的 deferred 上，直到测试放行。 */
  function holdRig(opts: ResilienceOptions = {}) {
    const holds = new Map<number, ReturnType<typeof deferred<unknown>>>()
    // 并发闸放宽到 10：这组测试看的是合并本身，不要被默认的 3 个名额挡住「应当各发各的」的请求
    const r = makeRig(
      call => {
        const d = deferred<unknown>()
        holds.set(call.n, d)
        return d.promise
      },
      { gate: new Gate(10), ...opts }
    )
    return { ...r, holds }
  }

  it('同一地址同一参数的重 GET 在飞时合并成一次请求；各自拿到独立解析的数据', async () => {
    const r = holdRig()
    const p1 = r.api.get('/workflows/wf-a/inbox', { params: { limit: 5 }, headers: { 'X-Tag': 'one' } })
    const p2 = r.api.get('/workflows/wf-a/inbox', { params: { limit: 5 }, headers: { 'X-Tag': 'two' } })
    await flush()
    assert.equal(r.calls.length, 1)
    r.holds.get(1)!.resolve({ items: [1, 2, 3] })
    const [a, b] = await Promise.all([p1, p2])
    assert.deepEqual(a.data, { items: [1, 2, 3] })
    assert.deepEqual(b.data, { items: [1, 2, 3] })
    assert.notEqual(a.data, b.data, '各自从原始文本解析：一个调用方改了数据，另一个不受影响')
    ;(a.data as { items: number[] }).items.push(99)
    assert.deepEqual((b.data as { items: number[] }).items, [1, 2, 3])
    assert.equal(a.config.headers.get('X-Tag'), 'one')
    assert.equal(b.config.headers.get('X-Tag'), 'two', '响应里的 config 是各自的')
    assert.equal(r.handle.stats().deduped, 1)
    assert.deepEqual(r.counts, { req: 2, res: 2 }, '拦截器按调用方各跑一次')
  })

  it('完成之后再来的不合并（没有缓存）', async () => {
    const r = makeRig((call): unknown => ({ n: call.n }))
    assert.deepEqual((await r.api.get('/tasks')).data, { n: 1 })
    assert.deepEqual((await r.api.get('/tasks')).data, { n: 2 })
  })

  it('参数、令牌、条件请求头、终端解锁头任何一个不同都不合并', async () => {
    const r = holdRig()
    const ps = [
      r.api.get('/sessions', { params: { limit: 10 } }),
      r.api.get('/sessions', { params: { limit: 20 } }),
      r.api.get('/sessions', { params: { limit: 10 }, headers: { Authorization: 'Bearer other' } }),
      r.api.get('/sessions', { params: { limit: 10 }, headers: { 'If-None-Match': '"v1"' } }),
      r.api.get('/sessions', { params: { limit: 10 }, headers: { 'X-Terminal-Unlock': 'u1' } }),
    ]
    await flush()
    assert.equal(r.calls.length, 5)
    for (const d of r.holds.values()) d.resolve({})
    await Promise.all(ps)
    assert.equal(r.handle.stats().deduped, 0)
  })

  it('带取消信号、自定义 responseType / validateStatus 的请求不合并', async () => {
    const r = holdRig()
    const ps = [
      r.api.get('/search', { params: { q: 'x' }, signal: new AbortController().signal }),
      r.api.get('/search', { params: { q: 'x' }, signal: new AbortController().signal }),
      r.api.get('/sessions', { responseType: 'arraybuffer' }),
      r.api.get('/sessions', { responseType: 'arraybuffer' }),
      r.api.get('/tasks', { validateStatus: () => true }),
      r.api.get('/tasks', { validateStatus: () => true }),
    ]
    await flush()
    assert.equal(r.calls.length, 6)
    for (const d of r.holds.values()) d.resolve({})
    await Promise.all(ps)
  })

  it('领头失败：搭车的拿到同一个失败（共享领头的重试结果）', async () => {
    const r = makeRig((call, cfg) => {
      if (call.n <= 2) throw status503(cfg)
      return { n: call.n }
    })
    const [a, b] = await Promise.all([r.api.get('/branches'), r.api.get('/branches')])
    assert.deepEqual(a.data, { n: 3 })
    assert.deepEqual(b.data, { n: 3 })
    assert.equal(r.calls.length, 3, '两个调用方共用领头的两次重试')

    const fail = makeRig((_c, cfg) => {
      throw httpErr(cfg, 404)
    })
    const [e1, e2] = await Promise.all([rejection(fail.api.get('/branches')), rejection(fail.api.get('/branches'))])
    assert.equal((e1 as AxiosError).response?.status, 404)
    assert.equal((e2 as AxiosError).response?.status, 404)
    assert.equal(fail.calls.length, 1)
  })

  describe('安全阀：不读到比调用方已知的变化更旧的数据', () => {
    it('领头发出之后收到过实时流事件（noteDataChanged）：后来的自己重发', async () => {
      const r = holdRig()
      const p1 = r.api.get('/workflows/wf-a/inbox')
      await flush()
      const before = currentDataEpoch()
      noteDataChanged()
      assert.equal(currentDataEpoch(), before + 1)
      const p2 = r.api.get('/workflows/wf-a/inbox')
      await flush()
      assert.equal(r.calls.length, 2, '事件之后的请求不搭事件之前发出的')
      r.holds.get(1)!.resolve({ v: 'old' })
      r.holds.get(2)!.resolve({ v: 'new' })
      assert.deepEqual((await p1).data, { v: 'old' })
      assert.deepEqual((await p2).data, { v: 'new' })
      assert.equal(r.handle.stats().deduped, 0)
    })

    it('领头发出之后本页完成过写请求（无论成败）：后来的自己重发', async () => {
      for (const writeFails of [false, true]) {
        const r = makeRig((call, cfg) => {
          if (call.method === 'post') {
            if (writeFails) throw httpErr(cfg, 400)
            return { ok: true }
          }
          return holdSingle(call.n)
        })
        const holds = new Map<number, ReturnType<typeof deferred<unknown>>>()
        function holdSingle(n: number) {
          const d = deferred<unknown>()
          holds.set(n, d)
          return d.promise
        }
        const p1 = r.api.get('/workflows/wf-a/inbox')
        await flush()
        if (writeFails) await rejection(r.api.post('/workflows/wf-a/append', {}))
        else await r.api.post('/workflows/wf-a/append', {})
        const p2 = r.api.get('/workflows/wf-a/inbox')
        await flush()
        const gets = r.calls.filter(c => c.method === 'get')
        assert.equal(gets.length, 2, `写${writeFails ? '失败' : '成功'}之后的读不搭之前发出的`)
        for (const d of holds.values()) d.resolve({})
        await Promise.all([p1, p2])
      }
    })

    it('没有变化时照常合并；写请求还没完成不算变化', async () => {
      const writeHold = deferred<unknown>()
      const holds = new Map<number, ReturnType<typeof deferred<unknown>>>()
      const r = makeRig(call => {
        if (call.method === 'post') return writeHold.promise
        const d = deferred<unknown>()
        holds.set(call.n, d)
        return d.promise
      })
      const p1 = r.api.get('/tasks')
      const w = r.api.post('/tasks', {}) // 在飞，未完成
      await flush()
      const p2 = r.api.get('/tasks')
      await flush()
      assert.equal(r.calls.filter(c => c.method === 'get').length, 1, '写还没完成，搭车是安全的')
      for (const d of holds.values()) d.resolve({})
      writeHold.resolve({})
      await Promise.all([p1, p2, w])
    })

    it('领头还没发出去（在排队等名额）时，哪怕期间有变化也可以搭：它发出时一定晚于搭车人到达', async () => {
      const gate = new Gate(1)
      const holds = new Map<number, ReturnType<typeof deferred<unknown>>>()
      const r = makeRig(
        call => {
          const d = deferred<unknown>()
          holds.set(call.n, d)
          return d.promise
        },
        { gate }
      )
      const blocker = r.api.get('/workflows/blocker/inbox') // 占住唯一的名额
      await flush()
      const lead = r.api.get('/workflows/wf-a/inbox') // 在排队，还没发出
      await flush()
      assert.equal(r.calls.length, 1)
      noteDataChanged() // 期间有变化
      const follow = r.api.get('/workflows/wf-a/inbox')
      await flush()
      holds.get(1)!.resolve({ blocker: true })
      await flush()
      assert.equal(r.calls.length, 2, '领头发出了一次，搭车人没有另发')
      holds.get(2)!.resolve({ v: 'fresh' })
      assert.deepEqual((await lead).data, { v: 'fresh' })
      assert.deepEqual((await follow).data, { v: 'fresh' })
      await blocker
      assert.equal(r.handle.stats().deduped, 1)
    })

    it('领头在退避等待（没有请求在飞）时可以搭，并共享重试的结果', async () => {
      const sleepGate = deferred<void>()
      const r = makeRig(
        (call, cfg) => {
          if (call.n === 1) throw status503(cfg)
          return { n: call.n }
        },
        { sleep: () => sleepGate.promise }
      )
      const lead = r.api.get('/tasks')
      await flush()
      noteDataChanged()
      const follow = r.api.get('/tasks')
      await flush()
      assert.equal(r.calls.length, 1)
      sleepGate.resolve()
      assert.deepEqual((await lead).data, { n: 2 })
      assert.deepEqual((await follow).data, { n: 2 })
      assert.equal(r.calls.length, 2)
    })
  })
})

// ── 接线（源码级） ─────────────────────────────────────────────────────────

describe('接线', () => {
  function srcDir(): string {
    for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
      if (existsSync(join(base, 'api', 'resilience.test.ts'))) return base
    }
    throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
  }
  const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

  it('client.ts 在建好 axios 实例之后立刻装上抗压层', () => {
    const src = read('api/client.ts')
    const created = src.indexOf('export const api = axios.create(')
    const installed = src.indexOf('installResilience(api)')
    assert.ok(created >= 0 && installed > created, 'installResilience(api) 必须在 axios.create 之后')
    assert.ok(/import \{ installResilience \} from '\.\/resilience'/.test(src))
  })

  it('实时流上的每个事件都经过 kickWatchdog，而 kickWatchdog 一开头就通知抗压层', () => {
    const src = read('stores/session.ts')
    const fn = /function kickWatchdog\(\) \{\s*(?:\/\/[^\n]*\n\s*)*noteDataChanged\(\)/.exec(src)
    assert.ok(fn, 'kickWatchdog 的第一条语句必须是 noteDataChanged()')
    const marks = [...src.matchAll(/eventSource\.addEventListener\(/g)].map(m => m.index ?? 0)
    assert.ok(marks.length >= 30, `实时流事件监听数量异常：${marks.length}`)
    marks.forEach((start, i) => {
      const end = marks[i + 1] ?? src.length
      const handler = src.slice(start, Math.min(end, start + 600))
      assert.ok(handler.includes('kickWatchdog()'), `第 ${i + 1} 个实时流监听没有调用 kickWatchdog()：${handler.slice(0, 80)}`)
    })
  })
})
