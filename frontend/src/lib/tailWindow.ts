// 预览视图时间线「末尾」的渐进渲染（#169 第三期）。
//
// 背景：异步模式下 Agent 可以连发上百条进度通知，生产上一个工作流的末尾就有 130 多张通知卡，平均每张 65 个元素，
// 合计约 9700 个——占预览视图 DOM 的 61%，打开会话时主线程要为它们满负荷干 3.5 秒以上（Chrome 追踪：一次样式重算 2.66 s、
// 涉及两万多个元素），而用户一进来看的只是最底下的最新几条。第一期的离屏跳过渲染（lib/noticeCv.ts）只省了布局与绘制，
// 元素照建、样式照算；实验（只注入 CSS、末尾只留最新 30 块）热遍第一轮 −37%，真正不渲染只会更好。
//
// 做法：末尾先只渲染最新的 TAIL_INITIAL_BLOCKS 块，更早的在浏览器空闲时一批一批补齐（每批 TAIL_BATCH_BLOCKS 块）。
// 不隐藏、不折叠、不截断：内容一个不少，只是晚几百毫秒出现。块的个数不超过 TAIL_INITIAL_BLOCKS 时一块都不延后，行为与以前完全一样。
//
// 有界前瞻（#287）：第三期的「一路补齐到头」让打开后的忙时与抖动时间随末尾块数线性增长——生产上一个工作流末尾 508 块，
// 补齐约 41 批、14～17 秒，期间主线程忙了 9.4 秒、滚轮手势全被判成顿挫（实验室 50 → 400 块：忙时 1.9 → 5.3 s、稳定用时 3.7 → 9.5 s）。
// 总工作量没有减少，只是被摊开了；用户进来看的始终是最底下的那几屏。所以空闲补齐改成「有界前瞻」：
//   · 已渲染的第一块的顶边在视口顶边之上已经有约两屏（tailAheadPx）就不再自动往前补，更早的块等用户向上够到（向上滚动时，离顶边不到
//     TAIL_PROBE_PX 立刻补一批；两屏之内的空闲时预取；向下读不算在够它）、被点名要看（revealTailStart）、或在窗口顶部的细条上点
//     「展开更多 / 全部展开」时才补；
//   · 窗口顶端的插入点离视口下边还很远（用户在更早的轮次里）时也不补：补出来的东西在他看不到的地方，只会白占主线程；
//   · 剩下的块不多（TAIL_FINISH_BLOCKS 以内）时顺手补完，不在页面上留一条小尾巴——末尾不超过两三批的会话行为与以前完全一样。
// 内容仍然一个不少：展开之后与以前逐字相同，只是不再替用户把他不看的几百块一次性画出来。
//
// 窗口用「起点下标」表示（末尾的第 start 块起渲染，start 之前的暂不渲染）：新通知追加在尾部，不改变更早的下标，
// 所以新消息进来时窗口只会变长，不会滑动（滑动会把最旧的那块从 DOM 里拆掉）。
// 起点在第一次看到末尾时「钉住」；之后只会往前（补齐、被点名要看某一块）、不会往后。
//
// 滚动：补齐发生在已渲染的第一块之前。用户在已渲染部分里面（插入点在视口顶边之上）时，要把已渲染的第一块钉在原位
// （useScrollSettle.hold），视口里的内容才纹丝不动；用户正在看插入点上面（轮次）时不用钉；
// 用户停在底部时也不钉锚点，改走「贴底」（#252，理由见 tailHoldMode）。

import { PIN_TOLERANCE_PX } from './stickBottom'
import type { TimelineBlock } from './timeline'

/**
 * 末尾先渲染的最新块数（块 = 单条条目或一摞卡片，见 lib/timeline 的 groupBlocks）。
 * 30 → 12（#186 C2b-1）：一屏加缓冲够了，更早的由空闲补齐 / 用户向上够到时立刻补。生产形状夹具（154 轮 + 203 条通知）上与
 * 预览视图的首批轮次数 4（PreviewMessageList 的 INITIAL_VISIBLE_ROUNDS）一起成对对照：打开后头 6 秒的长任务合计中位数 −30%、
 * 阻塞帧合计 −34%（数据与限度见 .cursor/planning/2026-10-23-186-C-open-phase-plan.md §10）。
 */
