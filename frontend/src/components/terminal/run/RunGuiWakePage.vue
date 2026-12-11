<script setup lang="ts">
// 「运行」面板里的「GUI 唤醒」页（#300，后端是 #295；#383 起由原来的独立弹窗 GuiWakeDialog 改成面板里的一页）：
// 把唤醒词输进装着 Cursor 的那台主机上 Cursor「Agents」窗口——续聊（resume）输进这个会话；
// 新开会话（new，#326）在目标仓库分组下新建一个会话，把初始提示词（带工作流编号）当第一条消息。
//
// 它会让一条「用户消息」出现在一个真实的对话里（新开会话还会真的创建一个会话、产生模型用量），所以这一页把「会发生什么」摆在点之前，
// 并且只在人点「发送一次」时才发生一次。分成两个分段（外壳 RunPanel 负责切换，选中的分段由 segment 传进来）：
//   运行：目标摘要 → 续聊 / 新开会话 → 唤醒词（默认折成几行）→ 运行前检查（可选）→ 固定在底部的「确认 + 发送一次」与结果；
//   目标设置：主机、仓库分组、保存范围（仅这个会话 / 默认目标）、高级里的文字来源；写入整份配置需要刚刚解锁，
//     写之前会重新读一遍服务端现状，只改这一条，不会盖掉别处的修改。
// 点发送之前的核对没有变：
//   - 预览：一打开就按服务端真正发送时同一份检查算好——目标、会话编号、将要输入的原文、不能发送的原因与提醒；
//   - 只读探查：让那台主机读一遍 Cursor 窗口的状态（不输入、不点击）；
//   - 新建会话就绪度（#320，只读）：只在「新开会话」下出现（续聊用不着，#383 G3）；它是新开会话的前置检查：只有「全部就绪」才放行发送，
//     目标换了主机或仓库分组、或发送过一次之后，旧的结果作废、要重新检查；
//   - 发送一次：要勾选确认、要刚刚解锁；输完密码之后、真正发之前再读一遍预览，会话 / 文字 / 主机 / 仓库分组变了就不发；
//     结果只有 已发送 / 没有发送 / 不确定 三种说法，「不确定」永不重试，要人去那台机器的窗口里核对。
// #383 做的版面修正（G1–G11）：配置不再压在动作前面；工具结果收得很紧、不再把发送按钮越推越远；就绪度只给新开会话；
// 只有没通过的项标红；同一件事只说一遍；提示文案与版面一致（确认在按钮上面）；技术细节收进「详情」；
// 底栏是 flex 列里固定的一行（不再用 sticky + 负边距，所以没有偏移）；预览原文默认折叠；主按钮固定；保存范围改成单选 + 一个保存按钮。
// 本期不做：自动 / 定时 / 批量、回退到 CLI 唤醒、MCP 工具、新会话落在哪个目录 / 分支 / 环境的选择（还没在真实窗口上勘察过，页面会明说）。
// 闸门（总闸、暂停、主机授权、速率、冷却、对话守卫）都在服务端；主机所有者没在本机开启 / 没允许 new，Hub 一律拒绝。
//
// 这一页只在面板打开且选中「GUI 唤醒」时挂载：挂载 = 读配置、读预览、恢复本地冷却；卸载 = 丢掉还在路上的结果、停掉倒计时。
// 切到别的启动方式再回来是一个全新的页面（草稿、确认、探查结果都不带过去；冷却记在 sessionStorage 里，不会因此丢）。
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { AlertTriangle, ChevronDown, ChevronRight, CircleCheck, CircleHelp, CircleX, Eye, ListChecks, Loader2, Send, Settings2 } from 'lucide-vue-next'
import Button from '@/components/ui/button/Button.vue'
import {
  TerminalApiError,
  UnlockCancelled,
  terminalApi,
  toApiError,
  type GuiWakeAction,
  type GuiWakeConfig,
  type GuiWakePreview,
  type GuiWakeResult,
} from '@/api/terminal'
import { useTerminalStore } from '@/stores/terminal'
import {
  GUI_ACTIONS,
  blankTargetDraft,
  classifyRunFailure,
  clearDefaultTarget,
  consentText,
  convRowText,
  cooldownUntilAfter,
  failureView,
  footerIssues,
  guiHostChoices,
  hasDraftErrors,
  issueText,
  loadLock,
  lockStorage,
  newReadyState,
  outcomeView,
  ownTarget,
  previewChanges,
  previewFingerprint,
  probeSummary,
  readinessKey,
  readinessView,
  removeOwnTarget,
  remainingText,
  sameDraft,
  savedDraft,
  saveLock,
  sendGate,
  sendLabel,
  setDefaultTarget,
  targetSourceLabel,
  textLayerLabel,
  upsertOwnTarget,
  validateTargetDraft,
  visibleGateReason,
  visibleWarnings,
  type DraftErrors,
  type Mutation,
  type OutcomeView,
  type TargetDraft,
  type Tone,
} from '@/lib/terminal/guiWake'
import type { RunSegmentId } from '@/lib/terminal/runMethods'

const props = defineProps<{ workflowId: string; segment: RunSegmentId }>()
const emit = defineEmits<{
  (e: 'update:segment', v: RunSegmentId): void
  /** 目标配置或本地冷却变了：外壳据此刷新左栏上的状态。 */
  (e: 'changed'): void
}>()

const terminal = useTerminalStore()


const goSettings = () => emit('update:segment', 'settings')
const goRun = () => emit('update:segment', 'run')

// ---- 目标设置 ----
const cfg = ref<GuiWakeConfig | null>(null)
const draft = reactive<TargetDraft>(blankTargetDraft())
const baseline = ref<TargetDraft>(blankTargetDraft())
const cfgError = ref('')
const unsupported = ref(false)
const targetSubmitted = ref(false)
const savingTarget = ref(false)
const targetMsg = ref('')
const targetErr = ref('')
// 保存到哪里（#383 G11）：单选 + 一个保存按钮，不再是两个含义要读小字才懂的按钮。默认是「仅这个会话」。
const scope = ref<'own' | 'default'>('own')
// 「高级」（文字来源）默认收起；目前用的不是默认的「唤醒词模板」时直接展开，让人看得到现在用的是什么。
const advancedOpen = ref(false)

