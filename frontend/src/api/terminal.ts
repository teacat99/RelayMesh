// 终端功能的 REST 封装（对应 internal/terminal/rest.go）。
//
// 权限分两层：
//   - 登录即可：状态、主机列表、备注、会话重命名、审计、上锁 / 解锁；
//   - 需要「二次解锁」：启用 / 停用 / 删除主机、发现模式、新建 / 连接 / 终止会话。
//     解锁令牌只保存在内存里（刷新页面即失效），通过 X-Terminal-Unlock 请求头随终端请求（以及令牌管理请求）发送。

import { api } from './client'
import { ReadGate } from '../lib/terminal/readGate'
import { carriesUnlock } from '../lib/terminal/unlockRetry'
import { SSH_TIMEOUT_MS, openSessionTimeoutMs } from './terminalTimeouts'

export const UNLOCK_HEADER = 'X-Terminal-Unlock'

let unlockToken = ''

/** 设置（或清空）解锁令牌；之后所有 /terminal/ 下的请求都会自动带上它。 */
export function setUnlockToken(token: string): void {
  unlockToken = token
}

/** 当前的解锁令牌（空串表示未解锁）；事件流用 fetch 自己发请求，需要手动带上。 */
export function getUnlockToken(): string {
  return unlockToken
}

api.interceptors.request.use(config => {
  if (unlockToken && carriesUnlock(config.url, config.method)) {
    config.headers.set(UNLOCK_HEADER, unlockToken)
  }
  return config
})

// ---------- 类型 ----------

export type GateReason = 'ok' | 'no_password' | 'weak_jwt_secret' | 'disabled_by_env' | 'internal_error'

export interface DiscoveryView {
  open: boolean
  always: boolean
  until?: string
  remaining_seconds: number
}

/** 服务端自带的 Agent 安装源（见后端 /i/<票据>/<文件>）。 */
export interface InstallSourceView {
  /** 服务端是否附带了 Agent 安装文件；为 false 时安装命令退回 GitHub 来源。 */
  available: boolean
  /** 当前发现窗口的安装票据，只在窗口开启期间才有。 */
  ticket?: string
  /** 服务端附带的平台，形如 linux-amd64、windows-amd64。 */
  platforms?: string[]
  /** 内置 HTTPS 叶子证书的公钥指纹（curl --pinnedpubkey 格式：sha256//<base64>）。 */
  spki_pin?: string
  /** 这个服务端对应的 Release 标签（vX.Y.Z / vX.Y.Z-rc.N）；开发版与未知版本没有。没有安装源时，GitHub 来源的命令据此固定到同一个版本。 */
  version?: string
  /**
   * 服务端自带的 Android 安装包（分发目录里的 relaymesh-agent-android-*.apk），与 available 互不影响（只放了 APK 也会有）。
   * 下载地址是 <服务端地址>/i/<ticket>/<name>，票据与 Agent 安装命令共用（随发现窗口生灭）。
   */
  android?: AndroidApkView[]
}

/** 服务端自带的一个 Android 安装包；校验和放在这里而不是 Agent 的 checksums.txt（后者只服务安装脚本）。 */
export interface AndroidApkView {
  name: string
  size: number
  /** 文件内容的 SHA-256（小写十六进制）。 */
  sha256: string
  /** 包里带的原生库架构，形如 arm64-v8a / x86_64。 */
  abis: string[]
}

export interface TerminalStatus {
  enabled: boolean
  reason: GateReason
  unlocked?: boolean
  unlock_remaining_seconds?: number
  unlock_idle_seconds?: number
  discovery?: DiscoveryView
  tls_pin?: string
  https_port?: number
  install?: InstallSourceView
  /** SSH 后端的状态：缺少强主密钥时整体关闭（reason 说明原因）。 */
  ssh?: SshStatus
  /** 服务端生效的记录与保留策略（来自环境变量，只读）。 */
  retention?: RetentionView
  /** 模型运行记录的存储与保护概况（条数上限、占用、文本列加密状态）。旧版 Hub 没有这一项。 */
  run_storage?: RunStorageView
  /** 终端偏好（宽度保持、终端限高）：保存在服务端，所有浏览器共享。 */
  prefs?: TerminalPrefsView
}

/** 各项终端偏好的取值范围；与后端 internal/store/terminal_prefs.go 一致，0 一律表示关闭 / 不限制。 */
export interface TerminalPrefsLimits {
  fixed_cols_min: number
  fixed_cols_max: number
  record_max_lines_min: number
  record_max_lines_max: number
  /** 保留天数与手动清理天数的取值范围（#363）；旧版 Hub 没有这几项。 */
  record_days_min?: number
  record_days_max?: number
  run_days_min?: number
  run_days_max?: number
  prune_days_max?: number
  /** 终端启动器预设：数量与各字段的最大长度（按字符数）。旧版 Hub 没有这几项。launcher_max 不是额度而是防自动化失控的安全阀（#399，现为 500；更早的 Hub 是 20）：界面不显示「x / N」，顶到它才提示。 */
  launcher_max?: number
  launcher_name_max?: number
  launcher_dir_max?: number
  /** 「非交互续聊」预设（#126）：各文本字段的上限（按字符数）与默认提示词（%workflow 原样保留）；旧版 Hub 没有这几项——界面据此判断 Hub 认不认识这种预设。 */
  launcher_run_prompt_max?: number
  launcher_run_model_max?: number
  launcher_run_bin_max?: number
  launcher_run_prompt_default?: string
  /** 「新开对话」运行（#176 第三期）没写自定义提示词时用的默认提示词（%workflow 原样保留）；旧版 Hub 没有——界面据此判断 Hub 认不认识「启用 Agent」。 */
  launcher_run_new_prompt_default?: string
  /** 预设「最长运行时间」的上限，也是没填时的默认值（分钟）：平台单次运行上限 7 天；旧版 Hub 没有。 */
  launcher_run_max_minutes?: number
  /** 预设「额外参数」（#435）整行的最大长度（按字符数）；旧版 Hub 没有——界面据此决定要不要显示这个输入框（旧版保存时会悄悄丢掉这个字段，所以不给填）。 */
  launcher_run_extra_args_max?: number
  /** 「智能体发起的运行」四项频率限额的取值范围（#385）；没有「不限」这一档。旧版 Hub 没有这几项。 */
  agent_run_concurrent_min?: number
  agent_run_concurrent_max?: number
  agent_run_per_hour_min?: number
  agent_run_per_hour_max?: number
  agent_run_per_day_min?: number
  agent_run_per_day_max?: number
  agent_run_gap_seconds_min?: number
  agent_run_gap_seconds_max?: number
  /** 同一小节里追加的两项的取值范围（#385，Q325 选 b）：GUI 唤醒每日次数、自动续跑次数；同样没有「不限」。旧版 Hub 没有。 */
  gui_wake_daily_min?: number
  gui_wake_daily_max?: number
  auto_resume_count_min?: number
  auto_resume_count_max?: number
}

export type HeadlessPosture = 'allowlist' | 'force'

/** 非交互续聊预设的对话来源（#191）：指定会话 / 新会话 / 最近会话。 */
export type LauncherSource = 'resume' | 'new' | 'continue'

/** 「新会话」运行之后的去向（#559）：记下编号 / 不切换 / 成功后切到最近会话。 */
export type LauncherAfterNew = 'remember' | 'stay' | 'continue'

/**
 * 「非交互续聊」预设的运行配置（#126）：点「运行」后由 Hub 经主机的执行通道运行一次
 * `agent -p --resume <对话> … '<提示词>'`——不开终端、没有 TUI，结果显示在预设清单里。
 * 工作流编号与对话编号至少填一个：对话编号固定要续的对话；只填工作流编号时，取这个工作流里最近一次汇报的对话
 * （SDK 引擎只认自己建的对话：取这个工作流里 SDK 运行记下的对话，不看编辑器 / CLI 汇报的，#396）。
 */
export interface LauncherRun {
  /** 可执行文件名；留空 = agent。有的主机装的是旧名字 cursor-agent。 */
  bin?: string
  /** 模型（--model）；留空 = 沿用对话原来的模型。 */
  model?: string
  /** allowlist（默认，不带 --force）| force（放开全部命令）。 */
  posture?: HeadlessPosture
  /** 智能体使用的 RelayMesh 工作流编号；运行记录与聊天里的系统行归到这个工作流。 */
  workflow_id?: string
  /** 固定要续的对话编号；留空 = 取工作流里最近一次汇报的对话（SDK 引擎：取 SDK 记着的对话，#396）。 */
  conversation_id?: string
  /** 提示词正文；留空用服务端的默认正文。支持 %workflow。 */
  prompt?: string
  /**
   * 一次运行最长跑多久（分钟，#141）；不填 = 平台单次运行上限 7 天。到点主机强制结束这次运行。
   * 填的值收进 [1 分钟, 7 天]；默认提示词会提醒智能体这个时限（自定义提示词不加）。
   */
  max_run_minutes?: number
  /**
   * 异常退出时自动续跑（#151，默认关闭）：这个预设发起的运行以 Cursor CLI 标为「可重试」的错误（如服务端限流 resource_exhausted、
   * 连接失败）或崩溃类信号退出时，Hub 退避之后自动再续聊一次——24 小时内最多 N 次（默认 3，设置 →「运行频率限额」里可调，#385），连续 2 次没跑满判定时长又失败就熔断并通知你。
   * 续跑出来的运行连续跑满判定时长（auto_resume_ok_minutes）就算续跑成功：累计的次数与退避从头算（#172）。
   * 你取消的、到运行时长上限的、需要你处理或认不出原因的失败不会重试。
   */
  auto_resume?: boolean
  /**
   * 「续跑成功」的判定时长（分钟，#172）：续跑出来的运行连续跑满这么久，就清零 24 小时内累计的续跑次数与退避；
   * 同时是「没有进展」的界线（没跑满就又失败，算一次没进展，连续 2 次熔断）。不填 = 10 分钟；填的值收进 [1 分钟, 1 天]。
   * 只在开着自动续跑时有意义。旧版 Hub 不认识它。
   */
  auto_resume_ok_minutes?: number
  /**
   * 对话来源（#191，三选一）：resume = 指定会话（命令带 --resume；填了 conversation_id 就固定接它，留空 = 取工作流里最近汇报的对话；SDK 引擎留空 = 取 SDK 记着的对话，#396）；
   * new = 新会话（命令不带 --resume，智能体按提示词带着工作流编号接入，Hub 从运行输出里学到新对话的编号）；
   * continue = 最近会话（命令用 --continue，接着该目录里 Cursor CLI 认的最近对话——接到哪个由 CLI 决定，可能不是这个工作流的）。
   * 不带 = 存量预设，按旧字段推导（有 new_conversation 是 new，其余是 resume）。旧版 Hub 不认识它。
   */
  source?: LauncherSource
  /**
   * 「新会话」运行之后的去向（#559；只在 source 是 new 时有意义）：remember = 记下对话编号，之后的运行接着它（默认，只新开一次）；
   * stay = 不切换，每次运行都新开；continue = 运行成功后 Hub 自动把预设切成「最近会话」。旧版 Hub 不认识它。
   */
  after_new?: LauncherAfterNew
  /**
   * 旧版的「第一次运行时新开对话」勾选（#176 第三期）：存量预设仍靠它表示「新会话 · 记下编号」。设了 source 之后它只是镜像
   * （服务端按 source / after_new 同步），界面不再直接编辑它。需要填工作流编号、不能固定对话编号。
   */
  new_conversation?: boolean
  /** 预设的来源标记：enable_agent = 由会话页「启用 Agent」创建（清单里据此标出来）；手工建的没有。保存时必须原样带回去。 */
  origin?: 'enable_agent' | string
  /**
   * 运行引擎（#384）：不带 / cli = Cursor CLI（默认，命令与以前一个字节都不变）；sdk = Cursor SDK（主机上的垫片 relaymesh-sdk-agent，命令行与 CLI 兼容）。
   * SDK 会话与 CLI 会话互不通用：换引擎之后原来的对话编号接不上。旧版 Hub 不认识它（会当成 CLI 运行）。
   */
  engine?: LauncherEngine
  /** SDK 引擎的专属开关；只有 engine 是 sdk 时才有意义，不带 = 全部默认。 */
  sdk?: LauncherSDK
  /**
   * 记录资源占用（#407，只对 Cursor CLI 引擎有意义，默认关；不带 = 关）：打开后这个预设发起的运行，主机上的守护进程每隔几秒量一次运行进程树的内存 / 进程数 / CPU，
   * 写成 system/rm_stats 行混进运行输出，Hub 据此画与 SDK 预设同款的资源曲线，并记下运行起点的对话存储大小。只有 Linux 主机、且 Agent 已升级到带这个功能的版本才有数据；
   * 运行要被监视（填了工作流编号）才有曲线。SDK 引擎由垫片采样、没有这个开关（服务端保存时会清掉）。旧版 Hub 不认识它（会忽略）。
   */
  resource_stats?: boolean
  /**
   * 额外参数（#435，只对 Cursor CLI 引擎、Linux / macOS 主机有意义）：追加在命令里的 CLI 自己的参数，例如 Grok CLI 的 `--no-wait-for-background`。
   * 一行文字：用空格隔开的参数，含空格的值用单引号或双引号包起来（没有转义、变量展开与命令替换）；最多 16 个参数、单个 200 个字、整行 1000 个字；
   * 第一个参数要以 `-` 开头。Hub 自己拼进命令的参数（-p、--resume、--continue、--model、--force、--trust、--approve-mcps、--workspace、--output-format 等）
   * 有各自的选项，写在这里会被拒绝。Hub 不解释这些参数，只保证它们原样、一个一个地交给命令。
   * 不带 = 没有额外参数（没有的预设提交内容与存档与以前一个字节不差）。SDK 引擎与 Windows 主机明确拒绝。
   * 旧版 Hub 保存时会悄悄丢掉它（不认识的字段）：界面看 limits.launcher_run_extra_args_max 判断 Hub 认不认识。
   */
  extra_args?: string
}

/** 命令预览（#435）的入参：预设表单里与命令有关的部分——主机决定 PowerShell 还是 POSIX 写法，目录与运行选项决定命令内容。草稿可以不完整。 */
export interface LauncherPreviewRequest {
  host: string
  dir: string
  run: LauncherRun
}

/**
 * 命令预览（#435）：服务端按表单草稿拼出的「点运行时会执行的那一行命令」。只读，不产生运行记录、不签票据、不查对话、不碰主机，登录即可。
 * 它与真正的运行共用同一套校验与拼装（所以预览不会和实际命令各拼一份）；与真实命令只有两处不同：提示词用 `<提示词>` 占位，
 * 「指定会话」又没固定对话编号时（真正的编号运行时才从工作流里取）对话编号用 `<对话编号>` 占位。
 */
