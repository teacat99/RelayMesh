<script setup lang="ts">
// 侧栏「项目」分类下的列表（#403，用户 #20850）：顶上一行「全部项目」（进项目页，新建项目在那里），下面是所有未归档的项目，
// 一行一个：项目名 + 权限模式小字。间距与选中态沿用会话卡，手机上标题放宽到两行（compact:）。
// 搜索框的词由外层传进来，按当前分类过滤这份列表（名字、标识、说明）。
import { computed, onMounted } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ChevronRight, FolderGit2 } from 'lucide-vue-next'
import { visibleProjects } from '../../lib/sidebarCategory'
import { aclModeLabel } from '../../lib/projects'
import { useProjectStore } from '../../stores/projects'

const props = defineProps<{ query: string }>()
// 手机上侧栏是抽屉：进了页面就该把抽屉收起来（navigate 通知外层关抽屉）
const emit = defineEmits<{ (e: 'navigate'): void }>()
const route = useRoute()
const router = useRouter()
const store = useProjectStore()

const onProjectPage = computed(() => route.name === 'projects' || route.name === 'project-doc')
const activeId = computed(() => (onProjectPage.value ? String(route.params.projectId ?? '') : ''))
const unarchived = computed(() => store.list.filter(p => !p.archived_at))
const shown = computed(() => visibleProjects(store.list, props.query))
const empty = computed(() => store.loaded && unarchived.value.length === 0)
const noMatch = computed(() => store.loaded && unarchived.value.length > 0 && shown.value.length === 0)
// 第一次取数还没结果：画几行占位，而不是闪一下「还没有项目」
const loadingFirst = computed(() => !store.loaded && !store.error)

// 项目页自己也会取这份列表；这里只在没有数据、也没有请求在路上时取一次，之后靠项目页的改动（新建 / 改名 / 归档）更新同一份 store
onMounted(() => {
  if (!store.loaded && !store.loading) void store.loadList()
})

function openAll() {
  emit('navigate')
  void router.push({ name: 'projects' })
}
function open(id: number) {
  emit('navigate')
  void router.push({ name: 'projects', params: { projectId: String(id) } })
}

// 行的盒子样式与选中态：与群聊行、会话卡同一套
const ROW_BOX = 'flex w-full flex-col gap-0.5 rounded-xs border p-2.5 text-left compact:p-2 low:p-1.5'
const ROW_ACTIVE = 'border-border/90 bg-muted/85 dark:bg-muted/65 shadow-inner ring-1 ring-primary/30 border-l-[3.5px] border-l-primary'
const ROW_IDLE = 'border-transparent hover:border-border/60 hover:bg-muted/30'
</script>

<template>
  <div data-testid="sidebar-projects">
    <!-- 总入口：进项目页（知识库、模块、授权、审计；新建项目在那里） -->
    <button
      type="button"
      class="flex w-full cursor-pointer items-center gap-2 rounded-sm border px-2.5 py-1.5 text-xs transition-colors"
      :class="onProjectPage && !activeId ? 'border-primary/30 bg-primary/10 text-foreground' : 'border-border/60 bg-background/60 text-muted-foreground hover:bg-muted/60 hover:text-foreground'"
      :aria-current="onProjectPage && !activeId ? 'page' : undefined"
      title="全部项目：项目页（把同一产品的多个目录和文档合成一个知识库；新建项目也在那里）"
      data-testid="sidebar-project-entry"
      data-prefetch="projects"
      @click="openAll"
    >
      <FolderGit2 class="size-3.5 shrink-0" />
      <span class="font-medium">全部项目</span>
      <ChevronRight class="ml-auto size-3.5 shrink-0 opacity-60" />
    </button>

    <div v-if="loadingFirst" class="mt-1 space-y-1 animate-pulse motion-reduce:animate-none" role="status" aria-busy="true" aria-label="正在载入项目" data-testid="sidebar-projects-skeleton">
      <div v-for="n in 3" :key="n" class="flex w-full flex-col gap-0.5 rounded-xs border border-transparent p-2.5 compact:p-2 low:p-1.5">
        <span class="flex h-4 items-center"><span class="inline-block h-3 w-28 rounded-full bg-muted/60"></span></span>
        <span class="flex h-[15px] items-center pl-5"><span class="inline-block h-2.5 w-16 rounded-full bg-muted/40"></span></span>
      </div>
    </div>

    <ul v-if="shown.length" class="mt-1 space-y-1">
      <li v-for="p in shown" :key="p.id">
        <button
          type="button"
          class="cursor-pointer transition-all"
          :class="[ROW_BOX, activeId === String(p.id) ? ROW_ACTIVE : ROW_IDLE]"
          :aria-current="activeId === String(p.id) ? 'page' : undefined"
          data-testid="sidebar-project-item"
          :data-project-id="p.id"
          @click="open(p.id)"
        >
          <span class="flex min-w-0 items-center gap-1.5">
            <FolderGit2 class="size-3.5 shrink-0" :class="activeId === String(p.id) ? 'text-primary' : 'text-foreground'" />
            <span class="min-w-0 flex-1 truncate font-mono text-xs compact:line-clamp-2 compact:whitespace-normal compact:break-words" :class="activeId === String(p.id) ? 'font-bold text-foreground' : 'font-medium text-foreground/85'" data-testid="sidebar-project-item-name">{{ p.name }}</span>
          </span>
          <span class="pl-5 font-mono text-[10px] text-muted-foreground" data-testid="sidebar-project-item-acl">权限：{{ aclModeLabel(p.acl_mode) }}</span>
        </button>
      </li>
    </ul>

    <p v-else-if="empty" class="px-2 py-6 text-center text-xs text-muted-foreground" data-testid="sidebar-projects-empty">还没有项目，点上面的「全部项目」去新建</p>
    <p v-else-if="noMatch" class="px-2 py-6 text-center font-mono text-xs text-muted-foreground" data-testid="sidebar-projects-nomatch">暂无匹配的项目</p>
    <p v-else-if="store.error && !store.loaded" class="px-2 py-6 text-center text-xs text-destructive" data-testid="sidebar-projects-error">{{ store.error }}</p>
  </div>
</template>
