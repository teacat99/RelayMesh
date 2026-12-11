import { describe, test } from 'node:test'
import assert from 'node:assert/strict'
import type { SearchHit } from '../api/search'
import {
  PAGE_SEARCH_LABEL,
  SEARCH_KIND_HINT,
  SEARCH_KIND_LABEL,
  SEARCH_KIND_ORDER,
  SEARCH_KIND_TONE,
  availableScopes,
  buildProgressText,
  hitHeadline,
  hitMeta,
  isAbortError,
  isSearchShortcut,
  normalizeIndexStatus,
  pageSearchWiredText,
  scopeParams,
  searchErrorText,
  searchContextFromRoute,
  searchHitTarget,
  searchScopeKey,
  searchRequestParams,
  searchTime,
  shortcutOptedOut,
  splitHighlight,
  toggleKind,
  unavailableText,
} from './searchUi'

function hit(p: Partial<SearchHit>): SearchHit {
  return { kind: 'doc', ref: '1', title: '标题', title_match: false, updated_at: '2026-10-26T00:00:00Z', ...p }
}

describe('searchRequestParams', () => {
  test('只带有值的参数；类型用逗号连接，布尔写成 1', () => {
    assert.deepEqual(searchRequestParams({ q: 'abc' }), { q: 'abc' })
    assert.deepEqual(
      searchRequestParams({ q: '迁移', kinds: ['doc', 'task'], include_archived: true, limit: 20, cursor: 't:123' }),
      { q: '迁移', kinds: 'doc,task', include_archived: 1, limit: 20, cursor: 't:123' }
    )
    assert.deepEqual(searchRequestParams({ q: 'x', kinds: [], include_archived: false, limit: 0, cursor: '' }), { q: 'x' })
  })

  test('项目与会话互斥：同时给了以项目为准', () => {
    assert.deepEqual(searchRequestParams({ q: 'x', project_id: 7, workflow_id: 'wf-a' }), { q: 'x', project_id: 7 })
    assert.deepEqual(searchRequestParams({ q: 'x', workflow_id: 'wf-a' }), { q: 'x', workflow_id: 'wf-a' })
    assert.deepEqual(searchRequestParams({ q: 'x', project_id: 0, workflow_id: 'wf-a' }), { q: 'x', workflow_id: 'wf-a' })
  })
})

describe('toggleKind', () => {
  test('全部状态下点一类 = 只看这一类', () => {
    assert.deepEqual(toggleKind([], 'task'), ['task'])
  })

  test('已选的再点移出；移空回到全部', () => {
    assert.deepEqual(toggleKind(['task', 'doc'], 'task'), ['doc'])
    assert.deepEqual(toggleKind(['task'], 'task'), [])
  })

  test('加入时按固定顺序排；凑齐六类也回到全部', () => {
    assert.deepEqual(toggleKind(['chat'], 'doc'), ['doc', 'chat'])
    assert.deepEqual(toggleKind(['doc', 'chat'], 'message'), ['doc', 'message', 'chat'])
    assert.deepEqual(toggleKind(['doc', 'task', 'confirm', 'session', 'message'], 'chat'), [])
    // 只差「用户追加」一类时，补上它同样回到全部
    assert.deepEqual(toggleKind(['doc', 'task', 'confirm', 'session', 'chat'], 'message'), [])
  })

  test('六类的标签与顺序是完整的', () => {
    assert.deepEqual([...SEARCH_KIND_ORDER], ['doc', 'task', 'confirm', 'session', 'message', 'chat'])
    for (const k of SEARCH_KIND_ORDER) {
      assert.ok(SEARCH_KIND_LABEL[k])
      assert.ok(SEARCH_KIND_TONE[k])
      assert.ok(SEARCH_KIND_HINT[k])
    }
    assert.equal(SEARCH_KIND_LABEL.message, '用户追加')
  })
})

