<script setup lang="ts">
// 放下任务（#424）：把任务置「搁置」或「废弃」前要补的一句话。
//   搁置 = 先放下、但有回来的路：写明怎么回来（恢复条件；任务上已有前置 / 不早于时可以不写）；
//   废弃 = 决定不做了：写一句为什么（结论）；之后不计入完成度、默认折叠，随时可以重新打开。
// 规则与服务端一致（lib/workItems.ts 的 checkPark），服务端是真源；写不出回来的路，就选「不做了」。
import { computed, nextTick, ref, watch } from 'vue'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '../ui/dialog'
import Button from '../ui/button/Button.vue'
import { WORK_LIMITS, checkPark, hasResumePath, lengthHint, workRef, type ParkInput, type ParkState, type WorkItem } from '../../lib/workItems'

const props = defineProps<{
  open: boolean
  item: Pick<WorkItem, 'seq' | 'title' | 'state' | 'resume_when' | 'blocked_by' | 'not_before' | 'conclusion'> | null
  /** 打开时先选哪一种；缺省 = 搁置。 */
  initial?: ParkState
  /** 正在提交。 */
  busy?: boolean
  /** 服务端的拒绝原因（有就显示在按钮上方）。 */
  error?: string
}>()
const emit = defineEmits<{
  (e: 'update:open', v: boolean): void
  (e: 'confirm', input: ParkInput): void
}>()

const mode = ref<ParkState>('shelved')
const resumeWhen = ref('')
const conclusion = ref('')
const resumeInput = ref<HTMLInputElement | null>(null)
const conclusionInput = ref<HTMLTextAreaElement | null>(null)

const input = computed<ParkInput>(() => ({ state: mode.value, resumeWhen: resumeWhen.value, conclusion: conclusion.value }))
const problem = computed(() => (props.item ? checkPark(props.item, input.value) : ''))
const resumeCount = computed(() => lengthHint(resumeWhen.value, WORK_LIMITS.resumeWhen))
const conclusionCount = computed(() => lengthHint(conclusion.value, WORK_LIMITS.conclusion))
/** 任务上已经有回来的路（前置 / 不早于 / 已写的恢复条件）：这时恢复条件可以不写。 */
const alreadyHasPath = computed(() => (props.item ? hasResumePath(props.item) : false))

watch(
  () => props.open,
  async open => {
    if (!open) return
    mode.value = props.initial ?? 'shelved'
    resumeWhen.value = props.item?.resume_when ?? ''
    conclusion.value = props.item?.state === 'abandoned' ? (props.item?.conclusion ?? '') : ''
    await nextTick()
    ;(mode.value === 'shelved' ? resumeInput.value : conclusionInput.value)?.focus()
  }
)

async function pick(next: ParkState) {
  if (mode.value === next) return
  mode.value = next
  await nextTick()
  ;(next === 'shelved' ? resumeInput.value : conclusionInput.value)?.focus()
}

function submit() {
  if (problem.value || props.busy) return
  emit('confirm', input.value)
}

const fieldClass =
  'w-full rounded-xs border border-border/80 bg-background px-2 text-xs text-foreground placeholder:text-muted-foreground focus:border-primary focus:outline-none focus:ring-1 focus:ring-primary/30 disabled:opacity-60'
const segBase = 'flex-1 cursor-pointer rounded-xs border px-2 py-1.5 text-left text-[11px] transition-colors disabled:opacity-60'
</script>

