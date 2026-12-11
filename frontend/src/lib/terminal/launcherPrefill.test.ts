// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { HostView, LauncherRun, TerminalLauncher } from '../../api/terminal'
import { headlessDraft } from './launcher'
import {
  applyPrefillValues,
  blankPrefillValues,
  clearPrefill,
  computePrefill,
  lastPreset,
  prefillBanner,
  prefillNote,
  prefillValuesOf,
  reconcilePrefill,
  visibleMarks,
  type Prefill,
  type PrefillSession,
} from './launcherPrefill'

const A = 'RM-AAAA-AAAA-AAAA-AAAA'
const B = 'RM-BBBB-BBBB-BBBB-BBBB'
const OFF = 'RM-CCCC-CCCC-CCCC-CCCC'
const GONE = 'RM-DDDD-DDDD-DDDD-DDDD'

function host(code: string, hostname: string, over: Partial<HostView> = {}): HostView {
  return {
    machine_code: code, remark: '', status: 'enabled', temporary: false, online: true, hostname, os: 'linux', arch: 'amd64',
    agent_version: '1.0.0', privilege: 'root', last_ip: '10.0.0.1', sessions: [], ...over,
  } as HostView
}
// 可选主机的次序：在线的在前、再按名字——A（alpha）是「第一台」，离线的排在最后。
const hosts = [host(OFF, 'charlie', { online: false }), host(B, 'beta'), host(A, 'alpha'), host(GONE, 'delta', { status: 'disabled' })]

const cli = (name: string, h: string, dir: string, run: Partial<LauncherRun> = {}): TerminalLauncher =>
  ({ id: `l-${name}`, name, host: h, dir, kind: 'headless', run: { workflow_id: `wf-${name}`, ...run } as LauncherRun })
const sdk = (name: string, h: string, dir: string, run: Partial<LauncherRun> = {}): TerminalLauncher =>
  ({ id: `l-${name}`, name, host: h, dir, kind: 'headless', run: { workflow_id: `wf-${name}`, engine: 'sdk', ...run } as LauncherRun })
/** 旧版交互式预设（已停用）：没有 kind 与运行配置，只有命令。 */
const legacy = (name: string, h: string, dir: string): TerminalLauncher => ({ id: `l-${name}`, name, host: h, dir, command: 'agent' })

const base = { engine: 'cli' as const, launchers: [] as TerminalLauncher[], hosts }
const session = (over: Partial<PrefillSession> = {}): PrefillSession => ({ workflowId: 'wf-now', host: A, hosts: [A], dir: '/srv/now', ...over })

