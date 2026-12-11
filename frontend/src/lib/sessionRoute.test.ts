// 会话路由（#353 C1）：地址 /?wf=<工作流键> 与界面选中的工作流双向同步的纯规则 + 接线的源码契约。
//
// 规则本身（planRouteWrite / isDeepLinkPending / queryWithWorkflow）是纯函数，在这里穷举；
// 真实的 state → 地址 → state 回路、浏览器的后退 / 前进 / 刷新由 e2e（session-route 套件）在真浏览器里覆盖。
// 单测是编译到缓存目录里跑的，接线只能按源码文本检查。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import { isDeepLinkPending } from './notifyBus'
import {
  homeLocation,
  planRouteWrite,
  queryWithWorkflow,
  sameDeepLinkTarget,
  workflowKeyOf,
  type RouteWriteInput,
} from './sessionRoute'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'sessionRoute.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

/** 默认：在首页、界面选中 X、地址上没有 wf、用户点的、由界面变化触发、界面上次对上的是 X。 */
function input(over: Partial<RouteWriteInput> = {}): RouteWriteInput {
  return { routeName: 'home', query: {}, selectedKey: 'X', source: 'user', trigger: 'state', appliedWf: 'X', ...over }
}

describe('workflowKeyOf：会话所属的工作流键', () => {
  it('优先工作流号，没有就用会话号，去掉首尾空白，没有会话就是空串', () => {
    assert.equal(workflowKeyOf({ workflow_id: 'wf-1', session_id: 's-1' }), 'wf-1')
    assert.equal(workflowKeyOf({ session_id: 's-1' }), 's-1')
    assert.equal(workflowKeyOf({ workflow_id: '', session_id: 's-1' }), 's-1')
    assert.equal(workflowKeyOf({ workflow_id: ' wf-1 ' }), 'wf-1')
    assert.equal(workflowKeyOf(null), '')
    assert.equal(workflowKeyOf(undefined), '')
    assert.equal(workflowKeyOf({}), '')
  })
})

describe('queryWithWorkflow / homeLocation：地址上的参数', () => {
  it('去掉一次性的 wf / s / q，别的参数（如 rm_diag）原样保留，再写入 wf', () => {
    assert.deepEqual(queryWithWorkflow({ wf: 'old', s: 'sess-1', q: 'Q23', rm_diag: 'off' }, 'new'), { rm_diag: 'off', wf: 'new' })
    assert.deepEqual(queryWithWorkflow({ rm_diag: 'off' }, 'new'), { rm_diag: 'off', wf: 'new' })
    assert.deepEqual(queryWithWorkflow({}, 'new'), { wf: 'new' })
    assert.deepEqual(queryWithWorkflow(null, 'new'), { wf: 'new' })
    assert.deepEqual(queryWithWorkflow(undefined, 'new'), { wf: 'new' })
  })

  it('键为空 = 只去掉、不写（找不到目标时回到默认视图）', () => {
    assert.deepEqual(queryWithWorkflow({ wf: 'gone', s: 'sess-1', rm_diag: 'off' }, ''), { rm_diag: 'off' })
    assert.deepEqual(queryWithWorkflow({ wf: 'gone' }, ''), {})
  })

  it('保留重复参数（数组）与空值；不是字符串的值丢掉（避免把对象写进地址）', () => {
    assert.deepEqual(queryWithWorkflow({ a: ['1', '2'], b: null, c: 3, d: { x: 1 }, e: [1, '2', null] }, 'k'), {
      a: ['1', '2'],
      b: null,
      e: ['2', null],
      wf: 'k',
    })
  })

  it('homeLocation 给的是命名路由 home，带着同样的参数', () => {
    assert.deepEqual(homeLocation({ rm_diag: 'off', wf: 'old' }, 'new'), { name: 'home', query: { rm_diag: 'off', wf: 'new' } })
    assert.deepEqual(homeLocation({}, 'k'), { name: 'home', query: { wf: 'k' } })
    assert.deepEqual(homeLocation({ s: 'x' }, ''), { name: 'home', query: {} })
  })
})

describe('sameDeepLinkTarget：处理期间地址有没有被换掉', () => {
  it('三个字段都一样才算同一个目标', () => {
    assert.equal(sameDeepLinkTarget({ wf: 'a', sid: 'b', q: 'Q1' }, { wf: 'a', sid: 'b', q: 'Q1' }), true)
    assert.equal(sameDeepLinkTarget({ wf: 'a', sid: '', q: '' }, { wf: 'a', sid: 'b', q: '' }), false)
    assert.equal(sameDeepLinkTarget({ wf: 'a', sid: '', q: '' }, { wf: 'b', sid: '', q: '' }), false)
    assert.equal(sameDeepLinkTarget({ wf: 'a', sid: '', q: '' }, { wf: 'a', sid: '', q: 'Q2' }), false)
  })
})

