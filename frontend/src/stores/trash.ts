// 回收站的列表状态（会话 #292 + 群聊 #321）：归档库的「最近删除」页签读它，删除 / 恢复之后以及收到 SSE 事件时刷新。
// 删除动作本身不在这里：会话的删除在会话 store（trashWorkflow）里——它还要同步清掉本地的会话缓存；群聊的删除由确认框直接调接口。
// 这里只管回收站这两张表，并把它们并成一个按删除时间排序的统一列表（entries）。

import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import {
  groupTrashApi,
  trashApi,
  type GroupTrashItem,
  type GroupTrashRestoreResult,
  type TrashItem,
  type TrashRestoreResult,
} from '../api/trash'
import { mergeTrashEntries } from '../lib/trash'

export const useTrashStore = defineStore('trash', () => {
  /** 回收站里的会话。 */
  const items = ref<TrashItem[]>([])
  /** 回收站里的群聊。 */
  const groupItems = ref<GroupTrashItem[]>([])
  const retentionDays = ref(30)
  /** 是否成功取过一次：页签上的数量要等取到之后才显示，没取到不显示 0（那会是假的）。 */
  const loaded = ref(false)
  const loading = ref(false)
  const error = ref('')

  // 在途合并：刷新期间又来了刷新请求，等这一轮结束后补一轮（事件连发时不会发出一串请求，也不会丢最后一次变化）
  let inflight: Promise<void> | null = null
  let again = false

  /** 会话与群聊并成的统一列表：按删除时间从新到旧。 */
  const entries = computed(() => mergeTrashEntries(items.value, groupItems.value))
  const count = computed(() => entries.value.length)

  async function fetch(): Promise<void> {
    if (inflight) {
      again = true
      return inflight
    }
    loading.value = true
    inflight = (async () => {
      try {
        do {
          again = false
          try {
            // 两张表一起取：任何一个失败整体算失败（保留上一次的数据与数量，不会出现「只有一半」的假列表）
            const [workflows, groups] = await Promise.all([trashApi.list(), groupTrashApi.list()])
            items.value = workflows.items
            groupItems.value = groups.items
            retentionDays.value = workflows.retention_days
            loaded.value = true
            error.value = ''
          } catch (err: unknown) {
            const e = err as { response?: { data?: { error?: string } }; message?: string }
            error.value = e?.response?.data?.error || e?.message || '回收站列表加载失败'
          }
        } while (again)
      } finally {
        loading.value = false
        inflight = null
      }
    })()
    return inflight
  }

  /** 收到 workflow_trashed / workflow_restored / group_trashed / group_restored：取过列表的才跟着刷新（没打开过回收站的页面不必多发请求）。 */
  function onServerEvent(): void {
    if (loaded.value) void fetch()
  }

  /** 恢复会话；成功后本地先摘掉这一条（界面立刻反应），随后以服务端为准再刷新一次。 */
  async function restore(id: number): Promise<TrashRestoreResult> {
    const res = await trashApi.restore(id)
    items.value = items.value.filter(i => i.id !== id)
    void fetch()
    return res
  }

  /** 恢复群聊：同上。恢复后的群仍是已归档状态，被撤销的授权不会还原（结果里列出清单）。 */
  async function restoreGroup(id: number): Promise<GroupTrashRestoreResult> {
    const res = await groupTrashApi.restore(id)
    groupItems.value = groupItems.value.filter(i => i.id !== id)
    void fetch()
    return res
  }

  return { items, groupItems, entries, retentionDays, loaded, loading, error, count, fetch, onServerEvent, restore, restoreGroup }
})
