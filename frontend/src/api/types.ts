export interface SessionImage {
  name?: string
  format?: string
  data?: string
  data_type?: string
  hash?: string
  width?: number
  height?: number
  url?: string
  /** 仅草稿使用：整段正文的内容键（本地大图仓库 / 服务端草稿据此认图），提交时服务端会忽略。 */
  key?: string
  /** 仅草稿使用：本机与服务端都找不到这张图的正文，界面标红提示，不会被提交或上传。 */
  lost?: boolean
  /** 仅草稿使用（只在内存）：正文已经在服务器的草稿图片存储里，草稿 JSON 只带引用。 */
  synced?: boolean
  /**
   * 仅提交时使用（传输层）：引用服务器上已经上传的草稿图片。服务端据此直接复用，请求里不再带正文；
   * 服务端读出后保存的会话图片里不会有这个字段。
   */
  draft_key?: string
  /** 仅提交时使用：draft_key 所属的草稿工作流（发送前会提到请求顶层，不会出现在图片里）。 */
  draft_workflow_id?: string
}

/**
 * 挂在一条用户消息上的一条「相关线索」（#303 D，Q191 a）：用户发消息时服务端在后台按这条消息的含义找出的可能相关的旧内容
 * （文档 / 任务 / 确认项 / 会话轮次）。只记它指向什么，不含正文；智能体读到消息时一并看到，只是线索，不是指令。
 */
export interface SearchHint {
  /** doc / task / confirm / session。 */
  kind: string
  /** 给人看的引用：文档是路径，任务 #274，确认项 Q151，会话 sess-xxxxxxxx。 */
  ref: string
  /** 命中在库里的引用（内部用，界面不显示）。 */
  raw_ref?: string
  workflow_id?: string
  title: string
  /** 被命中内容最近一次更新的时间（不是线索算出来的时间）。 */
  at?: string
  /** 语义相似度（0–1）。 */
  score: number
}

/**
 * 编号懒释放（#322）的结果：一个工作流编号上原来只有已归档的会话，有人用这个编号开了新会话，旧会话被整体改名腾出编号。
 * 只出现在「这次创建把旧会话腾走了」的创建结果与随后的会话事件里，不入库。
 */
export interface WorkflowRelease {
  /** 被腾出来的原编号（也是新会话现在用的编号）。 */
  workflow_id: string
  /** 旧会话现在的编号（<原编号>.arch-<时间>），仍在归档库里。 */
  moved_to: string
  /** 随旧会话一起搬走的轮次数。 */
  rounds: number
}

