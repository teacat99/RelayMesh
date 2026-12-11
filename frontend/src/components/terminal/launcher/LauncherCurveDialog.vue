<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ChartLine, Loader2, RefreshCw } from 'lucide-vue-next'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '../../ui/dialog'
import Button from '../../ui/button/Button.vue'
import { terminalApi, toApiError, type CurveViewId, type LauncherCurve, type TerminalLauncher } from '../../../api/terminal'
import {
  CURVE_DEFAULT_VIEW,
  CURVE_REFRESH_MS,
  CURVE_VIEWS,
  buildCharts,
  curveIntro,
  emptyText,
  fmtClock,
  gapNote,
  hoverText,
  limitNote,
  pointAt,
  retentionNote,
  sortedPoints,
  summaryRows,
  xOf,
  type Chart,
  type ChartBox,
  type ChartId,
} from '../../../lib/terminal/launcherCurve'

/**
 * 预设的资源占用曲线：SDK 预设（#401）是桥进程组，开了「记录资源占用」的 CLI 预设（#407）是运行进程树；内存（峰值 / 平均）、进程数、CPU，可切近 3 小时 / 24 小时 / 7 日三个视图。
 * 数据由垫片（SDK）或主机守护进程（CLI）每隔几秒采样、Hub 按分钟存 7 天（超过的丢弃，随预设删除）；这里只读，不需要解锁。
 * 内存上限画成一条红色虚线；竖虚线是「新的一次运行开始」（续跑、重启、再次运行）；中间没取回的数据曲线会断开，不连过去。
 * 没有第三方图表库：SVG 手写，坐标与刻度的计算在 lib/terminal/launcherCurve.ts（有单测）。
 */
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{ launcher: TerminalLauncher | null }>()

const view = ref<CurveViewId>(CURVE_DEFAULT_VIEW)
const curve = ref<LauncherCurve | null>(null)
const loading = ref(false)
const error = ref('')
const loadedAt = ref(0)
/** 悬停 / 按住的点（已按时间排好序的下标），-1 = 没有。 */
const hover = ref(-1)

// ---------- 读取 ----------
let seq = 0
async function load(spinner: boolean) {
  const l = props.launcher
  if (!l || !open.value) return
  const my = ++seq
  if (spinner) loading.value = true
  try {
    const c = await terminalApi.launcherCurve(l.id, view.value)
    if (my !== seq) return
    curve.value = c
    error.value = ''
    loadedAt.value = Date.now()
  } catch (e) {
    if (my !== seq) return
    const err = toApiError(e)
    error.value = err.status === 404 ? (err.code === 'launcher_not_found' ? '这个预设已经不存在了。' : '这台 Hub 的版本还没有资源曲线。') : err.message || '读取失败'
  } finally {
    if (my === seq) loading.value = false
  }
}

let timer: ReturnType<typeof setInterval> | undefined
function stopTimer() {
  if (timer) clearInterval(timer)
  timer = undefined
}
function startTimer() {
  stopTimer()
  timer = setInterval(() => {
    if (!document.hidden) void load(false)
  }, CURVE_REFRESH_MS)
}

watch(
  () => [open.value, props.launcher?.id] as const,
  ([isOpen, id]) => {
    stopTimer()
    seq++
    hover.value = -1
    if (!isOpen || !id) return
    view.value = CURVE_DEFAULT_VIEW
    curve.value = null
    error.value = ''
    void load(true)
    startTimer()
  },
  { immediate: true },
)
onBeforeUnmount(() => {
  stopTimer()
  seq++
})

function setView(v: CurveViewId) {
  if (view.value === v) return
  view.value = v
  curve.value = null
  hover.value = -1
  error.value = ''
  void load(true)
}

// ---------- 图的尺寸 ----------
const wrap = ref<HTMLElement | null>(null)
const width = ref(560)
let ro: ResizeObserver | null = null
watch(
  wrap,
  el => {
    ro?.disconnect()
    ro = null
    if (!el) return
    width.value = Math.round(el.clientWidth) || width.value
    if (typeof ResizeObserver === 'undefined') return
    ro = new ResizeObserver(() => {
      const w = Math.round(el.clientWidth)
      if (w > 0 && w !== width.value) width.value = w
    })
    ro.observe(el)
  },
  { flush: 'post' },
)
onBeforeUnmount(() => ro?.disconnect())

