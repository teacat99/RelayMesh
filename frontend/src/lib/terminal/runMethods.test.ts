// 运行：pnpm --dir frontend run test:unit
// 页头「运行」面板的纯逻辑（#383）：方式清单、打开时落在哪、左栏每项的一行状态。
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { GuiWakeConfig, HostView, SessionLauncherView, SessionLaunchersView } from '../../api/terminal'
import {
  RUN_METHODS,
  clockOfDay,
  clockText,
  guiStatus,
  isMethodId,
  liveBlockReason,
  liveBlocked,
  methodOf,
  ownRunActive,
  presetEngine,
  presetStatus,
  resolveMethod,
  resolveSegment,
  runBadge,
  runningCount,
  visibleMethods,
  type GuiLoadState,
} from './runMethods'

const WF = 'wf-web-20261019-abc123'
const HOST_A = 'RM-AAAA-BBBB-CCCC-DDDD'
const HOST_B = 'RM-EEEE-FFFF-GGGG-HHHH'

const host = (over: Partial<HostView> = {}): HostView =>
  ({ machine_code: HOST_A, remark: '', status: 'enabled', temporary: false, online: true, hostname: 'desk', os: 'windows', arch: 'x64', ...over }) as HostView

const preset = (over: Partial<SessionLauncherView> = {}): SessionLauncherView =>
  ({ id: 'p1', name: '续聊', host: HOST_A, dir: '/work', posture: 'allowlist', max_run_seconds: 600, can_run: true, busy: false, last_run: null, ...over }) as SessionLauncherView

const view = (over: Partial<SessionLaunchersView> = {}): SessionLaunchersView =>
  ({ workflow_id: WF, hosts: [HOST_A], presets: [], ...over }) as SessionLaunchersView

// 服务端把「这个预设上一次运行没结束」与「会话里已经有智能体在运行」两个原因都算成 busy（session_launchers.go）：
// 前者是预设自己在运行，后者只是会话被占用——#384 用户反馈「没有运行却显示 1 个运行中」就是把后者也数成了运行。
const RUN_ACTIVE = { code: 'run_active', message: '这个预设上一次运行还没结束（运行编号 r1），等它结束再运行；到 ExecMesh 里可以取消它' }
const CONV_LIVE = { code: 'conversation_live', message: '这个工作流里已经有智能体在运行（工作中）：不用再新开一个，再开会重复接入同一个会话。等它停下来、或者掉线之后再运行' }
const ACTIVE_RUN = { run_id: 'r1', state: 'running' as const, active: true, created_at: '2026-12-06T00:00:00Z' }
/** 会话里的智能体在工作：预设 busy、不能运行，但没有任何一次预设运行。 */
const liveBlockedPreset = (over: Partial<SessionLauncherView> = {}) => preset({ busy: true, can_run: false, issues: [CONV_LIVE], ...over })

