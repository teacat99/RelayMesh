// 运行：pnpm --dir frontend run test:unit
// 分支任务板模式（#379）的界面逻辑：接口数据的规整、开关的显示与说明、弹窗里的事实、能不能提交与请求体（含删除的第二道确认）、结果的一句话。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import {
  BOARD_MODE_DELETE_NOTE,
  BOARD_MODE_MERGE_NOTE,
  BOARD_MODE_OPTIONS,
  boardModeActiveOption,
  boardModeBarShown,
  boardModeContentSummary,
  boardModeDialogTitle,
  boardModeLine,
  boardModePlanLines,
  boardModeResultText,
  boardModeSubmitBlock,
  buildBoardModeRequest,
  normalizeBoardModePlan,
  normalizeBoardModeResult,
  normalizeBoardModeView,
  renumberText,
  type BoardModePlan,
} from './boardMode'

function plan(over: Partial<BoardModePlan> = {}): BoardModePlan {
  return {
    workflow_id: 'wf-br',
    parent: 'wf-main',
    target: 'inherit',
    mode: 'own',
    same: false,
    from_board: 'w:wf-br',
    to_board: 'p1',
    parent_board: 'p1',
    own_board: 'w:wf-br',
    blocked: '',
    items: 0,
    open_items: 0,
    modules: 0,
    samples: [],
    choices: [],
    merge_blocked: '',
    return_tasks: 0,
    left_behind: 0,
    ...over,
  }
}

describe('normalizeBoardModeView', () => {
  it('规整完整的响应', () => {
    const v = normalizeBoardModeView({
      workflow_id: 'wf-br', is_branch: true, active: true, parent: 'wf-main', parent_title: '主会话', mode: 'own', effective: 'own',
      board_key: 'w:wf-br', parent_board_key: 'p1', own_board_key: 'w:wf-br', why_code: 'own_board', why: '说明', switchable: true,
    })
    assert.ok(v)
    assert.equal(v.workflow_id, 'wf-br')
    assert.equal(v.is_branch, true)
    assert.equal(v.active, true)
    assert.equal(v.mode, 'own')
    assert.equal(v.effective, 'own')
    assert.equal(v.switchable, true)
    assert.equal(v.reason, '')
    assert.equal(v.parent_title, '主会话')
  })

  it('不是对象、缺工作流编号都当作没有；不认识的模式 / 形态回落到自动 / 空', () => {
    assert.equal(normalizeBoardModeView(null), null)
    assert.equal(normalizeBoardModeView('x'), null)
    assert.equal(normalizeBoardModeView({ is_branch: true }), null)
    const v = normalizeBoardModeView({ workflow_id: 'w', mode: 'shared', effective: 'weird' })
    assert.ok(v)
    assert.equal(v.mode, 'auto')
    assert.equal(v.effective, '')
    assert.equal(v.is_branch, false)
    assert.equal(v.active, false)
  })
})

describe('normalizeBoardModePlan / Result', () => {
  it('规整预检：丢弃不认识的选项与样例里的脏数据', () => {
    const p = normalizeBoardModePlan({
      workflow_id: 'wf-br', target: 'inherit', mode: 'own', items: 3, open_items: 2, modules: 1, choices: ['merge', 'delete', 'move'],
      samples: [{ seq: 1, title: '甲', state: 'todo' }, null, { seq: -4, title: 5 }], merge_blocked: '放不下', return_tasks: -1,
    })
    assert.ok(p)
    assert.deepEqual(p.choices, ['merge', 'delete'])
    assert.deepEqual(p.samples, [{ seq: 1, title: '甲', state: 'todo' }, { seq: 0, title: '', state: '' }])
    assert.equal(p.items, 3)
    assert.equal(p.open_items, 2)
    assert.equal(p.modules, 1)
    assert.equal(p.merge_blocked, '放不下')
    assert.equal(p.return_tasks, 0)
    assert.equal(p.same, false)
    assert.equal(p.blocked, '')
    assert.equal(normalizeBoardModePlan(undefined), null)
    assert.equal(normalizeBoardModePlan({}), null)
  })

  it('规整结果：缺字段按没有，新旧序号只收数字', () => {
    const empty = normalizeBoardModeResult(undefined)
    assert.equal(empty.changed, false)
    assert.equal(empty.content, '')
    assert.equal(empty.merged_items, 0)
    assert.deepEqual(empty.renumbered, [])
    assert.deepEqual(empty.returned_tasks, [])
    const r = normalizeBoardModeResult({
      changed: true, content: 'merge', merged_items: 2, renumbered: [{ old_seq: 1, new_seq: 7 }, 'x'], returned_tasks: [3, 'a', 4.9],
    })
    assert.deepEqual(r.renumbered, [{ old_seq: 1, new_seq: 7 }])
    assert.deepEqual(r.returned_tasks, [3, 4])
    assert.equal(normalizeBoardModeResult({ content: 'move' }).content, '')
  })
})

