package model

import (
	"strings"
	"time"
)

// 任务（WorkItem）：独立于会话的工作清单条目。
//
// 与 Task（托管自驾的编排任务：指挥端 / 执行端、分段、报告、反馈）是两回事，互不引用：
//   - 一个任务可以关联多个会话，一个会话也可以涉及多个任务（多对多），但任务本身不依附于任何会话；
//   - 任务只回答「这件事做到哪了」：标题、类型、状态、一段可覆盖的最新进度、最近的几条进展，以及完成后的结论；
//   - 状态绑定智能体自己的开发流程（#110）：开发中 → 验证中（回归 / e2e / 热更冒烟）→ 验证通过后由智能体直接置「已完成」，
//     结论里写明怎么验证的；用户不再逐条点头确认，发现问题直接在会话里说，或在任务上点「改进需求」。

// 任务状态。主线：待办 → 评审 → 进行中 → 验证中 → 已完成；「已搁置」是旁支，随时可以回到主线；「已废弃」是终点，决定不做了。
//
//   - review 这个存储值沿用旧名（数据库里已有大量记录），界面与回执里叫「验证中」（智能体自己在跑回归 / e2e / 冒烟，会挡收尾）；
//   - user_review（界面叫「评审」，#325）是停在「等用户评审 / 拍板」：方案待批、结果待验收、要用户在场的操作。
//     它和「已搁置」一样不挡收尾（等的确认卡被答复而没人接着做时才挡，#376），但含义相反——搁置是「决定先不做 / 等外部长期条件」，评审是「球在用户手里」，
//     所以要写明在等什么（确认卡 Q<N> 或具体条件）、在概览与回执里被点名、网页上排在进行中前面，答复来了没人接也会被提醒。
//     存储值刻意不叫 review 的近义词，避免与「验证中」混淆；字符串取值，不需要改库。
//   - shelved（暂缓 / 已搁置）必须写明「怎么回来」（#424）：前置（blocked_by）、「不早于」（not_before）或一句话的恢复条件（resume_when）至少一项，
//     见 HasResumePath；这样暂缓的任务不会无限堆积，条件满足了概览与回执会点名「可恢复」，只有文字条件的放久了点名「该复评」。
//   - abandoned（已废弃，#424）是「决定不做了、不再恢复」：和已完成一样要写结论（为什么不做 / 被什么取代），任务从队列、进度分母与收尾门里消失，
//     默认在任务页折叠；想重做就把它置回待办。它不是删除：时间线与结论照旧保留。等它的任务不会被悄悄放行，而是被点名「前置已废弃」。
const (
	WorkStateTodo       = "todo"
	WorkStateUserReview = "user_review"
	WorkStateDoing      = "doing"
	WorkStateReview     = "review"
	WorkStateDone       = "done"
	WorkStateShelved    = "shelved"
	WorkStateAbandoned  = "abandoned"
)

// WorkStates 按看板列顺序列出全部状态。
var WorkStates = []string{WorkStateTodo, WorkStateUserReview, WorkStateDoing, WorkStateReview, WorkStateDone, WorkStateShelved, WorkStateAbandoned}

// 指派后的接取状态（WorkItem.ClaimState）。空串 = 没有指派。状态机本身不加新状态（todo / user_review / doing / review / done / shelved / abandoned），
// 「已交付待验收」就是有协作指派的任务停在 review。
const (
	WorkClaimOffered  = "offered"  // 已派未接
	WorkClaimAccepted = "accepted" // 承接者已接取
	WorkClaimDeclined = "declined" // 承接者拒绝（保留承接者与理由，等重派）
)

// 时间线上的协作事件（WorkItemUpdate.Event）。
const (
	WorkEventAssign         = "assign"
	WorkEventReassign       = "reassign"
	WorkEventUnassign       = "unassign"
	WorkEventAccept         = "accept"
	WorkEventDecline        = "decline"
	WorkEventDeliver        = "deliver"
	WorkEventAcceptDelivery = "accept_delivery"
	WorkEventRejectDelivery = "reject_delivery"
)

