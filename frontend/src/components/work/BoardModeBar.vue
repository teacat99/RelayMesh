<script setup lang="ts">
// 分支任务页的「任务板」开关（#379）：继承主会话任务板 / 独立任务板，两选一。
//
// 只有关系还生效的分支才画（主会话、普通会话、已结束的分支都没有）；高亮的是分支现在实际用的板（自动判定的结果也算），
// 点另一个选项会打开切换弹窗，先看预检、再确认，弹窗里处理独立板上的内容（并入 / 永久删除，后者还有第二道确认）。
// 现状由 GET …/board-mode 提供；任务页收到服务端事件（切换会广播整板刷新）后重新取一次，别处改了这里也会跟上。
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { branchesApi } from '../../api/branches'
import { useWorkItemStore } from '../../stores/workItems'
import { useLazyComponent } from '../../composables/useLazyComponent'
import {
  BOARD_MODE_OPTIONS,
  boardModeActiveOption,
  boardModeBarShown,
  boardModeLine,
  type BoardModeOptionId,
  type BoardModeView,
} from '../../lib/boardMode'

const props = defineProps<{ workflowId: string }>()

const store = useWorkItemStore()
const view = ref<BoardModeView | null>(null)
const dialogOpen = ref(false)
const target = ref<BoardModeOptionId>('own')
const { component: BoardModeWindow, ensure: ensureBoardModeWindow } = useLazyComponent(() => import('./BoardModeDialog.vue'), '任务板切换窗口')

let loadSeq = 0
let gone = false

async function load() {
  const mine = ++loadSeq
  const wf = props.workflowId
  if (!wf) {
    view.value = null
    return
  }
  try {
    const v = await branchesApi.boardMode(wf)
    if (!gone && mine === loadSeq) view.value = v
  } catch {
    // 旧服务端没有这个接口 / 读不出来：当作没有开关，不打扰页面
    if (!gone && mine === loadSeq) view.value = null
  }
}

watch(
  () => props.workflowId,
  () => {
    dialogOpen.value = false
    view.value = null
    void load()
  },
  { immediate: true },
)
// 服务端事件（任务 / 规划树 / 切换的整板刷新）之后重新取一次：别的页面或窗口改了模式，这里也跟上
watch(
  () => store.changeTick,
  () => void load(),
)
onBeforeUnmount(() => {
  gone = true
})

const shown = computed(() => boardModeBarShown(view.value))
const active = computed(() => boardModeActiveOption(view.value))
const line = computed(() => boardModeLine(view.value))

async function choose(id: BoardModeOptionId) {
  if (id === active.value) return
  target.value = id
  if (await ensureBoardModeWindow()) dialogOpen.value = true
}

/** 切换成功：重新取现状与任务清单（服务端也广播了整板刷新，这里不依赖实时流是否连着）。 */
function onApplied() {
  void load()
  void store.load(true)
}
</script>

<template>
  <div
    v-if="shown && view"
    class="mx-3 mt-3 rounded-xs border border-border/60 bg-muted/30 px-3 py-1.5 text-xs sm:mx-6"
    data-testid="work-board-mode"
    :data-mode="view.mode"
    :data-effective="view.effective"
  >
    <div class="flex flex-wrap items-center gap-x-3 gap-y-1.5">
      <span id="work-board-mode-label" class="shrink-0 font-medium text-foreground">任务板</span>
      <div role="radiogroup" aria-labelledby="work-board-mode-label" class="inline-flex max-w-full overflow-hidden rounded-sm border border-border/80">
        <button
          v-for="o in BOARD_MODE_OPTIONS"
          :key="o.id"
          type="button"
          role="radio"
          :aria-checked="active === o.id"
          :disabled="active === o.id"
          :title="active === o.id ? `现在用的是：${o.label}` : o.hint"
          class="cursor-pointer px-2.5 py-1 text-xs focus:outline-none focus-visible:ring-1 focus-visible:ring-primary/50 disabled:cursor-default max-md:min-h-11"
          :class="active === o.id ? 'bg-primary/10 font-bold text-foreground' : 'bg-background text-muted-foreground hover:text-foreground'"
          :data-testid="`work-board-mode-${o.id}`"
          @click="choose(o.id)"
        >{{ o.label }}</button>
      </div>
      <span
        v-if="view.mode === 'auto'"
        class="text-[11px] text-muted-foreground"
        title="现在是按会话目录和已有任务自动判定的；点选另一个选项就固定下来"
        data-testid="work-board-mode-auto"
      >自动判定</span>
    </div>
    <p v-if="line" class="mt-1 text-muted-foreground" data-testid="work-board-mode-line">{{ line }}</p>
  </div>

  <component
    :is="BoardModeWindow"
    v-if="BoardModeWindow && view"
    v-model:open="dialogOpen"
    :workflow-id="workflowId"
    :target="target"
    :parent-title="view.parent_title"
    @applied="onApplied"
  />
</template>
