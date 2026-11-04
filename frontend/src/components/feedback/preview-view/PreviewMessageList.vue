<script setup lang="ts">
import { ref, computed, watch, nextTick, onMounted, onBeforeUnmount } from 'vue'
import dayjs from 'dayjs'
import type { FeedbackSession } from '../../../api/types'
import type { ChatMessage } from '../../../api/conversations'
import { useSessionStore } from '../../../stores/session'
import { useSettingsStore } from '../../../stores/settings'
import PreviewTimelineRail from './PreviewTimelineRail.vue'
import {
  BellRing,
  Inbox,
  Sparkles,
  AlertCircle,
  GitCompareArrows
} from 'lucide-vue-next'
import { keyNoticeBarText, keyNoticeEntryKey, unackedKeyNotices } from '../../../lib/keyNotice'
import CapsuleMarker from '../CapsuleMarker.vue'
import SessionTasks from '../SessionTasks.vue'
import { useWorkflowCheckpoints } from '../../../composables/useWorkflowCheckpoints'
import {
  computeDividers,
  gitLogRangeCommand,
  shortHash
} from '../../../lib/anchor'
import { useCoarseNow } from '../../../composables/useCoarseNow'
import { useImageLoader } from '../../../composables/useImageLoader'
import { sessionStatusBadge } from '../../../lib/messageCard'
import { getImageUrl } from '../../../lib/sessionImages'
import { useConfirmStore } from '../../../stores/confirms'
import { confirmRef } from '../../../lib/confirms'
import { usePreviewSearch } from '../../../composables/usePreviewSearch'
import { findEntryBlock, nearestRoundBefore, resolveHit, roundIdOfGap, windowToShow } from '../../../lib/previewSearch'
import { usePreviewUnread } from '../../../composables/usePreviewUnread'
import { offsetInContainer, useScrollSettle } from '../../../composables/useScrollSettle'
import { holdBoundaryKeys } from '../../../lib/scrollSettle'
import { bottomGap, isPinnedAtBottom, repinTarget, wasPinnedBeforeResize, type SizeSnapshot } from '../../../lib/stickBottom'
import { newDynamicsText, newSinceAway, renderedAgentMs, unreadDividerKey, unreadItems, unseenNewCount } from '../../../lib/previewUnread'
import { buildTaskUpdateCards } from '../../../lib/asyncMode'
import {
  TIMELINE_TAIL_KEY,
  blockHoldsConfirm,
  branchEntries,
  confirmEntries,
  groupBlocks,
  stackKeysHoldingConfirm,
  needsAnswer,
  placeTimeline,
  reuseEntries,
  inRoundKey,
  type TimelineBlock,
  type TimelineEntry,
} from '../../../lib/timeline'
import {
  jumpScrollTop,
  railDomAttrs,
  railMetaOfBlock,
  railMetaOfReply,
  railMetaOfRound,
  type RailItem,
} from '../../../lib/timelineRail'
import { daySeparators, type DayItem } from '../../../lib/daySeparators'
import { stableComputed } from '../../../lib/stable'
import { liveNoticeKeys, noticeCvClass } from '../../../lib/noticeCv'
import {
  TAIL_CHAIN_BATCHES,
  TAIL_EXPLICIT_MUTE_MS,
  TAIL_FILL_FALLBACK_MS,
  TAIL_FILL_IDLE_TIMEOUT_MS,
  blockFirstEntryKey,
  effectiveTailStart,
  initialTailStart,
  nextTailStart,
  resolvePinnedIndex,
  revealTailStart,
  shouldFillNow,
  tailFillNeed,
  tailHoldMode,
  tailJumpDetail,
  type TailHoldMode,
  type TailPinHow,
  type TailWhy,
} from '../../../lib/tailWindow'
import { diag } from '../../../lib/pageDiag'
import {
  FOLLOW_RECHECK_DELAY_MS,
  FOLLOW_RECHECK_FRAMES,
  USER_SCROLL_GRACE_MS,
  isEditableTarget,
  isInputPending,
  isStaleFrame,
  isUpwardKey,
  isUpwardTouchMove,
  isUpwardWheel,
  mayFollow,
  userHolding,
} from '../../../lib/followBottom'
import { useWorkItemStore } from '../../../stores/workItems'
import { useBranchStore } from '../../../stores/branches'
import CardStack from '../CardStack.vue'
import TimelineCardEntry from '../TimelineCardEntry.vue'
import PreviewBranchCard from './PreviewBranchCard.vue'
import PreviewConfirmCard from './PreviewConfirmCard.vue'
import PreviewDateSeparator from './PreviewDateSeparator.vue'
import PreviewInboxCard from './PreviewInboxCard.vue'
import PreviewNoticeCard from './PreviewNoticeCard.vue'
import PreviewReplyCard from './PreviewReplyCard.vue'
import PreviewReportCard from './PreviewReportCard.vue'
import PreviewSearchPanel from './PreviewSearchPanel.vue'
import PreviewUnreadDivider from './PreviewUnreadDivider.vue'
import { replySentAt } from '../../../lib/sessionTimer'
import { createReusableTemplate } from '@vueuse/core'
import { toast, toastDestructive } from '@/components/ui/sonner'

async function copyText(text: string, label: string) {
  if (!text) return
  try {
    await navigator.clipboard.writeText(text)
    toast.success(`已复制 ${label}`, {
      description: text,
      duration: 1800
    })
  } catch (_) {
    const input = document.createElement('textarea')
    input.value = text
    document.body.appendChild(input)
    input.select()
    document.execCommand('copy')
    document.body.removeChild(input)
    toast.success(`已复制 ${label}`, {
      description: text,
      duration: 1800
    })
  }
}

// PreviewMessageList.vue —— 会话列表（#120 起叫「预览视图」，#165 起是默认，#166 删掉原先的经典列表后是唯一的一套）。
// 会话页（FeedbackView）与托管自驾任务的「会话」标签（TaskWorkspace）都用它。
const props = defineProps<{
  /** 真实的轮次（不含异步模式下的进度通知）；轮次编号、微缩轴都只认它。 */
  conversationRounds: FeedbackSession[]
  /** 异步模式下智能体发的进度通知（不阻塞、没有回复框），按时间穿插在轮次之间。 */
  notices?: FeedbackSession[]
  /** 整表还没到、本地也没有缓存（#186 Q117 a）：只画骨架，整表到达后第一次有内容时一次画出最近一段并贴好底。 */
  loading?: boolean
  hasDraftImages?: boolean
}>()

const emit = defineEmits<{
  (e: 'scroll-state-change', isScrolledUp: boolean): void
  (e: 'revoke-session', sessionId: string): void
  (e: 'revoke-queued', queuedId: number): void
  (e: 'delete-session', sessionId: string): void
}>()

const sessionStore = useSessionStore()
const imageLoader = useImageLoader()

const confirmDeleteSessionId = ref<string | null>(null)
let confirmDeleteTimer: number | null = null
let deletedSessionSnapshot: FeedbackSession | null = null

async function handleDeleteSession(session: FeedbackSession) {
  const sessionId = session.session_id
  // 第一击：进入激活确认状态（3.5 秒倒计时自动还原）
  if (confirmDeleteSessionId.value !== sessionId) {
    confirmDeleteSessionId.value = sessionId
    if (confirmDeleteTimer) window.clearTimeout(confirmDeleteTimer)
    confirmDeleteTimer = window.setTimeout(() => {
      if (confirmDeleteSessionId.value === sessionId) {
        confirmDeleteSessionId.value = null
      }
    }, 3500)
    return
  }

  // 第二击：确认执行删除
  if (confirmDeleteTimer) {
    window.clearTimeout(confirmDeleteTimer)
    confirmDeleteTimer = null
  }
  confirmDeleteSessionId.value = null

  // 保存可逆快照备份（Demand 5: 高风险操作通知提供撤销操作，保留 7000ms）
  deletedSessionSnapshot = { ...session }
  const turnNum = getSessionTurnNumber(session)

  try {
    await sessionStore.deleteSession(sessionId)
    toastDestructive(`已删除第 ${turnNum} 轮会话`, () => restoreDeletedSession())
  } catch (e: any) {
    toast.error('删除会话失败: ' + (e?.response?.data?.error || e?.message || e))
  }
}

async function restoreDeletedSession() {
  if (!deletedSessionSnapshot) return
  const snapshot = deletedSessionSnapshot
  deletedSessionSnapshot = null
  try {
    await sessionStore.restoreSession(snapshot)
    toast.success('已成功恢复该轮会话')
  } catch (e: any) {
    toast.error('恢复会话失败: ' + (e?.response?.data?.error || e?.message || e))
  }
}

// 自动将当前会话流中的图片按从上到下、组内从左到右的阅读顺序加入串行下载队列
watch(() => props.conversationRounds, (rounds) => {
  if (!rounds || rounds.length === 0) return
  for (const r of rounds) {
    if (r.images && r.images.length > 0) {
      for (const img of r.images) {
        const url = getImageUrl(img)
        if (url && !url.startsWith('data:')) {
          imageLoader.enqueue(url)
        }
      }
    }
  }
}, { immediate: true, deep: true })

// 追加信息里已确认 / 已过期的条目服务端不再内联 base64，只给按需取图的直链：
// 和会话图片一样加入串行下载队列（带鉴权取图），否则 <img> 会不带令牌直接请求直链而 401，缩略图就「消失」了。
watch(() => sessionStore.queuedFeedbacks, (items) => {
  for (const q of items ?? []) {
    for (const img of q.images ?? []) {
      const url = getImageUrl(img)
      if (url && !url.startsWith('data:')) {
        imageLoader.enqueue(url)
      }
    }
  }
}, { immediate: true, deep: true })

const settingsStore = useSettingsStore()

function formatSessionProjectDirectory(session: FeedbackSession): string {
  if (!session.project_directory) return ''
  const host = session.host_name || settingsStore.settings.hostName
  if (host && host.trim()) {
    return `${host.trim()}:${session.project_directory}`
  }
  return session.project_directory
}

const chatScrollContainer = ref<HTMLElement | null>(null)
const highlightedSessionId = ref<string | null>(null)
let highlightTimer: any = null
// 右侧轨点击跳转后给目标条目闪一下外框（data-rail-flash，样式见文件末尾）
let railFlashTimer: ReturnType<typeof setTimeout> | null = null
const isScrolledUp = ref(false)

// 历史多轮对话无感向上滚动分页加载
// 首批只渲染最新 4 轮（#186 C2b-1；10 → 4）：打开会话时用户看的是最底下的一两轮 / 末尾的通知，更早的在更往上的地方，
// 滚到离顶 250px 以内时再一批一批载入（BATCH_LOAD_ROUNDS，锚点钉住、无感承接）。不是隐藏：向上滚、右侧轨、搜索、跳转都照样到得了。
// 生产形状夹具上成对对照的数据见 .cursor/planning/2026-10-23-186-C-open-phase-plan.md §10。
const INITIAL_VISIBLE_ROUNDS = 4
const BATCH_LOAD_ROUNDS = 10
const visibleRoundsCount = ref(INITIAL_VISIBLE_ROUNDS)
const isLoadingEarlier = ref(false)
const topSentinelRef = ref<HTMLElement | null>(null)
let topObserver: IntersectionObserver | null = null
// 浮动条「收到 N 条新动态」的数字（#254）：您从底部往上滚的那一刻起，新到的 Agent 消息（汇报 / 进度通知 / 任务进展 / 提问与计划卡）里，
// 还在视口下方、没看到的条数。滚到看见一条就少一条；滚回底部 / 点浮动条 / 切换工作流清零。口径与重算见 awayCursor / recountNewBelow。
const unreadNewMessagesCount = ref(0)
const currentWorkflowId = ref<string | null>(null)
const knownSessionIds = ref<Set<string>>(new Set())

const displayedConversationRounds = computed(() => {
  const total = props.conversationRounds.length
  if (total <= visibleRoundsCount.value) {
    return props.conversationRounds
  }
  return props.conversationRounds.slice(total - visibleRoundsCount.value)
})

const hasMoreEarlierRounds = computed(() => {
  return props.conversationRounds.length > visibleRoundsCount.value
})

// 离屏跳过渲染（#158）：最近 LIVE_TAIL_ROUNDS 轮保持完整渲染——用户停留最多的位置，贴底、新消息、回到底部都要精确的几何；
// 更早的轮次（pv-cv）套 content-visibility:auto：离开视口的轮次不参与样式 / 布局 / 绘制 / 命中测试。
// 度量（bench-preview.mjs，150 轮 / 约 4.45 万个元素的长会话）：滚动的主线程开销再降约 40%（连同右侧轨拆分、惰性菜单共降约 58%）；
// 窗口缩放 / 字体加载这类整页重排在桌面上只是被推迟（右侧轨下一次量位置时会强制把跳过的内容补算一遍），手机上轨是隐藏的才是真省。
// 代价：没渲染过的轮次高度是预估值（占位 900px，靠近视口渲染后才变成真实高度），平滑滚动的终点（settle）、向上载入后的锚点（hold）都要校准。
// 轮次数不超过 LIVE_TAIL_ROUNDS 时一个轮次都不套，行为与以前完全一样。
const LIVE_TAIL_ROUNDS = 20
/** 下标小于它的轮次（displayedConversationRounds 里更早的那些）套 pv-cv。 */
const cvCutoff = computed(() => displayedConversationRounds.value.length - LIVE_TAIL_ROUNDS)
// 紧挨着锚点的几轮豁免 pv-cv：向上载入一批时，这批最下面、紧挨着原来第一轮的几轮从插入那一刻起就是真实高度（见 lib/scrollSettle.ts 的 holdBoundaryKeys）。
// 只记最近一次载入的那几轮；下一次载入时它们已经在视口下方很远，重新套上 pv-cv 不影响视口里的位置。
const boundaryRounds = ref<Set<string>>(new Set())

