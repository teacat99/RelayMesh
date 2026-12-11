// 追加指令收件箱的纯逻辑（D-210）：每条追加的状态说明、智能体活动的描述、开关的文案。
// 与组件分开放，方便单元测试；不依赖 Vue。
import type { InboxConfigView, InboxState, InboxVia, QueuedFeedback } from '../api/types'

export type InboxStage = 'queued' | 'delivered' | 'acked' | 'expired'

export interface InboxStatusView {
  stage: InboxStage
  /** 勾的个数：1 = 已排队，2 = Agent 已读取，3 = Agent 已确认；0 = 已过期（没有被读到）。 */
  ticks: 0 | 1 | 2 | 3
  label: string
  /** 对话气泡标题行右侧的短徽标，与「您的确认回复」气泡的「待 AI 提取 / AI 已接收」同一套说法。 */
  badge: string
  /** 补充说明（经哪条路径、提醒了几次、什么时候）。 */
  detail: string
  tone: 'pending' | 'read' | 'done' | 'muted'
  /** 还能撤回吗：已排队与已读取未确认的可以。 */
  canRetract: boolean
  retractLabel: string
  retractTitle: string
  /** 还没被智能体读到、距过期不到 24 小时时的黄色提示（Q257 c）；其余情况是空串。 */
  expireHint: string
  /** 已过期、而且智能体始终没读到的追加：可以「重新排队」（复制成一条新的追加，保留期重新计）。 */
  canRequeue: boolean
  requeueLabel: string
  requeueTitle: string
}

/** 距过期不到这么久（24 小时），还没被智能体读到的追加就亮黄色提示。 */
export const EXPIRE_WARN_MS = 24 * 3600 * 1000

/**
 * 小时数向上取整时不计的零头（1 分钟）：卡片用 30 秒一跳的慢速时钟，浏览器与服务器的时钟也会差一点；
 * 不放宽的话，6 小时保留期下刚发出的追加会在第一分钟里显示成「7 小时」（浏览器端到端抓到过）。
 */
export const EXPIRE_ROUND_GRACE_MS = 60 * 1000

/**
 * 「快过期」提示（Q257 c）：只给还没被智能体读到的追加用；没有 expires_at（永不过期、已读、已确认……）、还早于 24 小时、时间解析不了都是空串。
 * 小时数向上取整（刚创建的 6 小时保留期显示「6 小时」而不是「5 小时」；代价是最多比真实时间多说不到 1 小时），
 * 多出不到 1 分钟的零头不算（EXPIRE_ROUND_GRACE_MS）；不到 1 小时改说分钟，已经过点（清理还没来得及标记）说「马上就会过期」。
 */
export function expireHint(item: Pick<QueuedFeedback, 'expires_at'>, nowMs: number = Date.now()): string {
  if (!item.expires_at) return ''
  const t = Date.parse(item.expires_at)
  if (!Number.isFinite(t)) return ''
  const left = t - nowMs
  if (left > EXPIRE_WARN_MS) return ''
  const lead = '还没被智能体读到，'
  if (left <= 0) return `${lead}马上就会过期`
  const min = Math.ceil(left / 60000)
  if (min < 60) return `${lead}将在 ${min} 分钟后过期`
  return `${lead}将在 ${Math.max(1, Math.ceil((left - EXPIRE_ROUND_GRACE_MS) / 3600000))} 小时后过期`
}

/** 这条追加是用户自己的追加（旧行里 kind 为空也算）：确认项答复、群聊提醒、分支消息不走重新排队。 */
function isPlainAppend(item: Pick<QueuedFeedback, 'kind'>): boolean {
  return !item.kind || item.kind === 'append'
}

/** 服务端会直接给出 state；旧服务端没有这个字段时，按 status 与时间戳推导。 */
export function stateOf(item: Pick<QueuedFeedback, 'state' | 'status' | 'delivered_at'>): InboxState {
  if (item.state) return item.state
  switch (item.status) {
    case 'consumed':
      return 'acked'
    case 'expired':
      return 'expired'
    case 'revoked':
      return item.delivered_at ? 'retracted' : 'revoked'
    default:
      return item.delivered_at ? 'delivered' : 'queued'
  }
}

