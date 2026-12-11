<script setup lang="ts">
import { computed, ref } from 'vue'
import { toast } from 'vue-sonner'
import { useTerminalStore } from '@/stores/terminal'
import { UnlockCancelled, toApiError } from '@/api/terminal'
import {
  RUN_LIMIT_GROUPS,
  agentRunDefaultText,
  agentRunDoneText,
  agentRunRange,
  effectiveValue,
  overrideOf,
  supportsAgentRunEdit,
  visibleRunLimitSpecs,
  type AgentRunLimitKey,
  type AgentRunLimitSpec,
} from '@/lib/terminal/agentRunLimits'
import ExecAgentRunLimitField from './ExecAgentRunLimitField.vue'

// 「运行频率限额」（#385，Hub 全局设置）：六项分三组——
//   智能体发起的运行（四项）：管理 Agent 经 MCP 的 preset_run 运行预设时的四道刹车（同时进行 / 每小时 / 每天合计 / 同一个预设的最小间隔）；
//   GUI 唤醒（一项）：同一个工作流 24 小时内最多唤醒几次；自动续跑（一项）：同一个预设 24 小时内最多续跑几次（Q325 选 b 追加）。
// 它们是防止「两个管理 Agent 互相唤醒形成循环」「失败的任务无休止自动重来」的刹车，不是为了限制正常使用，所以每项都有上下限、
// 没有「不限」这一档；你在网页上手动点「运行」不受智能体发起的运行那四项管。
// 每一项单独保存：需要再次验证密码、写审计（只在真的有变化时）、对下一次调用立刻生效；旧版 Hub（限额是代码常量）整块不显示，
// 只有前四项的 Hub 只显示前四项。
const terminal = useTerminalStore()
const supported = computed(() => supportsAgentRunEdit(terminal.prefs))
const view = computed(() => (supported.value ? (terminal.prefs?.agent_run ?? null) : null))
const limits = computed(() => terminal.prefs?.limits)
// 此刻该显示的项，按小节里的三组分开（某一组一项都没有就整组不显示）。
const specs = computed(() => visibleRunLimitSpecs(terminal.prefs))
const groups = computed(() => RUN_LIMIT_GROUPS.map(g => ({ ...g, specs: specs.value.filter(s => s.group === g.id) })).filter(g => g.specs.length > 0))

const saving = ref(false)
// 保存失败时显示在哪一项下面。
const errorKey = ref<AgentRunLimitKey | ''>('')
const error = ref('')

async function commit(spec: AgentRunLimitSpec, value: number | null) {
  saving.value = true
  error.value = ''
  errorKey.value = ''
  try {
    const next = await terminal.saveAgentRunLimits({ [spec.key]: value })
    if (next.agent_run) toast.success(agentRunDoneText(spec, value, next.agent_run), { duration: 3500 })
  } catch (e) {
    if (e instanceof UnlockCancelled) return
    error.value = toApiError(e).message
    errorKey.value = spec.key
    toast.error(`保存失败：${error.value}`, { duration: 4000 })
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section
    v-if="view"
    class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-3.5"
    aria-label="运行频率限额"
    data-testid="pref-agent-run"
  >
    <div class="flex items-center gap-2 flex-wrap">
      <div class="text-xs font-mono font-medium text-foreground">运行频率限额</div>
      <span class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono bg-primary/10 border border-primary/30 text-primary">所有项目 · 服务端设置</span>
    </div>

    <p class="text-[10px] leading-relaxed text-muted-foreground">
      这几个数是「两个管理 Agent 互相唤醒形成循环」「失败的任务无休止地自动重来」的刹车，不是为了限制正常使用——所以每项都有上下限，<span class="text-foreground">没有「不限」这一档</span>。
    </p>

    <div
      v-for="(g, gi) in groups"
      :key="g.id"
      class="space-y-3.5"
      :class="gi > 0 ? 'pt-3.5 border-t border-border/70' : ''"
      :data-testid="`pref-agent-run-group-${g.id}`"
    >
      <div class="space-y-1">
        <div class="text-[11px] font-mono font-medium text-foreground">{{ g.title }}</div>
        <p class="text-[10px] leading-relaxed text-muted-foreground">{{ g.intro }}</p>
      </div>
      <div class="space-y-3.5">
        <div
          v-for="(spec, i) in g.specs"
          :key="spec.key"
          :class="i > 0 ? 'pt-3.5 border-t border-border/60' : ''"
        >
          <ExecAgentRunLimitField
            :spec="spec"
            :range="agentRunRange(spec, limits)"
            :current="effectiveValue(view, spec.key) ?? 0"
            :override="overrideOf(view, spec.key)"
            :default-text="agentRunDefaultText(spec, view)"
            :busy="saving"
            :error="errorKey === spec.key ? error : ''"
            @apply="(n: number) => commit(spec, n)"
            @restore="commit(spec, null)"
          />
        </div>
      </div>
    </div>

    <p class="text-[10px] leading-relaxed text-muted-foreground" data-testid="pref-agent-run-order">
      智能体发起的运行的检查顺序：每天合计 → 同一个预设的间隔 → 同时进行 → 每小时；被拒绝的调用不占名额，已经成功发起的记录在 Hub 重启后仍然有效。
      保存后对下一次调用（GUI 唤醒与自动续跑是下一次唤醒 / 下一次续跑的判断）立刻生效，不用重启；修改需要再次验证密码，并写入审计日志（只在真的有变化时记一条，详情是各项的设置值，不含任何运行内容）。
    </p>
  </section>
</template>
