// 「记录与保留」里可以在界面里改的几项（#363 第一步，只涉及 Hub）：终端记录保留天数、模型运行记录保留天数、
// 记录加密开关、手动清理模型运行记录。纯函数：天数输入的解析、「改短会不会让数据被丢掉」的判断、来源与预览的文案。

import type { PrunePreview, RecordEncryptionView, RetentionView } from '@/api/terminal'

export interface DaysLimits {
  min: number
  max: number
}

/** 服务端没带取值范围时（旧版 Hub 不会走到这里：它没有这些字段，界面整块不显示）的兜底，与后端 internal/store 一致。 */
export const DAYS_FALLBACK: DaysLimits = { min: 1, max: 3650 }

/** 解析天数输入框：允许千分位逗号与空格；allowZero 时 0 合法（终端记录保留期里 0 = 不额外限制；手动清理里 0 = 全部已结束的，用 zeroMeaning 换说法）。 */
export function parseDays(
  raw: string,
  limits: DaysLimits,
  allowZero: boolean,
  zeroMeaning = '不额外限制',
): { ok: true; value: number } | { ok: false; message: string } {
  const text = raw.replace(/[,\s]/g, '')
  if (!/^\d+$/.test(text)) return { ok: false, message: '请输入整数' }
  const value = Number(text)
  const range = `应在 ${limits.min}–${limits.max} 天之间${allowZero ? `，或填 0 表示${zeroMeaning}` : ''}`
  if (!Number.isSafeInteger(value)) return { ok: false, message: range }
  if (value === 0 && allowZero) return { ok: true, value: 0 }
  if (value < limits.min || value > limits.max) return { ok: false, message: range }
  return { ok: true, value }
}

/**
 * 终端记录保留期这次修改会不会让主机丢弃更多已记录的内容：0 表示不额外限制，从「不限制」改成有限，或把天数调小，
 * 主机都会在下一次清理时永久删掉更早的记录，要先让用户确认；放宽（含取消限制）不会丢任何东西。
 */
export function tightensRecordDays(current: number, next: number): boolean {
  if (next <= 0) return false
  return current <= 0 || next < current
}

/** 收紧终端记录保留期的二次确认文案。 */
export function tightenRecordDaysDescription(next: number): string {
  return `终端记录保留期将设为 ${next} 天：新的上限下发到各台在线主机后，主机会很快清理一次，结束超过 ${next} 天的会话记录会被永久删除，无法恢复（主机本机的配置更严格时，仍按更严格的算；离线主机上线后同样生效）。仍在运行的会话与无痕会话不受影响。`
}

/** 来源徽标：在界面里设置过的，还是沿用环境变量 / 内置默认。旧版 Hub 没有来源字段时按「默认」处理。 */
export function sourceBadge(source: 'env' | 'ui' | undefined): { text: string; fromUi: boolean } {
  return source === 'ui' ? { text: '在这里设置', fromUi: true } : { text: '默认', fromUi: false }
}

/** 终端记录保留期的一句话：大于 0 是服务端给主机加的上限，0 是不额外限制（按主机本机默认）。 */
export function recordDaysText(days: number): string {
  return days > 0 ? `${days} 天（上限）` : '不额外限制（主机本机默认 30 天）'
}

/** 「恢复默认」会回到什么，写在按钮旁边。 */
export function recordDaysDefaultText(days: number): string {
  return days > 0 ? `${days} 天（环境变量 RELAYMESH_TERMINAL_RECORD_DAYS）` : '不额外限制（环境变量没有设置）'
}

export function runDaysDefaultText(days: number): string {
  return `${days} 天（内置默认）`
}

/** 这台 Hub 认不认识「可编辑的保留天数」：旧版没有来源字段，界面据此隐藏编辑区。 */
export function supportsRetentionEdit(r: RetentionView | null | undefined): boolean {
  return !!r && typeof r.record_days_source === 'string' && typeof r.run_days_source === 'string'
}

