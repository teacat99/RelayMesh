// 会话页「GUI 唤醒」弹窗的纯逻辑（#300，便于单元测试）：目标草稿与校验、整份配置的读-改-写（只改这一条）、
// 发送前的核对与按钮闸门、结果与失败的解读、窗口快照的摘要、主机候选。
//
// 弹窗背后是 #295 的接管式唤醒：把唤醒词输进装着 Cursor 的那台主机上 Cursor「Agents」窗口里的某个会话。
// 本期只做续聊（resume）：点一下「发送一次」就是一次；没有自动 / 定时 / 批量，也没有 MCP 工具。
// 这里的所有判断只服务于「让人看懂、别点错」；真正的闸门（总闸、暂停、主机授权、速率、冷却、对话守卫）都在服务端，
// 服务端在预览与发送时用同一份检查，界面只是把它们摆出来，不替它们放行。

import type {
  GuiProbeSnapshot,
  GuiTextMode,
  GuiWakeConfig,
  GuiWakePreview,
  GuiWakeResult,
  GuiWakeTarget,
  HostView,
} from '@/api/terminal'
import { hostTitle, shortCode } from './format'

// ---------- 目标草稿 ----------

/** 弹窗里「目标设置」的编辑状态。 */
export interface TargetDraft {
  /** 装着 Cursor 的那台主机的机器码。 */
  host: string
  /** Cursor 侧栏里的仓库分组（repo:github.com/owner/name）；续聊可以留空。 */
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
 * 弹窗打开时编辑框的初始值，同时也是判断「有没有未保存的修改」的基线：专属目标 → 默认目标 → 空白。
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
  if (i.code === 'no_target') return '这个会话还没有 GUI 唤醒的目标：在上面的「目标设置」里选一台装着 Cursor 的主机并保存（或者设一个默认目标）。'
  return i.message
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
 * 本地冷却记在这个浏览器标签页的 sessionStorage 里（按工作流分开）：刷新页面、关了弹窗再开，「刚发过 / 结果不确定」的提醒还在。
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
}

export interface SendGate {
  enabled: boolean
  /** 按钮灰着时的原因（可用时为空）。 */
  reason: string
}

/** 「发送一次」按钮能不能点，以及点不了的原因（按这个顺序报第一个）。 */
export function sendGate(i: SendGateInput): SendGate {
  if (i.submitting) return { enabled: false, reason: '' }
  if (i.dirty) return { enabled: false, reason: '目标设置有还没保存的修改：先保存，预览才会按它重新算。' }
  if (i.loading || !i.preview) return { enabled: false, reason: '正在读取预览…' }
  if (!i.preview.can_run) {
    const first = i.preview.issues[0]
    return { enabled: false, reason: first ? `现在不能发送：${issueText(first)}` : '现在不能发送（服务端没有给出原因）。' }
  }
  if (i.now < i.lockedUntil) return { enabled: false, reason: `刚做过一次，请 ${remainingText(i.lockedUntil - i.now)} 之后再说；不要连点。` }
  if (!i.consent) return { enabled: false, reason: '先勾选下面的确认。' }
  return { enabled: true, reason: '' }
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

/** 一次已经交给主机的 GUI 动作的结果，写成人话。sent / not_sent / unknown / read 四种。 */
export function outcomeView(r: GuiWakeResult): OutcomeView {
  const lines: string[] = []
  switch (r.outcome) {
    case 'sent':
      lines.push('唤醒词已经输进主机上 Cursor 窗口里的这个会话，并且点了发送（读到了发送的证据）。')
      lines.push('接下来看会话页：智能体回来后会在这里汇报。')
      pushNotes(lines, r)
      return { tone: 'ok', title: '已发送', lines }
    case 'not_sent':
      lines.push('点「发送」之前就失败了：什么都没有发生，不会有一条消息出现在那个会话里。')
      if (r.message) lines.push(r.message)
      pushNotes(lines, r)
      return { tone: 'bad', title: '没有发送', lines }
    case 'unknown':
      lines.push('结果不确定：唤醒词可能已经发出，也可能没有。不要重试——请到那台机器的 Cursor「Agents」窗口里核对这个会话里有没有出现唤醒词。')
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

/** 发送请求失败时给人看的结论。 */
export function failureView(e: { status?: number; message?: string } | null | undefined): OutcomeView {
  if (classifyRunFailure(e) === 'not_sent') {
    const lines = ['服务端在交给主机之前就拒绝了：什么都没有发生，可以按原因修正之后再来。']
    if (e?.message) lines.push(e.message)
    return { tone: 'bad', title: '没有发送', lines }
  }
  return {
    tone: 'warn',
    title: '没有收到回复：不确定有没有发出',
    lines: [
      '请求已经发出，但没有拿到回复（超时、网关断开或网络中断）：唤醒词可能已经输进窗口。不要重试——请到那台机器的 Cursor「Agents」窗口里核对这个会话里有没有出现唤醒词。',
      ...(e?.message ? [e.message] : []),
    ],
  }
}

// ---------- 窗口快照的摘要 ----------

export interface ProbeSummary {
  tone: Tone
  lines: string[]
}

const MAX_FAILED_CHECKS = 3

/**
 * 只读探查结果的摘要：窗口连得上吗、「Agents」页面有几个、目标会话在不在侧栏里、当前选中的是不是它、有没有弹窗遮挡、输入框里有没有草稿。
 * conv 是预览里的目标会话编号（小写 UUID）。快照里没有标题与聊天内容，这里也只写这些。
 */
export function probeSummary(r: GuiWakeResult, conv: string | undefined): ProbeSummary {
  const lines: string[] = []
  let tone: Tone = 'ok'
  const warn = () => {
    if (tone === 'ok') tone = 'warn'
  }
  if (r.outcome !== 'read') {
    const v = outcomeView(r)
    return { tone: v.tone === 'ok' ? 'info' : v.tone, lines: v.lines }
  }
  const p: GuiProbeSnapshot | undefined = r.probe
  if (!p) return { tone: 'warn', lines: [r.message || '主机没有带回窗口快照。'] }
  if (!p.reachable) {
    lines.push('连不上主机上的 Cursor 窗口（调试端口不可达）：Cursor 可能没开，或没带远程调试端口启动。')
    return { tone: 'bad', lines }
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
    const shown = bad.slice(0, MAX_FAILED_CHECKS).map(x => `${x.name}（期望 ${x.want}，实际 ${x.got}）`)
    lines.push(`选择器自检有 ${bad.length} 项没通过（Cursor 改版后可能需要校准）：${shown.join('、')}${bad.length > MAX_FAILED_CHECKS ? '……' : ''}`)
  }
  if (r.notes?.length) for (const n of r.notes) lines.push(n)
  return { tone, lines }
}
