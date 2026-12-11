// 会话页「运行」面板 → Cursor SDK →「环境与设置」页的纯逻辑（#384 二期；便于单元测试）：主机卡片（状态、事实、可点的操作与不能点的原因、
// 任务进度与结果、检查更新的摘要）、轮询规则、主机候选、Hub 保管的 Key 与 Hub 对外地址的说法、设置草稿（镜像 / 自动检测 / 地址）的校验与最小改动、
// 手动安装垫片的命令。
//
// 这里的所有判断只服务于「让人看懂、别点错」：真正的闸门（执行总闸、暂停、主机的模型访问与执行模式、只读、刚解锁、同一台主机同时只有一个操作、
// 地址来源、镜像与地址的格式）都在服务端，界面把它们摆出来、不替它们放行；服务端回来的文字原样当文本显示（主机上回来的内容服务端都净化过）。
// 校验只取「一眼看得出不对」的那部分（与服务端 store.NormalizeSDKMirror / NormalizeSDKHubURL 同一口径的子集）：
// 宁可放过让服务端去拒绝，也不要在界面上拒绝服务端会接受的写法。

import type {
  SdkCheckView,
  SdkDetect,
  SdkHostView,
  SdkHubAddr,
  SdkHubKeyView,
  SdkJobKind,
  SdkJobState,
  SdkJobView,
  SdkMirrorView,
  SdkProbeView,
  SdkProgressView,
  SdkSettingsPatch,
  SdkSettingsView,
  SdkState,
  SdkStatusView,
} from '@/api/terminal'
import { humanSeconds, type Tone } from './guiWake'

// ---------- 文字格式 ----------

