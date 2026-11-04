// 全局搜索（#266）的状态：对话框开关、检索条件、结果与加载状态。
// 请求一律带「请求序号」：连着敲字时只认最后一次发出的请求，较早的响应回来也会被丢弃（并且已发出的请求会被取消）。
//
// 语义检索（2b，可选）：词法结果先出、不等语义；语义查询另起一路（更长的防抖、检索词至少 4 个字符、总开关打开且可用时才发），
// 结果单独成一组「意思相近」放在词法结果之后，与词法重复的只留词法那条，不做分数融合。语义那一路失败或不可用，词法结果丝毫不受影响。
import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { searchApi, SearchUnavailableError, type SearchHit, type SearchIndexStatus, type SearchKind } from '../api/search'
import { searchSemanticApi, type SemanticHit, type SemanticQueryResult, type SemanticStatus } from '../api/searchSemantic'
import {
  SEMANTIC_DEBOUNCE_MS,
  SEMANTIC_LIMIT,
  dedupeAgainst,
  footerFromResult,
  footerFromStatus,
  semanticQueryKey,
  semanticUsable,
  shouldQuerySemantic,
  type SemanticFooter
} from '../lib/searchSemanticQuery'
import {
  availableScopes,
  scopeParams,
  searchErrorText,
  searchScopeKey,
  isAbortError,
  toggleKind,
  type SearchContext,
  type SearchScopeMode,
} from '../lib/searchUi'

/** 每页条数。 */
export const SEARCH_PAGE_SIZE = 20

const EMPTY_CONTEXT: SearchContext = { projectId: 0, workflowId: '' }

