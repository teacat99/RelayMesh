<script setup lang="ts">
import { computed, ref } from 'vue'
import { toast } from 'vue-sonner'
import { useTerminalStore } from '@/stores/terminal'
import { UnlockCancelled, toApiError, type RetentionSaveResult } from '@/api/terminal'
import {
  DAYS_FALLBACK,
  parsePruneConfirmRequired,
  runDaysDefaultText,
  shortenRunDaysDescription,
  supportsRetentionEdit,
  type PruneConfirmRequired,
} from '@/lib/terminal/retention'
import ConfirmDialog from '../terminal/ConfirmDialog.vue'
import ExecDaysField from './ExecDaysField.vue'

// 模型运行记录保留期（#363）：保存在 Hub 库里的运行记录，Hub 每天清理一次结束超过这么多天的（进行中与待批准的永远不删）。
// 改长不会删任何东西；改短时，服务端先数出「现有记录里会进入清理范围」的条数，有的话要二次确认（带着这个条数），
// 确认后才保存并立刻清理——所以界面上看到的条数就是实际删除的条数，中途变了会重新确认。
const terminal = useTerminalStore()
const retention = computed(() => terminal.status?.retention ?? null)
const supported = computed(() => supportsRetentionEdit(retention.value))
const limits = computed(() => ({
  min: terminal.prefs?.limits.run_days_min ?? DAYS_FALLBACK.min,
  max: terminal.prefs?.limits.run_days_max ?? DAYS_FALLBACK.max,
}))
const current = computed(() => retention.value?.run_days ?? 0)
const defaultDays = computed(() => retention.value?.run_days_default ?? 30)

const saving = ref(false)
const error = ref('')
const confirmOpen = ref(false)
const confirmInfo = ref<PruneConfirmRequired | null>(null)
// 等确认的修改：数字 = 设置，null = 恢复默认。
const pendingValue = ref<number | null | undefined>(undefined)

function doneText(value: number | null, r: RetentionSaveResult): string {
  const head = value === null ? `已恢复默认：${runDaysDefaultText(defaultDays.value)}` : `已设置：模型运行记录保留 ${value} 天`
  if (r.pruned && r.pruned > 0) return `${head}；已清理 ${r.pruned} 条超期记录`
  if (r.prune_deferred) return `${head}；超期记录留给每天一次的定时清理`
  return head
}

async function commit(value: number | null, confirmPrune?: number) {
  saving.value = true
  error.value = ''
  try {
    const body: { run_days: number | null; confirm_prune?: number } = { run_days: value }
    if (confirmPrune !== undefined) body.confirm_prune = confirmPrune
    const r = await terminal.saveRetentionDays(body)
    confirmOpen.value = false
    confirmInfo.value = null
    pendingValue.value = undefined
    toast.success(doneText(value, r), { duration: 3500 })
  } catch (e) {
    if (e instanceof UnlockCancelled) return
    const err = toApiError(e)
    const need = err.status === 409 ? parsePruneConfirmRequired(err.code, err.data) : null
    if (need) {
      // 第一次：告诉用户会删多少；确认之后条数又变了：用新的数字再确认一次，不替用户做决定。
      confirmInfo.value = need
      pendingValue.value = value
      confirmOpen.value = true
      return
    }
    confirmOpen.value = false
    error.value = err.message
    toast.error(`保存失败：${error.value}`, { duration: 4000 })
  } finally {
    saving.value = false
  }
}

function request(value: number | null) {
  error.value = ''
  void commit(value)
}

function onConfirm() {
  const info = confirmInfo.value
  const value = pendingValue.value
  if (!info || value === undefined) {
    confirmOpen.value = false
    return
  }
  void commit(value, info.wouldDelete)
}

function onOpenChange(v: boolean) {
  confirmOpen.value = v
  if (!v) {
    confirmInfo.value = null
    pendingValue.value = undefined
  }
}
</script>

<template>
  <section
    v-if="supported && retention"
    class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5"
    aria-label="模型运行记录保留期"
    data-testid="pref-run-days"
  >
    <div class="flex items-center gap-2 flex-wrap">
      <div class="text-xs font-mono font-medium text-foreground">模型运行记录保留期</div>
      <span class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono bg-primary/10 border border-primary/30 text-primary">服务端数据库 · 服务端设置</span>
      <span
        class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono border bg-muted/60 border-border/70 text-muted-foreground"
        data-testid="pref-run-days-state"
      >保留 {{ current }} 天</span>
    </div>

    <ExecDaysField
      testid="pref-run-days"
      label="模型运行记录保留天数"
      :current="current"
      :limits="limits"
      :allow-zero="false"
      :presets="[7, 14, 30, 90, 180, 365]"
      :source="retention.run_days_source"
      :default-text="runDaysDefaultText(defaultDays)"
      :busy="saving"
      :error="error"
      @apply="(n: number) => request(n)"
      @restore="request(null)"
    />

    <p class="text-[10px] leading-relaxed text-muted-foreground">
      超过保留期的已结束运行记录由 Hub 每天清理一次；进行中与待批准的记录永远不会被清理，主机上的原始输出仍按主机的保留期处理。
      改长不会删除任何东西；改短时，如果现有记录里有超期的，会先告诉你条数、确认之后才保存并立刻清理，丢掉的记录无法恢复。修改需要再次验证密码，并写入审计日志。
    </p>

    <ConfirmDialog
      :open="confirmOpen"
      title="确认缩短运行记录保留期？"
      :description="confirmInfo ? shortenRunDaysDescription(confirmInfo) : ''"
      confirm-text="确认并清理"
      destructive
      :busy="saving"
      @update:open="onOpenChange"
      @confirm="onConfirm"
    />
  </section>
</template>
