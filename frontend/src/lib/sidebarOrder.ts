// 侧栏会话的「手动顺序」（#318，D-470；用户 #5342：能拖动改顺序、不再自动改序、分支也能拖、新会话默认在最上面）。
//
// 以前的顺序是一条规则（D-141）：置顶 → 最新一轮所在的自然日（新的一天整体排上面）→ 同日按工作流初次创建时间 → 最新一轮时间。
// 同一天内不跳，但跨天会跳：昨天的会话今天来了新一轮，就越过今天之前的所有会话。现在把「规则」换成「数据」：
// 顺序由一张有序的键表决定（存在服务器上，多设备一致），只有两件事能改它——你拖，或者出现新会话（默认插在最上面）。
// 日期、活跃度、待确认、状态都不再影响排位。
//
// 这里全是纯函数（怎么排、怎么移动、怎么写回、怎么重放、哪些提醒落在可视区外），仓库 stores/sidebarOrder.ts 与界面只负责接线。
//
// 键：`feedback:<workflow_id 或 session_id>` / `task:<task_id>`，两类条目共用一张表。
//
// 几个关键约定：
//   · 「完整顺序」= 新条目（不在键表里）按创建时间倒序排在最前面 ＋ 键表原样；键表里当前看不见的键（已归档、已进回收站、
//     被别的过滤隐藏）原地保留，它们回来时（取消归档、从回收站恢复）回到原来的位置；
//   · 置顶是展示时的分组（本机偏好，不进键表）：置顶组在前，两组各自保持完整顺序里的相对次序；
//   · 移动只改「完整顺序」里被移动那一个键的位置（放到某个邻居之前 / 之后），别的键的相对次序不变——
//     所以过滤、折叠、置顶分组造成的「看不见」都不会被拖动悄悄打乱。
/** 键表的键数上限（与服务端一致）。超出时先丢当前看不见的键，再从尾部截。 */
export const SIDEBAR_ORDER_MAX_KEYS = 5000

/** 参与排序的条目：侧栏里的 UnifiedItem 的子集，便于测试。 */
export interface OrderItem {
  id: string
  type: 'feedback' | 'task'
  created_at: string
  first_created_at?: string
}

/** 条目在键表里的键。 */
export function orderKey(item: Pick<OrderItem, 'type' | 'id'>): string {
  return `${item.type}:${item.id}`
}

function ts(value: string | undefined): number {
  if (!value) return 0
  const t = Date.parse(value)
  return Number.isNaN(t) ? 0 : t
}

/** 本地时区当天零点（与旧比较器里 dayjs(...).startOf('day') 一致）。 */
function startOfDay(value: string | undefined): number {
  const t = ts(value)
  if (!t) return 0
  const d = new Date(t)
  d.setHours(0, 0, 0, 0)
  return d.getTime()
}

/** 去重并保持首次出现的顺序。 */
function dedupe(keys: readonly string[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const k of keys) {
    if (seen.has(k)) continue
    seen.add(k)
    out.push(k)
  }
  return out
}

/**
 * 旧规则（D-141）的比较器，**只用于升级当天的一次性快照**：最新一轮所在的自然日（新的一天整体排上面）→ 同日按
 * first_created_at 倒序 → 最新一轮时间倒序。不含置顶（置顶是展示时的分组）。最后按键升序兜底，保证相同时间也有确定的结果。
 */
export function legacyCompare(a: OrderItem, b: OrderItem): number {
  const aDay = startOfDay(a.created_at)
  const bDay = startOfDay(b.created_at)
  if (aDay !== bDay) return bDay - aDay
  const aFirst = ts(a.first_created_at || a.created_at)
  const bFirst = ts(b.first_created_at || b.created_at)
  if (aFirst !== bFirst) return bFirst - aFirst
  const aLatest = ts(a.created_at)
  const bLatest = ts(b.created_at)
  if (aLatest !== bLatest) return bLatest - aLatest
  const ka = orderKey(a)
  const kb = orderKey(b)
  return ka < kb ? -1 : ka > kb ? 1 : 0
}

