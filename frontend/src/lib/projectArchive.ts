// 项目归档导出（#270）的前端纯逻辑：下载文件名、进度文案、错误体解析。
// 不依赖 Vue / DOM，方便单测（lib/projectArchive.test.ts）。

/** 从 Content-Disposition 里取下载文件名；取不到、或带路径分隔符 / 上级目录等不安全内容时返回 fallback。 */
export function archiveFilename(disposition: string | null | undefined, fallback: string): string {
  if (!disposition) return fallback
  const m = /filename\*?=(?:UTF-8'')?"?([^";]+)"?/i.exec(disposition)
  if (!m) return fallback
  let name = m[1].trim()
  try {
    name = decodeURIComponent(name)
  } catch {
    // 不是百分号编码：按原样用
  }
  if (!name || /[\\/\u0000-\u001f]/.test(name) || name.includes('..') || name.startsWith('.')) return fallback
  return name
}

/** 已接收字节数的文案。归档是边打包边发送的，总长事先不知道，所以只报「已收到多少」。 */
export function archiveProgressText(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 KB'
  if (bytes < 1024 * 1024) return `${Math.max(1, Math.round(bytes / 1024))} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

/**
 * 导出请求按二进制（Blob）接收，出错时 Hub 的 JSON 错误体也是 Blob：还原成对象，交给统一的错误转换取出那句话。
 * 不是 Blob（或解不出 JSON）原样返回 / 返回空对象。
 */
export async function decodeBlobErrorBody(data: unknown): Promise<unknown> {
  if (typeof Blob === 'undefined' || !(data instanceof Blob)) return data
  try {
    return JSON.parse(await data.text())
  } catch {
    return {}
  }
}