describe('computePrefill：来源与优先级', () => {
  it('什么来源都没有：和以前一样——主机取可选主机里的第一台，其余留空，没有任何标注', () => {
    const p = computePrefill(base)
    assert.deepEqual(p.values, { host: A, dir: '', workflow: '', model: '', params: '' })
    assert.deepEqual(p.marks, {})
  })

  it('没有可选主机：主机留空，不报错', () => {
    assert.equal(computePrefill({ ...base, hosts: [host(GONE, 'delta', { status: 'disabled' })] }).values.host, '')
    assert.equal(computePrefill({ ...base, hosts: [] }).values.host, '')
  })

  it('从会话页进入：工作流编号、主机、目录都来自这个会话，并标明来源', () => {
    const p = computePrefill({ ...base, session: session({ host: B, hosts: [B], dir: '/srv/now' }) })
    assert.deepEqual(p.values, { host: B, dir: '/srv/now', workflow: 'wf-now', model: '', params: '' })
    assert.deepEqual(p.marks, { host: { from: 'session' }, dir: { from: 'session' }, workflow: { from: 'session' } })
  })

  it('会话所在的主机现在不能选（已停用）：不硬塞，主机落回默认；工作流编号照带', () => {
    const p = computePrefill({ ...base, session: session({ host: GONE, hosts: [GONE], dir: '/srv/now' }) })
    assert.equal(p.values.host, A)
    assert.equal(p.marks.host, undefined)
    assert.equal(p.values.workflow, 'wf-now')
    // 目录是会话所在主机上的路径，这台不是它：不带
    assert.equal(p.values.dir, '')
  })

  it('会话没能唯一确定主机、但有好几台同名主机：取其中第一台能选的', () => {
    const p = computePrefill({ ...base, session: session({ host: undefined, hosts: [GONE, B, A] }) })
    assert.equal(p.values.host, B)
    assert.deepEqual(p.marks.host, { from: 'session' })
    assert.equal(p.values.dir, '/srv/now')
  })

  it('会话没上报主机（hosts 空）：目录对哪台主机都当作可用，主机落回默认', () => {
    const p = computePrefill({ ...base, session: session({ host: undefined, hosts: [] }) })
    assert.equal(p.values.host, A)
    assert.equal(p.marks.host, undefined)
    assert.equal(p.values.dir, '/srv/now')
    assert.deepEqual(p.marks.dir, { from: 'session' })
  })

  it('会话没登记目录：目录不从会话来；工作流编号两端空白被去掉', () => {
    const p = computePrefill({ ...base, session: session({ workflowId: '  wf-now ', dir: '' }) })
    assert.equal(p.values.dir, '')
    assert.equal(p.values.workflow, 'wf-now')
    // 工作流编号是空白 = 没有会话上下文
    assert.deepEqual(computePrefill({ ...base, session: session({ workflowId: '   ' }) }).marks, {})
  })

  it('没有会话：沿用同引擎最近创建的预设（存档里排在最后的那条）的主机、目录、模型', () => {
    const launchers = [cli('旧', A, '/srv/old', { model: 'm-old' }), cli('新', B, '/srv/new', { model: 'm-new' })]
    assert.equal(lastPreset(launchers, 'cli')?.name, '新')
    const p = computePrefill({ ...base, launchers })
    assert.deepEqual(p.values, { host: B, dir: '/srv/new', workflow: '', model: 'm-new', params: '' })
    const last = { from: 'last', preset: '新' }
    assert.deepEqual(p.marks, { host: last, dir: last, model: last })
  })

  it('别的引擎的预设、旧版交互式预设都不参与', () => {
    const launchers = [cli('老 CLI', B, '/srv/cli', { model: 'm-cli' }), sdk('SDK', A, '/srv/sdk', { model: 'm-sdk' }), legacy('终端', OFF, '/srv/legacy')]
    assert.equal(lastPreset(launchers, 'cli')?.name, '老 CLI')
    assert.equal(lastPreset(launchers, 'sdk')?.name, 'SDK')
    assert.equal(lastPreset([legacy('终端', OFF, '/x')], 'cli'), undefined)
    assert.equal(computePrefill({ ...base, launchers }).values.model, 'm-cli')
    assert.equal(computePrefill({ ...base, engine: 'sdk', launchers }).values.model, 'm-sdk')
    // 只有旧版预设：等于没有来源
    assert.deepEqual(computePrefill({ ...base, launchers: [legacy('终端', OFF, '/x')] }).marks, {})
  })

  it('SDK：模型参数一并沿用（每行一个）；CLI 没有这一项', () => {
    const launchers = [sdk('S1', A, '/srv/s', { model: 'claude-x', sdk: { model_params: ['reasoning_effort=max', 'context=300k'] } })]
    const p = computePrefill({ ...base, engine: 'sdk', launchers })
    assert.equal(p.values.params, 'reasoning_effort=max\ncontext=300k')
    assert.deepEqual(p.marks.params, { from: 'last', preset: 'S1' })
    // CLI 页上看不到 SDK 预设，更不会带参数
    assert.equal(computePrefill({ ...base, launchers }).values.params, '')
  })

  it('最近那条没写模型：就是没有，不再往更早的预设里找（来源要说得清）', () => {
    const launchers = [cli('早', A, '/srv/a', { model: 'm-early' }), cli('晚', A, '/srv/b')]
    const p = computePrefill({ ...base, launchers })
    assert.equal(p.values.model, '')
    assert.equal(p.marks.model, undefined)
    assert.equal(p.values.dir, '/srv/b')
  })

  it('最近那条的主机现在不能选：主机落回默认；目录取这台主机上最近的同引擎预设；模型与主机无关，照带', () => {
    const launchers = [cli('在 A', A, '/srv/on-a', { model: 'm-a' }), cli('在已停用的主机', GONE, '/srv/gone', { model: 'm-gone' })]
    const p = computePrefill({ ...base, launchers })
    assert.equal(p.values.host, A)
    assert.equal(p.marks.host, undefined)
    assert.equal(p.values.dir, '/srv/on-a')
    assert.deepEqual(p.marks.dir, { from: 'last', preset: '在 A' })
    assert.equal(p.values.model, 'm-gone')
  })

  it('目录只在确定属于这台主机时才带：这台主机上还没有预设就留空', () => {
    const launchers = [cli('在 B', B, '/srv/on-b', { model: 'm' })]
    const p = computePrefill({ ...base, launchers, host: A })
    assert.equal(p.values.host, A)
    assert.equal(p.values.dir, '')
    assert.equal(p.values.model, 'm')
  })

  it('会话优先于最近的预设（主机、目录），模型仍沿用最近的预设', () => {
    const launchers = [cli('别处', B, '/srv/else', { model: 'm-else' })]
    const p = computePrefill({ ...base, launchers, session: session() })
    assert.equal(p.values.host, A)
    assert.equal(p.values.dir, '/srv/now')
    assert.deepEqual(p.marks.host, { from: 'session' })
    assert.deepEqual(p.marks.model, { from: 'last', preset: '别处' })
  })

  it('人选定了主机（host 参数）：不再推主机；目录按这台主机算——会话在这台就用会话的，否则用这台上最近的预设', () => {
    const launchers = [cli('在 B', B, '/srv/on-b')]
    const s = session()
    assert.equal(computePrefill({ ...base, launchers, session: s, host: A }).values.dir, '/srv/now')
    const onB = computePrefill({ ...base, launchers, session: s, host: B })
    assert.equal(onB.values.host, B)
    assert.equal(onB.values.dir, '/srv/on-b')
    assert.equal(onB.marks.host, undefined)
    assert.equal(computePrefill({ ...base, session: s, host: OFF }).values.dir, '')
  })
})

