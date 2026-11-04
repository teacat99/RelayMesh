import { onBeforeUnmount, onMounted, ref, type Ref } from 'vue'
import { KEYBOARD_GRACE_MS, dockSuspended, keyboardOpen, type ViewportSample } from '../lib/imeGuard'

// 手机软键盘弹起时，底部输入区只在「用户正在它自己的输入框里打字」时才跟着键盘上顶（#288）。
// 焦点落在会话里别处的文本框（确认卡里的「其它」文本框 / 总评文本框、搜索框……）时，输入区让位（FeedbackView 给它加
// dock-ime-suspended，样式在 assets/globals.css），把本来就只剩一小条的可视高度还给真正在输入的那个框。
// 判定的纯逻辑与取舍在 lib/imeGuard.ts；这里只管事件与状态机：
//   · focusin：记一个宽限期（键盘动画晚于焦点），立刻评估；focusout：稍后评估（焦点常常只是从一个框换到另一个框）；
//   · window / visualViewport 的 resize：键盘弹起 / 收起都会触发，评估时看当前焦点元素与键盘占高；
//   · 让位期间每 400 ms 兜底评估一次：被聚焦的元素被整个拆掉时浏览器不一定派发失焦，安卓上按返回键收键盘也只改视口、不改焦点。
// 兜底评估只管状态、不去滚动：用户可能正把输入框滚出可视范围去看上文，不能每 400 ms 把他拽回来；
// 只在「刚让位」（输入区收起、版面变了）与「视口变了」（键盘弹起 / 收起 / 候选栏伸缩）这两个时刻，把被聚焦的输入框滚回可视范围。
// 桌面（主指针不是触屏）没有软键盘，一律不动输入区。

const DOCK_SELECTOR = '[data-testid="feedback-dock"]'
const POLL_MS = 400
/** 让位期间被聚焦的元素若被键盘盖住或滚出可视范围，就把它滚回来；离边缘留这么多 px。 */
const VISIBLE_MARGIN_PX = 8

/**
 * 元素此刻真正看得见的纵向范围：可视视口，再与它外面每一层「会滚动的容器」的可见框取交集
 * （会话页的消息列表是页头与输入区之间的一个滚动容器：输入框滚到它的上沿之外，哪怕还在视口里也被页头遮住了）。
 */
function visibleBounds(el: HTMLElement): { top: number; bottom: number } {
  const vv = window.visualViewport
  let top = vv?.offsetTop ?? 0
  let bottom = vv ? vv.offsetTop + vv.height : window.innerHeight
  for (let p = el.parentElement; p && p !== document.body && p !== document.documentElement; p = p.parentElement) {
    const oy = getComputedStyle(p).overflowY
    if ((oy === 'auto' || oy === 'scroll') && p.scrollHeight > p.clientHeight) {
      const r = p.getBoundingClientRect()
      top = Math.max(top, r.top)
      bottom = Math.min(bottom, r.bottom)
    }
  }
  return { top, bottom }
}

export function useImeFocusGuard(getDock: () => Element | null = () => document.querySelector(DOCK_SELECTOR)): { suspended: Readonly<Ref<boolean>> } {
  const suspended = ref(false)
  let maxHeight = 0
  let lastWidth = 0
  let graceUntil = 0
  let pollTimer: ReturnType<typeof setInterval> | undefined
  let graceTimer: ReturnType<typeof setTimeout> | undefined
  let outTimer: ReturnType<typeof setTimeout> | undefined
  let visibleFrame = 0

  const isTouch = () => typeof window !== 'undefined' && window.matchMedia?.('(pointer: coarse)').matches === true

  function sample(): ViewportSample {
    const w = window.innerWidth
    const h = window.innerHeight
    if (w !== lastWidth) {
      // 转屏：旧方向上见过的最大高度不再作数
      lastWidth = w
      maxHeight = 0
    }
    if (h > maxHeight) maxHeight = h
    return { innerHeight: h, maxInnerHeight: maxHeight, visualHeight: window.visualViewport?.height }
  }

  function stopPoll() {
    if (pollTimer !== undefined) {
      clearInterval(pollTimer)
      pollTimer = undefined
    }
  }

  /** 让位期间，被聚焦的元素不在可视范围里（键盘盖住了、或输入区收起后版面变了）就滚回来。 */
  function ensureVisible() {
    if (!suspended.value || visibleFrame) return
    visibleFrame = requestAnimationFrame(() => {
      visibleFrame = 0
      const el = document.activeElement as HTMLElement | null
      if (!el || !suspended.value || typeof el.getBoundingClientRect !== 'function') return
      const r = el.getBoundingClientRect()
      const { top, bottom } = visibleBounds(el)
      if (r.top < top + VISIBLE_MARGIN_PX || r.bottom > bottom - VISIBLE_MARGIN_PX) el.scrollIntoView({ block: 'nearest', inline: 'nearest' })
    })
  }

  /**
   * 重新判定输入区该不该让位。reveal = 这是「版面刚变」的时刻（聚焦、视口变了）：让位的话顺便把被聚焦的输入框滚回可视范围；
   * 兜底轮询与失焦后的评估只管状态、不滚动（用户可能正把输入框滚出去看上文）。刚从不让位变成让位也算版面刚变。
   */
  function evaluate(reveal = false) {
    const next = dockSuspended({ target: document.activeElement, dock: getDock(), touch: isTouch() }, keyboardOpen(sample()), performance.now(), graceUntil)
    const changed = next !== suspended.value
    if (changed) suspended.value = next
    if (next) {
      if (pollTimer === undefined) pollTimer = setInterval(() => evaluate(), POLL_MS)
      if (reveal || changed) ensureVisible()
    } else {
      stopPoll()
    }
  }

  function onFocusIn() {
    graceUntil = performance.now() + KEYBOARD_GRACE_MS
    evaluate(true)
    if (graceTimer !== undefined) clearTimeout(graceTimer)
    graceTimer = setTimeout(() => evaluate(), KEYBOARD_GRACE_MS + 30)
  }

  function onFocusOut() {
    if (outTimer !== undefined) clearTimeout(outTimer)
    outTimer = setTimeout(() => evaluate(), 80)
  }

  /** window 与 visualViewport 的 resize：键盘弹起 / 收起 / 候选栏伸缩——版面变了，要把输入框滚回可视范围。 */
  function onResize() {
    evaluate(true)
  }

  onMounted(() => {
    sample()
    document.addEventListener('focusin', onFocusIn, true)
    document.addEventListener('focusout', onFocusOut, true)
    window.addEventListener('resize', onResize)
    window.visualViewport?.addEventListener('resize', onResize)
  })

  onBeforeUnmount(() => {
    document.removeEventListener('focusin', onFocusIn, true)
    document.removeEventListener('focusout', onFocusOut, true)
    window.removeEventListener('resize', onResize)
    window.visualViewport?.removeEventListener('resize', onResize)
    stopPoll()
    if (graceTimer !== undefined) clearTimeout(graceTimer)
    if (outTimer !== undefined) clearTimeout(outTimer)
    if (visibleFrame) cancelAnimationFrame(visibleFrame)
    suspended.value = false
  })

  return { suspended }
}
