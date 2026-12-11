<script setup lang="ts">
import { computed, nextTick, ref, watch, onMounted, onUnmounted } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import dayjs from 'dayjs'
import { useSessionStore } from '../stores/session'
import { useTaskStore } from '../stores/task'
import { useNotifyStore } from '../stores/notify'
import { useNotifyPrefsStore } from '../stores/notifyPrefs'
import { useThemeStore } from '../stores/theme'
import { useSettingsStore } from '../stores/settings'
import { useAuthStore } from '../stores/auth'
import { useTerminalStore } from '../stores/terminal'
import { useWorkItemStore } from '../stores/workItems'
import { useAgentStateStore } from '../stores/agentState'
import { useChatStore } from '../stores/chat'
import { useGlobalSearchStore } from '../stores/globalSearch'
import { useSearchContext } from '../composables/useSearchContext'
import { useBranchStore } from '../stores/branches'
import { arrangeBranchTree } from '../lib/branch'
import { useSidebarOrderStore } from '../stores/sidebarOrder'
import {
  orderKey,
  planDrop,
  planMove,
  siblingsOf,
  sortByManualOrder,
  summarizeAttentionEdges,
  type AttentionEdges,
  type AttentionLevel,
  type AttentionRow,
  type DisplayRow,
  type EdgeSummary,
  type MoveTo
} from '../lib/sidebarOrder'
import { useSidebarReorder } from '../composables/useSidebarReorder'
import { useSharedNow } from '../composables/useSessionTimer'
import { useSidebarSessionStatus } from '../composables/useSidebarSessionStatus'
import { keyNoticeCountOf } from '../lib/keyNotice'
import { workflowRoundStatus } from '../lib/newSession'
import SidebarCategoryBar from './sidebar/SidebarCategoryBar.vue'
import SidebarGroups from './sidebar/SidebarGroups.vue'
import SidebarProjects from './sidebar/SidebarProjects.vue'
import { summarizeCounts } from '../lib/workItems'
import { categoryForRoute, compactWorkSummary, matchesQuery, searchPlaceholder, type SidebarCategory } from '../lib/sidebarCategory'
import { displayRounds } from '../lib/workflowRounds'
import Button from './ui/button/Button.vue'
import Badge from './ui/badge/Badge.vue'
import ThemeAutoIcon from './ThemeAutoIcon.vue'
import ProjectSwitcher from './ProjectSwitcher.vue'
import {
  DropdownMenu,
  DropdownMenuTrigger,
  DropdownMenuContent,
  DropdownMenuItem
} from './ui/dropdown-menu'
import {
  MessageSquareCode,
  Layers,
  History,
  Sun,
  Moon,
  Laptop,
  Bell,
  BellMinus,
  BellOff,
  Volume2,
  VolumeX,
  Radio,
  Settings,
  Search,
  ScanSearch,
  Clock,
  FolderGit2,
  Workflow,
  Sparkles,
  Bot,
  Archive,
  Pin,
  PinOff,
  Edit2,
  Copy,
  Check,
  ChevronDown,
  ChevronRight,
  X,
  PanelLeftClose,
  Hash,
  ListChecks,
  MessageSquarePlus,
  Server,
  ArrowUp,
  ArrowDown,
  ArrowUpToLine,
  ArrowDownToLine,
  ArrowUpDown,
  GripVertical
} from 'lucide-vue-next'
import type { FeedbackSession, TaskSummary } from '../api/types'
import SidebarItemCard from './sidebar/SidebarItemCard.vue'
import RenameSessionDialog from './sidebar/RenameSessionDialog.vue'
import EditHostDialog from './sidebar/EditHostDialog.vue'
import NewSessionDialog from './sidebar/NewSessionDialog.vue'
import { toast } from 'vue-sonner'

export interface UnifiedItem {
  id: string
  type: 'feedback' | 'task'
  title: string
  subtitle?: string
  summary: string
  status: string
  created_at: string
  first_created_at?: string
  updated_at?: string
  project_directory?: string
  workflow_id?: string
  unread_count?: number
  revision?: number
  sequence?: number
  rounds_count?: number
  /** 该工作流最近一次带交付锚点的那轮所申报的提交哈希（从未申报过则为空）。 */
  latest_git_commit?: string
  raw: FeedbackSession | TaskSummary
}

const sessionStore = useSessionStore()
const taskStore = useTaskStore()
const notifyStore = useNotifyStore()
const notifyPrefs = useNotifyPrefsStore()
const themeStore = useThemeStore()
const settingsStore = useSettingsStore()
const authStore = useAuthStore()
const terminalStore = useTerminalStore()
const workStore = useWorkItemStore()
const agentStateStore = useAgentStateStore()
const workSummary = computed(() => summarizeCounts(workStore.globalCounts))
// 窄屏上任务清单入口只留名称与进行中的数量（一行不换行）；宽屏仍是完整概览
const workSummaryCompact = computed(() => compactWorkSummary(workStore.globalCounts))
const router = useRouter()
const route = useRoute()
const globalSearchStore = useGlobalSearchStore()
const searchContext = useSearchContext()

// ExecMesh 模式切换器只在服务端总闸开启（已设登录密码等）时出现；登录态确认后再读取，避免未登录时触发 401。
watch(
  () => authStore.isAuthenticated,
  ok => {
    if (ok) void terminalStore.loadStatus()
  },
  { immediate: true }
)

function handleOpenSettings() {
  emit('closeMobile')
  if (window.innerWidth < 768) {
    router.push({ path: '/settings', query: { module: 'relay' } })
  } else {
    settingsStore.openSettings()
  }
}

// 全局搜索（#266）：跨文档 / 任务 / 确认项 / 会话 / 群聊；快捷键 Ctrl+K 在 composables/useGlobalSearchShortcut.ts
function handleOpenGlobalSearch() {
  emit('closeMobile')
  globalSearchStore.open(searchContext())
}

function handleOpenWork() {
  emit('closeMobile')
  emit('openWork')
}

function handleOpenArchive() {
  emit('closeMobile')
  if (window.innerWidth < 768) {
    router.push('/archive')
  } else {
    emit('openArchive')
  }
}

const props = defineProps<{
  activeItemId?: string | null
  activeItemType?: 'feedback' | 'task' | null
  mobileOpen?: boolean
  collapsed?: boolean
  /** 右侧正在显示任务清单：此时侧栏里的会话都不应显示为选中。 */
  workActive?: boolean
  /** 右侧是群聊页：会话列表里没有选中项（任务清单入口也不高亮）。 */
  groupActive?: boolean
}>()

const emit = defineEmits<{
  (e: 'selectItem', item: UnifiedItem): void
  (e: 'openArchive'): void
  (e: 'openWork'): void
  (e: 'closeMobile'): void
  (e: 'toggleCollapse'): void
}>()

// 网页手动新建会话（#174）：底部工具栏的「新建会话」按钮打开弹窗；建好并关闭弹窗后进入新会话
const newSessionOpen = ref(false)

const searchQuery = ref('')

// 侧栏分类（#403）：会话 | 群聊 | 项目。点分类格只换下面的列表，不跳页、不收抽屉；打开某个页面（深链接、浏览器后退、点列表里的某一项）时
// 分类按路由对齐。所以它是侧栏自己的浏览状态，不进路由、不持久化（刷新后由当前页面决定）。
const category = ref<SidebarCategory>(categoryForRoute(route.name))
watch(
  () => route.name,
  name => {
    category.value = categoryForRoute(name)
  }
)

// Pinned Session IDs (localStorage managed)
const pinnedIds = ref<string[]>(JSON.parse(localStorage.getItem('relaymesh_pinned_ids') || '[]'))

function togglePin(id: string) {
  const idx = pinnedIds.value.indexOf(id)
  if (idx >= 0) {
    pinnedIds.value.splice(idx, 1)
  } else {
    pinnedIds.value.push(id)
  }
  localStorage.setItem('relaymesh_pinned_ids', JSON.stringify(pinnedIds.value))
}