const errors = computed(() => validateTargetDraft(draft))
const dirty = computed(() => !sameDraft(draft, baseline.value))
const own = computed(() => ownTarget(cfg.value, props.workflowId))
const hasDefault = computed(() => !!cfg.value?.default)
const choices = computed(() => guiHostChoices(terminal.hosts, draft.host))
const shownErrors = computed<DraftErrors>(() => (targetSubmitted.value ? errors.value : {}))
const textModeLabel = computed(() => (draft.textMode === 'plain' ? '只发一句「继续」' : '唤醒词模板'))

function resetDraft() {
  const d = savedDraft(cfg.value, props.workflowId)
  Object.assign(draft, d)
  baseline.value = { ...d }
  targetSubmitted.value = false
  advancedOpen.value = d.textMode !== 'template'
}

async function loadConfig(): Promise<boolean> {
  try {
    const r = await terminalApi.guiWakeTargets()
    cfg.value = r.config ?? { targets: [] }
    cfgError.value = ''
    return true
  } catch (e) {
    const err = toApiError(e)
    if (err.status === 404) unsupported.value = true // 旧版 Hub 没有这个接口
    else cfgError.value = err.message
    return false
  }
}

async function ensureHosts() {
  if (terminal.hostsLoaded) return
  try {
    await terminal.refreshHosts()
  } catch {
    /* 读不到时下拉框只剩当前值，并提示 */
  }
}

/** 只改这一条：服务端在解锁之后、写之前重新读一遍现状，再把这个改动套上去。 */
async function applyMutation(done: string, needsValid: boolean, fn: (c: GuiWakeConfig, max: number) => Mutation) {
  if (savingTarget.value) return
  targetSubmitted.value = true
  if (needsValid && hasDraftErrors(errors.value)) return
  savingTarget.value = true
  targetErr.value = ''
  targetMsg.value = ''
  try {
    const saved = await terminal.updateGuiWakeTargets((cur, max) => {
      const m = fn(cur, max)
      return m.ok ? m.config : m.reason
    })
    cfg.value = saved
    resetDraft()
    targetMsg.value = done
    outcome.value = null
    changedNote.value = ''
    emit('changed')
    await refreshPreview()
  } catch (e) {
    // 取消解锁：什么都没发生；其余失败（写法不对、上限、别处刚改过……）把服务端的原因就地写出来
    if (!(e instanceof UnlockCancelled)) targetErr.value = toApiError(e).message
    void loadConfig()
  } finally {
    savingTarget.value = false
  }
}

const saveOwn = () => applyMutation('已保存为这个会话的目标。', true, (c, max) => upsertOwnTarget(c, props.workflowId, draft, max))
const saveDefault = () => applyMutation('已设为默认目标（没有专属目标的会话都用它）。', true, c => setDefaultTarget(c, draft))
const save = () => (scope.value === 'own' ? saveOwn() : saveDefault())
const deleteOwn = () => applyMutation('已删除这个会话的目标。', false, c => removeOwnTarget(c, props.workflowId))
const clearDefault = () => applyMutation('已清除默认目标。', false, c => clearDefaultTarget(c))
function revert() {
  resetDraft()
  targetErr.value = ''
  targetMsg.value = ''
}

// ---- 动作（续聊 / 新开会话，#326） ----
// 默认总是续聊：新开会话会真的创建一个会话，要人明确切过去；每次打开面板都回到续聊。
const action = ref<GuiWakeAction>('resume')
const actionHint = computed(() => GUI_ACTIONS.find(a => a.id === action.value)?.hint ?? '')

// ---- 预览 ----
const preview = ref<GuiWakePreview | null>(null)
const previewLoading = ref(false)
const previewError = ref('')
let previewSeq = 0
let initSeq = 0

async function refreshPreview(): Promise<void> {
  const n = ++previewSeq
  previewLoading.value = true
  try {
    const r = await terminalApi.guiWakePreview({ workflow_id: props.workflowId, action: action.value })
    if (n !== previewSeq) return // 又刷新过了：这次的结果已经过期
    preview.value = r.preview
    previewError.value = ''
  } catch (e) {
    if (n !== previewSeq) return
    const err = toApiError(e)
    if (err.status === 404) unsupported.value = true
    else previewError.value = err.message
  } finally {
    if (n === previewSeq) previewLoading.value = false
  }
}

const target = computed(() => preview.value?.target)
const targetHostLabel = computed(() => {
  const t = target.value
  if (!t) return ''
  return t.host_name || t.host
})
const layerLabel = computed(() => textLayerLabel(preview.value?.text_layer, target.value?.text_mode))
// 「会作为一条用户消息」这句提醒只在原文下面说一次（G5）：服务端 warnings 里的同一句去掉，其余提醒原样
const shownWarnings = computed(() => visibleWarnings(preview.value?.warnings))

// 原文默认折成 3 行（G9）：长的才给「展开」。行数靠版面决定，这里只用长度 / 换行数粗判要不要给开关（多给一个无害的开关好过漏掉）。
const textExpanded = ref(false)
const textLong = computed(() => {
  const t = preview.value?.text ?? ''
  return t.length > 120 || t.split('\n').length > 3
})

// ---- 只读探查 ----
const probing = ref(false)
const probeResult = ref<GuiWakeResult | null>(null)
const probeError = ref('')
const probeDetailsOpen = ref(false)
const probeView = computed(() => (probeResult.value ? probeSummary(probeResult.value, preview.value?.conversation_id) : null))

