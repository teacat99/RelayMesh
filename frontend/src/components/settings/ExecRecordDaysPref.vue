<script setup lang="ts">
import { computed, ref } from 'vue'
import { toast } from 'vue-sonner'
import { useTerminalStore } from '@/stores/terminal'
import { UnlockCancelled, toApiError } from '@/api/terminal'
import {
  DAYS_FALLBACK,
  recordDaysDefaultText,
  recordDaysText,
  supportsRetentionEdit,
  tightenRecordDaysDescription,
  tightensRecordDays,
} from '@/lib/terminal/retention'
import ConfirmDialog from '../terminal/ConfirmDialog.vue'
import ExecDaysField from './ExecDaysField.vue'

// 终端记录保留期（#363）：Hub 下发给所有主机的上限，结束超过这么多天的会话记录由主机清理。
// 它在环境变量 RELAYMESH_TERMINAL_RECORD_DAYS 之外多了一条界面里的设置路径：改动需要再次验证密码并写入审计；
// 「恢复默认」回到环境变量给的值。收紧（含从「不额外限制」改成有限）会让主机丢掉更早的记录，所以要二次确认；放宽不需要。
const terminal = useTerminalStore()
const retention = computed(() => terminal.status?.retention ?? null)
// 旧版 Hub 没有来源字段：整块不显示（只读的「保留期」一行仍在上面）。
const supported = computed(() => supportsRetentionEdit(retention.value))
const limits = computed(() => ({
  min: terminal.prefs?.limits.record_days_min ?? DAYS_FALLBACK.min,
  max: terminal.prefs?.limits.record_days_max ?? DAYS_FALLBACK.max,
}))
const current = computed(() => retention.value?.record_days ?? 0)
const defaultDays = computed(() => retention.value?.record_days_default ?? 0)

const saving = ref(false)
const error = ref('')
const confirmOpen = ref(false)
// 等二次确认的修改：value 是要提交的（null = 恢复默认），target 是它生效后的天数（用于文案）。
const pending = ref<{ value: number | null; target: number } | null>(null)

async function commit(value: number | null) {
  saving.value = true
  error.value = ''
  try {
    await terminal.saveRetentionDays({ record_days: value })
    if (value === null) toast.success(`已恢复默认：${recordDaysText(defaultDays.value)}`, { duration: 2500 })
    else if (value === 0) toast.success('已取消额外限制：终端记录按主机本机配置保留', { duration: 2500 })
    else toast.success(`已设置：终端记录最多保留 ${value} 天`, { duration: 2500 })
  } catch (e) {
    if (e instanceof UnlockCancelled) return
    error.value = toApiError(e).message
    toast.error(`保存失败：${error.value}`, { duration: 4000 })
  } finally {
    saving.value = false
  }
}

function request(value: number | null) {
  error.value = ''
  const target = value === null ? defaultDays.value : value
  if (tightensRecordDays(current.value, target)) {
    pending.value = { value, target }
    confirmOpen.value = true
    return
  }
  void commit(value)
}

function onConfirm() {
  const p = pending.value
  confirmOpen.value = false
  pending.value = null
  if (p) void commit(p.value)
}
</script>

<template>
  <section
    v-if="supported && retention"
    class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5"
    aria-label="终端记录保留期"
    data-testid="pref-record-days"
  >
    <div class="flex items-center gap-2 flex-wrap">
      <div class="text-xs font-mono font-medium text-foreground">终端记录保留期</div>
      <span class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono bg-primary/10 border border-primary/30 text-primary">所有主机 · 服务端设置</span>
      <span
        class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono border bg-muted/60 border-border/70 text-muted-foreground"
        data-testid="pref-record-days-state"
      >{{ recordDaysText(current) }}</span>
    </div>

    <ExecDaysField
      testid="pref-record-days"
      label="终端记录保留天数"
      :current="current"
      :limits="limits"
      :allow-zero="true"
      :presets="[7, 14, 30, 90, 180, 365]"
      :source="retention.record_days_source"
      :default-text="recordDaysDefaultText(defaultDays)"
      placeholder="不额外限制"
      :busy="saving"
      :error="error"
      @apply="(n: number) => request(n)"
      @restore="request(null)"
    />

    <p class="text-[10px] leading-relaxed text-muted-foreground">
      终端记录保存在每台主机本机；这里的保留期是 Hub 下发给所有主机的上限，只会让主机本机的配置更严格，不会放宽。结束超过保留期的会话记录由主机定期清理，
      仍在运行的会话与无痕会话不受影响。收紧保留期（含从「不额外限制」改成有限）会让主机很快清理一次，丢掉的记录无法恢复，所以需要二次确认、再次验证密码，并写入审计日志；放宽不需要确认。
    </p>

    <ConfirmDialog
      :open="confirmOpen"
      title="确认收紧终端记录保留期？"
      :description="pending ? tightenRecordDaysDescription(pending.target) : ''"
      confirm-text="确认收紧"
      destructive
      :busy="saving"
      @update:open="(v: boolean) => { confirmOpen = v; if (!v) pending = null }"
      @confirm="onConfirm"
    />
  </section>
</template>
