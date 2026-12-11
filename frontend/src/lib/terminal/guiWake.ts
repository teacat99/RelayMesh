// 会话页「运行」面板里「GUI 唤醒」页的纯逻辑（#300，#326 加入新开会话，#383 并入运行面板；便于单元测试）：目标草稿与校验、
// 整份配置的读-改-写（只改这一条）、发送前的核对与按钮闸门、结果与失败的解读、窗口快照的摘要、主机候选。
//
// 这一页背后是 #295 的接管式唤醒：把唤醒词输进装着 Cursor 的那台主机上 Cursor「Agents」窗口里的某个会话。
// 动作有两个：续聊（resume）与新开会话（new，#326：在仓库分组下新建一个会话，初始提示词带工作流编号）。
// 点一下「发送一次」就是一次；没有自动 / 定时 / 批量，也没有 MCP 工具。新开会话在发送之前还要先过「新建会话就绪度」（全部就绪才放行）。
// 这里的所有判断只服务于「让人看懂、别点错」；真正的闸门（总闸、暂停、主机授权、速率、冷却、对话守卫）都在服务端，
// 服务端在预览与发送时用同一份检查，界面只是把它们摆出来，不替它们放行。

import type {
  GuiProbeSnapshot,
  GuiProc,
  GuiReadyItem,
  GuiTextMode,
  GuiWakeAction,
  GuiWakeConfig,
  GuiWakeIssue,
  GuiWakePreview,
  GuiWakeResult,
  GuiWakeTarget,
  HostView,
} from '@/api/terminal'
import { hostTitle, shortCode } from './format'

// ---------- 目标草稿 ----------

/** 「目标设置」的编辑状态。 */
export interface TargetDraft {
  /** 装着 Cursor 的那台主机的机器码。 */
  host: string
  /** Cursor 侧栏里的仓库分组（repo:github.com/owner/name）；续聊可以留空，新开会话必填。 */
  repo: string
  textMode: GuiTextMode
}

export function blankTargetDraft(): TargetDraft {
  return { host: '', repo: '', textMode: 'template' }
}

function normMode(m: string | undefined): GuiTextMode {
  return (m ?? '').trim().toLowerCase() === 'plain' ? 'plain' : 'template'
}

/** 从已保存的目标（专属或默认）得到草稿；没有目标得到空白草稿。 */
export function draftFromTarget(t: { host?: string; repo?: string; text_mode?: string } | null | undefined): TargetDraft {
  if (!t) return blankTargetDraft()
  return { host: (t.host ?? '').trim(), repo: (t.repo ?? '').trim(), textMode: normMode(t.text_mode) }
}

export function sameDraft(a: TargetDraft, b: TargetDraft): boolean {
  return a.host.trim() === b.host.trim() && a.repo.trim() === b.repo.trim() && a.textMode === b.textMode
}

/** 这个会话的专属目标（工作流编号完全相同）。 */
export function ownTarget(cfg: GuiWakeConfig | null | undefined, workflowId: string): GuiWakeTarget | undefined {
  const wf = workflowId.trim()
  if (!wf) return undefined
  return (cfg?.targets ?? []).find(t => t.workflow_id === wf)
}

/**
 * 「目标设置」打开时编辑框的初始值，同时也是判断「有没有未保存的修改」的基线：专属目标 → 默认目标 → 空白。
 * 与服务端的解析顺序一致（先专属、再默认），所以基线就是「现在已保存的配置会让这个会话用的那个目标」。
 */
export function savedDraft(cfg: GuiWakeConfig | null | undefined, workflowId: string): TargetDraft {
  const own = ownTarget(cfg, workflowId)
  if (own) return draftFromTarget(own)
  return draftFromTarget(cfg?.default)
}

export interface DraftErrors {
  host?: string
  repo?: string
}

const REPO_MAX_BYTES = 200
// 空白、控制字符、格式字符（零宽、双向控制符）：与服务端 termproto.GuiRepoProblem 同一口径
const REPO_BAD_CHAR = /[\s\u0000-\u001f\u007f-\u009f\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2064\ufeff]/u

/** 仓库分组写法有没有问题（空串 = 没问题；留空本身合法，由调用方决定）。 */
export function repoProblem(repo: string): string {
  const r = repo.trim()
  if (!r.startsWith('repo:') || r.length === 'repo:'.length) return '要写成 repo:github.com/owner/name 这样（以 repo: 开头）'
  if (new TextEncoder().encode(r).length > REPO_MAX_BYTES) return `太长了（最多 ${REPO_MAX_BYTES} 字节）`
  if (REPO_BAD_CHAR.test(r)) return '里面不能有空格或控制字符'
  return ''
}

