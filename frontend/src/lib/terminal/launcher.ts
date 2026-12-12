import type { HeadlessPosture, HostView, LauncherAfterNew, LauncherEngine, LauncherRun, LauncherSDK, LauncherSource, SdkKeySource, SdkMcp, SdkMode, TerminalLauncher, TerminalPrefsLimits } from '../../api/terminal'
import { hostTitle, runLimitText } from './format'
import { canHumanTerminal } from './hosts'
import { HUB_KEY_RISK } from './sdkBridge'

// 终端启动器（会话页头「运行」面板里的「续聊预设」页，#383 之前是顶栏的「终端」按钮）：一份预设 = 在哪台主机、哪个目录、接着哪个对话运行一次（「非交互续聊」，#126）。
// 这里是不碰界面的那一部分：预设草稿的校验（与服务端 internal/store/terminal_launchers.go 一致）、主机是否可用、目录的写法提醒。
// 旧版的交互式「开终端」预设已经下线（#245）：自动输入命令、认出运行中的会话、会话守护的那些代码都不在了。

// ---------- 取值范围 ----------

export interface LauncherLimits {
  /** 预设数量的安全阀（#399）：不是额度——界面平时不显示它，只在真的顶到时给一句话（见 launcherValveText）。 */
  max: number
  /** 以下两项按字符数。 */
  name: number
  dir: number
  /** Hub 认不认识「非交互续聊」预设（#126）：旧版 Hub 没有，界面就不提供这种预设。 */
  runSupported: boolean
  /** 「非交互续聊」的提示词 / 模型名 / 可执行文件的最大长度（按字符数）。 */
  runPrompt: number
  runModel: number
  runBin: number
  /** 提示词留空时服务端用的默认正文（%workflow 原样保留），表单里展示出来方便照着改。 */
  runPromptDefault: string
  /** 「新开对话」运行没写提示词时服务端用的默认正文（%workflow 原样保留）；空 = 这台 Hub 不认识「新开对话」（旧版，#176），表单不提供这个选项、会话页也没有「启用 Agent」。 */
  runNewPromptDefault: string
  /** 预设「最长运行时间」的上限，也是没填时的默认值（分钟，#141）；0 = 这台 Hub 不认识这个选项（旧版），表单不显示它。 */
  runMaxMinutes: number
  /** 预设「额外参数」整行的最大长度（按字符数，#435）；0 = 这台 Hub 不认识这个选项（旧版会悄悄丢掉它），表单不显示它。 */
  runExtraArgs: number
}

/** 旧版 Hub 不返回 limits 时用这一组；与服务端的默认上限一致（预设数量的安全阀 500，store.MaxTerminalLaunchers）。 */
export const LAUNCHER_DEFAULT_LIMITS: LauncherLimits = {
  max: 500, name: 40, dir: 512,
  runSupported: false, runPrompt: 1500, runModel: 64, runBin: 256, runPromptDefault: '', runNewPromptDefault: '', runMaxMinutes: 0, runExtraArgs: 0,
}

/** 工作流编号的最大长度：与服务端 store.MaxGuardWorkflowRunes 一致。 */
export const RUN_WORKFLOW_MAX = 128
/** 对话编号：与服务端 agentConvRe（^[A-Za-z0-9_-]{1,64}$）一致。 */
const CONVERSATION_RE = /^[A-Za-z0-9_-]{1,64}$/
/** 可执行文件：命令名或路径，没有空白、引号、分号、变量展开。 */
const BIN_RE = /^[A-Za-z0-9_./~+-]+$/
/** 模型名（--model 的值）。 */
const MODEL_RE = /^[A-Za-z0-9][A-Za-z0-9._:/+-]*$/
/** 会改变后面命令含义的 shell 内建 / 前缀命令：不能当作「可执行文件」（与服务端 headlessPrefixCmds 一致）。 */
const PREFIX_CMDS = new Set([
  'cd', 'env', 'export', 'exec', 'source', '.', 'eval', 'set', 'sudo', 'doas', 'nohup', 'time', 'command', 'builtin', 'nice',
  'setsid', 'timeout', 'xargs', 'sh', 'bash', 'zsh', 'fish',
])

// ---------- Windows 主机上的路径与可执行文件（#178）：规则与服务端 store/headless_paths.go 一致 ----------
//
// Windows 上的命令走 PowerShell，而 agent 往往是 agent.cmd 这样的批处理垫片：PowerShell 把参数交给 cmd.exe 时，
// 双引号、% ^ & | < > ! 会被当成 cmd 自己的语法，所以目录与可执行文件的路径里一律不许出现它们（提示词里的由服务端换成全角）。

const WIN_DRIVE_RE = /^[A-Za-z]:[\\/]/
const WIN_UNC_RE = /^\\\\[^\\/]+[\\/]+[^\\/]+/
/** Windows 上「命令名」写法的可执行文件（agent、agent.cmd）：没有路径分隔符、空白与 ~，不以点开头。 */
const WIN_BARE_BIN_RE = /^[A-Za-z0-9_+-][A-Za-z0-9_.+-]*$/
const WIN_PATH_BAD = '"%^&|<>!*?'
const WIN_SHELL_NAMES = new Set(['cmd', 'powershell', 'pwsh', 'wsl', 'bash', 'sh', 'zsh', 'fish'])
const WIN_ONLY_SHELL_NAMES = new Set(['cmd', 'powershell', 'pwsh', 'wsl'])

/** 是不是 Windows 的绝对路径：盘符（C:\work、C:/work）或 UNC（\\服务器\共享\…）。 */
export const isWindowsAbsPath = (p: string) => WIN_DRIVE_RE.test(p) || WIN_UNC_RE.test(p)

/** Windows 路径里不该出现的字符；没问题返回空串，有就返回可直接接在「目录」「可执行文件」后面的一句话。 */
export function windowsPathProblem(p: string): string {
  for (let i = 0; i < p.length; i++) {
    const ch = p[i]
    if (CONTROL_RE.test(ch)) return '里不能有换行或控制字符'
    if (WIN_PATH_BAD.includes(ch)) return `里不能有「${ch}」：这些字符（${[...WIN_PATH_BAD].join(' ')}）会被 cmd.exe 当成命令语法，或者路径里本来就不允许`
    if (ch === ':' && i !== 1) return '里的冒号只能出现在盘符后面（如 C:\\work）'
  }
  return ''
}

const binBase = (bin: string) => (bin.split(/[\\/]/).pop() ?? '').toLowerCase().replace(/\.exe$/, '')

/** 这个可执行文件能不能用在 Windows 主机上：命令名（agent、agent.cmd），或盘符 / UNC 绝对路径；不能是 shell，路径里没有 cmd 语法字符。 */
export function validWindowsBin(bin: string): boolean {
  if (!bin || bin !== bin.trim() || WIN_SHELL_NAMES.has(binBase(bin))) return false
  if (isWindowsAbsPath(bin)) return windowsPathProblem(bin) === '' && !/[\\/]$/.test(bin)
  return WIN_BARE_BIN_RE.test(bin) && !PREFIX_CMDS.has(bin)
}

// ---------- 可执行文件前缀里的环境变量（#432）：`GROK_TITLE_REFRESH=0 agent`；规则与服务端 store/headless_env.go 一致 ----------
//
// 仍是「可执行文件」这一栏，不是新字段：前缀只对 Linux / macOS 主机的 Cursor CLI 引擎有意义，Windows 主机与 Cursor SDK 引擎明确拒绝。
// 变量名与值都是很窄的字符集（没有空白、引号、$、反引号、分号），服务端拼命令时把每个值放进单引号，所以这里也不做任何 shell 解析。

