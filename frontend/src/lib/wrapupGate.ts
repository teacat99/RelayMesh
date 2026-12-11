// 收尾判定与严格收尾门（#232 D2；#376 取代了回复窗口）的界面逻辑：纯函数，便于单测。
//
// 一句话：异步会话里，智能体什么时候可以收尾只看事实，不看计时器：
//   - 没读的收件箱（任何时候都挡，「本次放行」也不放）；
//   - 开着收尾门（默认）时：本会话名下还有未完成（待办 / 进行中 / 验证中）的任务，或者确认卡已答复而任务还停在评审 / 暂缓没人接。
// 服务端把这份判定写成回执里的 wrapup: 行，也用同一份判定驱动 stop hook 的追问（智能体想直接结束一轮时最多追问两次，
// 第二次是最后一次提醒；追问用完仍带着没做完的事结束，网页上留一条「追问已用完」的记录）。
// 放下任务的正规出口有两个：等你评审 / 拍板的置「评审」（仍是活跃任务，回执与概览一直点名它；先发确认卡），决定先不做的置「暂缓」。你可以：
//   - 看清单（哪些项在挡着收尾）；
//   - 「本次放行」：允许智能体带着这些未完成项收尾，任务一概不动，你下次回复时自动复位；
//   - 关掉收尾门：这个会话只有没读的收件箱挡收尾，未完成的任务不再挡；
//   - 替智能体把某个任务置「评审」（你来评审 / 安排，不再挡收尾但仍被点名）或「暂缓」（先不做）。

import type { AsyncModeView, GateTask, WrapupView } from '../api/types'
import { stateLabel } from './workItems'

/** 挡着收尾的任务积压到这个数以上，弹层顶部多给一条「积压很多」的说明。 */
export const GATE_HEAVY = 8
/** 弹层里最多逐个列出的任务数，其余只给个数。 */
export const GATE_LIST_SHOWN = 6
/** 你在清单里替智能体置「暂缓」时写进进展的话：带「等」字，服务端「暂缓要写缘由」的提醒就不会再去打扰智能体。 */
export const GATE_SHELVE_PROGRESS = '等用户另行安排（用户在收尾门里置暂缓）'
/** 同一次置「暂缓」写进恢复条件的话（#424：搁置必须写明怎么回来；这里的路是「等你另行安排」）。 */
export const GATE_SHELVE_RESUME = '等用户另行安排后再恢复（用户在收尾门里置暂缓）'
/** 你在清单里替智能体置「评审」时写进进展的话：同样带「等」字，评审的「没写在等什么」提醒不会去打扰智能体。 */
export const GATE_REVIEW_PROGRESS = '等用户评审 / 安排（用户在收尾门里置评审）'

type Mode = Pick<AsyncModeView, 'strict_wrapup' | 'wrapup'>

/** 老服务端没有 strict_wrapup 字段：不知道就当没有收尾门，界面完全不出现相关元素。 */
export function gateKnown(m: Mode | null | undefined): boolean {
  return !!m && typeof m.strict_wrapup === 'boolean'
}

/** 收尾门开着（用户没关）。 */
export function gateOn(m: Mode | null | undefined): boolean {
  return gateKnown(m) && m!.strict_wrapup === true
}

/** 本会话名下未完成的任务总数（门关着或不知道时 0）。 */
export function gateTotal(m: Mode | null | undefined): number {
  return gateOn(m) ? Math.max(0, m!.wrapup?.task_total ?? 0) : 0
}

export function gateHeavy(total: number): boolean {
  return total > GATE_HEAVY
}

/** 名单里各状态的个数，写成「待办 9 · 进行中 2 · 验证中 3」；名单只有前 20 个时（总数更大）末尾加「…」。 */
export function gateBreakdown(tasks: GateTask[] | undefined, total: number): string {
  const n: Record<string, number> = { todo: 0, doing: 0, review: 0 }
  for (const t of tasks ?? []) if (t.state in n) n[t.state]++
  const parts = (['todo', 'doing', 'review'] as const).filter(s => n[s] > 0).map(s => `${stateLabel(s)} ${n[s]}`)
  if (!parts.length) return ''
  return parts.join(' · ') + (total > (tasks?.length ?? 0) ? ' …' : '')
}

/** 名单分成「直接列出的」与「其余个数」。 */
export function gateShown(tasks: GateTask[] | undefined, total: number): { shown: GateTask[]; more: number } {
  const all = tasks ?? []
  const shown = all.slice(0, GATE_LIST_SHOWN)
  return { shown, more: Math.max(0, total - shown.length) }
}

/** 弹层里「收尾门」一节标题旁的一句话。 */
export function gateHeadline(m: Mode | null | undefined): string {
  if (!gateOn(m)) return '已关闭'
  const w = m?.wrapup
  if (!w) return ''
  if (w.state === 'released') return `${Math.max(0, w.waived ?? 0)} 个未完成 · 已放行`
  const pending = Math.max(0, w.pending ?? 0)
  return pending === 0 ? '没有未完成项' : `${pending} 个未完成`
}

/** 「本次放行」按钮此刻能不能点；不能点时给出原因（做成按钮的悬停说明）。 */
export function gateReleaseState(m: Mode | null | undefined): { can: boolean; why: string } {
  if (!gateOn(m)) return { can: false, why: '收尾门已关闭，不需要放行' }
  const w = m!.wrapup
  if (!w) return { can: false, why: '现在没有收尾判定可放行' }
  if (w.state === 'released') return { can: false, why: '这一轮已经放行了：智能体已被告知可以收尾，你下次回复后自动复位' }
  if ((w.pending ?? 0) === 0) return { can: false, why: '现在没有未完成任务（或没接上的答复）挡着收尾' }
  return { can: true, why: '允许智能体带着这些未完成项收尾：任务一概不动，回执改说「可以收尾」、stop hook 不再追问；你下次回复后自动复位（没读的收件箱仍会挡）' }
}

