package store

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// #270：archive.Source 在 SQLite 上的实现。用真实的内存库（和线上一样是单连接）造一个有范围内外对照的项目：
// 范围内的数据必须齐，范围外的一条都不能进，图片本体不能出现在任何地方，分页与水位不能漏行重行。

const archSecret = "SECRET-BASE64-DATA-MUST-NOT-LEAK"

var archT0 = time.Date(2026, 10, 26, 8, 0, 0, 0, time.UTC)

type archSeed struct {
	st    *Store
	pid   uint
	inbox map[string]uint // 标签 → 追加编号
}

func archMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func seedArchive(t *testing.T) *archSeed {
	t.Helper()
	st := newBranchStore(t)
	ctx := context.Background()
	db := st.DB()

	p, err := st.CreateProject(ctx, ProjectInput{Slug: "alpha", Name: "Alpha 项目", Description: "归档测试"})
	archMust(t, err)
	_, err = st.AddProjectDir(ctx, p.ID, "host-a", "/work/alpha", "")
	archMust(t, err)

	img := model.SessionImages{{Name: "shot.png", Format: "png", Data: archSecret, Hash: "h1", Width: 10, Height: 20}}
	sess := func(id, wf, dir, title, kind string, at time.Time, images model.SessionImages) {
		t.Helper()
		archMust(t, db.Create(&model.FeedbackSession{
			ID: id, WorkflowID: wf, HostName: "host-a", ProjectDirectory: dir, Title: title, Kind: kind,
			Summary: "汇报 " + id, Status: "completed", ResponseText: "回复 " + id, UserMessages: model.StringArray{"回复 " + id},
			Images: images, CreatedAt: at, UpdatedAt: at,
		}).Error)
	}
	sess("s-main-1", "wf-main", "/work/alpha", "主会话", "", archT0, img)
	sess("s-main-2", "wf-main", "/work/alpha", "主会话", "notice", archT0.Add(time.Hour), nil)
	sess("s-br-1", "wf-branch", "/tmp/elsewhere", "分支", "", archT0.Add(2*time.Hour), nil)
	sess("s-other-1", "wf-other", "/work/beta", "别的项目", "", archT0.Add(3*time.Hour), nil)
	sess("s-orph-1", "wf-orphan", "/work/alpha", "孤儿分支", "", archT0.Add(4*time.Hour), nil)
	sess("s-foreign-1", "wf-foreign", "/work/beta", "外部主会话", "", archT0.Add(5*time.Hour), nil)

	expose := model.BranchExpose{History: model.ExposeHistorySummary, Say: true, Params: model.ExposeParamsOff, Tasks: model.ExposeTasksRead}
	archMust(t, db.Create(&model.WorkflowBranch{BranchWorkflowID: "wf-branch", ParentWorkflowID: "wf-main", CreatedBy: "human",
		Expose: expose, Status: model.BranchStatusActive, CreatedAt: archT0.Add(2 * time.Hour)}).Error)
	archMust(t, db.Create(&model.WorkflowBranch{BranchWorkflowID: "wf-orphan", ParentWorkflowID: "wf-foreign", CreatedBy: "human",
		Expose: expose, Status: model.BranchStatusActive, CreatedAt: archT0.Add(4 * time.Hour)}).Error)

	// ---- 群聊 ----
	group := func(id, projectID string, members ...model.ConversationMember) {
		t.Helper()
		archMust(t, db.Create(&model.Conversation{ID: id, Kind: model.ConversationKindGroup, Title: "群 " + id, ProjectID: projectID,
			CreatedBy: "human", CreatedAt: archT0, UpdatedAt: archT0}).Error)
		for i := range members {
			members[i].ConversationID = id
			members[i].JoinedAt = archT0
			if members[i].Role == "" {
				members[i].Role = model.GroupRoleMember
			}
			if members[i].PushPolicy == "" {
				members[i].PushPolicy = model.PushMentions
			}
			archMust(t, db.Create(&members[i]).Error)
		}
	}
	left := archT0.Add(6 * time.Hour)
	group("grp:aaaa0001", "",
		model.ConversationMember{MemberKind: model.MemberKindHuman, MemberRef: "human", Role: model.GroupRoleOwner},
		model.ConversationMember{MemberKind: model.MemberKindWorkflow, MemberRef: "wf-main"},
		model.ConversationMember{MemberKind: model.MemberKindWorkflow, MemberRef: "wf-branch", LeftAt: &left})
	group("grp:bbbb0002", "", model.ConversationMember{MemberKind: model.MemberKindWorkflow, MemberRef: "wf-other"})
	group("grp:cccc0003", "alpha", model.ConversationMember{MemberKind: model.MemberKindWorkflow, MemberRef: "wf-other"})
	group("grp:dddd0004", "999", model.ConversationMember{MemberKind: model.MemberKindWorkflow, MemberRef: "wf-other"})
	for seq := int64(1); seq <= 7; seq++ {
		m := model.ChatMessage{ConversationID: "grp:aaaa0001", Seq: seq, SenderKind: model.ChatSenderWorkflow, SenderRef: "wf-main",
			Kind: model.ChatKindText, Body: "消息 " + string(rune('0'+seq)), CreatedAt: archT0.Add(time.Duration(seq) * time.Minute)}
		if seq == 1 {
			m.SenderKind, m.SenderRef, m.Kind, m.Body = model.ChatSenderSystem, "wf-main", model.ChatKindSystem, model.GroupEventCreated
		}
		if seq == 3 {
			m.Mentions = model.StringArray{"wf-branch"}
			m.ReplyTo = "m:1"
		}
		archMust(t, db.Create(&m).Error)
	}
	archMust(t, db.Create(&model.ChatMessage{ConversationID: "grp:bbbb0002", Seq: 1, SenderKind: model.ChatSenderHuman, SenderRef: "human",
		Kind: model.ChatKindText, Body: "别的群", CreatedAt: archT0}).Error)

	// ---- 任务 ----
	pb := ProjectBoardKey(p.ID)
	mod1 := model.WorkModule{WorkflowID: "wf-main", BoardKey: pb, Name: "核心", CreatedAt: archT0, UpdatedAt: archT0}
	archMust(t, db.Create(&mod1).Error)
	mod2 := model.WorkModule{WorkflowID: "wf-main", BoardKey: pb, ParentID: &mod1.ID, Name: "导出", CreatedAt: archT0, UpdatedAt: archT0}
	archMust(t, db.Create(&mod2).Error)
	archMust(t, db.Create(&model.WorkModule{WorkflowID: "wf-other", BoardKey: WorkflowBoardKey("wf-other"), Name: "别的模块", CreatedAt: archT0, UpdatedAt: archT0}).Error)
	item := func(board, wf string, seq int, state string, parent, module *uint) *model.WorkItem {
		t.Helper()
		it := &model.WorkItem{WorkflowID: wf, BoardKey: board, Seq: seq, Title: "任务" + string(rune('0'+seq)), Kind: "feature", State: state,
			Labels: model.StringArray{}, Refs: model.StringArray{}, ParentID: parent, ModuleID: module, CreatedBy: "human",
			CreatedAt: archT0, UpdatedAt: archT0}
		archMust(t, db.Create(it).Error)
		return it
	}
	i1 := item(pb, "wf-main", 1, "doing", nil, &mod2.ID)
	item(pb, "wf-main", 2, "done", &i1.ID, nil)
	item(pb, "wf-branch", 3, "shelved", nil, nil)
	item(WorkflowBoardKey("wf-branch"), "wf-branch", 1, "todo", nil, nil)
	item(WorkflowBoardKey("wf-other"), "wf-other", 1, "todo", nil, nil)
	// 时间线故意倒着写入：导出必须按时间先后给
	archMust(t, db.Create(&model.WorkItemUpdate{WorkItemID: i1.ID, ActorKind: "agent", ActorWorkflowID: "wf-main", Text: "第二条", CreatedAt: archT0.Add(2 * time.Hour)}).Error)
	archMust(t, db.Create(&model.WorkItemUpdate{WorkItemID: i1.ID, ActorKind: "human", Text: "第一条", CreatedAt: archT0.Add(time.Hour)}).Error)
	archMust(t, db.Create(&model.WorkItemSession{WorkItemID: i1.ID, SessionID: "s-main-1", CreatedAt: archT0}).Error)

	// ---- 确认项 ----
	conf := func(wf string, seq int, status, answer string) {
		t.Helper()
		archMust(t, db.Create(&model.ConfirmItem{WorkflowID: wf, Seq: seq, Kind: model.ConfirmKindAsk, Title: "确认 " + wf, OptionsJSON: `[{"id":"a","label":"同意","recommended":true}]`,
			Risk: model.ConfirmRiskL1, Status: status, AnswerJSON: answer, CreatedBy: model.ConfirmCreatedByAgent, CreatedAt: archT0, UpdatedAt: archT0}).Error)
	}
	conf("wf-main", 1, model.ConfirmStatusAnswered, `{"options":["a"],"note":"备注","by":"human"}`)
	conf("wf-main", 2, model.ConfirmStatusPending, "")
	conf("wf-branch", 1, model.ConfirmStatusExpired, "")
	conf("wf-other", 1, model.ConfirmStatusPending, "")

	// ---- 用户追加 ----
	seed := &archSeed{st: st, pid: p.ID, inbox: map[string]uint{}}
	delivered := archT0.Add(time.Hour)
	add := func(label, wf, kind, status string, images model.SessionImages, at time.Time) {
		t.Helper()
		q := &model.QueuedFeedback{WorkflowID: wf, ResponseText: "追加 " + label, UserMessages: model.StringArray{"追加 " + label, "补充 " + label},
			Images: images, Status: status, Kind: kind, CreatedAt: at, UpdatedAt: at}
		if status == "consumed" {
			q.DeliveredAt, q.AckedAt = &delivered, &delivered
		}
		archMust(t, db.Create(q).Error)
		seed.inbox[label] = q.ID
	}
	add("pending", "wf-main", "append", "pending", nil, archT0)
	add("consumed", "wf-main", "append", "consumed", model.SessionImages{{Name: "paste.png", Format: "png", Data: archSecret, Hash: "h2", Width: 3, Height: 4}}, archT0.Add(time.Minute))
	add("mention", "wf-main", model.InboxKindChatMention, "pending", nil, archT0.Add(2*time.Minute))
	add("other", "wf-other", "append", "pending", nil, archT0.Add(3*time.Minute))
	for i, raw := range []string{"", "null", "not json", `{"a":1}`} {
		label := "weird" + string(rune('0'+i))
		add(label, "wf-branch", "answer", "revoked", nil, archT0.Add(time.Duration(10+i)*time.Minute))
		// 绕开 Go 类型直接写原始文本：模拟历史脏数据
		archMust(t, db.Model(&model.QueuedFeedback{}).Where("id = ?", seed.inbox[label]).UpdateColumn("images", raw).Error)
	}
	return seed
}