/** 升级当天的初始键表：把当前所有条目（含已归档的，它们也要有位置）按旧规则排一次。之后旧规则不再参与排序。 */
export function legacySnapshotKeys(items: readonly OrderItem[]): string[] {
  return dedupe([...items].sort(legacyCompare).map(orderKey))
}

/** 新条目的先后：创建得越晚越靠前；同时刻按最新一轮时间，再按键兜底。 */
function newerFirst(a: OrderItem, b: OrderItem): number {
  const aFirst = ts(a.first_created_at || a.created_at)
  const bFirst = ts(b.first_created_at || b.created_at)
  if (aFirst !== bFirst) return bFirst - aFirst
  const aLatest = ts(a.created_at)
  const bLatest = ts(b.created_at)
  if (aLatest !== bLatest) return bLatest - aLatest
  const ka = orderKey(a)
  const kb = orderKey(b)
  return ka < kb ? -1 : ka > kb ? 1 : 0
}

/**
 * 完整顺序：新条目（不在键表里）按创建时间倒序排在最前面，后面接键表（去重、原样，含当前看不见的键）。
 * 新会话一出现就在最上面，且顺序稳定（不会因为活跃度变化再动）；写回时它们被固定下来。
 */
export function composeFullOrder(items: readonly OrderItem[], keys: readonly string[]): string[] {
  const known = new Set(keys)
  const fresh: OrderItem[] = []
  const seen = new Set<string>()
  for (const item of items) {
    const k = orderKey(item)
    if (known.has(k) || seen.has(k)) continue
    seen.add(k)
    fresh.push(item)
  }
  fresh.sort(newerFirst)
  return [...fresh.map(orderKey), ...dedupe(keys)]
}

/**
 * 展示顺序：先按完整顺序排，再按置顶稳定分组（置顶在前，组内相对次序不变）。
 * 不修改入参；分支缩进由调用方再交给 arrangeBranchTree（分支之间保持这里算出的相对次序）。
 */
export function sortByManualOrder<T extends OrderItem>(items: readonly T[], keys: readonly string[], isPinned: (id: string) => boolean): T[] {
  const rank = new Map<string, number>()
  composeFullOrder(items, keys).forEach((k, i) => rank.set(k, i))
  const sorted = [...items].sort((a, b) => (rank.get(orderKey(a)) ?? 0) - (rank.get(orderKey(b)) ?? 0))
  const pinned: T[] = []
  const rest: T[] = []
  for (const it of sorted) (isPinned(it.id) ? pinned : rest).push(it)
  return [...pinned, ...rest]
}

/** 一次移动：把 key 放到 anchor 之前 / 之后；anchor 为 null 时 before = 最前、after = 最后。 */
export interface MoveOp {
  key: string
  anchor: string | null
  where: 'before' | 'after'
}

/** 在完整顺序里执行一次移动，返回新数组（入参不改）。key 不在表里或 anchor 找不到时原样返回副本（不猜位置）。 */
export function applyMove(full: readonly string[], op: MoveOp): string[] {
  if (!full.includes(op.key)) return [...full]
  const without = full.filter(k => k !== op.key)
  if (op.anchor === null) return op.where === 'before' ? [op.key, ...without] : [...without, op.key]
  if (op.anchor === op.key) return [...full]
  const at = without.indexOf(op.anchor)
  if (at < 0) return [...full]
  const insertAt = op.where === 'before' ? at : at + 1
  return [...without.slice(0, insertAt), op.key, ...without.slice(insertAt)]
}

/** 菜单里的四个动作。 */
export type MoveTo = 'up' | 'down' | 'top' | 'bottom'

/**
 * 在「同级兄弟」里（按展示顺序排好的键，含 key 自己）把 key 上移 / 下移 / 移到最上 / 移到最下，返回要执行的移动；
 * 本来就在边界、或兄弟不足两个，返回 null。
 */
export function planMove(siblings: readonly string[], key: string, to: MoveTo): MoveOp | null {
  const at = siblings.indexOf(key)
  if (at < 0 || siblings.length < 2) return null
  if (to === 'up') return at === 0 ? null : { key, anchor: siblings[at - 1], where: 'before' }
  if (to === 'down') return at === siblings.length - 1 ? null : { key, anchor: siblings[at + 1], where: 'after' }
  if (to === 'top') return at === 0 ? null : { key, anchor: siblings[0], where: 'before' }
  return at === siblings.length - 1 ? null : { key, anchor: siblings[siblings.length - 1], where: 'after' }
}

