<script setup lang="ts">
import { ref, computed, onMounted, onUnmounted, watch, nextTick } from 'vue'
import { useMediaQuery } from '@vueuse/core'
import { useRoute, useRouter } from 'vue-router'
import { useSessionStore } from '../stores/session'
import { useTaskStore } from '../stores/task'
import { useSettingsStore } from '../stores/settings'
import { useAuthStore } from '../stores/auth'
import AppSidebar, { type UnifiedItem } from '../components/AppSidebar.vue'
import ArchiveDialog from '../components/ArchiveDialog.vue'
import SessionHeader from '../components/feedback/SessionHeader.vue'
import PreviewMessageList from '../components/feedback/preview-view/PreviewMessageList.vue'
import FeedbackInputDock from '../components/feedback/FeedbackInputDock.vue'
import MessageSearchLink from '../components/feedback/MessageSearchLink.vue'
import { sessionJumpRequest } from '../composables/useSessionJump'
import TaskWorkspace from '../components/feedback/TaskWorkspace.vue'
import PendingTopBar from '../components/shell/PendingTopBar.vue'
import ArtifactPreviewPane from '../components/artifact/ArtifactPreviewPane.vue'
import { useProjectDocStore } from '../stores/projectDocs'
import WorkflowTaskStrip from '../components/feedback/WorkflowTaskStrip.vue'
import CapsuleReminderBar from '../components/feedback/CapsuleReminderBar.vue'
import { lazyDialog, lazyPage } from '../utils/lazyComponent'
import { chunkLoaders } from '../utils/lazyChunks'
import { useWorkItemStore } from '../stores/workItems'
import { useConfirmStore } from '../stores/confirms'
import { sessionsApi } from '../api/client'
import { settleDialogHistory } from '../composables/useDialogBackGesture'
import { useImeFocusGuard } from '../composables/useImeFocusGuard'
import { diag } from '../lib/pageDiag'
import type { FeedbackSession, SessionImage } from '../api/types'
import { toast } from 'vue-sonner'
import { AlertTriangle, RefreshCw, WifiOff } from 'lucide-vue-next'
import { perfMark, perfMeasure } from '../utils/perf'
import { appendedToast, requeuedToast, retractedToast } from '../lib/inbox'
import { isNotice, onlyRounds } from '../lib/asyncMode'
import { isDeepLinkPending } from '../lib/notifyBus'
import { homeLocation, routeWriting, workflowKeyOf } from '../lib/sessionRoute'
import { setToastAnchor } from '../lib/toastAnchor'
import { browserDraftStorage } from '../lib/localDraft'
import { newOutboxOwner } from '../lib/sendOutbox'
import { recoverOutbox, sendWithOutbox, type RestoredContent } from '../lib/sendOutboxFlow'
import { nextRetractCheck, reconcileRetracts, runRetract, type RetractReport } from '../lib/retractFlow'
import { retractAdapterFor, type RetractApis } from '../lib/retractAdapters'
import type { RetractKind } from '../lib/retractPending'
import {
  SIDEBAR_PREF_KEY,
  countVisibleWorkflows,
  effectiveSidebarCollapsed,
  parseSidebarPref,
  type SidebarPref,
} from '../lib/sidebarDefault'

const sessionStore = useSessionStore()
const taskStore = useTaskStore()
const settingsStore = useSettingsStore()
const authStore = useAuthStore()
const workStore = useWorkItemStore()
const confirmStore = useConfirmStore()
const router = useRouter()
const route = useRoute()

// 任务清单 / 群聊 / 项目 / 文档整页与任务详情弹窗是「点开时才取」的块（#186）：入口脚本里只留会话页本身。
// 取回之前整页显示页头骨架 + 加载中（汉堡与展开侧栏照常能点）；首屏安静后会在空闲时预取，悬停入口时也会提前取（utils/lazyChunks）。
const WorkPage = lazyPage(chunkLoaders.work)
const GroupPage = lazyPage(chunkLoaders.group)
const ProjectsPage = lazyPage(chunkLoaders.projects)
const DocsPage = lazyPage(chunkLoaders.docs)
const WorkItemDetail = lazyDialog(chunkLoaders.workDetail)

// 任务清单（/work/:workflowId）与会话共用同一个壳：左侧栏不变，右侧工作区整页换成任务清单。
const isWorkView = computed(() => route.name === 'work')
const isDocsView = computed(() => route.name === 'docs')
const isGroupView = computed(() => route.name === 'group')
// 项目页与项目里的单篇文档页（project-doc，#131）同属项目区：同一个壳、同样的侧栏高亮与「点会话回首页」行为。
const isProjectsView = computed(() => route.name === 'projects' || route.name === 'project-doc')
const docStore = useProjectDocStore()

const activeItemType = ref<'feedback' | 'task'>('feedback')
const activeItemId = ref<string | null>(null)

// 界面此刻显示的工作流键，以及地址上的深链是不是还没处理完（#353 C1：处理完的地址一直带着 ?wf=<当前工作流>，所以要和它比；
// 正在把选中写回地址的那一小段里地址是旧的、不算深链）。
const selectedWfKey = computed(() => workflowKeyOf(sessionStore.selectedSession || sessionStore.currentSession))
const deepLinkPending = computed(() => isDeepLinkPending(route.name, route.query, selectedWfKey.value, routeWriting.value))
// 会话页（时间线）是否在显示。深链接（/?wf=…&s=…）解析完之前不算：此时「默认选中的会话」只是占位，马上会被目标取代，
// 为它取整张会话表 / 任务 / 确认项都是白付的（#169）。
const onSessionPane = computed(() =>
  !isWorkView.value && !isDocsView.value && !isGroupView.value && !isProjectsView.value &&
  activeItemType.value === 'feedback' && !deepLinkPending.value,
)
// 整张会话表只在会话页显示时才顺带加载（任务 / 文档 / 群聊 / 项目等页面不需要它）；切回来时 store 先秒开缓存、再回源
watch(onSessionPane, shown => sessionStore.setTimelineActive(shown), { immediate: true })
onUnmounted(() => sessionStore.setTimelineActive(false))

