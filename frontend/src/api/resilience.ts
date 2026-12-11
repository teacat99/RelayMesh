// 网页端对「重 GET」的抗压层（#350，Q260 b / Q262 a，2026-12-01 用户批准）。
//
// 背景：生产机的虚拟盘被别的任务（每晚 00:10 的整盘云备份、同机其它租户）占满时，网页启动要取的那几个「重」GET
// （收件箱、会话摘要、任务清单、分支……每个都要扫一批表）会拖到 15 秒超时，axios 放弃后页面立刻重来，又给服务端加了一倍的活——
// 备份窗口的日志里 5xx 与超时几乎全是这样自己滚大的。服务端已经做了分道（internal/api/lane.go：重 GET 限并发、排队超时回 503 + Retry-After、
// 队列里合并相同请求）；这里是网页这一侧对应的三件事：
//  1. 退避重试：只对「重 GET」、只在超时 / 断网 / 502 / 503 / 504 时，最多重试 3 次；等待时间指数增长 + 随机抖动，服务端给了 Retry-After 就不会早于它；
//     总预算 75 秒，用完就把最后一次的错误原样交给调用方。写请求（POST / PUT / PATCH / DELETE）与非重 GET 永远不重试
//     （写入的可靠性由发送队列 lib/sendOutbox.ts 负责）。调用方主动取消（AbortSignal）立刻停，不再重试。
//     503 不全是「忙」：服务端用 503 + {"error": "search_unavailable"} 回答「全文索引现在不能用」（索引被关掉等），那是确定的答案，等多久都一样，
//     不重试，立刻交给调用方（DEFINITIVE_503_CODES，#405；过载的 503 是 server_busy，仍然重试）。
//  2. 并发上限：同一个页面同时在飞的重 GET 最多 MAX_HEAVY_CONCURRENCY 个，其余先排队（超时从真正发出去才开始计时），
//     退避等待期间不占名额。
//  3. 在途合并：同一个地址、同一组参数的重 GET 已经在飞时，后来的直接等它的结果，不再多发一个。读到旧数据是唯一的风险，所以有一条硬规则——
//     领头请求发出之后，页面里只要完成过任何写请求、或收到过任何实时流事件（noteDataChanged），后来的就不再搭它、自己重新发
//     （搭车的人已经知道的「刚发生的变化」一定不会被一次更早发出的查询漏掉）。领头还没发出去（在排队 / 退避）时随时可以搭。
//     带 AbortSignal、自定义 responseType / validateStatus 的请求不合并。
//
// 做法：包一层 axios 的适配器（instance.defaults.adapter）。这样请求 / 响应拦截器仍是每个调用方各跑一次（netIdle 的 begin / end 成对、
// 401 回调、令牌续期头都和以前一样），重试与合并发生在拦截器里面，调用方只看到最终结果。
//
// 重接口清单（HEAVY_GET_PATTERNS）与服务端 lane.go 的 heavyGETRoutes 是同一份，resilience.test.ts 会读 lane.go 逐条核对，两边不一致测试会失败。
// 例外只有一条：会话摘要接口的 unread_only 变体（侧栏徽标，只算未读数）是轻量请求，两边都放行（isHeavyGetRequest / lane.go 的 isLightVariant）。
import axios, { CanceledError } from 'axios'
import type { AxiosAdapter, AxiosError, AxiosInstance, AxiosResponse, GenericAbortSignal, InternalAxiosRequestConfig } from 'axios'

/** 重 GET 清单（相对 baseURL 的路径，不含查询串）。与 internal/api/lane.go 的 heavyGETRoutes 一一对应。 */
export const HEAVY_GET_PATTERNS: readonly RegExp[] = [
  /^\/sessions$/,
  /^\/branches$/,
  /^\/conversation-summaries$/,
  /^\/conversations\/[^/]+\/messages$/,
  /^\/work-items$/,
  /^\/tasks$/,
  /^\/search$/,
  /^\/workflows\/[^/]+\/(?:inbox|work-updates|branch-feed|sessions|sessions\/bodies|confirms|confirms\/board|docs)$/,
  /^\/capsule-reminders$/,
]

