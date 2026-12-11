<script setup lang="ts">
// 侧栏顶部的分类栏（#403，用户 #20850）：会话 | 群聊 | 项目，三格等宽，当前分类高亮。
//
// 点一格只换下面的列表，不跳页、不收抽屉（手机上点「群聊」是想在抽屉里看有哪些群，不是离开）；点列表里的某一项才进入页面。
// 所以这里不碰路由：分类是侧栏自己的浏览状态，由 AppSidebar 持有，打开某个页面时再按路由对齐（lib/sidebarCategory.ts 的 categoryForRoute）。
// 群聊格带未读 / @我 角标（整个群聊的合计）：不管现在看的是哪个分类，群里有人点名您都看得见。
// 角标是盖在格子右上角的小徽标（absolute，不占版面宽度）：格子只有 1/3 个侧栏宽（手机抽屉里约 90px、平板侧栏里约 75px），
// 摆在文字旁边会把「群聊」挤成一个字；盖在角上，图标与文字始终完整，角上的徽标也是通行的「有新消息」写法。
// 窄到放不下文字时（分类栏内宽不足 13.5rem = 216px，约等于视口宽 300px 以下的手机抽屉）只留图标和角标；名字仍在悬停提示与读屏名字里。
// 阈值要低于平板上 16rem 侧栏的内宽（约 230px），那里文字还放得下。
import { computed, onMounted } from 'vue'
import { FolderGit2, MessagesSquare, Users } from 'lucide-vue-next'
import { SIDEBAR_CATEGORIES, groupsBadge, type SidebarCategory } from '../../lib/sidebarCategory'
import { useGroupStore } from '../../stores/groups'

defineProps<{ modelValue: SidebarCategory }>()
const emit = defineEmits<{ (e: 'update:modelValue', value: SidebarCategory): void }>()

const ICONS = { sessions: MessagesSquare, groups: Users, projects: FolderGit2 } as const

const groups = useGroupStore()
const badge = computed(() => groupsBadge(groups.totals))
// 总角标要群的数据：不论当前在哪个分类都取一次（之后靠实时事件保持新）
onMounted(() => void groups.load())
</script>

<template>
  <div class="px-2.5 pt-2.5 low:pt-1.5" data-testid="sidebar-categories">
    <div
      role="group"
      aria-label="侧栏分类"
      class="@container grid grid-cols-3 gap-0.5 rounded-md border border-border/60 bg-muted/40 p-0.5"
    >
      <button
        v-for="c in SIDEBAR_CATEGORIES"
        :key="c.id"
        type="button"
        class="relative flex min-w-0 cursor-pointer items-center justify-center gap-1.5 rounded-sm px-1.5 py-1.5 text-xs font-medium transition-colors pointer-coarse:py-2"
        :class="modelValue === c.id
          ? 'bg-background text-foreground shadow-2xs ring-1 ring-border/70'
          : 'text-muted-foreground hover:bg-background/60 hover:text-foreground'"
        :aria-pressed="modelValue === c.id"
        :aria-label="c.label"
        :title="c.title"
        :data-testid="`sidebar-category-${c.id}`"
        :data-active="modelValue === c.id ? 'true' : undefined"
        @click="emit('update:modelValue', c.id)"
      >
        <component :is="ICONS[c.id]" class="size-3.5 shrink-0" />
        <span class="min-w-0 truncate @max-[13.5rem]:hidden">{{ c.label }}</span>
        <template v-if="c.id === 'groups' && badge">
          <span
            v-if="badge.kind === 'mentioned'"
            class="absolute -top-2 right-0.5 rounded-full bg-amber-500 px-1.5 text-[10px] font-medium leading-4 text-white ring-2 ring-background"
            :title="`有 ${groups.totals.mentioned} 条消息点名了您`"
            data-testid="sidebar-group-mentioned"
          >{{ badge.text }}</span>
          <span
            v-else
            class="absolute -top-2 right-0.5 rounded-full bg-primary px-1.5 text-[10px] font-medium leading-4 text-primary-foreground ring-2 ring-background"
            :title="`${groups.totals.unread} 条未读消息`"
            data-testid="sidebar-group-unread"
          >{{ badge.text }}</span>
        </template>
      </button>
    </div>
  </div>
</template>