// 会话页的任务数据（页头下方的「项目任务」总览、每一轮下方的「本轮任务」）：只在看会话时加载当前工作流的任务，
// 进入任务清单整页、托管自驾或离开时清掉。
const feedWorkflowId = computed(() => {
  if (!onSessionPane.value) return ''
  return (sessionStore.selectedSession || sessionStore.currentSession)?.workflow_id || ''
})
watch(feedWorkflowId, id => workStore.watchFeed(id), { immediate: true })
onUnmounted(() => workStore.watchFeed(''))
// 时间线里的确认卡与工具栏的「待答复」徽标：同样只在看会话时关注当前工作流
watch(feedWorkflowId, id => confirmStore.watchWorkflow(id), { immediate: true })
onUnmounted(() => confirmStore.watchWorkflow(''))
// 手机宽度：「搜索消息」入口不再单占页头下面的一行，改放进输入区上方的芯片条末尾（#155）
const isPhone = useMediaQuery('(max-width: 767.98px)')
const isArchiveOpen = ref(false)
const isMobileSidebarOpen = ref(false)
const isChatScrolledUp = ref(false)
const hasDraftImages = computed(() => {
  return (inputDockRef.value?.images?.length || 0) > 0
})

// 会话列表暴露 scrollToSession / scrollToBottom / scrollByDelta 三个方法，页头、输入区、会话号跳转都靠它定位。
const messageListRef = ref<InstanceType<typeof PreviewMessageList> | null>(null)

// 正文里点「会话号」（sess-xxxxxxxx）：在当前会话页里滚到那一轮。请求由 composables/useLinkRefs 经 useSessionJump 单例转交，
// 只响应正在看的这个工作流（别的页面 / 别的工作流的请求走深链，不会落到这里）
watch(sessionJumpRequest, req => {
  if (!req) return
  const sel = sessionStore.selectedSession
  if ((sel?.workflow_id || sel?.session_id || '') !== req.workflowId) return
  void nextTick(() => messageListRef.value?.scrollToSession(req.sessionId))
})
const inputDockRef = ref<InstanceType<typeof FeedbackInputDock> | null>(null)

// ───────────────────────── 发送队列（#345）─────────────────────────
// 提交时先把用户的原始输入落到本机，再清空输入框、发请求：服务器收下才移除；请求没送到就放回输入框；
// 页面在请求途中被关闭 / 刷新 / 崩溃，下次打开这个工作流时放回输入框（规则与存储见 lib/sendOutbox.ts、lib/sendOutboxFlow.ts）。
const outboxOwner = newOutboxOwner()
const outboxEnv = () => ({ store: browserDraftStorage(), owner: outboxOwner, now: () => Date.now() })

// 放回输入框：只放进它所属的工作流的输入区（输入区此刻绑定的是别的工作流就返回 false，条目留在队列里等用户回到那个工作流）
function restoreIntoDock(c: RestoredContent): boolean {
  const dock = inputDockRef.value
  return !!dock && dock.restoreFor(c.workflowId, { text: c.text, presets: c.presets, images: c.images as SessionImage[] })
}

let outboxTimer: ReturnType<typeof setTimeout> | null = null
function recoverInterruptedSends() {
  if (outboxTimer) {
    clearTimeout(outboxTimer)
    outboxTimer = null
  }
  const r = recoverOutbox({ ...outboxEnv(), restore: restoreIntoDock })
  if (r.restored.length > 0) {
    const n = r.restored.length
    toast.warning(n === 1 ? '上次发送被中断，内容已放回输入框' : `有 ${n} 条发送被中断，内容已放回输入框`, {
      description:
        '页面在请求途中被关闭或刷新，服务器可能没有收到。若消息流里已经有这一条，清空输入框即可。' +
        (r.droppedImages > 0 ? `另有 ${r.droppedImages} 张图片没能保留，请重新添加。` : ''),
      duration: 20_000,
    })
  }
  // 还有别的页面留下的、没到时间的条目：到点再看一次（那个页面也许只是请求慢，不是死了）
  if (r.nextCheckIn !== null) outboxTimer = setTimeout(recoverInterruptedSends, r.nextCheckIn + 100)
}
// 页面启动、切换工作流之后（输入区已经按新工作流绑定并载入草稿）各看一次
onMounted(() => void nextTick(recoverInterruptedSends))
watch(feedWorkflowId, () => void nextTick(recoverInterruptedSends), { flush: 'post' })
onUnmounted(() => {
  if (outboxTimer) clearTimeout(outboxTimer)
})

// ───────────────────────── 撤回待确认（#382）─────────────────────────
// 点「撤回」之后可能出现「服务端其实撤回成功了、响应却没回来」（页面正在重连、15 秒超时、反代断开）：以前只看到「撤回失败」，
// 那条追加在服务端已经没了，内容却既不在队列里、也没放回输入框——文字就丢了。
// 现在撤回前先把内容记在本机；没拿到确定答复就算「待确认」：重连 / 恢复在线 / 页面重新可见 / 定时退避 / 重新打开页面时自动对账，
// 查清已撤回就放回输入框，查清没撤回就如实告诉用户（规则与存储见 lib/retractPending.ts、lib/retractFlow.ts、lib/retractAdapters.ts）。
// 输入区绑定的工作流（模板里传给输入区的就是它）：放回输入框只放进它所属的工作流，所以条目记的也是这个。
const dockWorkflowId = computed(() => sessionStore.selectedSession?.workflow_id || sessionStore.selectedSession?.session_id || 'default')
const retractBusy = new Set<string>()
const retractEnv = () => ({ store: browserDraftStorage(), owner: outboxOwner, now: () => Date.now(), busy: retractBusy })
const retractApis: RetractApis = {
  revokeQueued: (id, wf) => sessionStore.revokeQueuedFeedback(id, wf),
  revokeSession: id => sessionStore.revokeFeedback(id),
  getSession: id => sessionsApi.get(id),
  refreshSessions: () => void sessionStore.fetchSessions(),
}
const retractAdapterOf = (kind: RetractKind, targetId: string, workflowId: string) => retractAdapterFor(retractApis, kind, targetId, workflowId)

