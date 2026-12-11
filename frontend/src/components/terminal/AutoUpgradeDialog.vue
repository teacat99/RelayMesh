<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { CircleCheck, Copy, Info, Loader2, LockKeyhole, RefreshCw, TriangleAlert } from 'lucide-vue-next'
import { Dialog, DialogContent, DialogHeader, DialogTitle, DialogDescription } from '../ui/dialog'
import Button from '../ui/button/Button.vue'
import { useTerminalStore } from '../../stores/terminal'
import { UnlockCancelled, toApiError, type AutoUpgradeMode } from '../../api/terminal'
import { copyText } from '../../lib/terminal/clipboard'
import { hostTitle } from '../../lib/terminal/format'
import { autoUpgradeChip } from '../../lib/terminal/autoUpgrade'
import {
  AUTO_MODE_CHOICES,
  HOST_ONLY_COMMANDS,
  REMOTE_SCOPE_NOTE,
  SILENT_CONFIRM_TEXT,
  autoCurrentSentence,
  autoDialogExplain,
  autoDialogKind,
  autoSetErrorText,
  gateNotice,
} from '../../lib/terminal/autoUpgradeRemote'

// 一台主机的「自动升级」设置（#362）。自动升级始终是主机自己去取新版本，服务端不会把程序推送到主机上：
//   - 支持远程设置的 Agent（Linux 上由 systemd 管理的常驻服务，较新版本）：管理员在这里切换模式（关闭 / 提示 / 静默），
//     由 Agent 自己把模式写进主机上的同意文件并回执；服务端既不碰也看不到那个文件，时间段 / 信任公钥 / 空闲条件仍只能在主机上改；
//   - 较早的 Agent：只能在主机上用命令设置，这里给出命令；
//   - 不支持的 Agent / 不在线的主机：只说明原因与下一步。
// 服务端另有一道「总闸」（设置 › 终端偏好 › Agent 自动升级，默认关闭）：关着时设置不会有任何动静，这里会明说。
const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{ code: string }>()
const store = useTerminalStore()

const host = computed(() => store.hosts.find(h => h.machine_code === props.code))
const kind = computed(() => (host.value ? autoDialogKind(host.value) : 'offline'))

// ---------- 刚设置成功之后的过渡 ----------
// Agent 写好同意文件后会自己重新握手（几秒内）：这期间主机卡片可能短暂离线、或还显示旧模式。
// 用回执里的模式顶上，并且不把这段重连说成「主机离线」；主机清单赶上来（模式一致）或超过 20 秒就不再顶。
const SETTLE_MS = 20_000
const confirmed = ref<{ mode: AutoUpgradeMode; at: number } | null>(null)
let settleTimer: ReturnType<typeof setTimeout> | null = null
function clearSettle() {
  if (settleTimer) clearTimeout(settleTimer)
  settleTimer = null
  confirmed.value = null
}
function startSettle(mode: AutoUpgradeMode) {
  if (settleTimer) clearTimeout(settleTimer)
  confirmed.value = { mode, at: Date.now() }
  settleTimer = setTimeout(clearSettle, SETTLE_MS)
}
watch(
  () => [host.value?.online, host.value?.auto_upgrade] as const,
  ([online, mode]) => {
    if (confirmed.value && online && mode === confirmed.value.mode) clearSettle()
  },
)
onBeforeUnmount(clearSettle)

const reconnecting = computed(() => !!confirmed.value && !!host.value && !host.value.online)
const shownMode = computed<AutoUpgradeMode | undefined>(() => confirmed.value?.mode ?? host.value?.auto_upgrade)
/** 对话框形态：刚设置成功、Agent 正在重连时仍按「可以设置」显示，只是按钮暂停。 */
const shownKind = computed(() => (reconnecting.value ? 'remote' : kind.value))

// ---------- 总闸 ----------
// 设置成功的响应里带着服务端此刻的总闸状态，比页面上上一次轮询到的更新；总闸的偏好一旦变了就以偏好为准。
const gateAtSet = ref<boolean | undefined>(undefined)
watch(
  () => store.agentAutoUpgrade,
  () => (gateAtSet.value = undefined),
)
const gate = computed(() => gateAtSet.value ?? store.agentAutoUpgrade)
const gateText = computed(() => gateNotice(gate.value, shownMode.value))

// ---------- 状态 ----------
// 总闸关着时主机卡片的标签只会说「总闸关」，与上面的总闸提醒是同一件事，不重复；刚设置成功的几秒里旧的检查结果不再有意义，也不显示。
const status = computed(() => (host.value && !confirmed.value && gate.value !== false ? autoUpgradeChip(host.value, store.agentAutoUpgrade) : null))
const explain = computed(() => autoDialogExplain(shownKind.value))
const hint = computed(() => AUTO_MODE_CHOICES.find(c => c.id === shownMode.value)?.hint ?? '')

// ---------- 设置 ----------
const pending = ref<AutoUpgradeMode | null>(null)
const confirming = ref(false)
const failure = ref('')
const locked = computed(() => pending.value !== null || reconnecting.value)