describe('searchContextFromRoute / scopeParams / availableScopes', () => {
  test('项目页读项目编号，任务页 / 文档页读会话，会话页读 ?wf=', () => {
    assert.deepEqual(searchContextFromRoute({ params: { projectId: '12' } }), { projectId: 12, workflowId: '' })
    assert.deepEqual(searchContextFromRoute({ params: { workflowId: 'wf-a' } }), { projectId: 0, workflowId: 'wf-a' })
    assert.deepEqual(searchContextFromRoute({ params: {}, query: { wf: 'wf-b' } }), { projectId: 0, workflowId: 'wf-b' })
    assert.deepEqual(searchContextFromRoute({ params: { projectId: '3', workflowId: 'wf-c' } }), { projectId: 3, workflowId: 'wf-c' })
  })

  test('会话页（首页）以侧栏选中的会话为准；只有深链刚到、目标还没选中（pending）时以地址为准；什么都没选中才退回地址；别的页面不借用选中的会话', () => {
    assert.deepEqual(searchContextFromRoute({ name: 'home', params: {}, query: {} }, 'wf-sel'), { projectId: 0, workflowId: 'wf-sel' })
    // 会话有了自己的地址（#353 C1）：刚点了另一张会话卡片、地址还没来得及改的那一瞬间，地址是旧的，选中的才是用户正在看的
    assert.deepEqual(searchContextFromRoute({ name: 'home', params: {}, query: { wf: 'wf-url' } }, 'wf-sel'), { projectId: 0, workflowId: 'wf-sel' })
    // 深链刚到（冷打开 /?wf=X）：选中的只是占位的默认会话，目标以地址为准
    assert.deepEqual(searchContextFromRoute({ name: 'home', params: {}, query: { wf: 'wf-url' } }, 'wf-sel', 'wf-url'), { projectId: 0, workflowId: 'wf-url' })
    // 还什么都没选中：退回地址里的 wf
    assert.deepEqual(searchContextFromRoute({ name: 'home', params: {}, query: { wf: 'wf-url' } }, ''), { projectId: 0, workflowId: 'wf-url' })
    assert.deepEqual(searchContextFromRoute({ name: 'home' }, '  wf-sel  '), { projectId: 0, workflowId: 'wf-sel' })
    assert.deepEqual(searchContextFromRoute({ name: 'home' }), { projectId: 0, workflowId: '' })
    // 项目页、群聊页、任务清单页（没带会话）上，选中的会话与页面无关
    assert.deepEqual(searchContextFromRoute({ name: 'projects', params: { projectId: '9' } }, 'wf-sel'), { projectId: 9, workflowId: '' })
    assert.deepEqual(searchContextFromRoute({ name: 'group', params: { groupId: 'g1' } }, 'wf-sel'), { projectId: 0, workflowId: '' })
    assert.deepEqual(searchContextFromRoute({ name: 'work', params: {} }, 'wf-sel'), { projectId: 0, workflowId: '' })
    assert.deepEqual(searchContextFromRoute({ name: 'work', params: { workflowId: 'wf-p' } }, 'wf-sel'), { projectId: 0, workflowId: 'wf-p' })
  })

  test('数组参数取第一个；非法项目编号当作没有', () => {
    assert.deepEqual(searchContextFromRoute({ params: { workflowId: ['wf-a', 'x'] } }), { projectId: 0, workflowId: 'wf-a' })
    assert.deepEqual(searchContextFromRoute({ params: { projectId: 'abc' } }), { projectId: 0, workflowId: '' })
    assert.deepEqual(searchContextFromRoute({ params: { projectId: '0' } }), { projectId: 0, workflowId: '' })
    assert.deepEqual(searchContextFromRoute({ params: { projectId: '-4' } }), { projectId: 0, workflowId: '' })
    assert.deepEqual(searchContextFromRoute({}), { projectId: 0, workflowId: '' })
  })

  test('范围选择落到请求参数；上下文里没有的范围按「全部」处理', () => {
    const ctx = { projectId: 5, workflowId: 'wf-a' }
    assert.deepEqual(scopeParams('all', ctx), {})
    assert.deepEqual(scopeParams('project', ctx), { project_id: 5 })
    assert.deepEqual(scopeParams('workflow', ctx), { workflow_id: 'wf-a' })
    assert.deepEqual(scopeParams('project', { projectId: 0, workflowId: 'wf-a' }), {})
    assert.deepEqual(scopeParams('workflow', { projectId: 5, workflowId: '' }), {})
  })

  test('能选的范围：「全部」永远第一', () => {
    assert.deepEqual(availableScopes({ projectId: 0, workflowId: '' }), ['all'])
    assert.deepEqual(availableScopes({ projectId: 1, workflowId: '' }), ['all', 'project'])
    assert.deepEqual(availableScopes({ projectId: 1, workflowId: 'wf' }), ['all', 'project', 'workflow'])
  })

  test('searchScopeKey：「全部」与页面无关，项目 / 会话范围随各自的编号变；范围在这个页面里不成立时等同「全部」', () => {
    const none = { projectId: 0, workflowId: '' }
    const p7 = { projectId: 7, workflowId: '' }
    const p8 = { projectId: 8, workflowId: '' }
    const wfA = { projectId: 0, workflowId: 'wf-a' }
    const wfB = { projectId: 0, workflowId: 'wf-b' }
    assert.equal(searchScopeKey('all', none), searchScopeKey('all', p7))
    assert.equal(searchScopeKey('all', wfA), 'all')
    assert.notEqual(searchScopeKey('project', p7), searchScopeKey('project', p8))
    assert.notEqual(searchScopeKey('workflow', wfA), searchScopeKey('workflow', wfB))
    assert.notEqual(searchScopeKey('project', p7), searchScopeKey('all', p7))
    assert.notEqual(searchScopeKey('workflow', wfA), searchScopeKey('all', wfA))
    // 选的是「当前项目」但这个页面没有项目：实际按全部搜，换到这样的页面不需要重搜
    assert.equal(searchScopeKey('project', none), searchScopeKey('all', none))
    assert.equal(searchScopeKey('workflow', p7), searchScopeKey('all', p7))
  })
})

