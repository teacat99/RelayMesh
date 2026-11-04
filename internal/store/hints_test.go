package store

import (
	"context"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 相关线索（#303 D）的落库、并入、随秒回带走与撤回清空。

func hintFor(kind, raw string, score float64) model.Hint {
	return model.Hint{Kind: kind, Ref: "r" + raw, RawRef: raw, Title: "标题" + raw, At: time.Date(2026, 11, 2, 14, 20, 0, 0, time.UTC), Score: score}
}

func loadSession(t *testing.T, st *Store, id string) model.FeedbackSession {
	t.Helper()
	var s model.FeedbackSession
	if err := st.DB().First(&s, "id = ?", id).Error; err != nil {
		t.Fatalf("load session %s: %v", id, err)
	}
	return s
}

func TestSetQueuedFeedbackHintsStoresAndUnions(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	q := queueText(t, st, "wf-h", "登录页要改成什么样")

	t1 := time.Now().Add(-time.Minute).Truncate(time.Second)
	t2 := t1.Add(30 * time.Second)
	if err := st.SetQueuedFeedbackHints(ctx, q.ID, model.Hints{hintFor("doc", "1", 0.70), hintFor("task", "2", 0.90)}, t1); err != nil {
		t.Fatal(err)
	}
	if err := st.SetQueuedFeedbackHints(ctx, q.ID, model.Hints{hintFor("doc", "1", 0.85), hintFor("session", "s3", 0.65)}, t2); err != nil {
		t.Fatal(err)
	}
	row := rowByID(t, st, q.ID)
	if len(row.Hints) != 3 || row.Hints[0].RawRef != "2" || row.Hints[1].RawRef != "1" || row.Hints[1].Score != 0.85 || row.Hints[2].RawRef != "s3" {
		t.Fatalf("第二次写入应并入：同一条留分高的，按分数排：%+v", row.Hints)
	}
	if row.HintsAt == nil || !row.HintsAt.Equal(t2) {
		t.Fatalf("hints_at 取较晚的：%v", row.HintsAt)
	}
	if !row.UpdatedAt.Equal(q.UpdatedAt) {
		t.Fatalf("写线索不能刷新追加的 updated_at：%v → %v", q.UpdatedAt, row.UpdatedAt)
	}

	// 空线索、编号 0、不存在的追加：静默
	if err := st.SetQueuedFeedbackHints(ctx, q.ID, nil, t2); err != nil {
		t.Fatal(err)
	}
	if err := st.SetQueuedFeedbackHints(ctx, 0, model.Hints{hintFor("doc", "1", 0.7)}, t2); err != nil {
		t.Fatal(err)
	}
	if err := st.SetQueuedFeedbackHints(ctx, 987654, model.Hints{hintFor("doc", "1", 0.7)}, t2); err != nil {
		t.Fatalf("不存在的追加应静默：%v", err)
	}
}

func TestSetQueuedFeedbackHintsSkipsRevokedAndCapsAtFive(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	revoked := queueText(t, st, "wf-h", "写错了")
	if _, err := st.RevokeQueuedFeedback(ctx, revoked.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetQueuedFeedbackHints(ctx, revoked.ID, model.Hints{hintFor("doc", "1", 0.9)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if row := rowByID(t, st, revoked.ID); len(row.Hints) != 0 || row.HintsAt != nil {
		t.Fatalf("撤回的追加不挂线索：%+v", row)
	}

	q := queueText(t, st, "wf-h", "说很多")
	var many model.Hints
	for i, score := range []float64{0.50, 0.51, 0.52, 0.53, 0.54, 0.55, 0.56, 0.57} {
		many = append(many, hintFor("doc", string(rune('a'+i)), score))
	}
	if err := st.SetQueuedFeedbackHints(ctx, q.ID, many, time.Now()); err != nil {
		t.Fatal(err)
	}
	row := rowByID(t, st, q.ID)
	if len(row.Hints) != MaxHintsMax || row.Hints[0].Score != 0.57 {
		t.Fatalf("最多存 %d 条，留分高的：%+v", MaxHintsMax, row.Hints)
	}
}

func TestInboxMergeCarriesHintsIntoTheInstantReply(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	const wf = "wf-merge"
	a := queueText(t, st, wf, "第一条")
	b := queueText(t, st, wf, "第二条（智能体先读到了）")
	ta, tb := time.Now().Add(-3*time.Minute).Truncate(time.Second), time.Now().Add(-2*time.Minute).Truncate(time.Second)
	if err := st.SetQueuedFeedbackHints(ctx, a.ID, model.Hints{hintFor("doc", "1", 0.75)}, ta); err != nil {
		t.Fatal(err)
	}
	if err := st.SetQueuedFeedbackHints(ctx, b.ID, model.Hints{hintFor("task", "9", 0.95)}, tb); err != nil {
		t.Fatal(err)
	}
	// 智能体先用 inbox 读走了前两条（读取会把排队中的都标成已送达），之后才来了第三条
	if _, err := st.InboxRead(ctx, wf, InboxReadOptions{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	c := queueText(t, st, wf, "第三条（还没读）")
	tc := time.Now().Add(-time.Minute).Truncate(time.Second)
	if err := st.SetQueuedFeedbackHints(ctx, c.ID, model.Hints{hintFor("confirm", "5", 0.80), hintFor("doc", "1", 0.90)}, tc); err != nil {
		t.Fatal(err)
	}

	sess, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: wf, Title: "汇报", Summary: "s", TimeoutSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != "completed" || !sess.ConsumedByAI || sess.ResponseText != "第三条（还没读）" {
		t.Fatalf("只有还没读的第三条随秒回带走：%+v", sess)
	}
	// 只带走第三条上的线索；已经读过的前两条（含 b 的任务线索）不在里面
	if len(sess.ReplyHints) != 2 || sess.ReplyHints[0].RawRef != "1" || sess.ReplyHints[0].Score != 0.90 || sess.ReplyHints[1].RawRef != "5" {
		t.Fatalf("线索应只来自随秒回带走的追加：%+v", sess.ReplyHints)
	}
	if sess.ReplyHintsAt == nil || !sess.ReplyHintsAt.Equal(tc) {
		t.Fatalf("reply_hints_at 取带走的追加里最晚的那份：%v", sess.ReplyHintsAt)
	}
	// 落库的也一样
	if got := loadSession(t, st, sess.ID); len(got.ReplyHints) != 2 || got.ReplyHintsAt == nil {
		t.Fatalf("库里应有线索：%+v", got)
	}
}

func TestLateHintsAfterTheInstantReplyLandOnTheSession(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	const wf = "wf-late"
	q := queueText(t, st, wf, "来得及发，来不及算")
	sess, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: wf, Title: "汇报", Summary: "s", TimeoutSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != "completed" || len(sess.ReplyHints) != 0 || sess.ReplyHintsAt != nil {
		t.Fatalf("秒回时线索还没算好，这一轮没有线索：%+v", sess)
	}
	late := time.Now().Add(2 * time.Second).Truncate(time.Second)
	if err := st.SetQueuedFeedbackHints(ctx, q.ID, model.Hints{hintFor("doc", "1", 0.8)}, late); err != nil {
		t.Fatal(err)
	}
	got := loadSession(t, st, sess.ID)
	if len(got.ReplyHints) != 1 || got.ReplyHintsAt == nil || !got.ReplyHintsAt.Equal(late) {
		t.Fatalf("晚到的线索要并进已被并入的那一轮（网页上看到的是那一轮的气泡）：%+v", got)
	}
	if got.ConsumedAt == nil || !got.ReplyHintsAt.After(*got.ConsumedAt) {
		t.Fatalf("reply_hints_at 晚于 consumed_at，网页据此标出「读取时还没算好」：%v %v", got.ReplyHintsAt, got.ConsumedAt)
	}
}

func TestSetSessionReplyHintsFollowsTheReply(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	sess, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: "wf-r", Title: "汇报", Summary: "s", TimeoutSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)

	// 还没有回复：无处可挂
	if err := st.SetSessionReplyHints(ctx, sess.ID, model.Hints{hintFor("doc", "1", 0.8)}, now); err != nil {
		t.Fatal(err)
	}
	if got := loadSession(t, st, sess.ID); len(got.ReplyHints) != 0 {
		t.Fatalf("待回复的会话不挂线索：%+v", got.ReplyHints)
	}

	if _, err := st.SubmitFeedback(ctx, SubmitFeedbackInput{SessionID: sess.ID, ResponseText: "登录页怎么改"}); err != nil {
		t.Fatal(err)
	}
	replied := loadSession(t, st, sess.ID)
	if err := st.SetSessionReplyHints(ctx, sess.ID, model.Hints{hintFor("doc", "1", 0.8)}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSessionReplyHints(ctx, sess.ID, model.Hints{hintFor("task", "2", 0.9)}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	got := loadSession(t, st, sess.ID)
	if len(got.ReplyHints) != 2 || got.ReplyHints[0].RawRef != "2" || got.ReplyHintsAt == nil || !got.ReplyHintsAt.Equal(now.Add(time.Second)) {
		t.Fatalf("回复后写入并并入，时间取较晚的：%+v", got)
	}
	if !got.UpdatedAt.Equal(replied.UpdatedAt) || got.Status != "completed" || got.ResponseText != "登录页怎么改" {
		t.Fatalf("写线索不改会话其它内容（updated_at 不刷新）：%v → %v %+v", replied.UpdatedAt, got.UpdatedAt, got)
	}

	// 撤回回复：线索跟着清空，之后也不再挂
	if _, _, err := st.RevokeSessionFeedback(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	if got := loadSession(t, st, sess.ID); len(got.ReplyHints) != 0 || got.ReplyHintsAt != nil {
		t.Fatalf("撤回后线索要清空：%+v", got)
	}
	if err := st.SetSessionReplyHints(ctx, sess.ID, model.Hints{hintFor("doc", "1", 0.8)}, now); err != nil {
		t.Fatal(err)
	}
	if got := loadSession(t, st, sess.ID); len(got.ReplyHints) != 0 {
		t.Fatalf("撤回后回到待回复，晚到的旧线索不能挂上：%+v", got.ReplyHints)
	}
	// 不存在的会话、空编号：静默
	if err := st.SetSessionReplyHints(ctx, "no-such", model.Hints{hintFor("doc", "1", 0.8)}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSessionReplyHints(ctx, " ", model.Hints{hintFor("doc", "1", 0.8)}, now); err != nil {
		t.Fatal(err)
	}
}

func TestLatestUserHintsPicksTheLatestMessageOnly(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	const wf = "wf-latest"
	if got, err := st.LatestUserHints(ctx, wf); err != nil || got != nil {
		t.Fatalf("什么消息都没有：%+v %v", got, err)
	}
	if got, err := st.LatestUserHints(ctx, " "); err != nil || got != nil {
		t.Fatalf("空工作流：%+v %v", got, err)
	}

	// 一轮回复，带线索
	sess, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: wf, Title: "汇报", Summary: "s", TimeoutSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SubmitFeedback(ctx, SubmitFeedbackInput{SessionID: sess.ID, ResponseText: "先说这个"}); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	if err := st.SetSessionReplyHints(ctx, sess.ID, model.Hints{hintFor("doc", "1", 0.8)}, base); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&model.FeedbackSession{}).Where("id = ?", sess.ID).Update("responded_at", base).Error; err != nil {
		t.Fatal(err)
	}
	got, err := st.LatestUserHints(ctx, wf)
	if err != nil || got == nil || len(got.Hints) != 1 || got.Hints[0].RawRef != "1" || !got.MessageAt.Equal(base) {
		t.Fatalf("最近一条消息是这轮回复：%+v %v", got, err)
	}

	// 之后又追加了一条（更晚）而且还没有线索：不能退回去拿旧回复的线索
	q := queueText(t, st, wf, "后来又说了这个")
	if err := st.DB().Model(&model.QueuedFeedback{}).Where("id = ?", q.ID).Update("created_at", base.Add(5*time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := st.LatestUserHints(ctx, wf); err != nil || got != nil {
		t.Fatalf("最近一条消息（追加）没有线索，就是没有：%+v %v", got, err)
	}
	// 它有线索了
	if err := st.SetQueuedFeedbackHints(ctx, q.ID, model.Hints{hintFor("task", "7", 0.7)}, base.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err = st.LatestUserHints(ctx, wf)
	if err != nil || got == nil || len(got.Hints) != 1 || got.Hints[0].RawRef != "7" {
		t.Fatalf("现在最近一条是这条追加：%+v %v", got, err)
	}
	// 撤回了它：最近一条回到那轮回复
	if _, err := st.RevokeQueuedFeedback(ctx, q.ID); err != nil {
		t.Fatal(err)
	}
	got, err = st.LatestUserHints(ctx, wf)
	if err != nil || got == nil || got.Hints[0].RawRef != "1" {
		t.Fatalf("撤回的追加不算：%+v %v", got, err)
	}
	// 别的工作流互不影响
	if got, err := st.LatestUserHints(ctx, "wf-other"); err != nil || got != nil {
		t.Fatalf("别的工作流没有：%+v %v", got, err)
	}
}
