// 分支任务板模式（#379）：任务页「任务板」开关与切换弹窗用的纯逻辑——接口数据的规整、说明文字、请求体的拼装、结果的一句话。
//
// 规则在服务端（internal/store/board_mode.go），这里只负责把它讲清楚、把请求拼对：
//   - 界面只有两个选项：继承主会话任务板 / 独立任务板（接口另有 auto = 按目录与任务自动判定，界面不提供，要回到自动只能走接口）；
//   - 切到「继承」而分支独立板上有内容时，必须二选一：并入主会话的板（任务重新编号）或永久删除；删除还要第二道确认；
//   - 切到「独立」不搬任何数据：主会话派给它、还没交付的任务退回主会话，它在原来那张板上建的任务留在原处；
//   - 请求带着预检时看到的数量（expect），服务端复查，不符回 409，让人重新看一眼再确认。

export type BoardModeName = 'auto' | 'inherit' | 'own'
/** 分支现在实际用的板与主会话的关系：与主会话同板 / 自己的独立板 / 别的板（名下任务钉在那里，或目录登记在别的项目）。 */
export type BoardEffective = 'inherit' | 'own' | 'other'
export type BoardContentChoice = 'merge' | 'delete'
/** 界面上可以选的两个模式。 */
export type BoardModeOptionId = 'inherit' | 'own'

export interface BoardModeView {
  workflow_id: string
  /** 不是分支时界面不画开关。 */
  is_branch: boolean
  /** 关系还生效；已结束的关系不能再改模式。 */
  active: boolean
  parent: string
  parent_title: string
  /** 关系上存的取值。 */
  mode: BoardModeName
  effective: BoardEffective | ''
  board_key: string
  parent_board_key: string
  own_board_key: string
  /** 归板原因代码（与 board_why 同源）与一句话事实。 */
  why_code: string
  why: string
  switchable: boolean
  reason: string
}

export interface BoardModeSample {
  seq: number
  title: string
  state: string
}

/** 切换前的预检（服务端只读计算）。 */
export interface BoardModePlan {
  workflow_id: string
  parent: string
  target: BoardModeName
  mode: BoardModeName
  /** 已经是这个模式：应用时什么都不做。 */
  same: boolean
  from_board: string
  to_board: string
  parent_board: string
  own_board: string
  /** 非空 = 切不了，值是原因。 */
  blocked: string
  /** 独立板上的内容（切到继承时才有）。 */
  items: number
  open_items: number
  modules: number
  samples: BoardModeSample[]
  /** 非空 = 必须二选一。 */
  choices: BoardContentChoice[]
  /** 非空 = 合并放不下（规划树超出上限），只能删除或取消。 */
  merge_blocked: string
  /** 切到独立时：退回主会话的任务数、留在原处的任务数。 */
  return_tasks: number
  left_behind: number
}

export interface BoardModeRenumber {
  old_seq: number
  new_seq: number
}

export interface BoardModeResult {
  changed: boolean
  content: BoardContentChoice | ''
  merged_items: number
  merged_modules: number
  dropped_blockers: number
  renumbered: BoardModeRenumber[]
  deleted_items: number
  deleted_modules: number
  returned_tasks: number[]
}

export interface SetBoardModeRequest {
  mode: BoardModeName
  content?: BoardContentChoice
  /** 删除的第二道确认凭证，只在用户走完第二步后才带。 */
  confirm?: 'delete'
  /** 预检时看到的数量；有内容要处理时必带。 */
  expect?: { items: number; modules: number }
}

export const BOARD_MODE_OPTIONS: ReadonlyArray<{ id: BoardModeOptionId; label: string; hint: string }> = [
  { id: 'inherit', label: '继承主会话任务板', hint: '和主会话共用一张任务板，不再有自己的任务单' },
  { id: 'own', label: '独立任务板', hint: '用自己的任务单，和主会话互不相干' },
]

function asString(v: unknown): string {
  return typeof v === 'string' ? v : ''
}

function asCount(v: unknown): number {
  return typeof v === 'number' && Number.isFinite(v) ? Math.max(0, Math.floor(v)) : 0
}

function asMode(v: unknown): BoardModeName {
  return v === 'inherit' || v === 'own' ? v : 'auto'
}

/** 把接口里的 board_mode 规整成 BoardModeView；不是对象（旧服务端、出错）返回 null。 */
export function normalizeBoardModeView(raw: unknown): BoardModeView | null {
  if (!raw || typeof raw !== 'object') return null
  const r = raw as Record<string, unknown>
  const workflow_id = asString(r.workflow_id)
  if (!workflow_id) return null
  const eff = r.effective
  return {
    workflow_id,
    is_branch: r.is_branch === true,
    active: r.active === true,
    parent: asString(r.parent),
    parent_title: asString(r.parent_title),
    mode: asMode(r.mode),
    effective: eff === 'inherit' || eff === 'own' || eff === 'other' ? eff : '',
    board_key: asString(r.board_key),
    parent_board_key: asString(r.parent_board_key),
    own_board_key: asString(r.own_board_key),
    why_code: asString(r.why_code),
    why: asString(r.why),
    switchable: r.switchable === true,
    reason: asString(r.reason),
  }
}

