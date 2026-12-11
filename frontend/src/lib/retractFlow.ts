// 撤回的流程（#382）：一次撤回怎么落盘 / 收尾、没拿到答复时怎么自动对账。
// 存储、时钟、「放回输入框」与各种请求都由调用方注入，所以整条流程能用假存储、假输入区、假请求直接测（见 retractFlow.test.ts）；
// 接线（真的发请求、放回输入框、弹提示）在 views/FeedbackView.vue。队列本身的存取与对账节奏见 lib/retractPending.ts。
//
// 三种结果要分清（这是整个修复的核心）：
//   - 确定成功：拿到了撤回的内容 → 放回输入框；
//   - 确定被拒：服务端给了明确的回答（已被智能体确认、不存在……）→ 没撤回，告诉用户原因；
//   - 不确定：没有响应（断网、超时、页面重连）或服务端 5xx / 限流 → 服务端可能已经撤回了，也可能根本没收到——
//     绝不能当「撤回失败」处理，要记下来继续对账，直到拿到确定的答复。
import type { DraftStorage } from './localDraft'
import type { OutboxImage } from './sendOutbox'
import type { RestoredContent } from './sendOutboxFlow'
import {
  RETRACT_STALE_MS,
  retractBegin,
  retractDone,
  retractDue,
  retractId,
  retractList,
  retractNextCheckIn,
  retractUpdate,
  type RetractEntry,
  type RetractInput,
} from './retractPending'

/** 撤回拿回来的内容。 */
export interface RetractContent {
  text: string
  presets: string[]
  images: OutboxImage[]
  /** 撤回的是智能体已经读取过的追加。 */
  delivered?: boolean
  /** 撤回时智能体已经知道这条（读过全文，或被 hook / 提示行提醒过）。 */
  agentNotified?: boolean
  /** 服务端说这条早先已经撤回过（这一次是重放）：之前那次撤回的响应没有收到。 */
  replay?: boolean
}

export type RetractResolution = { revoked: true; content: RetractContent } | { revoked: false; reason: string }

export interface RetractAdapter {
  /** 第一次撤回：发请求，成功返回撤回的内容，失败抛异常（保留 axios 错误的形状：有响应就带 response.status）。 */
  attempt(): Promise<RetractContent>
  /** 没拿到确定答复之后的对账：查清楚到底撤回了没有。撤回已生效 → revoked（带内容）；确定没撤回 → revoked:false + 原因；联系不上就抛异常（继续待确认）。 */
  reconcile(entry: RetractEntry): Promise<RetractResolution>
}

export interface RetractEnv {
  /** 本机存储；不可用时为 null（撤回照常做，只是页面中途死亡时没有恢复的保险）。 */
  store: DraftStorage | null
  /** 当前页面实例的标识（与发送队列共用同一个）。 */
  owner: string
  now: () => number
  /** 此刻本页面正在处理的条目编号：防止连点撤回重复发请求、重复放回，也防止对账与点击撞车。 */
  busy: Set<string>
}

/** 放回输入框；返回 false = 现在放不回去（输入区不在这个工作流上）。 */
export type RetractRestore = (c: RestoredContent) => boolean

export type RetractOutcome =
  /** 撤回已生效、内容已放回输入框。viaReconcile：是对账补上的（不是这次点击直接拿到的）。 */
  | { status: 'restored'; content: RetractContent; viaReconcile: boolean }
  /** 撤回已生效，但此刻放不回输入框（输入区不在这个工作流上）：条目留在队列里，回到那个工作流时放回。 */
  | { status: 'parked'; content: RetractContent }
  /** 服务端明确拒绝 / 对账确认没撤回：没有撤回，原因给用户看。 */
  | { status: 'rejected'; reason: string }
  /** 没拿到确定答复：条目已记在本机，之后自动对账。 */
  | { status: 'pending'; error: unknown }
  /** 这一条已经有一次撤回在处理中（连点）：忽略这一次。 */
  | { status: 'busy' }

