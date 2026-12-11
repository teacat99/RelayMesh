package store

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 重点消息「已确认」的静默回执（#377，D-568）的存储侧测试：认领即「已告知」且只告知一次、新鲜期、工作流隔离、
// 并发的认领互不相交、不动 updated_at / 确认时间 / 收件箱、只读探测走部分索引、旧库升级自动补列补索引。

// newTitledKeyNotice 发一条带标题的重点通知；限速放宽到 100，免得一个测试里发不了几条。
func newTitledKeyNotice(t *testing.T, st *Store, wf, title string) *model.FeedbackSession {
	t.Helper()
	n, err := st.CreateNoticeSession(context.Background(), CreateSessionInput{
		WorkflowID: wf, ProjectDirectory: "/proj", Title: title, Summary: "正文 " + title,
		NoticeLevel: model.FeedbackNoticeLevelKey, KeyNoticeLimit: 100, KeyNoticeWindow: time.Hour,
	})
	if err != nil {
		t.Fatalf("创建重点通知失败: %v", err)
	}
	return n
}

func ackAt(t *testing.T, st *Store, id string, at time.Time) {
	t.Helper()
	if _, changed, err := st.AckKeyNotice(context.Background(), id, at); err != nil || !changed {
		t.Fatalf("确认 %s 应生效: changed=%v err=%v", id, changed, err)
	}
}

func claimedTitles(rows []model.FeedbackSession) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Title
	}
	return out
}

