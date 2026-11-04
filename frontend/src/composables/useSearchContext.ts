import { useRoute } from 'vue-router'
import { searchContextFromRoute, type SearchContext } from '../lib/searchUi'
import { useSessionStore } from '../stores/session'

/**
 * 全局搜索打开时的上下文（在哪个项目 / 会话里）：路由里读得到的以路由为准，会话页（首页）看的是侧栏里选中的会话。
 * 返回一个函数而不是值：打开的那一刻才读，用的是当时的页面。
 */
export function useSearchContext(): () => SearchContext {
  const route = useRoute()
  const sessions = useSessionStore()
  // 与侧栏高亮同一个口径：用户正在查看的会话（selectedSession），没选定时回退到当前会话
  return () => searchContextFromRoute(route, (sessions.selectedSession || sessions.currentSession)?.workflow_id ?? '')
}
