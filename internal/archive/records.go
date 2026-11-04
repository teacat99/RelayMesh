package archive

import (
	"strconv"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 这个文件定义压缩包里每一种 jsonl 记录的形状。字段名、字段顺序就是对外契约（docs/project-archive.md）：
// 顺序由结构体声明决定，同样的输入因此得到逐字节相同的输出；改动字段前先看那份文档里的「兼容规则」。

// ts 把时间写成 UTC 的 RFC 3339（纳秒按需保留）；零值写成空串，配合 omitempty 就是「没有这个字段」。
func ts(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func tsPtr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return ts(*t)
}

// ---------------------------------------------------------------- 工作流

// BranchRecord 是分支对主会话的关系。
type BranchRecord struct {
	Parent        string             `json:"parent"`
	CreatedBy     string             `json:"created_by"`
	Status        string             `json:"status"`
	Expose        model.BranchExpose `json:"expose"`
	CopyUserNotes bool               `json:"copy_user_notes"`
	CreatedAt     string             `json:"created_at"`
	ClosedAt      string             `json:"closed_at,omitempty"`
}

// WorkflowRecord 是 workflows.jsonl 的一行。
type WorkflowRecord struct {
	Workflow       string        `json:"workflow"`
	Title          string        `json:"title,omitempty"`
	Role           string        `json:"role"`
	Via            string        `json:"via"`
	Host           string        `json:"host,omitempty"`
	Directory      string        `json:"directory,omitempty"`
	Branch         *BranchRecord `json:"branch,omitempty"`
	Branches       []string      `json:"branches,omitempty"`
	Rounds         int           `json:"rounds"`
	CreatedAt      string        `json:"created_at,omitempty"`
	LastActivityAt string        `json:"last_activity_at,omitempty"`
	SessionsFile   string        `json:"sessions_file,omitempty"`
}

func workflowRecord(w WorkflowInfo, sessionsFile string) WorkflowRecord {
	r := WorkflowRecord{
		Workflow: w.ID, Title: w.Title, Role: RoleNone, Via: w.Via, Host: w.Host, Directory: w.Directory,
		Rounds: w.Rounds, CreatedAt: ts(w.FirstAt), LastActivityAt: ts(w.LastAt), SessionsFile: sessionsFile,
	}
	if w.Branch != nil {
		r.Role = RoleBranch
		r.Branch = &BranchRecord{
			Parent: w.Branch.ParentWorkflowID, CreatedBy: w.Branch.CreatedBy, Status: w.Branch.Status,
			Expose: w.Branch.Expose, CopyUserNotes: w.Branch.CopyUserNotes,
			CreatedAt: ts(w.Branch.CreatedAt), ClosedAt: tsPtr(w.Branch.ClosedAt),
		}
	} else if len(w.Branches) > 0 {
		r.Role = RoleMain
	}
	if len(w.Branches) > 0 {
		r.Branches = w.Branches
	}
	return r
}

// ---------------------------------------------------------------- 群聊

// GroupMemberRecord 是群成员。
type GroupMemberRecord struct {
	Kind       string `json:"kind"`
	Ref        string `json:"ref"`
	Name       string `json:"name,omitempty"`
	Role       string `json:"role"`
	AddedBy    string `json:"added_by,omitempty"`
	JoinedAt   string `json:"joined_at"`
	LeftAt     string `json:"left_at,omitempty"`
	PushPolicy string `json:"push_policy,omitempty"`
}

// GroupExported 说明这次导出了这个群的哪一段消息，调用方据此续导（after_seq = ToSeq）。
type GroupExported struct {
	File         string `json:"file"`
	MarkdownFile string `json:"markdown_file"`
	AfterSeq     int64  `json:"after_seq"`
	FromSeq      int64  `json:"from_seq,omitempty"`
	ToSeq        int64  `json:"to_seq,omitempty"`
	Count        int    `json:"count"`
	FirstID      string `json:"first_id,omitempty"`
	LastID       string `json:"last_id,omitempty"`
	FirstAt      string `json:"first_at,omitempty"`
	LastAt       string `json:"last_at,omitempty"`
}

// GroupRecord 是 groups.jsonl 的一行。
type GroupRecord struct {
	Group      string              `json:"group"`
	Title      string              `json:"title"`
	Kind       string              `json:"kind"`
	ProjectID  string              `json:"project_id,omitempty"`
	CreatedBy  string              `json:"created_by,omitempty"`
	CreatedAt  string              `json:"created_at"`
	ArchivedAt string              `json:"archived_at,omitempty"`
	Members    []GroupMemberRecord `json:"members"`
	LastSeq    int64               `json:"last_seq"`
	Exported   GroupExported       `json:"exported"`
}

// SenderRecord 是群消息的发送者。
type SenderRecord struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref,omitempty"`
	Name string `json:"name,omitempty"`
}