function isPinned(id: string) {
  return pinnedIds.value.includes(id)
}

// Right Click Context Menu State
const contextMenu = ref<{
  visible: boolean
  x: number
  y: number
  item: UnifiedItem | null
}>({
  visible: false,
  x: 0,
  y: 0,
  item: null
})

const copiedNotice = ref(false)

function openContextMenu(e: MouseEvent, item: UnifiedItem) {
  e.preventDefault()
  e.stopPropagation()
  
  const menuWidth = 175
  const menuHeight = 340 // 含「上移 / 下移 / 移到最上 / 移到最下」四项（#318）
  let x = e.clientX
  let y = e.clientY
  
  if (typeof window !== 'undefined') {
    if (x + menuWidth > window.innerWidth) {
      x = Math.max(8, window.innerWidth - menuWidth - 8)
    }
    if (y + menuHeight > window.innerHeight) {
      y = Math.max(8, window.innerHeight - menuHeight - 8)
    }
  }
  
  contextMenu.value = {
    visible: true,
    x,
    y,
    item
  }
}

function closeContextMenu() {
  contextMenu.value.visible = false
}

function handleContextPin() {
  if (contextMenu.value.item) {
    togglePin(contextMenu.value.item.id)
  }
  closeContextMenu()
}

const renameDialogOpen = ref(false)
const renamingItem = ref<UnifiedItem | null>(null)
const copiedNoticeText = ref('Workflow ID 已复制到剪贴板')

function handleContextRename() {
  const item = contextMenu.value.item
  closeContextMenu()
  if (!item || item.type !== 'feedback') return
  renamingItem.value = item
  renameDialogOpen.value = true
}

// 编辑主机（#299）：为一个会话固定主机，或清除固定。只有有工作流编号的会话才有「主机」可固定
const editHostOpen = ref(false)
const editHostItem = ref<UnifiedItem | null>(null)

function handleContextEditHost() {
  const item = contextMenu.value.item
  closeContextMenu()
  if (!item || item.type !== 'feedback' || !item.workflow_id) return
  editHostItem.value = item
  editHostOpen.value = true
}

async function handleRenameSubmit(newTitle: string) {
  if (!renamingItem.value) return
  try {
    await sessionStore.renameSession(renamingItem.value.id, newTitle)
    toast.success('工作流名称已成功修改')
  } catch (err: any) {
    toast.error(`重命名失败: ${err?.message || '未知错误'}`)
  }
}

async function handleContextArchive() {
  const item = contextMenu.value.item
  closeContextMenu()
  if (!item || item.type !== 'feedback') return
  // 已归档的会话不在这份列表里（取消归档在整页的归档库里做），所以这里只有「归档」
  if (confirm(`确认归档 "${item.title}"？`)) {
    await sessionStore.archiveSession(item.id)
  }
}

async function handleContextCopyId() {
  const item = contextMenu.value.item
  closeContextMenu()
  if (!item) return
  const hasWf = Boolean(item.workflow_id)
  const idToCopy = item.workflow_id || item.id
  copiedNoticeText.value = hasWf ? 'Workflow ID 已复制到剪贴板' : '会话 ID 已复制到剪贴板'
  try {
    await navigator.clipboard.writeText(idToCopy)
    copiedNotice.value = true
    setTimeout(() => { copiedNotice.value = false }, 2000)
  } catch (err) {
    console.error('Copy failed', err)
  }
}

async function handleContextCopyDirectory() {
  const item = contextMenu.value.item
  closeContextMenu()
  if (!item) return
  const dir = formatItemProjectDirectory(item)
  try {
    await navigator.clipboard.writeText(dir)
    copiedNotice.value = true
    setTimeout(() => { copiedNotice.value = false }, 2000)
  } catch (err) {
    console.error('Copy failed', err)
  }
}

// 全部条目（含已归档），还没排序：排序由下面的 allItems 决定（手动顺序，或手动顺序还没生效时的旧规则）。
const unsortedItems = computed<UnifiedItem[]>(() => {
  const items: UnifiedItem[] = []

  // 1. Feedback sessions: 按 workflow_id (若无则以 session_id) 聚合展示，实现一个 Workflow 对应侧边栏一个统一条目
  const feedbackGroups = new Map<string, FeedbackSession[]>()
  
  // 合并全量 sessions 与当前 pending 的 currentSession，确保 pending 活跃轮次即使在未全量刷新时也与对应 Workflow 完美融为一体
  const allFeedbackList: FeedbackSession[] = [...sessionStore.sessions]
  if (sessionStore.currentSession) {
    const idx = allFeedbackList.findIndex(s => s.session_id === sessionStore.currentSession!.session_id)
    if (idx >= 0) {
      allFeedbackList[idx] = sessionStore.currentSession
    } else {
      allFeedbackList.unshift(sessionStore.currentSession)
    }
  }

  // 已归档的会话不混在日常列表里（#403 起侧栏不再有「已归档」芯片，入口在列表尾部的「已归档的会话」与底部归档图标，整页的归档库里可取消归档）；
  // 它们仍进这份全量条目：手动顺序的键要覆盖到它们，取消归档后回到原来的位置
  const archivedGroups = new Map<string, FeedbackSession[]>()
  for (const s of allFeedbackList) {
    const bucket = s.status === 'archived' ? archivedGroups : feedbackGroups
    const key = s.workflow_id || s.session_id
    if (!bucket.has(key)) {
      bucket.set(key, [])
    }
    bucket.get(key)!.push(s)
  }

  for (const [key, group] of [...feedbackGroups.entries(), ...archivedGroups.entries()]) {
    // 找出该工作流下创建时间最新的 session 作为展示基准
    const sorted = [...group].sort((a, b) => new Date(b.created_at).getTime() - new Date(a.created_at).getTime())
    const latest = sorted[0]
    const earliest = sorted[sorted.length - 1]
    // 在已按时间倒序排列的 sorted 数组上检索最新 pending 轮次，避免未排序数组检索隐患 (D-142)
    const pendingSession = sorted.find(s => s.status === 'pending')

    // 如果有 pending 轮次，状态直接更新为 pending，且倒计时/在线状态与操作优先绑定 pendingSession
    const activeSess = pendingSession || latest

    items.push({
      id: key,
      type: 'feedback',
      title: latest.title || (latest.workflow_id ? `工作流: ${latest.workflow_id}` : '方案反馈会话'),
      subtitle: latest.workflow_id || latest.project_directory,
      summary: latest.summary || '',
      status: pendingSession ? 'pending' : latest.status,
      created_at: latest.created_at,
      first_created_at: earliest?.created_at || latest.created_at,
      updated_at: latest.updated_at,
      project_directory: latest.project_directory,
      workflow_id: latest.workflow_id,
      // 轮数取整个工作流的总数（服务端聚合）：列表只带最新一批会话行，老工作流在列表里往往只有一行（#173）
      rounds_count: displayRounds(sessionStore.workflowRounds[key], group.length),
      latest_git_commit: sorted.find(s => s.git_commit)?.git_commit || undefined,
      raw: activeSess
    })
  }

  // 2. Tasks
  for (const t of taskStore.tasks) {
    const taskCreatedAt = (t as any).created_at || t.updated_at || new Date().toISOString()
    items.push({
      id: t.task_id,
      type: 'task',
      title: t.title || t.task_id,
      subtitle: `Rev ${t.revision} · Seq ${t.report_sequence}`,
      summary: t.title ? `托管自驾工单: ${t.title}` : `托管自驾工单 (Rev ${t.revision})`,
      status: t.state,
      created_at: taskCreatedAt,
      first_created_at: taskCreatedAt,
      updated_at: t.updated_at,
      unread_count: t.unread_report_count,
      revision: t.revision,
      sequence: t.report_sequence,
      raw: t
    })
  }

  return items
})

