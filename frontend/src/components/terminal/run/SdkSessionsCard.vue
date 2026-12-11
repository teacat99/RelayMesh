<script setup lang="ts">
// 「运行」面板 → Cursor SDK →「环境与设置」页里的「会话」栏（#406）：这台主机上某个工作目录里有哪些 SDK 会话、各个 SDK 预设下次会接着哪个。
//
// 数据来自 Hub 的 GET /terminal/sdk/hosts/:code/sessions：主机上的列表由垫片的 `agents --json` 经 ExecMesh 的闸门只读地查一次
// （缓存一分钟，同一目录十秒内只认一次手动刷新），Hub 再并上它自己记得的会话（SDK 对话记忆与最近的 SDK 运行记录）。
// 本组件只做三件事：展开时读取并在「查询还在进行 / 等批准」时轮询、把结果摆出来、把「刷新」交给 Hub；
// 所有文案与判断在 lib/terminal/sdkSessions.ts（有单元测试），服务端回来的文字原样当文本显示（不渲染成 HTML）。
//
// 「需批准」的主机展开时不会自己发起查询（会在 ExecMesh 里弹批准）：显示「还没有查询」，点「刷新」才发起。
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Check, ChevronDown, ChevronRight, Copy, Loader2, RefreshCw } from 'lucide-vue-next'
import { terminalApi, toApiError, type SdkSessionsView } from '@/api/terminal'
import { copyText } from '@/lib/terminal/clipboard'
import { pollDelayMs, sdkErrorView, type SdkErrorView } from '@/lib/terminal/sdkBridge'
import {
  dirChoices,
  lastUsedText,
  lastUsedTitle,
  presetLine,
  refreshAction,
  sessionBadges,
  sessionName,
  sessionSourceLabel,
  sessionsFooter,
  sessionsNeedPoll,
  sessionsNotice,
  truncatedNote,
} from '@/lib/terminal/sdkSessions'
import { CARD_CLASS, FIELD_CLASS, TONE_BOX, TONE_TEXT } from './tone'

const props = defineProps<{ machineCode: string; workflowId?: string }>()

const open = ref(false)
const view = ref<SdkSessionsView | null>(null)
/** 页面自己有请求在路上（轮询不算）。 */
const busy = ref(false)
/** 请求本身失败（网络、Hub 重启、目录不合法、主机没了）：与「查询在主机上失败」（view.state=failed）不是一回事。 */
const error = ref<SdkErrorView | null>(null)
/** 人选的目录；空 = 让 Hub 挑第一个。 */
const dir = ref('')
/** 这台主机上这个工作流的 SDK 预设用到的全部目录（跟着每次回应更新，换目录时不丢）。 */
const dirs = ref<string[]>([])

const now = ref(Date.now())
let ticker: ReturnType<typeof setInterval> | undefined
let copiedTimer: ReturnType<typeof setTimeout> | undefined
onMounted(() => {
  ticker = setInterval(() => {
    now.value = Date.now()
  }, 15_000)
})

// ---------- 读取与轮询 ----------

let seq = 0
let manual = 0

/** 读一次；只采纳最新一次请求的回应（换了目录 / 又点了刷新之后，迟到的旧回应丢掉）。silent = 轮询：不动「正在读取」的状态与错误提示。 */
async function fetchSessions(refresh: boolean, silent: boolean) {
  const n = ++seq
  if (!silent) {
    manual++
    busy.value = true
    error.value = null
  }
  try {
    const r = await terminalApi.sdkSessions(props.machineCode, { workflow: props.workflowId, dir: dir.value, refresh })
    if (n !== seq) return
    view.value = r.sessions
    error.value = null
    if (r.sessions.dirs?.length) dirs.value = r.sessions.dirs
    if (r.sessions.dir) dir.value = r.sessions.dir
  } catch (e) {
    if (n !== seq) return
    if (!silent) error.value = sdkErrorView(toApiError(e))
    // 轮询里的失败（网络抖动、Hub 重启中）不打断，下一次再试
  } finally {
    if (!silent) {
      manual--
      busy.value = manual > 0
    }
  }
}

const POLL_MAX_MS = 30 * 60_000
let pollTimer: ReturnType<typeof setTimeout> | undefined
let pollGen = 0

function stopPoll() {
  pollGen++
  if (pollTimer) clearTimeout(pollTimer)
  pollTimer = undefined
}

/** 查询还在进行（在主机上跑 / 等批准）时隔几秒读一次，间隔随时间放缓；批准要等多久不一定，半小时后不再追。 */
function startPoll() {
  stopPoll()
  const gen = pollGen
  const t0 = Date.now()
  const tick = async () => {
    pollTimer = undefined
    if (gen !== pollGen) return
    await fetchSessions(false, true)
    if (gen !== pollGen || !sessionsNeedPoll(view.value)) return
    const elapsed = Date.now() - t0
    if (elapsed > POLL_MAX_MS) return
    pollTimer = setTimeout(tick, pollDelayMs(elapsed))
  }
  pollTimer = setTimeout(tick, pollDelayMs(0))
}

