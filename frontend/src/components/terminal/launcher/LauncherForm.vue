<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useDebounceFn } from '@vueuse/core'
import { Cpu, History, Loader2, Pin, Play, Sparkles, SquareTerminal } from 'lucide-vue-next'
import Button from '../../ui/button/Button.vue'
import WakePreview from '../../feedback/WakePreview.vue'
import { terminalApi, toApiError } from '../../../api/terminal'
import type {
  HostView,
  LauncherAfterNew,
  LauncherCommandPreview,
  LauncherEngine,
  LauncherPreviewRequest,
  LauncherRun,
  LauncherSource,
  SdkKeySource,
  SdkMcp,
  SdkMode,
  TerminalLauncher,
} from '../../../api/terminal'
import { wakePromptsApi, type WakeSessionInfo } from '../../../api/wakePrompts'
import { hostTitle, runLimitText, shortCode } from '../../../lib/terminal/format'
import { wakeLayerHint, wakeLayerLabel, wakeSessionNote } from '../../../lib/wakePrompts'
import {
  applyPrefillValues,
  clearPrefill,
  prefillBanner,
  prefillNote,
  prefillValuesOf,
  reconcilePrefill,
  visibleMarks,
  type Prefill,
  type PrefillField,
  type PrefillSession,
} from '../../../lib/terminal/launcherPrefill'
import {
  AUTO_RESUME_OK_DEFAULT_MINUTES,
  AUTO_RESUME_OK_MAX_MINUTES,
  RUN_LIMIT_UNITS,
  SDK_DEFAULT_BIN,
  SDK_NAME_MAX,
  SDK_PARAMS_MAX,
  SDK_RSS_DEFAULT_MB,
  SDK_RSS_MIN_MB,
  WIN_BIN_ENV_PREFIX_MSG,
  WIN_EXTRA_ARGS_MSG,
  charCount,
  collapseSpaces,
  dirAdvice,
  dirPlaceholder,
  draftEngine,
  draftSource,
  hasErrors,
  headlessBinHasEnvPrefix,
  hostPlatformOf,
  hostReadiness,
  isMacHost,
  isWindowsHost,
  launcherHosts,
  parseSdkParams,
  sdkKeySourceHint as sdkKeySourceHintFor,
  sdkMcpHint as sdkMcpHintFor,
  setDraftEngine,
  toLauncher,
  toRun,
  validateDraft,
  type DraftField,
  type LauncherDraft,
  type LauncherLimits,
} from '../../../lib/terminal/launcher'

/**
 * 预设的编辑表单：名字、主机、目录，加上「非交互续聊」预设（#126）的一组运行选项（没有命令，运行的命令由选项拼出来）。
 * 校验规则与服务端一致（lib/terminal/launcher.ts），
 * 没碰过的字段不提前报错；点了保存仍有问题的才把全部错误亮出来，并把光标送到第一个有问题的字段。
 * 保存（需要解锁）由外面做：表单只交出规整过的预设，外面失败时把原因通过 serverError 交回来就地显示。
 */
const props = defineProps<{
  draft: LauncherDraft
  isNew: boolean
  /** 新建时按来源预填过的记录（#393 A）：用来显示来源、在换主机 / 换引擎时重算没动过的字段；编辑已有预设时不给。 */
  prefill?: Prefill | null
  /** 从会话页进入时这个会话在哪台主机、哪个目录；重算预填时要用。 */
  prefillSession?: PrefillSession | null
  hosts: HostView[]
  /** 已保存的其他预设（用来查重名；不含正在编辑的这一条）。 */
  others: TerminalLauncher[]
  limits: LauncherLimits
  /** 自动续跑 24 小时内最多几次（Hub 设置里可调，默认 3）；只用来写在说明里。 */
  autoResumeMax: number
  saving: boolean
  serverError: string
}>()

const emit = defineEmits<{
  (e: 'save', l: TerminalLauncher, thenStart: boolean): void
  (e: 'cancel'): void
}>()

const form = reactive<LauncherDraft>({ ...props.draft })
watch(
  () => props.draft,
  d => Object.assign(form, d),
)

const touched = reactive<Record<DraftField, boolean>>({
  name: false, host: false, dir: false, bin: false, extraArgs: false, model: false, workflow: false, conversation: false, prompt: false, maxRun: false,
  autoResumeOk: false, sdkName: false, sdkParams: false, sdkRss: false,
})
const submitted = ref(false)

// ---------- 续聊预设的运行选项 ----------
// 交互式「终端」预设已经停用（#245）：表单只剩「非交互续聊」，新建时不再选类型。
const runPromptCount = computed(() => charCount(collapseSpaces(form.run.prompt ?? '')))
// 对话来源（#191）：新会话 / 最近会话 / 指定会话，三选一。草稿里没有来源（会话页「运行」那种）就是指定会话。
const runSource = computed<LauncherSource>(() => draftSource(form.run))
// 「新会话」（#176）用另一份默认提示词：它要让新开的智能体先接进这个工作流，而不是「恢复现场」；最近会话是续聊，用续聊的那份
const runPromptDefault = computed(() => (runSource.value === 'new' ? props.limits.runNewPromptDefault : props.limits.runPromptDefault))
// 预览这段正文发出去会是什么样（#232 D3）：续聊 / 新开对话是两类唤醒词；旧版 Hub 没有预览接口时不显示
const runWakeKind = computed(() => (runSource.value === 'new' ? 'new' : 'resume'))

// 提示词留空时实际生效的那一层（#393 B，Q337）：留空 = 跟随下一层，不是「复制一份」——所以输入框的占位、「以…为起点改写」的底稿
// 都要是 Hub 此刻真正会用的那份（会话「唤醒词」页签 → 设置里的全局覆盖 → 内置默认），并标明它来自哪一层；改了常驻里的唤醒词，这里跟着变。
// 读法与下面的「预览」同一个接口（留空 = 不带模板）；旧版 Hub 没有它时退回内置默认，和以前一样。
const wakeNow = ref<{ layer: string; template: string; kind: string; session?: WakeSessionInfo } | null>(null)
let wakeSeq = 0
async function loadWakeNow() {
  const mine = ++wakeSeq
  const kind = runWakeKind.value
  try {
    const res = await wakePromptsApi.preview({ kind, workflow_id: form.run?.workflow?.trim() || undefined })
    if (mine === wakeSeq) wakeNow.value = { layer: String(res.layer), template: res.template, kind, session: res.session }
  } catch {
    if (mine === wakeSeq) wakeNow.value = null
  }
}
const loadWakeNowSoon = useDebounceFn(() => void loadWakeNow(), 300)
watch([runWakeKind, () => form.run?.workflow], () => void loadWakeNowSoon())
onMounted(() => void loadWakeNow())
onBeforeUnmount(() => {
  wakeSeq++
})
const effectiveWake = computed(() => wakeNow.value ?? (runPromptDefault.value ? { layer: 'builtin', template: runPromptDefault.value } : null))
const effectiveWakeLabel = computed(() => (effectiveWake.value ? wakeLayerLabel(effectiveWake.value.layer) : ''))
const effectiveWakeHint = computed(() => (effectiveWake.value ? wakeLayerHint(effectiveWake.value.layer) : ''))
// 留空时跟随的是哪个会话（#410，Q360）：预设按它绑定的工作流编号找会话模板，编号对应的会话和你在常驻页里写唤醒词的那个
// 不是同一个时，光看到「内置默认」很难看出原因——这里写明会话的标题与编号、它有没有写这一格。
// 只有预览是针对当前这个编号、当前这一类（续聊 / 新开对话）算出来的才显示：刚改完编号或切了类型、预览还没回来的那一小段时间，
// 旧结果不能挂在新编号 / 新类型下面（否则会短暂地说出错误的「写了 / 没写」）；旧版 Hub 没有 session 就不显示。
const wakeSessionLine = computed(() => {
  const wf = form.run?.workflow?.trim() ?? ''
  const now = wakeNow.value
  const s = now?.session
  if (!wf || !now || !s || s.workflow_id !== wf || now.kind !== runWakeKind.value) return null
  return wakeSessionNote(runWakeKind.value, now.layer, s)
})
const useDefaultRunPrompt = () => {
  if (!form.run || !effectiveWake.value) return
  form.run.prompt = collapseSpaces(effectiveWake.value.template)
  touched.prompt = true
}
const runWakeNote =
  '预设里自己写的正文原样发出；内置默认之后，只有预设自己设了「最长运行时间」时，运行才会自动补一句本次的最长运行时间（想把它放在正文里的某个位置，写 %limit）。'