// GroupMessageRecord 是 groups/<群>.jsonl 的一行。每行都带群编号，所以单独拿出一行也能看懂；
// 文件里只有消息、没有表头，因此「旧文件 + 续导的文件 = 全量文件」。
type GroupMessageRecord struct {
	Group    string       `json:"group"`
	ID       string       `json:"id"`
	Seq      int64        `json:"seq"`
	At       string       `json:"at"`
	Sender   SenderRecord `json:"sender"`
	Kind     string       `json:"kind"`
	Text     string       `json:"text"`
	Mentions []string     `json:"mentions,omitempty"`
	ReplyTo  string       `json:"reply_to,omitempty"`
}

// senderName 给发送者起一个写进文档里的名字：用户、系统用固定词，工作流用成员表里的名字。
func senderName(kind, ref string, names map[string]string) string {
	switch kind {
	case model.ChatSenderHuman:
		return "用户"
	case model.ChatSenderSystem:
		return "系统"
	}
	if n := strings.TrimSpace(names[ref]); n != "" {
		return n
	}
	return ref
}

func groupMessageRecord(groupID string, m model.ChatMessage, names map[string]string) GroupMessageRecord {
	return GroupMessageRecord{
		Group: groupID, ID: "m:" + strconv.FormatUint(uint64(m.ID), 10), Seq: m.Seq, At: ts(m.CreatedAt),
		Sender: SenderRecord{Kind: m.SenderKind, Ref: m.SenderRef, Name: senderName(m.SenderKind, m.SenderRef, names)},
		Kind:   m.Kind, Text: m.Body, Mentions: []string(m.Mentions), ReplyTo: m.ReplyTo,
	}
}

func groupMemberNames(g GroupInfo) map[string]string {
	out := make(map[string]string, len(g.Members))
	for _, m := range g.Members {
		if m.MemberKind == model.MemberKindWorkflow {
			out[m.MemberRef] = m.Name
		}
	}
	return out
}

func groupRecord(g GroupInfo, lastSeq int64, exp GroupExported) GroupRecord {
	r := GroupRecord{
		Group: g.ID, Title: g.Title, Kind: g.Kind, ProjectID: g.ProjectID, CreatedBy: g.CreatedBy,
		CreatedAt: ts(g.CreatedAt), ArchivedAt: tsPtr(g.ArchivedAt), LastSeq: lastSeq, Exported: exp,
		Members: make([]GroupMemberRecord, 0, len(g.Members)),
	}
	for _, m := range g.Members {
		r.Members = append(r.Members, GroupMemberRecord{
			Kind: m.MemberKind, Ref: m.MemberRef, Name: m.Name, Role: m.Role, AddedBy: m.AddedBy,
			JoinedAt: ts(m.JoinedAt), LeftAt: tsPtr(m.LeftAt), PushPolicy: m.PushPolicy,
		})
	}
	return r
}

// ---------------------------------------------------------------- 任务

// TaskUpdateRecord 是任务时间线上的一条。
type TaskUpdateRecord struct {
	At            string `json:"at"`
	Actor         string `json:"actor"`
	ActorWorkflow string `json:"actor_workflow,omitempty"`
	Session       string `json:"session,omitempty"`
	From          string `json:"from,omitempty"`
	To            string `json:"to,omitempty"`
	Text          string `json:"text,omitempty"`
	Event         string `json:"event,omitempty"`
}

