<script setup lang="ts">
// 异步对话场景的「收尾」芯片（#376，取代 #123 的回复窗口倒计时）：只回答一件事——智能体现在能不能收尾。
//   [图标] 可收尾 | 未完成 3 | 未读 2 | 已放行        （追问用完仍带着没做完的事结束过一轮时，旁边多一个黄色记号）
// 判定只看事实（没读的收件箱、未完成的任务、没接上的答复），不再按时间等：智能体发完最终汇报就结束，不会为等你回复而计时。
// 点开：未完成项清单、「本次放行」、严格收尾门开关（见 WrapupGatePanel）。
// 弹层里的「评审」「暂缓」「本次放行」要点两次才生效（#387）：有按钮正处在确认态时，第一个 Esc 只取消确认、不关弹层，再按一次才关。
// 文字没有任何随时间变化的部分，只在任务、收件箱、放行等事件发生时才变（事件来自服务端推送，不靠轮询）。
// 弹层高度不超过上下方的可用空间，内容再长也在弹层里滚动：手机上芯片上方只有约 500 px，回执里的 wrapup: 行变长后（#424）顶部曾被裁出视口外。
import { computed, ref } from 'vue'
import { CircleCheck, Lock, LockOpen, TriangleAlert } from 'lucide-vue-next'
import { useSessionStore } from '../../stores/session'
import { wrapupChip } from '../../lib/wrapupGate'
import WrapupGatePanel from './WrapupGatePanel.vue'
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from '../ui/dropdown-menu'

const sessionStore = useSessionStore()
const mode = computed(() => sessionStore.asyncMode)
const view = computed(() => wrapupChip(mode.value))

const menuOpen = ref(false)
const gatePanel = ref<InstanceType<typeof WrapupGatePanel> | null>(null)

/** Esc：收尾门里有上膛的按钮就只取消它（preventDefault 让下拉菜单别关），没有就照常关弹层。 */
function onMenuEscape(e: KeyboardEvent) {
  if (gatePanel.value?.cancelConfirm()) e.preventDefault()
}
const icon = computed(() => ({ blocked: Lock, ready: CircleCheck, released: LockOpen })[view.value?.kind ?? 'ready'])
const iconClass = computed(() => ({
  blocked: 'text-primary',
  ready: 'text-emerald-500',
  released: 'text-amber-500',
})[view.value?.kind ?? 'ready'])
const textClass = computed(() => (view.value?.kind === 'ready' ? 'text-muted-foreground' : 'text-foreground'))
</script>

<template>
  <div v-if="view" class="flex items-center gap-1 shrink-0">
    <DropdownMenu v-model:open="menuOpen">
      <DropdownMenuTrigger as-child>
        <button
          type="button"
          data-testid="wrapup-chip"
          :data-kind="view.kind"
          :data-pending="view.pending"
          :data-unread="view.unread"
          :data-note="view.noteLeft"
          :aria-label="`收尾状态：${view.text}`"
          :title="view.title"
          class="text-[11px] sm:text-xs px-2 sm:px-2.5 py-1 rounded-sm border transition-all shadow-2xs flex items-center gap-1.5 cursor-pointer shrink-0 bg-card/95 hover:bg-muted border-border/80 text-foreground backdrop-blur-xs select-none font-mono outline-none focus-visible:ring-1 focus-visible:ring-ring"
          @contextmenu.prevent="menuOpen = true"
        >
          <component :is="icon" class="w-3.5 h-3.5 shrink-0" :class="iconClass" />
          <span data-testid="wrapup-chip-text" class="font-medium" :class="textClass">{{ view.text }}</span>
          <span
            v-if="view.noteLeft > 0"
            data-testid="wrapup-chip-note"
            class="flex items-center gap-0.5 rounded-xs bg-amber-500/15 px-1 text-[10px] tabular-nums text-amber-700 dark:text-amber-300"
            :title="`智能体带着 ${view.noteLeft} 项没做完的事结束过一轮（追问已用完）`"
          ><TriangleAlert class="w-3 h-3" />{{ view.noteLeft }}</span>
        </button>
      </DropdownMenuTrigger>

      <DropdownMenuContent
        align="start"
        data-testid="wrapup-menu"
        class="w-72 max-h-[calc(var(--radix-dropdown-menu-content-available-height)-0.5rem)] overflow-y-auto overflow-x-hidden overscroll-contain p-1 font-mono text-xs shadow-modal border border-border bg-popover"
        @escape-key-down="onMenuEscape"
      >
        <WrapupGatePanel v-if="mode?.workflow_id" ref="gatePanel" :workflow-id="mode.workflow_id" @navigate="menuOpen = false" />
      </DropdownMenuContent>
    </DropdownMenu>
  </div>
</template>
