<script setup lang="ts">
// 全局搜索（#266）：文档、任务、确认项、会话、用户追加、群消息一起搜。Ctrl / ⌘ + K 或侧栏的放大镜打开。
// 状态在 stores/globalSearch.ts，纯逻辑（高亮、落点、范围）在 lib/searchUi.ts；这里只管界面与键盘。
// 可选的语义检索（总开关打开且可用时）在词法结果之后多出一组「意思相近」，键盘与回车把两组当作一个连续的列表。
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { CornerDownLeft, Loader2, Search, SearchX, Sparkles } from 'lucide-vue-next'
import Dialog from '../ui/dialog/Dialog.vue'
import DialogContent from '../ui/dialog/DialogContent.vue'
import DialogDescription from '../ui/dialog/DialogDescription.vue'
import DialogTitle from '../ui/dialog/DialogTitle.vue'
import Button from '../ui/button/Button.vue'
import Input from '../ui/input/Input.vue'
import Switch from '../ui/switch/Switch.vue'
import { useGlobalSearchStore } from '../../stores/globalSearch'
import { openDoc } from '../../lib/docNavClient'
import { settleDialogHistory } from '../../composables/useDialogBackGesture'
import type { SearchHit, SearchKind } from '../../api/search'
import {
  SEARCH_KIND_HINT,
  SEARCH_KIND_LABEL,
  SEARCH_KIND_ORDER,
  SEARCH_KIND_TONE,
  buildProgressText,
  hitHeadline,
  hitMeta,
  searchHitTarget,
  searchTime,
  splitHighlight,
  unavailableText,
  type SearchScopeMode,
} from '../../lib/searchUi'

const store = useGlobalSearchStore()
const router = useRouter()

const inputRef = ref<InstanceType<typeof Input> | null>(null)
const listRef = ref<HTMLElement | null>(null)
const active = ref(0)

const SCOPE_LABEL: Record<SearchScopeMode, string> = { all: '全部', project: '当前项目', workflow: '当前会话' }
const SCOPE_HINT: Record<SearchScopeMode, string> = {
  all: '搜索全部内容',
  project: '只搜当前项目：它的文档、任务、成员会话与项目群',
  workflow: '只搜当前会话',
}

// ---- 输入：连着敲字时稍等一下再发请求 ----
const DEBOUNCE_MS = 220
let timer: ReturnType<typeof setTimeout> | null = null
function clearTimer() {
  if (timer) {
    clearTimeout(timer)
    timer = null
  }
}
function onInput(v: string | number) {
  store.setQuery(String(v))
  clearTimer()
  if (!store.hasQuery) {
    void store.run() // 清空：立刻回到初始状态，不用等
    return
  }
  timer = setTimeout(() => {
    timer = null
    void store.run()
  }, DEBOUNCE_MS)
}
onBeforeUnmount(clearTimer)

function focusInput(select = false) {
  const el = inputRef.value?.$el as HTMLInputElement | undefined
  if (!el) return
  el.focus({ preventScroll: true })
  if (select) el.select()
}

function onOpenAutoFocus(e: Event) {
  e.preventDefault()
  void nextTick(() => focusInput(true))
}

watch(
  () => store.isOpen,
  open => {
    if (!open) {
      clearTimer()
      return
    }
    active.value = 0
    // 关掉又打开：检索词还在、结果也还在就接着看；检索词在而结果没有（例如上次被打断）就补搜一次
    if (store.hasQuery && !store.searched && !store.loading && !store.unavailable) void store.run()
  },
  { immediate: true }
)

// 词法加载下一页时，新行插在「意思相近」那一组的上面：原来停在语义组里的选中项要跟着往后挪，仍然指着同一条。
// （必须放在下面 resultsVersion 的监听之前：换一批新结果时它会把选中项重置到第一条，要让重置最后生效。）
watch(
  () => store.hits.length,
  (n, o) => {
    if (n > o && o > 0 && active.value >= o) active.value += n - o
  }
)

watch(
  () => store.resultsVersion,
  () => {
    active.value = 0
    if (listRef.value) listRef.value.scrollTop = 0
  }
)

// ---- 键盘 ----
function optionId(i: number) {
  return `global-search-option-${i}`
}

function move(delta: number) {
  const n = store.navHits.length
  if (n === 0) return
  const next = Math.min(Math.max(active.value + delta, 0), n - 1)
  // 已经在最后一条还往下：自动加载下一页
  if (delta > 0 && active.value === n - 1 && store.nextCursor) void store.loadMore()
  active.value = next
}

