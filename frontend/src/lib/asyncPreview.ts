// 设置页「异步对话」一组的只读预览：对服务端返回做兼容读取，并把回执头切成带标题的几段。
//
// 预览里的文字全部由服务端用写回执的同一批函数现算（internal/asyncmode 的 BuildPreview），
// 这里只做两件事：把返回值收敛成合法结构（旧版本 / 手改过的返回不会让页面崩），以及给每一段配一个说明用的标题。
// 回执原文一个字都不改写，也不在前端另存一份。

import type { AsyncPreview, AsyncPreviewDegraded, AsyncPreviewSample, AsyncPreviewTier } from '../api/types'

const str = (v: unknown): string => (typeof v === 'string' ? v : '')
const obj = (v: unknown): Record<string, unknown> | null => (v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : null)

const DEGRADED_REASONS = ['disabled', 'no_hook', 'hook_stale'] as const

export const emptyAsyncPreview = (): AsyncPreview => ({ header: '', tiers: [], auth_line_max: 0, degraded: [], samples: [] })

/** 兼容读取：缺字段、类型不对的项直接丢掉，保证页面拿到的永远是完整结构。 */
export function normalizeAsyncPreview(raw: unknown): AsyncPreview {
  const r = obj(raw)
  const out = emptyAsyncPreview()
  if (!r) return out
  out.header = str(r.header)
  out.auth_line_max = typeof r.auth_line_max === 'number' && r.auth_line_max > 0 ? r.auth_line_max : 0

  for (const it of Array.isArray(r.tiers) ? r.tiers : []) {
    const t = obj(it)
    if (!t || !str(t.line)) continue
    const tier: AsyncPreviewTier = {
      id: typeof t.id === 'number' ? t.id : 0,
      name: str(t.name),
      level: t.level === 'L0' ? 'L0' : 'L1',
      default: t.default === true,
      line: str(t.line),
      truncated: t.truncated === true,
    }
    out.tiers.push(tier)
  }
  for (const it of Array.isArray(r.degraded) ? r.degraded : []) {
    const d = obj(it)
    const reason = DEGRADED_REASONS.find(x => x === d?.reason)
    if (!d || !reason || !str(d.line)) continue
    const degraded: AsyncPreviewDegraded = { reason, text: str(d.text), line: str(d.line) }
    out.degraded.push(degraded)
  }
  for (const it of Array.isArray(r.samples) ? r.samples : []) {
    const s = obj(it)
    if (!s || !str(s.line)) continue
    const sample: AsyncPreviewSample = { id: str(s.id), title: str(s.title), line: str(s.line) }
    out.samples.push(sample)
  }
  return out
}

/** 回执头里的一段：key 是行首的标记（mode / async / auth …，没有标记的开头文字为空串）。 */
export interface HeaderSegment {
  key: string
  text: string
}

// 一段从「小写字母开头的标记 + 冒号 + 空格」的行开始；契约里的分条（「(1) …」）与缩进行都不是标记，自然并入上一段。
// 以后回执头里多出新的标记行（例如 #376 的 wrapup:）会自动成为新的一段，不用改这里。
const SEGMENT_START = /^([a-z][a-z_]*): /

export function splitHeader(header: string): HeaderSegment[] {
  const out: HeaderSegment[] = []
  if (!header) return out
  for (const line of header.split('\n')) {
    const m = SEGMENT_START.exec(line)
    if (m) out.push({ key: m[1], text: line })
    else if (out.length) out[out.length - 1].text += '\n' + line
    else out.push({ key: '', text: line })
  }
  return out
}

const SEGMENT_TITLES: Readonly<Record<string, string>> = {
  mode: '模式行：告诉智能体当前是异步对话',
  async: '异步契约：异步模式下的工作方式（智能体唯一的行为说明）',
  auth: '授权行：默认档位，决定它不必先问就能直接做什么',
}

/** 回执头里一段的说明标题；不认识的标记照原样写出，免得新增的行没有标题。 */
export function segmentTitle(key: string): string {
  if (!key) return '回执头'
  return SEGMENT_TITLES[key] ?? `${key}: 行`
}

const DEGRADED_TITLES: Readonly<Record<AsyncPreviewDegraded['reason'], string>> = {
  no_hook: '开着，但这个工作流还没收到编辑器 hook 的事件',
  hook_stale: '开着，但编辑器 hook 太久没有出现',
  disabled: '用户关掉了异步对话',
}

export function degradedTitle(reason: AsyncPreviewDegraded['reason']): string {
  return DEGRADED_TITLES[reason]
}