describe('searchHitTarget', () => {
  test('文档交给 openDoc，带上所属项目；缺会话或路径就没有落点', () => {
    assert.deepEqual(searchHitTarget(hit({ kind: 'doc', workflow_id: 'wf-a', path: 'design/x.md', project_id: 3 })), {
      type: 'doc',
      workflowId: 'wf-a',
      path: 'design/x.md',
      projectId: 3,
    })
    assert.deepEqual(searchHitTarget(hit({ kind: 'doc', workflow_id: 'wf-a', path: 'a.md' })), { type: 'doc', workflowId: 'wf-a', path: 'a.md' })
    assert.deepEqual(searchHitTarget(hit({ kind: 'doc', workflow_id: '', path: 'a.md' })), { type: 'none' })
    assert.deepEqual(searchHitTarget(hit({ kind: 'doc', workflow_id: 'wf-a', path: '' })), { type: 'none' })
  })

  test('任务、确认项、会话轮次与正文引用用同一套深链', () => {
    assert.deepEqual(searchHitTarget(hit({ kind: 'task', workflow_id: 'wf-a', seq: 36 })), { type: 'href', href: '/work/wf-a?seq=36' })
    assert.deepEqual(searchHitTarget(hit({ kind: 'confirm', workflow_id: 'wf-a', seq: 23 })), { type: 'href', href: '/?wf=wf-a&q=Q23' })
    assert.deepEqual(searchHitTarget(hit({ kind: 'session', workflow_id: 'wf-a', ref: 'sess-1' })), { type: 'href', href: '/?wf=wf-a&s=sess-1' })
  })

  test('会话编号里的特殊字符要编码', () => {
    assert.deepEqual(searchHitTarget(hit({ kind: 'task', workflow_id: 'wf a/b', seq: 1 })), { type: 'href', href: '/work/wf%20a%2Fb?seq=1' })
  })

  test('群消息进到所在的群', () => {
    assert.deepEqual(searchHitTarget(hit({ kind: 'chat', conversation_id: 'conv-1' })), { type: 'href', href: '/group/conv-1' })
    assert.deepEqual(searchHitTarget(hit({ kind: 'chat', conversation_id: '' })), { type: 'none' })
  })

  test('用户追加进到它所属的会话页（编号不是会话号，不能拿 ref 当会话）；没有会话就没地方可去', () => {
    assert.deepEqual(searchHitTarget(hit({ kind: 'message', workflow_id: 'wf-a', ref: '12' })), { type: 'href', href: '/?wf=wf-a' })
    assert.deepEqual(searchHitTarget(hit({ kind: 'message', workflow_id: 'wf a/b', ref: '12' })), { type: 'href', href: '/?wf=wf%20a%2Fb' })
    assert.deepEqual(searchHitTarget(hit({ kind: 'message', workflow_id: '', ref: '12' })), { type: 'none' })
  })

  test('缺关键字段的旧数据不会产生坏链接', () => {
    assert.deepEqual(searchHitTarget(hit({ kind: 'task', workflow_id: 'wf-a' })), { type: 'none' })
    assert.deepEqual(searchHitTarget(hit({ kind: 'confirm', seq: 3 })), { type: 'none' })
    assert.deepEqual(searchHitTarget(hit({ kind: 'session', workflow_id: 'wf-a', ref: '' })), { type: 'none' })
  })
})

