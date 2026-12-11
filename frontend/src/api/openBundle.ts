/**
 * 会话切换的合并请求（#365 三期 S9）：把「同一个工作流、同一个人、同一个时间窗口里」发出的几个小 GET 打成一个请求。
 *
 * 为什么：切到一个会话，页面要同时取十几个只属于这个工作流的小接口（文档目录、提示词、所属项目、草稿、草稿图片、确认项与确认看板、
 * 任务进展、检查点、收件箱、分支动态）。每个都是一个请求：重 GET 还要被并发闸（resilience.ts，同时 3 个）排成一波一波地发，服务端对每个
 * 请求各做一次鉴权、分道、查库。打成一个包之后：一个请求、一次往返；服务端在内部并发地各跑一遍（internal/api/open_bundle.go）。
 *
 * 做法：**不改任何调用方**。这里在 axios 适配器链上、抗压层（installResilience）的外面再包一层：
 *   1. 请求到达适配器时，若它是白名单里的「工作流子资源 GET」（见 bundleTargetOf），先不发，放进一个只有 BUNDLE_WINDOW_MS 的小窗口；
 *   2. 窗口结束时同一个人、同一个工作流的请求凑成一个包发出去（只有一项就按原样单独发）；
 *   3. 包里每一项的结果还原成一份与单独请求形状相同的响应（data 是原始 JSON 文本，由 axios 照常为每个调用方各解析一份），
 *      所以拦截器、transformResponse、各调用方的错误处理都不知道包的存在。
 *
 * 不变量（任何一条被破坏都是缺陷，对应的测试在 openBundle.test.ts）：
 *   - 新鲜度：只有「还没发出」的包能收新请求，**绝不搭已经在飞的包**——在飞的包可能在某次写入之前就在服务端执行了；
 *   - 304 只在服务端确认时才复用：每一项带着页面手里的 ETag（e），服务端对比之后才回 304；页面不会自己判断「还新鲜」；
 *   - 失败一律回退：包失败、某一项不是 200 / 304、响应形状不对，对应的请求都原样走单独请求（继续享受抗压层的重试与并发闸），
 *     所以包最坏的结果是「多了一次失败的请求」，不会让页面少一份数据；
 *   - 断路器：包整体失败后一段时间内不再打包（404 / 405 / 400 / 形状不对 = 服务端不认识这个协议，隔久一点；其余 = 暂时不行，隔 1 分钟），
 *     期间一切照旧单独发；localStorage 的 relaymesh_open_bundle 设成 0 可以整个关掉（灰度开关）；
 *   - 隔离：不同的人（Authorization）、不同的工作流、不同的 baseURL 永远不进同一个包，ETag 缓存也按这三者分开。
 *
 * 页面自己的 ETag 缓存（PartCache）：包的响应是 no-store，浏览器不会替我们缓存每一项，所以这里记下每一项最近一次的 ETag 与正文文本，
 * 下一次打包时随请求带上；服务端说没变（304）就用手里这份文本。它与浏览器 HTTP 缓存对单独请求做的事等价（再校验、没变就复用）。
 * 容量有限（条数与总字符数两道上限，最久没用的先丢）；只存正文文本、不存解析后的对象，每个调用方拿到的都是自己解析出来的一份。
 */
import axios, { AxiosHeaders } from 'axios'
import type { AxiosAdapter, AxiosInstance, AxiosResponse, InternalAxiosRequestConfig } from 'axios'
import { normalizeApiPath } from './resilience'

/** 可以进包的子路径（相对 /workflows/:id/）。与服务端 internal/api/open_bundle.go 的 bundleParts 是同一份，openBundle.test.ts 读 Go 源码逐条核对。 */
export const BUNDLE_PART_NAMES: readonly string[] = [
  'docs',
  'phase',
  'prompts',
  'project',
  'drafts',
  'draft-images',
  'confirms',
  'confirms/board',
  'work-updates',
  'checkpoints',
  'inbox',
  'branch-feed',
]

