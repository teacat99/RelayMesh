<script setup lang="ts">
// 「Cursor SDK → 环境与设置」页上的「地址与下载设置」卡片（#384 二期）：Hub 对外地址、自动检测、官方桥的下载镜像。
//
// 草稿在本卡片里改，「保存」才发请求，并且只带真正变了的项（lib/terminal/sdkBridge.ts 的 buildPatch；镜像前缀可能带令牌，
// 读接口从不回显，所以已保存的镜像不写新前缀就是沿用原来的）。输入的校验只取「一眼看得出不对」的子集，最终以服务端为准，
// 服务端的拒绝原因原样显示在卡片底部。需要刚刚解锁（SDK 写操作统一走 terminal.sdkWrite，必要时先弹密码框）。
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { Loader2, Plus, Trash2, Undo2 } from 'lucide-vue-next'
import { Button } from '@/components/ui/button'
import { UnlockCancelled, terminalApi, toApiError, type SdkSettingsBody } from '@/api/terminal'
import { useTerminalStore } from '@/stores/terminal'
import {
  blankMirror,
  buildPatch,
  draftOfSettings,
  hasProblems,
  hubAddrView,
  hubUrlTicketWarning,
  keptMirrors,
  sdkErrorView,
  settingsDirty,
  settingsProblems,
  type SettingsDraft,
} from '@/lib/terminal/sdkBridge'
import { CARD_CLASS, FIELD_CLASS, LINK_BTN, TONE_TEXT, borderOf } from './tone'

const props = defineProps<{ body: SdkSettingsBody }>()
const emit = defineEmits<{
  /** 保存成功：带回最新的设置全貌。 */
  (e: 'saved', body: SdkSettingsBody): void
  /** 有请求在路上（上层据此不让 Esc 关掉面板）。 */
  (e: 'busy', v: boolean): void
  /** 草稿相对已保存的设置有改动（上层据此不让点外面关掉面板）。 */
  (e: 'dirty', v: boolean): void
}>()

const terminal = useTerminalStore()

const draft = ref<SettingsDraft>(draftOfSettings(props.body.settings))
const saving = ref(false)
const error = ref('')
const notice = ref('')
let noticeTimer: ReturnType<typeof setTimeout> | undefined

const maxMirrors = computed(() => props.body.limits?.max_mirrors ?? 8)
const problems = computed(() => settingsProblems(draft.value, maxMirrors.value))
const patch = computed(() => buildPatch(props.body.settings, draft.value))
const dirty = computed(() => patch.value !== null)
const canSave = computed(() => dirty.value && !hasProblems(problems.value) && !saving.value)
const addr = computed(() => hubAddrView(props.body.hub))
const ticketWarn = computed(() => hubUrlTicketWarning(draft.value.hubUrl))
const kept = computed(() => keptMirrors(draft.value))
const hasBlankNew = computed(() => draft.value.mirrors.some(m => !m.saved && !m.removed && !m.name.trim() && !m.prefix.trim()))
const canAdd = computed(() => !saving.value && !hasBlankNew.value && kept.value.length < maxMirrors.value)

watch(saving, v => emit('busy', v))
watch(dirty, v => emit('dirty', v))
watch(draft, () => {
  error.value = ''
  notice.value = ''
}, { deep: true })

// 外面重读了设置（比如别处改了）：没在编辑就跟着更新草稿，编辑到一半不覆盖
watch(
  () => props.body.settings,
  (now, before) => {
    if (!settingsDirty(before, draft.value)) draft.value = draftOfSettings(now)
  },
)
onBeforeUnmount(() => {
  // 镜像前缀可能带令牌：离开页面时不留在内存里
  draft.value = draftOfSettings(undefined)
  if (noticeTimer) clearTimeout(noticeTimer)
})

function flash(text: string) {
  notice.value = text
  if (noticeTimer) clearTimeout(noticeTimer)
  noticeTimer = setTimeout(() => {
    notice.value = ''
  }, 4000)
}