// 滚动位置校准（#158）：套了 pv-cv 的轮次高度在进视口之前是预估值（进了视口才变成真实高度），
//   · settle：平滑滚动起跑时算死的终点会偏，落地后量一次补回来；
//   · hold：向上载入更早的轮次后把原来的第一轮钉在视口里的原位（占位高度会在之后几帧变成真实高度，光靠载入前后的 scrollHeight 之差补偿会偏）；
//     紧挨着锚点的几轮豁免 pv-cv（boundaryRounds），否则它们是占位、晚一帧才变高，浏览器的滚动锚定补不全（真实长会话与放慢 CPU 的实测都复现过）。
const { settle: settleScroll, hold: holdAnchor, isActive: scrollJobActive } = useScrollSettle()
// 末尾渐进渲染补齐时钉锚点用另一个实例（#169 第三期）：同一个实例里「新的取消旧的」，共用会让补齐打断一次正在进行的平滑滚动校准（反过来也一样）
const { hold: holdTailAnchor, cancel: cancelTailHold, isActive: tailJobActive } = useScrollSettle()

// 贴底补强（#222 / #833，纯逻辑见 lib/stickBottom.ts）：停在底部时，内容或容器大小的晚到变化（引用链接晚装饰、图片 / 字体晚加载、
// 占位高度换成真实高度、窗口或输入区高度变化）会让 scrollHeight 变了而 scrollTop 没变，最后一条滑出底部；
// 原来只有「条目变了 / 新的追加 / 新一轮 / 切换工作流」才重新贴底。这里用 ResizeObserver 观察滚动容器与内容列，
// 在绘制之前把它贴回去。只认「最近一次滚动之后仍紧贴底部」，用户向上翻过（超出 4px 容差）就不管；
// settle / hold 正在跑时让位（它们自己在管 scrollTop）。
let pinnedAtBottom = false
let pinObserver: ResizeObserver | null = null
let lastSize: SizeSnapshot | null = null
// 迟到的帧里让掉的那次 repinIfPinned 当时的判定「变化之前是否贴底」，下一帧补跑时沿用：浏览器在那次布局里可能已经自己调过 scrollTop
// （窗口变宽、内容变矮时的夹紧，或滚动锚定），它的 scroll 事件排到下一帧才派发，handleScroll 会拿调过的位置把 pinnedAtBottom 置假，
// 而 lastSize 还停在变化之前的大小，「上一次的大小 + 现在的 scrollTop」也推算不对——不沿用就再也贴不回去（preview-stick-bottom「回到桌面宽度」）。
// 用户真的向上滚的意图（滚轮 / 触摸 / 上翻键）在下一帧的输入事件里已经派发，由补跑里的 userHolding 拦住，不会因此被拽回去。
let deferredPinned = false
const columnRef = ref<HTMLElement | null>(null)

function repinIfPinned(afterSkip = false) {
  const el = chatScrollContainer.value
  if (!el) return
  // 迟到的帧（主线程刚被长任务占过）里不做决定，晚一帧再来（理由见 lib/followBottom.ts 的 isStaleFrame）：
  // 这里直接 return，lastSize 不动，并把「变化之前是否贴底」记下来（deferredPinned）；连着两帧都迟到就不再让（afterSkip），免得持续卡顿时永远贴不上。
  if (!afterSkip && currentFrameStale()) {
    deferredPinned = deferredPinned || pinnedAtBottom || wasPinnedBeforeResize(lastSize, el.scrollTop)
    retryRepinNextFrame()
    return
  }
  const now = { scrollHeight: el.scrollHeight, scrollTop: el.scrollTop, clientHeight: el.clientHeight }
  // 变化之前贴着底部吗：滚动事件记下的标记，或「上一次的大小 + 现在的 scrollTop」推算（标记会因初次渲染中途的滚动事件而过期），
  // 或上一次让位那一刻记下的判定（见 deferredPinned）
  const wasPinned = pinnedAtBottom || wasPinnedBeforeResize(lastSize, now.scrollTop) || (afterSkip && deferredPinned)
  deferredPinned = false
  lastSize = { scrollHeight: now.scrollHeight, clientHeight: now.clientHeight }
  if (scrollJobActive() || tailJobActive()) return
  // 用户刚表达过「向上看」（滚轮事件已处理、scroll 事件还没到）也让位：这一刻 pinnedAtBottom 还是旧的；让位期过后再看一次
  if (userHolding(lastUpIntentAt, performance.now())) {
    scheduleFollowAfterHold()
    return
  }
  const target = repinTarget(now, wasPinned)
  if (target !== null) {
    el.scrollTop = target
    pinnedAtBottom = true
  }
}

// ---- 跟随新内容贴底 + 用户让位（#186 C1，判定在 lib/followBottom.ts）----
// 所有「内容变了、用户本来停在底部」的地方（新追加 / 新通知 / 新一轮）走 followBottom：至多写一次 scrollTop，已经在底部就一个字不写，
// 复核也只在离底部还有距离时才写。用户一表达「向上看」（滚轮 / 手指下拖 / 上翻键）就让位，不等晚到的 scroll 事件；
// 「滚到某一轮」的校准（settle）正在跑时同样让位。显式的「到底部」（scrollToBottom：回到底部按钮 / 发送消息 / 打开会话）不受限制。
// 与 repinIfPinned 不同，这里不为「钉末尾锚点」（tailJobActive）让位：repinIfPinned 是大小变化的补强，错过一次下一次还会来；
// 而 followBottom 的调用点是「内容真的变了」的一次性事件，补齐期间新到的内容若没人贴底，补齐结束后也没有谁再触发。
// 两者同写 scrollTop 时，钉锚点自己会把「scrollTop 被动过而版面高度没变」认作用户接手而放手（useScrollSettle.hold），不会反复抢。
let lastUpIntentAt: number | null = null
let followRaf = 0
let followFrames = 0
let followCheckInput = false
let followStaleSkipped = false
let repinRetryRaf = 0
let holdFollowTimer: ReturnType<typeof setTimeout> | null = null
let followTimer: ReturnType<typeof setTimeout> | null = null
let touchY: number | null = null

function markUpIntent() {
  lastUpIntentAt = performance.now()
}
/**
 * 页面自己发起的跳转（搜索命中 / 点名确认卡 / 右侧轨 / 滚到某一轮 / 恢复胶囊）等同于「用户要看别处」（#186 C2a 的回归里抓到）：
 *  ① 贴底的所有路径（跟随复核、大小变化补强）让位 USER_SCROLL_GRACE_MS；
 *  ② 作废「贴着底部」的旧标记。跳转的第一步常常是把窗口撑开：更早的轮次插在视口上方，scrollHeight 变大而 scrollTop 没动、也没有 scroll 事件，
 *     pinnedAtBottom / isScrolledUp 还停在「在底部」；紧接着摞展开 / 卡片挂载引起的第一次大小变化会被补强当成「底部的内容变了」，
 *     把页面拽回底部，盖掉刚起跑的平滑滚动（preview-search「命中已答复的提问」：卡亮了边框，页面却停在最底部）。
 * 跳转没有真的动页面（目标本来就在视口里）时，标记会在下一次滚动事件或下一次贴底请求里恢复，不会从此不再跟随。
 */
function beginJump() {
  markUpIntent()
  pinnedAtBottom = false
  deferredPinned = false
}
function onWheelIntent(e: WheelEvent) {
  if (isUpwardWheel(e.deltaY)) markUpIntent()
}
function onTouchStartIntent(e: TouchEvent) {
  touchY = e.touches[0]?.clientY ?? null
}
function onTouchMoveIntent(e: TouchEvent) {
  const y = e.touches[0]?.clientY
  if (y === undefined) return
  if (touchY !== null && isUpwardTouchMove(touchY, y)) markUpIntent()
  touchY = y
}
function onKeyIntent(e: KeyboardEvent) {
  if (isUpwardKey(e) && !isEditableTarget(e.target as HTMLElement | null)) markUpIntent()
}

/** 现在能不能跟随贴底。checkInput：只在一次请求的第一次尝试上查「有没有排着队的输入」（复核帧上鼠标一直在动会让它永远贴不上）。 */
function followGateOpen(checkInput: boolean): boolean {
  return mayFollow({
    scrolledUp: isScrolledUp.value,
    holding: userHolding(lastUpIntentAt, performance.now()),
    inputPending: checkInput && isInputPending(),
    settling: scrollJobActive(),
  })
}

/** 现在是不是迟到的帧（只在动画帧 / ResizeObserver 回调里问才有意义，见 lib/followBottom.ts 的 isStaleFrame）。 */
function currentFrameStale(frameTime?: number): boolean {
  const t = frameTime ?? document.timeline.currentTime
  return isStaleFrame(typeof t === 'number' ? t : null, performance.now())
}

/**
 * 因为用户刚表达「向上看」而让掉的贴底：让位期过完再看一次，免得让位把「该跟随」变成永远不跟随。
 * 用户真的往上滚了，scroll 事件会把 pinnedAtBottom 置假，这里就不动；没滚成（内容比视口矮、已在顶端、只是手搭在滚轮上），
 * pinnedAtBottom 仍是真，补上这次被让掉的跟随（走 followBottom：动画帧里、仍受所有让位条件约束）。期间又有新的向上意图就接着等。
 */
function scheduleFollowAfterHold() {
  if (holdFollowTimer || lastUpIntentAt === null) return
  const wait = Math.max(0, USER_SCROLL_GRACE_MS - (performance.now() - lastUpIntentAt)) + 30
  holdFollowTimer = setTimeout(() => {
    holdFollowTimer = null
    if (userHolding(lastUpIntentAt, performance.now())) scheduleFollowAfterHold()
    else if (pinnedAtBottom) followBottom()
  }, wait)
}

/** 在迟到的帧里让掉的 repinIfPinned：下一帧补一次（合并，只排一次；补的那次不再让）。 */
function retryRepinNextFrame() {
  if (repinRetryRaf) return
  repinRetryRaf = requestAnimationFrame(() => {
    repinRetryRaf = 0
    repinIfPinned(true)
  })
}

/** 贴底写一次：离底部还有距离才写，返回是否写了。 */
function pinOnce(): boolean {
  const el = chatScrollContainer.value
  if (!el) return false
  const target = repinTarget({ scrollHeight: el.scrollHeight, scrollTop: el.scrollTop, clientHeight: el.clientHeight }, true)
  if (target !== null) el.scrollTop = target
  pinnedAtBottom = true
  return target !== null
}

/**
 * 接下来的 frames 帧里，每帧在动画帧回调里复核一次（抵抗异步 DOM 展开导致的高度时滞，D-142）；多次请求合并成同一条复核链，每帧只做一次。
 * checkInput：这一次请求的第一帧要不要查「有没有排着队的输入」（followBottom 的第一次尝试要查；显式贴底之后的复核不查）。
 */
function armFollowRecheck(frames: number, checkInput = false) {
  followFrames = Math.max(followFrames, frames)
  if (checkInput) followCheckInput = true
  if (followRaf) return
  const step = (frameTime: number) => {
    followRaf = 0
    if (followFrames <= 0) return
    // 迟到的帧不做决定、让一帧（不占复核次数）：它带的是长任务开始之前的帧时间，排在后面的滚轮还没派发，scrollTop 也还没同步用户已经滚过的位移；
    // 每条复核链最多让一帧，持续卡顿时下一帧照做。
    if (!followStaleSkipped && currentFrameStale(frameTime)) {
      followStaleSkipped = true
      followRaf = requestAnimationFrame(step)
      return
    }
    followFrames--
    const check = followCheckInput
    followCheckInput = false
    if (followGateOpen(check)) pinOnce()
    else if (userHolding(lastUpIntentAt, performance.now())) scheduleFollowAfterHold()
    if (followFrames > 0) followRaf = requestAnimationFrame(step)
    else followStaleSkipped = false
  }
  followRaf = requestAnimationFrame(step)
}

function cancelFollow() {
  if (followRaf) {
    cancelAnimationFrame(followRaf)
    followRaf = 0
  }
  if (repinRetryRaf) {
    cancelAnimationFrame(repinRetryRaf)
    repinRetryRaf = 0
  }
  if (followTimer) {
    clearTimeout(followTimer)
    followTimer = null
  }
  if (holdFollowTimer) {
    clearTimeout(holdFollowTimer)
    holdFollowTimer = null
  }
  followFrames = 0
  followCheckInput = false
  followStaleSkipped = false
  deferredPinned = false
}

/**
 * 内容变了、用户本来停在底部：跟着贴底。
 * 第一次尝试也放进下一帧的动画帧回调里，不在内容变化的当下（微任务里）同步写：滚轮 / 触摸这类连续输入是在一帧的开头、
 * 动画帧回调之前派发给页面的，主线程被占着时它们一直排着队；同步写会抢在它们之前，把用户刚滚到的位置盖掉
 * （scroll-yield 套件实测：主线程忙时用户上滚 300px、同时来了新一轮，同步贴底先于滚轮监听跑，isInputPending 也报 false）。
 * 动画帧回调仍在这一帧绘制之前，新内容不会先露出来一帧再被贴底。
 * 主线程刚被长任务占过的「迟到的帧」连这个也不信（armFollowRecheck 里让一帧，见 lib/followBottom.ts 的 isStaleFrame）。
 */
function followBottom() {
  armFollowRecheck(FOLLOW_RECHECK_FRAMES + 1, true)
}

// ---- 交付锚点与恢复胶囊（只读标记，缺省时界面与以前一致）----
// 相邻两轮提交哈希不同时，在两轮之间出现「期间有新提交」分隔条（键为后一轮的 session_id）。
const anchorDividers = computed(() => computeDividers(props.conversationRounds))

// 恢复胶囊按创建时间落在对应两次交付之间；时间线上只做只读展示。
const capsuleWorkflowId = computed(() => {
  const rounds = props.conversationRounds
  return rounds.length > 0 ? rounds[rounds.length - 1].workflow_id : undefined
})
const { checkpoints: workflowCapsules } = useWorkflowCheckpoints(capsuleWorkflowId)
const expandedCapsules = ref<Set<number>>(new Set())

function toggleCapsule(revision: number) {
  const next = new Set(expandedCapsules.value)
  if (next.has(revision)) next.delete(revision)
  else next.add(revision)
  expandedCapsules.value = next
}

function turnNumberOfSession(sessionId?: string): number | null {
  if (!sessionId) return null
  const idx = props.conversationRounds.findIndex(s => s.session_id === sessionId)
  return idx === -1 ? null : idx + 1
}

