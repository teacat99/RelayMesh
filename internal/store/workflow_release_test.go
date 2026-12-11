package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 工作流编号的懒释放（#322）：归档的会话不占编号；有人要用这个编号开新会话时，旧会话整体改名腾出编号。
// 数据夹具与「读出一条会话在各张表里的全部数据」复用回收站测试的 seedTrashWorkflow / readTrashState。

const releaseWF = "wf-release"

// neutral 抹掉状态里所有的编号与原编号记号，用来比较「改名前后数据是否原样」。
func (s trashState) neutral() trashState {
	c := s
	c.Sessions = append([]model.FeedbackSession(nil), s.Sessions...)
	for i := range c.Sessions {
		c.Sessions[i].WorkflowID, c.Sessions[i].OriginalWorkflowID = "", ""
	}
	c.Queued = append([]model.QueuedFeedback(nil), s.Queued...)
	for i := range c.Queued {
		c.Queued[i].WorkflowID = ""
	}
	c.Phase = append([]model.WorkflowPhaseState(nil), s.Phase...)
	for i := range c.Phase {
		c.Phase[i].WorkflowID = ""
	}
	c.Checkpoints = append([]model.WorkflowCheckpoint(nil), s.Checkpoints...)
	for i := range c.Checkpoints {
		c.Checkpoints[i].WorkflowID = ""
	}
	c.Notes = append([]model.WorkflowNote(nil), s.Notes...)
	for i := range c.Notes {
		c.Notes[i].WorkflowID = ""
	}
	c.Drafts = append([]model.WorkflowDraft(nil), s.Drafts...)
	for i := range c.Drafts {
		c.Drafts[i].WorkflowID = ""
	}
	c.DraftImages = append([]model.DraftImage(nil), s.DraftImages...)
	for i := range c.DraftImages {
		c.DraftImages[i].WorkflowID = ""
	}
	c.Titles = append([]model.SystemSetting(nil), s.Titles...)
	for i := range c.Titles {
		c.Titles[i].Key = ""
	}
	return c
}

// seedReleaseWorkflow 造一条已归档、带齐会话级数据的会话，再加上主机覆盖键与一张已答复的确认卡（工作区级，应当留在编号上）。
func seedReleaseWorkflow(t *testing.T, st *Store, wf string) {
	t.Helper()
	seedTrashWorkflow(t, st, wf)
	now := time.Now()
	trashInsert(t, st, &model.SystemSetting{Key: WorkflowHostOverridePrefix + wf, Value: "host-fixed", UpdatedAt: now})
	trashInsert(t, st, &model.ConfirmItem{WorkflowID: wf, Seq: 1, Kind: "ask", Title: "旧问题", OptionsJSON: "[]", Status: "answered", CreatedBy: "agent", CreatedAt: now, UpdatedAt: now})
}