watch(active, async i => {
  await nextTick()
  document.getElementById(optionId(i))?.scrollIntoView({ block: 'nearest' })
})

function onKeydown(e: KeyboardEvent) {
  if (e.isComposing || e.keyCode === 229) return // 输入法组字中：方向键与回车归输入法
  switch (e.key) {
    case 'ArrowDown':
      e.preventDefault()
      move(1)
      break
    case 'ArrowUp':
      e.preventDefault()
      move(-1)
      break
    case 'PageDown':
      e.preventDefault()
      move(5)
      break
    case 'PageUp':
      e.preventDefault()
      move(-5)
      break
    case 'Enter': {
      const hit = store.navHits[active.value]
      if (hit) {
        e.preventDefault()
        void openHit(hit)
      }
      break
    }
  }
}

// ---- 打开命中 ----
async function openHit(hit: SearchHit) {
  const target = searchHitTarget(hit)
  if (target.type === 'none') return
  store.close()
  // 对话框打开时在浏览器历史里压过一条哨兵记录，关闭时 history.back() 异步弹掉它：
  // 不等它走完就跳转，随后到来的回退会把刚进入的页面又退回原处。
  await nextTick()
  await settleDialogHistory()
  if (target.type === 'doc') {
    await openDoc(router, { workflowId: target.workflowId, path: target.path, projectId: target.projectId })
  } else {
    await router.push(target.href)
  }
}

function onOpenChange(v: boolean) {
  if (v) store.open(store.context)
  else store.close()
}

// ---- 展示 ----
function parts(text: string | undefined) {
  return splitHighlight(text ?? '', store.terms)
}

const progressText = computed(() => buildProgressText(store.status?.kinds))

const indexSummary = computed(() => {
  const st = store.status
  if (!st) return ''
  if (!st.enabled) return st.reason === 'env_off' ? '索引被环境变量关闭' : '索引已关闭'
  if (!st.available) return '索引不可用'
  if (st.building || st.rebuilding) return progressText.value ? `索引建立中 · ${progressText.value}` : '索引建立中'
  const total = st.kinds.reduce((sum, k) => sum + k.indexed, 0)
  return `索引就绪 · ${total.toLocaleString('zh-CN')} 条`
})

/** 页脚里语义检索那一句：在排队 / 在途时写「检索中」，有结果时写覆盖率，不能用时说明原因；总开关关着时没有。 */
const semanticLine = computed(() => {
  if (store.semanticPending) return { text: '语义 · 检索中…', title: '正在按意思检索，词法结果不受影响。', tone: 'muted' as const }
  return store.semanticFooter
})

/** 页脚的索引开关：环境变量强制关闭 / 不支持时不可点。 */
const switchDisabled = computed(() => {
  const st = store.status
  return store.enabling || !st || st.reason === 'env_off' || st.reason === 'unsupported'
})

const unavailableInfo = computed(() => (store.unavailable ? unavailableText(store.unavailable.reason, store.unavailable.detail) : null))

function kindPressed(k: SearchKind) {
  return store.kinds.includes(k)
}

const chipBase = 'h-6 px-2 rounded-xs border text-[11px] font-mono transition-colors cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring'
const chipOn = 'bg-primary/10 text-primary border-primary/30'
const chipOff = 'border-border/70 text-muted-foreground hover:text-foreground hover:bg-accent/50'
</script>

