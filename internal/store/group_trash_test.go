package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 群聊回收站（#321）：整个群搬进回收站再原样恢复、「现在不能删」的拦截、群级授权撤销且恢复不还原、未读提醒撤回、
// 保留期满的清理、快照被篡改 / 冲突时的安全性，以及「归档的群不再发群授权」。

const groupTrashTitle = "归档讨论群"

type groupTrashFix struct {
	t     *testing.T
	st    *Store
	ctx   context.Context
	p     *model.Project
	g     *model.Conversation
	grant *model.ACLGrant
}

// newGroupTrashFix 造一个「带齐各种附属数据」的群（还没归档）：
// 绑定了项目；成员 wf-a、wf-b（各自的会话都在）；两条带 @ 的消息（wf-a、wf-b 各收到一条未读提醒）、一条没有 @ 的；
// 你的已读位置；一条以这个群为主体的项目授权。
func newGroupTrashFix(t *testing.T) *groupTrashFix {
	t.Helper()
	st := newGroupStore(t)
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	p, err := st.CreateProject(ctx, ProjectInput{Name: "归档项目", Slug: "gt-p"})
	if err != nil {
		t.Fatal(err)
	}
	seedWorkflowDir(t, st, "wf-a", "h", "/gt", time.Now())
	seedWorkflowDir(t, st, "wf-b", "h", "/gt", time.Now())
	g, err := st.CreateGroup(ctx, CreateGroupInput{Title: groupTrashTitle, ProjectID: strconv.Itoa(int(p.ID)), Members: []string{"wf-a", "wf-b"}})
	if err != nil {
		t.Fatal(err)
	}
	post(t, st, g, "human", "user", "大家看看这个方案", "wf-a")
	post(t, st, g, "workflow", "wf-a", "我觉得可以", "wf-b")
	post(t, st, g, "human", "user", "没有 @ 的一条")
	if err := st.AdvanceGroupRead(ctx, g.ID, model.ConversationReaderHuman, GroupHumanRef, 3); err != nil {
		t.Fatal(err)
	}
	grant, err := st.CreateGrant(ctx, GrantInput{
		ProjectID: p.ID, PrincipalKind: model.PrincipalGroup, PrincipalRef: g.ID, ScopeKind: model.ScopeProject, ScopeRef: "x", Role: model.RoleRead,
		GrantedByKind: "human", GrantedByRef: "human", GrantedByLabel: "你",
	})
	if err != nil {
		t.Fatal(err)
	}
	return &groupTrashFix{t: t, st: st, ctx: ctx, p: p, g: g, grant: grant}
}

