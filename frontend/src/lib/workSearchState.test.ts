import { describe, test } from 'node:test'
import assert from 'node:assert/strict'
import type { WorkItem } from './workItems'
import { createWorkSearchState, type WorkSearchCondition, type WorkSearchFetcher } from './workSearchState'
import type { WorkSearchHit, WorkSearchRequest, WorkSearchResult } from './workSearch'

// ---------------------------------------------------------------------------
// 可控的假请求：每次调用都记下来，由测试决定什么时候、用什么结果收尾
// ---------------------------------------------------------------------------

interface Call {
  req: WorkSearchRequest
  signal: AbortSignal
  resolve: (r: WorkSearchResult) => void
  reject: (e: unknown) => void
}

/** honorAbort = true：被取消的请求像 axios 一样立刻以 AbortError 失败；false：忽略取消，用来单独检验「只认最后一次请求」的序号保护。 */
function makeFetcher(honorAbort = true) {
  const calls: Call[] = []
  const fetcher: WorkSearchFetcher = (req, signal) =>
    new Promise<WorkSearchResult>((resolve, reject) => {
      calls.push({ req, signal, resolve, reject })
      if (honorAbort) signal.addEventListener('abort', () => reject(Object.assign(new Error('aborted'), { name: 'AbortError' })))
    })
  return { fetcher, calls }
}

function flush(): Promise<void> {
  return new Promise(r => setImmediate(r))
}

function item(id: number): WorkItem {
  return { id } as WorkItem
}

function hit(id: number, extra: Partial<WorkSearchHit> = {}): WorkSearchHit {
  return { item: item(id), ...extra }
}

function ids(from: number, to: number): number[] {
  const out: number[] = []
  for (let i = from; i <= to; i++) out.push(i)
  return out
}

function res(idList: number[], o: Partial<WorkSearchResult> = {}): WorkSearchResult {
  return {
    hits: idList.map(id => hit(id)),
    total: idList.length,
    scope_total: 100,
    facets: { states: { todo: 1, user_review: 6, doing: 2, review: 3, done: 4, shelved: 5, abandoned: 0 } },
    terms: ['abc'],
    search: { mode: 'index' },
    next_offset: null,
    ...o,
  }
}

function cond(o: Partial<WorkSearchCondition> = {}): WorkSearchCondition {
  return { workflowId: 'wf-a', query: 'abc', kind: '', ...o }
}

function hitIds(s: ReturnType<typeof createWorkSearchState>): number[] {
  return s.hits.value.map(h => h.item.id)
}

/** 开始搜索并让第一页回来。 */
async function started(o: Partial<WorkSearchResult> = {}, idList = [1, 2, 3], honorAbort = true) {
  const f = makeFetcher(honorAbort)
  const s = createWorkSearchState(f.fetcher)
  s.sync(cond())
  f.calls[0].resolve(res(idList, o))
  await flush()
  return { s, calls: f.calls }
}

// ---------------------------------------------------------------------------

