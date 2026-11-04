<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { AlertTriangle, CheckSquare, ChevronDown, ChevronRight, Database, Layers, Loader2, Pause, Play, RefreshCw, RotateCcw, ShieldCheck, Square, Trash2 } from 'lucide-vue-next'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '../ui/dialog'
import Button from '../ui/button/Button.vue'
import type { SearchKind } from '@/api/search'
import { searchSemanticApi, semanticErrorMessage, type SemanticIncomplete, type SemanticProjectStatus, type SemanticStatus } from '@/api/searchSemantic'
import {
  KIND_HINT,
  KIND_LABEL,
  KIND_ORDER,
  STATE_TONE_CLASS,
  clearConfirmLines,
  coveragePercent,
  describeState,
  enableBlocker,
  enableConfirmLines,
  formatBytes,
  formatTokens,
  incompleteCount,
  incompleteMoreNote,
  incompleteProjects,
  incompleteReasonText,
  incompleteSummary,
  isBusyState,
  mergeStatus,
  normalizeKinds,
  planScopeChange,
  projectLine,
  rebuildConfirmLines,
  scopeConfirmLines,
  scopeDirty,
  toggleKind,
  toggleProject,
  totalEstTokens,
  type ConfirmLine,
  type ScopeDraft
} from '@/lib/searchSemanticRun'
import { costSuffix, type PriceSetting } from '@/lib/searchSemanticCost'

// 可选语义检索的「运行」部分（#266 第 2 步 · 2b）：总开关、勾选范围（项目 × 内容类型）、后台嵌入的进度与存储、暂停 / 重建 / 清除。
// 任何会让内容离开本机的改动（打开总开关、新增项目或类型）都先弹确认：写清发什么、发到哪台主机、预计最多花多少 token；
// 取消勾选会立即删除对应的向量，同样先确认。状态只在这个页面打开且可见时轮询（后台没在嵌入时更慢），页面一关就停。

const props = defineProps<{
  /** 已保存密钥的状态（view.key.state）与是否有密钥：决定能不能打开总开关。 */
  keyState: string
  hasKey: boolean
  /** 已保存的向量维度；0 时无法确定向量库签名，不能打开。 */
  dimensions: number
  /** 嵌入服务的主机（密钥绑定的主机或服务地址里的主机），写进确认弹窗。 */
  host: string
  /** 每日 token 上限（0 = 不限）与今天还剩多少（null = 不限）。 */
  cap: number
  remainingToday: number | null
  /** 已保存的单价（没设置为 null）：有就在 token 估算旁边补一句估算费用，只是展示，不影响额度与外呼。 */
  price: PriceSetting | null
  /** 配置或密钥有改动时变化的指纹：变了就重新读一次状态。 */
  stamp: string
}>()

const emit = defineEmits<{
  /** 后台正在嵌入、用量在变：请父组件刷新用量（父组件自己节流）。 */
  (e: 'activity'): void
}>()

type Busy = '' | 'enable' | 'scope' | 'pause' | 'resume' | 'rescan' | 'rebuild' | 'clear'

const status = ref<SemanticStatus | null>(null)
const loading = ref(true)
const loadError = ref('')
const busy = ref<Busy>('')
const actionError = ref('')

// ---- 范围草稿：勾选只是草稿，点「应用范围」并确认之后才生效 ----
const draft = reactive<{ kinds: SearchKind[]; projectIds: number[] }>({ kinds: [], projectIds: [] })
let synced = ''
const scopeKey = (d: ScopeDraft) => `${[...d.kinds].sort().join(',')}|${[...d.projectIds].sort((a, b) => a - b).join(',')}`

const saved = computed<ScopeDraft>(() => ({
  kinds: normalizeKinds(status.value?.kinds ?? []),
  projectIds: [...(status.value?.project_ids ?? [])].sort((a, b) => a - b)
}))
const draftScope = computed<ScopeDraft>(() => ({ kinds: draft.kinds, projectIds: draft.projectIds }))
const dirty = computed(() => scopeDirty(saved.value, draftScope.value))

function syncDraft() {
  draft.kinds = [...saved.value.kinds]
  draft.projectIds = [...saved.value.projectIds]
  synced = scopeKey(saved.value)
}

// 服务端的范围变了（别处改的，或自己应用之后）：草稿没被动过就跟着走；用户正在编辑就不打断。
watch(
  () => scopeKey(saved.value),
  () => {
    if (scopeKey(draftScope.value) === synced) syncDraft()
  }
)

// ---- 读状态与轮询 ----
let epoch = 0 // 每次改动操作前后加一：改动之前发出的轮询，响应回来时已经过时，丢弃
let inflight = false
let wantDetail = false
let detailAt = 0
let destroyed = false
let timer: ReturnType<typeof setTimeout> | null = null

