// 设置页的分类注册表（纯数据 + 纯函数，便于单元测试）。
//
// 每个分类都有明确的归属：
//   - common：两个模块都用得到的（外观与通知、MCP 令牌与安全、备份导出、关于）；
//   - relay ：只属于 RelayMesh（会话与交付）；
//   - exec  ：只属于 ExecMesh（终端与模型执行）。
// 设置窗口只显示「当前模块的分类 + 通用分类」，另一个模块的分类通过窗口里的「RelayMesh | ExecMesh」分段切换进入。

import { PROJECTS, otherProject, type AppMode } from './mode'

export type SettingsOwner = 'common' | AppMode

export type SettingsCategoryId =
  | 'appearance' | 'security' | 'oauth' | 'backup' | 'diagnostics' | 'about'
  | 'waiting' | 'prompts' | 'speech' | 'presets' | 'sessionRules' | 'search' | 'sessionData'
  | 'termPrefs' | 'modelAccess' | 'retention'

export interface SettingsCategory {
  id: SettingsCategoryId
  label: string
  owner: SettingsOwner
  /** 给无障碍名称 / 悬停提示用的一句话说明。 */
  hint: string
}

export const SETTINGS_CATEGORIES: readonly SettingsCategory[] = [
  // ---- RelayMesh ----
  { id: 'waiting', label: '等待策略', owner: 'relay', hint: '追加指令的提醒方式、恢复胶囊提醒（久没更新时提醒智能体 / 网页 / 手机）、分支会话请示的定夺与转交、异步对话下汇报默认不阻塞；折叠着的「同步 1:1」里是智能体阻塞等你回复时的超时与轮询节奏' },
  { id: 'prompts', label: '提示词流转', owner: 'relay', hint: '两种对话模式共用的用户记忆、服务指引与规范库，异步对话里智能体实际收到的回执（只读预览），以及折叠着的同步 1:1 等待 / 超时提示词' },
  { id: 'speech', label: '语音 ASR', owner: 'relay', hint: '语音输入的识别服务与语言' },
  { id: 'presets', label: '快捷标签预设', owner: 'relay', hint: '反馈输入框上方的快捷回复预设，以及折叠着的同步 1:1 工作流阶段模板' },
  { id: 'sessionRules', label: '会话规范', owner: 'relay', hint: '写给会话里智能体看的三类规则的「默认版本」：授权档位（异步对话里智能体不必先问就能做哪些事）、常驻规则模板（主线 / 分支）、唤醒词。每个会话可以在输入区工具条的「会话规范」里改成自己的版本，没写就用这里的' },
  { id: 'search', label: '搜索', owner: 'relay', hint: '全文索引的状态与开关，以及可选的语义检索：在线嵌入服务的地址、API Key（加密保存、只写不读）、测试连接与用量' },
  { id: 'sessionData', label: '会话数据与图片', owner: 'relay', hint: '本地草稿缓存与图片下载限速' },
  // ---- ExecMesh ----
  { id: 'termPrefs', label: '终端偏好', owner: 'exec', hint: '终端字号、多行粘贴确认、同时保持连接的会话数，以及运行频率限额（智能体发起的运行、GUI 唤醒、自动续跑）' },
  { id: 'modelAccess', label: '模型执行与权限', owner: 'exec', hint: '哪些模型可以使用哪些主机，以及新主机、新模型的默认授权' },
  { id: 'retention', label: '记录与保留', owner: 'exec', hint: '终端记录与模型运行记录的保留策略' },
  // ---- 通用 ----
  { id: 'appearance', label: '外观与通知', owner: 'common', hint: '主题、声音与桌面通知、手机推送（ntfy，可按消息类型设优先级、打开异常提醒）与界面动效' },
  { id: 'security', label: 'MCP 与安全', owner: 'common', hint: '访问认证、IP 防护与 MCP 令牌管理' },
  { id: 'oauth', label: 'OAuth 授权', owner: 'common', hint: 'ChatGPT / Claude 连接器的授权：接入窗口、刚登记的客户端、已授权的应用与授权服务器设置' },
  { id: 'backup', label: '备份与导出', owner: 'common', hint: '导出全部配置，以及整个项目（含各分支会话、群聊、任务、文档）的归档导出入口' },
  { id: 'diagnostics', label: '诊断', owner: 'common', hint: '页面崩溃与抖动排查：一键开启诊断记录（含「抖动排查」：记页面每一次内容挪位）、让浏览器在崩溃后自己报告原因、查看这个浏览器的状态与最近的上报' },
  { id: 'about', label: '关于', owner: 'common', hint: '版本与项目信息' },
]

