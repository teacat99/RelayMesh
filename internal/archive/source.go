// Package archive 把一个项目的「过程信息」（工作流、群聊、任务、确认项、用户追加、会话轮次、文档）
// 打成一个可以脱离 RelayMesh 保存、核对和（以后）重建的压缩包（#270）。
//
// 分层：
//   - 本包只依赖 model 与标准库，不碰数据库：数据从 Source 接口分页取，渲染与打包是纯函数；
//   - 实现 Source 的是 store.ArchiveSource（对着 SQLite 分页读，永不长时间占住唯一的库连接）；
//   - 路由与审计在 internal/api。
//
// 压缩包的契约（字段、文件名、排序、校验和）写在 docs/project-archive.md；这里的代码是它的唯一实现。
package archive

import (
	"context"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// ProjectInfo 是被导出的项目本身。
type ProjectInfo struct {
	ID          uint
	Slug        string
	Name        string
	Description string
	CreatedAt   time.Time
	ArchivedAt  *time.Time
	Dirs        []DirInfo
}

// DirInfo 是项目登记的一个（主机，目录）。
type DirInfo struct {
	Host string
	Path string
}

// 工作流进入导出范围的原因。
const (
	ViaDirectory = "directory" // 最近一条带目录的会话落在项目登记的目录里
	ViaBranch    = "branch"    // 自己的目录不在项目里，但与项目里的工作流有主会话 / 分支关系
)

// 工作流在分支关系里的角色。
const (
	RoleMain   = "main"
	RoleBranch = "branch"
	RoleNone   = "none"
)

// WorkflowInfo 是范围内的一个工作流。
type WorkflowInfo struct {
	ID        string
	Title     string
	Host      string
	Directory string
	Via       string
	// Branch 非空 = 它是别人的分支（含已关闭的关系）。
	Branch *model.WorkflowBranch
	// Branches 是它作为主会话时名下的分支工作流编号（含已关闭的关系），升序。
	Branches []string
	FirstAt  time.Time
	LastAt   time.Time
	Rounds   int
}

// GroupMember 是群成员加上界面上显示的名字（名字取工作流的显示标题）。
type GroupMember struct {
	model.ConversationMember
	Name string
}

// GroupInfo 是范围内的一个群：绑定了本项目，或有范围内的工作流做过成员。
type GroupInfo struct {
	model.Conversation
	Members []GroupMember
}

// SessionRow 是一行会话轮次：RowID 是库里的追加序（分页游标），Images 已去掉图片本体（只剩名字 / 哈希 / 尺寸）。
type SessionRow struct {
	RowID int64
	model.FeedbackSession
}

// TaskSet 是任务板导出：规划树加全部任务（含已完成、已搁置）。
type TaskSet struct {
	// Boards 是涉及的任务板键（项目板，以及范围内工作流各自还留着任务的独立板），升序。
	Boards  []string
	Modules []model.WorkModule // Path 已填
	// Items 按（板，序号）升序；Updates 按时间线先后升序，Sessions 只带会话编号，ModulePath / ParentSeq 已填。
	Items []model.WorkItem
}

// DocFile 是 docs/ 下的一个文件（正文已含决策结果表）。Generated 为真的是导出时生成的目录文件（INDEX），不算项目文档。
type DocFile struct {
	Path      string // 压缩包内 docs/ 之后的相对路径，已规整
	Content   []byte
	Generated bool
}

// Source 是导出要读的数据。所有方法都要能在 ctx 取消时尽快返回；分页方法每次只拿一页，不得在返回后还占着数据库连接。
type Source interface {
	Project() ProjectInfo
	Workflows(ctx context.Context) ([]WorkflowInfo, error)
	Groups(ctx context.Context) ([]GroupInfo, error)
	// GroupLastSeq 是群里当前最大的消息序号（没有消息 = 0）；导出开始时取一次，作为这次导出的水位。
	GroupLastSeq(ctx context.Context, groupID string) (int64, error)
	// GroupMessages 取 afterSeq < seq <= uptoSeq 的消息，按 seq 升序，最多 limit 条；含系统行，不做成员可见性裁剪。
	GroupMessages(ctx context.Context, groupID string, afterSeq, uptoSeq int64, limit int) ([]model.ChatMessage, error)
	Tasks(ctx context.Context) (*TaskSet, error)
	// Confirms 返回范围内全部确认项，按（工作流，序号）升序。
	Confirms(ctx context.Context) ([]model.ConfirmItem, error)
	// InboxIDs 返回范围内全部「用户追加」行的编号（升序，排除群消息投递 chat_mention）；InboxRows 按编号取行（图片只剩元数据）。
	InboxIDs(ctx context.Context) ([]uint, error)
	InboxRows(ctx context.Context, ids []uint) ([]model.QueuedFeedback, error)
	// SessionsMaxRowID 是会话轮次的当前最大追加序（水位）；Sessions 取一个工作流 afterRowID < rowid <= uptoRowID 的行，升序，最多 limit 行。
	SessionsMaxRowID(ctx context.Context) (int64, error)
	Sessions(ctx context.Context, workflowID string, afterRowID, uptoRowID int64, limit int) ([]SessionRow, error)
}