// 撤回之前本机看到的内容（撤回成功时以服务端给的为准；没拿到答复的会话回复靠它放回——服务端撤回后就清空了回复）
function capturedQueuedAppend(id: number) {
  const q = sessionStore.queuedFeedbacks.find(x => x.id === id)
  return { text: q?.response_text || '', presets: q?.user_messages || [], imageCount: q?.images?.length || 0 }
}
function capturedSessionReply(sessionId: string) {
  const pools: Array<FeedbackSession | null | undefined> = [
    ...sessionStore.currentWorkflowSessions,
    sessionStore.selectedSession,
    sessionStore.currentSession,
    ...sessionStore.sessions,
  ]
  // 简略列表里的同一轮可能没有正文：取正文最长的那份
  const best = pools
    .filter((s): s is FeedbackSession => !!s && s.session_id === sessionId)
    .sort((a, b) => (b.response_text?.length ?? 0) - (a.response_text?.length ?? 0))[0]
  return { text: best?.response_text || '', presets: best?.user_messages || [], imageCount: best?.images?.length || 0 }
}

// fromClick：这次结果是用户刚点撤回得到的（对账补上的结果提示不同；对账中「还没确认 / 放不回去」不重复弹提示，会一直自动重试）
function reportRetract(report: RetractReport, fromClick: boolean) {
  const { entry, outcome } = report
  if (outcome.status === 'busy') return
  // 「还没确认」与后面的结果提示是同一条撤回的前后两段：结果出来时先收起前一条，别让「还没确认」和「已确认」互相矛盾地同时挂着；
  // 同一条撤回连点也共用这个 id，不会叠出好几条一模一样的「还没确认」
  const pendingToastId = `retract-pending:${entry.kind}:${entry.targetId}`
  if (outcome.status !== 'pending') toast.dismiss(pendingToastId)
  if (outcome.status === 'restored') {
    const c = outcome.content
    const lost = entry.imageCount - c.images.length
    const lostNote = lost > 0 ? `有 ${lost} 张图片没能放回，请重新添加。` : ''
    if (outcome.viaReconcile) {
      toast.success('撤回已确认，内容已放回输入框', { description: '刚才连接中断，没能拿到撤回的结果；现在已经补上。' + lostNote, duration: 12_000 })
    } else if (entry.kind === 'queued') {
      const note = (c.replay ? '这一条之前已经撤回过（上一次撤回的响应没有收到），这次把内容拿了回来。' : '') + lostNote
      toast.success(retractedToast(c.agentNotified ?? c.delivered), note ? { description: note } : undefined)
    } else {
      toast.success('已撤回反馈，内容已还原至输入框', lostNote ? { description: lostNote } : undefined)
    }
  } else if (outcome.status === 'parked') {
    if (fromClick) {
      toast.warning('撤回已生效', { description: '输入区此刻不在这个会话上，内容已留在本机，回到这个会话时会放回输入框。', duration: 12_000 })
    }
  } else if (outcome.status === 'rejected') {
    toast.error(
      '撤回失败：' + outcome.reason,
      fromClick ? undefined : { description: '刚才连接中断，当时没拿到结果；现在查清了：这一条没有被撤回。', duration: 12_000 },
    )
  } else if (fromClick) {
    toast.warning('撤回结果还没确认', {
      id: pendingToastId,
      description:
        '网络或服务暂时连不上，这一条的内容已经记在本机。连接恢复后会自动确认：撤回成功的话内容会放回输入框，没成功会告诉你原因；也可以再点一次「撤回」立即重试。',
      duration: 15_000,
    })
  }
}

let retractTimer: ReturnType<typeof setTimeout> | null = null
let retractRunning = false
let retractDisposed = false
function scheduleRetractTimer(ms: number | null = nextRetractCheck(retractEnv(), { workflowId: dockWorkflowId.value })) {
  if (retractTimer) {
    clearTimeout(retractTimer)
    retractTimer = null
  }
  if (retractDisposed || ms === null) return
  retractTimer = setTimeout(() => void reconcilePendingRetracts(), ms + 100)
}
// 对账一轮：一次只跑一轮（轮内每一条另有在途保护）；force = 重连 / 恢复在线 / 页面重新可见这类「现在值得再试」的触发
async function reconcilePendingRetracts(force = false) {
  if (retractTimer) {
    clearTimeout(retractTimer)
    retractTimer = null
  }
  if (retractRunning || retractDisposed) return
  retractRunning = true
  let next: number | null | undefined
  try {
    const r = await reconcileRetracts(
      retractEnv(),
      e => retractAdapterOf(e.kind, e.targetId, e.workflowId),
      restoreIntoDock,
      { workflowId: dockWorkflowId.value, force },
    )
    r.reports.forEach(rep => reportRetract(rep, false))
    next = r.nextCheckIn
  } catch (err) {
    console.error('Pending retract reconcile failed', err)
  } finally {
    retractRunning = false
  }
  scheduleRetractTimer(next) // 出错时 next 是 undefined：按本机队列里的状态重排
}
const onRetractTrigger = () => {
  if (document.visibilityState !== 'hidden') void reconcilePendingRetracts(true)
}
onMounted(() => {
  void nextTick(() => reconcilePendingRetracts())
  window.addEventListener('online', onRetractTrigger)
  document.addEventListener('visibilitychange', onRetractTrigger)
})
// 切换工作流之后（输入区已经按新工作流绑定）、重新连上实时流之后各对一次
watch(dockWorkflowId, () => void nextTick(() => reconcilePendingRetracts()), { flush: 'post' })
watch(() => sessionStore.sseConnected, connected => {
  if (connected) void reconcilePendingRetracts(true)
})
onUnmounted(() => {
  retractDisposed = true
  if (retractTimer) clearTimeout(retractTimer)
  window.removeEventListener('online', onRetractTrigger)
  document.removeEventListener('visibilitychange', onRetractTrigger)
})
// 手机软键盘为「输入区之外的输入框」（确认卡里的文本框、搜索框……）弹起时，底部输入区让位、不跟着键盘上顶（#288；规则见 lib/imeGuard.ts）
// 诊断开关 ime（#290，临时）：桌面默认关 = 退回 #288 之前（不挂守卫；守卫本来就只在触屏上动作）；触屏设备默认开（#296，Q180 = a），?rm_diag=off 可整体关掉；崩溃排查完再改回无条件挂载
const { suspended: dockImeSuspended } = diag.on('ime') ? useImeFocusGuard() : { suspended: ref(false) }

