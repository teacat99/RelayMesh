import { validReleaseTag, type CertMode } from './installCommand'

// 接入 Android 手机的安装包（APK）从哪里下载（#414 / #415 一期，用户 #21631、Q365 / Q366）。
//
// 规则与 Agent 的安装命令一致：能让手机放心连上这台服务端的，就由服务端给下载地址；否则去 GitHub。
//   - 服务端证书是「受信任证书」（域名 + 反向代理）、服务端又自带了 APK → 服务端下载：
//     地址是 <服务端地址>/i/<发现窗口票据>/<文件名>，票据随发现窗口生灭（窗口没开就还没有地址）；
//   - 内置 HTTPS 是自签名证书、或只能走明文 HTTP → 去 GitHub：手机的浏览器 / 下载管理器不信任自签名证书，
//     明文下载的安装包也可能被中途篡改（App 装好之后用指纹校验连接，不受影响）；
//   - 服务端没有附带 APK（部署方没有把安装包放进分发目录）→ 去 GitHub。
// 不论哪种，下载页都带「只支持 64 位」「允许安装未知来源应用」的提示；Hub 来源额外给出大小与 SHA-256 供核对。
//
// 这里不碰网络、不读界面状态：输入是 /status 的 install 字段与用户填的服务端地址，输出是要展示的下载项与说明。

/** /status 的 install.android（见 api/terminal.ts 的 AndroidApkView；服务端是 internal/terminal.AndroidApkStatus）。 */
export interface AndroidApk {
  name: string
  size: number
  /** 文件内容的 SHA-256（小写十六进制）。 */
  sha256: string
  /** 包里带的原生库架构，形如 arm64-v8a / x86_64。 */
  abis: string[]
}

/** 通用包：arm64-v8a + x86_64（界面默认推荐）；arm64 精简包：只带 arm64-v8a。与 internal/installer/android_dist.go 的白名单一致。 */
export const APK_UNIVERSAL = 'relaymesh-agent-android-universal.apk'
export const APK_ARM64 = 'relaymesh-agent-android-arm64.apk'
const APK_NAME_RE = /^relaymesh-agent-android-(universal|arm64)\.apk$/
const TICKET_RE = /^[0-9a-f]{32}$/
const SHA256_RE = /^[0-9a-f]{64}$/

/** GitHub 上的 Release 页面（总是存在）；有 Release 标签时下载直链指向该标签上的文件。 */
export const GITHUB_RELEASES_URL = 'https://github.com/teacat99/RelayMesh/releases'

/** 只支持 64 位：32 位 ARM 的老手机没有对应的包（Q366）；系统要求是 Android 8.0（API 26）及以上。 */
export const APK_ARCH_HINT = '只支持 64 位手机（arm64 / x86_64，Android 8.0 及以上）；32 位老手机暂不支持。'
/** 侧载安装的提示。 */
export const APK_INSTALL_HINT = '下载后点开安装；系统提示「不允许安装未知来源应用」时，按提示在设置里给当前使用的浏览器 / 文件管理器放行即可。'
/** 装不上时的排查：多半是手机不是 64 位或系统太旧，不是安装包坏了（安装器提示的文字各厂商不同，这里只列常见的两种）。 */
export const APK_TROUBLE_HINT =
  '装不上（提示「应用未安装」或「与你的设备不兼容」）多半是架构或系统版本不符：手机需要是 64 位（arm64 / x86_64）、系统在 Android 8.0 以上；通用包两种架构都带，精简包只带 arm64。'

/** 一个可下载的安装包。 */
export interface ApkDownload {
  name: string
  /** 「通用包」/「arm64 精简包」。 */
  label: string
  /** 一句话：适合谁。 */
  hint: string
  /** 界面默认推荐（通用包）。 */
  recommended: boolean
  url: string
  /** 只有服务端来源才知道大小与校验和。 */
  size?: number
  sha256?: string
}

/** 为什么没有用服务端自带的来源（只在 kind=github 时有）。 */
export type GithubReason = 'self-signed' | 'plaintext' | 'no-hub-apk'

/** 服务端来源此刻还拿不到下载地址的原因（只在 kind=hub 时可能有）。 */
export type HubWaiting = 'window-closed' | 'ticket-pending' | 'bad-address'

export type ApkSource =
  | {
      kind: 'hub'
      /** 拿得到地址时是通用包在前、arm64 在后；还拿不到（waiting）时为空。 */
      downloads: ApkDownload[]
      waiting: HubWaiting | null
      note: string
      /** 总是可用的后备：GitHub Release 页面。 */
      fallbackUrl: string
    }
  | { kind: 'github'; reason: GithubReason; downloads: ApkDownload[]; note: string; fallbackUrl: string }

export interface ApkSourceInput {
  cert: CertMode
  /** 用户填的服务端地址已经拼成的 URL（buildAndroidConnect().serverUrl）；地址不合法时为空串。 */
  serverUrl: string
  /** /status 的 install；null 表示还没加载。 */
  install: { android?: AndroidApk[]; ticket?: string; version?: string } | null | undefined
  /** 实时的发现窗口状态：票据随窗口失效，不能只信 /status 里缓存的票据。 */
  windowActive: boolean
}

interface VariantInfo {
  label: string
  hint: string
  recommended: boolean
  rank: number
}

