<script setup lang="ts">
// 项目页「任务」页签（#291，用户 #3278 / Q171 = b）：本项目任务的完整列表，点一行到任务清单页打开这条任务。
//
// 「本项目的任务」不是一张板：任务归「板」，项目自己有一张项目板，而成员工作流里先有任务、后来才归入项目的，任务还留在各自的独立板上
// （粘性规则，换板只能经显式合并）。所以这里按板分开看：项目板排第一，其余成员带来的板列在旁边（只看、不合并）；
// 默认打开服务端建议的板（项目板有任务就是它，否则是最近有动静的那张有任务的板，免得打开是一片空白而任务在旁边的板上）。
//
// 列表复用任务清单页的行（WorkTaskList / WorkTaskRow，只读：不画快捷操作），分组与排序跟随任务清单页的偏好（规划树分组 / 最近进展）；
// 数据自己取、自己持有，不碰任务清单页的筛选与选中状态（任务页的 store 只借它的「已结束时间窗」偏好与变化信号）。
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { ExternalLink, ListChecks } from 'lucide-vue-next'
import { projectErrorMessage, projectsApi, type ProjectBoard } from '../../api/projects'
import { workErrorMessage, workItemsApi } from '../../api/workItems'
import { boardCountText, boardLabel, boardWhyText, pickBoardKey } from '../../lib/projectOverview'
import {
  DEFAULT_VISIBLE_STATES,
  WORK_FILTER_ORDER,
  WORK_STATE_META,
  buildTaskGroups,
  countByState,
  type TaskRow,
  type WorkItem,
  type WorkModule,
  type WorkState,
} from '../../lib/workItems'
import { useSessionStore } from '../../stores/session'
import { useWorkItemStore } from '../../stores/workItems'
import Button from '../ui/button/Button.vue'
import PageState from '../shell/PageState.vue'
import WorkTaskList from '../work/WorkTaskList.vue'
import { TONE_CLASSES } from '../work/tone'

const props = defineProps<{ projectId: number }>()

const router = useRouter()
const workStore = useWorkItemStore()
const sessionStore = useSessionStore()

// ---------- 板 ----------

const boards = ref<ProjectBoard[]>([])
const serverDefault = ref('')
const boardKey = ref('')
const boardsLoaded = ref(false)
const boardsError = ref('')
let boardsSeq = 0

const known = computed(() => sessionStore.sessions.map(s => ({ workflow_id: s.workflow_id || '', title: s.title })))
const board = computed(() => boards.value.find(b => b.board_key === boardKey.value) ?? null)
const canOpenBoard = computed(() => !!board.value?.workflow_id)
/** 概况一行：只有一张板时前面写板名（没有切换条），有几张时切换条上已经有名字，这里只写数字。 */
const summaryText = computed(() => {
  const b = board.value
  if (!b) return ''
  return boards.value.length > 1 ? boardCountText(b) : `${boardLabel(b, known.value)} · ${boardCountText(b)}`
})

async function loadBoards(silent = false) {
  const mine = ++boardsSeq
  try {
    const res = await projectsApi.boards(props.projectId)
    if (mine !== boardsSeq) return
    boards.value = res.boards
    serverDefault.value = res.default_board
    boardKey.value = pickBoardKey(res.boards, boardKey.value, res.default_board)
    boardsError.value = ''
    boardsLoaded.value = true
  } catch (e) {
    if (mine === boardsSeq && !silent) boardsError.value = projectErrorMessage(e, '任务板加载失败')
  }
}

// ---------- 任务 ----------

const items = ref<WorkItem[]>([])
const modules = ref<WorkModule[]>([])
const truncated = ref(false)
const itemsLoading = ref(false)
const itemsLoaded = ref(false)
const itemsError = ref('')
let itemsSeq = 0
// 批次（有子任务的任务）的折叠状态：普通 Map（与任务清单页的 batchExpanded 同一个口径），改动后用 tick 通知重算
const expanded = new Map<number, boolean>()
const expandedTick = ref(0)

async function loadItems(silent = false) {
  const mine = ++itemsSeq
  const wf = board.value?.workflow_id ?? ''
  if (!wf) {
    // 项目板还没有任何任务、成员又都不在这张板上：没有可查的代表工作流，列表就是空的
    items.value = []
    modules.value = []
    truncated.value = false
    itemsError.value = ''
    itemsLoaded.value = true
    itemsLoading.value = false
    return
  }
  if (!silent) itemsLoading.value = true
  try {
    // queue：排序偏好与任务页共用，选了「队列」时这里也要有位置（#378）
    const res = await workItemsApi.list({ workflow_id: wf, closed_days: workStore.filter.closedDays || undefined, queue: true })
    if (mine !== itemsSeq) return
    items.value = res.items
    modules.value = res.modules
    truncated.value = res.truncated
    itemsError.value = ''
    itemsLoaded.value = true
  } catch (e) {
    if (mine === itemsSeq && !silent) itemsError.value = workErrorMessage(e, '任务加载失败')
  } finally {
    if (mine === itemsSeq) itemsLoading.value = false
  }
}

