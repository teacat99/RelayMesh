import { computed, onBeforeUnmount, onMounted, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import type { FeedbackSession } from '../api/types'
import { deepLinkTarget, isDeepLinkPending, resolveDeepLinkTarget, viewedConversation } from '../lib/notifyBus'
import {
  getAppliedWorkflow,
  homeLocation,
  planRouteWrite,
  routeWriting,
  sameDeepLinkTarget,
  setAppliedWorkflow,
  workflowKeyOf,
  type RouteWriteMode,
} from '../lib/sessionRoute'
import { useAuthStore } from '../stores/auth'
import { useConfirmStore } from '../stores/confirms'
import { useNotifyBusStore } from '../stores/notifyBus'
import { useSessionStore } from '../stores/session'
import { settleDialogHistory } from './useDialogBackGesture'

/**
 * 通知总线的运行时接线（#115 M1.4）：
 * - 启动通知总线（多标签协调、聚焦 / 可见性监听），点击通知或页内提示时用路由跳转；
 * - 告诉总线「这个标签页正在看哪个会话」，用于前台抑制（正看着的会话不再重复打扰）；
 * - 处理站内深链 /?wf=<工作流>&s=<会话>（点击系统通知、点击 ntfy 推送都会落到这里）：选中对应会话，再把一次性参数（s / q）去掉、wf 留着；
 *   /?wf=<工作流>&q=Q23（正文里的确认项引用在新标签页打开时的地址）在此基础上等确认项加载完再点名那张卡；
 * - 会话路由（#353 C1）：地址 /?wf=<工作流键> 与界面选中的工作流双向同步（规则见 lib/sessionRoute.ts）——
 *   地址 → 界面：刷新、后退 / 前进、点链接，都由上面的深链处理去选中；界面 → 地址：用户点会话新增一条历史，程序兜底的只改写当前这条。
 */
export function useNotifyRuntime() {
  const route = useRoute()
  const router = useRouter()
  const bus = useNotifyBusStore()
  const sessions = useSessionStore()
  const confirms = useConfirmStore()
  const auth = useAuthStore()

  onMounted(() =>
    bus.start({
      navigate: path => {
        void router.push(path)
      },
    }),
  )
  onBeforeUnmount(() => bus.stop())

  // 与会话页头显示的是同一个会话：选中的优先，没选时看当前待答的那个
  watch(
    () => [route.name, (sessions.selectedSession || sessions.currentSession)?.workflow_id, route.params.groupId] as const,
    ([name, workflowId, groupId]) => bus.setConversation(viewedConversation(name, workflowId, groupId)),
    { immediate: true },
  )

  // 界面此刻显示的工作流键（与会话页头、feedWorkflowId 同一口径）
  const selectedKey = computed(() => workflowKeyOf(sessions.selectedSession || sessions.currentSession))
  const pendingNow = () => isDeepLinkPending(route.name, route.query, selectedKey.value, routeWriting.value)

  let opening = false
  async function openDeepLink() {
    // 与会话页判断「深链还没处理完」的是同一个条件（isDeepLinkPending）：它为真期间会话页不为占位会话取数据
    if (!pendingNow()) return
    const started = deepLinkTarget(route.query)
    const { wf, sid, q } = started
    // 还没登录：登录完成后 isAuthenticated 变化会再次触发，这里先不动地址里的参数
    if (!auth.isAuthenticated || opening) return
    opening = true
    let resolved: FeedbackSession | null = null
    let errored = false
    try {
      // 简略列表只有最近的会话：目标工作流较旧时才按工作流取完整列表；这几步都走 store 的单飞，
      // 与页面挂载时的取数合并，不再各发一次整表请求（#177）
      const target = await resolveDeepLinkTarget(
        {
          list: () => sessions.sessions,
          refreshList: () => sessions.fetchSessions(undefined, { fresh: false }),
          loadWorkflow: id => sessions.loadWorkflowSessionsList(id),
        },
        wf,
        sid,
      )
      resolved = target
      if (target) {
        // 解析的这段时间里界面已经自己对上了这个工作流（用户在侧栏点了它、别处同步选中了它），就不用「该工作流最新的一条」去顶掉它；
        // 点名了具体会话（s）时 pendingNow 恒为真，照常选中
        if (pendingNow()) sessions.selectSession(target, { source: 'route' })
        // 点名确认项：确认 store 会随选中的会话切到这个工作流并加载，加载完（或本来就加载好了）再点名
        if (q) confirms.focusWhenLoaded(target.workflow_id || target.session_id, q)
      }
    } catch (err) {
      errored = true
      console.warn('[notify] 打开通知深链失败', err)
    } finally {
      opening = false
      // 处理完去掉一次性参数（s / q），免得刷新 / 后退时反复触发；wf 留着（#353 C1：刷新停在原会话、后退回到上一个会话）。
      // 没找到目标：连 wf 一起去掉、回到默认视图，并说一声（默认视图随后由界面选中补写成自己的 wf）。
      // 处理期间地址已经被换成了别的目标（用户又点了别的 / 又后退了一步）：不动它，下面再处理一遍
      if (route.name === 'home' && sameDeepLinkTarget(deepLinkTarget(route.query), started)) {
        const key = resolved ? workflowKeyOf(resolved) : ''
        if (key) setAppliedWorkflow(key)
        void router.replace(homeLocation(route.query, key))
        // 取数出错（网络问题）不算「找不到」：不提示，错误由请求层自己说
        if (!resolved && !errored) {
          toast.info('找不到要打开的会话', { description: '它可能已被归档或删除，已回到默认视图。' })
        }
      } else if (pendingNow()) {
        void openDeepLink()
      }
    }
  }

  watch(
    () => [route.name, route.query.wf, route.query.s, route.query.q, auth.isAuthenticated] as const,
    () => void openDeepLink(),
    { immediate: true },
  )
  // 写地址的这段时间里到来的深链会被忽略（地址是旧的、界面才是新的，见 isDeepLinkPending）；写完（或放弃了写）之后补判一遍：
  // 地址上还指着别的工作流就是一个没处理的深链，照常打开；正常写完时地址与界面一致，这里什么也不做
  watch(routeWriting, writing => {
    if (!writing) void openDeepLink()
  })

  // ───────── 界面选中的工作流 → 地址（#353 C1）─────────
  // 写地址是异步的：连点两下时后一次覆盖前一次、按最后一次为准；写的这一段里 routeWriting 为真（会话页据此不把「地址还是旧的」当成深链）
  let desired: { key: string; mode: Exclude<RouteWriteMode, 'none'> } | null = null
  let flushing = false
  let lastRequestedKey = ''
  // 地址上与「打开哪个会话」有关的部分（路由名、wf、一次性的 s / q）；rm_diag 之类无关的参数变了不算
  const routeTarget = () => {
    const { wf, sid, q } = deepLinkTarget(route.query)
    return [String(route.name ?? ''), wf, sid, q].join('\u0001')
  }
  async function flushRoute() {
    if (flushing) return
    flushing = true
    routeWriting.value = true
    try {
      while (desired) {
        // 刚关掉的对话框会在浏览器历史里异步弹掉一条哨兵记录（useDialogBackGesture 的 history.back()）：
        // 例如「新建会话 → 进入会话」是先关对话框、同一时刻选中新会话。这之前写地址，随后到来的回退会把刚写的又退回旧地址、
        // 地址驱动的选中再把界面顶回旧会话（session-prompts 步骤 8 抓到的）。所以先等它走完，再按最新的目标写
        const targetBefore = routeTarget()
        await settleDialogHistory()
        const d = desired
        if (!d) break
        desired = null
        if (routeTarget() !== targetBefore) {
          // 等的这一小段里地址被别的导航换掉了（后退 / 前进、点开通知、粘贴深链）：那是更新的意图，不能拿排队时的选中把它盖回去
          // （notify-gate「多标签页」抓到的：默认会话刚排好补写地址，通知深链就到了，结果被盖回默认会话）。
          // 放弃这次写；写的这段时间里地址上的深链被忽略过，下面 routeWriting 回落时会重新判断一遍
          continue
        }
        try {
          await router[d.mode](homeLocation(route.query, d.key))
        } catch {
          /* 导航被更新的导航取消了：以最后一次为准 */
        }
      }
    } finally {
      flushing = false
      routeWriting.value = false
    }
  }

  watch(
    () => [selectedKey.value, route.name, deepLinkTarget(route.query).wf] as const,
    ([key, name, wf], old) => {
      // 地址与界面已经对上：记下来（之后界面再变，才知道地址上那个目标是应用过的）
      if (name === 'home' && wf && wf === key) setAppliedWorkflow(key)
      // 触发这次的是界面变了，还是地址 / 路由变了
      const trigger = key !== (old?.[0] ?? '') ? 'state' : 'route'
      // 正在写的这段时间里地址是旧的：拿「已经请求要写的键」代替它比较，免得连点两下时后一次被误判成已经一致
      const query = flushing ? { ...route.query, wf: lastRequestedKey } : route.query
      const mode = planRouteWrite({
        routeName: name,
        query,
        selectedKey: key,
        source: sessions.selectedSession ? sessions.selectionSource() : 'auto',
        trigger,
        appliedWf: getAppliedWorkflow(),
      })
      if (mode === 'none') return
      lastRequestedKey = key
      setAppliedWorkflow(key)
      desired = { key, mode }
      void flushRoute()
    },
    { immediate: true },
  )
}
