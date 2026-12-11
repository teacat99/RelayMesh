import { createBoardFeed } from './boardFeed'
import type { WorkItem, WorkSessionLink } from './workItems'

/**
 * 会话页任务清单的「按任务板」缓存（#365 二期 S2，逻辑与说明见 lib/boardFeed.ts）。
 *
 * 做成模块级的单例，是因为有两处要往里写：任务仓库（stores/workItems.ts）取到清单时登记，
 * 工作流 → 项目的查询（lib/docNavClient.ts，会话页头部每次切换都发）带回 board_key 时登记——
 * 后者让页面在发清单请求之前就知道这个工作流落在哪张板上，同板切换才能一个请求都不发。
 *
 * 有效期与容量沿用 #353 B 的会话页任务数据缓存（60 秒、最近 3 张板）；「工作流 → 板」的记录最多留 64 条。
 * 条件请求的锚留得比缓存多（最近 6 张板，#365 三期 S10）：缓存命中是不发请求、所以要短而准；锚只在没命中时让请求变成「没变回 304」，
 * 不会让页面显示过期内容，多留几张板的代价只是内存里多几份已有对象的引用，换来的是在多张板之间来回切时不再每次整份重取。
 * name 是命中 / 未命中原因 / 作废原因计数的登记名（lib/cacheStats.ts，window.__rmCacheStats），别的缓存另起名字。
 */
export const WORK_BOARD_FEED_TTL_MS = 60_000
export const WORK_BOARD_FEED_MAX = 3
export const WORK_BOARD_FEED_ANCHORS = 6

export const workBoardFeed = createBoardFeed<WorkItem, WorkSessionLink>({
  ttlMs: WORK_BOARD_FEED_TTL_MS,
  maxBoards: WORK_BOARD_FEED_MAX,
  maxAnchors: WORK_BOARD_FEED_ANCHORS,
  maxWorkflows: 64,
  name: 'workItemsBoard',
})
