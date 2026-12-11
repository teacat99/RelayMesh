<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import Button from '../ui/button/Button.vue'
import { Input } from '../ui/input'
import { sourceBadge } from '@/lib/terminal/retention'
import { gapText, limitValueText, parseAgentRunLimit, type AgentRunLimitSpec, type AgentRunRange } from '@/lib/terminal/agentRunLimits'

// 「运行频率限额」里的一项（#385）：标题 + 来源徽标 + 当前生效值 + 说明 + 输入框 / 常用值 / 应用 / 恢复默认。
// 只管输入与解析；保存（解锁、审计）与服务端给的错误由 ExecAgentRunLimitsPref 负责。六项共用它，行为一致。
const props = defineProps<{
  spec: AgentRunLimitSpec
  range: AgentRunRange
  /** 此刻生效的值。 */
  current: number
  /** 在界面里设置过的覆盖值；null = 没设置过（用内置默认）。 */
  override: number | null
  /** 「恢复默认」会回到什么，写在输入框下面。 */
  defaultText: string
  busy: boolean
  /** 保存失败时服务端给的原因。 */
  error: string
}>()

const emit = defineEmits<{
  apply: [value: number]
  restore: []
}>()

const base = computed(() => `pref-agent-run-${props.spec.testid}`)
const draft = ref(String(props.current))

// 别的设备 / 页面改了值，或保存成功后：输入框跟随已生效的值。
watch(
  () => props.current,
  v => {
    draft.value = String(v)
  },
)

const parsed = computed(() => parseAgentRunLimit(draft.value, props.range, props.spec.unit))
const dirty = computed(() => parsed.value.ok && parsed.value.value !== props.current)
const badge = computed(() => sourceBadge(props.override !== null ? 'ui' : 'env'))
const hint = computed(() => (draft.value.trim() !== '' && !parsed.value.ok ? parsed.value.message : ''))
// 间隔按秒填写，旁边同步写出口语（120 → 2 分钟），免得在脑子里换算。
const gapPreview = computed(() => (props.spec.key === 'preset_gap_seconds' && parsed.value.ok ? `≈ ${gapText(parsed.value.value)}` : ''))
const rangeText = computed(() =>
  props.spec.key === 'preset_gap_seconds'
    ? `${gapText(props.range.min)}–${gapText(props.range.max)}`
    : `${props.range.min}–${props.range.max} ${props.spec.unit}`,
)

function apply() {
  const p = parsed.value
  if (!p.ok || !dirty.value) return
  emit('apply', p.value)
}

function pick(n: number) {
  draft.value = String(n)
}
</script>

<template>
  <div class="space-y-2" :data-testid="base">
    <div class="flex items-center gap-2 flex-wrap">
      <div class="text-xs font-mono font-medium text-foreground">{{ spec.title }}</div>
      <span
        class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono border bg-muted/60 border-border/70 text-muted-foreground"
        :data-testid="`${base}-state`"
        :data-value="current"
      >当前 {{ limitValueText(spec, current) }}</span>
      <span
        class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono border"
        :class="badge.fromUi ? 'bg-primary/10 border-primary/30 text-primary' : 'bg-muted/60 border-border/70 text-muted-foreground'"
        :data-testid="`${base}-source`"
        :data-source="override !== null ? 'ui' : 'env'"
      >{{ badge.text }}</span>
    </div>

    <p class="text-[10px] leading-relaxed text-muted-foreground">{{ spec.what }}</p>
    <p class="text-[10px] leading-relaxed text-muted-foreground">{{ spec.tune }}</p>

    <div class="flex items-center gap-2 flex-wrap">
      <Input
        v-model="draft"
        type="text"
        inputmode="numeric"
        autocomplete="off"
        class="h-7 w-24 rounded-sm px-2 text-xs font-mono tabular-nums"
        :aria-label="`${spec.title}（${spec.unit}）`"
        :disabled="busy"
        :data-testid="`${base}-input`"
        @keydown.enter.prevent="apply"
      />
      <span class="text-xs text-muted-foreground">{{ spec.unit }}</span>
      <span v-if="gapPreview" class="text-[11px] font-mono text-muted-foreground" :data-testid="`${base}-preview`">{{ gapPreview }}</span>
      <Button
        size="sm"
        class="h-7 px-3 rounded-sm text-xs"
        :disabled="busy || !dirty"
        :data-testid="`${base}-apply`"
        @click="apply"
      >应用</Button>
      <Button
        v-if="override !== null"
        variant="outline"
        size="sm"
        class="h-7 px-3 rounded-sm text-xs"
        :disabled="busy"
        :data-testid="`${base}-restore`"
        @click="emit('restore')"
      >恢复默认</Button>
    </div>

    <div class="flex items-center gap-1.5 flex-wrap">
      <span class="text-[10px] text-muted-foreground">常用</span>
      <button
        v-for="n in spec.presets"
        :key="n"
        type="button"
        class="h-6 px-2 rounded-sm border text-[11px] font-mono tabular-nums cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-default"
        :class="n === current ? 'border-primary/60 bg-primary/10 text-primary' : 'border-border/80 text-muted-foreground hover:text-foreground hover:bg-muted'"
        :disabled="busy"
        :data-testid="`${base}-preset-${n}`"
        @click="pick(n)"
      >{{ limitValueText(spec, n) }}</button>
    </div>

    <p v-if="error" class="text-[10px] text-destructive" role="alert" :data-testid="`${base}-error`">{{ error }}</p>
    <p v-else-if="hint" class="text-[10px] text-destructive" :data-testid="`${base}-hint`">{{ hint }}</p>
    <p v-else class="text-[10px] text-muted-foreground" :data-testid="`${base}-range`">
      范围 {{ rangeText }}（没有「不限」这一档）。默认值：{{ defaultText }}。
    </p>
  </div>
</template>
