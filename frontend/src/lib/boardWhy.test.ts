// 运行：pnpm --dir frontend run test:unit
// 任务板「归板原因」（#280）的前端部分：任务页横幅的数据规整与文案，分支派单「不同板」的说明；
// 以及源码级防线——单测不能挂载 Vue 组件（与 branchAssign.test.ts 同一做法），所以确认接口层、仓库与页面确实接上了它们，防止以后改版悄悄丢掉。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import { unsharedAssignHint, branchAssignStatus } from './branch'
import { INHERITED_BOARD_ASIDE, boardWhyAside, boardWhyTitle, inheritedBoardLine, normalizeBoardWhy } from './workItems'

/** 单测是编译到缓存目录里跑的，不能用 import.meta.url 找源码；从当前目录往 frontend/src 找。 */
function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'boardWhy.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

const WHY = {
  code: 'pinned_by_tasks',
  text: '这个工作流名下已有 3 个任务钉在自己的独立任务板上，所以一直用这张板（这个工作流的会话目录现在属于项目 idcm）',
  pinned: 3,
  board_key: 'w:wf-x',
  dir_board_key: 'p2',
}

describe('normalizeBoardWhy：接口里的 board_why 规整（旧服务端 / 异常形状都当作没有）', () => {
  it('完整的对象原样规整；文字去掉首尾空白，个数取非负整数', () => {
    const w = normalizeBoardWhy({ ...WHY, text: `  ${WHY.text}  `, pinned: 3.9 })
    assert.deepEqual(w, { ...WHY })
    assert.equal(normalizeBoardWhy({ ...WHY, pinned: -2 })?.pinned, 0)
    assert.equal(normalizeBoardWhy({ ...WHY, pinned: 'x' })?.pinned, 0)
    assert.equal(normalizeBoardWhy({ ...WHY, code: 'pinned_by_modules' })?.code, 'pinned_by_modules')
  })

  it('缺字段 / 代码不认识 / 说明为空 / 不是对象：一律 null，页面不画横幅', () => {
    for (const bad of [undefined, null, 0, 'pinned_by_tasks', [], {}, { ...WHY, code: 'project_dir' }, { ...WHY, code: 'mystery' }, { ...WHY, text: '' }, { ...WHY, text: '   ' }, { ...WHY, text: 5 }]) {
      assert.equal(normalizeBoardWhy(bad), null, JSON.stringify(bad))
    }
    // 板的 key 缺了不致命：给空串（横幅按「不是独立板」的后果说话，不会把话说成别的）
    assert.equal(normalizeBoardWhy({ code: 'pinned_by_tasks', text: 'x', pinned: 1 })?.board_key, '')
  })

  it('inherited（#284，分支沿用主会话的板）：带上主会话的编号与标题，钉住个数恒为 0；别的情形不带这两项', () => {
    const inh = {
      code: 'inherited',
      text: '这个工作流是主会话 wf-main 的分支，会话目录没有登记进别的项目，所以沿用主会话所在的任务板（项目 main 的任务板）',
      pinned: 0,
      board_key: 'p1',
      dir_board_key: 'w:wf-br',
      from: ' wf-main ',
      from_title: ' 支付重构 ',
    }
    assert.deepEqual(normalizeBoardWhy(inh), { ...inh, from: 'wf-main', from_title: '支付重构' })
    // 标题读不出来（服务端没带 / 空白）：只带编号；编号也没有：两项都不带，页面退回不带名字的一行
    const noTitle = normalizeBoardWhy({ ...inh, from_title: '  ' })
    assert.equal(noTitle?.from, 'wf-main')
    assert.equal('from_title' in (noTitle ?? {}), false)
    const bare = normalizeBoardWhy({ ...inh, from: undefined, from_title: undefined })
    assert.equal('from' in (bare ?? {}), false)
    assert.equal(bare?.code, 'inherited')
    // pinned_* 不吸收 from / from_title（它们不是沿用，带上只会让页面说错话）
    const pinned = normalizeBoardWhy({ ...WHY, from: 'wf-main', from_title: 'x' })
    assert.equal('from' in (pinned ?? {}), false)
    assert.equal('from_title' in (pinned ?? {}), false)
    // 说明文字为空照样当作没有
    assert.equal(normalizeBoardWhy({ ...inh, text: '' }), null)
  })
})

