<script setup lang="ts">
import { computed, onMounted } from 'vue'
import { Archive, Info } from 'lucide-vue-next'
import { useTerminalStore } from '@/stores/terminal'
import { capRule, keyCustodyHint, oldestLine, sealedLine, summarizeEncryption, summarizeHostCoverage, toneClass, usageLine } from '@/lib/runStorage'
import ExecRecordLinesPref from './ExecRecordLinesPref.vue'
import ExecRecordDaysPref from './ExecRecordDaysPref.vue'
import ExecRunDaysPref from './ExecRunDaysPref.vue'
import ExecRecordEncryptPref from './ExecRecordEncryptPref.vue'
import ExecRunPrune from './ExecRunPrune.vue'

// 记录与保留：展示服务端当前生效的策略，并提供能在界面里改的几项。每一项都由单独的区块负责，改动都需要再次验证密码并写审计：
//   终端限高（按行数，ExecRecordLinesPref）、终端记录保留期（ExecRecordDaysPref）、模型运行记录保留期（ExecRunDaysPref）、
//   记录加密开关（ExecRecordEncryptPref）、手动清理模型运行记录（ExecRunPrune，先预览再确认）。
// 其余的配额（单会话 / 单主机的字节上限、运行记录条数上限、加密密钥）仍来自服务端环境变量，不做成假的可编辑开关，
// 而是把「现在是什么」和「去哪里改」说清楚。旧版 Hub 没有保留天数 / 加密开关的编辑接口：对应区块整块不显示，页面退回只读。
const terminal = useTerminalStore()
const retention = computed(() => terminal.status?.retention ?? null)
// 模型运行记录的存储与保护（旧版 Hub 没有这一项，缺失时整块不显示）。
const runStorage = computed(() => terminal.status?.run_storage ?? null)
const encSummary = computed(() =>
  runStorage.value ? summarizeEncryption(runStorage.value.encryption, runStorage.value.usage?.sealed ?? 0) : null,
)
const custody = computed(() => (runStorage.value ? keyCustodyHint(runStorage.value.encryption) : ''))
// 终端会话记录与模型命令输出在各台主机上的加密覆盖（只在 Hub 要求主机加密时才有）。
const hostCoverage = computed(() => (runStorage.value?.hosts ? summarizeHostCoverage(runStorage.value.hosts) : null))

onMounted(() => {
  void terminal.loadStatus()
})

function limitText(n: number, unit: string, fallback: string): string {
  return n > 0 ? `${n} ${unit}` : fallback
}
</script>