describe('开关的显示与说明', () => {
  it('只有关系生效的分支才画开关', () => {
    assert.equal(boardModeBarShown(null), false)
    assert.equal(boardModeBarShown({ is_branch: false, active: false }), false)
    assert.equal(boardModeBarShown({ is_branch: true, active: false }), false)
    assert.equal(boardModeBarShown({ is_branch: true, active: true }), true)
  })

  it('高亮的选项跟实际用的板走，别的板两个都不亮', () => {
    assert.equal(boardModeActiveOption({ effective: 'inherit' }), 'inherit')
    assert.equal(boardModeActiveOption({ effective: 'own' }), 'own')
    assert.equal(boardModeActiveOption({ effective: 'other' }), '')
    assert.equal(boardModeActiveOption({ effective: '' }), '')
    assert.equal(boardModeActiveOption(null), '')
  })

  it('两个选项的文案固定', () => {
    assert.deepEqual(BOARD_MODE_OPTIONS.map(o => o.id), ['inherit', 'own'])
    assert.deepEqual(BOARD_MODE_OPTIONS.map(o => o.label), ['继承主会话任务板', '独立任务板'])
  })

  it('说明：独立写清后果；沿用主会话不重复那一行；项目成员单独说；别的板用服务端的事实', () => {
    assert.ok(boardModeLine({ effective: 'own', why_code: 'own_board', why: '' }).includes('不能给它派单'))
    assert.equal(boardModeLine({ effective: 'inherit', why_code: 'inherited', why: '' }), '')
    assert.ok(boardModeLine({ effective: 'inherit', why_code: 'project_dir', why: '' }).includes('同一个项目的任务板'))
    assert.equal(boardModeLine({ effective: 'other', why_code: 'pinned_by_tasks', why: '名下已有 3 个任务钉在别的板上' }), '名下已有 3 个任务钉在别的板上。')
    assert.ok(boardModeLine({ effective: 'other', why_code: '', why: '' }).includes('别的任务板'))
    assert.equal(boardModeLine({ effective: '', why_code: '', why: '' }), '')
    assert.equal(boardModeLine(null), '')
  })
})

describe('弹窗里的事实', () => {
  it('标题', () => {
    assert.equal(boardModeDialogTitle('own'), '改用独立任务板')
    assert.equal(boardModeDialogTitle('inherit'), '改为继承主会话任务板')
  })

  it('独立板内容的一句话：没有的部分不写', () => {
    assert.equal(boardModeContentSummary({ items: 3, open_items: 2, modules: 2 }), '3 个任务（2 个没做完）、2 个规划节点')
    assert.equal(boardModeContentSummary({ items: 2, open_items: 0, modules: 0 }), '2 个任务（都已结束）')
    assert.equal(boardModeContentSummary({ items: 0, open_items: 0, modules: 4 }), '4 个规划节点')
    assert.equal(boardModeContentSummary({ items: 0, open_items: 0, modules: 0 }), '')
  })

  it('切到独立：写清退回与留下的任务，没有就说立即生效', () => {
    const text = boardModePlanLines(plan({ target: 'own', return_tasks: 2, left_behind: 1 })).join('\n')
    assert.ok(text.includes('退回主会话名下'))
    assert.ok(text.includes('1 个任务留在原处'))
    assert.ok(boardModePlanLines(plan({ target: 'own' })).join('\n').includes('立即生效'))
  })

  it('切到继承：有内容要二选一时不写「没有内容」；已经同板只说固定选择', () => {
    assert.ok(!boardModePlanLines(plan({ items: 2, choices: ['merge', 'delete'] })).join('\n').includes('没有内容'))
    assert.ok(boardModePlanLines(plan()).join('\n').includes('没有内容'))
    assert.ok(boardModePlanLines(plan({ from_board: 'p1', to_board: 'p1' })).join('\n').includes('固定下来'))
  })
})

