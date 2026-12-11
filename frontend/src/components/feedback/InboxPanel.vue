<script setup lang="ts">
// 状态条浮层里的「收件箱」一节（D-212 WP-H，#375 并入首个状态条）。
// 原先它是独立的 hook 状态条（InboxStatusChip）的浮层；现在状态条只有一个（AgentStatusChip），点开的浮层里上半是智能体卡片，
// 这一节接在下面：您追加的指令怎么送到 Agent——Agent 最近活动、提醒方式、编辑器 hook 有没有装好与安装命令，
// 以及这个工作流的「异步对话」开关（它依赖 hook，所以放在 hook 的状态旁边），最后是排队 / 待确认的条数。
// 授权相关的一切（选默认版本、写自定义规则、管理档位）都在输入区的「会话规范」弹窗与设置 → 会话规范里，这里不再重复（#422 改进，用户 #21951）。
// 数据新鲜度（有未确认条目时 15 秒、否则 60 秒重新拉取）与相对时间的时钟由上面的状态条负责，这里只负责展示与操作。
import { computed, ref } from 'vue'
import { Switch } from '@/components/ui/switch'
import { toast } from '@/components/ui/sonner'
import { copyText } from '@/lib/terminal/clipboard'
import { useSessionStore } from '@/stores/session'
import { useAsyncModeStore } from '@/stores/asyncMode'
import { asyncModeErrorMessage } from '@/api/asyncMode'
import { agentActivity, hookInstallCommands, hookStatus, inboxDotClass, layersSummary } from '@/lib/inbox'
import { summarizeAsyncMode } from '@/lib/asyncMode'

const props = defineProps<{
  workflowId: string
  /** 状态条的时钟（毫秒时间戳），相对时间随它走。 */
  now: number
  /** 排队中（还没被 Agent 读到）的条数。 */
  queued: number
  /** 已读取、等待确认的条数。 */
  delivered: number
  /** 上面已经有智能体卡片：本节与它隔一条分割线，并且不再重复写「Agent 最近一次与 RelayMesh 交互」（卡片里的「最后交互」就是它）。 */
  withAgentCard?: boolean
}>()

const sessionStore = useSessionStore()
const asyncStore = useAsyncModeStore()
const showInstall = ref(false)
const showWindows = ref(false)

const activity = computed(() => agentActivity(sessionStore.agentLastActivityAt, props.now))
const layers = computed(() => layersSummary(sessionStore.inboxConfig))
const hook = computed(() => hookStatus(sessionStore.hookLastSeenAt, sessionStore.inboxConfig, props.now))
const installCmds = computed(() =>
  hookInstallCommands(typeof window !== 'undefined' ? window.location.origin : '', props.workflowId),
)

// ---- 异步对话 ----
const asyncView = computed(() => sessionStore.asyncMode)
const asyncSummary = computed(() => summarizeAsyncMode(asyncView.value))

async function toggleAsync(next: boolean) {
  try {
    const view = await asyncStore.setEnabled(props.workflowId, next)
    if (next) {
      toast.success(view.effective ? '已开启异步对话' : '已开启异步对话，暂未生效', {
        description: view.effective ? '智能体下一次调用 RelayMesh 时会收到通知' : view.reason_text,
        duration: 2400,
      })
    } else {
      toast.success('已关闭异步对话', { description: '已回到默认的逐条确认模式', duration: 1800 })
    }
  } catch (err) {
    toast.error(asyncModeErrorMessage(err, '无法切换异步对话'))
  }
}

async function copyInstall(text: string) {
  const ok = await copyText(text)
  if (ok) toast.success('已复制 安装命令', { description: text, duration: 1800 })
  else toast.error('复制失败，请手动选中命令复制')
}
</script>

