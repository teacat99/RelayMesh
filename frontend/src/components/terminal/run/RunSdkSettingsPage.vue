<script setup lang="ts">
// 「运行」面板 → Cursor SDK →「环境与设置」页（#384 二期）：看清并管好 Cursor SDK 运行所需的两样东西——主机上的「垫片」（relaymesh-sdk-agent，Hub 自带）
// 与 Cursor 官方的「桥」——以及 Hub 一侧的设置（Hub 保管的 Key、Hub 对外地址、自动检测、下载镜像）。
//
// 这一页的分工：
//   · 本组件：读取与轮询（主机清单、单台主机、Hub 设置）、把主机卡片上点的操作发给 Hub（检查更新 / 测速 / 安装 / 回退 / 装垫片 / 重新检测）、
//     Esc 与点外面的行为；所有请求都是 terminalApi 里已有的 /terminal/sdk/... 接口，页面自己不拼地址、不碰任何密钥；
//   · SdkHostCard：一台主机的展示与按钮；SdkKeyCard / SdkHubSettingsCard：Hub 侧设置（各自管自己的草稿与保存）；
//   · SdkSessionsCard：这台主机上的 SDK 会话（#406，只读；自己管读取与轮询，页面只给它主机与工作流）；
//   · lib/terminal/sdkBridge.ts、sdkSessions.ts：全部文案与判断（有单元测试）。
//
// 写操作（安装 / 回退 / 装垫片 / 保存设置 / 设置或清除 Key）服务端要求「刚刚解锁」：统一走 terminal.sdkWrite——本页最近没输入过密码就先弹密码框，
// 取消解锁 = 什么都没发生（UnlockCancelled 静默处理）。主机上的所有命令都由 Hub 经 ExecMesh 的闸门执行：总闸、暂停、主机的模型访问与执行模式
// （「需批准」的主机会先停在「等待批准」）、只读都照常生效，这一页不绕过任何一道。
//
// 挂载 = 开始读，卸载 = 停止轮询；正在进行的安装 / 回退在 Hub 上不受影响，再打开会接着看到进度。
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Loader2, RefreshCw } from 'lucide-vue-next'
import { Button } from '@/components/ui/button'
import { UnlockCancelled, terminalApi, toApiError, type SdkHostView, type SdkJobView, type SdkSettingsBody } from '@/api/terminal'
import { useSessionLaunchersStore } from '@/stores/sessionLaunchers'
import { useTerminalStore } from '@/stores/terminal'
import { hostChoices, needsPoll, pickHost, pollDelayMs, sdkErrorView, type ActionId, type SdkErrorView } from '@/lib/terminal/sdkBridge'
import SdkHostCard from './SdkHostCard.vue'
import SdkHubSettingsCard from './SdkHubSettingsCard.vue'
import SdkKeyCard from './SdkKeyCard.vue'
import SdkSessionsCard from './SdkSessionsCard.vue'
import { FIELD_CLASS } from './tone'

const props = defineProps<{ workflowId?: string }>()

const terminal = useTerminalStore()
const sessionLaunchers = useSessionLaunchersStore()

type Load = 'loading' | 'ready' | 'error' | 'unsupported'
const load = ref<Load>('loading')
const loadError = ref('')

const hosts = ref<SdkHostView[]>([])
const hubShim = ref<{ shim_version: string; shim_dist: boolean } | null>(null)
const settingsBody = ref<SdkSettingsBody | null>(null)

const selected = ref('')
const current = computed(() => hosts.value.find(h => h.machine_code === selected.value) ?? null)
const choices = computed(() => hostChoices(hosts.value))

const hostLoading = ref(false)
const actionBusy = ref<ActionId | ''>('')
const hostError = ref<SdkErrorView | null>(null)

// Hub 侧卡片的状态（Esc / 点外面据此决定要不要拦）
const keyBusy = ref(false)
const hubBusy = ref(false)
const keyDirty = ref(false)
const hubDirty = ref(false)

const mirrorNames = computed(() => (settingsBody.value?.settings.mirrors ?? []).map(m => m.name))
const hubUrl = computed(() => settingsBody.value?.hub.url ?? '')
const hubInstallOk = computed(() => (settingsBody.value ? settingsBody.value.hub.install_ok : undefined))

/** 默认看哪台：这个会话的 SDK 预设所在的主机，其次是会话自己所在的主机；都没有就让 pickHost 挑。 */
const preferredHost = computed(() => {
  const v = props.workflowId ? sessionLaunchers.views[props.workflowId] : undefined
  const sdk = v?.presets?.find(p => p.engine === 'sdk')
  return sdk?.host || v?.host || ''
})

