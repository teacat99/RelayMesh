<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { toast } from 'vue-sonner'
import { Copy, Loader2, RefreshCw, Stethoscope } from 'lucide-vue-next'
import { diagApi, type DiagConfig, type DiagReportRow } from '@/api/client'
import { applyDiagSelection, diag, DIAG_PARAM, type DiagFlag } from '@/lib/pageDiag'
import {
  DIAG_PRESETS,
  FLAG_CHOICES,
  collectDiagEnvInfo,
  crashReportStatus,
  describeCurrent,
  envForCopy,
  envRows,
  normalizeSelection,
  presetMatching,
  reportForCopy,
  sameSelection,
  summarizeReport,
  toggleFlag,
  type DiagEnvInfo,
  type DiagPreset,
  type EnvSource,
} from '@/lib/diagPanel'
import { relativeTime } from '@/lib/workItems'
import { copyText } from '@/lib/terminal/clipboard'

// 设置 → 诊断（#290）：排查「页面渲染进程崩溃」的入口，不用再手写网址。临时设施：崩溃定位并修复之后，
// 与 lib/pageDiag.ts、lib/diagPanel.ts、DiagBadge.vue、服务端的 /api/v1/diag/* 一并拿掉。
//   ① 这个浏览器的诊断记录：一键选预设 / 逐项勾选，保存后重新加载页面生效（开关在页面加载时读取）；
//   ② 浏览器自报崩溃：服务端开关与状态——页面崩溃后浏览器自己把原因报回来（页面本身来不及做任何事的那种崩溃，这是唯一的浏览器侧证据）；
//   ③ 这个浏览器的环境信息、最近的上报，以及 Edge 复测的三步说明。

const selected = ref<DiagFlag[]>(normalizeSelection(diag.flags))
const dirty = computed(() => !sameSelection(selected.value, diag.flags))
const matchedPreset = computed(() => presetMatching(selected.value))
const current = computed(() => describeCurrent({ flags: diag.flags, defaulted: diag.defaulted, active: diag.active }))
const basicChoices = FLAG_CHOICES.filter(c => !c.advanced)
const advancedChoices = FLAG_CHOICES.filter(c => c.advanced)

const env = ref<DiagEnvInfo>(collectDiagEnvInfo(window as unknown as EnvSource))
const rows = computed(() => envRows(env.value))
function refreshEnv() {
  env.value = collectDiagEnvInfo(window as unknown as EnvSource)
}

const config = ref<DiagConfig | null>(null)
const configError = ref('')
const configBusy = ref(false)
const serverOn = computed(() => config.value?.browser_reports.enabled ?? true)
const status = computed(() => crashReportStatus(env.value, serverOn.value))

const reports = ref<DiagReportRow[]>([])
const reportsLoading = ref(true)
const reportsError = ref('')
const openId = ref<number | null>(null)

function errText(e: unknown): string {
  const s = (e as { response?: { status?: number; data?: { error?: string } } })?.response
  return s?.data?.error ?? (s?.status ? `请求失败（${s.status}）` : '网络不通或服务没有响应')
}

async function loadConfig() {
  try {
    config.value = await diagApi.getConfig()
    configError.value = ''
  } catch (e) {
    configError.value = errText(e)
  }
}

async function loadReports() {
  try {
    const r = await diagApi.listReports({ limit: 20 })
    reports.value = r.items
    reportsError.value = ''
  } catch (e) {
    reportsError.value = errText(e)
  } finally {
    reportsLoading.value = false
  }
}

async function refreshAll() {
  refreshEnv()
  await Promise.all([loadConfig(), loadReports()])
}

let timer: number | undefined
onMounted(() => {
  void refreshAll()
  // 浏览器自报的崩溃通知在崩溃后一分钟左右才会到：停在这个面板上等的人能自己看到它出现
  timer = window.setInterval(() => {
    void loadConfig()
    void loadReports()
  }, 20_000)
})
onBeforeUnmount(() => {
  if (timer !== undefined) window.clearInterval(timer)
})

function choosePreset(p: DiagPreset) {
  selected.value = normalizeSelection(p.flags)
}
function onToggle(flag: DiagFlag, e: Event) {
  selected.value = toggleFlag(selected.value, flag, (e.target as HTMLInputElement).checked)
}