function reset() {
  if (saving.value) return
  draft.value = draftOfSettings(props.body.settings)
  error.value = ''
}

function addMirror() {
  if (canAdd.value) draft.value.mirrors.push(blankMirror())
}

/** 删除：新加的行直接去掉；已保存的先标记，保存时才真正去掉（可以撤销）。 */
function removeMirror(key: number) {
  const i = draft.value.mirrors.findIndex(m => m.key === key)
  const m = draft.value.mirrors[i]
  if (!m) return
  if (m.saved) m.removed = true
  else draft.value.mirrors.splice(i, 1)
}

function restoreMirror(key: number) {
  const m = draft.value.mirrors.find(x => x.key === key)
  if (m) m.removed = false
}

async function save() {
  const p = patch.value
  if (!p || !canSave.value) return
  saving.value = true
  error.value = ''
  try {
    const body = await terminal.sdkWrite(
      () => terminalApi.saveSdkSettings(p),
      '保存 SDK 设置（下载镜像与 Hub 地址会进入主机上执行的命令）需要刚刚重新输入一次密码确认',
    )
    draft.value = draftOfSettings(body.settings)
    emit('saved', body)
    await nextTick() // 草稿的监听会清掉提示：等它跑完再提示「已保存」
    flash('已保存。')
  } catch (e) {
    if (e instanceof UnlockCancelled) return // 没输入密码：什么都没发生，草稿留着
    error.value = sdkErrorView(toApiError(e)).message
  } finally {
    saving.value = false
  }
}

const DETECT_HINT: Record<'auto' | 'off', string> = {
  auto: 'Hub 每 10 分钟扫一次已启用的主机；有 SDK 预设的在线主机每天只读核对一次官方桥的更新；打开这个页面时也会检测。执行模式是「需批准」的主机不会被自动检测。',
  off: '不自动检测：只有点「重新检测」才会在主机上执行命令；打开页面只显示上一次的结果。',
}
</script>

