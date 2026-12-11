import { describe, test } from 'node:test'
import assert from 'node:assert/strict'
import { DEFAULT_VISIBLE_STATES, type WorkItem, type WorkState } from './workItems'
import {
  SAVED_FILTER_VERSION,
  WORK_SEARCH_MAX_PAGE,
  WORK_SEARCH_PAGE_SIZE,
  degradedNotice,
  emptyResultHint,
  emptyStateCounts,
  hitRowSearch,
  hitRows,
  isStateOn,
  isWorkSearchQuery,
  mergeHits,
  migrateSavedStates,
  normalizeWorkSearchResult,
  searchModeNote,
  searchSummaryText,
  snippetFieldLabel,
  toggleWorkState,
  type WorkSearchHit,
} from './workSearch'

function item(id: number, title = `任务 ${id}`): WorkItem {
  return { id, title } as WorkItem
}

function hit(id: number, extra: Partial<WorkSearchHit> = {}): WorkSearchHit {
  return { item: item(id), ...extra }
}

describe('页大小', () => {
  test('与服务端对齐：默认 50、上限 100（写死字面量，改了要同步服务端）', () => {
    assert.equal(WORK_SEARCH_PAGE_SIZE, 50)
    assert.equal(WORK_SEARCH_MAX_PAGE, 100)
  })
})

describe('isWorkSearchQuery', () => {
  test('空、只有空白、没给都不算在搜索', () => {
    assert.equal(isWorkSearchQuery(''), false)
    assert.equal(isWorkSearchQuery('   '), false)
    assert.equal(isWorkSearchQuery('\t\n '), false)
    assert.equal(isWorkSearchQuery(null), false)
    assert.equal(isWorkSearchQuery(undefined), false)
  })

  test('有一个字就算（包括 #编号）', () => {
    assert.equal(isWorkSearchQuery('a'), true)
    assert.equal(isWorkSearchQuery(' 迁移 '), true)
    assert.equal(isWorkSearchQuery('#12'), true)
  })
})

describe('toggleWorkState / isStateOn', () => {
  test('全部状态下点一个 = 只看这一个', () => {
    assert.deepEqual(toggleWorkState([], 'done'), ['done'])
    assert.deepEqual(toggleWorkState([], 'shelved'), ['shelved'])
  })

  test('已选的再点移出，移空回到全部', () => {
    assert.deepEqual(toggleWorkState(['done'], 'done'), [])
    assert.deepEqual(toggleWorkState(['done', 'todo'], 'done'), ['todo'])
  })

  test('加入时按状态筛选条上的固定顺序排（评审、进行中、验证中、待办、已完成、已搁置、已废弃）', () => {
    assert.deepEqual(toggleWorkState(['done'], 'doing'), ['doing', 'done'])
    assert.deepEqual(toggleWorkState(['shelved', 'done'], 'review'), ['review', 'done', 'shelved'])
    assert.deepEqual(toggleWorkState(['shelved'], 'todo'), ['todo', 'shelved'])
    assert.deepEqual(toggleWorkState(['doing', 'done'], 'user_review'), ['user_review', 'doing', 'done'])
    assert.deepEqual(toggleWorkState(['shelved', 'done'], 'abandoned'), ['done', 'shelved', 'abandoned'])
  })

  test('凑齐七个状态也回到全部', () => {
    assert.deepEqual(toggleWorkState(['user_review', 'doing', 'review', 'todo', 'done', 'shelved'], 'abandoned'), [])
    // 只差已废弃时还不是「全部」
    assert.deepEqual(toggleWorkState(['user_review', 'doing', 'review', 'todo', 'done'], 'shelved'), ['user_review', 'doing', 'review', 'todo', 'done', 'shelved'])
  })

  test('五个已选再点其中一个：移出，不会误回到全部', () => {
    assert.deepEqual(toggleWorkState(['user_review', 'doing', 'review', 'todo', 'done'], 'done'), ['user_review', 'doing', 'review', 'todo'])
    // 升级前的四个默认状态再加一个已搁置也还不是「全部」：评审是第六个
    assert.deepEqual(toggleWorkState(['doing', 'review', 'todo', 'done'], 'shelved'), ['doing', 'review', 'todo', 'done', 'shelved'])
  })

  test('不改传进来的数组', () => {
    const sel = Object.freeze(['done'] as const)
    assert.deepEqual(toggleWorkState(sel, 'todo'), ['todo', 'done'])
    assert.deepEqual(sel, ['done'])
  })

  test('isStateOn：没选 = 七个都亮；选了只亮选中的', () => {
    for (const s of ['todo', 'user_review', 'doing', 'review', 'done', 'shelved', 'abandoned'] as const) assert.equal(isStateOn([], s), true)
    assert.equal(isStateOn(['done'], 'done'), true)
    assert.equal(isStateOn(['done'], 'todo'), false)
  })
})