describe('启动方式清单', () => {
  it('清单是数据驱动的：每项有名字、一句话、唯一的编号；GUI 唤醒带「运行 / 目标设置」两段，Cursor SDK 带「运行 / 环境与设置」两段，续聊预设没有分段', () => {
    const ids = RUN_METHODS.map(m => m.id)
    assert.deepEqual(ids, ['preset', 'sdk', 'gui'], '续聊预设在前（原「终端」按钮），同类的 Cursor SDK 紧跟其后，GUI 唤醒在最后')
    assert.equal(new Set(ids).size, ids.length)
    for (const m of RUN_METHODS) {
      assert.ok(m.label.trim(), `${m.id} 有名字`)
      assert.ok(m.summary.trim(), `${m.id} 有一句话`)
    }
    // 三个方式的名字统一成「Cursor CLI / Cursor SDK / Cursor GUI」（用户追加 #20783：原来是「续聊预设 / Cursor SDK / GUI 唤醒」，写法不统一）：
    // 左栏、手机分段、右栏标题与分支面板的「配置…」按钮都从这里取名，改名只在这一处
    assert.deepEqual(RUN_METHODS.map(m => m.label), ['Cursor CLI', 'Cursor SDK', 'Cursor GUI'])
    assert.deepEqual(methodOf('preset')?.segments, [])
    // #384 二期：Cursor SDK 多了一个「环境与设置」分段（垫片与桥的检测 / 安装 / 更新 / 回退、Hub 保管的 Key）；续聊预设仍没有分段
    assert.deepEqual(methodOf('sdk')?.segments.map(s => s.id), ['run', 'settings'])
    assert.deepEqual(methodOf('gui')?.segments.map(s => s.id), ['run', 'settings'])
    // 「目标设置」是服务端文案与 e2e 一直在用的叫法，分段名字不能改走
    assert.equal(methodOf('gui')?.segments.find(s => s.id === 'settings')?.label, '目标设置')
    // 「环境与设置」同样是服务端文案里写死的叫法（sdk_settings.go：「在「环境与设置」里填「Hub 对外地址」」），不能改走
    assert.equal(methodOf('sdk')?.segments.find(s => s.id === 'settings')?.label, '环境与设置')
    assert.equal(methodOf('sdk')?.segments.find(s => s.id === 'run')?.label, '运行')
    assert.match(methodOf('sdk')?.summary ?? '', /环境与设置/, '一句话里要提到新分段，不然没人知道有它')
    assert.equal(methodOf('nope'), undefined)
    assert.equal(methodOf(undefined), undefined)
  })

  it('isMethodId 只认清单里的编号', () => {
    assert.equal(isMethodId('preset'), true)
    assert.equal(isMethodId('gui'), true)
    assert.equal(isMethodId('sdk'), true)
    for (const bad of ['', 'cli', 'SDK', 'GUI', undefined, null, 1, {}]) assert.equal(isMethodId(bad), false, String(bad))
  })

  it('visibleMethods：GUI 唤醒按工作流配目标，没有工作流编号的会话看不到它', () => {
    assert.deepEqual(visibleMethods({ hasWorkflow: true }).map(m => m.id), ['preset', 'sdk', 'gui'])
    assert.deepEqual(visibleMethods({ hasWorkflow: false }).map(m => m.id), ['preset', 'sdk'])
  })
})

describe('打开时落在哪个方式 / 分段', () => {
  const both = visibleMethods({ hasWorkflow: true })
  const onlyPreset = visibleMethods({ hasWorkflow: false })

  it('明确指定的最优先，其次是上次选的，最后是清单第一个', () => {
    assert.equal(resolveMethod('gui', 'preset', both), 'gui')
    assert.equal(resolveMethod(undefined, 'gui', both), 'gui')
    assert.equal(resolveMethod(undefined, undefined, both), 'preset')
    assert.equal(resolveMethod('preset', 'gui', both), 'preset')
  })

  it('指定的或记住的方式此刻不可选：退到下一档，不报错', () => {
    assert.equal(resolveMethod('gui', undefined, onlyPreset), 'preset', '没有工作流时指定 GUI 退回第一个')
    assert.equal(resolveMethod('gui', 'preset', onlyPreset), 'preset')
    assert.equal(resolveMethod(undefined, 'gui', onlyPreset), 'preset', '上次选了 GUI、这个会话没有工作流')
    assert.equal(resolveMethod('bogus', 'gui', both), 'gui', '指定的不认识：看记住的')
    assert.equal(resolveMethod('bogus', 'alsobogus', both), 'preset')
  })

  it('Cursor SDK 是一个可记住、可指定的方式；没有工作流时它仍然可选（不依赖工作流）', () => {
    assert.equal(resolveMethod('sdk', 'preset', both), 'sdk')
    assert.equal(resolveMethod(undefined, 'sdk', both), 'sdk')
    assert.equal(resolveMethod('sdk', 'gui', onlyPreset), 'sdk')
    assert.equal(resolveMethod(undefined, 'sdk', onlyPreset), 'sdk')
  })

  it('清单被清空时有兜底，不返回 undefined', () => {
    assert.equal(resolveMethod('gui', 'gui', []), 'preset')
  })

  it('resolveSegment：方式有这个分段才用，否则回到「运行」', () => {
    assert.equal(resolveSegment('gui', 'settings'), 'settings')
    assert.equal(resolveSegment('gui', 'run'), 'run')
    assert.equal(resolveSegment('gui', undefined), 'run')
    assert.equal(resolveSegment('gui', 'bogus'), 'run')
    assert.equal(resolveSegment('preset', 'settings'), 'run', '续聊预设没有「目标设置」分段')
    assert.equal(resolveSegment('sdk', 'settings'), 'settings', 'Cursor SDK 有「环境与设置」分段（#384 二期）')
    assert.equal(resolveSegment('sdk', 'bogus'), 'run')
    assert.equal(resolveSegment('sdk', undefined), 'run')
  })
})