const BY_ID: Readonly<Record<string, SettingsCategory>> = Object.fromEntries(SETTINGS_CATEGORIES.map(c => [c.id, c]))

/** 「会话规范」设置页里的三个页签：与会话里「会话规范」弹窗的三个页签一一对应（授权 / 常驻规则 / 唤醒词）。 */
export type SessionRulesTab = 'auth' | 'resident' | 'wake'

export const SESSION_RULES_TABS: readonly { id: SessionRulesTab; label: string }[] = [
  { id: 'auth', label: '授权档位' },
  { id: 'resident', label: '常驻规则' },
  { id: 'wake', label: '唤醒词' },
]

/**
 * 合并之前的旧分类 id（#422 改进：「授权档位」「会话提示词」并成「会话规范」）。
 * 旧的跳转、保存下来的位置与别处写死的 id 仍然有效：落到「会话规范」并带上原来那一页对应的页签。
 */
const LEGACY_CATEGORIES: Readonly<Record<string, { id: SettingsCategoryId; tab: SessionRulesTab }>> = {
  authProfiles: { id: 'sessionRules', tab: 'auth' },
  sessionPrompts: { id: 'sessionRules', tab: 'resident' },
}

/** 旧分类 id 对应的新位置；不是旧 id（含原型属性名）返回 undefined。 */
export function legacyCategory(wanted: string | null | undefined): { id: SettingsCategoryId; tab: SessionRulesTab } | undefined {
  return wanted && Object.prototype.hasOwnProperty.call(LEGACY_CATEGORIES, wanted) ? LEGACY_CATEGORIES[wanted] : undefined
}

export function categoryById(id: string): SettingsCategory | undefined {
  return Object.prototype.hasOwnProperty.call(BY_ID, id) ? BY_ID[id] : undefined
}

/** 某个归属下的全部分类（保持注册顺序）。 */
export function categoriesOwnedBy(owner: SettingsOwner): SettingsCategory[] {
  return SETTINGS_CATEGORIES.filter(c => c.owner === owner)
}

/** 在 module 的设置窗口里能看到的分类：模块自己的在前，通用的在后。 */
export function visibleCategories(module: AppMode): { own: SettingsCategory[]; common: SettingsCategory[] } {
  return { own: categoriesOwnedBy(module), common: categoriesOwnedBy('common') }
}

export function firstCategory(module: AppMode): SettingsCategoryId {
  return visibleCategories(module).own[0].id
}

/**
 * 把想要的分类 id 落到 module 的窗口里一个确实存在的分类：
 * 通用分类与本模块的分类原样返回；另一个模块的分类、未知 id 或空值回到本模块的第一个分类。
 */
export function resolveCategory(module: AppMode, wanted: string | null | undefined): SettingsCategoryId {
  const c = wanted ? categoryById(legacyCategory(wanted)?.id ?? wanted) : undefined
  if (c && (c.owner === 'common' || c.owner === module)) return c.id
  return firstCategory(module)
}

export function settingsTitle(module: AppMode): string {
  return `设置 · ${PROJECTS[module].name}`
}

/** 分段切换里「去对方模块」那一段的说明（悬停提示与无障碍名称）。 */
export function jumpLabel(module: AppMode): string {
  return `去 ${PROJECTS[otherProject(module)].name} 的设置`
}