/** 一栏最多几个「变量=值」、变量名与变量值最长多少字（按字符数）：与服务端 store.MaxHeadlessEnvVars / MaxHeadlessEnvNameRunes / MaxHeadlessEnvValueRunes 一致。 */
export const HEADLESS_ENV_MAX_VARS = 8
export const HEADLESS_ENV_NAME_MAX = 64
export const HEADLESS_ENV_VALUE_MAX = 128
/** 变量名：字母、数字、下划线，不以数字开头（大小写都行）。 */
const ENV_NAME_RE = /^[A-Za-z_][A-Za-z0-9_]*$/
/** 变量值：不含空白、引号、$、反引号、分号、~ 等；可以为空（`FOO=` 表示设成空串）。 */
const ENV_VALUE_RE = /^[A-Za-z0-9_.,:/@%+=-]*$/
/** 不能在预设里改的变量名（大写后比较；与服务端 headlessEnvDeniedExact / headlessEnvDeniedPrefix 一致）。 */
const ENV_DENIED_EXACT = new Set(['PATH', 'ENV', 'IFS', 'SHELLOPTS', 'BASHOPTS', 'PS4', 'PROMPT_COMMAND', 'NODE_OPTIONS'])
const ENV_DENIED_PREFIX = ['LD_', 'DYLD_', 'BASH_']

export interface HeadlessEnvVar {
  name: string
  value: string
}

/** 拆开「可执行文件」一栏的结果：error 为空串表示没问题；没有前缀时 env 为空、exe 就是整个字符串。 */
export interface HeadlessBinParts {
  env: HeadlessEnvVar[]
  exe: string
  error: string
}

const trimLeftWs = (s: string) => s.replace(/^[ \t]+/, '')

/** 取出 s 开头的一个词（以空格或制表符为界），返回这个词和它后面的部分（已去掉词后的空白）。 */
function binWord(s: string): [string, string] {
  const i = s.search(/[ \t]/)
  if (i < 0) return [s, '']
  return [s.slice(0, i), trimLeftWs(s.slice(i))]
}

/** 变量名不能写进预设时的一句原因（可直接接在「变量 X」后面），能写返回空串。 */
function envDenied(name: string): string {
  const up = name.toUpperCase()
  if (up.startsWith('RELAYMESH_')) return '是 Hub 自己的通道与令牌用的变量，预设里不能改'
  if (ENV_DENIED_EXACT.has(up)) return '会改变命令查找或 shell / 运行时的行为，预设里不能改'
  if (ENV_DENIED_PREFIX.some((p) => up.startsWith(p))) return '会改变程序的加载方式或 shell 的行为，预设里不能改'
  return ''
}

/** 可执行文件是不是以「变量=值」开头（只看第一个词的写法，不校验内容）。 */
export function headlessBinHasEnvPrefix(bin: string): boolean {
  const [word] = binWord(trimLeftWs(bin))
  const eq = word.indexOf('=')
  return eq >= 0 && ENV_NAME_RE.test(word.slice(0, eq))
}

/**
 * 把「可执行文件」一栏拆成环境变量前缀与可执行文件本身：`[变量=值 …] <命令或路径>`，词之间用空格或制表符隔开。
 * 第一个词不是「变量=值」的写法时原样返回（env 为空，exe 是整个字符串，包括 Windows 路径里的空格）。
 * 前缀里的变量名、值、个数与名单出错时 error 是一句面向用户的话（与服务端 SplitHeadlessBin 的文案一致）；
 * exe 只是「前缀之后剩下的部分」，它本身合不合法由调用方按原来的规则校验。
 */
export function splitHeadlessBin(bin: string): HeadlessBinParts {
  const fail = (error: string): HeadlessBinParts => ({ env: [], exe: '', error })
  const env: HeadlessEnvVar[] = []
  const seen = new Set<string>()
  let rest = trimLeftWs(bin)
  for (;;) {
    const [word, after] = binWord(rest)
    const eq = word.indexOf('=')
    const name = eq < 0 ? '' : word.slice(0, eq)
    if (eq < 0 || !ENV_NAME_RE.test(name)) break
    const value = word.slice(eq + 1)
    if (env.length >= HEADLESS_ENV_MAX_VARS) return fail(`环境变量最多 ${HEADLESS_ENV_MAX_VARS} 个`)
    if (charCount(name) > HEADLESS_ENV_NAME_MAX) return fail(`变量名 ${name.slice(0, 8)}… 最长 ${HEADLESS_ENV_NAME_MAX} 个字`)
    const denied = envDenied(name)
    if (denied) return fail(`变量 ${name} ${denied}`)
    if (seen.has(name)) return fail(`变量 ${name} 写了不止一次`)
    if (charCount(value) > HEADLESS_ENV_VALUE_MAX) return fail(`变量 ${name} 的值最长 ${HEADLESS_ENV_VALUE_MAX} 个字`)
    if (!ENV_VALUE_RE.test(value)) return fail(`变量 ${name} 的值只能含字母、数字和 _ . , : / @ % + = -（不能有空格、引号、$、反引号、分号、~ 等）`)
    seen.add(name)
    env.push({ name, value })
    rest = after
  }
  if (env.length === 0) return { env: [], exe: bin, error: '' }
  const exe = rest.replace(/[ \t]+$/, '')
  if (!exe) return fail(`环境变量后面要写命令或路径，例如 ${env[0].name}=${env[0].value} agent`)
  return { env, exe, error: '' }
}

/** 可执行文件的写法是否合法，不分主机系统（预设保存时用）：POSIX 的命令名或路径（一直以来的规则），或 Windows 的命令名、盘符 / UNC 路径；前面可以带 Linux / macOS 的环境变量前缀（#432）。 */
export function validHeadlessBin(bin: string): boolean {
  const { env, exe, error } = splitHeadlessBin(bin)
  if (error) return false
  if (BIN_RE.test(exe)) return !PREFIX_CMDS.has(exe) && !WIN_ONLY_SHELL_NAMES.has(binBase(exe))
  return env.length === 0 && validWindowsBin(bin)
}

/** 可执行文件写法的问题：没问题返回空串，有就返回一句话（与服务端 HeadlessRun.validate 的文案一致）。 */
export function headlessBinProblem(bin: string): string {
  if (validHeadlessBin(bin)) return ''
  const { error } = splitHeadlessBin(bin)
  if (error) return `可执行文件里的环境变量不合法：${error}`
  return '可执行文件只能是命令名或路径（Linux / macOS：字母、数字和 _ . / ~ + -；Windows：agent 这样的命令名，或 C:\\…\\agent.cmd 这样的盘符 / UNC 路径，路径里不能有 " % ^ & | < > ! * ?），不能是 cd、env、sudo、bash 这类前缀命令，也不能是 cmd、powershell 这类 shell；要带环境变量，写在命令前面，例如 GROK_TITLE_REFRESH=0 agent（仅 Linux / macOS）'
}

/** Windows 主机不支持环境变量前缀（PowerShell 的写法不同）；与服务端 buildWindows 的文案一致。选了 Windows 主机时表单在保存前就提示它，不留到运行时才报错。 */
export const WIN_BIN_ENV_PREFIX_MSG = 'Windows 主机不支持在可执行文件前面加环境变量：请去掉前缀，改在这台主机的系统环境变量里设置'

