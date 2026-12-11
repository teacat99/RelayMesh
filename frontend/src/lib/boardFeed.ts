import { recordCacheMiss } from './cacheStats'
import { createEpochCache } from './epochCache'

/**
 * 会话页任务清单的「按任务板」缓存与条件请求（#365 二期 S2 / S2a）。
 *
 * 背景（#365 评估 §0.3）：同一个项目的工作流共用一张任务板，会话页给它们取到的任务清单是同一份内容——服务端的清单与「会话 ↔ 任务」关联都按
 * 板取（Go 的 TestWorkItemsFeedListSharedByBoard 守着：同板的 ETag 相同）。可是前端缓存与请求原来都以工作流编号为键，
 * 切到同板的另一个会话就当作全新数据再取一遍（一期之后每次仍是约 166 KB、服务端 250～500 ms）。
 *
 * 这里把清单按「板」缓存，分三层：
 *   1. 缓存（S2）：键是板的 board_key，有效期与世代规则同 lib/epochCache.ts，事件只作废自己那张板（事件带 board_key，不带就全部作废）。
 *      「工作流 → 板」的对应关系由清单响应的 board_key、以及 GET /workflows/:id/project 的 board_key 告诉我们，
 *      记录的有效期与缓存一样长（对应关系可能因为目录归属改动而变，宁可多取一次）。命中 = 一个清单请求都不发。
 *   2. 条件请求的锚（S2a）：每张板留着最近一次从服务端拿到的清单和它的 ETag。缓存没命中（过期 / 被事件冲掉 / 还不知道这个工作流在哪张板上）
 *      要去取时，带上锚的 ETag 发条件请求：内容没变回 304、无正文，复用锚里那份，省字节、省 JSON 解析。
 *      选哪张板的锚：已经知道这个工作流在哪张板（哪怕记录已过期）就用那张的；从没见过它才猜「最近用过的那张板」——猜错了服务端回 200，
 *      与不带条件一样。这与浏览器自己对同一个地址做的条件请求不冲突：页面显式带了 If-None-Match 就由我们处理 304。
 *   3. 世代（在途请求的竞态）：发起时取全局世代，回来时才带上键去记——请求回来之前还不知道自己落在哪张板上。
 *
 * 只管 items 与 links：会话页用的就是这两样；board_why、规划树、计数这些「随工作流变」或任务页才用的字段不在这里。
 * 纯逻辑 + 可注入时钟，便于单测；store 只负责发请求与把结果摆进页面状态。
 */
export interface BoardFeedData<I, L> {
  items: I[]
  links: L[]
}

/** 上一次从服务端拿到的一份清单，etag 用来做条件请求。 */
export interface BoardAnchor<I, L> extends BoardFeedData<I, L> {
  boardKey: string
  etag: string
}

export interface BoardFeedOptions {
  /** 缓存与「工作流 → 板」记录的有效期（毫秒）。 */
  ttlMs: number
  /** 最多按几张板缓存（命中就不发请求）。 */
  maxBoards: number
  /**
   * 最多留几个锚（没命中缓存时用它发条件请求，内容没变回 304、省字节与解析）；不给就与 maxBoards 相同。
   * 锚比缓存便宜得多（它不会让页面显示过期内容，只是让「没命中」时少传一份），所以可以比缓存多留几张板——
   * 在多张板之间来回切换时，最久没用的板的锚不至于总被挤掉、每次都整份重取（#365 三期 S10）。
   */
  maxAnchors?: number
  /** 「工作流 → 板」的记录最多留几条（最近用到的）。 */
  maxWorkflows: number
  clock?: () => number
  /** 计数器的名字（lib/cacheStats.ts）；不给就不计数。 */
  name?: string
}

/** 发起请求时的世代与时间，回来时原样交给 settle。 */
export interface FeedToken {
  epoch: number
  at: number
}

export type FeedFetchPlan<I, L> = {
  kind: 'fetch'
  /** 条件请求用的锚；null = 不带 If-None-Match（没有可用的锚）。 */
  anchor: BoardAnchor<I, L> | null
  token: FeedToken
}

export type FeedPlan<I, L> = { kind: 'hit'; boardKey: string; items: I[]; links: L[] } | FeedFetchPlan<I, L>

export type FeedFetched<I, L> =
  | { kind: 'full'; boardKey: string; etag: string; items: I[]; links: L[] }
  | { kind: 'notModified' }

export interface FeedSettled<I, L> {
  boardKey: string
  items: I[]
  links: L[]
  /** 是复用了锚里那份（服务端回了 304）。 */
  fromAnchor: boolean
}

export interface BoardFeed<I, L> {
  /**
   * 切到一个工作流（或事件之后的静默刷新）要取清单之前问一句：命中就直接给数据（拷贝，调用方随便改），否则给出怎么取。
   * silent = true（服务端事件触发的刷新）不读缓存——事件就是在说它变了；但仍给锚，变了回 200、没变回 304。
   */
  plan(workflowId: string, silent: boolean): FeedPlan<I, L>
  /**
   * 请求回来之后登记：记下「工作流 → 板」、更新锚、写缓存（发起之后发生过针对这张板的失效就不写缓存）。
   * 返回的 items / links：完整响应原样返回，304 返回锚里那份的拷贝。
   */
  settle(workflowId: string, plan: FeedFetchPlan<I, L>, fetched: FeedFetched<I, L>): FeedSettled<I, L>
  /** 从别处（GET /workflows/:id/project）得知这个工作流在哪张板上。 */
  noteBoard(workflowId: string, boardKey: string): void
  /** 服务端事件 / 重连 / 本页写入：带 boardKey 只作废那张板；不带就全部作废（对应关系也变成「过期、仅供猜锚」）。 */
  invalidate(reason: string, boardKey?: string): void
  /** 记录里这个工作流在哪张板上（不看有效期；没有 = undefined）；排错与单测用。 */
  boardOf(workflowId: string): string | undefined
}

