<script setup lang="ts">
import { ref, computed, nextTick, onMounted, onBeforeUnmount, watch } from 'vue'
import { useSettingsStore } from '../../stores/settings'
import { useAuthStore } from '../../stores/auth'
import { useCredentialsStore } from '../../stores/credentials'
import { useSettingsUiStore } from '../../stores/settingsUi'
import { useProjectStore } from '../../stores/projects'
import type { MCPCredential, MCPPermissions } from '../../api/client'
import CredentialPolicyEditor from './CredentialPolicyEditor.vue'
import {
  ARCHIVE_OPTIONS,
  GOVERNANCE_OPTIONS,
  LAUNCHER_OPTIONS,
  PERMISSION_RECONNECT_TEXT,
  TERMINAL_OPTIONS,
  archiveScopeSummary,
  capabilityUrl,
  defaultPolicyForm,
  fileScopeSummary,
  formFromCredential,
  grantsWholeFs,
  hasWholeFs,
  modeCapLabel,
  payloadFromForm,
  tierLabel,
  toolSetChanged,
  validatePolicyForm,
  type PolicyForm
} from '../../lib/credentialPolicy'
import {
  OAUTH_EDIT_NOTICE,
  credentialUpdatePayload,
  isOAuthCredential,
  oauthRenewalText,
  oauthRevokeConfirmText,
  oauthRevokedToast,
  oauthSourceText
} from '../../lib/oauthCredential'
import {
  groupBarText,
  idleBadgeText,
  olderBadgeText,
  planCredentialRows,
  revokeOlderConfirmText,
  revokeOlderResultText,
  type OAuthGroup
} from '../../lib/oauthGrantGroups'
import {
  Shield,
  Key,
  Terminal,
  Copy,
  Check,
  RefreshCw,
  Eye,
  EyeOff,
  Lock,
  Globe,
  HelpCircle,
  FileCode2,
  LogOut,
  ShieldCheck,
  ShieldAlert,
  Unlock,
  AlertTriangle,
  Flame,
  User,
  KeyRound,
  RotateCcw,
  Save,
  CheckCircle2,
  Plus,
  Pencil,
  Trash2,
  Ban,
  X,
  ToggleLeft,
  ToggleRight,
  AlertCircle,
  SquareTerminal
} from 'lucide-vue-next'
import Button from '../ui/button/Button.vue'
import { toast } from 'vue-sonner'
import { useRouter } from 'vue-router'
import { useTerminalStore } from '../../stores/terminal'
import { UnlockCancelled } from '../../api/terminal'
import { gateReasonInfo, relativeTime } from '../../lib/terminal/format'
import { REVEAL_AUTO_HIDE_MS, revealErrorInfo } from '../../lib/credentialReveal'

const settingsStore = useSettingsStore()
const authStore = useAuthStore()
const credStore = useCredentialsStore()
const settingsUi = useSettingsUiStore()
const projectStore = useProjectStore()
const terminalStore = useTerminalStore()
const router = useRouter()

// 远程终端是否可用取决于服务端总闸（已设登录密码 + JWT 密钥合格 + 未被运维关闭），这里只做状态展示与入口。
const terminalGate = computed(() => gateReasonInfo(terminalStore.gateReason))

function openTerminalPage() {
  settingsStore.closeSettings()
  router.push('/exec')
}

const activeClientType = ref<'cursor' | 'claude' | 'cline'>('cursor')
const customMcpToken = ref('')
const tokenAuthStyle = ref<'url' | 'header'>('url')

// 账号密码修改表单状态
const editUsername = ref('')
const editOldPassword = ref('')
const editNewPassword = ref('')
const editConfirmPassword = ref('')
const showOldPass = ref(false)
const showNewPass = ref(false)
const isUpdatingCredentials = ref(false)
const isResettingCredentials = ref(false)

// 登录账号的输入框跟着「当前账号」走（#366）：账号名只有登录之后的状态接口才会给，打开这一页时可能还没到——
// 输入框没被改过（内容仍等于上一次的当前账号）就跟着更新，免得带着默认的 admin 去「修改密码」，把管理账号悄悄改了名。
watch(
  () => authStore.currentUsername,
  (now, before) => {
    if (!editUsername.value || editUsername.value === before) editUsername.value = now
  },
)

// 凭据管理状态
const credIsEditing = ref(false)
const credEditTarget = ref<number | null>(null)
const credTargetIsEnv = ref<boolean>(false)
// 正在编辑的是 OAuth 授权创建的凭据（#286）：没有令牌与主机名、不能开归档导出，「删除」是撤销授权。
const credTargetIsOAuth = ref<boolean>(false)
const credForm = ref({
  name: '',
  host_name: '',
  note: '',
  is_active: true,
  policy: defaultPolicyForm() as PolicyForm
})
const credFormError = ref('')
// 表单很长，保存按钮在最底部：错误必须出现在按钮旁边（并滚到可见处），否则用户只会觉得「点了没反应」。
const credErrorEl = ref<HTMLElement | null>(null)
// 错误条紧挨着保存按钮行的上方。滚动时以按钮行为准：错误条出现会把按钮往下推，只让错误条可见的话，按钮可能被推出视口。
const credActionsEl = ref<HTMLElement | null>(null)
function credFail(message: string) {
  credFormError.value = message
  toast.error(message, { duration: 6000 })
  void nextTick(() => (credActionsEl.value ?? credErrorEl.value)?.scrollIntoView({ block: 'nearest', behavior: 'smooth' }))
}
// 用户动手改表单，说明已经在处理上一次的问题：旧的错误提示不再留着误导。
watch(credForm, () => { credFormError.value = '' }, { deep: true })
const credRevealedToken = ref<string | null>(null)
// 能力 URL 凭据创建 / 重新生成 / 验证密码查看后给出的完整网址。有值时横幅展示它，而不是单独的令牌。
const credRevealedUrl = ref<string | null>(null)
const credRevealedSecret = computed(() => credRevealedUrl.value ?? credRevealedToken.value)
const credCopiedId = ref<number | null>(null)

// 「查看旧令牌」：先在列表里输入 Web 密码，验证通过后复用下方的令牌横幅展示，到点自动隐藏。
// fresh = 刚创建 / 重新生成；viewed = 验证密码后查看的已有令牌（横幅文案与自动隐藏据此区分）。
const credRevealKind = ref<'fresh' | 'viewed'>('fresh')
const credRevealedName = ref('')
const credViewTarget = ref<MCPCredential | null>(null)
const credViewPassword = ref('')
const credViewBusy = ref(false)
const credViewError = ref('')
const credViewLocked = ref(false)
const credViewInput = ref<HTMLInputElement | null>(null)
const credAutoHideSeconds = REVEAL_AUTO_HIDE_MS / 1000
let credViewHideTimer: ReturnType<typeof setTimeout> | null = null

/** 清掉屏幕上的令牌明文与相关状态（含自动隐藏计时器）。 */
function credClearRevealed() {
  credRevealedToken.value = null
  credRevealedUrl.value = null
  credRevealKind.value = 'fresh'
  credRevealedName.value = ''
  if (credViewHideTimer) {
    clearTimeout(credViewHideTimer)
    credViewHideTimer = null
  }
}

onBeforeUnmount(() => {
  credClearRevealed()
  credViewPassword.value = ''
})
// 编辑已有令牌时记录服务端判定的令牌强度原因，权限页据此提示「先重新生成令牌」。
const credTokenWeakness = ref('')

const currentHost = computed(() => {
  return window.location.hostname || 'localhost'
})

const httpPort = computed(() => {
  return window.location.port || '18775'
})

const mcpHttpUrl = computed(() => {
  const base = `${window.location.protocol}//${currentHost.value}${window.location.port ? ':' + window.location.port : ''}/mcp`
  if (customMcpToken.value.trim()) {
    if (tokenAuthStyle.value === 'url') {
      return `${base}?token=${encodeURIComponent(customMcpToken.value.trim())}`
    }
  }
  return base
})

async function copyText(text: string, label: string) {
  try {
    await navigator.clipboard.writeText(text)
    toast.success(`已复制 ${label}`, { duration: 2000 })
  } catch (_) {
    const input = document.createElement('textarea')
    input.value = text
    document.body.appendChild(input)
    input.select()
    document.execCommand('copy')
    document.body.removeChild(input)
    toast.success(`已复制 ${label}`, { duration: 2000 })
  }
}

// 动态生成符合客户端规范的 MCP 配置文件片段
const clientConfigSnippet = computed(() => {
  const token = customMcpToken.value.trim()
  const isUrlAuth = tokenAuthStyle.value === 'url' || activeClientType.value === 'claude'
  const headers = (!isUrlAuth && token) ? { Authorization: `Bearer ${token}` } : undefined
  const targetUrl = isUrlAuth && token ? `${window.location.protocol}//${currentHost.value}${window.location.port ? ':' + window.location.port : ''}/mcp?token=${encodeURIComponent(token)}` : `${window.location.protocol}//${currentHost.value}${window.location.port ? ':' + window.location.port : ''}/mcp`

  if (activeClientType.value === 'cursor') {
    return JSON.stringify({
      mcpServers: {
        relaymesh: headers ? {
          url: targetUrl,
          headers: headers
        } : {
          url: targetUrl
        }
      }
    }, null, 2)
  } else if (activeClientType.value === 'claude') {
    return JSON.stringify({
      mcpServers: {
        relaymesh: {
          url: targetUrl
        }
      }
    }, null, 2)
  } else {
    return JSON.stringify({
      name: 'RelayMesh MCP Hub',
      type: 'streamable-http',
      url: targetUrl,
      headers: headers
    }, null, 2)
  }
})

