// 会话授权规则（#388；#422 重做展示）的纯数据与纯函数，便于单元测试。
//
// 授权分两层，用法和「常驻规则」一样是「默认 + 自定义」：全局的「授权档位」是默认版本（设置里管理），
// 这个会话想要不一样的，就直接在文本框里改——文本框里先放着默认版本的文字，改了就是自定义，改回去（或清空）就是恢复默认。
// 这里放：与服务端一致的文字整理与字数统计（store.NormalizeAuthCustom）、「文本框里的草稿最后存成什么」的判定、
// 弹窗里来源一行的话、历史版本的摘要。输入区按钮与手机菜单条目的文字在 sessionRules.ts。

import type { AuthBase, WorkflowAuthView } from '../api/workflowPrompts'

/** 服务端取不到上限时的兜底（与 model.AuthProfileRulesMax 一致；正常以接口返回的 max 为准）。 */
export const AUTH_MAX_DEFAULT = 240

/** Go 的 unicode.IsSpace：strings.Fields 按它切分，所以这里不能用 JS 的 \s（它还认 U+FEFF）。U+0085 是控制字符，整理时已先被去掉。 */
const GO_SPACE = /[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+/

/**
 * 与服务端 store.NormalizeAuthCustom 的文字部分一致：统一换行、去掉控制字符，再把所有空白（含换行、制表符、全角空格）
 * 折成单个空格并去首尾空白——auth: 行是单行文字，换行会让回执头多出莫名其妙的行。空串表示「恢复默认」。
 */
export function normalizeAuthText(s: string): string {
  let kept = ''
  for (const ch of s.replace(/\r\n?/g, '\n')) {
    if (ch === '\n' || ch === '\t') {
      kept += ch
      continue
    }
    const code = ch.codePointAt(0) ?? 0
    // C0 / DEL / C1 控制字符（与 Go 的 unicode.IsControl 一致）
    if (code < 0x20 || (code >= 0x7f && code <= 0x9f)) continue
    kept += ch
  }
  return kept.split(GO_SPACE).filter(w => w !== '').join(' ')
}

/** 整理之后的字数（按字符计，与服务端的上限口径一致）。 */
export function authLength(s: string): number {
  return [...normalizeAuthText(s)].length
}

export type AuthLevel = 'L0' | 'L1'

/**
 * 文本框里的草稿最后要存成什么（#422）：
 *   - 清空，或整理之后与默认版本一字不差、等级也一样 → 恢复默认（规则存空串，不留一份与默认相同的「自定义」）；
 *   - 其余都是自定义，等级用 level（界面不再让人选等级：新写的自定义沿用默认版本的等级，载入历史版本时带上那一版的等级）。
 */
export function authTarget(
  draft: string,
  level: AuthLevel,
  base: Pick<AuthBase, 'rules' | 'level'>,
): { rules: string; level: AuthLevel } {
  const next = normalizeAuthText(draft)
  if (next === '' || (next === normalizeAuthText(base.rules) && level === base.level)) {
    return { rules: '', level: base.level }
  }
  return { rules: draft, level }
}

/** 弹窗里标题旁来源一行的话：现在用的是默认版本，还是这个会话的自定义规则。 */
export function authSourceLine(auth: WorkflowAuthView | null | undefined): string {
  if (!auth) return '读取中…'
  const base = auth.base
  if (auth.custom) {
    // 旧数据里自定义的等级可能是空串：回执按 L1 处理，这里也写 L1，不留一对空括号
    return `已自定义 v${auth.rev}（${auth.level || 'L1'}）· 默认版本是档位「${base.name}」`
  }
  const source = base.selected_id === 0 ? '默认档位' : '你为它选的档位'
  return `默认版本 · ${source}「${base.name}」${base.level}`
}

/** 一版授权规则的摘要（历史列表里每条只显示开头）；空规则是「恢复默认」。 */
export function authRevisionSummary(text: string, max = 60): string {
  const flat = normalizeAuthText(text)
  if (flat === '') return '（恢复默认：回到档位）'
  const chars = [...flat]
  return chars.length <= max ? flat : `${chars.slice(0, max).join('')}…`
}

/** 保存按钮上的字：草稿最后要存成「恢复默认」、且现在确有自定义时，写「恢复默认」。 */
export function authSaveLabel(draft: string, level: AuthLevel, auth: WorkflowAuthView | null | undefined): string {
  if (auth?.custom && authTarget(draft, level, auth.base).rules === '') return '恢复默认'
  return '保存'
}

/**
 * 文本框里的草稿相对已保存状态有没有改动（决定保存按钮亮不亮）：
 * 草稿最后要存成「恢复默认」时，只有现在确实有自定义才算改动；否则规则或等级任何一个与已存的自定义不同就算。
 * 没有自定义时文本框里放的是默认版本的文字，原样不动不算改动。
 */
export function authDirty(draft: string, level: AuthLevel, auth: WorkflowAuthView | null | undefined): boolean {
  if (!auth) return false
  const target = authTarget(draft, level, auth.base)
  if (target.rules === '') return auth.custom
  if (!auth.custom) return true
  return normalizeAuthText(target.rules) !== auth.rules || target.level !== (auth.level || 'L1')
}
