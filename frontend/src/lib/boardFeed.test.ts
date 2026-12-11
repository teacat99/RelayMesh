// 运行：pnpm --dir frontend run test:unit
// 会话页任务清单的「按任务板」缓存与条件请求（#365 二期 S2 / S2a）的纯逻辑。接线（store / docNavClient / api）见 switchFetch.test.ts，
// 服务端「同板同 ETag、跨板不会 304」见 internal/api/work_items_board_etag_test.go，端到端见 scripts/e2e-terminal/e2e/switch-board.mjs。
import { beforeEach, describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { cacheStatsSnapshot, resetCacheStats } from './cacheStats'
import { createBoardFeed, type BoardFeed, type FeedFetchPlan, type FeedPlan } from './boardFeed'

interface Item {
  id: number
  title: string
}
interface Link {
  id: number
}

const items = (...ids: number[]): Item[] => ids.map(id => ({ id, title: `t${id}` }))
const links = (...ids: number[]): Link[] => ids.map(id => ({ id }))

function makeClock(start = 1_000_000) {
  let t = start
  return { clock: () => t, advance: (ms: number) => (t += ms) }
}

function makeFeed(over: { maxBoards?: number; maxAnchors?: number; maxWorkflows?: number; name?: string } = {}) {
  const c = makeClock()
  const feed = createBoardFeed<Item, Link>({
    ttlMs: 60_000,
    maxBoards: over.maxBoards ?? 3,
    maxAnchors: over.maxAnchors,
    maxWorkflows: over.maxWorkflows ?? 64,
    clock: c.clock,
    name: over.name,
  })
  return { feed, ...c }
}

type Feed = BoardFeed<Item, Link>

/** 取一个需要请求的计划；拿到的是命中就让测试失败。 */
function mustFetch(plan: FeedPlan<Item, Link>): FeedFetchPlan<Item, Link> {
  assert.equal(plan.kind, 'fetch', '这里应当需要发请求')
  return plan as FeedFetchPlan<Item, Link>
}

/** 一次完整的「问 → 200 → 登记」。 */
function load200(feed: Feed, wf: string, boardKey: string, etag: string, its: Item[], lks: Link[]) {
  const plan = mustFetch(feed.plan(wf, false))
  return feed.settle(wf, plan, { kind: 'full', boardKey, etag, items: its, links: lks })
}

beforeEach(() => resetCacheStats())

describe('按板缓存：命中 / 复制 / 对应关系', () => {
  it('第一次没有任何记录：要请求，且没有可用的锚', () => {
    const { feed } = makeFeed()
    const plan = mustFetch(feed.plan('wf-a', false))
    assert.equal(plan.anchor, null)
    assert.equal(feed.boardOf('wf-a'), undefined)
  })

  it('取回来之后同一个工作流再问就命中，拿到的是拷贝，随便改不会污染缓存', () => {
    const { feed } = makeFeed()
    const first = load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1, 2), links(10))
    assert.equal(first.fromAnchor, false)
    assert.deepEqual(first.items, items(1, 2))
    const hit = feed.plan('wf-a', false)
    assert.equal(hit.kind, 'hit')
    if (hit.kind !== 'hit') return
    assert.equal(hit.boardKey, 'p1')
    assert.deepEqual(hit.items, items(1, 2))
    assert.deepEqual(hit.links, links(10))
    hit.items.push({ id: 99, title: 'x' })
    hit.links.length = 0
    const again = feed.plan('wf-a', false)
    assert.equal(again.kind, 'hit')
    if (again.kind !== 'hit') return
    assert.deepEqual(again.items, items(1, 2), '改了拿到的数组，缓存里的不能跟着变')
    assert.deepEqual(again.links, links(10))
  })

  it('同板的另一个工作流：对应关系已知（noteBoard）就直接命中，一个清单请求都不发', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    feed.noteBoard('wf-b', 'p1')
    const hit = feed.plan('wf-b', false)
    assert.equal(hit.kind, 'hit')
    assert.equal(feed.boardOf('wf-b'), 'p1')
  })

  it('noteBoard 忽略空的工作流 / 空的板（旧服务端不带 board_key）', () => {
    const { feed } = makeFeed()
    feed.noteBoard('', 'p1')
    feed.noteBoard('wf-a', '')
    assert.equal(feed.boardOf('wf-a'), undefined)
    assert.equal(feed.boardOf(''), undefined)
  })

  it('不同的板互不影响：另一张板的工作流不会命中这一张的缓存', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    load200(feed, 'wf-x', 'w:wf-x', 'W/"ex"', items(7), links(70))
    const hitA = feed.plan('wf-a', false)
    const hitX = feed.plan('wf-x', false)
    assert.ok(hitA.kind === 'hit' && hitA.items[0].id === 1)
    assert.ok(hitX.kind === 'hit' && hitX.items[0].id === 7)
  })

  it('没有 board_key 的完整响应（旧服务端）：照常返回，但不登记对应关系 / 缓存 / 锚，下次仍要请求', () => {
    const { feed } = makeFeed()
    const settled = load200(feed, 'wf-a', '', 'W/"e1"', items(1), links())
    assert.deepEqual(settled.items, items(1))
    assert.equal(feed.boardOf('wf-a'), undefined)
    const next = mustFetch(feed.plan('wf-a', false))
    assert.equal(next.anchor, null)
  })

  it('完整响应原样返回（不是拷贝），304 返回锚里那份的拷贝', () => {
    const { feed } = makeFeed()
    const its = items(1)
    const first = load200(feed, 'wf-a', 'p1', 'W/"e1"', its, links())
    assert.equal(first.items, its)
    const plan = mustFetch(feed.plan('wf-a', true))
    assert.ok(plan.anchor)
    const settled = feed.settle('wf-a', plan, { kind: 'notModified' })
    assert.equal(settled.fromAnchor, true)
    assert.deepEqual(settled.items, items(1))
    assert.notEqual(settled.items, plan.anchor?.items, '复用锚的内容时给拷贝，页面改它不会改到锚')
  })
})