// WorkClaims 是 claim 参数的合法取值（显式的接取 / 拒绝 / 交付 / 验收 / 退回）。
var WorkClaims = []string{"accept", "decline", "deliver", "accept_delivery", "reject_delivery"}

// IsCollaborative 表示任务有「协作指派」：已指派，且派发者 ≠ 承接者（人在 Web 上派的也算）。
// 只有这种任务才有「承接者交付、派发者验收」的分工；自己给自己的任务（无指派，或派发者 = 承接者）照旧由自己置完成。
func (w *WorkItem) IsCollaborative() bool {
	return w.AssigneeWorkflowID != "" && w.AssignedByWorkflowID != w.AssigneeWorkflowID
}

// 任务类型：五类固定分类 + 自由标签。分类用来回答「这是什么性质的事」，标签补充领域（例如 终端 / 设置 / 发布）。
const (
	WorkKindBug      = "bug"
	WorkKindFeature  = "feature"
	WorkKindImprove  = "improve"
	WorkKindResearch = "research"
	WorkKindOps      = "ops"
)

// WorkKinds 按展示顺序列出全部分类。
var WorkKinds = []string{WorkKindBug, WorkKindFeature, WorkKindImprove, WorkKindResearch, WorkKindOps}

// 任务阶段：这件事在「做什么」这条线上走到哪了——评估 → 方案 → 开发 → 改进。
//
// 它与另外两个维度互相独立：
//   - 类型（Kind）回答「这是什么性质的事」（缺陷 / 功能 / …），不是一条前进的线；
//   - 状态（State）回答「现在做到流程的哪一步」（待办 / 进行中 / 验证中 / …），智能体置「已完成」必须带结论；
//   - 阶段（Stage）只是一个标注，人和智能体都能改，不进状态机。空串 = 未标注（界面按类型推导一个默认值）。
const (
	WorkStageAssess  = "assess"  // 评估：搞清楚要不要做、值不值得做
	WorkStagePlan    = "plan"    // 方案：已决定做，正在定怎么做
	WorkStageDev     = "dev"     // 开发：按方案实现
	WorkStageImprove = "improve" // 改进：已交付，在迭代打磨
)

// WorkStages 按前进顺序列出全部阶段。
var WorkStages = []string{WorkStageAssess, WorkStagePlan, WorkStageDev, WorkStageImprove}

var workStageLabels = map[string]string{
	WorkStageAssess: "评估", WorkStagePlan: "方案", WorkStageDev: "开发", WorkStageImprove: "改进",
}

// WorkStageLabel 返回阶段的中文名；空串或未知值返回「未标注」。
func WorkStageLabel(stage string) string {
	if l, ok := workStageLabels[stage]; ok {
		return l
	}
	return "未标注"
}

// 操作者类型：任务的写入口只有两个，规则也只因它而不同。
const (
	WorkActorHuman = "human" // Web 界面（已登录的管理员）
	WorkActorAgent = "agent" // MCP 工具（智能体）
)

