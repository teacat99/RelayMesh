<script setup lang="ts">
// 「您的追加信息」卡（#120 · D-273 阶段 C，只给预览视图用）。
//
// 无交互期间您追加的指令（D-212 的追加指令收件箱），按创建时间落在对话里：靠右、窄一档、5% 绿色底；
// 头部是「您」· 「追加」标签 · 创建时间 · 状态徽标（待读取 / 已读 / 已过期〔预览视图的状态词汇表 lib/statusWords〕，悬停看全称：已排队 / Agent 已读取 / Agent 已确认）· hook 提取详情（经哪条路径读到、什么时候）· ⋯；
// 正文依次是预设标签、追加文字、附件缩略图；还能撤回的（已排队、已读取未确认）在脚注有「撤回」按钮；
// 还没被智能体读到、距过期不到 24 小时的，正文底部有一行黄字「将在 N 小时后过期」；已过期、而且始终没被读到的，脚注有「重新排队」按钮（Q257 c）。
// 状态由这张卡自己按慢速时钟（useCoarseNow）在 computed 里算（inboxStatus），经 stableComputed：显示没变就不换对象、整张卡不重画（#287）。
// 以前由列表按 10 秒一跳的页级时钟算好后当 prop 传进来：每 10 秒整页的追加卡（生产 178 张）连外壳卡带徽标全部重画一遍。
// 根节点保留 data-testid="inbox-item-<id>" 与 data-state，状态徽标 / 详情 / 撤回的 testid 也与经典一致。
// 追加上如果挂了相关线索（#303 D），正文下面多一条「相关线索」（PreviewHints）。
import { computed } from 'vue'
import { CheckCheck, Clock, Hourglass, RotateCcw, Undo2 } from 'lucide-vue-next'
import type { QueuedFeedback } from '../../../api/types'
import { useCoarseNow } from '../../../composables/useCoarseNow'
import { inboxStatus } from '../../../lib/inbox'
import { cardTimeText, type CardMenuItem } from '../../../lib/messageCard'
import { stableComputed } from '../../../lib/stable'
import { inboxBadgeWord } from '../../../lib/statusWords'
import LinkedText from '../../work/LinkedText.vue'
import Badge from '../../ui/badge/Badge.vue'
import { copyWithToast } from './cardCopy'
import PreviewAttachments from './PreviewAttachments.vue'
import PreviewCardMenu from './PreviewCardMenu.vue'
import PreviewHints from './PreviewHints.vue'
import PreviewMessageCard from './PreviewMessageCard.vue'

const props = defineProps<{
  q: QueuedFeedback
}>()

// 「3 分钟前确认」这类相对时间随慢速共享时钟（30 秒一跳）走；多数卡的标签几十分钟甚至几小时才换一次，没换就不重画
const now = useCoarseNow()
const status = stableComputed(() => inboxStatus(props.q, now.value))

const emit = defineEmits<{ (e: 'revoke'): void; (e: 'requeue'): void }>()

/** 状态徽标配色：与「您的确认回复」卡的「待读取 / 已读」同一套。 */
const badgeClass = computed(() => {
  const tone = status.value.tone
  if (tone === 'pending') return 'bg-amber-500/15 text-amber-600 dark:text-amber-400 border border-amber-500/30'
  if (tone === 'read') return 'bg-sky-500/15 text-sky-600 dark:text-sky-400 border border-sky-500/30'
  return 'text-muted-foreground/80'
})

const menuItems = computed<CardMenuItem[]>(() => [
  { key: 'copy-body', label: '复制追加内容', onSelect: () => void copyWithToast(props.q.response_text || '', '追加内容') }
])
</script>