export interface LauncherCommandPreview {
  /** 整条命令（POSIX 或 PowerShell 写法）；拼不出来时为空串，原因在 problems。 */
  command: string
  /** 额外参数拆开之后的参数列表（没写、写错时是空数组）：让人核对「我写的到底被拆成了几个参数」。 */
  args: string[]
  /** 额外参数本身的问题（写法、Hub 自己管的参数、引擎、Windows 主机……）：写在额外参数输入框下面；有它的时候 command 是不带额外参数拼出的命令。 */
  args_error?: string
  /** 别的拼不出命令的原因（可执行文件、目录、模型……），每项一句话；表单自己会逐项校验，这里只在拼不出来时说明为什么没有预览。 */
  problems: string[]
  /** 目标主机是 Windows：命令是 PowerShell 写法。 */
  windows?: boolean
  /** 补充说明（例如 SDK 引擎的命令由 Hub 固定拼出，不在这里预览）。 */
  note?: string
}

/** 预设的运行引擎（#384）：Cursor CLI（默认）/ Cursor SDK。 */
export type LauncherEngine = 'cli' | 'sdk'

/** SDK 智能体模式：agent = 正常干活（默认）；plan = 规划模式，只出方案、不改文件。 */
export type SdkMode = 'agent' | 'plan'

/**
 * 垫片转给 SDK 的 MCP 服务器范围：all = mcp.json 里的全部（接口里没写这一项就是它，旧预设也是）；workflow = 只转 RelayMesh 自己那一项；off = 一个都不转。
 * 只在设置层关着时生效：设置层开着时 SDK 自己读 mcp.json，垫片不再转发（#384 Q331 a）。网页新建预设时默认选 off（保存时明写，#392）。
 */
export type SdkMcp = 'all' | 'workflow' | 'off'

/**
 * Cursor API Key 的来源（#384 二期）：host = 主机上的 Key（文件或环境变量，默认，接口里没写这一项就是它）；
 * hub = 由 Hub 保管的 Key，每次运行时 Hub 给主机一张一次性票据，垫片凭票据换 Key、只放在自己的内存里。
 */
export type SdkKeySource = 'host' | 'hub'

/**
 * SDK 引擎的专属开关（#384）：每个预设自己带一份；与默认相同的字段服务端存盘时会抹掉，所以拿到的只有「改过的」。
 */
export interface LauncherSDK {
  /** 不带 = agent。 */
  mode?: SdkMode
  /** 不带 = all。 */
  mcp?: SdkMcp
  /** 是否加载 Cursor 设置层（含用户级 hook / rules / skills）：不带 = 开；false = 关。 */
  settings?: boolean
  /** 是否允许子 Agent（task 工具）：不带 = 关。 */
  sub_agents?: boolean
  /** 是否选模型的 Max 变体：不带 = 关。 */
  max?: boolean
  /** 直接写进模型参数的 `id=值`，最多 8 个。 */
  model_params?: string[]
  /** 智能体名（SDK 会话列表里认人用）；不带 = Hub 按工作流派生「RelayMesh <工作流编号>」。 */
  name?: string
  /**
   * 桥进程组的常驻内存上限（MB，#400）：超过就由垫片取消这次运行（算「可重试」，续跑接着原对话）。
   * 不带 = 默认 4096；0 = 不限；其余收进 [256, 1048576]。命令里总是明写 --rss-limit-mb，不受主机环境变量与垫片旧默认（1536）影响。
   */
  rss_limit_mb?: number
  /** Cursor API Key 的来源（#384 二期）：不带 / host = 主机上的 Key；hub = Hub 保管，运行时凭一次性票据取。旧版 Hub 不认识它。 */
  key_source?: SdkKeySource
}

/**
 * 运行的资源现状：SDK 运行（#384）由垫片每隔几秒按桥进程组汇总一次；开了「记录资源占用」的 CLI 预设运行（#407）由主机守护进程按运行进程树汇总（字段沿用 sdk 这个名字）。
 * 运行中是实时读到的最新一条，结束后取自输出末尾。只有 Linux 主机采样。
 */
export interface RunSDKView {
  /** 桥进程组此刻的常驻内存（MB）。 */
  rss_mb: number
  /** 进程数。 */
  procs: number
  /** CPU 占用（一个核心满载 = 100）。 */
  cpu_pct: number
  /** 这次运行见到的内存峰值（MB）；没有就是 0 / 不带。 */
  peak_mb?: number
  /** CLI 运行起点的对话存储大小（MB，#407）：对话越长、存储越大，每次运行的起步越慢；SDK 运行、别的 CLI、没量到时不带。 */
  store_mb?: number
  /** 这份数据的采样时间（采样方的时钟：SDK 垫片或主机守护进程）。 */
  at?: string
  /** 为真 = 运行中实时读到的最新一条；不带 = 运行已结束，取自输出末尾预览。 */
  live?: boolean
}

/**
 * 终端启动器（会话页头「运行」面板里的「续聊预设」页，#383 之前是顶栏的「终端」按钮）的一条预设：「非交互续聊」——在哪台主机、哪个目录、接着哪个对话运行一次。
 * 保存在服务端、所有浏览器共享。旧版交互式「开终端」预设（kind 缺省、带命令与会话守护配置）已经停用（#245）：
 * 服务端还会把它们原样读出来，界面只认得出「这不是续聊预设」并提供删除；它们的会话守护配置不再有类型。
 */
export interface TerminalLauncher {
  id: string
  name: string
  /** 目标主机的机器码。 */
  host: string
  /** 目录；「非交互续聊」必须写完整的 / 开头（或 Windows 盘符）路径。 */
  dir?: string
  /** 旧版交互式预设的命令：只读展示（让人删除前看一眼它原来在运行什么），界面不再提供启动或编辑；#245 第三期随预设一起清理。 */
  command?: string
  /** 预设类型：headless = 非交互续聊（点「运行」由 Hub 运行一次）；缺省 = 旧版交互式预设（已停用，只能删除）。 */
  kind?: 'headless'
  /** 非交互续聊的运行配置；只有 kind 是 headless 时才有。 */
  run?: LauncherRun
}

/** 点「运行」之后服务端的回复：运行已经提交，浏览器不需要再做什么。 */
export interface LauncherRunPlan {
  name: string
  host: string
  run_id: string
  /** 刚提交时的状态：running；「需批准」的主机会停在 awaiting_approval，要到 ExecMesh 里批准。 */
  run_state: string
  posture: HeadlessPosture
  model?: string
  conversation_id: string
  /** 这次运行是新开对话的（命令里没有 --resume，#176）；旧版 Hub 没有。 */
  new_conversation?: boolean
  /** 新会话运行之后的去向（#191）：remember 记下编号 / stay 不切换 / continue 成功后切到最近会话；只在 new_conversation 时有；旧版 Hub 没有。 */
  after_new?: LauncherAfterNew
  /** 这次运行是「最近会话」（命令用 --continue，#191）：conversation_id 为空，接到哪个对话由 Cursor CLI 决定；旧版 Hub 没有。 */
  continue?: boolean
  /** 这次运行的最长运行时间（秒）：预设里设的值，没设就是平台上限 7 天。旧版 Hub 没有。 */
  max_run_seconds?: number
  /** 需要提醒你的前提（例如白名单姿态要求 Cursor 的 Mcp(...) 白名单已放行 RelayMesh）。 */
  warnings?: string[]
  /** 这次运行用的引擎（#384）：sdk = Cursor SDK 垫片；不带 = Cursor CLI。旧版 Hub 没有。 */
  engine?: LauncherEngine
  /** 这次运行的 Cursor API Key 由 Hub 保管、凭一次性票据取（#384 二期）；Key 在主机上的运行不带这个字段。 */
  key_hub?: boolean
}

/** 一个「非交互续聊」预设最近一次运行的现状（运行记录本身在 ExecMesh 里）。 */
export interface LauncherRunView {
  run_id: string
  /** 这条运行记录所在的 ExecMesh 线程键：链到 /exec/r/<键> 看完整输出。 */
  thread_key?: string
  /** running | awaiting_approval | succeeded | failed | timeout | cancelled | rejected | denied | lost */
  state: string
  /** 还没结束（含待批准）。 */
  active: boolean
  exit_code?: number
  created_at: string
  started_at?: string
  ended_at?: string
  duration_ms?: number
  /** 这次运行的最长运行时间（秒）：到点主机强制结束它（state = timeout，界面写「达到运行时长上限」）；旧记录没有。 */
  timeout_sec?: number
  /** 从输出末尾提取的最后一条回复（已脱敏、限长、压成一行）。 */
  reply?: string
  /** 运行成功了，但期间智能体没有向 RelayMesh 发出任何消息（空转退出）。 */
  silent?: boolean
  /** 运行没有正常结束（被取消 / 被拒绝 / 启动失败 / 丢失）时的原因，一句中文；有退出码的失败与正常结束没有它；旧记录可能只有笼统的「被系统取消」。 */
  why?: string
  /** 异常退出（失败 / 崩溃）时的失败说明：Cursor CLI 自己报的错误类别、错误码与一句中文（#151）；取消、到时长上限、成功的运行没有。旧版 Hub 没有。 */
  failure?: RunFailureView
  /** 自动续跑的现状（#151）：预设没开自动续跑、这次运行也与自动续跑无关时没有；旧版 Hub 没有。 */
  auto?: AutoResumeView
  /** 这次运行是项目管理 Agent 经 preset_run 发起的（#179）：Agent 的名字；手动运行 / 自动续跑没有；旧版 Hub 没有。 */
  by?: string
  /** 这次运行接对话的方式（#191，从命令判断）：resume 指定会话 / new 新会话 / continue 最近会话；旧版 Hub 没有。 */
  mode?: LauncherSource
  /**
   * 这次运行实际接上的对话编号（#191）：指定会话就是命令里的编号；新会话与最近会话的命令里没有编号，从输出开头的 init 事件取
   * （运行还没读到、或认不出时没有）。最近会话接到哪个对话是 Cursor CLI 的决定，这里能看到实际结果。旧版 Hub 没有。
   * SDK 运行（engine = sdk）的编号是 SDK 的 agentId（垫片把它当 session_id 写在 init 事件里）。
   */
  conversation?: string
  /** 这次运行用的引擎（#384，从命令判断）：sdk = Cursor SDK 垫片；不带 = Cursor CLI。旧版 Hub 没有。 */
  engine?: LauncherEngine
  /** SDK 运行的资源现状：运行中是实时读到的最新一条，结束后取自输出末尾；没有数据（本平台不采样 / 还没读到）时不带。 */
  sdk?: RunSDKView
}

/**
 * 一次异常退出的失败说明（#151）。class：retriable（Cursor CLI 标为可重试）/ action_required（要你处理）/ non_retriable（不可重试）/
 * crashed（进程被信号终止）/ unknown（认不出）；服务端以后可能增加新的类别，界面遇到不认识的按「认不出」处理。
 */
export interface RunFailureView {
  class: 'retriable' | 'action_required' | 'non_retriable' | 'crashed' | 'unknown' | string
  /** Cursor CLI 报出的 Connect 错误码（resource_exhausted、unavailable……）。 */
  code?: string
  /** 一句中文：发生了什么、属于哪一类。 */
  text: string
  /** 错误行原文（已脱敏）。 */
  raw?: string
  /** 这类失败值得自动重试。 */
  retry?: boolean
}

/** 自动续跑的安排的状态：待开跑 / 已开跑 / 你取消了 / 作废 / 放弃（预算用完、连续没进展、没法提交）。 */
export type AutoResumeState = 'pending' | 'started' | 'stopped' | 'skipped' | 'gaveup'

/** 一次预设运行相关的自动续跑现状：这次运行是不是自动续跑出来的、它出事之后系统怎么安排的（#151）。 */
export interface AutoResumeView {
  /** 预设里开着自动续跑。 */
  enabled: boolean
  /** 24 小时内最多自动续跑几次。 */
  max: number
  /** 「续跑成功」的判定时长（分钟，#172）：续跑出来的运行连续跑满这么久，累计的次数就清零。旧版 Hub 没有。 */
  ok_minutes?: number
  /** 这次运行本身是自动续跑出来的、而且已经连续跑满判定时长：算续跑成功，次数已清零（#172）。旧版 Hub 没有。 */
  settled?: boolean
  /** 大于 0 表示这次运行本身是自动续跑出来的：24 小时内的第几次。 */
  attempt?: number
  /** 这次运行出事之后系统的安排；没有安排就没有。 */
  state?: AutoResumeState | string
  /** 安排里这次续跑排第几次。 */
  next_attempt?: number
  /** 待开跑（pending）的开跑时间。 */
  due?: string
  /** 作废 / 放弃 / 取消的原因。 */
  why?: string
  /** 续跑出来的新运行（started）。 */
  next_run_id?: string
}

/** 「其他非交互运行」的来源：旧的会话页运行接口 / 会话守护的非交互唤醒（已下线，只剩旧记录）/ 所属预设已被删除的预设运行。 */
export type OtherRunSource = 'session_run' | 'wake' | 'deleted_preset'

/**
 * 一次不属于任何预设的 Hub 提交的非交互运行（#147）。预设清单只认「预设自己的最近一次运行」，这类运行在那里没有位置，
 * 启动器弹窗把它们单列出来（进行中的与 24 小时内结束的，最多 10 条，新的在前），可以到 ExecMesh 里查看、进行中的可以取消。
 */
export interface LauncherOtherRun extends LauncherRunView {
  /** 来源；服务端以后可能增加新的来源，界面遇到不认识的按「其他」处理。 */
  source: OtherRunSource | string
  /** 这次运行续聊的对话所在的工作流（可能没有）。 */
  workflow_id?: string
  /** 运行所在主机的机器码；界面按它换成主机名。 */
  host: string
  /** 运行的工作目录（主机上的路径）；界面据此判断它属不属于「本项目」。 */
  dir?: string
  /** 提交时写下的一句话说明，例如「会话页运行：接着对话 chat-s1 的非交互续聊」。 */
  description?: string
}

/** 预设资源曲线（SDK 预设 #401；开了「记录资源占用」的 CLI 预设 #407）的三个视图：近 3 小时 / 24 小时 / 7 日；越长的视图一个点代表越长的时间，点数有固定上限。 */
export type CurveViewId = '3h' | '24h' | '7d'

/** 曲线上的一个点：它代表的那一段时间（1 / 5 / 30 分钟）里内存的峰值与平均、进程数的峰值、CPU 的平均与峰值。 */
export interface CurvePoint {
  /** 这一段的起点（Unix 毫秒）。 */
  t: number
  /** 内存峰值（MB）；判断桥有没有逼近内存上限看它，平均会把短暂的尖峰抹平。 */
  peak_mb: number
  avg_mb: number
  procs: number
  /** CPU 占用，一个核满载 = 100。 */
  cpu_avg: number
  cpu_peak: number
  /** 为真表示这一段全是 Hub 按上一行补齐的（垫片这几分钟没有写新行），不是真实采样。 */
  filled?: boolean
}

/** 曲线上「新的一次运行从这里开始」的标记（续跑、重启、再次运行都会换运行编号）。 */
export interface CurveRunMark {
  t: number
  run_id: string
}

