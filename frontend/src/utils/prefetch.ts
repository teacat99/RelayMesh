/**
 * 「提前发出、稍后再用」的读取（#365 三期 S11）。
 *
 * 场景：一个流程里有两个互不依赖的读取，原本因为代码顺序而串行（先等 A 返回、补完图片，再发 B），B 就总是晚一步，
 * 落不进 A 所在的请求合并窗口（见 api/openBundle.ts），多出一个单独请求，也多等一段往返时间。
 * 把 B 在流程开头就发出去、真正用到它的地方再取结果，两个读取就在同一个窗口里一起走。
 *
 * 只改「什么时候发请求」，不改「读到的内容怎么用」：用到它的那一步仍在原来的位置、按原来的规则决策。
 * 两条保护：
 *   - 失败不会变成未处理的拒绝：流程中途放弃（例如已经切走）时没人再等它，它的失败不该冒成全局异常；真正等它的地方有自己的 try / catch。
 *   - 有「最大年龄」：等的时间太长（例如中间补图片花了好几秒），提前读到的内容已经不够新，takePrefetch 返回 null，调用方照旧重新读一次。
 */

export interface Prefetch<T> {
  readonly promise: Promise<T>
  /** 发出读取的时刻（毫秒时间戳）。 */
  readonly at: number
}

/** 立刻调用 start 发出读取，并记下发出时刻。start 同步抛错会原样抛给调用方（与直接调用它一致）。 */
export function startPrefetch<T>(start: () => Promise<T>, now: () => number = Date.now): Prefetch<T> {
  const at = now()
  const promise = start()
  // 另外挂一个只吞异常的分支；等待者拿到的仍是原 promise，会收到同样的拒绝。
  promise.catch(() => {})
  return { promise, at }
}

/** 提前读取还够新（年龄不超过 maxAgeMs）就返回它的 promise，否则返回 null（调用方应重新读取）。 */
export function takePrefetch<T>(prefetch: Prefetch<T> | null | undefined, maxAgeMs: number, now: () => number = Date.now): Promise<T> | null {
  if (!prefetch) return null
  const age = now() - prefetch.at
  if (age < 0 || age > maxAgeMs) return null
  return prefetch.promise
}
