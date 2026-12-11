<script setup lang="ts">
// 设置 → 等待策略 →「共用」组里的「恢复胶囊提醒」（#348，用户追加 #15565；#394 起从「外观与通知」搬到这里，用户 #20698）：智能体要自己调 checkpoint_save 才会存恢复胶囊，没有机制保证「及时存」，
// 上下文一被压缩，最新的进展就没有落盘。这里配置「什么时候提醒、提醒谁」：
//   - 触发规则（任一条满足即「到点」）：距上次保存多久 / 累计多少轮 / 每天固定时刻之后 / 保存之后阶段或交付又变了；
//   - 时间安排：生效时段、星期、时区、冷却；
//   - 渠道：智能体（回执里的 capsule: 行，默认开）、网页黄条（默认关）、手机推送（默认关）；
//   - 实时清单：各个会话此刻的状态，并可对单个会话单独设置。
// 全局配置随通知偏好一起存在服务端（跨设备共享）；默认值与取值范围都由服务端给出，这里不抄。开关与选择即时保存，
// 数值与时间输入在离开输入框时校验并保存（越界当场提示，不悄悄收进边界）。
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { Pill, RotateCcw } from 'lucide-vue-next'
import { Switch } from '../ui/switch'
import CapsuleNumberField from './CapsuleNumberField.vue'
import CapsuleReminderLive from './CapsuleReminderLive.vue'
import {
  WEEKDAY_BUTTONS,
  addFixedTime,
  browserTimeZone,
  isKnownTimeZone,
  parseWindow,
  removeFixedTime,
  sameCapsuleSettings,
  summarizeCapsule,
  timeZoneChoices,
  toggleWeekday,
  windowEndToInput,
} from '../../lib/capsuleSettings'
import { useNotifyPrefsStore } from '../../stores/notifyPrefs'
import { useSettingsUiStore } from '../../stores/settingsUi'

const notifyPrefs = useNotifyPrefsStore()
const settingsUi = useSettingsUiStore()

const cfg = computed(() => notifyPrefs.capsule)
const limits = computed(() => notifyPrefs.capsuleLimits)
const isDefault = computed(() => sameCapsuleSettings(notifyPrefs.capsule, notifyPrefs.capsuleDefaults))
const summary = computed(() => summarizeCapsule(cfg.value))
const saving = computed(() => notifyPrefs.saving)

function set(patch: Parameters<typeof notifyPrefs.setCapsule>[0]) {
  void notifyPrefs.setCapsule(patch)
}

// —— 定点时刻 ——
const fixedInput = ref('09:00')
const fixedError = ref('')
function addFixed() {
  const r = addFixedTime(cfg.value.fixed_times, fixedInput.value, limits.value.max_fixed_times)
  if (r.value === undefined) {
    fixedError.value = r.error
    return
  }
  fixedError.value = ''
  set({ fixed_times: r.value })
}
function removeFixed(t: string) {
  set({ fixed_times: removeFixedTime(cfg.value.fixed_times, t) })
}

// —— 生效时段：两个时间输入框各自改，合法时一起提交 ——
const winFrom = ref(cfg.value.window_from)
const winTo = ref(windowEndToInput(cfg.value.window_to))
const winError = ref('')
watch(
  () => [cfg.value.window_from, cfg.value.window_to] as const,
  ([from, to]) => {
    winFrom.value = from
    winTo.value = windowEndToInput(to)
    winError.value = ''
  },
)
function commitWindow() {
  const r = parseWindow(winFrom.value, winTo.value)
  if (r.value === undefined) {
    winError.value = r.error
    return
  }
  winError.value = ''
  if (r.value.window_from === cfg.value.window_from && r.value.window_to === cfg.value.window_to) return
  set(r.value)
}

// —— 星期 ——
const weekdayHint = ref(false)
function toggleDay(day: number) {
  const next = toggleWeekday(cfg.value.weekdays, day)
  if (next === null) {
    weekdayHint.value = true
    return
  }
  weekdayHint.value = false
  set({ weekdays: next })
}

// —— 时区 ——
const tzInput = ref(cfg.value.timezone)
const tzError = ref('')
const tzChoices = timeZoneChoices()
const tzBrowser = browserTimeZone()
watch(
  () => cfg.value.timezone,
  v => {
    tzInput.value = v
    tzError.value = ''
  },
)
function commitTimezone() {
  const v = tzInput.value.trim()
  if (v === cfg.value.timezone) {
    tzError.value = ''
    return
  }
  if (!isKnownTimeZone(v)) {
    tzError.value = '不认识这个时区名（应为 IANA 名称，如 Asia/Shanghai）'
    return
  }
  tzError.value = ''
  set({ timezone: v })
}
function useBrowserTimeZone() {
  tzInput.value = tzBrowser
  commitTimezone()
}

