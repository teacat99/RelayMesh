<script setup lang="ts">
// 诊断模式的徽标与「疑似崩溃」提示（#290；临时设施，崩溃定位并修复后随 lib/pageDiag.ts 一并拿掉）。
// 徽标：左下角一个小标签，写着当前开着哪些开关；点开有说明、手动上报、复制、关闭诊断。
// 崩溃提示：上一个页面实例没有正常退出（疑似渲染进程崩溃）时，页面一加载就把崩溃前的面包屑整理成报告（见 lib/pageDiag.ts），
// 这里负责把报告交给服务端；没登录 / 网络不通就留在本地，提示条上也能直接复制。
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { diagApi } from '../api/client'
import { diag, type DiagFlag, type PendingReport } from '../lib/pageDiag'
import { recorder, recordHeadline, type RecordPayload, type RecStatus } from '../lib/diagRecorder'
import { culpritLine, jankBadgeText, jankLine, jankRating, type JankCulprit, type JankStats } from '../lib/jank'
import { jankRecorder } from '../lib/jankRecorder'

const FLAG_HELP: Record<DiagFlag, string> = {
  jank: '页面抖动取证（#305）：记每一次版面偏移——哪个元素、挪了多少像素、同时页面上增删了什么；只记不改行为',
  tail: '会话页末尾「有界前瞻」整套（= tailbar + tailfill）',
  tailbar: '窗口顶部「更早还有 N 条未展开」细条',
  tailfill: '有界前瞻的补齐逻辑（空闲补齐受限、向上滚才触发、钉锚点后更新基线）',
  ime: '手机输入法弹起时输入区让位的守卫（触屏才生效）；同时记「视口节奏」面包屑',
  trace: '只记面包屑，不改任何行为（含「视口节奏」：软键盘弹起 / 收起时视口怎么变）',
  vv: '软键盘只缩可视视口、不缩布局视口（viewport meta 追加 interactive-widget=resizes-visual，页面整体上抬而不是被挤压）；同时记「视口节奏」面包屑',
}

// rm_diag_quiet = 1：只藏左下角的徽标（端到端测试在其它套件里预置了诊断开关，不希望徽标挡着点击）；开关、面包屑、崩溃提示照常
const quiet = (() => {
  try {
    return window.localStorage.getItem('rm_diag_quiet') === '1'
  } catch {
    return false
  }
})()
const open = ref(false)
const pending = ref<PendingReport[]>(diag.pending())
const sending = ref(false)
const sentIds = ref<number[]>([])
const failed = ref('')
const bannerDismissed = ref(false)
const copied = ref('')
const manualSent = ref<number | null>(null)

async function sendPending(): Promise<void> {
  if (sending.value || pending.value.length === 0) return
  sending.value = true
  failed.value = ''
  try {
    for (const p of [...pending.value]) {
      const res = await diagApi.reportPage({ kind: 'crash-suspect', flags: p.payload.flags, payload: p.payload })
      sentIds.value.push(res.id)
      diag.settle(p.id)
      pending.value = pending.value.filter(x => x.id !== p.id)
    }
  } catch (e) {
    const status = (e as { response?: { status?: number } })?.response?.status
    failed.value = status === 401 ? '还没有登录，登录后会再试' : `上报没成功（${status ?? '网络'}），记录还留在本机`
  } finally {
    sending.value = false
  }
}

async function sendManual(): Promise<void> {
  try {
    const snap = diag.snapshot()
    const res = await diagApi.reportPage({ kind: 'manual', flags: snap.flags, payload: snap })
    manualSent.value = res.id
  } catch {
    manualSent.value = -1
  }
}

// ---- 页面抖动记录（#305）：开关 jank 打开时，徽标上有实时数字，面板里有说明、上报与清零。采集在 lib/jankRecorder.ts ----
const jankOn = diag.flags.includes('jank')
const jankSupported = jankOn ? jankRecorder.supported : true
const jankStats = ref<JankStats>(jankRecorder.stats())
const jankTop = ref<JankCulprit[]>(jankRecorder.top(3))
const jankTone = computed(() => jankRating(jankStats.value.cls))

function refreshJank(): void {
  jankStats.value = jankRecorder.stats()
  jankTop.value = jankRecorder.top(3)
}
const stopJankSub = jankOn ? jankRecorder.onChange(refreshJank) : () => undefined
onBeforeUnmount(stopJankSub)

function resetJank(): void {
  jankRecorder.reset()
  refreshJank()
  manualSent.value = null
}

async function copyText(text: string, label: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    copied.value = label
  } catch {
    // 非安全上下文或被拒：退回老办法
    const ta = document.createElement('textarea')
    ta.value = text
    ta.style.position = 'fixed'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.select()
    try {
      copied.value = document.execCommand('copy') ? label : ''
    } catch {
      copied.value = ''
    }
    ta.remove()
  }
}