// 旧的排序规则 (D-141)：置顶绝对优先 → 最新一轮所在的自然日（新的一天整体排上面）→ 同日按初次创建时间 → 最新一轮时间。
// #318 之后顺序改成「数据」（手动顺序，存在服务器上），这套规则只在手动顺序还没生效时使用：
// 升级当天、服务器上还没有顺序、读取失败又没有本机缓存——此时的排法与以前一字不差，不会让人先看到一次错乱。
function legacySort(items: UnifiedItem[]): UnifiedItem[] {
  return [...items].sort((a, b) => {
    const aPin = isPinned(a.id) ? 1 : 0
    const bPin = isPinned(b.id) ? 1 : 0
    if (aPin !== bPin) return bPin - aPin

    const aFirst = new Date(a.first_created_at || a.created_at).getTime()
    const bFirst = new Date(b.first_created_at || b.created_at).getTime()

    const aLatest = new Date(a.created_at).getTime()
    const bLatest = new Date(b.created_at).getTime()

    // 计算条目的活跃归属日 (以最新轮次为活跃归属日)
    const aDay = dayjs(a.created_at).startOf('day').valueOf()
    const bDay = dayjs(b.created_at).startOf('day').valueOf()

    // 跨自然日：较新一天的条目整体排在上方
    if (aDay !== bDay) {
      return bDay - aDay
    }

    // 同一自然日（当日内）：严格按照初次创建时间倒序排定物理排位，新消息/pending 严禁改变相对顺序（不从下向上跳转）
    if (aFirst !== bFirst) {
      return bFirst - aFirst
    }

    return bLatest - aLatest
  })
}

// ───────────────────────── 手动顺序（#318，D-470）─────────────────────────
// 顺序只被两件事改变：你拖动 / 用菜单移动，或者出现新会话（默认排在最上面）。日期、活跃度、待确认、状态都不再影响排位。
// 置顶仍是展示时的分组（本机偏好）：置顶的在前，两组各自保持手动顺序里的相对次序。
const orderStore = useSidebarOrderStore()
orderStore.bindItems(() => unsortedItems.value)

const allItems = computed<UnifiedItem[]>(() =>
  orderStore.active ? sortByManualOrder(unsortedItems.value, orderStore.keys, isPinned) : legacySort(unsortedItems.value)
)

// 升级当天：服务器上还没有手动顺序时，会话与任务都完整取到之后把当前排法（旧规则）写上去一次，之后旧规则不再参与排序
const orderInputsReady = computed(() => sessionStore.sessionsListLoaded && taskStore.tasksLoaded)
watch(
  [() => orderStore.loaded, () => orderStore.version, orderInputsReady],
  () => {
    void orderStore.trySnapshot(orderInputsReady.value)
  },
  { immediate: true }
)

// 新建会话弹窗关闭后进入新会话：走与点侧栏卡片同一条路径（FeedbackView 的 handleSelectItem 负责回到会话页、选中、滚到底部、
// 手机上收起抽屉）。占位会话在弹窗建好时就已补丁进列表，这里等一帧让侧栏条目算出来再找它。
async function handleNewSessionOpened(session: FeedbackSession) {
  await nextTick()
  const key = session.workflow_id || session.session_id
  const item = allItems.value.find(i => i.type === 'feedback' && i.id === key)
  if (item) emit('selectItem', item)
}

// 会话分类下的列表（#403）：只有一个分类——所有未归档的会话和托管自驾工单，原来的「待处理 / 工作流 / 托管自驾 / 已完成 / 已归档」芯片都没有了；
// 找待答复的会话靠卡上的状态与列表边缘的「在等你」提示条。搜索照旧。
const filteredItems = computed(() =>
  allItems.value.filter(item => {
    // 已归档的会话不进日常列表
    if (item.type === 'feedback' && item.status === 'archived') return false
    return matchesQuery(searchQuery.value, [item.title, item.summary, item.project_directory, item.id, item.workflow_id])
  })
)

// （条目的状态徽标与「我的状态」提示点由 SidebarItemCard 渲染，这里不再保留一份重复实现）

// 分支会话（#236）：活动分支缩进收在主会话下面（只有一层）。只在「分支和它的主会话都在过滤后的列表里」时挂靠；
// 主会话被过滤掉的分支按它自己的位置显示（仍带分支标记）；没有任何分支关系时列表一字不变。
const branchStore = useBranchStore()
const branchTree = computed(() => arrangeBranchTree(filteredItems.value, branchStore.index, branchStore.collapsed))
const listItems = computed(() => branchTree.value.items)
function isBranchItem(item: UnifiedItem): boolean {
  return item.type === 'feedback' && !!item.workflow_id && branchStore.index.byBranch.has(item.workflow_id)
}

// 动态增量/分批加载 (优化大量会话/工单下的渲染性能)
const visibleCount = ref(25)
const displayedItems = computed(() => {
  return listItems.value.slice(0, visibleCount.value)
})

watch(() => searchQuery.value, () => {
  visibleCount.value = 25
})

// 侧栏要显示各会话的未读数（#120 阶段 E-c2）：关注当前列表里能看到的工作流，由 conversation_updated 事件刷新。
const chatStore = useChatStore()
watch(
  () => displayedItems.value.filter(i => i.type === 'feedback' && i.workflow_id).map(i => i.workflow_id as string).join('\n'),
  ids => chatStore.watchSummaries(ids ? ids.split('\n') : []),
  { immediate: true },
)

function handleListScroll(e: Event) {
  const el = e.target as HTMLElement
  if (!el) return
  if (el.scrollHeight - el.scrollTop - el.clientHeight < 80) {
    if (visibleCount.value < listItems.value.length) {
      visibleCount.value = Math.min(visibleCount.value + 20, listItems.value.length)
    }
  }
  scheduleEdgeMeasure()
}

// ───────────────────────── 拖动排序与菜单移动（#318）─────────────────────────
// 只在会话分类下且没有搜索时可重排：搜索结果里的「兄弟」不完整，落点没有明确含义。
const canReorder = computed(() => orderStore.active && category.value === 'sessions' && !searchQuery.value.trim())

// 手机 / 粗指针：整张卡上的触摸要留给列表滚动与长按菜单（Android 的长按会触发 contextmenu），所以用「整理」模式显示把手，触摸只能从把手拖
const compactLayout = ref(false)
function refreshCompactLayout() {
  compactLayout.value = window.innerWidth < 768 || !!window.matchMedia?.('(pointer: coarse)').matches
}
const reorderMode = ref(false)
watch(canReorder, ok => {
  if (!ok) {
    reorderMode.value = false
    cancelDrag()
  }
})
watch(
  () => props.mobileOpen,
  open => {
    if (!open) reorderMode.value = false
  }
)

/** 点卡片：整理模式下不进会话（整理时手指常碰到卡片，进了会话抽屉就收起、整理被打断；点「完成」退出整理后恢复）。 */
function onSelectItem(item: UnifiedItem) {
  if (reorderMode.value) return
  emit('selectItem', item)
}

/** 嵌套在主会话下面的分支：它所挂靠的主会话的键（顶层行为 null）。 */
function nestedParentKeyOf(item: UnifiedItem): string | null {
  if (!branchTree.value.nested.has(item.id) || !item.workflow_id) return null
  const rel = branchStore.index.byBranch.get(item.workflow_id)
  return rel ? `feedback:${rel.parent_workflow_id}` : null
}

// 当前展示的全部行（含还没渲染进 25 条窗口的）：同级兄弟按它算
const displayRows = computed<DisplayRow[]>(() =>
  listItems.value.map(item => ({ key: orderKey(item), pinned: isPinned(item.id), parentKey: nestedParentKeyOf(item) }))
)