describe('静默刷新与有效期', () => {
  it('静默刷新（服务端事件触发）不读缓存，但仍带这张板的锚做条件请求', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    const plan = mustFetch(feed.plan('wf-a', true))
    assert.equal(plan.anchor?.boardKey, 'p1')
    assert.equal(plan.anchor?.etag, 'W/"e1"')
  })

  it('过了有效期就不命中，但锚还在：条件请求没变回 304，复用并重新记下一个有效期', () => {
    const { feed, advance } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1, 2), links())
    advance(60_001)
    const plan = mustFetch(feed.plan('wf-a', false))
    assert.equal(plan.anchor?.etag, 'W/"e1"')
    const settled = feed.settle('wf-a', plan, { kind: 'notModified' })
    assert.deepEqual(settled.items, items(1, 2))
    advance(30_000)
    assert.equal(feed.plan('wf-a', false).kind, 'hit', '304 之后按这次请求的时刻重新计 60 秒')
  })

  it('有效期恰好等于上限仍命中，多 1 毫秒就不命中（对应关系与缓存同一个口径）', () => {
    const { feed, advance } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    advance(60_000)
    assert.equal(feed.plan('wf-a', false).kind, 'hit')
    advance(1)
    assert.equal(feed.plan('wf-a', false).kind, 'fetch')
  })

  it('对应关系比缓存旧：缓存是新的、但「这个工作流在这张板」的记录已超过有效期，不命中（目录归属可能改过）', () => {
    const { feed, advance } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    feed.noteBoard('wf-b', 'p1') // 记录时刻 T0
    advance(50_000)
    // wf-a 触发的刷新把 p1 的缓存更新到了 T0+50s
    const refresh = mustFetch(feed.plan('wf-a', true))
    feed.settle('wf-a', refresh, { kind: 'full', boardKey: 'p1', etag: 'W/"e2"', items: items(1, 2), links: links() })
    advance(15_000) // T0+65s：缓存才 15 秒，wf-b 的记录已 65 秒
    assert.equal(feed.plan('wf-a', false).kind, 'hit', 'wf-a 的记录是 T0+50s 刚确认的')
    const plan = mustFetch(feed.plan('wf-b', false))
    assert.equal(plan.anchor?.boardKey, 'p1', '记录过期只是不信它能直接命中，选锚还用它')
  })

  it('304 但这次请求没带过条件：是接线错误，抛出来而不是悄悄用空数据', () => {
    const { feed } = makeFeed()
    const plan = mustFetch(feed.plan('wf-a', false))
    assert.throws(() => feed.settle('wf-a', plan, { kind: 'notModified' }), /304/)
  })

  it('响应没有 ETag：不留锚（留了也发不出条件请求），缓存照常命中', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', '', items(1), links())
    assert.equal(feed.plan('wf-a', false).kind, 'hit')
    const silent = mustFetch(feed.plan('wf-a', true))
    assert.equal(silent.anchor, null)
  })
})

