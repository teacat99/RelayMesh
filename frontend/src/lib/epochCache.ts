import { recordCacheEvict, recordCacheHit, recordCacheInvalidate, recordCacheMiss, recordCacheRemember } from './cacheStats'

/**
 * 「世代 + 有效期」缓存（#353 B）：切换工作流时反复要取的那几份数据（任务清单、分支动态、检查点……）绝大多数时候没有变，
 * 切回来就该直接用上一份，而不是再发一遍请求、再解析一遍几百 KB 的 JSON。
 *
 * 命中条件有两个，缺一不可：
 *   - 没过期：距离那一份数据「发起请求的时刻」不超过 ttlMs（用发起时刻而不是到达时刻：数据是请求发出那一刻的快照，比到达时刻更保守）；
 *   - 世代没变：服务端推送了与它相关的事件、实时流重连、本页自己写了数据，都会让世代加一（invalidate），旧世代的缓存全部作废。
 *     默认的失效是全局的、不按键区分：缓存的键与数据的归属不一定一一对应（一个工作流的事件可能改变另一个工作流的清单），宁可多取一次也不显示过期内容。
 *     键与数据归属一一对应、而且事件自己说明了影响哪个键时（#365 S2：任务清单按任务板缓存，事件带 board_key），可以只作废那一个键——
 *     invalidate(reason, key)；不带键的 invalidate 仍然冲掉全部，调用方拿不准时就不带键。
 *
 * 请求在途期间又有变化（世代变了）时，回来的那一份不能当作最新的，remember 会拒绝记下它（返回 false），调用方照常用它渲染即可。
 * 带键的失效同样如此：只要发起请求之后发生过「全局的、或针对这个键的」失效，这一份就不记；别的键的失效不影响它。
 * 发起时不必知道键：epoch() 取的是全局计数，remember 时才把键带进来比较（任务清单在请求回来之前还不知道自己落在哪张板上）。
 *
 * 容量有限（max）：只留最近用到的几份，免得几个大工作流的整表一起占着内存。纯函数 + 可注入时钟，便于单测。
 */
export interface EpochCache<V> {
  /** 取一份仍然有效的缓存；没有、过期或世代已变都返回 undefined。命中会把它标成最近用到的。 */
  get(key: string): V | undefined
  /** 发请求之前取当前世代，回来时原样交给 remember。 */
  epoch(): number
  /** 发请求的时刻（毫秒），回来时原样交给 remember。 */
  now(): number
  /** 记下一份：startedEpoch 与现在的世代不一致（请求在途期间有过变化）时不记，返回 false。 */
  remember(key: string, value: V, startedEpoch: number, startedAt: number): boolean
  /**
   * 让现有缓存作废（服务端事件 / 实时流重连 / 本页写入）。不带 key = 全部作废；带 key = 只作废这一个键
   * （只在事件自己说明了影响哪个键时才带，见文件头）。reason 只用于计数（lib/cacheStats.ts，#365）：
   * 用固定的几个词（server-event / reconnect / local-write ……），不要带工作流名或任务内容。
   */
  invalidate(reason?: string, key?: string): void
  /** 清空并作废（换了账号 / 退出登录）；计数里记作 clear。 */
  clear(): void
  /** 当前留着的份数（含已作废但还没被挤掉的）。 */
  size(): number
}

export interface EpochCacheOptions {
  ttlMs: number
  max: number
  /** 注入时钟（单测用），默认每次现取 Date.now()（不提前捕获函数引用，e2e 里改页面的 Date.now 来快进时间时才能生效）。 */
  clock?: () => number
  /** 计数器的名字（lib/cacheStats.ts，#365 零期）：给了就把命中 / 未命中原因 / 记下 / 挤掉 / 作废原因记下来，不给就不计数。 */
  name?: string
}

export function createEpochCache<V>(opts: EpochCacheOptions): EpochCache<V> {
  const clock = opts.clock ?? (() => Date.now())
  // epoch：每次失效（不论全局还是带键）加一；条目记的是「发起请求时」的 epoch。
  // globalFloor：最近一次全局失效之后的 epoch；keyFloors：各键最近一次带键失效之后的 epoch。
  // 条目有效 ⇔ 它发起时的 epoch 不低于这两条线——失效发生在发起之后，线就比条目高，条目作废；失效发生在发起之前，线不高于条目，不受影响。
  const entries = new Map<string, { value: V; at: number; epoch: number }>()
  let epoch = 0
  let globalFloor = 0
  const keyFloors = new Map<string, number>()
  const name = opts.name

  const floorOf = (key: string) => Math.max(globalFloor, keyFloors.get(key) ?? 0)

  return {
    get(key) {
      const hit = entries.get(key)
      if (!hit) {
        if (name) recordCacheMiss(name, 'empty')
        return undefined
      }
      const stale = hit.epoch < floorOf(key)
      if (stale || clock() - hit.at > opts.ttlMs) {
        // 作废的与过期的没有用，顺手清掉，免得占着容量
        entries.delete(key)
        // 世代变了优先于过期：两者同时成立时，真正的原因是「被事件冲掉」，而不是「放得太久」
        if (name) recordCacheMiss(name, stale ? 'epoch' : 'expired')
        return undefined
      }
      // 最近用到的排到最后（Map 按插入顺序，挤掉时从最前面开始）
      entries.delete(key)
      entries.set(key, hit)
      if (name) recordCacheHit(name)
      return hit.value
    },
    epoch: () => epoch,
    now: () => clock(),
    remember(key, value, startedEpoch, startedAt) {
      if (startedEpoch < floorOf(key)) {
        if (name) recordCacheRemember(name, false)
        return false
      }
      entries.delete(key)
      entries.set(key, { value, at: startedAt, epoch: startedEpoch })
      let evicted = 0
      while (entries.size > Math.max(1, opts.max)) {
        const oldest = entries.keys().next()
        if (oldest.done) break
        entries.delete(oldest.value)
        evicted++
      }
      if (name) {
        recordCacheRemember(name, true)
        recordCacheEvict(name, evicted)
      }
      return true
    },
    invalidate(reason, key) {
      epoch++
      if (key === undefined || key === '') {
        // 全局失效：这条线之下的一切都作废，各键各自的线不再有意义
        globalFloor = epoch
        keyFloors.clear()
      } else {
        keyFloors.set(key, epoch)
      }
      if (name) recordCacheInvalidate(name, reason)
    },
    clear() {
      epoch++
      globalFloor = epoch
      keyFloors.clear()
      entries.clear()
      if (name) recordCacheInvalidate(name, 'clear')
    },
    size: () => entries.size,
  }
}
