<script setup lang="ts">
// 页头上的分支标记（#236）：分支页上写「分支 · 主会话「X」」，点一下回到主会话；主会话上写「N 个分支」，点一下打开分支面板。
// 有分支在等你回答时（#285：主会话页不再重复显示分支的消息，靠它提醒），芯片里多一枚琥珀色的「待答 N」徽标。
// 只是一个按钮外观，逻辑在 lib/branch.ts 的 branchChipView 与调用方。
import { GitBranch } from 'lucide-vue-next'
import type { BranchChipView } from '../../lib/branch'

defineProps<{ chip: BranchChipView }>()
defineEmits<{ (e: 'click'): void }>()
</script>

<template>
  <button
    type="button"
    class="inline-flex min-w-0 max-w-[14rem] shrink items-center gap-1 rounded-sm border border-primary/40 bg-primary/5 px-1.5 py-0.5 text-[10px] sm:text-[11px] leading-4 text-primary cursor-pointer transition-colors outline-none hover:bg-primary/10 focus-visible:ring-1 focus-visible:ring-ring"
    :title="chip.title"
    :data-kind="chip.kind"
    data-testid="session-branch-chip"
    @click="$emit('click')"
  >
    <GitBranch class="size-3 shrink-0" />
    <span class="truncate">{{ chip.text }}</span>
    <span
      v-if="chip.badge"
      class="shrink-0 rounded-full bg-amber-500/15 px-1.5 text-[10px] font-medium leading-4 text-amber-700 dark:text-amber-300"
      :data-count="chip.badge.count"
      data-testid="session-branch-chip-badge"
    >{{ chip.badge.text }}</span>
  </button>
</template>
