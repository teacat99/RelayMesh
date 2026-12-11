<script setup lang="ts">
// 会话页页头「运行」按钮打开的面板（#383）：把原来相邻的「终端」（其实是续聊预设）与「GUI 唤醒」两个入口合成一个，
// Cursor SDK（#384）是其中的第三项——启动方式清单是数据驱动的（lib/terminal/runMethods.ts 的 RUN_METHODS），
// 加一种方式只要在清单里加一项并提供它的内容页，不再动页头。「续聊预设」与「Cursor SDK」的「运行」分段共用同一个预设页（RunPresetsPage，按引擎筛预设）；
// Cursor SDK 的另一个分段「环境与设置」是 RunSdkSettingsPage（垫片与官方桥的检测 / 安装 / 更新 / 回退，Hub 保管的 Key 与地址、镜像设置，#384 二期）。
//
// 样式对齐设置页：PC 是居中的大对话框，左栏列出启动方式、每项一行实时状态，右栏是该方式的内容（有分段的方式在标题下切换：GUI 唤醒是「运行 / 目标设置」，Cursor SDK 是「运行 / 环境与设置」）；
// 手机是占满整屏的面板，顶部分段切换启动方式。对话框固定高度，头与底固定、只有中间的正文滚动——
// 不再有「整个弹窗跟着内容滚、吸底条靠负边距贴边」的写法（#383 G8）。
//
// 开关与落点在 stores/runPanel.ts：页头按钮、分支面板（之后的「启动方式」配置）都用 openRun({ workflowId, method }) 打开它，
// 面板本身由会话页头统一挂载（懒加载）。内容页只在被选中时挂载（v-if），挂载 = 开始读 / 轮询，卸载 = 停止；切走再回来是全新的页面。
//
// 左栏上的状态只用已经在手里的数据算，不为它新增轮询：
//   续聊预设 / Cursor SDK —— 这个会话的预设视图（输入区的「运行」按钮在轮询，预设页开着时再勤一点），两个方式各数各的引擎；
//   GUI 唤醒 —— 面板打开时读一次目标配置 + 主机清单 + 本地冷却（内容页保存 / 发送之后会通知这里重读）。
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useMediaQuery } from '@vueuse/core'
import { Play, X } from 'lucide-vue-next'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import RunPresetsPage from './RunPresetsPage.vue'
import RunGuiWakePage from './RunGuiWakePage.vue'
import RunSdkSettingsPage from './RunSdkSettingsPage.vue'
import { terminalApi, toApiError, type GuiWakeConfig } from '@/api/terminal'
import { useRunPanelStore } from '@/stores/runPanel'
import { useSessionLaunchersStore } from '@/stores/sessionLaunchers'
import { useTerminalStore } from '@/stores/terminal'
import { loadLock, lockStorage } from '@/lib/terminal/guiWake'
import { isSdkPreset } from '@/lib/terminal/launcher'
import { RUN_TONE_DOT, RUN_TONE_TEXT } from '@/lib/terminal/launcherRun'
import { guiStatus, methodOf, presetStatus, visibleMethods, type GuiLoadState, type MethodStatus, type RunMethodId, type RunSegmentId } from '@/lib/terminal/runMethods'

const store = useRunPanelStore()
const terminal = useTerminalStore()
const sessionLaunchers = useSessionLaunchersStore()

// 与设置页同一条线：768px 以上是左栏，以下是顶部分段（手机全屏）。
const wide = useMediaQuery('(min-width: 768px)')

// 对话框的开合交给一个本地的 shown：面板是懒加载的，挂载时 store.open 往往已经是 true，
// 而「系统返回手势关闭对话框」(useDialogBackGesture) 只看 open 从 false 变 true 的那一下——所以先以 false 挂载、挂上之后再置为 true。
const shown = ref(false)
watch(
  () => store.open,
  v => {
    shown.value = v
  },
)
onMounted(() => {
  shown.value = store.open
})
function onOpenChange(v: boolean) {
  if (!v) store.close()
}

const methods = computed(() => visibleMethods({ hasWorkflow: !!store.workflowId }))
const current = computed(() => methodOf(store.method) ?? methods.value[0])