/** GET /terminal/launchers/:id/curve 的返回（#401）。 */
export interface LauncherCurve {
  launcher_id: string
  view: CurveViewId
  /** 每个点代表多少分钟。 */
  step_min: number
  /** 窗口起点 / 终点（Unix 毫秒；终点 = 服务端读取的这一刻）。 */
  from: number
  to: number
  /** 有曲线的预设的引擎：sdk，或开了「记录资源占用」的 cli（#407）；其余预设不带（空曲线）。 */
  engine?: string
  /** 预设里的桥内存上限（MB）；0 = 不限（CLI 没有这个概念，恒为 0）。 */
  limit_mb: number
  points: CurvePoint[]
  runs: CurveRunMark[]
  /** 窗口里没有任何数据的分钟数（主机或 Hub 当时不在线、垫片没有采样）。 */
  gap_minutes: number
  /** 数据保存几天，更早的丢弃。 */
  retention_days: number
}

// ---------- 会话页底部「运行」（#140） ----------

/** 此刻点「运行」会被拒绝的一个原因；code 是稳定的机器可读标识。 */
export interface SessionRunIssue {
  code: string
  message: string
}

/**
 * 一条与会话「对应」的非交互续聊预设：主机、目录与这个会话一致，并且跟的就是这个会话（预设里的工作流是它的工作流，
 * 或预设里固定的对话编号就是它的对话）。确认窗展示的内容，以及此刻能不能运行，都由服务端按提交运行时同一份检查算好。
 */
export interface SessionLauncherView {
  id: string
  name: string
  host: string
  host_title?: string
  dir: string
  /** 这次运行实际要接着的对话；还不知道是空（新会话与最近会话也没有编号，见 mode）。 */
  conversation_id?: string
  /** 这次运行实际接对话的方式（#191）：resume 指定会话 / new 新会话 / continue 最近会话；旧版 Hub 没有。 */
  mode?: LauncherSource
  model?: string
  posture: HeadlessPosture
  /** 这个预设用的引擎（#384）：sdk = Cursor SDK 垫片；不带 = Cursor CLI。旧版 Hub 没有。 */
  engine?: LauncherEngine
  /** 这个预设的 Cursor API Key 由 Hub 保管、运行时凭一次性票据取（#384 二期）；Key 在主机上的预设不带这个字段。旧版 Hub 没有。 */
  key_hub?: boolean
  /** 这次运行的最长运行时间（秒）。 */
  max_run_seconds: number
  /** 拼出的整行命令（只读预览）。 */
  command?: string
  /** 此刻不能运行的原因（按提交时先撞到哪个的顺序）。 */
  issues?: SessionRunIssue[]
  warnings?: string[]
  can_run: boolean
  /** 现在不能运行只是因为「对话还在运行 / 这个预设上一次运行没结束」：界面不显示「运行」，而不是显示一个灰掉的按钮。 */
  busy: boolean
  last_run: LauncherRunView | null
}

/** 没有对应预设时的一份预填：启动器「本项目」标签顶部据此给「为这个会话创建续聊预设」。 */
export interface SessionLauncherSuggest {
  name: string
  host?: string
  host_title?: string
  dir: string
  workflow_id: string
  posture: HeadlessPosture
  /** 主机没法唯一确定（会话没上报主机名，或有多台同名主机）：要先让人选一台，不能一键创建。 */
  needs_host?: boolean
}

/** GET /terminal/launchers/for-session：这个会话在哪台主机、哪个目录，有哪些对应的续聊预设，没有时怎么建议。 */
export interface SessionLaunchersView {
  workflow_id: string
  conversation_id?: string
  /** 会话上报的主机名；host 是对上主机清单后唯一确定的机器码（没法唯一确定时为空）。 */
  session_host?: string
  host?: string
  /** 名字与会话上报的主机一致的主机（机器码）：启动器「本项目」标签按它筛预设；空 = 不按主机筛。 */
  hosts: string[]
  /** 会话上报的项目目录（主机上的绝对路径）；没有或不是绝对路径时为空。 */
  dir?: string
  presets: SessionLauncherView[]
  suggest?: SessionLauncherSuggest
  /** 没有对应预设、又建议不出来时的原因。 */
  reason?: string
}

// ---------- 会话页「启用 Agent」（#176 第三期） ----------

/** 弹窗里填的选项（与服务端 sessionEnableRequest 一致）；没填的字段服务端用预设的默认——接口不会替调用方放宽权限。 */
export interface SessionEnableRequest {
  workflow_id: string
  /** 机器码；留空 = 服务端在唯一可用的主机时自动选，否则要用户选。 */
  host?: string
  /** 主机上的绝对目录（--workspace）。 */
  dir: string
  bin?: string
  model?: string
  /** 留空 = allowlist（接口默认）；弹窗预先填的是 force（Q43 b）。 */
  posture?: HeadlessPosture
  /** 可选：接着这个已有的 Cursor 对话（把它接到这个会话上）；留空 = 新开对话。 */
  conversation_id?: string
  /** 自定义提示词；留空用默认的「新开对话」提示词。 */
  prompt?: string
  /** 一次运行最长跑多久（分钟）；留空 = 平台上限 7 天。 */
  max_run_minutes?: number
  auto_resume?: boolean
}

/** 弹窗里「在哪台主机上运行」的一个候选。 */
export interface SessionEnableHost {
  machine_code: string
  hostname: string
  remark?: string
  os?: string
  online: boolean
  /** 主机的名字与会话上报的一致（待接入的会话没有上报，所以多半都是 false）。 */
  matched: boolean
}

/** 这个工作流已经启用过时的预设（再次启用会复用它，不会越点越多）。 */
export interface SessionEnablePreset {
  id: string
  name: string
}

/** 弹窗里的只读预览：不产生记录、不需要解锁；能不能点「启用并运行」与不能的原因都由服务端按真正提交时同一份检查算好。 */
export interface SessionEnablePreview {
  workflow_id: string
  title?: string
  /** 还是「待接入」（会话行全是网页新建的占位）；不是就不能启用。 */
  pending: boolean
  /**
   * 网页新建这个会话时绑定的项目目录（#184；没绑定时没有这个字段）。绑定后智能体第一次汇报带的 project_directory
   * 必须与它一致（D-161），所以没填运行目录时默认用它，填了不同的目录服务端预览会报 dir_mismatch。
   */
  bound_dir?: string
  host: string
  hosts: SessionEnableHost[]
  dir: string
  bin: string
  model: string
  posture: HeadlessPosture
  /** 这次会新开对话（命令里没有 --resume）。 */
  new_conversation: boolean
  conversation_id: string
  /** 实际交给智能体的提示词（%workflow 已替换）；default_prompt 是没写自定义提示词时的默认正文（%workflow 原样保留）。 */
  prompt: string
  default_prompt: string
  /** default_prompt 取自哪一层（session / global / builtin）；提示词留空时弹窗据此写明「留空时发出的是哪一份」（#410）。旧版 Hub 没有它。 */
  default_prompt_layer?: string
  /** 将在主机上运行的完整命令（只读核对）；拼不出来时为空。 */
  command: string
  max_run_minutes: number
  auto_resume: boolean
  warnings: string[]
  issues: SessionRunIssue[]
  can_run: boolean
  preset?: SessionEnablePreset
  last_run?: LauncherRunView
}

/** POST /terminal/session-enable 的回复：运行已提交，预设已建好（或复用）。 */
export interface SessionEnableResult {
  run: LauncherRunPlan
  preset: SessionEnablePreset
  prefs: TerminalPrefsView
}

// ---------- 会话页「GUI 唤醒」（#295 后端，#300 网页入口） ----------
// 把唤醒词输进装着 Cursor 的那台主机上 Cursor「Agents」窗口里的这个会话（续聊）。读（目标配置、预览、只读探查）登录即可；
// 写（改目标配置）与发送需要刚刚解锁；没有 MCP 工具（模型不能触发它）。动作有两个：续聊（resume，#300）与新开会话（new，#326）；
// 不做自动 / 定时 / 批量。

/** 唤醒词的来源：template = 渲染现有的唤醒词模板（与 CLI 唤醒同一套文字，默认）；plain = 只发一句「继续」（只对续聊开放）。 */
export type GuiTextMode = 'template' | 'plain'

/** 一个工作流专属的 GUI 唤醒目标（与服务端 store.GuiWakeTarget 一致）。 */
export interface GuiWakeTarget {
  id: string
  workflow_id: string
  /** 装着 Cursor 的那台主机的机器码。 */
  host: string
  /** Cursor 侧栏里的仓库分组（repo:github.com/owner/name）；续聊可空。 */
  repo?: string
  text_mode?: GuiTextMode | string
}

/** 没有专属目标的工作流使用的默认目标。 */
export interface GuiWakeDefault {
  host: string
  repo?: string
  text_mode?: GuiTextMode | string
}

/** 整份目标配置（读写都是整份；没配过时 targets 是空列表）。 */
export interface GuiWakeConfig {
  targets: GuiWakeTarget[]
  default?: GuiWakeDefault | null
}

export interface GuiWakeTargetsResponse {
  config: GuiWakeConfig
  limits: { max_targets: number }
}

/** 此刻点「发送」会被拒绝的一个原因（预览里列出，真正发送时服务端再判断一次，口径相同）。 */
export interface GuiWakeIssue {
  code: string
  message: string
}

/** 解析出来的目标：唤醒词会被输进哪台主机上的 Cursor。source 是专属目标的编号，或 default（默认目标）。 */
export interface GuiWakeTargetView {
  host: string
  host_name?: string
  online: boolean
  repo?: string
  text_mode: GuiTextMode | string
  source: string
}

/** 只读预览：会唤醒哪台主机、哪个会话、会输入什么文字，以及现在能不能发送、不能的原因。 */
export interface GuiWakePreview {
  workflow_id: string
  action: string
  target?: GuiWakeTargetView
  conversation_id?: string
  /** 将输入到 Cursor 会话里的唤醒词（它会作为一条用户消息出现在真实的对话里）。 */
  text?: string
  /** 文字取自哪一层模板：session / global / builtin（plain 模式没有层）。 */
  text_layer?: string
  text_chars: number
  issues: GuiWakeIssue[]
  warnings: string[]
  can_run: boolean
}

/** 一次已经交给主机的 GUI 动作的结果：sent（点了发送且有证据）/ not_sent（点发送之前就失败，什么都没发生）/ unknown（可能已经发出，要人去窗口里核对）/ read（只读探查）。 */
export type GuiWakeOutcome = 'sent' | 'not_sent' | 'unknown' | 'read'

export interface GuiProbeCheck {
  name: string
  want: string
  got: number
  ok: boolean
}

export interface GuiProbeRow {
  id: string
  repo?: string
  state?: string
  selected?: boolean
  mounted?: boolean
}

export interface GuiProbeComposer {
  conv?: string
  draft?: boolean
  submit?: string
  submit_state?: string
}

/** 侧栏里的一个仓库分组。 */
export interface GuiProbeRepo {
  repo: string
  rows: number
  /** 分组里「New Agent」按钮的个数。 */
  new_agents: number
  /** 其中当前可用的个数；只有 level >= 1 的 Agent 才报（旧 Agent 缺它，0 不代表全被禁用）。 */
  new_enabled?: number
}

/** Cursor 进程树的只读指标（不含命令行、路径与任何参数）；只在主机所有者开了 maintain=observe 时才有。 */
export interface GuiProc {
  /** running 指标有效 / warming 刚开始采样（CPU 还算不出来）/ not_found / ambiguous / unsupported / error。 */
  state: 'running' | 'warming' | 'not_found' | 'ambiguous' | 'unsupported' | 'error' | string
  procs?: number
  uptime_sec?: number
  /** 占一个逻辑核的百分比（和 top 一样，可以超过 100）：最近一个采样区间 / 窗口内平均。 */
  cpu_now?: number
  cpu_avg?: number
  window_sec?: number
  samples?: number
  rss_mb?: number
  note?: string
}

/** 主机上 Cursor 窗口的只读快照（不含标题与聊天内容）。 */
export interface GuiProbeSnapshot {
  reachable: boolean
  browser?: string
  pages: number
  selectors?: string
  selected?: string
  blockers?: number
  /** 摘要的详细程度：缺省 0 = 较旧的 Agent，个别就绪度项只能是「读不出来」。 */
  level?: number
  checks?: GuiProbeCheck[]
  rows_total?: number
  repos_total?: number
  running?: number
  rows?: GuiProbeRow[]
  repos?: GuiProbeRepo[]
  composers?: GuiProbeComposer[]
  proc?: GuiProc
}

/** 就绪度一项的结论：ok 通过 / fail 此刻点新建会在点发送之前被拒绝 / unknown 这份快照回答不了。 */
export type GuiReadyState = 'ok' | 'fail' | 'unknown'

export interface GuiReadyItem {
  id: string
  /** 这一项要满足的条件（红绿灯旁边的字）。 */
  label?: string
  state: GuiReadyState | string
  /** state=fail 时 new 会返回的错误码。 */
  code?: string
  /** 一句话事实（个数）。 */
  detail?: string
  /** state=fail 时「你要做什么」。 */
  advice?: string
}

/** 「在这个仓库下新建会话，此刻会不会在点发送之前就被拒绝」的评估（只读，不点任何东西）。 */
export interface GuiNewReadiness {
  repo: string
  ready: boolean
  /** 非空表示这次探查本身没成功（如主机没开 GUI 唤醒），一项也没法评估；advice 是对应的「你要做什么」。 */
  code?: string
  advice?: string
  level: number
  rows?: number
  running?: number
  items: GuiReadyItem[]
}

export interface GuiWakeResult {
  action: string
  host: string
  outcome: GuiWakeOutcome | string
  code?: string
  message?: string
  /** 没有发出去（not_sent）时「你要做什么」：一句话，Hub 按错误码查表给出（网页与命令行共用同一份文字）；已发送 / 不确定 / 只读成功没有。 */
  advice?: string
  conversation_id?: string
  state?: string
  evidence?: string[]
  /** 给人看的提醒（输入框里可能留着草稿、窗口里选中的会话没有还原……）。 */
  notes?: string[]
  ms?: number
  probe?: GuiProbeSnapshot
  /** 探查时给了 repo 才有：在这个仓库下新建会话的就绪度。 */
  readiness?: GuiNewReadiness
}

/** GUI 唤醒的动作：resume = 续聊旧会话；new = 在目标仓库分组下新开一个会话（初始提示词带工作流编号，让它接进 RelayMesh）。 */
export type GuiWakeAction = 'resume' | 'new'

export interface GuiWakeRequest {
  workflow_id: string
  action: GuiWakeAction
}

/** 「终端限高」对在线主机的覆盖情况：旧的会话守护进程不认识这项设置（升级只换 Agent、不会重启守护进程）。 */
export interface RecordLinesCoverage {
  online: number
  unsupported: number
}

