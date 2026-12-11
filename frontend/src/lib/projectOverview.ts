// 项目页三个概览页签（会话 / 群聊 / 任务，#291）用到的纯函数：行的整理、排序与文案。页面组件只管画。
//
// 三个页签都是「完整列表 + 点一行跳到具体页面」（用户 #3278 / Q171 = b）：
//   会话 → 本项目成员工作流的会话，点一行回到会话页并定位到这个工作流；
//   群聊 → 群里有本项目成员的群（服务端 GET /groups?project_id=N 筛好、排好），点一行进入群聊；
//   任务 → 本项目的任务板（项目自己的板 + 成员工作流还钉着的独立板），点一行在任务清单页打开这条任务。

import type { FeedbackSession } from '../api/types'
import type { GroupSummary } from '../api/groups'
import type { ProjectBoard } from '../api/projects'
import { displayRounds } from './workflowRounds'
import { workflowLabel } from './workItems'

// ---------- 会话 ----------

export interface ProjectSessionRow {
  workflowId: string
  /** 会话列表里有没有这个工作流（列表给每个工作流至少带一行，含已归档的；没有的是刚建立、列表还在刷新的）。 */
  inList: boolean
  title: string
  summary: string
  /** 与侧栏同口径的轮次状态：有待答复的一轮为 pending，否则是最近一行的状态；不在列表里为空。 */
  roundStatus: string
  /** 推导会话级状态用的代表会话：有待答复的一轮取它，否则取最近一行（侧栏卡也是这么选的）；不在列表里为 null。 */
  raw: FeedbackSession | null
  /** 最近动静（ISO）：最近一行的更新 / 创建时间与智能体最近一次交互里较晚的；不在列表里为空串。 */
  lastAt: string
  /** 一共几轮：服务端给的总数与列表里的行数取较大者（同侧栏的「N 轮」）。 */
  rounds: number
  directory: string
  host: string
}

function ms(iso: string | null | undefined): number {
  const t = iso ? Date.parse(iso) : NaN
  return Number.isFinite(t) ? t : 0
}

/** 几个 ISO 时间里最晚的那个；都不合法返回空串。 */
function latestIso(...list: Array<string | null | undefined>): string {
  let best = ''
  let bestMs = 0
  for (const s of list) {
    const t = ms(s)
    if (t > bestMs) {
      bestMs = t
      best = s as string
    }
  }
  return best
}

/**
 * 把项目的成员工作流整理成会话页签的行。
 *
 * workflowIds 是项目详情里的 workflows（成员工作流，来自 GET /projects/:id）；sessions 是会话列表（stores/session）；
 * rounds 是各工作流在库里的总轮数（stores/session 的 workflowRounds）。
 * 排序：在会话列表里的在前，按最近动静从新到旧（动静一样按工作流编号）；不在列表里的排最后、按编号。
 * 同一个工作流编号只出现一次；空编号忽略。
 */
export function buildProjectSessionRows(
  workflowIds: readonly string[],
  sessions: readonly FeedbackSession[],
  rounds: Readonly<Record<string, number>> = {}
): ProjectSessionRow[] {
  const wanted = new Set<string>()
  for (const id of workflowIds) if (id) wanted.add(id)
  const byWorkflow = new Map<string, FeedbackSession[]>()
  for (const s of sessions) {
    const wf = s.workflow_id
    if (!wf || !wanted.has(wf)) continue
    const list = byWorkflow.get(wf)
    if (list) list.push(s)
    else byWorkflow.set(wf, [s])
  }
  const rows: ProjectSessionRow[] = []
  for (const wf of wanted) {
    const group = byWorkflow.get(wf)
    if (!group || group.length === 0) {
      rows.push({ workflowId: wf, inList: false, title: wf, summary: '', roundStatus: '', raw: null, lastAt: '', rounds: displayRounds(rounds[wf], 0), directory: '', host: '' })
      continue
    }
    const sorted = [...group].sort((a, b) => ms(b.created_at) - ms(a.created_at))
    const latest = sorted[0]
    const pending = sorted.find(s => s.status === 'pending')
    rows.push({
      workflowId: wf,
      inList: true,
      title: latest.title || `工作流: ${wf}`,
      summary: latest.summary || '',
      roundStatus: pending ? 'pending' : latest.status,
      raw: pending || latest,
      lastAt: latestIso(latest.updated_at, latest.created_at, latest.agent_last_activity_at),
      rounds: displayRounds(rounds[wf], group.length),
      directory: latest.project_directory || '',
      host: latest.host_name || '',
    })
  }
  return rows.sort((a, b) => {
    if (a.inList !== b.inList) return a.inList ? -1 : 1
    const d = ms(b.lastAt) - ms(a.lastAt)
    if (d !== 0) return d
    return a.workflowId < b.workflowId ? -1 : a.workflowId > b.workflowId ? 1 : 0
  })
}

