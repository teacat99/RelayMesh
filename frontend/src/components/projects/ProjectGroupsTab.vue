<script setup lang="ts">
// 项目页「群聊」页签（#291，用户 #3278 / Q171 = b）：群里有本项目成员的群的完整列表，点一行进入这个群聊。
//
// 数据来自 GET /groups?project_id=N（服务端筛好、按最近有动静排好，口径与侧栏的群聊列表一致，每个群多带「其中本项目成员数」）。
// 跨项目的群（成员来自几个项目）会出现在每个相关项目里，照常标「跨项目」。已归档的群不在这里（与侧栏一致）。
// 群有新消息 / 未读变化时（群聊 store 收到事件会重取自己的列表），这里随之静默重取，未读与最后一条保持最新。
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { Users } from 'lucide-vue-next'
import { groupsApi, type GroupSummary } from '../../api/groups'
import { projectErrorMessage } from '../../api/projects'
import { useCoarseNow } from '../../composables/useCoarseNow'
import { groupMembersText, groupsSummaryText } from '../../lib/projectOverview'
import { relativeTime } from '../../lib/workItems'
import { useGroupStore } from '../../stores/groups'
import Button from '../ui/button/Button.vue'
import PageState from '../shell/PageState.vue'
import { TONE_CLASSES } from '../work/tone'

const props = defineProps<{ projectId: number }>()

const router = useRouter()
const groupStore = useGroupStore()
const now = useCoarseNow()

const list = ref<GroupSummary[]>([])
const loading = ref(false)
const loaded = ref(false)
const error = ref('')
let seq = 0

/** 取这个项目的群列表；晚到的旧响应按请求序号丢弃。silent：后台刷新，不闪「加载中」。 */
async function load(silent = false) {
  const mine = ++seq
  if (!silent) loading.value = true
  try {
    const res = await groupsApi.listForProject(props.projectId)
    if (mine !== seq) return
    list.value = res
    error.value = ''
    loaded.value = true
  } catch (e) {
    if (mine === seq) error.value = projectErrorMessage(e, '群聊列表加载失败')
  } finally {
    if (mine === seq) loading.value = false
  }
}

onMounted(() => void load())
watch(
  () => props.projectId,
  () => {
    list.value = []
    loaded.value = false
    void load()
  }
)

// 侧栏的群聊 store 收到群变化的事件后会重取自己的列表：用它的「指纹」（编号 + 更新时间 + 未读 + 点名）当信号，这里跟着静默重取一次。
let refreshTimer: ReturnType<typeof setTimeout> | null = null
const signature = computed(() => groupStore.list.map(g => `${g.id}:${g.updated_at}:${g.unread}:${g.mentioned}`).join('|'))
watch(signature, () => {
  if (!loaded.value) return
  if (refreshTimer) clearTimeout(refreshTimer)
  refreshTimer = setTimeout(() => {
    refreshTimer = null
    void load(true)
  }, 300)
})
onBeforeUnmount(() => {
  if (refreshTimer) clearTimeout(refreshTimer)
  seq++ // 离开页签后晚到的响应不再落进来
})

const summary = computed(() => groupsSummaryText(list.value))

function open(id: string) {
  void router.push({ name: 'group', params: { groupId: id } })
}
</script>

<template>
  <div class="flex min-h-0 flex-col" data-testid="project-groups">
    <PageState v-if="loading && !loaded" kind="loading" title="群聊加载中…" data-testid="project-groups-loading" />
    <PageState v-else-if="error && !loaded" kind="error" :title="error" data-testid="project-groups-error">
      <template #actions>
        <Button variant="outline" size="sm" class="h-8 text-xs" data-testid="project-groups-retry" @click="load()">重试</Button>
      </template>
    </PageState>
    <PageState v-else-if="!list.length" kind="empty" :icon="Users" title="还没有群聊里有本项目的成员" hint="在群聊页建群、把本项目的工作流拉进来之后，群会出现在这里。" data-testid="project-groups-empty" />
    <template v-else>
      <p class="px-4 pt-3 pb-1 text-[11px] text-muted-foreground" data-testid="project-groups-summary">{{ summary }}</p>
      <ul class="divide-y divide-border/60" role="list" data-testid="project-groups-list">
        <li v-for="g in list" :key="g.id" :data-testid="`project-group-row-${g.id}`">
          <button
            type="button"
            class="flex w-full cursor-pointer items-start gap-2.5 px-4 py-2.5 text-left transition-colors hover:bg-muted/50 max-md:min-h-14"
            data-testid="project-group-open"
            @click="open(g.id)"
          >
            <Users class="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
            <span class="min-w-0 flex-1">
              <span class="flex items-center gap-2">
                <span class="min-w-0 truncate text-[13px] font-medium" data-testid="project-group-title">{{ g.title }}</span>
                <span v-if="g.cross_project" class="shrink-0 rounded-2xs border border-border/60 px-1 text-[9px] text-muted-foreground" title="成员来自几个项目" data-testid="project-group-cross">跨项目</span>
                <span v-if="g.mentioned > 0" class="shrink-0 rounded-2xs px-1 text-[9px] font-medium" :class="TONE_CLASSES.amber.badge" data-testid="project-group-mentioned">点名了你 {{ g.mentioned }}</span>
                <span v-else-if="g.unread > 0" class="shrink-0 rounded-2xs bg-primary/15 px-1 text-[9px] font-medium text-primary" data-testid="project-group-unread">{{ g.unread }} 未读</span>
              </span>
              <span class="mt-0.5 line-clamp-1 block text-[11px] leading-snug text-muted-foreground" data-testid="project-group-preview">{{ g.preview || '还没有消息' }}</span>
              <span class="mt-0.5 block text-[10px] text-muted-foreground/80" data-testid="project-group-members">{{ groupMembersText(g) }}</span>
            </span>
            <span v-if="g.updated_at" class="shrink-0 pt-0.5 text-[10px] tabular-nums text-muted-foreground">{{ relativeTime(g.updated_at, now) }}</span>
          </button>
        </li>
      </ul>
    </template>
  </div>
</template>