<template>
  <Dialog :open="open" @update:open="(v: boolean) => emit('update:open', v)">
    <DialogContent class="max-w-md gap-3 p-5" data-testid="work-park-dialog">
      <DialogHeader class="space-y-1">
        <DialogTitle class="text-sm font-semibold">放下 {{ item ? workRef(item) : '' }}</DialogTitle>
        <DialogDescription class="truncate text-xs text-muted-foreground" :title="item?.title">{{ item?.title }}</DialogDescription>
      </DialogHeader>

      <form class="space-y-3" @submit.prevent="submit">
        <div class="flex gap-2" role="group" aria-label="怎么放下它">
          <button
            type="button"
            :disabled="busy"
            :aria-pressed="mode === 'shelved'"
            data-testid="work-park-mode-shelved"
            :class="[segBase, mode === 'shelved' ? 'border-primary/50 bg-primary/10 text-foreground' : 'border-border/70 text-muted-foreground hover:bg-muted']"
            @click="pick('shelved')"
          >
            <span class="block font-medium">先搁置</span>
            <span class="block text-[10px] opacity-80">有回来的路，条件到了会提醒</span>
          </button>
          <button
            type="button"
            :disabled="busy"
            :aria-pressed="mode === 'abandoned'"
            data-testid="work-park-mode-abandoned"
            :class="[segBase, mode === 'abandoned' ? 'border-primary/50 bg-primary/10 text-foreground' : 'border-border/70 text-muted-foreground hover:bg-muted']"
            @click="pick('abandoned')"
          >
            <span class="block font-medium">不做了（废弃）</span>
            <span class="block text-[10px] opacity-80">不计入完成度，默认折叠</span>
          </button>
        </div>

        <label v-if="mode === 'shelved'" class="block space-y-1">
          <span class="flex items-center justify-between text-[11px] font-medium text-foreground">
            <span>怎么回来（恢复条件）</span>
            <span class="font-mono font-normal" :class="resumeCount.over ? 'text-destructive' : 'text-muted-foreground'">{{ resumeCount.count }}/{{ WORK_LIMITS.resumeWhen }}</span>
          </span>
          <input
            ref="resumeInput"
            v-model="resumeWhen"
            type="text"
            :disabled="busy"
            :placeholder="alreadyHasPath ? '已有前置 / 不早于，可以不写' : '例如：v2.3.0 发布之后 / 有 Mac 环境'"
            data-testid="work-park-resume"
            :class="[fieldClass, 'h-8']"
          />
          <span class="block text-[11px] leading-relaxed text-muted-foreground">
            写一句话说明什么时候、满足什么条件该把它拿回来。也可以改在任务的「计划」里设前置 / 不早于。写不出回来的路，就选「不做了」。
          </span>
        </label>

        <label v-else class="block space-y-1">
          <span class="flex items-center justify-between text-[11px] font-medium text-foreground">
            <span>为什么不做了（结论）</span>
            <span class="font-mono font-normal" :class="conclusionCount.over ? 'text-destructive' : 'text-muted-foreground'">{{ conclusionCount.count }}/{{ WORK_LIMITS.conclusion }}</span>
          </span>
          <textarea
            ref="conclusionInput"
            v-model="conclusion"
            rows="3"
            :disabled="busy"
            placeholder="一两句：以后看到它的人要能明白为什么不做"
            data-testid="work-park-conclusion"
            :class="[fieldClass, 'resize-y py-1.5 leading-relaxed']"
          />
          <span class="block text-[11px] leading-relaxed text-muted-foreground">
            废弃之后它不再进「未结束」数和完成度，也不会再被提醒；把它当前置的任务会被标出来，要改前置或一并废弃。想重新做时，把它改回待办即可。
          </span>
        </label>

        <p v-if="problem" class="text-[11px] text-muted-foreground" data-testid="work-park-hint">{{ problem }}</p>
        <p
          v-if="error"
          class="rounded-xs border border-destructive/30 bg-destructive/5 px-2 py-1.5 text-[11px] text-destructive"
          role="alert"
          data-testid="work-park-error"
        >{{ error }}</p>

        <DialogFooter class="gap-2 pt-1 sm:gap-2">
          <Button type="button" variant="ghost" size="sm" class="h-8 text-xs" :disabled="busy" @click="emit('update:open', false)">取消</Button>
          <Button type="submit" size="sm" class="h-8 text-xs" :disabled="!!problem || busy" data-testid="work-park-confirm">
            {{ busy ? '提交中…' : mode === 'shelved' ? '确认搁置' : '确认废弃' }}
          </Button>
        </DialogFooter>
      </form>
    </DialogContent>
  </Dialog>
</template>
