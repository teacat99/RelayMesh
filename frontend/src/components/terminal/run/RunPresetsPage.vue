<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import LauncherList from '../launcher/LauncherList.vue'
import LauncherForm from '../launcher/LauncherForm.vue'
import { useTerminalStore } from '../../../stores/terminal'
import { useSessionLaunchersStore } from '../../../stores/sessionLaunchers'
import { toApiError, UnlockCancelled, type HostView, type LauncherEngine, type LauncherOtherRun, type LauncherRunView, type TerminalLauncher } from '../../../api/terminal'
import { draftOf, headlessDraft, isSdkPreset, launcherLimits, presetPhrase, type LauncherDraft } from '../../../lib/terminal/launcher'
import { autoResumeCap } from '../../../lib/terminal/agentRunLimits'
import { runNotice, runReadiness, stopNotice } from '../../../lib/terminal/launcherRun'
import { applyPrefillValues, computePrefill, prefillValuesOf, type Prefill, type PrefillMarks, type PrefillSession } from '../../../lib/terminal/launcherPrefill'
import { projectScope, suggestDraft, suggestLauncher, type ListTab, type TabChoice } from '../../../lib/terminal/sessionLaunchers'
import { execThreadPath } from '../../../lib/mode'
import { settleDialogHistory } from '../../../composables/useDialogBackGesture'

/**
 * 「运行」面板里的「续聊预设」页（#383；原来是会话页顶栏「终端」按钮打开的独立弹窗 TerminalLauncherDialog，#126 起只管「非交互续聊」预设）：
 *   list  预设清单（运行 / 编辑 / 删除，加上「其他运行」）；
 *   edit  新建或编辑一条预设（只能是非交互续聊）。
 * 点「运行」由服务端经主机的执行通道提交一次 `agent -p --resume …`，结果（状态、用时、最后一条回复）显示在清单里；
 * 浏览器什么都不用执行，也不开终端。
 *
 * 旧版的交互式「开终端」预设已经停用（#245）：不能再新建、启动、编辑，清单里只留删除；要在主机上开终端，用 ExecMesh 的网页终端。
 *
 * 从会话页打开时带着这个会话的工作流编号（#140）：清单分「本项目 / 全部」，本项目里没有对应的续聊预设时，
 * 顶上给一张预填好的「为这个会话创建续聊预设」建议卡（数据来自 GET /terminal/launchers/for-session）。
 *
 * 外壳（对话框、左栏 / 手机分段、标题、关闭）在 RunPanel.vue；这一页只在面板打开且选中「续聊预设」或「Cursor SDK」时挂载，
 * 挂载 = 开始轮询、卸载 = 停止轮询（原来由弹窗的 open 驱动）。列表 / 表单 / 运行记录的逻辑与 data-testid 都没有变。
 *
 * 两个启动方式共用这一页（#384）：engine 决定这一页管哪个引擎的预设——cli（默认）= 续聊预设（Cursor CLI，含停用的旧交互式预设）；
 * sdk = Cursor SDK 预设（命令由主机上的 relaymesh-sdk-agent 垫片执行）。清单按引擎筛，新建 / 一键创建的预设预选这个引擎，表单里仍可换引擎。
 */
const props = withDefaults(defineProps<{ workflowId?: string; engine?: LauncherEngine }>(), { workflowId: undefined, engine: 'cli' })
const emit = defineEmits<{ (e: 'close'): void }>()

const terminal = useTerminalStore()
const sessionLaunchers = useSessionLaunchersStore()
const router = useRouter()

type View = 'list' | 'edit'
const view = ref<View>('list')

const limits = computed(() => launcherLimits(terminal.prefs?.limits))
// 「异常退出时自动续跑」的说明里写的「24 小时内最多几次」跟着设置走（设置 → ExecMesh → 终端偏好 →「运行频率限额」）。
const autoResumeMax = computed(() => autoResumeCap(terminal.prefs))
const sdkPage = computed(() => props.engine === 'sdk')
// 清单按引擎筛：续聊预设页 = 不是 SDK 的全部预设（含停用的旧交互式预设，只能删除）；SDK 页 = SDK 预设。上限与重名检查仍按全部预设算。
const launchers = computed(() => terminal.launchers.filter(l => isSdkPreset(l) === sdkPage.value))
const totalPresets = computed(() => terminal.launchers.length)
const hosts = computed<HostView[]>(() => terminal.hosts)