// 字段上限。进度和结论都是「摘要」而不是文档：长内容请放会话文档，这里只留能定位问题的几行。
// 描述回答「这件事到底是什么」：背景、要做什么、做到什么算完成，一小段话，创建时写一次，以后很少改。
const (
	WorkTitleMax       = 200
	WorkDescriptionMax = 1000
	WorkProgressMax    = 500
	WorkConclusionMax  = 400
	WorkNoteMax        = 500
	// WorkResumeWhenMax 是暂缓任务「恢复条件」那一句话的上限（#424）：写外部条件（如「有 Mac 环境」），不是进展。
	WorkResumeWhenMax = 300
	// WorkShelvedReviewAfterDays：只有文字恢复条件的暂缓任务放了这么多天没人动，概览与回执点名「该复评」（#424）：
	// 文字条件没人替你盯，久了要有人再看一眼——条件还在就留着，不在了就恢复，不会回来就废弃。
	WorkShelvedReviewAfterDays = 30
	// WorkImproveMax 是「发起改进需求」的正文上限：它会连同「改进需求：」前缀一起写进时间线（≤ WorkNoteMax）。
	WorkImproveMax = 450
	WorkLabelMax   = 24
	WorkLabelsMax  = 8
	WorkRefMax     = 200
	WorkRefsMax    = 10
	// WorkBlockedByMax 是一个任务最多等多少个前置（#330 R2）；多于这个数通常说明任务该拆，而不是该多挂几个前置。
	WorkBlockedByMax = 10
	// WorkDueSoonWindow：距截止不到这么久（且还没过）算「临近」。固定值，不做成设置：太多旋钮反而没人调。
	WorkDueSoonWindow = 24 * time.Hour
	// WorkUpdatesKeep 是每个任务保留的最近进展条数；更早的会被新条目挤掉。
	WorkUpdatesKeep = 20
	// WorkFlipMergeMinutes：同一个人在这么多分钟之内把状态改了又改回去，时间线上这两次改动互相抵消、不留记录
	// （误点后改回来的操作不算进展）；超过这个时间的反复属于真实的重开 / 重新确认，照常记录。
	WorkFlipMergeMinutes = 30
	// WorkCompactAfterDays：任务关闭（已完成 / 已搁置 / 已废弃）超过这么多天后，进展时间线被压缩掉，只保留结论与引用。
	WorkCompactAfterDays = 90
	// WorkConclusionFallback 压缩时若没有结论，从最新进度截取多少字作为结论。
	WorkConclusionFallback = 300
)