// 核心语义：确认之后认领一次拿到、再认领什么都没有；批量确认一次拿齐、按确认时间从早到晚；之后的新确认只补新的那一条。
func TestClaimKeyNoticeAcksTellsEachAckExactlyOnce(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	const wf = "wf-claim"
	now := time.Now().Truncate(time.Second) // 与 AckKeyNotice 的既有测试同口径：取整到秒，免得 Equal 比较受存储精度影响

	a := newTitledKeyNotice(t, st, wf, "甲")
	b := newTitledKeyNotice(t, st, wf, "乙")
	c := newTitledKeyNotice(t, st, wf, "丙")

	// 还没有任何确认：探测与认领都是空
	if st.HasUntoldKeyNoticeAcks(ctx, wf, now) {
		t.Fatal("没有确认时探测应为假")
	}
	if got, err := st.ClaimKeyNoticeAcks(ctx, wf, now); err != nil || got != nil {
		t.Fatalf("没有确认时认领应返回 nil: %v %v", got, err)
	}

	// 故意先确认乙再确认甲：返回顺序按确认时间，不按发布顺序
	ackAt(t, st, b.ID, now.Add(-2*time.Minute))
	ackAt(t, st, a.ID, now.Add(-time.Minute))
	if !st.HasUntoldKeyNoticeAcks(ctx, wf, now) {
		t.Fatal("有未告知的确认时探测应为真")
	}
	got, err := st.ClaimKeyNoticeAcks(ctx, wf, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := "乙,甲"; strings.Join(claimedTitles(got), ",") != want {
		t.Fatalf("批量确认应一次拿齐、按确认时间从早到晚: %v，期望 %s", claimedTitles(got), want)
	}
	for _, r := range got {
		if r.AckToldAt == nil || !r.AckToldAt.Equal(now) || r.AckedAt == nil {
			t.Fatalf("返回的行应带认领时间与确认时间: %+v", r)
		}
	}

	// 再认领什么都没有（只告知一次）；探测也转假
	if again, err := st.ClaimKeyNoticeAcks(ctx, wf, now.Add(time.Second)); err != nil || again != nil {
		t.Fatalf("已告知的不该再出现: %v %v", claimedTitles(again), err)
	}
	if st.HasUntoldKeyNoticeAcks(ctx, wf, now) {
		t.Fatal("全部告知之后探测应为假")
	}

	// 库里记下了告知时间；没确认的丙没有
	for _, id := range []string{a.ID, b.ID} {
		row, _ := st.GetFeedbackSession(ctx, id)
		if row.AckToldAt == nil || !row.AckToldAt.Equal(now) {
			t.Fatalf("库里应记下告知时间: %+v", row)
		}
	}
	if row, _ := st.GetFeedbackSession(ctx, c.ID); row.AckToldAt != nil || row.AckedAt != nil {
		t.Fatalf("没确认的不该有告知时间: %+v", row)
	}

	// 之后又确认了丙：只认领丙，甲乙不会回来
	ackAt(t, st, c.ID, now.Add(time.Minute))
	later := now.Add(2 * time.Minute)
	got, err = st.ClaimKeyNoticeAcks(ctx, wf, later)
	if err != nil || strings.Join(claimedTitles(got), ",") != "丙" {
		t.Fatalf("之后的新确认只应补新的一条: %v %v", claimedTitles(got), err)
	}
}

// 新鲜期、工作流隔离、不是重点通知的都不被认领；被挡在外面的确认保持「未告知」（不会被悄悄记成已告知）。
func TestClaimKeyNoticeAcksRespectsFreshnessWindowAndWorkflow(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)

	fresh := newTitledKeyNotice(t, st, "wf-win", "新鲜")
	edgeIn := newTitledKeyNotice(t, st, "wf-win", "刚好在窗口内")
	edgeOut := newTitledKeyNotice(t, st, "wf-win", "刚好出窗口")
	stale := newTitledKeyNotice(t, st, "wf-win", "三天前")
	other := newTitledKeyNotice(t, st, "wf-other", "别的工作流")
	normal, err := st.CreateNoticeSession(ctx, CreateSessionInput{WorkflowID: "wf-win", ProjectDirectory: "/proj", Title: "普通", Summary: "普通进度"})
	if err != nil {
		t.Fatal(err)
	}

	ackAt(t, st, fresh.ID, now.Add(-time.Minute))
	ackAt(t, st, edgeIn.ID, now.Add(-KeyAckTellWindow+time.Second))
	ackAt(t, st, edgeOut.ID, now.Add(-KeyAckTellWindow-time.Second))
	ackAt(t, st, stale.ID, now.Add(-72*time.Hour))
	ackAt(t, st, other.ID, now.Add(-time.Minute))
	if _, _, err := st.AckKeyNotice(ctx, normal.ID, now); err == nil {
		t.Fatal("普通通知本来就不能确认")
	}

	got, err := st.ClaimKeyNoticeAcks(ctx, "wf-win", now)
	if err != nil {
		t.Fatal(err)
	}
	titles := claimedTitles(got)
	sort.Strings(titles)
	if want := "刚好在窗口内,新鲜"; strings.Join(titles, ",") != want {
		t.Fatalf("只应认领窗口内的确认: %v，期望 %s", titles, want)
	}

	// 窗口外的两条保持未告知（存量不回填：它们永远不会被告知，但也不被伪造成「已告知」）
	for _, id := range []string{edgeOut.ID, stale.ID} {
		if row, _ := st.GetFeedbackSession(ctx, id); row.AckToldAt != nil {
			t.Fatalf("窗口外的确认不该被记成已告知: %+v", row)
		}
	}
	// 别的工作流的确认没被动过，轮到它自己认领时才拿到
	if row, _ := st.GetFeedbackSession(ctx, other.ID); row.AckToldAt != nil {
		t.Fatalf("别的工作流的确认不该被认领: %+v", row)
	}
	if got, err := st.ClaimKeyNoticeAcks(ctx, "wf-other", now); err != nil || strings.Join(claimedTitles(got), ",") != "别的工作流" {
		t.Fatalf("别的工作流应各管各的: %v %v", claimedTitles(got), err)
	}
	// 空编号与不存在的工作流
	if got, err := st.ClaimKeyNoticeAcks(ctx, "  ", now); err != nil || got != nil {
		t.Fatalf("空编号应返回 nil: %v %v", got, err)
	}
	if st.HasUntoldKeyNoticeAcks(ctx, "wf-不存在", now) {
		t.Fatal("不存在的工作流探测应为假")
	}
}