function copyCommand(command: string, label: string) {
  if (command) void copyText(command, label)
}

// ── 正文按需（#169 第二期「索引优先 + 正文按需」）──
// 预览视图取的会话表里，较早的轮次只带首行预览（body_omitted）。窗口要把这些轮次放进来之前，先把它们的正文取回：
// 窗口里不出现骨架，向上载入 / 跳转时的锚点与高度校准也不会被「正文到了才变高」打乱。
// 取失败不阻塞：照常放进来，卡片自己显示骨架并隔一会儿重试（PreviewBodyGate）。取回不抛错。

/** 取回「窗口撑到 count 轮」时窗口里所有行（含轮次之间的进度通知）的正文；没有轻量行时立即返回。 */
async function ensureWindowBodies(workflowId: string | null, count: number, opts: { force?: boolean } = {}): Promise<void> {
  if (!workflowId) return
  const rounds = props.conversationRounds
  const first = Math.max(0, rounds.length - count)
  await sessionStore.ensureBodiesAfter(workflowId, first > 0 ? rounds[first - 1].session_id : null, opts)
}

/** 把窗口撑到至少 count 轮：先取回正文再增长（跳转用，用户手势，无视自动重试的退避）。等待期间换了工作流就放弃。 */
async function growWindowTo(count: number): Promise<void> {
  if (Math.min(props.conversationRounds.length, count) <= visibleRoundsCount.value) return
  const workflowId = currentWorkflowId.value
  await ensureWindowBodies(workflowId, count, { force: true })
  if (currentWorkflowId.value !== workflowId) return
  visibleRoundsCount.value = Math.max(visibleRoundsCount.value, Math.min(props.conversationRounds.length, count))
}

/** 预取下一批的正文（空闲时、不抢首屏）：用户接着往上翻时，下一次载入不用再等网络。 */
function prefetchNextBatch() {
  const workflowId = currentWorkflowId.value
  if (!workflowId || !hasMoreEarlierRounds.value) return
  void ensureWindowBodies(workflowId, visibleRoundsCount.value + BATCH_LOAD_ROUNDS)
}

// 列表变化后去抖地预取（不能晚于下面 conversationRounds 的 immediate 监听声明：它在 setup 里就会调用）
const PREFETCH_DELAY_MS = 1500
let prefetchTimer: ReturnType<typeof setTimeout> | null = null
function schedulePrefetch() {
  if (prefetchTimer) clearTimeout(prefetchTimer)
  prefetchTimer = setTimeout(() => {
    prefetchTimer = null
    prefetchNextBatch()
  }, PREFETCH_DELAY_MS)
}

async function loadEarlierRounds() {
  if (!hasMoreEarlierRounds.value || isLoadingEarlier.value || !chatScrollContainer.value) {
    return
  }

  isLoadingEarlier.value = true
  // 这一批轮次的正文先取回，再量锚点、增长窗口（量锚点必须在等待之后：等待期间用户还在滚）
  const workflowId = currentWorkflowId.value
  await ensureWindowBodies(workflowId, visibleRoundsCount.value + BATCH_LOAD_ROUNDS, { force: true })
  if (currentWorkflowId.value !== workflowId || !chatScrollContainer.value || !hasMoreEarlierRounds.value) {
    isLoadingEarlier.value = false
    return
  }
  const container = chatScrollContainer.value
  const oldScrollHeight = container.scrollHeight
  const oldScrollTop = container.scrollTop
  // 载入之前是不是已经贴着底部（内容比视口矮、哨兵一直在范围内的情形）：不是的话，下面放回锚点之后要把「贴底基线」作废（理由见 nextTick 里）
  const wasAtBottom = pinnedAtBottom || wasPinnedBeforeResize(lastSize, oldScrollTop)
  // 锚点：载入前第一轮里的第一条会话块（同一个 DOM 节点，按 session_id 做 key，新轮次插到它上面它也不会重建）及它在视口里的位置。
  // 钉的是这块内容而不是轮次块的顶边：轮次顶上的日期分隔条会随新轮次插到上面而消失（同一天不再重复显示），那几十像素是内容自己的变化，
  // 钉顶边会让用户正在看的内容跟着上移一截。
  const firstGroup = container.querySelector<HTMLElement>('[data-testid="turn-group"]')
  const anchor = firstGroup?.querySelector<HTMLElement>('[id^="session-"]') ?? firstGroup
  const anchorOffset = anchor ? offsetInContainer(container, anchor) : 0

  // 紧挨着锚点的几轮不套 pv-cv，要和窗口增长在同一个 tick 里改（同一次渲染里生效）
  boundaryRounds.value = new Set(
    holdBoundaryKeys(props.conversationRounds.map(r => r.session_id), visibleRoundsCount.value, BATCH_LOAD_ROUNDS),
  )
  visibleRoundsCount.value = Math.min(
    props.conversationRounds.length,
    visibleRoundsCount.value + BATCH_LOAD_ROUNDS
  )

  nextTick(() => {
    const c = chatScrollContainer.value
    if (c) {
      if (anchor?.isConnected) {
        // 保持用户视口相对位置绝对稳定，向上延伸无感承接：立刻把锚点放回原位，之后几帧里新轮次的高度（占位 → 真实）变了再放回
        holdAnchor(c, anchor, anchorOffset)
      } else {
        c.scrollTop = oldScrollTop + (c.scrollHeight - oldScrollHeight)
      }
      // 用户本来不在底部：上面放回锚点让 scrollTop 随内容长高变大，而 lastSize 还停在载入之前的大小——「上一次的大小 + 现在的 scrollTop」
      // 会算出负的离底，被当成「变化之前贴着底部」（为浏览器滚动锚定把 scrollTop 往下挪的情形设计的）。紧跟着的那次大小变化若落在迟到的帧里，
      // repinIfPinned 会把这个判定带到下一帧补跑；锚点校准一放手（用户或惯性滚动动了 scrollTop、校准自己结束），补跑就把页面拽到最底部，
      // 顶部哨兵也再不会通知（preview-light「向上载入」：scrollTop 落在 41387 = 最底部、哨兵在视口上方 4.1 万像素）。
      // 基线作废：下一次观察到的大小才是新基线，这段时间里的贴底只认 pinnedAtBottom（真的在底部时才为真）。
      if (!wasAtBottom) lastSize = null
    }
    setTimeout(() => {
      isLoadingEarlier.value = false
      prefetchNextBatch()
      rearmTopObserver()
    }, 60)
  })
}

/**
 * 忙碌期结束后让顶部哨兵按「当前」状态再通知一次。
 * IntersectionObserver 只在哨兵「进入 / 离开」范围的那一下通知：这一批刚载完的几十毫秒里（锚点校准完、忙碌标志还没放开）
 * 用户又滚回了最上面的话，哨兵进入范围的那次通知撞上忙碌标志被丢掉，之后哨兵一直待在范围内、不会再有通知，
 * 列表就卡在这一批——再往上滚也没用（已经在最上面了），要先往下滚再回来才恢复。重新观察一次会补发一次当前状态的通知。
 */
function rearmTopObserver() {
  const sentinel = topSentinelRef.value
  if (!topObserver || !sentinel) return
  topObserver.unobserve(sentinel)
  topObserver.observe(sentinel)
}

function setupTopObserver() {
  if (topObserver) {
    topObserver.disconnect()
    topObserver = null
  }
  if (!topSentinelRef.value || !chatScrollContainer.value) return

  topObserver = new IntersectionObserver((entries) => {
    const entry = entries[0]
    if (entry && entry.isIntersecting && hasMoreEarlierRounds.value && !isLoadingEarlier.value) {
      loadEarlierRounds()
    }
  }, {
    root: chatScrollContainer.value,
    rootMargin: '250px 0px 0px 0px',
    threshold: 0.01
  })

  topObserver.observe(topSentinelRef.value)
}

watch(topSentinelRef, () => {
  setupTopObserver()
})

// ---- 追加信息（无交互期间您追加的指令）----
// 它们是对话的一部分，不再是对话底下一条独立的状态带：按创建时间落在对应两轮之间，
// 格式与「您的确认回复」一致（标题行右侧是 hook 提取状态，下面是内容）。
// Agent 最近活动、提醒方式、hook 状态与安装命令搬到了工具栏的「收件箱状态块」（InboxStatusChip），重新拉取也由它负责。
// 「3 分钟前确认」这类相对时间由每张追加卡自己读慢速时钟、在自己的 computed 里算好（PreviewInboxCard，经 stableComputed）：
// 以前这里用一个 10 秒的页级时钟，在模板里为每张追加卡算好状态再当 prop 传下去——每 10 秒整页的追加卡（生产上 178 张）连同外壳卡与徽标
// 全部重画一遍（实测约 80～100 ms，随卡数线性增长），而其中几乎没有一张的显示真的变了（#287；违反 lib/stable.ts 与 useCoarseNow 立下的规矩）。
// 页级只留「今天是几号」（日期分隔条的「今天 / 昨天」，过了零点会自己变）。
const coarseNow = useCoarseNow()

// ---- 轮次之外的所有条目：合并成一条按提交时间排序的流（#52 / #105）----
// 您的追加、智能体的进度通知、任务进展卡、确认 / 授权卡、文档决策汇总卡、恢复胶囊，
// 以前是各自独立的几条流，每条流各自落位、同一个间隙里再一类一类渲染，所以会错序。
// 现在先整体按提交时间排好，再落在「第一个比它晚创建的轮次」之前，比所有轮次都新的落在末尾；
// 用全部轮次计算而不是当前窗口，分页展开更早的轮次时位置不会漂移。
const confirmStore = useConfirmStore()
// 任务进展卡只在这个工作流开启过异步模式时出现（同步工作流的时间线保持原样）。
const workStore = useWorkItemStore()
// 条目是每次重算时现拼的包装对象，卡片拿它当属性；不复用的话，任何一个来源有动静就让几百张通知卡整个重渲染（#186 C2a，原理见 lib/timeline.ts 的 reuseEntries）。
// entryMemo 只是个不响应式的「上一次」缓存：复用与否不影响结果，只影响下游是不是白算一遍。
let entryMemo: { byKey: ReadonlyMap<string, TimelineEntry>; list: ReadonlyArray<TimelineEntry> } = { byKey: new Map(), list: [] }
// 分支会话（#236）：主会话 ↔ 分支的消息与建立 / 结束事件，来自分支仓库的消息流；只有「分支自己的页面」才有内容——
// 主会话页不再显示分支的消息与事件（#285：它们在分支页上，主会话页头的芯片用「待答 N」提醒你），所以主会话与别的会话这里恒为空数组、
// 不多任何条目（分支仓库只给分支页取这份流）。工作流编号与页头取同一个口径（选中的会话，没有再退回当前会话）。
const branchStore = useBranchStore()
const branchWorkflowId = computed(() => sessionStore.selectedSession?.workflow_id || sessionStore.currentSession?.workflow_id || '')
const timelineEntries = computed<TimelineEntry[]>(() => {
  const entries: TimelineEntry[] = []
  entries.push(...branchEntries(branchStore.itemsFor(branchWorkflowId.value)))
  for (const q of sessionStore.queuedFeedbacks ?? []) {
    entries.push({ kind: 'inbox', key: `inbox-${q.id}`, at: q.created_at, q })
  }
  for (const n of props.notices ?? []) {
    entries.push({ kind: 'notice', key: `notice-${n.session_id}`, at: n.created_at, session: n })
  }
  entries.push(...confirmEntries(confirmStore.timelineItems))
  for (const c of workflowCapsules.value) {
    entries.push({ kind: 'capsule', key: `capsule-${c.revision}`, at: c.created_at, capsule: c })
  }
  const mode = sessionStore.asyncMode
  if (mode?.ever_enabled && workStore.feed.loaded && workStore.feed.workflowId === mode.workflow_id) {
    for (const card of buildTaskUpdateCards(workStore.feed.updates, mode.enabled_at)) {
      entries.push({ kind: 'task', key: card.key, at: card.at, card })
    }
  }
  entryMemo = reuseEntries(entryMemo, entries)
  return entryMemo.list as TimelineEntry[]
})
// 每一轮带上「你的回复」的时刻：夹在提问与回复之间的条目放进卡里（见 placeTimeline）
const timelinePlacement = computed(() =>
  placeTimeline(
    props.conversationRounds.map(s => ({
      session_id: s.session_id,
      created_at: s.created_at,
      reply_at: s.status === 'completed' ? replySentAt(s) : undefined,
    })),
    timelineEntries.value,
  ),
)
// 间隙里连续的卡片（没有「交流」隔开）叠成一摞；还没答复的提问永远摊开
const timelineBlocks = computed(() => {
  const out: Record<string, TimelineBlock[]> = {}
  for (const [key, list] of Object.entries(timelinePlacement.value)) out[key] = groupBlocks(list)
  return out
})
const tailBlocks = computed(() => timelineBlocks.value[TIMELINE_TAIL_KEY] || [])

// ── 末尾通知渐进渲染（#169 第三期，规则与取舍见 lib/tailWindow.ts）──
// 末尾先只渲染最新的一批块，更早的在浏览器空闲时一批一批补齐；用户向上够到插入点附近就不等空闲、立刻补齐；
// 被点名要看的块（右侧轨 / 搜索命中 / 「待答复」徽标 / Q 引用）先露出来再滚动。内容一个不少，只是晚几百毫秒出现。
// 起点按「块的键」钉住：新通知追加在尾部、晚到的确认项 / 收件箱条目按时间插进中间，窗口都不会滑动；
// 钉住的那一块不见了（重新分摞）就整段渲染——宁可多渲染一点，也不让已经出现的内容消失。
// 有界渲染（TAIL_BOUNDED）下不再这样「整段渲染」：块的键会变（晚到的卡片排到摞的最前面、摞被新来的话隔开……），一旦丢了就等于一次画出几万个元素，
// 手机主线程被占好几秒；改为按条目找回（条目的键不变），条目也不在了才用钉住时的下标兜底，见 lib/tailWindow 的 resolvePinnedIndex（#296）。