export interface RetractReport {
  entry: RetractEntry
  outcome: RetractOutcome
}

export type RetractErrorClass = 'rejected' | 'unknown'

/**
 * 这次失败属于哪一类。有 HTTP 响应且不是「服务端暂时不行」（5xx / 408 / 425 / 429）才算「确定被拒」；
 * 没有响应（断网、超时、被取消、页面重连）和暂时不行的，都是「不确定」——请求可能已经落库。
 */
export function classifyRetractError(err: unknown): RetractErrorClass {
  const status = (err as { response?: { status?: unknown } } | null | undefined)?.response?.status
  if (typeof status !== 'number') return 'unknown'
  if (status >= 500 || status === 408 || status === 425 || status === 429) return 'unknown'
  return 'rejected'
}

/** 服务端拒绝时给用户看的原因：认得的几种换成中文，其余原样给出（去掉「conflict: 」这类内部前缀）。 */
export function retractReason(err: unknown): string {
  const data = (err as { response?: { data?: { error?: unknown } } } | null | undefined)?.response?.data
  // 服务端给的 error 为空串时当作没有，退到错误自带的消息
  const fromServer = String(data?.error ?? '').trim()
  const raw = fromServer || String((err as { message?: unknown } | null | undefined)?.message ?? err ?? '').trim()
  if (/not found/i.test(raw)) return '这一条已经不存在了（可能已被清理）。'
  if (/status:\s*expired/i.test(raw)) return '这一条已经过期，不能再撤回。'
  if (/status:\s*consumed/i.test(raw) || /consumed:\s*true/i.test(raw)) return '智能体已经读取并确认了这一条，不能再撤回。'
  const plain = raw.replace(/^(conflict|not_found|invalid_input|forbidden|unauthorized|task_closed|operation_failed):\s*/i, '')
  return plain || '服务端没有说明原因。'
}

function failed(env: RetractEnv, entry: RetractEntry, error: unknown): RetractReport {
  if (classifyRetractError(error) === 'rejected') {
    retractDone(env.store, entry.id)
    return { entry, outcome: { status: 'rejected', reason: retractReason(error) } }
  }
  const next = retractUpdate(env.store, entry, { attempts: entry.attempts + 1, lastTriedAt: env.now() }, env.now())
  return { entry: next, outcome: { status: 'pending', error } }
}

function settle(env: RetractEnv, entry: RetractEntry, content: RetractContent, restore: RetractRestore, viaReconcile: boolean): RetractReport {
  let ok = false
  try {
    ok = restore({ workflowId: entry.workflowId, text: content.text, presets: content.presets, images: content.images })
  } catch {
    ok = false
  }
  if (ok) {
    retractDone(env.store, entry.id)
    return { entry, outcome: { status: 'restored', content, viaReconcile } }
  }
  // 撤回已经生效，只是输入区此刻不在这个工作流上：记下已生效与服务端给的内容，回到那个工作流时放回（不再重复撤回）。
  // 次数也 +1：输入区一直放不进去（比如绑定对不上）时，对账按退避越隔越久，不会每几秒请求一次
  const next = retractUpdate(
    env.store,
    entry,
    { revoked: true, text: content.text, presets: [...content.presets], imageCount: content.images.length, attempts: entry.attempts + 1, lastTriedAt: env.now() },
    env.now(),
  )
  return { entry: next, outcome: { status: 'parked', content } }
}

/**
 * 一次撤回：先落盘 → 发请求 →
 *  - 拿到内容 → 放回输入框 → 移除条目；
 *  - 被明确拒绝 → 移除条目、给原因；
 *  - 没拿到答复 → 条目留着（次数 +1），交给 reconcileRetracts 之后自动对账。
 * 同一条正在处理时再点一次返回 busy，不发第二个请求。这个函数不抛异常：结果都在返回值里，由调用方决定怎么提示。
 */