describe('clockText', () => {
  it('分:秒，向上取整到秒，不出现负数', () => {
    const cases: Array<[number, string]> = [
      [0, '0:00'], [1, '0:01'], [999, '0:01'], [1000, '0:01'], [1001, '0:02'], [59_000, '0:59'], [60_000, '1:00'],
      [252_000, '4:12'], [300_000, '5:00'], [3_599_000, '59:59'], [3_600_000, '60:00'], [-5000, '0:00'],
    ]
    for (const [ms, want] of cases) assert.equal(clockText(ms), want, `clockText(${ms})`)
  })
})

describe('presetStatus：续聊预设在左栏上的一行', () => {
  it('终端功能没开：bad，其余数据都不看', () => {
    assert.deepEqual(presetStatus({ view: view({ presets: [preset()] }), knownPresets: 3, gateOpen: false }), { text: '终端功能未开启', tone: 'bad' })
    assert.deepEqual(presetStatus({ view: null, knownPresets: 0, gateOpen: false }), { text: '终端功能未开启', tone: 'bad' })
  })

  it('还读不到这个会话的视图：用全部预设的个数兜底', () => {
    assert.deepEqual(presetStatus({ view: null, knownPresets: 4, gateOpen: true }), { text: '4 个预设', tone: 'neutral' })
    assert.deepEqual(presetStatus({ view: undefined, knownPresets: 0, gateOpen: true }), { text: '还没有预设', tone: 'neutral' })
  })

  it('这个会话没有对应预设：能一键建就这么说', () => {
    assert.deepEqual(presetStatus({ view: view({ presets: [], suggest: { name: 'x' } as SessionLaunchersView['suggest'] }), knownPresets: 2, gateOpen: true }), { text: '可一键创建预设', tone: 'neutral' })
    assert.deepEqual(presetStatus({ view: view({ presets: [] }), knownPresets: 2, gateOpen: true }), { text: '还没有预设', tone: 'neutral' })
  })

  it('有预设：写个数；预设自己有运行在进行的（最近一次没结束，或服务端说 run_active）再写几个，用 good', () => {
    assert.deepEqual(presetStatus({ view: view({ presets: [preset(), preset({ id: 'p2' })] }), knownPresets: 0, gateOpen: true }), { text: '2 个预设', tone: 'neutral' })
    const byLastRun = presetStatus({ view: view({ presets: [preset({ last_run: ACTIVE_RUN }), preset({ id: 'p2' })] }), knownPresets: 0, gateOpen: true })
    assert.deepEqual(byLastRun, { text: '2 个预设 · 1 个运行中', tone: 'good' })
    const byIssue = presetStatus({ view: view({ presets: [preset({ busy: true, can_run: false, issues: [RUN_ACTIVE] }), preset({ id: 'p2' })] }), knownPresets: 0, gateOpen: true })
    assert.deepEqual(byIssue, { text: '2 个预设 · 1 个运行中', tone: 'good' }, '服务端说上一次运行没结束（run_active）也算，即使这一轮视图里 last_run 还没带上')
    const mixed = presetStatus({
      view: view({ presets: [preset({ last_run: ACTIVE_RUN }), preset({ id: 'p2', busy: true, issues: [RUN_ACTIVE] }), preset({ id: 'p3' })] }),
      knownPresets: 0,
      gateOpen: true,
    })
    assert.deepEqual(mixed, { text: '3 个预设 · 2 个运行中', tone: 'good' })
    // 上一次运行已经结束：不算在运行
    const done = presetStatus({ view: view({ presets: [preset({ last_run: { run_id: 'r1', state: 'succeeded', active: false, created_at: '2026-12-06T00:00:00Z' } })] }), knownPresets: 0, gateOpen: true })
    assert.deepEqual(done, { text: '1 个预设', tone: 'neutral' })
  })

  it('#384 用户反馈：没有任何预设运行过、只是会话里的智能体在工作（busy 且 conversation_live）——不能写「运行中」，写「会话占用中」并带原因', () => {
    const live = view({ presets: [liveBlockedPreset(), liveBlockedPreset({ id: 'p2' })] })
    assert.deepEqual(presetStatus({ view: live, knownPresets: 0, gateOpen: true }), { text: '2 个预设 · 会话占用中', tone: 'neutral', hint: CONV_LIVE.message })
    assert.equal(runningCount(live), 0, '会话被占用不是预设在运行')
    // 服务端没带原因（旧版 Hub 的极端情况：busy 却没有 issues）：仍然不算运行，提示用通用的一句
    const noIssues = presetStatus({ view: view({ presets: [preset({ busy: true })] }), knownPresets: 0, gateOpen: true })
    assert.equal(noIssues.text, '1 个预设 · 会话占用中')
    assert.match(noIssues.hint ?? '', /已经有智能体在运行/)
  })

  it('自己的运行优先于会话占用：有预设真的在运行就写运行中，不再写占用', () => {
    const v = view({ presets: [preset({ last_run: ACTIVE_RUN, busy: true, issues: [RUN_ACTIVE, CONV_LIVE] }), liveBlockedPreset({ id: 'p2' })] })
    assert.deepEqual(presetStatus({ view: v, knownPresets: 0, gateOpen: true }), { text: '2 个预设 · 1 个运行中', tone: 'good' })
  })

  it('不 busy 的预设不会写「会话占用中」（主机离线之类的其它不能运行原因不算）', () => {
    const offline = preset({ can_run: false, busy: false, issues: [{ code: 'host_offline', message: '主机不在线' }] })
    assert.deepEqual(presetStatus({ view: view({ presets: [offline] }), knownPresets: 0, gateOpen: true }), { text: '1 个预设', tone: 'neutral' })
  })
})

