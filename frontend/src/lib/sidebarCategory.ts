// 侧栏分类（#403，用户 #20850）：侧栏顶部是「会话 | 群聊 | 项目」三个分类，下面的列表随分类换。
//
// 这里只放纯逻辑（没有 Vue、没有网络），好用单测钉住：
//  - 路由 → 分类：打开某个页面（深链接、浏览器后退）时，分类自动对齐到那个页面所属的一类；
//  - 点分类格只换下面的列表，不跳页、不收抽屉——所以「分类」是侧栏自己的浏览状态，不是路由；
//  - 搜索：同一个搜索框，按当前分类过滤对应的列表；
//  - 分类格上的角标（群聊的未读 / 点名）。

export type SidebarCategory = 'sessions' | 'groups' | 'projects'

export interface SidebarCategoryDef {
  id: SidebarCategory
  label: string
  /** 悬停提示（也是读屏名字的补充）。 */
  title: string
}

/** 三个分类，顺序就是侧栏分类栏里从左到右的顺序。 */
export const SIDEBAR_CATEGORIES: readonly SidebarCategoryDef[] = [
  { id: 'sessions', label: '会话', title: '会话：智能体的汇报与你的答复' },
  { id: 'groups', label: '群聊', title: '群聊：把多个 Agent 拉进同一个群协作' },
  { id: 'projects', label: '项目', title: '项目：把同一产品的多个目录和文档合成一个知识库' }
]

/**
 * 路由名 → 这个页面所属的侧栏分类。
 * 群聊页（/group）归「群聊」；项目页与项目里的文档页（/projects…）归「项目」；
 * 其余——会话页、任务清单、设置、归档库、没有名字的路由——都归「会话」（它们的左侧列表就是会话列表）。
 */
export function categoryForRoute(name: unknown): SidebarCategory {
  if (name === 'group') return 'groups'
  if (name === 'projects' || name === 'project-doc') return 'projects'
  return 'sessions'
}

/** 搜索框里的占位文字：随分类换，说明现在搜的是什么。 */
export function searchPlaceholder(category: SidebarCategory): string {
  switch (category) {
    case 'groups':
      return '搜索群聊...'
    case 'projects':
      return '搜索项目...'
    default:
      return '搜索 Workflow / 工单...'
  }
}

/** 搜索匹配：不分大小写的子串；查询为空（或只有空白）时全部匹配；任何一个字段命中即可。 */
export function matchesQuery(query: string, fields: ReadonlyArray<string | null | undefined>): boolean {
  const q = query.trim().toLowerCase()
  if (!q) return true
  return fields.some(f => !!f && f.toLowerCase().includes(q))
}

/** 侧栏群聊列表：未归档的群（不再限制个数），按搜索词过滤；保持服务端给的顺序。 */
export function visibleGroups<T extends { title: string; archived?: boolean; preview?: string }>(list: readonly T[], query: string): T[] {
  return list.filter(g => !g.archived && matchesQuery(query, [g.title, g.preview]))
}

/** 侧栏项目列表：未归档的项目，按搜索词过滤（名字、标识、说明）；保持服务端给的顺序。 */
export function visibleProjects<T extends { name: string; slug?: string; description?: string; archived_at?: string | null }>(list: readonly T[], query: string): T[] {
  return list.filter(p => !p.archived_at && matchesQuery(query, [p.name, p.slug, p.description]))
}

/** 计数封顶：超过 99 写 99+（角标里放不下更长的数）。 */
export function capCount(n: number): string {
  return n > 99 ? '99+' : String(n)
}

export interface CategoryBadge {
  kind: 'mentioned' | 'unread'
  /** 角标上的字：点名写「@我 N」，未读只写数字。 */
  text: string
}

/**
 * 「群聊」格上的角标：有人点名您时「@N」（琥珀色）优先于未读数；都没有就不画。
 * 分类格只有 1/3 个侧栏宽（手机抽屉里约 90px），图标 + 「群聊」+ 完整的「@我 N」放不下，文字会被挤成一个字；所以这里只写「@N」，
 * 完整的说法（「有 N 条消息点名了您」）在悬停提示里；群列表的每一行仍写「@我 N」。
 */
export function groupsBadge(totals: { unread: number; mentioned: number }): CategoryBadge | null {
  if (totals.mentioned > 0) return { kind: 'mentioned', text: `@${capCount(totals.mentioned)}` }
  if (totals.unread > 0) return { kind: 'unread', text: capCount(totals.unread) }
  return null
}

/**
 * 「任务清单」入口上的一句话，窄屏版：只留进行中的数量；没有进行中的再退一步用完整概览里的第一项（评审 → 验证中 → 待办）。
 * 完整概览（lib/workItems 的 summarizeCounts）在宽屏上照旧显示；这一句让窄屏的入口行保持一行、不换行。
 */
export function compactWorkSummary(counts: { user_review?: number; doing?: number; review?: number; todo?: number } | null | undefined): string {
  if (counts?.doing) return `${counts.doing} 进行中`
  if (counts?.user_review) return `${counts.user_review} 评审`
  if (counts?.review) return `${counts.review} 验证中`
  if (counts?.todo) return `${counts.todo} 待办`
  return ''
}