describe('reconcilePrefill：表单里换主机 / 引擎之后重算', () => {
  const launchers = [cli('在 B', B, '/srv/on-b', { model: 'm-b' }), cli('在 A', A, '/srv/on-a', { model: 'm-a' })]
  const ctx = { engine: 'cli' as const, launchers, hosts }
  const opened = (): Prefill => computePrefill({ ...ctx })

  it('没动过的目录跟着换了的主机走，主机本身的标注去掉（是人选的）', () => {
    const p = opened()
    assert.equal(p.values.host, A)
    const r = reconcilePrefill({ ...p.values, host: B }, p, ctx)
    assert.equal(r.next.host, B)
    assert.equal(r.next.dir, '/srv/on-b')
    assert.deepEqual(r.applied.marks.dir, { from: 'last', preset: '在 B' })
    assert.equal(r.applied.marks.host, undefined)
    assert.equal(r.next.model, 'm-a', '模型与主机无关，不变')
  })

  it('换到一台没有可参考预设的主机：没动过的目录清空（旧路径不属于这台主机）', () => {
    const p = opened()
    const r = reconcilePrefill({ ...p.values, host: OFF }, p, ctx)
    assert.equal(r.next.dir, '')
    assert.equal(r.applied.marks.dir, undefined)
  })

  it('改过的字段不被覆盖，它的标注也随之去掉', () => {
    const p = opened()
    const r = reconcilePrefill({ ...p.values, host: B, dir: '/my/own', model: 'my-model' }, p, ctx)
    assert.equal(r.next.dir, '/my/own')
    assert.equal(r.next.model, 'my-model')
    assert.equal(r.applied.marks.dir, undefined)
    assert.equal(r.applied.marks.model, undefined)
    // 再换一次主机，仍然算改过
    const again = reconcilePrefill({ ...r.next, host: A }, r.applied, ctx)
    assert.equal(again.next.dir, '/my/own')
    assert.equal(again.next.model, 'my-model')
  })

  it('换引擎：没动过的主机、模型、参数按新引擎的最近预设重算', () => {
    const both = [...launchers, sdk('SDK 预设', B, '/srv/sdk-b', { model: 'sdk-model', sdk: { model_params: ['context=300k'] } })]
    const p = computePrefill({ engine: 'cli', launchers: both, hosts })
    assert.equal(p.values.host, A)
    const toSdk = { engine: 'sdk' as const, launchers: both, hosts }
    const r = reconcilePrefill(p.values, p, toSdk)
    assert.deepEqual(r.next, { host: B, dir: '/srv/sdk-b', workflow: '', model: 'sdk-model', params: 'context=300k' })
    // 换回去：参数没有了（CLI 没有这一项），模型回到 CLI 那条
    const back = reconcilePrefill(r.next, r.applied, ctx)
    assert.deepEqual(back.next, { host: A, dir: '/srv/on-a', workflow: '', model: 'm-a', params: '' })
  })

  it('换引擎时主机是人选的：保留它，只重算目录与模型', () => {
    const both = [...launchers, sdk('SDK 预设', B, '/srv/sdk-b', { model: 'sdk-model' })]
    const p = computePrefill({ engine: 'cli', launchers: both, hosts })
    const r = reconcilePrefill({ ...p.values, host: OFF }, p, { engine: 'sdk', launchers: both, hosts })
    assert.equal(r.next.host, OFF)
    assert.equal(r.next.dir, '')
    assert.equal(r.next.model, 'sdk-model')
  })

  it('幂等：用重算的结果再重算一次，什么都不变（主机被重算写回表单时会再触发一次）', () => {
    const both = [...launchers, sdk('SDK 预设', B, '/srv/sdk-b', { model: 'sdk-model' })]
    const p = computePrefill({ engine: 'cli', launchers: both, hosts })
    const toSdk = { engine: 'sdk' as const, launchers: both, hosts }
    const r1 = reconcilePrefill(p.values, p, toSdk)
    const r2 = reconcilePrefill(r1.next, r1.applied, toSdk)
    assert.deepEqual(r2.next, r1.next)
    assert.deepEqual(r2.applied, r1.applied)
  })

  it('会话带来的工作流编号：换主机 / 引擎都不丢', () => {
    const s = session()
    const p = computePrefill({ ...ctx, session: s })
    const r = reconcilePrefill({ ...p.values, host: B }, p, { ...ctx, session: s })
    assert.equal(r.next.workflow, 'wf-now')
    assert.deepEqual(r.applied.marks.workflow, { from: 'session' })
    // 会话的目录在 A 上；换到 B：没动过的目录不再带它
    assert.equal(r.next.dir, '/srv/on-b')
  })
})