// WorkItem 是任务本体。ID 是全局自增主键（REST 使用）；Seq 是板内的序号（智能体与界面上的 #12）。
// 单工作流的板里它就是工作流内的序号；同一项目的多个工作流共用一张板时，它们共用一套序号。
// 序号只增不复用：删掉 #12 之后新任务也是 #13，避免提交说明里的旧引用指向别的事。
type WorkItem struct {
	ID         uint   `gorm:"primaryKey;autoIncrement" json:"id"`
	WorkflowID string `gorm:"size:128;not null;index;uniqueIndex:ux_work_item_seq,priority:1" json:"workflow_id"`
	// BoardKey 是任务所在的板（#175）：项目板 "p<项目编号>"，独立板 "w:<工作流编号>"。Seq 在板内唯一、只增不复用；
	// WorkflowID 的含义是「创建它的工作流」（来源）。迁移前的历史行是空串，启动时由 reconcileBoards 补齐；
	// 部分唯一索引只约束已归板的行，旧二进制写入的空值行不会触发冲突。
	BoardKey string      `gorm:"size:160;not null;default:'';index:idx_work_items_board;uniqueIndex:ux_work_item_board_seq,priority:1,where:board_key <> ''" json:"board_key"`
	Seq      int         `gorm:"not null;uniqueIndex:ux_work_item_seq,priority:2;uniqueIndex:ux_work_item_board_seq,priority:2" json:"seq"`
	Title    string      `gorm:"size:256;not null" json:"title"`
	Kind     string      `gorm:"size:16;not null;default:'feature';index" json:"kind"`
	Labels   StringArray `gorm:"type:text" json:"labels"`
	State    string      `gorm:"size:16;not null;default:'todo';index" json:"state"`
	// Description 是任务内容的说明：这件事是什么、要做到什么程度。标题只是名字，进度只回答「现在做到哪」，
	// 都不足以让人在任务页和任务弹窗里看懂「这个任务到底指什么」；创建任务时写一次，之后很少改。
	// 只改描述不算进展：不动 updated_at、不占时间线（与调整归属同理）。
	Description string `gorm:"type:text" json:"description"`
	// Stage 是任务所处的阶段（评估 / 方案 / 开发 / 改进），空串 = 未标注；见上面的常量说明。
	Stage string `gorm:"size:16;not null;default:''" json:"stage,omitempty"`
	// Progress 是「最新进度」：每次覆盖写入，只回答现在做到哪；历史由时间线承载。
	Progress string `gorm:"type:text" json:"progress"`
	// Conclusion 是 1–3 行的结论，任务收尾时写；时间线被压缩后它是唯一保留下来的「做完了什么」。
	Conclusion string      `gorm:"type:text" json:"conclusion"`
	Refs       StringArray `gorm:"type:text" json:"refs"`
	// ParentID 指向「父任务」，只允许一层嵌套（父任务 / 子任务两级，不做多层，#424）。
	ParentID *uint `gorm:"index" json:"parent_id,omitempty"`
	// ModuleID 指向规划树上的模块或功能（work_modules）；为空表示「未归类」。
	ModuleID *uint `gorm:"index" json:"module_id,omitempty"`
	// Percent 是显式写下的完成度（0–100）；为空表示由状态 / 子任务推导，见 EffectivePercent。
	Percent         *int       `json:"percent,omitempty"`
	SourceSessionID string     `gorm:"size:128" json:"source_session_id,omitempty"`
	LastSessionID   string     `gorm:"size:128" json:"last_session_id,omitempty"`
	CreatedBy       string     `gorm:"size:16;not null;default:'human'" json:"created_by"`
	ClosedAt        *time.Time `json:"closed_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`

	// 指派（#175 B2，设计稿 design/shared-task-board-b2.md）：管理 Agent / 人把任务派给板上的某个工作流，
	// 承接者接取（或拒绝）、交付，派发者验收。这四个字段回答「现在由谁承接、谁派的、接没接」，
	// 全部是加列、默认空串：空 AssigneeWorkflowID = 没有指派，行为与 B2 之前完全一致。
	// AssignedByWorkflowID 为空而 AssigneeWorkflowID 非空 = 人在 Web 上派的（没有 Agent 派发者）。
	AssigneeWorkflowID string `gorm:"size:128;not null;default:'';index" json:"assignee_workflow_id,omitempty"`
	// AssignedByWorkflowID 带索引（#180 B3a）：回执头的 board: 行每次回执都要按「谁派的」查派发者侧的待办（待验收 / 被拒绝 / 久无人接）。
	AssignedByWorkflowID string     `gorm:"size:128;not null;default:'';index" json:"assigned_by_workflow_id,omitempty"`
	ClaimState           string     `gorm:"size:16;not null;default:''" json:"claim_state,omitempty"`
	AssignedAt           *time.Time `json:"assigned_at,omitempty"`
	AcceptedAt           *time.Time `json:"accepted_at,omitempty"`
	// OfferRemindedAt 是「指派久无人接」那条一次性提醒发出的时间（#180 B3d）：空 = 还没提醒过。
	// 它只记「这一轮派出（AssignedAt 之后）已经提醒过」：重新派出（AssignedAt 变新）后重新有资格被提醒一次，所以改派 / 拒绝后再派不必清它。
	// 只加一个可空列；旧版本二进制不认识它、直接忽略，回滚不受影响。不对外返回。
	OfferRemindedAt *time.Time `json:"-"`

	// 计划字段（#330 R2）：回答「什么时候该做完 / 最早什么时候能开工 / 在等谁」。三列都可空、默认空：空 = 与以前完全一样；
	// 旧版本二进制不认识它们、直接忽略，回滚不受影响。
	// 它们是计划信息而不是进展：单独改它们不动 updated_at、不写时间线（否则久无进展的任务一调截止日就不再被追踪块点名）；
	// 带 note 一起写才走普通更新。逾期 / 临近 / 等待 / 被阻塞 / 可开工都是读出来时按「现在」现算的，不落库（见 ApplySchedule）。
	DueAt     *time.Time `json:"due_at,omitempty"`     // 截止时间
	NotBefore *time.Time `json:"not_before,omitempty"` // 不早于：到点之前不必开工
	// BlockedBy 是前置，本任务要等它们先满足：「#12」= 同一张板上的任务 #12 已完成；「Q23」= 创建本任务的工作流的确认项 Q23 已有结果（不再待答）。
	BlockedBy StringArray `gorm:"type:text" json:"blocked_by,omitempty"`
	// ResumeWhen 是暂缓任务的「恢复条件」：一句话写清「等什么才回来」（如「有 Mac 环境」「用户答复 Q12」），≤ WorkResumeWhenMax 字（#424）。
	// 暂缓必须至少有一条回来的路（见 HasResumePath）：前置 / 「不早于」是机器能盯的结构化条件，这一句是机器盯不了、靠人复评的文字条件。
	// 只加一个可空文本列、默认空：旧版本二进制不认识它、直接忽略，回滚不受影响。和计划字段一样，单独改它不算进展（不动 updated_at、不写时间线）。
	ResumeWhen string `gorm:"type:text" json:"resume_when,omitempty"`

	// 以下字段不落库，由查询按需填充。
	Updates  []WorkItemUpdate  `gorm:"-" json:"updates,omitempty"`
	Sessions []WorkItemSession `gorm:"-" json:"sessions,omitempty"`
	// ChildTotal / ChildDone 是子任务的计数，不含已废弃的（#424：废弃的不进进度分母）；ChildAbandoned 单独给出废弃的个数，界面据此写「另有 N 个已废弃」。
	ChildTotal     int `gorm:"-" json:"child_total,omitempty"`
	ChildDone      int `gorm:"-" json:"child_done,omitempty"`
	ChildAbandoned int `gorm:"-" json:"child_abandoned,omitempty"`
	// BlockedAbandoned 是前置里已被废弃的任务（写法同 BlockedBy）：等它的任务不会被悄悄放行，需要改前置或一并废弃（#424）。
	BlockedAbandoned []string `gorm:"-" json:"blocked_abandoned,omitempty"`
	SessionNum       int      `gorm:"-" json:"session_count,omitempty"`
	ParentTitle      string   `gorm:"-" json:"parent_title,omitempty"`
	ParentSeq        int      `gorm:"-" json:"parent_seq,omitempty"`
	// ModulePath 是所属模块的完整路径（终端/历史日志）；未归类时为空。
	ModulePath string `gorm:"-" json:"module,omitempty"`
	// ProgressPct / ProgressFrom 是进度条上的取值与来源（explicit / children / state），见 EffectivePercent。
	ProgressPct  int    `gorm:"-" json:"progress_pct"`
	ProgressFrom string `gorm:"-" json:"progress_from,omitempty"`
	// 计划字段的派生状态（#330 R2，读出来时按「现在」现算，见 ApplySchedule）；已关闭的任务全部为空。
	// DueState：overdue = 已过截止，soon = 距截止不到 WorkDueSoonWindow；DueInSec 是距截止的秒数（过了为负）。
	DueState string `gorm:"-" json:"due_state,omitempty"`
	DueInSec *int64 `gorm:"-" json:"due_in_sec,omitempty"`
	// Waiting：设置了「不早于」而且还没到点。
	Waiting bool `gorm:"-" json:"waiting,omitempty"`
	// BlockedOn 是还没满足的前置（写法同 BlockedBy、保持顺序）；前置已完成 / 已有结果、或引用的对象已不存在时不算。
	BlockedOn []string `gorm:"-" json:"blocked_on,omitempty"`
	// Ready：任务还在待办、设置过「不早于」或前置、而且现在全部满足 —— 可以开工了。没设过任何计划条件的任务不会是 Ready。
	Ready bool `gorm:"-" json:"ready,omitempty"`
	// SessionCtx 只在按会话查询（WorkItemFilter.SessionID）时填充：这个会话对这条任务做了什么。
	SessionCtx *WorkItemSessionCtx `gorm:"-" json:"session_ctx,omitempty"`
	// Queue 是队列视图里的位置与理由（#378，见 BuildWorkQueue）：只在请求队列视图（GET /work-items?queue=1）时填充，
	// 平常的响应里没有这个字段，与以前逐字节一致；不落库。
	Queue *WorkQueueEntry `gorm:"-" json:"queue,omitempty"`
	// 以下三个标记只在「瘦身」清单里才会是 true（#365 S1，见 Slim）：这一项在清单里被省略 / 截短了，完整内容按编号去取详情
	// （GET /work-items/:id）。完整形态的响应里它们一律不出现，与以前逐字节一致。
	DescriptionOmitted  bool `gorm:"-" json:"description_omitted,omitempty"`
	ProgressTruncated   bool `gorm:"-" json:"progress_truncated,omitempty"`
	ConclusionTruncated bool `gorm:"-" json:"conclusion_truncated,omitempty"`
}

