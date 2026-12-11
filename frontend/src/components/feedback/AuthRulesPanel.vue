<script setup lang="ts">
// 会话授权规则面板（#388；#422 改成「默认 + 自定义」）：合并后的「会话规范」弹窗里的「授权」页签。
// 用法和「常驻规则」一样：文本框里先放着默认版本（全局的「授权档位」，在设置里管理）的文字，直接改就是这个会话的自定义规则——
// 回执里的 auth: 行用自定义的，名称带「·自定义」；改回去（或点「恢复默认」、或清空再保存）就回到默认版本，不留一份与默认相同的「自定义」。
// 能做的事：写 / 改 / 恢复默认、预览智能体在回执里实际看到的那一行（服务端用与回执同一个函数生成）、回看最近 10 个版本并载入或回滚。
// 以前这里还有「默认版本」档位列表、状态说明条与 L0 / L1 切换（#388）：用户觉得多余，#422 删掉了，新写的自定义规则沿用默认版本的等级。
// 「默认版本取自哪一档」只剩顶部一个下拉（#422 改进：原来在输入区异步开关浮层里的授权档位下拉并到这里，浮层里不再有授权内容，用户 #21951）；
// 档位表本身（新增 / 编辑 / 设默认）在设置 → 会话规范 → 授权档位。不可逆操作（部署、推送、删数据、改凭据）在任何规则下都要发 L2 确认卡；
// 智能体改不了自己这个会话的授权规则（只有你在网页登录后能改）。
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { useDebounceFn } from '@vueuse/core'
import { Eye, EyeOff, History } from 'lucide-vue-next'
import { toast } from '@/components/ui/sonner'
import { promptsErrorMessage, workflowPromptsApi, type AuthPreview } from '@/api/workflowPrompts'
import { asyncModeErrorMessage } from '@/api/asyncMode'
import { asyncSwitchOn, profileOptionLabel } from '@/lib/asyncMode'
import { formatRevisionTime } from '@/lib/residentPrompt'
import {
  AUTH_MAX_DEFAULT,
  authDirty,
  authLength,
  authRevisionSummary,
  authSaveLabel,
  authSourceLine,
  authTarget,
  normalizeAuthText,
  type AuthLevel,
} from '@/lib/sessionAuth'
import { useAsyncModeStore } from '@/stores/asyncMode'
import { useSessionStore } from '@/stores/session'
import { useSettingsStore } from '@/stores/settings'
import { useSettingsUiStore } from '@/stores/settingsUi'
import { useWorkflowPromptsStore } from '@/stores/workflowPrompts'

const props = defineProps<{ workflowId: string }>()
/** done：保存成功 / 恢复默认之后请弹窗关闭；cancel：取消，或去设置里管理默认档位（弹窗也该关）。 */
const emit = defineEmits<{ (e: 'done'): void; (e: 'cancel'): void }>()

const router = useRouter()
const store = useWorkflowPromptsStore()
const asyncStore = useAsyncModeStore()
const sessionStore = useSessionStore()
const settingsStore = useSettingsStore()
const settingsUi = useSettingsUiStore()

const view = computed(() => store.view(props.workflowId))
const auth = computed(() => view.value?.auth ?? null)
const asyncView = computed(() => sessionStore.asyncMode)
/** 异步开关开着（#421：只看开关）：关着时规则也能先设好，只是回执里要等开启之后才会出现 auth: 行。 */
const switchOn = computed(() => asyncSwitchOn(asyncView.value))
const max = computed(() => auth.value?.max || AUTH_MAX_DEFAULT)
const loadError = computed(() => store.errors[props.workflowId] ?? '')

const draft = ref('')
/** 自定义规则的等级：界面不让人选——新写的沿用默认版本的等级，载入历史版本时带上那一版的等级。 */
const level = ref<AuthLevel>('L1')
/** 用户在这次打开期间改过文本框：之后到达的服务端状态不再覆盖他正在写的内容。 */
const touched = ref(false)
const formError = ref('')
const previewOpen = ref(false)
const preview = ref<AuthPreview | null>(null)
const previewError = ref('')
const revisionsOpen = ref(false)
let previewSeq = 0

