package archive

// 压缩包格式的名字与版本。字段只增不改不删；要做不兼容的改动时升 FormatVersion。
const (
	FormatName    = "relaymesh-project-archive"
	FormatVersion = 1
	// FormatVersionIncremental 是增量包的版本：它的文件只含相对某个基线新增 / 改动的记录，不能当完整包读，
	// 所以用不同的版本号——只认识版本 1 的读取器会直接拒绝它，而不是把一个残缺的包当成完整的。
	FormatVersionIncremental = 2
	// ModeIncremental 是清单 mode 字段在增量包里的取值；完整包没有这个字段。
	ModeIncremental = "incremental"
	// ManifestName 是压缩包里清单的路径；它写在最后，列出其余所有文件的校验和。
	ManifestName = "manifest.json"
)

// ExcludedScope 写进清单，让读压缩包的人一眼看到「这个版本没有包含什么」。
var ExcludedScope = []string{
	"图片原文件（记录里只有名字、格式、哈希与尺寸）",
	"群消息的 @ 投递记录（chat_mention 收件箱行）",
	"终端与执行日志",
	"凭据、令牌与系统设置（任何时候都不导出）",
}

// ManifestDir 是项目登记的一个（主机，目录）。
type ManifestDir struct {
	Host string `json:"host"`
	Path string `json:"path"`
}

// ManifestProject 是被导出的项目。
type ManifestProject struct {
	ID          uint          `json:"id"`
	Slug        string        `json:"slug"`
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Dirs        []ManifestDir `json:"dirs"`
	CreatedAt   string        `json:"created_at"`
	ArchivedAt  string        `json:"archived_at,omitempty"`
}

// ManifestScope 记下这次导出的取舍，续导时照着它接。
type ManifestScope struct {
	AfterSeq int64    `json:"after_seq"`
	Groups   []string `json:"groups"` // 空 = 范围内的全部群
	// Include 只在「部分类别」的导出里出现（规整后的类别，固定顺序，含总是在包里的 workflows）；没有它 = 全部类别。
	Include []string `json:"include,omitempty"`
}

// Watermark 是导出开始时各类数据的水位：之后新增的内容不在这次包里，续导从这里接。
type Watermark struct {
	GroupLastSeq     map[string]int64 `json:"group_last_seq"`
	InboxMaxID       uint             `json:"inbox_max_id"`
	ConfirmMaxID     uint             `json:"confirm_max_id"`
	TaskMaxID        uint             `json:"task_max_id"`
	SessionsMaxRowID int64            `json:"sessions_max_rowid"`
}

// Counts 是各类记录的条数，应与对应 jsonl 的记录数一致。
type Counts struct {
	Workflows     int `json:"workflows"`
	Groups        int `json:"groups"`
	GroupMessages int `json:"group_messages"`
	Tasks         int `json:"tasks"`
	TaskModules   int `json:"task_modules"`
	Confirms      int `json:"confirms"`
	Inbox         int `json:"inbox"`
	Sessions      int `json:"sessions"`
	Docs          int `json:"docs"`
}

// IDRange 是一类记录的编号区间。
type IDRange struct {
	First uint `json:"first"`
	Last  uint `json:"last"`
}

// SeqRange 是一个群里导出的消息区间。
type SeqRange struct {
	FirstSeq int64  `json:"first_seq"`
	LastSeq  int64  `json:"last_seq"`
	FirstID  string `json:"first_id"`
	LastID   string `json:"last_id"`
}

// IDRanges 汇总各类记录的编号区间，方便与库里的最大编号对账。
type IDRanges struct {
	Inbox         *IDRange            `json:"inbox,omitempty"`
	Confirms      *IDRange            `json:"confirms,omitempty"`
	Tasks         *IDRange            `json:"tasks,omitempty"`
	GroupMessages map[string]SeqRange `json:"group_messages"`
}