describe('锚的选择（S2a）', () => {
  it('还不知道这个工作流在哪张板：猜「最近用过的那张板」的锚；ETag 相同回 304 就确认它在这张板上', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1, 2), links(10))
    const plan = mustFetch(feed.plan('wf-b', false))
    assert.equal(plan.anchor?.boardKey, 'p1')
    const settled = feed.settle('wf-b', plan, { kind: 'notModified' })
    assert.equal(settled.boardKey, 'p1')
    assert.deepEqual(settled.items, items(1, 2))
    assert.equal(feed.boardOf('wf-b'), 'p1')
    assert.equal(feed.plan('wf-b', false).kind, 'hit')
  })

  it('猜错了（实际在另一张板）：200 完整响应，登记到它真正的板，原来那张板的缓存与锚不受影响', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    const plan = mustFetch(feed.plan('wf-c', false))
    assert.equal(plan.anchor?.boardKey, 'p1')
    const settled = feed.settle('wf-c', plan, { kind: 'full', boardKey: 'w:wf-c', etag: 'W/"ec"', items: items(5), links: links() })
    assert.equal(settled.fromAnchor, false)
    assert.equal(feed.boardOf('wf-c'), 'w:wf-c')
    const a = feed.plan('wf-a', false)
    assert.ok(a.kind === 'hit' && a.items[0].id === 1)
  })

  it('已知这个工作流在哪张板（哪怕记录过期）：用那张板的锚，不是最近用过的那张', () => {
    const { feed, advance } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    load200(feed, 'wf-x', 'w:wf-x', 'W/"ex"', items(7), links())
    advance(61_000)
    const plan = mustFetch(feed.plan('wf-a', false))
    assert.equal(plan.anchor?.boardKey, 'p1', '最近用过的是 wf-x 的板，但 wf-a 已知在 p1')
  })

  it('每张板只留最近一次的锚：新的 200 顶掉旧的', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    // 事件触发的静默刷新：内容变了，服务端回 200 和新的 ETag
    const refresh = mustFetch(feed.plan('wf-a', true))
    feed.settle('wf-a', refresh, { kind: 'full', boardKey: 'p1', etag: 'W/"e2"', items: items(1, 2), links: links() })
    const plan = mustFetch(feed.plan('wf-a', true))
    assert.equal(plan.anchor?.etag, 'W/"e2"')
    assert.deepEqual(plan.anchor?.items, items(1, 2))
  })

  it('留下的锚是拷贝：调用方改了原数组不影响锚', () => {
    const { feed } = makeFeed()
    const its = items(1, 2)
    load200(feed, 'wf-a', 'p1', 'W/"e1"', its, links())
    its.push({ id: 3, title: 'late' })
    const plan = mustFetch(feed.plan('wf-a', true))
    assert.deepEqual(plan.anchor?.items, items(1, 2))
  })
})

