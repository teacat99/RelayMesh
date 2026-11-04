<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { toast } from 'vue-sonner'
import { Lightbulb, Loader2, RefreshCw, RotateCcw, Save } from 'lucide-vue-next'
import { searchApi } from '@/api/search'
import { searchErrorText } from '@/lib/searchUi'
import {
  DEFAULT_SEARCH_HINTS,
  DEFAULT_SEARCH_HINTS_LIMITS,
  HINTS_NUM_FIELDS,
  hintsDraftDirty,
  hintsDraftProblems,
  hintsEstimateLine,
  hintsFromDraft,
  hintsNote,
  hintsPatch,
  hintsStatsLines,
  hintsSwitchToastText,
  hintsToDraft,
  hintsToastText,
  isHintsThresholdField,
  type HintsDraft,
  type HintsNumField,
  type SearchHintsInfo,
} from '@/lib/searchHints'

// 相关线索（#303 D，Q191 a）：用户给智能体发消息时，服务端在后台按这条消息的含义找几条「可能相关」的旧内容
// （时间 · 类型 · 标题 · 编号），挂在这条消息上；智能体读到这条消息时一并看到，只是线索，不是指令，不展开正文。
// 开关点一下就保存；四个数字项编辑后点「保存」，立即生效（下一条消息就按新设置算，已经算好的线索在给智能体看之前也按新设置再过滤一遍）。

const info = ref<SearchHintsInfo | null>(null)
const loading = ref(true)
const loadError = ref('')
const refreshing = ref(false)
const draft = ref<HintsDraft>(hintsToDraft(DEFAULT_SEARCH_HINTS))
const busy = ref<'' | 'switch' | 'save' | 'reset'>('')

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    info.value = await searchApi.getHints()
    draft.value = hintsToDraft(info.value.config)
  } catch (e) {
    loadError.value = searchErrorText(e)
  } finally {
    loading.value = false
  }
}

/** 只刷新统计与「智能体语义开关」这类别处会变的只读信息；输入框里没保存的改动不动。 */
async function refresh() {
  if (refreshing.value || busy.value || !info.value) return
  refreshing.value = true
  try {
    const next = await searchApi.getHints()
    const keepDraft = draftDirty.value
    info.value = next
    if (!keepDraft) draft.value = hintsToDraft(next.config)
  } catch (e) {
    toast.error(searchErrorText(e))
  } finally {
    refreshing.value = false
  }
}

onMounted(load)

const fieldMeta: Record<HintsNumField, { id: string; label: string; unit: string; hint: string; step: string }> = {
  max: { id: 'max', label: '每条消息最多带几条', unit: '条', hint: '线索越多，智能体上下文占得越多', step: '1' },
  threshold: { id: 'threshold', label: '相似度下限', unit: '', hint: '管文档、任务、确认项。越高越严格：太低什么都算相关，太高几乎没有线索', step: '0.01' },
  session_threshold: {
    id: 'session-threshold',
    label: '会话汇报类的相似度下限',
    unit: '',
    hint: '只管早先的会话汇报，与「相似度下限」各管各的。短而泛的状态询问容易带出没信息量的旧汇报，所以默认更严',
    step: '0.01',
  },
  per_hour: { id: 'per-hour', label: '每小时最多算几次', unit: '次', hint: '每次都会把消息的前 200 字发给嵌入服务，计入每日 token', step: '1' },
}

const saved = computed(() => info.value?.config ?? DEFAULT_SEARCH_HINTS)
const limits = computed(() => info.value?.limits ?? DEFAULT_SEARCH_HINTS_LIMITS)
const problems = computed(() => hintsDraftProblems(draft.value, limits.value))
const draftValid = computed(() => Object.keys(problems.value).length === 0)
const draftDirty = computed(() => (info.value ? hintsDraftDirty(draft.value, info.value.config) : false))
const canReset = computed(() => !!info.value && (!info.value.isDefault || draftDirty.value))
const note = computed(() => (info.value ? hintsNote(info.value) : null))
const statsLines = computed(() => (info.value ? hintsStatsLines(info.value.stats, saved.value.per_hour) : []))
/** 估算跟着输入走：草稿合法就按草稿算（改一个数立刻看到花费怎么变），不合法就按已保存的值。 */
const estimate = computed(() => hintsEstimateLine((hintsFromDraft(draft.value, limits.value, saved.value.enabled) ?? saved.value).per_hour))

function fmtRange(f: HintsNumField): string {
  const r = limits.value[f]
  return isHintsThresholdField(f) ? `${r.min.toFixed(2)}–${r.max.toFixed(2)}` : `${r.min}–${r.max}`
}

function fmtDefault(f: HintsNumField): string {
  const d = info.value?.defaults[f] ?? DEFAULT_SEARCH_HINTS[f]
  return isHintsThresholdField(f) ? Number(d).toFixed(2) : String(d)
}

/** 草稿始终是字符串：不用 v-model（它在 type="number" 的输入框上会把输入自动转成数字），用户可以先清空再重新输入。 */
function onInput(f: HintsNumField, e: Event) {
  draft.value[f] = (e.target as HTMLInputElement).value
}

