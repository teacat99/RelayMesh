<script setup lang="ts">
// 会话页「GUI 唤醒」弹窗（#300，后端是 #295）：把唤醒词输进装着 Cursor 的那台主机上 Cursor「Agents」窗口里的这个会话（续聊）。
//
// 它会让一条「用户消息」出现在一个真实的对话里，所以弹窗把「会发生什么」摆在点之前，并且只在人点「发送一次」时才发生一次：
//   - 目标设置：哪台主机（下拉里标着在线状态）、可选的仓库分组、文字来源；可存成这个会话的专属目标、设成默认目标、删除；
//     写入整份配置需要刚刚解锁，写之前会重新读一遍服务端现状，只改这一条，不会盖掉别处的修改；
//   - 预览：弹窗一打开就按服务端真正发送时同一份检查算好——目标、会话编号、将要输入的原文、不能发送的原因与提醒；
//   - 只读探查：让那台主机读一遍 Cursor 窗口的状态（不输入、不点击）；
//   - 发送一次：要勾选确认、要刚刚解锁；输完密码之后、真正发之前再读一遍预览，会话 / 文字 / 主机变了就不发；
//     结果只有 已发送 / 没有发送 / 不确定 三种说法，「不确定」永不重试，要人去那台机器的窗口里核对。
// 本期不做：新开会话、自动 / 定时 / 批量、回退到 CLI 唤醒、MCP 工具。闸门（总闸、暂停、主机授权、速率、冷却、对话守卫）都在服务端。
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { AlertTriangle, CircleCheck, Eye, Loader2, MousePointerClick, Send } from 'lucide-vue-next'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import Button from '@/components/ui/button/Button.vue'
import {
  TerminalApiError,
  UnlockCancelled,
  terminalApi,
  toApiError,
  type GuiWakeConfig,
  type GuiWakePreview,
  type GuiWakeResult,
} from '@/api/terminal'
import { useTerminalStore } from '@/stores/terminal'
import {
  blankTargetDraft,
  classifyRunFailure,
  clearDefaultTarget,
  cooldownUntilAfter,
  failureView,
  guiHostChoices,
  hasDraftErrors,
  issueText,
  loadLock,
  outcomeView,
  ownTarget,
  previewChanges,
  previewFingerprint,
  probeSummary,
  removeOwnTarget,
  remainingText,
  sameDraft,
  savedDraft,
  saveLock,
  sendGate,
  setDefaultTarget,
  shortConv,
  targetSourceLabel,
  textLayerLabel,
  upsertOwnTarget,
  validateTargetDraft,
  type DraftErrors,
  type Mutation,
  type OutcomeView,
  type TargetDraft,
  type Tone,
} from '@/lib/terminal/guiWake'

const props = defineProps<{ workflowId: string }>()
const open = defineModel<boolean>('open', { required: true })

const terminal = useTerminalStore()

function storage(): Storage | null {
  try {
    return typeof sessionStorage === 'undefined' ? null : sessionStorage
  } catch {
    return null // 隐私模式 / 被禁用：当作没有
  }
}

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

const errors = computed(() => validateTargetDraft(draft))
const dirty = computed(() => !sameDraft(draft, baseline.value))
const own = computed(() => ownTarget(cfg.value, props.workflowId))
const hasDefault = computed(() => !!cfg.value?.default)
const choices = computed(() => guiHostChoices(terminal.hosts, draft.host))
const shownErrors = computed<DraftErrors>(() => (targetSubmitted.value ? errors.value : {}))

