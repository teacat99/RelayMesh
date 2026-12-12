// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { HostView, LauncherRunPlan, LauncherRunView, TerminalLauncher } from '../../api/terminal'
import {
  DEFAULT_RUN_LIMIT_SEC,
  EXTRA_ARGS_SUMMARY_MAX,
  RUN_POLL_ACTIVE_MS,
  RUN_POLL_IDLE_MS,
  STOPPING_MAX_MS,
  STOP_ARM_MS,
  durationText,
  fmtMegabytes,
  otherRunCancellable,
  otherRunHint,
  otherRunSource,
  othersSummary,
  runHint,
  runMeta,
  runNotice,
  runPollDelay,
  runReadiness,
  runStatus,
  runSummary,
  runsJustEnded,
  runsActive,
  runStoppable,
  sdkOptionParts,
  sdkResourceHead,
  sdkResourceInfo,
  autoResumeLine,
  runFailureLine,
  stopButtonText,
  stopButtonTitle,
  stopNotice,
  stopPhase,
  untilText,
  withStopRequest,
  withoutStopRequest,
} from './launcherRun'

const NOW = Date.parse('2026-10-15T08:00:00Z')
const iso = (offsetSec: number) => new Date(NOW + offsetSec * 1000).toISOString()

const view = (over: Partial<LauncherRunView> = {}): LauncherRunView => ({
  run_id: 'run-1', state: 'succeeded', active: false, created_at: iso(-60), started_at: iso(-58), ended_at: iso(-30), duration_ms: 28_000, ...over,
})

const host = (over: Partial<HostView> = {}): HostView =>
  ({ machine_code: 'RM-7K2F-9XQ4-M3WD-8ABC', status: 'enabled', online: true, os: 'linux', sessions: [], ...over }) as HostView

describe('非交互续聊：运行状态', () => {
  it('各状态给出文字与色调；只有「运行中」转圈，待批准是在等人', () => {
    assert.deepEqual(runStatus(view({ state: 'running', active: true })), { label: '运行中', tone: 'neutral', busy: true })
    assert.deepEqual(runStatus(view({ state: 'awaiting_approval', active: true })), { label: '待批准', tone: 'warn', busy: false })
    assert.deepEqual(runStatus(view()), { label: '已结束 · 成功', tone: 'good', busy: false })
    assert.deepEqual(runStatus(view({ silent: true })), { label: '已结束 · 空转退出', tone: 'warn', busy: false })
    assert.deepEqual(runStatus(view({ state: 'failed', exit_code: 2 })), { label: '失败（退出码 2）', tone: 'bad', busy: false })
    assert.deepEqual(runStatus(view({ state: 'failed' })), { label: '失败', tone: 'bad', busy: false })
    // 到点被主机强制结束：写「达到运行时长上限」（#141），这是用满了时限而不是命令出错，所以是提醒色而不是错误色。
    assert.deepEqual(runStatus(view({ state: 'timeout', timeout_sec: 1800 })), { label: '达到运行时长上限', tone: 'warn', busy: false })
    assert.equal(runStatus(view({ state: 'cancelled' })).tone, 'neutral')
    assert.equal(runStatus(view({ state: 'rejected' })).label, '被拒绝')
    assert.equal(runStatus(view({ state: 'denied' })).label, '被拒绝')
    assert.equal(runStatus(view({ state: 'lost' })).tone, 'warn')
    assert.equal(runStatus(view({ state: 'something-new', active: true })).busy, true, '不认识的状态：原样显示，是否转圈看 active')
  })

  it('空转只对成功的运行说；失败的运行即使 silent 也按失败显示', () => {
    assert.equal(runStatus(view({ state: 'failed', exit_code: 1, silent: true })).label, '失败（退出码 1）')
  })

  it('用时的口语写法', () => {
    assert.equal(durationText(0), '不到 1 秒')
    assert.equal(durationText(400), '不到 1 秒')
    assert.equal(durationText(12_000), '12 秒')
    assert.equal(durationText(60_000), '1 分')
    assert.equal(durationText(185_000), '3 分 5 秒')
    assert.equal(durationText(3_600_000), '1 小时')
    assert.equal(durationText(3_720_000), '1 小时 2 分')
    assert.equal(durationText(undefined), '')
    assert.equal(durationText(-5), '')
    assert.equal(durationText(Number.NaN), '')
  })

  it('状态行后半段：结束的说多久以前与用时；进行中说什么时候开始', () => {
    assert.equal(runMeta(view(), NOW), '30 秒前 · 用时 28 秒')
    assert.equal(runMeta(view({ duration_ms: undefined }), NOW), '30 秒前')
    assert.equal(runMeta(view({ state: 'running', active: true, ended_at: undefined, duration_ms: undefined }), NOW), '58 秒前开始')
    assert.equal(runMeta(view({ state: 'running', active: true, started_at: undefined, ended_at: undefined }), NOW), '1 分钟前开始', '还没开始（提交中）退回创建时间')
  })

  it('最近会话的运行（#191）：状态行写明实际接上的对话（读到之前只写来源）；指定会话 / 新会话 / 旧版 Hub 没有这一段', () => {
    assert.equal(runMeta(view({ mode: 'continue', conversation: 'e33e27ef-0fbb-46e4-9446-5dee56ae61fa' }), NOW), '接上对话 e33e27ef… · 30 秒前 · 用时 28 秒')
    assert.equal(runMeta(view({ mode: 'continue' }), NOW), '最近会话 · 30 秒前 · 用时 28 秒')
    assert.equal(runMeta(view({ mode: 'continue', state: 'running', active: true, ended_at: undefined, duration_ms: undefined }), NOW), '最近会话 · 58 秒前开始')
    assert.equal(runMeta(view({ by: 'A', mode: 'continue', conversation: 'abcdef123456' }), NOW), '项目管理 Agent「A」发起 · 接上对话 abcdef12… · 30 秒前 · 用时 28 秒')
    for (const mode of ['resume', 'new', undefined] as const) {
      assert.equal(runMeta(view({ mode, conversation: 'abcdef123456' }), NOW), '30 秒前 · 用时 28 秒', String(mode))
    }
  })

  it('项目管理 Agent 发起的运行（#179）：状态行写明是谁，手动运行没有这一段', () => {
    assert.equal(runMeta(view({ by: '项目管理' }), NOW), '项目管理 Agent「项目管理」发起 · 30 秒前 · 用时 28 秒')
    assert.equal(runMeta(view({ by: '' }), NOW), '30 秒前 · 用时 28 秒')
    assert.equal(runMeta(view(), NOW), '30 秒前 · 用时 28 秒')
    // 与自动续跑的标记并存时发起者在最前面。
    assert.equal(
      runMeta(view({ by: 'A', auto: { enabled: true, max: 3, attempt: 1 } }), NOW),
      '项目管理 Agent「A」发起 · 自动续跑 1/3 · 30 秒前 · 用时 28 秒'
    )
  })

  it('补充说明：待批准、空转、状态丢失才有，成功与失败没有', () => {
    assert.match(runHint(view({ state: 'awaiting_approval', active: true })), /需批准.*ExecMesh/)
    assert.match(runHint(view({ silent: true })), /没有向 RelayMesh 发出任何消息/)
    assert.match(runHint(view({ state: 'lost' })), /主机重启或掉线/)
    // 到点结束：说清上限是多少、对话没有结束、想多跑一会儿去哪里调。
    assert.match(runHint(view({ state: 'timeout', timeout_sec: 1800 })), /最长运行时间（30 分钟）.*被主机强制结束.*对话本身没有结束.*「最长运行时间」调大/)
    assert.match(runHint(view({ state: 'timeout', timeout_sec: 7 * 24 * 3600 })), /（7 天）/)
    assert.doesNotMatch(runHint(view({ state: 'timeout' })), /（.*）/, '旧记录没有超时值：不写括号')
    assert.equal(runHint(view()), '')
    assert.equal(runHint(view({ state: 'failed', exit_code: 1 })), '')
    assert.equal(runHint(view({ state: 'failed', exit_code: 1, silent: true })), '', '失败的运行不提空转')
  })

  it('补充说明：被取消说清原因并告诉你对话没有结束；没有原因（旧记录）不编造', () => {
    assert.match(
      runHint(view({ state: 'cancelled', why: '终端总闸关闭（服务端的终端功能被整体停用），进行中的运行被一并取消' })),
      /^被取消：终端总闸关闭.*被一并取消。对话本身没有结束，可以再点「运行」接着聊。$/,
    )
    assert.equal(runHint(view({ state: 'cancelled' })), '')
    // 没跑起来的失败 / 被拒绝：原因就是解释；有退出码的失败仍然什么都不加。
    assert.equal(runHint(view({ state: 'failed', why: '无法连接到 SSH 主机' })), '无法连接到 SSH 主机')
    assert.equal(runHint(view({ state: 'rejected', why: '被你拒绝' })), '被你拒绝')
    assert.equal(runHint(view({ state: 'failed', exit_code: 2, why: '不该出现' })), '')
    assert.equal(runHint(view({ why: '成功的运行没有原因' })), '')
  })
})