export function validateTargetDraft(d: TargetDraft): DraftErrors {
  const errors: DraftErrors = {}
  if (!d.host.trim()) errors.host = '请选一台装着 Cursor 的主机'
  const repo = d.repo.trim()
  if (repo) {
    const p = repoProblem(repo)
    if (p) errors.repo = p
  }
  return errors
}

export function hasDraftErrors(e: DraftErrors): boolean {
  return !!(e.host || e.repo)
}

// ---------- 整份配置的读-改-写 ----------
// 服务端的目标配置是整份读、整份写的（条目很少）。这里的每个改动都只动一条（这个会话的专属目标或默认目标），
// 其余原样带回；调用方负责在解锁之后、写之前重新读一遍当前配置再套用，避免盖掉别处刚做的修改。

export type Mutation = { ok: true; config: GuiWakeConfig } | { ok: false; reason: string }

/** 目标编号的写法：字母数字下划线连字符，最长 40（与启动预设编号同一口径）。 */
export const TARGET_ID_RE = /^[A-Za-z0-9_-]{1,40}$/

function randomTargetId(taken: ReadonlySet<string>): string {
  for (let i = 0; i < 20; i++) {
    const id = `t-${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`
    if (!taken.has(id)) return id
  }
  return `t-${Math.random().toString(36).slice(2, 14)}`
}

function cloneCfg(cfg: GuiWakeConfig | null | undefined): GuiWakeConfig {
  const out: GuiWakeConfig = { targets: (cfg?.targets ?? []).map(t => ({ ...t })) }
  if (cfg?.default) out.default = { ...cfg.default }
  return out
}

function entityFields(d: TargetDraft): { host: string; repo?: string; text_mode: GuiTextMode } {
  const repo = d.repo.trim()
  return { host: d.host.trim(), ...(repo ? { repo } : {}), text_mode: d.textMode }
}

/** 保存为这个会话的专属目标：已有就改（编号不变），没有就新增（满了就拒绝）。 */
export function upsertOwnTarget(
  cfg: GuiWakeConfig | null | undefined,
  workflowId: string,
  d: TargetDraft,
  maxTargets: number,
  makeId: (taken: ReadonlySet<string>) => string = randomTargetId,
): Mutation {
  const wf = workflowId.trim()
  if (!wf) return { ok: false, reason: '缺少会话的工作流编号' }
  const out = cloneCfg(cfg)
  const i = out.targets.findIndex(t => t.workflow_id === wf)
  if (i >= 0) {
    out.targets[i] = { id: out.targets[i]!.id, workflow_id: wf, ...entityFields(d) }
    return { ok: true, config: out }
  }
  if (maxTargets > 0 && out.targets.length >= maxTargets) {
    return { ok: false, reason: `专属目标已经有 ${out.targets.length} 条，到上限 ${maxTargets} 了：先到别的会话里删掉不用的，或者改用「设为默认目标」。` }
  }
  const id = makeId(new Set(out.targets.map(t => t.id)))
  out.targets.push({ id, workflow_id: wf, ...entityFields(d) })
  return { ok: true, config: out }
}

/** 删除这个会话的专属目标（之后它会回到默认目标，没有默认目标就没有目标）。 */
export function removeOwnTarget(cfg: GuiWakeConfig | null | undefined, workflowId: string): Mutation {
  const wf = workflowId.trim()
  const out = cloneCfg(cfg)
  const before = out.targets.length
  out.targets = out.targets.filter(t => t.workflow_id !== wf)
  if (out.targets.length === before) return { ok: false, reason: '这个会话现在没有专属目标（可能刚被别处删掉了）' }
  return { ok: true, config: out }
}

/** 设为默认目标（没有专属目标的会话都用它）。 */
export function setDefaultTarget(cfg: GuiWakeConfig | null | undefined, d: TargetDraft): Mutation {
  const out = cloneCfg(cfg)
  out.default = entityFields(d)
  return { ok: true, config: out }
}

/** 清除默认目标。 */
export function clearDefaultTarget(cfg: GuiWakeConfig | null | undefined): Mutation {
  const out = cloneCfg(cfg)
  if (!out.default) return { ok: false, reason: '现在没有默认目标（可能刚被别处清除了）' }
  delete out.default
  return { ok: true, config: out }
}

// ---------- 主机候选 ----------

export interface GuiHostChoice {
  code: string
  /** 下拉框里的文字：名字 + 系统 + 状态。 */
  label: string
  online: boolean
}

/**
 * 可选的主机：已启用、装了 Agent（SSH 接入的主机没有 Agent，没法操作窗口）的主机，在线的在前。
 * current 是正在用的主机码；它不在列表里（被停用 / 删除 / 列表还没读到）也要留在选项里，否则下拉框会悄悄显示成空白、让人误以为没配过。
 */
