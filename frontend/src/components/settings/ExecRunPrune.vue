<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { useTerminalStore } from '@/stores/terminal'
import { UnlockCancelled, toApiError, type PrunePreview } from '@/api/terminal'
import {
  DAYS_FALLBACK,
  parseDays,
  pruneConfirmDescription,
  prunePreviewText,
  supportsRetentionEdit,
} from '@/lib/terminal/retention'
import Button from '../ui/button/Button.vue'
import { Input } from '../ui/input'
import ConfirmDialog from '../terminal/ConfirmDialog.vue'

// 手动清理模型运行记录（#363）：先预览「清理 N 天前已结束的记录会删掉什么」（只读，不改任何数据），
// 再带着预览的截止时间与条数确认；服务端在事务里复核条数，预览之后数据变了就一条不删、让你重新预览。
// 只会删已结束的记录；进行中与待批准的永远不动。需要再次验证密码，并写入审计。
const terminal = useTerminalStore()
const retention = computed(() => terminal.status?.retention ?? null)
const supported = computed(() => supportsRetentionEdit(retention.value))
const maxDays = computed(() => terminal.prefs?.limits.prune_days_max ?? DAYS_FALLBACK.max)

const PRESETS = [30, 90, 180, 365]
const draft = ref('')
const preview = ref<PrunePreview | null>(null)
const busy = ref(false)
const error = ref('')
const confirmOpen = ref(false)

const parsed = computed(() => parseDays(draft.value, { min: 1, max: maxDays.value }, true, '所有已结束的记录'))
const hint = computed(() => (draft.value.trim() !== '' && !parsed.value.ok ? parsed.value.message : ''))

// 改了天数，之前的预览就不作数了。
watch(draft, () => {
  preview.value = null
  error.value = ''
})

function pick(n: number) {
  draft.value = String(n)
}

async function runPreview() {
  const p = parsed.value
  if (!p.ok) {
    error.value = p.message
    return
  }
  busy.value = true
  error.value = ''
  try {
    preview.value = await terminal.previewRunPrune(p.value)
  } catch (e) {
    if (e instanceof UnlockCancelled) return
    preview.value = null
    error.value = toApiError(e).message
  } finally {
    busy.value = false
  }
}

async function doPrune() {
  const pv = preview.value
  if (!pv) return
  busy.value = true
  error.value = ''
  try {
    const n = await terminal.confirmRunPrune(pv.cutoff, pv.count)
    confirmOpen.value = false
    preview.value = null
    toast.success(n > 0 ? `已清理 ${n} 条运行记录` : '没有需要清理的记录', { duration: 3000 })
  } catch (e) {
    if (e instanceof UnlockCancelled) return
    confirmOpen.value = false
    const err = toApiError(e)
    error.value = err.message
    // 预览之后数据变了：旧预览作废，让用户重新预览。
    if (err.code === 'prune_changed') preview.value = null
    toast.error(`清理失败：${err.message}`, { duration: 4000 })
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <section
    v-if="supported"
    class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5"
    aria-label="手动清理模型运行记录"
    data-testid="pref-run-prune"
  >
    <div class="flex items-center gap-2 flex-wrap">
      <div class="text-xs font-mono font-medium text-foreground">手动清理模型运行记录</div>
      <span class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono bg-primary/10 border border-primary/30 text-primary">服务端数据库 · 先预览再确认</span>
    </div>

    <div class="flex items-center gap-2 flex-wrap">
      <span class="text-xs text-muted-foreground">清理</span>
      <Input
        v-model="draft"
        type="text"
        inputmode="numeric"
        autocomplete="off"
        placeholder="天数"
        class="h-7 w-24 rounded-sm px-2 text-xs font-mono tabular-nums"
        aria-label="清理多少天前已结束的运行记录"
        :disabled="busy"
        data-testid="pref-run-prune-input"
        @keydown.enter.prevent="runPreview"
      />
      <span class="text-xs text-muted-foreground">天前已结束的记录</span>
      <Button
        variant="outline"
        size="sm"
        class="h-7 px-3 rounded-sm text-xs"
        :disabled="busy || draft.trim() === '' || !parsed.ok"
        data-testid="pref-run-prune-preview-btn"
        @click="runPreview"
      >预览</Button>
    </div>
    <div class="flex items-center gap-1.5 flex-wrap">
      <span class="text-[10px] text-muted-foreground">常用</span>
      <button
        v-for="n in PRESETS"
        :key="n"
        type="button"
        class="h-6 px-2 rounded-sm border text-[11px] font-mono tabular-nums cursor-pointer transition-colors border-border/80 text-muted-foreground hover:text-foreground hover:bg-muted disabled:opacity-50 disabled:cursor-default"
        :disabled="busy"
        :data-testid="`pref-run-prune-preset-${n}`"
        @click="pick(n)"
      >{{ n }}</button>
      <button
        type="button"
        class="h-6 px-2 rounded-sm border text-[11px] font-mono cursor-pointer transition-colors border-border/80 text-muted-foreground hover:text-foreground hover:bg-muted disabled:opacity-50 disabled:cursor-default"
        :disabled="busy"
        data-testid="pref-run-prune-preset-0"
        @click="pick(0)"
      >0（全部已结束的）</button>
    </div>

    <p v-if="error" class="text-[10px] text-destructive" role="alert" data-testid="pref-run-prune-error">{{ error }}</p>
    <p v-else-if="hint" class="text-[10px] text-destructive" data-testid="pref-run-prune-hint">{{ hint }}</p>

    <div v-if="preview" class="space-y-2" data-testid="pref-run-prune-result">
      <p class="text-[11px] leading-relaxed" :class="preview.count > 0 ? 'text-amber-600 dark:text-amber-400' : 'text-muted-foreground'" data-testid="pref-run-prune-preview">
        {{ prunePreviewText(preview) }}
      </p>
      <Button
        v-if="preview.count > 0"
        variant="destructive"
        size="sm"
        class="h-7 px-3 rounded-sm text-xs"
        :disabled="busy"
        data-testid="pref-run-prune-confirm-btn"
        @click="confirmOpen = true"
      >清理这 {{ preview.count }} 条…</Button>
    </div>

    <p class="text-[10px] leading-relaxed text-muted-foreground">
      这是在每天一次的自动清理之外，立刻清理一批已结束的运行记录（例如想马上腾出空间，或不想再保留某段时间之前的命令历史）。
      预览不改任何数据；确认时服务端会再核对一次条数，预览之后又有记录结束、条数对不上，就一条都不删，请重新预览。
      进行中与待批准的记录永远不会被清理，主机上的原始输出不受影响；删除的记录无法恢复。
    </p>

    <ConfirmDialog
      :open="confirmOpen"
      title="确认清理这些运行记录？"
      :description="preview ? pruneConfirmDescription(preview) : ''"
      confirm-text="确认清理"
      destructive
      :busy="busy"
      @update:open="(v: boolean) => (confirmOpen = v)"
      @confirm="doPrune"
    />
  </section>
</template>
