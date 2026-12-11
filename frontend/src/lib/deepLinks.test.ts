// Hub 生成的站内深链（internal/deeplink）与网页路由 / 页面参数之间的契约检查（#332）。
//
// 背景：ntfy 推送与浏览器通知的「点击打开」地址由 Hub 拼出来（?wf= / ?s= / ?q= / /work/<工作流>?task= / /exec/r/<线程>?run= ……），
// 网页这一头靠路由与各页面读 route.query 接住。两头各改各的，最容易出现的事故是：网页把参数改名或路由改了路径，
// Hub 还在发旧地址，点开通知「落在不对的地方」却没有任何报错。这里把两头的约定写成同一份 golden（deepLinks.golden.json），
// Go 一侧 internal/deeplink/deeplink_test.go 核对「builder(args) 生成的地址 == link」，这里核对「link 能被网页接住」：
//   - route 是 router/index.ts 里的路径原文，链接的路径能被它匹配，路径参数解码后就是 Hub 传进去的编号（含空格 / 斜杠 / 中文）；
//   - query 里的每个键都有页面在读（home 走真实的 deepLinkTarget / isDeepLinkPending，其余页面按源码里的 route.query.<键> 检查）；
//   - 链接里的键顺序与 golden 一致（Hub 固定 wf → s / q，不随 map 顺序抖动）。
// 单测是编译到缓存目录里跑的，只能按源码文本检查；真实的点击落点由 e2e（ntfy-links 套件）在真浏览器里覆盖。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import { deepLinkTarget, isDeepLinkPending } from './notifyBus'

interface GoldenCase {
  name: string
  builder: string
  args: string[]
  link: string
  route: string
  query: string[]
  consumer?: string
  target?: { wf: string; sid: string; q: string }
}

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'deepLinks.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

const golden = JSON.parse(read('lib/deepLinks.golden.json')) as { cases: GoldenCase[] }
const router = read('router/index.ts')

/** 把 vue-router 的路径写法（这里只用到 :param 与 :param?）翻成正则，匹配后返回解码过的路径参数；不匹配返回 null。 */
function matchRoute(route: string, pathname: string): Record<string, string> | null {
  // 子路由在 router 里写相对路径（r/:key），它的父路由是 /exec
  const full = route.startsWith('/') ? route : `/exec/${route}`
  const names: string[] = []
  let pattern = ''
  for (const seg of full.split('/').filter(Boolean)) {
    const m = /^:(\w+)(\?)?$/.exec(seg)
    if (!m) {
      pattern += `/${seg.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}`
      continue
    }
    names.push(m[1])
    pattern += m[2] ? '(?:/([^/]+))?' : '/([^/]+)'
  }
  const hit = new RegExp(`^${pattern || '/'}/?$`).exec(pathname)
  if (!hit) return null
  const params: Record<string, string> = {}
  names.forEach((n, i) => {
    params[n] = hit[i + 1] === undefined ? '' : decodeURIComponent(hit[i + 1])
  })
  return params
}

function parse(link: string): { pathname: string; keys: string[]; query: Record<string, string> } {
  const u = new URL(link, 'https://hub.example')
  const keys: string[] = []
  const query: Record<string, string> = {}
  u.searchParams.forEach((v, k) => {
    keys.push(k)
    query[k] = v
  })
  return { pathname: u.pathname, keys, query }
}

describe('Hub 深链契约（#332）：golden 自检', () => {
  it('每一种 builder 都有用例，每个用例的页面文件都存在', () => {
    const builders = new Set(golden.cases.map(c => c.builder))
    for (const want of ['Home', 'Confirm', 'Group', 'WorkTask', 'WorkOffered', 'Exec', 'ExecRun']) {
      assert.ok(builders.has(want), `golden 里没有 ${want} 的用例：这种深链没被契约覆盖`)
    }
    for (const c of golden.cases) {
      if (c.consumer) assert.ok(existsSync(join(srcDir(), c.consumer)), `${c.name}：找不到页面文件 ${c.consumer}`)
    }
  })
})

