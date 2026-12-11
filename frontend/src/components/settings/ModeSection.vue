<script lang="ts">
import { reactive } from 'vue'
import { loadGroupState, type GroupOpenState } from '@/lib/settingsModes'

// 模块级：同一个页面里各页签的分组共用一份展开 / 折叠状态（切页签再回来保持原样），并记在 localStorage 里。
const groupState = reactive<GroupOpenState>(loadGroupState(typeof localStorage === 'undefined' ? null : localStorage))
</script>

<script setup lang="ts">
// 设置页按对话模式分组的外壳（#374）：标题 + 模式小标签 + 一句话说明，点击整行折叠 / 展开。
// 「同步 1:1（兼容）」默认折叠；展开后记住（页签 + 分组为键），下次进来保持。分组的名字与说明见 lib/settingsModes.ts。
import { computed, watch } from 'vue'
import { ChevronDown, ChevronRight } from 'lucide-vue-next'
import { groupKey, isGroupOpen, modeGroup, saveGroupState, type ModeGroupId } from '@/lib/settingsModes'
import { useSettingsUiStore } from '@/stores/settingsUi'

const props = defineProps<{
  /** 所在页签的编号（waiting / prompts / presets），与分组一起决定状态的键。 */
  scope: string
  mode: ModeGroupId
  /** 页签想用自己的说明时覆盖默认说明。 */
  summary?: string
  /** 这一组里有需要被「直达」的小节时填它的编号（settingsUi.requestFocus 用的那个）：直达请求到来时这一组若折叠着就自动展开，免得直达的小节藏在折起来的组里（#394）。 */
  focusKey?: string
}>()

const group = computed(() => modeGroup(props.mode))
const open = computed(() => isGroupOpen(groupState, props.scope, props.mode))

const settingsUi = useSettingsUiStore()
function openForFocus() {
  if (!props.focusKey || settingsUi.focusSection !== props.focusKey || open.value) return
  groupState[groupKey(props.scope, props.mode)] = true
  saveGroupState(typeof localStorage === 'undefined' ? null : localStorage, groupState)
}
// immediate：直达请求先于这个页签挂载时（黄条的「设置」先切分类再挂载），组在第一次渲染前就是展开的；之后到来的请求由监听处理
watch(() => settingsUi.focusSection, openForFocus, { immediate: true })
const bodyId = computed(() => `mode-group-body-${props.scope}-${props.mode}`)
const badgeClass = computed(() => {
  switch (props.mode) {
    case 'async':
      return 'bg-primary/10 border-primary/30 text-primary'
    case 'sync':
      return 'bg-amber-500/10 border-amber-500/30 text-amber-700 dark:text-amber-400'
    default:
      return 'bg-muted border-border/70 text-muted-foreground'
  }
})

function toggle() {
  groupState[groupKey(props.scope, props.mode)] = !open.value
  saveGroupState(typeof localStorage === 'undefined' ? null : localStorage, groupState)
}
</script>

<template>
  <section
    class="rounded-xs border border-border/80 bg-card/20"
    :data-testid="`mode-group-${scope}-${mode}`"
    :data-mode="mode"
    :data-open="open ? 'true' : 'false'"
  >
    <button
      type="button"
      class="w-full flex items-start gap-2 p-3 text-left cursor-pointer hover:bg-muted/30 transition-colors select-none"
      :aria-expanded="open"
      :aria-controls="bodyId"
      :data-testid="`mode-group-toggle-${scope}-${mode}`"
      @click="toggle"
    >
      <component :is="open ? ChevronDown : ChevronRight" class="w-3.5 h-3.5 mt-0.5 text-muted-foreground shrink-0" />
      <div class="min-w-0 flex-1">
        <div class="flex flex-wrap items-center gap-2">
          <span class="text-xs sm:text-sm font-bold font-mono text-foreground">{{ group.title }}</span>
          <span class="px-1.5 py-px rounded-xs border text-[10px] font-mono" :class="badgeClass">{{ group.badge }}</span>
        </div>
        <p class="text-[10px] text-muted-foreground font-sans mt-0.5 leading-relaxed">{{ summary || group.summary }}</p>
      </div>
    </button>
    <div v-show="open" :id="bodyId" role="region" :aria-label="group.title" class="space-y-4 p-3 border-t border-border/70">
      <slot />
    </div>
  </section>
</template>
