<script setup lang="ts">
// 「Cursor SDK → 环境与设置」页上的「Hub 保管的 Key」卡片（#384 二期）：设置 / 替换 / 清除 Hub 保管的 Cursor API Key。
//
// 界面永远看不到这把 Key：状态只有「有没有、解不解得开、什么时候存的」，输入框只出不进——保存成功（或离开页面）就清空，
// Key 不进任何日志、不进审计、不进路由或本地存储。送达方式与取舍（一次性票据、同机其他用户的窗口）在卡片里如实写明，
// 不写成「限定本机」：兑换入口不认主机身份。需要刚刚解锁（SDK 写操作统一走 terminal.sdkWrite，必要时先弹密码框）。
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ChevronDown, ChevronRight, Loader2 } from 'lucide-vue-next'
import { Button } from '@/components/ui/button'
import { UnlockCancelled, terminalApi, toApiError, type SdkHubKeyView, type SdkSettingsBody } from '@/api/terminal'
import { useTerminalStore } from '@/stores/terminal'
import { relativeTime } from '@/lib/terminal/format'
import { HUB_KEY_HOW, HUB_KEY_RISK, hubKeyView, keyProblem, sdkErrorView } from '@/lib/terminal/sdkBridge'
import { CARD_CLASS, FIELD_CLASS, LINK_BTN, TONE_TEXT, borderOf } from './tone'

const props = defineProps<{ keyInfo: SdkHubKeyView | null }>()
const emit = defineEmits<{
  /** 保存 / 清除成功：带回最新的设置全貌（只有状态，没有 Key）。 */
  (e: 'saved', body: SdkSettingsBody): void
  /** 有请求在路上（上层据此不让 Esc 关掉面板）。 */
  (e: 'busy', v: boolean): void
  /** 输入框里有没有还没保存的内容（上层据此不让点外面关掉面板）。 */
  (e: 'dirty', v: boolean): void
}>()

const terminal = useTerminalStore()

const draft = ref('')
const saving = ref(false)
const clearing = ref(false)
const confirmClear = ref(false)
const error = ref('')
const notice = ref('')
const howOpen = ref(false)

const view = computed(() => hubKeyView(props.keyInfo))
const busy = computed(() => saving.value || clearing.value)
// 还没输入时不报「请粘贴 Key」，免得一打开就是红字；输入了才检查
const problem = computed(() => (draft.value ? keyProblem(draft.value) : ''))
const canSave = computed(() => view.value.canSet && !busy.value && !!draft.value.trim() && !problem.value)
const savedAgo = computed(() => (props.keyInfo?.set && props.keyInfo.saved_at ? relativeTime(props.keyInfo.saved_at) : ''))

watch(busy, v => emit('busy', v))
watch(
  () => draft.value !== '',
  v => emit('dirty', v),
)
watch(draft, () => {
  error.value = ''
  notice.value = ''
})
let noticeTimer: ReturnType<typeof setTimeout> | undefined
// 离开页面时不留下任何痕迹
onBeforeUnmount(() => {
  draft.value = ''
  if (noticeTimer) clearTimeout(noticeTimer)
})

function flash(text: string) {
  notice.value = text
  if (noticeTimer) clearTimeout(noticeTimer)
  noticeTimer = setTimeout(() => {
    notice.value = ''
  }, 4000)
}

async function save() {
  if (!canSave.value) return
  saving.value = true
  error.value = ''
  confirmClear.value = false
  const key = draft.value.trim()
  try {
    const body = await terminal.sdkWrite(() => terminalApi.setSdkKey(key), '保存 Hub 保管的 Key 需要刚刚重新输入一次密码确认')
    draft.value = ''
    emit('saved', body)
    await nextTick() // 输入框的监听会清掉提示：等它跑完再提示「已保存」
    flash('已保存。Key 不会再显示出来。')
  } catch (e) {
    if (e instanceof UnlockCancelled) return // 没输入密码：什么都没发生，输入框里的内容留着
    error.value = sdkErrorView(toApiError(e)).message
  } finally {
    saving.value = false
  }
}

async function clearKey() {
  if (busy.value) return
  clearing.value = true
  error.value = ''
  try {
    const body = await terminal.sdkWrite(() => terminalApi.clearSdkKey(), '清除 Hub 保管的 Key 需要刚刚重新输入一次密码确认')
    confirmClear.value = false
    emit('saved', body)
    flash('已清除。')
  } catch (e) {
    if (e instanceof UnlockCancelled) return
    error.value = sdkErrorView(toApiError(e)).message
  } finally {
    clearing.value = false
  }
}
</script>

