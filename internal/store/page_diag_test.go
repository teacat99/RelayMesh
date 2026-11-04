package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 网页诊断上报（#290）：只留最近 keep 条、最新在前；缺 kind / 内容拒绝。

func TestPageDiagReports_KeepsNewestOnly(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()

	const keep = 5
	var lastID uint
	for i := 1; i <= 8; i++ {
		r := &model.PageDiagReport{Kind: "crash-suspect", Flags: "tail", UserAgent: "ua", Payload: fmt.Sprintf(`{"n":%d}`, i)}
		if err := st.AddPageDiagReport(ctx, r, keep); err != nil {
			t.Fatalf("第 %d 条: %v", i, err)
		}
		if r.ID == 0 || r.ID <= lastID {
			t.Fatalf("编号应自增: id=%d last=%d", r.ID, lastID)
		}
		lastID = r.ID
	}

	list, err := st.ListPageDiagReports(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != keep {
		t.Fatalf("应只留最近 %d 条，实际 %d 条", keep, len(list))
	}
	// 最新在前：8、7、6、5、4；1~3 已被清掉
	for i, want := range []string{`{"n":8}`, `{"n":7}`, `{"n":6}`, `{"n":5}`, `{"n":4}`} {
		if list[i].Payload != want {
			t.Fatalf("第 %d 条应是 %s，实际 %s", i, want, list[i].Payload)
		}
	}
	if list[0].ID != lastID {
		t.Fatalf("最新一条的编号应是 %d，实际 %d", lastID, list[0].ID)
	}

	// limit 只截取，不影响库里的条数
	two, err := st.ListPageDiagReports(ctx, "", 2)
	if err != nil || len(two) != 2 || two[0].Payload != `{"n":8}` {
		t.Fatalf("limit=2: %v %+v", err, two)
	}
}

func TestPageDiagReports_RejectsEmpty(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()

	if err := st.AddPageDiagReport(ctx, nil, 0); err == nil {
		t.Fatal("空上报应被拒绝")
	}
	if err := st.AddPageDiagReport(ctx, &model.PageDiagReport{Kind: " ", Payload: `{}`}, 0); err == nil {
		t.Fatal("缺 kind 应被拒绝")
	}
	if err := st.AddPageDiagReport(ctx, &model.PageDiagReport{Kind: "manual", Payload: "  "}, 0); err == nil {
		t.Fatal("缺内容应被拒绝")
	}
	list, err := st.ListPageDiagReports(ctx, "", 0)
	if err != nil || len(list) != 0 {
		t.Fatalf("被拒绝的上报不应入库: %v %+v", err, list)
	}
}

// 浏览器自报的崩溃（browser-crash）与页面自己交来的上报各留各的：一边灌满、一边清旧，都不会挤掉另一边。
func TestPageDiagReports_ClassesAreRetainedSeparately(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()

	// 先放 3 条页面自己的（keep=3），再灌 7 条浏览器自报的（keep=4）：页面的 3 条一条不少，浏览器的只剩最近 4 条
	for i := 1; i <= 3; i++ {
		if err := st.AddPageDiagReport(ctx, &model.PageDiagReport{Kind: "manual", Payload: fmt.Sprintf(`{"page":%d}`, i)}, 3); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 7; i++ {
		if err := st.AddPageDiagReport(ctx, &model.PageDiagReport{Kind: PageDiagKindBrowserCrash, Payload: fmt.Sprintf(`{"crash":%d}`, i)}, 4); err != nil {
			t.Fatal(err)
		}
	}
	pages, err := st.ListPageDiagReports(ctx, "manual", 0)
	if err != nil || len(pages) != 3 {
		t.Fatalf("灌浏览器自报不该挤掉页面自己的上报: %v %d 条", err, len(pages))
	}
	crashes, err := st.ListPageDiagReports(ctx, PageDiagKindBrowserCrash, 0)
	if err != nil || len(crashes) != 4 || crashes[0].Payload != `{"crash":7}` || crashes[3].Payload != `{"crash":4}` {
		t.Fatalf("浏览器自报应只留最近 4 条、最新在前: %v %+v", err, crashes)
	}

	// 反过来：再灌页面自己的，浏览器自报的 4 条不动；页面这一类仍按它自己的 keep 清旧（几种 kind 算同一类）
	for i := 4; i <= 6; i++ {
		kind := []string{"crash-suspect", "record", "manual"}[i%3]
		if err := st.AddPageDiagReport(ctx, &model.PageDiagReport{Kind: kind, Payload: fmt.Sprintf(`{"page":%d}`, i)}, 3); err != nil {
			t.Fatal(err)
		}
	}
	all, err := st.ListPageDiagReports(ctx, "", 0)
	if err != nil || len(all) != 3+4 {
		t.Fatalf("页面自己的 3 条 + 浏览器自报的 4 条 = 7 条，实际 %v %d 条", err, len(all))
	}
	pageOnly := 0
	for _, r := range all {
		if r.Kind != PageDiagKindBrowserCrash {
			pageOnly++
		}
	}
	if pageOnly != 3 {
		t.Fatalf("页面自己的应只剩 3 条，实际 %d", pageOnly)
	}

	// keep ≤ 0 按所在那一类的默认条数
	if PageDiagKeepFor(PageDiagKindBrowserCrash) != BrowserCrashKeep || PageDiagKeepFor("manual") != PageDiagKeep {
		t.Fatalf("默认条数应按类区分: %d %d", PageDiagKeepFor(PageDiagKindBrowserCrash), PageDiagKeepFor("manual"))
	}

	// limit 超过所在类的保留条数时按保留条数；kind 不写则两类之和
	big, err := st.ListPageDiagReports(ctx, PageDiagKindBrowserCrash, 100000)
	if err != nil || len(big) != 4 {
		t.Fatalf("limit 过大只是封顶，不改变库里条数: %v %d", err, len(big))
	}
}

// 诊断面板要的统计：两类各自的条数与最近一条的时间，以及「接收浏览器自报崩溃」开关（默认开）。
func TestPageDiagStatsAndBrowserSwitch(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()

	s, err := st.PageDiagStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.PageCount != 0 || s.BrowserCount != 0 || s.PageLastAt != nil || s.BrowserLastAt != nil || !s.BrowserReportsOn ||
		s.PageKeep != PageDiagKeep || s.BrowserKeep != BrowserCrashKeep {
		t.Fatalf("空库的统计与默认开关不对: %+v", s)
	}
	if err := st.AddPageDiagReport(ctx, &model.PageDiagReport{Kind: "manual", Payload: `{}`}, 0); err != nil {
		t.Fatal(err)
	}
	if err := st.AddPageDiagReport(ctx, &model.PageDiagReport{Kind: PageDiagKindBrowserCrash, Payload: `{}`}, 0); err != nil {
		t.Fatal(err)
	}
	if err := st.AddPageDiagReport(ctx, &model.PageDiagReport{Kind: PageDiagKindBrowserCrash, Payload: `{}`}, 0); err != nil {
		t.Fatal(err)
	}
	s, err = st.PageDiagStats(ctx)
	if err != nil || s.PageCount != 1 || s.BrowserCount != 2 || s.PageLastAt == nil || s.BrowserLastAt == nil {
		t.Fatalf("统计应分开数: %v %+v", err, s)
	}

	if err := st.SetDiagBrowserReportsEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	if on, err := st.DiagBrowserReportsEnabled(ctx); err != nil || on {
		t.Fatalf("关掉之后应读到 false: %v %v", err, on)
	}
	if err := st.SetDiagBrowserReportsEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	if on, err := st.DiagBrowserReportsEnabled(ctx); err != nil || !on {
		t.Fatalf("再打开应读到 true: %v %v", err, on)
	}
}
