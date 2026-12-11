// 任务计划字段（#330 R2：截止 due_at、不早于 not_before、前置 blocked_by）的纯逻辑：
// 时间输入框与 RFC3339 的互转、前置清单的解析与规整、清单 / 详情上徽标的文案。
//
// 服务端是真源：它校验、规整，并在读取时现算 due_state / waiting / blocked_on / ready。这里只做两件事——
// 让网页上的写法与服务端一致（提交前就能指出写错的地方），以及页面开着不刷新时让「已逾期 / 还剩」「到点了」跟着时钟走。
// 前置里的任务 / 确认卡满足与否（blocked_on）只有服务端知道，这里照单全收。

import { WORK_LIMITS, hasResumePath, runeLength, type Tone, type WorkItem } from './workItems'

/** 前置最多几个（与服务端 model.WorkBlockedByMax 一致）。 */
export const SCHEDULE_BLOCKER_MAX = 10
/** 距截止不到这么久算「临近」（与服务端 model.WorkDueSoonWindow 一致）。 */
export const SCHEDULE_DUE_SOON_MS = 24 * 60 * 60 * 1000

const MINUTE = 60 * 1000
const HOUR = 60 * MINUTE

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

/** RFC3339 → `<input type="datetime-local">` 要的「本机时区 YYYY-MM-DDTHH:mm」；空 / 无效 = ''。 */
export function isoToLocalInput(iso?: string | null): string {
  if (!iso) return ''
  const t = new Date(iso)
  if (Number.isNaN(t.getTime())) return ''
  return `${t.getFullYear()}-${pad2(t.getMonth() + 1)}-${pad2(t.getDate())}T${pad2(t.getHours())}:${pad2(t.getMinutes())}`
}

/** `<input type="datetime-local">` 的值（本机时区）→ RFC3339（UTC）；空 / 无效 = ''。 */
export function localInputToIso(value: string): string {
  const s = value.trim()
  if (!s) return ''
  const t = new Date(s)
  if (Number.isNaN(t.getTime())) return ''
  return t.toISOString()
}

/** 清单 / 详情里显示的时间：本机时区，同一年省略年份。 */
export function formatScheduleTime(iso: string | undefined, nowMs: number): string {
  if (!iso) return ''
  const t = new Date(iso)
  if (Number.isNaN(t.getTime())) return ''
  const md = `${pad2(t.getMonth() + 1)}-${pad2(t.getDate())} ${pad2(t.getHours())}:${pad2(t.getMinutes())}`
  return t.getFullYear() === new Date(nowMs).getFullYear() ? md : `${t.getFullYear()}-${md}`
}

/** 一段时间的粗略说法：不到 1 小时写分钟，不到 24 小时写小时，其余写天（向下取整，至少 1）。 */
function spanText(ms: number): string {
  const abs = Math.max(0, ms)
  if (abs < HOUR) return `${Math.max(1, Math.floor(abs / MINUTE))} 分钟`
  if (abs < 24 * HOUR) return `${Math.floor(abs / HOUR)} 小时`
  return `${Math.floor(abs / (24 * HOUR))} 天`
}

/** 距截止还有多久（left = 截止 - 现在，毫秒）：「已逾期 3 小时」「还剩 5 小时」；不到 1 分钟写「刚逾期」「即将到期」。与追踪行里的写法一致。 */
export function dueLeftLabel(leftMs: number): string {
  if (leftMs < 0) return -leftMs < MINUTE ? '刚逾期' : `已逾期 ${spanText(-leftMs)}`
  return leftMs < MINUTE ? '即将到期' : `还剩 ${spanText(leftMs)}`
}

export type ScheduleBadgeKey = 'overdue' | 'soon' | 'blocked' | 'blocked_abandoned' | 'waiting' | 'ready'

export interface ScheduleBadge {
  key: ScheduleBadgeKey
  label: string
  tone: Tone
  /** 鼠标悬停时的完整说明。 */
  title: string
}

/** 任务有没有设过任何计划字段。 */
export function hasSchedule(item: Pick<WorkItem, 'due_at' | 'not_before' | 'blocked_by'> & Partial<Pick<WorkItem, 'resume_when' | 'state'>>): boolean {
  // 恢复条件只对搁置中的任务有意义（任务回到进行中后服务端仍留着上次的那句，界面不再展示）
  return !!item.due_at || !!item.not_before || (item.blocked_by?.length ?? 0) > 0 || (item.state === 'shelved' && !!item.resume_when)
}

function isClosed(state: string): boolean {
  return state === 'done' || state === 'shelved' || state === 'abandoned'
}

/**
 * 清单 / 详情上的徽标：已逾期 / 临近、被阻塞（等哪些前置）、待到点（还没到「不早于」）、可开工。
 * 截止与「不早于」按 nowMs 重新判断（页面开着不刷新时也跟着时钟走）；前置是否满足用服务端给的 blocked_on。
 * 已结束的任务（已完成 / 暂缓 / 已废弃）一个徽标都没有；没设计划字段的任务返回空数组。
 */