describe('非交互续聊：能不能运行', () => {
  it('主机的原因优先：缺失 / 离线 / 未启用 / SSH', () => {
    assert.deepEqual(runReadiness(host(), undefined), { ok: true })
    assert.deepEqual(runReadiness(undefined, undefined), { ok: false, text: '主机已不在列表里（可能被删除了）' })
    assert.deepEqual(runReadiness(host({ online: false }), undefined), { ok: false, text: '主机离线' })
    assert.deepEqual(runReadiness(host({ status: 'disabled' }), undefined), { ok: false, text: '主机未启用' })
    assert.deepEqual(runReadiness(host({ kind: 'ssh' } as Partial<HostView>), undefined), { ok: false, text: '暂不支持 SSH 主机' })
  })

  it('Windows 主机和其他主机一样可以运行（#178）；上一次还在跑不能再点', () => {
    assert.deepEqual(runReadiness(host({ os: 'windows' }), undefined), { ok: true })
    assert.deepEqual(runReadiness(host({ os: 'Windows 11 Pro' }), view({ state: 'running', active: true })), { ok: false, text: '上一次运行还没结束' })
    assert.deepEqual(runReadiness(host(), view({ state: 'running', active: true })), { ok: false, text: '上一次运行还没结束' })
    assert.deepEqual(runReadiness(host(), view({ state: 'awaiting_approval', active: true })), { ok: false, text: '上一次运行还没结束' })
    assert.deepEqual(runReadiness(host(), view()), { ok: true }, '上一次已经结束：可以再运行')
  })
})

