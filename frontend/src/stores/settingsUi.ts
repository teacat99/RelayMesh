import { defineStore } from 'pinia'
import { reactive, ref } from 'vue'
import type { AppMode } from '../lib/mode'
import { categoryById, firstCategory, legacyCategory, resolveCategory, type SessionRulesTab, type SettingsCategoryId } from '../lib/settingsRegistry'

/**
 * 设置窗口当前在看哪个模块的哪个分类。
 *
 * 设置窗口是「当前模块的设置」：窗口里只有当前模块自己的分类和通用分类，另一个模块的分类要通过
 * 窗口里的「RelayMesh | ExecMesh」分段切换进入（背景页面同时切到那个模块）。
 * 这里只记界面状态；设置的内容仍在 settings 仓库与各自的接口里。
 */
export const useSettingsUiStore = defineStore('settingsUi', () => {
  const module = ref<AppMode>('relay')
  const category = ref<SettingsCategoryId>(firstCategory('relay'))
  /** 每个模块上次停留的专属分类：切过去再切回来时回到原来的位置。 */
  const lastOwn = reactive<Record<AppMode, SettingsCategoryId>>({
    relay: firstCategory('relay'),
    exec: firstCategory('exec'),
  })

  /**
   * 「会话规范」分类里当前的页签（授权档位 / 常驻规则 / 唤醒词，#422 改进）。页面自己切页签时也写这里，
   * 所以关掉设置窗口再打开、或在别的分类逛一圈回来，仍停在原来的页签；从别处深链进来时由 [openRules] 指定。
   */
  const rulesTab = ref<SessionRulesTab>('auth')

  /** 选中某个分类（必须是当前模块可见的，否则回到当前模块的第一个分类）。旧的「授权档位」「会话提示词」id 落到「会话规范」的对应页签。 */
  function select(id: string) {
    const legacy = legacyCategory(id)
    if (legacy && module.value === 'relay') rulesTab.value = legacy.tab
    category.value = resolveCategory(module.value, id)
    const c = categoryById(category.value)
    if (c && c.owner !== 'common') lastOwn[c.owner] = category.value
  }

  /**
   * 进入某个模块的设置。
   * - 指定了分类：落到那个分类（不属于该模块也不是通用的则回到第一个）；
   * - 没指定且模块没变：保持当前分类（重新打开窗口时停在原来的位置）；
   * - 没指定且模块变了：回到该模块上次停留的分类。
   */
  function enter(next: AppMode, wanted?: string) {
    const sameModule = next === module.value
    module.value = next
    select(wanted ?? (sameModule ? category.value : lastOwn[next]))
  }

  /** 进入 RelayMesh 设置里的「会话规范」并落到指定页签（会话里的「在设置里管理默认档位…」、异步预览里的「管理档位…」等深链用它）。 */
  function openRules(tab: SessionRulesTab) {
    rulesTab.value = tab
    enter('relay', 'sessionRules')
  }

  /**
   * 从别处（例如「OAuth 授权」页的授权行）跳到「MCP 与安全」并定位到某条凭据（#286）：
   * 凭据列表加载出来之后由 SecurityMcpTab 消费并清掉（滚到那一行并短暂高亮）。
   */
  const focusCredentialId = ref<number | null>(null)

  function focusCredential(id: number) {
    focusCredentialId.value = id
    select('security')
  }

  function clearFocusCredential() {
    focusCredentialId.value = null
  }

  /**
   * 从别处跳到某个设置分类里的某一节（#348：会话页黄条的「设置」落到「恢复胶囊提醒」）：
   * 那一节挂载时（或看到这个请求时）滚到可见位置，并清掉请求。
   */
  const focusSection = ref('')

  function requestFocus(id: string) {
    focusSection.value = id
  }

  function clearFocus() {
    focusSection.value = ''
  }

  return { module, category, rulesTab, select, enter, openRules, focusCredentialId, focusCredential, clearFocusCredential, focusSection, requestFocus, clearFocus }
})
