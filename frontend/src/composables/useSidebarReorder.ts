// 侧栏会话的拖动排序（#318）：Pointer Events 驱动，只管「拖」这个手势——怎么算落点见 lib/sidebarOrder.ts（slotFromPointer / planDrop），
// 顺序怎么存、怎么同步见 stores/sidebarOrder.ts。
//
// 手势约定：
//   · 鼠标：在卡上按下并移动超过 4px 才算拖动（普通点击不受影响）；松开时落点生效；Esc / 窗口失焦 / 页面隐藏取消。
//   · 触屏 / 笔：只能从「把手」拖。整张卡上的触摸要留给列表滚动与长按菜单（Android 的长按会触发 contextmenu），所以手机上用「整理」模式显示把手。
//   · 落点只在「同级兄弟」里换算（主会话连同它下面的分支算一个整体；分支只在同一个主会话下拖）。
//   · 指针靠近列表上 / 下边缘 36px 时自动滚动（逐帧，越靠边越快），滚动期间落点持续重算。
//   · 拖动结束后吞掉紧随其后的那个 click，免得松手的位置恰好是另一张卡、顺带选中了它。
import { onBeforeUnmount, ref } from 'vue'
import { indicatorY, planDrop, slotFromPointer, type RowBox } from '../lib/sidebarOrder'

/** 拖动中的视图状态（给界面画「跟随指针的小标签」与落点指示线用）。 */
export interface DragView {
  key: string
  title: string
  /** 指针移动超过阈值之后才为 true；之前只是按下，不显示任何东西。 */
  active: boolean
  /** 指针位置（视口坐标）。 */
  x: number
  y: number
  /** 落点指示线相对 wrapper 顶部的位置（px）；放回原位 / 没有可去处时为 null。 */
  indicatorTop: number | null
}

export interface ReorderHost {
  /** 列表的滚动容器（行都在它里面，行上有 data-item-key / data-parent-key）。 */
  scroller: () => HTMLElement | null
  /** 指示线所在的 relative 容器（滚动容器的外层）。 */
  wrapper: () => HTMLElement | null
  /** 当前能不能拖（只在「全部」且没有搜索、手动顺序生效时可拖）。 */
  enabled: () => boolean
  /** 这一行的同级兄弟（含自己，展示顺序，完整列表而不只是已渲染的那部分）。 */
  siblingsOf: (key: string) => string[]
  /** 放下：key 被放进「去掉它自己之后」的兄弟列表的第 slot 个缝。 */
  commit: (key: string, slot: number) => void
}

export type DragSource = 'card' | 'handle'

const MOUSE_THRESHOLD_PX = 4
const HANDLE_THRESHOLD_PX = 3
const EDGE_PX = 36
const MAX_SCROLL_PER_FRAME = 14

interface Session {
  pointerId: number
  key: string
  title: string
  source: DragSource
  startX: number
  startY: number
  x: number
  y: number
  active: boolean
  raf: number | null
}