describe('planRouteWrite：界面选中的工作流与地址不一致时，该不该写、怎么写', () => {
  it('不在首页（设置 / 归档 / 任务页…）一律不写，没有选中的会话也不写', () => {
    for (const name of ['work', 'settings', 'archive', 'group', 'projects', 'exec', undefined, null]) {
      assert.equal(planRouteWrite(input({ routeName: name })), 'none', String(name))
    }
    assert.equal(planRouteWrite(input({ selectedKey: '' })), 'none')
  })

  it('带着一次性参数 s / q 时不写：交给深链处理，处理完它自己写 wf', () => {
    assert.equal(planRouteWrite(input({ query: { s: 'sess-1' } })), 'none')
    assert.equal(planRouteWrite(input({ query: { wf: 'Y', q: 'Q23' } })), 'none')
    assert.equal(planRouteWrite(input({ query: { wf: 'Y', s: 'sess-1', q: 'Q23' } })), 'none')
  })

  it('地址与界面一致就不写（空白与数组写法也认）', () => {
    assert.equal(planRouteWrite(input({ query: { wf: 'X' } })), 'none')
    assert.equal(planRouteWrite(input({ query: { wf: ' X ' } })), 'none')
    assert.equal(planRouteWrite(input({ query: { wf: ['X', 'Z'] } })), 'none')
  })

  it('地址里没有 wf：补写，且是改写当前历史（页面刚打开、从别的页面回首页、无痕打开 / 都是这样），不论谁触发、谁选的', () => {
    for (const trigger of ['state', 'route'] as const) {
      for (const source of ['user', 'auto', 'route'] as const) {
        assert.equal(planRouteWrite(input({ query: {}, trigger, source })), 'replace', `${trigger}/${source}`)
      }
    }
    // 别的参数不影响：rm_diag 之类照样补写 wf（写的时候保留它，见 queryWithWorkflow）
    assert.equal(planRouteWrite(input({ query: { rm_diag: 'off' } })), 'replace')
  })

  it('用户在会话页里点了另一个会话：新增一条历史（后退回到上一个）', () => {
    assert.equal(planRouteWrite(input({ query: { wf: 'Y' }, appliedWf: 'Y', source: 'user', trigger: 'state' })), 'push')
  })

  it('程序兜底的选中（默认会话 / 服务端「当前会话」变了 / 归档后回退）：只改写当前历史，不新增', () => {
    assert.equal(planRouteWrite(input({ query: { wf: 'Y' }, appliedWf: 'Y', source: 'auto', trigger: 'state' })), 'replace')
  })

  it('由地址驱动的选中（后退 / 前进 / 站内深链）：地址本来就对，不写', () => {
    assert.equal(planRouteWrite(input({ query: { wf: 'Y' }, appliedWf: 'Y', source: 'route', trigger: 'state' })), 'none')
  })

  it('地址变了（后退 / 前进 / 点了站内链接）：地址说了算，不写、让深链处理去选中', () => {
    for (const source of ['user', 'auto', 'route'] as const) {
      assert.equal(planRouteWrite(input({ query: { wf: 'Y' }, appliedWf: 'Y', source, trigger: 'route' })), 'none', source)
    }
  })

  it('冷打开 /?wf=Y 时界面先选了占位的默认会话 X：占位不能把深链盖掉（地址上的 Y 界面还没应用过）', () => {
    // appliedWf 还是空（或别的）：界面从没和 Y 对上过
    for (const source of ['user', 'auto'] as const) {
      assert.equal(planRouteWrite(input({ query: { wf: 'Y' }, appliedWf: '', source, trigger: 'state' })), 'none', source)
      assert.equal(planRouteWrite(input({ query: { wf: 'Y' }, appliedWf: 'Z', source, trigger: 'state' })), 'none', source)
    }
  })

  it('一次完整的用户浏览：打开 → 点 Y → 点 Z，历史每次 +1；兜底改写不加', () => {
    // 1. 刚打开 / ：界面选了默认会话 A，地址没有 wf → 补写 A（replace）
    assert.equal(planRouteWrite(input({ selectedKey: 'A', query: {}, appliedWf: '', source: 'auto' })), 'replace')
    // 2. 用户点 B：地址是 A 且 A 是界面上次对上的 → push B
    assert.equal(planRouteWrite(input({ selectedKey: 'B', query: { wf: 'A' }, appliedWf: 'A', source: 'user' })), 'push')
    // 3. 用户点 C：地址是 B → push C
    assert.equal(planRouteWrite(input({ selectedKey: 'C', query: { wf: 'B' }, appliedWf: 'B', source: 'user' })), 'push')
    // 4. 后退：地址回到 B（trigger=route）→ 不写；界面由深链处理去选 B（source=route）→ 地址已是 B，一致
    assert.equal(planRouteWrite(input({ selectedKey: 'C', query: { wf: 'B' }, appliedWf: 'C', source: 'user', trigger: 'route' })), 'none')
    assert.equal(planRouteWrite(input({ selectedKey: 'B', query: { wf: 'B' }, appliedWf: 'B', source: 'route', trigger: 'state' })), 'none')
    // 5. B 被归档，界面兜底选了 D：地址是 B 且 B 是上次对上的 → 改写成 D，不新增
    assert.equal(planRouteWrite(input({ selectedKey: 'D', query: { wf: 'B' }, appliedWf: 'B', source: 'auto' })), 'replace')
  })
})