async function toggle() {
  const cur = info.value
  if (!cur || busy.value) return
  const next = !cur.config.enabled
  busy.value = 'switch'
  try {
    const res = await searchApi.setHints({ enabled: next })
    // 开关立即保存；输入框里没保存的数字改动保留，不被服务端的旧值覆盖
    const keepDraft = draftDirty.value
    info.value = res
    if (!keepDraft) draft.value = hintsToDraft(res.config)
    toast.success(hintsSwitchToastText(res.config.enabled))
  } catch (e) {
    toast.error(searchErrorText(e))
  } finally {
    busy.value = ''
  }
}

async function save() {
  const cur = info.value
  if (!cur || busy.value || !draftDirty.value) return
  const next = hintsFromDraft(draft.value, limits.value, cur.config.enabled)
  if (!next) return
  busy.value = 'save'
  try {
    info.value = await searchApi.setHints(hintsPatch(next, cur.config))
    draft.value = hintsToDraft(info.value.config)
    toast.success(hintsToastText(info.value.config))
  } catch (e) {
    toast.error(searchErrorText(e))
  } finally {
    busy.value = ''
  }
}

/** 已保存的不是默认值：请求服务端恢复默认；已保存的就是默认值：只把输入框里没保存的改动撤掉。 */
async function reset() {
  const cur = info.value
  if (!cur || busy.value) return
  if (cur.isDefault) {
    draft.value = hintsToDraft(cur.defaults)
    return
  }
  busy.value = 'reset'
  try {
    info.value = await searchApi.resetHints()
    draft.value = hintsToDraft(info.value.config)
    toast.success('已恢复默认。' + hintsToastText(info.value.config))
  } catch (e) {
    toast.error(searchErrorText(e))
  } finally {
    busy.value = ''
  }
}

const noteClass = (tone: 'warn' | 'info') =>
  tone === 'warn' ? 'border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-400' : 'border-border/70 bg-background/70 text-muted-foreground'
</script>