/** 保存开关并重新加载页面：开关在页面加载时读取。网址里的 ?rm_diag= 优先于存储，所以重新加载前先把它摘掉，免得盖掉刚保存的选择。 */
function saveAndReload() {
  applyDiagSelection(window.localStorage, selected.value)
  const u = new URL(window.location.href)
  u.searchParams.delete(DIAG_PARAM)
  window.location.replace(u.toString())
}

const sending = ref(false)
const sentId = ref<number | null>(null)
async function sendNow() {
  if (sending.value) return
  sending.value = true
  try {
    const snap = diag.snapshot()
    const res = await diagApi.reportPage({ kind: 'manual', flags: snap.flags, payload: snap })
    sentId.value = res.id
    toast.success(`已上报（编号 #${res.id}）`)
    void loadReports()
  } catch (e) {
    sentId.value = -1
    toast.error(`上报没成功：${errText(e)}`)
  } finally {
    sending.value = false
  }
}

async function setServer(next: boolean) {
  if (configBusy.value || !config.value) return
  configBusy.value = true
  try {
    config.value = await diagApi.setBrowserReports(next)
    toast.success(next ? '已开启：重新打开页面后，崩溃通知会投递回来' : '已关闭：首页不再带上报地址，也不再收崩溃通知')
  } catch (e) {
    toast.error(`没有改成：${errText(e)}`)
  } finally {
    configBusy.value = false
  }
}

async function doCopy(text: string, what: string) {
  const ok = await copyText(text)
  if (ok) toast.success(`已复制${what}`)
  else toast.error('复制没有成功：可以展开条目手动选中复制')
}

const toneClass = (tone: string) =>
  tone === 'ok'
    ? 'border-primary/40 bg-primary/10 text-foreground'
    : tone === 'warn'
      ? 'border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300'
      : 'border-border/70 bg-card/60 text-muted-foreground'
const btn = 'cursor-pointer rounded-xs border border-border px-2 py-1 text-[11px] font-mono hover:border-primary/60 disabled:cursor-not-allowed disabled:opacity-50'

const lastBrowserAt = computed(() => (config.value?.browser_reports.last_at ? relativeTime(config.value.browser_reports.last_at) : ''))
</script>