async function refresh(detail: boolean) {
  if (detail) wantDetail = true
  if (inflight) return
  inflight = true
  try {
    do {
      const d = wantDetail
      wantDetail = false
      const mine = epoch
      const st = await searchSemanticApi.status(d)
      if (destroyed || mine !== epoch) continue
      status.value = d ? st : mergeStatus(status.value, st)
      if (d) detailAt = Date.now()
      loadError.value = ''
      if (!synced && status.value) syncDraft()
    } while (wantDetail && !destroyed)
  } catch (e) {
    if (!status.value) loadError.value = semanticErrorMessage(e, '读取语义检索状态失败')
  } finally {
    inflight = false
    loading.value = false
  }
}

function applyStatus(st: SemanticStatus) {
  status.value = mergeStatus(status.value, st)
  loadError.value = ''
  if (!synced) syncDraft()
  // 范围 / 重建 / 清除会改变各项目的覆盖率：补读一次详情
  void refresh(true)
}

const busyNow = computed(() => !!status.value && isBusyState(status.value.state))

function schedule() {
  if (destroyed) return
  timer = setTimeout(
    async () => {
      timer = null
      if (!document.hidden && !busy.value && !confirm.value) {
        await refresh(Date.now() - detailAt > (busyNow.value ? 15_000 : 60_000))
        if (busyNow.value) emit('activity')
      }
      schedule()
    },
    busyNow.value ? 4000 : 10_000
  )
}

function onVisible() {
  if (!document.hidden && !busy.value) void refresh(Date.now() - detailAt > 15_000)
}

onMounted(async () => {
  await refresh(true)
  schedule()
  document.addEventListener('visibilitychange', onVisible)
})
onBeforeUnmount(() => {
  destroyed = true
  if (timer) clearTimeout(timer)
  if (incTimer) clearTimeout(incTimer)
  document.removeEventListener('visibilitychange', onVisible)
})

watch(
  () => props.stamp,
  () => void refresh(true)
)

// ---- 展示用的派生值 ----
const desc = computed(() => (status.value ? describeState(status.value) : null))
const projects = computed(() => status.value?.projects ?? [])
const shownProjects = computed(() => projects.value.filter(p => !p.archived || p.enabled || draft.projectIds.includes(p.id)))
const blocker = computed(() => enableBlocker({ keyState: props.keyState, hasKey: props.hasKey, dimensions: props.dimensions }))
const enabled = computed(() => !!status.value?.enabled)
const pct = computed(() => (status.value ? coveragePercent(status.value.covered, status.value.eligible) : null))
const ctx = computed(() => ({ host: props.host, cap: props.cap, remainingToday: props.remainingToday, price: props.price }))
const canResume = computed(() => !!status.value && (status.value.paused || status.value.state === 'attention'))
const canPause = computed(() => !!status.value && status.value.enabled && !status.value.paused && status.value.state !== 'attention')
const hasVectors = computed(() => !!status.value && (status.value.entries > 0 || status.value.chunks > 0 || status.value.skipped > 0 || status.value.failed > 0))
const lastErrorTime = computed(() => {
  const at = status.value?.last_error_at
  if (!at) return ''
  const d = new Date(at)
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleTimeString('zh-CN', { hour12: false })
})
const retryTime = computed(() => {
  const at = status.value?.retry_at
  if (!at) return ''
  const d = new Date(at)
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleTimeString('zh-CN', { hour12: false })
})

function fmt(n: number | undefined): string {
  return (n ?? 0).toLocaleString('zh-CN')
}

// ---- 「未完整嵌入的条目」明细（#276）：只读；展开时才读，展开着而数字变了（比如后台补完了）就再读一次 ----
const incOpen = ref(false)
const incLoading = ref(false)
const incError = ref('')
const incList = ref<SemanticIncomplete | null>(null)
let incSeq = 0 // 响应回来时已经不是最新一次请求，就丢弃

const incCount = computed(() => (status.value ? incompleteCount(status.value) : 0))
const incKey = computed(() => {
  const s = status.value
  return s ? [s.truncated, s.skipped, s.failed, s.entries, s.covered].join('|') : ''
})

async function loadIncomplete() {
  const mine = ++incSeq
  incLoading.value = true
  incError.value = ''
  try {
    const list = await searchSemanticApi.incomplete()
    if (destroyed || mine !== incSeq) return
    incList.value = list
  } catch (e) {
    if (!destroyed && mine === incSeq) incError.value = semanticErrorMessage(e, '读取明细失败')
  } finally {
    if (mine === incSeq) incLoading.value = false
  }
}

function toggleIncomplete() {
  incOpen.value = !incOpen.value
  if (incOpen.value) void loadIncomplete()
}

