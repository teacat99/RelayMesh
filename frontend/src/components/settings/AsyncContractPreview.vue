<script setup lang="ts">
// 「异步智能体实际会收到什么」的只读预览（#374）。
// 内容全部来自服务端的 GET /async-mode/preview：写回执的同一批函数现算出来的原文，前端不另存一份、不改写，
// 所以它与智能体真正读到的回执头一致；服务端改了契约 / 收尾说明，这里下次打开自动跟着变。
import { computed, onMounted, ref } from 'vue'
import { RefreshCw, ShieldCheck } from 'lucide-vue-next'
import { asyncModeApi, asyncModeErrorMessage } from '@/api/asyncMode'
import type { AsyncPreview } from '@/api/types'
import { degradedTitle, segmentTitle, splitHeader } from '@/lib/asyncPreview'
import { levelLabel } from '@/lib/asyncMode'
import { useSettingsUiStore } from '@/stores/settingsUi'

const settingsUi = useSettingsUiStore()

const preview = ref<AsyncPreview | null>(null)
const loading = ref(false)
const error = ref('')

const segments = computed(() => splitHeader(preview.value?.header ?? ''))

async function load() {
  loading.value = true
  error.value = ''
  try {
    preview.value = await asyncModeApi.preview()
  } catch (err) {
    error.value = asyncModeErrorMessage(err, '读取预览失败，请稍后重试')
  } finally {
    loading.value = false
  }
}

function manageProfiles() {
  settingsUi.openRules('auth')
}

onMounted(() => {
  void load()
})
</script>