// TaskRecord 是 tasks.jsonl 的一行。序号在板内唯一，所以（board，seq）才是任务的身份；ref 是界面和提交说明里的 #N。
type TaskRecord struct {
	Board       string             `json:"board"`
	Seq         int                `json:"seq"`
	Ref         string             `json:"ref"`
	ID          uint               `json:"id"`
	Workflow    string             `json:"workflow"`
	Title       string             `json:"title"`
	Kind        string             `json:"kind"`
	State       string             `json:"state"`
	Stage       string             `json:"stage,omitempty"`
	Percent     *int               `json:"percent,omitempty"`
	Module      string             `json:"module,omitempty"`
	Labels      []string           `json:"labels,omitempty"`
	Refs        []string           `json:"refs,omitempty"`
	Description string             `json:"description,omitempty"`
	Progress    string             `json:"progress,omitempty"`
	Conclusion  string             `json:"conclusion,omitempty"`
	ParentSeq   int                `json:"parent_seq,omitempty"`
	CreatedBy   string             `json:"created_by"`
	Assignee    string             `json:"assignee,omitempty"`
	AssignedBy  string             `json:"assigned_by,omitempty"`
	ClaimState  string             `json:"claim_state,omitempty"`
	AssignedAt  string             `json:"assigned_at,omitempty"`
	AcceptedAt  string             `json:"accepted_at,omitempty"`
	CreatedAt   string             `json:"created_at"`
	UpdatedAt   string             `json:"updated_at"`
	ClosedAt    string             `json:"closed_at,omitempty"`
	Updates     []TaskUpdateRecord `json:"updates,omitempty"`
	Sessions    []string           `json:"sessions,omitempty"`
}

