<script setup lang="ts">
// 「Cursor SDK → 环境与设置」页上一台主机的卡片（#384 二期）：状态与事实行（垫片 / 官方桥 / 主机上的 Key / 资源）、最近一次「检查更新」的结果、
// 进行中或刚结束的任务（含下载进度）、可点的操作与不能点的原因、缺垫片时的手动安装命令。
//
// 这里只负责展示，并把「点了哪个操作」交给上层（emit action）；请求、轮询、解锁与审计都在 RunSdkSettingsPage 里 / 服务端。
// 所有文案与「能不能点、为什么不能」都由 lib/terminal/sdkBridge.ts 算好（有单元测试），模板里不再做判断；
// 服务端回来的文字原样当文本显示（不渲染成 HTML）。
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { AlertTriangle, Check, ChevronDown, ChevronRight, Copy, Download, Gauge, Loader2, PackagePlus, RefreshCw, RotateCcw, Search } from 'lucide-vue-next'
import { Button } from '@/components/ui/button'
import type { SdkHostView } from '@/api/terminal'
import { copyText } from '@/lib/terminal/clipboard'
import { relativeTime } from '@/lib/terminal/format'
import {
  checkSummary,
  hostActions,
  hostFacts,
  jobView,
  modeNote,
  primaryAction,
  shimInstallCommand,
  stateBadge,
  type ActionId,
  type SdkErrorView,
} from '@/lib/terminal/sdkBridge'
import { FIELD_CLASS, LINK_BTN, TONE_BOX, TONE_TEXT } from './tone'

const props = defineProps<{
  host: SdkHostView
  /** 正在发请求的操作（按钮上转圈、其余按钮停用）；没有就是空串。 */
  busy: ActionId | ''
  /** 最近一次操作的错误（请求没发出去 / 被服务端拒绝）；没有就是 null。 */
  error: SdkErrorView | null
  /** 已保存的自定义镜像名（装 / 更新桥时可以指定从哪个源下载）。 */
  mirrors: readonly string[]
  /** 主机访问这个 Hub 用的地址（手动安装命令用）；没有就是空串。 */
  hubUrl: string
  /** Hub 现在能不能给主机装垫片（有没有可用的对外地址）；设置还没读到时不传。 */
  hubInstallOk?: boolean
}>()
const emit = defineEmits<{ (e: 'action', id: ActionId, opts?: { source?: string }): void }>()

const badge = computed(() => stateBadge(props.host.status.state))
const actions = computed(() => hostActions(props.host, { hubInstallOk: props.hubInstallOk }))
const facts = computed(() => hostFacts(props.host))
const primary = computed(() => primaryAction(props.host))
const job = computed(() => (props.host.job ? jobView(props.host.job) : null))
const check = computed(() => (props.host.check ? checkSummary(props.host.check) : null))
const hazards = computed(() => props.host.status.hazards ?? [])
const approveNote = computed(() => modeNote(props.host.mode))

// 成功的「检查更新」把结果放在「检查更新」那一块里，不再多画一块任务条；其余任务（进行中、失败、安装 / 回退 / 装垫片的结果）都画
const showJob = computed(() => !!job.value && !(job.value.kind === 'check' && job.value.state === 'succeeded'))

// 「N 分钟前」每 15 秒重算一次
const now = ref(Date.now())
let ticker: ReturnType<typeof setInterval> | undefined
let copiedTimer: ReturnType<typeof setTimeout> | undefined
onMounted(() => {
  ticker = setInterval(() => {
    now.value = Date.now()
  }, 15_000)
})
onBeforeUnmount(() => {
  if (ticker) clearInterval(ticker)
  if (copiedTimer) clearTimeout(copiedTimer)
})
const checkedAgo = computed(() => (props.host.status.checked_at ? relativeTime(props.host.status.checked_at, now.value) : ''))
const jobAgo = computed(() => {
  const j = props.host.job
  const at = j?.finished_at || j?.started_at
  return at ? relativeTime(at, now.value) : ''
})