// 诊断开关与默认值（#290 / #296 / #317，临时设施——用户的 Edge 在打开 idcm-core 会话约 2 秒后渲染进程崩溃，退回 #287 / #288 之前的版本不崩；定位并修复后这几个开关与旧路径一并拿掉）。
// 所有设备（桌面与触屏）默认打开 tail（= tailbar + tailfill）：不加参数也走有界渲染（触屏自 #296、桌面自 #317，用户 Q205 = a）；
// 旧路径（空闲补齐一路补到头、每次滚动都探测、没有窗口顶部的细条）只在 ?rm_diag=off 整体关掉默认值之后才走，下面 `!TAIL_BOUNDED` 的几处分支就是它；详见 lib/pageDiag.ts。
//   TAIL_BAR     = 窗口顶部「更早还有 N 条未展开」的细条（补齐完成时它被摘掉）
//   TAIL_BOUNDED = 有界前瞻的补齐逻辑：空闲补齐受限、只有向上滚才探测、钉锚点之后更新基线、起点按条目钉
//   DIAG         = 显式打开了诊断开关（默认值不算）：记面包屑（崩溃前最后做了什么）。关着时下面所有 diag.crumb 调用前都先判它，热路径上不多一个对象。
const TAIL_BAR = diag.on('tailbar')
const TAIL_BOUNDED = diag.on('tailfill')
const DIAG = diag.active

const tailPinnedKey = ref<string | null>(null) // null = 还没钉；'' = 全部渲染
// 有界渲染下起点再按「条目」钉一道（#296）：钉住时那一块的第一条条目的键，以及当时的块下标（条目也被收走时的兜底）；旧路径不读它们
const tailPinEntryKey = ref('')
const tailPinIndex = ref(0)
const tailStart = computed(() => {
  const blocks = tailBlocks.value
  const key = tailPinnedKey.value
  let pinned: number | null = null
  if (key !== null) {
    if (key === '') pinned = 0
    else if (TAIL_BOUNDED) pinned = resolvePinnedIndex(blocks, key, tailPinEntryKey.value, tailPinIndex.value).index
    else pinned = Math.max(0, blocks.findIndex(b => b.key === key))
  }
  return effectiveTailStart(pinned, blocks.length)
})
const visibleTailBlocks = computed(() => (tailStart.value > 0 ? tailBlocks.value.slice(tailStart.value) : tailBlocks.value))
// 窗口顶端还没展开的那些块一共有多少条条目（一摞卡片算多条）：窗口顶部「更早还有 N 条未展开」的细条用（#287）
const tailHiddenEntries = computed(() => {
  const blocks = tailBlocks.value
  const end = Math.min(tailStart.value, blocks.length)
  let n = 0
  for (let i = 0; i < end; i++) {
    const b = blocks[i]
    n += b.type === 'stack' ? b.entries.length : 1
  }
  return n
})
// 「全部展开」（细条上的按钮）：空闲补齐不再受有界前瞻限制、一路补到头——想用浏览器自带的 Ctrl+F 搜整条时间线时用；换工作流重置
const tailExpandAll = ref(false)
const tailMarkerRef = ref<HTMLElement | null>(null)

// 诊断（tail:jump）：最近一次是谁钉的起点；钉的动作与它引起的起点变化（pre 时机的 watch）在同一个微任务批里，批后清掉——
// 起点变了而这里是空的，就是没有人钉、是块的分摞变了（regroup）。只在诊断开着时才记。
let tailWhy: TailWhy | '' = ''
function noteTailWhy(why: TailWhy) {
  tailWhy = why
  queueMicrotask(() => { tailWhy = '' })
}
function pinTailStart(index: number, why: TailWhy) {
  const blocks = tailBlocks.value
  if (DIAG) noteTailWhy(why)
  if (index <= 0 || index >= blocks.length) {
    tailPinEntryKey.value = ''
    tailPinIndex.value = 0
    tailPinnedKey.value = ''
    return
  }
  tailPinEntryKey.value = blockFirstEntryKey(blocks[index])
  tailPinIndex.value = index
  tailPinnedKey.value = blocks[index].key
}
// 诊断（tail:jump，#296）：起点一次性往前跳了很多块 = 一下子要多渲染一大段；记下是谁推的、钉子是怎么找回来的。只在诊断开着时才装这个 watch。
if (DIAG) {
  watch(tailStart, (to, from) => {
    const blocks = tailBlocks.value
    const key = tailPinnedKey.value
    const how: TailPinHow = key === null ? 'none' : key === '' ? 'all' : TAIL_BOUNDED ? resolvePinnedIndex(blocks, key, tailPinEntryKey.value, tailPinIndex.value).how : blocks.some(b => b.key === key) ? 'key' : 'lost'
    const jump = tailJumpDetail(from, to, blocks.length, tailWhy || 'regroup', how)
    tailWhy = ''
    if (jump) diag.crumb('tail:jump', { ...jump }, true)
  })
}
// 第一次看到末尾有块（或换了工作流、重置之后）：把起点钉住。用默认的 pre 时机（先于这一次渲染）；
// 不用 sync：每次依赖变化都要重算整条时间线，得不偿失。
watch(() => tailBlocks.value.length > 0 && tailPinnedKey.value === null, needPin => {
  if (needPin) pinTailStart(initialTailStart(tailBlocks.value.length), 'init')
}, { immediate: true })

/** 让下标 index 的末尾块渲染出来（起点只会往前退）。 */
function revealTailIndex(index: number) {
  const next = revealTailStart(tailStart.value, index)
  if (next !== tailStart.value) {
    tailChainLeft = TAIL_CHAIN_BATCHES // 用户点名要看：再给一份预取额度（落地后视口上方补到约两屏）
    pinTailStart(next, 'reveal')
  }
}
function revealTailBlock(blockKey: string) {
  revealTailIndex(tailBlocks.value.findIndex(b => b.key === blockKey))
}

/** 点「展开更多」时，细条停在视口顶边下面多少 px（留一点呼吸空间，免得贴着边）。 */
const TAIL_MARKER_TOP_PX = 12

type TailFillHandle = { kind: 'idle'; id: number } | { kind: 'timer'; id: ReturnType<typeof setTimeout> }
let tailFillHandle: TailFillHandle | null = null
let tailFilling = false
let tailProbeFrame = 0
// 有界前瞻（#287）：一次触发之后空闲补齐还能连补几批（理由见 lib/tailWindow 的 TAIL_CHAIN_BATCHES）；点了细条之后滚动探测静默到这个时刻
let tailChainLeft = TAIL_CHAIN_BATCHES
let tailProbeMuteUntil = 0
// 上一次滚动事件的 scrollTop（-1 = 还没有）：只有「向上」的滚动才算用户在向插入点够，向下读不触发补齐（见 handleScroll）
let tailLastScrollTop = -1

/** 撤掉已排好的空闲补齐（用户够到了、或要立刻补一批时）。 */
function cancelTailIdle() {
  if (!tailFillHandle) return
  if (tailFillHandle.kind === 'idle') window.cancelIdleCallback?.(tailFillHandle.id)
  else clearTimeout(tailFillHandle.id)
  tailFillHandle = null
}

/** 撤掉所有排着的补齐与滚动探测（换工作流、卸载时）。 */
function cancelTailFill() {
  cancelTailIdle()
  if (tailProbeFrame) {
    cancelAnimationFrame(tailProbeFrame)
    tailProbeFrame = 0
  }
}

/**
 * 空闲时补下一批；浏览器一直忙也最多等 TAIL_FILL_IDLE_TIMEOUT_MS。不支持 requestIdleCallback 的浏览器（Safari）退回定时器。
 * 排上的这一批到点时还会再看一眼要不要补（有界前瞻，见 fillTailBatch）：视口上方已经备好两屏就什么都不做、也不再排下一批。
 */
function scheduleTailFill() {
  if (tailFillHandle || tailFilling || tailStart.value <= 0) return
  const run = () => {
    tailFillHandle = null
    void fillTailBatch()
  }
  tailFillHandle = typeof window.requestIdleCallback === 'function'
    ? { kind: 'idle', id: window.requestIdleCallback(run, { timeout: TAIL_FILL_IDLE_TIMEOUT_MS }) }
    : { kind: 'timer', id: setTimeout(run, TAIL_FILL_FALLBACK_MS) }
}

/**
 * 末尾已渲染的第一块（补齐总是发生在它的上面）。末尾容器用 data-tail-total 认（只有它带这个属性），
 * 不写 data-testid 的字面量——对等测试的负向对照按文字找模板里的 testid，脚本里多一处字面量会让它找错地方。
 */
function firstTailBlockEl(): HTMLElement | null {
  return chatScrollContainer.value?.querySelector<HTMLElement>('[data-tail-total] > [data-timeline-key]') ?? null
}

/**
 * 补齐一批。插入点在已渲染的第一块之上，用什么保住视口由 tailHoldMode 定（理由见 lib/tailWindow.ts）：
 *   · 用户停在底部：不钉锚点，批插入之后走贴底（followBottom；内容再变由 ResizeObserver 的 repinIfPinned 接着贴）。
 *     以前这里也钉第一块，补齐期间锚点下方长高（占位换真实高度、末尾晚到的卡 / 新通知）时钉锚点写得最晚，页面停在底部上方（#252）；
 *   · 视口在已渲染的第一块或它下面、但没贴底：把这一块钉在原位，视口里的内容纹丝不动；
 *   · 用户正在看插入点上面（轮次）：不钉，免得把视口推走。
 * 钉锚点用独立的实例，不打断正在进行的平滑滚动校准；这一批改走贴底时，前一批（当时没贴底）留下的钉锚点要撤掉，免得又和贴底抢 scrollTop。
 * 批大小固定（TAIL_BATCH_BLOCKS）：#186 C1 试过按时间预算把批切小（每个切片约 12 ms、AIMD 调大小），实验室的成对对照里
 * 空闲回调那几个任务并没有变短（每次补齐有近似固定的渲染 / 版面成本，切小只会让总量变多），已撤销——没有对照数据别再改回去（D-381）。
 *
 * 有界前瞻（#287）：空闲补齐（force = false）只在 tailFillNeed 说要补时才补——已渲染的第一块的顶边在视口顶边之上已有约两屏就不再往前补，
 * 直接返回、不排下一批；更早的块等用户向上够到（probeTailFill 以 force 调用）、被点名要看（revealTailBlock）、或点窗口顶部细条上的按钮
 * （explicit）。「全部展开」打开之后不受限。之后再要补的触发点：滚动探测、起点变化的 watch、换工作流。
 * explicit = 用户点了细条：先把细条带到视口顶端，新展开的内容就出现在它下面（贴底 / 钉锚点都不要，贴底的标记同时作废：他明确要看更早的）。
 */
async function fillTailBatch(force = false, explicit = false) {
  const container = chatScrollContainer.value
  if (!container || tailFilling || tailStart.value <= 0) return
  tailFilling = true
  try {
    const first = firstTailBlockEl()
    const firstTop = first ? offsetInContainer(container, first) : 0
    if (TAIL_BOUNDED && !force && !tailExpandAll.value) {
      if (tailChainLeft <= 0) return
      if (first !== null && tailFillNeed(firstTop, container.clientHeight, tailStart.value) === 'none') return
      tailChainLeft--
    }
    if (explicit) {
      // 点一次只补一批：不接着排空闲补齐（额度清零），自己滚细条产生的滚动事件也别当成「正在向上够」（静默一小会儿）
      tailChainLeft = 0
      tailProbeMuteUntil = performance.now() + TAIL_EXPLICIT_MUTE_MS
      const marker = tailMarkerRef.value
      if (marker && marker.isConnected) container.scrollTop += offsetInContainer(container, marker) - TAIL_MARKER_TOP_PX
      pinnedAtBottom = false
      deferredPinned = false
    }
    // 贴底与 repinIfPinned 同一口径：滚动事件记下的标记，或「上一次的大小 + 现在的 scrollTop」推算，或迟到的帧里让掉的那次的判定（deferredPinned）；
    // 三项都没有才看当前几何。只看标记不够：内容长高之后才派发的 scroll 事件（主线程忙时晚到一帧）会按长高之后的几何把标记翻成假，
    // 批这时若判成没贴底就钉锚点，而钉锚点期间 repinIfPinned 让位、又已把长高记进 lastSize，之后没有谁再把页面贴回底部，
    // 停在底部上方几百像素（#252 的残留，生产上见过一次，离底 723px）。
    // 用户刚表达过「向上看」时按没贴底算（他正要离开底部，钉锚点保住他正在看的内容）
    const wasPinned = pinnedAtBottom || deferredPinned || wasPinnedBeforeResize(lastSize, container.scrollTop)
    const gap = userHolding(lastUpIntentAt, performance.now())
      ? Number.POSITIVE_INFINITY
      : wasPinned
        ? 0
        : bottomGap({ scrollHeight: container.scrollHeight, scrollTop: container.scrollTop, clientHeight: container.clientHeight })
    const mode: TailHoldMode = explicit || first === null ? 'none' : tailHoldMode(firstTop, gap)
    if (mode === 'bottom') cancelTailHold()
    if (DIAG) {
      // 面包屑（#290 诊断）：起点往前挪、渲染这一批之前的最后一刻，立刻写进本地存储——崩溃若发生在这一批的渲染 / 版面里，留下的最后一条就是它
      diag.crumb('fill:begin', {
        start: tailStart.value, total: tailBlocks.value.length, mode, force, explicit,
        top: Math.round(firstTop), st: Math.round(container.scrollTop), sh: container.scrollHeight, ch: container.clientHeight,
        ...diag.mem(true),
      }, true)
    }
    pinTailStart(nextTailStart(tailStart.value), 'fill')
    await nextTick()
    if (DIAG) {
      // 起点已变、Vue 的这一批 DOM 更新已完成（版面还没读）：之后才出事就是版面 / 绘制阶段
      diag.crumb('fill:ticked', { start: tailStart.value, sh: container.scrollHeight, ...diag.mem() }, true)
    }
    if (mode === 'bottom') followBottom()
    else if (mode === 'anchor' && first && first.isConnected && chatScrollContainer.value === container) {
      holdTailAnchor(container, first, firstTop)
      // 钉锚点已经把 scrollTop 加大了这一批的高度，而 lastSize 还停在这一批之前的大小（ResizeObserver 要到下一帧才记，迟到的帧里还不记）：
      // 「上一次的大小 + 现在的 scrollTop」会算出负的离底，被当成「变化之前贴着底部」——紧跟着的下一批（或迟到的帧补跑的 repinIfPinned）
      // 就走贴底，把正在向上看的用户拽回底部（与 loadEarlier 放回锚点之后同一个机理，见那里的注释；preview-open-bottom 的 user-chain 确定性复现，
      // 忙的主机上 user-up 偶发）。基线跟上：现在的大小与现在的 scrollTop 是一致的；让掉的判定也作废（它是按这之前的几何推的）。
      // 诊断开关 tailfill（#290）：默认开（#296 / #317）；?rm_diag=off 关掉 = 不更新基线（#287 之前的行为）
      if (TAIL_BOUNDED) {
        lastSize = { scrollHeight: container.scrollHeight, clientHeight: container.clientHeight }
        deferredPinned = false
      }
    }
    if (DIAG) diag.crumb('fill:done', { st: Math.round(container.scrollTop), sh: container.scrollHeight })
  } finally {
    tailFilling = false
  }
  if (!explicit) scheduleTailFill()
}