describe('非交互续聊：清单与提示', () => {
  const l = (run: TerminalLauncher['run']): Pick<TerminalLauncher, 'run'> => ({ run })

  it('一句话说清会续哪个对话、用什么模型、什么权限姿态', () => {
    assert.equal(runSummary(l({ workflow_id: 'wf-1' })), '工作流 wf-1 里最近的对话 · 只放行白名单内的操作')
    assert.equal(
      runSummary(l({ conversation_id: 'e33e27ef-0fbb-46e4-9446-5dee56ae61fa', workflow_id: 'wf-1', model: 'claude-sonnet-5-5-max', posture: 'force' })),
      '固定对话 e33e27ef · claude-sonnet-5-5-max · 放开全部命令（--force）',
    )
    assert.equal(runSummary({}), '')
    // 设了最长运行时间才写；没设（默认 7 天）不占位置。
    assert.equal(runSummary(l({ workflow_id: 'wf-1', max_run_minutes: 30 })), '工作流 wf-1 里最近的对话 · 只放行白名单内的操作 · 最长运行 30 分钟')
    assert.equal(runSummary(l({ workflow_id: 'wf-1', posture: 'force', max_run_minutes: 120 })), '工作流 wf-1 里最近的对话 · 放开全部命令（--force） · 最长运行 2 小时')
    assert.equal(runSummary(l({ workflow_id: 'wf-1', max_run_minutes: 1440 })), '工作流 wf-1 里最近的对话 · 只放行白名单内的操作 · 最长运行 1 天')
    assert.doesNotMatch(runSummary(l({ workflow_id: 'wf-1', max_run_minutes: 0 })), /最长运行/)
  })

  it('额外参数（#435）：带了才写在权限姿态之后，没有就一个字都不多；过长的截短；空白不算', () => {
    assert.equal(runSummary(l({ workflow_id: 'wf-1', extra_args: '--no-wait-for-background' })), '工作流 wf-1 里最近的对话 · 只放行白名单内的操作 · 额外参数 --no-wait-for-background')
    assert.equal(
      runSummary(l({ workflow_id: 'wf-1', posture: 'force', extra_args: '--a --b', max_run_minutes: 30, auto_resume: true })),
      '工作流 wf-1 里最近的对话 · 放开全部命令（--force） · 额外参数 --a --b · 最长运行 30 分钟 · 异常退出自动续跑',
    )
    for (const none of [undefined, '', '   ']) {
      assert.equal(runSummary(l({ workflow_id: 'wf-1', extra_args: none })), '工作流 wf-1 里最近的对话 · 只放行白名单内的操作', JSON.stringify(none))
    }
    const long = `--x ${'y'.repeat(100)}`
    const shown = runSummary(l({ workflow_id: 'wf-1', extra_args: long }))
    assert.ok(shown.endsWith(`额外参数 ${long.slice(0, EXTRA_ARGS_SUMMARY_MAX)}…`), shown)
    assert.doesNotMatch(shown, new RegExp('y'.repeat(60)))
    // 刚好到上限不截
    const exact = `--x ${'y'.repeat(EXTRA_ARGS_SUMMARY_MAX - 4)}`
    assert.ok(runSummary(l({ workflow_id: 'wf-1', extra_args: exact })).endsWith(`额外参数 ${exact}`))
  })

  it('第一次运行时新开对话的预设：写明「第一次新开，之后接着」；固定了对话编号时以固定的为准', () => {
    assert.equal(
      runSummary(l({ workflow_id: 'wf-1', new_conversation: true, posture: 'force', max_run_minutes: 1440 })),
      '第一次新开对话，之后接着工作流 wf-1 里的对话 · 放开全部命令（--force） · 最长运行 1 天',
    )
    assert.equal(runSummary(l({ workflow_id: 'wf-1', conversation_id: 'chat-12345678', new_conversation: true })), '固定对话 chat-123 · 只放行白名单内的操作')
  })

  it('点「运行」之后的提示：新开对话的运行说明它只新开这一次', () => {
    const n = runNotice({ name: '启用 Agent · x', host: 'h', run_id: 'r1', run_state: 'running', posture: 'force', conversation_id: '', new_conversation: true })
    assert.equal(n.title, '已开始运行「启用 Agent · x」')
    assert.match(n.description, /新开了一个 Cursor CLI 对话/)
    assert.match(n.description, /不会再新开/)
    assert.doesNotMatch(n.description, /接着原对话/)
  })

  it('对话来源（#191）：清单里写明最近会话 / 新会话运行之后的去向；没设 source 的存量预设照旧', () => {
    assert.equal(runSummary(l({ workflow_id: 'wf-1', source: 'continue' })), '最近会话（接着目录里 Cursor CLI 认的最近对话） · 只放行白名单内的操作')
    assert.equal(runSummary(l({ workflow_id: 'wf-1', source: 'new' })), '第一次新开对话，之后接着工作流 wf-1 里的对话 · 只放行白名单内的操作')
    assert.equal(runSummary(l({ workflow_id: 'wf-1', source: 'new', after_new: 'remember' })), '第一次新开对话，之后接着工作流 wf-1 里的对话 · 只放行白名单内的操作')
    assert.equal(runSummary(l({ workflow_id: 'wf-1', source: 'new', after_new: 'stay' })), '新会话（每次运行都新开对话） · 只放行白名单内的操作')
    assert.equal(runSummary(l({ workflow_id: 'wf-1', source: 'new', after_new: 'continue' })), '新会话（第一次新开，成功后自动切成最近会话） · 只放行白名单内的操作')
    assert.equal(runSummary(l({ workflow_id: 'wf-1', source: 'resume' })), '工作流 wf-1 里最近的对话 · 只放行白名单内的操作')
    // 最近会话下 after_new 没有意义，不影响文字
    assert.equal(runSummary(l({ workflow_id: 'wf-1', source: 'continue', after_new: 'stay' })), '最近会话（接着目录里 Cursor CLI 认的最近对话） · 只放行白名单内的操作')
  })

  it('对话来源（#191）：点「运行」之后的提示按来源说明接哪个对话、之后会怎样', () => {
    const plan = (over: Partial<LauncherRunPlan>): LauncherRunPlan => ({ name: '续聊', host: 'h', run_id: 'r1', run_state: 'running', posture: 'allowlist', conversation_id: '', ...over })
    const stay = runNotice(plan({ new_conversation: true, after_new: 'stay' }))
    assert.match(stay.description, /新开了一个 Cursor CLI 对话/)
    assert.match(stay.description, /每次运行都会新开对话，不会接着这一个/)
    assert.doesNotMatch(stay.description, /不会再新开/)
    const sw = runNotice(plan({ new_conversation: true, after_new: 'continue' }))
    assert.match(sw.description, /运行成功之后，预设会自动切换成「最近会话」/)
    const keep = runNotice(plan({ new_conversation: true, after_new: 'remember' }))
    assert.match(keep.description, /之后再点「运行」都接着它，不会再新开/)
    const cont = runNotice(plan({ continue: true }))
    assert.match(cont.description, /接着这个目录里最近的 Cursor CLI 对话/)
    assert.match(cont.description, /--continue/)
    assert.match(cont.description, /接到哪个对话由 CLI 决定/)
    assert.doesNotMatch(cont.description, /新开了一个/)
    assert.doesNotMatch(cont.description, /接着原对话运行一次/)
  })

  it('点「运行」之后的提示：已开始 / 等批准，并带上服务端的前提提醒', () => {
    const plan = (over: Partial<LauncherRunPlan> = {}): LauncherRunPlan => ({
      name: '续聊', host: 'h', run_id: 'r1', run_state: 'running', posture: 'allowlist', conversation_id: 'chat-9', ...over,
    })
    const a = runNotice(plan())
    assert.equal(a.title, '已开始运行「续聊」')
    assert.match(a.description, /不打开终端/)
    const b = runNotice(plan({ run_state: 'awaiting_approval', warnings: ['白名单姿态：需要先放行 Mcp(...)'] }))
    assert.equal(b.title, '「续聊」等待批准')
    assert.match(b.description, /需批准/)
    assert.match(b.description, /白名单姿态/)
    // 预设设了时限才提醒（默认的 7 天不用说），并且写在前提提醒之前。
    const c = runNotice(plan({ max_run_seconds: 1800, warnings: ['白名单姿态：需要先放行 Mcp(...)'] }))
    assert.match(c.description, /这次运行最长 30 分钟，到点会被强制结束。\n白名单姿态/)
    assert.doesNotMatch(runNotice(plan({ max_run_seconds: DEFAULT_RUN_LIMIT_SEC })).description, /最长/)
    assert.doesNotMatch(runNotice(plan()).description, /最长/, '旧版 Hub 没有这个字段')
  })
})

describe('非交互续聊：运行刚结束就把预设读新（#191）', () => {
  const run = (run_id: string, active: boolean): LauncherRunView => ({ run_id, state: active ? 'running' : 'succeeded', active, created_at: '2026-10-22T00:00:00Z' })

  it('上一次还在进行、这一次结束了（或换成了另一条）才算刚结束', () => {
    assert.equal(runsJustEnded({ p1: run('r1', true) }, { p1: run('r1', false) }), true)
    assert.equal(runsJustEnded({ p1: run('r1', true) }, { p1: run('r2', true) }), true, '换了一条新的运行：上一条必然结束了')
    assert.equal(runsJustEnded({ p1: run('r1', true) }, {}), true, '运行记录没了（预设被删 / 记录被清）也要读新')
    assert.equal(runsJustEnded({ p1: run('r1', true) }, { p1: run('r1', true) }), false, '还在跑')
    assert.equal(runsJustEnded({ p1: run('r1', false) }, { p1: run('r1', false) }), false, '一直是结束的')
    assert.equal(runsJustEnded({ p1: run('r1', false) }, { p1: run('r2', true) }), false, '新开了一条：上一次本来就是结束的，不是「刚结束」')
    assert.equal(runsJustEnded({ p1: run('r1', true), p2: run('r3', false) }, { p1: run('r1', true), p2: run('r3', false) }), false)
    assert.equal(runsJustEnded({ p1: run('r1', true), p2: run('r3', true) }, { p1: run('r1', true), p2: run('r3', false) }), true, '多个预设里有一个结束就算')
  })

  it('第一次读（没有上一次的现状）不算，免得每次打开弹窗都多读一遍', () => {
    assert.equal(runsJustEnded(undefined, { p1: run('r1', false) }), false)
    assert.equal(runsJustEnded(null, {}), false)
    assert.equal(runsJustEnded({}, { p1: run('r1', true) }), false)
    assert.equal(runsJustEnded({ p1: run('r1', false) }, undefined), false)
  })
})

describe('非交互续聊：轮询节奏', () => {
  it('有运行在进行时勤一点，否则慢一点', () => {
    assert.equal(runsActive(undefined), false)
    assert.equal(runsActive(null), false)
    assert.equal(runsActive({}), false)
    assert.equal(runsActive({ a: view() }), false)
    assert.equal(runsActive({ a: view(), b: view({ state: 'running', active: true }) }), true)
    assert.equal(runPollDelay({ a: view({ state: 'running', active: true }) }), RUN_POLL_ACTIVE_MS)
    assert.equal(runPollDelay({ a: view() }), RUN_POLL_IDLE_MS)
    assert.equal(runPollDelay(null), RUN_POLL_IDLE_MS)
    assert.ok(RUN_POLL_ACTIVE_MS < RUN_POLL_IDLE_MS)
  })

  it('不属于任何预设的运行在进行时也算：没有预设、只有它在跑也要勤一点读（#147）', () => {
    const running = view({ state: 'running', active: true })
    assert.equal(runsActive({}, [running]), true)
    assert.equal(runsActive(null, [running]), true)
    assert.equal(runsActive({}, [view()]), false)
    assert.equal(runsActive({}, []), false)
    assert.equal(runsActive({}, undefined), false)
    assert.equal(runPollDelay({}, [running]), RUN_POLL_ACTIVE_MS)
    assert.equal(runPollDelay({}, [view()]), RUN_POLL_IDLE_MS)
    assert.equal(runPollDelay({ a: view() }, null), RUN_POLL_IDLE_MS)
  })
})

