<script setup lang="ts">
// 滑动确认（#275）：重点通知卡上「向右滑动，确认已收到」的滑块。
//
// 为什么是滑块而不是按钮：重点通知是为了不被海量进度淹没，一次随手的点按不该算「看过了」——
// 滑到 90% 以上才算确认，一次点按（位移 0）、轻微抖动、向左拖都不会触发；松手没到位就弹回起点。
// 数值判断全在 lib/slideConfirm.ts（有单测），这里只接指针事件与画面。
//
// 形状（用户 #2595）：滑块是方块，轨道与「已滑过的部分」是小圆角矩形，不用圆形 / 胶囊——项目里的按钮、卡片、徽标都是小圆角矩形。
// 滑块的圆角（rounded-sm 4px）比轨道（rounded-md 6px）小一圈，嵌在轨道里是同心的；轨道高度按「滑块 + 上下各留 2px + 上下边框各 1px」
// 算（桌面 42、触屏 50），滑块上下居中、与左边留的空一样宽（原先的 40 / 48 漏算了边框，滑块的下沿是贴着轨道边框的）。
//
// 交互：
//   - 鼠标 / 触屏 / 触控笔都走 Pointer Events（setPointerCapture，拖出滑块也跟手）；触屏上滑块自己 touch-action: pan-y，
//     竖着划仍然是滚动页面，只有横向的拖动才归滑块；
//   - 键盘不必「滑」：焦点在滑块上按 Enter / 空格 / 向右方向键直接确认，Esc / 向左方向键 / Home 放回起点（role="slider"，读屏能读到）；
//   - 偏好减少动画时没有回弹与进度过渡（motion-reduce）；触屏（pointer-coarse）滑块与轨道更大。
// 组件只负责「用户表达了确认」：发出 confirm 之后由父组件去调接口；父组件传 busy（请求在途，滑块停在终点并转圈）
// 与 error（失败原因：滑块自动复位、显示红字，可以再滑一次）。确认成功后卡片换成「已确认」，这个组件随之卸载。
import { computed, onMounted, ref, useId, watch } from 'vue'
import { ChevronsRight, Loader2 } from 'lucide-vue-next'
import { clampSlideOffset, slideKeyAction, slideMaxOffset, slideProgress, slideReached } from '../../../lib/slideConfirm'

const props = withDefaults(defineProps<{
  /** 确认请求在途：滑块停在终点并转圈，不再响应操作。 */
  busy?: boolean
  /** 上一次确认失败的原因（非空时滑块复位并显示红字）。 */
  error?: string
  /** 轨道上的提示文字。 */
  label?: string
}>(), { busy: false, error: '', label: '向右滑动，确认已收到' })

const emit = defineEmits<{ (e: 'confirm'): void }>()

/** 轨道里滑块四周留的空（px）：左、上、下各这么多，与下面模板里的 left-0.5 / top-0.5 一致；右端的终点也留这么多（见 slideMaxOffset）。 */
const TRACK_PAD = 2

const track = ref<HTMLElement | null>(null)
const thumb = ref<HTMLElement | null>(null)
// 同一页可能有好几张重点通知卡：读屏提示用每个实例自己的 id，不能写死
const hintId = useId()
const offset = ref(0)
const max = ref(0)
/** 滑块实测宽度（px）：「已滑过的部分」的宽度 = 位移 + 滑块宽 + 内边距；量出来之前用 36（size-9）。 */
const thumbWidth = ref(36)
const dragging = ref(false)
/** 已经确认过（滑到了头 / 键盘确认）：滑块停在终点，直到父组件报错复位。 */
const armed = ref(false)
let startX = 0
let pointerId = -1

const progress = computed(() => slideProgress(offset.value, max.value))
const stateLabel = computed(() => (props.busy ? '正在确认…' : armed.value ? '已滑到位' : props.label))

function measure() {
  const t = track.value
  const h = thumb.value
  if (!t || !h) return
  thumbWidth.value = h.offsetWidth || thumbWidth.value
  max.value = slideMaxOffset(t.clientWidth, h.offsetWidth, TRACK_PAD)
}

onMounted(measure)

function complete() {
  armed.value = true
  offset.value = max.value
  emit('confirm')
}

function reset() {
  armed.value = false
  offset.value = 0
}