async function probe() {
  const p = preview.value
  const host = p?.target?.host
  if (!p || !host || probing.value) return
  probing.value = true
  probeResult.value = null
  probeError.value = ''
  probeDetailsOpen.value = false
  try {
    const r = await terminalApi.guiWakeProbe({ host, conv: p.conversation_id || undefined })
    probeResult.value = r.result
  } catch (e) {
    probeError.value = toApiError(e).message
  } finally {
    probing.value = false
  }
}

// ---- 新建会话就绪度（只读，不点任何东西；只在「新开会话」下出现） ----
const readyLoading = ref(false)
const readyResult = ref<GuiWakeResult | null>(null)
// 这份结果是对哪一对（主机，仓库分组）检查出来的：目标换了之后它就作废，不再显示、也不再拿来放行新开会话
const readyForKey = ref('')
const readyError = ref('')
const readyHelpOpen = ref(false)
const readyDetailsOpen = ref(false)
const targetRepo = computed(() => preview.value?.target?.repo || '')
// 就绪度只对新开会话有意义：续聊时整块不出现（G3），也就不会在续聊页上冒出一块吓人的红框
const readyShown = computed(() => action.value === 'new' && !!targetRepo.value)
const readyFresh = computed(() => !!readyResult.value && readyForKey.value === readinessKey(preview.value?.target?.host, preview.value?.target?.repo))
const readyView = computed(() => (readyFresh.value ? readinessView(readyResult.value) : null))
const newReady = computed(() => newReadyState(readyView.value, readyLoading.value))
// 预览里的目标（主机 / 仓库分组）一变，已有的就绪度结果就彻底作废——改回原来的也不能复活旧结果（窗口里的状态早就可能变了）。
// 预览在切换动作、重读的瞬间是空的，那不算目标变了，所以只看「有目标」的值。
watch(
  () => (preview.value?.target ? readinessKey(preview.value.target.host, preview.value.target.repo) : null),
  k => {
    if (k !== null && readyResult.value && k !== readyForKey.value) {
      readyResult.value = null
      readyForKey.value = ''
    }
  },
)

async function checkReadiness() {
  const p = preview.value
  const host = p?.target?.host
  const repo = p?.target?.repo
  if (!p || !host || !repo || readyLoading.value) return
  readyLoading.value = true
  readyResult.value = null
  readyForKey.value = ''
  readyError.value = ''
  readyDetailsOpen.value = false
  try {
    // 就绪度要看整个窗口，所以不带 conv（服务端也不允许 repo 与 conv 同时给）。
    const r = await terminalApi.guiWakeProbe({ host, repo })
    readyResult.value = r.result
    readyForKey.value = readinessKey(host, repo)
  } catch (e) {
    readyError.value = toApiError(e).message
  } finally {
    readyLoading.value = false
  }
}

// ---- 发送一次 ----
const consent = ref(false)
const submitting = ref(false)
const outcome = ref<OutcomeView | null>(null)
const outcomeKind = ref('')
const changedNote = ref('')
const lockedUntil = ref(0)
const now = ref(Date.now())
let ticker: ReturnType<typeof setInterval> | undefined

function startTicker() {
  if (ticker) return
  ticker = setInterval(() => {
    now.value = Date.now()
    if (now.value >= lockedUntil.value) stopTicker()
  }, 1000)
}
function stopTicker() {
  if (ticker) clearInterval(ticker)
  ticker = undefined
}

function lockFor(outcomeName: string) {
  lockedUntil.value = cooldownUntilAfter(outcomeName, Date.now())
  now.value = Date.now()
  saveLock(lockStorage(), props.workflowId, lockedUntil.value)
  startTicker()
  emit('changed') // 外壳左栏上的「冷却 m:ss」要跟着出现
}

const gateInput = (consentValue: boolean) => ({
  preview: preview.value,
  loading: previewLoading.value,
  submitting: submitting.value,
  dirty: dirty.value,
  consent: consentValue,
  lockedUntil: lockedUntil.value,
  now: now.value,
  action: action.value,
  newReady: newReady.value,
})
const gate = computed(() => sendGate(gateInput(consent.value)))
// 灰按钮下面写的原因：和底栏原因列表 / 按钮旁的倒计时重复的不再写（G5）
const gateReason = computed(() => visibleGateReason(gateInput(consent.value), gate.value))
// 底栏的原因列表：刚得到「结果不确定」时，结果横幅已经说了冷却，这里不再重复那一条
const issueList = computed(() => footerIssues(preview.value?.issues, outcomeKind.value))
// 勾选框只在「其余条件都满足」时才让勾；条件一变（预览变了、改了目标、进了冷却）就自动取消勾选，不留着旧的确认
const canConsent = computed(() => sendGate(gateInput(true)).enabled)
watch(canConsent, v => {
  if (!v) consent.value = false
})
watch(
  () => JSON.stringify(previewFingerprint(preview.value)),
  () => {
    consent.value = false
  },
)
const cooldownLeft = computed(() => (now.value < lockedUntil.value ? remainingText(lockedUntil.value - now.value) : ''))

