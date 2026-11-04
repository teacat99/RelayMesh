<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { oauthApi, type OAuthPreviousGrant } from '../api/client'
import {
  buildApproveBody,
  decisionErrorInfo,
  defaultInheritSource,
  INHERIT_HELP,
  NO_INHERIT_HELP,
  NO_SOURCE_HELP,
  NO_SUPERSEDE_HELP,
  notInheritedNotes,
  previousSettingsText,
  previousStateText,
  previousUsageText,
  regrantDefaults,
  STALE_PREVIOUS_CODE,
  STALE_PREVIOUS_MESSAGE,
  SUPERSEDE_HELP,
  supersedeLabel,
  supersedeRiskText,
  type RegrantChoice,
} from '../lib/oauthRegrant'
import { useAuthStore } from '../stores/auth'
import { useTerminalStore } from '../stores/terminal'
import { Button } from '../components/ui/button'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const terminal = useTerminalStore()

const reqId = computed(() => String(route.query.req || ''))
const loading = ref(true)
const error = ref('')
const info = ref<{
  client_name: string
  redirect_host: string
  scopes: string[]
  warn_untrusted: boolean
  warn_loopback: boolean
} | null>(null)
const busy = ref(false)

// #294：这个应用名下还没撤销的旧授权（新的在前）与两个勾选框。第一次授权这个应用时 previous 为空，整块不显示，
// 请求体与旧版一模一样（全部主机、approve 模式）。
const previous = ref<OAuthPreviousGrant[]>([])
const choice = reactive<RegrantChoice>({ inherit: false, supersede: false })
const inheritSource = computed(() => defaultInheritSource(previous.value))
const inheritNotes = computed(() => (choice.inherit ? notInheritedNotes(inheritSource.value) : []))
// #311：有在用的旧授权时，撤销勾选框默认不勾，并在它下面说清楚为什么（只陈述事实与代价，不替管理员判断该不该撤）。
const supersedeRisk = computed(() => supersedeRiskText(previous.value))
const submitNotice = ref('')

onMounted(async () => {
  if (!reqId.value) {
    error.value = '缺少授权请求编号'
    loading.value = false
    return
  }
  await auth.checkAuthStatus()
  if (auth.authRequired && !auth.token) {
    await router.replace({ path: '/settings', query: { login: '1', redirect: route.fullPath } })
    return
  }
  try {
    const r = await oauthApi.getRequest(reqId.value)
    info.value = r.request
    previous.value = r.previous ?? []
    Object.assign(choice, regrantDefaults(previous.value))
  } catch (e: unknown) {
    error.value = e instanceof Error ? e.message : '无法加载授权请求'
  } finally {
    loading.value = false
  }
})

// 旧授权的状态在两次读取之间变了（刚被撤销等）：服务端拒绝并保留这条待决请求，重新读一遍列表，让管理员在最新的状态上再决定。
async function reloadPrevious() {
  try {
    const r = await oauthApi.getRequest(reqId.value)
    previous.value = r.previous ?? []
    Object.assign(choice, regrantDefaults(previous.value))
  } catch {
    // 读不到就保留页面上现有的列表；下一次批准会再被服务端校验
  }
}