/** 相对时间：刚刚 / N 秒前 / N 分钟前 / N 小时前 / N 天前；解析不了返回空串。 */
export function ago(iso: string | null | undefined, nowMs: number = Date.now()): string {
  if (!iso) return ''
  const t = Date.parse(iso)
  if (!Number.isFinite(t)) return ''
  const sec = Math.max(0, Math.round((nowMs - t) / 1000))
  if (sec < 5) return '刚刚'
  if (sec < 60) return `${sec} 秒前`
  const min = Math.floor(sec / 60)
  if (min < 60) return `${min} 分钟前`
  const hour = Math.floor(min / 60)
  if (hour < 48) return `${hour} 小时前`
  return `${Math.floor(hour / 24)} 天前`
}

export function viaLabel(via: InboxVia | '' | undefined): string {
  switch (via) {
    case 'hook':
      return '经编辑器 hook 的提醒读取'
    case 'receipt':
      return '经回执末尾的 inbox: 提示行读取'
    case 'tool':
      return '主动调用收件箱读取'
    case 'feedback':
      return '发起交互时随秒回带走'
    default:
      return '已读取'
  }
}

/** 已排队时的提醒情况：hook 提醒了几次、回执提示行有没有出现过。 */
export function reminderNote(item: Pick<QueuedFeedback, 'notified_count' | 'receipt_hint_at'>, nowMs: number = Date.now()): string {
  const parts: string[] = []
  const n = item.notified_count || 0
  if (n > 0) parts.push(`hook 已提醒 ${n} 次`)
  if (item.receipt_hint_at) parts.push(`回执提示行已出现过（${ago(item.receipt_hint_at, nowMs)}）`)
  return parts.join('，')
}

/** 一条追加此刻的状态说明。 */
export function inboxStatus(item: QueuedFeedback, nowMs: number = Date.now()): InboxStatusView {
  const state = stateOf(item)
  if (state === 'acked') {
    const read = item.delivered_via ? viaLabel(item.delivered_via) : '已读取'
    return {
      stage: 'acked',
      ticks: 3,
      label: 'Agent 已确认',
      badge: 'AI 已接收',
      detail: `${read}${item.acked_at ? ` · ${ago(item.acked_at, nowMs)}确认` : ''}`,
      tone: 'done',
      canRetract: false,
      retractLabel: '',
      retractTitle: '',
      ...NO_EXPIRY_VIEW,
    }
  }
  if (state === 'expired') {
    // 智能体读到过的（只是没确认就过期了）不需要再排一次队；已经重新排过的不能再排；只有始终没被读到的用户追加才给「重新排队」
    const canRequeue = !item.delivered_at && !item.requeued_at && isPlainAppend(item)
    const requeuedNote = item.requeued_at ? `；已重新排队（${ago(item.requeued_at, nowMs)}），新的追加在下面` : ''
    // 读到过但没确认就过期的（过期只看创建时间）不能说成「没读到」
    const base = item.delivered_at
      ? 'Agent 读到过这条，但在保留期内一直没有确认，它不会再被送达'
      : 'Agent 在保留期内一直没有读到这条，它不会再被送达'
    return {
      stage: 'expired',
      ticks: 0,
      label: '已过期',
      badge: '已过期',
      detail: canRequeue ? `${base}；需要的话点「重新排队」再发一次` : `${base}${requeuedNote}`,
      tone: 'muted',
      canRetract: false,
      retractLabel: '',
      retractTitle: '',
      expireHint: '',
      canRequeue,
      requeueLabel: '重新排队',
      requeueTitle: '把这条原样再发一次：生成一条新的追加（保留期重新计算），这条过期的记录保持不变',
    }
  }
  if (state === 'delivered') {
    return {
      stage: 'delivered',
      ticks: 2,
      label: 'Agent 已读取',
      badge: 'AI 已读取',
      detail: `${viaLabel(item.delivered_via)}${item.delivered_at ? ` · ${ago(item.delivered_at, nowMs)}` : ''}，等待确认`,
      tone: 'read',
      canRetract: true,
      retractLabel: '撤回并通知 Agent',
      retractTitle: 'Agent 已经读过这条：撤回后内容回到输入框，并在它下次读取收件箱时告诉它忽略这条',
      ...NO_EXPIRY_VIEW,
    }
  }
  const note = reminderNote(item, nowMs)
  // 被 hook 或回执提示行提醒过：Agent 已经知道有这条（提示行里带着开头的预览），撤回时服务端也会告知它忽略（#199）
  const noticed = (item.notified_count || 0) > 0 || !!item.receipt_hint_at
  return {
    stage: 'queued',
    ticks: 1,
    label: '已排队',
    badge: '待 AI 提取',
    detail: note || '等待 Agent 下次调用 RelayMesh',
    tone: 'pending',
    canRetract: true,
    retractLabel: noticed ? '撤回并通知 Agent' : '撤回指令',
    retractTitle: noticed
      ? 'Agent 已经被提醒过有这条追加（还没读到全文）：撤回后内容回到输入框，并在它下次读取收件箱或被 hook 提醒时告诉它忽略这条'
      : '撤回该追加指令并带回输入框重新编辑',
    expireHint: expireHint(item, nowMs),
    canRequeue: false,
    requeueLabel: '',
    requeueTitle: '',
  }
}