describe('其他非交互运行（#147）', () => {
  it('来源给口语名与一句解释；不认识的来源按通用说法，不报错', () => {
    assert.equal(otherRunSource('session_run').label, '会话页「运行」')
    assert.equal(otherRunSource('wake').label, '非交互唤醒')
    assert.equal(otherRunSource('deleted_preset').label, '预设已删除')
    for (const s of ['session_run', 'wake', 'deleted_preset']) assert.ok(otherRunSource(s).hint.length > 10, s)
    assert.deepEqual(otherRunSource('something_new'), { label: '非交互运行', hint: '' })
  })

  it('概况：进行中与已结束各几个，没有的不写', () => {
    const run = view({ state: 'running', active: true })
    assert.equal(othersSummary([run, run, view()]), '2 个运行中 · 1 个已结束')
    assert.equal(othersSummary([run]), '1 个运行中')
    assert.equal(othersSummary([view(), view()]), '2 个已结束')
    assert.equal(othersSummary([]), '')
  })

  it('只有还没结束的（含待批准）可以取消', () => {
    assert.equal(otherRunCancellable(view({ state: 'running', active: true })), true)
    assert.equal(otherRunCancellable(view({ state: 'awaiting_approval', active: true })), true)
    for (const state of ['succeeded', 'failed', 'timeout', 'cancelled', 'rejected', 'denied', 'lost']) {
      assert.equal(otherRunCancellable(view({ state, active: false })), false, state)
    }
  })

  it('补充说明：被取消 / 用满时限不再引导去点「运行」或改预设（这些运行没有预设）', () => {
    const cancelled = otherRunHint(view({ state: 'cancelled', why: '你在 ExecMesh 里取消了它' }))
    assert.match(cancelled, /被取消：你在 ExecMesh 里取消了它/)
    assert.doesNotMatch(cancelled, /「运行」/)
    assert.equal(otherRunHint(view({ state: 'cancelled' })), '', '没有原因（旧记录）不编造')
    const timeout = otherRunHint(view({ state: 'timeout', timeout_sec: 1800 }))
    assert.match(timeout, /用满了设定的最长运行时间（30 分钟）/)
    assert.doesNotMatch(timeout, /预设/)
    assert.doesNotMatch(otherRunHint(view({ state: 'timeout' })), /（/, '旧记录没有时限就不写数字')
  })

  it('异常退出（#151）：「其他非交互运行」里把 Cursor CLI 报的原因说出来，认不出的不说，不指向预设里的开关', () => {
    const f = { class: 'retriable', code: 'resource_exhausted', text: 'Cursor CLI 报了「可重试」的错误：服务端限流（resource_exhausted）', retry: true }
    const hint = otherRunHint(view({ state: 'failed', exit_code: 1, failure: f }))
    assert.equal(hint, f.text)
    assert.doesNotMatch(hint, /预设|自动续跑|「运行」/)
    assert.equal(otherRunHint(view({ state: 'failed', exit_code: 1, failure: { class: 'unknown', text: '退出码 1，认不出原因' } })), '')
    assert.equal(otherRunHint(view({ state: 'failed', exit_code: 1 })), '', '旧版 Hub 没有 failure：不编造')
    assert.equal(otherRunHint(view({ state: 'failed', exit_code: undefined, why: '主机认为请求参数无效', failure: f })), f.text, '有失败说明就用它')
    assert.equal(otherRunHint(view({ state: 'succeeded', failure: f })), '', '成功的运行不显示失败说明')
  })

  it('其余状态沿用预设里的补充说明：待批准、空转、状态丢失、没跑起来的原因；正常结束没有', () => {
    assert.equal(otherRunHint(view({ state: 'awaiting_approval', active: true })), runHint(view({ state: 'awaiting_approval', active: true })))
    assert.match(otherRunHint(view({ silent: true })), /没有向 RelayMesh 发出任何消息/)
    assert.match(otherRunHint(view({ state: 'lost' })), /主机重启或掉线/)
    assert.equal(otherRunHint(view({ state: 'failed', exit_code: undefined, why: '主机认为请求参数无效' })), '主机认为请求参数无效')
    assert.equal(otherRunHint(view()), '')
  })
})

