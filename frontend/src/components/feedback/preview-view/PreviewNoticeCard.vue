<script setup lang="ts">
// 进度通知的统一消息卡（#120 · D-273 阶段 B，只给预览视图用）。
//
// 智能体用 wait:false 发的一条话本质就是正文，所以和汇报、提问一样套同一张卡：标题是这条通知的标题，
// 正文是 Markdown 全文（不折叠、不限高——阶段 1 的「折成一行点开」被取消）。
// 普通通知没有「已读 / 未读」数据，所以头部不画状态标签；脚注放「引用」按钮（点一下在输入框插入「【回复 哈希】」）。
// 根节点保留 data-testid="notice-bubble" 与 data-session-id，e2e 与对等测试按它找通知。
//
// 「重点」等级的通知（#275，智能体发布时 level:"key"）在这张卡上多三样东西：
//   · 还没确认：琥珀色的强调卡 + 头部实心「重点」徽标 + 正文末尾的滑动确认条（滑到位才算收到，见 SlideToConfirm）；
//   · 确认之后：恢复成普通进度卡的样子，头部换成「已确认 · 时间」的灰色标签（单勾），滑块消失；
//   · 确认是静默回执（#377）：不进智能体的收件箱；异步对话里它的下一次工具调用会读到一行 ack:，Hub 随后广播 ack_told_at，
//     标签换成双勾加「智能体已知晓」（窄屏只留双勾，说明在悬停提示里）；同步对话不告知，一直是单勾。
// 滑块放在正文门里面：正文还没取回（骨架）时不出现滑块，避免没看内容就确认。
import { computed, ref } from 'vue'
import { BellRing, Check, CheckCheck } from 'lucide-vue-next'
import type { TimelineEntry } from '../../../lib/timeline'
import { CARD_CHIP_PLAIN_CLASS, cardTimeText, type CardMenuItem } from '../../../lib/messageCard'
import {
  KEY_NOTICE_BADGE_TEXT,
  isAckedKeyNotice,
  isAgentToldKeyNotice,
  isKeyNotice,
  keyNoticeAckedText,
  keyNoticeAckedTitle,
  keyNoticeToldSuffix,
} from '../../../lib/keyNotice'
import { replyHash, replyRefToken } from '../../../lib/replyRef'
import { useSessionStore } from '../../../stores/session'
import PreviewBodyGate from './PreviewBodyGate.vue'
import PreviewMarkdown from './PreviewMarkdown.vue'
import ReplyRefButton from '../ReplyRefButton.vue'
import SlideToConfirm from './SlideToConfirm.vue'
import { copyWithToast } from './cardCopy'
import PreviewCardMenu from './PreviewCardMenu.vue'
import PreviewMessageCard from './PreviewMessageCard.vue'

const props = defineProps<{ entry: Extract<TimelineEntry, { kind: 'notice' }> }>()

const sessionStore = useSessionStore()
const session = computed(() => props.entry.session)

// 轻量行（正文还没取回，见 PreviewBodyGate）手里只有首行预览，不能复制「正文」：取回之前先不给这一项
const menuItems = computed<CardMenuItem[]>(() => [
  ...(session.value.body_omitted ? [] : [{ key: 'copy-body', label: '复制正文', onSelect: () => void copyWithToast(session.value.summary, '正文') }]),
  { key: 'copy-id', label: '复制会话号', onSelect: () => void copyWithToast(session.value.session_id, '会话号') }
])

// 待确认 = 重点通知且还没有确认时间。已归档工作流里的也算（归档只是不再计入侧栏徽标与顶部汇总条，卡片上仍能补确认）
const pending = computed(() => isKeyNotice(session.value) && !session.value.acked_at)
const acked = computed(() => isAckedKeyNotice(session.value))
// 智能体也读到了这次确认（服务端静默告知后记 ack_told_at 并广播）：单勾 → 双勾
const agentTold = computed(() => isAgentToldKeyNotice(session.value))
const ackedAtText = computed(() => cardTimeText(session.value.acked_at ?? ''))

const ackBusy = ref(false)
const ackError = ref('')

function ackErrorText(err: unknown): string {
  const e = err as { response?: { data?: { error?: unknown } }; message?: unknown } | null
  const raw = e?.response?.data?.error ?? e?.message
  const reason = typeof raw === 'string' && raw ? raw : '网络异常'
  return `没能确认：${reason}。请再滑一次`
}

// 滑到位之后：调确认接口。成功 → store 把这条会话补丁成「已确认」，卡片随之换样子、滑块卸载；
// 失败 → 滑块收到错误文字后自动复位，可以再滑（不做乐观更新：没确认成功就不该显示成已确认）
async function onAck() {
  if (ackBusy.value) return
  ackBusy.value = true
  ackError.value = ''
  try {
    await sessionStore.ackKeyNotice(session.value.session_id)
  } catch (err) {
    ackError.value = ackErrorText(err)
  } finally {
    ackBusy.value = false
  }
}
</script>

<template>
  <PreviewMessageCard
    type="notice"
    :title="session.title"
    :time="cardTimeText(entry.at)"
    :time-title="entry.at"
    :tone="pending ? 'amber' : undefined"
    :emphasized="pending"
    data-testid="notice-bubble"
    :data-session-id="session.session_id"
    :data-key-notice="pending ? 'unacked' : acked ? 'acked' : undefined"
  >
    <template #status>
      <!-- 实心徽标（琥珀 700 / 暗色琥珀 400）：比描边小标签醒目，白字在浅色主题下对比度够 -->
      <span
        v-if="pending"
        class="inline-flex h-[18px] shrink-0 items-center gap-1 rounded-sm bg-amber-700 px-1.5 text-[10px] font-semibold leading-4 text-white dark:bg-amber-400 dark:text-zinc-900"
        data-testid="key-notice-badge"
      >
        <BellRing class="size-3" aria-hidden="true" />{{ KEY_NOTICE_BADGE_TEXT }}
      </span>
      <span
        v-else-if="acked"
        :class="[CARD_CHIP_PLAIN_CLASS, 'gap-1']"
        :title="keyNoticeAckedTitle(session.acked_at, session.ack_told_at)"
        :data-agent-told="agentTold ? 'true' : 'false'"
        data-testid="key-notice-acked"
      >
        <CheckCheck v-if="agentTold" class="size-3" aria-hidden="true" data-testid="key-notice-told-icon" />
        <Check v-else class="size-3" aria-hidden="true" />{{ keyNoticeAckedText(ackedAtText) }}
        <span v-if="agentTold" class="hidden sm:inline" data-testid="key-notice-told">{{ keyNoticeToldSuffix() }}</span>
      </span>
    </template>
    <template #menu>
      <PreviewCardMenu :items="menuItems" />
    </template>
    <PreviewBodyGate :session="session">
      <PreviewMarkdown :content="session.summary" :workflow-id="session.workflow_id" />
      <SlideToConfirm v-if="pending" :busy="ackBusy" :error="ackError" @confirm="onAck" />
    </PreviewBodyGate>
    <template #footer>
      <!-- 短哈希 + 引用：点一下在输入框插入「【回复 哈希】」（#106） -->
      <ReplyRefButton :token="replyRefToken(session.session_id)" :label="replyHash(session.session_id)" />
    </template>
  </PreviewMessageCard>
</template>
