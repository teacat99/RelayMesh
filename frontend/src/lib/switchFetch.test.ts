// 运行：pnpm --dir frontend run test:unit
// 切换工作流时的固定取数（#353 B）的接线防线：任务清单缓存（世代 + 有效期）。
// 纯函数的行为见 epochCache.test.ts；这里守住「每一处都接上了」——缓存命中不发请求、失效点一个不漏、在途请求回来不会把旧快照当最新。
// 服务端的 ETag / 304 见 internal/api/conditional_test.go，端到端见 scripts/e2e-terminal/e2e/switch-fetch.mjs。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'switchFetch.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

/** 取出以 head 开头、到下一个同级函数（两格缩进的 function / async function）之前的函数体文本。 */
function fnBody(src: string, head: string): string {
  const start = src.indexOf(head)
  assert.ok(start >= 0, `找不到 ${head}`)
  const rest = src.slice(start + head.length)
  const next = rest.search(/\n {2}(?:async )?function |\n {2}\/\/ -{5,}/)
  return head + (next >= 0 ? rest.slice(0, next) : rest)
}

describe('会话页任务数据缓存（stores/workItems.ts）', () => {
  const store = read('stores/workItems.ts')

  it('用 createEpochCache 缓存：有效期 60 秒、最多留 3 个工作流', () => {
    assert.match(store, /import \{ createEpochCache \} from '\.\.\/lib\/epochCache'/)
    assert.match(store, /const FEED_CACHE_TTL_MS = 60_000/)
    assert.match(store, /const FEED_CACHE_MAX = 3/)
    // name 是命中 / 未命中 / 作废原因计数的登记名（#365 零期，lib/cacheStats.ts）；计数键要稳定，别的缓存另起名字
    assert.match(store, /const feedCache = createEpochCache<[^>]*>\(\{\s*ttlMs: FEED_CACHE_TTL_MS,\s*max: FEED_CACHE_MAX,\s*name: 'workItemsFeed',?[^\n]*\s*\}\)/)
  })

  it('watchFeed：缓存命中就直接用、不发请求，并废止还在等放行的延迟加载', () => {
    const body = fnBody(store, 'function watchFeed(workflowId: string) {')
    const from = body.indexOf('const cached = feedCache.get(workflowId)')
    assert.ok(from >= 0, '找不到缓存读取')
    // 只取 `if (cached) { … return }` 这一段：它后面紧跟的注释会提到 whenSecondaryOpen，不能算进命中分支
    const branch = body.slice(from).match(/if \(cached\) \{[\s\S]*?\breturn\s*\}/)
    assert.ok(branch, '找不到命中缓存的分支')
    const hit = branch[0]
    assert.match(hit, /feedWatchSeq\+\+[\s\S]*feed\.items = cached\.items[\s\S]*feed\.links = cached\.links[\s\S]*feed\.updates = cached\.updates[\s\S]*feed\.loaded = true[\s\S]*return\s*\}$/)
    assert.doesNotMatch(hit, /loadFeed\(|whenSecondaryOpen/, '命中缓存的分支里不能再发请求')
    // 没命中：沿用原来的「放行后再取」
    assert.match(body, /whenSecondaryOpen\(\(\) => \{\s*\n\s*if \(token === feedWatchSeq && feed\.workflowId === workflowId\) void loadFeed\(workflowId\)/)
    // 离开会话页（传空串）不读缓存
    assert.match(body, /if \(workflowId\) \{\s*\n\s*\/\/ 缓存命中/)
  })

  it('loadFeed：发起时取世代与时间，进展流也取成功了才记（不完整的一份不进缓存）', () => {
    const body = fnBody(store, 'async function loadFeed(workflowId: string, silent = false) {')
    assert.match(body, /const startedEpoch = feedCache\.epoch\(\)/)
    assert.match(body, /const startedAt = feedCache\.now\(\)/)
    assert.match(body, /if \(updates\) feedCache\.remember\(workflowId, \{ items: got\.items, links: got\.links, updates \}, startedEpoch, startedAt\)/)
    // 起点在发请求之前（清单请求在 fetchBoardFeed 里、进展流请求在这里；按板的缓存也在发请求之前问）
    assert.ok(body.indexOf('startedEpoch') < body.indexOf('workBoardFeed.plan('), '世代要在问按板缓存之前取')
    assert.ok(body.indexOf('startedEpoch') < body.indexOf('workItemsApi.workflowUpdates('), '世代要在发请求之前取')
    assert.ok(body.indexOf('startedEpoch') < body.indexOf('fetchBoardFeed('), '世代要在发请求之前取')
    // 被更新的加载顶掉 / 切走了的响应不进缓存（它们在记缓存之前就 return 了）
    assert.ok(body.indexOf('if (seq !== feedSeq || feed.workflowId !== workflowId) return') < body.indexOf('feedCache.remember('))
  })

  it('失效点一个不漏：服务端事件（先于 150 ms 合并）、本页写入后的校准、合并进本地列表', () => {
    const onEvent = fnBody(store, 'function onServerEvent(')
    assert.ok(
      onEvent.indexOf('feedCache.invalidate(') >= 0 && onEvent.indexOf('feedCache.invalidate(') < onEvent.indexOf('setTimeout('),
      '事件一到就作废，不等合并窗口——窗口内切换工作流不能拿到事件之前的旧清单',
    )
    // 作废时带的是原因词（#365 零期的计数口径）：写入后的校准 write-refresh、合并进本地列表 local-write、服务端事件 / 重连由调用方的 cause 决定
    assert.match(fnBody(store, 'async function refreshAfterWrite() {'), /feedCache\.invalidate\('write-refresh'\)/)
    assert.match(fnBody(store, 'function applyServerItem(item: WorkItem) {'), /feedCache\.invalidate\('local-write'\)/)
    // 实时流重连的补取走 onServerEvent，自然也作废
    assert.match(store, /registerConnectHook\('workItems', \(\) => onServerEvent\(undefined, 'reconnect'\)\)/)
    assert.equal((store.match(/feedCache\.invalidate\(/g) || []).length, 3, '失效点只有这三处；新增写路径要记得补，并同步改这条断言')
  })
})

describe('会话页任务清单的按板缓存与条件请求（#365 二期 S2 / S2a，逻辑见 lib/boardFeed.ts）', () => {
  const store = read('stores/workItems.ts')

  it('loadFeed：先问按板缓存，命中就不发清单请求；静默刷新不读缓存；清单与进展流并发', () => {
    const body = fnBody(store, 'async function loadFeed(workflowId: string, silent = false) {')
    assert.match(body, /const plan = workBoardFeed\.plan\(workflowId, silent\)/)
    // 命中：plan 本身就带着数据，不再发清单请求；没命中：走 fetchBoardFeed（条件请求）
    assert.match(body, /const got = plan\.kind === 'hit' \? plan : await fetchBoardFeed\(workflowId, plan\)/)
    // 进展流请求先发出去（不 await），清单请求在它后面发——两者并发，与改前的 Promise.all 一致
    const updatesAt = body.indexOf('const updatesReq = workItemsApi.workflowUpdates(')
    assert.ok(updatesAt >= 0 && updatesAt < body.indexOf('await fetchBoardFeed('), '进展流请求要先于清单请求发出，两者并发')
    assert.match(body, /const updates = await updatesReq/)
    // 进展流失败不影响任务列表
    assert.match(body, /\.catch\(\(\) => null\)/)
  })

  it('fetchBoardFeed：带上锚的 ETag 发条件请求；304 复用锚、200 登记整份', () => {
    const body = fnBody(store, 'async function fetchBoardFeed(')
    assert.match(body, /workItemsApi\.listFeed\(workflowId, plan\.anchor\?\.etag \?\? ''\)/)
    assert.match(body, /if \(r\.notModified\) return workBoardFeed\.settle\(workflowId, plan, \{ kind: 'notModified' \}\)/)
    assert.match(body, /workBoardFeed\.settle\(workflowId, plan, \{ kind: 'full', boardKey: r\.list\.board_key, etag: r\.etag, items: r\.list\.items, links: r\.list\.links \}\)/)
  })

  it('失效点：事件（只作废自己那张板，先于合并）、本页写入、合并进本地列表，与 feedCache 的失效点一一对应', () => {
    const onEvent = fnBody(store, 'function onServerEvent(')
    assert.match(onEvent, /payload\?: \{[^}]*board_key\?: string/, '事件载荷要声明 board_key')
    const at = onEvent.indexOf('workBoardFeed.invalidate(')
    assert.ok(at >= 0 && at < onEvent.indexOf('setTimeout('), '事件一到就作废，不等合并窗口')
    // 重连补取拿不准是哪张板 → 不带键（整体作废）；其余按事件自带的 board_key，缺失同样整体作废
    assert.match(onEvent, /workBoardFeed\.invalidate\(reason, cause === 'reconnect' \? undefined : payload\?\.board_key \|\| undefined\)/)
    assert.match(fnBody(store, 'async function refreshAfterWrite() {'), /workBoardFeed\.invalidate\('write-refresh', boardKey\.value \|\| undefined\)/)
    assert.match(fnBody(store, 'function applyServerItem(item: WorkItem) {'), /workBoardFeed\.invalidate\('local-write', item\.board_key \|\| undefined\)/)
    assert.equal((store.match(/workBoardFeed\.invalidate\(/g) || []).length, 3, '按板缓存的失效点与 feedCache 一致（三处）；新增写路径要两边一起补')
    // 每一处 feedCache.invalidate 旁边都有对应的 workBoardFeed.invalidate（原因词相同）
    for (const reason of ["'write-refresh'", "'local-write'"]) {
      assert.ok(store.includes(`feedCache.invalidate(${reason})`) && store.includes(`workBoardFeed.invalidate(${reason},`), reason)
    }
    assert.match(onEvent, /const reason = cause === 'reconnect' \? 'reconnect' : payload\?\.bulk \? 'server-event-bulk' : 'server-event'\s*\n\s*feedCache\.invalidate\(reason\)/)
  })

  it('按板缓存的单例：有效期与工作流缓存一致（60 秒）、最多 3 张板、登记名稳定', () => {
    const src = read('lib/workBoardFeed.ts')
    assert.match(src, /export const WORK_BOARD_FEED_TTL_MS = 60_000/)
    assert.match(src, /export const WORK_BOARD_FEED_MAX = 3/)
    assert.match(src, /createBoardFeed<WorkItem, WorkSessionLink>\(\{[\s\S]*ttlMs: WORK_BOARD_FEED_TTL_MS[\s\S]*maxBoards: WORK_BOARD_FEED_MAX[\s\S]*name: 'workItemsBoard'/)
    const ttl = Number(/const FEED_CACHE_TTL_MS = ([\d_]+)/.exec(store)?.[1].replace(/_/g, ''))
    assert.equal(ttl, 60_000, '两层缓存的有效期要一致：按板的更长，工作流缓存命中的数据会比按板缓存里的更新，反之亦然，都不该')
  })

  it('docNavClient：会话页头部查「工作流 → 项目」时顺手登记「工作流 → 板」', () => {
    const src = read('lib/docNavClient.ts')
    assert.match(src, /import \{ workBoardFeed \} from '\.\/workBoardFeed'/)
    assert.match(src, /const \{ project: p, boardKey \} = await projectsApi\.ofWorkflowWithBoard\(workflowId\)/)
    assert.match(src, /workBoardFeed\.noteBoard\(workflowId, boardKey\)/)
  })

  it('api：listFeed 只在有锚时才带 If-None-Match，且只有带了条件的 304 才算「没变」', () => {
    const api = read('api/workItems.ts')
    const body = api.slice(api.indexOf('async listFeed('), api.indexOf('\n  },', api.indexOf('async listFeed(')))
    assert.match(body, /headers: ifNoneMatch \? \{ 'If-None-Match': ifNoneMatch \} : undefined/)
    assert.match(body, /if \(ifNoneMatch && statusOf\(err\) === 304\) return \{ notModified: true \}/)
    assert.match(body, /etag: etagOf\(res\.headers\)/)
    // 不能用自定义 validateStatus 去接 304：api/resilience.ts 的在途合并看到它就不合并了
    assert.doesNotMatch(body, /validateStatus/)
  })

  it('api：项目查询带回 board_key（ofWorkflow 仍只返回项目）', () => {
    const api = read('api/projects.ts')
    assert.match(api, /async function workflowProject\(workflowId: string\): Promise<\{ project: Project \| null; boardKey: string \}>/)
    assert.match(api, /boardKey: typeof data\?\.board_key === 'string' \? data\.board_key : ''/)
    assert.match(api, /async ofWorkflow\(workflowId: string\): Promise<Project \| null> \{\s*return \(await workflowProject\(workflowId\)\)\.project/)
    assert.match(api, /ofWorkflowWithBoard\(workflowId: string\): Promise<\{ project: Project \| null; boardKey: string \}> \{\s*return workflowProject\(workflowId\)/)
  })
})
