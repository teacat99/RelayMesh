import { defineStore } from 'pinia'
import { ref } from 'vue'
import { credentialsApi, type MCPCredential, type CredentialInput, type EnvCredential } from '../api/client'

export const useCredentialsStore = defineStore('credentials', () => {
  const credentials = ref<MCPCredential[]>([])
  const envCredentials = ref<EnvCredential[]>([])
  const isLoading = ref(false)
  const error = ref<string | null>(null)
  // 列表至少成功取过一次：之后服务端广播 credentials_updated（别的标签页改了凭据、OAuth 授权被批准 / 撤销）时才值得静默刷新；
  // 从没打开过凭据页就不为它发请求。
  let loadedOnce = false
  let refreshTimer: ReturnType<typeof setTimeout> | null = null

  async function fetchCredentials() {
    isLoading.value = true
    error.value = null
    try {
      const res = await credentialsApi.list()
      credentials.value = res.credentials || []
      envCredentials.value = res.env_credentials || []
      loadedOnce = true
    } catch (e: any) {
      error.value = e?.response?.data?.error || e.message || 'Failed to fetch credentials'
    } finally {
      isLoading.value = false
    }
  }

  /** 收到 credentials_updated 事件时调用：取过列表才刷新，300ms 合并（OAuth 授权会连发几个事件）。 */
  function refreshIfLoaded() {
    if (!loadedOnce) return
    if (refreshTimer) clearTimeout(refreshTimer)
    refreshTimer = setTimeout(() => {
      refreshTimer = null
      void fetchCredentials()
    }, 300)
  }

  async function createCredential(data: CredentialInput & { name: string }) {
    const res = await credentialsApi.create(data)
    await fetchCredentials()
    return { credential: res.credential, token: res.token, capabilityPath: res.capability_path ?? '' }
  }

  async function updateCredential(id: number, updates: CredentialInput) {
    const res = await credentialsApi.update(id, updates)
    await fetchCredentials()
    return res.credential
  }

  async function deleteCredential(id: number) {
    await credentialsApi.remove(id)
    await fetchCredentials()
  }

  /**
   * 一次撤销 / 删除多条（#294「撤销其余旧授权」）：逐条请求，最后只刷新一次列表；某一条失败不影响其余，
   * 返回成功与失败的编号，由调用方汇报。
   */
  async function removeMany(ids: number[]) {
    const done: number[] = []
    const failed: { id: number; message: string }[] = []
    for (const id of ids) {
      try {
        await credentialsApi.remove(id)
        done.push(id)
      } catch (e: any) {
        failed.push({ id, message: e?.response?.data?.error || e?.message || '失败' })
      }
    }
    await fetchCredentials()
    return { done, failed }
  }

  async function regenerateToken(id: number) {
    const res = await credentialsApi.regenerateToken(id)
    await fetchCredentials()
    return { token: res.token, capabilityPath: res.capability_path ?? '' }
  }

  /** 验证密码后读出令牌明文；只读，不会改动列表，也不缓存明文。 */
  async function revealToken(id: number, password: string) {
    const res = await credentialsApi.revealToken(id, password)
    return { token: res.token, capabilityPath: res.capability_path ?? '' }
  }

  async function toggleActive(id: number, isActive: boolean) {
    await credentialsApi.update(id, { is_active: isActive })
    const idx = credentials.value.findIndex(c => c.id === id)
    if (idx >= 0) {
      credentials.value[idx].is_active = isActive
    }
  }

  return {
    credentials,
    envCredentials,
    isLoading,
    error,
    fetchCredentials,
    refreshIfLoaded,
    createCredential,
    updateCredential,
    deleteCredential,
    removeMany,
    regenerateToken,
    revealToken,
    toggleActive
  }
})