export async function runRetract(env: RetractEnv, input: RetractInput, adapter: RetractAdapter, restore: RetractRestore): Promise<RetractReport> {
  const id = retractId(input.kind, input.targetId)
  if (env.busy.has(id)) {
    // 连点：什么都不动（不重写条目、不发请求），只告诉调用方「这一条正在处理」
    const now = env.now()
    const stub: RetractEntry = {
      id,
      kind: input.kind,
      targetId: String(input.targetId),
      workflowId: input.workflowId,
      owner: env.owner,
      at: now,
      lastTriedAt: now,
      attempts: 0,
      text: input.text,
      presets: [...input.presets],
      imageCount: input.imageCount,
    }
    return { entry: stub, outcome: { status: 'busy' } }
  }
  const { entry } = retractBegin(env.store, env.owner, input, env.now())
  env.busy.add(entry.id)
  try {
    let content: RetractContent
    try {
      content = await adapter.attempt()
    } catch (error) {
      return failed(env, entry, error)
    }
    return settle(env, entry, content, restore, false)
  } finally {
    env.busy.delete(entry.id)
  }
}

export interface ReconcileOptions {
  /** 只处理这个工作流的条目。 */
  workflowId?: string
  /** 重连 / 恢复在线 / 页面重新可见：自己的条目不等退避。 */
  force?: boolean
  staleMs?: number
}

export interface ReconcileResult {
  reports: RetractReport[]
  /** 多久之后值得再看一次（还有等着到点的条目）；没有就是 null。 */
  nextCheckIn: number | null
}

/**
 * 对账：把该处理的条目逐个查清楚。页面启动、切换工作流、重连、恢复在线、页面重新可见、定时器到点时调用。
 *  - 查清「已撤回」→ 放回输入框（放不回去就记成已生效、留着）→ 移除；
 *  - 查清「没撤回」→ 移除、给原因；
 *  - 还是联系不上 → 留着，次数 +1，按退避再来。
 * 条目属于别的页面实例时，要等它很久没动静才接手（接手时把负责人改成自己）。
 */
export async function reconcileRetracts(
  env: RetractEnv,
  adapterFor: (entry: RetractEntry) => RetractAdapter | null,
  restore: RetractRestore,
  opts: ReconcileOptions = {},
): Promise<ReconcileResult> {
  const now = env.now()
  const due = retractDue(retractList(env.store, now), {
    owner: env.owner,
    now,
    workflowId: opts.workflowId,
    busy: env.busy,
    force: opts.force,
    staleMs: opts.staleMs ?? RETRACT_STALE_MS,
  })
  const reports: RetractReport[] = []
  for (const found of due) {
    const adapter = adapterFor(found)
    if (!adapter || env.busy.has(found.id)) continue
    env.busy.add(found.id)
    try {
      // 认领：别的页面看到最近有人在处理，就不会抢着做
      const entry = retractUpdate(env.store, found, { owner: env.owner, lastTriedAt: env.now() }, env.now())
      let resolution: RetractResolution
      try {
        resolution = await adapter.reconcile(entry)
      } catch (error) {
        reports.push(failed(env, entry, error))
        continue
      }
      if (resolution.revoked) {
        reports.push(settle(env, entry, resolution.content, restore, true))
      } else {
        retractDone(env.store, entry.id)
        reports.push({ entry, outcome: { status: 'rejected', reason: resolution.reason } })
      }
    } finally {
      env.busy.delete(found.id)
    }
  }
  return { reports, nextCheckIn: nextCheck(env, opts) }
}

/** 现在起多久之后值得再对账一次（不对账，只算时间）：点撤回后落入「待确认」时用它排定时器。 */
export function nextRetractCheck(env: RetractEnv, opts: ReconcileOptions = {}): number | null {
  return nextCheck(env, opts)
}

function nextCheck(env: RetractEnv, opts: ReconcileOptions): number | null {
  const now = env.now()
  return retractNextCheckIn(retractList(env.store, now), {
    owner: env.owner,
    now,
    workflowId: opts.workflowId,
    busy: env.busy,
    staleMs: opts.staleMs ?? RETRACT_STALE_MS,
  })
}