describe('sync：开始与结束搜索', () => {
  test('检索词是空白：什么都不发，也不算在搜索', () => {
    const { fetcher, calls } = makeFetcher()
    const s = createWorkSearchState(fetcher)
    s.sync(cond({ query: '   ' }))
    assert.equal(calls.length, 0)
    assert.equal(s.active.value, false)
    assert.equal(s.loading.value, false)
    assert.equal(s.searched.value, false)
  })

  test('有检索词：发出第一页（词去掉首尾空白，页大小 50，偏移 0，状态 / 类型不限）', () => {
    const { fetcher, calls } = makeFetcher()
    const s = createWorkSearchState(fetcher)
    s.sync(cond({ query: '  abc  ' }))
    assert.equal(calls.length, 1)
    assert.deepEqual(calls[0].req, { workflow_id: 'wf-a', q: 'abc', state: [], kind: [], limit: 50, offset: 0 })
    assert.equal(s.active.value, true)
    assert.equal(s.query.value, 'abc')
    assert.equal(s.loading.value, true)
    assert.equal(s.searched.value, false)
    assert.equal(s.loadingMore.value, false)
  })

  test('旧服务端的分面里没有「评审」（#325）：缺的状态补 0，芯片上的数字不会是 undefined', async () => {
    const legacy = { todo: 1, doing: 2, review: 3, done: 4, shelved: 5 } as WorkSearchResult['facets']['states']
    const { s } = await started({ facets: { states: legacy } })
    assert.deepEqual(s.facets.value, { todo: 1, user_review: 0, doing: 2, review: 3, done: 4, shelved: 5, abandoned: 0 })
  })

  test('第一页回来：命中、总数、分面、检索词、检索方式、下一页都存下来', async () => {
    const { fetcher, calls } = makeFetcher()
    const s = createWorkSearchState(fetcher)
    s.sync(cond())
    calls[0].resolve(
      res([3, 2, 1], {
        total: 120,
        scope_total: 520,
        facets: { states: { todo: 10, user_review: 60, doing: 20, review: 30, done: 40, shelved: 50, abandoned: 0 } },
        terms: ['迁移', 'abc'],
        search: { mode: 'legacy', reason: 'building' },
        next_offset: 50,
      })
    )
    await flush()
    assert.deepEqual(hitIds(s), [3, 2, 1])
    assert.equal(s.total.value, 120)
    assert.equal(s.scopeTotal.value, 520)
    assert.deepEqual(s.facets.value, { todo: 10, user_review: 60, doing: 20, review: 30, done: 40, shelved: 50, abandoned: 0 })
    assert.deepEqual(s.terms.value, ['迁移', 'abc'])
    assert.deepEqual(s.info.value, { mode: 'legacy', reason: 'building' })
    assert.equal(s.nextOffset.value, 50)
    assert.equal(s.hasMore.value, true)
    assert.equal(s.searched.value, true)
    assert.equal(s.loading.value, false)
    assert.equal(s.error.value, '')
    assert.equal(s.degraded.value, false)
  })

  test('没有命中也算搜完了（searched 为真，命中为空）', async () => {
    const { s } = await started({ total: 0 }, [])
    assert.equal(s.searched.value, true)
    assert.deepEqual(hitIds(s), [])
    assert.equal(s.hasMore.value, false)
  })

  test('条件没变就不重复发：在途时、搜完后都一样', async () => {
    const { fetcher, calls } = makeFetcher()
    const s = createWorkSearchState(fetcher)
    s.sync(cond())
    s.sync(cond())
    assert.equal(calls.length, 1)
    calls[0].resolve(res([1]))
    await flush()
    s.sync(cond())
    s.sync(cond({ query: ' abc ' })) // 去掉空白后相同
    assert.equal(calls.length, 1)
  })

  test('换检索词 / 类型：重新从第一页搜', async () => {
    const { s, calls } = await started()
    s.sync(cond({ query: 'abcd' }))
    assert.equal(calls.length, 2)
    assert.equal(calls[1].req.q, 'abcd')
    assert.equal(calls[1].req.offset, 0)
    calls[1].resolve(res([9]))
    await flush()
    s.sync(cond({ query: 'abcd', kind: 'bug' }))
    assert.equal(calls.length, 3)
    assert.deepEqual(calls[2].req.kind, ['bug'])
    assert.equal(s.narrowed.value, true)
    calls[2].resolve(res([9]))
    await flush()
    s.sync(cond({ query: 'abcd', kind: '' }))
    assert.equal(calls.length, 4)
    assert.deepEqual(calls[3].req.kind, [])
    assert.equal(s.narrowed.value, false)
  })

  test('检索词清空：取消在途请求、清掉结果与状态选择，回到普通清单', async () => {
    const { s, calls } = await started({ next_offset: 50 })
    s.toggleState('done')
    calls[1].resolve(res([4], { next_offset: 50, search: { mode: 'legacy', reason: 'building' }, facets: { states: { todo: 1, user_review: 1, doing: 1, review: 1, done: 1, shelved: 1, abandoned: 0 } } }))
    await flush()
    assert.deepEqual(s.states.value, ['done'])
    assert.equal(s.hasMore.value, true)
    assert.deepEqual(s.info.value, { mode: 'legacy', reason: 'building' })
    s.sync(cond())
    s.sync(cond({ query: '' }))
    assert.equal(s.active.value, false)
    assert.deepEqual(hitIds(s), [])
    assert.equal(s.total.value, 0)
    assert.equal(s.scopeTotal.value, 0)
    assert.deepEqual(s.facets.value, { todo: 0, user_review: 0, doing: 0, review: 0, done: 0, shelved: 0, abandoned: 0 })
    assert.deepEqual(s.terms.value, [])
    assert.equal(s.hasMore.value, false)
    assert.equal(s.searched.value, false)
    assert.deepEqual(s.info.value, { mode: 'index' })
    assert.deepEqual(s.states.value, [])
    assert.equal(s.narrowed.value, false)
  })

  test('检索词清空时还在途的请求被取消，晚到的结果不会再冒出来', async () => {
    const { fetcher, calls } = makeFetcher(false)
    const s = createWorkSearchState(fetcher)
    s.sync(cond())
    s.sync(cond({ query: '' }))
    assert.equal(calls[0].signal.aborted, true)
    assert.equal(s.loading.value, false)
    calls[0].resolve(res([1, 2]))
    await flush()
    assert.deepEqual(hitIds(s), [])
    assert.equal(s.searched.value, false)
    assert.equal(s.active.value, false)
  })

  test('没在搜索时换项目 / 类型只是记下，不发请求', () => {
    const { fetcher, calls } = makeFetcher()
    const s = createWorkSearchState(fetcher)
    s.sync(cond({ query: '', workflowId: 'wf-b', kind: 'bug' }))
    assert.equal(calls.length, 0)
    assert.equal(s.workflowId.value, 'wf-b')
    assert.equal(s.kind.value, 'bug')
  })
})

