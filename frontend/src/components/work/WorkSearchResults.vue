<script setup lang="ts">
// 任务页的检索结果视图（#279）：搜索框里有字时整页换成它。搜的是这张任务板的全部任务（服务端检索，不受清单 500 条 / 已结束近 30 天限制），
// 平铺显示，排序是「编号 > 标题 > 其它」再按最近更新，标题与命中片段里命中的词高亮，翻页用「加载更多」。
// 本组件只负责画：数据与时序（防抖、取消、静默刷新）在 stores/workSearch.ts / lib/workSearchState.ts。
import { computed } from 'vue'
import { ListChecks, Loader2, X } from 'lucide-vue-next'
import PageState from '../shell/PageState.vue'
import WorkTaskRow from './WorkTaskRow.vue'
import {
  WORK_SEARCH_PAGE_SIZE,
  emptyResultHint,
  hitRowSearch,
  hitRows,
  searchModeNote,
  searchSummaryText,
  type WorkSearchHit,
  type WorkSearchInfo,
} from '../../lib/workSearch'
import type { WorkItem, WorkState } from '../../lib/workItems'

const props = defineProps<{
  hits: WorkSearchHit[]
  terms: string[]
  total: number
  scopeTotal: number
  info: WorkSearchInfo
  /** 检索词原文（没有命中时在标题里复述）。 */
  queryText: string
  /** 状态 / 类型筛选正在把命中缩小。 */
  narrowed: boolean
  /** 当前这组条件的第一页已经取回过（没有命中也算）。 */
  searched: boolean
  loading: boolean
  loadingMore: boolean
  hasMore: boolean
  /** 加载下一页失败的原因（空 = 没失败）。 */
  moreError: string
  selectedId?: number | null
  busyId?: number | null
  known?: { workflow_id: string; title?: string }[]
  viewer?: string
  sharedBoard?: boolean
}>()

const emit = defineEmits<{
  (e: 'open', id: number): void
  (e: 'action', item: WorkItem, to: WorkState): void
  (e: 'load-more'): void
  (e: 'clear'): void
}>()

const rows = computed(() => hitRows(props.hits))
const rowSearch = computed(() => hitRowSearch(props.hits, props.terms))
const summary = computed(() => searchSummaryText(props.total, props.scopeTotal, props.narrowed))
const note = computed(() => searchModeNote(props.info))
/** 「再加载 N 条」里的 N：下一页最多这么多，不足一页时是剩下的条数。 */
const nextCount = computed(() => Math.max(1, Math.min(WORK_SEARCH_PAGE_SIZE, props.total - props.hits.length)))
</script>

<template>
  <div class="flex min-h-full flex-col" data-testid="work-search-results" :data-query="queryText" :aria-busy="loading ? 'true' : undefined">
    <!-- 顶上一句话：找到几个、在多少个任务里找的；右边是退出搜索 -->
    <div class="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-border/50 px-3 py-2 text-xs text-muted-foreground sm:px-6">
      <span role="status" aria-live="polite" class="inline-flex items-center gap-1.5" data-testid="work-search-summary">
        <Loader2 v-if="loading" class="size-3 animate-spin motion-reduce:animate-none" aria-hidden="true" />
        {{ summary }}
      </span>
      <span v-if="note" class="text-amber-700 dark:text-amber-300" data-testid="work-search-note">{{ note }}</span>
      <button
        type="button"
        class="ml-auto inline-flex cursor-pointer items-center gap-0.5 text-primary hover:underline"
        data-testid="work-search-clear"
        @click="emit('clear')"
      ><X class="size-3" aria-hidden="true" />退出搜索，回到任务清单</button>
    </div>

    <!-- 命中列表：换检索词的间隙保留上一批并略微变淡，不先闪成空白 -->
    <div v-if="hits.length" class="transition-opacity duration-150 motion-reduce:transition-none" :class="loading ? 'opacity-60' : ''" data-testid="work-search-list">
      <WorkTaskRow
        v-for="(r, i) in rows"
        :key="r.item.id"
        :row="r"
        :search="rowSearch[i]"
        show-module
        :selected="selectedId === r.item.id"
        :busy="busyId === r.item.id"
        :known="known"
        :viewer="viewer"
        :shared-board="sharedBoard"
        @open="id => emit('open', id)"
        @action="(item, to) => emit('action', item, to)"
      />
    </div>

    <PageState v-else-if="searched && !loading" kind="empty" :icon="ListChecks" :title="`没有找到「${queryText}」`" class="animate-in fade-in duration-300 motion-reduce:animate-none" data-testid="work-search-empty">
      <p>{{ emptyResultHint(narrowed) }}</p>
    </PageState>
    <PageState v-else kind="loading" title="搜索中…" data-testid="work-search-loading" />

    <!-- 翻页 -->
    <div v-if="hits.length" class="px-3 py-4 text-center text-xs text-muted-foreground sm:px-6" data-testid="work-search-more">
      <p v-if="moreError" class="mb-2 text-destructive" role="alert">
        加载下一页失败：{{ moreError }}
        <button type="button" class="ml-1 cursor-pointer underline" data-testid="work-search-more-retry" @click="emit('load-more')">重试</button>
      </p>
      <button
        v-if="hasMore && !moreError"
        type="button"
        :disabled="loadingMore"
        class="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-xs border border-border/80 px-3 text-xs text-foreground hover:bg-muted disabled:cursor-wait disabled:opacity-60"
        data-testid="work-search-load-more"
        @click="emit('load-more')"
      >
        <Loader2 v-if="loadingMore" class="size-3 animate-spin motion-reduce:animate-none" aria-hidden="true" />
        {{ loadingMore ? '加载中…' : `再加载 ${nextCount} 条` }}
      </button>
      <p v-else-if="!hasMore && !moreError" data-testid="work-search-end">已显示全部 {{ total }} 个命中</p>
    </div>
  </div>
</template>
