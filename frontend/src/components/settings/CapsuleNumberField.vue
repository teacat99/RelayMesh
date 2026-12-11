<script setup lang="ts">
// 恢复胶囊提醒设置里的整数输入框（#348）：敲的过程中不提交，离开输入框或按回车才校验并提交；
// 越界 / 空 / 小数当场给出带范围的提示，不悄悄收进边界（服务端同样严格校验）；按 Esc 放弃修改。
import { ref, watch } from 'vue'
import { parseIntInRange, type CapsuleRange } from '../../lib/capsuleSettings'

const props = defineProps<{
  modelValue: number
  range: CapsuleRange
  /** 单位，用在提示里：「分钟」「轮」。 */
  unit: string
  disabled?: boolean
  testid?: string
  ariaLabel?: string
}>()
const emit = defineEmits<{ commit: [value: number] }>()

const draft = ref(String(props.modelValue))
const error = ref('')

watch(
  () => props.modelValue,
  v => {
    draft.value = String(v)
    error.value = ''
  },
)

function commit() {
  if (draft.value.trim() === String(props.modelValue)) {
    error.value = ''
    return
  }
  const r = parseIntInRange(draft.value, props.range, props.unit)
  if (r.value === undefined) {
    error.value = r.error
    return
  }
  error.value = ''
  emit('commit', r.value)
}

function reset() {
  draft.value = String(props.modelValue)
  error.value = ''
}
</script>

<template>
  <span class="inline-flex flex-col gap-0.5">
    <span class="inline-flex items-center gap-1.5">
      <input
        v-model="draft"
        type="text"
        inputmode="numeric"
        autocomplete="off"
        :disabled="disabled"
        :aria-label="ariaLabel"
        :aria-invalid="error ? 'true' : 'false'"
        :data-testid="testid"
        class="h-7 w-16 rounded-xs border bg-background px-2 text-right font-mono text-xs text-foreground focus:outline-none focus:border-primary disabled:opacity-60"
        :class="error ? 'border-destructive' : 'border-border/80'"
        @blur="commit"
        @keydown.enter.prevent="($event.target as HTMLInputElement).blur()"
        @keydown.esc.prevent="reset"
      />
      <span class="text-[11px] text-muted-foreground">{{ unit }}</span>
    </span>
    <span v-if="error" role="alert" class="text-[10px] leading-snug text-destructive" :data-testid="testid ? `${testid}-error` : undefined">{{ error }}</span>
  </span>
</template>
