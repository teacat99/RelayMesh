<script setup lang="ts">
// 收尾门（#232 D2；#376）：「收尾」芯片弹层里的一节。
//   [锁] 收尾门 · 14 个未完成                      [开关]
//   ⚠ 追问已用完：智能体带着 3 项没做完的事结束了一轮
//   #232 进行中 会话级常驻提示词…            [评审] [暂缓]
//   …另有 8 个，去任务页看
//   「评审」「暂缓」「本次放行」都要点两次才生效（防误点），5 秒内再点一次才执行。      ← 固定高度的说明（隐形量尺撑高），上膛后写明后果
//   [本次放行]
//   智能体看到的：wrapup: 还不能收尾——…
// 两步确认（#387）：每行的「评审」「暂缓」与「本次放行」都会立刻改服务端状态，所以第一次点只是「上膛」——按钮在原位变成「确认…」、
// 说明那一行写明后果，5 秒内再点一次才执行；超时、点别处、Esc、键盘走开、那一行被别人改过 / 消失都自动取消；同一时刻只有一个按钮上膛；
// 间隔不足 350 毫秒的第二下（双击）和长按连发都不算确认。判定在 lib/gateConfirm.ts（纯函数，有单测），这里只接线。
// 三个动作的按钮包在 DropdownMenuItem（as-child）里，这样键盘能用方向键走到它们、回车 / 空格激活（弹层是 Radix 的下拉菜单，Tab 被它吃掉了）。
// 开着时：本会话名下还有未完成（待办 / 进行中 / 验证中）任务、或确认卡已答复而任务还停在评审 / 暂缓，回执就说「还不能收尾」、
// 编辑器的 stop hook 会在智能体想结束时追问（最多两次）；放下任务的正规出口是「评审」（等你评审 / 拍板，仍是活跃任务；智能体要先发确认卡）
// 与「暂缓」（先不做）。这里让你看清是哪些项在挡着，并能：本次放行（允许带着它们收尾、任务不动、你下次回复自动复位）/ 关掉收尾门 /
// 替它把某个任务置评审或暂缓。没读的收件箱任何时候都挡收尾，放行也不放。
// 老服务端没有这套字段时整节不出现。
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { Lock, LockOpen } from 'lucide-vue-next'
import { DropdownMenuItem } from 'radix-vue'
import { toast } from 'vue-sonner'
import { useSessionStore } from '../../stores/session'
import { useAsyncModeStore } from '../../stores/asyncMode'
import { asyncModeErrorMessage } from '../../api/asyncMode'
import type { GateTask } from '../../api/types'
import {
  GATE_CONFIRM_MS,
  gateConfirmAria,
  gateConfirmCancelsOnKey,
  gateConfirmHint,
  gateConfirmHintVariants,
  gateConfirmIgnoresKey,
  gateConfirmKey,
  gateConfirmLabel,
  gateConfirmStep,
  gateConfirmStillValid,
  type GateAction,
  type GateArmed,
} from '../../lib/gateConfirm'
import {
  gateBreakdown,
  gateHeadline,
  gateHeavy,
  gateKnown,
  gateOn,
  gateReleaseState,
  gateShown,
  gateStateLabel,
  gateSwitchTitle,
  gateTaskTarget,
  gateTotal,
} from '../../lib/wrapupGate'
import { Switch } from '../ui/switch'

const props = defineProps<{ workflowId: string }>()
const emit = defineEmits<{ (e: 'navigate'): void }>()

const router = useRouter()
const session = useSessionStore()
const store = useAsyncModeStore()

const mode = computed(() => session.asyncMode)
const wrapup = computed(() => mode.value?.wrapup)
const known = computed(() => gateKnown(mode.value))
const on = computed(() => gateOn(mode.value))
const total = computed(() => gateTotal(mode.value))
const state = computed(() => wrapup.value?.state ?? 'ready')
const released = computed(() => state.value === 'released')
const unread = computed(() => Math.max(0, wrapup.value?.unread ?? 0))
const answered = computed(() => (on.value ? wrapup.value?.answered ?? [] : []))
const answeredTotal = computed(() => (on.value ? Math.max(0, wrapup.value?.answered_total ?? 0) : 0))
const noteLeft = computed(() => (wrapup.value?.stop_note_at ? Math.max(1, wrapup.value?.stop_note_left ?? 0) : 0))
const list = computed(() => gateShown(wrapup.value?.tasks, total.value))
const breakdown = computed(() => gateBreakdown(wrapup.value?.tasks, total.value))
const release = computed(() => gateReleaseState(mode.value))
const heavy = computed(() => gateHeavy(total.value))
const headline = computed(() => gateHeadline(mode.value))