<template>
  <section class="space-y-3" data-testid="search-hints-settings">
    <div class="flex items-center justify-between pb-1.5 border-b border-border/70">
      <div class="flex items-center gap-1.5">
        <Lightbulb class="w-3.5 h-3.5 text-primary" />
        <span class="text-xs font-bold font-mono text-foreground">相关线索</span>
      </div>
      <span
        v-if="info"
        class="text-[10px] font-mono px-1.5 py-0.5 rounded-xs border border-border/70 text-muted-foreground"
        data-testid="search-hints-state"
        :data-enabled="info.config.enabled ? 'true' : 'false'"
        :data-default="info.isDefault ? 'true' : 'false'"
      >{{ info.config.enabled ? '已开启' : '已关闭' }} · {{ info.isDefault ? '默认设置' : '已自定义' }}</span>
    </div>

    <p class="text-[11px] leading-relaxed text-muted-foreground">
      你给智能体发消息时，服务端在后台按这条消息的<span class="text-foreground">含义</span>找几条可能相关的旧内容（文档、任务、确认项、早先的会话轮次），
      把「时间 · 类型 · 标题 · 编号」挂在这条消息上；智能体读到消息时一并看到，需要的话再用 <span class="font-mono text-foreground">search</span> 等工具按编号打开。
      它<span class="text-foreground">只是线索，不是指令</span>，不展开正文，也不会让发送变慢——没算好就先发，算不出来就没有线索。
      范围、权限与智能体的 search 工具一致：只查消息所在的项目，只给它有权看的内容；同一工作流里几小时内刚发生的轮次（它的上下文里多半还有）不算线索；早先的会话汇报另有一个更严的相似度下限（默认 0.70），免得短而泛的消息带出没信息量的旧汇报。
      代价：每条够长的消息会把<span class="text-foreground">前 200 字</span>（外发前已遮蔽密钥）发给嵌入服务，计入「语义检索」的每日 token；太短的消息（「继续」「好的」）不查。
    </p>

    <div v-if="loading" class="flex items-center gap-2 text-xs font-mono text-muted-foreground p-3">
      <Loader2 class="w-3.5 h-3.5 animate-spin" />
      <span>正在读取设置…</span>
    </div>

    <div v-else-if="loadError" class="p-2.5 rounded-xs border border-destructive/40 bg-destructive/10 text-destructive text-xs font-mono flex items-center justify-between gap-2" data-testid="search-hints-load-error">
      <span>{{ loadError }}</span>
      <button type="button" class="underline underline-offset-2 cursor-pointer shrink-0" @click="load">重试</button>
    </div>

    <template v-else-if="info">
      <button
        type="button"
        role="switch"
        :aria-checked="info.config.enabled"
        :disabled="!!busy"
        data-testid="search-hints-switch"
        class="w-full p-3 rounded-xs border text-left transition-all font-mono flex items-center justify-between gap-3 disabled:opacity-60 disabled:cursor-not-allowed cursor-pointer"
        :class="info.config.enabled ? 'border-primary/40 bg-primary/10 text-foreground' : 'border-border/70 bg-card/60 text-muted-foreground'"
        @click="toggle"
      >
        <div class="space-y-0.5">
          <div class="text-xs font-semibold flex items-center gap-1.5">
            <Loader2 v-if="busy === 'switch'" class="w-3.5 h-3.5 animate-spin" />
            <span>给发出的消息附上相关线索</span>
          </div>
          <div class="text-[10px] text-muted-foreground">只用语义检索（关键词噪音太多）；关掉后不再计算，已经算好的也不再给智能体。默认开启</div>
        </div>
        <div class="w-8 h-4.5 rounded-full transition-colors flex items-center p-0.5 shrink-0" :class="info.config.enabled ? 'bg-primary' : 'bg-muted-foreground/30'">
          <div class="w-3.5 h-3.5 rounded-full bg-white transition-transform" :class="info.config.enabled ? 'translate-x-3.5' : 'translate-x-0'"></div>
        </div>
      </button>
      <div v-if="note" class="p-2.5 rounded-xs border text-[11px] leading-relaxed" :class="noteClass(note.tone)" data-testid="search-hints-note" :data-tone="note.tone">{{ note.text }}</div>

      <div class="grid gap-2 sm:grid-cols-2 xl:grid-cols-4">
        <label v-for="f in HINTS_NUM_FIELDS" :key="f" class="block space-y-1 font-mono" :data-testid="`search-hints-field-${fieldMeta[f].id}`">
          <span class="block text-[11px] font-semibold text-foreground">{{ fieldMeta[f].label }}</span>
          <div class="relative">
            <input
              :value="draft[f]"
              type="number"
              inputmode="decimal"
              :step="fieldMeta[f].step"
              :min="limits[f].min"
              :max="limits[f].max"
              :disabled="!!busy"
              :data-testid="`search-hints-input-${fieldMeta[f].id}`"
              :aria-invalid="problems[f] ? 'true' : 'false'"
              class="w-full h-7 pl-2 pr-8 text-xs font-mono rounded-xs border bg-background text-foreground focus:outline-hidden focus:ring-1 focus:ring-primary disabled:opacity-60"
              :class="problems[f] ? 'border-destructive/60' : 'border-border'"
              @input="onInput(f, $event)"
              @keydown.enter.prevent="save"
            />
            <span v-if="fieldMeta[f].unit" class="absolute right-2 top-1/2 -translate-y-1/2 text-[10px] text-muted-foreground pointer-events-none">{{ fieldMeta[f].unit }}</span>
          </div>
          <span class="block text-[10px] text-muted-foreground">范围 {{ fmtRange(f) }}，默认 {{ fmtDefault(f) }}。{{ fieldMeta[f].hint }}</span>
          <span v-if="problems[f]" class="block text-[10px] text-destructive" :data-testid="`search-hints-error-${fieldMeta[f].id}`">{{ problems[f] }}</span>
        </label>
      </div>

      <div class="flex flex-wrap items-center gap-2">
        <button
          type="button"
          class="h-7 px-3 rounded-xs bg-primary text-primary-foreground text-[11px] font-mono flex items-center gap-1.5 cursor-pointer hover:opacity-90 transition-opacity disabled:opacity-50 disabled:cursor-not-allowed"
          :disabled="!!busy || !draftDirty || !draftValid"
          data-testid="search-hints-save"
          @click="save"
        >
          <Loader2 v-if="busy === 'save'" class="w-3 h-3 animate-spin" />
          <Save v-else class="w-3 h-3" />
          <span>保存</span>
        </button>
        <button
          type="button"
          class="h-7 px-3 rounded-xs border border-border/80 bg-background text-[11px] font-mono flex items-center gap-1.5 cursor-pointer hover:bg-muted transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
          :disabled="!!busy || !canReset"
          data-testid="search-hints-reset"
          @click="reset"
        >
          <Loader2 v-if="busy === 'reset'" class="w-3 h-3 animate-spin" />
          <RotateCcw v-else class="w-3 h-3" />
          <span>恢复默认</span>
        </button>
        <span v-if="draftDirty" class="text-[10px] font-mono text-amber-700 dark:text-amber-400" data-testid="search-hints-dirty">有未保存的改动</span>
      </div>

      <div class="p-2.5 rounded-xs border border-border/70 bg-background/70 text-[11px] leading-relaxed text-muted-foreground space-y-1" data-testid="search-hints-stats">
        <div class="flex items-center justify-between gap-2">
          <span class="text-[10px] font-mono font-semibold text-foreground">运行情况与花费估算</span>
          <button type="button" class="shrink-0 h-6 px-2 rounded-xs border border-border/80 bg-background text-[11px] font-mono flex items-center gap-1 cursor-pointer hover:bg-muted transition-colors disabled:opacity-60" :disabled="refreshing" data-testid="search-hints-refresh" @click="refresh">
            <RefreshCw class="w-3 h-3" :class="refreshing ? 'animate-spin' : ''" />
            <span>刷新</span>
          </button>
        </div>
        <p v-for="(line, i) in statsLines" :key="`s${i}`" :data-testid="`search-hints-stats-line-${i}`">{{ line }}</p>
        <p data-testid="search-hints-estimate">{{ estimate }}</p>
      </div>
    </template>
  </section>
</template>