// 当前工作流的全部会话记录（含异步模式下的进度通知），按时间升序（最早在上、最新在下）
const workflowTimeline = computed(() => {
  // 优先从按需加载并带二级缓存的 currentWorkflowSessions 获取完整正文与图片
  if (sessionStore.currentWorkflowSessions && sessionStore.currentWorkflowSessions.length > 0) {
    return [...sessionStore.currentWorkflowSessions].sort((a, b) => new Date(a.created_at).getTime() - new Date(b.created_at).getTime())
  }

  // 兜底：若尚未加载完成，回退到 sessions（元数据）提供基础结构
  let list = [...sessionStore.sessions]
  const currentSelected = sessionStore.selectedSession || sessionStore.currentSession
  if (currentSelected) {
    if (currentSelected.workflow_id) {
      const wId = currentSelected.workflow_id
      const filtered = list.filter(s => s.workflow_id === wId)
      if (filtered.length > 0) {
        list = filtered
      }
    } else {
      // 若没有 workflow_id，则按 session_id 过滤当前单一会话
      const filtered = list.filter(s => s.session_id === currentSelected.session_id)
      if (filtered.length > 0) {
        list = filtered
      }
    }
  }
  return list.sort((a, b) => new Date(a.created_at).getTime() - new Date(b.created_at).getTime())
})
// 整表还没到、本地也没有缓存（#186 Q117 a）：会话列表在这段时间只画骨架，不画简略列表里的几个壳。
// 先画壳、整表到达后版面一下长高数万像素再贴底，用户先看到一屏无关内容然后整页跳走（CLS 的主要来源）；
// 现在整表到达时列表才第一次有内容，走「首次载入」那条路径，在同一次刷新里贴好底。
// 取数失败 / 整表为空时冷加载计数归零，列表回到原来的回退（简略列表里的行或空状态）。
// 同一类「画了个误导性的中间状态」还有两处，也一并盖住：
//   · 深链（/?wf=…）还没处理完：此刻选中的只是占位工作流，马上会被目标取代——不画占位工作流的壳（否则先出别的工作流、再整页换掉）；
//   · 简略列表第一次取数还没结果：还不知道有没有会话，不画「暂无交互对话」（生产录像里它先占了约 0.7～1 秒）；取数失败也算有结果，回到空状态。
const timelineWaiting = computed(() => {
  if (sessionStore.currentWorkflowSessions.length > 0) return false
  if (deepLinkPending.value) return true
  const sel = sessionStore.selectedSession
  if (!sel) return !sessionStore.sessionsListSettled
  return sessionStore.isWorkflowColdLoading(sel.workflow_id || sel.session_id || '')
})
// 真实的轮次：轮次编号、微缩轴、「第 N 轮」都只认它
const conversationRounds = computed(() => (timelineWaiting.value ? [] : onlyRounds(workflowTimeline.value)))
// 进度通知（异步模式下 wait:false 发出的话）：穿插在轮次之间，不算轮次
const conversationNotices = computed(() => (timelineWaiting.value ? [] : workflowTimeline.value.filter(isNotice)))

async function handleSelectItem(item: UnifiedItem) {
  // 在任务清单 / 群聊里点了侧栏的会话：先回到会话页，等右侧的会话视图挂载好再选中、滚动。
  // 会话路由（#353 C1）：直接带着目标工作流回去（?wf=<键>）——先回 `/`、再选中的话，地址会先补写成「之前选中的那个」再改一次，历史里多出一条
  const fromOtherPage = isWorkView.value || isGroupView.value || isProjectsView.value
  if (fromOtherPage) {
    await router.push(item.type === 'feedback' ? homeLocation({}, item.workflow_id || item.id) : '/')
    await nextTick()
  }
  // 点的是不是另一个会话：从别的页面回来的、或原先选中的不是它（#402：决定要不要按阅读记忆还原位置，见 PreviewMessageList.arrive）
  const switched = fromOtherPage || activeItemType.value !== item.type || activeItemId.value !== item.id
  activeItemType.value = item.type
  activeItemId.value = item.id

  if (item.type === 'feedback') {
    const rawSess = item.raw as FeedbackSession
    // 从别的页面回来的，地址已经带着目标（地址驱动，不再写）；就在会话页里点的，是用户的选择（地址新增一条历史）
    sessionStore.selectSession(rawSess, fromOtherPage ? { source: 'route' } : undefined)
    const targetWId = item.workflow_id || item.id
    if (targetWId) {
      await sessionStore.loadWorkflowSessions(targetWId)
    }
    await nextTick()
    // 落点交给会话列表（#402）：
    //   · 切到了另一个会话：离开它时停在中间的还原到同一条内容的同一个位置，停在底部的仍贴底（列表在切换时已按阅读记忆安排好）；
    //     没读过它（或出现了没读过的新提问）才照老规则——待回复的 Workflow 去最新待确认会话卡片的开头（头部，便于第一时间阅读 AI 方案；
    //     瞬时到位，不再平滑飞过几万像素），已经回复的去会话流的最末尾（底部）；
    //   · 点的还是正在看的会话：老行为不变。
    messageListRef.value?.arrive({
      wf: targetWId,
      switched,
      pendingSessionId: item.status === 'pending' ? (rawSess?.session_id || item.id) : null,
    })
  } else if (item.type === 'task') {
    taskStore.fetchTaskDetail(item.id)
  }
}

