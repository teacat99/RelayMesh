<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { toast } from 'vue-sonner'
import { Switch } from '../ui/switch'
import { useCredentialsStore } from '../../stores/credentials'
import { useTerminalStore } from '../../stores/terminal'
import type { HostView } from '../../api/terminal'
import { tempTokenRows, wouldGrantTemp } from '../../lib/terminal/modelAccess'

// 临时主机卡片里的「授权的令牌」清单（#352）。
// 持久主机的授权写在令牌自己的主机名单里（设置 → 模型授权矩阵）；临时主机每次都是新身份、重启即消失，
// 它的授权只放 Hub 内存，不进令牌、不写库，随主机一起消失，所以在这里单独授权。令牌写着「全部主机」的不用授权——
// 它本来就覆盖临时主机，但主机一侧的「允许模型使用」开关仍然要开。
const props = defineProps<{ host: HostView }>()

const store = useTerminalStore()
const credStore = useCredentialsStore()

const busy = reactive<Record<string, boolean>>({})
const granting = ref(false)

// 令牌清单只在这里用得到：卡片展开、主机允许模型时才取；取过一次的列表由凭据 store 复用。
onMounted(() => {
  if (!credStore.credentials.length && !credStore.isLoading) void credStore.fetchCredentials()
})

const rows = computed(() => tempTokenRows(credStore.credentials, props.host.model_tokens))
const grantedCount = computed(() => rows.value.filter(r => r.granted).length)
const pending = computed(() => wouldGrantTemp(rows.value))

async function toggle(id: number, name: string, on: boolean) {
  const key = `t:${id}`
  if (busy[key]) return
  busy[key] = true
  try {
    await store.setTempModelToken(props.host.machine_code, id, on)
    toast.success(on ? `已授权「${name}」使用这台临时主机` : `已收回「${name}」对这台临时主机的授权`, {
      description: on ? undefined : '这台主机上这把令牌进行中的模型命令已被取消。',
    })
  } catch (e) {
    store.notifyError(e, on ? '授权失败' : '收回失败')
  } finally {
    busy[key] = false
  }
}

async function grantAll() {
  if (granting.value || !pending.value.length) return
  granting.value = true
  try {
    const r = await store.grantModelsToExisting(props.host.machine_code)
    toast.success(r.granted.length ? `已授权 ${r.granted.length} 把令牌使用这台临时主机` : '没有需要授权的令牌')
  } catch (e) {
    store.notifyError(e, '授权失败')
  } finally {
    granting.value = false
  }
}
</script>

<template>
  <div class="space-y-1.5" data-testid="temp-host-tokens">
    <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
      <p class="text-[11px] font-medium text-foreground">授权的令牌</p>
      <span class="text-[11px] text-muted-foreground tabular-nums" data-testid="temp-token-count">{{ grantedCount }} / {{ rows.length }}</span>
      <span class="flex-1" />
      <button
        v-if="pending.length"
        type="button"
        class="h-6 px-2 rounded-sm text-[11px] text-muted-foreground hover:text-foreground hover:bg-muted cursor-pointer transition-colors disabled:opacity-50"
        :disabled="granting"
        title="把这台临时主机授权给下面还没有授权的令牌（能力 URL 令牌与写着「全部主机」的不动）"
        data-testid="temp-token-grant-all"
        @click="grantAll"
      >授予全部（{{ pending.length }} 把）</button>
    </div>

    <p v-if="!rows.length" class="text-[11px] leading-snug text-muted-foreground" data-testid="temp-token-empty">
      还没有带终端权限的 MCP 令牌。先在「设置 → 令牌」里创建一把，再回来授权。
    </p>
    <ul v-else class="space-y-1">
      <li v-for="t in rows" :key="t.id" class="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs" :data-testid="`temp-token-${t.id}`">
        <Switch
          :checked="t.granted"
          :disabled="busy[`t:${t.id}`] || t.viaWildcard"
          :aria-label="`授权「${t.name}」使用这台临时主机`"
          @update:checked="(v: boolean) => toggle(t.id, t.name, v)"
        />
        <span class="min-w-0 truncate" :class="t.active && !t.expired ? 'text-foreground' : 'text-muted-foreground line-through'">{{ t.name }}</span>
        <span v-if="t.viaWildcard" class="text-[10px] px-1.5 py-0.5 rounded-sm bg-muted text-muted-foreground" title="这把令牌写的是「全部主机」，本来就覆盖临时主机；要限制请到令牌上改主机名单。">全部主机</span>
        <span v-if="t.capability" class="text-[10px] px-1.5 py-0.5 rounded-sm bg-amber-500/10 text-amber-700 dark:text-amber-300" title="能力 URL 令牌：链接本身就是凭据，只有明确点开才会授权。">能力 URL</span>
        <span v-if="!t.active" class="text-[10px] px-1.5 py-0.5 rounded-sm bg-muted text-muted-foreground">已停用</span>
        <span v-else-if="t.expired" class="text-[10px] px-1.5 py-0.5 rounded-sm bg-muted text-muted-foreground">已过期</span>
      </li>
    </ul>

    <p class="text-[11px] leading-snug text-muted-foreground">
      这里的授权只保存在 Hub 内存里，不写库：这台临时主机到期、被停用或 Hub 重启后，设置和授权都会清空，下次启用要重新开。
      模型的运行记录与审计事件照常写入数据库——那是记录发生过什么，不是授权状态。
    </p>
  </div>
</template>