// ---------- 清单 ----------
/** 正在提交运行的「非交互续聊」预设（要先解锁、再等服务端接收）。 */
const runBusyId = ref('')
/** 正在取消的「其他非交互运行」（#147）：取消只需要登录，不需要解锁。 */
const cancelBusyId = ref('')

/**
 * 取消一次不属于任何预设的运行：主机会终止它，对话本身不受影响（之后还可以续聊）。
 * 运行刚好结束了也不算错——服务端把最终记录原样返回，清单随即刷新成真实状态。
 */
async function cancelOther(r: LauncherOtherRun) {
  if (cancelBusyId.value) return
  cancelBusyId.value = r.run_id
  try {
    await terminal.cancelOtherRun(r.run_id)
    toast.success('已取消这次运行', { description: '主机会终止它；对话本身没有结束，之后还可以续聊。' })
  } catch (e) {
    terminal.notifyError(e, '取消运行失败')
  } finally {
    cancelBusyId.value = ''
  }
}

/**
 * 停止预设正在进行的运行（#408）：LauncherList 里已经过了两步确认。只需要登录，不需要解锁；「停止中…」登记在 store 里，
 * 与会话页底部的「停止」共用。请求没发出去时 store 已撤销登记，这里只负责提示。
 */
async function stopRun(r: LauncherRunView) {
  try {
    await sessionLaunchers.stop(r.run_id, props.workflowId)
    const n = stopNotice(r.state)
    toast.success(n.title, { description: n.description, duration: 8_000 })
  } catch (e) {
    terminal.notifyError(e, '停止运行失败')
  }
}

/** 正在取消自动续跑的出事运行（#151）：取消只需要登录，不需要解锁。 */
const autoBusyId = ref('')

/**
 * 取消一次排期中的自动续跑：只是让系统少做一件事，已经开跑 / 作废的服务端回 409，清单随即刷新成真实状态。
 */
async function cancelAuto(r: LauncherRunView) {
  if (autoBusyId.value) return
  autoBusyId.value = r.run_id
  try {
    await terminal.cancelAutoResume(r.run_id)
    toast.success('已取消这次自动续跑', { description: '这次失败不会再自动重试；想接着聊，可以直接点「运行」。' })
  } catch (e) {
    terminal.notifyError(e, '取消自动续跑失败')
  } finally {
    autoBusyId.value = ''
  }
}

/**
 * 运行一次「非交互续聊」预设：服务端直接提交（需要刚刚解锁），这里只负责说清楚发生了什么、去哪里看结果。
 * 前置条件不满足（主机离线、对话还在运行、上一次还没跑完……）时服务端不产生任何运行记录，原因就地提示。
 */
async function runPreset(l: TerminalLauncher) {
  if (runBusyId.value) return
  const ready = runReadiness(terminal.hostByCode(l.host), terminal.launcherRuns[l.id])
  if (!ready.ok) {
    toast.error(`没能运行「${l.name}」`, { description: ready.text })
    return
  }
  runBusyId.value = l.id
  try {
    const plan = await terminal.runLauncher(l.id)
    const n = runNotice(plan)
    toast.success(n.title, { description: n.description, duration: plan.warnings?.length ? 15_000 : 8_000 })
  } catch (e) {
    terminal.notifyError(e, `运行「${l.name}」失败`)
  } finally {
    runBusyId.value = ''
  }
}

async function removePreset(l: TerminalLauncher) {
  try {
    await terminal.deleteLauncher(l.id)
    toast.success(`已删除预设「${l.name}」`, { description: '已经在运行的会话不受影响。' })
  } catch (e) {
    terminal.notifyError(e, '删除预设失败')
  }
}