// ---------- 读取 ----------

let loadSeq = 0
let hostSeq = 0

function applyHost(h: SdkHostView) {
  const i = hosts.value.findIndex(x => x.machine_code === h.machine_code)
  if (i >= 0) hosts.value[i] = h
  else hosts.value.push(h)
}

async function loadAll() {
  const n = ++loadSeq
  stopPoll()
  load.value = 'loading'
  loadError.value = ''
  const [h, s] = await Promise.allSettled([terminalApi.sdkHosts(), terminalApi.sdkSettings()])
  if (n !== loadSeq) return
  if (h.status === 'fulfilled') {
    hosts.value = h.value.hosts ?? []
    hubShim.value = h.value.hub ?? null
  }
  if (s.status === 'fulfilled') settingsBody.value = s.value
  const failed = [h, s].find((r): r is PromiseRejectedResult => r.status === 'rejected')
  if (failed) {
    const err = toApiError(failed.reason)
    load.value = err.status === 404 ? 'unsupported' : 'error' // 旧版 Hub 没有这些接口
    loadError.value = err.message
    return
  }
  load.value = 'ready'
  if (!hosts.value.some(x => x.machine_code === selected.value)) selected.value = pickHost(hosts.value, preferredHost.value)
  if (selected.value) void openHost(selected.value, false)
}

/** 只重读主机清单（缓存，不在主机上执行命令）：新启用的主机出现、被停用的消失。 */
async function reloadHosts() {
  try {
    const r = await terminalApi.sdkHosts()
    hosts.value = r.hosts ?? []
    hubShim.value = r.hub ?? null
    if (!hosts.value.some(x => x.machine_code === selected.value)) {
      stopPoll()
      selected.value = pickHost(hosts.value, preferredHost.value)
      hostError.value = null
      if (selected.value) void openHost(selected.value, false)
    }
  } catch (e) {
    hostError.value = sdkErrorView(toApiError(e))
  }
}

/** 读一台主机：refresh = 要求现在重新检测（同一台主机 10 秒内只认一次）；否则只在缓存过期时检测。 */
async function openHost(code: string, refresh: boolean) {
  const n = ++hostSeq
  hostLoading.value = true
  hostError.value = null
  try {
    const r = await terminalApi.sdkHost(code, refresh)
    if (n !== hostSeq || selected.value !== code) return
    applyHost(r.host)
    if (needsPoll(r.host)) startPoll(code)
  } catch (e) {
    if (n !== hostSeq || selected.value !== code) return
    const err = toApiError(e)
    hostError.value = sdkErrorView(err)
    if (err.status === 404) void reloadHosts() // 这台主机没了（被停用 / 删除）
  } finally {
    if (n === hostSeq) hostLoading.value = false
  }
}

// ---------- 轮询 ----------
// 有操作在进行（含等批准）、状态在检测、或操作刚结束而状态还没跟上时，隔几秒读一次这台主机；间隔随时间放缓。
const POLL_MAX_MS = 30 * 60_000
let pollTimer: ReturnType<typeof setTimeout> | undefined
let pollGen = 0

function stopPoll() {
  pollGen++
  if (pollTimer) clearTimeout(pollTimer)
  pollTimer = undefined
}

function startPoll(code: string) {
  stopPoll()
  const gen = pollGen
  const t0 = Date.now()
  const tick = async () => {
    pollTimer = undefined
    if (gen !== pollGen) return
    let again = true
    try {
      const r = await terminalApi.sdkHost(code)
      if (gen !== pollGen) return
      applyHost(r.host)
      again = needsPoll(r.host)
    } catch (e) {
      if (gen !== pollGen) return
      const err = toApiError(e)
      if (err.status === 404) {
        hostError.value = sdkErrorView(err)
        void reloadHosts()
        return
      }
      // 其余（网络抖动、Hub 重启中）不打断，下一次再试
    }
    if (!again || gen !== pollGen) return
    const elapsed = Date.now() - t0
    if (elapsed > POLL_MAX_MS) return
    pollTimer = setTimeout(tick, pollDelayMs(elapsed))
  }
  pollTimer = setTimeout(tick, pollDelayMs(0))
}

onMounted(() => {
  void loadAll()
})
onBeforeUnmount(() => {
  loadSeq++
  hostSeq++
  stopPoll()
})

