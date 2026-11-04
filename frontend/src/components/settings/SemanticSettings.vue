<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { toast } from 'vue-sonner'
import {
  AlertTriangle,
  CheckCircle2,
  Eye,
  EyeOff,
  KeyRound,
  Loader2,
  RotateCcw,
  Save,
  Send,
  Sparkles,
  Trash2,
  XCircle
} from 'lucide-vue-next'
import {
  searchSemanticApi,
  semanticErrorMessage,
  type SemanticUpdate,
  type SemanticUsageDay,
  type SemanticView
} from '@/api/searchSemantic'
import {
  TEST_SENTENCE,
  buildUpdate,
  dayCost,
  describeKey,
  describeTest,
  describeUsage,
  formFromConfig,
  formWithDefaults,
  formatCount,
  isDirty,
  normalizeUrl,
  riskNotes,
  testHeadline,
  validateForm,
  validateKeyInput,
  type SemanticForm,
  type TestDescription
} from '@/lib/searchSemantic'
import { formatUnitPrice, priceFromConfig } from '@/lib/searchSemanticCost'
import { hostLabel } from '@/lib/searchSemanticRun'
import SemanticRunSettings from './SemanticRunSettings.vue'

// 可选语义检索（#266 第 2 步）：在线嵌入服务的地址 / 模型 / 额度、API Key、测试连接与用量（2a），以及下面的「运行」部分——
// 总开关、勾选范围、后台嵌入进度（2b，见 SemanticRunSettings.vue）。
// 配置存在服务端；API Key 只写不读——粘贴、保存之后输入框立刻清空，页面上永远看不到它，也不写入任何浏览器存储。
// 默认关闭：打开总开关并勾选项目之前，Hub 不会把任何用户内容发给嵌入服务；「测试连接」发出的只是固定的一句英文。

const loading = ref(true)
const loadError = ref('')
const view = ref<SemanticView | null>(null)
const form = ref<SemanticForm | null>(null)
const days = ref<SemanticUsageDay[]>([])

const saving = ref(false)
const testing = ref(false)
const keyBusy = ref(false)
const formError = ref('')
const keyError = ref('')
const testResult = ref<TestDescription | null>(null)
// 「高级」折叠区：已保存的配置里开着「允许内网」时默认展开；之后完全由用户自己的操作决定（切开关不会让它自己合上）。
const advancedOpen = ref(false)

// API Key 的输入框：只在这个组件的内存里，保存（或离开页面）后立刻清掉。
const keyInput = ref('')
const showKey = ref(false)

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    const v = await searchSemanticApi.get()
    view.value = v
    form.value = formFromConfig(v.config)
    advancedOpen.value = v.config.allow_private
    void loadDays()
  } catch (e) {
    loadError.value = semanticErrorMessage(e, '读取语义检索设置失败')
  } finally {
    loading.value = false
  }
}

async function loadDays() {
  try {
    days.value = await searchSemanticApi.usage(7)
  } catch {
    // 逐日用量只是补充信息，取不到不影响其它功能
  }
}

onMounted(load)
onBeforeUnmount(() => {
  keyInput.value = ''
})

const dirty = computed(() => !!form.value && !!view.value && isDirty(form.value, view.value.config))
const keyDesc = computed(() => (view.value ? describeKey(view.value.key) : null))
// 已保存的单价（#273）：设置了才显示估算费用；表单里还没保存的编辑不参与，免得一边打字一边跳数字
const price = computed(() => priceFromConfig(view.value?.config))
const priceLabel = computed(() => (price.value ? formatUnitPrice(price.value) : ''))
const usageDesc = computed(() => (view.value ? describeUsage(view.value.usage, price.value) : null))
const notes = computed(() => (form.value ? riskNotes(form.value) : []))
const recentDays = computed(() => [...days.value].reverse())
// 「运行」部分要用的：确认弹窗里写的嵌入服务主机、以及「配置或密钥变了就重新读状态」的指纹
const runHost = computed(() => (view.value ? hostLabel(view.value.key.bound_host, view.value.config.base_url) : ''))
const runStamp = computed(() => {
  const v = view.value
  if (!v) return ''
  return [v.config.base_url, v.config.model, v.config.dimensions, v.config.daily_token_cap, v.key.state, v.key.has_key ? '1' : '0', v.key.last4 ?? ''].join('|')
})