// 从会话页黄条的「设置」跳进来：滚到这一节
const root = ref<HTMLElement | null>(null)
async function focusIfRequested() {
  if (settingsUi.focusSection !== 'capsule-reminder') return
  await nextTick()
  root.value?.scrollIntoView({ block: 'start', behavior: 'smooth' })
  settingsUi.clearFocus()
}
onMounted(focusIfRequested)
watch(() => settingsUi.focusSection, focusIfRequested)

const ruleBox = 'rounded-xs border border-border/70 bg-background/60 p-2.5 space-y-2'
const subLabel = 'text-[10px] text-muted-foreground leading-relaxed'
const timeInput =
  'h-7 rounded-xs border border-border/80 bg-background px-2 font-mono text-xs text-foreground focus:outline-none focus:border-primary disabled:opacity-60'
</script>

<template>
  <section
    id="capsule-reminder-section"
    ref="root"
    data-testid="settings-capsule"
    class="p-3.5 rounded-xs border border-border/70 bg-card/60 font-mono space-y-3"
  >
    <!-- 标题与总开关 -->
    <div class="flex items-start justify-between gap-3">
      <div class="min-w-0 space-y-0.5">
        <div class="flex items-center gap-1.5 text-xs font-semibold text-foreground">
          <Pill class="w-3.5 h-3.5 text-primary" />
          <span>恢复胶囊提醒</span>
        </div>
        <p class="text-[10px] leading-relaxed text-muted-foreground">
          智能体要自己保存恢复胶囊，上下文一被压缩，没存的进展就丢了。这里设定多久没更新就提醒——提醒智能体（回执里的一行）、提醒你（会话页黄条 / 手机推送）。
        </p>
      </div>
      <Switch
        :checked="cfg.enabled"
        :disabled="saving"
        aria-label="恢复胶囊提醒总开关"
        data-testid="settings-capsule-enabled"
        @update:checked="(v: boolean) => set({ enabled: v })"
      />
    </div>

    <p class="text-[11px] leading-relaxed text-foreground/90" data-testid="settings-capsule-summary">{{ summary }}</p>

    <div class="space-y-3 transition-opacity" :class="cfg.enabled ? '' : 'opacity-60'">
      <!-- 触发规则 -->
      <div :class="ruleBox" data-testid="settings-capsule-rules">
        <div class="text-[11px] font-semibold text-foreground">何时算「该更新了」<span class="font-normal text-muted-foreground">（满足任意一条即可）</span></div>

        <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1">
          <Switch :checked="cfg.interval_on" :disabled="saving" aria-label="按时间间隔" data-testid="settings-capsule-interval-on" @update:checked="(v: boolean) => set({ interval_on: v })" />
          <span class="text-xs">距上次保存超过</span>
          <CapsuleNumberField
            :model-value="cfg.interval_minutes"
            :range="limits.interval_minutes"
            unit="分钟"
            :disabled="saving || !cfg.interval_on"
            aria-label="时间间隔（分钟）"
            testid="settings-capsule-interval"
            @commit="(v: number) => set({ interval_minutes: v })"
          />
        </div>

        <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1">
          <Switch :checked="cfg.turns_on" :disabled="saving" aria-label="按汇报轮数" data-testid="settings-capsule-turns-on" @update:checked="(v: boolean) => set({ turns_on: v })" />
          <span class="text-xs">自上次保存累计汇报</span>
          <CapsuleNumberField
            :model-value="cfg.turns"
            :range="limits.turns"
            unit="轮"
            :disabled="saving || !cfg.turns_on"
            aria-label="累计轮数"
            testid="settings-capsule-turns"
            @commit="(v: number) => set({ turns: v })"
          />
        </div>

        <div class="space-y-1.5">
          <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1">
            <Switch :checked="cfg.fixed_on" :disabled="saving" aria-label="按每天固定时刻" data-testid="settings-capsule-fixed-on" @update:checked="(v: boolean) => set({ fixed_on: v })" />
            <span class="text-xs">每天固定时刻之后，还没保存过新胶囊</span>
          </div>
          <div class="flex flex-wrap items-center gap-1.5 pl-1" data-testid="settings-capsule-fixed-list">
            <span
              v-for="t in cfg.fixed_times"
              :key="t"
              class="inline-flex items-center gap-1 rounded-xs border border-border/80 bg-muted/40 px-1.5 py-0.5 text-[11px]"
              :class="cfg.fixed_on ? '' : 'opacity-60'"
              data-testid="settings-capsule-fixed-item"
            >
              {{ t }}
              <button
                type="button"
                class="text-muted-foreground hover:text-destructive cursor-pointer disabled:opacity-60"
                :disabled="saving"
                :aria-label="`删除 ${t}`"
                @click="removeFixed(t)"
              >
                ×
              </button>
            </span>
            <span v-if="cfg.fixed_times.length === 0" class="text-[11px] text-muted-foreground">还没有定点时刻</span>
            <input
              v-model="fixedInput"
              type="time"
              step="60"
              aria-label="要添加的定点时刻"
              data-testid="settings-capsule-fixed-input"
              :class="timeInput"
              :disabled="saving"
              @keydown.enter.prevent="addFixed"
            />
            <button
              type="button"
              class="h-7 rounded-xs border border-border/80 bg-background px-2 text-[11px] hover:bg-muted cursor-pointer disabled:opacity-60"
              :disabled="saving || cfg.fixed_times.length >= limits.max_fixed_times"
              data-testid="settings-capsule-fixed-add"
              @click="addFixed"
            >
              添加
            </button>
            <span class="text-[10px] text-muted-foreground">最多 {{ limits.max_fixed_times }} 个</span>
          </div>
          <p v-if="fixedError" role="alert" class="pl-1 text-[10px] text-destructive" data-testid="settings-capsule-fixed-error">{{ fixedError }}</p>
        </div>

        <div class="flex flex-wrap items-start gap-x-2.5 gap-y-1">
          <Switch :checked="cfg.event_on" :disabled="saving" aria-label="按事件" class="mt-0.5" data-testid="settings-capsule-event-on" @update:checked="(v: boolean) => set({ event_on: v })" />
          <div class="min-w-0 flex-1 basis-56">
            <span class="text-xs">保存之后，阶段又切换了、或交付锚点又变了</span>
            <p :class="subLabel">
              保存后 {{ limits.event_settle_minutes }} 分钟内发生的不算（智能体常常先存胶囊、紧接着交付或切阶段，那是同一次进展）。
            </p>
          </div>
        </div>
      </div>

      <!-- 时间安排 -->
      <div :class="ruleBox" data-testid="settings-capsule-schedule">
        <div class="text-[11px] font-semibold text-foreground">什么时候提醒</div>

        <div class="space-y-1">
          <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1">
            <Switch :checked="cfg.window_on" :disabled="saving" aria-label="只在生效时段内提醒" data-testid="settings-capsule-window-on" @update:checked="(v: boolean) => set({ window_on: v })" />
            <span class="text-xs">只在这个时段内提醒</span>
            <input v-model="winFrom" type="time" step="60" aria-label="生效时段起点" data-testid="settings-capsule-window-from" :class="timeInput" :disabled="saving || !cfg.window_on" @change="commitWindow" />
            <span class="text-xs text-muted-foreground">至</span>
            <input v-model="winTo" type="time" step="60" aria-label="生效时段终点" data-testid="settings-capsule-window-to" :class="timeInput" :disabled="saving || !cfg.window_on" @change="commitWindow" />
          </div>
          <p :class="[subLabel, 'pl-1']">终点比起点早表示跨午夜（如 22:00 至 06:00）；终点选 00:00 表示到当天结束。时段外到点的提醒不会丢，进入时段后补上。</p>
          <p v-if="winError" role="alert" class="pl-1 text-[10px] text-destructive" data-testid="settings-capsule-window-error">{{ winError }}</p>
        </div>

        <div class="space-y-1">
          <div class="flex flex-wrap items-center gap-1.5" data-testid="settings-capsule-weekdays">
            <span class="mr-1 text-xs">生效的星期</span>
            <button
              v-for="b in WEEKDAY_BUTTONS"
              :key="b.day"
              type="button"
              :aria-pressed="cfg.weekdays.includes(b.day)"
              :title="b.long"
              :disabled="saving"
              :data-testid="`settings-capsule-weekday-${b.day}`"
              class="h-7 w-7 rounded-xs border text-xs cursor-pointer transition-colors disabled:opacity-60"
              :class="cfg.weekdays.includes(b.day) ? 'border-primary bg-primary text-primary-foreground font-bold' : 'border-border/80 bg-background text-muted-foreground hover:bg-muted'"
              @click="toggleDay(b.day)"
            >
              {{ b.label }}
            </button>
          </div>
          <p v-if="weekdayHint" role="alert" class="text-[10px] text-amber-600 dark:text-amber-400" data-testid="settings-capsule-weekday-hint">至少要保留一天；想整个停掉，关闭上面的总开关。</p>
        </div>

        <div class="space-y-1">
          <div class="flex flex-wrap items-center gap-1.5">
            <label class="text-xs" for="capsule-timezone">时区</label>
            <input
              id="capsule-timezone"
              v-model="tzInput"
              type="text"
              list="capsule-timezone-list"
              autocomplete="off"
              spellcheck="false"
              placeholder="留空 = 服务器本地时区"
              data-testid="settings-capsule-timezone"
              :class="[timeInput, 'w-52', tzError ? 'border-destructive' : '']"
              :disabled="saving"
              @blur="commitTimezone"
              @keydown.enter.prevent="($event.target as HTMLInputElement).blur()"
            />
            <datalist id="capsule-timezone-list">
              <option v-for="z in tzChoices" :key="z" :value="z" />
            </datalist>
            <button
              v-if="tzBrowser && tzBrowser !== cfg.timezone"
              type="button"
              class="h-7 rounded-xs border border-border/80 bg-background px-2 text-[11px] hover:bg-muted cursor-pointer disabled:opacity-60"
              :disabled="saving"
              data-testid="settings-capsule-timezone-browser"
              @click="useBrowserTimeZone"
            >
              用浏览器的时区（{{ tzBrowser }}）
            </button>
          </div>
          <p :class="[subLabel, 'pl-1']">定点时刻、生效时段与星期都按这个时区算；留空就是 Hub 所在服务器的本地时区。</p>
          <p v-if="tzError" role="alert" class="pl-1 text-[10px] text-destructive" data-testid="settings-capsule-timezone-error">{{ tzError }}</p>
        </div>

        <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1">
          <span class="text-xs">冷却</span>
          <CapsuleNumberField
            :model-value="cfg.cooldown_minutes"
            :range="limits.cooldown_minutes"
            unit="分钟"
            :disabled="saving"
            aria-label="冷却时间（分钟）"
            testid="settings-capsule-cooldown"
            @commit="(v: number) => set({ cooldown_minutes: v })"
          />
          <span :class="[subLabel, 'min-w-0 flex-1 basis-56']">同一个会话的「智能体」与「手机推送」两次提醒之间至少隔这么久；期间保存了新胶囊就重新计时。网页黄条不受冷却限制，会一直显示到你处理或保存了新胶囊。</span>
        </div>
      </div>

      <!-- 渠道 -->
      <div :class="ruleBox" data-testid="settings-capsule-channels">
        <div class="text-[11px] font-semibold text-foreground">提醒谁</div>

        <div class="flex items-start gap-2.5">
          <Switch :checked="cfg.agent_on" :disabled="saving" aria-label="提醒智能体" class="mt-0.5" data-testid="settings-capsule-agent-on" @update:checked="(v: boolean) => set({ agent_on: v })" />
          <div class="min-w-0">
            <div class="text-xs">智能体</div>
            <p :class="subLabel">到点后，在智能体拿到的回执与追加指令里多一行 <code>capsule:</code>，由它决定要不要现在保存（默认开）。</p>
          </div>
        </div>

        <div class="flex items-start gap-2.5">
          <Switch :checked="cfg.user_on" :disabled="saving" aria-label="提醒我（网页黄条）" class="mt-0.5" data-testid="settings-capsule-user-on" @update:checked="(v: boolean) => set({ user_on: v })" />
          <div class="min-w-0">
            <div class="text-xs">我：会话页黄条</div>
            <p :class="subLabel">会话页顶部出现一条黄色提示，可以一键提醒智能体、稍后再说或今天不再提醒（默认关）。</p>
          </div>
        </div>

        <div class="flex items-start gap-2.5">
          <Switch :checked="cfg.ntfy_on" :disabled="saving" aria-label="提醒我（手机推送）" class="mt-0.5" data-testid="settings-capsule-ntfy-on" @update:checked="(v: boolean) => set({ ntfy_on: v })" />
          <div class="min-w-0">
            <div class="text-xs">我：手机推送（ntfy）</div>
            <p :class="subLabel">
              先在下方「手机推送」里配好 ntfy。受免打扰与会话静音约束；类型是「恢复胶囊该更新了」，可在「各类消息的优先级」里调整或整体关闭（默认关）。
            </p>
          </div>
        </div>
      </div>
    </div>

    <div class="flex items-center justify-end">
      <button
        type="button"
        class="text-[10px] font-mono text-muted-foreground hover:text-foreground underline underline-offset-2 flex items-center gap-1 cursor-pointer transition-colors disabled:opacity-50 disabled:no-underline disabled:cursor-default"
        :disabled="saving || isDefault"
        data-testid="settings-capsule-reset"
        @click="notifyPrefs.resetCapsule()"
      >
        <RotateCcw class="w-2.5 h-2.5" />
        <span>恢复默认（不影响各会话的单独设置）</span>
      </button>
    </div>

    <CapsuleReminderLive />
  </section>
</template>