// 数字变了就稍等一下再读（后台逐批落库时状态每几秒变一次，别每次都立刻去读）
let incTimer: ReturnType<typeof setTimeout> | null = null
watch(incKey, () => {
  if (!incOpen.value) return
  if (incTimer) clearTimeout(incTimer)
  incTimer = setTimeout(() => {
    incTimer = null
    if (incOpen.value && !destroyed) void loadIncomplete()
  }, 800)
})
watch(incCount, n => {
  if (n === 0) {
    incOpen.value = false
    incList.value = null
  }
})

// ---- 确认弹窗：先把说明行定格，再让用户点头（轮询不会改动弹窗里的内容） ----
interface Confirm {
  kind: 'enable' | 'scope' | 'rebuild' | 'clear'
  title: string
  description: string
  lines: ConfirmLine[]
  confirmText: string
  destructive: boolean
}
const confirm = ref<Confirm | null>(null)

function onConfirmOpen(v: boolean) {
  if (!v && !busy.value) confirm.value = null
}

async function confirmOk() {
  const c = confirm.value
  if (!c) return
  try {
    if (c.kind === 'enable') await doEnable(true)
    else if (c.kind === 'scope') await doScope()
    else if (c.kind === 'rebuild') await doRebuild()
    else await doClear()
  } finally {
    confirm.value = null
  }
}

async function run<T>(name: Exclude<Busy, ''>, fn: () => Promise<T>, ok: (r: T) => void): Promise<void> {
  if (busy.value) return
  busy.value = name
  actionError.value = ''
  epoch++
  try {
    const r = await fn()
    epoch++
    ok(r)
  } catch (e) {
    actionError.value = semanticErrorMessage(e, '操作失败')
  } finally {
    busy.value = ''
  }
}

// ---- 总开关 ----
/** 项目列表里找不到的已勾选项目（例如列表还没读到）：用编号占位，确认弹窗里照样列出来。 */
function unknownProject(id: number): SemanticProjectStatus {
  const zero = { count: 0, chars: 0 }
  return {
    id,
    name: `项目 #${id}`,
    slug: '',
    enabled: true,
    eligible: 0,
    covered: 0,
    chars: 0,
    est_tokens: 0,
    pending_tokens: 0,
    kinds: { doc: zero, task: zero, confirm: zero, session: zero, message: zero, chat: zero }
  }
}

function requestEnable(on: boolean) {
  if (busy.value) return
  if (!on) {
    void doEnable(false)
    return
  }
  if (blocker.value) return
  const st = status.value
  if (!st) return
  // 以「已保存的勾选」为准而不是以项目列表为准：列表没读到时也不能绕过确认
  if (saved.value.projectIds.length === 0) {
    void doEnable(true)
    return
  }
  const ticked = saved.value.projectIds.map(id => projects.value.find(p => p.id === id) ?? unknownProject(id))
  confirm.value = {
    kind: 'enable',
    title: '打开语义检索？',
    description: '打开后立刻开始把下面的内容发给嵌入服务。',
    lines: enableConfirmLines(ticked, saved.value.kinds, { entries: st.pending, tokens: st.pending_tokens }, ctx.value),
    confirmText: '打开并开始嵌入',
    destructive: false
  }
}

async function doEnable(on: boolean) {
  await run(
    'enable',
    () => searchSemanticApi.setEnabled(on),
    st => {
      applyStatus(st)
      if (!on) toast.success('语义检索已关闭（已有的向量保留，但不再使用）')
      else if (saved.value.projectIds.length === 0) toast.success('语义检索已打开：还没有勾选项目，勾选之后才会开始嵌入')
      else toast.success('语义检索已打开，后台开始嵌入')
    }
  )
}

// ---- 范围 ----
function pickKind(k: SearchKind) {
  draft.kinds = toggleKind(draft.kinds, k)
}
function pickProject(id: number) {
  draft.projectIds = toggleProject(draft.projectIds, id)
}

function requestScope() {
  if (busy.value || !dirty.value) return
  const change = planScopeChange(projects.value, saved.value, draftScope.value)
  if (!change.changed) return
  confirm.value = {
    kind: 'scope',
    title: '修改语义检索的范围？',
    description: '请确认下面这些会发生的事。',
    lines: scopeConfirmLines(change, ctx.value),
    confirmText: change.deletesVectors && !(change.addedProjects.length || change.newEntries) ? '应用并删除向量' : '确认并应用',
    destructive: change.deletesVectors && !(change.addedProjects.length || change.newEntries)
  }
}