/** Cursor SDK 引擎的可执行文件是垫片的路径（Hub 还要用它探测垫片版本），不能带环境变量前缀；与服务端 validateEngine 的文案一致。 */
export const SDK_BIN_ENV_PREFIX_MSG = 'Cursor SDK 引擎的可执行文件只能是垫片的路径，不能带环境变量前缀；要给垫片设环境变量，请写进主机登录 shell 的启动文件（~/.profile）'

// ---------- 额外参数（#435）：追加在命令里的 CLI 自己的参数 ----------
//
// 这里只管不用拆参数就能判断的事：引擎、整行长度、控制字符。怎么拆成参数、哪些是 Hub 自己拼进命令的参数、参数个数与单个长度这些，
// 只有服务端一份实现（internal/store/headless_args.go）：表单靠「命令预览」（服务端按同一套规则拼）把 args_error 写在输入框下面，
// 保存时服务端再校验一次——不在前端再抄一份解析器，免得两边慢慢对不上。

/** Windows 主机不支持额外参数（PowerShell / cmd.exe 对参数有二次解析）；与服务端 buildWindows 的文案一致。选了 Windows 主机时表单在保存前就提示它，不留到运行时才报错。 */
export const WIN_EXTRA_ARGS_MSG = 'Windows 主机暂不支持额外参数：请去掉预设里的额外参数'

/** Cursor SDK 引擎的命令行由 Hub 固定拼出（模式、MCP 范围等有自己的开关）；与服务端 validateEngine 的文案一致。 */
export const SDK_EXTRA_ARGS_MSG = '额外参数只用于 Cursor CLI 引擎；Cursor SDK 引擎的命令行由 Hub 固定拼出，请用 SDK 设置里的开关'

/** 额外参数只能是一行：制表符算空白，别的控制字符（含换行）都不行；与服务端 ParseHeadlessExtraArgs 的文案一致（服务端的错误前面都有「额外参数：」）。 */
export const EXTRA_ARGS_CONTROL_MSG = '额外参数：只能是一行，不能有换行或其他控制字符'

const positive = (v: number | undefined, fallback: number) => (typeof v === 'number' && Number.isFinite(v) && v > 0 ? v : fallback)

/**
 * 预设数量顶到安全阀时的提示（#399）。平时界面不显示任何额度（不写「x / N」、不提「到上限」）；
 * 只有已有的预设数 ≥ 安全阀时，「新建」按钮置灰并给这一句——它的目的是防自动化失控，不是给人限额。
 */
export function launcherValveText(count: number, max: number): string {
  return `已经有 ${count} 个预设，到了防自动化失控的安全上限（${max} 个）：先删掉不用的再新建`
}

export function launcherLimits(l?: Partial<TerminalPrefsLimits> | null): LauncherLimits {
  const d = LAUNCHER_DEFAULT_LIMITS
  return {
    max: positive(l?.launcher_max, d.max),
    name: positive(l?.launcher_name_max, d.name),
    dir: positive(l?.launcher_dir_max, d.dir),
    runSupported: positive(l?.launcher_run_prompt_max, 0) > 0,
    runPrompt: positive(l?.launcher_run_prompt_max, d.runPrompt),
    runModel: positive(l?.launcher_run_model_max, d.runModel),
    runBin: positive(l?.launcher_run_bin_max, d.runBin),
    runPromptDefault: typeof l?.launcher_run_prompt_default === 'string' ? l.launcher_run_prompt_default : d.runPromptDefault,
    runNewPromptDefault: typeof l?.launcher_run_new_prompt_default === 'string' ? l.launcher_run_new_prompt_default : d.runNewPromptDefault,
    runMaxMinutes: positive(l?.launcher_run_max_minutes, d.runMaxMinutes),
    runExtraArgs: positive(l?.launcher_run_extra_args_max, d.runExtraArgs),
  }
}

/** 按字符（不是 UTF-16 单元）数长度：和服务端按 rune 数一致，中文与 emoji 都算一个。 */
export function charCount(s: string): number {
  return Array.from(s).length
}

// ---------- 草稿 ----------

/** 「最长运行时间」输入框旁的单位。 */
export type RunLimitUnit = 'minute' | 'hour' | 'day'

export const RUN_LIMIT_UNITS: ReadonlyArray<{ value: RunLimitUnit; label: string; minutes: number }> = [
  { value: 'minute', label: '分钟', minutes: 1 },
  { value: 'hour', label: '小时', minutes: 60 },
  { value: 'day', label: '天', minutes: 24 * 60 },
]

/** 「非交互续聊」预设的运行配置草稿（输入框里的原样文本）。 */
export interface RunDraft {
  bin: string
  model: string
  posture: HeadlessPosture
  workflow: string
  conversation: string
  prompt: string
  /** 最长运行时间（#141）：输入框里的数字（可带小数，如 1.5）与单位；留空 = 不设（用平台上限 7 天）。会话页「运行」不用它，所以可以没有。 */
  maxRun?: string
  maxRunUnit?: RunLimitUnit
  /** 异常退出时自动续跑（#151，默认关闭）。会话页「运行」不用它，所以可以没有。 */
  autoResume?: boolean
  /** 「续跑成功」的判定时长（#172）：输入框里的整数分钟；留空 = 默认 10 分钟。只在开着自动续跑时有意义；会话页「运行」不用它，所以可以没有。 */
  autoResumeOk?: string
  /**
   * 对话来源（#191，三选一）：resume = 指定会话（命令带 --resume；填了 conversation 就固定接它，留空 = 工作流里最近汇报的对话；SDK 引擎留空 = 工作流里 SDK 记着的对话，#396）；
   * new = 新会话（命令不带 --resume，Hub 从输出里学到新对话的编号；需要填工作流编号）；
   * continue = 最近会话（命令用 --continue，接着目录里 Cursor CLI 认的最近对话；需要填工作流编号）。
   * 没有它按 resume 处理（会话页「运行」不用它）。只有 resume 会提交 conversation。
   */
  source?: LauncherSource
  /** 「新会话」运行之后的去向（#559）：remember = 记下编号、之后接着它（默认）/ stay = 不切换、每次都新开 / continue = 成功后切成最近会话。只在 source 是 new 时有意义。 */
  afterNew?: LauncherAfterNew
  /** 预设的来源标记（enable_agent = 由「启用 Agent」创建）：表单不让改，只负责在编辑保存时原样带回去（否则编辑一次标记就丢了）。 */
  origin?: string
  /** 运行引擎（#384）：不设 = Cursor CLI。只有选了 SDK 才会提交 engine / sdk，CLI 预设的提交内容与以前一个字节都不变。会话页「运行」不用它。 */
  engine?: LauncherEngine
  /** SDK 引擎的开关草稿；只有 engine 是 sdk 时生效（切回 CLI 时保留，再切回来不丢）。 */
  sdk?: SdkDraft
  /**
   * 记录资源占用（#407，默认关）：只有 Cursor CLI 引擎有这个开关（SDK 引擎由垫片采样）。不设 = 关；只有勾上才提交 resource_stats，
   * 所以没勾的预设提交内容与存档都与以前一个字节不差；选了 SDK 引擎时藏起来的这个值不会悄悄生效（toRun 只在 CLI 引擎下提交）。会话页「运行」不用它。
   */
  resourceStats?: boolean
  /**
   * 额外参数（#435）：输入框里的原样一行文字（追加在命令里的 CLI 自己的参数，例如 `--no-wait-for-background`）。不设 = 没有；
   * 只有写了内容才提交 extra_args，所以没写的预设提交内容与存档都与以前一个字节不差。
   * 与 resourceStats 不同，选了 SDK 引擎时它不会被悄悄丢掉：输入框保留着并报错（SDK 引擎的命令行由 Hub 固定拼出），由人决定清空还是切回 CLI。会话页「运行」不用它。
   */
  extraArgs?: string
}