export const TAIL_INITIAL_BLOCKS = 12
/** 每次空闲补齐的块数：一批约 700～800 个元素，主线程占用控制在百毫秒以内。 */
export const TAIL_BATCH_BLOCKS = 12
/** 被点名要看某一块时，起点比目标再往前留几块，免得目标贴在窗口边缘又被下一批补齐挤动。 */
export const TAIL_REVEAL_SLACK = 2
/** 已渲染的第一块的顶边离视口顶边不到这个距离（向上 px）时，不等空闲、立刻补齐：用户正在向上够它。 */
export const TAIL_PROBE_PX = 900
/** 有界前瞻（#287）：视口上方至少备好这么多 px 的已渲染内容（取 max(下限, 视口高 × TAIL_AHEAD_VIEWPORTS)），再往前的不自动补。 */
export const TAIL_AHEAD_MIN_PX = 1800
/** 视口上方备几屏（高视口按屏数算，矮视口由 TAIL_AHEAD_MIN_PX 兜底）。 */
export const TAIL_AHEAD_VIEWPORTS = 2
/** 剩下没渲染的块不超过这个数时顺手补完（两批）：不在页面上为了几块留一条「未展开」的小尾巴。 */
export const TAIL_FINISH_BLOCKS = 24
/**
 * 一次触发（打开 / 滚动探测 / 被点名要看）之后，空闲补齐最多再连补几批：位置判定（tailFillNeed）在「第一块在视口顶边之上」时自己会收敛
 * （每补一批它就再往上去一截），但第一块落在视口里面时（用户停在窗口顶端的细条旁边）补进来的块都出现在细条下面、第一块的位置不变，
 * 位置判定永远说「还要补」——没有这条上限就会一路补到头。用户继续滚动 / 点按钮会再触发、再给一份额度。
 */
export const TAIL_CHAIN_BATCHES = 4
/** 点了窗口顶部的细条之后，滚动探测静默这么久：点击自己把细条滚到视口顶端产生的滚动事件，不该再被当成「用户正在向上够」又补一批。 */
export const TAIL_EXPLICIT_MUTE_MS = 600
/** requestIdleCallback 的最长等待：浏览器一直忙时也要往前走，免得补齐被饿死。 */
export const TAIL_FILL_IDLE_TIMEOUT_MS = 300
/** 不支持 requestIdleCallback 的浏览器（Safari）退回定时器的间隔。 */
export const TAIL_FILL_FALLBACK_MS = 80

/** 首次钉住的起点：总块数不超过 initial 时为 0（全部渲染）。 */
export function initialTailStart(total: number, initial: number = TAIL_INITIAL_BLOCKS): number {
  return total > initial ? total - initial : 0
}

/**
 * 钉住的起点（null = 还没钉）与块总数 → 实际起点。
 * 起点不会超过「只渲染最新 initial 块」的位置：总数缩水（卡片重新分摞、条目被收走）时，不会算出一个把末尾渲染空的起点。
 */
export function effectiveTailStart(pinned: number | null, total: number, initial: number = TAIL_INITIAL_BLOCKS): number {
  const cap = initialTailStart(total, initial)
  if (pinned === null) return cap
  return Math.max(0, Math.min(pinned, cap))
}

/** 起点那一块里的第一条条目的键（块的键会变，条目的键不变）。 */
export function blockFirstEntryKey(block: TimelineBlock): string {
  return block.type === 'stack' ? (block.entries[0]?.key ?? '') : block.entry.key
}

/** 钉住的起点是怎么找回来的：key = 块的键还在；entry = 块的键变了但含起点条目的块还在；hint = 条目也不在了，用钉住时的下标。 */
export type PinnedHow = 'key' | 'entry' | 'hint'

/**
 * 钉住的起点在重新分块之后的下标（#296，有界前瞻下用）。
 *
 * 起点以前只按「块的键」钉：一摞卡片的键取第一张卡的键（stack-<第一张卡的键>），而块的键会变——晚到的卡片按时间排到摞的最前面、
 * 单张的可叠卡片与它前后的卡片并成一摞、一摞被新来的「话」隔成两摞，键都跟着换。按键找不到就当成「0」（整段渲染），
 * 一次画出几万个元素、手机主线程被占几秒（真机第 1 号上报：打开约 4 秒后「还没渲染」473 → 0，没有任何补齐面包屑）。
 * 条目的键不变，所以先按块的键找（最常见、最便宜），找不到就找「含这条条目的那一块」；条目也不在了（被收走）才用钉住时的下标兜底——
 * 兜底取下标而不是 0：宁可窗口位置差几块，也不让整段内容一次画出来。返回值是块的下标，交给 effectiveTailStart 夹到上限。
 */
