<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { Copy, Loader2, LockKeyhole, RefreshCw, ScrollText, TriangleAlert } from 'lucide-vue-next'
import { Dialog, DialogContent, DialogHeader, DialogTitle, DialogDescription } from '../ui/dialog'
import Button from '../ui/button/Button.vue'
import { useTerminalStore } from '../../stores/terminal'
import { UnlockCancelled, toApiError, type HostLogSource, type HostLogView } from '../../api/terminal'
import { copyText } from '../../lib/terminal/clipboard'
import { hostTitle } from '../../lib/terminal/format'
import {
  LOG_OFF_NOTE,
  LOG_OFF_STEPS,
  LOG_SOURCES,
  deviceLogError,
  logCopyText,
  logLevel,
  logLevelClass,
  logMetaText,
  logSourceHint,
  type DeviceLogError,
} from '../../lib/terminal/deviceLog'

// 一台主机的设备日志（#427 第二增量）：读取 Android App 最近写下的日志（设备日志 / Agent 日志两个来源）。
// 是否允许由设备所有者在手机上的开关决定，Hub 无法替他打开：没开时这里只说明怎么在手机上打开。内容只经过 Hub 的内存，不保存；
// 每次读取都会记入审计。同一台主机 5 秒才能读一次（服务端限频）：被限频时按服务端给的秒数自动重试，最多两次。
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{ code: string }>()
const store = useTerminalStore()

const host = computed(() => store.hosts.find(h => h.machine_code === props.code))

const src = ref<HostLogSource>('device')
const loading = ref(false)
const view = ref<HostLogView | null>(null)
const failure = ref<DeviceLogError | null>(null)
const box = ref<HTMLElement | null>(null)

// 只认最新一次读取的结果：切来源、再点刷新或关掉对话框之后，更早发出的请求回来也不再写界面。
let seq = 0
let autoRetries = 0
let retryTimer: ReturnType<typeof setTimeout> | null = null
const MAX_AUTO_RETRIES = 2

function clearRetry() {
  if (retryTimer) clearTimeout(retryTimer)
  retryTimer = null
}

async function load(auto = false) {
  clearRetry()
  if (!props.code) return
  if (!auto) autoRetries = 0
  const mine = ++seq
  loading.value = true
  failure.value = null
  try {
    const v = await store.readHostLog(props.code, src.value)
    if (mine !== seq) return
    view.value = v
    await nextTick()
    // 最新的一行在底部：读完就停在那里。
    if (box.value) box.value.scrollTop = box.value.scrollHeight
  } catch (e) {
    if (mine !== seq) return
    if (e instanceof UnlockCancelled) {
      // 取消解锁不是故障：什么都没有读。
      failure.value = { kind: 'error', text: '没有验证密码，没有读取。点「重试」再来一次。' }
      return
    }
    const err = toApiError(e)
    const retryAfter = typeof err.data.retry_after === 'number' ? err.data.retry_after : undefined
    const f = deviceLogError(err.code, err.message, retryAfter)
    if (f.kind === 'off') view.value = null // 开关已经关了：不再展示旧内容
    failure.value = f
    if (f.kind === 'wait' && f.retryAfter && autoRetries < MAX_AUTO_RETRIES) {
      autoRetries++
      retryTimer = setTimeout(() => void load(true), f.retryAfter * 1000 + 300)
    }
  } finally {
    if (mine === seq) loading.value = false
  }
}

function pick(s: HostLogSource) {
  if (src.value === s && !failure.value) return
  src.value = s
  view.value = null
  void load()
}

async function copyAll() {
  if (!view.value?.lines.length) return
  if (await copyText(logCopyText(view.value.lines))) toast.success(`已复制 ${view.value.lines.length} 行`)
  else toast.error('复制失败，请手动选中复制')
}

watch(
  open,
  v => {
    if (v) {
      src.value = 'device'
      view.value = null
      failure.value = null
      void load()
    } else {
      seq++ // 让还在路上的请求作废
      clearRetry()
      loading.value = false
    }
  },
  { immediate: true },
)
onBeforeUnmount(() => {
  seq++
  clearRetry()
})

const seg = 'h-8 px-3 text-xs border border-border/70 -ml-px first:ml-0 first:rounded-l-sm last:rounded-r-sm transition-colors'
const segOn = 'bg-primary text-primary-foreground border-primary relative z-10'
const segOff = 'bg-background text-muted-foreground hover:text-foreground hover:bg-muted'

/** 被限频 / 忙时保留上一次读到的内容，只在上方提示；其余失败（含没有允许）替换内容区。 */
const inlineNote = computed(() => (failure.value?.kind === 'wait' && view.value ? failure.value.text : ''))
const blocking = computed(() => (failure.value && !inlineNote.value ? failure.value : null))
</script>