export function guiHostChoices(hosts: readonly HostView[] | null | undefined, current = ''): GuiHostChoice[] {
  const list = (hosts ?? []).filter(h => h.status === 'enabled' && (h.kind ?? 'agent') !== 'ssh')
  list.sort((a, b) => Number(b.online) - Number(a.online))
  const out: GuiHostChoice[] = list.map(h => {
    const os = (h.os ?? '').trim()
    return { code: h.machine_code, label: `${hostTitle(h)}${os ? ` · ${os}` : ''}${h.online ? '' : '（离线）'}`, online: h.online }
  })
  const cur = current.trim()
  if (cur && !out.some(c => c.code === cur)) out.push({ code: cur, label: `${shortCode(cur)}（不在可选的主机里：已停用、已删除或还没读到）`, online: false })
  return out
}

// ---------- 预览 ----------

const LAYER_LABEL: Record<string, string> = {
  session: '这个会话的「唤醒词」模板',
  global: '设置里的全局覆盖',
  builtin: '内置默认模板',
}

/** 文字取自哪一层模板（plain 模式没有层：只发一句「继续」）。 */
export function textLayerLabel(layer: string | undefined, mode: string | undefined): string {
  if ((mode ?? '').toLowerCase() === 'plain') return '只发一句「继续」（文字来源选了简短的「继续」）'
  return LAYER_LABEL[layer ?? ''] ?? ''
}

export function targetSourceLabel(source: string | undefined): string {
  if (!source) return ''
  return source === 'default' ? '默认目标' : '这个会话的专属目标'
}

/**
 * 预览里「不能发送」的一个原因，写成网页上的说法：服务端的 no_target 文案指向的是接口（PUT …），
 * 在网页里应当指向上面的目标设置。其余原因服务端已经写成人话，原样给。
 */
export function issueText(i: { code: string; message: string }): string {
  // #383 起目标设置是「运行」面板里 GUI 唤醒的另一个分段（不再是同一个长表单的上半截），所以说「到「目标设置」里」，不说「上面」。
  if (i.code === 'no_target') return '这个会话还没有 GUI 唤醒的目标：到「目标设置」里选一台装着 Cursor 的主机并保存（或者设一个默认目标）。'
  // 新开会话（#326）的两个前置条件，同样指向网页上的目标设置，而不是接口
  if (i.code === 'no_repo') return '新开会话要知道在哪个仓库分组下新建：到「目标设置」里填「仓库分组」（形如 repo:github.com/owner/name）并保存。'
  if (i.code === 'plain_new_unsupported') return '新会话的初始提示词必须带工作流编号才接得进 RelayMesh，不能只发一句「继续」：到「目标设置」的「高级」里把文字来源改成「唤醒词模板」并保存。'
  return i.message
}

/** 服务端预览里那条「唤醒词会作为一条用户消息出现在…真实对话里」：网页在预览原文下面单独写过一遍（带图标），提醒列表里不再重复。 */
const USER_MESSAGE_WARNING = /会作为一条用户消息/

/** 预览的提醒列表去掉与原文下面那句重复的「会作为一条用户消息」（G5：同一句话不出现两三遍）；其余提醒原样。 */
export function visibleWarnings(warnings: readonly string[] | null | undefined): string[] {
  return (warnings ?? []).filter(w => w && !USER_MESSAGE_WARNING.test(w))
}

// ---------- 动作：续聊 / 新开会话（#326） ----------

export interface GuiActionChoice {
  id: GuiWakeAction
  label: string
  /** 一句话：这个动作会做什么。 */
  hint: string
}

/** 「运行」页顶部的两个动作；默认总是续聊（新开会话要人明确切过去）。 */
export const GUI_ACTIONS: readonly GuiActionChoice[] = [
  { id: 'resume', label: '续聊', hint: '接着这个会话已有的对话，把唤醒词输进去。' },
  { id: 'new', label: '新开会话', hint: '在仓库分组下新建一个会话，把初始提示词当第一条消息；发送前要先过「新建会话就绪度」。' },
]

export function actionLabel(a: string | undefined): string {
  return a === 'new' ? '新开会话' : '续聊'
}

/** 预览里「会话编号」一行：续聊是接着哪个对话；新开会话没有旧的，发送之后由 Hub 记下新会话的编号。 */
export function convRowText(p: { conversation_id?: string } | null | undefined, a: GuiWakeAction): string {
  if (a === 'new') return '（新会话：发送之后由 Hub 记下它的编号，之后的续聊接着它）'
  return p?.conversation_id ? shortConv(p.conversation_id) : '（还没有：这个会话还没有对话编号）'
}

/** 确认勾选框旁边的文字：把「发送会发生什么」再说一遍。 */
export function consentText(a: GuiWakeAction): string {
  return a === 'new'
    ? '我已核对上面的主机、仓库分组与初始提示词，并且人在那台机器前（发送时会在那台机器上操作 Cursor 窗口，真的新建一个会话并产生模型用量）。'
    : '我已核对上面的会话、文字与主机，并且人在那台机器前（发送时会在那台机器上操作 Cursor 窗口）。'
}

