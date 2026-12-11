package model

import "time"

// 异步对话模式（#42）的持久化模型。
//
// 默认（同步）模式下，智能体每次汇报都要等用户回复；用户在 hook 芯片里为某个工作流开启「异步对话」之后，
// 智能体可以不阻塞地发布进度与回答（FeedbackSession.Kind = notice）、用 async_ask 提问（可回滚的事带默认值，
// 不可逆的事发 L2 确认卡、批准前不执行），并按用户选定的「授权档位」自行处理可回滚的事。
// 有效模式 = 用户开启 且 最近见过 hook（见 internal/asyncmode）。

const (
	// FeedbackKindFeedback 是常规的阻塞式汇报（库里存空串，保持旧版本读写不变）；
	// FeedbackKindNotice 是异步模式下不阻塞发布的进度 / 回答气泡：没有回复框，发布即完成。
	FeedbackKindFeedback = "feedback"
	FeedbackKindNotice   = "notice"

	// FeedbackNoticeLevelKey 是「重点」级进度通知（#275）：网页上用强调样式显示，要用户滑动确认「已收到」。
	// 普通级不写库（空串），旧版本与旧数据保持原样；只有 kind = notice 的行才可能是重点级。
	// FeedbackNoticeLevelNormal 只用来表示调用方显式传了 normal，不入库。
	FeedbackNoticeLevelKey    = "key"
	FeedbackNoticeLevelNormal = "normal"

	// KeyNoticeLimitPerHour 是每个工作流每滚动一小时最多发布的重点通知条数：重点用多了就不「重点」了，
	// 超出的按普通通知发布（并在回执里说明），不是报错。
	KeyNoticeLimitPerHour = 3

	// 授权档位的风险上限：智能体不必先问就能处理到哪一级。
	// L0 只做读与分析，任何写入都先问；L1 可回滚的改动（工作树内修改、本地提交）直接做。
	// 不可逆的操作（L2）在任何档位下都要用户明确批准才能执行（INV-3）——异步对话里发 L2 确认卡、批准前不执行——
	// 所以没有 L2 档位。
	AuthLevelL0 = "L0"
	AuthLevelL1 = "L1"

	AuthProfileNameMax  = 24
	AuthProfileRulesMax = 240
	AuthProfileMax      = 12
)

// WorkflowMode 记录某个工作流是否开启了异步对话，以及选用的授权档位。每个工作流至多一行，没有行等于「从未开启」。
type WorkflowMode struct {
	WorkflowID   string `gorm:"primaryKey;size:128" json:"workflow_id"`
	AsyncEnabled bool   `gorm:"default:false" json:"async_enabled"`
	// EverEnabled：曾经开启过（关掉之后仍为真）。只有开启过的工作流，回执头里才会出现 mode: 行（INV-2：
	// 没用过异步的工作流，回执与升级之前逐字一致）。
	EverEnabled bool `gorm:"default:false" json:"ever_enabled"`
	// ProfileID 是选用的授权档位；0 或档位已被删除时按默认档位处理。
	ProfileID uint `json:"profile_id"`
	// EnabledAt 是最近一次开启的时间：时间线里的任务更新卡只显示这之后的变化，免得一开启就刷出一屏历史。
	EnabledAt *time.Time `json:"enabled_at,omitempty"`
	// ReplyWindowUntil / ReplyWindowBankSec 是已退役的「回复窗口」（#123）：智能体每发一条新消息就累加一段，用户一回复就清零，
	// 窗口走完才收尾。#376 起收尾只看事实（任务清零、收件箱读完，见 asyncmode.Wrapup），不再有时间窗口，这两列不再读写；
	// 列保留是为了不做破坏性迁移（回滚到旧版本时窗口仍能读到旧值）。
	ReplyWindowUntil   *time.Time `json:"-"`
	ReplyWindowBankSec int        `gorm:"default:0" json:"-"`
	// StrictWrapupOff：用户在这个会话上关掉了「严格收尾门」（#232 D2）。默认 false = 开着：本会话名下还有未完成
	// （待办 / 进行中 / 验证中）的任务就还不能收尾，且不按时间截断——「做完所有非搁置任务再结束会话」；
	// 关掉后未完成任务不再挡收尾（#376 起没有回复窗口，也就没有「老口径」，只剩收件箱未读还会挡）。取反存储，老库升级后自然是「开着」。
	StrictWrapupOff bool `gorm:"default:false" json:"strict_wrapup_off,omitempty"`
	// GateReleased：用户点了「本次放行」，允许智能体带着未完成的任务（与没接上的答复）收尾。
	// 「一次」的含义：用户下一次回复、改收尾门开关、或未完成任务清零时自动复位，不留成永久开关。
	GateReleased bool `gorm:"default:false" json:"gate_released,omitempty"`
	// StopNoteAt / StopNoteN（#376）：stop hook 把「收尾追问」用完了（最后一次提醒已发出、或轮数用完后放行），
	// 而本会话仍有 StopNoteN 项没做完——Web 上留一条可见的记录，让「带着未完成任务结束」不再悄无声息。
	// 用户下一次回复、改收尾门开关、或这些项清零时复位。
	StopNoteAt *time.Time `json:"stop_note_at,omitempty"`
	StopNoteN  int        `gorm:"default:0" json:"stop_note_n,omitempty"`
	// ToldSig 是最近一次告诉智能体的「模式签名」（见 asyncmode.Signature）：模式或档位变了、而智能体还没被告知时，
	// 下一次任意工具回执会补一段说明（只提醒一次），让它在工作中途就知道升级 / 降级了。
	ToldSig   string    `gorm:"size:64" json:"-"`
	UpdatedAt time.Time `json:"updated_at"`
}

// WorkflowHookSeen 记下某个工作流的编辑器 hook 最近一次来过的时间，唯一目的是让 Hub 重启后不丢（#103）。
// 写入有节流（同一工作流最多每分钟一次，见 store.HookSeenPersistEvery），所以落库的时间最多比真实时间旧一分钟：
// 重启后恢复出来的值只会偏旧、不会偏新——对 60 分钟的新鲜度窗口可以忽略，而且方向是安全的。
type WorkflowHookSeen struct {
	WorkflowID string    `gorm:"primaryKey;size:128" json:"workflow_id"`
	SeenAt     time.Time `gorm:"not null;index" json:"seen_at"`
}

// AuthProfile 是全局的授权档位：异步模式下取代「讨论 / 方案 / 开发」阶段提示词，告诉智能体哪些事可以直接做。
// 默认有一档「标准授权」，其余由用户手动添加；工作流各自选择当前档位。
type AuthProfile struct {
	ID    uint   `gorm:"primaryKey" json:"id"`
	Name  string `gorm:"size:96;uniqueIndex;not null" json:"name"`
	Level string `gorm:"size:4;not null;default:'L1'" json:"level"`
	// Rules 是写给智能体看的规则摘要（回执里的 auth: 行整行不超过 300 字，名称与档位占用一部分）。
	Rules     string    `gorm:"size:960;not null" json:"rules"`
	IsDefault bool      `gorm:"default:false" json:"is_default"`
	Sort      int       `gorm:"default:0" json:"sort"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