describe('请求时序：只认最后一次', () => {
  test('连着换词：前一个请求被取消，只显示最后一个词的结果', async () => {
    const { fetcher, calls } = makeFetcher()
    const s = createWorkSearchState(fetcher)
    s.sync(cond({ query: 'ab' }))
    s.sync(cond({ query: 'abc' }))
    assert.equal(calls[0].signal.aborted, true)
    assert.equal(calls[1].signal.aborted, false)
    calls[1].resolve(res([2], { terms: ['abc'] }))
    await flush()
    assert.deepEqual(hitIds(s), [2])
    assert.equal(s.loading.value, false)
    assert.equal(s.error.value, '')
  })

  test('较早的响应晚到（请求不理会取消）：靠序号丢弃，结果仍是最后一次的', async () => {
    const { fetcher, calls } = makeFetcher(false)
    const s = createWorkSearchState(fetcher)
    s.sync(cond({ query: 'ab' }))
    s.sync(cond({ query: 'abc' }))
    calls[1].resolve(res([2], { terms: ['abc'], total: 1 }))
    await flush()
    calls[0].resolve(res([1], { terms: ['ab'], total: 77 }))
    await flush()
    assert.deepEqual(hitIds(s), [2])
    assert.deepEqual(s.terms.value, ['abc'])
    assert.equal(s.total.value, 1)
    assert.equal(s.resultsVersion.value, 1)
  })

  test('较早的失败晚到：不影响最后一次的结果，也不显示错误', async () => {
    const { fetcher, calls } = makeFetcher(false)
    const s = createWorkSearchState(fetcher)
    s.sync(cond({ query: 'ab' }))
    s.sync(cond({ query: 'abc' }))
    calls[1].resolve(res([2]))
    await flush()
    calls[0].reject(new Error('Network Error'))
    await flush()
    assert.deepEqual(hitIds(s), [2])
    assert.equal(s.error.value, '')
    assert.equal(s.degraded.value, false)
    assert.equal(s.searched.value, true)
  })

  test('换项目：旧项目的结果与状态选择立刻作废，晚到的旧响应不会混进来', async () => {
    const { fetcher, calls } = makeFetcher(false)
    const s = createWorkSearchState(fetcher)
    s.sync(cond({ workflowId: 'wf-a' }))
    calls[0].resolve(res([1, 2]))
    await flush()
    s.toggleState('done')
    calls[1].resolve(res([2]))
    await flush()
    assert.deepEqual(s.states.value, ['done'])

    s.sync(cond({ workflowId: 'wf-b' }))
    assert.deepEqual(hitIds(s), [])
    assert.deepEqual(s.states.value, [])
    assert.equal(s.searched.value, false)
    assert.equal(calls.length, 3)
    assert.equal(calls[2].req.workflow_id, 'wf-b')
    assert.deepEqual(calls[2].req.state, [])

    calls[2].resolve(res([20], { total: 1 }))
    await flush()
    assert.deepEqual(hitIds(s), [20])
    assert.equal(s.workflowId.value, 'wf-b')
  })

  test('换项目时旧项目的在途请求晚到：丢弃', async () => {
    const { fetcher, calls } = makeFetcher(false)
    const s = createWorkSearchState(fetcher)
    s.sync(cond({ workflowId: 'wf-a' }))
    s.sync(cond({ workflowId: 'wf-b' }))
    calls[1].resolve(res([20]))
    await flush()
    calls[0].resolve(res([1, 2, 3]))
    await flush()
    assert.deepEqual(hitIds(s), [20])
  })

  test('被取消的请求（AbortError / ERR_CANCELED）不算失败', async () => {
    const { fetcher, calls } = makeFetcher(false)
    const s = createWorkSearchState(fetcher)
    s.sync(cond())
    calls[0].reject(Object.assign(new Error('canceled'), { code: 'ERR_CANCELED' }))
    await flush()
    assert.equal(s.error.value, '')
    assert.equal(s.degraded.value, false)
    assert.equal(s.loading.value, false)
  })

  test('给请求的状态数组是副本：请求方怎么改都不影响这里的选择', async () => {
    const seen: WorkSearchRequest[] = []
    const fetcher: WorkSearchFetcher = async req => {
      seen.push(req)
      req.state?.push('todo')
      req.kind?.push('x')
      return res([1])
    }
    const s = createWorkSearchState(fetcher)
    s.sync(cond())
    await flush()
    s.toggleState('done')
    await flush()
    assert.deepEqual(s.states.value, ['done'])
    assert.equal(seen.length, 2)
    assert.equal(s.kind.value, '')
  })
})