// ---------- Cursor SDK 引擎（#384） ----------
//
// 预设可以选 Cursor SDK 做引擎：命令由主机上的垫片 relaymesh-sdk-agent 执行，命令行与 CLI 兼容，外加几个 SDK 专属开关。
// 这里只管草稿 ↔ 提交内容的转换与校验（规则与服务端 internal/store/terminal_launcher_sdk.go 一致）。

/** 垫片的约定安装位置：SDK 预设没填可执行文件时服务端用它（~ 由主机上的 shell 展开）。 */
export const SDK_DEFAULT_BIN = '~/.local/bin/relaymesh-sdk-agent'
/** 智能体名最长几个字、模型参数最多几个：与服务端 MaxSDKNameRunes / MaxSDKModelParams 一致。 */
export const SDK_NAME_MAX = 80
export const SDK_PARAMS_MAX = 8
/** 桥内存上限（MB，#400）：与服务端 DefaultSDKRSSLimitMB / MinSDKRSSLimitMB / MaxSDKRSSLimitMB 一致；填 0 = 不限，留空 = 默认。 */
export const SDK_RSS_DEFAULT_MB = 4096
export const SDK_RSS_MIN_MB = 256
export const SDK_RSS_MAX_MB = 1048576
/** 模型参数 `id=值`：id 与服务端 sdkParamIDRe 一致，值与 sdkParamValueRe 一致（比垫片更严：没有空白与引号）。 */
const SDK_PARAM_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$/
const SDK_PARAM_VALUE_RE = /^[A-Za-z0-9][A-Za-z0-9._:/+-]{0,63}$/

/** SDK 开关的草稿（输入框里的原样内容）；新建预设的起点就是 blankSdkDraft。 */
export interface SdkDraft {
  mode: SdkMode
  /** MCP 转发范围：新建的起点是 off（见 blankSdkDraft）；存档 / 接口里「没写」仍是 all（旧预设的老行为，见 sdkDraftOf）。 */
  mcp: SdkMcp
  /** 加载 Cursor 设置层（含用户级 hook / rules / skills）：默认开。 */
  settings: boolean
  subAgents: boolean
  max: boolean
  /** 模型参数：一行一个 `id=值`（逗号或空格分隔也认）。 */
  params: string
  /** 智能体名；留空 = 按工作流派生。 */
  name: string
  /** 桥内存上限（MB，#400）：输入框里的原样内容；留空 = 默认（SDK_RSS_DEFAULT_MB），0 = 不限。 */
  rssLimit: string
  /** Cursor API Key 的来源（#384 二期）：host = 主机上的 Key（默认；新建与旧预设都是它），hub = Hub 保管、运行时凭一次性票据取。 */
  keySource: SdkKeySource
}

/**
 * 新建 SDK 预设的起点（表单、会话页的一键建议都从它开始）。
 *
 * 「MCP 转发」的起点是「一个都不转」（#392）：设置层默认开着，MCP 本来就由设置层决定，垫片这一层没有东西要转。
 * 注意它和存档里「没写」的含义不是一回事：服务端与接口里没写 mcp 仍按 all（保持旧预设与脚本的行为不变，
 * sdkDraftOf 也这样读），所以新建的预设要把 off 明写进存档（toSdk），选「全部转发」才是省略。
 */
export const blankSdkDraft = (): SdkDraft => ({ mode: 'agent', mcp: 'off', settings: true, subAgents: false, max: false, params: '', name: '', rssLimit: '', keySource: 'host' })

/** 草稿里选的引擎：没设（会话页「运行」的草稿、旧预设）就是 CLI。 */
export const draftEngine = (r: Pick<RunDraft, 'engine'>): LauncherEngine => (r.engine === 'sdk' ? 'sdk' : 'cli')

/**
 * 「<动词><预设叫法>」：SDK 预设叫「SDK 预设」，续聊预设叫「续聊预设」。
 * 「SDK」以英文字母开头，前面留一个空格（和按钮上的「新建 SDK 预设」一致）；「续聊预设」全是汉字，不留（#384）。
 */
export const presetPhrase = (verb: string, engine?: LauncherEngine): string => verb + (engine === 'sdk' ? ' SDK 预设' : '续聊预设')

/**
 * 「MCP 转发」选项下面的说明，随「设置层」开关变（#384 一期真桥实测 + Q331 a）：设置层开着时，SDK 自己会读项目与用户的 mcp.json，
 * 垫片再转发一份同一个服务器就会被启动两次，所以垫片这时一个都不转，这个选项不起作用（表单里置灰，说明只讲「由设置层决定」）；
 * 设置层关着时，垫片转发的就是 MCP 的全部来源，三个选项照旧生效。
 */
export function sdkMcpHint(mcp: SdkMcp | undefined, settingsOn: boolean): string {
  if (settingsOn) {
    return '由设置层决定：设置层开着时，SDK 自己读主机上项目与用户的 mcp.json，垫片不再转发（同一个服务器只会启动一次），所以这个选项不起作用；想按这里的范围限制 MCP，请先关掉下面的「加载 Cursor 设置层」。'
  }
  const m = mcp ?? 'all'
  if (m === 'workflow') return '只转 RelayMesh 自己那一项，别的 MCP 服务器不给这次运行。'
  if (m === 'off') return '这次运行没有任何 MCP：RelayMesh 也不通，智能体没法向 RelayMesh 汇报；需要汇报就选「只转 RelayMesh」。'
  return '主机上 mcp.json 里的 MCP 服务器都转给 SDK。'
}

/**
 * 「Key 来源」选项下面的说明（#384 二期）：host = 垫片读主机上的 Key（默认，Hub 不经手）；hub = Hub 保管、运行时凭一次性票据取。
 * 选 hub 时把取舍（同机其他用户在票据存活的窗口里能看到命令行）一并写出，与「环境与设置」里同一句话（HUB_KEY_RISK），不另写一份。
 */
export function sdkKeySourceHint(src: SdkKeySource | undefined): string {
  if (src === 'hub') {
    return (
      '运行时 Hub 给主机一张一次性票据，垫片凭票据现取 Key、只放内存（命令里没有 Key 本身）。要先在「Cursor SDK → 环境与设置」里保存 Hub 保管的 Key，并有可用的 Hub 对外地址；' +
      `条件不满足时「运行」会被拒绝并说明原因，不会悄悄改用别的 Key。${HUB_KEY_RISK}`
    )
  }
  return '垫片读主机上的 Key 文件（~/.config/relaymesh-sdk-agent/api-key）或环境变量 CURSOR_API_KEY；Hub 完全不知道它，也不会送它。这是默认来源，旧预设都是它。'
}

/** 模型参数输入 → 参数列表：换行、逗号、空白都当分隔，空项丢掉。 */
export function parseSdkParams(text: string | undefined): string[] {
  return (text ?? '').split(/[\s,]+/).filter(Boolean)
}

