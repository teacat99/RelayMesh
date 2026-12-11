// 运行：pnpm --dir frontend run test:unit
// 分支消息流瘦身（#365 S5：slim=1）：请求参数、「还要不要展开全文」的判断、条目复用，以及接线防线。
//
// 背景同 lib/confirmSlim.test.ts：参数在中间一环被丢掉、或展开时没去取全文、复制时复制了截短的内容，页面照常工作，
// 纯函数测试看不见，所以把每一环的接线也钉住。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import type { BranchFeedItem } from '../api/branches'
import { branchExpandLabel, branchFeedParams, branchFullKey, branchShownText, branchTextIsClipped, feedItemKey, reuseFeedItems } from './branch'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'branchFeedSlim.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

function msg(over: Partial<BranchFeedItem> = {}): BranchFeedItem {
  return { kind: 'message', id: 12, at: '2026-12-02T01:00:00Z', actor: { kind: 'main', workflow: 'wf-main' }, text: '这是一句话', state: 'delivered', ...over }
}

describe('branchFeedParams：请求参数', () => {
  it('瘦身：带 limit 与 slim=1', () => {
    assert.deepEqual(branchFeedParams(100, true), { limit: 100, slim: 1 })
  })

  it('不瘦身：只有 limit，没有 slim 这个键（要看全文的调用方得到完整形态）', () => {
    const p = branchFeedParams(30, false)
    assert.deepEqual(p, { limit: 30 })
    assert.equal('slim' in p, false)
  })
})

describe('展开全文的判断', () => {
  it('全文缓存的键：工作流 + 编号；没有编号按 0', () => {
    assert.equal(branchFullKey('wf-a', 12), 'wf-a:12')
    assert.equal(branchFullKey('wf-a', undefined), 'wf-a:0')
    assert.notEqual(branchFullKey('wf-a', 12), branchFullKey('wf-b', 12))
  })

  it('显示的正文：取到全文用全文，否则用消息流里给的，都没有是空串', () => {
    assert.equal(branchShownText({ text: '前 200 字…' }, undefined), '前 200 字…')
    assert.equal(branchShownText({ text: '前 200 字…' }, '完整的全文'), '完整的全文')
    assert.equal(branchShownText({}, undefined), '')
    assert.equal(branchShownText({ text: '前 200 字…' }, ''), '', '全文本来就是空串也算取到了')
  })

  it('还截着：是消息、标了 truncated、还没取到全文才算', () => {
    assert.equal(branchTextIsClipped(msg({ truncated: true }), undefined), true)
    assert.equal(branchTextIsClipped(msg({ truncated: true }), '全文'), false, '取到全文就不再截着')
    assert.equal(branchTextIsClipped(msg({ truncated: true }), ''), false, '全文是空串也是取到了')
    assert.equal(branchTextIsClipped(msg(), undefined), false, '没标 truncated 的不用展开')
    assert.equal(branchTextIsClipped(msg({ truncated: false }), undefined), false)
    assert.equal(branchTextIsClipped(msg({ kind: 'event', truncated: true }), undefined), false, '事件行没有展开')
  })

  it('按钮文案：带全文字数就写上', () => {
    assert.equal(branchExpandLabel({ text_runes: 1234 }), '展开全文（共 1234 字）')
    assert.equal(branchExpandLabel({}), '展开全文')
    assert.equal(branchExpandLabel({ text_runes: 0 }), '展开全文')
  })
})

describe('条目复用：截断标记算内容的一部分', () => {
  it('完全相同：沿用上一次的对象，整个数组也沿用', () => {
    const prev = [msg({ truncated: true, text_runes: 900 })]
    const next = [msg({ truncated: true, text_runes: 900 })]
    const out = reuseFeedItems(prev, next)
    assert.equal(out, prev)
    assert.equal(out[0], prev[0])
  })

  it('只有 truncated 不同（其余字段包括 text_runes 都一样）：必须换成新对象', () => {
    const prev = [msg({ truncated: false })]
    const next = [msg({ truncated: true })]
    const out = reuseFeedItems(prev, next)
    assert.notEqual(out, prev)
    assert.equal(out[0], next[0])
  })

  it('截断标记与全文字数一起出现（旧版服务端的完整流 → 新版的瘦身流）：换成新对象', () => {
    const prev = [msg()]
    const next = [msg({ truncated: true, text_runes: 900 })]
    const out = reuseFeedItems(prev, next)
    assert.notEqual(out, prev)
    assert.equal(out[0], next[0])
  })

  it('只有 text_runes 不同：换成新对象', () => {
    const prev = [msg({ truncated: true, text_runes: 900 })]
    const next = [msg({ truncated: true, text_runes: 901 })]
    assert.equal(reuseFeedItems(prev, next)[0], next[0])
  })

  it('消息的键按编号，与 truncated 无关（展开状态跟着消息走）', () => {
    assert.equal(feedItemKey(msg({ truncated: true })), feedItemKey(msg()))
  })
})