describe('能不能提交与请求体', () => {
  const withContent = plan({ items: 3, open_items: 2, modules: 2, choices: ['merge', 'delete'] })

  it('切不了 / 已经是这个模式 / 没选处理方式 / 并入放不下，都给出原因', () => {
    assert.ok(boardModeSubmitBlock(null, '').includes('预检'))
    assert.equal(boardModeSubmitBlock(plan({ blocked: '现在用的是别的板' }), ''), '现在用的是别的板')
    assert.ok(boardModeSubmitBlock(plan({ same: true }), '').includes('已经是这个模式'))
    assert.ok(boardModeSubmitBlock(withContent, '').includes('请选择'))
    assert.equal(boardModeSubmitBlock({ ...withContent, merge_blocked: '顶层模块超过上限' }, 'merge'), '顶层模块超过上限')
    assert.equal(boardModeSubmitBlock({ ...withContent, merge_blocked: '顶层模块超过上限' }, 'delete'), '')
    assert.equal(boardModeSubmitBlock(withContent, 'merge'), '')
  })

  it('没有内容要处理：直接提交，请求里没有 content / expect', () => {
    assert.equal(boardModeSubmitBlock(plan(), ''), '')
    assert.deepEqual(buildBoardModeRequest(plan(), '', false), { mode: 'inherit' })
    assert.deepEqual(buildBoardModeRequest(plan({ target: 'own' }), '', false), { mode: 'own' })
  })

  it('并入：带 content 与预检时的数量，没有 confirm', () => {
    assert.deepEqual(buildBoardModeRequest(withContent, 'merge', false), { mode: 'inherit', content: 'merge', expect: { items: 3, modules: 2 } })
    // 即使误传 confirmedDelete，并入也不带 confirm
    assert.equal(buildBoardModeRequest(withContent, 'merge', true).confirm, undefined)
  })

  it('删除：只有走完第二步确认才带 confirm=delete', () => {
    assert.deepEqual(buildBoardModeRequest(withContent, 'delete', false), { mode: 'inherit', content: 'delete', expect: { items: 3, modules: 2 } })
    assert.deepEqual(buildBoardModeRequest(withContent, 'delete', true), {
      mode: 'inherit', content: 'delete', confirm: 'delete', expect: { items: 3, modules: 2 },
    })
  })
})

describe('结果的一句话', () => {
  it('新旧编号对照最多列 6 对', () => {
    assert.equal(renumberText([]), '')
    assert.equal(renumberText([{ old_seq: 1, new_seq: 7 }, { old_seq: 2, new_seq: 8 }]), '#1→#7、#2→#8')
    const many = Array.from({ length: 8 }, (_, i) => ({ old_seq: i + 1, new_seq: i + 10 }))
    assert.equal(renumberText(many), '#1→#10、#2→#11、#3→#12、#4→#13、#5→#14、#6→#15、…共 8 条')
  })

  it('没改动 / 并入 / 删除 / 退回 / 普通切换', () => {
    const base = normalizeBoardModeResult({})
    assert.ok(boardModeResultText(base, 'own').includes('没有改动'))
    assert.equal(
      boardModeResultText({ ...base, changed: true, content: 'merge', merged_items: 2, renumbered: [{ old_seq: 1, new_seq: 7 }] }, 'inherit'),
      '已改为继承主会话任务板，并入 2 个任务，编号变了：#1→#7。'
    )
    assert.equal(
      boardModeResultText({ ...base, changed: true, content: 'delete', deleted_items: 3, deleted_modules: 2 }, 'inherit'),
      '已改为继承主会话任务板，永久删除了 3 个任务、2 个规划节点。'
    )
    assert.equal(boardModeResultText({ ...base, changed: true, content: 'delete', deleted_items: 1 }, 'inherit'), '已改为继承主会话任务板，永久删除了 1 个任务。')
    assert.equal(boardModeResultText({ ...base, changed: true, returned_tasks: [3, 5] }, 'own'), '已改用独立任务板，派给它的 2 个任务（#3、#5）已退回主会话。')
    assert.equal(boardModeResultText({ ...base, changed: true }, 'own'), '已改用独立任务板。')
    assert.equal(boardModeResultText({ ...base, changed: true }, 'inherit'), '已改为继承主会话任务板。')
  })
})