/** 会话页签顶上的一句概况：「共 N 个会话」，有还没载入会话列表的再补一句。 */
export function sessionsSummaryText(rows: readonly ProjectSessionRow[]): string {
  if (rows.length === 0) return ''
  const hidden = rows.filter(r => !r.inList).length
  const base = `共 ${rows.length} 个会话`
  return hidden > 0 ? `${base}，其中 ${hidden} 个会话还没载入` : base
}

/** 一行右侧的轮数文案：1 轮不写（没有信息量）。 */
export function roundsText(rounds: number): string {
  return rounds > 1 ? `${rounds} 轮` : ''
}

// ---------- 群聊 ----------

/**
 * 群聊页签里一行的成员说明：「本项目 2 位成员」「本项目 1 位 · 另有 1 位来自别处」。
 * 本项目 / 别处来的两个数只有按项目过滤的列表才带（member_count 含「你」自己，不能拿它减本项目的数）；没带就退回「N 位成员」。
 */
export function groupMembersText(g: Pick<GroupSummary, 'member_count' | 'project_members' | 'other_members'>): string {
  const mine = g.project_members ?? 0
  if (mine <= 0) return `${g.member_count} 位成员`
  const other = g.other_members ?? 0
  return other > 0 ? `本项目 ${mine} 位 · 另有 ${other} 位来自别处` : `本项目 ${mine} 位成员`
}

/** 群聊页签顶上的一句概况。 */
export function groupsSummaryText(list: readonly Pick<GroupSummary, 'unread' | 'mentioned'>[]): string {
  if (list.length === 0) return ''
  const unread = list.reduce((n, g) => n + (g.unread || 0), 0)
  const mentioned = list.reduce((n, g) => n + (g.mentioned || 0), 0)
  const parts = [`共 ${list.length} 个群聊`]
  if (mentioned > 0) parts.push(`${mentioned} 条点名了你`)
  else if (unread > 0) parts.push(`${unread} 条未读`)
  return parts.join('，')
}

// ---------- 任务 ----------

/** 任务板在页签里的名字：项目自己的板、别的项目的板、工作流的独立板各一种写法。 */
export function boardLabel(
  b: Pick<ProjectBoard, 'own' | 'kind' | 'project_name' | 'workflow_id'>,
  known: readonly { workflow_id: string; title?: string }[] = []
): string {
  if (b.own) return '项目任务板'
  if (b.kind === 'project') return `${b.project_name || '另一个项目'}的任务板`
  return `${workflowLabel(b.workflow_id, known as { workflow_id: string; title?: string }[])} 的独立板`
}

/** 一张板的数字：没有任务时写「还没有任务」。 */
export function boardCountText(b: Pick<ProjectBoard, 'total' | 'active' | 'doing' | 'review' | 'user_review'>): string {
  if (b.total <= 0) return '还没有任务'
  const parts = [`未完成 ${b.active}`]
  if ((b.user_review ?? 0) > 0) parts.push(`评审 ${b.user_review}`)
  if (b.doing > 0) parts.push(`进行中 ${b.doing}`)
  if (b.review > 0) parts.push(`验证中 ${b.review}`)
  return `${parts.join(' · ')} · 共 ${b.total}`
}

/** 非项目自己的板为什么会出现在这里（页签里给一句说明，免得用户以为串了项目）。 */
export function boardWhyText(b: Pick<ProjectBoard, 'own' | 'kind'>): string {
  if (b.own) return ''
  if (b.kind === 'project') return '本项目有成员在这张板上留着任务（板属于另一个项目），这里只看不合并。'
  return '本项目的成员先有了任务、后来才归入项目，这些任务还留在它原来的独立板上，这里只看不合并。'
}

/** 选哪张板：想要的板还在就用它，否则用服务端的默认板，再不行用第一张。没有板返回空串。 */
export function pickBoardKey(boards: readonly Pick<ProjectBoard, 'board_key'>[], wanted: string, serverDefault: string): string {
  const has = (k: string) => !!k && boards.some(b => b.board_key === k)
  if (has(wanted)) return wanted
  if (has(serverDefault)) return serverDefault
  return boards[0]?.board_key ?? ''
}