// 手机顶条「待答复 N」：直达等得最久的那个会话（与侧栏里点它是同一条路径，从任务清单 / 群聊 / 项目页来也会先回会话页）
async function openPendingSession(s: FeedbackSession) {
  isMobileSidebarOpen.value = false
  await handleSelectItem({
    id: s.workflow_id || s.session_id,
    type: 'feedback',
    title: s.title || '',
    subtitle: s.workflow_id || s.project_directory,
    summary: s.summary || '',
    status: 'pending',
    created_at: s.created_at,
    updated_at: s.updated_at,
    project_directory: s.project_directory,
    workflow_id: s.workflow_id,
    raw: s,
  })
}

function handleOpenWork() {
  isMobileSidebarOpen.value = false
  if (isWorkView.value) return
  // 侧栏的「任务清单」：优先进入正在看的会话所属的项目；没有当前会话时由任务页自己挑一个项目
  const workflowId = (sessionStore.selectedSession || sessionStore.currentSession)?.workflow_id
  void router.push(workflowId ? { name: 'work', params: { workflowId } } : { name: 'work' })
}

// 任务详情里点了「关联会话」：回到会话页并定位到那一轮
async function openSessionFromWork(sessionId: string) {
  let target = sessionStore.sessions.find(s => s.session_id === sessionId) || null
  if (!target) {
    try {
      target = (await sessionsApi.get(sessionId)).session
    } catch {
      toast.info('找不到这个会话，它可能已被删除')
      return
    }
  }
  // 详情抽屉刚刚关闭：它在浏览器历史里压过一条哨兵记录，要等关闭时的回退走完再跳转，否则回退会把新页面又退回 /work
  await settleDialogHistory()
  const workflowId = target.workflow_id || target.session_id
  // 带着目标工作流回会话页（#353 C1：地址驱动的选中，不再补写别的、历史里不多一条）
  await router.push(homeLocation({}, workflowId))
  await nextTick()
  activeItemType.value = 'feedback'
  activeItemId.value = workflowId
  sessionStore.selectSession(target, { source: 'route' })
  await sessionStore.loadWorkflowSessions(workflowId)
  await nextTick()
  messageListRef.value?.scrollToSession(target.session_id)
}

// 任务详情弹窗（会话页版）：点「本轮任务」里的任务行、点正文里的 #N 都就地打开，不离开对话。
// 任务清单页自己挂着一份（WorkPage），两者绑定同一个任务 store 的选中项，所以切换视图时先关掉，免得两边各开一个。
const taskPreviewOpen = computed({
  get: () => !isWorkView.value && workStore.selectedId !== null,
  set: v => {
    if (!v) workStore.closeDetail()
  },
})
const taskPreviewNow = ref(Date.now())
// 弹窗是懒加载块：第一次要打开时才挂载（块此时才取）；挂上之后保持挂载，关闭动画与内部状态照旧。
const taskPreviewMounted = ref(taskPreviewOpen.value)
watch(taskPreviewOpen, open => {
  if (open) {
    taskPreviewNow.value = Date.now()
    taskPreviewMounted.value = true
  }
})
watch(isWorkView, () => workStore.closeDetail())

async function openSessionFromPreview(sessionId: string) {
  workStore.closeDetail()
  await openSessionFromWork(sessionId)
}

// 分支会话（#236）：页头的分支标签 / 分支面板要跳到另一个工作流（主会话或某个分支）。
// 取它在会话列表里最新的一条会话，走与「任务里点关联会话」同一条路径（回到会话页、选中、滚到那一轮）；
// 列表里还没有它（刚建立、列表没刷新）就如实告诉用户，不猜。
async function openWorkflow(workflowId: string) {
  isMobileSidebarOpen.value = false
  let latest: FeedbackSession | null = null
  for (const s of sessionStore.sessions) {
    if (s.workflow_id !== workflowId) continue
    if (!latest || Date.parse(s.created_at) > Date.parse(latest.created_at)) latest = s
  }
  if (!latest) {
    toast.info('这个会话还没出现在列表里，请稍后在侧栏里打开它')
    return
  }
  await openSessionFromWork(latest.session_id)
}

function handleOpenSettings() {
  if (window.innerWidth < 768) {
    router.push({ path: '/settings', query: { module: 'relay' } })
  } else {
    settingsStore.openSettings()
  }
}

function handleOpenArchive() {
  if (window.innerWidth < 768) {
    router.push('/archive')
  } else {
    isArchiveOpen.value = true
  }
}