/** 草稿最后要存成什么：与默认版本一样 / 清空 = 恢复默认（规则为空），否则是自定义。 */
const target = computed(() => (auth.value ? authTarget(draft.value, level.value, auth.value.base) : { rules: draft.value, level: level.value }))
const count = computed(() => authLength(draft.value))
/** 字数上限只管自定义：文本框里原样放着默认版本（它可能比自定义的上限还长）时照常能用。 */
const overLimit = computed(() => target.value.rules !== '' && count.value > max.value)
const dirty = computed(() => authDirty(draft.value, level.value, auth.value))
const canSave = computed(() => dirty.value && !overLimit.value && !store.busy)
const saveLabel = computed(() => authSaveLabel(draft.value, level.value, auth.value))
const revisions = computed(() => auth.value?.revisions ?? [])
const sourceLine = computed(() => authSourceLine(auth.value))

/** 「默认版本取自」下拉：只有一档时没有可选的，不显示。选的档位已被删掉时显示「跟随全局默认」（服务端同样回落到默认档位）。 */
const profiles = computed(() => asyncStore.profiles)
const defaultProfile = computed(() => profiles.value.find(p => p.is_default) ?? null)
const selectedProfileId = computed(() => {
  const id = auth.value?.base.selected_id ?? 0
  return profiles.value.some(p => p.id === id) ? id : 0
})

onMounted(() => {
  void asyncStore.loadProfiles()
})

/** 换这个会话的默认版本取自哪一档：与以前异步浮层里的下拉走同一个接口；已有的自定义规则不动，没有自定义时文本框里的默认文字随之换成新档位的。 */
async function pickBase(e: Event) {
  const id = Number((e.target as HTMLSelectElement).value)
  formError.value = ''
  try {
    await asyncStore.selectProfile(props.workflowId, id)
  } catch (err) {
    formError.value = asyncModeErrorMessage(err, '无法切换默认版本')
  }
}

/** 把文本框对齐到服务端状态：有自定义放自定义的；没有就放默认版本的文字（看得见、能直接改），等级跟着走。 */
function syncFromServer() {
  const a = auth.value
  if (!a) return
  draft.value = a.custom ? a.rules : a.base.rules
  level.value = (a.custom ? a.level : a.base.level) || 'L1'
}

syncFromServer()

// 服务端状态到达（首次加载 / 另一个标签页改了 / 默认版本的文字或档位变了）：没动过文本框就跟着更新
// 监听的是拼出来的字符串而不是数组：数组每次求值都是新对象，Vue 会当成「变了」，每次状态整体换新都白跑一遍
watch(
  () => [auth.value?.rev, auth.value?.custom, auth.value?.base.id, auth.value?.base.level, auth.value?.base.rules].join('\u0001'),
  () => {
    if (!touched.value) syncFromServer()
  },
)

// 默认版本变了（本页顶部的「默认版本取自」换了档位、在别的标签页换了档位、设置里改了档位的文案）：重取状态，预览跟着刷新。
// 工具栏上的授权状态在 session 仓库里，选档位 / 档位表变化都会先更新它，这里据此校准。
watch(
  () => {
    const v = asyncView.value
    // 异步状态每隔几秒就整体换成新对象（轮询），所以只比较与授权有关的字段拼成的字符串，没变就不重取
    return [v?.profile_id, v?.profile?.id, v?.profile?.name, v?.profile?.rules, v?.profile?.level, v?.base_profile?.rules, v?.auth_custom].join('\u0001')
  },
  () => {
    void store.load(props.workflowId, true).then(() => {
      if (previewOpen.value) void fetchPreview()
    })
  },
)

watch([draft, level], () => {
  if (previewOpen.value) refreshPreview()
})

watch(previewOpen, isOn => {
  if (isOn) void fetchPreview()
})

