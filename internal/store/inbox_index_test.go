package store

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 「收件箱热点计数必须走部分索引」的守卫（#346 生产卡顿排查）。
//
// 背景：queued_feedbacks 的行带正文（几 KB 一行），最大的工作流有 4 千多行 / 12 MB。hook 每次上报、每条 MCP 回执头都要数
// 「待告知撤回」「待读追加」，会话列表的分支徽标要数「分支待读」；这些行几乎总是 0 条，但老索引只有 workflow_id 一级，
// 数一次就把该工作流历史上的每一行都读出来逐行判断（实测 15 ms → 部分索引 0.03 ms；生产机页缓存常被挤掉时是读盘）。
// 库又是单连接，这一条慢查询会堵住后面所有请求，这就是「访问很卡」的主因之一。
//
// 这里把三个部分索引钉住：谁以后改了查询（比如不再原样带 status 字面量）、删了索引、或者新增了一个 workflow_id 开头的索引
// 抢走了平局，这里会先红。索引都是纯新增的，旧二进制照常读写，回滚不需要动库。

// reFullScanQF 是「整表扫描 queued_feedbacks」：SCAN 后面没有 USING。
var reFullScanQF = regexp.MustCompile(`^SCAN (TABLE )?queued_feedbacks( AS \w+)?$`)

// reUsesPendingIdx 认「只含排队行」的两个部分索引：idx_qf_pending（#346）与 idx_qf_pending_ordered（#351，多一个等值列，
// 在两者都适用时 SQLite 按条件数估行数会选它），不把 idx_qf_pending_sender 算进去（\b：下划线是单词字符）。
var reUsesPendingIdx = regexp.MustCompile(`idx_qf_pending(_ordered)?\b`)

// reUsesRevokedIdx 认「只含已撤回行」的几个部分索引：idx_qf_retract_pending（#346，列是 workflow_id, retract_noticed_at）、
// idx_qf_revoked_ordered（#351，列是 workflow_id, status, created_at, id，给带 ORDER BY 的列表用）与
// idx_qf_retract_cover（#351，把计数用到的三列都放进去的覆盖索引）。它们都只含一百来行，
// 待告知撤回的计数落在哪一个都是读几页索引，不翻历史。
var reUsesRevokedIdx = regexp.MustCompile(`idx_qf_(retract_pending|revoked_ordered|retract_cover)\b`)

// qfSelectsDuring 返回 fn 执行期间 Hub 发出的、涉及 queued_feedbacks 的 SELECT（来自 SQL 追踪文件）。
func qfSelectsDuring(t *testing.T, tracePath string, fn func()) []string {
	t.Helper()
	before := len(readTraceLines(t, tracePath))
	fn()
	all := readTraceLines(t, tracePath)
	var out []string
	for _, l := range all[before:] {
		s := strings.TrimSpace(l.SQL)
		if strings.HasPrefix(strings.ToUpper(s), "SELECT") && strings.Contains(s, "queued_feedbacks") {
			out = append(out, s)
		}
	}
	return out
}

// seedQueuedForPlan 造一个「历史很长、当前几乎没有待处理」的收件箱：大量已消费的旧行 + 少量待读 / 已送达。
func seedQueuedForPlan(t *testing.T, st *Store, wf string, now time.Time) {
	t.Helper()
	body := strings.Repeat("追加指令正文 ", 200)
	for i := 0; i < 300; i++ {
		q := model.QueuedFeedback{
			WorkflowID:   wf,
			ResponseText: body,
			Status:       "consumed",
			Kind:         "append",
			CreatedAt:    now.Add(-time.Duration(i+1) * time.Hour),
		}
		if err := st.db.Create(&q).Error; err != nil {
			t.Fatalf("写入历史行失败: %v", err)
		}
	}
	// 一条待读、一条已送达未确认、一条分支待读（来自 wf-branch-1）。
	delivered := now.Add(-time.Minute)
	rows := []model.QueuedFeedback{
		{WorkflowID: wf, ResponseText: "待读", Status: "pending", Kind: "append", CreatedAt: now.Add(-2 * time.Minute)},
		{WorkflowID: wf, ResponseText: "已送达", Status: "pending", Kind: "append", DeliveredAt: &delivered, CreatedAt: now.Add(-3 * time.Minute)},
		{WorkflowID: wf, ResponseText: "分支消息", Status: "pending", Kind: model.InboxKindBranch, SenderRef: "wf-branch-1", CreatedAt: now.Add(-4 * time.Minute)},
	}
	for i := range rows {
		if err := st.db.Create(&rows[i]).Error; err != nil {
			t.Fatalf("写入待处理行失败: %v", err)
		}
	}
}