export interface TerminalPrefsView {
  /** 宽度保持：大于 0 时每个终端固定为这个列数（窗口放不下就缩字号），0 表示跟随窗口。 */
  fixed_cols: number
  /** 终端限高：大于 0 时每个会话在主机上的记录至少保留最近这么多行输出，更早的滚动丢弃；0 表示不按行数限制。 */
  record_max_lines: number
  limits: TerminalPrefsLimits
  /** 仅在设了行数上限时返回。 */
  record_lines?: RecordLinesCoverage
  /** 终端启动器的预设（按保存顺序）。旧版 Hub 没有这一项。 */
  launchers?: TerminalLauncher[]
  /**
   * 「Agent 自动升级」总闸（默认关）。关着时，主机所有者在本机开启了也不会有任何检查结果。
   * 缺失 = 这台 Hub 还不认识自动升级（旧版本）。
   */
  agent_auto_upgrade?: boolean
  /**
   * 在界面里设置的终端记录保留天数（#363）：null / 缺失 = 没设置过（沿用环境变量）；0 = 不额外限制；N = 下发给主机的上限。
   * 旧版 Hub 没有这三项。
   */
  record_days?: number | null
  /** 在界面里设置的模型运行记录保留天数：null / 缺失 = 没设置过（内置默认 30 天）。 */
  run_days?: number | null
  /** 在界面里设置的记录加密开关：null / 缺失 = 没设置过（沿用环境变量 RELAYMESH_RECORD_ENCRYPT）。 */
  record_encrypt?: boolean | null
  /** 「智能体发起的运行」的频率限额（#385）：设置过的覆盖值、此刻生效的值与内置默认。缺失 = 旧版 Hub（限额是代码常量，界面不显示编辑区）。 */
  agent_run?: AgentRunPrefsView
}

/** 四项频率限额的具体数字（preset_gap_seconds 是秒）。 */
export interface AgentRunLimitsValues {
  /** 同一个管理 Agent 同时进行的运行条数。 */
  max_concurrent: number
  /** 同一个管理 Agent 每小时发起的运行次数。 */
  max_per_hour: number
  /** 全部管理 Agent 每天合计的运行次数。 */
  max_per_day: number
  /** 同一个预设两次由 Agent 发起的运行之间至少相隔的秒数。 */
  preset_gap_seconds: number
}

/** 同一小节里追加的两项（#385，Q325 选 b）：GUI 唤醒「同一个工作流 24 小时内最多几次」与自动续跑「同一个预设 24 小时内最多续跑几次」。 */
export interface WakeResumeLimitsValues {
  gui_wake_daily_max: number
  auto_resume_max: number
}

/** 频率限额的覆盖值（null = 没设置过，用内置默认）+ 生效值 + 内置默认。 */
export interface AgentRunPrefsView {
  max_concurrent: number | null
  max_per_hour: number | null
  max_per_day: number | null
  preset_gap_seconds: number | null
  effective: AgentRunLimitsValues
  defaults: AgentRunLimitsValues
  /** 追加两项的覆盖值（null = 没设置过）；旧版 Hub 没有这几个字段——界面据此只显示前四项。 */
  gui_wake_daily_max?: number | null
  auto_resume_max?: number | null
  /** 追加两项此刻生效的值与内置默认（另放一处，不改变 `effective` / `defaults` 里原来四个数的形状）。 */
  wake_resume_effective?: WakeResumeLimitsValues
  wake_resume_defaults?: WakeResumeLimitsValues
}

/** 修改频率限额的请求：每项三态——不写 = 不改，null = 恢复内置默认，整数 = 设置；至少要写一项，任何一项越界整个请求被拒。 */
export type AgentRunLimitsPatch = Partial<{ [K in keyof AgentRunLimitsValues | keyof WakeResumeLimitsValues]: number | null }>

export interface RetentionView {
  /** 服务端全局关闭终端记录。 */
  record_off: boolean
  /** 大于 0 时是服务端给主机记录加的上限；0 表示不额外限制（按主机本机配置，默认 30 天 / 64 MiB 每会话）。 */
  record_days: number
  record_session_mb: number
  record_host_mb: number
  /** 已结束会话在清单里的保留天数 / 模型运行记录的保留天数。 */
  index_days: number
  run_days: number
  /** 保留天数的来源（#363）：env = 环境变量 / 内置默认，ui = 在界面里设置的；*_default 是「恢复默认」会回到的值。旧版 Hub 没有这四项。 */
  record_days_source?: 'env' | 'ui'
  record_days_default?: number
  run_days_source?: 'env' | 'ui'
  run_days_default?: number
}

/** 模型运行记录在库里的占用（统计值，服务端缓存约 30 秒）。 */
export interface RunUsageView {
  total: number
  /** 待批准 + 运行中的条数（清理时永不删除）。 */
  active: number
  /** 文本列（命令、说明、目录、输出预览）已加密的条数。 */
  sealed: number
  /** 最早一条的创建时间（RFC 3339）；库为空时缺省。 */
  oldest?: string
}

/** 文本列加密的状态机：off 未开启；active 已开启且密钥可用；no_key 已开启但拿不到密钥；key_error 已开启但密钥无效。 */
export type RecordEncryptionState = 'off' | 'active' | 'no_key' | 'key_error'

/** 模型运行记录文本列加密的状态。永远不含密钥本身，只有指纹。 */
export interface RecordEncryptionView {
  /** 当前生效的开关是否开着：环境变量 RELAYMESH_RECORD_ENCRYPT，或在界面里设置的覆盖（见 overridden）。 */
  switch: boolean
  state: RecordEncryptionState
  /** 密钥来源：环境变量或数据目录下的文件；没有密钥为空串。 */
  source: '' | 'env' | 'file'
  /** 密钥指纹，XXXX-XXXX-XXXX-XXXX；没有密钥为空串。 */
  key_id: string
  /** 密钥文件相对数据目录的路径，仅来源为文件时给。 */
  file?: string
  /** 自启动以来「想加密却失败、退回明文」的次数；正常为 0。 */
  seal_failures: number
  /** 密钥不可用时的原因（不含密钥内容）。 */
  error?: string
  /** 开关是不是在界面里设置的（覆盖了环境变量）；env_default 是环境变量给的值，「恢复默认」会回到它。旧版 Hub 没有这两项。 */
  overridden?: boolean
  env_default?: boolean
}

/** 主机一侧的终端记录加密覆盖（#329 第 2 期）：只在 Hub 要求主机加密新记录时才有。旧版 Hub 没有这一项。 */
export interface RecEncCoverageView {
  /** 在线且已启用的主机数。 */
  online: number
  /** 其中已按 Hub 公钥加密新记录的主机数。 */
  enabled: number
  /** 其中还没升级、新记录仍是明文的主机数。 */
  unsupported: number
}

export interface RunStorageView {
  /** 运行记录总条数上限；0 表示不限。 */
  run_max: number
  /** 占用概况；统计失败时缺省。 */
  usage?: RunUsageView
  encryption: RecordEncryptionView
  /** 主机一侧的加密覆盖；Hub 不要求主机加密（开关关着或没有密钥）时缺省。 */
  hosts?: RecEncCoverageView
}

/** 清理预览（GET /terminal/run-records/prune-preview）：只读，不改任何数据。 */
export interface PrunePreview {
  older_than_days: number
  /** 服务端算出的截止时间（RFC 3339）：确认时原样带回，这样两次请求之间时间流逝也不会让预览的集合与删除的集合不一致。 */
  cutoff: string
  /** 会被删除的已结束记录条数。 */
  count: number
  /** 其中文本列已加密的条数。 */
  sealed: number
  oldest?: string | null
  newest?: string | null
  /** 库里的总条数 / 进行中与待批准的条数（永远不删）。 */
  total: number
  active: number
}

/** 保留天数 / 加密开关保存后的返回：一次带回偏好、生效的保留策略与存储概况，界面不必再读一遍状态。 */
export interface RetentionSaveResult {
  prefs: TerminalPrefsView
  retention: RetentionView
  run_storage: RunStorageView
  /** 改短运行记录保留期并确认之后，立刻清理掉的条数。 */
  pruned?: number
  /** 保存成功，但确认之后又有记录结束、条数对不上，清理留给每天一次的定时清理。 */
  prune_deferred?: boolean
}

export interface SessionInfo {
  sid: string
  name?: string
  rows: number
  cols: number
  base: number
  end: number
  state: 'running' | 'exited' | string
  exit_code?: number
  created?: number
  attached: number
  shell?: string
  pid?: number
  alt?: boolean
  /** 录制状态：on | paused | error | off | veto | incognito；缺失表示旧版 Agent（不具备记录能力）。 */
  rec?: RecState | string
  /** 主机上保留的记录字节数（最近一次报告，仅供展示）。 */
  rec_bytes?: number
  rec_first?: number
  rec_last?: number
  rec_gap?: boolean
  /** 生效的空闲回收秒数；0 / 缺失表示空闲不回收（只对运行中的会话有意义）。 */
  idle?: number
  /** 这个会话单独设置过生命周期；否则沿用主机默认。 */
  idle_own?: boolean
  /** 最后一次交互（有输入，或最后一个浏览器断开）的 Unix 秒；有人连接时即为现在。 */
  active?: number
  /** 经 SSH 网关打开的会话：目标 SSH 主机的机器码（会话本身运行在网关主机上，shell 为 ssh）。 */
  target?: string
}

export type RecState = 'on' | 'paused' | 'error' | 'off' | 'veto' | 'incognito'

export type HostStatus = 'enabled' | 'disabled' | 'blocked'

export interface HostView {
  machine_code: string
  remark: string
  status: HostStatus
  temporary: boolean
  online: boolean
  hostname: string
  os: string
  arch: string
  agent_version: string
  /**
   * 主机上 Agent 的「Agent 侧代码指纹」（小写十六进制，缺失 = 旧版本 / 非发布构建）。版本号跟着整个仓库的构建走，服务端每热更一次就变；
   * 指纹只在 Agent 依赖的代码真的变了才变——是否「可升级」、守护进程是否「较旧」都以它为准（两边都有指纹时）。
   */
  agent_rev?: string
  /**
   * 主机上 Agent 的运行环境：`android` = 跑在 Android App 里的原生 Agent（缺失 = 普通进程）。
   * Android 的 Agent 由 App 自己更新：服务端不判断「可升级」、不开升级窗口、不接受一键升级（见 lib/terminal/android.ts）。
   */
  env?: string
  /** Android 上的权限提供者：native（普通 App 权限）/ shizuku / su；env 为空时缺失。 */
  prov?: string
  privilege: string
  last_ip: string
  last_seen_at?: string
  enabled_at?: string
  sessions: SessionInfo[]
  /** 管理员在这台主机上关闭了终端记录。 */
  rec_off?: boolean
  /** 服务端全局关闭了终端记录（此时单机开关不起作用）。 */
  rec_server_off?: boolean
  /** 这台主机上会话的默认生命周期：连续没有交互这么多秒才回收；0 / 缺失表示空闲不回收。 */
  idle_sec?: number
  /** 会话守护进程状态；缺失表示旧版 Agent（会话随 Agent 进程结束）。 */
  holder?: HolderView
  duplicate_name?: boolean
  /** G2：管理员允许模型使用这台主机（默认关闭）。 */
  allow_model?: boolean
  /** 主机的执行模式：'' = 自动，approve = 需批准，readonly = 只读。 */
  exec_mode?: ExecMode | string
  /** 这台主机的「暂停模型」开关。 */
  model_paused?: boolean
  /**
   * 新模型授权的默认态：allow = 新增主机时写入现有模型令牌、新建令牌时预选；deny（缺省）= 不预先授予。
   * 只是预填规则，令牌能否使用主机始终只看令牌自己的主机名单。
   */
  default_for_new_models?: HostDefault
  /**
   * 只对临时主机有值：被授权使用这台临时主机的模型令牌（凭据 ID）。授权只放在 Hub 内存里（#352），随主机一起消失；
   * 持久主机的授权写在令牌自己的主机名单里（看令牌的 terminal_hosts），这里没有。
   */
  model_tokens?: number[]
  /** 此刻进行中的模型运行数（含待批准）。 */
  model_running?: number
  /** 主机类型：agent（装了 Agent）或 ssh（没有 Agent，经 SSH 接入：Hub 直连与经网关都有人工终端、模型获得授权后都能执行命令；都没有文件传输）；缺失按 agent 处理。 */
  kind?: HostKind | string
  ssh?: SshView
  /** 在线的 Agent 声明了「删除主机时可同时卸载设备端」的能力（装成常驻服务运行、版本足够新、系统受支持）。 */
  can_uninstall?: boolean
  /** 服务端自带的 Agent 版本；只在服务端附带了 Agent 安装文件（并写明版本）时才有。 */
  latest_agent_version?: string
  /** 服务端自带这批 Agent 的代码指纹（分发目录的 REV 文件）；缺失 = 服务端没有写（旧镜像），此时按版本号判断。 */
  latest_agent_rev?: string
  /** 这台主机该升级：两边都有指纹时是「指纹不同」，否则是「版本号不同」。 */
  upgrade_available?: boolean
  /**
   * older：能确定比服务端自带的更旧；changed：两边的 Agent 代码确实不同（指纹），但版本号无法比较新旧（例如同一天的两次构建）；
   * different：版本号不同但无法比较新旧（本地构建 / 短哈希版本号），且至少有一边没有指纹。
   */
  upgrade_kind?: UpgradeKind
  /** 两边都有指纹且一致：版本号不同只是构建号不同，Agent 代码完全一致，不需要升级（此时不会有 upgrade_available）。 */
  up_to_date_by_rev?: boolean
  /**
   * 两边指纹不同，但「升级级别」登记表确认这段差异里没有一项对这台主机的系统需要升级（比如只改了别的系统的代码、只改了注释）：
   * 不提醒升级，也不提供 Web 一键升级（此时不会有 upgrade_available；需要时仍可在主机上手动 agent upgrade）。
   */
  up_to_date_by_level?: boolean
  /**
   * 登记表里这段差异的说明，新的在前：有可升级的更新时是「升级后得到什么」，up_to_date_by_level 时是「差异是什么」；
   * 太多时服务端把更早的折成最后一句「另有 N 项更早的改动」。两边的指纹有一边没登记（旧 Agent / 开发构建）时没有。
   */
  upgrade_notes?: string[]
  /** 这台主机的升级窗口正开着：窗口期间，带着 ticket 的安装脚本地址可以取到 Agent 安装文件。 */
  upgrade_window?: UpgradeWindowView
  /**
   * 在线 Agent 声明的「从 Web 一键升级」能力：缺失 = 不支持（旧版本 / 前台运行 / 系统暂不受支持）；
   * off = 支持，但主机所有者没有在本机允许；on = 主机所有者已允许。这个开关只能在主机上改，服务端无法替主人选择。
   */
  web_upgrade?: WebUpgradeCap
  /** 最近一次「一键升级」请求的进展与结果（完成的保留约 10 分钟，失败的保留 24 小时）。 */
  upgrade_job?: UpgradeJobView
  /** 主机本地记录的上一次升级结果（新版本没连上而被还原后，旧版本上线时会带回）。 */
  last_upgrade?: UpgradeNoteView
  /**
   * 在线 Agent 声明的「自动升级」同意：缺失 = 不支持（旧版本 / 前台运行 / 系统暂不受支持）；off = 支持但主机所有者没有开启；
   * notify = 只提醒（检查有没有新版本，不下载、不升级）；silent = 静默升级。这个开关只能在主机上改，服务端无法替主人选择。
   */
  auto_upgrade?: AutoUpgradeMode
  /**
   * 在线 Agent 声明「接受 Hub 远程设置自动升级模式」（#362）：true = 管理员可以在 Web 上把模式改成 off / notify / silent；
   * 缺失 = 不接受（旧版本，或 Agent 不是 Linux 的 systemd 常驻服务），此时只能在主机上用命令设置。
   */
  auto_upgrade_remote?: boolean
  /** 这个 Agent 最近一次向 Hub 问「有没有新版本」的结果；还没问过则缺失。 */
  auto_check?: AutoCheckView
  /** 静默模式下 Agent 声明的「允许开始升级的时间段」（主机本地时间，HH:MM-HH:MM，可跨午夜）；没设则缺失。只供展示：是否在时间段内由 Agent 在本机判断。 */
  auto_window?: string
  /** 静默模式下最近一次升级请求得到的裁决（批准 / 没有签名 / 主机忙 …）；还没请求过则缺失。 */
  auto_grant?: AutoGrantView
  /**
   * 在线 Agent 声明的「设备日志读取」能力（#427；目前只有 Android App 里的 Agent）：缺失 = 不提供；off = 提供但设备所有者没有在手机上允许；
   * on = 已允许。只是提示：每次读取 Agent 仍重读手机上的开关，是否被拒绝以读取时的应答为准；开关只能在手机上改，Hub 无法替所有者打开。
   */
  log_read?: HostLogState
}