func TestArchiveSource_UnknownProject(t *testing.T) {
	st := newBranchStore(t)
	_, err := st.NewArchiveSource(context.Background(), 999)
	wantBranchErr(t, err, ErrNotFound, "项目")
}

func TestArchiveSource_ScopeAndWorkflows(t *testing.T) {
	s := seedArchive(t)
	ctx := context.Background()
	src, err := s.st.NewArchiveSource(ctx, s.pid)
	archMust(t, err)

	info := src.Project()
	if info.Slug != "alpha" || info.Name != "Alpha 项目" || len(info.Dirs) != 1 || info.Dirs[0].Host != "host-a" || info.Dirs[0].Path != "/work/alpha" {
		t.Fatalf("项目信息不对: %+v", info)
	}

	wfs, err := src.Workflows(ctx)
	archMust(t, err)
	var ids []string
	byID := map[string]archive.WorkflowInfo{}
	for _, w := range wfs {
		ids = append(ids, w.ID)
		byID[w.ID] = w
	}
	if strings.Join(ids, ",") != "wf-branch,wf-main,wf-orphan" {
		t.Fatalf("范围应是项目目录里的工作流加上它们名下的分支，范围外的（wf-other / wf-foreign）一个不能进: %v", ids)
	}
	if byID["wf-main"].Via != archive.ViaDirectory || byID["wf-orphan"].Via != archive.ViaDirectory || byID["wf-branch"].Via != archive.ViaBranch {
		t.Fatalf("进入范围的原因不对: %+v", byID)
	}
	main, br, orph := byID["wf-main"], byID["wf-branch"], byID["wf-orphan"]
	if main.Title != "主会话" || main.Rounds != 2 || main.Host != "host-a" || main.Directory != "/work/alpha" {
		t.Fatalf("wf-main 信息不对: %+v", main)
	}
	if !main.FirstAt.Equal(archT0) || !main.LastAt.Equal(archT0.Add(time.Hour)) {
		t.Fatalf("wf-main 首末时间不对: %v %v", main.FirstAt, main.LastAt)
	}
	if main.Branch != nil || len(main.Branches) != 1 || main.Branches[0] != "wf-branch" {
		t.Fatalf("wf-main 应是主会话，名下一个分支: %+v", main)
	}
	if br.Branch == nil || br.Branch.ParentWorkflowID != "wf-main" || br.Directory != "/tmp/elsewhere" || br.Rounds != 1 {
		t.Fatalf("wf-branch 应是 wf-main 的分支，目录在项目外: %+v", br)
	}
	if orph.Branch == nil || orph.Branch.ParentWorkflowID != "wf-foreign" {
		t.Fatalf("项目里的分支要记下关系，即便主会话在别的项目: %+v", orph)
	}
	if _, ok := byID["wf-foreign"]; ok {
		t.Fatal("别的项目的主会话不能被拖进来")
	}
}