describe('ownRunActive / liveBlocked / liveBlockReason：busy 的两个来源分开', () => {
  it('ownRunActive：最近一次运行没结束（含待批准），或服务端说 run_active；只是 busy 不算', () => {
    assert.equal(ownRunActive(preset({ last_run: ACTIVE_RUN })), true)
    assert.equal(ownRunActive(preset({ last_run: { ...ACTIVE_RUN, state: 'awaiting_approval' as never } })), true, '待批准也是进行中（active 为真）')
    assert.equal(ownRunActive(preset({ busy: true, issues: [RUN_ACTIVE] })), true)
    assert.equal(ownRunActive(preset({ busy: true, issues: [CONV_LIVE] })), false)
    assert.equal(ownRunActive(preset({ busy: true })), false)
    assert.equal(ownRunActive(preset({ last_run: { ...ACTIVE_RUN, state: 'succeeded' as never, active: false } })), false)
    assert.equal(ownRunActive(preset()), false)
  })

  it('liveBlocked：busy 且自己没在运行（也就是被会话里的智能体占着）', () => {
    assert.equal(liveBlocked(liveBlockedPreset()), true)
    assert.equal(liveBlocked(preset({ busy: true })), true)
    assert.equal(liveBlocked(preset({ busy: true, issues: [RUN_ACTIVE] })), false)
    assert.equal(liveBlocked(preset({ busy: true, last_run: ACTIVE_RUN })), false)
    assert.equal(liveBlocked(preset({ busy: false, issues: [CONV_LIVE] })), false, 'busy 才算：这是服务端对「现在不能运行」的归类')
    assert.equal(liveBlocked(preset()), false)
  })

  it('liveBlockReason：用服务端的原话（带智能体状态），没有就用通用一句', () => {
    assert.equal(liveBlockReason(liveBlockedPreset()), CONV_LIVE.message)
    assert.match(liveBlockReason(preset({ busy: true })), /已经有智能体在运行/)
    assert.equal(liveBlockReason(preset({ issues: [{ code: 'host_offline', message: '主机不在线' }] })), liveBlockReason(preset()), '别的原因不冒充')
  })
})

