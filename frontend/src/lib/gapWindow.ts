// 预览视图时间线「每一个间隙」的窗口（#353 A1）：把末尾的渐进渲染（lib/tailWindow.ts）推广到轮次之间与「提问与回复之间」。
//
// 背景：时间线上的条目（您的追加 / 智能体的进度通知 / 任务进展 / 确认与授权 / 恢复胶囊……）按时间落在三种位置——某一轮之前的间隙、
// 某一轮「提问与回复之间」（轮内间隙）、比所有轮次都新的末尾。末尾自 #169 第三期起有界渲染（只先画最新 12 块），而另外两处一直整段挂载：
// 间隙很短的年代没问题，异步模式的智能体连发进度通知之后，生产上最重的一个会话有 1,077 块（884 张通知 + 193 条追加）落在轮次的间隙里，
// 全部挂载、占整页 99% 的元素（72,019 个）。页面窗口（INITIAL_VISIBLE_ROUNDS = 4）、服务端整表切点都以「轮」为单位，管不到它们。
//
// 做法：每个间隙各有一份窗口，规则与末尾完全一致（块数不超过 TAIL_INITIAL_BLOCKS 就一块都不延后；超过就先只画最新的一批，更早的在用户向上
// 够到时补齐 / 被点名要看时露出来），窗口起点按「块的键 → 条目的键 → 钉住时的下标」三级找回、只往前不往后。这里只放纯函数（不碰 DOM 与响应式），
// 补齐的时机与滚动锚定仍在 PreviewMessageList.vue 里，规则沿用 tailWindow.ts（TAIL_* 常量与 tailFillNeed / tailHoldMode 等对所有间隙通用）。
//
// 与末尾的一处不同：末尾的钉子只有一份；这里每个间隙一份，而且间隙会「换名」——新的一轮到来时，原来的末尾变成这一轮之前的间隙；
// 您回复之后，落在提问与回复之间的那一段从末尾 / 轮前间隙变成轮内间隙。换名之后的钉子要继承（inheritPin），否则窗口会缩回「最新 12 块」，
// 用户刚看过的内容一下子被拆掉。
import { TAIL_INITIAL_BLOCKS, blockFirstEntryKey, effectiveTailStart, initialTailStart, resolvePinnedIndex, tailFillNeed, type TailFillNeed } from './tailWindow'
import type { TimelineBlock } from './timeline'

/** 一个间隙窗口的钉子：钉住时起点那一块的键、它的第一条条目的键、当时的块下标；key 为空串 = 整段渲染（不再窗口化）。 */
export interface GapPin {
  key: string
  entryKey: string
  index: number
}

/** 整段渲染的钉子：展开到头的间隙、块数不超过初始窗口的间隙都是它。 */
export const PIN_ALL: GapPin = Object.freeze({ key: '', entryKey: '', index: 0 })

/** 把块下标钉成一份钉子；下标 ≤ 0 或越界就是整段渲染。 */
export function makePin(blocks: ReadonlyArray<TimelineBlock>, index: number): GapPin {
  if (!(index > 0) || index >= blocks.length) return PIN_ALL
  return { key: blocks[index].key, entryKey: blockFirstEntryKey(blocks[index]), index }
}

/** 钉子 + 当前的块 → 起点（起点之前的块暂不渲染）。没有钉子 = 按当前总数取最新 TAIL_INITIAL_BLOCKS 块；bounded=false 是诊断开关关掉后的旧路径（按块的键找，找不到就整段）。 */
export function gapStart(blocks: ReadonlyArray<TimelineBlock>, pin: GapPin | null | undefined, bounded = true): number {
  if (!pin) return effectiveTailStart(null, blocks.length)
  if (pin.key === '') return 0
  const idx = bounded
    ? resolvePinnedIndex(blocks, pin.key, pin.entryKey, pin.index).index
    : Math.max(0, blocks.findIndex(b => b.key === pin.key))
  return effectiveTailStart(idx, blocks.length)
}

/** 某个条目键所在的块的下标；不在任何块里返回 -1。 */
export function blockIndexOfEntry(blocks: ReadonlyArray<TimelineBlock>, entryKey: string): number {
  if (!entryKey) return -1
  return blocks.findIndex(b => (b.type === 'stack' ? b.entries.some(e => e.key === entryKey) : b.entry.key === entryKey))
}

/** 起点之前（还没渲染）的块一共有多少条条目：一摞卡片算多条。窗口顶部「更早还有 N 条未展开」的细条用。 */
export function hiddenEntryCount(blocks: ReadonlyArray<TimelineBlock>, start: number): number {
  const end = Math.min(Math.max(0, start), blocks.length)
  let n = 0
  for (let i = 0; i < end; i++) {
    const b = blocks[i]
    n += b.type === 'stack' ? b.entries.length : 1
  }
  return n
}

/** 换名之前的末尾的样子：窗口钉子，以及它当时第一块的第一条条目的键（用来认出「原来的末尾搬进了哪个间隙」）。 */
export interface TailSnapshot {
  pin: GapPin
  firstEntryKey: string
}