func TestArchiveSource_GroupsAndMessages(t *testing.T) {
	s := seedArchive(t)
	ctx := context.Background()
	src, err := s.st.NewArchiveSource(ctx, s.pid)
	archMust(t, err)

	gs, err := src.Groups(ctx)
	archMust(t, err)
	var ids []string
	byID := map[string]archive.GroupInfo{}
	for _, g := range gs {
		ids = append(ids, g.ID)
		byID[g.ID] = g
	}
	if strings.Join(ids, ",") != "grp:aaaa0001,grp:cccc0003" {
		t.Fatalf("应只有「有范围内成员（含已离开）」与「绑定了本项目」的群: %v", ids)
	}
	a := byID["grp:aaaa0001"]
	if len(a.Members) != 3 {
		t.Fatalf("成员应含人、在群的、已离开的: %+v", a.Members)
	}
	byRef := map[string]archive.GroupMember{}
	for _, m := range a.Members {
		byRef[m.MemberRef] = m
	}
	if byRef["wf-main"].Name != "主会话" || byRef["wf-branch"].Name != "分支" || byRef["wf-branch"].LeftAt == nil || byRef["human"].Name != "" {
		t.Fatalf("成员名字 / 离开时间不对: %+v", byRef)
	}

	if n, err := src.GroupLastSeq(ctx, "grp:aaaa0001"); err != nil || n != 7 {
		t.Fatalf("GroupLastSeq = %d %v，应为 7", n, err)
	}
	if n, err := src.GroupLastSeq(ctx, "grp:cccc0003"); err != nil || n != 0 {
		t.Fatalf("空群的 GroupLastSeq = %d %v，应为 0", n, err)
	}
	seqs := func(after, upto int64, limit int) string {
		rows, err := src.GroupMessages(ctx, "grp:aaaa0001", after, upto, limit)
		archMust(t, err)
		var out []string
		for _, r := range rows {
			out = append(out, string(rune('0'+r.Seq)))
		}
		return strings.Join(out, "")
	}
	if got := seqs(2, 6, 3); got != "345" {
		t.Fatalf("第一页应是 3,4,5: %q", got)
	}
	if got := seqs(5, 6, 3); got != "6" {
		t.Fatalf("第二页只应剩 6（水位 6 之后的 7 不能进）: %q", got)
	}
	if got := seqs(0, 7, 100); got != "1234567" {
		t.Fatalf("全量: %q", got)
	}
	// 不做成员可见性裁剪：已离开的 wf-branch 也能在导出里看到它离开之后的消息（此处所有消息都在它离开之前，只验不报错）
	rows, err := src.GroupMessages(ctx, "grp:aaaa0001", 0, 7, 100)
	archMust(t, err)
	if len(rows[2].Mentions) != 1 || rows[2].Mentions[0] != "wf-branch" || rows[2].ReplyTo != "m:1" {
		t.Fatalf("mentions / reply_to 丢了: %+v", rows[2])
	}
}

