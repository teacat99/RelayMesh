// 侧栏「群聊」列表的折叠状态（#278，用户 #2563：给群聊加折叠按钮，默认折叠显示）。
//
// 「群聊」入口下面会列出最多 5 个最近有动静的群；现在这个列表可以折叠，而且默认是折叠的。
// - 默认折叠：只有明确记下「1」才是展开；没有记忆、记的值不对、读不了存储（隐私模式）一律是折叠。
// - 记忆存在 localStorage，全站一份：它是浏览器级的显示偏好（只有一个开关、没有任何业务内容），与登录的人、工作流都无关。
// - 折叠不会漏消息：总入口那一行的未读 / @我 角标照旧显示（来自整个群聊的合计）；列表里每个群各自的角标跟着列表一起收起。
// - 折叠时群列表与「加载中」的骨架行都不画：骨架是 #246 为展开状态准备的（群列表晚到的那一帧会把下面整体推下去），折叠时没有东西会晚到。

/** localStorage 的键：值是 '1' = 展开；没有 / '0' / 其它 = 折叠。 */
export const SIDEBAR_GROUPS_OPEN_KEY = 'relaymesh_sidebar_groups_open'

type FoldStore = Pick<Storage, 'getItem' | 'setItem'>

function defaultStorage(): FoldStore | null {
  try {
    return typeof localStorage === 'undefined' ? null : localStorage
  } catch {
    // 隐私模式 / 被禁用：当作没有记忆，侧栏照常工作（每次都是默认的折叠）
    return null
  }
}

/** 侧栏「群聊」列表现在是不是展开的（默认 false）。 */
export function readSidebarGroupsOpen(storage: FoldStore | null = defaultStorage()): boolean {
  if (!storage) return false
  try {
    return storage.getItem(SIDEBAR_GROUPS_OPEN_KEY) === '1'
  } catch {
    return false
  }
}

/** 记下展开 / 折叠；和已经记着的一样就不写存储；存储不可用（配额满 / 被禁用）就记不住，下次回到默认的折叠。 */
export function writeSidebarGroupsOpen(open: boolean, storage: FoldStore | null = defaultStorage()): void {
  if (!storage) return
  if (readSidebarGroupsOpen(storage) === open) return
  try {
    storage.setItem(SIDEBAR_GROUPS_OPEN_KEY, open ? '1' : '0')
  } catch {
    // 配额满 / 被禁用：记不住就记不住
  }
}

/**
 * 总入口那一行要不要高亮成「当前页」：
 *  - 在群聊总页（没有指定群）：是；
 *  - 在某个群的页面：列表展开时由列表里那个群的一行高亮；折叠时看不到那一行，由总入口高亮，免得「现在在哪」一点提示都没有；
 *  - 不在群聊的任何页面：否。
 */
export function groupEntryActive(s: { onGroupPage: boolean; activeGroupId: string; open: boolean }): boolean {
  return s.onGroupPage && (!s.activeGroupId || !s.open)
}

/** 折叠按钮的名字（读屏与悬停提示）：没有群时说明为什么点不了。 */
export function groupsToggleLabel(s: { open: boolean; empty: boolean }): string {
  if (s.empty) return '还没有群聊'
  return s.open ? '折叠群聊列表' : '展开群聊列表'
}
