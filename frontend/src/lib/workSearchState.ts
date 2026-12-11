// 任务页服务端检索（#279）的状态机：检索条件、一页页取回的命中、各状态的命中数与加载 / 失败状态。
// 放在 lib 里、「怎么取」由调用方注入，是为了不依赖 Pinia / axios 就能用可控的假请求测请求序号、取消、静默刷新这些时序逻辑；
// Pinia 仓库（stores/workSearch.ts）只是把它接上真实的 REST。
//
// 条件里的检索词、项目（工作流）、类型都来自任务页自己的筛选状态（useWorkItemStore.filter），由 WorkPage 在它们变化时调用 sync；
// 状态按钮（全部 / 只看某几个）是检索视图自己的选择，不动列表页记在本机的状态筛选。
// 请求一律带「请求序号」：连着敲字、换条件时只认最后一次发出的请求，较早的响应回来也会被丢弃（并且已发出的请求会被取消）。
import { computed, ref } from 'vue'
import { isAbortError, searchErrorText } from './searchUi'
import type { WorkState } from './workItems'
import {
  WORK_SEARCH_MAX_PAGE,
  WORK_SEARCH_PAGE_SIZE,
  emptyStateCounts,
  isWorkSearchQuery,
  mergeHits,
  toggleWorkState,
  type WorkSearchHit,
  type WorkSearchInfo,
  type WorkSearchResult,
  type WorkSearchRequest,
} from './workSearch'

export interface WorkSearchCondition {
  workflowId: string
  query: string
  kind: string
}

/** 怎么取一页检索结果：真实环境是 workItemsApi.search，测试里是可控的假实现。 */
export type WorkSearchFetcher = (req: WorkSearchRequest, signal: AbortSignal) => Promise<WorkSearchResult>

