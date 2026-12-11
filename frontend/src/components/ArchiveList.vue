<script setup lang="ts">
import { ref, computed, onMounted } from 'vue'
import dayjs from 'dayjs'
import { toast } from 'vue-sonner'
import { useSessionStore } from '../stores/session'
import { useTrashStore } from '../stores/trash'
import { displayRounds } from '../lib/workflowRounds'
import Button from './ui/button/Button.vue'
import Badge from './ui/badge/Badge.vue'
import PageState from './shell/PageState.vue'
import TrashWorkflowDialog from './archive/TrashWorkflowDialog.vue'
import TrashBinList from './archive/TrashBinList.vue'
import {
  Search,
  FolderGit2,
  Workflow,
  Clock,
  RotateCcw,
  ExternalLink,
  Sparkles,
  Layers,
  FileText,
  Trash2
} from 'lucide-vue-next'
import type { FeedbackSession } from '../api/types'
import type { TrashItem } from '../api/trash'

const emit = defineEmits<{
  (e: 'selectSession', session: FeedbackSession): void
}>()

const sessionStore = useSessionStore()
const trashStore = useTrashStore()
const searchQuery = ref('')

// 两个页签：已归档 / 最近删除（回收站，#292）。「最近删除」的数量要先取一次回收站列表才知道
const view = ref<'archived' | 'trash'>('archived')
onMounted(() => {
  void trashStore.fetch()
})

export interface ArchivedGroup {
  key: string
  latest: FeedbackSession
  rounds: number
  sessions: FeedbackSession[]
}

const archivedGroups = computed<ArchivedGroup[]>(() => {
  const groups = new Map<string, FeedbackSession[]>()
  for (const s of sessionStore.sessions) {
    if (s.status !== 'archived') continue
    const key = s.workflow_id || s.session_id
    if (!groups.has(key)) {
      groups.set(key, [])
    }
    groups.get(key)!.push(s)
  }

  const list: ArchivedGroup[] = []
  for (const [key, group] of groups.entries()) {
    const sorted = [...group].sort((a, b) => new Date(b.created_at).getTime() - new Date(a.created_at).getTime())
    list.push({
      key,
      latest: sorted[0],
      // 轮数取整个工作流的总数：归档库里的老工作流在列表里往往只有最新的一行（#173）
      rounds: displayRounds(sessionStore.workflowRounds[key], group.length),
      sessions: sorted
    })
  }
  return list.sort((a, b) => new Date(b.latest.created_at).getTime() - new Date(a.latest.created_at).getTime())
})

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

const filteredArchivedGroups = computed(() => {
  if (!searchQuery.value.trim()) return archivedGroups.value
  const q = searchQuery.value.toLowerCase()
  return archivedGroups.value.filter(g => {
    const s = g.latest
    const title = (s.title || '').toLowerCase()
    const summary = (s.summary || '').toLowerCase()
    const wf = (s.workflow_id || '').toLowerCase()
    const original = (s.original_workflow_id || '').toLowerCase()
    const dir = (s.project_directory || '').toLowerCase()
    const id = s.session_id.toLowerCase()
    return title.includes(q) || summary.includes(q) || wf.includes(q) || original.includes(q) || dir.includes(q) || id.includes(q) || g.key.toLowerCase().includes(q)
  })
})

async function handleUnarchive(group: ArchivedGroup) {
  await sessionStore.unarchiveSession(group.key)
}

function handleView(group: ArchivedGroup) {
  emit('selectSession', group.latest)
}

// 删除（#292）：不是立刻永久删除，而是先开确认框（预览范围 + 输入会话名），确认后整条移进回收站
const trashTarget = ref<ArchivedGroup | null>(null)
const trashOpen = computed({
  get: () => trashTarget.value !== null,
  set: (v: boolean) => {
    if (!v) trashTarget.value = null
  }
})

function handleDelete(group: ArchivedGroup) {
  trashTarget.value = group
}

function onTrashed(entry: TrashItem) {
  const name = entry.title.trim() || entry.workflow_id
  toast.success(`已移进回收站：「${name}」保留 ${trashStore.retentionDays} 天，可在「最近删除」里恢复`)
}
</script>

