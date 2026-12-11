import type { AutoUpgradeMode, HostView } from '../../api/terminal'
import { AUTO_UPGRADE_SWITCH_PLACE, autoUpgradeModeText } from './autoUpgrade'

// 主机卡片「自动升级…」对话框的纯逻辑（#362）。对话框要回答四件事：
//   ① 这台主机现在是什么模式？ ② 我能在这里改吗，不能的话怎么办？ ③ 改了会发生什么？ ④ 为什么暂时没动静（总闸 / 没有回答 / 被拒绝）？
// 信任边界（用户 Q294 / Q299 拍板）：Web 上只能改「模式」；时间段、信任公钥、空闲条件仍只在主机上改；
// 静默升级始终要求发布签名并在主机上验签通过；主机所有者随时可以在主机上 disable 收回。

/** 对话框的四种形态：remote 可以在这里改；host-only 支持自动升级但只能在主机上设置；unsupported 这个 Agent 没有自动升级能力；offline 不在线。 */
export type AutoDialogKind = 'remote' | 'host-only' | 'unsupported' | 'offline'

export type AutoDialogHost = Pick<HostView, 'online' | 'auto_upgrade' | 'auto_upgrade_remote'>

export function autoDialogKind(h: AutoDialogHost): AutoDialogKind {
  // 能力声明只在 Agent 在线时才有意义：离线主机卡片上的 auto_upgrade 是上次握手的残留，不能据此让人去点。
  if (!h.online) return 'offline'
  if (h.auto_upgrade === undefined) return 'unsupported'
  return h.auto_upgrade_remote ? 'remote' : 'host-only'
}

export interface AutoModeChoice {
  id: AutoUpgradeMode
  label: string
  hint: string
}

export const AUTO_MODE_CHOICES: readonly AutoModeChoice[] = [
  { id: 'off', label: '关闭', hint: '不检查新版本，也不会自己升级；需要时仍可以手动升级。' },
  { id: 'notify', label: '提示新版本', hint: 'Agent 定期问服务端有没有新版本，只在日志与主机卡片上提示，不下载、不升级。' },
  {
    id: 'silent',
    label: '静默升级',
    hint: '服务端有带发布签名的新版本时，Agent 自己下载、验证校验值与签名后升级，新版本连不上服务端会自动还原；没有签名或签名不对的版本一律不安装。',
  },
]

/** 在这里能改什么、不能改什么：写在对话框里，免得人以为 Web 能替主机做所有决定。 */
export const REMOTE_SCOPE_NOTE =
  '这里只改「模式」。允许升级的时间段、信任的发布公钥、空闲条件这些细节只能在主机上改；静默升级始终要求新版本带发布签名、并在主机上验签通过才会安装。' +
  '主机所有者随时可以在主机上执行 relaymesh-agent auto-upgrade disable 收回。'

/** 一句话：这台主机现在的模式（对话框顶部）。 */
export function autoCurrentSentence(mode: AutoUpgradeMode | undefined): string {
  if (mode === 'notify') return '当前模式：提示新版本（只提醒，不下载、不升级）。'
  if (mode === 'silent') return '当前模式：静默升级（发现带签名的新版本后自己升级）。'
  if (mode === 'off') return '当前模式：关闭（这台主机不检查新版本）。'
  return ''
}

/** 切换到 silent 之前要多确认一步的说明：这是把「无人值守运行服务端分发的新程序」交出去的方向。 */
export const SILENT_CONFIRM_TEXT =
  '静默升级会让这台主机在无人值守时自己升级：发现服务端有带发布签名的新版本，就下载、验证、替换并重启 Agent。' +
  '新版本连不上服务端会自动还原；有会话由独立守护进程托管的主机，会话不受影响。确定要把它设为静默升级吗？'

export interface GateNotice {
  tone: 'warn' | 'muted'
  text: string
}

/**
 * 服务端总闸的提醒。总闸是独立于主机设置的另一层：关着时，Hub 不回答任何检查、不批准任何升级——
 * 所以设置成功了也不会有动静，必须在对话框里说清楚，免得人以为坏了。
 * mode 是这台主机现在（或刚刚设成）的模式。
 */