describe('状态按钮', () => {
  test('点一个 = 只看这一个，重新从第一页搜；分面仍用服务端给的数', async () => {
    const { s, calls } = await started({ total: 10, next_offset: 50 }, ids(1, 10))
    s.toggleState('done')
    assert.deepEqual(s.states.value, ['done'])
    assert.equal(s.narrowed.value, true)
    assert.equal(calls.length, 2)
    assert.deepEqual(calls[1].req.state, ['done'])
    assert.equal(calls[1].req.offset, 0)
    assert.equal(calls[1].req.q, 'abc')
    calls[1].resolve(res([4, 5], { total: 2, facets: { states: { todo: 1, user_review: 6, doing: 2, review: 3, done: 4, shelved: 5, abandoned: 0 } } }))
    await flush()
    assert.deepEqual(hitIds(s), [4, 5])
    assert.deepEqual(s.facets.value, { todo: 1, user_review: 6, doing: 2, review: 3, done: 4, shelved: 5, abandoned: 0 })
    assert.equal(s.hasMore.value, false)
  })

  test('再点别的 = 加入（按固定顺序），点已选的 = 移出，移空回到全部', async () => {
    const { s, calls } = await started()
    s.toggleState('done')
    calls[1].resolve(res([1]))
    await flush()
    s.toggleState('doing')
    assert.deepEqual(s.states.value, ['doing', 'done'])
    assert.deepEqual(calls[2].req.state, ['doing', 'done'])
    calls[2].resolve(res([1]))
    await flush()
    s.toggleState('done')
    s.toggleState('doing')
    assert.deepEqual(s.states.value, [])
    assert.equal(s.narrowed.value, false)
    assert.deepEqual(calls[calls.length - 1].req.state, [])
  })

  test('clearStates：已有选择时清掉并重搜；本来就是全部时什么也不做', async () => {
    const { s, calls } = await started()
    s.clearStates()
    assert.equal(calls.length, 1)
    s.toggleState('todo')
    calls[1].resolve(res([1]))
    await flush()
    s.clearStates()
    assert.deepEqual(s.states.value, [])
    assert.equal(calls.length, 3)
    assert.deepEqual(calls[2].req.state, [])
  })
})

