package model

import "time"

// EmbedCredential 是在线嵌入服务的 API Key，密封后保存（#266 第 2 步，见 internal/embedding/vault.go）。
//
// 单独成表而不是放进 system_settings：后者可能被整体读取或导出，独立的表不会被误带出去。
// 每个字段都标 json:"-"：这张表的任何行都不该被序列化到接口或日志里，连密文也不例外。
// 主密钥在数据目录的 master.key 文件里，不在库里——所以只拿到数据库文件（备份、回滚点）读不出密钥。
type EmbedCredential struct {
	Name      string    `gorm:"primaryKey;size:32" json:"-"`
	Sealed    string    `gorm:"type:text;not null" json:"-"` // v1:… AES-256-GCM 密文，AAD 绑定 BoundHost
	Last4     string    `gorm:"size:4" json:"-"`             // 给界面看的末四位；密钥太短时为空
	BoundHost string    `gorm:"size:255;not null" json:"-"`  // 密钥所属服务的 主机:端口
	UpdatedAt time.Time `json:"-"`
}

// EmbedUsage 是嵌入服务按天（Hub 本地日期）的用量。次数包含失败的尝试；超过 400 天的行在写入时顺手清理。
type EmbedUsage struct {
	Day       string    `gorm:"primaryKey;size:10" json:"day"` // YYYY-MM-DD
	Requests  int64     `gorm:"not null;default:0" json:"requests"`
	Tokens    int64     `gorm:"not null;default:0" json:"tokens"`
	Errors    int64     `gorm:"not null;default:0" json:"errors"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ---- 语义检索第二部分（#266 步骤 2b）：勾选的项目、已嵌入的条目、向量块 ----
//
// 三张表都是「派生数据」：丢了可以从源数据重建（要重新花 token）；它们不进归档导出，也不参与回滚点以外的任何同步。

// EmbedProject 是勾选了语义检索的项目。取消勾选 = 删行并清掉只因它而存在的向量（V8：撤回同意即删）。
type EmbedProject struct {
	ProjectID uint      `gorm:"primaryKey;autoIncrement:false" json:"project_id"`
	EnabledAt time.Time `json:"enabled_at"`
}

// EmbedEntry 是一个已处理的源条目：已嵌入（ok）或判定为不嵌入（skipped：太短 / 几乎全是被隐去的内容）。
//
// Kind 与 Ref 同词法索引（文档 / 任务 / 确认项 / 会话汇报按各自主键；群消息是 "<会话 ID>/<段号>"，一段 200 条消息）。
// WorkflowID / ProjectID / ConversationID 是嵌入时源行归属的快照，只用来在内存里先筛范围；
// 命中交出去之前仍按源行的真实归属再核一遍（V4）。
type EmbedEntry struct {
	Kind           string    `gorm:"primaryKey;size:16" json:"kind"`
	Ref            string    `gorm:"primaryKey;size:128" json:"ref"`
	FP             string    `gorm:"size:255" json:"-"`                           // 源版本戳（与词法索引同一份 SQL 表达式）
	TextHash       string    `gorm:"size:40" json:"-"`                            // 清洗后「标题 + 正文」的哈希
	Sig            string    `gorm:"size:200;index:idx_embed_entry_sig" json:"-"` // 模型|维度；与当前配置不同的向量不参与查询
	Chunks         int       `json:"chunks"`
	State          string    `gorm:"size:16" json:"state"` // ok | skipped
	Truncated      bool      `json:"truncated"`
	ChunkCap       int       `gorm:"not null;default:0" json:"-"` // 嵌入时的单条块数上限（0 = 旧数据，按 200 算）；上限提高时据此只重做被截断的条目
	WorkflowID     string    `gorm:"size:100" json:"-"`
	ProjectID      uint      `json:"-"`
	ConversationID string    `gorm:"size:100" json:"-"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// EmbedChunk 是一块的向量：先 L2 归一化，再按向量内最大绝对值做对称 int8 量化（Scale = 最大值 / 127）。
// 不存块的原文：要片段时用回源后的活文本按同一个确定性切块函数重切，取第 Seq 块。
type EmbedChunk struct {
	ID    uint    `gorm:"primaryKey" json:"-"`
	Kind  string  `gorm:"size:16;not null;uniqueIndex:uq_embed_chunk,priority:1" json:"-"`
	Ref   string  `gorm:"size:128;not null;uniqueIndex:uq_embed_chunk,priority:2" json:"-"`
	Seq   int     `gorm:"not null;uniqueIndex:uq_embed_chunk,priority:3" json:"-"`
	Hash  string  `gorm:"size:40;not null" json:"-"`
	Dims  int     `gorm:"not null" json:"-"`
	Scale float32 `gorm:"not null" json:"-"`
	Vec   []byte  `gorm:"type:blob;not null" json:"-"`
}