function handleLogout() {
  authStore.logout()
  toast.info('已退出登录', { duration: 2000 })
}

function handleUpdateSecurity() {
  settingsStore.updateSettings({
    security: {
      ...settingsStore.settings.security
    }
  })
}

async function handleRefreshBlockedIPs() {
  await settingsStore.fetchBlockedIPs()
  toast.success('已刷新被封禁 IP 列表', { duration: 1500 })
}

async function handleUnblock(ip: string) {
  await settingsStore.unblockIP(ip)
  toast.success(`已解封 IP: ${ip}`, { duration: 2000 })
}

async function handleClearAll() {
  if (confirm('确定要清空所有被封禁的 IP 吗？')) {
    await settingsStore.clearAllBlockedIPs()
    toast.success('已清空所有封禁 IP', { duration: 2000 })
  }
}

async function handleChangeCredentials() {
  if (!editUsername.value.trim()) {
    toast.error('管理账号不能为空')
    return
  }
  if (!editNewPassword.value.trim()) {
    toast.error('新访问密码不能为空')
    return
  }
  if (editNewPassword.value.trim().length < 6) {
    toast.error('新访问密码至少需要 6 位')
    return
  }
  if (editNewPassword.value !== editConfirmPassword.value) {
    toast.error('两次输入的新密码不一致')
    return
  }

  isUpdatingCredentials.value = true
  try {
    const res = await authStore.changeCredentials(
      editUsername.value.trim(),
      editNewPassword.value.trim(),
      editOldPassword.value.trim()
    )
    if (res.success) {
      toast.success(res.message, { duration: 2500 })
      editOldPassword.value = ''
      editNewPassword.value = ''
      editConfirmPassword.value = ''
    } else {
      toast.error(res.message, { duration: 3000 })
    }
  } finally {
    isUpdatingCredentials.value = false
  }
}

async function handleResetToEnv() {
  if (!confirm('确定要将账号与密码重置回环境变量的初始配置吗？数据库保存的自定义凭据将被清除。')) {
    return
  }
  isResettingCredentials.value = true
  try {
    const res = await authStore.resetCredentials()
    if (res.success) {
      toast.success(res.message, { duration: 2500 })
      editUsername.value = authStore.currentUsername
      editOldPassword.value = ''
      editNewPassword.value = ''
      editConfirmPassword.value = ''
    } else {
      toast.error(res.message, { duration: 3000 })
    }
  } finally {
    isResettingCredentials.value = false
  }
}

onMounted(() => {
  editUsername.value = authStore.currentUsername || 'admin'
  if (authStore.isAuthenticated) {
    settingsStore.fetchBlockedIPs()
    authStore.checkAuthStatus()
    void terminalStore.loadStatus()
  }
  void credStore.fetchCredentials().then(credConsumeFocus)
})

// ─── 同一个应用的多条 OAuth 授权归拢（#294）：较早的授权默认折叠在当前行下面 ───
const credExpandedGroups = ref<ReadonlySet<string>>(new Set())
const credListRows = computed(() => planCredentialRows(credStore.credentials, credExpandedGroups.value))
function credSetGroupExpanded(key: string, expanded: boolean) {
  const next = new Set(credExpandedGroups.value)
  if (expanded) next.add(key)
  else next.delete(key)
  credExpandedGroups.value = next
}
const credGroupBusy = ref('')
async function credRevokeOlder(group: OAuthGroup) {
  if (credGroupBusy.value) return
  if (!confirm(revokeOlderConfirmText(group))) return
  credGroupBusy.value = group.key
  try {
    const { done, failed } = await credStore.removeMany(group.older.map(c => c.id))
    const text = revokeOlderResultText(group.clientName, done.length, failed.length)
    if (failed.length === 0) toast.success(text, { duration: 2500 })
    else toast.error(`${text}（${failed[0].message}）`, { duration: 4000 })
  } finally {
    credGroupBusy.value = ''
  }
}

// 从「OAuth 授权」页的授权行跳过来：列表（重新）加载出来后滚到那一条并短暂高亮（#286）。
// 目标凭据已经不在了（授权刚被撤销）就只清掉请求，不滚动。
const credFlashId = ref<number | null>(null)
let credFlashTimer: ReturnType<typeof setTimeout> | null = null
async function credConsumeFocus() {
  const id = settingsUi.focusCredentialId
  if (id === null) return
  settingsUi.clearFocusCredential()
  const target = credStore.credentials.find(c => c.id === id)
  if (!target) return
  // 目标是折叠起来的较早授权（#294）：它在凭据里、却不在渲染的行里——先展开它所在的应用，行才会出现在页面上。
  const groupKey = target.oauth?.client_key
  if (groupKey && !credListRows.value.some(r => r.cred.id === id)) credSetGroupExpanded(groupKey, true)
  await nextTick()
  document.querySelector(`[data-testid="cred-row-${id}"]`)?.scrollIntoView({ block: 'center', behavior: 'smooth' })
  credFlashId.value = id
  if (credFlashTimer) clearTimeout(credFlashTimer)
  credFlashTimer = setTimeout(() => { credFlashId.value = null }, 2500)
}
// 这个页签已经挂着（没有重新挂载）时收到定位请求：重新取一次列表再定位。
watch(() => settingsUi.focusCredentialId, id => {
  if (id !== null) void credStore.fetchCredentials().then(credConsumeFocus)
})
onBeforeUnmount(() => { if (credFlashTimer) clearTimeout(credFlashTimer) })

// ─── 凭据管理 ───

function credOpenCreate() {
  credEditTarget.value = null
  credTargetIsEnv.value = false
  credTargetIsOAuth.value = false
  credForm.value = {
    name: '',
    host_name: '',
    note: '',
    is_active: true,
    policy: defaultPolicyForm()
  }
  credTokenWeakness.value = ''
  credFormError.value = ''
  credCancelView()
  credClearRevealed()
  credIsEditing.value = true
}

function credOpenEdit(cred: MCPCredential) {
  credEditTarget.value = cred.id
  credTargetIsEnv.value = !!cred.is_env
  credTargetIsOAuth.value = isOAuthCredential(cred)
  credForm.value = {
    name: cred.name,
    host_name: cred.host_name || '',
    note: cred.note || '',
    is_active: cred.is_active,
    policy: formFromCredential(cred)
  }
  credTokenWeakness.value = cred.token_weakness || ''
  credFormError.value = ''
  credCancelView()
  credClearRevealed()
  credIsEditing.value = true
}

function credCloseEditor() {
  credIsEditing.value = false
  credEditTarget.value = null
  credTargetIsEnv.value = false
  credTargetIsOAuth.value = false
  credFormError.value = ''
  credClearRevealed()
}

async function credHandleSave() {
  credFormError.value = ''
  const { name, host_name, note, is_active, policy } = credForm.value
  if (!name.trim()) { credFail('凭据名称不能为空'); return }
  const policyError = validatePolicyForm(policy)
  if (policyError) { credFail(policyError); return }
  // 凭据类型（能力 URL / 普通）只在创建时决定，更新载荷里不带。
  const policyPayload = payloadFromForm(policy, { creating: credEditTarget.value === null })
  // 「允许整个文件系统」是高风险授权：这次保存若是把它从无效变成有效，必须刚刚重新输入过密码（服务端强制），
  // 已经解锁并不够——所以这里在发请求之前就强制弹出密码框，不白挨一次 403。
  const before = credEditTarget.value === null ? null : credStore.credentials.find(c => c.id === credEditTarget.value)
  // 保存前先拷一份权限位：store 之后可能原地更新这个对象，事后再读就看不出变化了
  const permsBefore = before ? { ...before.permissions } : null
  const wholeFsGrant = grantsWholeFs(before, policy)
  const freshOpts = { force: wholeFsGrant }
  const freshReason = '开启「允许整个文件系统」会让这把令牌读写主机上的任意文件，请重新输入登录密码确认'

  try {
    // 授予或放宽终端能力等同于授予远程执行权限：服务端要求再次验证密码时才弹出解锁，不涉及终端的令牌不受影响。
    if (credEditTarget.value !== null) {
      const id = credEditTarget.value
      // OAuth 凭据不带 host_name（连接器不属于某台机器）；其余与普通凭据一致。
      const payload = credentialUpdatePayload({ oauth: credTargetIsOAuth.value }, { name, host_name, note, is_active }, policyPayload)
      await terminalStore.freshUnlock(
        () => credStore.updateCredential(id, payload),
        wholeFsGrant ? freshReason : '修改令牌的终端、「运行预设」或「项目归档导出」授权需要再次验证密码',
        freshOpts
      )
      credCloseEditor()
      // 工具有增减时，已连着的客户端不会自动刷新工具列表：当场告诉人要重连（#306）。其它修改只弹短提示。
      if (toolSetChanged(permsBefore, policyPayload.permissions)) {
        toast.success(PERMISSION_RECONNECT_TEXT, { duration: 12000 })
      } else {
        toast.success('凭据已更新', { duration: 2000 })
      }
    } else {
      const res = await terminalStore.freshUnlock(
        () => credStore.createCredential({ name: name.trim(), host_name, note, is_active, ...policyPayload }),
        wholeFsGrant ? freshReason : '创建带终端、「运行预设」或「项目归档导出」权限的令牌需要再次验证密码',
        freshOpts
      )
      credRevealedToken.value = res.token
      credRevealedUrl.value = res.capabilityPath ? capabilityUrl(window.location.origin, res.capabilityPath) : null
      toast.success('凭据已创建', { duration: 2000 })
    }
  } catch (e: any) {
    if (e instanceof UnlockCancelled) {
      credFail('已取消解锁，这次修改没有保存。')
      return
    }
    credFail(e?.response?.data?.error || e.message || '保存失败')
  }
}