<template>
  <section :class="CARD_CLASS" data-testid="sdk-hub-card" :data-dirty="dirty ? 'true' : 'false'" :data-busy="saving ? 'true' : 'false'">
    <h3 class="text-xs font-semibold text-foreground">地址与下载设置</h3>

    <!-- Hub 对外地址 -->
    <div class="space-y-1">
      <label for="sdk-hub-url" class="text-[11px] font-medium text-foreground">Hub 对外地址</label>
      <input
        id="sdk-hub-url"
        v-model="draft.hubUrl"
        type="text"
        inputmode="url"
        autocomplete="off"
        autocapitalize="off"
        spellcheck="false"
        :disabled="saving"
        placeholder="https://hub.example.com（留空 = 用环境变量或设置页的「对外地址」）"
        :class="[FIELD_CLASS, 'h-8 font-mono', borderOf(problems.hubUrl)]"
        :aria-invalid="problems.hubUrl ? 'true' : undefined"
        data-testid="sdk-hub-url-input"
      />
      <p v-if="problems.hubUrl" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="sdk-hub-url-problem">{{ problems.hubUrl }}</p>
      <p v-else-if="ticketWarn" class="text-[11px] leading-relaxed text-amber-700 dark:text-amber-400" data-testid="sdk-hub-url-warning">{{ ticketWarn }}</p>
      <p class="text-[11px] leading-relaxed text-muted-foreground">
        主机访问这个 Hub 用的地址：替主机装垫片的命令、Hub 保管的 Key 的一次性票据都用它。地址只来自配置，绝不按请求头推导。
      </p>
      <p class="text-[11px] leading-relaxed" data-testid="sdk-hub-effective" :data-tone="addr.tone">
        <span class="text-muted-foreground">现在生效的地址：</span>
        <span class="break-all font-mono" :class="TONE_TEXT[addr.tone]">{{ addr.headline }}</span>
        <span v-if="addr.detail" class="block text-muted-foreground">{{ addr.detail }}</span>
      </p>
    </div>

    <!-- 自动检测 -->
    <div class="space-y-1.5">
      <span id="sdk-detect-label" class="block text-[11px] font-medium text-foreground">自动检测</span>
      <div class="inline-flex rounded-sm border border-border/70 bg-muted/20 p-0.5" role="radiogroup" aria-labelledby="sdk-detect-label">
        <button
          type="button"
          role="radio"
          :aria-checked="draft.detect === 'auto'"
          :disabled="saving"
          class="h-7 cursor-pointer rounded-xs px-3 text-[11px] font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-60"
          :class="draft.detect === 'auto' ? 'bg-primary text-primary-foreground shadow-xs' : 'text-muted-foreground hover:text-foreground'"
          data-testid="sdk-detect-auto"
          @click="draft.detect = 'auto'"
        >自动检测</button>
        <button
          type="button"
          role="radio"
          :aria-checked="draft.detect === 'off'"
          :disabled="saving"
          class="h-7 cursor-pointer rounded-xs px-3 text-[11px] font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-60"
          :class="draft.detect === 'off' ? 'bg-primary text-primary-foreground shadow-xs' : 'text-muted-foreground hover:text-foreground'"
          data-testid="sdk-detect-off"
          @click="draft.detect = 'off'"
        >只手动检测</button>
      </div>
      <p class="text-[11px] leading-relaxed text-muted-foreground" data-testid="sdk-detect-hint">{{ DETECT_HINT[draft.detect] }}</p>
    </div>

    <!-- 下载镜像 -->
    <div class="space-y-1.5" data-testid="sdk-mirrors">
      <div class="flex items-center justify-between gap-2">
        <span class="text-[11px] font-medium text-foreground">下载镜像</span>
        <span class="text-[10px] text-muted-foreground" data-testid="sdk-mirrors-count">{{ kept.length }} / {{ maxMirrors }}</span>
      </div>
      <p class="text-[11px] leading-relaxed text-muted-foreground">
        官方桥默认从 GitHub 下载。主机访问 GitHub 慢时可以加镜像：写法只有一种，「前缀 + 官方原始下载地址」（前缀形如 https://镜像域名/）。
        镜像只影响下载速度，不影响信任——下载后仍要核对哈希。前缀可能带令牌，所以保存后这里只显示域名，不再显示前缀。
      </p>
      <p v-if="problems.list" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="sdk-mirrors-problem">{{ problems.list }}</p>

      <ul v-if="draft.mirrors.length" class="space-y-2">
        <li
          v-for="m in draft.mirrors"
          :key="m.key"
          class="space-y-1.5 rounded-sm border border-border/50 bg-background/50 px-2.5 py-2"
          :data-removed="m.removed ? 'true' : 'false'"
          :data-saved="m.saved ? 'true' : 'false'"
          :data-testid="`sdk-mirror-row-${m.key}`"
        >
          <!-- 已标记删除：保存时才真正去掉 -->
          <div v-if="m.removed" class="flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
            <span class="min-w-0 truncate"><span class="font-mono line-through">{{ m.name }}</span>（保存后删除）</span>
            <button type="button" :class="[LINK_BTN, 'inline-flex shrink-0 items-center gap-0.5']" :disabled="saving" :data-testid="`sdk-mirror-restore-${m.key}`" @click="restoreMirror(m.key)">
              <Undo2 class="size-3" aria-hidden="true" />撤销删除
            </button>
          </div>
          <template v-else>
            <div class="flex items-start gap-2">
              <div class="min-w-0 flex-1 space-y-1.5">
                <!-- 已保存的镜像：名字不能改（改名 = 删除再添加），只显示域名 -->
                <div v-if="m.saved" class="min-w-0 text-[11px] leading-relaxed" :data-testid="`sdk-mirror-name-${m.key}`">
                  <span class="font-mono font-medium text-foreground">{{ m.name }}</span>
                  <span class="ml-2 break-all font-mono text-muted-foreground">{{ m.origin }}</span>
                  <span v-if="m.hasPath" class="ml-1 text-muted-foreground">（前缀里还带有路径）</span>
                </div>
                <div v-else class="space-y-1">
                  <input
                    v-model="m.name"
                    type="text"
                    autocomplete="off"
                    autocapitalize="off"
                    spellcheck="false"
                    :disabled="saving"
                    placeholder="镜像名（字母、数字、点、下划线、连字符）"
                    :class="[FIELD_CLASS, 'h-8 font-mono', borderOf(problems.rows[m.key]?.name)]"
                    :aria-label="'镜像名'"
                    :aria-invalid="problems.rows[m.key]?.name ? 'true' : undefined"
                    :data-testid="`sdk-mirror-name-${m.key}`"
                  />
                  <p v-if="problems.rows[m.key]?.name" class="text-[11px] leading-relaxed text-destructive" role="alert" :data-testid="`sdk-mirror-name-problem-${m.key}`">{{ problems.rows[m.key]?.name }}</p>
                </div>
                <div class="space-y-1">
                  <input
                    v-model="m.prefix"
                    type="text"
                    autocomplete="off"
                    autocapitalize="off"
                    spellcheck="false"
                    :disabled="saving"
                    :placeholder="m.saved ? '要换前缀就在这里写新的（留空 = 沿用已保存的前缀）' : '前缀，例如 https://镜像域名/'"
                    :class="[FIELD_CLASS, 'h-8 font-mono', borderOf(problems.rows[m.key]?.prefix)]"
                    :aria-label="m.saved ? '新前缀' : '前缀'"
                    :aria-invalid="problems.rows[m.key]?.prefix ? 'true' : undefined"
                    :data-testid="`sdk-mirror-prefix-${m.key}`"
                  />
                  <p v-if="problems.rows[m.key]?.prefix" class="text-[11px] leading-relaxed text-destructive" role="alert" :data-testid="`sdk-mirror-prefix-problem-${m.key}`">{{ problems.rows[m.key]?.prefix }}</p>
                </div>
              </div>
              <button
                type="button"
                class="mt-0.5 shrink-0 cursor-pointer rounded-sm p-1.5 text-muted-foreground transition-colors hover:bg-muted hover:text-destructive disabled:cursor-not-allowed disabled:opacity-60"
                :disabled="saving"
                :aria-label="`删除镜像 ${m.name || ''}`.trim()"
                :data-testid="`sdk-mirror-remove-${m.key}`"
                @click="removeMirror(m.key)"
              >
                <Trash2 class="size-3.5" aria-hidden="true" />
              </button>
            </div>
          </template>
        </li>
      </ul>
      <Button type="button" size="sm" variant="outline" class="h-7 gap-1 text-[11px]" :disabled="!canAdd" data-testid="sdk-mirror-add" @click="addMirror">
        <Plus class="size-3" aria-hidden="true" />添加镜像
      </Button>
    </div>

    <p v-if="error" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="sdk-hub-error">{{ error }}</p>
    <p v-if="notice" class="text-[11px] leading-relaxed text-emerald-700 dark:text-emerald-400" role="status" data-testid="sdk-hub-notice">{{ notice }}</p>

    <div class="flex flex-wrap items-center gap-2">
      <Button type="button" size="sm" class="h-7 gap-1 text-[11px]" :disabled="!canSave" data-testid="sdk-hub-save" @click="save">
        <Loader2 v-if="saving" class="size-3 animate-spin" aria-hidden="true" />{{ saving ? '保存中…' : '保存设置' }}
      </Button>
      <Button type="button" size="sm" variant="ghost" class="h-7 text-[11px]" :disabled="!dirty || saving" data-testid="sdk-hub-reset" @click="reset">还原</Button>
      <span v-if="dirty && !hasProblems(problems)" class="text-[11px] text-muted-foreground" data-testid="sdk-hub-dirty">有未保存的改动</span>
    </div>
  </section>
</template>
