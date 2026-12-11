<script setup lang="ts">
// MCP 服务指引（initialize.instructions）的编辑卡（#374）：原来是「状态流转系统提示词配置」里的 00 节，
// 它对异步对话与同步 1:1 都生效，不属于同步专属的提示词，所以拆出来放进「共用」一组。默认折叠。
import { ref } from 'vue'
import { ChevronDown, ChevronRight, RotateCcw, ShieldCheck } from 'lucide-vue-next'
import { useSettingsStore } from '@/stores/settings'

const settingsStore = useSettingsStore()
const isOpen = ref(false)

// 输入时只改内存里的值（下面的字符数实时跟着变）；输入框提交（失焦）时才真正保存，与设置页里其它文本框一致（@change → updateSettings）。
// 原来这里调的是 triggerSaveStatus：它只翻「已自动保存」的指示，并不保存——改了指引、没动别的设置就刷新，改动会丢（#374 的 e2e 抓到）。
function handleInput(value: string) {
  settingsStore.settings.serverInstructions = value
}

function handleCommit(value: string) {
  settingsStore.updateSettings({ serverInstructions: value })
}

function handleReset() {
  settingsStore.resetServerInstructions()
}
</script>

<template>
  <div class="rounded-xs border border-border/80 bg-card/40 font-mono text-xs" data-testid="server-instructions-card">
    <div class="flex items-center gap-2 pr-4">
      <button
        type="button"
        class="flex-1 min-w-0 flex items-center gap-2 p-4 pb-3 text-left cursor-pointer hover:bg-muted/30 transition-colors select-none"
        :aria-expanded="isOpen"
        data-testid="server-instructions-toggle"
        @click="isOpen = !isOpen"
      >
        <component :is="isOpen ? ChevronDown : ChevronRight" class="w-3.5 h-3.5 text-muted-foreground shrink-0" />
        <ShieldCheck class="w-3.5 h-3.5 text-indigo-500 shrink-0" />
        <div class="flex-1 min-w-0">
          <span class="font-bold text-xs sm:text-sm text-foreground tracking-tight">MCP 服务指引 (Server Instructions)</span>
          <p class="text-[10px] text-muted-foreground font-sans mt-0.5">
            智能体连接时由 MCP 握手一次性注入的全局行为准则，异步对话与同步 1:1 都读它
          </p>
        </div>
      </button>
      <button
        type="button"
        class="shrink-0 text-[10px] font-mono px-2 py-0.5 rounded-2xs bg-muted/80 text-foreground border border-border/80 hover:bg-muted cursor-pointer flex items-center gap-1 transition-colors"
        title="恢复官方推荐默认治理指令"
        data-testid="server-instructions-reset"
        @click="handleReset"
      >
        <RotateCcw class="w-2.5 h-2.5" />
        <span>恢复默认</span>
      </button>
    </div>

    <div v-show="isOpen" class="space-y-2 px-4 pb-4 border-t border-border/70 pt-3">
      <div class="text-[11px] text-muted-foreground leading-relaxed">
        AI 智能体连接 RelayMesh 时通过 MCP 协议握手（<code class="text-primary font-mono text-[10px] bg-muted/60 px-1 py-0.5 rounded-2xs">initialize.instructions</code>）自动注入的全局最高行为准则。涵盖自然中文表达、C-PLAN/C-RT 工程纪律、反馈交互契约、阶段行为约束与高危操作硬停底线。
      </div>

      <textarea
        :value="settingsStore.settings.serverInstructions"
        class="w-full text-xs font-mono p-2.5 rounded-xs bg-card border border-border/80 focus:border-primary focus:outline-none transition-colors resize-y min-h-[140px] leading-relaxed text-foreground placeholder:text-muted-foreground/50"
        rows="8"
        placeholder="留空则自动回退官方默认指令。保存后将在智能体下次连接握手时生效。"
        data-testid="server-instructions-text"
        @input="e => handleInput((e.target as HTMLTextAreaElement).value)"
        @change="e => handleCommit((e.target as HTMLTextAreaElement).value)"
      ></textarea>

      <div class="flex items-center justify-between text-[10px] text-muted-foreground">
        <span>留空自动使用官方推荐指令；修改后无需重启，MCP 客户端重新握手时热更新生效。异步对话的行为说明不在这里：它由服务端内置、随每次回执下发（见「异步对话」一组的只读预览）。</span>
        <span class="font-mono shrink-0 ml-2">{{ (settingsStore.settings.serverInstructions || '').length }} 字符</span>
      </div>
    </div>
  </div>
</template>
