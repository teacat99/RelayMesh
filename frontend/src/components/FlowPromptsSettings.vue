<script setup lang="ts">
// 同步 1:1 的两段回执提示词（#374 拆分后只剩这两段）：智能体阻塞等你回复时，等待轮询与反馈超时两种回执里的指令。
// 原来这张卡还装着「MCP 服务指引」，它两种模式都读，已经拆到 settings/ServerInstructionsCard.vue 放进「共用」一组；
// 「恢复默认」也跟着拆开：这里只清空这两段自定义提示词，不再顺带重置服务指引。
import { useSettingsStore } from '../stores/settings'
import {
  RotateCcw,
  Clock,
  PauseCircle,
  FileText
} from 'lucide-vue-next'

const settingsStore = useSettingsStore()

// 输入时只改内存里的值（下面「默认提示词（只读）」随之显示 / 隐藏）；输入框提交（失焦）时才真正保存，与设置页里其它文本框一致（@change → updateSettings）。
// 原来这里调的是 triggerSaveStatus：它只翻「已自动保存」的指示，并不保存——改了提示词、没动别的设置就刷新，改动会丢（#374 的 e2e 抓到）。
function handlePromptChange(section: 'online', key: string, value: string) {
  if (!settingsStore.settings.flowPrompts) {
    settingsStore.settings.flowPrompts = {
      online: { waitPollPrompt: '', exhaustedPrompt: '' }
    }
  }
  if (!settingsStore.settings.flowPrompts[section]) {
    (settingsStore.settings.flowPrompts as any)[section] = {}
  }
  (settingsStore.settings.flowPrompts[section] as any)[key] = value
}

function commitPrompts() {
  settingsStore.updateSettings({ flowPrompts: settingsStore.settings.flowPrompts })
}

function insertVariable(section: 'online', key: string, variableName: string) {
  const current = (settingsStore.settings.flowPrompts?.[section] as any)?.[key] || ''
  handlePromptChange(section, key, current + `{${variableName}}`)
  commitPrompts()
}

function handleResetSyncPrompts() {
  settingsStore.resetFlowPrompts('online')
}

const DEFAULT_FLOW_PROMPTS: Record<string, string> = {
  'online.waitPollPrompt': '下一步操作：\n1. 调用 AwaitShell({ block_until_ms: {wait_ms} }) 等待 {wait_minutes} 分钟\n2. 等待结束后立即调用 continue_feedback_session({ workflow_id: "{workflow_id}" })\n3. 根据返回的 === 标记 === 判断下一步\n\n等待期间禁止：chat 正文输出、其他工具调用、阶段整理。\n禁止将本回执或 Agent 生成的文字当作用户反馈。\n所有沟通均通过 RelayMesh MCP 工具。',
  'online.exhaustedPrompt': '用户反馈已超时。立即挂起当前任务并停止后续执行，进入会话结束与环境收尾规程：\n1. 终端与后台任务盘点清理（强制）：\n   - 检查 terminals 目录（.cursor/projects/.../terminals/*.txt），提取除 1.txt 外最近生成的数字 ID（即 shell_id/task_id）\n   - 对包含存活 pid 且无 exit_code 的进程执行 kill -9 终止\n   - 无论 status 为何，对所有数字任务 ID 必须调用 AwaitShell({ shell_id: "<ID>", block_until_ms: 0 }) 显式 ACK 消费，清空 Harness 未决队列\n   - 确保后台异步任务严格归零，防止轮次切换时注入 Finished background tasks 通知\n2. 临时产物与会话状态归档：\n   - 清理 .cursor/tmp/ 临时文件，仅保留必要证据\n   - 完成 git 阶段性提交，确保无文件滞留暂存区\n   - 更新会话文档状态并记录恢复点\n3. 最终汇报：\n   - 总结执行进度、已完成/未完成事项与后续恢复建议\n   - 通过普通 chat 提交最终状态报告，结束本轮执行',
}

function getDefaultPrompt(section: string, key: string): string {
  return DEFAULT_FLOW_PROMPTS[`${section}.${key}`] || ''
}

function isPromptEmpty(section: 'online', key: string): boolean {
  const val = (settingsStore.settings.flowPrompts?.[section] as any)?.[key]
  return !val || !val.trim()
}
</script>