<template>
  <Dialog :open="store.isOpen" @update:open="onOpenChange">
    <DialogContent
      :show-close="true"
      data-testid="global-search-dialog"
      class="sm:max-w-2xl w-[96vw] h-[min(40rem,84vh)] flex flex-col p-0 gap-0 overflow-hidden rounded-md border-border/80 bg-card shadow-2xl"
      @open-auto-focus="onOpenAutoFocus"
    >
      <DialogTitle class="sr-only">全局搜索</DialogTitle>
      <DialogDescription class="sr-only">在文档、任务、确认项、会话、用户追加与群消息里搜索；上下键选择，回车打开。</DialogDescription>

      <!-- 检索条件 -->
      <div class="shrink-0 border-b border-border/60 px-4 pt-3 pb-2 pr-12 space-y-2">
        <div class="relative">
          <Search class="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            ref="inputRef"
            :model-value="store.query"
            data-testid="global-search-input"
            class="h-9 pl-8 text-sm"
            placeholder="搜索文档、任务、确认项、会话、追加、群消息…"
            role="combobox"
            aria-label="搜索关键词"
            aria-expanded="true"
            aria-controls="global-search-listbox"
            :aria-activedescendant="store.navHits.length ? optionId(active) : undefined"
            autocomplete="off"
            spellcheck="false"
            @update:model-value="onInput"
            @keydown="onKeydown"
          />
        </div>

        <div class="flex flex-wrap items-center gap-1.5" role="group" aria-label="内容类型">
          <button
            type="button"
            data-testid="global-search-kind-all"
            :aria-pressed="store.kinds.length === 0"
            :class="[chipBase, store.kinds.length === 0 ? chipOn : chipOff]"
            @mousedown.prevent
            @click="store.clearKindFilter()"
          >
            全部
          </button>
          <button
            v-for="k in SEARCH_KIND_ORDER"
            :key="k"
            type="button"
            :data-testid="`global-search-kind-${k}`"
            :aria-pressed="kindPressed(k)"
            :title="SEARCH_KIND_HINT[k]"
            :class="[chipBase, kindPressed(k) ? chipOn : chipOff]"
            @mousedown.prevent
            @click="store.toggleKindFilter(k)"
          >
            {{ SEARCH_KIND_LABEL[k] }}
          </button>
        </div>

        <div class="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-[11px] text-muted-foreground">
          <div v-if="store.scopes.length > 1" class="flex items-center gap-1.5" role="radiogroup" aria-label="搜索范围">
            <span>范围</span>
            <button
              v-for="m in store.scopes"
              :key="m"
              type="button"
              role="radio"
              :data-testid="`global-search-scope-${m}`"
              :aria-checked="store.scopeMode === m"
              :title="SCOPE_HINT[m]"
              :class="[chipBase, store.scopeMode === m ? chipOn : chipOff]"
              @mousedown.prevent
              @click="store.setScope(m)"
            >
              {{ SCOPE_LABEL[m] }}
            </button>
          </div>
          <label class="flex cursor-pointer items-center gap-1.5" @mousedown.prevent>
            <Switch
              :checked="store.includeArchived"
              data-testid="global-search-archived"
              aria-label="含已归档的内容"
              @update:checked="(v: boolean) => store.setIncludeArchived(v)"
            />
            含已归档
          </label>
        </div>
      </div>

      <!-- 结果区 -->
      <div ref="listRef" id="global-search-listbox" class="min-h-0 flex-1 overflow-y-auto" role="listbox" aria-label="搜索结果" data-testid="global-search-results">
        <!-- 全文索引不可用 -->
        <div v-if="unavailableInfo" class="flex h-full flex-col items-center justify-center gap-2 px-6 text-center" data-testid="global-search-unavailable" :data-reason="store.unavailable?.reason">
          <SearchX class="h-6 w-6 text-muted-foreground" />
          <p class="text-sm font-medium">{{ unavailableInfo.title }}</p>
          <p class="max-w-md text-xs text-muted-foreground">{{ unavailableInfo.hint }}</p>
          <Button v-if="unavailableInfo.canEnable" size="sm" class="mt-1" :disabled="store.enabling" data-testid="global-search-enable" @click="store.setIndexEnabled(true)">
            <Loader2 v-if="store.enabling" class="mr-1 h-3.5 w-3.5 animate-spin" />
            开启全文索引
          </Button>
        </div>

        <!-- 请求失败 -->
        <div v-else-if="store.error && store.hits.length === 0" class="flex h-full flex-col items-center justify-center gap-2 px-6 text-center" data-testid="global-search-error">
          <p class="text-sm font-medium">搜索没成功</p>
          <p class="max-w-md text-xs text-muted-foreground">{{ store.error }}</p>
          <Button size="sm" variant="outline" @click="store.run()">重试</Button>
        </div>

        <!-- 还没输入 -->
        <div v-else-if="!store.hasQuery" class="flex h-full flex-col items-center justify-center gap-1.5 px-6 text-center text-xs text-muted-foreground" data-testid="global-search-hint">
          <Search class="h-6 w-6" />
          <p class="text-sm text-foreground">输入关键词开始搜索</p>
          <p>多个词用空格隔开，表示都要包含；中文至少两个字。</p>
          <p class="inline-flex items-center gap-1">
            <kbd class="rounded-xs border border-border/70 px-1 font-mono">↑</kbd>
            <kbd class="rounded-xs border border-border/70 px-1 font-mono">↓</kbd>
            选择
            <kbd class="ml-2 inline-flex items-center rounded-xs border border-border/70 px-1 font-mono"><CornerDownLeft class="h-3 w-3" /></kbd>
            打开
          </p>
        </div>

        <!-- 只剩单个汉字：没法检索 -->
        <div v-else-if="store.tooShort" class="flex h-full flex-col items-center justify-center gap-1.5 px-6 text-center text-xs text-muted-foreground" data-testid="global-search-too-short">
          <p class="text-sm text-foreground">再多输入一个字</p>
          <p>单个汉字没法检索，请至少输入两个字，或改用英文词、数字。</p>
        </div>

        <!-- 第一页还在加载 -->
        <div v-else-if="store.loading && store.hits.length === 0" class="flex h-full items-center justify-center gap-2 text-xs text-muted-foreground" data-testid="global-search-loading">
          <Loader2 class="h-4 w-4 animate-spin" />
          搜索中…
        </div>

        <!-- 没有命中 -->
        <div v-else-if="store.searched && store.hits.length === 0 && store.semanticVisibleHits.length === 0 && !store.semanticPending" class="flex h-full flex-col items-center justify-center gap-1.5 px-6 text-center text-xs text-muted-foreground" data-testid="global-search-empty">
          <SearchX class="h-6 w-6" />
          <p class="text-sm text-foreground">没有找到相关内容</p>
          <p v-if="store.building">索引还在建立，建好之前结果可能不完整。</p>
          <p v-else>换个说法、少写几个词，或放宽范围与类型；已归档的内容要打开「含已归档」。</p>
        </div>

        <!-- 结果 -->
        <template v-else>
          <div v-if="store.building" class="border-b border-border/50 bg-amber-500/10 px-4 py-1.5 text-[11px] text-amber-700 dark:text-amber-300" data-testid="global-search-building">
            索引正在建立，结果可能不完整<template v-if="progressText">（{{ progressText }}）</template>。
          </div>
          <button
            v-for="(h, i) in store.hits"
            :id="optionId(i)"
            :key="`${h.kind}:${h.ref}`"
            type="button"
            role="option"
            :aria-selected="i === active"
            data-testid="global-search-hit"
            :data-kind="h.kind"
            :data-ref="h.ref"
            :disabled="searchHitTarget(h).type === 'none'"
            class="block w-full cursor-pointer border-b border-border/40 px-4 py-2 text-left transition-colors focus-visible:outline-none disabled:cursor-default disabled:opacity-60"
            :class="i === active ? 'bg-accent/60' : 'hover:bg-accent/40'"
            @click="openHit(h)"
            @mousemove="active = i"
          >
            <div class="flex min-w-0 items-center gap-2">
              <span class="shrink-0 rounded-xs border px-1.5 py-px font-mono text-[10px]" :class="SEARCH_KIND_TONE[h.kind]">{{ SEARCH_KIND_LABEL[h.kind] }}</span>
              <span class="min-w-0 truncate text-sm font-medium">
                <template v-for="(p, pi) in parts(hitHeadline(h))" :key="pi">
                  <mark v-if="p.hit" class="rounded-xs bg-primary/20 px-0.5 text-foreground">{{ p.text }}</mark>
                  <template v-else>{{ p.text }}</template>
                </template>
              </span>
              <span v-if="hitMeta(h).length" class="min-w-0 truncate text-[11px] text-muted-foreground">{{ hitMeta(h).join(' · ') }}</span>
              <span class="ml-auto shrink-0 pl-2 text-[11px] text-muted-foreground" :title="h.updated_at">{{ searchTime(h.updated_at) }}</span>
            </div>
            <p v-if="h.snippet" class="mt-0.5 line-clamp-2 break-words text-xs text-muted-foreground">
              <template v-for="(p, pi) in parts(h.snippet)" :key="pi">
                <mark v-if="p.hit" class="rounded-xs bg-primary/20 px-0.5 text-foreground">{{ p.text }}</mark>
                <template v-else>{{ p.text }}</template>
              </template>
            </p>
          </button>

          <!-- 意思相近（语义检索，可选）：词法没有命中时放在最前；与词法重复的只留词法那条 -->
          <div v-if="store.semanticVisibleHits.length > 0 || (store.semanticPending && store.hits.length === 0)" role="group" aria-label="意思相近" data-testid="global-search-semantic-group">
            <div class="flex min-w-0 items-center gap-1.5 border-b border-border/40 bg-muted/30 px-4 py-1 text-[11px] text-muted-foreground" data-testid="global-search-semantic-header">
              <Sparkles class="h-3 w-3 shrink-0 text-primary" />
              <span class="shrink-0 font-medium text-foreground">意思相近</span>
              <span class="truncate">{{ store.hits.length === 0 ? '没有字面匹配，以下是意思相近的内容' : '措辞不同、意思接近的内容' }}</span>
            </div>
            <div v-if="store.semanticVisibleHits.length === 0" class="flex items-center gap-2 px-4 py-3 text-xs text-muted-foreground" data-testid="global-search-semantic-pending">
              <Loader2 class="h-3.5 w-3.5 animate-spin" />
              语义检索中…
            </div>
            <button
              v-for="(h, j) in store.semanticVisibleHits"
              :id="optionId(store.hits.length + j)"
              :key="`${h.kind}:${h.ref}`"
              type="button"
              role="option"
              :aria-selected="store.hits.length + j === active"
              data-testid="global-search-semantic-hit"
              :data-kind="h.kind"
              :data-ref="h.ref"
              :data-score="h.score.toFixed(3)"
              :title="`相似度 ${h.score.toFixed(2)}`"
              :disabled="searchHitTarget(h).type === 'none'"
              class="block w-full cursor-pointer border-b border-border/40 px-4 py-2 text-left transition-colors focus-visible:outline-none disabled:cursor-default disabled:opacity-60"
              :class="store.hits.length + j === active ? 'bg-accent/60' : 'hover:bg-accent/40'"
              @click="openHit(h)"
              @mousemove="active = store.hits.length + j"
            >
              <div class="flex min-w-0 items-center gap-2">
                <span class="shrink-0 rounded-xs border px-1.5 py-px font-mono text-[10px]" :class="SEARCH_KIND_TONE[h.kind]">{{ SEARCH_KIND_LABEL[h.kind] }}</span>
                <span class="min-w-0 truncate text-sm font-medium">{{ hitHeadline(h) }}</span>
                <span v-if="hitMeta(h).length" class="min-w-0 truncate text-[11px] text-muted-foreground">{{ hitMeta(h).join(' · ') }}</span>
                <span class="ml-auto shrink-0 pl-2 text-[11px] text-muted-foreground" :title="h.updated_at">{{ searchTime(h.updated_at) }}</span>
              </div>
              <p v-if="h.snippet" class="mt-0.5 line-clamp-2 break-words text-xs text-muted-foreground">{{ h.snippet }}</p>
            </button>
          </div>

          <div class="flex flex-col items-center gap-1 px-4 py-3 text-[11px] text-muted-foreground" data-testid="global-search-footer">
            <p v-if="store.truncated" class="text-center" data-testid="global-search-truncated">
              这一段内容太多，没有扫完；点「继续找」往后搜，或换更具体的词、缩小范围。
            </p>
            <Button v-if="store.nextCursor" size="sm" variant="outline" class="h-7" :disabled="store.loadingMore" data-testid="global-search-more" @click="store.loadMore()">
              <Loader2 v-if="store.loadingMore" class="mr-1 h-3.5 w-3.5 animate-spin" />
              {{ store.truncated ? '继续找' : '加载更多' }}
            </Button>
            <p v-else-if="store.hits.length > 0" data-testid="global-search-end">已显示全部 {{ store.hits.length }} 条</p>
            <p v-if="store.error" class="text-destructive" data-testid="global-search-error-inline">{{ store.error }}</p>
          </div>
        </template>
      </div>

      <!-- 页脚：索引状态与开关 -->
      <div class="flex h-8 shrink-0 items-center justify-between gap-3 border-t border-border/60 bg-card/60 px-4 text-[11px] text-muted-foreground">
        <span class="hidden sm:inline">↑↓ 选择 · Enter 打开 · Esc 关闭</span>
        <span class="flex min-w-0 items-center gap-2 sm:ml-auto">
          <span
            v-if="semanticLine"
            class="truncate"
            :class="semanticLine.tone === 'warn' ? 'text-amber-600 dark:text-amber-400' : ''"
            :title="semanticLine.title"
            data-testid="global-search-semantic-status"
            :data-tone="semanticLine.tone"
          >{{ semanticLine.text }}</span>
          <span class="truncate" data-testid="global-search-status">{{ indexSummary }}</span>
          <label v-if="store.status" class="flex shrink-0 cursor-pointer items-center gap-1" :class="switchDisabled ? 'cursor-not-allowed opacity-60' : ''" @mousedown.prevent title="全文索引：关闭后停止在后台维护索引，搜索不可用；再打开会自动补齐">
            全文索引
            <Switch
              :checked="store.status.enabled"
              :disabled="switchDisabled"
              data-testid="global-search-index-switch"
              aria-label="全文索引开关"
              @update:checked="(v: boolean) => store.setIndexEnabled(v)"
            />
          </label>
        </span>
      </div>
    </DialogContent>
  </Dialog>
</template>