<template>
  <div class="space-y-4" data-testid="exec-retention">
    <div class="flex items-center justify-between pb-1.5 border-b border-border/70">
      <div class="flex items-center gap-1.5">
        <Archive class="w-3.5 h-3.5 text-primary" />
        <span class="text-xs font-bold font-mono text-foreground">记录与保留</span>
      </div>
      <span class="text-[10px] font-mono text-muted-foreground">下面的设置区块可直接修改 · 其余由服务端配置</span>
    </div>

    <p v-if="!retention" class="text-xs text-muted-foreground" data-testid="retention-unavailable">
      {{ terminal.statusError || '终端功能未开启或尚未加载，暂时无法读取保留策略。' }}
    </p>

    <template v-else>
      <section class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5" aria-label="终端记录" data-testid="retention-record">
        <div class="flex items-center gap-2">
          <div class="text-xs font-mono font-medium text-foreground">终端记录（保存在每台主机本机）</div>
          <span
            class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono"
            :class="retention.record_off ? 'bg-amber-500/10 border border-amber-500/30 text-amber-500' : 'bg-primary/10 border border-primary/30 text-primary'"
            data-testid="retention-record-state"
          >{{ retention.record_off ? '服务端已全局关闭' : '按主机配置录制' }}</span>
        </div>
        <dl class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 text-xs">
          <dt class="text-muted-foreground">保留期</dt>
          <dd class="font-mono" data-testid="retention-days">{{ limitText(retention.record_days, '天（上限）', '不额外限制（主机本机默认 30 天）') }}</dd>
          <dt class="text-muted-foreground">单会话上限</dt>
          <dd class="font-mono" data-testid="retention-session">{{ limitText(retention.record_session_mb, 'MiB', '不额外限制（主机本机默认 64 MiB，滚动覆盖最旧部分）') }}</dd>
          <dt class="text-muted-foreground">单主机总量</dt>
          <dd class="font-mono" data-testid="retention-host">{{ limitText(retention.record_host_mb, 'MiB', '不额外限制（主机本机默认 512 MiB）') }}</dd>
        </dl>
        <p class="text-[10px] leading-relaxed text-muted-foreground">
          服务端的限制只会让主机本机的配置更严格，不会放宽。无痕会话从不录制，也不受这里影响。
        </p>
      </section>

      <ExecRecordLinesPref />

      <ExecRecordDaysPref />

      <section class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5" aria-label="清单与模型运行记录" data-testid="retention-others">
        <div class="text-xs font-mono font-medium text-foreground">清单与模型运行记录（保存在服务端）</div>
        <dl class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 text-xs">
          <dt class="text-muted-foreground">已结束会话的清单</dt>
          <dd class="font-mono" data-testid="retention-index">保留 {{ retention.index_days }} 天</dd>
          <dt class="text-muted-foreground">模型运行记录</dt>
          <dd class="font-mono" data-testid="retention-run">保留 {{ retention.run_days }} 天</dd>
        </dl>
        <p class="text-[10px] leading-relaxed text-muted-foreground">
          审计日志按条数保留（最近 20000 条），不按天清理；超期的运行记录由服务端定时清理，主机上的原始输出仍按主机的保留期处理。
        </p>
      </section>

      <ExecRunDaysPref />

      <section
        v-if="runStorage && encSummary"
        class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5"
        aria-label="模型运行记录的存储与保护"
        data-testid="run-storage"
      >
        <div class="flex flex-wrap items-center gap-2">
          <div class="text-xs font-mono font-medium text-foreground">模型运行记录：存储与保护（保存在服务端数据库）</div>
          <span
            class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono"
            :class="toneClass(encSummary.tone)"
            data-testid="run-storage-enc-state"
            :data-state="runStorage.encryption.state"
          >加密：{{ encSummary.badge }}</span>
        </div>
        <dl class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 text-xs">
          <dt class="text-muted-foreground">记录条数</dt>
          <dd class="font-mono" data-testid="run-storage-count">{{ usageLine(runStorage.usage, runStorage.run_max) }}</dd>
          <dt class="text-muted-foreground">最早一条</dt>
          <dd class="font-mono" data-testid="run-storage-oldest">{{ oldestLine(runStorage.usage) }}</dd>
          <dt class="text-muted-foreground">已加密</dt>
          <dd class="font-mono" data-testid="run-storage-sealed">{{ sealedLine(runStorage.usage, runStorage.encryption) }}</dd>
          <template v-if="runStorage.encryption.key_id">
            <dt class="text-muted-foreground">密钥指纹</dt>
            <dd class="font-mono" data-testid="run-storage-key">{{ runStorage.encryption.key_id }}</dd>
          </template>
        </dl>
        <p class="text-[10px] leading-relaxed text-muted-foreground" data-testid="run-storage-cap">
          {{ capRule(runStorage.run_max, retention.run_days) }}
        </p>
        <p class="text-[10px] leading-relaxed" :class="encSummary.tone === 'warn' ? 'text-amber-500' : 'text-muted-foreground'" data-testid="run-storage-enc-detail">
          {{ encSummary.detail }}
        </p>
        <p v-if="custody" class="text-[10px] leading-relaxed text-muted-foreground" data-testid="run-storage-custody">{{ custody }}</p>
        <p class="text-[10px] leading-relaxed text-muted-foreground">
          加密保护的是数据库文件里的五个文本列：命令、说明、工作目录、输出的开头与结尾预览；防的是拿到数据库文件、备份或回滚点的人。
          运行编号、主机、状态、时间、退出码、命令的哈希这些元数据不加密（列表与统计要用）；会话里的运行摘要与通知是聊天消息，不在这里的范围。
        </p>
      </section>

      <ExecRecordEncryptPref />

      <ExecRunPrune />

      <section
        v-if="hostCoverage"
        class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5"
        aria-label="终端会话记录与模型命令输出在主机上的加密"
        data-testid="rec-enc"
      >
        <div class="flex flex-wrap items-center gap-2">
          <div class="text-xs font-mono font-medium text-foreground">会话记录与命令输出：主机上的加密（保存在各台主机）</div>
          <span
            class="px-1.5 py-0.5 rounded-xs text-[10px] font-mono"
            :class="toneClass(hostCoverage.tone)"
            data-testid="rec-enc-badge"
          >主机：{{ hostCoverage.badge }}</span>
        </div>
        <p class="text-[10px] leading-relaxed" :class="hostCoverage.tone === 'warn' ? 'text-amber-500' : 'text-muted-foreground'" data-testid="rec-enc-detail">
          {{ hostCoverage.detail }}
        </p>
        <p class="text-[10px] leading-relaxed text-muted-foreground">
          启用后，主机把新写入的终端会话记录和模型命令的输出用这台 Hub 的公钥加密了才写盘：主机上只有密文，主机自己也解不开，只有这台 Hub 的密钥读得出来
          （在网页里查看或下载记录、读取命令输出时由 Hub 解密）。它防的是拿到主机磁盘或备份的人；已经写下的旧明文记录不会被改写。
          钥匙只有一把：丢了它，已加密的记录永久无法解开，请按上面的提示另存一份。
        </p>
      </section>

      <div class="flex items-start gap-2 rounded-xs border border-border/70 bg-muted/40 px-3 py-2.5 text-[11px] leading-relaxed text-muted-foreground">
        <Info class="w-3.5 h-3.5 shrink-0 mt-0.5" />
        <p>
          界面里没有的项（单会话 / 单主机的字节上限、运行记录条数上限、加密密钥）要修改服务端环境变量；保留天数与记录加密开关的初始值也来自环境变量，
          在上面改过之后以界面里设置的为准（「恢复默认」会回到环境变量的值）：
          <code class="font-mono text-foreground">RELAYMESH_TERMINAL_RECORD</code>（<code class="font-mono">off</code> 全局关闭）、
          <code class="font-mono text-foreground">RELAYMESH_TERMINAL_RECORD_DAYS</code>、
          <code class="font-mono text-foreground">RELAYMESH_TERMINAL_RECORD_SESSION_MB</code>、
          <code class="font-mono text-foreground">RELAYMESH_TERMINAL_RECORD_HOST_MB</code>、
          <code class="font-mono text-foreground">RELAYMESH_TERMINAL_RUN_MAX</code>（运行记录条数上限）、
          <code class="font-mono text-foreground">RELAYMESH_RECORD_ENCRYPT</code>（记录加密开关：运行记录、主机端的会话记录与命令输出）、
          <code class="font-mono text-foreground">RELAYMESH_RECORD_KEY</code>（加密密钥，留空则在数据目录自动生成）后重启服务；
          主机本机的保留期与配额用 Agent 的 <code class="font-mono text-foreground">--record-retention-days</code>、<code class="font-mono text-foreground">--record-session-mb</code>、<code class="font-mono text-foreground">--record-host-mb</code> 参数设置。
        </p>
      </div>
    </template>
  </div>
</template>