/** 把接口里的 plan 规整成 BoardModePlan；不是对象返回 null。 */
export function normalizeBoardModePlan(raw: unknown): BoardModePlan | null {
  if (!raw || typeof raw !== 'object') return null
  const r = raw as Record<string, unknown>
  const workflow_id = asString(r.workflow_id)
  if (!workflow_id) return null
  const samples: BoardModeSample[] = []
  if (Array.isArray(r.samples)) {
    for (const s of r.samples) {
      if (!s || typeof s !== 'object') continue
      const o = s as Record<string, unknown>
      samples.push({ seq: asCount(o.seq), title: asString(o.title), state: asString(o.state) })
    }
  }
  const choices: BoardContentChoice[] = []
  if (Array.isArray(r.choices)) {
    for (const c of r.choices) if (c === 'merge' || c === 'delete') choices.push(c)
  }
  return {
    workflow_id,
    parent: asString(r.parent),
    target: asMode(r.target),
    mode: asMode(r.mode),
    same: r.same === true,
    from_board: asString(r.from_board),
    to_board: asString(r.to_board),
    parent_board: asString(r.parent_board),
    own_board: asString(r.own_board),
    blocked: asString(r.blocked),
    items: asCount(r.items),
    open_items: asCount(r.open_items),
    modules: asCount(r.modules),
    samples,
    choices,
    merge_blocked: asString(r.merge_blocked),
    return_tasks: asCount(r.return_tasks),
    left_behind: asCount(r.left_behind),
  }
}

/** 把接口里的 result 规整成 BoardModeResult；缺字段按没有处理。 */
export function normalizeBoardModeResult(raw: unknown): BoardModeResult {
  const r = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  const renumbered: BoardModeRenumber[] = []
  if (Array.isArray(r.renumbered)) {
    for (const p of r.renumbered) {
      if (!p || typeof p !== 'object') continue
      const o = p as Record<string, unknown>
      renumbered.push({ old_seq: asCount(o.old_seq), new_seq: asCount(o.new_seq) })
    }
  }
  const returned: number[] = []
  if (Array.isArray(r.returned_tasks)) {
    for (const n of r.returned_tasks) if (typeof n === 'number' && Number.isFinite(n)) returned.push(Math.floor(n))
  }
  return {
    changed: r.changed === true,
    content: r.content === 'merge' || r.content === 'delete' ? r.content : '',
    merged_items: asCount(r.merged_items),
    merged_modules: asCount(r.merged_modules),
    dropped_blockers: asCount(r.dropped_blockers),
    renumbered,
    deleted_items: asCount(r.deleted_items),
    deleted_modules: asCount(r.deleted_modules),
    returned_tasks: returned,
  }
}

/** 现在高亮哪个选项：与主会话同板 = 继承，自己的独立板 = 独立；落在别的板上两个都不亮。 */
export function boardModeActiveOption(view: Pick<BoardModeView, 'effective'> | null | undefined): BoardModeOptionId | '' {
  if (!view) return ''
  return view.effective === 'inherit' || view.effective === 'own' ? view.effective : ''
}

/** 开关要不要出现：只有关系还生效的分支才有（主会话、普通会话、已结束的分支都不画）。 */
export function boardModeBarShown(view: Pick<BoardModeView, 'is_branch' | 'active'> | null | undefined): boolean {
  return !!view && view.is_branch && view.active
}

/**
 * 开关下面的一句说明。继承主会话时返回空串：沿用主会话的板那一行（INHERITED_BOARD_ASIDE）已经说了，不重复；
 * 分支本来就登记在主会话所在的项目里（project_dir）时它不是「客人」，任务都能改，单独说一句。
 */
export function boardModeLine(view: Pick<BoardModeView, 'effective' | 'why_code' | 'why'> | null | undefined): string {
  if (!view) return ''
  switch (view.effective) {
    case 'own':
      return '这个分支用自己的独立任务板：任务编号独立，主会话看不到它的任务，也不能给它派单。'
    case 'inherit':
      return view.why_code === 'inherited' ? '' : '这个分支和主会话在同一个项目的任务板上，任务都可以看、可以改。'
    case 'other':
      return view.why ? `${view.why}。` : '这个分支现在用的是别的任务板。'
    default:
      return ''
  }
}

/** 弹窗标题。 */
export function boardModeDialogTitle(target: BoardModeOptionId): string {
  return target === 'own' ? '改用独立任务板' : '改为继承主会话任务板'
}

/** 独立板上内容的一句话：「3 个任务（2 个没做完）、2 个规划节点」。 */
export function boardModeContentSummary(plan: Pick<BoardModePlan, 'items' | 'open_items' | 'modules'>): string {
  const parts: string[] = []
  if (plan.items > 0) parts.push(`${plan.items} 个任务${plan.open_items > 0 ? `（${plan.open_items} 个没做完）` : '（都已结束）'}`)
  if (plan.modules > 0) parts.push(`${plan.modules} 个规划节点`)
  return parts.join('、')
}

