<script setup lang="ts">
// 任务详情里的「计划」（#330 R2）：截止 / 不早于 / 前置。
// 和「内容」一样自己保存、不绑在页脚的「保存」上——它们是规划信息，不是进展：只改它们服务端不动「最近进展」时间、不占时间线。
// 平时是只读的几行字加徽标（已逾期 / 临近 / 被阻塞 / 待到点 / 可开工），要改时才展开成输入框。
import { computed, ref, watch } from 'vue'
import { Pencil } from 'lucide-vue-next'
import { toast } from 'vue-sonner'
import Button from '../ui/button/Button.vue'
import LinkedText from './LinkedText.vue'
import WorkScheduleBadges from './WorkScheduleBadges.vue'
import WorkScheduleFields from './WorkScheduleFields.vue'
import { useWorkItemStore } from '../../stores/workItems'
import { workErrorMessage } from '../../api/workItems'
import { useCoarseNow } from '../../composables/useCoarseNow'
import type { WorkItem } from '../../lib/workItems'
import { blockerStates, checkSchedule, formatScheduleTime, hasSchedule, scheduleBadges, scheduleDraftOf } from '../../lib/workSchedule'

const props = defineProps<{ item: WorkItem }>()

const store = useWorkItemStore()
const clock = useCoarseNow()

const editing = ref(false)
const saving = ref(false)
const errorText = ref('')
const draft = ref(scheduleDraftOf(props.item))

const check = computed(() => checkSchedule(draft.value, props.item, props.item.seq))
const badges = computed(() => scheduleBadges(props.item, clock.value))
const blockers = computed(() => blockerStates(props.item))
const canSave = computed(() => !saving.value && !check.value.error && check.value.changed)

// 换看了别的任务：收起编辑框，没保存的草稿不带过去。
watch(
  () => props.item.id,
  () => {
    editing.value = false
    errorText.value = ''
    draft.value = scheduleDraftOf(props.item)
  }
)

function startEdit() {
  draft.value = scheduleDraftOf(props.item)
  errorText.value = ''
  editing.value = true
}

function cancelEdit() {
  editing.value = false
  errorText.value = ''
}

async function save() {
  const d = props.item
  if (!canSave.value) return
  saving.value = true
  errorText.value = ''
  try {
    await store.patch(d.id, check.value.patch)
    if (props.item.id === d.id) editing.value = false
  } catch (err) {
    // 保存在路上用户换看了别的任务：错误不往现在这一个的编辑框里写
    if (props.item.id === d.id) errorText.value = workErrorMessage(err)
    else toast.error(`「${d.title}」的计划没有保存：${workErrorMessage(err)}`)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section class="space-y-1.5" data-testid="work-detail-schedule">
    <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
      <h4 class="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">计划</h4>
      <WorkScheduleBadges :badges="badges" />
      <button
        v-if="!editing"
        type="button"
        class="ml-auto inline-flex shrink-0 cursor-pointer items-center gap-1 rounded-xs border border-border/70 px-2 py-0.5 text-[11px] text-foreground hover:bg-muted"
        data-testid="work-detail-schedule-edit"
        @click="startEdit"
      >
        <Pencil class="size-3" />{{ hasSchedule(item) ? '修改' : '设置' }}
      </button>
    </div>

    <div v-if="editing" class="space-y-2 rounded-md border border-border/60 bg-muted/20 p-3">
      <WorkScheduleFields v-model="draft" testid="work-detail-schedule-fields" :disabled="saving" :show-resume="item.state === 'shelved'" />
      <p v-if="check.error" class="text-[11px] text-destructive" data-testid="work-detail-schedule-check">{{ check.error }}</p>
      <p
        v-if="errorText"
        class="rounded-xs border border-destructive/30 bg-destructive/5 px-2 py-1.5 text-[11px] text-destructive"
        role="alert"
        data-testid="work-detail-schedule-error"
      >{{ errorText }}</p>
      <div class="flex justify-end gap-2">
        <Button variant="ghost" size="sm" class="h-7 text-xs" data-testid="work-detail-schedule-cancel" @click="cancelEdit">取消</Button>
        <Button size="sm" class="h-7 text-xs" :disabled="!canSave" data-testid="work-detail-schedule-save" @click="save">
          {{ saving ? '保存中…' : '保存' }}
        </Button>
      </div>
    </div>

    <dl
      v-else-if="hasSchedule(item)"
      class="grid grid-cols-[auto_1fr] items-baseline gap-x-3 gap-y-1 rounded-md border border-border/60 bg-muted/20 px-3 py-2 text-xs"
      data-testid="work-detail-schedule-view"
    >
      <template v-if="item.due_at">
        <dt class="text-muted-foreground">截止</dt>
        <dd class="tabular-nums text-foreground" :title="item.due_at" data-testid="work-detail-schedule-due">{{ formatScheduleTime(item.due_at, clock) }}</dd>
      </template>
      <template v-if="item.not_before">
        <dt class="text-muted-foreground">不早于</dt>
        <dd class="tabular-nums text-foreground" :title="item.not_before" data-testid="work-detail-schedule-not-before">{{ formatScheduleTime(item.not_before, clock) }}</dd>
      </template>
      <template v-if="item.state === 'shelved' && item.resume_when">
        <dt class="text-muted-foreground">怎么回来</dt>
        <dd class="text-foreground" data-testid="work-detail-schedule-resume">{{ item.resume_when }}</dd>
      </template>
      <template v-if="blockers.length">
        <dt class="text-muted-foreground">前置</dt>
        <dd class="flex flex-wrap items-center gap-x-3 gap-y-0.5" data-testid="work-detail-schedule-blockers">
          <span v-for="b in blockers" :key="b.ref" class="inline-flex items-center gap-1" :data-ref="b.ref" :data-unmet="b.unmet ? 'true' : 'false'">
            <LinkedText :text="b.ref" :workflow-id="item.workflow_id" class="font-mono" />
            <span
              class="text-[10px]"
              :class="b.abandoned ? 'text-rose-600 dark:text-rose-300' : b.unmet ? 'text-violet-600 dark:text-violet-300' : 'text-emerald-600 dark:text-emerald-300'"
            >{{ b.abandoned ? '已废弃（需改前置）' : b.unmet ? '未满足' : '已满足' }}</span>
          </span>
        </dd>
      </template>
    </dl>

    <p v-else class="text-xs text-muted-foreground" data-testid="work-detail-schedule-empty">没有设置截止、不早于或前置{{ item.state === 'shelved' ? '，也没有写恢复条件' : '' }}。</p>
  </section>
</template>
