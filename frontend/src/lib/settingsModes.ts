// 设置页按「对话模式」分组（#374）。
//
// 异步对话是现在的主模式，同步 1:1 只在没开异步、或异步没生效时才用。设置页以前把两种模式的东西混在一起
// （「在线」「状态流转」这类 1:1 年代的叫法，同步专属的等待数字与提示词也没有任何标注），所以分成四组：
//   共用      两种模式都会读到、都生效的内容（服务指引、用户记忆、规范库、主机名、收件箱……）；
//   异步对话  异步智能体实际收到什么（只读预览）以及只属于异步的选项；
//   同步 1:1  兼容旧流程用的等待数字、等待 / 超时提示词、阶段模板——默认折叠；
//   快捷回复  输入区上方的快捷语（不分模式）。
// 本文件是纯数据与纯函数：分组的名字、说明、默认展开与否，以及展开状态的读写。组件在 components/settings/ModeSection.vue。

export type ModeGroupId = 'shared' | 'async' | 'sync' | 'quick'

export interface ModeGroup {
  id: ModeGroupId
  title: string
  /** 标题旁的小标签。 */
  badge: string
  /** 标题下的一句话说明；页签可以用自己的说明覆盖。 */
  summary: string
  /** 第一次看到时是否展开；用户展开 / 折叠之后按用户的来。 */
  defaultOpen: boolean
}

export const MODE_GROUPS: Readonly<Record<ModeGroupId, ModeGroup>> = {
  shared: {
    id: 'shared',
    title: '共用',
    badge: '两种模式都生效',
    summary: '异步对话与同步 1:1 都会读到、都生效的内容。',
    defaultOpen: true,
  },
  async: {
    id: 'async',
    title: '异步对话',
    badge: '主模式',
    summary: '智能体发完消息就继续干活，不阻塞等你；你的追加与答复由编辑器 hook 在它工作期间送到它手里。',
    defaultOpen: true,
  },
  sync: {
    id: 'sync',
    title: '同步 1:1（兼容）',
    badge: '阻塞等待时用',
    summary:
      '只在智能体阻塞等你回复时才用到：同步 1:1 工作流（没开异步对话，或异步没生效），以及异步对话里显式写了 wait:true（或「默认不阻塞」开关关着、没写 wait）的那次汇报。异步对话默认不阻塞，日常不会走到这里，所以默认折叠。',
    defaultOpen: false,
  },
  quick: {
    id: 'quick',
    title: '快捷回复',
    badge: '输入区',
    summary: '反馈输入框上方的快捷语，两种模式通用。',
    defaultOpen: true,
  },
}

/** 页面上从上到下的固定顺序：共用 → 异步 → 同步（折叠） ；快捷回复自成一组，由使用它的页签自己摆。 */
export const MODE_ORDER: readonly ModeGroupId[] = ['shared', 'async', 'sync', 'quick']

export function modeGroup(id: ModeGroupId): ModeGroup {
  return MODE_GROUPS[id]
}

/** 展开 / 折叠状态：key 是「页签.分组」，没记录的按分组的默认。 */
export type GroupOpenState = Record<string, boolean>

export const GROUP_STATE_STORAGE_KEY = 'relaymesh.settings.modeGroups'

export function groupKey(scope: string, id: ModeGroupId): string {
  return `${scope}.${id}`
}

export function isGroupOpen(state: Readonly<GroupOpenState>, scope: string, id: ModeGroupId): boolean {
  const v = state[groupKey(scope, id)]
  return typeof v === 'boolean' ? v : MODE_GROUPS[id].defaultOpen
}

/** 兼容读取：只认「布尔值」，其余（手改、旧版本写的、坏掉的 JSON）一律丢掉，回到默认。 */
export function parseGroupState(raw: string | null | undefined): GroupOpenState {
  if (!raw) return {}
  let parsed: unknown
  try {
    parsed = JSON.parse(raw)
  } catch {
    return {}
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
  const out: GroupOpenState = {}
  for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
    if (typeof v === 'boolean') out[k] = v
  }
  return out
}

/** 只存与默认不同的项：默认值以后改了，没动过的人跟着新默认走。 */
export function serializeGroupState(state: Readonly<GroupOpenState>): string {
  const out: GroupOpenState = {}
  for (const [k, v] of Object.entries(state)) {
    const id = k.slice(k.lastIndexOf('.') + 1) as ModeGroupId
    if (!(id in MODE_GROUPS) || MODE_GROUPS[id].defaultOpen !== v) out[k] = v
  }
  return JSON.stringify(out)
}

export interface StorageLike {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
}

export function loadGroupState(storage: StorageLike | null | undefined): GroupOpenState {
  try {
    return parseGroupState(storage?.getItem(GROUP_STATE_STORAGE_KEY))
  } catch {
    return {} // 隐私模式 / 禁用存储：当作没存过
  }
}

export function saveGroupState(storage: StorageLike | null | undefined, state: Readonly<GroupOpenState>): void {
  try {
    storage?.setItem(GROUP_STATE_STORAGE_KEY, serializeGroupState(state))
  } catch {
    // 存不下就算了：这次会话里的状态还在内存里
  }
}