async function credHandleDelete(cred: MCPCredential) {
  // OAuth 授权创建的凭据：「删除」就是撤销授权，确认文案要把后果说清（令牌立即失效、连接器需要重新授权）。
  const oauth = isOAuthCredential(cred)
  if (!confirm(oauth ? oauthRevokeConfirmText(cred) : `确认删除凭据「${cred.name}」？此操作不可撤销。`)) return
  try {
    await credStore.deleteCredential(cred.id)
    toast.success(oauth ? oauthRevokedToast(cred) : `凭据「${cred.name}」已删除`, { duration: 2000 })
  } catch (e: any) {
    toast.error(e?.response?.data?.error || (oauth ? '撤销失败' : '删除失败'), { duration: 3000 })
  }
}

async function credHandleToggle(cred: MCPCredential) {
  try {
    // 停用只需登录（刹车）；重新启用一个带终端能力的令牌等同于放开，服务端会要求再次验证密码。
    await terminalStore.unlockOnDemand(() => credStore.toggleActive(cred.id, !cred.is_active), '启用带终端、「运行预设」或「项目归档导出」权限的令牌需要再次验证密码')
  } catch (e: any) {
    if (e instanceof UnlockCancelled) return
    toast.error(e?.response?.data?.error || '操作失败', { duration: 3000 })
  }
}

async function credHandleRegenerate(id: number) {
  const target = credStore.credentials.find(c => c.id === id)
  const prompt = target?.capability
    ? '确认重新生成能力 URL？旧网址将立即失效，使用旧网址的连接器需要换成新网址。'
    : '确认重新生成 Token？旧 Token 将立即失效，使用旧 Token 的 MCP 客户端需要更新配置。'
  if (!confirm(prompt)) return
  try {
    const res = await terminalStore.unlockOnDemand(() => credStore.regenerateToken(id), '重新生成带终端、「运行预设」或「项目归档导出」权限的令牌需要再次验证密码')
    credClearRevealed()
    credRevealedToken.value = res.token
    credRevealedUrl.value = res.capabilityPath ? capabilityUrl(window.location.origin, res.capabilityPath) : null
    toast.success('Token 已重新生成', { duration: 2000 })
  } catch (e: any) {
    if (e instanceof UnlockCancelled) return
    toast.error(e?.response?.data?.error || '重新生成失败', { duration: 3000 })
  }
}

/** 点「查看 Token」：开启了登录保护就先在行内输入 Web 密码；开放模式（没有密码可验）直接查看。 */
function credStartView(cred: MCPCredential) {
  credClearRevealed()
  credViewError.value = ''
  credViewLocked.value = false
  credViewPassword.value = ''
  credViewTarget.value = cred
  if (!authStore.authRequired) {
    void credSubmitView()
    return
  }
  void nextTick(() => credViewInput.value?.focus())
}

function credCancelView() {
  credViewTarget.value = null
  credViewPassword.value = ''
  credViewError.value = ''
  credViewLocked.value = false
}

async function credSubmitView() {
  const target = credViewTarget.value
  if (!target || credViewBusy.value || credViewLocked.value) return
  credViewBusy.value = true
  credViewError.value = ''
  try {
    const res = await credStore.revealToken(target.id, credViewPassword.value)
    credClearRevealed()
    credRevealedToken.value = res.token
    credRevealedUrl.value = res.capabilityPath ? capabilityUrl(window.location.origin, res.capabilityPath) : null
    credRevealKind.value = 'viewed'
    credRevealedName.value = target.name
    credCancelView()
    // 令牌明文只在屏幕上停留一小会儿，人走开后自动收起。
    credViewHideTimer = setTimeout(credClearRevealed, REVEAL_AUTO_HIDE_MS)
  } catch (e: unknown) {
    const info = revealErrorInfo(e)
    credViewError.value = info.message
    credViewLocked.value = info.locked
    // 无论什么原因失败，都不要把刚输入的密码留在输入框里。
    credViewPassword.value = ''
    if (info.gone) {
      credCancelView()
      toast.error(info.message, { duration: 3000 })
      void credStore.fetchCredentials()
    } else {
      void nextTick(() => credViewInput.value?.focus())
    }
  } finally {
    credViewBusy.value = false
  }
}

async function credCopyToken(token: string, id: number) {
  try {
    await navigator.clipboard.writeText(token)
    credCopiedId.value = id
    toast.success('Token 已复制', { duration: 1500 })
    setTimeout(() => { credCopiedId.value = null }, 2000)
  } catch {
    /* ignore */
  }
}

function credPermSummary(perms: MCPPermissions): string {
  const governance = GOVERNANCE_OPTIONS.filter(p => perms[p.key])
  const terminal = TERMINAL_OPTIONS.filter(p => perms[p.key])
  const launcher = LAUNCHER_OPTIONS.filter(p => perms[p.key])
  const archive = ARCHIVE_OPTIONS.filter(p => perms[p.key])
  const parts: string[] = []
  if (governance.length === GOVERNANCE_OPTIONS.length) parts.push('全部治理工具')
  else if (governance.length) parts.push(governance.map(p => p.label).join('、'))
  if (terminal.length) parts.push(terminal.map(p => p.label).join('、'))
  if (launcher.length) parts.push(launcher.map(p => p.label).join('、'))
  if (archive.length) parts.push(archive.map(p => p.label).join('、'))
  return parts.length ? parts.join(' + ') : '无权限'
}

// 「项目归档导出」令牌的范围摘要：项目名来自项目页同一个 store（没加载出来时退回「项目#编号」）。
function credArchiveSummary(cred: MCPCredential): string {
  return archiveScopeSummary(cred, id => projectStore.list.find(p => p.id === id)?.name ?? `项目#${id}`)
}

// 有令牌带着「项目归档导出」时才去拉项目列表（只为把编号显示成名字），不带的话设置页不多发一个请求。
watch(
  () => credStore.credentials.some(c => !!c.permissions.archive),
  has => {
    if (has && !projectStore.loaded && !projectStore.loading) void projectStore.loadList()
  },
  { immediate: true }
)

function credExpiryInfo(cred: MCPCredential): { text: string; expired: boolean } | null {
  if (!cred.expires_at) return null
  const t = Date.parse(cred.expires_at)
  if (!Number.isFinite(t)) return null
  const expired = t <= Date.now()
  return { text: expired ? '已过期' : `${new Date(t).toLocaleString('zh-CN', { hour12: false })} 到期`, expired }
}

function credTerminalSummary(cred: MCPCredential): string {
  if (!cred.permissions.terminal && !cred.permissions.terminal_files) return ''
  const hosts = cred.terminal_hosts ?? []
  const hostText = hosts.includes('*') ? '全部主机' : hosts.length ? `${hosts.length} 台主机` : '未选择主机'
  const compat = cred.permissions.terminal && cred.permissions.terminal_compat ? ' · ExecMesh 兼容命名' : ''
  const scope = fileScopeSummary(cred)
  const files = scope ? ` · ${scope}` : ''
  return `${hostText} · ${modeCapLabel(cred.terminal_mode_cap)}${compat}${files}`
}
</script>