// ---------- 本项目 / 全部、为这个会话创建续聊预设（#140） ----------
const sessionView = computed(() => (props.workflowId ? sessionLaunchers.views[props.workflowId] ?? null : null))
const scope = computed(() => projectScope(sessionView.value))
const suggest = computed(() => sessionView.value?.suggest ?? null)
const suggestReason = computed(() => sessionView.value?.reason ?? '')
/** 标签的选择：auto = 还没选过。放在这里（而不是清单里）是因为进编辑页再回来清单会重新挂载，选择不该丢。 */
const listTab = ref<TabChoice>('auto')
const suggestBusy = ref(false)

/** 一键创建建议的预设：保存要先解锁（预设决定点「运行」之后会运行什么）；建好后视图马上读新，建议卡收起、会话页的「运行」按钮就位。 */
async function createSuggested() {
  const s = suggest.value
  if (!s || s.needs_host || suggestBusy.value) return
  const l = suggestLauncher(s, props.engine)
  suggestBusy.value = true
  try {
    await terminal.saveLauncher(l)
    toast.success(`已创建预设「${l.name}」`, {
      description: '这个会话停下来时，输入区底部会出现「运行」按钮；运行前会先请你确认。',
      duration: 8_000,
    })
    if (props.workflowId) await sessionLaunchers.refresh(props.workflowId)
    listTab.value = 'project'
  } catch (e) {
    terminal.notifyError(e, '创建预设失败')
  } finally {
    suggestBusy.value = false
  }
}

/** 调整后创建：打开新建表单，名字 / 目录 / 工作流 / 权限姿态已按建议填好；主机没法唯一确定时取名字对上的第一台（人可以改）。模型与模型参数沿用同引擎最近创建的预设（#393 A）。 */
function customizeSuggested() {
  const s = suggest.value
  if (!s) return
  const d = suggestDraft(s, s.host || sessionView.value?.hosts?.[0] || '', props.engine)
  // 主机、目录、工作流编号建议里已经有了（都来自这个会话）；只补模型与模型参数。
  const pre = computePrefill({ engine: props.engine, launchers: terminal.launchers, hosts: hosts.value, session: prefillSession.value })
  d.run.model = pre.values.model
  if (d.run.sdk) d.run.sdk.params = pre.values.params
  const fromSession = { from: 'session' } as const
  const marks: PrefillMarks = {
    ...(d.host ? { host: fromSession } : {}),
    ...(d.dir ? { dir: fromSession } : {}),
    ...(d.run.workflow ? { workflow: fromSession } : {}),
    ...(pre.marks.model ? { model: pre.marks.model } : {}),
    ...(pre.marks.params ? { params: pre.marks.params } : {}),
  }
  draft.value = d
  prefill.value = { values: prefillValuesOf(d), marks }
  draftIsNew.value = true
  formError.value = ''
  view.value = 'edit'
}

// ---------- 编辑 ----------
const draft = ref<LauncherDraft | null>(null)
/** 新建时的预填记录（#393 A）：表单据此显示来源、换主机 / 引擎时重算没动过的字段；编辑已有预设时为空。 */
const prefill = ref<Prefill | null>(null)
/** 从会话页进入时，这个会话在哪台主机、哪个目录（给预填用）；不是从会话页进入就没有。 */
const prefillSession = computed<PrefillSession | null>(() => {
  if (!props.workflowId) return null
  const v = sessionView.value
  return { workflowId: props.workflowId, host: v?.host, hosts: v?.hosts ?? [], dir: v?.dir }
})
const draftIsNew = ref(true)
/** 表单标题：「新建续聊预设」/「编辑续聊预设」/「新建 SDK 预设」/「编辑 SDK 预设」。 */
const heading = computed(() => presetPhrase(draftIsNew.value ? '新建' : '编辑', props.engine))
const saving = ref(false)
const formError = ref('')

/**
 * 新建：主机、目录、工作流编号、模型与模型参数按来源预填（#393 A）——从会话页进入时取这个会话的，否则沿用同引擎最近创建的预设；
 * 都没有就和以前一样（主机取可选主机里的第一台，其余留空）。预填的来源写在字段旁边，可以直接改。
 */
