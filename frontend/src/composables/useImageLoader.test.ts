// 运行：pnpm --dir frontend run test:unit
// 图片下载队列（useImageLoader）的「谁要看谁才下载」：缩略图挂上时登记（want）、卸载时注销（unwant）；
// 没人关心又还在排队的图不再下载，正在下的不打断，点开过放大预览的（prioritize）钉住。
// 背景（#353 D）：以前由列表把整个工作流所有轮次的图按阅读顺序一次性塞进串行队列（最老的在最前），
// 窗口化之后屏幕上只有最新十来条，重工作流首开却先为看不见的旧轮次下了 21 张、约 1 MB。
import assert from 'node:assert/strict'
import { beforeEach, describe, it } from 'node:test'
import { imageLoaderState, useImageLoader } from './useImageLoader'

// 假的取图：每次请求都停住，由测试决定什么时候「下完」（单并发的先后顺序才看得清）
const started: string[] = []
const resolvers = new Map<string, () => void>()
;(globalThis as any).localStorage = { getItem: () => null }
globalThis.fetch = ((input: RequestInfo | URL) =>
  new Promise<Response>(resolve => {
    const url = String(input)
    started.push(url)
    resolvers.set(url, () =>
      resolve(new Response(new Uint8Array([1, 2, 3]), { status: 200, headers: { 'content-type': 'image/png', 'content-length': '3' } })),
    )
  })) as typeof fetch

const flush = () => new Promise<void>(resolve => setTimeout(resolve, 5))

async function finish(url: string) {
  const done = resolvers.get(url)
  assert.ok(done, `${url} 没有在下载`)
  resolvers.delete(url)
  done()
  await flush()
}

// 把还停着的都放行，直到队列清空、没有在下的
async function settleAll() {
  for (let i = 0; i < 50; i++) {
    const s = imageLoaderState()
    if (resolvers.size === 0 && s.active === 0 && s.queued.length === 0) return
    for (const url of [...resolvers.keys()]) await finish(url)
    await flush()
  }
  assert.fail('队列没有在 50 轮内清空')
}

describe('useImageLoader：谁要看谁才下载', () => {
  beforeEach(async () => {
    await settleAll()
    started.length = 0
  })

  it('want：第一张立刻开始，后面的排队等（严格单并发）；内联 data: 图不入队、不登记', async () => {
    const l = useImageLoader()
    const before = imageLoaderState().interested
    l.want('/img/a1')
    l.want('/img/a2')
    l.want('/img/a3')
    l.want('data:image/png;base64,AAAA')
    assert.deepEqual(started, ['/img/a1'])
    assert.deepEqual(imageLoaderState().queued, ['/img/a2', '/img/a3'])
    assert.equal(imageLoaderState().interested - before, 3, 'data: 的不登记')
    for (const u of ['/img/a1', '/img/a2', '/img/a3']) l.unwant(u)
    await settleAll()
    assert.equal(imageLoaderState().interested, before, '都注销后登记表回到原样')
  })

  it('unwant：还在排队的拿掉，正在下的不打断（拉完还能进浏览器缓存）', async () => {
    const l = useImageLoader()
    for (const u of ['/img/b1', '/img/b2', '/img/b3']) l.want(u)
    l.unwant('/img/b3')
    assert.deepEqual(imageLoaderState().queued, ['/img/b2'], '排队的第三张拿掉了')
    l.unwant('/img/b1')
    assert.equal(l.getTask('/img/b1')?.status, 'loading', '正在下的第一张不打断')
    await finish('/img/b1')
    assert.equal(l.getTask('/img/b1')?.status, 'completed')
    assert.deepEqual(started, ['/img/b1', '/img/b2'], '第一张拉完才轮到第二张')
    l.unwant('/img/b2')
    await settleAll()
    assert.ok(!started.includes('/img/b3'), '被拿掉的第三张从未发起请求')
  })

  it('往回翻：被拿掉的图再挂上会重新入队', async () => {
    const l = useImageLoader()
    l.want('/img/r0')
    l.want('/img/r1')
    l.unwant('/img/r1')
    assert.deepEqual(imageLoaderState().queued, [])
    assert.equal(l.getTask('/img/r1')?.status, 'pending', '拿掉的只是排队，任务还在')
    l.want('/img/r1')
    assert.deepEqual(imageLoaderState().queued, ['/img/r1'])
    l.unwant('/img/r0')
    l.unwant('/img/r1')
    await settleAll()
  })

  it('同一张图被两处关心：一处走了还在排队，两处都走了才拿掉', async () => {
    const l = useImageLoader()
    l.want('/img/c0') // 占住唯一的下载位
    l.want('/img/c1')
    l.want('/img/c1')
    assert.deepEqual(imageLoaderState().queued, ['/img/c1'], '两处登记只排一次队')
    l.unwant('/img/c1')
    assert.deepEqual(imageLoaderState().queued, ['/img/c1'], '还有一处在看，不能拿掉')
    l.unwant('/img/c1')
    assert.deepEqual(imageLoaderState().queued, [], '最后一处走了才拿掉')
    l.unwant('/img/c0')
    await settleAll()
    assert.deepEqual(started, ['/img/c0'])
  })

  it('点开过放大预览的图（prioritize）钉住：缩略图卸载了也要拉完，而且插到队首', async () => {
    const l = useImageLoader()
    l.want('/img/d0')
    l.want('/img/d1')
    l.want('/img/d2')
    l.prioritize('/img/d2')
    assert.deepEqual(imageLoaderState().queued, ['/img/d2', '/img/d1'])
    l.unwant('/img/d2')
    assert.deepEqual(imageLoaderState().queued, ['/img/d2', '/img/d1'], '钉住的不拿掉：放大预览正在等它')
    l.unwant('/img/d1')
    assert.deepEqual(imageLoaderState().queued, ['/img/d2'])
    l.unwant('/img/d0')
    await settleAll()
    assert.deepEqual(started, ['/img/d0', '/img/d2'])
  })

  it('已下完的图再登记不会重复下载，注销也不影响已经有的图', async () => {
    const l = useImageLoader()
    l.want('/img/e0')
    await finish('/img/e0')
    assert.equal(l.getTask('/img/e0')?.status, 'completed')
    l.want('/img/e0') // 往回翻又挂上
    l.unwant('/img/e0')
    l.unwant('/img/e0')
    assert.deepEqual(started, ['/img/e0'], '只下载过一次')
    assert.equal(l.getTask('/img/e0')?.status, 'completed')
    assert.ok(l.getDisplaySrc('/img/e0').startsWith('blob:'), '展示用的是已经下好的本地地址')
  })

  it('切换工作流：旧页面的缩略图卸载注销、新页面挂上登记，队列里只剩新页面要看的', async () => {
    const l = useImageLoader()
    const oldPage = ['/img/f-old1', '/img/f-old2', '/img/f-old3']
    const newPage = ['/img/f-new1', '/img/f-new2']
    for (const u of oldPage) l.want(u) // 旧页面挂上：第一张开始下，后两张排队
    for (const u of oldPage) l.unwant(u) // 切走：旧页面卸载
    for (const u of newPage) l.want(u) // 新页面挂上
    assert.deepEqual(imageLoaderState().queued, newPage, '旧页面排队的两张没有留在队里')
    for (const u of newPage) l.unwant(u)
    await settleAll()
    assert.deepEqual(started, ['/img/f-old1'], '旧页面只有已经在下的那一张拉完；新页面的图卸载注销后也没有再发请求')
  })
})