/**
 * 拖动落点换算：key 被放进「去掉它自己之后」的兄弟列表的第 slot 个缝（0 = 最前，rest.length = 最后）。
 * 放回原位（顺序没有变化）返回 null。
 */
export function planDrop(siblings: readonly string[], key: string, slot: number): MoveOp | null {
  const from = siblings.indexOf(key)
  if (from < 0) return null
  const rest = siblings.filter(k => k !== key)
  if (rest.length === 0) return null
  const s = Math.max(0, Math.min(rest.length, Math.floor(slot)))
  if (s === from) return null
  if (s >= rest.length) return { key, anchor: rest[rest.length - 1], where: 'after' }
  return { key, anchor: rest[s], where: 'before' }
}

/**
 * 同级兄弟：顶层条目的兄弟是同一置顶组里的顶层行；嵌套在主会话下面的分支，兄弟是同一个主会话下、同一置顶组里的分支行。
 * 置顶是展示时的分组（置顶的永远排在前面），所以跨组的「移动」在界面上看不出变化——兄弟只取同组，拖动与菜单都不会产生看不见的移动。
 * rows 是侧栏当前展示的行（顺序即展示顺序，已折叠隐藏的分支不在里面）。key 不在行里返回空数组。
 */
export interface DisplayRow {
  key: string
  pinned: boolean
  /** 嵌套在哪个主会话（它的键）下面；顶层行为 null。 */
  parentKey: string | null
}

export function siblingsOf(rows: readonly DisplayRow[], key: string): string[] {
  const self = rows.find(r => r.key === key)
  if (!self) return []
  return rows.filter(r => r.parentKey === self.parentKey && r.pinned === self.pinned).map(r => r.key)
}

/** 一行（或一个主会话连同它下面的分支）在滚动区里占的纵向范围，与指针 y 同一坐标系。 */
export interface RowBox {
  top: number
  bottom: number
}

/**
 * 拖动时指针所在的「缝」：boxes 是去掉被拖行之后的同级兄弟（展示顺序），返回有几个兄弟的中线在指针之上——
 * 正好是 planDrop 要的 slot（0 = 最前，boxes.length = 最后）。
 */
export function slotFromPointer(boxes: readonly RowBox[], y: number): number {
  let slot = 0
  for (const b of boxes) {
    if ((b.top + b.bottom) / 2 < y) slot++
    else break
  }
  return slot
}

/** 落点指示线的纵向位置：缝之前那一行的上沿（最后一个缝取最后一行的下沿）；没有兄弟时为 null。 */
export function indicatorY(boxes: readonly RowBox[], slot: number): number | null {
  if (boxes.length === 0) return null
  if (slot < boxes.length) return boxes[Math.max(0, slot)].top
  return boxes[boxes.length - 1].bottom
}

/**
 * 写回前整理：去重、截到上限。超限时先丢当前看不见的键（presentKeys 之外的），仍超再从尾部截。
 * 绝不「顺手」清理看不见的键——它们是取消归档 / 从回收站恢复时回到原位的依据。
 */
export function normalizeForSave(full: readonly string[], presentKeys: ReadonlySet<string>, max = SIDEBAR_ORDER_MAX_KEYS): string[] {
  const keys = dedupe(full)
  if (keys.length <= max) return keys
  let extra = keys.length - max
  const kept: string[] = []
  for (let i = keys.length - 1; i >= 0; i--) {
    if (extra > 0 && !presentKeys.has(keys[i])) {
      extra--
      continue
    }
    kept.push(keys[i])
  }
  kept.reverse()
  return kept.length > max ? kept.slice(0, max) : kept
}

/**
 * 重放：服务器上的键表比本地依据的更新（409）时，在服务器最新的键表上依次重做本地还没保存成功的移动，
 * 得到要再次提交的完整顺序（你最后一次移动不丢；别的设备做的移动也不丢）。
 */
