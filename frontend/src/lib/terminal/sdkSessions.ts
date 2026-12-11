// 「运行」面板 → Cursor SDK →「环境与设置」页里「会话」栏的纯逻辑（#406；便于单元测试）：查询状态的说法、各个预设「下次接着哪个会话」的说法、
// 表里每一行的标记与时间、页脚的提示、刷新按钮能不能点。
//
// 数据来自 Hub 的 GET /terminal/sdk/hosts/:code/sessions：主机上的会话列表由垫片的 `agents --json` 经 ExecMesh 只读地查一次，
// Hub 再并上它自己记得的会话（SDK 对话记忆与最近的 SDK 运行记录）和各个预设的下次对话。这里的判断只服务于「让人看懂」：
// 查不查、能不能查、缓存多久、节流，都是服务端定的，界面只把结论摆出来；服务端回来的文字原样当文本显示（主机上回来的内容服务端都净化过）。

import type { SdkSessionItemView, SdkSessionPresetView, SdkSessionsView } from '@/api/terminal'
import { relativeTime } from './format'
import type { Tone } from './guiWake'

// ---------- 查询状态 ----------

/** 查询还在进行（在主机上跑，或在等批准）：界面要隔几秒再读一次。 */
export function sessionsNeedPoll(v: Pick<SdkSessionsView, 'state'> | null | undefined): boolean {
  return v?.state === 'loading' || v?.state === 'pending'
}

export interface SessionsNotice {
  tone: Tone
  /** 一句话标题（状态）。 */
  title: string
  /** 原因（服务端的话原样）；没有就是空串。 */
  detail: string
  /** 建议的下一步（服务端的话原样）；没有就是空串。 */
  next: string
  /** 失败时稳定的错误码（垫片的 workspace_missing / timeout…，或 Hub 的 run_denied / sdk_key_not_set…）；其余状态没有。 */
  code: string
  /** 在转圈（查询正在主机上跑）。 */
  spinner: boolean
}

const NOTICES: Record<string, { tone: Tone; title: string }> = {
  idle: { tone: 'info', title: '还没有查询' },
  loading: { tone: 'info', title: '正在主机上查询…' },
  pending: { tone: 'warn', title: '等待批准' },
  failed: { tone: 'bad', title: '没能列出会话' },
  blocked: { tone: 'warn', title: '现在查不了' },
  unsupported: { tone: 'info', title: '这类主机不支持' },
  no_shim: { tone: 'warn', title: '主机上没有垫片' },
  shim_old: { tone: 'warn', title: '垫片太旧' },
  busy: { tone: 'info', title: '主机正忙' },
  no_preset: { tone: 'info', title: '没有 SDK 预设' },
}

/** 非 ok 状态的提示框；ok（以及还没读到）没有提示框。Hub 以后加了新状态时照服务端的话原样显示。 */
export function sessionsNotice(v: SdkSessionsView | null | undefined): SessionsNotice | null {
  if (!v || v.state === 'ok') return null
  const n = NOTICES[v.state] ?? { tone: 'info' as Tone, title: v.state || '未知状态' }
  // 运行被拒批 / 被取消是人自己（或别人）的决定，不是出了故障：用提醒的语气，不用报错的红色。
  const decided = v.state === 'failed' && (v.code === 'run_denied' || v.code === 'run_cancel')
  return {
    tone: decided ? 'warn' : n.tone,
    title: n.title,
    detail: v.message ?? '',
    next: v.next ?? '',
    code: v.state === 'failed' ? (v.code ?? '') : '',
    spinner: v.state === 'loading',
  }
}

export interface RefreshAction {
  enabled: boolean
  label: string
  /** 不能点的原因；能点时是空串。 */
  why: string
  /** 鼠标悬停的说明：不能点时就是原因，能点时说这一下会做什么。 */
  title: string
}

/**
 * 刷新按钮：busy 是页面自己有请求在路上。「需批准」的主机展开时不会自己查询，服务端的提示就是「点『刷新』发起一次查询」，
 * 所以这个按钮永远叫「刷新」（不在 idle 时改名，免得提示与按钮对不上）。
 */