func countWhere(t *testing.T, st *Store, table any, where string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := st.db.Model(table).Where(where, args...).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// releasedMovedTo 校验创建结果里带着「腾走了旧会话」的说明，并返回旧会话现在的编号。
func releasedMovedTo(t *testing.T, sess *model.FeedbackSession, wf string, rounds int) string {
	t.Helper()
	r := sess.Released
	if r == nil || r.WorkflowID != wf || !strings.HasPrefix(r.MovedTo, wf+archivedWorkflowMarker) || r.Rounds != rounds {
		t.Fatalf("创建结果里应带释放说明（原编号 %q、%d 轮）: %+v", wf, rounds, r)
	}
	return r.MovedTo
}

func TestReleaseOnReportMovesTheArchivedSessionAway(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedReleaseWorkflow(t, st, releaseWF)
	seedReleaseWorkflow(t, st, "wf-bystander")
	before := readTrashState(t, st, releaseWF)
	bystander := readTrashState(t, st, "wf-bystander").canon(t)
	if len(before.Sessions) != 3 || len(before.Queued) != 2 || before.count() != 3+2+1+1+1+1+1+1 {
		t.Fatalf("前置：造数据不对: %d", before.count())
	}

	sess, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: releaseWF, ProjectDirectory: "/other/proj", Title: "新会话", Summary: "新会话的第一轮"})
	if err != nil {
		t.Fatalf("归档会话占着的编号应能直接开新会话: %v", err)
	}
	moved := releasedMovedTo(t, sess, releaseWF, 3)
	if sess.WorkflowID != releaseWF || sess.Status != "pending" || sess.Title != "新会话" || sess.ProjectDirectory != "/other/proj" || sess.OriginalWorkflowID != "" {
		t.Fatalf("新会话不对（应是编号上全新的一条，不继承旧会话的名字 / 目录）: %+v", sess)
	}

	// 编号上会话级的东西一行不剩，只有新会话。
	after := readTrashState(t, st, releaseWF)
	if len(after.Sessions) != 1 || after.Sessions[0].ID != sess.ID || after.count() != 1 {
		t.Fatalf("释放后编号上应只有新会话这一行: %+v", after)
	}
	if n := countWhere(t, st, &model.SystemSetting{}, "key = ?", WorkflowHostOverridePrefix+releaseWF); n != 0 {
		t.Fatalf("主机覆盖应跟着旧会话走，编号上不该留着")
	}

	// 旧会话整体在新编号下，数据原样（只差编号与原编号记号），全部仍是已归档。
	got := readTrashState(t, st, moved)
	if got.neutral().canon(t) != before.neutral().canon(t) {
		t.Fatalf("搬走的数据应与原来一模一样（除编号外）")
	}
	for _, row := range got.Sessions {
		if row.OriginalWorkflowID != releaseWF || row.Status != "archived" {
			t.Fatalf("搬走的每一轮都应记着原编号且仍是已归档: %+v", row)
		}
	}
	if n := countWhere(t, st, &model.SystemSetting{}, "key = ?", WorkflowHostOverridePrefix+moved); n != 1 {
		t.Fatalf("主机覆盖应跟到新编号下")
	}
	if len(got.Titles) != 1 || got.Titles[0].Value != trashCustomName {
		t.Fatalf("用户改过的会话名应跟着旧会话: %+v", got.Titles)
	}

	// 工作区级的数据留在编号上；别的会话不受影响。
	if n := countWhere(t, st, &model.ConfirmItem{}, "workflow_id = ?", releaseWF); n != 1 {
		t.Fatalf("确认卡属于编号，应留在原编号上: %d", n)
	}
	if got := readTrashState(t, st, "wf-bystander").canon(t); got != bystander {
		t.Fatalf("别的会话被动了")
	}
}

func TestReleaseDoesNothingWhileARoundIsActive(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedReleaseWorkflow(t, st, releaseWF)
	var first model.FeedbackSession
	if err := st.db.Where("workflow_id = ?", releaseWF).Order("created_at").First(&first).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.db.Model(&model.FeedbackSession{}).Where("id = ?", first.ID).Update("status", "completed").Error; err != nil {
		t.Fatal(err)
	}
	before := readTrashState(t, st, releaseWF)

	// 智能体：照旧是接着这条会话汇报，什么都不搬。
	sess, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: releaseWF, Summary: "接着汇报"})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Released != nil {
		t.Fatalf("还有没归档的轮次时不该释放: %+v", sess.Released)
	}
	after := readTrashState(t, st, releaseWF)
	if len(after.Sessions) != len(before.Sessions)+1 || after.count() != before.count()+1 {
		t.Fatalf("应是在原会话上多一轮，别的不变: %d -> %d", before.count(), after.count())
	}
	if n := countWhere(t, st, &model.FeedbackSession{}, "workflow_id LIKE ?", "%"+archivedWorkflowMarker+"%"); n != 0 {
		t.Fatalf("不该有任何会话被改名: %d", n)
	}

	// 网页新建：编号被占着，冲突，提示是中文并写明办法。
	_, err = st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "撞编号", WorkflowID: releaseWF})
	wantKind(t, err, ErrConflict, "编号被没有归档的会话占着")
	if !strings.Contains(err.Error(), "已存在") || !strings.Contains(err.Error(), "归档") {
		t.Fatalf("冲突提示应是中文、说明原因与办法: %v", err)
	}
	if got := readTrashState(t, st, releaseWF); got.count() != after.count() {
		t.Fatalf("冲突时不应改动任何数据")
	}
}

