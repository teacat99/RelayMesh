<script setup lang="ts">
// 恢复胶囊提醒的「实时清单」（#348，设置页里的那一块）：最近几天有活动的会话各自此刻的状态——已关闭 / 无新进展 / 未到点 / 已到点（以及为什么没出声），
// 到点的排在最前；每一行可以对这个会话单独设置（覆盖全局的几项），也可以直接打开这个会话。
// 判定都是服务端现算的（和真正发提醒时用的是同一个函数），这里只负责呈现；打开期间每分钟自动刷新，也可以手动刷新。
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { Loader2, RefreshCw } from 'lucide-vue-next'
import CapsuleOverrideEditor from './CapsuleOverrideEditor.vue'
import { describeOverride, describeStatus, type CapsuleReminderView, type StatusTone } from '../../lib/capsuleReminder'
import type { CapsuleOverride } from '../../lib/capsuleSettings'
import { useCapsuleReminderStore } from '../../stores/capsuleReminder'
import { useNotifyPrefsStore } from '../../stores/notifyPrefs'
import { useSessionStore } from '../../stores/session'
import { useSettingsStore } from '../../stores/settings'

const store = useCapsuleReminderStore()
const notifyPrefs = useNotifyPrefsStore()
const sessionStore = useSessionStore()
const settingsStore = useSettingsStore()
const router = useRouter()

onMounted(() => store.activateList())
onBeforeUnmount(() => store.deactivateList())

/** 会话标题（取不到退回工作流编号）：建一次表，清单有上百行时不必每行去翻会话列表。 */
const titles = computed(() => {
  const m = new Map<string, string>()
  for (const s of sessionStore.sessions) {
    if (s.workflow_id && s.title && !m.has(s.workflow_id)) m.set(s.workflow_id, s.title)
  }
  return m
})
function labelOf(wf: string): string {
  return titles.value.get(wf) || wf
}

const nowMs = computed(() => store.listNowMs ?? Date.now())
const INITIAL_ROWS = 12
const showAll = ref(false)
const rows = computed(() => (showAll.value ? store.list : store.list.slice(0, INITIAL_ROWS)))
const hiddenCount = computed(() => Math.max(0, store.list.length - INITIAL_ROWS))
const dueCount = computed(() => store.list.filter(v => v.status === 'due').length)

const toneClass: Record<StatusTone, string> = {
  muted: 'border-border/70 bg-muted/40 text-muted-foreground',
  ok: 'border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400',
  warn: 'border-border bg-muted/60 text-foreground/80',
  due: 'border-amber-500/60 bg-amber-500/20 font-semibold text-amber-800 dark:text-amber-300',
}

function statusOf(v: CapsuleReminderView) {
  return describeStatus(v, nowMs.value)
}

const editing = ref('')
function toggleEdit(wf: string) {
  editing.value = editing.value === wf ? '' : wf
}
async function saveOverride(wf: string, ov: CapsuleOverride | null) {
  if (await store.saveOverride(wf, ov)) editing.value = ''
}

function openWorkflow(wf: string) {
  settingsStore.closeSettings()
  void router.push({ path: '/', query: { wf } })
}
</script>

