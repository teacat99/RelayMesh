<script setup lang="ts">
// 设置 → 「会话规范」（#422 改进）：写给会话里智能体看的三类规则的「默认版本」，合并了原来的「授权档位」与「会话提示词」两页。
// 三个页签与会话里输入区工具条「会话规范」弹窗的三个页签一一对应——授权档位 / 常驻规则（内置模板）/ 唤醒词（全局覆盖）；
// 每一类都是「默认 + 自定义」：这里管默认版本，每个会话在弹窗里可以改成自己的版本，没写就用这里的。
// 当前页签存在设置界面状态里（settingsUi.rulesTab）：别处的深链（弹窗里的「在设置里管理默认档位…」等）直接指定页签，
// 旧的「授权档位」「会话提示词」分类 id 也会落到对应的页签（见 lib/settingsRegistry.ts）。
// 页签第一次点开才挂载，挂载后用 v-show 保留里面没保存的文字。
import { reactive, watch } from 'vue'
import { SESSION_RULES_TABS, type SessionRulesTab } from '@/lib/settingsRegistry'
import { useSettingsUiStore } from '@/stores/settingsUi'
import AuthProfileSettings from './AuthProfileSettings.vue'
import ResidentTemplateSettings from './ResidentTemplateSettings.vue'
import WakeTemplateSettings from './WakeTemplateSettings.vue'

const ui = useSettingsUiStore()

/** 已经点开过的页签：只挂载看过的，免得一进设置就把三页的数据都取一遍。 */
const seen = reactive<Record<SessionRulesTab, boolean>>({ auth: false, resident: false, wake: false })

watch(
  () => ui.rulesTab,
  tab => {
    seen[tab] = true
  },
  { immediate: true },
)

function pick(tab: SessionRulesTab) {
  ui.rulesTab = tab
}
</script>

<template>
  <div class="space-y-3" data-testid="session-rules-settings" :data-tab="ui.rulesTab">
    <div class="flex items-end gap-4 h-9 border-b border-border/60" role="tablist" data-testid="rules-settings-tabs">
      <button
        v-for="t in SESSION_RULES_TABS"
        :key="t.id"
        type="button"
        role="tab"
        :data-testid="`rules-settings-tab-${t.id}`"
        :aria-selected="ui.rulesTab === t.id"
        class="h-full -mb-px px-0.5 border-b-2 text-xs cursor-pointer transition-colors"
        :class="ui.rulesTab === t.id ? 'border-primary text-foreground font-semibold' : 'border-transparent text-muted-foreground hover:text-foreground'"
        @click="pick(t.id)"
      >{{ t.label }}</button>
    </div>

    <div v-if="seen.auth" v-show="ui.rulesTab === 'auth'" role="tabpanel" data-testid="rules-settings-panel-auth">
      <AuthProfileSettings />
    </div>
    <div v-if="seen.resident" v-show="ui.rulesTab === 'resident'" role="tabpanel" data-testid="rules-settings-panel-resident">
      <ResidentTemplateSettings />
    </div>
    <div v-if="seen.wake" v-show="ui.rulesTab === 'wake'" role="tabpanel" data-testid="rules-settings-panel-wake">
      <WakeTemplateSettings />
    </div>
  </div>
</template>
