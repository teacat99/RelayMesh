<script setup lang="ts">
// 任务计划字段的徽标（#330 R2）：已逾期 / 临近、被阻塞、待到点、可开工。文案与色调由 lib/workSchedule.ts 的 scheduleBadges 算好，
// 这里只负责画；调用方用共享慢时钟（useCoarseNow）算出 badges 再传进来，不要把「现在」当 prop 灌给每一行（#219）。
import type { ScheduleBadge } from '../../lib/workSchedule'
import { TONE_CLASSES } from './tone'

defineProps<{ badges: ScheduleBadge[] }>()
</script>

<template>
  <span v-if="badges.length" class="flex min-w-0 flex-wrap items-center gap-1 text-[10px]" data-testid="work-schedule-badges">
    <span
      v-for="b in badges"
      :key="b.key"
      class="inline-flex max-w-full items-center rounded-xs border px-1 py-px leading-none"
      :class="TONE_CLASSES[b.tone].badge"
      :title="b.title"
      :data-schedule="b.key"
      :data-testid="`work-schedule-${b.key}`"
    ><span class="truncate">{{ b.label }}</span></span>
  </span>
</template>