export type HostLogState = 'on' | 'off'

/** 设备日志的来源：device = App 自己的设备日志（生命周期、保活巡检、退出记录），agent = Agent 库的连接与会话日志。 */
export type HostLogSource = 'device' | 'agent'

/** 一次读取的结果：lines 按时间从旧到新；truncated = 比这些行更早的内容还有；at 是设备时钟的 Unix 毫秒。 */
export interface HostLogView {
  src: HostLogSource
  lines: string[]
  truncated: boolean
  at: number
}

export type AutoUpgradeMode = 'off' | 'notify' | 'silent'

/** 远程设置成功之后服务端返回的结果：mode 是 Agent 回执里本机生效的模式；gate 是服务端总闸此刻是否打开（关着时设为提示 / 静默的主机也不会有任何检查或升级）。 */
export interface AutoUpgradeSetResult {
  mode: AutoUpgradeMode
  gate: boolean
}

/** Hub 对一次检查的回答：disabled 总闸关着；not_allowed 本机没开启；up_to_date 已是最新；available 有新版本；unavailable 暂时没有适用的程序。 */
export type AutoCheckStatus = 'disabled' | 'not_allowed' | 'up_to_date' | 'available' | 'unavailable' | 'too_soon'

export interface AutoCheckView {
  /** Hub 受理这次检查的时间（ISO）。 */
  at: string
  status: AutoCheckStatus
  /** Hub 上最新的 Agent 版本（回答 available / up_to_date 时有）。 */
  version?: string
}

/**
 * Hub 对一次静默升级请求的裁决：granted 批准（Agent 马上去下载）；unsigned 这个版本没有发布签名；busy 有会损失的会话或别的升级在进行；
 * stale 请求的版本已不是最新（Agent 会重新检查）；其余同检查的回答。凭据（票据、校验值、签名）只在发给 Agent 的帧里，不在这个视图里。
 */
export type AutoGrantStatus = 'granted' | 'disabled' | 'not_allowed' | 'up_to_date' | 'stale' | 'unavailable' | 'unsigned' | 'busy' | 'too_soon'

export interface AutoGrantView {
  /** Hub 受理这次请求的时间（ISO）。 */
  at: string
  status: AutoGrantStatus
  /** 请求要升级到的版本。 */
  version?: string
}

export type UpgradeKind = 'older' | 'different' | 'changed'

export type WebUpgradeCap = 'on' | 'off'

/** 一次「一键升级」请求的状态：requested 已发出 → downloading 下载校验 → handoff 交给升级进程（Agent 即将重启）→ done / failed。 */
export type UpgradeJobState = 'requested' | 'downloading' | 'handoff' | 'done' | 'failed'

export interface UpgradeJobView {
  id: string
  state: UpgradeJobState
  /** 请求的来源：缺省 = 管理员在 Web 上点的一键升级；auto = 主机自己发起的静默自动升级。 */
  origin?: 'auto'
  /** 超过 5 分钟没有任何进展（仅对未结束的请求）。 */
  stalled?: boolean
  from: string
  to: string
  /** 失败时的稳定代码（not_allowed / checksum / signature / download / verify / handoff / apply / rolled_back …）与说明。 */
  code?: string
  detail?: string
  /** 新版本没有连上服务端，已经自动还原成旧版本。 */
  rolled_back?: boolean
  started_at: string
  updated_at: string
}

/** 主机本地记录的一次升级结果。 */
export interface UpgradeNoteView {
  outcome: 'ok' | 'rolled_back' | 'failed' | string
  from?: string
  to?: string
  /** 结果产生的 Unix 秒（主机时钟）。 */
  at?: number
  detail?: string
}

/** 升级会影响到的东西（服务端在需要确认时回报；界面也用主机数据自己算一份，在点击前就提醒）。 */
export interface WebUpgradeSessions {
  running: number
  attached: number
  alt: number
  model_running: number
  /** 会话由独立的守护进程持有：升级只重启 Agent，不会中断它们。 */
  persistent: boolean
}

/** 一台主机的升级窗口（默认 10 分钟，可延时、可提前结束；检测到升级完成后服务端自动关闭）。 */
export interface UpgradeWindowView {
  open: boolean
  /** 只对这台主机有效的升级票据（32 位十六进制），属于凭据：不要写进日志或转发给他人。 */
  ticket: string
  until: string
  remaining_seconds: number
  /** 开窗时这台主机的 Agent 版本；之后版本变了就说明升级完成。 */
  base_version?: string
}

export type HostKind = 'agent' | 'ssh'

/** 主机对新建模型授权的默认态。 */
export type HostDefault = 'allow' | 'deny'

/** 把一台主机写入模型令牌名单的结果：granted 是被改动的令牌名，full 是名单已满、无法写入的令牌数。 */
export interface HostGrantResult {
  granted: string[]
  full: number
}

/**
 * 删除主机并请求「同时卸载设备端」的结果：
 * requested 已向在线 Agent 下发（卸载在设备上异步完成）；offline 主机不在线，没法下发；
 * unsupported 在线但 Agent 不支持（旧版本 / 不是常驻服务 / 暂不支持的系统）；failed 下发时出错。
 */
export type UninstallOutcome = 'requested' | 'offline' | 'unsupported' | 'failed'

export interface SshStatus {
  enabled: boolean
  /** no_secret_key | weak_secret_key */
  reason?: string
  message?: string
  max_hosts: number
}

export interface SshView {
  address: string
  user: string
  /** password | key */
  auth: string
  key_type: string
  fingerprint: string
  /** mismatch：出现过主机密钥不一致，需要管理员核对指纹后重新确认。 */
  key_state?: string
  has_secret: boolean
  error?: string
  checked_at?: string
  ok_at?: string
  backend_enabled: boolean
  /** 经网关接入：网关主机的机器码；缺失表示 Hub 直连。两条路径的能力一致（人工终端、模型授权后执行命令、无文件传输），区别只在谁去连、会话与凭据放在哪。 */
  gateway?: string
  /** 网关此刻可用（在线、已开启 SSH 网关、会话守护进程就绪）。 */
  gateway_ready?: boolean
  /** 登录凭据只保存在网关自己的加密存储里（Hub 没有副本，也不需要 SSH 主密钥）；Hub 直连的主机缺失。 */
  cred_on_gateway?: boolean
  /** 已确认网关上没有这台主机的凭据（例如网关换了数据目录），需要管理员重新填写。 */
  cred_missing?: boolean
  /** 登记时探测不出 POSIX 环境（需要 sh 与 base64）：只能当人工终端用，模型用不了。 */
  term_only?: boolean
  /** 承载这台主机的网关在本机用 --deny-model-exec 一票否决了模型执行，服务端无法更改。 */
  gateway_denied?: boolean
}

export interface SshProbe {
  address: string
  key_type: string
  fingerprint: string
}

export interface SshTestResult {
  ok: boolean
  code?: string
  message?: string
  hostname?: string
  os?: string
  arch?: string
  user?: string
  home?: string
  latency_ms?: number
}

export type SshAuthType = 'password' | 'key'

export interface SshAddBody {
  remark?: string
  address: string
  user: string
  auth_type: SshAuthType
  password?: string
  private_key?: string
  passphrase?: string
  /** 管理员核对过的主机密钥指纹（SHA256:…）；服务端会重新探测并比对。 */
  fingerprint: string
  /** 新增主机时是否按默认态授予现有模型令牌（缺省 deny）。 */
  default_for_new_models?: HostDefault
  /** 经哪台网关主机接入（机器码）；缺省表示 Hub 直连。 */
  gateway?: string
}

export interface SshConnBody {
  address?: string
  user?: string
  auth_type?: SshAuthType
  password?: string
  private_key?: string
  passphrase?: string
  /** 改接路径：机器码 = 改经该网关；空字符串 = 改为 Hub 直连；缺省 = 不改。 */
  gateway?: string
}

export type ExecMode = '' | 'auto' | 'approve' | 'readonly'

/** 守护进程重启后报告的、已经不存在的会话。 */
export interface LostSession {
  sid: string
  name?: string
  cwd?: string
  created?: number
  /** host_reboot | holder_stopped | holder_exit */
  reason: string
  at?: number
}

/** 会话守护进程上报的执行环境（与服务端 termproto.ExecInfo 一致）；字段都是主机自报的，只当提示用。 */
export interface HolderExecInfo {
  /** 默认 shell 的名称：bash / sh / zsh / pwsh / powershell / cmd …（Windows 上依次选 pwsh、powershell、cmd）。 */
  shell?: string
  /** 账户家目录。 */
  home?: string
  /** 路径分隔符：/ 或 \。 */
  sep?: string
}

export interface HolderView {
  /** ready | unavailable */
  state: string
  persistent: boolean
  version?: string
  /** 守护进程的「Agent 侧代码指纹」（缺失 = 旧版本守护进程）；与主机的 agent_rev 比较，判断守护进程跑的是不是旧代码。 */
  rev?: string
  started?: number
  /** state=unavailable 时的原因：connecting | superseded | version | unreachable */
  reason?: string
  lost?: LostSession[]
  /** 本机用 --deny-model-exec 一票否决了模型执行（人工终端不受影响）。 */
  deny_exec?: boolean
  /** 守护进程上报的执行环境（默认 shell、家目录、路径分隔符）；缺失表示旧版本。启动器据此决定在这台主机上怎么拼「先进目录」的那一句。 */
  exec?: HolderExecInfo
  /** 守护进程具备的额外能力（例如 exec、ssh）；缺失表示旧版本。ssh = 这台主机是 SSH 网关。 */
  caps?: string[]
}

export interface PendingView {
  machine_code: string
  hostname: string
  os: string
  arch: string
  agent_version: string
  /** 运行环境（android = 跑在 Android App 里）与权限提供者：管理员核对机器码时多一条线索。 */
  env?: string
  prov?: string
  privilege: string
  kind: 'persistent' | 'temporary' | string
  ip: string
  first_seen: string
  last_seen: string
  online: boolean
  duplicate_name?: boolean
}

export interface HostsResponse {
  hosts: HostView[]
  pending: PendingView[]
  discovery: DiscoveryView
  /** 已归档的侧栏条目 key（人工会话「机器码:会话 ID」、模型线程「r:线程键」），按归档时间倒序。 */
  archived?: string[]
}

export interface UnlockResponse {
  token: string
  expires_at: string
  idle_seconds: number
  absolute_seconds: number
}

export interface AuditLog {
  id: number
  created_at: string
  event: string
  result: 'ok' | 'fail' | 'deny' | '' | string
  actor: string
  ip: string
  machine_code: string
  session_id: string
  detail: string
}

/** 已结束会话的索引（来自 Hub 数据库，不含终端内容）。 */
export interface HistoryEntry {
  sid: string
  machine_code: string
  name?: string
  shell?: string
  /** 会话创建时间（主机时钟的 Unix 秒）。 */
  started_at?: number
  ended_at?: string
  /** exit | killed | gone | host_reboot | holder_stopped | holder_exit | idle_ttl | policy … */
  ended_reason?: string
  exit_code?: number
  rec?: RecState | string
  rec_bytes?: number
  rec_first?: number
  rec_last?: number
  rec_gap?: boolean
  /** 主机报告这个会话的记录已不存在（过期或被清理）。 */
  rec_purged?: boolean
}

export interface RecordInfoResponse {
  online: boolean
  index: HistoryEntry | null
  /** 在线时才有：主机端记录描述（见 lib/terminal/record 的 parseRecInfo）。 */
  info?: unknown
}

/** 一页记录内容：原始事件字节 + 续读游标。 */
export interface RecordPage {
  data: Uint8Array
  seg: number
  off: number
  nextSeg: number
  nextOff: number
  eof: boolean
  skipped: boolean
}

export interface TicketResponse {
  ticket: string
  expires_in: number
  ws_path: string
  protocols: string[]
}

// ---------- 模型执行 ----------

export type RunState = 'awaiting_approval' | 'running' | 'succeeded' | 'failed' | 'timeout' | 'cancelled' | 'rejected' | 'denied' | 'lost'

/** 一次模型运行（对应 Hub 的 terminal_runs 行；命令是脱敏副本，预览有长度上限）。 */
export interface RunView {
  run_id: string
  thread_key: string
  actor_kind: 'model' | 'human' | 'system' | string
  credential_id: number
  credential_name: string
  client_name?: string
  remote_ip?: string
  origin_host?: string
  workflow_id?: string
  thread?: string
  project_directory?: string
  description?: string
  target: string
  cwd?: string
  shell?: string
  command: string
  command_sha256?: string
  tools?: string
  state: RunState | string
  deny_reason?: string
  exit_code?: number
  signal?: string
  policy_mode?: string
  approved_by?: string
  approved_at?: string
  started_at?: string
  ended_at?: string
  duration_ms: number
  timeout_sec: number
  stdout_bytes: number
  stderr_bytes: number
  truncated: boolean
  middle_dropped_bytes: number
  preview_head?: string
  preview_tail?: string
  created_at: string
  updated_at: string
}

/** 模型线程的汇总（侧栏条目）。 */
export interface ThreadView {
  key: string
  target: string
  credential_id: number
  credential_name: string
  client_name?: string
  thread?: string
  workflow_id?: string
  total: number
  active: number
  awaiting: number
  first_at: string
  last_at: string
  last_run_id: string
  last_state: RunState | string
  last_title: string
}