export const useGlobalSearchStore = defineStore('globalSearch', () => {
  // ---- 对话框与检索条件 ----
  const isOpen = ref(false)
  const query = ref('')
  const kinds = ref<SearchKind[]>([])
  const scopeMode = ref<SearchScopeMode>('all')
  const includeArchived = ref(false)
  /** 打开对话框时页面所在的项目 / 会话：决定能选哪些范围。 */
  const context = ref<SearchContext>({ ...EMPTY_CONTEXT })

  // ---- 结果 ----
  const hits = ref<SearchHit[]>([])
  const terms = ref<string[]>([])
  const nextCursor = ref('')
  const truncated = ref(false)
  const building = ref(false)
  const tooShort = ref(false)
  /** 当前这组条件已经完整执行过一次（没有命中也算）：用来区分「还没搜」和「没有结果」。 */
  const searched = ref(false)
  /** 每换一批新的第一页结果加一（追加下一页不算）：列表据此回到顶部、选中第一条。 */
  const resultsVersion = ref(0)

  const loading = ref(false)
  const loadingMore = ref(false)
  const error = ref('')
  const unavailable = ref<SearchUnavailableError | null>(null)
  const status = ref<SearchIndexStatus | null>(null)
  const enabling = ref(false)

  let seq = 0
  let controller: AbortController | null = null
  /** 当前这批结果是按哪个范围搜出来的（见 searchScopeKey）；对话框在别的页面重新打开时据此决定要不要重搜。 */
  let resultScope = ''

  // ---- 语义检索（可选）----
  /** 打开对话框时探测的状态：决定要不要发语义查询、页脚要不要说一声。 */
  const semanticStatus = ref<SemanticStatus | null>(null)
  const semanticHits = ref<SemanticHit[]>([])
  const semanticResult = ref<Pick<SemanticQueryResult, 'state' | 'reason' | 'covered' | 'total'> | null>(null)
  /** 语义查询在排队（防抖）或在途：结果区据此不急着宣布「没有找到」。 */
  const semanticPending = ref(false)
  let semanticSeq = 0
  let semanticController: AbortController | null = null
  let semanticTimer: ReturnType<typeof setTimeout> | null = null
  /** 当前 semanticHits / semanticResult 是按哪组条件查出来的（见 semanticQueryKey）。 */
  let semanticKey = ''

  const scopes = computed(() => availableScopes(context.value))
  const hasQuery = computed(() => query.value.trim().length > 0)

  /** 语义命中去掉与词法重复的；词法加载下一页后会自动重新去重。 */
  const semanticVisibleHits = computed<SemanticHit[]>(() => dedupeAgainst(hits.value, semanticHits.value))
  /** 键盘导航与回车打开用的完整列表：词法命中在前，语义命中在后。 */
  const navHits = computed<SearchHit[]>(() => [...hits.value, ...semanticVisibleHits.value])
  const semanticActive = computed(() => semanticUsable(semanticStatus.value))
  const semanticFooter = computed<SemanticFooter | null>(() => (semanticResult.value ? footerFromResult(semanticResult.value) : footerFromStatus(semanticStatus.value)))

  function cancelInflight() {
    seq++
    controller?.abort()
    controller = null
    loading.value = false
    loadingMore.value = false
  }

  function clearResults() {
    hits.value = []
    terms.value = []
    nextCursor.value = ''
    truncated.value = false
    building.value = false
    tooShort.value = false
    searched.value = false
    error.value = ''
  }

  // ---- 语义这一路 ----
  function currentSemanticKey(): string {
    return semanticQueryKey(query.value, kinds.value, searchScopeKey(scopeMode.value, context.value))
  }

  function clearSemanticTimer() {
    if (semanticTimer) {
      clearTimeout(semanticTimer)
      semanticTimer = null
    }
  }

  /** 清空语义这一组并取消排队 / 在途的请求（检索词被清空、状态变为不可用、换了范围）。 */
  function resetSemantic() {
    clearSemanticTimer()
    semanticSeq++
    semanticController?.abort()
    semanticController = null
    semanticHits.value = []
    semanticResult.value = null
    semanticKey = ''
    semanticPending.value = false
  }

  /** 只停止排队与在途的请求，已经得到的结果保留（关闭对话框时用）。 */
  function cancelSemantic() {
    clearSemanticTimer()
    semanticSeq++
    semanticController?.abort()
    semanticController = null
    semanticPending.value = false
  }

  async function fetchSemantic(): Promise<void> {
    const q = query.value.trim()
    const key = currentSemanticKey()
    const my = ++semanticSeq
    semanticController?.abort()
    semanticController = new AbortController()
    const signal = semanticController.signal
    semanticPending.value = true
    try {
      const res = await searchSemanticApi.query({ q, kinds: kinds.value, ...scopeParams(scopeMode.value, context.value), limit: SEMANTIC_LIMIT }, signal)
      if (my !== semanticSeq) return
      semanticHits.value = res.hits
      semanticResult.value = { state: res.state, reason: res.reason ?? '', covered: res.covered, total: res.total }
      semanticKey = key
    } catch (e) {
      if (my !== semanticSeq || isAbortError(e)) return
      semanticHits.value = []
      semanticResult.value = { state: 'degraded', reason: searchErrorText(e), covered: 0, total: 0 }
      semanticKey = '' // 失败的不算「已查过」：条件变化或再次打开时重新查
    } finally {
      if (my === semanticSeq) semanticPending.value = false
    }
  }

  /**
   * 安排一次语义查询（防抖 delay 毫秒）。不满足条件（没打开 / 不可用 / 检索词太短 / 词法索引不可用）就清空这一组；
   * 条件没变且结果还算数就什么也不做；条件变了先收起旧结果，免得和新的检索词 / 范围对不上。
   */
  function scheduleSemantic(delay: number = SEMANTIC_DEBOUNCE_MS): void {
    clearSemanticTimer()
    if (unavailable.value || !shouldQuerySemantic(query.value, semanticStatus.value)) {
      resetSemantic()
      return
    }
    if (semanticResult.value && semanticKey === currentSemanticKey()) {
      semanticPending.value = false
      return
    }
    semanticSeq++
    semanticController?.abort()
    semanticController = null
    semanticHits.value = []
    semanticResult.value = null
    semanticKey = ''
    semanticPending.value = true
    semanticTimer = setTimeout(() => {
      semanticTimer = null
      void fetchSemantic()
    }, delay)
  }

  /** 对话框重新打开 / 状态刚读到：当前条件还没有可用的语义结果就补查一次。 */
  function ensureSemantic(): void {
    if (!isOpen.value || unavailable.value) return
    if (!shouldQuerySemantic(query.value, semanticStatus.value)) return
    if (semanticResult.value && semanticKey === currentSemanticKey()) return
    scheduleSemantic(0)
  }

  async function refreshSemanticStatus(): Promise<void> {
    try {
      semanticStatus.value = await searchSemanticApi.status(false)
    } catch {
      semanticStatus.value = null // 读不到就当没开：语义是补充，不能拖累搜索
    }
    if (!isOpen.value) return
    if (!shouldQuerySemantic(query.value, semanticStatus.value)) {
      // 没开 / 不可用了（例如在设置里刚关掉）：把留着的旧结果收掉
      if (semanticHits.value.length > 0 || semanticResult.value || semanticPending.value) resetSemantic()
      return
    }
    ensureSemantic()
  }

  async function fetchPage(cursor: string, append: boolean): Promise<void> {
    const q = query.value.trim()
    const scopeKey = searchScopeKey(scopeMode.value, context.value)
    const my = ++seq
    controller?.abort()
    controller = new AbortController()
    const signal = controller.signal
    if (append) {
      loadingMore.value = true
    } else {
      loading.value = true
      error.value = ''
    }
    try {
      const res = await searchApi.search(
        {
          q,
          kinds: kinds.value,
          ...scopeParams(scopeMode.value, context.value),
          include_archived: includeArchived.value,
          limit: SEARCH_PAGE_SIZE,
          cursor,
        },
        signal
      )
      if (my !== seq) return
      unavailable.value = null
      hits.value = append ? [...hits.value, ...res.hits] : res.hits
      terms.value = res.terms ?? []
      nextCursor.value = res.next_cursor ?? ''
      truncated.value = !!res.truncated
      building.value = !!res.building
      tooShort.value = !!res.too_short
      searched.value = true
      if (!append) {
        resultScope = scopeKey
        resultsVersion.value++
      }
    } catch (e) {
      if (my !== seq || isAbortError(e)) return
      if (e instanceof SearchUnavailableError) {
        unavailable.value = e
        clearResults()
        resetSemantic()
      } else {
        error.value = searchErrorText(e)
      }
    } finally {
      if (my === seq) {
        loading.value = false
        loadingMore.value = false
      }
    }
  }

  /** 按当前条件重新搜（回到第一页）。检索词为空时清空结果、不发请求。 */
  async function run(): Promise<void> {
    if (!hasQuery.value) {
      cancelInflight()
      clearResults()
      resetSemantic()
      return
    }
    await fetchPage('', false)
  }

  /** 加载下一页（没有更多或正在加载时什么也不做）。 */
  async function loadMore(): Promise<void> {
    if (!nextCursor.value || loading.value || loadingMore.value) return
    await fetchPage(nextCursor.value, true)
  }

  async function refreshStatus(): Promise<void> {
    try {
      status.value = await searchApi.status()
    } catch {
      // 状态只用来展示回填进度，取不到不影响搜索
    }
  }

  function open(ctx: SearchContext = EMPTY_CONTEXT): void {
    context.value = { ...ctx }
    // 上次选的范围在这个页面里没有（例如上次在项目页、这次在首页）：回到「全部」
    if (!availableScopes(ctx).includes(scopeMode.value)) scopeMode.value = 'all'
    // 在别的项目 / 会话的页面重新打开：留着的结果是按另一个范围搜出来的，不能当作这里的结果接着看。
    // 清掉之后由对话框发现「有检索词、没结果」，补搜一次（见 GlobalSearchDialog 的 isOpen 监听）。
    if (searched.value && resultScope !== searchScopeKey(scopeMode.value, context.value)) {
      cancelInflight()
      clearResults()
      resetSemantic()
    }
    isOpen.value = true
    void refreshStatus()
    void refreshSemanticStatus()
    // 其余情况（对话框只是关了又开，页面没换）：条件没变就直接接着看，不重搜
  }

  function close(): void {
    isOpen.value = false
    cancelInflight()
    cancelSemantic()
  }

  function toggle(ctx: SearchContext = EMPTY_CONTEXT): void {
    if (isOpen.value) close()
    else open(ctx)
  }

  function setQuery(q: string): void {
    query.value = q
    scheduleSemantic() // 语义这一路有自己的（更长的）防抖，不等词法那一路
  }

  function toggleKindFilter(kind: SearchKind): void {
    kinds.value = toggleKind(kinds.value, kind)
    void run()
    scheduleSemantic()
  }

  function clearKindFilter(): void {
    if (kinds.value.length === 0) return
    kinds.value = []
    void run()
    scheduleSemantic()
  }

  function setScope(mode: SearchScopeMode): void {
    if (!scopes.value.includes(mode) || scopeMode.value === mode) return
    scopeMode.value = mode
    void run()
    scheduleSemantic()
  }

  function setIncludeArchived(v: boolean): void {
    if (includeArchived.value === v) return
    includeArchived.value = v
    void run()
  }

  /**
   * 打开 / 关闭全文索引。打开成功后立即重搜；环境变量强制关闭等原因打不开，原因留在 unavailable 里。
   * 关闭只是停止维护与使用索引（数据保留，再打开时补齐）。
   */
  async function setIndexEnabled(enabled: boolean): Promise<void> {
    if (enabling.value) return
    enabling.value = true
    try {
      status.value = await searchApi.setIndexEnabled(enabled)
      unavailable.value = null
      await run()
    } catch (e) {
      if (e instanceof SearchUnavailableError) unavailable.value = e
      else error.value = searchErrorText(e)
    } finally {
      enabling.value = false
    }
  }

  return {
    isOpen,
    query,
    kinds,
    scopeMode,
    includeArchived,
    context,
    hits,
    terms,
    nextCursor,
    truncated,
    building,
    tooShort,
    searched,
    resultsVersion,
    loading,
    loadingMore,
    error,
    unavailable,
    status,
    enabling,
    scopes,
    hasQuery,
    semanticStatus,
    semanticPending,
    semanticActive,
    semanticFooter,
    semanticVisibleHits,
    navHits,
    run,
    loadMore,
    refreshStatus,
    ensureSemantic,
    open,
    close,
    toggle,
    setQuery,
    toggleKindFilter,
    clearKindFilter,
    setScope,
    setIncludeArchived,
    setIndexEnabled,
  }
})