/** 为末尾拍一张快照；没有块或没有钉子时返回 null。 */
export function snapshotTail(blocks: ReadonlyArray<TimelineBlock>, pin: GapPin | null | undefined): TailSnapshot | null {
  if (!pin || blocks.length === 0) return null
  const first = blockFirstEntryKey(blocks[0])
  return first ? { pin, firstEntryKey: first } : null
}

/**
 * 新出现的间隙没有钉子：如果它里面装着换名之前末尾的开头（快照里的第一条条目），说明原来的末尾整个搬进了这个间隙，继承它的窗口——
 * 原来整段展开的仍然整段；原来钉在某一块的，还钉在含那条条目的块（块的键会变，条目的键不变）。认不出来或钉住的条目不在这个间隙里
 * （窗口边界落在别处）就返回 null，调用方按初始窗口钉。
 */
export function inheritPin(blocks: ReadonlyArray<TimelineBlock>, snap: TailSnapshot | null | undefined): GapPin | null {
  if (!snap || blocks.length === 0) return null
  if (blockIndexOfEntry(blocks, snap.firstEntryKey) < 0) return null
  if (snap.pin.key === '') return PIN_ALL
  const at = blockIndexOfEntry(blocks, snap.pin.entryKey)
  return at >= 0 ? makePin(blocks, at) : null
}

/** 第一次看到这个间隙时的钉子：优先继承原来的末尾，否则只先渲染最新 TAIL_INITIAL_BLOCKS 块（块数不超过它时就是整段）。 */
export function initialPin(blocks: ReadonlyArray<TimelineBlock>, snap?: TailSnapshot | null): GapPin {
  return inheritPin(blocks, snap) ?? makePin(blocks, initialTailStart(blocks.length))
}

/**
 * 原来的末尾（快照里的第一条条目）已经不在末尾里、而是搬进了某个间隙：末尾换了名。它的窗口已经交给了那个间隙（inheritPin），
 * 留在末尾上的钉子就过期了——新的末尾（还空着，或只有换名之后才来的通知）要从头钉，不能沿用原来那份窗口：
 * 过期的钉子找不到块，会按「钉住时的下标」兜底，新末尾一长出来就被切成怪位置的窗口。
 * 条目哪里都找不到（被收走了）不算搬走：钉子照旧按下标兜底，不让用户已经看到的内容突然缩回去。
 */
export function tailMovedAway(
  all: Readonly<Record<string, ReadonlyArray<TimelineBlock>>>,
  tailKey: string,
  snap: TailSnapshot | null | undefined,
): boolean {
  if (!snap) return false
  if (blockIndexOfEntry(all[tailKey] ?? [], snap.firstEntryKey) >= 0) return false
  for (const key of Object.keys(all)) {
    if (key !== tailKey && blockIndexOfEntry(all[key], snap.firstEntryKey) >= 0) return true
  }
  return false
}

/** 一个有隐藏块的间隙的补齐探针：firstTop = 它已渲染的第一块的顶边相对视口顶边的位置（向下为正），hidden = 还有多少块没渲染（起点下标）。 */
export interface GapProbe {
  key: string
  firstTop: number
  hidden: number
}

/**
 * 同时有好几个间隙有隐藏块时，这一次该补哪一个：按 tailFillNeed 给每个间隙判一遍，「立刻补」优先于「空闲预取」，
 * 同级里取离视口底边最近的那个（firstTop 最大 = 文档里最靠下的）——用户从底部往上读，先够到的是它的细条。
 * 都不需要补返回 null。
 */
export function pickFillTarget(probes: ReadonlyArray<GapProbe>, clientHeight: number): { key: string; need: Exclude<TailFillNeed, 'none'> } | null {
  let best: { key: string; need: Exclude<TailFillNeed, 'none'>; top: number } | null = null
  for (const p of probes) {
    const need = tailFillNeed(p.firstTop, clientHeight, p.hidden)
    if (need === 'none') continue
    const better =
      best === null ||
      (need === 'now' && best.need === 'idle') ||
      (need === best.need && p.firstTop > best.top)
    if (better) best = { key: p.key, need, top: p.firstTop }
  }
  return best ? { key: best.key, need: best.need } : null
}

/** 这些块里（[from, to) 下标）还只有首行预览的通知的会话号：补齐 / 露出这一段之前先把它们的正文取回来。isLight 判断一行是不是轻量行。 */
export function lightNoticeIds(
  blocks: ReadonlyArray<TimelineBlock>,
  from: number,
  to: number,
  isLight: (session: { body_omitted?: boolean }) => boolean,
): string[] {
  const ids: string[] = []
  const end = Math.min(blocks.length, Math.max(0, to))
  for (let i = Math.max(0, from); i < end; i++) {
    const b = blocks[i]
    const entries = b.type === 'stack' ? b.entries : [b.entry]
    for (const e of entries) if (e.kind === 'notice' && isLight(e.session)) ids.push(e.session.session_id)
  }
  return ids
}

/** 窗口化的门槛：块数超过它才有可能延后一部分（与末尾共用）。 */
export const GAP_WINDOW_MIN_BLOCKS = TAIL_INITIAL_BLOCKS
