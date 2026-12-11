<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { Bot, ChartLine, Check, Copy, Cpu, ExternalLink, Info, Loader2, Pencil, Play, Plus, RefreshCw, Server, Square, SquareTerminal, Trash2 } from 'lucide-vue-next'
import Button from '../../ui/button/Button.vue'
import BrailleSpinner from '../../ui/spinner/BrailleSpinner.vue'
import LauncherCurveDialog from './LauncherCurveDialog.vue'
import LauncherOtherRuns from './LauncherOtherRuns.vue'
import type { HostView, LauncherEngine, LauncherOtherRun, LauncherRunView, SessionLauncherSuggest, TerminalLauncher } from '../../../api/terminal'
import { hostTitle, shortCode } from '../../../lib/terminal/format'
import { LEGACY_PRESET_BADGE, LEGACY_PRESET_HINT, hostReadiness, isHeadlessPreset, isLegacyPreset, isSdkPreset, isStatsPreset, launcherValveText, presetHasCurve, presetPhrase, type LauncherLimits } from '../../../lib/terminal/launcher'
import { copyText } from '../../../lib/terminal/clipboard'
import { RUN_TONE_DOT, RUN_TONE_TEXT, STOP_ARM_MS, autoResumeLine, runFailureLine, runHint, runMeta, runReadiness, runStatus, runStoppable, runSummary, sdkResourceHead, sdkResourceInfo, stopButtonText, stopButtonTitle, stopPhase, type StopPhase, type StopRequests } from '../../../lib/terminal/launcherRun'
import { inProject, othersInView, projectName, resolveTab, suggestSummary, tabCounts, type ListTab, type ProjectScope, type TabChoice } from '../../../lib/terminal/sessionLaunchers'

/**
 * 启动器的预设清单：「非交互续聊」预设（#126）没有终端：按钮是「运行」，最近一次运行的状态、用时、最后一条回复列在下面。
 * 主机离线 / 不存在时「运行」置灰并写明原因，预设本身仍然可以编辑和删除。
 *
 * 旧版的交互式「开终端」预设已经停用（#245）：不能再新建、启动、编辑，清单里照常列出（标「旧版（已停用）」）、只留删除；
 * 它们随之有的会话守护（状态、唤醒、标记完成）与「继续」入口也一并下线。
 *
 * 从会话页打开时（带了 scope）清单分「本项目 / 全部」两个标签（#140）：本项目 = 目录是会话的项目目录（或在它下面）的预设，
 * 默认看本项目；本项目里没有对应的续聊预设时，顶上给一张预填好的「为这个会话创建续聊预设」建议卡（点一下确认才创建）。
 */
const props = defineProps<{
  launchers: TerminalLauncher[]
  hosts: HostView[]
  hostsLoaded: boolean
  limits: LauncherLimits
  /** 「非交互续聊」预设最近一次运行的现状（预设编号 → 现状）；没有运行过的预设没有条目。 */
  runs?: Record<string, LauncherRunView>
  /** 正在提交运行的预设编号（提交要先解锁、再等服务端接收，期间不允许再点任何一个「运行」）。 */
  runBusyId?: string
  /** 不属于任何预设的非交互运行（#147：旧入口、非交互唤醒、预设已删除后留下的）；旧版 Hub 没有。 */
  others?: LauncherOtherRun[]
  /** 正在取消的「其他运行」的运行编号。 */
  cancelBusyId?: string
  /** 正在取消自动续跑的出事运行的编号（#151）。 */
  autoBusyId?: string
  /** 发出过「停止」的预设运行（运行编号 → 发出的时刻，#408）：按钮据此写「停止中…」；与会话页底部的「停止」共用同一份。 */
  stopRequests?: StopRequests
  /** 「本项目」的范围（会话的项目目录与主机）；没有（不是从会话页打开、或 Hub 太旧）就不分标签。 */
  scope?: ProjectScope | null
  /** 当前标签的选择：auto = 用户还没选过，按默认规则（本项目里有预设或有建议就看本项目，否则看全部）。 */
  tab?: TabChoice
  /** 这个会话没有对应的续聊预设时，服务端给的一份预填建议；建议不出来时 suggestReason 说明原因。 */
  suggest?: SessionLauncherSuggest | null
  suggestReason?: string
  /** 正在创建建议的预设（要先解锁、再等服务端保存）。 */
  suggestBusy?: boolean
  /**
   * 这一页管哪个引擎的预设（#384）：cli（默认）= 续聊预设；sdk = Cursor SDK 预设。launchers 由外面按引擎筛好再传进来，
   * 这里只决定文案（空状态、建议卡、新建按钮）与建议的内容。
   */
  engine?: LauncherEngine
  /** 全部预设的个数（所有引擎合计）：上限按它算；不给就是 launchers 的个数（没有按引擎筛过）。 */
  total?: number
}>()

