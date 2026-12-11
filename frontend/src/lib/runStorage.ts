// 模型运行记录的「存储与保护」：设置页展示用的纯函数（条数与上限、已加密条数、加密状态与密钥保管提示）。
// 服务端的值来自环境变量与数据库统计，界面只读；这里只负责把它们说成人话，不做任何判断以外的事。

import type { RecEncCoverageView, RecordEncryptionView, RunUsageView } from '@/api/terminal'

export type Tone = 'ok' | 'warn' | 'muted'

export interface EncryptionSummary {
  tone: Tone
  /** 徽标上的短文案。 */
  badge: string
  /** 一两句话的说明。 */
  detail: string
}

/** 千分位分隔的条数（100000 → 100,000）。 */
export function fmtCount(n: number): string {
  return Math.trunc(n).toLocaleString('en-US')
}

/** 「库里现在有多少条」一行：带上限与进行中的条数；统计失败时如实说明。 */
export function usageLine(usage: RunUsageView | undefined, runMax: number): string {
  if (!usage) return '暂时无法统计'
  const cap = runMax > 0 ? `上限 ${fmtCount(runMax)} 条` : '不限条数'
  const active = usage.active > 0 ? `，其中 ${fmtCount(usage.active)} 条进行中或待批准` : ''
  return `${fmtCount(usage.total)} 条（${cap}）${active}`
}

/** 条数上限的清理规则说明。 */
export function capRule(runMax: number, runDays: number): string {
  if (runMax > 0) {
    return `超过 ${fmtCount(runMax)} 条时，每天的清理会先删最旧的已结束记录；进行中与待批准的永远不删。另外仍按 ${runDays} 天的保留期清理。`
  }
  return `不限条数，只按 ${runDays} 天的保留期清理。想给条数封顶，设置环境变量 RELAYMESH_TERMINAL_RUN_MAX。`
}