<template>
  <div class="w-full space-y-4 pb-4">
    <!-- 1. Web 界面访问安全模式 -->
    <div class="p-3.5 rounded-xs border border-border/80 bg-card/40 space-y-3">
      <div class="flex items-center justify-between border-b border-border/60 pb-2.5">
        <div class="flex items-center gap-2">
          <Shield class="w-4 h-4 text-foreground shrink-0" />
          <div>
            <h3 class="font-bold text-xs sm:text-sm text-foreground tracking-tight">Web 界面访问安全认证</h3>
            <p class="text-[10px] text-muted-foreground font-sans mt-0.5">
              单用户免注册极简认证模型：满足局域网及公网云端私有化部署防护
            </p>
          </div>
        </div>
      </div>

      <div class="space-y-2.5 pt-1">
        <div class="p-2.5 rounded-xs border border-border/60 bg-background flex flex-col sm:flex-row sm:items-center justify-between gap-3">
          <div class="space-y-0.5">
            <span class="text-xs font-bold text-foreground">Web 界面访问状态</span>
            <p class="text-[10px] text-muted-foreground font-sans">
              <span v-if="authStore.authRequired">
                已启用访问账号密码强鉴权保护；公网环境下所有 Web API 与 SSE 事件流均需认证。
              </span>
              <span v-else>
                当前处于免密私有直连模式；如需公网暴露请配置环境变量 <code class="text-primary font-mono font-bold">RELAYMESH_WEB_PASSWORD</code> 开启密码鉴权。
              </span>
            </p>
          </div>
          <div class="flex items-center gap-2 shrink-0 self-start sm:self-center">
            <span 
              v-if="authStore.authRequired"
              class="px-2 py-0.5 text-[10px] font-mono rounded-2xs bg-primary/10 text-primary border border-primary/20 flex items-center gap-1"
            >
              <ShieldCheck class="w-3 h-3" />
              <span>密码保护中</span>
            </span>
            <span 
              v-else
              class="px-2 py-0.5 text-[10px] font-mono rounded-2xs bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 border border-emerald-500/20 flex items-center gap-1"
            >
              <span>● 免密私有直连</span>
            </span>

            <Button
              v-if="authStore.authRequired && authStore.isAuthenticated"
              variant="outline"
              size="sm"
              class="h-6 text-[10px] px-2 text-destructive border-destructive/30 hover:bg-destructive/10 cursor-pointer"
              @click="handleLogout"
            >
              <LogOut class="w-2.5 h-2.5 mr-1" />
              <span>退出登录</span>
            </Button>
          </div>
        </div>
      </div>
    </div>

    <!-- 2. 管理账号与访问密码修改 (Credentials Management) -->
    <div v-if="authStore.authRequired" class="p-3.5 rounded-xs border border-border/80 bg-card/40 space-y-3">
      <div class="flex items-center justify-between border-b border-border/60 pb-2.5">
        <div class="flex items-center gap-2">
          <KeyRound class="w-4 h-4 text-primary shrink-0" />
          <div>
            <div class="flex items-center gap-2">
              <h3 class="font-bold text-xs sm:text-sm text-foreground tracking-tight">修改管理账号与访问密码</h3>
              <span 
                v-if="authStore.isCustomized"
                class="px-1.5 py-0.2 text-[9px] font-mono rounded-2xs bg-primary/10 text-primary border border-primary/20"
              >
                已自定义覆盖
              </span>
              <span 
                v-else
                class="px-1.5 py-0.2 text-[9px] font-mono rounded-2xs bg-muted text-muted-foreground border border-border/60"
              >
                环境变量默认
              </span>
            </div>
            <p class="text-[10px] text-muted-foreground font-sans mt-0.5">
              修改后凭据将持久化存入 SQLite 数据库；亦可在服务器执行 <code class="text-foreground font-mono">./relaymesh reset-auth</code> 重置为环境变量
            </p>
          </div>
        </div>

        <Button
          v-if="authStore.isCustomized"
          variant="outline"
          size="sm"
          class="h-6 text-[10px] font-mono px-2 text-muted-foreground hover:text-foreground cursor-pointer border-border/80"
          :disabled="isResettingCredentials"
          @click="handleResetToEnv"
        >
          <RotateCcw class="w-3 h-3 mr-1" />
          <span>重置为环境变量</span>
        </Button>
      </div>

      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3 pt-1">
        <!-- 账号 -->
        <div class="p-2.5 rounded-xs border border-border/60 bg-background space-y-1.5">
          <label class="text-xs font-bold text-foreground flex items-center gap-1.5">
            <User class="w-3.5 h-3.5 text-muted-foreground" />
            <span>登录账号 (Username)</span>
          </label>
          <input
            type="text"
            v-model="editUsername"
            placeholder="输入管理账号..."
            class="w-full h-8 px-2.5 rounded-xs bg-card border border-border/80 focus:border-primary focus:outline-none text-xs text-foreground placeholder:text-muted-foreground/60 transition-colors"
          />
        </div>

        <!-- 当前旧密码 (验证用) -->
        <div class="p-2.5 rounded-xs border border-border/60 bg-background space-y-1.5">
          <label class="text-xs font-bold text-foreground flex items-center justify-between">
            <span class="flex items-center gap-1.5">
              <Lock class="w-3.5 h-3.5 text-muted-foreground" />
              <span>当前原密码 (Old Password)</span>
            </span>
          </label>
          <div class="relative flex items-center">
            <input
              :type="showOldPass ? 'text' : 'password'"
              v-model="editOldPassword"
              placeholder="请输入当前生效的密码以验证身份..."
              class="w-full h-8 px-2.5 pr-8 rounded-xs bg-card border border-border/80 focus:border-primary focus:outline-none text-xs text-foreground placeholder:text-muted-foreground/60 transition-colors"
            />
            <button
              type="button"
              class="absolute right-2 text-muted-foreground hover:text-foreground transition-colors cursor-pointer"
              @click="showOldPass = !showOldPass"
            >
              <EyeOff v-if="showOldPass" class="w-3.5 h-3.5" />
              <Eye v-else class="w-3.5 h-3.5" />
            </button>
          </div>
        </div>

        <!-- 新密码 -->
        <div class="p-2.5 rounded-xs border border-border/60 bg-background space-y-1.5">
          <label class="text-xs font-bold text-foreground flex items-center justify-between">
            <span class="flex items-center gap-1.5">
              <KeyRound class="w-3.5 h-3.5 text-muted-foreground" />
              <span>新访问密码 (New Password)</span>
            </span>
            <span class="text-[10px] text-muted-foreground font-mono">至少 6 位</span>
          </label>
          <div class="relative flex items-center">
            <input
              :type="showNewPass ? 'text' : 'password'"
              v-model="editNewPassword"
              placeholder="输入新访问密码..."
              class="w-full h-8 px-2.5 pr-8 rounded-xs bg-card border border-border/80 focus:border-primary focus:outline-none text-xs text-foreground placeholder:text-muted-foreground/60 transition-colors"
            />
            <button
              type="button"
              class="absolute right-2 text-muted-foreground hover:text-foreground transition-colors cursor-pointer"
              @click="showNewPass = !showNewPass"
            >
              <EyeOff v-if="showNewPass" class="w-3.5 h-3.5" />
              <Eye v-else class="w-3.5 h-3.5" />
            </button>
          </div>
        </div>

        <!-- 确认新密码 -->
        <div class="p-2.5 rounded-xs border border-border/60 bg-background space-y-1.5">
          <label class="text-xs font-bold text-foreground flex items-center gap-1.5">
            <CheckCircle2 class="w-3.5 h-3.5 text-muted-foreground" />
            <span>确认新密码 (Confirm)</span>
          </label>
          <input
            type="password"
            v-model="editConfirmPassword"
            placeholder="再次输入新访问密码..."
            class="w-full h-8 px-2.5 rounded-xs bg-card border border-border/80 focus:border-primary focus:outline-none text-xs text-foreground placeholder:text-muted-foreground/60 transition-colors"
          />
        </div>
      </div>

      <div class="flex justify-end pt-1">
        <Button
          variant="default"
          size="sm"
          class="h-7 text-xs font-medium px-4 cursor-pointer"
          :disabled="isUpdatingCredentials || !editUsername.trim() || !editNewPassword.trim() || !editOldPassword.trim()"
          @click="handleChangeCredentials"
        >
          <Save class="w-3 h-3 mr-1.5" />
          <span>{{ isUpdatingCredentials ? '正在更新...' : '保存新账号与密码' }}</span>
        </Button>
      </div>
    </div>

    <!-- 2.5 远程终端访问条件 -->
    <div class="p-3.5 rounded-xs border border-border/80 bg-card/40 space-y-3">
      <div class="flex items-center justify-between border-b border-border/60 pb-2.5">
        <div class="flex items-center gap-2">
          <SquareTerminal class="w-4 h-4 text-foreground shrink-0" />
          <div>
            <h3 class="font-bold text-xs sm:text-sm text-foreground tracking-tight">远程终端</h3>
            <p class="text-[10px] text-muted-foreground font-sans mt-0.5">
              在已接入的主机上打开持久终端；必须设置登录密码才会启用
            </p>
          </div>
        </div>
      </div>

      <div class="p-2.5 rounded-xs border border-border/60 bg-background flex flex-col sm:flex-row sm:items-center justify-between gap-3">
        <div class="space-y-0.5 min-w-0">
          <span class="text-xs font-bold text-foreground">
            {{ terminalStore.status === null ? '正在读取终端状态…' : terminalStore.gateOpen ? '终端已启用' : terminalGate.title }}
          </span>
          <p class="text-[10px] text-muted-foreground font-sans leading-relaxed">
            <template v-if="terminalStore.status === null">{{ terminalStore.statusError || '请稍候' }}</template>
            <template v-else-if="terminalStore.gateOpen">已满足启用条件：登录密码与令牌签名密钥均合格。主机的启用、会话创建与连接都需要再次输入密码解锁，并会记入审计日志。</template>
            <template v-else>{{ terminalGate.body }}</template>
          </p>
        </div>
        <div class="flex items-center gap-2 shrink-0 self-start sm:self-center">
          <span
            v-if="terminalStore.status !== null"
            class="px-2 py-0.5 text-[10px] font-mono rounded-2xs border flex items-center gap-1"
            :class="terminalStore.gateOpen ? 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 border-emerald-500/20' : 'bg-amber-500/10 text-amber-600 dark:text-amber-400 border-amber-500/20'"
          >
            {{ terminalStore.gateOpen ? '● 可用' : '未启用' }}
          </span>
          <Button
            v-if="terminalStore.gateOpen"
            variant="outline"
            size="sm"
            class="h-6 text-[10px] px-2 cursor-pointer"
            @click="openTerminalPage"
          >
            <SquareTerminal class="w-2.5 h-2.5 mr-1" />
            <span>打开终端</span>
          </Button>
        </div>
      </div>
    </div>

    <!-- 3. 防暴力破解与 IP 锁定防护 (Brute-force Protection) -->
    <div class="p-3.5 rounded-xs border border-border/80 bg-card/40 space-y-3">
      <div class="flex items-center justify-between border-b border-border/60 pb-2.5">
        <div class="flex items-center gap-2">
          <Flame class="w-4 h-4 text-orange-500 shrink-0" />
          <div>
            <h3 class="font-bold text-xs sm:text-sm text-foreground tracking-tight">反暴力破解与 IP 封禁防护 (Brute-force Shield)</h3>
            <p class="text-[10px] text-muted-foreground font-sans mt-0.5">
              内存级原子限流器：对频繁错误尝试的客户端 IP 施加自动阶梯式安全锁定
            </p>
          </div>
        </div>

        <label class="flex items-center gap-2 cursor-pointer select-none">
          <span class="text-xs font-mono font-medium text-foreground">
            {{ settingsStore.settings.security?.bruteForceProtection ? '已启用防护' : '已关闭' }}
          </span>
          <input
            type="checkbox"
            v-model="settingsStore.settings.security.bruteForceProtection"
            @change="handleUpdateSecurity"
            class="rounded-2xs accent-primary w-4 h-4 cursor-pointer"
          />
        </label>
      </div>

      <div class="space-y-3 pt-1">
        <!-- 阈值调节 -->
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div class="p-2.5 rounded-xs border border-border/60 bg-background space-y-1.5">
            <div class="flex items-center justify-between">
              <label class="text-xs font-bold text-foreground">最大失败重试阈值</label>
              <span class="text-xs font-mono font-bold text-primary">{{ settingsStore.settings.security.maxFailedAttempts }} 次</span>
            </div>
            <p class="text-[10px] text-muted-foreground">连续登录失败达到此次数后自动封禁</p>
            <input
              type="range"
              min="3"
              max="20"
              step="1"
              v-model.number="settingsStore.settings.security.maxFailedAttempts"
              @change="handleUpdateSecurity"
              class="w-full accent-primary cursor-pointer h-1.5 bg-muted rounded-full"
            />
          </div>

          <div class="p-2.5 rounded-xs border border-border/60 bg-background space-y-1.5">
            <div class="flex items-center justify-between">
              <label class="text-xs font-bold text-foreground">封禁持续时长 (Lockout)</label>
              <span class="text-xs font-mono font-bold text-primary">{{ settingsStore.settings.security.lockoutMinutes }} 分钟</span>
            </div>
            <p class="text-[10px] text-muted-foreground">锁定期间拒绝该 IP 的一切认证请求</p>
            <input
              type="range"
              min="5"
              max="120"
              step="5"
              v-model.number="settingsStore.settings.security.lockoutMinutes"
              @change="handleUpdateSecurity"
              class="w-full accent-primary cursor-pointer h-1.5 bg-muted rounded-full"
            />
          </div>
        </div>

        <!-- 当前被封禁 IP 列表与解封管理 -->
        <div class="p-2.5 rounded-xs border border-border/60 bg-background space-y-2">
          <div class="flex items-center justify-between">
            <div class="flex items-center gap-1.5">
              <ShieldAlert class="w-3.5 h-3.5 text-destructive" />
              <span class="text-xs font-bold text-foreground">当前锁定 IP 列表</span>
              <span class="text-[10px] font-mono px-1.5 py-0.2 rounded-2xs bg-muted text-muted-foreground">
                {{ settingsStore.blockedIPs.length }} 个 IP
              </span>
            </div>
            <div class="flex items-center gap-2">
              <Button
                variant="ghost"
                size="sm"
                class="h-6 text-[10px] font-mono px-2 text-muted-foreground hover:text-foreground cursor-pointer"
                :disabled="settingsStore.isLoadingBlockedIPs"
                @click="handleRefreshBlockedIPs"
              >
                <RefreshCw class="w-3 h-3 mr-1" :class="{ 'animate-spin': settingsStore.isLoadingBlockedIPs }" />
                <span>刷新</span>
              </Button>
              <Button
                v-if="settingsStore.blockedIPs.length > 0"
                variant="outline"
                size="sm"
                class="h-6 text-[10px] font-mono px-2 text-destructive border-destructive/40 hover:bg-destructive/10 cursor-pointer"
                @click="handleClearAll"
              >
                <span>一键解封全部</span>
              </Button>
            </div>
          </div>

          <!-- 列表内容 -->
          <div v-if="settingsStore.blockedIPs.length > 0" class="divide-y divide-border/60 border border-border/70 rounded-xs bg-card/60 overflow-hidden">
            <div
              v-for="item in settingsStore.blockedIPs"
              :key="item.ip"
              class="p-2 flex items-center justify-between gap-2 text-xs font-mono"
            >
              <div class="flex items-center gap-2 min-w-0">
                <span class="font-bold text-foreground">{{ item.ip }}</span>
                <span class="text-[10px] text-destructive bg-destructive/10 px-1.5 py-0.5 rounded-2xs border border-destructive/20">
                  失败 {{ item.failed_count }} 次
                </span>
                <span class="text-[10px] text-muted-foreground hidden sm:inline">
                  剩余锁定: {{ Math.ceil(item.remaining_seconds / 60) }} 分钟
                </span>
              </div>
              <Button
                variant="outline"
                size="sm"
                class="h-5 text-[10px] px-2 text-foreground hover:bg-muted border-border cursor-pointer shrink-0"
                @click="handleUnblock(item.ip)"
              >
                <Unlock class="w-2.5 h-2.5 mr-1 text-emerald-500" />
                <span>立即解封</span>
              </Button>
            </div>
          </div>
          <div v-else class="text-center py-4 text-[11px] text-muted-foreground font-mono bg-card/30 rounded-xs border border-dashed border-border/60">
            暂无被封禁的 IP，系统运行良好
          </div>
        </div>
      </div>
    </div>

    <!-- 4. MCP 服务端点与协议分流 -->
    <div class="p-3.5 rounded-xs border border-border/80 bg-card/40 space-y-3">
      <div class="flex items-center justify-between border-b border-border/60 pb-2.5">
        <div class="flex items-center gap-2">
          <Key class="w-4 h-4 text-foreground shrink-0" />
          <div>
            <h3 class="font-bold text-xs sm:text-sm text-foreground tracking-tight">MCP 服务端点与凭据安全</h3>
            <p class="text-[10px] text-muted-foreground font-sans mt-0.5">
              为 AI 客户端（Cursor / Claude / Codex）提供标准 Streamable HTTP MCP 协议接口
            </p>
          </div>
        </div>
      </div>

      <div class="space-y-2.5 pt-1">
        <!-- MCP HTTP Endpoint -->
        <div class="p-2.5 rounded-xs border border-border/60 bg-background flex items-center justify-between gap-2">
          <div class="min-w-0 space-y-0.5">
            <span class="text-[10px] text-muted-foreground uppercase font-bold tracking-wider">MCP HTTP 端点 (推荐客户端配置)</span>
            <div class="text-xs font-mono text-foreground truncate select-all">
              {{ mcpHttpUrl }}
            </div>
          </div>
          <Button
            variant="ghost"
            size="sm"
            class="h-7 text-xs font-mono px-2.5 shrink-0 border border-border/80 hover:bg-muted cursor-pointer"
            @click="copyText(mcpHttpUrl, 'MCP HTTP 端点')"
          >
            <Copy class="w-3 h-3 mr-1" />
            <span>复制端点</span>
          </Button>
        </div>

        <!-- MCP Token Optional Input for Snippets -->
        <div class="p-2.5 rounded-xs border border-border/60 bg-background space-y-2">
          <div class="flex items-center justify-between">
            <label class="text-[11px] font-bold text-foreground flex items-center gap-1.5">
              <Lock class="w-3.5 h-3.5 text-muted-foreground" />
              <span>MCP 访问凭据 (Token) 配置助手</span>
            </label>
            <div class="flex items-center gap-3 text-[10px] text-muted-foreground">
              <span>鉴权形式：</span>
              <label class="flex items-center gap-1 cursor-pointer select-none text-foreground font-mono">
                <input type="radio" value="url" v-model="tokenAuthStyle" class="accent-primary" />
                <span>URL 嵌入 (?token=xxx) [推荐·全客户端兼容]</span>
              </label>
              <label class="flex items-center gap-1 cursor-pointer select-none text-muted-foreground hover:text-foreground font-mono">
                <input type="radio" value="header" v-model="tokenAuthStyle" class="accent-primary" />
                <span>HTTP Header (Bearer)</span>
              </label>
            </div>
          </div>
          <div class="flex items-center gap-2">
            <input
              type="text"
              v-model="customMcpToken"
              placeholder="如需生成带 Token 的配置，请在此输入 Token..."
              class="flex-1 h-7 px-2.5 rounded-xs bg-card border border-border/80 focus:border-primary focus:outline-none text-xs text-foreground placeholder:text-muted-foreground/60 transition-colors"
            />
          </div>
        </div>
      </div>
    </div>

    <!-- 5. MCP 凭据管理 (Credential Management) -->
    <div class="p-3.5 rounded-xs border border-border/80 bg-card/40 space-y-3">
      <div class="flex items-center justify-between border-b border-border/60 pb-2.5">
        <div class="flex items-center gap-2">
          <KeyRound class="w-4 h-4 text-foreground shrink-0" />
          <div>
            <h3 class="font-bold text-xs sm:text-sm text-foreground tracking-tight">MCP 凭据管理</h3>
            <p class="text-[10px] text-muted-foreground font-sans mt-0.5">
              为 AI 客户端分发独立 Token，每条凭据可绑定主机名（<code class="text-primary/80">host_name</code>）和细粒度权限。
              MCP 令牌只用于 <code class="text-primary/80">/mcp</code> 端点，不能访问 Web 管理接口；令牌分 RelayMesh（默认）、ExecMesh（只含终端执行）与自定义三档。
            </p>
            <p class="text-[10px] text-muted-foreground font-sans mt-0.5" data-testid="security-to-oauth-note">
              用 ChatGPT / Claude 的「添加自定义连接器」接入、不想手动复制令牌？去
              <button type="button" class="underline underline-offset-2 hover:text-foreground cursor-pointer" data-testid="security-to-oauth" @click="settingsUi.select('oauth')">「OAuth 授权」页</button>。
              通过 OAuth 授权的连接器也会列在下面（带「OAuth」标记）：它们的权限、主机、有效期、来源限制和启停都在这里改，连接器下一次调用就生效；它们没有令牌可看，「撤销授权」代替删除。
            </p>
          </div>
        </div>
        <button
          v-if="!credIsEditing"
          type="button"
          class="flex items-center gap-1.5 px-2.5 py-1 rounded-xs text-[10px] font-mono bg-primary text-primary-foreground hover:bg-primary/90 transition-colors cursor-pointer"
          @click="credOpenCreate"
        >
          <Plus class="w-3 h-3" />
          <span>新建凭据</span>
        </button>
      </div>

      <div class="space-y-2.5 pt-1">
        <!-- Token Reveal Banner -->
        <div v-if="credRevealedToken && credIsEditing" class="p-3 rounded-xs border border-primary/40 bg-primary/5 space-y-2">
          <div class="flex items-center gap-2">
            <Eye class="w-3.5 h-3.5 text-primary" />
            <span class="text-xs font-mono font-bold text-primary" data-testid="reveal-title">{{ credRevealedUrl ? '能力 URL 已生成 — 请立即复制；之后也可在验证 Web 密码后重新查看' : 'Token 已生成 — 请立即复制；之后也可在验证 Web 密码后重新查看' }}</span>
          </div>
          <div class="flex items-center gap-2 bg-card p-2 rounded-xs border border-border/80">
            <code class="flex-1 text-xs font-mono text-foreground break-all select-all" data-testid="reveal-secret">{{ credRevealedSecret }}</code>
            <button
              type="button"
              class="shrink-0 p-1.5 rounded-sm hover:bg-muted cursor-pointer"
              title="复制"
              data-testid="reveal-copy"
              @click="credCopyToken(credRevealedSecret!, 0)"
            >
              <Copy class="w-3.5 h-3.5" :class="credCopiedId === 0 ? 'text-primary' : 'text-muted-foreground'" />
            </button>
          </div>
          <p v-if="credRevealedUrl" class="text-[10px] text-amber-600 dark:text-amber-400 font-sans leading-relaxed" data-testid="reveal-url-hint">
            把这个完整网址填进连接器，不要贴进聊天或工单。网址以当前访问地址生成；如果连接器需要公网 HTTPS 地址，把前缀换成对外域名即可，
            后面的 /mcp/c/… 保持不变。泄露后在列表里删除或重新生成，旧网址立即失效。
          </p>
          <button
            type="button"
            class="px-3 py-1.5 rounded-xs text-xs font-mono bg-primary text-primary-foreground hover:bg-primary/90 transition-colors cursor-pointer"
            @click="credCloseEditor"
          >完成</button>
        </div>

        <!-- Editor -->
        <div v-if="credIsEditing && !credRevealedToken" class="p-3 rounded-xs border border-primary/30 bg-card/80 space-y-2.5">
          <div class="flex items-center justify-between border-b border-border/70 pb-2">
            <span class="font-mono font-bold text-xs text-foreground">{{ credEditTarget !== null ? '编辑凭据' : '新建凭据' }}</span>
            <button type="button" class="p-1 rounded-sm hover:bg-muted cursor-pointer" @click="credCloseEditor">
              <X class="w-3.5 h-3.5 text-muted-foreground" />
            </button>
          </div>

          <div v-if="credTargetIsEnv" class="p-2.5 rounded-xs bg-primary/10 border border-primary/30 text-[11px] font-mono text-primary flex items-start gap-2">
            <Info class="w-3.5 h-3.5 mt-0.5 shrink-0" />
            <span>此凭据来自环境变量 RELAYMESH_MCP_TOKEN。可在此自定义名称、主机名、权限及启停状态；Token 自身受环境只读保护。</span>
          </div>

          <div v-if="credTargetIsOAuth" class="p-2.5 rounded-xs bg-primary/10 border border-primary/30 text-[11px] font-sans text-primary flex items-start gap-2" data-testid="cred-oauth-notice">
            <KeyRound class="w-3.5 h-3.5 mt-0.5 shrink-0" />
            <span>{{ OAUTH_EDIT_NOTICE }}</span>
          </div>

          <div class="grid gap-2.5">
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
              <div>
                <label class="block text-[10px] text-muted-foreground font-mono mb-1">凭据名称</label>
                <input
                  v-model="credForm.name"
                  type="text"
                  class="w-full h-8 text-xs font-mono px-2.5 rounded-xs bg-background border border-border/80 focus:border-primary focus:outline-none transition-colors text-foreground placeholder:text-muted-foreground/50"
                  placeholder="wsl-cursor"
                  maxlength="128"
                />
              </div>
              <div v-if="!credTargetIsOAuth">
                <label class="block text-[10px] text-muted-foreground font-mono mb-1">绑定主机名 <span class="text-muted-foreground/60">(可选, P2)</span></label>
                <input
                  v-model="credForm.host_name"
                  type="text"
                  class="w-full h-8 text-xs font-mono px-2.5 rounded-xs bg-background border border-border/80 focus:border-primary focus:outline-none transition-colors text-foreground placeholder:text-muted-foreground/50"
                  placeholder="wsl"
                  maxlength="128"
                />
              </div>
            </div>
            <div>
              <label class="block text-[10px] text-muted-foreground font-mono mb-1">备注 <span class="text-muted-foreground/60">(可选)</span></label>
              <input
                v-model="credForm.note"
                type="text"
                class="w-full h-8 text-xs font-mono px-2.5 rounded-xs bg-background border border-border/80 focus:border-primary focus:outline-none transition-colors text-foreground placeholder:text-muted-foreground/50"
                placeholder="WSL 上的 Cursor IDE"
                maxlength="512"
              />
            </div>

            <CredentialPolicyEditor v-model="credForm.policy" :token-weakness="credTokenWeakness" :is-new="credEditTarget === null" :oauth="credTargetIsOAuth" />

            <div class="flex items-center gap-2">
              <button type="button" class="p-0.5 rounded-sm cursor-pointer" @click="credForm.is_active = !credForm.is_active">
                <component
                  :is="credForm.is_active ? ToggleRight : ToggleLeft"
                  class="w-5 h-5 transition-colors"
                  :class="credForm.is_active ? 'text-primary' : 'text-muted-foreground'"
                />
              </button>
              <span class="text-xs font-mono" :class="credForm.is_active ? 'text-foreground' : 'text-muted-foreground'">
                {{ credForm.is_active ? '启用' : '已禁用（Token 将被拒绝）' }}
              </span>
            </div>
          </div>

          <div
            v-if="credFormError"
            ref="credErrorEl"
            class="flex items-start gap-1.5 rounded-xs border border-destructive/40 bg-destructive/10 px-2.5 py-2 text-xs text-destructive font-mono leading-relaxed"
            role="alert"
            data-testid="cred-form-error"
          >
            <AlertCircle class="w-3.5 h-3.5 shrink-0 mt-0.5" />
            <span class="min-w-0 break-words">{{ credFormError }}</span>
          </div>

          <div ref="credActionsEl" class="flex items-center justify-end gap-2 pt-2 border-t border-border/70">
            <button
              type="button"
              class="px-3 py-1.5 rounded-xs text-xs font-mono text-muted-foreground hover:text-foreground hover:bg-muted transition-colors cursor-pointer"
              @click="credCloseEditor"
            >取消</button>
            <button
              type="button"
              class="flex items-center gap-1.5 px-3 py-1.5 rounded-xs text-xs font-mono bg-primary text-primary-foreground hover:bg-primary/90 transition-colors cursor-pointer"
              data-testid="cred-save"
              @click="credHandleSave"
            >
              <Check class="w-3 h-3" />
              <span>{{ credEditTarget !== null ? '保存' : '创建并生成 Token' }}</span>
            </button>
          </div>
        </div>

        <!-- Credentials List -->
        <div v-if="credStore.credentials.length === 0 && !credIsEditing" class="p-4 text-center text-[11px] text-muted-foreground font-mono border border-dashed border-border/60 rounded-xs bg-card/30">
          暂无凭据，所有 MCP 请求以开放模式运行
        </div>

        <div v-else-if="!credIsEditing || (credIsEditing && credRevealedToken)" class="divide-y divide-border/60 border border-border/70 rounded-xs bg-card/60 overflow-hidden" data-testid="cred-list">
          <!-- #294：同一个应用的多条 OAuth 授权归拢——当前行带一条说明条，较早的授权默认折叠、展开后缩进显示；外层 div 让 divide-y 仍按「一项」分隔 -->
          <div v-for="{ cred, role, group, expanded } in credListRows" :key="cred.id" :data-testid="`cred-item-${cred.id}`" :data-role="role">
          <div
            class="flex items-start gap-3 p-2.5 hover:bg-card/80 transition-colors group"
            :class="[credFlashId === cred.id ? 'bg-primary/10 ring-1 ring-inset ring-primary/40' : '', role === 'older' ? 'border-l-2 border-l-sky-500/40 bg-muted/20 pl-5' : '']"
            :data-testid="`cred-row-${cred.id}`"
          >
            <button
              type="button"
              class="mt-0.5 p-0.5 rounded-sm cursor-pointer shrink-0"
              :title="cred.is_active ? '点击禁用' : '点击启用'"
              @click="credHandleToggle(cred)"
            >
              <component
                :is="cred.is_active ? ToggleRight : ToggleLeft"
                class="w-5 h-5 transition-colors"
                :class="cred.is_active ? 'text-primary' : 'text-muted-foreground/50'"
              />
            </button>

            <div class="flex-1 min-w-0">
              <div class="flex items-center gap-2 flex-wrap">
                <span class="font-mono font-bold text-xs text-foreground">{{ cred.name }}</span>
                <span
                  v-if="cred.tier"
                  class="text-[9px] px-1.5 py-0.5 rounded-xs font-mono font-medium shrink-0"
                  :class="cred.tier === 'execmesh' ? 'bg-amber-500/10 text-amber-500 border border-amber-500/30' : cred.tier === 'hybrid' ? 'bg-violet-500/10 text-violet-400 border border-violet-500/30' : 'bg-muted text-muted-foreground border border-border/60'"
                  :data-testid="`tier-${cred.id}`"
                >{{ tierLabel(cred.tier) }}</span>
                <span
                  v-if="cred.capability"
                  class="text-[9px] px-1.5 py-0.5 rounded-xs bg-amber-500/10 text-amber-500 border border-amber-500/30 font-mono font-medium shrink-0"
                  title="令牌写在专用网址 /mcp/c/… 里，只对这个网址有效；创建 / 重新生成时显示完整网址，之后可点眼睛图标、再次验证 Web 密码后重新查看"
                  :data-testid="`capability-badge-${cred.id}`"
                >能力 URL</span>
                <span
                  v-if="cred.is_env"
                  class="text-[9px] px-1.5 py-0.5 rounded-xs bg-primary/10 text-primary border border-primary/20 font-mono font-medium shrink-0"
                >ENV</span>
                <span
                  v-if="cred.oauth"
                  class="text-[9px] px-1.5 py-0.5 rounded-xs bg-sky-500/10 text-sky-400 border border-sky-500/30 font-mono font-medium shrink-0"
                  title="连接器经 OAuth 授权创建的凭据：权限、主机、有效期、来源限制和启停在这里改，连接器下一次调用就生效；令牌由连接器自己持有"
                  :data-testid="`oauth-badge-${cred.id}`"
                >OAuth</span>
                <span
                  v-if="role === 'older' && group"
                  class="text-[9px] px-1.5 py-0.5 rounded-xs bg-muted text-muted-foreground border border-border/60 font-mono font-medium shrink-0"
                  title="同一个应用后来又有了新的授权；连接器现在用的是当前那一条，这一条留着没撤销"
                  :data-testid="`oauth-older-badge-${cred.id}`"
                >{{ olderBadgeText(group) }}</span>
                <span
                  v-if="group && idleBadgeText(cred)"
                  class="text-[9px] px-1.5 py-0.5 rounded-full bg-amber-500/10 text-amber-500 font-mono shrink-0"
                  title="这条授权最近没有被使用过"
                  :data-testid="`oauth-idle-badge-${cred.id}`"
                >{{ idleBadgeText(cred) }}</span>
                <span
                  v-if="cred.host_name"
                  class="text-[9px] px-1.5 py-0.5 rounded-full bg-blue-500/10 text-blue-400 font-mono font-medium"
                >{{ cred.host_name }}</span>
                <span
                  v-if="!cred.is_active"
                  class="text-[9px] px-1.5 py-0.5 rounded-full bg-destructive/10 text-destructive font-mono font-medium"
                >disabled</span>
              </div>
              <div v-if="cred.oauth" class="mt-0.5 space-y-0.5" :data-testid="`oauth-source-${cred.id}`">
                <p class="text-[10px] font-sans text-muted-foreground">{{ oauthSourceText(cred.oauth) }}</p>
                <p v-if="oauthRenewalText(cred.oauth)" class="text-[10px] font-sans text-muted-foreground/70">{{ oauthRenewalText(cred.oauth) }}</p>
                <p v-if="!cred.is_active" class="text-[10px] font-sans text-amber-500/80" :data-testid="`oauth-disabled-note-${cred.id}`">
                  已停用：连接器的调用会被拒绝，授权仍然保留；重新启用后连接器无需重新授权即可继续使用。
                </p>
              </div>
              <div v-else class="flex items-center gap-2 mt-0.5">
                <code class="text-[10px] font-mono text-muted-foreground">{{ cred.token }}</code>
              </div>
              <p class="text-[10px] text-muted-foreground/70 font-mono mt-0.5">{{ credPermSummary(cred.permissions) }}</p>
              <p v-if="credTerminalSummary(cred)" class="text-[10px] text-amber-500/80 font-mono mt-0.5">终端：{{ credTerminalSummary(cred) }}</p>
              <p v-if="credArchiveSummary(cred)" class="text-[10px] text-amber-500/80 font-mono mt-0.5" data-testid="cred-archive-note">{{ credArchiveSummary(cred) }}</p>
              <p v-if="cred.permissions.launcher" class="text-[10px] text-amber-500/80 font-mono mt-0.5" data-testid="cred-launcher-note">
                运行预设：只对项目页「任务管理」里勾选的管理 Agent 生效，只能运行本项目已有的预设
              </p>
              <div class="flex items-center gap-2 flex-wrap mt-0.5">
                <span
                  v-if="hasWholeFs(cred)"
                  class="inline-flex items-center gap-1 text-[9px] px-1.5 py-0.5 rounded-full bg-destructive/10 text-destructive font-mono font-medium"
                  title="这把令牌可以读写主机上 Agent 账户权限内的任意文件，不受目录限制；每次文件操作都会写入审计"
                  data-testid="cred-whole-fs-badge"
                ><AlertTriangle class="w-2.5 h-2.5" />整个文件系统</span>
                <span
                  v-if="cred.token_weakness && (cred.permissions.terminal || cred.permissions.terminal_files || cred.permissions.launcher || cred.permissions.archive)"
                  class="text-[9px] px-1.5 py-0.5 rounded-full bg-destructive/10 text-destructive font-mono"
                  :title="`令牌强度不足：${cred.token_weakness}`"
                >令牌过弱</span>
                <span
                  v-if="credExpiryInfo(cred)"
                  class="text-[9px] px-1.5 py-0.5 rounded-full font-mono"
                  :class="credExpiryInfo(cred)!.expired ? 'bg-destructive/10 text-destructive' : 'bg-muted text-muted-foreground'"
                >{{ credExpiryInfo(cred)!.text }}</span>
                <span
                  v-if="cred.allowed_cidrs && cred.allowed_cidrs.length"
                  class="text-[9px] px-1.5 py-0.5 rounded-full bg-muted text-muted-foreground font-mono"
                  :title="cred.allowed_cidrs.join('\n')"
                >限定来源 {{ cred.allowed_cidrs.length }}</span>
                <span class="text-[10px] text-muted-foreground/60 font-mono" :data-testid="`last-used-${cred.id}`">
                  {{ cred.last_used_at ? `最近使用 ${relativeTime(cred.last_used_at)}${cred.last_used_ip ? ' · ' + cred.last_used_ip : ''}` : '从未使用' }}
                </span>
              </div>
              <p v-if="cred.note" class="text-[10px] text-muted-foreground/60 font-sans mt-0.5 truncate">{{ cred.note }}</p>
            </div>

            <div class="flex items-center gap-1 opacity-0 group-hover:opacity-100 focus-within:opacity-100 transition-opacity shrink-0">
              <!-- OAuth 凭据的令牌由连接器自己持有：没有「查看 / 重新生成」，「删除」换成「撤销授权」 -->
              <button
                v-if="!cred.oauth"
                type="button"
                class="p-1.5 rounded-sm hover:bg-muted cursor-pointer"
                :title="cred.capability ? '查看能力 URL（需再次验证 Web 密码）' : '查看 Token（需再次验证 Web 密码）'"
                :data-testid="`view-token-${cred.id}`"
                @click="credStartView(cred)"
              >
                <Eye class="w-3 h-3 text-muted-foreground" />
              </button>
              <button v-if="!cred.is_env && !cred.oauth" type="button" class="p-1.5 rounded-sm hover:bg-muted cursor-pointer" title="重新生成 Token" @click="credHandleRegenerate(cred.id)">
                <RefreshCw class="w-3 h-3 text-muted-foreground" />
              </button>
              <button type="button" class="p-1.5 rounded-sm hover:bg-muted cursor-pointer" title="编辑" :data-testid="`cred-edit-${cred.id}`" @click="credOpenEdit(cred)">
                <Pencil class="w-3 h-3 text-muted-foreground" />
              </button>
              <button
                v-if="cred.oauth"
                type="button"
                class="p-1.5 rounded-sm hover:bg-destructive/10 cursor-pointer"
                title="撤销授权（连接器需要重新授权才能继续使用）"
                :data-testid="`cred-revoke-${cred.id}`"
                @click="credHandleDelete(cred)"
              >
                <Ban class="w-3 h-3 text-muted-foreground hover:text-destructive" />
              </button>
              <button v-else-if="!cred.is_env" type="button" class="p-1.5 rounded-sm hover:bg-destructive/10 cursor-pointer" title="删除" :data-testid="`cred-delete-${cred.id}`" @click="credHandleDelete(cred)">
                <Trash2 class="w-3 h-3 text-muted-foreground hover:text-destructive" />
              </button>
            </div>
          </div>
          <!-- 当前授权下面的说明条：有几条较早的授权、展开 / 收起、一键撤销其余的（撤销前有确认，点名撤销哪几条） -->
          <div
            v-if="role === 'current' && group"
            class="flex flex-wrap items-center gap-x-3 gap-y-1 border-t border-dashed border-border/60 bg-sky-500/5 px-3 py-1.5 text-[10px]"
            :data-testid="`oauth-group-${group.key}`"
            :data-expanded="expanded ? 'true' : 'false'"
          >
            <span class="text-muted-foreground" :data-testid="`oauth-group-text-${group.key}`">{{ groupBarText(group) }}</span>
            <button
              type="button"
              class="text-sky-400 cursor-pointer hover:underline underline-offset-2"
              :data-testid="`oauth-group-toggle-${group.key}`"
              @click="credSetGroupExpanded(group.key, !expanded)"
            >{{ expanded ? '收起' : '展开' }}</button>
            <button
              type="button"
              class="text-destructive cursor-pointer hover:underline underline-offset-2 disabled:opacity-50 disabled:cursor-not-allowed"
              :disabled="credGroupBusy !== ''"
              :data-testid="`oauth-group-revoke-${group.key}`"
              @click="credRevokeOlder(group)"
            >撤销其余旧授权</button>
          </div>
          </div>
        </div>

        <!-- 查看旧令牌：先验证 Web 密码（开放模式没有密码可验，不会出现这个表单） -->
        <form
          v-if="credViewTarget && authStore.authRequired && !credIsEditing"
          class="p-3 rounded-xs border border-border bg-card/60 space-y-2"
          data-testid="reveal-verify"
          @submit.prevent="credSubmitView"
        >
          <div class="flex items-center gap-2">
            <KeyRound class="w-3.5 h-3.5 text-primary shrink-0" />
            <span class="text-xs font-mono font-bold text-foreground">
              查看「{{ credViewTarget.name }}」的{{ credViewTarget.capability ? '能力 URL' : ' Token' }}，需要再次验证 Web 登录密码
            </span>
          </div>
          <div class="flex items-center gap-2">
            <input
              ref="credViewInput"
              v-model="credViewPassword"
              type="password"
              autocomplete="current-password"
              :disabled="credViewBusy || credViewLocked"
              placeholder="输入当前 Web 登录密码…"
              class="flex-1 min-w-0 h-8 px-2.5 rounded-xs bg-card border border-border/80 focus:border-primary focus:outline-none text-xs text-foreground placeholder:text-muted-foreground/60 transition-colors disabled:opacity-60"
              data-testid="reveal-password"
            />
            <Button type="submit" size="sm" class="shrink-0 cursor-pointer" :disabled="!credViewPassword || credViewBusy || credViewLocked" data-testid="reveal-submit">
              {{ credViewBusy ? '验证中…' : '验证并查看' }}
            </Button>
            <button type="button" class="shrink-0 text-xs font-mono text-muted-foreground hover:text-foreground cursor-pointer" data-testid="reveal-cancel" @click="credCancelView">取消</button>
          </div>
          <p v-if="credViewError" class="text-[11px] text-destructive font-sans leading-relaxed" role="alert" data-testid="reveal-error">{{ credViewError }}</p>
          <p v-else class="text-[10px] text-muted-foreground/70 font-sans leading-relaxed">
            连续输错会临时锁定当前来源 IP（与登录共用额度）；每次查看都会写入审计日志，日志里不含令牌本身。
          </p>
        </form>

        <!-- Regenerated / Viewed Token Reveal -->
        <div v-if="credRevealedToken && !credIsEditing" class="p-3 rounded-xs border border-primary/40 bg-primary/5 space-y-2">
          <div class="flex items-center gap-2">
            <Eye class="w-3.5 h-3.5 text-primary" />
            <span class="text-xs font-mono font-bold text-primary" data-testid="reveal-title">{{
              credRevealKind === 'viewed'
                ? `${credRevealedUrl ? '能力 URL' : 'Token'}「${credRevealedName}」— 已验证密码，${credAutoHideSeconds} 秒后自动隐藏`
                : credRevealedUrl ? '新的能力 URL 已生成 — 请立即复制，旧网址已失效' : '新 Token 已生成 — 请立即复制'
            }}</span>
          </div>
          <div class="flex items-center gap-2 bg-card p-2 rounded-xs border border-border/80">
            <code class="flex-1 text-xs font-mono text-foreground break-all select-all" data-testid="reveal-secret">{{ credRevealedSecret }}</code>
            <button
              type="button"
              class="shrink-0 p-1.5 rounded-sm hover:bg-muted cursor-pointer"
              data-testid="reveal-copy"
              @click="credCopyToken(credRevealedSecret!, -1)"
            >
              <Copy class="w-3.5 h-3.5" :class="credCopiedId === -1 ? 'text-primary' : 'text-muted-foreground'" />
            </button>
          </div>
          <button
            type="button"
            class="text-xs font-mono text-muted-foreground hover:text-foreground cursor-pointer"
            @click="credClearRevealed"
          >关闭</button>
        </div>
      </div>
    </div>

    <!-- 6. MCP 客户端配置代码示例生成器 (Client Configuration Snippets) -->
    <div class="p-3.5 rounded-xs border border-border/80 bg-card/40 space-y-3">
      <div class="flex items-center justify-between border-b border-border/60 pb-2.5">
        <div class="flex items-center gap-2">
          <FileCode2 class="w-4 h-4 text-foreground shrink-0" />
          <div>
            <h3 class="font-bold text-xs sm:text-sm text-foreground tracking-tight">MCP 客户端配置片段生成器</h3>
            <p class="text-[10px] text-muted-foreground font-sans mt-0.5">
              一键复制开箱即用的 JSON 配置，快速接入 IDE 或外部代理
            </p>
          </div>
        </div>
      </div>

      <!-- Client Selector Tabs -->
      <div class="flex items-center gap-1.5 pt-1">
        <button
          v-for="cl in [
            { id: 'cursor', label: 'Cursor (.cursor/mcp.json)' },
            { id: 'claude', label: 'Claude Desktop' },
            { id: 'cline', label: 'VS Code Cline / Roo Code' }
          ]"
          :key="cl.id"
          type="button"
          class="px-2.5 py-1 rounded-xs text-[11px] font-mono transition-colors border cursor-pointer select-none"
          :class="activeClientType === cl.id
            ? 'bg-primary text-primary-foreground border-primary font-bold'
            : 'bg-background border-border/80 text-muted-foreground hover:text-foreground'"
          @click="activeClientType = cl.id as any"
        >
          {{ cl.label }}
        </button>
      </div>

      <!-- Code Snippet Area -->
      <div class="relative rounded-xs border border-border/80 bg-background p-3 group">
        <pre class="text-xs font-mono text-foreground overflow-x-auto leading-relaxed">{{ clientConfigSnippet }}</pre>
        <button
          type="button"
          class="absolute top-2.5 right-2.5 p-1.5 rounded-xs border border-border/80 bg-card hover:bg-muted text-foreground transition-colors cursor-pointer shadow-xs flex items-center gap-1 text-[10px] font-mono"
          @click="copyText(clientConfigSnippet, `${activeClientType.toUpperCase()} MCP 配置`)"
          title="复制配置 JSON"
        >
          <Copy class="w-3 h-3" />
          <span>复制配置</span>
        </button>
      </div>
    </div>
  </div>
</template>
