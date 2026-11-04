package model

import "time"

// GroupTrash 是群聊回收站里的一条（#321，Q209 选 a）：一个已归档的群在被删除那一刻的完整快照。
//
// 为什么和会话回收站（WorkflowTrash）是两张表、而不是给那张表加一个「类型」列：旧版本的二进制打开新库时会忽略它不认识的表，
// 但如果在既有的 workflow_trash 里混进群聊条目，旧版本会把它们当成会话去列出、恢复，恢复出来的就是一堆对不上的东西。
// 单独一张只增表，回滚到旧版本时它原样留在库里，什么都不影响。
//
// 快照里有什么：群本身（含它绑定的项目）、全部成员行（含「你」与已离开的）、全部消息行（含系统行，保留序号与编号）、各读者的已读位置。
// 没有的：项目、会话（工作流）、任务、确认项本身——它们从来不属于群，删除时原样不动；群级授权不进快照，而是被撤销，
// 撤销清单（RevokedGrants）只用来在恢复之后告诉用户「这些授权被撤销了」，**恢复不会把授权还回去**。
type GroupTrash struct {
	ID      uint   `gorm:"primaryKey" json:"id"`
	GroupID string `gorm:"size:64;not null;index" json:"group_id"`
	// Title 是删除时的群名（也就是确认框要求输入的名字），只用于「最近删除」列表展示。
	Title string `gorm:"size:256" json:"title"`
	// ProjectID 是删除时群绑定的项目（原样的字符串；跨项目群为空）。
	ProjectID string `gorm:"size:128" json:"project_id,omitempty"`
	// Members / ActiveMembers / Messages 是快照里的成员行数（含「你」与已离开的）、删除时仍在群里的工作流成员数、消息行数（含系统行），
	// 只给列表展示用；恢复时以快照内容为准。
	Members       int `json:"members"`
	ActiveMembers int `json:"active_members"`
	Messages      int `json:"messages"`
	// GrantCount 是被撤销的群级授权条数；RevokedGrants 是这些授权的清单（JSON，只含授权的元数据，不含任何正文）。
	GrantCount    int    `json:"revoked_grants"`
	RevokedGrants string `gorm:"type:text" json:"-"`
	// SizeBytes 是快照（压缩后）占用的字节数。
	SizeBytes int64 `json:"size_bytes"`
	// FormatVersion 是快照格式的版本，将来换格式时靠它区分。
	FormatVersion int       `gorm:"not null;default:1" json:"-"`
	TrashedAt     time.Time `gorm:"index" json:"trashed_at"`
	// ExpiresAt 之后后台清理会把这一条彻底删掉。
	ExpiresAt time.Time `gorm:"index" json:"expires_at"`
	// Payload 是 gzip 压缩的 JSON Lines（逐条记录，恢复时逐条读）；列表接口从不读它。
	Payload []byte `gorm:"type:blob" json:"-"`
}
