<script setup lang="ts">
// 单个会话对恢复胶囊提醒的「单独设置」（#348）：只覆盖最常用的几项（总开关、间隔、轮数、三个渠道），
// 时段 / 星期 / 冷却 / 定点 / 事件规则一律用全局的。每一项默认「跟随全局」——全局以后调整，没单独设置过的项跟着变。
// 间隔与轮数一旦勾选就表示「这个会话按这个数值启用该规则」，即使全局把这条规则关着。
import { computed, reactive, ref } from 'vue'
import { draftToOverride, overrideToDraft, type CapsuleReminderView, type OverrideDraft, type Tri } from '../../lib/capsuleReminder'
import type { CapsuleLimits, CapsuleOverride, CapsuleSettings } from '../../lib/capsuleSettings'

const props = defineProps<{
  view: CapsuleReminderView
  /** 全局配置：「跟随全局（开 / 关）」里的括号取它。 */
  global: CapsuleSettings
  limits: CapsuleLimits
  busy?: boolean
}>()
const emit = defineEmits<{
  /** ov 为 null 表示清除单独设置（等同于全部跟随全局）。 */
  save: [ov: CapsuleOverride | null]
  cancel: []
}>()

const draft = reactive<OverrideDraft>(overrideToDraft(props.view.override, props.view.effective))
const error = ref('')
const hasOverride = computed(() => !!props.view.override)

function followLabel(on: boolean): string {
  return `跟随全局（${on ? '开' : '关'}）`
}

const triRows = computed<Array<{ key: 'enabled' | 'agent_on' | 'user_on' | 'ntfy_on'; label: string; global: boolean }>>(() => [
  { key: 'enabled', label: '总开关', global: props.global.enabled },
  { key: 'agent_on', label: '提醒智能体', global: props.global.agent_on },
  { key: 'user_on', label: '会话页黄条', global: props.global.user_on },
  { key: 'ntfy_on', label: '手机推送', global: props.global.ntfy_on },
])

function onTri(key: 'enabled' | 'agent_on' | 'user_on' | 'ntfy_on', e: Event) {
  draft[key] = (e.target as HTMLSelectElement).value as Tri
}

function save() {
  const r = draftToOverride(draft, props.limits)
  if (r.error) {
    error.value = r.error
    return
  }
  error.value = ''
  emit('save', r.override)
}

const selectClass =
  'h-7 rounded-xs border border-border/80 bg-background px-2 text-xs text-foreground focus:outline-none focus:border-primary disabled:opacity-60 cursor-pointer'
const numClass =
  'h-7 w-16 rounded-xs border border-border/80 bg-background px-2 text-right font-mono text-xs text-foreground focus:outline-none focus:border-primary disabled:opacity-60'
</script>

<template>
  <div class="mt-2 space-y-2.5 rounded-xs border border-border/70 bg-muted/20 p-2.5" data-testid="capsule-override-editor">
    <div class="grid grid-cols-1 gap-x-4 gap-y-1.5 sm:grid-cols-2">
      <label v-for="row in triRows" :key="row.key" class="flex items-center justify-between gap-2 text-xs">
        <span>{{ row.label }}</span>
        <select :value="draft[row.key]" :disabled="busy" :class="selectClass" :data-testid="`capsule-override-${row.key}`" @change="onTri(row.key, $event)">
          <option value="">{{ followLabel(row.global) }}</option>
          <option value="on">单独开启</option>
          <option value="off">单独关闭</option>
        </select>
      </label>
    </div>

    <div class="space-y-1.5">
      <label class="flex flex-wrap items-center gap-2 text-xs">
        <input v-model="draft.interval_on" type="checkbox" :disabled="busy" data-testid="capsule-override-interval-on" />
        <span>单独指定间隔：距上次保存超过</span>
        <input v-model="draft.interval_minutes" type="text" inputmode="numeric" :disabled="busy || !draft.interval_on" :class="numClass" data-testid="capsule-override-interval" aria-label="单独指定的间隔（分钟）" />
        <span class="text-[11px] text-muted-foreground">分钟（{{ limits.interval_minutes.min }}~{{ limits.interval_minutes.max }}）</span>
      </label>
      <label class="flex flex-wrap items-center gap-2 text-xs">
        <input v-model="draft.turns_on" type="checkbox" :disabled="busy" data-testid="capsule-override-turns-on" />
        <span>单独指定轮数：自上次保存累计</span>
        <input v-model="draft.turns" type="text" inputmode="numeric" :disabled="busy || !draft.turns_on" :class="numClass" data-testid="capsule-override-turns" aria-label="单独指定的轮数" />
        <span class="text-[11px] text-muted-foreground">轮（{{ limits.turns.min }}~{{ limits.turns.max }}）</span>
      </label>
      <p class="text-[10px] leading-relaxed text-muted-foreground">勾选后，这个会话按这里的数值启用该规则，即使全局把它关着；没勾选的跟随全局。</p>
    </div>

    <p v-if="error" role="alert" class="text-[11px] text-destructive" data-testid="capsule-override-error">{{ error }}</p>

    <div class="flex flex-wrap items-center justify-end gap-2">
      <button
        v-if="hasOverride"
        type="button"
        class="h-7 rounded-xs border border-border/80 bg-background px-2.5 text-[11px] hover:bg-muted cursor-pointer disabled:opacity-60"
        :disabled="busy"
        data-testid="capsule-override-clear"
        @click="emit('save', null)"
      >
        清除单独设置
      </button>
      <button type="button" class="h-7 rounded-xs px-2.5 text-[11px] text-muted-foreground hover:text-foreground cursor-pointer" :disabled="busy" data-testid="capsule-override-cancel" @click="emit('cancel')">
        取消
      </button>
      <button
        type="button"
        class="h-7 rounded-xs border border-primary bg-primary px-3 text-[11px] font-semibold text-primary-foreground hover:opacity-90 cursor-pointer disabled:opacity-60"
        :disabled="busy"
        data-testid="capsule-override-save"
        @click="save"
      >
        保存
      </button>
    </div>
  </div>
</template>
