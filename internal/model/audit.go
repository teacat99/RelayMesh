package model

import "time"

// 审计与授权（#114，设计稿 06 §7）。

// 审计结果：allow 放行；deny 被拒绝（audit 档里表示「若启用 enforce 会被拒绝」）；assumed 调用方没有身份断言，按工作流绑定推断。
const (
	AuditAllow   = "allow"
	AuditDeny    = "deny"
	AuditAssumed = "assumed"
)

// 审计动作（设计稿 06 §7.6）。审计从不记录文档正文与聊天正文。
const (
	AuditDocWrite         = "doc.write"
	AuditDocDelete        = "doc.delete"
	AuditDocReadCross     = "doc.read.cross"
	AuditCrossWrite       = "write.cross" // 非文档的跨工作流写（任务、会话数据等），被授权放行时记录
	AuditGrant            = "grant"
	AuditRevoke           = "revoke"
	AuditACLDenied        = "acl.denied"
	AuditArtifactDataSet  = "artifact.data_write"
	AuditGroupCreate      = "group.create"
	AuditGroupMemberAdd   = "group.member_add"
	AuditGroupMemberRm    = "group.member_remove"
	AuditGroupCooling     = "group.cooling"
	AuditWakeManual       = "wake.manual"
	AuditLauncherRun      = "launcher.run" // 项目管理 Agent 经 MCP 运行了预设（#179）：范围 tasks，allow = 提交成功，deny = 被拒绝
	AuditIdentityRename   = "identity.rename"
	AuditIdentityDisable  = "identity.disable"
	AuditProjectCreate    = "project.create"
	AuditProjectUpdate    = "project.update"
	AuditProjectDirAdd    = "project.dir_add"
	AuditProjectDirRemove = "project.dir_remove"
	AuditProjectMigrate   = "project.migrate"
	AuditProjectExport    = "project.export" // 导出项目归档（#270）：Detail 只记范围与数量，不含正文；经 MCP 令牌导出（#272）时 detail.via = "mcp"
	AuditArchiveGrant     = "archive.grant"  // 用户给一把令牌授予了导出这个项目归档的权限（#272）：Target = 令牌名称，Detail = 令牌编号
	AuditArchiveRevoke    = "archive.revoke" // 令牌导出这个项目归档的权限被收回（关掉权限位、移出项目名单、停用或删除令牌）
	AuditModuleWrite      = "module.write"

	// 可选语义检索的设置（#266 第 2 步）：范围 search/semantic。Detail 只记改了哪些字段名、操作类型与「开 / 关」，
	// 从不含 API Key、服务地址的路径与取值；Target 只有主机:端口。
	AuditSearchSemanticConfig = "search.semantic_config" // 改了配置（字段名 + 服务主机；allow_private 的开关状态）
	AuditSearchSemanticKey    = "search.semantic_key"    // 保存或清除了 API Key（detail.op = set | clear）
	AuditSearchSemanticTest   = "search.semantic_test"   // 点了「测试连接」（detail.ok / detail.kind）

	// 语义检索的运行（#266 第 2 步 · 2b）。Detail 只记 ID、数量与布尔，从不含任何内容文本、查询词或密钥。
	AuditSearchSemanticEnable  = "search.semantic_enable"  // 总开关（detail.enabled）
	AuditSearchSemanticScope   = "search.semantic_scope"   // 改了勾选范围（detail.added / removed 项目 ID、kinds、deleted_entries）
	AuditSearchSemanticRun     = "search.semantic_run"     // 暂停 / 继续 / 立即检查（detail.op）
	AuditSearchSemanticRebuild = "search.semantic_rebuild" // 确认重建（detail.dropped_entries）
	AuditSearchSemanticClear   = "search.semantic_clear"   // 清除全部向量（detail.entries / chunks）

	// 智能体检索（MCP search 工具，#274）。Detail 只记模式、类型、数量与布尔，**从不含查询词与命中内容**。
	AuditSearchAgentAccess    = "search.agent_access"    // 用户在设置里改了「允许智能体使用全文 / 语义检索」（detail.keyword / semantic）
	AuditAgentSearch          = "search.agent"           // 智能体用 search 工具查了一次（detail.mode / kinds / hits / keyword_hits / semantic_hits / hidden / would_hide …）
	AuditAgentSearchThrottled = "search.agent_throttled" // 一次 search 因超过令牌限额被挡回（detail.mode / which；同一令牌 1 分钟内只记一条）
	AuditSearchAgentQuota     = "search.agent_quota"     // 用户在设置里改了「智能体检索额度」（#303；detail 只有被改的那几项的新值，或 reset: true 表示恢复默认）
	AuditSearchHints          = "search.hints"           // 用户在设置里改了「相关线索」（#303 D；detail 只有被改项的新值——enabled / max / threshold / per_hour，或 reset: true）

	// 会话回收站（#292）：范围 workflow/<工作流编号>。Detail 只记回收站条目编号、轮数、追加条数、截图张数与快照大小，**从不含任何会话正文**；
	// Target 是会话名（用户自己起的名字或最近一轮的标题，不是正文）。
	AuditSessionTrash   = "session.trash"   // 用户把一条已归档的会话移进回收站
	AuditSessionRestore = "session.restore" // 用户从回收站恢复了一条会话
	AuditSessionPurge   = "session.purge"   // 保留期满，后台把回收站里的一条彻底清理（actor = system）
	AuditSessionHost    = "session.host"    // 用户为一个会话固定了主机，或清除了固定（#299；detail 只记旧值 / 新值、改写行数与项目名，不含会话正文）

	// 群聊回收站（#321）：范围 group/<群编号>。Detail 只记回收站条目编号、消息数、成员数、被撤销的授权条数与快照大小，**从不含任何群聊正文**；
	// Target 是群名（用户自己起的名字，不是正文）。被撤销的每条群授权另记一条 revoke（detail.via = group.trash），记在授权所属的项目名下。
	AuditGroupTrash   = "group.trash"   // 用户把一个已归档的群移进回收站
	AuditGroupRestore = "group.restore" // 用户从回收站恢复了一个群（群级授权不会自动恢复）
	AuditGroupPurge   = "group.purge"   // 保留期满，后台把回收站里的一个群彻底清理（actor = system）
)

