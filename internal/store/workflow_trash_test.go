package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 会话回收站（#292）：整条会话搬进回收站再原样恢复、各种「现在不能删」的拦截、保留期满的清理，以及快照被篡改 / 冲突时的安全性。

const trashCustomName = "我的归档会话"

// seedTrashWorkflow 造一条「已归档、带齐各种附属数据」的会话：
// 3 轮（第 1 轮带 2 张截图；第 2 轮把带 default 标签的列设成零值，用来证明恢复是「原样」的）、2 条追加指令（1 张截图）、
// 阶段状态、检查点、备忘、草稿与草稿图片、自定义会话名。
func seedTrashWorkflow(t *testing.T, st *Store, wf string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().Add(-48 * time.Hour).Round(time.Second)
	ids := make([]string, 0, 3)
	for i, title := range []string{"第一轮汇报", "第二轮汇报", "第三轮汇报"} {
		sess, err := st.CreateFeedbackSession(ctx, CreateSessionInput{
			WorkflowID: wf, ProjectDirectory: "/work/proj", Title: title, Summary: "正文：" + title,
			CredentialHostName: "host-a", GitCommit: "abc123" + string(rune('a'+i)), GitSubject: "feat: " + title,
		})
		if err != nil {
			t.Fatalf("创建第 %d 轮失败: %v", i+1, err)
		}
		ids = append(ids, sess.ID)
		// 工作流里还有等待中的一轮时，再汇报会复用它而不是新增一行：先把这一轮结束，下一轮才是新的一行。
		if err := st.db.Model(&model.FeedbackSession{}).Where("id = ?", sess.ID).Update("status", "completed").Error; err != nil {
			t.Fatal(err)
		}
		// 保证 created_at 严格递增（同一毫秒内创建的几轮顺序会不稳定）
		time.Sleep(2 * time.Millisecond)
	}
	db := st.db.WithContext(ctx)
	if err := db.Model(&model.FeedbackSession{}).Where("id = ?", ids[0]).Updates(map[string]any{
		"images": model.SessionImages{
			{Name: "a.png", Format: "png", Data: "QUFB", Hash: "h-a", Width: 2, Height: 3},
			{Name: "b.png", Format: "png", Data: "QkJC", Hash: "h-b", Width: 4, Height: 5},
		},
		"user_messages": model.StringArray{"追加甲", "追加乙"},
		"response_text": "用户的回复",
	}).Error; err != nil {
		t.Fatal(err)
	}
	// 零值：带 default 标签的列（GORM 的 Create 会把它们悄悄换成默认值）
	if err := db.Model(&model.FeedbackSession{}).Where("id = ?", ids[1]).Updates(map[string]any{
		"wait_countdown_seconds": 0, "timeout_seconds": 0, "prompt_wait_minutes": 0, "max_no_feedback_checks": 0, "wait_countdown_minutes": 0,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.FeedbackSession{}).Where("workflow_id = ?", wf).Update("status", "archived").Error; err != nil {
		t.Fatal(err)
	}

	if _, err := st.QueueWorkflowFeedback(ctx, QueueFeedbackInput{WorkflowID: wf, ResponseText: "追加一", Images: []model.SessionImage{{Name: "q.png", Format: "png", Data: "UQ==", Hash: "h-q"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.QueueWorkflowFeedback(ctx, QueueFeedbackInput{WorkflowID: wf, ResponseText: "追加二"}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&model.WorkflowPhaseState{WorkflowID: wf, CurrentPhaseID: "dev", HumanPreferredPhaseID: "plan", PhasesJSON: `[{"id":"dev"}]`, UpdatedAt: now},
		&model.WorkflowCheckpoint{WorkflowID: wf, Revision: 3, Status: "submitted", ContentJSON: `{"goal":"x"}`, CreatedAt: now, UpdatedAt: now},
		&model.WorkflowNote{WorkflowID: wf, NoteKey: "k", Content: "备忘", CreatedAt: now, UpdatedAt: now},
		&model.WorkflowDraft{WorkflowID: wf, ActiveIndex: 1, DraftsJSON: `["草稿"]`, UpdatedAt: now},
		&model.DraftImage{WorkflowID: wf, Key: "k1", Name: "d.png", Format: "png", Data: "REQ=", Size: 4, UpdatedAt: now},
		&model.SystemSetting{Key: "wf_custom_title:" + wf, Value: trashCustomName, UpdatedAt: now},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("写入附属数据失败: %v", err)
		}
	}
}

// trashState 是一条会话在各张表里的全部数据。
type trashState struct {
	Sessions    []model.FeedbackSession
	Queued      []model.QueuedFeedback
	Phase       []model.WorkflowPhaseState
	Checkpoints []model.WorkflowCheckpoint
	Notes       []model.WorkflowNote
	Drafts      []model.WorkflowDraft
	DraftImages []model.DraftImage
	Titles      []model.SystemSetting
}

func readTrashState(t *testing.T, st *Store, wf string) trashState {
	t.Helper()
	db := st.db.WithContext(context.Background())
	var s trashState
	for _, q := range []struct {
		dest any
		sql  string
		args []any
	}{
		{&s.Sessions, "workflow_id = ?", []any{wf}},
		{&s.Queued, "workflow_id = ?", []any{wf}},
		{&s.Phase, "workflow_id = ?", []any{wf}},
		{&s.Checkpoints, "workflow_id = ?", []any{wf}},
		{&s.Notes, "workflow_id = ?", []any{wf}},
		{&s.Drafts, "workflow_id = ?", []any{wf}},
		{&s.DraftImages, "workflow_id = ?", []any{wf}},
		{&s.Titles, "key = ?", []any{"wf_custom_title:" + wf}},
	} {
		tx := db.Where(q.sql, q.args...)
		switch q.dest.(type) {
		case *[]model.FeedbackSession:
			tx = tx.Order("id")
		case *[]model.QueuedFeedback, *[]model.WorkflowCheckpoint, *[]model.WorkflowNote:
			tx = tx.Order("created_at, id")
		}
		if err := tx.Find(q.dest).Error; err != nil {
			t.Fatalf("读取状态失败: %v", err)
		}
	}
	return s
}

func (s trashState) count() int {
	return len(s.Sessions) + len(s.Queued) + len(s.Phase) + len(s.Checkpoints) + len(s.Notes) + len(s.Drafts) + len(s.DraftImages) + len(s.Titles)
}

// canon 把状态规整成可比较的 JSON：追加指令、检查点、备忘的自增编号恢复时会重新分配，比较前清零。
func (s trashState) canon(t *testing.T) string {
	t.Helper()
	c := s
	c.Queued = append([]model.QueuedFeedback(nil), s.Queued...)
	for i := range c.Queued {
		c.Queued[i].ID = 0
	}
	c.Checkpoints = append([]model.WorkflowCheckpoint(nil), s.Checkpoints...)
	for i := range c.Checkpoints {
		c.Checkpoints[i].ID = 0
	}
	c.Notes = append([]model.WorkflowNote(nil), s.Notes...)
	for i := range c.Notes {
		c.Notes[i].ID = 0
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWorkflowTrashRoundTripIsExact(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	const wf, other = "wf-trash", "wf-bystander"
	seedTrashWorkflow(t, st, wf)
	seedTrashWorkflow(t, st, other)
	before := readTrashState(t, st, wf)
	bystander := readTrashState(t, st, other).canon(t)
	if len(before.Sessions) != 3 || len(before.Queued) != 2 || before.count() != 3+2+1+1+1+1+1+1 {
		t.Fatalf("前置：造数据不对: %+v", before.count())
	}

	prev, err := st.PreviewWorkflowTrash(ctx, wf)
	if err != nil {
		t.Fatal(err)
	}
	if prev.ConfirmName != trashCustomName || prev.Rounds != 3 || prev.Queued != 2 || prev.Images != 3 || len(prev.Blockers) != 0 || prev.Bytes <= 0 || prev.RetentionDays != DefaultTrashRetentionDays {
		t.Fatalf("预览不对: %+v", prev)
	}

	// 名字不对：不删任何东西
	for _, bad := range []string{"", "wf-trash", "别的名字", "我的归档会话X"} {
		_, err := st.TrashWorkflow(ctx, TrashInput{WorkflowID: wf, ConfirmName: bad})
		wantKind(t, err, ErrInvalidInput, "名字不对："+bad)
	}
	if got := readTrashState(t, st, wf); got.canon(t) != before.canon(t) {
		t.Fatalf("名字不对时不应改动任何数据")
	}

	now := time.Now().Round(time.Second)
	entry, err := st.TrashWorkflow(ctx, TrashInput{WorkflowID: wf, ConfirmName: "  " + trashCustomName + " ", Now: now})
	if err != nil {
		t.Fatalf("移进回收站失败: %v", err)
	}
	if entry.Rounds != 3 || entry.Queued != 2 || entry.Images != 3 || entry.Title != trashCustomName || entry.SizeBytes <= 0 || len(entry.Payload) != 0 ||
		entry.ProjectDirectory != "/work/proj" || entry.HostName != "host-a" || !entry.ExpiresAt.Equal(now.Add(30*24*time.Hour)) {
		t.Fatalf("回收站条目不对: %+v", entry)
	}
	if left := readTrashState(t, st, wf); left.count() != 0 {
		t.Fatalf("移进回收站后原表里应一行不剩，还剩 %d 行: %+v", left.count(), left)
	}
	if got := readTrashState(t, st, other).canon(t); got != bystander {
		t.Fatalf("别的会话被动了")
	}
	list, err := st.ListWorkflowTrash(ctx)
	if err != nil || len(list) != 1 || list[0].ID != entry.ID || len(list[0].Payload) != 0 || list[0].Rounds != 3 {
		t.Fatalf("列表不对: %+v %v", list, err)
	}

	res, err := st.RestoreWorkflowTrash(ctx, entry.ID)
	if err != nil {
		t.Fatalf("恢复失败: %v", err)
	}
	if res.WorkflowID != wf || res.Rounds != 3 || res.Queued != 2 || res.Merged || res.Title != trashCustomName {
		t.Fatalf("恢复结果不对: %+v", res)
	}
	after := readTrashState(t, st, wf)
	if after.canon(t) != before.canon(t) {
		a, _ := json.Marshal(before)
		b, _ := json.Marshal(after)
		t.Fatalf("恢复后与删除前不一致\n前: %s\n后: %s", clip(string(a)), clip(string(b)))
	}
	// 零值要原样回来（不是被换成 default 标签里的值）
	zero := after.Sessions[0]
	for _, s := range after.Sessions {
		if s.WaitCountdownSeconds == 0 {
			zero = s
		}
	}
	if zero.WaitCountdownSeconds != 0 || zero.TimeoutSeconds != 0 || zero.PromptWaitMinutes != 0 || zero.MaxNoFeedbackChecks != 0 {
		t.Fatalf("零值没有原样恢复: %+v", zero)
	}
	for _, s := range after.Sessions {
		if s.Status != "archived" {
			t.Fatalf("恢复后应仍是归档状态: %s", s.Status)
		}
	}
	if list, _ := st.ListWorkflowTrash(ctx); len(list) != 0 {
		t.Fatalf("恢复后回收站应清空: %+v", list)
	}
	_, err = st.RestoreWorkflowTrash(ctx, entry.ID)
	wantKind(t, err, ErrNotFound, "重复恢复")
	if got := readTrashState(t, st, other).canon(t); got != bystander {
		t.Fatalf("恢复时别的会话被动了")
	}
}

func clip(s string) string {
	if len(s) > 1500 {
		return s[:1500] + "…"
	}
	return s
}

func TestWorkflowTrashBlockers(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	cases := []struct {
		name    string
		prep    func(t *testing.T, st *Store, wf string)
		blocked string // 非空：应被拦下，且原因里含这段文字；空：应能删
	}{
		{"没有拦截", func(t *testing.T, st *Store, wf string) {}, ""},
		{"还有未归档的轮次", func(t *testing.T, st *Store, wf string) {
			if _, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: wf, ProjectDirectory: "/work/proj", Title: "新一轮", Summary: "还没归档"}); err != nil {
				t.Fatal(err)
			}
		}, "还有 1 轮没有归档"},
		{"仍在群聊里", func(t *testing.T, st *Store, wf string) {
			trashInsert(t, st, &model.Conversation{ID: "grp:1", Kind: "group", Title: "联调群", CreatedAt: now, UpdatedAt: now})
			trashInsert(t, st, &model.ConversationMember{ConversationID: "grp:1", MemberKind: model.MemberKindWorkflow, MemberRef: wf, JoinedAt: now})
		}, "「联调群」"},
		{"已离开群聊", func(t *testing.T, st *Store, wf string) {
			trashInsert(t, st, &model.Conversation{ID: "grp:2", Kind: "group", Title: "旧群", CreatedAt: now, UpdatedAt: now})
			left := now.Add(-time.Hour)
			trashInsert(t, st, &model.ConversationMember{ConversationID: "grp:2", MemberKind: model.MemberKindWorkflow, MemberRef: wf, JoinedAt: now.Add(-2 * time.Hour), LeftAt: &left})
		}, ""},
		{"群聊已归档", func(t *testing.T, st *Store, wf string) {
			arch := now.Add(-time.Hour)
			trashInsert(t, st, &model.Conversation{ID: "grp:3", Kind: "group", Title: "归档群", CreatedAt: now, UpdatedAt: now, ArchivedAt: &arch})
			trashInsert(t, st, &model.ConversationMember{ConversationID: "grp:3", MemberKind: model.MemberKindWorkflow, MemberRef: wf, JoinedAt: now})
		}, ""},
		{"自己是进行中分支", func(t *testing.T, st *Store, wf string) {
			trashInsert(t, st, &model.WorkflowBranch{BranchWorkflowID: wf, ParentWorkflowID: "wf-parent", CreatedBy: "u", Status: model.BranchStatusActive, CreatedAt: now})
		}, "进行中的分支关系"},
		{"是进行中分支的主会话", func(t *testing.T, st *Store, wf string) {
			trashInsert(t, st, &model.WorkflowBranch{BranchWorkflowID: "wf-child", ParentWorkflowID: wf, CreatedBy: "u", Status: model.BranchStatusActive, CreatedAt: now})
		}, "进行中的分支关系"},
		{"分支已关闭", func(t *testing.T, st *Store, wf string) {
			closed := now
			trashInsert(t, st, &model.WorkflowBranch{BranchWorkflowID: wf, ParentWorkflowID: "wf-parent", CreatedBy: "u", Status: model.BranchStatusClosed, CreatedAt: now, ClosedAt: &closed})
		}, ""},
		{"有待答复的确认卡", func(t *testing.T, st *Store, wf string) {
			trashInsert(t, st, &model.ConfirmItem{WorkflowID: wf, Seq: 1, Kind: "ask", Title: "要不要？", OptionsJSON: "[]", Status: model.ConfirmStatusPending, CreatedBy: "agent", CreatedAt: now, UpdatedAt: now})
		}, "1 张待答复的确认卡"},
		{"确认卡已答复", func(t *testing.T, st *Store, wf string) {
			trashInsert(t, st, &model.ConfirmItem{WorkflowID: wf, Seq: 1, Kind: "ask", Title: "要不要？", OptionsJSON: "[]", Status: "answered", CreatedBy: "agent", CreatedAt: now, UpdatedAt: now})
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newConfirmStore(t)
			const wf = "wf-blocked"
			seedTrashWorkflow(t, st, wf)
			tc.prep(t, st, wf)
			before := readTrashState(t, st, wf)

			prev, err := st.PreviewWorkflowTrash(ctx, wf)
			if err != nil {
				t.Fatal(err)
			}
			_, terr := st.TrashWorkflow(ctx, TrashInput{WorkflowID: wf, ConfirmName: prev.ConfirmName})
			if tc.blocked == "" {
				if len(prev.Blockers) != 0 || terr != nil {
					t.Fatalf("不该被拦: %v %v", prev.Blockers, terr)
				}
				return
			}
			if len(prev.Blockers) == 0 || !strings.Contains(strings.Join(prev.Blockers, "；"), tc.blocked) {
				t.Fatalf("预览里应有拦截原因 %q: %v", tc.blocked, prev.Blockers)
			}
			wantKind(t, terr, ErrConflict, "应被拦下")
			if !strings.Contains(terr.Error(), tc.blocked) {
				t.Fatalf("错误信息里应带原因 %q: %v", tc.blocked, terr)
			}
			if got := readTrashState(t, st, wf); got.canon(t) != before.canon(t) {
				t.Fatalf("被拦下时不应改动任何数据")
			}
			if list, _ := st.ListWorkflowTrash(ctx); len(list) != 0 {
				t.Fatalf("被拦下时回收站应为空: %+v", list)
			}
		})
	}
}

func trashInsert(t *testing.T, st *Store, row any) {
	t.Helper()
	if err := st.db.Create(row).Error; err != nil {
		t.Fatalf("写入失败 %T: %v", row, err)
	}
}

func TestWorkflowTrashConfirmNameFallbacks(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	const wf = "wf-name"
	seedTrashWorkflow(t, st, wf)

	// 没有自定义名：取最近一轮非空标题
	if err := st.db.Where("key = ?", "wf_custom_title:"+wf).Delete(&model.SystemSetting{}).Error; err != nil {
		t.Fatal(err)
	}
	prev, err := st.PreviewWorkflowTrash(ctx, wf)
	if err != nil || prev.ConfirmName != "第三轮汇报" {
		t.Fatalf("应取最近一轮的标题: %+v %v", prev, err)
	}
	// 最近一轮标题为空：往前找
	if err := st.db.Model(&model.FeedbackSession{}).Where("title = ?", "第三轮汇报").Update("title", "").Error; err != nil {
		t.Fatal(err)
	}
	if prev, _ = st.PreviewWorkflowTrash(ctx, wf); prev.ConfirmName != "第二轮汇报" {
		t.Fatalf("应往前找非空标题: %q", prev.ConfirmName)
	}
	// 全部为空：用工作流编号
	if err := st.db.Model(&model.FeedbackSession{}).Where("workflow_id = ?", wf).Update("title", "  ").Error; err != nil {
		t.Fatal(err)
	}
	if prev, _ = st.PreviewWorkflowTrash(ctx, wf); prev.ConfirmName != wf {
		t.Fatalf("标题全空时应使用工作流编号: %q", prev.ConfirmName)
	}
	if _, err := st.TrashWorkflow(ctx, TrashInput{WorkflowID: wf, ConfirmName: wf}); err != nil {
		t.Fatalf("用编号确认应能删: %v", err)
	}
}

func TestWorkflowTrashNotFoundAndEmpty(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	_, err := st.PreviewWorkflowTrash(ctx, "nope")
	wantKind(t, err, ErrNotFound, "预览不存在的会话")
	_, err = st.TrashWorkflow(ctx, TrashInput{WorkflowID: "nope", ConfirmName: "nope"})
	wantKind(t, err, ErrNotFound, "删除不存在的会话")
	_, err = st.TrashWorkflow(ctx, TrashInput{WorkflowID: "  "})
	wantKind(t, err, ErrInvalidInput, "空编号")
	_, err = st.PreviewWorkflowTrash(ctx, "")
	wantKind(t, err, ErrInvalidInput, "空编号预览")
	_, err = st.RestoreWorkflowTrash(ctx, 12345)
	wantKind(t, err, ErrNotFound, "恢复不存在的条目")
}

func TestWorkflowTrashRestoreMergesIntoReusedWorkflow(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	const wf = "wf-reused"
	seedTrashWorkflow(t, st, wf)
	entry, err := st.TrashWorkflow(ctx, TrashInput{WorkflowID: wf, ConfirmName: trashCustomName})
	if err != nil {
		t.Fatal(err)
	}

	// 删除之后，智能体又用同一个编号开了新会话，并设了新的名字、阶段、草稿
	now := time.Now().Round(time.Second)
	if _, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: wf, ProjectDirectory: "/work/proj", Title: "新会话", Summary: "新的一轮"}); err != nil {
		t.Fatal(err)
	}
	trashInsert(t, st, &model.SystemSetting{Key: "wf_custom_title:" + wf, Value: "新名字", UpdatedAt: now})
	trashInsert(t, st, &model.WorkflowPhaseState{WorkflowID: wf, CurrentPhaseID: "plan", HumanPreferredPhaseID: "plan", PhasesJSON: "[]", UpdatedAt: now})
	trashInsert(t, st, &model.WorkflowDraft{WorkflowID: wf, ActiveIndex: 0, DraftsJSON: `["新草稿"]`, UpdatedAt: now})

	res, err := st.RestoreWorkflowTrash(ctx, entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Merged || res.Rounds != 3 {
		t.Fatalf("应按合并恢复: %+v", res)
	}
	got := readTrashState(t, st, wf)
	if len(got.Sessions) != 4 || len(got.Queued) != 2 {
		t.Fatalf("老轮次应并回去: sessions=%d queued=%d", len(got.Sessions), len(got.Queued))
	}
	if len(got.Phase) != 1 || got.Phase[0].CurrentPhaseID != "plan" || len(got.Drafts) != 1 || got.Drafts[0].DraftsJSON != `["新草稿"]` ||
		len(got.Titles) != 1 || got.Titles[0].Value != "新名字" {
		t.Fatalf("已有的阶段状态 / 草稿 / 会话名应保留，不被快照覆盖: %+v", got)
	}
	// 草稿图片、检查点、备忘没有冲突，照常回来
	if len(got.DraftImages) != 1 || len(got.Checkpoints) != 1 || len(got.Notes) != 1 {
		t.Fatalf("其余附属数据应回来: %+v", got)
	}
}

func TestWorkflowTrashPurgeExpired(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedTrashWorkflow(t, st, "wf-old")
	seedTrashWorkflow(t, st, "wf-new")
	now := time.Now().Round(time.Second)
	old, err := st.TrashWorkflow(ctx, TrashInput{WorkflowID: "wf-old", ConfirmName: trashCustomName, Now: now.Add(-31 * 24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := st.TrashWorkflow(ctx, TrashInput{WorkflowID: "wf-new", ConfirmName: trashCustomName, Now: now.Add(-29 * 24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	gone, err := st.PurgeExpiredWorkflowTrash(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(gone) != 1 || gone[0].ID != old.ID || gone[0].WorkflowID != "wf-old" || len(gone[0].Payload) != 0 {
		t.Fatalf("应只清理期满的一条: %+v", gone)
	}
	list, _ := st.ListWorkflowTrash(ctx)
	if len(list) != 1 || list[0].ID != fresh.ID {
		t.Fatalf("没期满的应保留: %+v", list)
	}
	_, err = st.RestoreWorkflowTrash(ctx, old.ID)
	wantKind(t, err, ErrNotFound, "期满清理后不能再恢复")
	if again, _ := st.PurgeExpiredWorkflowTrash(ctx, now); len(again) != 0 {
		t.Fatalf("没有更多期满的了: %+v", again)
	}
	// 期满清理不碰还在库里的东西，也没有把已清理会话的任何行留在原表
	if left := readTrashState(t, st, "wf-old"); left.count() != 0 {
		t.Fatalf("清理后原表里不该有这条会话: %d", left.count())
	}
}

func TestTrashRetentionDaysEnv(t *testing.T) {
	if got := TrashRetentionDays(); got != DefaultTrashRetentionDays {
		t.Fatalf("默认应是 %d 天: %d", DefaultTrashRetentionDays, got)
	}
	for _, c := range []struct {
		env  string
		want int
	}{{"7", 7}, {"365", 365}, {"1", 1}, {"0", 30}, {"366", 30}, {"-3", 30}, {"abc", 30}, {"", 30}, {" 14 ", 14}} {
		t.Setenv(TrashRetentionEnv, c.env)
		if got := TrashRetentionDays(); got != c.want {
			t.Fatalf("环境变量 %q 应得 %d，实际 %d", c.env, c.want, got)
		}
	}
	t.Setenv(TrashRetentionEnv, "7")
	st := newConfirmStore(t)
	seedTrashWorkflow(t, st, "wf-r")
	now := time.Now().Round(time.Second)
	entry, err := st.TrashWorkflow(context.Background(), TrashInput{WorkflowID: "wf-r", ConfirmName: trashCustomName, Now: now})
	if err != nil || !entry.ExpiresAt.Equal(now.Add(7*24*time.Hour)) {
		t.Fatalf("保留期应按环境变量 7 天: %+v %v", entry, err)
	}
}

// 快照里夹带别的工作流的行（损坏或被篡改）：整体拒绝，不写进任何会话，回收站条目仍在。
func TestWorkflowTrashRestoreRejectsForeignRows(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedTrashWorkflow(t, st, "wf-a")
	entry, err := st.TrashWorkflow(ctx, TrashInput{WorkflowID: "wf-a", ConfirmName: trashCustomName})
	if err != nil {
		t.Fatal(err)
	}

	w := newTrashWriter()
	_ = w.put(trashRecMeta, trashMeta{Version: trashFormatVersion, WorkflowID: "wf-a", Title: "x", TrashedAt: time.Now()})
	_ = w.put(trashRecSession, &model.FeedbackSession{ID: "ok-1", WorkflowID: "wf-a", Summary: "正常", Status: "archived", CreatedAt: time.Now(), UpdatedAt: time.Now()})
	_ = w.put(trashRecSession, &model.FeedbackSession{ID: "evil-1", WorkflowID: "wf-victim", Summary: "夹带", Status: "archived", CreatedAt: time.Now(), UpdatedAt: time.Now()})
	payload, err := w.finish()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.db.Model(&model.WorkflowTrash{}).Where("id = ?", entry.ID).Update("payload", payload).Error; err != nil {
		t.Fatal(err)
	}
	_, err = st.RestoreWorkflowTrash(ctx, entry.ID)
	wantKind(t, err, ErrInvalidInput, "夹带别的会话的行")
	var n int64
	st.db.Model(&model.FeedbackSession{}).Where("id IN ?", []string{"ok-1", "evil-1"}).Count(&n)
	if n != 0 {
		t.Fatalf("被拒绝的恢复不该写进任何行（事务回滚）: %d", n)
	}
	if list, _ := st.ListWorkflowTrash(ctx); len(list) != 1 {
		t.Fatalf("恢复失败时回收站条目应保留: %+v", list)
	}

	// 开头信息对不上：同样拒绝
	w = newTrashWriter()
	_ = w.put(trashRecMeta, trashMeta{Version: trashFormatVersion, WorkflowID: "wf-other", Title: "x", TrashedAt: time.Now()})
	payload, _ = w.finish()
	_ = st.db.Model(&model.WorkflowTrash{}).Where("id = ?", entry.ID).Update("payload", payload).Error
	_, err = st.RestoreWorkflowTrash(ctx, entry.ID)
	wantKind(t, err, ErrInvalidInput, "meta 对不上")

	// 损坏的压缩流
	_ = st.db.Model(&model.WorkflowTrash{}).Where("id = ?", entry.ID).Update("payload", []byte("not gzip")).Error
	_, err = st.RestoreWorkflowTrash(ctx, entry.ID)
	wantKind(t, err, ErrInvalidInput, "损坏的快照")
}

// 轮次编号冲突（库里已有同编号的行）：整体回滚，不留下恢复了一半的数据。
func TestWorkflowTrashRestoreConflictRollsBack(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	const wf = "wf-conflict"
	seedTrashWorkflow(t, st, wf)
	before := readTrashState(t, st, wf)
	entry, err := st.TrashWorkflow(ctx, TrashInput{WorkflowID: wf, ConfirmName: trashCustomName})
	if err != nil {
		t.Fatal(err)
	}
	// 在别的会话下占用一个同编号的轮次
	trashInsert(t, st, &model.FeedbackSession{ID: before.Sessions[2].ID, WorkflowID: "wf-squatter", Summary: "占位", Status: "completed", CreatedAt: time.Now(), UpdatedAt: time.Now()})
	_, err = st.RestoreWorkflowTrash(ctx, entry.ID)
	wantKind(t, err, ErrConflict, "同编号轮次")
	if got := readTrashState(t, st, wf); got.count() != 0 {
		t.Fatalf("冲突时应整体回滚，原表里不该出现这条会话的任何行: %d", got.count())
	}
	if list, _ := st.ListWorkflowTrash(ctx); len(list) != 1 {
		t.Fatalf("恢复失败时回收站条目应保留")
	}
}

// 快照太大时拒绝，并且什么都不删（上限在测试里临时调小）。
func TestWorkflowTrashTooLargeKeepsEverything(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	const wf = "wf-huge"
	seedTrashWorkflow(t, st, wf)
	before := readTrashState(t, st, wf)

	old := trashMaxPayloadBytes
	trashMaxPayloadBytes = 64
	t.Cleanup(func() { trashMaxPayloadBytes = old })

	_, err := st.TrashWorkflow(ctx, TrashInput{WorkflowID: wf, ConfirmName: trashCustomName})
	wantKind(t, err, ErrInvalidInput, "超过上限")
	if got := readTrashState(t, st, wf); got.canon(t) != before.canon(t) {
		t.Fatalf("太大被拒绝时不应改动任何数据")
	}
	if list, _ := st.ListWorkflowTrash(ctx); len(list) != 0 {
		t.Fatalf("太大被拒绝时回收站应为空: %+v", list)
	}
}