describe('异常退出的说明与自动续跑（#151）', () => {
  const failure = (cls: string, over: Partial<NonNullable<LauncherRunView['failure']>> = {}): NonNullable<LauncherRunView['failure']> => ({
    class: cls, text: `Cursor CLI 报了「${cls}」的错误`, retry: cls === 'retriable', ...over,
  })
  const failed = (over: Partial<LauncherRunView> = {}): LauncherRunView => view({ state: 'failed', exit_code: 1, ...over })
  const auto = (over: Partial<NonNullable<LauncherRunView['auto']>> = {}): NonNullable<LauncherRunView['auto']> => ({ enabled: true, max: 3, ...over })

  it('清单摘要：开着自动续跑才写，关着（默认）不占位置', () => {
    const base: Pick<TerminalLauncher, 'run'> = { run: { posture: 'allowlist', workflow_id: 'wf-1' } }
    assert.doesNotMatch(runSummary(base), /自动续跑/)
    assert.doesNotMatch(runSummary({ run: { ...base.run!, auto_resume: false } }), /自动续跑/)
    assert.match(runSummary({ run: { ...base.run!, auto_resume: true } }), /只放行白名单内的操作 · 异常退出自动续跑$/)
    assert.match(runSummary({ run: { ...base.run!, auto_resume: true, max_run_minutes: 30 } }), /最长运行 30 分钟 · 异常退出自动续跑$/)
  })

  it('清单摘要：判定时长是自定义的才写，默认值不占位置；没开自动续跑时不写（#172）', () => {
    const base: Pick<TerminalLauncher, 'run'> = { run: { posture: 'allowlist', workflow_id: 'wf-1', auto_resume: true } }
    assert.match(runSummary({ run: { ...base.run!, auto_resume_ok_minutes: 30 } }), /异常退出自动续跑（跑满 30 分钟算成功）$/)
    assert.match(runSummary({ run: { ...base.run!, auto_resume_ok_minutes: 60 } }), /（跑满 1 小时算成功）$/)
    assert.match(runSummary({ run: { ...base.run!, auto_resume_ok_minutes: 1440 } }), /（跑满 1 天算成功）$/)
    assert.doesNotMatch(runSummary({ run: { ...base.run!, auto_resume_ok_minutes: 0 } }), /算成功/, '0 = 没设')
    assert.doesNotMatch(runSummary(base), /算成功/)
    assert.doesNotMatch(runSummary({ run: { ...base.run!, auto_resume: false, auto_resume_ok_minutes: 30 } }), /自动续跑|算成功/)
  })

  it('续跑成功（#172）：状态行标「已成功」，说明行写清判定时长与次数已清零；排期、放弃等更要紧的说明优先', () => {
    const ok = (over: Partial<NonNullable<LauncherRunView['auto']>> = {}) => auto({ attempt: 2, settled: true, ok_minutes: 10, ...over })
    assert.match(runMeta(view({ state: 'running', active: true, auto: ok() }), NOW), /^自动续跑 2\/3（已成功） · /)
    assert.match(runMeta(view({ auto: auto({ attempt: 2 }) }), NOW), /^自动续跑 2\/3 · /, '还没认定成功的不带')
    assert.deepEqual(autoResumeLine(view({ state: 'running', active: true, auto: ok() }), NOW), {
      text: '续跑成功：这次续跑连续跑满了 10 分钟，24 小时内累计的续跑次数已清零', tone: 'good', cancellable: false,
    })
    assert.match(autoResumeLine(view({ auto: ok({ ok_minutes: 90 }) }), NOW)?.text ?? '', /连续跑满了 90 分钟/)
    assert.match(autoResumeLine(view({ auto: ok({ ok_minutes: undefined }) }), NOW)?.text ?? '', /已经稳定运行/, '旧版 Hub 没写判定时长：不编造数字')
    assert.equal(autoResumeLine(view({ auto: auto({ attempt: 2 }) }), NOW), null, '没认定成功、也没有安排：不说话')
    // 认定成功之后它又失败了：下一步怎么安排才是要紧的，成功那句不抢位置
    assert.equal(autoResumeLine(failed({ failure: failure('retriable'), auto: ok({ state: 'pending', next_attempt: 1, due: iso(300) }) }), NOW)?.text, '将在 5 分钟后自动续跑（第 1/3 次）')
    assert.match(autoResumeLine(failed({ failure: failure('action_required'), auto: ok() }), NOW)?.text ?? '', /没有自动续跑：这类失败重试没有用/)
  })

  it('倒计时的口语写法：到了或不到半分钟写「马上」；时间不合法是空串', () => {
    assert.equal(untilText(iso(300), NOW), '5 分钟后')
    assert.equal(untilText(iso(250), NOW), '5 分钟后', '分钟向上取整：还有 4 分多钟不说「4 分钟后」')
    assert.equal(untilText(iso(1200), NOW), '20 分钟后')
    assert.equal(untilText(iso(3600), NOW), '1 小时后')
    assert.equal(untilText(iso(3900), NOW), '1 小时 5 分钟后')
    assert.equal(untilText(iso(45), NOW), '45 秒后')
    assert.equal(untilText(iso(89), NOW), '89 秒后')
    assert.equal(untilText(iso(90), NOW), '2 分钟后')
    assert.equal(untilText(iso(30), NOW), '30 秒后')
    assert.equal(untilText(iso(29), NOW), '马上')
    assert.equal(untilText(iso(20), NOW), '马上')
    assert.equal(untilText(iso(0), NOW), '马上')
    assert.equal(untilText(iso(-90), NOW), '马上', '已经过了（等下一次检查）也是马上，不写负数')
    assert.equal(untilText(undefined, NOW), '')
    assert.equal(untilText('不是时间', NOW), '')
  })

  it('没有失败说明的运行（成功、取消、旧版 Hub）没有失败行；认不出原因的也不写，退出码已经在状态里', () => {
    assert.equal(runFailureLine(view()), null)
    assert.equal(runFailureLine(view({ state: 'cancelled' })), null)
    assert.equal(runFailureLine(failed({ failure: failure('unknown') })), null)
    assert.equal(runFailureLine(failed({ failure: { class: 'retriable', text: '' } })), null, '没有文字就没有可显示的')
  })

  it('失败行 = 服务端的一句话 + 你可以怎么办；每一类的建议不同', () => {
    const retriable = runFailureLine(failed({ failure: failure('retriable', { text: '服务端限流（resource_exhausted）' }) }))
    assert.equal(retriable?.text, '服务端限流（resource_exhausted）')
    assert.match(retriable?.hint ?? '', /再点「运行」/)
    assert.match(retriable?.hint ?? '', /异常退出时自动续跑/, '没开自动续跑时指给它')
    assert.match(runFailureLine(failed({ failure: failure('action_required') }))?.hint ?? '', /需要你处理.*重试没有用/)
    assert.match(runFailureLine(failed({ failure: failure('non_retriable') }))?.hint ?? '', /重试没有用/)
    assert.match(runFailureLine(failed({ failure: failure('crashed', { retry: true }) }))?.hint ?? '', /崩溃/)
    assert.equal(runFailureLine(failed({ failure: failure('crashed', { retry: false }) }))?.hint, '', '不重试的崩溃不乱建议')
    assert.equal(runFailureLine(failed({ failure: failure('something-new') }))?.hint, '', '不认识的类别：只显示服务端的话，不编造建议')
  })

  it('开着自动续跑时，可重试的失败不再叫你手动点「运行」（接下来怎样由自动续跑那一行说明）', () => {
    const v = failed({ failure: failure('retriable'), auto: auto() })
    assert.equal(runFailureLine(v)?.hint, '')
    assert.match(runFailureLine({ ...v, failure: failure('action_required') })?.hint ?? '', /需要你处理/, '要你处理的照常提醒')
    assert.equal(runFailureLine(failed({ failure: failure('crashed', { retry: true }), auto: auto() }))?.hint, '')
  })

  it('排期中：写出多久以后与第几次，可以取消；到点前后措辞不同', () => {
    const v = failed({ failure: failure('retriable'), auto: auto({ state: 'pending', next_attempt: 1, due: iso(300) }) })
    assert.deepEqual(autoResumeLine(v, NOW), { text: '将在 5 分钟后自动续跑（第 1/3 次）', tone: 'warn', cancellable: true })
    assert.deepEqual(
      autoResumeLine(failed({ auto: auto({ state: 'pending', next_attempt: 2, due: iso(5) }) }), NOW),
      { text: '即将自动续跑（第 2/3 次）', tone: 'warn', cancellable: true },
    )
    assert.equal(autoResumeLine(failed({ auto: auto({ state: 'pending', due: iso(300) }) }), NOW)?.text, '将在 5 分钟后自动续跑', '没有次数就不写次数')
  })

  it('其余安排：已续跑 / 你取消了 / 作废 / 放弃，只有排期中的可以取消', () => {
    const line = (a: NonNullable<LauncherRunView['auto']>) => autoResumeLine(failed({ auto: a }), NOW)
    assert.deepEqual(line(auto({ state: 'started', next_attempt: 1 })), { text: '已自动续跑（第 1/3 次），最新一次运行在上面', tone: 'neutral', cancellable: false })
    assert.deepEqual(line(auto({ state: 'stopped' })), { text: '你取消了这次自动续跑', tone: 'neutral', cancellable: false })
    assert.deepEqual(line(auto({ state: 'skipped', why: '对话或上一次运行还在进行（有人接手了），不去打架' })), {
      text: '没有自动续跑：对话或上一次运行还在进行（有人接手了），不去打架', tone: 'neutral', cancellable: false,
    })
    const gave = line(auto({ state: 'gaveup', why: '24 小时内已经自动续跑了 3 次' }))
    assert.equal(gave?.tone, 'bad')
    assert.equal(gave?.cancellable, false)
    assert.match(gave?.text ?? '', /不再自动续跑：24 小时内已经自动续跑了 3 次。请你看看原因再手动运行/)
    assert.equal(line(auto({ state: 'skipped' }))?.text, '没有自动续跑：条件变了', '没有原因也不留空')
    assert.equal(line(auto({ state: 'something-new' })), null, '不认识的状态：不显示，也不当作可取消')
  })

  it('开着自动续跑、失败又是重试没有用的：说明为什么没有续跑；其余没有安排的不写', () => {
    assert.equal(autoResumeLine(failed({ failure: failure('action_required'), auto: auto() }), NOW)?.text, '没有自动续跑：这类失败重试没有用')
    assert.equal(autoResumeLine(failed({ failure: failure('non_retriable'), auto: auto() }), NOW)?.cancellable, false)
    assert.equal(autoResumeLine(failed({ failure: failure('retriable'), auto: auto() }), NOW), null, '可重试但还没登记（刚结束）：不说话')
    assert.equal(autoResumeLine(failed({ failure: failure('unknown'), auto: auto() }), NOW), null)
    assert.equal(autoResumeLine(failed({ failure: failure('action_required'), auto: auto({ enabled: false }) }), NOW), null, '没开自动续跑就不解释它')
    assert.equal(autoResumeLine(view({ auto: auto() }), NOW), null, '成功的运行没有自动续跑可说')
    assert.equal(autoResumeLine(failed({ failure: failure('retriable') }), NOW), null, '旧版 Hub 没有 auto 字段')
  })

  it('自动续跑出来的运行：状态行里标出是第几次；手动运行的不标', () => {
    assert.match(runMeta(view({ auto: auto({ attempt: 2 }) }), NOW), /^自动续跑 2\/3 · /)
    assert.match(runMeta(view({ state: 'running', active: true, auto: auto({ attempt: 1 }) }), NOW), /^自动续跑 1\/3 · /)
    assert.doesNotMatch(runMeta(view({ auto: auto() }), NOW), /自动续跑/)
    assert.doesNotMatch(runMeta(view({ auto: auto({ attempt: 0 }) }), NOW), /自动续跑/)
    assert.doesNotMatch(runMeta(view(), NOW), /自动续跑/)
  })
})