function onPick(code: string) {
  if (!code || code === selected.value) return
  stopPoll()
  selected.value = code
  hostError.value = null
  void openHost(code, false)
}

// ---------- 操作 ----------

function applyJob(code: string, job: SdkJobView) {
  const h = hosts.value.find(x => x.machine_code === code)
  if (!h) return
  h.job = job
  if (job.check) h.check = job.check
  if (needsPoll(h)) startPoll(code)
}

async function runAction(id: ActionId, opts?: { source?: string }) {
  const code = selected.value
  if (!code || actionBusy.value) return
  hostError.value = null
  actionBusy.value = id
  try {
    if (id === 'refresh') {
      await openHost(code, true)
      return
    }
    let r: { job: SdkJobView }
    switch (id) {
      case 'check':
        r = await terminalApi.sdkCheck(code, false)
        break
      case 'probe':
        r = await terminalApi.sdkCheck(code, true)
        break
      case 'install':
        r = await terminal.sdkWrite(() => terminalApi.sdkInstall(code, opts?.source ? { source: opts.source } : undefined), '安装 / 更新官方桥会在这台主机上下载并写文件，需要刚刚重新输入一次密码确认')
        break
      case 'rollback':
        r = await terminal.sdkWrite(() => terminalApi.sdkRollback(code), '回退官方桥会改动这台主机上的文件，需要刚刚重新输入一次密码确认')
        break
      case 'shim':
        r = await terminal.sdkWrite(() => terminalApi.sdkShimInstall(code), '安装 / 更新垫片会在这台主机上下载并写文件，需要刚刚重新输入一次密码确认')
        break
    }
    if (selected.value === code) applyJob(code, r.job)
  } catch (e) {
    if (e instanceof UnlockCancelled) return // 没输入密码：什么都没发生
    const err = toApiError(e)
    if (selected.value === code) hostError.value = sdkErrorView(err)
    // 这台主机上已经有一个操作在进行（别处点的 / 刚才的请求其实成功了）：读一次，把它的进度摆出来
    if (err.code === 'sdk_busy' && selected.value === code) void openHost(code, false)
  } finally {
    actionBusy.value = ''
  }
}

function onSettingsSaved(body: SdkSettingsBody) {
  settingsBody.value = body
}

// ---------- 对话框行为 ----------
// 有请求在路上（装 / 回退 / 保存……）时不让 Esc 关掉面板（关了就看不到结果与错误）；输入框里有没保存的内容时也不让点外面关掉面板。
function onEscape(e: KeyboardEvent) {
  if (actionBusy.value || keyBusy.value || hubBusy.value) e.preventDefault()
}
function onOutside(e: Event) {
  if (actionBusy.value || keyBusy.value || hubBusy.value || keyDirty.value || hubDirty.value) e.preventDefault()
}
defineExpose({ onEscape, onOutside })
</script>