// WorkItemSlimTextRunes 是瘦身清单里 progress / conclusion 保留的字数（#365 S1）：够一行预览（任务行、会话页的任务标签）用，
// 更长的部分在详情里看。截断后补一个「…」，所以结果最多比这个数多 1 个字符。
const WorkItemSlimTextRunes = 140

// Slim 把任务压成「清单用的瘦身形态」（#365 S1，GET /work-items?slim=1）：
//   - description 清空，原来有内容的话 DescriptionOmitted 置位；
//   - progress / conclusion 超过 WorkItemSlimTextRunes 个字就截断并补「…」，对应的 *Truncated 置位；没超的原样保留。
//
// 会话页每切一次工作流都要取整张任务表（生产上最重的工作流约 1.2 MB 解压前），其中说明 / 进度 / 结论占六成，而那一页一条都不展示它们
// （点开任务才取详情）。瘦身只发生在「响应副本」上：调用方必须是刚从库里读出来、只用来序列化的那一份，
// 绝不能把瘦身后的任务再写回库（会把说明清掉）。幂等：对已经瘦身过的任务再调一次不会改变任何内容，标记也不会被清掉。
func (w *WorkItem) Slim() {
	if w.Description != "" {
		w.Description = ""
		w.DescriptionOmitted = true
	}
	if s, cut := clipRunes(w.Progress, WorkItemSlimTextRunes); cut {
		w.Progress, w.ProgressTruncated = s, true
	}
	if s, cut := clipRunes(w.Conclusion, WorkItemSlimTextRunes); cut {
		w.Conclusion, w.ConclusionTruncated = s, true
	}
}

