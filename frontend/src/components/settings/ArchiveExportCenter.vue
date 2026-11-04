<script setup lang="ts">
// 设置 → 备份与导出里的「项目归档导出」导出中心（#306）。
// 用户的话是「相关导出功能应该放在设置里，完善设置的备份导出功能」：设置里原来只有「导出配置 JSON」，整个项目的导出
// （含各分支会话、群聊、任务、汇报、文档）在「项目页 → 管理 → 设置 → 导出归档」里，不好找。现在在设置里就能：
//   1. 选项目、点一下导出（与项目页共用同一套下载流程）；
//   2. 看最近的导出记录（含包里各类记录的条数，清理旧会话之前拿来核对）；
//   3. 看哪些令牌带着「项目归档导出」权限、现在能不能用（脚本 / 智能体自动备份用）。
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { Archive, ArrowRight, Download, History, KeyRound, Loader2, RefreshCw } from 'lucide-vue-next'
import { projectsApi, type AuditEvent } from '@/api/projects'
import { useArchiveExport } from '@/composables/useArchiveExport'
import { useCredentialsStore } from '@/stores/credentials'
import { useProjectStore } from '@/stores/projects'
import { useSettingsUiStore } from '@/stores/settingsUi'
import {
  ARCHIVE_LAST_PROJECT_KEY,
  backupCredentialRows,
  exportHistoryRows,
  parseLastProject,
  pickDefaultProject,
  type ExportHistoryRow,
} from '@/lib/archiveExport'
import {
  ARCHIVE_CONTENT_TEXT,
  ARCHIVE_MCP_AUDIENCE_TEXT,
  ARCHIVE_RECONNECT_TEXT,
  archiveEntryRows,
  archiveExportLocation,
} from '@/lib/exportEntry'
import { archiveProgressText } from '@/lib/projectArchive'

const router = useRouter()
const projects = useProjectStore()
const credStore = useCredentialsStore()
const settingsUi = useSettingsUiStore()
const { exporting, exportedBytes, lastDone, run } = useArchiveExport()

const rows = computed(() => archiveEntryRows(projects.list))
const selectedId = ref<number | null>(null)

function readLast(): number | null {
  try {
    return parseLastProject(window.localStorage.getItem(ARCHIVE_LAST_PROJECT_KEY))
  } catch {
    return null
  }
}
function rememberLast(id: number) {
  try {
    window.localStorage.setItem(ARCHIVE_LAST_PROJECT_KEY, String(id))
  } catch {
    // 隐私模式等写不进去：只是下次不记得上次选的项目，不影响导出
  }
}

// 项目列表到了（或变了）：当前选择还有效就保留，否则取上次导出的项目、再不行取第一个
watch(
  rows,
  list => {
    if (selectedId.value && list.some(r => r.id === selectedId.value)) return
    selectedId.value = pickDefaultProject(list, readLast())
  },
  { immediate: true },
)

function projectName(id: number | undefined): string {
  if (!id) return '—'
  return projects.list.find(p => p.id === id)?.name?.trim() || `项目 ${id}`
}

// ---- 最近的导出记录（项目审计里的 project.export） ----
// 记录与项目列表是两路并发的请求：先到的是记录时，项目名还读不到。所以这里存原始记录，行由 computed 派生——项目列表一到，名字就跟着补上
// （早先在取到记录的那一刻就把名字算死，会一直显示成「项目 N」）。
const historyItems = ref<AuditEvent[]>([])
const history = computed<ExportHistoryRow[]>(() => exportHistoryRows(historyItems.value, projectName))
const historyState = ref<'idle' | 'loading' | 'error'>('idle')
let reloadTimer: ReturnType<typeof setTimeout> | null = null

async function loadHistory() {
  historyState.value = 'loading'
  try {
    const { items } = await projectsApi.audit({ action: 'project.export', limit: 50 })
    historyItems.value = items
    historyState.value = 'idle'
  } catch {
    historyState.value = 'error'
  }
}

async function exportNow() {
  const id = selectedId.value
  if (!id || exporting.value) return
  rememberLast(id)
  if (await run(id)) {
    // 审计在服务端发完最后一个字节之后才写，立刻去取可能还没有这一条：隔一会儿再取
    if (reloadTimer) clearTimeout(reloadTimer)
    reloadTimer = setTimeout(() => {
      reloadTimer = null
      void loadHistory()
    }, 1200)
  }
}

// ---- 带归档权限的令牌 ----
const credRows = computed(() => backupCredentialRows(credStore.credentials, id => projectName(id)))