/**
 * 预设里存的 SDK 开关 → 草稿（没写的字段取默认）。
 * 「MCP 转发」例外：没写 = all（旧预设与接口的老语义，行为不变），不是新建时的起点 off（见 blankSdkDraft）。
 */
export function sdkDraftOf(s: LauncherSDK | undefined): SdkDraft {
  return {
    mode: s?.mode === 'plan' ? 'plan' : 'agent',
    mcp: s?.mcp === 'workflow' || s?.mcp === 'off' ? s.mcp : 'all',
    settings: s?.settings !== false,
    subAgents: s?.sub_agents === true,
    max: s?.max === true,
    params: (s?.model_params ?? []).join('\n'),
    name: s?.name ?? '',
    rssLimit: typeof s?.rss_limit_mb === 'number' ? String(s.rss_limit_mb) : '',
    // 只有明写 hub 才是 hub（与服务端 EffectiveKeySource 一致）：没写、写 host、认不出的值都是主机上的 Key
    keySource: s?.key_source === 'hub' ? 'hub' : 'host',
  }
}

/**
 * 桥内存上限输入 → 整数 MB：留空 = null（用默认）；不是非负整数（含小数、负数、带单位的写法）= NaN，交给校验报错。
 * 0 是合法值（不限），所以不能用「有值就是真」来判断。
 */
export function parseSdkRssLimit(text: string | undefined): number | null {
  const t = (text ?? '').trim()
  if (t === '') return null
  return /^\d{1,9}$/.test(t) ? Number(t) : Number.NaN
}

/**
 * SDK 草稿 → 提交内容：只带改过的字段（与服务端存盘时抹掉默认值的规整一致）；全是默认值返回 undefined。
 * 「MCP 转发」例外：服务端的默认（没写）是 all，而新建的起点是 off，所以 off 与 workflow 都要明写、只有 all 省略（#392）。
 */
export function toSdk(d: SdkDraft | undefined): LauncherSDK | undefined {
  if (!d) return undefined
  const out: LauncherSDK = {}
  if (d.mode === 'plan') out.mode = 'plan'
  if (d.mcp === 'workflow' || d.mcp === 'off') out.mcp = d.mcp
  if (d.settings === false) out.settings = false
  if (d.subAgents) out.sub_agents = true
  if (d.max) out.max = true
  const params = parseSdkParams(d.params)
  if (params.length) out.model_params = params
  const name = d.name.trim()
  if (name) out.name = name
  // 桥内存上限：与默认相同的不带（服务端存盘时同样抹掉，默认值以后调整时没改过的预设跟着走）；0 = 不限要明写。
  const rss = parseSdkRssLimit(d.rssLimit)
  if (rss !== null && Number.isFinite(rss) && rss !== SDK_RSS_DEFAULT_MB) out.rss_limit_mb = rss
  // Key 来源：只有选了 hub 才带（host 是默认，服务端存盘时也抹掉）——所以没动过它的预设，提交内容与存档与以前一个字节都不变
  if (d.keySource === 'hub') out.key_source = 'hub'
  return Object.keys(out).length ? out : undefined
}

/**
 * 换引擎（#384）：SDK 会话与 CLI 会话互不通用——换了之后原来固定的对话编号接不上，所以把它清空（返回 cleared 让表单说明一句）。
 * SDK 开关的草稿第一次选 SDK 时才建；切回 CLI 时保留，再切回来不丢。引擎没变什么都不做。
 */
export function setDraftEngine(r: RunDraft, to: LauncherEngine): { cleared: boolean } {
  if (draftEngine(r) === to) return { cleared: false }
  r.engine = to
  if (to === 'sdk' && !r.sdk) r.sdk = blankSdkDraft()
  const had = r.conversation.trim() !== ''
  if (had) r.conversation = ''
  return { cleared: had }
}

/** 这条预设用 Cursor SDK 引擎。 */
export const isSdkPreset = (l: Pick<TerminalLauncher, 'run'>) => l.run?.engine === 'sdk'

/** 这条预设是不是 CLI 引擎且勾了「记录资源占用」（#407）。 */
export const isStatsPreset = (l: Pick<TerminalLauncher, 'run'>) => l.run?.engine !== 'sdk' && l.run?.resource_stats === true

/** 这条预设有没有资源曲线可看：SDK 预设一直有（垫片采样），CLI 预设要勾了「记录资源占用」（#407）。 */
export const presetHasCurve = (l: Pick<TerminalLauncher, 'run'>) => isSdkPreset(l) || isStatsPreset(l)

export interface LauncherDraft {
  id: string
  name: string
  host: string
  dir: string
  /** 「非交互续聊」预设的运行选项（点「运行」由 Hub 运行一次，没有命令）。 */
  run: RunDraft
}

export const blankRunDraft = (): RunDraft => ({
  bin: '', model: '', posture: 'allowlist', workflow: '', conversation: '', prompt: '', maxRun: '', maxRunUnit: 'hour', autoResume: false, autoResumeOk: '',
  source: 'resume', afterNew: 'remember', origin: '',
})

/** 「续跑成功」判定时长的默认值与上限（分钟，#172）：与服务端 store.DefaultAutoResumeOKMinutes / MaxAutoResumeOKMinutes 一致。 */
export const AUTO_RESUME_OK_DEFAULT_MINUTES = 10
export const AUTO_RESUME_OK_MAX_MINUTES = 24 * 60

/** 判定时长的输入 → 分钟：留空 = null（用默认）；不是纯数字 = NaN；其余是整数（可能是 0 或超限，由校验拒绝）。 */
export function parseAutoResumeOk(value: string | undefined): number | null {
  const text = (value ?? '').trim()
  if (!text) return null
  if (!/^\d+$/.test(text)) return NaN
  return Number(text)
}

/**
 * 最长运行时间的输入（数字 + 单位）→ 分钟。留空 = null（不设）；写得不对 = NaN（不是非负的十进制数，或不是整数分钟，
 * 如 0.5 分钟；1.5 小时 = 90 分钟可以）；其余是换算后的整数分钟（可能是 0，由校验拒绝）。与服务端存的整数分钟一致。
 */
export function parseMaxRun(value: string | undefined, unit: RunLimitUnit | undefined): number | null {
  const text = (value ?? '').trim()
  if (!text) return null
  if (!/^\d+(\.\d+)?$/.test(text)) return NaN
  const per = RUN_LIMIT_UNITS.find(u => u.value === unit)?.minutes ?? 60
  const minutes = Number(text) * per
  const whole = Math.round(minutes)
  return Math.abs(minutes - whole) < 1e-6 ? whole : NaN
}

/** 分钟 → 输入框里的数字与单位：整天用天、整小时用小时，其余用分钟（反过来与 parseMaxRun 互逆）。 */
export function maxRunFields(minutes: number | undefined): { maxRun: string; maxRunUnit: RunLimitUnit } {
  if (typeof minutes !== 'number' || !Number.isFinite(minutes) || minutes <= 0) return { maxRun: '', maxRunUnit: 'hour' }
  if (minutes % (24 * 60) === 0) return { maxRun: String(minutes / (24 * 60)), maxRunUnit: 'day' }
  if (minutes % 60 === 0) return { maxRun: String(minutes / 60), maxRunUnit: 'hour' }
  return { maxRun: String(minutes), maxRunUnit: 'minute' }
}

