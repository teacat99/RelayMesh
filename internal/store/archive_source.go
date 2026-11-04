package store

import (
	"context"
	"sort"
	"strconv"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 项目归档导出（#270）在数据库一侧的实现：archive.Source 对着 SQLite 的读取。
//
// 两条硬约束决定了写法：
//   - 库只有一个连接（SetMaxOpenConns(1)）：每次查询都在返回前读完、关闭，绝不在遍历结果的同时再发别的查询，
//     更不会把一条读取拖到整个导出结束——否则导出期间网站的其它请求都会排队；
//   - 数据量没有上限：消息、追加、会话轮次都按主键 / 序号分页取，一次只在内存里放一页；
//     图片本体（base64）在 SQL 里就去掉，不进内存也不进压缩包。
//
// 一次导出开始时取定「范围」（哪些工作流、哪些群）与「水位」（群消息的最大序号、会话轮次的最大 rowid、追加编号清单），
// 导出过程中新写入的数据不会混进这一包，也就不会出现「清单说 N 条、实际 N+1 条」。

const (
	// archiveInChunk 是 IN (...) 一次最多绑定的参数个数（SQLite 默认上限 32766，留足余量）。
	archiveInChunk = 400
	// archivePage 是内部分页读取的页大小。
	archivePage = 500
)

// ArchiveSource 实现 archive.Source。创建时一次性解析导出范围，之后不再变化。
type ArchiveSource struct {
	s       *Store
	project archive.ProjectInfo
	wfIDs   []string                         // 范围内的工作流，升序
	via     map[string]string                // 工作流 → 进入范围的原因
	rel     map[string]*model.WorkflowBranch // 分支工作流 → 它与主会话的关系行（含已关闭）
	kids    map[string][]string              // 主会话 → 它名下的分支工作流，升序
}

var (
	_ archive.Source         = (*ArchiveSource)(nil)
	_ archive.MessageCounter = (*ArchiveSource)(nil)
)

// NewArchiveSource 解析项目的导出范围：
//   - 最近一条带目录的会话落在项目登记目录里的工作流（via = directory）；
//   - 以及这些工作流名下的分支——分支会话可以建在别的目录里，但它的过程信息属于这个项目（via = branch）。
//
// 反过来，项目里的分支如果主会话在别的项目，主会话不会被拖进来，只在分支的记录里留下 parent 编号。
func (s *Store) NewArchiveSource(ctx context.Context, projectID uint) (*ArchiveSource, error) {
	p, err := s.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	dirs, err := s.ListProjectDirs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	direct, err := s.ProjectWorkflowIDs(ctx, projectID)
	if err != nil {
		return nil, err
	}

	a := &ArchiveSource{
		s:    s,
		via:  map[string]string{},
		rel:  map[string]*model.WorkflowBranch{},
		kids: map[string][]string{},
	}
	a.project = archive.ProjectInfo{
		ID: p.ID, Slug: p.Slug, Name: p.Name, Description: p.Description, CreatedAt: p.CreatedAt, ArchivedAt: p.ArchivedAt,
	}
	for _, d := range dirs {
		a.project.Dirs = append(a.project.Dirs, archive.DirInfo{Host: d.HostName, Path: d.ProjectDirectory})
	}
	for _, id := range direct {
		a.via[id] = archive.ViaDirectory
	}

	if len(direct) > 0 {
		db := s.db.WithContext(ctx)
		// 名下的分支（含已关闭的关系）：它们进入范围，并记下谁是谁的分支。
		for _, chunk := range archiveChunks(direct) {
			var rows []model.WorkflowBranch
			if err := db.Where("parent_workflow_id IN ?", chunk).Order("id ASC").Find(&rows).Error; err != nil {
				return nil, err
			}
			for i := range rows {
				r := rows[i]
				a.rel[r.BranchWorkflowID] = &r
				a.kids[r.ParentWorkflowID] = append(a.kids[r.ParentWorkflowID], r.BranchWorkflowID)
				if _, ok := a.via[r.BranchWorkflowID]; !ok {
					a.via[r.BranchWorkflowID] = archive.ViaBranch
				}
			}
		}
		// 项目里的工作流自己若是别人的分支：关系行也要记下（主会话是否在范围内另说）。
		for _, chunk := range archiveChunks(direct) {
			var rows []model.WorkflowBranch
			if err := db.Where("branch_workflow_id IN ?", chunk).Order("id ASC").Find(&rows).Error; err != nil {
				return nil, err
			}
			for i := range rows {
				r := rows[i]
				if _, ok := a.rel[r.BranchWorkflowID]; !ok {
					a.rel[r.BranchWorkflowID] = &r
				}
			}
		}
	}
	for parent := range a.kids {
		sort.Strings(a.kids[parent])
	}
	a.wfIDs = make([]string, 0, len(a.via))
	for id := range a.via {
		a.wfIDs = append(a.wfIDs, id)
	}
	sort.Strings(a.wfIDs)
	return a, nil
}

// Project 实现 archive.Source。
func (a *ArchiveSource) Project() archive.ProjectInfo { return a.project }

// WorkflowIDs 返回导出范围内的工作流编号（升序，拷贝）。文档不走 Source 接口（渲染要用到 API 层的决策表与目录），
// 调用方用它去取「还挂在工作流名下、没有并入项目」的文档。
func (a *ArchiveSource) WorkflowIDs() []string { return append([]string(nil), a.wfIDs...) }

// Workflows 实现 archive.Source：每个工作流的标题、目录、关系、轮次数与首末活动时间。
// 首末时间取会话行的创建 / 更新时间，用两次「取一行」的查询，不用 MIN/MAX 聚合——
// SQLite 的聚合结果没有列类型，时间会以字符串返回，要自己解析。
func (a *ArchiveSource) Workflows(ctx context.Context) ([]archive.WorkflowInfo, error) {
	out := make([]archive.WorkflowInfo, 0, len(a.wfIDs))
	for _, id := range a.wfIDs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		w := archive.WorkflowInfo{
			ID: id, Title: a.s.WorkflowTitleOf(ctx, id), Via: a.via[id], Branch: a.rel[id], Branches: a.kids[id],
		}
		w.Host, w.Directory = workflowDirOn(ctx, a.s.db, id)
		db := a.s.db.WithContext(ctx).Model(&model.FeedbackSession{})
		var n int64
		if err := db.Where("workflow_id = ?", id).Count(&n).Error; err != nil {
			return nil, err
		}
		w.Rounds = int(n)
		if n > 0 {
			var first, last []time.Time
			if err := a.s.db.WithContext(ctx).Model(&model.FeedbackSession{}).Where("workflow_id = ?", id).
				Order("created_at ASC, id ASC").Limit(1).Pluck("created_at", &first).Error; err != nil {
				return nil, err
			}
			if err := a.s.db.WithContext(ctx).Model(&model.FeedbackSession{}).Where("workflow_id = ?", id).
				Order("updated_at DESC, id DESC").Limit(1).Pluck("updated_at", &last).Error; err != nil {
				return nil, err
			}
			if len(first) > 0 {
				w.FirstAt = first[0]
			}
			if len(last) > 0 {
				w.LastAt = last[0]
			}
		}
		out = append(out, w)
	}
	return out, nil
}

