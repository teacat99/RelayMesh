package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 「重点」级进度通知（#275）的存储侧测试：级别只认 key、限速在事务里判定并降级、确认幂等且不动 updated_at、
// 待确认总数按工作流聚合（不含已归档）。

func newKeyNotice(t *testing.T, st *Store, wf, summary string) *model.FeedbackSession {
	t.Helper()
	n, err := st.CreateNoticeSession(context.Background(), CreateSessionInput{
		WorkflowID: wf, ProjectDirectory: "/proj", Title: "重点", Summary: summary,
		NoticeLevel: model.FeedbackNoticeLevelKey, KeyNoticeLimit: model.KeyNoticeLimitPerHour, KeyNoticeWindow: time.Hour,
	})
	if err != nil {
		t.Fatalf("创建重点通知失败: %v", err)
	}
	return n
}

func TestKeyNoticeLevelOnlyKeyIsStoredAndOnlyOnNotices(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	if !st.db.Migrator().HasColumn(&model.FeedbackSession{}, "notice_level") || !st.db.Migrator().HasColumn(&model.FeedbackSession{}, "acked_at") {
		t.Fatalf("迁移应加上 notice_level / acked_at 两列")
	}

	k := newKeyNotice(t, st, "wf-lv", "要强调的")
	if k.NoticeLevel != model.FeedbackNoticeLevelKey || k.AckedAt != nil || k.Kind != model.FeedbackKindNotice {
		t.Fatalf("重点通知的形态不对: %+v", k)
	}
	got, err := st.GetFeedbackSession(ctx, k.ID)
	if err != nil || got.NoticeLevel != model.FeedbackNoticeLevelKey || got.AckedAt != nil {
		t.Fatalf("读回不一致: %+v %v", got, err)
	}

	// 库里不写 normal：没有强调的通知、写错的值、显式 normal，存下来都是空串
	for _, lv := range []string{"", model.FeedbackNoticeLevelNormal, "urgent", "KEY", " key"} {
		n, err := st.CreateNoticeSession(ctx, CreateSessionInput{WorkflowID: "wf-lv", ProjectDirectory: "/proj", Summary: "普通 " + lv, NoticeLevel: lv})
		if err != nil {
			t.Fatal(err)
		}
		if n.NoticeLevel != "" {
			t.Fatalf("level=%q 不是 key，库里应存空串，得到 %q", lv, n.NoticeLevel)
		}
	}

	// 只有 notice 才可能是重点：常规汇报即使带着 NoticeLevel 也不写
	r, err := st.CreateFeedbackSession(ctx, CreateSessionInput{WorkflowID: "wf-lv2", ProjectDirectory: "/proj", Title: "汇报", Summary: "常规", NoticeLevel: model.FeedbackNoticeLevelKey})
	if err != nil {
		t.Fatal(err)
	}
	if r.NoticeLevel != "" || r.Kind != "" {
		t.Fatalf("常规汇报不应带重点级: %+v", r)
	}
}