describe('Cursor SDK 引擎：清单、提示与资源（#384）', () => {
  const l = (run: TerminalLauncher['run']): Pick<TerminalLauncher, 'run'> => ({ run })
  const plan = (over: Partial<LauncherRunPlan> = {}): LauncherRunPlan => ({ name: '续聊', host: 'h', run_id: 'r1', run_state: 'running', posture: 'allowlist', conversation_id: '', ...over })

  it('清单：SDK 预设不写权限姿态（垫片不看 --force），只写改过的 SDK 开关', () => {
    // 没固定编号：SDK 只认自己建的对话（#396），清单里写「SDK 记着的对话」，不写「最近的对话」（那是 CLI 的说法）。
    assert.equal(runSummary(l({ workflow_id: 'wf-1', engine: 'sdk' })), '工作流 wf-1 里 SDK 记着的对话')
    assert.equal(runSummary(l({ workflow_id: 'wf-1', engine: 'sdk', posture: 'force' })), '工作流 wf-1 里 SDK 记着的对话')
    assert.equal(
      runSummary(l({
        workflow_id: 'wf-1', engine: 'sdk', model: 'claude-sonnet-5-5', max_run_minutes: 30, auto_resume: true,
        sdk: { mode: 'plan', mcp: 'off', settings: false, sub_agents: true, max: true, model_params: ['reasoning_effort=max', 'context=300k'], name: '甲' },
      })),
      '工作流 wf-1 里 SDK 记着的对话 · claude-sonnet-5-5 · 规划模式（只出方案、不改文件） · 不转 MCP · 不加载 Cursor 设置层（用户级 hook 不触发） · 允许子 Agent · Max 变体 · 模型参数 reasoning_effort=max context=300k · 智能体名「甲」 · 最长运行 30 分钟 · 异常退出自动续跑',
    )
    // CLI 预设照旧写姿态，哪怕误带了 sdk 字段也不显示 SDK 开关。
    assert.equal(runSummary(l({ workflow_id: 'wf-1', posture: 'force', sdk: { mode: 'plan' } })), '工作流 wf-1 里最近的对话 · 放开全部命令（--force）')
    assert.equal(runSummary(l({ workflow_id: 'wf-1', engine: 'cli' })), '工作流 wf-1 里最近的对话 · 只放行白名单内的操作')
  })

  it('清单：最近会话的说明按引擎说「谁认的最近对话」', () => {
    assert.equal(runSummary(l({ workflow_id: 'wf-1', engine: 'sdk', source: 'continue' })), '最近会话（接着目录里垫片认的最近 SDK 对话）')
    assert.equal(runSummary(l({ workflow_id: 'wf-1', source: 'continue' })), '最近会话（接着目录里 Cursor CLI 认的最近对话） · 只放行白名单内的操作')
    assert.equal(runSummary(l({ workflow_id: 'wf-1', engine: 'sdk', conversation_id: 'agent-1234567890' })), '固定对话 agent-12')
  })

  it('sdkOptionParts：默认值一个字都不写，改过的各一句，顺序固定', () => {
    assert.deepEqual(sdkOptionParts(undefined), [])
    assert.deepEqual(sdkOptionParts({}), [])
    assert.deepEqual(sdkOptionParts({ mode: 'agent', mcp: 'all', settings: true, sub_agents: false, max: false, model_params: [], name: '' }), [])
    // 设置层开着（默认）时 MCP 由设置层决定、垫片不转发：预设里存着的 MCP 范围不写出来，免得清单说了一句不成立的话（#384 Q331 a）
    assert.deepEqual(sdkOptionParts({ mcp: 'workflow' }), [])
    assert.deepEqual(sdkOptionParts({ mcp: 'off', settings: true }), [])
    // 设置层关着：垫片才转发，MCP 范围才算数
    assert.deepEqual(sdkOptionParts({ mcp: 'workflow', settings: false }), ['MCP 只转 RelayMesh', '不加载 Cursor 设置层（用户级 hook 不触发）'])
    assert.deepEqual(sdkOptionParts({ mcp: 'off', settings: false }), ['不转 MCP', '不加载 Cursor 设置层（用户级 hook 不触发）'])
    assert.deepEqual(sdkOptionParts({ mcp: 'all', settings: false }), ['不加载 Cursor 设置层（用户级 hook 不触发）'])
    assert.deepEqual(sdkOptionParts({ settings: false }), ['不加载 Cursor 设置层（用户级 hook 不触发）'])
    assert.deepEqual(sdkOptionParts({ name: '乙', max: true, mode: 'plan' }), ['规划模式（只出方案、不改文件）', 'Max 变体', '智能体名「乙」'])
    // 桥内存上限（#400）：只写改过的（没设 = 默认，不写）；0 = 不限；排在智能体名之后
    assert.deepEqual(sdkOptionParts({ rss_limit_mb: 8192 }), ['桥内存上限 8192 MB'])
    assert.deepEqual(sdkOptionParts({ rss_limit_mb: 0 }), ['桥内存不限'], '0 = 不限不能被当成没设')
    assert.deepEqual(sdkOptionParts({ name: '乙', rss_limit_mb: 2048 }), ['智能体名「乙」', '桥内存上限 2048 MB'])
    // Cursor API Key 的来源（#384 二期）：只有「Hub 保管」才写，排在最后；主机上的 Key（默认）与没写一个字都不加
    assert.deepEqual(sdkOptionParts({ key_source: 'hub' }), ['Cursor API Key 由 Hub 保管'])
    assert.deepEqual(sdkOptionParts({ key_source: 'host' }), [])
    assert.deepEqual(sdkOptionParts({ name: '乙', rss_limit_mb: 2048, key_source: 'hub' }), ['智能体名「乙」', '桥内存上限 2048 MB', 'Cursor API Key 由 Hub 保管'])
  })

  it('点「运行」之后的提示：Key 由 Hub 保管时说明给主机的是一次性票据、不是 Key；主机上的 Key（默认）一个字都不加', () => {
    const hub = runNotice(plan({ engine: 'sdk', key_hub: true }))
    assert.match(hub.description, /Cursor API Key 由 Hub 保管/)
    assert.match(hub.description, /一次性票据/)
    assert.match(hub.description, /命令里没有 Key 本身/)
    const host = runNotice(plan({ engine: 'sdk' }))
    assert.doesNotMatch(host.description, /Hub 保管|票据/)
    assert.equal(runNotice(plan({ engine: 'sdk', key_hub: false })).description, host.description)
    // 排在时限之后、白名单提醒之前
    const all = runNotice(plan({ engine: 'sdk', key_hub: true, max_run_seconds: 1800, warnings: ['白名单姿态：需要先放行 Mcp(...)'] })).description.split('\n')
    assert.ok(all.findIndex(l => /最长/.test(l)) < all.findIndex(l => /Hub 保管/.test(l)))
    assert.ok(all.findIndex(l => /Hub 保管/.test(l)) < all.findIndex(l => /白名单/.test(l)))
  })

  it('点「运行」之后的提示：SDK 预设说的是 Cursor SDK 与 SDK 垫片；CLI 与 resume 的文案不变', () => {
    const fresh = runNotice(plan({ engine: 'sdk', new_conversation: true, after_new: 'remember' }))
    assert.match(fresh.description, /新开了一个 Cursor SDK 对话/)
    assert.doesNotMatch(fresh.description, /Cursor CLI/)
    const cont = runNotice(plan({ engine: 'sdk', continue: true }))
    assert.match(cont.description, /接着这个目录里最近的 Cursor SDK 对话/)
    assert.match(cont.description, /接到哪个对话由 SDK 垫片 决定/)
    assert.doesNotMatch(cont.description, /Cursor CLI|由 CLI 决定/)
    const resume = runNotice(plan({ engine: 'sdk' }))
    assert.match(resume.description, /接着原对话运行一次/)
    // CLI（没有 engine，或写成 cli）一个字都不变
    const cli = runNotice(plan({ continue: true }))
    assert.match(cli.description, /接着这个目录里最近的 Cursor CLI 对话/)
    assert.match(cli.description, /接到哪个对话由 CLI 决定/)
    assert.equal(runNotice(plan({ engine: 'cli', continue: true })).description, cli.description)
    assert.match(runNotice(plan({ new_conversation: true })).description, /新开了一个 Cursor CLI 对话/)
  })

  it('fmtMegabytes：不到 1 GB 取整写 MB，再大写 GB；不是正常数字写破折号', () => {
    assert.equal(fmtMegabytes(0), '0 MB')
    assert.equal(fmtMegabytes(349.6), '350 MB')
    assert.equal(fmtMegabytes(1023), '1023 MB')
    assert.equal(fmtMegabytes(1024), '1.0 GB')
    assert.equal(fmtMegabytes(1536), '1.5 GB')
    assert.equal(fmtMegabytes(-1), '—')
    assert.equal(fmtMegabytes(Number.NaN), '—')
    assert.equal(fmtMegabytes(Number.POSITIVE_INFINITY), '—')
  })

  it('资源一行：没有数据的非 SDK 运行不显示；SDK 运行中没读到数据时给等待说明，结束了没有数据就不显示', () => {
    assert.equal(sdkResourceInfo(view()), null)
    assert.equal(sdkResourceInfo(view({ engine: 'cli', active: true })), null)
    assert.deepEqual(sdkResourceInfo(view({ engine: 'sdk', active: true, state: 'running' })), { label: '资源', text: '等待垫片的第一次采样（只有 Linux 主机采样）' })
    assert.equal(sdkResourceInfo(view({ engine: 'sdk' })), null)
  })

  it('CLI 运行的资源一行（#407）：有数据就显示（与预设现在的开关无关）并带对话存储；没数据时只有开着采样的进行中运行才给等待说明', () => {
    const sample = { rss_mb: 350, procs: 5, cpu_pct: 3, peak_mb: 420, store_mb: 37 }
    const text = '内存 350 MB · 5 个进程 · CPU 3% · 峰值 420 MB · 对话存储 37 MB'
    // 有数据：引擎标记为空（CLI）或 cli 都一样，运行中是实时、结束后是最后一次
    assert.deepEqual(sdkResourceInfo(view({ active: true, state: 'running', sdk: { ...sample, live: true } })), { label: '实时', text })
    assert.deepEqual(sdkResourceInfo(view({ engine: 'cli', sdk: sample })), { label: '最后一次', text })
    assert.deepEqual(sdkResourceInfo(view({ sdk: sample }), { sampling: false }), { label: '最后一次', text }, '预设后来关了采样，已经记下的数据照样显示')
    // 存储大小：没有 / 0 不写，大了写 GB
    assert.equal(sdkResourceInfo(view({ sdk: { ...sample, store_mb: undefined } }))?.text, '内存 350 MB · 5 个进程 · CPU 3% · 峰值 420 MB')
    assert.equal(sdkResourceInfo(view({ sdk: { ...sample, store_mb: 0 } }))?.text, '内存 350 MB · 5 个进程 · CPU 3% · 峰值 420 MB')
    assert.match(sdkResourceInfo(view({ sdk: { ...sample, store_mb: 1536 } }))?.text ?? '', /对话存储 1\.5 GB$/)
    // 没数据：开着采样的进行中运行等第一次采样；结束了、没开采样的都不显示
    assert.deepEqual(sdkResourceInfo(view({ active: true, state: 'running' }), { sampling: true }), {
      label: '资源',
      text: '等待主机的第一次采样（只有 Linux 主机、且主机上的 Agent 已升级到带资源采样的版本才采样）',
    })
    assert.equal(sdkResourceInfo(view({}), { sampling: true }), null, '结束了又没有数据（旧 Agent / 非 Linux 主机）就不显示')
    assert.equal(sdkResourceInfo(view({ active: true, state: 'running' }), { sampling: false }), null)
    assert.equal(sdkResourceInfo(view({ active: true, state: 'running' })), null)
    // SDK 运行不受 sampling 影响
    assert.deepEqual(sdkResourceInfo(view({ engine: 'sdk', active: true, state: 'running' }), { sampling: false }), { label: '资源', text: '等待垫片的第一次采样（只有 Linux 主机采样）' })
  })

  it('资源一行：运行中是实时，结束后是最后一次；峰值只在有数据时写', () => {
    const sample = { rss_mb: 350, procs: 5, cpu_pct: 3, peak_mb: 420 }
    assert.deepEqual(sdkResourceInfo(view({ engine: 'sdk', active: true, state: 'running', sdk: { ...sample, live: true } })), { label: '实时', text: '内存 350 MB · 5 个进程 · CPU 3% · 峰值 420 MB' })
    assert.deepEqual(sdkResourceInfo(view({ engine: 'sdk', sdk: sample })), { label: '最后一次', text: '内存 350 MB · 5 个进程 · CPU 3% · 峰值 420 MB' })
    // 运行中但数据不是实时的（不该发生）：照实说「最后一次」
    assert.equal(sdkResourceInfo(view({ engine: 'sdk', active: true, state: 'running', sdk: sample }))?.label, '最后一次')
    // 没有峰值 / 峰值为 0：不写峰值；CPU 取整；大内存写 GB
    assert.equal(sdkResourceInfo(view({ engine: 'sdk', sdk: { rss_mb: 2048, procs: 1, cpu_pct: 12.5 } }))?.text, '内存 2.0 GB · 1 个进程 · CPU 13%')
    assert.equal(sdkResourceInfo(view({ engine: 'sdk', sdk: { rss_mb: 10, procs: 2, cpu_pct: 0, peak_mb: 0 } }))?.text, '内存 10 MB · 2 个进程 · CPU 0%')
    // 只有 result 的峰值（没有采样行）：Hub 给的 rss 等是 0，照样能显示
    assert.equal(sdkResourceInfo(view({ engine: 'sdk', sdk: { rss_mb: 0, procs: 0, cpu_pct: 0, peak_mb: 512 } }))?.text, '内存 0 MB · 0 个进程 · CPU 0% · 峰值 512 MB')
    assert.equal(sdkResourceInfo(view({ engine: 'sdk', sdk: { rss_mb: 5, procs: 1, cpu_pct: Number.NaN } }))?.text, '内存 5 MB · 1 个进程 · CPU 0%')
  })

  it('资源行的标题：还没有采样时就叫「资源」，有采样时括号里写是实时还是最后一次', () => {
    assert.equal(sdkResourceHead('资源'), '资源')
    assert.equal(sdkResourceHead('实时'), '资源（实时）')
    assert.equal(sdkResourceHead('最后一次'), '资源（最后一次）')
    // 与 sdkResourceInfo 能给出的三种标签配套
    const sample = { rss_mb: 1, procs: 1, cpu_pct: 0 }
    const heads = [
      view({ engine: 'sdk', active: true, state: 'running' }),
      view({ engine: 'sdk', active: true, state: 'running', sdk: { ...sample, live: true } }),
      view({ engine: 'sdk', sdk: sample }),
    ].map(v => sdkResourceHead(sdkResourceInfo(v)?.label ?? ''))
    assert.deepEqual(heads, ['资源', '资源（实时）', '资源（最后一次）'])
  })
})

