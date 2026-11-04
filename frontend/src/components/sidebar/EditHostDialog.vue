<script setup lang="ts">
// 会话「编辑主机」（#299）：为某一个会话固定主机，或清除固定、回到自动。
//
// 会话的主机平时由服务端每一轮重新算出来（凭据绑定 > 全局设置 > 环境变量 > 沿用 > 默认）；固定之后这个值排在整条链
// 的最前面，智能体用哪个凭据汇报都不会再改它——只有你（网页登录）能改，MCP 工具没有任何入口，模型也改不了。
// 固定时名下已有的会话与排队中的追加一并改成新主机，历史留在同一个主机分组里；项目成员按「主机 + 目录」认，
// 所以对话框里先预演一遍：改多少行、项目归属会不会变，确认之后才保存（保存时服务端在一个事务里做完并校验）。
import { computed, nextTick, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { Server } from 'lucide-vue-next'
import Dialog from '../ui/dialog/Dialog.vue'
import DialogContent from '../ui/dialog/DialogContent.vue'
import DialogDescription from '../ui/dialog/DialogDescription.vue'
import DialogTitle from '../ui/dialog/DialogTitle.vue'
import Button from '../ui/button/Button.vue'
import { useSessionStore } from '../../stores/session'
import { workflowHostApi, type WorkflowHostChange, type WorkflowHostInfo } from '../../api/workflowHost'
import { checkHostName, collectNewSessionSuggestions } from '../../lib/newSession'
import { autoHostHint, describeHostChange, hostSourceText, setBlockedReason } from '../../lib/workflowHost'

const props = defineProps<{
  open: boolean
  workflowId: string
  /** 会话显示名，只用于对话框的说明文字。 */
  title: string
}>()
const emit = defineEmits<{ (e: 'update:open', val: boolean): void }>()

const sessionStore = useSessionStore()

const info = ref<WorkflowHostInfo | null>(null)
const loading = ref(false)
const loadError = ref('')
const input = ref('')
const inputRef = ref<HTMLInputElement | null>(null)
const preview = ref<WorkflowHostChange | null>(null)
/** 预览对应的输入值：输入又变了、预览还没回来之前，不能拿旧预览当依据去保存。 */
const previewFor = ref('')
const previewing = ref(false)
const previewError = ref('')
const busy = ref(false)
const error = ref('')

const hostSuggestions = computed(() => collectNewSessionSuggestions(sessionStore.sessions).hosts)
const check = computed(() => checkHostName(input.value))
const inputError = computed(() => (!check.value.ok && input.value.trim() ? check.value.message : ''))
const value = computed(() => (check.value.ok ? check.value.value : ''))
const blocked = computed(() => {
  if (!info.value) return '正在读取…'
  if (!check.value.ok) return check.value.message
  return setBlockedReason(info.value, value.value)
})
const view = computed(() => (preview.value && previewFor.value === value.value ? describeHostChange(preview.value) : null))
const canSave = computed(() => !blocked.value && !busy.value && !!view.value && !view.value.noop)
/** 输入框下的一行提示：被拦住时说明原因（空输入与读取中不吓人，按钮灰着就够了）。 */
const blockedHint = computed(() => (info.value && input.value.trim() ? blocked.value : ''))

const projectText = computed(() => {
  const i = info.value
  if (!i) return ''
  if (!(i.project_dir ?? '').trim()) return '还没有汇报过目录，所以谈不上项目归属'
  return `${i.project ? `项目「${i.project.name}」` : '不属于任何项目'} · ${i.project_dir}`
})

let timer: ReturnType<typeof setTimeout> | null = null
let previewSeq = 0

function resetPreview() {
  if (timer) clearTimeout(timer)
  timer = null
  previewSeq++ // 在途的预览作废
  preview.value = null
  previewFor.value = ''
  previewError.value = ''
  previewing.value = false
}

async function runPreview(v: string) {
  const seq = ++previewSeq
  previewing.value = true
  previewError.value = ''
  try {
    const res = await workflowHostApi.preview(props.workflowId, v)
    if (seq !== previewSeq) return
    preview.value = res
    previewFor.value = v
  } catch (e: any) {
    if (seq !== previewSeq) return
    previewError.value = e?.response?.data?.error || e?.message || '预览失败，请稍后重试'
  } finally {
    if (seq === previewSeq) previewing.value = false
  }
}

// 输入变了（或信息读回来了）：旧预览作废，输入合规且有变化时稍等一下再预演，避免每敲一个字都请求
watch([value, info], () => {
  resetPreview()
  if (!props.open || !info.value || blocked.value) return
  const v = value.value
  timer = setTimeout(() => void runPreview(v), 250)
})

watch(
  () => props.open,
  async isOpen => {
    resetPreview()
    if (!isOpen) return
    info.value = null
    input.value = ''
    error.value = ''
    loadError.value = ''
    busy.value = false
    loading.value = true
    const wf = props.workflowId
    try {
      const got = await workflowHostApi.get(wf)
      if (!props.open || wf !== props.workflowId) return // 读的过程中关了 / 换了会话
      info.value = got
      // 预填固定值；没固定过就预填现在的主机——想固定成它，直接点保存
      input.value = got.override || got.host || ''
      void nextTick(() => {
        inputRef.value?.focus()
        inputRef.value?.select()
      })
    } catch (e: any) {
      if (props.open && wf === props.workflowId) loadError.value = e?.response?.data?.error || e?.message || '读取失败，请稍后重试'
    } finally {
      loading.value = false
    }
  },
)

async function apply(hostName: string, doneText: (changed: WorkflowHostChange) => string) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    const res = await workflowHostApi.set(props.workflowId, hostName)
    sessionStore.onWorkflowHostChanged(props.workflowId)
    toast.success(res.noop ? '主机没有变化' : doneText(res))
    emit('update:open', false)
  } catch (e: any) {
    error.value = e?.response?.data?.error || e?.message || '保存失败，请稍后重试'
  } finally {
    busy.value = false
  }
}

