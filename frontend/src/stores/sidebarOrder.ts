import { defineStore } from 'pinia'
import { computed, ref, shallowRef } from 'vue'
import { toast } from 'vue-sonner'
import { sidebarOrderApi } from '../api/sidebarOrder'
import { registerConnectHook } from '../lib/connectHooks'
import type { MoveOp, OrderItem } from '../lib/sidebarOrder'
import { SidebarOrderSync } from '../lib/sidebarOrderSync'

/**
 * 侧栏会话的手动顺序（#318）：存在服务端（多设备一致）。这里只把 lib/sidebarOrderSync.ts 的状态机接成响应式，
 * 并在 SSE sidebar_order_updated / 连上之后补取时驱动它；怎么排、怎么移动见 lib/sidebarOrder.ts。
 *
 * active = 手动顺序生效（服务器或本机缓存里有 ≥1 的版本）。否则侧栏继续用旧规则，读到服务器上还没有顺序（升级当天）时
 * 由 AppSidebar 在会话与任务列表都取到之后调用 trySnapshot 写一次初始顺序。
 */
export const useSidebarOrderStore = defineStore('sidebarOrder', () => {
  /** 当前键表（服务器已确认的 + 本地还没保存的乐观移动）。浅响应：几千个字符串不值得逐个代理。 */
  const keys = shallowRef<string[]>([])
  const version = ref(0)
  const loaded = ref(false)
  const unsynced = ref(false)
  const active = computed(() => version.value >= 1)

  let getItems: () => readonly OrderItem[] = () => []
  let loadStarted = false

  const sync = new SidebarOrderSync({
    api: sidebarOrderApi,
    items: () => getItems(),
    storage: typeof localStorage !== 'undefined' ? localStorage : null,
    onState: copyState,
    onError: message => void toast.error(message),
  })

  function copyState() {
    keys.value = sync.keys
    version.value = sync.version
    loaded.value = sync.loaded
    unsynced.value = sync.unsynced
  }
  // 本机缓存里读到的初始状态
  copyState()

  /** 侧栏登记「此刻有哪些条目」（含已归档）：移动、重放、快照、截断都读它。 */
  function bindItems(fn: () => readonly OrderItem[]) {
    getItems = fn
  }

  /** 第一次需要时读一次服务器（之后靠 SSE 事件与连上之后的补取保持新）。 */
  function ensureLoaded() {
    if (loadStarted) return
    loadStarted = true
    void sync.load()
  }

  function move(op: MoveOp): boolean {
    return sync.move(op)
  }

  function trySnapshot(ready: boolean) {
    return sync.trySnapshot(ready)
  }

  /** SSE sidebar_order_updated：别处（别的标签页 / 设备）改了顺序；payload.version 不比本地新的是自己写回的回声。 */
  function onServerEvent(payload?: { version?: number } | null) {
    sync.onServerEvent(typeof payload?.version === 'number' ? payload.version : undefined)
  }

  /** 页面隐藏 / 关闭前尽力把还没保存的移动写出去。 */
  function flush() {
    if (sync.hasPending) void sync.flush()
  }

  // SSE（首次或重连）连上之后补取一次：断线期间的 sidebar_order_updated 没人听见也不会补发。登记即「被用过」。
  registerConnectHook('sidebarOrder', () => sync.load())
  if (typeof window !== 'undefined') {
    window.addEventListener('pagehide', flush)
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'hidden') flush()
    })
  }

  return { keys, version, loaded, unsynced, active, bindItems, ensureLoaded, move, trySnapshot, onServerEvent, flush }
})