async function send() {
  if (!gate.value.enabled || submitting.value) return
  const act = action.value // 人确认的是这个动作；发送期间切不了动作（切换按钮在 busy 时灰着），这里再固定一份
  const checked = previewFingerprint(preview.value) // 人看过并确认的那一份
  submitting.value = true
  outcome.value = null
  outcomeKind.value = ''
  changedNote.value = ''
  // guardPassed：最后一次核对有没有做完（做完了才可能已经发出请求）；reached：请求已经到过主机（拿到了结果，或结果不确定）。
  // 用对象装着，免得被当成永远是 false 的常量
  const flow = { guardPassed: false, reached: false }
  try {
    const result = await terminal.runGuiWake({ workflow_id: props.workflowId, action: act }, async () => {
      // 解锁完成之后、真正发之前：再读一遍预览，和人看过的对一遍；变了或现在不能发就不发（每次尝试都做，含解锁后的重试）
      flow.guardPassed = false
      const fresh = (await terminalApi.guiWakePreview({ workflow_id: props.workflowId, action: act })).preview
      const changes = previewChanges(checked, previewFingerprint(fresh))
      if (changes.length || !fresh.can_run) {
        preview.value = fresh
        const why = changes.length ? `预览在你确认之后变了（${changes.join('、')}）：请重新核对之后再发送。` : fresh.issues[0] ? issueText(fresh.issues[0]) : '现在不能发送。'
        throw new TerminalApiError(why, 0, 'preview_changed')
      }
      flow.guardPassed = true
    })
    outcome.value = outcomeView(result)
    outcomeKind.value = result.outcome
    flow.reached = true
    lockFor(result.outcome)
  } catch (e) {
    if (!(e instanceof UnlockCancelled)) {
      const err = toApiError(e)
      if (err.code === 'preview_changed') {
        changedNote.value = err.message
      } else if (!flow.guardPassed) {
        // 发送前的最后一次核对没做完（读预览失败等）：还没有发出任何东西
        outcome.value = { tone: 'bad', title: '没有发送', lines: ['发送前的最后一次核对没有完成：什么都没有发生。', err.message] }
        outcomeKind.value = 'not_sent'
      } else {
        const kind = classifyRunFailure(err)
        outcome.value = failureView(err, act)
        outcomeKind.value = kind
        if (kind === 'unknown') {
          flow.reached = true
          lockFor('unknown')
        }
      }
    }
  } finally {
    consent.value = false
    submitting.value = false
    // 新开会话的请求到过主机（不论结果）：窗口里的状态变了，之前的就绪度作废；下一次新开会话要重新检查
    if (act === 'new' && flow.reached) {
      readyResult.value = null
      readyForKey.value = ''
    }
    // 服务端的状态已经变了（冷却、会话状态、记录）：预览读新
    void refreshPreview()
  }
}

/** 切换「续聊 / 新开会话」：旧动作的确认、结果与预览都不带过去，按新动作重读预览。 */
async function setAction(a: GuiWakeAction) {
  if (a === action.value || busy.value) return
  action.value = a
  consent.value = false
  outcome.value = null
  outcomeKind.value = ''
  changedNote.value = ''
  textExpanded.value = false
  preview.value = null
  await refreshPreview()
}

// ---- 生命周期 ----
async function init() {
  const n = ++initSeq
  lockedUntil.value = loadLock(lockStorage(), props.workflowId)
  now.value = Date.now()
  if (lockedUntil.value > now.value) startTicker()
  void ensureHosts()
  const ok = await loadConfig()
  if (n !== initSeq) return
  if (ok) resetDraft()
  await refreshPreview()
}

onMounted(() => void init())
onBeforeUnmount(() => {
  initSeq++
  previewSeq++ // 卸载之后到的结果丢掉
  stopTicker()
})

// ---- 显示 ----
const fieldClass =
  'w-full rounded-xs border bg-background px-2 text-xs text-foreground placeholder:text-muted-foreground focus:border-primary focus:outline-none focus:ring-1 focus:ring-primary/30 disabled:opacity-60'
const borderOf = (bad: string | undefined) => (bad ? 'border-destructive' : 'border-border/80')
const TONE_BOX: Record<Tone, string> = {
  ok: 'border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300',
  info: 'border-border/70 bg-muted/20 text-foreground',
  warn: 'border-amber-500/50 bg-amber-500/10 text-amber-800 dark:text-amber-300',
  bad: 'border-destructive/50 bg-destructive/10 text-destructive',
}
// 只给标题 / 单项上色（G4）：就绪度的框本身是中性的，红色只落在真没通过的那一项上
const TONE_TEXT: Record<Tone, string> = {
  ok: 'text-emerald-700 dark:text-emerald-400',
  info: 'text-foreground',
  warn: 'text-amber-700 dark:text-amber-400',
  bad: 'text-destructive',
}
const sourceNote = computed(() => targetSourceLabel(target.value?.source))
const busy = computed(() => savingTarget.value || submitting.value)

// 发送进行中（最多等 1 分钟）不让 Esc / 点外面把面板关掉：结果还没回来，关了就看不到「已发送 / 不确定」了；
// 外壳把这两个事件转给这一页来决定。右上角的关闭按钮是人明确的操作，不拦。
function onEscape(e: KeyboardEvent) {
  if (submitting.value) e.preventDefault()
}
function onOutside(e: Event) {
  if (submitting.value) e.preventDefault()
}
defineExpose({ onEscape, onOutside })

const linkBtn =
  'cursor-pointer text-[11px] text-muted-foreground underline-offset-2 transition-colors hover:text-foreground hover:underline disabled:cursor-not-allowed disabled:opacity-60'
</script>