const listScroller = ref<HTMLElement | null>(null)
const listWrapper = ref<HTMLElement | null>(null)
const {
  drag: dragView,
  begin: beginDrag,
  cancel: cancelDrag
} = useSidebarReorder({
  scroller: () => listScroller.value,
  wrapper: () => listWrapper.value,
  enabled: () => canReorder.value,
  siblingsOf: key => siblingsOf(displayRows.value, key),
  commit: (key, slot) => {
    const op = planDrop(siblingsOf(displayRows.value, key), key, slot)
    if (op) orderStore.move(op)
  }
})

function handleDragStart(event: PointerEvent, item: UnifiedItem, source: 'card' | 'handle') {
  beginDrag(event, orderKey(item), item.title, source)
}

function isDraggingItem(item: UnifiedItem): boolean {
  return !!dragView.value?.active && dragView.value.key === orderKey(item)
}

// 右键菜单里的「上移 / 下移 / 移到最上 / 移到最下」：在同级兄弟里移动（与拖动同一套规则）
const contextMoves = computed(() => {
  const item = contextMenu.value.item
  if (!item || !canReorder.value) return null
  const key = orderKey(item)
  const siblings = siblingsOf(displayRows.value, key)
  const moves = {
    up: !!planMove(siblings, key, 'up'),
    down: !!planMove(siblings, key, 'down'),
    top: !!planMove(siblings, key, 'top'),
    bottom: !!planMove(siblings, key, 'bottom')
  }
  return moves.up || moves.down || moves.top || moves.bottom ? moves : null
})

function handleContextMove(to: MoveTo) {
  const item = contextMenu.value.item
  closeContextMenu()
  if (!item) return
  const key = orderKey(item)
  const op = planMove(siblingsOf(displayRows.value, key), key, to)
  if (op) orderStore.move(op)
}

// ───────────────────────── 看不见的「在等你」提醒（用户 #5364 备注）─────────────────────────
// 手动顺序不再把「在等你」的会话顶到前面，它们可能沉在列表下面、滚出可视区，甚至还没渲染进 25 条的窗口。
// 列表上 / 下边缘各有一个提示条：「↑ / ↓ N 个在等你」（没有等你的才退一步说「有新消息」）；点一下滚到最近的那个并闪一下。
// 只统计当前看不见的行；正在看的那一个不提醒。
const sharedNow = useSharedNow()
const sidebarStatus = useSidebarSessionStatus()
// 只在十秒的格子上取整：这里要的是「会话级状态」是不是「等待您」，不需要每秒重算一遍几百行
const attentionNow = computed(() => Math.floor(sharedNow.value / 10_000) * 10_000)

function attentionLevelOf(item: UnifiedItem, nowMs: number): AttentionLevel | null {
  if (isItemActive(item)) return null
  if (item.type === 'task') {
    if (item.status === 'waiting_for_feedback') return 'waiting'
    return (item.unread_count || 0) > 0 ? 'unread' : null
  }
  if (item.status === 'archived') return null
  if (item.workflow_id) {
    const status = sidebarStatus.statusFor(item.workflow_id, workflowRoundStatus(item.raw as { session_id?: string }, item.status), nowMs)
    if (status?.key === 'waiting') return 'waiting'
  } else if (item.status === 'pending') {
    return 'waiting'
  }
  if (keyNoticeCountOf(sessionStore.keyNoticeCounts, item.workflow_id) > 0) return 'waiting'
  if (chatStore.unreadOf(item.workflow_id) > 0) return 'unread'
  return null
}

const attentionLevels = computed(() => {
  const levels = new Map<string, AttentionLevel>()
  for (const item of listItems.value) {
    const level = attentionLevelOf(item, attentionNow.value)
    if (level) levels.set(orderKey(item), level)
  }
  return levels
})

const noEdges = (): AttentionEdges => ({
  above: { count: 0, waiting: 0, unread: 0, nearestKey: null, tone: null },
  below: { count: 0, waiting: 0, unread: 0, nearestKey: null, tone: null }
})
const edges = ref<AttentionEdges>(noEdges())
const sameEdge = (a: EdgeSummary, b: EdgeSummary) =>
  a.count === b.count && a.waiting === b.waiting && a.unread === b.unread && a.nearestKey === b.nearestKey && a.tone === b.tone

let edgeFrame: number | null = null
function scheduleEdgeMeasure() {
  if (edgeFrame !== null) return
  edgeFrame = requestAnimationFrame(() => {
    edgeFrame = null
    measureEdges()
  })
}

function measureEdges() {
  const el = listScroller.value
  let next = noEdges()
  if (el && attentionLevels.value.size > 0) {
    const area = el.getBoundingClientRect()
    const boxes = new Map<string, { top: number; bottom: number }>()
    for (const row of Array.from(el.querySelectorAll<HTMLElement>('[data-item-key]'))) {
      const r = row.getBoundingClientRect()
      boxes.set(row.dataset.itemKey as string, { top: r.top - area.top + el.scrollTop, bottom: r.bottom - area.top + el.scrollTop })
    }
    const rows: AttentionRow[] = listItems.value.map(item => {
      const key = orderKey(item)
      const box = boxes.get(key)
      return { key, level: attentionLevels.value.get(key) ?? null, top: box?.top ?? null, bottom: box?.bottom ?? null }
    })
    next = summarizeAttentionEdges(rows, el.scrollTop, el.scrollTop + el.clientHeight)
  }
  if (!sameEdge(edges.value.above, next.above) || !sameEdge(edges.value.below, next.below)) edges.value = next
}

watch([attentionLevels, listItems, visibleCount, () => !!dragView.value?.active], () => nextTick(scheduleEdgeMeasure))

function edgeText(edge: EdgeSummary, dir: 'above' | 'below'): string {
  const arrow = dir === 'above' ? '↑' : '↓'
  return edge.tone === 'waiting' ? `${arrow} ${edge.waiting} 个在等你` : `${arrow} ${edge.unread} 个有新消息`
}

function edgeTitle(edge: EdgeSummary, dir: 'above' | 'below'): string {
  const parts: string[] = []
  if (edge.waiting > 0) parts.push(`${edge.waiting} 个在等你`)
  if (edge.unread > 0) parts.push(`${edge.unread} 个有未读消息`)
  return `${dir === 'above' ? '上方' : '下方'}看不见的会话里有 ${parts.join('、')}，点击跳到最近的一个`
}

const flashKey = ref<string | null>(null)
let flashTimer: number | null = null

async function jumpToItem(key: string | null) {
  if (!key) return
  const index = listItems.value.findIndex(item => orderKey(item) === key)
  if (index < 0) return
  // 还没渲染进窗口的先把窗口撑到它
  if (index >= visibleCount.value) visibleCount.value = Math.min(listItems.value.length, index + 6)
  await nextTick()
  const scroller = listScroller.value
  const row = scroller && Array.from(scroller.querySelectorAll<HTMLElement>('[data-item-key]')).find(el => el.dataset.itemKey === key)
  if (!scroller || !row) return
  const area = scroller.getBoundingClientRect()
  const rect = row.getBoundingClientRect()
  const top = rect.top - area.top + scroller.scrollTop - (scroller.clientHeight - rect.height) / 2
  const reduceMotion = !!window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
  scroller.scrollTo({ top: Math.max(0, top), behavior: reduceMotion ? 'auto' : 'smooth' })
  flashKey.value = key
  if (flashTimer !== null) window.clearTimeout(flashTimer)
  flashTimer = window.setTimeout(() => {
    flashKey.value = null
    flashTimer = null
  }, 1400)
}

let edgeObserver: ResizeObserver | null = null

// 侧栏卡上的计时、状态都由 SidebarItemCard / SidebarItemTimer 自己订阅共享秒级时钟（#215），这里不再保留
// 一个每秒走一下、再当 prop 灌给每张卡的 now（那会让每张卡每秒都整张重画），也不再留已无人调用的旧计时 / 时间格式化函数。

