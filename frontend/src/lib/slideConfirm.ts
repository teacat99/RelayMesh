// 「滑动确认」的纯逻辑（#275）：滑块走了多远 → 进度 → 松手算不算确认、键盘怎么确认。
//
// 组件（SlideToConfirm.vue）只负责接指针事件与画面，所有数值判断放在这里，脱离浏览器就能单测：
//   - 只能向右滑；位移被夹在 [0, 最远处]；
//   - 进度 ≥ 阈值（0.9）才算确认——手指没滑到头也行，但一次点按（位移 0）、轻微抖动都不会确认；
//   - 还没量出轨道宽度（最远处 ≤ 0）时永远不算确认：宁可不确认，也不在没量好的时候误确认；
//   - 键盘用户不必「滑」：Enter / 空格 / 向右方向键直接确认，Esc / 向左方向键 / Home 把滑块放回起点。

/** 松手时进度达到多少算确认（滑到 90% 以上）。 */
export const SLIDE_CONFIRM_THRESHOLD = 0.9

function finite(n: number): number {
  return Number.isFinite(n) ? n : 0
}

/**
 * 滑块最多能走多远（px）：轨道宽 − 滑块宽 − 两侧内边距之和。
 * 量不出来（宽度非有限数、滑块比轨道还宽）时为 0——此时 slideReached 恒为 false。
 */
export function slideMaxOffset(trackWidth: number, thumbWidth: number, padding = 0): number {
  const max = finite(trackWidth) - finite(thumbWidth) - Math.max(0, finite(padding)) * 2
  return max > 0 ? max : 0
}

/** 把相对按下点的水平位移夹到 [0, max]：只能向右滑，向左的位移当 0；非有限数当 0。 */
export function clampSlideOffset(dx: number, max: number): number {
  const m = Math.max(0, finite(max))
  const d = finite(dx)
  if (d <= 0) return 0
  return d >= m ? m : d
}

/** 进度 0～1；最远处 ≤ 0 时为 0。 */
export function slideProgress(offset: number, max: number): number {
  const m = finite(max)
  if (m <= 0) return 0
  const p = finite(offset) / m
  return p <= 0 ? 0 : p >= 1 ? 1 : p
}

/** 松手时是否算确认：进度 ≥ 阈值。最远处 ≤ 0（还没量出来）永远不算。 */
export function slideReached(offset: number, max: number, threshold = SLIDE_CONFIRM_THRESHOLD): boolean {
  if (finite(max) <= 0) return false
  return slideProgress(offset, max) >= threshold
}

/** 键盘对滑块的操作：confirm = 直接确认；reset = 放回起点；null = 与滑块无关的键，不拦截。 */
export type SlideKeyAction = 'confirm' | 'reset' | null

export function slideKeyAction(key: string): SlideKeyAction {
  switch (key) {
    case 'Enter':
    case ' ':
    case 'Spacebar':
    case 'ArrowRight':
      return 'confirm'
    case 'Escape':
    case 'ArrowLeft':
    case 'Home':
      return 'reset'
    default:
      return null
  }
}