// TaskModuleRecord 是 task-modules.jsonl 的一行（任务板的规划树：模块与功能）。
type TaskModuleRecord struct {
	Board       string `json:"board"`
	Path        string `json:"path"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Depth       int    `json:"depth"`
	Sort        int    `json:"sort"`
	Workflow    string `json:"workflow,omitempty"`
	CreatedAt   string `json:"created_at"`
}

func taskRecord(it model.WorkItem) TaskRecord {
	r := TaskRecord{
		Board: it.BoardKey, Seq: it.Seq, Ref: "#" + strconv.Itoa(it.Seq), ID: it.ID, Workflow: it.WorkflowID,
		Title: it.Title, Kind: it.Kind, State: it.State, Stage: it.Stage, Percent: it.Percent, Module: it.ModulePath,
		Labels: []string(it.Labels), Refs: []string(it.Refs), Description: it.Description, Progress: it.Progress,
		Conclusion: it.Conclusion, ParentSeq: it.ParentSeq, CreatedBy: it.CreatedBy,
		Assignee: it.AssigneeWorkflowID, AssignedBy: it.AssignedByWorkflowID, ClaimState: it.ClaimState,
		AssignedAt: tsPtr(it.AssignedAt), AcceptedAt: tsPtr(it.AcceptedAt),
		CreatedAt: ts(it.CreatedAt), UpdatedAt: ts(it.UpdatedAt), ClosedAt: tsPtr(it.ClosedAt),
	}
	for _, u := range it.Updates {
		r.Updates = append(r.Updates, TaskUpdateRecord{
			At: ts(u.CreatedAt), Actor: u.ActorKind, ActorWorkflow: u.ActorWorkflowID, Session: u.SessionID,
			From: u.FromState, To: u.ToState, Text: u.Text, Event: u.Event,
		})
	}
	for _, s := range it.Sessions {
		r.Sessions = append(r.Sessions, s.SessionID)
	}
	return r
}

func taskModuleRecord(m model.WorkModule) TaskModuleRecord {
	return TaskModuleRecord{
		Board: m.BoardKey, Path: m.Path, Name: m.Name, Description: m.Description, Depth: m.Depth, Sort: m.Sort,
		Workflow: m.WorkflowID, CreatedAt: ts(m.CreatedAt),
	}
}

// ---------------------------------------------------------------- 确认项

// ConfirmAnswerRecord 是确认项的答复：选了哪些选项、备注、自定义答复、谁签的字。
type ConfirmAnswerRecord struct {
	Options []string `json:"options"`
	Note    string   `json:"note,omitempty"`
	Custom  string   `json:"custom,omitempty"`
	By      string   `json:"by"`
}

// ConfirmRecord 是 confirms.jsonl 的一行。
type ConfirmRecord struct {
	Workflow      string                   `json:"workflow"`
	Seq           int                      `json:"seq"`
	Ref           string                   `json:"ref"`
	ID            uint                     `json:"id"`
	Kind          string                   `json:"kind"`
	Title         string                   `json:"title"`
	Body          string                   `json:"body,omitempty"`
	Options       []model.ConfirmOption    `json:"options"`
	Multi         bool                     `json:"multi"`
	AllowNote     bool                     `json:"allow_note"`
	DefaultOption string                   `json:"default_option,omitempty"`
	Risk          string                   `json:"risk"`
	Status        string                   `json:"status"`
	Answer        *ConfirmAnswerRecord     `json:"answer,omitempty"`
	AnsweredAt    string                   `json:"answered_at,omitempty"`
	TaskSeq       int                      `json:"task_seq,omitempty"`
	DocKey        string                   `json:"doc_key,omitempty"`
	Anchor        string                   `json:"anchor,omitempty"`
	CreatedBy     string                   `json:"created_by"`
	CreatedAt     string                   `json:"created_at"`
	UpdatedAt     string                   `json:"updated_at"`
	Addressee     string                   `json:"addressee,omitempty"`
	EscalatedAt   string                   `json:"escalated_at,omitempty"`
	Escalation    *model.ConfirmEscalation `json:"escalation,omitempty"`
}

func confirmRecord(it model.ConfirmItem) ConfirmRecord {
	v := model.NewConfirmItemView(&it)
	r := ConfirmRecord{
		Workflow: v.WorkflowID, Seq: v.Seq, Ref: v.Ref, ID: v.ID, Kind: v.Kind, Title: v.Title, Body: v.Body,
		Options: v.Options, Multi: v.Multi, AllowNote: v.AllowNote, DefaultOption: v.DefaultOption, Risk: v.Risk,
		Status: v.Status, AnsweredAt: tsPtr(v.AnsweredAt), TaskSeq: v.TaskSeq, DocKey: v.DocKey, Anchor: v.Anchor,
		CreatedBy: v.CreatedBy, CreatedAt: ts(v.CreatedAt), UpdatedAt: ts(v.UpdatedAt),
		Addressee: v.Addressee, EscalatedAt: tsPtr(v.EscalatedAt), Escalation: v.Escalation,
	}
	if r.Options == nil {
		r.Options = []model.ConfirmOption{}
	}
	if v.Answer != nil {
		opts := v.Answer.OptionIDs
		if opts == nil {
			opts = []string{}
		}
		r.Answer = &ConfirmAnswerRecord{Options: opts, Note: v.Answer.Note, Custom: v.Answer.Custom, By: v.Answer.By}
	}
	return r
}

// ---------------------------------------------------------------- 用户追加（收件箱）

// ImageRecord 只记图片的元数据；图片本体不进压缩包（见 docs/project-archive.md 的「不在范围内」）。
type ImageRecord struct {
	Name   string `json:"name,omitempty"`
	Format string `json:"format,omitempty"`
	Hash   string `json:"hash,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

func imageRecords(imgs model.SessionImages) []ImageRecord {
	if len(imgs) == 0 {
		return nil
	}
	out := make([]ImageRecord, 0, len(imgs))
	for _, im := range imgs {
		out = append(out, ImageRecord{Name: im.Name, Format: im.Format, Hash: im.Hash, Width: im.Width, Height: im.Height})
	}
	return out
}

// InboxRecord 是 inbox-user.jsonl 的一行：一条用户（或被抄送 / 路由进来的）追加。ref 是界面上的「追加 #N」。
type InboxRecord struct {
	ID           uint          `json:"id"`
	Ref          string        `json:"ref"`
	Workflow     string        `json:"workflow"`
	At           string        `json:"at"`
	Kind         string        `json:"kind"`
	State        string        `json:"state"`
	Text         string        `json:"text"`
	Messages     []string      `json:"messages,omitempty"`
	Images       []ImageRecord `json:"images,omitempty"`
	OriginRef    string        `json:"origin_ref,omitempty"`
	Sender       string        `json:"sender,omitempty"`
	Actor        string        `json:"actor,omitempty"`
	DeliveredAt  string        `json:"delivered_at,omitempty"`
	DeliveredVia string        `json:"delivered_via,omitempty"`
	AckedAt      string        `json:"acked_at,omitempty"`
	RetractedAt  string        `json:"retracted_at,omitempty"`
}

func inboxRecord(q model.QueuedFeedback) InboxRecord {
	kind := strings.TrimSpace(q.Kind)
	if kind == "" {
		kind = "append"
	}
	r := InboxRecord{
		ID: q.ID, Ref: "#" + strconv.FormatUint(uint64(q.ID), 10), Workflow: q.WorkflowID, At: ts(q.CreatedAt),
		Kind: kind, State: q.DeriveState(), Text: q.ResponseText, Images: imageRecords(q.Images),
		OriginRef: q.OriginRef, Sender: q.SenderRef, Actor: q.Actor,
		DeliveredAt: tsPtr(q.DeliveredAt), DeliveredVia: q.DeliveredVia, AckedAt: tsPtr(q.AckedAt), RetractedAt: tsPtr(q.RetractedAt),
	}
	// user_messages 多半只是 text 的逐条拆分：与 text 一样的就不重复写，有额外内容才保留。
	if msgs := []string(q.UserMessages); len(msgs) > 0 && !(len(msgs) == 1 && msgs[0] == q.ResponseText) {
		r.Messages = msgs
	}
	return r
}

// ---------------------------------------------------------------- 会话轮次

// SessionRecord 是 sessions/<工作流>.jsonl 的一行：智能体的一次汇报，加上用户对它的答复。
type SessionRecord struct {
	Workflow   string        `json:"workflow"`
	Session    string        `json:"session"`
	At         string        `json:"at"`
	Kind       string        `json:"kind,omitempty"`
	Status     string        `json:"status"`
	Title      string        `json:"title,omitempty"`
	Host       string        `json:"host,omitempty"`
	Directory  string        `json:"directory,omitempty"`
	Report     string        `json:"report"`
	Reply      string        `json:"reply,omitempty"`
	ReplyAt    string        `json:"reply_at,omitempty"`
	Messages   []string      `json:"messages,omitempty"`
	Images     []ImageRecord `json:"images,omitempty"`
	GitCommit  string        `json:"git_commit,omitempty"`
	GitSubject string        `json:"git_subject,omitempty"`
	ConsumedAt string        `json:"consumed_at,omitempty"`
	UpdatedAt  string        `json:"updated_at"`
}

func sessionRecord(r SessionRow) SessionRecord {
	s := r.FeedbackSession
	rec := SessionRecord{
		Workflow: s.WorkflowID, Session: s.ID, At: ts(s.CreatedAt), Kind: s.Kind, Status: s.Status, Title: s.Title,
		Host: s.HostName, Directory: s.ProjectDirectory, Report: s.Summary, Reply: s.ResponseText, ReplyAt: tsPtr(s.RespondedAt),
		Images: imageRecords(s.Images), GitCommit: s.GitCommit, GitSubject: s.GitSubject,
		ConsumedAt: tsPtr(s.ConsumedAt), UpdatedAt: ts(s.UpdatedAt),
	}
	if msgs := []string(s.UserMessages); len(msgs) > 0 && !(len(msgs) == 1 && msgs[0] == s.ResponseText) {
		rec.Messages = msgs
	}
	return rec
}