export function resolvePinnedIndex(
  blocks: ReadonlyArray<TimelineBlock>,
  blockKey: string,
  entryKey: string,
  hintIndex: number,
): { index: number; how: PinnedHow } {
  const byKey = blocks.findIndex(b => b.key === blockKey)
  if (byKey >= 0) return { index: byKey, how: 'key' }
  if (entryKey !== '') {
    const byEntry = blocks.findIndex(b => (b.type === 'stack' ? b.entries.some(e => e.key === entryKey) : b.entry.key === entryKey))
    if (byEntry >= 0) return { index: byEntry, how: 'entry' }
  }
  const hint = Number.isFinite(hintIndex) ? Math.round(hintIndex) : 0
  return { index: Math.max(0, Math.min(hint, blocks.length)), how: 'hint' }
}

/** 起点一次性往前跳超过这么多块（> 两批补齐）才记 tail:jump 面包屑；正常补齐一批最多 TAIL_FINISH_BLOCKS（#296）。 */
export const TAIL_JUMP_BLOCKS = 2 * TAIL_BATCH_BLOCKS

/** 起点这一次为什么动：init = 第一次 / 换工作流后钉住；fill = 补齐一批；reveal = 被点名要看；regroup = 没有人动钉子，是块的分摞变了。 */
export type TailWhy = 'init' | 'fill' | 'reveal' | 'regroup'

/** 当前的钉子是怎么解析的：key / entry / hint 同 resolvePinnedIndex；all = 钉的是整段（起点 0）；none = 还没钉（换工作流之后到重新钉住之前）；lost = 旧逻辑里块的键找不到（当成了 0）。 */
export type TailPinHow = PinnedHow | 'all' | 'none' | 'lost'

export interface TailJumpDetail {
  from: number
  to: number
  /** 这一下多渲染出来的块数。 */
  blocks: number
  total: number
  why: TailWhy
  pin: TailPinHow
}

/**
 * 起点从 from 动到 to：往前跳（多渲染）超过 TAIL_JUMP_BLOCKS 块时给出 tail:jump 面包屑的负载，否则 null（往后动 = 窗口变小，不算）。
 * 手机上「一下子渲染一大段」是卡死的直接原因（#296 第 1 号真机上报）；这条面包屑回答「是谁把窗口一下子推开的」——why / pin 两个字段一眼看出是
 * 正常补齐（fill）、用户点名（reveal）、第一次钉住（init）还是钉子丢了（regroup + pin = lost / hint）。
 */
export function tailJumpDetail(from: number, to: number, total: number, why: TailWhy, pin: TailPinHow): TailJumpDetail | null {
  const blocks = from - to
  if (!(blocks > TAIL_JUMP_BLOCKS)) return null
  return { from, to, blocks, total, why, pin }
}

/** 补齐一批：起点往前挪 batch 块（到 0 为止）。 */
export function nextTailStart(start: number, batch: number = TAIL_BATCH_BLOCKS): number {
  return start > batch ? start - batch : 0
}

/** 要让下标 index 的块渲染出来：起点至少退到它前面 slack 块；已经够了就原样返回；index 无效（-1）原样返回。 */
export function revealTailStart(start: number, index: number, slack: number = TAIL_REVEAL_SLACK): number {
  if (index < 0) return start
  return Math.min(start, Math.max(0, index - slack))
}

/** 已渲染的第一块的顶边相对视口顶边的位置（向下为正）→ 要不要不等空闲、立刻补齐一批。 */
export function shouldFillNow(firstTop: number, probePx: number = TAIL_PROBE_PX): boolean {
  return firstTop > -probePx
}

