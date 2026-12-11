// 「会话规范」入口的文字（#422）：输入区工具条上的一个按钮、手机页头「⋯」菜单里的一个条目，点开的都是同一个弹窗。
// 以前授权与常驻各占一个半边 / 一个条目：授权半边只在异步生效时才有、写着档位名与等级，一不小心就在同步与异步之间来回变形；
// 现在统一成一个固定的入口，标题就是「会话规范」，授权与常驻的现状放进悬停说明与菜单右侧，细节点开弹窗里看（授权 / 常驻规则 / 唤醒词三个页签）。
// 授权那一行按开关判断（#421）：开关开着就写规则，hook 此刻在不在线不改变这里的样子。

import type { AsyncModeView } from '../api/types'
import type { WorkflowPromptsView } from '../api/workflowPrompts'
import { asyncSwitchOn, levelLabel } from './asyncMode'
import { residentReadState, residentStateLabel, type ResidentReadState } from './residentPrompt'

/** 按钮与菜单条目上的标题。 */
export const RULES_ENTRY_TITLE = '会话规范'

/** 悬停说明里「授权」那一行：开关开着写当前规则的名字与等级（自定义的名字服务端已带「·自定义」），关着写明还没开启。 */
export function rulesAuthLine(view: AsyncModeView | null | undefined): string {
  if (!asyncSwitchOn(view)) return '授权：异步对话没有开启，开启后规则才写进回执的 auth: 行（现在也可以先设好）'
  const p = view?.profile
  if (!p) return '授权：读取中…'
  const tail = view?.auth_custom ? `（这个会话自定义的，默认版本是档位「${view.base_profile?.name ?? p.name}」）` : ''
  return `授权：${p.name} · ${p.level} ${levelLabel(p.level)}${tail}`
}

/** 悬停说明里「常驻」那一行。 */
export function rulesResidentLine(view: WorkflowPromptsView | null | undefined): string {
  switch (residentReadState(view)) {
    case 'unread':
      return `常驻：v${view!.resident_rev} · 智能体还没读到，下一次回执会带给它`
    case 'read':
      return `常驻：v${view!.resident_rev} · 智能体已读到，之后每次回执都带`
    default:
      // 清空过、智能体还没收到「已清除」的说明：下一次回执会告诉它（弹窗里也是这个说法）
      if (view && view.resident_rev > 0 && !view.told) return `常驻：已清除（v${view.resident_rev}），智能体下一次回执会收到「已清除」的说明`
      return '常驻：未设置'
  }
}

/** 按钮的悬停说明（多行）：入口是什么 + 授权与常驻的现状。 */
export function rulesEntryTitle(asyncView: AsyncModeView | null | undefined, prompts: WorkflowPromptsView | null | undefined): string {
  return [
    `${RULES_ENTRY_TITLE}：写给这个会话里智能体看的授权规则、常驻规则与唤醒词。点开查看与修改。`,
    rulesAuthLine(asyncView),
    rulesResidentLine(prompts),
  ].join('\n')
}

/** 按钮上小圆点的状态：只反映常驻规则「智能体读到没有」（待读时黄点闪动），授权没有待读的说法。 */
export function rulesEntryDotState(prompts: WorkflowPromptsView | null | undefined): ResidentReadState {
  return residentReadState(prompts)
}

/** 手机页头「⋯」菜单里「会话规范」条目右侧的状态：常驻规则的读取状态。 */
export function rulesEntryStateLabel(prompts: WorkflowPromptsView | null | undefined): string {
  return `常驻 ${residentStateLabel(prompts)}`
}
