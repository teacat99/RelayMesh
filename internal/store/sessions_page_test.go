package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 按工作流读会话的条数规整与游标翻页（#303）。

// seedWorkflowRows 往库里按创建顺序写 n 行：plan 里 R = 一轮汇报、N = 一条进度通知（循环使用）。
// 返回按创建顺序（旧→新）排列的会话编号。
func seedWorkflowRows(t *testing.T, st *Store, wf string, n int, plan string) []string {
	t.Helper()
	base := time.Now().Add(-time.Duration(n+1) * time.Minute)
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		row := model.FeedbackSession{
			ID:         fmt.Sprintf("sess-%s-%04d", wf, i),
			WorkflowID: wf,
			Title:      "t",
			Summary:    fmt.Sprintf("第 %d 行", i),
			Status:     "completed",
			CreatedAt:  base.Add(time.Duration(i) * time.Minute),
		}
		if plan[i%len(plan)] == 'N' {
			row.Kind = model.FeedbackKindNotice
		}
		if err := st.db.Create(&row).Error; err != nil {
			t.Fatalf("写入会话失败: %v", err)
		}
		ids = append(ids, row.ID)
	}
	return ids
}

func TestClampWorkflowSessionLimit(t *testing.T) {
	cases := []struct{ in, want int }{
		{-5, DefaultSessionsByWorkflow},
		{0, DefaultSessionsByWorkflow},
		{1, 1},
		{50, 50},
		{51, 51},
		{100, 100},
		{MaxSessionsByWorkflow, MaxSessionsByWorkflow},
		{MaxSessionsByWorkflow + 1, MaxSessionsByWorkflow},
		{100000, MaxSessionsByWorkflow},
	}
	for _, c := range cases {
		if got := clampWorkflowSessionLimit(c.in); got != c.want {
			t.Errorf("clampWorkflowSessionLimit(%d) = %d，期望 %d", c.in, got, c.want)
		}
	}
}

// 旧版把超过 50 的条数悄悄改回默认的 10：要 100 行只拿到 10 行。
func TestGetSessionsByWorkflowHonorsLargeLimits(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	seedWorkflowRows(t, st, "wf-many", 230, "R")

	for _, c := range []struct{ limit, want int }{
		{0, 10}, {7, 7}, {50, 50}, {100, 100}, {150, 150}, {MaxSessionsByWorkflow, 200}, {1000, 200},
	} {
		got, err := st.GetSessionsByWorkflow(ctx, "wf-many", c.limit)
		if err != nil || len(got) != c.want {
			t.Fatalf("GetSessionsByWorkflow(limit=%d) 应给 %d 行：%d %v", c.limit, c.want, len(got), err)
		}
	}
	// 新→旧：第一行是最新写入的
	got, _ := st.GetSessionsByWorkflow(ctx, "wf-many", 100)
	if got[0].ID != "sess-wf-many-0229" || got[99].ID != "sess-wf-many-0130" {
		t.Fatalf("应是最新的 100 行、新→旧：首 %s 末 %s", got[0].ID, got[99].ID)
	}
	// 只数汇报轮次的那个读取方式条数规整一致
	rounds, err := st.GetFeedbackRoundsByWorkflow(ctx, "wf-many", 100)
	if err != nil || len(rounds) != 100 {
		t.Fatalf("GetFeedbackRoundsByWorkflow(100) 应给 100 行：%d %v", len(rounds), err)
	}
}

func TestListWorkflowSessionsBeforePaging(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	ids := seedWorkflowRows(t, st, "wf-page", 25, "RRN")
	seedWorkflowRows(t, st, "wf-other", 5, "R")

	// 没有游标：从最新开始
	first, err := st.ListWorkflowSessionsBefore(ctx, "wf-page", "", 10, SessionsAll)
	if err != nil || len(first) != 10 || first[0].ID != ids[24] || first[9].ID != ids[15] {
		t.Fatalf("第一页应是最新的 10 行：%d %v", len(first), err)
	}
	// 游标 = 上一页最后一行：下一页不重不漏
	second, err := st.ListWorkflowSessionsBefore(ctx, "wf-page", first[9].ID, 10, SessionsAll)
	if err != nil || len(second) != 10 || second[0].ID != ids[14] || second[9].ID != ids[5] {
		t.Fatalf("第二页应接着往前 10 行：%d %v", len(second), err)
	}
	third, err := st.ListWorkflowSessionsBefore(ctx, "wf-page", second[9].ID, 10, SessionsAll)
	if err != nil || len(third) != 5 || third[0].ID != ids[4] || third[4].ID != ids[0] {
		t.Fatalf("第三页应是剩下的 5 行：%d %v", len(third), err)
	}
	end, err := st.ListWorkflowSessionsBefore(ctx, "wf-page", third[4].ID, 10, SessionsAll)
	if err != nil || len(end) != 0 {
		t.Fatalf("翻到头应是空：%d %v", len(end), err)
	}
	// 进度通知也在列表里（由调用方决定怎么展示）
	notices := 0
	for _, r := range append(append(first, second...), third...) {
		if r.Kind == model.FeedbackKindNotice {
			notices++
		}
	}
	if notices != 8 {
		t.Fatalf("25 行里 RRN 循环应有 8 条通知：%d", notices)
	}

	// 游标不存在 / 属于别的工作流：明确报错，不悄悄给空
	var appErr *AppError
	if _, err := st.ListWorkflowSessionsBefore(ctx, "wf-page", "sess-nope", 10, SessionsAll); err == nil || !errors.As(err, &appErr) || appErr.Kind != ErrInvalidInput {
		t.Fatalf("不存在的游标应是 InvalidInput：%v", err)
	}
	if _, err := st.ListWorkflowSessionsBefore(ctx, "wf-page", "sess-wf-other-0001", 10, SessionsAll); err == nil || !errors.As(err, &appErr) || appErr.Kind != ErrInvalidInput {
		t.Fatalf("别的工作流的游标应是 InvalidInput：%v", err)
	}
}

