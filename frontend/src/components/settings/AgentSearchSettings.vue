<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { toast } from 'vue-sonner'
import { Bot, Loader2, RefreshCw, RotateCcw, Save } from 'lucide-vue-next'
import { searchApi } from '@/api/search'
import { searchSemanticApi } from '@/api/searchSemantic'
import { searchErrorText } from '@/lib/searchUi'
import { priceFromConfig, type PriceSetting } from '@/lib/searchSemanticCost'
import {
  AGENT_QUOTA_FIELDS,
  DEFAULT_AGENT_SEARCH_QUOTA,
  DEFAULT_AGENT_SEARCH_QUOTA_LIMITS,
  accessToastText,
  agentQuotaEstimateLines,
  agentSearchSummary,
  keywordNote,
  quotaDraftDirty,
  quotaDraftProblems,
  quotaFromDraft,
  quotaPatch,
  quotaToDraft,
  quotaToastText,
  semanticNote,
  type AgentQuotaDraft,
  type AgentQuotaField,
  type AgentSearchAccess,
  type AgentSearchDeps,
  type AgentSearchQuotaInfo,
} from '@/lib/agentSearch'

// 智能体检索（#274）：智能体通过 MCP 的只读工具 search，在它所属的项目里查文档、任务、确认项和会话。
// 这里的两个开关决定它能不能用全文 / 语义两种方式；它们只影响智能体，不影响网页上的搜索，也不改变任何索引。
// 开关改动立即生效并持久化（下一次 search 调用就按新值判定），不需要另外保存。
// 每分钟额度（#303 C）：每个令牌每分钟最多查几次，默认 60 / 6 / 30，可以调；保存后下一次调用就按新额度判定。

const access = ref<AgentSearchAccess | null>(null)
const deps = ref<AgentSearchDeps>({ indexEnabled: null, indexAvailable: null, semanticEnabled: null, semanticProjects: null })
const loading = ref(true)
const loadError = ref('')
const busy = ref<'' | keyof AgentSearchAccess>('')
const refreshing = ref(false)

// 额度
const quotaInfo = ref<AgentSearchQuotaInfo | null>(null)
const quotaLoadError = ref('')
const draft = ref<AgentQuotaDraft>(quotaToDraft(DEFAULT_AGENT_SEARCH_QUOTA))
const quotaBusy = ref<'' | 'save' | 'reset'>('')
/** 估算要用的两个值来自上面「语义检索」的配置：每日 token 上限与每百万 token 单价；读不到就不给对应的那句。 */
const semCfg = ref<{ dailyTokenCap: number | null; price: PriceSetting | null }>({ dailyTokenCap: null, price: null })

/** 几个总开关与语义配置只用来给提示 / 估算；读不到就保持「未知」，界面不据此报警。 */
async function loadDeps() {
  const [idx, sem, cfg] = await Promise.allSettled([searchApi.status(), searchSemanticApi.status(), searchSemanticApi.get()])
  deps.value = {
    indexEnabled: idx.status === 'fulfilled' ? idx.value.enabled : null,
    indexAvailable: idx.status === 'fulfilled' ? idx.value.available : null,
    semanticEnabled: sem.status === 'fulfilled' ? sem.value.enabled : null,
    semanticProjects: sem.status === 'fulfilled' ? (sem.value.project_ids ?? []).length : null,
  }
  semCfg.value =
    cfg.status === 'fulfilled'
      ? { dailyTokenCap: Number.isFinite(cfg.value.config.daily_token_cap) ? cfg.value.config.daily_token_cap : null, price: priceFromConfig(cfg.value.config) }
      : { dailyTokenCap: null, price: null }
}

async function loadQuota() {
  quotaLoadError.value = ''
  try {
    quotaInfo.value = await searchApi.getAgentQuota()
    draft.value = quotaToDraft(quotaInfo.value.quota)
  } catch (e) {
    quotaLoadError.value = searchErrorText(e)
  }
}

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    access.value = await searchApi.getAgentAccess()
    await Promise.all([loadDeps(), loadQuota()])
  } catch (e) {
    loadError.value = searchErrorText(e)
  } finally {
    loading.value = false
  }
}

