/**
 * 页面缓存的命中 / 未命中 / 作废原因计数（#365 零期）。
 *
 * 会话切换的剩余成本要不要靠「按任务板而不是按工作流记缓存」「按事件精确作废」这类改动再往下压（#365 二、三期），
 * 取决于一个只有真实使用里才看得见的数字：60 秒内切回同一个工作流时，缓存到底有多少次命中、没命中的是因为过期、世代变了
 * （被哪一类事件冲掉的）还是压根没有。所以先把这几个数记下来，再用数字决定下一步，而不是凭感觉。
 *
 * 只记次数与类别，不记工作流名、任务内容或任何请求参数：计数器的键是缓存自己的名字（如 workItemsFeed），作废原因是固定的几个词。
 * 计数留在内存里，刷新页面就清零；浏览器控制台里 window.__rmCacheStats.snapshot() 取一份（深拷贝，随便改），reset() 清零，
 * 只读验收脚本也是这样取（scripts/e2e-terminal/ro）。
 *
 * 纯函数 + 模块级登记表：缓存每次记数都按名字现查现记，所以 reset() 就地清空之后，已经建好的缓存继续往同一张表里记，不会写到「旧表」里。
 */

/** 没命中的三种原因：从没记过 / 过了有效期 / 世代变了（服务端事件、实时流重连、本页写入）。 */
export type CacheMissReason = 'empty' | 'expired' | 'epoch'

export interface CacheCounters {
  /** 命中（直接用上一份，没发请求）。 */
  hit: number
  /** 没命中，按原因分。 */
  miss: Record<CacheMissReason, number>
  /** 请求回来之后记下了一份。 */
  remembered: number
  /** 请求回来时世代已经变了，这一份被拒绝记下（它不是最新的）。 */
  rejected: number
  /** 因为超过容量被挤掉的份数。 */
  evicted: number
  /** 世代作废的次数，按原因分（原因是调用方给的固定词，如 server-event / local-write / reconnect）。 */
  invalidated: Record<string, number>
}

export interface CacheStatsHandle {
  /** 当前所有缓存计数的一份深拷贝。 */
  snapshot(): Record<string, CacheCounters>
  /** 全部清零。 */
  reset(): void
}

const registry = new Map<string, CacheCounters>()

/** 作废原因没给时记在这个词下，方便在计数里一眼看出还有调用方没标原因。 */
export const UNSPECIFIED_REASON = 'unspecified'

function counters(name: string): CacheCounters {
  let c = registry.get(name)
  if (!c) {
    c = { hit: 0, miss: { empty: 0, expired: 0, epoch: 0 }, remembered: 0, rejected: 0, evicted: 0, invalidated: {} }
    registry.set(name, c)
  }
  return c
}

export function recordCacheHit(name: string): void {
  counters(name).hit++
}

export function recordCacheMiss(name: string, reason: CacheMissReason): void {
  counters(name).miss[reason]++
}

/** 请求回来之后：accepted=true 记下了一份，false 表示因为世代变了被拒绝。 */
export function recordCacheRemember(name: string, accepted: boolean): void {
  const c = counters(name)
  if (accepted) c.remembered++
  else c.rejected++
}

export function recordCacheEvict(name: string, count = 1): void {
  if (count > 0) counters(name).evicted += count
}

export function recordCacheInvalidate(name: string, reason?: string): void {
  const key = reason && reason.trim() ? reason.trim() : UNSPECIFIED_REASON
  const inv = counters(name).invalidated
  inv[key] = (inv[key] ?? 0) + 1
}

export function cacheStatsSnapshot(): Record<string, CacheCounters> {
  const out: Record<string, CacheCounters> = {}
  for (const [name, c] of registry) {
    out[name] = { ...c, miss: { ...c.miss }, invalidated: { ...c.invalidated } }
  }
  return out
}

export function resetCacheStats(): void {
  registry.clear()
}

/** 把一份计数压成一行人读的文字（诊断面板 / 控制台用）：命中率 + 没命中的原因 + 作废原因。 */
export function describeCacheCounters(name: string, c: CacheCounters): string {
  const misses = c.miss.empty + c.miss.expired + c.miss.epoch
  const total = c.hit + misses
  const rate = total > 0 ? `${Math.round((c.hit / total) * 100)}%` : '—'
  const inv = Object.entries(c.invalidated)
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .map(([k, v]) => `${k}×${v}`)
    .join(' ')
  return (
    `${name}：取 ${total} 次，命中 ${c.hit}（${rate}）；未命中 ${misses}（无 ${c.miss.empty} / 过期 ${c.miss.expired} / 世代变了 ${c.miss.epoch}）；` +
    `记下 ${c.remembered}、拒绝 ${c.rejected}、挤掉 ${c.evicted}；作废 ${inv || '0'}`
  )
}

/** 把 snapshot / reset 挂到 target.__rmCacheStats 上（生产构建也挂：只有两个函数、不含任何内容）。 */
export function installCacheStats(target: { __rmCacheStats?: CacheStatsHandle }): CacheStatsHandle {
  const handle: CacheStatsHandle = { snapshot: cacheStatsSnapshot, reset: resetCacheStats }
  target.__rmCacheStats = handle
  return handle
}