function newHeadlessPreset() {
  const pre = computePrefill({ engine: props.engine, launchers: terminal.launchers, hosts: hosts.value, session: prefillSession.value })
  const d = headlessDraft(pre.values.host, props.engine)
  applyPrefillValues(d, pre.values)
  draft.value = d
  prefill.value = pre
  draftIsNew.value = true
  formError.value = ''
  view.value = 'edit'
}

function editPreset(l: TerminalLauncher) {
  draft.value = draftOf(l)
  prefill.value = null
  draftIsNew.value = false
  formError.value = ''
  view.value = 'edit'
}

// 重名按全部预设查（两个引擎的预设名字不能重）。
const others = computed(() => terminal.launchers.filter(l => l.id !== draft.value?.id))

async function savePreset(l: TerminalLauncher, thenStart: boolean) {
  if (saving.value) return
  saving.value = true
  formError.value = ''
  try {
    await terminal.saveLauncher(l)
  } catch (e) {
    // 取消解锁：什么都没发生，留在表单里；其余失败（重名、目录不是完整路径……）把服务端的原因就地写出来。
    if (!(e instanceof UnlockCancelled)) formError.value = toApiError(e).message
    saving.value = false
    return
  }
  saving.value = false
  draft.value = null
  view.value = 'list'
  if (thenStart) {
    // 以服务端保存下来的那份为准（名字被规整过），别用表单里的草稿运行。
    const saved = terminal.launchers.find(x => x.id === l.id) ?? l
    await runPreset(saved)
  } else {
    // 在表单里换了引擎：这条预设不再属于当前这一页，说明它去了哪里（否则像是保存之后预设消失了）。
    const moved = isSdkPreset(l) !== sdkPage.value
    toast.success(
      draftIsNew.value ? `已保存预设「${l.name}」` : `已更新预设「${l.name}」`,
      moved ? { description: isSdkPreset(l) ? '这条预设现在用 Cursor SDK 引擎，在左栏「Cursor SDK」里。' : '这条预设现在用 Cursor CLI 引擎，在左栏「Cursor CLI」里。' } : undefined,
    )
  }
}

/** 清单里点「运行记录」：关掉面板，到 ExecMesh 的模型线程里看这次运行的完整输出。 */
async function openThread(key: string) {
  emit('close')
  await nextTick()
  await settleDialogHistory()
  await router.push(execThreadPath(key))
}

// ---------- 面板行为 ----------
/**
 * 编辑表单里 Esc 回到清单（不丢弃清单，也不是整个关掉）；点外面不关，免得填了一半的内容丢了。
 * 对话框在外壳（RunPanel.vue）里：它把 Esc / 点外面转给这一页来决定是否拦下，所以这两个函数要暴露出去。
 */
function onEscape(e: KeyboardEvent) {
  if (view.value === 'edit') {
    e.preventDefault()
    if (!saving.value) view.value = 'list'
  }
}
function onOutside(e: Event) {
  if (view.value !== 'list') e.preventDefault()
}
defineExpose({ onEscape, onOutside })

const hostsLoaded = computed(() => terminal.hostsLoaded)
const gateClosed = computed(() => terminal.status !== null && !terminal.gateOpen)

// ---------- 挂载 / 卸载 ----------
// 这一页开着期间轮询主机与总闸状态：「在线 / 离线」「已在运行」要跟着实际情况走；终端里有操作时它也负责给解锁令牌保活。
// 面板关掉或切到别的启动方式时这一页卸载，轮询随之停掉；再回来就是一个全新的清单视图（与原来「关掉弹窗再打开」一致）。
let polling = false
let runPolling = false
// 会话对应的预设视图（#140）：开着期间按它自己的节奏读（有运行在进行时勤一点）；记下读的是哪个工作流，卸载时才能对称地停掉。
let sessionPolled = ''
function stopSessionPolling() {
  if (sessionPolled) sessionLaunchers.stopPolling(sessionPolled)
  sessionPolled = ''
}
onMounted(() => {
  if (!polling) {
    terminal.startPolling()
    polling = true
  }
  // 轮询是共享的（别的页面可能已经在轮询、不会立刻刷新）：打开时主动读一次，免得「在线 / 已在运行」是旧的。
  void terminal.refreshHosts()
  void terminal.loadStatus()
  // 非交互续聊的运行现状：开着期间轮询（有运行在进行时勤一点）。
  if (!runPolling) {
    terminal.startLauncherRunPolling()
    runPolling = true
  }
  if (props.workflowId && !sessionPolled) {
    sessionPolled = props.workflowId
    sessionLaunchers.startPolling(sessionPolled)
  }
})
// 回到清单（保存 / 删除预设之后）：「本项目」里有哪些、还要不要给建议都变了，马上读新，不等下一轮。
watch(view, v => {
  if (v === 'list' && props.workflowId) void sessionLaunchers.refresh(props.workflowId)
})
onBeforeUnmount(() => {
  if (polling) terminal.stopPolling()
  if (runPolling) terminal.stopLauncherRunPolling()
  stopSessionPolling()
})
</script>