async function toggle(v: boolean) {
  try {
    await store.setStrictWrapup(props.workflowId, v)
  } catch (e) {
    toast.error('改收尾门开关失败', { description: asyncModeErrorMessage(e) })
  }
}

async function onRelease() {
  try {
    await store.releaseGate(props.workflowId)
    toast.success('已本次放行', { description: '智能体被告知可以收尾，任务没有动；你下次回复后自动复位。' })
  } catch (e) {
    toast.error('放行失败', { description: asyncModeErrorMessage(e) })
  }
}

async function shelve(t: GateTask) {
  try {
    await store.shelveGateTask(props.workflowId, t.id)
  } catch (e) {
    toast.error(`#${t.seq} 置暂缓失败`, { description: asyncModeErrorMessage(e) })
  }
}

async function review(t: GateTask) {
  try {
    await store.reviewGateTask(props.workflowId, t.id)
  } catch (e) {
    toast.error(`#${t.seq} 置评审失败`, { description: asyncModeErrorMessage(e) })
  }
}

// ---- 两步确认（#387）：同一时刻最多一个按钮上膛 ----
const armed = ref<GateArmed | null>(null)
let armTimer: ReturnType<typeof setTimeout> | undefined

function disarm() {
  if (armTimer) {
    clearTimeout(armTimer)
    armTimer = undefined
  }
  armed.value = null
}

function arm(next: GateArmed) {
  if (armTimer) clearTimeout(armTimer)
  armed.value = next
  armTimer = setTimeout(disarm, GATE_CONFIRM_MS)
}

/** 取消上膛；返回「刚才确实上膛着」。弹层的 Esc 先调它：有上膛的就只取消、不关弹层（WrapupChip.vue）。 */
function cancelConfirm(): boolean {
  const was = armed.value !== null
  disarm()
  return was
}
defineExpose({ cancelConfirm })

const isArmed = (action: GateAction, taskId = 0) => armed.value?.key === gateConfirmKey(action, taskId)

/**
 * 三个动作的唯一入口：第一次点上膛，再点一次才执行。ev.detail 是浏览器给的点击计数（双击的第二下为 2，键盘激活为 0），
 * 间隔不足 350 毫秒或是双击的后几下都不算确认（gateConfirmStep）。执行之前先取消上膛，执行本身（含失败 toast）不变。
 */
function press(action: GateAction, ev: MouseEvent, t?: GateTask) {
  const step = gateConfirmStep(armed.value, { action, taskId: t?.id, seq: t?.seq, state: t?.state }, performance.now(), ev.detail)
  if (step.kind === 'arm') {
    arm(step.armed)
  } else if (step.kind === 'confirm') {
    disarm()
    if (action === 'release') void onRelease()
    else if (t && action === 'shelve') void shelve(t)
    else if (t) void review(t)
  }
}

/** 点到上膛的按钮以外的任何地方（弹层里的别处也算）就取消；点另一个动作按钮时，它随后的 click 会让它自己上膛。 */
function onDocPointerDown(e: Event) {
  if (e.target instanceof Element && e.target.closest('[data-gate-confirm="armed"]')) return
  disarm()
}
watch(armed, (cur, prev) => {
  if (cur && !prev) document.addEventListener('pointerdown', onDocPointerDown, true)
  else if (!cur && prev) document.removeEventListener('pointerdown', onDocPointerDown, true)
})

/** 长按连发的 Enter / 空格直接丢掉（不能当第二次激活）；方向键 / Home / End / Tab 把焦点移走，等于「走开」，取消。 */
function onKeydownCapture(e: KeyboardEvent) {
  if (gateConfirmIgnoresKey(e.key, e.repeat)) {
    e.preventDefault()
    e.stopPropagation()
    return
  }
  if (armed.value && gateConfirmCancelsOnKey(e.key)) disarm()
}

// 上膛之后：收尾门被关了、那一行没了或被别人改过状态（智能体在干活，随时会变）、放行不可用了，说明提示已经不准，取消。
watch(
  () => [on.value, release.value.can, list.value.shown.map(t => `${t.id}:${t.state}`).join(',')] as const,
  () => {
    if (armed.value && !gateConfirmStillValid(armed.value, { on: on.value, releaseCan: release.value.can, tasks: list.value.shown })) disarm()
  },
)