/** 与服务端同名常量一致（测试核对）：一个包最多几项、单项查询串与 ETag 的字节上限。 */
export const BUNDLE_MAX_PARTS = 16
export const BUNDLE_MAX_SUB_QUERY = 512
export const BUNDLE_MAX_ETAG = 128
/** 编码后的整个包地址上限：反向代理的请求行上限通常是 8 KB，留足余量；超过就不打包（原样单独发）。 */
export const BUNDLE_MAX_URL_LENGTH = 6000
/** 凑包的窗口：第一个符合条件的请求进来之后等这么久再发（同一次切换里各个 store 的请求几乎是同一个宏任务里发出的）。 */
export const BUNDLE_WINDOW_MS = 10
/** 包本身的超时：服务端自己 30 秒收尾，这里稍长一点，让服务端的「部分完成」有机会回来。 */
export const BUNDLE_TIMEOUT_MS = 35_000
/** 包整体失败之后多久不再打包：暂时不行（网络 / 5xx / 429）与服务端不认识协议（404 / 405 / 400 / 形状不对）。 */
export const BREAKER_SHORT_MS = 60_000
export const BREAKER_LONG_MS = 10 * 60_000
/** 页面自己的 ETag 缓存上限。 */
export const PART_CACHE_MAX_ENTRIES = 64
export const PART_CACHE_MAX_CHARS = 4_000_000
/** 灰度开关：localStorage 里设成 '0' 就整个关掉（只影响本浏览器，刷新页面生效）。 */
export const BUNDLE_SWITCH_KEY = 'relaymesh_open_bundle'

const BUNDLE_VERSION = 1

function escapeRe(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\/]/g, '\\$&')
}

const PART_RE = new RegExp(`^/workflows/([^/]+)/(${BUNDLE_PART_NAMES.map(escapeRe).join('|')})$`)

export interface BundleTarget {
  /** 工作流编号，保持它在地址里的样子（已经 encodeURIComponent 过）。 */
  workflow: string
  /** 子路径名（白名单里的一个）。 */
  name: string
  /** 查询串（不含问号；没有就是空串）。 */
  query: string
  /** 同一个包里「同一项」的键：名字 + 查询串。 */
  part: string
  /** 隔离键：baseURL、工作流、Authorization 三者相同才能进同一个包、共用 ETag 缓存。 */
  scope: string
}

/** 查询串必须是已经编码过的可打印 ASCII（不含空白、控制字符、井号、分号），且百分号转义合法——与服务端的校验同样严格，免得一项把整个包拖成 400。 */
export function isBundleSafeQuery(query: string): boolean {
  if (query.length > BUNDLE_MAX_SUB_QUERY) return false
  for (let i = 0; i < query.length; i++) {
    const c = query.charCodeAt(i)
    if (c <= 0x20 || c >= 0x7f || c === 0x23 /* # */ || c === 0x3b /* ; */) return false
    if (c === 0x25 /* % */ && !/^[0-9a-fA-F]{2}$/.test(query.slice(i + 1, i + 3))) return false
  }
  return true
}

function isBundleSafeETag(etag: string): boolean {
  if (etag.length > BUNDLE_MAX_ETAG) return false
  for (let i = 0; i < etag.length; i++) {
    const c = etag.charCodeAt(i)
    if (c < 0x20 || c >= 0x7f) return false
  }
  return true
}

/**
 * 这个请求能不能进包；能就给出它在包里的位置，不能返回 null（原样单独发）。
 * 只收：GET、相对地址、白名单里的工作流子资源、没有取消 / 进度回调 / 自定义状态判定 / 非文本响应、调用方没有自己带条件请求头。
 */
