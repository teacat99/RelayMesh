import { reactive } from 'vue'

// 消息提示（vue-sonner 的 Toaster）贴在输入栏上方所需要的三个量（#296）。
//
// 背景：assets/globals.css 里 [data-sonner-toaster] 的 bottom / left / max-width 要知道输入栏高度、悬浮操作条高度和左侧栏宽度。
// 以前这三个量写成 <html> 上的 CSS 变量（--input-dock-height / --input-dock-floating-offset / --sidebar-current-width）：
// 它们只被提示条这一个元素用，却写在根元素上，浏览器无从知道谁用它，每写一次就整页（生产约 3 万个元素）重算一遍样式——
// 生产页面实测一次 203 ms（手机上约 0.6～0.8 秒），拖动输入栏结束、软键盘导致夹高、悬浮操作条变尺寸时都要付一次。
// 现在三个量放在这个小的共享响应式状态里，由 components/ui/sonner/Sonner.vue 以内联样式写在 <Toaster> 自己的根元素上：
// 样式失效只发生在提示条的子树（通常 0～4 条提示）。变量名不变，globals.css 里的使用方不用动。
//
// 守住它：lib/perfGuards.test.ts 会扫源码，不许再往 documentElement / body 上写样式；
// 新的「只有某一个元素会用」的量也一样，放进来或另起一个局部状态，不要写到根上。

export interface ToastAnchorState {
  /** 底部输入栏当前高度（px）；null = 还没量过，样式回落到 globals.css 里的默认值。 */
  dockHeight: number | null
  /** 输入栏上方悬浮操作条占的高度（px，已含与输入栏的间隔）；null = 同上。 */
  floatingOffset: number | null
  /** 左侧栏当前宽度（CSS 长度，如 0px / 16rem / 20rem）；null = 同上。 */
  sidebarWidth: string | null
}

/** 写到提示条根元素上的变量名；名字与 globals.css 的使用方一一对应。 */
export const TOAST_ANCHOR_VARS = {
  dockHeight: '--input-dock-height',
  floatingOffset: '--input-dock-floating-offset',
  sidebarWidth: '--sidebar-current-width',
} as const

/** 整个页面共用的一份。模块级状态：离开会话页之后保留最后一次的值，行为与以前写在 <html> 上一致。 */
export const toastAnchor = reactive<ToastAnchorState>({ dockHeight: null, floatingOffset: null, sidebarWidth: null })

/** 只认「数字 + px / rem」这种简单长度：它会进内联样式，不接受别的写法。 */
const SAFE_LENGTH = /^\d+(?:\.\d+)?(?:px|rem)$/

function isPx(n: number | null): n is number {
  return typeof n === 'number' && Number.isFinite(n) && n >= 0
}

/**
 * 更新其中一部分；值没变就不写，依赖它的组件不会白白重新渲染（窗口 resize 事件很密，侧栏宽度大多数时候没变）。
 * 没给的字段（undefined）不动；要清掉一个量就传 null。
 */
export function setToastAnchor(patch: Partial<ToastAnchorState>, state: ToastAnchorState = toastAnchor): void {
  if (patch.dockHeight !== undefined && state.dockHeight !== patch.dockHeight) state.dockHeight = patch.dockHeight
  if (patch.floatingOffset !== undefined && state.floatingOffset !== patch.floatingOffset) state.floatingOffset = patch.floatingOffset
  if (patch.sidebarWidth !== undefined && state.sidebarWidth !== patch.sidebarWidth) state.sidebarWidth = patch.sidebarWidth
}

/**
 * 提示条根元素的内联样式：只含已经量到的量（其余让 globals.css 里 var() 的回落值生效）；一个都没有时返回 undefined，
 * 不给元素多挂一个空的 style。
 */
export function toastAnchorStyle(state: Readonly<ToastAnchorState>): Record<string, string> | undefined {
  const out: Record<string, string> = {}
  if (isPx(state.dockHeight)) out[TOAST_ANCHOR_VARS.dockHeight] = `${Math.round(state.dockHeight)}px`
  if (isPx(state.floatingOffset)) out[TOAST_ANCHOR_VARS.floatingOffset] = `${Math.round(state.floatingOffset)}px`
  if (state.sidebarWidth && SAFE_LENGTH.test(state.sidebarWidth)) out[TOAST_ANCHOR_VARS.sidebarWidth] = state.sidebarWidth
  return Object.keys(out).length > 0 ? out : undefined
}