<template>
  <section class="space-y-4" data-testid="diag-settings">
    <div class="flex items-center justify-between pb-1.5 border-b border-border/70">
      <div class="flex items-center gap-1.5">
        <Stethoscope class="w-3.5 h-3.5 text-primary" />
        <span class="text-xs font-bold font-mono text-foreground">页面崩溃诊断</span>
      </div>
      <span
        class="text-[10px] font-mono px-1.5 py-0.5 rounded-xs border"
        :class="current.on ? 'border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300' : 'border-border/70 text-muted-foreground'"
        data-testid="diag-active-pill"
      >{{ current.on ? '诊断记录：开' : '诊断记录：关' }}</span>
    </div>

    <p class="text-[11px] leading-relaxed text-muted-foreground">
      用来查「某个页面一打开就崩溃」（比如 Edge 里的 STATUS_BREAKPOINT）。两条取证路线互相补充：
      <span class="text-foreground">页面自己记</span>（诊断记录：崩溃前的滚动、内存、节点数，崩溃后重新打开自动上报）与
      <span class="text-foreground">浏览器自己报</span>（页面来不及做任何事时，浏览器把崩溃原因报回来）。只记数字、路径和短标记，不记会话内容。
    </p>

    <!-- ① 这个浏览器的诊断记录 -->
    <div class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-3" data-testid="diag-local">
      <div class="text-xs font-semibold font-mono">① 这个浏览器的诊断记录</div>
      <div class="text-[11px] text-muted-foreground" data-testid="diag-local-state">{{ current.text }}</div>

      <div class="flex flex-wrap gap-2" data-testid="diag-presets">
        <button
          v-for="p in DIAG_PRESETS"
          :key="p.id"
          type="button"
          :title="p.hint"
          :data-testid="`diag-preset-${p.id}`"
          :aria-pressed="matchedPreset === p.id"
          :class="[btn, matchedPreset === p.id ? 'border-primary/60 bg-primary/10' : '']"
          @click="choosePreset(p)"
        >{{ p.label }}</button>
      </div>

      <ul class="space-y-1.5">
        <li v-for="c in basicChoices" :key="c.flag">
          <label class="flex items-start gap-2 cursor-pointer">
            <input
              type="checkbox"
              class="mt-0.5 cursor-pointer"
              :checked="selected.includes(c.flag)"
              :data-testid="`diag-flag-${c.flag}`"
              @change="onToggle(c.flag, $event)"
            />
            <span class="space-y-0.5">
              <span class="block text-xs font-mono text-foreground">{{ c.label }}</span>
              <span class="block text-[11px] leading-relaxed text-muted-foreground">{{ c.help }}</span>
            </span>
          </label>
        </li>
      </ul>
      <details class="text-[11px]">
        <summary class="cursor-pointer text-muted-foreground" data-testid="diag-advanced-summary">高级：单项开关（tail 已经包含它们）</summary>
        <ul class="mt-1.5 space-y-1.5">
          <li v-for="c in advancedChoices" :key="c.flag">
            <label class="flex items-start gap-2 cursor-pointer">
              <input
                type="checkbox"
                class="mt-0.5 cursor-pointer"
                :checked="selected.includes(c.flag)"
                :data-testid="`diag-flag-${c.flag}`"
                @change="onToggle(c.flag, $event)"
              />
              <span class="space-y-0.5">
                <span class="block text-xs font-mono text-foreground">{{ c.label }}</span>
                <span class="block text-[11px] leading-relaxed text-muted-foreground">{{ c.help }}</span>
              </span>
            </label>
          </li>
        </ul>
      </details>

      <div class="flex flex-wrap items-center gap-2">
        <button type="button" :class="btn" :disabled="!dirty" data-testid="diag-save" @click="saveAndReload">保存并重新加载页面</button>
        <span v-if="dirty" class="text-[11px] text-amber-700 dark:text-amber-300" data-testid="diag-dirty">选择还没保存；开关在页面加载时读取，保存后会重新加载当前页面。</span>
        <span v-else class="text-[11px] text-muted-foreground">与当前页面一致。</span>
      </div>
    </div>

    <!-- ② 浏览器自报崩溃 -->
    <div class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-3" data-testid="diag-browser">
      <div class="text-xs font-semibold font-mono">② 浏览器自报崩溃</div>
      <div v-if="configError" class="p-2 rounded-xs border border-destructive/40 bg-destructive/10 text-destructive text-xs font-mono flex items-center justify-between gap-2" data-testid="diag-config-error">
        <span>{{ configError }}</span>
        <button type="button" class="underline underline-offset-2 cursor-pointer shrink-0" @click="loadConfig">重试</button>
      </div>
      <template v-if="config">
        <button
          type="button"
          role="switch"
          :aria-checked="config.browser_reports.enabled"
          :disabled="configBusy"
          data-testid="diag-browser-switch"
          class="w-full p-3 rounded-xs border text-left transition-all font-mono flex items-center justify-between gap-3 disabled:opacity-60 disabled:cursor-not-allowed"
          :class="[config.browser_reports.enabled ? 'border-primary/40 bg-primary/10 text-foreground' : 'border-border/70 bg-card/60 text-muted-foreground', configBusy ? '' : 'cursor-pointer']"
          @click="setServer(!config.browser_reports.enabled)"
        >
          <div class="space-y-0.5">
            <div class="text-xs font-semibold flex items-center gap-1.5">
              <Loader2 v-if="configBusy" class="w-3.5 h-3.5 animate-spin" />
              <span>接收浏览器自报的崩溃通知</span>
            </div>
            <div class="text-[10px] text-muted-foreground">改动立即生效并持久化；对已经打开的页面要重新加载后才生效</div>
          </div>
          <span class="text-[10px] px-1.5 py-0.5 rounded-xs border" :class="config.browser_reports.enabled ? 'border-primary/40 text-primary' : 'border-border/70'">{{ config.browser_reports.enabled ? '已开启' : '已关闭' }}</span>
        </button>
        <div class="p-2.5 rounded-xs border text-[11px] leading-relaxed" :class="toneClass(status.tone)" :data-tone="status.tone" data-testid="diag-browser-status">{{ status.text }}</div>
        <div class="text-[11px] text-muted-foreground" data-testid="diag-browser-count">
          已收到 {{ config.browser_reports.count }} 条浏览器自报的崩溃（最多留 {{ config.browser_reports.keep }} 条）{{ lastBrowserAt ? '，最近一条 ' + lastBrowserAt : '' }}。
        </div>
      </template>
      <ul class="list-disc space-y-1 pl-4 text-[11px] leading-relaxed text-muted-foreground">
        <li>它是浏览器自带的 Reporting API（Chrome / Edge 96 以上）：页面崩溃、内存不足或长时间无响应后，浏览器会把「崩溃了 + 原因」投递到本服务的一个匿名只写入口。<span class="text-foreground">只在 https 页面上有效</span>，用 http（包括 localhost 与局域网地址）打开时浏览器一律不发。</li>
        <li>不保证每次崩溃都会报，也不一定立刻到：一般在崩溃后几秒到一分钟内、浏览器还开着并联网时送达；崩溃后马上关掉浏览器，通知可能就丢了。</li>
        <li>只收崩溃类通知，字段经过整理（原因、网址的路径、调用栈、页面最后写下的堆与节点数），不存任何会话内容；全站每分钟最多收 30 条。</li>
      </ul>
    </div>

    <!-- ③ 这个浏览器的状态 -->
    <div class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5" data-testid="diag-env">
      <div class="flex items-center justify-between gap-2">
        <div class="text-xs font-semibold font-mono">③ 这个浏览器现在的状态</div>
        <div class="flex gap-2">
          <button type="button" :class="btn" data-testid="diag-env-refresh" @click="refreshEnv"><RefreshCw class="inline w-3 h-3 mr-1" />刷新</button>
          <button type="button" :class="btn" data-testid="diag-env-copy" @click="doCopy(envForCopy(env), '环境信息')"><Copy class="inline w-3 h-3 mr-1" />复制</button>
        </div>
      </div>
      <dl class="grid grid-cols-1 gap-x-4 gap-y-1 text-[11px] sm:grid-cols-[minmax(0,14rem)_minmax(0,1fr)]">
        <template v-for="r in rows" :key="r.key">
          <dt class="text-muted-foreground">{{ r.label }}</dt>
          <dd class="break-all font-mono text-foreground" :data-testid="`diag-env-${r.key}`">{{ r.value }}</dd>
        </template>
      </dl>
      <div class="flex flex-wrap items-center gap-2 pt-1">
        <button type="button" :class="btn" :disabled="sending" data-testid="diag-send-now" @click="sendNow">{{ sending ? '上报中……' : '上报一份当前状态' }}</button>
        <span class="text-[11px] text-muted-foreground">用来确认「上报」这条路是通的（记在下面的最近上报里）；没开诊断记录时只有环境与内存，没有面包屑。</span>
        <span v-if="sentId !== null && sentId > 0" class="text-[11px] text-muted-foreground" data-testid="diag-send-result">已上报（编号 #{{ sentId }}）</span>
      </div>
    </div>

    <!-- 最近的上报 -->
    <div class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5" data-testid="diag-reports">
      <div class="flex items-center justify-between gap-2">
        <div class="text-xs font-semibold font-mono">最近的上报</div>
        <button type="button" :class="btn" data-testid="diag-reports-refresh" @click="refreshAll"><RefreshCw class="inline w-3 h-3 mr-1" />刷新</button>
      </div>
      <div v-if="reportsLoading" class="flex items-center gap-2 text-xs font-mono text-muted-foreground"><Loader2 class="w-3.5 h-3.5 animate-spin" />读取中…</div>
      <div v-else-if="reportsError" class="text-xs font-mono text-destructive" data-testid="diag-reports-error">{{ reportsError }}</div>
      <div v-else-if="reports.length === 0" class="text-[11px] text-muted-foreground" data-testid="diag-reports-empty">还没有任何上报。</div>
      <ul v-else class="space-y-1.5">
        <li
          v-for="r in reports"
          :key="r.id"
          class="rounded-xs border border-border/60 p-2"
          :data-testid="`diag-report-${r.id}`"
          :data-kind="r.kind"
        >
          <div class="flex items-start justify-between gap-2">
            <button type="button" class="min-w-0 flex-1 cursor-pointer space-y-0.5 text-left" :data-testid="`diag-report-toggle-${r.id}`" @click="openId = openId === r.id ? null : r.id">
              <span class="block text-[11px] font-mono">
                <span :class="summarizeReport(r).tone === 'bad' ? 'text-destructive' : 'text-foreground'">{{ summarizeReport(r).kindLabel }}</span>
                <span class="text-muted-foreground"> · #{{ r.id }} · {{ relativeTime(r.created_at) }}</span>
              </span>
              <span class="block break-all text-[11px] text-foreground">{{ summarizeReport(r).headline }}</span>
              <span v-if="summarizeReport(r).detail" class="block text-[11px] text-muted-foreground">{{ summarizeReport(r).detail }}</span>
            </button>
            <button type="button" :class="btn" :data-testid="`diag-report-copy-${r.id}`" @click="doCopy(reportForCopy(r), `上报 #${r.id}`)"><Copy class="inline w-3 h-3" /></button>
          </div>
          <pre v-if="openId === r.id" class="mt-2 max-h-72 overflow-auto rounded-xs bg-muted/40 p-2 text-[10px] leading-snug" :data-testid="`diag-report-body-${r.id}`">{{ reportForCopy(r) }}</pre>
        </li>
      </ul>
    </div>

    <!-- Edge 复测三步 -->
    <div class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2" data-testid="diag-edge-steps">
      <div class="text-xs font-semibold font-mono">在 Edge 里复测（三步）</div>
      <ol class="list-decimal space-y-1.5 pl-4 text-[11px] leading-relaxed text-muted-foreground">
        <li>
          用 Edge 打开平时用的那个 <span class="text-foreground">https</span> 地址，进入「设置 → 诊断」，点上面的「只记录」，再点「保存并重新加载页面」。页面左下角出现「诊断 · trace」的小徽标，就说明诊断记录开着了。
          第一轮只记录、不改行为；如果这样不崩，再换成「全部怀疑项 + 记录」复现。
        </li>
        <li>打开容易崩的那个会话，照常使用。页面崩溃时（出现「哎呀，出错了」或 STATUS_BREAKPOINT 的错误页）点「重新加载」，<span class="text-foreground">之后一分钟内不要关掉 Edge</span>——浏览器自报要等这一分钟才会送出。</li>
        <li>重新加载后回到这里，看「最近的上报」：「页面自查：疑似崩溃」是页面自己留的证据，「浏览器自报：崩溃」是浏览器报的原因。有了就告诉 Agent「测完了」，它会自己去读取，不需要复制任何内容。</li>
      </ol>
    </div>

    <!-- 页面抖动取证三步（#305） -->
    <div class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2" data-testid="diag-jank-steps">
      <div class="text-xs font-semibold font-mono">页面会抖时的取证（三步）</div>
      <ol class="list-decimal space-y-1.5 pl-4 text-[11px] leading-relaxed text-muted-foreground">
        <li>点上面的「抖动排查」，再点「保存并重新加载页面」。页面左下角出现「诊断 · trace · jank · 抖 0.000 · 0 次」的小徽标，就说明在记了。</li>
        <li>刷新（或打开）会觉得抖的那个页面，<span class="text-foreground">先别点别的，等约 10 秒</span>；徽标上的次数会涨。从侧栏点进去也行：点进去后头半秒内的偏移浏览器不算进抖动分，但会单独列出来。</li>
        <li>点徽标，在面板里点「上报抖动记录」（回到这里点「上报一份当前状态」也一样，都会带着抖动记录），再告诉 Agent「抖动记录已上报」，它会自己去读取，不需要复制任何内容。取证完了点徽标里的「关闭诊断」。</li>
      </ol>
      <div class="text-[11px] text-muted-foreground">只记数字、标签名、类名和 data-testid，不记任何文字内容；不改变页面行为。</div>
    </div>
  </section>
</template>