// 认领是静默的：不改 updated_at 与确认时间、不进收件箱、不影响待确认计数；告知之后再次确认仍是幂等、不会重置「已告知」。
func TestClaimKeyNoticeAcksLeavesNoOtherTrace(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	const wf = "wf-silent"
	now := time.Now().Truncate(time.Second)

	k := newTitledKeyNotice(t, st, wf, "静默")
	pending := newTitledKeyNotice(t, st, wf, "还没确认")
	ackedAt := now.Add(-time.Minute).Truncate(time.Second)
	ackAt(t, st, k.ID, ackedAt)
	before, _ := st.GetFeedbackSession(ctx, k.ID)
	unackedBefore, _ := st.CountUnackedKeyNotices(ctx, wf)

	if _, err := st.ClaimKeyNoticeAcks(ctx, wf, now); err != nil {
		t.Fatal(err)
	}
	after, _ := st.GetFeedbackSession(ctx, k.ID)
	if !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("告知不是内容变化，不应改 updated_at（会顶替侧栏的「最近活动」排序）: %v -> %v", before.UpdatedAt, after.UpdatedAt)
	}
	if after.AckedAt == nil || !after.AckedAt.Equal(ackedAt) {
		t.Fatalf("告知不应改写确认时间: %+v", after)
	}
	if after.Summary != before.Summary || after.Status != before.Status || after.NoticeLevel != before.NoticeLevel {
		t.Fatalf("告知不应改动别的字段: %+v", after)
	}
	if n, _ := st.CountUnackedKeyNotices(ctx, wf); n != unackedBefore || n != 1 {
		t.Fatalf("待确认计数不受告知影响（应仍是 1 条没确认的）: before=%d after=%d", unackedBefore, n)
	}
	if row, _ := st.GetFeedbackSession(ctx, pending.ID); row.AckToldAt != nil {
		t.Fatalf("没确认的不该被告知: %+v", row)
	}

	// 不进收件箱：不计未读、没有送达中的追加
	sum, err := st.InboxSummary(ctx, wf, now)
	if err != nil || sum.Unread != 0 || sum.Delivered != 0 || sum.RetractNotices != 0 {
		t.Fatalf("静默回执不应在收件箱里留下任何东西: %+v %v", sum, err)
	}

	// 告知之后用户（别的标签页）又确认一次：幂等，不改写确认时间，也不重置「已告知」→ 不会再被认领
	_, changed, err := st.AckKeyNotice(ctx, k.ID, now.Add(time.Hour))
	if err != nil || changed {
		t.Fatalf("重复确认应幂等: changed=%v err=%v", changed, err)
	}
	if got, err := st.ClaimKeyNoticeAcks(ctx, wf, now.Add(time.Hour)); err != nil || got != nil {
		t.Fatalf("重复确认不该让已告知的再被告知一次: %v %v", claimedTitles(got), err)
	}
}

