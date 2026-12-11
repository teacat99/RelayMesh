// 运行：pnpm --dir frontend run test:unit
// 确认项列表瘦身（#365 S4：slim=1）：请求参数的纯函数、回看时「用哪一份内容」的判断，以及接线防线。
//
// 背景同 lib/workItemListParams.test.ts：参数在中间一环被丢掉、或展开回看没去取详情时，页面照常工作，只是体积没降
// （或者反过来，展开后永远看不到方案正文），纯函数测试看不见，所以把每一环的接线也钉住。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import type { ConfirmItem } from '../api/confirms'
import { confirmListParams, recallDetail } from './confirms'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'confirmSlim.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

function item(over: Partial<ConfirmItem> = {}): ConfirmItem {
  return {
    id: 1,
    workflow_id: 'wf',
    seq: 7,
    ref: 'Q7',
    kind: 'ask',
    title: '选哪个',
    options: [{ id: 'a', label: 'A' }],
    multi: false,
    allow_note: false,
    risk: 'L1',
    status: 'answered',
    created_by: 'agent',
    created_at: '2026-12-02T01:00:00Z',
    updated_at: '2026-12-02T01:05:00Z',
    ...over,
  }
}

describe('confirmListParams：条件 → 请求参数', () => {
  it('什么条件都没有：不带任何参数', () => {
    assert.deepEqual(confirmListParams({}), {})
  })

  it('各项照旧：状态 / 种类逗号拼接，order 只在 asc 时带', () => {
    assert.deepEqual(
      confirmListParams({ status: ['answered', 'expired'], kind: ['ask'], task_seq: 3, doc_id: 9, limit: 20, offset: 40, order: 'asc' }),
      { status: 'answered,expired', kind: 'ask', task_seq: 3, doc_id: 9, limit: 20, offset: 40, order: 'asc' }
    )
    assert.equal('order' in confirmListParams({ order: 'desc' }), false)
  })

  it('slim 只在为 true 时才带；false / 缺省都不带（任务详情里的关联确认项等要看全文的调用方得到完整形态）', () => {
    assert.equal('slim' in confirmListParams({ limit: 20 }), false)
    assert.equal('slim' in confirmListParams({ limit: 20, slim: false }), false)
    assert.equal(confirmListParams({ slim: true }).slim, 1)
  })

  it('时间线历史的请求：四种已处理状态 + 条数上限 + slim，没有多余的条件', () => {
    assert.deepEqual(confirmListParams({ status: ['answered', 'dismissed', 'withdrawn', 'expired'], limit: 60, slim: true }), {
      status: 'answered,dismissed,withdrawn,expired',
      limit: 60,
      slim: 1,
    })
  })

  it('空数组、0 视为没给', () => {
    assert.deepEqual(confirmListParams({ status: [], kind: [], task_seq: 0, doc_id: 0, limit: 0, offset: 0 }), {})
  })
})

describe('recallDetail：回看时用哪一份内容', () => {
  it('列表给的不是瘦身版：用它自己（即使手里有别的详情也不换）', () => {
    const full = item({ body: '全文' })
    assert.equal(recallDetail(full, undefined), full)
    assert.equal(recallDetail(full, item({ body: '别的', updated_at: '2030-01-01T00:00:00Z' })), full)
  })

  it('瘦身版 + 还没有详情：返回 null（由调用方去取）', () => {
    assert.equal(recallDetail(item({ slim: true }), undefined), null)
  })

  it('瘦身版 + 详情的更新时间一致：用详情（带正文与选项说明）', () => {
    const slim = item({ slim: true })
    const detail = item({ body: '方案正文', options: [{ id: 'a', label: 'A', detail: '说明' }] })
    assert.equal(recallDetail(slim, detail), detail)
  })

  it('瘦身版 + 详情是旧的（更新时间不一致）：不用它，返回 null 重新取', () => {
    const slim = item({ slim: true, updated_at: '2026-12-02T02:00:00Z' })
    const stale = item({ body: '旧正文', updated_at: '2026-12-02T01:05:00Z' })
    assert.equal(recallDetail(slim, stale), null)
  })

  it('slim 为 false 与缺省等价', () => {
    const full = item({ slim: false, body: '全文' })
    assert.equal(recallDetail(full, undefined), full)
  })
})

