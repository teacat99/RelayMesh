// 运行：pnpm --dir frontend run test:unit
// 任务页「队列」视图（#378）：按服务端给的分段分组、段内按名次排、没有位置的任务有兜底组；请求参数与排序偏好；
// 并且对着 Go 源码核对分段列表与「下一步」个数（排序规则只定义在服务端一份，界面不再自己排）。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import {
  QUEUE_NEXT_MAX,
  QUEUE_SEGS,
  QUEUE_SEG_META,
  buildQueueGroups,
  buildTaskGroups,
  buildWorkItemListParams,
  countActiveWorkFilters,
  normalizeTaskSort,
  showQueueRank,
  type WorkItem,
  type WorkQueueEntry,
} from './workItems'

let nextId = 1
function task(over: Partial<WorkItem> = {}): WorkItem {
  const id = over.id ?? nextId++
  return {
    id,
    workflow_id: 'wf',
    seq: id,
    title: `任务 ${id}`,
    kind: 'feature',
    labels: [],
    state: 'todo',
    progress: '',
    conclusion: '',
    refs: [],
    created_by: 'human',
    created_at: '2026-12-01T08:00:00Z',
    updated_at: '2026-12-01T08:00:00Z',
    ...over,
  }
}
const at = (seg: WorkQueueEntry['seg'], rank: number, extra: Partial<WorkQueueEntry> = {}): WorkQueueEntry => ({ seg, rank, ...extra })
const ids = (rows: { item: WorkItem }[]) => rows.map(r => r.item.id)

describe('排序偏好与请求参数', () => {
  it('normalizeTaskSort：三种取值原样保留，不认识的（旧记录、被改坏的）一律回到规划顺序', () => {
    assert.equal(normalizeTaskSort('plan'), 'plan')
    assert.equal(normalizeTaskSort('recent'), 'recent')
    assert.equal(normalizeTaskSort('queue'), 'queue')
    for (const bad of [undefined, null, '', 'Queue', 'priority', 7, {}]) assert.equal(normalizeTaskSort(bad), 'plan', String(bad))
  })

  it('buildWorkItemListParams：queue 只在要的时候才带，写成 1', () => {
    assert.deepEqual(buildWorkItemListParams({ workflow_id: 'wf', queue: true }), { workflow_id: 'wf', queue: 1 })
    assert.deepEqual(buildWorkItemListParams({ workflow_id: 'wf', queue: false }), { workflow_id: 'wf' })
    assert.deepEqual(buildWorkItemListParams({ workflow_id: 'wf' }), { workflow_id: 'wf' })
  })

  it('手机「筛选」角标：排序选了队列算一条非默认条件（和「最近进展」一样）', () => {
    const base = { kind: '', closedDays: 30, showClosedWindow: false }
    assert.equal(countActiveWorkFilters({ ...base, sort: 'plan' }, 30), 0)
    assert.equal(countActiveWorkFilters({ ...base, sort: 'queue' }, 30), 1)
    assert.equal(countActiveWorkFilters({ ...base, sort: 'recent' }, 30), 1)
  })
})