describe('分支沿用主会话的板（#284）：任务页那一行', () => {
  it('「任务板沿用主会话「X」」：X 是主会话标题，读不出来退回工作流编号，再读不出来不带名字', () => {
    assert.equal(inheritedBoardLine({ code: 'inherited', from: 'wf-main', from_title: '支付重构' }), '任务板沿用主会话「支付重构」')
    assert.equal(inheritedBoardLine({ code: 'inherited', from: 'wf-main' }), '任务板沿用主会话「wf-main」')
    assert.equal(inheritedBoardLine({ code: 'inherited' }), '任务板沿用主会话')
  })

  it('只有 inherited 才有这一行：钉住的提示（pinned_*）与没有提示都是空串，不会把「钉住」说成「沿用」', () => {
    assert.equal(inheritedBoardLine({ code: 'pinned_by_tasks', from: 'wf-main', from_title: 'x' }), '')
    assert.equal(inheritedBoardLine({ code: 'pinned_by_modules' }), '')
    assert.equal(inheritedBoardLine(null), '')
    assert.equal(inheritedBoardLine(undefined), '')
  })

  it('一句话说明能做什么：已有的只读，可以新建自己的、接手派给你的', () => {
    assert.match(INHERITED_BOARD_ASIDE, /只读/)
    assert.match(INHERITED_BOARD_ASIDE, /新建自己的任务/)
    assert.match(INHERITED_BOARD_ASIDE, /接手派给你的任务/)
  })
})

describe('归板提示的文案', () => {
  it('标题按钉住它的是任务还是规划节点', () => {
    assert.equal(boardWhyTitle({ code: 'pinned_by_tasks' }), '任务还留在原来的任务板上')
    assert.equal(boardWhyTitle({ code: 'pinned_by_modules' }), '规划节点还留在原来的任务板上')
  })

  it('补充说明：钉在独立板上说「不能互相派单、编号独立、不在项目板里」；钉在项目板上说「会话目录已不在项目里」；都强调不影响使用', () => {
    const solo = boardWhyAside({ board_key: 'w:wf-x' })
    assert.match(solo, /不影响使用/)
    assert.match(solo, /不能和项目里的其他工作流互相派单/)
    assert.match(solo, /任务编号也是独立的/)
    const proj = boardWhyAside({ board_key: 'p3' })
    assert.match(proj, /不影响使用/)
    assert.match(proj, /仍在原来的项目任务板上/)
    assert.doesNotMatch(proj, /互相派单/, '钉在项目板上时派单照旧，不能说成派不了')
    // 板 key 读不出来（空串）时按项目板的说法：不夸大后果
    assert.doesNotMatch(boardWhyAside({ board_key: '' }), /互相派单/)
  })
})