func (f *groupTrashFix) archive() {
	f.t.Helper()
	yes := true
	if _, err := f.st.UpdateGroup(f.ctx, f.g.ID, UpdateGroupInput{Archived: &yes}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *groupTrashFix) trash() *GroupTrashResult {
	f.t.Helper()
	res, err := f.st.TrashGroup(f.ctx, GroupTrashInput{GroupID: f.g.ID, ConfirmName: groupTrashTitle})
	if err != nil {
		f.t.Fatalf("TrashGroup: %v", err)
	}
	return res
}

// groupState 是一个群在各张表里的全部数据。
type groupState struct {
	Conv    []model.Conversation
	Members []model.ConversationMember
	Msgs    []model.ChatMessage
	Reads   []model.ConversationRead
}

func (f *groupTrashFix) state() groupState {
	f.t.Helper()
	db := f.st.db.WithContext(f.ctx)
	var s groupState
	if err := db.Where("id = ?", f.g.ID).Find(&s.Conv).Error; err != nil {
		f.t.Fatal(err)
	}
	if err := db.Where("conversation_id = ?", f.g.ID).Order("id").Find(&s.Members).Error; err != nil {
		f.t.Fatal(err)
	}
	if err := db.Where("conversation_id = ?", f.g.ID).Order("seq").Find(&s.Msgs).Error; err != nil {
		f.t.Fatal(err)
	}
	if err := db.Where("conversation_id = ?", f.g.ID).Order("id").Find(&s.Reads).Error; err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (s groupState) empty() bool {
	return len(s.Conv)+len(s.Members)+len(s.Msgs)+len(s.Reads) == 0
}

// canon 把状态规整成可比较的 JSON：成员行与已读行的自增编号恢复时会重新分配，比较前清零（消息的编号与序号必须原样）。
func (s groupState) canon(t *testing.T) string {
	t.Helper()
	c := s
	c.Members = append([]model.ConversationMember(nil), s.Members...)
	for i := range c.Members {
		c.Members[i].ID = 0
	}
	c.Reads = append([]model.ConversationRead(nil), s.Reads...)
	for i := range c.Reads {
		c.Reads[i].ID = 0
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (f *groupTrashFix) mentionRows(wf string) []model.QueuedFeedback {
	f.t.Helper()
	var rows []model.QueuedFeedback
	if err := f.st.db.Where("workflow_id = ? AND kind = ? AND conversation_id = ?", wf, model.InboxKindChatMention, f.g.ID).Order("id").Find(&rows).Error; err != nil {
		f.t.Fatal(err)
	}
	return rows
}

func TestGroupTrash_PreviewAndBlockers(t *testing.T) {
	f := newGroupTrashFix(t)

	// 还没归档：预览能看、但有拦截；真删被拒绝，什么都不动。
	prev, err := f.st.PreviewGroupTrash(f.ctx, f.g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if prev.Archived || len(prev.Blockers) != 1 || !strings.Contains(prev.Blockers[0], "归档") {
		t.Fatalf("未归档应有「先归档」的拦截: %+v", prev)
	}
	before := f.state()
	_, err = f.st.TrashGroup(f.ctx, GroupTrashInput{GroupID: f.g.ID, ConfirmName: groupTrashTitle})
	wantAppErr(t, err, "归档")
	if got := f.state(); got.canon(t) != before.canon(t) {
		t.Fatal("被拒绝的删除不应改动任何数据")
	}
	if rows := f.mentionRows("wf-a"); len(rows) != 1 || rows[0].Status != "pending" {
		t.Fatalf("被拒绝的删除不应动提醒: %+v", rows)
	}

	// 归档之后：没有拦截，范围与数字对得上。
	f.archive()
	snap := f.state()
	prev, err = f.st.PreviewGroupTrash(f.ctx, f.g.ID)
	if err != nil {
		t.Fatal(err)
	}
	msgs := snap.Msgs
	if !prev.Archived || len(prev.Blockers) != 0 || prev.ConfirmName != groupTrashTitle ||
		prev.Messages != len(msgs) || prev.Members != 3 || prev.ActiveMembers != 2 ||
		prev.UnreadMentions != 2 || prev.RetentionDays != DefaultTrashRetentionDays || prev.Bytes <= 0 ||
		prev.ProjectName != "归档项目" || prev.ProjectID != strconv.Itoa(int(f.p.ID)) {
		t.Fatalf("预览数字不对: %+v（消息 %d）", prev, len(msgs))
	}
	if len(prev.Grants) != 1 || prev.Grants[0].ID != f.grant.ID || prev.Grants[0].ProjectName != "归档项目" || prev.Grants[0].Role != model.RoleRead {
		t.Fatalf("预览应列出将被撤销的群授权: %+v", prev.Grants)
	}

	// 预览是只读的。
	if got := f.state(); got.canon(t) != snap.canon(t) {
		t.Fatal("预览不应改动任何数据")
	}
	if rows := f.mentionRows("wf-a"); len(rows) != 1 || rows[0].Status != "pending" {
		t.Fatalf("预览不应动提醒: %+v", rows)
	}
	if list, _ := f.st.ListGroupTrash(f.ctx); len(list) != 0 {
		t.Fatal("预览不应产生回收站条目")
	}
}

func TestGroupTrash_WrongNameAndNotFound(t *testing.T) {
	f := newGroupTrashFix(t)
	f.archive()
	before := f.state()
	for _, bad := range []string{"", "归档讨论", "归档讨论群2", "别的群"} {
		_, err := f.st.TrashGroup(f.ctx, GroupTrashInput{GroupID: f.g.ID, ConfirmName: bad})
		wantAppErr(t, err, "不一致")
	}
	if got := f.state(); got.canon(t) != before.canon(t) {
		t.Fatal("名字不对不应改动任何数据")
	}
	if list, _ := f.st.ListGroupTrash(f.ctx); len(list) != 0 {
		t.Fatal("名字不对不应产生条目")
	}

	_, err := f.st.PreviewGroupTrash(f.ctx, "grp:nope0000")
	wantAppErr(t, err, "群不存在")
	_, err = f.st.TrashGroup(f.ctx, GroupTrashInput{GroupID: "grp:nope0000", ConfirmName: "x"})
	wantAppErr(t, err, "群不存在")
	_, err = f.st.TrashGroup(f.ctx, GroupTrashInput{GroupID: "  "})
	wantAppErr(t, err, "缺少群编号")
	_, err = f.st.PreviewGroupTrash(f.ctx, "")
	wantAppErr(t, err, "缺少群编号")
	_, err = f.st.RestoreGroupTrash(f.ctx, 12345)
	wantAppErr(t, err, "没有这一条")
}

func TestGroupTrash_RoundTrip(t *testing.T) {
	f := newGroupTrashFix(t)
	f.archive()
	before := f.state()
	if len(before.Conv) != 1 || len(before.Members) != 3 || len(before.Msgs) < 7 || len(before.Reads) == 0 || before.Conv[0].ArchivedAt == nil {
		t.Fatalf("造数据不对: 群 %d 成员 %d 消息 %d 已读 %d", len(before.Conv), len(before.Members), len(before.Msgs), len(before.Reads))
	}

	now := time.Now().Round(time.Second)
	res, err := f.st.TrashGroup(f.ctx, GroupTrashInput{GroupID: f.g.ID, ConfirmName: "  " + groupTrashTitle + " ", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	entry := res.Entry
	if entry.GroupID != f.g.ID || entry.Title != groupTrashTitle || entry.ProjectID != strconv.Itoa(int(f.p.ID)) ||
		entry.Members != 3 || entry.ActiveMembers != 2 || entry.Messages != len(before.Msgs) || entry.GrantCount != 1 ||
		entry.SizeBytes <= 0 || entry.Payload != nil || entry.FormatVersion != groupTrashFormatVersion {
		t.Fatalf("条目内容不对: %+v", entry)
	}
	if !entry.TrashedAt.Equal(now) || !entry.ExpiresAt.Equal(now.Add(DefaultTrashRetentionDays*24*time.Hour)) {
		t.Fatalf("删除时间 / 到期时间不对: %v %v", entry.TrashedAt, entry.ExpiresAt)
	}
	if res.RetractedMentions != 2 || len(res.Grants) != 1 || res.Grants[0].ID != f.grant.ID {
		t.Fatalf("结果里的撤回 / 撤销数量不对: %+v", res)
	}

	// 原表里一行不剩；项目与会话从不被删。
	if got := f.state(); !got.empty() {
		t.Fatalf("删除后原表里不应剩下这个群的数据: %+v", got)
	}
	if _, err := f.st.GetProject(f.ctx, f.p.ID); err != nil {
		t.Fatalf("项目不应被删: %v", err)
	}
	var alive int64
	if err := f.st.db.Model(&model.FeedbackSession{}).Where("workflow_id IN ?", []string{"wf-a", "wf-b"}).Count(&alive).Error; err != nil || alive != 2 {
		t.Fatalf("成员的会话不应被删: %d %v", alive, err)
	}
	if _, err := f.st.GetGroup(f.ctx, f.g.ID); err == nil {
		t.Fatal("群应该已经不在了")
	}

	// 群级授权被撤销（写了 revoked_at），不再有效。
	var gr model.ACLGrant
	if err := f.st.db.First(&gr, f.grant.ID).Error; err != nil || gr.RevokedAt == nil {
		t.Fatalf("授权应被撤销: %+v %v", gr, err)
	}
	if gs, _ := f.st.ActiveGrantsFor(f.ctx, f.p.ID, 0, []string{f.g.ID}); len(gs) != 0 {
		t.Fatalf("撤销后不应有有效授权: %d", len(gs))
	}
	// 未读 @ 提醒被撤回：收件箱里不再有 pending。
	for _, wf := range []string{"wf-a", "wf-b"} {
		rows := f.mentionRows(wf)
		if len(rows) != 1 || rows[0].Status != "revoked" || pendingMentions(t, f.st, wf) != 0 {
			t.Fatalf("%s 的提醒应被撤回: %+v", wf, rows)
		}
	}

	list, err := f.st.ListGroupTrash(f.ctx)
	if err != nil || len(list) != 1 || list[0].ID != entry.ID || list[0].Payload != nil {
		t.Fatalf("回收站列表不对（不应带快照正文）: %+v %v", list, err)
	}

	// 恢复：每一行原样放回（消息编号与序号一致），群仍是已归档，授权不还原。
	rr, err := f.st.RestoreGroupTrash(f.ctx, entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	after := f.state()
	if after.canon(t) != before.canon(t) {
		t.Fatalf("恢复后应与删除前逐行一致\n before %s\n after  %s", before.canon(t), after.canon(t))
	}
	if after.Conv[0].ArchivedAt == nil {
		t.Fatal("恢复后的群应仍是已归档")
	}
	if rr.GroupID != f.g.ID || rr.Title != groupTrashTitle || rr.Messages != len(before.Msgs) || rr.Members != 3 ||
		rr.LeftMembers != 0 || rr.ProjectCleared || len(rr.RevokedGrants) != 1 || rr.RevokedGrants[0].ID != f.grant.ID ||
		rr.RevokedGrants[0].ProjectName != "归档项目" {
		t.Fatalf("恢复结果不对: %+v", rr)
	}
	if gs, _ := f.st.ActiveGrantsFor(f.ctx, f.p.ID, 0, []string{f.g.ID}); len(gs) != 0 {
		t.Fatal("恢复不应把群级授权还回去")
	}
	if err := f.st.db.First(&gr, f.grant.ID).Error; err != nil || gr.RevokedAt == nil {
		t.Fatalf("授权仍应是已撤销: %+v %v", gr, err)
	}
	for _, wf := range []string{"wf-a", "wf-b"} {
		if rows := f.mentionRows(wf); len(rows) != 1 || rows[0].Status != "revoked" {
			t.Fatalf("被撤回的提醒恢复后仍是撤回: %+v", rows)
		}
	}
	if list, _ := f.st.ListGroupTrash(f.ctx); len(list) != 0 {
		t.Fatal("恢复后回收站里不应再有这一条")
	}
	_, err = f.st.RestoreGroupTrash(f.ctx, entry.ID)
	wantAppErr(t, err, "没有这一条")

	// 恢复回来的群可以照常取消归档、继续发言（序号接着往下）。
	no := false
	if _, err := f.st.UpdateGroup(f.ctx, f.g.ID, UpdateGroupInput{Archived: &no}); err != nil {
		t.Fatal(err)
	}
	res2 := post(t, f.st, f.g, "human", "user", "恢复之后的新消息")
	if res2.Message.Seq <= after.Msgs[len(after.Msgs)-1].Seq {
		t.Fatalf("恢复后序号应接着往下: %d", res2.Message.Seq)
	}
}

// 未读提醒的撤回沿用用户撤回追加的语义（见 RevokeQueuedFeedback）：智能体已经知道的（读到过全文、被 hook 提醒过）记下撤回时间，
// 下次读收件箱会被告知忽略；完全不知道的直接作废；已经读过（consumed）的提醒行原样不动。
func TestGroupTrash_MentionRetractSemantics(t *testing.T) {
	f := newGroupTrashFix(t)
	ctx := f.ctx
	if err := f.st.AddGroupMembers(ctx, f.g.ID, GroupHumanRef, []string{"wf-c"}); err != nil {
		t.Fatal(err)
	}
	post(t, f.st, f.g, "human", "user", "给 C 的一条", "wf-c")                // wf-c：完全没人知道
	read := post(t, f.st, f.g, "human", "user", "给 A 的第二条（会被读掉）", "wf-a") // wf-a：这一条会被标成已读
	if err := f.st.MarkGroupMentionsRead(ctx, f.g.ID, "wf-a", []uint{read.Message.ID}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// wf-a 的第一条已经被读到过全文；wf-b 的那条被 hook 提醒过。
	aRows := f.mentionRows("wf-a")
	if len(aRows) != 2 {
		t.Fatalf("wf-a 应有两行提醒: %+v", aRows)
	}
	if err := f.st.db.Model(&model.QueuedFeedback{}).Where("id = ?", aRows[0].ID).Update("delivered_at", now).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.st.db.Model(&model.QueuedFeedback{}).Where("workflow_id = ?", "wf-b").Update("notified_count", 1).Error; err != nil {
		t.Fatal(err)
	}
	f.archive()
	res := f.trash()
	if res.RetractedMentions != 3 {
		t.Fatalf("3 条未读提醒应被撤回（wf-a 第一条、wf-b、wf-c）: %d", res.RetractedMentions)
	}
	byWF := map[string][]model.QueuedFeedback{}
	for _, wf := range []string{"wf-a", "wf-b", "wf-c"} {
		byWF[wf] = f.mentionRows(wf)
	}
	if a := byWF["wf-a"]; len(a) != 2 || a[0].Status != "revoked" || a[0].RetractedAt == nil || a[1].Status != "consumed" || a[1].RetractedAt != nil {
		t.Fatalf("wf-a：读到过的撤回并记时间，已读过的不动: %+v", a)
	}
	if b := byWF["wf-b"]; len(b) != 1 || b[0].Status != "revoked" || b[0].RetractedAt == nil {
		t.Fatalf("wf-b：被提醒过的算「知道」，应记撤回时间: %+v", b)
	}
	if c := byWF["wf-c"]; len(c) != 1 || c[0].Status != "revoked" || c[0].RetractedAt != nil {
		t.Fatalf("wf-c：完全不知道的直接作废，不记撤回时间: %+v", c)
	}
}

func TestGroupTrash_AtomicWhenTooLarge(t *testing.T) {
	f := newGroupTrashFix(t)
	f.archive()
	before := f.state()
	old := trashMaxPayloadBytes
	trashMaxPayloadBytes = 64
	defer func() { trashMaxPayloadBytes = old }()

	_, err := f.st.TrashGroup(f.ctx, GroupTrashInput{GroupID: f.g.ID, ConfirmName: groupTrashTitle})
	wantAppErr(t, err, "这个群聊太大")
	if got := f.state(); got.canon(t) != before.canon(t) {
		t.Fatal("放不进回收站时不应删任何内容")
	}
	if list, _ := f.st.ListGroupTrash(f.ctx); len(list) != 0 {
		t.Fatal("失败不应留下条目")
	}
	var gr model.ACLGrant
	if err := f.st.db.First(&gr, f.grant.ID).Error; err != nil || gr.RevokedAt != nil {
		t.Fatalf("失败不应撤销授权: %+v %v", gr, err)
	}
	if rows := f.mentionRows("wf-a"); len(rows) != 1 || rows[0].Status != "pending" {
		t.Fatalf("失败不应撤回提醒: %+v", rows)
	}
}

// 恢复时的适配：成员工作流已不存在 → 放回时记为已离开；绑定的项目已不存在 → 清空绑定。
func TestGroupTrash_RestoreAdjustsGoneMembersAndProject(t *testing.T) {
	f := newGroupTrashFix(t)
	f.archive()
	entry := f.trash().Entry

	// 删群之后：wf-b 的会话进了会话回收站 / 被清掉了（没有任何轮次、也没有智能体状态），项目也被删了。
	if err := f.st.db.Where("workflow_id = ?", "wf-b").Delete(&model.FeedbackSession{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.st.db.Delete(&model.Project{}, f.p.ID).Error; err != nil {
		t.Fatal(err)
	}

	rr, err := f.st.RestoreGroupTrash(f.ctx, entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rr.LeftMembers != 1 || !rr.ProjectCleared || rr.ClearedProjectID != strconv.Itoa(int(f.p.ID)) {
		t.Fatalf("恢复结果不对: %+v", rr)
	}
	s := f.state()
	if len(s.Conv) != 1 || s.Conv[0].ProjectID != "" {
		t.Fatalf("项目已不存在时应清空绑定: %+v", s.Conv)
	}
	left := map[string]bool{}
	for _, m := range s.Members {
		left[m.MemberRef] = m.LeftAt != nil
	}
	if !left["wf-b"] || left["wf-a"] || left[GroupHumanRef] {
		t.Fatalf("只有已不存在的 wf-b 应被记为已离开: %+v", left)
	}
	// 消息一条不少。
	if len(s.Msgs) != entry.Messages {
		t.Fatalf("消息数 %d，期望 %d", len(s.Msgs), entry.Messages)
	}
}

func TestGroupTrash_RestoreConflictAndCorruptSnapshots(t *testing.T) {
	f := newGroupTrashFix(t)
	f.archive()
	entry := f.trash().Entry

	// 同编号的群已经存在：拒绝，条目留着，不留半截数据。
	if err := f.st.db.Create(&model.Conversation{ID: f.g.ID, Kind: model.ConversationKindGroup, Title: "新群", CreatedBy: "human"}).Error; err != nil {
		t.Fatal(err)
	}
	_, err := f.st.RestoreGroupTrash(f.ctx, entry.ID)
	wantAppErr(t, err, "同编号的群聊")
	var n int64
	f.st.db.Model(&model.ChatMessage{}).Where("conversation_id = ?", f.g.ID).Count(&n)
	if n != 0 {
		t.Fatalf("冲突时不应放回任何消息: %d", n)
	}
	if err := f.st.db.Delete(&model.Conversation{}, "id = ?", f.g.ID).Error; err != nil {
		t.Fatal(err)
	}
	if list, _ := f.st.ListGroupTrash(f.ctx); len(list) != 1 {
		t.Fatal("恢复失败时条目应还在")
	}

	setPayload := func(payload []byte, version int) {
		t.Helper()
		if err := f.st.db.Model(&model.GroupTrash{}).Where("id = ?", entry.ID).Updates(map[string]any{"payload": payload, "format_version": version}).Error; err != nil {
			t.Fatal(err)
		}
	}
	var orig model.GroupTrash
	if err := f.st.db.First(&orig, entry.ID).Error; err != nil {
		t.Fatal(err)
	}

	// 格式版本不认识 / 不是 gzip / 不是 JSON。
	setPayload(orig.Payload, 99)
	_, err = f.st.RestoreGroupTrash(f.ctx, entry.ID)
	wantAppErr(t, err, "格式")
	setPayload([]byte("not gzip"), groupTrashFormatVersion)
	_, err = f.st.RestoreGroupTrash(f.ctx, entry.ID)
	wantAppErr(t, err, "已损坏")
	var junk bytes.Buffer
	gz := gzip.NewWriter(&junk)
	_, _ = gz.Write([]byte("{not json"))
	_ = gz.Close()
	setPayload(junk.Bytes(), groupTrashFormatVersion)
	_, err = f.st.RestoreGroupTrash(f.ctx, entry.ID)
	wantAppErr(t, err, "已损坏")

	// 快照里夹带别的群的消息：整体拒绝，群本身也不能留下（同一个事务回滚）。
	w := newTrashWriterFor("这个群聊")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(w.put(groupTrashRecMeta, groupTrashMeta{Version: groupTrashFormatVersion, GroupID: f.g.ID, Title: "x", TrashedAt: time.Now()}))
	must(w.put(groupTrashRecConversation, model.Conversation{ID: f.g.ID, Kind: model.ConversationKindGroup, Title: "x", CreatedBy: "human"}))
	must(w.put(groupTrashRecMessage, model.ChatMessage{ConversationID: "grp:other000", Seq: 1, SenderKind: "human", Kind: model.ChatKindText, Body: "夹带"}))
	forged, err := w.finish()
	must(err)
	setPayload(forged, groupTrashFormatVersion)
	_, err = f.st.RestoreGroupTrash(f.ctx, entry.ID)
	wantAppErr(t, err, "对不上的消息")
	if _, err := f.st.GetGroup(f.ctx, f.g.ID); err == nil {
		t.Fatal("被拒绝的恢复不应留下群本身")
	}
	var foreign int64
	f.st.db.Model(&model.ChatMessage{}).Where("conversation_id = ?", "grp:other000").Count(&foreign)
	if foreign != 0 {
		t.Fatal("被拒绝的恢复不应写进别的群的消息")
	}

	// 快照开头的信息与条目对不上 / 没有群本身。
	w = newTrashWriterFor("这个群聊")
	must(w.put(groupTrashRecMeta, groupTrashMeta{Version: groupTrashFormatVersion, GroupID: "grp:other000", Title: "x", TrashedAt: time.Now()}))
	bad, err := w.finish()
	must(err)
	setPayload(bad, groupTrashFormatVersion)
	_, err = f.st.RestoreGroupTrash(f.ctx, entry.ID)
	wantAppErr(t, err, "对不上")
	w = newTrashWriterFor("这个群聊")
	must(w.put(groupTrashRecMeta, groupTrashMeta{Version: groupTrashFormatVersion, GroupID: f.g.ID, Title: "x", TrashedAt: time.Now()}))
	noConv, err := w.finish()
	must(err)
	setPayload(noConv, groupTrashFormatVersion)
	_, err = f.st.RestoreGroupTrash(f.ctx, entry.ID)
	wantAppErr(t, err, "没有群聊本身")

	// 原来的好快照放回去，仍然能正常恢复。
	setPayload(orig.Payload, groupTrashFormatVersion)
	if _, err := f.st.RestoreGroupTrash(f.ctx, entry.ID); err != nil {
		t.Fatalf("好快照应能恢复: %v", err)
	}
}

func TestGroupTrash_PurgeExpired(t *testing.T) {
	f := newGroupTrashFix(t)
	f.archive()
	now := time.Now()
	entry, err := f.st.TrashGroup(f.ctx, GroupTrashInput{GroupID: f.g.ID, ConfirmName: groupTrashTitle, Now: now.Add(-31 * 24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	// 另一个群，29 天前删的：还在保留期内。
	g2, err := f.st.CreateGroup(f.ctx, CreateGroupInput{Title: "另一个群", Members: []string{"wf-a"}})
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := f.st.UpdateGroup(f.ctx, g2.ID, UpdateGroupInput{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	fresh, err := f.st.TrashGroup(f.ctx, GroupTrashInput{GroupID: g2.ID, ConfirmName: "另一个群", Now: now.Add(-29 * 24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	gone, err := f.st.PurgeExpiredGroupTrash(f.ctx, now)
	if err != nil || len(gone) != 1 || gone[0].ID != entry.Entry.ID || gone[0].Payload != nil || gone[0].Messages != entry.Entry.Messages {
		t.Fatalf("应只清掉保留期已满的那一条（且不带正文）: %+v %v", gone, err)
	}
	list, _ := f.st.ListGroupTrash(f.ctx)
	if len(list) != 1 || list[0].ID != fresh.Entry.ID {
		t.Fatalf("保留期内的应还在: %+v", list)
	}
	_, err = f.st.RestoreGroupTrash(f.ctx, entry.Entry.ID)
	wantAppErr(t, err, "没有这一条")
	if _, err := f.st.RestoreGroupTrash(f.ctx, fresh.Entry.ID); err != nil {
		t.Fatalf("保留期内的应能恢复: %v", err)
	}
	if again, err := f.st.PurgeExpiredGroupTrash(f.ctx, now); err != nil || len(again) != 0 {
		t.Fatalf("再清一次应没有可清的: %+v %v", again, err)
	}
}

// 归档的群不再给成员发群授权（#321，Q209）：成员关系与授权记录都在，只是判定时这个群不出现；取消归档后自动恢复。
func TestGroupRefsOfIdentity_ArchivedGroupConfersNoGrant(t *testing.T) {
	f := newGroupTrashFix(t)
	ctx := f.ctx
	refs := func() []string { return f.st.GroupRefsOfIdentity(ctx, "wf-b", 0) }
	grants := func() int {
		gs, err := f.st.ActiveGrantsForCaller(ctx, f.p.ID, 0, "wf-b")
		if err != nil {
			t.Fatal(err)
		}
		return len(gs)
	}
	if r := refs(); len(r) != 1 || r[0] != f.g.ID || grants() != 1 {
		t.Fatalf("没归档时成员应继承群授权: %v %d", r, grants())
	}
	f.archive()
	if r := refs(); len(r) != 0 || grants() != 0 {
		t.Fatalf("归档后不应再继承群授权: %v %d", r, grants())
	}
	// 成员关系与授权记录本身都没动。
	if ms, _ := f.st.ListGroupMembers(ctx, f.g.ID, false); len(ms) != 3 {
		t.Fatalf("归档不应移出成员: %d", len(ms))
	}
	if gs, _ := f.st.ListGrants(ctx, f.p.ID, false); len(gs) != 1 {
		t.Fatalf("归档不应撤销授权记录: %d", len(gs))
	}
	no := false
	if _, err := f.st.UpdateGroup(ctx, f.g.ID, UpdateGroupInput{Archived: &no}); err != nil {
		t.Fatal(err)
	}
	if r := refs(); len(r) != 1 || grants() != 1 {
		t.Fatalf("取消归档后应恢复继承: %v %d", r, grants())
	}
	// 同一个工作流在一个归档的群、一个活跃的群里：只认活跃的那个。
	g2, err := f.st.CreateGroup(ctx, CreateGroupInput{Title: "活跃群", Members: []string{"wf-b"}})
	if err != nil {
		t.Fatal(err)
	}
	f.archive()
	if r := refs(); len(r) != 1 || r[0] != g2.ID {
		t.Fatalf("只应剩活跃的群: %v", r)
	}
}

// 全文索引跟着走：删群后这个群的消息搜不到，恢复后又能搜到（派生数据，删除时清、恢复后重建）。
func TestGroupTrash_SearchIndexFollowsTrashAndRestore(t *testing.T) {
	f := newSearchFix(t)
	g, err := f.st.CreateGroup(f.ctx, CreateGroupInput{Title: "索引群", Members: []string{"wf-a"}})
	f.must(err)
	_, err = f.st.PostGroupMessage(f.ctx, PostGroupInput{ConversationID: g.ID, SenderKind: "human", SenderRef: "user", SenderLabel: "user", Body: "星海漫游计划的第一条消息"})
	f.must(err)
	if r := f.search(SearchQuery{Q: "星海漫游"}); len(r.Hits) != 1 {
		t.Fatalf("删群前应能搜到: %v", ids(r))
	}
	yes := true
	_, err = f.st.UpdateGroup(f.ctx, g.ID, UpdateGroupInput{Archived: &yes})
	f.must(err)
	// 归档的群默认不进搜索结果；带上「含已归档」才看得到。
	if r := f.search(SearchQuery{Q: "星海漫游"}); len(r.Hits) != 0 {
		t.Fatalf("归档的群默认不应出现在搜索里: %v", ids(r))
	}
	if r := f.search(SearchQuery{Q: "星海漫游", IncludeArchived: true}); len(r.Hits) != 1 {
		t.Fatalf("含已归档应能搜到: %v", ids(r))
	}
	res, err := f.st.TrashGroup(f.ctx, GroupTrashInput{GroupID: g.ID, ConfirmName: "索引群"})
	f.must(err)
	if r := f.search(SearchQuery{Q: "星海漫游", IncludeArchived: true}); len(r.Hits) != 0 {
		t.Fatalf("删群后连「含已归档」也不应再搜到这个群的消息: %v", ids(r))
	}
	_, err = f.st.RestoreGroupTrash(f.ctx, res.Entry.ID)
	f.must(err)
	// 恢复回来的消息是按列以 map 插入的，GORM 回调认不出主键：恢复必须自己把「群消息」这一类标成待对账（后台协程随即处理）。
	e := f.st.search
	e.dirtyMu.Lock()
	marked := e.unknown[SearchKindChat]
	e.dirtyMu.Unlock()
	if !marked {
		t.Fatal("恢复后应把群消息这一类标成待对账")
	}
	f.sync() // 测试里没有后台协程：手动跑一轮同步，等价于后台对账
	if r := f.search(SearchQuery{Q: "星海漫游", IncludeArchived: true}); len(r.Hits) != 1 {
		t.Fatalf("恢复后应重新能搜到（群仍是已归档，要带「含已归档」）: %v", ids(r))
	}
	if r := f.search(SearchQuery{Q: "星海漫游"}); len(r.Hits) != 0 {
		t.Fatalf("恢复后的群仍是已归档，默认不应出现在搜索里: %v", ids(r))
	}
	no := false
	_, err = f.st.UpdateGroup(f.ctx, g.ID, UpdateGroupInput{Archived: &no})
	f.must(err)
	if r := f.search(SearchQuery{Q: "星海漫游"}); len(r.Hits) != 1 {
		t.Fatalf("取消归档后默认就能搜到: %v", ids(r))
	}
}