async function handleSubmit(data: { text: string; presets: string[]; images: SessionImage[]; draft?: { text: string; presets: string[] } }) {
  // 关键防御：严格以用户当前在主视口选中的 selectedSession 为唯一真源，杜绝后台无关 pending 会话劫持！
  const targetSession = sessionStore.selectedSession || sessionStore.currentSession
  const targetWorkflowId = targetSession?.workflow_id || targetSession?.session_id || 'default'

  let finalMsg = data.text.trim()
  if (finalMsg === '' && data.presets.length > 0) {
    finalMsg = data.presets.join('；')
  }
  if (finalMsg === '' && data.images.length === 0) {
    finalMsg = '已确认'
  }

  // 三种去向（#345 之前三个分支各自「先清空输入框、再 await 请求」，请求一失败文字就没了，也没有任何提示）：
  // 1. 当前会话处于 pending 状态：正常提交回复；2. 已完成但 AI 尚未提取消费：合并追加回复；
  // 3. 当前无未消费交互：向工作流暂存追加指令（AI 下次发起交互直接秒回）。
  // 请求之前先过发送队列（原始输入落本机 → 清空输入框 → 请求；失败放回输入框，页面中途死亡下次打开时放回）。
  let send: (onAccepted: () => void) => Promise<unknown>
  let successText: () => string
  if (targetSession && targetSession.status === 'pending') {
    send = onAccepted => sessionStore.submitFeedback(targetSession.session_id, finalMsg, data.presets, data.images, { onAccepted })
    successText = () => '已提交反馈'
  } else if (targetSession && targetSession.status === 'completed' && !targetSession.consumed_by_ai) {
    send = onAccepted => sessionStore.submitFeedback(targetSession.session_id, finalMsg, data.presets, data.images, { onAccepted })
    successText = () => '已追加反馈 (已合并至待 AI 接收消息)'
  } else {
    const hostName = targetSession?.host_name || settingsStore.settings.hostName || ''
    const projectDir = targetSession?.project_directory || ''
    send = onAccepted => sessionStore.appendWorkflowFeedback(targetWorkflowId, finalMsg, data.presets, data.images, hostName, projectDir, { onAccepted })
    successText = () => appendedToast(sessionStore.inboxConfig)
  }

  // 放回输入框用的是用户的原始输入：data.text 里已经拼上了追加规则，放回去会让规则重复追加
  const raw = data.draft ?? { text: data.text, presets: data.presets }
  const outcome = await sendWithOutbox(
    outboxEnv(),
    { workflowId: targetWorkflowId, text: raw.text, presets: raw.presets, images: data.images },
    {
      beforeSend: () => inputDockRef.value?.resetForm(targetWorkflowId),
      send,
      restore: restoreIntoDock,
    },
  )
  if (outcome.status === 'failed') {
    const err = outcome.error as any
    toast.error('发送失败：' + (err?.response?.data?.error || err?.message || err), {
      description: outcome.restored
        ? '内容（含图片）已放回输入框，可以直接再发一次。若消息流里其实已经有这一条（连接中断但服务器收到了），清空输入框即可。'
        : '输入区已经不在这个会话上，内容已保存在本机，回到这个会话时会放回输入框。',
      duration: 15_000,
    })
    return
  }
  // 服务器已经收下，只是随后的本地补丁 / 校准出了错：这条已经送达，照常提示成功（错误留在控制台）
  if (outcome.status === 'accepted') console.error('Feedback accepted, but local refresh failed', outcome.error)
  toast.success(successText())

  nextTick(() => messageListRef.value?.scrollToBottom())
}

// 两种撤回都走「撤回待确认」流程（#382）：先把内容记在本机 → 发请求 → 确定成功就放回输入框；确定被拒就说原因；
// 没拿到确定答复（断网 / 超时 / 页面重连 / 5xx）不当失败，记着自动对账（上面的 reconcilePendingRetracts）。
async function handleRevokeSession(sessionId: string) {
  if (import.meta.env.DEV) perfMark('revoke:click')
  const workflowId = dockWorkflowId.value
  const report = await runRetract(
    retractEnv(),
    { kind: 'session', targetId: sessionId, workflowId, ...capturedSessionReply(sessionId) },
    retractAdapterOf('session', sessionId, workflowId),
    restoreIntoDock,
  )
  if (import.meta.env.DEV && report.outcome.status === 'restored') nextTick(() => perfMeasure('revoke:click→filled', 'revoke:click'))
  reportRetract(report, true)
  if (report.outcome.status === 'pending') scheduleRetractTimer()
}

async function handleRevokeQueued(queuedId: number) {
  const workflowId = dockWorkflowId.value
  const report = await runRetract(
    retractEnv(),
    { kind: 'queued', targetId: queuedId, workflowId, ...capturedQueuedAppend(queuedId) },
    retractAdapterOf('queued', String(queuedId), workflowId),
    restoreIntoDock,
  )
  reportRetract(report, true)
  if (report.outcome.status === 'pending') scheduleRetractTimer()
}

// 已过期、智能体始终没读到的追加「重新排队」（Q257 c）：复制成一条新的追加，原来那条保持已过期；成功后列表由收件箱事件刷新
async function handleRequeueQueued(queuedId: number) {
  try {
    const targetSession = sessionStore.selectedSession || sessionStore.currentSession
    const targetWorkflowId = targetSession?.workflow_id || ''
    await sessionStore.requeueQueuedFeedback(queuedId, targetWorkflowId)
    toast.success(requeuedToast())
  } catch (err: any) {
    toast.error('重新排队失败: ' + (err.response?.data?.error || err.message || err))
  }
}

function handleInputDockResize(delta: number) {
  messageListRef.value?.scrollByDelta(delta)
}

// 侧栏收起状态（#190）：用户手动切换过就以他的选择为准（存在 localStorage，键与旧版本相同）；没选过时，
// stdio 直驱在只有一个工作流（单窗口）的情况下默认收起，出现第二个工作流就自动展开，常驻服务一律展开。
// 自动状态只是算出来的、不落盘，否则它就会变成「手动选择」。
const sidebarPref = ref<SidebarPref>(parseSidebarPref(localStorage.getItem(SIDEBAR_PREF_KEY)))
const visibleWorkflowCount = computed(() =>
  countVisibleWorkflows(sessionStore.currentSession ? [...sessionStore.sessions, sessionStore.currentSession] : sessionStore.sessions),
)
const isSidebarCollapsed = computed<boolean>(() =>
  effectiveSidebarCollapsed({ runMode: authStore.runMode, pref: sidebarPref.value, workflowCount: visibleWorkflowCount.value }),
)