func TestArchiveSource_Tasks(t *testing.T) {
	s := seedArchive(t)
	ctx := context.Background()
	src, err := s.st.NewArchiveSource(ctx, s.pid)
	archMust(t, err)

	set, err := src.Tasks(ctx)
	archMust(t, err)
	wantBoards := []string{ProjectBoardKey(s.pid), WorkflowBoardKey("wf-branch")}
	sort.Strings(wantBoards)
	if strings.Join(set.Boards, ",") != strings.Join(wantBoards, ",") {
		t.Fatalf("板应是项目板加分支自己的独立板，别人的板不能进: %v 想要 %v", set.Boards, wantBoards)
	}
	if len(set.Modules) != 2 {
		t.Fatalf("规划树应是 2 个节点（别的板的模块不能进）: %+v", set.Modules)
	}
	paths := map[string]int{}
	for _, m := range set.Modules {
		paths[m.Path] = m.Depth
	}
	if paths["核心"] != 1 || paths["核心/导出"] != 2 {
		t.Fatalf("模块路径 / 深度不对: %v", paths)
	}
	if len(set.Items) != 4 {
		t.Fatalf("任务应是 4 条（含已完成、已搁置；别的板的不能进）: %d", len(set.Items))
	}
	var i1, i2 *model.WorkItem
	for i := range set.Items {
		it := &set.Items[i]
		if it.BoardKey == ProjectBoardKey(s.pid) && it.Seq == 1 {
			i1 = it
		}
		if it.BoardKey == ProjectBoardKey(s.pid) && it.Seq == 2 {
			i2 = it
		}
	}
	if i1 == nil || i2 == nil {
		t.Fatalf("没找到项目板上的 #1 / #2: %+v", set.Items)
	}
	if i1.ModulePath != "核心/导出" || i2.ParentSeq != 1 {
		t.Fatalf("模块路径 / 父任务序号没填: %q %d", i1.ModulePath, i2.ParentSeq)
	}
	if len(i1.Updates) != 2 || i1.Updates[0].Text != "第一条" || i1.Updates[1].Text != "第二条" {
		t.Fatalf("时间线要按先后给: %+v", i1.Updates)
	}
	if len(i1.Sessions) != 1 || i1.Sessions[0].SessionID != "s-main-1" {
		t.Fatalf("关联会话不对: %+v", i1.Sessions)
	}
}