/**
 * 滚动时（rAF 去抖）：已渲染的第一块的顶边离视口顶边不到 TAIL_PROBE_PX = 用户正在向上够它，不等空闲、立刻补一批；
 * 在前瞻距离之内（约两屏）排一次空闲预取；更远（视口上方已经备好、或插入点还在视口下方很远）什么都不做。判定见 tailFillNeed。
 */
function probeTailFill() {
  if (tailProbeFrame || tailFilling || tailStart.value <= 0 || performance.now() < tailProbeMuteUntil) return
  tailProbeFrame = requestAnimationFrame(() => {
    tailProbeFrame = 0
    const container = chatScrollContainer.value
    const first = firstTailBlockEl()
    if (!container || !first || tailFilling || tailStart.value <= 0 || performance.now() < tailProbeMuteUntil) return
    if (!TAIL_BOUNDED) {
      // 诊断开关 tailfill 关着（#290，?rm_diag=off 之后才走这里）：#287 之前的探测——第一块的顶边离视口顶边不到 TAIL_PROBE_PX 就立刻补一批，其余什么都不做（空闲补齐自己会一路补下去）
      if (shouldFillNow(offsetInContainer(container, first))) {
        if (DIAG) diag.crumb('probe', { need: 'now', legacy: true })
        cancelTailIdle()
        void fillTailBatch()
      }
      return
    }
    const need = tailFillNeed(offsetInContainer(container, first), container.clientHeight, tailStart.value)
    if (need === 'none') return
    tailChainLeft = TAIL_CHAIN_BATCHES // 用户在够它：再给一份额度
    if (DIAG) diag.crumb('probe', { need })
    if (need === 'now') {
      cancelTailIdle()
      void fillTailBatch(true)
    } else scheduleTailFill()
  })
}

// 诊断面包屑（#290）：滚动位置，最多每 250 ms 记一条，免得把别的面包屑挤出环形缓冲
let diagScrollAt = 0
function diagScrollCrumb(container: HTMLElement) {
  const now = performance.now()
  if (now - diagScrollAt < 250) return
  diagScrollAt = now
  diag.crumb('scroll', { st: Math.round(container.scrollTop), sh: container.scrollHeight, ch: container.clientHeight, tail: tailStart.value })
}

/** 窗口顶部细条上的「展开更多」：补一批，并把细条带到视口顶端（新展开的内容就在它下面）。 */
function expandTailMore() {
  cancelTailIdle()
  void fillTailBatch(true, true)
}

/**
 * 细条上的「全部展开」：之后的空闲补齐不再受前瞻限制、一路补到头；细条上显示还剩多少条，补完细条自己消失。
 * 不滚动、不动「贴底」的标记：补进来的块与第三期里自己补齐时一样按几何保住视口（停在底部走贴底、在看已渲染的块就钉锚点、
 * 在看插入点上面就不动）；用户点它时细条就在眼前，新展开的内容出现在细条下面。
 */
function expandTailAll() {
  tailExpandAll.value = true
  cancelTailIdle()
  void fillTailBatch(true)
}

// 起点首次钉在 0 之后的位置（有块被延后了）：渲染完成后开始空闲补齐。换工作流重置时先取消上一个工作流的补齐。
watch(tailStart, start => {
  if (start > 0) scheduleTailFill()
}, { immediate: true, flush: 'post' })
onMounted(scheduleTailFill)
onBeforeUnmount(cancelTailFill)
// 日期分隔（#120 阶段 E-b）：按「当前显示的顶层条目」的顺序（间隙里的块 → 轮次 → …… → 末尾的块）算出每个日历日的第一个条目，
// 在它前面画一条「今天 / 昨天 / 日期」小条。轮次里面（提问与回复之间）的块不是顶层条目，不参与；
// 键与模板里的 v-for 键一致：块用 block.key，轮次用 session_id。标签的「今天 / 昨天」跟着低频时钟走，过了零点会自己变。
// 「今天 / 昨天」只随日历日变：这里只依赖「今天是几号」这个字符串，不直接读会走的时钟——
// 否则时钟每走一下 dayMarks 就换成一个新对象（内容一样），整条时间线几十上百个条目跟着整体重画一遍（#215）。
const todayKey = computed(() => {
  const d = new Date(coarseNow.value)
  return `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`
})
const dayMarks = stableComputed<Record<string, string>>(() => {
  const items: DayItem[] = []
  const pushBlocks = (blocks: ReadonlyArray<TimelineBlock>) => {
    for (const b of blocks) items.push({ key: b.key, at: b.type === 'stack' ? b.entries[0].at : b.entry.at })
  }
  for (const s of displayedConversationRounds.value) {
    pushBlocks(timelineBlocks.value[s.session_id] || [])
    items.push({ key: s.session_id, at: s.created_at })
  }
  pushBlocks(tailBlocks.value)
  void todayKey.value // 过了零点才重算：标签里的「今天 / 昨天」要跟着变
  return daySeparators(items, new Date())
})
// 未读（#120 阶段 E-c2）：进入这个会话时冻结一份已读游标，第一条晚于它的 Agent 消息前面画「以下为新消息」；
// 停在底部、标签页可见约 2 秒之后，把共享已读游标推到最新（侧栏的未读数同步清零）。分隔线的位置与 dayMarks 走同一个显示顺序（lib/previewUnread）。
// 分隔线只在「进入时有未读」才出现，之后一直留到离开这个会话——标完已读它也不消失；进来时没有未读、边看边来的新消息不画（向上翻时由「新消息」浮动提醒管）。
const unreadList = computed(() => unreadItems(displayedConversationRounds.value, timelineBlocks.value, tailBlocks.value))
const previewUnread = usePreviewUnread({
  atBottom: () => !isScrolledUp.value,
  renderedMs: () => renderedAgentMs(unreadList.value),
})
const unreadMarkKey = computed(() => {
  const readMs = previewUnread.dividerMs.value
  return readMs === null ? null : unreadDividerKey(unreadList.value, readMs, hasMoreEarlierRounds.value)
})
watch(() => currentWorkflowId.value || confirmStore.workflowId || '', wf => void previewUnread.open(wf), { immediate: true })
// 渲染出新的 Agent 消息（SSE 刷新数据之后）：停在底部就重新计时
watch(() => renderedAgentMs(unreadList.value), () => previewUnread.touch())
// 「离开底部之后的新动态」浮动条的数字（#254）。以前这个数字只数新增的轮次（conversationRounds），进度通知 / 任务进展 / 提问卡都不计，
// 而且只增不减（滚到哪都不变），只有一条时还干脆不写数字——所以「数字没有维护」。现在的口径：
//   awayCursor：您从底部往上滚（> 80px）的那一刻，已渲染的最晚一条 Agent 消息的毫秒（在底部为 null）；之后严格晚于它的 Agent 消息才是「新动态」；
//   newDynamics：按显示顺序列出有新动态的顶层项与各自条数（lib/previewUnread.newSinceAway，口径同未读：您自己的话、系统行不计）；
//   数字 = 其中还没被看到的条数：项的顶边进入视口就算看到了（seenNewKeys 记着，滚走了再回来不重复计），还没渲染出来的按没看到算。
// 重算时机：滚动（rAF 合并）、列表变了（新消息到 / 渲染补齐）；切换工作流、滚回底部、点浮动条时清空。
const awayCursor = ref<number | null>(null)
const seenNewKeys = new Set<string>()
const newDynamics = computed(() => (awayCursor.value === null ? [] : newSinceAway(unreadList.value, awayCursor.value)))
function clearAway() {
  awayCursor.value = null
  seenNewKeys.clear()
  unreadNewMessagesCount.value = 0
}
// 顶层项在 DOM 里的元素：间隙里的块带 data-timeline-key，轮次的元素 id 是 session-<session_id>
function itemElOf(container: HTMLElement, key: string): HTMLElement | null {
  return (
    container.querySelector<HTMLElement>(`[data-timeline-key="${CSS.escape(key)}"]`) ??
    container.querySelector<HTMLElement>(`#${CSS.escape(`session-${key}`)}`)
  )
}
function recountNewBelow() {
  const container = chatScrollContainer.value
  const list = newDynamics.value
  if (!container || !list.length) {
    unreadNewMessagesCount.value = 0
    return
  }
  // 项的顶边在视口底边之上（含刚好露头）= 看到它的开头了
  const limit = container.getBoundingClientRect().bottom - 1
  const { count, seen } = unseenNewCount(
    list,
    key => {
      const el = itemElOf(container, key)
      return !!el && el.getBoundingClientRect().top < limit
    },
    seenNewKeys,
  )
  for (const key of seen) seenNewKeys.add(key)
  unreadNewMessagesCount.value = count
}
let recountRaf = 0
function scheduleRecountNewBelow() {
  if (recountRaf) return
  recountRaf = requestAnimationFrame(() => {
    recountRaf = 0
    recountNewBelow()
  })
}
function cancelRecountNewBelow() {
  if (recountRaf) cancelAnimationFrame(recountRaf)
  recountRaf = 0
}
// 列表变了（新消息到 / 渲染补齐）：等 DOM 更新之后重算。停在底部（awayCursor 为 null）时没有什么要数，不排帧——末尾每补一批通知这里都会触发
watch(newDynamics, () => {
  if (awayCursor.value !== null) scheduleRecountNewBelow()
}, { flush: 'post' })
// 间隙里的条目渲染（轮次之间与末尾两处共用，只写一份）。
// cv：这个间隙里的进度通知卡允许套离屏跳过渲染（pv-cv-notice，#169）。只有「末尾」那一处传它：
// 轮次之间的间隙在轮次组（turn-group）里面，更早的轮次已经整组套了 pv-cv，最近 20 轮要精确的几何（贴底 / 向上载入的锚点），
// 在这里再套一层，e2e/preview-longlist.mjs 实测向上载入后原来的第一轮会漂 197px，所以不套；末尾的通知流不在任何轮次组里，才是 pv-cv 管不到的。
const [DefineGap, ReuseGap] = createReusableTemplate<{ blocks: TimelineBlock[]; cv?: boolean }>()
// 进度通知卡的离屏跳过渲染（#169，规则见 lib/noticeCv.ts）：最新 LIVE_TAIL_NOTICES 条保持完整渲染，更早的才套；通知不多时一个都不套。
const liveNotices = computed(() => liveNoticeKeys(props.notices ?? []))
// 还要确认的重点通知（#275）：顶部摘要条的数据源。props.notices 是整张工作流表里的通知（已归档的不计），按发布时间从早到晚——
// 第一条就是「跳到最早一条」的目标。条数与卡片上的滑块同源（都看会话行里的 notice_level / acked_at），所以滑一条、条数立刻减一
const pendingKeyNotices = computed(() => unackedKeyNotices(props.notices))
function jumpToEarliestKeyNotice() {
  const first = pendingKeyNotices.value[0]
  if (first) void scrollToEntry(keyNoticeEntryKey(first.session_id))
}

// 工具栏「待答复」徽标点一下、或点正文里的 Q23 引用，会把要看的编号放进 confirmStore.focusRef：那张卡可能落在还没展开的更早轮次里，
// 先把窗口撑到它所在的间隙；已处理的提问是事件行，收在默认收起的摞里（行没有挂载，也就读不到 focusRef），所以也要先把那一摞展开；
// 卡挂载时自己读取 focusRef 完成滚动与高亮（见 ConfirmTimelineCard）。
watch(() => confirmStore.focusRef, ref => {
  if (!ref) return
  beginJump() // 卡自己平滑滚过去并做落地校准（useConfirmFocus.reveal，#253），不经过本列表的校准任务；贴底的路径要让位，否则会把刚起跑的平滑滚动盖掉
  const closed = stackKeysHoldingConfirm(timelineBlocks.value, ref).filter(key => !expandedStacks.value.has(key))
  if (closed.length) expandedStacks.value = new Set([...expandedStacks.value, ...closed])
  const placement = timelinePlacement.value
  const gapKey = Object.keys(placement).find(
    key => key !== TIMELINE_TAIL_KEY && placement[key].some(e => e.kind === 'confirm' && e.item.ref === ref),
  )
  if (!gapKey) {
    // 在末尾：它所在的块可能还没渲染（渐进渲染，#169 第三期），先让它露出来；卡挂载时自己读取 focusRef 完成滚动与高亮
    revealTailIndex(tailBlocks.value.findIndex(b => blockHoldsConfirm(b, ref)))
    return
  }
  const total = props.conversationRounds.length
  const idx = props.conversationRounds.findIndex(s => s.session_id === gapKey)
  if (idx === -1) return
  const needed = total - idx
  // 先取回要放进窗口的轮次的正文再撑开（#169 第二期）；focusRef 在卡处理之前一直保留，晚一点挂载也能接上
  if (needed > visibleRoundsCount.value) void growWindowTo(needed + 2)
})

// 摞默认收起；展开状态按摞的键记（键取第一张卡的键，末尾追加新卡不会换键）
const expandedStacks = ref<Set<string>>(new Set())
function toggleStack(key: string) {
  const next = new Set(expandedStacks.value)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  expandedStacks.value = next
}