describe('slim 的接线：只有时间线历史请求它，展开回看时按需取详情', () => {
  it('api 封装用 confirmListParams 生成参数（slim 不会在中间一环丢掉）', () => {
    const api = read('api/confirms.ts')
    const list = api.slice(api.indexOf('async list(workflowId: string'))
    const body = list.slice(0, list.indexOf('\n  },'))
    assert.match(body, /const params = confirmListParams\(q\)/)
    assert.match(body, /api\.get<\{ items: ConfirmItem\[\] \}>\(base\(workflowId\), \{ params \}\)/)
  })

  it('confirms store：只有时间线历史的请求带 slim；待确认区（board）与任务详情里的关联确认项仍取全文', () => {
    const store = read('stores/confirms.ts')
    const uses = store.match(/slim:\s*true/g) || []
    assert.equal(uses.length, 1, '整个仓库里只有时间线历史这一处用 slim')
    const load = store.slice(store.indexOf('async function load('), store.indexOf('function ensureDetail'))
    assert.match(load, /confirmsApi\.list\(id, \{ status: \['answered', 'dismissed', 'withdrawn', 'expired'\], limit: HISTORY_LIMIT, slim: true \}\)/)
    assert.match(load, /confirmsApi\.board\(id\)/)
    assert.doesNotMatch(read('components/confirms/TaskConfirmSection.vue'), /slim/)
  })

  it('confirms store：ensureDetail 取单条详情并按序号缓存，换工作流清空，作答结果先记进缓存', () => {
    const store = read('stores/confirms.ts')
    const ensure = store.slice(store.indexOf('function ensureDetail'), store.indexOf('function onServerEvent'))
    assert.match(ensure, /confirmsApi\.get\(id, item\.ref\)/)
    assert.match(ensure, /if \(!id \|\| !item\.slim\) return Promise\.resolve\(\)/, '不是瘦身版的不用取')
    assert.match(ensure, /cached\.updated_at === item\.updated_at/, '新鲜的详情不重复取')
    assert.equal((ensure.match(/if \(id !== workflowId\.value\) return/g) || []).length, 2, '成功与失败两条路径上，换了工作流后晚到的响应都要丢弃')
    const reset = store.slice(store.indexOf('function reset()'), store.indexOf('function focusWhenLoaded'))
    assert.match(reset, /details\.value = \{\}/)
    assert.match(reset, /detailErrors\.value = \{\}/)
    const applied = store.slice(store.indexOf('function applyAnswered'), store.indexOf('async function answer('))
    assert.match(applied, /primed\[it\.seq\] = it/)
    const exported = store.slice(store.lastIndexOf('return {'))
    for (const name of ['details', 'detailErrors', 'ensureDetail']) assert.match(exported, new RegExp(`\\b${name},`))
  })

  it('时间线确认卡：展开时取详情，用详情渲染正文与选项，失败有重试', () => {
    const card = read('components/confirms/ConfirmTimelineCard.vue')
    assert.match(card, /recallDetail\(props\.item, store\.details\[props\.item\.seq\]\)/)
    assert.match(card, /void store\.ensureDetail\(props\.item\)/)
    assert.match(card, /const options = computed\(\(\) => recallOptions\(view\.value\)\)/, '选项说明来自详情')
    assert.match(card, /<MarkdownRenderer :content="body"/, '正文来自详情，不再直接读列表里的 item.body')
    assert.doesNotMatch(card, /item\.body/)
    assert.match(card, /@click="store\.ensureDetail\(item\)"/, '失败后「重试」再取一次')
    for (const id of ['detail-loading', 'detail-error', 'detail-retry']) assert.ok(card.includes(`-${id}\``), `缺少 ${id} 的 data-testid`)
  })
})