// clipRunes 按字（不是字节）截断：超过 max 个字时取前 max 个字并补「…」，返回是否截过。
// 对自己的产物再截一次得到同一个字符串（前 max 个字不变、末尾仍是「…」），所以 Slim 是幂等的。
func clipRunes(s string, max int) (string, bool) {
	if max <= 0 || len(s) <= max { // 字节数不超过 max，字数一定不超过
		return s, false
	}
	n := 0
	cutAt := -1
	for i := range s {
		if n == max {
			cutAt = i
		}
		n++
	}
	if n <= max {
		return s, false
	}
	return s[:cutAt] + "…", true
}

// WorkItemSessionCtx 描述「某个会话」与「某条任务」的关系，供会话页的「本对话的任务」展示。
// 数据来自任务的时间线（每个任务只保留最近 WorkUpdatesKeep 条），所以 Updates 是「时间线上还看得见的条数」。
type WorkItemSessionCtx struct {
	// Created 表示这条任务是这个会话创建的。
	Created bool `json:"created"`
	// Updates 是这个会话写在时间线上的条数（创建那一条也算）。
	Updates int `json:"updates"`
	// FromState / ToState：这个会话第一次与最近一次改变状态时的「原状态」与「新状态」；会话没有改过状态时为空。
	FromState string `json:"from_state,omitempty"`
	ToState   string `json:"to_state,omitempty"`
	// LastAt 是这个会话最近一次写时间线的时间；时间线上没有它的记录（只是被关联）时为空。
	LastAt *time.Time `json:"last_at,omitempty"`
}

// WorkItemSessionLink 是「某个会话涉及某个任务」的一条关联，连同这个会话对任务做了什么。
// 会话页按轮次（每个会话）展开本轮涉及的任务时，一次取回整个工作流的全部关联。
type WorkItemSessionLink struct {
	SessionID  string `json:"session_id"`
	WorkItemID uint   `json:"work_item_id"`
	WorkItemSessionCtx
}

// IsClosed 表示任务已离开主线（已完成、已搁置或已废弃）。
func (w *WorkItem) IsClosed() bool { return IsClosedWorkState(w.State) }

// HasResumePath 表示任务写明了「怎么回来」：有前置、有「不早于」，或有一句文字恢复条件（#424）。
// 进入暂缓状态必须满足它（写不出回来的路，就该废弃）；已经在暂缓里的旧任务不追溯，只在概览警告里点名。
func (w *WorkItem) HasResumePath() bool {
	return len(w.BlockedBy) > 0 || w.NotBefore != nil || strings.TrimSpace(w.ResumeWhen) != ""
}