export function scheduleBadges(item: WorkItem, nowMs: number): ScheduleBadge[] {
  if (isClosed(item.state) || !hasSchedule(item)) return []
  const out: ScheduleBadge[] = []

  if (item.due_at) {
    const due = Date.parse(item.due_at)
    if (!Number.isNaN(due)) {
      const left = due - nowMs
      if (left <= SCHEDULE_DUE_SOON_MS) {
        out.push({
          key: left < 0 ? 'overdue' : 'soon',
          label: dueLeftLabel(left),
          tone: left < 0 ? 'rose' : 'amber',
          title: `截止 ${formatScheduleTime(item.due_at, nowMs)}`,
        })
      }
    }
  }

  // 前置已被废弃（#424）：它永远不会完成，任务会一直等下去——比普通的「等前置」更值得先处理，单独标出来。
  const dead = item.blocked_abandoned ?? []
  if (dead.length > 0) {
    const shown = dead.slice(0, 2).join(' ')
    out.push({
      key: 'blocked_abandoned',
      label: dead.length > 2 ? `前置 ${shown} 等已废弃` : `前置 ${shown} 已废弃`,
      tone: 'rose',
      title: `前置 ${dead.join(' ')} 已被废弃，永远不会完成：要改前置，或把这个任务也一并废弃`,
    })
  }

  const unmet = (item.blocked_on ?? []).filter(r => !dead.includes(r))
  if (unmet.length > 0) {
    const shown = unmet.slice(0, 2).join(' ')
    out.push({
      key: 'blocked',
      label: unmet.length > 2 ? `等 ${shown} 等 ${unmet.length} 项` : `等 ${shown}`,
      tone: 'violet',
      title: `前置还没满足：${unmet.join(' ')}（任务要已完成、确认卡要不再待答；暂缓的任务不算满足，已废弃的永远不会满足）`,
    })
  }

  const notBefore = item.not_before ? Date.parse(item.not_before) : NaN
  const notYet = !Number.isNaN(notBefore) && notBefore > nowMs
  if (notYet) {
    out.push({
      key: 'waiting',
      label: `${formatScheduleTime(item.not_before, nowMs)} 后开工`,
      tone: 'slate',
      title: `不早于 ${formatScheduleTime(item.not_before, nowMs)}，这之前别开工`,
    })
  }

  // 服务端说「在等」、但等的只是时间，而页面开着时钟已经走过了「不早于」：本地也算可开工（下次刷新服务端也会这么说）。
  const readyNow = item.state === 'todo' && (item.blocked_on ?? []).length === 0 && !notYet && (item.ready === true || item.waiting === true)
  if (readyNow) {
    out.push({ key: 'ready', label: '可开工', tone: 'emerald', title: '前置都已满足、已到「不早于」的时间：可以开始了（开工就置进行中）' })
  }
  return out
}

// ---------- 前置清单 ----------

export interface BlockerParse {
  /** 规整后的前置：`#12`（同一张板上的任务）、`Q23`（这个工作流的确认卡），按输入顺序、去重。 */
  refs: string[]
  /** 看不懂的片段。 */
  invalid: string[]
  /** 超过 SCHEDULE_BLOCKER_MAX 个。 */
  tooMany: boolean
}

/** 解析输入框里的前置：以空格 / 逗号 / 顿号 / 分号分隔；`#12`、`12`、`Q23`、`q23` 都认，规整成 `#12` / `Q23`。 */
export function parseBlockerInput(text: string): BlockerParse {
  const refs: string[] = []
  const invalid: string[] = []
  for (const raw of text.split(/[\s,，、;；]+/)) {
    const tok = raw.trim()
    if (!tok) continue
    const task = /^#?(\d{1,9})$/.exec(tok)
    const card = /^[Qq](\d{1,9})$/.exec(tok)
    let ref = ''
    if (task && Number(task[1]) > 0) ref = `#${Number(task[1])}`
    else if (card && Number(card[1]) > 0) ref = `Q${Number(card[1])}`
    if (!ref) {
      invalid.push(tok)
      continue
    }
    if (!refs.includes(ref)) refs.push(ref)
  }
  return { refs, invalid, tooMany: refs.length > SCHEDULE_BLOCKER_MAX }
}

/** 前置清单 → 输入框里的文字。 */
export function blockersToText(refs?: string[] | null): string {
  return (refs ?? []).join(' ')
}

// ---------- 表单草稿 ----------

/** 输入框的内容：两个时间是 `datetime-local` 的值（本机时区），前置与恢复条件是一段文字。 */
export interface ScheduleDraft {
  due: string
  notBefore: string
  blockers: string
  /** 暂缓任务的恢复条件（#424，一句话）；新建弹窗不出这一项，始终为空。 */
  resumeWhen: string
}

export function emptyScheduleDraft(): ScheduleDraft {
  return { due: '', notBefore: '', blockers: '', resumeWhen: '' }
}