// ---------- 左栏上的状态 ----------
const gateOpen = computed(() => terminal.status === null || terminal.gateOpen) // 状态还没读到时不报「未开启」
const sessionView = computed(() => (store.workflowId ? (sessionLaunchers.views[store.workflowId] ?? null) : null))
// 读不到这个会话的视图时用「全部预设的个数」兜底：两个引擎各数各的（SDK 预设不算进续聊预设）。
const knownCli = computed(() => terminal.launchers.filter(l => !isSdkPreset(l)).length)
const knownSdk = computed(() => terminal.launchers.filter(l => isSdkPreset(l)).length)
const presetState = computed(() => presetStatus({ view: sessionView.value, knownPresets: knownCli.value, gateOpen: gateOpen.value }))
const sdkState = computed(() => presetStatus({ view: sessionView.value, knownPresets: knownSdk.value, gateOpen: gateOpen.value, engine: 'sdk' }))

const guiCfg = ref<GuiWakeConfig | null>(null)
const guiLoad = ref<GuiLoadState>('loading')
let guiSeq = 0
async function loadGuiConfig() {
  const n = ++guiSeq
  try {
    const r = await terminalApi.guiWakeTargets()
    if (n !== guiSeq) return
    guiCfg.value = r.config ?? { targets: [] }
    guiLoad.value = 'ready'
  } catch (e) {
    if (n !== guiSeq) return
    guiLoad.value = toApiError(e).status === 404 ? 'unsupported' : 'error' // 旧版 Hub 没有这个接口
  }
}

const lockedUntil = ref(0)
const now = ref(Date.now())
let ticker: ReturnType<typeof setInterval> | undefined
function stopTicker() {
  if (ticker) clearInterval(ticker)
  ticker = undefined
}
function startTicker() {
  if (ticker) return
  ticker = setInterval(() => {
    now.value = Date.now()
    if (now.value >= lockedUntil.value) stopTicker()
  }, 1000)
}
function syncLock() {
  lockedUntil.value = store.workflowId ? loadLock(lockStorage(), store.workflowId) : 0
  now.value = Date.now()
  if (lockedUntil.value > now.value) startTicker()
  else stopTicker()
}

// 主机清单没读到之前，「目标在线 / 离线」是猜的：先显示「读取中…」
const guiState = computed(() =>
  guiStatus({
    load: guiLoad.value === 'ready' && !terminal.hostsLoaded ? 'loading' : guiLoad.value,
    cfg: guiCfg.value,
    workflowId: store.workflowId,
    hosts: terminal.hosts,
    lockedUntil: lockedUntil.value,
    now: now.value,
  }),
)

const NO_STATUS: MethodStatus = { text: '', tone: 'neutral' }
function statusOf(id: RunMethodId): MethodStatus {
  if (id === 'preset') return presetState.value
  if (id === 'sdk') return sdkState.value
  if (id === 'gui') return guiState.value
  return NO_STATUS
}

// 面板打开（或换了会话）时读一次 GUI 的目标配置与本地冷却；关掉时丢掉还在路上的结果、停掉倒计时。
watch(
  () => [store.open, store.workflowId] as const,
  ([open, wf]) => {
    if (!open || !wf) {
      guiSeq++
      stopTicker()
      return
    }
    guiLoad.value = 'loading'
    void loadGuiConfig()
    syncLock()
    if (!terminal.hostsLoaded) void terminal.refreshHosts().catch(() => undefined)
  },
  { immediate: true },
)
onBeforeUnmount(() => {
  guiSeq++
  stopTicker()
})

/** GUI 页保存 / 删除了目标，或进入了冷却：左栏重读。 */
function onGuiChanged() {
  void loadGuiConfig()
  syncLock()
}

// ---------- 对话框行为 ----------
// 「续聊预设」「Cursor SDK」页（同一个组件）在编辑表单里要自己接管 Esc / 点外面（Esc 回清单、点外面不关，免得填了一半的内容丢了）；
// 「GUI 唤醒」页在发送进行中不让 Esc / 点外面关掉面板（结果还没回来，关了就看不到「已发送 / 不确定」了）；
// Cursor SDK 的「环境与设置」页在有请求在路上时拦 Esc，在输入框里有没保存的内容时再拦点外面。
const presetPage = ref<InstanceType<typeof RunPresetsPage> | null>(null)
const guiPage = ref<InstanceType<typeof RunGuiWakePage> | null>(null)
const sdkPage = ref<InstanceType<typeof RunSdkSettingsPage> | null>(null)
const onSdkSettings = () => store.method === 'sdk' && store.segment === 'settings'
function onEscape(e: KeyboardEvent) {
  if (onSdkSettings()) sdkPage.value?.onEscape(e)
  else if (store.method === 'preset' || store.method === 'sdk') presetPage.value?.onEscape(e)
  else if (store.method === 'gui') guiPage.value?.onEscape(e)
}
function onOutside(e: Event) {
  if (onSdkSettings()) sdkPage.value?.onOutside(e)
  else if (store.method === 'preset' || store.method === 'sdk') presetPage.value?.onOutside(e)
  else if (store.method === 'gui') guiPage.value?.onOutside(e)
}