// Groups 实现 archive.Source：绑定了本项目的群，加上范围内工作流做过成员的群（离开了也算）。
// 成员的显示名取工作流的显示标题。群里其它项目的成员也会列出来（跨项目群的历史本来就是一整份）。
func (a *ArchiveSource) Groups(ctx context.Context) ([]archive.GroupInfo, error) {
	db := a.s.db.WithContext(ctx)
	ids := map[string]bool{}

	var bound []string
	if err := db.Model(&model.Conversation{}).
		Where("kind = ? AND project_id IN ?", model.ConversationKindGroup, []string{strconv.FormatUint(uint64(a.project.ID), 10), a.project.Slug}).
		Pluck("id", &bound).Error; err != nil {
		return nil, err
	}
	for _, id := range bound {
		ids[id] = true
	}
	for _, chunk := range archiveChunks(a.wfIDs) {
		var part []string
		if err := a.s.db.WithContext(ctx).Model(&model.ConversationMember{}).
			Where("member_kind = ? AND member_ref IN ?", model.MemberKindWorkflow, chunk).
			Distinct().Pluck("conversation_id", &part).Error; err != nil {
			return nil, err
		}
		for _, id := range part {
			ids[id] = true
		}
	}
	if len(ids) == 0 {
		return []archive.GroupInfo{}, nil
	}
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)

	names := map[string]string{}
	nameOf := func(wf string) string {
		if n, ok := names[wf]; ok {
			return n
		}
		n := a.s.WorkflowTitleOf(ctx, wf)
		names[wf] = n
		return n
	}

	out := make([]archive.GroupInfo, 0, len(sorted))
	for _, chunk := range archiveChunks(sorted) {
		var convs []model.Conversation
		if err := a.s.db.WithContext(ctx).Where("id IN ? AND kind = ?", chunk, model.ConversationKindGroup).Order("id ASC").Find(&convs).Error; err != nil {
			return nil, err
		}
		var members []model.ConversationMember
		if err := a.s.db.WithContext(ctx).Where("conversation_id IN ?", chunk).Order("id ASC").Find(&members).Error; err != nil {
			return nil, err
		}
		byConv := map[string][]archive.GroupMember{}
		for _, m := range members {
			gm := archive.GroupMember{ConversationMember: m}
			if m.MemberKind == model.MemberKindWorkflow {
				gm.Name = nameOf(m.MemberRef)
			}
			byConv[m.ConversationID] = append(byConv[m.ConversationID], gm)
		}
		for _, c := range convs {
			out = append(out, archive.GroupInfo{Conversation: c, Members: byConv[c.ID]})
		}
	}
	return out, nil
}