describe('加载更多', () => {
  test('用上一页给的偏移取下一页并接在后面；回到顶部的版本号不变', async () => {
    const { s, calls } = await started({ total: 120, next_offset: 50 }, ids(1, 50))
    assert.equal(s.resultsVersion.value, 1)
    const p = s.loadMore()
    assert.equal(s.loadingMore.value, true)
    assert.equal(s.loading.value, false)
    assert.equal(calls.length, 2)
    assert.deepEqual(calls[1].req, { workflow_id: 'wf-a', q: 'abc', state: [], kind: [], limit: 50, offset: 50 })
    calls[1].resolve(res(ids(51, 100), { total: 120, next_offset: 100 }))
    await p
    assert.equal(hitIds(s).length, 100)
    assert.equal(hitIds(s)[99], 100)
    assert.equal(s.nextOffset.value, 100)
    assert.equal(s.loadingMore.value, false)
    assert.equal(s.resultsVersion.value, 1)
  })

  test('追加时按任务编号去重（两页之间有任务被更新而重复出现）', async () => {
    const { s, calls } = await started({ total: 60, next_offset: 50 }, ids(1, 50))
    const p = s.loadMore()
    calls[1].resolve(res([50, 51, 52], { total: 60, next_offset: null }))
    await p
    assert.deepEqual(hitIds(s), [...ids(1, 52)])
    assert.equal(s.hasMore.value, false)
  })

  test('没有下一页时什么也不做', async () => {
    const { s, calls } = await started({ next_offset: null })
    await s.loadMore()
    assert.equal(calls.length, 1)
  })

  test('正在加载（第一页或下一页）时点了也不重复发', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    await s.loadMore() // 第一页还没回来，没有 next_offset
    assert.equal(f.calls.length, 1)
    f.calls[0].resolve(res(ids(1, 50), { total: 90, next_offset: 50 }))
    await flush()
    void s.loadMore()
    void s.loadMore()
    assert.equal(f.calls.length, 2)
  })

  test('下一页失败：已有结果保留，只记下原因；重试时清掉原因，成功后接上', async () => {
    const { s, calls } = await started({ total: 90, next_offset: 50 }, ids(1, 50))
    const p = s.loadMore()
    calls[1].reject({ response: { data: { error: '索引正忙' } } })
    await p
    assert.equal(s.moreError.value, '索引正忙')
    assert.equal(hitIds(s).length, 50)
    assert.equal(s.error.value, '')
    assert.equal(s.degraded.value, false)
    assert.equal(s.hasMore.value, true)
    assert.equal(s.loadingMore.value, false)

    const p2 = s.loadMore()
    assert.equal(s.moreError.value, '')
    calls[2].resolve(res(ids(51, 90), { total: 90, next_offset: null }))
    await p2
    assert.equal(hitIds(s).length, 90)
    assert.equal(s.moreError.value, '')
    assert.equal(s.hasMore.value, false)
  })

  test('换条件的第一页还在加载时点「加载更多」不会发出（旧条件的偏移不能用在新条件上）', async () => {
    const { s, calls } = await started({ total: 120, next_offset: 50 }, ids(1, 50))
    s.toggleState('done')
    assert.equal(s.loading.value, true)
    await s.loadMore()
    assert.equal(calls.length, 2)
  })

  test('下一页失败后换了条件：新结果回来就不再带着旧的失败提示', async () => {
    const { s, calls } = await started({ total: 90, next_offset: 50 }, ids(1, 50))
    const p = s.loadMore()
    calls[1].reject(new Error('Network Error'))
    await p
    assert.equal(s.moreError.value, '网络连接失败，请检查网络后重试')
    s.sync(cond({ query: 'xyz' }))
    calls[2].resolve(res([7], { terms: ['xyz'] }))
    await flush()
    assert.equal(s.moreError.value, '')
    assert.deepEqual(hitIds(s), [7])
  })

  test('下一页失败后新条件的第一页也失败：旧的下一页提示一并清掉', async () => {
    const { s, calls } = await started({ total: 90, next_offset: 50 }, ids(1, 50))
    const p = s.loadMore()
    calls[1].reject(new Error('Network Error'))
    await p
    s.sync(cond({ query: 'xyz' }))
    calls[2].reject({ response: { data: { error: '服务繁忙' } } })
    await flush()
    assert.equal(s.degraded.value, true)
    assert.equal(s.moreError.value, '')
  })

  test('加载下一页期间换了条件：下一页的结果作废', async () => {
    const f = makeFetcher(false)
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].resolve(res(ids(1, 50), { total: 90, next_offset: 50 }))
    await flush()
    void s.loadMore()
    s.sync(cond({ query: 'xyz' }))
    f.calls[2].resolve(res([77], { terms: ['xyz'] }))
    await flush()
    f.calls[1].resolve(res(ids(51, 90), { total: 90 }))
    await flush()
    assert.deepEqual(hitIds(s), [77])
    assert.equal(s.loadingMore.value, false)
  })
})

describe('第一页失败：退回本地筛选', () => {
  test('记下原因、清掉结果；degraded 为真', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].reject(new Error('Network Error'))
    await flush()
    assert.equal(s.error.value, '网络连接失败，请检查网络后重试')
    assert.equal(s.degraded.value, true)
    assert.equal(s.active.value, true)
    assert.equal(s.searched.value, false)
    assert.equal(s.loading.value, false)
    assert.deepEqual(hitIds(s), [])
  })

  test('有旧结果时换条件失败：旧结果不能留着冒充新条件的结果', async () => {
    const { s, calls } = await started({ total: 3, next_offset: 50 })
    assert.equal(s.hasMore.value, true)
    s.sync(cond({ query: 'xyz' }))
    calls[1].reject({ response: { data: { error: '检索词太长' } } })
    await flush()
    assert.equal(s.degraded.value, true)
    assert.equal(s.error.value, '检索词太长')
    assert.deepEqual(hitIds(s), [])
    assert.equal(s.total.value, 0)
    assert.equal(s.hasMore.value, false)
    assert.equal(s.searched.value, false)
  })

  test('重试期间继续算退回状态（不在两种视图之间来回闪），成功后才切到检索视图', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].reject(new Error('Network Error'))
    await flush()
    assert.equal(s.degraded.value, true)

    const p = s.run()
    assert.equal(s.loading.value, true)
    assert.equal(s.degraded.value, true)
    f.calls[1].resolve(res([1, 2]))
    await p
    assert.equal(s.degraded.value, false)
    assert.equal(s.error.value, '')
    assert.equal(s.searched.value, true)
    assert.deepEqual(hitIds(s), [1, 2])
  })

  test('重试又失败：仍是退回状态，原因更新', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].reject(new Error('Network Error'))
    await flush()
    const p = s.run()
    f.calls[1].reject({ response: { data: { error: '服务繁忙' } } })
    await p
    assert.equal(s.degraded.value, true)
    assert.equal(s.error.value, '服务繁忙')
  })

  test('失败之后换检索词，新条件成功就恢复检索视图', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].reject(new Error('Network Error'))
    await flush()
    s.sync(cond({ query: 'abcd' }))
    assert.equal(f.calls.length, 2)
    f.calls[1].resolve(res([5]))
    await flush()
    assert.equal(s.degraded.value, false)
    assert.deepEqual(hitIds(s), [5])
  })

  test('失败后同样的条件再 sync 一次会重试（没搜成功过）', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].reject(new Error('Network Error'))
    await flush()
    s.sync(cond())
    assert.equal(f.calls.length, 2)
  })

  test('失败后清空检索词：错误一并清掉', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].reject(new Error('Network Error'))
    await flush()
    s.sync(cond({ query: '' }))
    assert.equal(s.error.value, '')
    assert.equal(s.degraded.value, false)
    assert.equal(s.active.value, false)
  })
})