function save() {
  if (!canSave.value) return
  const v = value.value
  void apply(v, res => `已把主机固定为「${v}」${res.sessions_to_move > 0 ? `，改写了 ${res.sessions_to_move} 条会话` : ''}`)
}

function clearOverride() {
  if (!info.value?.override) return
  void apply('', () => '已清除固定，主机从下一轮汇报起回到自动计算')
}

const fieldClass =
  'w-full px-2.5 py-1.5 rounded-sm border border-border/80 bg-background text-sm font-mono text-foreground focus:outline-none focus:ring-1 focus:ring-primary/50'
const labelClass = 'text-[11px] font-bold text-muted-foreground uppercase tracking-wider'
</script>

<template>
  <Dialog :open="open" @update:open="emit('update:open', $event)">
    <DialogContent
      class="sm:max-w-lg p-4 bg-card border border-border rounded-md shadow-modal font-mono max-h-[92vh] overflow-y-auto"
      data-testid="edit-host-dialog"
    >
      <DialogTitle class="flex items-center gap-2 text-sm font-bold text-foreground mb-1">
        <Server class="w-4 h-4 text-primary" />
        <span>编辑主机</span>
      </DialogTitle>
      <DialogDescription class="text-[11px] text-muted-foreground leading-normal mb-3 break-words">
        会话「{{ title || workflowId }}」归属的主机标签：侧栏按它分组，项目成员按「主机 + 目录」认。
      </DialogDescription>

      <p v-if="loading" class="text-xs text-muted-foreground py-6 text-center" data-testid="edit-host-loading">正在读取…</p>
      <p v-else-if="loadError" class="text-xs text-destructive leading-normal py-3" role="alert" data-testid="edit-host-load-error">{{ loadError }}</p>

      <div v-else-if="info" class="space-y-3">
        <!-- 现状：现在的主机、它是怎么来的、所属项目 -->
        <dl class="rounded-sm border border-border/60 bg-muted/30 px-2.5 py-2 space-y-1.5 text-[11px] leading-normal" data-testid="edit-host-facts">
          <div class="flex gap-2">
            <dt class="shrink-0 w-14 text-muted-foreground">当前主机</dt>
            <dd class="min-w-0 break-all font-bold text-foreground" data-testid="edit-host-current">{{ info.host || '（还没有）' }}</dd>
          </div>
          <div class="flex gap-2">
            <dt class="shrink-0 w-14 text-muted-foreground">来源</dt>
            <dd class="min-w-0 text-foreground" data-testid="edit-host-source">{{ hostSourceText(info) }}</dd>
          </div>
          <div class="flex gap-2">
            <dt class="shrink-0 w-14 text-muted-foreground">归属</dt>
            <dd class="min-w-0 break-all text-foreground" data-testid="edit-host-project">{{ projectText }}</dd>
          </div>
        </dl>

        <div class="space-y-1.5">
          <label for="edit-host-input" :class="labelClass">固定为</label>
          <input
            id="edit-host-input"
            ref="inputRef"
            v-model="input"
            type="text"
            autocomplete="off"
            autocapitalize="off"
            spellcheck="false"
            list="edit-host-list"
            :class="fieldClass"
            placeholder="输入主机标签，例如 tkydev"
            data-testid="edit-host-input"
            :aria-invalid="!!inputError"
            :disabled="busy"
            @keydown.enter.prevent="save"
          />
          <datalist id="edit-host-list">
            <option v-for="h in hostSuggestions" :key="h" :value="h" />
          </datalist>
          <p v-if="inputError" class="text-[10px] text-destructive leading-normal" data-testid="edit-host-input-error">{{ inputError }}</p>
          <p v-else-if="blockedHint" class="text-[10px] text-muted-foreground leading-normal" data-testid="edit-host-blocked">{{ blockedHint }}</p>
          <p v-else class="text-[10px] text-muted-foreground leading-normal">
            固定后，智能体用哪个凭据汇报都不会再改这个会话的主机；名下已有的会话与排队中的追加会一并改成新主机。只有你能改，智能体改不了。
          </p>
        </div>

        <!-- 预演：改多少行、项目归属会不会变 -->
        <div aria-live="polite" data-testid="edit-host-preview-area">
          <p v-if="previewing" class="text-[11px] text-muted-foreground" data-testid="edit-host-previewing">正在计算影响…</p>
          <p v-else-if="previewError" class="text-[11px] text-destructive leading-normal" role="alert" data-testid="edit-host-preview-error">{{ previewError }}</p>
          <div v-else-if="view" class="rounded-sm border border-border/60 px-2.5 py-2 space-y-1.5" data-testid="edit-host-preview">
            <p class="text-xs font-bold text-foreground leading-normal" data-testid="edit-host-headline">{{ view.headline }}</p>
            <p v-for="(line, i) in view.lines" :key="`l${i}`" class="text-[11px] text-muted-foreground leading-normal" data-testid="edit-host-line">{{ line }}</p>
            <p
              v-for="(line, i) in view.warnings"
              :key="`w${i}`"
              class="text-[11px] leading-normal rounded-sm px-2 py-1 bg-amber-500/10 text-amber-700 dark:text-amber-300 border border-amber-500/30"
              data-testid="edit-host-warning"
            >{{ line }}</p>
          </div>
        </div>

        <!-- 已固定时：说明清除之后的去向 -->
        <p v-if="info.override" class="text-[10px] text-muted-foreground leading-normal" data-testid="edit-host-clear-hint">
          已固定为「{{ info.override }}」。{{ autoHostHint(info) }}已有记录保持现在的标签，不会被改写。
        </p>

        <p v-if="error" class="text-[11px] text-destructive leading-normal" role="alert" data-testid="edit-host-error">{{ error }}</p>

        <div class="flex flex-wrap items-center justify-end gap-2 pt-2 border-t border-border/50">
          <Button
            v-if="info.override"
            type="button"
            variant="outline"
            size="sm"
            class="text-xs mr-auto"
            data-testid="edit-host-clear"
            :disabled="busy"
            @click="clearOverride"
          >
            清除固定
          </Button>
          <Button type="button" variant="ghost" size="sm" class="text-xs" :disabled="busy" @click="emit('update:open', false)">取消</Button>
          <Button type="button" size="sm" class="text-xs px-3" data-testid="edit-host-save" :disabled="!canSave" @click="save">
            {{ busy ? '保存中…' : '保存并固定' }}
          </Button>
        </div>
      </div>
    </DialogContent>
  </Dialog>
</template>