<template>
  <!-- data-testid 放在里面的容器上：PopoverContent 的根是 Teleport，挂在它上面的属性不会落到 DOM 里 -->
  <div
    data-testid="inbox-chip-popover"
    class="space-y-2.5"
    :class="withAgentCard ? 'pt-2.5 border-t border-border/60' : ''"
  >
    <div class="font-semibold text-foreground">
      收件箱<span class="font-normal text-muted-foreground/70"> · 您追加的指令怎么送到 Agent</span>
    </div>

    <!-- Agent 最近一次与 RelayMesh 交互（上面有智能体卡片时，卡片的「最后交互」就是这一项，不重复） -->
    <div v-if="!withAgentCard" class="flex items-start gap-2 text-muted-foreground">
      <span class="mt-1 inline-block w-1.5 h-1.5 rounded-full shrink-0" :class="inboxDotClass(activity.level)"></span>
      <span>
        Agent 最近一次与 RelayMesh 交互：
        <span class="text-foreground font-semibold" data-testid="inbox-agent-activity" :data-level="activity.level">{{ activity.text }}</span>
      </span>
    </div>

    <!-- 当前生效的提醒方式 -->
    <div v-if="layers.text" class="text-muted-foreground" data-testid="inbox-layers" :data-mode="layers.mode">{{ layers.text }}</div>

    <!-- 编辑器 hook 有没有装好、在不在跑 -->
    <div
      v-if="hook.level !== 'hidden'"
      class="flex items-start gap-2 text-muted-foreground"
      data-testid="inbox-hook-status"
      :data-level="hook.level"
    >
      <span class="mt-1 inline-block w-1.5 h-1.5 rounded-full shrink-0" :class="inboxDotClass(hook.level)"></span>
      <span>
        {{ hook.text }}
        <button
          v-if="hook.showInstall"
          type="button"
          class="ml-1 underline underline-offset-2 hover:text-foreground cursor-pointer select-none"
          data-testid="inbox-hook-install-toggle"
          @click="showInstall = !showInstall"
        >{{ showInstall ? '收起' : '怎么装？' }}</button>
      </span>
    </div>

    <div
      v-if="showInstall && hook.showInstall"
      class="p-2.5 rounded-md border border-border/80 bg-muted/30 space-y-2 text-muted-foreground"
      data-testid="inbox-hook-install"
    >
      <p class="text-foreground font-semibold">它做什么</p>
      <p>在你工作时把 Web 上的追加指令实时送进对话，并在顶栏显示智能体真实运行状态（异步对话也依赖它）。</p>
      <p class="text-foreground font-semibold">怎么装</p>
      <p>在项目根目录执行，一条命令装好：</p>
      <pre class="whitespace-pre-wrap break-all text-foreground bg-background/60 border border-border/70 rounded-xs p-2 select-all" data-testid="inbox-hook-install-command">{{ installCmds.primary }}</pre>
      <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
        <button type="button" class="underline underline-offset-2 hover:text-foreground cursor-pointer" data-testid="inbox-hook-install-copy" @click="copyInstall(installCmds.primary)">复制命令</button>
        <button type="button" class="underline underline-offset-2 hover:text-foreground cursor-pointer" @click="showWindows = !showWindows">{{ showWindows ? '收起 Windows' : 'Windows 命令' }}</button>
      </div>
      <pre v-if="showWindows && installCmds.windows" class="whitespace-pre-wrap break-all text-foreground bg-background/60 border border-border/70 rounded-xs p-2 select-all">{{ installCmds.windows }}</pre>
      <template v-if="installCmds.grok">
        <p class="text-foreground font-semibold">用的是 Grok 主机？</p>
        <p>
          如果这台机器上的 <code class="text-foreground">agent</code> 已经换成 Grok（<code class="text-foreground">agent --version</code> 显示 grok），Cursor 格式的 hook 不会被执行。
          上面那条仍要先在项目里跑一次（写项目配置），再在这台机器上执行一次下面这条（用户级，一台机器一次，对所有项目生效；装好后新开或续跑的会话才会带上）：
        </p>
        <pre class="whitespace-pre-wrap break-all text-foreground bg-background/60 border border-border/70 rounded-xs p-2 select-all" data-testid="inbox-hook-install-grok">{{ installCmds.grok }}</pre>
        <div>
          <button type="button" class="underline underline-offset-2 hover:text-foreground cursor-pointer" data-testid="inbox-hook-install-grok-copy" @click="copyInstall(installCmds.grok)">复制 Grok 命令</button>
        </div>
      </template>
      <p class="text-foreground font-semibold">怎么确认</p>
      <p>装好后运行 <code class="text-foreground">relaymesh-hook status</code>；状态条上的收件箱图标旁会显示 hook 最近一次来问收件箱距今的时间（如 3s、5m），顶栏执行图标会反映 hook 汇报的运行状态。令牌不会写进任何项目文件。</p>
    </div>

    <!-- 异步对话：开关 + 状态（授权相关的都在「会话规范」弹窗里） -->
    <div
      v-if="asyncView"
      class="pt-2 border-t border-border/60 space-y-1.5"
      data-testid="async-mode-section"
      :data-state="asyncSummary.state"
    >
      <div class="flex items-center justify-between gap-2">
        <span class="font-semibold text-foreground">
          异步对话<span class="font-normal text-muted-foreground/70"> · 发完进度就继续工作</span>
        </span>
        <Switch
          data-testid="async-mode-switch"
          aria-label="异步对话"
          :checked="asyncView.enabled"
          :disabled="!asyncSummary.canToggle || asyncStore.busy"
          @update:checked="(v: boolean) => toggleAsync(v)"
        />
      </div>
      <p class="text-muted-foreground" data-testid="async-mode-status">
        <b class="text-foreground">{{ asyncSummary.label }}</b>
        <span v-if="asyncSummary.detail"> · {{ asyncSummary.detail }}</span>
      </p>
      <p v-if="asyncSummary.hint" class="text-muted-foreground/80" data-testid="async-mode-hint">{{ asyncSummary.hint }}</p>
    </div>

    <div class="pt-2 border-t border-border/60 text-muted-foreground" data-testid="inbox-counts">
      排队中 <b class="text-foreground tabular-nums">{{ queued }}</b> 条 · 已读取待确认 <b class="text-foreground tabular-nums">{{ delivered }}</b> 条
      <span class="block mt-0.5 text-muted-foreground/70">每条追加的状态与撤回按钮，在对话里它所在的位置。</span>
    </div>
  </div>
</template>
