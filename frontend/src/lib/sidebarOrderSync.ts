// 侧栏手动顺序的同步状态机（#318，D-470）：本机缓存 → 读取 → 升级当天的一次性快照 → 乐观移动 → 防抖写回 → 409 重放 → 失败重试。
//
// 不依赖 Vue / Pinia / 浏览器全局，依赖（接口、定时器、本机存储、当前条目）都从构造参数注入，所以能用单测把每条分支跑一遍；
// stores/sidebarOrder.ts 只负责把它的状态接成响应式、并在 SSE 事件 / 连上之后补取时调用它。
//
// 几条不变量（改动前先想一遍）：
//   1. 本地的「还没保存成功的移动」（pending）永远不会被一次读取的结果悄悄覆盖——读取只在没有 pending、也没有在途写回时才生效；
//      服务器比本地依据的更新，会在写回时以 409 的形式暴露，再用 replayMoves 在服务器最新的键表上重做 pending（你最后一次移动不丢，别的设备的移动也不丢）。
//   2. 一次写回在途期间发生的新移动，既已体现在 keys 里、也留在 pending 里：写回成功只摘掉「发出时已覆盖」的那几个。
//   3. 版本 0 = 服务器上还没有手动顺序：此时不启用手动顺序（active = false，界面继续用旧规则），快照写回成功才启用。
//   4. 本机缓存只用来避免刷新后先闪一下旧规则；服务器永远是真源（读取成功且没有 pending 就整体采用服务器的）。
//   5. 绝不清理键表里「当前看不见」的键（已归档、已删除进回收站的会话要能回到原位）；超限才由 normalizeForSave 截断。
import {
  SIDEBAR_ORDER_MAX_KEYS,
  applyMove,
  composeFullOrder,
  legacySnapshotKeys,
  normalizeForSave,
  orderKey,
  replayMoves,
  type MoveOp,
  type OrderItem,
} from './sidebarOrder'

/** 服务器上的一份键表。 */
export interface SidebarOrderState {
  version: number
  keys: string[]
}

/** 409：服务器上的键表比本地依据的更新；order 是服务器当前的。 */
export class SidebarOrderConflict extends Error {
  readonly order: SidebarOrderState
  constructor(order: SidebarOrderState) {
    super('侧栏顺序已在别处被修改')
    this.name = 'SidebarOrderConflict'
    this.order = order
  }
}

export interface SidebarOrderTransport {
  get(): Promise<SidebarOrderState>
  /** base_version 与服务器当前版本不一致时必须抛 SidebarOrderConflict。 */
  put(baseVersion: number, keys: string[]): Promise<SidebarOrderState>
}

export interface KeyValueStorage {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
}

export interface SidebarOrderSyncDeps {
  api: SidebarOrderTransport
  /** 此刻侧栏拥有的全部条目（含已归档；compose / 重放 / 快照 / 截断都读它）。 */
  items: () => readonly OrderItem[]
  storage?: KeyValueStorage | null
  setTimer?: (fn: () => void, ms: number) => unknown
  clearTimer?: (handle: unknown) => void
  /** 状态有变化（keys / version / loaded / unsynced）：让响应式层同步。 */
  onState?: () => void
  /** 要提示给用户的失败（保存冲突放弃、保存失败）。 */
  onError?: (message: string) => void
  /** 连续移动合并成一次写回的等待（毫秒）。 */
  debounceMs?: number
  /** 网络 / 服务器错误之后的重试间隔（毫秒），用完为止。 */
  retryDelaysMs?: readonly number[]
  /** 一次写回遇到 409 最多重放几次。 */
  maxReplays?: number
  /** 一份读取结果被取走前的合并等待（毫秒；SSE 事件连发时只读一次）。 */
  reloadDebounceMs?: number
}

export const SIDEBAR_ORDER_CACHE_KEY = 'relaymesh_sidebar_order_cache'

/** 取出接口错误里给用户看的那句话。 */
function messageOf(err: unknown): string {
  const e = err as { isAxiosError?: boolean; response?: { status?: number; data?: { error?: string } }; message?: string }
  if (e?.response?.data?.error) return e.response.data.error
  // 请求发出去了但没有响应 = 网络不通 / 服务器没起来（axios 的原话是英文的 “Network Error”）：说清楚现状，而不是转述它
  if (e?.isAxiosError && !e.response) return '连不上服务器，顺序已在本机生效，会自动重试'
  if (e?.response?.status) return `服务器返回 ${e.response.status}`
  return e?.message || '请稍后重试'
}

function isConflict(err: unknown): err is SidebarOrderConflict {
  return err instanceof SidebarOrderConflict
}

