import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { deepLinkTarget, isDeepLinkPending } from '../lib/notifyBus'
import { routeWriting, workflowKeyOf } from '../lib/sessionRoute'
import { useSessionStore } from '../stores/session'

/**
 * 地址上还没处理完的深链接（?wf=… / ?s=…）指向哪个工作流；没有深链、已经处理完（useNotifyRuntime 选中目标后，地址上的 wf 与界面选中的一致）、
 * 或只带了会话编号（工作流要等简略会话列表回来才知道）时是空串。
 *
 * 用途：深链接冷打开（刷新 /?wf=X 也是）时目标工作流要等简略会话列表回来才解析出来，那之前会话页的「当前工作流」是空的，
 * 外壳件的占位（lib/shellHints.ts，#246）靠它在第一帧就能按目标工作流的记忆画出来。
 *
 * 会话路由（#353 C1）之后处理完的地址会一直带着 ?wf=<当前工作流>，所以要和界面选中的工作流比：相同才算处理完。
 */
export function usePendingDeepLinkWf() {
  const route = useRoute()
  const sessions = useSessionStore()
  return computed(() => {
    const selectedKey = workflowKeyOf(sessions.selectedSession || sessions.currentSession)
    return isDeepLinkPending(route.name, route.query, selectedKey, routeWriting.value) ? deepLinkTarget(route.query).wf : ''
  })
}
