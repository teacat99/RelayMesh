<script setup lang="ts">
// 把一段文字里命中检索词的部分用 <mark> 标出来（规则与全局搜索一致：不区分大小写、相邻与重叠的命中并成一段）。
// 没有检索词、或词在这段文字里找不到时原样输出，文字内容（textContent）始终和原文一致。
import { computed } from 'vue'
import { splitHighlight } from '../../lib/searchUi'

const props = defineProps<{ text: string; terms?: readonly string[] }>()
const parts = computed(() => splitHighlight(props.text, props.terms))
</script>

<template>
  <template v-for="(p, i) in parts" :key="i"><mark v-if="p.hit" class="rounded-xs bg-primary/20 px-0.5 text-foreground">{{ p.text }}</mark><template v-else>{{ p.text }}</template></template>
</template>