export function bundleTargetOf(instance: AxiosInstance, config: InternalAxiosRequestConfig): BundleTarget | null {
  if (String(config.method ?? 'get').toLowerCase() !== 'get') return null
  if (config.signal || config.cancelToken || config.onDownloadProgress || config.onUploadProgress) return null
  const rt = config.responseType
  if (rt && rt !== 'json' && rt !== 'text') return null
  if (config.validateStatus && config.validateStatus !== instance.defaults.validateStatus) return null
  if (config.data !== undefined && config.data !== null) return null
  const header = (name: string): string => String(config.headers?.get?.(name) ?? '')
  if (header('If-None-Match') || header('If-Modified-Since') || header('X-Terminal-Unlock')) return null
  const url = String(config.url ?? '')
  if (/^[a-z][a-z0-9+.-]*:\/\//i.test(url) || url.startsWith('//')) return null

  const baseURL = config.baseURL ?? '/api/v1'
  let uri: string
  try {
    uri = instance.getUri(config)
  } catch {
    return null
  }
  const path = normalizeApiPath(uri, baseURL)
  const m = PART_RE.exec(path)
  if (!m) return null
  const qi = uri.indexOf('?')
  let query = qi >= 0 ? uri.slice(qi + 1) : ''
  const hash = query.indexOf('#')
  if (hash >= 0) query = query.slice(0, hash)
  if (!isBundleSafeQuery(query)) return null
  const [, workflow, name] = m
  return {
    workflow,
    name,
    query,
    part: query ? `${name}?${query}` : name,
    scope: `${baseURL}\n${workflow}\n${header('Authorization')}`,
  }
}

// ── 页面自己的 ETag 缓存 ───────────────────────────────────────────

interface CacheEntry {
  etag: string
  text: string
}

class PartCache {
  private readonly map = new Map<string, CacheEntry>()
  private chars = 0
  constructor(
    private readonly maxEntries: number,
    private readonly maxChars: number,
  ) {}

  get size(): number {
    return this.map.size
  }
  get totalChars(): number {
    return this.chars
  }

  /** 取一份并算作「刚用过」。 */
  get(key: string): CacheEntry | undefined {
    const e = this.map.get(key)
    if (e) {
      this.map.delete(key)
      this.map.set(key, e)
    }
    return e
  }

  set(key: string, entry: CacheEntry): void {
    const old = this.map.get(key)
    if (old) this.chars -= old.text.length
    this.map.delete(key)
    if (entry.text.length > this.maxChars) return // 单份就超过总上限：不记（下次照常整份取）
    this.map.set(key, entry)
    this.chars += entry.text.length
    while (this.map.size > this.maxEntries || this.chars > this.maxChars) {
      const oldest = this.map.keys().next()
      if (oldest.done) break
      const victim = this.map.get(oldest.value)
      this.map.delete(oldest.value)
      if (victim) this.chars -= victim.text.length
    }
  }

  delete(key: string): void {
    const old = this.map.get(key)
    if (old) this.chars -= old.text.length
    this.map.delete(key)
  }

  clear(): void {
    this.map.clear()
    this.chars = 0
  }
}

// ── 统计 ───────────────────────────────────────────────────────

export interface BundleStats {
  /** 发出的包数（成功与失败都算）。 */
  batches: number
  /** 包里装的项数合计。 */
  parts: number
  /** 打包省下的请求数：成功的包里调用方（含搭在同一项上的重复请求）总数减 1，累计。 */
  saved: number
  /** 服务端回 304、用页面手里那份文本的项数。 */
  reused: number
  /** 服务端回 200、带来新正文的项数。 */
  fresh: number
  /** 搭在同一项上的重复请求（同一个窗口里同一地址）数。 */
  merged: number
  /** 回退成单独请求的项数（包失败 / 该项不是 200 或 304）。 */
  fallback: number
  /** 失败的包数（网络 / 状态码 / 形状）。 */
  failed: number
  /** 窗口结束时只有一项、按原样单独发的次数。 */
  lone: number
  /** 因为开关关了 / 断路器没过期而没有进窗口的请求数。 */
  bypassed: number
  /** 断路器跳闸的次数。 */
  tripped: number
}

function zeroStats(): BundleStats {
  return { batches: 0, parts: 0, saved: 0, reused: 0, fresh: 0, merged: 0, fallback: 0, failed: 0, lone: 0, bypassed: 0, tripped: 0 }
}

const globalStats: BundleStats = zeroStats()

export function bundleStatsSnapshot(): BundleStats {
  return { ...globalStats }
}

export function resetBundleStats(): void {
  Object.assign(globalStats, zeroStats())
}

export interface BundleStatsHandle {
  snapshot(): BundleStats
  reset(): void
}

/** 把 snapshot / reset 挂到 target.__rmBundleStats 上（只有次数，不含任何内容；只读验收脚本用它核对「请求确实被合并了」）。 */
export function installBundleStats(target: { __rmBundleStats?: BundleStatsHandle }): BundleStatsHandle {
  const handle: BundleStatsHandle = { snapshot: bundleStatsSnapshot, reset: resetBundleStats }
  target.__rmBundleStats = handle
  return handle
}

// ── 安装 ───────────────────────────────────────────────────────

export interface OpenBundleOptions {
  now?: () => number
  setTimer?: (fn: () => void, ms: number) => unknown
  clearTimer?: (h: unknown) => void
  /** 读灰度开关用的存储；默认取 globalThis.localStorage（没有就当没关）。 */
  storage?: Pick<Storage, 'getItem'> | null
  windowMs?: number
  maxEntries?: number
  maxChars?: number
}

export interface OpenBundleHandle {
  /** 立刻把所有正在凑的包发出去（测试用）。 */
  flushNow(): void
  /** 断路器还要多久过期（毫秒）；没跳闸是 0。 */
  breakerLeftMs(): number
  /** 手动解除断路器（测试用）。 */
  resetBreaker(): void
  /** 页面自己的 ETag 缓存的规模。 */
  cacheSize(): { entries: number; chars: number }
  clearCache(): void
}

interface Waiter {
  config: InternalAxiosRequestConfig
  resolve(res: AxiosResponse): void
  reject(err: unknown): void
  /** 已经交出结果（成功或失败）。兜底路径只重发还没交出结果的调用方，绝不让一个调用方永远等下去，也不让它拿到两次。 */
  done: boolean
}

interface PendingPart {
  target: BundleTarget
  waiters: Waiter[]
  /** 发出那一刻页面手里这一项的 ETag 与正文；回包时的 304 只对得上它（缓存之后被挤掉也不影响）。 */
  sent?: CacheEntry
}

interface PendingBatch {
  scope: string
  workflow: string
  parts: Map<string, PendingPart>
  timer: unknown
  /** 借用第一个请求的配置当「模板」（baseURL、请求头、transform 等），包请求用它的副本。 */
  template: InternalAxiosRequestConfig
}

type Verdict = { ok: true; parts: Array<{ s: number; e?: string; ra?: string; b?: string }> } | { ok: false; long: boolean }

function parseBundle(res: AxiosResponse, expected: number): Verdict {
  let body: unknown = res.data
  if (typeof body === 'string') {
    try {
      body = JSON.parse(body)
    } catch {
      return { ok: false, long: true }
    }
  }
  const b = body as { v?: unknown; parts?: unknown } | null
  if (!b || typeof b !== 'object' || b.v !== BUNDLE_VERSION || !Array.isArray(b.parts) || b.parts.length !== expected) {
    return { ok: false, long: true }
  }
  for (const p of b.parts) {
    if (!p || typeof p !== 'object' || typeof (p as { s?: unknown }).s !== 'number') return { ok: false, long: true }
  }
  return { ok: true, parts: b.parts as Array<{ s: number; e?: string; ra?: string; b?: string }> }
}

/**
 * 给 axios 实例装上合并请求层（包一层适配器）。必须在 installResilience 之后装：单独发出的请求与回退的请求都交给抗压层。
 * 同一个实例不要装两次。
 */
export function installOpenBundle(instance: AxiosInstance, opts: OpenBundleOptions = {}): OpenBundleHandle {
  const next: AxiosAdapter = axios.getAdapter(instance.defaults.adapter)
  const now = opts.now ?? (() => Date.now())
  const setTimer = opts.setTimer ?? ((fn: () => void, ms: number) => setTimeout(fn, ms))
  const clearTimer = opts.clearTimer ?? ((h: unknown) => clearTimeout(h as ReturnType<typeof setTimeout>))
  const windowMs = opts.windowMs ?? BUNDLE_WINDOW_MS
  const cache = new PartCache(opts.maxEntries ?? PART_CACHE_MAX_ENTRIES, opts.maxChars ?? PART_CACHE_MAX_CHARS)
  const batches = new Map<string, PendingBatch>()
  let breakerUntil = 0

  function switchedOff(): boolean {
    try {
      const storage = opts.storage === undefined ? (globalThis as { localStorage?: Storage }).localStorage : opts.storage
      return storage?.getItem(BUNDLE_SWITCH_KEY) === '0'
    } catch {
      return false
    }
  }

  function trip(long: boolean): void {
    breakerUntil = now() + (long ? BREAKER_LONG_MS : BREAKER_SHORT_MS)
    globalStats.tripped++
  }

  function synth(config: InternalAxiosRequestConfig, text: string, etag: string, outer: AxiosResponse): AxiosResponse {
    const headers = new AxiosHeaders()
    headers.set('content-type', 'application/json; charset=utf-8')
    if (etag) headers.set('etag', etag)
    // 滑动续期的新令牌在包的响应头里（外层请求经过同一套鉴权中间件）：每一项都带上，拦截器照常处理（重复设置同一个值没有副作用）
    const renewed = (outer.headers as { get?: (n: string) => unknown } | undefined)?.get?.('x-renewed-token')
    if (renewed) headers.set('x-renewed-token', String(renewed))
    return { data: text, status: 200, statusText: 'OK', headers, config, request: outer.request }
  }

  function ok(w: Waiter, res: AxiosResponse): void {
    if (w.done) return
    w.done = true
    w.resolve(res)
  }

  function fail(w: Waiter, err: unknown): void {
    if (w.done) return
    w.done = true
    w.reject(err)
  }

  /** 这些调用方回退成各自的单独请求（交给抗压层：并发闸、重试、退避都照旧）。 */
  function resend(waiters: Waiter[]): void {
    for (const w of waiters) {
      if (w.done) continue
      globalStats.fallback++
      next(w.config).then(res => ok(w, res), err => fail(w, err))
    }
  }

  function fallback(part: PendingPart): void {
    resend(part.waiters)
  }

  function deliver(part: PendingPart, text: string, etag: string, outer: AxiosResponse): void {
    for (const w of part.waiters) ok(w, synth(w.config, text, etag, outer))
  }

  function sendLone(batch: PendingBatch): void {
    // 窗口结束时只有一项：没有合并的收益，原样单独发（同一项的重复请求共用一次单独请求的结果，每个调用方各解析一份）
    globalStats.lone++
    const [part] = [...batch.parts.values()]
    const [lead, ...rest] = part.waiters
    if (rest.length > 0) globalStats.merged += rest.length
    next(lead.config).then(
      res => {
        ok(lead, res)
        for (const w of rest) ok(w, { ...res, config: w.config })
      },
      err => {
        fail(lead, err)
        // 搭车的人不继承领头的失败：各自再发一次（它们本来就是各自的请求）
        resend(rest)
      },
    )
  }

  async function sendBatch(batch: PendingBatch): Promise<void> {
    const parts = [...batch.parts.values()]
    const reqs = parts.map(p => {
      p.sent = cache.get(`${batch.scope}\n${p.target.part}`)
      const r: { p: string; e?: string } = { p: p.target.part }
      if (p.sent && isBundleSafeETag(p.sent.etag)) r.e = p.sent.etag
      return r
    })
    const baseURL = batch.template.baseURL ?? '/api/v1'
    const url = `/workflows/${batch.workflow}/open-bundle?q=${encodeURIComponent(JSON.stringify(reqs))}`
    if (baseURL.length + url.length > BUNDLE_MAX_URL_LENGTH) {
      // 地址太长（极少见：很多项都带很长的查询串）：不打包
      for (const p of parts) fallback(p)
      return
    }
    const headers = new AxiosHeaders(batch.template.headers as AxiosHeaders) // 副本：适配器会就地改请求头，不能动调用方那份
    const cfg: InternalAxiosRequestConfig = {
      ...batch.template,
      method: 'get',
      url,
      params: undefined,
      data: undefined,
      timeout: BUNDLE_TIMEOUT_MS,
      headers,
      signal: undefined,
      cancelToken: undefined,
      onDownloadProgress: undefined,
      onUploadProgress: undefined,
      responseType: undefined,
    }
    globalStats.batches++
    globalStats.parts += parts.length
    let res: AxiosResponse
    try {
      res = await next(cfg)
    } catch (err) {
      globalStats.failed++
      const status = (err as { response?: { status?: number } } | undefined)?.response?.status
      // 401 / 403 是登录状态的事（回退的单独请求会照常触发「未登录」处理），不是包的问题，不跳闸；其余按「暂时不行」或「不认识协议」跳闸
      if (status !== 401 && status !== 403) trip(status === 400 || status === 404 || status === 405)
      for (const p of parts) fallback(p)
      return
    }
    const verdict = parseBundle(res, parts.length)
    if (!verdict.ok) {
      globalStats.failed++
      trip(verdict.long)
      for (const p of parts) fallback(p)
      return
    }
    globalStats.saved += Math.max(0, parts.reduce((n, p) => n + p.waiters.length, 0) - 1)
    parts.forEach((p, i) => {
      const r = verdict.parts[i]
      const key = `${batch.scope}\n${p.target.part}`
      if (r.s === 200 && typeof r.b === 'string' && r.b !== '') {
        globalStats.fresh++
        const etag = typeof r.e === 'string' ? r.e : ''
        if (etag && isBundleSafeETag(etag)) cache.set(key, { etag, text: r.b })
        else cache.delete(key)
        deliver(p, r.b, etag, res)
      } else if (r.s === 304 && p.sent && p.sent.etag !== '' && r.e === p.sent.etag) {
        globalStats.reused++
        cache.get(key) // 算作刚用过
        deliver(p, p.sent.text, p.sent.etag, res)
      } else {
        fallback(p)
      }
    })
  }

  function flush(batch: PendingBatch): void {
    if (batches.get(batch.scope) === batch) batches.delete(batch.scope)
    clearTimer(batch.timer)
    if (batch.parts.size < 2) {
      sendLone(batch)
      return
    }
    // 兜底：处理包的结果时不管出了什么错，还没拿到结果的调用方一律回退成单独请求，不会悬在那里
    sendBatch(batch).catch(() => {
      globalStats.failed++
      for (const p of batch.parts.values()) resend(p.waiters)
    })
  }

  function enqueue(target: BundleTarget, config: InternalAxiosRequestConfig): Promise<AxiosResponse> {
    return new Promise<AxiosResponse>((resolve, reject) => {
      let batch = batches.get(target.scope)
      if (!batch) {
        batch = { scope: target.scope, workflow: target.workflow, parts: new Map(), timer: undefined, template: config }
        const created = batch
        created.timer = setTimer(() => flush(created), windowMs)
        batches.set(target.scope, created)
      }
      let part = batch.parts.get(target.part)
      if (part) globalStats.merged++
      else {
        part = { target, waiters: [] }
        batch.parts.set(target.part, part)
      }
      part.waiters.push({ config, resolve, reject, done: false })
      // 满了就立刻发（下一个请求会开新的包）
      if (batch.parts.size >= BUNDLE_MAX_PARTS) flush(batch)
    })
  }

  function adapter(config: InternalAxiosRequestConfig): Promise<AxiosResponse> {
    const target = bundleTargetOf(instance, config)
    if (!target) return next(config) as Promise<AxiosResponse>
    if (switchedOff() || now() < breakerUntil) {
      globalStats.bypassed++
      return next(config) as Promise<AxiosResponse>
    }
    return enqueue(target, config)
  }

  instance.defaults.adapter = adapter
  return {
    flushNow() {
      for (const b of [...batches.values()]) flush(b)
    },
    breakerLeftMs: () => Math.max(0, breakerUntil - now()),
    resetBreaker() {
      breakerUntil = 0
    },
    cacheSize: () => ({ entries: cache.size, chars: cache.totalChars }),
    clearCache: () => cache.clear(),
  }
}