describe('失效（事件 / 重连 / 本页写入）', () => {
  it('带板的失效只作废那张板：别的板照常命中，这张板的锚还在，下次条件请求', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    load200(feed, 'wf-x', 'w:wf-x', 'W/"ex"', items(7), links())
    feed.invalidate('server-event', 'p1')
    assert.equal(feed.plan('wf-x', false).kind, 'hit')
    const plan = mustFetch(feed.plan('wf-a', false))
    assert.equal(plan.anchor?.etag, 'W/"e1"')
  })

  it('不带板的失效（重连 / 旧服务端的事件）作废所有板；对应关系只留作猜锚，不再命中', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    load200(feed, 'wf-x', 'w:wf-x', 'W/"ex"', items(7), links())
    feed.invalidate('reconnect')
    assert.equal(feed.plan('wf-a', false).kind, 'fetch')
    assert.equal(feed.plan('wf-x', false).kind, 'fetch')
    assert.equal(feed.boardOf('wf-a'), 'p1', '记录还在，只用来选锚')
  })

  it('重连之后 p1 又被同板的另一个工作流取回来了：没重新确认过对应关系的 wf-a 仍不命中（断线期间它可能换了板）', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    feed.invalidate('reconnect')
    load200(feed, 'wf-b', 'p1', 'W/"e2"', items(1, 2), links()) // p1 的缓存现在是新鲜的
    assert.equal(feed.plan('wf-b', false).kind, 'hit')
    const stale = mustFetch(feed.plan('wf-a', false))
    assert.equal(stale.anchor?.boardKey, 'p1', '只拿它猜锚：问服务端，ETag 一致才算确认')
  })

  it('不带板的失效之后：条件请求 304 重新确认对应关系，又能命中', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    feed.invalidate('reconnect')
    const plan = mustFetch(feed.plan('wf-a', false))
    assert.equal(plan.anchor?.boardKey, 'p1')
    feed.settle('wf-a', plan, { kind: 'notModified' })
    assert.equal(feed.plan('wf-a', false).kind, 'hit')
  })

  it('在途请求遇到针对自己这张板的失效：回来的这份给页面用，但不进缓存（它不是最新的）；锚照更新', () => {
    const { feed } = makeFeed()
    const plan = mustFetch(feed.plan('wf-a', false))
    feed.invalidate('server-event', 'p1')
    const settled = feed.settle('wf-a', plan, { kind: 'full', boardKey: 'p1', etag: 'W/"e1"', items: items(1), links: links() })
    assert.deepEqual(settled.items, items(1))
    assert.equal(feed.plan('wf-a', false).kind, 'fetch', '请求发出之后这张板又变了，这一份不能当最新的')
    const next = mustFetch(feed.plan('wf-a', false))
    assert.equal(next.anchor?.etag, 'W/"e1"', '锚只用来问服务端「变了吗」，服务端说了算')
  })

  it('在途请求遇到别的板的失效：不受影响，照常记下', () => {
    const { feed } = makeFeed()
    const plan = mustFetch(feed.plan('wf-a', false))
    feed.invalidate('server-event', 'w:wf-x')
    feed.settle('wf-a', plan, { kind: 'full', boardKey: 'p1', etag: 'W/"e1"', items: items(1), links: links() })
    assert.equal(feed.plan('wf-a', false).kind, 'hit')
  })

  it('在途请求遇到不带板的失效：同样不进缓存', () => {
    const { feed } = makeFeed()
    const plan = mustFetch(feed.plan('wf-a', false))
    feed.invalidate('reconnect')
    feed.settle('wf-a', plan, { kind: 'full', boardKey: 'p1', etag: 'W/"e1"', items: items(1), links: links() })
    assert.equal(feed.plan('wf-a', false).kind, 'fetch')
  })

  it('发起时还不知道自己在哪张板，期间那张板来了事件：落到那张板上之后同样被拒绝', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    const plan = mustFetch(feed.plan('wf-b', false)) // wf-b 的板未知
    feed.invalidate('server-event', 'p1')
    const settled = feed.settle('wf-b', plan, { kind: 'full', boardKey: 'p1', etag: 'W/"e2"', items: items(1, 2), links: links() })
    assert.deepEqual(settled.items, items(1, 2))
    assert.equal(feed.plan('wf-b', false).kind, 'fetch')
    assert.equal(feed.plan('wf-a', false).kind, 'fetch', '事件之后 p1 的旧缓存也已经被作废')
  })

  it('在途的条件请求回了 304、期间这张板来了事件：给页面用锚的内容，但不进缓存', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    const plan = mustFetch(feed.plan('wf-a', true))
    feed.invalidate('server-event', 'p1')
    const settled = feed.settle('wf-a', plan, { kind: 'notModified' })
    assert.deepEqual(settled.items, items(1))
    assert.equal(feed.plan('wf-a', false).kind, 'fetch')
  })
})