describe('presetStatus / runningCount 按引擎分开数（#384）：续聊预设与 Cursor SDK 是两个方式', () => {
  const sdkPreset = (over: Partial<SessionLauncherView> = {}) => preset({ id: 's1', engine: 'sdk', ...over })
  const active = { run_id: 'r1', state: 'running' as const, active: true, created_at: '2026-12-06T00:00:00Z' }
  const mix = view({ presets: [preset({ id: 'c1', last_run: active }), preset({ id: 'c2' }), sdkPreset({ last_run: active }), sdkPreset({ id: 's2' }), sdkPreset({ id: 's3' })] })

  it('presetEngine：没写 engine（旧版 Hub、CLI 预设）是 CLI；只有 sdk 才是 SDK；别的取值保守当 CLI', () => {
    assert.equal(presetEngine(preset()), 'cli')
    assert.equal(presetEngine(preset({ engine: 'cli' })), 'cli')
    assert.equal(presetEngine(preset({ engine: 'sdk' })), 'sdk')
    assert.equal(presetEngine({ engine: 'SDK' as never }), 'cli')
  })

  it('不给 engine 就是 CLI：SDK 预设不计入「续聊预设」的个数与运行数', () => {
    assert.deepEqual(presetStatus({ view: mix, knownPresets: 0, gateOpen: true }), { text: '2 个预设 · 1 个运行中', tone: 'good' })
    assert.deepEqual(presetStatus({ view: mix, knownPresets: 0, gateOpen: true, engine: 'cli' }), { text: '2 个预设 · 1 个运行中', tone: 'good' })
  })

  it('engine = sdk：只数 SDK 预设，也只数它们的运行', () => {
    assert.deepEqual(presetStatus({ view: mix, knownPresets: 0, gateOpen: true, engine: 'sdk' }), { text: '3 个预设 · 1 个运行中', tone: 'good' })
    const idle = view({ presets: [preset({ last_run: active }), sdkPreset()] })
    assert.deepEqual(presetStatus({ view: idle, knownPresets: 0, gateOpen: true, engine: 'sdk' }), { text: '1 个预设', tone: 'neutral' }, 'CLI 预设在跑不算 SDK 在跑')
  })

  it('会话占用（conversation_live）：两个方式各写各的「会话占用中」，运行数都是 0（用户截图里一次预设运行都没有，却两行都写「1 个运行中」）', () => {
    const live = view({ presets: [liveBlockedPreset({ id: 'c1' }), liveBlockedPreset({ id: 's1', engine: 'sdk' })] })
    const want = { text: '1 个预设 · 会话占用中', tone: 'neutral', hint: CONV_LIVE.message }
    assert.deepEqual(presetStatus({ view: live, knownPresets: 0, gateOpen: true }), want)
    assert.deepEqual(presetStatus({ view: live, knownPresets: 0, gateOpen: true, engine: 'sdk' }), want)
    assert.equal(runningCount(live), 0)
    assert.equal(runningCount(live, 'cli'), 0)
    assert.equal(runningCount(live, 'sdk'), 0)
    // 只有 SDK 预设被占用：CLI 行不受牵连；CLI 预设自己真在运行时，SDK 行仍然只写占用
    const sdkOnly = view({ presets: [preset({ id: 'c1' }), liveBlockedPreset({ id: 's1', engine: 'sdk' })] })
    assert.deepEqual(presetStatus({ view: sdkOnly, knownPresets: 0, gateOpen: true }), { text: '1 个预设', tone: 'neutral' })
    assert.deepEqual(presetStatus({ view: sdkOnly, knownPresets: 0, gateOpen: true, engine: 'sdk' }), want)
    const cliRunning = view({ presets: [preset({ id: 'c1', last_run: active }), liveBlockedPreset({ id: 's1', engine: 'sdk' })] })
    assert.deepEqual(presetStatus({ view: cliRunning, knownPresets: 0, gateOpen: true, engine: 'sdk' }), want)
    assert.deepEqual(presetStatus({ view: cliRunning, knownPresets: 0, gateOpen: true }), { text: '1 个预设 · 1 个运行中', tone: 'good' })
  })

  it('这个会话只有一种引擎的预设：另一个方式显示「还没有预设」，能一键创建就这么说', () => {
    const onlyCli = view({ presets: [preset()] })
    assert.deepEqual(presetStatus({ view: onlyCli, knownPresets: 0, gateOpen: true, engine: 'sdk' }), { text: '还没有预设', tone: 'neutral' })
    const withSuggest = view({ presets: [preset()], suggest: { name: 'x' } as SessionLaunchersView['suggest'] })
    assert.deepEqual(presetStatus({ view: withSuggest, knownPresets: 0, gateOpen: true, engine: 'sdk' }), { text: '可一键创建预设', tone: 'neutral' })
  })

  it('读不到视图：engine 不影响兜底（调用方传的是已按引擎筛过的个数）；终端没开照旧 bad', () => {
    assert.deepEqual(presetStatus({ view: null, knownPresets: 2, gateOpen: true, engine: 'sdk' }), { text: '2 个预设', tone: 'neutral' })
    assert.deepEqual(presetStatus({ view: mix, knownPresets: 2, gateOpen: false, engine: 'sdk' }), { text: '终端功能未开启', tone: 'bad' })
  })

  it('runningCount：不给 engine = 合计（徽标）；给了只数这个引擎；没有视图是 0', () => {
    assert.equal(runningCount(mix), 2)
    assert.equal(runningCount(mix, 'cli'), 1)
    assert.equal(runningCount(mix, 'sdk'), 1)
    assert.equal(runningCount(null, 'sdk'), 0)
    assert.equal(runningCount(undefined, 'cli'), 0)
  })
})