describe('hitHeadline / hitMeta', () => {
  test('任务带 #N、确认项带 Q<N>；没有标题时给兜底', () => {
    assert.equal(hitHeadline(hit({ kind: 'task', seq: 12, title: '导出' })), '#12 导出')
    assert.equal(hitHeadline(hit({ kind: 'confirm', seq: 9, title: '同意吗' })), 'Q9 同意吗')
    assert.equal(hitHeadline(hit({ kind: 'doc', title: '', path: 'a/b.md' })), 'a/b.md')
    assert.equal(hitHeadline(hit({ kind: 'doc', title: '  ', path: '' })), '（无标题文档）')
    assert.equal(hitHeadline(hit({ kind: 'session', title: '' })), '（会话）')
    assert.equal(hitHeadline(hit({ kind: 'chat', title: '协作群' })), '协作群')
    assert.equal(hitHeadline(hit({ kind: 'task', title: '', seq: 0 })), '（无标题任务）')
  })

  test('用户追加带「追加 #N」（N 就是智能体读到的追加编号）；没有标题时给兜底', () => {
    assert.equal(hitHeadline(hit({ kind: 'message', ref: '12', title: '把按钮挪到右上角' })), '追加 #12 把按钮挪到右上角')
    assert.equal(hitHeadline(hit({ kind: 'message', ref: '12', title: '  ' })), '追加 #12 （追加）')
    assert.equal(hitHeadline(hit({ kind: 'message', ref: '', title: '只有正文' })), '只有正文')
  })

  test('用户追加的说明行：状态在前、所属会话在后；没见过的状态原样写出', () => {
    assert.deepEqual(hitMeta(hit({ kind: 'message', status: 'acked', workflow_id: 'wf-a' })), ['已确认', 'wf-a'])
    assert.deepEqual(hitMeta(hit({ kind: 'message', status: 'delivered', workflow_id: 'wf-a' })), ['已读取，未确认', 'wf-a'])
    assert.deepEqual(hitMeta(hit({ kind: 'message', status: 'expired' })), ['已过期'])
    assert.deepEqual(hitMeta(hit({ kind: 'message', status: 'weird', workflow_id: 'wf-a', archived: true })), ['weird', 'wf-a', '已归档'])
  })

  test('说明行：文档路径（与标题不同才写）、任务状态、发送者；已归档总是标出', () => {
    assert.deepEqual(hitMeta(hit({ kind: 'doc', title: '设计', path: 'design/a.md' })), ['design/a.md'])
    assert.deepEqual(hitMeta(hit({ kind: 'doc', title: 'a.md', path: 'a.md' })), [])
    assert.deepEqual(hitMeta(hit({ kind: 'task', status: 'doing' })), ['进行中'])
    assert.deepEqual(hitMeta(hit({ kind: 'task', status: 'weird' })), ['weird'])
    assert.deepEqual(hitMeta(hit({ kind: 'chat', actor: 'human:user' })), ['human:user'])
    assert.deepEqual(hitMeta(hit({ kind: 'session', workflow_id: 'wf-a', archived: true })), ['wf-a', '已归档'])
  })
})