/** 新预设的编号：与服务端 ^[A-Za-z0-9_-]{1,40}$ 一致。 */
export function newLauncherId(): string {
  const bytes = new Uint8Array(8)
  if (typeof crypto !== 'undefined' && typeof crypto.getRandomValues === 'function') {
    crypto.getRandomValues(bytes)
  } else {
    for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256)
  }
  return 'l-' + Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
}

/** 「Cursor CLI 续聊」模板：非交互续聊的空白起点（#126）。 */
export const CURSOR_CLI_RESUME_NAME = 'Cursor CLI 续聊'

/** 新建 SDK 预设时的默认名字（#384）。 */
export const CURSOR_SDK_RESUME_NAME = 'Cursor SDK 续聊'

/** 新建一条非交互续聊预设的空草稿；engine = sdk 时预选 Cursor SDK 引擎、开关取默认（不给就是 CLI，草稿与以前一个键都不差）。 */
export function headlessDraft(host = '', engine: LauncherEngine = 'cli'): LauncherDraft {
  const run = blankRunDraft()
  if (engine === 'sdk') {
    run.engine = 'sdk'
    run.sdk = blankSdkDraft()
  }
  return { id: newLauncherId(), name: engine === 'sdk' ? CURSOR_SDK_RESUME_NAME : CURSOR_CLI_RESUME_NAME, host, dir: '', run }
}

/** 预设实际的对话来源（#191）：设了 source 就用它；存量预设（没有 source）按旧字段推导——勾了「新开对话」是 new，其余是 resume。与服务端 EffectiveSource 一致。 */
export function effectiveSource(r: Pick<LauncherRun, 'source' | 'new_conversation'> | undefined): LauncherSource {
  if (r?.source === 'resume' || r?.source === 'new' || r?.source === 'continue') return r.source
  return r?.new_conversation === true ? 'new' : 'resume'
}

/** 「新会话」运行之后的去向：来源不是新会话时是 ''；没设就是默认的「记下编号」。与服务端 EffectiveAfterNew 一致。 */
export function effectiveAfterNew(r: Pick<LauncherRun, 'source' | 'new_conversation' | 'after_new'> | undefined): LauncherAfterNew | '' {
  if (effectiveSource(r) !== 'new') return ''
  return r?.after_new === 'stay' || r?.after_new === 'continue' ? r.after_new : 'remember'
}

export function runDraftOf(r: LauncherRun | undefined): RunDraft {
  return {
    bin: r?.bin ?? '',
    model: r?.model ?? '',
    posture: r?.posture === 'force' ? 'force' : 'allowlist',
    workflow: r?.workflow_id ?? '',
    conversation: r?.conversation_id ?? '',
    prompt: r?.prompt ?? '',
    ...maxRunFields(r?.max_run_minutes),
    autoResume: r?.auto_resume === true,
    autoResumeOk: typeof r?.auto_resume_ok_minutes === 'number' && r.auto_resume_ok_minutes > 0 ? String(Math.floor(r.auto_resume_ok_minutes)) : '',
    source: effectiveSource(r),
    afterNew: effectiveAfterNew(r) || 'remember',
    origin: r?.origin ?? '',
    // CLI 预设的草稿与以前一个键都不差；只有 SDK 预设才带引擎与开关（#384），只有勾了「记录资源占用」的 CLI 预设才带 resourceStats（#407），
    // 只有写了额外参数的预设才带 extraArgs（#435）。
    ...(r?.engine === 'sdk' ? { engine: 'sdk' as const, sdk: sdkDraftOf(r.sdk) } : {}),
    ...(r?.engine !== 'sdk' && r?.resource_stats === true ? { resourceStats: true } : {}),
    ...(typeof r?.extra_args === 'string' && r.extra_args.trim() !== '' ? { extraArgs: r.extra_args } : {}),
  }
}

export function draftOf(l: TerminalLauncher): LauncherDraft {
  return { id: l.id, name: l.name, host: l.host, dir: l.dir ?? '', run: runDraftOf(l.run) }
}

/** 这条预设是不是「非交互续聊」。 */
export const isHeadlessPreset = (l: Pick<TerminalLauncher, 'kind'>) => l.kind === 'headless'

/**
 * 旧版（已停用）的交互式「开终端」预设（#245 第一期）：不是「非交互续聊」的都算。
 * 它们不能再新建、修改、启动，清单里只留删除；服务端仍把它们原样读出来（第三期才清理），所以界面要认得它们，并说清楚为什么只有删除。
 */
export const isLegacyPreset = (l: Pick<TerminalLauncher, 'kind'>) => !isHeadlessPreset(l)
export const LEGACY_PRESET_BADGE = '旧版（已停用）'
export const LEGACY_PRESET_HINT = '交互式「开终端」预设已停用，只能删除。要在这台主机上开终端，请直接用 ExecMesh 的网页终端。'

/** 名字是单行文本：各种空白折叠成一个空格。与服务端的规整一致（同时也是会话名被终端子系统规整后的样子）。 */
export function normalizeName(s: string): string {
  return s.trim().split(/\s+/).filter(Boolean).join(' ')
}

/** 提示词是单行文本：各种空白（含换行）折叠成一个空格。与服务端的规整一致。 */
export function collapseSpaces(s: string): string {
  return s.split(/\s+/).filter(Boolean).join(' ')
}

/** 草稿里选的对话来源：没有（会话页「运行」的草稿）或不认识就是指定会话。 */
export function draftSource(r: Pick<RunDraft, 'source'>): LauncherSource {
  return r.source === 'new' || r.source === 'continue' ? r.source : 'resume'
}

/** 草稿 → 提交给服务端的运行配置：空字段不带。 */
export function toRun(r: RunDraft): LauncherRun {
  const out: LauncherRun = { posture: r.posture }
  const bin = r.bin.trim()
  const model = r.model.trim()
  const workflow = r.workflow.trim()
  const source = draftSource(r)
  // 只有「指定会话」提交对话编号：另外两种来源下输入框是藏起来的，藏着的内容不该悄悄生效（所见即所存）。
  const conversation = source === 'resume' ? r.conversation.trim() : ''
  const prompt = collapseSpaces(r.prompt)
  out.source = source
  if (source === 'new') out.after_new = r.afterNew === 'stay' || r.afterNew === 'continue' ? r.afterNew : 'remember'
  if (bin) out.bin = bin
  if (model) out.model = model
  if (workflow) out.workflow_id = workflow
  if (conversation) out.conversation_id = conversation
  if (prompt) out.prompt = prompt
  const maxRun = parseMaxRun(r.maxRun, r.maxRunUnit)
  if (maxRun !== null && Number.isFinite(maxRun) && maxRun >= 1) out.max_run_minutes = maxRun
  if (r.autoResume) {
    out.auto_resume = true
    // 判定时长只在开着自动续跑时才有意义；留空 = 默认，不带（服务端存下来的预设保持原样）。
    const ok = parseAutoResumeOk(r.autoResumeOk)
    if (ok !== null && Number.isFinite(ok) && ok >= 1) out.auto_resume_ok_minutes = Math.min(ok, AUTO_RESUME_OK_MAX_MINUTES)
  }
  // 来源标记不是表单的选项：原样带回去，免得编辑一次「启用 Agent」创建的预设就把标记丢了
  const origin = (r.origin ?? '').trim()
  if (origin) out.origin = origin
  // 引擎（#384）：只有选了 SDK 才提交 engine / sdk——CLI 预设的提交内容与以前一个字节都不变；藏起来的 SDK 开关不会悄悄生效。
  if (draftEngine(r) === 'sdk') {
    out.engine = 'sdk'
    const sdk = toSdk(r.sdk)
    if (sdk) out.sdk = sdk
  } else if (r.resourceStats === true) {
    // 记录资源占用（#407）：CLI 引擎专属；没勾不带，所以没勾的预设提交内容与以前一个字节不变。
    out.resource_stats = true
  }
  // 额外参数（#435）：写了才带（去掉首尾空白）。SDK 引擎下也照写照交——校验会拦住这个组合，万一漏过，服务端也会明确拒绝，而不是在这里悄悄丢掉。
  const extra = (r.extraArgs ?? '').trim()
  if (extra) out.extra_args = extra
  return out
}