<template>
  <div class="flex flex-col h-full space-y-4">
    <!-- 页签：已归档 / 最近删除（回收站）。手机上触控高度 ≥ 44px -->
    <div class="flex items-end gap-1 border-b border-border/70" role="tablist" aria-label="归档库分类" data-testid="archive-tabs">
      <button
        type="button"
        role="tab"
        :aria-selected="view === 'archived'"
        class="-mb-px inline-flex h-9 items-center gap-1.5 border-b-2 px-3 font-mono text-xs transition-colors max-md:min-h-11"
        :class="view === 'archived' ? 'border-primary font-semibold text-foreground' : 'border-transparent text-muted-foreground hover:text-foreground'"
        data-testid="archive-tab-archived"
        @click="view = 'archived'"
      >
        <span>已归档</span>
        <span class="text-[10px] text-muted-foreground">{{ archivedGroups.length }}</span>
      </button>
      <button
        type="button"
        role="tab"
        :aria-selected="view === 'trash'"
        class="-mb-px inline-flex h-9 items-center gap-1.5 border-b-2 px-3 font-mono text-xs transition-colors max-md:min-h-11"
        :class="view === 'trash' ? 'border-primary font-semibold text-foreground' : 'border-transparent text-muted-foreground hover:text-foreground'"
        data-testid="archive-tab-trash"
        @click="view = 'trash'"
      >
        <Trash2 class="h-3 w-3" aria-hidden="true" />
        <span>最近删除</span>
        <span v-if="trashStore.loaded" class="text-[10px] text-muted-foreground" data-testid="archive-trash-count">{{ trashStore.count }}</span>
      </button>
    </div>

    <TrashBinList v-if="view === 'trash'" class="flex-1" />

    <template v-else>
    <!-- Top Search and Filter Bar -->
    <div class="flex flex-col sm:flex-row items-stretch sm:items-center justify-between gap-3 pb-3 border-b border-border/70">
      <div class="relative flex-1">
        <Search class="w-3.5 h-3.5 absolute left-3 top-1/2 -translate-y-1/2 text-muted-foreground" />
        <input
          v-model="searchQuery"
          type="text"
          placeholder="搜索归档记录（标题 / 方案摘要 / 项目目录 / Workflow ID）..."
          class="w-full pl-9 pr-3 py-1.5 text-xs bg-background border border-border/80 rounded-sm focus:outline-hidden focus:border-primary placeholder:text-muted-foreground font-mono"
        />
      </div>

      <div class="flex items-center gap-2 text-xs font-mono text-muted-foreground shrink-0 justify-between sm:justify-start">
        <span class="px-2 py-1 rounded-xs bg-muted/60 border border-border/60">
          共 {{ archivedGroups.length }} 个归档 Workflow
        </span>
        <span v-if="searchQuery" class="text-primary font-medium">
          匹配 {{ filteredArchivedGroups.length }} 条
        </span>
      </div>
    </div>

    <!-- Scrollable Archive Cards Grid/List -->
    <div class="flex-1 overflow-y-auto space-y-3 pr-1 min-h-[320px]">
      <PageState
        v-if="filteredArchivedGroups.length === 0"
        kind="empty"
        title="暂无匹配的已归档 Workflow"
        hint="在侧边栏中点击右键菜单“归档 Workflow”，可将已完成交互移入归档库"
        data-testid="archive-empty"
      />

      <div
        v-for="g in filteredArchivedGroups"
        :key="g.key"
        data-testid="archive-card"
        :data-workflow-id="g.key"
        class="p-4 rounded-sm border border-border/80 bg-card/60 hover:bg-muted/30 transition-all space-y-2.5 shadow-2xs group"
      >
        <!-- Top Row: Title + Tags + Row Actions (无全局底栏按钮，操作内聚在每行) -->
        <!-- 手机上一行放不下「标题 + 徽章 + 两个按钮」（标题会被挤成两个字加省略号）：标题组至少给 12rem，放不下就让按钮另起一行靠右；PC 弹窗够宽，仍是一行 -->
        <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
          <div class="flex min-w-0 flex-1 basis-48 items-center gap-2">
            <Workflow class="w-3.5 h-3.5 text-primary shrink-0" />
            <h3 class="text-xs sm:text-sm font-semibold text-foreground truncate tracking-tight">
              {{ g.latest.title || '工作流方案交互' }}
            </h3>
            <Badge variant="outline" class="text-[10px] px-1.5 py-0 font-normal font-mono rounded-xs shrink-0">
              已归档
            </Badge>
            <Badge v-if="g.rounds > 1" variant="secondary" data-testid="archive-rounds" class="text-[10px] px-1.5 py-0 font-normal font-mono rounded-xs shrink-0">
              共 {{ g.rounds }} 轮交互
            </Badge>
          </div>

          <!-- Row Inline Action Buttons -->
          <div class="ml-auto flex items-center gap-1.5 shrink-0">
            <Button
              variant="ghost"
              size="sm"
              class="h-6.5 px-2.5 text-xs font-mono rounded-xs text-muted-foreground hover:text-foreground hover:bg-muted cursor-pointer"
              data-testid="archive-restore"
              @click="handleUnarchive(g)"
              title="将该 Workflow 恢复至主活动会话流"
            >
              <RotateCcw class="w-3 h-3 mr-1" />
              <span>恢复 Workflow</span>
            </Button>
            <Button
              variant="outline"
              size="sm"
              class="h-6.5 px-2.5 text-xs font-mono rounded-xs border-border/80 bg-card hover:bg-muted text-foreground cursor-pointer"
              @click="handleView(g)"
              title="在主工作区中打开并查看完整记录"
            >
              <ExternalLink class="w-3 h-3 mr-1" />
              <span>查看</span>
            </Button>
            <Button
              variant="ghost"
              size="sm"
              class="h-6.5 px-2.5 text-xs font-mono rounded-xs text-muted-foreground hover:text-destructive hover:bg-destructive/10 cursor-pointer"
              data-testid="archive-delete"
              @click="handleDelete(g)"
              title="删除这条会话：先移进回收站，保留期内可以恢复"
            >
              <Trash2 class="w-3 h-3 mr-1" />
              <span>删除</span>
            </Button>
          </div>
        </div>

        <!-- Summary Preview -->
        <div class="text-xs text-muted-foreground line-clamp-2 leading-relaxed bg-background/50 p-2 rounded-xs border border-border/40 font-mono">
          {{ g.latest.summary ? g.latest.summary.replace(/[#*`]/g, '') : '暂无详细方案摘要' }}
        </div>

        <!-- Metadata Row -->
        <div class="flex flex-wrap items-center justify-between gap-2 pt-1.5 border-t border-border/40 text-[10px] text-muted-foreground font-mono">
          <!-- 手机上目录、编号、原编号（#322）放不下一行：允许换行，不横向溢出 -->
          <div class="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
            <span v-if="g.latest.project_directory" class="flex items-center gap-1 truncate max-w-[240px]">
              <FolderGit2 class="w-3 h-3 text-muted-foreground" />
              {{ g.latest.project_directory }}
            </span>
            <span v-if="g.latest.workflow_id" class="flex items-center gap-1 truncate max-w-[140px]">
              <Workflow class="w-3 h-3 text-muted-foreground" />
              {{ g.latest.workflow_id }}
            </span>
            <!-- 编号懒释放（#322）：这条会话的编号被新会话用掉时被改过名；原编号写在这里，取消归档时空闲就会改回去 -->
            <span
              v-if="g.latest.original_workflow_id && g.latest.original_workflow_id !== g.latest.workflow_id"
              class="flex items-center gap-1 truncate max-w-[200px]"
              data-testid="archive-original-id"
              :title="`原编号 ${g.latest.original_workflow_id}：编号被新会话用掉时这条会话被改了名；取消归档时原编号空闲就会改回去`"
            >
              原编号 {{ g.latest.original_workflow_id }}
            </span>
            <span v-if="g.latest.no_feedback_checks" class="flex items-center gap-1">
              <RotateCcw class="w-3 h-3 text-muted-foreground" />
              空回执: {{ g.latest.no_feedback_checks }}次
            </span>
          </div>

          <div class="flex items-center gap-1">
            <Clock class="w-3 h-3 text-muted-foreground" />
            <span>{{ formatDateTimeCustom(g.latest.created_at) }}</span>
          </div>
        </div>
      </div>
    </div>
    </template>

    <TrashWorkflowDialog
      v-if="trashTarget"
      v-model:open="trashOpen"
      :workflow-id="trashTarget.key"
      :title="trashTarget.latest.title || ''"
      @trashed="onTrashed"
    />
  </div>
</template>
