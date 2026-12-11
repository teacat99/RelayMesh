// 发送队列的两条流程（#345）：一次提交怎么落盘 / 收尾，以及页面重新打开时怎么把被中断的内容放回输入框。
// 存储、时钟、「放回输入框」都由调用方注入，所以整条流程能用假存储与假输入区直接测（见 sendOutboxFlow.test.ts）；
// 接线（真的清空输入区、发请求、弹提示）在 views/FeedbackView.vue。队列本身的存取规则见 lib/sendOutbox.ts。
import type { DraftStorage } from './localDraft'
import {
  outboxBegin,
  outboxDone,
  outboxList,
  outboxMarkFailed,
  outboxNextStaleIn,
  outboxRecoverable,
  stripTransport,
  type OutboxEntry,
  type OutboxImage,
  type OutboxInput,
} from './sendOutbox'

/** 要放回输入框的内容：就是提交时用户在输入区里的原始输入。 */
export interface RestoredContent {
  workflowId: string
  text: string
  presets: string[]
  images: OutboxImage[]
}

export interface FlowEnv {
  /** 本机存储；不可用时为 null（提交照常发，只是页面中途死亡时没有恢复的保险）。 */
  store: DraftStorage | null
  /** 当前页面实例的标识。 */
  owner: string
  now: () => number
}

export type SendOutcome<T> =
  /** 服务器确认收下（后面的本地环节也正常）。 */
  | { status: 'sent'; value: T }
  /** 服务器已经收下，但随后的本地环节出错：这条已经落库，不能放回输入框（否则会重复发送）。 */
  | { status: 'accepted'; error: unknown }
  /** 服务器没有收下。restored=true：内容已放回输入框；false：当时放不回去，已留在队列里，下次打开这个工作流时放回。 */
  | { status: 'failed'; error: unknown; restored: boolean }

export interface SendHooks<T> {
  /** 落盘之后、请求之前调用：清空输入区。 */
  beforeSend?: () => void
  /** 发请求。服务器确认收下（POST 返回）的那一刻要调用 onAccepted，再去做本地的补丁与校准。 */
  send: (onAccepted: () => void) => Promise<T>
  /** 失败时把内容放回输入框；返回 false 表示现在放不回去（输入区不在这个工作流上）。内存里的内容是完整的（含全部图片）。 */
  restore: (content: RestoredContent) => boolean
}

/**
 * 一次提交：先把原始输入落盘 → 清空输入区 → 发请求。
 *  - 收下 → 队列移除；
 *  - 没收下 → 先放回输入框，放回去之后才移除队列里的备份（放不回去就留着并标记失败，不丢）；
 *  - 请求已被收下之后本地环节出错（补丁 / 校准抛异常）→ 当作已送达，不放回。
 * 这个函数不抛异常：结果都在返回值里，由调用方决定怎么提示。
 */
export async function sendWithOutbox<T>(env: FlowEnv, input: OutboxInput, hooks: SendHooks<T>): Promise<SendOutcome<T>> {
  const ticket = outboxBegin(env.store, env.owner, input, env.now())
  let accepted = false
  const markAccepted = () => {
    if (accepted) return
    accepted = true
    outboxDone(env.store, ticket.id)
  }
  try {
    hooks.beforeSend?.()
    const value = await hooks.send(markAccepted)
    markAccepted()
    return { status: 'sent', value }
  } catch (error) {
    if (accepted) return { status: 'accepted', error }
    let restored = false
    try {
      // 图片还是内存里的完整对象（不受队列的图片预算限制）；只去掉仅用于传输的引用字段（draft_key 等），输入区自己维护云端引用
      restored = hooks.restore({ workflowId: input.workflowId, text: input.text, presets: input.presets, images: input.images.map(stripTransport) })
    } catch {
      restored = false
    }
    if (restored) outboxDone(env.store, ticket.id)
    else outboxMarkFailed(env.store, ticket.id, env.now())
    return { status: 'failed', error, restored }
  }
}

export interface RecoverDeps extends FlowEnv {
  /** 放回输入框；返回 false = 现在放不回去（输入区没绑定这个工作流 / 还没就绪），条目留在队列里等下次。 */
  restore: (content: RestoredContent) => boolean
}

export interface RecoverResult {
  restored: RestoredContent[]
  /** 这些条目里没能存进队列的图片张数（页面死亡后只能靠队列恢复，超预算的图片回不来）。 */
  droppedImages: number
  /** 多久之后值得再看一次（还有别的页面留下的、尚未到点的条目）；没有就是 null。 */
  nextCheckIn: number | null
}

/**
 * 把被中断的内容放回输入框：页面启动、切换工作流、定时器到点时调用。
 * 只处理 outboxRecoverable 认定的条目；放得回去的才移除，其余留在队列里。
 */
export function recoverOutbox(deps: RecoverDeps, workflowId?: string): RecoverResult {
  const now = deps.now()
  const entries = outboxList(deps.store, now)
  const due = outboxRecoverable(entries, deps.owner, now, workflowId)
  const restored: RestoredContent[] = []
  const restoredIds = new Set<string>()
  let droppedImages = 0
  for (const e of due) {
    const content = contentOf(e)
    let ok = false
    try {
      ok = deps.restore(content)
    } catch {
      ok = false
    }
    if (!ok) continue
    outboxDone(deps.store, e.id)
    restoredIds.add(e.id)
    restored.push(content)
    droppedImages += e.droppedImages
  }
  const remaining = entries.filter(e => !restoredIds.has(e.id))
  return { restored, droppedImages, nextCheckIn: outboxNextStaleIn(remaining, deps.owner, now, workflowId) }
}

function contentOf(e: OutboxEntry): RestoredContent {
  return { workflowId: e.workflowId, text: e.text, presets: [...e.presets], images: e.images }
}
