// Android 原生 Agent（#355）在界面上的说法：怎么认出来、徽标写什么、权限提供者是什么意思、离线时该提醒什么、怎么更新。
//
// Android 上的 Agent 跑在 App 的前台服务里（握手带 env=android），它是 APK 的一部分：升级方式是在手机上装新版 App。
// 所以服务端不对它判断「可升级」、不开升级窗口、不接受 Web 一键升级（internal/terminal 的 fillUpgrade / upgradeTarget），
// 界面这边也相应地不显示升级按钮，改成一句「随 App 更新」。

/** 握手里 env 的取值（与 termproto.EnvAndroid 一致）。 */
export const ENV_ANDROID = 'android'

/** 是不是 Android App 里的 Agent。 */
export function isAndroidHost(h: { env?: string } | null | undefined): boolean {
  return h?.env === ENV_ANDROID
}

interface ProviderText {
  label: string
  title: string
}

const PROVIDERS: Record<string, ProviderText> = {
  native: {
    label: '普通 App 权限',
    title: '命令以这个 App 自己的身份执行：只能访问 App 的私有目录与公共存储，碰不到其他 App 的数据，也不能改系统设置。',
  },
  shizuku: {
    label: 'Shizuku 权限',
    title: '命令经 Shizuku 以 adb shell 的身份执行：权限高于普通 App，但仍低于 root。',
  },
  su: {
    label: 'Root 权限（su）',
    title: '命令经 su 以 root 身份执行：只有已 Root 的设备才有，影响面等同本机最高权限。',
  },
}

/** 权限提供者的说明；没报或不认识时按 native（Android 版 Agent 没有声明时就是普通 App 权限）。 */
export function androidProvider(prov: string | undefined): ProviderText {
  return PROVIDERS[prov ?? ''] ?? PROVIDERS.native!
}

export interface AndroidBadge {
  text: string
  title: string
}

/** 卡片标题行与待启用列表里的「Android」小标签；不是 Android 返回 null。 */
export function androidBadge(h: { env?: string; prov?: string }): AndroidBadge | null {
  if (!isAndroidHost(h)) return null
  const p = androidProvider(h.prov)
  return {
    text: 'Android',
    title: `Android 设备上的原生 Agent（跑在 App 的前台服务里）。权限：${p.label}。${p.title}`,
  }
}

/** 离线时的说明：手机上的 Agent 掉线多半不是 Hub 的问题，而是系统把 App 的后台连接停了，写清楚常见原因与做法。 */
export const ANDROID_OFFLINE_HINT =
  '这台手机上的 Agent 现在没有连着。常见原因：手机关机或没有网络，或系统把 App 的后台连接停掉了——电池优化、厂商的省电 / 自启动管理、通知被关闭导致前台服务降级。' +
  '请在手机上打开 RelayMesh Agent，确认状态是「在线」；想让它长期在线，把它加入电池优化白名单（不受限制），并保持常驻通知可见。'

/** 离线的 Android 主机返回上面那段说明；在线或不是 Android 返回 null。 */
export function androidOfflineHint(h: { env?: string; online?: boolean }): string | null {
  return isAndroidHost(h) && !h.online ? ANDROID_OFFLINE_HINT : null
}

export interface AndroidUpdateNote {
  text: string
  title: string
}

/** 展开详情里版本号后面的一句话：Android 的 Agent 随 App 更新（服务端不提示「可升级」，也没有升级按钮）。 */
export function androidUpdateNote(h: { env?: string }): AndroidUpdateNote | null {
  if (!isAndroidHost(h)) return null
  return {
    text: '随 App 更新',
    title: 'Android 上的 Agent 是 App 的一部分：升级方式是在手机上安装新版 App。服务端不会提示「可升级」，也不能从 Web 升级它。',
  }
}
