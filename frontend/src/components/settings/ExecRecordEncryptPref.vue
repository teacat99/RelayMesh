<script setup lang="ts">
import { computed, ref } from 'vue'
import { toast } from 'vue-sonner'
import { useTerminalStore } from '@/stores/terminal'
import { UnlockCancelled, toApiError } from '@/api/terminal'
import { encryptionSourceLine, supportsEncryptSwitch } from '@/lib/terminal/retention'
import Button from '../ui/button/Button.vue'
import ConfirmDialog from '../terminal/ConfirmDialog.vue'

// 记录加密开关（#363）：模型运行记录写库前加密，并让升级过的主机按 Hub 的公钥加密新写入的会话记录与命令输出。
// 以前只能改环境变量 RELAYMESH_RECORD_ENCRYPT 再重启服务；现在可以在这里直接切换，不用重启：
// 它只影响之后写入的记录，不会改写已有的；关闭也不会删除密钥，已加密的记录照样读得出来。需要再次验证密码，并写入审计。
// 开启时如果没有可用密钥（没有环境变量密钥、数据目录又不可写），服务端会拒绝并还原，界面显示原因。
const terminal = useTerminalStore()
const enc = computed(() => terminal.status?.run_storage?.encryption ?? null)
// 旧版 Hub 的状态里没有 overridden 字段，不认识这个开关：整块不显示（旧的环境变量说明仍在「存储与保护」里）。
const supported = computed(() => supportsEncryptSwitch(enc.value))
const on = computed(() => enc.value?.switch === true)
const overridden = computed(() => enc.value?.overridden === true)

const saving = ref(false)
const error = ref('')
const confirmOpen = ref(false)
const pending = ref<boolean | null | undefined>(undefined)

async function commit(value: boolean | null) {
  saving.value = true
  error.value = ''
  try {
    await terminal.saveRecordEncrypt(value)
    if (value === null) toast.success('已恢复默认：加密开关重新按环境变量 RELAYMESH_RECORD_ENCRYPT', { duration: 2800 })
    else if (value) toast.success('已开启记录加密：之后新写入的记录会加密保存', { duration: 2800 })
    else toast.success('已关闭记录加密：之后新写入的记录以明文保存，已加密的仍可读取', { duration: 2800 })
  } catch (e) {
    if (e instanceof UnlockCancelled) return
    error.value = toApiError(e).message
    toast.error(`保存失败：${error.value}`, { duration: 4000 })
  } finally {
    saving.value = false
  }
}

function request(value: boolean | null) {
  error.value = ''
  const e = enc.value
  if (!e) return
  const target = value === null ? e.env_default === true : value
  // 把保护关掉才需要二次确认；开启与「恢复后仍是开」都不需要。
  if (!target && e.switch) {
    pending.value = value
    confirmOpen.value = true
    return
  }
  void commit(value)
}

function onConfirm() {
  const v = pending.value
  confirmOpen.value = false
  pending.value = undefined
  if (v !== undefined) void commit(v)
}
</script>

<template>
  <section
    v-if="supported && enc"
    class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5"
    aria-label="记录加密开关"
    data-testid="pref-record-encrypt"
  >
    <div class="flex items-center gap-2 flex-wrap">
      <div class="text-xs font-mono font-medium text-foreground">记录加密开关</div>
      <span class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono bg-primary/10 border border-primary/30 text-primary">运行记录 + 主机端记录 · 服务端设置</span>
      <span
        class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono border"
        :class="on ? 'bg-primary/10 border-primary/30 text-primary' : 'bg-muted/60 border-border/70 text-muted-foreground'"
        data-testid="pref-record-encrypt-state"
        :data-on="on"
        :data-overridden="overridden"
      >{{ on ? '开启' : '关闭' }}</span>
    </div>

    <div class="flex items-center gap-2 flex-wrap">
      <Button
        :variant="on ? 'default' : 'outline'"
        size="sm"
        class="h-7 px-3 rounded-sm text-xs"
        :disabled="saving || on"
        data-testid="pref-record-encrypt-on"
        @click="request(true)"
      >开启</Button>
      <Button
        :variant="!on ? 'default' : 'outline'"
        size="sm"
        class="h-7 px-3 rounded-sm text-xs"
        :disabled="saving || !on"
        data-testid="pref-record-encrypt-off"
        @click="request(false)"
      >关闭</Button>
      <Button
        v-if="overridden"
        variant="outline"
        size="sm"
        class="h-7 px-3 rounded-sm text-xs"
        :disabled="saving"
        data-testid="pref-record-encrypt-restore"
        @click="request(null)"
      >恢复默认</Button>
    </div>

    <p class="text-[10px] leading-relaxed text-muted-foreground" data-testid="pref-record-encrypt-source">{{ encryptionSourceLine(enc) }}</p>
    <p v-if="error" class="text-[10px] text-destructive" role="alert" data-testid="pref-record-encrypt-error">{{ error }}</p>

    <p class="text-[10px] leading-relaxed text-muted-foreground">
      在这里切换不用重启服务，只影响之后写入的记录，不会改写已有的。开启时如果还没有密钥，会在数据目录自动生成一把（环境变量 RELAYMESH_RECORD_KEY 提供的密钥优先）；
      密钥不在数据库文件里，备份时请另外保管。关闭不会删除密钥，已加密的记录仍然读得出来。开关一变，Hub 会立刻把新策略下发给在线主机；修改需要再次验证密码，并写入审计日志。
    </p>

    <ConfirmDialog
      :open="confirmOpen"
      title="确认关闭记录加密？"
      description="关闭后，新写入的模型运行记录会以明文保存在数据库里，在线主机也不再加密新写入的会话记录与命令输出。已经加密的记录仍然可以读取，但要一直保留密钥；它们不会被改写成明文。"
      confirm-text="确认关闭"
      destructive
      :busy="saving"
      @update:open="(v: boolean) => { confirmOpen = v; if (!v) pending = undefined }"
      @confirm="onConfirm"
    />
  </section>
</template>