export function createWorkSearchState(fetcher: WorkSearchFetcher) {
  // ---- 条件 ----
  const workflowId = ref('')
  /** 正在搜的检索词（已去掉首尾空白）；空串 = 没在搜索，页面显示普通的任务清单。 */
  const query = ref('')
  const kind = ref('')
  /** 状态按钮的选择：空 = 全部状态。 */
  const states = ref<WorkState[]>([])

  // ---- 结果 ----
  const hits = ref<WorkSearchHit[]>([])
  const total = ref(0)
  const scopeTotal = ref(0)
  const facets = ref<Record<WorkState, number>>(emptyStateCounts())
  const terms = ref<string[]>([])
  const info = ref<WorkSearchInfo>({ mode: 'index' })
  const nextOffset = ref<number | null>(null)
  /** 当前这组条件已经完整取回过第一页（没有命中也算）：区分「还没搜完」和「没有结果」。 */
  const searched = ref(false)
  /** 每换一批新的第一页结果加一（追加下一页、静默刷新不算）：页面据此把列表滚回顶部。 */
  const resultsVersion = ref(0)

  const loading = ref(false)
  const loadingMore = ref(false)
  /** 第一页取不回来的原因；此时没有任何可看的结果，页面退回「在已加载的任务里本地筛选」。 */
  const error = ref('')
  /** 加载下一页失败的原因：已有的结果保留，页面在列表底部给「重试」。 */
  const moreError = ref('')

  let seq = 0
  let controller: AbortController | null = null
  /** 请求在途期间服务端又有了变化：这次请求结束后补刷一次。 */
  let dirty = false

  const active = computed(() => query.value !== '')
  /** 检索失败、没有结果可看：页面退回本地筛选并提示。 */
  const degraded = computed(() => active.value && error.value !== '' && !searched.value)
  /** 状态 / 类型筛选正在把命中缩小。 */
  const narrowed = computed(() => states.value.length > 0 || kind.value !== '')
  const hasMore = computed(() => nextOffset.value !== null)

  function cancel() {
    seq++
    controller?.abort()
    controller = null
    loading.value = false
    loadingMore.value = false
  }

  function clearResults() {
    hits.value = []
    total.value = 0
    scopeTotal.value = 0
    facets.value = emptyStateCounts()
    terms.value = []
    info.value = { mode: 'index' }
    nextOffset.value = null
    searched.value = false
    error.value = ''
    moreError.value = ''
  }

  /** 回到「没有在搜索」：取消在途请求、清空结果，状态按钮的选择也回到「全部」。 */
  function reset() {
    cancel()
    clearResults()
    query.value = ''
    states.value = []
    dirty = false
  }

  function request(offset: number, limit: number, signal: AbortSignal): Promise<WorkSearchResult> {
    return fetcher(
      {
        workflow_id: workflowId.value,
        q: query.value,
        state: [...states.value], // 给调用方一份副本：它怎么处理都不会改到这里的响应式数组
        kind: kind.value ? [kind.value] : [],
        limit,
        offset,
      },
      signal
    )
  }

  function apply(res: WorkSearchResult, hitList: WorkSearchHit[]) {
    hits.value = hitList
    total.value = res.total
    scopeTotal.value = res.scope_total
    // 旧服务端的分面里没有「评审」（#325）：缺的状态按 0 补齐，状态芯片上的数字不会显示成 undefined
    facets.value = { ...emptyStateCounts(), ...res.facets.states }
    terms.value = res.terms
    info.value = res.search
    nextOffset.value = res.next_offset
    searched.value = true
    error.value = ''
  }

  function flushDirty() {
    if (!dirty) return
    dirty = false
    void refresh()
  }

  async function fetchPage(offset: number, append: boolean): Promise<void> {
    const my = ++seq
    controller?.abort()
    controller = new AbortController()
    const signal = controller.signal
    // 重试第一页时不清掉上一次的失败原因：页面在这期间继续显示「已退回本地筛选」，成功了再切到检索视图（apply 清掉原因），
    // 不会为一次重试在两种视图之间来回闪。
    if (append) {
      loadingMore.value = true
    } else {
      loading.value = true
      loadingMore.value = false // 换了条件：被它顶掉的「加载下一页」不该再显示加载中
    }
    try {
      const res = await request(offset, WORK_SEARCH_PAGE_SIZE, signal)
      if (my !== seq) return
      apply(res, append ? mergeHits(hits.value, res.hits) : res.hits)
      moreError.value = ''
      if (!append) resultsVersion.value++
    } catch (e) {
      if (my !== seq || isAbortError(e)) return
      if (append) {
        moreError.value = searchErrorText(e)
      } else {
        // 第一页失败：旧的结果对应的是别的条件，不能留着当作这次的结果
        clearResults()
        error.value = searchErrorText(e)
      }
    } finally {
      if (my === seq) {
        loading.value = false
        loadingMore.value = false
        flushDirty()
      }
    }
  }

  /** 按当前条件重新搜（回到第一页）。 */
  async function run(): Promise<void> {
    if (!active.value) {
      reset()
      return
    }
    await fetchPage(0, false)
  }

  /** 加载下一页（没有更多或正在加载时什么也不做）。 */
  async function loadMore(): Promise<void> {
    const off = nextOffset.value
    if (off === null || loading.value || loadingMore.value) return
    moreError.value = ''
    await fetchPage(off, true)
  }

  /**
   * 服务端的任务有了变化（智能体改了状态、有人新建 / 删除了任务、实时流重连）：静默重取已经加载的那么多条，
   * 不闪烁、不回到顶部；取不回来就保持现状（下一次变化再试）。检索视图没打开时什么也不做。
   */
  async function refresh(): Promise<void> {
    if (!active.value || degraded.value) return
    if (loading.value || loadingMore.value) {
      dirty = true
      return
    }
    const my = ++seq // 静默刷新也占一个序号：期间用户改了条件或翻了页，这次结果自动作废
    controller?.abort()
    controller = new AbortController()
    const signal = controller.signal
    const want = Math.max(hits.value.length, WORK_SEARCH_PAGE_SIZE)
    try {
      let merged: WorkSearchHit[] = []
      let last: WorkSearchResult | null = null
      let offset = 0
      while (offset < want) {
        const res = await request(offset, Math.min(WORK_SEARCH_MAX_PAGE, want - offset), signal)
        if (my !== seq) return
        last = res
        merged = mergeHits(merged, res.hits)
        if (res.next_offset === null || res.next_offset <= offset) break
        offset = res.next_offset
      }
      if (my !== seq || !last) return
      apply(last, merged)
    } catch {
      // 静默刷新失败不打扰：保留现有结果
    }
  }

  /**
   * 页面的筛选状态变了：检索词为空就回到普通清单；否则按新的条件重搜。
   * 换了项目：旧项目的结果与状态选择立刻作废（不留着让人看错板）。条件完全没变就什么也不做。
   */
  function sync(next: WorkSearchCondition): void {
    const q = next.query.trim()
    const wf = next.workflowId
    const k = next.kind
    if (!isWorkSearchQuery(q)) {
      workflowId.value = wf
      kind.value = k
      if (active.value || hits.value.length > 0 || loading.value) reset()
      return
    }
    if (wf !== workflowId.value) {
      cancel()
      clearResults()
      states.value = []
    }
    const same = wf === workflowId.value && q === query.value && k === kind.value
    workflowId.value = wf
    query.value = q
    kind.value = k
    if (same && (searched.value || loading.value)) return
    void run()
  }

  function toggleState(s: WorkState): void {
    states.value = toggleWorkState(states.value, s)
    void run()
  }

  function clearStates(): void {
    if (states.value.length === 0) return
    states.value = []
    void run()
  }

  return {
    workflowId,
    query,
    kind,
    states,
    hits,
    total,
    scopeTotal,
    facets,
    terms,
    info,
    nextOffset,
    searched,
    resultsVersion,
    loading,
    loadingMore,
    error,
    moreError,
    active,
    degraded,
    narrowed,
    hasMore,
    sync,
    run,
    loadMore,
    refresh,
    reset,
    toggleState,
    clearStates,
  }
}

export type WorkSearchState = ReturnType<typeof createWorkSearchState>
