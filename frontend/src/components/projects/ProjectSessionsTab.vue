<script setup lang="ts">
// 项目页「会话」页签（#291，用户 #3278 / Q171 = b）：本项目成员工作流的完整列表，点一行回到会话页并定位到这个工作流。
//
// 数据：项目详情里的成员工作流（store.detail.workflows）× 会话列表（stores/session）。状态徽标与侧栏同一套推导
// （useSidebarSessionStatus：等待您 · N 项 / 智能体进行中 / 空闲 …），行首的小圆点是 Agent 状态（hook 汇报，没接入就不画）。
// 会话列表（stores/session）带着每个工作流至少一行（含已归档的，徽标写「已归档」，点开照样回到会话页）；极少数还没出现在列表里的成员
// （刚建立、列表还在刷新）照列出来、置灰不可点——列表要「完整」，不能悄悄少几行。会话列表第一次加载完之前不画行，免得整张表闪成灰的。
import { computed } from 'vue'
import { MessagesSquare } from 'lucide-vue-next'
import { useCoarseNow } from '../../composables/useCoarseNow'
import { useSidebarSessionStatus } from '../../composables/useSidebarSessionStatus'
import { buildProjectSessionRows, roundsText, sessionsSummaryText, type ProjectSessionRow } from '../../lib/projectOverview'
import { workflowRoundStatus } from '../../lib/newSession'
import { relativeTime } from '../../lib/workItems'
import { useProjectStore } from '../../stores/projects'
import { useSessionStore } from '../../stores/session'
import { cn } from '@/lib/utils'
import AgentStateDot from '../sidebar/AgentStateDot.vue'
import Badge from '../ui/badge/Badge.vue'
import PageState from '../shell/PageState.vue'
import { TONE_CLASSES } from '../work/tone'

const emit = defineEmits<{ (e: 'open-workflow', workflowId: string): void }>()

const projects = useProjectStore()
const sessionStore = useSessionStore()
const sidebarStatus = useSidebarSessionStatus()
const now = useCoarseNow()

const listReady = computed(() => sessionStore.sessionsListSettled)
const rows = computed(() => buildProjectSessionRows(projects.detail?.workflows ?? [], sessionStore.sessions, sessionStore.workflowRounds))
const summary = computed(() => sessionsSummaryText(rows.value))

function statusOf(r: ProjectSessionRow) {
  if (!r.inList || !r.raw) return null
  return sidebarStatus.statusFor(r.workflowId, workflowRoundStatus(r.raw, r.roundStatus), now.value)
}
function toneClass(tone: 'amber' | 'sky' | 'muted' | null | undefined): string {
  if (tone === 'amber') return TONE_CLASSES.amber.badge
  if (tone === 'sky') return TONE_CLASSES.sky.badge
  if (tone === 'muted') return 'text-muted-foreground'
  return ''
}
function dotClass(tone: 'amber' | 'sky' | 'muted' | null | undefined): string {
  return tone === 'sky' ? TONE_CLASSES.sky.dot : TONE_CLASSES.amber.dot
}
/** 摘要是 Markdown：只留纯文字的一行预览（与侧栏卡同一个去标记的做法）。 */
function plain(text: string): string {
  return text.replace(/[#*`]/g, '').trim()
}
function whereText(r: ProjectSessionRow): string {
  if (!r.directory) return r.workflowId
  return r.host ? `${r.host}:${r.directory}` : r.directory
}
</script>

<template>
  <div class="flex min-h-0 flex-col" data-testid="project-sessions">
    <PageState v-if="!listReady" kind="loading" title="会话加载中…" data-testid="project-sessions-loading" />
    <PageState v-else-if="!rows.length" kind="empty" :icon="MessagesSquare" title="这个项目还没有会话" hint="把工作流的目录归入项目（管理 › 设置）后，它的会话会出现在这里。" data-testid="project-sessions-empty" />
    <template v-else>
      <p class="px-4 pt-3 pb-1 text-[11px] text-muted-foreground" data-testid="project-sessions-summary">{{ summary }}</p>
      <ul class="divide-y divide-border/60" role="list" data-testid="project-sessions-list">
        <li v-for="r in rows" :key="r.workflowId" :data-testid="`project-session-row-${r.workflowId}`" :data-in-list="r.inList ? '1' : '0'">
          <button
            type="button"
            class="flex w-full items-start gap-2.5 px-4 py-2.5 text-left transition-colors max-md:min-h-14"
            :class="r.inList ? 'cursor-pointer hover:bg-muted/50' : 'cursor-not-allowed opacity-60'"
            :disabled="!r.inList"
            :title="r.inList ? '回到会话页' : '这个工作流的会话还没载入列表（刚建立，或列表还在刷新）'"
            data-testid="project-session-open"
            @click="emit('open-workflow', r.workflowId)"
          >
            <span class="mt-1.5 flex w-2 shrink-0 justify-center">
              <AgentStateDot :workflow-id="r.workflowId" />
            </span>
            <span class="min-w-0 flex-1">
              <span class="flex items-center gap-2">
                <span class="min-w-0 truncate text-[13px] font-medium" data-testid="project-session-title">{{ r.title }}</span>
                <Badge
                  v-if="statusOf(r)"
                  :variant="statusOf(r)!.variant"
                  :class="cn('shrink-0 gap-1 rounded-2xs px-1 py-0 text-[9px] font-normal', toneClass(statusOf(r)!.tone))"
                  :title="statusOf(r)!.title"
                  data-testid="project-session-status"
                  :data-status="statusOf(r)!.key"
                >
                  <i v-if="statusOf(r)!.pulse" class="size-1.5 shrink-0 animate-pulse rounded-full motion-reduce:animate-none" :class="dotClass(statusOf(r)!.tone)" aria-hidden="true" />
                  {{ statusOf(r)!.label }}
                </Badge>
                <span v-if="!r.inList" class="shrink-0 rounded-2xs border border-border/60 px-1 text-[9px] text-muted-foreground" data-testid="project-session-offlist">未载入</span>
                <span v-if="roundsText(r.rounds)" class="shrink-0 text-[10px] text-muted-foreground" data-testid="project-session-rounds">{{ roundsText(r.rounds) }}</span>
              </span>
              <span v-if="r.summary" class="mt-0.5 line-clamp-1 block text-[11px] leading-snug text-muted-foreground">{{ plain(r.summary) }}</span>
              <span class="mt-0.5 block truncate font-mono text-[10px] text-muted-foreground/80">{{ whereText(r) }}</span>
            </span>
            <span v-if="r.lastAt" class="shrink-0 pt-0.5 text-[10px] tabular-nums text-muted-foreground" data-testid="project-session-time">{{ relativeTime(r.lastAt, now) }}</span>
          </button>
        </li>
      </ul>
    </template>
  </div>
</template>