describe('停止一次进行中的预设运行（#408）', () => {
  it('能不能停：进行中的（含待批准）可以；结束了的、没有运行的不行', () => {
    assert.equal(runStoppable(view({ state: 'running', active: true })), true)
    assert.equal(runStoppable(view({ state: 'awaiting_approval', active: true })), true)
    for (const state of ['succeeded', 'failed', 'timeout', 'cancelled', 'rejected', 'denied', 'lost']) {
      assert.equal(runStoppable(view({ state, active: false })), false, state)
    }
    assert.equal(runStoppable(null), false)
    assert.equal(runStoppable(undefined), false)
  })

  it('按钮的三步：平常 → 点一下待确认 → 发出后停止中；待确认只属于被点的那次运行', () => {
    const t = 1_000_000
    assert.equal(stopPhase('r1', '', {}, t), 'idle')
    assert.equal(stopPhase('r1', 'r1', {}, t), 'armed')
    assert.equal(stopPhase('r1', 'r2', {}, t), 'idle')
    assert.equal(stopPhase('r1', 'r1', { r1: t - 1000 }, t), 'stopping')
    // 发出过停止的优先于待确认；别的运行的登记不影响这一次
    assert.equal(stopPhase('r1', '', { r2: t - 1000 }, t), 'idle')
  })

  it('停止中最多写 30 秒：之后回到平常（主机离线时不能让按钮一直灰着），可以再点一次', () => {
    const at = 1_000_000
    assert.equal(stopPhase('r1', '', { r1: at }, at + STOPPING_MAX_MS - 1), 'stopping')
    assert.equal(stopPhase('r1', '', { r1: at }, at + STOPPING_MAX_MS), 'idle')
    assert.equal(stopPhase('r1', 'r1', { r1: at }, at + STOPPING_MAX_MS + 5000), 'armed')
    // 时钟是 5 秒一跳的：读到的「现在」可能比点击的时刻还早一点，仍算停止中
    assert.equal(stopPhase('r1', '', { r1: at }, at - 3000), 'stopping')
  })

  it('两步确认的时限比停止中的上限短得多', () => {
    assert.ok(STOP_ARM_MS >= 2000 && STOP_ARM_MS <= 10_000, String(STOP_ARM_MS))
    assert.ok(STOPPING_MAX_MS > STOP_ARM_MS * 4)
  })

  it('按钮上的字：运行中叫停止，待批准叫撤回', () => {
    assert.deepEqual(['idle', 'armed', 'stopping'].map(p => stopButtonText(p as 'idle', 'running')), ['停止', '确认停止', '停止中…'])
    assert.deepEqual(['idle', 'armed', 'stopping'].map(p => stopButtonText(p as 'idle', 'awaiting_approval')), ['撤回', '确认撤回', '撤回中…'])
  })

  it('悬停提示：说清会发生什么、对话本身不受影响；SDK 运行提到有序收尾', () => {
    const idle = stopButtonTitle('idle', 'running')
    assert.match(idle, /停止这次运行/)
    assert.match(idle, /对话本身不受影响/)
    assert.match(idle, /接着聊/)
    assert.match(stopButtonTitle('armed', 'running'), /再点一次确认停止/)
    assert.match(stopButtonTitle('stopping', 'running'), /已请求停止/)
    assert.match(stopButtonTitle('stopping', 'running'), /主机离线时要等它重连/)
    assert.doesNotMatch(stopButtonTitle('stopping', 'running', 'cli'), /有序收尾/)
    assert.match(stopButtonTitle('stopping', 'running', 'sdk'), /SDK 运行会先有序收尾/)
    assert.match(stopButtonTitle('idle', 'awaiting_approval'), /撤回这次待批准的运行/)
    assert.match(stopButtonTitle('armed', 'awaiting_approval'), /确认撤回/)
  })

  it('发出之后的提示：运行中说主机会终止它，待批准说已撤回；都提醒对话可以接着聊', () => {
    const n = stopNotice('running')
    assert.equal(n.title, '已请求停止')
    assert.match(n.description, /主机收到后会终止这次运行/)
    assert.match(n.description, /接着聊/)
    const w = stopNotice('awaiting_approval')
    assert.equal(w.title, '已撤回')
    assert.match(w.description, /不会再执行/)
  })

  it('登记停止：记下时刻、顺手清掉过了上限的旧条目；同一次运行再发出就刷新时刻', () => {
    const t = 5_000_000
    const a = withStopRequest({}, 'r1', t)
    assert.deepEqual(a, { r1: t })
    // 过了「停止中」上限的旧条目被清掉，没过的留着
    const b = withStopRequest({ old: t - STOPPING_MAX_MS - 1, fresh: t - 1000 }, 'r2', t)
    assert.deepEqual(b, { fresh: t - 1000, r2: t })
    // 同一次运行再点：时刻刷新
    assert.deepEqual(withStopRequest({ r1: t - 40_000 }, 'r1', t), { r1: t })
    // 不改传进来的对象
    const src = Object.freeze({ x: t - 10 })
    assert.doesNotThrow(() => withStopRequest(src, 'y', t))
  })

  it('撤销登记（请求没发出去）：只去掉这一次运行的，别的不动', () => {
    const src = Object.freeze({ r1: 1, r2: 2 })
    assert.deepEqual(withoutStopRequest(src, 'r1'), { r2: 2 })
    assert.deepEqual(withoutStopRequest(src, 'nope'), { r1: 1, r2: 2 })
    assert.deepEqual(withoutStopRequest({}, 'r1'), {})
  })
})
