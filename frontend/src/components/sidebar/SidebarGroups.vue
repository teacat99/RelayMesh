<script setup lang="ts">
// 侧栏「群聊」分类下的列表（#403，用户 #20850）：顶上一行「全部群聊」（进群聊页，新建群在那里），下面是所有未归档的群，
// 一行一个：群名 + 最近动静时间 + 未读 / @我 角标。间距与选中态沿用会话卡，手机上标题放宽到两行（compact:）。
// 搜索框的词由外层传进来，按当前分类过滤这份列表。
//
// 占位（#246）：群列表要等 GET /api/v1/groups 回来才有；记住上次列了几行（lib/shellHints.ts），没回来之前先画同样高的骨架行，
// 到了原地换成真行；取失败不占位，上次没有群也不占位。（以前是为了不让群列表晚到把下面的搜索框与会话列表整体推下去；
// 现在列表在自己的滚动区里、下面没有别的东西，占位只是让「正在载入」有个形状，行高与真行一致，换成真行时不跳。）
import { computed, onMounted, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ChevronRight, Users } from 'lucide-vue-next'
import { visibleGroups } from '../../lib/sidebarCategory'
import { formatSidebarTime } from '../../lib/sidebarTime'
import { readSidebarGroupRows, writeSidebarGroupRows } from '../../lib/shellHints'
import { useGroupStore } from '../../stores/groups'

const props = defineProps<{ query: string }>()
// 手机上侧栏是抽屉：进了页面就该把抽屉收起来（navigate 通知外层关抽屉）
const emit = defineEmits<{ (e: 'navigate'): void }>()
const route = useRoute()
const router = useRouter()
const groups = useGroupStore()

const onGroupPage = computed(() => route.name === 'group')
const activeId = computed(() => String(route.params.groupId ?? ''))
const unarchived = computed(() => groups.list.filter(g => !g.archived))
const shown = computed(() => visibleGroups(groups.list, props.query))
// 取到了群而一个都没有（与搜索无关）：说明去哪里新建
const empty = computed(() => groups.loaded && unarchived.value.length === 0)
const noMatch = computed(() => groups.loaded && unarchived.value.length > 0 && shown.value.length === 0)

// 上次列了几行：挂载时读一次（取到群之后改写成这次的行数，下一次挂载才用）
const rowsHint = readSidebarGroupRows()
const reservedRows = computed(() => (groups.loaded || groups.error ? 0 : rowsHint))
watch(
  () => [groups.loaded, unarchived.value.length] as const,
  ([loaded, n]) => {
    if (loaded) writeSidebarGroupRows(n)
  },
  { immediate: true },
)

onMounted(() => void groups.load())

function openAll() {
  emit('navigate')
  void router.push({ name: 'group' })
}
function open(id: string) {
  emit('navigate')
  void router.push({ name: 'group', params: { groupId: id } })
}

// 行的盒子样式：骨架行与真行必须是同一组（行高才一致）；选中态与会话卡同一套
const ROW_BOX = 'flex w-full flex-col gap-0.5 rounded-xs border p-2.5 text-left compact:p-2 low:p-1.5'
const ROW_ACTIVE = 'border-border/90 bg-muted/85 dark:bg-muted/65 shadow-inner ring-1 ring-primary/30 border-l-[3.5px] border-l-primary'
const ROW_IDLE = 'border-transparent hover:border-border/60 hover:bg-muted/30'
</script>

<template>
  <div data-testid="sidebar-groups">
    <!-- 总入口：进群聊页（新建群在那里） -->
    <button
      type="button"
      class="flex w-full cursor-pointer items-center gap-2 rounded-sm border px-2.5 py-1.5 text-xs transition-colors"
      :class="onGroupPage && !activeId ? 'border-primary/30 bg-primary/10 text-foreground' : 'border-border/60 bg-background/60 text-muted-foreground hover:bg-muted/60 hover:text-foreground'"
      :aria-current="onGroupPage && !activeId ? 'page' : undefined"
      title="全部群聊：群聊页（新建群聊也在那里）"
      data-testid="sidebar-group-entry"
      data-prefetch="group"
      @click="openAll"
    >
      <Users class="size-3.5 shrink-0" />
      <span class="font-medium">全部群聊</span>
      <ChevronRight class="ml-auto size-3.5 shrink-0 opacity-60" />
    </button>

    <!-- 占位：群列表还在路上，上次列了几行就先画几行同样高的骨架（盒子样式与真行一致）。对读屏隐藏 -->
    <ul v-if="reservedRows > 0 && !shown.length" class="mt-1 space-y-1" aria-hidden="true" data-testid="sidebar-groups-reserved">
      <li v-for="i in reservedRows" :key="i" data-testid="sidebar-group-reserved">
        <div class="flex w-full flex-col gap-0.5 rounded-xs border border-transparent p-2.5 text-left compact:p-2 low:p-1.5">
          <span class="flex h-4 items-center"><span class="inline-block h-3 w-28 rounded-full bg-muted/60 motion-safe:animate-pulse"></span></span>
          <span class="flex h-[15px] items-center pl-5"><span class="inline-block h-2.5 w-10 rounded-full bg-muted/40 motion-safe:animate-pulse"></span></span>
        </div>
      </li>
    </ul>

    <ul v-if="shown.length" id="sidebar-group-list" class="mt-1 space-y-1">
      <li v-for="g in shown" :key="g.id">
        <button
          type="button"
          class="cursor-pointer transition-all"
          :class="[ROW_BOX, activeId === g.id ? ROW_ACTIVE : ROW_IDLE]"
          :aria-current="activeId === g.id ? 'page' : undefined"
          data-testid="sidebar-group-item"
          :data-group-id="g.id"
          @click="open(g.id)"
        >
          <span class="flex min-w-0 items-center gap-1.5">
            <Users class="size-3.5 shrink-0" :class="activeId === g.id ? 'text-primary' : 'text-foreground'" />
            <span class="min-w-0 flex-1 truncate font-mono text-xs compact:line-clamp-2 compact:whitespace-normal compact:break-words" :class="activeId === g.id ? 'font-bold text-foreground' : 'font-medium text-foreground/85'" data-testid="sidebar-group-item-title">{{ g.title }}</span>
            <span v-if="g.mentioned > 0" class="shrink-0 rounded-full bg-amber-500 px-1.5 text-[10px] font-medium leading-4 text-white" data-testid="sidebar-group-item-mentioned">@我 {{ g.mentioned > 99 ? '99+' : g.mentioned }}</span>
            <span v-else-if="g.unread > 0" class="shrink-0 rounded-full bg-primary px-1.5 text-[10px] font-medium leading-4 text-primary-foreground" data-testid="sidebar-group-item-unread">{{ g.unread > 99 ? '99+' : g.unread }}</span>
          </span>
          <span v-if="formatSidebarTime(g.updated_at)" class="pl-5 font-mono text-[10px] text-muted-foreground" data-testid="sidebar-group-item-time">{{ formatSidebarTime(g.updated_at) }}</span>
        </button>
      </li>
    </ul>

    <p v-else-if="empty" class="px-2 py-6 text-center text-xs text-muted-foreground" data-testid="sidebar-groups-empty">还没有群聊，点上面的「全部群聊」去新建</p>
    <p v-else-if="noMatch" class="px-2 py-6 text-center font-mono text-xs text-muted-foreground" data-testid="sidebar-groups-nomatch">暂无匹配的群聊</p>
    <p v-else-if="groups.error && !groups.loaded" class="px-2 py-6 text-center text-xs text-destructive" data-testid="sidebar-groups-error">{{ groups.error }}</p>
  </div>
</template>