describe('emptyStateCounts', () => {
  test('七个状态都是 0，且每次是新对象', () => {
    assert.deepEqual(emptyStateCounts(), { todo: 0, user_review: 0, doing: 0, review: 0, done: 0, shelved: 0, abandoned: 0 })
    assert.notEqual(emptyStateCounts(), emptyStateCounts())
  })
})

describe('migrateSavedStates：升级前保存的状态筛选补上「评审」（#325）', () => {
  test('旧记录（没有版本号）里的非空筛选补上评审，并按芯片顺序排好', () => {
    assert.deepEqual(migrateSavedStates(['doing', 'review', 'todo', 'done'], undefined), ['user_review', 'doing', 'review', 'todo', 'done'])
    assert.deepEqual(migrateSavedStates(['done', 'shelved'], 1), ['user_review', 'done', 'shelved'])
  })

  test('已经是新版本、本来就带评审、或是空筛选（用默认）：原样返回', () => {
    const fresh = ['doing', 'todo'] as WorkState[]
    assert.equal(migrateSavedStates(fresh, SAVED_FILTER_VERSION), fresh)
    const withReview = ['user_review', 'doing'] as WorkState[]
    assert.equal(migrateSavedStates(withReview, undefined), withReview)
    assert.deepEqual(migrateSavedStates([], undefined), [])
    assert.equal(migrateSavedStates(undefined, undefined), undefined)
  })

  test('不改传进来的数组；补出来的筛选默认就能看到评审任务', () => {
    const old = Object.freeze(['doing'] as WorkState[])
    const next = migrateSavedStates(old, undefined) as WorkState[]
    assert.deepEqual(old, ['doing'])
    assert.ok(next.includes('user_review'))
    assert.ok(DEFAULT_VISIBLE_STATES.includes('user_review'), '默认筛选本身就显示评审')
  })
})

describe('snippetFieldLabel', () => {
  test('六个栏目各有中文名', () => {
    assert.equal(snippetFieldLabel('description'), '说明')
    assert.equal(snippetFieldLabel('progress'), '进度')
    assert.equal(snippetFieldLabel('conclusion'), '结论')
    assert.equal(snippetFieldLabel('labels'), '标签')
    assert.equal(snippetFieldLabel('module'), '模块')
    assert.equal(snippetFieldLabel('workflow'), '工作流')
  })

  test('没有 / 不认识的栏目返回空串（包括对象原型上的名字）', () => {
    assert.equal(snippetFieldLabel(undefined), '')
    assert.equal(snippetFieldLabel(null), '')
    assert.equal(snippetFieldLabel(''), '')
    assert.equal(snippetFieldLabel('title'), '')
    assert.equal(snippetFieldLabel('constructor'), '')
    assert.equal(snippetFieldLabel('toString'), '')
    assert.equal(snippetFieldLabel('__proto__'), '')
  })
})