export function scheduleDraftOf(item?: Pick<WorkItem, 'due_at' | 'not_before' | 'blocked_by' | 'resume_when'> | null): ScheduleDraft {
  if (!item) return emptyScheduleDraft()
  return {
    due: isoToLocalInput(item.due_at),
    notBefore: isoToLocalInput(item.not_before),
    blockers: blockersToText(item.blocked_by),
    resumeWhen: item.resume_when ?? '',
  }
}

export interface SchedulePatch {
  due_at?: string
  not_before?: string
  blocked_by?: string[]
  /** 暂缓任务的恢复条件；空串 = 清除。 */
  resume_when?: string
}

export interface ScheduleCheck {
  /** 空串 = 没问题；否则是要给用户看的原因。 */
  error: string
  /** 只含相对 base 有变化的字段：空串 / 空数组 = 清除。没有 base（新建）时含所有设了值的字段。 */
  patch: SchedulePatch
  /** 有没有变化。 */
  changed: boolean
}

/**
 * 把表单草稿变成要提交的字段，并在提交前挡住服务端也会拒绝的写法。
 * base 是任务当前的样子（编辑时）：和它一样的字段不进 patch——尤其是只精确到分钟的输入框不能把「23:59:59」悄悄改写成「23:59:00」；
 * 不传 base 表示新建。ownSeq 是这个任务自己的板内序号（编辑时传，用来拦「等自己」）。
 */
export function checkSchedule(
  draft: ScheduleDraft,
  base?: Pick<WorkItem, 'due_at' | 'not_before' | 'blocked_by' | 'resume_when'> & Partial<Pick<WorkItem, 'state'>> | null,
  ownSeq?: number
): ScheduleCheck {
  const patch: SchedulePatch = {}
  const fail = (error: string): ScheduleCheck => ({ error, patch: {}, changed: false })

  const dueIso = localInputToIso(draft.due)
  const nbIso = localInputToIso(draft.notBefore)
  if (draft.due.trim() && !dueIso) return fail('截止时间的格式不对')
  if (draft.notBefore.trim() && !nbIso) return fail('「不早于」的时间格式不对')
  if (dueIso && nbIso && Date.parse(nbIso) > Date.parse(dueIso)) return fail('「不早于」不能晚于截止时间')

  const parsed = parseBlockerInput(draft.blockers)
  if (parsed.invalid.length > 0) return fail(`看不懂的前置：${parsed.invalid.join('、')}（任务写 #12，确认卡写 Q23）`)
  if (parsed.tooMany) return fail(`前置最多 ${SCHEDULE_BLOCKER_MAX} 个`)
  if (ownSeq && parsed.refs.includes(`#${ownSeq}`)) return fail('任务不能等自己')
  const resumeText = draft.resumeWhen.trim()
  if (runeLength(resumeText) > WORK_LIMITS.resumeWhen) return fail(`恢复条件最多 ${WORK_LIMITS.resumeWhen} 个字`)
  // 搁置的任务不能把「怎么回来」清空（#424，与服务端一致）：本来就有恢复条件 / 前置 / 不早于的，改完至少还要留一项。
  if (base?.state === 'shelved' && hasResumePath(base) && !resumeText && parsed.refs.length === 0 && !nbIso) {
    return fail('搁置的任务要留着怎么回来：恢复条件、前置或「不早于」至少一项（决定不做了就把状态改成「已废弃」）')
  }

  const baseDue = isoToLocalInput(base?.due_at)
  const baseNb = isoToLocalInput(base?.not_before)
  const baseBlockers = (base?.blocked_by ?? []).join('\u0000')

  if (!base) {
    if (dueIso) patch.due_at = dueIso
    if (nbIso) patch.not_before = nbIso
    if (parsed.refs.length > 0) patch.blocked_by = parsed.refs
    if (resumeText) patch.resume_when = resumeText
  } else {
    if (draft.due.trim() !== baseDue) patch.due_at = dueIso // 清空 = 空串 = 清除
    if (draft.notBefore.trim() !== baseNb) patch.not_before = nbIso
    if (parsed.refs.join('\u0000') !== baseBlockers) patch.blocked_by = parsed.refs // 空数组 = 清除
    if (resumeText !== (base.resume_when ?? '').trim()) patch.resume_when = resumeText // 空串 = 清除
  }
  return { error: '', patch, changed: Object.keys(patch).length > 0 }
}

/** 一个前置在任务详情里怎么标：`#12` / `Q23` 加上是否已满足（blocked_on 里没有的就是已满足）。已结束的任务不再标满足与否。 */
export function blockerStates(item: Pick<WorkItem, 'blocked_by' | 'blocked_on' | 'state'> & Partial<Pick<WorkItem, 'blocked_abandoned'>>): { ref: string; unmet: boolean; abandoned: boolean }[] {
  const unmet = new Set(item.blocked_on ?? [])
  const dead = new Set(item.blocked_abandoned ?? [])
  return (item.blocked_by ?? []).map(ref => ({ ref, unmet: !isClosed(item.state) && unmet.has(ref), abandoned: !isClosed(item.state) && dead.has(ref) }))
}