func TestKeyNoticeRateLimitDowngradesToNormalWithoutError(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	const wf = "wf-rate"

	for i := 1; i <= model.KeyNoticeLimitPerHour; i++ {
		if n := newKeyNotice(t, st, wf, fmt.Sprintf("重点 %d", i)); n.NoticeLevel != model.FeedbackNoticeLevelKey {
			t.Fatalf("第 %d 条还在上限之内，应是重点: %+v", i, n)
		}
	}
	over := newKeyNotice(t, st, wf, "超出上限的一条")
	if over.NoticeLevel != "" || over.Kind != model.FeedbackKindNotice {
		t.Fatalf("超出上限的应降为普通通知（仍然发布成功）: %+v", over)
	}

	// 别的工作流各算各的
	if n := newKeyNotice(t, st, "wf-rate-other", "另一个工作流"); n.NoticeLevel != model.FeedbackNoticeLevelKey {
		t.Fatalf("限速按工作流计，别的工作流不受影响: %+v", n)
	}

	// 普通通知不占重点名额：在满额的工作流里发普通通知照常
	if n, err := st.CreateNoticeSession(ctx, CreateSessionInput{WorkflowID: wf, ProjectDirectory: "/proj", Summary: "普通进度"}); err != nil || n.NoticeLevel != "" {
		t.Fatalf("普通通知不受重点限速影响: %+v %v", n, err)
	}

	// 滚动窗口：把已有的重点通知挪到一小时之前，名额就回来了（已确认的也占名额，挪走之后才释放）
	old := time.Now().Add(-2 * time.Hour)
	if err := st.db.Exec("UPDATE feedback_sessions SET created_at = ? WHERE workflow_id = ? AND notice_level = ?", old, wf, model.FeedbackNoticeLevelKey).Error; err != nil {
		t.Fatal(err)
	}
	if n := newKeyNotice(t, st, wf, "窗口滚过之后"); n.NoticeLevel != model.FeedbackNoticeLevelKey {
		t.Fatalf("一小时之前的不再占名额: %+v", n)
	}

	// 已确认的重点通知在窗口内仍占名额：确认不是「还回名额」的办法
	st2 := newConfirmStore(t)
	for i := 0; i < model.KeyNoticeLimitPerHour; i++ {
		k := newKeyNotice(t, st2, "wf-acked", fmt.Sprintf("k%d", i))
		if _, _, err := st2.AckKeyNotice(ctx, k.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if n := newKeyNotice(t, st2, "wf-acked", "确认完又发"); n.NoticeLevel != "" {
		t.Fatalf("已确认的重点通知在窗口内仍应占名额: %+v", n)
	}

	// 不限速（0）：不降级
	for i := 0; i < model.KeyNoticeLimitPerHour+2; i++ {
		n, err := st.CreateNoticeSession(ctx, CreateSessionInput{WorkflowID: "wf-nolimit", ProjectDirectory: "/proj", Summary: fmt.Sprintf("n%d", i), NoticeLevel: model.FeedbackNoticeLevelKey})
		if err != nil || n.NoticeLevel != model.FeedbackNoticeLevelKey {
			t.Fatalf("没有传限速时不应降级: %+v %v", n, err)
		}
	}
}

func TestKeyNoticeRateLimitHoldsUnderConcurrentPublishing(t *testing.T) {
	st := newConfirmStore(t)
	const wf = "wf-conc"
	const workers = 12

	var wg sync.WaitGroup
	levels := make([]string, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			n, err := st.CreateNoticeSession(context.Background(), CreateSessionInput{
				WorkflowID: wf, ProjectDirectory: "/proj", Summary: fmt.Sprintf("并发 %d", i),
				NoticeLevel: model.FeedbackNoticeLevelKey, KeyNoticeLimit: model.KeyNoticeLimitPerHour, KeyNoticeWindow: time.Hour,
			})
			if err != nil {
				errs[i] = err
				return
			}
			levels[i] = n.NoticeLevel
		}(i)
	}
	wg.Wait()

	keys := 0
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("并发发布不应报错: %v", errs[i])
		}
		if levels[i] == model.FeedbackNoticeLevelKey {
			keys++
		}
	}
	if keys != model.KeyNoticeLimitPerHour {
		t.Fatalf("并发发布 %d 条，重点应恰好 %d 条（计数与插入在同一个事务里），得到 %d", workers, model.KeyNoticeLimitPerHour, keys)
	}
	if n, _ := st.CountUnackedKeyNotices(context.Background(), wf); n != model.KeyNoticeLimitPerHour {
		t.Fatalf("库里的待确认重点通知应是 %d，得到 %d", model.KeyNoticeLimitPerHour, n)
	}
}

func TestAckKeyNoticeIsIdempotentAndLeavesNoOtherTrace(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	const wf = "wf-ack"
	k := newKeyNotice(t, st, wf, "请确认")
	before, _ := st.GetFeedbackSession(ctx, k.ID)

	first := time.Now().Add(time.Minute).Truncate(time.Second)
	got, changed, err := st.AckKeyNotice(ctx, k.ID, first)
	if err != nil || !changed || got.AckedAt == nil || !got.AckedAt.Equal(first) {
		t.Fatalf("第一次确认应生效: %+v changed=%v err=%v", got, changed, err)
	}
	if !got.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("确认不是内容变化，不应改 updated_at（会顶替侧栏的「最近活动」排序）: %v -> %v", before.UpdatedAt, got.UpdatedAt)
	}
	if got.NoticeLevel != model.FeedbackNoticeLevelKey || got.Summary != "请确认" || got.Status != "completed" {
		t.Fatalf("确认不应改动别的字段: %+v", got)
	}

	// 幂等：再确认一次（哪怕时间更晚）原样返回，不改写第一次确认的时间
	again, changed2, err := st.AckKeyNotice(ctx, k.ID, first.Add(time.Hour))
	if err != nil || changed2 || again.AckedAt == nil || !again.AckedAt.Equal(first) {
		t.Fatalf("重复确认应幂等且不改写时间: %+v changed=%v err=%v", again, changed2, err)
	}

	// 不进收件箱：确认不是给智能体的消息
	sum, err := st.InboxSummary(ctx, wf, time.Now().Add(-time.Hour))
	if err != nil || sum.Unread != 0 {
		t.Fatalf("确认不应在收件箱里留下任何东西: %+v %v", sum, err)
	}
}