/** 本机缓存读出来的值要先验形状：任何一处不对整份丢弃（缓存只是优化，丢了无所谓）。 */
export function parseCache(raw: string | null): SidebarOrderState | null {
  if (!raw) return null
  try {
    const v = JSON.parse(raw) as { version?: unknown; keys?: unknown }
    if (typeof v.version !== 'number' || !Number.isInteger(v.version) || v.version < 1) return null
    if (!Array.isArray(v.keys) || v.keys.length > SIDEBAR_ORDER_MAX_KEYS) return null
    if (!v.keys.every(k => typeof k === 'string')) return null
    return { version: v.version, keys: v.keys as string[] }
  } catch {
    return null
  }
}

export class SidebarOrderSync {
  /** 当前使用的键表：服务器已确认的，加上本地还没保存成功的移动（乐观）。 */
  keys: string[] = []
  /** 与 keys 的服务器部分对应的版本；0 = 服务器上还没有手动顺序。 */
  version = 0
  /** 本次页面里是否已经成功读到过一次服务器。 */
  loaded = false
  /** 有保存没成功（网络 / 服务器错误）：界面上提示「顺序还没同步」。 */
  unsynced = false

  private pending: MoveOp[] = []
  private inFlight = false
  private snapshotting = false
  private loadSeq = 0
  private saveTimer: unknown = null
  private reloadTimer: unknown = null
  /** 合并等待中的读取要追上的版本（连发的事件取最大值），以及等待中有没有「没带版本」的事件。 */
  private reloadWant = 0
  private reloadAny = false
  private retryTimer: unknown = null
  private retryCount = 0
  private errorShown = false
  private readonly deps: SidebarOrderSyncDeps

  constructor(deps: SidebarOrderSyncDeps) {
    this.deps = deps
    const cached = parseCache(this.readStorage())
    if (cached) {
      this.keys = cached.keys
      this.version = cached.version
    }
  }

  /** 手动顺序是否生效：版本 ≥ 1（服务器或本机缓存里有）。否则界面用旧规则。 */
  get active(): boolean {
    return this.version >= 1
  }

  /** 有没有还没保存成功的移动。 */
  get hasPending(): boolean {
    return this.pending.length > 0 || this.inFlight
  }

  // ───────────────────────── 读取 ─────────────────────────

  /** 读一次服务器。没有 pending、也没有在途写回时才采用；否则让后面的写回 / 409 重放去对账。 */
  async load(): Promise<void> {
    const seq = ++this.loadSeq
    let res: SidebarOrderState
    try {
      res = await this.deps.api.get()
    } catch (err) {
      console.warn('[sidebar-order] 读取侧栏顺序失败', messageOf(err))
      return
    }
    if (seq !== this.loadSeq) return // 之后又发起了写回或更新的读取：这份可能已经过时
    this.loaded = true
    if (this.hasPending) {
      this.emit()
      return
    }
    this.adopt(res)
  }

  /** SSE sidebar_order_updated：别处（别的标签页 / 设备）改了顺序。带的版本不比本地新（多半是自己刚写的回声）就忽略。 */
  onServerEvent(version?: number): void {
    if (typeof version === 'number') {
      if (version <= this.version) return
      this.reloadWant = Math.max(this.reloadWant, version)
    } else {
      this.reloadAny = true
    }
    this.clear(this.reloadTimer)
    this.reloadTimer = this.timer(() => {
      this.reloadTimer = null
      const any = this.reloadAny
      const want = this.reloadWant
      this.reloadAny = false
      this.reloadWant = 0
      // 等待期间本地已经追上了事件里的版本（另一次读取或自己的写回已经采用了它）：不必再多读一次；有没带版本的事件混在里面则照读
      if (!any && want <= this.version) return
      void this.load()
    }, this.deps.reloadDebounceMs ?? 150)
  }

  // ───────────────────────── 升级当天的一次性快照 ─────────────────────────

  /**
   * 服务器上还没有手动顺序（版本 0）时，把当前所有条目按旧规则排一次写上去，之后旧规则不再参与排序。
   * ready = 会话列表与任务列表都已成功取到（取到一半就快照会把还没出现的条目当成「新条目」顶到最前面）。
   */
  async trySnapshot(ready: boolean): Promise<void> {
    if (!ready || !this.loaded || this.version !== 0 || this.snapshotting || this.hasPending) return
    const items = this.deps.items()
    if (items.length === 0) return
    this.snapshotting = true
    this.loadSeq++
    try {
      const res = await this.deps.api.put(0, legacySnapshotKeys(items))
      this.adopt(res)
      this.retryCount = 0
      this.setUnsynced(false)
    } catch (err) {
      if (isConflict(err)) {
        this.adopt(err.order) // 别的设备抢先快照了：采用它的
      } else {
        // 快照失败不打扰用户（界面继续用旧规则，什么都没变）；稍后重试
        console.warn('[sidebar-order] 写入初始顺序失败', messageOf(err))
        this.scheduleRetry(() => void this.trySnapshot(true))
      }
    } finally {
      this.snapshotting = false
    }
  }