// WorkItemUpdate 是时间线上的一条进展：一次状态变化、一段进度或一句备注。
type WorkItemUpdate struct {
	ID         uint      `gorm:"primaryKey;autoIncrement" json:"id"`
	WorkItemID uint      `gorm:"not null;index" json:"work_item_id"`
	ActorKind  string    `gorm:"size:16;not null" json:"actor_kind"`
	SessionID  string    `gorm:"size:128" json:"session_id,omitempty"`
	FromState  string    `gorm:"size:16" json:"from_state,omitempty"`
	ToState    string    `gorm:"size:16" json:"to_state,omitempty"`
	Text       string    `gorm:"type:text" json:"text,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	// ActorWorkflowID 是智能体写入时它自己的工作流（共享板上看「谁改的」）；人在 Web 上写入为空。
	ActorWorkflowID string `gorm:"size:128;not null;default:''" json:"actor_workflow_id,omitempty"`
	// Event 只给协作相关的动作写（见 WorkEvent* 常量）；普通进展（状态 / 进度 / 备注）留空，由 from / to / text 表达。
	Event string `gorm:"size:24;not null;default:''" json:"event,omitempty"`
}

// WorkItemSession 是任务与会话的关联（多对多）。
type WorkItemSession struct {
	WorkItemID uint      `gorm:"primaryKey" json:"-"`
	SessionID  string    `gorm:"primaryKey;size:128;index" json:"session_id"`
	CreatedAt  time.Time `json:"linked_at"`

	// 以下字段不落库，来自会话本身，方便界面直接展示。
	Title  string `gorm:"-" json:"title,omitempty"`
	Status string `gorm:"-" json:"status,omitempty"`
}

// WorkItemCounter 记录每个工作流已发出的最大序号，保证序号不复用。
// #175 起序号按板分配（WorkBoardCounter），这张旧表由新代码同步写入，只为让旧二进制回滚后仍能接着发号。
type WorkItemCounter struct {
	WorkflowID string `gorm:"primaryKey;size:128" json:"workflow_id"`
	LastSeq    int    `gorm:"not null;default:0" json:"last_seq"`
}

// WorkBoardCounter 记录每张板已发出的最大序号，保证序号不复用（#175）。
type WorkBoardCounter struct {
	BoardKey string `gorm:"primaryKey;size:160" json:"board_key"`
	LastSeq  int    `gorm:"not null;default:0" json:"last_seq"`
}

// WorkItemAlias 是改号后的旧号别名（#175）：显式合并板时，被重编的任务把旧的（工作流，序号）留在这里，
// 这样旧提交说明、文档里的 #N 仍能解析到它。迁移本身永不改号，所以平时这张表是空的。
type WorkItemAlias struct {
	OldWorkflowID string    `gorm:"primaryKey;size:128" json:"old_workflow_id"`
	OldSeq        int       `gorm:"primaryKey" json:"old_seq"`
	WorkItemID    uint      `gorm:"not null;index" json:"work_item_id"`
	CreatedAt     time.Time `json:"created_at"`
}

// IsClosedWorkState 判断状态是否已离开主线（已完成、已搁置或已废弃）。
func IsClosedWorkState(state string) bool {
	return state == WorkStateDone || state == WorkStateShelved || state == WorkStateAbandoned
}

// IsParkedWorkState 判断任务是不是「停靠」着：暂缓（决定先不做）或评审（等用户拍板）。
// 两者都不挡收尾，也都应当在进展里写明缘由；确认卡答复了却没人接着做时都会被点名、并挡住收尾直到有人处理（#232 D2 / #325 / #376）。
func IsParkedWorkState(state string) bool {
	return state == WorkStateShelved || state == WorkStateUserReview
}

var workStateAliases = map[string]string{
	"todo": WorkStateTodo, "pending": WorkStateTodo, "待办": WorkStateTodo, "待处理": WorkStateTodo,
	"user_review": WorkStateUserReview, "pending_review": WorkStateUserReview, "awaiting_review": WorkStateUserReview,
	"评审": WorkStateUserReview, "评审中": WorkStateUserReview, "待评审": WorkStateUserReview, "待拍板": WorkStateUserReview,
	"等你": WorkStateUserReview, "等用户": WorkStateUserReview,
	"doing": WorkStateDoing, "in_progress": WorkStateDoing, "inprogress": WorkStateDoing, "进行中": WorkStateDoing, "进行": WorkStateDoing,
	"review": WorkStateReview, "验证中": WorkStateReview, "验证": WorkStateReview, "待确认": WorkStateReview, "待验收": WorkStateReview,
	"done": WorkStateDone, "completed": WorkStateDone, "complete": WorkStateDone, "已完成": WorkStateDone, "完成": WorkStateDone,
	"shelved": WorkStateShelved, "blocked": WorkStateShelved, "paused": WorkStateShelved, "已搁置": WorkStateShelved, "搁置": WorkStateShelved,
	"暂缓": WorkStateShelved, "已暂缓": WorkStateShelved,
	"abandoned": WorkStateAbandoned, "dropped": WorkStateAbandoned, "cancelled": WorkStateAbandoned, "canceled": WorkStateAbandoned, "wontfix": WorkStateAbandoned,
	"已废弃": WorkStateAbandoned, "废弃": WorkStateAbandoned, "已取消": WorkStateAbandoned, "取消": WorkStateAbandoned,
}

// NormalizeWorkState 把状态规整成标准 id（接受中文名与常见英文别名）；无法识别时返回空串。
func NormalizeWorkState(s string) string {
	return workStateAliases[strings.ToLower(strings.TrimSpace(s))]
}

var workKindAliases = map[string]string{
	"bug": WorkKindBug, "defect": WorkKindBug, "fix": WorkKindBug, "缺陷": WorkKindBug,
	"feature": WorkKindFeature, "feat": WorkKindFeature, "功能": WorkKindFeature,
	"improve": WorkKindImprove, "improvement": WorkKindImprove, "enhancement": WorkKindImprove, "refactor": WorkKindImprove, "改进": WorkKindImprove,
	"research": WorkKindResearch, "design": WorkKindResearch, "plan": WorkKindResearch, "调研": WorkKindResearch, "方案": WorkKindResearch, "调研与方案": WorkKindResearch,
	"ops": WorkKindOps, "运维": WorkKindOps, "devops": WorkKindOps,
}

// NormalizeWorkKind 把类型规整成标准 id（接受中文名与常见英文别名）；无法识别时返回空串。
func NormalizeWorkKind(s string) string {
	return workKindAliases[strings.ToLower(strings.TrimSpace(s))]
}

var workStageAliases = map[string]string{
	"assess": WorkStageAssess, "assessment": WorkStageAssess, "evaluate": WorkStageAssess, "evaluation": WorkStageAssess, "discuss": WorkStageAssess,
	"评估": WorkStageAssess, "调研": WorkStageAssess, "讨论": WorkStageAssess, "分析": WorkStageAssess,
	"plan": WorkStagePlan, "design": WorkStagePlan, "方案": WorkStagePlan, "设计": WorkStagePlan, "规划": WorkStagePlan,
	"dev": WorkStageDev, "develop": WorkStageDev, "development": WorkStageDev, "implement": WorkStageDev, "implementation": WorkStageDev, "build": WorkStageDev,
	"开发": WorkStageDev, "实现": WorkStageDev, "实施": WorkStageDev,
	"improve": WorkStageImprove, "improvement": WorkStageImprove, "iterate": WorkStageImprove, "iteration": WorkStageImprove, "optimize": WorkStageImprove, "polish": WorkStageImprove,
	"改进": WorkStageImprove, "优化": WorkStageImprove, "迭代": WorkStageImprove, "完善": WorkStageImprove,
}

// NormalizeWorkStage 把阶段规整成标准 id（接受中文名与常见英文别名）；无法识别时返回空串。
// 空串本身也表示「未标注」，调用方需要区分「清除」与「无法识别」时先判断输入是否为空。
func NormalizeWorkStage(s string) string {
	return workStageAliases[strings.ToLower(strings.TrimSpace(s))]
}
