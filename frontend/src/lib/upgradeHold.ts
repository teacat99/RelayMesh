// 升级前置门的等待时长（#341）：设置页「升级期间请求最多等待」的选项、取值规整与文案。纯函数，便于单测。
//
// 背景：热更新时 Hub 要停一停再起（约 10 秒）。部署了升级前置门的安装里，这期间到达的 MCP / 网页请求不会失败，
// 而是被「按住」，等 Hub 起来后再送达；等满这里设置的时长仍没起来，才回一条「升级中，约 N 秒后再试」。
// 与 Go 端 internal/front 的 DefaultHoldSeconds / MaxHoldSeconds 保持一致（0～120 秒，默认 30，0 = 不等待）。

import type { UpgradeFrontInfo } from '../api/types'

export const UPGRADE_HOLD_DEFAULT_SECONDS = 30
export const UPGRADE_HOLD_MAX_SECONDS = 120
/** 从这个秒数起，说明行会提醒「外层反向代理的读超时要更大」（Nginx / OpenResty 默认读超时 60 秒）。 */
export const UPGRADE_HOLD_PROXY_NOTE_FROM_SECONDS = 45

export interface UpgradeHoldOption {
  value: number
  label: string
  title: string
}

export const UPGRADE_HOLD_OPTIONS: ReadonlyArray<UpgradeHoldOption> = [
  { value: 0, label: '不等待', title: '升级期间的调用立刻收到「升级中」回执' },
  { value: 15, label: '15 秒', title: '最多等 15 秒' },
  { value: 30, label: '30 秒', title: '最多等 30 秒（默认）' },
  { value: 60, label: '1 分钟', title: '最多等 1 分钟' },
  { value: 120, label: '2 分钟', title: '最多等 2 分钟（上限）' },
]

/**
 * 设置里存的值 → 实际生效的秒数。没设过（缺失 / null / 负数 / 非数字）用默认 30 秒，超过上限取上限，小数向下取整。
 * 0 是有效值（不等待、立即回执），不能被当成缺失。
 */
export function effectiveUpgradeHold(v: unknown): number {
  if (typeof v !== 'number' || !Number.isFinite(v) || v < 0) return UPGRADE_HOLD_DEFAULT_SECONDS
  const n = Math.floor(v)
  return n > UPGRADE_HOLD_MAX_SECONDS ? UPGRADE_HOLD_MAX_SECONDS : n
}

/** 用户在输入框里填的内容 → 合法秒数（0～120 的整数）；不合法（空、小数、负数、超上限、带单位的文字）返回 null。 */
export function parseUpgradeHoldInput(raw: unknown): number | null {
  if (typeof raw === 'number') {
    return Number.isInteger(raw) && raw >= 0 && raw <= UPGRADE_HOLD_MAX_SECONDS ? raw : null
  }
  if (typeof raw !== 'string') return null
  const s = raw.trim()
  if (!/^\d{1,4}$/.test(s)) return null
  const n = Number(s)
  return n <= UPGRADE_HOLD_MAX_SECONDS ? n : null
}

/** 秒数的人话写法：0 → 不等待；45 → 45 秒；60 → 1 分钟；90 → 1 分 30 秒。 */
export function formatUpgradeHold(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return '不等待'
  const sec = Math.floor(seconds)
  if (sec < 60) return `${sec} 秒`
  const m = Math.floor(sec / 60)
  const s = sec % 60
  return s === 0 ? `${m} 分钟` : `${m} 分 ${s} 秒`
}

/** 当前选择的一句话解释（卡片里的说明行）。 */
export function upgradeHoldExplain(seconds: number): string {
  if (seconds <= 0) {
    return '升级期间到达的调用不等待，立刻收到「升级中，约 N 秒后再试」的回执（本次调用未执行）。'
  }
  const base = `升级期间到达的调用会先等 Hub 起来再送达，最多等 ${formatUpgradeHold(seconds)}；等满仍没起来才收到「升级中，约 N 秒后再试」。`
  // 前置门在最外层反向代理（Nginx / OpenResty 等）与 Hub 之间：等得比反代的读超时还久，反代会先回 504，前置门的回执就送不到了。
  return seconds >= UPGRADE_HOLD_PROXY_NOTE_FROM_SECONDS
    ? `${base}前面如果还有反向代理，请让它的读超时（Nginx / OpenResty 默认 60 秒）大于这个值，否则反代会先报 504。`
    : base
}

export type UpgradeFrontStatusKind = 'unknown' | 'disabled' | 'pending' | 'synced'

export interface UpgradeFrontStatus {
  kind: UpgradeFrontStatusKind
  text: string
}

/** 前置门状态的一句话说明；info 为 null 表示还没取到（或取失败）。 */
export function upgradeFrontStatus(info: UpgradeFrontInfo | null): UpgradeFrontStatus {
  if (!info) return { kind: 'unknown', text: '正在读取升级前置门的状态…' }
  if (!info.enabled) {
    return {
      kind: 'disabled',
      text: '这个安装没有部署升级前置门：设置会保存，部署后自动生效。没有前置门时，升级那几秒到达的调用会直接得到连接错误。',
    }
  }
  if (!info.synced) {
    return { kind: 'pending', text: '设置已保存，正在同步到升级前置门（几秒内生效）。长时间不变请查看 Hub 日志。' }
  }
  return {
    kind: 'synced',
    text: `升级前置门已读到当前设置：升级期间的请求最多等待 ${formatUpgradeHold(info.hold_seconds)}。`,
  }
}

/** 本地选的值与服务端实际生效的值对不上（保存请求可能没成功）；任何一边还没有数据时不报。 */
export function upgradeHoldMismatch(localSetting: unknown, info: UpgradeFrontInfo | null): boolean {
  if (!info) return false
  return effectiveUpgradeHold(localSetting) !== info.hold_seconds
}