export function createBoardFeed<I, L>(opts: BoardFeedOptions): BoardFeed<I, L> {
  const cache = createEpochCache<BoardFeedData<I, L>>({ ttlMs: opts.ttlMs, max: opts.maxBoards, clock: opts.clock, name: opts.name })
  const mapping = new Map<string, { boardKey: string; at: number }>()
  const anchors = new Map<string, BoardAnchor<I, L>>()

  const trim = <V>(m: Map<string, V>, max: number) => {
    while (m.size > Math.max(1, max)) {
      const oldest = m.keys().next()
      if (oldest.done) break
      m.delete(oldest.value)
    }
  }
  const touchMapping = (workflowId: string, boardKey: string, at: number) => {
    mapping.delete(workflowId)
    mapping.set(workflowId, { boardKey, at })
    trim(mapping, opts.maxWorkflows)
  }
  const putAnchor = (a: BoardAnchor<I, L>) => {
    anchors.delete(a.boardKey)
    anchors.set(a.boardKey, a)
    trim(anchors, opts.maxAnchors ?? opts.maxBoards)
  }
  /** 取锚并标成最近用到的。 */
  const useAnchor = (boardKey: string): BoardAnchor<I, L> | null => {
    const a = anchors.get(boardKey)
    if (!a) return null
    anchors.delete(boardKey)
    anchors.set(boardKey, a)
    return a
  }
  const lastAnchor = (): BoardAnchor<I, L> | null => {
    let last: BoardAnchor<I, L> | null = null
    for (const a of anchors.values()) last = a
    return last
  }
  const copyOf = (d: BoardFeedData<I, L>): BoardFeedData<I, L> => ({ items: d.items.slice(), links: d.links.slice() })

  return {
    plan(workflowId, silent) {
      const token: FeedToken = { epoch: cache.epoch(), at: cache.now() }
      const known = mapping.get(workflowId)
      if (!silent) {
        if (known && token.at - known.at <= opts.ttlMs) {
          // 命中 / 未命中（无 / 过期 / 世代变了）由缓存自己记数
          const data = cache.get(known.boardKey)
          if (data) {
            const c = copyOf(data)
            return { kind: 'hit', boardKey: known.boardKey, items: c.items, links: c.links }
          }
        } else if (opts.name) {
          // 还不知道这个工作流在哪张板 / 对应关系已过期：缓存根本没问，但这是一次「该命中却没命中」，计数里要有，命中率才不会虚高
          recordCacheMiss(opts.name, !known ? 'empty' : known.at === Number.NEGATIVE_INFINITY ? 'epoch' : 'expired')
        }
      }
      const anchor = known ? useAnchor(known.boardKey) : lastAnchor()
      return { kind: 'fetch', anchor, token }
    },

    settle(workflowId, plan, fetched) {
      if (fetched.kind === 'notModified') {
        const a = plan.anchor
        if (!a) throw new Error('收到 304，但这次请求没有带过 If-None-Match')
        // ETag 相同 = 内容与锚逐字一致，这个工作流就在锚所在的板上
        touchMapping(workflowId, a.boardKey, plan.token.at)
        useAnchor(a.boardKey)
        cache.remember(a.boardKey, copyOf(a), plan.token.epoch, plan.token.at)
        const c = copyOf(a)
        return { boardKey: a.boardKey, items: c.items, links: c.links, fromAnchor: true }
      }
      if (fetched.boardKey) {
        touchMapping(workflowId, fetched.boardKey, plan.token.at)
        // 没有 ETag（旧服务端 / 代理吃掉了）就不留锚：留了也发不出条件请求
        if (fetched.etag) putAnchor({ boardKey: fetched.boardKey, etag: fetched.etag, ...copyOf(fetched) })
        cache.remember(fetched.boardKey, copyOf(fetched), plan.token.epoch, plan.token.at)
      }
      return { boardKey: fetched.boardKey, items: fetched.items, links: fetched.links, fromAnchor: false }
    },

    noteBoard(workflowId, boardKey) {
      if (!workflowId || !boardKey) return
      touchMapping(workflowId, boardKey, cache.now())
    },

    invalidate(reason, boardKey) {
      cache.invalidate(reason, boardKey)
      if (!boardKey) {
        // 全部作废：对应关系也不再可信（目录归属可能在断线期间变了）。记录留着只为猜锚，有效期记成「很久以前」
        for (const [wf, m] of mapping) mapping.set(wf, { boardKey: m.boardKey, at: Number.NEGATIVE_INFINITY })
      }
    },

    boardOf: workflowId => mapping.get(workflowId)?.boardKey,
  }
}