<template>
  <!-- 面板右栏里的一页：自己是 flex 列、只有中间的正文滚动（外壳的对话框固定高度，不再有「整个弹窗滚动」）。
       min-w-0：一条很长的目录 / 命令不能把整列撑出面板（右边的按钮被挤出屏幕）。 -->
  <div class="flex min-h-0 flex-1 flex-col" data-testid="terminal-launcher" :data-view="view">
    <div class="min-h-0 flex-1 space-y-3 overflow-y-auto px-5 py-4 [&>*]:min-w-0">
      <div v-if="view === 'edit'" class="space-y-1" data-testid="launcher-edit-heading">
        <h3 class="text-sm font-semibold text-foreground">{{ heading }}</h3>
        <p v-if="sdkPage" class="text-xs leading-relaxed text-muted-foreground">选一台装了 relaymesh-sdk-agent 垫片的主机和一个目录，写明接着哪个对话；之后点「运行」，由 Hub 在那台主机上用 Cursor SDK 接着原对话运行一次，不开终端。</p>
        <p v-else class="text-xs leading-relaxed text-muted-foreground">选一台主机和一个目录，写明接着哪个对话；之后点「运行」，由 Hub 在那台主机上接着原对话运行一次，不开终端。</p>
      </div>

      <p v-if="gateClosed" class="rounded-sm border border-amber-500/40 bg-amber-500/5 px-3 py-2 text-xs leading-relaxed text-amber-700 dark:text-amber-400" data-testid="launcher-gate-closed">
        终端功能当前没有开启（需要先设置登录密码），暂时不能启动会话。
      </p>

      <LauncherList
        v-if="view === 'list'"
        :launchers="launchers"
        :hosts="hosts"
        :hosts-loaded="hostsLoaded"
        :limits="limits"
        :runs="terminal.launcherRuns"
        :run-busy-id="runBusyId"
        :others="terminal.launcherOthers"
        :cancel-busy-id="cancelBusyId"
        :auto-busy-id="autoBusyId"
        :stop-requests="sessionLaunchers.stopRequests"
        :scope="scope"
        :tab="listTab"
        :suggest="suggest"
        :suggest-reason="suggestReason"
        :suggest-busy="suggestBusy"
        :engine="engine"
        :total="totalPresets"
        @update:tab="(t: ListTab) => (listTab = t)"
        @create-suggested="createSuggested"
        @customize-suggested="customizeSuggested"
        @run="runPreset"
        @open-thread="openThread"
        @cancel-run="cancelOther"
        @cancel-auto="cancelAuto"
        @stop-run="stopRun"
        @edit="editPreset"
        @remove="removePreset"
        @create-headless="newHeadlessPreset"
      />
      <LauncherForm
        v-else-if="draft"
        :draft="draft"
        :is-new="draftIsNew"
        :prefill="prefill"
        :prefill-session="prefillSession"
        :hosts="hosts"
        :others="others"
        :limits="limits"
        :auto-resume-max="autoResumeMax"
        :saving="saving"
        :server-error="formError"
        @save="savePreset"
        @cancel="view = 'list'"
      />

      <p v-if="view === 'list' && !sdkPage" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="launcher-legacy-note">
        旧版的交互式「开终端」预设已停用，只能删除；要在主机上开终端，请直接用 ExecMesh 的网页终端。
      </p>
    </div>
  </div>
</template>