describe('splitHighlight', () => {
  test('英文不区分大小写，保留原文的大小写', () => {
    assert.deepEqual(splitHighlight('The Ledger and the ledger', ['ledger']), [
      { text: 'The ', hit: false },
      { text: 'Ledger', hit: true },
      { text: ' and the ', hit: false },
      { text: 'ledger', hit: true },
    ])
  })

  test('汉字按词高亮，多个词各自标出', () => {
    assert.deepEqual(splitHighlight('迁移方案已经确认，下周开始迁移', ['迁移', '确认']), [
      { text: '迁移', hit: true },
      { text: '方案已经', hit: false },
      { text: '确认', hit: true },
      { text: '，下周开始', hit: false },
      { text: '迁移', hit: true },
    ])
  })

  test('重叠与相邻的命中并成一段', () => {
    assert.deepEqual(splitHighlight('abcdef', ['abc', 'cde']), [
      { text: 'abcde', hit: true },
      { text: 'f', hit: false },
    ])
    assert.deepEqual(splitHighlight('abab', ['ab']), [{ text: 'abab', hit: true }])
  })

  test('没有检索词或没有命中就原样返回；空文本返回空数组', () => {
    assert.deepEqual(splitHighlight('hello', []), [{ text: 'hello', hit: false }])
    assert.deepEqual(splitHighlight('hello', undefined), [{ text: 'hello', hit: false }])
    assert.deepEqual(splitHighlight('hello', ['zzz']), [{ text: 'hello', hit: false }])
    assert.deepEqual(splitHighlight('hello', ['']), [{ text: 'hello', hit: false }])
    assert.deepEqual(splitHighlight('', ['a']), [])
  })

  test('小写后长度会变的字符没法按位置对齐：宁可不高亮', () => {
    assert.deepEqual(splitHighlight('İstanbul', ['stanbul']), [{ text: 'İstanbul', hit: false }])
  })

  test('检索词里的正则符号按字面处理', () => {
    assert.deepEqual(splitHighlight('a.b*c', ['.b*']), [
      { text: 'a', hit: false },
      { text: '.b*', hit: true },
      { text: 'c', hit: false },
    ])
  })
})

describe('searchTime', () => {
  const now = Date.parse('2026-10-26T12:00:00Z')
  test('一周内按相对时间，更早写日期', () => {
    assert.equal(searchTime('2026-10-26T11:59:40Z', now), '刚刚')
    assert.equal(searchTime('2026-10-26T11:30:00Z', now), '30 分钟前')
    assert.equal(searchTime('2026-10-26T07:00:00Z', now), '5 小时前')
    assert.equal(searchTime('2026-10-23T12:00:00Z', now), '3 天前')
    assert.match(searchTime('2026-09-01T12:00:00Z', now), /^2026-09-0[12]$/)
  })

  test('未来时间与解析不了的输入不抛错', () => {
    assert.equal(searchTime('2026-10-27T00:00:00Z', now), '刚刚')
    assert.equal(searchTime('', now), '')
    assert.equal(searchTime(undefined, now), '')
    assert.equal(searchTime('not-a-date', now), '')
  })
})