/** 没有「快过期 / 重新排队」这回事的状态（已确认、已读取）统一用的字段。 */
const NO_EXPIRY_VIEW = { expireHint: '', canRequeue: false, requeueLabel: '', requeueTitle: '' } as const

export interface AgentActivityView {
  text: string
  /** active：一分钟内；recent：十分钟内；idle：更久；unknown：本次服务启动以来没有记录。 */
  level: 'active' | 'recent' | 'idle' | 'unknown'
}

/** 「Agent 最近一次与 RelayMesh 交互」。服务端只在内存里记，重启后清空。 */
export function agentActivity(iso: string | null | undefined, nowMs: number = Date.now()): AgentActivityView {
  if (!iso || !Number.isFinite(Date.parse(iso))) {
    return { text: '暂无记录（服务启动以来 Agent 还没有调用过）', level: 'unknown' }
  }
  const sec = Math.max(0, Math.round((nowMs - Date.parse(iso)) / 1000))
  const level: AgentActivityView['level'] = sec < 60 ? 'active' : sec < 600 ? 'recent' : 'idle'
  return { text: ago(iso, nowMs) || '刚刚', level }
}

export interface HookStatusView {
  /**
   * active / recent / idle：hook 来问过（一分钟内 / 十分钟内 / 更久）；
   * none：hook 层开着却从没来过（多半是没装）；muted：来过，但服务端已把 hook 层关了；hidden：不用显示。
   */
  level: 'active' | 'recent' | 'idle' | 'none' | 'muted' | 'hidden'
  text: string
  /** 要不要提供「怎么装」的入口。 */
  showInstall: boolean
}

/** 「编辑器 hook 最近一次来问收件箱」：让用户一眼看出 hook 有没有装好、在不在跑。 */
export function hookStatus(
  iso: string | null | undefined,
  cfg: InboxConfigView | null | undefined,
  nowMs: number = Date.now(),
): HookStatusView {
  if (!cfg) return { level: 'hidden', text: '', showInstall: false }
  const seen = !!iso && Number.isFinite(Date.parse(iso))
  const hooksOn = cfg.effective.enabled && cfg.effective.hooks
  if (!hooksOn) {
    if (!seen) return { level: 'hidden', text: '', showInstall: false }
    return { level: 'muted', text: `编辑器 hook 最近一次查询：${ago(iso, nowMs) || '刚刚'}（hook 提醒已关闭，不会再提醒）`, showInstall: false }
  }
  if (!seen) {
    return { level: 'none', text: '编辑器 hook：还没收到过查询（项目里没装，或装了但 Agent 还没用过工具）', showInstall: true }
  }
  const sec = Math.max(0, Math.round((nowMs - Date.parse(iso as string)) / 1000))
  const level: HookStatusView['level'] = sec < 60 ? 'active' : sec < 600 ? 'recent' : 'idle'
  return { level, text: `编辑器 hook 最近一次查询：${ago(iso, nowMs) || '刚刚'}`, showInstall: false }
}