onBeforeUnmount(() => {
  disarm()
  document.removeEventListener('pointerdown', onDocPointerDown, true)
})

/** 一个动作按钮的动态属性：上膛时标出来（e2e 与「点别处取消」都认它）、读出具体是哪个任务的什么动作、悬停说明换成后果。 */
function confirmProps(action: GateAction, idleTitle: string, t?: GateTask) {
  const hot = isArmed(action, t?.id ?? 0)
  return {
    'data-armed': hot,
    'data-gate-confirm': hot ? 'armed' : undefined,
    'aria-label': hot ? gateConfirmAria(action, t?.seq ?? 0) : undefined,
    title: hot ? gateConfirmHint(armed.value) : idleTitle,
  }
}

const reviewTitle = (t: GateTask) =>
  `你替智能体把 #${t.seq} 置「评审」：它不再挡收尾，但仍是活跃任务（回执与概览一直点名、久未处理会提醒）；进展里会写明是你置的、在等你评审 / 安排。要点两次才生效`
const shelveTitle = (t: GateTask) => `你替智能体把 #${t.seq} 置「暂缓」：它不再挡收尾；进展里会写明是你放下的、等你另行安排。要点两次才生效`

/** 说明那一行：平时讲规则，上膛后写明后果；高度固定（模板里的隐形量尺把格子撑到最高那条文字的高度），上膛前后页面不变高，按钮不会被挤得挪位。 */
const hintTone = computed(() => {
  const a = armed.value?.action
  if (a === 'shelve') return 'border-destructive/50 bg-destructive/10 text-foreground'
  if (a === 'review') return 'border-amber-500/60 bg-amber-500/10 text-foreground'
  if (a === 'release') return 'border-primary/50 bg-primary/10 text-foreground'
  return 'border-transparent text-muted-foreground/80'
})
const hintShown = computed(() => on.value && (list.value.shown.length > 0 || release.value.can))
const hintSizers = gateConfirmHintVariants()

const BTN_BASE =
  'relative shrink-0 cursor-pointer overflow-hidden rounded-xs border px-1.5 py-0.5 text-[10px] outline-none transition-colors focus-visible:ring-1 focus-visible:ring-ring data-[highlighted]:ring-1 data-[highlighted]:ring-ring disabled:cursor-not-allowed disabled:opacity-50'
const REVIEW_IDLE = 'border-amber-500/40 text-amber-700 hover:bg-amber-500/10 dark:text-amber-300'
const REVIEW_ARMED = 'border-amber-600 bg-amber-500/20 font-semibold text-amber-800 dark:border-amber-400 dark:text-amber-200'
const SHELVE_IDLE = 'border-border/70 hover:bg-muted'
const SHELVE_ARMED = 'border-destructive bg-destructive/15 font-semibold text-destructive'
const RELEASE_BASE =
  'relative flex-1 cursor-pointer overflow-hidden rounded-xs border px-2 py-1 text-xs outline-none transition-colors focus-visible:ring-1 focus-visible:ring-ring data-[highlighted]:ring-1 data-[highlighted]:ring-ring disabled:cursor-not-allowed disabled:opacity-50'
const RELEASE_IDLE = 'border-border/80 bg-muted/50 hover:bg-muted'
const RELEASE_ARMED = 'border-primary bg-primary/15 font-semibold text-primary'

/** 点一行任务：去任务页并打开它；不带任务（「另有 N 个」）就只进任务页。地址认的是数据库编号（t.id），不是 #N（t.seq，#242）。 */
function openTasks(t?: GateTask) {
  emit('navigate')
  void router.push(gateTaskTarget(props.workflowId, t))
}

const STATE_TONE: Record<string, string> = {
  todo: 'text-muted-foreground',
  doing: 'text-sky-600 dark:text-sky-400',
  review: 'text-violet-600 dark:text-violet-400',
}
</script>