func TestArchiveSource_ConfirmsAndInbox(t *testing.T) {
	s := seedArchive(t)
	ctx := context.Background()
	src, err := s.st.NewArchiveSource(ctx, s.pid)
	archMust(t, err)

	cs, err := src.Confirms(ctx)
	archMust(t, err)
	var keys []string
	for _, c := range cs {
		keys = append(keys, c.WorkflowID+"#"+string(rune('0'+c.Seq)))
	}
	if strings.Join(keys, ",") != "wf-branch#1,wf-main#1,wf-main#2" {
		t.Fatalf("确认项应是范围内的 3 条，按（工作流，序号）升序: %v", keys)
	}

	ids, err := src.InboxIDs(ctx)
	archMust(t, err)
	want := []uint{s.inbox["pending"], s.inbox["consumed"], s.inbox["weird0"], s.inbox["weird1"], s.inbox["weird2"], s.inbox["weird3"]}
	sort.Slice(want, func(i, j int) bool { return want[i] < want[j] })
	if len(ids) != len(want) {
		t.Fatalf("追加编号应排除群消息投递与范围外: %v 想要 %v", ids, want)
	}
	for i := range ids {
		if ids[i] != want[i] {
			t.Fatalf("追加编号应升序且只含范围内的: %v 想要 %v", ids, want)
		}
	}

	rows, err := src.InboxRows(ctx, ids)
	archMust(t, err)
	if len(rows) != len(ids) {
		t.Fatalf("按编号取行应一行不少: %d / %d", len(rows), len(ids))
	}
	byID := map[uint]model.QueuedFeedback{}
	for i, r := range rows {
		if i > 0 && rows[i-1].ID >= r.ID {
			t.Fatalf("行要按编号升序: %d 在 %d 之后", r.ID, rows[i-1].ID)
		}
		byID[r.ID] = r
	}
	c := byID[s.inbox["consumed"]]
	if len(c.Images) != 1 || c.Images[0].Name != "paste.png" || c.Images[0].Hash != "h2" || c.Images[0].Width != 3 || c.Images[0].Data != "" {
		t.Fatalf("图片只留元数据、本体必须去掉: %+v", c.Images)
	}
	if c.DeriveState() != model.InboxStateAcked || c.ResponseText != "追加 consumed" || len(c.UserMessages) != 2 || c.WorkflowID != "wf-main" {
		t.Fatalf("字段没读全: %+v", c)
	}
	if p := byID[s.inbox["pending"]]; p.DeriveState() != model.InboxStateQueued || len(p.Images) != 0 {
		t.Fatalf("待投递的行不对: %+v", p)
	}
	for _, label := range []string{"weird0", "weird1", "weird2", "weird3"} {
		w, ok := byID[s.inbox[label]]
		if !ok || len(w.Images) != 0 {
			t.Fatalf("%s：脏的图片列只能当作没有图片，不能报错也不能凭空多出图片: ok=%v %+v", label, ok, w.Images)
		}
	}
	// 追加行很多时要分片取：超过一片的编号也不能丢
	big := make([]uint, 0, archiveInChunk*2+5)
	for i := 0; i < archiveInChunk*2+5; i++ {
		big = append(big, ids[i%len(ids)])
	}
	if _, err := src.InboxRows(ctx, big); err != nil {
		t.Fatalf("超过一片的编号清单取行失败: %v", err)
	}
}