// 换板（含第一次选中默认板）：清掉上一张板的列表再取，免得新板下闪现旧任务
watch(boardKey, (now, was) => {
  if (now === was) return
  items.value = []
  modules.value = []
  truncated.value = false
  itemsLoaded.value = false
  expanded.clear()
  void loadItems()
})

onMounted(() => void loadBoards())
watch(
  () => props.projectId,
  () => {
    boards.value = []
    boardKey.value = ''
    boardsLoaded.value = false
    items.value = []
    itemsLoaded.value = false
    void loadBoards()
  }
)

// 任何任务有变化（智能体的写入、自己的写入、实时流重连）：板的数字与当前这张板的列表静默刷新
let refreshTimer: ReturnType<typeof setTimeout> | null = null
watch(
  () => workStore.changeTick,
  () => {
    if (!boardsLoaded.value) return
    if (refreshTimer) clearTimeout(refreshTimer)
    refreshTimer = setTimeout(() => {
      refreshTimer = null
      void loadBoards(true).then(() => loadItems(true))
    }, 300)
  }
)
onBeforeUnmount(() => {
  if (refreshTimer) clearTimeout(refreshTimer)
  boardsSeq++
  itemsSeq++
})

// ---------- 筛选与分组 ----------

const states = ref<WorkState[]>([...DEFAULT_VISIBLE_STATES])
const counts = computed(() => countByState(items.value))
const visible = computed(() => items.value.filter(i => states.value.includes(i.state)))
const sort = computed(() => workStore.filter.sort)
const groups = computed(() => {
  void expandedTick.value // 批次折叠 / 展开后重算（expanded 是普通 Map，不触发响应）
  return buildTaskGroups(visible.value, modules.value, { sort: sort.value, expanded })
})
const rowCount = computed(() => groups.value.reduce((n, g) => n + g.rows.length, 0))

function toggleState(s: WorkState) {
  if (states.value.includes(s)) {
    if (states.value.length === 1) return // 至少留一个状态，免得列表莫名其妙是空的
    states.value = states.value.filter(x => x !== s)
  } else {
    states.value = WORK_FILTER_ORDER.filter(x => x === s || states.value.includes(x))
  }
}
function toggleBatch(row: TaskRow) {
  expanded.set(row.item.id, row.collapsed)
  expandedTick.value++
}

// ---------- 跳转 ----------

function openBoard() {
  const wf = board.value?.workflow_id
  if (!wf) return
  void router.push({ name: 'work', params: { workflowId: wf } })
}
/** 点一行：到任务清单页打开这条任务的详情（?task= 认的是任务的数据库编号，即 item.id）。 */
function openTask(id: number) {
  const wf = board.value?.workflow_id
  if (!wf) return
  void router.push({ name: 'work', params: { workflowId: wf }, query: { task: String(id) } })
}
</script>