// AuditEvent 是一条审计记录。ActorLabel 在写入时快照，改名之后历史不变。
type AuditEvent struct {
	ID         uint      `gorm:"primaryKey;autoIncrement" json:"id"`
	At         time.Time `gorm:"not null;index" json:"at"`
	ProjectID  uint      `gorm:"not null;default:0;index" json:"project_id,omitempty"`
	ActorKind  string    `gorm:"size:16;not null" json:"actor_kind"` // human | identity | token | system（token = 持令牌的脚本 / 智能体，署名是令牌名称 + 自报身份，#272）
	ActorRef   string    `gorm:"size:160;not null;index" json:"actor_ref"`
	ActorLabel string    `gorm:"size:200" json:"actor_label,omitempty"`
	Action     string    `gorm:"size:32;not null;index" json:"action"`
	ScopeKind  string    `gorm:"size:16" json:"scope_kind,omitempty"`
	ScopeRef   string    `gorm:"size:256" json:"scope_ref,omitempty"`
	Target     string    `gorm:"size:512" json:"target,omitempty"`
	Result     string    `gorm:"size:8;not null;default:'allow'" json:"result"`
	Detail     string    `gorm:"type:text" json:"detail,omitempty"` // JSON；不含正文
}

// 授权角色（逐级包含）与范围。
const (
	RoleRead    = "read"
	RoleComment = "comment"
	RoleEdit    = "edit"
	RoleManage  = "manage"

	ScopeProject  = "project"
	ScopeModule   = "module"
	ScopeDoc      = "doc"
	ScopeWorkflow = "workflow"
	// ScopeTasks 是项目任务板的管理权（#175 B2c）：被授予的 Agent 是「项目管理 Agent」，能派任务、改所有人的任务。
	// 范围引用 = 项目编号，角色只能是 edit，主体只能是单个 Agent 身份，只有用户能授予（Agent 不能自授、不能转授）。
	ScopeTasks = "tasks"

	PrincipalIdentity = "identity"
	PrincipalGroup    = "group"
)

// ACLGrant 是一条显式授权。「群共享」就是 principal_kind=group、role=read 的一条授权。
type ACLGrant struct {
	ID             uint       `gorm:"primaryKey;autoIncrement" json:"id"`
	ProjectID      uint       `gorm:"not null;default:0;index" json:"project_id,omitempty"`
	PrincipalKind  string     `gorm:"size:16;not null;index:idx_grant_principal,priority:1" json:"principal_kind"`
	PrincipalRef   string     `gorm:"size:160;not null;index:idx_grant_principal,priority:2" json:"principal_ref"`
	ScopeKind      string     `gorm:"size:16;not null;index:idx_grant_scope,priority:1" json:"scope_kind"`
	ScopeRef       string     `gorm:"size:256;not null;index:idx_grant_scope,priority:2" json:"scope_ref"`
	Role           string     `gorm:"size:8;not null" json:"role"`
	GrantedByKind  string     `gorm:"size:16;not null" json:"granted_by_kind"`
	GrantedByRef   string     `gorm:"size:160;not null" json:"granted_by_ref"`
	GrantedByLabel string     `gorm:"size:200" json:"granted_by_label,omitempty"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	RevokedAt      *time.Time `json:"revoked_at,omitempty"`
	Note           string     `gorm:"size:500" json:"note,omitempty"`
}