export function refreshAction(v: SdkSessionsView | null | undefined, busy: boolean): RefreshAction {
  const label = '刷新'
  const no = (why: string): RefreshAction => ({ enabled: false, label, why, title: why })
  if (busy) return no('正在读取…')
  switch (v?.state) {
    case 'loading':
      return no('查询正在主机上进行，等它结束')
    case 'pending':
      return no('查询在等你到 ExecMesh 里批准，批准之后这里会自动更新')
    case 'unsupported':
      return no('这类主机不支持一键管理')
    case 'no_preset':
      return no('没有 SDK 预设，就没有可查的目录')
  }
  const title =
    v?.state === 'idle'
      ? '在主机上查询一次（这台主机的执行模式是「需批准」，要到 ExecMesh 里批准）'
      : '重新在主机上查一次（同一目录 10 秒内只认一次）'
  return { enabled: true, label, why: '', title }
}

/** 目录候选：这台主机上这个工作流的 SDK 预设用到的全部工作目录；只有一个（或没有）时不需要选。 */
export function dirChoices(v: Pick<SdkSessionsView, 'dirs'> | null | undefined): string[] {
  const dirs = v?.dirs ?? []
  return dirs.length > 1 ? dirs : []
}

// ---------- 预设：下次接着哪个 ----------

export interface PresetLine {
  id: string
  name: string
  /** 下次运行接对话的方式：指定会话 / 新会话 / 最近会话。 */
  modeLabel: string
  /** 一句话说明下次会接哪个、为什么。 */
  detail: string
  tone: Tone
  /** 它下次接着的会话编号；不知道（或每次新开）就是空串。 */
  conv: string
}

const MODE_LABELS: Record<string, string> = { resume: '指定会话', new: '新会话', continue: '最近会话' }

/** hostListed 为真表示主机上的会话列表拿到了（决定「最近会话」找不到可接的会话时怎么说）。 */
export function presetLine(p: SdkSessionPresetView, hostListed: boolean): PresetLine {
  const base = { id: p.id, name: p.name || p.id, modeLabel: MODE_LABELS[p.mode] ?? (p.mode || '未知') }
  switch (p.mode) {
    case 'resume':
      if (p.conversation_id) {
        const from = p.pinned ? '预设里固定的编号' : '这个工作流里 SDK 记着的会话'
        return { ...base, detail: `接着 ${p.conversation_id}（${from}）`, tone: 'ok', conv: p.conversation_id }
      }
      return { ...base, detail: p.problem || '还不知道要接着哪个会话：在预设里固定一个编号，或改成「新会话」先跑一次', tone: 'warn', conv: '' }
    case 'new':
      return { ...base, detail: '下次运行会新开一个会话', tone: 'info', conv: '' }
    case 'continue':
      if (p.next_conversation_id) {
        return { ...base, detail: `垫片会接 ${p.next_conversation_id}（主机上最近用过、没归档的那个）`, tone: 'ok', conv: p.next_conversation_id }
      }
      return {
        ...base,
        detail: hostListed ? '主机上没有没归档的会话可接' : '垫片会接这个目录里最近用过、没归档的会话（还没拿到主机的列表，不知道是哪个）',
        tone: hostListed ? 'warn' : 'info',
        conv: '',
      }
    default:
      return { ...base, detail: p.problem ?? '', tone: 'info', conv: p.conversation_id ?? '' }
  }
}

// ---------- 表里的一行 ----------

export interface SessionBadge {
  key: 'archived' | 'missing' | 'remembered'
  label: string
  tone: Tone
  /** 鼠标悬停时的解释。 */
  title: string
}