describe('guiStatus：GUI 唤醒在左栏上的一行', () => {
  const cfgOwn: GuiWakeConfig = { targets: [{ id: 't1', workflow_id: WF, host: HOST_A }], default: null }
  const base = { load: 'ready' as GuiLoadState, cfg: cfgOwn, workflowId: WF, hosts: [host()], lockedUntil: 0, now: 1_000_000 }

  it('Hub 版本不支持 / 读取失败：最先说，连冷却都不看', () => {
    assert.deepEqual(guiStatus({ ...base, load: 'unsupported', lockedUntil: base.now + 60_000 }), { text: 'Hub 版本不支持', tone: 'neutral' })
    assert.deepEqual(guiStatus({ ...base, load: 'error', lockedUntil: base.now + 60_000 }), { text: '读取失败', tone: 'warn' })
  })

  it('冷却中：剩余时间，warn；比「读取中」「没有目标」都先说（人最需要知道现在不能再点）', () => {
    assert.deepEqual(guiStatus({ ...base, lockedUntil: base.now + 252_000 }), { text: '冷却 4:12', tone: 'warn' })
    assert.deepEqual(guiStatus({ ...base, load: 'loading', lockedUntil: base.now + 1000 }), { text: '冷却 0:01', tone: 'warn' })
    assert.deepEqual(guiStatus({ ...base, cfg: null, lockedUntil: base.now + 1000 }), { text: '冷却 0:01', tone: 'warn' })
    // 到点即解除（now === lockedUntil 不算冷却）
    assert.equal(guiStatus({ ...base, lockedUntil: base.now }).text, '目标在线')
    assert.equal(guiStatus({ ...base, lockedUntil: base.now - 1 }).text, '目标在线')
  })

  it('读取中：不抢先说「没有目标」', () => {
    assert.deepEqual(guiStatus({ ...base, load: 'loading', cfg: null }), { text: '读取中…', tone: 'neutral' })
  })

  it('没配目标（也没有默认目标）：还没有目标', () => {
    assert.deepEqual(guiStatus({ ...base, cfg: { targets: [], default: null } }), { text: '还没有目标', tone: 'neutral' })
    assert.deepEqual(guiStatus({ ...base, cfg: null }), { text: '还没有目标', tone: 'neutral' })
    // 别的工作流的专属目标不算这个会话的
    assert.deepEqual(guiStatus({ ...base, cfg: { targets: [{ id: 't2', workflow_id: 'other', host: HOST_A }], default: null } }), { text: '还没有目标', tone: 'neutral' })
  })

  it('目标主机在线 good / 离线 warn；专属目标优先，没有专属才看默认目标', () => {
    assert.deepEqual(guiStatus(base), { text: '目标在线', tone: 'good' })
    assert.deepEqual(guiStatus({ ...base, hosts: [host({ online: false })] }), { text: '目标主机离线', tone: 'warn' })
    // 只有默认目标
    assert.deepEqual(guiStatus({ ...base, cfg: { targets: [], default: { host: HOST_B } }, hosts: [host({ machine_code: HOST_B })] }), { text: '目标在线', tone: 'good' })
    // 专属目标在线、默认目标离线：看专属的
    const both: GuiWakeConfig = { targets: [{ id: 't1', workflow_id: WF, host: HOST_A }], default: { host: HOST_B } }
    assert.equal(guiStatus({ ...base, cfg: both, hosts: [host(), host({ machine_code: HOST_B, online: false })] }).text, '目标在线')
    // 专属目标离线、默认目标在线：仍然看专属的（服务端也是先专属）
    assert.equal(guiStatus({ ...base, cfg: both, hosts: [host({ online: false }), host({ machine_code: HOST_B })] }).text, '目标主机离线')
  })

  it('目标主机不在主机清单里（停用 / 删除 / 还没读到）：按离线说，不当成在线', () => {
    assert.deepEqual(guiStatus({ ...base, hosts: [] }), { text: '目标主机离线', tone: 'warn' })
    assert.deepEqual(guiStatus({ ...base, hosts: null }), { text: '目标主机离线', tone: 'warn' })
    assert.deepEqual(guiStatus({ ...base, hosts: [host({ status: 'disabled' as HostView['status'] })] }), { text: '目标主机离线', tone: 'warn' })
  })

  it('目标里 host 为空（只填了仓库分组）：还没有目标', () => {
    assert.deepEqual(guiStatus({ ...base, cfg: { targets: [{ id: 't1', workflow_id: WF, host: '', repo: 'repo:github.com/a/b' }], default: null } }), { text: '还没有目标', tone: 'neutral' })
  })
})