watch([open, () => props.code], () => {
  confirming.value = false
  failure.value = ''
  gateAtSet.value = undefined
  if (!open.value) return
  clearSettle()
})

function choose(m: AutoUpgradeMode) {
  if (locked.value || m === shownMode.value) return
  failure.value = ''
  // 静默是「无人值守时自己升级」的方向，多确认一步；别的模式直接生效（随时能改回来）。
  if (m === 'silent') {
    confirming.value = true
    return
  }
  confirming.value = false
  void apply(m)
}

async function apply(m: AutoUpgradeMode) {
  if (!host.value || pending.value) return
  confirming.value = false
  failure.value = ''
  pending.value = m
  try {
    const r = await store.setHostAutoUpgrade(props.code, m)
    gateAtSet.value = r.gate
    startSettle(r.mode)
    toast.success(`已把这台主机的自动升级设为「${AUTO_MODE_CHOICES.find(c => c.id === r.mode)?.label ?? r.mode}」（Agent 已确认）`)
  } catch (e) {
    // 取消解锁不是故障：什么都没有发生。
    if (e instanceof UnlockCancelled) return
    const err = toApiError(e)
    const reason = typeof err.data.reason === 'string' ? err.data.reason : undefined
    failure.value = autoSetErrorText(err.code, reason, err.message)
  } finally {
    pending.value = null
  }
}

async function copyCommand(command: string) {
  if (await copyText(command)) toast.success('已复制命令')
  else toast.error('复制失败，请手动选中命令复制')
}

const seg = 'h-8 px-3 text-xs border border-border/70 -ml-px first:ml-0 first:rounded-l-sm last:rounded-r-sm transition-colors'
const segOn = 'bg-primary text-primary-foreground border-primary relative z-10'
const segOff = 'bg-background text-muted-foreground hover:text-foreground hover:bg-muted'
</script>

