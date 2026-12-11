<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { AlertTriangle, Hourglass } from 'lucide-vue-next'
import { settingsApi } from '@/api/client'
import type { UpgradeFrontInfo } from '@/api/types'
import { useSettingsStore } from '@/stores/settings'
import {
  UPGRADE_HOLD_MAX_SECONDS,
  UPGRADE_HOLD_OPTIONS,
  effectiveUpgradeHold,
  formatUpgradeHold,
  parseUpgradeHoldInput,
  upgradeFrontStatus,
  upgradeHoldExplain,
  upgradeHoldMismatch,
} from '@/lib/upgradeHold'

// 升级前置门的等待时长（#341）：热更新时 Hub 要停一停再起（约 10 秒）。部署了升级前置门的安装里，这期间到达的调用不会失败，
// 而是先等 Hub 起来再送达；等满这里设置的时长仍没起来，才收到「升级中，约 N 秒后再试」。选项点一下就保存，对新到达的请求立即生效
// （前置门每 2 秒读一次配置）。

const settingsStore = useSettingsStore()
const info = ref<UpgradeFrontInfo | null>(null)
const customDraft = ref('')
let refreshTimer: ReturnType<typeof setTimeout> | null = null

const current = computed(() => effectiveUpgradeHold(settingsStore.settings.upgradeHoldSeconds))
const isPreset = computed(() => UPGRADE_HOLD_OPTIONS.some(o => o.value === current.value))
const status = computed(() => upgradeFrontStatus(info.value))
const mismatch = computed(() => upgradeHoldMismatch(settingsStore.settings.upgradeHoldSeconds, info.value))

async function load() {
  try {
    info.value = await settingsApi.getUpgradeFront()
  } catch {
    // 取不到就保持「读取中」的说明，不打扰；下次保存或重新打开设置页会再取。
  }
}

// 选项保存走全局设置的统一通道（本地立即生效 + 后台同步到服务端）；保存请求是后台发出的，
// 所以值一变（自己点的、别的页面改了同步过来的、「恢复默认」）就稍等一下再读服务端的实际值，核对是否真的生效（对不上会在下面提示）。
function scheduleRefresh() {
  if (refreshTimer) clearTimeout(refreshTimer)
  refreshTimer = setTimeout(() => {
    refreshTimer = null
    void load()
  }, 900)
}

watch(() => settingsStore.settings.upgradeHoldSeconds, scheduleRefresh)

function pick(seconds: number) {
  settingsStore.updateSettings({ upgradeHoldSeconds: seconds })
  customDraft.value = ''
}

function applyCustom() {
  if (customDraft.value.trim() === '') return
  const n = parseUpgradeHoldInput(customDraft.value)
  if (n === null) {
    toast.error(`请填 0～${UPGRADE_HOLD_MAX_SECONDS} 之间的整数（秒）`)
    return
  }
  pick(n)
}

onMounted(load)
onBeforeUnmount(() => {
  if (refreshTimer) clearTimeout(refreshTimer)
})
</script>

<template>
  <div class="p-3 rounded-xs border border-border/70 bg-card/60 space-y-2" data-testid="upgrade-hold-settings">
    <div class="flex items-center justify-between text-xs font-mono font-medium text-foreground">
      <span class="flex items-center gap-1.5">
        <Hourglass class="w-3.5 h-3.5 text-primary" />
        <span>升级期间请求最多等待</span>
      </span>
      <span class="text-[10px] text-primary font-bold" data-testid="upgrade-hold-current">{{ formatUpgradeHold(current) }}</span>
    </div>

    <div class="grid grid-cols-5 gap-1">
      <button
        v-for="opt in UPGRADE_HOLD_OPTIONS"
        :key="opt.value"
        type="button"
        :title="opt.title"
        :data-testid="`upgrade-hold-opt-${opt.value}`"
        class="h-7 text-xs rounded-xs border font-mono transition-all cursor-pointer flex items-center justify-center"
        :class="current === opt.value
          ? 'border-primary bg-primary text-primary-foreground font-bold shadow-2xs'
          : 'border-border/70 bg-background/70 hover:bg-muted text-muted-foreground'"
        @click="pick(opt.value)"
      >
        {{ opt.label }}
      </button>
    </div>

    <div class="flex items-center gap-2">
      <label for="upgrade-hold-custom" class="text-[10px] font-mono text-muted-foreground shrink-0">自定义（秒）</label>
      <input
        id="upgrade-hold-custom"
        v-model="customDraft"
        type="text"
        inputmode="numeric"
        :placeholder="isPreset ? `0～${UPGRADE_HOLD_MAX_SECONDS}` : String(current)"
        data-testid="upgrade-hold-custom"
        class="w-24 h-7 px-2 text-xs font-mono bg-background border border-border/80 rounded-xs focus:outline-none focus:border-primary text-foreground"
        @keydown.enter.prevent="applyCustom"
        @change="applyCustom"
      />
      <span v-if="!isPreset" class="text-[10px] font-mono text-primary">当前是自定义值</span>
    </div>

    <p class="text-[10px] text-muted-foreground leading-relaxed" data-testid="upgrade-hold-explain">{{ upgradeHoldExplain(current) }}</p>

    <p
      class="text-[10px] font-mono leading-relaxed"
      :class="status.kind === 'synced' ? 'text-emerald-600 dark:text-emerald-400' : 'text-muted-foreground'"
      :data-kind="status.kind"
      data-testid="upgrade-hold-status"
    >
      {{ status.text }}
    </p>

    <div
      v-if="mismatch && info"
      class="p-2 rounded-xs border border-amber-500/40 bg-amber-500/10 text-[11px] text-amber-700 dark:text-amber-400 flex items-start gap-1.5"
      data-testid="upgrade-hold-mismatch"
    >
      <AlertTriangle class="w-3.5 h-3.5 shrink-0 mt-px" />
      <span>服务端当前生效的是 {{ formatUpgradeHold(info.hold_seconds) }}，和这里选的不一致：保存可能没成功，请稍后再点一次。</span>
    </div>
  </div>
</template>
