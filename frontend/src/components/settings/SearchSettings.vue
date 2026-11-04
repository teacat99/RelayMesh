<script setup lang="ts">
import AgentSearchSettings from './AgentSearchSettings.vue'
import SearchHintsSettings from './SearchHintsSettings.vue'
import SearchIndexSettings from './SearchIndexSettings.vue'
import SemanticSettings from './SemanticSettings.vue'

// 「搜索」分类：全文索引（本机 SQLite，无外部依赖）+ 可选的语义检索（在线嵌入服务）+ 智能体能不能用这两种检索（MCP 的 search 工具）
// + 相关线索（#303 D：用户发消息时后台按含义找几条可能相关的旧内容挂在消息上，复用智能体的语义检索开关与范围）。
</script>

<template>
  <div class="space-y-7" data-testid="search-settings">
    <SearchIndexSettings />
    <SemanticSettings />
    <AgentSearchSettings />
    <SearchHintsSettings />
  </div>
</template>