describe('标注与撤销', () => {
  const launchers = [cli('上一个', A, '/srv/a', { model: 'm-a' })]
  const p = computePrefill({ engine: 'cli', launchers, hosts, session: session({ host: B, hosts: [B], dir: '/srv/now' }) })

  it('visibleMarks：值还是预填的才显示；改过、清空了就不显示', () => {
    assert.deepEqual(Object.keys(visibleMarks(p.values, p)).sort(), ['dir', 'host', 'model', 'workflow'])
    assert.equal(visibleMarks({ ...p.values, dir: '/srv/other' }, p).dir, undefined)
    assert.equal(visibleMarks({ ...p.values, model: '' }, p).model, undefined)
    assert.deepEqual(visibleMarks(p.values, null), {})
  })

  it('clearPrefill：还带着预填值的回到「新建」原来的样子；改过的字段不动', () => {
    const cleared = clearPrefill({ ...p.values, dir: '/my/own' }, p, A)
    assert.deepEqual(cleared, { host: A, dir: '/my/own', workflow: '', model: '', params: '' })
  })

  it('prefillNote：来源写在明处；名字太长截断', () => {
    assert.equal(prefillNote({ from: 'session' }), '来自当前会话')
    assert.equal(prefillNote({ from: 'last', preset: '上一个' }), '沿用最近创建的预设「上一个」')
    assert.equal(prefillNote({ from: 'last', preset: '一二三四五六七八九十一二三四五六七八九十一二三四五六七八九十' }), '沿用最近创建的预设「一二三四五六七八九十一二三四五六七八九十一二三四…」')
    assert.equal(prefillNote({ from: 'last' }), '沿用最近创建的预设')
  })

  it('prefillBanner：说预填了几项、哪几项；没有标注时不显示', () => {
    assert.equal(prefillBanner(p.marks), '已预填 4 项（主机、目录、工作流编号、模型），来源写在各字段下面。不对的直接改，改过的字段不会再被覆盖。')
    assert.equal(prefillBanner({}), '')
    // 改过的字段不再算（横幅跟着 visibleMarks 走）
    assert.equal(prefillBanner(visibleMarks({ ...p.values, dir: '/srv/other', model: '' }, p)), '已预填 2 项（主机、工作流编号），来源写在各字段下面。不对的直接改，改过的字段不会再被覆盖。')
  })
})

describe('草稿的读写', () => {
  it('prefillValuesOf / applyPrefillValues：CLI 草稿没有模型参数这一项，不写', () => {
    const d = headlessDraft(A, 'cli')
    applyPrefillValues(d, { host: B, dir: '/srv/x', workflow: 'wf-x', model: 'm', params: 'a=1' })
    assert.deepEqual(prefillValuesOf(d), { host: B, dir: '/srv/x', workflow: 'wf-x', model: 'm', params: '' })
    assert.equal('sdk' in d.run, false)
  })

  it('SDK 草稿：模型参数写进 SDK 开关里；读出来与写进去一致', () => {
    const d = headlessDraft(A, 'sdk')
    const v = { host: B, dir: '/srv/x', workflow: 'wf-x', model: 'm', params: 'a=1\nb=2' }
    applyPrefillValues(d, v)
    assert.equal(d.run.sdk?.params, 'a=1\nb=2')
    assert.deepEqual(prefillValuesOf(d), v)
    assert.deepEqual(prefillValuesOf(headlessDraft(A, 'cli')), { ...blankPrefillValues(), host: A })
  })
})