describe('isAbortError / searchErrorText', () => {
  test('取消请求不算失败', () => {
    assert.equal(isAbortError({ code: 'ERR_CANCELED' }), true)
    assert.equal(isAbortError({ name: 'CanceledError' }), true)
    assert.equal(isAbortError({ name: 'AbortError' }), true)
    assert.equal(isAbortError(new Error('x')), false)
    assert.equal(isAbortError(null), false)
    assert.equal(isAbortError(undefined), false)
  })

  test('优先用服务端的说明，其次按网络错误归类，最后兜底', () => {
    assert.equal(searchErrorText({ response: { data: { error: '检索词太长' } } }), '检索词太长')
    assert.equal(searchErrorText({ response: { data: { message: ' 稍后再试 ' } } }), '稍后再试')
    assert.equal(searchErrorText({ code: 'ECONNABORTED', message: 'timeout of 15000ms exceeded' }), '搜索超时：换更具体的词或缩小范围再试')
    assert.equal(searchErrorText({ message: 'Network Error' }), '网络连接失败，请检查网络后重试')
    assert.equal(searchErrorText({ response: { data: { error: '   ' } } }), '搜索失败，请稍后再试')
    assert.equal(searchErrorText(null), '搜索失败，请稍后再试')
    assert.equal(searchErrorText('boom'), '搜索失败，请稍后再试')
  })
})

describe('unavailableText / buildProgressText', () => {
  test('只有「手动关闭」时才提供打开按钮', () => {
    assert.equal(unavailableText('disabled').canEnable, true)
    assert.equal(unavailableText('env_off').canEnable, false)
    assert.match(unavailableText('env_off').hint, /RELAYMESH_SEARCH_INDEX/)
    assert.equal(unavailableText('unsupported', 'no fts5').canEnable, false)
    assert.match(unavailableText('unsupported', 'no fts5').hint, /no fts5/)
    assert.equal(unavailableText('whatever').canEnable, false)
  })

  test('回填进度只列没完成的类型', () => {
    assert.equal(
      buildProgressText([
        { kind: 'doc', indexed: 10, source: 10, ready_at: 123 },
        { kind: 'task', indexed: 3, source: 40, ready_at: 0 },
        { kind: 'chat', indexed: 0, source: 7, ready_at: 0 },
      ]),
      '任务 3/40 · 群消息 0/7'
    )
    assert.equal(buildProgressText([{ kind: 'doc', indexed: 1, source: 1, ready_at: 5 }]), '')
    assert.equal(buildProgressText(undefined), '')
  })
})

describe('isSearchShortcut / shortcutOptedOut', () => {
  const key = (over: Partial<Parameters<typeof isSearchShortcut>[0]>) => ({ key: 'k', ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, ...over })

  test('Ctrl+K 与 ⌘K 触发，大小写不敏感', () => {
    assert.equal(isSearchShortcut(key({ ctrlKey: true })), true)
    assert.equal(isSearchShortcut(key({ metaKey: true })), true)
    assert.equal(isSearchShortcut(key({ ctrlKey: true, key: 'K' })), true)
  })

  test('单独的 K、别的修饰键组合、别的字母都不触发', () => {
    assert.equal(isSearchShortcut(key({})), false)
    assert.equal(isSearchShortcut(key({ ctrlKey: true, altKey: true })), false)
    assert.equal(isSearchShortcut(key({ ctrlKey: true, shiftKey: true })), false)
    assert.equal(isSearchShortcut(key({ ctrlKey: true, key: 'j' })), false)
    assert.equal(isSearchShortcut(key({ ctrlKey: true, key: 'Control' })), false)
  })

  test('输入法组词中的按键不触发（isComposing / keyCode 229）', () => {
    assert.equal(isSearchShortcut({ ...key({ ctrlKey: true }), isComposing: true }), false)
    assert.equal(isSearchShortcut({ ...key({ ctrlKey: true }), keyCode: 229 }), false)
    assert.equal(isSearchShortcut({ ...key({ ctrlKey: true }), keyCode: 75 }), true)
  })

  test('终端与显式关闭的区域让路，别的地方不让', () => {
    const selectors: string[] = []
    const inside = { closest: (s: string) => { selectors.push(s); return {} } }
    const outside = { closest: () => null }
    assert.equal(shortcutOptedOut(inside), true)
    assert.match(selectors[0], /\.xterm/)
    assert.match(selectors[0], /data-global-shortcuts="off"/)
    assert.equal(shortcutOptedOut(outside), false)
    assert.equal(shortcutOptedOut(null), false)
    assert.equal(shortcutOptedOut({}), false)
  })
})