<template>
  <div class="flex min-h-0 flex-1 flex-col" data-testid="sdk-settings-page" :data-state="load" :data-busy="actionBusy || keyBusy || hubBusy ? 'true' : 'false'">
    <div v-if="load === 'loading'" class="flex min-h-0 flex-1 items-center justify-center gap-2 px-5 py-8 text-[11px] text-muted-foreground" role="status" data-testid="sdk-settings-loading">
      <Loader2 class="size-3.5 animate-spin" aria-hidden="true" />读取中…
    </div>

    <div v-else-if="load === 'unsupported'" class="min-h-0 flex-1 overflow-y-auto px-5 py-4">
      <p
        class="rounded-sm border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-[11px] leading-relaxed text-amber-700 dark:text-amber-400"
        role="alert"
        data-testid="sdk-settings-unsupported"
      >
        这台 Hub 的版本还不支持在界面里管理垫片与官方桥，请先升级 Hub。
      </p>
    </div>

    <div v-else-if="load === 'error'" class="min-h-0 flex-1 space-y-3 overflow-y-auto px-5 py-4">
      <p class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="sdk-settings-error">读取失败：{{ loadError }}</p>
      <Button type="button" size="sm" variant="outline" class="h-7 gap-1 text-[11px]" data-testid="sdk-settings-retry" @click="loadAll">
        <RefreshCw class="size-3" aria-hidden="true" />重试
      </Button>
    </div>

    <div v-else class="min-h-0 flex-1 space-y-5 overflow-y-auto px-5 py-4 [&>*]:min-w-0" data-testid="sdk-settings-body">
      <!-- 主机上的垫片与桥 -->
      <section class="space-y-2.5" data-testid="sdk-host-section">
        <div class="flex items-center justify-between gap-2">
          <h3 class="text-xs font-semibold text-foreground">主机上的垫片与官方桥</h3>
          <span v-if="hubShim" class="text-[10px] text-muted-foreground" data-testid="sdk-hub-shim">
            {{ hubShim.shim_dist ? `Hub 自带垫片 ${hubShim.shim_version}` : 'Hub 没有自带垫片分发包' }}
          </span>
        </div>
        <p class="text-[11px] leading-relaxed text-muted-foreground">
          Cursor SDK 靠主机上的两样东西运行：「垫片」（relaymesh-sdk-agent，由 Hub 分发）和 Cursor 官方的「桥」（真正运行模型的 SDK 进程）。
          这里检测它们是否就绪，并在主机上安装、更新或回退；所有命令都经 ExecMesh 的闸门执行，不会绕过总闸、暂停与主机的执行模式。
        </p>

        <template v-if="hosts.length">
          <div class="flex items-center gap-2">
            <label for="sdk-host-select" class="shrink-0 text-[11px] text-muted-foreground">主机</label>
            <select
              id="sdk-host-select"
              :value="selected"
              :class="[FIELD_CLASS, 'h-8 min-w-0 flex-1 border-border/80']"
              data-testid="sdk-host-select"
              @change="onPick(($event.target as HTMLSelectElement).value)"
            >
              <option v-for="c in choices" :key="c.code" :value="c.code">{{ c.label }} · {{ c.note }}</option>
            </select>
            <button
              type="button"
              class="inline-flex size-8 shrink-0 cursor-pointer items-center justify-center rounded-sm border border-border/70 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
              aria-label="刷新主机清单"
              title="刷新主机清单（不在主机上执行命令）"
              data-testid="sdk-hosts-reload"
              @click="reloadHosts"
            >
              <RefreshCw class="size-3.5" aria-hidden="true" />
            </button>
          </div>

          <p v-if="hostLoading && !actionBusy" class="flex items-center gap-1.5 text-[11px] text-muted-foreground" role="status" data-testid="sdk-host-loading">
            <Loader2 class="size-3 animate-spin" aria-hidden="true" />正在读取这台主机的状态…（需要在主机上检测时，最多等二十几秒）
          </p>

          <SdkHostCard
            v-if="current"
            :host="current"
            :busy="actionBusy"
            :error="hostError"
            :mirrors="mirrorNames"
            :hub-url="hubUrl"
            :hub-install-ok="hubInstallOk"
            @action="runAction"
          />
          <p v-else-if="hostError" class="text-[11px] leading-relaxed text-destructive" role="alert" data-testid="sdk-host-error-outside">{{ hostError.message }}</p>

          <!-- 这台主机上的 SDK 会话（#406；只读，默认收起；换主机就整个重建，不把上一台的列表带过来） -->
          <SdkSessionsCard v-if="current" :key="current.machine_code" :machine-code="current.machine_code" :workflow-id="workflowId" />
        </template>
        <p
          v-else
          class="rounded-sm border border-border/60 bg-muted/10 px-3 py-2 text-[11px] leading-relaxed text-muted-foreground"
          data-testid="sdk-hosts-empty"
        >
          还没有已启用的主机。先在 ExecMesh 的「主机」页接入并启用一台 Linux 或 macOS 主机（Windows、Android 与 SSH 主机暂不支持一键管理）。
        </p>
      </section>

      <!-- Hub 一侧的设置：所有主机共用 -->
      <section class="space-y-2.5" data-testid="sdk-hub-section">
        <div class="space-y-1">
          <h3 class="text-xs font-semibold text-foreground">Hub 设置（所有主机共用）</h3>
          <p class="text-[11px] leading-relaxed text-muted-foreground">保存这里的任何一项都需要刚刚重新输入一次密码确认，并会留下审计记录（记录里没有 Key，也没有地址与镜像前缀）。</p>
        </div>
        <SdkKeyCard :key-info="settingsBody?.key ?? null" @saved="onSettingsSaved" @busy="keyBusy = $event" @dirty="keyDirty = $event" />
        <SdkHubSettingsCard v-if="settingsBody" :body="settingsBody" @saved="onSettingsSaved" @busy="hubBusy = $event" @dirty="hubDirty = $event" />
      </section>
    </div>
  </div>
</template>