<template>
  <Dialog v-model:open="open">
    <!-- 标题栏右侧给关闭按钮留了位置（pr-12）；DialogContent 的 showClose 是布尔属性，不写就是 false，必须显式打开。 -->
    <DialogContent class="max-w-xl rounded-sm p-0 gap-0 max-h-[90vh] overflow-y-auto" :show-close="true" data-testid="auto-upgrade-dialog" :data-kind="shownKind">
      <DialogHeader class="px-5 pt-5 pb-3 text-left space-y-1 pr-12">
        <DialogTitle class="text-sm font-bold flex items-center gap-2">
          <RefreshCw class="w-4 h-4 text-muted-foreground" />
          <span class="truncate">自动升级<template v-if="host"> · {{ hostTitle(host) }}</template></span>
        </DialogTitle>
        <DialogDescription class="text-xs leading-relaxed text-muted-foreground" data-testid="auto-dialog-summary">
          <template v-if="!host">这台主机已经不存在了。</template>
          <template v-else-if="shownMode">{{ autoCurrentSentence(shownMode) }}</template>
          <template v-else>让这台主机自己检查并升级 Agent：模式由主机上的 Agent 保管，服务端不会把程序推送到主机上。</template>
        </DialogDescription>
      </DialogHeader>

      <div v-if="host" class="px-5 pb-5 space-y-3.5">
        <!-- ========== 可以在这里设置 ========== -->
        <template v-if="shownKind === 'remote'">
          <section class="space-y-2" aria-labelledby="auto-mode-title" data-testid="auto-dialog-modes">
            <h3 id="auto-mode-title" class="text-xs font-semibold text-foreground">模式</h3>
            <div class="flex flex-wrap items-center gap-x-3 gap-y-2">
              <div class="flex" role="group" aria-label="自动升级模式">
                <button
                  v-for="c in AUTO_MODE_CHOICES"
                  :key="c.id"
                  type="button"
                  :class="[seg, shownMode === c.id ? segOn : segOff, locked && shownMode !== c.id ? 'opacity-60 cursor-not-allowed' : 'cursor-pointer']"
                  :aria-pressed="shownMode === c.id"
                  :disabled="locked"
                  :title="c.hint"
                  :data-testid="`auto-mode-${c.id}`"
                  @click="choose(c.id)"
                >
                  <Loader2 v-if="pending === c.id" class="w-3.5 h-3.5 animate-spin inline-block mr-1 -mt-0.5" />{{ c.label }}
                </button>
              </div>
              <span v-if="reconnecting" class="text-xs text-muted-foreground flex items-center gap-1.5" role="status" data-testid="auto-dialog-reconnecting">
                <Loader2 class="w-3.5 h-3.5 animate-spin" />Agent 正在重新连接以应用新设置，几秒即可
              </span>
            </div>
            <p v-if="hint" class="text-xs leading-relaxed text-muted-foreground" data-testid="auto-dialog-hint">{{ hint }}</p>
          </section>

          <!-- 静默升级：多确认一步 -->
          <div
            v-if="confirming"
            class="rounded-sm border border-amber-500/40 bg-amber-500/10 px-3 py-2.5 text-xs leading-relaxed text-amber-800 dark:text-amber-200 flex gap-1.5"
            role="alert"
            data-testid="auto-silent-confirm-box"
          >
            <TriangleAlert class="w-3.5 h-3.5 shrink-0 mt-px" />
            <div class="min-w-0 space-y-2">
              <p>{{ SILENT_CONFIRM_TEXT }}</p>
              <div class="flex flex-wrap items-center gap-2">
                <Button size="sm" class="h-7 rounded-sm text-xs" :disabled="locked" data-testid="auto-silent-confirm" @click="apply('silent')">
                  <Loader2 v-if="pending === 'silent'" class="w-3.5 h-3.5 animate-spin" />
                  确认设为静默升级
                </Button>
                <Button variant="outline" size="sm" class="h-7 rounded-sm text-xs" :disabled="locked" data-testid="auto-silent-cancel" @click="confirming = false">先不改</Button>
              </div>
            </div>
          </div>

          <!-- 被拒绝 / 超时等：留在对话框里，不只是一闪而过的提示 -->
          <div
            v-if="failure"
            class="rounded-sm border border-red-500/40 bg-red-500/10 px-3 py-2.5 text-xs leading-relaxed text-red-800 dark:text-red-200 flex gap-1.5"
            role="alert"
            data-testid="auto-dialog-failure"
          >
            <TriangleAlert class="w-3.5 h-3.5 shrink-0 mt-px" />
            <span class="min-w-0 break-words">{{ failure }}</span>
          </div>

          <p v-if="confirmed && !failure" class="text-xs leading-relaxed text-emerald-700 dark:text-emerald-300 flex gap-1.5" role="status" data-testid="auto-dialog-confirmed">
            <CircleCheck class="w-3.5 h-3.5 shrink-0 mt-px" />
            <span>Agent 已确认并写在主机上；主机卡片会在它重新连接后更新。</span>
          </p>
        </template>

        <!-- ========== 不能在这里设置：说明原因与下一步 ========== -->
        <template v-else>
          <p class="text-xs leading-relaxed text-muted-foreground flex gap-1.5" data-testid="auto-dialog-explain">
            <Info class="w-3.5 h-3.5 shrink-0 mt-px" />
            <span>{{ explain }}</span>
          </p>

          <section v-if="shownKind === 'host-only'" class="rounded-sm border border-border/80 bg-muted/40 px-3 py-2.5 text-xs leading-relaxed space-y-2" data-testid="auto-dialog-commands">
            <p class="flex gap-1.5 text-muted-foreground">
              <LockKeyhole class="w-3.5 h-3.5 shrink-0 mt-px" />
              <span>在这台主机上以运行 Agent 的身份执行（设置后几秒内主机卡片会更新）：</span>
            </p>
            <div v-for="(c, i) in HOST_ONLY_COMMANDS" :key="c.command" class="flex items-center gap-2">
              <span class="w-16 shrink-0 text-muted-foreground">{{ c.label }}</span>
              <code class="flex-1 min-w-0 truncate rounded-sm bg-background border border-border px-2 py-1 font-mono select-all" :data-testid="`auto-dialog-cmd-${i}`">{{ c.command }}</code>
              <Button variant="outline" size="sm" class="h-7 rounded-sm text-xs shrink-0" :aria-label="`复制命令：${c.label}`" @click="copyCommand(c.command)">
                <Copy class="w-3.5 h-3.5" />复制
              </Button>
            </div>
          </section>
        </template>

        <!-- 总闸 -->
        <p
          v-if="gateText"
          class="rounded-sm border px-3 py-2.5 text-xs leading-relaxed flex gap-1.5"
          :class="gateText.tone === 'warn' ? 'border-amber-500/40 bg-amber-500/10 text-amber-800 dark:text-amber-200' : 'border-border/80 bg-muted/40 text-muted-foreground'"
          :role="gateText.tone === 'warn' ? 'alert' : 'status'"
          :data-tone="gateText.tone"
          data-testid="auto-dialog-gate"
        >
          <TriangleAlert v-if="gateText.tone === 'warn'" class="w-3.5 h-3.5 shrink-0 mt-px" />
          <Info v-else class="w-3.5 h-3.5 shrink-0 mt-px" />
          <span>{{ gateText.text }}</span>
        </p>

        <!-- 最近的状态：与主机卡片上的小标签同一份逻辑（最近一次检查 / 裁决 / 升级） -->
        <section v-if="status" class="rounded-sm border border-border/80 px-3 py-2.5 text-xs leading-relaxed space-y-0.5" data-testid="auto-dialog-status" :data-tone="status.tone">
          <h3 class="font-semibold text-foreground">{{ status.text }}</h3>
          <p class="text-muted-foreground break-words">{{ status.title }}</p>
        </section>

        <p v-if="shownKind === 'remote'" class="text-xs leading-relaxed text-muted-foreground flex gap-1.5" data-testid="auto-dialog-scope">
          <Info class="w-3.5 h-3.5 shrink-0 mt-px" />
          <span>{{ REMOTE_SCOPE_NOTE }}</span>
        </p>
      </div>
    </DialogContent>
  </Dialog>
</template>
