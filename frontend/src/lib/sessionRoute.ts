import { ref } from 'vue'
import { deepLinkTarget } from './notifyBus'

/**
 * 会话路由（#353 C1）：地址 `/?wf=<工作流键>` 与「界面此刻选中的工作流」双向同步。
 *
 * 为什么要有：以前切换会话只改内存里的选中项，地址永远是 `/`——刷新页面落回「默认会话」（会话跳变），浏览器后退直接离开应用
 * （切了十个会话也只有一条历史），复制地址发给别人也指不到会话。现在：
 *   - 用户点某个会话（侧栏、搜索、通知、任务里的关联会话）→ 地址新增一条历史 `/?wf=<键>`，后退 / 前进在会话之间走；
 *   - 程序兜底的选中（页面刚打开选默认会话、服务端「当前会话」变了、归档后回退）→ 只改写当前这条历史，不新增；
 *   - 地址驱动的选中（刷新、后退 / 前进、点站内深链）→ 地址本来就对，不再写；一次性参数 `s` / `q` 处理完就去掉，`wf` 留着。
 *
 * 键 = 工作流号（没有就用会话号），与 stores/session.ts 的 selectSession 一致。
 */

/** 谁发起了这一次选中：user = 用户点的；auto = 程序兜底；route = 由地址驱动。 */
export type SelectionSource = 'user' | 'auto' | 'route'

/** 写地址的方式：push = 新增历史；replace = 改写当前历史；none = 不用写。 */
export type RouteWriteMode = 'push' | 'replace' | 'none'

export interface KeyedSession {
  workflow_id?: string
  session_id?: string
}

/** 会话所属的工作流键（没有工作流号就用会话号）。 */
export function workflowKeyOf(s: KeyedSession | null | undefined): string {
  return (s?.workflow_id || s?.session_id || '').trim()
}

/**
 * 正在把「界面选中的工作流」写回地址：这一小段里地址还是旧的，不能把它当成「还没处理的深链」
 * （否则会话页会闪一下占位、还会按旧地址再解析一遍、把用户刚点的会话顶掉）。
 */
export const routeWriting = ref(false)

/**
 * 地址里的 wf 与界面最近一次「对上」的那个工作流键：处理完地址上的目标、把选中写回地址、或观察到两者一致时更新。
 * 用来区分两种「地址与界面不一致」——地址上的目标还没被界面应用过（页面刚打开、后退中：地址说了算），
 * 与界面已经变了、地址还停在旧的（该把地址跟上）。不进渲染，所以不用响应式。
 */
let appliedKey = ''
export const getAppliedWorkflow = (): string => appliedKey
export const setAppliedWorkflow = (key: string): void => {
  appliedKey = key
}

export interface RouteWriteInput {
  routeName: unknown
  query: Record<string, unknown> | null | undefined
  /** 界面此刻显示的工作流键（选中的优先，没选时看当前待答的那个）。 */
  selectedKey: string
  /** 最近一次选中的发起者；一次都没选过（界面显示的是「当前会话」）按 auto。 */
  source: SelectionSource
  /** 触发这次判断的是：界面选中的工作流变了（state），还是地址变了 / 路由切换了（route）。 */
  trigger: 'state' | 'route'
  /** getAppliedWorkflow() 的值。 */
  appliedWf: string
}

/**
 * 界面选中的工作流与地址不一致时，该不该写、怎么写（纯函数，规则见文件头）：
 *   - 只有 home 路由才同步；带着一次性参数（s / q）时让 useNotifyRuntime.openDeepLink 处理，处理完它自己写 wf；
 *   - 地址里没有 wf：补写（replace，不新增历史）——页面刚打开、从别的页面回首页都是这种；
 *   - 地址里有 wf 但与界面不同：
 *       · 「地址变了」（后退 / 前进 / 点链接）→ 地址说了算，不写（由深链处理去选中）；
 *       · 地址上的目标界面还没应用过（appliedWf 对不上：页面刚打开时界面先选了占位的默认会话）→ 也是地址说了算，不能拿占位把深链盖掉；
 *       · 「界面变了」且地址是界面上次对上的那个 → 用户点的新增历史（push），程序兜底的改写当前历史（replace）；由地址驱动的选中不写。
 */
export function planRouteWrite(i: RouteWriteInput): RouteWriteMode {
  if (i.routeName !== 'home') return 'none'
  if (!i.selectedKey) return 'none'
  const { wf, sid, q } = deepLinkTarget(i.query)
  if (sid || q) return 'none'
  if (wf === i.selectedKey) return 'none'
  if (!wf) return 'replace'
  if (i.trigger === 'route') return 'none'
  if (i.source === 'route') return 'none'
  if (wf !== i.appliedWf) return 'none'
  return i.source === 'user' ? 'push' : 'replace'
}

/** 路由查询参数的值（vue-router 的 LocationQueryRaw 子集）。 */
export type HomeQuery = Record<string, string | null | (string | null)[]>

/**
 * 深链处理完 / 要写入工作流键之后的查询参数：去掉一次性的 wf / s / q，别的参数（如 rm_diag）原样保留，再按需写入 wf。
 * key 为空 = 只去掉、不写（找不到目标时回到默认视图）。
 */
export function queryWithWorkflow(query: Record<string, unknown> | null | undefined, key: string): HomeQuery {
  const next: HomeQuery = {}
  for (const [k, v] of Object.entries(query ?? {})) {
    if (k === 'wf' || k === 's' || k === 'q') continue
    if (typeof v === 'string' || v === null) next[k] = v
    else if (Array.isArray(v)) next[k] = v.filter((x): x is string | null => typeof x === 'string' || x === null)
  }
  if (key) next.wf = key
  return next
}

/** 首页的路由位置：带上工作流键，别的查询参数保留。 */
export function homeLocation(query: Record<string, unknown> | null | undefined, key: string): { name: 'home'; query: HomeQuery } {
  return { name: 'home', query: queryWithWorkflow(query, key) }
}

/** 两个深链目标是不是同一个（用来判断处理期间地址有没有被换掉）。 */
export function sameDeepLinkTarget(a: { wf: string; sid: string; q: string }, b: { wf: string; sid: string; q: string }): boolean {
  return a.wf === b.wf && a.sid === b.sid && a.q === b.q
}