<template>
  <section class="rounded-xs border border-border/80 bg-card/40 font-mono text-xs" data-testid="async-preview">
    <div class="flex items-start gap-2 p-3 border-b border-border/70">
      <ShieldCheck class="w-3.5 h-3.5 mt-0.5 text-primary shrink-0" />
      <div class="min-w-0 flex-1">
        <span class="font-bold text-xs sm:text-sm text-foreground tracking-tight">异步智能体实际收到的回执（只读）</span>
        <p class="text-[10px] text-muted-foreground font-sans mt-0.5 leading-relaxed">
          这里显示的是服务端写进回执的原文，和智能体读到的是同一份：由写回执的同一段逻辑现算，不是另存的副本。修改授权档位后回到本页即可看到变化。
        </p>
      </div>
      <button
        type="button"
        class="shrink-0 flex items-center gap-1 px-2 py-1 rounded-xs border border-border/70 text-[10px] text-muted-foreground hover:text-foreground hover:bg-muted transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-default"
        :disabled="loading"
        title="重新读取"
        data-testid="async-preview-refresh"
        @click="load"
      >
        <RefreshCw class="w-3 h-3" :class="loading ? 'animate-spin' : ''" />
        <span>刷新</span>
      </button>
    </div>

    <div v-if="error" class="m-3 p-2.5 rounded-xs border border-destructive/40 bg-destructive/5 text-destructive text-[11px] font-sans" role="alert" data-testid="async-preview-error">
      {{ error }}
    </div>
    <div v-else-if="!preview" class="p-3 text-[11px] text-muted-foreground font-sans" data-testid="async-preview-loading">正在读取…</div>

    <div v-else class="p-3 space-y-4">
      <!-- 1. 回执头：异步生效时，每次回执开头的几行 -->
      <div class="space-y-1.5" data-testid="async-preview-header">
        <div class="text-[11px] font-bold text-foreground">异步生效时的回执头</div>
        <div
          v-for="(seg, i) in segments"
          :key="i"
          class="rounded-xs border border-border/70 bg-background"
          :data-testid="`async-preview-segment-${seg.key || 'head'}`"
        >
          <div class="px-2.5 py-1 border-b border-border/60 text-[10px] text-muted-foreground font-sans">{{ segmentTitle(seg.key) }}</div>
          <pre class="px-2.5 py-2 text-[11px] leading-relaxed whitespace-pre-wrap break-words text-foreground select-text font-mono">{{ seg.text }}</pre>
        </div>
      </div>

      <!-- 2. 各档授权在回执里的 auth: 行 -->
      <div class="space-y-1.5" data-testid="async-preview-tiers">
        <div class="flex items-center justify-between gap-2">
          <div class="text-[11px] font-bold text-foreground">授权档位在回执里的样子（{{ preview.tiers.length }} 档）</div>
          <button
            type="button"
            class="text-[10px] text-primary hover:underline cursor-pointer"
            data-testid="async-preview-manage"
            @click="manageProfiles"
          >管理档位…</button>
        </div>
        <p class="text-[10px] text-muted-foreground font-sans leading-relaxed">
          每个工作流按它选用的档位写 auth: 行；没选的跟随默认档位（上面回执头里的就是默认档位）。<template v-if="preview.auth_line_max">auth: 行最长 {{ preview.auth_line_max }} 字，规则太长的会在回执里被截断。</template>
        </p>
        <div
          v-for="t in preview.tiers"
          :key="t.id"
          class="rounded-xs border border-border/70 bg-background"
          :data-testid="`async-preview-tier-${t.id}`"
          :data-default="t.default ? 'true' : 'false'"
        >
          <div class="flex flex-wrap items-center gap-1.5 px-2.5 py-1 border-b border-border/60 text-[10px] font-sans">
            <span class="font-mono font-bold text-foreground">{{ t.name }}</span>
            <span class="px-1.5 py-px rounded-xs border border-border/70 text-muted-foreground tabular-nums">{{ t.level }} · {{ levelLabel(t.level) }}</span>
            <span v-if="t.default" class="px-1.5 py-px rounded-xs border border-primary/30 bg-primary/10 text-primary">默认</span>
            <span v-if="t.truncated" class="px-1.5 py-px rounded-xs border border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-400">规则过长，回执里被截断</span>
          </div>
          <pre class="px-2.5 py-2 text-[11px] leading-relaxed whitespace-pre-wrap break-words text-foreground select-text font-mono">{{ t.line }}</pre>
        </div>
      </div>

      <!-- 3. 异步没生效时的回执头 -->
      <details v-if="preview.degraded.length" class="rounded-xs border border-border/60 bg-background/50 px-2.5 py-2" data-testid="async-preview-degraded">
        <summary class="text-[11px] font-bold text-foreground cursor-pointer select-none">异步没生效时的回执头（{{ preview.degraded.length }} 种）</summary>
        <div class="pt-2 space-y-2">
          <p class="text-[10px] text-muted-foreground font-sans leading-relaxed">
            开着异步、但编辑器 hook 没连上（或你关掉了它）时，智能体读到的是下面这一行，并按同步 1:1 的方式工作；hook 出现后自动恢复异步。
          </p>
          <div v-for="d in preview.degraded" :key="d.reason" class="rounded-xs border border-border/70 bg-background" :data-testid="`async-preview-degraded-${d.reason}`">
            <div class="px-2.5 py-1 border-b border-border/60 text-[10px] text-muted-foreground font-sans">{{ degradedTitle(d.reason) }}</div>
            <pre class="px-2.5 py-2 text-[11px] leading-relaxed whitespace-pre-wrap break-words text-foreground select-text font-mono">{{ d.line }}</pre>
          </div>
        </div>
      </details>

      <!-- 4. 随工作流状态变化的行（示例） -->
      <details v-if="preview.samples.length" class="rounded-xs border border-border/60 bg-background/50 px-2.5 py-2" data-testid="async-preview-samples">
        <summary class="text-[11px] font-bold text-foreground cursor-pointer select-none">随工作流状态变化的回执行（示例）</summary>
        <div class="pt-2 space-y-2">
          <p class="text-[10px] text-muted-foreground font-sans leading-relaxed">
            除了回执头，每次回执还会按这个工作流的实时状态带上几行。下面是收尾判定（wrapup: 行）的四种状态，以及智能体想直接结束一轮时编辑器的 stop hook 追加给它的两条消息：句子由服务端写回执的同一段逻辑生成，只有任务编号、未读条数是演示用的数字。
          </p>
          <div v-for="s in preview.samples" :key="s.id" class="rounded-xs border border-border/70 bg-background" :data-testid="`async-preview-sample-${s.id}`">
            <div class="px-2.5 py-1 border-b border-border/60 text-[10px] text-muted-foreground font-sans">{{ s.title }}</div>
            <pre class="px-2.5 py-2 text-[11px] leading-relaxed whitespace-pre-wrap break-words text-foreground select-text font-mono">{{ s.line }}</pre>
          </div>
        </div>
      </details>
    </div>
  </section>
</template>