// GroupLastSeq 实现 archive.Source。
func (a *ArchiveSource) GroupLastSeq(ctx context.Context, groupID string) (int64, error) {
	var n int64
	err := a.s.db.WithContext(ctx).Model(&model.ChatMessage{}).Where("conversation_id = ?", groupID).
		Select("COALESCE(MAX(seq), 0)").Scan(&n).Error
	return n, err
}

// GroupMessageCount 实现 archive.MessageCounter：群里 seq <= uptoSeq 的消息条数。
// 增量导出用它确认「基线之前的消息还原样在」（群消息现在只追加；将来若出现删除，条数对不上就整份重发）。
func (a *ArchiveSource) GroupMessageCount(ctx context.Context, groupID string, uptoSeq int64) (int, error) {
	var n int64
	err := a.s.db.WithContext(ctx).Model(&model.ChatMessage{}).
		Where("conversation_id = ? AND seq <= ?", groupID, uptoSeq).Count(&n).Error
	return int(n), err
}

// GroupMessages 实现 archive.Source：按 seq 升序的一页。不做成员可见性裁剪——导出是人（管理员）取全量历史，
// 离开的成员「看不到离开之后的消息」那条规则是对 Agent 读取的限制，不适用于这里。
func (a *ArchiveSource) GroupMessages(ctx context.Context, groupID string, afterSeq, uptoSeq int64, limit int) ([]model.ChatMessage, error) {
	if limit <= 0 {
		limit = archivePage
	}
	var rows []model.ChatMessage
	err := a.s.db.WithContext(ctx).
		Where("conversation_id = ? AND seq > ? AND seq <= ?", groupID, afterSeq, uptoSeq).
		Order("seq ASC").Limit(limit).Find(&rows).Error
	return rows, err
}

// boardKeys 是范围内的任务板：项目板，加上每个范围内工作流各自的独立板（早于项目归并留下的任务可能还在那里）。
func (a *ArchiveSource) boardKeys() []string {
	keys := make([]string, 0, len(a.wfIDs)+1)
	keys = append(keys, ProjectBoardKey(a.project.ID))
	for _, id := range a.wfIDs {
		keys = append(keys, WorkflowBoardKey(id))
	}
	return keys
}