export interface ExecStatus {
  enabled: boolean
  /** 文件能力（RELAYMESH_TERMINAL_FILES）是否在服务端开启。 */
  files_enabled?: boolean
  available: boolean
  reason?: string
  paused: boolean
  active: number
  awaiting: number
  subscribers: number
  retention_days: number
}

/** 一页完整输出（来自主机，原样；仅做 UTF-8 规整）。 */
export interface RunOutputPage {
  run_id: string
  stream: 'stdout' | 'stderr'
  offset: number
  next_offset: number
  total_bytes: number
  text: string
  eof: boolean
  running: boolean
  gap?: boolean
}

export type PauseScope = 'all' | 'host'

// ---------- Cursor SDK 的垫片与桥管理（#384 二期） ----------
// Hub 替你在主机上核对、安装、更新、回退官方 SDK 桥，并在需要时安装垫片本身；Cursor API Key 可以由 Hub 保管。
// 全部经 Hub 的执行通道（总闸、暂停、主机「模型访问」与执行模式照常生效）：读与核对登录即可；安装、回退、装垫片、保存设置、
// 设置 / 清除 Key 要「刚刚」重新输入过密码（unlock_fresh_required）。主机上回来的文字服务端都净化过，这里照常当文本显示即可。

/** 一台主机上垫片与桥的状态：ready 就绪；no_shim 缺垫片；shim_old 垫片太旧（没有 bridge 子命令）；no_bridge 缺桥；bridge_broken 桥不可用；unsupported 这类主机不支持一键管理；blocked 现在不能在这台主机上执行命令；pending 探测还在跑 / 等批准；error 没得到可用的结果；unknown 还没探测过。 */
export type SdkState = 'ready' | 'no_shim' | 'shim_old' | 'no_bridge' | 'bridge_broken' | 'unsupported' | 'blocked' | 'pending' | 'error' | 'unknown'

export interface SdkShimView {
  version: string
  os?: string
  arch?: string
  protocol?: string
  /** 垫片内置核对过的桥版本。 */
  verified_bridge?: string
  path?: string
  capabilities?: string[]
  /** 这个 Hub 自带的垫片版本；update_available 为真表示主机上的垫片比它旧。 */
  hub_version?: string
  update_available?: boolean
}

export interface SdkInstalledView {
  version: string
  current: boolean
  previous: boolean
  size?: number
  source?: string
  installed_at?: string
}

export interface SdkBridgeView {
  found: boolean
  /** flag | env | installed | path | none */
  source: string
  path?: string
  version?: string
  executable: boolean
  size?: number
  /** ok | mismatch | no_record | not_checked | not_installed */
  integrity?: string
  manifest_ok: boolean
  current?: string
  current_state?: string
  previous?: string
  previous_state?: string
  installed?: SdkInstalledView[]
}

/** 主机上 Cursor API Key 的就绪情况（只有「有没有」与来源，垫片从不输出值）。 */
export interface SdkHostKeyView {
  ready: boolean
  /** file | env | default-file | none */
  source?: string
  problem?: string
}

export interface SdkResources {
  max_runs: number
  slots_in_use: number
  rss_limit_mb: number
}

export interface SdkHazardView {
  code: string
  message: string
}

export interface SdkStatusView {
  state: SdkState
  /** 机器可读的细分原因：blocked 的闸门码、error / bridge_broken 的原因。 */
  reason?: string
  /** 一句人话。 */
  message: string
  /** 建议的下一步（人话）。 */
  next?: string
  /** Hub 得到这个结果的时间；还没探测过时没有。 */
  checked_at?: string
  /** 产生这个结果的那次运行（可以去 ExecMesh 的历史里看原始输出）。 */
  run_id?: string
  shim?: SdkShimView
  bridge?: SdkBridgeView
  key?: SdkHostKeyView
  resources?: SdkResources
  hazards?: SdkHazardView[]
}

export interface SdkProbeView {
  source: string
  ok: boolean
  latency_ms?: number
  size?: number
  message?: string
}

/** 「检查更新」的结果。 */
export interface SdkCheckView {
  platform?: string
  installed?: string
  latest: string
  update_available: boolean
  verified: boolean
  hash_sources?: string[]
  via?: string
  probe?: SdkProbeView[]
  message: string
}

export interface SdkSelfCheckView {
  bridge_version?: string
  protocol?: string
  start_ms?: number
}

export interface SdkInstallView {
  version: string
  previous?: string
  source?: string
  hash_sources?: string[]
  verified: boolean
  downloaded_bytes?: number
  elapsed_ms?: number
  selfcheck?: SdkSelfCheckView
}

export interface SdkRollbackView {
  from?: string
  to: string
  selfcheck?: SdkSelfCheckView
}

export interface SdkProgressView {
  phase?: string
  source?: string
  bytes: number
  total?: number
}

/** 一次操作的种类：status 是状态探测，其余是用户点的操作。 */
export type SdkJobKind = 'status' | 'check' | 'install' | 'rollback' | 'shim_install'
/** 任务状态：pending 在等批准；running 在主机上运行；succeeded 成功（含「已是最新，无需安装」）；failed 失败。 */
export type SdkJobState = 'pending' | 'running' | 'succeeded' | 'failed'

/** 一次操作的进展与结果。 */
export interface SdkJobView {
  id: string
  kind: SdkJobKind
  state: SdkJobState
  run_id?: string
  started_at: string
  finished_at?: string
  phase?: string
  message: string
  next?: string
  /** 失败时稳定的错误码（垫片的 no_network / hash_mismatch…，或 Hub 的 run_denied / run_timeout…）。 */
  code?: string
  progress?: SdkProgressView
  check?: SdkCheckView
  install?: SdkInstallView
  rollback?: SdkRollbackView
}

/** 「安装 / 更新垫片」这个动作现在能不能用。 */
export interface SdkShimInstallView {
  available: boolean
  hub_version: string
  reason?: string
}

/** SDK 页上一台主机的全部内容。 */
export interface SdkHostView {
  machine_code: string
  name: string
  os?: string
  arch?: string
  online: boolean
  /** 执行模式：auto 自动执行；approve 每条命令都要在 ExecMesh 里批准（安装 / 回退 / 核对都会停在「等批准」）；readonly 只读（不能在这台主机上写文件）。 */
  mode: 'auto' | 'approve' | 'readonly' | string
  /** 管理命令使用的垫片路径：这台主机上第一条 SDK 预设里写的，没有预设用约定位置。 */
  bin: string
  /** 这台主机上的 SDK 预设个数。 */
  presets: number
  status: SdkStatusView
  /** 最近一次「检查更新」的结果。 */
  check?: SdkCheckView
  /** 进行中的操作，或最近一次结束的操作（Hub 保留 30 分钟）。 */
  job?: SdkJobView
  /** 为真表示这次手动刷新被节流（同一台主机 10 秒内只认一次），返回的是缓存。 */
  throttled?: boolean
  shim_install: SdkShimInstallView
}

export interface SdkHostsResponse {
  hosts: SdkHostView[]
  hub: { shim_version: string; shim_dist: boolean }
}

/**
 * 「会话」栏（#406）的状态：ok 主机上的列表拿到了；idle 主机是「需批准」模式、还没查（点刷新发起）；loading 查询正在主机上跑；
 * pending 查询在等人批准；failed 查询失败（code / message / next 说明原因）；blocked 现在不能在这台主机上执行命令；
 * unsupported 这类主机不支持一键管理；no_shim 主机上没有垫片；shim_old 垫片太旧、还不会列出会话；busy 主机上正在装 / 回退 / 更新；
 * no_preset 这个工作流在这台主机上没有 SDK 预设（不知道该查哪个目录）。以后 Hub 加了新状态时原样显示，不当成错误。
 */
export type SdkSessionsState = 'ok' | 'idle' | 'loading' | 'pending' | 'failed' | 'blocked' | 'unsupported' | 'no_shim' | 'shim_old' | 'busy' | 'no_preset'

/** 一条 SDK 预设在「会话」栏里的样子：下次运行会怎样接对话。 */
export interface SdkSessionPresetView {
  id: string
  name: string
  /** resume 指定会话 / new 新会话 / continue 最近会话。 */
  mode: 'resume' | 'new' | 'continue' | string
  /** resume 下次要接的对话：预设里固定的，或这个工作流里 SDK 记着的；还不知道时没有（problem 说明）。 */
  conversation_id?: string
  /** 为真表示 conversation_id 是预设里固定的编号（不是 Hub 记着的）。 */
  pinned?: boolean
  /** 只用于 continue：按主机上的列表，垫片会接最近一个没归档的；没拿到列表或列表里没有时没有。 */
  next_conversation_id?: string
  /** 这条预设此刻没法按这个方式运行的原因。 */
  problem?: string
}

/** 表里的一行：一个 SDK 会话。 */
export interface SdkSessionItemView {
  id: string
  name?: string
  /** 主机报的最近使用时间。 */
  last_modified?: string
  created_at?: string
  archived?: boolean
  /** host 只在主机的列表里 / hub 只在 Hub 的记录里 / both 两边都有。 */
  source: 'host' | 'hub' | 'both' | string
  /** Hub 最近一次用它跑过的时间。 */
  hub_used_at?: string
  /** 为真表示它是这个工作流现在记着的 SDK 对话。 */
  remembered?: boolean
  /** 「下次接着它」的预设名字。 */
  next_for?: string[]
  /** 为真表示 Hub 记着它，但主机的列表里没有（只在列表完整时才会这样说）。 */
  missing?: boolean
}

export interface SdkSessionsView {
  state: SdkSessionsState
  /** 机器可读的原因（failed 时是垫片或 Hub 的稳定错误码；blocked 时是闸门码）。 */
  code?: string
  message?: string
  next?: string
  machine_code: string
  workflow_id?: string
  /** 这次查询的工作目录；dirs 是这台主机上（这个工作流的）SDK 预设用到的全部目录，多于一个时让人选。 */
  dir?: string
  dirs: string[]
  presets: SdkSessionPresetView[]
  sessions: SdkSessionItemView[]
  /** 为真表示主机上的会话列表拿到了（本次或缓存）；只有为真，「主机上找不到」才说得出口。 */
  host_listed: boolean
  /** 为真表示主机上的会话比列表多（超过了一次查询的条数 / 体积上限）。 */
  truncated?: boolean
  /** 这份主机列表（或失败结论）的取得时间；run_id 是产生它的那次运行（可以去 ExecMesh 的历史里看原始输出）。 */
  checked_at?: string
  run_id?: string
  /** 为真表示回的是缓存；throttled 为真表示这次手动刷新被节流（同一目录 10 秒内只认一次）。 */
  cached?: boolean
  throttled?: boolean
}

export interface SdkMirrorView {
  name: string
  /** scheme://域名，从不含前缀本身（可能带令牌）。 */
  origin: string
  /** 前缀里还有路径（读接口只说有没有）。 */
  has_path: boolean
}

export type SdkDetect = 'auto' | 'off'

export interface SdkSettingsView {
  mirrors: SdkMirrorView[]
  /** 自动检测：auto（默认）每 10 分钟扫一次、对有 SDK 预设的在线主机每天只读核对一次，并在打开页面时核对；off 都不做，只有点「核对」才执行。 */
  detect: SdkDetect
  /** SDK 设置里填的主机访问地址（可空；空 = 用环境变量或设置页的「对外地址」）。 */
  hub_url: string
}

/** 主机访问这个 Hub 用的地址：地址只来自配置，绝不按请求头推导。 */
export interface SdkHubAddr {
  url?: string
  /** settings = SDK 设置里填的；env = 环境变量 RELAYMESH_PUBLIC_URL；oauth = 设置页的「对外地址」；none = 都没有（或填的不合法）。 */
  source: 'settings' | 'env' | 'oauth' | 'none'
  /** 地址合法，可以用来给主机装垫片。 */
  install_ok: boolean
  /** 可以用来送 Key 票据：https，或环回地址上的 http。 */
  ticket_ok: boolean
  /** 一句人话：没配置、配错了、或只能装垫片不能送 Key 时的原因与下一步。 */
  note?: string
}

/** Hub 保管的 Cursor API Key 的状态：永远没有 Key 本身，也没有它的任何片段。 */
export interface SdkHubKeyView {
  set: boolean
  saved_at?: string
  /** 保存的 Key 现在解得开（主密钥文件丢了或被换过就解不开，要重新设置一次）；只在 set 时有意义。 */
  readable: boolean
  /** 这个 Hub 有地方放主密钥（持久的数据目录）；为 false 时「设置」会被拒绝。 */
  vault_ok: boolean
}

/** GET / PUT /terminal/sdk/settings 与设置 / 清除 Key 的统一回复。 */
export interface SdkSettingsBody {
  settings: SdkSettingsView
  hub: SdkHubAddr
  limits: { max_mirrors: number }
  key: SdkHubKeyView
}

/** 保存设置：每一项都可以省略（省略 = 这一项不动）。镜像不写 prefix = 保留这个名字原来的前缀。 */
export interface SdkSettingsPatch {
  mirrors?: { name: string; prefix?: string }[]
  detect?: SdkDetect
  hub_url?: string
}

// ---------- 错误 ----------

/** 终端 REST 失败的统一形态：code 是 Hub 返回的稳定错误码，status 为 0 表示没有拿到响应。 */
export class TerminalApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
    readonly code: string,
    readonly data: Record<string, unknown> = {},
  ) {
    super(message)
    this.name = 'TerminalApiError'
  }
}

export function toApiError(e: unknown): TerminalApiError {
  if (e instanceof TerminalApiError) return e
  const ax = e as { response?: { status?: number; data?: Record<string, unknown> }; message?: string; code?: string } | null
  const res = ax?.response
  if (res) {
    const data = (res.data && typeof res.data === 'object' ? res.data : {}) as Record<string, unknown>
    const code = typeof data.code === 'string' ? data.code : ''
    const msg = typeof data.error === 'string' && data.error ? data.error : `请求失败（HTTP ${res.status ?? 0}）`
    return new TerminalApiError(msg, res.status ?? 0, code, data)
  }
  const timeout = ax?.code === 'ECONNABORTED'
  return new TerminalApiError(timeout ? '请求超时，请稍后重试' : '无法连接到服务端，请检查网络', 0, timeout ? 'timeout' : 'network')
}

/** 用户在解锁对话框里取消时抛出；带 cancelled 标记，连接层据此判断「不是故障，需要人工处理」。 */
export class UnlockCancelled extends Error {
  readonly cancelled = true
  readonly code = 'unlock_required'
  constructor() {
    super('已取消解锁')
    this.name = 'UnlockCancelled'
  }
}

// ---------- 请求 ----------

const enc = encodeURIComponent

/** 启用主机的请求体：两个字段都缺省时不发请求体（服务端据此保持原备注与默认态）。 */
function enableBody(remark?: string, defaultForNewModels?: HostDefault): { remark?: string; default_for_new_models?: HostDefault } | undefined {
  const body: { remark?: string; default_for_new_models?: HostDefault } = {}
  if (remark !== undefined) body.remark = remark
  if (defaultForNewModels !== undefined) body.default_for_new_models = defaultForNewModels
  return Object.keys(body).length ? body : undefined
}

