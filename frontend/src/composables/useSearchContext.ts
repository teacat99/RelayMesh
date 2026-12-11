import { useRoute } from 'vue-router'
import { searchContextFromRoute, type SearchContext } from '../lib/searchUi'
import { useSessionStore } from '../stores/session'
import { usePendingDeepLinkWf } from './usePendingDeepLinkWf'

/**
 * 全局搜索打开时的上下文（在哪个项目 / 哪个会话里）：路由里的路径参数以路由为准，会话页（首页）看的是侧栏里选中的会话——
 * 会话有了自己的地址（?wf=，#353 C1）之后，地址是从选中状态派生的、写入是异步的，刚点了另一张会话卡片就打开搜索时地址可能还是旧的，
 * 所以首页以选中的会话为准；只有深链刚到、目标还没选中时才以地址里的 wf 为准（pendingWf）。
 * 返回一个函数而不是值：打开的那一刻才读，用的是当时的页面。
 */
export function useSearchContext(): () => SearchContext {
  const route = useRoute()
  const sessions = useSessionStore()
  const pendingWf = usePendingDeepLinkWf()
  // 与侧栏高亮同一个口径：用户正在查看的会话（selectedSession），没选定时回退到当前会话
  return () => searchContextFromRoute(route, (sessions.selectedSession || sessions.currentSession)?.workflow_id ?? '', pendingWf.value)
}