/** 视口上方要备多少 px 已渲染的内容：max(TAIL_AHEAD_MIN_PX, 视口高 × TAIL_AHEAD_VIEWPORTS)。 */
export function tailAheadPx(clientHeight: number): number {
  const h = Number.isFinite(clientHeight) ? Math.max(0, clientHeight) : 0
  return Math.max(TAIL_AHEAD_MIN_PX, Math.round(h * TAIL_AHEAD_VIEWPORTS))
}

/** 补齐的需要程度：now = 立刻补一批（用户正在够它）；idle = 空闲时补（预取）；none = 不补。 */
export type TailFillNeed = 'now' | 'idle' | 'none'

/**
 * 有界前瞻下要不要补、怎么补（#287）。firstTop = 已渲染的第一块的顶边相对视口顶边的位置（向下为正），
 * hiddenBlocks = 还有多少块没渲染（起点下标）：
 *   · 第一块的顶边在视口底边或更下面（插入点还没进视口，用户在更早的轮次里）：不补；
 *   · 顶边离视口顶边不到 probePx（含在视口里面）：立刻补——用户正在向上够它；
 *   · 顶边在视口顶边之上 probePx ～ tailAheadPx：空闲时预取，让前瞻补到约两屏；
 *   · 更远：不补——视口上方已经备好了；
 *   · 例外：剩下不超过 TAIL_FINISH_BLOCKS 块时，上面判成「不补」的情形改为空闲补完，不留小尾巴。
 * 没有可补的块（hiddenBlocks ≤ 0）一律不补。
 */
export function tailFillNeed(
  firstTop: number,
  clientHeight: number,
  hiddenBlocks: number,
  probePx: number = TAIL_PROBE_PX,
): TailFillNeed {
  if (hiddenBlocks <= 0) return 'none'
  let need: TailFillNeed
  if (firstTop >= Math.max(0, clientHeight)) need = 'none'
  else if (shouldFillNow(firstTop, probePx)) need = 'now'
  else if (firstTop > -tailAheadPx(clientHeight)) need = 'idle'
  else need = 'none'
  if (need === 'none' && hiddenBlocks <= TAIL_FINISH_BLOCKS) return 'idle'
  return need
}

/** 同一个位置 → 补齐时要不要把第一块钉在原位：它在视口顶边或更上面 = 视口整个在插入点之下，不钉的话内容会被推走。 */
export function shouldHoldFirst(firstTop: number): boolean {
  return firstTop <= 0
}

/** 视口底边离内容底边不超过这么多 px 就算「停在底部」（与 lib/stickBottom.PIN_TOLERANCE_PX 同值：scrollTop 按设备像素取整，留一点余量）。 */
export const TAIL_BOTTOM_PX = PIN_TOLERANCE_PX

/** 补齐一批时用什么保住视口（#252）。 */
export type TailHoldMode = 'bottom' | 'anchor' | 'none'

/**
 * 补齐一批时用什么保住视口：
 *   - 'bottom'：用户停在底部（视口底边离内容底边不超过 TAIL_BOTTOM_PX）。不钉锚点，交给「贴底」（lib/stickBottom + followBottom）——
 *     停在底部时不变的是「底部」，不是某一张卡在屏幕上的位置。钉锚点只认后者：补齐的那几百毫秒里，锚点下方的内容会变
 *     （占位高度换成真实高度、时间线末尾晚到的卡片与新通知），贴底与钉锚点先后写 scrollTop，钉锚点写得最晚，页面就停在底部上方
 *     几百到几千 px 处，而且 pinnedAtBottom 随之作废、之后没有谁再贴回去（生产长会话冷开实测离底 296～4400px，#252）；
 *   - 'anchor'：没贴底，但视口在已渲染的第一块或它下面（用户正在看已渲染的通知）：钉住第一块，视口里的内容纹丝不动；
 *   - 'none'：用户正在看插入点上面（轮次）：不钉，免得把视口推走。
 * bottomGap：视口底边离内容底边的距离；调用方在「用户刚表达过向上看」时传 Infinity（他正要离开底部，别再按贴底算）。
 */
export function tailHoldMode(firstTop: number, bottomGap: number, bottomPx: number = TAIL_BOTTOM_PX): TailHoldMode {
  if (bottomGap <= bottomPx) return 'bottom'
  return shouldHoldFirst(firstTop) ? 'anchor' : 'none'
}