function onPointerDown(e: PointerEvent) {
  if (props.busy || armed.value) return
  if (e.pointerType === 'mouse' && e.button !== 0) return
  measure()
  startX = e.clientX - offset.value
  pointerId = e.pointerId
  dragging.value = true
  try {
    thumb.value?.setPointerCapture(e.pointerId)
  } catch {
    // 个别环境不支持捕获：拖出滑块范围时退化为不再跟手，松手判断不受影响
  }
}

function onPointerMove(e: PointerEvent) {
  if (!dragging.value || e.pointerId !== pointerId) return
  offset.value = clampSlideOffset(e.clientX - startX, max.value)
}

function finishDrag(e: PointerEvent, cancelled: boolean) {
  if (!dragging.value || e.pointerId !== pointerId) return
  dragging.value = false
  try {
    thumb.value?.releasePointerCapture(e.pointerId)
  } catch {
    // 没有捕获就没有可释放的
  }
  if (!cancelled && slideReached(offset.value, max.value)) complete()
  else offset.value = 0 // 没到位 / 被系统打断（比如竖着划成了滚动）：弹回起点
}

function onKeydown(e: KeyboardEvent) {
  const action = slideKeyAction(e.key)
  if (!action) return
  e.preventDefault()
  if (props.busy || armed.value) return
  if (action === 'confirm') {
    measure()
    complete()
  } else {
    reset()
  }
}

// 父组件报告确认失败：复位，允许再滑一次
watch(() => props.error, v => {
  if (v) reset()
})
</script>

<template>
  <div class="mt-2.5" data-testid="key-notice-slide">
    <div
      ref="track"
      class="relative flex h-[42px] select-none items-center justify-center overflow-hidden rounded-md border border-[color:color-mix(in_srgb,var(--card-tone)_45%,transparent)] bg-[color:color-mix(in_srgb,var(--card-tone)_9%,transparent)] pointer-coarse:h-[50px]"
      :class="busy ? 'opacity-80' : ''"
      data-testid="key-notice-track"
    >
      <!-- 已滑过的部分：跟着滑块走，松手回弹时一起收回 -->
      <div
        class="pointer-events-none absolute inset-y-0 left-0 rounded-md bg-[color:color-mix(in_srgb,var(--card-tone)_24%,transparent)]"
        :class="dragging ? '' : 'transition-[width] duration-200 motion-reduce:transition-none'"
        :style="{ width: `${offset + thumbWidth + TRACK_PAD}px` }"
        aria-hidden="true"
      />
      <!-- 提示文字：滑得越远越淡，不遮住滑块 -->
      <span
        class="pointer-events-none relative z-10 pl-8 text-[11px] font-medium text-foreground/70 pointer-coarse:pl-10 pointer-coarse:text-xs"
        :style="{ opacity: String(Math.max(0, 1 - progress * 1.4)) }"
        data-testid="key-notice-label"
      >{{ stateLabel }}</span>
      <div
        ref="thumb"
        role="slider"
        tabindex="0"
        aria-orientation="horizontal"
        aria-label="滑动确认已收到"
        :aria-describedby="hintId"
        :aria-valuemin="0"
        :aria-valuemax="100"
        :aria-valuenow="Math.round(progress * 100)"
        :aria-valuetext="armed ? '已确认' : '未确认'"
        :aria-busy="busy"
        class="absolute left-0.5 top-0.5 z-20 grid size-9 cursor-grab touch-pan-y place-items-center rounded-sm bg-[color:var(--card-tone)] text-card shadow-md outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 active:cursor-grabbing pointer-coarse:size-11"
        :class="dragging ? '' : 'transition-transform duration-200 motion-reduce:transition-none'"
        :style="{ transform: `translateX(${offset}px)` }"
        data-testid="key-notice-thumb"
        @pointerdown="onPointerDown"
        @pointermove="onPointerMove"
        @pointerup="finishDrag($event, false)"
        @pointercancel="finishDrag($event, true)"
        @keydown="onKeydown"
      >
        <Loader2 v-if="busy" class="size-4 animate-spin motion-reduce:animate-none pointer-coarse:size-5" aria-hidden="true" />
        <ChevronsRight v-else class="size-4 pointer-coarse:size-5" aria-hidden="true" />
      </div>
    </div>
    <span :id="hintId" class="sr-only">向右滑动滑块，或按 Enter、向右方向键，确认已收到这条重点通知；确认是静默的，不会打断智能体，它下一次调用工具时才会读到。</span>
    <p v-if="error" class="mt-1 text-[11px] text-destructive" role="alert" data-testid="key-notice-error">{{ error }}</p>
  </div>
</template>