onMounted(() => {
  if (!projects.loaded && !projects.loading) void projects.loadList()
  if (credStore.credentials.length === 0 && !credStore.isLoading) void credStore.fetchCredentials()
  void loadHistory()
})
onBeforeUnmount(() => {
  if (reloadTimer) clearTimeout(reloadTimer)
})

const doneText = computed(() => {
  const d = lastDone.value
  return d ? `刚导出：${d.filename}（${archiveProgressText(d.bytes)}）` : ''
})

function openInProject() {
  if (selectedId.value) void router.push(archiveExportLocation(selectedId.value))
}
function goCredential(id: number) {
  settingsUi.focusCredential(id)
}
function goCredentials() {
  settingsUi.select('security')
}
</script>

<template>
  <div class="space-y-3 rounded-xs border border-border/70 bg-card/60 p-3.5" data-testid="settings-archive-center">
    <!-- 1. 导出 -->
    <div class="space-y-2">
      <div class="space-y-1">
        <div class="flex items-center gap-1.5 font-mono text-xs font-semibold text-foreground">
          <Archive class="h-3.5 w-3.5 text-primary" />
          <span>导出项目归档（整个项目，含各分支会话）</span>
        </div>
        <p class="text-[10px] leading-relaxed text-muted-foreground">
          想给某个项目留一份底稿（比如清理旧群聊、旧会话之前）：选项目、点「导出归档」，浏览器会下载一个压缩包。
          里面有：{{ ARCHIVE_CONTENT_TEXT }}
        </p>
      </div>

      <div v-if="projects.loading && rows.length === 0" class="text-[11px] text-muted-foreground" data-testid="settings-archive-loading">项目列表加载中……</div>
      <div v-else-if="rows.length === 0" class="text-[11px] text-muted-foreground" data-testid="settings-archive-empty">
        还没有项目：归档以项目为单位，请先在「项目」页创建项目，并把会话所在的目录归入它。
      </div>
      <template v-else>
        <div class="flex flex-wrap items-center gap-2">
          <select
            v-model.number="selectedId"
            :disabled="exporting"
            aria-label="要导出的项目"
            class="h-8 min-w-0 max-w-full flex-1 cursor-pointer rounded-xs border border-border/80 bg-background px-2.5 font-mono text-xs text-foreground focus:border-primary focus:outline-none disabled:opacity-60 sm:max-w-xs"
            data-testid="settings-archive-project"
          >
            <option v-for="p in rows" :key="p.id" :value="p.id">{{ p.name }}</option>
          </select>
          <button
            type="button"
            :disabled="exporting || !selectedId"
            class="inline-flex h-8 shrink-0 cursor-pointer items-center gap-1.5 rounded-xs border border-primary/40 bg-primary/10 px-3 font-mono text-[11px] font-bold text-primary transition-colors hover:bg-primary hover:text-primary-foreground disabled:cursor-not-allowed disabled:opacity-60"
            data-testid="settings-archive-run"
            @click="exportNow"
          >
            <Loader2 v-if="exporting" class="h-3.5 w-3.5 animate-spin" />
            <Download v-else class="h-3.5 w-3.5" />
            <span>{{ exporting ? `导出中，已收到 ${archiveProgressText(exportedBytes)}…` : '导出归档' }}</span>
          </button>
          <button
            type="button"
            :disabled="!selectedId"
            class="inline-flex h-8 shrink-0 cursor-pointer items-center gap-1 rounded-xs px-1.5 font-mono text-[10px] text-muted-foreground transition-colors hover:text-foreground disabled:opacity-50"
            data-testid="settings-archive-open-project"
            @click="openInProject"
          >
            <span>在项目页打开</span>
            <ArrowRight class="h-3 w-3" />
          </button>
        </div>
        <p v-if="doneText" class="font-mono text-[10px] text-emerald-600 dark:text-emerald-400" data-testid="settings-archive-done">{{ doneText }}</p>
        <p class="text-[10px] leading-relaxed text-muted-foreground">
          服务端边打包边发送，大项目可能要几十秒到几分钟；同一时刻只允许一个导出，别的导出在跑时会提示稍后再试。
        </p>
      </template>
    </div>

    <!-- 2. 最近的导出记录 -->
    <div class="space-y-1.5 border-t border-border/50 pt-2.5" data-testid="settings-archive-history">
      <div class="flex items-center gap-1.5 font-mono text-[11px] font-semibold text-foreground">
        <History class="h-3 w-3 text-primary" />
        <span>最近的导出记录</span>
        <button
          type="button"
          :disabled="historyState === 'loading'"
          class="ml-auto inline-flex h-6 w-6 cursor-pointer items-center justify-center rounded-xs text-muted-foreground transition-colors hover:text-foreground disabled:opacity-50"
          aria-label="刷新导出记录"
          data-testid="settings-archive-history-refresh"
          @click="loadHistory"
        >
          <RefreshCw class="h-3 w-3" :class="historyState === 'loading' ? 'animate-spin' : ''" />
        </button>
      </div>
      <p v-if="historyState === 'error'" class="text-[10px] text-destructive" data-testid="settings-archive-history-error">导出记录读取失败，请点右上角刷新再试。</p>
      <p v-else-if="history.length === 0 && historyState !== 'loading'" class="text-[10px] text-muted-foreground" data-testid="settings-archive-history-empty">
        还没有导出记录。网页导出和令牌导出都会记在这里（只记范围与数量，不含正文）。
      </p>
      <ul v-else-if="history.length > 0" class="divide-y divide-border/50 rounded-xs border border-border/60">
        <li
          v-for="h in history"
          :key="h.id"
          class="space-y-0.5 px-2.5 py-1.5"
          data-testid="settings-archive-history-row"
        >
          <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px]">
            <span class="truncate text-foreground">{{ h.project }}</span>
            <span class="font-mono text-[10px] text-muted-foreground">{{ h.viaText }}</span>
            <span
              class="font-mono text-[10px] font-semibold"
              :class="h.ok ? 'text-emerald-600 dark:text-emerald-400' : 'text-destructive'"
              :title="h.code || undefined"
            >{{ h.resultText }}</span>
            <span v-if="h.sizeText" class="font-mono text-[10px] text-muted-foreground">{{ h.sizeText }}</span>
            <span class="ml-auto font-mono text-[10px] text-muted-foreground" :title="h.at">{{ h.atText }}</span>
          </div>
          <div v-if="h.countsText" class="font-mono text-[10px] text-muted-foreground">{{ h.countsText }}</div>
        </li>
      </ul>
    </div>

    <!-- 3. 自动备份（脚本 / 智能体） -->
    <div class="space-y-1.5 border-t border-border/50 pt-2.5" data-testid="settings-archive-tokens">
      <div class="flex items-center gap-1.5 font-mono text-[11px] font-semibold text-foreground">
        <KeyRound class="h-3 w-3 text-primary" />
        <span>脚本或智能体自动导出</span>
      </div>
      <ul v-if="credRows.length > 0" class="divide-y divide-border/50 rounded-xs border border-border/60">
        <li
          v-for="c in credRows"
          :key="c.id"
          class="flex items-start gap-2 px-2.5 py-1.5"
          data-testid="settings-archive-cred-row"
        >
          <div class="min-w-0 flex-1 space-y-0.5">
            <div class="flex flex-wrap items-center gap-x-2 text-[11px]">
              <span class="truncate text-foreground">{{ c.name }}</span>
              <span class="font-mono text-[10px] text-muted-foreground">{{ c.lastUsedText }}</span>
            </div>
            <div class="text-[10px] text-muted-foreground">{{ c.scope }}</div>
            <div v-if="c.problems.length > 0" class="text-[10px] text-amber-700 dark:text-amber-400" data-testid="settings-archive-cred-problems">
              现在用不了：{{ c.problems.join('；') }}
            </div>
          </div>
          <button
            type="button"
            class="inline-flex h-6 shrink-0 cursor-pointer items-center gap-1 rounded-xs border border-border bg-muted/50 px-2 font-mono text-[10px] text-foreground transition-colors hover:bg-muted"
            :data-testid="`settings-archive-cred-go-${c.id}`"
            @click="goCredential(c.id)"
          >
            <span>查看</span>
            <ArrowRight class="h-3 w-3" />
          </button>
        </li>
      </ul>
      <p v-else-if="!credStore.isLoading" class="text-[10px] text-muted-foreground" data-testid="settings-archive-cred-empty">
        还没有令牌带「项目归档导出」权限：给一把专用令牌授予该权限并勾选允许的项目，它会多出 <span class="font-mono text-foreground">project_archive</span> 工具。
      </p>
      <ul class="list-disc space-y-0.5 pl-4 text-[10px] leading-relaxed text-muted-foreground">
        <li>{{ ARCHIVE_RECONNECT_TEXT }}</li>
        <li>{{ ARCHIVE_MCP_AUDIENCE_TEXT }}</li>
      </ul>
      <button
        type="button"
        class="inline-flex h-7 cursor-pointer items-center gap-1 rounded-xs border border-border bg-muted/50 px-2.5 font-mono text-[11px] text-foreground transition-colors hover:bg-muted"
        data-testid="settings-archive-go-credentials"
        @click="goCredentials"
      >
        <span>去「MCP 与安全」管理令牌</span>
        <ArrowRight class="h-3 w-3" />
      </button>
    </div>
  </div>
</template>