// 只有 Hub 认识「新会话」，或者这条预设本来就不是指定会话（回滚到旧版 Hub 后编辑，不能悄悄把它改掉）才显示三选一；
// 另外两种来源下对话编号输入框是藏起来的，藏着的内容不会被保存（见 lib/terminal/launcher.ts 的 toRun）
const showSourcePicker = computed(() => !!props.limits.runNewPromptDefault || runSource.value !== 'resume')
interface SourceOption { value: LauncherSource; label: string; hint: string; icon: typeof Sparkles }
const SOURCE_OPTIONS: readonly SourceOption[] = [
  { value: 'new', label: '新会话', hint: '新开一个对话，记下它的编号', icon: Sparkles },
  { value: 'continue', label: '最近会话', hint: '接着目录里最近的对话（--continue）', icon: History },
  { value: 'resume', label: '指定会话', hint: '固定编号，或跟随工作流最近的对话', icon: Pin },
]
// SDK 引擎只认自己建的对话（#396）：「指定会话」没固定编号时接着的是这个工作流里 SDK 记着的对话，不是编辑器 / CLI 汇报的最近对话。
const SDK_RESUME_HINT = '固定编号，或接着工作流里 SDK 记着的对话'
const sourceOptions = computed<readonly SourceOption[]>(() =>
  isSdk.value ? SOURCE_OPTIONS.map(o => (o.value === 'resume' ? { ...o, hint: SDK_RESUME_HINT } : o)) : SOURCE_OPTIONS,
)
function setSource(v: LauncherSource) {
  if (!form.run || form.run.source === v) return
  form.run.source = v
  if (v === 'new' && !form.run.afterNew) form.run.afterNew = 'remember'
}
// 「新会话」运行之后的去向（#559）
interface AfterNewOption { value: LauncherAfterNew; label: string; hint: string }
const AFTER_NEW_OPTIONS: readonly AfterNewOption[] = [
  { value: 'remember', label: '记下这次的对话编号，之后接着它（默认）', hint: '只新开这一次，之后点「运行」都接着它' },
  { value: 'continue', label: '切到「最近会话」', hint: '运行成功之后预设自动改成「最近会话」（--continue）；失败的运行不切换，下次仍是新会话' },
  { value: 'stay', label: '不切换', hint: '每次运行都新开一个对话，不接着上一次的' },
]
function setAfterNew(v: LauncherAfterNew) {
  if (form.run) form.run.afterNew = v
}
const runAfterNew = computed<LauncherAfterNew>(() => (form.run?.afterNew === 'stay' || form.run?.afterNew === 'continue' ? form.run.afterNew : 'remember'))
const createdByEnable = computed(() => form.run?.origin === 'enable_agent')

// ---------- 引擎：Cursor CLI / Cursor SDK（#384） ----------
// 预设可以选 Cursor SDK 做引擎：命令由主机上的垫片 relaymesh-sdk-agent 执行（命令行与 CLI 兼容），多出一组 SDK 专属开关。
// SDK 会话与 CLI 会话互不通用：换引擎时固定的对话编号接不上，所以清空它并说明（lib 里的 setDraftEngine）。
interface EngineOption { value: LauncherEngine; label: string; hint: string; icon: typeof Cpu }
const ENGINE_OPTIONS: readonly EngineOption[] = [
  { value: 'cli', label: 'Cursor CLI', hint: '主机上的 agent 命令（默认）', icon: SquareTerminal },
  { value: 'sdk', label: 'Cursor SDK', hint: '官方桥 + relaymesh-sdk-agent 垫片，命令行与 CLI 兼容', icon: Cpu },
]
const engine = computed<LauncherEngine>(() => (form.run ? draftEngine(form.run) : 'cli'))
const isSdk = computed(() => engine.value === 'sdk')
const product = computed(() => (isSdk.value ? 'Cursor SDK' : 'Cursor CLI'))
const decider = computed(() => (isSdk.value ? 'SDK 垫片' : 'Cursor CLI'))
const engineNote = ref('')
function setEngine(v: LauncherEngine) {
  if (!form.run || props.saving) return
  const { cleared } = setDraftEngine(form.run, v)
  engineNote.value = cleared ? '已清空「对话编号」：SDK 会话与 CLI 会话互不通用，原来的编号在另一个引擎里接不上。' : ''
}
// ---------- 首次创建的预填（#393 A，Q337） ----------
// 新建时主机、目录、工作流编号、模型、模型参数已经按来源预填好（lib/terminal/launcherPrefill.ts）；这里负责三件事：
// 在字段旁写明来源；表单里换主机 / 换引擎时，把「没动过的」字段按新条件重算（改过的一个字不覆盖）；一键清除。编辑已有预设时 applied 为空，什么都不做。
const applied = ref<Prefill | null>(props.isNew ? (props.prefill ?? null) : null)
watch(
  () => props.prefill,
  p => {
    applied.value = props.isNew ? (p ?? null) : null
  },
)
const prefillMarks = computed(() => visibleMarks(prefillValuesOf(form), applied.value))
const prefillNoteOf = (f: PrefillField) => {
  const m = prefillMarks.value[f]
  return m ? prefillNote(m) : ''
}
const prefillText = computed(() => prefillBanner(prefillMarks.value))
function reconcileForm() {
  if (!applied.value) return
  const r = reconcilePrefill(prefillValuesOf(form), applied.value, { engine: engine.value, launchers: props.others, hosts: props.hosts, session: props.prefillSession })
  applyPrefillValues(form, r.next)
  applied.value = r.applied
}
watch(() => form.host, reconcileForm)
watch(engine, reconcileForm)
function undoPrefill() {
  if (!applied.value || props.saving) return
  const first = launcherHosts(props.hosts)[0]?.machine_code ?? ''
  applyPrefillValues(form, clearPrefill(prefillValuesOf(form), applied.value, first))
  applied.value = null
}

const modelPlaceholder = computed(() =>
  isSdk.value ? '例如：claude-sonnet-5-5；档位写在下面的「模型参数」里；留空沿用对话原来的模型' : '例如：claude-sonnet-5-5-max；留空沿用对话原来的模型',
)
interface SdkOption<T extends string> { value: T; label: string; hint: string }
const SDK_MODE_OPTIONS: readonly SdkOption<SdkMode>[] = [
  { value: 'agent', label: '正常干活（agent）', hint: '默认：可以读写文件、运行命令。' },
  { value: 'plan', label: '规划模式（plan）', hint: '只出方案、不改文件；每次续聊都会带上这个模式。方案正文在运行输出的 createPlan 工具调用里，不一定是最后一句话。' },
]
// MCP 的说明不写死在选项里：它随下面的「设置层」开关变——设置层开着时 MCP 由设置层决定（垫片不再转发，下拉框置灰），见 lib/terminal/launcher.ts 的 sdkMcpHint。
// 新建预设默认「一个都不转」（#392：设置层默认开着，MCP 本来就由它决定）；旧预设里没写这一项的按「全部转发」显示（老行为不变）。
const SDK_MCP_OPTIONS: readonly { value: SdkMcp; label: string }[] = [
  { value: 'all', label: '全部转发' },
  { value: 'workflow', label: '只转 RelayMesh' },
  { value: 'off', label: '一个都不转（默认）' },
]
const sdkModeHint = computed(() => SDK_MODE_OPTIONS.find(o => o.value === (form.run?.sdk?.mode ?? 'agent'))?.hint ?? '')
// Cursor API Key 的来源（#384 二期）：默认「主机上的 Key」（新建与旧预设都是它，提交内容与存档一个字节都不变）；选「Hub 保管」才在命令里放一次性票据。
const SDK_KEY_SOURCE_OPTIONS: readonly { value: SdkKeySource; label: string }[] = [
  { value: 'host', label: '主机上的 Key（默认）' },
  { value: 'hub', label: 'Hub 保管的 Key' },
]
const sdkKeySourceHint = computed(() => sdkKeySourceHintFor(form.run?.sdk?.keySource))
// 设置层开着（默认）时 MCP 完全由设置层决定，「MCP 转发」不起作用：下拉框置灰、标签旁写「由设置层决定」（#384 Q331 a）。
const sdkSettingsOn = computed(() => form.run?.sdk?.settings !== false)
const sdkMcpHint = computed(() => sdkMcpHintFor(form.run?.sdk?.mcp, sdkSettingsOn.value))
const sdkParamsCount = computed(() => parseSdkParams(form.run?.sdk?.params).length)
const sdkNameCount = computed(() => charCount((form.run?.sdk?.name ?? '').trim()))

// ---------- 命令预览（#435） ----------
// 服务端按表单里填的主机、目录与运行选项拼出「点运行时会执行的那一行命令」：与真正的运行共用同一套校验与拼装，
// 所以额外参数落在命令的哪个位置、被怎么加了引号、写错了什么，这里看到的就是运行时的样子（预览不会和实际命令各拼一份）。
// 只读：不产生运行记录、不碰主机，登录即可。只发影响命令的那几项（提示词、续跑、时限这些改动不会触发重新计算）。
const cmdPreview = ref<LauncherCommandPreview | null>(null)
const cmdPreviewKey = ref('') // 这份预览是按哪份请求算出来的：和当前草稿的请求对不上就是过期的
const cmdPreviewLoading = ref(false)
const cmdPreviewFailed = ref('')
const cmdPreviewUnsupported = ref(false) // 旧版 Hub 没有这个接口（404）：整块不显示
let cmdPreviewSeq = 0

const previewRequest = computed<LauncherPreviewRequest>(() => {
  const t = toRun(form.run)
  const run: LauncherRun = { posture: t.posture, source: t.source }
  if (t.engine) run.engine = t.engine
  if (t.bin) run.bin = t.bin
  if (t.model) run.model = t.model
  if (t.conversation_id) run.conversation_id = t.conversation_id
  if (t.extra_args) run.extra_args = t.extra_args
  return { host: form.host.trim(), dir: form.dir.trim(), run }
})
const previewKey = computed(() => JSON.stringify(previewRequest.value))