/** 发送按钮上的字。 */
export function sendLabel(a: GuiWakeAction, submitting: boolean): string {
  if (submitting) return '发送中…（最多等 1 分钟）'
  return a === 'new' ? '新开会话并发送一次' : '发送一次（续聊）'
}

/** 会话编号的短写法：前 8 位 … 后 4 位。 */
export function shortConv(id: string | undefined): string {
  const s = (id ?? '').trim()
  return s.length > 16 ? `${s.slice(0, 8)}…${s.slice(-4)}` : s
}

/** 点「发送」之前最后一次核对用的指纹：主机、会话、仓库、文字——四样里任何一样变了都要让人重新看。 */
export interface PreviewFingerprint {
  host: string
  conv: string
  repo: string
  text: string
}

export function previewFingerprint(p: GuiWakePreview | null | undefined): PreviewFingerprint | null {
  if (!p) return null
  return { host: p.target?.host ?? '', conv: p.conversation_id ?? '', repo: p.target?.repo ?? '', text: p.text ?? '' }
}

/** 两次预览之间变了什么（给人看的名词）；没变返回空数组。before 缺失（还没有预览）按「没有可比的」处理，返回空。 */
export function previewChanges(before: PreviewFingerprint | null, after: PreviewFingerprint | null): string[] {
  if (!before) return []
  if (!after) return ['预览']
  const out: string[] = []
  if (before.host !== after.host) out.push('主机')
  if (before.conv !== after.conv) out.push('会话')
  if (before.repo !== after.repo) out.push('仓库分组')
  if (before.text !== after.text) out.push('唤醒词文字')
  return out
}

// ---------- 发送闸门与冷却 ----------

/** 任何一次尝试之后，本地先挡 1 分钟（服务端同一工作流同一动作两次尝试至少隔 60 秒）。 */
export const GUI_RECENT_MS = 60_000
/** 结果不确定（unknown）之后，本地挡 5 分钟（与服务端的冷却同一口径）：不确定意味着可能已经发出，更不能重试。 */
export const GUI_UNKNOWN_COOLDOWN_MS = 5 * 60_000

export function cooldownUntilAfter(outcome: string, now: number): number {
  return now + (outcome === 'unknown' ? GUI_UNKNOWN_COOLDOWN_MS : GUI_RECENT_MS)
}

const LOCK_KEY_PREFIX = 'rm_gui_wake_lock:'

/**
 * 本地冷却记在这个浏览器标签页的 sessionStorage 里（按工作流分开）：刷新页面、关了面板再开，「刚发过 / 结果不确定」的提醒还在。
 * 它只是多一道提醒，真正的冷却在服务端（来自终端审计，Hub 重启也不清零）。没有存储（隐私模式）就当没有。
 */
export function loadLock(storage: Pick<Storage, 'getItem'> | null, workflowId: string): number {
  try {
    const n = Number(storage?.getItem(LOCK_KEY_PREFIX + workflowId))
    return Number.isFinite(n) && n > 0 ? n : 0
  } catch {
    return 0
  }
}

export function saveLock(storage: Pick<Storage, 'setItem'> | null, workflowId: string, until: number): void {
  try {
    storage?.setItem(LOCK_KEY_PREFIX + workflowId, String(until))
  } catch {
    /* 存不了就算了：服务端的冷却照常生效 */
  }
}

/** 本地冷却用的存储（本标签页的 sessionStorage）；没有（隐私模式 / 被禁用 / 非浏览器环境）就是 null，当作没有冷却记录。 */
export function lockStorage(): Storage | null {
  try {
    return typeof sessionStorage === 'undefined' ? null : sessionStorage
  } catch {
    return null
  }
}

/** 剩余时间的写法：「4 分 12 秒」「35 秒」。 */
export function remainingText(ms: number): string {
  const total = Math.max(0, Math.ceil(ms / 1000))
  const m = Math.floor(total / 60)
  const s = total % 60
  if (m <= 0) return `${s} 秒`
  return s === 0 ? `${m} 分钟` : `${m} 分 ${s} 秒`
}

export interface SendGateInput {
  preview: GuiWakePreview | null
  /** 预览正在（重新）读取。 */
  loading: boolean
  submitting: boolean
  /** 目标设置里有没有保存的修改：预览反映的是已保存的配置，没保存就发等于「看的是 A、发到 B」。 */
  dirty: boolean
  /** 「我已核对会话、文字与主机，并且人在那台机器前」是否勾上。 */
  consent: boolean
  /** 本地冷却到什么时候（毫秒时间戳；0 = 没有）。 */
  lockedUntil: number
  now: number
  /** 这次要做的动作；缺省是续聊（旧调用方不用改）。 */
  action?: GuiWakeAction
  /** 新开会话前的就绪度结论（只在 action=new 时看）；缺省按「还没检查」算。 */
  newReady?: NewReadyState
}

