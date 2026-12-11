package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 生产读盘治理（#351）：收件箱、聊天流与任务摘要里「每条 hook / 每次打开页面都要跑」的语句，
// 绝不能再把一个工作流的整段历史逐行翻一遍。生产库里 queued_feedbacks 的行 97% 是分支消息、群聊 @、确认项答复这类系统投递行，
// 一个工作流有 9 千多行，每行几 KB；历史只增不减，翻整段历史的语句成本随时间线性变大，是生产读盘的最大来源。
//
// 守卫的办法与 inbox_index_test.go 一致：跑真实的 Store 方法，从 SQL 追踪里取出它发的 SELECT，逐条 EXPLAIN。
// 判据是「计划里不能出现按工作流翻整段历史的两个索引」，而不是「必须用某个索引」，这样以后换更好的索引也不会误报；
// 同时对几类关键语句钉死它该走哪个索引（谁改了写法、删了索引、或加了个把平局抢走的新索引，这里先红）。

// historyWalkIndexes 是「按工作流顺着创建时间翻整段历史」的两个通用索引：热点语句的计划里出现它们，就说明在翻历史。
var historyWalkIndexes = []string{"idx_qf_wf_created", "idx_queued_feedbacks_workflow_id"}

// seedHistoryMix 造一个和生产同形的收件箱：大量已读走的系统投递行 + 少量人工追加 + 少量排队 / 已送达 / 过期 / 撤回。
func seedHistoryMix(t *testing.T, st *Store, wf string, now time.Time) {
	t.Helper()
	mk := func(q model.QueuedFeedback) {
		t.Helper()
		if err := st.db.Create(&q).Error; err != nil {
			t.Fatalf("写入收件箱行失败: %v", err)
		}
	}
	// 历史：系统投递行占绝大多数（分支消息、群聊 @、确认项答复），都已被读走。
	for i := 0; i < 240; i++ {
		kind := []string{model.InboxKindBranch, model.InboxKindChatMention, model.InboxKindAnswer}[i%3]
		mk(model.QueuedFeedback{
			WorkflowID: wf, Status: "consumed", Kind: kind, DeliveredVia: "hook",
			ResponseText: "系统投递", CreatedAt: now.Add(-time.Duration(i+10) * time.Hour),
		})
	}
	// 人工追加：经 hook / 回执 / 工具读走的，以及被「秒回」并走的。
	for i := 0; i < 30; i++ {
		via := []string{"hook", "receipt", "tool", "feedback"}[i%4]
		mk(model.QueuedFeedback{
			WorkflowID: wf, Status: "consumed", Kind: "append", DeliveredVia: via, OriginRef: "s:sess-" + fmt.Sprint(i),
			ResponseText: "人工追加", CreatedAt: now.Add(-time.Duration(i+1) * 90 * time.Minute),
		})
	}
	delivered := now.Add(-time.Minute)
	mk(model.QueuedFeedback{WorkflowID: wf, Status: "pending", Kind: "append", ResponseText: "待读", CreatedAt: now.Add(-2 * time.Minute)})
	mk(model.QueuedFeedback{WorkflowID: wf, Status: "pending", Kind: "append", ResponseText: "已送达未确认", DeliveredAt: &delivered, CreatedAt: now.Add(-3 * time.Minute)})
	mk(model.QueuedFeedback{WorkflowID: wf, Status: "pending", Kind: model.InboxKindBranch, SenderRef: "wf-branch-1", ResponseText: "分支待读", CreatedAt: now.Add(-4 * time.Minute)})
	mk(model.QueuedFeedback{WorkflowID: wf, Status: "expired", Kind: "append", ResponseText: "过期", CreatedAt: now.Add(-10 * 24 * time.Hour)})
	mk(model.QueuedFeedback{WorkflowID: wf, Status: "revoked", Kind: "append", ResponseText: "撤回", DeliveredAt: &delivered, CreatedAt: now.Add(-5 * time.Minute)})
}

