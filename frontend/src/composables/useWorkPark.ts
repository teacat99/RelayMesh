import { ref } from 'vue'
import { useWorkItemStore } from '../stores/workItems'
import { workErrorMessage } from '../api/workItems'
import { parkPatch, type ParkInput, type ParkState, type WorkItem } from '../lib/workItems'

/**
 * 「放下任务」的流程（#424）：把任务置「搁置」或「废弃」前先弹出 WorkParkDialog，收齐怎么回来 / 为什么不做了，
 * 确认后一次提交（状态 + 恢复条件 / 结论）。任务页的快捷操作与详情里的状态按钮共用它。
 * 提交失败时对话框留着、把服务端的原因显示在里面；成功才关。
 */
export function useWorkPark() {
  const store = useWorkItemStore()
  const open = ref(false)
  const target = ref<WorkItem | null>(null)
  const initial = ref<ParkState>('shelved')
  const busy = ref(false)
  const error = ref('')

  function start(item: WorkItem, to: ParkState) {
    target.value = item
    initial.value = to
    error.value = ''
    open.value = true
  }

  /** 提交成功返回更新后的任务；失败返回 null（原因在 error 里，对话框不关）。 */
  async function confirm(input: ParkInput): Promise<WorkItem | null> {
    const t = target.value
    if (!t || busy.value) return null
    busy.value = true
    error.value = ''
    try {
      const patch = parkPatch(t, input)
      const updated = await store.patch(t.id, patch)
      open.value = false
      return updated
    } catch (err) {
      error.value = workErrorMessage(err)
      return null
    } finally {
      busy.value = false
    }
  }

  return { open, target, initial, busy, error, start, confirm }
}
