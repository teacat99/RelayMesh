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

// 任务计划字段（#330 R2）：截止时间 / 不早于 / 前置。解析、校验、派生状态、静默更新、权限、旧库升级。

func TestParseWorkTime(t *testing.T) {
	loc := time.Local
	cases := []struct {
		name     string
		raw      string
		endOfDay bool
		want     time.Time // 零值 = 期望 nil（清除）
		wantErr  string
	}{
		{"空白 = 清除", "   ", true, time.Time{}, ""},
		{"RFC3339 带时区", "2026-11-12T18:00:00+08:00", true, time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC), ""},
		{"RFC3339 UTC", "2026-11-12T18:00:00Z", false, time.Date(2026, 11, 12, 18, 0, 0, 0, time.UTC), ""},
		{"RFC3339 小数秒截到秒", "2026-11-12T18:00:00.789+08:00", true, time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC), ""},
		{"本地：空格 + 分钟", "2026-11-12 18:30", true, time.Date(2026, 11, 12, 18, 30, 0, 0, loc), ""},
		{"本地：T + 分钟", "2026-11-12T18:30", true, time.Date(2026, 11, 12, 18, 30, 0, 0, loc), ""},
		{"本地：带秒", "2026-11-12 18:30:45", false, time.Date(2026, 11, 12, 18, 30, 45, 0, loc), ""},
		{"只写日期：截止取当天末", "2026-11-12", true, time.Date(2026, 11, 12, 23, 59, 59, 0, loc), ""},
		{"只写日期：不早于取当天初", "2026-11-12", false, time.Date(2026, 11, 12, 0, 0, 0, 0, loc), ""},
		{"带时间的写法不受 endOfDay 影响", "2026-11-12 09:00", true, time.Date(2026, 11, 12, 9, 0, 0, 0, loc), ""},
		{"写法不对", "下周五", true, time.Time{}, "写法不对"},
		{"年份太小", "1999-12-31", true, time.Time{}, "超出合理范围"},
		{"年份太大", "2101-01-01", false, time.Time{}, "超出合理范围"},
	}
	for _, c := range cases {
		got, err := ParseWorkTime("截止时间", c.raw, c.endOfDay)
		if c.wantErr != "" {
			wantInvalid(t, err, c.wantErr)
			continue
		}
		if err != nil {
			t.Fatalf("%s: 不应报错: %v", c.name, err)
		}
		if c.want.IsZero() {
			if got != nil {
				t.Fatalf("%s: 应得到 nil，得到 %v", c.name, got)
			}
			continue
		}
		if got == nil || !got.Equal(c.want) {
			t.Fatalf("%s: 想要 %v，得到 %v", c.name, c.want, got)
		}
		if got.Location() != time.UTC || got.Nanosecond() != 0 {
			t.Fatalf("%s: 应统一成 UTC 且精确到秒: %v", c.name, got)
		}
	}
}