export interface FeedbackSession {
  session_id: string
  workflow_id?: string
  /**
   * 这条会话原本的工作流编号（#322）：一个编号同一时刻只属于一条没有归档的会话，归档的会话不占编号——
   * 有人要用这个编号开新会话时，旧会话被整体改名（<原编号>.arch-<时间>）并记下原编号。只有被改过名的会话有这个字段。
   */
  original_workflow_id?: string
  /** 只在这次创建把一条已归档的旧会话腾走时出现（创建结果与随后的会话事件）；不入库。 */
  released?: WorkflowRelease
  host_name?: string
  project_directory?: string
  title?: string
  summary: string
  status: 'pending' | 'completed' | 'timeout' | 'cancelled' | 'archived'
  response_text?: string
  user_messages?: string[]
  images?: SessionImage[]
  consumed_by_ai?: boolean
  consumed_at?: string
  /** 人类提交这条回复的时刻（历史会话没有，界面回退到 updated_at）；与 consumed_at（智能体取走的时刻）不是一回事。 */
  responded_at?: string
  /**
   * 相关线索（#303 D）：用户提交这条回复时，服务端在后台算出的「可能相关的旧内容」；没有线索（绝大多数）、功能关闭或还没算好时没有这个字段。
   * 写线索不改会话的 updated_at：网页靠「载荷不比本地旧」收下带线索的更新（见 utils/sessionSync.ts 的 CLEARABLE_KEYS）。
   */
  reply_hints?: SearchHint[]
  /** 线索算好的时间；晚于 consumed_at 表示智能体取走回复时线索还没算好（界面标「读取时还没算好」）。 */
  reply_hints_at?: string
  timeout_seconds?: number
  no_feedback_checks?: number
  max_no_feedback_checks?: number
  prompt_wait_minutes?: number
  wait_countdown_minutes?: number
  wait_countdown_seconds?: number
  is_mcp_active?: boolean
  mcp_active_at?: string
  mcp_timeout_seconds?: number
  last_keepalive_at?: string
  /** 工作流级只读聚合（只有会话列表与当前会话接口带，#159）：这个工作流待答复的确认项数。没带 = 旧服务端 / 没算出来；带了为 0 = 确实没有。 */
  pending_confirm_count?: number
  /** 工作流级只读聚合（同上）：智能体最近一次与 RelayMesh 交互的时间；服务端没有记录时不带。 */
  agent_last_activity_at?: string | null
  /** 工作流级只读聚合（同上，#173）：这个工作流在库里一共有多少行会话（含已归档）。列表只带最新一批行，「N 轮」徽标不能拿行数凑；没带 = 旧服务端 / 没算出来。 */
  workflow_rounds?: number
  deadline_at?: string
  /** 交付锚点：模型随本次交付申报的仓库最新提交；时间就是本轮的 created_at（服务端时间）。 */
  git_commit?: string
  git_subject?: string
  /**
   * notice = 异步对话模式下智能体不阻塞地发布的进度 / 回答气泡：没有回复框，发布即完成，
   * 不算「轮次」。常规汇报没有这个字段。
   */
  kind?: 'notice'
  /**
   * 进度通知的强调级别（#275）：只有 key = 「重点」，网页上要用户滑动确认「已收到」；普通通知 / 常规汇报没有这个字段（服务端不写 normal）。
   * 注意：简略会话列表（brief）的行不带它，只有工作流整表、单条会话与事件载荷带。
   */
  notice_level?: 'key'
  /** 用户在网页上确认「已收到」这条重点通知的时间；没有 = 还没确认（或不是重点通知）。确认是静默回执：不进收件箱，智能体在异步对话里的下一次工具调用才会读到一次（#377）。 */
  acked_at?: string
  /**
   * 智能体被告知「用户已确认这条重点通知」的时间（#377）；没有 = 还没告知（同步对话不告知，确认早于服务端的新鲜期的存量行也不补告知）。
   * 只表示智能体读到了确认，不等于批准。网页据此把「已确认」换成「已确认 · 智能体已知晓」。
   */
  ack_told_at?: string
  /**
   * 工作流级只读聚合（同 pending_confirm_count，#275）：这个工作流里还没确认的重点通知条数（不含已归档）。
   * 没带 = 旧服务端 / 没算出来；带了为 0 = 确实没有。侧栏的「重点」徽标用它，按工作流存一份（lib/keyNotice.ts）。
   */
  unacked_key_notices?: number
  /**
   * 轻量行（#169 第二期）：工作流会话表按 ?light=1 取时，较早的行 summary / response_text 只剩首行预览、user_messages / images 为空，
   * 完整正文要另取（sessionsApi.getWorkflowSessionBodies）。预览不是正文——页面不能把它当正文渲染，要显示骨架并去取正文。
   * 不是轻量行时没有这个字段。
   */
  body_omitted?: boolean
  created_at: string
  updated_at: string
}

/** GET /workflows/{id}/sessions/bodies 的一行：只有正文相关字段与定位用的 id / 版本（updated_at），用来补齐缓存里的轻量行。 */
export interface SessionBody {
  session_id: string
  updated_at: string
  summary: string
  response_text?: string
  user_messages?: string[]
  images?: SessionImage[]
}

/** 追加指令的状态：已排队 → 智能体已读取 → 智能体已确认；旁支：读取前撤回 / 读取后撤回 / 超过保留期。 */
export type InboxState = 'queued' | 'delivered' | 'acked' | 'revoked' | 'retracted' | 'expired'
/** 智能体是经哪条路径发现这条追加的。 */
export type InboxVia = 'feedback' | 'hook' | 'receipt' | 'tool'