// 同一时刻创建的会话按编号倒序排，游标翻页不重复也不遗漏。
func TestListWorkflowSessionsBeforeTieBreak(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	at := time.Now().Add(-time.Hour)
	for _, id := range []string{"sess-a", "sess-b", "sess-c", "sess-d"} {
		if err := st.db.Create(&model.FeedbackSession{ID: id, WorkflowID: "wf-tie", Summary: "s", Status: "completed", CreatedAt: at}).Error; err != nil {
			t.Fatal(err)
		}
	}
	all, err := st.ListWorkflowSessionsBefore(ctx, "wf-tie", "", 10, SessionsAll)
	if err != nil || len(all) != 4 || all[0].ID != "sess-d" || all[3].ID != "sess-a" {
		t.Fatalf("同一时刻应按编号倒序：%+v %v", all, err)
	}
	var seen []string
	cursor := ""
	for {
		page, err := st.ListWorkflowSessionsBefore(ctx, "wf-tie", cursor, 1, SessionsAll)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		seen = append(seen, page[0].ID)
		cursor = page[0].ID
	}
	if fmt.Sprint(seen) != "[sess-d sess-c sess-b sess-a]" {
		t.Fatalf("一次一行翻页应不重不漏：%v", seen)
	}
}

// 按种类过滤：只要汇报轮次 / 只要进度通知，游标在过滤后的序列里照样翻页不重不漏。
func TestListWorkflowSessionsBeforeKindFilter(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	ids := seedWorkflowRows(t, st, "wf-kind", 30, "RNN") // 10 轮 + 20 通知

	rounds, err := st.ListWorkflowSessionsBefore(ctx, "wf-kind", "", 100, SessionsRounds)
	if err != nil || len(rounds) != 10 {
		t.Fatalf("只要汇报应是 10 行：%d %v", len(rounds), err)
	}
	for _, r := range rounds {
		if r.Kind == model.FeedbackKindNotice {
			t.Fatalf("只要汇报不该有通知：%s", r.ID)
		}
	}
	notices, err := st.ListWorkflowSessionsBefore(ctx, "wf-kind", "", 100, SessionsNotices)
	if err != nil || len(notices) != 20 || notices[0].ID != ids[29] {
		t.Fatalf("只要通知应是 20 行、最新的在前：%d %v", len(notices), err)
	}
	for _, n := range notices {
		if n.Kind != model.FeedbackKindNotice {
			t.Fatalf("只要通知不该有汇报：%s", n.ID)
		}
	}

	// 通知序列里翻页：每页 7 条，不重不漏
	var seen []string
	cursor := ""
	for {
		page, err := st.ListWorkflowSessionsBefore(ctx, "wf-kind", cursor, 7, SessionsNotices)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, p := range page {
			seen = append(seen, p.ID)
		}
		cursor = page[len(page)-1].ID
	}
	if len(seen) != 20 {
		t.Fatalf("三页应读完全部 20 条通知：%d", len(seen))
	}
	for i, n := range notices {
		if seen[i] != n.ID {
			t.Fatalf("翻页顺序应与一次读完一致：第 %d 条 %s ≠ %s", i, seen[i], n.ID)
		}
	}
	// 游标可以是过滤之外的行（比如一轮汇报）：取比它更早的通知
	older, err := st.ListWorkflowSessionsBefore(ctx, "wf-kind", ids[9], 100, SessionsNotices)
	if err != nil || len(older) != 6 { // 行 0..8 里通知是 1,2,4,5,7,8
		t.Fatalf("比第 9 行更早的通知应是 6 条：%d %v", len(older), err)
	}
}

func TestCountWorkflowSessionsBefore(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	ids := seedWorkflowRows(t, st, "wf-count", 12, "RNN") // 行 0..11：R N N R N N R N N R N N → 4 轮 + 8 通知

	rounds, notices, err := st.CountWorkflowSessionsBefore(ctx, "wf-count", "")
	if err != nil || rounds != 4 || notices != 8 {
		t.Fatalf("整个工作流应是 4 轮 + 8 通知：%d %d %v", rounds, notices, err)
	}
	// 比第 6 行（一轮）更早的：行 0..5 = R N N R N N → 2 轮 + 4 通知
	rounds, notices, err = st.CountWorkflowSessionsBefore(ctx, "wf-count", ids[6])
	if err != nil || rounds != 2 || notices != 4 {
		t.Fatalf("游标之前应是 2 轮 + 4 通知：%d %d %v", rounds, notices, err)
	}
	// 最老的一行之前什么都没有
	rounds, notices, err = st.CountWorkflowSessionsBefore(ctx, "wf-count", ids[0])
	if err != nil || rounds != 0 || notices != 0 {
		t.Fatalf("最老一行之前应是 0：%d %d %v", rounds, notices, err)
	}
	// 别的工作流不受影响；游标错误同样报错
	if rounds, notices, _ := st.CountWorkflowSessionsBefore(ctx, "wf-empty", ""); rounds != 0 || notices != 0 {
		t.Fatalf("没有会话的工作流应是 0：%d %d", rounds, notices)
	}
	if _, _, err := st.CountWorkflowSessionsBefore(ctx, "wf-count", "sess-nope"); err == nil {
		t.Fatal("不存在的游标应报错")
	}
}