// 出现新的追加、或状态变化撑高了气泡时：用户本来就停在底部就跟着滚到底部（否则最新一条会被输入区盖住），
// 正在向上翻历史则不打扰（followBottom 里还会再看一遍：滚轮刚到、scroll 事件还没到的那一刻同样让位，#186 C1）。
watch(() => sessionStore.queuedFeedbacks, () => {
  if (!isScrolledUp.value) nextTick(followBottom)
})
// 新的进度通知 / 卡片同理
watch(() => timelineEntries.value.map(e => e.key).join('|'), () => {
  if (!isScrolledUp.value) nextTick(followBottom)
})

function setupPinObserver() {
  if (typeof ResizeObserver === 'undefined') return
  const scroller = chatScrollContainer.value
  if (scroller) lastSize = { scrollHeight: scroller.scrollHeight, clientHeight: scroller.clientHeight }
  pinObserver = new ResizeObserver(() => repinIfPinned())
  if (chatScrollContainer.value) pinObserver.observe(chatScrollContainer.value)
  if (columnRef.value) pinObserver.observe(columnRef.value)
}
// 内容列是 v-else 渲染的（空会话里没有它）：出现 / 换了就跟着改观察对象
watch(columnRef, (el, old) => {
  if (!pinObserver) return
  if (old) pinObserver.unobserve(old)
  if (el) pinObserver.observe(el)
})

onMounted(() => {
  setupTopObserver()
  setupPinObserver()
  // 上翻类按键是键盘事件，落在 body 上而不是滚动容器上（容器不可聚焦），只能挂在 window；输入框里的按键在 onKeyIntent 里排除
  window.addEventListener('keydown', onKeyIntent, { passive: true })
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeyIntent)
  cancelFollow()
  cancelRecountNewBelow()
  if (topObserver) {
    topObserver.disconnect()
    topObserver = null
  }
  if (pinObserver) {
    pinObserver.disconnect()
    pinObserver = null
  }
  if (railFlashTimer) {
    clearTimeout(railFlashTimer)
    railFlashTimer = null
  }
  if (prefetchTimer) {
    clearTimeout(prefetchTimer)
    prefetchTimer = null
  }
  previewSearch.close()
})

function getSessionTurnNumber(session: FeedbackSession): number {
  const index = props.conversationRounds.findIndex(s => s.session_id === session.session_id)
  return index !== -1 ? index + 1 : 1
}

watch(() => props.conversationRounds, (newRounds) => {
  const targetWId = newRounds.length > 0 ? (newRounds[0].workflow_id || newRounds[0].session_id) : null
  // 列表变了（切换工作流 / 整表到了 / 事件补丁）：稍后在空闲时预取下一批轮次的正文（#169 第二期，去抖，没有轻量行时什么也不做）
  schedulePrefetch()

  // 1. 如果切换了不同的 Workflow 或首次载入：彻底重置未读计数，并记录已知 session_id 集合
  if (targetWId !== currentWorkflowId.value) {
    currentWorkflowId.value = targetWId
    previewSearch.close() // 搜索面板是按工作流搜的，换了工作流就关掉
    clearAway()
    visibleRoundsCount.value = INITIAL_VISIBLE_ROUNDS
    boundaryRounds.value = new Set()
    // 末尾渐进渲染也从头来：撤掉上一个工作流还没补完的批次，起点重新钉（见 watch(() => tailBlocks…) 与 lib/tailWindow）
    cancelTailFill()
    tailPinnedKey.value = null
    tailPinEntryKey.value = ''
    tailPinIndex.value = 0
    tailExpandAll.value = false
    tailChainLeft = TAIL_CHAIN_BATCHES
    tailProbeMuteUntil = 0
    tailLastScrollTop = -1
    if (DIAG) diag.crumb('open', { wf: String(targetWId ?? '').slice(0, 24), rounds: newRounds.length, ...diag.mem(true) }, true)
    knownSessionIds.value = new Set(newRounds.map(r => r.session_id))
    nextTick(() => {
      scrollToBottom(false)
      setupTopObserver()
      scheduleTailFill() // 新工作流的起点已钉好（pre 时机）；起点数字与上一个工作流恰好相同时 watch(tailStart) 不会响，这里兜底
    })
    return
  }

  // 2. 在同一 Workflow 内，检测是否有真正新增的会话轮次 session_id
  const newlyAddedSessions = newRounds.filter(r => !knownSessionIds.value.has(r.session_id))
  if (newlyAddedSessions.length > 0) {
    for (const s of newlyAddedSessions) {
      knownSessionIds.value.add(s.session_id)
    }

    // 停在底部：跟着新轮次到底。往上滚了不动——浮动条的数字由 newDynamics 维护（不只数新轮次，#254）
    if (!isScrolledUp.value) nextTick(followBottom)
  }
}, { deep: true, immediate: true })

function handleJumpToLatest() {
  clearAway()
  scrollToBottom(true)
}

function formatDateTimeCustom(dateStr?: string): string {
  if (!dateStr) return ''
  const target = dayjs(dateStr)
  if (!target.isValid()) return ''
  const now = dayjs()

  const isSameYear = target.isSame(now, 'year')
  const isSameDay = isSameYear && target.isSame(now, 'day')

  if (isSameDay) {
    return target.format('HH:mm')
  } else if (isSameYear) {
    return target.format('MM-DD·HH:mm')
  } else {
    return target.format('YYYY·MM-DD·HH:mm')
  }
}

async function scrollToSession(sessionId: string) {
  const targetIdx = props.conversationRounds.findIndex(s => s.session_id === sessionId)
  if (targetIdx === -1) return
  beginJump()

  const total = props.conversationRounds.length
  const neededVisibleCount = total - targetIdx
  if (neededVisibleCount > visibleRoundsCount.value) {
    // 目标不在窗口里：先取回「目标到最新一轮」所有行的正文再撑开窗口（#169 第二期），落地时卡是真实高度，平滑滚动的终点不会漂
    const workflowId = currentWorkflowId.value
    await growWindowTo(neededVisibleCount + 5)
    // 等待期间换了工作流 / 这一轮没了：不再滚
    if (currentWorkflowId.value !== workflowId || !props.conversationRounds.some(s => s.session_id === sessionId)) return
  }

  // 外框起跑时亮一次、落地时再亮满 2.5 秒：远距离的平滑滚动要两三秒，只在起跑时亮的话，到了它早灭了
  const armHighlight = () => {
    highlightedSessionId.value = sessionId
    if (highlightTimer) clearTimeout(highlightTimer)
    highlightTimer = setTimeout(() => {
      highlightedSessionId.value = null
    }, 2500)
  }
  const attemptScroll = () => {
    const el = document.getElementById(`session-${sessionId}`)
    if (el) {
      el.scrollIntoView({ behavior: 'smooth', block: 'start' })
      settleScroll(chatScrollContainer.value, el, { onSettled: armHighlight })
      armHighlight()
    }
  }

  nextTick(() => {
    attemptScroll()
    requestAnimationFrame(() => {
      attemptScroll()
    })
  })
}

// 显式的「到底部」：回到底部按钮 / 发送消息 / 打开会话（FeedbackView 与输入区也调它）。一定要到，并清掉让位状态；
// 只写 scrollTop = scrollHeight（以前还先 scrollIntoView 锚点，见模板里底部留白的注释），已经在底部就不写。
// 之后的复核只在离底部还有距离、且用户没有在这期间表达「向上看」时才写（#186 C1）。
// smooth 只决定复核的方式：true（点按钮）250 ms 后一次；false（首次载入 / 刷新 / 切换会话）下两帧各一次（D-142）。
function scrollToBottom(smooth = true) {
  lastUpIntentAt = null
  isScrolledUp.value = false
  clearAway()
  emit('scroll-state-change', false)
  pinOnce()
  if (smooth) {
    if (followTimer) clearTimeout(followTimer)
    followTimer = setTimeout(() => {
      followTimer = null
      if (!userHolding(lastUpIntentAt, performance.now())) pinOnce()
    }, FOLLOW_RECHECK_DELAY_MS)
  } else {
    armFollowRecheck(FOLLOW_RECHECK_FRAMES)
  }
}

// 供输入框高度变化时同步滚动同样的高度增量
function scrollByDelta(delta: number) {
  if (chatScrollContainer.value) {
    chatScrollContainer.value.scrollTop += delta
  }
}

// 点击右侧轨上的刻度（#120 阶段 2）。轮次走上面现成的「滚到某一轮」（含分页扩窗与高亮）；
// 其余条目都是已经渲染出来的（轨只描述已载入的条目），直接滚到它上方并闪一下外框。
function onRailJump(item: RailItem) {
  if (item.kind === 'round' && item.ref) {
    scrollToSession(item.ref)
    return
  }
  const container = chatScrollContainer.value
  if (!container) return
  const el = Array.from(container.querySelectorAll<HTMLElement>('[data-rail-id]')).find(n => n.getAttribute('data-rail-id') === item.id)
  if (!el) return
  const top = el.getBoundingClientRect().top - container.getBoundingClientRect().top + container.scrollTop
  container.scrollTo({ top: jumpScrollTop(top, container), behavior: 'smooth' })
  // 起跑时闪一下，落地时再闪一下（远距离的平滑滚动要两三秒，起跑时的那一下到落地早没了）
  settleScroll(container, el, { onSettled: () => flashElement(container, el) })
  flashElement(container, el)
}

// 给一个条目闪一下外框（右侧轨跳转与搜索命中落点共用；样式见文件末尾的 data-rail-flash）
function flashElement(container: HTMLElement, el: HTMLElement) {
  // 重新触发闪烁动画：先摘掉再（强制回流后）加上
  container.querySelectorAll('[data-rail-flash]').forEach(n => n.removeAttribute('data-rail-flash'))
  void el.offsetWidth
  el.setAttribute('data-rail-flash', '')
  if (railFlashTimer) clearTimeout(railFlashTimer)
  railFlashTimer = setTimeout(() => {
    el.removeAttribute('data-rail-flash')
    railFlashTimer = null
  }, 1800)
}

// ── 消息搜索（#120 阶段 E-c1）：点命中 → 落到那张卡 ──
// 搜索面板只把命中的那条聊天消息交出来；这里按它的 source 认卡（lib/previewSearch.resolveHit），再按卡的种类落点：
//   · 轮次（汇报 / 回复）→ 现成的 scrollToSession（含分页扩窗与 ring 高亮）；
//   · 确认项 → 先把它「摆出来」（扩窗、展开所在的摞）、等卡挂载，再走 confirmStore.focusRef（与「待答复」徽标 / Q 引用同一条路：滚到卡并亮边框）；
//   · 其余顶层条目（追加 / 通知 / 任务进展 / 决策汇总）→ 摆出来后滚到那一块并闪一下；
//   · 认不出卡的（事件、已被收走的条目）→ 落到时间上最近的上一轮。
const previewSearch = usePreviewSearch()

/** 把条目所在的位置「摆出来」：窗口撑到它所在的间隙、它所在的摞展开（只改状态，不滚动）。返回它所在的块；找不到返回 null。 */
async function revealEntry(entryKey: string) {
  let found = findEntryBlock(timelineBlocks.value, entryKey)
  if (!found) return null
  beginJump()
  // 在末尾的块可能还没渲染（渐进渲染，#169 第三期）：先让它露出来
  if (found.gapKey === TIMELINE_TAIL_KEY) revealTailBlock(found.block.key)
  const roundId = roundIdOfGap(found.gapKey)
  if (roundId) {
    const idx = props.conversationRounds.findIndex(s => s.session_id === roundId)
    const count = windowToShow(props.conversationRounds.length, idx, visibleRoundsCount.value)
    if (count > visibleRoundsCount.value) {
      // 窗口要扩：先取回新进窗口的轮次的正文（#169 第二期）；等待期间列表可能变了，重新找一遍
      await growWindowTo(count)
      found = findEntryBlock(timelineBlocks.value, entryKey)
      if (!found) return null
    }
  }
  if (found.block.type === 'stack' && !expandedStacks.value.has(found.block.key)) {
    expandedStacks.value = new Set([...expandedStacks.value, found.block.key])
  }
  return found
}

async function scrollToEntry(entryKey: string): Promise<boolean> {
  const found = await revealEntry(entryKey)
  if (!found) return false
  const blockKey = found.block.key
  const attempt = (): boolean => {
    const container = chatScrollContainer.value
    if (!container) return false
    const el = Array.from(container.querySelectorAll<HTMLElement>('[data-timeline-key]')).find(n => n.getAttribute('data-timeline-key') === blockKey)
    if (!el) return false
    const top = el.getBoundingClientRect().top - container.getBoundingClientRect().top + container.scrollTop
    container.scrollTo({ top: jumpScrollTop(top, container), behavior: 'smooth' })
    settleScroll(container, el, { onSettled: () => flashElement(container, el) })
    flashElement(container, el)
    return true
  }
  // 窗口扩开 / 摞展开后下一帧才有 DOM；再给一帧兜底
  void nextTick(() => {
    if (!attempt()) requestAnimationFrame(() => void attempt())
  })
  return true
}

async function jumpToHit(hit: ChatMessage) {
  const confirms = new Map<string, { seq: number; ref: string }>()
  for (const item of confirmStore.timelineItems) confirms.set(String(item.id), { seq: item.seq, ref: confirmRef(item.seq) })
  const target = resolveHit(hit, {
    roundIds: new Set(props.conversationRounds.map(s => s.session_id)),
    entryKeys: new Set(timelineEntries.value.map(e => e.key)),
    confirms,
  })
  switch (target.type) {
    case 'round':
      scrollToSession(target.sessionId)
      return
    case 'confirm':
      // 卡是「被点名时」才滚动的：它若在点名之后才挂载，useConfirmFocus 在 setup 里读到 focusRef 时还没有根节点，只会亮边框、不会滚动。
      // 所以先摆出来、等它挂载好，再点名；先清空再点名，同一张卡连着搜到两次也各触发一次
      await revealEntry(target.key)
      confirmStore.focusRef = ''
      await nextTick()
      confirmStore.focusRef = target.ref // 点名即 beginJump（上面 focusRef 的监听里）：让位期从「卡就要滚过去」这一刻重新算起，窗口撑开要等网络
      return
    case 'entry':
      if (await scrollToEntry(target.key)) return
      break
  }
  const ms = target.type === 'time' ? target.ms : Date.parse(hit.sent_at)
  const roundId = nearestRoundBefore(props.conversationRounds, ms)
  if (roundId) scrollToSession(roundId)
}