describe('normalizeWorkSearchResult', () => {
  test('完整的响应原样整理', () => {
    const raw = {
      hits: [{ item: { id: 7, title: 't' }, snippet: '…片段…', snippet_field: 'progress', title_match: true, seq_match: false }],
      total: 12,
      scope_total: 520,
      facets: { states: { todo: 1, user_review: 6, doing: 2, review: 3, done: 4, shelved: 5, abandoned: 7 } },
      terms: ['迁移', 'abc'],
      search: { mode: 'legacy', reason: 'building' },
      next_offset: 50,
    }
    const r = normalizeWorkSearchResult(raw)
    assert.equal(r.hits.length, 1)
    assert.equal(r.hits[0].item.id, 7)
    assert.equal(r.hits[0].snippet, '…片段…')
    assert.equal(r.total, 12)
    assert.equal(r.scope_total, 520)
    assert.deepEqual(r.facets.states, { todo: 1, user_review: 6, doing: 2, review: 3, done: 4, shelved: 5, abandoned: 7 })
    assert.deepEqual(r.terms, ['迁移', 'abc'])
    assert.deepEqual(r.search, { mode: 'legacy', reason: 'building' })
    assert.equal(r.next_offset, 50)
  })

  test('什么都没有 / 不是对象：给出安全的默认值，不抛错', () => {
    for (const raw of [null, undefined, 0, 'x', [], {}]) {
      const r = normalizeWorkSearchResult(raw)
      assert.deepEqual(r.hits, [])
      assert.equal(r.total, 0)
      assert.equal(r.scope_total, 0)
      assert.deepEqual(r.facets.states, { todo: 0, user_review: 0, doing: 0, review: 0, done: 0, shelved: 0, abandoned: 0 })
      assert.deepEqual(r.terms, [])
      assert.deepEqual(r.search, { mode: 'index' })
      assert.equal(r.next_offset, null)
    }
  })

  test('没有 item 的命中被丢掉，其余保留', () => {
    const r = normalizeWorkSearchResult({ hits: [null, 3, {}, { item: null }, { item: 'x' }, { item: { id: 1 } }] })
    assert.deepEqual(
      r.hits.map(h => h.item.id),
      [1]
    )
  })

  test('数量字段：负数、小数、非数字都按安全值处理', () => {
    const r = normalizeWorkSearchResult({
      total: -3,
      scope_total: 12.9,
      facets: { states: { todo: '5', user_review: -3, doing: -1, review: 2.7, done: Infinity, shelved: NaN } },
    })
    assert.equal(r.total, 0)
    assert.equal(r.scope_total, 12)
    assert.deepEqual(r.facets.states, { todo: 0, user_review: 0, doing: 0, review: 2, done: 0, shelved: 0, abandoned: 0 })
  })

  test('不认识的状态键丢掉，缺的状态补 0（旧服务端没有「评审」的分面也一样补 0，#325）', () => {
    const r = normalizeWorkSearchResult({ facets: { states: { done: 4, archived: 9, constructor: 1 } } })
    assert.deepEqual(r.facets.states, { todo: 0, user_review: 0, doing: 0, review: 0, done: 4, shelved: 0, abandoned: 0 })
    const legacy = normalizeWorkSearchResult({ facets: { states: { todo: 1, doing: 2, review: 3, done: 4, shelved: 5 } } })
    assert.deepEqual(legacy.facets.states, { todo: 1, user_review: 0, doing: 2, review: 3, done: 4, shelved: 5, abandoned: 0 })
  })

  test('检索词只留非空字符串', () => {
    assert.deepEqual(normalizeWorkSearchResult({ terms: ['a', '', 3, null, 'b'] }).terms, ['a', 'b'])
    assert.deepEqual(normalizeWorkSearchResult({ terms: 'abc' }).terms, [])
  })

  test('检索方式：只有 legacy 才是 legacy，其它一律当索引；reason 只在是非空字符串时带上', () => {
    assert.deepEqual(normalizeWorkSearchResult({ search: { mode: 'legacy', reason: 'too_short' } }).search, { mode: 'legacy', reason: 'too_short' })
    assert.deepEqual(normalizeWorkSearchResult({ search: { mode: 'legacy' } }).search, { mode: 'legacy' })
    assert.deepEqual(normalizeWorkSearchResult({ search: { mode: 'index', reason: '' } }).search, { mode: 'index' })
    assert.deepEqual(normalizeWorkSearchResult({ search: { mode: 'weird', reason: 5 } }).search, { mode: 'index' })
  })

  test('next_offset 只认正整数，其余都是「没有下一页」', () => {
    assert.equal(normalizeWorkSearchResult({ next_offset: 50 }).next_offset, 50)
    assert.equal(normalizeWorkSearchResult({ next_offset: 1 }).next_offset, 1)
    for (const v of [0, -5, 2.5, '50', null, undefined, NaN]) assert.equal(normalizeWorkSearchResult({ next_offset: v }).next_offset, null)
  })
})

describe('hitRows / hitRowSearch', () => {
  test('检索结果是平铺的：每行深度 0、没有子任务、不折叠，顺序不变', () => {
    const rows = hitRows([hit(3), hit(1), hit(2)])
    assert.deepEqual(
      rows.map(r => [r.item.id, r.depth, r.childCount, r.collapsed]),
      [
        [3, 0, 0, false],
        [1, 0, 0, false],
        [2, 0, 0, false],
      ]
    )
  })

  test('每条命中给行的检索属性：词必带，片段 / 栏目 / 编号命中有才带', () => {
    const terms = ['abc', '迁移']
    const out = hitRowSearch(
      [hit(1), hit(2, { snippet: '…abc…', snippet_field: 'description' }), hit(3, { seq_match: true }), hit(4, { snippet: '', snippet_field: '', seq_match: false })],
      terms
    )
    assert.equal(out.length, 4)
    assert.deepEqual(out[0], { terms })
    assert.deepEqual(out[1], { terms, snippet: '…abc…', snippetField: 'description' })
    assert.deepEqual(out[2], { terms, seqMatch: true })
    assert.deepEqual(out[3], { terms })
  })
})