/** 最早一条记录的时间（本地时区，精确到分钟）；没有或无法解析时给「—」。 */
export function oldestLine(usage: RunUsageView | undefined): string {
  if (!usage?.oldest) return '—'
  const d = new Date(usage.oldest)
  if (Number.isNaN(d.getTime())) return '—'
  const p2 = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p2(d.getMonth() + 1)}-${p2(d.getDate())} ${p2(d.getHours())}:${p2(d.getMinutes())}`
}

/** 「已加密多少条」一行；开启加密之前写入的记录不会被改写，所以新旧混在一起是正常的。 */
export function sealedLine(usage: RunUsageView | undefined, enc: RecordEncryptionView): string {
  if (!usage) return '暂时无法统计'
  if (usage.total === 0) return '还没有运行记录'
  if (usage.sealed === 0) {
    return enc.state === 'active'
      ? '现有记录都是明文（开启加密之前写入的，不会被改写）；之后新写入的会加密'
      : '没有已加密的记录'
  }
  if (usage.sealed >= usage.total) return `全部 ${fmtCount(usage.total)} 条已加密`
  return `${fmtCount(usage.sealed)} 条已加密，${fmtCount(usage.total - usage.sealed)} 条是明文（开启加密之前写入的，不会被改写）`
}

function sourceText(enc: RecordEncryptionView): string {
  if (enc.source === 'env') return '环境变量 RELAYMESH_RECORD_KEY'
  if (enc.source === 'file') return `数据目录下的文件 ${enc.file || 'keys/records.key'}`
  return '无'
}

/** 加密状态的徽标与说明。sealed 是库里已加密的条数（用来区分「关了但旧记录还能读」与「密钥丢了」）。 */
export function summarizeEncryption(enc: RecordEncryptionView, sealed: number): EncryptionSummary {
  switch (enc.state) {
    case 'active': {
      const base = `新写入的运行记录会加密保存（命令、说明、目录、输出预览）。密钥来源：${sourceText(enc)}；指纹 ${enc.key_id}。`
      if (enc.seal_failures > 0) {
        return {
          tone: 'warn',
          badge: '已开启，但有加密失败',
          detail: `${base}自启动以来有 ${fmtCount(enc.seal_failures)} 次加密失败、已退回明文保存，请查看服务端日志。`,
        }
      }
      return { tone: 'ok', badge: '已开启', detail: base }
    }
    case 'no_key':
      return {
        tone: 'warn',
        badge: '已开启，但没有可用密钥',
        detail: `新写入的运行记录暂时仍是明文。${enc.error ? `${enc.error}。` : ''}请设置环境变量 RELAYMESH_RECORD_KEY（base64 编码的 32 字节），或让服务端有可写的数据目录，然后重启服务。`,
      }
    case 'key_error':
      return {
        tone: 'warn',
        badge: '密钥无效',
        detail: `${enc.error || '密钥格式不对'}。新写入的运行记录暂时仍是明文，已加密的记录也读不出来。请修复密钥后重启服务；不要用新密钥覆盖旧密钥，否则已加密的记录永久无法解开。`,
      }
    default:
      break
  }
  // state === 'off'：开关关着。
  if (enc.error) {
    return {
      tone: 'warn',
      badge: '已关闭，但密钥无效',
      detail: `${enc.error}。新写入的记录是明文；此前加密的记录需要有效的密钥才能读出来。`,
    }
  }
  if (sealed > 0 && !enc.key_id) {
    return {
      tone: 'warn',
      badge: '已关闭，且密钥缺失',
      detail: `库里有 ${fmtCount(sealed)} 条已加密的运行记录，但现在没有密钥，它们暂时显示为「无法解开」。把原来的密钥放回（环境变量 RELAYMESH_RECORD_KEY 或数据目录下的 keys/records.key）并重启服务即可恢复。`,
    }
  }
  if (sealed > 0) {
    return {
      tone: 'muted',
      badge: '已关闭（旧记录仍可读）',
      detail: `新写入的记录是明文；此前加密的 ${fmtCount(sealed)} 条仍能读出来，因为密钥（指纹 ${enc.key_id}）还在。`,
    }
  }
  // 新版 Hub 可以在设置页里直接切换（状态里带 overridden）；旧版只能改环境变量再重启。
  const how =
    typeof enc.overridden === 'boolean'
      ? '需要时在下面的「记录加密开关」里开启，不用重启服务'
      : '需要时把环境变量 RELAYMESH_RECORD_ENCRYPT 设为 on 后重启服务'
  return {
    tone: 'muted',
    badge: '未开启',
    detail: `命令、说明、目录与输出预览目前以明文保存在服务端数据库里。${how}；它只影响之后写入的记录。`,
  }
}

/** 密钥保管提示：密钥不在数据库文件里，备份时要另外保管；没有密钥时不显示。 */
export function keyCustodyHint(enc: RecordEncryptionView): string {
  if (enc.source === 'file') {
    return `密钥文件在数据目录的 ${enc.file || 'keys/records.key'}，不在数据库文件里：只备份数据库（含部署回滚点）不会带上它。请另外保管一份；丢失后已加密的记录永久无法解开。`
  }
  if (enc.source === 'env') {
    return '密钥来自环境变量 RELAYMESH_RECORD_KEY，请自行保管；丢失后已加密的记录永久无法解开。'
  }
  return ''
}

export interface HostCoverageSummary {
  tone: Tone
  /** 徽标上的短文案。 */
  badge: string
  /** 一两句话的说明。 */
  detail: string
}

/**
 * 终端会话记录与模型命令输出在主机一侧的加密覆盖（#329 第 2 期）：Hub 把公钥下发给每台在线主机，只有升级过的 Agent 认得它；
 * 没升级的主机照旧写明文。两类数据共用同一把公钥、同一个主机开关，数量如实摆出来，让人知道还有哪些主机没被保护到
 * （升级之后自动加密，不需要任何设置）。
 */
export function summarizeHostCoverage(c: RecEncCoverageView): HostCoverageSummary {
  if (c.online <= 0) {
    return { tone: 'muted', badge: '没有在线主机', detail: '当前没有在线主机。主机上线后，升级过的主机会按 Hub 的公钥加密新写入的会话记录与命令输出。' }
  }
  if (c.unsupported <= 0) {
    return {
      tone: 'ok',
      badge: `${fmtCount(c.enabled)}/${fmtCount(c.online)} 台已启用`,
      detail: `全部 ${fmtCount(c.online)} 台在线主机都在加密新写入的会话记录与命令输出。`,
    }
  }
  return {
    tone: 'warn',
    badge: `${fmtCount(c.enabled)}/${fmtCount(c.online)} 台已启用`,
    detail: `${fmtCount(c.online)} 台在线主机中，${fmtCount(c.enabled)} 台已在加密新写入的会话记录与命令输出；${fmtCount(c.unsupported)} 台的 Agent 还没升级，它们的新记录与新命令输出仍是明文。升级后会自动加密，不需要任何设置。`,
  }
}

/** 徽标的配色类名（与记录与保留面板里其它徽标一致）。 */
export function toneClass(tone: Tone): string {
  switch (tone) {
    case 'ok':
      return 'bg-primary/10 border border-primary/30 text-primary'
    case 'warn':
      return 'bg-amber-500/10 border border-amber-500/30 text-amber-500'
    default:
      return 'bg-muted/60 border border-border text-muted-foreground'
  }
}
