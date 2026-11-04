// 手机软键盘与底部输入区（#288）的纯判定逻辑。
//
// 问题：会话页的底部输入区（FeedbackInputDock）是页面最下面的一条，软键盘弹起时（浏览器把布局视口缩小，或只缩可视视口）它总是
// 紧贴在键盘上沿——这对「在它自己的输入框里打字」是对的，但在会话里别处的输入框（确认卡里的「其它」文本框、总评文本框、搜索框……）
// 打字时，输入区也被顶上来，占掉本来就只剩一小条的可视高度，真正在输入的那个框反而被挤得看不见。
//
// 做法：焦点落在「输入区之外的、会唤起软键盘的元素」上，并且键盘确实弹起（或刚聚焦的宽限期内）时，输入区让位（收成零高度）；
// 焦点回到输入区、失焦、或键盘收起，立刻恢复。这里只放不依赖 DOM 事件的判定，便于单测；事件与状态机在 composables/useImeFocusGuard.ts。

/** 键盘至少要占这么多 px 才算「弹起」：URL 栏收放只有几十 px，不能误判。 */
export const KEYBOARD_MIN_PX = 120
/** 刚聚焦后的宽限（毫秒）：键盘的动画晚于 focusin，这段时间内先按「会弹起」处理，免得输入区先被顶上来再收回去。 */
export const KEYBOARD_GRACE_MS = 700

/** 不会唤起软键盘的 input 类型（选择器 / 开关 / 按钮）。 */
const NON_TEXT_INPUT_TYPES = new Set([
  'button',
  'checkbox',
  'color',
  'date',
  'datetime-local',
  'file',
  'hidden',
  'image',
  'month',
  'radio',
  'range',
  'reset',
  'submit',
  'time',
  'week',
])

export interface ImeTargetLike {
  tagName?: string
  type?: string
  readOnly?: boolean
  disabled?: boolean
  isContentEditable?: boolean
  inputMode?: string
  // 方法写法（不是属性写法）：参数按双变比较，DOM 的 Element（contains(other: Node | null)）才能直接传进来
  closest?(selector: string): unknown
  contains?(other: unknown): boolean
}

/** 这个元素获得焦点时，软键盘会弹出来吗（文本框 / 文本域 / 可编辑区域；只读、禁用、inputmode=none 的不算）。 */
export function isImeTarget(el: ImeTargetLike | null | undefined): boolean {
  if (!el) return false
  if (el.disabled || el.readOnly) return false
  if (el.inputMode === 'none') return false
  const tag = (el.tagName ?? '').toLowerCase()
  if (tag === 'textarea') return true
  if (tag === 'input') return !NON_TEXT_INPUT_TYPES.has((el.type ?? 'text').toLowerCase())
  return el.isContentEditable === true
}

/** 在模态对话框里：对话框盖着整页，页面后面的输入区怎么动用户都看不见，不用管它。 */
export function inModal(el: ImeTargetLike | null | undefined): boolean {
  return !!el?.closest?.('[role="dialog"],[role="alertdialog"],[aria-modal="true"]')
}

export interface SuspendInput {
  /** 当前获得焦点的元素（document.activeElement）。 */
  target: ImeTargetLike | null | undefined
  /** 底部输入区的根元素；还没渲染时为 null。 */
  dock: ImeTargetLike | null | undefined
  /** 主指针是触屏（(pointer: coarse)）：桌面浏览器没有软键盘，不动输入区。 */
  touch: boolean
}

/** 焦点落在输入区之外、会唤起软键盘的元素上（且不在模态对话框里）→ 输入区应当让位。 */
export function shouldSuspendDock({ target, dock, touch }: SuspendInput): boolean {
  if (!touch || !target) return false
  if (!isImeTarget(target)) return false
  if (dock?.contains?.(target)) return false
  if (inModal(target)) return false
  return true
}

export interface ViewportSample {
  /** window.innerHeight。 */
  innerHeight: number
  /** 这个方向上见到过的最大 innerHeight（键盘没弹起时的高度）。 */
  maxInnerHeight: number
  /** window.visualViewport.height；没有这个接口的浏览器传 undefined。 */
  visualHeight?: number
}

/** 软键盘占掉的高度（px）：布局视口缩小的浏览器看 innerHeight 的缩水，只缩可视视口的浏览器看 visualViewport。 */
export function keyboardInset({ innerHeight, maxInnerHeight, visualHeight }: ViewportSample): number {
  const layout = Math.max(0, maxInnerHeight - innerHeight)
  const visual = visualHeight === undefined ? 0 : Math.max(0, innerHeight - visualHeight)
  return Math.max(layout, visual)
}

export function keyboardOpen(sample: ViewportSample, minPx: number = KEYBOARD_MIN_PX): boolean {
  return keyboardInset(sample) >= minPx
}

/**
 * 输入区此刻要不要让位：焦点符合条件，并且（键盘已经弹起，或还在刚聚焦的宽限期内）。
 * 键盘收起而焦点还留在文本框里（安卓上按返回键收键盘）时，输入区立刻回来。
 */
export function dockSuspended(input: SuspendInput, kbOpen: boolean, nowMs: number, graceUntilMs: number): boolean {
  return shouldSuspendDock(input) && (kbOpen || nowMs < graceUntilMs)
}