// 后台在嵌入时用量在变：「运行」部分通知过来，这里节流刷新（只更新用量与密钥状态，不碰表单里尚未保存的编辑）
let usageAt = 0
async function refreshUsage() {
  if (!view.value || Date.now() - usageAt < 10_000) return
  usageAt = Date.now()
  try {
    const v = await searchSemanticApi.get()
    if (view.value) view.value = { ...view.value, usage: v.usage, key: v.key }
    void loadDays()
  } catch {
    // 用量只是展示信息，取不到下次再试
  }
}
// 密钥会绑定到「已保存」的服务地址的主机：地址或「允许内网」有未保存的修改时，先保存配置再保存密钥。
const hostPending = computed(
  () => !!form.value && !!view.value && (normalizeUrl(form.value.baseUrl) !== view.value.config.base_url || form.value.allowPrivate !== view.value.config.allow_private)
)

async function save() {
  if (!form.value || !view.value || saving.value || testing.value) return
  const problem = validateForm(form.value, view.value.limits)
  if (problem) {
    formError.value = problem
    return
  }
  formError.value = ''
  saving.value = true
  try {
    const next = await searchSemanticApi.update(buildUpdate(form.value, view.value.config))
    view.value = next
    form.value = formFromConfig(next.config)
    testResult.value = null
    toast.success('语义检索设置已保存')
  } catch (e) {
    formError.value = semanticErrorMessage(e, '保存失败')
  } finally {
    saving.value = false
  }
}

function resetToDefaults() {
  if (!view.value) return
  form.value = formWithDefaults(view.value.defaults)
  formError.value = ''
}

async function saveKey() {
  if (!view.value || keyBusy.value) return
  const problem = validateKeyInput(keyInput.value, view.value.limits)
  if (problem) {
    keyError.value = problem
    return
  }
  keyError.value = ''
  keyBusy.value = true
  try {
    const next = await searchSemanticApi.setKey(keyInput.value)
    // 只更新密钥与用量的状态，不碰表单里尚未保存的编辑
    view.value = { ...view.value, key: next.key, usage: next.usage }
    keyInput.value = ''
    showKey.value = false
    testResult.value = null
    toast.success(next.key.last4 ? `API Key 已加密保存（末四位 ${next.key.last4}）` : 'API Key 已加密保存')
  } catch (e) {
    keyError.value = semanticErrorMessage(e, '保存 API Key 失败')
  } finally {
    keyBusy.value = false
  }
}

async function clearKey() {
  if (!view.value || keyBusy.value) return
  keyBusy.value = true
  keyError.value = ''
  try {
    const next = await searchSemanticApi.clearKey()
    view.value = { ...view.value, key: next.key, usage: next.usage }
    keyInput.value = ''
    testResult.value = null
    toast.success('已清除保存的 API Key')
  } catch (e) {
    keyError.value = semanticErrorMessage(e, '清除失败')
  } finally {
    keyBusy.value = false
  }
}

async function runTest() {
  if (!form.value || !view.value || testing.value || saving.value) return
  const problem = validateForm(form.value, view.value.limits)
  if (problem) {
    formError.value = problem
    return
  }
  formError.value = ''
  testing.value = true
  testResult.value = null
  try {
    // 带上尚未保存的非机密字段一起试：先确认通了，再保存
    const draft: SemanticUpdate = buildUpdate(form.value, view.value.config)
    const res = await searchSemanticApi.test(draft)
    testResult.value = describeTest(res.result)
    view.value = { ...view.value, usage: res.usage ?? view.value.usage, key: res.key ?? view.value.key }
    void loadDays()
  } catch (e) {
    const status = (e as { response?: { status?: number } })?.response?.status
    const text = semanticErrorMessage(e, '测试失败')
    if (status === 429) toast.error(text)
    else testResult.value = { ok: false, label: status === 400 ? '配置不合法' : '测试失败', text, warning: '' }
  } finally {
    testing.value = false
  }
}

const inputClass =
  'w-full h-8 px-2.5 text-xs font-mono bg-background border border-border/80 rounded-xs focus:outline-none focus:border-primary text-foreground disabled:opacity-60'

const toneClass = (tone: string) =>
  tone === 'ok'
    ? 'border-primary/40 bg-primary/10 text-primary'
    : tone === 'warn'
      ? 'border-amber-500/40 bg-amber-500/10 text-amber-600 dark:text-amber-400'
      : tone === 'bad'
        ? 'border-destructive/40 bg-destructive/10 text-destructive'
        : 'border-border/70 text-muted-foreground'