// 三条创建路径（智能体汇报、异步通知、网页新建）共用一套释放规则：各自都能腾编号，被别的东西指着时都明确拒绝且什么都不动。
func TestReleaseBindingsAcrossCreators(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	creators := []struct {
		name   string
		create func(st *Store, wf string) (*model.FeedbackSession, error)
	}{
		{"智能体汇报", func(st *Store, wf string) (*model.FeedbackSession, error) {
			return st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: wf, ProjectDirectory: "/work/proj", Title: "新", Summary: "新会话"})
		}},
		{"异步通知", func(st *Store, wf string) (*model.FeedbackSession, error) {
			return st.CreateNoticeSession(ctx, CreateSessionInput{WorkflowID: wf, ProjectDirectory: "/work/proj", Title: "新", Summary: "新通知"})
		}},
		{"网页新建", func(st *Store, wf string) (*model.FeedbackSession, error) {
			res, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "新会话", WorkflowID: wf})
			if err != nil {
				return nil, err
			}
			return res.Session, nil
		}},
	}
	cases := []struct {
		name    string
		prep    func(t *testing.T, st *Store, wf string)
		blocked string // 非空：应被拦下且原因里含这段文字；空：应能腾
	}{
		{"没有拦截", func(t *testing.T, st *Store, wf string) {}, ""},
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
			trashInsert(t, st, &model.ConfirmItem{WorkflowID: wf, Seq: 2, Kind: "ask", Title: "要不要？", OptionsJSON: "[]", Status: model.ConfirmStatusPending, CreatedBy: "agent", CreatedAt: now, UpdatedAt: now})
		}, "1 张待答复的确认卡"},
	}
	for _, cr := range creators {
		for _, tc := range cases {
			t.Run(cr.name+"/"+tc.name, func(t *testing.T) {
				st := newConfirmStore(t)
				const wf = "wf-blocked"
				seedReleaseWorkflow(t, st, wf)
				tc.prep(t, st, wf)
				before := readTrashState(t, st, wf)

				sess, err := cr.create(st, wf)
				if tc.blocked == "" {
					if err != nil {
						t.Fatalf("不该被拦: %v", err)
					}
					moved := releasedMovedTo(t, sess, wf, 3)
					if got := readTrashState(t, st, moved); got.neutral().canon(t) != before.neutral().canon(t) {
						t.Fatalf("搬走的数据应原样")
					}
					if n := countWhere(t, st, &model.FeedbackSession{}, "workflow_id = ?", wf); n != 1 {
						t.Fatalf("编号上应只有新会话这一行: %d", n)
					}
					return
				}
				wantKind(t, err, ErrConflict, "应被拦下")
				for _, want := range []string{tc.blocked, "上有一条已归档的会话", "处理之后再试"} {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("错误信息里应带 %q: %v", want, err)
					}
				}
				if got := readTrashState(t, st, wf); got.canon(t) != before.canon(t) {
					t.Fatalf("被拦下时不应改动任何数据")
				}
				if n := countWhere(t, st, &model.FeedbackSession{}, "workflow_id LIKE ?", "%"+archivedWorkflowMarker+"%"); n != 0 {
					t.Fatalf("被拦下时不该有会话被改名: %d", n)
				}
			})
		}
	}
}

func TestReleaseWebWorkflowKeepsNewTitleAndOldTitleApart(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedReleaseWorkflow(t, st, releaseWF)

	res, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "全新的名字", WorkflowID: releaseWF, HostName: "host-new"})
	if err != nil {
		t.Fatalf("网页上用归档会话占着的编号新建应成功: %v", err)
	}
	moved := releasedMovedTo(t, res.Session, releaseWF, 3)

	var title model.SystemSetting
	if err := st.db.Where("key = ?", trashCustomTitleKey+releaseWF).Take(&title).Error; err != nil || title.Value != "全新的名字" {
		t.Fatalf("编号上应是新会话自己的名字: %+v %v", title, err)
	}
	var old model.SystemSetting
	if err := st.db.Where("key = ?", trashCustomTitleKey+moved).Take(&old).Error; err != nil || old.Value != trashCustomName {
		t.Fatalf("旧会话的名字不该被新会话盖掉: %+v %v", old, err)
	}
	var host model.SystemSetting
	if err := st.db.Where("key = ?", WorkflowHostOverridePrefix+releaseWF).Take(&host).Error; err != nil || host.Value != "host-new" {
		t.Fatalf("新会话固定的主机应是它自己的: %+v %v", host, err)
	}
	if res.Session.Kind != model.FeedbackKindNotice || res.Session.Status != "completed" {
		t.Fatalf("网页新建仍是一行占位通知: %+v", res.Session)
	}
}