const boxes = computed<Record<ChartId, ChartBox>>(() => {
  const w = Math.max(240, width.value)
  return {
    mem: { w, h: 190, left: 50, right: 12, top: 10, bottom: 22 },
    procs: { w, h: 86, left: 50, right: 12, top: 8, bottom: 20 },
    cpu: { w, h: 86, left: 50, right: 12, top: 8, bottom: 20 },
  }
})
const charts = computed<Chart[]>(() => (curve.value ? buildCharts(curve.value, boxes.value) : []))
const CHART_TITLE: Record<ChartId, string> = {
  mem: '内存（实线 = 峰值，细线 = 平均，色带 = 两者之间）',
  procs: '进程数（峰值）',
  cpu: 'CPU（一个核满载 = 100%；实线 = 峰值，细线 = 平均）',
}

// ---------- 摘要与说明 ----------
const hasData = computed(() => !!curve.value && curve.value.points.length > 0)
const rows = computed(() => (curve.value ? summaryRows(curve.value) : []))
/** 峰值与内存上限的关系：normal / warn / bad（给 e2e 与样式用）。 */
const level = computed(() => rows.value.find(r => r.tone !== 'normal')?.tone ?? 'normal')
const limitText = computed(() => (curve.value && hasData.value ? limitNote(curve.value) : ''))
const gapText = computed(() => (curve.value ? gapNote(curve.value) : ''))
const runCount = computed(() => charts.value[0]?.runs.length ?? 0)
const hasLimitLine = computed(() => !!charts.value[0]?.ref)
const updatedText = computed(() => (loadedAt.value ? `更新于 ${fmtClock(loadedAt.value)}` : ''))
const title = computed(() => props.launcher?.name || props.launcher?.id || '')
/** 这条预设的引擎：决定标题下那句话和「没有数据」的原因怎么说（CLI 预设靠主机守护进程采样）。 */
const engine = computed<'sdk' | 'cli'>(() => (props.launcher?.run?.engine === 'sdk' ? 'sdk' : 'cli'))

// ---------- 悬停 / 按住 ----------
const sorted = computed(() => sortedPoints(curve.value?.points))
const hoverPoint = computed(() => (hover.value >= 0 ? (sorted.value[hover.value] ?? null) : null))
const hoverInfo = computed(() => (curve.value && hoverPoint.value ? hoverText(hoverPoint.value, curve.value) : null))

function onMove(e: PointerEvent, ch: Chart) {
  const c = curve.value
  const el = e.currentTarget as Element | null
  if (!c || !el) return
  const r = el.getBoundingClientRect()
  const px = (e.clientX - r.left) * (ch.box.w / Math.max(1, r.width))
  hover.value = pointAt(c, ch.box, px)
}
/** 鼠标移出就收起数值；触屏 / 笔抬起手指也会触发 leave，但那时数值要留着给人看，下一次按下或刷新再换。 */
function onLeave(e: PointerEvent) {
  if (e.pointerType === 'mouse') hover.value = -1
}
watch(curve, () => (hover.value = -1))
function hoverX(ch: Chart): number {
  const c = curve.value
  const p = hoverPoint.value
  return c && p ? xOf(ch.box, c.from, c.to, p.t) : 0
}
const TONE: Record<'normal' | 'warn' | 'bad', string> = {
  normal: 'text-foreground/90',
  warn: 'text-amber-600 dark:text-amber-400',
  bad: 'text-destructive',
}
</script>

