// 启动器表单「首次创建」时的智能预填（#393 A，Q337）。
//
// 只在「新建」时发生，编辑已有预设一个字也不动。要预填的是五项：主机、目录、工作流编号、模型、模型参数（仅 SDK）。
// 来源与优先级（高 → 低）：
//   ① 从会话页进入面板（带着工作流编号）：工作流编号 = 这个会话；主机 / 目录 = 这个会话登记的所在主机与项目目录；
//   ② 同引擎最近创建的预设：主机；目录（只在主机是同一台时才带，路径是各台主机自己的）；模型与模型参数（与主机无关）；
//   ③ 都没有：保持原来的样子——主机取可选主机里的第一台，其余留空。
// 不做：不跨项目猜；不预填提示词、最长运行时间、自动续跑；SDK 的智能体名也不带（它按工作流派生）。
//
// 「最近创建」= 存档里次序最靠后的同引擎预设：存档里新建的预设排在后面、编辑是原地覆盖，这是不改存档结构（Q337）能得到的唯一次序，
// 没有「保存时间」可比；所以标注里直接写出它的名字，来源一眼可查。
//
// 预填只发生在打开表单那一刻；之后表单里换主机 / 换引擎时，「没动过的」字段按新条件重算，「改过的」字段一个字不覆盖（reconcilePrefill）。
// 「没动过」的判据是当前值仍等于上一次预填的值，不看有没有点过输入框——人改回了同样的字，也没有被覆盖的损失。

import type { HostView, LauncherEngine, TerminalLauncher } from '../../api/terminal'
import { isSdkPreset, launcherHosts, type LauncherDraft } from './launcher'

export type PrefillField = 'host' | 'dir' | 'workflow' | 'model' | 'params'

export const PREFILL_FIELDS: readonly PrefillField[] = ['host', 'dir', 'workflow', 'model', 'params']

export const PREFILL_FIELD_LABEL: Readonly<Record<PrefillField, string>> = {
  host: '主机',
  dir: '目录',
  workflow: '工作流编号',
  model: '模型',
  params: '模型参数',
}

export type PrefillValues = Record<PrefillField, string>

/** 预填值的来源：session = 进入面板时的那个会话；last = 同引擎最近创建的预设（preset 是它的名字）。 */
export interface PrefillMark {
  from: 'session' | 'last'
  preset?: string
}

export type PrefillMarks = Partial<Record<PrefillField, PrefillMark>>

/** 一次预填的结果：values 是此刻应当填进表单的值，marks 说明其中哪些字段有来源（没有标注的字段就是原来的默认）。 */
export interface Prefill {
  values: PrefillValues
  marks: PrefillMarks
}

/** 从会话页进入面板时，这个会话在哪台主机、哪个目录（取自 GET /terminal/launchers/for-session）。 */
export interface PrefillSession {
  workflowId: string
  /** 对上主机清单后唯一确定的机器码；没法唯一确定时为空。 */
  host?: string
  /** 名字与会话上报的主机一致的主机（机器码）；空 = 会话没上报主机，目录对任何主机都当作可用。 */
  hosts?: readonly string[]
  /** 会话上报的项目目录（主机上的绝对路径）。 */
  dir?: string
}

export interface PrefillInput {
  engine: LauncherEngine
  /** 全部预设（存档次序：新建的在后）；旧版交互式预设会被忽略。 */
  launchers: readonly TerminalLauncher[]
  hosts: readonly HostView[]
  session?: PrefillSession | null
  /** 人已经选定的主机（在表单里改了主机之后重算时给）：不再按来源推主机，只按它算目录。 */
  host?: string
}

export const blankPrefillValues = (): PrefillValues => ({ host: '', dir: '', workflow: '', model: '', params: '' })

/** 同引擎的「非交互续聊」预设（旧版交互式预设没有运行配置，不算）。 */
function enginePresets(launchers: readonly TerminalLauncher[], engine: LauncherEngine): TerminalLauncher[] {
  return launchers.filter(l => l.kind === 'headless' && !!l.run && isSdkPreset(l) === (engine === 'sdk'))
}

/** 同引擎最近创建的预设；没有返回 undefined。 */
export function lastPreset(launchers: readonly TerminalLauncher[], engine: LauncherEngine): TerminalLauncher | undefined {
  const list = enginePresets(launchers, engine)
  return list[list.length - 1]
}

/** 这个会话的目录能不能用在这台主机上：会话没上报主机（hosts 空）时当作可用，否则这台主机得是会话所在的那几台之一。 */
function sessionDirFits(s: PrefillSession, host: string): boolean {
  const known = new Set<string>()
  if (s.host) known.add(s.host)
  for (const h of s.hosts ?? []) known.add(h)
  return known.size === 0 || known.has(host)
}

/** 会话所在的主机里第一台现在能选的；没有返回 ''。 */
function sessionHostOf(s: PrefillSession, selectable: ReadonlySet<string>): string {
  const first = [s.host, ...(s.hosts ?? [])].find(h => !!h && selectable.has(h))
  return first ?? ''
}