export function gateNotice(gate: boolean | undefined, mode: AutoUpgradeMode | undefined): GateNotice | null {
  if (gate !== false) return null
  if (mode === 'notify' || mode === 'silent') {
    return {
      tone: 'warn',
      text: `服务端的「Agent 自动升级」总闸现在是关着的：主机虽然设成了${autoUpgradeModeText(mode)}模式，但在总闸打开之前，服务端不会回答它的检查、也不会批准升级。总闸在「${AUTO_UPGRADE_SWITCH_PLACE}」里打开。`,
    }
  }
  return {
    tone: 'muted',
    text: `服务端的「Agent 自动升级」总闸现在是关着的。设成提示或静默之后，还需要在「${AUTO_UPGRADE_SWITCH_PLACE}」里打开总闸，服务端才会回答检查、批准升级。`,
  }
}

/** Agent 拒绝设置时回执里的原因代码（与 termproto 的 AutoSet* 常量一致）。 */
export type AutoRefusalReason = 'not_supported' | 'bad_mode' | 'broken_file' | 'broken_config' | 'no_keys' | 'write_failed'

const SILENT_WITH_KEY_COMMAND = 'relaymesh-agent auto-upgrade enable --mode silent --trust-key rmpub1:<公钥>'

/**
 * 把一次失败的设置请求说成人话。服务端给的说明（msg）对大多数错误已经够用（不在线 / 已有设置在进行 / 超时……），
 * 这里只对 Agent 的「拒绝」按原因补充下一步该怎么做，其余原样返回。
 */
export function autoSetErrorText(code: string, reason: string | undefined, msg: string): string {
  if (code !== 'refused') return msg
  switch (reason as AutoRefusalReason | undefined) {
    case 'no_keys':
      return `这台主机上的 Agent 没有任何可信的发布公钥（自行编译的版本不内置公钥），静默升级无法验证新版本，所以拒绝开启。要开启请在主机上执行：${SILENT_WITH_KEY_COMMAND}。`
    case 'broken_file':
      return '主机上的自动升级同意文件读不懂（可能被手工改坏了）。Agent 不会在不知道原先设置的情况下覆盖它：请在主机上执行 relaymesh-agent auto-upgrade status 查看，修好或删除该文件后再试。'
    case 'broken_config':
      return '主机上自动升级的其他设置（时间段、信任公钥、空闲条件）有问题，静默升级无法在此基础上开启：请在主机上执行 relaymesh-agent auto-upgrade status 查看并修正。'
    case 'not_supported':
      return '这台主机上的 Agent 不接受远程设置（需要是 Linux 上由 systemd 管理的常驻服务）。请在主机上执行命令来设置。'
    case 'write_failed':
      return 'Agent 没能把设置写到主机上（数据目录不可写、磁盘已满？），模式没有改变。请查看这台主机上 Agent 的日志。'
    default:
      return msg
  }
}

export interface HostCommand {
  label: string
  command: string
}

/** 支持自动升级、但还不能被远程设置的 Agent（较早的版本）：只能在主机上设置，这里给出命令（界面只说明，不替主人执行）。 */
export const HOST_ONLY_COMMANDS: readonly HostCommand[] = [
  { label: '提示新版本', command: 'relaymesh-agent auto-upgrade enable --mode notify' },
  { label: '静默升级', command: 'relaymesh-agent auto-upgrade enable --mode silent' },
  { label: '关闭', command: 'relaymesh-agent auto-upgrade disable' },
  { label: '查看现状', command: 'relaymesh-agent auto-upgrade status' },
]

/** 不是「可以设置」的三种形态各自的一段说明。remote 形态没有（它直接给设置按钮）。 */
export function autoDialogExplain(kind: AutoDialogKind): string {
  switch (kind) {
    case 'offline':
      return '这台主机的 Agent 现在不在线：自动升级的模式由 Agent 写在主机上，需要它在线才能设置。主机上线之后再来。'
    case 'unsupported':
      return (
        '这台主机上的 Agent 没有声明自动升级能力：版本较旧、以前台方式运行，或所在系统暂不支持' +
        '（目前只有 Linux 上由 systemd 管理的常驻服务支持；没有 systemd、由 Agent 自带的看护管理常驻服务的主机，自动升级尚未开放）。' +
        '如果是版本较旧，用「升级 Agent…」升级一次之后，才能在这里设置。'
      )
    case 'host-only':
      return (
        '这台主机上的 Agent 支持自动升级，但模式只能在主机上设置：需要在主机上以运行 Agent 的身份执行命令。' +
        '有两种情况会这样：Agent 版本较早（升级 Agent 之后就可以在这里设置）；或这台主机没有 systemd、由 Agent 自带的看护管理常驻服务' +
        '（这类主机的模式一直只能在主机上设置，而且可能只支持「提示新版本」，静默升级会被主机拒绝并说明原因）。'
      )
    default:
      return ''
  }
}
