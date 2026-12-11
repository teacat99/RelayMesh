<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import Button from '../ui/button/Button.vue'
import { Input } from '../ui/input'
import { parseDays, sourceBadge, type DaysLimits } from '@/lib/terminal/retention'

// 「保留天数」输入区：输入框 + 常用天数 + 应用 + 恢复默认。只管输入与解析；保存、二次确认和服务端错误由使用它的组件负责。
// 终端记录保留期（0 = 不额外限制）与模型运行记录保留期（至少 1 天）共用它，行为一致。
const props = defineProps<{
  /** data-testid 前缀，如 pref-record-days。 */
  testid: string
  /** 输入框的 aria-label。 */
  label: string
  /** 当前生效的天数。 */
  current: number
  limits: DaysLimits
  /** 0 是否合法（终端记录保留期里 0 = 不额外限制）。 */
  allowZero: boolean
  presets: number[]
  /** 这个值是在界面里设置的，还是沿用环境变量 / 内置默认。 */
  source: 'env' | 'ui' | undefined
  /** 「恢复默认」会回到什么，写在按钮旁边。 */
  defaultText: string
  /** 输入框为空时的占位（allowZero 时「不限制」）。 */
  placeholder?: string
  busy: boolean
  /** 保存失败时服务端给的原因。 */
  error: string
}>()

const emit = defineEmits<{
  apply: [value: number]
  restore: []
}>()

const draft = ref(props.current > 0 || !props.allowZero ? String(props.current) : '')

// 别的设备 / 页面改了值，或保存成功后：输入框跟随已生效的值。
watch(
  () => props.current,
  v => {
    draft.value = v > 0 || !props.allowZero ? String(v) : ''
  },
)

const parsed = computed(() => {
  // 终端记录保留期里空串 = 0（不额外限制）。
  if (props.allowZero && draft.value.trim() === '') return { ok: true as const, value: 0 }
  return parseDays(draft.value, props.limits, props.allowZero)
})
const dirty = computed(() => parsed.value.ok && parsed.value.value !== props.current)
const badge = computed(() => sourceBadge(props.source))
const hint = computed(() => (draft.value.trim() !== '' && !parsed.value.ok ? parsed.value.message : ''))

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
  <div class="space-y-2">
    <div class="flex items-center gap-2 flex-wrap">
      <Input
        v-model="draft"
        type="text"
        inputmode="numeric"
        autocomplete="off"
        :placeholder="placeholder ?? ''"
        class="h-7 w-24 rounded-sm px-2 text-xs font-mono tabular-nums"
        :aria-label="label"
        :disabled="busy"
        :data-testid="`${testid}-input`"
        @keydown.enter.prevent="apply"
      />
      <span class="text-xs text-muted-foreground">天</span>
      <Button
        size="sm"
        class="h-7 px-3 rounded-sm text-xs"
        :disabled="busy || !dirty"
        :data-testid="`${testid}-apply`"
        @click="apply"
      >应用</Button>
      <Button
        v-if="source === 'ui'"
        variant="outline"
        size="sm"
        class="h-7 px-3 rounded-sm text-xs"
        :disabled="busy"
        :data-testid="`${testid}-restore`"
        @click="emit('restore')"
      >恢复默认</Button>
      <span
        class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono border"
        :class="badge.fromUi ? 'bg-primary/10 border-primary/30 text-primary' : 'bg-muted/60 border-border/70 text-muted-foreground'"
        :data-testid="`${testid}-source`"
        :data-source="source ?? 'env'"
      >{{ badge.text }}</span>
    </div>
    <div class="flex items-center gap-1.5 flex-wrap">
      <span class="text-[10px] text-muted-foreground">常用</span>
      <button
        v-for="n in presets"
        :key="n"
        type="button"
        class="h-6 px-2 rounded-sm border text-[11px] font-mono tabular-nums cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-default"
        :class="n === current ? 'border-primary/60 bg-primary/10 text-primary' : 'border-border/80 text-muted-foreground hover:text-foreground hover:bg-muted'"
        :disabled="busy"
        :data-testid="`${testid}-preset-${n}`"
        @click="pick(n)"
      >{{ n }}</button>
    </div>
    <p v-if="error" class="text-[10px] text-destructive" role="alert" :data-testid="`${testid}-error`">{{ error }}</p>
    <p v-else-if="hint" class="text-[10px] text-destructive" :data-testid="`${testid}-hint`">{{ hint }}</p>
    <p v-else class="text-[10px] text-muted-foreground">
      范围 {{ limits.min }}–{{ limits.max }} 天<template v-if="allowZero">；留空或填 0 表示不额外限制</template>。默认值：{{ defaultText }}。
    </p>
  </div>
</template>