export function toLauncher(d: LauncherDraft): TerminalLauncher {
  // 非交互续聊没有命令：运行的命令由 run 里的选项拼出来。
  return { id: d.id, name: normalizeName(d.name), host: d.host.trim(), dir: d.dir.trim(), kind: 'headless', run: toRun(d.run) }
}

// ---------- 校验 ----------

export type DraftField = 'name' | 'host' | 'dir' | 'bin' | 'extraArgs' | 'model' | 'workflow' | 'conversation' | 'prompt' | 'maxRun' | 'autoResumeOk' | 'sdkName' | 'sdkParams' | 'sdkRss'
export type DraftErrors = Partial<Record<DraftField, string>>

// eslint-disable-next-line no-control-regex
const CONTROL_RE = /[\u0000-\u001f\u007f-\u009f]/
const hasControlChar = (s: string) => CONTROL_RE.test(s)

export interface DraftContext {
  limits: LauncherLimits
  /** 已保存的其他预设（不含正在编辑的这一条），用来查重名。 */
  others: readonly TerminalLauncher[]
}

/** 「非交互续聊」预设独有的检查（运行配置 + 必须是绝对目录）；规则与服务端 store.HeadlessRun.validate 一致。 */
function validateRun(r: RunDraft, limits: LauncherLimits, err: DraftErrors) {
  const t = toRun(r)

  if (t.bin) {
    if (charCount(t.bin) > limits.runBin) err.bin = `可执行文件最长 ${limits.runBin} 个字`
    else {
      const problem = headlessBinProblem(t.bin)
      if (problem) err.bin = problem
      else if (draftEngine(r) === 'sdk' && headlessBinHasEnvPrefix(t.bin)) err.bin = SDK_BIN_ENV_PREFIX_MSG
    }
  }
  if (t.model) {
    if (charCount(t.model) > limits.runModel) err.model = `模型名最长 ${limits.runModel} 个字`
    else if (!MODEL_RE.test(t.model)) err.model = '模型名只能含字母、数字和 . _ : / + -，并以字母或数字开头'
  }
  // 额外参数（#435）：只查不用拆参数就能判断的——引擎、整行长度、控制字符（制表符算空白）；怎么拆、哪些参数 Hub 自己管，由服务端的预览与保存校验把关（见上面的说明）。
  if (t.extra_args) {
    const n = charCount(t.extra_args)
    if (draftEngine(r) === 'sdk') err.extraArgs = SDK_EXTRA_ARGS_MSG
    else if (limits.runExtraArgs > 0 && n > limits.runExtraArgs) err.extraArgs = `额外参数：最长 ${limits.runExtraArgs} 个字，现在是 ${n} 个字`
    else if (hasControlChar(t.extra_args.replace(/\t/g, ' '))) err.extraArgs = EXTRA_ARGS_CONTROL_MSG
  }
  if (t.workflow_id) {
    const n = charCount(t.workflow_id)
    if (n > RUN_WORKFLOW_MAX) err.workflow = `工作流编号最长 ${RUN_WORKFLOW_MAX} 个字，现在是 ${n} 个字`
    else if (/\s/.test(t.workflow_id) || hasControlChar(t.workflow_id)) err.workflow = '工作流编号里不能有空格或控制字符'
  }
  if (t.conversation_id && !CONVERSATION_RE.test(t.conversation_id)) err.conversation = '对话编号只能含字母、数字、下划线和连字符（最长 64 位）'
  // 对话来源（#191，规则与服务端 HeadlessRun.validate 一致；toRun 只在指定会话时带对话编号，所以另外两种来源不会有「又固定了编号」的冲突）：
  // 指定会话至少要有工作流编号或对话编号；新会话 / 最近会话都要靠工作流编号——新开的智能体靠它接进会话，最近会话的运行靠它归属与记系统行。
  switch (draftSource(r)) {
    case 'new':
      if (!t.workflow_id) err.workflow ??= '「新会话」要填工作流编号：新开的智能体靠它接进这个会话'
      break
    case 'continue':
      if (!t.workflow_id) err.workflow ??= '「最近会话」要填工作流编号：它用来归属这次运行、在聊天里记系统行、判断有没有向 RelayMesh 汇报'
      break
    default:
      if (!t.workflow_id && !t.conversation_id) err.workflow ??= '请填工作流编号（用来找到智能体最近的对话），或者直接固定一个对话编号'
  }
  if (t.prompt) {
    const n = charCount(t.prompt)
    if (n > limits.runPrompt) err.prompt = `提示词最长 ${limits.runPrompt} 个字，现在是 ${n} 个字`
    else if (hasControlChar(t.prompt)) err.prompt = '提示词里不能有控制字符'
  }
  // 最长运行时间（#141）：留空 = 平台上限；填了要是 1 分钟到上限之间的整数分钟。旧版 Hub 不认识它（上限为 0）：表单不显示，也就不检查。
  const maxRun = parseMaxRun(r.maxRun, r.maxRunUnit)
  if (maxRun !== null && limits.runMaxMinutes > 0) {
    const cap = runLimitText(limits.runMaxMinutes * 60)
    if (Number.isNaN(maxRun)) err.maxRun = '最长运行时间请填一个正数，并精确到分钟（例如 30 分钟、2 小时、1.5 小时）'
    else if (maxRun < 1 || maxRun > limits.runMaxMinutes) err.maxRun = `最长运行时间要在 1 分钟到 ${cap}之间（留空 = ${cap}）`
  }
  // 续跑成功的判定时长（#172）：只在开着自动续跑时检查；留空 = 默认 10 分钟；填了要是 1 分钟到 1 天的整数分钟。
  if (r.autoResume) {
    const ok = parseAutoResumeOk(r.autoResumeOk)
    if (ok !== null && (Number.isNaN(ok) || ok < 1 || ok > AUTO_RESUME_OK_MAX_MINUTES)) {
      err.autoResumeOk = `判定时长请填 1 到 ${AUTO_RESUME_OK_MAX_MINUTES} 之间的整数分钟（留空 = ${AUTO_RESUME_OK_DEFAULT_MINUTES} 分钟）`
    }
  }
  if (draftEngine(r) === 'sdk') validateSdk(r.sdk ?? blankSdkDraft(), err)
}

