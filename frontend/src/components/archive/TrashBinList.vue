<script setup lang="ts">
// 归档库里的「最近删除」（#292 会话、#321 群聊）：已移进回收站、还在保留期内的会话与群聊并在同一个列表里，按删除时间从新到旧。
// 每条显示类型、范围、删除时间与剩余天数，可以一键恢复；到期的由服务端自动清除，这里不提供「立即彻底删除」（要彻底清掉就等它到期）。
import { onMounted, ref } from 'vue'
import { toast } from 'vue-sonner'
import { Clock, FolderGit2, RotateCcw, Users, Workflow } from 'lucide-vue-next'
import Button from '../ui/button/Button.vue'
import Badge from '../ui/badge/Badge.vue'
import PageState from '../shell/PageState.vue'
import { workErrorMessage } from '../../api/workItems'
import { useSessionStore } from '../../stores/session'
import { useTrashStore } from '../../stores/trash'
import {
  daysLeftText,
  daysLeftTone,
  groupRestoreToastText,
  groupTrashItemGrantNote,
  groupTrashItemName,
  groupTrashItemScopeText,
  restoreToastText,
  trashedAtText,
  trashItemName,
  trashItemScopeText,
  type TrashEntry,
} from '../../lib/trash'

const trash = useTrashStore()
const sessionStore = useSessionStore()

// 正在恢复的条目（按 entry.key，会话与群聊的编号可能相同）：恢复期间所有恢复按钮不可点，避免同时发出两个恢复
const restoring = ref<string | null>(null)
// 「今天 / 昨天」的判断基准：进入页面时取一次，够用（列表不会开着过夜不刷新）
const now = ref(new Date())

onMounted(() => {
  now.value = new Date()
  void trash.fetch()
})

async function restore(e: TrashEntry) {
  if (restoring.value !== null) return
  restoring.value = e.key
  try {
    if (e.kind === 'workflow') {
      const res = await trash.restore(e.item.id)
      toast.success(restoreToastText(res))
      // 恢复的轮次回到归档库：不等实时事件，立刻校准一次会话列表（事件稍后到达只会再校准一次）
      void sessionStore.fetchSessions().catch(() => {})
    } else {
      // 群聊恢复后仍是已归档状态；群列表由服务端的实时事件（conversation_updated）与群聊页每次打开时的重取校准
      const res = await trash.restoreGroup(e.item.id)
      // 带「授权不会自动还原」之类的长提示时多留一会儿，让人读得完
      toast.success(groupRestoreToastText(res), { duration: res.revoked_grants.length > 0 || res.project_cleared || res.left_members > 0 ? 12000 : 4000 })
    }
  } catch (err) {
    toast.error('恢复失败：' + workErrorMessage(err, '请稍后重试'))
    void trash.fetch()
  } finally {
    restoring.value = null
  }
}

const TONE_CLASS = {
  danger: 'border-destructive/50 text-destructive',
  warn: 'border-amber-500/50 text-amber-700 dark:text-amber-300',
  muted: '',
} as const

// 两种条目共用同一张卡：差异（名字、范围文字、附注、编号、目录）都在这几个小函数里，模板不必再按类型分叉
function nameOf(e: TrashEntry): string {
  return e.kind === 'workflow' ? trashItemName(e.item) : groupTrashItemName(e.item)
}
function scopeOf(e: TrashEntry): string {
  return e.kind === 'workflow' ? trashItemScopeText(e.item) : groupTrashItemScopeText(e.item)
}
function noteOf(e: TrashEntry): string {
  return e.kind === 'group' ? groupTrashItemGrantNote(e.item) : ''
}
function refOf(e: TrashEntry): string {
  return e.kind === 'workflow' ? e.item.workflow_id : e.item.group_id
}
function dirOf(e: TrashEntry): string {
  return e.kind === 'workflow' ? (e.item.project_directory ?? '') : ''
}
function restoreHint(e: TrashEntry): string {
  return e.kind === 'workflow'
    ? '从回收站恢复：所有轮次按原来的时间回到归档库'
    : '从回收站恢复：整个群原样回来（仍是已归档状态；被撤销的群授权不会自动还原）'
}
</script>