// PC：居中的大对话框，固定高度；手机：占满整屏（动态视口高度，地址栏收放时不抖），圆角 / 居中位移都去掉。
// 基础的 DialogContent 是 grid + p-6 + max-w-lg：这里整体改成 flex 列 + p-0，头 / 底固定、中间滚动由各页自己负责。
const contentClass = [
  'flex flex-col gap-0 overflow-hidden p-0 shadow-2xl',
  'rounded-md border-border/80 bg-card',
  'h-[min(85vh,46rem)] w-[96vw] max-w-4xl',
  'max-md:left-0 max-md:top-0 max-md:h-dvh max-md:max-h-none max-md:w-screen max-md:max-w-none max-md:translate-x-0 max-md:translate-y-0 max-md:rounded-none max-md:border-0',
  'max-md:pb-[env(safe-area-inset-bottom)] max-md:pt-[env(safe-area-inset-top)]',
].join(' ')

const segmentLabel = (s: RunSegmentId) => current.value?.segments.find(x => x.id === s)?.label ?? ''
</script>

<template>
  <Dialog :open="shown" @update:open="onOpenChange">
    <DialogContent
      :show-close="false"
      :class="contentClass"
      data-testid="run-panel"
      :data-method="store.method"
      :data-segment="store.segment"
      :data-workflow-id="store.workflowId || undefined"
      @escape-key-down="onEscape"
      @pointer-down-outside="onOutside"
      @interact-outside="onOutside"
    >
      <!-- 标题栏：高度与设置页一致，关闭在右上角 -->
      <div class="flex h-11 shrink-0 items-center justify-between gap-3 border-b border-border/70 bg-card/90 px-5 backdrop-blur-xs">
        <DialogTitle class="flex min-w-0 items-center gap-2 font-mono text-xs font-bold tracking-tight sm:text-sm">
          <span class="rounded-xs border border-primary/20 bg-primary/10 p-1 text-primary"><Play class="size-3.5" aria-hidden="true" /></span>
          <span class="shrink-0">运行</span>
          <!-- 不是当前会话（分支面板里为某个分支配启动方式）时写明配的是谁 -->
          <span v-if="store.label" class="min-w-0 truncate font-sans text-xs font-normal text-muted-foreground" :title="store.label" data-testid="run-panel-target">· {{ store.label }}</span>
        </DialogTitle>
        <button
          type="button"
          class="-mr-1.5 shrink-0 cursor-pointer rounded-sm p-1.5 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
          aria-label="关闭"
          data-testid="run-panel-close"
          @click="store.close()"
        >
          <X class="size-4" />
        </button>
      </div>
      <DialogDescription class="sr-only">选一种启动方式，让这个会话的智能体运行起来：Cursor CLI 由 Hub 在主机上接着原对话运行一次；Cursor SDK 同样由 Hub 触发，由主机上的 SDK 垫片运行；Cursor GUI 把唤醒词输进 Cursor 窗口。</DialogDescription>

      <div class="flex min-h-0 flex-1 flex-col md:flex-row">
        <!-- 启动方式：PC 是左栏，手机是顶部分段；每项一行实时状态。两种写法用 v-if 互斥，testid 不会重复。 -->
        <nav v-if="wide" class="flex w-52 shrink-0 flex-col gap-1 overflow-y-auto border-r border-border/70 bg-muted/20 p-2" aria-label="启动方式" data-testid="run-methods">
          <button
            v-for="m in methods"
            :key="m.id"
            type="button"
            class="w-full cursor-pointer rounded-sm border px-3 py-2 text-left transition-colors"
            :class="m.id === store.method ? 'border-primary/30 bg-primary/10' : 'border-transparent hover:bg-muted/60'"
            :aria-current="m.id === store.method ? 'page' : undefined"
            :data-active="m.id === store.method ? 'true' : 'false'"
            :data-testid="`run-method-${m.id}`"
            @click="store.setMethod(m.id)"
          >
            <span class="block text-xs font-medium text-foreground">{{ m.label }}</span>
            <span v-if="statusOf(m.id).text" class="mt-0.5 flex items-center gap-1.5 text-[11px]" :class="RUN_TONE_TEXT[statusOf(m.id).tone]" :data-tone="statusOf(m.id).tone" :title="statusOf(m.id).hint" :data-testid="`run-method-status-${m.id}`">
              <span class="size-1.5 shrink-0 rounded-full" :class="RUN_TONE_DOT[statusOf(m.id).tone]" aria-hidden="true" />
              <span class="min-w-0 truncate">{{ statusOf(m.id).text }}</span>
            </span>
          </button>
        </nav>
        <nav v-else class="flex shrink-0 gap-1 border-b border-border/70 bg-muted/20 p-1.5" role="tablist" aria-label="启动方式" data-testid="run-methods">
          <button
            v-for="m in methods"
            :key="m.id"
            type="button"
            role="tab"
            class="min-w-0 flex-1 cursor-pointer rounded-sm border px-2 py-1.5 text-left transition-colors"
            :class="m.id === store.method ? 'border-primary/30 bg-primary/10' : 'border-transparent'"
            :aria-selected="m.id === store.method"
            :data-active="m.id === store.method ? 'true' : 'false'"
            :data-testid="`run-method-${m.id}`"
            @click="store.setMethod(m.id)"
          >
            <span class="block truncate text-xs font-medium text-foreground">{{ m.label }}</span>
            <span v-if="statusOf(m.id).text" class="mt-0.5 flex items-center gap-1 text-[10px]" :class="RUN_TONE_TEXT[statusOf(m.id).tone]" :data-tone="statusOf(m.id).tone" :title="statusOf(m.id).hint" :data-testid="`run-method-status-${m.id}`">
              <span class="size-1.5 shrink-0 rounded-full" :class="RUN_TONE_DOT[statusOf(m.id).tone]" aria-hidden="true" />
              <span class="min-w-0 truncate">{{ statusOf(m.id).text }}</span>
            </span>
          </button>
        </nav>

        <!-- 右栏：方式标题 + 一句话 + 分段，然后是该方式的内容页（自己是 flex 列，中间滚动） -->
        <div class="flex min-h-0 min-w-0 flex-1 flex-col">
          <div v-if="current" class="shrink-0 space-y-2 border-b border-border/60 px-5 py-3" data-testid="run-method-header">
            <div class="min-w-0 space-y-1">
              <div class="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                <h2 class="text-sm font-semibold text-foreground" data-testid="run-method-title">{{ current.label }}</h2>
                <!-- 作用范围徽标：与设置页每个区块标题旁的徽标同一个样式 -->
                <span class="rounded-xs border border-primary/30 bg-primary/10 px-1.5 py-0.5 font-mono text-[10px] text-primary" data-testid="run-method-scope">{{ current.scope }}</span>
              </div>
              <p class="line-clamp-2 text-xs leading-relaxed text-muted-foreground md:line-clamp-none" data-testid="run-method-summary">{{ current.summary }}</p>
            </div>
            <div v-if="current.segments.length" class="inline-flex rounded-sm border border-border/70 bg-muted/20 p-0.5" role="tablist" aria-label="分段" data-testid="run-segments">
              <button
                v-for="s in current.segments"
                :key="s.id"
                type="button"
                role="tab"
                class="h-7 cursor-pointer rounded-xs px-3 text-[11px] font-medium transition-colors"
                :class="store.segment === s.id ? 'bg-primary text-primary-foreground shadow-xs' : 'text-muted-foreground hover:text-foreground'"
                :aria-selected="store.segment === s.id"
                :data-testid="`run-segment-${s.id}`"
                @click="store.setSegment(s.id)"
              >{{ segmentLabel(s.id) }}</button>
            </div>
          </div>

          <!-- Cursor SDK 的「环境与设置」分段：垫片与官方桥的检测 / 安装 / 更新 / 回退，Hub 保管的 Key 与地址、镜像设置（#384 二期） -->
          <RunSdkSettingsPage
            v-if="store.method === 'sdk' && store.segment === 'settings'"
            ref="sdkPage"
            :workflow-id="store.workflowId || undefined"
          />
          <!-- 续聊预设与 Cursor SDK 的「运行」分段是同一个页面按引擎筛预设；切换方式 = 换 key = 全新的页面（与「切走再回来是全新的页面」一致） -->
          <RunPresetsPage
            v-else-if="store.method === 'preset' || store.method === 'sdk'"
            :key="store.method"
            ref="presetPage"
            :engine="store.method === 'sdk' ? 'sdk' : 'cli'"
            :workflow-id="store.workflowId || undefined"
            @close="store.close()"
          />
          <RunGuiWakePage
            v-else-if="store.method === 'gui' && store.workflowId"
            :key="store.workflowId"
            ref="guiPage"
            :workflow-id="store.workflowId"
            :segment="store.segment"
            @update:segment="store.setSegment"
            @changed="onGuiChanged"
          />
        </div>
      </div>
    </DialogContent>
  </Dialog>
</template>