func TestQueuedFeedbackPartialIndexesExist(t *testing.T) {
	st := setupTestStore(t)
	for _, name := range []string{"idx_qf_retract_pending", "idx_qf_pending_sender", "idx_qf_pending"} {
		var ddl string
		if err := st.db.Raw("SELECT COALESCE(sql, '') FROM sqlite_master WHERE type = 'index' AND name = ?", name).Scan(&ddl).Error; err != nil {
			t.Fatalf("读取索引 %s 失败: %v", name, err)
		}
		if ddl == "" {
			t.Errorf("queued_feedbacks 缺少索引 %s", name)
			continue
		}
		if !strings.Contains(strings.ToUpper(ddl), " WHERE ") {
			t.Errorf("索引 %s 应是部分索引（带 WHERE）：%s", name, ddl)
		}
	}
}

// 收件箱概况 / hook 提醒 / 分支待读计数发出的 SELECT：必须走各自的部分索引，且不能整表扫描。
func TestInboxHotQueriesUsePartialIndexes(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace.jsonl")
	t.Setenv(SQLTraceEnv, trace)
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	const wf = "wf-qf-main"
	seedQueuedForPlan(t, st, wf, now)

	sels := qfSelectsDuring(t, trace, func() {
		sum, err := st.InboxSummary(ctx, wf, now)
		if err != nil {
			t.Fatal(err)
		}
		if sum.Unread != 2 || sum.Delivered != 1 || sum.RetractNotices != 0 {
			t.Fatalf("概况不对（索引不该改变结果）: %+v", sum)
		}
		if _, err := st.InboxPeek(ctx, wf, true, now); err != nil {
			t.Fatal(err)
		}
		briefs := st.BranchBriefs(ctx, []model.WorkflowBranch{{ParentWorkflowID: wf, BranchWorkflowID: "wf-branch-1"}})
		if len(briefs) != 1 || briefs[0].UnreadToMain != 1 {
			t.Fatalf("分支待读数不对（索引不该改变结果）: %+v", briefs)
		}
	})
	if len(sels) == 0 {
		t.Fatal("追踪里没抓到针对 queued_feedbacks 的 SELECT（追踪开关失效？）")
	}

	var sawRetract, sawSender, sawUnread bool
	for _, s := range sels {
		plan := planOf(t, st, s)
		joined := strings.Join(plan, " | ")
		for _, d := range plan {
			if reFullScanQF.MatchString(d) {
				t.Errorf("整表扫描（%q）\nSQL: %s\n计划: %s", d, s, joined)
			}
		}
		switch {
		case strings.Contains(s, "retract_noticed_at IS NULL"):
			sawRetract = true
			if !reUsesRevokedIdx.MatchString(joined) {
				t.Errorf("待告知撤回的计数 / 列表没走只含已撤回行的部分索引（idx_qf_retract_pending / idx_qf_revoked_ordered）\nSQL: %s\n计划: %s", s, joined)
			}
		case strings.Contains(s, "sender_ref") && strings.Contains(strings.ToLower(s), "count(*)"):
			sawSender = true
			if !strings.Contains(joined, "idx_qf_pending_sender") {
				t.Errorf("分支待读计数没走 idx_qf_pending_sender\nSQL: %s\n计划: %s", s, joined)
			}
		case strings.Contains(s, "status = 'pending' AND delivered_at IS NULL AND created_at >="):
			sawUnread = true
			if !reUsesPendingIdx.MatchString(joined) {
				t.Errorf("未读列表没走 idx_qf_pending\nSQL: %s\n计划: %s", s, joined)
			}
		}
	}
	if !sawRetract || !sawSender || !sawUnread {
		t.Fatalf("没抓全三类查询（撤回=%v 分支待读=%v 未读列表=%v）；抓到的 SELECT:\n%s", sawRetract, sawSender, sawUnread, strings.Join(sels, "\n"))
	}
}