export interface QueuedFeedback {
  id: number
  workflow_id: string
  host_name?: string
  project_directory?: string
  response_text: string
  user_messages?: string[]
  images?: SessionImage[]
  status: 'pending' | 'consumed' | 'revoked' | 'expired'
  created_at: string
  updated_at: string
  // 追加指令收件箱：服务端算好的状态与时间线（旧服务端没有这些字段）
  kind?: string
  state?: InboxState
  delivered_at?: string
  delivered_via?: InboxVia | ''
  acked_at?: string
  notified_count?: number
  last_notified_at?: string
  receipt_hint_at?: string
  retracted_at?: string
  /** 相关线索（#303 D）：这条追加发出时服务端在后台算出的「可能相关的旧内容」；没有线索（绝大多数）、功能关闭或还没算好时没有这个字段。 */
  hints?: SearchHint[]
  /** 线索算好的时间；晚于 delivered_at 表示智能体读取这条追加时线索还没算好（界面标「读取时还没算好」）。 */
  hints_at?: string
  /** 这条追加将被标为过期的时间（Q257 c）：只有仍在排队 / 已读未确认、且保留期不是「永不过期」的才有；旧服务端没有这个字段。 */
  expires_at?: string | null
  /** 这条已过期的追加被点过「重新排队」的时间（复制出的新追加是另一条）；没有就是还没点过（Q257 c；旧服务端没有这个字段）。 */
  requeued_at?: string
}

export interface RevokedFeedbackResult {
  session_id?: string
  workflow_id?: string
  queued_id?: number
  response_text: string
  user_messages: string[]
  images: SessionImage[]
  /** 撤回的是智能体已经读取过的追加：它下次读取收件箱时会被告知忽略。 */
  delivered?: boolean
  /** 撤回时智能体已经知道这条（读过全文，或被 hook / 提示行提醒过）：它会被告知忽略。比 delivered 宽；旧服务端没有这个字段。 */
  agent_notified?: boolean
  /** 这条追加早先已经撤回过，这一次是幂等重放（#382）：网页上一次撤回的响应没收到，重发拿回的是同一份内容。旧服务端没有这个字段。 */
  already_revoked?: boolean
}

/** 追加指令收件箱的手动开关：总开关 + 三层发现机制各自的开关。 */
export interface InboxConfig {
  enabled: boolean
  receipt_hint: boolean
  hooks: boolean
  prompt_clause: boolean
  hook_install_hint?: boolean
}

/**
 * GET /upgrade-front（#341）：升级前置门的状态。前置门是 Hub 前面的一层常驻薄反代：热更期间 Hub 不在时，
 * 到达的请求被「按住」等 Hub 起来再送达，等满 hold_seconds 才回「升级中，约 N 秒后再试」。
 */
export interface UpgradeFrontInfo {
  /** 这个安装是否部署了前置门（配置目录存在或显式指定）。 */
  enabled: boolean
  /** 前置门实际会用的等待秒数（已按默认值与上限规整）。 */
  hold_seconds: number
  /** 设置里存的值；-1 = 没设过（用默认）。 */
  configured_hold_seconds: number
  default_hold_seconds: number
  max_hold_seconds: number
  /** Hub 写给前置门的配置文件里的值与设置一致（只在 enabled 时有意义）。 */
  synced: boolean
}

export type AgentLiveState = 'running' | 'idle' | 'quiet' | 'unknown'

export interface AgentLiveView {
  state: AgentLiveState
  reason?: string
  at?: string | null
}

export interface InboxConfigView extends InboxConfig {
  /** 实际生效的追加保留期（小时）：超过就标为「已过期」；0 = 永不过期（Q257 c；旧服务端没有这三个字段）。 */
  retention_hours?: number
  /** 默认保留期（小时，7 天 = 168）与可设的上限（90 天 = 2160）：界面用它们画输入框与校验。 */
  retention_default_hours?: number
  retention_max_hours?: number
  /** 服务端用环境变量 RELAYMESH_INBOX=off 强制关闭了总开关。 */
  env_off: boolean
  /** 叠加环境变量之后真正生效的开关。 */
  effective: InboxConfig
}

export interface InboxSummary {
  unread: number
  delivered: number
  retract_notices: number
  oldest_unread_at?: string
  latest_unread_at?: string
  latest_preview?: string
}