func TestReleaseTargetIDsAreUniqueAndFit(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedReleaseWorkflow(t, st, releaseWF)
	now := time.Date(2026, 11, 5, 4, 30, 12, 0, time.Local)

	// 目标编号上已经有痕迹（哪怕只是一条备忘）：换下一个序号。
	trashInsert(t, st, &model.WorkflowNote{WorkflowID: archivedWorkflowID(releaseWF, now, 0), NoteKey: "stray", Content: "x", CreatedAt: now, UpdatedAt: now})
	var rel *model.WorkflowRelease
	if err := st.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		rel, err = releaseArchivedWorkflowTx(tx, releaseWF, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rel == nil || rel.MovedTo != releaseWF+".arch-20261105-043012-2" {
		t.Fatalf("目标编号被占用时应换成带序号的: %+v", rel)
	}

	// 长编号：截断原编号，后缀完整，整体不超过列宽；多字节字符不会被从中间切开。
	for _, base := range []string{strings.Repeat("a", 200), strings.Repeat("会话", 100), strings.Repeat("a", 127) + "会"} {
		for attempt := 0; attempt < 3; attempt++ {
			id := archivedWorkflowID(base, now, attempt)
			if len(id) > workflowIDMaxLen || !utf8.ValidString(id) || !strings.Contains(id, ".arch-20261105-043012") {
				t.Fatalf("新编号不对（%d 字节）: %q", len(id), id)
			}
		}
	}
	if got := archivedWorkflowID("wf-short", now, 0); got != "wf-short.arch-20261105-043012" {
		t.Fatalf("短编号不该被改动: %q", got)
	}
}

func TestReleaseRollsBackWithTheTransaction(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedReleaseWorkflow(t, st, releaseWF)
	before := readTrashState(t, st, releaseWF)

	boom := errors.New("创建新会话时出错")
	err := st.WithTx(ctx, func(tx *gorm.DB) error {
		rel, err := releaseArchivedWorkflowTx(tx, releaseWF, time.Now())
		if err != nil || rel == nil {
			t.Fatalf("事务里应能腾出编号: %v %v", rel, err)
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("事务应原样返回错误: %v", err)
	}
	if got := readTrashState(t, st, releaseWF); got.canon(t) != before.canon(t) {
		t.Fatalf("事务回滚后，旧会话应原样留在原编号上")
	}
	if n := countWhere(t, st, &model.FeedbackSession{}, "workflow_id LIKE ?", "%"+archivedWorkflowMarker+"%"); n != 0 {
		t.Fatalf("回滚后不该有被改名的会话: %d", n)
	}
}

func TestReleaseChainsAcrossRepeatedArchive(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedReleaseWorkflow(t, st, releaseWF)

	first, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: releaseWF, Summary: "第二条会话"})
	if err != nil {
		t.Fatal(err)
	}
	firstMoved := releasedMovedTo(t, first, releaseWF, 3)
	// 第二条会话也归档，再有人用这个编号：又搬走一次（同一秒内碰撞，自动换序号）。
	if err := st.db.Model(&model.FeedbackSession{}).Where("workflow_id = ?", releaseWF).Update("status", "archived").Error; err != nil {
		t.Fatal(err)
	}
	second, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: releaseWF, Summary: "第三条会话"})
	if err != nil {
		t.Fatal(err)
	}
	secondMoved := releasedMovedTo(t, second, releaseWF, 1)
	if secondMoved == firstMoved {
		t.Fatalf("两次腾出来的新编号不该相同: %q", secondMoved)
	}
	for _, id := range []string{firstMoved, secondMoved} {
		for _, row := range readTrashState(t, st, id).Sessions {
			if row.OriginalWorkflowID != releaseWF {
				t.Fatalf("每条被搬走的会话都应记着最初的原编号: %q %+v", id, row)
			}
		}
	}
	if n := countWhere(t, st, &model.FeedbackSession{}, "workflow_id = ?", releaseWF); n != 1 {
		t.Fatalf("编号上应只有最新的一条: %d", n)
	}

	// 已经被搬走的会话再被搬一次（它的新编号又被用了）：原编号记号保持最初的那个，不被覆盖成中间编号。
	moved, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: firstMoved, Summary: "有人用了带后缀的编号"})
	if err != nil {
		t.Fatal(err)
	}
	third := releasedMovedTo(t, moved, firstMoved, 3)
	for _, row := range readTrashState(t, st, third).Sessions {
		if row.OriginalWorkflowID != releaseWF {
			t.Fatalf("再次搬走时不该覆盖原编号记号: %+v", row)
		}
	}
}

