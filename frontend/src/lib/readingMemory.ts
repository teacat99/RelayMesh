// 阅读位置记忆（#402）：切走一个会话时记下「读到哪了」，切回来时还原，而不是一律贴底、也不是飞到待答复卡的开头。
// 纯逻辑（挑锚点、到达策略、记忆表）都在这里；DOM 的读写与还原动作在 components/feedback/preview-view/PreviewMessageList.vue
// （captureReading / restoreReading / arrive）。
//
// 为什么记「锚点」而不是 scrollTop：切回来时窗口从头来（最新 4 轮 + 末尾最新 12 块，更早的按需补齐），页面高度与离开时完全不同，
// 一个裸的 scrollTop 没有意义。记的是「视口顶边所在的条目 + 条目顶边离视口顶边多远」，还原时先让这个条目渲染出来
// （沿用搜索命中 / 右侧轨 / 点名确认卡的「摆出来」：撑开窗口、补取正文、展开所在的摞），再把它放回原来的位置。
//
// 记忆只放在这个页面的内存里（刷新就没了）：它回答的是「我刚才在这个会话里读到哪」，不是书签；刷新后打开会话仍然是原来的规则。

/** 视口距底部多少 px 以内算「停在底部」（与预览视图 handleScroll 的「向上翻了」同一个阈值）。 */
export const READING_BOTTOM_PX = 80

/** 最多记住多少个会话的位置；超过时丢掉最久没被碰过的。 */
export const MAX_REMEMBERED_READINGS = 120

/** 锚点的种类：round = 一轮（元素 id 是 session-<session_id>）；block = 间隙里的一块（data-timeline-key）。 */
export type AnchorKind = 'round' | 'block'

export interface ReadingAnchor {
  kind: AnchorKind
  /** round：轮次的 session_id；block：块的键（单条是条目键，一摞是 stack-<第一张卡的键>）。 */
  key: string
  /** 条目的时间（毫秒，没有就是 NaN）：键找不到时（摞重新分过、条目没了）按时间落到「不晚于它的最近一轮」。 */
  ms: number
}

export interface ReadingSnap {
  /** 工作流键（与预览视图的 currentWorkflowId 同一个口径）。 */
  wf: string
  /** 离开时停在底部（贴底跟随）：回来仍贴底，不做锚点还原。 */
  atBottom: boolean
  /** 离开时视口顶边所在的条目；停在底部或量不到时为 null。 */
  anchor: ReadingAnchor | null
  /** 锚点条目的顶边相对滚动容器顶边的距离（px；条目顶边在视口上方时为负，条目很高时可以是几万）。 */
  offset: number
  /** 离开时最新的待答复轮次（没有为 null）：回来时出现了另一个待答复轮次，说明有没读过的新提问，要照老规则去那张卡的开头。 */
  pendingId: string | null
  /** 离开底部那一刻已看到的最新 Agent 消息毫秒（预览视图的 awayCursor）；还原后继续用它数「离开底部之后的新动态」。 */
  awayMs: number | null
  savedAt: number
}

/** 一个可作锚点的条目的量到的几何：top / bottom 是相对视口的坐标（getBoundingClientRect），按文档顺序给出。 */
export interface AnchorCandidate {
  kind: AnchorKind
  key: string
  ms: number
  top: number
  bottom: number
}

export interface PickedAnchor {
  anchor: ReadingAnchor
  offset: number
}

/**
 * 在按文档顺序排好的条目里挑「视口顶边所在的条目」，edge 是滚动容器的顶边（同一个坐标系）。
 *  - 盖着顶边的条目可能是嵌套的（一轮里夹着间隙里的块）：取文档顺序里最后一个盖着顶边的，也就是最里层、最小的那个，偏移最稳；
 *  - 顶边落在条目之间的空隙里：取顶边下面的第一个条目（偏移为正，几十 px 的量级）；
 *  - 顶边在所有条目之下（内容比视口短、或已经滚过了最后一个条目）：取最后一个；
 *  - 没有高度的条目（display:none、折叠）坐标没有意义，不参与。
 * 量不到任何条目返回 null。
 */
export function pickAnchor(items: ReadonlyArray<AnchorCandidate>, edge: number): PickedAnchor | null {
  let containing: AnchorCandidate | null = null
  let firstBelow: AnchorCandidate | null = null
  let last: AnchorCandidate | null = null
  for (const it of items) {
    if (!(it.bottom > it.top)) continue
    last = it
    if (it.top <= edge + 1 && it.bottom > edge) containing = it
    else if (it.top > edge + 1 && !firstBelow) firstBelow = it
  }
  const pick = containing ?? firstBelow ?? last
  if (!pick) return null
  return { anchor: { kind: pick.kind, key: pick.key, ms: pick.ms }, offset: pick.top - edge }
}

/** 一批轮次里最新的待答复轮次的 session_id；没有返回 null。 */
export function latestPendingId(rounds: ReadonlyArray<{ session_id: string; status?: string }>): string | null {
  for (let i = rounds.length - 1; i >= 0; i--) {
    if (rounds[i].status === 'pending') return rounds[i].session_id
  }
  return null
}

/** 滚动容器是否停在底部（读数是 scrollHeight / scrollTop / clientHeight）。 */
export function isAtBottom(m: { scrollHeight: number; scrollTop: number; clientHeight: number }): boolean {
  return m.scrollHeight - (m.scrollTop + m.clientHeight) <= READING_BOTTOM_PX
}

/** 切回一个会话时怎么定位。 */
export type ArrivalPlan = 'restore' | 'bottom' | 'default'

/**
 * 切回会话时的定位策略：
 *  - default：没有记忆、记忆里没有可用的锚点，或者现在有离开时没有的待答复轮次（没读过的新提问）——走原来的规则（待答复的去卡的开头，其余贴底）；
 *  - bottom：离开时停在底部：回来仍然贴底，也不去待答复卡的开头（那一张已经在眼前读过了）；
 *  - restore：离开时停在中间：按锚点还原。
 */
export function planArrival(snap: ReadingSnap | undefined, nowPendingId: string | null): ArrivalPlan {
  if (!snap) return 'default'
  if (nowPendingId && nowPendingId !== snap.pendingId) return 'default'
  if (snap.atBottom) return 'bottom'
  return snap.anchor ? 'restore' : 'default'
}

export interface ReadingMemory {
  remember(snap: ReadingSnap): void
  recall(wf: string): ReadingSnap | undefined
  forget(wf: string): void
  size(): number
  clear(): void
}

/** 记忆表：按「最近一次被记 / 被取」排序，超过上限丢最久没碰的。 */
export function createReadingMemory(max: number = MAX_REMEMBERED_READINGS): ReadingMemory {
  const map = new Map<string, ReadingSnap>()
  return {
    remember(snap) {
      map.delete(snap.wf)
      map.set(snap.wf, snap)
      while (map.size > max) {
        const oldest = map.keys().next().value
        if (oldest === undefined) break
        map.delete(oldest)
      }
    },
    recall(wf) {
      const snap = map.get(wf)
      if (snap) {
        map.delete(wf)
        map.set(wf, snap)
      }
      return snap
    },
    forget(wf) {
      map.delete(wf)
    },
    size: () => map.size,
    clear: () => map.clear(),
  }
}

/** 整个页面共用的一份。 */
export const readingMemory: ReadingMemory = createReadingMemory()