// 对照组：把三个部分索引删掉，同样的查询要退回 idx_qf_wf_created 之类的 workflow_id 级索引
// ——证明上面的判据不是空转，也留一份「没有部分索引时计划长什么样」的记录。
func TestInboxHotQueriesWithoutPartialIndexes_FallBack(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace.jsonl")
	t.Setenv(SQLTraceEnv, trace)
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	const wf = "wf-qf-main"
	seedQueuedForPlan(t, st, wf, now)
	for _, name := range []string{"idx_qf_retract_pending", "idx_qf_pending_sender", "idx_qf_pending"} {
		if err := st.db.Exec("DROP INDEX IF EXISTS " + name).Error; err != nil {
			t.Fatalf("删除索引 %s 失败: %v", name, err)
		}
	}
	sels := qfSelectsDuring(t, trace, func() {
		if _, err := st.InboxSummary(ctx, wf, now); err != nil {
			t.Fatal(err)
		}
	})
	var usedPartial bool
	for _, s := range sels {
		if strings.Contains(strings.Join(planOf(t, st, s), " | "), "idx_qf_retract_pending") {
			usedPartial = true
		}
	}
	if usedPartial {
		t.Fatal("索引已删，计划里不该再出现 idx_qf_retract_pending")
	}
	if len(sels) == 0 {
		t.Fatal("没抓到 SELECT")
	}
}

// 稳定性：这三个索引的选择不能依赖「谁最新建」。反复新建一遍库（GORM 建索引的顺序是随机的），计划都得一致。
func TestInboxPartialIndexChoiceIsOrderIndependent(t *testing.T) {
	for i := 0; i < 8; i++ {
		t.Run(fmt.Sprintf("round-%d", i), func(t *testing.T) {
			st := setupTestStore(t)
			// 再加一个「更新的、只以 workflow_id 开头」的竞争索引，模拟以后有人随手加索引。
			if err := st.db.Exec("CREATE INDEX idx_qf_zz_competitor ON queued_feedbacks(workflow_id, origin_ref)").Error; err != nil {
				t.Fatal(err)
			}
			sql := "SELECT count(*) FROM `queued_feedbacks` WHERE workflow_id = 'wf-x' AND status = 'revoked' AND (delivered_at IS NOT NULL OR retracted_at IS NOT NULL) AND retract_noticed_at IS NULL"
			if plan := strings.Join(planOf(t, st, sql), " | "); !reUsesRevokedIdx.MatchString(plan) {
				t.Errorf("有竞争索引时，待告知撤回计数不再走部分索引: %s", plan)
			}
			sql = "SELECT id FROM `queued_feedbacks` WHERE workflow_id = 'wf-x' AND status = 'pending' AND delivered_at IS NULL AND created_at >= '2026-01-01' ORDER BY created_at ASC, id ASC"
			if plan := strings.Join(planOf(t, st, sql), " | "); !reUsesPendingIdx.MatchString(plan) {
				t.Errorf("有竞争索引时，未读列表不再走部分索引: %s", plan)
			}
		})
	}
}
