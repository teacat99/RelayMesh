// 设备日志（#427 第二增量）在界面上的说法：什么时候给入口、两个来源各是什么、各种失败该怎么跟人说、一行日志的等级怎么认。
//
// 设备日志是 Android App 里的 Agent 才有的能力：设备所有者在手机上打开「允许 Hub 读取设备日志」之后，Hub 才读得到最近的几行；
// 开关只能在手机上改，Hub 无法替所有者打开。内容只在这次请求期间经过 Hub 的内存，不保存；每次读取都会记进审计（只记谁、来源与行数）。

import type { HostLogSource, HostLogState } from '../../api/terminal'

export interface LogSourceChoice {
  id: HostLogSource
  label: string
  hint: string
}

/** 两个来源：标签与一句说明（说明放在选项卡下面，让人知道这份日志里有什么、没有什么）。 */
export const LOG_SOURCES: ReadonlyArray<LogSourceChoice> = [
  {
    id: 'device',
    label: '设备日志',
    hint: 'App 自己的记录：服务的启停、保活巡检的决定、系统拒绝启动的原因、上一次进程是被谁结束的。写在手机上，进程被杀之前写下的内容不会丢。',
  },
  {
    id: 'agent',
    label: 'Agent 日志',
    hint: 'Agent 库的输出：与 Hub 的连接、握手、重连和会话的记录。',
  },
]

export function logSourceHint(src: HostLogSource): string {
  return LOG_SOURCES.find(s => s.id === src)?.hint ?? ''
}

export interface DeviceLogEntry {
  state: HostLogState
  /** 按钮的悬停说明。 */
  title: string
}

/**
 * 主机卡片上「设备日志…」入口：Agent 自报了能力（log_read 为 on / off）才给；没有能力（桌面主机、旧版本）、不在线（Agent 没有连着，没有自报）都返回 null。
 * 开关没打开时入口仍然给——点开之后会告诉人到手机上哪里打开，比悄悄隐藏更容易找到。
 */
export function deviceLogEntry(h: { log_read?: string; online?: boolean } | null | undefined): DeviceLogEntry | null {
  if (!h?.online) return null
  if (h.log_read === 'on') {
    return { state: 'on', title: '读取这台设备最近的日志（设备所有者已在手机上允许；每次读取都会记入审计）' }
  }
  if (h.log_read === 'off') {
    return { state: 'off', title: '设备所有者还没有在手机上允许 Hub 读取日志：点开查看怎么打开' }
  }
  return null
}

export type DeviceLogErrorKind = 'off' | 'wait' | 'offline' | 'unsupported' | 'error'

export interface DeviceLogError {
  kind: DeviceLogErrorKind
  text: string
  /** kind = wait 时，建议等多少秒再读。 */
  retryAfter?: number
}

/** 关闭状态下的做法说明（界面里按步骤展示）。 */
export const LOG_OFF_STEPS: ReadonlyArray<string> = [
  '在这台手机上打开 RelayMesh Agent。',
  '找到「允许 Hub 读取设备日志」，把它打开。',
  '回到这里点「重试」。',
]

export const LOG_OFF_NOTE =
  '这个开关只能在手机上打开，Hub 无法替你打开；关掉之后立刻失效。打开后 Hub 也只能读到最近的几行，读取记录会显示在手机上的 App 里。'

/** 把读取失败的错误代码翻成人话。code 是服务端的稳定代码，message 是服务端的原话（没有认识的代码时回落到它）。 */
export function deviceLogError(code: string, message: string, retryAfter?: number): DeviceLogError {
  switch (code) {
    case 'log_read_off':
      return { kind: 'off', text: '设备所有者还没有允许 Hub 读取这台设备的日志。' }
    case 'rate_limited': {
      const n = retryAfter && retryAfter > 0 ? Math.ceil(retryAfter) : 5
      return { kind: 'wait', text: `读得太频繁了，${n} 秒后再读。`, retryAfter: n }
    }
    case 'log_busy':
      return { kind: 'wait', text: '这台手机还在处理上一次读取，稍后再读。', retryAfter: 3 }
    case 'host_offline':
      return { kind: 'offline', text: '这台手机现在没有连着 Hub，读不了日志。' }
    case 'log_unsupported':
      return { kind: 'unsupported', text: '这台设备没有提供这个日志来源（旧版本的 App，或这个来源没有配置）。' }
    case 'log_timeout':
      return { kind: 'error', text: '手机没有及时返回日志：它可能在后台被系统限速，打开 App 后再试。' }
    case 'log_read_failed':
      return { kind: 'error', text: '手机读取日志文件失败。' }
    case 'agent_refused':
      return { kind: 'error', text: '手机上的 Agent 不接受这次读取请求，可能是版本不匹配。' }
    case 'log_bad_request':
      return { kind: 'error', text: '读取参数不正确。' }
    case 'timeout':
      return { kind: 'error', text: '请求超时，稍后再试。' }
    case 'network':
      return { kind: 'error', text: '无法连接到服务端，请检查网络。' }
  }
  return { kind: 'error', text: message || '读取失败。' }
}

export type LogLevel = 'E' | 'W' | 'I' | 'D' | 'V' | ''

// 设备日志的行首：`MM-dd HH:mm:ss.SSS L/标签: …`（L 是等级）；Agent 日志是 Go 的标准格式，没有等级。
const LEVEL_RE = /^\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)? ([VDIWEF])\//

/** 一行日志的等级（认不出返回空串）：F 当 E 处理。 */
export function logLevel(line: string): LogLevel {
  const m = LEVEL_RE.exec(line)
  if (!m) return ''
  return m[1] === 'F' ? 'E' : (m[1] as LogLevel)
}

/** 等级对应的文字颜色类；无等级的用默认色。 */
export function logLevelClass(level: LogLevel): string {
  switch (level) {
    case 'E':
      return 'text-destructive'
    case 'W':
      return 'text-amber-600 dark:text-amber-400'
    case 'D':
    case 'V':
      return 'text-muted-foreground'
  }
  return ''
}

/** 设备时钟的读取时刻（HH:mm:ss，本地时区）；没有或不合理返回空串。 */
export function logReadAt(at: number | undefined): string {
  if (!at || !Number.isFinite(at) || at <= 0) return ''
  const d = new Date(at)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

/** 复制用的纯文本：每行一条。 */
export function logCopyText(lines: ReadonlyArray<string>): string {
  return lines.join('\n')
}

/** 结果下方那行小字：行数、来源、读取时刻与「更早的内容没有显示」。 */
export function logMetaText(v: { lines: ReadonlyArray<string>; truncated: boolean; at: number }): string {
  const parts = [`最近 ${v.lines.length} 行`]
  if (v.truncated) parts.push('更早的内容没有显示')
  const t = logReadAt(v.at)
  if (t) parts.push(`设备时钟 ${t}`)
  return parts.join(' · ')
}