<template>
  <section :class="CARD_CLASS" data-testid="sdk-key-card" :data-busy="busy ? 'true' : 'false'">
    <div class="flex flex-wrap items-center justify-between gap-x-2 gap-y-1">
      <h3 class="text-xs font-semibold text-foreground">Hub 保管的 Key</h3>
      <span class="text-[11px] font-medium" :class="TONE_TEXT[view.tone]" :data-tone="view.tone" data-testid="sdk-key-status">
        {{ view.headline }}<template v-if="savedAgo && keyInfo?.set && view.tone === 'ok'">（{{ savedAgo }}保存）</template>
      </span>
    </div>
    <p v-if="view.detail" class="text-[11px] leading-relaxed text-muted-foreground" data-testid="sdk-key-detail">{{ view.detail }}</p>

    <!-- 取舍要在保存之前就让人看到：只想完全避开这个窗口的，就别用 Hub 保管 -->
    <p class="text-[11px] leading-relaxed text-amber-700 dark:text-amber-400" data-testid="sdk-key-risk">{{ HUB_KEY_RISK }}</p>
    <div>
      <button type="button" :class="[LINK_BTN, 'inline-flex items-center gap-0.5']" :aria-expanded="howOpen" data-testid="sdk-key-how-toggle" @click="howOpen = !howOpen">
        <ChevronDown v-if="howOpen" class="size-3" aria-hidden="true" /><ChevronRight v-else class="size-3" aria-hidden="true" />送达方式
      </button>
      <p v-if="howOpen" class="mt-1 text-[11px] leading-relaxed text-muted-foreground" data-testid="sdk-key-how">{{ HUB_KEY_HOW }}</p>
    </div>

    <!-- 不用 <form>：免得浏览器把它当成登录 / 注册表单，弹出「保存密码」或「建议强密码」 -->
    <div v-if="view.canSet" class="space-y-1.5">
      <label for="sdk-key-input" class="text-[11px] font-medium text-foreground">{{ view.setLabel === '保存' ? 'Cursor API Key' : `${view.setLabel}（粘贴新的 Cursor API Key）` }}</label>
      <div class="flex flex-wrap items-start gap-2">
        <div class="min-w-0 flex-1 basis-56 space-y-1">
          <input
            id="sdk-key-input"
            v-model="draft"
            type="password"
            name="sdk-cursor-api-key"
            autocomplete="off"
            autocapitalize="off"
            autocorrect="off"
            spellcheck="false"
            data-lpignore="true"
            data-1p-ignore="true"
            :disabled="busy"
            placeholder="粘贴 Key（只出不进：保存后不会再显示）"
            :class="[FIELD_CLASS, 'h-8 font-mono', borderOf(problem)]"
            :aria-invalid="problem ? 'true' : undefined"
            data-testid="sdk-key-input"
            @keydown.enter.prevent="save"
          />
          <p v-if="problem" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="sdk-key-problem">{{ problem }}</p>
        </div>
        <Button type="button" size="sm" class="h-8 gap-1 text-[11px]" :disabled="!canSave" data-testid="sdk-key-save" @click="save">
          <Loader2 v-if="saving" class="size-3 animate-spin" aria-hidden="true" />{{ saving ? '保存中…' : view.setLabel }}
        </Button>
      </div>
    </div>

    <div v-if="view.canClear" class="flex flex-wrap items-center gap-2" data-testid="sdk-key-clear-row">
      <template v-if="!confirmClear">
        <Button type="button" size="sm" variant="outline" class="h-7 text-[11px]" :disabled="busy" data-testid="sdk-key-clear" @click="confirmClear = true">清除 Key</Button>
      </template>
      <template v-else>
        <span class="text-[11px] text-amber-700 dark:text-amber-400">清除后，Key 来源是「Hub 保管」的预设会因为没有 Key 而无法运行，直到重新保存。确定清除？</span>
        <Button type="button" size="sm" variant="destructive" class="h-7 gap-1 text-[11px]" :disabled="busy" data-testid="sdk-key-clear-confirm" @click="clearKey">
          <Loader2 v-if="clearing" class="size-3 animate-spin" aria-hidden="true" />{{ clearing ? '清除中…' : '确定清除' }}
        </Button>
        <Button type="button" size="sm" variant="ghost" class="h-7 text-[11px]" :disabled="busy" data-testid="sdk-key-clear-cancel" @click="confirmClear = false">取消</Button>
      </template>
    </div>

    <p v-if="error" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="sdk-key-error">{{ error }}</p>
    <p v-if="notice" class="text-[11px] leading-relaxed text-emerald-700 dark:text-emerald-400" role="status" data-testid="sdk-key-notice">{{ notice }}</p>
  </section>
</template>