function updateSidebarCssVar() {
  if (typeof window === 'undefined') return
  let w = '0px'
  if (!isSidebarCollapsed.value && window.innerWidth >= 768) {
    w = window.innerWidth >= 1024 ? '20rem' : '16rem'
  }
  // 提示条按它避开左侧栏：写在提示条自己身上，不写到 <html>（整页重算样式，见 lib/toastAnchor.ts，#296）；值没变不会触发任何更新
  setToastAnchor({ sidebarWidth: w })
}

function toggleSidebarCollapse() {
  const next = !isSidebarCollapsed.value
  sidebarPref.value = next
  try {
    localStorage.setItem(SIDEBAR_PREF_KEY, String(next))
  } catch (_) {}
  updateSidebarCssVar()
}

watch(isSidebarCollapsed, () => {
  updateSidebarCssVar()
}, { immediate: true })

// 按工作流 id 监听而不是按会话对象监听：SSE 补丁、保活、轮询都会替换 selectedSession / currentSession 对象，
// 对象身份一变就重拉待发送队列，一次撤回曾因此多出 5 次无意义的请求（D-171 / P1）。
watch(() => sessionStore.selectedSession?.workflow_id || sessionStore.selectedSession?.session_id || '', (currentWId) => {
  if (currentWId) {
    sessionStore.fetchQueuedFeedbacks(currentWId)
    activeItemType.value = 'feedback'
    activeItemId.value = currentWId
  }
}, { immediate: true })

watch(() => sessionStore.currentSession?.workflow_id || sessionStore.currentSession?.session_id || '', (currentWId) => {
  // 仅在当前未选中任何会话时，跟随 currentSession 赋予默认 ID
  if (!sessionStore.selectedSession && currentWId) {
    sessionStore.fetchQueuedFeedbacks(currentWId)
    activeItemType.value = 'feedback'
    activeItemId.value = currentWId
  }
})

// 离线告警横条 3 秒防抖（消除短时 1~2s 微闪重连对界面的视觉干扰）
const showOfflineBanner = ref(false)
let offlineBannerTimer: number | null = null

watch(() => sessionStore.sseConnected, (connected) => {
  if (connected) {
    if (offlineBannerTimer) {
      window.clearTimeout(offlineBannerTimer)
      offlineBannerTimer = null
    }
    showOfflineBanner.value = false
  } else {
    if (!offlineBannerTimer) {
      offlineBannerTimer = window.setTimeout(() => {
        if (!sessionStore.sseConnected) {
          showOfflineBanner.value = true
        }
        offlineBannerTimer = null
      }, 3000)
    }
  }
}, { immediate: true })

onMounted(async () => {
  await Promise.all([
    // fresh:false：与布局 / 侧栏同一时刻的挂载取数合并成一次请求（#177）
    sessionStore.fetchCurrentSession({ fresh: false }),
    sessionStore.fetchSessions(undefined, { fresh: false }),
    taskStore.fetchTasks()
  ])
  if (sessionStore.selectedSession) {
    activeItemType.value = 'feedback'
    activeItemId.value = sessionStore.selectedSession.workflow_id || sessionStore.selectedSession.session_id
  } else if (sessionStore.currentSession) {
    activeItemType.value = 'feedback'
    activeItemId.value = sessionStore.currentSession.workflow_id || sessionStore.currentSession.session_id
  } else if (taskStore.tasks.length > 0) {
    activeItemType.value = 'task'
    activeItemId.value = taskStore.tasks[0].task_id
    taskStore.fetchTaskDetail(taskStore.tasks[0].task_id)
  }
  updateSidebarCssVar()
  window.addEventListener('resize', updateSidebarCssVar)
  nextTick(() => messageListRef.value?.scrollToBottom(false))
})

onUnmounted(() => {
  window.removeEventListener('resize', updateSidebarCssVar)
})
</script>