// Manifest 是 manifest.json。除 exported_at 与 hub_version 外，同样的数据得到同样的内容。
type Manifest struct {
	Format        string          `json:"format"`
	FormatVersion int             `json:"format_version"`
	ExportedAt    string          `json:"exported_at"`
	HubVersion    string          `json:"hub_version,omitempty"`
	Project       ManifestProject `json:"project"`
	Scope         ManifestScope   `json:"scope"`
	Watermark     Watermark       `json:"watermark"`
	Counts        Counts          `json:"counts"`
	IDRanges      IDRanges        `json:"id_ranges"`
	// DocRenames 只在有文档因为路径只差大小写（在不分大小写的文件系统上解压会互相覆盖）而被改名时出现。
	DocRenames []DocRename `json:"doc_renames,omitempty"`
	Files      []FileEntry `json:"files"`
	Excluded   []string    `json:"excluded"`

	// 下面几项只在「登记了基线」的导出（用令牌导出）或增量包 / 合并结果里出现；网页导出的清单没有它们，字节与以前相同。
	//
	// Mode 只在增量包里是 "incremental"。增量包的 counts / id_ranges / watermark 与完整包同义：
	// 是「导出那一刻整个项目」的状态，而不是这个包里的文件条数——文件里有什么看 Delta 与 files[].records。
	Mode string `json:"mode,omitempty"`
	// Baseline 是这次导出登记的基线（之后可以用它的编号做增量的起点）。
	Baseline *BaselineRef `json:"baseline,omitempty"`
	// BasedOn 与 Before 只在增量包里：基于哪个基线 / 哪个包，以及那一刻的水位。
	BasedOn *BasedOn   `json:"based_on,omitempty"`
	Before  *Watermark `json:"before,omitempty"`
	// Delta 只在增量包里：各类记录相对基线新增、改动、删除了多少条。
	Delta *DeltaSet `json:"delta,omitempty"`
	// MergedFrom 只在离线合并的结果里：它是由哪些包按什么顺序合出来的。
	MergedFrom []MergedFrom `json:"merged_from,omitempty"`
}

// BaselineRef 是一次导出登记的基线：编号、种类（完整 / 增量）、增量时它基于的基线。
type BaselineRef struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Parent string `json:"parent,omitempty"`
}

// 基线的种类。
const (
	BaselineFull        = "full"
	BaselineIncremental = "incremental"
)

// BasedOn 说明增量包基于哪个包：基线编号，以及那个包的 manifest.json 的 SHA-256。离线按它把包串成链。
type BasedOn struct {
	BaselineID     string `json:"baseline_id"`
	ManifestSHA256 string `json:"manifest_sha256"`
}

// DeltaCount 是一类记录相对基线的变化条数。Changed 包含「整份重发」的文件里没变的记录，
// 所以 Added + Changed 恒等于这一类 delta 文件里的记录总数。
type DeltaCount struct {
	Added   int `json:"added"`
	Changed int `json:"changed"`
	Deleted int `json:"deleted"`
}

// DeltaSet 按类别汇总增量包的变化条数。类别名：workflows、groups、group_messages、tasks、task_modules、confirms、inbox、sessions、docs。
type DeltaSet map[string]DeltaCount

// MergedFrom 记合并结果来自的一个包。
type MergedFrom struct {
	Mode           string `json:"mode"`
	ManifestSHA256 string `json:"manifest_sha256"`
	ExportedAt     string `json:"exported_at"`
}

// DocRename 记一次文档改名：From 是文档在项目里的原路径，To 是它在 docs/ 下的实际路径（不含 docs/ 前缀）。
type DocRename struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Problem 是核对压缩包时发现的一个问题。
type Problem struct {
	Path   string `json:"path,omitempty"`
	Reason string `json:"reason"`
}

func (p Problem) String() string {
	if p.Path == "" {
		return p.Reason
	}
	return p.Path + "：" + p.Reason
}