describe('容量', () => {
  it('最多按 maxBoards 张板缓存：第四张板进来，最久没用的那张被挤掉（缓存与锚都是）', () => {
    const { feed } = makeFeed({ maxBoards: 3 })
    load200(feed, 'wf-1', 'p1', 'W/"1"', items(1), links())
    load200(feed, 'wf-2', 'p2', 'W/"2"', items(2), links())
    load200(feed, 'wf-3', 'p3', 'W/"3"', items(3), links())
    load200(feed, 'wf-4', 'p4', 'W/"4"', items(4), links())
    assert.equal(feed.plan('wf-1', false).kind, 'fetch')
    const plan = mustFetch(feed.plan('wf-1', false))
    assert.equal(plan.anchor, null, '最久的锚也被挤掉了')
    assert.equal(feed.plan('wf-4', false).kind, 'hit')
  })

  it('锚可以比缓存留得多（maxAnchors）：缓存被挤掉之后，没命中时仍能带着旧锚发条件请求（#365 三期 S10）', () => {
    const { feed } = makeFeed({ maxBoards: 2, maxAnchors: 4 })
    load200(feed, 'wf-1', 'p1', 'W/"1"', items(1), links())
    load200(feed, 'wf-2', 'p2', 'W/"2"', items(2), links())
    load200(feed, 'wf-3', 'p3', 'W/"3"', items(3), links())
    load200(feed, 'wf-4', 'p4', 'W/"4"', items(4), links())
    // 缓存只留最近 2 张板：wf-1 没命中，但锚还在（4 个锚）
    const plan = mustFetch(feed.plan('wf-1', false))
    assert.ok(plan.anchor, '锚没有被挤掉')
    assert.equal(plan.anchor?.etag, 'W/"1"')
    // 内容没变：304 复用锚里那份，不用整份重取
    const settled = feed.settle('wf-1', plan, { kind: 'notModified' })
    assert.equal(settled.fromAnchor, true)
    assert.deepEqual(settled.items, items(1))
    // 第五张板进来才轮到最久没用的锚被挤掉
    load200(feed, 'wf-5', 'p5', 'W/"5"', items(5), links())
    load200(feed, 'wf-6', 'p6', 'W/"6"', items(6), links())
    assert.equal(mustFetch(feed.plan('wf-2', false)).anchor, null, '超过 maxAnchors 的才被挤掉')
  })

  it('不给 maxAnchors 时锚与缓存同样多（与以前一致）', () => {
    const { feed } = makeFeed({ maxBoards: 2 })
    load200(feed, 'wf-1', 'p1', 'W/"1"', items(1), links())
    load200(feed, 'wf-2', 'p2', 'W/"2"', items(2), links())
    load200(feed, 'wf-3', 'p3', 'W/"3"', items(3), links())
    assert.equal(mustFetch(feed.plan('wf-1', false)).anchor, null)
  })

  it('「工作流 → 板」的记录最多留 maxWorkflows 条（最近用到的）', () => {
    const { feed } = makeFeed({ maxWorkflows: 2 })
    feed.noteBoard('wf-1', 'p1')
    feed.noteBoard('wf-2', 'p1')
    feed.noteBoard('wf-3', 'p1')
    assert.equal(feed.boardOf('wf-1'), undefined)
    assert.equal(feed.boardOf('wf-2'), 'p1')
    assert.equal(feed.boardOf('wf-3'), 'p1')
  })
})

describe('计数（lib/cacheStats.ts）', () => {
  it('命中、未命中（无记录 / 过期 / 世代变了）、记下与拒绝、失效原因都记在登记名下', () => {
    const { feed, advance } = makeFeed({ name: 'boardFeedTest' })
    // 无记录：对应关系未知
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links()) // 一次 empty
    assert.equal(feed.plan('wf-a', false).kind, 'hit') // 命中
    feed.invalidate('server-event', 'p1')
    mustFetch(feed.plan('wf-a', false)) // 世代变了
    feed.invalidate('reconnect')
    mustFetch(feed.plan('wf-a', false)) // 对应关系作废后：世代变了
    advance(120_000)
    load200(feed, 'wf-z', 'w:wf-z', 'W/"z"', items(9), links())
    advance(61_000)
    mustFetch(feed.plan('wf-z', false)) // 过期
    const c = cacheStatsSnapshot()['boardFeedTest']
    assert.ok(c, '登记名下应有计数')
    assert.equal(c.hit, 1)
    assert.ok(c.miss.empty >= 1, '对应关系未知算一次没命中')
    assert.ok(c.miss.epoch >= 2, '事件 / 重连之后的没命中记成世代变了')
    assert.ok(c.miss.expired >= 1, '过期记成过期')
    assert.equal(c.invalidated['server-event'], 1)
    assert.equal(c.invalidated['reconnect'], 1)
    assert.ok(c.remembered >= 2)
  })

  it('静默刷新不读缓存，也就不计入命中率', () => {
    const { feed } = makeFeed({ name: 'boardFeedSilent' })
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    const before = JSON.stringify(cacheStatsSnapshot()['boardFeedSilent'])
    mustFetch(feed.plan('wf-a', true))
    assert.equal(JSON.stringify(cacheStatsSnapshot()['boardFeedSilent']), before)
  })

  it('不给 name 就不计数', () => {
    const { feed } = makeFeed()
    load200(feed, 'wf-a', 'p1', 'W/"e1"', items(1), links())
    feed.plan('wf-a', false)
    assert.deepEqual(cacheStatsSnapshot(), {})
  })
})
