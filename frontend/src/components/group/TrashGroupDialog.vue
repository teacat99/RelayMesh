<script setup lang="ts">
// 删除已归档群聊的确认框（#321）：先取预览（范围有多大、会发生什么、现在能不能删），再要求手动输入群名确认，
// 确认后整个群移进回收站（保留期内可恢复）。参照会话的 TrashWorkflowDialog：群名由服务端给（预览里的 confirm_name）并在删除时再核对一次，
// 前端的核对只是让按钮不在输错时亮起来。「项目与会话本身不会被删除」「群授权会被撤销」都写在确认之前，不让人点完才发现。
import { computed, nextTick, ref, watch } from 'vue'
import { AlertTriangle, Loader2, Trash2 } from 'lucide-vue-next'
import Dialog from '../ui/dialog/Dialog.vue'
import DialogContent from '../ui/dialog/DialogContent.vue'
import DialogDescription from '../ui/dialog/DialogDescription.vue'
import DialogTitle from '../ui/dialog/DialogTitle.vue'
import Button from '../ui/button/Button.vue'
import { groupTrashApi, type GroupTrashPreview, type GroupTrashResult } from '../../api/trash'
import { workErrorMessage } from '../../api/workItems'
import { useGroupStore } from '../../stores/groups'
import { useTrashStore } from '../../stores/trash'
import { canSubmitGroupTrash, groupGrantLine, groupTrashEffectLines, groupTrashScopeText, trashConfirmLabel } from '../../lib/trash'

const props = defineProps<{
  open: boolean
  groupId: string
  /** 列表上显示的群名，只用来在说明里指名；要输入的名字以预览里的 confirm_name 为准。 */
  title: string
}>()

const emit = defineEmits<{
  (e: 'update:open', val: boolean): void
  (e: 'trashed', result: GroupTrashResult): void
}>()

const groupStore = useGroupStore()
const trashStore = useTrashStore()

const preview = ref<GroupTrashPreview | null>(null)
const loading = ref(false)
const loadError = ref('')
const typed = ref('')
const busy = ref(false)
const submitError = ref('')
const inputRef = ref<HTMLInputElement | null>(null)

// 预览请求的代数：关掉又打开（或换一个群）之后，迟到的旧响应不能盖掉新的
let loadSeq = 0

const retentionDays = computed(() => preview.value?.retention_days ?? 30)
const blocked = computed(() => (preview.value?.blockers.length ?? 0) > 0)
const canSubmit = computed(() => canSubmitGroupTrash(preview.value, typed.value, busy.value))
const effects = computed(() => (preview.value ? groupTrashEffectLines(preview.value) : []))