describe('buildQueueGroups：分段分组', () => {
  it('分组按固定的分段顺序，空段不出现；每组带键、名称与说明；行是平铺的（不缩进、不折叠）', () => {
    const items = [
      task({ id: 1, state: 'done', queue: at('recent', 1) }),
      task({ id: 2, state: 'todo', queue: at('next', 1, { why: '缺陷优先' }) }),
      task({ id: 3, state: 'doing', queue: at('now', 1) }),
      task({ id: 4, state: 'todo', queue: at('blocked', 1, { why: '等 #3' }) }),
      task({ id: 5, state: 'user_review', queue: at('wait_user', 1, { why: '等 Q9' }) }),
    ]
    const groups = buildQueueGroups(items)
    assert.deepEqual(groups.map(g => g.key), ['q:now', 'q:wait_user', 'q:next', 'q:blocked', 'q:recent'])
    assert.deepEqual(groups.map(g => g.queueSeg), ['now', 'wait_user', 'next', 'blocked', 'recent'])
    assert.deepEqual(groups.map(g => g.name), ['现在', '等你', '下一步', '受阻', '最近完成'])
    for (const g of groups) {
      assert.equal(g.hint, QUEUE_SEG_META[g.queueSeg!].hint)
      assert.ok(g.hint && g.hint.length > 4, '每组都要有一句话说明')
      assert.equal(g.moduleId, null)
      assert.equal(g.stats, null)
      for (const r of g.rows) assert.deepEqual({ depth: r.depth, childCount: r.childCount, collapsed: r.collapsed }, { depth: 0, childCount: 0, collapsed: false })
    }
  })

  it('段内按服务端给的名次排（不看输入顺序）；「排队」的名次接着「下一步」往下排；名次相同再按编号', () => {
    const items = [
      task({ id: 11, queue: at('queued', 7) }),
      task({ id: 12, queue: at('next', 3) }),
      task({ id: 13, queue: at('queued', 6) }),
      task({ id: 14, queue: at('next', 1) }),
      task({ id: 15, queue: at('next', 2) }),
      task({ id: 17, seq: 17, queue: at('next', 4) }),
      task({ id: 16, seq: 16, queue: at('next', 4) }), // 名次相同（服务端正常不会给）：编号小的在前
    ]
    for (const input of [items, [...items].reverse(), [...items.slice(3), ...items.slice(0, 3)]]) {
      const groups = buildQueueGroups(input)
      assert.deepEqual(groups.map(g => g.queueSeg), ['next', 'queued'])
      assert.deepEqual(ids(groups[0].rows), [14, 15, 12, 16, 17])
      assert.deepEqual(ids(groups[1].rows), [13, 11])
    }
  })

  it('没有队列位置的任务放在最后：已完成的归「更早完成」、其余归「其他」，两组都按最近进展排', () => {
    const items = [
      task({ id: 21, state: 'todo', queue: at('next', 1) }),
      task({ id: 22, state: 'done', updated_at: '2026-11-20T08:00:00Z' }),
      task({ id: 23, state: 'done', updated_at: '2026-11-28T08:00:00Z' }),
      task({ id: 24, state: 'todo', updated_at: '2026-11-01T08:00:00Z' }),
      task({ id: 25, state: 'doing', updated_at: '2026-11-02T08:00:00Z' }),
      // 比这个前端新的服务端可能加了新分段：不认识的分段当作没有位置，不能把任务弄丢
      task({ id: 26, state: 'todo', queue: { seg: 'mystery' as never, rank: 1 }, updated_at: '2026-11-03T08:00:00Z' }),
    ]
    const groups = buildQueueGroups(items)
    assert.deepEqual(groups.map(g => g.key), ['q:next', 'q:earlier', 'q:other'])
    assert.deepEqual(ids(groups[1].rows), [23, 22], '更早完成：最近完成的在前')
    assert.deepEqual(ids(groups[2].rows), [26, 25, 24], '其他：最近有进展的在前')
    assert.equal(groups[1].name, '更早完成')
    assert.equal(groups[2].name, '其他')
    assert.equal(groups.reduce((n, g) => n + g.rows.length, 0), items.length, '任何一条任务都不能丢')
  })

  it('没有任务就没有分组', () => {
    assert.deepEqual(buildQueueGroups([]), [])
  })

  it('buildTaskGroups(sort: queue) 走的就是 buildQueueGroups；别的排序方式完全不看 queue 字段', () => {
    const items = [task({ id: 31, queue: at('next', 1) }), task({ id: 32, state: 'doing', queue: at('now', 1) })]
    assert.deepEqual(buildTaskGroups(items, [], { sort: 'queue' }), buildQueueGroups(items))
    const recent = buildTaskGroups(items, [], { sort: 'recent' })
    assert.deepEqual(recent.map(g => g.key), ['recent'])
    assert.equal(recent[0].queueSeg, undefined)
    const plan = buildTaskGroups(items, [], { sort: 'plan' })
    assert.deepEqual(plan.map(g => g.key), ['none'])
    assert.equal(plan[0].hint, undefined)
  })

  it('名次只有「下一步 / 排队」才在行上显示', () => {
    assert.deepEqual(QUEUE_SEGS.filter(s => showQueueRank(s)), ['next', 'queued'])
    assert.equal(showQueueRank(undefined), false)
    assert.equal(showQueueRank('earlier'), false)
  })

  it('每个分段都有名称与说明；「下一步」的说明里写的个数就是 QUEUE_NEXT_MAX', () => {
    for (const k of [...QUEUE_SEGS, 'earlier', 'other'] as const) {
      assert.ok(QUEUE_SEG_META[k].label.length >= 2, k)
      assert.ok(QUEUE_SEG_META[k].hint.length >= 4, k)
    }
    assert.match(QUEUE_SEG_META.next.hint, new RegExp(`前 ${QUEUE_NEXT_MAX} 个`))
    assert.equal(new Set(QUEUE_SEGS.map(s => QUEUE_SEG_META[s].label)).size, QUEUE_SEGS.length, '分段名称不能重复')
  })
})

// ---------- 与 Go 源码核对 ----------