describe('分支派单「不同板」的说明（unsharedAssignHint）', () => {
  const note = '分支名下已有 2 个任务钉在自己的独立任务板上，所以一直用这张板（分支的会话目录现在属于项目 a）'

  it('已有任务 / 规划节点（pinned_*）：登记目录换不了板，不能再劝人去登记目录；要你来决定', () => {
    for (const board_reason of ['pinned_by_tasks', 'pinned_by_modules'] as const) {
      const h = unsharedAssignHint({ board_reason, board_note: note })
      assert.match(h, /不在同一张任务板上/)
      assert.ok(h.includes(note), '带上服务端的事实说明')
      assert.match(h, /登记目录换不了板/)
      assert.match(h, /暂时派不了单/)
      assert.match(h, /需要你来决定/)
      assert.match(h, /并入项目板/)
      assert.doesNotMatch(h, /把目录登记进主会话所在的项目之后才能派单/, '这种情形登记目录没用，不能再这么劝')
    }
  })

  it('还没有任务的（目录没登记 / 还没有会话）：先登记目录，登记完成之前别建任务', () => {
    for (const board_reason of ['dir_not_registered', 'no_session_dir'] as const) {
      const h = unsharedAssignHint({ board_reason, board_note: '分支的会话目录没有登记进任何项目，所以落在自己的独立任务板上' })
      assert.match(h, /在项目页把目录登记进主会话所在的项目之后才能派单/)
      assert.match(h, /登记完成之前不要让它先建任务或规划节点/)
      assert.match(h, /之后登记目录也不会自动换板/)
    }
  })

  it('在另一个项目里：改登记到主会话所在的项目；主会话自己不在项目板上：两边登记进同一个项目', () => {
    assert.match(unsharedAssignHint({ board_reason: 'project_dir', board_note: '分支的会话目录属于项目 c，不是主会话所在的项目' }), /改登记到主会话所在的项目/)
    const main = unsharedAssignHint({ board_reason: 'project_dir', main_board_reason: 'dir_not_registered', board_note: '主会话自己的会话目录没有登记进任何项目' })
    assert.match(main, /把主会话与分支的目录登记进同一个项目/)
    assert.doesNotMatch(main, /改登记到/)
  })

  it('分支沿用主会话的板（#284），而主会话自己不在项目板上：只要把主会话的目录登记进项目，不用再登记分支的目录', () => {
    const h = unsharedAssignHint({ board_reason: 'inherited', main_board_reason: 'dir_not_registered', board_note: '主会话自己的会话目录没有登记进任何项目' })
    assert.match(h, /不在同一张任务板上/)
    assert.match(h, /把主会话的会话目录登记进项目之后才能派单/)
    assert.match(h, /不需要再登记分支的目录/)
    assert.match(h, /登记完成之前，不要让主会话或分支先建任务或规划节点/)
    assert.doesNotMatch(h, /把主会话与分支的目录登记进同一个项目/, '沿用的分支不需要登记自己的目录，不能再这么劝')
    // 主会话没给原因（旧服务端 / 读不出来）时的退路：仍然只劝登记主会话的目录
    const lone = unsharedAssignHint({ board_reason: 'inherited' })
    assert.match(lone, /分支沿用的是主会话的板/)
    assert.match(lone, /把主会话的会话目录登记进项目之后才能派单/)
  })

  it('主会话自己名下已有任务把它钉在别的板上（#284）：登记目录换不了板，要你来决定；不能劝人去登记目录', () => {
    for (const main_board_reason of ['pinned_by_tasks', 'pinned_by_modules'] as const) {
      for (const board_reason of ['inherited', 'dir_not_registered'] as const) {
        const h = unsharedAssignHint({ board_reason, main_board_reason, board_note: '主会话名下已有 2 个任务钉在自己的独立任务板上' })
        assert.match(h, /主会话自己名下已有任务或规划节点把它钉在了现在这张板上/)
        assert.match(h, /登记目录换不了板/)
        assert.match(h, /需要你来决定/)
        assert.match(h, /并入项目板/)
        assert.doesNotMatch(h, /登记进同一个项目之后才能派单/)
      }
    }
  })

  it('旧服务端没给原因：保留原来的两种可能，并多提醒一句「已有任务时登记目录也不会换板」', () => {
    const h = unsharedAssignHint({})
    assert.match(h, /不在同一张任务板上/)
    assert.match(h, /还没有会话/)
    assert.match(h, /登记进主会话所在的项目/)
    assert.match(h, /登记目录也不会自动换板/)
  })

  it('branchAssignStatus 的 unshared 说明就是它（芯片与悬停说明说同一件事）', () => {
    const assign = { open: true, board_shared: false, board_reason: 'pinned_by_tasks' as const, board_note: note }
    const s = branchAssignStatus({ assign, expose: { history: 'full', decide: true, say: true, params: 'resident', launch: false, tasks: 'assign' } })
    assert.equal(s.kind, 'unshared')
    assert.equal(s.hint, unsharedAssignHint(assign))
  })
})

