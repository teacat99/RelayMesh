// 把一个 Blob 交给浏览器当文件下载（需要 DOM；纯逻辑放别处，这里不做单测）。
export function saveBlob(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  // 大文件不要立刻回收：部分浏览器在下载真正开始前就撤销地址会得到空文件
  window.setTimeout(() => URL.revokeObjectURL(url), 60_000)
}