<template>
  <PreviewMessageCard
    type="append"
    :time="cardTimeText(q.created_at)"
    :time-title="q.created_at"
    :data-testid="`inbox-item-${q.id}`"
    :data-state="status.stage"
  >
    <template #status>
      <Badge
        :variant="status.tone === 'pending' || status.tone === 'read' ? 'secondary' : 'outline'"
        class="flex shrink-0 items-center gap-1 whitespace-nowrap rounded-xs px-1.5 py-0 text-[10px] font-normal"
        :class="badgeClass"
        :title="status.label"
        :data-testid="`inbox-label-${q.id}`"
        :data-stage="status.stage"
      >
        <Clock v-if="status.stage === 'queued'" class="size-2.5 animate-pulse" />
        <CheckCheck v-else-if="status.stage === 'delivered'" class="size-2.5" />
        <CheckCheck v-else-if="status.stage === 'acked'" class="size-2.5 text-emerald-500" />
        <Clock v-else class="size-2.5" />
        <span>{{ inboxBadgeWord(status) }}</span>
      </Badge>
      <!-- hook 提取详情：宽屏放头部，窄屏放不下，挪到正文底部 -->
      <span
        class="hidden min-w-0 max-w-[12rem] truncate font-mono text-[10px] text-muted-foreground sm:inline"
        :title="status.detail"
        :data-testid="`inbox-detail-${q.id}`"
      >{{ status.detail }}</span>
    </template>
    <template #menu>
      <PreviewCardMenu :items="menuItems" />
    </template>

    <div class="space-y-2">
      <div v-if="q.user_messages && q.user_messages.length > 0" class="flex flex-wrap gap-1">
        <span
          v-for="msg in q.user_messages"
          :key="msg"
          class="rounded-xs border border-border bg-muted px-1.5 py-0.5 font-mono text-[10px] text-foreground sm:px-2 sm:text-[11px]"
        >{{ msg }}</span>
      </div>
      <LinkedText class="whitespace-pre-wrap [overflow-wrap:anywhere] leading-relaxed text-foreground" :text="q.response_text || '（无文字内容）'" :workflow-id="q.workflow_id" />
      <!-- 已确认 / 已过期的条目服务端不再内联 base64，改给按需取图的直链，由 imageLoader 带鉴权加载；回看历史追加时仍要看得到当时附的截图 -->
      <PreviewAttachments :images="q.images" :key-prefix="`inbox-${q.id}`" fallback-name="暂存附件" />
      <!-- 相关线索（#303 D）：这条追加上挂的「可能相关的旧内容」；没有就不渲染 -->
      <PreviewHints kind="append" :hints="q.hints" :hints-at="q.hints_at" :read-at="q.delivered_at || q.acked_at" />
      <p
        class="font-mono text-[10px] leading-relaxed text-muted-foreground sm:hidden"
        :data-testid="`inbox-detail-m-${q.id}`"
      >{{ status.detail }}</p>
      <!-- 快过期（Q257 c）：还没被智能体读到、距过期不到 24 小时时亮一行黄字；过期后由「重新排队」接手 -->
      <p
        v-if="status.expireHint"
        class="flex items-center gap-1 text-[11px] leading-relaxed text-amber-600 dark:text-amber-400"
        :data-testid="`inbox-expire-hint-${q.id}`"
      >
        <Hourglass class="size-3 shrink-0" />
        <span>{{ status.expireHint }}</span>
      </p>
    </div>

    <template v-if="status.canRetract || status.canRequeue" #footer>
      <button
        v-if="status.canRetract"
        type="button"
        class="group inline-flex shrink-0 cursor-pointer select-none items-center gap-1 rounded border border-border/80 px-2 py-0.5 font-mono text-[11px] text-muted-foreground transition-colors hover:border-destructive/40 hover:bg-destructive/10 hover:text-destructive"
        :title="status.retractTitle"
        :data-testid="`inbox-retract-${q.id}`"
        @click="emit('revoke')"
      >
        <Undo2 class="size-3 transition-transform group-hover:-translate-x-0.5" />
        <span>{{ status.retractLabel }}</span>
      </button>
      <button
        v-if="status.canRequeue"
        type="button"
        class="group inline-flex shrink-0 cursor-pointer select-none items-center gap-1 rounded border border-border/80 px-2 py-0.5 font-mono text-[11px] text-muted-foreground transition-colors hover:border-primary/40 hover:bg-primary/10 hover:text-primary"
        :title="status.requeueTitle"
        :data-testid="`inbox-requeue-${q.id}`"
        @click="emit('requeue')"
      >
        <RotateCcw class="size-3 transition-transform group-hover:-rotate-45" />
        <span>{{ status.requeueLabel }}</span>
      </button>
    </template>
  </PreviewMessageCard>
</template>