export interface SendGate {
  enabled: boolean
  /** 按钮灰着时的原因（可用时为空）。 */
  reason: string
}

/**
 * 新开会话前的就绪度结论：none 还没检查（或检查之后目标变了）/ checking 检查中 / ok 全部就绪 /
 * warn 没有红灯但有这次读不出来的项 / bad 有红灯，或整次检查没能完成。只有 ok 放行：问号不算通过。
 * 就绪度只是提前发现问题：真正发送时 Agent 还会在点之前再评估一遍，对不上就是 not_sent，什么都不会发生。
 */
export type NewReadyState = 'none' | 'checking' | 'ok' | 'warn' | 'bad'

export function newReadyState(view: { tone: Tone } | null | undefined, checking: boolean): NewReadyState {
  if (checking) return 'checking'
  if (!view) return 'none'
  if (view.tone === 'ok') return 'ok'
  return view.tone === 'warn' ? 'warn' : 'bad'
}

/** 就绪度结果属于哪一对（主机，仓库分组）：目标改了（换了主机或仓库分组）之后，旧的结果就不能再拿来放行。 */
export function readinessKey(host: string | undefined, repo: string | undefined): string {
  return `${(host ?? '').trim()}|${(repo ?? '').trim()}`
}

const NEW_READY_REASON: Record<NewReadyState, string> = {
  none: '新开会话要先看到全部就绪：点上面的「检查新建会话就绪度」。',
  checking: '正在检查新建会话就绪度…',
  warn: '就绪度里有这次读不出来的项（问号不算通过）：先解决（旧版 Agent 要升级），再重新检查。',
  bad: '就绪度里有没通过的项：先按上面「→」的建议处理，再重新检查。',
  ok: '',
}

/** 「发送一次」按钮能不能点，以及点不了的原因（按这个顺序报第一个）；新开会话在冷却之后、确认之前多一道就绪度。 */
export function sendGate(i: SendGateInput): SendGate {
  if (i.submitting) return { enabled: false, reason: '' }
  if (i.dirty) return { enabled: false, reason: '目标设置有还没保存的修改：先保存，预览才会按它重新算。' }
  if (i.loading || !i.preview) return { enabled: false, reason: '正在读取预览…' }
  if (!i.preview.can_run) {
    const first = i.preview.issues[0]
    return { enabled: false, reason: first ? `现在不能发送：${issueText(first)}` : '现在不能发送（服务端没有给出原因）。' }
  }
  if (i.now < i.lockedUntil) return { enabled: false, reason: `刚做过一次，请 ${remainingText(i.lockedUntil - i.now)} 之后再说；不要连点。` }
  if (i.action === 'new') {
    const why = NEW_READY_REASON[i.newReady ?? 'none']
    if (why) return { enabled: false, reason: why }
  }
  // 确认框在「发送一次」按钮的上面（#383 起两者一起固定在面板底部）
  if (!i.consent) return { enabled: false, reason: '先勾选上面的确认。' }
  return { enabled: true, reason: '' }
}

/**
 * 灰按钮下面要不要再写一遍原因（#383 G5：同一件事不在同一屏出现几遍）：
 *   - 预览说「现在不能发送」并且列出了原因：原因已经在底栏的原因列表里，不再重复；
 *   - 本地冷却中：剩余时间已经显示在「发送一次」按钮旁边，不再写同样的倒计时；
 *   - 其余情形（没保存、读取中、没有给出原因、就绪度、没勾确认……）照写。
 * 判断的先后与 sendGate 报原因的顺序一致（未保存 / 读取中排在「不能发送」前面，冷却排在它后面）。
 */
export function visibleGateReason(i: Pick<SendGateInput, 'preview' | 'loading' | 'submitting' | 'dirty' | 'lockedUntil' | 'now'>, gate: SendGate): string {
  if (!gate.reason) return ''
  if (i.submitting || i.dirty || i.loading || !i.preview) return gate.reason
  if (!i.preview.can_run) return i.preview.issues.length > 0 ? '' : gate.reason
  if (i.now < i.lockedUntil) return ''
  return gate.reason
}

/**
 * 底栏上的「不能发送的原因」列表（#383 G5）：刚得到「结果不确定」的结果时，结果横幅已经把同一件事说得更详细
 * （可能已经发出、先去窗口确认、冷却多久），预览里那条冷却（cooldown）的原因就不再重复一遍；
 * 刷新之后没有结果横幅，它照常出现。其余原因原样、顺序不变。
 */
export function footerIssues(issues: readonly GuiWakeIssue[] | null | undefined, outcomeKind: string | undefined): GuiWakeIssue[] {
  const list = issues ?? []
  return outcomeKind === 'unknown' ? list.filter(x => x.code !== 'cooldown') : [...list]
}

