<script setup lang="ts">
// 任务计划字段的输入框（#330 R2）：截止、不早于、前置；搁置中的任务再加一个「恢复条件」（#424）。新建弹窗与详情页的「计划」共用。
// 时间用浏览器的 datetime-local（本机时区），提交时由 lib/workSchedule.ts 换成 RFC3339；前置写成「#12 Q23」这样的一段文字。
import { WORK_LIMITS } from '../../lib/workItems'
import { SCHEDULE_BLOCKER_MAX, type ScheduleDraft } from '../../lib/workSchedule'

const props = defineProps<{
  modelValue: ScheduleDraft
  /** data-testid 的前缀，如 work-create-schedule。 */
  testid: string
  disabled?: boolean
  /** 显示「恢复条件」输入框：只有搁置中的任务需要（#424）。 */
  showResume?: boolean
}>()
const emit = defineEmits<{ (e: 'update:modelValue', v: ScheduleDraft): void }>()

function set<K extends keyof ScheduleDraft>(key: K, value: string) {
  emit('update:modelValue', { ...props.modelValue, [key]: value })
}
function onInput(key: keyof ScheduleDraft, e: Event) {
  set(key, (e.target as HTMLInputElement).value)
}

const fieldClass =
  'w-full rounded-xs border border-border/80 bg-background px-2 text-xs text-foreground placeholder:text-muted-foreground focus:border-primary focus:outline-none focus:ring-1 focus:ring-primary/30 disabled:opacity-60'
</script>

<template>
  <div class="space-y-3" :data-testid="testid">
    <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
      <label class="block space-y-1">
        <span class="text-[11px] font-medium text-foreground">截止</span>
        <input
          type="datetime-local"
          :value="modelValue.due"
          :disabled="disabled"
          :data-testid="`${testid}-due`"
          :class="[fieldClass, 'h-8']"
          @input="onInput('due', $event)"
        />
      </label>
      <label class="block space-y-1">
        <span class="text-[11px] font-medium text-foreground">不早于</span>
        <input
          type="datetime-local"
          :value="modelValue.notBefore"
          :disabled="disabled"
          :data-testid="`${testid}-not-before`"
          :class="[fieldClass, 'h-8']"
          @input="onInput('notBefore', $event)"
        />
      </label>
    </div>
    <label class="block space-y-1">
      <span class="text-[11px] font-medium text-foreground">前置</span>
      <input
        type="text"
        :value="modelValue.blockers"
        :disabled="disabled"
        placeholder="#12 Q23（任务写 #编号，确认卡写 Q编号）"
        :data-testid="`${testid}-blockers`"
        :class="[fieldClass, 'h-8 font-mono']"
        @input="onInput('blockers', $event)"
      />
    </label>
    <label v-if="showResume" class="block space-y-1">
      <span class="text-[11px] font-medium text-foreground">恢复条件</span>
      <input
        type="text"
        :value="modelValue.resumeWhen"
        :disabled="disabled"
        :maxlength="WORK_LIMITS.resumeWhen + 40"
        placeholder="怎么回来：例如「等 #12 完成」「用户答复 Q23 后」「下个版本规划时再看」"
        :data-testid="`${testid}-resume`"
        :class="[fieldClass, 'h-8']"
        @input="onInput('resumeWhen', $event)"
      />
    </label>
    <p class="text-[11px] leading-relaxed text-muted-foreground">
      「不早于」之前别开工；前置满足才算可以开工：任务已完成、确认卡不再待答（暂缓的任务不算），最多 {{ SCHEDULE_BLOCKER_MAX }} 个。
      只改这几项不算进展，不动「最近进展」时间、也不占时间线。
    </p>
  </div>
</template>