async function doScope() {
  const body: { kinds?: SearchKind[]; project_ids?: number[] } = {}
  if (scopeKey({ kinds: draft.kinds, projectIds: [] }) !== scopeKey({ kinds: saved.value.kinds, projectIds: [] })) body.kinds = [...draft.kinds]
  if (scopeKey({ kinds: [], projectIds: draft.projectIds }) !== scopeKey({ kinds: [], projectIds: saved.value.projectIds })) body.project_ids = [...draft.projectIds]
  await run(
    'scope',
    () => searchSemanticApi.setScope(body),
    r => {
      applyStatus(r.status)
      syncDraft()
      const parts: string[] = []
      if (r.scope.added.length) parts.push(`新增 ${r.scope.added.length} 个项目`)
      if (r.scope.removed.length) parts.push(`取消 ${r.scope.removed.length} 个项目`)
      if (r.scope.deleted_entries > 0) parts.push(`已删除 ${fmt(r.scope.deleted_entries)} 个条目的向量`)
      toast.success(parts.length ? `范围已更新：${parts.join('，')}` : '范围已更新')
    }
  )
}

function resetDraft() {
  syncDraft()
}

// ---- 暂停 / 继续 / 立即检查 / 重建 / 清除 ----
const doPause = () => run('pause', () => searchSemanticApi.pause(), st => { applyStatus(st); toast.success('已暂停：后台嵌入与语义查询都停止，向量保留') })
const doResume = () => run('resume', () => searchSemanticApi.resume(), st => { applyStatus(st); toast.success('已继续') })
const doRescan = () => run('rescan', () => searchSemanticApi.rescan(), st => { applyStatus(st); toast.success('已触发一次检查，后台会补上新增与修改的内容') })

function requestRebuild() {
  if (busy.value || !status.value) return
  confirm.value = {
    kind: 'rebuild',
    title: '重建向量库？',
    description: '这会让已有的向量作废并重新嵌入。',
    lines: rebuildConfirmLines(status.value, totalEstTokens(projects.value), props.price),
    confirmText: '确认重建',
    destructive: true
  }
}
async function doRebuild() {
  await run(
    'rebuild',
    () => searchSemanticApi.rebuild(),
    r => {
      applyStatus(r.status)
      toast.success(`已丢弃 ${fmt(r.rebuild.dropped_entries)} 个旧条目，开始按新设置重新嵌入`)
    }
  )
}

function requestClear() {
  if (busy.value || !status.value) return
  confirm.value = {
    kind: 'clear',
    title: '清除全部向量？',
    description: '向量库会被清空，语义检索随之暂停。',
    lines: clearConfirmLines(status.value, totalEstTokens(projects.value), props.price),
    confirmText: '清除全部向量',
    destructive: true
  }
}
async function doClear() {
  await run(
    'clear',
    () => searchSemanticApi.clearVectors(),
    r => {
      applyStatus(r.status)
      toast.success(`已清除 ${fmt(r.cleared.entries)} 个条目、${fmt(r.cleared.chunks)} 个向量块；语义检索已暂停`)
    }
  )
}

const btnBase =
  'h-8 px-3 rounded-xs border text-xs font-mono flex items-center gap-1.5 cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-not-allowed'
const btnPlain = `${btnBase} border-border/80 bg-background hover:bg-muted`
const btnPrimary = `${btnBase} border-primary bg-primary text-primary-foreground font-bold hover:opacity-90`
const btnDanger = `${btnBase} border-destructive/50 bg-background text-destructive hover:bg-destructive/10`
const chipBase = 'h-7 px-2.5 rounded-xs border text-xs font-mono transition-colors cursor-pointer flex items-center gap-1.5 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring'
const chipOn = 'bg-primary/10 text-primary border-primary/40'
const chipOff = 'border-border/70 text-muted-foreground hover:text-foreground hover:bg-accent/50'
</script>