async function refreshDeps() {
  if (refreshing.value) return
  refreshing.value = true
  try {
    await loadDeps()
  } finally {
    refreshing.value = false
  }
}

onMounted(load)

async function toggle(which: keyof AgentSearchAccess) {
  if (!access.value || busy.value) return
  const next = !access.value[which]
  busy.value = which
  try {
    access.value = await searchApi.setAgentAccess({ [which]: next })
    toast.success(accessToastText(which, next))
  } catch (e) {
    toast.error(searchErrorText(e))
  } finally {
    busy.value = ''
  }
}

// ---- 额度 ----

const fieldMeta: Record<AgentQuotaField, { id: string; label: string; hint: string }> = {
  keyword_per_minute: { id: 'keyword', label: '全文检索 · 每个令牌每分钟', hint: '只读本机索引，没有外发' },
  semantic_per_minute: { id: 'semantic', label: '语义检索 · 每个令牌每分钟', hint: '每次查询都会外发查询词、计入用量' },
  semantic_global_per_minute: { id: 'global', label: '语义检索 · 全体令牌合计每分钟', hint: '也是语义查询向量外发的总限速（网页搜索框共用）' },
}

const savedQuota = computed(() => quotaInfo.value?.quota ?? DEFAULT_AGENT_SEARCH_QUOTA)
const quotaLimits = computed(() => quotaInfo.value?.limits ?? DEFAULT_AGENT_SEARCH_QUOTA_LIMITS)
const problems = computed(() => quotaDraftProblems(draft.value, quotaLimits.value))
const draftValid = computed(() => Object.keys(problems.value).length === 0)
const draftDirty = computed(() => (quotaInfo.value ? quotaDraftDirty(draft.value, quotaInfo.value.quota) : false))
/** 估算跟着输入走：草稿合法就按草稿算（改一个数立刻看到花费怎么变），不合法就按已保存的值。 */
const estimateLines = computed(() =>
  agentQuotaEstimateLines(quotaFromDraft(draft.value, quotaLimits.value) ?? savedQuota.value, { dailyTokenCap: semCfg.value.dailyTokenCap, price: semCfg.value.price }),
)

/** 草稿始终是字符串：不用 v-model（它在 type="number" 的输入框上会把输入自动转成数字），用户可以先清空再重新输入。 */
function onQuotaInput(f: AgentQuotaField, e: Event) {
  draft.value[f] = (e.target as HTMLInputElement).value
}

async function saveQuota() {
  const info = quotaInfo.value
  if (!info || quotaBusy.value || !draftDirty.value) return
  const next = quotaFromDraft(draft.value, quotaLimits.value)
  if (!next) return
  quotaBusy.value = 'save'
  try {
    quotaInfo.value = await searchApi.setAgentQuota(quotaPatch(next, info.quota))
    draft.value = quotaToDraft(quotaInfo.value.quota)
    toast.success(quotaToastText(quotaInfo.value.quota))
  } catch (e) {
    toast.error(searchErrorText(e))
  } finally {
    quotaBusy.value = ''
  }
}

/** 已保存的不是默认值：请求服务端恢复默认；已保存的就是默认值：只把输入框里没保存的改动撤掉。 */
async function resetQuota() {
  const info = quotaInfo.value
  if (!info || quotaBusy.value) return
  if (info.isDefault) {
    draft.value = quotaToDraft(info.defaults)
    return
  }
  quotaBusy.value = 'reset'
  try {
    quotaInfo.value = await searchApi.resetAgentQuota()
    draft.value = quotaToDraft(quotaInfo.value.quota)
    toast.success('已恢复默认额度。' + quotaToastText(quotaInfo.value.quota))
  } catch (e) {
    toast.error(searchErrorText(e))
  } finally {
    quotaBusy.value = ''
  }
}

