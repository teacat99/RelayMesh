// 运行：pnpm --dir frontend run test:unit
// 任务清单请求参数（#365 S1：slim=1）：条件 → 请求参数的纯函数，以及「会话页的任务数据请求带 slim、任务页不带」的接线防线。
//
// 背景同 lib/boardOffered.test.ts：参数在中间一环被丢掉时，页面照常工作、只是体积没降（或者反过来，任务页被瘦身后看不到全文），
// 纯函数测试看不见，所以把每一环的接线也钉住。
import assert from 'node:assert/strict'
import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import { buildWorkItemListParams } from './workItems'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'workItemListParams.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

describe('buildWorkItemListParams：条件 → 请求参数', () => {
  it('什么条件都没有：不带任何参数', () => {
    assert.deepEqual(buildWorkItemListParams({}), {})
  })

  it('只带有值的项；列表用逗号拼接，布尔开关写 1', () => {
    assert.deepEqual(
      buildWorkItemListParams({
        workflow_id: 'wf-a',
        state: ['todo', 'doing'],
        kind: ['bug'],
        stage: ['dev', 'none'],
        session_id: 's1',
        with_links: true,
        slim: true,
        view: 'feed',
        q: '终端',
        parent_id: 7,
        top_level: true,
        closed_days: 30,
        assignee: 'wf-b',
        limit: 50,
      }),
      {
        workflow_id: 'wf-a',
        state: 'todo,doing',
        kind: 'bug',
        stage: 'dev,none',
        session_id: 's1',
        with_links: 1,
        slim: 1,
        view: 'feed',
        q: '终端',
        parent_id: 7,
        top_level: 1,
        closed_days: 30,
        assignee: 'wf-b',
        limit: 50,
      }
    )
  })

  it('slim 只在为 true 时才带；false / 缺省都不带（任务页等要看全文的调用方得到完整形态）', () => {
    assert.equal('slim' in buildWorkItemListParams({ workflow_id: 'wf' }), false)
    assert.equal('slim' in buildWorkItemListParams({ workflow_id: 'wf', slim: false }), false)
    assert.equal(buildWorkItemListParams({ workflow_id: 'wf', slim: true }).slim, 1)
  })

  it('view 只在给了 feed 时才带（任务页等要完整汇总的调用方得到完整视图）', () => {
    assert.equal('view' in buildWorkItemListParams({ workflow_id: 'wf' }), false)
    assert.equal(buildWorkItemListParams({ workflow_id: 'wf', view: 'feed' }).view, 'feed')
  })

  it('会话页任务数据的请求：workflow_id + with_links + slim + view=feed 四项齐全，且没有多余的条件', () => {
    assert.deepEqual(buildWorkItemListParams({ workflow_id: 'wf', with_links: true, slim: true, view: 'feed' }), {
      workflow_id: 'wf',
      with_links: 1,
      slim: 1,
      view: 'feed',
    })
  })

  it('空数组、0、空串视为没给', () => {
    assert.deepEqual(
      buildWorkItemListParams({ state: [], kind: [], stage: [], q: '', parent_id: 0, closed_days: 0, limit: 0, assignee: '' }),
      {}
    )
  })
})

describe('slim 的接线：只有会话页的任务数据请求它', () => {
  it('api 封装用 buildWorkItemListParams 生成参数（slim 不会在中间一环丢掉）', () => {
    const api = read('api/workItems.ts')
    const list = api.slice(api.indexOf('async list(q: WorkItemListQuery'))
    const body = list.slice(0, list.indexOf('\n  },'))
    assert.match(body, /const params = buildWorkItemListParams\(q\)/)
    assert.match(body, /api\.get\('\/work-items', \{ params \}\)/)
  })

  it('会话页的清单请求（api 的 listFeed）带 slim，整个前端里只有这一处用 slim；store 不再自己发 slim 请求', () => {
    const store = read('stores/workItems.ts')
    assert.equal((store.match(/slim/g) || []).length, 0, 'store 里不该出现 slim：任务页的整表 / 计数 / 详情 / 子任务请求都要看全文')
    const feedFn = store.slice(store.indexOf('async function fetchBoardFeed'), store.indexOf('function watchFeed'))
    assert.match(feedFn, /workItemsApi\.listFeed\(workflowId, plan\.anchor\?\.etag \?\? ''\)/)
    assert.doesNotMatch(feedFn, /workItemsApi\.list\(/, '会话页清单走 listFeed（条件请求 + 瘦身），不再走通用的 list')
    // api 层：listFeed 自己用 buildWorkItemListParams 拼出 workflow_id + with_links + slim
    const api = read('api/workItems.ts')
    const listFeed = api.slice(api.indexOf('async listFeed('), api.indexOf('\n  },', api.indexOf('async listFeed(')))
    assert.match(listFeed, /buildWorkItemListParams\(\{ workflow_id: workflowId, with_links: true, slim: true, view: 'feed' \}\)/)
    // 整个 src（不含测试）里给任务清单请求加 slim 的只有 listFeed 这一处（确认项、分支的 slim 是另一套接口的同名开关，不在此列）
    const hits: string[] = []
    const walk = (dir: string) => {
      for (const e of readdirSync(dir, { withFileTypes: true })) {
        const full = join(dir, e.name)
        if (e.isDirectory()) walk(full)
        else if (/\.(ts|vue)$/.test(e.name) && !/\.test\.ts$/.test(e.name) && /(?:buildWorkItemListParams|workItemsApi\.[a-zA-Z]+)\([^)]*slim:\s*true/.test(readFileSync(full, 'utf8'))) hits.push(full.slice(srcDir().length + 1))
      }
    }
    walk(srcDir())
    assert.deepEqual(hits, ['api/workItems.ts'], `请求 slim 的地方只能是 listFeed，多出来的要看全文：${hits.join(', ')}`)
    // 精简视图（view=feed）同理：只有会话页的清单请求要它；任务页、侧栏、详情都要汇总（counts / workflows / modules / offered）
    const viewHits: string[] = []
    const walkView = (dir: string) => {
      for (const e of readdirSync(dir, { withFileTypes: true })) {
        const full = join(dir, e.name)
        if (e.isDirectory()) walkView(full)
        else if (/\.(ts|vue)$/.test(e.name) && !/\.test\.ts$/.test(e.name) && /view:\s*'feed'/.test(readFileSync(full, 'utf8'))) viewHits.push(full.slice(srcDir().length + 1))
      }
    }
    walkView(srcDir())
    assert.deepEqual(viewHits.filter(f => f !== 'lib/workItems.ts'), ['api/workItems.ts'], `请求 view=feed 的地方只能是 listFeed：${viewHits.join(', ')}`)
  })

  it('任务详情仍取全文：openDetail 用 get(id)，不经过清单的瘦身形态', () => {
    const store = read('stores/workItems.ts')
    const fn = store.slice(store.indexOf('async function openDetail'), store.indexOf('function closeDetail'))
    assert.match(fn, /workItemsApi\.get\(id\)/)
    assert.doesNotMatch(fn, /slim/)
  })
})