describe('每个启动方式有一枚作用范围徽标（对齐设置页区块标题旁的徽标）', () => {
  it('清单里每项都写明配置存在哪、影响谁；两种方式的写法不同', () => {
    for (const m of RUN_METHODS) assert.ok(m.scope.trim(), `${m.id} 有作用范围`)
    assert.equal(methodOf('preset')?.scope, '所有项目 · 保存在 Hub')
    assert.equal(methodOf('sdk')?.scope, '所有项目 · 保存在 Hub', 'SDK 预设与续聊预设存在同一处')
    assert.equal(methodOf('gui')?.scope, '按会话设目标 · 可设默认')
  })
})

describe('runningCount / runBadge：页头「运行」按钮上的徽标（#383 二期）', () => {
  const NOW = new Date(2026, 11, 6, 14, 3, 9).getTime() // 本地时间 14:03:09（不依赖测试机的时区）
  const running = view({ presets: [preset({ busy: true, can_run: false, issues: [RUN_ACTIVE] }), preset({ id: 'p2' }), preset({ id: 'p3', last_run: ACTIVE_RUN })] })
  const idle = view({ presets: [preset(), preset({ id: 'p2', last_run: { run_id: 'r1', state: 'succeeded', active: false, created_at: '2026-12-06T00:00:00Z' } })] })
  const base = { view: null as SessionLaunchersView | null, gateOpen: true, lockedUntil: 0, now: NOW }

  it('runningCount：预设自己有运行在进行的（最近一次没结束 / run_active）才算；没有视图是 0；与左栏的「N 个运行中」同一个口径', () => {
    assert.equal(runningCount(running), 2)
    assert.equal(runningCount(idle), 0)
    assert.equal(runningCount(null), 0)
    assert.equal(runningCount(undefined), 0)
    assert.equal(runningCount(view({ presets: [] })), 0)
    assert.match(presetStatus({ view: running, knownPresets: 0, gateOpen: true }).text, /3 个预设 · 2 个运行中/)
  })

  it('#384 用户反馈：会话里的智能体在工作（预设 busy 但一次运行都没有）——页头不亮绿色的数字，也不算冷却：整个徽标不显示', () => {
    const live = view({ presets: [liveBlockedPreset(), liveBlockedPreset({ id: 'p2', engine: 'sdk' })] })
    assert.equal(runningCount(live), 0)
    assert.equal(runBadge({ ...base, view: live }), null)
    // 冷却照常：只剩 GUI 冷却的小点，不会被会话占用「补」成一个数字
    const b = runBadge({ ...base, view: live, lockedUntil: NOW + 30_000 })!
    assert.equal(b.count, 0)
    assert.equal(b.tone, 'warn')
    assert.equal(b.title, `GUI 唤醒冷却中，到 ${clockOfDay(NOW + 30_000)} 结束（刚发送过，或上次的结果不确定）`)
  })

  it('终端功能没开：什么都不显示，运行数与冷却都不看', () => {
    assert.equal(runBadge({ ...base, gateOpen: false, view: running, lockedUntil: NOW + 60_000 }), null)
  })

  it('没有运行、也不在冷却：不显示', () => {
    assert.equal(runBadge(base), null)
    assert.equal(runBadge({ ...base, view: idle }), null)
    assert.equal(runBadge({ ...base, view: view({ presets: [] }) }), null)
  })

  it('只有预设在运行：数字 = 运行数，绿色（good），提示写个数', () => {
    const b = runBadge({ ...base, view: running })
    assert.deepEqual(b, { count: 2, tone: 'good', title: '2 个续聊预设运行中' })
  })

  it('SDK 预设在运行：分开说，数字是两个引擎合计；只有 SDK 在跑时不再出现「续聊预设」', () => {
    const sdkRun = (id: string, over: Partial<SessionLauncherView> = {}) => preset({ id, engine: 'sdk', ...over })
    const onlySdk = view({ presets: [sdkRun('s1', { last_run: ACTIVE_RUN }), preset({ id: 'p2' })] })
    assert.deepEqual(runBadge({ ...base, view: onlySdk }), { count: 1, tone: 'good', title: '1 个 SDK 预设运行中' })
    const mixed = view({ presets: [sdkRun('s1', { last_run: ACTIVE_RUN }), preset({ id: 'p2', busy: true, issues: [RUN_ACTIVE] }), preset({ id: 'p3', last_run: ACTIVE_RUN })] })
    assert.deepEqual(runBadge({ ...base, view: mixed }), { count: 3, tone: 'good', title: '2 个续聊预设运行中；1 个 SDK 预设运行中' })
    const cooling = runBadge({ ...base, view: onlySdk, lockedUntil: NOW + 30_000 })!
    assert.equal(cooling.title, `1 个 SDK 预设运行中；GUI 唤醒冷却中，到 ${clockOfDay(NOW + 30_000)} 结束（刚发送过，或上次的结果不确定）`)
  })

  it('只有 GUI 冷却：数字 0（页头画成一个小点），琥珀色（warn），提示写结束的钟点与原因', () => {
    const b = runBadge({ ...base, lockedUntil: NOW + 125_000 })!
    assert.equal(b.count, 0)
    assert.equal(b.tone, 'warn')
    assert.equal(b.title, `GUI 唤醒冷却中，到 ${clockOfDay(NOW + 125_000)} 结束（刚发送过，或上次的结果不确定）`)
    assert.match(b.title, /到 14:05:14 结束/)
  })

  it('运行与冷却同时有：数字照写，整个徽标变琥珀色，提示两件事都说，运行在前', () => {
    const b = runBadge({ ...base, view: running, lockedUntil: NOW + 30_000 })!
    assert.equal(b.count, 2)
    assert.equal(b.tone, 'warn')
    assert.equal(b.title, `2 个续聊预设运行中；GUI 唤醒冷却中，到 ${clockOfDay(NOW + 30_000)} 结束（刚发送过，或上次的结果不确定）`)
  })

  it('冷却到点即解除：now === lockedUntil 不算冷却；差 1 毫秒还算', () => {
    assert.equal(runBadge({ ...base, lockedUntil: NOW }), null)
    assert.equal(runBadge({ ...base, lockedUntil: NOW - 1 }), null)
    assert.equal(runBadge({ ...base, lockedUntil: NOW + 1 })?.tone, 'warn')
    // 冷却过了但还有运行：只剩绿色的数字
    assert.deepEqual(runBadge({ ...base, view: running, lockedUntil: NOW - 5_000 }), { count: 2, tone: 'good', title: '2 个续聊预设运行中' })
  })

  it('clockOfDay：本地时间 HH:MM:SS，个位补零', () => {
    assert.equal(clockOfDay(new Date(2026, 0, 2, 3, 4, 5).getTime()), '03:04:05')
    assert.equal(clockOfDay(new Date(2026, 0, 2, 23, 59, 59).getTime()), '23:59:59')
    assert.equal(clockOfDay(new Date(2026, 0, 2, 0, 0, 0).getTime()), '00:00:00')
  })
})