<template>
  <div
    v-if="known"
    data-testid="wrapup-gate"
    :data-on="on"
    :data-total="total"
    :data-released="released"
    :data-state="state"
    class="px-1 pb-1"
    @keydown.capture="onKeydownCapture"
  >
    <div class="flex items-center justify-between gap-2 px-1 pt-1 pb-1">
      <span class="flex min-w-0 items-center gap-1.5 text-[11px]" :title="gateSwitchTitle(on)">
        <component :is="on ? Lock : LockOpen" class="size-3 shrink-0" :class="on ? 'text-primary' : 'text-muted-foreground'" />
        <span class="shrink-0">收尾门</span>
        <span data-testid="wrapup-gate-headline" class="truncate text-muted-foreground/70">· {{ headline }}</span>
      </span>
      <Switch
        data-testid="wrapup-gate-switch"
        :checked="on"
        :disabled="store.busy"
        :title="gateSwitchTitle(on)"
        aria-label="严格收尾门"
        @update:checked="toggle"
      />
    </div>

    <p
      v-if="noteLeft > 0"
      data-testid="wrapup-gate-note"
      class="mx-1 mb-1 rounded-xs border border-amber-500/40 bg-amber-500/10 px-2 py-1 text-[11px] leading-snug text-amber-700 dark:text-amber-300"
    >
      追问已用完：智能体带着 {{ noteLeft }} 项没做完的事结束了一轮。可以直接回复它让它继续，或点「本次放行」表示认可。
    </p>
    <p v-if="unread > 0" data-testid="wrapup-gate-unread" class="mx-1 mb-1 px-1 text-[11px] leading-snug text-muted-foreground">
      收件箱有 {{ unread }} 条未读：智能体读完才能收尾，「本次放行」也不放。
    </p>

    <template v-if="on && total > 0">
      <p
        v-if="heavy"
        data-testid="wrapup-gate-heavy"
        class="mx-1 mb-1 rounded-xs border border-amber-500/40 bg-amber-500/10 px-2 py-1 text-[11px] leading-snug text-amber-700 dark:text-amber-300"
      >
        积压 {{ total }} 个：智能体要把它们都做完，或把必须等你评审 / 拍板的置「评审」（先发确认卡）、决定先不做的置「暂缓」，才能收尾。不想等就点「本次放行」，或关掉收尾门。
      </p>
      <p v-if="breakdown" data-testid="wrapup-gate-breakdown" class="px-2 pb-0.5 text-[10px] text-muted-foreground">{{ breakdown }}</p>
      <ul data-testid="wrapup-gate-list" class="max-h-44 space-y-0.5 overflow-y-auto px-1">
        <li
          v-for="t in list.shown"
          :key="t.id"
          :data-testid="`wrapup-gate-task-${t.seq}`"
          class="flex items-center gap-1.5 rounded-xs px-1 py-0.5 hover:bg-muted/60"
        >
          <button
            type="button"
            class="flex min-w-0 flex-1 cursor-pointer items-center gap-1.5 text-left"
            :title="`打开任务 #${t.seq}：${t.title}`"
            @click="openTasks(t)"
          >
            <span class="shrink-0 tabular-nums text-muted-foreground">#{{ t.seq }}</span>
            <span class="shrink-0 text-[10px]" :class="STATE_TONE[t.state] ?? 'text-muted-foreground'">{{ gateStateLabel(t.state) }}</span>
            <span class="truncate">{{ t.title }}</span>
          </button>
          <DropdownMenuItem as-child :disabled="store.busy" @select.prevent>
            <button
              type="button"
              data-testid="wrapup-gate-review"
              :disabled="store.busy"
              v-bind="confirmProps('review', reviewTitle(t), t)"
              :class="[BTN_BASE, isArmed('review', t.id) ? REVIEW_ARMED : REVIEW_IDLE]"
              @click="press('review', $event, t)"
            >
              {{ gateConfirmLabel('review', isArmed('review', t.id)) }}
              <span v-if="isArmed('review', t.id)" data-testid="wrapup-gate-confirm-bar" class="gate-confirm-bar" :style="{ animationDuration: `${GATE_CONFIRM_MS}ms` }" aria-hidden="true" />
            </button>
          </DropdownMenuItem>
          <DropdownMenuItem as-child :disabled="store.busy" @select.prevent>
            <button
              type="button"
              data-testid="wrapup-gate-shelve"
              :disabled="store.busy"
              v-bind="confirmProps('shelve', shelveTitle(t), t)"
              :class="[BTN_BASE, isArmed('shelve', t.id) ? SHELVE_ARMED : SHELVE_IDLE]"
              @click="press('shelve', $event, t)"
            >
              {{ gateConfirmLabel('shelve', isArmed('shelve', t.id)) }}
              <span v-if="isArmed('shelve', t.id)" data-testid="wrapup-gate-confirm-bar" class="gate-confirm-bar" :style="{ animationDuration: `${GATE_CONFIRM_MS}ms` }" aria-hidden="true" />
            </button>
          </DropdownMenuItem>
        </li>
      </ul>
      <button
        v-if="list.more > 0"
        type="button"
        data-testid="wrapup-gate-more"
        class="mx-1 mt-0.5 cursor-pointer px-1 text-left text-[10px] text-muted-foreground underline-offset-2 hover:underline"
        @click="openTasks()"
      >…另有 {{ list.more }} 个，去任务页查看</button>
    </template>

    <div v-if="answeredTotal > 0" data-testid="wrapup-gate-answered" class="px-1 pt-1">
      <p class="px-1 pb-0.5 text-[10px] text-muted-foreground">答复没接上（确认卡已答复，任务还停在评审 / 暂缓）：</p>
      <ul class="space-y-0.5">
        <li v-for="a in answered" :key="`${a.ref}-${a.seq}`" :data-testid="`wrapup-gate-answered-${a.seq}`">
          <button
            type="button"
            class="flex w-full min-w-0 cursor-pointer items-center gap-1.5 rounded-xs px-1 py-0.5 text-left hover:bg-muted/60"
            :title="`${a.ref} 已答复，#${a.seq} 还停着：去任务页看`"
            @click="openTasks()"
          >
            <span class="shrink-0 tabular-nums text-muted-foreground">{{ a.ref }}→#{{ a.seq }}</span>
            <span class="truncate">{{ a.title }}</span>
          </button>
        </li>
      </ul>
      <p v-if="answeredTotal > answered.length" class="px-1 text-[10px] text-muted-foreground">…另有 {{ answeredTotal - answered.length }} 项</p>
    </div>

    <div v-if="hintShown" class="mx-1 mt-1 grid">
      <p
        data-testid="wrapup-gate-confirm-hint"
        role="status"
        aria-live="polite"
        :data-armed="armed ? armed.action : ''"
        class="col-start-1 row-start-1 rounded-xs border px-2 py-1 text-[10px] leading-snug"
        :class="hintTone"
      >{{ gateConfirmHint(armed) }}</p>
      <!-- 看不见的量尺：所有可能的说明文字叠在同一格里，格子取其中最高的那条，说明行上膛前后、三种动作、任何字号与屏宽下都一样高 -->
      <p
        v-for="(text, i) in hintSizers"
        :key="i"
        aria-hidden="true"
        class="invisible col-start-1 row-start-1 rounded-xs border border-transparent px-2 py-1 text-[10px] leading-snug"
      >{{ text }}</p>
    </div>

    <div v-if="on" class="flex items-center gap-1 px-1 pt-1">
      <DropdownMenuItem as-child :disabled="!release.can || store.busy" @select.prevent>
        <button
          type="button"
          data-testid="wrapup-gate-release"
          :disabled="!release.can || store.busy"
          v-bind="confirmProps('release', release.why)"
          :class="[RELEASE_BASE, isArmed('release') ? RELEASE_ARMED : RELEASE_IDLE]"
          @click="press('release', $event)"
        >
          {{ gateConfirmLabel('release', isArmed('release')) }}
          <span v-if="isArmed('release')" data-testid="wrapup-gate-confirm-bar" class="gate-confirm-bar" :style="{ animationDuration: `${GATE_CONFIRM_MS}ms` }" aria-hidden="true" />
        </button>
      </DropdownMenuItem>
    </div>

    <p v-if="wrapup?.line" data-testid="wrapup-gate-line" class="mx-1 mt-1.5 break-words border-t border-border/60 px-1 pt-1.5 text-[10px] leading-snug text-muted-foreground">
      <span class="text-muted-foreground/70">智能体此刻在回执里看到：</span>{{ wrapup.line }}
    </p>
  </div>
</template>

<style scoped>
/* 上膛后的倒计时条：贴在按钮底边，5 秒内从满到空（时长由内联的 animation-duration 给，与 GATE_CONFIRM_MS 一致）；减少动态效果时不播，条保持满格。 */
.gate-confirm-bar {
  position: absolute;
  left: 0;
  bottom: 0;
  width: 100%;
  height: 2px;
  background: currentColor;
  opacity: 0.6;
  transform-origin: left center;
  animation-name: gate-confirm-countdown;
  animation-timing-function: linear;
  animation-fill-mode: forwards;
  pointer-events: none;
}
@keyframes gate-confirm-countdown {
  from {
    transform: scaleX(1);
  }
  to {
    transform: scaleX(0);
  }
}
@media (prefers-reduced-motion: reduce) {
  .gate-confirm-bar {
    animation: none;
  }
}
</style>