async function fetchPreview() {
  const mine = ++previewSeq
  try {
    const res = await workflowPromptsApi.previewAuth(props.workflowId, target.value.rules, target.value.level)
    if (mine !== previewSeq) return
    preview.value = res
    previewError.value = ''
  } catch (err) {
    if (mine !== previewSeq) return
    preview.value = null
    previewError.value = promptsErrorMessage(err, '无法生成预览')
  }
}
const refreshPreview = useDebounceFn(() => void fetchPreview(), 300)

onBeforeUnmount(() => {
  previewSeq++
})

function onInput() {
  touched.value = true
  formError.value = ''
}

function loadRevision(text: string, lv?: string) {
  draft.value = text
  if (lv === 'L0' || lv === 'L1') level.value = lv
  touched.value = true
  formError.value = ''
}

/** 去设置里管理默认档位（全局档位表）：弹窗先关，设置页接着打开。 */
function manage() {
  emit('cancel')
  settingsUi.openRules('auth')
  if (typeof window !== 'undefined' && window.innerWidth < 768) {
    void router.push({ path: '/settings', query: { module: 'relay' } })
  } else {
    settingsStore.openSettings()
  }
}

async function save() {
  const a = auth.value
  if (store.busy || !a) return
  formError.value = ''
  const t = authTarget(draft.value, level.value, a.base)
  try {
    const res = await store.saveAuth(props.workflowId, t.rules, t.level)
    const next = res.view.auth
    const baseName = next?.base.name ?? ''
    toast.success(
      !res.changed
        ? '内容没有变化，没有新增版本'
        : !next?.custom
          ? `已恢复默认：回执里的 auth: 行回到档位「${baseName}」`
          : `已保存自定义授权 v${next.rev}`,
      {
        description: !res.changed
          ? undefined
          : switchOn.value
            ? '智能体下一次调用 RelayMesh 时会收到一次变更提示。'
            : '异步对话开启后才会写进回执的 auth: 行。',
        duration: 2400,
      },
    )
    touched.value = false
    emit('done')
  } catch (err) {
    formError.value = promptsErrorMessage(err, '保存失败')
  }
}

/** 一键恢复默认：文本框放回默认版本的文字再保存（存成「恢复默认」）；写过的内容还在历史版本里，可以载入或回滚找回来。 */
async function resetToDefault() {
  const a = auth.value
  if (!a) return
  draft.value = a.base.rules
  level.value = a.base.level
  await save()
}

async function restore(id: number, rev: number) {
  formError.value = ''
  try {
    const res = await store.restoreAuth(props.workflowId, id)
    touched.value = false
    syncFromServer()
    toast.success(res.changed ? `已回滚：v${rev} 的规则存成了 v${res.view.auth?.rev ?? ''}` : '当前内容已经是这个版本', { duration: 2400 })
  } catch (err) {
    formError.value = promptsErrorMessage(err, '回滚失败')
  }
}
</script>