function readRepo(...parts: string[]): string | null {
  const p = ['.', '..', join('..', '..')].map(rel => join(process.cwd(), rel, ...parts)).find(f => existsSync(f))
  return p ? readFileSync(p, 'utf8') : null
}

describe('与服务端 internal/model/work_queue.go 一致', () => {
  it('分段列表（含顺序）与「下一步」个数', t => {
    const src = readRepo('internal', 'model', 'work_queue.go')
    if (!src) {
      t.skip('找不到 internal/model/work_queue.go（只拿到了前端目录），跳过与服务端的核对')
      return
    }
    const consts = new Map([...src.matchAll(/^\s*(QueueSeg\w+)\s*=\s*"(\w+)"/gm)].map(m => [m[1], m[2]] as const))
    assert.equal(consts.size, 8, `Go 里的分段常量应有 8 个，实际 ${consts.size}`)
    const listing = /var QueueSegs = \[\]string\{([\s\S]*?)\}/.exec(src)
    assert.ok(listing, '找不到 QueueSegs')
    const order = [...listing[1].matchAll(/QueueSeg\w+/g)].map(m => consts.get(m[0]))
    assert.deepEqual(order, [...QUEUE_SEGS], '界面的分段顺序要与服务端 QueueSegs 一致')
    const max = /QueueNextMax\s*=\s*(\d+)/.exec(src)
    assert.ok(max, '找不到 QueueNextMax')
    assert.equal(QUEUE_NEXT_MAX, Number(max[1]))
    // 位置对象的 JSON 字段名
    const entry = /type WorkQueueEntry struct \{([\s\S]*?)\n\}/.exec(src)
    assert.ok(entry, '找不到 WorkQueueEntry')
    assert.deepEqual([...entry[1].matchAll(/json:"(\w+)(?:,omitempty)?"/g)].map(m => m[1]), ['seg', 'rank', 'why', 'stale'])
  })
})

// ---------- 接线（页面行为靠 e2e 守，这里守住「条件在中间一环被丢掉」的接线） ----------

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'workQueue.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

describe('队列视图的接线', () => {
  it('任务页与项目页「任务」页签取清单时都要 queue；记下的排序偏好经 normalizeTaskSort 还原', () => {
    const store = read('stores/workItems.ts')
    assert.match(store, /workItemsApi\.list\(\{[^}]*closed_days: filter\.closedDays \|\| undefined,[^}]*queue: true,?\s*\}\)/s, '任务页 load 要带 queue: true')
    assert.match(store, /sort: normalizeTaskSort\(saved\.sort\)/)
    const tab = read('components/projects/ProjectTasksTab.vue')
    assert.match(tab, /workItemsApi\.list\(\{[^}]*queue: true[^}]*\}\)/, '项目页任务页签与任务页共用排序偏好，取清单也要带 queue')
  })

  it('工具条：第三个排序按钮「队列」，按下去走 setSort(queue)，并带 aria-pressed', () => {
    const page = read('components/work/WorkPage.vue')
    const btn = /<button[^>]*?data-testid="work-sort-queue"[\s\S]*?<\/button>/.exec(page)
    assert.ok(btn, '找不到队列排序按钮')
    assert.match(btn[0], /@click="store\.setSort\('queue'\)"/)
    assert.match(btn[0], /:aria-pressed="store\.filter\.sort === 'queue'"/)
    assert.match(btn[0], /队列<\/button>/)
  })

  it('清单：队列视图有自己的分组头（写明这一段是什么），行上要标出所属模块，行拿到 queue-view', () => {
    const list = read('components/work/WorkTaskList.vue')
    assert.match(list, /v-else-if="sort === 'queue'"[\s\S]*?data-testid="work-queue-header"/)
    assert.match(list, /data-testid="work-queue-hint"/)
    assert.match(list, /if \(sort === 'recent' \|\| sort === 'queue'\) return true/)
    assert.match(list, /:queue-view="sort === 'queue'"/)
  })

  it('行：名次、理由、「久无更新」都只在队列视图里出现（别处——会话页、检索结果——不传 queueView，行与以前一样）', () => {
    const row = read('components/work/WorkTaskRow.vue')
    assert.match(row, /const queue = computed\(\(\) => \(props\.queueView \? \(item\.value\.queue \?\? null\) : null\)\)/)
    for (const id of ['work-row-queue-rank', 'work-row-queue-why', 'work-row-queue-stale']) assert.match(row, new RegExp(`data-testid="${id}"`), id)
    assert.match(row, /v-if="queueRank"/)
    assert.match(row, /v-if="queue\?\.stale"/)
    assert.match(row, /v-if="queueWhy"/)
  })
})