describe('接线（源码级）', () => {
  it('接口层：list() 带 board_why 并经 normalizeBoardWhy 规整；BranchAssign 带三项可选的原因字段', () => {
    const api = read('api/workItems.ts')
    assert.match(api, /board_why: normalizeBoardWhy\(data\.board_why\)/)
    assert.match(api, /board_why: BoardWhy \| null/)
    const br = read('api/branches.ts')
    const assign = /export interface BranchAssign \{([\s\S]*?)\n\}/.exec(br)
    assert.ok(assign, '找不到 BranchAssign')
    for (const f of ['board_reason?: BoardWhyCode', 'main_board_reason?: BoardWhyCode', 'board_note?: string']) assert.ok(assign[1].includes(f), `BranchAssign 缺 ${f}`)
  })

  it('仓库：只在选了工作流时记下 board_why，切换工作流立刻清掉（不让上一个工作流的提示留在新页面上）', () => {
    const store = read('stores/workItems.ts')
    assert.match(store, /boardWhy\.value = filter\.workflowId \? res\.board_why : null/)
    const switchBody = /function setWorkflow\([^)]*\)[^{]*\{([\s\S]*?)\n  \}/.exec(store)
    assert.ok(switchBody, '找不到切换工作流的函数')
    assert.match(switchBody[1], /boardWhy\.value = null/)
    assert.match(store, /\n {4}boardWhy,\n/, '仓库要导出 boardWhy')
  })

  it('页面：横幅只在有 board_why 时画，标题 / 补充说明来自 lib，正文是服务端的说明', () => {
    const page = read('components/work/WorkPage.vue')
    // 钉住的提示（琥珀色警告）与沿用的一行说明（#284，不是警告）互斥：inherited 不能走进琥珀色的那一块
    assert.match(page, /v-if="store\.boardWhy && store\.boardWhy\.code !== 'inherited'"/)
    assert.match(page, /v-else-if="store\.boardWhy"/)
    // 端到端套件（branch-board-why）按这四个 data-testid 找元素，改名要两边一起改
    for (const tid of ['work-board-why', 'work-board-why-title', 'work-board-why-text', 'work-board-why-aside']) {
      assert.ok(page.includes(`data-testid="${tid}"`), `WorkPage.vue 里应有 data-testid="${tid}"`)
    }
    assert.match(page, /:data-code="store\.boardWhy\.code"/)
    assert.match(page, /boardWhyTitle\(store\.boardWhy\)/)
    assert.match(page, /boardWhyAside\(store\.boardWhy\)/)
    assert.match(page, /\{\{ store\.boardWhy\.text \}\}/)
    // 沿用主会话的板那一行：端到端套件（branch-board-inherit）按这几个 data-testid 找元素
    for (const tid of ['work-board-inherited', 'work-board-inherited-line', 'work-board-inherited-aside']) {
      assert.ok(page.includes(`data-testid="${tid}"`), `WorkPage.vue 里应有 data-testid="${tid}"`)
    }
    assert.match(page, /inheritedBoardLine\(store\.boardWhy\)/)
    assert.match(page, /\{\{ INHERITED_BOARD_ASIDE \}\}/)
    assert.match(page, /:title="store\.boardWhy\.text"/, '完整的事实说明放在悬停提示里')
  })

  it('新建分支窗口（#284）：写明分支默认沿用主会话的板、能做什么；目录登记在别的项目里就改用那个项目的板', () => {
    const dialog = read('components/branch/NewBranchDialog.vue')
    assert.ok(dialog.includes('分支默认沿用主会话的任务板'), '新建分支窗口里应说明默认沿用主会话的板')
    assert.ok(dialog.includes('别人建的任务只读'), '要写明沿用的板上能做什么')
    assert.ok(dialog.includes('登记在别的项目里，分支就改用那个项目的板'), '要写明目录在别的项目里会怎样')
    assert.ok(!dialog.includes('目录登记进项目之前，分支里不要先建任务'), '分支默认沿用主会话的板之后，不再要求先登记目录')
  })

  it('Go 的 JSON 标签与前端字段一致（读 Go 源码核对，防两边悄悄漂移）', () => {
    const roots = [join(process.cwd(), 'internal', 'store', 'branch_status.go'), join(process.cwd(), '..', 'internal', 'store', 'branch_status.go')]
    const file = roots.find(p => existsSync(p))
    if (!file) return // 从别的目录跑（读不到 Go 源码）时跳过，其余用例照常
    const go = readFileSync(file, 'utf8')
    for (const tag of ['board_reason', 'main_board_reason', 'board_note']) {
      assert.ok(go.includes(`json:"${tag},omitempty"`), `Go 的 branch_status.go 里应有 json:"${tag},omitempty"`)
    }
    // 归板原因代码：前端的联合类型要覆盖 Go 里的全部常量
    const board = readFileSync(file.replace('branch_status.go', 'board.go'), 'utf8')
    const codes = [...board.matchAll(/BoardWhy\w+\s*=\s*"([a-z_]+)"/g)].map(m => m[1]).sort()
    assert.deepEqual(codes, ['dir_not_registered', 'inherited', 'no_session_dir', 'own_board', 'pinned_by_modules', 'pinned_by_tasks', 'project_dir'])
    const lib = read('lib/workItems.ts')
    const union = /export type BoardWhyCode =([^\n]+)/.exec(lib)
    assert.ok(union, '找不到 BoardWhyCode')
    for (const c of codes) assert.ok(union[1].includes(`'${c}'`), `BoardWhyCode 缺 ${c}`)
  })
})
