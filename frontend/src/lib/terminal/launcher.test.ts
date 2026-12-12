// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { HostView, LauncherSDK, TerminalLauncher } from '../../api/terminal'
import {
  AUTO_RESUME_OK_DEFAULT_MINUTES,
  AUTO_RESUME_OK_MAX_MINUTES,
  CURSOR_CLI_RESUME_NAME,
  CURSOR_SDK_RESUME_NAME,
  EXTRA_ARGS_CONTROL_MSG,
  LAUNCHER_DEFAULT_LIMITS,
  LEGACY_PRESET_BADGE,
  LEGACY_PRESET_HINT,
  SDK_DEFAULT_BIN,
  SDK_EXTRA_ARGS_MSG,
  SDK_NAME_MAX,
  SDK_PARAMS_MAX,
  SDK_RSS_DEFAULT_MB,
  SDK_RSS_MAX_MB,
  SDK_RSS_MIN_MB,
  blankRunDraft,
  blankSdkDraft,
  charCount,
  collapseSpaces,
  dirAdvice,
  dirPlaceholder,
  draftEngine,
  draftOf,
  draftSource,
  effectiveAfterNew,
  effectiveSource,
  hasErrors,
  headlessDraft,
  isHeadlessPreset,
  isLegacyPreset,
  isSdkPreset,
  isStatsPreset,
  hostPlatformOf,
  hostReadiness,
  isMacHost,
  isWindowsAbsPath,
  isWindowsHost,
  launcherHosts,
  launcherLimits,
  launcherValveText,
  maxRunFields,
  newLauncherId,
  normalizeName,
  parseAutoResumeOk,
  parseMaxRun,
  parseSdkParams,
  parseSdkRssLimit,
  presetHasCurve,
  presetPhrase,
  sdkDraftOf,
  sdkKeySourceHint,
  sdkMcpHint,
  setDraftEngine,
  splitHeadlessBin,
  toLauncher,
  toRun,
  toSdk,
  validateDraft,
  validHeadlessBin,
  validWindowsBin,
  validateRunOptions,
  windowsPathProblem,
  headlessBinHasEnvPrefix,
  headlessBinProblem,
  SDK_BIN_ENV_PREFIX_MSG,
  WIN_EXTRA_ARGS_MSG,
  type RunDraft,
  type SdkDraft,
} from './launcher'

const HOST = 'RM-7K2F-9XQ4-M3WD-8ABC'
const limits = LAUNCHER_DEFAULT_LIMITS

function host(over: Partial<HostView> = {}): HostView {
  return {
    machine_code: HOST,
    remark: '',
    status: 'enabled',
    temporary: false,
    online: true,
    hostname: 'devhost',
    os: 'linux',
    arch: 'amd64',
    agent_version: '1.0.0',
    privilege: 'root',
    last_ip: '10.0.0.1',
    sessions: [],
    ...over,
  } as HostView
}

/** 旧版交互式预设（已停用，#245）：kind 缺省、带命令。 */
const ok = (over: Partial<TerminalLauncher> = {}): TerminalLauncher => ({ id: 'l-1', name: 'Cursor CLI', host: HOST, dir: '/srv/app', command: 'agent', ...over })

describe('启动器取值范围', () => {
  it('服务端没给就用默认值，给了就用服务端的', () => {
    assert.deepEqual(launcherLimits(undefined), LAUNCHER_DEFAULT_LIMITS)
    assert.deepEqual(launcherLimits(null), LAUNCHER_DEFAULT_LIMITS)
    assert.deepEqual(launcherLimits({ launcher_max: 5, launcher_name_max: 10, launcher_dir_max: 100 }), {
      ...LAUNCHER_DEFAULT_LIMITS, max: 5, name: 10, dir: 100,
    })
  })
  it('服务端给了不合理的值（0、负数、NaN）回落到默认', () => {
    assert.deepEqual(launcherLimits({ launcher_max: 0, launcher_name_max: -1, launcher_dir_max: Number.NaN }), LAUNCHER_DEFAULT_LIMITS)
  })
  it('预设数量只是安全阀（#399）：默认 500，不再是 20；顶到它才有提示，写明数字与去处，平时没有额度写法', () => {
    assert.equal(LAUNCHER_DEFAULT_LIMITS.max, 500)
    assert.equal(launcherLimits(undefined).max, 500)
    const text = launcherValveText(500, 500)
    assert.match(text, /500 个预设/)
    assert.match(text, /安全上限/)
    assert.match(text, /先删掉不用的再新建/)
    assert.doesNotMatch(text, /\d+ \/ \d+/, '提示里不写「x / N」这种额度')
  })
  it('非交互续聊的范围与默认提示词：旧版 Hub 没有就是「不认识」，有就按服务端的', () => {
    assert.equal(launcherLimits(undefined).runSupported, false, '旧版 Hub 不认识续聊预设')
    assert.equal(launcherLimits({ launcher_max: 20 }).runSupported, false)
    const l = launcherLimits({ launcher_run_prompt_max: 700, launcher_run_model_max: 40, launcher_run_bin_max: 90, launcher_run_prompt_default: '默认 %workflow' })
    assert.deepEqual(
      { s: l.runSupported, p: l.runPrompt, m: l.runModel, b: l.runBin, d: l.runPromptDefault },
      { s: true, p: 700, m: 40, b: 90, d: '默认 %workflow' },
    )
  })
  it('最长运行时间的上限（#141）：旧版 Hub 没有就是 0（表单不显示），有就按服务端的；不合理的值当没有', () => {
    assert.equal(launcherLimits(undefined).runMaxMinutes, 0)
    assert.equal(launcherLimits({ launcher_run_prompt_max: 600 }).runMaxMinutes, 0)
    assert.equal(launcherLimits({ launcher_run_max_minutes: 10080 }).runMaxMinutes, 10080)
    assert.equal(launcherLimits({ launcher_run_max_minutes: -5 }).runMaxMinutes, 0)
    assert.equal(launcherLimits({ launcher_run_max_minutes: Number.NaN }).runMaxMinutes, 0)
  })
  it('额外参数的整行上限（#435）：旧版 Hub 没有就是 0（表单不显示，因为旧版保存时会悄悄丢掉它），有就按服务端的；不合理的值当没有', () => {
    assert.equal(LAUNCHER_DEFAULT_LIMITS.runExtraArgs, 0)
    assert.equal(launcherLimits(undefined).runExtraArgs, 0)
    assert.equal(launcherLimits({ launcher_run_max_minutes: 10080 }).runExtraArgs, 0)
    assert.equal(launcherLimits({ launcher_run_extra_args_max: 1000 }).runExtraArgs, 1000)
    assert.equal(launcherLimits({ launcher_run_extra_args_max: -1 }).runExtraArgs, 0)
    assert.equal(launcherLimits({ launcher_run_extra_args_max: Number.NaN }).runExtraArgs, 0)
  })
  it('字数按字符算，与服务端按 rune 一致：中文与 emoji 各算一个', () => {
    assert.equal(charCount('终端启动器'), 5)
    assert.equal(charCount('a😀b'), 3)
    assert.equal(charCount(''), 0)
  })
})

describe('草稿', () => {
  it('新编号符合服务端的格式，且每次都不同', () => {
    const ids = new Set(Array.from({ length: 50 }, newLauncherId))
    assert.equal(ids.size, 50)
    for (const id of ids) assert.match(id, /^[A-Za-z0-9_-]{1,40}$/)
  })
  it('续聊模板：名字是「Cursor CLI 续聊」，主机带上，每次都是新编号', () => {
    const a = headlessDraft(HOST)
    const b = headlessDraft(HOST)
    assert.equal(a.name, CURSOR_CLI_RESUME_NAME)
    assert.equal(a.host, HOST)
    assert.deepEqual({ ...a, id: '' }, { id: '', name: CURSOR_CLI_RESUME_NAME, host: HOST, dir: '', run: blankRunDraft() })
    assert.notEqual(a.id, b.id)
  })
  it('SDK 续聊模板（#384）：预选 Cursor SDK 引擎、开关取默认、名字是「Cursor SDK 续聊」；不给引擎的草稿一个键都没多', () => {
    const s = headlessDraft(HOST, 'sdk')
    assert.equal(s.name, CURSOR_SDK_RESUME_NAME)
    assert.notEqual(CURSOR_SDK_RESUME_NAME, CURSOR_CLI_RESUME_NAME)
    assert.equal(s.host, HOST)
    assert.deepEqual({ ...s, id: '' }, { id: '', name: CURSOR_SDK_RESUME_NAME, host: HOST, dir: '', run: { ...blankRunDraft(), engine: 'sdk', sdk: blankSdkDraft() } })
    assert.equal(draftEngine(s.run), 'sdk')
    assert.notEqual(s.run.sdk, headlessDraft(HOST, 'sdk').run.sdk, '每份草稿的 SDK 开关是自己的一份，改一份不牵连另一份')
    // 提交内容：新建的默认开关只比「没写」多一个明写的 mcp=off（服务端没写 = 全转，新建默认一个都不转，#392），别的开关都不带
    assert.deepEqual(toLauncher({ ...s, dir: '/w' }).run, { posture: 'allowlist', source: 'resume', engine: 'sdk', sdk: { mcp: 'off' } })
    // 显式写 cli 与不写一样；CLI 草稿里没有 engine / sdk 两个键
    assert.deepEqual({ ...headlessDraft(HOST, 'cli'), id: '' }, { ...headlessDraft(HOST), id: '' })
    assert.equal('engine' in headlessDraft(HOST).run, false)
    assert.equal('sdk' in headlessDraft(HOST).run, false)
  })
  it('预设与草稿互转，缺省字段变成空串；提交时规整空白', () => {
    assert.deepEqual(draftOf({ id: 'a', name: 'x', host: HOST, kind: 'headless' }), { id: 'a', name: 'x', host: HOST, dir: '', run: blankRunDraft() })
    assert.deepEqual(toLauncher({ id: 'a', name: '  Cursor \t 续聊\n', host: ` ${HOST} `, dir: ' /srv ', run: { ...blankRunDraft(), workflow: 'wf' } }), {
      id: 'a',
      name: 'Cursor 续聊',
      host: HOST,
      dir: '/srv',
      kind: 'headless',
      run: { posture: 'allowlist', source: 'resume', workflow_id: 'wf' },
    })
    assert.equal(normalizeName('  a   b\tc  '), 'a b c')
  })
})

describe('旧版（已停用）的交互式预设（#245）', () => {
  const headless: TerminalLauncher = { id: 'r-1', name: '续聊', host: HOST, dir: '/srv/app', kind: 'headless', run: { posture: 'allowlist', workflow_id: 'wf-1' } }

  it('不是「非交互续聊」的预设都算旧版（缺省的 kind 就是交互式；服务端把 terminal 规整成缺省）', () => {
    assert.equal(isLegacyPreset(ok()), true)
    assert.equal(isLegacyPreset(ok({ command: '' })), true, '只开终端、不输入命令的也是')
    assert.equal(isLegacyPreset(headless), false)
    // 与「是不是续聊」互补：任何一条预设恰好是其中一种，清单里的行不会既有「运行」又被标成旧版。
    for (const l of [ok(), ok({ command: '' }), headless]) assert.notEqual(isLegacyPreset(l), isHeadlessPreset(l))
  })

  it('标记与说明：写明已停用、只能删除、去哪里开终端', () => {
    assert.match(LEGACY_PRESET_BADGE, /已停用/)
    assert.match(LEGACY_PRESET_HINT, /已停用/)
    assert.match(LEGACY_PRESET_HINT, /只能删除/)
    assert.match(LEGACY_PRESET_HINT, /ExecMesh/)
  })
})