<template>
  <div class="space-y-2 border-t border-border/60 pt-3" data-testid="capsule-live">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="text-[11px] font-semibold text-foreground">
        实时清单
        <span class="font-normal text-muted-foreground">
          最近 {{ store.listWindowDays }} 天有活动的会话<template v-if="store.listLoaded">，共 {{ store.list.length }} 个<template v-if="dueCount > 0">，其中 {{ dueCount }} 个已到点</template></template>
        </span>
      </div>
      <button
        type="button"
        class="inline-flex h-7 items-center gap-1 rounded-xs border border-border/80 bg-background px-2 text-[11px] text-muted-foreground hover:bg-muted hover:text-foreground cursor-pointer disabled:opacity-60"
        :disabled="store.listLoading"
        data-testid="capsule-live-refresh"
        @click="store.loadList()"
      >
        <Loader2 v-if="store.listLoading" class="size-3 animate-spin" />
        <RefreshCw v-else class="size-3" />
        刷新
      </button>
    </div>

    <p v-if="!notifyPrefs.capsule.enabled" class="text-[11px] text-muted-foreground" data-testid="capsule-live-disabled">总开关已关闭：下面各会话都不会被提醒（单独打开的除外）。</p>

    <p v-if="store.listError" role="alert" class="text-[11px] text-destructive" data-testid="capsule-live-error">{{ store.listError }}</p>

    <p v-if="store.listLoaded && store.list.length === 0 && !store.listError" class="text-[11px] text-muted-foreground" data-testid="capsule-live-empty">
      最近没有活跃的会话。
    </p>
    <p v-else-if="!store.listLoaded && !store.listError" class="text-[11px] text-muted-foreground">正在读取……</p>

    <ul v-if="rows.length" class="space-y-1.5" data-testid="capsule-live-list">
      <li
        v-for="v in rows"
        :key="v.workflow_id"
        class="rounded-xs border border-border/70 bg-background/60 p-2"
        :data-testid="`capsule-live-row-${v.workflow_id}`"
        :data-status="v.status"
        :data-hold="v.hold"
      >
        <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
          <span class="min-w-0 max-w-full truncate text-xs font-semibold text-foreground" :title="v.workflow_id">{{ labelOf(v.workflow_id) }}</span>
          <span class="inline-flex shrink-0 items-center rounded-xs border px-1.5 py-px text-[10px]" :class="toneClass[statusOf(v).tone]" data-testid="capsule-live-status">
            {{ statusOf(v).label }}
          </span>
          <span
            v-if="v.override"
            class="inline-flex shrink-0 items-center rounded-xs border border-primary/40 bg-primary/10 px-1.5 py-px text-[10px] text-primary"
            :title="describeOverride(v.override)"
            data-testid="capsule-live-override-badge"
          >
            单独设置
          </span>
          <span class="ml-auto flex shrink-0 items-center gap-1.5">
            <button
              type="button"
              class="h-7 rounded-xs border border-border/80 bg-background px-2 text-[11px] hover:bg-muted cursor-pointer"
              :data-testid="`capsule-live-edit-${v.workflow_id}`"
              :aria-expanded="editing === v.workflow_id"
              @click="toggleEdit(v.workflow_id)"
            >
              {{ editing === v.workflow_id ? '收起' : '单独设置' }}
            </button>
            <button
              type="button"
              class="h-7 rounded-xs border border-border/80 bg-background px-2 text-[11px] hover:bg-muted cursor-pointer"
              :data-testid="`capsule-live-open-${v.workflow_id}`"
              @click="openWorkflow(v.workflow_id)"
            >
              打开
            </button>
          </span>
        </div>
        <p class="mt-1 text-[10px] leading-relaxed text-muted-foreground" data-testid="capsule-live-detail">{{ statusOf(v).detail }}</p>
        <CapsuleOverrideEditor
          v-if="editing === v.workflow_id"
          :key="`${v.workflow_id}:${v.override ? JSON.stringify(v.override) : ''}`"
          :view="v"
          :global="notifyPrefs.capsule"
          :limits="notifyPrefs.capsuleLimits"
          :busy="!!store.busy[v.workflow_id]"
          @save="(ov: CapsuleOverride | null) => saveOverride(v.workflow_id, ov)"
          @cancel="editing = ''"
        />
      </li>
    </ul>

    <button
      v-if="!showAll && hiddenCount > 0"
      type="button"
      class="text-[11px] text-muted-foreground underline underline-offset-2 hover:text-foreground cursor-pointer"
      data-testid="capsule-live-more"
      @click="showAll = true"
    >
      显示全部（还有 {{ hiddenCount }} 个）
    </button>
  </div>
</template>