func TestReleaseIsSafeUnderConcurrentCreates(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedReleaseWorkflow(t, st, releaseWF)

	const workers = 8
	var wg sync.WaitGroup
	results := make([]*model.FeedbackSession, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: releaseWF, Summary: "并发汇报"})
		}(i)
	}
	wg.Wait()
	releases := 0
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("并发汇报不该失败: %v", errs[i])
		}
		if results[i].Released != nil {
			releases++
		}
	}
	if releases != 1 {
		t.Fatalf("同一个编号应只被腾一次，实际 %d 次", releases)
	}
	if n := countWhere(t, st, &model.FeedbackSession{}, "workflow_id LIKE ?", releaseWF+archivedWorkflowMarker+"%"); n != 3 {
		t.Fatalf("旧会话的 3 轮应完整地在新编号下: %d", n)
	}
	if n := countWhere(t, st, &model.FeedbackSession{}, "workflow_id = ?", releaseWF); n != 1 {
		t.Fatalf("编号上应只有一条等待中的新会话（后来的汇报接着它）: %d", n)
	}
}

func TestUnarchiveMovesBackToTheOriginalIDWhenFree(t *testing.T) {
	for _, byWorkflow := range []bool{true, false} {
		name := "按会话编号"
		if byWorkflow {
			name = "按工作流编号"
		}
		t.Run(name, func(t *testing.T) {
			st := newConfirmStore(t)
			ctx := context.Background()
			seedReleaseWorkflow(t, st, releaseWF)
			before := readTrashState(t, st, releaseWF)
			fresh, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: releaseWF, Summary: "新会话"})
			if err != nil {
				t.Fatal(err)
			}
			moved := releasedMovedTo(t, fresh, releaseWF, 3)
			// 新会话被删掉了：原编号重新空闲。
			if err := st.db.Where("workflow_id = ?", releaseWF).Delete(&model.FeedbackSession{}).Error; err != nil {
				t.Fatal(err)
			}

			arg := moved
			if !byWorkflow {
				arg = before.Sessions[0].ID
			}
			res, err := st.UnarchiveFeedbackSessionDetailed(ctx, arg)
			if err != nil {
				t.Fatalf("取消归档失败: %v", err)
			}
			if res.WorkflowID != releaseWF || res.RenamedFrom != moved || !strings.Contains(res.Notice, releaseWF) || res.Session == nil || res.Session.WorkflowID != releaseWF {
				t.Fatalf("应改回原编号并说明: %+v", res)
			}
			after := readTrashState(t, st, releaseWF)
			if len(after.Sessions) != 3 || after.count() != before.count() {
				t.Fatalf("原编号下应恢复全部数据: %d vs %d", after.count(), before.count())
			}
			for _, row := range after.Sessions {
				if row.Status != "completed" || row.OriginalWorkflowID != "" {
					t.Fatalf("取消归档后应是已完成、不再带原编号记号: %+v", row)
				}
			}
			if got := readTrashState(t, st, moved); got.count() != 0 {
				t.Fatalf("带后缀的编号下不该留任何东西: %+v", got)
			}
			if n := countWhere(t, st, &model.SystemSetting{}, "key = ?", WorkflowHostOverridePrefix+releaseWF); n != 1 {
				t.Fatalf("主机覆盖也应改回来")
			}
			if len(after.Titles) != 1 || after.Titles[0].Value != trashCustomName {
				t.Fatalf("会话名应改回来: %+v", after.Titles)
			}
		})
	}
}