describe('isDeepLinkPending（会话路由版）：地址上的目标界面是否已经应用', () => {
  it('地址说去 Y、界面还在 X：还没处理；界面已经是 Y：处理完了', () => {
    assert.equal(isDeepLinkPending('home', { wf: 'Y' }, 'X'), true)
    assert.equal(isDeepLinkPending('home', { wf: 'Y' }, 'Y'), false)
    assert.equal(isDeepLinkPending('home', { wf: ' Y ' }, 'Y'), false, '空白不算不同')
    assert.equal(isDeepLinkPending('home', { wf: ['Y', 'Z'] }, 'Y'), false)
  })

  it('界面什么都没选（刚打开）：地址上有目标就算还没处理', () => {
    assert.equal(isDeepLinkPending('home', { wf: 'Y' }, ''), true)
  })

  it('带着 s / q 的一律算还没处理（一次性目标，处理完才会去掉），哪怕 wf 已经与界面一致', () => {
    assert.equal(isDeepLinkPending('home', { wf: 'Y', s: 'sess-1' }, 'Y'), true)
    assert.equal(isDeepLinkPending('home', { s: 'sess-1' }, 'Y'), true)
    assert.equal(isDeepLinkPending('home', { wf: 'Y', q: 'Q23' }, 'Y'), true)
    assert.equal(isDeepLinkPending('home', { wf: 'Y', q: 'Q23' }, 'Y', true), true, '正在写地址也不影响一次性目标')
  })

  it('正在把界面的选中写回地址：地址是旧的、界面才是新的，不算深链', () => {
    assert.equal(isDeepLinkPending('home', { wf: 'X' }, 'Y', true), false)
    assert.equal(isDeepLinkPending('home', { wf: 'X' }, 'Y', false), true)
  })

  it('没有 wf（也没有 s）= 没有深链；不在首页永远不算', () => {
    assert.equal(isDeepLinkPending('home', {}, 'X'), false)
    assert.equal(isDeepLinkPending('home', { q: 'Q23' }, 'X'), false, '只有 q、没有 wf：不算（旧语义）')
    assert.equal(isDeepLinkPending('home', null, 'X'), false)
    for (const name of ['work', 'settings', 'archive', 'group', undefined]) {
      assert.equal(isDeepLinkPending(name, { wf: 'Y', s: 'sess-1' }, 'X'), false, String(name))
    }
  })

  it('不传界面选中的键：沿用旧语义（带了 wf 或 s 就算）', () => {
    assert.equal(isDeepLinkPending('home', { wf: 'Y' }), true)
    assert.equal(isDeepLinkPending('home', { s: 'sess-1' }), true)
    assert.equal(isDeepLinkPending('home', {}), false)
  })
})