// ---- 卡顿「录制」（#296 / 用户 #3819）：点开始 → 照常操作 → 点停止并上报。录制器在 lib/diagRecorder.ts，这里只管按钮与上报 ----
const rec = ref<RecStatus>(recorder.status())
/** 录制完成、等用户点上报的那一份（phase = ready 时有值）。 */
const recReady = ref<RecordPayload | null>(null)
const recHeadline = ref('')
/** 录制上报的结果：编号（> 0）、-1 = 失败（记录还留在本机，可重试 / 复制）、null = 还没发生。 */
const recSent = ref<number | null>(null)
const recBusy = ref(false)
let recTimer: number | undefined

function syncRecTimer(): void {
  if (rec.value.phase === 'recording') {
    // 每秒刷新一次计时，不更频繁：界面自己也在被录
    if (recTimer === undefined) recTimer = window.setInterval(() => (rec.value = recorder.status()), 1000)
  } else if (recTimer !== undefined) {
    window.clearInterval(recTimer)
    recTimer = undefined
  }
}
const stopRecSub = recorder.onChange(() => {
  rec.value = recorder.status()
  recReady.value = recorder.payload()
  syncRecTimer()
})
onBeforeUnmount(() => {
  stopRecSub()
  if (recTimer !== undefined) window.clearInterval(recTimer)
})

function startRec(): void {
  recSent.value = null
  recHeadline.value = ''
  open.value = false
  recorder.start()
}

async function sendRec(p: RecordPayload): Promise<void> {
  recBusy.value = true
  try {
    const res = await diagApi.reportPage({ kind: 'record', flags: p.flags, payload: p })
    recSent.value = res.id
    recorder.dismiss()
  } catch {
    recSent.value = -1
  } finally {
    recBusy.value = false
  }
}

/** 停止录制并立刻上报；上报没成功时记录留在本机（phase 仍是 ready），面板里可以重试 / 复制。 */
async function stopAndSendRec(): Promise<void> {
  const p = recorder.stop()
  if (!p) return
  recHeadline.value = recordHeadline(p)
  await sendRec(p)
}

function retryRec(): void {
  const p = recorder.payload()
  if (p && !recBusy.value) void sendRec(p)
}
function copyRec(): void {
  const p = recorder.payload()
  if (p) void copyText(JSON.stringify(p), '录制记录')
}
function discardRec(): void {
  recorder.cancel()
  recSent.value = null
  recHeadline.value = ''
}
/** 左下角的徽标：录制中点一下 = 停止并上报；其余情况开关面板。 */
function onBadgeClick(): void {
  if (rec.value.phase === 'recording') void stopAndSendRec()
  else open.value = !open.value
}

function copyPending(): void {
  void copyText(JSON.stringify(pending.value.map(p => p.payload), null, 1), '崩溃记录')
}
function copyCurrent(): void {
  void copyText(JSON.stringify(diag.snapshot(), null, 1), '当前面包屑')
}

// 关的是「诊断」：清掉显式写的开关，回到这台设备的默认（默认带的有界渲染不动：桌面 tail，触屏 tail + ime，#296 / #317）。
// 不用 off：off 会把默认的有界渲染也永久关掉，用户只是不想再录了，不该因此回到会卡的旧行为。
function turnOff(): void {
  const u = new URL(window.location.href)
  u.searchParams.set('rm_diag', 'default')
  window.location.assign(u.toString())
}

onMounted(() => {
  // 等应用把登录态与首屏数据忙完再发，免得和首屏抢
  if (pending.value.length > 0) window.setTimeout(() => void sendPending(), 2500)
})
</script>

