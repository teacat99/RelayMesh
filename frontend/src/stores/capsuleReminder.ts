import { defineStore } from 'pinia'
import { ref } from 'vue'
import { toast } from 'vue-sonner'
import { capsuleReminderApi, type CapsuleContext } from '../api/capsuleReminder'
import { notifyErrorMessage } from '../api/notify'
import { nudgeMessage, type CapsuleReminderView, type SnoozeOption } from '../lib/capsuleReminder'
import type { CapsuleOverride } from '../lib/capsuleSettings'
import { useNotifyPrefsStore } from './notifyPrefs'

/** 会话页正在看的那个会话：兜底每隔多久重取一次判定（平时靠 SSE 的 capsule_reminder_changed，这只是防掉线的保险）。 */
const WATCH_REFRESH_MS = 3 * 60_000
/** 设置页的实时清单：打开期间每隔多久刷新一次（清单里有「到时间自然到点」的变化，没有事件）。 */
const LIST_REFRESH_MS = 60_000
/** 合并连续的 SSE 事件（一次操作会同时触发 capsule_reminder_changed 与 notify_prefs_updated）。 */
const EVENT_DEBOUNCE_MS = 150

/**
 * 恢复胶囊主动提醒（#348）在界面里的状态：会话页黄条（只关心正在看的那个会话）与设置页的实时清单。
 * 判定一律由服务端算（Decide）；这里只负责取、缓存、在服务端通知有变化时重取，以及「提醒智能体 / 稍后 / 单独设置」几个动作。
 * 全局配置本身在 notifyPrefs store（它随通知偏好一起读写）。
 */