describe('会话路由的接线（源码契约；真实回路见 e2e 的 session-route 套件）', () => {
  const runtime = read('composables/useNotifyRuntime.ts')
  const session = read('stores/session.ts')
  const view = read('views/FeedbackView.vue')
  const cross = read('composables/useCrossModeNotice.ts')

  it('useNotifyRuntime：选中变化经 planRouteWrite 决定怎么写；写的时候置 routeWriting；push / replace 都走命名路由 home（带上别的参数）', () => {
    assert.match(runtime, /planRouteWrite\(/)
    assert.match(runtime, /routeWriting\.value = true/)
    assert.match(runtime, /routeWriting\.value = false/)
    assert.match(runtime, /router\[d\.mode\]\(homeLocation\(route\.query, d\.key\)\)/)
    // 地址驱动的选中标明来源，状态变化的监听才知道不用再写回去
    assert.match(runtime, /selectSession\(target, \{ source: 'route' \}\)/)
  })

  it('useNotifyRuntime：写地址之前先等对话框的哨兵历史弹完（新建会话 → 进入会话是先关对话框、同时选中新会话，否则回退会把刚写的地址又退回去）', () => {
    assert.match(runtime, /import \{ settleDialogHistory \} from '\.\/useDialogBackGesture'/)
    const settle = runtime.indexOf('await settleDialogHistory()')
    const write = runtime.indexOf('await router[d.mode](')
    assert.ok(settle >= 0 && write > settle, 'router[d.mode] 之前要 await settleDialogHistory()')
  })

  it('useNotifyRuntime：等待期间地址被别的导航换掉就放弃这次写（后到的导航为准），写完回落 routeWriting 时补判一遍深链（notify-gate「多标签页」抓到的竞态）', () => {
    // 排队的写在等宏任务，等的这段时间里到来的深链会被 routeWriting 忽略；不放弃的话，排队时的选中会把它盖回去
    assert.match(runtime, /const targetBefore = routeTarget\(\)\s*\n\s*await settleDialogHistory\(\)/)
    assert.match(runtime, /if \(routeTarget\(\) !== targetBefore\) \{[\s\S]*?continue\s*\n\s*\}/)
    // 比较的只是与「打开哪个会话」有关的部分，rm_diag 之类无关参数的变化不算别的导航
    assert.match(runtime, /const \{ wf, sid, q \} = deepLinkTarget\(route\.query\)\s*\n\s*return \[String\(route\.name \?\? ''\), wf, sid, q\]/)
    // 被忽略过的深链要补判：routeWriting 回落时重新走一遍 openDeepLink
    assert.match(runtime, /watch\(routeWriting, writing => \{\s*\n\s*if \(!writing\) void openDeepLink\(\)/)
    // 放弃发生在清掉 desired 之后、写地址之前
    const drop = runtime.indexOf('if (routeTarget() !== targetBefore)')
    const write = runtime.indexOf('await router[d.mode](')
    assert.ok(drop >= 0 && write > drop, '放弃的判断要在 router[d.mode] 之前')
  })

  it('useNotifyRuntime：深链处理完留着 wf（不再整串去掉）、找不到目标时提示并回到默认视图、取数出错不提示「找不到」', () => {
    assert.match(runtime, /homeLocation\(route\.query, key\)/)
    assert.match(runtime, /找不到要打开的会话/)
    assert.match(runtime, /if \(!resolved && !errored\)/)
    // 处理期间用户已经走到别的页面：不能把人拽回首页
    assert.match(runtime, /route\.name === 'home' && sameDeepLinkTarget\(/)
  })

  it('stores/session：默认选中（页面刚打开 / 兜底）标 auto，其余默认是用户', () => {
    assert.match(session, /let lastSelectionSource: SelectionSource = 'user'/)
    assert.match(session, /function selectSession\(session: FeedbackSession \| null, opts: \{ source\?: SelectionSource \} = \{\}\)/)
    const autos = session.match(/selectSession\([^)]*\{ source: 'auto' \}\)/g) ?? []
    assert.ok(autos.length >= 2, `默认选中的调用点应当标 auto，现在只有 ${autos.length} 处`)
    assert.match(session, /selectionSource,/)
  })

  it('FeedbackView：「深链还没处理完」与界面选中的工作流比；从任务页 / 群聊回来的会话直接带着 ?wf= 走命名路由，不再先回 `/`', () => {
    assert.match(view, /isDeepLinkPending\(route\.name, route\.query, selectedWfKey\.value, routeWriting\.value\)/)
    assert.doesNotMatch(view, /isDeepLinkPending\(route\.name, route\.query\)/)
    assert.match(view, /homeLocation\(\{\}, item\.workflow_id \|\| item\.id\)/)
    assert.match(view, /router\.push\(homeLocation\(\{\}, workflowId\)\)/)
    assert.match(view, /selectSession\(target, \{ source: 'route' \}\)/)
  })

  it('useCrossModeNotice：点「查看」直接带着目标工作流回会话页（记住的 RelayMesh 位置里带着旧的 ?wf=，先选中再跳会被改回去）', () => {
    assert.match(cross, /router\.push\(homeLocation\(\{\}, workflowKeyOf\(target\)\)\)/)
    assert.match(cross, /selectSession\(target, \{ source: 'route' \}\)/)
  })
})
