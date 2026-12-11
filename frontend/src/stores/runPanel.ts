import { defineStore } from 'pinia'
import { ref } from 'vue'
import { isMethodId, resolveMethod, resolveSegment, visibleMethods, type RunMethodId, type RunSegmentId } from '../lib/terminal/runMethods'

// 页头「运行」面板的开关与落点（#383）：打开的是哪个会话（工作流）、哪种启动方式、哪个分段。
// 放在 store 里是为了让「打开并定位到某个方式」不依赖页头按钮本身——分支面板里的「配置…」（分支页）与每个分支行上的
// 「启动方式」（主会话页）直接 openRun({ workflowId: 分支的工作流, method, label }) 打开它；面板本身由会话页头统一挂载。
//
// 「上次选的启动方式」记在这个浏览器里（localStorage）：点页头「运行」不指定方式时落在它上面，没有就是清单里的第一个。
const REMEMBER_KEY = 'rm_run_method'

function readRemembered(): string | undefined {
  try {
    return (typeof localStorage === 'undefined' ? null : localStorage.getItem(REMEMBER_KEY)) ?? undefined
  } catch {
    return undefined // 隐私模式 / 被禁用：当作没有
  }
}

function remember(m: RunMethodId): void {
  try {
    if (typeof localStorage !== 'undefined') localStorage.setItem(REMEMBER_KEY, m)
  } catch {
    /* 存不了就算了：下次落在第一个方式上 */
  }
}

export interface OpenRunOptions {
  /** 要运行的会话的工作流编号；GUI 唤醒按它找目标。 */
  workflowId?: string
  /** 指定启动方式；不给 / 此刻不可选就按「上次选的 → 第一个」。 */
  method?: string
  /** 指定分段（运行 / 目标设置）；方式没有这个分段就是「运行」。 */
  segment?: string
  /**
   * 目标会话的名字，只在「打开的不是当前页面的会话」时给（分支面板里为某个分支配启动方式：「分支「X」」）：
   * 面板标题栏写在「运行」后面，免得人以为配的是眼前这个会话。不给就是当前会话，什么都不写。
   */
  label?: string
}

export const useRunPanelStore = defineStore('runPanel', () => {
  const open = ref(false)
  const workflowId = ref('')
  const method = ref<RunMethodId>('preset')
  const segment = ref<RunSegmentId>('run')
  const label = ref('')

  function openRun(opts: OpenRunOptions = {}): void {
    workflowId.value = opts.workflowId ?? ''
    label.value = opts.label?.trim() ?? ''
    const visible = visibleMethods({ hasWorkflow: !!workflowId.value })
    method.value = resolveMethod(opts.method, readRemembered(), visible)
    segment.value = resolveSegment(method.value, opts.segment)
    open.value = true
  }

  function close(): void {
    open.value = false
  }

  /** 用户在左栏 / 手机分段上切换方式：记住它，分段回到「运行」。此刻不可选的方式（比如没有工作流时的 GUI 唤醒）一律忽略。 */
  function setMethod(m: string): void {
    if (!isMethodId(m) || m === method.value) return
    if (!visibleMethods({ hasWorkflow: !!workflowId.value }).some(v => v.id === m)) return
    method.value = m
    segment.value = 'run'
    remember(m)
  }

  function setSegment(s: string): void {
    segment.value = resolveSegment(method.value, s)
  }

  return { open, workflowId, method, segment, label, openRun, close, setMethod, setSegment }
})
