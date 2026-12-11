import { PIN_RE, buildServerUrl, isLoopbackHost, normalizeHost, type CertMode } from './installCommand'

// 接入 Android 手机 / 平板（#355）：手机上没有 shell，也不会去执行一条安装命令——App 里只需要填「服务端地址」，
// 内置 HTTPS（自签名）时再填证书指纹。这里生成的是一行可以复制到手机上粘贴的「接入信息」，写法与安装命令里的参数一致
// （--server / --pin / --insecure），App 的「粘贴接入信息」只认这三项，别的一概忽略，更不会执行它，也不会保存任何票据。

export interface AndroidConnectInput {
  cert: CertMode
  host: string
  /** 端口的原始输入；空串表示用协议的默认端口。 */
  port: string
  /** 内置 HTTPS 的证书指纹（sha256:<64 位小写十六进制>）；只有 cert === 'pinned' 时用。 */
  pin: string
}

export interface AndroidConnectOutput {
  ok: boolean
  /** 在手机 App 里粘贴的一行：--server <地址> [--pin sha256:…] [--insecure]；不 ok 时为空串。 */
  text: string
  /** 服务端地址（手机上要填的 URL）；主机名不合法时为空串。 */
  serverUrl: string
  errors: string[]
  warnings: string[]
}

function parsePort(raw: string): number | null | 'invalid' {
  const t = raw.trim()
  if (t === '') return null
  if (!/^\d{1,5}$/.test(t)) return 'invalid'
  const n = Number(t)
  return n >= 1 && n <= 65535 ? n : 'invalid'
}

export function buildAndroidConnect(input: AndroidConnectInput): AndroidConnectOutput {
  const errors: string[] = []
  const warnings: string[] = []
  const fail = (serverUrl = ''): AndroidConnectOutput => ({ ok: false, text: '', serverUrl, errors, warnings })

  const host = normalizeHost(input.host)
  if (!host) errors.push('服务端的主机名或 IP 不合法：请填手机能访问到的地址（局域网 IP 或域名）')
  const port = parsePort(input.port)
  if (port === 'invalid') errors.push('端口应是 1–65535 之间的数字，留空则用默认端口')
  if (input.cert === 'pinned' && !PIN_RE.test(input.pin)) {
    errors.push('服务端没有提供内置 HTTPS 的证书指纹：请改选「受信任证书」，或重启服务端后再试')
  }
  if (errors.length > 0 || !host || port === 'invalid') return fail()

  const serverUrl = buildServerUrl(input.cert, host, port)
  if (isLoopbackHost(host)) {
    warnings.push('这是本机回环地址，手机无法通过它连接到服务端；请改成局域网 IP 或域名')
  }
  if (input.cert === 'insecure') {
    warnings.push('明文 http:// 连接不加密也不校验服务端身份，只应在你完全控制的内网中使用；App 里要同时勾选「允许明文连接」')
  }

  const parts = [`--server ${serverUrl}`]
  if (input.cert === 'pinned') parts.push(`--pin ${input.pin}`)
  if (input.cert === 'insecure') parts.push('--insecure')
  return { ok: true, text: parts.join(' '), serverUrl, errors, warnings }
}