/** 算出此刻应当预填什么。纯函数：不读也不改表单。 */
export function computePrefill(input: PrefillInput): Prefill {
  const selectable = launcherHosts([...input.hosts]).map(h => h.machine_code)
  const selectableSet = new Set(selectable)
  const last = lastPreset(input.launchers, input.engine)
  const session = input.session && input.session.workflowId.trim() ? input.session : null
  const values = blankPrefillValues()
  const marks: PrefillMarks = {}
  const lastMark = (p: TerminalLauncher): PrefillMark => ({ from: 'last', preset: p.name })

  if (session) {
    values.workflow = session.workflowId.trim()
    marks.workflow = { from: 'session' }
  }

  // 主机：人选定的 > 会话所在的 > 最近创建的预设的（还能选才用）> 可选主机里的第一台（原来的默认，没有标注）。
  if (input.host !== undefined) {
    values.host = input.host
  } else {
    const fromSession = session ? sessionHostOf(session, selectableSet) : ''
    if (fromSession) {
      values.host = fromSession
      marks.host = { from: 'session' }
    } else if (last && selectableSet.has(last.host)) {
      values.host = last.host
      marks.host = lastMark(last)
    } else {
      values.host = selectable[0] ?? ''
    }
  }

  // 目录：只在能确定它属于这台主机时才带——会话登记的目录（会话在这台主机上），或这台主机上最近创建的同引擎预设的目录。
  if (values.host) {
    if (session?.dir && sessionDirFits(session, values.host)) {
      values.dir = session.dir
      marks.dir = { from: 'session' }
    } else {
      const onHost = enginePresets(input.launchers, input.engine).filter(l => l.host === values.host && (l.dir ?? '').trim() !== '')
      const p = onHost[onHost.length - 1]
      if (p) {
        values.dir = p.dir ?? ''
        marks.dir = lastMark(p)
      }
    }
  }

  // 模型与模型参数：与主机无关，沿用同引擎最近创建的预设；它没写就是没有（不再往更早的找，来源要说得清）。
  if (last?.run) {
    const model = (last.run.model ?? '').trim()
    if (model) {
      values.model = model
      marks.model = lastMark(last)
    }
    if (input.engine === 'sdk') {
      const params = (last.run.sdk?.model_params ?? []).join('\n')
      if (params) {
        values.params = params
        marks.params = lastMark(last)
      }
    }
  }
  return { values, marks }
}

/** 草稿此刻的这五项。 */
export function prefillValuesOf(d: Pick<LauncherDraft, 'host' | 'dir' | 'run'>): PrefillValues {
  return { host: d.host ?? '', dir: d.dir ?? '', workflow: d.run?.workflow ?? '', model: d.run?.model ?? '', params: d.run?.sdk?.params ?? '' }
}

/** 把这五项写进草稿（模型参数只在草稿有 SDK 开关时写：CLI 草稿没有这个字段）。 */
export function applyPrefillValues(d: Pick<LauncherDraft, 'host' | 'dir' | 'run'>, v: PrefillValues): void {
  d.host = v.host
  d.dir = v.dir
  d.run.workflow = v.workflow
  d.run.model = v.model
  if (d.run.sdk) d.run.sdk.params = v.params
}

/**
 * 表单里换了主机或引擎之后重算：「没动过的」字段（当前值仍等于上一次预填的值）换成新条件下的预填值，「改过的」字段原样保留并去掉它的标注。
 * 主机本身被人改过就按人选的算目录；没改过就连主机一起按新引擎重算。
 * 返回的 next 是应当写进表单的值，applied 是新的「上一次预填」记录（改过的字段记着原来的预填值，所以一直算改过）。
 */
export function reconcilePrefill(current: PrefillValues, applied: Prefill, ctx: Omit<PrefillInput, 'host'>): { next: PrefillValues; applied: Prefill } {
  const hostChanged = current.host !== applied.values.host
  const fresh = computePrefill({ ...ctx, host: hostChanged ? current.host : undefined })
  const next: PrefillValues = { ...current }
  const values: PrefillValues = { ...applied.values }
  const marks: PrefillMarks = {}
  for (const f of PREFILL_FIELDS) {
    if (current[f] !== applied.values[f]) continue // 人改过：不覆盖，标注随之去掉
    next[f] = fresh.values[f]
    values[f] = fresh.values[f]
    const m = fresh.marks[f]
    if (m) marks[f] = m
  }
  return { next, applied: { values, marks } }
}

/** 此刻还该显示的标注：字段的当前值仍是预填的值才算（改过就去掉）。 */
export function visibleMarks(current: PrefillValues, applied: Prefill | null | undefined): PrefillMarks {
  const out: PrefillMarks = {}
  if (!applied) return out
  for (const f of PREFILL_FIELDS) {
    const m = applied.marks[f]
    if (m && current[f] === applied.values[f] && current[f] !== '') out[f] = m
  }
  return out
}

/** 撤销预填：还带着预填值的字段回到「新建」原来的样子（主机 = 默认主机，其余留空）；改过的字段不动。 */
export function clearPrefill(current: PrefillValues, applied: Prefill, defaultHost: string): PrefillValues {
  const out: PrefillValues = { ...current }
  const marked = visibleMarks(current, applied)
  for (const f of PREFILL_FIELDS) {
    if (!marked[f]) continue
    out[f] = f === 'host' ? defaultHost : ''
  }
  return out
}

const NAME_SHOWN = 24

/** 字段旁的小字：来源一句话。 */
export function prefillNote(m: PrefillMark): string {
  if (m.from === 'session') return '来自当前会话'
  const name = (m.preset ?? '').trim()
  const shown = Array.from(name).length > NAME_SHOWN ? Array.from(name).slice(0, NAME_SHOWN).join('') + '…' : name
  return shown ? `沿用最近创建的预设「${shown}」` : '沿用最近创建的预设'
}

/** 表单顶上那条横幅里的一句话：预填了几项、哪几项；没有标注时返回空串（横幅不显示）。来源写在各字段旁边的小字里。 */
export function prefillBanner(marks: PrefillMarks): string {
  const fields = PREFILL_FIELDS.filter(f => marks[f]).map(f => PREFILL_FIELD_LABEL[f])
  if (fields.length === 0) return ''
  return `已预填 ${fields.length} 项（${fields.join('、')}），来源写在各字段下面。不对的直接改，改过的字段不会再被覆盖。`
}