/** 这台 Hub 认不认识「运行期切换加密开关」：旧版状态里没有 overridden 字段。 */
export function supportsEncryptSwitch(enc: RecordEncryptionView | null | undefined): boolean {
  return !!enc && typeof enc.overridden === 'boolean'
}

/** 加密开关当前来自哪里：设置页里设置的，还是环境变量。 */
export function encryptionSourceLine(enc: RecordEncryptionView): string {
  const now = enc.switch ? '开启' : '关闭'
  if (enc.overridden) return `在这里设置为${now}（环境变量 RELAYMESH_RECORD_ENCRYPT 的默认是${enc.env_default ? '开启' : '关闭'}）`
  return `按环境变量 RELAYMESH_RECORD_ENCRYPT（${now}）`
}

/** 本地时区、精确到分钟的时间；没有或无法解析时给「—」。 */
export function fmtWhen(iso?: string | null): string {
  if (!iso) return '—'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return '—'
  const p2 = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p2(d.getMonth() + 1)}-${p2(d.getDate())} ${p2(d.getHours())}:${p2(d.getMinutes())}`
}

/** 清理范围的说法：0 天 = 所有已结束的；N 天 = 已结束且结束时间超过 N 天的。 */
function scope(n: number): string {
  return n === 0 ? '已结束的' : `已结束且超过 ${n} 天的`
}

/** 预览结果的一句话摘要（输入框下面显示）。 */
export function prunePreviewText(p: PrunePreview): string {
  if (p.count === 0) return `没有${scope(p.older_than_days)}运行记录，不需要清理（库里共 ${p.total} 条，其中 ${p.active} 条进行中或待批准，永远不会被清理）。`
  const sealed = p.sealed > 0 ? `，其中 ${p.sealed} 条已加密` : ''
  return `将永久删除 ${p.count} 条${scope(p.older_than_days)}运行记录${sealed}；最早 ${fmtWhen(p.oldest)}，最晚 ${fmtWhen(p.newest)}。库里共 ${p.total} 条，进行中与待批准的 ${p.active} 条不受影响。`
}

/** 手动清理的二次确认文案。 */
export function pruneConfirmDescription(p: PrunePreview): string {
  const sealed = p.sealed > 0 ? `（其中 ${p.sealed} 条已加密）` : ''
  return `将永久删除 ${p.count} 条${scope(p.older_than_days)}模型运行记录${sealed}，无法恢复。进行中与待批准的记录不会被删除；主机上的原始输出不受影响。`
}

/** 改短运行记录保留期时，服务端回 409 prune_confirm_required：现有记录里会进入清理范围的条数与时间范围。 */
export interface PruneConfirmRequired {
  runDays: number
  wouldDelete: number
  sealed: number
  oldest: string | null
  newest: string | null
}

/** 从 409 的响应体里取出确认信息；不是这种响应时返回 null。 */
export function parsePruneConfirmRequired(code: string, data: Record<string, unknown>): PruneConfirmRequired | null {
  if (code !== 'prune_confirm_required') return null
  const wouldDelete = Number(data.would_delete)
  const runDays = Number(data.run_days)
  if (!Number.isFinite(wouldDelete) || wouldDelete <= 0 || !Number.isFinite(runDays)) return null
  const str = (v: unknown) => (typeof v === 'string' && v ? v : null)
  return {
    runDays,
    wouldDelete,
    sealed: Number.isFinite(Number(data.sealed)) ? Number(data.sealed) : 0,
    oldest: str(data.oldest),
    newest: str(data.newest),
  }
}

/** 改短运行记录保留期的二次确认文案。 */
export function shortenRunDaysDescription(c: PruneConfirmRequired): string {
  const sealed = c.sealed > 0 ? `（其中 ${c.sealed} 条已加密）` : ''
  return `改成 ${c.runDays} 天后，现有 ${c.wouldDelete} 条已结束的模型运行记录${sealed}（最早 ${fmtWhen(c.oldest)}，最晚 ${fmtWhen(c.newest)}）超过保留期，保存时会立刻永久删除，无法恢复。进行中与待批准的记录不会被删除。`
}