<template>
  <div class="space-y-3" data-testid="auth-panel">
    <p v-if="loadError && !auth" class="text-[11px] text-destructive flex items-center gap-1.5" data-testid="auth-load-error">
      <span>{{ loadError }}</span>
      <button type="button" class="underline cursor-pointer" @click="store.load(workflowId, true)">重试</button>
    </p>
    <p v-else-if="view && !view.auth" class="text-[11px] text-muted-foreground" data-testid="auth-unsupported">
      这个 Hub 还不支持会话自定义授权（版本较旧），只能在设置里改默认档位。
    </p>

    <div v-if="auth" class="space-y-1.5">
      <div class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[11px]">
        <span class="font-semibold text-foreground">授权规则</span>
        <span
          class="text-muted-foreground"
          data-testid="auth-source"
          :data-custom="auth.custom ? 'true' : 'false'"
        >· {{ sourceLine }}</span>
        <button
          type="button"
          data-testid="auth-profile-manage"
          class="ml-auto underline underline-offset-2 text-muted-foreground hover:text-foreground cursor-pointer"
          @click="manage"
        >在设置里管理默认档位…</button>
      </div>
      <label v-if="profiles.length > 1" class="flex flex-wrap items-center gap-2 text-[11px] text-muted-foreground" data-testid="auth-base">
        <span class="shrink-0">默认版本取自</span>
        <select
          data-testid="auth-base-select"
          class="min-w-0 flex-1 rounded-xs border border-border bg-background text-foreground text-[11px] py-0.5 px-1 cursor-pointer disabled:opacity-60"
          :value="selectedProfileId"
          :disabled="asyncStore.busy"
          @change="pickBase"
        >
          <option :value="0">跟随全局默认{{ defaultProfile ? `（${defaultProfile.name}）` : '' }}</option>
          <option v-for="p in profiles" :key="p.id" :value="p.id">{{ profileOptionLabel(p) }}</option>
        </select>
      </label>
      <p v-if="!switchOn" class="text-[10px] leading-relaxed text-muted-foreground" data-testid="auth-not-live">
        异步对话没有开启：开启后这份规则才会写进回执的 auth: 行，现在也可以先设好。
      </p>

      <textarea
        v-model="draft"
        data-testid="auth-text"
        rows="6"
        spellcheck="false"
        placeholder="例如：只做文档与分析；改代码、推送、部署都先问。（清空再保存 = 恢复默认）"
        class="w-full px-2.5 py-2 text-xs bg-background border border-border/80 rounded-xs focus:outline-none focus:border-primary text-foreground resize-y leading-relaxed min-h-[6rem] max-h-[40vh]"
        :class="overLimit ? 'border-destructive focus:border-destructive' : ''"
        :aria-invalid="overLimit"
        @input="onInput"
      />
      <div class="flex flex-wrap items-center justify-between gap-2 text-[11px]">
        <span
          class="tabular-nums"
          :class="overLimit ? 'text-destructive font-semibold' : 'text-muted-foreground'"
          data-testid="auth-count"
        >{{ count }} / {{ max }}</span>
        <span v-if="overLimit" class="text-destructive" data-testid="auth-over">超出 {{ count - max }} 个字，请删减后再保存</span>
        <button
          type="button"
          data-testid="auth-preview-toggle"
          class="flex items-center gap-1 text-muted-foreground hover:text-foreground cursor-pointer"
          :aria-expanded="previewOpen"
          @click="previewOpen = !previewOpen"
        >
          <EyeOff v-if="previewOpen" class="w-3 h-3" />
          <Eye v-else class="w-3 h-3" />
          <span>{{ previewOpen ? '收起预览' : '预览智能体看到的样子' }}</span>
        </button>
      </div>

      <div v-if="previewOpen" class="space-y-1" data-testid="auth-preview-box">
        <p v-if="previewError" class="text-[11px] text-destructive" data-testid="auth-preview-error">{{ previewError }}</p>
        <template v-else-if="preview">
          <p class="text-[10px] text-muted-foreground" data-testid="auth-preview-note">
            {{ preview.empty ? '现在是默认版本（没有自定义）：回执里的 auth: 行是这样（按当前档位渲染）：' : `下面就是回执头里的 auth: 行（按保存后的 v${preview.rev} 渲染）：` }}
          </p>
          <pre
            class="p-2 rounded-xs border border-border/70 bg-muted/40 text-[11px] leading-relaxed whitespace-pre-wrap break-words max-h-40 overflow-y-auto"
            data-testid="auth-preview"
          >{{ preview.effective.line }}</pre>
          <p v-if="preview.effective.cut" class="text-[10px] text-amber-600 dark:text-amber-400" data-testid="auth-preview-cut">
            这一行太长，回执里会被截断；请精简规则。
          </p>
        </template>
        <p v-else class="text-[11px] text-muted-foreground">生成中…</p>
      </div>
    </div>

    <div v-if="auth" class="rounded-xs border border-border/60">
      <button
        type="button"
        data-testid="auth-revisions-toggle"
        class="flex w-full items-center gap-1.5 px-2.5 py-1.5 text-left text-[11px] text-muted-foreground hover:text-foreground cursor-pointer"
        :aria-expanded="revisionsOpen"
        @click="revisionsOpen = !revisionsOpen"
      >
        <History class="w-3 h-3" />
        <span>历史版本</span>
        <span class="tabular-nums">（{{ revisions.length }}）</span>
        <span class="ml-auto text-[10px] text-muted-foreground/80">最近 10 个，可载入或回滚</span>
      </button>
      <ul v-if="revisionsOpen" class="border-t border-border/50 divide-y divide-border/40" data-testid="auth-revisions">
        <li v-if="revisions.length === 0" class="px-2.5 py-2 text-[11px] text-muted-foreground">还没有历史版本。</li>
        <li
          v-for="r in revisions"
          :key="r.id"
          :data-testid="`auth-rev-${r.rev}`"
          class="px-2.5 py-1.5 space-y-0.5"
        >
          <div class="flex items-center gap-2 text-[11px]">
            <span class="font-semibold text-foreground tabular-nums">v{{ r.rev }}</span>
            <span class="text-muted-foreground tabular-nums">{{ formatRevisionTime(r.created_at) }}</span>
            <span v-if="r.level && normalizeAuthText(r.text) !== ''" class="text-muted-foreground tabular-nums">{{ r.level }}</span>
            <span v-if="r.rev === auth.rev" class="px-1 rounded-xs border border-primary/40 bg-primary/10 text-primary text-[10px]">当前</span>
            <span class="flex-1" />
            <button
              type="button"
              :data-testid="`auth-rev-load-${r.rev}`"
              class="text-muted-foreground hover:text-foreground underline underline-offset-2 cursor-pointer"
              @click="loadRevision(r.text, r.level)"
            >载入</button>
            <button
              v-if="r.rev !== auth.rev"
              type="button"
              :data-testid="`auth-rev-restore-${r.rev}`"
              :disabled="store.busy"
              class="text-muted-foreground hover:text-foreground underline underline-offset-2 cursor-pointer disabled:opacity-50"
              @click="restore(r.id, r.rev)"
            >回滚</button>
          </div>
          <p class="text-[11px] text-muted-foreground leading-relaxed break-words">{{ authRevisionSummary(r.text) }}</p>
        </li>
      </ul>
    </div>

    <p v-if="formError" class="text-[11px] text-destructive" data-testid="auth-error">{{ formError }}</p>

    <div v-if="auth" class="flex flex-wrap items-center gap-2 pt-1">
      <button
        type="button"
        data-testid="auth-save"
        :disabled="!canSave"
        class="px-3 h-7 rounded-xs bg-primary text-primary-foreground text-[11px] font-semibold cursor-pointer hover:brightness-110 disabled:opacity-50 disabled:cursor-not-allowed"
        @click="save()"
      >{{ store.busy ? '保存中…' : saveLabel }}</button>
      <button
        v-if="auth.custom && target.rules !== ''"
        type="button"
        data-testid="auth-reset"
        :disabled="store.busy"
        class="px-3 h-7 rounded-xs border border-border/80 text-[11px] text-muted-foreground hover:text-foreground cursor-pointer disabled:opacity-50"
        title="清掉这个会话的自定义规则，回执里的 auth: 行回到默认版本；写过的内容还在历史版本里"
        @click="resetToDefault"
      >恢复默认</button>
      <button
        type="button"
        data-testid="auth-cancel"
        class="px-3 h-7 rounded-xs border border-border/80 text-[11px] text-muted-foreground hover:text-foreground cursor-pointer"
        @click="emit('cancel')"
      >取消</button>
      <span v-if="dirty" class="text-[10px] text-amber-600 dark:text-amber-400" data-testid="auth-dirty">有未保存的改动</span>
    </div>
  </div>
</template>