<template>
  <div class="flex min-h-0 flex-1 flex-col" data-testid="gui-wake-page" :data-segment="segment" :data-submitting="submitting ? 'true' : 'false'">
    <div v-if="unsupported" class="min-h-0 flex-1 overflow-y-auto px-5 py-4">
      <p
        class="rounded-sm border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-[11px] leading-relaxed text-amber-700 dark:text-amber-400"
        role="alert"
        data-testid="gui-wake-unsupported"
      >
        这台 Hub 的版本还不支持「GUI 唤醒」，请先升级 Hub。
      </p>
    </div>

    <!-- ===================== 运行 ===================== -->
    <template v-else-if="segment === 'run'">
      <div class="min-h-0 flex-1 space-y-4 overflow-y-auto px-5 py-4 [&>*]:min-w-0" data-testid="gui-wake-run" :data-action="action">
        <p v-if="cfgError" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="gui-wake-config-error">读取目标设置失败：{{ cfgError }}</p>

        <!-- 唤醒目标（摘要）：改目标去「目标设置」，不再把一整屏表单压在动作前面（G1） -->
        <section class="space-y-2" data-testid="gui-wake-target-card">
          <div class="flex items-center justify-between gap-2">
            <h3 class="text-xs font-semibold text-foreground">唤醒目标</h3>
            <div class="flex items-center gap-2">
              <span v-if="previewLoading" class="inline-flex items-center gap-1 text-[10px] text-muted-foreground" data-testid="gui-wake-preview-loading">
                <Loader2 class="size-3 animate-spin" aria-hidden="true" />正在读取预览…
              </span>
              <button type="button" :class="[linkBtn, 'inline-flex items-center gap-1']" data-testid="gui-wake-go-settings" @click="goSettings">
                <Settings2 class="size-3" aria-hidden="true" />{{ target ? '修改目标' : '去设置目标' }}
              </button>
            </div>
          </div>
          <p v-if="previewError" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="gui-wake-preview-error">读取预览失败：{{ previewError }}</p>
          <dl
            v-if="preview"
            class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 rounded-sm border border-border/60 bg-muted/10 px-3 py-2 text-[11px] leading-relaxed"
            data-testid="gui-wake-preview"
          >
            <dt class="text-muted-foreground">主机</dt>
            <dd class="min-w-0 text-foreground" data-testid="gui-wake-preview-target">
              <template v-if="target">
                <span class="font-medium">{{ targetHostLabel }}</span>
                <span
                  class="ml-1.5 rounded-xs border px-1 text-[10px]"
                  :class="target.online ? 'border-emerald-500/40 text-emerald-700 dark:text-emerald-400' : 'border-amber-500/50 text-amber-700 dark:text-amber-400'"
                  :data-online="target.online ? 'true' : 'false'"
                  data-testid="gui-wake-preview-online"
                >{{ target.online ? '在线' : '离线' }}</span>
                <span v-if="sourceNote" class="ml-1.5 text-muted-foreground">（{{ sourceNote }}）</span>
              </template>
              <span v-else class="text-muted-foreground">还没有目标</span>
            </dd>
            <template v-if="target">
              <dt class="text-muted-foreground">仓库分组</dt>
              <dd class="min-w-0 break-all font-mono text-foreground" data-testid="gui-wake-preview-repo">{{ target.repo || '（没填）' }}</dd>
            </template>
            <dt class="text-muted-foreground">会话编号</dt>
            <dd class="min-w-0 break-all font-mono text-foreground" :title="preview.conversation_id || undefined" data-testid="gui-wake-preview-conv">
              {{ convRowText(preview, action) }}
            </dd>
          </dl>
        </section>

        <!-- 这次要做什么：续聊 / 新开会话（默认续聊） -->
        <section class="space-y-1.5" data-testid="gui-wake-actions">
          <h3 class="text-xs font-semibold text-foreground">这次要做什么</h3>
          <div class="inline-flex rounded-sm border border-border/70 bg-muted/20 p-0.5" role="radiogroup" aria-label="这次要做什么">
            <button
              v-for="a in GUI_ACTIONS"
              :key="a.id"
              type="button"
              role="radio"
              :aria-checked="action === a.id"
              :disabled="busy"
              class="h-7 cursor-pointer rounded-xs px-3 text-[11px] font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-60"
              :class="action === a.id ? 'bg-primary text-primary-foreground shadow-xs' : 'text-muted-foreground hover:text-foreground'"
              :data-testid="`gui-wake-action-${a.id}`"
              @click="setAction(a.id)"
            >{{ a.label }}</button>
          </div>
          <p class="text-[11px] leading-relaxed text-muted-foreground" data-testid="gui-wake-action-hint">{{ actionHint }}</p>
        </section>

        <!-- 唤醒词原文：默认折成 3 行（G9）；「会作为一条用户消息」的提醒只在这里说一次（G5） -->
        <section v-if="preview && preview.text" class="space-y-1.5" data-testid="gui-wake-preview-text-block">
          <div class="flex flex-wrap items-center justify-between gap-x-2 gap-y-0.5 text-[11px] text-muted-foreground">
            <span v-if="action === 'new'">将作为新会话第一条消息输入的原文（共 {{ preview.text_chars }} 字）</span>
            <span v-else>将输入到 Cursor 会话里的原文（共 {{ preview.text_chars }} 字）</span>
            <span v-if="layerLabel">{{ layerLabel }}</span>
          </div>
          <pre
            class="overflow-auto whitespace-pre-wrap break-all rounded-sm border border-border/60 bg-background/60 p-2 font-mono text-[11px] leading-relaxed text-foreground/90"
            :class="textExpanded ? 'max-h-72' : 'line-clamp-3'"
            :data-expanded="textExpanded ? 'true' : 'false'"
            data-testid="gui-wake-preview-text"
          >{{ preview.text }}</pre>
          <button
            v-if="textLong"
            type="button"
            :class="[linkBtn, 'inline-flex items-center gap-0.5']"
            :aria-expanded="textExpanded"
            data-testid="gui-wake-preview-text-toggle"
            @click="textExpanded = !textExpanded"
          >
            <ChevronDown v-if="textExpanded" class="size-3" aria-hidden="true" /><ChevronRight v-else class="size-3" aria-hidden="true" />{{ textExpanded ? '收起全文' : '展开全文' }}
          </button>
          <p class="flex items-start gap-1.5 text-[11px] leading-relaxed text-amber-700 dark:text-amber-400" data-testid="gui-wake-text-warning">
            <AlertTriangle class="mt-px size-3.5 shrink-0" aria-hidden="true" />
            <span v-if="action === 'new'">
              这段文字会作为<b class="font-medium">新会话的第一条用户消息</b>发出，并会在 Cursor 里<b class="font-medium">真的创建一个会话、产生模型用量</b>，发出去就收不回来。
              新会话会落在哪个目录、分支与环境，这个页面<b class="font-medium">没有验证过</b>：以 Cursor 窗口里实际的样子为准。
            </span>
            <span v-else>这段文字会作为<b class="font-medium">一条用户消息</b>出现在那个真实的对话里，发出去就收不回来。</span>
          </p>
          <ul v-if="shownWarnings.length" class="space-y-1" data-testid="gui-wake-warnings">
            <li v-for="w in shownWarnings" :key="w" class="text-[11px] leading-relaxed text-amber-700 dark:text-amber-400">{{ w }}</li>
          </ul>
        </section>

        <!-- 运行前检查（可选）：结果收得很紧，说明与技术细节折起来，不把发送按钮推远（G2） -->
        <section class="space-y-2" data-testid="gui-wake-checks">
          <h3 class="text-xs font-semibold text-foreground">运行前检查（可选）</h3>

          <div class="space-y-1.5">
            <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
              <Button type="button" size="sm" variant="outline" class="h-7 gap-1 text-[11px]" :disabled="!target || probing || busy || dirty" data-testid="gui-wake-probe" @click="probe">
                <Loader2 v-if="probing" class="size-3 animate-spin" aria-hidden="true" />
                <Eye v-else class="size-3" aria-hidden="true" />
                {{ probing ? '探查中…' : '只读探查窗口' }}
              </Button>
              <span class="text-[11px] text-muted-foreground">让那台主机读一遍 Cursor 窗口的状态：不输入、不点击。</span>
            </div>
            <p v-if="probeError" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="gui-wake-probe-error">{{ probeError }}</p>
            <div v-if="probeView" class="space-y-1 rounded-sm border px-3 py-2" :class="TONE_BOX[probeView.tone]" role="status" :data-tone="probeView.tone" data-testid="gui-wake-probe-result">
              <ul class="space-y-0.5 text-[11px] leading-relaxed">
                <li v-for="(l, idx) in probeView.lines" :key="idx">{{ l }}</li>
              </ul>
              <template v-if="probeView.details.length">
                <button
                  type="button"
                  :class="[linkBtn, 'inline-flex items-center gap-0.5 text-current opacity-80']"
                  :aria-expanded="probeDetailsOpen"
                  data-testid="gui-wake-probe-details-toggle"
                  @click="probeDetailsOpen = !probeDetailsOpen"
                >
                  <ChevronDown v-if="probeDetailsOpen" class="size-3" aria-hidden="true" /><ChevronRight v-else class="size-3" aria-hidden="true" />详情
                </button>
                <ul v-if="probeDetailsOpen" class="space-y-0.5 text-[11px] leading-relaxed" data-testid="gui-wake-probe-details">
                  <li v-for="(d, idx) in probeView.details" :key="idx">{{ d }}</li>
                </ul>
              </template>
            </div>
          </div>

          <!-- 新建会话就绪度：只在「新开会话」且目标配了仓库分组时出现（G3） -->
          <div v-if="readyShown" class="space-y-1.5" data-testid="gui-wake-ready-block">
            <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
              <Button
                type="button"
                size="sm"
                variant="outline"
                class="h-7 gap-1 text-[11px]"
                :disabled="!target || readyLoading || probing || busy || dirty"
                data-testid="gui-wake-ready"
                @click="checkReadiness"
              >
                <Loader2 v-if="readyLoading" class="size-3 animate-spin" aria-hidden="true" />
                <ListChecks v-else class="size-3" aria-hidden="true" />
                {{ readyLoading ? '检查中…' : '检查新建会话就绪度' }}
              </Button>
              <span class="text-[11px] text-muted-foreground" data-testid="gui-wake-ready-hint">只读；这是新开会话的前置检查：全部就绪才放行发送。</span>
              <button
                type="button"
                :class="[linkBtn, 'inline-flex items-center gap-0.5']"
                :aria-expanded="readyHelpOpen"
                data-testid="gui-wake-ready-help-toggle"
                @click="readyHelpOpen = !readyHelpOpen"
              >
                <ChevronDown v-if="readyHelpOpen" class="size-3" aria-hidden="true" /><ChevronRight v-else class="size-3" aria-hidden="true" />说明
              </button>
            </div>
            <p v-if="readyHelpOpen" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="gui-wake-ready-help">
              问的是：现在若要在 {{ targetRepo }} 下新建会话，会不会在点发送之前就被拒绝。目标换了主机或仓库分组、或发送过一次之后，旧结果作废，要重新检查。
              在那台主机上运行 relaymesh-agent gui-wake check --repo … 能看到同样的结果。
            </p>
            <p v-if="readyError" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="gui-wake-ready-error">{{ readyError }}</p>
            <div
              v-if="readyView"
              class="space-y-1.5 rounded-sm border border-border/70 bg-muted/10 px-3 py-2"
              role="status"
              :data-tone="readyView.tone"
              data-testid="gui-wake-ready-result"
            >
              <p class="flex items-center gap-1.5 text-[11px] font-semibold" :class="TONE_TEXT[readyView.tone]">
                <CircleCheck v-if="readyView.tone === 'ok'" class="size-3.5 shrink-0" aria-hidden="true" />
                <AlertTriangle v-else-if="readyView.tone === 'warn'" class="size-3.5 shrink-0" aria-hidden="true" />
                <CircleX v-else class="size-3.5 shrink-0" aria-hidden="true" />
                {{ readyView.title }}
              </p>
              <p v-if="readyView.advice" class="text-[11px] leading-relaxed text-foreground" data-testid="gui-wake-ready-advice">→ {{ readyView.advice }}</p>
              <ul v-if="readyView.lights.length" class="space-y-1" data-testid="gui-wake-ready-lights">
                <li v-for="l in readyView.lights" :key="l.id" class="text-[11px] leading-relaxed" :data-light="l.id" :data-state="l.state">
                  <span class="flex items-start gap-1.5">
                    <CircleCheck v-if="l.state === 'ok'" class="mt-px size-3.5 shrink-0 text-emerald-600 dark:text-emerald-400" aria-label="通过" />
                    <CircleX v-else-if="l.state === 'fail'" class="mt-px size-3.5 shrink-0 text-destructive" aria-label="没通过" />
                    <CircleHelp v-else class="mt-px size-3.5 shrink-0 text-amber-600 dark:text-amber-400" aria-label="读不出来" />
                    <span :class="l.state === 'fail' ? 'text-destructive' : l.state === 'ok' ? 'text-muted-foreground' : 'text-amber-700 dark:text-amber-400'">
                      {{ l.label }}<template v-if="l.detail">：{{ l.detail }}</template>
                    </span>
                  </span>
                  <span v-if="l.advice" class="ml-5 block text-foreground/80" :data-advice="l.id">→ {{ l.advice }}</span>
                </li>
              </ul>
              <button
                v-if="readyView.footer.length || readyView.note"
                type="button"
                :class="[linkBtn, 'inline-flex items-center gap-0.5']"
                :aria-expanded="readyDetailsOpen"
                data-testid="gui-wake-ready-details-toggle"
                @click="readyDetailsOpen = !readyDetailsOpen"
              >
                <ChevronDown v-if="readyDetailsOpen" class="size-3" aria-hidden="true" /><ChevronRight v-else class="size-3" aria-hidden="true" />详情
              </button>
              <div v-if="readyDetailsOpen" class="space-y-1" data-testid="gui-wake-ready-details">
                <ul v-if="readyView.footer.length" class="space-y-0.5 text-[11px] leading-relaxed text-muted-foreground" data-testid="gui-wake-ready-footer">
                  <li v-for="(f, idx) in readyView.footer" :key="idx">{{ f }}</li>
                </ul>
                <p class="text-[11px] leading-relaxed text-muted-foreground">{{ readyView.note }}</p>
              </div>
            </div>
          </div>
        </section>
      </div>

      <!-- 底栏：固定在面板底部（G10），只有上面的正文滚动。先写结果与原因，再是确认与「发送一次」；
           它是 flex 列里的一行，没有 sticky、没有负边距，所以不会和面板底边错位（G8）。 -->
      <div class="shrink-0 space-y-2 border-t border-border/70 bg-card px-5 py-3" data-testid="gui-wake-footer">
        <p v-if="changedNote" class="rounded-sm border px-3 py-2 text-[11px] leading-relaxed" :class="TONE_BOX.warn" role="alert" data-testid="gui-wake-changed">{{ changedNote }}</p>

        <div
          v-if="outcome"
          class="max-h-40 space-y-1 overflow-y-auto rounded-sm border px-3 py-2"
          :class="TONE_BOX[outcome.tone]"
          role="status"
          :data-tone="outcome.tone"
          :data-outcome="outcomeKind"
          data-testid="gui-wake-outcome"
        >
          <p class="flex items-center gap-1.5 text-[11px] font-semibold">
            <CircleCheck v-if="outcome.tone === 'ok'" class="size-3.5 shrink-0" aria-hidden="true" />
            <AlertTriangle v-else class="size-3.5 shrink-0" aria-hidden="true" />
            {{ outcome.title }}
          </p>
          <ul class="space-y-0.5 text-[11px] leading-relaxed">
            <li v-for="(l, idx) in outcome.lines" :key="idx">{{ l }}</li>
          </ul>
        </div>

        <ul v-if="issueList.length" class="max-h-24 space-y-1 overflow-y-auto" role="alert" data-testid="gui-wake-issues">
          <li v-for="i in issueList" :key="i.code" class="text-[11px] leading-relaxed text-destructive" :data-issue="i.code">{{ issueText(i) }}</li>
        </ul>

        <label class="flex items-start gap-2" :class="canConsent ? 'cursor-pointer' : 'cursor-not-allowed opacity-60'">
          <input v-model="consent" type="checkbox" class="mt-0.5 size-3.5 accent-primary" :class="canConsent ? 'cursor-pointer' : 'cursor-not-allowed'" :disabled="!canConsent" data-testid="gui-wake-consent" />
          <span class="text-[11px] leading-relaxed text-foreground" data-testid="gui-wake-consent-text">{{ consentText(action) }}</span>
        </label>
        <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
          <Button type="button" size="sm" class="h-8 gap-1 text-xs" :disabled="!gate.enabled" data-testid="gui-wake-send" @click="send">
            <Loader2 v-if="submitting" class="size-3.5 animate-spin" aria-hidden="true" />
            <Send v-else class="size-3.5" aria-hidden="true" />
            {{ sendLabel(action, submitting) }}
          </Button>
          <span v-if="cooldownLeft" class="text-[11px] text-muted-foreground" data-testid="gui-wake-cooldown">冷却中，还要 {{ cooldownLeft }}；不要连点。</span>
        </div>
        <p v-if="gateReason" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="gui-wake-gate-reason">
          {{ gateReason }}
          <button v-if="dirty" type="button" :class="[linkBtn, 'ml-1 text-primary']" data-testid="gui-wake-dirty-link" @click="goSettings">去保存</button>
        </p>
      </div>
    </template>

    <!-- ===================== 目标设置 ===================== -->
    <template v-else>
      <div class="min-h-0 flex-1 space-y-4 overflow-y-auto px-5 py-4 [&>*]:min-w-0" data-testid="gui-wake-targets">
        <p v-if="cfgError" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="gui-wake-config-error">读取目标设置失败：{{ cfgError }}</p>

        <div class="flex items-center justify-between gap-2">
          <h3 class="text-xs font-semibold text-foreground">唤醒目标</h3>
          <span v-if="dirty" class="text-[10px] text-amber-700 dark:text-amber-400" data-testid="gui-wake-dirty">有还没保存的修改</span>
        </div>

        <label class="block space-y-1">
          <span class="text-[11px] font-medium text-foreground">装着 Cursor 的主机</span>
          <select
            v-model="draft.host"
            :disabled="busy || !cfg"
            :aria-invalid="!!shownErrors.host"
            :class="[fieldClass, borderOf(shownErrors.host), 'h-8 cursor-pointer']"
            data-testid="gui-wake-host"
          >
            <option value="" disabled>{{ cfg ? '选择一台主机' : '正在读取…' }}</option>
            <option v-for="c in choices" :key="c.code" :value="c.code" :data-online="c.online ? 'true' : 'false'">{{ c.label }}</option>
          </select>
          <span v-if="shownErrors.host" class="block text-[11px] text-destructive" role="alert" data-testid="gui-wake-error-host">{{ shownErrors.host }}</span>
          <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">
            常见情形是一台 Windows 桌面（Cursor 开着「Agents」窗口），不是项目所在的 Linux 主机；那台主机的 Agent 要在本机同意文件里允许 GUI 唤醒，这里只决定「往哪台送」。
          </span>
        </label>

        <label class="block space-y-1">
          <span class="text-[11px] font-medium text-foreground">仓库分组（新开会话必填，续聊可选）</span>
          <input
            v-model="draft.repo"
            type="text"
            autocomplete="off"
            spellcheck="false"
            placeholder="repo:github.com/owner/name；新开会话必填，续聊可以留空"
            :disabled="busy || !cfg"
            :aria-invalid="!!shownErrors.repo"
            :class="[fieldClass, borderOf(shownErrors.repo), 'h-8 font-mono']"
            data-testid="gui-wake-repo"
          />
          <span v-if="shownErrors.repo" class="block text-[11px] text-destructive" role="alert" data-testid="gui-wake-error-repo">{{ shownErrors.repo }}</span>
          <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">
            Cursor 侧栏里的仓库分组。续聊：填了就会核对会话行所在的分组，对不上就不发；新开会话：就是在这个分组下点「New Agent」。
          </span>
        </label>

        <!-- 高级：文字来源（默认收起，G1） -->
        <div class="space-y-1.5">
          <button
            type="button"
            :class="[linkBtn, 'inline-flex items-center gap-1']"
            :aria-expanded="advancedOpen"
            data-testid="gui-wake-advanced-toggle"
            @click="advancedOpen = !advancedOpen"
          >
            <ChevronDown v-if="advancedOpen" class="size-3" aria-hidden="true" /><ChevronRight v-else class="size-3" aria-hidden="true" />高级：唤醒词的文字来源<span class="text-foreground/70">（{{ textModeLabel }}）</span>
          </button>
          <div v-if="advancedOpen" class="space-y-1.5" role="radiogroup" aria-label="唤醒词的文字来源" data-testid="gui-wake-advanced">
            <label class="flex cursor-pointer items-start gap-2">
              <input v-model="draft.textMode" type="radio" value="template" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="busy || !cfg" data-testid="gui-wake-mode-template" />
              <span class="text-[11px] leading-relaxed text-muted-foreground">
                <b class="font-medium text-foreground">唤醒词模板（默认）</b>：与会话页「运行」那条 CLI 路径同一套文字与变量（设置 › 会话规范 › 唤醒词 里可改）。
              </span>
            </label>
            <label class="flex cursor-pointer items-start gap-2">
              <input v-model="draft.textMode" type="radio" value="plain" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="busy || !cfg" data-testid="gui-wake-mode-plain" />
              <span class="text-[11px] leading-relaxed text-muted-foreground">
                <b class="font-medium text-foreground">只发一句「继续」</b>：最短；没有接入 RelayMesh 的指引，只适合对话本来就接着在跑的会话；不能用于新开会话。
              </span>
            </label>
          </div>
        </div>
      </div>

      <!-- 底栏：保存范围 + 一个保存按钮 + 删除（G11） -->
      <div class="shrink-0 space-y-2 border-t border-border/70 bg-card px-5 py-3" data-testid="gui-wake-settings-footer">
        <div class="space-y-1" role="radiogroup" aria-label="保存到哪里">
          <label class="flex cursor-pointer items-start gap-2">
            <input v-model="scope" type="radio" value="own" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="busy || !cfg" data-testid="gui-wake-scope-own" />
            <span class="text-[11px] leading-relaxed text-muted-foreground"><b class="font-medium text-foreground">仅这个会话</b>：只对这个会话生效，优先于默认目标。</span>
          </label>
          <label class="flex cursor-pointer items-start gap-2">
            <input v-model="scope" type="radio" value="default" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="busy || !cfg" data-testid="gui-wake-scope-default" />
            <span class="text-[11px] leading-relaxed text-muted-foreground"><b class="font-medium text-foreground">默认目标</b>：没有专属目标的会话都用它。</span>
          </label>
        </div>
        <div class="flex flex-wrap items-center gap-x-3 gap-y-1.5">
          <Button type="button" size="sm" class="h-8 gap-1 text-xs" :disabled="busy || !cfg" data-testid="gui-wake-save" @click="save">
            <Loader2 v-if="savingTarget" class="size-3.5 animate-spin" aria-hidden="true" />
            {{ scope === 'own' ? '保存为这个会话的目标' : '保存为默认目标' }}
          </Button>
          <button v-if="dirty" type="button" :class="linkBtn" :disabled="busy" data-testid="gui-wake-revert" @click="revert">还原</button>
          <button v-if="own" type="button" :class="[linkBtn, 'hover:text-destructive']" :disabled="busy" data-testid="gui-wake-delete-own" @click="deleteOwn">删除这个会话的目标</button>
          <button v-if="hasDefault" type="button" :class="[linkBtn, 'hover:text-destructive']" :disabled="busy" data-testid="gui-wake-clear-default" @click="clearDefault">清除默认目标</button>
        </div>
        <p class="text-[11px] leading-relaxed text-muted-foreground">保存与删除需要刚刚解锁（目标决定唤醒词被输进哪台主机上的 Cursor）。</p>
        <p v-if="targetMsg" class="text-[11px] leading-relaxed text-emerald-700 dark:text-emerald-400" role="status" data-testid="gui-wake-target-msg">
          {{ targetMsg }}
          <button type="button" :class="[linkBtn, 'ml-1 text-primary']" data-testid="gui-wake-back-to-run" @click="goRun">去「运行」</button>
        </p>
        <p v-if="targetErr" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="gui-wake-target-error">{{ targetErr }}</p>
      </div>
    </template>
  </div>
</template>