function handleScroll() {
  if (!chatScrollContainer.value) return
  const { scrollTop, scrollHeight, clientHeight } = chatScrollContainer.value
  const scrolledUp = scrollHeight - (scrollTop + clientHeight) > 80
  isScrolledUp.value = scrolledUp
  emit('scroll-state-change', scrolledUp)
  // 离开底部那一刻记下「已经看到的最新 Agent 消息」，之后新到的才算新动态；滚回底部清空（#254）。还没有任何已渲染的 Agent 消息（毫秒为 0）时先不记：
  // 记成 0 会让之后渲染出来的全部旧消息都被算成新的
  if (scrolledUp) {
    if (awayCursor.value === null) {
      const rendered = renderedAgentMs(unreadList.value)
      if (rendered > 0) awayCursor.value = rendered
    }
    scheduleRecountNewBelow()
  } else clearAway()
  // 最近一次滚动之后是否仍紧贴底部（4px 容差）：大小变化时是否重新贴底只看它（lib/stickBottom.ts）
  pinnedAtBottom = isPinnedAtBottom({ scrollHeight, scrollTop, clientHeight })

  // 向上滚动触顶或接近顶部 (scrollTop < 250px) 时自动无感加载更早轮次
  if (scrollTop < 250 && hasMoreEarlierRounds.value && !isLoadingEarlier.value) {
    loadEarlierRounds()
  }

  // 停在底部才计「看过了」的时间；离开底部就取消（E-c2）
  previewUnread.touch()

  // 末尾还有没渲染的块：用户向上够到插入点附近就不等空闲、立刻补齐（#169 第三期；补齐完成后 tailStart 为 0，这里一次比较就返回）。
  // 只看向上的滚动（#287）：点「展开更多」之后往下读新展开的内容、或浏览器的滚动锚定在补齐之后补偿位移，都是 scrollTop 变大，
  // 不是在向插入点够——它们不该再引出一批（否则点一次就连环展开，「一次只补一批」的承诺落空）
  // 诊断开关 tailfill 关着（#290，?rm_diag=off 之后才走这里）：#287 之前的做法——每次滚动都探测
  const movedUp = !TAIL_BOUNDED || tailLastScrollTop < 0 || scrollTop < tailLastScrollTop - 0.5
  tailLastScrollTop = scrollTop
  if (DIAG) diagScrollCrumb(chatScrollContainer.value)
  if (tailStart.value > 0 && movedUp) probeTailFill()
}

defineExpose({
  scrollToBottom,
  scrollByDelta,
  scrollToSession
})
</script>

<template>
  <!-- Middle Conversation Area（pv-list：下面的作用域样式靠它给 Markdown 内嵌图补底色） -->
  <div class="pv-list flex-1 overflow-hidden relative">
    <!--
      一个间隙里的条目：按 groupBlocks 分好的块依次渲染。连续的可叠卡片成一摞（默认收起，点开看全部），
      其余各自单独一块——您的话、智能体的话、还没答复的提问 / 授权、恢复胶囊永远摊开。
      在「轮次之间」与「末尾」两处用 <ReuseGap> 渲染，这里只定义一次。
    -->
    <DefineGap v-slot="{ blocks, cv }">
      <!-- 每一块外包一层只带标记的 div（key / 种类 / 提交时间）：e2e 与排障据此核对「整条流是不是按提交时间排的」；摞取第一张卡的时间 -->
      <!-- 同一个根节点上再挂 data-rail-*（种类 / 状态 / 标题 / 时间）：右侧轨据此量位置、画刻度（#120 阶段 2） -->
      <template v-for="block in blocks" :key="block.key">
      <!-- 日期分隔（E-b）：新的一天的第一个条目前面；轮次里面的块不在 dayMarks 里，所以不会出现 -->
      <PreviewDateSeparator v-if="dayMarks[block.key]" :label="dayMarks[block.key]" />
      <!-- 以下为新消息（E-c2）：这一块（或这一摞）里有第一条晚于进入时已读游标的 Agent 消息 -->
      <PreviewUnreadDivider v-if="unreadMarkKey === block.key" />
      <div
        :data-timeline-key="block.key"
        :data-timeline-kind="block.type === 'stack' ? 'stack' : block.entry.kind"
        :data-timeline-at="block.type === 'stack' ? block.entries[0].at : block.entry.at"
        v-bind="railDomAttrs(railMetaOfBlock(block))"
        :class="noticeCvClass(liveNotices, block, cv)"
      >
        <!-- 没有正文的事件（任务进展 / 已处理的提问与决策 / 告警 / 恢复胶囊 / 卡片摞）都是 32px 的事件行（#120 · D-273 阶段 C2） -->
        <CardStack
          v-if="block.type === 'stack'"
          :entries="block.entries"
          :expanded="expandedStacks.has(block.key)"
          @toggle="toggleStack(block.key)"
        >
          <template #card="{ entry }">
            <TimelineCardEntry :entry="entry" />
          </template>
        </CardStack>
        <!-- 您的追加（D-212 的追加指令收件箱）：靠右的统一消息卡，状态由卡片自己按慢速时钟算（#120 · D-273 阶段 C；#287 不再由这里传） -->
        <PreviewInboxCard
          v-else-if="block.entry.kind === 'inbox'"
          :q="block.entry.q"
          @revoke="emit('revoke-queued', block.entry.q.id)"
        />
        <CapsuleMarker
          v-else-if="block.entry.kind === 'capsule'"
          :capsule="block.entry.capsule"
          :expanded="expandedCapsules.has(block.entry.capsule.revision)"
          :time-text="formatDateTimeCustom(block.entry.capsule.created_at)"
          :anchor-turn="turnNumberOfSession(block.entry.capsule.basis?.anchor_session_id)"
          @toggle="toggleCapsule(block.entry.capsule.revision)"
          @jump="scrollToSession(block.entry.capsule.basis?.anchor_session_id || '')"
          @copy="copyText"
        />
        <!-- 进度通知是正文，不折叠：套统一消息卡（#120 · D-273 阶段 B）；其余没有正文的卡片走事件行 -->
        <PreviewNoticeCard v-else-if="block.entry.kind === 'notice'" :entry="block.entry" />
        <!-- 分支会话（#236）：主会话 ↔ 分支的话（具名卡，写明是谁说的）与分支建立 / 结束事件行 -->
        <PreviewBranchCard
          v-else-if="block.entry.kind === 'branch'"
          :entry="block.entry"
          :workflow-id="branchWorkflowId"
          :titles="branchStore.titlesFor(branchWorkflowId)"
        />
        <!-- 还要您处理的提问 / 计划确认：统一消息卡，作答区在卡里（#120 · D-273 阶段 C3）；答复 / 忽略后条目变成已处理，下一帧起走下面的事件行 -->
        <PreviewConfirmCard
          v-else-if="block.entry.kind === 'confirm' && needsAnswer(block.entry.item)"
          :item="block.entry.item"
          :workflow-id="confirmStore.workflowId"
        />
        <TimelineCardEntry v-else :entry="block.entry" />
      </div>
      </template>
    </DefineGap>

    <!-- Scrollable Conversation Feed -->
    <div
      ref="chatScrollContainer"
      class="h-full overflow-y-auto max-md:overflow-x-hidden px-3 sm:px-8 py-4 sm:py-6 space-y-6 sm:space-y-8 transition-[padding] duration-150 no-scrollbar scrollbar-none"
      :class="props.hasDraftImages ? 'pb-28 sm:pb-32' : 'pb-14 sm:pb-16'"
      @scroll="handleScroll"
      @wheel.passive="onWheelIntent"
      @touchstart.passive="onTouchStartIntent"
      @touchmove.passive="onTouchMoveIntent"
    >
      <!--
        整表还没到（#186 Q117 a）：只画骨架。简略列表里的几个壳不画（见 FeedbackView 的 timelineWaiting）：整表到达后版面一下长高数万像素再贴底，
        用户会先看到一屏无关内容然后整页跳走。骨架撑满视口高度，整表到达那一刻整块换成最近一段并贴好底，不产生版面位移。
      -->
      <div
        v-if="props.loading"
        data-testid="pv-skeleton"
        role="status"
        aria-busy="true"
        aria-label="正在载入会话"
        class="max-w-4xl mx-auto min-h-[60vh] space-y-8 sm:space-y-10 pr-2 sm:pr-6 animate-pulse motion-reduce:animate-none"
      >
        <div v-for="n in 3" :key="n" class="space-y-3 rounded-xl border border-border/40 bg-card/30 p-4 sm:p-5">
          <div class="flex items-center gap-2">
            <div class="h-3 w-16 rounded bg-muted/60"></div>
            <div class="h-3 w-24 rounded bg-muted/40"></div>
          </div>
          <div class="h-3 w-11/12 rounded bg-muted/50"></div>
          <div class="h-3 w-9/12 rounded bg-muted/50"></div>
          <div class="h-3 w-7/12 rounded bg-muted/40"></div>
        </div>
      </div>

      <!-- Empty State -->
      <div
        v-else-if="props.conversationRounds.length === 0 && timelineEntries.length === 0"
        class="flex flex-col items-center justify-center min-h-[50vh] text-center p-8 space-y-3"
      >
        <Inbox class="w-12 h-12 text-muted-foreground stroke-[1.2]" />
        <h3 class="text-sm font-semibold text-foreground">暂无交互对话</h3>
        <p class="text-xs text-muted-foreground max-w-sm">
          当 AI 客户端发起方案反馈请求时，多轮对话将在此实时呈现。
        </p>
      </div>

      <!-- Multi-turn Conversation Messages (支持无感向上滚动分页渲染) -->
      <div v-else ref="columnRef" data-testid="pv-column" class="max-w-4xl mx-auto space-y-8 sm:space-y-10 pr-2 sm:pr-6">
        <!-- 顶部无感加载触发哨兵 / 历史起点标识 -->
        <div
          v-if="hasMoreEarlierRounds"
          ref="topSentinelRef"
          class="h-6 w-full flex items-center justify-center py-2 text-muted-foreground/40 text-[10px] font-mono pointer-events-none"
        >
          <span v-if="isLoadingEarlier" class="animate-pulse">正在载入更早历史对话...</span>
        </div>
        <div
          v-else-if="props.conversationRounds.length > 3"
          class="flex items-center justify-center gap-2 py-3 text-[11px] font-mono text-muted-foreground/50 select-none"
        >
          <div class="h-[1px] w-12 bg-border/40"></div>
          <span>已载入全部 {{ props.conversationRounds.length }} 轮历史对话</span>
          <div class="h-[1px] w-12 bg-border/40"></div>
        </div>

        <!--
          轮次组：本轮卡片 + 落在它之前的恢复胶囊 / 「期间有新提交」分隔条。
          组内间距由 space-y-3 统一给出，组与组之间由外层 space-y-8/10 给出。
          不要再用负外边距去「拉近」它们：Tailwind v4 的 space-y 写的是 margin-block-end，
          负的 mb 会把它覆盖掉，结果就是胶囊压在下一轮的标题上。
        -->
        <div
          v-for="(session, gi) in displayedConversationRounds"
          :key="session.session_id"
          class="space-y-3"
          :class="gi < cvCutoff && !boundaryRounds.has(session.session_id) ? 'pv-cv' : undefined"
          data-testid="turn-group"
        >
        <!--
          轮次之间的所有条目（您的追加 / 智能体的进度通知 / 任务进展卡 / 确认与授权卡 / 文档决策汇总 / 恢复胶囊）：
          合并成一条按提交时间排序的流再渲染；连续的卡片叠成一摞（#52 / #105）。
        -->
        <ReuseGap :blocks="timelineBlocks[session.session_id] || []" />
        <!-- 日期分隔（E-b）：这一轮是新的一天的第一个条目时，画在它（以及它的「期间有新提交」分隔条）前面 -->
        <PreviewDateSeparator v-if="dayMarks[session.session_id]" :label="dayMarks[session.session_id]" />
        <!-- 期间有新提交：相邻两轮都带哈希且不同才出现 -->
        <div
          v-if="anchorDividers[session.session_id]"
          class="flex items-center gap-2 select-none"
          data-testid="anchor-divider"
        >
          <div class="h-px flex-1 bg-border/60"></div>
          <button
            type="button"
            class="inline-flex items-center gap-1.5 px-2 py-0.5 rounded-full border border-border/70 bg-muted/40 hover:bg-muted text-[10px] sm:text-[11px] font-mono text-muted-foreground hover:text-foreground cursor-pointer transition-colors"
            :title="`点击复制 ${gitLogRangeCommand(anchorDividers[session.session_id].from, anchorDividers[session.session_id].to)}`"
            @click="copyCommand(gitLogRangeCommand(anchorDividers[session.session_id].from, anchorDividers[session.session_id].to), 'git log 命令')"
          >
            <GitCompareArrows class="w-3 h-3 shrink-0" />
            <span>期间有新提交</span>
            <span class="text-foreground/80">{{ shortHash(anchorDividers[session.session_id].from) }} → {{ shortHash(anchorDividers[session.session_id].to) }}</span>
          </button>
          <div class="h-px flex-1 bg-border/60"></div>
        </div>
        <!-- 以下为新消息（E-c2）：这一轮（汇报本身，或夹在提问与回复之间的 Agent 条目）是第一条晚于进入时已读游标的 Agent 消息 -->
        <PreviewUnreadDivider v-if="unreadMarkKey === session.session_id" />
        <div
          :id="`session-${session.session_id}`"
          class="space-y-3 sm:space-y-4 py-2 transition-all rounded-md scroll-mt-6"
          :class="highlightedSessionId === session.session_id ? 'ring-2 ring-primary bg-primary/5' : ''"
          v-bind="railDomAttrs(railMetaOfRound(session))"
        >
          <!-- AI Message Turn (Proposal) -->
          <div class="space-y-2">
            <!--
              汇报卡（#120 · D-273 阶段 C）：经典的「轮次分隔条」与「AI 方案汇报」两段合成一张统一消息卡——
              头部：头像 · 汇报 · 标题 · 时间 · 状态 · ⋯（复制 / 删除此轮）；正文：Markdown 全文；脚注：交付锚点 · 会话号 · 引用 · 工作流 · 工作区路径。
              「删除此轮」的两段式确认（3.5 秒倒计时）与可撤销快照仍由这里执行，卡片只发 delete 事件、并知道确认进行到哪一步。
            -->
            <PreviewReportCard
              :session="session"
              :project-dir="formatSessionProjectDirectory(session)"
              :confirming-delete="confirmDeleteSessionId === session.session_id"
              @delete="handleDeleteSession(session)"
            />
            <!-- 本轮任务：这一轮创建 / 推进过的任务，可展开；这一轮没碰过任务时不出现 -->
            <SessionTasks :session-id="session.session_id" />
          </div>

          <!-- 提问与回复之间发生的追加 / 通知 / 卡片：按时间夹在中间，不再统一排到整张卡之后（#118） -->
          <div v-if="(timelineBlocks[inRoundKey(session.session_id)] || []).length" class="space-y-3" data-testid="in-round-gap">
            <ReuseGap :blocks="timelineBlocks[inRoundKey(session.session_id)] || []" />
          </div>

          <!--
            您的确认回复（#120 · D-273 阶段 C）：靠右的统一消息卡（绿色「回复」），只在这一轮已被确认时出现；
            撤回只在智能体还没取走时可点（卡片脚注里的按钮），撤回动作由这里转成 revoke-session 事件。
            外面包一层带 data-rail-* 的 div：右侧轨据此给它画刻度，位置按「您提交回复的时刻」。
          -->
          <div v-if="session.status === 'completed'" v-bind="railDomAttrs(railMetaOfReply(session, replySentAt(session)))">
            <PreviewReplyCard
              :session="session"
              :turn="getSessionTurnNumber(session)"
              @revoke="emit('revoke-session', session.session_id)"
            />
          </div>

          <!-- Cancelled or Expired Notice -->
          <div v-else-if="session.status === 'cancelled' || session.status === 'timeout'" class="pl-2 sm:pl-8 text-xs text-muted-foreground italic flex items-center gap-1.5 py-1">
            <AlertCircle class="w-3.5 h-3.5" />
            <span>本轮交互已关闭（{{ sessionStatusBadge(session.status).label }}）</span>
          </div>
        </div>
        </div>

        <!-- 比所有轮次都新的条目落在时间线末尾（同样是一条按提交时间排序的流） -->
        <!--
          渐进渲染（#169 第三期）：data-tail-total = 末尾一共多少块，data-tail-hidden = 还有多少块（最早的那些）没渲染，补齐完成为 0；
          e2e 与基准脚本据此等「补齐完成」，不要在这里用 v-if / v-show 隐藏内容。
        -->
        <div
          v-if="tailBlocks.length > 0"
          class="space-y-3"
          data-testid="timeline-tail"
          :data-tail-total="tailBlocks.length"
          :data-tail-hidden="tailStart"
        >
          <!--
            有界前瞻（#287）：末尾很长时只展开最新的那一段（视口上方约两屏），更早的在用户向上够到时自动展开；
            这条细条告诉用户「还有更早的、没展开」，并给出手动展开的入口（展开更多 = 一批；全部展开 = 一路补到头，浏览器自带的 Ctrl+F 想搜整条时间线时用）。
            它不带 data-timeline-key / data-rail-kind：不是时间线上的条目，不进右侧轨，也不当作「已渲染的第一块」。
          -->
          <!-- 诊断开关 tailbar（#290）：默认开（#296 / #317）；?rm_diag=off 关掉 = 没有这条细条，与 #287 之前一致 -->
          <div
            v-if="TAIL_BAR && tailStart > 0"
            ref="tailMarkerRef"
            class="flex flex-wrap items-center justify-center gap-x-3 gap-y-1.5 rounded-xs border border-dashed border-border/70 bg-muted/30 px-3 py-1.5 font-mono text-[11px] text-muted-foreground"
            data-testid="tail-unexpanded"
            :data-hidden-blocks="tailStart"
            :data-hidden-entries="tailHiddenEntries"
          >
            <span v-if="tailExpandAll" class="animate-pulse" data-testid="tail-expanding">正在展开更早的 {{ tailHiddenEntries }} 条……</span>
            <template v-else>
              <span>更早还有 {{ tailHiddenEntries }} 条未展开（向上滚动会自动展开）</span>
              <button
                type="button"
                class="cursor-pointer select-none rounded-xs border border-border/80 px-2 py-0.5 transition-colors hover:border-primary/50 hover:text-foreground"
                data-testid="tail-expand"
                @click="expandTailMore"
              >展开更多</button>
              <button
                type="button"
                class="cursor-pointer select-none rounded-xs border border-border/80 px-2 py-0.5 transition-colors hover:border-primary/50 hover:text-foreground"
                data-testid="tail-expand-all"
                @click="expandTailAll"
              >全部展开</button>
            </template>
          </div>
          <!-- cv 要写成 :cv="true"：createReusableTemplate 的 ReuseGap 没有声明属性，裸写 cv 传进去的是空串（假值），通知卡一条都不会套 -->
          <ReuseGap :blocks="visibleTailBlocks" :cv="true" />
        </div>

        <!--
          底部留白：space-y 在它上面加一段间距，最后一条与输入区之间留出呼吸空间。
          以前它还是 scrollIntoView 的锚点（D-142），#186 C1 起贴底只写 scrollTop = scrollHeight——scrollIntoView 把位置挪到锚点而不是真正的底部，
          紧跟着的 scrollTop 又把它挪回去，每次两次强制版面、没有净位移；元素本身保留，版面不变。
        -->
        <div class="h-0 w-full pointer-events-none opacity-0" aria-hidden="true"></div>
      </div>
    </div>

    <!--
      右侧轨（#120 阶段 2；取代了原先经典列表的微缩轴）：列表里每个带 data-rail-* 的条目在轨上都有一道刻度，
      位置按真实位置等比缩放、长度与颜色按类型 / 状态；点击跳转、悬停看标题；内容不足 1.5 屏时自己隐藏（桌面宽度才有）。
    -->
    <PreviewTimelineRail
      v-if="!props.loading && (props.conversationRounds.length > 0 || timelineEntries.length > 0)"
      :scroll-el="chatScrollContainer"
      :has-earlier="hasMoreEarlierRounds"
      :loading-earlier="isLoadingEarlier"
      :has-draft-images="props.hasDraftImages"
      @jump="onRailJump"
      @load-earlier="loadEarlierRounds"
    />

    <!--
      待确认的重点通知摘要条（#275）：顶部居中的一粒药丸「N 条重点通知待确认 · 跳到最早一条」，只在有待确认时出现。
      不论你滚到哪里都看得到，点一下滚到最早那一条（卡片自己会闪一下）；在卡片上滑动确认后条数实时减少，清零后摘要条消失。
      与底部的「新消息」药丸互不影响（一上一下）；z 比搜索面板低，开着搜索时让位给它。
    -->
    <div
      v-if="!props.loading && pendingKeyNotices.length > 0"
      class="absolute top-2 left-1/2 z-30 w-max max-w-[92%] -translate-x-1/2 select-none"
      role="status"
      data-testid="key-notice-bar"
    >
      <button
        type="button"
        class="flex max-w-full cursor-pointer items-center gap-2 rounded-full border border-amber-600/40 bg-amber-50 px-3.5 py-1.5 text-xs font-medium text-amber-900 shadow-float transition-colors hover:bg-amber-100 pointer-coarse:py-2.5 dark:border-amber-400/40 dark:bg-amber-950/85 dark:text-amber-100 dark:hover:bg-amber-900/85"
        title="跳到最早一条待确认的重点通知"
        data-testid="key-notice-bar-jump"
        @click="jumpToEarliestKeyNotice"
      >
        <BellRing class="size-3.5 shrink-0" aria-hidden="true" />
        <span class="truncate">{{ keyNoticeBarText(pendingKeyNotices.length) }} · 跳到最早一条 ↓</span>
      </button>
    </div>

    <!-- Floating New Message Notification Pill (当用户在查看历史且收到新轮次时，在底部居中弹出，高度适度上浮避免压住悬浮快捷按钮) -->
    <Transition
      enter-active-class="transition duration-200 ease-out"
      enter-from-class="opacity-0 translate-y-3 scale-95"
      enter-to-class="opacity-100 translate-y-0 scale-100"
      leave-active-class="transition duration-150 ease-in"
      leave-from-class="opacity-100 translate-y-0 scale-100"
      leave-to-class="opacity-0 translate-y-3 scale-95"
    >
      <div
        v-if="unreadNewMessagesCount > 0"
        class="absolute bottom-12 sm:bottom-14 left-1/2 -translate-x-1/2 w-max max-w-[92%] z-40 select-none pointer-events-auto"
      >
        <button
          type="button"
          class="flex items-center gap-2 px-4 py-2 rounded-full bg-primary text-primary-foreground shadow-float hover:shadow-xl hover:opacity-95 font-medium text-xs font-mono cursor-pointer transition-all border border-primary-foreground/20 animate-bounce"
          @click="handleJumpToLatest"
          title="点击直达最新消息"
        >
          <Sparkles class="w-3.5 h-3.5" />
          <span>
            {{ newDynamicsText(unreadNewMessagesCount) }} · 点击直达最新 ↓
          </span>
        </button>
      </div>
    </Transition>

    <!-- 消息搜索（E-c1）：入口是会话区上方的「搜索消息」（MessageSearchLink）；点中结果后面板收成一行输入条，目标卡露出来 -->
    <PreviewSearchPanel
      v-if="previewSearch.open.value"
      :workflow-id="confirmStore.workflowId || currentWorkflowId || ''"
      @close="previewSearch.close()"
      @pick="jumpToHit"
    />
  </div>