// 并发的认领互不相交：确认与认领交错进行，每条确认恰好被认领一次，不丢、不重复。
func TestConcurrentClaimsNeverTellTheSameAckTwice(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	const wf = "wf-claim-race"
	const total = 24
	now := time.Now().Truncate(time.Second)

	ids := make([]string, total)
	for i := range ids {
		ids[i] = newTitledKeyNotice(t, st, wf, "并发"+string(rune('A'+i))).ID
	}

	var (
		mu      sync.Mutex
		claimed = map[string]int{}
		wg      sync.WaitGroup
		start   = make(chan struct{})
	)
	const claimers = 6
	for w := 0; w < claimers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 30; i++ {
				rows, err := st.ClaimKeyNoticeAcks(ctx, wf, now)
				if err != nil {
					t.Errorf("并发认领不应报错: %v", err)
					return
				}
				mu.Lock()
				for _, r := range rows {
					claimed[r.ID]++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Add(1)
	go func() { // 一边认领一边陆续确认
		defer wg.Done()
		<-start
		for i, id := range ids {
			if _, _, err := st.AckKeyNotice(ctx, id, now.Add(-time.Duration(total-i)*time.Second)); err != nil {
				t.Errorf("确认失败: %v", err)
				return
			}
		}
	}()
	close(start)
	wg.Wait()

	// 认领方可能先于最后几次确认结束：扫尾认领一次，剩下的归这一次
	rows, err := st.ClaimKeyNoticeAcks(ctx, wf, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		claimed[r.ID]++
	}
	for _, id := range ids {
		if claimed[id] != 1 {
			t.Errorf("%s 应恰好被认领一次，实际 %d 次", id, claimed[id])
		}
	}
	if len(claimed) != total {
		t.Errorf("应认领 %d 条，实际 %d 条", total, len(claimed))
	}
}

// 只读探测不改任何东西：反复探测之后认领仍能拿到全部。
func TestHasUntoldKeyNoticeAcksIsAReadOnlyProbe(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	const wf = "wf-probe"
	now := time.Now().Truncate(time.Second)
	k := newTitledKeyNotice(t, st, wf, "探测")
	ackAt(t, st, k.ID, now.Add(-time.Minute))
	for i := 0; i < 5; i++ {
		if !st.HasUntoldKeyNoticeAcks(ctx, wf, now) {
			t.Fatal("探测应为真")
		}
	}
	if row, _ := st.GetFeedbackSession(ctx, k.ID); row.AckToldAt != nil {
		t.Fatalf("探测不该记成已告知: %+v", row)
	}
	if got, _ := st.ClaimKeyNoticeAcks(ctx, wf, now); len(got) != 1 {
		t.Fatalf("探测之后认领应仍能拿到: %v", claimedTitles(got))
	}
}

// 探测与认领发出的语句必须走部分索引 idx_fs_key_ack_untold、不整表扫描：异步会话的每条回执都会探测一次。
func TestKeyAckProbeAndClaimUseTheUntoldIndex(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace.jsonl")
	t.Setenv(SQLTraceEnv, trace)
	st := setupTestStore(t)
	ctx := context.Background()
	const wf = "wf-ack-plan"
	now := time.Now().Truncate(time.Second)
	// 造一些别的行：没有确认的重点通知、普通通知、别的工作流，让规划器面对的是一张不空的表
	for i := 0; i < 6; i++ {
		newTitledKeyNotice(t, st, wf, "待确认"+string(rune('A'+i)))
		newTitledKeyNotice(t, st, "wf-ack-plan-other", "别人的"+string(rune('A'+i)))
	}
	k := newTitledKeyNotice(t, st, wf, "已确认")
	ackAt(t, st, k.ID, now.Add(-time.Minute))

	probes := []struct {
		name string
		run  func()
	}{
		{"探测 HasUntoldKeyNoticeAcks", func() {
			if !st.HasUntoldKeyNoticeAcks(ctx, wf, now) {
				t.Fatal("应探测到未告知的确认")
			}
		}},
		{"认领 ClaimKeyNoticeAcks", func() {
			if got, err := st.ClaimKeyNoticeAcks(ctx, wf, now); err != nil || len(got) != 1 {
				t.Fatalf("应认领到 1 条: %v %v", got, err)
			}
		}},
	}
	for _, p := range probes {
		sels := tableSelectsDuring(t, trace, "feedback_sessions", p.run)
		if len(sels) == 0 {
			t.Fatalf("%s：追踪里没抓到针对 feedback_sessions 的 SELECT", p.name)
		}
		var used bool
		for _, s := range sels {
			plan := planOf(t, st, s)
			for _, d := range plan {
				if isFullScan("feedback_sessions", d) {
					t.Errorf("%s：整表扫描（%q）\nSQL: %s\n计划: %s", p.name, d, s, strings.Join(plan, " | "))
				}
			}
			if planUses(plan, "idx_fs_key_ack_untold") {
				used = true
			}
		}
		if !used {
			t.Errorf("%s：没有用到部分索引 idx_fs_key_ack_untold；语句：%v", p.name, sels)
		}
	}
}

// 旧库升级：没有 ack_told_at 列与部分索引的库重新打开后自动补上；升级前就已确认的存量——窗口内的告知一次，窗口外的永远不告知。
func TestAckToldAtMigrationFromOldSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	st, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const wf = "wf-legacy-ack"
	now := time.Now().Truncate(time.Second)
	recent := newTitledKeyNotice(t, st, wf, "升级前一小时确认")
	old := newTitledKeyNotice(t, st, wf, "升级前三天确认")
	ackAt(t, st, recent.ID, now.Add(-time.Hour))
	ackAt(t, st, old.ID, now.Add(-72*time.Hour))
	for _, q := range []string{
		"DROP INDEX idx_fs_key_ack_untold",
		"ALTER TABLE feedback_sessions DROP COLUMN ack_told_at",
	} {
		if err := st.db.Exec(q).Error; err != nil {
			t.Fatalf("还原旧表结构失败（%s）: %v", q, err)
		}
	}
	sqlDB, _ := st.db.DB()
	_ = sqlDB.Close()

	st2, err := New(path) // 重新打开 = 升级
	if err != nil {
		t.Fatalf("升级失败: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	if !st2.db.Migrator().HasColumn(&model.FeedbackSession{}, "ack_told_at") {
		t.Fatal("升级后应补上列 ack_told_at")
	}
	if indexDDLInDB(t, st2, "idx_fs_key_ack_untold") == "" {
		t.Fatal("升级后应补建部分索引 idx_fs_key_ack_untold")
	}
	if row, _ := st2.GetFeedbackSession(ctx, recent.ID); row == nil || row.AckedAt == nil || row.AckToldAt != nil {
		t.Fatalf("存量行的确认时间保持、告知时间取空: %+v", row)
	}
	got, err := st2.ClaimKeyNoticeAcks(ctx, wf, now)
	if err != nil || strings.Join(claimedTitles(got), ",") != "升级前一小时确认" {
		t.Fatalf("窗口内的存量确认告知一次、窗口外的不告知: %v %v", claimedTitles(got), err)
	}
	if again, _ := st2.ClaimKeyNoticeAcks(ctx, wf, now); again != nil {
		t.Fatalf("升级后的存量也只告知一次: %v", claimedTitles(again))
	}
}