describe('Hub 深链契约（#332）：路由与路径参数', () => {
  for (const c of golden.cases) {
    it(`${c.name}：${c.link}`, () => {
      // 路由确实是这样写的
      assert.ok(router.includes(`path: '${c.route}'`), `router/index.ts 里没有 path: '${c.route}'：路由改了路径，Hub 发出去的地址就落空了`)

      const { pathname, keys } = parse(c.link)
      const params = matchRoute(c.route, pathname)
      assert.ok(params, `${c.link} 匹配不上路由 ${c.route}`)

      // 路径参数解码后就是 Hub 传进去的编号（带空格 / 斜杠 / 中文的工作流编号、群聊编号都不能走样）
      const want: Record<string, string | undefined> = {
        Group: params.groupId,
        WorkTask: params.workflowId,
        WorkOffered: params.workflowId,
        ExecRun: params.key,
      }
      if (c.builder in want && c.route !== '/exec') {
        assert.equal(want[c.builder], c.args[0].trim(), `${c.name}：路径参数解码后与传入的编号不一致`)
      }

      // 键顺序与 golden 一致
      assert.deepEqual(keys, c.query, `${c.name}：链接里的查询键（含顺序）与 golden 不一致`)
    })
  }
})

describe('Hub 深链契约（#332）：页面读的参数', () => {
  it('主界面（/?wf= / ?s= / ?q=）：真实的 deepLinkTarget 解析出 golden 里写的目标，isDeepLinkPending 与之一致', () => {
    const homes = golden.cases.filter(c => c.route === '/')
    assert.ok(homes.length >= 5, '主界面的深链用例太少')
    for (const c of homes) {
      const { query } = parse(c.link)
      const got = deepLinkTarget(query)
      if (c.target) {
        assert.deepEqual(got, c.target, `${c.name}：deepLinkTarget(${JSON.stringify(query)}) 解析出的目标不对`)
      } else {
        assert.deepEqual(got, { wf: '', sid: '', q: '' }, `${c.name}：没有参数时不该解析出目标`)
      }
      const pending = !!(got.wf || got.sid)
      assert.equal(isDeepLinkPending('home', query), pending, `${c.name}：isDeepLinkPending 与是否带 wf / s 不一致`)
      assert.equal(isDeepLinkPending('work', query), false, `${c.name}：只有 home 路由才算有待处理的深链`)
    }
  })

  it('主界面：处理深链的是 useNotifyRuntime，它读的就是这两个函数，并在选中后点名确认卡', () => {
    const src = read('composables/useNotifyRuntime.ts')
    // 会话路由（#353 C1）：处理完的地址一直带着 ?wf=<当前工作流>，所以「还没处理完」要和界面选中的工作流比（selectedKey）
    assert.match(src, /isDeepLinkPending\(route\.name, route\.query, selectedKey\.value, routeWriting\.value\)/)
    assert.match(src, /const started = deepLinkTarget\(route\.query\)\s*\n\s*const \{ wf, sid, q \} = started/)
    assert.match(src, /focusWhenLoaded/)
  })

  it('确认项编号写法与 Hub 一致：Q + 不带前导 0 的 1~6 位整数，其余当作没有（只打开工作流）', () => {
    for (const ok of ['Q1', 'Q23', 'Q123456', ' Q23 ']) {
      assert.equal(deepLinkTarget({ wf: 'w', q: ok }).q, ok.trim(), `${ok} 应被接受`)
    }
    for (const bad of ['Q0', 'Q01', 'Q1234567', 'q1', '23', 'Q1&wf=other', '']) {
      assert.equal(deepLinkTarget({ wf: 'w', q: bad }).q, '', `${JSON.stringify(bad)} 应被忽略`)
    }
  })

  it('其余页面（任务页 ?task= / ?quick=、模型线程页 ?run=）：每个键都有页面在读，读的是 route.query.<键>', () => {
    const others = golden.cases.filter(c => c.route !== '/' && c.query.length > 0)
    assert.ok(others.length >= 4, '带参数的非主界面深链用例太少')
    for (const c of others) {
      assert.ok(c.consumer, `${c.name}：带参数的用例必须写明读参数的页面（consumer）`)
      const src = read(c.consumer!)
      for (const key of c.query) {
        assert.match(src, new RegExp(`route\\.query\\.${key}\\b`), `${c.name}：${c.consumer} 里没有读 route.query.${key}：参数改名了，Hub 发出去的地址就落空了`)
      }
    }
  })
})