function formatItemProjectDirectory(item: UnifiedItem): string {
  const dir = item.project_directory || item.subtitle || item.workflow_id || item.id
  const host = (item.raw as FeedbackSession)?.host_name || settingsStore.settings.hostName
  if (host && host.trim() && item.project_directory) {
    return `${host.trim()}:${item.project_directory}`
  }
  return dir
}

function isItemActive(item: UnifiedItem): boolean {
  if (props.workActive || props.groupActive) return false
  if (props.activeItemId && props.activeItemType) {
    if (props.activeItemType !== item.type) return false
    if (props.activeItemId === item.id) return true
    if (item.workflow_id && props.activeItemId === item.workflow_id) return true
    if (item.raw && (item.raw as FeedbackSession).session_id === props.activeItemId) return true
  }
  if (item.type === 'feedback') {
    // 侧边栏高亮焦点严格以 selectedSession（用户正在查看的条目）为真源，仅在未选定时回退
    const sel = sessionStore.selectedSession || sessionStore.currentSession
    if (!sel) return false
    const selKey = sel.workflow_id || sel.session_id
    return selKey === item.id || (item.workflow_id && sel.workflow_id === item.workflow_id) || sel.session_id === item.id
  }
  if (item.type === 'task') {
    return taskStore.currentTask?.task_id === item.id
  }
  return false
}

onMounted(async () => {
  // 手动顺序（#318）：读一次服务器上的顺序（之后靠实时事件与连上之后的补取保持新）；布局与列表尺寸变化时重算窗口 / 边缘提醒
  orderStore.ensureLoaded()
  refreshCompactLayout()
  window.addEventListener('resize', refreshCompactLayout)
  if (listScroller.value && typeof ResizeObserver !== 'undefined') {
    edgeObserver = new ResizeObserver(scheduleEdgeMeasure)
    edgeObserver.observe(listScroller.value)
  }
  scheduleEdgeMeasure()
  // 会话卡的会话级状态（#159）要用 Agent 状态（hook）：页头 / 工具栏没挂载的页面里也得有人去取一次；已取到过不会重复请求
  agentStateStore.ensureFresh()
  // 分支关系（#236）：侧栏的分支树要用；整表一次取回，同时只有一个在途请求，之后靠实时流校准。取不到就当没有分支（列表照旧）
  void branchStore.ensureLoaded()
  await Promise.all([
    // fresh:false：与布局 / 会话页同一时刻的挂载取数合并成一次请求（#177）
    sessionStore.fetchSessions(undefined, { fresh: false }),
    sessionStore.fetchCurrentSession({ fresh: false }),
    taskStore.fetchTasks(),
    workStore.refreshCounts()
  ])
  window.addEventListener('click', closeContextMenu)
})

onUnmounted(() => {
  window.removeEventListener('click', closeContextMenu)
  window.removeEventListener('resize', refreshCompactLayout)
  edgeObserver?.disconnect()
  edgeObserver = null
  if (edgeFrame !== null) cancelAnimationFrame(edgeFrame)
  if (flashTimer !== null) window.clearTimeout(flashTimer)
})
</script>