/** 收尾门开关的悬停说明。 */
export function gateSwitchTitle(on: boolean): string {
  return on
    ? '开着：本会话名下还有未完成任务（待办 / 进行中 / 验证中）或没接上的答复时，回执说「还不能收尾」、编辑器的 stop hook 会追问；放下任务的出口是「评审」（等你评审 / 拍板，仍是活跃任务）与「暂缓」（先不做）。关掉后只有没读的收件箱挡收尾。'
    : '关着：未完成的任务不挡收尾，只有没读的收件箱挡。打开后按「本会话名下的全部未完成任务」算。'
}

/** 弹层里一行任务的状态标签。 */
export function gateStateLabel(state: string): string {
  return stateLabel(state)
}

/** 点收尾门里一行任务（或「另有 N 个」）后去任务页的路由；比 vue-router 的类型窄，只写这里用到的字段。 */
export interface GateTaskTarget {
  name: 'work'
  params: { workflowId: string }
  query?: { task: string }
}

/**
 * 点清单里一行任务要去的任务页地址：?task= 认的是任务的数据库编号（GateTask.id），不是界面上写的 #N（GateTask.seq，板内序号）。
 * 把 #N 塞进 ?task= 会打开别的任务（数据库编号恰好等于这个数的那个），没有这个编号时只显示「任务不存在」（#242）。
 * 不带任务（「另有 N 个」）就只进这个工作流的任务页。
 */
export function gateTaskTarget(workflowId: string, task?: Pick<GateTask, 'id'>): GateTaskTarget {
  const to: GateTaskTarget = { name: 'work', params: { workflowId } }
  if (task && Number.isInteger(task.id) && task.id > 0) to.query = { task: String(task.id) }
  return to
}

// ---- 输入区状态条上的「收尾」芯片（取代回复窗口倒计时）----

export type WrapupKind = 'blocked' | 'ready' | 'released'

export interface WrapupChipView {
  kind: WrapupKind
  /**
   * 芯片上的文字：可收尾 / 已放行 / 未完成 3 / 未读 2。没有任何随时间变化的部分（旧的倒计时每秒变一次），
   * 文字只在任务、收件箱、放行等事件发生时才变，所以不会让后面的芯片抖动。
   */
  text: string
  /** 挡着收尾的项数（未完成任务 + 没接上的答复）与没读的追加条数。 */
  pending: number
  unread: number
  /** 追问已用完：智能体带着没做完的事结束过一轮；值是此刻还剩几项，没有这条记录为 0。 */
  noteLeft: number
  /** 悬停说明（多行）。 */
  title: string
}

function blockedParts(w: WrapupView): string[] {
  const parts: string[] = []
  const tasks = Math.max(0, w.task_total ?? 0)
  const answered = Math.max(0, w.answered_total ?? 0)
  const unread = Math.max(0, w.unread ?? 0)
  if (tasks > 0 && (w.pending ?? 0) > 0) parts.push(`${tasks} 个未完成任务（待办 / 进行中 / 验证中）`)
  if (answered > 0 && (w.pending ?? 0) > 0) parts.push(`${answered} 项确认卡已答复、任务还停在评审 / 暂缓`)
  if (unread > 0) parts.push(`收件箱 ${unread} 条未读`)
  return parts
}

/** 由收尾判定算出芯片要显示的内容；服务端没给判定（没开过异步 / 老服务端）时返回 null，芯片不出现。 */
export function wrapupChip(m: Mode | null | undefined): WrapupChipView | null {
  const w = m?.wrapup
  if (!w) return null
  const pending = Math.max(0, w.pending ?? 0)
  const unread = Math.max(0, w.unread ?? 0)
  const waived = Math.max(0, w.waived ?? 0)
  const noteLeft = w.stop_note_at ? Math.max(1, w.stop_note_left ?? 0) : 0
  const off = gateKnown(m) && !gateOn(m)
  const kind: WrapupKind = w.state === 'blocked' ? 'blocked' : w.state === 'released' ? 'released' : 'ready'

  let text: string
  let head: string
  if (kind === 'blocked') {
    text = pending > 0 ? `未完成 ${pending}` : `未读 ${unread}`
    head = `还不能收尾：${blockedParts(w).join('；')}。智能体处理完（或把等你拍板的任务置「评审」、决定先不做的置「暂缓」）才会收尾；它想提前结束时，编辑器的 stop hook 会最多追问两次。点开可以看清单、「本次放行」或关掉收尾门。`
  } else if (kind === 'released') {
    text = '已放行'
    head = w.query_failed && waived === 0
      ? '可以收尾：这次没能查到收尾门的任务，按放行处理。'
      : `你已「本次放行」：智能体被告知可以收尾，仍有 ${waived} 个未完成项保持原样。你下次回复后自动复位。`
  } else {
    text = '可收尾'
    head = off
      ? '可以收尾：收件箱已读完。本会话的严格收尾门关着，未完成的任务不挡收尾。智能体发完最终汇报就会结束这一轮，不会再等你回复。'
      : '可以收尾：没有挡着收尾的任务，收件箱也读完了。智能体发完最终汇报就会结束这一轮，不会再等你回复。'
  }
  const note = noteLeft > 0
    ? `\n⚠ 智能体带着 ${noteLeft} 项没做完的事结束过一轮：编辑器的 stop hook 追问已经用完，它没有处理。可以直接回复它让它继续，或点开「本次放行」表示认可。`
    : ''
  return { kind, text, pending, unread, noteLeft, title: head + note }
}