async function decide(approve: boolean) {
  if (!info.value || !reqId.value) return
  busy.value = true
  submitNotice.value = ''
  try {
    if (approve) {
      await terminal.withUnlock(async () => {
        const r = await oauthApi.decision(reqId.value, buildApproveBody(reqId.value, previous.value, choice))
        window.location.href = r.redirect_url
      }, 'OAuth 授权需要解锁终端能力')
    } else {
      const r = await oauthApi.decision(reqId.value, { approve: false, nonce: reqId.value })
      window.location.href = r.redirect_url
    }
  } catch (e: unknown) {
    const { code, message } = decisionErrorInfo(e, '提交失败')
    if (code === STALE_PREVIOUS_CODE) {
      // 只是旧授权列表过期：页面保留，提示后重新读取，不要整页换成一行错误
      submitNotice.value = STALE_PREVIOUS_MESSAGE
      await reloadPrevious()
    } else {
      error.value = message
    }
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="min-h-screen flex items-center justify-center p-6 bg-background">
    <div class="w-full max-w-md rounded-xs border border-border/80 bg-card p-6 space-y-4">
      <h1 class="text-lg font-bold">OAuth 授权确认</h1>
      <p v-if="loading" class="text-sm text-muted-foreground">加载中…</p>
      <p v-else-if="error" class="text-sm text-destructive">{{ error }}</p>
      <template v-else-if="info">
        <p class="text-sm">
          应用 <strong>{{ info.client_name || '未知客户端' }}</strong> 请求访问 ExecMesh（终端执行）。
        </p>
        <p class="text-xs text-muted-foreground">重定向至主机：<span class="font-mono">{{ info.redirect_host }}</span></p>
        <p class="text-xs text-muted-foreground">范围：{{ info.scopes?.join(' ') || 'exec' }}</p>
        <p v-if="info.warn_untrusted" class="text-xs text-amber-600 dark:text-amber-400 border border-amber-500/40 rounded-xs p-2">
          此客户端不在默认信任列表中，请确认你认识该应用与重定向地址。
        </p>
        <p v-if="info.warn_loopback" class="text-xs text-amber-600 dark:text-amber-400 border border-amber-500/40 rounded-xs p-2">
          重定向地址为本机回环地址，通常用于本地开发工具（如 Claude Code）。
        </p>

        <!-- #294：同一个应用再次授权。列出还没撤销的旧授权，让管理员选「沿用旧设置」与「批准后撤销旧授权」。 -->
        <section v-if="previous.length" class="space-y-2.5 rounded-xs border border-border/60 p-3" data-testid="oauth-consent-previous">
          <p class="text-xs font-medium">你之前授权过这个应用（{{ previous.length }} 条还没撤销）</p>
          <ul class="space-y-1.5">
            <li
              v-for="p in previous"
              :key="p.grant_id"
              class="rounded-xs bg-muted/40 p-2 text-[11px] leading-relaxed"
              :data-testid="`oauth-consent-prev-${p.grant_id}`"
              :data-live="p.live ? 'true' : 'false'"
            >
              <div class="flex flex-wrap items-center gap-x-2">
                <span class="font-medium">授权 #{{ p.grant_id }}</span>
                <span :class="p.live ? 'text-muted-foreground' : 'text-amber-600 dark:text-amber-400'">{{ previousStateText(p) }}</span>
              </div>
              <div class="text-muted-foreground">{{ previousSettingsText(p) }}</div>
              <div class="text-[10px] text-muted-foreground">{{ previousUsageText(p) }}</div>
            </li>
          </ul>

          <label v-if="inheritSource" class="flex items-start gap-2 text-xs">
            <input v-model="choice.inherit" type="checkbox" class="mt-0.5" data-testid="oauth-consent-inherit" />
            <span class="min-w-0">
              <span class="font-medium">沿用授权 #{{ inheritSource.grant_id }} 的设置</span>
              <span class="mt-0.5 block text-[10px] leading-relaxed text-muted-foreground" data-testid="oauth-consent-inherit-help">{{ choice.inherit ? INHERIT_HELP : NO_INHERIT_HELP }}</span>
              <span
                v-for="note in inheritNotes"
                :key="note"
                class="mt-0.5 block text-[10px] leading-relaxed text-amber-600 dark:text-amber-400"
                data-testid="oauth-consent-inherit-note"
              >{{ note }}</span>
            </span>
          </label>
          <p v-else class="text-[10px] leading-relaxed text-muted-foreground" data-testid="oauth-consent-no-source">{{ NO_SOURCE_HELP }}</p>

          <label class="flex items-start gap-2 text-xs">
            <input v-model="choice.supersede" type="checkbox" class="mt-0.5" data-testid="oauth-consent-supersede" />
            <span class="min-w-0">
              <span class="font-medium">批准后撤销旧授权（{{ supersedeLabel(previous) }}）</span>
              <span class="mt-0.5 block text-[10px] leading-relaxed text-muted-foreground" data-testid="oauth-consent-supersede-help">{{ choice.supersede ? SUPERSEDE_HELP : NO_SUPERSEDE_HELP }}</span>
            </span>
          </label>
          <p
            v-if="supersedeRisk"
            class="rounded-xs border border-amber-500/40 p-2 text-[10px] leading-relaxed text-amber-600 dark:text-amber-400"
            data-testid="oauth-consent-supersede-risk"
          >{{ supersedeRisk }}</p>
        </section>

        <p v-if="submitNotice" class="rounded-xs border border-amber-500/40 p-2 text-xs text-amber-600 dark:text-amber-400" data-testid="oauth-consent-notice">{{ submitNotice }}</p>
        <div class="flex gap-2 pt-2">
          <Button data-testid="oauth-consent-approve" class="flex-1" :disabled="busy" @click="decide(true)">批准</Button>
          <Button data-testid="oauth-consent-deny" variant="outline" class="flex-1" :disabled="busy" @click="decide(false)">拒绝</Button>
        </div>
      </template>
    </div>
  </div>
</template>
