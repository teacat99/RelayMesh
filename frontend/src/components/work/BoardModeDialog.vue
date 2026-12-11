<script setup lang="ts">
// 分支任务板模式的切换弹窗（#379）：先取预检（服务端只读计算），把「会发生什么」讲清楚，再由用户确认。
//
// 三种路径：
//   ① 切到「独立」：不搬任何数据，只说明退回与留下的任务，一步确认；
//   ② 切到「继承」且独立板上没有内容：一步确认；
//   ③ 切到「继承」且独立板上有内容：必须二选一——并入主会话的板（任务重新编号）或永久删除；
//      选删除时不直接执行，要再走一步「第二道确认」（红色警告 + 数量），确认后请求才带 confirm=delete。
// 请求带着预检时看到的数量，服务端复查；弹窗期间内容变了（409）就重新取预检、退回选择步骤，让人重新看一眼。
// 整个切换在服务端的一个事务里，失败什么都不变；规则与取舍见 internal/store/board_mode.go。
import { computed, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { AlertTriangle, GitMerge, Trash2 } from 'lucide-vue-next'
import Dialog from '../ui/dialog/Dialog.vue'
import DialogContent from '../ui/dialog/DialogContent.vue'
import DialogDescription from '../ui/dialog/DialogDescription.vue'
import DialogTitle from '../ui/dialog/DialogTitle.vue'
import Button from '../ui/button/Button.vue'
import { branchesApi } from '../../api/branches'
import { workErrorMessage } from '../../api/workItems'
import {
  BOARD_MODE_DELETE_NOTE,
  BOARD_MODE_MERGE_NOTE,
  boardModeContentSummary,
  boardModeDialogTitle,
  boardModePlanLines,
  boardModeResultText,
  boardModeSubmitBlock,
  buildBoardModeRequest,
  type BoardContentChoice,
  type BoardModeOptionId,
  type BoardModePlan,
  type BoardModeResult,
} from '../../lib/boardMode'
import { WORK_STATE_META, type WorkState } from '../../lib/workItems'

const props = defineProps<{
  open: boolean
  /** 分支自己的工作流编号。 */
  workflowId: string
  /** 要切到哪个模式。 */
  target: BoardModeOptionId
  parentTitle?: string
}>()
const emit = defineEmits<{
  (e: 'update:open', val: boolean): void
  /** 切换成功（含「其实已经是这个模式」）：调用方据此重新取现状与任务清单。 */
  (e: 'applied', result: BoardModeResult): void
}>()

const plan = ref<BoardModePlan | null>(null)
const choice = ref<BoardContentChoice | ''>('')
/** choose = 看预检并选择；confirm-delete = 选了永久删除之后的第二道确认。 */
const step = ref<'choose' | 'confirm-delete'>('choose')
const loading = ref(false)
const busy = ref(false)
const error = ref('')
let loadSeq = 0

/** 样例任务的状态：认得的用任务页同一套名字，不认得的原样显示。 */
function stateLabel(state: string): string {
  return WORK_STATE_META[state as WorkState]?.label ?? state
}

const title = computed(() => boardModeDialogTitle(props.target))
const lines = computed(() => (plan.value ? boardModePlanLines(plan.value) : []))
const hasChoices = computed(() => (plan.value?.choices.length ?? 0) > 0)
const summary = computed(() => (plan.value ? boardModeContentSummary(plan.value) : ''))
const block = computed(() => boardModeSubmitBlock(plan.value, choice.value))
/** 阻止提交的原因里，「请选择」只是还没点，不当作错误展示；其余（切不了 / 合并放不下）要写出来。 */
const blockShown = computed(() => (plan.value?.blocked ? plan.value.blocked : ''))
const canSubmit = computed(() => !block.value && !busy.value && !loading.value)
const primaryLabel = computed(() => {
  if (busy.value) return '切换中…'
  if (step.value === 'confirm-delete') return `永久删除 ${plan.value?.items ?? 0} 个任务并切换`
  if (hasChoices.value) return choice.value === 'delete' ? '下一步：确认删除' : choice.value === 'merge' ? '并入并切换' : '请先选择'
  return props.target === 'own' ? '改用独立任务板' : '改为继承主会话任务板'
})

async function loadPlan(keepError = false) {
  const mine = ++loadSeq
  loading.value = true
  if (!keepError) error.value = ''
  try {
    const p = await branchesApi.previewBoardMode(props.workflowId, props.target)
    if (mine !== loadSeq) return
    plan.value = p
    step.value = 'choose'
    // 默认选并入（不破坏数据）；放不下就不替人选。删除永远要人自己点。
    choice.value = p.choices.includes('merge') && !p.merge_blocked ? 'merge' : ''
  } catch (e) {
    if (mine !== loadSeq) return
    plan.value = null
    error.value = workErrorMessage(e, '取预检失败，请稍后重试')
  } finally {
    if (mine === loadSeq) loading.value = false
  }
}

// immediate：本组件是懒加载的，第一次是「加载完成、同一帧里就置为打开」，挂载时 open 已经是 true，普通 watch 不会触发
watch(
  () => props.open,
  isOpen => {
    if (!isOpen) {
      loadSeq++ // 作废还在路上的预检
      return
    }
    plan.value = null
    choice.value = ''
    step.value = 'choose'
    busy.value = false
    void loadPlan()
  },
  { immediate: true },
)

function close() {
  emit('update:open', false)
}

function pick(c: BoardContentChoice) {
  if (busy.value) return
  if (c === 'merge' && plan.value?.merge_blocked) return
  choice.value = c
}

async function submit() {
  const p = plan.value
  if (!p || !canSubmit.value) return
  // 选了永久删除：第一次点只是进入第二道确认，不发请求
  if (choice.value === 'delete' && step.value === 'choose') {
    step.value = 'confirm-delete'
    return
  }
  busy.value = true
  error.value = ''
  try {
    const { result } = await branchesApi.setBoardMode(props.workflowId, buildBoardModeRequest(p, choice.value, step.value === 'confirm-delete'))
    toast.success(boardModeResultText(result, p.target))
    emit('applied', result)
    close()
  } catch (e: any) {
    error.value = workErrorMessage(e, '切换失败，请稍后重试')
    // 409：弹窗期间独立板上的内容变了——重新预检，退回选择步骤，让人重新看一眼数量再确认（错误说明保留在弹窗里）
    if (e?.response?.status === 409) await loadPlan(true)
    else if (step.value === 'confirm-delete') step.value = 'choose'
  } finally {
    busy.value = false
  }
}

function onOpenChange(next: boolean) {
  if (!next && busy.value) return // 提交中不让关，免得看不到结果
  emit('update:open', next)
}

const optionClass = (on: boolean, disabled: boolean) =>
  [
    'flex w-full items-start gap-2 rounded-sm border px-2.5 py-2 text-left text-[11px] leading-relaxed focus:outline-none focus-visible:ring-1 focus-visible:ring-primary/50 max-md:min-h-11',
    disabled
      ? 'cursor-not-allowed border-border/50 bg-muted/20 text-muted-foreground/70'
      : on
        ? 'cursor-pointer border-primary bg-primary/10 text-foreground'
        : 'cursor-pointer border-border/80 bg-background text-muted-foreground hover:text-foreground',
  ].join(' ')
</script>

<template>
  <Dialog :open="open" @update:open="onOpenChange">
    <DialogContent
      class="sm:max-w-lg p-4 bg-card border border-border rounded-md shadow-modal font-mono max-h-[92vh] overflow-y-auto"
      data-testid="board-mode-dialog"
      :data-target="target"
      :data-step="step"
    >
      <DialogTitle class="flex items-center gap-2 text-sm font-bold text-foreground">
        <component :is="step === 'confirm-delete' ? AlertTriangle : GitMerge" class="w-4 h-4 shrink-0" :class="step === 'confirm-delete' ? 'text-destructive' : 'text-primary'" />
        <span data-testid="board-mode-title">{{ step === 'confirm-delete' ? '确认永久删除' : title }}</span>
      </DialogTitle>
      <DialogDescription class="text-[11px] text-muted-foreground leading-relaxed">
        <template v-if="step === 'confirm-delete'">这一步确认后立刻执行，无法撤销。</template>
        <template v-else>分支「{{ workflowId }}」的任务板；主会话是「{{ parentTitle || plan?.parent || '主会话' }}」。先看看会发生什么，再确认。</template>
      </DialogDescription>

      <div class="space-y-3">
        <p v-if="loading && !plan" class="text-[11px] text-muted-foreground" role="status" data-testid="board-mode-loading">正在检查会发生什么…</p>

        <!-- 预检本身失败（没取到），只能关掉重来 -->
        <p v-if="!loading && !plan && error" class="text-[11px] text-destructive leading-normal" role="alert" data-testid="board-mode-error">{{ error }}</p>

        <template v-if="plan">
          <!-- 切不了：写明原因，没有确认按钮 -->
          <div
            v-if="blockShown"
            class="rounded-sm border border-amber-500/50 bg-amber-500/5 px-2.5 py-2 text-[11px] leading-relaxed text-amber-700 dark:text-amber-400"
            role="status"
            data-testid="board-mode-blocked"
          >
            现在不能切换：{{ blockShown }}
          </div>

          <!-- 已经是这个模式（弹窗开着时别处改过） -->
          <p v-else-if="plan.same" class="text-[11px] text-muted-foreground leading-relaxed" role="status" data-testid="board-mode-same">
            这个分支已经是这个模式了，不需要切换。
          </p>

          <!-- 第二道确认：永久删除 -->
          <div v-else-if="step === 'confirm-delete'" class="space-y-2" data-testid="board-mode-confirm-delete">
            <div class="rounded-sm border border-destructive/40 bg-destructive/5 px-2.5 py-2 text-[11px] leading-relaxed text-destructive" role="alert">
              <p class="font-bold">将永久删除分支独立任务板上的 {{ summary }}。</p>
              <p class="mt-1">{{ BOARD_MODE_DELETE_NOTE }}</p>
            </div>
            <ul v-if="plan.samples.length" class="space-y-0.5 text-[11px] text-muted-foreground" data-testid="board-mode-samples">
              <li v-for="s in plan.samples" :key="s.seq" class="flex gap-1.5">
                <span class="shrink-0 tabular-nums">#{{ s.seq }}</span>
                <span class="min-w-0 truncate">{{ s.title }}</span>
                <span class="shrink-0 opacity-70">{{ stateLabel(s.state) }}</span>
              </li>
              <li v-if="plan.items > plan.samples.length" class="opacity-70">…另有 {{ plan.items - plan.samples.length }} 个任务</li>
            </ul>
          </div>

          <!-- 选择 / 事实 -->
          <template v-else>
            <ul class="space-y-1 text-[11px] leading-relaxed text-foreground" data-testid="board-mode-lines">
              <li v-for="l in lines" :key="l" class="break-words">{{ l }}</li>
            </ul>

            <div v-if="hasChoices" class="space-y-1.5" data-testid="board-mode-content">
              <p class="rounded-sm border border-border/60 bg-muted/30 px-2.5 py-1.5 text-[11px] leading-relaxed text-foreground">
                这个分支的独立任务板上现在有 <b data-testid="board-mode-summary">{{ summary }}</b>。切换后它不再有自己的任务板，这些内容要怎么处理？
              </p>
              <ul v-if="plan.samples.length" class="space-y-0.5 px-1 text-[11px] text-muted-foreground" data-testid="board-mode-samples">
                <li v-for="s in plan.samples" :key="s.seq" class="flex gap-1.5">
                  <span class="shrink-0 tabular-nums">#{{ s.seq }}</span>
                  <span class="min-w-0 truncate">{{ s.title }}</span>
                  <span class="shrink-0 opacity-70">{{ stateLabel(s.state) }}</span>
                </li>
                <li v-if="plan.items > plan.samples.length" class="opacity-70">…另有 {{ plan.items - plan.samples.length }} 个任务</li>
              </ul>

              <div role="radiogroup" aria-label="怎么处理独立任务板上的内容" class="space-y-1.5">
                <button
                  type="button"
                  role="radio"
                  :aria-checked="choice === 'merge'"
                  :aria-disabled="!!plan.merge_blocked"
                  :class="optionClass(choice === 'merge', !!plan.merge_blocked)"
                  data-testid="board-mode-choice-merge"
                  :disabled="busy"
                  @click="pick('merge')"
                >
                  <GitMerge class="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
                  <span class="min-w-0">
                    <span class="block font-bold">并入主会话的任务板</span>
                    <span class="block">{{ plan.merge_blocked ? `不能并入：${plan.merge_blocked}。` : BOARD_MODE_MERGE_NOTE }}</span>
                  </span>
                </button>
                <button
                  type="button"
                  role="radio"
                  :aria-checked="choice === 'delete'"
                  :class="optionClass(choice === 'delete', false)"
                  data-testid="board-mode-choice-delete"
                  :disabled="busy"
                  @click="pick('delete')"
                >
                  <Trash2 class="mt-0.5 size-3.5 shrink-0 text-destructive" aria-hidden="true" />
                  <span class="min-w-0">
                    <span class="block font-bold text-destructive">永久删除这些内容</span>
                    <span class="block">{{ BOARD_MODE_DELETE_NOTE }}选这一项后还会再让你确认一次。</span>
                  </span>
                </button>
              </div>
            </div>
          </template>
        </template>

        <!-- 提交 / 重新预检的错误（弹窗里保留，不用 toast 一闪而过） -->
        <p v-if="plan && error" class="text-[11px] text-destructive leading-normal" role="alert" data-testid="board-mode-error">{{ error }}</p>

        <div class="flex flex-wrap items-center justify-end gap-2 border-t border-border/50 pt-2">
          <Button
            v-if="step === 'confirm-delete'"
            type="button"
            variant="ghost"
            size="sm"
            class="text-xs max-md:min-h-11"
            :disabled="busy"
            data-testid="board-mode-back"
            @click="step = 'choose'"
          >返回</Button>
          <Button type="button" variant="ghost" size="sm" class="text-xs max-md:min-h-11" :disabled="busy" data-testid="board-mode-cancel" @click="close">
            {{ blockShown || plan?.same || (!plan && !loading) ? '关闭' : '取消' }}
          </Button>
          <Button
            v-if="plan && !blockShown && !plan.same"
            type="button"
            size="sm"
            :variant="step === 'confirm-delete' ? 'destructive' : 'default'"
            class="text-xs px-3 max-md:min-h-11"
            data-testid="board-mode-submit"
            :disabled="!canSubmit"
            :title="block && !busy ? block : undefined"
            @click="submit"
          >{{ primaryLabel }}</Button>
        </div>
      </div>
    </DialogContent>
  </Dialog>
</template>