async function loadCmdPreview() {
  const mine = ++cmdPreviewSeq
  const req = previewRequest.value
  const key = previewKey.value
  cmdPreviewLoading.value = true
  try {
    const res = await terminalApi.launcherPreview(req)
    if (mine !== cmdPreviewSeq) return // 又改了选项：这次的结果已经过期
    cmdPreview.value = res.preview
    cmdPreviewKey.value = key
    cmdPreviewFailed.value = ''
  } catch (e) {
    if (mine !== cmdPreviewSeq) return
    const err = toApiError(e)
    if (err.status === 404) cmdPreviewUnsupported.value = true
    else cmdPreviewFailed.value = err.message
  } finally {
    if (mine === cmdPreviewSeq) cmdPreviewLoading.value = false
  }
}
const loadCmdPreviewSoon = useDebounceFn(() => void loadCmdPreview(), 350)
watch(previewKey, () => {
  if (!cmdPreviewUnsupported.value) void loadCmdPreviewSoon()
})
onMounted(() => void loadCmdPreview())
onBeforeUnmount(() => {
  cmdPreviewSeq++
})
// 预览只有对得上当前草稿才算数：刚改完、预览还没回来的那一小段时间，旧结果里的 args_error 不能挂在新内容下面（命令本身先留着，免得每敲一个字闪一下，只是淡一点）。
const freshPreview = computed(() => (cmdPreview.value && cmdPreviewKey.value === previewKey.value ? cmdPreview.value : null))

const errors = computed(() => {
  const e = validateDraft(form, { limits: props.limits, others: props.others })
  // 可执行文件前面的环境变量前缀（#432）只有 Linux / macOS 主机认：选了 Windows 主机就在保存前提示（保存时服务端不看主机系统，运行时才会拒绝）。
  if (!e.bin && hostIsWindows.value && headlessBinHasEnvPrefix(form.run.bin.trim())) e.bin = WIN_BIN_ENV_PREFIX_MSG
  // 额外参数（#435）：Windows 主机同样在保存前提示；写法上的问题（拆不开、写了 Hub 自己拼进命令的参数……）由服务端的预览说明，
  // 预览对得上当前草稿才算数——没对上（刚改完、预览没回来、接口不可用）时，保存由服务端再校验一次，原因就地显示在表单下方。
  if (!e.extraArgs && form.run.extraArgs?.trim()) {
    if (hostIsWindows.value) e.extraArgs = WIN_EXTRA_ARGS_MSG
    else if (freshPreview.value?.args_error) e.extraArgs = freshPreview.value.args_error
  }
  return e
})
const shown = (f: DraftField) => (touched[f] || submitted.value ? errors.value[f] : undefined)
// 额外参数的错误随时可见（不等离开输入框）：它们要么是预览在人打字停下来之后给的实时反馈，要么是换了引擎 / 主机之后冒出来的冲突；没写内容就没有错误。
const extraArgsError = computed(() => errors.value.extraArgs)

const hostOptions = computed(() => launcherHosts(props.hosts))
// 预设里的主机现在不在可选列表里（离线不算，被删除 / 停用 / 是 SSH 主机才算）：保留一个只读的选项，免得下拉框显示成空白、保存时悄悄换了主机。
const orphanHost = computed(() => (form.host && !hostOptions.value.some(h => h.machine_code === form.host) ? form.host : ''))
const selectedHost = computed(() => props.hosts.find(h => h.machine_code === form.host))
// 目录怎么写的提醒跟着所选主机的系统走（#163）。
const platform = computed(() => hostPlatformOf(selectedHost.value))
const hostIsWindows = computed(() => isWindowsHost(platform.value.os))
const hostIsMac = computed(() => isMacHost(platform.value.os))
const dirNote = computed(() => dirAdvice(form.dir ?? '', platform.value))
const startable = computed(() => hostReadiness(selectedHost.value).ok)

const nameInput = ref<HTMLInputElement | null>(null)
const hostSelect = ref<HTMLSelectElement | null>(null)
const dirInput = ref<HTMLInputElement | null>(null)
const runWorkflowInput = ref<HTMLInputElement | null>(null)
const runConversationInput = ref<HTMLInputElement | null>(null)
const runModelInput = ref<HTMLInputElement | null>(null)
const runBinInput = ref<HTMLInputElement | null>(null)
const runExtraArgsInput = ref<HTMLInputElement | null>(null)
const runPromptInput = ref<HTMLTextAreaElement | null>(null)
const runMaxRunInput = ref<HTMLInputElement | null>(null)
const runAutoResumeOkInput = ref<HTMLInputElement | null>(null)
const sdkNameInput = ref<HTMLInputElement | null>(null)
const sdkParamsInput = ref<HTMLTextAreaElement | null>(null)
const sdkRssInput = ref<HTMLInputElement | null>(null)
const fieldRefs: Record<DraftField, () => HTMLElement | null> = {
  name: () => nameInput.value,
  host: () => hostSelect.value,
  dir: () => dirInput.value,
  workflow: () => runWorkflowInput.value,
  conversation: () => runConversationInput.value,
  model: () => runModelInput.value,
  bin: () => runBinInput.value,
  extraArgs: () => runExtraArgsInput.value,
  prompt: () => runPromptInput.value,
  maxRun: () => runMaxRunInput.value,
  autoResumeOk: () => runAutoResumeOkInput.value,
  sdkName: () => sdkNameInput.value,
  sdkParams: () => sdkParamsInput.value,
  sdkRss: () => sdkRssInput.value,
}

// 最长运行时间（#141）：数字 + 单位；留空 = 平台上限。旧版 Hub 不认识它（上限为 0）时不显示。
const maxRunCap = computed(() => runLimitText(props.limits.runMaxMinutes * 60))

onMounted(() => void nextTick(() => nameInput.value?.focus()))

function submit(thenStart: boolean) {
  if (props.saving) return
  submitted.value = true
  const e = errors.value
  if (hasErrors(e)) {
    const order: DraftField[] = ['name', 'host', 'dir', 'workflow', 'conversation', 'model', 'sdkParams', 'sdkName', 'sdkRss', 'maxRun', 'autoResumeOk', 'bin', 'extraArgs', 'prompt']
    const first = order.find(f => e[f])
    if (first) fieldRefs[first]()?.focus()
    return
  }
  emit('save', toLauncher(form), thenStart)
}

const fieldClass =
  'w-full rounded-xs border bg-background px-2 text-xs text-foreground placeholder:text-muted-foreground focus:border-primary focus:outline-none focus:ring-1 focus:ring-primary/30 disabled:opacity-60'
const border = (f: DraftField) => (shown(f) ? 'border-destructive' : 'border-border/80')

const nameCount = computed(() => charCount(form.name))
const extraArgsCount = computed(() => charCount((form.run.extraArgs ?? '').trim()))
</script>