/** 人发起（展开 / 刷新 / 换目录）的读取：读完如果查询还在进行就接着轮询。 */
async function query(refresh: boolean) {
  stopPoll()
  await fetchSessions(refresh, false)
  if (open.value && sessionsNeedPoll(view.value)) startPoll()
}

function toggle() {
  open.value = !open.value
  if (open.value) void query(false)
  else stopPoll()
}

function onDirChange(d: string) {
  if (!d || d === dir.value) return
  dir.value = d
  view.value = null // 不让上一个目录的会话挂在新目录的名下
  void query(false)
}

onBeforeUnmount(() => {
  seq++
  stopPoll()
  if (ticker) clearInterval(ticker)
  if (copiedTimer) clearTimeout(copiedTimer)
})

// ---------- 展示 ----------

const notice = computed(() => sessionsNotice(view.value))
const refreshBtn = computed(() => refreshAction(view.value, busy.value))
const dirList = computed(() => dirChoices({ dirs: dirs.value }))
const presets = computed(() => (view.value?.presets ?? []).map(p => presetLine(p, !!view.value?.host_listed)))
const sessions = computed(() => view.value?.sessions ?? [])
const truncated = computed(() => truncatedNote(view.value))
const footer = computed(() => sessionsFooter(view.value, now.value))
/** 列表是不是只来自 Hub 的记录（主机上的列表没取到）。 */
const hubOnly = computed(() => !!view.value && !view.value.host_listed && sessions.value.length > 0)

const copiedId = ref('')
async function copyId(id: string) {
  if (!(await copyText(id))) return
  copiedId.value = id
  if (copiedTimer) clearTimeout(copiedTimer)
  copiedTimer = setTimeout(() => {
    copiedId.value = ''
  }, 1500)
}
</script>