<template>
  <div class="flex min-h-0 flex-col" data-testid="project-tasks">
    <PageState v-if="!boardsLoaded && !boardsError" kind="loading" title="任务加载中…" data-testid="project-tasks-loading" />
    <PageState v-else-if="boardsError && !boardsLoaded" kind="error" :title="boardsError" data-testid="project-tasks-error">
      <template #actions>
        <Button variant="outline" size="sm" class="h-8 text-xs" data-testid="project-tasks-retry" @click="loadBoards()">重试</Button>
      </template>
    </PageState>
    <template v-else-if="board">
      <!-- 板：只有一张时不画切换条（名字写在下面的概况里）；有几张（项目板 + 成员带来的独立板 / 别的项目的板）时是一排可切换的页签。
           手机上是一行横向滚动（每个按钮 ≥ 44px 高），不把首屏让给一堆换行的按钮。 -->
      <div v-if="boards.length > 1" class="flex items-center gap-1.5 overflow-x-auto px-4 pt-3 md:flex-wrap md:overflow-visible" data-testid="project-tasks-boards" role="group" aria-label="任务板">
        <button
          v-for="b in boards"
          :key="b.board_key"
          type="button"
          class="inline-flex max-w-[16rem] shrink-0 cursor-pointer items-center gap-1.5 rounded-sm border px-2 py-1 text-[11px] transition-colors max-md:min-h-11"
          :class="b.board_key === boardKey ? 'border-primary/40 bg-primary/10 text-foreground' : 'border-border/60 text-muted-foreground hover:bg-muted/60 hover:text-foreground'"
          :aria-pressed="b.board_key === boardKey"
          :data-testid="`project-board-${b.board_key}`"
          :data-own="b.own ? '1' : '0'"
          @click="boardKey = b.board_key"
        >
          <span class="truncate font-medium">{{ boardLabel(b, known) }}</span>
          <span class="shrink-0 font-mono text-[10px] tabular-nums text-muted-foreground">{{ b.active }}/{{ b.total }}</span>
        </button>
      </div>
      <div class="flex items-center gap-2 px-4" :class="boards.length > 1 ? 'pt-2' : 'pt-3'">
        <p class="min-w-0 flex-1 text-[11px] text-muted-foreground" data-testid="project-tasks-summary">{{ summaryText }}</p>
        <Button
          variant="ghost"
          size="sm"
          class="h-7 shrink-0 gap-1 px-2 text-[11px] max-md:h-11"
          :disabled="!canOpenBoard"
          title="在任务清单页打开这张板"
          data-testid="project-tasks-open-board"
          @click="openBoard"
        >
          <ExternalLink class="size-3" aria-hidden="true" />任务清单页
        </Button>
      </div>
      <p v-if="boardWhyText(board)" class="px-4 pt-0.5 text-[11px] text-muted-foreground/80" data-testid="project-tasks-why">{{ boardWhyText(board) }}</p>

      <!-- 状态筛选：与任务清单页同一排状态；数字是这张板里已加载的任务数；手机上同样是一行横向滚动 -->
      <div v-if="items.length" class="flex items-center gap-1.5 overflow-x-auto px-4 pt-2 md:flex-wrap md:overflow-visible" data-testid="project-tasks-states" role="group" aria-label="按状态筛选">
        <button
          v-for="s in WORK_FILTER_ORDER"
          :key="s"
          type="button"
          class="inline-flex shrink-0 cursor-pointer items-center gap-1 rounded-full border px-2 py-0.5 text-[11px] transition-colors max-md:min-h-11"
          :class="states.includes(s) ? 'border-primary/40 bg-primary/10 text-foreground' : 'border-border/60 text-muted-foreground hover:text-foreground'"
          :aria-pressed="states.includes(s)"
          :title="WORK_STATE_META[s].hint"
          :data-testid="`project-tasks-state-${s}`"
          @click="toggleState(s)"
        >
          <i class="size-1.5 rounded-full" :class="TONE_CLASSES[WORK_STATE_META[s].tone].dot" aria-hidden="true" />
          {{ WORK_STATE_META[s].label }}
          <span class="font-mono text-[10px] tabular-nums text-muted-foreground">{{ counts[s] }}</span>
        </button>
      </div>

      <PageState v-if="itemsLoading && !itemsLoaded" kind="loading" size="sm" title="任务加载中…" data-testid="project-tasks-items-loading" />
      <PageState v-else-if="itemsError && !itemsLoaded" kind="error" size="sm" :title="itemsError" data-testid="project-tasks-items-error">
        <template #actions>
          <Button variant="outline" size="sm" class="h-8 text-xs" @click="loadItems()">重试</Button>
        </template>
      </PageState>
      <PageState
        v-else-if="!items.length"
        kind="empty"
        :icon="ListChecks"
        :title="board.workflow_id ? '这张板上还没有任务' : '这个项目还没有任务'"
        :hint="board.workflow_id ? '智能体在会话里建任务、或在任务清单页新建后，会出现在这里。' : '项目下还没有会话；有了会话，智能体建的任务（或在任务清单页新建的任务）会出现在这里。'"
        data-testid="project-tasks-empty"
      />
      <PageState v-else-if="!rowCount" kind="empty" size="sm" title="选中的状态下没有任务" hint="点上面的状态按钮，把别的状态也显示出来。" data-testid="project-tasks-filtered-empty" />
      <template v-else>
        <div class="mt-2 border-t border-border/60" data-testid="project-tasks-list">
          <WorkTaskList
            :groups="groups"
            :sort="sort"
            :known="known"
            :viewer="board.workflow_id"
            :shared-board="board.workflows.length > 1"
            readonly
            @open="openTask"
            @toggle="toggleBatch"
          />
        </div>
        <p v-if="truncated" class="px-4 py-2 text-[11px] text-muted-foreground" data-testid="project-tasks-truncated">任务很多，这里只列出最近的一批；完整的清单在任务清单页。</p>
      </template>
    </template>
    <PageState v-else kind="empty" :icon="ListChecks" title="这个项目还没有任务板" data-testid="project-tasks-no-board" />
  </div>
</template>
