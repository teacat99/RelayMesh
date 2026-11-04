<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { toast } from 'vue-sonner'
import { Database, Loader2, RefreshCw } from 'lucide-vue-next'
import { searchApi, SearchUnavailableError, type SearchIndexStatus } from '@/api/search'
import { useGlobalSearchStore } from '@/stores/globalSearch'
import { SEARCH_KIND_LABEL, SEARCH_KIND_ORDER, buildProgressText, pageSearchWiredText, searchErrorText, unavailableText } from '@/lib/searchUi'

// 全文索引（词法检索）的状态与开关。和全局搜索对话框页脚里的开关是同一个开关（同一份服务端设置），
// 这里多给了每一类内容的索引进度，方便确认「建好了没有」。

const globalSearch = useGlobalSearchStore()

const status = ref<SearchIndexStatus | null>(null)
const loading = ref(true)
const loadError = ref('')
const busy = ref(false)

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    status.value = await searchApi.status()
  } catch (e) {
    loadError.value = searchErrorText(e)
  } finally {
    loading.value = false
  }
}

onMounted(load)

/** 环境变量强制关闭 / 这套 SQLite 不支持：网页上改不了。 */
const locked = computed(() => !!status.value && !status.value.enabled && (status.value.reason === 'env_off' || status.value.reason === 'unsupported'))
const switchDisabled = computed(() => busy.value || !status.value || status.value.reason === 'env_off' || status.value.reason === 'unsupported')

const state = computed(() => {
  const st = status.value
  if (!st) return { label: '', tone: 'off' as const }
  if (!st.enabled) return { label: st.reason === 'env_off' ? '被环境变量关闭' : '已关闭', tone: 'off' as const }
  if (!st.available) return { label: '不可用', tone: 'bad' as const }
  if (st.building || st.rebuilding) return { label: '建立中', tone: 'busy' as const }
  return { label: '就绪', tone: 'ok' as const }
})

const progress = computed(() => buildProgressText(status.value?.kinds))
const total = computed(() => (status.value?.kinds ?? []).reduce((sum, k) => sum + k.indexed, 0))
const kindRows = computed(() => {
  const byKind = new Map((status.value?.kinds ?? []).map(k => [k.kind, k]))
  return SEARCH_KIND_ORDER.map(kind => ({ kind, label: SEARCH_KIND_LABEL[kind], info: byKind.get(kind) })).filter(r => r.info)
})
const lockedText = computed(() => (status.value ? unavailableText(status.value.reason ?? 'error', status.value.detail ?? '') : null))

async function setEnabled(next: boolean) {
  if (switchDisabled.value) return
  busy.value = true
  try {
    status.value = await searchApi.setIndexEnabled(next)
    void globalSearch.refreshStatus()
    toast.success(next ? '全文索引已开启，后台开始补齐' : '全文索引已关闭（索引数据保留，再开启时补齐）')
  } catch (e) {
    if (e instanceof SearchUnavailableError) {
      const t = unavailableText(e.reason, e.detail)
      toast.error(`${t.title}：${t.hint}`)
      void load()
    } else {
      toast.error(searchErrorText(e))
    }
  } finally {
    busy.value = false
  }
}

/** 「页面搜索走全文索引」（#266 / 1c）：只管页面里的搜索，和全局搜索、索引是否在维护无关；改动立即生效并持久化。 */
async function setPageIndex(next: boolean) {
  if (busy.value || !status.value) return
  busy.value = true
  try {
    status.value = await searchApi.setPageIndexEnabled(next)
    toast.success(next ? '页面搜索会先问全文索引（不能用时自动回退原来的搜索）' : '页面搜索已回到原来的搜索方式')
  } catch (e) {
    toast.error(searchErrorText(e))
  } finally {
    busy.value = false
  }
}

const pillClass = (tone: string) =>
  tone === 'ok'
    ? 'border-primary/40 bg-primary/10 text-primary'
    : tone === 'busy'
      ? 'border-amber-500/40 bg-amber-500/10 text-amber-600 dark:text-amber-400'
      : tone === 'bad'
        ? 'border-destructive/40 bg-destructive/10 text-destructive'
        : 'border-border/70 text-muted-foreground'
</script>