describe('弹窗里的说明文字', () => {
  // 这两段是用户按下「永久删除 / 并入」之前读到的唯一说明，措辞里的事实不能被悄悄改掉。
  it('删除的说明写明「永久」「无法恢复」「编号不再复用」', () => {
    assert.match(BOARD_MODE_DELETE_NOTE, /永久删除，无法恢复/)
    assert.match(BOARD_MODE_DELETE_NOTE, /不会再被复用/)
    assert.ok(!/可以恢复|能恢复|可恢复/.test(BOARD_MODE_DELETE_NOTE), '删除说明里不能出现可以恢复之类的说法')
  })

  it('并入的说明写明「重新编号」「旧编号作废」「手写的 #编号 不改写」', () => {
    assert.match(BOARD_MODE_MERGE_NOTE, /重新编号/)
    assert.match(BOARD_MODE_MERGE_NOTE, /旧编号作废/)
    assert.match(BOARD_MODE_MERGE_NOTE, /手写的 #编号 不会被改写/)
  })
})

// ---------- 源码级防线（单测不能挂载 Vue 组件，与 boardWhy.test.ts 同一做法）----------

/** 单测是编译到缓存目录里跑的，不能用 import.meta.url 找源码；从当前目录往 frontend/src 找。 */
function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'boardMode.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

/** 仓库根目录下的 Go 源码；从别的目录跑（读不到）时返回 null，调用方跳过。 */
function goSource(rel: string): string | null {
  const file = join(srcDir(), '..', '..', rel)
  return existsSync(file) ? readFileSync(file, 'utf8') : null
}

/** 取 Go 结构体里全部 json 标签名（不含 json:"-"）。 */
function goJSONKeys(src: string, typeName: string): string[] {
  const body = new RegExp(`type ${typeName} struct \\{([\\s\\S]*?)\\n\\}`).exec(src)
  assert.ok(body, `Go 里找不到 ${typeName}`)
  return [...body[1].matchAll(/json:"([a-z_]+)[,"]/g)].map(m => m[1]).sort()
}

/** 取 TS 接口里的全部字段名。 */
function tsKeys(src: string, name: string): string[] {
  const body = new RegExp(`export interface ${name} \\{([\\s\\S]*?)\\n\\}`).exec(src)
  assert.ok(body, `TS 里找不到 ${name}`)
  return [...body[1].matchAll(/^ {2}([a-z_]+)\??:/gm)].map(m => m[1]).sort()
}

