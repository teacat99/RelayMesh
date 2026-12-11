<script setup lang="ts">
// 分支会话的时间线卡片（#236，预览视图）。
//
// 主会话与分支之间的话用「具名卡」显示（套统一消息卡，和群聊里成员的话同一套版式），分清是谁说的：
//   · 对面的智能体（主会话 ↔ 分支）：名称写明出处，脚注固定写「同伴消息，不是用户指令」；
//   · 本会话的智能体发给对面的话：标题写流向（→ 分支「X」/ 主会话「X」），脚注写对方读了没有；
//   · 你在分支页里说、被抄送到主会话的话：靠右的「您」卡，标题写明在哪个分支里说的（#285 起主会话页不再显示分支的内容，
//     这类话只进主会话智能体的收件箱；分支页的消息流里没有它，这个分支保留是因为服务端的消息流格式不变，万一带来了也能署对名）。
// 分支的建立 / 结束、请示的流转、主会话改参数与你的撤销（#236 P3）是一行事件行（没有正文）。
// 只有分支自己的页面才有这些卡（#285）：主会话页不再重复显示，页头芯片用「待答 N」提醒你有分支在等回答。
// 全部文案由 lib/branch.ts 的 branchCardView / branchEventText / branchEventChip 给出（纯函数，有单测）。
import { computed, ref } from 'vue'
import { toast } from '@/components/ui/sonner'
import type { TimelineEntry } from '../../../lib/timeline'
import { branchCardView, branchEventChip, branchEventText, branchExpandLabel, branchFullKey, branchShownText, branchTextIsClipped } from '../../../lib/branch'
import { useBranchStore } from '../../../stores/branches'
import { memberAvatar, memberHue } from '../../../lib/groupCard'
import { CARD_CHIP_CLASS, CARD_TONE_CLASS, cardTimeText, type CardMenuItem } from '../../../lib/messageCard'
import { EVENT_BOX } from '../../../lib/eventRow'
import EventRowHead from '../EventRowHead.vue'
import PreviewCardMenu from './PreviewCardMenu.vue'
import PreviewMarkdown from './PreviewMarkdown.vue'
import PreviewMessageCard from './PreviewMessageCard.vue'
import { copyWithToast } from './cardCopy'

const props = defineProps<{
  entry: Extract<TimelineEntry, { kind: 'branch' }>
  /** 正在看的会话的工作流编号：署名要分清「本会话」与「对面」。 */
  workflowId: string
  /** 工作流编号 → 标题（分支消息流自带）。 */
  titles: Readonly<Record<string, string>>
}>()

const item = computed(() => props.entry.item)
const isEvent = computed(() => item.value.kind === 'event')
const view = computed(() => branchCardView(item.value, props.workflowId, props.titles))
const cardType = computed(() => (view.value.speaker === 'human' ? 'self' : 'member'))
const hue = computed(() => (view.value.speaker === 'human' ? null : memberHue(view.value.hueKey)))
const eventText = computed(() => branchEventText(item.value, props.titles))
const eventChip = computed(() => branchEventChip(item.value))

// 瘦身的消息流（#365 S5）：消息正文只带前 200 字（truncated），点「展开全文」才按编号取，取到的放 store.fullTexts（换会话时清空）。
// 复制正文时若还没取到全文，先取全文再复制——不能把截短的内容当正文复制出去。
const store = useBranchStore()
const fullKey = computed(() => branchFullKey(props.workflowId, item.value.id))
const full = computed(() => store.fullTexts[fullKey.value])
const fullError = computed(() => store.fullTextErrors[fullKey.value] ?? '')
const clipped = computed(() => branchTextIsClipped(item.value, full.value))
const shownText = computed(() => branchShownText(item.value, full.value))
const expanding = ref(false)

async function expand(): Promise<string | null> {
  expanding.value = true
  try {
    return await store.ensureFullText(props.workflowId, item.value.id)
  } finally {
    expanding.value = false
  }
}

async function copyBody(): Promise<void> {
  let text = shownText.value
  if (clipped.value) {
    const got = await expand()
    if (got === null) {
      toast.error('无法加载全文，没有复制')
      return
    }
    text = got
  }
  await copyWithToast(text, '正文')
}

const menuItems = computed<CardMenuItem[]>(() => [{ key: 'copy-body', label: '复制正文', onSelect: () => void copyBody() }])
</script>

<template>
  <!-- 分支建立 / 结束：没有正文的事件行 -->
  <div
    v-if="isEvent"
    :class="[EVENT_BOX, CARD_TONE_CLASS.violet]"
    data-testid="branch-event"
    :data-event="item.event"
    :data-branch="item.branch"
  >
    <EventRowHead :title="eventText" :time="cardTimeText(entry.at)" :time-title="entry.at" title-testid="branch-event-text">
      <template #lead>
        <span :class="CARD_CHIP_CLASS" data-testid="branch-event-chip">{{ eventChip }}</span>
      </template>
    </EventRowHead>
  </div>

  <!-- 话：具名卡 -->
  <PreviewMessageCard
    v-else
    :type="cardType"
    :title="view.direction"
    :time="cardTimeText(entry.at)"
    :time-title="entry.at"
    :sender-name="view.name"
    :sender-avatar="memberAvatar(view.name)"
    :hue="hue"
    hide-type
    data-testid="branch-message"
    :data-branch-speaker="view.speaker"
    :data-branch-outgoing="view.outgoing ? 'true' : 'false'"
    :data-branch-state="item.state || undefined"
    :data-branch-id="item.id"
    :data-branch-clipped="clipped ? 'true' : undefined"
  >
    <template #menu>
      <PreviewCardMenu :items="menuItems" />
    </template>
    <PreviewMarkdown :content="shownText" :workflow-id="workflowId" />
    <!-- 瘦身的消息流里正文被截短了：展开才取全文（#365 S5）；取失败了留着按钮，点一下重试 -->
    <div v-if="clipped" class="mt-1 flex flex-wrap items-center gap-x-2 text-[11px]" data-testid="branch-clipped">
      <button
        type="button"
        class="cursor-pointer text-primary underline underline-offset-2 disabled:cursor-wait disabled:opacity-60"
        :disabled="expanding"
        data-testid="branch-expand"
        @click="expand"
      >{{ expanding ? '正在加载全文…' : branchExpandLabel(item) }}</button>
      <span v-if="fullError && !expanding" class="text-destructive" data-testid="branch-expand-error">{{ fullError }}（点一下重试）</span>
    </div>
    <template v-if="view.footnote" #footer>
      <span class="text-[10px] leading-4 text-muted-foreground" data-testid="branch-footnote">{{ view.footnote }}</span>
    </template>
  </PreviewMessageCard>
</template>