/** 一行上的标记：已归档、主机上找不到、工作流记着的。 */
export function sessionBadges(it: SdkSessionItemView): SessionBadge[] {
  const out: SessionBadge[] = []
  if (it.remembered) {
    out.push({
      key: 'remembered',
      label: '工作流记着的',
      tone: 'ok',
      title: '这个工作流最近一次 SDK 运行用的会话：「新会话 · 记下编号」与没固定编号的「指定会话」预设下次会接着它',
    })
  }
  if (it.archived) {
    out.push({ key: 'archived', label: '已归档', tone: 'info', title: '主机上把它归档了：「最近会话」不会接它' })
  }
  if (it.missing) {
    out.push({
      key: 'missing',
      label: '主机上找不到',
      tone: 'warn',
      title: 'Hub 记得它，但主机的会话列表里没有：可能被删除、换了目录，或桥的状态被清过；接着它多半会失败（找不到要续接的会话）',
    })
  }
  return out
}

/** 这一行从哪来：主机的列表 / Hub 的记录 / 两边都有。 */
export function sessionSourceLabel(source: string | undefined): string {
  switch (source) {
    case 'host':
      return '主机'
    case 'hub':
      return 'Hub 记录'
    case 'both':
      return '主机 + Hub'
    default:
      return source || '—'
  }
}

/** 这个会话最近一次被用的时间（主机报的最近使用与 Hub 最近一次用它跑，取较晚者）；都没有就是空串。 */
export function lastUsedAt(it: Pick<SdkSessionItemView, 'last_modified' | 'hub_used_at'>): string {
  const a = it.last_modified ? Date.parse(it.last_modified) : Number.NaN
  const b = it.hub_used_at ? Date.parse(it.hub_used_at) : Number.NaN
  if (Number.isFinite(a) && Number.isFinite(b)) return b > a ? (it.hub_used_at ?? '') : (it.last_modified ?? '')
  if (Number.isFinite(a)) return it.last_modified ?? ''
  if (Number.isFinite(b)) return it.hub_used_at ?? ''
  return ''
}

/** 「最近使用」那一列的字：几分钟前；没有时间就是「—」。 */
export function lastUsedText(it: Pick<SdkSessionItemView, 'last_modified' | 'hub_used_at'>, nowMs: number = Date.now()): string {
  const at = lastUsedAt(it)
  return at ? relativeTime(at, nowMs) : '—'
}

function absTime(iso: string | undefined): string {
  if (!iso) return ''
  const t = Date.parse(iso)
  return Number.isFinite(t) ? new Date(t).toLocaleString('zh-CN', { hour12: false }) : ''
}

/** 「最近使用」的悬停说明：主机报的时间、Hub 用它跑过的时间、创建时间，各写各的。 */
export function lastUsedTitle(it: Pick<SdkSessionItemView, 'last_modified' | 'hub_used_at' | 'created_at'>): string {
  const parts: string[] = []
  const host = absTime(it.last_modified)
  const hub = absTime(it.hub_used_at)
  const created = absTime(it.created_at)
  if (host) parts.push(`主机上最近使用：${host}`)
  if (hub) parts.push(`Hub 最近一次用它运行：${hub}`)
  if (created) parts.push(`创建于：${created}`)
  return parts.join('\n')
}

/** 会话的显示名：主机给的名字，没有就是「未命名」（编号另外显示）。 */
export function sessionName(it: Pick<SdkSessionItemView, 'name'>): string {
  return it.name?.trim() || '（未命名）'
}

// ---------- 页脚 ----------

/** 表上方的提示：主机上的会话比列出来的多时，说清「找不到」为什么不下结论。 */
export function truncatedNote(v: Pick<SdkSessionsView, 'truncated'> | null | undefined): string {
  return v?.truncated ? '主机上的会话比这里列出的多（一次只列最近的一部分）：Hub 记着却没列出来的，可能就在没列出来的那部分里，所以不标「主机上找不到」。' : ''
}

/** 页脚：取得时间；回的是缓存、手动刷新被节流时各说一句。 */
export function sessionsFooter(v: SdkSessionsView | null | undefined, nowMs: number = Date.now()): string[] {
  if (!v) return []
  const out: string[] = []
  if (v.checked_at) out.push(`主机列表取得于 ${relativeTime(v.checked_at, nowMs)}`)
  if (v.throttled) out.push('刚刚才查过（同一目录 10 秒内只查一次），显示的是上一次的结果')
  else if (v.cached) out.push('这是缓存的结果（一分钟内再看不会重复在主机上查）')
  return out
}