<template>
  <form class="space-y-3" data-testid="launcher-form" data-kind="headless" @submit.prevent="submit(false)">
    <!-- 首次创建的预填（#393 A）：来源写在各字段下面；这里只说预填了几项，并给一个一键清除 -->
    <div
      v-if="prefillText"
      class="flex items-start justify-between gap-2 rounded-sm border border-primary/30 bg-primary/5 px-2.5 py-1.5 text-[11px] leading-relaxed text-foreground/80"
      role="note"
      data-testid="launcher-prefill"
    >
      <span data-testid="launcher-prefill-text">{{ prefillText }}</span>
      <button
        type="button"
        class="shrink-0 cursor-pointer text-primary underline-offset-2 hover:underline disabled:cursor-not-allowed disabled:opacity-60"
        :disabled="saving"
        data-testid="launcher-prefill-clear"
        @click="undoPrefill"
      >
        清除预填
      </button>
    </div>

    <label class="block space-y-1">
      <span class="flex items-center justify-between text-[11px] font-medium text-foreground">
        <span>名字</span>
        <span class="font-mono font-normal" :class="nameCount > limits.name ? 'text-destructive' : 'text-muted-foreground'">{{ nameCount }}/{{ limits.name }}</span>
      </span>
      <input
        ref="nameInput"
        v-model="form.name"
        type="text"
        autocomplete="off"
        placeholder="例如：Cursor CLI · RelayMesh"
        :disabled="saving"
        :aria-invalid="!!shown('name')"
        :class="[fieldClass, border('name'), 'h-8']"
        data-testid="launcher-name"
        @blur="touched.name = true"
      />
      <span v-if="shown('name')" class="block text-[11px] text-destructive" role="alert" data-testid="launcher-error-name">{{ shown('name') }}</span>
      <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">它会出现在 ExecMesh 的运行记录里（线程名）和聊天里的系统行里。</span>
    </label>

    <label class="block space-y-1">
      <span class="text-[11px] font-medium text-foreground">主机</span>
      <select
        ref="hostSelect"
        v-model="form.host"
        :disabled="saving"
        :aria-invalid="!!shown('host')"
        :class="[fieldClass, border('host'), 'h-8 cursor-pointer']"
        data-testid="launcher-host"
        @change="touched.host = true"
      >
        <option value="" disabled>选择一台主机</option>
        <option v-for="h in hostOptions" :key="h.machine_code" :value="h.machine_code">{{ hostTitle(h) }}{{ h.online ? '' : '（离线）' }}</option>
        <option v-if="orphanHost" :value="orphanHost">{{ shortCode(orphanHost) }}（不可用：已停用、被删除或不是 Agent 主机）</option>
      </select>
      <span v-if="prefillNoteOf('host')" class="block text-[11px] leading-relaxed text-primary/80" data-testid="prefill-host">已预填：{{ prefillNoteOf('host') }}</span>
      <span v-if="shown('host')" class="block text-[11px] text-destructive" role="alert" data-testid="launcher-error-host">{{ shown('host') }}</span>
      <span v-else-if="!hostOptions.length" class="block text-[11px] leading-relaxed text-amber-600 dark:text-amber-400" data-testid="launcher-no-hosts">
        还没有可用的主机：先到 ExecMesh 的「主机」页启用一台装了 Agent 的主机。
      </span>
    </label>

    <label class="block space-y-1">
      <span class="text-[11px] font-medium text-foreground">目录</span>
      <input
        ref="dirInput"
        v-model="form.dir"
        type="text"
        autocomplete="off"
        spellcheck="false"
        :placeholder="dirPlaceholder(platform)"
        :disabled="saving"
        :aria-invalid="!!shown('dir')"
        :class="[fieldClass, border('dir'), 'h-8 font-mono']"
        data-testid="launcher-dir"
        @blur="touched.dir = true"
      />
      <span v-if="prefillNoteOf('dir')" class="block text-[11px] leading-relaxed text-primary/80" data-testid="prefill-dir">已预填：{{ prefillNoteOf('dir') }}</span>
      <span v-if="shown('dir')" class="block text-[11px] text-destructive" role="alert" data-testid="launcher-error-dir">{{ shown('dir') }}</span>
      <span v-else-if="hostIsWindows" class="block text-[11px] leading-relaxed text-muted-foreground" data-testid="launcher-dir-help-run-win">
        必须是主机上的绝对路径（盘符开头，如 <code class="font-mono">C:\work\项目</code>，或 <code class="font-mono">\\服务器\共享\…</code>）：续聊在这个目录里运行（<code class="font-mono">--workspace</code>），要和原对话所在的工作区一致。
        路径里不能有 <code class="font-mono">" % ^ &amp; | &lt; &gt; ! * ?</code>。
      </span>
      <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">
        必须是主机上的绝对路径（以 <code class="font-mono">/</code> 开头）：续聊在这个目录里运行（<code class="font-mono">--workspace</code>），要和原对话所在的工作区一致。
      </span>
      <span v-if="dirNote" class="block text-[11px] leading-relaxed text-amber-600 dark:text-amber-400" data-testid="launcher-dir-advice">{{ dirNote }}</span>
    </label>

    <!-- 非交互续聊（#126）：没有命令，运行的命令由下面的选项拼出来；预设里只存选项，不存任意命令 -->
    <section
      v-if="form.run"
      class="space-y-3 rounded-md border border-border/70 bg-muted/10 px-3 py-3"
      data-testid="run-section"
      :data-engine="engine"
    >
      <!-- 引擎（#384）：Cursor CLI（默认）/ Cursor SDK；换引擎时固定的对话编号会被清掉（两种会话互不通用） -->
      <div class="space-y-1.5" data-testid="run-engine">
        <span id="run-engine-label" class="text-[11px] font-medium text-foreground">引擎</span>
        <div class="grid grid-cols-2 gap-1.5" role="radiogroup" aria-labelledby="run-engine-label">
          <button
            v-for="o in ENGINE_OPTIONS"
            :key="o.value"
            type="button"
            role="radio"
            :aria-checked="engine === o.value"
            class="flex cursor-pointer items-start gap-1.5 rounded-md border px-2 py-1.5 text-left transition-colors"
            :class="engine === o.value ? 'border-primary/60 bg-primary/5' : 'border-border/70 hover:bg-muted/30'"
            :disabled="saving"
            :data-testid="`run-engine-${o.value}`"
            @click="setEngine(o.value)"
          >
            <component :is="o.icon" class="mt-0.5 size-3.5 shrink-0" :class="engine === o.value ? 'text-primary' : 'text-muted-foreground'" aria-hidden="true" />
            <span class="min-w-0 space-y-0.5">
              <span class="block text-[11px] font-medium text-foreground">{{ o.label }}</span>
              <span class="block text-[11px] leading-snug text-muted-foreground">{{ o.hint }}</span>
            </span>
          </button>
        </div>
        <p v-if="isSdk" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="run-engine-note">
          SDK 会话与 CLI 会话互不通用：对话编号、「最近会话」都只认同一个引擎自己的；换引擎之后原来固定的编号会被清空。
        </p>
        <p v-if="engineNote" class="text-[11px] leading-relaxed text-amber-700 dark:text-amber-400" role="status" data-testid="run-engine-switched">{{ engineNote }}</p>
      </div>

      <p
        v-if="isSdk && hostIsWindows"
        class="rounded-sm border border-amber-500/40 bg-amber-500/5 px-2.5 py-1.5 text-[11px] leading-relaxed text-amber-700 dark:text-amber-400"
        role="alert"
        data-testid="run-sdk-windows-note"
      >
        Cursor SDK 引擎只在 Linux 主机上实测过。Windows 主机现在不支持：Hub 还没有 SDK 命令的 PowerShell 写法，垫片与桥在 Windows 上也没有实测过，所以点「运行」会被 Hub 拒绝——请改用 Cursor CLI 引擎，或选一台 Linux / macOS 主机（macOS 只做了交叉编译与静态检查，没有运行验证）。
      </p>
      <p v-if="hostIsWindows && !isSdk" class="text-[11px] leading-relaxed text-muted-foreground" role="status" data-testid="run-windows-note">
        这台主机是 Windows：续聊命令由 Hub 按 PowerShell 的写法拼好，经这台主机的 PowerShell 运行（不是 bash）。agent 常是 <code class="font-mono">agent.cmd</code> 这样的批处理，
        所以提示词里的双引号会换成单引号，<code class="font-mono">% ^ &amp; | &lt; &gt; !</code> 会换成全角字符（否则 cmd.exe 会当成命令语法）——真正运行时，确认框 / 预览与运行回执里会写明换了几处。
      </p>
      <p v-if="!isSdk" class="text-[11px] leading-relaxed text-muted-foreground">
        点「运行」后，Hub 经这台主机的执行通道在上面的目录里运行一次
        <code class="font-mono">agent -p --resume &lt;对话&gt; …</code>：不打开终端，结果显示在清单里，聊天里也会有记录。只在你点了之后才做，
        并且受主机的「模型访问」与执行模式（含「需批准」）约束。
      </p>
      <p v-else class="text-[11px] leading-relaxed text-muted-foreground" data-testid="run-sdk-intro">
        点「运行」后，Hub 经这台主机的执行通道在上面的目录里运行一次
        <code class="font-mono">relaymesh-sdk-agent -p --resume &lt;对话&gt; …</code>（Cursor SDK 垫片，命令行与 CLI 兼容）：不打开终端，结果显示在清单里，聊天里也会有记录。
        主机上要先装好垫片与官方桥，并放好 Cursor API Key：写进 <code class="font-mono">~/.config/relaymesh-sdk-agent/api-key</code>（权限 0600）或设环境变量
        <code class="font-mono">CURSOR_API_KEY</code>（Key 只留在那台主机上，Hub 不经手）；
        运行同样只在你点了之后才发生，并且受主机的「模型访问」与执行模式（含「需批准」）约束。
      </p>

      <label class="block space-y-1">
        <span class="text-[11px] font-medium text-foreground">工作流编号</span>
        <input
          ref="runWorkflowInput"
          v-model="form.run.workflow"
          type="text"
          autocomplete="off"
          spellcheck="false"
          placeholder="例如：relaymesh-continuation"
          :disabled="saving"
          :aria-invalid="!!shown('workflow')"
          :class="[fieldClass, border('workflow'), 'h-8 font-mono']"
          data-testid="run-workflow"
          @blur="touched.workflow = true"
        />
        <span v-if="prefillNoteOf('workflow')" class="block text-[11px] leading-relaxed text-primary/80" data-testid="prefill-workflow">已预填：{{ prefillNoteOf('workflow') }}</span>
        <span v-if="shown('workflow')" class="block text-[11px] text-destructive" role="alert" data-testid="run-error-workflow">{{ shown('workflow') }}</span>
        <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">
          智能体使用的 RelayMesh 工作流：用它{{ isSdk ? '找到这个工作流里 SDK 记着的对话' : '找到智能体最近一次汇报的对话' }}来续聊，运行记录与聊天里的系统行也归到这个工作流，并据此判断这次运行有没有向 RelayMesh 汇报。
        </span>
      </label>

      <!-- 对话来源（#191）：新会话 / 最近会话 / 指定会话，三选一；选中的那一档下面写它的说明与附加设置 -->
      <div v-if="showSourcePicker" class="space-y-1.5" data-testid="run-source">
        <span id="run-source-label" class="text-[11px] font-medium text-foreground">对话来源</span>
        <div class="grid grid-cols-3 gap-1.5" role="radiogroup" aria-labelledby="run-source-label">
          <button
            v-for="o in sourceOptions"
            :key="o.value"
            type="button"
            role="radio"
            :aria-checked="runSource === o.value"
            class="flex cursor-pointer items-start gap-1.5 rounded-md border px-2 py-1.5 text-left transition-colors"
            :class="runSource === o.value ? 'border-primary/60 bg-primary/5' : 'border-border/70 hover:bg-muted/30'"
            :disabled="saving"
            :data-testid="`run-source-${o.value}`"
            @click="setSource(o.value)"
          >
            <component :is="o.icon" class="mt-0.5 size-3.5 shrink-0" :class="runSource === o.value ? 'text-primary' : 'text-muted-foreground'" aria-hidden="true" />
            <span class="min-w-0 space-y-0.5">
              <span class="block text-[11px] font-medium text-foreground">{{ o.label }}</span>
              <span class="block text-[11px] leading-snug text-muted-foreground">{{ o.hint }}</span>
            </span>
          </button>
        </div>

        <!-- 新会话：命令里没有 --resume，新开的智能体按提示词带着上面的工作流编号接入；运行之后的去向三选一（#559） -->
        <div v-if="runSource === 'new'" class="space-y-1.5 rounded-md border border-border/60 bg-muted/20 p-2.5" data-testid="run-source-new-detail">
          <p class="text-[11px] leading-relaxed text-muted-foreground">
            命令里不带 <code class="font-mono">--resume</code>，在主机上无人值守地新开一个 {{ product }} 对话，它按提示词带着上面的工作流编号接入 RelayMesh；
            Hub 从运行输出里读到新对话的编号。工作流里已经有智能体在工作、或上一次运行还没结束时会拒绝，不会开出第二个。
          </p>
          <div class="space-y-1" role="radiogroup" aria-label="新会话运行成功之后" data-testid="run-after-new">
            <span class="block text-[11px] font-medium text-foreground">运行成功之后</span>
            <label v-for="a in AFTER_NEW_OPTIONS" :key="a.value" class="flex cursor-pointer items-start gap-2">
              <input
                type="radio"
                name="run-after-new"
                :value="a.value"
                class="mt-0.5 size-3.5 cursor-pointer accent-primary"
                :checked="runAfterNew === a.value"
                :disabled="saving"
                :data-testid="`run-after-new-${a.value}`"
                @change="setAfterNew(a.value)"
              />
              <span class="text-[11px] leading-relaxed text-muted-foreground">
                <b class="font-medium text-foreground">{{ a.label }}</b>：{{ a.hint }}
              </span>
            </label>
          </div>
        </div>

        <!-- 最近会话：接哪个对话由 Cursor CLI 决定——风险要写在明处 -->
        <div
          v-else-if="runSource === 'continue'"
          class="space-y-1 rounded-md border border-amber-500/40 bg-amber-500/5 p-2.5 text-[11px] leading-relaxed text-muted-foreground"
          role="note"
          data-testid="run-source-continue-detail"
        >
          <p>
            <b class="font-medium text-foreground">接着这个目录里最近动过的对话，由 {{ decider }} 决定，可能不是这个会话的。</b>
            命令里用 <code class="font-mono">--continue</code> 代替 <code class="font-mono">--resume</code>。
          </p>
          <p>
            编辑器里开的窗口、别的工作流的运行、你手敲的命令都算「最近」；<b class="font-medium text-foreground">同一个目录有多个会话时，请改用「指定会话」</b>。
            Hub 在运行前不知道它会接到哪个，只能按这个工作流已知的对话做近似的保护；实际接上的对话会写在运行记录里。目录里没有旧对话时运行会失败，并提示「没有可接着的旧对话」。
          </p>
        </div>
      </div>

      <!-- 指定会话：固定一个对话编号，或留空跟随工作流里最近汇报的对话（SDK 引擎：留空 = 这个工作流里 SDK 记着的对话，#396） -->
      <label v-if="runSource === 'resume'" class="block space-y-1">
        <span class="text-[11px] font-medium text-foreground">对话编号（可选）</span>
        <input
          ref="runConversationInput"
          v-model="form.run.conversation"
          type="text"
          autocomplete="off"
          spellcheck="false"
          :placeholder="isSdk ? '留空 = 这个工作流里 SDK 记着的对话' : '留空 = 工作流里最近一次汇报的对话'"
          :disabled="saving"
          :aria-invalid="!!shown('conversation')"
          :class="[fieldClass, border('conversation'), 'h-8 font-mono']"
          data-testid="run-conversation"
          @blur="touched.conversation = true"
        />
        <span v-if="shown('conversation')" class="block text-[11px] text-destructive" role="alert" data-testid="run-error-conversation">{{ shown('conversation') }}</span>
        <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">
          固定要续的对话（<code class="font-mono">{{ isSdk ? 'relaymesh-sdk-agent' : 'agent' }} --resume</code> 用的编号{{ isSdk ? '，即 SDK 的 agentId' : '' }}）。
          <template v-if="isSdk">
            填了就用它；不填则必须填上面的工作流编号，接着这个工作流里 SDK 运行记下的对话（先用「新会话」跑一次让它记下）。编辑器 / CLI 里的对话 SDK 认不得，不会去接。
          </template>
          <template v-else>填了就不再找最近的对话；不填则必须填上面的工作流编号，且装好编辑器 hook 让它汇报过对话编号。</template>
        </span>
      </label>
      <p v-if="createdByEnable" class="text-[11px] leading-relaxed text-foreground/80" data-testid="run-origin-note">这条预设由会话页的「启用 Agent」创建；保存时来源标记会原样保留。</p>

      <label class="block space-y-1">
        <span class="text-[11px] font-medium text-foreground">模型（可选）</span>
        <input
          ref="runModelInput"
          v-model="form.run.model"
          type="text"
          autocomplete="off"
          spellcheck="false"
          :placeholder="modelPlaceholder"
          :disabled="saving"
          :aria-invalid="!!shown('model')"
          :class="[fieldClass, border('model'), 'h-8 font-mono']"
          data-testid="run-model"
          @blur="touched.model = true"
        />
        <span v-if="prefillNoteOf('model')" class="block text-[11px] leading-relaxed text-primary/80" data-testid="prefill-model">已预填：{{ prefillNoteOf('model') }}</span>
        <span v-if="shown('model')" class="block text-[11px] text-destructive" role="alert" data-testid="run-error-model">{{ shown('model') }}</span>
      </label>

      <div v-if="!isSdk" class="space-y-1.5" data-testid="run-posture">
        <span class="text-[11px] font-medium text-foreground">权限姿态</span>
        <label class="flex cursor-pointer items-start gap-2">
          <input v-model="form.run.posture" type="radio" value="allowlist" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="saving" data-testid="run-posture-allowlist" />
          <span class="text-[11px] leading-relaxed text-muted-foreground">
            <b class="font-medium text-foreground">只放行白名单内的操作（推荐）</b>：不带 <code class="font-mono">--force</code>。
            要让它读写 RelayMesh，需要先在主机上 CLI 配置的 <code class="font-mono">permissions.allow</code> 里加一条 <code class="font-mono">Mcp(&lt;服务器名&gt;:*)</code>；
            白名单之外的 shell 命令会被拒绝。
          </span>
        </label>
        <label class="flex cursor-pointer items-start gap-2">
          <input v-model="form.run.posture" type="radio" value="force" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="saving" data-testid="run-posture-force" />
          <span class="text-[11px] leading-relaxed text-muted-foreground">
            <b class="font-medium text-amber-700 dark:text-amber-400">放开全部命令</b>：带 <code class="font-mono">--force</code>，它可以不经询问地运行任何命令。只在你完全信任这个工作区时使用。
          </span>
        </label>
      </div>

      <!-- SDK 不用权限姿态：垫片接受并忽略 --force / 白名单（SDK 没有这套权限）；这是安全相关的事实，写在明处 -->
      <p
        v-if="isSdk"
        class="rounded-sm border border-amber-500/40 bg-amber-500/5 px-2.5 py-1.5 text-[11px] leading-relaxed text-muted-foreground"
        role="note"
        data-testid="run-posture-sdk-note"
      >
        <b class="font-medium text-amber-700 dark:text-amber-400">SDK 运行没有权限姿态：</b>垫片接受并忽略 <code class="font-mono">--force</code> 与白名单，SDK 里没有命令审批与沙箱，
        智能体可以不经询问地运行命令。只在你完全信任这个工作区时使用。
      </p>

      <!-- Cursor SDK 引擎的专属开关（#384）：每个预设自己带一份；与默认相同的值保存时不写进存档 -->
      <div v-if="isSdk && form.run.sdk" class="space-y-3 rounded-md border border-violet-500/30 bg-violet-500/5 p-2.5" data-testid="run-sdk">
        <p class="text-[11px] font-medium text-foreground">Cursor SDK 设置</p>

        <div class="grid gap-3 sm:grid-cols-2">
          <label class="block space-y-1">
            <span class="text-[11px] font-medium text-foreground">智能体模式</span>
            <select v-model="form.run.sdk.mode" :disabled="saving" :class="[fieldClass, 'h-8 cursor-pointer']" data-testid="run-sdk-mode">
              <option v-for="o in SDK_MODE_OPTIONS" :key="o.value" :value="o.value">{{ o.label }}</option>
            </select>
            <span class="block text-[11px] leading-relaxed text-muted-foreground" data-testid="run-sdk-mode-hint">{{ sdkModeHint }}</span>
          </label>
          <label class="block space-y-1">
            <span class="flex items-center gap-1.5 text-[11px] font-medium text-foreground">
              MCP 转发
              <span v-if="sdkSettingsOn" class="rounded-sm bg-muted px-1 py-px text-[10px] font-normal text-muted-foreground" data-testid="run-sdk-mcp-locked">由设置层决定</span>
            </span>
            <select
              v-model="form.run.sdk.mcp"
              :disabled="saving || sdkSettingsOn"
              :class="[fieldClass, 'h-8', sdkSettingsOn ? 'cursor-not-allowed opacity-60' : 'cursor-pointer']"
              data-testid="run-sdk-mcp"
            >
              <option v-for="o in SDK_MCP_OPTIONS" :key="o.value" :value="o.value">{{ o.label }}</option>
            </select>
            <span class="block text-[11px] leading-relaxed text-muted-foreground" data-testid="run-sdk-mcp-hint">{{ sdkMcpHint }}</span>
          </label>
        </div>

        <label class="flex cursor-pointer items-start gap-2" data-testid="run-sdk-settings-field">
          <input v-model="form.run.sdk.settings" type="checkbox" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="saving" data-testid="run-sdk-settings" />
          <span class="text-[11px] leading-relaxed text-muted-foreground">
            <b class="font-medium text-foreground">加载 Cursor 设置层</b>（默认开）：让 SDK 同时读主机上项目级与用户级的 Cursor 设置，hook、rules、skills 与 mcp.json 里的 MCP 服务器随之加载；开着时 MCP 完全由设置层决定，上面的「MCP 转发」不起作用（垫片不再转发，同一个服务器只会启动一次）。
            已知缺口：hook 返回的打断消息传不到模型，<code class="font-mono">afterAgent*</code> 类 hook 不触发。关掉后只用桥自己的默认配置，MCP 只剩垫片转发的那一份，「MCP 转发」才起作用。
          </span>
        </label>
        <label class="flex cursor-pointer items-start gap-2" data-testid="run-sdk-subagents-field">
          <input v-model="form.run.sdk.subAgents" type="checkbox" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="saving" data-testid="run-sdk-subagents" />
          <span class="text-[11px] leading-relaxed text-muted-foreground">
            <b class="font-medium text-foreground">允许子 Agent</b>（默认关）：开了才让模型使用 <code class="font-mono">task</code> 子 Agent 工具；关着时垫片会禁用它。
          </span>
        </label>
        <label class="flex cursor-pointer items-start gap-2" data-testid="run-sdk-max-field">
          <input v-model="form.run.sdk.max" type="checkbox" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="saving" data-testid="run-sdk-max" />
          <span class="text-[11px] leading-relaxed text-muted-foreground">
            <b class="font-medium text-foreground">选 Max 变体</b>（默认关）：Max 只是模型变体的属性，不是 Cursor 的 Max Mode 开关，也不改上下文档位（档位用下面的「模型参数」写）；
            选了才会挑目录里标明 Max 的变体，日常使用不用开。
          </span>
        </label>

        <div class="space-y-1">
          <div class="flex items-center justify-between text-[11px] font-medium text-foreground">
            <label for="run-sdk-params">模型参数（可选）</label>
            <span class="font-mono font-normal" :class="sdkParamsCount > SDK_PARAMS_MAX ? 'text-destructive' : 'text-muted-foreground'">{{ sdkParamsCount }}/{{ SDK_PARAMS_MAX }}</span>
          </div>
          <textarea
            id="run-sdk-params"
            ref="sdkParamsInput"
            v-model="form.run.sdk.params"
            rows="2"
            spellcheck="false"
            autocomplete="off"
            placeholder="每行一个 id=值，例如：&#10;reasoning_effort=max&#10;context=300k"
            :disabled="saving"
            :aria-invalid="!!shown('sdkParams')"
            :class="[fieldClass, border('sdkParams'), 'resize-y py-1.5 font-mono leading-relaxed']"
            data-testid="run-sdk-params"
            @blur="touched.sdkParams = true"
          />
          <span v-if="prefillNoteOf('params')" class="block text-[11px] leading-relaxed text-primary/80" data-testid="prefill-params">已预填：{{ prefillNoteOf('params') }}</span>
          <span v-if="shown('sdkParams')" class="block text-[11px] text-destructive" role="alert" data-testid="run-error-sdkparams">{{ shown('sdkParams') }}</span>
          <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">
            直接写进模型的参数（每个模型各有自己的档位，例如 <code class="font-mono">reasoning_effort</code>、<code class="font-mono">context</code>）；最多 {{ SDK_PARAMS_MAX }} 个，
            换行、逗号或空格都能分隔。写错的参数桥会拒绝，原因会出现在运行记录里。
          </span>
        </div>

        <label class="block space-y-1">
          <span class="flex items-center justify-between text-[11px] font-medium text-foreground">
            <span>智能体名（可选）</span>
            <span class="font-mono font-normal" :class="sdkNameCount > SDK_NAME_MAX ? 'text-destructive' : 'text-muted-foreground'">{{ sdkNameCount }}/{{ SDK_NAME_MAX }}</span>
          </span>
          <input
            ref="sdkNameInput"
            v-model="form.run.sdk.name"
            type="text"
            autocomplete="off"
            spellcheck="false"
            placeholder="留空 = 按工作流派生：RelayMesh <工作流编号>"
            :disabled="saving"
            :aria-invalid="!!shown('sdkName')"
            :class="[fieldClass, border('sdkName'), 'h-8']"
            data-testid="run-sdk-name"
            @blur="touched.sdkName = true"
          />
          <span v-if="shown('sdkName')" class="block text-[11px] text-destructive" role="alert" data-testid="run-error-sdkname">{{ shown('sdkName') }}</span>
          <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">SDK 的会话列表里靠它认出这是哪个工作流的智能体。</span>
        </label>

        <!-- 桥内存上限（#400）：默认放得宽，只图保证运行；具体数值按后面的实际占用观测再调 -->
        <label class="block space-y-1" data-testid="run-sdk-rss-field">
          <span class="text-[11px] font-medium text-foreground">桥内存上限（MB，可选）</span>
          <input
            ref="sdkRssInput"
            v-model="form.run.sdk.rssLimit"
            type="text"
            inputmode="numeric"
            autocomplete="off"
            spellcheck="false"
            :placeholder="`留空 = ${SDK_RSS_DEFAULT_MB}`"
            :disabled="saving"
            :aria-invalid="!!shown('sdkRss')"
            :class="[fieldClass, border('sdkRss'), 'h-8 w-40 font-mono']"
            data-testid="run-sdk-rss"
            @blur="touched.sdkRss = true"
          />
          <span v-if="shown('sdkRss')" class="block text-[11px] text-destructive" role="alert" data-testid="run-error-sdkrss">{{ shown('sdkRss') }}</span>
          <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">
            SDK 桥进程组的常驻内存超过它时，垫片会取消这次运行。默认 {{ SDK_RSS_DEFAULT_MB }} MB，放得宽是为了先保证运行；填 <code class="font-mono">0</code> = 不限，
            其余至少 {{ SDK_RSS_MIN_MB }}。被它取消的运行算「可重试」：打开下面的「异常退出时自动续跑」后会接着原对话重试，桥重新启动后内存会回到正常值；
            一直超再把它调大，或排查是哪次任务吃内存。只在 Linux 主机上生效。
          </span>
        </label>

        <!-- Cursor API Key 的来源（#384 二期）：默认主机上的 Key；选 Hub 保管时，取舍写在明处（不写成「限定本机」：票据在存活期内谁拿到谁能用） -->
        <label class="block space-y-1" data-testid="run-sdk-keysource-field">
          <span class="text-[11px] font-medium text-foreground">Cursor API Key 的来源</span>
          <select v-model="form.run.sdk.keySource" :disabled="saving" :class="[fieldClass, 'h-8 cursor-pointer']" data-testid="run-sdk-keysource">
            <option v-for="o in SDK_KEY_SOURCE_OPTIONS" :key="o.value" :value="o.value">{{ o.label }}</option>
          </select>
          <span
            class="block text-[11px] leading-relaxed"
            :class="form.run.sdk.keySource === 'hub' ? 'text-amber-700 dark:text-amber-400' : 'text-muted-foreground'"
            data-testid="run-sdk-keysource-hint"
          >{{ sdkKeySourceHint }}</span>
        </label>
      </div>

      <!-- 最长运行时间（#141）：到点主机强制结束这次运行；留空 = 平台上限。旧版 Hub 不认识它：不显示。 -->
      <div v-if="limits.runMaxMinutes > 0" class="space-y-1" data-testid="run-maxrun-field">
        <label for="run-maxrun" class="block text-[11px] font-medium text-foreground">最长运行时间（可选）</label>
        <div class="flex items-center gap-2">
          <input
            id="run-maxrun"
            ref="runMaxRunInput"
            v-model="form.run.maxRun"
            type="text"
            inputmode="decimal"
            autocomplete="off"
            spellcheck="false"
            :placeholder="`留空 = ${maxRunCap}`"
            :disabled="saving"
            :aria-invalid="!!shown('maxRun')"
            :class="[fieldClass, border('maxRun'), 'h-8 w-28 font-mono']"
            data-testid="run-maxrun"
            @blur="touched.maxRun = true"
          />
          <select
            v-model="form.run.maxRunUnit"
            :disabled="saving"
            aria-label="最长运行时间的单位"
            :class="[fieldClass, 'h-8 w-20 cursor-pointer']"
            data-testid="run-maxrun-unit"
          >
            <option v-for="u in RUN_LIMIT_UNITS" :key="u.value" :value="u.value">{{ u.label }}</option>
          </select>
        </div>
        <span v-if="shown('maxRun')" class="block text-[11px] text-destructive" role="alert" data-testid="run-error-maxrun">{{ shown('maxRun') }}</span>
        <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">
          一次运行最长跑多久，到点主机会强制结束它（运行状态写「达到运行时长上限」）。留空 = 平台上限 {{ maxRunCap }}；可填 1 分钟到 {{ maxRunCap }}。
          续聊是一个会话，不是一条短命令，所以默认不设短限；想给无人看管的运行封个顶才需要填。
        </span>
      </div>

      <!-- 异常退出时自动续跑（#151）：默认关闭；只重试 Cursor CLI 标为可重试的错误与崩溃类信号 -->
      <label class="flex cursor-pointer items-start gap-2" data-testid="run-autoresume-field">
        <input v-model="form.run.autoResume" type="checkbox" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="saving" data-testid="run-autoresume" />
        <span class="text-[11px] leading-relaxed text-muted-foreground">
          <b class="font-medium text-foreground">异常退出时自动续跑</b>（默认关闭）：运行以 {{ product }} 标为「可重试」的错误（例如服务端限流
          <code class="font-mono">resource_exhausted</code>、连接失败）或进程崩溃退出时，等一会儿自动再续聊一次——退避 5 分钟、20 分钟、1 小时，
          24 小时内最多 {{ autoResumeMax }} 次（设置 → ExecMesh → 终端偏好 →「运行频率限额」里可调）；续跑出来的运行连续跑满下面的判定时长就算续跑成功，次数与退避从头算；连续 2 次没跑满就又失败，则停下来通知你。
          你取消的、到了运行时长上限的、需要你处理或认不出原因的失败不会重试。这是无人值守的模型调用，会产生用量。
        </span>
      </label>
      <!-- 续跑成功的判定时长（#172）：只在开着自动续跑时显示；留空 = 默认 10 分钟 -->
      <div v-if="form.run.autoResume" class="space-y-1 pl-5" data-testid="run-autoresume-ok-field">
        <label for="run-autoresume-ok" class="block text-[11px] font-medium text-foreground">续跑成功的判定时长（分钟，可选）</label>
        <input
          id="run-autoresume-ok"
          ref="runAutoResumeOkInput"
          v-model="form.run.autoResumeOk"
          type="text"
          inputmode="numeric"
          autocomplete="off"
          spellcheck="false"
          :placeholder="`留空 = ${AUTO_RESUME_OK_DEFAULT_MINUTES}`"
          :disabled="saving"
          :aria-invalid="!!shown('autoResumeOk')"
          :class="[fieldClass, border('autoResumeOk'), 'h-8 w-28 font-mono']"
          data-testid="run-autoresume-ok"
          @blur="touched.autoResumeOk = true"
        />
        <span v-if="shown('autoResumeOk')" class="block text-[11px] text-destructive" role="alert" data-testid="run-error-autoresumeok">{{ shown('autoResumeOk') }}</span>
        <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">
          续跑出来的运行连续跑满这么久，就认定这次续跑成功：24 小时内累计的续跑次数清零、退避从头算，之后再出事是新的一轮，不会被前面的次数拖到停下。
          留空 = {{ AUTO_RESUME_OK_DEFAULT_MINUTES }} 分钟，可填 1 到 {{ AUTO_RESUME_OK_MAX_MINUTES }} 分钟（1 天）；没跑满就又失败的续跑照常累计。
        </span>
      </div>

      <!-- 记录资源占用（#407）：CLI 预设的资源曲线开关；SDK 引擎由垫片采样，没有这个开关 -->
      <div v-if="!isSdk" class="space-y-1" data-testid="run-resourcestats-field">
        <label class="flex cursor-pointer items-start gap-2">
          <input v-model="form.run.resourceStats" type="checkbox" class="mt-0.5 size-3.5 cursor-pointer accent-primary" :disabled="saving" data-testid="run-resourcestats" />
          <span class="text-[11px] leading-relaxed text-muted-foreground">
            <b class="font-medium text-foreground">记录资源占用</b>（默认关闭）：这个预设发起的每次运行，主机上的守护进程每隔几秒量一次 Cursor CLI 进程树的内存、进程数与 CPU，
            Hub 按分钟存 7 天、画成资源曲线（清单里卡片上的曲线图标），并记下运行开始时这个对话的存储大小——想知道「一个会话最长能续多久、内存涨到多少」就打开它。
          </span>
        </label>
        <div v-if="form.run.resourceStats" class="space-y-1 pl-5 text-[11px] leading-relaxed text-muted-foreground" data-testid="run-resourcestats-notes">
          <p>
            只有 <b class="font-medium text-foreground">Linux 主机</b>采样，主机上的 Agent 要升级到带这个功能的版本才生效（旧版本会忽略这个开关，预设照常运行，只是没有曲线）。
            打开之后运行输出里会多出几行 <code class="font-mono">system/rm_stats</code> 资源行；Cursor CLI 自己的输出一个字都不改。
          </p>
          <p v-if="hostIsWindows || hostIsMac" class="text-amber-700 dark:text-amber-400" role="status" data-testid="run-resourcestats-os">
            所选主机不是 Linux：不会采样，这个预设照常运行，只是没有曲线。
          </p>
          <p v-if="!form.run.workflow.trim()" class="text-amber-700 dark:text-amber-400" role="status" data-testid="run-resourcestats-workflow">
            还没填工作流编号：Hub 不会读这次运行的输出，也就没有曲线——请在上面填写工作流编号。
          </p>
        </div>
      </div>

      <div class="space-y-1">
        <div class="flex items-center justify-between text-[11px] font-medium text-foreground">
          <label for="run-prompt">提示词（可选）</label>
          <span class="font-mono font-normal" :class="runPromptCount > limits.runPrompt ? 'text-destructive' : 'text-muted-foreground'">{{ runPromptCount }}/{{ limits.runPrompt }}</span>
        </div>
        <textarea
          id="run-prompt"
          ref="runPromptInput"
          v-model="form.run.prompt"
          rows="4"
          spellcheck="false"
          :placeholder="effectiveWake?.template || '留空使用内置的默认提示词'"
          :disabled="saving"
          :aria-invalid="!!shown('prompt')"
          :class="[fieldClass, border('prompt'), 'resize-y py-1.5 leading-relaxed']"
          data-testid="run-prompt"
          @blur="touched.prompt = true"
        />
        <span v-if="shown('prompt')" class="block text-[11px] text-destructive" role="alert" data-testid="run-error-prompt">{{ shown('prompt') }}</span>
        <span v-else class="block text-[11px] leading-relaxed text-muted-foreground">
          单行文本（换行会折成空格），可以用 <code class="font-mono">%workflow</code>（上面的工作流编号）等变量：未读追加、任务清单、下一步……
          发出那一刻由 Hub 换成这个会话当时的真实情况，全部变量见「设置 › 会话规范 › 唤醒词」。留空 = 用下一层：这个会话的「唤醒词」模板 → 设置里的全局覆盖 → 内置默认；
          内置默认不带「现状」（上下文被压缩后重新拉回也无害）：续聊就是「继续」；新开对话是一段接手说明——无人值守、结果必须发到 RelayMesh，先看检查点、收件箱和任务板再接着做；
          预设自己设了「最长运行时间」的话，运行时还会在内置默认之后自动补一句本次的最长运行时间，让它在到点之前先向 RelayMesh 汇报进度（没设就不补；自己写的正文不会被加东西）。
        </span>
        <!-- 留空 = 跟随下一层（#393 B）：写明此刻实际会用的是哪一层，不是「复制一份」；常驻里的唤醒词改了，这里跟着变 -->
        <span
          v-if="effectiveWake && !form.run.prompt.trim()"
          class="block text-[11px] leading-relaxed text-foreground/80"
          data-testid="run-wake-effective"
          :data-layer="effectiveWake.layer"
        >
          留空时发出的是「{{ effectiveWakeLabel }}」：{{ effectiveWakeHint }}。
          <template v-if="!form.run.workflow.trim()">还没填工作流编号，所以只看得到全局覆盖或内置默认；填了之后会按这个会话的「唤醒词」模板显示。</template>
        </span>
        <!-- 留空 = 跟随这个预设绑定的会话（#410，Q360）：写明是哪个会话、它有没有写这一格；没写的话提醒核对编号 -->
        <span
          v-if="wakeSessionLine && !form.run.prompt.trim()"
          class="block text-[11px] leading-relaxed"
          :class="wakeSessionLine.state === 'unknown' ? 'text-amber-700 dark:text-amber-400' : 'text-foreground/80'"
          data-testid="run-wake-session"
          :data-state="wakeSessionLine.state"
        >
          {{ wakeSessionLine.text }}
        </span>
        <button
          v-if="effectiveWake && !form.run.prompt.trim()"
          type="button"
          class="cursor-pointer text-[11px] text-primary underline-offset-2 hover:underline"
          data-testid="run-use-default"
          @click="useDefaultRunPrompt"
        >
          以当前生效的提示词为起点改写
        </button>
        <WakePreview
          :kind="runWakeKind"
          :template="collapseSpaces(form.run.prompt)"
          preset
          :workflow-id="form.run.workflow"
          testid="run-wake"
          :open-by-default="true"
          :note="runWakeNote"
        />
      </div>

      <label class="block space-y-1">
        <span class="text-[11px] font-medium text-foreground">可执行文件（可选）</span>
        <input
          ref="runBinInput"
          v-model="form.run.bin"
          type="text"
          autocomplete="off"
          spellcheck="false"
          :placeholder="isSdk ? SDK_DEFAULT_BIN : 'agent'"
          :disabled="saving"
          :aria-invalid="!!shown('bin')"
          :class="[fieldClass, border('bin'), 'h-8 w-full max-w-md font-mono']"
          data-testid="run-bin"
          @blur="touched.bin = true"
        />
        <span v-if="shown('bin')" class="block text-[11px] text-destructive" role="alert" data-testid="run-error-bin">{{ shown('bin') }}</span>
        <span v-else-if="isSdk" class="block text-[11px] leading-relaxed text-muted-foreground" data-testid="run-bin-help-sdk">
          垫片的路径；留空是 <code class="font-mono">{{ SDK_DEFAULT_BIN }}</code>（垫片的约定位置，<code class="font-mono">~</code> 由主机的登录 shell 展开）。垫片不在那里时填完整路径。
          运行时由登录 shell（bash）执行，只读 <code class="font-mono">.bash_profile</code> / <code class="font-mono">.profile</code>，不读 <code class="font-mono">.zshrc</code>。
          这个引擎的可执行文件不能带环境变量前缀；要给垫片设环境变量，请写进主机的 <code class="font-mono">~/.profile</code>
          （主机上有 <code class="font-mono">~/.bash_profile</code> 时写在那里）。
        </span>
        <span v-else-if="hostIsWindows" class="block text-[11px] leading-relaxed text-muted-foreground" data-testid="run-bin-help-win">
          命令名或路径；留空是 <code class="font-mono">agent</code>，旧版叫 <code class="font-mono">cursor-agent</code>，按那台主机上装的写。
          运行时由 PowerShell 执行，按 <code class="font-mono">PATH</code> 找命令；找不到时这里写完整路径，例如 <code class="font-mono">C:\tools\agent.cmd</code>
          （不能是 cmd、powershell 这类 shell，路径里不能有 <code class="font-mono">" % ^ &amp; | &lt; &gt; ! * ?</code>）。
          Windows 主机不支持在命令前面加环境变量；要给命令设环境变量，请在那台主机的系统环境变量里设置。
        </span>
        <span v-else class="block text-[11px] leading-relaxed text-muted-foreground" data-testid="run-bin-help">
          命令名或路径；留空是 <code class="font-mono">agent</code>，旧版叫 <code class="font-mono">cursor-agent</code>，按那台主机上装的写。
          运行时由登录 shell（bash）执行，只读 <code class="font-mono">.bash_profile</code> / <code class="font-mono">.profile</code>，不读 <code class="font-mono">.zshrc</code>：
          {{ hostIsMac ? 'macOS 上' : '' }}找不到命令时，这里写完整路径，例如 <code class="font-mono">~/.local/bin/agent</code>。
          <span class="mt-1 block" data-testid="run-bin-env-note">
            要给命令带环境变量，写在命令前面：<code class="font-mono">变量=值 命令</code>，多个用空格隔开，例如
            <code class="font-mono">GROK_TITLE_REFRESH=0 grok</code>。如果发现 Grok CLI 被额外扣次数，就在这里加上 <code class="font-mono">GROK_TITLE_REFRESH=0</code>。
            值里只能有字母、数字和 <code class="font-mono">_ . , : / @ % + = -</code>，会出现在运行记录和命令预览里，不要放密钥。
            也可以改主机登录 shell 的启动文件：在主机的 <code class="font-mono">~/.profile</code> 里加一行
            <code class="font-mono">export GROK_TITLE_REFRESH=0</code>（主机上有 <code class="font-mono">~/.bash_profile</code> 时写在那里，登录 shell 只读它），
            这个用户在这台主机上经 Hub 运行的所有命令都生效，下一次运行立即生效。
          </span>
        </span>
      </label>

      <!-- 额外参数（#435）：追加在命令里的 CLI 自己的参数，Hub 不解释它们。旧版 Hub 会悄悄丢掉它不认识的字段，所以认得（下发了上限）才显示；
           SDK 引擎的命令行由 Hub 固定拼出，用不了——平时藏起来，但已经写了内容时留着并报错（不悄悄丢掉用户写的东西） -->
      <div v-if="limits.runExtraArgs > 0 && (!isSdk || form.run.extraArgs?.trim())" class="space-y-1" data-testid="run-extra-args-field">
        <div class="flex items-center justify-between text-[11px] font-medium text-foreground">
          <label for="run-extra-args">额外参数（可选）</label>
          <span class="font-mono font-normal" :class="extraArgsCount > limits.runExtraArgs ? 'text-destructive' : 'text-muted-foreground'">{{ extraArgsCount }}/{{ limits.runExtraArgs }}</span>
        </div>
        <input
          id="run-extra-args"
          ref="runExtraArgsInput"
          v-model="form.run.extraArgs"
          type="text"
          autocomplete="off"
          spellcheck="false"
          placeholder="例如：--no-wait-for-background"
          :disabled="saving"
          :aria-invalid="!!extraArgsError"
          :class="[fieldClass, extraArgsError ? 'border-destructive' : 'border-border/80', 'h-8 w-full font-mono']"
          data-testid="run-extra-args"
          @blur="touched.extraArgs = true"
        />
        <span v-if="extraArgsError" class="block text-[11px] leading-relaxed text-destructive" role="alert" data-testid="run-error-extraargs">{{ extraArgsError }}</span>
        <span class="block text-[11px] leading-relaxed text-muted-foreground" data-testid="run-extra-args-help">
          追加在命令里的 CLI 自己的参数，例如 <code class="font-mono">--no-wait-for-background</code>；用空格隔开，值里有空格就用单引号或双引号包起来（只有引号分组，没有转义和变量展开）。
          Hub 不解释这些参数，只保证它们原样、一个一个地交给命令，所以 CLI 升级后新增的参数也能直接用。
          Hub 自己拼进命令的参数不能写在这里：对话来源、模型、权限姿态、目录请用上面的选项
          （<code class="font-mono">-p</code>、<code class="font-mono">--resume</code>、<code class="font-mono">--continue</code>、<code class="font-mono">--model</code>、<code class="font-mono">--force</code>、<code class="font-mono">--workspace</code>、<code class="font-mono">--output-format</code> 等会被拒绝）。
          只对 Cursor CLI 引擎、Linux / macOS 主机有效（Cursor SDK 引擎与 Windows 主机不支持）；会出现在运行记录和命令预览里，不要放密钥。
        </span>
      </div>

      <!-- 命令预览（#435）：服务端按上面的选项拼出点「运行」时会执行的那一行命令，与真正的运行共用同一套校验与拼装；只读，不会运行任何东西。
           旧版 Hub 没有这个接口（404）时整块不显示 -->
      <div v-if="!cmdPreviewUnsupported" class="space-y-1" :class="freshPreview ? '' : 'opacity-60'" :data-fresh="freshPreview ? 'true' : 'false'" data-testid="run-command-preview">
        <div class="flex items-center justify-between text-[11px] font-medium text-foreground">
          <span>命令预览<span v-if="cmdPreview?.windows" class="ml-1 font-normal text-muted-foreground">（Windows 主机：PowerShell 写法）</span></span>
          <Loader2 v-if="cmdPreviewLoading" class="size-3 animate-spin text-muted-foreground" aria-hidden="true" data-testid="run-command-preview-loading" />
        </div>
        <!-- 预览框的高度先预留出来（够放 4 行命令）：预览是改完选项 350 ms 之后才回来的，回来时「还拼不出」换成一整段命令，
             要是框的高度跟着变，下面的「保存」就会在这一刻往下跳——刚填完就去点它的人（和 e2e）正好点在跳走之前的位置上，什么也没点到 -->
        <div class="max-h-40 min-h-[5.5rem] overflow-auto rounded-sm border border-border/60 bg-background/60 p-2" data-testid="run-command-preview-box">
          <pre
            v-if="cmdPreview?.command"
            class="whitespace-pre-wrap break-all font-mono text-[10px] leading-relaxed text-foreground/90"
            data-testid="run-command-preview-command"
          >{{ cmdPreview.command }}</pre>
          <p v-else-if="cmdPreview?.problems?.length" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="run-command-preview-problems">
            还拼不出完整的命令：{{ cmdPreview.problems.join('；') }}
          </p>
        </div>
        <p v-if="cmdPreview?.note" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="run-command-preview-note">{{ cmdPreview.note }}</p>
        <p v-if="cmdPreview?.args?.length" class="flex flex-wrap items-center gap-1 text-[11px] text-muted-foreground" data-testid="run-command-preview-args">
          额外参数拆成 {{ cmdPreview.args.length }} 个：
          <code v-for="(a, i) in cmdPreview.args" :key="i" class="max-w-full break-all rounded-xs border border-border/60 bg-muted/20 px-1 font-mono text-foreground/90" data-testid="run-command-preview-arg">{{ a }}</code>
        </p>
        <p v-if="cmdPreviewFailed" class="text-[11px] leading-relaxed text-amber-700 dark:text-amber-400" role="status" data-testid="run-command-preview-failed">
          命令预览暂时拿不到：{{ cmdPreviewFailed }}（不影响保存，保存时服务端会再校验一次）
        </p>
        <span class="block text-[11px] leading-relaxed text-muted-foreground">
          提示词用 <code class="font-mono">&lt;提示词&gt;</code> 占位；「指定会话」没固定对话编号时，编号运行时才从工作流里取，用 <code class="font-mono">&lt;对话编号&gt;</code> 占位。
        </span>
      </div>
    </section>

    <p v-if="serverError" class="rounded-sm border border-destructive/40 bg-destructive/5 px-2.5 py-1.5 text-xs leading-relaxed text-destructive" role="alert" data-testid="launcher-error-server">
      {{ serverError }}
    </p>
    <p class="text-[11px] leading-relaxed text-muted-foreground">预设会决定你点「运行」后主机上运行什么，所以保存时需要再验证一次登录密码。</p>

    <div class="flex flex-wrap items-center justify-end gap-2 pt-1">
      <Button type="button" variant="ghost" size="sm" class="h-8 text-xs" :disabled="saving" data-testid="launcher-cancel" @click="emit('cancel')">取消</Button>
      <Button type="submit" variant="outline" size="sm" class="h-8 text-xs" :disabled="saving" data-testid="launcher-save">
        <Loader2 v-if="saving" class="size-3.5 animate-spin" />
        {{ saving ? '保存中…' : isNew ? '保存' : '保存修改' }}
      </Button>
      <Button
        type="button"
        size="sm"
        class="h-8 gap-1 text-xs"
        :disabled="saving || !startable"
        :title="startable ? '' : '这台主机现在不能运行（离线、未启用、已删除或是 SSH 主机）'"
        data-testid="launcher-save-start"
        @click="submit(true)"
      >
        <Play class="size-3.5" />保存并运行
      </Button>
    </div>
  </form>
</template>