describe('非交互续聊预设的草稿与校验（#126）', () => {
  const runOk = (over: Partial<NonNullable<TerminalLauncher['run']>> = {}): TerminalLauncher => ({
    id: 'r-1', name: '续聊', host: HOST, dir: '/srv/app', kind: 'headless', run: { posture: 'allowlist', workflow_id: 'wf-1', ...over },
  })
  const draft = (over: Partial<TerminalLauncher> = {}, run: Partial<NonNullable<TerminalLauncher['run']>> = {}) => draftOf({ ...runOk(run), ...over })
  const check = (d = draft(), others: TerminalLauncher[] = []) => validateDraft(d, { limits, others })

  it('互转：续聊预设转草稿再转回去，选项原样回来，不带命令与守护', () => {
    assert.equal(isHeadlessPreset(ok()), false)
    assert.equal(isHeadlessPreset(runOk()), true)

    const d = draftOf(runOk({ bin: 'cursor-agent', model: 'claude-sonnet-5-5-max', posture: 'force', conversation_id: 'chat-9', prompt: '继续' }))
    assert.deepEqual(d.run, { bin: 'cursor-agent', model: 'claude-sonnet-5-5-max', posture: 'force', workflow: 'wf-1', conversation: 'chat-9', prompt: '继续', maxRun: '', maxRunUnit: 'hour', autoResume: false, autoResumeOk: '', source: 'resume', afterNew: 'remember', origin: '' })
    assert.deepEqual(toLauncher(d), {
      id: 'r-1', name: '续聊', host: HOST, dir: '/srv/app', kind: 'headless',
      run: { posture: 'force', source: 'resume', bin: 'cursor-agent', model: 'claude-sonnet-5-5-max', workflow_id: 'wf-1', conversation_id: 'chat-9', prompt: '继续' },
    })
  })

  it('提交时规整：空字段不带，提示词里的空白（含换行）折成一个空格', () => {
    const t = toLauncher({ ...headlessDraft(HOST), id: 'r-2', name: '  续聊 ', dir: ' /w ', run: { ...blankRunDraft(), workflow: ' wf ', model: '  ', prompt: '  继续\n  做完   %workflow  ' } })
    assert.deepEqual(t, { id: 'r-2', name: '续聊', host: HOST, dir: '/w', kind: 'headless', run: { posture: 'allowlist', source: 'resume', workflow_id: 'wf', prompt: '继续 做完 %workflow' } })
    assert.equal(collapseSpaces('  a \t b\n\nc '), 'a b c')
    assert.equal(draftOf({ ...runOk(), run: undefined, kind: 'headless' }).run?.posture, 'allowlist', '缺运行配置时给空的草稿而不是崩')
  })

  it('合法的续聊草稿没有错误', () => {
    assert.deepEqual(check(), {})
    assert.deepEqual(check(draft({}, { workflow_id: '', conversation_id: 'e33e27ef-0fbb-46e4-9446-5dee56ae61fa' })), {})
    assert.deepEqual(check(draft({}, { bin: '~/.local/bin/agent', model: 'vendor/model:tag-1.5', posture: 'force', prompt: '继续 %workflow' })), {})
  })

  it('目录必填且必须是绝对路径：/ 开头，或 Windows 的盘符 / UNC 路径（#178）；~ 与相对写法不行', () => {
    assert.match(check(draft({ dir: '' })).dir ?? '', /请填写目录/)
    for (const dir of ['~/work', 'app', './app', 'C:work', 'C:', '\\\\srv']) {
      assert.ok(check(draft({ dir })).dir, `${dir} 应被拒绝`)
    }
    assert.match(check(draft({ dir: '~/work' })).dir ?? '', /绝对路径/)
    assert.equal(check(draft({ dir: '/srv/应用' })).dir, undefined)
    for (const dir of ['C:\\work', 'D:/项目/app', 'C:\\Program Files\\应用 一', '\\\\srv\\share\\app']) {
      assert.equal(check(draft({ dir })).dir, undefined, `${dir} 应合法`)
    }
  })

  it('Windows 路径的目录里有 cmd 语法字符、控制字符或多余的冒号：拒绝并说明是哪个字符（#178）', () => {
    for (const [dir, want] of [
      ['C:\\R&D', /「&」/], ['C:\\a"b', /「"」/], ['C:\\100%', /「%」/], ['C:\\a^b', /「\^」/], ['C:\\a|b', /「\|」/],
      ['C:\\a<b', /「<」/], ['C:\\a>b', /「>」/], ['C:\\hello!', /「!」/], ['C:\\*.txt', /「\*」/], ['C:\\a?b', /「\?」/],
      ['C:\\a:b', /冒号/],
    ] as const) {
      assert.match(check(draft({ dir })).dir ?? '', want, `${dir}`)
      assert.match(check(draft({ dir })).dir ?? '', /^目录/, `${dir}：原因要接在「目录」后面`)
    }
    // POSIX 路径不受这些规则影响（它们在 shell 里是被单引号包住的）
    for (const dir of ['/srv/R&D', '/srv/a b', '/srv/100%', "/srv/it's"]) assert.equal(check(draft({ dir })).dir, undefined, `${dir}`)
  })

  it('工作流编号与对话编号至少填一个；各自的格式', () => {
    assert.match(check(draft({}, { workflow_id: '', conversation_id: '' })).workflow ?? '', /至少|请填工作流编号/)
    assert.match(check(draft({}, { workflow_id: 'a b' })).workflow ?? '', /不能有空格/)
    assert.match(check(draft({}, { workflow_id: 'w'.repeat(129) })).workflow ?? '', /最长 128/)
    assert.equal(check(draft({}, { workflow_id: 'w'.repeat(128) })).workflow, undefined)
    assert.match(check(draft({}, { conversation_id: 'a b' })).conversation ?? '', /字母、数字、下划线和连字符/)
    assert.match(check(draft({}, { conversation_id: 'x'.repeat(65) })).conversation ?? '', /最长 64/)
    assert.equal(check(draft({}, { conversation_id: 'x'.repeat(64) })).conversation, undefined)
  })

  it('可执行文件：命令名或路径；前缀命令与 shell 不行；超长不行', () => {
    for (const bin of ['agent', 'cursor-agent', '/usr/local/bin/agent', '~/bin/agent', 'agent+v2']) {
      assert.equal(check(draft({}, { bin })).bin, undefined, `${bin} 应合法`)
    }
    for (const bin of ['agent --force', 'a;b', '$(x)', 'a b', "a'b", 'sudo', 'bash', 'env', 'exec', 'cd', '.']) {
      assert.ok(check(draft({}, { bin })).bin, `${bin} 应被拒绝`)
    }
    // #432 起这一栏可以带环境变量前缀，上限从 128 提到 256（服务端经 launcher_run_bin_max 下发，这里是默认值）。
    assert.equal(check(draft({}, { bin: 'a'.repeat(129) })).bin, undefined, '129 个字仍在 256 的上限内')
    assert.equal(check(draft({}, { bin: 'a'.repeat(256) })).bin, undefined, '恰好 256 个字合法')
    assert.match(check(draft({}, { bin: 'a'.repeat(257) })).bin ?? '', /最长 256/)
  })

  it('可执行文件（#178）：Windows 的命令名与盘符 / UNC 路径合法；cmd、powershell 这类 shell 与带 cmd 语法字符的路径不行', () => {
    for (const bin of ['agent.cmd', 'C:\\Users\\张三\\AppData\\Local\\cursor-agent\\agent.cmd', 'C:\\Program Files\\Cursor Agent\\agent.exe', 'C:/tools/agent.cmd', '\\\\srv\\share\\bin\\agent.cmd', '/bin/bash', '/usr/bin/zsh']) {
      assert.equal(check(draft({}, { bin })).bin, undefined, `${bin} 应合法`)
    }
    for (const bin of ['cmd', 'CMD', 'cmd.exe', 'powershell', 'PowerShell.exe', 'pwsh', 'wsl', 'C:\\Windows\\System32\\cmd.exe', 'C:\\Program Files\\Git\\bin\\bash.exe', 'C:\\R&D\\agent.cmd', 'C:\\a"b\\agent.cmd', 'C:\\bin\\', 'bin\\agent.cmd', 'C:agent.cmd']) {
      assert.ok(check(draft({}, { bin })).bin, `${bin} 应被拒绝`)
    }
  })

  it('模型名：字母数字开头，可含 . _ : / + -', () => {
    for (const model of ['claude-sonnet-5-5-max', 'gpt-5.2', 'vendor/model:tag', 'm1']) {
      assert.equal(check(draft({}, { model })).model, undefined, `${model} 应合法`)
    }
    for (const model of ['-x', '.x', 'a b', "a'b", 'a;b', '$(x)']) {
      assert.ok(check(draft({}, { model })).model, `${model} 应被拒绝`)
    }
    assert.match(check(draft({}, { model: 'm'.repeat(65) })).model ?? '', /最长 64/)
  })

  it('提示词：按折叠空白之后的字数算上限，控制字符不行', () => {
    assert.equal(check(draft({}, { prompt: '字'.repeat(1500) })).prompt, undefined)
    assert.match(check(draft({}, { prompt: '字'.repeat(1501) })).prompt ?? '', /最长 1500 个字，现在是 1501 个字/)
    assert.equal(check(draft({}, { prompt: '字 '.repeat(750) })).prompt, undefined, '折叠后 1499 个字，没超')
    assert.match(check(draft({}, { prompt: 'a\x1bb' })).prompt ?? '', /控制字符/)
  })

  it('名字：必填、不超长、不重名（不分大小写、空白折叠后比较，且不算它自己）', () => {
    assert.equal(check(draft({ name: '   ' })).name, '请给预设起个名字')
    assert.match(check(draft({ name: '字'.repeat(41) })).name ?? '', /名字最长 40 个字，现在是 41 个字/)
    assert.equal(check(draft({ name: '字'.repeat(40) })).name, undefined)
    assert.match(check(draft({ name: 'a\x1bb' })).name ?? '', /控制字符/)
    const other = { ...runOk(), id: 'r-2', name: 'cursor resume' }
    assert.match(check(draft({ name: 'Cursor Resume' }), [other]).name ?? '', /已经有一个叫「cursor resume」的预设/)
    assert.equal(check(draft({ id: 'r-2', name: 'Cursor Resume' }), [other]).name, undefined, '改的就是这一条自己，不算重名')
    assert.match(check(draft({ name: 'CURSOR   RESUME' }), [other]).name ?? '', /已经有一个叫/)
  })

  it('主机必填', () => {
    assert.equal(check(draft({ host: '' })).host, '请选择一台主机')
  })

  it('目录：换行 / 控制字符与超长被拒绝', () => {
    assert.match(check(draft({ dir: '/a\nb' })).dir ?? '', /换行或控制字符/)
    assert.match(check(draft({ dir: '/' + 'd'.repeat(512) })).dir ?? '', /目录最长 512/)
  })

  it('用服务端给的范围校验', () => {
    const tight = { ...LAUNCHER_DEFAULT_LIMITS, runPrompt: 5, runModel: 4, runBin: 3 }
    const e = validateDraft(draft({}, { prompt: '123456', model: 'abcde', bin: 'abcd' }), { limits: tight, others: [] })
    assert.deepEqual(Object.keys(e).sort(), ['bin', 'model', 'prompt'])
    const small = { ...LAUNCHER_DEFAULT_LIMITS, name: 5, dir: 10 }
    assert.deepEqual(Object.keys(validateDraft(draft({ name: '123456', dir: '/12345678901' }), { limits: small, others: [] })).sort(), ['dir', 'name'])
  })
})

describe('预设的最长运行时间（#141）', () => {
  const capLimits = { ...LAUNCHER_DEFAULT_LIMITS, runSupported: true, runMaxMinutes: 7 * 24 * 60 }
  const withRun = (maxRun: string, maxRunUnit: 'minute' | 'hour' | 'day' = 'hour') => {
    const d = headlessDraft(HOST)
    d.name = '续聊'
    d.dir = '/srv/app'
    d.run = { ...blankRunDraft(), workflow: 'wf-1', maxRun, maxRunUnit }
    return d
  }
  const check = (d: ReturnType<typeof withRun>, lim = capLimits) => validateDraft(d, { limits: lim, others: [] })

  it('数字加单位换算成整数分钟；留空是不设；写得不对是 NaN', () => {
    assert.equal(parseMaxRun('30', 'minute'), 30)
    assert.equal(parseMaxRun('2', 'hour'), 120)
    assert.equal(parseMaxRun('7', 'day'), 10080)
    assert.equal(parseMaxRun('1.5', 'hour'), 90, '1.5 小时正好是整数分钟')
    assert.equal(parseMaxRun(' 45 ', 'minute'), 45, '首尾空白不算')
    assert.equal(parseMaxRun('0.1', 'hour'), 6)
    assert.equal(parseMaxRun('', 'hour'), null)
    assert.equal(parseMaxRun('   ', 'day'), null)
    assert.equal(parseMaxRun(undefined, undefined), null, '会话页「运行」没有这个字段')
    for (const bad of ['abc', '-5', '1e3', '0x10', '1,5', '30分钟', '.5', '5.']) assert.ok(Number.isNaN(parseMaxRun(bad, 'minute')), `${bad} 应是 NaN`)
    assert.ok(Number.isNaN(parseMaxRun('0.5', 'minute')), '半分钟不是整数分钟')
    assert.ok(Number.isNaN(parseMaxRun('1.0001', 'hour')), '精度超过分钟的不接受')
    assert.equal(parseMaxRun('0', 'minute'), 0, '0 交给校验拒绝')
  })

  it('分钟与输入框互逆：整天用天、整小时用小时，其余用分钟', () => {
    assert.deepEqual(maxRunFields(undefined), { maxRun: '', maxRunUnit: 'hour' })
    assert.deepEqual(maxRunFields(0), { maxRun: '', maxRunUnit: 'hour' })
    assert.deepEqual(maxRunFields(30), { maxRun: '30', maxRunUnit: 'minute' })
    assert.deepEqual(maxRunFields(90), { maxRun: '90', maxRunUnit: 'minute' })
    assert.deepEqual(maxRunFields(120), { maxRun: '2', maxRunUnit: 'hour' })
    assert.deepEqual(maxRunFields(1440), { maxRun: '1', maxRunUnit: 'day' })
    assert.deepEqual(maxRunFields(10080), { maxRun: '7', maxRunUnit: 'day' })
    for (const m of [1, 30, 59, 60, 61, 90, 120, 1439, 1440, 1441, 10080]) {
      const f = maxRunFields(m)
      assert.equal(parseMaxRun(f.maxRun, f.maxRunUnit), m, `${m} 分钟往返`)
    }
  })

  it('旧预设（没有这个字段）转草稿是空；设了的转成草稿再提交，原样回到服务端', () => {
    const old: TerminalLauncher = { id: 'r-1', name: '续聊', host: HOST, dir: '/srv/app', kind: 'headless', run: { posture: 'allowlist', workflow_id: 'wf-1' } }
    assert.equal(draftOf(old).run?.maxRun, '')
    assert.equal('max_run_minutes' in (toLauncher(draftOf(old)).run ?? {}), false, '没设就不带')
    for (const m of [1, 30, 90, 120, 1440, 10080]) {
      const t = toLauncher(draftOf({ ...old, run: { ...old.run, max_run_minutes: m } }))
      assert.equal(t.run?.max_run_minutes, m, `${m} 分钟往返`)
    }
  })

  it('提交：填了才带，写错的不带（由校验拦下）', () => {
    assert.equal(toLauncher(withRun('30', 'minute')).run?.max_run_minutes, 30)
    assert.equal(toLauncher(withRun('2', 'hour')).run?.max_run_minutes, 120)
    assert.equal(toLauncher(withRun('3', 'day')).run?.max_run_minutes, 4320)
    for (const v of ['', ' ', 'abc', '0', '-1']) assert.equal('max_run_minutes' in (toLauncher(withRun(v)).run ?? {}), false, `「${v}」不带`)
  })

  it('校验：留空合法；1 分钟到上限之间合法；越界与写错给出带范围的提示', () => {
    assert.equal(check(withRun('')).maxRun, undefined)
    assert.equal(check(withRun('1', 'minute')).maxRun, undefined)
    assert.equal(check(withRun('7', 'day')).maxRun, undefined, '正好上限')
    assert.equal(check(withRun('10080', 'minute')).maxRun, undefined)
    assert.equal(check(withRun('1.5', 'hour')).maxRun, undefined)
    assert.deepEqual(check(withRun('30', 'minute')), {})

    assert.match(check(withRun('0', 'minute')).maxRun ?? '', /1 分钟到 7 天/)
    assert.match(check(withRun('8', 'day')).maxRun ?? '', /1 分钟到 7 天之间（留空 = 7 天）/)
    assert.match(check(withRun('10081', 'minute')).maxRun ?? '', /1 分钟到 7 天/)
    assert.match(check(withRun('abc')).maxRun ?? '', /请填一个正数/)
    assert.match(check(withRun('0.5', 'minute')).maxRun ?? '', /精确到分钟/)
    assert.match(check(withRun('-3')).maxRun ?? '', /请填一个正数/)
  })

  it('旧版 Hub 不认识这个选项（上限为 0）：不检查，也不会因它阻止保存', () => {
    assert.equal(check(withRun('abc'), { ...capLimits, runMaxMinutes: 0 }).maxRun, undefined)
  })

  it('会话页「运行」没有这个字段：照常校验、不受影响', () => {
    const e = validateDraft({ ...withRun(''), run: { ...blankRunDraft(), workflow: 'wf-1', maxRun: undefined, maxRunUnit: undefined } }, { limits: capLimits, others: [] })
    assert.deepEqual(e, {})
  })
})

describe('可选的主机与主机状态', () => {
  it('只列已启用的 Agent 主机，在线的排前面、同组按名字排序', () => {
    const a = host({ machine_code: 'A', hostname: 'zeta', online: true })
    const b = host({ machine_code: 'B', hostname: 'alpha', online: false })
    const c = host({ machine_code: 'C', hostname: 'beta', online: true })
    const ssh = host({ machine_code: 'S', hostname: 'ssh-box', kind: 'ssh' } as Partial<HostView>)
    const off = host({ machine_code: 'D', hostname: 'disabled-box', status: 'disabled' })
    assert.deepEqual(launcherHosts([a, b, c, ssh, off]).map(h => h.machine_code), ['C', 'A', 'B'])
  })

  it('主机状态给出可以直接展示的原因', () => {
    assert.deepEqual(hostReadiness(host()), { ok: true })
    const gone = hostReadiness(undefined)
    assert.ok(!gone.ok && gone.reason === 'missing' && /不在列表里/.test(gone.text))
    const ssh = hostReadiness(host({ kind: 'ssh' } as Partial<HostView>))
    assert.ok(!ssh.ok && ssh.reason === 'unsupported')
    const disabled = hostReadiness(host({ status: 'disabled' }))
    assert.ok(!disabled.ok && disabled.reason === 'disabled')
    const offline = hostReadiness(host({ online: false }))
    assert.ok(!offline.ok && offline.reason === 'offline' && offline.text === '主机离线')
  })
})

// ---------- Windows / macOS 主机（#163） ----------
// 没有真实的 Windows / macOS 主机可用：这里只按 Agent 握手时自报的系统名构造平台信息。
const WIN = { os: 'windows' }
const MAC = { os: 'macOS 14.5' }
const LINUX = { os: 'Debian GNU/Linux 13 (trixie)' }

describe('主机平台（#163）', () => {
  it('从主机信息取平台：系统名来自 Agent 握手时的自报', () => {
    assert.deepEqual(hostPlatformOf(host({ os: 'windows' })), WIN)
    assert.deepEqual(hostPlatformOf(host({ os: 'macOS 14.5' })), MAC)
    assert.deepEqual(hostPlatformOf(undefined), { os: undefined })
  })

  it('认出 Windows / macOS', () => {
    assert.equal(isWindowsHost('windows'), true)
    assert.equal(isWindowsHost('Windows 11'), true)
    assert.equal(isWindowsHost('macOS 14.5'), false)
    assert.equal(isWindowsHost(undefined), false)
    assert.equal(isMacHost('macOS 14.5'), true)
    assert.equal(isMacHost('macOS'), true)
    assert.equal(isMacHost('Darwin'), true)
    assert.equal(isMacHost('windows'), false)
    assert.equal(isMacHost('Debian GNU/Linux 13 (trixie)'), false)
  })
})

describe('目录写法的提醒（#163）', () => {
  it('不知道主机系统（没选主机、旧数据）或目录为空：不说话', () => {
    assert.equal(dirAdvice('C:\\work', undefined), '')
    assert.equal(dirAdvice('C:\\work', {}), '')
    assert.equal(dirAdvice('', WIN), '')
    assert.equal(dirAdvice('   ', LINUX), '')
  })

  it('非 Windows 主机上写了盘符 / UNC 路径：提醒要以 / 或 ~ 开头', () => {
    assert.match(dirAdvice('C:\\work', LINUX), /不是 Windows/)
    assert.match(dirAdvice('D:/work', MAC), /不是 Windows/)
    assert.match(dirAdvice('\\\\srv\\share', 'macOS 14.5'), /不是 Windows/)
    assert.equal(dirAdvice('/srv/app', LINUX), '')
    assert.equal(dirAdvice('~/work', MAC), '')
  })

  it('Windows 主机上写了 / 开头的路径：提醒写盘符路径', () => {
    assert.match(dirAdvice('/srv/app', WIN), /盘符/)
    assert.match(dirAdvice('/srv/app', 'windows'), /盘符/, '老写法：只传系统名')
  })

  it('Windows 主机 + 盘符路径、非 Windows 主机 + / 开头的路径：不提醒；~ 本来就是错误，由校验报，这里不说话（#178）', () => {
    assert.equal(dirAdvice('C:\\work', WIN), '')
    assert.equal(dirAdvice('C:\\work', 'windows'), '')
    assert.equal(dirAdvice('/srv/app', LINUX), '')
    assert.equal(dirAdvice('~/work', WIN), '')
    assert.equal(dirAdvice('~/work', LINUX), '')
  })

  it('提醒的内容：非 Windows 要以 / 开头（不提 ~），Windows 要写盘符路径', () => {
    assert.match(dirAdvice('C:\\work', LINUX), /以 \/ 开头。/)
    assert.doesNotMatch(dirAdvice('C:\\work', LINUX), /~/)
  })

  it('目录输入框的示例跟着主机系统走', () => {
    assert.equal(dirPlaceholder(WIN), 'C:\\work\\RelayMesh')
    assert.equal(dirPlaceholder('windows'), 'C:\\work\\RelayMesh')
    assert.equal(dirPlaceholder(MAC), '/Users/你/projects/RelayMesh')
    assert.equal(dirPlaceholder(LINUX), '/home/user/RelayMesh')
    assert.equal(dirPlaceholder(undefined), '/home/user/RelayMesh')
  })
})

describe('预设的异常退出自动续跑开关（#151）', () => {
  const old: TerminalLauncher = { id: 'r-1', name: '续聊', host: HOST, dir: '/srv/app', kind: 'headless', run: { posture: 'allowlist', workflow_id: 'wf-1' } }

  it('默认关闭：新草稿是关的，旧预设（没有这个字段）转草稿也是关的，提交时不带字段', () => {
    assert.equal(blankRunDraft().autoResume, false)
    assert.equal(headlessDraft(HOST).run?.autoResume, false)
    assert.equal(draftOf(old).run?.autoResume, false)
    assert.equal('auto_resume' in (toLauncher(draftOf(old)).run ?? {}), false, '关着就不带，服务端存下来的预设保持原样')
  })

  it('打开后提交 auto_resume: true，再转成草稿原样回来；关掉后不再带', () => {
    const on = toLauncher(draftOf({ ...old, run: { ...old.run, auto_resume: true } }))
    assert.equal(on.run?.auto_resume, true)
    assert.equal(draftOf(on).run?.autoResume, true)
    const d = draftOf(on)
    d.run = { ...blankRunDraft(), ...d.run, autoResume: false }
    assert.equal('auto_resume' in (toLauncher(d).run ?? {}), false)
  })

  it('只认明确的 true：服务端给了别的值（旧版本、脏数据）都当作关', () => {
    for (const v of [false, undefined, null, 0, 1, 'true'] as unknown[]) {
      assert.equal(draftOf({ ...old, run: { ...old.run, auto_resume: v as boolean } }).run?.autoResume, false, String(v))
    }
  })

  it('会话页「运行」没有这个字段的草稿也能提交：不带', () => {
    const d = headlessDraft(HOST)
    d.name = '续聊'
    d.run = { bin: '', model: '', posture: 'allowlist', workflow: 'wf-1', conversation: '', prompt: '' }
    assert.equal('auto_resume' in (toLauncher(d).run ?? {}), false)
  })
})

describe('预设的对话来源：新会话 / 最近会话 / 指定会话（#191，沿用 #176 第三期的「新开对话」）', () => {
  const base: TerminalLauncher = { id: 'ea-1', name: '启用 Agent · x', host: HOST, dir: '/srv/app', kind: 'headless', run: { posture: 'force', workflow_id: 'wf-1' } }
  const lim = { ...LAUNCHER_DEFAULT_LIMITS, runSupported: true, runNewPromptDefault: '新开提示词' }
  const errorsOf = (run: Partial<RunDraft>) => {
    const d = draftOf(base)
    d.run = { ...blankRunDraft(), ...d.run, workflow: 'wf-1', ...run }
    return validateDraft(d, { limits: lim, others: [] })
  }
  const runOf = (run: Partial<RunDraft>) => toRun({ ...blankRunDraft(), workflow: 'wf-1', ...run })

  it('默认是指定会话：新草稿与存量预设都是 resume，选「运行之后」的默认是记下编号', () => {
    assert.equal(blankRunDraft().source, 'resume')
    assert.equal(blankRunDraft().afterNew, 'remember')
    assert.equal(blankRunDraft().origin, '')
    assert.equal(headlessDraft(HOST).run?.source, 'resume')
    assert.equal(draftOf(base).run?.source, 'resume')
    assert.equal(draftOf(base).run?.afterNew, 'remember')
    const out = toLauncher(draftOf(base)).run ?? {}
    assert.equal(out.source, 'resume', '提交时总是带明确的来源（存量预设保存一次之后就不再靠旧字段推导）')
    assert.equal('after_new' in out, false, '只有新会话才带「运行之后」')
    assert.equal('new_conversation' in out, false, '旧字段不再提交（服务端自己维护镜像）')
    assert.equal('origin' in out, false)
  })

  it('存量预设按旧字段推导：只认明确的 true 才是新会话；设了 source 就用 source', () => {
    const legacy = (v: unknown) => draftOf({ ...base, run: { ...base.run, new_conversation: v as boolean } }).run
    assert.equal(legacy(true)?.source, 'new')
    assert.equal(legacy(true)?.afterNew, 'remember')
    for (const v of [false, undefined, null, 0, 1, 'true'] as unknown[]) assert.equal(legacy(v)?.source, 'resume', String(v))
    // 旧字段是 true 但已经明确设了别的来源：以 source 为准
    assert.equal(draftOf({ ...base, run: { ...base.run, new_conversation: true, source: 'continue' } }).run?.source, 'continue')
    assert.equal(effectiveSource({ source: 'continue', new_conversation: false }), 'continue')
    assert.equal(effectiveSource({ source: 'bogus' as never, new_conversation: true }), 'new', '不认识的 source 当作没设')
    assert.equal(effectiveSource(undefined), 'resume')
  })

  it('「运行之后」：只在新会话下有意义，默认记下编号，stay / continue 原样往返', () => {
    assert.equal(effectiveAfterNew({ source: 'resume' }), '')
    assert.equal(effectiveAfterNew({ source: 'continue', after_new: 'stay' }), '', '最近会话没有「运行之后」')
    assert.equal(effectiveAfterNew({ source: 'new' }), 'remember')
    assert.equal(effectiveAfterNew({ new_conversation: true }), 'remember')
    assert.equal(effectiveAfterNew({ source: 'new', after_new: 'bogus' as never }), 'remember')
    for (const a of ['stay', 'continue'] as const) {
      const saved = toLauncher(draftOf({ ...base, run: { ...base.run, source: 'new', after_new: a } }))
      assert.equal(saved.run?.source, 'new')
      assert.equal(saved.run?.after_new, a)
      assert.equal(draftOf(saved).run?.afterNew, a)
    }
    assert.equal(runOf({ source: 'new', afterNew: undefined }).after_new, 'remember')
  })

  it('提交：对话编号只在指定会话时带，另外两种来源下藏着的输入不会悄悄生效', () => {
    assert.equal(runOf({ source: 'resume', conversation: ' chat-1 ' }).conversation_id, 'chat-1')
    for (const source of ['new', 'continue'] as const) {
      const out = runOf({ source, conversation: 'chat-1' })
      assert.equal(out.source, source)
      assert.equal('conversation_id' in out, false, source)
    }
    assert.equal('after_new' in runOf({ source: 'continue', afterNew: 'stay' }), false)
    // 草稿里没有 source（会话页「运行」）= 指定会话
    assert.equal(draftSource({}), 'resume')
    assert.equal(draftSource({ source: 'bogus' as never }), 'resume')
    assert.equal(draftSource({ source: 'continue' }), 'continue')
  })

  it('来源标记不是表单的选项，但编辑保存时必须原样带回去（否则编辑一次「启用 Agent」创建的预设就丢了标记）', () => {
    const enabled: TerminalLauncher = { ...base, run: { ...base.run, new_conversation: true, origin: 'enable_agent' } }
    const d = draftOf(enabled)
    assert.equal(d.run?.origin, 'enable_agent')
    assert.equal(d.run?.source, 'new')
    d.name = '改了个名字'
    const saved = toLauncher(d)
    assert.equal(saved.run?.origin, 'enable_agent')
    assert.equal(saved.run?.source, 'new')
    assert.equal(saved.run?.after_new, 'remember')
    // 手工建的没有标记：不凭空带
    assert.equal('origin' in (toLauncher(draftOf(base)).run ?? {}), false)
  })

  it('校验：新会话与最近会话都要填工作流编号；指定会话要工作流编号或对话编号（与服务端一致）', () => {
    assert.equal(hasErrors(errorsOf({ source: 'new' })), false)
    assert.equal(hasErrors(errorsOf({ source: 'continue' })), false)
    assert.match(errorsOf({ source: 'new', workflow: '' }).workflow ?? '', /「新会话」要填工作流编号/)
    assert.match(errorsOf({ source: 'continue', workflow: '' }).workflow ?? '', /「最近会话」要填工作流编号/)
    // 最近会话不能靠固定对话编号蒙混过关：藏着的编号不提交，所以只填编号也算缺工作流
    assert.match(errorsOf({ source: 'continue', workflow: '', conversation: 'chat-1' }).workflow ?? '', /「最近会话」要填工作流编号/)
    assert.match(errorsOf({ source: 'resume', workflow: '' }).workflow ?? '', /请填工作流编号/)
    assert.equal(errorsOf({ source: 'resume', workflow: '', conversation: 'chat-1' }).workflow, undefined, '指定会话只固定编号也行')
    assert.equal(errorsOf({ source: 'resume', conversation: 'chat-1' }).conversation, undefined)
    assert.match(errorsOf({ source: 'resume', conversation: 'a b' }).conversation ?? '', /对话编号只能含/)
    // 选了新会话 / 最近会话后，之前填的指定会话编号即使不合法也不再挡保存（它不会被提交）
    assert.equal(errorsOf({ source: 'new', conversation: 'a b' }).conversation, undefined)
    assert.equal(errorsOf({ source: 'continue', conversation: 'a b' }).conversation, undefined)
  })

  it('会话页「运行」的草稿没有来源：按指定会话校验与提交（不带 source 之外的新字段）', () => {
    const e = validateRunOptions({ bin: '', model: '', posture: 'allowlist', workflow: '', conversation: '', prompt: '' }, lim)
    assert.match(e.workflow ?? '', /请填工作流编号/)
    assert.equal(validateRunOptions({ bin: '', model: '', posture: 'allowlist', workflow: 'wf-1', conversation: '', prompt: '' }, lim).workflow, undefined)
  })

  it('旧版 Hub 不返回新会话的默认提示词时：limits 里是空串（表单不提供三选一，除非预设本来就不是指定会话）', () => {
    assert.equal(LAUNCHER_DEFAULT_LIMITS.runNewPromptDefault, '')
    assert.equal(launcherLimits({ launcher_run_prompt_max: 600 }).runNewPromptDefault, '')
    assert.equal(launcherLimits({ launcher_run_new_prompt_default: '默认 %workflow' }).runNewPromptDefault, '默认 %workflow')
  })
})

describe('续跑成功的判定时长（#172）', () => {
  const old: TerminalLauncher = { id: 'r-1', name: '续聊', host: HOST, dir: '/srv/app', kind: 'headless', run: { posture: 'allowlist', workflow_id: 'wf-1', auto_resume: true } }
  const lim = { ...LAUNCHER_DEFAULT_LIMITS, runSupported: true }
  const errorsOf = (run: Partial<RunDraft>, autoResume = true) => {
    const d = draftOf(old)
    d.run = { ...blankRunDraft(), ...d.run, workflow: 'wf-1', autoResume, ...run }
    return validateDraft(d, { limits: lim, others: [] })
  }

  it('默认 10 分钟、上限 1 天（与服务端一致）', () => {
    assert.equal(AUTO_RESUME_OK_DEFAULT_MINUTES, 10)
    assert.equal(AUTO_RESUME_OK_MAX_MINUTES, 1440)
  })

  it('输入的解析：留空 = 默认；纯数字才算；0 与超限留给校验拒绝', () => {
    assert.equal(parseAutoResumeOk(undefined), null)
    assert.equal(parseAutoResumeOk(''), null)
    assert.equal(parseAutoResumeOk('   '), null)
    assert.equal(parseAutoResumeOk('10'), 10)
    assert.equal(parseAutoResumeOk(' 45 '), 45)
    assert.equal(parseAutoResumeOk('007'), 7)
    assert.equal(parseAutoResumeOk('0'), 0)
    for (const bad of ['1.5', '-3', '10分钟', '1e3', 'abc', '0x10', '+5']) assert.ok(Number.isNaN(parseAutoResumeOk(bad)), bad)
  })

  it('留空不带字段；填了转成 auto_resume_ok_minutes，转回草稿原样回来', () => {
    assert.equal(draftOf(old).run?.autoResumeOk, '', '旧预设（没有这个字段）转草稿是空')
    assert.equal(blankRunDraft().autoResumeOk, '')
    assert.equal('auto_resume_ok_minutes' in (toLauncher(draftOf(old)).run ?? {}), false, '留空不带，服务端存下来的预设保持原样')
    const set = toLauncher(draftOf({ ...old, run: { ...old.run, auto_resume_ok_minutes: 45 } }))
    assert.equal(set.run?.auto_resume_ok_minutes, 45)
    assert.equal(draftOf(set).run?.autoResumeOk, '45')
    const d = draftOf(set)
    d.run = { ...blankRunDraft(), ...d.run, autoResumeOk: '  30 ' }
    assert.equal(toLauncher(d).run?.auto_resume_ok_minutes, 30, '首尾空白不影响')
  })

  it('关着自动续跑就不带判定时长（它只在开着时才有意义）；草稿里的值保留，再打开还在', () => {
    const d = draftOf({ ...old, run: { ...old.run, auto_resume_ok_minutes: 45 } })
    d.run = { ...blankRunDraft(), ...d.run, autoResume: false }
    const out = toLauncher(d).run ?? {}
    assert.equal('auto_resume' in out, false)
    assert.equal('auto_resume_ok_minutes' in out, false)
    assert.equal(d.run.autoResumeOk, '45')
  })

  it('服务端给了不合理的值（旧版本、脏数据）：转草稿当作没设', () => {
    for (const v of [0, -5, undefined, null, 'x'] as unknown[]) {
      assert.equal(draftOf({ ...old, run: { ...old.run, auto_resume_ok_minutes: v as number } }).run?.autoResumeOk, '', String(v))
    }
    assert.equal(draftOf({ ...old, run: { ...old.run, auto_resume_ok_minutes: 12.9 } }).run?.autoResumeOk, '12', '小数向下取整')
  })

  it('校验：留空、1 到 1440 的整数合法；0、超限、小数、非数字被拒绝并说明范围', () => {
    for (const ok of ['', '1', '10', '1440']) assert.equal(errorsOf({ autoResumeOk: ok }).autoResumeOk, undefined, ok || '留空')
    for (const bad of ['0', '1441', '99999', '1.5', '-1', 'abc', '10分钟']) {
      assert.match(errorsOf({ autoResumeOk: bad }).autoResumeOk ?? '', /1 到 1440 之间的整数分钟（留空 = 10 分钟）/, bad)
    }
  })

  it('没开自动续跑时不检查判定时长（它此时被忽略）', () => {
    assert.equal(errorsOf({ autoResumeOk: 'abc' }, false).autoResumeOk, undefined)
  })

  it('会话页「运行」的草稿没有这个字段：照常校验、不带', () => {
    const d = headlessDraft(HOST)
    d.name = '续聊'
    d.run = { bin: '', model: '', posture: 'allowlist', workflow: 'wf-1', conversation: '', prompt: '' }
    assert.equal('auto_resume_ok_minutes' in (toLauncher(d).run ?? {}), false)
    assert.equal(validateRunOptions(d.run, lim).autoResumeOk, undefined)
  })
})

// 与服务端 internal/store/headless_paths_test.go 逐条对齐的表：前后端对「什么写法合法」必须给出同一个答案，
// 否则要么前端放行、服务端拒绝（用户点保存才看到错误），要么前端拦住了服务端本来接受的写法。
describe('Windows 路径与可执行文件的写法（#178，与服务端同一套规则）', () => {
  it('isWindowsAbsPath：盘符或 UNC 才算绝对路径', () => {
    const table: Array<[string, boolean]> = [
      ['C:\\work', true], ['c:\\work\\项目', true], ['C:/work', true], ['C:\\', true], ['D:\\Program Files (x86)\\x', true],
      ['\\\\srv\\share', true], ['\\\\srv\\share\\dir', true], ['\\\\srv/share', true],
      ['\\\\srv', false], ['\\\\\\share', false], ['C:work', false], ['C:', false], ['/home/me', false], ['~/work', false],
      ['work\\sub', false], ['', false], ['1:\\x', false], ['CC:\\x', false],
    ]
    for (const [p, want] of table) assert.equal(isWindowsAbsPath(p), want, JSON.stringify(p))
  })

  it('windowsPathProblem：没问题返回空串，有问题的指出字符', () => {
    for (const p of ['C:\\work', 'C:\\Program Files (x86)\\Cursor', "C:\\Users\\O'Brien\\proj", 'C:\\用户\\项目 一', '\\\\srv\\share\\a b',
      'C:\\a.b\\c-d_e+f', 'C:\\路径\\‘弯引号’', 'D:\\#hash\\@at\\[br]\\{cb}', 'C:\\a,b;c=d', 'C:\\$HOME\\x', 'C:\\back`tick']) {
      assert.equal(windowsPathProblem(p), '', JSON.stringify(p))
    }
    const bad: Array<[string, string]> = [
      ['C:\\a"b', '「"」'], ['C:\\100%', '「%」'], ['C:\\a^b', '「^」'], ['C:\\R&D', '「&」'], ['C:\\a|b', '「|」'], ['C:\\a<b', '「<」'],
      ['C:\\a>b', '「>」'], ['C:\\hello!', '「!」'], ['C:\\*.txt', '「*」'], ['C:\\a?b', '「?」'],
      ['C:\\a\nb', '控制字符'], ['C:\\a\u0000b', '控制字符'], ['C:\\a\tb', '控制字符'], ['C:\\a:b', '冒号'], ['\\\\srv\\sh:re', '冒号'],
    ]
    for (const [p, want] of bad) assert.ok(windowsPathProblem(p).includes(want), `${JSON.stringify(p)} 应报含 ${want}，得到 ${windowsPathProblem(p)}`)
  })

  it('validHeadlessBin：预设保存时不知道主机系统，POSIX 与 Windows 两种写法都接受', () => {
    const valid = [
      'agent', 'cursor-agent', '~/.local/bin/agent', '/usr/local/bin/agent', './agent', 'a.b_c+d-e', 'agent.cmd', '/bin/bash', '/usr/bin/zsh',
      'C:\\Users\\张三\\AppData\\Local\\cursor-agent\\agent.cmd', 'C:\\Program Files\\Cursor Agent\\agent.exe', 'C:/tools/agent.cmd',
      '\\\\srv\\share\\bin\\agent.cmd', 'D:\\agent',
    ]
    for (const b of valid) assert.equal(validHeadlessBin(b), true, `${b} 应合法`)
    const invalid = [
      '', ' ', 'agent --x', 'agent;rm', 'agent&x', 'a b', '$(x)', '`x`', 'agent\n', "'agent'", '"agent"',
      'cd', 'env', 'sudo', 'bash', 'sh', 'exec', 'time', 'nohup',
      'cmd', 'CMD', 'cmd.exe', 'powershell', 'PowerShell.exe', 'pwsh', 'pwsh.exe', 'wsl', 'wsl.exe',
      'C:\\Windows\\System32\\cmd.exe', 'C:\\Windows\\System32\\WindowsPowerShell\\v1.0\\powershell.exe', 'C:\\Program Files\\PowerShell\\7\\pwsh.exe',
      'C:\\Program Files\\Git\\bin\\bash.exe', 'C:\\tools\\sh.exe',
      'C:\\R&D\\agent.cmd', 'C:\\a"b\\agent.cmd', 'C:\\100%\\agent.cmd', 'C:\\a^b\\agent.cmd', 'C:\\a|b\\agent.cmd', 'C:\\hello!\\agent.cmd',
      'C:\\bin\\', 'C:/bin/', ' C:\\bin\\agent.cmd', 'C:\\bin\\agent.cmd ', 'bin\\agent.cmd', 'C:agent.cmd', '\\\\srv',
    ]
    for (const b of invalid) assert.equal(validHeadlessBin(b), false, `${JSON.stringify(b)} 应不合法`)
  })

  it('validWindowsBin：Windows 主机上只认命令名与盘符 / UNC 路径，POSIX 写法不能用', () => {
    for (const b of ['agent', 'agent.cmd', 'cursor-agent', 'C:\\x\\agent.cmd', 'C:\\Program Files\\x y\\agent.cmd', '\\\\h\\s\\agent.cmd']) {
      assert.equal(validWindowsBin(b), true, `${b} 应合法`)
    }
    for (const b of ['~/.local/bin/agent', '/usr/bin/agent', './agent', '../agent', 'a/b', 'a\\b', '', 'cmd', 'time', 'cd', 'set']) {
      assert.equal(validWindowsBin(b), false, `${JSON.stringify(b)} 应不合法`)
    }
  })
})

// 可执行文件前面的环境变量前缀（#432）：规则与服务端 internal/store/headless_env.go（TestSplitHeadlessBin 等）逐项对齐。
describe('可执行文件的环境变量前缀（#432）', () => {
  const ev = (...kv: string[]) => Array.from({ length: kv.length / 2 }, (_, i) => ({ name: kv[i * 2], value: kv[i * 2 + 1] }))

  it('splitHeadlessBin：没有前缀的写法原样返回，有前缀的拆成变量与命令', () => {
    const plain: string[] = [
      '', 'agent', '~/.local/bin/agent', 'C:\\Program Files\\Cursor Agent\\agent.exe', 'agent --x', 'FOO-BAR=1 agent', '1FOO=1 agent', '=x agent',
    ]
    for (const b of plain) assert.deepEqual(splitHeadlessBin(b), { env: [], exe: b, error: '' }, `${JSON.stringify(b)} 没有前缀，应原样返回`)
    const withEnv: Array<[string, ReturnType<typeof ev>, string]> = [
      ['GROK_TITLE_REFRESH=0 agent', ev('GROK_TITLE_REFRESH', '0'), 'agent'],
      ['A=1 b_2=x/y:z /usr/bin/agent', ev('A', '1', 'b_2', 'x/y:z'), '/usr/bin/agent'],
      ['FOO= agent', ev('FOO', ''), 'agent'],
      ['FOO=a=b agent', ev('FOO', 'a=b'), 'agent'],
      ['FOO=a.b,c:d/e@f%g+h=i-j_k agent', ev('FOO', 'a.b,c:d/e@f%g+h=i-j_k'), 'agent'],
      ['  FOO=1 \t BAR=2   agent  ', ev('FOO', '1', 'BAR', '2'), 'agent'],
      ['HTTPS_PROXY=http://127.0.0.1:7890 agent', ev('HTTPS_PROXY', 'http://127.0.0.1:7890'), 'agent'],
      ['FOO=1 agent --x', ev('FOO', '1'), 'agent --x'], // 前缀后面的写法不合法也照拆，由 validHeadlessBin 按原规则判
    ]
    for (const [b, env, exe] of withEnv) assert.deepEqual(splitHeadlessBin(b), { env, exe, error: '' }, JSON.stringify(b))
  })

  it('splitHeadlessBin：写错的前缀给一句点名变量的话', () => {
    const long = (n: number) => 'x'.repeat(n)
    const bad: Array<[string, string]> = [
      ['FOO=1', '后面要写命令或路径'], ['FOO=1  \t', '后面要写命令或路径'],
      ['FOO="a b" agent', 'FOO'], ["FOO='a' agent", 'FOO'], ['FOO=$HOME agent', 'FOO'], ['FOO=`id` agent', 'FOO'], ['FOO=a;b agent', 'FOO'],
      ['FOO=~/x agent', 'FOO'], ['FOO=a\\b agent', 'FOO'], ['FOO=a\nb agent', 'FOO'], ['FOO=中文 agent', 'FOO'],
      ['FOO=1 FOO=2 agent', '写了不止一次'],
      ['RELAYMESH_TOKEN=x agent', 'Hub 自己的通道'], ['relaymesh_x=1 agent', 'Hub 自己的通道'],
      ['PATH=/tmp agent', 'PATH'], ['path=/tmp agent', 'path'], ['ENV=/tmp/x agent', 'ENV'], ['IFS=x agent', 'IFS'], ['SHELLOPTS=xtrace agent', 'SHELLOPTS'],
      ['BASHOPTS=x agent', 'BASHOPTS'], ['PS4=x agent', 'PS4'], ['PROMPT_COMMAND=x agent', 'PROMPT_COMMAND'], ['NODE_OPTIONS=--require=/tmp/x agent', 'NODE_OPTIONS'],
      ['LD_PRELOAD=/tmp/x.so agent', 'LD_PRELOAD'], ['LD_LIBRARY_PATH=/tmp agent', 'LD_LIBRARY_PATH'], ['DYLD_INSERT_LIBRARIES=/tmp/x agent', 'DYLD_INSERT_LIBRARIES'],
      ['BASH_ENV=/tmp/x agent', 'BASH_ENV'],
      [`${long(65)}=1 agent`, '最长 64'], [`FOO=${long(129)} agent`, '最长 128'], ['A=1 B=1 C=1 D=1 E=1 F=1 G=1 H=1 I=1 agent', '最多 8 个'],
    ]
    for (const [b, want] of bad) {
      const r = splitHeadlessBin(b)
      assert.ok(r.error.includes(want), `${JSON.stringify(b)} 应报含「${want}」，得到「${r.error}」`)
      assert.deepEqual([r.env, r.exe], [[], ''], `${JSON.stringify(b)} 出错时不返回半截结果`)
    }
    // 边界上的合法写法：名字 64 个字、值 128 个字、正好 8 个变量。
    assert.equal(splitHeadlessBin(`${long(64)}=1 agent`).error, '')
    assert.equal(splitHeadlessBin(`FOO=${long(128)} agent`).error, '')
    assert.equal(splitHeadlessBin('A=1 B=1 C=1 D=1 E=1 F=1 G=1 H=1 agent').env.length, 8)
  })

  it('headlessBinHasEnvPrefix：只看第一个词的写法，不判对错', () => {
    const table: Record<string, boolean> = {
      'A=1 agent': true, '  A=1 agent': true, 'FOO= agent': true, 'a_b=x': true, 'LD_PRELOAD=x agent': true,
      agent: false, '': false, '=x': false, 'A-B=1 agent': false, '1A=1': false, 'C:\\Program Files\\x\\agent.cmd': false, 'agent A=1': false,
    }
    for (const [b, want] of Object.entries(table)) assert.equal(headlessBinHasEnvPrefix(b), want, JSON.stringify(b))
  })

  it('validHeadlessBin：前缀后面仍按原规则判，Windows 的写法不能带前缀', () => {
    const valid = [
      'GROK_TITLE_REFRESH=0 agent', 'GROK_TITLE_REFRESH=0 grok', 'GROK_TITLE_REFRESH=0 gork', 'FOO=1 ~/.local/bin/agent', 'A=1 B=2 /opt/agent',
      'http_proxy=http://127.0.0.1:7890 agent', 'FOO= agent', 'FOO=1 /bin/bash',
    ]
    for (const b of valid) assert.equal(validHeadlessBin(b), true, `${b} 应合法`)
    const invalid = [
      'FOO=1', 'FOO=1 ', 'FOO=1 agent --x', 'FOO=1 agent;rm', 'FOO=1 a b',
      'FOO=1 env', 'FOO=1 sudo', 'FOO=1 bash', 'FOO=1 sh', 'FOO=1 cd', 'FOO=1 cmd', 'FOO=1 powershell', 'FOO=1 pwsh', 'FOO=1 wsl',
      'FOO=1 C:\\tools\\agent.cmd', 'FOO=1 D:\\agent',
      'FOO=a$b agent', 'LD_PRELOAD=/x agent', 'PATH=/x agent', 'RELAYMESH_X=1 agent', 'A=1 A=2 agent',
      'FOO-BAR=1 agent', '1FOO=1 agent',
    ]
    for (const b of invalid) assert.equal(validHeadlessBin(b), false, `${JSON.stringify(b)} 应不合法`)
  })

  it('headlessBinProblem：没问题是空串；变量写错点名变量；其他写错给通用提示并带上前缀的写法', () => {
    assert.equal(headlessBinProblem('GROK_TITLE_REFRESH=0 agent'), '')
    assert.equal(headlessBinProblem('agent'), '')
    assert.match(headlessBinProblem('FOO=a;b agent'), /环境变量不合法：变量 FOO 的值只能含/)
    assert.match(headlessBinProblem('LD_PRELOAD=/x agent'), /环境变量不合法：变量 LD_PRELOAD /)
    assert.match(headlessBinProblem('FOO=1'), /环境变量不合法：环境变量后面要写命令或路径/)
    assert.match(headlessBinProblem('agent --x'), /GROK_TITLE_REFRESH=0 agent（仅 Linux \/ macOS）/)
    assert.match(headlessBinProblem('FOO=1 sudo'), /前缀命令/)
  })

  it('校验预设：整栏（前缀 + 命令）一起算长度，上限跟服务端给的；SDK 引擎不能带前缀', () => {
    const lim = { ...LAUNCHER_DEFAULT_LIMITS, runSupported: true }
    assert.equal(LAUNCHER_DEFAULT_LIMITS.runBin, 256, '默认上限与服务端 MaxHeadlessBinRunes 一致')
    const mk = (bin: string, engine: 'cli' | 'sdk' = 'cli') => {
      const d = headlessDraft(HOST, engine)
      d.name = '续聊'
      d.dir = '/srv/app'
      d.run = { ...d.run, workflow: 'wf-1', bin }
      return d
    }
    const check = (bin: string, engine: 'cli' | 'sdk' = 'cli', l = lim) => validateDraft(mk(bin, engine), { limits: l, others: [] })
    // CLI 引擎：能带前缀。
    assert.equal(check('GROK_TITLE_REFRESH=0 grok').bin, undefined)
    assert.equal(check('  GROK_TITLE_REFRESH=0   grok ').bin, undefined)
    assert.match(check('FOO=a;b agent').bin ?? '', /环境变量不合法/)
    // 长度：整栏一起算。
    const ok = `FOO=${'x'.repeat(100)} BAR=${'y'.repeat(100)} /opt/agent`
    assert.equal(check(ok).bin, undefined)
    assert.match(check(`${ok}/${'z'.repeat(60)}`).bin ?? '', /最长 256/)
    assert.match(check('FOO=1 agent', 'cli', { ...lim, runBin: 8 }).bin ?? '', /最长 8/)
    // SDK 引擎：可执行文件是垫片的路径，前缀明确拒绝，并说明怎么办；不带前缀照常通过。
    assert.equal(check('FOO=1 ~/.local/bin/relaymesh-sdk-agent', 'sdk').bin, SDK_BIN_ENV_PREFIX_MSG)
    assert.match(SDK_BIN_ENV_PREFIX_MSG, /~\/\.profile/)
    assert.equal(check(SDK_DEFAULT_BIN, 'sdk').bin, undefined)
    // 前缀写错时，SDK 引擎也先报变量的问题（一次只说一件事）。
    assert.match(check('LD_PRELOAD=/x ~/.local/bin/relaymesh-sdk-agent', 'sdk').bin ?? '', /环境变量不合法/)
  })

  it('toRun：前缀原样提交（只去掉首尾空白），没有前缀的提交内容不变', () => {
    const d = headlessDraft(HOST)
    d.run = { ...d.run, workflow: 'wf-1', bin: '  GROK_TITLE_REFRESH=0 grok ' }
    assert.equal(toRun(d.run).bin, 'GROK_TITLE_REFRESH=0 grok')
    d.run = { ...d.run, bin: '' }
    assert.equal('bin' in toRun(d.run), false, '留空不带 bin，与以前一个字节都不变')
    d.run = { ...d.run, bin: '~/.local/bin/agent' }
    assert.equal(toRun(d.run).bin, '~/.local/bin/agent')
  })
})

describe('Cursor SDK 引擎的草稿、提交与校验（#384）', () => {
  const sdkRunOf = (sdk?: LauncherSDK, over: Partial<NonNullable<TerminalLauncher['run']>> = {}): TerminalLauncher => ({
    id: 'r-1', name: 'SDK 续聊', host: HOST, dir: '/srv/app', kind: 'headless',
    run: { posture: 'allowlist', workflow_id: 'wf-1', engine: 'sdk', ...(sdk ? { sdk } : {}), ...over },
  })
  const check = (d: ReturnType<typeof draftOf>) => validateDraft(d, { limits, others: [] })
  const withSdk = (over: Partial<SdkDraft>) => {
    const d = draftOf(sdkRunOf())
    d.run = { ...blankRunDraft(), ...d.run, sdk: { ...blankSdkDraft(), ...over } }
    return d
  }

  it('没设引擎就是 CLI：草稿里没有 engine / sdk 这两个键（CLI 预设的草稿与以前一个键都不差）', () => {
    assert.equal(draftEngine({}), 'cli')
    assert.equal(draftEngine({ engine: 'cli' }), 'cli')
    assert.equal(draftEngine({ engine: 'sdk' }), 'sdk')
    assert.equal('engine' in blankRunDraft(), false)
    assert.equal('sdk' in blankRunDraft(), false)
    const d = draftOf(sdkRunOf(undefined, { engine: undefined }))
    assert.equal('engine' in (d.run ?? {}), false)
    assert.equal('sdk' in (d.run ?? {}), false)
    assert.equal(isSdkPreset({}), false)
    assert.equal(isSdkPreset({ run: { posture: 'allowlist' } }), false)
    assert.equal(isSdkPreset({ run: { posture: 'allowlist', engine: 'cli' } }), false)
    assert.equal(isSdkPreset({ run: { posture: 'allowlist', engine: 'sdk' } }), true)
  })

  it('「<动词><预设叫法>」：SDK 前留一个空格（和按钮上的「新建 SDK 预设」一致），续聊预设全是汉字不留', () => {
    assert.equal(presetPhrase('新建', 'sdk'), '新建 SDK 预设')
    assert.equal(presetPhrase('编辑', 'sdk'), '编辑 SDK 预设')
    assert.equal(presetPhrase('为这个会话创建', 'sdk'), '为这个会话创建 SDK 预设')
    assert.equal(presetPhrase('新建', 'cli'), '新建续聊预设')
    assert.equal(presetPhrase('没法为这个会话创建', 'cli'), '没法为这个会话创建续聊预设')
    assert.equal(presetPhrase('编辑'), '编辑续聊预设', '没给引擎就是 CLI')
  })

  it('「MCP 转发」的说明随设置层变：设置层开着时一律写「由设置层决定」（垫片不再转发、这个选项不起作用），关着时按所选范围说（#384 Q331 a）', () => {
    // 设置层开着：三个选项（含没选）是同一句话——不起作用，MCP 由设置层决定，要限制就先关设置层；不能再说「只转 / 不转」「别的服务器不给这次运行」
    const onAll = sdkMcpHint('all', true)
    for (const m of ['all', 'workflow', 'off', undefined] as const) assert.equal(sdkMcpHint(m, true), onAll, `设置层开着时 ${String(m)} 的说明应与别的选项一样`)
    assert.match(onAll, /^由设置层决定/)
    assert.match(onAll, /SDK 自己读主机上项目与用户的 mcp\.json/)
    assert.match(onAll, /垫片不再转发/)
    assert.match(onAll, /只会启动一次/)
    assert.match(onAll, /这个选项不起作用/)
    assert.match(onAll, /关掉下面的「加载 Cursor 设置层」/)
    assert.doesNotMatch(onAll, /别的 MCP 服务器不给这次运行|没有任何 MCP|RelayMesh 也不通|启动两次|挡不住/)
    // 设置层关着：垫片转发的就是全部，三个选项照旧生效
    assert.equal(sdkMcpHint('all', false), '主机上 mcp.json 里的 MCP 服务器都转给 SDK。')
    assert.equal(sdkMcpHint('workflow', false), '只转 RelayMesh 自己那一项，别的 MCP 服务器不给这次运行。')
    assert.equal(sdkMcpHint('off', false), '这次运行没有任何 MCP：RelayMesh 也不通，智能体没法向 RelayMesh 汇报；需要汇报就选「只转 RelayMesh」。')
    // 没选（旧预设、草稿）就是 all
    assert.equal(sdkMcpHint(undefined, false), sdkMcpHint('all', false))
  })

  it('CLI 预设的提交内容不带 engine / sdk：切回 CLI 后留着的 SDK 开关不会悄悄生效', () => {
    const base = { ...blankRunDraft(), workflow: 'wf-1' }
    const plain = toRun(base)
    assert.deepEqual(plain, { posture: 'allowlist', source: 'resume', workflow_id: 'wf-1' })
    const leftover = toRun({ ...base, engine: 'cli', sdk: { ...blankSdkDraft(), mode: 'plan', max: true, params: 'a=1', name: 'x' } })
    assert.equal(JSON.stringify(leftover), JSON.stringify(plain))
  })

  it('SDK 预设转草稿再转回去原样回来，只带改过的开关', () => {
    const sdk: LauncherSDK = { mode: 'plan', mcp: 'workflow', settings: false, sub_agents: true, max: true, model_params: ['reasoning_effort=max', 'context=300k'], name: '我的 Agent' }
    const d = draftOf(sdkRunOf(sdk, { bin: SDK_DEFAULT_BIN }))
    assert.equal(d.run?.engine, 'sdk')
    assert.deepEqual(d.run?.sdk, { mode: 'plan', mcp: 'workflow', settings: false, subAgents: true, max: true, params: 'reasoning_effort=max\ncontext=300k', name: '我的 Agent', rssLimit: '', keySource: 'host' })
    assert.deepEqual(toLauncher(d).run, { posture: 'allowlist', source: 'resume', bin: SDK_DEFAULT_BIN, workflow_id: 'wf-1', engine: 'sdk', sdk })
    // 旧预设里一个开关都没写：草稿读成 all（老行为不变），原样存回去也不多带任何键——提交里有 engine、没有 sdk 键。
    const dflt = draftOf(sdkRunOf())
    assert.deepEqual(dflt.run?.sdk, { ...blankSdkDraft(), mcp: 'all' })
    assert.deepEqual(toLauncher(dflt).run, { posture: 'allowlist', source: 'resume', workflow_id: 'wf-1', engine: 'sdk' })
  })

  it('新建 SDK 预设的「MCP 转发」默认「一个都不转」，存档里明写 off；旧预设没写的仍是「全部转发」（#392）', () => {
    // 新建的起点：设置层默认开着、MCP 由它决定，垫片这一层默认一个都不转
    assert.equal(blankSdkDraft().mcp, 'off')
    assert.equal(blankSdkDraft().settings, true)
    // 服务端「没写」仍是 all，所以起点得把 off 明写进提交内容；只改选项为「全部转发」才是省略
    assert.deepEqual(toSdk(blankSdkDraft()), { mcp: 'off' })
    assert.equal(toSdk({ ...blankSdkDraft(), mcp: 'all' }), undefined)
    assert.deepEqual(toSdk({ ...blankSdkDraft(), mcp: 'workflow' }), { mcp: 'workflow' })
    // 引擎选 SDK 的新建草稿：保存出去的预设里就带着 sdk: { mcp: 'off' }
    const created = { ...blankRunDraft(), workflow: 'wf-1' }
    setDraftEngine(created, 'sdk')
    assert.equal(created.sdk?.mcp, 'off')
    assert.deepEqual(toRun(created), { posture: 'allowlist', source: 'resume', workflow_id: 'wf-1', engine: 'sdk', sdk: { mcp: 'off' } })
    // 旧预设（没写 mcp）：读成 all，保存时不多出任何键；写了 off 的读成 off，保存时原样写回
    assert.equal(sdkDraftOf(undefined).mcp, 'all')
    assert.equal(sdkDraftOf({}).mcp, 'all')
    assert.equal(sdkDraftOf({ settings: false }).mcp, 'all')
    assert.deepEqual(toSdk(sdkDraftOf({ settings: false })), { settings: false })
    assert.deepEqual(toSdk(sdkDraftOf({ mcp: 'off' })), { mcp: 'off' })
  })

  it('sdkDraftOf：没写的字段取默认；认不出的枚举值当默认（旧 / 新版 Hub 之间不炸）', () => {
    // 「MCP 转发」没写 = all（旧预设的老行为），不是新建时的起点 off；其余字段的默认与 blankSdkDraft 相同
    const legacy = { ...blankSdkDraft(), mcp: 'all' as const }
    assert.deepEqual(sdkDraftOf(undefined), legacy)
    assert.deepEqual(sdkDraftOf({}), legacy)
    assert.deepEqual(sdkDraftOf({ mode: 'whatever' as never, mcp: 'x' as never }), legacy)
    assert.equal(sdkDraftOf({ settings: true }).settings, true)
    assert.equal(sdkDraftOf({ settings: false }).settings, false)
    assert.equal(sdkDraftOf({ mcp: 'off' }).mcp, 'off')
    assert.equal(sdkDraftOf({ mcp: 'workflow' }).mcp, 'workflow')
    assert.equal(sdkDraftOf({ mode: 'plan' }).mode, 'plan')
  })

  it('toSdk：每个开关只在改过时才带；名称去首尾空白；参数按换行 / 逗号 / 空白拆开', () => {
    // 以「服务端的默认」（MCP 为 all）为底，逐个开关看它单独改变时带不带；新建的起点 off 见上一条
    const base = { ...blankSdkDraft(), mcp: 'all' as const }
    assert.equal(toSdk(undefined), undefined)
    assert.equal(toSdk(base), undefined)
    assert.deepEqual(toSdk({ ...base, mode: 'plan' }), { mode: 'plan' })
    assert.deepEqual(toSdk({ ...base, mcp: 'off' }), { mcp: 'off' })
    assert.deepEqual(toSdk({ ...base, mcp: 'workflow' }), { mcp: 'workflow' })
    assert.deepEqual(toSdk({ ...base, settings: false }), { settings: false })
    assert.deepEqual(toSdk({ ...base, subAgents: true }), { sub_agents: true })
    assert.deepEqual(toSdk({ ...base, max: true }), { max: true })
    assert.deepEqual(toSdk({ ...base, name: '  甲  ' }), { name: '甲' })
    assert.equal(toSdk({ ...base, name: '   ' }), undefined)
    assert.deepEqual(toSdk({ ...base, params: 'a=1, b=2\n c=3\t\td=4 ' }), { model_params: ['a=1', 'b=2', 'c=3', 'd=4'] })
    assert.deepEqual(parseSdkParams(undefined), [])
    assert.deepEqual(parseSdkParams('  \n , '), [])
  })

  it('Cursor API Key 的来源（#384 二期）：默认主机上的 Key，只有明写 hub 才是 hub；host 不进提交内容，旧预设一个字节都不变', () => {
    // 新建与旧预设都是「主机上的 Key」
    assert.equal(blankSdkDraft().keySource, 'host')
    assert.equal(sdkDraftOf(undefined).keySource, 'host')
    assert.equal(sdkDraftOf({}).keySource, 'host')
    assert.equal(sdkDraftOf({ key_source: 'host' }).keySource, 'host')
    assert.equal(sdkDraftOf({ key_source: 'hub' }).keySource, 'hub')
    // 认不出的值（新版 Hub 以后加了别的来源）当默认，不炸、不当成 hub（与服务端 EffectiveKeySource 一致）
    assert.equal(sdkDraftOf({ key_source: 'vault' as never }).keySource, 'host')
    assert.equal(sdkDraftOf({ key_source: 'HUB' as never }).keySource, 'host')
    // 提交：只有 hub 才带；host（默认）省略——所以没动过它的预设，提交内容与以前完全一样
    const base = { ...blankSdkDraft(), mcp: 'all' as const }
    assert.equal(toSdk({ ...base, keySource: 'host' }), undefined)
    assert.deepEqual(toSdk({ ...base, keySource: 'hub' }), { key_source: 'hub' })
    assert.deepEqual(toSdk({ ...base, name: '甲', keySource: 'hub' }), { name: '甲', key_source: 'hub' })
    // 来回读写不丢：hub 读出来再存回去仍是 hub；其余原样不带
    assert.deepEqual(toSdk(sdkDraftOf({ key_source: 'hub', mcp: 'off' })), { mcp: 'off', key_source: 'hub' })
    assert.deepEqual(toSdk(sdkDraftOf({ mcp: 'off' })), { mcp: 'off' })
    // CLI 预设永远不带 SDK 的东西（草稿里留着 hub 也不提交）
    const leftover = toRun({ ...blankRunDraft(), engine: 'cli', sdk: { ...blankSdkDraft(), keySource: 'hub' } })
    assert.equal('engine' in leftover, false)
    assert.equal('sdk' in leftover, false)
  })

  it('sdkKeySourceHint：hub 的说明带上取舍（不写成「限定本机」）、并说清条件不满足会被拒绝而不是悄悄改用别的 Key；host 的说明不提票据', () => {
    const hub = sdkKeySourceHint('hub')
    assert.match(hub, /一次性票据/)
    assert.match(hub, /环境与设置/)
    assert.match(hub, /被拒绝/)
    assert.match(hub, /不会悄悄改用别的 Key/)
    assert.match(hub, /进程列表/, '取舍：同机其他用户在票据存活的窗口里能看到')
    assert.doesNotMatch(hub, /限定本机|只限本机|仅限本机/)
    const host = sdkKeySourceHint('host')
    assert.match(host, /主机上的 Key 文件/)
    assert.doesNotMatch(host, /票据/)
    assert.equal(sdkKeySourceHint(undefined), host, '没选 = 默认来源')
  })

  it('桥内存上限（#400）：留空 = 默认不带；与默认相同的不带；0 = 不限要明写；其余原样带', () => {
    const base = { ...blankSdkDraft(), mcp: 'all' as const }
    assert.equal(blankSdkDraft().rssLimit, '')
    assert.equal(SDK_RSS_DEFAULT_MB, 4096, '与服务端 DefaultSDKRSSLimitMB 一致')
    // 下限与上限也钉死成字面量：只拿常量自己去测边界，常量被改了（比如下限 256 → 128）测试会跟着一起变、什么也拦不住
    assert.equal(SDK_RSS_MIN_MB, 256, '与服务端 MinSDKRSSLimitMB 一致')
    assert.equal(SDK_RSS_MAX_MB, 1 << 20, '与服务端 MaxSDKRSSLimitMB（1 << 20）一致')
    assert.equal(toSdk({ ...base, rssLimit: '' }), undefined)
    assert.equal(toSdk({ ...base, rssLimit: '   ' }), undefined)
    assert.equal(toSdk({ ...base, rssLimit: String(SDK_RSS_DEFAULT_MB) }), undefined, '与默认相同的不带（服务端存盘时也会抹掉）')
    assert.deepEqual(toSdk({ ...base, rssLimit: '0' }), { rss_limit_mb: 0 })
    assert.deepEqual(toSdk({ ...base, rssLimit: '00' }), { rss_limit_mb: 0 })
    assert.deepEqual(toSdk({ ...base, rssLimit: '8192' }), { rss_limit_mb: 8192 })
    assert.deepEqual(toSdk({ ...base, rssLimit: ' 2048 ' }), { rss_limit_mb: 2048 })
    assert.deepEqual(toSdk({ ...base, rssLimit: '8192', max: true }), { max: true, rss_limit_mb: 8192 })
    // 写得不合法的草稿不会被带出去（校验会先拦下，这里只确认不会拼出 NaN）
    for (const bad of ['-5', '1.5', '4 GB', '4g', 'abc', '1e3', '१२३', '12345678901']) {
      assert.equal(toSdk({ ...base, rssLimit: bad }), undefined, bad)
    }
  })

  it('parseSdkRssLimit：留空 = null；非负整数 = 数；别的都是 NaN（交给校验报错）', () => {
    assert.equal(parseSdkRssLimit(undefined), null)
    assert.equal(parseSdkRssLimit(''), null)
    assert.equal(parseSdkRssLimit('  \t'), null)
    assert.equal(parseSdkRssLimit('0'), 0)
    assert.equal(parseSdkRssLimit(' 4096 '), 4096)
    assert.equal(parseSdkRssLimit('1048576'), 1048576)
    for (const bad of ['-1', '+1', '1.0', '1,024', '1 024', '0x10', '4GB', 'NaN', 'Infinity', '9999999999']) {
      assert.ok(Number.isNaN(parseSdkRssLimit(bad)), `${bad} 应是 NaN`)
    }
  })

  it('桥内存上限：旧预设没有这个字段读成空（= 默认）；存了的原样读回，再提交也一样', () => {
    assert.equal(sdkDraftOf(undefined).rssLimit, '')
    assert.equal(sdkDraftOf({}).rssLimit, '')
    assert.equal(sdkDraftOf({ rss_limit_mb: 0 }).rssLimit, '0', '0 = 不限不能被当成没设')
    assert.equal(sdkDraftOf({ rss_limit_mb: 16384 }).rssLimit, '16384')
    const sdk: LauncherSDK = { mode: 'plan', rss_limit_mb: 0 }
    const d = draftOf(sdkRunOf(sdk))
    assert.equal(d.run?.sdk?.rssLimit, '0')
    assert.deepEqual(toLauncher(d).run?.sdk, sdk)
    // 新版 Hub 以后把默认调了也不炸：存档里明写着与前端常量相同的值，再提交时抹掉
    assert.equal(toSdk(sdkDraftOf({ mcp: 'all', rss_limit_mb: SDK_RSS_DEFAULT_MB })), undefined)
  })

  it('桥内存上限：合法值没有错误；不合法的落在 sdkRss，并说清范围', () => {
    for (const ok of ['', '0', String(SDK_RSS_DEFAULT_MB), String(SDK_RSS_MIN_MB), String(SDK_RSS_MAX_MB), ' 8192 ', '256', '1048576']) {
      assert.deepEqual(check(withSdk({ rssLimit: ok })), {}, `${JSON.stringify(ok)} 应合法`)
    }
    // '255' / '1048577' 是写死的字面量边界（与服务端 256 / 1<<20 对齐），不随常量一起漂
    for (const bad of ['-1', '1', String(SDK_RSS_MIN_MB - 1), String(SDK_RSS_MAX_MB + 1), '255', '1048577', '1.5', '4 GB', 'abc', '99999999999']) {
      const e = check(withSdk({ rssLimit: bad }))
      assert.match(e.sdkRss ?? '', /桥内存上限请填整数 MB/, `${bad} 应被拒绝`)
      assert.match(e.sdkRss ?? '', new RegExp(`0 = 不限.*${SDK_RSS_MIN_MB} 到 ${SDK_RSS_MAX_MB}.*留空 = ${SDK_RSS_DEFAULT_MB}`), `${bad}：错误里要写清范围与默认`)
      assert.deepEqual(Object.keys(e), ['sdkRss'], `${bad}：只有 sdkRss 出错`)
    }
    // 切回 CLI 后留着的写错的上限不挡保存（提交时它根本不带）
    const cli = withSdk({ rssLimit: 'abc' })
    cli.run = { ...blankRunDraft(), ...cli.run, engine: 'cli', workflow: 'wf-1' }
    assert.deepEqual(check(cli), {})
  })

  it('合法的 SDK 草稿没有错误；CLI 引擎的草稿不检查 SDK 开关', () => {
    assert.deepEqual(check(draftOf(sdkRunOf())), {})
    assert.deepEqual(check(withSdk({ params: 'reasoning_effort=max\ncontext=300k', name: 'RelayMesh wf-1' })), {})
    assert.deepEqual(check(withSdk({ params: 'a.b_c:d=x/y+z-1' })), {})
    assert.deepEqual(check(withSdk({ name: '长'.repeat(SDK_NAME_MAX) })), {})
    // 8 个恰好是上限
    assert.deepEqual(check(withSdk({ params: Array.from({ length: SDK_PARAMS_MAX }, (_, i) => `p${i}=1`).join('\n') })), {})
    // 切回 CLI 后留着的 SDK 草稿即使写得不合法，也不挡保存（提交时它根本不带）。
    const cli = withSdk({ params: 'not valid', name: 'a'.repeat(200) })
    cli.run = { ...blankRunDraft(), ...cli.run, engine: 'cli', workflow: 'wf-1' }
    assert.deepEqual(check(cli), {})
  })

  it('模型参数：写法不对的都被拦下，错误落在 sdkParams，并指出是哪一个', () => {
    for (const bad of ['effort', 'effort=', '=high', '-x=1', 'a=-1', 'a=b;c', "a='x'", 'a=`id`', 'a="x"', 'a=$HOME', 'a=' + 'x'.repeat(65), 'x'.repeat(65) + '=1', 'a/b=1', 'a+b=1']) {
      const e = check(withSdk({ params: `ok=1\n${bad}` }))
      assert.match(e.sdkParams ?? '', /不合法/, `${bad} 应被拒绝`)
      assert.ok((e.sdkParams ?? '').includes(bad), `${bad}：错误里要写明是哪一个`)
      assert.deepEqual(Object.keys(e), ['sdkParams'], `${bad}：只有 sdkParams 出错`)
    }
    // 有空格的写法会被拆成两项，第二项没有等号
    assert.match(check(withSdk({ params: 'a=b c' })).sdkParams ?? '', /「c」不合法/)
    assert.match(check(withSdk({ params: 'Effort=high\neffort=low' })).sdkParams ?? '', /写了不止一次/)
    assert.match(check(withSdk({ params: Array.from({ length: SDK_PARAMS_MAX + 1 }, (_, i) => `p${i}=1`).join('\n') })).sdkParams ?? '', new RegExp(`最多 ${SDK_PARAMS_MAX} 个`))
  })

  it('智能体名：最长 80 个字、不能有控制字符；错误落在 sdkName', () => {
    assert.match(check(withSdk({ name: '长'.repeat(SDK_NAME_MAX + 1) })).sdkName ?? '', /最长 80 个字，现在是 81 个字/)
    assert.match(check(withSdk({ name: 'a\nb' })).sdkName ?? '', /控制字符/)
    assert.match(check(withSdk({ name: 'a\u0000b' })).sdkName ?? '', /控制字符/)
    assert.deepEqual(check(withSdk({ name: "it's $HOME \"x\"" })), {}, '引号与美元符在命令层是单引号包住的，不需要拦')
    assert.deepEqual(check(withSdk({ name: '   ' })), {}, '只有空白等于没填')
  })

  it('换引擎：SDK 与 CLI 的会话互不通用，固定的对话编号换引擎时清掉；SDK 开关的草稿保留', () => {
    const r: RunDraft = { ...blankRunDraft(), workflow: 'wf-1', conversation: 'chat-9' }
    assert.deepEqual(setDraftEngine(r, 'cli'), { cleared: false }, '引擎没变什么都不做')
    assert.equal(r.conversation, 'chat-9')
    assert.equal('engine' in r, false)
    assert.deepEqual(setDraftEngine(r, 'sdk'), { cleared: true })
    assert.equal(r.engine, 'sdk')
    assert.equal(r.conversation, '')
    assert.deepEqual(r.sdk, blankSdkDraft())
    r.sdk = { ...blankSdkDraft(), mode: 'plan' }
    r.conversation = 'agent-1'
    assert.deepEqual(setDraftEngine(r, 'cli'), { cleared: true })
    assert.equal(r.engine, 'cli')
    assert.equal(r.conversation, '')
    assert.equal(r.sdk.mode, 'plan', '切回 CLI 时 SDK 开关留着，再切回来不丢')
    assert.deepEqual(setDraftEngine(r, 'sdk'), { cleared: false }, '没有固定对话就没有什么可清')
    assert.equal(r.sdk.mode, 'plan')
    // 只有空白的对话编号不算「固定了」
    r.conversation = '   '
    assert.deepEqual(setDraftEngine(r, 'cli'), { cleared: false })
  })

  it('垫片的默认位置能通过可执行文件校验（表单拿它当占位提示）', () => {
    assert.equal(SDK_DEFAULT_BIN, '~/.local/bin/relaymesh-sdk-agent')
    assert.equal(validHeadlessBin(SDK_DEFAULT_BIN), true)
  })
})

describe('CLI 预设的「记录资源占用」草稿、提交与入口（#407）', () => {
  const cliRun = (over: Partial<NonNullable<TerminalLauncher['run']>> = {}): TerminalLauncher => ({
    id: 'r-1', name: 'CLI 续聊', host: HOST, dir: '/srv/app', kind: 'headless',
    run: { posture: 'allowlist', workflow_id: 'wf-1', ...over },
  })

  it('默认关：空白草稿没有 resourceStats 这个键，没勾的预设提交内容与以前一个字节不差', () => {
    assert.equal('resourceStats' in blankRunDraft(), false)
    const plain = toRun({ ...blankRunDraft(), workflow: 'wf-1' })
    assert.deepEqual(plain, { posture: 'allowlist', source: 'resume', workflow_id: 'wf-1' })
    assert.equal('resource_stats' in plain, false)
    assert.equal('resource_stats' in toRun({ ...blankRunDraft(), workflow: 'wf-1', resourceStats: false }), false, '显式勾掉也不带')
    assert.equal('resourceStats' in (draftOf(cliRun()).run ?? {}), false, '没开的预设转草稿也不多出这个键')
    assert.equal('resourceStats' in (draftOf(cliRun({ resource_stats: false })).run ?? {}), false)
  })

  it('勾上才提交 resource_stats；预设转草稿再转回去原样回来', () => {
    assert.equal(toRun({ ...blankRunDraft(), workflow: 'wf-1', resourceStats: true }).resource_stats, true)
    const d = draftOf(cliRun({ resource_stats: true }))
    assert.equal(d.run?.resourceStats, true)
    assert.equal(draftEngine(d.run ?? {}), 'cli')
    const back = toLauncher(d)
    assert.equal(back.run?.resource_stats, true)
    assert.deepEqual(draftOf(back).run, d.run)
    // 旧存档（没有这个字段）与别的字段互不影响
    assert.equal(toLauncher(draftOf(cliRun())).run?.resource_stats, undefined)
    const full = toLauncher(draftOf(cliRun({ resource_stats: true, auto_resume: true, max_run_minutes: 90, model: 'm-1' })))
    assert.deepEqual([full.run?.resource_stats, full.run?.auto_resume, full.run?.max_run_minutes, full.run?.model], [true, true, 90, 'm-1'])
  })

  it('SDK 引擎没有这个开关：藏起来的值不会悄悄提交，草稿也不会从 SDK 预设里读出它；切回 CLI 时不丢', () => {
    const base = { ...blankRunDraft(), workflow: 'wf-1' }
    const sdkRun = toRun({ ...base, engine: 'sdk', sdk: blankSdkDraft(), resourceStats: true })
    assert.equal(sdkRun.engine, 'sdk')
    assert.equal('resource_stats' in sdkRun, false)
    const sdkDraft = draftOf(cliRun({ engine: 'sdk', resource_stats: true }))
    assert.equal('resourceStats' in (sdkDraft.run ?? {}), false)
    // 勾上 → 切 SDK → 再切回 CLI：开关还在（所见即所存）
    const r: RunDraft = { ...base, resourceStats: true }
    setDraftEngine(r, 'sdk')
    assert.equal('resource_stats' in toRun(r), false)
    setDraftEngine(r, 'cli')
    assert.equal(toRun(r).resource_stats, true)
  })

  it('入口判断：SDK 预设一直有曲线，CLI 预设要勾了「记录资源占用」；SDK 预设带着这个字段也不算「开了采样」', () => {
    assert.equal(isStatsPreset(cliRun()), false)
    assert.equal(isStatsPreset(cliRun({ resource_stats: false })), false)
    assert.equal(isStatsPreset(cliRun({ resource_stats: true })), true)
    assert.equal(isStatsPreset(cliRun({ engine: 'cli', resource_stats: true })), true)
    assert.equal(isStatsPreset(cliRun({ engine: 'sdk', resource_stats: true })), false)
    assert.equal(isStatsPreset({}), false)

    assert.equal(presetHasCurve(cliRun()), false)
    assert.equal(presetHasCurve(cliRun({ resource_stats: true })), true)
    assert.equal(presetHasCurve(cliRun({ engine: 'sdk' })), true)
    assert.equal(presetHasCurve(cliRun({ engine: 'sdk', resource_stats: true })), true)
    assert.equal(presetHasCurve({}), false)
  })

  it('开关不影响别的校验：规则照旧（工作流编号 / 对话编号二选一）', () => {
    const d = draftOf(cliRun({ resource_stats: true, workflow_id: undefined }))
    assert.match(validateDraft(d, { limits, others: [] }).workflow ?? '', /请填工作流编号/)
    assert.equal(validateDraft(draftOf(cliRun({ resource_stats: true })), { limits, others: [] }).workflow, undefined)
  })
})

describe('CLI 预设的「额外参数」草稿、提交与校验（#435）', () => {
  const cliRun = (over: Partial<NonNullable<TerminalLauncher['run']>> = {}): TerminalLauncher => ({
    id: 'x-1', name: 'CLI 续聊', host: HOST, dir: '/srv/app', kind: 'headless',
    run: { posture: 'allowlist', workflow_id: 'wf-1', ...over },
  })
  const lim = { ...LAUNCHER_DEFAULT_LIMITS, runSupported: true, runExtraArgs: 1000 }
  const check = (d: ReturnType<typeof draftOf>, l = lim) => validateDraft(d, { limits: l, others: [] })
  const withExtra = (extraArgs: string | undefined, over: Partial<RunDraft> = {}) => {
    const d = draftOf(cliRun())
    d.run = { ...blankRunDraft(), ...d.run, ...(extraArgs === undefined ? {} : { extraArgs }), ...over }
    return d
  }

  it('没写额外参数的预设一个字节都不变：空白草稿没有 extraArgs 键，提交里没有 extra_args，存档转草稿也不多出键', () => {
    assert.equal('extraArgs' in blankRunDraft(), false)
    assert.equal('extraArgs' in headlessDraft(HOST).run, false)
    const plain = toRun({ ...blankRunDraft(), workflow: 'wf-1' })
    assert.deepEqual(plain, { posture: 'allowlist', source: 'resume', workflow_id: 'wf-1' })
    assert.equal('extra_args' in plain, false)
    for (const blank of ['', '   ', '\t']) assert.equal('extra_args' in toRun({ ...blankRunDraft(), workflow: 'wf-1', extraArgs: blank }), false, `只有空白（${JSON.stringify(blank)}）不带`)
    assert.equal('extraArgs' in (draftOf(cliRun()).run ?? {}), false)
    assert.equal('extraArgs' in (draftOf(cliRun({ extra_args: '' })).run ?? {}), false)
    assert.equal('extraArgs' in (draftOf(cliRun({ extra_args: '  ' })).run ?? {}), false)
    // 别的预设选项都在时，提交内容也只是少了这一个键
    const rich = toLauncher(draftOf(cliRun({ resource_stats: true, auto_resume: true, max_run_minutes: 90, model: 'm-1', bin: 'GROK_TITLE_REFRESH=0 grok' })))
    assert.equal('extra_args' in (rich.run ?? {}), false)
  })

  it('写了才提交（去掉首尾空白，里面的引号与空格原样保留）；预设转草稿再转回去原样回来', () => {
    assert.equal(toRun({ ...blankRunDraft(), workflow: 'wf-1', extraArgs: '  --no-wait-for-background  ' }).extra_args, '--no-wait-for-background')
    const line = `--a 'x y'  --b="1 2"`
    assert.equal(toRun({ ...blankRunDraft(), workflow: 'wf-1', extraArgs: line }).extra_args, line, '拆参数是服务端的事：前端不改写里面的引号与空格')
    const d = draftOf(cliRun({ extra_args: '--no-wait-for-background' }))
    assert.equal(d.run?.extraArgs, '--no-wait-for-background')
    const back = toLauncher(d)
    assert.equal(back.run?.extra_args, '--no-wait-for-background')
    assert.deepEqual(draftOf(back).run, d.run)
    // 和别的字段互不影响
    const full = toLauncher(draftOf(cliRun({ extra_args: '--x', resource_stats: true, auto_resume: true, max_run_minutes: 90, model: 'm-1', bin: 'grok' })))
    assert.deepEqual(
      [full.run?.extra_args, full.run?.resource_stats, full.run?.auto_resume, full.run?.max_run_minutes, full.run?.model, full.run?.bin],
      ['--x', true, true, 90, 'm-1', 'grok'],
    )
  })

  it('校验：写对了没有问题；空白不报错；长度按字符算、上限跟服务端给的；制表符算空白，换行与别的控制字符不行', () => {
    assert.equal(check(withExtra(undefined)).extraArgs, undefined)
    assert.equal(check(withExtra('   ')).extraArgs, undefined)
    assert.equal(check(withExtra('--no-wait-for-background')).extraArgs, undefined)
    assert.equal(check(withExtra('--a\t--b')).extraArgs, undefined, '制表符与空格一样是分隔符')
    // 长度：服务端下发的上限；按字符数，不是字节
    const exactly = `--x ${'中'.repeat(996)}`
    assert.equal(charCount(exactly), 1000)
    assert.equal(check(withExtra(exactly)).extraArgs, undefined)
    assert.equal(check(withExtra(`${exactly}中`)).extraArgs, '额外参数：最长 1000 个字，现在是 1001 个字')
    assert.match(check(withExtra('--abcdef'), { ...lim, runExtraArgs: 5 }).extraArgs ?? '', /最长 5 个字，现在是 8 个字/)
    // 旧版 Hub（上限 0）：表单不显示这一栏，也就不查长度
    assert.equal(check(withExtra('x'.repeat(2000)), { ...lim, runExtraArgs: 0 }).extraArgs, undefined)
    // 控制字符
    for (const bad of ['--a\n--b', '--a\r--b', '--a\u0000', '--a\u001b[0m', '--a\u007f', '--a\u0085']) {
      assert.equal(check(withExtra(bad)).extraArgs, EXTRA_ARGS_CONTROL_MSG, JSON.stringify(bad))
    }
  })

  it('不在前端抄解析器：Hub 自己管的参数、引号没配对、第一个参数不是选项……都不在这里判（由服务端的命令预览与保存校验说明）', () => {
    for (const line of ['--model x', '-p', '--resume abc', '--workspace /tmp', "--a 'unclosed", 'plain', '--', '--output-format json']) {
      assert.equal(check(withExtra(line)).extraArgs, undefined, line)
    }
  })

  it('Cursor SDK 引擎不能用额外参数：写了内容就报错并保留（不悄悄丢掉），清空或切回 CLI 之后没有问题；空着时没有错误', () => {
    const d = withExtra('--no-wait-for-background', { engine: 'sdk', sdk: blankSdkDraft() })
    assert.equal(check(d).extraArgs, SDK_EXTRA_ARGS_MSG)
    assert.match(SDK_EXTRA_ARGS_MSG, /只用于 Cursor CLI 引擎/)
    // 提交内容里仍然带着它（所见即所存）：漏过校验时由服务端明确拒绝，而不是在这里悄悄丢掉
    assert.equal(toRun(d.run ?? blankRunDraft()).extra_args, '--no-wait-for-background')
    // SDK 预设草稿里读得出来（比如 API 或脚本写进去的），让人看见并清掉
    const fromApi = draftOf(cliRun({ engine: 'sdk', extra_args: '--x' }))
    assert.equal(fromApi.run?.extraArgs, '--x')
    assert.equal(check(fromApi).extraArgs, SDK_EXTRA_ARGS_MSG)
    // 清空 / 切回 CLI
    d.run = { ...blankRunDraft(), ...d.run, extraArgs: '' }
    assert.equal(check(d).extraArgs, undefined)
    const r: RunDraft = { ...blankRunDraft(), workflow: 'wf-1', extraArgs: '--x' }
    setDraftEngine(r, 'sdk')
    assert.equal(r.extraArgs, '--x', '换引擎不清空额外参数，由人决定')
    assert.equal(validateRunOptions(r, lim).extraArgs, SDK_EXTRA_ARGS_MSG)
    setDraftEngine(r, 'cli')
    assert.equal(validateRunOptions(r, lim).extraArgs, undefined)
    assert.equal(toRun(r).extra_args, '--x')
    // 没写额外参数的 SDK 预设没有这个错误
    assert.equal(check(draftOf(cliRun({ engine: 'sdk' }))).extraArgs, undefined)
  })

  it('Windows 主机的说明与服务端一致（表单选了 Windows 主机时在保存前就提示）', () => {
    assert.equal(WIN_EXTRA_ARGS_MSG, 'Windows 主机暂不支持额外参数：请去掉预设里的额外参数')
  })

  it('额外参数不影响别的校验：规则照旧（工作流编号 / 对话编号二选一）', () => {
    const d = draftOf(cliRun({ extra_args: '--x', workflow_id: undefined }))
    assert.match(check(d).workflow ?? '', /请填工作流编号/)
    assert.equal(check(draftOf(cliRun({ extra_args: '--x' }))).workflow, undefined)
  })
})