describe('mergeHits', () => {
  test('按任务编号合并：先出现的位置保留，同一个任务不出现两行', () => {
    const out = mergeHits([hit(1), hit(2), hit(3)], [hit(4), hit(2)])
    assert.deepEqual(
      out.map(h => h.item.id),
      [1, 2, 3, 4]
    )
  })

  test('重复的任务以后来的内容为准（刷新后标题 / 片段更新了）', () => {
    const out = mergeHits([{ item: item(2, '旧标题'), snippet: '旧' }], [{ item: item(2, '新标题'), snippet: '新' }])
    assert.equal(out.length, 1)
    assert.equal(out[0].item.title, '新标题')
    assert.equal(out[0].snippet, '新')
  })

  test('同一批里自己重复也只留一行；空批次也行；不改传进来的数组', () => {
    const prev = [hit(1)]
    assert.deepEqual(
      mergeHits(prev, [hit(2), hit(2)]).map(h => h.item.id),
      [1, 2]
    )
    assert.deepEqual(mergeHits([], []), [])
    assert.deepEqual(
      mergeHits([], [hit(5)]).map(h => h.item.id),
      [5]
    )
    assert.equal(prev.length, 1)
  })
})

describe('searchSummaryText', () => {
  test('没筛选：找到 N 个任务，并写明这张任务板共多少个', () => {
    assert.equal(searchSummaryText(3, 520, false), '找到 3 个任务（这张任务板共 520 个任务）')
  })

  test('状态 / 类型筛选缩小了命中：说明是筛选后的', () => {
    assert.equal(searchSummaryText(3, 520, true), '筛选后有 3 个任务（这张任务板共 520 个任务）')
  })

  test('不知道总数（0）时不写括号', () => {
    assert.equal(searchSummaryText(3, 0, false), '找到 3 个任务')
    assert.equal(searchSummaryText(3, 0, true), '筛选后有 3 个任务')
  })

  test('没有命中：区分有没有筛选', () => {
    assert.equal(searchSummaryText(0, 520, false), '没有命中')
    assert.equal(searchSummaryText(0, 520, true), '按当前的状态 / 类型筛选没有命中')
  })
})

describe('searchModeNote', () => {
  test('索引在建立 / 出错回退时才说一句', () => {
    assert.match(searchModeNote({ mode: 'legacy', reason: 'building' }), /索引还在建立/)
    assert.match(searchModeNote({ mode: 'legacy', reason: 'error' }), /暂时不可用/)
  })

  test('正常的回退（开关关了、词太短、命中太多、没有候选）与走索引都不打扰', () => {
    for (const reason of ['switch_off', 'index_off', 'too_short', 'too_many', 'no_candidates', undefined, '']) {
      assert.equal(searchModeNote({ mode: 'legacy', reason }), '')
    }
    assert.equal(searchModeNote({ mode: 'index' }), '')
    assert.equal(searchModeNote({ mode: 'index', reason: 'building' }), '')
    assert.equal(searchModeNote(null), '')
    assert.equal(searchModeNote(undefined), '')
  })
})

describe('emptyResultHint', () => {
  test('有筛选时提示可能被筛选藏起来了；没有筛选时提示换词 / 用编号', () => {
    assert.match(emptyResultHint(true), /状态 \/ 类型筛选/)
    assert.match(emptyResultHint(false), /#编号/)
    assert.notEqual(emptyResultHint(true), emptyResultHint(false))
  })
})

describe('degradedNotice', () => {
  test('说明退回了本地筛选，可能不全；原因在括号里', () => {
    assert.equal(degradedNotice('网络连接失败'), '服务端检索暂时不可用（网络连接失败），已改为只在已加载的任务里筛选，可能不全。')
  })

  test('原因为空 / 只有空白时不写括号，原因两端的空白去掉', () => {
    assert.equal(degradedNotice(''), '服务端检索暂时不可用，已改为只在已加载的任务里筛选，可能不全。')
    assert.equal(degradedNotice('   '), '服务端检索暂时不可用，已改为只在已加载的任务里筛选，可能不全。')
    assert.equal(degradedNotice('  超时 '), '服务端检索暂时不可用（超时），已改为只在已加载的任务里筛选，可能不全。')
  })
})