async function call<T>(p: Promise<{ data: T }>): Promise<T> {
  try {
    return (await p).data
  } catch (e) {
    throw toApiError(e)
  }
}

/** GUI 动作（探查 / 发送）要等主机上的 Agent 操作 Cursor 窗口：Hub 最多等 60 秒，这里比它多留一点，让 Hub 的「没有应答」结论能作为正常回复到达，而不是先被浏览器超时打断。 */
const GUI_TIMEOUT_MS = 75_000
/** SDK 桥管理：Hub 同步等主机的结果最多 25 秒（核对 / 状态探测），没完成就回「进行中」；这里留出余量，别让浏览器先超时（默认 15 秒不够）。 */
const SDK_TIMEOUT_MS = 40_000

/**
 * 记录读取要穿过 Hub 读主机的磁盘，主机端同时只服务 2 个读取。按主机排队，并在「主机正忙」时退避重试，
 * 这样几个回放标签同时加载（刷新、主机重新上线）时只是稍慢，不会互相挤出错误。
 */
const recordGate = new ReadGate({ isBusy: e => (e as { code?: string } | null)?.code === 'busy' })

export const terminalApi = {
  status: () => call(api.get<TerminalStatus>('/terminal/status')),

  /** 宽度保持：0 关闭，否则固定为该列数。只影响浏览器怎么上报终端尺寸，登录即可。 */
  setDisplayPrefs: (fixedCols: number) =>
    call(api.put<{ prefs: TerminalPrefsView }>('/terminal/prefs/display', { fixed_cols: fixedCols })),
  /** 终端限高：0 不按行数限制，否则每个会话至少保留最近这么多行，更早的滚动丢弃。会让主机丢弃旧内容，需要解锁（并写审计）。 */
  setRetentionPrefs: (recordMaxLines: number) =>
    call(api.put<{ prefs: TerminalPrefsView }>('/terminal/prefs/retention', { record_max_lines: recordMaxLines })),
  /** Agent 自动升级总闸（默认关）。它只是让 Hub 肯回答「有没有新版本」，真正要不要升级由主机所有者在本机决定；改动需要解锁并写审计。 */
  setAutoUpgradePrefs: (enabled: boolean) =>
    call(api.put<{ prefs: TerminalPrefsView }>('/terminal/prefs/auto-upgrade', { enabled })),
  /**
   * 「运行频率限额」小节的六项（#385）：管理 Agent 经 MCP 运行预设时的四道刹车，加 GUI 唤醒每日次数与自动续跑次数。
   * 每项三态（不写 = 不改 / null = 恢复默认 / 整数 = 设置），任何一项越界整个请求被拒（400 bad_prefs）；
   * 对下一次调用立刻生效；需要刚刚解锁，有变化才写审计。
   */
  setAgentRunLimits: (patch: AgentRunLimitsPatch) =>
    call(api.put<{ prefs: TerminalPrefsView }>('/terminal/prefs/agent-run-limits', patch)),

  /**
   * 修改终端记录与模型运行记录的保留天数（#363；需要解锁并写审计）。字段没写 = 不改，null = 恢复默认，数字 = 设置
   * （record_days 里 0 = 不额外限制）。模型运行记录改短且会让现有的已结束记录进入清理范围时，服务端回 409 prune_confirm_required
   * （带 would_delete 等），带着同样的条数放进 confirm_prune 再发一次才会保存并清理。
   */
  setRetentionDays: (body: { record_days?: number | null; run_days?: number | null; confirm_prune?: number }) =>
    call(api.put<RetentionSaveResult>('/terminal/prefs/retention-days', body)),
  /** 记录加密开关（#363；需要解锁并写审计）：true 开启、false 关闭（旧记录仍能读）、null 恢复为环境变量的默认。没有可用密钥时开启回 409 key_unavailable。 */
  setRecordEncrypt: (enabled: boolean | null) =>
    call(api.put<RetentionSaveResult>('/terminal/prefs/record-encrypt', { enabled })),
  /** 预览「清理 N 天前已结束的模型运行记录」会删掉什么（只读；需要解锁）。 */
  previewRunPrune: (olderThanDays: number) =>
    call(api.get<PrunePreview>('/terminal/run-records/prune-preview', { params: { older_than_days: olderThanDays } })),
  /** 带着预览的截止时间与条数确认清理（需要解锁并写审计）；条数对不上回 409 prune_changed，一条都不删。 */
  pruneRuns: (cutoff: string, expectCount: number) =>
    call(api.post<{ deleted: number; run_storage: RunStorageView }>('/terminal/run-records/prune', { cutoff, expect_count: expectCount })),

  /**
   * 新建或覆盖一条「非交互续聊」预设（编号由界面生成）。预设决定人点「运行」之后会运行什么，所以和运行一样需要解锁。
   * 命令内容不进审计。保存是整条覆盖：kind / run 必须带回去（服务端不再接受交互式预设：缺省 kind 一律 400 launcher_interactive_retired）。
   */
  saveLauncher: (l: TerminalLauncher) =>
    call(api.put<{ prefs: TerminalPrefsView }>(`/terminal/launchers/${enc(l.id)}`, {
      name: l.name, host: l.host, dir: l.dir ?? '', kind: l.kind ?? '', run: l.run ?? null,
    })),
  /** 删除一条预设；它已经不在了（别处删过）服务端回 404 launcher_not_found。 */
  deleteLauncher: (id: string) => call(api.delete<{ prefs: TerminalPrefsView }>(`/terminal/launchers/${enc(id)}`)),

  /**
   * 运行一次「非交互续聊」预设（#126）：服务端经主机的执行通道提交一次 `agent -p --resume …`，不开终端。
   * 要求刚刚解锁（它会让主机运行命令）；预设不存在 404 launcher_not_found，不是续聊预设 409 not_headless，
   * 其余前置条件不满足（主机离线、对话还在运行、上一次还没跑完……）回 409 + 可读原因，不会产生运行记录。
   */
  runLauncher: (id: string) => call(api.post<{ run: LauncherRunPlan }>(`/terminal/launchers/${enc(id)}/run`)),
  /**
   * 各「非交互续聊」预设最近一次运行的现状（登录即可读；从没运行过的预设没有条目），以及不属于任何预设的非交互运行（others，#147）。
   * 旧版 Hub 没有这个接口（404）；有接口但还没有 others 的版本不带这个字段。
   */
  launcherRuns: () => call(api.get<{ runs: Record<string, LauncherRunView>; others?: LauncherOtherRun[] }>('/terminal/launchers/runs')),
  /**
   * SDK 预设的资源占用曲线（#401；登录即可读）：view = 3h / 24h / 7d。Hub 按分钟存 7 天（内存峰值与平均、进程数、CPU），
   * 读取时聚合成不超过 180 / 288 / 336 个点；预设不存在 404 launcher_not_found，view 不认识 400 bad_view；旧版 Hub 没有这个接口（404）。
   */
  launcherCurve: (id: string, view: CurveViewId) =>
    call(api.get<LauncherCurve>(`/terminal/launchers/${enc(id)}/curve`, { params: { view } })),
  /**
   * 预设表单的命令预览（#435；登录即可，只读）：按表单里填的主机、目录与运行选项，由服务端拼出点「运行」时会执行的那一行命令
   * （与真正的运行共用同一套校验与拼装）。草稿不完整也不报错：拼不出来时 problems 说明原因。旧版 Hub 没有这个接口（404）。
   */
  launcherPreview: (body: LauncherPreviewRequest) =>
    call(api.post<{ preview: LauncherCommandPreview }>('/terminal/launchers/preview', body)),
  /**
   * 取消一次排期中的自动续跑（#151）；runId 是出事的那次运行。取消只会让系统少做一件事：登录即可，不需要解锁。
   * 已经开跑、已经作废或你取消过的回 409 not_pending。
   */
  cancelAutoResume: (runId: string) => call(api.post<{ ok: boolean }>(`/terminal/launchers/runs/${enc(runId)}/auto/cancel`)),

  /**
   * 这个会话对应的非交互续聊预设（#140）：会话页底部「运行」按钮与启动器「本项目」标签用它。
   * 只读：登录即可，不产生运行记录；真正运行走 runLauncher（要刚刚解锁）。旧版 Hub 没有这个接口（404）。
   */
  sessionLaunchers: (workflowId: string) =>
    call(api.get<{ session: SessionLaunchersView }>('/terminal/launchers/for-session', { params: { workflow_id: workflowId } })),

  /**
   * 「启用 Agent」的只读预览（#176 第三期）：按弹窗里填的选项算出会在哪台主机、哪个目录新开对话、拼出的命令是什么、
   * 现在能不能点「启用并运行」与不能的原因。登录即可，不产生记录。旧版 Hub 没有这个接口（404）。
   */
  sessionEnablePreview: (body: SessionEnableRequest) =>
    call(api.post<{ preview: SessionEnablePreview }>('/terminal/session-enable/preview', body)),
  /**
   * 启用 Agent：为这个「待接入」的会话建（或复用）一条非交互续聊预设并运行它——在主机上无人值守地新开一个 Cursor CLI 对话，
   * 智能体带着工作流编号接入。要求刚刚解锁（它会让主机运行命令）；不是待接入 409 not_pending，已有智能体在运行 409 conversation_live，
   * 上一次还没结束 409 run_active，预设满了 409 launcher_limit，其余前置条件不满足回 409/400 + 可读原因，不会留下半成品预设。
   */
  sessionEnable: (body: SessionEnableRequest) => call(api.post<SessionEnableResult>('/terminal/session-enable', body)),

  /** GUI 唤醒的整份目标配置（登录即可；没配过是空列表）与上限。 */
  guiWakeTargets: () => call(api.get<GuiWakeTargetsResponse>('/terminal/gui-wake/targets')),
  /** 整份覆盖目标配置（需要刚刚解锁）；写法不对 400 bad_targets，原因可以直接展示。 */
  saveGuiWakeTargets: (cfg: GuiWakeConfig) => call(api.put<{ config: GuiWakeConfig }>('/terminal/gui-wake/targets', cfg)),
  /** 只读预览（登录即可）：不碰主机、不产生记录。 */
  guiWakePreview: (body: GuiWakeRequest) => call(api.post<{ preview: GuiWakePreview }>('/terminal/gui-wake/preview', body)),
  /**
   * 只读探查：让主机读一遍 Cursor 窗口的快照（不输入、不点击；登录即可）。
   * 给了 repo（侧栏仓库分组编号）就在结果里附上 readiness：在这个仓库下新建会话的就绪度；repo 与 conv 不能同时给（就绪度要看整个窗口）。
   */
  guiWakeProbe: (body: { host: string; conv?: string; repo?: string }) =>
    call(api.post<{ result: GuiWakeResult }>('/terminal/gui-wake/probe', body, { timeout: GUI_TIMEOUT_MS })),
  /**
   * 发送一次（续聊或新开会话，需要刚刚解锁）：请求已经交给主机就一律 200 + result，调用方必须看 result.outcome；
   * 前置检查不通过（什么都没发生）才是 4xx + {error, code}。
   */
  guiWakeRun: (body: GuiWakeRequest) => call(api.post<{ result: GuiWakeResult }>('/terminal/gui-wake/run', body, { timeout: GUI_TIMEOUT_MS })),

  // ---- Cursor SDK 的垫片与桥管理（#384 二期） ----
  /** 所有已启用主机的卡片：只看 Hub 的缓存，不在任何主机上执行命令（登录即可）。 */
  sdkHosts: () => call(api.get<SdkHostsResponse>('/terminal/sdk/hosts')),
  /**
   * 一台主机的卡片：缓存过期时 Hub 会在主机上执行一次只读核对（最多等 20 秒，没完成就是 pending，轮询即可）；
   * refresh=true 无视缓存（同一台主机 10 秒内只认一次，被节流时 throttled 为真）。「自动检测」关着时打开页面只给缓存，refresh 照常执行。
   */
  sdkHost: (code: string, refresh = false) =>
    call(api.get<{ host: SdkHostView }>(`/terminal/sdk/hosts/${enc(code)}${refresh ? '?refresh=1' : ''}`, { timeout: SDK_TIMEOUT_MS })),
  /**
   * 「会话」栏（只读，登录即可）：这台主机上某个 SDK 预设工作目录里的 SDK 会话，并上 Hub 记得的会话与各预设「下次接哪个」。
   * 缓存过期时 Hub 在主机上执行一次只读查询（最多等 25 秒，没完成就是 loading / pending，轮询即可）；
   * refresh 无视缓存（同一目录 10 秒内只认一次，被节流时 throttled 为真；「需批准」的主机只有它才会发起查询）。
   * 「现在查不了」的各种情形都是 200 加对应的 state；dir 必须是这台主机上某个 SDK 预设的工作目录，否则 400 bad_dir。
   */
  sdkSessions: (code: string, q: { workflow?: string; dir?: string; refresh?: boolean } = {}) => {
    const p = new URLSearchParams()
    if (q.workflow) p.set('workflow', q.workflow)
    if (q.dir) p.set('dir', q.dir)
    if (q.refresh) p.set('refresh', '1')
    const qs = p.toString()
    return call(api.get<{ sessions: SdkSessionsView }>(`/terminal/sdk/hosts/${enc(code)}/sessions${qs ? `?${qs}` : ''}`, { timeout: SDK_TIMEOUT_MS }))
  },
  /** 检查桥的最新版本（只读，登录即可）；probe 再顺带测一遍各下载源。200 = 已完成，202 = 还在进行（轮询主机卡片）。 */
  sdkCheck: (code: string, probe = false) =>
    call(api.post<{ job: SdkJobView }>(`/terminal/sdk/hosts/${enc(code)}/check`, probe ? { probe: true } : undefined, { timeout: SDK_TIMEOUT_MS })),
  /** 安装 / 更新官方桥（需要刚刚解锁）：不给 version = 最新，不给 source = 自动选源。同一台主机同时只有一个操作（409 sdk_busy）。 */
  sdkInstall: (code: string, body?: { version?: string; source?: string }) =>
    call(api.post<{ job: SdkJobView }>(`/terminal/sdk/hosts/${enc(code)}/install`, body, { timeout: SDK_TIMEOUT_MS })),
  /** 把桥回退到上一个版本（需要刚刚解锁）。 */
  sdkRollback: (code: string) => call(api.post<{ job: SdkJobView }>(`/terminal/sdk/hosts/${enc(code)}/rollback`, undefined, { timeout: SDK_TIMEOUT_MS })),
  /** 从 Hub 给主机安装 / 更新垫片本身（需要刚刚解锁；要先有 Hub 对外地址，否则 409 hub_url_missing）。 */
  sdkShimInstall: (code: string) => call(api.post<{ job: SdkJobView }>(`/terminal/sdk/hosts/${enc(code)}/shim-install`, undefined, { timeout: SDK_TIMEOUT_MS })),
  /** 设置（镜像、自动检测、Hub 地址）、生效的 Hub 地址、上限与 Hub 保管的 Key 的状态（登录即可；镜像前缀与 Key 都不回显）。 */
  sdkSettings: () => call(api.get<SdkSettingsBody>('/terminal/sdk/settings')),
  /** 保存设置（需要刚刚解锁）：省略的项不动；校验失败 400 且什么都不改，原因可以直接展示。 */
  saveSdkSettings: (patch: SdkSettingsPatch) => call(api.put<SdkSettingsBody>('/terminal/sdk/settings', patch)),
  /** 保存 / 替换 Hub 保管的 Key（需要刚刚解锁）；回复里只有状态，没有 Key。 */
  setSdkKey: (key: string) => call(api.put<SdkSettingsBody>('/terminal/sdk/key', { key })),
  /** 清除 Hub 保管的 Key（需要刚刚解锁）；没保存过也算成功，尚未兑换的票据一并作废。 */
  clearSdkKey: () => call(api.delete<SdkSettingsBody>('/terminal/sdk/key')),

  unlock: (password: string) => call(api.post<UnlockResponse>('/terminal/unlock', { password })),
  lock: () => call(api.post<{ ok: boolean }>('/terminal/lock')),
  keepalive: () => call(api.post<{ remaining_seconds: number }>('/terminal/unlock/keepalive')),

  hosts: () => call(api.get<HostsResponse>('/terminal/hosts')),
  setRemark: (code: string, remark: string) => call(api.post<{ ok: boolean }>(`/terminal/hosts/${enc(code)}/remark`, { remark })),
  /** defaultForNewModels 只在新增主机（待启用条目首次启用）时生效；响应的 grant 说明授予了哪些模型令牌。 */
  enable: (code: string, remark?: string, defaultForNewModels?: HostDefault) =>
    call(api.post<{ host: HostView; grant?: HostGrantResult }>(`/terminal/hosts/${enc(code)}/enable`, enableBody(remark, defaultForNewModels))),
  ignore: (code: string) => call(api.post<{ ok: boolean }>(`/terminal/hosts/${enc(code)}/ignore`)),
  unignore: (code: string) => call(api.post<{ ok: boolean }>(`/terminal/hosts/${enc(code)}/unignore`)),
  disable: (code: string) => call(api.post<{ ok: boolean }>(`/terminal/hosts/${enc(code)}/disable`)),
  /** uninstall=true：同时请求在线的 Agent 卸载自己；响应里的 uninstall 说明设备上到底发生了什么。 */
  remove: (code: string, opts?: { uninstall?: boolean }) =>
    call(api.delete<{ ok: boolean; uninstall?: UninstallOutcome }>(`/terminal/hosts/${enc(code)}${opts?.uninstall ? '?uninstall=1' : ''}`)),

  /**
   * 打开发现窗口。extend=true 表示「续期」：在剩余时间上累加（窗口没开着时等同于打开），
   * 不带它则是重新计时，且会让之前签发的安装命令失效。
   */
  openDiscovery: (minutes?: number, extend?: boolean) => {
    const body: { minutes?: number; extend?: boolean } = {}
    if (minutes) body.minutes = minutes
    if (extend) body.extend = true
    return call(api.post<{ discovery: DiscoveryView }>('/terminal/discovery', Object.keys(body).length ? body : undefined))
  },
  closeDiscovery: () => call(api.delete<{ discovery: DiscoveryView }>('/terminal/discovery')),

  /** 开启一台主机的升级窗口（默认 10 分钟）；extend=true 是「延时」：在剩余时间上累加，已签发的升级命令继续有效。 */
  openUpgradeWindow: (code: string, minutes?: number, extend?: boolean) => {
    const body: { minutes?: number; extend?: boolean } = {}
    if (minutes) body.minutes = minutes
    if (extend) body.extend = true
    return call(api.post<{ upgrade_window: UpgradeWindowView }>(`/terminal/hosts/${enc(code)}/upgrade-window`, Object.keys(body).length ? body : undefined))
  },
  /** 提前结束升级窗口：票据立刻失效。 */
  closeUpgradeWindow: (code: string) => call(api.delete<{ upgrade_window: null }>(`/terminal/hosts/${enc(code)}/upgrade-window`)),
  /**
   * 请这台主机的 Agent 自己升级到服务端自带的版本（需要 Agent 在线、主机所有者已在本机允许）。
   * 有正在运行的会话或模型运行时服务端先回 409 sessions_active（data.sessions 是摘要），带上 confirmSessions 才会继续。
   */
  webUpgrade: (code: string, confirmSessions = false) =>
    call(api.post<{ upgrade_job: UpgradeJobView }>(`/terminal/hosts/${enc(code)}/web-upgrade`, confirmSessions ? { confirm_sessions: true } : undefined)),
  /**
   * 请这台主机的 Agent 把自动升级模式设为 off / notify / silent（#362；需要 Agent 在线且声明了 auto_upgrade_remote）。
   * 只改「模式」：时间段、信任公钥、空闲条件仍只能在主机上改。服务端等 Agent 的回执（最多约 10 秒）；
   * Agent 拒绝时回 409 refused，data.reason 是它的原因代码（no_keys / broken_file / broken_config / …），data.mode 是仍然生效的模式。
   */
  setAutoUpgrade: (code: string, mode: AutoUpgradeMode) =>
    call(api.post<{ auto_upgrade: AutoUpgradeSetResult }>(`/terminal/hosts/${enc(code)}/auto-upgrade`, { mode })),

  /** 归档 / 取消归档侧栏条目（服务端保存，多台设备共享；会话本身不受影响）。 */
  archive: (keys: string[], archived: boolean) => call(api.post<{ ok: boolean; changed: number }>('/terminal/archive', { keys, archived })),

  /**
   * 忽略主机页「有会话已不存在」的提示：Hub 记住，守护进程之后再报同样的丢失也不会回来；
   * 不删除任何会话记录，不要求主机在线。all=true 忽略这台主机当前显示的全部提示。
   */
  dismissLost: (code: string, body: { sids?: string[]; all?: boolean }) =>
    call(api.post<{ ok: boolean; changed: number }>(`/terminal/hosts/${enc(code)}/lost/dismiss`, body)),

  sessions: (code: string) => call(api.get<{ online: boolean; sessions: SessionInfo[] }>(`/terminal/hosts/${enc(code)}/sessions`)),
  /** 读取设备端日志最近的若干行（#427）：Hub 最多等主机 15 秒，这里多留一点，让「主机没有及时返回」作为正常回复到达。 */
  hostLogs: (code: string, src: HostLogSource, max?: number) =>
    call(api.get<HostLogView>(`/terminal/hosts/${enc(code)}/logs`, { params: { src, max }, timeout: 20_000 })),
  openSession: (
    code: string,
    body: { name?: string; rows?: number; cols?: number; incognito?: boolean; idle_seconds?: number; cwd?: string; ssh_target?: string },
    // 超时按目标区分：本机 shell 要给手机主机的额外等待留出余量，SSH 要等网关拨号 + 认证（见 openSessionTimeoutMs）。
  ) => call(api.post<{ session: SessionInfo }>(`/terminal/hosts/${enc(code)}/sessions`, body, { timeout: openSessionTimeoutMs(body) })),
  /** 修改主机默认的会话生命周期（0 = 空闲不回收）；只影响没有单独设置的会话。 */
  setHostLifecycle: (code: string, idleSeconds: number) =>
    call(api.post<{ host: HostView }>(`/terminal/hosts/${enc(code)}/lifecycle`, { idle_seconds: idleSeconds })),
  /** 修改一个会话自己的生命周期：null = 改回沿用主机默认，0 = 空闲不回收。 */
  setSessionLifecycle: (code: string, sid: string, idleSeconds: number | null) =>
    call(api.post<{ ok: boolean }>(`/terminal/hosts/${enc(code)}/sessions/${enc(sid)}/lifecycle`, { idle_seconds: idleSeconds })),
  renameSession: (code: string, sid: string, name: string) =>
    call(api.post<{ ok: boolean }>(`/terminal/hosts/${enc(code)}/sessions/${enc(sid)}/name`, { name })),
  killSession: (code: string, sid: string) => call(api.post<{ ok: boolean }>(`/terminal/hosts/${enc(code)}/sessions/${enc(sid)}/kill`)),
  ticket: (code: string, sid: string, body: { since: number; rows: number; cols: number; tail_lines?: number }) =>
    call(api.post<TicketResponse>(`/terminal/hosts/${enc(code)}/sessions/${enc(sid)}/ticket`, body)),

  audit: (params: { limit?: number; before?: number } = {}) => call(api.get<{ logs: AuditLog[] }>('/terminal/audit', { params })),

  // ---------- 终端记录（内容在主机上，Hub 只转发） ----------
  history: (code: string) => call(api.get<{ online: boolean; sessions: HistoryEntry[] }>(`/terminal/hosts/${enc(code)}/history`)),
  recordInfo: (code: string, sid: string) =>
    recordGate.run(code, () => call(api.get<RecordInfoResponse>(`/terminal/hosts/${enc(code)}/sessions/${enc(sid)}/record`))),
  recordPage: (code: string, sid: string, opts: { seg?: number; off?: number; max?: number; download?: boolean; signal?: AbortSignal } = {}) =>
    recordGate.run(code, () => fetchRecordPage(code, sid, opts), opts.signal),
  setRecording: (code: string, off: boolean) => call(api.post<{ host: HostView }>(`/terminal/hosts/${enc(code)}/recording`, { off })),

  // ---------- 模型执行 ----------
  execStatus: () => call(api.get<ExecStatus>('/terminal/exec/status')),
  execThreads: (params: { target?: string; credential?: number; limit?: number } = {}) =>
    call(api.get<{ threads: ThreadView[] }>('/terminal/exec/threads', { params })),
  execRuns: (params: { thread?: string; target?: string; credential?: number; state?: string; before?: number; limit?: number } = {}) =>
    call(api.get<{ runs: RunView[]; cursor: number }>('/terminal/exec/runs', { params })),
  execRun: (id: string) => call(api.get<{ run: RunView }>(`/terminal/exec/runs/${enc(id)}`)),
  execCancel: (id: string) => call(api.post<{ run: RunView }>(`/terminal/exec/runs/${enc(id)}/cancel`)),
  execReject: (id: string) => call(api.post<{ run: RunView }>(`/terminal/exec/runs/${enc(id)}/reject`)),
  execApprove: (id: string) => call(api.post<{ run: RunView }>(`/terminal/exec/runs/${enc(id)}/approve`)),
  execOutput: (id: string, params: { stream: 'stdout' | 'stderr'; offset?: number; limit?: number }) =>
    call(api.get<RunOutputPage>(`/terminal/exec/runs/${enc(id)}/output`, { params })),
  execPause: (scope: PauseScope, machineCode?: string) => call(api.post<ExecStatus>('/terminal/exec/pause', { scope, machine_code: machineCode })),
  execResume: (scope: PauseScope, machineCode?: string) => call(api.post<ExecStatus>('/terminal/exec/resume', { scope, machine_code: machineCode })),
  setHostModel: (code: string, body: { allow_model?: boolean; exec_mode?: ExecMode | string; default_for_new_models?: HostDefault }) =>
    call(api.post<{ host: HostView }>(`/terminal/hosts/${enc(code)}/model`, body)),
  /** 预览「把这台主机授予现有模型令牌」会改动哪些令牌（只读；待启用的主机也可以预览）。 */
  grantModelsPreview: (code: string) => call(api.get<{ grant: HostGrantResult }>(`/terminal/hosts/${enc(code)}/grant-models`)),
  /** 把这台主机写入现有模型令牌的主机名单（只增不减；通配令牌与能力 URL 令牌不动）。 */
  grantModels: (code: string) => call(api.post<{ grant: HostGrantResult }>(`/terminal/hosts/${enc(code)}/grant-models`)),
  /** 授权 / 收回一把令牌使用一台临时主机（只放 Hub 内存，随主机消失；持久主机不走这里，需要解锁）。 */
  setTempModelToken: (code: string, credentialId: number, granted: boolean) =>
    call(api.put<{ host: HostView }>(`/terminal/hosts/${enc(code)}/model-tokens`, { credential_id: credentialId, granted })),

  // ---------- SSH 主机 ----------
  // 连接远端要等握手，超时给宽一些（服务端自己的拨号超时更短）。
  sshProbe: (address: string, gateway?: string) =>
    call(api.post<{ probe: SshProbe }>('/terminal/ssh/probe', { address, gateway: gateway || undefined }, { timeout: SSH_TIMEOUT_MS })),
  sshAdd: (body: SshAddBody) => call(api.post<{ host: HostView; grant?: HostGrantResult }>('/terminal/ssh/hosts', body, { timeout: SSH_TIMEOUT_MS })),
  sshTest: (code: string) => call(api.post<{ result: SshTestResult }>(`/terminal/hosts/${enc(code)}/ssh/test`, undefined, { timeout: SSH_TIMEOUT_MS })),
  sshProbeHost: (code: string) => call(api.post<{ probe: SshProbe }>(`/terminal/hosts/${enc(code)}/ssh/probe`, undefined, { timeout: SSH_TIMEOUT_MS })),
  sshUpdateConnection: (code: string, body: SshConnBody) =>
    call(api.post<{ host: HostView }>(`/terminal/hosts/${enc(code)}/ssh/connection`, body, { timeout: SSH_TIMEOUT_MS })),
  sshRekey: (code: string, fingerprint: string) =>
    call(api.post<{ host: HostView }>(`/terminal/hosts/${enc(code)}/ssh/rekey`, { fingerprint }, { timeout: SSH_TIMEOUT_MS })),
}

