// 收尾门里「会改任务状态 / 放行收尾」的动作的两步确认（#387）：纯逻辑，便于单测。
//
// 起因：2026-12-07 用户想点「本次放行」，手一滑点到清单行上的「暂缓」，#384 被置成了暂缓。这三个动作（每行的「评审」「暂缓」、
// 顶部的「本次放行」）都会立刻改服务端状态，所以第一次点只是「上膛」：按钮在原位变成确认态并写明后果，再点一次才真的执行。
//
// 规则（同一时刻最多一个上膛的按钮）：
//   - 第一次激活（鼠标、触屏、键盘一样）：上膛，记下时刻；
//   - 同一个按钮再次激活：距上膛不足 350 毫秒，或浏览器标明这是双击 / 三击里的第 2、3 下（click 事件的 detail ≥ 2），忽略（仍然上膛）——
//     挡住手滑连点与慢速双击；其余在 5 秒内才算确认；超过 5 秒（定时器被浏览器节流、没来得及取消）按「重新上膛」处理，不当作确认；
//   - 激活另一个按钮：换成它上膛，原来的取消；
//   - 取消：超时、点别处、Esc、弹层关闭、那一行被别人改过 / 消失、放行不可用了（后几项由界面调 gateConfirmStillValid 判定）。
// 键盘长按 Enter / 空格会连发（repeat）：界面直接丢掉连发事件，不让它们当作第二次激活。

export type GateAction = 'review' | 'shelve' | 'release'

/** 上膛之后多久不点就自动取消。 */
export const GATE_CONFIRM_MS = 5000
/** 上膛之后至少隔这么久，第二次激活才算确认（挡手滑连点 / 双击 / 双击屏幕）。 */
export const GATE_CONFIRM_MIN_GAP_MS = 350

/** 此刻上膛的那个按钮。 */
export interface GateArmed {
  /** 唯一键：release 是 'release'，行上的动作是 'shelve:<任务数据库编号>' / 'review:<…>'。 */
  key: string
  action: GateAction
  /** 任务的数据库编号（放行为 0）。 */
  taskId: number
  /** 界面上写的 #N（放行为 0），只用于确认提示里的文字。 */
  seq: number
  /** 上膛时这个任务的状态（放行为空）：状态变了说明别人动过它，确认提示已经不准了，要取消。 */
  state: string
  /** 上膛时刻（调用方的单调时钟，毫秒）。 */
  at: number
}

export interface GateTarget {
  action: GateAction
  taskId?: number
  seq?: number
  state?: string
}

export type GateStep =
  | { kind: 'arm'; armed: GateArmed }
  | { kind: 'confirm' }
  | { kind: 'ignore' }

export function gateConfirmKey(action: GateAction, taskId = 0): string {
  return action === 'release' ? 'release' : `${action}:${taskId}`
}

/**
 * 一次激活之后该做什么。now 是调用方的单调时钟（毫秒）；clicks 是触发它的 click 事件的 detail（键盘激活为 0，双击的第二下为 2）。
 *   arm      上膛（换成这个按钮，重新计时）；
 *   confirm  确认：调用方先取消上膛再执行动作；
 *   ignore   忽略，保持原样（仍然上膛、不重新计时）。
 */
export function gateConfirmStep(armed: GateArmed | null, target: GateTarget, now: number, clicks = 0): GateStep {
  const key = gateConfirmKey(target.action, target.taskId)
  if (!armed || armed.key !== key) return { kind: 'arm', armed: arm(target, key, now) }
  const elapsed = now - armed.at
  if (elapsed > GATE_CONFIRM_MS) return { kind: 'arm', armed: arm(target, key, now) }
  if (elapsed < GATE_CONFIRM_MIN_GAP_MS || clicks >= 2) return { kind: 'ignore' }
  return { kind: 'confirm' }
}

function arm(target: GateTarget, key: string, now: number): GateArmed {
  const isRelease = target.action === 'release'
  return {
    key,
    action: target.action,
    taskId: isRelease ? 0 : Math.max(0, target.taskId ?? 0),
    seq: isRelease ? 0 : Math.max(0, target.seq ?? 0),
    state: isRelease ? '' : target.state ?? '',
    at: now,
  }
}