func TestArchiveSource_SessionsPagingWatermarkAndImages(t *testing.T) {
	s := seedArchive(t)
	ctx := context.Background()
	src, err := s.st.NewArchiveSource(ctx, s.pid)
	archMust(t, err)

	max, err := src.SessionsMaxRowID(ctx)
	archMust(t, err)
	if max < 6 {
		t.Fatalf("水位应不小于会话行数: %d", max)
	}
	p1, err := src.Sessions(ctx, "wf-main", 0, max, 1)
	archMust(t, err)
	if len(p1) != 1 || p1[0].ID != "s-main-1" || p1[0].RowID <= 0 {
		t.Fatalf("第一页应是 s-main-1: %+v", p1)
	}
	im := p1[0].Images
	if len(im) != 1 || im[0].Name != "shot.png" || im[0].Hash != "h1" || im[0].Width != 10 || im[0].Height != 20 || im[0].Data != "" {
		t.Fatalf("会话里的图片只留元数据、本体必须去掉: %+v", im)
	}
	if p1[0].Summary != "汇报 s-main-1" || p1[0].ResponseText != "回复 s-main-1" || p1[0].Title != "主会话" || !p1[0].CreatedAt.Equal(archT0) {
		t.Fatalf("字段没读全: %+v", p1[0].FeedbackSession)
	}
	p2, err := src.Sessions(ctx, "wf-main", p1[0].RowID, max, 1)
	archMust(t, err)
	if len(p2) != 1 || p2[0].ID != "s-main-2" || p2[0].Kind != "notice" {
		t.Fatalf("第二页应是 s-main-2（notice）: %+v", p2)
	}
	p3, err := src.Sessions(ctx, "wf-main", p2[0].RowID, max, 1)
	archMust(t, err)
	if len(p3) != 0 {
		t.Fatalf("第三页应为空: %+v", p3)
	}

	// 水位之后新写入的轮次，不能混进这一次导出
	archMust(t, s.st.DB().Create(&model.FeedbackSession{ID: "s-main-3", WorkflowID: "wf-main", HostName: "host-a", ProjectDirectory: "/work/alpha",
		Summary: "水位之后", Status: "pending", UserMessages: model.StringArray{}, Images: nil, CreatedAt: archT0.Add(9 * time.Hour), UpdatedAt: archT0.Add(9 * time.Hour)}).Error)
	all, err := src.Sessions(ctx, "wf-main", 0, max, 100)
	archMust(t, err)
	if len(all) != 2 {
		t.Fatalf("水位之后的 s-main-3 不能进: %d 行", len(all))
	}
	newer, err := src.Sessions(ctx, "wf-main", max, max+100, 100)
	archMust(t, err)
	if len(newer) != 1 || newer[0].ID != "s-main-3" {
		t.Fatalf("续取水位之后应只得 s-main-3: %+v", newer)
	}
}