func TestUnarchiveKeepsTheNewIDWhenOriginalIsTaken(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedReleaseWorkflow(t, st, releaseWF)
	fresh, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: releaseWF, Summary: "占着编号的新会话"})
	if err != nil {
		t.Fatal(err)
	}
	moved := releasedMovedTo(t, fresh, releaseWF, 3)
	before := readTrashState(t, st, releaseWF)

	res, err := st.UnarchiveFeedbackSessionDetailed(ctx, moved)
	if err != nil {
		t.Fatal(err)
	}
	if res.WorkflowID != moved || res.RenamedFrom != "" || !strings.Contains(res.Notice, releaseWF) || !strings.Contains(res.Notice, moved) || !strings.Contains(res.Notice, "没有与那条合并") {
		t.Fatalf("原编号被占用时应用现在的编号恢复并说明: %+v", res)
	}
	got := readTrashState(t, st, moved)
	if len(got.Sessions) != 3 {
		t.Fatalf("应整条在带后缀的编号下恢复: %+v", got)
	}
	for _, row := range got.Sessions {
		if row.Status != "completed" || row.OriginalWorkflowID != releaseWF {
			t.Fatalf("恢复后应是已完成，并继续记着原编号: %+v", row)
		}
	}
	if after := readTrashState(t, st, releaseWF); after.canon(t) != before.canon(t) {
		t.Fatalf("占着原编号的新会话不该被动")
	}

	// 原编号上的新会话归档并腾空之后，再取消一次归档（先归档回去）：这回原编号空闲，能改回去。
	if err := st.db.Model(&model.FeedbackSession{}).Where("workflow_id = ?", moved).Update("status", "archived").Error; err != nil {
		t.Fatal(err)
	}
	if err := st.db.Where("workflow_id = ?", releaseWF).Delete(&model.FeedbackSession{}).Error; err != nil {
		t.Fatal(err)
	}
	res, err = st.UnarchiveFeedbackSessionDetailed(ctx, moved)
	if err != nil || res.WorkflowID != releaseWF || res.RenamedFrom != moved {
		t.Fatalf("原编号空闲后再取消归档应改回原编号: %+v %v", res, err)
	}
}

func TestUnarchiveTreatsStrayTracesAsTaken(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedReleaseWorkflow(t, st, releaseWF)
	fresh, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: releaseWF, Summary: "新会话"})
	if err != nil {
		t.Fatal(err)
	}
	moved := releasedMovedTo(t, fresh, releaseWF, 3)
	if err := st.db.Where("workflow_id = ?", releaseWF).Delete(&model.FeedbackSession{}).Error; err != nil {
		t.Fatal(err)
	}
	// 原编号上没有会话了，但还留着一条备忘：改回去会撞上它，所以按「被占用」处理。
	now := time.Now()
	trashInsert(t, st, &model.WorkflowNote{WorkflowID: releaseWF, NoteKey: "stray", Content: "x", CreatedAt: now, UpdatedAt: now})
	res, err := st.UnarchiveFeedbackSessionDetailed(ctx, moved)
	if err != nil || res.WorkflowID != moved || res.RenamedFrom != "" || res.Notice == "" {
		t.Fatalf("编号上还有残留时应保持带后缀的编号: %+v %v", res, err)
	}
}

func TestUnarchiveWithoutReleaseIsUnchanged(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedReleaseWorkflow(t, st, releaseWF)
	before := readTrashState(t, st, releaseWF)

	res, err := st.UnarchiveFeedbackSessionDetailed(ctx, releaseWF)
	if err != nil {
		t.Fatal(err)
	}
	if res.Notice != "" || res.RenamedFrom != "" || res.WorkflowID != releaseWF {
		t.Fatalf("没被腾过的会话取消归档不该有说明: %+v", res)
	}
	after := readTrashState(t, st, releaseWF)
	if len(after.Sessions) != 3 || after.count() != before.count() {
		t.Fatalf("数据不该变少: %d vs %d", after.count(), before.count())
	}
	for _, row := range after.Sessions {
		if row.Status != "completed" {
			t.Fatalf("应改为已完成: %+v", row)
		}
	}
	// 兼容旧入口：按会话编号取消归档，返回那一轮。
	if err := st.db.Model(&model.FeedbackSession{}).Where("workflow_id = ?", releaseWF).Update("status", "archived").Error; err != nil {
		t.Fatal(err)
	}
	one, err := st.UnarchiveFeedbackSession(ctx, before.Sessions[1].ID)
	if err != nil || one.ID != before.Sessions[1].ID || one.Status != "completed" {
		t.Fatalf("按会话编号取消归档: %+v %v", one, err)
	}
	_, err = st.UnarchiveFeedbackSessionDetailed(ctx, "wf-不存在")
	wantKind(t, err, ErrNotFound, "不存在的编号")
}