async function loadPreview() {
  const seq = ++loadSeq
  loading.value = true
  loadError.value = ''
  preview.value = null
  try {
    const p = await groupTrashApi.preview(props.groupId)
    if (seq !== loadSeq) return
    preview.value = p
    if (p.blockers.length === 0) void nextTick(() => inputRef.value?.focus())
  } catch (err) {
    if (seq !== loadSeq) return
    loadError.value = workErrorMessage(err, '检查失败，请稍后重试')
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

watch(
  () => props.open,
  isOpen => {
    if (!isOpen) {
      loadSeq++ // 作废在途的预览
      return
    }
    typed.value = ''
    submitError.value = ''
    busy.value = false
    void loadPreview()
  },
  { immediate: true }
)

async function submit() {
  if (!canSubmit.value) return
  busy.value = true
  submitError.value = ''
  try {
    const result = await groupTrashApi.trash(props.groupId, typed.value)
    // 删除已经成功：本地列表立刻校准（实时事件稍后到达只会再校准一次），回收站列表也跟着刷新
    void groupStore.load()
    void trashStore.fetch()
    emit('trashed', result)
    emit('update:open', false)
  } catch (err) {
    submitError.value = workErrorMessage(err, '删除失败，请稍后重试')
    // 409：拦着不让删的原因在打开确认框之后出现了（例如群被取消归档）——重新取预览，让界面显示最新的拦截
    const status = (err as { response?: { status?: number } })?.response?.status
    if (status === 409) void loadPreview()
  } finally {
    busy.value = false
  }
}

// 提交期间不允许关掉（请求已经发出，关掉只会让人看不到结果）
function onOpenChange(v: boolean) {
  if (!v && busy.value) return
  emit('update:open', v)
}
</script>

<template>
  <Dialog :open="open" @update:open="onOpenChange">
    <DialogContent
      layer="top"
      :show-close="!busy"
      class="w-[94vw] sm:max-w-md max-h-[90dvh] overflow-y-auto p-4 bg-card border border-border rounded-md shadow-modal font-mono"
      data-testid="group-trash-dialog"
      :data-group-id="groupId"
    >
      <DialogTitle class="flex items-center gap-2 pr-6 text-sm font-bold text-foreground">
        <Trash2 class="w-4 h-4 shrink-0 text-destructive" aria-hidden="true" />
        <span>删除已归档群聊</span>
      </DialogTitle>
      <DialogDescription class="text-[11px] leading-relaxed break-words">
        「<span class="text-foreground font-semibold">{{ preview?.confirm_name || title || groupId }}</span>」会整个移进回收站，不是立刻永久删除。
      </DialogDescription>

      <div v-if="loading" class="flex items-center gap-2 py-3 text-xs text-muted-foreground" data-testid="group-trash-loading">
        <Loader2 class="w-3.5 h-3.5 animate-spin" aria-hidden="true" />
        <span>正在检查这个群的内容…</span>
      </div>

      <div v-else-if="loadError" class="space-y-2" data-testid="group-trash-load-error">
        <p class="text-xs text-destructive leading-relaxed break-words">{{ loadError }}</p>
        <Button variant="outline" size="sm" class="text-xs max-md:min-h-11" @click="loadPreview">重试</Button>
      </div>

      <div v-else-if="preview" class="space-y-3">
        <p class="rounded-xs border border-border/60 bg-muted/40 px-2.5 py-1.5 text-[11px] text-foreground leading-relaxed" data-testid="group-trash-scope">
          {{ groupTrashScopeText({ messages: preview.messages, members: preview.members, active_members: preview.active_members, bytes: preview.bytes }) }}
        </p>

        <!-- 被拦着删不了的时候不再讲「会怎么删」，只剩范围与拦截原因，免得读成「马上就能删」 -->
        <template v-if="!blocked">
          <ul class="space-y-1 text-[11px] text-muted-foreground leading-relaxed list-disc pl-4" data-testid="group-trash-effects">
            <li v-for="line in effects" :key="line" class="break-words">{{ line }}</li>
          </ul>

          <div
            v-if="preview.grants.length > 0"
            class="space-y-1 rounded-xs border border-amber-500/50 bg-amber-500/10 px-2.5 py-2 text-[11px] text-amber-800 dark:text-amber-200 leading-relaxed"
            data-testid="group-trash-grants"
          >
            <p class="font-semibold">将被撤销的群授权（{{ preview.grants.length }} 条）：</p>
            <ul class="list-disc pl-5 space-y-0.5">
              <li v-for="g in preview.grants" :key="g.id" class="break-words" data-testid="group-trash-grant">{{ groupGrantLine(g) }}</li>
            </ul>
          </div>
        </template>

        <div
          v-if="blocked"
          role="alert"
          class="space-y-1.5 rounded-xs border border-amber-500/50 bg-amber-500/10 px-2.5 py-2 text-[11px] text-amber-800 dark:text-amber-200 leading-relaxed"
          data-testid="group-trash-blockers"
        >
          <p class="flex items-center gap-1.5 font-semibold"><AlertTriangle class="w-3.5 h-3.5 shrink-0" aria-hidden="true" />现在还不能删除：</p>
          <ul class="list-disc pl-5 space-y-1">
            <li v-for="b in preview.blockers" :key="b" class="break-words">{{ b }}</li>
          </ul>
        </div>

        <div v-else class="space-y-1.5">
          <label for="group-trash-confirm-input" class="block text-[11px] text-muted-foreground leading-relaxed">
            请输入群名
            <code class="mx-0.5 rounded-xs bg-muted px-1.5 py-0.5 text-foreground break-all" data-testid="group-trash-confirm-name">{{ preview.confirm_name }}</code>
            以确认：
          </label>
          <input
            id="group-trash-confirm-input"
            ref="inputRef"
            v-model="typed"
            type="text"
            autocomplete="off"
            autocapitalize="off"
            spellcheck="false"
            :disabled="busy"
            class="w-full px-2.5 py-1.5 max-md:min-h-11 rounded-sm border border-border/80 bg-background text-sm font-mono text-foreground focus:outline-none focus:ring-1 focus:ring-destructive/60 disabled:opacity-60"
            placeholder="输入上面的群名"
            data-testid="group-trash-confirm-input"
            @keydown.enter.prevent="submit"
          />
        </div>

        <p v-if="submitError" role="alert" class="text-xs text-destructive leading-relaxed break-words" data-testid="group-trash-error">{{ submitError }}</p>
      </div>

      <div class="flex flex-col-reverse gap-2 border-t border-border/50 pt-3 sm:flex-row sm:items-center sm:justify-end">
        <Button type="button" variant="ghost" size="sm" class="text-xs max-md:min-h-11" :disabled="busy" data-testid="group-trash-cancel" @click="onOpenChange(false)">
          取消
        </Button>
        <Button
          type="button"
          variant="destructive"
          size="sm"
          class="h-auto min-h-8 whitespace-normal px-3 py-1.5 text-xs max-md:min-h-11"
          :disabled="!canSubmit"
          data-testid="group-trash-confirm"
          @click="submit"
        >
          <Loader2 v-if="busy" class="w-3.5 h-3.5 animate-spin" aria-hidden="true" />
          <span>{{ trashConfirmLabel(retentionDays) }}</span>
        </Button>
      </div>
    </DialogContent>
  </Dialog>
</template>