</script>

<template>
  <section class="space-y-3" data-testid="semantic-settings">
    <div class="flex items-center justify-between pb-1.5 border-b border-border/70">
      <div class="flex items-center gap-1.5">
        <Sparkles class="w-3.5 h-3.5 text-primary" />
        <span class="text-xs font-bold font-mono text-foreground">语义检索（可选）</span>
      </div>
      <span v-if="keyDesc" class="text-[10px] font-mono px-1.5 py-0.5 rounded-xs border" :class="toneClass(keyDesc.tone)" data-testid="semantic-state">{{ keyDesc.label }}</span>
    </div>

    <p class="text-[11px] leading-relaxed text-muted-foreground">
      全文索引按字面匹配；语义检索再借助在线嵌入服务，把文本变成向量，用意思相近来补充结果（措辞不同也能找到）。它是可选功能，默认关闭，需要你自己提供一个嵌入服务和它的 API Key。
    </p>
    <div class="p-2.5 rounded-xs border border-border/70 bg-background/70 text-[11px] leading-relaxed text-muted-foreground space-y-0.5" data-testid="semantic-stage-note">
      <div class="font-semibold text-foreground">默认关闭：打开之前不会发出你的任何内容</div>
      <div>
        只有在下面「运行」里打开总开关并勾选项目之后，Hub 才会把勾选范围内的内容发给嵌入服务；在那之前，唯一会发出的请求是「测试连接」，
        内容只是固定的一句英文：<code class="text-foreground">{{ TEST_SENTENCE }}</code>。
      </div>
    </div>

    <div v-if="loading" class="flex items-center gap-2 text-xs font-mono text-muted-foreground p-3">
      <Loader2 class="w-3.5 h-3.5 animate-spin" />
      <span>正在读取语义检索设置…</span>
    </div>

    <div v-else-if="loadError" class="p-2.5 rounded-xs border border-destructive/40 bg-destructive/10 text-destructive text-xs font-mono flex items-center justify-between gap-2" data-testid="semantic-load-error">
      <span>{{ loadError }}</span>
      <button type="button" class="underline underline-offset-2 cursor-pointer shrink-0" @click="load">重试</button>
    </div>

    <template v-else-if="form && view && keyDesc && usageDesc">
      <!-- 服务配置 -->
      <div class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-3" data-testid="semantic-config-card">
        <div class="text-xs font-mono font-semibold text-foreground">嵌入服务</div>

        <div class="space-y-1">
          <label class="text-xs font-mono font-medium text-foreground" for="semantic-base-url">服务地址</label>
          <input id="semantic-base-url" v-model="form.baseUrl" type="text" autocomplete="off" spellcheck="false" placeholder="https://…/v1" data-testid="semantic-base-url" :class="inputClass" />
          <div class="text-[10px] text-muted-foreground leading-relaxed">
            填到 <code class="text-foreground">/v1</code> 为止（兼容 OpenAI 的 <code class="text-foreground">/embeddings</code> 接口，请求时自动拼上）。默认只允许 https，并拒绝本机、内网与云元数据地址。
          </div>
        </div>

        <div class="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
          <div class="space-y-1">
            <label class="text-xs font-mono font-medium text-foreground" for="semantic-model">模型</label>
            <input id="semantic-model" v-model="form.model" type="text" autocomplete="off" spellcheck="false" data-testid="semantic-model" :class="inputClass" />
          </div>
          <div class="space-y-1">
            <label class="text-xs font-mono font-medium text-foreground" for="semantic-dimensions">向量维度</label>
            <input id="semantic-dimensions" v-model="form.dimensions" type="text" inputmode="numeric" autocomplete="off" data-testid="semantic-dimensions" :class="inputClass" />
            <div class="text-[10px] text-muted-foreground">填 0 表示用服务默认；维度越高越准、存得越多。</div>
          </div>
        </div>

        <div class="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
          <div class="space-y-1">
            <label class="text-xs font-mono font-medium text-foreground" for="semantic-batch">每批条数</label>
            <input id="semantic-batch" v-model="form.batchSize" type="text" inputmode="numeric" autocomplete="off" data-testid="semantic-batch-size" :class="inputClass" />
            <div class="text-[10px] text-muted-foreground">一次请求最多带几条文本（1–{{ view.limits.max_batch_size }}）。</div>
          </div>
          <div class="space-y-1">
            <label class="text-xs font-mono font-medium text-foreground" for="semantic-timeout">超时（秒）</label>
            <input id="semantic-timeout" v-model="form.timeoutSeconds" type="text" inputmode="numeric" autocomplete="off" data-testid="semantic-timeout" :class="inputClass" />
            <div class="text-[10px] text-muted-foreground">{{ view.limits.min_timeout_seconds }}–{{ view.limits.max_timeout_seconds }} 秒。</div>
          </div>
          <div class="space-y-1">
            <label class="text-xs font-mono font-medium text-foreground" for="semantic-cap">每日 token 上限</label>
            <input id="semantic-cap" v-model="form.dailyTokenCap" type="text" inputmode="numeric" autocomplete="off" data-testid="semantic-cap" :class="inputClass" />
            <div class="text-[10px] text-muted-foreground">按 Hub 本地日期计；达到后停止外呼。填 0 表示不限。</div>
          </div>
        </div>

        <!-- 查询门槛与费用估算：都不影响向量本身，改了立即生效，不用重建 -->
        <div class="grid grid-cols-1 sm:grid-cols-3 gap-2.5" data-testid="semantic-query-price-fields">
          <div class="space-y-1">
            <label class="text-xs font-mono font-medium text-foreground" for="semantic-min-score">相似度下限</label>
            <input id="semantic-min-score" v-model="form.minScore" type="text" inputmode="decimal" autocomplete="off" data-testid="semantic-min-score" :class="inputClass" />
            <div class="text-[10px] text-muted-foreground leading-relaxed">
              语义结果的相似度低于它就不显示（{{ view.limits.min_min_score.toFixed(2) }}–{{ view.limits.max_min_score.toFixed(2) }}，默认 {{ view.defaults.min_score.toFixed(2) }}）。调高更严格但可能漏掉一些，调低更宽松但会混进不太相干的内容。改完立即生效，不用重建向量。
            </div>
          </div>
          <div class="space-y-1">
            <label class="text-xs font-mono font-medium text-foreground" for="semantic-price">单价（每百万 token）</label>
            <input id="semantic-price" v-model="form.pricePerMillion" type="text" inputmode="decimal" autocomplete="off" placeholder="不填 = 不估算费用" data-testid="semantic-price" :class="inputClass" />
            <div class="text-[10px] text-muted-foreground leading-relaxed">按你所用服务的官方价格填，只用来在下面的「用量」里估算费用；不预置价格，也不影响额度与外呼。</div>
          </div>
          <div class="space-y-1">
            <label class="text-xs font-mono font-medium text-foreground" for="semantic-currency">币种标记</label>
            <input id="semantic-currency" v-model="form.priceCurrency" type="text" autocomplete="off" spellcheck="false" placeholder="¥ / $ / 元" data-testid="semantic-currency" :class="inputClass" />
            <div class="text-[10px] text-muted-foreground">填了单价时必填（最多 {{ view.limits.max_currency_len }} 个字符）。</div>
          </div>
        </div>

        <!-- 高级：自建服务 -->
        <details
          class="rounded-xs border border-border/60 bg-background/50 px-2.5 py-2"
          :open="advancedOpen"
          data-testid="semantic-advanced"
          @toggle="advancedOpen = ($event.target as HTMLDetailsElement).open"
        >
          <summary class="text-xs font-mono font-medium text-foreground cursor-pointer select-none">高级：自建服务（允许 http 与内网地址）</summary>
          <div class="pt-2 space-y-2">
            <button
              type="button"
              role="switch"
              :aria-checked="form.allowPrivate"
              data-testid="semantic-allow-private"
              class="w-full p-2.5 rounded-xs border text-left transition-all font-mono cursor-pointer flex items-center justify-between gap-3"
              :class="form.allowPrivate ? 'border-amber-500/40 bg-amber-500/10 text-foreground' : 'border-border/70 bg-background/70 text-muted-foreground'"
              @click="form.allowPrivate = !form.allowPrivate"
            >
              <div class="space-y-0.5">
                <div class="text-xs font-semibold">允许 http 与内网 / 本机地址</div>
                <div class="text-[10px] text-muted-foreground">给自建的嵌入服务用（例如同一台机器上的本地模型）；同时按环境变量的 HTTP(S)_PROXY 走代理</div>
              </div>
              <div class="w-8 h-4.5 rounded-full transition-colors flex items-center p-0.5 shrink-0" :class="form.allowPrivate ? 'bg-amber-500' : 'bg-muted-foreground/30'">
                <div class="w-3.5 h-3.5 rounded-full bg-white transition-transform" :class="form.allowPrivate ? 'translate-x-3.5' : 'translate-x-0'"></div>
              </div>
            </button>
            <div class="text-[10px] text-muted-foreground leading-relaxed" data-testid="semantic-guard-mode" :data-mode="view.guard.mode">
              当前已保存的出站防护：{{ view.guard.mode === 'strict' ? '严格（只许 https，拨号时检查实际 IP，拒绝内网 / 本机 / 保留地址，不跟随重定向）' : '宽松（允许 http 与内网地址，不再检查目标 IP；仍不跟随重定向）' }}。
            </div>
          </div>
        </details>

        <div v-if="notes.length" class="p-2 rounded-xs bg-amber-500/10 border border-amber-500/30 text-amber-600 dark:text-amber-400 text-[10px] font-mono space-y-1" data-testid="semantic-notes">
          <div v-for="n in notes" :key="n" class="flex items-start gap-1.5">
            <AlertTriangle class="w-3.5 h-3.5 shrink-0 mt-px text-amber-500" />
            <span class="leading-normal">{{ n }}</span>
          </div>
        </div>

        <div v-if="formError" class="p-2 rounded-xs bg-destructive/10 border border-destructive/30 text-destructive text-xs font-mono flex items-start gap-1.5" role="alert" data-testid="semantic-form-error">
          <XCircle class="w-3.5 h-3.5 shrink-0 mt-px" />
          <span>{{ formError }}</span>
        </div>

        <div class="flex flex-wrap items-center gap-2">
          <button
            type="button"
            class="h-8 px-3 rounded-xs border border-primary bg-primary text-primary-foreground text-xs font-mono font-bold flex items-center gap-1.5 cursor-pointer hover:opacity-90 transition-opacity disabled:opacity-50 disabled:cursor-not-allowed"
            :disabled="saving || testing || !dirty"
            data-testid="semantic-save"
            @click="save"
          >
            <Loader2 v-if="saving" class="w-3.5 h-3.5 animate-spin" />
            <Save v-else class="w-3.5 h-3.5" />
            <span>保存配置</span>
          </button>
          <button
            type="button"
            class="h-8 px-3 rounded-xs border border-border/80 bg-background text-xs font-mono flex items-center gap-1.5 cursor-pointer hover:bg-muted transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
            :disabled="saving || testing"
            title="把表单填成出厂默认值（不会立即保存）"
            data-testid="semantic-reset"
            @click="resetToDefaults"
          >
            <RotateCcw class="w-3.5 h-3.5" />
            <span>恢复默认</span>
          </button>
          <span v-if="dirty" class="text-[10px] font-mono text-amber-600 dark:text-amber-400" data-testid="semantic-dirty">有尚未保存的修改</span>
        </div>
      </div>

      <!-- API Key -->
      <div class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-2.5" data-testid="semantic-key-card">
        <div class="flex items-center justify-between gap-2">
          <div class="text-xs font-mono font-semibold text-foreground flex items-center gap-1.5">
            <KeyRound class="w-3.5 h-3.5 text-primary" />
            <span>API Key</span>
          </div>
          <span class="text-[10px] font-mono px-1.5 py-0.5 rounded-xs border" :class="toneClass(keyDesc.tone)" data-testid="semantic-key-state" :data-state="view.key.state">{{ keyDesc.label }}</span>
        </div>
        <div class="text-[11px] leading-relaxed text-muted-foreground" data-testid="semantic-key-detail">{{ keyDesc.detail }}</div>
        <div class="text-[10px] leading-relaxed text-muted-foreground">
          保存时在服务端用 AES-256-GCM 加密，主密钥是数据目录里自动生成的文件（权限 0600）；密钥绑定到上面服务地址的主机，只会发给它。
          不会写进日志、审计或导出，也不会再回显到页面。
        </div>

        <div class="space-y-1">
          <div class="flex items-center gap-2">
            <input
              v-model="keyInput"
              :type="showKey ? 'text' : 'password'"
              autocomplete="new-password"
              spellcheck="false"
              autocapitalize="off"
              data-lpignore="true"
              data-1p-ignore="true"
              :placeholder="view.key.has_key ? '粘贴新的 API Key 以替换已保存的' : '粘贴 API Key'"
              aria-label="API Key"
              :disabled="keyBusy || !view.key.vault_available"
              data-testid="semantic-key-input"
              :class="inputClass"
              @keydown.enter.prevent="saveKey"
            />
            <button type="button" class="shrink-0 text-muted-foreground hover:text-foreground cursor-pointer" :aria-label="showKey ? '隐藏' : '显示'" @click="showKey = !showKey">
              <component :is="showKey ? EyeOff : Eye" class="w-3.5 h-3.5" />
            </button>
          </div>
          <div v-if="hostPending" class="text-[10px] font-mono text-amber-600 dark:text-amber-400" data-testid="semantic-key-pending">
            服务地址或「允许内网」有未保存的修改：请先保存配置——密钥会绑定到已保存的服务主机。
          </div>
        </div>

        <div v-if="keyError" class="p-2 rounded-xs bg-destructive/10 border border-destructive/30 text-destructive text-xs font-mono flex items-start gap-1.5" role="alert" data-testid="semantic-key-error">
          <XCircle class="w-3.5 h-3.5 shrink-0 mt-px" />
          <span>{{ keyError }}</span>
        </div>

        <div class="flex flex-wrap items-center gap-2">
          <button
            type="button"
            class="h-8 px-3 rounded-xs border border-primary bg-primary text-primary-foreground text-xs font-mono font-bold flex items-center gap-1.5 cursor-pointer hover:opacity-90 transition-opacity disabled:opacity-50 disabled:cursor-not-allowed"
            :disabled="keyBusy || !keyInput.trim() || hostPending || !view.key.vault_available"
            data-testid="semantic-key-save"
            @click="saveKey"
          >
            <Loader2 v-if="keyBusy" class="w-3.5 h-3.5 animate-spin" />
            <Save v-else class="w-3.5 h-3.5" />
            <span>{{ view.key.has_key ? '替换密钥' : '保存密钥' }}</span>
          </button>
          <button
            v-if="view.key.has_key"
            type="button"
            class="h-8 px-3 rounded-xs border border-destructive/50 bg-background text-destructive text-xs font-mono flex items-center gap-1.5 cursor-pointer hover:bg-destructive/10 transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
            :disabled="keyBusy"
            data-testid="semantic-key-clear"
            @click="clearKey"
          >
            <Trash2 class="w-3.5 h-3.5" />
            <span>清除已保存的密钥</span>
          </button>
        </div>
      </div>

      <!-- 测试连接 + 用量 -->
      <div class="p-3.5 rounded-xs border border-border/70 bg-card/60 space-y-3" data-testid="semantic-test-card">
        <div class="space-y-1.5">
          <div class="text-xs font-mono font-semibold text-foreground">测试连接</div>
          <div class="text-[10px] text-muted-foreground leading-relaxed">
            用已保存的 API Key 和上面的设置（包括尚未保存的修改）向服务发一句固定的英文，核对地址、鉴权、模型与维度；它不含你的任何内容，会计入下面的用量。
            密钥只会发给它绑定的那台主机：改了服务地址的主机后要先重新粘贴密钥。
          </div>
          <div class="flex flex-wrap items-center gap-2">
            <button
              type="button"
              class="h-8 px-3 rounded-xs border border-border/80 bg-background text-xs font-mono flex items-center gap-1.5 cursor-pointer hover:bg-muted transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
              :disabled="saving || testing || keyBusy || !view.key.has_key"
              data-testid="semantic-test"
              @click="runTest"
            >
              <Loader2 v-if="testing" class="w-3.5 h-3.5 animate-spin" />
              <Send v-else class="w-3.5 h-3.5" />
              <span>{{ testing ? '正在测试…' : dirty ? '用当前设置测试连接' : '测试连接' }}</span>
            </button>
            <span v-if="!view.key.has_key" class="text-[10px] font-mono text-muted-foreground" data-testid="semantic-test-need-key">先保存 API Key</span>
          </div>
          <div
            v-if="testResult"
            class="p-2 rounded-xs border text-xs font-mono space-y-1"
            :class="testResult.ok ? 'bg-emerald-500/10 border-emerald-500/30 text-emerald-600 dark:text-emerald-400' : 'bg-destructive/10 border-destructive/30 text-destructive'"
            role="status"
            data-testid="semantic-test-result"
            :data-ok="testResult.ok ? '1' : '0'"
          >
            <div class="flex items-start gap-1.5">
              <component :is="testResult.ok ? CheckCircle2 : XCircle" class="w-3.5 h-3.5 shrink-0 mt-px" />
              <span class="leading-normal" data-testid="semantic-test-headline">{{ testHeadline(testResult) }}</span>
            </div>
            <div v-if="testResult.warning" class="flex items-start gap-1.5 text-amber-600 dark:text-amber-400" data-testid="semantic-test-warning">
              <AlertTriangle class="w-3.5 h-3.5 shrink-0 mt-px" />
              <span class="leading-normal">{{ testResult.warning }}</span>
            </div>
          </div>
        </div>

        <div class="space-y-1.5 pt-2 border-t border-border/50" data-testid="semantic-usage">
          <div class="text-xs font-mono font-semibold text-foreground">用量</div>
          <div class="text-[11px] font-mono text-foreground" data-testid="semantic-usage-today">{{ usageDesc.today }}</div>
          <div class="text-[11px] font-mono" :class="usageDesc.exhausted ? 'text-destructive' : 'text-muted-foreground'" data-testid="semantic-usage-quota">
            {{ usageDesc.quota }}{{ usageDesc.exhausted ? '（今天的额度已用完，明天自动恢复）' : '' }}
          </div>
          <div v-if="usageDesc.percent !== null" class="h-1.5 w-full rounded-full bg-muted overflow-hidden" role="progressbar" :aria-valuenow="usageDesc.percent" aria-valuemin="0" aria-valuemax="100" aria-label="今日额度已用">
            <div class="h-full rounded-full" :class="usageDesc.exhausted ? 'bg-destructive' : 'bg-primary'" :style="{ width: `${usageDesc.percent}%` }"></div>
          </div>
          <div class="text-[11px] font-mono text-muted-foreground" data-testid="semantic-usage-totals">{{ usageDesc.totals }}</div>
          <div v-if="price" class="text-[10px] text-muted-foreground leading-relaxed" data-testid="semantic-usage-cost-note">
            费用是估算：token 数 ÷ 100 万 × 你设置的单价（{{ priceLabel }}），历史各天也按当前单价重算；不含税费、阶梯价、折扣或免费额度，以服务商的账单为准。
          </div>
          <div v-else class="text-[10px] text-muted-foreground leading-relaxed" data-testid="semantic-usage-price-hint">
            想看估算费用？在上面填入所用服务的「单价（每百万 token）」和币种标记并保存即可（Hub 不预置价格，也不影响额度）。
          </div>
          <table v-if="recentDays.length" class="w-full text-[10px] font-mono text-muted-foreground" data-testid="semantic-usage-days">
            <thead>
              <tr class="text-left">
                <th class="font-medium py-0.5">日期</th>
                <th class="font-medium py-0.5 text-right">请求</th>
                <th class="font-medium py-0.5 text-right">token</th>
                <th v-if="price" class="font-medium py-0.5 text-right" data-testid="semantic-usage-cost-head">估算费用</th>
                <th class="font-medium py-0.5 text-right">失败</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="d in recentDays" :key="d.day" :data-testid="`semantic-usage-day-${d.day}`">
                <td class="py-0.5">{{ d.day }}</td>
                <td class="py-0.5 text-right text-foreground">{{ formatCount(d.requests) }}</td>
                <td class="py-0.5 text-right text-foreground">{{ formatCount(d.tokens) }}</td>
                <td v-if="price" class="py-0.5 text-right text-foreground" :data-testid="`semantic-usage-day-cost-${d.day}`">{{ dayCost(d, price) }}</td>
                <td class="py-0.5 text-right" :class="d.errors > 0 ? 'text-destructive' : ''">{{ formatCount(d.errors) }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- 运行：总开关、范围、进度（只有配置与密钥都就绪时才有意义，但随时可以先看、先选） -->
      <SemanticRunSettings
        :key-state="view.key.state"
        :has-key="view.key.has_key"
        :dimensions="view.config.dimensions"
        :host="runHost"
        :cap="view.usage.cap"
        :remaining-today="view.usage.remaining"
        :price="price"
        :stamp="runStamp"
        @activity="refreshUsage"
      />
    </template>
  </section>
</template>