func TestInboxHotStatementsNeverWalkWorkflowHistory(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace.jsonl")
	t.Setenv(SQLTraceEnv, trace)
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	const wf = "wf-qf-history"
	seedHistoryMix(t, st, wf, now)

	probes := []struct {
		name string
		run  func() error
	}{
		{"收件箱概况 InboxSummary", func() error { _, err := st.InboxSummary(ctx, wf, now); return err }},
		{"hook 提醒 InboxPeek", func() error { _, err := st.InboxPeek(ctx, wf, true, now); return err }},
		{"收件箱列表 ListInboxItems", func() error { _, err := st.ListInboxItems(ctx, wf); return err }},
		{"聊天流追加 StreamInbox", func() error {
			_, err := st.StreamInbox(ctx, wf, StreamRange{Dir: StreamOlder, Limit: 20})
			return err
		}},
		{"撤回记录 StreamRetractions", func() error {
			_, err := st.StreamRetractions(ctx, wf, StreamRange{Dir: StreamOlder, Limit: 20})
			return err
		}},
		{"撤回历史 ListRetractionEvents", func() error { _, err := st.ListRetractionEvents(ctx, wf); return err }},
		// InboxRead 会改状态（把排队行标成已送达），放最后。
		{"读取收件箱 InboxRead", func() error { _, err := st.InboxRead(ctx, wf, InboxReadOptions{}, now); return err }},
	}

	var sawVisible, sawPendingOnly bool
	for _, p := range probes {
		sels := qfSelectsDuring(t, trace, func() {
			if err := p.run(); err != nil {
				t.Fatalf("%s: %v", p.name, err)
			}
		})
		if len(sels) == 0 {
			t.Fatalf("%s：追踪里没抓到针对 queued_feedbacks 的 SELECT", p.name)
		}
		for _, s := range sels {
			plan := planOf(t, st, s)
			joined := strings.Join(plan, " | ")
			for _, d := range plan {
				if reFullScanQF.MatchString(d) {
					t.Errorf("%s：整表扫描（%q）\nSQL: %s\n计划: %s", p.name, d, s, joined)
				}
			}
			for _, bad := range historyWalkIndexes {
				if planUses(plan, bad) {
					t.Errorf("%s：计划在按工作流翻整段历史（用到 %s）\nSQL: %s\n计划: %s", p.name, bad, s, joined)
				}
			}
			switch {
			case strings.Contains(s, "kind NOT IN ('answer','chat_mention','branch')") && !strings.Contains(s, "status = 'revoked'"):
				// 收件箱列表 / 聊天流 / 秒回并入：只读人工追加（idx_qf_visible）。
				if strings.Contains(s, "delivered_via IN ('hook','receipt','tool')") {
					sawVisible = true
					if !planUses(plan, "idx_qf_visible") {
						t.Errorf("%s：人工追加的列表没走 idx_qf_visible\nSQL: %s\n计划: %s", p.name, s, joined)
					}
				}
			case strings.Contains(s, "status = 'pending'") && !strings.Contains(s, "status = 'revoked'") && strings.Contains(s, "ORDER BY created_at ASC"):
				// 排队行的整体列表：必须落在只含排队行的部分索引上。
				sawPendingOnly = true
				if !planUses(plan, "idx_qf_pending_ordered") {
					t.Errorf("%s：排队行列表没走 idx_qf_pending_ordered\nSQL: %s\n计划: %s", p.name, s, joined)
				}
			}
		}
	}
	if !sawVisible || !sawPendingOnly {
		t.Fatalf("没抓全关键语句（人工追加列表=%v 排队行列表=%v）", sawVisible, sawPendingOnly)
	}
}

// 「已送达未确认」计数（每条 hook 一次，占生产逻辑读的 30%）：之前输给 idx_qf_wf_created，要翻 1～6 MB 的行。
// 单独钉死：它必须落在只含排队行的部分索引上。
func TestInboxDeliveredCountUsesPendingPartialIndex(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace.jsonl")
	t.Setenv(SQLTraceEnv, trace)
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	const wf = "wf-qf-delivered"
	seedHistoryMix(t, st, wf, now)

	var found bool
	for _, s := range qfSelectsDuring(t, trace, func() {
		sum, err := st.InboxSummary(ctx, wf, now)
		if err != nil {
			t.Fatal(err)
		}
		if sum.Delivered != 1 {
			t.Fatalf("已送达未确认计数不对: %+v", sum)
		}
	}) {
		if !strings.Contains(s, "delivered_at IS NOT NULL") || !strings.Contains(strings.ToLower(s), "count(*)") || strings.Contains(s, "retract_noticed_at") {
			continue
		}
		found = true
		plan := planOf(t, st, s)
		if !planUses(plan, "idx_qf_pending_ordered") && !planUses(plan, "idx_qf_pending") {
			t.Errorf("已送达未确认计数没走排队行的部分索引\nSQL: %s\n计划: %s", s, strings.Join(plan, " | "))
		}
	}
	if !found {
		t.Fatal("没抓到已送达未确认的计数语句")
	}
}