// ---------- 结果与失败的解读 ----------

export type Tone = 'ok' | 'info' | 'warn' | 'bad'

export interface OutcomeView {
  tone: Tone
  title: string
  lines: string[]
}

function pushNotes(lines: string[], r: GuiWakeResult): void {
  for (const n of r.notes ?? []) if (n) lines.push(n)
}

/**
 * 一次已经交给主机的 GUI 动作的结果，写成人话。sent / not_sent / unknown / read 四种。
 * 说法按结果自带的 action 分：new（新开会话，#326）与续聊不同——「不确定」时要核对的是「有没有新会话、里面有没有初始提示词」；
 * 旧版 Hub 的结果没有 action，按续聊算。
 */
export function outcomeView(r: GuiWakeResult): OutcomeView {
  const lines: string[] = []
  const isNew = r.action === 'new'
  switch (r.outcome) {
    case 'sent':
      if (isNew) {
        lines.push('已经在主机上 Cursor「Agents」窗口的仓库分组下新建了一个会话，输入了初始提示词并点了发送（读到了发送的证据）。')
        if (r.conversation_id) lines.push(`新会话编号：${shortConv(r.conversation_id)}（Hub 已记下它，这个工作流之后的续聊接着它）。`)
        lines.push('接下来看会话页：智能体接入后会在这里汇报。')
      } else {
        lines.push('唤醒词已经输进主机上 Cursor 窗口里的这个会话，并且点了发送（读到了发送的证据）。')
        lines.push('接下来看会话页：智能体回来后会在这里汇报。')
      }
      pushNotes(lines, r)
      return { tone: 'ok', title: isNew ? '已新开会话并发送' : '已发送', lines }
    case 'not_sent':
      if (isNew) {
        lines.push('点「发送」之前就失败了：没有消息发出，也没有新会话被建出来。若窗口停在一个空的新会话输入框上，切回原来的会话即可，不影响任何东西。')
      } else {
        lines.push('点「发送」之前就失败了：什么都没有发生，不会有一条消息出现在那个会话里。')
      }
      if (r.message) lines.push(r.message)
      if (r.advice) lines.push(`→ ${r.advice}`)
      pushNotes(lines, r)
      return { tone: 'bad', title: '没有发送', lines }
    case 'unknown':
      if (isNew) {
        lines.push('结果不确定：新会话可能已经建出来、初始提示词也可能已经发出，也可能没有。不要重试——请到那台机器的 Cursor「Agents」窗口里核对：仓库分组下有没有出现新会话、里面有没有初始提示词。')
      } else {
        lines.push('结果不确定：唤醒词可能已经发出，也可能没有。不要重试——请到那台机器的 Cursor「Agents」窗口里核对这个会话里有没有出现唤醒词。')
      }
      if (r.message) lines.push(r.message)
      pushNotes(lines, r)
      return { tone: 'warn', title: '不确定有没有发出', lines }
    case 'read':
      if (r.message) lines.push(r.message)
      pushNotes(lines, r)
      return { tone: 'info', title: '已读取窗口状态', lines }
    default:
      lines.push(r.message || `主机返回了不认识的结果（${r.outcome || '空'}）：先到那台机器的窗口里核对，不要重试。`)
      pushNotes(lines, r)
      return { tone: 'warn', title: '结果不确定', lines }
  }
}

export type FailureKind = 'not_sent' | 'unknown'

/**
 * 发送请求本身失败了（没有拿到 result）：是「什么都没发生」还是「不确定」？
 * 4xx 是服务端在交给主机之前就拒绝了（前置检查不通过 / 未登录 / 未解锁）：什么都没发生；
 * 其余（5xx、网关超时、浏览器超时、网络中断）说明请求可能已经交给主机，只是回复没拿到：按「不确定」处理，永不重试。
 */
export function classifyRunFailure(e: { status?: number } | null | undefined): FailureKind {
  const s = e?.status ?? 0
  return s >= 400 && s < 500 ? 'not_sent' : 'unknown'
}

/** 发送请求失败时给人看的结论（action 缺省按续聊算；新开会话要核对的东西不同）。 */
export function failureView(e: { status?: number; message?: string } | null | undefined, action: GuiWakeAction = 'resume'): OutcomeView {
  if (classifyRunFailure(e) === 'not_sent') {
    const lines = ['服务端在交给主机之前就拒绝了：什么都没有发生，可以按原因修正之后再来。']
    if (e?.message) lines.push(e.message)
    return { tone: 'bad', title: '没有发送', lines }
  }
  const check =
    action === 'new'
      ? '新会话可能已经建出来、初始提示词可能已经输进窗口。不要重试——请到那台机器的 Cursor「Agents」窗口里核对：仓库分组下有没有出现新会话、里面有没有初始提示词。'
      : '唤醒词可能已经输进窗口。不要重试——请到那台机器的 Cursor「Agents」窗口里核对这个会话里有没有出现唤醒词。'
  return {
    tone: 'warn',
    title: '没有收到回复：不确定有没有发出',
    lines: [`请求已经发出，但没有拿到回复（超时、网关断开或网络中断）：${check}`, ...(e?.message ? [e.message] : [])],
  }
}

