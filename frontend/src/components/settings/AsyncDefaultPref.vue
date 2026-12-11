<script setup lang="ts">
import { computed } from 'vue'
import { useSettingsStore } from '@/stores/settings'
import {
  ASYNC_DEFAULT_KEY,
  ASYNC_DEFAULT_TITLE,
  asyncDefaultExplain,
  asyncDefaultOn,
} from '@/lib/asyncDefault'
import { Switch } from '../ui/switch'

// 异步对话下汇报默认不阻塞（#369 / E1）：保存在服务端的全局设置里，所有设备共用，点一下立即生效（走设置的统一保存通道：
// 本地立即生效 + 后台同步）。服务端对没带这个键的保存会沿用旧值，所以关掉之后不会被别的页面的保存悄悄丢回默认。
const settingsStore = useSettingsStore()
const on = computed(() => asyncDefaultOn(settingsStore.settings))

function onToggle(next: boolean) {
  settingsStore.updateSettings({ [ASYNC_DEFAULT_KEY]: next })
}
</script>

<template>
  <section class="p-3 rounded-xs border border-border/70 bg-card/60 space-y-2" :aria-label="ASYNC_DEFAULT_TITLE" data-testid="async-default-pref">
    <label class="flex items-center justify-between gap-3 cursor-pointer">
      <span class="flex items-center gap-2 min-w-0">
        <span class="text-xs font-mono font-medium text-foreground">{{ ASYNC_DEFAULT_TITLE }}</span>
        <span
          class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono border"
          :class="on ? 'bg-primary/10 border-primary/30 text-primary' : 'bg-muted border-border/70 text-muted-foreground'"
          data-testid="async-default-state"
        >{{ on ? '已开启' : '已关闭' }}</span>
      </span>
      <Switch
        :checked="on"
        :aria-label="ASYNC_DEFAULT_TITLE"
        data-testid="async-default-switch"
        @update:checked="onToggle"
      />
    </label>
    <p class="text-[10px] leading-relaxed text-muted-foreground" data-testid="async-default-explain">{{ asyncDefaultExplain(on) }}</p>
  </section>
</template>
