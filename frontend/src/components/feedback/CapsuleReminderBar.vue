<script setup lang="ts">
// 会话页顶部的「恢复胶囊该更新了」黄条（#348，渠道「提醒我」）：这个会话的恢复胶囊久没更新（时间、轮数到点，或阶段 / 交付变了），
// 提醒你一句，并给出三个动作——把提醒交给智能体、稍后再说（或今天不再提醒）、去调规则。
//
// 是否显示完全由服务端的判定决定（判定里已经算进了渠道开关、稍后提醒、星期与时段）；这里只在「这个会话的有效配置会打开黄条」时才去取判定，
// 默认配置（黄条渠道默认关）下打开任何会话都是零请求。状态变化靠 SSE（capsule_reminder_changed）通知重取，另有一个兜底的定时刷新。
import { computed, onBeforeUnmount, watch } from 'vue'
import { useRouter } from 'vue-router'
import { ChevronDown, Pill } from 'lucide-vue-next'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '../ui/dropdown-menu'
import { SNOOZE_OPTIONS, barEligible, showsBar } from '../../lib/capsuleReminder'
import { useCapsuleReminderStore } from '../../stores/capsuleReminder'
import { useNotifyPrefsStore } from '../../stores/notifyPrefs'
import { useSettingsStore } from '../../stores/settings'
import { useSettingsUiStore } from '../../stores/settingsUi'

const props = defineProps<{ workflowId: string }>()

const store = useCapsuleReminderStore()
const prefs = useNotifyPrefsStore()
const settingsStore = useSettingsStore()
const settingsUi = useSettingsUiStore()
const router = useRouter()

// 偏好还没取到时不判断（否则默认值会让人误以为「没开」而丢掉一次取数；取到之后 watch 会立刻再跑一次）
const eligible = computed(() => prefs.loaded && barEligible(prefs.prefs, props.workflowId))

watch(
  [() => props.workflowId, eligible] as const,
  ([wf, ok]) => store.track(wf, ok),
  { immediate: true },
)
onBeforeUnmount(() => store.track('', false))

const view = computed(() => store.barView(props.workflowId))
const visible = computed(() => showsBar(view.value))
const busy = computed(() => !!store.busy[props.workflowId])

function nudge() {
  void store.nudge(props.workflowId)
}

function openSettings() {
  // 「恢复胶囊提醒」在「等待策略」页签的「共用」组里（#394，原来在「外观与通知」）
  settingsUi.enter('relay', 'waiting')
  settingsUi.requestFocus('capsule-reminder')
  if (window.innerWidth < 768) void router.push({ path: '/settings', query: { module: 'relay' } })
  else settingsStore.openSettings()
}

const actionClass =
  'inline-flex h-6 shrink-0 items-center gap-1 rounded-xs border border-amber-500/40 bg-background/70 px-2 text-[11px] font-medium text-foreground transition-colors hover:bg-amber-500/15 focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-amber-500/60 disabled:cursor-not-allowed disabled:opacity-60 cursor-pointer'
</script>

<template>
  <div
    v-if="visible && view"
    role="status"
    class="flex w-full shrink-0 flex-wrap items-center gap-x-3 gap-y-1.5 border-b border-amber-500/40 bg-amber-500/10 px-3 py-1.5 sm:px-6"
    data-testid="capsule-reminder-bar"
  >
    <Pill class="size-3.5 shrink-0 text-amber-600 dark:text-amber-400" aria-hidden="true" />
    <span class="min-w-0 flex-1 basis-56 text-xs leading-snug text-foreground" data-testid="capsule-reminder-text">{{ view.user_text }}</span>
    <div class="flex shrink-0 flex-wrap items-center gap-1.5">
      <button
        type="button"
        :class="actionClass"
        :disabled="busy"
        title="把「请保存恢复胶囊」作为你的追加指令交给这个会话的智能体；之后这条提示会先收起一个冷却周期"
        data-testid="capsule-reminder-nudge"
        @click="nudge"
      >
        提醒智能体
      </button>
      <DropdownMenu>
        <DropdownMenuTrigger as-child>
          <button type="button" :class="actionClass" :disabled="busy" data-testid="capsule-reminder-snooze">
            稍后<ChevronDown class="size-3" aria-hidden="true" />
          </button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" class="min-w-[10rem] text-xs" data-testid="capsule-reminder-snooze-menu">
          <DropdownMenuItem
            v-for="opt in SNOOZE_OPTIONS"
            :key="opt.id"
            class="text-xs"
            :data-testid="`capsule-reminder-snooze-${opt.id}`"
            @select="store.snooze(props.workflowId, opt)"
          >
            {{ opt.label }}
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <button type="button" :class="actionClass" title="调整提醒规则（等待策略 → 恢复胶囊提醒）" data-testid="capsule-reminder-settings" @click="openSettings">
        设置
      </button>
    </div>
  </div>
</template>