describe('静默刷新 refresh', () => {
  test('没在搜索时什么也不做', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    await s.refresh()
    assert.equal(f.calls.length, 0)
  })

  test('退回状态下不刷新（没有结果可刷）', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].reject(new Error('Network Error'))
    await flush()
    await s.refresh()
    assert.equal(f.calls.length, 1)
  })

  test('一页的结果：重取同样多的条数，不出现加载状态，也不回到顶部', async () => {
    const { s, calls } = await started({ total: 3 }, [1, 2, 3])
    const before = s.resultsVersion.value
    const p = s.refresh()
    assert.equal(calls.length, 2)
    assert.deepEqual(calls[1].req, { workflow_id: 'wf-a', q: 'abc', state: [], kind: [], limit: 50, offset: 0 })
    assert.equal(s.loading.value, false)
    assert.equal(s.loadingMore.value, false)
    calls[1].resolve(res([3, 1, 9], { total: 3, facets: { states: { todo: 0, user_review: 0, doing: 0, review: 0, done: 3, shelved: 0, abandoned: 0 } } }))
    await p
    assert.deepEqual(hitIds(s), [3, 1, 9])
    assert.deepEqual(s.facets.value, { todo: 0, user_review: 0, doing: 0, review: 0, done: 3, shelved: 0, abandoned: 0 })
    assert.equal(s.resultsVersion.value, before)
    assert.equal(s.error.value, '')
  })

  test('已翻到第三页（120 条）：分两次取回（100 + 20），合并成一份', async () => {
    const { s, calls } = await started({ total: 120, next_offset: 50 }, ids(1, 50))
    let p = s.loadMore()
    calls[1].resolve(res(ids(51, 100), { total: 120, next_offset: 100 }))
    await p
    p = s.loadMore()
    calls[2].resolve(res(ids(101, 120), { total: 120, next_offset: null }))
    await p
    assert.equal(hitIds(s).length, 120)

    const r = s.refresh()
    assert.equal(calls.length, 4)
    assert.equal(calls[3].req.offset, 0)
    assert.equal(calls[3].req.limit, 100)
    calls[3].resolve(res(ids(1, 100), { total: 121, next_offset: 100 }))
    await flush()
    assert.equal(calls.length, 5)
    assert.equal(calls[4].req.offset, 100)
    assert.equal(calls[4].req.limit, 20)
    calls[4].resolve(res(ids(101, 120), { total: 121, next_offset: 120 }))
    await r
    assert.equal(hitIds(s).length, 120)
    assert.equal(s.total.value, 121)
    assert.equal(s.nextOffset.value, 120)
    assert.equal(s.hasMore.value, true)
  })

  test('服务端少给了（任务被删）：取到没有下一页就停，不死循环', async () => {
    const { s, calls } = await started({ total: 120, next_offset: 50 }, ids(1, 50))
    let p = s.loadMore()
    calls[1].resolve(res(ids(51, 100), { total: 120, next_offset: 100 }))
    await p
    const r = s.refresh()
    calls[2].resolve(res(ids(1, 70), { total: 70, next_offset: null }))
    await r
    assert.equal(calls.length, 3)
    assert.equal(hitIds(s).length, 70)
    assert.equal(s.hasMore.value, false)
  })

  test('服务端给的下一页偏移不前进：停下来，不无限请求', async () => {
    const { s, calls } = await started({ total: 120, next_offset: 50 }, ids(1, 50))
    let p = s.loadMore()
    calls[1].resolve(res(ids(51, 100), { total: 120, next_offset: 100 }))
    await p
    const r = s.refresh()
    calls[2].resolve(res(ids(1, 10), { total: 120, next_offset: 0 }))
    await flush()
    assert.equal(calls.length, 3) // 没有再发第四个请求
    await r
  })

  test('刷新失败：保持现有结果，不报错', async () => {
    const { s, calls } = await started({ total: 3 }, [1, 2, 3])
    const p = s.refresh()
    calls[1].reject(new Error('Network Error'))
    await p
    assert.deepEqual(hitIds(s), [1, 2, 3])
    assert.equal(s.error.value, '')
    assert.equal(s.degraded.value, false)
    assert.equal(s.searched.value, true)
  })

  test('刷新期间换了条件：刷新的结果作废', async () => {
    const f = makeFetcher(false)
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].resolve(res([1, 2, 3]))
    await flush()
    const r = s.refresh()
    s.sync(cond({ query: 'xyz' }))
    f.calls[2].resolve(res([77], { terms: ['xyz'] }))
    await flush()
    f.calls[1].resolve(res([1, 2, 3, 4], { total: 4 }))
    await r
    assert.deepEqual(hitIds(s), [77])
    assert.deepEqual(s.terms.value, ['xyz'])
  })

  test('刷新期间翻了页：刷新的结果作废，下一页照常接上', async () => {
    const f = makeFetcher(false)
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].resolve(res(ids(1, 50), { total: 90, next_offset: 50 }))
    await flush()
    const r = s.refresh()
    const m = s.loadMore()
    f.calls[2].resolve(res(ids(51, 90), { total: 90, next_offset: null }))
    await m
    f.calls[1].resolve(res(ids(1, 50), { total: 90, next_offset: 50 }))
    await r
    assert.equal(hitIds(s).length, 90)
    assert.equal(s.hasMore.value, false)
  })

  test('第一页还在加载时来了变化：先记下，加载完再静默刷新一次', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    await s.refresh() // 在途：只记下
    assert.equal(f.calls.length, 1)
    f.calls[0].resolve(res([1, 2]))
    await flush()
    assert.equal(f.calls.length, 2)
    assert.equal(f.calls[1].req.offset, 0)
    assert.equal(f.calls[1].req.limit, 50)
    f.calls[1].resolve(res([1, 2, 3], { total: 3 }))
    await flush()
    assert.deepEqual(hitIds(s), [1, 2, 3])
    assert.equal(s.resultsVersion.value, 1)
  })

  test('两次静默刷新重叠：只认后一次（前一次被取消，晚到的结果盖不掉后一次）', async () => {
    const f = makeFetcher(false)
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].resolve(res([1, 2, 3]))
    await flush()
    const r1 = s.refresh()
    const r2 = s.refresh()
    assert.equal(f.calls.length, 3)
    assert.equal(f.calls[1].signal.aborted, true)
    assert.equal(f.calls[2].signal.aborted, false)
    f.calls[2].resolve(res([1, 2, 3, 4], { total: 4 }))
    await r2
    f.calls[1].resolve(res([1, 2], { total: 2 }))
    await r1
    assert.deepEqual(hitIds(s), [1, 2, 3, 4])
    assert.equal(s.total.value, 4)
  })

  test('刷新到一半被换条件顶掉：不再去取后面的分块', async () => {
    const f = makeFetcher(false)
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].resolve(res(ids(1, 50), { total: 120, next_offset: 50 }))
    await flush()
    let m = s.loadMore()
    f.calls[1].resolve(res(ids(51, 100), { total: 120, next_offset: 100 }))
    await m
    m = s.loadMore()
    f.calls[2].resolve(res(ids(101, 120), { total: 120 }))
    await m
    void s.refresh() // calls[3]：偏移 0、100 条
    assert.equal(f.calls.length, 4)
    s.toggleState('done') // calls[4]：顶掉这次刷新
    f.calls[3].resolve(res(ids(1, 100), { total: 121, next_offset: 100 }))
    await flush()
    assert.equal(f.calls.length, 5) // 没有再发偏移 100 的分块
  })

  test('待刷标记用过就清掉：之后翻页不会无故多刷一次', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    await s.refresh() // 在途：记下待刷
    f.calls[0].resolve(res(ids(1, 50), { total: 90, next_offset: 50 }))
    await flush()
    assert.equal(f.calls.length, 2) // 补刷了一次
    f.calls[1].resolve(res(ids(1, 50), { total: 90, next_offset: 50 }))
    await flush()
    void s.loadMore()
    assert.equal(f.calls.length, 3)
    f.calls[2].resolve(res(ids(51, 90), { total: 90 }))
    await flush()
    assert.equal(f.calls.length, 3) // 翻页回来没有再补刷
  })

  test('加载下一页时来了变化：同样等加载完再刷新', async () => {
    const { s, calls } = await started({ total: 90, next_offset: 50 }, ids(1, 50))
    const p = s.loadMore()
    await s.refresh()
    assert.equal(calls.length, 2)
    calls[1].resolve(res(ids(51, 90), { total: 90, next_offset: null }))
    await p
    await flush()
    assert.equal(calls.length, 3)
    assert.equal(calls[2].req.limit, 90)
  })

  test('没有变化就不会多刷：加载完没有待刷标记时不再发请求', async () => {
    const { s, calls } = await started()
    await flush()
    assert.equal(calls.length, 1)
    assert.equal(s.loading.value, false)
  })

  test('清空检索词会丢掉待刷标记：之后重新搜，第一页回来不会多刷一次', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    await s.refresh() // 在途：记下待刷
    s.sync(cond({ query: '' }))
    s.sync(cond())
    assert.equal(f.calls.length, 2)
    f.calls[1].resolve(res([1]))
    await flush()
    assert.equal(f.calls.length, 2)
  })

  test('加载更多被换条件顶掉：加载中状态跟着清掉', async () => {
    const f = makeFetcher(false)
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    f.calls[0].resolve(res(ids(1, 50), { total: 90, next_offset: 50 }))
    await flush()
    void s.loadMore()
    assert.equal(s.loadingMore.value, true)
    s.toggleState('done')
    assert.equal(s.loadingMore.value, false)
    assert.equal(s.loading.value, true)
  })
})