const VARIANTS: Record<string, VariantInfo> = {
  [APK_UNIVERSAL]: {
    label: '通用包',
    hint: '推荐：同时带 arm64 与 x86_64，几乎所有 64 位手机、平板和 x86 模拟器都能装',
    recommended: true,
    rank: 0,
  },
  [APK_ARM64]: {
    label: 'arm64 精简包',
    hint: '只带 arm64，体积约小一半；只装在真机（绝大多数手机都是 arm64）时用',
    recommended: false,
    rank: 1,
  },
}

/** 文件大小（十进制 MB，一位小数），与手机下载管理器的写法一致；无效返回空串。 */
export function formatApkSize(bytes: number | undefined): string {
  if (typeof bytes !== 'number' || !Number.isFinite(bytes) || bytes <= 0) return ''
  return `${(bytes / 1_000_000).toFixed(1)} MB`
}

/** 校验服务端给的一条 APK 信息：名字必须在白名单里，大小与校验和必须合法——它们会进到链接与界面，不信任任何字符串。 */
function validApk(a: AndroidApk | null | undefined): a is AndroidApk {
  return (
    !!a &&
    typeof a.name === 'string' &&
    APK_NAME_RE.test(a.name) &&
    typeof a.size === 'number' &&
    Number.isFinite(a.size) &&
    a.size > 0 &&
    typeof a.sha256 === 'string' &&
    SHA256_RE.test(a.sha256)
  )
}

/** 服务端自带、能通过校验的 APK（通用包在前；同名只取第一个）。 */
export function hubApks(install: ApkSourceInput['install']): AndroidApk[] {
  const seen = new Set<string>()
  const out: AndroidApk[] = []
  for (const a of install?.android ?? []) {
    if (!validApk(a) || seen.has(a.name)) continue
    seen.add(a.name)
    out.push(a)
  }
  return out.sort((x, y) => VARIANTS[x.name]!.rank - VARIANTS[y.name]!.rank)
}

/** GitHub 的下载项：知道 Release 标签就直链到该标签上的文件（与服务端同一个版本），否则只给 Releases 页面。 */
function githubDownloads(release: string | null): ApkDownload[] {
  return [APK_UNIVERSAL, APK_ARM64].map(name => {
    const v = VARIANTS[name]!
    return {
      name,
      label: v.label,
      hint: v.hint,
      recommended: v.recommended,
      url: release ? `${GITHUB_RELEASES_URL}/download/${release}/${name}` : GITHUB_RELEASES_URL,
    }
  })
}

function githubNote(reason: GithubReason, release: string | null): string {
  const why: Record<GithubReason, string> = {
    'self-signed': '这台服务端用的是内置 HTTPS 的自签名证书，手机的浏览器和下载管理器不信任它，不能从服务端下载安装包',
    plaintext: '明文 HTTP 不加密，安装包经它下载可能被中途篡改，手机的浏览器也常拦截明文下载',
    'no-hub-apk': '这台服务端没有附带 Android 安装包（需要部署方把 APK 放进分发目录）',
  }
  const where = release
    ? `请从 GitHub Release ${release}（与这台服务端同一个版本）下载；手机需要能访问 GitHub`
    : '请从 GitHub 的 Releases 页面下载最新版本的安装包（这台服务端是开发版或版本未知，没有对应的标签）；手机需要能访问 GitHub'
  return `${why[reason]}，${where}。`
}

/** 决定 APK 从哪里下载；见文件头的规则。 */
export function chooseApkSource(input: ApkSourceInput): ApkSource {
  const release = validReleaseTag(input.install?.version)
  const fallbackUrl = release ? `${GITHUB_RELEASES_URL}/tag/${release}` : GITHUB_RELEASES_URL
  const apks = hubApks(input.install)

  if (input.cert === 'pinned' || input.cert === 'insecure') {
    const reason: GithubReason = input.cert === 'pinned' ? 'self-signed' : 'plaintext'
    return { kind: 'github', reason, downloads: githubDownloads(release), note: githubNote(reason, release), fallbackUrl }
  }
  if (apks.length === 0) {
    return { kind: 'github', reason: 'no-hub-apk', downloads: githubDownloads(release), note: githubNote('no-hub-apk', release), fallbackUrl }
  }

  const waiting = (w: HubWaiting, note: string): ApkSource => ({ kind: 'hub', downloads: [], waiting: w, note, fallbackUrl })
  if (!input.serverUrl) return waiting('bad-address', '先在上面填好手机访问服务端的地址，这里才会生成服务端的下载地址。')
  if (!input.windowActive) {
    return waiting('window-closed', '开启上面的发现窗口后，这里会给出服务端的下载地址（地址里带只在窗口开启期间有效的票据）。')
  }
  const ticket = input.install?.ticket
  if (!ticket || !TICKET_RE.test(ticket)) return waiting('ticket-pending', '正在取得下载票据…')

  const downloads: ApkDownload[] = apks.map(a => {
    const v = VARIANTS[a.name]!
    return {
      name: a.name,
      label: v.label,
      hint: v.hint,
      recommended: v.recommended,
      url: `${input.serverUrl}/i/${ticket}/${a.name}`,
      size: a.size,
      sha256: a.sha256,
    }
  })
  return {
    kind: 'hub',
    downloads,
    waiting: null,
    note: '服务端证书是受信任证书，手机可以直接从这台服务端下载。下载地址里的票据只在发现窗口开启期间有效，请不要转发给他人。',
    fallbackUrl,
  }
}