func TestAckKeyNoticeRejectsEverythingThatIsNotAKeyNotice(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()

	normal, err := st.CreateNoticeSession(ctx, CreateSessionInput{WorkflowID: "wf-rej", ProjectDirectory: "/proj", Summary: "普通进度"})
	if err != nil {
		t.Fatal(err)
	}
	round := newRound(t, st, "wf-rej", "/proj", "常规汇报")

	_, _, err = st.AckKeyNotice(ctx, normal.ID, time.Now())
	wantKind(t, err, ErrInvalidInput, "普通通知没有什么可确认的")
	_, _, err = st.AckKeyNotice(ctx, round.ID, time.Now())
	wantKind(t, err, ErrInvalidInput, "常规汇报没有什么可确认的")
	_, _, err = st.AckKeyNotice(ctx, "sess-不存在", time.Now())
	wantKind(t, err, ErrNotFound, "会话不存在")
	_, _, err = st.AckKeyNotice(ctx, "  ", time.Now())
	wantKind(t, err, ErrNotFound, "空编号")

	// 被拒绝的确认不留痕
	for _, id := range []string{normal.ID, round.ID} {
		got, _ := st.GetFeedbackSession(ctx, id)
		if got.AckedAt != nil {
			t.Fatalf("被拒绝的确认不应写 acked_at: %+v", got)
		}
	}
}

func TestConcurrentAcksSettleOnTheFirstTime(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	k := newKeyNotice(t, st, "wf-race", "并发确认")

	const workers = 8
	base := time.Now().Add(time.Minute)
	var wg sync.WaitGroup
	changedCount := make([]bool, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, changed, err := st.AckKeyNotice(ctx, k.ID, base.Add(time.Duration(i)*time.Second))
			if err != nil {
				t.Errorf("并发确认不应报错: %v", err)
				return
			}
			changedCount[i] = changed
		}(i)
	}
	wg.Wait()
	n := 0
	for _, c := range changedCount {
		if c {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("并发确认只应有一次真正生效，得到 %d 次", n)
	}
}

func TestCountUnackedKeyNoticesByWorkflowIgnoresAckedArchivedAndNormal(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()

	a1 := newKeyNotice(t, st, "wf-a", "a1")
	newKeyNotice(t, st, "wf-a", "a2")
	newKeyNotice(t, st, "wf-b", "b1")
	if _, err := st.CreateNoticeSession(ctx, CreateSessionInput{WorkflowID: "wf-a", ProjectDirectory: "/proj", Summary: "普通"}); err != nil {
		t.Fatal(err)
	}
	newKeyNotice(t, st, "wf-arch", "归档里的")
	newRound(t, st, "wf-none", "/proj", "只有汇报")

	got, err := st.CountUnackedKeyNoticesByWorkflow(ctx, []string{"wf-a", "wf-b", "wf-arch", "wf-none", "wf-missing"})
	if err != nil {
		t.Fatal(err)
	}
	if got["wf-a"] != 2 || got["wf-b"] != 1 || got["wf-arch"] != 1 {
		t.Fatalf("待确认总数不对: %v", got)
	}
	if _, ok := got["wf-none"]; ok {
		t.Fatalf("没有重点通知的工作流不应出现在结果里: %v", got)
	}

	// 确认之后减少
	if _, _, err := st.AckKeyNotice(ctx, a1.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	// 归档之后不再催（归档的工作流不该再有待确认的提醒）
	if _, err := st.ArchiveFeedbackSession(ctx, "wf-arch"); err != nil {
		t.Fatal(err)
	}
	got, _ = st.CountUnackedKeyNoticesByWorkflow(ctx, []string{"wf-a", "wf-b", "wf-arch"})
	if got["wf-a"] != 1 || got["wf-b"] != 1 {
		t.Fatalf("确认后应减少: %v", got)
	}
	if _, ok := got["wf-arch"]; ok {
		t.Fatalf("归档的工作流不应再算待确认: %v", got)
	}

	// 单个工作流的便捷方法与空编号
	if n, err := st.CountUnackedKeyNotices(ctx, " wf-a "); err != nil || n != 1 {
		t.Fatalf("单个工作流的待确认数不对: %d %v", n, err)
	}
	if n, err := st.CountUnackedKeyNotices(ctx, "  "); err != nil || n != 0 {
		t.Fatalf("空编号应是 0: %d %v", n, err)
	}
}

func TestCountUnackedKeyNoticesBatchesLargeWorkflowLists(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	newKeyNotice(t, st, "wf-batch-first", "第一批")
	newKeyNotice(t, st, "wf-batch-last", "最后一批")

	// 超过一批（400）的工作流编号：每批各自查，结果合并，不因绑定参数个数上限而失败
	ids := make([]string, 0, 900)
	ids = append(ids, "wf-batch-first")
	for i := 0; i < 850; i++ {
		ids = append(ids, fmt.Sprintf("wf-filler-%d", i))
	}
	ids = append(ids, "wf-batch-last")
	got, err := st.CountUnackedKeyNoticesByWorkflow(ctx, ids)
	if err != nil {
		t.Fatalf("大批量查询失败: %v", err)
	}
	if len(got) != 2 || got["wf-batch-first"] != 1 || got["wf-batch-last"] != 1 {
		t.Fatalf("跨批次的结果不对: %v", got)
	}
}