</template>

<style scoped>
/*
  竖图底色统一（#120 阶段 1）：附件缩略图用 bg-muted，Markdown 内嵌图在这里补同一个底色（--muted 就是 bg-muted 的值，暗色主题自动跟着换）。
  作用域只限预览列表：不改共享的 markdownSafe / MarkdownRenderer，其它用到它们的地方保持原样。
*/
.pv-list :deep(.markdown-body img) {
  background-color: var(--muted);
}

/*
  历史轮次离屏跳过渲染（#158）：content-visibility:auto 让离开视口的轮次不参与样式 / 布局 / 绘制 / 命中测试；
  contain-intrinsic-size 的 auto 让浏览器记住每一轮渲染过的真实高度，没渲染过的先按 900px 占位。
  占位要等轮次真的靠近视口（约半屏以内）渲染了才会变成真实高度；右侧轨量位置时的强制布局只是临时算一遍，并不会让浏览器记住。
  几个要点：
  - content-visibility:auto 隐含 contain:layout style paint（渲染着的时候也一样）；其中 paint 会把画到轮次盒子外面的东西
    （高亮外框 ring-2、焦点环、阴影）削掉，overflow-clip-margin 把裁剪边放宽 8px，足够容下它们（Chrome 实测有效）；
  - 浏览器自带的页内查找、Tab 焦点、文字选择都不受影响（auto 跳过的内容仍可被找到 / 聚焦）；
  - 占位 → 真实的高度变化发生在视口上方时，靠浏览器的滚动锚定（overflow-anchor）补回去：向上滚动、向上载入、点击跳转都依赖它，
    useScrollSettle 的 settle / hold 补它补不了的几种情形。补不了的一种：锚定会选中「视口顶上露出一小截的占位盒子」做锚点，
    那个盒子自己晚一帧变高它是不补的——所以向上载入时紧挨着锚点的几轮豁免 pv-cv（boundaryRounds）、插入时就是真实高度。
    只在 Chrome 上验证过（e2e/preview-longlist.mjs 把 CPU 放慢 4 倍逐帧记录；ro/verify-preview-list.sh 用真实长会话再核对一遍）；
  - 只有同时支持 content-visibility 与 overflow-clip-margin 的浏览器才启用：不支持后者的会削掉外框，宁可不启用。
*/
@supports (content-visibility: auto) and (overflow-clip-margin: 1px) {
  .pv-cv {
    content-visibility: auto;
    contain-intrinsic-size: auto 900px;
    overflow-clip-margin: 8px;
  }
}

/*
  进度通知卡的离屏跳过渲染（#169，规则与取舍见 lib/noticeCv.ts）：同样的 content-visibility:auto，占位高度按一张通知卡的典型高度取 140px
  （渲染过的由浏览器记住真实高度）。轮次的 pv-cv 管不到末尾的通知流，而生产上一个工作流的末尾就有上百张通知卡。
  前提与 pv-cv 相同：要同时支持 content-visibility 与 overflow-clip-margin（右侧轨点击后的落点外框会被 paint 包含削掉，要放宽 8px）。
*/
@supports (content-visibility: auto) and (overflow-clip-margin: 1px) {
  .pv-cv-notice {
    content-visibility: auto;
    contain-intrinsic-size: auto 140px;
    overflow-clip-margin: 8px;
  }
}

/*
  右侧轨点击跳转后的落点提示（#120 阶段 2）：给目标条目的根节点短暂套一圈外框再淡出。
  轮次走原有的 ring 高亮（highlightedSessionId），这里只管其余条目（data-rail-flash 由 onRailJump 加上 / 去掉）。
*/
.pv-list :deep([data-rail-flash]) {
  animation: pv-rail-flash 1.6s ease-out 1;
  border-radius: 0.5rem;
}
@keyframes pv-rail-flash {
  0% {
    outline: 2px solid var(--ring);
    outline-offset: 3px;
    background-color: color-mix(in srgb, var(--ring) 10%, transparent);
  }
  100% {
    outline: 2px solid transparent;
    outline-offset: 3px;
    background-color: transparent;
  }
}
@media (prefers-reduced-motion: reduce) {
  .pv-list :deep([data-rail-flash]) {
    animation-duration: 0.01s;
  }
}
</style>