export function replayMoves(items: readonly OrderItem[], serverKeys: readonly string[], ops: readonly MoveOp[]): string[] {
  let full = composeFullOrder(items, serverKeys)
  for (const op of ops) full = applyMove(full, op)
  return full
}

/** 把一份键表复制成独立数组（避免把响应式代理或共享引用写进别处）。 */
export function cloneKeys(keys: readonly string[]): string[] {
  return Array.from(keys)
}

// ───────────────────────── 看不见的「在等你」提醒（用户 #5364 备注：不自动改序，但要有提醒避免信息被掩盖）─────────────────────────
//
// 手动顺序不再把「在等你」的会话顶到前面，它们可能沉在列表下面、滚出可视区，甚至还没渲染进 25 条的窗口。
// 列表的上 / 下边缘各有一个提示：「↑ / ↓ 还有 N 个在等你」（没有等你的才退一步说「有新消息」）；点一下滚到最近的那个并闪一下。
// 只统计**当前看不见**的行——看得见的不用提醒，也就没有常驻的噪音。

/** 需要你注意的两档：waiting = 在等你（等待您 / 待确认 / 重点通知未确认），unread = 有未读消息。 */
export type AttentionLevel = 'waiting' | 'unread'

/** 一行的提醒状态与它在滚动区里的位置；top / bottom 为 null 表示这一行还没渲染（在加载窗口之外，一律算在下面）。 */
export interface AttentionRow {
  key: string
  level: AttentionLevel | null
  top: number | null
  bottom: number | null
}

export interface EdgeSummary {
  /** 这个方向上看不见的提醒行总数。 */
  count: number
  waiting: number
  unread: number
  /** 点一下要去的那一行：有「在等你」就取最近的在等你，否则取最近的未读；没有提醒时为 null。 */
  nearestKey: string | null
  /** 提示条的主色：有在等你为 waiting，否则 unread；没有提醒时为 null。 */
  tone: AttentionLevel | null
}

export interface AttentionEdges {
  above: EdgeSummary
  below: EdgeSummary
}

function emptyEdge(): EdgeSummary {
  return { count: 0, waiting: 0, unread: 0, nearestKey: null, tone: null }
}

/**
 * 统计可视区之外的提醒行。viewTop / viewBottom 是滚动区可视范围（与行的 top / bottom 同一坐标系）。
 * 一行的可见部分不足一半（minVisibleRatio）就算看不见；rows 的顺序必须是展示顺序（决定「最近的」是哪一行）。
 */
export function summarizeAttentionEdges(rows: readonly AttentionRow[], viewTop: number, viewBottom: number, minVisibleRatio = 0.5): AttentionEdges {
  const above = emptyEdge()
  const below = emptyEdge()
  const aboveRows: AttentionRow[] = []
  const belowRows: AttentionRow[] = []
  for (const row of rows) {
    if (!row.level) continue
    if (row.top === null || row.bottom === null) {
      belowRows.push(row)
      continue
    }
    const height = row.bottom - row.top
    if (height > 0) {
      const visible = Math.min(row.bottom, viewBottom) - Math.max(row.top, viewTop)
      if (visible / height >= minVisibleRatio) continue
    } else if (row.top >= viewTop && row.top <= viewBottom) {
      continue
    }
    const center = (row.top + row.bottom) / 2
    if (center < viewTop) aboveRows.push(row)
    else belowRows.push(row)
  }
  fillEdge(above, aboveRows, 'above')
  fillEdge(below, belowRows, 'below')
  return { above, below }
}

function fillEdge(edge: EdgeSummary, rows: readonly AttentionRow[], dir: 'above' | 'below'): void {
  for (const r of rows) {
    edge.count++
    if (r.level === 'waiting') edge.waiting++
    else edge.unread++
  }
  if (edge.count === 0) return
  edge.tone = edge.waiting > 0 ? 'waiting' : 'unread'
  const pool = rows.filter(r => r.level === edge.tone)
  // 上方：展示顺序里最靠后的那一行离可视区最近；下方：最靠前的那一行最近
  edge.nearestKey = (dir === 'above' ? pool[pool.length - 1] : pool[0]).key
}