func TestNormalizeWorkBlockers(t *testing.T) {
	got, err := NormalizeWorkBlockers([]string{" 12 ", "#12", "q23", "Q23", "", "#7"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"#12", "Q23", "#7"}; !sameStrings(got, want) {
		t.Fatalf("应规整成规范写法、去重并保持顺序: %v", got)
	}
	if got, err := NormalizeWorkBlockers(nil); err != nil || len(got) != 0 {
		t.Fatalf("空清单应得到空: %v %v", got, err)
	}
	for _, bad := range []string{"abc", "Q#1", "#0", "#-3", "#12abc", "1234567890123"} {
		_, err := NormalizeWorkBlockers([]string{bad})
		wantInvalid(t, err, "写法不对")
	}
	many := make([]string, 0, model.WorkBlockedByMax+1)
	for i := 1; i <= model.WorkBlockedByMax+1; i++ {
		many = append(many, fmt.Sprintf("#%d", i))
	}
	_, err = NormalizeWorkBlockers(many)
	wantInvalid(t, err, "最多")
	// 重复的不占名额：11 条里有 1 条重复就刚好 10 个。
	if got, err := NormalizeWorkBlockers(append(many[:model.WorkBlockedByMax:model.WorkBlockedByMax], "#1")); err != nil || len(got) != model.WorkBlockedByMax {
		t.Fatalf("重复项不应占名额: %v %v", got, err)
	}
}

// 创建 + 读出：派生状态跟着前置的完成、确认项的答复实时变化；列表与单条口径一致。
func TestWorkScheduleCreateAndDerive(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now()
	rfc := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	create := func(title string, mut func(*WorkItemInput)) *model.WorkItem {
		return mustCreateWork(t, st, "w", title, mut)
	}
	fresh := func(id uint) *model.WorkItem {
		t.Helper()
		got, err := st.GetWorkItem(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	pre := create("前置任务", nil) // #1
	ask := newAsk(t, st, "w", "要不要重构")
	if ask.Seq != 1 {
		t.Fatalf("测试前提：确认项应是 Q1: %d", ask.Seq)
	}

	it := create("被阻塞的", func(in *WorkItemInput) {
		in.DueAt = rfc(2 * time.Hour)
		in.NotBefore = rfc(-time.Hour)
		in.BlockedBy = []string{"1", "q1"}
	})
	got := fresh(it.ID)
	if got.DueAt == nil || got.NotBefore == nil || !sameStrings(got.BlockedBy, []string{"#1", "Q1"}) {
		t.Fatalf("计划字段应原样落库（前置规整）: due=%v nb=%v blocked=%v", got.DueAt, got.NotBefore, got.BlockedBy)
	}
	if got.DueState != model.WorkDueSoon || got.DueInSec == nil || *got.DueInSec <= 7000 || *got.DueInSec > 7200 {
		t.Fatalf("2 小时后截止应是「临近」且剩余约 7200 秒: state=%q left=%v", got.DueState, got.DueInSec)
	}
	if got.Waiting || got.Ready || !sameStrings(got.BlockedOn, []string{"#1", "Q1"}) {
		t.Fatalf("两个前置都没满足：不等待、不可开工、被 #1 与 Q1 阻塞: waiting=%v ready=%v on=%v", got.Waiting, got.Ready, got.BlockedOn)
	}

	// 前置任务完成 → 只剩 Q1。
	mustUpdate(t, st, pre.ID, WorkItemPatch{State: sp(model.WorkStateDone), Conclusion: sp("做完了")}, human)
	if got = fresh(it.ID); !sameStrings(got.BlockedOn, []string{"Q1"}) || got.Ready {
		t.Fatalf("前置任务完成后应只剩 Q1: on=%v ready=%v", got.BlockedOn, got.Ready)
	}
	// 确认项答复 → 全部满足，todo 状态的任务变成「可开工」。
	if _, err := st.AnswerConfirmItem(ctx, "w", "Q1", ConfirmAnswerInput{OptionIDs: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	if got = fresh(it.ID); len(got.BlockedOn) != 0 || !got.Ready {
		t.Fatalf("前置全部满足且仍是待办应可开工: on=%v ready=%v", got.BlockedOn, got.Ready)
	}
	// 开工后不再提示「可开工」，但截止状态仍在。
	mustUpdate(t, st, it.ID, WorkItemPatch{State: sp(model.WorkStateDoing)}, human)
	if got = fresh(it.ID); got.Ready || got.DueState != model.WorkDueSoon {
		t.Fatalf("进行中不应再是可开工，临近仍在: ready=%v due=%q", got.Ready, got.DueState)
	}

	// 逾期、远期、等到点、搁置的前置。
	overdue := create("逾期的", func(in *WorkItemInput) { in.DueAt = rfc(-time.Hour) })
	far := create("远期的", func(in *WorkItemInput) { in.DueAt = "2030-01-01" })
	waiting := create("等到点的", func(in *WorkItemInput) { in.NotBefore = rfc(3 * time.Hour) })
	pre2 := create("会被搁置的前置", nil)
	behindShelved := create("等搁置任务的", func(in *WorkItemInput) { in.BlockedBy = []string{fmt.Sprintf("#%d", pre2.Seq)} })
	mustUpdate(t, st, pre2.ID, WorkItemPatch{State: sp(model.WorkStateShelved), Conclusion: sp("先不做"), ResumeWhen: sp("等排期")}, human)

	if g := fresh(overdue.ID); g.DueState != model.WorkDueOverdue || g.DueInSec == nil || *g.DueInSec >= -3500 {
		t.Fatalf("逾期: state=%q left=%v", g.DueState, g.DueInSec)
	}
	if g := fresh(far.ID); g.DueState != "" || g.DueInSec == nil || *g.DueInSec <= 0 {
		t.Fatalf("远期: 没有状态标签但有剩余时间: state=%q left=%v", g.DueState, g.DueInSec)
	}
	if g := fresh(far.ID); g.DueAt == nil || !g.DueAt.Equal(time.Date(2030, 1, 1, 23, 59, 59, 0, time.Local)) {
		t.Fatalf("只写日期的截止应取当天 23:59:59（Hub 本地时区）: %v", g.DueAt)
	}
	if g := fresh(waiting.ID); !g.Waiting || g.Ready || len(g.BlockedOn) != 0 {
		t.Fatalf("没到「不早于」应是等待、不可开工: waiting=%v ready=%v", g.Waiting, g.Ready)
	}
	if g := fresh(behindShelved.ID); !sameStrings(g.BlockedOn, []string{fmt.Sprintf("#%d", pre2.Seq)}) || g.Ready {
		t.Fatalf("前置被搁置仍算没满足: on=%v ready=%v", g.BlockedOn, g.Ready)
	}

	// 已关闭的任务不带派生标志（再逾期也没意义）。
	mustUpdate(t, st, overdue.ID, WorkItemPatch{State: sp(model.WorkStateDone), Conclusion: sp("补做了")}, human)
	if g := fresh(overdue.ID); g.DueState != "" || g.DueInSec != nil || g.Waiting || g.Ready || len(g.BlockedOn) != 0 {
		t.Fatalf("完成的任务不应有派生标志: %+v", g)
	}

	// 悬空引用（前置被删）不拦着：直接改库模拟。
	if err := st.db.Model(&model.WorkItem{}).Where("id = ?", it.ID).UpdateColumn("blocked_by", model.StringArray{"#99", "Q77"}).Error; err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, st, it.ID, WorkItemPatch{State: sp(model.WorkStateTodo)}, human)
	if g := fresh(it.ID); len(g.BlockedOn) != 0 || !g.Ready {
		t.Fatalf("不存在的前置不应拦着: on=%v ready=%v", g.BlockedOn, g.Ready)
	}

	// 列表（批量）口径与单条一致。
	list, err := st.ListWorkItems(ctx, WorkItemFilter{WorkflowID: "w", States: []string{"todo", "user_review", "doing", "review", "done", "shelved"}})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[uint]model.WorkItem{}
	for _, l := range list {
		byID[l.ID] = l
	}
	for _, id := range []uint{it.ID, overdue.ID, far.ID, waiting.ID, behindShelved.ID} {
		l, ok := byID[id]
		if !ok {
			t.Fatalf("列表里缺任务 %d", id)
		}
		g := fresh(id)
		if l.DueState != g.DueState || l.Waiting != g.Waiting || l.Ready != g.Ready || !sameStrings(l.BlockedOn, g.BlockedOn) || (l.DueInSec == nil) != (g.DueInSec == nil) {
			t.Fatalf("列表与单条的派生状态应一致（#%d）: list=%+v get=%+v", l.Seq, l, g)
		}
	}
}

// 计划字段是计划信息、不是进展：单独改它们不动 updated_at、不占时间线（久未更新的检测不被重置）；带 note 才算进展。
func TestWorkScheduleQuietUpdate(t *testing.T) {
	st := setupTestStore(t)
	it := mustCreateWork(t, st, "w", "改计划", nil)
	prev := mustCreateWork(t, st, "w", "前置", nil)
	before := it.UpdatedAt
	time.Sleep(8 * time.Millisecond)

	r := mustUpdate(t, st, it.ID, WorkItemPatch{DueAt: sp("2030-02-01"), NotBefore: sp("2030-01-20"), BlockedBy: ptr([]string{fmt.Sprintf("#%d", prev.Seq)})}, human)
	if !r.Changed || r.Item.DueAt == nil || r.Item.NotBefore == nil || len(r.Item.BlockedBy) != 1 {
		t.Fatalf("应报告变化并写库: %+v", r.Item)
	}
	if !r.Item.UpdatedAt.Equal(before) {
		t.Fatalf("只改计划字段不应动 updated_at: %v → %v", before, r.Item.UpdatedAt)
	}
	if len(r.Item.Updates) != 1 {
		t.Fatalf("只改计划字段不应占时间线，实际 %d 条", len(r.Item.Updates))
	}

	// 同样的值再来一次（含前置换了写法）：无变化。
	r = mustUpdate(t, st, it.ID, WorkItemPatch{DueAt: sp("2030-02-01"), NotBefore: sp("2030-01-20 00:00"), BlockedBy: ptr([]string{fmt.Sprintf("%d", prev.Seq)})}, human)
	if r.Changed {
		t.Fatal("值相同（写法不同）不算变化")
	}

	// 不传 = 保持；传空串 / 空清单 = 清除。
	r = mustUpdate(t, st, it.ID, WorkItemPatch{Title: sp("改个标题")}, human)
	if r.Item.DueAt == nil || r.Item.NotBefore == nil || len(r.Item.BlockedBy) != 1 {
		t.Fatalf("不传计划字段应保持原样: %+v", r.Item)
	}
	r = mustUpdate(t, st, it.ID, WorkItemPatch{DueAt: sp(""), NotBefore: sp(""), BlockedBy: ptr([]string{})}, human)
	if !r.Changed || r.Item.DueAt != nil || r.Item.NotBefore != nil || len(r.Item.BlockedBy) != 0 {
		t.Fatalf("空值应清除: %+v", r.Item)
	}

	// 带 note：这是一次真实的进展，刷新 updated_at 并写时间线。
	time.Sleep(8 * time.Millisecond)
	stable, _ := st.GetWorkItem(context.Background(), it.ID)
	r = mustUpdate(t, st, it.ID, WorkItemPatch{DueAt: sp("2030-03-01"), Note: "客户把期限推到了三月"}, human)
	if !r.Item.UpdatedAt.After(stable.UpdatedAt) || len(r.Item.Updates) != len(stable.Updates)+1 || !strings.Contains(r.Item.Updates[0].Text, "客户把期限推到了三月") {
		t.Fatalf("带 note 应算进展: updated=%v→%v timeline=%d→%d", stable.UpdatedAt, r.Item.UpdatedAt, len(stable.Updates), len(r.Item.Updates))
	}
}

func TestWorkScheduleValidation(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	a := mustCreateWork(t, st, "w", "A", nil) // #1
	b := mustCreateWork(t, st, "w", "B", nil) // #2
	c := mustCreateWork(t, st, "w", "C", nil) // #3
	countBefore := func() int {
		list, err := st.ListWorkItems(ctx, WorkItemFilter{WorkflowID: "w", States: []string{"todo", "doing", "done", "shelved", "review", "user_review"}})
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}

	// 时间写法与窗口。
	updateErr(t, st, a.ID, WorkItemPatch{DueAt: sp("下周五")}, human, ErrInvalidInput, "写法不对")
	updateErr(t, st, a.ID, WorkItemPatch{DueAt: sp("2030-01-10"), NotBefore: sp("2030-01-20")}, human, ErrInvalidInput, "不能晚于")
	mustUpdate(t, st, a.ID, WorkItemPatch{DueAt: sp("2030-01-10")}, human)
	updateErr(t, st, a.ID, WorkItemPatch{NotBefore: sp("2030-01-20")}, human, ErrInvalidInput, "不能晚于") // 与已有截止合起来看
	updateErr(t, st, a.ID, WorkItemPatch{DueAt: sp("2030-01-02"), NotBefore: sp("2030-01-05")}, human, ErrInvalidInput, "不能晚于")
	if g, _ := st.GetWorkItem(ctx, a.ID); g.NotBefore != nil || g.DueAt == nil || !g.DueAt.Equal(time.Date(2030, 1, 10, 23, 59, 59, 0, time.Local)) {
		t.Fatalf("被拒绝的更新不应留下半截写入: nb=%v due=%v", g.NotBefore, g.DueAt)
	}

	// 前置：自己、不存在的任务 / 确认项、写法、数量。
	updateErr(t, st, a.ID, WorkItemPatch{BlockedBy: ptr([]string{"#1"})}, human, ErrInvalidInput, "不能等自己")
	updateErr(t, st, a.ID, WorkItemPatch{BlockedBy: ptr([]string{"#99"})}, human, ErrInvalidInput, "#99")
	updateErr(t, st, a.ID, WorkItemPatch{BlockedBy: ptr([]string{"#99", "Q9", "#98"})}, human, ErrInvalidInput, "#98、#99") // 一次列全
	updateErr(t, st, a.ID, WorkItemPatch{BlockedBy: ptr([]string{"Q9"})}, human, ErrInvalidInput, "Q9")
	updateErr(t, st, a.ID, WorkItemPatch{BlockedBy: ptr([]string{"乱写"})}, human, ErrInvalidInput, "写法不对")
	// 别的工作流发的确认项不能当前置（Q 序号是各工作流自己的）。
	newAsk(t, st, "other", "别处的问题")
	updateErr(t, st, a.ID, WorkItemPatch{BlockedBy: ptr([]string{"Q1"})}, human, ErrInvalidInput, "不存在")

	// 新建时同样校验，且失败不留下任务。
	n := countBefore()
	_, err := st.CreateWorkItem(ctx, WorkItemInput{WorkflowID: "w", Title: "新", BlockedBy: []string{"#99"}}, human)
	wantInvalid(t, err, "#99")
	_, err = st.CreateWorkItem(ctx, WorkItemInput{WorkflowID: "w", Title: "新", DueAt: "坏日期"}, human)
	wantInvalid(t, err, "写法不对")
	_, err = st.CreateWorkItem(ctx, WorkItemInput{WorkflowID: "w", Title: "新", DueAt: "2030-01-01", NotBefore: "2030-02-01"}, human)
	wantInvalid(t, err, "不能晚于")
	if countBefore() != n {
		t.Fatal("校验失败不应留下任务")
	}

	// 环：2 个、3 个，错误里给出链条。
	mustUpdate(t, st, b.ID, WorkItemPatch{BlockedBy: ptr([]string{"#1"})}, human) // B 等 A
	updateErr(t, st, a.ID, WorkItemPatch{BlockedBy: ptr([]string{"#2"})}, human, ErrInvalidInput, "#1 → #2 → #1")
	mustUpdate(t, st, c.ID, WorkItemPatch{BlockedBy: ptr([]string{"#2"})}, human) // C 等 B
	updateErr(t, st, a.ID, WorkItemPatch{BlockedBy: ptr([]string{"#3"})}, human, ErrInvalidInput, "#1 → #3 → #2 → #1")
	// 非环的多重依赖仍可：A 等一个无关任务；C 同时等 A 和 B（菱形）。
	d := mustCreateWork(t, st, "w", "D", nil) // #4
	mustUpdate(t, st, a.ID, WorkItemPatch{BlockedBy: ptr([]string{"#4"})}, human)
	mustUpdate(t, st, c.ID, WorkItemPatch{BlockedBy: ptr([]string{"#2", "#1"})}, human)
	if g, _ := st.GetWorkItem(ctx, c.ID); len(g.BlockedOn) != 2 {
		t.Fatalf("菱形依赖应两个都没满足: %v", g.BlockedOn)
	}
	_ = d

	// 已经悬空的旧引用不能卡住别的修改（只对新加的查存在与环）。
	if err := st.db.Model(&model.WorkItem{}).Where("id = ?", b.ID).UpdateColumn("blocked_by", model.StringArray{"#1", "#99"}).Error; err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, st, b.ID, WorkItemPatch{DueAt: sp("2030-05-05")}, human)
	mustUpdate(t, st, b.ID, WorkItemPatch{BlockedBy: ptr([]string{"#99", "#1"})}, human) // 调整顺序也不重新校验旧引用
}

// 任务级权限：计划字段属于「任务本身的设定」，创建者 / 管理 Agent / 人能改，承接者与旁人不能（承接者用 note 说明）。
func TestWorkScheduleRoleGuard(t *testing.T) {
	st, _, _ := boardFixture(t)
	mgr := managerAs("wf-1", WorkPolicyEnforce)
	dev := agentAs("wf-2", WorkPolicyEnforce)
	owner := agentAs("wf-1", WorkPolicyEnforce)

	own := mustCreate(t, st, WorkItemInput{WorkflowID: "wf-1", Title: "创建者自己的", DueAt: "2030-01-01"}, owner)
	other := mustCreate(t, st, WorkItemInput{WorkflowID: "wf-1", Title: "可被引用的另一个"}, owner)
	mustUpdate(t, st, own.ID, WorkItemPatch{DueAt: sp("2030-01-05"), BlockedBy: ptr([]string{})}, owner)
	updateErr(t, st, own.ID, WorkItemPatch{DueAt: sp("2030-02-01")}, dev, ErrForbidden, "前置只有创建者或管理 Agent 能改")
	updateErr(t, st, own.ID, WorkItemPatch{BlockedBy: ptr([]string{fmt.Sprintf("#%d", other.Seq)})}, dev, ErrForbidden, "前置只有创建者或管理 Agent 能改")
	// 没改任何值的写入不触发判定（和别的元信息一致）。
	mustUpdate(t, st, own.ID, WorkItemPatch{DueAt: sp("2030-01-05")}, dev)

	// 指派出去的任务：承接者不能改计划，但可以用 note 说清楚，管理者与人都能改。
	given := mustCreate(t, st, WorkItemInput{WorkflowID: "wf-1", Title: "派出去的", Assignee: "wf-2"}, mgr)
	mustUpdate(t, st, given.ID, WorkItemPatch{Claim: "accept"}, dev)
	updateErr(t, st, given.ID, WorkItemPatch{DueAt: sp("2030-01-09")}, dev, ErrForbidden, "备注（note）")
	mustUpdate(t, st, given.ID, WorkItemPatch{Note: "依赖的接口还没好，建议截止顺延一周"}, dev)
	mustUpdate(t, st, given.ID, WorkItemPatch{DueAt: sp("2030-01-16")}, mgr)
	mustUpdate(t, st, given.ID, WorkItemPatch{DueAt: sp("2030-01-23")}, human)

	// audit：照常执行，记一条违规。
	res := mustUpdate(t, st, own.ID, WorkItemPatch{DueAt: sp("2030-03-03")}, agentAs("wf-2", WorkPolicyAudit))
	if !res.Changed || len(res.Violations) != 1 {
		t.Fatalf("audit 下应照常执行并记 1 条违规: changed=%v %v", res.Changed, res.Violations)
	}
}

// 旧库升级：没有三列的 work_items 重新打开后自动补列，旧行取默认值，之后能照常设置计划。
func TestWorkScheduleMigrationFromOldSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	st, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"ALTER TABLE work_items DROP COLUMN due_at",
		"ALTER TABLE work_items DROP COLUMN not_before",
		"ALTER TABLE work_items DROP COLUMN blocked_by",
		"INSERT INTO work_items (workflow_id, board_key, seq, title, kind, state, created_at, updated_at) VALUES ('legacy', 'w:legacy', 1, '老任务', 'feature', 'doing', datetime('now'), datetime('now'))",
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
	for _, col := range []string{"due_at", "not_before", "blocked_by"} {
		if !st2.db.Migrator().HasColumn(&model.WorkItem{}, col) {
			t.Fatalf("升级后应补上列 %s", col)
		}
	}
	ctx := context.Background()
	got, err := st2.GetWorkItemBySeq(ctx, "legacy", 1)
	if err != nil || got.Title != "老任务" || got.DueAt != nil || got.NotBefore != nil || len(got.BlockedBy) != 0 || got.DueState != "" || got.Ready || got.Waiting {
		t.Fatalf("旧行应取默认值: %+v err=%v", got, err)
	}
	r, err := st2.UpdateWorkItem(ctx, got.ID, WorkItemPatch{DueAt: sp("2030-06-01"), BlockedBy: ptr([]string{})}, human)
	if err != nil || !r.Changed || r.Item.DueAt == nil {
		t.Fatalf("升级后应能给旧任务设截止: %+v err=%v", r, err)
	}
}

// 追踪块用的查询：只看名下（收尾门口径）待办 / 进行中 / 验证中的任务；评审 / 完成 / 搁置的不算。
func TestScheduleWatch(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	rfc := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	create := func(title string, mut func(*WorkItemInput)) *model.WorkItem {
		return mustCreateWork(t, st, "w", title, mut)
	}

	over := create("逾期三小时", func(in *WorkItemInput) { in.DueAt = rfc(-3 * time.Hour) }) // #1
	mustUpdate(t, st, over.ID, WorkItemPatch{State: sp(model.WorkStateDoing)}, human)
	soon := create("两小时后到期", func(in *WorkItemInput) { in.DueAt = rfc(2 * time.Hour) }) // #2
	create("远期", func(in *WorkItemInput) { in.DueAt = "2030-01-01" })                   // #3
	review := create("评审中的逾期", func(in *WorkItemInput) { in.DueAt = rfc(-time.Hour) })  // #4
	mustUpdate(t, st, review.ID, WorkItemPatch{State: sp(model.WorkStateUserReview), Progress: sp("等 Q1")}, human)
	pre := create("已完成的前置", nil) // #5
	mustUpdate(t, st, pre.ID, WorkItemPatch{State: sp(model.WorkStateDone), Conclusion: sp("好了")}, human)
	ready := create("前置都满足了", func(in *WorkItemInput) { in.BlockedBy = []string{"#5"} }) // #6
	open := create("前置还没完成", nil)                                                        // #7
	create("被前置挡着", func(in *WorkItemInput) { in.BlockedBy = []string{"#7"} })           // #8
	create("没到点", func(in *WorkItemInput) { in.NotBefore = rfc(3 * time.Hour) })         // #9
	shelved := create("搁置的逾期", func(in *WorkItemInput) { in.DueAt = rfc(-time.Hour) })   // #10
	mustUpdate(t, st, shelved.ID, WorkItemPatch{State: sp(model.WorkStateShelved), Conclusion: sp("先不做"), ResumeWhen: sp("等排期")}, human)
	create("没有任何计划", nil) // #11
	_, _ = soon, open

	due, dueTotal, rdy, readyTotal := st.ScheduleWatch(ctx, "w", now, 10)
	if dueTotal != 2 || len(due) != 2 || due[0].Seq != 1 || due[1].Seq != 2 {
		t.Fatalf("应只有 #1（逾期）与 #2（临近），逾期最久在前: total=%d %+v", dueTotal, due)
	}
	if due[0].Left > -2*time.Hour-59*time.Minute || due[0].Left < -3*time.Hour-time.Second || due[1].Left != 2*time.Hour || due[0].State != model.WorkStateDoing || due[0].Title != "逾期三小时" {
		t.Fatalf("剩余时长 / 状态 / 标题不对: %+v", due)
	}
	if readyTotal != 1 || len(rdy) != 1 || rdy[0].Seq != ready.Seq || rdy[0].Title != "前置都满足了" {
		t.Fatalf("应只有 #6 可开工: total=%d %+v", readyTotal, rdy)
	}

	// 上限只限制点名个数，总数照给。
	due, dueTotal, _, _ = st.ScheduleWatch(ctx, "w", now, 1)
	if len(due) != 1 || dueTotal != 2 || due[0].Seq != 1 {
		t.Fatalf("limit=1 应只点名最紧的一个、总数仍是 2: %d %+v", dueTotal, due)
	}
	// 别的工作流（独立任务板）看不到。
	if d, dt, r, rt := st.ScheduleWatch(ctx, "w-other", now, 10); len(d)+len(r)+dt+rt != 0 {
		t.Fatalf("别的工作流不应看到: %v %v", d, r)
	}
	// 空工作流 / 非正上限：什么都没有。
	if d, dt, r, rt := st.ScheduleWatch(ctx, " ", now, 10); len(d)+len(r)+dt+rt != 0 {
		t.Fatal("空工作流应返回空")
	}
	if d, dt, r, rt := st.ScheduleWatch(ctx, "w", now, 0); len(d)+len(r)+dt+rt != 0 {
		t.Fatal("limit=0 应返回空")
	}

	// 前置任务完成后，#8 也变成可开工。
	mustUpdate(t, st, open.ID, WorkItemPatch{State: sp(model.WorkStateDone), Conclusion: sp("好了")}, human)
	if _, _, rdy, readyTotal = st.ScheduleWatch(ctx, "w", now, 10); readyTotal != 2 || rdy[0].Seq != 6 || rdy[1].Seq != 8 {
		t.Fatalf("前置完成后 #8 应也可开工（编号升序）: %d %+v", readyTotal, rdy)
	}
	// 到点之后也可开工：把时刻拨到「不早于」之后。
	if _, _, rdy, readyTotal = st.ScheduleWatch(ctx, "w", now.Add(4*time.Hour), 10); readyTotal != 3 || rdy[2].Seq != 9 {
		t.Fatalf("到点后 #9 应可开工: %d %+v", readyTotal, rdy)
	}
}

// 指派出去的任务归承接者管（与收尾门一致）：承接者看得到逾期，派发者看不到。
func TestScheduleWatchFollowsAssignee(t *testing.T) {
	st, ctx, _ := boardFixture(t)
	now := time.Now().Truncate(time.Second)
	mgr := managerAs("wf-1", WorkPolicyEnforce)
	dev := agentAs("wf-2", WorkPolicyEnforce)
	it := mustCreate(t, st, WorkItemInput{WorkflowID: "wf-1", Title: "派出去的", Assignee: "wf-2", DueAt: now.Add(-time.Hour).Format(time.RFC3339)}, mgr)
	if due, total, _, _ := st.ScheduleWatch(ctx, "wf-2", now, 5); total != 1 || len(due) != 1 || due[0].Seq != it.Seq {
		t.Fatalf("承接者应看到自己名下的逾期任务: %d %+v", total, due)
	}
	if due, total, _, _ := st.ScheduleWatch(ctx, "wf-1", now, 5); total != 0 || len(due) != 0 {
		t.Fatalf("派发者不应再看到已派出去的任务: %d %+v", total, due)
	}
	// 承接者拒绝后回到派发者手里。
	mustUpdate(t, st, it.ID, WorkItemPatch{Claim: "decline", Note: "排不开"}, dev)
	if _, total, _, _ := st.ScheduleWatch(ctx, "wf-1", now, 5); total != 1 {
		t.Fatalf("被拒绝后任务应回到派发者名下: %d", total)
	}
	if _, total, _, _ := st.ScheduleWatch(ctx, "wf-2", now, 5); total != 0 {
		t.Fatalf("拒绝后承接者不再背着它: %d", total)
	}
}