describe('接线（源码级）', () => {
  it('接口层：三个方法对应服务端的三个路由，预检用 mode 查询参数，切换用 PUT', () => {
    const api = read('api/branches.ts')
    assert.match(api, /api\.get\(`\/workflows\/\$\{encodeURIComponent\(workflowId\)\}\/board-mode`\)/)
    assert.match(api, /api\.get\(`\/workflows\/\$\{encodeURIComponent\(workflowId\)\}\/board-mode\/preview`, \{ params: \{ mode \} \}\)/)
    assert.match(api, /api\.put\(`\/workflows\/\$\{encodeURIComponent\(workflowId\)\}\/board-mode`, req\)/)
    const go = goSource('internal/api/server.go')
    if (!go) return
    assert.ok(go.includes('v1.GET("/workflows/:workflow_id/board-mode", handler.GetBoardMode)'))
    assert.ok(go.includes('v1.GET("/workflows/:workflow_id/board-mode/preview", handler.PreviewBoardMode)'))
    assert.ok(go.includes('v1.PUT("/workflows/:workflow_id/board-mode", handler.SetBoardMode)'))
  })

  it('页面：开关只在活动分支上挂载，挂载时保证分支关系已加载', () => {
    const page = read('components/work/WorkPage.vue')
    assert.match(page, /<BoardModeBar v-if="modeBarShown" :workflow-id="currentWorkflow" \/>/)
    assert.match(page, /branchStore\.asBranch\(currentWorkflow\.value\)\?\.status === 'active'/)
    assert.match(page, /void branchStore\.ensureLoaded\(\)/)
  })

  it('开关与弹窗：端到端套件（board-mode）依赖的 data-testid 都在，弹窗懒加载、第二道确认才带 confirm', () => {
    const bar = read('components/work/BoardModeBar.vue')
    for (const tid of ['work-board-mode', 'work-board-mode-line', 'work-board-mode-auto']) assert.ok(bar.includes(`data-testid="${tid}"`), `BoardModeBar 缺 ${tid}`)
    assert.ok(bar.includes(':data-testid="`work-board-mode-${o.id}`"'), '两个选项按钮的 data-testid 由 id 拼出')
    assert.match(bar, /useLazyComponent\(\(\) => import\('\.\/BoardModeDialog\.vue'\)/)
    assert.match(bar, /watch\(\s*\(\) => store\.changeTick/, '服务端事件之后要重新取现状')
    const dlg = read('components/work/BoardModeDialog.vue')
    for (const tid of [
      'board-mode-dialog', 'board-mode-title', 'board-mode-loading', 'board-mode-error', 'board-mode-blocked', 'board-mode-same', 'board-mode-confirm-delete',
      'board-mode-lines', 'board-mode-content', 'board-mode-summary', 'board-mode-samples', 'board-mode-choice-merge', 'board-mode-choice-delete',
      'board-mode-back', 'board-mode-cancel', 'board-mode-submit',
    ]) {
      assert.ok(dlg.includes(`data-testid="${tid}"`), `BoardModeDialog 缺 ${tid}`)
    }
    // 选了永久删除：第一次点只进入第二道确认，不发请求；请求体只在走完第二步后才带 confirm
    assert.match(dlg, /if \(choice\.value === 'delete' && step\.value === 'choose'\) \{\s*step\.value = 'confirm-delete'\s*return\s*\}/)
    assert.ok(dlg.includes("buildBoardModeRequest(p, choice.value, step.value === 'confirm-delete')"))
    // 409：重新取预检、退回选择步骤
    assert.match(dlg, /e\?\.response\?\.status === 409\) await loadPlan\(true\)/)
    // 第二道确认的警告块里展示删除说明；选项里的说明也带着它
    assert.match(dlg, /data-testid="board-mode-confirm-delete"[\s\S]*?\{\{ BOARD_MODE_DELETE_NOTE \}\}/)
    assert.match(dlg, /\{\{ BOARD_MODE_DELETE_NOTE \}\}选这一项后还会再让你确认一次。/)
  })

  it('Go 的 JSON 标签与前端字段一致（现状 / 预检 / 结果 / 请求体，读 Go 源码核对，防两边悄悄漂移）', () => {
    const store = goSource('internal/store/board_mode.go')
    const handler = goSource('internal/api/board_mode.go')
    if (!store || !handler) return // 从别的目录跑（读不到 Go 源码）时跳过
    const lib = read('lib/boardMode.ts')
    assert.deepEqual(tsKeys(lib, 'BoardModeView'), goJSONKeys(store, 'BoardModeView'))
    assert.deepEqual(tsKeys(lib, 'BoardModePlan'), goJSONKeys(store, 'BoardModePlan'))
    assert.deepEqual(tsKeys(lib, 'BoardModeSample'), goJSONKeys(store, 'BoardModeItemRef'))
    assert.deepEqual(tsKeys(lib, 'BoardModeRenumber'), goJSONKeys(store, 'BoardRenumber'))
    // 结果：前端不留 plan（预检已经有），其余字段都要在 Go 里
    const goResult = goJSONKeys(store, 'BoardModeResult')
    for (const k of tsKeys(lib, 'BoardModeResult')) assert.ok(goResult.includes(k), `Go 的 BoardModeResult 缺 ${k}`)
    // 请求体：接口层的匿名请求结构与前端的 SetBoardModeRequest 逐项对应；expect 的两个数
    const req = /var req struct \{([\s\S]*?)\n\t\}/.exec(handler)
    assert.ok(req, '找不到 SetBoardMode 的请求结构')
    assert.deepEqual([...req[1].matchAll(/json:"([a-z_]+)"/g)].map(m => m[1]).sort(), tsKeys(lib, 'SetBoardModeRequest'))
    assert.deepEqual(goJSONKeys(store, 'BoardModeExpect'), ['items', 'modules'])
    // 取值：content 的两个选项、实际形态的三个取值与 Go 常量一致
    assert.ok(store.includes('BoardContentMerge  = "merge"') && store.includes('BoardContentDelete = "delete"'))
    for (const v of ['inherit', 'own', 'other']) assert.ok(store.includes(`= "${v}"`), `Go 里缺实际形态 ${v}`)
  })
})
