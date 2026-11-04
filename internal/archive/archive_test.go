package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// ---------------------------------------------------------------- 假数据源

type fakeSource struct {
	proj      ProjectInfo
	wfs       []WorkflowInfo
	groups    []GroupInfo
	msgs      map[string][]model.ChatMessage
	tasks     *TaskSet
	confirms  []model.ConfirmItem
	inbox     []model.QueuedFeedback
	sessions  map[string][]SessionRow
	pageCalls int
	// failAfterPages > 0：第 N 次取群消息页时返回错误（模拟库在导出中途出问题）。
	failAfterPages int
}

func (f *fakeSource) Project() ProjectInfo { return f.proj }
func (f *fakeSource) Workflows(context.Context) ([]WorkflowInfo, error) {
	return append([]WorkflowInfo(nil), f.wfs...), nil
}
func (f *fakeSource) Groups(context.Context) ([]GroupInfo, error) {
	return append([]GroupInfo(nil), f.groups...), nil
}
func (f *fakeSource) GroupLastSeq(_ context.Context, id string) (int64, error) {
	ms := f.msgs[id]
	if len(ms) == 0 {
		return 0, nil
	}
	return ms[len(ms)-1].Seq, nil
}
func (f *fakeSource) GroupMessages(ctx context.Context, id string, after, upto int64, limit int) ([]model.ChatMessage, error) {
	f.pageCalls++
	if f.failAfterPages > 0 && f.pageCalls >= f.failAfterPages {
		return nil, errors.New("模拟：库读取失败")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []model.ChatMessage
	for _, m := range f.msgs[id] {
		if m.Seq > after && m.Seq <= upto {
			out = append(out, m)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}
func (f *fakeSource) Tasks(context.Context) (*TaskSet, error) { return f.tasks, nil }
func (f *fakeSource) Confirms(context.Context) ([]model.ConfirmItem, error) {
	return append([]model.ConfirmItem(nil), f.confirms...), nil
}
func (f *fakeSource) InboxIDs(context.Context) ([]uint, error) {
	ids := make([]uint, 0, len(f.inbox))
	for _, q := range f.inbox {
		ids = append(ids, q.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}
func (f *fakeSource) InboxRows(_ context.Context, ids []uint) ([]model.QueuedFeedback, error) {
	want := map[uint]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []model.QueuedFeedback
	for _, q := range f.inbox {
		if want[q.ID] {
			out = append(out, q)
		}
	}
	return out, nil
}
func (f *fakeSource) SessionsMaxRowID(context.Context) (int64, error) {
	var max int64
	for _, rows := range f.sessions {
		for _, r := range rows {
			if r.RowID > max {
				max = r.RowID
			}
		}
	}
	return max, nil
}
func (f *fakeSource) Sessions(_ context.Context, wf string, after, upto int64, limit int) ([]SessionRow, error) {
	var out []SessionRow
	for _, r := range f.sessions[wf] {
		if r.RowID > after && r.RowID <= upto {
			out = append(out, r)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

var (
	t0  = time.Date(2026, 10, 26, 3, 0, 0, 0, time.UTC)
	cst = time.FixedZone("CST", 8*3600)
)

func pi(n int) *int { return &n }

// buildFake 造一个有两个工作流（主会话 + 分支）、两个群、任务、确认项、450 条追加和会话轮次的项目。
func buildFake(groupMsgs, inboxRows int) *fakeSource {
	f := &fakeSource{
		proj: ProjectInfo{
			ID: 7, Slug: "demo", Name: "演示项目", Description: "归档测试", CreatedAt: t0.Add(-240 * time.Hour),
			Dirs: []DirInfo{{Host: "dev-box", Path: "/work/demo"}, {Host: "dev-box", Path: "/work/demo-wt"}},
		},
		msgs:     map[string][]model.ChatMessage{},
		sessions: map[string][]SessionRow{},
	}
	f.wfs = []WorkflowInfo{
		{ID: "wf-main", Title: "主会话", Host: "dev-box", Directory: "/work/demo", Via: ViaDirectory,
			Branches: []string{"wf-branch"}, FirstAt: t0.Add(-100 * time.Hour), LastAt: t0, Rounds: 7},
		{ID: "wf-branch", Title: "分支：重构", Host: "dev-box", Directory: "/work/demo-wt", Via: ViaDirectory,
			Branch: &model.WorkflowBranch{BranchWorkflowID: "wf-branch", ParentWorkflowID: "wf-main", CreatedBy: "human",
				Expose: model.BranchExpose{History: "summary", Say: true, Tasks: "read"}, CopyUserNotes: true, Status: "active", CreatedAt: t0.Add(-50 * time.Hour)},
			FirstAt: t0.Add(-50 * time.Hour), LastAt: t0.Add(-time.Hour), Rounds: 2},
		{ID: "wf:odd/ID 1", Title: "怪名字", Via: ViaBranch, FirstAt: t0, LastAt: t0, Rounds: 1},
	}
	f.groups = []GroupInfo{
		{Conversation: model.Conversation{ID: "grp:aaaa1111", Kind: "group", Title: "项目讨论", ProjectID: "7", CreatedBy: "human", CreatedAt: t0.Add(-90 * time.Hour)},
			Members: []GroupMember{
				{ConversationMember: model.ConversationMember{MemberKind: "human", MemberRef: "human", Role: "owner", JoinedAt: t0.Add(-90 * time.Hour), PushPolicy: "mentions"}, Name: "你"},
				{ConversationMember: model.ConversationMember{MemberKind: "workflow", MemberRef: "wf-main", Role: "member", AddedBy: "human", JoinedAt: t0.Add(-89 * time.Hour), PushPolicy: "mentions"}, Name: "主会话"},
				{ConversationMember: model.ConversationMember{MemberKind: "workflow", MemberRef: "wf-branch", Role: "member", JoinedAt: t0.Add(-80 * time.Hour), LeftAt: ptrTime(t0.Add(-10 * time.Hour))}, Name: "分支：重构"},
			}},
		{Conversation: model.Conversation{ID: "grp:bbbb2222", Kind: "group", Title: "跨项目群", CreatedBy: "human", CreatedAt: t0.Add(-30 * time.Hour)},
			Members: []GroupMember{
				{ConversationMember: model.ConversationMember{MemberKind: "workflow", MemberRef: "wf-main", Role: "member", JoinedAt: t0.Add(-30 * time.Hour)}, Name: "主会话"},
				{ConversationMember: model.ConversationMember{MemberKind: "workflow", MemberRef: "other-proj-wf", Role: "member", JoinedAt: t0.Add(-30 * time.Hour)}, Name: "别的项目"},
			}},
	}
	for i := 1; i <= groupMsgs; i++ {
		m := model.ChatMessage{
			ID: uint(1000 + i), ConversationID: "grp:aaaa1111", Seq: int64(i), SenderKind: "workflow", SenderRef: "wf-main",
			Kind: "text", Body: fmt.Sprintf("第 %d 条\n### 看起来像标题\n```\ncode\n```\n中文与 <html> & \"引号\"", i),
			CreatedAt: t0.Add(time.Duration(i) * time.Minute).In(cst), // 非 UTC 的时区：导出必须统一成 UTC
		}
		switch {
		case i%5 == 0:
			m.SenderKind, m.SenderRef = "human", "human"
			m.Mentions = []string{"wf-main", "all"}
		case i%7 == 0:
			m.SenderKind, m.SenderRef, m.Kind, m.Body = "system", "wf-branch", "system", "member_joined"
		case i%3 == 0:
			m.ReplyTo = fmt.Sprintf("m:%d", 1000+i-1)
		}
		f.msgs["grp:aaaa1111"] = append(f.msgs["grp:aaaa1111"], m)
	}
	f.msgs["grp:bbbb2222"] = []model.ChatMessage{
		{ID: 2001, ConversationID: "grp:bbbb2222", Seq: 1, SenderKind: "system", Kind: "system", Body: "group_created", CreatedAt: t0},
		{ID: 2002, ConversationID: "grp:bbbb2222", Seq: 2, SenderKind: "workflow", SenderRef: "other-proj-wf", Kind: "text", Body: "你好", CreatedAt: t0.Add(time.Minute)},
	}
	f.tasks = &TaskSet{
		Boards: []string{"p7", "w:wf:odd/ID 1"},
		Modules: []model.WorkModule{
			{ID: 2, BoardKey: "p7", Path: "核心/导出", Name: "导出", Depth: 1, Sort: 0, WorkflowID: "wf-main", CreatedAt: t0},
			{ID: 1, BoardKey: "p7", Path: "核心", Name: "核心", Description: "主干", Depth: 0, Sort: 0, WorkflowID: "wf-main", CreatedAt: t0},
		},
		Items: []model.WorkItem{
			{ID: 12, BoardKey: "p7", Seq: 2, WorkflowID: "wf-branch", Title: "子任务", Kind: "bug", State: "done", Conclusion: "修好了", ParentSeq: 1,
				CreatedBy: "agent", CreatedAt: t0, UpdatedAt: t0, ClosedAt: ptrTime(t0.Add(time.Hour)), ModulePath: "核心/导出", Percent: pi(100)},
			{ID: 11, BoardKey: "p7", Seq: 1, WorkflowID: "wf-main", Title: "批次任务", Kind: "feature", State: "doing", Stage: "dev", Description: "多行\n描述", Progress: "做到一半",
				Labels: model.StringArray{"a", "b"}, Refs: model.StringArray{"commit:abc1234"}, ModulePath: "核心", AssigneeWorkflowID: "wf-branch", AssignedByWorkflowID: "wf-main", ClaimState: "accepted",
				AssignedAt: ptrTime(t0), AcceptedAt: ptrTime(t0), CreatedBy: "human", CreatedAt: t0, UpdatedAt: t0.Add(time.Minute),
				Updates:  []model.WorkItemUpdate{{ID: 1, ActorKind: "agent", ActorWorkflowID: "wf-main", FromState: "todo", ToState: "doing", Text: "开工", CreatedAt: t0}},
				Sessions: []model.WorkItemSession{{SessionID: "s-1"}, {SessionID: "s-2"}}},
			{ID: 13, BoardKey: "w:wf:odd/ID 1", Seq: 1, WorkflowID: "wf:odd/ID 1", Title: "独立板上的任务", Kind: "ops", State: "todo", CreatedBy: "human", CreatedAt: t0, UpdatedAt: t0},
		},
	}
	opts := func(ids ...string) string {
		out := make([]model.ConfirmOption, 0, len(ids))
		for _, id := range ids {
			out = append(out, model.ConfirmOption{ID: id, Label: "选项 " + id, Detail: "说明 " + id, Recommended: id == "a"})
		}
		raw, _ := json.Marshal(out)
		return string(raw)
	}
	f.confirms = []model.ConfirmItem{
		{ID: 31, WorkflowID: "wf-main", Seq: 2, Kind: "ask", Title: "待答的问题", Body: "正文", OptionsJSON: opts("a", "b"), Risk: "L1", Status: "pending", CreatedBy: "agent", CreatedAt: t0, UpdatedAt: t0},
		{ID: 30, WorkflowID: "wf-main", Seq: 1, Kind: "plan", Title: "已答的方案", OptionsJSON: opts("a", "b", "c"), Multi: true, AllowNote: true, Risk: "L2", Status: "answered", TaskSeq: 1, DocKey: "design/x", Anchor: "#s1",
			AnswerJSON: `{"options":["a","c"],"note":"备注","custom":"自定义答复","by":"human"}`, AnsweredAt: ptrTime(t0.Add(time.Hour)), CreatedBy: "agent", CreatedAt: t0, UpdatedAt: t0.Add(time.Hour)},
		{ID: 32, WorkflowID: "wf-branch", Seq: 1, Kind: "ask", Title: "分支请示", OptionsJSON: opts("a"), Risk: "L1", Status: "pending", Addressee: "wf:wf-main",
			EscalatedAt: ptrTime(t0), EscalationJSON: `{"by":"agent:wf-main","note":"我定不了"}`, CreatedBy: "agent", CreatedAt: t0, UpdatedAt: t0},
	}
	for i := 1; i <= inboxRows; i++ {
		q := model.QueuedFeedback{
			ID: uint(5000 + i), WorkflowID: "wf-main", Kind: "append", Status: "consumed", ResponseText: fmt.Sprintf("追加 %d", i),
			UserMessages: model.StringArray{fmt.Sprintf("追加 %d", i)}, CreatedAt: t0.Add(time.Duration(i) * time.Second), AckedAt: ptrTime(t0.Add(time.Hour)),
			DeliveredAt: ptrTime(t0.Add(30 * time.Minute)), DeliveredVia: "feedback",
		}
		switch {
		case i%11 == 0:
			q.Kind, q.OriginRef, q.ResponseText = "answer", "c:Q1", "答复了 Q1"
			q.UserMessages = nil
		case i%13 == 0:
			q.Kind, q.SenderRef, q.Actor = "branch", "wf-branch", `{"kind":"branch","workflow":"wf-branch"}`
		case i%17 == 0:
			q.Status, q.DeliveredAt, q.RetractedAt = "revoked", nil, nil
			q.UserMessages = model.StringArray{"一", "二"}
		case i%19 == 0:
			q.Images = model.SessionImages{{Name: "shot.png", Format: "png", Hash: "abcdef0123456789", Width: 10, Height: 20, Data: "SECRET-BASE64-DATA"}}
		}
		f.inbox = append(f.inbox, q)
	}
	for i := 1; i <= 7; i++ {
		s := model.FeedbackSession{
			ID: fmt.Sprintf("s-%d", i), WorkflowID: "wf-main", Status: "completed", Title: fmt.Sprintf("第 %d 轮", i), Summary: fmt.Sprintf("汇报 %d\n- 要点", i),
			ResponseText: fmt.Sprintf("答复 %d", i), CreatedAt: t0.Add(time.Duration(i) * time.Hour), UpdatedAt: t0.Add(time.Duration(i) * time.Hour), RespondedAt: ptrTime(t0.Add(time.Duration(i)*time.Hour + time.Minute)),
			HostName: "dev-box", ProjectDirectory: "/work/demo", GitCommit: "abc1234", GitSubject: "feat: x",
		}
		if i == 3 {
			s.Images = model.SessionImages{{Name: "a.png", Format: "png", Hash: "0123456789abcdef", Width: 3, Height: 4, Data: "SECRET-BASE64-DATA"}}
		}
		f.sessions["wf-main"] = append(f.sessions["wf-main"], SessionRow{RowID: int64(100 + i), FeedbackSession: s})
	}
	for i := 1; i <= 2; i++ {
		f.sessions["wf-branch"] = append(f.sessions["wf-branch"], SessionRow{RowID: int64(200 + i), FeedbackSession: model.FeedbackSession{
			ID: fmt.Sprintf("b-%d", i), WorkflowID: "wf-branch", Kind: "notice", Status: "completed", Summary: "分支汇报", CreatedAt: t0, UpdatedAt: t0,
		}})
	}
	f.sessions["wf:odd/ID 1"] = []SessionRow{{RowID: 300, FeedbackSession: model.FeedbackSession{ID: "o-1", WorkflowID: "wf:odd/ID 1", Status: "pending", Summary: "怪名字的汇报", CreatedAt: t0, UpdatedAt: t0}}}
	return f
}

func ptrTime(t time.Time) *time.Time { return &t }

func docsFixture(context.Context) ([]DocFile, error) {
	return []DocFile{
		{Path: "z/last.md", Content: []byte("# last\n")},
		{Path: "INDEX.md", Content: []byte("# 目录\n"), Generated: true},
		{Path: "design/a.md", Content: []byte("# a\n正文\n")},
	}, nil
}

func baseOpts() Options {
	return Options{Now: time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC), HubVersion: "v-test", Docs: docsFixture}
}

// ---------------------------------------------------------------- 读 zip 的小工具

type unzipped struct {
	names []string
	files map[string][]byte
}

func unzip(t *testing.T, data []byte) unzipped {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("不是有效的 zip：%v", err)
	}
	u := unzipped{files: map[string][]byte{}}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		u.names = append(u.names, f.Name)
		u.files[f.Name] = b
	}
	return u
}

func export(t *testing.T, src Source, opts Options) ([]byte, *Manifest) {
	t.Helper()
	var buf bytes.Buffer
	m, err := Export(context.Background(), src, opts, &buf)
	if err != nil {
		t.Fatalf("导出失败：%v", err)
	}
	return buf.Bytes(), m
}

func lines(b []byte) []string {
	s := strings.TrimSuffix(string(b), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// ---------------------------------------------------------------- 测试

func TestExport_VerifiesAndCountsMatchSource(t *testing.T) {
	f := buildFake(25, 450)
	data, m := export(t, f, baseOpts())

	mm, probs := Verify(bytes.NewReader(data), int64(len(data)))
	if len(probs) != 0 {
		t.Fatalf("Verify 发现问题：%v", probs)
	}
	if mm.Format != FormatName || mm.FormatVersion != FormatVersion || mm.ExportedAt != "2026-10-26T12:00:00Z" || mm.HubVersion != "v-test" {
		t.Fatalf("清单头不对：%+v", mm)
	}
	if m.Counts != mm.Counts {
		t.Fatalf("返回的清单与包内清单不一致：%+v vs %+v", m.Counts, mm.Counts)
	}
	want := Counts{Workflows: 3, Groups: 2, GroupMessages: 27, Tasks: 3, TaskModules: 2, Confirms: 3, Inbox: 450, Sessions: 10, Docs: 2}
	if mm.Counts != want {
		t.Fatalf("counts 不对：\n got %+v\nwant %+v", mm.Counts, want)
	}
	if mm.Watermark.InboxMaxID != 5450 || mm.Watermark.TaskMaxID != 13 || mm.Watermark.ConfirmMaxID != 32 || mm.Watermark.SessionsMaxRowID != 300 {
		t.Fatalf("水位不对：%+v", mm.Watermark)
	}
	if mm.Watermark.GroupLastSeq["grp:aaaa1111"] != 25 || mm.Watermark.GroupLastSeq["grp:bbbb2222"] != 2 {
		t.Fatalf("群水位不对：%+v", mm.Watermark.GroupLastSeq)
	}
	if r := mm.IDRanges.Inbox; r == nil || r.First != 5001 || r.Last != 5450 {
		t.Fatalf("追加编号区间不对：%+v", mm.IDRanges.Inbox)
	}
	if r := mm.IDRanges.GroupMessages["grp:aaaa1111"]; r.FirstSeq != 1 || r.LastSeq != 25 || r.FirstID != "m:1001" || r.LastID != "m:1025" {
		t.Fatalf("群消息区间不对：%+v", r)
	}
	if len(mm.Project.Dirs) != 2 || mm.Project.Slug != "demo" {
		t.Fatalf("项目信息不对：%+v", mm.Project)
	}

	u := unzip(t, data)
	for _, need := range []string{
		"README.md", "workflows.jsonl", "groups.jsonl", "groups/grp-aaaa1111.jsonl", "groups/grp-aaaa1111.md", "groups/grp-bbbb2222.jsonl",
		"tasks.jsonl", "tasks.md", "task-modules.jsonl", "confirms.jsonl", "confirms.md", "inbox-user.jsonl",
		"sessions/wf-main.jsonl", "sessions/wf-main.md", "sessions/wf-branch.jsonl", "docs/design/a.md", "docs/INDEX.md", "docs/z/last.md", "manifest.json",
	} {
		if _, ok := u.files[need]; !ok {
			t.Errorf("压缩包里缺 %s；有：%v", need, u.names)
		}
	}
	if u.names[len(u.names)-1] != ManifestName {
		t.Fatalf("清单必须是最后一个文件，实际最后是 %s", u.names[len(u.names)-1])
	}
	// 记录数与数据一一对应。
	if got := len(lines(u.files["inbox-user.jsonl"])); got != 450 {
		t.Fatalf("inbox-user.jsonl 应有 450 行（超过网页的 200 条上限、跨了多个分页块），实际 %d", got)
	}
	if got := len(lines(u.files["groups/grp-aaaa1111.jsonl"])); got != 25 {
		t.Fatalf("群消息应有 25 行，实际 %d", got)
	}
	// 没有任何文件含有图片本体。
	for name, b := range u.files {
		if bytes.Contains(b, []byte("SECRET-BASE64-DATA")) {
			t.Errorf("%s 里出现了图片本体", name)
		}
	}
}

func TestExport_FileContentsAreDeterministic(t *testing.T) {
	f := buildFake(25, 40)
	a1, m1 := export(t, f, baseOpts())
	later := baseOpts()
	later.Now = later.Now.Add(48 * time.Hour)
	later.HubVersion = "v-other"
	a2, m2 := export(t, f, later)

	// 同样的时刻、同样的输入：整个压缩包逐字节相同。
	a3, _ := export(t, f, baseOpts())
	if !bytes.Equal(a1, a3) {
		t.Fatal("同样的输入与时刻导出两次，压缩包字节不同")
	}
	// 换了导出时刻：只有清单变，其余文件逐字节相同、校验和相同。
	if bytes.Equal(a1, a2) {
		t.Fatal("导出时刻不同，清单应当不同")
	}
	u1, u2 := unzip(t, a1), unzip(t, a2)
	for name, b := range u1.files {
		if name == ManifestName {
			continue
		}
		if !bytes.Equal(b, u2.files[name]) {
			t.Errorf("%s 在两次导出之间变了（数据文件里不该有时间戳之类的随机成分）", name)
		}
	}
	if len(m1.Files) != len(m2.Files) {
		t.Fatal("文件清单长度不同")
	}
	for i := range m1.Files {
		if m1.Files[i] != m2.Files[i] {
			t.Errorf("清单里的文件条目不同：%+v vs %+v", m1.Files[i], m2.Files[i])
		}
	}
	if m1.ExportedAt == m2.ExportedAt {
		t.Fatal("导出时刻应写进清单")
	}
}

func TestExport_PageSizeDoesNotChangeBytes(t *testing.T) {
	f := buildFake(25, 450)
	ref, _ := export(t, f, baseOpts())
	for _, ps := range []int{1, 2, 7, 24, 25, 26, 2000, 99999} {
		o := baseOpts()
		o.PageSize = ps
		got, _ := export(t, f, o)
		if !bytes.Equal(ref, got) {
			t.Fatalf("PageSize=%d 的导出与默认不同（分页边界吞了或重复了记录）", ps)
		}
	}
}

func TestExport_IncrementalConcatenationEqualsFull(t *testing.T) {
	full := buildFake(25, 5)
	_, mFull := export(t, full, baseOpts())
	fullFiles := unzip(t, mustBytes(export(t, full, baseOpts())))

	const cut = 10
	old := buildFake(25, 5)
	old.msgs["grp:aaaa1111"] = old.msgs["grp:aaaa1111"][:cut] // 「上次导出时」群里只有前 10 条
	oldFiles := unzip(t, mustBytes(export(t, old, baseOpts())))

	inc := baseOpts()
	inc.AfterSeq = cut
	inc.Groups = []string{"grp:aaaa1111"}
	incData, mInc := export(t, full, inc)
	incFiles := unzip(t, incData)

	for _, ext := range []string{".jsonl", ".md"} {
		name := "groups/grp-aaaa1111" + ext
		joined := append(append([]byte(nil), oldFiles.files[name]...), incFiles.files[name]...)
		if !bytes.Equal(joined, fullFiles.files[name]) {
			t.Fatalf("%s：旧文件 + 续导文件 ≠ 全量文件", name)
		}
	}
	if got := len(lines(incFiles.files["groups/grp-aaaa1111.jsonl"])); got != 15 {
		t.Fatalf("续导应只含 seq 11..25 共 15 行，实际 %d", got)
	}
	if mInc.Counts.Groups != 1 || mInc.Scope.AfterSeq != cut || len(mInc.Scope.Groups) != 1 {
		t.Fatalf("续导清单的范围不对：%+v counts=%+v", mInc.Scope, mInc.Counts)
	}
	if r := mInc.IDRanges.GroupMessages["grp:aaaa1111"]; r.FirstSeq != cut+1 || r.LastSeq != 25 {
		t.Fatalf("续导区间不对：%+v", r)
	}
	// 另一个群没有被选中，不在包里。
	if _, ok := incFiles.files["groups/grp-bbbb2222.jsonl"]; ok {
		t.Fatal("没选中的群不该出现在续导的包里")
	}
	_ = mFull
}

func mustBytes(b []byte, _ *Manifest) []byte { return b }

func TestExport_UnknownGroupFailsBeforeAnyByte(t *testing.T) {
	f := buildFake(3, 3)
	var buf bytes.Buffer
	o := baseOpts()
	o.Groups = []string{"grp:aaaa1111", "grp:nope"}
	_, err := Export(context.Background(), f, o, &buf)
	var ug *UnknownGroupError
	if !errors.As(err, &ug) || ug.ID != "grp:nope" {
		t.Fatalf("应返回 UnknownGroupError(grp:nope)，实际 %v", err)
	}
	if buf.Len() != 0 {
		t.Fatal("参数错误必须在写出第一个字节之前报告")
	}
	o = baseOpts()
	o.AfterSeq = -1
	if _, err := Export(context.Background(), f, o, &buf); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("负的 after_seq 应被拒绝，实际 %v", err)
	}
	// seq 是每个群各自的序号：不指明群就续导，同一个数字会套在所有群上、悄悄漏掉序号较小的群的消息，必须拒绝
	o = baseOpts()
	o.AfterSeq = 3
	o.Groups = nil
	if _, err := Export(context.Background(), f, o, &buf); !errors.Is(err, ErrInvalidOptions) || !strings.Contains(err.Error(), "group") {
		t.Fatalf("after_seq > 0 而没有指明群应被拒绝并提示用 group，实际 %v", err)
	}
	if buf.Len() != 0 {
		t.Fatal("参数错误必须在写出第一个字节之前报告")
	}
}

func TestExport_InterruptedPackIsDetectedAsBroken(t *testing.T) {
	f := buildFake(25, 5)
	f.failAfterPages = 2
	var buf bytes.Buffer
	_, err := Export(context.Background(), f, baseOpts(), &buf)
	if err == nil {
		t.Fatal("库读取失败时导出必须返回错误")
	}
	if _, probs := Verify(bytes.NewReader(buf.Bytes()), int64(buf.Len())); len(probs) == 0 {
		t.Fatal("被中断的包必须在核对时被判为不完整（缺清单 / 缺中央目录）")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f2 := buildFake(25, 5)
	buf.Reset()
	if _, err := Export(ctx, f2, baseOpts(), &buf); !errors.Is(err, context.Canceled) {
		t.Fatalf("ctx 取消后应返回 context.Canceled，实际 %v", err)
	}
}

func TestExport_RecordShapesAreStable(t *testing.T) {
	f := buildFake(25, 30)
	data, _ := export(t, f, baseOpts())
	u := unzip(t, data)

	// 群消息：字段与顺序固定；时间统一成 UTC。
	msg := lines(u.files["groups/grp-aaaa1111.jsonl"])[2] // seq 3：回复
	wantMsg := `{"group":"grp:aaaa1111","id":"m:1003","seq":3,"at":"2026-10-26T03:03:00Z","sender":{"kind":"workflow","ref":"wf-main","name":"主会话"},"kind":"text","text":"第 3 条\n### 看起来像标题\n` + "```" + `\ncode\n` + "```" + `\n中文与 <html> \u0026 \"引号\"","reply_to":"m:1002"}`
	// json.Encoder 关了 HTML 转义，所以 & 与 < > 原样输出；上面的 \u0026 写法用来保证测试读起来明确——换成原样比较。
	wantMsg = strings.ReplaceAll(wantMsg, `\u0026`, `&`)
	if msg != wantMsg {
		t.Fatalf("群消息记录的形状变了：\n got %s\nwant %s", msg, wantMsg)
	}
	// 系统行与 @ 提及。
	sys := lines(u.files["groups/grp-aaaa1111.jsonl"])[6] // seq 7
	if !strings.Contains(sys, `"sender":{"kind":"system","ref":"wf-branch","name":"系统"},"kind":"system","text":"member_joined"`) {
		t.Fatalf("系统行记录不对：%s", sys)
	}
	men := lines(u.files["groups/grp-aaaa1111.jsonl"])[4] // seq 5
	if !strings.Contains(men, `"sender":{"kind":"human","ref":"human","name":"用户"}`) || !strings.Contains(men, `"mentions":["wf-main","all"]`) {
		t.Fatalf("用户发言 / @ 记录不对：%s", men)
	}
	// 工作流：分支关系带开放范围。
	wfs := lines(u.files["workflows.jsonl"])
	if len(wfs) != 3 {
		t.Fatalf("workflows.jsonl 行数不对：%d", len(wfs))
	}
	wantBranch := `{"workflow":"wf-branch","title":"分支：重构","role":"branch","via":"directory","host":"dev-box","directory":"/work/demo-wt","branch":{"parent":"wf-main","created_by":"human","status":"active","expose":{"history":"summary","decide":false,"say":true,"params":"","launch":false,"tasks":"read"},"copy_user_notes":true,"created_at":"2026-10-24T01:00:00Z"},"rounds":2,"created_at":"2026-10-24T01:00:00Z","last_activity_at":"2026-10-26T02:00:00Z","sessions_file":"sessions/wf-branch.jsonl"}`
	var gotBranch string
	for _, l := range wfs {
		if strings.HasPrefix(l, `{"workflow":"wf-branch"`) {
			gotBranch = l
		}
	}
	if gotBranch != wantBranch {
		t.Fatalf("分支工作流记录的形状变了：\n got %s\nwant %s", gotBranch, wantBranch)
	}
	var wfMain, wfOdd WorkflowRecord
	for _, l := range wfs {
		var r WorkflowRecord
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		switch r.Workflow {
		case "wf-main":
			wfMain = r
		case "wf:odd/ID 1":
			wfOdd = r
		}
	}
	if wfMain.Role != RoleMain || len(wfMain.Branches) != 1 || wfMain.Branches[0] != "wf-branch" || wfMain.SessionsFile != "sessions/wf-main.jsonl" {
		t.Fatalf("主会话记录不对：%+v", wfMain)
	}
	if wfOdd.Role != RoleNone || wfOdd.Via != ViaBranch || !strings.HasPrefix(wfOdd.SessionsFile, "sessions/wf-odd-ID-1") {
		t.Fatalf("怪名字工作流的记录不对：%+v", wfOdd)
	}
	// 会话文件名里不能出现 / : 空格。
	for name := range u.files {
		if strings.Contains(name, " ") || strings.Contains(name, ":") || strings.Contains(name, "..") {
			t.Errorf("压缩包内路径不安全：%q", name)
		}
	}
	// 确认项：选项与答复完整。
	var answered ConfirmRecord
	for _, l := range lines(u.files["confirms.jsonl"]) {
		var c ConfirmRecord
		if err := json.Unmarshal([]byte(l), &c); err != nil {
			t.Fatal(err)
		}
		if c.Ref == "Q1" && c.Workflow == "wf-main" {
			answered = c
		}
	}
	if answered.Answer == nil || strings.Join(answered.Answer.Options, ",") != "a,c" || answered.Answer.Custom != "自定义答复" || answered.Answer.Note != "备注" || answered.Answer.By != "human" ||
		len(answered.Options) != 3 || answered.Options[0].Detail != "说明 a" || !answered.Options[0].Recommended || answered.AnsweredAt != "2026-10-26T04:00:00Z" {
		t.Fatalf("确认项记录不完整：%+v", answered)
	}
	// 追加：状态、种类、图片元数据、不重复 user_messages。
	var kinds = map[string]int{}
	var sawImage, sawTwo, sawDup bool
	for _, l := range lines(u.files["inbox-user.jsonl"]) {
		var q InboxRecord
		if err := json.Unmarshal([]byte(l), &q); err != nil {
			t.Fatal(err)
		}
		kinds[q.Kind]++
		if len(q.Images) == 1 && q.Images[0].Name == "shot.png" && q.Images[0].Hash == "abcdef0123456789" && q.Images[0].Width == 10 {
			sawImage = true
		}
		if len(q.Messages) == 2 && q.State == "revoked" {
			sawTwo = true
		}
		if len(q.Messages) == 1 && q.Messages[0] == q.Text {
			sawDup = true
		}
		if q.Ref != fmt.Sprintf("#%d", q.ID) || q.Workflow != "wf-main" {
			t.Fatalf("追加记录的编号 / 工作流不对：%+v", q)
		}
	}
	if kinds["append"] == 0 || kinds["answer"] == 0 || kinds["branch"] == 0 || !sawImage || !sawTwo || sawDup {
		t.Fatalf("追加记录的种类 / 图片 / user_messages 处理不对：kinds=%v image=%v two=%v dup=%v", kinds, sawImage, sawTwo, sawDup)
	}
	// 任务：按（板，序号）排序，时间线与会话编号齐全。
	tl := lines(u.files["tasks.jsonl"])
	if len(tl) != 3 {
		t.Fatalf("任务行数不对：%d", len(tl))
	}
	var t1 TaskRecord
	_ = json.Unmarshal([]byte(tl[0]), &t1)
	if t1.Board != "p7" || t1.Seq != 1 || t1.Ref != "#1" || len(t1.Updates) != 1 || len(t1.Sessions) != 2 || t1.Assignee != "wf-branch" || t1.Module != "核心" || len(t1.Labels) != 2 {
		t.Fatalf("任务记录不对：%+v", t1)
	}
	if !strings.Contains(tl[2], `"board":"w:wf:odd/ID 1"`) {
		t.Fatalf("独立板上的任务应排在最后并带板键：%s", tl[2])
	}
	// 规划树按（板，路径）排序。
	ml := lines(u.files["task-modules.jsonl"])
	if len(ml) != 2 || !strings.Contains(ml[0], `"path":"核心"`) || !strings.Contains(ml[1], `"path":"核心/导出"`) {
		t.Fatalf("规划树顺序不对：%v", ml)
	}
}

func TestExport_MarkdownIsSafeAndSelfContained(t *testing.T) {
	f := buildFake(25, 5)
	data, _ := export(t, f, baseOpts())
	u := unzip(t, data)

	md := string(u.files["groups/grp-aaaa1111.md"])
	if strings.Contains(md, "\n### 看起来像标题") {
		t.Fatal("消息正文里的标题必须被引用块包住，不能冒充文档自己的标题")
	}
	if !strings.Contains(md, "> ### 看起来像标题") || !strings.Contains(md, "> ```") {
		t.Fatalf("正文应整体放进引用块：\n%s", md[:400])
	}
	if got := strings.Count(md, "\n### m:") + strings.Count(md[:6], "### m:"); got != 25 {
		t.Fatalf("每条消息应恰好一个 ### m:<id> 块，实际 %d", got)
	}
	if !strings.Contains(md, "### m:1003 · seq 3 · 2026-10-26T03:03:00Z · 主会话") || !strings.Contains(md, "↩ 回复 m:1002") {
		t.Fatalf("消息块表头不对：\n%s", md[:600])
	}
	if !strings.Contains(md, "> （系统事件）member_joined") {
		t.Fatal("系统行应有「系统事件」标记")
	}
	tasks := string(u.files["tasks.md"])
	for _, want := range []string{"## 任务板 p7", "### #1 批次任务", "- 状态：doing · 阶段：dev · 类型：feature", "- 模块：核心", "- 指派给：wf-branch（派发者 wf-main） · 接取状态：accepted", "> 多行\n> 描述", "时间线：", "[agent wf-main] todo → doing 开工", "## 任务板 w:wf:odd/ID 1"} {
		if !strings.Contains(tasks, want) {
			t.Errorf("tasks.md 缺少 %q", want)
		}
	}
	conf := string(u.files["confirms.md"])
	for _, want := range []string{"## Q1 · 已答的方案", "- [x] `a` 选项 a（推荐） —— 说明 a", "- [ ] `b` 选项 b", "- [x] `c` 选项 c", "答复：选 a、c；自定义答复：自定义答复；备注：备注；签字：human", "转交给用户（agent:wf-main）：我定不了"} {
		if !strings.Contains(conf, want) {
			t.Errorf("confirms.md 缺少 %q", want)
		}
	}
	sess := string(u.files["sessions/wf-main.md"])
	for _, want := range []string{"交付锚点：abc1234 feat: x", "汇报（会话 s-1）：", "> 汇报 1\n> - 要点", "用户答复（", "图片（仅元数据，本体不在包内）：a.png 3x4 png #0123456789ab"} {
		if !strings.Contains(sess, want) {
			t.Errorf("sessions/wf-main.md 缺少 %q", want)
		}
	}
	if !strings.Contains(string(u.files["README.md"]), "演示项目") {
		t.Fatal("README 应写明项目名")
	}
}

func TestVerify_DetectsTamperingMissingAndExtraFiles(t *testing.T) {
	f := buildFake(25, 30)
	data, _ := export(t, f, baseOpts())
	u := unzip(t, data)

	rebuild := func(mutate func(files map[string][]byte, order *[]string)) []byte {
		files := map[string][]byte{}
		for k, v := range u.files {
			files[k] = append([]byte(nil), v...)
		}
		order := append([]string(nil), u.names...)
		mutate(files, &order)
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for _, name := range order {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write(files[name])
		}
		_ = zw.Close()
		return buf.Bytes()
	}
	probsOf := func(b []byte) string {
		_, probs := Verify(bytes.NewReader(b), int64(len(b)))
		var out []string
		for _, p := range probs {
			out = append(out, p.String())
		}
		return strings.Join(out, "\n")
	}

	if got := probsOf(rebuild(func(map[string][]byte, *[]string) {})); got != "" {
		t.Fatalf("原样重打包的包应当通过核对，实际：%s", got)
	}
	if got := probsOf(rebuild(func(files map[string][]byte, _ *[]string) {
		files["tasks.jsonl"] = append(files["tasks.jsonl"], ' ')
	})); !strings.Contains(got, "tasks.jsonl：SHA-256 对不上") || !strings.Contains(got, "字节数对不上") {
		t.Fatalf("改动文件应被发现：%s", got)
	}
	if got := probsOf(rebuild(func(files map[string][]byte, order *[]string) {
		delete(files, "inbox-user.jsonl")
		var o []string
		for _, n := range *order {
			if n != "inbox-user.jsonl" {
				o = append(o, n)
			}
		}
		*order = o
	})); !strings.Contains(got, "inbox-user.jsonl：清单列出了，但压缩包里没有") {
		t.Fatalf("缺文件应被发现：%s", got)
	}
	if got := probsOf(rebuild(func(files map[string][]byte, order *[]string) {
		files["extra.txt"] = []byte("x")
		*order = append(*order, "extra.txt")
	})); !strings.Contains(got, "extra.txt：压缩包里有，但清单没列出") {
		t.Fatalf("多出的文件应被发现：%s", got)
	}
	if got := probsOf(rebuild(func(files map[string][]byte, _ *[]string) {
		// 删一行记录再把校验和一并「修好」是改不动清单里的 records 的：行数核对要能抓到。
		files["confirms.jsonl"] = []byte(strings.Join(lines(files["confirms.jsonl"])[1:], "\n") + "\n")
	})); !strings.Contains(got, "confirms.jsonl") {
		t.Fatalf("少记录应被发现：%s", got)
	}
	if got := probsOf([]byte("not a zip")); !strings.Contains(got, "不是有效的 zip") {
		t.Fatalf("非 zip 应被拒绝：%s", got)
	}
	if got := probsOf(rebuild(func(files map[string][]byte, order *[]string) {
		delete(files, ManifestName)
		var o []string
		for _, n := range *order {
			if n != ManifestName {
				o = append(o, n)
			}
		}
		*order = o
	})); !strings.Contains(got, "缺少清单") {
		t.Fatalf("缺清单应被发现：%s", got)
	}
}

func TestManifestFilesChecksumsMatchBytes(t *testing.T) {
	f := buildFake(25, 30)
	data, m := export(t, f, baseOpts())
	u := unzip(t, data)
	if len(m.Files) != len(u.names)-1 {
		t.Fatalf("清单应列出除自己以外的全部文件：%d vs %d", len(m.Files), len(u.names)-1)
	}
	for _, fe := range m.Files {
		sum := sha256.Sum256(u.files[fe.Path])
		if hex.EncodeToString(sum[:]) != fe.SHA256 || int64(len(u.files[fe.Path])) != fe.Bytes {
			t.Errorf("%s 的校验信息对不上", fe.Path)
		}
		if strings.HasSuffix(fe.Path, ".jsonl") != (fe.Kind == KindData) {
			t.Errorf("%s 的 kind 不对：%s", fe.Path, fe.Kind)
		}
	}
	// 清单按写入顺序列出，且是合法 JSON、末尾有换行。
	raw := u.files[ManifestName]
	if !json.Valid(raw) || raw[len(raw)-1] != '\n' {
		t.Fatal("manifest.json 应是合法 JSON 并以换行结尾")
	}
}

func TestEmptyProjectStillProducesValidPack(t *testing.T) {
	f := &fakeSource{proj: ProjectInfo{ID: 1, Slug: "empty", Name: "空项目", CreatedAt: t0}, msgs: map[string][]model.ChatMessage{}, sessions: map[string][]SessionRow{}}
	data, m := export(t, f, Options{Now: t0})
	if _, probs := Verify(bytes.NewReader(data), int64(len(data))); len(probs) != 0 {
		t.Fatalf("空项目的包也应通过核对：%v", probs)
	}
	if m.Counts != (Counts{}) {
		t.Fatalf("空项目 counts 应全零：%+v", m.Counts)
	}
	u := unzip(t, data)
	for _, name := range []string{"workflows.jsonl", "groups.jsonl", "tasks.jsonl", "confirms.jsonl", "inbox-user.jsonl"} {
		if len(u.files[name]) != 0 {
			t.Errorf("%s 应是空文件", name)
		}
	}
	// 清单里这几个字段必须是 [] / {} 而不是 null，方便脚本直接遍历。
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(u.files[ManifestName], &raw)
	for _, key := range []string{"files", "excluded"} {
		if string(raw[key]) == "null" {
			t.Errorf("manifest.%s 不应为 null", key)
		}
	}
	var proj struct {
		Dirs json.RawMessage `json:"dirs"`
	}
	_ = json.Unmarshal(raw["project"], &proj)
	if string(proj.Dirs) != "[]" {
		t.Errorf("project.dirs 应为 []，实际 %s", proj.Dirs)
	}
}

func TestNamerAvoidsCollisionsDeterministically(t *testing.T) {
	n := newNamer()
	a := n.stem("grp:abc")
	b := n.stem("grp-abc")
	c := n.stem("GRP:ABC")
	if a != "grp-abc" || b == a || c == a || c == b {
		t.Fatalf("名字应互不相同：%q %q %q", a, b, c)
	}
	if a2 := n.stem("grp:abc"); a2 != a {
		t.Fatalf("同一个编号取名要稳定：%q vs %q", a2, a)
	}
	n2 := newNamer()
	if n2.stem("grp:abc") != a || n2.stem("grp-abc") != b || n2.stem("GRP:ABC") != c {
		t.Fatal("同样的取名顺序应得到同样的名字")
	}
	if got := newNamer().stem("../../etc/passwd"); strings.Contains(got, "/") || strings.HasPrefix(got, ".") {
		t.Fatalf("路径穿越字符必须被净化：%q", got)
	}
	if got := newNamer().stem(""); got != "item" {
		t.Fatalf("空编号应有兜底名：%q", got)
	}
	long := strings.Repeat("a", 200)
	if got := newNamer().stem(long); len(got) != 80 {
		t.Fatalf("过长的名字应被截到 80：%d", len(got))
	}
}

func TestCleanZipName(t *testing.T) {
	for _, ok := range []string{"a.md", "docs/x/y.md", "groups/grp-1.jsonl"} {
		if _, err := cleanZipName(ok); err != nil {
			t.Errorf("%q 应合法：%v", ok, err)
		}
	}
	for _, bad := range []string{"", "/abs", "../x", "a/../b", "a//b", "a\\b", "dir/", ".", "..", "a\x00b", "./a"} {
		if _, err := cleanZipName(bad); err == nil {
			t.Errorf("%q 应被拒绝", bad)
		}
	}
	// 文档路径带 .. 时导出整体失败，而不是写出逃出解压目录的条目。
	f := buildFake(1, 1)
	o := baseOpts()
	o.Docs = func(context.Context) ([]DocFile, error) {
		return []DocFile{{Path: "../evil.md", Content: []byte("x")}}, nil
	}
	if _, err := Export(context.Background(), f, o, io.Discard); err == nil {
		t.Fatal("非法的文档路径必须让导出失败")
	}
	o.Docs = func(context.Context) ([]DocFile, error) {
		return []DocFile{{Path: "a.md", Content: []byte("1")}, {Path: "A.md", Content: []byte("2")}}, nil
	}
	// 只差大小写的两个路径：打包器本身仍然不允许重名（下面直接验证它），但文档这一步会先改名，不让整个导出失败。
	m, err := Export(context.Background(), f, o, io.Discard)
	if err != nil || len(m.DocRenames) != 1 || m.Counts.Docs != 2 {
		t.Fatalf("只差大小写的文档路径应被改名而不是让导出失败：%v %+v", err, m)
	}
	var buf bytes.Buffer
	pk := newPacker(&buf)
	if err := pk.addRaw("docs/a.md", KindDoc, []byte("1")); err != nil {
		t.Fatal(err)
	}
	if err := pk.addRaw("docs/A.md", KindDoc, []byte("2")); err == nil {
		t.Fatal("打包器必须拒绝只差大小写的重名（解压到大小写不敏感的文件系统会互相覆盖）")
	}
}

func TestQuoteAndOneLine(t *testing.T) {
	if got := quote("a\n\nb\r\nc\n"); got != "> a\n>\n> b\n> c" {
		t.Fatalf("quote 结果不对：%q", got)
	}
	if got := quote(""); got != ">" {
		t.Fatalf("空文本也要有引用符：%q", got)
	}
	if got := oneLine("  a \n b\t c "); got != "a b c" {
		t.Fatalf("oneLine 结果不对：%q", got)
	}
}

// 路径只差大小写的文档在不分大小写的文件系统上会互相覆盖，打包器也不允许重名：
// 导出不能因此在中途失败，后到的改名并记进清单，两个文件的内容都在。
func TestExport_DocCaseCollisionsAreRenamedNotFatal(t *testing.T) {
	opts := baseOpts()
	opts.Docs = func(context.Context) ([]DocFile, error) {
		return []DocFile{
			{Path: "design/x.md", Content: []byte("小写")},
			{Path: "Design/x.md", Content: []byte("大写目录")},
			{Path: "design/X.md", Content: []byte("大写文件名")},
			{Path: "INDEX.md", Content: []byte("# 目录\n"), Generated: true},
		}, nil
	}
	data, m := export(t, buildFake(3, 3), opts)
	if _, probs := Verify(bytes.NewReader(data), int64(len(data))); len(probs) != 0 {
		t.Fatalf("改名后的包应通过核对：%v", probs)
	}
	if m.Counts.Docs != 3 {
		t.Fatalf("三篇文档（不含生成的目录）都应在：%+v", m.Counts)
	}
	if len(m.DocRenames) != 2 {
		t.Fatalf("字节序里先到的保留原名，另两篇改名并记进清单：%+v", m.DocRenames)
	}
	u := unzip(t, data)
	seen := map[string]string{}
	var contents []string
	for _, n := range u.names {
		if !strings.HasPrefix(n, "docs/") {
			continue
		}
		if prev, dup := seen[strings.ToLower(n)]; dup {
			t.Fatalf("docs/ 下仍有只差大小写的重名：%q 与 %q", prev, n)
		}
		seen[strings.ToLower(n)] = n
		contents = append(contents, string(u.files[n]))
	}
	for _, want := range []string{"小写", "大写目录", "大写文件名"} {
		found := false
		for _, c := range contents {
			if c == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("文档内容 %q 丢了：%v", want, contents)
		}
	}
	for _, r := range m.DocRenames {
		if r.From == r.To || !strings.EqualFold(strings.TrimSuffix(r.From, ".md"), strings.TrimSuffix(r.To, ".md")[:len(strings.TrimSuffix(r.From, ".md"))]) {
			t.Fatalf("改名记录不对：%+v", r)
		}
		if _, ok := u.files["docs/"+r.To]; !ok {
			t.Fatalf("清单里的新路径在包里找不到：%+v", r)
		}
	}
	// 同样的输入 → 同样的改名结果
	again, m2 := export(t, buildFake(3, 3), opts)
	if !bytes.Equal(data, again) || len(m2.DocRenames) != 2 || m2.DocRenames[0] != m.DocRenames[0] {
		t.Fatal("同一份数据导出两次，改名结果应一致")
	}
}

func TestSafeStem(t *testing.T) {
	cases := map[string]string{
		"wf-main":     "wf-main", // 已经安全：原样
		"wf_1.2":      "wf_1.2",
		"wf:odd/ID 1": "", // 不安全：带哈希后缀，下面单独核对
		"":            "",
		".hidden":     "",
	}
	for in, want := range cases {
		got := SafeStem(in)
		if want != "" && got != want {
			t.Errorf("SafeStem(%q) = %q，应原样返回", in, got)
		}
		if want == "" {
			if got == in || !strings.Contains(got, "-") || strings.ContainsAny(got, "/: \\") || strings.HasPrefix(got, ".") {
				t.Errorf("SafeStem(%q) = %q，应是安全且带哈希后缀的一段", in, got)
			}
		}
		if got != SafeStem(in) {
			t.Errorf("SafeStem(%q) 应是纯函数", in)
		}
	}
	// 清洗后长得一样的两个不同输入，结果也必须不同
	if SafeStem("a/b") == SafeStem("a b") || SafeStem("a/b") == SafeStem("a-b") {
		t.Error("不同的输入不能得到同一个结果")
	}
	if got := SafeStem(strings.Repeat("x", 200)); len(got) > 80+1+8 {
		t.Errorf("过长的标识要截断：%d", len(got))
	}
}