/** 界面此刻的事实，用来判断上膛的按钮还有没有意义。 */
export interface GateConfirmContext {
  /** 收尾门开着。 */
  on: boolean
  /** 「本次放行」此刻能不能点。 */
  releaseCan: boolean
  /** 清单里此刻列出的任务。 */
  tasks: ReadonlyArray<{ id: number; state: string }>
}

/** 上膛的按钮还有意义吗：收尾门关了、那一行没了或被别人改过状态、放行已不可用，都要取消（确认提示描述的情况已经不成立）。 */
export function gateConfirmStillValid(armed: GateArmed | null, ctx: GateConfirmContext): boolean {
  if (!armed) return false
  if (!ctx.on) return false
  if (armed.action === 'release') return ctx.releaseCan
  const row = ctx.tasks.find(t => t.id === armed.taskId)
  return !!row && row.state === armed.state
}

const SECONDS = Math.round(GATE_CONFIRM_MS / 1000)

/** 按钮上的字：平时的名字，上膛后换成「确认…」。 */
export function gateConfirmLabel(action: GateAction, armed: boolean): string {
  if (action === 'review') return armed ? '确认评审' : '评审'
  if (action === 'shelve') return armed ? '确认暂缓' : '暂缓'
  return armed ? '确认放行' : '本次放行'
}

/**
 * 弹层里那一行固定高度的说明：平时讲规则，上膛后写明这一下会发生什么。
 * 文字不要写成长文（弹层只有 288 px 宽）；高度固定靠 gateConfirmHintVariants 的隐形量尺，不靠「每条都不超过几行」。
 */
export function gateConfirmHint(armed: GateArmed | null): string {
  if (!armed) return `「评审」「暂缓」「本次放行」都要点两次才生效（防误点），${SECONDS} 秒内再点一次才执行。`
  if (armed.action === 'shelve') return `再点一次「暂缓」：#${armed.seq} 置暂缓（决定先不做），进展文字会被覆盖。${SECONDS} 秒内有效。`
  if (armed.action === 'review') return `再点一次「评审」：#${armed.seq} 置评审（球在你手里），进展文字会被覆盖。${SECONDS} 秒内有效。`
  return `再点一次「本次放行」：只放行这一轮，任务一个都不动，你下次回复后自动复位。${SECONDS} 秒内有效。`
}

/**
 * 说明行所有可能的文字（平时的一句 + 三种上膛，任务编号取最宽的 maxSeq）：界面把它们作为看不见的「量尺」叠在同一格里，
 * 格子的高度取其中最高的那条——手机上字号会被全局规则从 10 px 放到 12 px（globals.css），同一句话折几行随屏宽变，
 * 靠「每条都不超过两行」守不住；叠在一起量，上膛前后、三种动作、任何字号与屏宽下说明行都一样高，按钮不会被挤得挪位。
 */
export function gateConfirmHintVariants(maxSeq = 9999): string[] {
  const stub = (action: GateAction): GateArmed => ({
    key: gateConfirmKey(action, 0),
    action,
    taskId: 0,
    seq: action === 'release' ? 0 : maxSeq,
    state: '',
    at: 0,
  })
  return [gateConfirmHint(null), gateConfirmHint(stub('shelve')), gateConfirmHint(stub('review')), gateConfirmHint(stub('release'))]
}

/** 无障碍名称：上膛时读出具体是哪个任务的什么动作。 */
export function gateConfirmAria(action: GateAction, seq: number): string {
  if (action === 'shelve') return `再点一次确认：把 #${seq} 置暂缓`
  if (action === 'review') return `再点一次确认：把 #${seq} 置评审`
  return '再点一次确认：本次放行'
}

/** 这些键会把焦点移到别的按钮上：键盘用户这样「走开」就等于取消。 */
const NAV_KEYS = new Set(['ArrowUp', 'ArrowDown', 'ArrowLeft', 'ArrowRight', 'Home', 'End', 'PageUp', 'PageDown', 'Tab'])
export function gateConfirmCancelsOnKey(key: string): boolean {
  return NAV_KEYS.has(key)
}

/** 长按连发的 Enter / 空格不能当第二次激活。 */
export function gateConfirmIgnoresKey(key: string, repeat: boolean): boolean {
  return repeat && (key === 'Enter' || key === ' ')
}
