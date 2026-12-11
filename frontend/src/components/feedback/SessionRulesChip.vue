<script setup lang="ts">
// 输入区工具条上的「会话规范」按钮（#232 常驻 + #388 合并授权；#422 统一成一个按钮）：固定的一个入口，标题就是「会话规范」，
// 点开的是同一个弹窗（SessionRulesDialog：授权 / 常驻规则 / 唤醒词三个页签）。
// 以前是一个胶囊两个半边——左半「授权：名字 L1」只在异步生效时才有，右半「常驻 · v2」——同步 / 异步、在线 / 离线之间来回变形，
// 还把规则文字全摊在工具条上。现在按钮上只有标题和一个小圆点（常驻规则：智能体读到没有；待读时黄点闪动），
// 授权与常驻的现状在悬停说明里，细节点开看。
import { computed, watch } from 'vue'
import { ScrollText } from 'lucide-vue-next'
import SessionRulesDialog from './SessionRulesDialog.vue'
import { residentReadState } from '@/lib/residentPrompt'
import { RULES_ENTRY_TITLE, rulesEntryDotState, rulesEntryTitle } from '@/lib/sessionRules'
import { useSessionStore } from '@/stores/session'
import { useWorkflowPromptsStore } from '@/stores/workflowPrompts'

const props = defineProps<{ workflowId: string }>()

const store = useWorkflowPromptsStore()
const sessionStore = useSessionStore()

// 弹窗开关放在 store 里：手机页头「⋯」菜单里的「会话规范」条目打开的是同一个弹窗
const open = computed({
  get: () => store.dialogFor === props.workflowId,
  set: (v: boolean) => {
    if (v) store.openDialog(props.workflowId)
    else if (store.dialogFor === props.workflowId) store.closeDialog()
  },
})

const view = computed(() => store.view(props.workflowId))
const state = computed(() => rulesEntryDotState(view.value))
const title = computed(() => rulesEntryTitle(sessionStore.asyncMode, view.value))

watch(
  () => props.workflowId,
  id => {
    if (id) void store.load(id)
    if (store.dialogFor && store.dialogFor !== id) store.closeDialog()
  },
  { immediate: true },
)

const dotClass = computed(() => {
  switch (state.value) {
    case 'unread':
      return 'bg-amber-500 animate-pulse'
    case 'read':
      return 'bg-emerald-500'
    default:
      return 'bg-muted-foreground/40'
  }
})

const ariaLabel = computed(() => {
  const s = residentReadState(view.value)
  return s === 'unread' ? `${RULES_ENTRY_TITLE}（常驻规则有智能体还没读到的新版本）` : RULES_ENTRY_TITLE
})
</script>

<template>
  <button
    type="button"
    data-testid="session-rules-chip"
    :data-state="state"
    :title="title"
    :aria-label="ariaLabel"
    class="text-[11px] sm:text-xs px-2 sm:px-2.5 py-1 rounded-sm border shadow-2xs shrink-0 flex items-center gap-1.5 cursor-pointer bg-card/95 hover:bg-muted border-border/80 text-foreground backdrop-blur-xs select-none font-mono transition-colors outline-none focus-visible:ring-1 focus-visible:ring-ring"
    @click="store.openDialog(workflowId)"
  >
    <ScrollText class="w-3.5 h-3.5 text-primary" />
    <span data-testid="session-rules-chip-text">{{ RULES_ENTRY_TITLE }}</span>
    <span class="w-1.5 h-1.5 rounded-full shrink-0" :class="dotClass" aria-hidden="true" data-testid="session-rules-chip-dot" />
  </button>
  <SessionRulesDialog v-model:open="open" :workflow-id="workflowId" />
</template>