/** SDK 开关的检查（#384，规则与服务端 HeadlessSDK.Validate 一致）：枚举与布尔不会写错，要查的是智能体名与模型参数。 */
function validateSdk(d: SdkDraft, err: DraftErrors) {
  const name = d.name.trim()
  if (name) {
    const n = charCount(name)
    if (n > SDK_NAME_MAX) err.sdkName = `智能体名最长 ${SDK_NAME_MAX} 个字，现在是 ${n} 个字`
    else if (hasControlChar(name)) err.sdkName = '智能体名里不能有控制字符'
  }
  // 桥内存上限（#400）：留空 = 默认；填 0 = 不限；否则是 [SDK_RSS_MIN_MB, SDK_RSS_MAX_MB] 之间的整数 MB。
  const rss = parseSdkRssLimit(d.rssLimit)
  if (rss !== null && (Number.isNaN(rss) || (rss !== 0 && (rss < SDK_RSS_MIN_MB || rss > SDK_RSS_MAX_MB)))) {
    err.sdkRss = `桥内存上限请填整数 MB：0 = 不限，否则在 ${SDK_RSS_MIN_MB} 到 ${SDK_RSS_MAX_MB} 之间（留空 = ${SDK_RSS_DEFAULT_MB}）`
  }
  const params = parseSdkParams(d.params)
  if (params.length > SDK_PARAMS_MAX) {
    err.sdkParams = `模型参数最多 ${SDK_PARAMS_MAX} 个，现在是 ${params.length} 个`
    return
  }
  const seen = new Set<string>()
  for (const p of params) {
    const eq = p.indexOf('=')
    const id = eq < 0 ? '' : p.slice(0, eq)
    const value = eq < 0 ? '' : p.slice(eq + 1)
    if (eq < 0 || !SDK_PARAM_ID_RE.test(id) || !SDK_PARAM_VALUE_RE.test(value)) {
      err.sdkParams = `模型参数「${p}」不合法：写成 id=值（id 只能含字母、数字和 . _ : -，值还可以含 / +，都以字母或数字开头、最长 64 个字）`
      return
    }
    const key = id.toLowerCase()
    if (seen.has(key)) {
      err.sdkParams = `模型参数「${id}」写了不止一次`
      return
    }
    seen.add(key)
  }
}

/** 会话页「运行」（#128）用：只校验运行选项（可执行文件 / 模型 / 对话编号 / 提示词），规则与预设完全一致。 */
export function validateRunOptions(r: RunDraft, limits: LauncherLimits): DraftErrors {
  const err: DraftErrors = {}
  validateRun(r, limits, err)
  return err
}

export function validateDraft(d: LauncherDraft, ctx: DraftContext): DraftErrors {
  const err: DraftErrors = {}
  const t = toLauncher(d)

  const nameLen = charCount(t.name)
  if (!t.name) err.name = '请给预设起个名字'
  else if (nameLen > ctx.limits.name) err.name = `名字最长 ${ctx.limits.name} 个字，现在是 ${nameLen} 个字`
  else if (hasControlChar(t.name)) err.name = '名字里不能有控制字符'
  else {
    const same = ctx.others.find(o => o.id !== t.id && o.name.toLowerCase() === t.name.toLowerCase())
    if (same) err.name = `已经有一个叫「${same.name}」的预设，换个名字`
  }

  if (!t.host) err.host = '请选择一台主机'

  if (t.dir) {
    const n = charCount(t.dir)
    if (n > ctx.limits.dir) err.dir = `目录最长 ${ctx.limits.dir} 个字，现在是 ${n} 个字`
    else if (hasControlChar(t.dir)) err.dir = '目录里不能有换行或控制字符'
    else if (!t.dir.startsWith('/') && !isWindowsAbsPath(t.dir)) err.dir = '非交互续聊的目录必须是主机上的绝对路径（Linux / macOS 以 / 开头；Windows 写盘符路径如 C:\\work，或 \\\\服务器\\共享\\… 形式）'
    else if (isWindowsAbsPath(t.dir) && windowsPathProblem(t.dir)) err.dir = `目录${windowsPathProblem(t.dir)}`
  } else {
    err.dir = '请填写目录：非交互续聊要在这个目录里运行（--workspace）'
  }

  validateRun(d.run, ctx.limits, err)
  return err
}

export const hasErrors = (e: DraftErrors) => Object.keys(e).length > 0

// ---------- 主机 ----------

/** 启动器能选的主机：已启用、装了 Agent（SSH 主机暂不支持）。在线的排前面，同组内按显示名排序。 */
export function launcherHosts(hosts: readonly HostView[]): HostView[] {
  return hosts
    .filter(h => h.status === 'enabled' && canHumanTerminal(h))
    .sort((a, b) => Number(b.online) - Number(a.online) || hostTitle(a).localeCompare(hostTitle(b), 'zh-Hans-CN'))
}

export type HostReadiness = { ok: true } | { ok: false; reason: 'missing' | 'unsupported' | 'disabled' | 'offline'; text: string }

/** 预设里的主机现在能不能启动会话；不能时给出一句可以直接展示的原因。 */
export function hostReadiness(host: HostView | undefined): HostReadiness {
  if (!host) return { ok: false, reason: 'missing', text: '主机已不在列表里（可能被删除了）' }
  if (!canHumanTerminal(host)) return { ok: false, reason: 'unsupported', text: '暂不支持 SSH 主机' }
  if (host.status !== 'enabled') return { ok: false, reason: 'disabled', text: '主机未启用' }
  if (!host.online) return { ok: false, reason: 'offline', text: '主机离线' }
  return { ok: true }
}

// ---------- 主机平台与目录写法 ----------

export const isWindowsHost = (os: string | undefined) => /^win/i.test(os ?? '')
export const isMacHost = (os: string | undefined) => /^(mac|darwin)/i.test(os ?? '')

/** 一台主机的平台信息：os 是 Agent 握手时自报的系统名（Linux 是发行版名，macOS 是「macOS 14.5」，Windows 是 windows）；主机自报的，只当提示用。 */
export interface HostPlatform {
  os?: string
}

/** 平台参数：兼容只传系统名的老写法（字符串就是 os）。 */
type PlatformArg = string | HostPlatform | undefined

export function platformOf(p: PlatformArg): HostPlatform {
  return typeof p === 'string' ? { os: p } : (p ?? {})
}

export function hostPlatformOf(host: Pick<HostView, 'os'> | undefined): HostPlatform {
  return { os: host?.os }
}

/**
 * 目录的写法与所选主机的平台对不上时给的提醒（不拦保存：主机可能刚换了系统，也可能只是我们没认出来）；没问题返回空串。
 * 只在知道主机系统时才提醒（没选主机、或旧数据里没有系统名就不说话）。续聊预设的目录必须是绝对路径、不展开 ~。
 */
export function dirAdvice(dir: string, platform?: PlatformArg): string {
  const d = dir.trim()
  const p = platformOf(platform)
  if (!d || !p.os) return ''
  const winPath = /^([A-Za-z]:[\\/]|\\\\)/.test(d)
  if (!isWindowsHost(p.os)) return winPath ? '这台主机不是 Windows：目录请以 / 开头。' : ''
  if (d.startsWith('/')) return '这台主机是 Windows：目录请写盘符路径（例如 C:\\work\\项目）；以 / 开头的路径在 Windows 上不会生效。'
  return ''
}

/** 目录输入框的示例：跟着所选主机的系统走（没选 / 认不出来用一直以来的示例）。 */
export function dirPlaceholder(platform?: PlatformArg): string {
  const p = platformOf(platform)
  if (isWindowsHost(p.os)) return 'C:\\work\\RelayMesh'
  if (isMacHost(p.os)) return '/Users/你/projects/RelayMesh'
  return '/home/user/RelayMesh'
}