// Tasks 实现 archive.Source：规划树加全部任务（含已完成、已搁置），时间线与关联会话成批取。
// 不用 ListWorkItems：它为界面服务，有数量上限，也会在响应里夹带统计之类的派生字段。
func (a *ArchiveSource) Tasks(ctx context.Context) (*archive.TaskSet, error) {
	keys := a.boardKeys()
	set := &archive.TaskSet{}
	boards := map[string]bool{}

	for _, chunk := range archiveChunks(keys) {
		var part []model.WorkModule
		if err := a.s.db.WithContext(ctx).Where("board_key IN ?", chunk).Order("id ASC").Find(&part).Error; err != nil {
			return nil, err
		}
		set.Modules = append(set.Modules, part...)
	}
	modByID := make(map[uint]*model.WorkModule, len(set.Modules))
	for i := range set.Modules {
		modByID[set.Modules[i].ID] = &set.Modules[i]
	}
	for i := range set.Modules {
		m := &set.Modules[i]
		boards[m.BoardKey] = true
		m.Path, m.Depth = m.Name, 1
		if m.ParentID != nil {
			if p, ok := modByID[*m.ParentID]; ok {
				m.Path, m.Depth = model.JoinModulePath(p.Name, m.Name), 2
			}
		}
	}

	for _, chunk := range archiveChunks(keys) {
		var last uint
		for {
			var page []model.WorkItem
			if err := a.s.db.WithContext(ctx).Where("board_key IN ? AND id > ?", chunk, last).
				Order("id ASC").Limit(archivePage).Find(&page).Error; err != nil {
				return nil, err
			}
			if len(page) == 0 {
				break
			}
			set.Items = append(set.Items, page...)
			last = page[len(page)-1].ID
			if len(page) < archivePage {
				break
			}
		}
	}

	seqByID := make(map[uint]int, len(set.Items))
	idxByID := make(map[uint]int, len(set.Items))
	ids := make([]uint, 0, len(set.Items))
	for i := range set.Items {
		seqByID[set.Items[i].ID] = set.Items[i].Seq
		idxByID[set.Items[i].ID] = i
		ids = append(ids, set.Items[i].ID)
		boards[set.Items[i].BoardKey] = true
	}
	for i := range set.Items {
		it := &set.Items[i]
		if it.ParentID != nil {
			it.ParentSeq = seqByID[*it.ParentID]
		}
		if it.ModuleID != nil {
			if m, ok := modByID[*it.ModuleID]; ok {
				it.ModulePath = m.Path
			}
		}
	}

	for _, chunk := range archiveUintChunks(ids) {
		var ups []model.WorkItemUpdate
		if err := a.s.db.WithContext(ctx).Where("work_item_id IN ?", chunk).
			Order("work_item_id ASC, created_at ASC, id ASC").Find(&ups).Error; err != nil {
			return nil, err
		}
		for _, u := range ups {
			if i, ok := idxByID[u.WorkItemID]; ok {
				set.Items[i].Updates = append(set.Items[i].Updates, u)
			}
		}
		var links []model.WorkItemSession
		if err := a.s.db.WithContext(ctx).Where("work_item_id IN ?", chunk).
			Order("work_item_id ASC, created_at ASC, session_id ASC").Find(&links).Error; err != nil {
			return nil, err
		}
		for _, l := range links {
			if i, ok := idxByID[l.WorkItemID]; ok {
				set.Items[i].Sessions = append(set.Items[i].Sessions, l)
			}
		}
	}

	for b := range boards {
		set.Boards = append(set.Boards, b)
	}
	sort.Strings(set.Boards)
	return set, nil
}

// Confirms 实现 archive.Source：范围内工作流的全部确认项（含已答复、已过期），按（工作流，序号）升序。
func (a *ArchiveSource) Confirms(ctx context.Context) ([]model.ConfirmItem, error) {
	var out []model.ConfirmItem
	for _, chunk := range archiveChunks(a.wfIDs) {
		var last uint
		for {
			var page []model.ConfirmItem
			if err := a.s.db.WithContext(ctx).Where("workflow_id IN ? AND id > ?", chunk, last).
				Order("id ASC").Limit(archivePage).Find(&page).Error; err != nil {
				return nil, err
			}
			if len(page) == 0 {
				break
			}
			out = append(out, page...)
			last = page[len(page)-1].ID
			if len(page) < archivePage {
				break
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].WorkflowID != out[j].WorkflowID {
			return out[i].WorkflowID < out[j].WorkflowID
		}
		return out[i].Seq < out[j].Seq
	})
	return out, nil
}