/** 读取一页记录。响应是二进制事件流，游标在响应头里；失败时 Hub 返回的 JSON 错误体同样要解出来。 */
async function fetchRecordPage(
  code: string,
  sid: string,
  opts: { seg?: number; off?: number; max?: number; download?: boolean; signal?: AbortSignal },
): Promise<RecordPage> {
  try {
    const res = await api.get<ArrayBuffer>(`/terminal/hosts/${enc(code)}/sessions/${enc(sid)}/record/data`, {
      params: { seg: opts.seg ?? 0, off: opts.off ?? 0, max: opts.max, purpose: opts.download ? 'download' : undefined },
      responseType: 'arraybuffer',
      signal: opts.signal,
      timeout: 30_000,
    })
    const h = res.headers
    const n = (name: string) => Number(h[name] ?? 0) || 0
    return {
      data: new Uint8Array(res.data),
      seg: n('x-rec-seg'),
      off: n('x-rec-off'),
      nextSeg: n('x-rec-next-seg'),
      nextOff: n('x-rec-next-off'),
      eof: String(h['x-rec-eof']) === 'true',
      skipped: String(h['x-rec-skipped']) === 'true',
    }
  } catch (e) {
    const ax = e as { response?: { data?: unknown } }
    // 错误体也是按二进制收下的：先还原成 JSON 再交给统一的错误转换。
    if (ax?.response?.data instanceof ArrayBuffer) {
      try {
        ax.response.data = JSON.parse(new TextDecoder().decode(ax.response.data))
      } catch {
        ax.response.data = {}
      }
    }
    throw toApiError(e)
  }
}