export const useCapsuleReminderStore = defineStore('capsuleReminder', () => {
  const notifyPrefs = useNotifyPrefsStore()

  function ctx(): CapsuleContext {
    const p = notifyPrefs.prefs
    return { defaults: p.capsule_defaults, limits: p.capsule_limits }
  }

  /** 每个会话正在进行的动作（防止连点）。 */
  const busy = ref<Record<string, boolean>>({})
  function setBusy(wf: string, on: boolean) {
    const next = { ...busy.value }
    if (on) next[wf] = true
    else delete next[wf]
    busy.value = next
  }

  // —— 会话页黄条 ——

  const views = ref<Record<string, CapsuleReminderView>>({})
  const watched = ref('')
  let watchTimer: number | null = null
  let watchDebounce: number | null = null
  /** 每个会话最近一次发起的读取序号：晚发起的先回来时，丢弃更早发起、后到的旧响应。 */
  const latest = new Map<string, number>()
  let seq = 0

  function barView(wf: string): CapsuleReminderView | null {
    return views.value[wf] ?? null
  }

  function put(wf: string, v: CapsuleReminderView | null) {
    const next = { ...views.value }
    if (v) next[wf] = v
    else delete next[wf]
    views.value = next
  }

  /** 取这个会话此刻的判定；后台刷新失败只记日志，不打扰用户（黄条保持上一次的样子，下次事件或兜底刷新再试）。 */
  async function refresh(wf: string) {
    if (!wf) return
    const mine = ++seq
    latest.set(wf, mine)
    try {
      const res = await capsuleReminderApi.get(wf, ctx())
      if (latest.get(wf) !== mine) return
      put(wf, res.reminder)
    } catch (err) {
      console.warn('[capsule] 读取恢复胶囊提醒状态失败', notifyErrorMessage(err))
    }
  }

  function clearWatchTimer() {
    if (watchTimer !== null) {
      window.clearInterval(watchTimer)
      watchTimer = null
    }
  }

  /**
   * 会话页告诉这里「现在正在看 wf，这个会话的有效配置会 / 不会打开黄条」。
   * 不会打开（默认配置）就什么都不取、也不留缓存——默认配置下打开任何会话都是零请求。
   */
  function track(wf: string, eligible: boolean) {
    clearWatchTimer()
    const prev = watched.value
    if (prev && prev !== wf) put(prev, null) // 离开的会话：丢掉缓存，回来时重取（避免显示陈旧的黄条）
    if (!wf || !eligible) {
      watched.value = ''
      if (wf) put(wf, null)
      return
    }
    watched.value = wf
    void refresh(wf)
    watchTimer = window.setInterval(() => {
      if (!document.hidden) void refresh(wf)
    }, WATCH_REFRESH_MS)
  }

  /** 点「提醒智能体」：把提醒作为用户的追加指令交给这个会话的智能体；成功后黄条会先收起一个冷却周期。 */
  async function nudge(wf: string): Promise<boolean> {
    if (!wf || busy.value[wf]) return false
    setBusy(wf, true)
    try {
      const res = await capsuleReminderApi.nudge(wf, ctx())
      if (res.reminder) put(wf, res.reminder)
      else void refresh(wf)
      toast.success(nudgeMessage(res.delivered))
      return true
    } catch (err) {
      toast.error(`提醒智能体失败：${notifyErrorMessage(err)}`)
      return false
    } finally {
      setBusy(wf, false)
    }
  }

  /** 稍后提醒 / 今天不再提醒。 */
  async function snooze(wf: string, opt: SnoozeOption): Promise<boolean> {
    if (!wf || busy.value[wf]) return false
    setBusy(wf, true)
    try {
      const res = await capsuleReminderApi.snooze(wf, opt, ctx())
      if (res.reminder) put(wf, res.reminder)
      else void refresh(wf)
      toast.success(opt.minutes === null ? '今天不再提醒这个会话了' : `已推迟，${opt.label}`)
      return true
    } catch (err) {
      toast.error(`设置稍后提醒失败：${notifyErrorMessage(err)}`)
      return false
    } finally {
      setBusy(wf, false)
    }
  }

  // —— 设置页的实时清单 ——

  const list = ref<CapsuleReminderView[]>([])
  const listLoaded = ref(false)
  const listLoading = ref(false)
  const listError = ref('')
  const listWindowDays = ref(7)
  /** 服务端的「现在」（毫秒），用来写「多久前」；取不到为 null，调用方退回本机时间。 */
  const listNowMs = ref<number | null>(null)
  let listActive = 0
  let listTimer: number | null = null
  let listDebounce: number | null = null
  let listSeq = 0

  async function loadList() {
    const mine = ++listSeq
    listLoading.value = true
    try {
      const res = await capsuleReminderApi.list(ctx())
      if (mine !== listSeq) return
      list.value = res.items
      listWindowDays.value = res.windowDays || listWindowDays.value
      listNowMs.value = res.nowMs
      listError.value = ''
      listLoaded.value = true
    } catch (err) {
      if (mine !== listSeq) return
      listError.value = notifyErrorMessage(err, '读取清单失败，请稍后重试')
    } finally {
      if (mine === listSeq) listLoading.value = false
    }
  }

  /** 设置页的清单区出现时调用（可嵌套多次）：取一次，并在打开期间定时刷新。 */
  function activateList() {
    listActive++
    if (listActive === 1) {
      void loadList()
      listTimer = window.setInterval(() => {
        if (!document.hidden) void loadList()
      }, LIST_REFRESH_MS)
    }
  }

  function deactivateList() {
    listActive = Math.max(0, listActive - 1)
    if (listActive === 0) {
      if (listTimer !== null) window.clearInterval(listTimer)
      listTimer = null
      if (listDebounce !== null) window.clearTimeout(listDebounce)
      listDebounce = null
    }
  }

  function patchListItem(v: CapsuleReminderView | null) {
    if (!v) return
    list.value = list.value.map(it => (it.workflow_id === v.workflow_id ? v : it))
  }

  /**
   * 保存（ov 非空）或清除（null）一个会话的单独设置。成功后清单里这一行、会话页黄条与偏好里的覆盖表都跟着更新。
   * 数值已由调用方按服务端范围校验过；服务端同样严格校验，越界返回 400 并给出原因。
   */
  async function saveOverride(wf: string, ov: CapsuleOverride | null): Promise<boolean> {
    if (!wf || busy.value[wf]) return false
    setBusy(wf, true)
    try {
      const res = ov ? await capsuleReminderApi.putOverride(wf, ov, ctx()) : await capsuleReminderApi.deleteOverride(wf, ctx())
      patchListItem(res.reminder)
      if (views.value[wf] && res.reminder) put(wf, res.reminder)
      void notifyPrefs.load() // 偏好里的覆盖表（以及按它算的黄条资格）也要更新
      toast.success(ov ? '已保存这个会话的单独设置' : '已恢复为跟随全局设置')
      return true
    } catch (err) {
      toast.error(`保存失败：${notifyErrorMessage(err)}`)
      return false
    } finally {
      setBusy(wf, false)
    }
  }

  // —— SSE ——

  /** capsule_reminder_changed：某个会话的提醒状态变了（扫描发现进入 / 离开，或你在别处点了稍后 / 提醒智能体 / 改了单独设置）。 */
  function onServerEvent(payload?: { workflow_id?: unknown } | null) {
    const wf = typeof payload?.workflow_id === 'string' ? payload.workflow_id : ''
    if (watched.value && (!wf || wf === watched.value)) {
      if (watchDebounce !== null) window.clearTimeout(watchDebounce)
      watchDebounce = window.setTimeout(() => {
        watchDebounce = null
        if (watched.value) void refresh(watched.value)
      }, EVENT_DEBOUNCE_MS)
    }
    if (listActive > 0) {
      if (listDebounce !== null) window.clearTimeout(listDebounce)
      listDebounce = window.setTimeout(() => {
        listDebounce = null
        if (listActive > 0) void loadList()
      }, EVENT_DEBOUNCE_MS)
    }
  }

  /** SSE 连上（首次或重连）：断线期间可能错过事件，正在看的会话与打开着的清单各重取一次。 */
  function onConnected() {
    if (watched.value) void refresh(watched.value)
    if (listActive > 0) void loadList()
  }

  return {
    busy,
    views,
    watched,
    barView,
    track,
    refresh,
    nudge,
    snooze,
    list,
    listLoaded,
    listLoading,
    listError,
    listWindowDays,
    listNowMs,
    loadList,
    activateList,
    deactivateList,
    saveOverride,
    onServerEvent,
    onConnected,
  }
})