// InboxIDs 实现 archive.Source：范围内「用户追加」行的编号，升序。群消息投递（chat_mention）是群里那条消息的副本，
// 不算用户追加，由群聊文件承载。网页上看到的列表有 200 条上限，这里没有。
func (a *ArchiveSource) InboxIDs(ctx context.Context) ([]uint, error) {
	var out []uint
	for _, chunk := range archiveChunks(a.wfIDs) {
		var part []uint
		if err := a.s.db.WithContext(ctx).Model(&model.QueuedFeedback{}).
			Where("workflow_id IN ? AND COALESCE(kind, '') <> ?", chunk, model.InboxKindChatMention).
			Pluck("id", &part).Error; err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// archiveImagesSQL 是一个 SQL 表达式：把存成 JSON 文本的图片数组里每张图的 data（base64 本体）去掉，只留元数据。
// 坏数据（空串、非 JSON、不是数组）一律当作没有图片，不让一行脏数据拖垮整个导出。
func archiveImagesSQL(col string) string {
	return "COALESCE((SELECT json_group_array(json_remove(j.value, '$.data')) FROM json_each(" +
		"CASE WHEN json_valid(" + col + ") THEN (CASE WHEN json_type(" + col + ") = 'array' THEN " + col + " ELSE '[]' END) ELSE '[]' END" +
		") AS j), '[]')"
}

// InboxRows 实现 archive.Source：按编号取行（升序），图片只剩元数据。
func (a *ArchiveSource) InboxRows(ctx context.Context, ids []uint) ([]model.QueuedFeedback, error) {
	out := make([]model.QueuedFeedback, 0, len(ids))
	cols := "id, workflow_id, host_name, project_directory, response_text, user_messages, " + archiveImagesSQL("images") + " AS images, " +
		"status, created_at, updated_at, origin_ref, conversation_id, message_id, sender_ref, actor, kind, " +
		"delivered_at, delivered_via, acked_at, retracted_at"
	for _, chunk := range archiveUintChunks(ids) {
		var part []model.QueuedFeedback
		if err := a.s.db.WithContext(ctx).Model(&model.QueuedFeedback{}).Select(cols).
			Where("id IN ?", chunk).Order("id ASC").Scan(&part).Error; err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
	return out, nil
}

// SessionsMaxRowID 实现 archive.Source：会话轮次表当前最大的 rowid，作为这次导出的水位。
func (a *ArchiveSource) SessionsMaxRowID(ctx context.Context) (int64, error) {
	var n int64
	err := a.s.db.WithContext(ctx).Model(&model.FeedbackSession{}).Select("COALESCE(MAX(rowid), 0)").Scan(&n).Error
	return n, err
}

// Sessions 实现 archive.Source：一个工作流 afterRowID < rowid <= uptoRowID 的会话轮次，按 rowid 升序一页。
// 用 rowid（SQLite 的插入序）而不是时间做游标：它在表里唯一、单调，翻页不会漏行也不会重行。
func (a *ArchiveSource) Sessions(ctx context.Context, workflowID string, afterRowID, uptoRowID int64, limit int) ([]archive.SessionRow, error) {
	if limit <= 0 {
		limit = archivePage
	}
	cols := "rowid AS row_id, id, workflow_id, kind, host_name, project_directory, title, summary, status, response_text, user_messages, " +
		archiveImagesSQL("images") + " AS images, consumed_at, responded_at, git_commit, git_subject, created_at, updated_at"
	var rows []archive.SessionRow
	err := a.s.db.WithContext(ctx).Model(&model.FeedbackSession{}).Select(cols).
		Where("workflow_id = ? AND rowid > ? AND rowid <= ?", workflowID, afterRowID, uptoRowID).
		Order("rowid ASC").Limit(limit).Scan(&rows).Error
	return rows, err
}

func archiveChunks(in []string) [][]string {
	var out [][]string
	for len(in) > 0 {
		n := archiveInChunk
		if n > len(in) {
			n = len(in)
		}
		out = append(out, in[:n])
		in = in[n:]
	}
	return out
}

func archiveUintChunks(in []uint) [][]uint {
	var out [][]uint
	for len(in) > 0 {
		n := archiveInChunk
		if n > len(in) {
			n = len(in)
		}
		out = append(out, in[:n])
		in = in[n:]
	}
	return out
}
