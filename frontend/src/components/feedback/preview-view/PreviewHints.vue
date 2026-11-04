<script setup lang="ts">
// 「相关线索」条（#303 D，Q191 a）：您发的这条消息（回复或追加）上，服务端在后台挂了哪几条「可能相关的旧内容」。
//
// 智能体读到这条消息时一并看到的就是这几行：时间 · 类型 · 标题 · 编号；只是线索，不是指令，也不展开正文。
// 没有线索（绝大多数消息）、功能关闭、或还没算好时整条不渲染，所以不占位。
// 线索是在后台算的：智能体读取这条消息时如果还没算好，就没有随消息带过去，这里标「读取时还没算好」（悬停看后续怎么补）。
import { computed } from 'vue'
import { Lightbulb } from 'lucide-vue-next'
import type { SearchHint } from '../../../api/types'
import { HINTS_DISCLAIMER, hintChips, hintsHeadline, hintsLateTitle, hintsReadLate } from '../../../lib/searchHints'

const props = defineProps<{
  hints?: SearchHint[] | null
  /** 线索算好的时间。 */
  hintsAt?: string | null
  /** 智能体读取这条消息的时间（回复：取走时间；追加：读取时间）；还没读为空。 */
  readAt?: string | null
  /** 回复与追加被补发的路径不同，「读取时还没算好」的说明也不同。 */
  kind: 'reply' | 'append'
}>()

const chips = computed(() => hintChips(props.hints))
const late = computed(() => hintsReadLate(props.readAt, props.hintsAt))
</script>

<template>
  <div
    v-if="chips.length > 0"
    class="min-w-0 rounded-xs border border-dashed border-border/80 bg-muted/30 px-2 py-1.5"
    data-testid="message-hints"
    :data-kind="kind"
    :data-count="chips.length"
    :data-late="late ? '1' : '0'"
  >
    <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-[10px] text-muted-foreground">
      <span class="inline-flex items-center gap-1 text-foreground/80">
        <Lightbulb class="size-3 text-primary" />
        <span>{{ hintsHeadline(chips.length) }}</span>
      </span>
      <span class="text-muted-foreground/80">{{ HINTS_DISCLAIMER }}</span>
      <span
        v-if="late"
        class="rounded-xs border border-amber-500/30 bg-amber-500/15 px-1 text-amber-600 dark:text-amber-400"
        :title="hintsLateTitle(kind)"
        data-testid="message-hints-late"
      >读取时还没算好</span>
    </div>
    <ul class="mt-1 flex flex-col gap-1">
      <li
        v-for="c in chips"
        :key="c.key"
        class="flex min-w-0 items-baseline gap-1.5 rounded-xs border border-border/70 bg-background/70 px-1.5 py-0.5 text-[11px] leading-snug"
        data-testid="message-hint"
        :data-kind="c.kind"
        :title="c.tooltip"
      >
        <span v-if="c.timeText" class="shrink-0 font-mono text-[10px] text-muted-foreground">{{ c.timeText }}</span>
        <span class="shrink-0 rounded-xs bg-muted px-1 font-mono text-[10px] text-foreground">{{ c.kindLabel }}</span>
        <span class="min-w-0 flex-1 truncate text-foreground">{{ c.title }}</span>
        <span v-if="c.ref" class="max-w-[45%] shrink truncate font-mono text-[10px] text-muted-foreground">{{ c.ref }}</span>
      </li>
    </ul>
  </div>
</template>
