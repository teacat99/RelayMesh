// 撤回的两个适配器（#382）：「撤回一条排队的追加」与「撤回对智能体提问的回复」各自怎么发请求、怎么在没拿到答复之后对账。
// 请求由调用方注入（真实现在 views/FeedbackView.vue：走会话 store 的撤回动作，它们会顺手把本地列表对上），所以这里能直接用假请求测。
// 流程（落盘、分类、重试节奏）在 lib/retractFlow.ts。
import type { FeedbackSession, RevokedFeedbackResult } from '../api/types'
import type { RetractAdapter, RetractContent } from './retractFlow'
import type { RetractEntry, RetractKind } from './retractPending'

export interface RetractApis {
  /** POST /feedbacks/queued/:id/revoke：返回撤回结果；响应里没有撤回内容（比如被中间的反代换成了一页 HTML）时返回 undefined。 */
  revokeQueued(queuedId: number, workflowId: string): Promise<RevokedFeedbackResult | undefined>
  /** POST /sessions/:id/revoke。 */
  revokeSession(sessionId: string): Promise<RevokedFeedbackResult | undefined>
  /** GET /sessions/:id：只用来判断这一轮现在是什么状态。 */
  getSession(sessionId: string): Promise<{ session: Pick<FeedbackSession, 'status' | 'consumed_by_ai'> }>
  /** 查清会话已经被撤回之后，让界面把本地的会话状态对上（整表校准）。 */
  refreshSessions(): void
}

/**
 * 把服务端的撤回结果变成统一的内容。没有结果对象 = 响应不是预期的格式：当作「不确定」抛出（普通 Error 没有 response，会被归为不确定），
 * 绝不能静默当成功或失败——请求其实已经被服务端处理了。
 */
export function contentOfRevoked(r: RevokedFeedbackResult | undefined | null): RetractContent {
  if (!r || typeof r !== 'object') throw new Error('撤回的响应格式不对（没有拿到撤回的内容），结果还需要确认')
  return {
    text: r.response_text || '',
    presets: Array.isArray(r.user_messages) ? r.user_messages : [],
    images: Array.isArray(r.images) ? r.images : [],
    delivered: r.delivered,
    agentNotified: r.agent_notified,
    replay: r.already_revoked === true,
  }
}

export function retractAdapterFor(apis: RetractApis, kind: RetractKind, targetId: string, workflowId: string): RetractAdapter {
  if (kind === 'queued') {
    // 服务端对已撤回的追加幂等重放：再发一次同样的撤回，撤回过就拿回同一份内容，没撤回过就是真撤回——所以对账就是重发
    const call = async () => contentOfRevoked(await apis.revokeQueued(Number(targetId), workflowId))
    return { attempt: call, reconcile: async () => ({ revoked: true, content: await call() }) }
  }
  // 会话回复：服务端撤回后就清空了回复，不能重放。先查这一轮的状态：回到待答复 = 撤回已生效，用本机副本放回；
  // 仍是已完成且没被智能体取走 = 撤回根本没到服务端，重新撤回；其余 = 撤回不了了。
  const fromEntry = (e: RetractEntry): RetractContent => ({ text: e.text, presets: [...e.presets], images: [] })
  return {
    attempt: async () => contentOfRevoked(await apis.revokeSession(targetId)),
    reconcile: async entry => {
      if (entry.revoked) return { revoked: true, content: fromEntry(entry) }
      const { session } = await apis.getSession(targetId)
      if (session.status === 'pending') {
        apis.refreshSessions()
        return { revoked: true, content: fromEntry(entry) }
      }
      if (session.status === 'completed' && !session.consumed_by_ai) {
        return { revoked: true, content: contentOfRevoked(await apis.revokeSession(targetId)) }
      }
      if (session.status === 'completed') return { revoked: false, reason: '智能体已经读取了这一轮的回复，不能再撤回。' }
      return { revoked: false, reason: `这一轮的状态已经变了（${session.status}），不能再撤回。` }
    },
  }
}
