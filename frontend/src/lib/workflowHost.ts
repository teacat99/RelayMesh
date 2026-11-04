// 会话「编辑主机」（#299）的纯函数：把接口返回翻译成给人看的话，便于单元测试，也让对话框只管排版。
//
// 背景：会话的主机平时由服务端每一轮重新算出来（凭据绑定 > 全局设置 > 环境变量 > 沿用 > 默认）；
// 你在网页上为某个会话「固定」主机之后，这个值排在整条链的最前面，智能体怎么汇报都不会再改它。
// 项目成员按「主机 + 目录」认，所以改主机可能让会话移出或加入某个项目——预览里要把前后对比写清楚。

import type { WorkflowHostChange, WorkflowHostInfo, WorkflowProjectRef } from '../api/workflowHost'

/** 现在这个会话的主机是怎么来的。 */
export type HostSource = 'override' | 'credential' | 'global' | 'other'

function sameHost(a: string | undefined | null, b: string | undefined | null): boolean {
  const x = (a ?? '').trim().toLowerCase()
  const y = (b ?? '').trim().toLowerCase()
  return x !== '' && x === y
}

/** 判断主机的来源：固定 > 凭据绑定 > 全局设置 > 其他（环境变量 / 沿用 / 默认）。只看接口给的事实，不猜。 */
export function hostSource(info: Pick<WorkflowHostInfo, 'host' | 'override' | 'credential_host' | 'global_host'>): HostSource {
  if ((info.override ?? '').trim()) return 'override'
  if (sameHost(info.credential_host, info.host)) return 'credential'
  if (sameHost(info.global_host, info.host)) return 'global'
  return 'other'
}

function credentialLabel(info: Pick<WorkflowHostInfo, 'credential_name'>): string {
  const name = (info.credential_name ?? '').trim()
  return name ? `「${name}」` : ''
}

/** 一句话说明现在的主机来自哪里。 */
export function hostSourceText(info: WorkflowHostInfo): string {
  switch (hostSource(info)) {
    case 'override':
      return '你已为这个会话固定了主机，它排在所有自动规则前面，智能体怎么汇报都不会改它。'
    case 'credential':
      return `按智能体凭据${credentialLabel(info)}绑定的主机算出，每一轮汇报都会重新算。`
    case 'global':
      return '按网页「设置」里的全局主机名算出，每一轮汇报都会重新算。'
    default:
      return '按环境变量、沿用此前的主机或默认值算出，每一轮汇报都会重新算。'
  }
}

/** 清除固定之后，下一轮汇报起主机会按什么重新算（用于「清除固定」按钮旁的说明）。 */
export function autoHostHint(info: WorkflowHostInfo): string {
  const cred = (info.credential_host ?? '').trim()
  if (cred) return `清除后，下一轮汇报起按智能体凭据${credentialLabel(info)}绑定的主机「${cred}」重新计算。`
  const global = (info.global_host ?? '').trim()
  if (global) return `清除后，下一轮汇报起按网页「设置」里的全局主机名「${global}」重新计算。`
  return '清除后，下一轮汇报起按环境变量、沿用此前的主机或默认值重新计算。'
}

function projectText(ref: WorkflowProjectRef | null | undefined): string {
  return ref ? `项目「${ref.name}」` : '不属于任何项目'
}

/**
 * 项目归属的前后对比。会话没有汇报过目录时谈不上归属，返回 null；
 * 归属会变（移出 / 加入 / 换项目）时 warn = true，界面用醒目的样式。
 */
export function projectChangeLine(c: Pick<WorkflowHostChange, 'project_dir' | 'project_before' | 'project_after' | 'project_after_known'>): { text: string; warn: boolean } | null {
  if (!(c.project_dir ?? '').trim()) return null
  const before = c.project_before ?? null
  const after = c.project_after ?? null
  if (!c.project_after_known) {
    return { text: `项目归属：现在${projectText(before)}；清除后取决于下一轮汇报算出的主机（项目成员按「主机 + 目录」认）。`, warn: false }
  }
  if ((before?.id ?? 0) === (after?.id ?? 0)) {
    return { text: `项目归属不变：${projectText(before)}。`, warn: false }
  }
  const tail = '项目成员按「主机 + 目录」认，所以改主机会改变归属；项目任务板跟着项目走。'
  if (before && after) return { text: `项目归属会变：从${projectText(before)}移到${projectText(after)}。${tail}`, warn: true }
  if (before) return { text: `项目归属会变：移出${projectText(before)}，改后这个主机上的这个目录不在任何项目里。${tail}`, warn: true }
  return { text: `项目归属会变：加入${projectText(after)}。${tail}`, warn: true }
}

function rewriteLine(c: WorkflowHostChange): string {
  const s = c.sessions_to_move
  const q = c.queued_to_move
  if (s <= 0 && q <= 0) return '名下已有的记录本来就是这个主机，不需要改写，只记下你的固定。'
  const parts = [`${s} 条会话`]
  if (q > 0) parts.push(`${q} 条排队中的追加`)
  return `名下 ${parts.join('、')}会一并改成「${c.to_host}」，历史留在同一个主机分组里。`
}

/** 对话框里「预览」区块要显示的内容。 */
export interface HostChangeView {
  /** 一句话概括这次改动。 */
  headline: string
  /** 普通说明行。 */
  lines: string[]
  /** 需要留意的行（项目归属会变）。 */
  warnings: string[]
  /** 改不改都一样：保存按钮应当禁用。 */
  noop: boolean
}

export function describeHostChange(c: WorkflowHostChange): HostChangeView {
  if (c.noop) {
    return {
      headline: c.op === 'clear' ? '这个会话没有固定过主机，不需要清除。' : `已经固定为「${c.to_host}」，名下记录也都是它，不需要改动。`,
      lines: [],
      warnings: [],
      noop: true,
    }
  }
  const lines: string[] = []
  const warnings: string[] = []
  let headline: string
  if (c.op === 'set') {
    headline = `把这个会话的主机固定为「${c.to_host}」`
    lines.push(rewriteLine(c))
    if ((c.from_override ?? '').trim()) lines.push(`之前固定的是「${c.from_override}」。`)
  } else {
    headline = '清除固定，主机回到自动计算'
    const cur = (c.from_host ?? '').trim()
    lines.push(`已有记录保持现在的标签${cur ? `「${cur}」` : ''}，不会被改写；从下一轮汇报起按原来的顺序重新计算。`)
  }
  const proj = projectChangeLine(c)
  if (proj) (proj.warn ? warnings : lines).push(proj.text)
  if (c.pending > 0) lines.push(`有 ${c.pending} 轮仍在等你回复：改主机只改标签，不影响回复与投递。`)
  return { headline, lines, warnings, noop: false }
}

/**
 * 「保存并固定」被拦住的原因；空串 = 可以保存。input 已经过 checkHostName 规整。
 * 清除固定是另一个按钮（只在当前确实有固定值时出现），不走这里：这里的输入为空就是没填。
 */
export function setBlockedReason(info: Pick<WorkflowHostInfo, 'override'>, input: string): string {
  const next = input.trim()
  if (!next) return '输入要固定的主机名。'
  if (next === (info.override ?? '').trim()) return '和已固定的主机相同，没有改动。'
  return ''
}