/** 字节数的口语写法：845 KB、12.3 MB、1.20 GB；不是有效数字返回空串。 */
export function fmtBytes(n: number | undefined): string {
  if (typeof n !== 'number' || !Number.isFinite(n) || n < 0) return ''
  if (n < 1024) return `${Math.round(n)} B`
  if (n < 1024 * 1024) return `${Math.round(n / 1024)} KB`
  if (n < 1024 * 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`
  return `${(n / (1024 * 1024 * 1024)).toFixed(2)} GB`
}

/** 毫秒数的口语写法：不足 1 秒写毫秒，不足 1 分钟写一位小数的秒，其余按「几分钟 / 几小时」。 */
export function fmtMs(ms: number | undefined): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms) || ms < 0) return ''
  if (ms < 1000) return `${Math.round(ms)} 毫秒`
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)} 秒`
  return humanSeconds(ms / 1000)
}

const utf8Len = (s: string) => new TextEncoder().encode(s).length

// ---------- 状态 ----------

export interface Badge {
  label: string
  tone: Tone
}

const STATE_BADGES: Record<SdkState, Badge> = {
  ready: { label: '就绪', tone: 'ok' },
  no_shim: { label: '缺垫片', tone: 'warn' },
  shim_old: { label: '垫片太旧', tone: 'warn' },
  no_bridge: { label: '缺桥', tone: 'warn' },
  bridge_broken: { label: '桥不可用', tone: 'bad' },
  unsupported: { label: '不支持', tone: 'info' },
  blocked: { label: '暂不可用', tone: 'warn' },
  pending: { label: '检测中', tone: 'info' },
  error: { label: '没得到结果', tone: 'bad' },
  unknown: { label: '还没检测', tone: 'info' },
}

/** 一台主机的状态徽标；Hub 以后加了新状态时原样显示，不当成错误。 */
export function stateBadge(state: string | undefined): Badge {
  const b = state ? (STATE_BADGES as Record<string, Badge | undefined>)[state] : undefined
  return b ?? { label: state || '未知', tone: 'info' }
}

/** 这台主机的执行模式对本页操作的影响：只有「需批准」值得说一句（命令会先停在「等待批准」），其余没有。 */
export function modeNote(mode: string | undefined): string {
  return mode === 'approve' ? '执行模式是「需批准」：检测、检查更新、安装、回退都会先停在「等待批准」，要在 ExecMesh 里批准那条命令才会执行。' : ''
}

/** 状态里「已经探测到垫片与桥」的几种：只有这几种才有版本可看、才可能检查更新、安装、回退。 */
const SHIM_PRESENT_STATES: ReadonlySet<string> = new Set(['ready', 'no_bridge', 'bridge_broken'])

// ---------- 事实行：垫片 / 桥 / 主机上的 Key / 资源 ----------

/** 垫片的能力标记（垫片 `bridge status --json` 的 capabilities）。 */
export const CAP_KEY_TICKET = 'key-ticket-v1'

export interface FactRow {
  id: 'shim' | 'bridge' | 'key' | 'resources'
  label: string
  value: string
  tone: Tone
  /** 补充说明（版本落后、哈希与记录不一致、Key 没就绪的原因……）；没有就不写。 */
  note?: string
}

/** 桥是怎么找到的（与垫片命令行的说法一致）。 */
export function bridgeSourceLabel(s: string | undefined): string {
  switch (s) {
    case 'flag':
      return '手工指定（--bridge-bin）'
    case 'env':
      return '手工指定（RELAYMESH_SDK_BRIDGE_BIN）'
    case 'installed':
      return '垫片安装'
    case 'path':
      return 'PATH 里的 cursor-sdk-bridge'
    case 'none':
    case '':
    case undefined:
      return ''
    default:
      return s
  }
}

/** 桥文件与安装记录的核对结果；没问题（或没得说）返回空串。 */
export function integrityNote(i: string | undefined): string {
  switch (i) {
    case 'ok':
      return '哈希与安装记录一致'
    case 'mismatch':
      return '与安装记录不一致（文件被改动过？建议重新安装）'
    case 'no_record':
      return '没有安装记录'
    case 'not_checked':
      return '大小与安装记录一致（没有算哈希）'
    default:
      return ''
  }
}

/** 主机上的 Key 来自哪里。 */
export function hostKeySourceLabel(s: string | undefined): string {
  switch (s) {
    case 'file':
      return '指定的密钥文件'
    case 'env':
      return '环境变量 CURSOR_API_KEY'
    case 'default-file':
      return '默认位置的密钥文件'
    case 'none':
    case '':
    case undefined:
      return ''
    default:
      return s
  }
}

/** 「已经装过几个版本」里上一版能不能用来回退：要有，而且完整。 */
export function canRollbackTo(h: Pick<SdkHostView, 'status'>): boolean {
  const b = h.status.bridge
  return !!b && !!b.previous && (b.previous_state === undefined || b.previous_state === '' || b.previous_state === 'ok')
}

/** 卡片上的事实行（垫片、桥、主机上的 Key、资源）；还没探测到的状态（未检测 / 检测中 / 不可用 / 不支持）一行也没有，只有状态说明。 */
export function hostFacts(h: SdkHostView): FactRow[] {
  const st = h.status
  const rows: FactRow[] = []

  if (st.shim) {
    const s = st.shim
    const notes: string[] = []
    if (s.update_available) notes.push(`Hub 自带 ${s.hub_version || '更新的版本'}，可以更新`)
    const caps = s.capabilities ?? []
    if (caps.length > 0 && !caps.includes(CAP_KEY_TICKET)) notes.push('还不能从 Hub 取 Key（用 Hub 保管的 Key 前要先更新垫片）')
    rows.push({
      id: 'shim',
      label: '垫片',
      value: [`版本 ${s.version || '未知'}`, [s.os, s.arch].filter(Boolean).join('/')].filter(Boolean).join(' · '),
      tone: s.update_available || st.state === 'shim_old' ? 'warn' : 'ok',
      note: notes.join('；') || undefined,
    })
  } else if (st.state === 'no_shim') {
    rows.push({ id: 'shim', label: '垫片', value: '没有安装', tone: 'warn' })
  }

  if (st.bridge) {
    const b = st.bridge
    if (b.found) {
      const notes: string[] = []
      const integ = integrityNote(b.integrity)
      if (integ) notes.push(integ)
      if (b.previous) notes.push(canRollbackTo(h) ? `上一版 ${b.previous}，可以回退` : `上一版 ${b.previous} 不完整，不能回退`)
      rows.push({
        id: 'bridge',
        label: '桥',
        value: [b.version ? `版本 ${b.version}` : '版本未知', bridgeSourceLabel(b.source)].filter(Boolean).join(' · '),
        tone: !b.executable || b.integrity === 'mismatch' ? 'bad' : 'ok',
        note: notes.join('；') || undefined,
      })
    } else {
      rows.push({
        id: 'bridge',
        label: '桥',
        value: '没有找到',
        tone: 'warn',
        note: b.path ? `指定的路径不可用：${b.path}` : undefined,
      })
    }
  }

  if (st.key) {
    const k = st.key
    rows.push(
      k.ready
        ? { id: 'key', label: '主机上的 Key', value: ['就绪', hostKeySourceLabel(k.source)].filter(Boolean).join(' · '), tone: 'ok' }
        : { id: 'key', label: '主机上的 Key', value: '没有就绪', tone: 'warn', note: k.problem || undefined },
    )
  }

  if (st.resources) {
    const r = st.resources
    const parts = [`同时最多 ${r.max_runs > 0 ? `${r.max_runs} 个运行` : '不限个数'}${r.slots_in_use >= 0 ? `（${r.slots_in_use} 个在用）` : ''}`]
    parts.push(r.rss_limit_mb > 0 ? `每个运行的桥内存上限 ${r.rss_limit_mb} MB` : '桥内存不设上限')
    rows.push({ id: 'resources', label: '资源', value: parts.join(' · '), tone: 'info' })
  }
  return rows
}

// ---------- 检查更新 ----------

/** 官方哈希来源的名字（垫片 hashsrc.go 的四种）。 */
export function hashSourceLabel(s: string): string {
  switch (s) {
    case 'builtin':
      return '垫片内置清单'
    case 'api':
      return '官方发布接口'
    case 'sums':
      return '发布页校验文件'
    case 'pin':
      return '手工钉住的哈希'
    default:
      return s
  }
}

export interface ProbeRow {
  source: string
  ok: boolean
  text: string
}

/** 一条下载源探测结果：通 = 延迟（与大小）；不通 = 原因。 */
export function probeRow(p: SdkProbeView): ProbeRow {
  const bits: string[] = []
  if (p.ok) {
    if (typeof p.latency_ms === 'number') bits.push(`${Math.round(p.latency_ms)} 毫秒`)
    const sz = fmtBytes(p.size)
    if (sz) bits.push(sz)
    return { source: p.source, ok: true, text: bits.join(' · ') || '可用' }
  }
  return { source: p.source, ok: false, text: p.message || '不通' }
}

export interface CheckSummary {
  /** 一句话结论（服务端 / 垫片给的原文）。 */
  headline: string
  tone: Tone
  lines: string[]
  probes: ProbeRow[]
}

/** 「检查更新」的结果摘要：官方最新、已装版本、有没有更新、哈希核对得怎么样、各下载源的测速。 */
export function checkSummary(c: SdkCheckView): CheckSummary {
  const lines = [`官方最新版本 ${c.latest}`, c.installed ? `已安装 ${c.installed}` : '这台主机还没有安装过桥']
  const names = (c.hash_sources ?? []).map(hashSourceLabel)
  if (c.verified) {
    lines.push('哈希已核对：垫片内置的清单里有这个版本')
  } else if (names.length > 0) {
    lines.push(`垫片内置清单里还没有这个版本；已有的可信哈希来源：${names.join('、')}（安装时来源之间不一致会拒绝）`)
  } else {
    lines.push('垫片内置清单里还没有这个版本，检查时也没取到别的可信哈希来源：安装时会再去官方发布页取校验文件核对，核对不上就拒绝安装（升级垫片可以拿到新的清单）')
  }
  if (c.via === 'redirect') lines.push('只取到了版本号（官方发布接口暂时用不了）')
  const tone: Tone = c.update_available || !c.verified ? 'warn' : 'ok'
  return { headline: c.message, tone, lines, probes: (c.probe ?? []).map(probeRow) }
}

// ---------- 任务（检查更新 / 安装 / 回退 / 装垫片）的进度与结果 ----------

const KIND_LABELS: Record<SdkJobKind, string> = {
  status: '状态检测',
  check: '检查更新',
  install: '安装桥',
  rollback: '回退桥',
  shim_install: '安装垫片',
}

export function jobKindLabel(kind: string): string {
  return (KIND_LABELS as Record<string, string | undefined>)[kind] ?? kind
}

const JOB_STATE_LABELS: Record<SdkJobState, { label: string; tone: Tone }> = {
  pending: { label: '等待批准', tone: 'info' },
  running: { label: '进行中', tone: 'info' },
  succeeded: { label: '已完成', tone: 'ok' },
  failed: { label: '失败', tone: 'bad' },
}

/** 安装 / 检查过程的阶段（垫片 bridgeinst 的 phase）；不认识的原样显示。 */
export function phaseLabel(phase: string | undefined): string {
  switch (phase) {
    case undefined:
    case '':
      return ''
    case 'resolve':
      return '查询版本'
    case 'trust':
      return '核对可信哈希'
    case 'probe':
      return '探测下载源'
    case 'download':
      return '下载'
    case 'verify':
      return '核对校验和'
    case 'unpack':
      return '解包'
    case 'selfcheck':
      return '启动自检'
    case 'activate':
      return '切换版本'
    default:
      return phase
  }
}

export interface ProgressView {
  /** 0–100；总大小未知时没有（界面画不确定进度）。 */
  percent: number | null
  text: string
}

/** 下载进度：「已下载 12.3 MB / 30.0 MB（来源 github）」；还没开始下载（没有字节数）时没有。 */
export function progressView(p: SdkProgressView | undefined): ProgressView | null {
  if (!p) return null
  const total = typeof p.total === 'number' && p.total > 0 ? p.total : 0
  if (!(p.bytes > 0) && !total) return null
  const done = fmtBytes(Math.max(0, p.bytes)) || '0 B'
  const text = `已下载 ${done}${total ? ` / ${fmtBytes(total)}` : ''}${p.source ? `（来源 ${p.source}）` : ''}`
  const percent = total ? Math.max(0, Math.min(100, Math.round((p.bytes / total) * 100))) : null
  return { percent, text }
}

export interface JobView {
  id: string
  kind: SdkJobKind
  kindLabel: string
  state: SdkJobState
  stateLabel: string
  tone: Tone
  /** 还没有结论（等批准或进行中）。 */
  active: boolean
  phase: string
  message: string
  next: string
  /** 失败时稳定的错误码（给人报障时贴出来用）。 */
  code: string
  progress: ProgressView | null
  /** 成功后的结果行（安装了什么版本、回退到哪、自检……）；检查更新的结果走 check。 */
  results: string[]
  check: CheckSummary | null
}

export function jobActive(j: Pick<SdkJobView, 'state'> | null | undefined): boolean {
  return !!j && (j.state === 'pending' || j.state === 'running')
}

function selfcheckLine(sc: { bridge_version?: string; protocol?: string; start_ms?: number } | undefined): string {
  if (!sc) return ''
  const bits = [sc.bridge_version ? `桥 ${sc.bridge_version}` : '', sc.protocol ? `协议 ${sc.protocol}` : '', typeof sc.start_ms === 'number' ? `启动 ${fmtMs(sc.start_ms)}` : ''].filter(Boolean)
  return `启动自检通过${bits.length ? `（${bits.join('，')}）` : ''}`
}

/** 一个任务给界面看的样子。 */
export function jobView(j: SdkJobView): JobView {
  const st = JOB_STATE_LABELS[j.state] ?? { label: j.state, tone: 'info' as Tone }
  const results: string[] = []
  if (j.state === 'succeeded') {
    if (j.install) {
      const i = j.install
      results.push(`版本 ${i.version}${i.previous ? `（上一版 ${i.previous}，可以回退）` : ''}`)
      const how = [i.source ? `来源 ${i.source}` : '', fmtBytes(i.downloaded_bytes) ? `下载 ${fmtBytes(i.downloaded_bytes)}` : '', fmtMs(i.elapsed_ms) ? `用时 ${fmtMs(i.elapsed_ms)}` : ''].filter(Boolean)
      if (how.length) results.push(how.join('，'))
      const names = (i.hash_sources ?? []).map(hashSourceLabel)
      results.push(i.verified ? `哈希已核对（${names.join('、') || '内置清单'}）` : `哈希按 ${names.join('、') || '可信来源'} 核对`)
      const sc = selfcheckLine(i.selfcheck)
      if (sc) results.push(sc)
    }
    if (j.rollback) {
      const r = j.rollback
      results.push(`已回退：${r.from ? `${r.from} → ` : ''}${r.to}`)
      const sc = selfcheckLine(r.selfcheck)
      if (sc) results.push(sc)
    }
  }
  return {
    id: j.id,
    kind: j.kind,
    kindLabel: jobKindLabel(j.kind),
    state: j.state,
    stateLabel: st.label,
    tone: st.tone,
    active: jobActive(j),
    phase: phaseLabel(j.phase),
    message: j.message,
    next: j.next ?? '',
    code: j.state === 'failed' ? (j.code ?? '') : '',
    progress: j.state === 'running' ? progressView(j.progress) : null,
    results,
    check: j.check ? checkSummary(j.check) : null,
  }
}

// ---------- 操作：能不能点、为什么不能 ----------

export type ActionId = 'refresh' | 'check' | 'probe' | 'install' | 'rollback' | 'shim'

export interface ActionView {
  id: ActionId
  label: string
  /** 现在能不能点。 */
  enabled: boolean
  /** 这个操作与这台主机的现状有没有关系；没关系的（例如已是最新的垫片）不摆出来。 */
  visible: boolean
  /** 不能点的原因（能点时为空）。 */
  why: string
}

export interface ActionEnv {
  /** Hub 现在有没有可用的对外地址（装垫片要用）；还没读到设置时不传，按「不确定、不拦」处理。 */
  hubInstallOk?: boolean
}

/**
 * 一台主机卡片上的各个按钮。规则（界面侧的预判，服务端是同一套闸门，并且仍会再判断一次）：
 * 有操作在进行 / 状态在检测 → 都先不能点；不在线、被闸门挡住、不支持这类主机 → 只能看；
 * 检查更新、测速、安装、回退只在「已经探测到垫片」之后；装 / 更新垫片只在缺垫片、垫片太旧或 Hub 自带的更新时给出。
 */
export function hostActions(h: SdkHostView, env: ActionEnv = {}): Record<ActionId, ActionView> {
  const st = h.status
  const state = st.state
  const busyJob = jobActive(h.job) ? h.job : null
  const probing = state === 'pending'

  // 先排出「整台主机现在不能操作」的统一原因
  let general = ''
  if (state === 'unsupported' || state === 'blocked') general = st.message
  else if (!h.online) general = '这台主机现在不在线'
  else if (busyJob) general = `这台主机上正在进行「${jobKindLabel(busyJob.kind)}」，等它结束`
  else if (probing) general = '正在检测这台主机，等它出结果'

  const present = SHIM_PRESENT_STATES.has(state)
  const needDetect = '先点「重新检测」，看到这台主机上有垫片之后再操作'

  const act = (id: ActionId, label: string, visible: boolean, whyNot: string): ActionView => {
    const why = general || whyNot
    return { id, label, visible, enabled: visible && !why, why: visible ? why : '' }
  }

  const noShimWhy = state === 'no_shim' || state === 'shim_old' ? '要先安装 / 更新垫片' : needDetect

  const installLabel = (): string => {
    if (state === 'no_bridge') return '安装桥'
    if (state === 'bridge_broken') return '重新安装桥'
    const c = h.check
    if (c?.update_available) return `更新桥到 ${c.latest}`
    if (c?.installed) return '重新安装桥'
    return '更新桥'
  }

  const rollbackWhy = (): string => {
    const b = st.bridge
    if (!b || !b.previous) return '没有上一个版本可以回退'
    if (!canRollbackTo(h)) return `上一个版本 ${b.previous} 不完整，不能回退`
    return ''
  }

  const shimLabel = state === 'no_shim' ? '安装垫片' : '更新垫片'
  const shimVisible = state === 'no_shim' || state === 'shim_old' || !!st.shim?.update_available
  let shimWhy = ''
  if (!h.shim_install.available) shimWhy = h.shim_install.reason || '这个 Hub 没有自带垫片分发包，没法替主机安装'
  else if (env.hubInstallOk === false) shimWhy = '先在「Hub 对外地址」里填主机访问这个 Hub 用的地址'

  // 「重新检测」在被闸门挡住时仍然可点（闸门每次都重新判断，人在 ExecMesh 里放行之后点一下就能看到）；不支持的主机没有可检测的东西。
  const refreshWhy = busyJob || probing ? general : state === 'unsupported' ? general : ''

  return {
    refresh: { id: 'refresh', label: '重新检测', visible: true, enabled: !refreshWhy, why: refreshWhy },
    check: act('check', '检查更新', true, present ? '' : noShimWhy),
    probe: act('probe', '测速下载源', true, present ? '' : noShimWhy),
    install: act('install', installLabel(), true, present ? '' : noShimWhy),
    rollback: act('rollback', '回退到上一版', present && !!st.bridge?.previous, present ? rollbackWhy() : noShimWhy),
    shim: act('shim', shimLabel, shimVisible, shimWhy),
  }
}

// ---------- 轮询 ----------

/** 任务结束后，等刷新后的状态最多等多久；超过了就按现有的显示，不再追。 */
export const SETTLE_WAIT_MS = 60_000

/**
 * 安装 / 更新 / 回退 / 装垫片 结束之后，服务端会在后台重新检测一次状态（检查更新不改变状态，不触发）。
 * 「自动检测」关掉时读取接口不会替我们等这次检测，所以刚结束的那一刻读到的可能还是旧状态（还写着「缺桥」）：
 * 任务的结束时间晚于状态的检测时间，就说明状态是旧的，要再读几次。两个时间都来自 Hub，不受浏览器时钟快慢影响；
 * 「最多等 SETTLE_WAIT_MS」才用浏览器时钟，时钟不准时最坏只是少追几次（显示旧状态，点「重新检测」即可）。
 */
export function statusStaleAfterJob(h: SdkHostView | null | undefined, now: number = Date.now()): boolean {
  const j = h?.job
  if (!h || !j || jobActive(j) || j.kind === 'check' || !j.finished_at) return false
  const fin = Date.parse(j.finished_at)
  if (!Number.isFinite(fin) || now - fin > SETTLE_WAIT_MS) return false
  const at = h.status.checked_at ? Date.parse(h.status.checked_at) : Number.NaN
  return !(at >= fin)
}

/** 这台主机的卡片要不要继续轮询：有操作在进行（含等批准），状态还在检测，或操作刚结束、状态还没跟上。 */
export function needsPoll(h: SdkHostView | null | undefined, now: number = Date.now()): boolean {
  if (!h) return false
  return jobActive(h.job) || h.status.state === 'pending' || statusStaleAfterJob(h, now)
}

/**
 * 这台主机现在最该点哪个按钮（高亮它，其余是次要按钮）：缺垫片 / 垫片太旧 → 装垫片；缺桥 / 桥坏了 → 装桥；
 * 垫片与桥都在、检查更新发现有新版 → 更新桥；其余没有主按钮。
 */
export function primaryAction(h: SdkHostView | null | undefined): ActionId | '' {
  if (!h) return ''
  switch (h.status.state) {
    case 'no_shim':
    case 'shim_old':
      return 'shim'
    case 'no_bridge':
    case 'bridge_broken':
      return 'install'
    case 'ready':
      return h.check?.update_available ? 'install' : ''
    default:
      return ''
  }
}

/** 轮询间隔：刚开始勤一点（2 秒），久了放缓（等批准可能要等很久，没必要一直 2 秒一次）。elapsedMs 是已经轮询了多久。 */
export function pollDelayMs(elapsedMs: number): number {
  if (elapsedMs < 30_000) return 2000
  if (elapsedMs < 120_000) return 4000
  return 8000
}

// ---------- 主机候选 ----------

export interface HostChoice {
  code: string
  label: string
  /** 一行补充：在线 / 离线、SDK 预设个数、不支持的原因。 */
  note: string
  /** 不支持这类主机（SSH、Android、Windows……）：能选来看原因，但不能操作。 */
  unsupported: boolean
}

export function hostChoices(hosts: readonly SdkHostView[] | null | undefined): HostChoice[] {
  return (hosts ?? []).map(h => {
    const unsupported = h.status.state === 'unsupported'
    const bits = [h.online ? '在线' : '离线']
    if (h.presets > 0) bits.push(`${h.presets} 个 SDK 预设`)
    if (unsupported) bits.push('不支持一键管理')
    return { code: h.machine_code, label: h.name || h.machine_code, note: bits.join(' · '), unsupported }
  })
}

/**
 * 页面打开时默认看哪台主机：先看 preferred（调用方指定的，例如这个会话的预设在哪台）；
 * 否则 有 SDK 预设且在线的 > 有 SDK 预设的 > 在线且支持的 > 支持的 > 第一台。
 */
export function pickHost(hosts: readonly SdkHostView[] | null | undefined, preferred = ''): string {
  const list = hosts ?? []
  if (list.length === 0) return ''
  if (preferred && list.some(h => h.machine_code === preferred)) return preferred
  const supported = (h: SdkHostView) => h.status.state !== 'unsupported'
  const tiers: ((h: SdkHostView) => boolean)[] = [
    h => h.presets > 0 && h.online && supported(h),
    h => h.presets > 0 && supported(h),
    h => h.online && supported(h),
    h => supported(h),
  ]
  for (const t of tiers) {
    const hit = list.find(t)
    if (hit) return hit.machine_code
  }
  return list[0]!.machine_code
}

// ---------- 错误 ----------

export interface SdkErrorView {
  message: string
  next: string
  code: string
}

/** 把接口错误（TerminalApiError）整理成「原因 + 下一步」；服务端的 error / next 文字原样用。 */
export function sdkErrorView(e: { message?: string; code?: string; data?: Record<string, unknown> } | null | undefined): SdkErrorView {
  const data = e?.data ?? {}
  return {
    message: (e?.message || '请求失败').trim(),
    next: typeof data.next === 'string' ? data.next : '',
    code: e?.code ?? '',
  }
}

// ---------- Hub 保管的 Key ----------

export interface HubKeyView {
  tone: Tone
  headline: string
  detail: string
  /** 能不能设置 / 替换（Hub 没有持久的数据目录时不能）。 */
  canSet: boolean
  setLabel: string
  /** 能不能清除（有保存的 Key，哪怕解不开，都能清掉重来）。 */
  canClear: boolean
}

/** Hub 保管的 Key 的状态说明。永远没有 Key 本身，也没有它的任何片段。 */
export function hubKeyView(k: SdkHubKeyView | null | undefined): HubKeyView {
  if (!k) return { tone: 'info', headline: '读取中…', detail: '', canSet: false, setLabel: '保存', canClear: false }
  if (!k.vault_ok) {
    return {
      tone: 'warn',
      headline: '这个 Hub 不能保管 Key',
      detail: '它没有持久的数据目录，没有地方安全地放主密钥。改用主机上的 Key 文件即可（预设的 Key 来源选「主机上的 Key」）。',
      canSet: false,
      setLabel: '保存',
      canClear: k.set,
    }
  }
  if (k.set && !k.readable) {
    return {
      tone: 'bad',
      headline: '已保存，但现在解不开',
      detail: '数据目录里的主密钥文件丢了或被换过。重新设置一次就能恢复（旧的会被覆盖）。',
      canSet: true,
      setLabel: '重新设置',
      canClear: true,
    }
  }
  if (k.set) {
    return { tone: 'ok', headline: '已保存', detail: '界面看不到它，也读不出来；只能替换或清除。', canSet: true, setLabel: '替换', canClear: true }
  }
  return { tone: 'info', headline: '还没有保存', detail: '保存后，Key 来源选「Hub 保管」的预设就不需要在每台主机上放 Key 文件。', canSet: true, setLabel: '保存', canClear: false }
}

/**
 * Hub 保管 Key 的送达方式与取舍（界面与手册同一说法）。注意不能写成「限定本机」：兑换入口不认主机身份，票据上记着的主机只用于审计。
 */
export const HUB_KEY_HOW =
  '运行时 Hub 给主机一张一次性票据（3 分钟内有效；执行模式是「需批准」的主机 13 分钟），垫片凭票据现取 Key、只放内存，不写到主机的磁盘上。Key 在 Hub 的库里是加密保存的（主密钥放在数据目录的文件里），库里没有明文。'
export const HUB_KEY_RISK =
  '取舍：命令下发到垫片取走 Key 之间，票据会出现在主机的进程列表里，同机的其他用户能看到、并可能抢先用掉它（真正的运行会因此失败，不会悄悄换一把 Key）。只在你信任的主机上用「Hub 保管」；想完全避开这个窗口，就让预设的 Key 来源保持「主机上的 Key」。'

/** Key 的形状检查（与服务端 CheckKeyShape 同一口径，再加一条一眼看得出的「带了 NAME= 前缀」）；没问题返回空串。 */
export function keyProblem(raw: string): string {
  const k = raw.trim()
  if (!k) return '请粘贴 Cursor API Key'
  if (utf8Len(k) > 4096) return '太长了（超过 4096 字节），不像一把 Key'
  for (const ch of k) {
    const c = ch.codePointAt(0) ?? 0
    if (c <= 0x20 || c === 0x7f) return '里有空白或控制字符：应该只有 Key 本身（不要带 KEY= 前缀、引号或多行）'
  }
  if (/^[A-Z][A-Z0-9_]{2,}=./.test(k)) return '看起来带了 NAME= 前缀：只要 Key 本身'
  return ''
}

// ---------- Hub 对外地址 ----------

export interface HubAddrView {
  tone: Tone
  headline: string
  detail: string
}

const HUB_SOURCE_LABELS: Record<string, string> = {
  settings: '这里填的地址',
  env: '环境变量 RELAYMESH_PUBLIC_URL',
  oauth: '设置页的「对外地址」',
}

/** 主机访问这个 Hub 用的地址：现在生效的是哪个、从哪来、能不能装垫片、能不能送 Key。 */
export function hubAddrView(a: SdkHubAddr | null | undefined): HubAddrView {
  if (!a) return { tone: 'info', headline: '读取中…', detail: '' }
  if (!a.url) return { tone: 'warn', headline: '还没有可用的地址', detail: a.note || '填一个主机能访问到的 Hub 地址（https://主机名[:端口]）。' }
  const from = HUB_SOURCE_LABELS[a.source] ?? a.source
  const tone: Tone = a.install_ok && a.ticket_ok ? 'ok' : 'warn'
  return { tone, headline: a.url, detail: [`来自${from}`, a.note].filter(Boolean).join('；') }
}

const HOSTNAME_RE = /^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$/
const PATH_RE = /^(\/[A-Za-z0-9._~-]+)*\/?$/
const IPV4_RE = /^\d{1,3}(\.\d{1,3}){3}$/

/** 规整地址用来比较：去空白、去末尾斜杠（服务端保存时也这样）。 */
export function normHubUrl(raw: string): string {
  return raw.trim().replace(/\/+$/, '')
}

/** 「Hub 对外地址」填得对不对（空 = 清除这一项，合法）；没问题返回空串。 */
export function hubUrlProblem(raw: string): string {
  const v = raw.trim()
  if (!v) return ''
  if (utf8Len(v) > 256) return '太长了（上限 256 字节）'
  // 浏览器的 URL 解析会悄悄吃掉地址中间的换行与制表符（服务端不会）：先挡掉，免得界面放行、服务端再拒绝
  if (/[\u0000-\u0020\u007f]/.test(v)) return '地址里不能有空白或控制字符'
  let u: URL
  try {
    u = new URL(v)
  } catch {
    return '要写成 http(s)://主机名[:端口][/路径]'
  }
  if (u.protocol !== 'https:' && u.protocol !== 'http:') return '必须以 https:// 或 http:// 开头'
  if (!u.hostname) return '要写成 http(s)://主机名[:端口][/路径]'
  if (u.username || u.password || u.search || u.hash || /[?#]/.test(v)) return '不要带账号、查询串与片段'
  const host = u.hostname
  const isIP = host.startsWith('[') || IPV4_RE.test(host)
  if (!isIP && !HOSTNAME_RE.test(host)) return '主机名不合法'
  if (u.port !== '' && (!/^\d+$/.test(u.port) || Number(u.port) < 1 || Number(u.port) > 65535)) return '端口不合法'
  if (!PATH_RE.test(u.pathname)) return '路径只能是字母、数字、点、下划线、波浪线与连字符组成的目录'
  return ''
}

/** 用 Key 票据取 Key 需要 https（环回地址上的 http 除外）：这个地址是 http 且不是环回，就提醒一句。 */
export function hubUrlTicketWarning(raw: string): string {
  const v = raw.trim()
  if (!v || hubUrlProblem(v)) return ''
  const u = new URL(v)
  if (u.protocol === 'https:') return ''
  const h = u.hostname.toLowerCase()
  const loopback = h === 'localhost' || h.endsWith('.localhost') || h === '127.0.0.1' || h === '[::1]' || /^127\.\d+\.\d+\.\d+$/.test(h)
  return loopback ? '' : '这是 http 地址：可以用来给主机装垫片，但 Hub 保管的 Key 只会通过 https 地址送达（环回地址除外）。'
}

// ---------- 手动安装垫片的命令 ----------

function shellQuote(s: string): string {
  return `'${s.replace(/'/g, `'\\''`)}'`
}

/**
 * 给人在主机上手动粘贴的安装命令（垫片 + 桥一起装；只想装垫片就在末尾加 --no-bridge）。与 Hub 替主机执行的那条同一个脚本、同一个来源，
 * 只是包进子shell 里——粘进交互式终端时脚本的 exit 不会把终端关掉。hub 是已经规整的 Hub 地址（hubAddrView 的 url）。
 */
export function shimInstallCommand(hub: string): string {
  const base = normHubUrl(hub)
  const script = `${base}/sdk/cursor/install.sh`
  return (
    `( U=${shellQuote(script)}; T="$(mktemp)" && { if command -v curl >/dev/null 2>&1; then curl -fsSL "$U" -o "$T"; else wget -qO "$T" "$U"; fi; } && ` +
    `RELAYMESH_SDK_INSTALL_BASE=${shellQuote(base)} sh "$T"; RC=$?; rm -f "$T"; exit $RC )`
  )
}

// ---------- 设置草稿：下载镜像、自动检测、Hub 对外地址 ----------

export interface MirrorDraft {
  /** 行的稳定编号（v-for 的 key；新行用负数，不会和已保存的混）。 */
  key: number
  name: string
  /** 已保存的镜像：域名（scheme://host）；新行为空。 */
  origin: string
  /** 已保存镜像的前缀里还有路径（读接口只说有没有，从不回显前缀）。 */
  hasPath: boolean
  /** 新前缀：新行必填；已保存的镜像留空 = 沿用原来的前缀（原前缀可能带令牌，从不回显）。 */
  prefix: string
  saved: boolean
  /** 已标记删除（保存时才真正去掉）。 */
  removed: boolean
}

export interface SettingsDraft {
  mirrors: MirrorDraft[]
  detect: SdkDetect
  hubUrl: string
}

let newRowSeq = 0

/** 添加一行空白的新镜像。 */
export function blankMirror(): MirrorDraft {
  newRowSeq -= 1
  return { key: newRowSeq, name: '', origin: '', hasPath: false, prefix: '', saved: false, removed: false }
}

export function mirrorOfView(m: SdkMirrorView, index: number): MirrorDraft {
  return { key: index + 1, name: m.name, origin: m.origin, hasPath: m.has_path, prefix: '', saved: true, removed: false }
}

/** 从已保存的设置得到草稿（编辑从这里开始，「还原」也回到这里）。 */
export function draftOfSettings(s: SdkSettingsView | null | undefined): SettingsDraft {
  return {
    mirrors: (s?.mirrors ?? []).map(mirrorOfView),
    detect: s?.detect === 'off' ? 'off' : 'auto',
    hubUrl: s?.hub_url ?? '',
  }
}

/** 新加的行里名字与前缀都没填：当它不存在（点了「添加」又没写）。 */
const isBlankNew = (m: MirrorDraft) => !m.saved && !m.name.trim() && !m.prefix.trim()

/** 真正会保存的镜像行：没删除、不是空白的新行。 */
export function keptMirrors(d: SettingsDraft): MirrorDraft[] {
  return d.mirrors.filter(m => !m.removed && !isBlankNew(m))
}

const MIRROR_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$/

/** 镜像名填得对不对；没问题返回空串。 */
export function mirrorNameProblem(raw: string): string {
  const n = raw.trim()
  if (!n) return '请写一个名字'
  if (!MIRROR_NAME_RE.test(n)) return '1～32 个字母、数字、点、下划线或连字符，且以字母或数字开头'
  const low = n.toLowerCase()
  if (low === 'github' || low === 'auto') return `不能叫 ${n}（那是保留名）`
  return ''
}

const MIRROR_BAD_SUFFIXES = ['.localhost', '.local', '.internal', '.lan', '.home.arpa', '.localdomain']

/** 镜像前缀填得对不对（https、不带账号 / 查询串 / 片段、不是 IP 或本机 / 内网名字）；没问题返回空串。 */
export function mirrorPrefixProblem(raw: string): string {
  const p = raw.trim()
  if (!p) return '请写前缀（例如 https://镜像域名/）'
  if (utf8Len(p) > 512) return '太长了（上限 512 字节）'
  for (const ch of p) {
    const c = ch.codePointAt(0) ?? 0
    if (c < 0x21 || c === 0x7f || ch === "'" || ch === '"' || ch === '`' || ch === '\\' || ch === '$') return '里有不允许的字符（空白、引号、反斜杠、$ 与控制字符）'
  }
  let u: URL
  try {
    u = new URL(p)
  } catch {
    return '要一个 https 地址，不带账号、查询串与片段'
  }
  if (u.username || u.password || u.search || u.hash || /[?#]/.test(p)) return '要一个 https 地址，不带账号、查询串与片段'
  if (u.protocol !== 'https:') return '必须是 https'
  const host = u.hostname.toLowerCase().replace(/\.$/, '')
  if (!host || host === 'localhost' || host.startsWith('[') || IPV4_RE.test(host) || MIRROR_BAD_SUFFIXES.some(s => host.endsWith(s))) {
    return '指向 IP 地址或本机 / 内网名字，不接受'
  }
  return ''
}

export interface DraftProblems {
  /** 按行（MirrorDraft.key）的问题。 */
  rows: Record<number, { name?: string; prefix?: string }>
  /** 整个清单的问题（条数超限）。 */
  list?: string
  hubUrl?: string
}

/** 草稿里所有一眼看得出的问题：只检查会保存的行（已保存的镜像不改前缀就没有可检查的）。 */
export function settingsProblems(d: SettingsDraft, maxMirrors: number): DraftProblems {
  const out: DraftProblems = { rows: {} }
  const kept = keptMirrors(d)
  const seen = new Set<string>()
  for (const m of kept) {
    const row: { name?: string; prefix?: string } = {}
    if (!m.saved) {
      const np = mirrorNameProblem(m.name)
      if (np) row.name = np
    }
    const low = m.name.trim().toLowerCase()
    if (low) {
      if (seen.has(low) && !row.name) row.name = '镜像名重复了（不分大小写）'
      seen.add(low)
    }
    if (!m.saved) {
      const pp = mirrorPrefixProblem(m.prefix)
      if (pp) row.prefix = pp
    } else if (m.prefix.trim()) {
      const pp = mirrorPrefixProblem(m.prefix)
      if (pp) row.prefix = pp
    }
    if (row.name || row.prefix) out.rows[m.key] = row
  }
  if (maxMirrors > 0 && kept.length > maxMirrors) out.list = `镜像最多 ${maxMirrors} 个，现在是 ${kept.length} 个`
  const hp = hubUrlProblem(d.hubUrl)
  if (hp) out.hubUrl = hp
  return out
}

export function hasProblems(p: DraftProblems): boolean {
  return Object.keys(p.rows).length > 0 || !!p.list || !!p.hubUrl
}

/**
 * 与已保存的设置相比最小的改动（只带真正变了的项）；没有改动返回 null。
 * 镜像清单是整份替换：保留的行不带 prefix（服务端沿用库里同名镜像的前缀），只有新行或改了前缀的行才带。
 */
export function buildPatch(saved: SdkSettingsView | null | undefined, d: SettingsDraft): SdkSettingsPatch | null {
  const patch: SdkSettingsPatch = {}
  const kept = keptMirrors(d)
  const changedMirrors = kept.length !== (saved?.mirrors.length ?? 0) || kept.some(m => !m.saved || m.prefix.trim() !== '') || d.mirrors.some(m => m.saved && m.removed)
  if (changedMirrors) {
    patch.mirrors = kept.map(m => (m.prefix.trim() ? { name: m.name.trim(), prefix: m.prefix.trim() } : { name: m.name.trim() }))
  }
  const savedDetect: SdkDetect = saved?.detect === 'off' ? 'off' : 'auto'
  if (d.detect !== savedDetect) patch.detect = d.detect
  if (normHubUrl(d.hubUrl) !== normHubUrl(saved?.hub_url ?? '')) patch.hub_url = normHubUrl(d.hubUrl)
  return Object.keys(patch).length > 0 ? patch : null
}

/** 草稿相对已保存的设置有没有改动。 */
export function settingsDirty(saved: SdkSettingsView | null | undefined, d: SettingsDraft): boolean {
  return buildPatch(saved, d) !== null
}

/** 状态里最近一次得到结果的时间（给「检测于…」用）；没有就空。 */
export function checkedAtOf(st: Pick<SdkStatusView, 'checked_at'> | null | undefined): string {
  return st?.checked_at ?? ''
}