  // ───────────────────────── 移动与写回 ─────────────────────────

  /** 乐观执行一次移动并安排写回。手动顺序没生效（版本 0）或没有实际变化时什么也不做，返回是否真的移动了。 */
  move(op: MoveOp): boolean {
    if (!this.active) return false
    const full = composeFullOrder(this.deps.items(), this.keys)
    const next = applyMove(full, op)
    if (next.length === full.length && next.every((k, i) => k === full[i])) return false
    this.keys = next
    this.pending.push(op)
    this.errorShown = false
    this.writeStorage()
    this.emit()
    this.scheduleSave()
    return true
  }

  /** 立刻写回（页面隐藏前尽力而为；测试也用它跳过防抖）。 */
  async flush(): Promise<void> {
    this.clear(this.saveTimer)
    this.saveTimer = null
    await this.save()
  }

  private scheduleSave(): void {
    this.clear(this.saveTimer)
    this.saveTimer = this.timer(() => {
      this.saveTimer = null
      void this.save()
    }, this.deps.debounceMs ?? 120)
  }

  private presentKeys(): Set<string> {
    return new Set(this.deps.items().map(orderKey))
  }

  private async save(): Promise<void> {
    if (this.inFlight || this.pending.length === 0) return
    this.inFlight = true
    this.loadSeq++ // 让在途的读取作废，免得它的旧数据盖掉这次写回
    let replays = 0
    try {
      for (;;) {
        const covered = this.pending.length
        const sent = normalizeForSave(this.keys, this.presentKeys())
        try {
          const res = await this.deps.api.put(this.version, sent)
          this.version = res.version
          this.pending.splice(0, covered)
          // 写回期间没有新移动：与服务器保持一致（含超限截断）；有的话 keys 已经领先于响应，保留本地
          if (this.pending.length === 0) this.keys = res.keys
          this.retryCount = 0
          this.errorShown = false
          this.setUnsynced(false)
          this.writeStorage()
          this.emit()
          break
        } catch (err) {
          if (isConflict(err)) {
            replays++
            if (replays > (this.deps.maxReplays ?? 3)) {
              // 一直追不上（别的设备在持续写）：放弃本地的移动，采用服务器上的，并告诉用户
              this.pending = []
              this.adopt(err.order)
              this.fail('侧栏顺序一直在被别处修改，这次的调整没有保存，已恢复为最新顺序')
              break
            }
            this.version = err.order.version
            this.keys = replayMoves(this.deps.items(), err.order.keys, this.pending)
            this.writeStorage()
            this.emit()
            continue
          }
          this.setUnsynced(true)
          this.fail(`保存侧栏顺序失败：${messageOf(err)}`)
          this.scheduleRetry(() => void this.save())
          break
        }
      }
    } finally {
      this.inFlight = false
    }
    // 写回期间又有新的移动（且这次没有失败）：接着写
    if (this.pending.length > 0 && !this.unsynced) this.scheduleSave()
  }

  // ───────────────────────── 内部 ─────────────────────────

  private adopt(state: SidebarOrderState): void {
    this.keys = [...state.keys]
    this.version = state.version
    this.writeStorage()
    this.emit()
  }

  private setUnsynced(value: boolean): void {
    if (this.unsynced === value) return
    this.unsynced = value
    this.emit()
  }

  /** 同一轮失败只提示一次（重试期间不再重复弹）；下一次移动或成功后重新计。 */
  private fail(message: string): void {
    if (this.errorShown) return
    this.errorShown = true
    this.deps.onError?.(message)
  }

  private scheduleRetry(run: () => void): void {
    const delays = this.deps.retryDelaysMs ?? [2000, 5000, 15000]
    if (this.retryCount >= delays.length) return
    const delay = delays[this.retryCount++]
    this.clear(this.retryTimer)
    this.retryTimer = this.timer(() => {
      this.retryTimer = null
      run()
    }, delay)
  }

  private emit(): void {
    this.deps.onState?.()
  }

  private timer(fn: () => void, ms: number): unknown {
    return (this.deps.setTimer ?? ((f, m) => setTimeout(f, m)))(fn, ms)
  }

  private clear(handle: unknown): void {
    if (handle === null || handle === undefined) return
    ;(this.deps.clearTimer ?? ((h) => clearTimeout(h as ReturnType<typeof setTimeout>)))(handle)
  }

  private readStorage(): string | null {
    try {
      return this.deps.storage?.getItem(SIDEBAR_ORDER_CACHE_KEY) ?? null
    } catch {
      return null
    }
  }

  private writeStorage(): void {
    if (!this.deps.storage || this.version < 1) return
    try {
      this.deps.storage.setItem(SIDEBAR_ORDER_CACHE_KEY, JSON.stringify({ version: this.version, keys: this.keys }))
    } catch {
      // 配额满 / 隐私模式：缓存只是优化，写不进去就算了
    }
  }
}