<template>
  <div v-if="diag.active || pending.length > 0 || sentIds.length > 0" data-testid="diag-root">
    <div
      v-if="(pending.length > 0 || sentIds.length > 0) && !bannerDismissed"
      class="fixed left-1/2 top-2 z-[130] w-[min(92vw,540px)] -translate-x-1/2 rounded-sm border border-destructive/50 bg-background/95 p-3 text-xs shadow-lg backdrop-blur"
      data-testid="diag-crash-banner"
      role="alert"
    >
      <div class="font-medium text-destructive">检测到上一次页面异常退出（疑似渲染进程崩溃）</div>
      <div class="mt-1 text-muted-foreground">
        <template v-if="pending.length === 0">诊断记录已上报（编号 {{ sentIds.map(i => '#' + i).join('、') }}），可以告诉 Agent 去读取。</template>
        <template v-else-if="sending">正在上报诊断记录……</template>
        <template v-else>
          诊断记录 {{ pending.length }} 份{{ failed ? '：' + failed : '，稍后会自动上报' }}。
        </template>
      </div>
      <div class="mt-2 flex flex-wrap gap-2">
        <button
          v-if="pending.length > 0"
          type="button"
          class="cursor-pointer rounded-xs border border-border px-2 py-0.5 hover:border-primary/60"
          :disabled="sending"
          data-testid="diag-send"
          @click="sendPending"
        >立即上报</button>
        <button
          v-if="pending.length > 0"
          type="button"
          class="cursor-pointer rounded-xs border border-border px-2 py-0.5 hover:border-primary/60"
          data-testid="diag-copy-pending"
          @click="copyPending"
        >复制记录</button>
        <button
          type="button"
          class="cursor-pointer rounded-xs border border-border px-2 py-0.5 hover:border-primary/60"
          data-testid="diag-dismiss"
          @click="bannerDismissed = true"
        >知道了</button>
        <span v-if="copied" class="self-center text-muted-foreground">已复制{{ copied }}</span>
      </div>
    </div>

    <div v-if="diag.active && !quiet" class="fixed bottom-1 left-1 z-[120] font-mono text-[10px]" data-testid="diag-badge-wrap">
      <button
        type="button"
        class="cursor-pointer select-none rounded-xs border px-1.5 py-px opacity-80 hover:opacity-100"
        :class="
          rec.phase === 'recording'
            ? 'border-red-500/70 bg-red-500/20 text-red-700 opacity-100 dark:text-red-300'
            : 'border-amber-500/60 bg-amber-500/15 text-amber-700 dark:text-amber-300'
        "
        data-testid="diag-badge"
        :data-flags="diag.flags.join(',')"
        :data-rec="rec.phase"
        @click="onBadgeClick"
      >
        <template v-if="rec.phase === 'recording'">● 录制中 {{ Math.round(rec.elapsedMs / 1000) }}s · 点这里停止并上报</template>
        <template v-else-if="rec.phase === 'ready'">录制完成 · 点开上报</template>
        <template v-else>
          诊断 · {{ diag.flags.join(' · ') }}
          <span
            v-if="jankOn"
            class="font-semibold"
            :class="!jankSupported ? 'text-destructive' : jankTone === 'good' ? 'text-emerald-700 dark:text-emerald-300' : jankTone === 'bad' ? 'text-red-700 dark:text-red-300' : ''"
            :data-jank-rating="jankSupported ? jankTone : 'unsupported'"
            :data-jank-count="jankStats.count"
            data-testid="diag-jank-meter"
          >· {{ jankSupported ? jankBadgeText(jankStats) : '抖 ✕（浏览器不支持）' }}</span>
        </template>
      </button>
      <div
        v-if="open"
        class="absolute bottom-6 left-0 w-[min(90vw,340px)] space-y-2 rounded-sm border border-border bg-background/95 p-3 text-[11px] shadow-lg backdrop-blur"
        data-testid="diag-panel"
      >
        <div class="font-medium">诊断模式已开启（#290 崩溃排查{{ jankOn ? ' · #305 页面抖动' : '' }}）</div>
        <ul class="space-y-1 text-muted-foreground">
          <li v-for="f in diag.flags" :key="f"><span class="text-foreground">{{ f }}</span>：{{ FLAG_HELP[f] }}</li>
        </ul>
        <div v-if="diag.defaulted.length > 0" class="text-muted-foreground" data-testid="diag-defaults">
          这台设备默认还带着 <span class="text-foreground">{{ diag.defaulted.join('、') }}</span>：录到的就是默认行为；想连默认也关掉（回到旧行为做对比），地址栏加 <span class="text-foreground">?rm_diag=off</span>。
        </div>
        <div class="text-muted-foreground">没写在上面{{ diag.defaulted.length > 0 ? '（也不在默认里）' : '' }}的新行为都保持旧版（与之前不崩的版本一致）。页面在后台记录最近发生的事；万一崩溃，重新打开后会自动上报。</div>
        <div class="flex flex-wrap gap-2">
          <button type="button" class="cursor-pointer rounded-xs border border-border px-2 py-0.5 hover:border-primary/60" data-testid="diag-manual" @click="sendManual">上报当前记录</button>
          <button type="button" class="cursor-pointer rounded-xs border border-border px-2 py-0.5 hover:border-primary/60" data-testid="diag-copy" @click="copyCurrent">复制</button>
          <button type="button" class="cursor-pointer rounded-xs border border-destructive/50 px-2 py-0.5 text-destructive hover:bg-destructive/10" title="开关在页面加载时读取：关闭会重新加载页面并回到首页，之后再打开会话回到这台设备的默认行为（桌面默认有界渲染；手机默认有界渲染 + 输入法守卫）" data-testid="diag-off" @click="turnOff">关闭诊断</button>
        </div>
        <div v-if="jankOn" class="space-y-1.5 border-t border-border pt-2" data-testid="diag-jank">
          <div class="font-medium">页面抖动记录（#305）</div>
          <div v-if="!jankSupported" class="text-destructive" data-testid="diag-jank-unsupported">这个浏览器不提供版面偏移记录（需要 Chrome / Edge 一类的浏览器）：记不了抖动，上报里的数字全是 0 不代表页面稳。</div>
          <template v-else>
            <div class="text-muted-foreground" data-testid="diag-jank-line">{{ jankLine(jankStats) }}</div>
            <ul v-if="jankTop.length > 0" class="space-y-0.5 text-muted-foreground" data-testid="diag-jank-top">
              <li v-for="c in jankTop" :key="c.d" class="break-all">{{ culpritLine(c) }}</li>
            </ul>
            <ol class="list-decimal space-y-0.5 pl-4 text-muted-foreground">
              <li>刷新（或打开）会觉得抖的页面，先别点别的，等约 10 秒；从侧栏点进去也行，点进去后头半秒内的偏移会单独列出。</li>
              <li>点下面的「上报抖动记录」，再告诉 Agent「抖动记录已上报」。</li>
            </ol>
            <div class="text-muted-foreground">只记数字、标签名、类名和 data-testid，不记任何文字内容，也不改变页面行为。</div>
            <div class="flex flex-wrap gap-2">
              <button type="button" class="cursor-pointer rounded-xs border border-border px-2 py-0.5 hover:border-primary/60" data-testid="diag-jank-send" @click="sendManual">上报抖动记录</button>
              <button type="button" class="cursor-pointer rounded-xs border border-border px-2 py-0.5 hover:border-primary/60" data-testid="diag-jank-reset" @click="resetJank">清零重记</button>
            </div>
          </template>
        </div>
        <div class="space-y-1.5 border-t border-border pt-2" data-testid="diag-rec">
          <div class="font-medium">录制一次卡顿（输入法弹起 / 收起）</div>
          <template v-if="rec.phase === 'ready'">
            <div class="text-muted-foreground" data-testid="diag-rec-headline">{{ recReady ? recordHeadline(recReady) : recHeadline }}</div>
            <div v-if="recSent === -1" class="text-destructive" data-testid="diag-rec-failed">上报没成功，记录还留在本机：可以重试，或复制后发给 Agent。</div>
            <div class="flex flex-wrap gap-2">
              <button type="button" class="cursor-pointer rounded-xs border border-border px-2 py-0.5 hover:border-primary/60" :disabled="recBusy" data-testid="diag-rec-send" @click="retryRec">{{ recBusy ? '上报中……' : '上报' }}</button>
              <button type="button" class="cursor-pointer rounded-xs border border-border px-2 py-0.5 hover:border-primary/60" data-testid="diag-rec-copy" @click="copyRec">复制</button>
              <button type="button" class="cursor-pointer rounded-xs border border-border px-2 py-0.5 hover:border-primary/60" data-testid="diag-rec-discard" @click="discardRec">丢弃</button>
            </div>
          </template>
          <template v-else>
            <ol class="list-decimal space-y-0.5 pl-4 text-muted-foreground">
              <li>点「开始录制」，面板收起，左下角变成红色计时。</li>
              <li>照常操作一遍：点底部输入框唤起输入法、打几个字、收起；页面上有待处理的确认卡，就再点一次确认卡里的输入框、打字、收起。</li>
              <li>点左下角的红色计时即「停止并上报」（最长 90 秒自动停止，不会自动上报）。</li>
            </ol>
            <div class="text-muted-foreground">只记数字、类名和时间，不记任何文字内容，也不改变页面行为；录制期间页面会比平时略慢一点点。</div>
            <div class="flex flex-wrap items-center gap-2">
              <button type="button" class="cursor-pointer rounded-xs border border-red-500/60 px-2 py-0.5 text-red-700 hover:bg-red-500/10 dark:text-red-300" data-testid="diag-rec-start" @click="startRec">开始录制</button>
              <span v-if="recSent !== null && recSent > 0" class="text-muted-foreground" data-testid="diag-rec-result">已上报（编号 #{{ recSent }}）{{ recHeadline ? '：' + recHeadline : '' }}</span>
            </div>
          </template>
        </div>
        <div v-if="manualSent !== null" class="text-muted-foreground" data-testid="diag-manual-result">{{ manualSent > 0 ? `已上报（编号 #${manualSent}）` : '上报没成功' }}</div>
        <div v-if="copied && pending.length === 0" class="text-muted-foreground">已复制{{ copied }}</div>
      </div>
    </div>
  </div>
</template>
