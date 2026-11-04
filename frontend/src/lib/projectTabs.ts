// 项目页的页签（#156 批 3；#291 起由三个增到六个）：会话 / 群聊 / 任务 / 知识库 / 模块 / 管理；「管理」里再分四个分区——设置 / 迁移 / 授权 / 审计。
//
// 前三个是「概览」页签（#291，用户 #3278 / Q171 = b）：本项目的会话、群聊、任务各是一份完整列表，点一行跳到具体页面；
// 默认落在第一个（会话）。知识库不再是默认页签——要直达它，地址里必须写 ?tab=kb（`projectTabQuery('kb')` / docNav 的 projectKbLocation 已经写了）。
//
// 地址里仍然用 ?tab=<取值>，原有的取值保持不变：kb | modules | module | settings | migration | grants | audit，
// 所以确认卡、文档页的「去迁移」、书签这些带着明确取值的旧链接照旧可用：
// settings / migration / grants / audit 统归「管理」页签，并指明落在哪个分区；`?tab=manage` 是手输的写法，落在默认分区（设置）。
// 唯一变了的是「没写 tab」的老地址（/projects/3）：以前是知识库，现在是会话。

export const MANAGE_SECTIONS = [
  { id: 'settings', label: '设置', hint: '项目名称与说明、权限档位、归入的目录' },
  { id: 'migration', label: '迁移', hint: '把还留在工作流里的老文档并入项目知识库' },
  { id: 'grants', label: '授权', hint: '给 Agent 身份授权，或撤销授权' },
  { id: 'audit', label: '审计', hint: '看谁在什么时候对项目做了什么' },
] as const

export type ManageSection = (typeof MANAGE_SECTIONS)[number]['id']

/** 对外的六个页签，顺序就是页面上从左到右的顺序。 */
export const PROJECT_TABS = [
  { id: 'sessions', label: '会话', hint: '本项目的会话：点一行回到会话页' },
  { id: 'groups', label: '群聊', hint: '有本项目成员的群聊：点一行进入群聊' },
  { id: 'tasks', label: '任务', hint: '本项目的任务清单：点一行在任务清单页打开' },
  { id: 'kb', label: '知识库', hint: '项目的文档' },
  { id: 'modules', label: '模块', hint: '项目的功能模块' },
  { id: 'manage', label: '管理', hint: '设置 / 迁移 / 授权 / 审计' },
] as const

export type ProjectTabId = (typeof PROJECT_TABS)[number]['id']
/** 页签；`module` 是「模块」页签下的单个模块页（地址 ?tab=module&m=<路径>），高亮仍是「模块」。 */
export type ProjectTab = ProjectTabId | 'module'

/** 没写 ?tab= 时落在哪：第一个页签（会话）。 */
export const DEFAULT_PROJECT_TAB: ProjectTabId = 'sessions'
export const DEFAULT_MANAGE_SECTION: ManageSection = 'settings'

export function isManageSection(v: unknown): v is ManageSection {
  return MANAGE_SECTIONS.some(s => s.id === v)
}

function isProjectTabId(v: unknown): v is ProjectTabId {
  return PROJECT_TABS.some(t => t.id === v)
}

/** 把地址里的 ?tab= 解析成「哪个页签 + （管理页签里）哪个分区」。没写 / 认不得的取值一律回到默认页签（会话）。 */
export function resolveProjectTab(raw: unknown): { tab: ProjectTab; section: ManageSection } {
  const t = Array.isArray(raw) ? raw[0] : raw
  if (t === 'module') return { tab: 'module', section: DEFAULT_MANAGE_SECTION }
  if (isProjectTabId(t)) return { tab: t, section: DEFAULT_MANAGE_SECTION }
  if (isManageSection(t)) return { tab: 'manage', section: t }
  return { tab: DEFAULT_PROJECT_TAB, section: DEFAULT_MANAGE_SECTION }
}

/** 页签条上哪个按钮高亮：单个模块页（module）归在「模块」下，其余一一对应。 */
export function highlightedTab(tab: ProjectTab): ProjectTabId {
  return tab === 'module' ? 'modules' : tab
}

/** 页面里要去的地方：页签、（管理里的）分区，或单个模块页（module + 路径）。 */
export type TabTarget = ProjectTabId | 'module' | ManageSection

/**
 * 去某个页签时地址里的 query：默认页签（会话）不写；管理里的分区写分区名（settings / migration / grants / audit）；
 * 单个模块页带上 m=<路径>。知识库要写 tab=kb（它不再是默认）。
 */
export function projectTabQuery(target: TabTarget, modulePath?: string): Record<string, string> {
  if (target === DEFAULT_PROJECT_TAB) return {}
  return { tab: target, ...(target === 'module' && modulePath ? { m: modulePath } : {}) }
}

/** 键盘在分区之间移动：上 / 左 = 前一个，下 / 右 = 后一个，Home / End 跳首尾；到头不循环。返回 null 表示这个键不管。 */
export function moveManageSection(cur: ManageSection, key: string): ManageSection | null {
  const i = MANAGE_SECTIONS.findIndex(s => s.id === cur)
  if (i < 0) return null
  let next = i
  if (key === 'ArrowUp' || key === 'ArrowLeft') next = Math.max(0, i - 1)
  else if (key === 'ArrowDown' || key === 'ArrowRight') next = Math.min(MANAGE_SECTIONS.length - 1, i + 1)
  else if (key === 'Home') next = 0
  else if (key === 'End') next = MANAGE_SECTIONS.length - 1
  else return null
  return MANAGE_SECTIONS[next].id
}