<template>
  <section class="space-y-3" data-testid="search-index-settings">
    <div class="flex items-center justify-between pb-1.5 border-b border-border/70">
      <div class="flex items-center gap-1.5">
        <Database class="w-3.5 h-3.5 text-primary" />
        <span class="text-xs font-bold font-mono text-foreground">全文索引</span>
      </div>
      <span v-if="status" class="text-[10px] font-mono px-1.5 py-0.5 rounded-xs border" :class="pillClass(state.tone)" data-testid="search-index-state">{{ state.label }}</span>
    </div>

    <p class="text-[11px] leading-relaxed text-muted-foreground">
      一个入口（Ctrl+K / ⌘K）同时搜项目文档、任务、确认项、会话汇报、你追加给智能体的话与群消息。索引由服务端在本机的 SQLite 里建立和维护，不依赖任何外部服务；
      关闭后搜索不可用（各页面里原有的搜索照常），数据保留，再开启时自动补齐。
    </p>

    <div v-if="loading" class="flex items-center gap-2 text-xs font-mono text-muted-foreground p-3">
      <Loader2 class="w-3.5 h-3.5 animate-spin" />
      <span>正在读取索引状态…</span>
    </div>

    <div v-else-if="loadError" class="p-2.5 rounded-xs border border-destructive/40 bg-destructive/10 text-destructive text-xs font-mono flex items-center justify-between gap-2" data-testid="search-index-load-error">
      <span>{{ loadError }}</span>
      <button type="button" class="underline underline-offset-2 cursor-pointer shrink-0" @click="load">重试</button>
    </div>

    <template v-else-if="status">
      <button
        type="button"
        role="switch"
        :aria-checked="status.enabled"
        :disabled="switchDisabled"
        data-testid="search-index-switch"
        class="w-full p-3 rounded-xs border text-left transition-all font-mono flex items-center justify-between gap-3 disabled:opacity-60 disabled:cursor-not-allowed"
        :class="[status.enabled ? 'border-primary/40 bg-primary/10 text-foreground' : 'border-border/70 bg-card/60 text-muted-foreground', switchDisabled ? '' : 'cursor-pointer']"
        @click="setEnabled(!status.enabled)"
      >
        <div class="space-y-0.5">
          <div class="text-xs font-semibold flex items-center gap-1.5">
            <Loader2 v-if="busy" class="w-3.5 h-3.5 animate-spin" />
            <span>启用全文索引</span>
          </div>
          <div class="text-[10px] text-muted-foreground">改动立即生效并持久化，不需要另外保存</div>
        </div>
        <div class="w-8 h-4.5 rounded-full transition-colors flex items-center p-0.5 shrink-0" :class="status.enabled ? 'bg-primary' : 'bg-muted-foreground/30'">
          <div class="w-3.5 h-3.5 rounded-full bg-white transition-transform" :class="status.enabled ? 'translate-x-3.5' : 'translate-x-0'"></div>
        </div>
      </button>

      <div v-if="locked && lockedText" class="p-2.5 rounded-xs border border-border/70 bg-background/70 text-[11px] leading-relaxed text-muted-foreground space-y-0.5" data-testid="search-index-locked">
        <div class="font-semibold text-foreground">{{ lockedText.title }}</div>
        <div>{{ lockedText.hint }}</div>
      </div>

      <button
        type="button"
        role="switch"
        :aria-checked="status.page_index"
        :disabled="busy"
        data-testid="search-page-index-switch"
        class="w-full p-3 rounded-xs border text-left transition-all font-mono flex items-center justify-between gap-3 disabled:opacity-60 disabled:cursor-not-allowed"
        :class="[status.page_index ? 'border-primary/40 bg-primary/10 text-foreground' : 'border-border/70 bg-card/60 text-muted-foreground', busy ? '' : 'cursor-pointer']"
        @click="setPageIndex(!status.page_index)"
      >
        <div class="space-y-0.5">
          <div class="text-xs font-semibold">页面搜索走全文索引</div>
          <div class="text-[10px] leading-relaxed text-muted-foreground">
            页面里的搜索（已接入哪些见下一行）先问全文索引，规则与全局搜索一致；索引不可用、检索词太短或候选太多时自动回退原来的搜索，关掉立即回退。规则差别见手册。
          </div>
          <div class="text-[10px] text-muted-foreground" data-testid="search-page-index-pages">{{ pageSearchWiredText(status.page_index_pages) }}</div>
        </div>
        <div class="w-8 h-4.5 rounded-full transition-colors flex items-center p-0.5 shrink-0" :class="status.page_index ? 'bg-primary' : 'bg-muted-foreground/30'">
          <div class="w-3.5 h-3.5 rounded-full bg-white transition-transform" :class="status.page_index ? 'translate-x-3.5' : 'translate-x-0'"></div>
        </div>
      </button>

      <div v-if="status.enabled" class="p-3 rounded-xs border border-border/70 bg-card/60 space-y-2" data-testid="search-index-detail">
        <div class="flex items-center justify-between gap-2">
          <div class="text-xs font-mono text-foreground" data-testid="search-index-summary">
            <template v-if="!status.available">索引不可用{{ status.detail ? `：${status.detail}` : '' }}</template>
            <template v-else-if="status.building || status.rebuilding">索引建立中{{ progress ? ` · ${progress}` : '' }}（建好之前结果可能不完整）</template>
            <template v-else>索引就绪 · 共 {{ total.toLocaleString('zh-CN') }} 条</template>
          </div>
          <button type="button" class="shrink-0 h-6 px-2 rounded-xs border border-border/80 bg-background text-[11px] font-mono flex items-center gap-1 cursor-pointer hover:bg-muted transition-colors" data-testid="search-index-refresh" @click="load">
            <RefreshCw class="w-3 h-3" />
            <span>刷新</span>
          </button>
        </div>
        <ul v-if="kindRows.length" class="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-0.5 text-[11px] font-mono text-muted-foreground" data-testid="search-index-kinds">
          <li v-for="r in kindRows" :key="r.kind" class="flex items-center justify-between gap-2" :data-testid="`search-index-kind-${r.kind}`">
            <span>{{ r.label }}</span>
            <span class="text-foreground">{{ r.info!.indexed.toLocaleString('zh-CN') }} / {{ r.info!.source.toLocaleString('zh-CN') }}<span v-if="r.info!.ready_at === 0" class="text-amber-600 dark:text-amber-400"> · 回填中</span></span>
          </li>
        </ul>
      </div>
    </template>
  </section>
</template>