func TestReleasedWorkflowRoundTripsThroughTrash(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	seedReleaseWorkflow(t, st, releaseWF)
	fresh, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: releaseWF, Summary: "新会话"})
	if err != nil {
		t.Fatal(err)
	}
	moved := releasedMovedTo(t, fresh, releaseWF, 3)
	before := readTrashState(t, st, moved)

	prev, err := st.PreviewWorkflowTrash(ctx, moved)
	if err != nil || len(prev.Blockers) != 0 || prev.ConfirmName != trashCustomName || prev.Rounds != 3 {
		t.Fatalf("带后缀的编号应能照常进回收站（会话名跟着旧会话）: %+v %v", prev, err)
	}
	entry, err := st.TrashWorkflow(ctx, TrashInput{WorkflowID: moved, ConfirmName: trashCustomName})
	if err != nil {
		t.Fatal(err)
	}
	if got := readTrashState(t, st, moved); got.count() != 0 {
		t.Fatalf("进回收站后带后缀的编号下应一行不剩")
	}
	if n := countWhere(t, st, &model.FeedbackSession{}, "workflow_id = ?", releaseWF); n != 1 {
		t.Fatalf("回收站操作不该碰原编号上的新会话: %d", n)
	}
	res, err := st.RestoreWorkflowTrash(ctx, entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res.WorkflowID != moved {
		t.Fatalf("应恢复到带后缀的编号: %+v", res)
	}
	if got := readTrashState(t, st, moved); got.canon(t) != before.canon(t) {
		t.Fatalf("从回收站恢复应与进去前一模一样（含原编号记号）")
	}
}

func TestSearchIndexFollowsAReleasedWorkflow(t *testing.T) {
	f := newSearchFix(t)
	f.session("wf-search", "旧会话", "增量打包的设计细节")
	f.must(f.st.db.Model(&model.FeedbackSession{}).Where("workflow_id = ?", "wf-search").Update("status", "archived").Error)
	query := SearchQuery{Q: "增量打包", Kinds: []string{SearchKindSession}, IncludeArchived: true}
	if hits := f.search(query).Hits; len(hits) != 1 || hits[0].WorkflowID != "wf-search" {
		t.Fatalf("前置：应搜到旧会话: %+v", hits)
	}

	sess, err := f.st.CreateFeedbackSession(f.ctx, CreateSessionInput{WorkflowID: "wf-search", Summary: "完全无关的新话题"})
	if err != nil {
		t.Fatal(err)
	}
	moved := releasedMovedTo(t, sess, "wf-search", 1)
	hits := f.search(query).Hits
	if len(hits) != 1 || hits[0].WorkflowID != moved || !hits[0].Archived {
		t.Fatalf("搜索结果应指向旧会话现在的编号，而不是占了原编号的新会话: %+v", hits)
	}
}

func TestReleaseOnlyTouchesArchivedAndKnownIDs(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	// 编号上什么都没有：什么都不做。
	var rel *model.WorkflowRelease
	if err := st.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		rel, err = releaseArchivedWorkflowTx(tx, "wf-nobody", time.Now())
		return err
	}); err != nil || rel != nil {
		t.Fatalf("没有会话的编号不该有释放: %+v %v", rel, err)
	}
	// 空编号：什么都不做。
	if err := st.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		rel, err = releaseArchivedWorkflowTx(tx, "  ", time.Now())
		return err
	}); err != nil || rel != nil {
		t.Fatalf("空编号不该有释放: %+v %v", rel, err)
	}
	// 搬数据的底层函数拒绝无效参数。
	err := st.WithTx(ctx, func(tx *gorm.DB) error { return moveWorkflowSessionDataTx(tx, "a", "a", "") })
	wantKind(t, err, ErrInvalidInput, "同一个编号不能改到自己")
}