// 按钮的顺序固定：先是最可能要点的（装垫片 / 检查更新 / 安装），回退与重新检测放后面；没有关系的操作不摆出来
const ORDER: ActionId[] = ['shim', 'check', 'install', 'probe', 'rollback', 'refresh']
const ICONS = { refresh: RefreshCw, check: Search, probe: Gauge, install: Download, rollback: RotateCcw, shim: PackagePlus } as const
const visibleActions = computed(() => ORDER.map(id => actions.value[id]).filter(a => a.visible))
// 不能点的原因：很多按钮共用同一个原因（比如「主机不在线」），合并成一份只说一次
const whyNot = computed(() => Array.from(new Set(visibleActions.value.filter(a => !a.enabled && a.why).map(a => a.why))))

// 装 / 更新桥的下载源：默认自动选源；有自定义镜像时可以指定
const source = ref('')
const sourceId = computed(() => `sdk-src-${props.host.machine_code}`)
const sourceOptions = computed(() => [
  { value: '', label: '自动选源' },
  { value: 'github', label: 'GitHub 官方' },
  ...props.mirrors.map(n => ({ value: n, label: `镜像 ${n}` })),
])
watch(
  () => props.mirrors.join('\n'),
  () => {
    if (source.value && source.value !== 'github' && !props.mirrors.includes(source.value)) source.value = ''
  },
)
watch(
  () => props.host.machine_code,
  () => {
    source.value = ''
  },
)

function onAction(id: ActionId) {
  if (props.busy) return
  const a = actions.value[id]
  if (!a.enabled) return
  if (id === 'install' && source.value) emit('action', id, { source: source.value })
  else emit('action', id)
}

// 手动安装：缺垫片 / 垫片太旧、或 Hub 没法替主机装时，给一条可以在主机上粘贴的命令（需要有可用的 Hub 地址）
const manualOpen = ref(false)
const manualWanted = computed(() => {
  const st = props.host.status.state
  return (st === 'no_shim' || st === 'shim_old') && !!props.hubUrl && props.hubInstallOk !== false
})
const manualCommand = computed(() => (manualWanted.value ? shimInstallCommand(props.hubUrl) : ''))
const copied = ref(false)
async function copyManual() {
  if (!manualCommand.value || !(await copyText(manualCommand.value))) return
  copied.value = true
  if (copiedTimer) clearTimeout(copiedTimer)
  copiedTimer = setTimeout(() => {
    copied.value = false
  }, 1500)
}

const probesOpen = ref(false)
</script>