const emit = defineEmits<{
  (e: 'run', l: TerminalLauncher): void
  (e: 'open-thread', key: string): void
  (e: 'cancel-run', run: LauncherOtherRun): void
  (e: 'cancel-auto', run: LauncherRunView): void
  /** 停止预设正在进行的运行（#408）：已经过了两步确认。 */
  (e: 'stop-run', run: LauncherRunView): void
  (e: 'edit', l: TerminalLauncher): void
  (e: 'remove', l: TerminalLauncher): void
  (e: 'create-headless'): void
  (e: 'update:tab', t: ListTab): void
  (e: 'create-suggested'): void
  (e: 'customize-suggested'): void
}>()

const rows = computed(() =>
  props.launchers.map(l => {
    const host = props.hosts.find(h => h.machine_code === l.host)
    const ready = hostReadiness(host)
    const isRun = isHeadlessPreset(l)
    const last = isRun ? props.runs?.[l.id] : undefined
    return {
      l,
      host,
      hostLabel: host ? hostTitle(host) : shortCode(l.host),
      ready,
      // 旧版（已停用）的交互式预设（#245）：只剩删除，不显示在线状态，没有启动、继续、编辑。
      legacy: isLegacyPreset(l),
      // 非交互续聊预设：没有终端会话，只有「最近一次运行」。
      isRun,
      last,
      runReady: isRun ? runReadiness(host, last) : null,
      runStat: last ? runStatus(last) : null,
      // Cursor SDK 引擎（#384）：引擎标签、资源占用一行、SDK 会话编号（agentId）。CLI 预设这三项都是空。
      isSdk: isRun && isSdkPreset(l),
      // Cursor API Key 由 Hub 保管（#384 二期）：只有明写 hub 才算；旧预设与主机上的 Key 没有这个标签
      keyHub: isRun && isSdkPreset(l) && l.run?.sdk?.key_source === 'hub',
      // 资源曲线入口（#401 SDK 预设；#407 开了「记录资源占用」的 CLI 预设）与运行里的资源一行（CLI 预设开着采样时，进行中的运行在读到第一次数据前给等待说明）
      hasCurve: isRun && presetHasCurve(l),
      sdkRes: last ? sdkResourceInfo(last, { sampling: isStatsPreset(l) }) : null,
      sdkSession: last?.engine === 'sdk' ? (last.conversation ?? '') : '',
      // 异常退出的失败说明与自动续跑的安排（#151）；倒计时随每次轮询刷新。
      runFailure: last ? runFailureLine(last) : null,
      runAuto: last ? autoResumeLine(last) : null,
    }
  }),
)

// ---------- 本项目 / 全部（#140） ----------
const counts = computed(() => tabCounts(props.launchers, props.scope ?? null))
/** 有范围、并且有东西可分（有预设，或有建议可给）时才显示标签。 */
const tabsShown = computed(() => !!props.scope && (props.launchers.length > 0 || !!props.suggest))
const choice = computed<TabChoice>(() => props.tab ?? 'auto')
const activeTab = computed<ListTab>(() => resolveTab(choice.value, counts.value, !!props.suggest))
const visibleRows = computed(() =>
  tabsShown.value && activeTab.value === 'project' ? rows.value.filter(r => inProject(r.l, props.scope ?? null)) : rows.value,
)
/** 不属于任何预设的运行：在「本项目」标签下只看本项目的，其余（全部 / 不分标签）全部都看。 */
const visibleOthers = computed(() => othersInView(props.others, props.scope ?? null, tabsShown.value && activeTab.value === 'project'))
const showSuggest = computed(() => !!props.suggest && (!tabsShown.value || activeTab.value === 'project'))
/** 给不出建议时写明为什么（主机清单里没有这个会话所在的主机、不知道目录、预设到上限了……），免得人对着「没有运行按钮」猜。 */
const showReason = computed(() => !props.suggest && !!props.suggestReason && (!tabsShown.value || activeTab.value === 'project'))
const projectLabel = computed(() => projectName(props.scope ?? null))

const sdkPage = computed(() => props.engine === 'sdk')
/** 这一页里「<动词><预设叫法>」的句子：SDK 页叫「SDK 预设」，续聊预设页叫「续聊预设」。 */
const phrase = (verb: string) => presetPhrase(verb, props.engine)
const totalPresets = computed(() => props.total ?? props.launchers.length)
// 预设数量没有额度（#399）：界面平时不显示「x / N」；limits.max 只是防自动化失控的安全阀，顶到它才置灰「新建」并给一句话
const atLimit = computed(() => totalPresets.value >= props.limits.max)
const valveText = computed(() => launcherValveText(totalPresets.value, props.limits.max))