/** POSIX shell 的单引号转义：值里的单引号写成 '\''。 */
export function shQuote(s: string): string {
  return `'${s.replace(/'/g, `'\\''`)}'`
}

export interface HookInstallCommands {
  /** 推荐：Go 二进制一键安装（Hub 自带 agent-dist 时可用）。 */
  primary: string
  /** Windows PowerShell（折叠展示）。 */
  windows?: string
  /** 无 agent-dist 时从 GitHub Release 安装（占位，由界面拼接 release 页说明）。 */
  github?: string
  /**
   * Grok 主机（#411）：这台机器上的 agent 已经是 Grok 时，Cursor 格式的 hook 不会被执行，要再装一份 Grok 的 hook 文件。
   * 用户级、一台机器一次，对这台机器上的所有项目生效，所以与工作流无关；项目里仍要先有 primary 写下的项目配置（.cursor/relaymesh.json）。
   */
  grok?: string
}

/** 在项目根目录执行的安装命令（Go 二进制 relaymesh-hook；Python 版已移除）。 */
export function hookInstallCommands(origin: string, workflowId: string): HookInstallCommands {
  const base = origin.replace(/\/+$/, '')
  const installSh = `curl -fsSL ${shQuote(base + '/hooks/cursor/install.sh')} | RELAYMESH_HOOK_INSTALL_BASE=${shQuote(base)} sh -s --`
  const primary = `${installSh} --workflow ${shQuote(workflowId)}`
  const windows = `$env:RELAYMESH_HOOK_INSTALL_BASE='${base.replace(/'/g, "''")}'; irm '${base}/hooks/cursor/install.ps1' | iex; relaymesh-hook install --workflow '${workflowId.replace(/'/g, "''")}'`
  return {
    primary,
    windows,
    github: `见 GitHub Release 资产 relaymesh-hook-<平台>，下载后执行 relaymesh-hook install --workflow ${shQuote(workflowId)}`,
    grok: `${installSh} --grok`,
  }
}

/** 只要一条命令时用：返回 primary（Go 二进制一键安装）。 */
export function hookInstallCommand(origin: string, workflowId: string): string {
  return hookInstallCommands(origin, workflowId).primary
}

export interface InboxLayersView {
  mode: 'on' | 'partial' | 'off' | 'env-off'
  text: string
}

/** 当前生效的提醒方式，一句话。 */
export function layersSummary(cfg: InboxConfigView | null | undefined): InboxLayersView {
  if (!cfg) return { mode: 'on', text: '' }
  if (cfg.env_off) {
    return { mode: 'env-off', text: '服务端环境变量 RELAYMESH_INBOX=off 已强制关闭收件箱提醒：追加只会在 Agent 下次发起交互时带走' }
  }
  const e = cfg.effective
  if (!e.enabled) {
    return { mode: 'off', text: '收件箱提醒已关闭：追加只会在 Agent 下次发起交互时带走' }
  }
  const on: string[] = []
  if (e.receipt_hint) on.push('回执提示行')
  if (e.hooks) on.push('编辑器 hook')
  if (e.prompt_clause) on.push('提示词条款')
  if (on.length === 0) {
    return { mode: 'off', text: '三种提醒方式都已关闭：追加只会在 Agent 下次发起交互时带走（它仍可主动读取收件箱）' }
  }
  return { mode: on.length === 3 ? 'on' : 'partial', text: `提醒方式：${on.join(' · ')}` }
}

/** Agent 工作期间会不会被主动提醒（提示行或 hook 至少开着一个）。 */
export function remindsAgent(cfg: InboxConfigView | null | undefined): boolean {
  return !!cfg && cfg.effective.enabled && (cfg.effective.receipt_hint || cfg.effective.hooks)
}

/** 提交追加之后的提示语。 */
export function appendedToast(cfg: InboxConfigView | null | undefined): string {
  if (remindsAgent(cfg)) {
    return '已追加：Agent 下次调用 RelayMesh 时会收到提示，也会在发起交互时一并带走'
  }
  return '已暂存追加指令，将在 AI 下次发起交互时秒回'
}

/** 输入框「当前无交互」时，提交按钮旁的说明。 */
export function appendDescription(cfg: InboxConfigView | null | undefined): string {
  if (remindsAgent(cfg)) {
    return '当前无交互：指令进入 Agent 的收件箱，它下次调用 RelayMesh 时会收到提示，或在下次发起交互时秒回'
  }
  return '当前无交互，暂存用户指令并在 AI 下次发起交互时秒回'
}

/** 输入框「当前无交互」时的占位文字。 */
export function appendPlaceholder(cfg: InboxConfigView | null | undefined): string {
  if (remindsAgent(cfg)) {
    return '追加补充指令...（当前无交互，发送后进入 Agent 的收件箱：它下次调用 RelayMesh 时会收到提示，或在下次发起交互时直接秒回）'
  }
  return '追加补充指令...（当前无交互，发送后将在 AI 下次发起交互时直接秒回）'
}

/** 撤回之后的提示语。notified：Agent 会被告知忽略这条（读过全文，或被提醒过；服务端的 agent_notified，旧服务端用 delivered）。 */
export function retractedToast(notified: boolean | undefined): string {
  return notified
    ? '已撤回，内容已还原至输入框；Agent 读取收件箱时会被告知忽略这条'
    : '已撤回暂存指令，内容已还原至输入框'
}

/** 保留期下拉里的常用档位（小时）；0 = 永不过期。不在其中的值显示成「自定义」。 */
export const RETENTION_PRESETS: ReadonlyArray<{ hours: number; label: string }> = [
  { hours: 1, label: '1 小时' },
  { hours: 6, label: '6 小时' },
  { hours: 24, label: '1 天' },
  { hours: 72, label: '3 天' },
  { hours: 168, label: '7 天（默认）' },
  { hours: 336, label: '14 天' },
  { hours: 720, label: '30 天' },
  { hours: 2160, label: '90 天' },
  { hours: 0, label: '永不过期' },
]

/** 保留期的口语写法：0 = 永不过期；整天数说「N 天」，整小时说「N 小时」。 */
export function retentionLabel(hours: number): string {
  if (hours === 0) return '永不过期'
  if (hours % 24 === 0) return `${hours / 24} 天`
  return `${hours} 小时`
}

/** 保留期输入值能不能存：0（永不过期）或 1 ~ max 小时的整数（max 默认 2160 = 90 天）。 */
export function validRetentionHours(hours: unknown, max: number = 2160): hours is number {
  return typeof hours === 'number' && Number.isInteger(hours) && (hours === 0 || (hours >= 1 && hours <= max))
}

/** 「重新排队」成功之后的提示语（Q257 c）。 */
export function requeuedToast(): string {
  return '已重新排队：生成了一条新的追加，保留期从现在重新计算；这条过期的记录保持不变'
}

/** 还有没有「需要继续观察」的条目（已确认、已过期的不会再变；没有活跃条目时可以放慢轮询）。 */
export function hasLiveItems(items: ReadonlyArray<QueuedFeedback>): boolean {
  return items.some(i => {
    const s = stateOf(i)
    return s !== 'acked' && s !== 'expired'
  })
}

export interface InboxChipView {
  /** 指示灯：active / recent / idle 为 hook 来问过（一分钟 / 十分钟 / 更久）；none 为从没来过；muted 为已被关闭；off 为提醒整体关闭或不适用。 */
  level: 'active' | 'recent' | 'idle' | 'none' | 'muted' | 'off'
  /** 按钮上的短文字：「hook 刚刚」「hook 未装」「收件箱」「提醒已关」。 */
  text: string
  /** 排队中（还没被 Agent 读到）的条数。 */
  queued: number
  /** 已被读取、等待确认的条数。 */
  delivered: number
  /** 悬停提示：把关键状态说成一句话。 */
  title: string
}

/**
 * 工具栏「收件箱状态块」的摘要。配置还没取到时返回 null（不显示）。
 * 完整信息（Agent 最近活动、提醒方式、hook 状态与安装命令）放在点开后的浮层里，这里只给一眼能看懂的结论。
 */
export function inboxChipView(args: {
  cfg: InboxConfigView | null | undefined
  hookSeenAt: string | null | undefined
  activityAt: string | null | undefined
  items: ReadonlyArray<Pick<QueuedFeedback, 'state' | 'status' | 'delivered_at'>>
  nowMs?: number
}): InboxChipView | null {
  const { cfg, hookSeenAt, activityAt, items } = args
  if (!cfg) return null
  const nowMs = args.nowMs ?? Date.now()
  let queued = 0
  let delivered = 0
  for (const it of items) {
    const s = stateOf(it)
    if (s === 'queued') queued++
    else if (s === 'delivered') delivered++
  }
  const layers = layersSummary(cfg)
  const hook = hookStatus(hookSeenAt, cfg, nowMs)
  const activity = agentActivity(activityAt, nowMs)

  let level: InboxChipView['level']
  let text: string
  if (layers.mode === 'off' || layers.mode === 'env-off') {
    level = 'off'
    text = '提醒已关'
  } else if (hook.level === 'active' || hook.level === 'recent' || hook.level === 'idle') {
    level = hook.level
    text = `hook ${ago(hookSeenAt, nowMs) || '刚刚'}`
  } else if (hook.level === 'none') {
    level = 'none'
    text = 'hook 未装'
  } else {
    // hook 层关了（来过的显示已静音，没来过的不提 hook）：提醒走别的层，状态块只当收件箱入口
    level = hook.level === 'muted' ? 'muted' : 'off'
    text = '收件箱'
  }

  const lines = [
    activity.level === 'unknown' ? 'Agent：暂无交互记录' : `Agent 最近一次与 RelayMesh 交互：${activity.text}`,
    layers.text,
    hook.text,
  ].filter(Boolean)
  if (queued || delivered) lines.push(`排队中 ${queued} 条，已读取待确认 ${delivered} 条`)
  return { level, text, queued, delivered, title: lines.join('\n') }
}

/**
 * 收件箱段上的时间是不是「会随时间自己变」的那种：hook 来问过（active / recent / idle）时显示距今多久，
 * 这种文字每隔几秒就换一次，要给它固定最小宽度，后面的芯片才不会被一次次推着走（#197）。
 */
export function inboxChipTextIsTimed(level: InboxChipView['level']): boolean {
  return level === 'active' || level === 'recent' || level === 'idle'
}

/** 浮层里「活动 / hook 状态」那几行前面的小圆点颜色：一分钟内绿色脉动、十分钟内琥珀色、没来过偏红，其余灰。 */
export function inboxDotClass(level: string): string {
  if (level === 'active') return 'bg-emerald-500 animate-pulse'
  if (level === 'recent') return 'bg-amber-500'
  if (level === 'none') return 'bg-destructive/70'
  return 'bg-muted-foreground/50'
}

/**
 * 状态条里收件箱图标的颜色（#375：承接原来那颗小圆点的语义，不再单独画圆点）：
 * 一分钟内正常（绿）/ 十分钟内偏旧（琥珀）/ 更久（灰）/ 没装（偏红）/ 已静音或提醒已关（淡灰）。
 */
export function inboxIconClass(level: InboxChipView['level']): string {
  switch (level) {
    case 'active':
      return 'text-emerald-500'
    case 'recent':
      return 'text-amber-500'
    case 'none':
      return 'text-destructive/80'
    case 'idle':
      return 'text-muted-foreground'
    default:
      return 'text-muted-foreground/50'
  }
}

/** 紧凑时间最多占几个字符：`n` 最多两位 + 一个单位字母（99d、59m、23h、59s）。 */
export const COMPACT_AGE_MAX_CHARS = 3

/**
 * 给「随时间变」的收件箱段时间预留的最小宽度（单位 ch：等宽字体里一个字符的宽度，状态条是 font-mono，所以 3ch 恰好装下最宽的 `99d`）。
 * 模板里写的是字面量类名 `min-w-[3ch]`（Tailwind 只认源码里完整出现的类名），由单测保证它与这个常量一致。
 */
export const INBOX_SEGMENT_TIME_MIN_CH = COMPACT_AGE_MAX_CHARS

/** 紧凑时间的天数封顶：再久也写 99d（两位数，宽度不再变）。 */
export const COMPACT_AGE_MAX_DAYS = 99

/**
 * 距今多久的紧凑写法（#375，Q322 a）：`n` + 单位，`n` 最多两位（封顶 99），单位只有 s / m / h / d；**不补零**。
 * <60 秒 → `Ns`（不足 1 秒写 `0s`）；<60 分 → `Nm`；<24 小时 → `Nh`；之后 `Nd`，最大 `99d`。
 * 例：`0s` `3s` `42s` `59s` `1m` `5m` `59m` `1h` `3h` `23h` `1d` `2d` `99d`。向下取整（59.9 秒仍是 `59s`，60 秒才进位成 `1m`）。
 * 空 / 无法解析的时间返回空串，由调用方决定写 `--` 还是不写；未来的时间（时钟略有偏差）当作刚刚，不会出现负数。
 */
export function compactAge(iso: string | null | undefined, nowMs: number = Date.now()): string {
  if (!iso) return ''
  const t = Date.parse(iso)
  if (!Number.isFinite(t)) return ''
  const sec = Math.max(0, Math.floor((nowMs - t) / 1000))
  if (sec < 60) return `${sec}s`
  const min = Math.floor(sec / 60)
  if (min < 60) return `${min}m`
  const hour = Math.floor(min / 60)
  if (hour < 24) return `${hour}h`
  return `${Math.min(COMPACT_AGE_MAX_DAYS, Math.floor(hour / 24))}d`
}

export interface InboxSegmentView {
  /** 图标颜色与提示的依据，与 InboxChipView.level 同一套（active / recent / idle 为 hook 来问过；none 为从没来过；muted / off 为已关）。 */
  level: InboxChipView['level']
  /**
   * 图标右边的短文字：hook 来问过 = 距今多久（紧凑写法）；hook 层开着却从没来过 = `--`（没装，或装了但还没被用过）；
   * 提醒已关 / hook 已静音时不写时间（它们不是「活着」的信号），返回空串。
   */
  time: string
  /** 排队中（还没被 Agent 读到）的条数：图标右上角的角标，> 0 才出现。 */
  queued: number
  /** 已读取、等待确认的条数：只在浮层里展示（#375：「待确认」不再占状态条），悬停提示里有。 */
  delivered: number
  /** 读屏与悬停用的完整说明：hook 状态 + 提醒方式 + 排队与待确认条数。 */
  title: string
  /** 读屏用的一句话：「收件箱 hook 3 分钟前 待提取 2」之类，短、不带换行。 */
  label: string
}

/**
 * 状态条里「收件箱段」（图标 + 紧凑时间 + 待提取角标）的摘要（#375）：并入原来独立的 hook 条。
 * 级别、条数、悬停说明都沿用 `inboxChipView`（同一数据源）；配置还没取到时返回 null（整段不出现）。
 */
export function inboxSegmentView(args: Parameters<typeof inboxChipView>[0]): InboxSegmentView | null {
  const base = inboxChipView(args)
  if (!base) return null
  const nowMs = args.nowMs ?? Date.now()
  let time = ''
  if (inboxChipTextIsTimed(base.level)) time = compactAge(args.hookSeenAt, nowMs) || '0s'
  else if (base.level === 'none') time = '--'
  const label = [`收件箱 ${base.text}`, base.queued > 0 ? `待提取 ${base.queued}` : ''].filter(Boolean).join(' ')
  return { level: base.level, time, queued: base.queued, delivered: base.delivered, title: base.title, label }
}