<template>
  <div
    class="space-y-3 rounded-sm border border-border/60 bg-muted/10 px-3 py-3"
    data-testid="sdk-host-card"
    :data-state="host.status.state"
    :data-machine="host.machine_code"
    :data-busy="busy || undefined"
  >
    <!-- 名字、在线、状态徽标、检测时间 -->
    <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
      <span class="min-w-0 max-w-full truncate text-xs font-semibold text-foreground" :title="host.machine_code" data-testid="sdk-host-name">{{ host.name || host.machine_code }}</span>
      <span
        class="rounded-xs border px-1 text-[10px]"
        :class="host.online ? 'border-emerald-500/40 text-emerald-700 dark:text-emerald-400' : 'border-amber-500/50 text-amber-700 dark:text-amber-400'"
        :data-online="host.online ? 'true' : 'false'"
        data-testid="sdk-host-online"
      >{{ host.online ? '在线' : '离线' }}</span>
      <span class="rounded-xs border px-1.5 py-0.5 text-[10px] font-medium" :class="TONE_BOX[badge.tone]" :data-tone="badge.tone" data-testid="sdk-host-badge">{{ badge.label }}</span>
      <span v-if="checkedAgo" class="text-[10px] text-muted-foreground sm:ml-auto" data-testid="sdk-host-checked-at">检测于 {{ checkedAgo }}</span>
    </div>

    <!-- 一句人话 + 建议的下一步 -->
    <div class="space-y-1">
      <p class="text-[11px] leading-relaxed" :class="TONE_TEXT[badge.tone]" data-testid="sdk-host-message">{{ host.status.message }}</p>
      <p v-if="host.status.next" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="sdk-host-next">{{ host.status.next }}</p>
      <p v-if="host.throttled" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="sdk-host-throttled">刚刚才检测过（同一台主机 10 秒内只检测一次），显示的是上一次的结果。</p>
      <p v-if="approveNote" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="sdk-host-approve-note">{{ approveNote }}</p>
    </div>

    <!-- 事实行：垫片 / 官方桥 / 主机上的 Key / 资源 -->
    <dl
      v-if="facts.length"
      class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1.5 rounded-sm border border-border/50 bg-background/50 px-3 py-2 text-[11px] leading-relaxed"
      data-testid="sdk-host-facts"
    >
      <template v-for="f in facts" :key="f.id">
        <dt class="text-muted-foreground">{{ f.label }}</dt>
        <dd class="min-w-0 break-words" :class="TONE_TEXT[f.tone]" :data-tone="f.tone" :data-testid="`sdk-fact-${f.id}`">
          <span>{{ f.value }}</span>
          <span v-if="f.note" class="mt-0.5 block text-muted-foreground">{{ f.note }}</span>
        </dd>
      </template>
    </dl>

    <ul v-if="hazards.length" class="space-y-1" data-testid="sdk-host-hazards">
      <li v-for="hz in hazards" :key="hz.code" class="flex items-start gap-1.5 text-[11px] leading-relaxed text-amber-700 dark:text-amber-400">
        <AlertTriangle class="mt-px size-3.5 shrink-0" aria-hidden="true" />
        <span class="min-w-0">{{ hz.message }}</span>
      </li>
    </ul>

    <!-- 最近一次「检查更新」的结果 -->
    <div v-if="check" class="space-y-1 rounded-sm border px-3 py-2" :class="TONE_BOX[check.tone]" :data-tone="check.tone" data-testid="sdk-host-check-result">
      <p class="text-[11px] font-medium leading-relaxed">{{ check.headline }}</p>
      <ul class="space-y-0.5 text-[11px] leading-relaxed">
        <li v-for="(l, i) in check.lines" :key="i">{{ l }}</li>
      </ul>
      <template v-if="check.probes.length">
        <button
          type="button"
          :class="[LINK_BTN, 'inline-flex items-center gap-0.5 text-current opacity-80']"
          :aria-expanded="probesOpen"
          data-testid="sdk-host-probes-toggle"
          @click="probesOpen = !probesOpen"
        >
          <ChevronDown v-if="probesOpen" class="size-3" aria-hidden="true" /><ChevronRight v-else class="size-3" aria-hidden="true" />下载源测速（{{ check.probes.length }}）
        </button>
        <ul v-if="probesOpen" class="space-y-0.5 text-[11px] leading-relaxed" data-testid="sdk-host-probes">
          <li v-for="p in check.probes" :key="p.source" class="flex flex-wrap gap-x-2" :data-ok="p.ok ? 'true' : 'false'">
            <span class="font-mono">{{ p.source }}</span>
            <span :class="p.ok ? '' : 'opacity-80'">{{ p.ok ? '通' : '不通' }} · {{ p.text }}</span>
          </li>
        </ul>
      </template>
    </div>

    <!-- 任务：进行中（含等批准）或最近一次结束的 -->
    <div
      v-if="job && showJob"
      class="space-y-1.5 rounded-sm border px-3 py-2"
      :class="TONE_BOX[job.tone]"
      role="status"
      :data-state="job.state"
      :data-kind="job.kind"
      data-testid="sdk-host-job"
    >
      <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px] font-medium">
        <Loader2 v-if="job.state === 'running'" class="size-3 animate-spin" aria-hidden="true" />
        <span data-testid="sdk-job-title">{{ job.kindLabel }} · {{ job.stateLabel }}</span>
        <span v-if="job.phase" class="font-normal opacity-80" data-testid="sdk-job-phase">{{ job.phase }}</span>
        <span v-if="jobAgo && !job.active" class="font-normal opacity-70">{{ jobAgo }}</span>
      </div>
      <p class="text-[11px] leading-relaxed" data-testid="sdk-job-message">{{ job.message }}</p>
      <div v-if="job.progress" class="space-y-1" data-testid="sdk-job-progress">
        <div v-if="job.progress.percent !== null" class="h-1.5 overflow-hidden rounded-full bg-background/60" role="progressbar" :aria-valuenow="job.progress.percent" aria-valuemin="0" aria-valuemax="100">
          <div class="h-full rounded-full bg-current opacity-70 transition-all" :style="{ width: `${job.progress.percent}%` }" />
        </div>
        <p class="text-[11px] leading-relaxed opacity-90">{{ job.progress.text }}</p>
      </div>
      <ul v-if="job.results.length" class="space-y-0.5 text-[11px] leading-relaxed" data-testid="sdk-job-results">
        <li v-for="(r, i) in job.results" :key="i">{{ r }}</li>
      </ul>
      <p v-if="job.next" class="text-[11px] leading-relaxed opacity-90" data-testid="sdk-job-next">{{ job.next }}</p>
      <p v-if="job.code" class="font-mono text-[10px] opacity-80" data-testid="sdk-job-code">错误码 {{ job.code }}</p>
    </div>

    <!-- 操作 -->
    <div class="space-y-1.5">
      <div v-if="actions.install.visible && mirrors.length > 0" class="flex flex-wrap items-center gap-2 text-[11px]">
        <label :for="sourceId" class="text-muted-foreground">安装 / 更新桥的下载源</label>
        <select
          :id="sourceId"
          v-model="source"
          :disabled="!!busy"
          :class="[FIELD_CLASS, 'h-7 w-auto min-w-0 max-w-full border-border/80']"
          data-testid="sdk-install-source"
        >
          <option v-for="o in sourceOptions" :key="o.value" :value="o.value">{{ o.label }}</option>
        </select>
      </div>

      <div class="flex flex-wrap items-center gap-2" data-testid="sdk-host-actions">
        <Button
          v-for="a in visibleActions"
          :key="a.id"
          type="button"
          size="sm"
          :variant="a.id === primary ? 'default' : 'outline'"
          class="h-7 gap-1 text-[11px]"
          :disabled="!a.enabled || !!busy"
          :title="a.why || undefined"
          :data-enabled="a.enabled ? 'true' : 'false'"
          :data-busy="busy === a.id ? 'true' : undefined"
          :data-primary="a.id === primary ? 'true' : undefined"
          :data-testid="`sdk-action-${a.id}`"
          @click="onAction(a.id)"
        >
          <Loader2 v-if="busy === a.id" class="size-3 animate-spin" aria-hidden="true" />
          <component :is="ICONS[a.id]" v-else class="size-3" aria-hidden="true" />
          {{ a.label }}
        </Button>
      </div>
      <p v-for="w in whyNot" :key="w" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="sdk-action-why">{{ w }}</p>
    </div>

    <!-- 缺垫片：在主机上手动安装的命令 -->
    <div v-if="manualWanted" class="space-y-1.5" data-testid="sdk-shim-manual">
      <button
        type="button"
        :class="[LINK_BTN, 'inline-flex items-center gap-0.5']"
        :aria-expanded="manualOpen"
        data-testid="sdk-shim-manual-toggle"
        @click="manualOpen = !manualOpen"
      >
        <ChevronDown v-if="manualOpen" class="size-3" aria-hidden="true" /><ChevronRight v-else class="size-3" aria-hidden="true" />也可以在主机上手动安装
      </button>
      <template v-if="manualOpen">
        <p class="text-[11px] leading-relaxed text-muted-foreground">
          在这台主机的终端里粘贴运行：装好垫片，并顺带装官方桥（主机要能访问上面的 Hub 地址与官方下载源）。命令里没有任何密钥。
        </p>
        <div class="relative">
          <pre
            class="overflow-auto whitespace-pre-wrap break-all rounded-sm border border-border/60 bg-background/60 p-2 pr-16 font-mono text-[11px] leading-relaxed text-foreground/90"
            data-testid="sdk-shim-manual-command"
          >{{ manualCommand }}</pre>
          <button
            type="button"
            class="absolute right-1.5 top-1.5 inline-flex h-6 cursor-pointer items-center gap-1 rounded-xs border border-border/70 bg-background px-1.5 text-[10px] text-muted-foreground transition-colors hover:text-foreground"
            data-testid="sdk-shim-manual-copy"
            @click="copyManual"
          >
            <Check v-if="copied" class="size-3" aria-hidden="true" /><Copy v-else class="size-3" aria-hidden="true" />{{ copied ? '已复制' : '复制' }}
          </button>
        </div>
      </template>
    </div>

    <div
      v-if="error"
      class="space-y-0.5 rounded-sm border border-destructive/50 bg-destructive/10 px-3 py-2 text-[11px] leading-relaxed text-destructive"
      role="alert"
      data-testid="sdk-host-error"
    >
      <p>{{ error.message }}</p>
      <p v-if="error.next" class="opacity-90">{{ error.next }}</p>
      <p v-if="error.code" class="font-mono text-[10px] opacity-80">{{ error.code }}</p>
    </div>
  </div>
</template>
