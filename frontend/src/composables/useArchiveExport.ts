// 项目归档的网页导出（#270 / #306）：项目页「导出归档」与设置页「备份与导出」共用同一套流程，避免两处各写一份。
// 服务端边打包边发送，总长事先不知道，进度只能报「已收到多少字节」；离开页面时取消请求，免得之后又弹出一个下载。
import { onBeforeUnmount, ref } from 'vue'
import { toast } from 'vue-sonner'
import { projectErrorMessage, projectsApi } from '@/api/projects'
import { exportDoneText } from '@/lib/archiveExport'
import { saveBlob } from '@/lib/saveBlob'

export function useArchiveExport() {
  const exporting = ref(false)
  const exportedBytes = ref(0)
  /** 最近一次成功导出：文件名与大小（给页面写一行「刚导出了什么」）。 */
  const lastDone = ref<{ projectId: number; filename: string; bytes: number } | null>(null)
  let ctl: AbortController | null = null

  /** 导出一个项目；成功返回 true。正在导出时直接忽略（同一时刻 Hub 只允许一个导出在读库）。 */
  async function run(projectId: number): Promise<boolean> {
    if (exporting.value) return false
    exporting.value = true
    exportedBytes.value = 0
    const mine = new AbortController()
    ctl = mine
    try {
      const { blob, filename } = await projectsApi.exportArchive(projectId, {
        signal: mine.signal,
        onProgress: n => {
          exportedBytes.value = n
        },
      })
      if (mine.signal.aborted) return false
      saveBlob(blob, filename)
      lastDone.value = { projectId, filename, bytes: blob.size }
      toast.success(exportDoneText(filename, blob.size))
      return true
    } catch (e) {
      if (mine.signal.aborted) return false
      toast.error(projectErrorMessage(e, '导出归档失败'))
      return false
    } finally {
      if (ctl === mine) ctl = null
      exporting.value = false
    }
  }

  onBeforeUnmount(() => ctl?.abort())

  return { exporting, exportedBytes, lastDone, run }
}