<template>
  <!-- Mobile Overlay Backdrop -->
  <Transition
    enter-active-class="transition-opacity ease-linear duration-200"
    enter-from-class="opacity-0"
    enter-to-class="opacity-100"
    leave-active-class="transition-opacity ease-linear duration-200"
    leave-from-class="opacity-100"
    leave-to-class="opacity-0"
  >
    <div
      v-if="props.mobileOpen"
      class="fixed inset-0 bg-black/60 backdrop-blur-xs z-40 md:hidden"
      @click="emit('closeMobile')"
    ></div>
  </Transition>

  <aside
    class="sidebar-container fixed inset-y-0 left-0 z-50 h-full h-[100dvh] flex flex-col bg-card/95 backdrop-blur-md md:static md:z-10 md:bg-muted/15 md:h-full shrink-0 select-none overflow-hidden border-r border-border/70"
    :class="[
      // 抽屉宽度（#403）：手机上占屏幕的 80%、最宽 26rem（360px 的屏 288px、400px 的屏 320px、430px 的屏 344px，平板竖屏封顶 416px）；
      // md 以上由 globals.css 的 .sidebar-container 固定宽度接管（max-w-none 放开上限）。
      'w-[80vw] max-w-[26rem] md:max-w-none',
      props.mobileOpen ? 'translate-x-0 shadow-float' : '-translate-x-full md:translate-x-0',
      props.collapsed ? 'is-collapsed' : ''
    ]"
  >
    <!-- 内层始终撑满侧栏自己的宽度：侧栏宽度恒定（折叠只动 margin-left），折叠 / 展开动画里内容不会重排；也避免了「内层比侧栏窄」造成的右侧空白。 -->
    <div class="w-full h-full flex flex-col shrink-0">
      <!-- 1. Top Brand & App Title (高度 h-14 与主工作区顶栏严格一致) -->
      <!-- 低高度的抽屉（手机横屏）里矮一点（h-11）：留给会话列表的高度更多；常驻侧栏（宽 ≥ 768）要与主区顶栏对齐，不变 -->
      <div class="h-14 low:max-md:h-11 px-3.5 border-b border-border/60 flex items-center justify-between shrink-0">
        <!-- 品牌区同时是项目切换器（RelayMesh | ExecMesh）：仅终端总闸开启时可切换，总闸关闭时与以前完全一致 -->
        <ProjectSwitcher @switched="emit('closeMobile')">
          <template #extra>
            <!-- SSE 实时流服务连接状态指示图标 (纯净指示服务本身健康度) -->
            <span
              class="inline-flex items-center justify-center cursor-help shrink-0"
              :title="`SSE 实时流服务: ${sessionStore.sseConnected ? '已连接 (LIVE)' : '未连接 (OFFLINE)'}`"
            >
              <Radio
                class="w-3 h-3 transition-colors duration-200"
                :class="[
                  sessionStore.sseConnected ? 'text-emerald-500 animate-pulse' : 'text-muted-foreground/40'
                ]"
              />
            </span>
          </template>
        </ProjectSwitcher>

        <div class="flex items-center gap-1 shrink-0">
          <!-- PC Collapsible Toggle Button (PC 端侧边栏折叠缩进按钮) -->
          <button
            type="button"
            class="p-1 rounded-xs text-muted-foreground hover:text-foreground hover:bg-muted/80 transition-colors hidden md:flex items-center justify-center cursor-pointer"
            title="折叠侧边栏"
            data-testid="sidebar-collapse"
            @click="emit('toggleCollapse')"
          >
            <PanelLeftClose class="w-4 h-4" />
          </button>

          <!-- Mobile Close Button -->
          <button
            type="button"
            class="p-1 rounded-sm text-muted-foreground hover:text-foreground md:hidden"
            @click="emit('closeMobile')"
          >
            <X class="w-4 h-4" />
          </button>
        </div>
      </div>

      <!-- 分类栏（#403）：会话 | 群聊 | 项目，三格等宽；点一格只换下面的列表，不跳页、不收抽屉（点列表里的某一项才进入页面） -->
      <SidebarCategoryBar v-model="category" />

      <!-- 任务清单入口：不是分类，是分类栏下面的一行紧凑入口（独立于会话的工作清单；常驻一句进度概览）。
           窄屏只留名称与进行中的数量，一行不换行（#403） -->
      <div class="px-2.5 pt-1.5 low:pt-1">
        <button
          type="button"
          class="w-full flex items-center gap-2 px-2.5 py-1.5 low:py-1 rounded-sm border text-xs transition-colors cursor-pointer"
          :aria-current="props.workActive ? 'page' : undefined"
          :class="props.workActive
            ? 'bg-primary/10 border-primary/30 text-foreground'
            : 'border-border/60 bg-background/60 text-muted-foreground hover:text-foreground hover:bg-muted/60'"
          title="任务清单：独立于会话的工作清单"
          data-testid="sidebar-work-entry"
          @click="handleOpenWork"
        >
          <ListChecks class="w-3.5 h-3.5 shrink-0" />
          <span class="font-medium whitespace-nowrap">任务清单</span>
          <span v-if="workSummary" class="ml-auto min-w-0 truncate whitespace-nowrap font-mono text-[10px] text-muted-foreground compact:hidden" data-testid="sidebar-work-summary">{{ workSummary }}</span>
          <span v-if="workSummaryCompact" class="ml-auto hidden min-w-0 truncate whitespace-nowrap font-mono text-[10px] text-muted-foreground compact:inline" data-testid="sidebar-work-summary-compact">{{ workSummaryCompact }}</span>
        </button>
      </div>

      <!-- 2. 搜索：按当前分类过滤下面的列表（会话 / 群聊 / 项目）；手机 / 粗指针在会话分类下多一个「整理」按钮（#403 起筛选芯片已去掉） -->
      <div class="p-2.5 low:py-1.5 border-b border-border/60 space-y-1.5">
        <div class="flex items-center gap-1.5">
          <div class="relative min-w-0 flex-1">
            <Search class="w-3.5 h-3.5 absolute left-2.5 top-2 text-muted-foreground" />
            <input
              v-model="searchQuery"
              type="text"
              :placeholder="searchPlaceholder(category)"
              data-testid="sidebar-search"
              class="w-full pl-7 pr-3 py-1 text-xs bg-background border border-border/70 rounded-sm focus:outline-none focus:ring-1 focus:ring-primary/30 placeholder:text-muted-foreground"
            />
          </div>
          <!-- 手机 / 粗指针：「整理」模式显示把手，触摸只能从把手拖（整张卡上的触摸留给滚动与长按菜单）。桌面直接拖卡片，不需要它 -->
          <button
            v-if="canReorder && compactLayout"
            type="button"
            class="inline-flex shrink-0 items-center gap-1 text-[10px] px-2 py-1.5 rounded-xs transition-all font-medium"
            :class="reorderMode ? 'bg-primary text-primary-foreground shadow-2xs' : 'text-muted-foreground hover:bg-muted/70'"
            data-testid="sidebar-reorder-toggle"
            :aria-pressed="reorderMode"
            title="整理顺序：显示把手，拖动把手调整会话的顺序"
            @click="reorderMode = !reorderMode"
          >
            <ArrowUpDown class="w-3 h-3" />{{ reorderMode ? '完成' : '整理' }}
          </button>
        </div>
        <!-- 顺序没能保存到服务器（网络 / 服务器错误）：已在本机生效，会自动重试（#318）。平时不占高度 -->
        <span
          v-if="category === 'sessions' && orderStore.unsynced"
          class="inline-flex items-center gap-1 text-[10px] px-1 py-0.5 text-amber-700 dark:text-amber-400"
          data-testid="sidebar-order-unsynced"
          title="会话顺序还没有保存到服务器：已在本机生效，会自动重试。重试用完仍失败时，再拖动一次即可重新保存。"
        >
          <i class="size-1.5 rounded-full bg-amber-500" aria-hidden="true" />顺序未同步
        </span>
      </div>

      <!-- 3. Scrollable Unified Sessions & Tasks List (支持动态分批加载，待确认会话在其专属卡片右侧提供精准取消) -->
      <!-- 外层 relative：拖动时的落点指示线、列表上 / 下边缘的「在等你」提示条都画在它上面，不随列表滚动（#318） -->
      <!-- 会话分类的列表区用 v-show：切到群聊 / 项目再切回来，滚动位置与边缘提醒的度量都还在 -->
      <div v-show="category === 'sessions'" ref="listWrapper" class="relative flex-1 min-h-0 flex flex-col">
      <div
        ref="listScroller"
        data-testid="sidebar-list"
        class="flex-1 min-h-0 overflow-y-auto p-2 space-y-1 no-scrollbar scrollbar-none"
        @scroll="handleListScroll"
      >
        <!-- 简略列表第一次取数还没结果：还不知道有没有会话，画几张占位卡而不是「暂无匹配」（#186 Q117 a 的延伸；取数失败也算有结果，回到空状态） -->
        <div
          v-if="filteredItems.length === 0 && !sessionStore.sessionsListSettled"
          data-testid="sidebar-skeleton"
          role="status"
          aria-busy="true"
          aria-label="正在载入会话列表"
          class="space-y-1 animate-pulse motion-reduce:animate-none"
        >
          <div v-for="n in 5" :key="n" class="rounded-md border border-border/40 bg-card/30 p-3 space-y-2">
            <div class="h-3 w-2/3 rounded bg-muted/60"></div>
            <div class="h-2.5 w-11/12 rounded bg-muted/40"></div>
            <div class="h-2.5 w-1/3 rounded bg-muted/40"></div>
          </div>
        </div>
        <div
          v-else-if="filteredItems.length === 0"
          class="p-6 text-center text-xs text-muted-foreground font-mono"
        >
          暂无匹配 Workflow 或工单
        </div>

        <SidebarItemCard
          v-for="item in displayedItems"
          :key="`${item.type}-${item.id}`"
          :item="item"
          :is-active="isItemActive(item)"
          :is-pinned="isPinned(item.id)"
          :nested="branchTree.nested.has(item.id)"
          :is-branch="isBranchItem(item)"
          :branch-count="branchTree.childCount.get(item.id)"
          :branch-collapsed="!!item.workflow_id && branchStore.collapsed.has(item.workflow_id)"
          :parent-key="nestedParentKeyOf(item) ?? undefined"
          :reorderable="canReorder"
          :reorder-mode="reorderMode"
          :dragging="isDraggingItem(item)"
          :flash="flashKey === orderKey(item)"
          @select="onSelectItem"
          @contextmenu="openContextMenu"
          @cancel="id => sessionStore.cancelSession(id)"
          @toggle-branches="branchStore.toggleCollapsed"
          @drag-start="handleDragStart"
        />

        <!-- 动态加载指示 (当列表较长时展示) -->
        <div
          v-if="listItems.length > 25"
          class="py-2.5 text-center text-[10px] font-mono text-muted-foreground"
        >
          <span v-if="visibleCount < listItems.length">
            正在动态加载更多 ({{ displayedItems.length }}/{{ listItems.length }})...
          </span>
          <span v-else class="opacity-60">
            已加载全部 {{ listItems.length }} 条记录
          </span>
        </div>

        <!-- 已归档的会话（#403）：原来的「已归档」芯片没了，入口放在列表尾部（底部工具栏的归档图标仍在）；取消归档在归档库里做 -->
        <button
          type="button"
          class="mt-1 flex w-full cursor-pointer items-center gap-2 rounded-sm px-2.5 py-1.5 text-[11px] text-muted-foreground transition-colors hover:bg-muted/50 hover:text-foreground"
          title="已归档会话库：查看、取消归档"
          data-testid="sidebar-archive-link"
          @click="handleOpenArchive"
        >
          <Archive class="size-3.5 shrink-0" />
          <span>已归档的会话</span>
          <ChevronRight class="ml-auto size-3.5 shrink-0 opacity-60" />
        </button>
      </div>

      <!-- 看不见的「在等你」提示条（#318，用户 #5364 备注）：手动顺序不再把在等你的会话顶到前面，沉下去 / 滚出可视区的由这里提醒；点一下滚到最近的那个。拖动中不显示 -->
      <div class="pointer-events-none absolute inset-x-0 top-1 z-10 flex justify-center">
        <button
          v-if="!dragView?.active && edges.above.count > 0"
          type="button"
          class="pointer-events-auto inline-flex items-center rounded-full border px-2.5 py-0.5 text-[10px] font-mono font-medium shadow-float cursor-pointer outline-none focus-visible:ring-1 focus-visible:ring-ring"
          :class="edges.above.tone === 'waiting'
            ? 'border-amber-600/60 bg-amber-100 text-amber-900 dark:border-amber-400/60 dark:bg-amber-950 dark:text-amber-200'
            : 'border-primary/40 bg-card text-primary'"
          data-testid="sidebar-edge-above"
          :data-tone="edges.above.tone ?? undefined"
          :title="edgeTitle(edges.above, 'above')"
          @click="jumpToItem(edges.above.nearestKey)"
        >
          {{ edgeText(edges.above, 'above') }}
        </button>
      </div>
      <div class="pointer-events-none absolute inset-x-0 bottom-1 z-10 flex justify-center">
        <button
          v-if="!dragView?.active && edges.below.count > 0"
          type="button"
          class="pointer-events-auto inline-flex items-center rounded-full border px-2.5 py-0.5 text-[10px] font-mono font-medium shadow-float cursor-pointer outline-none focus-visible:ring-1 focus-visible:ring-ring"
          :class="edges.below.tone === 'waiting'
            ? 'border-amber-600/60 bg-amber-100 text-amber-900 dark:border-amber-400/60 dark:bg-amber-950 dark:text-amber-200'
            : 'border-primary/40 bg-card text-primary'"
          data-testid="sidebar-edge-below"
          :data-tone="edges.below.tone ?? undefined"
          :title="edgeTitle(edges.below, 'below')"
          @click="jumpToItem(edges.below.nearestKey)"
        >
          {{ edgeText(edges.below, 'below') }}
        </button>
      </div>

      <!-- 拖动排序的落点指示线（#318）：放回原位 / 没有可去处时不画 -->
      <div
        v-if="dragView?.active && dragView.indicatorTop !== null"
        class="pointer-events-none absolute inset-x-2 z-20 -mt-px h-0.5 rounded-full bg-primary shadow-[0_0_0_1px_rgba(255,255,255,0.35)]"
        :style="{ top: `${dragView.indicatorTop}px` }"
        data-testid="sidebar-drop-indicator"
        aria-hidden="true"
      ></div>
      </div>

      <!-- 群聊 / 项目分类下的列表（#403）：与会话列表占同一块位置、同样的滚动区；搜索框里的词按当前分类过滤 -->
      <div
        v-if="category !== 'sessions'"
        class="flex-1 min-h-0 overflow-y-auto p-2 no-scrollbar scrollbar-none"
        data-testid="sidebar-category-list"
        :data-category="category"
      >
        <SidebarGroups v-if="category === 'groups'" :query="searchQuery" @navigate="emit('closeMobile')" />
        <SidebarProjects v-else :query="searchQuery" @navigate="emit('closeMobile')" />
      </div>

    <!-- Custom Context Menu for Session Items (Teleported to body to guarantee max z-index and zero clipping) -->
    <Teleport to="body">
      <div
        v-if="contextMenu.visible && contextMenu.item"
        class="fixed z-[9999] min-w-[165px] bg-popover/95 backdrop-blur-md border border-border shadow-float rounded-md p-1 text-xs text-foreground animate-in fade-in-80"
        :style="{ top: `${contextMenu.y}px`, left: `${contextMenu.x}px` }"
        @click.stop
      >
        <!-- 1. 置顶 / 取消置顶 -->
        <button
          type="button"
          class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-sm hover:bg-muted text-left transition-colors cursor-pointer"
          @click="handleContextPin"
        >
          <Pin v-if="!isPinned(contextMenu.item.id)" class="w-3.5 h-3.5 text-muted-foreground" />
          <PinOff v-else class="w-3.5 h-3.5 text-muted-foreground" />
          <span>{{ isPinned(contextMenu.item.id) ? '取消置顶' : '置顶' }}</span>
        </button>

        <!-- 1b. 手动顺序（#318）：在同级里移动（与拖动同一套规则）；只在「全部」且没有搜索时出现，没有可移动的方向时整组不画 -->
        <template v-if="contextMoves">
          <div class="h-[1px] bg-border/60 my-1"></div>
          <button
            v-if="contextMoves.top"
            type="button"
            class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-sm hover:bg-muted text-left transition-colors cursor-pointer"
            data-testid="context-move-top"
            @click="handleContextMove('top')"
          >
            <ArrowUpToLine class="w-3.5 h-3.5 text-muted-foreground" />
            <span>移到最上</span>
          </button>
          <button
            v-if="contextMoves.up"
            type="button"
            class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-sm hover:bg-muted text-left transition-colors cursor-pointer"
            data-testid="context-move-up"
            @click="handleContextMove('up')"
          >
            <ArrowUp class="w-3.5 h-3.5 text-muted-foreground" />
            <span>上移</span>
          </button>
          <button
            v-if="contextMoves.down"
            type="button"
            class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-sm hover:bg-muted text-left transition-colors cursor-pointer"
            data-testid="context-move-down"
            @click="handleContextMove('down')"
          >
            <ArrowDown class="w-3.5 h-3.5 text-muted-foreground" />
            <span>下移</span>
          </button>
          <button
            v-if="contextMoves.bottom"
            type="button"
            class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-sm hover:bg-muted text-left transition-colors cursor-pointer"
            data-testid="context-move-bottom"
            @click="handleContextMove('bottom')"
          >
            <ArrowDownToLine class="w-3.5 h-3.5 text-muted-foreground" />
            <span>移到最下</span>
          </button>
          <div class="h-[1px] bg-border/60 my-1"></div>
        </template>

        <!-- 2. 重命名 (仅 feedback) -->
        <button
          v-if="contextMenu.item.type === 'feedback'"
          type="button"
          class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-sm hover:bg-muted text-left transition-colors cursor-pointer"
          @click="handleContextRename"
        >
          <Edit2 class="w-3.5 h-3.5 text-muted-foreground" />
          <span>重命名</span>
        </button>

        <!-- 2b. 编辑主机（#299，仅有工作流编号的 feedback）：固定 / 清除这个会话归属的主机 -->
        <button
          v-if="contextMenu.item.type === 'feedback' && contextMenu.item.workflow_id"
          type="button"
          class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-sm hover:bg-muted text-left transition-colors cursor-pointer"
          data-testid="context-edit-host"
          @click="handleContextEditHost"
        >
          <Server class="w-3.5 h-3.5 text-muted-foreground" />
          <span>编辑主机…</span>
        </button>

        <!-- 3. 归档 (仅 feedback) -->
        <button
          v-if="contextMenu.item.type === 'feedback'"
          type="button"
          class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-sm hover:bg-muted text-left transition-colors cursor-pointer"
          @click="handleContextArchive"
        >
          <Archive class="w-3.5 h-3.5 text-muted-foreground" />
          <span>归档</span>
        </button>

        <div class="h-[1px] bg-border/60 my-1"></div>

        <!-- 4. 复制 ID（有 workflow_id 则为 Workflow ID，否则为会话 ID） -->
        <button
          type="button"
          class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-sm hover:bg-muted text-left transition-colors cursor-pointer"
          @click="handleContextCopyId"
        >
          <Workflow v-if="contextMenu.item.workflow_id" class="w-3.5 h-3.5 text-muted-foreground" />
          <Hash v-else class="w-3.5 h-3.5 text-muted-foreground" />
          <span>{{ contextMenu.item.workflow_id ? '复制 Workflow ID' : '复制会话 ID' }}</span>
        </button>

        <!-- 5. 复制工作区路径 (若存在) -->
        <button
          v-if="contextMenu.item.project_directory"
          type="button"
          class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-sm hover:bg-muted text-left transition-colors cursor-pointer"
          @click="handleContextCopyDirectory"
        >
          <FolderGit2 class="w-3.5 h-3.5 text-muted-foreground" />
          <span>复制工作区路径</span>
        </button>
      </div>
    </Teleport>

    <!-- 拖动排序中跟随指针的小标签（#318） -->
    <Teleport to="body">
      <div
        v-if="dragView?.active"
        class="pointer-events-none fixed z-[9998] flex max-w-[16rem] items-center gap-1.5 rounded-md border border-primary/50 bg-popover/95 px-2.5 py-1.5 text-xs font-mono shadow-float"
        :style="{ left: `${dragView.x + 14}px`, top: `${dragView.y + 10}px` }"
        data-testid="sidebar-drag-ghost"
        aria-hidden="true"
      >
        <GripVertical class="w-3 h-3 shrink-0 text-primary" />
        <span class="truncate">{{ dragView.title }}</span>
      </div>
    </Teleport>

    <!-- Copied Toast indicator -->
    <Teleport to="body">
      <div
        v-if="copiedNotice"
        class="fixed bottom-4 left-4 z-[9999] bg-foreground text-background text-xs px-3 py-1.5 rounded-sm shadow-float flex items-center gap-1.5 pointer-events-none"
      >
        <Check class="w-3.5 h-3.5" />
        <span>{{ copiedNoticeText }}</span>
      </div>
    </Teleport>

    <!-- 新建会话弹窗（#174） -->
    <NewSessionDialog v-model:open="newSessionOpen" @opened="handleNewSessionOpened" />

    <!-- Controlled Rename Dialog -->
    <RenameSessionDialog
      v-model:open="renameDialogOpen"
      :current-title="renamingItem?.title || ''"
      :item-id="renamingItem?.id || ''"
      :is-workflow="Boolean(renamingItem?.workflow_id)"
      @submit="handleRenameSubmit"
    />

    <!-- 编辑主机（#299） -->
    <EditHostDialog
      v-model:open="editHostOpen"
      :workflow-id="editHostItem?.workflow_id || ''"
      :title="editHostItem?.title || ''"
    />

      <!-- 5. Bottom Utility Bar: Settings on left, Utilities + Archive on right -->
      <div class="p-2 low:py-1 border-t border-border/60 flex items-center justify-between bg-card/50">
        <!-- Settings Button (调到最左边) -->
        <Button
          variant="ghost"
          size="sm"
          class="w-7 h-7 p-0 text-muted-foreground hover:text-foreground"
          title="设置"
          data-prefetch="settings"
          @click="handleOpenSettings"
        >
          <Settings class="w-3.5 h-3.5" />
        </Button>

        <!-- Right Utility Actions (按用户指定顺序：①通知 -> ②声音 -> ③明暗 -> ④归档；#174 在最左边加「新建会话」) -->
        <!-- 视口宽 < 319px（折叠屏的外屏 280px 等，抽屉只有 224px）时一行放不下八个按钮、会横向溢出 29px：这一档允许折成两行（#403）；320px 及以上照旧一行 -->
        <div class="flex items-center gap-1 max-[319px]:min-w-0 max-[319px]:flex-wrap max-[319px]:justify-end">
          <!-- 0a. 全局搜索（#266）：一次搜文档 / 任务 / 确认项 / 会话 / 群聊；快捷键 Ctrl+K（⌘K） -->
          <Button
            variant="ghost"
            size="sm"
            class="w-7 h-7 p-0 text-muted-foreground hover:text-foreground"
            data-testid="sidebar-global-search"
            data-prefetch="globalSearch"
            title="全局搜索（Ctrl+K）：一次搜文档、任务、确认项、会话与群聊"
            aria-label="全局搜索"
            @click="handleOpenGlobalSearch"
          >
            <ScanSearch class="w-3.5 h-3.5" />
          </Button>

          <!-- 0. 新建会话（#174）：网页里先建好会话，再把启动提示词发给要使用的智能体 -->
          <Button
            variant="ghost"
            size="sm"
            class="w-7 h-7 p-0 text-muted-foreground hover:text-foreground"
            data-testid="sidebar-new-session"
            title="新建会话：先在网页里建好会话，再启用对应的智能体"
            aria-label="新建会话"
            @click="newSessionOpen = true"
          >
            <MessageSquarePlus class="w-3.5 h-3.5" />
          </Button>

          <!-- 1. Desktop Notification Toggle (通知) -->
          <Button
            variant="ghost"
            size="sm"
            class="w-7 h-7 p-0 text-muted-foreground hover:text-foreground"
            :title="notifyStore.desktopEnabled ? '系统桌面通知已开启' : '开启系统桌面通知'"
            @click="notifyStore.toggleDesktop"
          >
            <Bell v-if="notifyStore.desktopEnabled" class="w-3.5 h-3.5 text-foreground" />
            <BellOff v-else class="w-3.5 h-3.5" />
          </Button>

          <!-- 2. Sound Toggle (声音) -->
          <Button
            variant="ghost"
            size="sm"
            class="w-7 h-7 p-0 text-muted-foreground hover:text-foreground"
            :title="notifyStore.soundEnabled ? '声音提醒已开启' : '声音提醒已静音'"
            @click="notifyStore.toggleSound"
          >
            <Volume2 v-if="notifyStore.soundEnabled" class="w-3.5 h-3.5 text-foreground" />
            <VolumeX v-else class="w-3.5 h-3.5" />
          </Button>

          <!-- 2.5 免打扰（#115）：一键拦下非紧急的提醒（浏览器与 ntfy 一起）；阻塞待答、@ 你、终端审批与系统告警不受影响。开关在服务端，各设备共享 -->
          <Button
            variant="ghost"
            size="sm"
            class="w-7 h-7 p-0 text-muted-foreground hover:text-foreground"
            data-testid="sidebar-dnd"
            :aria-pressed="notifyPrefs.dnd"
            :title="notifyPrefs.dnd
              ? '免打扰已开启：除阻塞待答、@ 你、终端审批与系统告警外，浏览器与手机推送都不再提醒（点击关闭）'
              : '开启免打扰：拦下非紧急的提醒，阻塞待答与 @ 你仍会通知'"
            @click="notifyPrefs.toggleDnd"
          >
            <BellMinus class="w-3.5 h-3.5" :class="notifyPrefs.dnd ? 'text-amber-500' : ''" />
          </Button>

          <!-- 3. Theme 3-State Toggle (跟随系统 auto · 浅色 light · 深色 dark) -->
          <Button
            variant="ghost"
            size="sm"
            class="w-7 h-7 p-0 text-muted-foreground hover:text-foreground cursor-pointer transition-colors"
            @click="themeStore.toggleTheme"
            :title="
              themeStore.mode === 'auto'
                ? `当前: 跟随系统 (${themeStore.isDark ? '深色' : '浅色'}) · 点击切换浅色`
                : themeStore.mode === 'light'
                  ? '当前: 浅色模式 · 点击切换深色'
                  : '当前: 深色模式 · 点击切换跟随系统'
            "
          >
            <!-- 跟随系统 auto: 明+暗+Auto 三元素融合图标 -->
            <ThemeAutoIcon v-if="themeStore.mode === 'auto'" size="w-3.5 h-3.5" />
            <!-- 浅色模式 light: 太阳图标 -->
            <Sun v-else-if="themeStore.mode === 'light'" class="w-3.5 h-3.5 text-amber-500 hover:text-amber-400" />
            <!-- 深色模式 dark: 月亮图标 -->
            <Moon v-else class="w-3.5 h-3.5 text-indigo-400 hover:text-indigo-300" />
          </Button>

          <!-- 4. Archive Dialog Trigger Button (归档) -->
          <Button
            variant="ghost"
            size="sm"
            class="w-7 h-7 p-0 text-muted-foreground hover:text-foreground cursor-pointer"
            title="已归档会话库"
            @click="handleOpenArchive"
          >
            <Archive class="w-3.5 h-3.5" />
          </Button>
        </div>
      </div>
    </div>
  </aside>
</template>