/** 重 GET 的单次超时：比通用的 15 秒长，让「慢但在跑」的查询有机会跑完，而不是被放弃后重来一遍。调用方自己设了超时的以它为准。 */
export const HEAVY_TIMEOUT_MS = 40_000
/** 同一页面同时在飞的重 GET 上限（服务端重道的上限是读连接数 − 1，默认 3，多个标签页 / 设备共用）。 */
export const MAX_HEAVY_CONCURRENCY = 3
/** 最多重试几次（不含第一次）。 */
export const MAX_RETRIES = 3
/** 第 n 次重试的基准等待是 RETRY_BASE_MS × 2^(n−1)。 */
export const RETRY_BASE_MS = 1500
/** 单次等待的上限（含 Retry-After）。 */
export const MAX_RETRY_DELAY_MS = 30_000
/** 从第一次发出算起的总预算：用完不再重试，每次重试的超时也不会超出它。 */
export const RETRY_TOTAL_BUDGET_MS = 75_000
/** 剩余预算不足这个数就不再开始新的一次（太短的尝试只是白占服务端一个名额）。 */
export const MIN_ATTEMPT_MS = 5_000

/** 去掉域名、查询串、baseURL 前缀与尾部斜杠，得到可以和 HEAVY_GET_PATTERNS 比较的路径。 */
export function normalizeApiPath(url: string | undefined, baseURL = '/api/v1'): string {
  let p = String(url ?? '')
  p = p.replace(/^[a-z][a-z0-9+.-]*:\/\/[^/]+/i, '')
  const cut = p.search(/[?#]/)
  if (cut >= 0) p = p.slice(0, cut)
  if (baseURL && (p === baseURL || p.startsWith(baseURL + '/'))) p = p.slice(baseURL.length)
  if (!p.startsWith('/')) p = '/' + p
  while (p.length > 1 && p.endsWith('/')) p = p.slice(0, -1)
  return p
}

/**
 * 取一个查询参数的值：先看地址上自带的查询串（服务端取同名参数时取第一个，地址在前），再看 axios 的 params（对象或 URLSearchParams）。
 * 只认字符串 / 数字 / 布尔（数组、对象会被 axios 序列化成别的键名，服务端根本看不到这个参数）；没有返回 undefined。
 */
function queryValue(url: string | undefined, params: unknown, name: string): string | undefined {
  const raw = String(url ?? '')
  const q = raw.indexOf('?')
  if (q >= 0) {
    const hash = raw.indexOf('#', q)
    const v = new URLSearchParams(raw.slice(q + 1, hash >= 0 ? hash : undefined)).get(name)
    if (v !== null) return v
  }
  if (params instanceof URLSearchParams) {
    const v = params.get(name)
    return v === null ? undefined : v
  }
  if (params !== null && typeof params === 'object') {
    const v = (params as Record<string, unknown>)[name]
    if (typeof v === 'string' || typeof v === 'number' || typeof v === 'boolean') return String(v)
  }
  return undefined
}

/**
 * 会话摘要接口有两种查法：完整摘要（每个会话合并六路消息流，四十多条查询，是重的）与 unread_only 变体（只算未读数，侧栏徽标用，轻的）。
 * 判断要和服务端 conversations.go 的 unreadOnlyRequested 一致："1" 或 "true"，不分大小写、忽略首尾空白。
 */
function isUnreadOnlySummaries(path: string, url: string | undefined, params: unknown): boolean {
  if (path !== '/conversation-summaries') return false
  const v = (queryValue(url, params, 'unread_only') ?? '').trim().toLowerCase()
  return v === '1' || v === 'true'
}

/**
 * 是不是重 GET（看方法、路径，以及摘要接口的 unread_only 参数）。轻量变体不进并发闸、不重试、不合并——
 * 侧栏徽标要的是「马上有答案」，排在三个重请求后面就失去了意义（服务端 lane.go 的 isLightVariant 同样放行它）。
 */
export function isHeavyGetRequest(method: string | undefined, url: string | undefined, baseURL?: string, params?: unknown): boolean {
  if (String(method ?? 'get').toLowerCase() !== 'get') return false
  const path = normalizeApiPath(url, baseURL ?? '/api/v1')
  if (!HEAVY_GET_PATTERNS.some(re => re.test(path))) return false
  return !isUnreadOnlySummaries(path, url, params)
}

// ── 数据变化信号（在途合并的安全阀） ──────────────────────────────────────────────

let dataEpoch = 0

/**
 * 告诉抗压层「数据可能已经变了」：实时流收到任何事件（含重连）、任何写请求完成（本模块在适配器里自动调用）都要调用。
 * 此后新来的重 GET 不再搭「变化之前就发出去」的在途请求。多调用没有副作用（只会少合并几个请求），漏调用才会读到旧数据。
 */
export function noteDataChanged(): void {
  dataEpoch++
}

/** 当前的数据变化计数（测试与诊断用）。 */
export function currentDataEpoch(): number {
  return dataEpoch
}

// ── 并发闸 ─────────────────────────────────────────────────────────────────

interface Waiter {
  resolve: (release: () => void) => void
  reject: (err: unknown) => void
  signal?: GenericAbortSignal | null
  onAbort?: () => void
}

/** 先进先出的并发闸：名额释放时直接交给队首，不经过「先减后加」的空档。 */
export class Gate {
  private active = 0
  private queue: Waiter[] = []

  constructor(readonly limit: number) {}

  /** 此刻占着名额的数量。 */
  get inUse(): number {
    return this.active
  }

  /** 此刻在排队等名额的数量。 */
  get waiting(): number {
    return this.queue.length
  }

  /** 拿一个名额；返回的 release 只有第一次调用有效。等待期间 signal 被取消就退出队列并以取消错误结束。 */
  acquire(signal?: GenericAbortSignal | null): Promise<() => void> {
    if (signal?.aborted) return Promise.reject(new CanceledError('canceled'))
    if (this.active < this.limit) {
      this.active++
      return Promise.resolve(this.makeRelease())
    }
    return new Promise<() => void>((resolve, reject) => {
      const waiter: Waiter = { resolve, reject, signal }
      if (signal) {
        waiter.onAbort = () => {
          const i = this.queue.indexOf(waiter)
          if (i >= 0) this.queue.splice(i, 1)
          reject(new CanceledError('canceled'))
        }
        signal.addEventListener?.('abort', waiter.onAbort, { once: true })
      }
      this.queue.push(waiter)
    })
  }

  private makeRelease(): () => void {
    let done = false
    return () => {
      if (done) return
      done = true
      const next = this.queue.shift()
      if (!next) {
        this.active--
        return
      }
      if (next.signal && next.onAbort) next.signal.removeEventListener?.('abort', next.onAbort)
      next.resolve(this.makeRelease()) // 名额原地交给队首，active 不变
    }
  }
}

// ── 重试判断与退避 ─────────────────────────────────────────────────────────────

export interface FailureVerdict {
  retry: boolean
  /** 服务端用 Retry-After 给的建议等待（毫秒，已限幅）。 */
  retryAfterMs?: number
}

/** 解析 Retry-After（秒数或 HTTP 日期），限幅在 [0, MAX_RETRY_DELAY_MS]；没有或解析不了返回 undefined。 */
export function parseRetryAfter(headers: unknown, nowMs: number = Date.now()): number | undefined {
  const h = headers as { get?: (name: string) => unknown; [k: string]: unknown } | null | undefined
  if (!h) return undefined
  const raw = typeof h.get === 'function' ? h.get('retry-after') : h['retry-after']
  if (raw === undefined || raw === null) return undefined
  const text = String(raw).trim()
  if (/^\d+$/.test(text)) return Math.min(Number(text) * 1000, MAX_RETRY_DELAY_MS)
  const at = Date.parse(text)
  if (Number.isNaN(at)) return undefined
  return Math.min(Math.max(0, at - nowMs), MAX_RETRY_DELAY_MS)
}

/**
 * 服务端用 503 + 响应体 {"error": <码>} 明确回答「这个功能现在不能用」的错误码：它是答案，不是过载，等多久都一样，所以不重试（#405）。
 * 目前只有全文检索的 search_unavailable（索引被关掉 / 环境变量强制关闭 / 引擎不支持 / 其它故障，internal/api/search.go 的 respondSearchUnavailable；
 * 界面据 reason 给出说明与「开启」按钮，api/search.ts 的 asUnavailable 认的是同一个码）。
 * 过载的 503 是 server_busy（internal/api/lane.go 的 rejectBusy，带 Retry-After），不在这里，仍然退避重试；新增「确定答案」型的 503 时在这里加码（resilience.test.ts 会读两个 Go 文件核对）。
 */
export const DEFINITIVE_503_CODES: readonly string[] = ['search_unavailable']

/** 只解析不超过这么长的响应体（代理的错误页之类的长文本不必解析，也不会是服务端的 JSON 答案）。 */
const MAX_ERROR_BODY_CHARS = 4096

/** 响应体里的 error 码；响应体不是 JSON 对象、没有字符串类型的 error、或者太长，都当没有（返回空串）。 */
function responseErrorCode(err: AxiosError): string {
  let data: unknown = err.response?.data
  // 抗压层装在适配器上，错误里的 response.data 还是原始文本（axios 要到适配器之后才解析），所以文本和已解析的对象都得认
  if (typeof data === 'string') {
    if (data.length > MAX_ERROR_BODY_CHARS) return ''
    try {
      data = JSON.parse(data)
    } catch {
      return ''
    }
  }
  if (data === null || typeof data !== 'object' || Array.isArray(data)) return ''
  const code = (data as { error?: unknown }).error
  return typeof code === 'string' ? code : ''
}

/** 这次失败值不值得重试：只有「服务器忙 / 没连上 / 超时」值得；取消、4xx、500、服务端的确定答案（DEFINITIVE_503_CODES）一律不重试（重试也不会变）。 */
export function classifyFailure(err: unknown): FailureVerdict {
  if (axios.isCancel(err) || !axios.isAxiosError(err)) return { retry: false }
  const status = err.response?.status
  if (status !== undefined) {
    if (status === 503 && DEFINITIVE_503_CODES.includes(responseErrorCode(err))) return { retry: false }
    if (status === 502 || status === 503 || status === 504) return { retry: true, retryAfterMs: parseRetryAfter(err.response?.headers) }
    return { retry: false }
  }
  if (err.code === 'ECONNABORTED' || err.code === 'ETIMEDOUT' || err.code === 'ERR_NETWORK') return { retry: true }
  return { retry: false }
}

/**
 * 第 retryNo（从 1 起）次重试前等多久：基准 RETRY_BASE_MS × 2^(n−1)；
 * 没有 Retry-After 时在 [0.75, 1.25) 倍里抖动；有 Retry-After 时取它与基准里较大的、再乘 [1, 1.5) 的抖动（只会更晚，不会早于服务端的建议，也避免一群页面同一秒重来）。
 */
export function backoffDelayMs(retryNo: number, retryAfterMs: number | undefined, random: () => number = Math.random): number {
  const expo = RETRY_BASE_MS * 2 ** Math.max(0, retryNo - 1)
  const delay = retryAfterMs !== undefined ? Math.max(retryAfterMs, expo) * (1 + 0.5 * random()) : expo * (0.75 + 0.5 * random())
  return Math.min(Math.round(delay), MAX_RETRY_DELAY_MS)
}

// ── 安装 ───────────────────────────────────────────────────────────────────

export interface ResilienceOptions {
  gate?: Gate
  /** 可取消的睡眠（测试里换成立即返回）。 */
  sleep?: (ms: number, signal?: GenericAbortSignal | null) => Promise<void>
  random?: () => number
  now?: () => number
  maxRetries?: number
}

export interface ResilienceStats {
  /** 发起过的重试次数（每次重试算一次）。 */
  retries: number
  /** 重试之后成功的请求数。 */
  recovered: number
  /** 用完重试次数 / 预算仍然失败的请求数。 */
  gaveUp: number
  /** 搭了在途请求、自己没有发出的请求数。 */
  deduped: number
  /** 因为并发上限排过队的次数。 */
  gateWaits: number
  /** 排队长度的历史最大值。 */
  maxGateQueue: number
}

export interface ResilienceHandle {
  stats(): ResilienceStats
  gate: Gate
}

function defaultSleep(ms: number, signal?: GenericAbortSignal | null): Promise<void> {
  return new Promise<void>((resolve, reject) => {
    if (signal?.aborted) {
      reject(new CanceledError('canceled'))
      return
    }
    const onAbort = () => {
      clearTimeout(timer)
      reject(new CanceledError('canceled'))
    }
    const timer = setTimeout(() => {
      signal?.removeEventListener?.('abort', onAbort)
      resolve()
    }, ms)
    signal?.addEventListener?.('abort', onAbort, { once: true })
  })
}

interface Flight {
  promise: Promise<AxiosResponse>
  /** 领头请求正在飞时，发出那一刻的数据变化计数；不在飞（排队 / 退避）时为 undefined。 */
  sentEpoch: number | undefined
}

/**
 * 给 axios 实例装上抗压层（包一层适配器）。返回统计与并发闸（测试 / 诊断用）。
 * 同一个实例不要装两次。
 */
export function installResilience(instance: AxiosInstance, opts: ResilienceOptions = {}): ResilienceHandle {
  const base: AxiosAdapter = axios.getAdapter(instance.defaults.adapter)
  const gate = opts.gate ?? new Gate(MAX_HEAVY_CONCURRENCY)
  const sleep = opts.sleep ?? defaultSleep
  const random = opts.random ?? Math.random
  const now = opts.now ?? (() => Date.now())
  const maxRetries = opts.maxRetries ?? MAX_RETRIES
  const flights = new Map<string, Flight>()
  const stats: ResilienceStats = { retries: 0, recovered: 0, gaveUp: 0, deduped: 0, gateWaits: 0, maxGateQueue: 0 }

  /** 能合并的请求的键；不能合并（带取消、自定义响应处理）返回 null。键里带上会改变服务端结果的那几个请求头（与服务端 laneKeyHeaders 一致）。 */
  function flightKey(config: InternalAxiosRequestConfig): string | null {
    if (config.signal || config.cancelToken || config.onDownloadProgress || config.onUploadProgress) return null
    const rt = config.responseType
    if (rt && rt !== 'json' && rt !== 'text') return null
    if (config.validateStatus && config.validateStatus !== instance.defaults.validateStatus) return null
    const header = (name: string): string => String(config.headers?.get?.(name) ?? '')
    return [
      instance.getUri(config),
      rt ?? '',
      header('Authorization'),
      header('X-Terminal-Unlock'),
      header('If-None-Match'),
      header('If-Modified-Since'),
    ].join('\n')
  }

  async function acquireSlot(signal?: GenericAbortSignal | null): Promise<() => void> {
    if (gate.inUse >= gate.limit) stats.gateWaits++
    const pending = gate.acquire(signal)
    if (gate.waiting > stats.maxGateQueue) stats.maxGateQueue = gate.waiting
    return pending
  }

  async function runHeavy(config: InternalAxiosRequestConfig, flight: Flight): Promise<AxiosResponse> {
    const startedAt = now()
    const baseTimeout = config.timeout === instance.defaults.timeout ? HEAVY_TIMEOUT_MS : (config.timeout ?? 0)
    let retries = 0
    let lastFailure: unknown
    for (;;) {
      const release = await acquireSlot(config.signal)
      const remaining = RETRY_TOTAL_BUDGET_MS - (now() - startedAt)
      if (retries > 0 && remaining < MIN_ATTEMPT_MS) {
        // 排队等名额时把预算耗得所剩无几：不再发一次注定来不及的尝试，把上一次的失败交出去
        release()
        stats.gaveUp++
        throw lastFailure
      }
      let failure: unknown
      try {
        const attempt: InternalAxiosRequestConfig = retries === 0 ? config : { ...config }
        attempt.timeout = baseTimeout > 0 ? (retries === 0 ? baseTimeout : Math.min(baseTimeout, remaining)) : baseTimeout
        flight.sentEpoch = dataEpoch
        const res = await base(attempt)
        if (retries > 0) stats.recovered++
        return res
      } catch (err) {
        failure = err
      } finally {
        flight.sentEpoch = undefined
        release()
      }
      const verdict = classifyFailure(failure)
      if (!verdict.retry) throw failure
      const delay = backoffDelayMs(retries + 1, verdict.retryAfterMs, random)
      if (retries >= maxRetries || now() - startedAt + delay + MIN_ATTEMPT_MS > RETRY_TOTAL_BUDGET_MS) {
        stats.gaveUp++
        throw failure
      }
      lastFailure = failure
      retries++
      stats.retries++
      await sleep(delay, config.signal)
    }
  }

  async function dispatch(config: InternalAxiosRequestConfig): Promise<AxiosResponse> {
    const method = String(config.method ?? 'get').toLowerCase()
    if (method !== 'get') {
      // 写请求原样发出；完成（无论成败）都算「数据可能变了」，之后的重 GET 不再搭更早发出的在途请求
      try {
        return await base(config)
      } finally {
        noteDataChanged()
      }
    }
    if (!isHeavyGetRequest(method, config.url, config.baseURL, config.params)) return base(config)

    const key = flightKey(config)
    if (key !== null) {
      const existing = flights.get(key)
      if (existing && (existing.sentEpoch === undefined || existing.sentEpoch === dataEpoch)) {
        stats.deduped++
        const shared = await existing.promise
        return { ...shared, config }
      }
    }
    const flight: Flight = { promise: undefined as unknown as Promise<AxiosResponse>, sentEpoch: undefined }
    if (key === null) {
      flight.promise = runHeavy(config, flight)
      return flight.promise
    }
    // 能被合并的请求：flight.promise 里放一份冻结的快照（data 还是适配器给的原始文本），搭车的人从快照各拷一份；领头自己也拿一份拷贝。
    // axios 在适配器之后会就地把 response.data 解析成对象——如果领头直接拿快照本身，搭车的人就可能拿到领头那份已解析的对象，一个调用方改了数据另一个也跟着变；
    // 冻结让这种写法在运行时立刻报错，而不是靠微任务的先后顺序碰巧没出事
    flight.promise = runHeavy(config, flight).then(res => Object.freeze({ ...res }))
    flights.set(key, flight)
    const clear = () => {
      if (flights.get(key) === flight) flights.delete(key)
    }
    flight.promise.then(clear, clear)
    return flight.promise.then(res => ({ ...res }))
  }

  instance.defaults.adapter = dispatch
  return { stats: () => ({ ...stats }), gate }
}
