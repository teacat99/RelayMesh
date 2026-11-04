package model

import "time"

// WorkflowTrash 是会话回收站里的一条（#292）：整条会话（工作流）在被删除那一刻的完整快照。
//
// 为什么是「快照 + 删原行」而不是给原行打删除标记：会话相关的查询散在几十处（侧栏、搜索、项目成员、用量统计、MCP 工具……），
// 逐处加「排除已删除」迟早会漏一处，让删掉的内容在某个角落冒出来；把整条会话搬进这张表，原表里就真的没有它了，
// 现有的所有查询都不用改，也就不会漏。恢复时再把快照原样放回去。
//
// 快照里有什么：这条会话的全部轮次（含截图）、追加指令（含截图）、阶段状态、检查点、备忘、草稿与草稿图片、自定义会话名。
// 没有的（删除时原样留在库里，不属于「会话本身」）：任务清单里的任务、项目文档、群聊里的发言、审计记录；
// 也不含场景模式、提示词参数、确认项、终端记录等「按工作流编号挂着」的杂项，它们不跟着会话走，恢复后自然还在。
//
// 只增表：旧版本二进制打开新库时忽略它，不影响任何已有数据。
type WorkflowTrash struct {
	ID         uint   `gorm:"primaryKey" json:"id"`
	WorkflowID string `gorm:"size:128;not null;index" json:"workflow_id"`
	// Title 是删除时的会话名（自定义名 > 最近一轮的标题 > 工作流编号），只用于「最近删除」列表展示。
	Title            string `gorm:"size:256" json:"title"`
	ProjectDirectory string `gorm:"size:512" json:"project_directory,omitempty"`
	HostName         string `gorm:"size:128" json:"host_name,omitempty"`
	// Rounds / Queued / Images 是快照里的轮次数、追加指令数、截图张数（只给列表展示用，恢复时以快照内容为准）。
	Rounds int `json:"rounds"`
	Queued int `json:"queued"`
	Images int `json:"images"`
	// SizeBytes 是快照（压缩后）占用的字节数。
	SizeBytes int64 `json:"size_bytes"`
	// FormatVersion 是快照格式的版本，将来换格式时靠它区分。
	FormatVersion int       `gorm:"not null;default:1" json:"-"`
	TrashedAt     time.Time `gorm:"index" json:"trashed_at"`
	// ExpiresAt 之后后台清理会把这一条彻底删掉。
	ExpiresAt time.Time `gorm:"index" json:"expires_at"`
	// Payload 是 gzip 压缩的 JSON Lines（逐条记录，恢复时逐条读，不必一次装进内存）；列表接口从不读它。
	Payload []byte `gorm:"type:blob" json:"-"`
}