// 预设的资源占用曲线（SDK 预设 #401；开了「记录资源占用」的 CLI 预设 #407）：点卡片上的曲线图标打开；预设留着不清空，弹窗关闭的动画期间标题不会闪空。
const curveOpen = ref(false)
const curveFor = ref<TerminalLauncher | null>(null)
function openCurve(l: TerminalLauncher) {
  curveFor.value = l
  curveOpen.value = true
}

// 复制 SDK 会话编号：复制成功后图标变成对勾，1.5 秒后恢复。
const copiedId = ref('')
let copiedTimer: ReturnType<typeof setTimeout> | undefined
async function copySession(presetId: string, text: string) {
  if (!text || !(await copyText(text))) return
  copiedId.value = presetId
  clearTimeout(copiedTimer)
  copiedTimer = setTimeout(() => (copiedId.value = ''), 1500)
}
onBeforeUnmount(() => clearTimeout(copiedTimer))

// 删除要点两次：第一次变成「确认删除」，几秒内没有再点就恢复，免得手滑。
const confirmId = ref('')
let confirmTimer: ReturnType<typeof setTimeout> | undefined
function askRemove(l: TerminalLauncher) {
  if (confirmId.value === l.id) {
    clearTimeout(confirmTimer)
    confirmId.value = ''
    emit('remove', l)
    return
  }
  confirmId.value = l.id
  clearTimeout(confirmTimer)
  confirmTimer = setTimeout(() => (confirmId.value = ''), 4000)
}
onBeforeUnmount(() => clearTimeout(confirmTimer))

// 停止预设正在进行的运行（#408）：同样要点两次——第一次变成「确认停止」，几秒内没有再点就恢复，免得误点掐掉一次跑了很久的运行。
// 发出之后写「停止中…」（登记在 store 里，与会话页底部的「停止」共用），直到这次运行不再进行。
const armedStopId = ref('')
let armedStopTimer: ReturnType<typeof setTimeout> | undefined
/** 这次运行的「停止」按钮此刻在哪一步（按渲染时的时间判断；运行进行中时轮询会让清单一直在刷新）。 */
function stopPhaseOf(run: LauncherRunView): StopPhase {
  return stopPhase(run.run_id, armedStopId.value, props.stopRequests ?? {}, Date.now())
}
function askStop(run: LauncherRunView) {
  const phase = stopPhaseOf(run)
  if (phase === 'stopping') return
  clearTimeout(armedStopTimer)
  if (phase === 'armed') {
    armedStopId.value = ''
    emit('stop-run', run)
    return
  }
  armedStopId.value = run.run_id
  armedStopTimer = setTimeout(() => (armedStopId.value = ''), STOP_ARM_MS)
}
onBeforeUnmount(() => clearTimeout(armedStopTimer))
</script>