<template>
  <section class="space-y-3" data-testid="semantic-run">
    <div class="flex items-center justify-between pb-1.5 border-b border-border/70">
      <div class="flex items-center gap-1.5">
        <Layers class="w-3.5 h-3.5 text-primary" />
        <span class="text-xs font-bold font-mono text-foreground">语义检索 · 运行</span>
      </div>
      <span v-if="desc && status" class="text-[10px] font-mono px-1.5 py-0.5 rounded-xs border" :class="STATE_TONE_CLASS[desc.tone]" data-testid="semantic-run-state" :data-state="status.state">{{ desc.label }}</span>
    </div>

    <div class="p-2.5 rounded-xs border border-border/70 bg-background/70 text-[11px] leading-relaxed text-muted-foreground space-y-1" data-testid="semantic-run-disclosure">
      <div class="font-semibold text-foreground flex items-center gap-1.5">
        <ShieldCheck class="w-3.5 h-3.5 text-primary shrink-0" />
        <span>什么时候才会发出你的内容</span>
      </div>
      <div>
        默认关闭：打开总开关<strong class="text-foreground">并且</strong>勾选了项目，Hub 才会把这些项目里、你允许的类型的内容切成片段，隐去疑似密钥、令牌与口令之后，发给上面配置的嵌入服务{{ host ? `（${host}）` : '' }}转成向量。
        没勾选的项目、没允许的类型都不会发；终端输出与进度流永远不会发。
      </div>
      <div>
        向量存在 Hub 本机的数据库里（没有加密，等同于从原文派生的数据）。取消勾选会<strong class="text-foreground">立即删除</strong>对应的向量；关闭总开关则停止对外请求、不再使用向量。
      </div>
    </div>

    <div v-if="loading && !status" class="flex items-center gap-2 text-xs font-mono text-muted-foreground p-3">
      <Loader2 class="w-3.5 h-3.5 animate-spin" />
      <span>正在读取语义检索状态…</span>
    </div>

    <div v-else-if="loadError && !status" class="p-2.5 rounded-xs border border-destructive/40 bg-destructive/10 text-destructive text-xs font-mono flex items-center justify-between gap-2" data-testid="semantic-run-load-error">
      <span>{{ loadError }}</span>
      <button type="button" class="underline underline-offset-2 cursor-pointer shrink-0" @click="refresh(true)">重试</button>
    </div>

    <template v-else-if="status && desc">
      <!-- 总开关 -->
      <div class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5" data-testid="semantic-enable-card">
        <button
          type="button"
          role="switch"
          :aria-checked="enabled"
          data-testid="semantic-enable-switch"
          class="w-full p-2.5 rounded-xs border text-left transition-all font-mono flex items-center justify-between gap-3 disabled:opacity-60 disabled:cursor-not-allowed cursor-pointer"
          :class="enabled ? 'border-primary/40 bg-primary/10 text-foreground' : 'border-border/70 bg-background/70 text-muted-foreground'"
          :disabled="!!busy || (!enabled && !!blocker)"
          @click="requestEnable(!enabled)"
        >
          <div class="space-y-0.5">
            <div class="text-xs font-semibold flex items-center gap-1.5">
              <Loader2 v-if="busy === 'enable'" class="w-3.5 h-3.5 animate-spin" />
              <span>总开关：{{ enabled ? '已打开' : '已关闭' }}</span>
            </div>
            <div class="text-[10px] text-muted-foreground font-normal">
              {{ enabled ? '后台会把勾选范围内的内容嵌入；搜索时按意思补充结果。关闭后立即停止对外请求并释放内存。' : '关闭时 Hub 不会向嵌入服务发出任何内容，也没有后台任务与内存缓存。' }}
            </div>
          </div>
          <div class="w-8 h-4.5 rounded-full transition-colors flex items-center p-0.5 shrink-0" :class="enabled ? 'bg-primary' : 'bg-muted-foreground/30'">
            <div class="w-3.5 h-3.5 rounded-full bg-white transition-transform" :class="enabled ? 'translate-x-3.5' : 'translate-x-0'"></div>
          </div>
        </button>
        <div v-if="!enabled && blocker" class="text-[10px] font-mono text-amber-600 dark:text-amber-400" data-testid="semantic-enable-blocker">{{ blocker }}</div>
        <div class="text-[11px] leading-relaxed text-muted-foreground" data-testid="semantic-run-detail">{{ desc.detail }}</div>
      </div>

      <!-- 范围 -->
      <div class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-3" data-testid="semantic-scope-card">
        <div class="text-xs font-mono font-semibold text-foreground">范围：哪些项目、哪些内容会被嵌入</div>

        <div class="space-y-1.5">
          <div class="text-[11px] font-mono text-foreground">允许外发的内容类型</div>
          <div class="flex flex-wrap items-center gap-1.5" role="group" aria-label="允许外发的内容类型">
            <button
              v-for="k in KIND_ORDER"
              :key="k"
              type="button"
              role="checkbox"
              :aria-checked="draft.kinds.includes(k)"
              :data-testid="`semantic-kind-${k}`"
              :title="KIND_HINT[k]"
              :disabled="!!busy"
              :class="[chipBase, draft.kinds.includes(k) ? chipOn : chipOff]"
              @click="pickKind(k)"
            >
              <component :is="draft.kinds.includes(k) ? CheckSquare : Square" class="w-3.5 h-3.5" />
              {{ KIND_LABEL[k] }}
            </button>
          </div>
          <div class="text-[10px] text-muted-foreground leading-relaxed">
            每类会发出的文字：{{ KIND_ORDER.map(k => `${KIND_LABEL[k]}（${KIND_HINT[k]}）`).join('；') }}。
          </div>
        </div>

        <div class="space-y-1.5">
          <div class="text-[11px] font-mono text-foreground">项目（只有勾选的项目才会被嵌入）</div>
          <div v-if="shownProjects.length === 0" class="text-[11px] text-muted-foreground p-2 rounded-xs border border-dashed border-border/70" data-testid="semantic-scope-empty">还没有项目。先在「项目」里建一个，再回来勾选。</div>
          <div v-else class="max-h-72 overflow-y-auto rounded-xs border border-border/60 divide-y divide-border/50" role="group" aria-label="勾选要嵌入的项目" data-testid="semantic-project-list">
            <button
              v-for="p in shownProjects"
              :key="p.id"
              type="button"
              role="checkbox"
              :aria-checked="draft.projectIds.includes(p.id)"
              :data-testid="`semantic-project-${p.id}`"
              :data-checked="draft.projectIds.includes(p.id) ? '1' : '0'"
              :disabled="!!busy"
              class="w-full px-2.5 py-2 text-left cursor-pointer transition-colors flex items-start gap-2 disabled:cursor-not-allowed focus-visible:outline-none focus-visible:bg-accent/60"
              :class="draft.projectIds.includes(p.id) ? 'bg-primary/5' : 'hover:bg-accent/40'"
              @click="pickProject(p.id)"
            >
              <component :is="draft.projectIds.includes(p.id) ? CheckSquare : Square" class="w-4 h-4 mt-px shrink-0" :class="draft.projectIds.includes(p.id) ? 'text-primary' : 'text-muted-foreground'" />
              <div class="min-w-0 flex-1 space-y-0.5">
                <div class="flex items-center gap-1.5 min-w-0">
                  <span class="text-xs font-mono font-semibold text-foreground truncate">{{ p.name }}</span>
                  <span v-if="p.archived" class="shrink-0 text-[9px] font-mono px-1 rounded-xs border border-border/70 text-muted-foreground">已归档</span>
                  <span v-if="p.enabled && !draft.projectIds.includes(p.id)" class="shrink-0 text-[9px] font-mono px-1 rounded-xs border border-amber-500/40 text-amber-600 dark:text-amber-400">将取消</span>
                  <span v-else-if="!p.enabled && draft.projectIds.includes(p.id)" class="shrink-0 text-[9px] font-mono px-1 rounded-xs border border-primary/40 text-primary">将勾选</span>
                </div>
                <div class="text-[10px] text-muted-foreground break-words" :data-testid="`semantic-project-line-${p.id}`">{{ projectLine(p, draft.kinds, p.enabled, price) }}</div>
              </div>
            </button>
          </div>
        </div>

        <div class="flex flex-wrap items-center gap-2">
          <button type="button" :class="btnPrimary" :disabled="!!busy || !dirty" data-testid="semantic-scope-apply" @click="requestScope">
            <Loader2 v-if="busy === 'scope'" class="w-3.5 h-3.5 animate-spin" />
            <span>应用范围…</span>
          </button>
          <button type="button" :class="btnPlain" :disabled="!!busy || !dirty" data-testid="semantic-scope-reset" @click="resetDraft">
            <RotateCcw class="w-3.5 h-3.5" />
            <span>还原</span>
          </button>
          <span v-if="dirty" class="text-[10px] font-mono text-amber-600 dark:text-amber-400" data-testid="semantic-scope-dirty">有尚未应用的勾选；点「应用范围」会先让你确认</span>
        </div>
      </div>

      <!-- 进度与存储 -->
      <div class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5" data-testid="semantic-progress-card">
        <div class="text-xs font-mono font-semibold text-foreground flex items-center gap-1.5">
          <Database class="w-3.5 h-3.5 text-primary" />
          <span>进度与存储</span>
        </div>

        <div class="space-y-1">
          <div class="text-[11px] font-mono text-foreground" data-testid="semantic-progress-text">
            <template v-if="pct === null">范围内暂无内容</template>
            <template v-else>已追平 {{ fmt(status.covered) }}/{{ fmt(status.eligible) }}（{{ pct }}%）</template>
            <template v-if="status.state === 'running' && status.progress_total > 0"> · 本轮 {{ fmt(status.progress_done) }}/{{ fmt(status.progress_total) }}</template>
          </div>
          <div v-if="pct !== null" class="h-1.5 w-full rounded-full bg-muted overflow-hidden" role="progressbar" :aria-valuenow="pct" aria-valuemin="0" aria-valuemax="100" aria-label="语义检索覆盖率" data-testid="semantic-progress-bar">
            <div class="h-full rounded-full bg-primary transition-all" :style="{ width: `${pct}%` }"></div>
          </div>
          <div v-if="status.pending > 0" class="text-[10px] font-mono text-muted-foreground" data-testid="semantic-pending-text">
            还差 {{ fmt(status.pending) }} 条，最多约 {{ formatTokens(status.pending_tokens) }} token（上限估算）{{ costSuffix(status.pending_tokens, price) }}
          </div>
        </div>

        <div class="text-[11px] font-mono text-muted-foreground space-y-0.5">
          <div data-testid="semantic-store-text">
            向量库：{{ fmt(status.entries) }} 个条目 · {{ fmt(status.chunks) }} 个向量块 · 约 {{ formatBytes(status.vec_bytes) }}（上限 {{ fmt(status.max_chunks) }} 块）<template v-if="status.truncated > 0"> · {{ fmt(status.truncated) }} 条因过长只嵌入了前面一部分</template>
          </div>
          <div v-if="status.skipped > 0 || status.failed > 0" data-testid="semantic-skipped-text">
            <template v-if="status.skipped > 0">{{ fmt(status.skipped) }} 条内容太短，不嵌入</template>
            <template v-if="status.skipped > 0 && status.failed > 0">；</template>
            <template v-if="status.failed > 0">{{ fmt(status.failed) }} 条被嵌入服务拒绝（改动后会重试）</template>
          </div>
          <div v-if="incCount > 0" data-testid="semantic-incomplete">
            <button
              type="button"
              class="inline-flex items-center gap-1 text-primary hover:underline underline-offset-2"
              :aria-expanded="incOpen"
              data-testid="semantic-incomplete-toggle"
              @click="toggleIncomplete"
            >
              <ChevronDown v-if="incOpen" class="w-3 h-3" />
              <ChevronRight v-else class="w-3 h-3" />
              <span>{{ incOpen ? '收起' : '查看' }}未完整嵌入的条目（{{ fmt(incCount) }}）</span>
            </button>
            <div v-if="incOpen" class="mt-1.5 p-2.5 rounded-xs border border-border/70 bg-background/60 space-y-2" data-testid="semantic-incomplete-panel">
              <div v-if="incLoading && !incList" class="flex items-center gap-1.5" data-testid="semantic-incomplete-loading">
                <Loader2 class="w-3 h-3 animate-spin" />
                <span>读取中…</span>
              </div>
              <div v-else-if="incError" class="text-destructive leading-normal" data-testid="semantic-incomplete-error">{{ incError }}</div>
              <template v-else-if="incList">
                <div class="text-foreground leading-normal" data-testid="semantic-incomplete-summary">{{ incompleteSummary(incList.counts) || '现在没有未完整嵌入的条目。' }}</div>
                <div class="text-[10px] text-muted-foreground leading-normal">
                  这些条目的关键词检索不受影响（走全文索引）；「意思相近」只能覆盖已经嵌入的部分。明细只有登录的人看得到，智能体读不到。
                </div>
                <ul v-if="incList.items.length > 0" class="divide-y divide-border/50 max-h-72 overflow-y-auto" data-testid="semantic-incomplete-list">
                  <li
                    v-for="it in incList.items"
                    :key="`${it.kind}:${it.ref}`"
                    class="py-1.5 space-y-0.5"
                    data-testid="semantic-incomplete-row"
                    :data-reason="it.reason"
                    :data-kind="it.kind"
                  >
                    <div class="flex items-baseline gap-1.5 min-w-0">
                      <span class="shrink-0 px-1 rounded-xs bg-muted text-[10px]">{{ KIND_LABEL[it.kind] ?? it.kind }}</span>
                      <span class="truncate text-foreground" :title="it.title" data-testid="semantic-incomplete-title">{{ it.title || '（读取不到标题）' }}</span>
                    </div>
                    <div class="text-[10px] text-muted-foreground leading-normal break-words" data-testid="semantic-incomplete-reason">
                      项目：{{ incompleteProjects(it.projects) }} · {{ incompleteReasonText(it, incList.min_runes) }}
                    </div>
                  </li>
                </ul>
                <div v-if="incompleteMoreNote(incList)" class="text-[10px] text-muted-foreground" data-testid="semantic-incomplete-more">{{ incompleteMoreNote(incList) }}</div>
                <div v-if="incLoading" class="text-[10px] text-muted-foreground">刷新中…</div>
              </template>
            </div>
          </div>
          <div data-testid="semantic-index-text">
            内存索引：{{ status.index_loaded ? `已加载（${fmt(status.index_chunks)} 块，约 ${formatBytes(status.index_bytes)}）` : '未加载（第一次语义查询时才加载，闲置一段时间后自动释放）' }}
          </div>
          <div>节奏上限：每分钟最多嵌入 {{ fmt(status.chunks_per_minute) }} 块、语义查询每分钟最多 {{ fmt(status.queries_per_minute) }} 次。</div>
        </div>

        <div v-if="status.state === 'retry' && retryTime" class="text-[10px] font-mono text-amber-600 dark:text-amber-400" data-testid="semantic-retry-text">下次重试：{{ retryTime }}</div>
        <div v-if="status.last_error" class="p-2 rounded-xs bg-destructive/10 border border-destructive/30 text-destructive text-[11px] font-mono flex items-start gap-1.5" data-testid="semantic-last-error">
          <AlertTriangle class="w-3.5 h-3.5 shrink-0 mt-px" />
          <span class="leading-normal break-words">最近一次错误{{ lastErrorTime ? `（${lastErrorTime}）` : '' }}：{{ status.last_error }}</span>
        </div>

        <div v-if="status.state === 'needs_rebuild'" class="p-2 rounded-xs bg-amber-500/10 border border-amber-500/30 text-amber-600 dark:text-amber-400 text-[11px] font-mono flex items-start gap-1.5" data-testid="semantic-rebuild-note">
          <AlertTriangle class="w-3.5 h-3.5 shrink-0 mt-px" />
          <span class="leading-normal">模型或维度变了：旧向量（{{ fmt(status.stale_entries) }} 个条目）已停用，确认重建之前不会发出任何内容。</span>
        </div>

        <div class="flex flex-wrap items-center gap-2 pt-1">
          <button v-if="canResume" type="button" :class="btnPrimary" :disabled="!!busy" data-testid="semantic-resume" @click="doResume">
            <Loader2 v-if="busy === 'resume'" class="w-3.5 h-3.5 animate-spin" />
            <Play v-else class="w-3.5 h-3.5" />
            <span>继续</span>
          </button>
          <button v-else type="button" :class="btnPlain" :disabled="!!busy || !canPause" data-testid="semantic-pause" @click="doPause">
            <Loader2 v-if="busy === 'pause'" class="w-3.5 h-3.5 animate-spin" />
            <Pause v-else class="w-3.5 h-3.5" />
            <span>暂停</span>
          </button>
          <button type="button" :class="btnPlain" :disabled="!!busy || !enabled" title="立刻对账一次，补上新增与修改的内容（后台本来也会定期检查）" data-testid="semantic-rescan" @click="doRescan">
            <Loader2 v-if="busy === 'rescan'" class="w-3.5 h-3.5 animate-spin" />
            <RefreshCw v-else class="w-3.5 h-3.5" />
            <span>立即检查</span>
          </button>
          <button v-if="status.state === 'needs_rebuild'" type="button" :class="btnPrimary" :disabled="!!busy" data-testid="semantic-rebuild" @click="requestRebuild">
            <Loader2 v-if="busy === 'rebuild'" class="w-3.5 h-3.5 animate-spin" />
            <RefreshCw v-else class="w-3.5 h-3.5" />
            <span>重建向量库…</span>
          </button>
          <button type="button" :class="btnDanger" :disabled="!!busy || !hasVectors" data-testid="semantic-clear" @click="requestClear">
            <Loader2 v-if="busy === 'clear'" class="w-3.5 h-3.5 animate-spin" />
            <Trash2 v-else class="w-3.5 h-3.5" />
            <span>清除全部向量…</span>
          </button>
        </div>
      </div>

      <div v-if="actionError" class="p-2 rounded-xs bg-destructive/10 border border-destructive/30 text-destructive text-xs font-mono flex items-start gap-1.5" role="alert" data-testid="semantic-action-error">
        <AlertTriangle class="w-3.5 h-3.5 shrink-0 mt-px" />
        <span class="break-words">{{ actionError }}</span>
      </div>
    </template>

    <!-- 确认 -->
    <Dialog :open="!!confirm" @update:open="onConfirmOpen">
      <DialogContent class="max-w-[520px] rounded-sm p-5 gap-3" :show-close="false" data-testid="semantic-confirm-dialog" :data-kind="confirm?.kind">
        <DialogHeader class="space-y-1.5 text-left">
          <DialogTitle class="text-sm font-bold">{{ confirm?.title }}</DialogTitle>
          <DialogDescription class="text-xs leading-relaxed text-muted-foreground">{{ confirm?.description }}</DialogDescription>
        </DialogHeader>
        <ul class="space-y-1.5 text-xs leading-relaxed">
          <li
            v-for="(l, i) in confirm?.lines ?? []"
            :key="i"
            class="flex items-start gap-1.5 rounded-xs border px-2 py-1.5"
            :class="l.tone === 'warn' ? 'border-amber-500/30 bg-amber-500/10 text-foreground' : 'border-border/60 bg-background/60 text-muted-foreground'"
            data-testid="semantic-confirm-line"
            :data-tone="l.tone"
          >
            <AlertTriangle v-if="l.tone === 'warn'" class="w-3.5 h-3.5 shrink-0 mt-px text-amber-500" />
            <span class="break-words">{{ l.text }}</span>
          </li>
        </ul>
        <DialogFooter class="flex-row justify-end gap-2 sm:space-x-0">
          <Button variant="outline" size="sm" class="rounded-sm text-xs" :disabled="!!busy" data-testid="semantic-confirm-cancel" @click="confirm = null">取消</Button>
          <Button :variant="confirm?.destructive ? 'destructive' : 'default'" size="sm" class="rounded-sm text-xs" :disabled="!!busy" data-testid="semantic-confirm-ok" @click="confirmOk">
            <Loader2 v-if="busy" class="mr-1 h-3.5 w-3.5 animate-spin" />
            {{ confirm?.confirmText }}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  </section>
</template>