// 「待告知撤回」计数（InboxSummary 里每条 hook 一次）：必须是覆盖索引——有撤回历史的工作流，回表要翻几百 KB。
func TestRetractPendingCountIsCoveringIndexOnly(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace.jsonl")
	t.Setenv(SQLTraceEnv, trace)
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	const wf = "wf-qf-retract"
	seedHistoryMix(t, st, wf, now)

	var found bool
	for _, s := range qfSelectsDuring(t, trace, func() {
		sum, err := st.InboxSummary(ctx, wf, now)
		if err != nil {
			t.Fatal(err)
		}
		if sum.RetractNotices != 1 {
			t.Fatalf("待告知撤回计数不对（索引不该改变结果）: %+v", sum)
		}
	}) {
		if !strings.Contains(s, "retract_noticed_at IS NULL") || !strings.Contains(strings.ToLower(s), "count(*)") {
			continue
		}
		found = true
		if joined := strings.Join(planOf(t, st, s), " | "); !strings.Contains(joined, "COVERING INDEX idx_qf_retract_cover") {
			t.Errorf("待告知撤回计数没走覆盖索引 idx_qf_retract_cover\nSQL: %s\n计划: %s", s, joined)
		}
	}
	if !found {
		t.Fatal("没抓到待告知撤回的计数语句")
	}
}

// 对照组：把新加的两个部分索引删掉，同样的语句要退回按工作流翻历史的索引——
// 证明上面的判据不是空转，也留一份「没有它们时计划长什么样」的记录。
func TestInboxHotStatementsFallBackWithoutNewIndexes(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace.jsonl")
	t.Setenv(SQLTraceEnv, trace)
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	const wf = "wf-qf-fallback"
	seedHistoryMix(t, st, wf, now)
	for _, name := range []string{"idx_qf_visible", "idx_qf_pending_ordered"} {
		if err := st.db.Exec("DROP INDEX IF EXISTS " + name).Error; err != nil {
			t.Fatalf("删除索引 %s 失败: %v", name, err)
		}
	}
	var walked bool
	for _, s := range qfSelectsDuring(t, trace, func() {
		if _, err := st.ListInboxItems(ctx, wf); err != nil {
			t.Fatal(err)
		}
	}) {
		plan := planOf(t, st, s)
		for _, bad := range historyWalkIndexes {
			if planUses(plan, bad) {
				walked = true
			}
		}
	}
	if !walked {
		t.Fatal("索引已删，收件箱列表的计划应该退回按工作流翻历史的索引（若不再如此，上面的判据需要重新审视）")
	}
}

// 任务摘要（回执头与每条 hook 都要数一次、列一次）：收尾门、各状态计数都走覆盖索引，不翻带大段描述的任务行。
func TestGateAndTaskDigestStatementsUseAttentionIndex(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace.jsonl")
	t.Setenv(SQLTraceEnv, trace)
	st := setupTestStore(t)
	ctx := context.Background()
	const wf = "wf-gate-plan"
	putGateTask(t, st, wf, 1, "todo", "", "", "")
	putGateTask(t, st, wf, 2, "doing", "", "", "")
	putGateTask(t, st, wf, 3, "review", "", "", "")
	putGateTask(t, st, wf, 4, "done", "", "", "")
	putGateTask(t, st, "other", 5, "doing", wf, "other", model.WorkClaimAccepted)

	sels := tableSelectsDuring(t, trace, "work_items", func() {
		tasks, total, _ := st.gateTasks(ctx, wf, 20)
		if total != 4 || len(tasks) != 4 {
			t.Fatalf("收尾门口径不对: total=%d tasks=%d", total, len(tasks))
		}
		counts, err := st.openTaskCounts(ctx, wf)
		if err != nil {
			t.Fatal(err)
		}
		if counts.Todo != 1 || counts.Doing != 2 || counts.Review != 1 {
			t.Fatalf("各状态计数不对（索引不该改变结果）: %+v", counts)
		}
	})
	if len(sels) < 3 {
		t.Fatalf("应抓到收尾门的计数 / 列表与各状态计数三条语句，实际 %d 条: %v", len(sels), sels)
	}
	for _, s := range sels {
		plan := planOf(t, st, s)
		joined := strings.Join(plan, " | ")
		if !strings.Contains(joined, "COVERING INDEX idx_wi_attention") {
			t.Errorf("任务摘要语句没走覆盖索引 idx_wi_attention\nSQL: %s\n计划: %s", s, joined)
		}
		for _, d := range plan {
			if isFullScan("work_items", d) {
				t.Errorf("整表扫描（%q）\nSQL: %s", d, s)
			}
		}
	}
}