<template>
  <div class="space-y-3" data-testid="launcher-list" :data-tab="tabsShown ? activeTab : undefined">
    <!-- 本项目 / 全部（#140）：从会话页打开时才有；本项目 = 目录是这个会话的项目目录（或在它下面）的预设 -->
    <div v-if="tabsShown" class="flex items-center gap-1" role="tablist" aria-label="预设范围" data-testid="launcher-tabs">
      <button
        type="button"
        role="tab"
        :aria-selected="activeTab === 'project'"
        class="inline-flex cursor-pointer items-center gap-1 rounded-sm border px-2.5 py-1 text-xs transition-colors"
        :class="activeTab === 'project' ? 'border-primary/50 bg-primary/10 font-medium text-primary' : 'border-border/70 text-muted-foreground hover:bg-muted/50 hover:text-foreground'"
        :title="scope?.dir ? `目录在 ${scope.dir} 下的预设` : '这个会话没有上报项目目录，划分不出本项目'"
        data-testid="launcher-tab-project"
        @click="emit('update:tab', 'project')"
      >
        本项目<span v-if="projectLabel" class="max-w-[8rem] truncate font-mono text-[10px] opacity-70">{{ projectLabel }}</span>
        <span class="tabular-nums opacity-80" data-testid="launcher-tab-project-count">{{ counts.project }}</span>
      </button>
      <button
        type="button"
        role="tab"
        :aria-selected="activeTab === 'all'"
        class="inline-flex cursor-pointer items-center gap-1 rounded-sm border px-2.5 py-1 text-xs transition-colors"
        :class="activeTab === 'all' ? 'border-primary/50 bg-primary/10 font-medium text-primary' : 'border-border/70 text-muted-foreground hover:bg-muted/50 hover:text-foreground'"
        title="所有预设"
        data-testid="launcher-tab-all"
        @click="emit('update:tab', 'all')"
      >
        全部<span class="tabular-nums opacity-80" data-testid="launcher-tab-all-count">{{ counts.all }}</span>
      </button>
    </div>

    <!-- 不属于任何预设的非交互运行（#147）：有运行在进行时展开，让「明明在运行却看不到」不再发生；进行中的可以取消 -->
    <LauncherOtherRuns
      v-if="visibleOthers.length"
      :runs="visibleOthers"
      :hosts="hosts"
      :cancel-busy-id="cancelBusyId"
      @open-thread="(k: string) => emit('open-thread', k)"
      @cancel="(r: LauncherOtherRun) => emit('cancel-run', r)"
    />

    <!-- 这个会话还没有对应的续聊预设：一张预填好的建议，点一下确认才创建 -->
    <div
      v-if="showSuggest && suggest"
      class="space-y-2 rounded-md border border-violet-500/40 bg-violet-500/5 px-3 py-2.5"
      data-testid="launcher-suggest"
      :data-needs-host="suggest.needs_host ? 'true' : undefined"
    >
      <div class="flex items-start gap-2">
        <Bot class="mt-0.5 size-4 shrink-0 text-violet-600 dark:text-violet-400" aria-hidden="true" />
        <div class="min-w-0 flex-1 space-y-1">
          <p class="text-[13px] font-medium text-foreground">{{ phrase('为这个会话创建') }}</p>
          <p class="break-all font-mono text-[11px] leading-relaxed text-muted-foreground" data-testid="launcher-suggest-summary">{{ suggestSummary(suggest, engine) }}</p>
          <p class="text-[11px] leading-relaxed text-muted-foreground">
            创建后，这个会话停下来时输入区底部会出现「运行」按钮：一点就在这台主机上接着这个对话运行一次（不开终端），运行前会先请你确认。
          </p>
          <p v-if="suggest.needs_host" class="text-[11px] leading-relaxed text-amber-700 dark:text-amber-400" data-testid="launcher-suggest-needs-host">
            这台主机没法从会话信息里唯一确定（会话没上报主机名，或有多台同名主机）：请在「选主机并创建」里选一台。
          </p>
        </div>
      </div>
      <div class="flex flex-wrap items-center justify-end gap-2">
        <Button type="button" variant="ghost" size="sm" class="h-8 text-xs" :disabled="suggestBusy" data-testid="launcher-suggest-customize" @click="emit('customize-suggested')">
          {{ suggest.needs_host ? '选主机并创建' : '调整后创建' }}
        </Button>
        <Button
          v-if="!suggest.needs_host"
          type="button"
          size="sm"
          class="h-8 gap-1 text-xs"
          :disabled="suggestBusy || atLimit"
          :title="atLimit ? valveText : '按上面的内容创建这条预设（需要再次验证密码）'"
          data-testid="launcher-suggest-create"
          @click="emit('create-suggested')"
        >
          <Loader2 v-if="suggestBusy" class="size-3.5 animate-spin" />
          <Plus v-else class="size-3.5" />
          {{ suggestBusy ? '创建中…' : '创建预设' }}
        </Button>
      </div>
    </div>

    <!-- 给不出建议：说明为什么（本项目标签里、没有对应预设时才有） -->
    <p
      v-else-if="showReason"
      class="flex items-start gap-1.5 rounded-md border border-border/70 bg-muted/20 px-3 py-2 text-xs leading-relaxed text-muted-foreground"
      data-testid="launcher-suggest-reason"
    >
      <Info class="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
      <span class="min-w-0 break-words">{{ phrase('没法为这个会话创建') }}：{{ suggestReason }}</span>
    </p>

    <!-- 本项目里没有预设（也没有建议卡可看）：指向「全部」 -->
    <div
      v-if="tabsShown && activeTab === 'project' && !visibleRows.length && !showSuggest"
      class="space-y-1 rounded-md border border-dashed border-border/80 bg-muted/10 px-3 py-4 text-center"
      data-testid="launcher-project-empty"
    >
      <p class="text-[13px] font-medium text-foreground">{{ projectLabel ? `「${projectLabel}」下` : '这个项目下' }}还没有预设</p>
      <button type="button" class="cursor-pointer text-xs text-primary underline-offset-2 hover:underline" data-testid="launcher-project-empty-all" @click="emit('update:tab', 'all')">
        查看全部 {{ counts.all }} 个预设
      </button>
    </div>

    <div
      v-if="!launchers.length"
      class="flex flex-col items-center gap-3 rounded-md border border-dashed border-border/80 bg-muted/10 px-4 py-8 text-center"
      data-testid="launcher-empty"
    >
      <Cpu v-if="sdkPage" class="size-6 text-muted-foreground" aria-hidden="true" />
      <SquareTerminal v-else class="size-6 text-muted-foreground" aria-hidden="true" />
      <div v-if="sdkPage" class="space-y-1" data-testid="launcher-empty-sdk">
        <p class="text-[13px] font-medium text-foreground">还没有 SDK 预设</p>
        <p class="text-xs leading-relaxed text-muted-foreground">
          SDK 预设和续聊预设一样记住「哪台主机、哪个目录、接着哪个对话」，只是点「运行」时由主机上的 relaymesh-sdk-agent 垫片（Cursor SDK）接着原对话运行一次，
          而不是 agent 命令；结果同样显示在预设下面，不打开终端。SDK 会话与 CLI 会话互不通用。
        </p>
      </div>
      <div v-else class="space-y-1">
        <p class="text-[13px] font-medium text-foreground">还没有续聊预设</p>
        <p class="text-xs leading-relaxed text-muted-foreground">
          预设记住「哪台主机、哪个目录、接着哪个对话」。点「运行」由 Hub 在那台主机上接着原对话运行一次（不打开终端），结果显示在预设下面。
          要在主机上开终端，请直接用 ExecMesh 的网页终端。
        </p>
      </div>
      <div v-if="limits.runSupported" class="flex flex-wrap items-center justify-center gap-2">
        <Button type="button" size="sm" class="h-8 gap-1 text-xs" :disabled="atLimit" :title="atLimit ? valveText : ''" data-testid="launcher-create-headless" @click="emit('create-headless')">
          <Cpu v-if="sdkPage" class="size-3.5" /><Bot v-else class="size-3.5" />{{ sdkPage ? '新建 SDK 预设' : '新建非交互续聊' }}
        </Button>
      </div>
      <p v-else class="text-xs leading-relaxed text-muted-foreground" data-testid="launcher-create-unsupported">这台 Hub 的版本还不能新建预设。</p>
    </div>

    <ul v-else-if="visibleRows.length" class="divide-y divide-border/60 rounded-md border border-border/70 bg-muted/10" data-testid="launcher-items">
      <li
        v-for="r in visibleRows"
        :key="r.l.id"
        class="space-y-2 px-3 py-2.5"
        :data-testid="`launcher-item-${r.l.id}`"
        :data-host-state="r.ready.ok ? 'ready' : r.ready.reason"
        :data-legacy="r.legacy ? 'true' : undefined"
      >
        <div class="flex flex-col gap-2 sm:flex-row sm:items-start sm:gap-3">
          <div class="min-w-0 flex-1 space-y-1">
            <div class="flex min-w-0 items-center gap-2">
              <span class="truncate text-[13px] font-medium text-foreground" :title="r.l.name">{{ r.l.name }}</span>
              <span
                v-if="!r.legacy"
                class="inline-flex shrink-0 items-center gap-1 text-[10px]"
                :class="r.ready.ok ? 'text-emerald-600 dark:text-emerald-400' : 'text-amber-600 dark:text-amber-400'"
              >
                <span class="size-1.5 rounded-full" :class="r.ready.ok ? 'bg-emerald-500' : 'bg-amber-500'" aria-hidden="true" />
                {{ r.ready.ok ? '在线' : r.ready.text }}
              </span>
              <span
                v-if="r.isRun && !r.isSdk"
                class="inline-flex shrink-0 items-center gap-0.5 rounded-xs border border-violet-500/40 bg-violet-500/10 px-1 py-px text-[9px] text-violet-700 dark:text-violet-400"
                title="非交互续聊：点「运行」由 Hub 在主机上接着原对话运行一次，不打开终端"
                data-testid="launcher-run-badge"
              ><Bot class="size-2.5" aria-hidden="true" />非交互续聊</span>
              <span
                v-else-if="r.isRun"
                class="inline-flex shrink-0 items-center gap-0.5 rounded-xs border border-sky-500/40 bg-sky-500/10 px-1 py-px text-[9px] text-sky-700 dark:text-sky-400"
                title="Cursor SDK：点「运行」由 Hub 在主机上用 relaymesh-sdk-agent 垫片接着原对话运行一次，不打开终端"
                data-testid="launcher-run-badge"
                data-engine="sdk"
              ><Cpu class="size-2.5" aria-hidden="true" />Cursor SDK</span>
              <span
                v-if="r.keyHub"
                class="inline-flex shrink-0 items-center rounded-xs border border-amber-500/40 bg-amber-500/10 px-1 py-px text-[9px] text-amber-700 dark:text-amber-400"
                title="Cursor API Key 由 Hub 保管：运行时 Hub 给主机一张一次性票据，垫片凭票据现取 Key、只放内存（设置在「Cursor SDK → 环境与设置」）"
                data-testid="launcher-key-hub-badge"
              >Key 由 Hub 保管</span>
              <span
                v-if="r.isRun && r.l.run?.origin === 'enable_agent'"
                class="inline-flex shrink-0 items-center rounded-xs border border-primary/40 bg-primary/10 px-1 py-px text-[9px] text-primary"
                title="由会话页的「启用 Agent」创建：第一次运行时新开对话，之后接着它"
                data-testid="launcher-enable-badge"
              >由「启用 Agent」创建</span>
              <span
                v-if="r.legacy"
                class="inline-flex shrink-0 items-center rounded-xs border border-border/80 bg-muted/60 px-1 py-px text-[9px] text-muted-foreground"
                title="交互式「开终端」预设已停用：不能再启动或编辑，只能删除"
                data-testid="launcher-legacy-badge"
              >{{ LEGACY_PRESET_BADGE }}</span>
            </div>
            <p class="flex min-w-0 items-center gap-1 font-mono text-[11px] text-muted-foreground" :title="`${r.hostLabel}${r.l.dir ? ' · ' + r.l.dir : ''}`">
              <Server class="size-3 shrink-0" aria-hidden="true" />
              <span class="truncate">{{ r.hostLabel }}<template v-if="r.l.dir"> · {{ r.l.dir }}</template></span>
            </p>
            <p v-if="r.isRun" class="flex min-w-0 gap-1 text-[11px] text-foreground/80" :title="runSummary(r.l)" data-testid="launcher-run-summary">
              <Bot class="mt-px size-3 shrink-0 text-violet-600 dark:text-violet-400" aria-hidden="true" /><span class="truncate">{{ runSummary(r.l) }}</span>
            </p>
            <p v-else-if="r.l.command" class="flex min-w-0 gap-1 font-mono text-[11px] text-foreground/80" :title="r.l.command">
              <span class="shrink-0 text-primary">$</span><span class="truncate">{{ r.l.command }}</span>
            </p>
            <p v-if="r.legacy" class="text-[11px] leading-relaxed text-muted-foreground" :data-testid="`launcher-legacy-hint-${r.l.id}`">{{ LEGACY_PRESET_HINT }}</p>

            <!-- 非交互续聊：最近一次运行的现状（状态、多久以前、用时、最后一条回复） -->
            <div
              v-if="r.isRun"
              class="space-y-1 rounded-sm border border-border/60 bg-background/60 px-2 py-1.5"
              :data-testid="`run-status-${r.l.id}`"
              :data-run-state="r.last?.state ?? 'none'"
            >
              <template v-if="r.last && r.runStat">
                <p class="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px]">
                  <span class="inline-flex shrink-0 items-center gap-1 font-medium" :class="RUN_TONE_TEXT[r.runStat.tone]">
                    <BrailleSpinner v-if="r.runStat.busy" size="sm" />
                    <span v-else class="size-1.5 rounded-full" :class="RUN_TONE_DOT[r.runStat.tone]" aria-hidden="true" />
                    {{ r.runStat.label }}
                  </span>
                  <span class="text-muted-foreground">{{ runMeta(r.last) }}</span>
                  <button
                    v-if="r.last.thread_key"
                    type="button"
                    class="inline-flex cursor-pointer items-center gap-0.5 text-primary underline-offset-2 hover:underline"
                    title="在 ExecMesh 里查看这次运行的完整输出"
                    :data-testid="`run-open-${r.l.id}`"
                    @click="emit('open-thread', r.last.thread_key)"
                  >
                    <ExternalLink class="size-3" aria-hidden="true" />运行记录
                  </button>
                </p>
                <p
                  v-if="r.last.reply"
                  class="line-clamp-3 break-words text-[11px] leading-relaxed text-foreground/80"
                  :title="r.last.reply"
                  :data-testid="`run-reply-${r.l.id}`"
                >{{ r.last.reply }}</p>
                <!-- 运行的资源占用（只有 Linux 主机）：SDK 运行（#384）是桥进程组，垫片每隔几秒采样；开了「记录资源占用」的 CLI 运行（#407）是运行进程树，由主机守护进程采样，另带对话存储大小；之后是 SDK 会话编号 -->
                <p
                  v-if="r.sdkRes"
                  class="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px] text-muted-foreground"
                  :data-testid="`run-sdk-resources-${r.l.id}`"
                  :data-live="r.sdkRes.label === '实时' ? 'true' : undefined"
                >
                  <Cpu class="size-3 shrink-0" aria-hidden="true" />
                  <span class="shrink-0">{{ sdkResourceHead(r.sdkRes.label) }}</span>
                  <span class="min-w-0 break-words font-mono text-foreground/80">{{ r.sdkRes.text }}</span>
                </p>
                <p v-if="r.sdkSession" class="flex min-w-0 items-center gap-1.5 text-[11px] text-muted-foreground" :data-testid="`run-sdk-session-${r.l.id}`">
                  <span class="shrink-0">SDK 会话</span>
                  <code class="min-w-0 truncate font-mono text-foreground/80" :title="r.sdkSession">{{ r.sdkSession }}</code>
                  <button
                    type="button"
                    class="inline-flex shrink-0 cursor-pointer items-center rounded-xs p-0.5 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                    aria-label="复制 SDK 会话编号"
                    title="复制 SDK 会话编号（agentId）"
                    :data-testid="`run-sdk-session-copy-${r.l.id}`"
                    @click="copySession(r.l.id, r.sdkSession)"
                  >
                    <Check v-if="copiedId === r.l.id" class="size-3 text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
                    <Copy v-else class="size-3" aria-hidden="true" />
                  </button>
                </p>
                <p v-if="runHint(r.last)" class="text-[11px] leading-relaxed" :class="RUN_TONE_TEXT[r.runStat.tone === 'bad' ? 'bad' : 'warn']" :data-testid="`run-hint-${r.l.id}`">{{ runHint(r.last) }}</p>
                <!-- 失败原因：Cursor CLI 自己报的错误类别（可重试 / 要你处理 / 不可重试），以及你可以怎么办（#151） -->
                <div
                  v-if="r.runFailure"
                  class="space-y-0.5 text-[11px] leading-relaxed"
                  :title="r.last.failure?.raw || ''"
                  :data-testid="`run-failure-${r.l.id}`"
                  :data-failure-class="r.last.failure?.class"
                >
                  <p class="break-words text-destructive">{{ r.runFailure.text }}</p>
                  <p v-if="r.runFailure.hint" class="break-words text-muted-foreground">{{ r.runFailure.hint }}</p>
                </div>
                <!-- 自动续跑：排期中（可取消）/ 已续跑 / 你取消了 / 作废 / 放弃（#151）。图标与文字是一个整体：文字换行时图标留在第一行行首，取消按钮跟在文字后面。 -->
                <p
                  v-if="r.runAuto"
                  class="flex min-w-0 items-start gap-1 text-[11px] leading-relaxed"
                  :class="RUN_TONE_TEXT[r.runAuto.tone]"
                  :data-testid="`run-auto-${r.l.id}`"
                  :data-auto-state="r.last.auto?.state ?? ''"
                >
                  <RefreshCw class="mt-0.5 size-3 shrink-0" aria-hidden="true" />
                  <span class="min-w-0 break-words">
                    {{ r.runAuto.text }}
                    <button
                      v-if="r.runAuto.cancellable"
                      type="button"
                      class="ml-1.5 inline-flex cursor-pointer items-center gap-0.5 align-baseline text-primary underline-offset-2 hover:underline disabled:cursor-not-allowed disabled:opacity-60"
                      :disabled="autoBusyId === r.last.run_id"
                      title="取消这次计划中的自动续跑；你也可以直接点「运行」，那会取代这次计划"
                      :data-testid="`run-auto-cancel-${r.l.id}`"
                      @click="emit('cancel-auto', r.last)"
                    >
                      <Loader2 v-if="autoBusyId === r.last.run_id" class="size-3 animate-spin" aria-hidden="true" />
                      {{ autoBusyId === r.last.run_id ? '取消中…' : '取消自动续跑' }}
                    </button>
                  </span>
                </p>
              </template>
              <p v-else class="text-[11px] italic text-muted-foreground">还没运行过。点「运行」后，结果会显示在这里。</p>
            </div>
          </div>

          <div class="flex shrink-0 items-center gap-1.5">
            <Button
              v-if="r.isRun && r.runReady"
              type="button"
              size="sm"
              class="h-8 gap-1 text-xs"
              :disabled="!r.runReady.ok || !!runBusyId"
              :title="r.runReady.ok ? '在主机上接着原对话运行一次（不打开终端）' : r.runReady.text"
              :data-testid="`launcher-run-${r.l.id}`"
              @click="emit('run', r.l)"
            >
              <Loader2 v-if="runBusyId === r.l.id" class="size-3.5 animate-spin" />
              <BrailleSpinner v-else-if="r.last?.active" />
              <Play v-else class="size-3.5" />
              {{ runBusyId === r.l.id ? '提交中…' : r.last?.active ? '运行中…' : '运行' }}
            </Button>
            <!-- 停止这次进行中的运行（#408）：对话本身不受影响，之后「运行」会回来；待批准的叫「撤回」 -->
            <Button
              v-if="r.isRun && r.last && runStoppable(r.last)"
              type="button"
              variant="outline"
              size="sm"
              class="h-8 gap-1 text-xs"
              :class="stopPhaseOf(r.last) === 'armed' ? 'border-destructive/60 bg-destructive/10 font-medium text-destructive hover:bg-destructive/10 hover:text-destructive' : 'border-destructive/40 text-destructive hover:bg-destructive/10 hover:text-destructive'"
              :disabled="stopPhaseOf(r.last) === 'stopping'"
              :title="stopButtonTitle(stopPhaseOf(r.last), r.last.state, r.last.engine ?? (r.isSdk ? 'sdk' : undefined))"
              :data-testid="`launcher-stop-${r.l.id}`"
              :data-phase="stopPhaseOf(r.last)"
              @click="askStop(r.last)"
            >
              <Loader2 v-if="stopPhaseOf(r.last) === 'stopping'" class="size-3.5 animate-spin" />
              <Square v-else class="size-3.5" />
              {{ stopButtonText(stopPhaseOf(r.last), r.last.state) }}
            </Button>
            <Button
              v-if="r.hasCurve"
              type="button"
              variant="ghost"
              size="icon"
              class="size-8"
              aria-label="资源占用曲线"
              title="资源占用曲线：内存、进程数、CPU（近 3 小时 / 24 小时 / 7 日）"
              :data-testid="`launcher-curve-${r.l.id}`"
              @click="openCurve(r.l)"
            >
              <ChartLine class="size-3.5" />
            </Button>
            <Button
              v-if="r.isRun"
              type="button"
              variant="ghost"
              size="icon"
              class="size-8"
              aria-label="编辑预设"
              title="编辑预设"
              :data-testid="`launcher-edit-${r.l.id}`"
              @click="emit('edit', r.l)"
            >
              <Pencil class="size-3.5" />
            </Button>
            <Button
              type="button"
              variant="ghost"
              :size="confirmId === r.l.id ? 'sm' : 'icon'"
              class="text-muted-foreground hover:text-destructive"
              :class="confirmId === r.l.id ? 'h-8 px-2 text-xs text-destructive' : 'size-8'"
              :aria-label="confirmId === r.l.id ? '确认删除这个预设' : '删除预设'"
              :title="confirmId === r.l.id ? '再点一次确认删除（已经在运行的会话不受影响）' : '删除预设'"
              :data-testid="`launcher-remove-${r.l.id}`"
              @click="askRemove(r.l)"
            >
              <template v-if="confirmId === r.l.id">确认删除</template>
              <Trash2 v-else class="size-3.5" />
            </Button>
          </div>
        </div>
      </li>
    </ul>

    <div v-if="launchers.length" class="flex flex-wrap items-center justify-between gap-2">
      <p v-if="!hostsLoaded" class="flex items-center gap-1 text-[11px] text-muted-foreground"><Loader2 class="size-3 animate-spin" />正在读取主机状态…</p>
      <p v-else-if="atLimit" class="text-[11px] text-amber-600 dark:text-amber-400" data-testid="launcher-valve">{{ valveText }}</p>
      <p v-else class="text-[11px] text-muted-foreground" :title="totalPresets !== launchers.length ? '所有引擎的预设合计' : undefined" data-testid="launcher-count">共 {{ totalPresets }} 个预设</p>
      <div class="flex flex-wrap items-center gap-2">
        <Button v-if="limits.runSupported" type="button" variant="outline" size="sm" class="h-8 gap-1 text-xs" :disabled="atLimit" :title="atLimit ? valveText : sdkPage ? '新建一个由 Hub 在主机上用 SDK 垫片接着原对话运行一次的预设（不打开终端）' : '新建一个由 Hub 在主机上接着原对话运行一次的预设（不打开终端）'" data-testid="launcher-create-headless" @click="emit('create-headless')">
          <Plus class="size-3.5" />{{ sdkPage ? '新建 SDK 预设' : '新建非交互续聊' }}
        </Button>
      </div>
    </div>

    <LauncherCurveDialog v-model:open="curveOpen" :launcher="curveFor" />
  </div>
</template>