export interface WorkflowInbox {
  workflow_id: string
  items: QueuedFeedback[]
  summary: InboxSummary
  /** 智能体最近一次调用 RelayMesh 的时间（只在服务端内存里，重启后清空）。 */
  agent_last_activity_at: string | null
  /** 编辑器 hook 最近一次来问收件箱的时间（同样只在内存里）；null = 没来过，多半是还没装。 */
  hook_last_seen_at: string | null
  agent_live?: AgentLiveView
  config: InboxConfigView
  /** 这个工作流的异步对话状态（与 hook 芯片同源，旧服务端没有这个字段）。 */
  async_mode?: AsyncModeView
}

/** 授权档位：异步对话模式下取代「讨论 / 方案 / 开发」阶段提示词，告诉智能体哪些事可以直接做。 */
export interface AuthProfile {
  id: number
  name: string
  /** L0 只读（写入先问）/ L1 可回滚的改动直接做；不可逆操作在任何档位下都要用户批准才执行（发 L2 确认卡），所以没有 L2 档位。 */
  level: 'L0' | 'L1'
  rules: string
  is_default: boolean
  sort: number
  created_at: string
  updated_at: string
}

export interface AuthProfileLimits {
  max: number
  name_max: number
  rules_max: number
  /** 出厂规则文案与等级（#388）：界面据此判断「已经是出厂文案」并提供「恢复出厂文案」。老服务端没有这两项。 */
  factory_rules?: string
  factory_level?: 'L0' | 'L1'
}

export interface AuthProfileList {
  items: AuthProfile[]
  default_id: number
  limits: AuthProfileLimits
}

/** 预览里的一档授权：line 是它在回执里的 auth: 行原文；truncated 表示规则太长、回执里被截断。 */
export interface AsyncPreviewTier {
  id: number
  name: string
  level: 'L0' | 'L1'
  default: boolean
  line: string
  truncated: boolean
}

/** 异步开着（或开过）却没生效时，回执头里 mode: sync 那一行。 */
export interface AsyncPreviewDegraded {
  reason: 'disabled' | 'no_hook' | 'hook_stale'
  text: string
  line: string
}

/** 随工作流状态变化的回执行示例：句子是服务端真函数写的，只有状态（剩余多久、哪几个任务）是演示值。 */
export interface AsyncPreviewSample {
  id: string
  title: string
  line: string
}

/**
 * 设置页「异步对话」一组里只读展示的「异步智能体实际会收到什么」（对应 internal/asyncmode 的 Preview）。
 * 所有文字都由回执本身用的函数现算，前端不另写一份，也不改写：原样显示。
 */
export interface AsyncPreview {
  /** 异步生效时回执头里模式相关的原文：mode: async、async: 契约、默认档位的 auth: 行。 */
  header: string
  tiers: AsyncPreviewTier[]
  /** auth: 行的字数上限，超过的规则在回执里被截断。 */
  auth_line_max: number
  degraded: AsyncPreviewDegraded[]
  samples: AsyncPreviewSample[]
}

/** 某个工作流此刻的异步对话状态（对应 internal/api/async_mode.go 的 asyncModeView）。 */
export interface AsyncModeView {
  workflow_id: string
  /** 用户的开关。真正生效看 effective（开关开着 且 编辑器 hook 在线）。 */
  enabled: boolean
  ever_enabled: boolean
  effective: boolean
  mode: 'async' | 'sync'
  /** 没生效的原因：disabled 用户已关 / no_hook 没见过 hook / hook_stale hook 太久没出现。 */
  reason?: 'disabled' | 'no_hook' | 'hook_stale'
  reason_text?: string
  /** 与 hook 有关的原因（no_hook / hook_stale）下的排查提示：项目里没装，或这台主机的 agent 已换成 Grok（#411）。旧服务端没有这个字段。 */
  reason_hint?: string
  /** 开关能不能点：#271 起恒为 true（开启不再要求先收到 hook）；是否收到过 hook 看 hook_last_seen_at。旧服务端仍按「收到过 hook」给值。 */
  can_enable: boolean
  hook_last_seen_at?: string
  hook_fresh_minutes: number
  enabled_at?: string
  /** 工作流选用的档位（0 = 跟随默认）与实际解析出的档位。 */
  profile_id: number
  profile?: AuthProfile
  /**
   * 这个会话有自定义授权规则（#388）：为真时 profile 是覆盖之后的结果（名称带「·自定义」，id 仍是所选档位），
   * base_profile 是被覆盖的档位（没选则默认档位）。老服务端没有这两项（按「没有自定义」处理）。
   */
  auth_custom?: boolean
  base_profile?: AuthProfile | null
  /**
   * 严格收尾门（#232 D2）开关，默认开：本会话名下还有未完成（待办 / 进行中 / 验证中）任务、或没接上的答复时，回执说「还不能收尾」、
   * stop hook 会追问；关掉后只有没读的收件箱挡收尾。老服务端没有这一项（按「关」处理，见 lib/wrapupGate）。
   */
  strict_wrapup?: boolean
  /** 收尾判定此刻的样子（#376 取代了回复窗口）：与回执里的 wrapup: 行、stop hook 的追问是同一份判定。开启过异步对话的会话才有。 */
  wrapup?: WrapupView
}