<template>
  <div class="h-full w-full h-[100dvh] flex bg-background text-foreground overflow-hidden">
    <!-- 1. Top-to-Bottom Piercing Left Sidebar -->
    <AppSidebar
      :active-item-id="activeItemId"
      :active-item-type="activeItemType"
      :mobile-open="isMobileSidebarOpen"
      :collapsed="isSidebarCollapsed"
      :work-active="isWorkView"
      :group-active="isGroupView || isProjectsView"
      @open-work="handleOpenWork"
      @select-item="(item) => {
        handleSelectItem(item)
        isMobileSidebarOpen = false
      }"
      @open-archive="handleOpenArchive"
      @close-mobile="isMobileSidebarOpen = false"
      @toggle-collapse="toggleSidebarCollapse"
    />

    <!-- Archive Modal Dialog -->
    <ArchiveDialog
      v-model:open="isArchiveOpen"
      @select-session="(s) => {
        if (isWorkView || isGroupView || isProjectsView) router.push('/')
        sessionStore.selectSession(s)
        activeItemType = 'feedback'
        activeItemId = s.workflow_id || s.session_id
      }"
    />

    <!-- 2. Right Main Workspace -->
    <main class="flex-1 min-w-0 h-full flex flex-col bg-background overflow-hidden relative">
      <!-- 离线告警全局横幅 (Demand 6: SSE 离线可见性指示与主动重连) -->
      <Transition
        enter-active-class="transition-all duration-200 ease-out"
        enter-from-class="-translate-y-full opacity-0"
        enter-to-class="translate-y-0 opacity-100"
        leave-active-class="transition-all duration-150 ease-in"
        leave-from-class="translate-y-0 opacity-100"
        leave-to-class="-translate-y-full opacity-0"
      >
        <div
          v-if="showOfflineBanner"
          class="bg-amber-500/15 border-b border-amber-500/30 text-amber-600 dark:text-amber-400 px-3 py-1.5 text-xs font-mono flex items-center justify-between shrink-0 z-50 select-none backdrop-blur-xs"
        >
          <div class="flex items-center gap-2 min-w-0">
            <WifiOff class="w-3.5 h-3.5 shrink-0 animate-pulse text-amber-500" />
            <span class="truncate">
              {{ sessionStore.isReconnecting ? '实时流已断开，正在尝试自动重连...' : '实时事件流已离线，数据可能不是最新' }}
            </span>
          </div>
          <button
            type="button"
            class="px-2 py-0.5 rounded border border-amber-500/40 hover:bg-amber-500/20 text-amber-700 dark:text-amber-300 transition-colors flex items-center gap-1 cursor-pointer shrink-0"
            @click="sessionStore.manualReconnect()"
          >
            <RefreshCw class="w-3 h-3" :class="sessionStore.isReconnecting ? 'animate-spin' : ''" />
            <span>立即重连</span>
          </button>
        </div>
      </Transition>

      <!-- 手机：别处有会话在等你答复时的顶条（点一下直达等得最久的那个；PC 侧栏常驻，不需要） -->
      <PendingTopBar @open="openPendingSession" />

      <!-- ========================================== -->
      <!-- VIEW W: 任务清单（独立于会话的工作清单）    -->
      <!-- ========================================== -->
      <WorkPage
        v-if="isWorkView"
        :sidebar-collapsed="isSidebarCollapsed"
        @open-mobile-sidebar="isMobileSidebarOpen = true"
        @expand-sidebar="toggleSidebarCollapse"
        @open-session="openSessionFromWork"
      />

      <GroupPage
        v-else-if="isGroupView"
        :sidebar-collapsed="isSidebarCollapsed"
        @open-mobile-sidebar="isMobileSidebarOpen = true"
        @expand-sidebar="toggleSidebarCollapse"
      />

      <ProjectsPage
        v-else-if="isProjectsView"
        :sidebar-collapsed="isSidebarCollapsed"
        @open-mobile-sidebar="isMobileSidebarOpen = true"
        @expand-sidebar="toggleSidebarCollapse"
        @open-workflow="openWorkflow"
      />

      <DocsPage
        v-else-if="isDocsView"
        :sidebar-collapsed="isSidebarCollapsed"
        @open-mobile-sidebar="isMobileSidebarOpen = true"
        @expand-sidebar="toggleSidebarCollapse"
      />

      <!-- ========================================== -->
      <!-- VIEW A: FEEDBACK INTERACTION CONVERSATION  -->
      <!-- ========================================== -->
      <template v-else-if="activeItemType === 'feedback'">
        <!-- Top Workspace Header -->
        <SessionHeader
          :sidebar-collapsed="isSidebarCollapsed"
          @open-mobile-sidebar="isMobileSidebarOpen = true"
          @expand-sidebar="toggleSidebarCollapse"
          @jump-session="messageListRef?.scrollToSession($event)"
          @open-workflow="openWorkflow"
          @open-session="openSessionFromWork"
        />

        <!-- 项目任务总览：一行，点一下进入任务清单；这个项目没有任务时不出现 -->
        <WorkflowTaskStrip />

        <!-- 恢复胶囊该更新了（#348）：仅当这个会话的有效配置打开了「会话页黄条」且服务端判定到点才出现；默认配置零请求 -->
        <CapsuleReminderBar :workflow-id="feedWorkflowId" />

        <!--
          搜索消息入口：一行小字，不占地方（手机宽度改放进输入区上方的芯片条，见 FeedbackInputDock）。
          行本身从第一帧起就占着位置（#186 C1）：以前整行等选中了会话才出现，把下面的会话列表整体往下推 21 px（生产实测 CLS 0.1～0.2）；
          入口按钮仍然等有了工作流才出现。
        -->
        <div v-if="!isPhone" class="flex min-h-[21px] justify-end gap-3 px-3 pt-1">
          <MessageSearchLink v-if="feedWorkflowId" />
        </div>

        <!-- Middle Scrollable Conversation Feed -->
        <PreviewMessageList
          ref="messageListRef"
          data-testid="preview-view"
          :conversation-rounds="conversationRounds"
          :notices="conversationNotices"
          :loading="timelineWaiting"
          :has-draft-images="hasDraftImages"
          @scroll-state-change="(scrolled) => isChatScrolledUp = scrolled"
          @revoke-session="handleRevokeSession"
          @revoke-queued="handleRevokeQueued"
          @requeue-queued="handleRequeueQueued"
        />

        <!-- Bottom Feedback Submission Dock (常驻底部面板) -->
        <FeedbackInputDock
          ref="inputDockRef"
          :class="{ 'dock-ime-suspended': dockImeSuspended }"
          :is-scrolled-up="isChatScrolledUp"
          :workflow-id="dockWorkflowId"
          @submit="handleSubmit"
          @scroll-to-bottom="messageListRef?.scrollToBottom()"
          @open-settings="handleOpenSettings"
          @resize-delta="handleInputDockResize"
        />

        <!-- 任务详情弹窗：会话里点任务行 / 正文里的 #N 就地打开（桌面是弹窗，手机是抽屉） -->
        <WorkItemDetail
          v-if="taskPreviewMounted"
          v-model:open="taskPreviewOpen"
          :sessions="sessionStore.sessions"
          :now="taskPreviewNow"
          :allow-add-child="false"
          @open-session="openSessionFromPreview"
          @open-item="workStore.openDetail"
        />
      </template>

      <!-- ========================================== -->
      <!-- VIEW B: AUTOMATION TASK ORCHESTRATION      -->
      <!-- ========================================== -->
      <template v-else-if="activeItemType === 'task'">
        <TaskWorkspace
          :active-item-id="activeItemId"
          :sidebar-collapsed="isSidebarCollapsed"
          @open-mobile-sidebar="isMobileSidebarOpen = true"
          @expand-sidebar="toggleSidebarCollapse"
        />
      </template>
    </main>

    <!-- 聊天里点开 Artifact / 文档引用后的右侧预览（手机上盖满屏幕） -->
    <ArtifactPreviewPane />
  </div>
</template>