// ---------- 窗口快照的摘要 ----------

export interface ProbeSummary {
  tone: Tone
  /** 给人看的结论（一眼能看懂的几句话）。 */
  lines: string[]
  /** 技术细节（选择器自检的名字与数字、Cursor 进程指标）：界面收在「详情」里，默认不占地方（#383 G7）。 */
  details: string[]
}

const MAX_FAILED_CHECKS = 3

/**
 * 只读探查结果的摘要：窗口连得上吗、「Agents」页面有几个、目标会话在不在侧栏里、当前选中的是不是它、有没有弹窗遮挡、输入框里有没有草稿。
 * conv 是预览里的目标会话编号（小写 UUID）。快照里没有标题与聊天内容，这里也只写这些。
 */
export function probeSummary(r: GuiWakeResult, conv: string | undefined): ProbeSummary {
  const lines: string[] = []
  const details: string[] = []
  let tone: Tone = 'ok'
  const warn = () => {
    if (tone === 'ok') tone = 'warn'
  }
  if (r.outcome !== 'read') {
    const v = outcomeView(r)
    return { tone: v.tone === 'ok' ? 'info' : v.tone, lines: v.lines, details }
  }
  const p: GuiProbeSnapshot | undefined = r.probe
  if (!p) return { tone: 'warn', lines: [r.message || '主机没有带回窗口快照。'], details }
  if (!p.reachable) {
    lines.push('连不上主机上的 Cursor 窗口（调试端口不可达）：Cursor 可能没开，或没带远程调试端口启动。')
    return { tone: 'bad', lines, details }
  }
  lines.push(`Cursor 窗口：可以连上${p.browser ? `（${p.browser}）` : ''}`)
  if (p.pages !== 1) {
    warn()
    lines.push(`「Agents」页面有 ${p.pages} 个（应当正好 1 个）：${p.pages === 0 ? '没找到，窗口可能没停在 Agents 页' : '多于 1 个时不知道该操作哪个'}`)
  } else {
    lines.push('「Agents」页面：1 个')
  }
  if ((p.blockers ?? 0) > 0) {
    warn()
    lines.push(`窗口里有 ${p.blockers} 个对话框挡着，需要先在那台机器上关掉。`)
  }
  const c = (conv ?? '').trim()
  if (c) {
    const row = (p.rows ?? []).find(x => x.id === c)
    if (row) lines.push(`目标会话${row.selected ? '就是当前选中的会话' : '在侧栏里（发送时会先选中它）'}${row.state ? `；侧栏上的状态：${row.state}` : ''}`)
    else {
      warn()
      lines.push(`目标会话没有在侧栏里找到（侧栏共 ${p.rows_total ?? (p.rows ?? []).length} 个会话行；仓库分组不对或会话已被删除时会这样）`)
    }
    const composer = (p.composers ?? []).find(x => x.conv === c)
    if (composer?.draft) {
      warn()
      lines.push('目标会话的输入框里有没发出去的草稿：发送可能把唤醒词接在草稿后面。')
    }
  }
  const bad = (p.checks ?? []).filter(x => !x.ok)
  if (bad.length) {
    warn()
    // 结论写成人话；具体是哪几项自检、期望与实际各是多少是给校准选择器的人看的，收进详情（#383 G7）。
    lines.push(`窗口里有 ${bad.length} 项页面自检没通过：多半是 Cursor 改版了，选择器需要校准（具体哪几项见「详情」）。`)
    for (const x of bad.slice(0, MAX_FAILED_CHECKS)) details.push(`自检「${x.name}」没通过：期望 ${x.want}，实际 ${x.got}`)
    if (bad.length > MAX_FAILED_CHECKS) details.push(`……另有 ${bad.length - MAX_FAILED_CHECKS} 项没通过`)
  }
  if (p.proc) details.push(`Cursor 进程：${procText(p.proc)}`)
  if (r.notes?.length) for (const n of r.notes) lines.push(n)
  return { tone, lines, details }
}

// ---------- Cursor 进程指标（主机所有者开了 maintain=observe 才有；与命令行 gui-wake probe / check 同一套说法） ----------

/** 把秒数写成「3 小时 12 分」「5 分钟」「42 秒」。 */
export function humanSeconds(sec: number): string {
  const s = Math.max(0, Math.floor(sec))
  if (s < 60) return `${s} 秒`
  if (s < 3600) return `${Math.floor(s / 60)} 分钟`
  if (s < 86400) {
    const m = Math.floor((s % 3600) / 60)
    return m > 0 ? `${Math.floor(s / 3600)} 小时 ${m} 分` : `${Math.floor(s / 3600)} 小时`
  }
  const h = Math.floor((s % 86400) / 3600)
  return h > 0 ? `${Math.floor(s / 86400)} 天 ${h} 小时` : `${Math.floor(s / 86400)} 天`
}