<template>
  <div class="flex h-full flex-col space-y-3" data-testid="trash-bin">
    <p class="rounded-xs border border-border/60 bg-muted/40 px-3 py-2 font-mono text-[11px] leading-relaxed text-muted-foreground" data-testid="trash-hint">
      已删除的会话和群聊保留 {{ trash.retentionDays }} 天，到期后自动彻底清除；期间可以随时恢复。会话恢复后回到归档库（仍是已归档状态）；群聊恢复后仍是已归档状态，删除时被撤销的群授权不会自动还原。
    </p>

    <div class="min-h-[320px] flex-1 space-y-3 overflow-y-auto pr-1">
      <PageState v-if="!trash.loaded && trash.loading" kind="loading" title="正在读取回收站…" data-testid="trash-loading-state" />
      <PageState v-else-if="!trash.loaded && trash.error" kind="error" title="回收站没读出来" :hint="trash.error" data-testid="trash-load-failed">
        <template #actions>
          <Button variant="outline" size="sm" class="text-xs max-md:min-h-11" @click="trash.fetch()">重试</Button>
        </template>
      </PageState>
      <PageState
        v-else-if="trash.entries.length === 0"
        kind="empty"
        title="回收站是空的"
        hint="在「已归档」里删除的会话、在「群聊」页勾选「显示已归档」后删除的群聊，都会先放到这里，保留期内都能恢复"
        data-testid="trash-empty"
      />

      <div
        v-for="e in trash.entries"
        :key="e.key"
        data-testid="trash-card"
        :data-trash-id="e.item.id"
        :data-trash-kind="e.kind"
        :data-workflow-id="e.kind === 'workflow' ? e.item.workflow_id : undefined"
        :data-group-id="e.kind === 'group' ? e.item.group_id : undefined"
        class="space-y-2.5 rounded-sm border border-border/80 bg-card/60 p-4 shadow-2xs transition-all hover:bg-muted/30"
      >
        <!-- 与归档卡同一套换行规则：手机上一行放不下「标题 + 徽章 + 按钮」时，按钮另起一行靠右 -->
        <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
          <div class="flex min-w-0 flex-1 basis-48 items-center gap-2">
            <Users v-if="e.kind === 'group'" class="h-3.5 w-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
            <Workflow v-else class="h-3.5 w-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
            <h3 class="truncate text-xs font-semibold tracking-tight text-foreground sm:text-sm" data-testid="trash-title">{{ nameOf(e) }}</h3>
            <Badge
              v-if="e.kind === 'group'"
              variant="secondary"
              class="shrink-0 rounded-xs px-1.5 py-0 font-mono text-[10px] font-normal"
              data-testid="trash-kind-badge"
            >
              群聊
            </Badge>
            <Badge
              variant="outline"
              class="shrink-0 rounded-xs px-1.5 py-0 font-mono text-[10px] font-normal"
              :class="TONE_CLASS[daysLeftTone(e.item.days_left)]"
              data-testid="trash-days-left"
            >
              {{ daysLeftText(e.item.days_left) }}
            </Badge>
          </div>

          <div class="ml-auto flex shrink-0 items-center gap-1.5">
            <Button
              variant="outline"
              size="sm"
              class="h-6.5 cursor-pointer rounded-xs border-border/80 bg-card px-2.5 font-mono text-xs text-foreground hover:bg-muted max-md:min-h-11"
              :disabled="restoring !== null"
              :title="restoreHint(e)"
              data-testid="trash-restore"
              @click="restore(e)"
            >
              <RotateCcw class="mr-1 h-3 w-3" :class="{ 'animate-spin': restoring === e.key }" aria-hidden="true" />
              <span>{{ restoring === e.key ? '恢复中…' : '恢复' }}</span>
            </Button>
          </div>
        </div>

        <p class="rounded-xs border border-border/40 bg-background/50 p-2 font-mono text-xs leading-relaxed text-muted-foreground" data-testid="trash-scope">
          {{ scopeOf(e) }}
        </p>
        <p v-if="noteOf(e)" class="font-mono text-[11px] leading-relaxed text-amber-700 dark:text-amber-300" data-testid="trash-note">{{ noteOf(e) }}</p>

        <div class="flex flex-wrap items-center justify-between gap-2 border-t border-border/40 pt-1.5 font-mono text-[10px] text-muted-foreground">
          <div class="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
            <span v-if="dirOf(e)" class="flex max-w-[240px] items-center gap-1 truncate">
              <FolderGit2 class="h-3 w-3" aria-hidden="true" />
              {{ dirOf(e) }}
            </span>
            <span class="flex max-w-[160px] items-center gap-1 truncate">
              <Users v-if="e.kind === 'group'" class="h-3 w-3" aria-hidden="true" />
              <Workflow v-else class="h-3 w-3" aria-hidden="true" />
              {{ refOf(e) }}
            </span>
          </div>
          <div class="flex items-center gap-1">
            <Clock class="h-3 w-3" aria-hidden="true" />
            <span>删除于 {{ trashedAtText(e.item.trashed_at, now) }}</span>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