const canReset = computed(() => !!quotaInfo.value && (!quotaInfo.value.isDefault || draftDirty.value))

const summary = computed(() => (access.value ? agentSearchSummary(access.value) : ''))
const kwNote = computed(() => (access.value ? keywordNote(access.value, deps.value) : null))
const semNote = computed(() => (access.value ? semanticNote(access.value, deps.value, savedQuota.value) : null))

const noteClass = (tone: 'warn' | 'info') =>
  tone === 'warn' ? 'border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-400' : 'border-border/70 bg-background/70 text-muted-foreground'

const rowClass = (on: boolean) => (on ? 'border-primary/40 bg-primary/10 text-foreground' : 'border-border/70 bg-card/60 text-muted-foreground')
</script>

<template>
  <section class="space-y-3" data-testid="agent-search-settings">
    <div class="flex items-center justify-between pb-1.5 border-b border-border/70">
      <div class="flex items-center gap-1.5">
        <Bot class="w-3.5 h-3.5 text-primary" />
        <span class="text-xs font-bold font-mono text-foreground">智能体检索</span>
      </div>
      <span v-if="access" class="text-[10px] font-mono px-1.5 py-0.5 rounded-xs border border-border/70 text-muted-foreground" data-testid="agent-search-state">{{ summary }}</span>
    </div>

    <p class="text-[11px] leading-relaxed text-muted-foreground">
      智能体用 MCP 的只读工具 <span class="font-mono text-foreground">search</span> 在它所属的项目里一次查文档、任务、确认项和会话（群聊消息不在其内），
      拿到的只是指向条目的引用和一小段片段，要看全文再用原有的工具打开。它只能查自己所属的项目，并遵守项目的权限档位；每次调用都有限额，超限会被告知稍后再试。
      审计里只记模式、类型、条数、查询词的字数和令牌名，<span class="text-foreground">不记查询词本身</span>。下面两个开关只管智能体，网页上的搜索不受影响。
    </p>

    <div v-if="loading" class="flex items-center gap-2 text-xs font-mono text-muted-foreground p-3">
      <Loader2 class="w-3.5 h-3.5 animate-spin" />
      <span>正在读取设置…</span>
    </div>

    <div v-else-if="loadError" class="p-2.5 rounded-xs border border-destructive/40 bg-destructive/10 text-destructive text-xs font-mono flex items-center justify-between gap-2" data-testid="agent-search-error">
      <span>{{ loadError }}</span>
      <button type="button" class="underline underline-offset-2 cursor-pointer shrink-0" @click="load">重试</button>
    </div>

    <template v-else-if="access">
      <button
        type="button"
        role="switch"
        :aria-checked="access.keyword"
        :disabled="!!busy"
        data-testid="agent-search-keyword-switch"
        class="w-full p-3 rounded-xs border text-left transition-all font-mono flex items-center justify-between gap-3 disabled:opacity-60 disabled:cursor-not-allowed cursor-pointer"
        :class="rowClass(access.keyword)"
        @click="toggle('keyword')"
      >
        <div class="space-y-0.5">
          <div class="text-xs font-semibold flex items-center gap-1.5">
            <Loader2 v-if="busy === 'keyword'" class="w-3.5 h-3.5 animate-spin" />
            <span>允许智能体使用全文检索</span>
          </div>
          <div class="text-[10px] text-muted-foreground" data-testid="agent-search-keyword-desc">只读本机的全文索引，没有任何外发；每个令牌每分钟最多 {{ savedQuota.keyword_per_minute }} 次。默认开启</div>
        </div>
        <div class="w-8 h-4.5 rounded-full transition-colors flex items-center p-0.5 shrink-0" :class="access.keyword ? 'bg-primary' : 'bg-muted-foreground/30'">
          <div class="w-3.5 h-3.5 rounded-full bg-white transition-transform" :class="access.keyword ? 'translate-x-3.5' : 'translate-x-0'"></div>
        </div>
      </button>
      <div v-if="kwNote" class="p-2.5 rounded-xs border text-[11px] leading-relaxed" :class="noteClass(kwNote.tone)" data-testid="agent-search-keyword-note" :data-tone="kwNote.tone">{{ kwNote.text }}</div>

      <button
        type="button"
        role="switch"
        :aria-checked="access.semantic"
        :disabled="!!busy"
        data-testid="agent-search-semantic-switch"
        class="w-full p-3 rounded-xs border text-left transition-all font-mono flex items-center justify-between gap-3 disabled:opacity-60 disabled:cursor-not-allowed cursor-pointer"
        :class="rowClass(access.semantic)"
        @click="toggle('semantic')"
      >
        <div class="space-y-0.5">
          <div class="text-xs font-semibold flex items-center gap-1.5">
            <Loader2 v-if="busy === 'semantic'" class="w-3.5 h-3.5 animate-spin" />
            <span>允许智能体使用语义检索</span>
          </div>
          <div class="text-[10px] text-muted-foreground" data-testid="agent-search-semantic-desc">每次查询都会把查询词发给嵌入服务（计入用量）；每个令牌每分钟最多 {{ savedQuota.semantic_per_minute }} 次。默认关闭</div>
        </div>
        <div class="w-8 h-4.5 rounded-full transition-colors flex items-center p-0.5 shrink-0" :class="access.semantic ? 'bg-primary' : 'bg-muted-foreground/30'">
          <div class="w-3.5 h-3.5 rounded-full bg-white transition-transform" :class="access.semantic ? 'translate-x-3.5' : 'translate-x-0'"></div>
        </div>
      </button>
      <div v-if="semNote" class="p-2.5 rounded-xs border text-[11px] leading-relaxed" :class="noteClass(semNote.tone)" data-testid="agent-search-semantic-note" :data-tone="semNote.tone">{{ semNote.text }}</div>

      <div class="flex items-center justify-between gap-2 text-[10px] font-mono text-muted-foreground">
        <span>语义检索还要求上面的「语义检索」总开关已打开、并且项目已勾选；两处都满足时智能体才真的能用。</span>
        <button type="button" class="shrink-0 h-6 px-2 rounded-xs border border-border/80 bg-background text-[11px] flex items-center gap-1 cursor-pointer hover:bg-muted transition-colors disabled:opacity-60" :disabled="refreshing" data-testid="agent-search-refresh" @click="refreshDeps">
          <RefreshCw class="w-3 h-3" :class="refreshing ? 'animate-spin' : ''" />
          <span>刷新提示</span>
        </button>
      </div>

      <!-- 每分钟额度（#303 C） -->
      <div class="space-y-2.5 pt-2 border-t border-border/70" data-testid="agent-quota">
        <div class="flex items-center justify-between">
          <span class="text-xs font-bold font-mono text-foreground">智能体检索额度</span>
          <span
            v-if="quotaInfo"
            class="text-[10px] font-mono px-1.5 py-0.5 rounded-xs border border-border/70 text-muted-foreground"
            data-testid="agent-quota-state"
            :data-default="quotaInfo.isDefault ? 'true' : 'false'"
          >{{ quotaInfo.isDefault ? '默认额度' : '已自定义' }}</span>
        </div>
        <p class="text-[11px] leading-relaxed text-muted-foreground">
          限制智能体用 <span class="font-mono text-foreground">search</span> 的频率：每个令牌每分钟最多几次，语义检索另有一个全体令牌合计的上限。
          超限的调用不算错误，智能体会被告知多久之后再试。保存后<span class="text-foreground">立即生效</span>，不需要重启；不改就保持默认（全文 {{ DEFAULT_AGENT_SEARCH_QUOTA.keyword_per_minute }}、语义 {{ DEFAULT_AGENT_SEARCH_QUOTA.semantic_per_minute }}、合计 {{ DEFAULT_AGENT_SEARCH_QUOTA.semantic_global_per_minute }}）。
        </p>

        <div v-if="quotaLoadError" class="p-2.5 rounded-xs border border-destructive/40 bg-destructive/10 text-destructive text-xs font-mono flex items-center justify-between gap-2" data-testid="agent-quota-load-error">
          <span>{{ quotaLoadError }}</span>
          <button type="button" class="underline underline-offset-2 cursor-pointer shrink-0" @click="loadQuota">重试</button>
        </div>

        <template v-else-if="quotaInfo">
          <div class="grid gap-2 sm:grid-cols-3">
            <label v-for="f in AGENT_QUOTA_FIELDS" :key="f" class="block space-y-1 font-mono" :data-testid="`agent-quota-field-${fieldMeta[f].id}`">
              <span class="block text-[11px] font-semibold text-foreground">{{ fieldMeta[f].label }}</span>
              <div class="relative">
                <input
                  :value="draft[f]"
                  type="number"
                  inputmode="numeric"
                  step="1"
                  :min="quotaLimits[f].min"
                  :max="quotaLimits[f].max"
                  :disabled="!!quotaBusy"
                  :data-testid="`agent-quota-input-${fieldMeta[f].id}`"
                  :aria-invalid="problems[f] ? 'true' : 'false'"
                  class="w-full h-7 pl-2 pr-8 text-xs font-mono rounded-xs border bg-background text-foreground focus:outline-hidden focus:ring-1 focus:ring-primary disabled:opacity-60"
                  :class="problems[f] ? 'border-destructive/60' : 'border-border'"
                  @input="onQuotaInput(f, $event)"
                  @keydown.enter.prevent="saveQuota"
                />
                <span class="absolute right-2 top-1/2 -translate-y-1/2 text-[10px] text-muted-foreground pointer-events-none">次</span>
              </div>
              <span class="block text-[10px] text-muted-foreground">范围 {{ quotaLimits[f].min }}–{{ quotaLimits[f].max }}，默认 {{ quotaInfo.defaults[f] }}。{{ fieldMeta[f].hint }}</span>
              <span v-if="problems[f]" class="block text-[10px] text-destructive" :data-testid="`agent-quota-error-${fieldMeta[f].id}`">{{ problems[f] }}</span>
            </label>
          </div>

          <div class="flex flex-wrap items-center gap-2">
            <button
              type="button"
              class="h-7 px-3 rounded-xs bg-primary text-primary-foreground text-[11px] font-mono flex items-center gap-1.5 cursor-pointer hover:opacity-90 transition-opacity disabled:opacity-50 disabled:cursor-not-allowed"
              :disabled="!!quotaBusy || !draftDirty || !draftValid"
              data-testid="agent-quota-save"
              @click="saveQuota"
            >
              <Loader2 v-if="quotaBusy === 'save'" class="w-3 h-3 animate-spin" />
              <Save v-else class="w-3 h-3" />
              <span>保存额度</span>
            </button>
            <button
              type="button"
              class="h-7 px-3 rounded-xs border border-border/80 bg-background text-[11px] font-mono flex items-center gap-1.5 cursor-pointer hover:bg-muted transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
              :disabled="!!quotaBusy || !canReset"
              data-testid="agent-quota-reset"
              @click="resetQuota"
            >
              <Loader2 v-if="quotaBusy === 'reset'" class="w-3 h-3 animate-spin" />
              <RotateCcw v-else class="w-3 h-3" />
              <span>恢复默认</span>
            </button>
            <span v-if="draftDirty" class="text-[10px] font-mono text-amber-700 dark:text-amber-400" data-testid="agent-quota-dirty">有未保存的改动</span>
          </div>

          <div class="p-2.5 rounded-xs border border-border/70 bg-background/70 text-[11px] leading-relaxed text-muted-foreground space-y-1" data-testid="agent-quota-estimate">
            <div class="text-[10px] font-mono font-semibold text-foreground">语义检索的花费估算（按合计额度推算的上限，不是预测）</div>
            <p v-for="(line, i) in estimateLines" :key="i">{{ line }}</p>
          </div>
        </template>
      </div>
    </template>
  </section>
</template>