/** CPU 百分比（占一个逻辑核）：小于 10 保留一位小数，否则取整。 */
export function cpuPercent(v: number | undefined): string {
  const n = Number.isFinite(v) ? (v as number) : 0
  return n < 10 ? `${n.toFixed(1)}%` : `${Math.round(n)}%`
}

/** 一句话说明进程指标：运行中给进程数 / 内存 / 运行时长 / CPU；刚开始采样、没找到、平台不支持各有各的说法。 */
export function procText(p: GuiProc): string {
  if (p.state === 'running' || p.state === 'warming') {
    const parts = [`进程 ${p.procs ?? 0} 个`, `内存 ${p.rss_mb ?? 0} MB`]
    if ((p.uptime_sec ?? 0) > 0) parts.push(`已运行 ${humanSeconds(p.uptime_sec ?? 0)}`)
    const base = parts.join('，')
    if (p.state === 'warming') return `${base}；CPU 还在采样（要等下一个采样间隔）`
    return `${base}；CPU 当前 ${cpuPercent(p.cpu_now)}，最近 ${humanSeconds(p.window_sec ?? 0)}内平均 ${cpuPercent(p.cpu_avg)}（100% = 一个逻辑核）`
  }
  return p.note || p.state
}

// ---------- 新建会话的就绪度（红绿灯） ----------

export interface ReadinessLight {
  id: string
  state: 'ok' | 'fail' | 'unknown'
  label: string
  detail: string
  /** state=fail 时「你要做什么」（服务端按错误码给的一句话，网页与命令行共用）。 */
  advice: string
}

export interface ReadinessView {
  tone: Tone
  title: string
  /** 整次检查没能完成时（如主机没开 GUI 唤醒）「你要做什么」；正常评估时为空。 */
  advice: string
  /** 逐项红绿灯；整次检查没能完成时为空。 */
  lights: ReadinessLight[]
  /** 红绿灯下面的补充事实：会话行数、Cursor 进程指标（有才写）；没能完成时带上主机的原话。 */
  footer: string[]
  note: string
}

export const READINESS_NOTE = '就绪只表示点发送之前不会被拒绝，不保证新会话落在你想要的目录、分支与环境上。'

function lightState(s: string): ReadinessLight['state'] {
  return s === 'ok' || s === 'fail' ? s : 'unknown'
}

function lightOf(it: GuiReadyItem): ReadinessLight {
  return { id: it.id, state: lightState(it.state), label: it.label || it.id, detail: it.detail ?? '', advice: it.state === 'fail' ? (it.advice ?? '') : '' }
}

/**
 * 把探查结果里的就绪度（readiness）整理成界面要画的东西。没有 readiness（没给 repo）返回 null。
 * 红灯只在评估确实判定「此刻点新建会在点发送之前被拒绝」时出现；这份快照回答不了的（旧 Agent 不报、前面一项没过而无从看起）是问号，不是通过。
 */
export function readinessView(r: GuiWakeResult | null | undefined): ReadinessView | null {
  const rd = r?.readiness
  if (!r || !rd) return null
  const footer: string[] = []
  if (rd.code) {
    if (r.message) footer.push(r.message)
    return { tone: 'bad', title: `没能完成检查（${rd.code}）`, advice: rd.advice ?? '', lights: [], footer, note: READINESS_NOTE }
  }
  const lights = (rd.items ?? []).map(lightOf)
  const fails = lights.filter(l => l.state === 'fail').length
  const unknowns = lights.filter(l => l.state === 'unknown').length
  let tone: Tone
  let title: string
  if (fails > 0) {
    tone = 'bad'
    title = `新建会话就绪度：${fails} 项没通过`
  } else if (unknowns > 0 || !rd.ready) {
    tone = 'warn'
    title = `新建会话就绪度：没有红灯，但有 ${unknowns} 项这次读不出来`
  } else {
    tone = 'ok'
    title = '新建会话就绪度：都就绪'
  }
  if ((rd.level ?? 0) >= 1) footer.push(`会话行：侧栏共 ${rd.rows ?? 0} 行，其中 ${rd.running ?? 0} 行在运行`)
  else if ((rd.rows ?? 0) > 0) footer.push(`会话行：侧栏共 ${rd.rows} 行（这台主机的 Agent 较旧，不报其中有几行在运行）`)
  if (r.probe?.proc) footer.push(`Cursor 进程：${procText(r.probe.proc)}`)
  return { tone, title, advice: '', lights, footer, note: READINESS_NOTE }
}