describe('页面搜索走全文索引（#266 / 1c）', () => {
  test('接入清单用界面上的名字、按服务端给的顺序写出来', () => {
    assert.equal(pageSearchWiredText(['docs']), '已接入的页面：文档')
    assert.equal(pageSearchWiredText(['docs', 'conversation']), '已接入的页面：文档、会话与群聊的搜索面板')
    assert.equal(pageSearchWiredText(['conversation', 'docs']), '已接入的页面：会话与群聊的搜索面板、文档')
    assert.equal(pageSearchWiredText(['work_items']), '已接入的页面：任务页')
    assert.equal(pageSearchWiredText(['work_items', 'docs']), '已接入的页面：任务页、文档')
  })

  test('没有页面接入时照实说「暂无」，不装作已经接入', () => {
    for (const none of [[], undefined]) {
      const text = pageSearchWiredText(none)
      assert.match(text, /暂无/)
      assert.doesNotMatch(text, /已接入的页面：文档/)
    }
  })

  test('清单里服务端新增、界面还没起名的页面代码原样显示，不丢也不报错', () => {
    assert.equal(pageSearchWiredText(['docs', 'brand_new']), '已接入的页面：文档、brand_new')
  })

  test('界面名字表与服务端清单（work_items / docs / conversation）逐项对上', () => {
    assert.deepEqual(Object.keys(PAGE_SEARCH_LABEL).sort(), ['conversation', 'docs', 'work_items'])
    assert.equal(PAGE_SEARCH_LABEL.work_items, '任务页')
    assert.equal(PAGE_SEARCH_LABEL.docs, '文档')
    assert.equal(PAGE_SEARCH_LABEL.conversation, '会话与群聊的搜索面板')
  })

  test('状态补齐：服务端没带两个字段（旧版本）→ 开关按「开」、清单为空数组', () => {
    const st = normalizeIndexStatus({ enabled: true, available: true, building: false, rebuilding: false, kinds: [] })
    assert.equal(st.page_index, true)
    assert.deepEqual(st.page_index_pages, [])
    assert.equal(st.enabled, true)
  })

  test('状态补齐：关着就是关着，清单原样保留（丢掉非字符串项）', () => {
    const st = normalizeIndexStatus({ page_index: false, page_index_pages: ['conversation', 7, null, 'docs'] })
    assert.equal(st.page_index, false)
    assert.deepEqual(st.page_index_pages, ['conversation', 'docs'])
  })

  test('状态补齐：null / 非数组的清单不会让界面崩', () => {
    assert.deepEqual(normalizeIndexStatus(null).page_index_pages, [])
    assert.deepEqual(normalizeIndexStatus(undefined).page_index_pages, [])
    assert.deepEqual(normalizeIndexStatus({ page_index_pages: 'docs' }).page_index_pages, [])
    assert.equal(normalizeIndexStatus({ page_index: 'false' }).page_index, true)
  })
})