/** 收尾判定（对应 internal/api/async_mode.go 的 wrapupView）。 */
export interface WrapupView {
  /** ready 可以收尾；blocked 还不能；released 用户已「本次放行」（或没能查到任务按放行处理），仍可有未完成项。 */
  state: 'ready' | 'blocked' | 'released'
  /** 智能体此刻在回执里看到的 wrapup: 行原文（含 "wrapup: " 前缀）。 */
  line: string
  /** 没读的追加消息数（「本次放行」也不放）。 */
  unread?: number
  /** 此刻挡着收尾的项数（未完成任务 + 没接上的答复）；waived 是被「本次放行」放过的项数。 */
  pending?: number
  waived?: number
  /** 本会话名下未完成的任务（至多 20 个，按编号升序）与总数。 */
  tasks?: GateTask[]
  task_total?: number
  /** 答复没接上的评审 / 暂缓任务（确认卡已答复、任务还停着）与总数。 */
  answered?: AnsweredTask[]
  answered_total?: number
  /** 没能查到任务，按放行处理。 */
  query_failed?: boolean
  /** 不为空：stop hook 的追问已用完，智能体仍带着 stop_note_left 项没做完的事结束了这一轮（用户回复、放行或清零后消失）。 */
  stop_note_at?: string
  stop_note_left?: number
}

/** 答复没接上的一项：确认卡 ref（Q89）已答复，挂着它的任务 seq（#164）还在评审 / 暂缓。 */
export interface AnsweredTask {
  seq: number
  title: string
  ref: string
}

/** 挡着收尾的一个任务。id 是全局主键（REST 用），seq 是板内序号（界面与智能体说的 #12）。 */
export interface GateTask {
  id: number
  seq: number
  state: 'todo' | 'doing' | 'review' | string
  title: string
}

export interface WorkflowDraft {
  workflow_id: string
  active_index: number
  drafts_json: string
  updated_at: string
}

export interface PathReference {
  path: string
  line?: number
  description?: string
}

export interface Segment {
  name: string
  content: string
  position?: number
  updated_revision?: number
}

export interface WaitPolicy {
  after_minutes: number
  max_no_feedback_checks: number
  wait_instruction?: string
  exhausted_instruction?: string
}

export interface TaskStage {
  id: string
  name: string
  status: 'pending' | 'in_progress' | 'completed' | 'blocked'
  summary?: string
  evidence?: string
  updated_at?: string
}

export interface TaskSummary {
  task_id: string
  project_id: string
  title?: string
  mode?: string
  state: 'active' | 'closed' | 'archived' | 'paused'
  current_stage_id?: string
  stages?: TaskStage[]
  commander_session_id?: string
  executor_session_id?: string
  revision: number
  report_sequence: number
  feedback_sequence: number
  acknowledged_report_sequence: number
  unread_report_count: number
  updated_at: string
}

export interface TaskDetail extends TaskSummary {
  wait_policy: WaitPolicy
  segments: Segment[]
  created_at: string
}

export interface Report {
  task_id: string
  sequence: number
  acknowledged_task_revision: number
  kind: 'progress' | 'stage' | 'evidence' | 'question' | 'completion'
  body: string
  references?: PathReference[]
  created_at: string
}

export interface Feedback {
  task_id: string
  sequence: number
  task_revision: number
  source?: 'human' | 'commander'
  body: string
  references?: PathReference[]
  created_at: string
}
