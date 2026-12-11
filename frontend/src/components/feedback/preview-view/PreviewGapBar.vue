<script setup lang="ts">
// 间隙窗口顶部的细条（#353 A1）：轮次之间 / 提问与回复之间的间隙条目很多时，只先渲染最新的一批，更早的由这条细条提示「还有多少条没展开」，
// 并给出手动展开的入口（展开更多 = 一批；全部展开 = 一路补到头，浏览器自带的 Ctrl+F 想搜整个间隙时用）。
// 与末尾的细条（PreviewMessageList 里 data-testid="tail-unexpanded" 那一条）同一套外观与话术；向上滚动够到它时列表会自动展开，不必点。
// 它不带 data-timeline-key / data-rail-kind / data-gap-key：不是时间线上的条目，不进右侧轨，也不当作「已渲染的第一块」；
// data-gap-bar 是列表按间隙键找它的标记（点「展开更多」时把它带到视口顶端）。
defineProps<{
  /** 间隙键：轮次的会话号（这一轮之前的间隙）或 in:<会话号>（提问与回复之间）。 */
  gapKey: string
  /** 还有多少块没渲染（窗口起点下标）。 */
  hiddenBlocks: number
  /** 这个间隙一共有多少块（e2e 与排障据此核对 rendered + hidden = total）。 */
  totalBlocks: number
  /** 这些块一共有多少条条目（一摞卡片算多条）。 */
  hiddenEntries: number
  /** 「全部展开」进行中：显示进度话术，不再给按钮。 */
  expanding: boolean
}>()
const emit = defineEmits<{ more: []; all: [] }>()
</script>

<template>
  <div
    class="flex flex-wrap items-center justify-center gap-x-3 gap-y-1.5 rounded-xs border border-dashed border-border/70 bg-muted/30 px-3 py-1.5 font-mono text-[11px] text-muted-foreground"
    data-testid="gap-unexpanded"
    :data-gap-bar="gapKey"
    :data-hidden-blocks="hiddenBlocks"
    :data-gap-total="totalBlocks"
    :data-hidden-entries="hiddenEntries"
  >
    <span v-if="expanding" class="animate-pulse" data-testid="gap-expanding">正在展开更早的 {{ hiddenEntries }} 条……</span>
    <template v-else>
      <span>更早还有 {{ hiddenEntries }} 条未展开（向上滚动会自动展开）</span>
      <button
        type="button"
        class="cursor-pointer select-none rounded-xs border border-border/80 px-2 py-0.5 transition-colors hover:border-primary/50 hover:text-foreground"
        data-testid="gap-expand"
        @click="emit('more')"
      >展开更多</button>
      <button
        type="button"
        class="cursor-pointer select-none rounded-xs border border-border/80 px-2 py-0.5 transition-colors hover:border-primary/50 hover:text-foreground"
        data-testid="gap-expand-all"
        @click="emit('all')"
      >全部展开</button>
    </template>
  </div>
</template>