describe('slim 的接线：消息流请求瘦身，展开时按需取全文', () => {
  it('api 封装用 branchFeedParams 生成参数；全文接口指向 branch-feed/messages/:id', () => {
    const api = read('api/branches.ts')
    const feed = api.slice(api.indexOf('async feed('), api.indexOf('async message('))
    assert.match(feed, /branchFeedParams\(opts\.limit \?\? 100, opts\.slim === true\)/)
    assert.match(feed, /api\.get\(`\/workflows\/\$\{encodeURIComponent\(workflowId\)\}\/branch-feed`, \{ params \}\)/)
    const message = api.slice(api.indexOf('async message('), api.indexOf('async message(') + 400)
    assert.match(message, /\/branch-feed\/messages\/\$\{messageId\}/)
  })

  it('branches store：只有 loadFeed 的消息流请求带 slim', () => {
    const store = read('stores/branches.ts')
    assert.equal((store.match(/slim:\s*true/g) || []).length, 1)
    const load = store.slice(store.indexOf('async function loadFeed'), store.indexOf('async function viewWorkflow'))
    assert.match(load, /branchesApi\.feed\(workflowId, \{ slim: true \}\)/)
  })

  it('branches store：ensureFullText 取单条全文并按键缓存，换会话清空，晚到的响应丢弃', () => {
    const store = read('stores/branches.ts')
    const ensure = store.slice(store.indexOf('function ensureFullText'), store.indexOf('async function loadFeed'))
    assert.match(ensure, /branchesApi\.message\(workflowId, messageId\)/)
    assert.match(ensure, /if \(have !== undefined\) return Promise\.resolve\(have\)/, '取到过的不重复取')
    assert.match(ensure, /const running = fullInflight\.get\(key\)\s*if \(running\) return running/, '并发的请求共用一次')
    assert.equal((ensure.match(/if \(feedFor\.value !== workflowId\) return null/g) || []).length, 2, '成功与失败两条路径上，换了会话后晚到的响应都要丢弃')
    const clear = store.slice(store.indexOf('function clearFeed'), store.indexOf('function ensureFullText'))
    assert.match(clear, /fullTexts\.value = \{\}/)
    assert.match(clear, /fullTextErrors\.value = \{\}/)
    const exported = store.slice(store.lastIndexOf('return {'))
    for (const name of ['fullTexts', 'fullTextErrors', 'ensureFullText']) assert.match(exported, new RegExp(`\\b${name},`))
  })

  it('分支消息卡：用 shownText 渲染，展开按钮取全文，复制前先取全文', () => {
    const card = read('components/feedback/preview-view/PreviewBranchCard.vue')
    assert.match(card, /<PreviewMarkdown :content="shownText"/)
    assert.doesNotMatch(card, /item\.text|item\.value\.text/, '正文只能经过 shownText（取到全文后要换成全文）')
    assert.match(card, /store\.ensureFullText\(props\.workflowId, item\.value\.id\)/)
    const copy = card.slice(card.indexOf('async function copyBody'), card.indexOf('const menuItems'))
    assert.match(copy, /if \(clipped\.value\) \{\s*const got = await expand\(\)/, '截着时先取全文再复制')
    assert.match(copy, /if \(got === null\)[\s\S]*return/, '取不到全文就不复制截短的内容')
    assert.match(copy, /copyWithToast\(text, '正文'\)/)
    for (const id of ['branch-clipped', 'branch-expand', 'branch-expand-error']) assert.ok(card.includes(`data-testid="${id}"`), `缺少 ${id}`)
  })
})