<template>
  <div class="rounded-xs border border-border/80 bg-card/40 font-mono text-xs" data-testid="sync-prompts-card">
    <div class="flex items-center gap-2 p-4 pb-3 border-b border-border/70">
      <FileText class="w-3.5 h-3.5 text-foreground shrink-0" />
      <div class="flex-1 min-w-0">
        <span class="font-bold text-xs sm:text-sm text-foreground tracking-tight">同步等待提示词 (Sync Prompts)</span>
        <p class="text-[10px] text-muted-foreground font-sans mt-0.5">
          智能体阻塞等你回复时收到的两种回执指令：等待轮询、反馈超时。异步对话里不阻塞的汇报用不到它们
        </p>
      </div>
      <button
        type="button"
        class="shrink-0 flex items-center gap-1 px-2 py-0.5 rounded-sm text-[10px] font-mono text-muted-foreground hover:text-foreground hover:bg-muted transition-colors cursor-pointer"
        title="清空这两段自定义提示词，恢复为系统默认（不影响 MCP 服务指引）"
        data-testid="sync-prompts-reset"
        @click="handleResetSyncPrompts"
      >
        <RotateCcw class="w-3 h-3" />
        <span>恢复默认</span>
      </button>
    </div>

    <div class="space-y-3 p-4">
      <!-- 等待回执提示词 (wait_instruction / 单次探测等待) -->
      <div class="p-3 rounded-xs border border-border/80 bg-background space-y-2">
        <div class="flex flex-wrap items-center justify-between gap-1.5">
          <label class="text-xs font-bold text-foreground flex items-center gap-1.5">
            <Clock class="w-3.5 h-3.5 text-muted-foreground" />
            <span>等待轮询提示词 (=== 等待回执 ===)</span>
          </label>
          <div class="flex items-center gap-1">
            <span class="text-[10px] text-muted-foreground">插入变量:</span>
            <button
              type="button"
              class="text-[9px] font-mono px-1.5 py-0.2 rounded-2xs bg-muted text-foreground border border-border/80 hover:bg-muted/80 cursor-pointer"
              @click="insertVariable('online', 'waitPollPrompt', 'wait_minutes')"
              title="点击插入等待分钟数变量"
            >
              + {wait_minutes}
            </button>
          </div>
        </div>

        <textarea
          :value="settingsStore.settings.flowPrompts?.online?.waitPollPrompt"
          class="w-full text-xs font-mono p-2.5 rounded-xs bg-card border border-border/80 focus:border-primary focus:outline-none transition-colors resize-y min-h-[68px] leading-relaxed text-foreground placeholder:text-muted-foreground/50"
          rows="2"
          placeholder="留空则使用默认提示词。输入自定义内容将覆盖默认。"
          @input="e => handlePromptChange('online', 'waitPollPrompt', (e.target as HTMLTextAreaElement).value)"
          @change="commitPrompts"
        ></textarea>
        <div
          v-if="isPromptEmpty('online', 'waitPollPrompt') && getDefaultPrompt('online', 'waitPollPrompt')"
          class="px-2.5 py-2 rounded-sm border border-border/40 bg-muted/30 text-[11px] font-mono text-muted-foreground leading-relaxed select-text max-h-24 overflow-y-auto whitespace-pre-wrap"
        >
          <span class="text-[10px] font-bold uppercase tracking-wider text-muted-foreground/70 block mb-1">默认提示词（只读）</span>
          {{ getDefaultPrompt('online', 'waitPollPrompt') }}
        </div>
      </div>

      <!-- 反馈超时提示词 (exhausted_instruction / 超限挂起) -->
      <div class="p-3 rounded-xs border border-border/80 bg-background space-y-2">
        <div class="flex flex-wrap items-center justify-between gap-1.5">
          <label class="text-xs font-bold text-foreground flex items-center gap-1.5">
            <PauseCircle class="w-3.5 h-3.5 text-muted-foreground" />
            <span>超限终态提示词 (=== 反馈超时 ===)</span>
          </label>
        </div>

        <textarea
          :value="settingsStore.settings.flowPrompts?.online?.exhaustedPrompt"
          class="w-full text-xs font-mono p-2.5 rounded-xs bg-card border border-border/80 focus:border-primary focus:outline-none transition-colors resize-y min-h-[68px] leading-relaxed text-foreground placeholder:text-muted-foreground/50"
          rows="2"
          placeholder="留空则使用默认提示词。输入自定义内容将覆盖默认。"
          @input="e => handlePromptChange('online', 'exhaustedPrompt', (e.target as HTMLTextAreaElement).value)"
          @change="commitPrompts"
        ></textarea>
        <div
          v-if="isPromptEmpty('online', 'exhaustedPrompt') && getDefaultPrompt('online', 'exhaustedPrompt')"
          class="px-2.5 py-2 rounded-sm border border-border/40 bg-muted/30 text-[11px] font-mono text-muted-foreground leading-relaxed select-text max-h-24 overflow-y-auto whitespace-pre-wrap"
        >
          <span class="text-[10px] font-bold uppercase tracking-wider text-muted-foreground/70 block mb-1">默认提示词（只读）</span>
          {{ getDefaultPrompt('online', 'exhaustedPrompt') }}
        </div>
      </div>
    </div>
  </div>
</template>