<template>
  <section :class="CARD_CLASS" data-testid="sdk-sessions-section" :data-open="open ? 'true' : 'false'" :data-state="open ? (view?.state ?? 'loading') : 'closed'">
    <div class="flex items-center justify-between gap-2">
      <button
        type="button"
        class="flex min-w-0 cursor-pointer items-center gap-1 text-left text-xs font-semibold text-foreground"
        :aria-expanded="open"
        data-testid="sdk-sessions-toggle"
        @click="toggle"
      >
        <ChevronDown v-if="open" class="size-3.5 shrink-0" aria-hidden="true" /><ChevronRight v-else class="size-3.5 shrink-0" aria-hidden="true" />
        这台主机上的 SDK 会话
      </button>
      <button
        v-if="open"
        type="button"
        class="inline-flex h-7 shrink-0 cursor-pointer items-center gap-1 rounded-sm border border-border/70 px-2 text-[11px] text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:cursor-not-allowed disabled:opacity-60"
        :disabled="!refreshBtn.enabled"
        :title="refreshBtn.title"
        data-testid="sdk-sessions-refresh"
        @click="query(true)"
      >
        <Loader2 v-if="busy" class="size-3 animate-spin" aria-hidden="true" /><RefreshCw v-else class="size-3" aria-hidden="true" />{{ refreshBtn.label }}
      </button>
    </div>

    <p v-if="!open" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="sdk-sessions-hint">
      看这台主机上有哪些 SDK 会话，以及各个 SDK 预设下次会接着哪个（只读；展开时在主机上查一次，一分钟内再看用缓存）。
    </p>

    <template v-else>
      <p v-if="error" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="sdk-sessions-error">
        {{ error.message }}<template v-if="error.next">　{{ error.next }}</template>
      </p>

      <!-- 目录：这个工作流在这台主机上有几个 SDK 预设的工作目录，多于一个时让人选 -->
      <div v-if="dirList.length" class="flex items-center gap-2">
        <label for="sdk-sessions-dir" class="shrink-0 text-[11px] text-muted-foreground">目录</label>
        <select
          id="sdk-sessions-dir"
          :value="dir"
          :class="[FIELD_CLASS, 'h-7 min-w-0 flex-1 border-border/80 font-mono']"
          data-testid="sdk-sessions-dir"
          @change="onDirChange(($event.target as HTMLSelectElement).value)"
        >
          <option v-for="d in dirList" :key="d" :value="d">{{ d }}</option>
        </select>
      </div>
      <p v-else-if="view?.dir" class="min-w-0 truncate text-[11px] text-muted-foreground" :title="view.dir" data-testid="sdk-sessions-dir-text">
        目录 <span class="font-mono text-foreground">{{ view.dir }}</span>
      </p>

      <p v-if="!view && busy" class="flex items-center gap-1.5 text-[11px] text-muted-foreground" role="status" data-testid="sdk-sessions-loading">
        <Loader2 class="size-3 animate-spin" aria-hidden="true" />正在读取…（需要在主机上查询时，最多等二十几秒）
      </p>

      <div
        v-if="notice"
        :class="['space-y-0.5 rounded-sm border px-3 py-2 text-[11px] leading-relaxed', TONE_BOX[notice.tone]]"
        :role="notice.tone === 'bad' ? 'alert' : 'status'"
        data-testid="sdk-sessions-notice"
        :data-state="view?.state"
      >
        <p class="flex items-center gap-1.5 font-medium">
          <Loader2 v-if="notice.spinner" class="size-3 animate-spin" aria-hidden="true" />{{ notice.title }}
        </p>
        <p v-if="notice.detail" data-testid="sdk-sessions-notice-detail">{{ notice.detail }}</p>
        <p v-if="notice.next" data-testid="sdk-sessions-notice-next">下一步：{{ notice.next }}</p>
        <p v-if="notice.code" class="font-mono text-[10px] opacity-80" data-testid="sdk-sessions-notice-code">{{ notice.code }}</p>
      </div>

      <!-- 各个预设下次怎么接 -->
      <div v-if="presets.length" class="space-y-1" data-testid="sdk-sessions-presets">
        <p class="text-[11px] font-medium text-foreground">各个 SDK 预设下次怎么接</p>
        <ul class="space-y-1">
          <li
            v-for="p in presets"
            :key="p.id"
            class="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 rounded-xs border border-border/50 bg-background/60 px-2 py-1 text-[11px] leading-relaxed"
            data-testid="sdk-session-preset"
            :data-preset="p.id"
            :data-conv="p.conv"
          >
            <span class="font-medium text-foreground">{{ p.name }}</span>
            <span class="rounded-xs border border-border/60 px-1 text-[10px] text-muted-foreground">{{ p.modeLabel }}</span>
            <span :class="['min-w-0 break-all', TONE_TEXT[p.tone]]">{{ p.detail }}</span>
          </li>
        </ul>
      </div>

      <!-- 会话列表 -->
      <div v-if="sessions.length" class="space-y-1">
        <p v-if="hubOnly" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="sdk-sessions-hub-only">
          主机上的会话列表还没取到，下面是 Hub 记得的会话。
        </p>
        <p v-if="truncated" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="sdk-sessions-truncated">{{ truncated }}</p>
        <ul class="space-y-1" data-testid="sdk-sessions-list">
          <li
            v-for="it in sessions"
            :key="it.id"
            class="space-y-0.5 rounded-xs border border-border/50 bg-background/60 px-2 py-1.5 text-[11px] leading-relaxed"
            data-testid="sdk-session-row"
            :data-id="it.id"
            :data-source="it.source"
          >
            <div class="flex flex-wrap items-center gap-x-1.5 gap-y-1">
              <span class="min-w-0 max-w-full break-all font-medium text-foreground" data-testid="sdk-session-name">{{ sessionName(it) }}</span>
              <span
                v-for="b in sessionBadges(it)"
                :key="b.key"
                :class="['rounded-xs border px-1 text-[10px]', TONE_BOX[b.tone]]"
                :title="b.title"
                :data-badge="b.key"
              >{{ b.label }}</span>
              <span
                v-if="it.next_for?.length"
                :class="['rounded-xs border px-1 text-[10px]', TONE_BOX.ok]"
                title="按这些预设现在的设置，它们下次运行会接着这个会话"
                data-badge="next"
              >下次接着：{{ it.next_for.join('、') }}</span>
            </div>
            <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-muted-foreground">
              <span class="min-w-0 break-all font-mono text-[10px] select-all" data-testid="sdk-session-id">{{ it.id }}</span>
              <button
                type="button"
                class="inline-flex shrink-0 cursor-pointer items-center gap-0.5 rounded-xs px-1 text-[10px] transition-colors hover:bg-muted hover:text-foreground"
                :aria-label="`复制会话编号 ${it.id}`"
                title="复制会话编号（可以填进预设里的「指定会话」）"
                data-testid="sdk-session-copy"
                @click="copyId(it.id)"
              >
                <Check v-if="copiedId === it.id" class="size-3" aria-hidden="true" /><Copy v-else class="size-3" aria-hidden="true" />{{ copiedId === it.id ? '已复制' : '复制' }}
              </button>
              <span class="ml-auto shrink-0" :title="lastUsedTitle(it)" data-testid="sdk-session-used">{{ lastUsedText(it, now) }}</span>
              <span class="shrink-0 text-[10px]" data-testid="sdk-session-source">{{ sessionSourceLabel(it.source) }}</span>
            </div>
          </li>
        </ul>
      </div>
      <p
        v-else-if="view?.state === 'ok'"
        class="rounded-xs border border-dashed border-border/60 px-3 py-2 text-[11px] leading-relaxed text-muted-foreground"
        data-testid="sdk-sessions-empty"
      >
        这个目录里还没有 SDK 会话（主机上没有，Hub 也没有记录）。
      </p>

      <div v-if="footer.length || view?.run_id" class="space-y-0.5 text-[10px] leading-relaxed text-muted-foreground" data-testid="sdk-sessions-footer">
        <p v-for="line in footer" :key="line">{{ line }}</p>
        <p v-if="view?.run_id">
          原始输出在 ExecMesh 的运行记录里：<span class="font-mono select-all" data-testid="sdk-sessions-run-id">{{ view.run_id }}</span>
        </p>
      </div>
    </template>
  </section>
</template>