export function useSidebarReorder(host: ReorderHost) {
  const drag = ref<DragView | null>(null)
  let session: Session | null = null
  let bodyCursor = ''

  /** 一行按下：决定要不要开始跟踪这次手势。 */
  function begin(e: PointerEvent, key: string, title: string, source: DragSource): void {
    if (session || !host.enabled()) return
    if (e.pointerType === 'mouse' && e.button !== 0) return
    // 整张卡只响应鼠标；触屏与笔必须从把手拖
    if (source === 'card' && e.pointerType !== 'mouse') return
    // 点在卡里的按钮 / 链接 / 输入上的是它们自己的操作，不是拖动
    if (source === 'card' && (e.target as HTMLElement | null)?.closest('button,a,input,textarea,select,[data-no-drag]')) return
    if (host.siblingsOf(key).length < 2) return // 没有可换位置的兄弟
    session = { pointerId: e.pointerId, key, title, source, startX: e.clientX, startY: e.clientY, x: e.clientX, y: e.clientY, active: false, raf: null }
    window.addEventListener('pointermove', onMove, true)
    window.addEventListener('pointerup', onUp, true)
    window.addEventListener('pointercancel', onCancel, true)
    window.addEventListener('keydown', onKey, true)
    window.addEventListener('blur', onCancel)
    document.addEventListener('visibilitychange', onVisibility)
  }

  function onMove(e: PointerEvent): void {
    const s = session
    if (!s || e.pointerId !== s.pointerId) return
    s.x = e.clientX
    s.y = e.clientY
    if (!s.active) {
      const threshold = s.source === 'handle' ? HANDLE_THRESHOLD_PX : MOUSE_THRESHOLD_PX
      if (Math.hypot(s.x - s.startX, s.y - s.startY) < threshold) return
      activate(s)
    }
    if (e.cancelable) e.preventDefault()
    refresh()
  }

  function activate(s: Session): void {
    s.active = true
    drag.value = { key: s.key, title: s.title, active: true, x: s.x, y: s.y, indicatorTop: null }
    bodyCursor = document.body.style.cursor
    document.body.style.cursor = 'grabbing'
    const tick = () => {
      if (!session || !session.active) return
      autoScroll(session)
      refresh()
      session.raf = requestAnimationFrame(tick)
    }
    s.raf = requestAnimationFrame(tick)
  }

  /** 指针靠近滚动区上 / 下边缘时逐帧滚动；越靠边越快。 */
  function autoScroll(s: Session): void {
    const scroller = host.scroller()
    if (!scroller) return
    const rect = scroller.getBoundingClientRect()
    let dy = 0
    if (s.y < rect.top + EDGE_PX) dy = -Math.ceil(((rect.top + EDGE_PX - Math.max(s.y, rect.top - EDGE_PX)) / (EDGE_PX * 2)) * MAX_SCROLL_PER_FRAME)
    else if (s.y > rect.bottom - EDGE_PX) dy = Math.ceil(((Math.min(s.y, rect.bottom + EDGE_PX) - (rect.bottom - EDGE_PX)) / (EDGE_PX * 2)) * MAX_SCROLL_PER_FRAME)
    if (dy !== 0) scroller.scrollTop += dy
  }

  /** 去掉被拖行之后的兄弟的纵向范围（视口坐标，展示顺序）；渲染窗口之外的兄弟到此为止。 */
  function measure(rest: readonly string[]): RowBox[] {
    const scroller = host.scroller()
    if (!scroller) return []
    const rows = new Map<string, RowBox>()
    const kidsBottom = new Map<string, number>()
    for (const el of Array.from(scroller.querySelectorAll<HTMLElement>('[data-item-key]'))) {
      const key = el.dataset.itemKey as string
      const r = el.getBoundingClientRect()
      rows.set(key, { top: r.top, bottom: r.bottom })
      const parent = el.dataset.parentKey
      if (parent) kidsBottom.set(parent, Math.max(kidsBottom.get(parent) ?? -Infinity, r.bottom))
    }
    const boxes: RowBox[] = []
    for (const key of rest) {
      const box = rows.get(key)
      if (!box) break
      const kids = kidsBottom.get(key)
      boxes.push({ top: box.top, bottom: kids === undefined ? box.bottom : Math.max(box.bottom, kids) })
    }
    return boxes
  }

  /** 当前指针对应的落点缝（null = 没有可去处）。 */
  function currentSlot(s: Session): { slot: number; boxes: RowBox[]; siblings: string[] } | null {
    const siblings = host.siblingsOf(s.key)
    if (siblings.length < 2 || !siblings.includes(s.key)) return null
    const rest = siblings.filter(k => k !== s.key)
    const boxes = measure(rest)
    if (boxes.length === 0) return null
    return { slot: slotFromPointer(boxes, s.y), boxes, siblings }
  }

  function refresh(): void {
    const s = session
    if (!s || !s.active || !drag.value) return
    const target = currentSlot(s)
    let indicatorTop: number | null = null
    if (target && planDrop(target.siblings, s.key, target.slot)) {
      const y = indicatorY(target.boxes, target.slot)
      const wrapper = host.wrapper()
      const scroller = host.scroller()
      if (y !== null && wrapper && scroller) {
        const area = scroller.getBoundingClientRect()
        const clamped = Math.min(Math.max(y, area.top), area.bottom)
        indicatorTop = clamped - wrapper.getBoundingClientRect().top
      }
    }
    drag.value = { ...drag.value, x: s.x, y: s.y, indicatorTop }
  }

  function onUp(e: PointerEvent): void {
    const s = session
    if (!s || e.pointerId !== s.pointerId) return
    if (!s.active) {
      cleanup() // 没动到阈值：这就是一次普通点击，别拦
      return
    }
    s.x = e.clientX
    s.y = e.clientY
    const target = currentSlot(s)
    const key = s.key
    cleanup()
    suppressNextClick()
    if (target && planDrop(target.siblings, key, target.slot)) host.commit(key, target.slot)
  }

  function onKey(e: KeyboardEvent): void {
    if (e.key !== 'Escape' || !session) return
    const wasActive = session.active
    e.stopPropagation()
    cleanup()
    if (wasActive) suppressNextClick()
  }

  function onCancel(): void {
    if (!session) return
    const wasActive = session.active
    cleanup()
    if (wasActive) suppressNextClick()
  }

  function onVisibility(): void {
    if (document.visibilityState === 'hidden') onCancel()
  }

  /** 拖动结束后浏览器会补一个 click（落在松手处的卡上）：吞掉它。同一次事件分发里一定会到，没到就在下一个宏任务摘掉监听。 */
  function suppressNextClick(): void {
    const handler = (ev: Event) => {
      ev.stopPropagation()
      ev.preventDefault()
    }
    window.addEventListener('click', handler, { capture: true, once: true })
    window.setTimeout(() => window.removeEventListener('click', handler, true), 0)
  }

  function cleanup(): void {
    const s = session
    session = null
    if (s?.raf != null) cancelAnimationFrame(s.raf)
    if (s?.active) document.body.style.cursor = bodyCursor
    drag.value = null
    window.removeEventListener('pointermove', onMove, true)
    window.removeEventListener('pointerup', onUp, true)
    window.removeEventListener('pointercancel', onCancel, true)
    window.removeEventListener('keydown', onKey, true)
    window.removeEventListener('blur', onCancel)
    document.removeEventListener('visibilitychange', onVisibility)
  }

  onBeforeUnmount(cleanup)

  return { drag, begin, cancel: onCancel }
}