function resetDraft() {
  const d = savedDraft(cfg.value, props.workflowId)
  Object.assign(draft, d)
  baseline.value = { ...d }
  targetSubmitted.value = false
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
const deleteOwn = () => applyMutation('已删除这个会话的目标。', false, c => removeOwnTarget(c, props.workflowId))
const clearDefault = () => applyMutation('已清除默认目标。', false, c => clearDefaultTarget(c))
function revert() {
  resetDraft()
  targetErr.value = ''
  targetMsg.value = ''
}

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
    const r = await terminalApi.guiWakePreview({ workflow_id: props.workflowId, action: 'resume' })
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
const issues = computed(() => preview.value?.issues ?? [])
const warnings = computed(() => preview.value?.warnings ?? [])

// ---- 只读探查 ----
const probing = ref(false)
const probeResult = ref<GuiWakeResult | null>(null)
const probeError = ref('')
const probeView = computed(() => (probeResult.value ? probeSummary(probeResult.value, preview.value?.conversation_id) : null))

async function probe() {
  const p = preview.value
  const host = p?.target?.host
  if (!p || !host || probing.value) return
  probing.value = true
  probeResult.value = null
  probeError.value = ''
  try {
    const r = await terminalApi.guiWakeProbe({ host, conv: p.conversation_id || undefined })
    probeResult.value = r.result
  } catch (e) {
    probeError.value = toApiError(e).message
  } finally {
    probing.value = false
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
  saveLock(storage(), props.workflowId, lockedUntil.value)
  startTicker()
}

const gateInput = (consentValue: boolean) => ({
  preview: preview.value,
  loading: previewLoading.value,
  submitting: submitting.value,
  dirty: dirty.value,
  consent: consentValue,
  lockedUntil: lockedUntil.value,
  now: now.value,
})
const gate = computed(() => sendGate(gateInput(consent.value)))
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
  const checked = previewFingerprint(preview.value) // 人看过并确认的那一份
  submitting.value = true
  outcome.value = null
  outcomeKind.value = ''
  changedNote.value = ''
  // 最后一次核对有没有做完：做完了才可能已经发出请求（用对象装着，免得被当成永远是 false 的常量）
  const flow = { guardPassed: false }
  try {
    const result = await terminal.runGuiWake({ workflow_id: props.workflowId, action: 'resume' }, async () => {
      // 解锁完成之后、真正发之前：再读一遍预览，和人看过的对一遍；变了或现在不能发就不发（每次尝试都做，含解锁后的重试）
      flow.guardPassed = false
      const fresh = (await terminalApi.guiWakePreview({ workflow_id: props.workflowId, action: 'resume' })).preview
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
        outcome.value = failureView(err)
        outcomeKind.value = kind
        if (kind === 'unknown') lockFor('unknown')
      }
    }
  } finally {
    consent.value = false
    submitting.value = false
    // 服务端的状态已经变了（冷却、会话状态、记录）：预览读新
    void refreshPreview()
  }
}

// ---- 生命周期 ----
function resetAll() {
  cfg.value = null
  Object.assign(draft, blankTargetDraft())
  baseline.value = blankTargetDraft()
  cfgError.value = ''
  unsupported.value = false
  targetSubmitted.value = false
  savingTarget.value = false
  targetMsg.value = ''
  targetErr.value = ''
  preview.value = null
  previewError.value = ''
  previewLoading.value = false
  probing.value = false
  probeResult.value = null
  probeError.value = ''
  consent.value = false
  submitting.value = false
  outcome.value = null
  outcomeKind.value = ''
  changedNote.value = ''
}

async function init() {
  resetAll()
  const n = ++initSeq
  lockedUntil.value = loadLock(storage(), props.workflowId)
  now.value = Date.now()
  if (lockedUntil.value > now.value) startTicker()
  void ensureHosts()
  const ok = await loadConfig()
  if (n !== initSeq) return
  if (ok) resetDraft()
  await refreshPreview()
}

watch(
  open,
  v => {
    if (v) void init()
    else {
      initSeq++
      previewSeq++ // 关了之后到的结果丢掉
      stopTicker()
    }
  },
  { immediate: true },
)
onBeforeUnmount(() => {
  initSeq++
  previewSeq++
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
const sourceNote = computed(() => targetSourceLabel(target.value?.source))
const busy = computed(() => savingTarget.value || submitting.value)
</script>

<template>
  <Dialog v-model:open="open">
    <DialogContent class="max-w-xl gap-3 p-5 [&>*]:min-w-0" data-testid="gui-wake-dialog" :data-submitting="submitting ? 'true' : 'false'">
      <div class="space-y-1 pr-6">
        <DialogTitle class="flex items-center gap-2 text-sm font-semibold">
          <MousePointerClick class="size-4 text-primary" aria-hidden="true" />
          <span class="min-w-0 truncate">GUI 唤醒（续聊）</span>
        </DialogTitle>
        <DialogDescription class="text-xs leading-relaxed text-muted-foreground">
          把唤醒词输进<b class="font-medium text-foreground">装着 Cursor 的那台主机</b>上 Cursor「Agents」窗口里的这个会话，并点发送。
          它会作为<b class="font-medium text-foreground">一条用户消息出现在真实的对话里</b>；只在你点「发送一次」时发生一次，不会自动或定时触发。
        </DialogDescription>
      </div>

      <p
        v-if="unsupported"
        class="rounded-sm border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-[11px] leading-relaxed text-amber-700 dark:text-amber-400"
        role="alert"
        data-testid="gui-wake-unsupported"
      >
        这台 Hub 的版本还不支持「GUI 唤醒」，请先升级 Hub。
      </p>

      <template v-else>
        <p v-if="cfgError" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="gui-wake-config-error">读取目标设置失败：{{ cfgError }}</p>

        <!-- 目标设置 -->
        <section class="space-y-2 rounded-sm border border-border/60 bg-muted/10 px-3 py-2.5" data-testid="gui-wake-targets">
          <div class="flex items-center justify-between gap-2">
            <h3 class="text-[11px] font-semibold text-foreground">目标设置</h3>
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
            <span class="text-[11px] font-medium text-foreground">仓库分组（可选）</span>
            <input
              v-model="draft.repo"
              type="text"
              autocomplete="off"
              spellcheck="false"
              placeholder="repo:github.com/owner/name；续聊可以留空"
              :disabled="busy || !cfg"
              :aria-invalid="!!shownErrors.repo"
              :class="[fieldClass, borderOf(shownErrors.repo), 'h-8 font-mono']"
              data-testid="gui-wake-repo"
            />
            <span v-if="shownErrors.repo" class="block text-[11px] text-destructive" role="alert" data-testid="gui-wake-error-repo">{{ shownErrors.repo }}</span>
            <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">Cursor 侧栏里这个会话所在的仓库分组；填了就会核对会话行所在的分组，对不上就不发。</span>
          </label>

          <div class="space-y-1.5" role="radiogroup" aria-label="唤醒词的文字来源">
            <span class="text-[11px] font-medium text-foreground">文字来源</span>
            <label class="flex cursor-pointer items-start gap-2">
              <input v-model="draft.textMode" type="radio" value="template" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="busy || !cfg" data-testid="gui-wake-mode-template" />
              <span class="text-[11px] leading-relaxed text-muted-foreground">
                <b class="font-medium text-foreground">唤醒词模板（默认）</b>：与会话页「运行」那条 CLI 路径同一套文字与变量（设置里的「会话提示词」可改）。
              </span>
            </label>
            <label class="flex cursor-pointer items-start gap-2">
              <input v-model="draft.textMode" type="radio" value="plain" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="busy || !cfg" data-testid="gui-wake-mode-plain" />
              <span class="text-[11px] leading-relaxed text-muted-foreground">
                <b class="font-medium text-foreground">只发一句「继续」</b>：最短；没有接入 RelayMesh 的指引，只适合对话本来就接着在跑的会话。
              </span>
            </label>
          </div>

          <div class="flex flex-wrap items-center gap-2 pt-0.5">
            <Button type="button" size="sm" variant="outline" class="h-7 gap-1 text-[11px]" :disabled="busy || !cfg" data-testid="gui-wake-save-own" @click="saveOwn">
              <Loader2 v-if="savingTarget" class="size-3 animate-spin" aria-hidden="true" />
              保存为这个会话的目标
            </Button>
            <Button type="button" size="sm" variant="outline" class="h-7 text-[11px]" :disabled="busy || !cfg" data-testid="gui-wake-save-default" @click="saveDefault">设为默认目标</Button>
            <button
              v-if="dirty"
              type="button"
              class="cursor-pointer text-[11px] text-muted-foreground underline-offset-2 transition-colors hover:text-foreground hover:underline disabled:opacity-60"
              :disabled="busy"
              data-testid="gui-wake-revert"
              @click="revert"
            >还原</button>
            <button
              v-if="own"
              type="button"
              class="cursor-pointer text-[11px] text-muted-foreground underline-offset-2 transition-colors hover:text-destructive hover:underline disabled:opacity-60"
              :disabled="busy"
              data-testid="gui-wake-delete-own"
              @click="deleteOwn"
            >删除这个会话的目标</button>
            <button
              v-if="hasDefault"
              type="button"
              class="cursor-pointer text-[11px] text-muted-foreground underline-offset-2 transition-colors hover:text-destructive hover:underline disabled:opacity-60"
              :disabled="busy"
              data-testid="gui-wake-clear-default"
              @click="clearDefault"
            >清除默认目标</button>
          </div>
          <p class="text-[11px] leading-relaxed text-muted-foreground">保存与删除需要刚刚解锁（目标决定唤醒词被输进哪台主机上的 Cursor）。</p>
          <p v-if="targetMsg" class="text-[11px] leading-relaxed text-emerald-700 dark:text-emerald-400" role="status" data-testid="gui-wake-target-msg">{{ targetMsg }}</p>
          <p v-if="targetErr" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="gui-wake-target-error">{{ targetErr }}</p>
        </section>

        <!-- 预览与发送 -->
        <section class="space-y-2" data-testid="gui-wake-run">
          <div class="flex items-center justify-between gap-2">
            <h3 class="text-[11px] font-semibold text-foreground">唤醒</h3>
            <span v-if="previewLoading" class="inline-flex items-center gap-1 text-[10px] text-muted-foreground" data-testid="gui-wake-preview-loading">
              <Loader2 class="size-3 animate-spin" aria-hidden="true" />正在读取预览…
            </span>
          </div>
          <p v-if="previewError" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="gui-wake-preview-error">读取预览失败：{{ previewError }}</p>

          <template v-if="preview">
            <dl class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 rounded-sm border border-border/60 bg-muted/10 px-3 py-2 text-[11px] leading-relaxed" data-testid="gui-wake-preview">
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
                {{ preview.conversation_id ? shortConv(preview.conversation_id) : '（还没有：这个会话还没有对话编号）' }}
              </dd>
            </dl>

            <div v-if="preview.text" class="space-y-1" data-testid="gui-wake-preview-text-block">
              <div class="flex items-center justify-between text-[11px] text-muted-foreground">
                <span>将输入到 Cursor 会话里的原文（共 {{ preview.text_chars }} 字）</span>
                <span v-if="layerLabel">{{ layerLabel }}</span>
              </div>
              <pre
                class="max-h-40 overflow-auto whitespace-pre-wrap break-all rounded-sm border border-border/60 bg-background/60 p-2 font-mono text-[11px] leading-relaxed text-foreground/90"
                data-testid="gui-wake-preview-text"
              >{{ preview.text }}</pre>
              <p class="flex items-start gap-1.5 text-[11px] leading-relaxed text-amber-700 dark:text-amber-400" data-testid="gui-wake-text-warning">
                <AlertTriangle class="mt-px size-3.5 shrink-0" aria-hidden="true" />
                <span>这段文字会作为<b class="font-medium">一条用户消息</b>出现在那个真实的对话里，发出去就收不回来。</span>
              </p>
            </div>

            <ul v-if="warnings.length" class="space-y-1" data-testid="gui-wake-warnings">
              <li v-for="w in warnings" :key="w" class="text-[11px] leading-relaxed text-amber-700 dark:text-amber-400">{{ w }}</li>
            </ul>
            <ul v-if="issues.length" class="space-y-1" role="alert" data-testid="gui-wake-issues">
              <li v-for="i in issues" :key="i.code" class="text-[11px] leading-relaxed text-destructive" :data-issue="i.code">{{ issueText(i) }}</li>
            </ul>
          </template>

          <!-- 只读探查 -->
          <div class="space-y-1.5">
            <div class="flex flex-wrap items-center gap-2">
              <Button
                type="button"
                size="sm"
                variant="outline"
                class="h-7 gap-1 text-[11px]"
                :disabled="!target || probing || busy || dirty"
                data-testid="gui-wake-probe"
                @click="probe"
              >
                <Loader2 v-if="probing" class="size-3 animate-spin" aria-hidden="true" />
                <Eye v-else class="size-3" aria-hidden="true" />
                {{ probing ? '探查中…' : '只读探查窗口' }}
              </Button>
              <span class="text-[11px] text-muted-foreground">让那台主机读一遍 Cursor 窗口的状态：不输入、不点击，只记结果。</span>
            </div>
            <p v-if="probeError" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="gui-wake-probe-error">{{ probeError }}</p>
            <div v-if="probeView" class="rounded-sm border px-3 py-2" :class="TONE_BOX[probeView.tone]" role="status" :data-tone="probeView.tone" data-testid="gui-wake-probe-result">
              <ul class="space-y-0.5 text-[11px] leading-relaxed">
                <li v-for="(l, idx) in probeView.lines" :key="idx">{{ l }}</li>
              </ul>
            </div>
          </div>

          <!-- 确认与发送 -->
          <div class="space-y-2 rounded-sm border border-border/70 bg-card px-3 py-2.5">
            <label class="flex items-start gap-2" :class="canConsent ? 'cursor-pointer' : 'cursor-not-allowed opacity-60'">
              <input v-model="consent" type="checkbox" class="mt-0.5 size-3.5 accent-primary" :class="canConsent ? 'cursor-pointer' : 'cursor-not-allowed'" :disabled="!canConsent" data-testid="gui-wake-consent" />
              <span class="text-[11px] leading-relaxed text-foreground">我已核对上面的会话、文字与主机，并且人在那台机器前（发送时会在那台机器上操作 Cursor 窗口）。</span>
            </label>
            <div class="flex flex-wrap items-center gap-2">
              <Button type="button" size="sm" class="h-8 gap-1 text-xs" :disabled="!gate.enabled" data-testid="gui-wake-send" @click="send">
                <Loader2 v-if="submitting" class="size-3.5 animate-spin" aria-hidden="true" />
                <Send v-else class="size-3.5" aria-hidden="true" />
                {{ submitting ? '发送中…（最多等 1 分钟）' : '发送一次（续聊）' }}
              </Button>
              <span v-if="cooldownLeft" class="text-[11px] text-muted-foreground" data-testid="gui-wake-cooldown">冷却中，还要 {{ cooldownLeft }}</span>
            </div>
            <p v-if="gate.reason" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="gui-wake-gate-reason">{{ gate.reason }}</p>
          </div>

          <p v-if="changedNote" class="rounded-sm border px-3 py-2 text-[11px] leading-relaxed" :class="TONE_BOX.warn" role="alert" data-testid="gui-wake-changed">{{ changedNote }}</p>

          <div
            v-if="outcome"
            class="space-y-1 rounded-sm border px-3 py-2"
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
        </section>
      </template>

      <div class="sticky bottom-0 z-10 -mx-5 -mb-5 flex items-center justify-end gap-2 border-t border-border/70 bg-card px-5 py-3">
        <Button type="button" variant="ghost" size="sm" class="h-8 text-xs" data-testid="gui-wake-close" @click="open = false">关闭</Button>
      </div>
    </DialogContent>
  </Dialog>
</template>