// 端到端：用真实数据源导出，再用 Verify 核对；数量与库里一致，图片本体出现在任何文件里都算失败，同样的输入得到同样的字节。
func TestArchiveSource_ExportEndToEnd(t *testing.T) {
	s := seedArchive(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	export := func(opts archive.Options) ([]byte, *archive.Manifest) {
		t.Helper()
		src, err := s.st.NewArchiveSource(ctx, s.pid)
		archMust(t, err)
		var buf bytes.Buffer
		opts.Now, opts.HubVersion = archT0.Add(48*time.Hour), "test-hub"
		m, err := archive.Export(ctx, src, opts, &buf)
		archMust(t, err)
		return buf.Bytes(), m
	}
	data, m := export(archive.Options{})

	if mm, problems := archive.Verify(bytes.NewReader(data), int64(len(data))); len(problems) != 0 || mm == nil {
		t.Fatalf("导出的包没通过核对: %v", problems)
	}
	want := archive.Counts{Workflows: 3, Groups: 2, GroupMessages: 7, Tasks: 4, TaskModules: 2, Confirms: 3, Inbox: 6, Sessions: 4}
	if m.Counts != want {
		t.Fatalf("数量与库里对不上:\n got %+v\nwant %+v", m.Counts, want)
	}

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	archMust(t, err)
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		archMust(t, err)
		b, err := io.ReadAll(rc)
		archMust(t, err)
		_ = rc.Close()
		files[f.Name] = b
		if bytes.Contains(b, []byte(archSecret)) {
			t.Fatalf("图片本体泄漏进了 %s", f.Name)
		}
		// 范围外工作流的会话、群消息、任务板、追加都不能出现（绑定了本项目的群里列出它的成员名字是应有之义，不在此列）
		for _, leak := range []string{"别的群", "别的模块", "s-other-1", "s-foreign-1", "追加 other"} {
			if bytes.Contains(b, []byte(leak)) {
				t.Fatalf("范围外的数据 %q 混进了 %s", leak, f.Name)
			}
		}
	}
	// 群消息文件：里面的 JSON 行数 = 消息数
	var groupFile string
	for name := range files {
		if strings.HasPrefix(name, "groups/") && strings.HasSuffix(name, ".jsonl") && bytes.Contains(files[name], []byte(`"grp:aaaa0001"`)) {
			groupFile = name
		}
	}
	if groupFile == "" || bytes.Count(files[groupFile], []byte("\n")) != 7 {
		t.Fatalf("没找到 grp:aaaa0001 的消息文件或行数不对: %q", groupFile)
	}

	// 同样的输入 → 同样的字节
	again, _ := export(archive.Options{})
	if !bytes.Equal(data, again) {
		t.Fatal("同一份数据导出两次，字节不同")
	}

	// 续导：after_seq = 3 只给 4..7，旧文件（前 3 行）+ 续导文件 = 全量文件
	inc, im := export(archive.Options{AfterSeq: 3, Groups: []string{"grp:aaaa0001"}})
	if mm, problems := archive.Verify(bytes.NewReader(inc), int64(len(inc))); len(problems) != 0 || mm == nil {
		t.Fatalf("续导的包没通过核对: %v", problems)
	}
	if im.Counts.GroupMessages != 4 {
		t.Fatalf("续导应只有 4 条消息: %+v", im.Counts)
	}
	izr, err := zip.NewReader(bytes.NewReader(inc), int64(len(inc)))
	archMust(t, err)
	var incBody []byte
	for _, f := range izr.File {
		if f.Name == groupFile {
			rc, err := f.Open()
			archMust(t, err)
			incBody, _ = io.ReadAll(rc)
			_ = rc.Close()
		}
	}
	lines := bytes.SplitAfter(files[groupFile], []byte("\n"))
	head := bytes.Join(lines[:3], nil)
	if !bytes.Equal(append(append([]byte{}, head...), incBody...), files[groupFile]) {
		t.Fatal("旧文件（前 3 行）+ 续导文件 应等于全量文件")
	}
}

// 导出与其它请求并行：库只有一个连接，导出过程中别的读写不能被饿死，导出本身也不能死锁。
func TestArchiveSource_DoesNotStarveOtherRequests(t *testing.T) {
	s := seedArchive(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	src, err := s.st.NewArchiveSource(ctx, s.pid)
	archMust(t, err)
	done := make(chan error, 1)
	go func() {
		var buf bytes.Buffer
		_, err := archive.Export(ctx, src, archive.Options{PageSize: 1}, &buf) // 页大小 1：尽量多地来回访问数据库
		done <- err
	}()
	for i := 0; i < 20; i++ {
		var n int64
		if err := s.st.DB().WithContext(ctx).Model(&model.FeedbackSession{}).Count(&n).Error; err != nil {
			t.Fatalf("导出期间的其它读取失败: %v", err)
		}
	}
	select {
	case err := <-done:
		archMust(t, err)
	case <-ctx.Done():
		t.Fatal("导出超时（可能死锁在唯一的数据库连接上）")
	}
}