<template>
  <Dialog v-model:open="open">
    <DialogContent
      class="max-h-[90vh] max-w-2xl gap-0 overflow-y-auto rounded-sm p-0"
      :show-close="true"
      data-testid="curve-dialog"
      :data-view="view"
      :data-loading="loading ? 'true' : undefined"
    >
      <DialogHeader class="space-y-1 border-b border-border/60 px-4 py-3 pr-10 text-left">
        <DialogTitle class="flex min-w-0 items-center gap-2 text-sm font-medium">
          <ChartLine class="size-4 shrink-0 text-primary" aria-hidden="true" />
          <span class="shrink-0">资源占用曲线</span>
          <span class="min-w-0 truncate font-normal text-muted-foreground" :title="title" data-testid="curve-title">{{ title }}</span>
        </DialogTitle>
        <DialogDescription class="text-xs leading-relaxed" data-testid="curve-intro" :data-engine="engine">
          {{ curveIntro(engine) }}
        </DialogDescription>
      </DialogHeader>

      <div class="space-y-3 px-4 py-3">
        <div class="flex flex-wrap items-center gap-2">
          <div class="inline-flex rounded-md border border-border/70 p-0.5" role="group" aria-label="时间范围">
            <button
              v-for="v in CURVE_VIEWS"
              :key="v.id"
              type="button"
              class="cursor-pointer rounded-[5px] px-2.5 py-1 text-xs transition-colors"
              :class="view === v.id ? 'bg-primary text-primary-foreground' : 'text-muted-foreground hover:bg-muted hover:text-foreground'"
              :aria-pressed="view === v.id"
              :title="v.step"
              :data-testid="`curve-view-${v.id}`"
              @click="setView(v.id)"
            >{{ v.label }}</button>
          </div>
          <Button type="button" variant="ghost" size="icon" class="size-7" aria-label="刷新" title="刷新" :disabled="loading" data-testid="curve-refresh" @click="load(true)">
            <RefreshCw class="size-3.5" :class="loading ? 'animate-spin' : ''" />
          </Button>
          <span v-if="updatedText" class="text-[11px] text-muted-foreground" data-testid="curve-updated">{{ updatedText }}</span>
        </div>

        <div ref="wrap" class="min-w-0 space-y-3" data-testid="curve-body">
          <p v-if="loading && !curve" class="flex items-center gap-1.5 text-xs text-muted-foreground" data-testid="curve-loading">
            <Loader2 class="size-3.5 animate-spin" />正在读取…
          </p>
          <div v-else-if="error && !curve" class="space-y-2" data-testid="curve-error">
            <p class="text-xs text-destructive">{{ error }}</p>
            <Button type="button" variant="outline" size="sm" class="h-7 text-xs" @click="load(true)">重试</Button>
          </div>
          <p v-else-if="curve && !hasData" class="rounded-md border border-dashed border-border/70 px-3 py-4 text-xs leading-relaxed text-muted-foreground" data-testid="curve-empty">
            {{ emptyText(curve.view, engine) }}
          </p>

          <template v-if="curve && hasData">
            <ul class="space-y-0.5 text-xs" data-testid="curve-summary" :data-level="level">
              <li v-for="(row, i) in rows" :key="i" :class="TONE[row.tone]">{{ row.text }}</li>
            </ul>

            <section v-for="ch in charts" :key="ch.id" class="space-y-1" :data-testid="`curve-section-${ch.id}`">
              <h3 class="text-[11px] font-medium text-muted-foreground">{{ CHART_TITLE[ch.id] }}</h3>
              <svg
                :viewBox="`0 0 ${ch.box.w} ${ch.box.h}`"
                :width="ch.box.w"
                :height="ch.box.h"
                class="block max-w-full touch-pan-y select-none"
                role="img"
                :aria-label="CHART_TITLE[ch.id]"
                :data-testid="`curve-chart-${ch.id}`"
                :data-points="curve.points.length"
                :data-segments="ch.top.lines.length + ch.top.dots.length"
                :data-step-min="curve.step_min"
                @pointermove="onMove($event, ch)"
                @pointerdown="onMove($event, ch)"
                @pointerleave="onLeave($event)"
              >
                <g v-for="t in ch.yTicks" :key="`y${t.v}`">
                  <line :x1="ch.box.left" :x2="ch.box.w - ch.box.right" :y1="t.y" :y2="t.y" class="stroke-border" stroke-width="1" />
                  <text :x="ch.box.left - 6" :y="t.y" text-anchor="end" dominant-baseline="middle" font-size="10" class="fill-muted-foreground">{{ t.label }}</text>
                </g>
                <text v-for="k in ch.xTicks" :key="`x${k.t}`" :x="k.x" :y="ch.box.h - 6" text-anchor="middle" font-size="10" class="fill-muted-foreground">{{ k.label }}</text>

                <line
                  v-for="r in ch.runs"
                  :key="`r${r.t}`"
                  :x1="r.x"
                  :x2="r.x"
                  :y1="ch.box.top"
                  :y2="ch.box.h - ch.box.bottom"
                  class="stroke-muted-foreground/70"
                  stroke-width="1"
                  stroke-dasharray="3 3"
                  data-testid="curve-run-line"
                ><title>新的一次运行从这里开始（{{ r.runId }}）</title></line>

                <path v-for="(d, i) in ch.band" :key="`b${i}`" :d="d" class="fill-primary/15" stroke="none" />
                <path v-for="(d, i) in ch.mid?.lines ?? []" :key="`m${i}`" :d="d" fill="none" class="stroke-muted-foreground" stroke-width="1" stroke-linejoin="round" />
                <circle v-for="(d, i) in ch.mid?.dots ?? []" :key="`md${i}`" :cx="d.x" :cy="d.y" r="1.5" class="fill-muted-foreground" />
                <path v-for="(d, i) in ch.top.lines" :key="`t${i}`" :d="d" fill="none" class="stroke-primary" stroke-width="1.6" stroke-linejoin="round" stroke-linecap="round" />
                <circle v-for="(d, i) in ch.top.dots" :key="`td${i}`" :cx="d.x" :cy="d.y" r="2" class="fill-primary" />

                <g v-if="ch.ref" data-testid="curve-limit-line" :data-limit-mb="ch.ref.v">
                  <line :x1="ch.box.left" :x2="ch.box.w - ch.box.right" :y1="ch.ref.y" :y2="ch.ref.y" class="stroke-destructive" stroke-width="1.2" stroke-dasharray="6 4" />
                  <text :x="ch.box.w - ch.box.right - 2" :y="ch.ref.y - 3" text-anchor="end" font-size="10" class="fill-destructive">{{ ch.ref.label }}</text>
                </g>

                <line
                  v-if="hoverPoint"
                  :x1="hoverX(ch)"
                  :x2="hoverX(ch)"
                  :y1="ch.box.top"
                  :y2="ch.box.h - ch.box.bottom"
                  class="stroke-foreground/50"
                  stroke-width="1"
                  data-testid="curve-crosshair"
                />
              </svg>
            </section>

            <div class="min-h-[2.75rem] rounded-md bg-muted/40 px-2.5 py-1.5 text-[11px] leading-relaxed" data-testid="curve-hover" :data-active="hoverInfo ? 'true' : undefined">
              <template v-if="hoverInfo">
                <p class="font-medium text-foreground">{{ hoverInfo.head }}</p>
                <p v-for="(line, i) in hoverInfo.body" :key="i" class="text-foreground/80">{{ line }}</p>
              </template>
              <p v-else class="text-muted-foreground">把鼠标移到曲线上（手机上按住拖动）看每个点的数值。</p>
            </div>

            <ul class="flex flex-wrap gap-x-3 gap-y-1 text-[11px] text-muted-foreground" data-testid="curve-legend">
              <li class="inline-flex items-center gap-1"><span class="inline-block h-0.5 w-4 rounded bg-primary" aria-hidden="true" />峰值</li>
              <li class="inline-flex items-center gap-1"><span class="inline-block h-px w-4 bg-muted-foreground" aria-hidden="true" />平均</li>
              <li v-if="hasLimitLine" class="inline-flex items-center gap-1"><span class="inline-block w-4 border-t border-dashed border-destructive" aria-hidden="true" />桥内存上限</li>
              <li v-if="runCount" class="inline-flex items-center gap-1" data-testid="curve-legend-runs"><span class="inline-block h-3 border-l border-dashed border-muted-foreground" aria-hidden="true" />新的一次运行（{{ runCount }} 处）</li>
            </ul>
          </template>

          <p v-if="limitText" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="curve-note-limit">{{ limitText }}</p>
          <p v-if="gapText" class="text-[11px] leading-relaxed text-amber-600 dark:text-amber-400" data-testid="curve-note-gap">{{ gapText }}</p>
          <p v-if="error && curve" class="text-[11px] leading-relaxed text-destructive" data-testid="curve-refresh-error">刷新失败：{{ error }}（先显示上一次读到的）</p>
          <p class="text-[11px] leading-relaxed text-muted-foreground" data-testid="curve-retention">{{ retentionNote(curve) }}</p>
        </div>
      </div>
    </DialogContent>
  </Dialog>
</template>