describe('reset 与 resultsVersion', () => {
  test('每换一批新的第一页加一；翻页与静默刷新不加', async () => {
    const { s, calls } = await started({ total: 90, next_offset: 50 }, ids(1, 50))
    assert.equal(s.resultsVersion.value, 1)
    const m = s.loadMore()
    calls[1].resolve(res(ids(51, 90), { total: 90 }))
    await m
    assert.equal(s.resultsVersion.value, 1)
    const r = s.refresh()
    calls[2].resolve(res(ids(1, 90), { total: 90 }))
    await r
    assert.equal(s.resultsVersion.value, 1)
    s.toggleState('done')
    calls[3].resolve(res([4], { total: 1 }))
    await flush()
    assert.equal(s.resultsVersion.value, 2)
    s.sync(cond({ query: 'xyz' }))
    calls[4].resolve(res([7], { total: 1 }))
    await flush()
    assert.equal(s.resultsVersion.value, 3)
  })

  test('reset：取消在途、清空一切，包括状态选择与错误', async () => {
    const { s, calls } = await started({ total: 90, next_offset: 50 }, ids(1, 50))
    s.toggleState('done')
    calls[1].resolve(res([4], { total: 1 }))
    await flush()
    s.reset()
    assert.equal(s.active.value, false)
    assert.equal(s.query.value, '')
    assert.deepEqual(s.states.value, [])
    assert.deepEqual(hitIds(s), [])
    assert.equal(s.searched.value, false)
    assert.equal(s.error.value, '')
    assert.equal(s.moreError.value, '')
    assert.equal(s.loading.value, false)
    assert.equal(s.loadingMore.value, false)
  })

  test('reset 时在途的「加载下一页」也被取消，加载中状态清掉', async () => {
    const { s, calls } = await started({ total: 90, next_offset: 50 }, ids(1, 50))
    void s.loadMore()
    assert.equal(s.loadingMore.value, true)
    s.reset()
    assert.equal(s.loadingMore.value, false)
    assert.equal(calls[1].signal.aborted, true)
    assert.equal(s.hasMore.value, false)
  })

  test('reset 也清掉「加载下一页失败」的提示', async () => {
    const { s, calls } = await started({ total: 90, next_offset: 50 }, ids(1, 50))
    const m = s.loadMore()
    calls[1].reject(new Error('Network Error'))
    await m
    assert.notEqual(s.moreError.value, '')
    s.reset()
    assert.equal(s.moreError.value, '')
  })

  test('reset 时在途的请求被取消', () => {
    const f = makeFetcher(false)
    const s = createWorkSearchState(f.fetcher)
    s.sync(cond())
    s.reset()
    assert.equal(f.calls[0].signal.aborted, true)
    assert.equal(s.loading.value, false)
  })

  test('run 在没有检索词时等同 reset，不发请求', async () => {
    const f = makeFetcher()
    const s = createWorkSearchState(f.fetcher)
    await s.run()
    assert.equal(f.calls.length, 0)
    assert.equal(s.active.value, false)
  })
})