<template>
  <Dialog v-model:open="open">
    <DialogContent class="max-w-3xl rounded-sm p-0 gap-0 max-h-[90vh] flex flex-col" :show-close="true" data-testid="device-log-dialog" :data-src="src">
      <DialogHeader class="px-5 pt-5 pb-3 text-left space-y-1 pr-12">
        <DialogTitle class="text-sm font-bold flex items-center gap-2">
          <ScrollText class="w-4 h-4 text-muted-foreground" />
          <span class="truncate">设备日志<template v-if="host"> · {{ hostTitle(host) }}</template></span>
        </DialogTitle>
        <DialogDescription class="text-xs leading-relaxed text-muted-foreground">
          读取这台手机上 App 最近写下的日志。只读；内容只经过 Hub 的内存，不保存；每次读取都会记入审计（只记谁、来源和行数）。
        </DialogDescription>
      </DialogHeader>

      <div class="px-5 pb-2 flex flex-wrap items-center gap-2">
        <div class="inline-flex" role="tablist" aria-label="日志来源">
          <button
            v-for="s in LOG_SOURCES"
            :key="s.id"
            type="button"
            role="tab"
            :aria-selected="src === s.id"
            :class="[seg, src === s.id ? segOn : segOff]"
            :data-testid="`device-log-tab-${s.id}`"
            @click="pick(s.id)"
          >{{ s.label }}</button>
        </div>
        <span class="flex-1" />
        <Button variant="outline" size="sm" class="h-8 rounded-sm text-xs gap-1.5" :disabled="loading" data-testid="device-log-refresh" @click="load()">
          <Loader2 v-if="loading" class="w-3.5 h-3.5 animate-spin" />
          <RefreshCw v-else class="w-3.5 h-3.5" />{{ failure ? '重试' : '刷新' }}
        </Button>
        <Button variant="outline" size="sm" class="h-8 rounded-sm text-xs gap-1.5" :disabled="!view?.lines.length" data-testid="device-log-copy" @click="copyAll">
          <Copy class="w-3.5 h-3.5" />复制
        </Button>
      </div>
      <p class="px-5 pb-2 text-[11px] text-muted-foreground leading-snug" data-testid="device-log-hint">{{ logSourceHint(src) }}</p>

      <div class="px-5 pb-5 min-h-0 flex-1 flex flex-col gap-1.5">
        <p v-if="inlineNote" class="text-[11px] text-amber-600 dark:text-amber-400" data-testid="device-log-wait">{{ inlineNote }}</p>

        <!-- 设备所有者没有在手机上允许：这里只能说明怎么打开 -->
        <div v-if="blocking?.kind === 'off'" class="rounded-sm border border-amber-500/40 bg-amber-500/5 p-3 text-xs space-y-2" data-testid="device-log-off">
          <p class="font-medium flex items-center gap-1.5"><LockKeyhole class="w-3.5 h-3.5 shrink-0" />{{ blocking.text }}</p>
          <ol class="list-decimal pl-5 space-y-0.5">
            <li v-for="(step, i) in LOG_OFF_STEPS" :key="i">{{ step }}</li>
          </ol>
          <p class="text-muted-foreground leading-relaxed">{{ LOG_OFF_NOTE }}</p>
        </div>
        <div
          v-else-if="blocking"
          class="rounded-sm border border-destructive/40 bg-destructive/5 p-3 text-xs flex gap-2 items-start"
          :data-kind="blocking.kind"
          data-testid="device-log-error"
        >
          <TriangleAlert class="w-3.5 h-3.5 shrink-0 mt-px text-destructive" />
          <span>{{ blocking.text }}</span>
        </div>

        <template v-else-if="view">
          <div
            ref="box"
            class="max-h-[50vh] overflow-auto rounded-sm border border-border/70 bg-muted/30 p-2 font-mono text-[11px] leading-relaxed"
            tabindex="0"
            aria-label="日志内容"
            data-testid="device-log-lines"
          >
            <p v-if="!view.lines.length" class="text-muted-foreground" data-testid="device-log-empty">这个来源现在没有内容。</p>
            <div
              v-for="(l, i) in view.lines"
              :key="i"
              class="whitespace-pre-wrap break-all"
              :class="logLevelClass(logLevel(l))"
              :data-level="logLevel(l) || undefined"
              data-testid="device-log-line"
            >{{ l }}</div>
          </div>
          <p class="text-[11px] text-muted-foreground" data-testid="device-log-meta">{{ logMetaText(view) }}</p>
        </template>

        <p v-else class="py-8 text-center text-xs text-muted-foreground flex items-center justify-center gap-2" data-testid="device-log-loading">
          <Loader2 class="w-3.5 h-3.5 animate-spin" />正在读取…
        </p>
      </div>
    </DialogContent>
  </Dialog>
</template>