/** 弹窗里「会发生什么」的几条事实（不含必须二选一的合并 / 删除，那部分由弹窗单独画）。 */
export function boardModePlanLines(plan: BoardModePlan): string[] {
  const lines: string[] = []
  if (plan.target === 'own') {
    lines.push('切换后用分支自己的独立任务板：任务编号从头开始，主会话看不到它的任务，也不能给它派单。')
    if (plan.return_tasks > 0) lines.push(`主会话派给它、还没交付的 ${plan.return_tasks} 个任务会退回主会话名下，两边的智能体都会收到通知。`)
    if (plan.left_behind > 0) lines.push(`它在原来那张板上建的 ${plan.left_behind} 个任务留在原处，不会带过来。`)
    if (plan.return_tasks === 0 && plan.left_behind === 0) lines.push('没有任务要搬动，立即生效。')
    return lines
  }
  if (plan.target === 'inherit') {
    lines.push('切换后和主会话共用一张任务板：主会话和别人建的任务它只读，可以新建自己的任务、接手派给它的任务。')
    if (plan.choices.length === 0) {
      lines.push(plan.from_board && plan.from_board === plan.to_board ? '它现在已经用着主会话的板，这一步只是把选择固定下来。' : '它的独立任务板上没有内容，不需要处理。')
    }
  }
  return lines
}

/** 并入主会话的板会发生什么（选项下面的说明）。 */
export const BOARD_MODE_MERGE_NOTE =
  '这些任务接在主会话板现有编号之后重新编号（旧编号作废，完成后会列出新旧对照）；规划节点按名字并入主会话的规划树；指向已不存在任务的前置会被丢弃。任务正文里手写的 #编号 不会被改写。'

/** 永久删除会发生什么（选项下面的说明与第二步的警告）。 */
export const BOARD_MODE_DELETE_NOTE = '这些任务和规划节点会被永久删除，无法恢复。已经用过的任务编号不会再被复用。'

/**
 * 现在能不能提交；不能时返回原因（界面写在按钮旁边），可以提交返回空串。
 * choice 是用户在弹窗里选的处理方式；有内容要处理时必须选，并入放不下时不能选并入。
 */
export function boardModeSubmitBlock(plan: BoardModePlan | null, choice: BoardContentChoice | ''): string {
  if (!plan) return '还没有取到预检结果'
  if (plan.blocked) return plan.blocked
  if (plan.same) return '已经是这个模式，不需要切换'
  if (plan.choices.length > 0) {
    if (!choice) return '请选择怎么处理独立任务板上的内容'
    if (choice === 'merge' && plan.merge_blocked) return plan.merge_blocked
  }
  return ''
}

/**
 * 拼切换请求。有内容要处理时带 content 与预检时看到的数量（服务端复查）；删除带 confirm=delete——只有用户走完第二步确认才传 confirmedDelete。
 * 调用方先用 boardModeSubmitBlock 保证可以提交。
 */
export function buildBoardModeRequest(plan: BoardModePlan, choice: BoardContentChoice | '', confirmedDelete: boolean): SetBoardModeRequest {
  const req: SetBoardModeRequest = { mode: plan.target }
  if (plan.choices.length > 0 && choice) {
    req.content = choice
    req.expect = { items: plan.items, modules: plan.modules }
    if (choice === 'delete' && confirmedDelete) req.confirm = 'delete'
  }
  return req
}

/** 新旧编号对照：#1→#7、#2→#8，最多列 max 对，其余写「…共 N 条」。 */
export function renumberText(pairs: BoardModeRenumber[], max = 6): string {
  if (pairs.length === 0) return ''
  const shown = pairs.slice(0, max).map(p => `#${p.old_seq}→#${p.new_seq}`)
  if (pairs.length > max) shown.push(`…共 ${pairs.length} 条`)
  return shown.join('、')
}

/** 切换完成后的一句话（提示条用）。 */
export function boardModeResultText(res: BoardModeResult, target: BoardModeName): string {
  if (!res.changed) return '任务板已经是这个模式，没有改动。'
  if (res.content === 'merge') {
    const rn = renumberText(res.renumbered)
    return `已改为继承主会话任务板，并入 ${res.merged_items} 个任务${rn ? `，编号变了：${rn}` : ''}。`
  }
  if (res.content === 'delete') {
    return `已改为继承主会话任务板，永久删除了 ${res.deleted_items} 个任务${res.deleted_modules > 0 ? `、${res.deleted_modules} 个规划节点` : ''}。`
  }
  if (target === 'own') {
    const n = res.returned_tasks.length
    return n > 0 ? `已改用独立任务板，派给它的 ${n} 个任务（${res.returned_tasks.map(s => `#${s}`).join('、')}）已退回主会话。` : '已改用独立任务板。'
  }
  return '已改为继承主会话任务板。'
}
