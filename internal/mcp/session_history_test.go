package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// get_session_history 的轮数、字符预算与翻页（#303）。

// seedHistory 按 plan 往工作流里写会话（从旧到新）：R = 一轮已回复的汇报，N = 一条进度通知。
// summaryOf 给出每一行的汇报正文；返回每行的会话编号（与 plan 同序）。
func seedHistory(t *testing.T, srv *Server, wf, plan string, summaryOf func(i int) string) []string {
	t.Helper()
	ctx := context.Background()
	ids := make([]string, 0, len(plan))
	for i, ch := range plan {
		summary := summaryOf(i)
		switch ch {
		case 'R':
			s, err := srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{
				SessionID: fmt.Sprintf("s-%s-%03d", wf, i), WorkflowID: wf, ProjectDirectory: asyncTestProject, Title: fmt.Sprintf("第 %d 轮", i), Summary: summary, TimeoutSeconds: 60,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := srv.store.SubmitFeedback(ctx, store.SubmitFeedbackInput{SessionID: s.ID, ResponseText: fmt.Sprintf("回复 %d", i)}); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, s.ID)
		case 'N':
			n, err := srv.store.CreateNoticeSession(ctx, store.CreateSessionInput{WorkflowID: wf, ProjectDirectory: asyncTestProject, Title: "进度", Summary: summary})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, n.ID)
		default:
			t.Fatalf("plan 里只认 R 和 N：%q", ch)
		}
	}
	return ids
}

func shortSummary(i int) string {
	return fmt.Sprintf("## 第 %d 行的标题\n这是第 %d 行的正文。", i, i)
}

func bigSummary(runes int) func(int) string {
	return func(i int) string { return fmt.Sprintf("第 %d 行：", i) + strings.Repeat("字", runes) }
}

func historyCall(t *testing.T, srv *Server, args map[string]any) map[string]any {
	t.Helper()
	return firstJSON(t, inboxCall(t, srv, asyncCred(), "get_session_history", args))
}

func historyIDs(t *testing.T, out map[string]any) (rounds, notices []string) {
	t.Helper()
	items, _ := out["history"].([]any)
	for _, it := range items {
		m := it.(map[string]any)
		if m["kind"] == "notice" {
			notices = append(notices, m["session_id"].(string))
		} else {
			rounds = append(rounds, m["session_id"].(string))
		}
	}
	return rounds, notices
}

func keysOf(m map[string]any) string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return strings.Join(ks, ",")
}

func TestParseHistoryParams(t *testing.T) {
	ip := func(v int) *int { return &v }
	cases := []struct {
		name   string
		args   getSessionHistoryArgs
		single bool
		want   historyParams
	}{
		{"全缺省", getSessionHistoryArgs{}, false, historyParams{Rounds: 30, MaxChars: 30000, Appended: 10}},
		{"单条的字符上限更大", getSessionHistoryArgs{}, true, historyParams{Rounds: 30, MaxChars: 100000, Appended: 10}},
		{"越界按边界取", getSessionHistoryArgs{Rounds: ip(500), MaxChars: ip(10), Appended: ip(9999)}, false, historyParams{Rounds: 100, MaxChars: 2000, Appended: 200}},
		{"字符预算上限", getSessionHistoryArgs{MaxChars: ip(10_000_000)}, false, historyParams{Rounds: 30, MaxChars: 200000, Appended: 10}},
		{"0 与负数", getSessionHistoryArgs{Rounds: ip(0), MaxChars: ip(-1), Appended: ip(-3)}, false, historyParams{Rounds: 30, MaxChars: 30000, Appended: 10}},
		{"appended=0 表示不要", getSessionHistoryArgs{Appended: ip(0)}, false, historyParams{Rounds: 30, MaxChars: 30000, Appended: 0}},
		{"正常值与游标", getSessionHistoryArgs{Rounds: ip(5), MaxChars: ip(8000), Appended: ip(3), Before: "  sess-x "}, false, historyParams{Rounds: 5, MaxChars: 8000, Appended: 3, Before: "sess-x"}},
	}
	for _, c := range cases {
		if got := parseHistoryParams(c.args, c.single); got != c.want {
			t.Errorf("%s：得到 %+v，期望 %+v", c.name, got, c.want)
		}
	}
}

// 小工作流：预算根本没用到，结果与旧版一样，没有任何新增的键。
func TestHistorySmallWorkflowKeepsTheOldShape(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-small"
	ids := seedHistory(t, srv, wf, "RRR", shortSummary)

	out := historyCall(t, srv, map[string]any{"workflow_id": wf})
	if got := keysOf(out); got != "history,rounds,workflow_id" {
		t.Fatalf("没有被省略 / 截断时不该有新键：%s", got)
	}
	if out["rounds"].(float64) != 3 {
		t.Fatalf("应有 3 轮：%v", out["rounds"])
	}
	rounds, notices := historyIDs(t, out)
	if len(notices) != 0 || fmt.Sprint(rounds) != fmt.Sprint([]string{ids[2], ids[1], ids[0]}) {
		t.Fatalf("应是新→旧的 3 轮：%v", rounds)
	}
	first := out["history"].([]any)[0].(map[string]any)
	for _, k := range []string{"summary", "response_text", "user_messages", "host_name", "project_directory", "workflow_id", "updated_at"} {
		if _, ok := first[k]; !ok {
			t.Fatalf("汇报轮次应保持完整字段，缺 %s：%s", k, keysOf(first))
		}
	}
	if first["truncated"] != nil || first["compact"] != nil {
		t.Fatalf("没超预算的轮次不该带 truncated / compact：%v", first)
	}
}

// 轮数上限 + 游标翻页：两页拼起来正好是全部汇报，不重不漏；进度通知不占轮数，且只留精简的一行。
func TestHistoryRoundsLimitAndPaging(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-page"
	ids := seedHistory(t, srv, wf, strings.Repeat("RNN", 45), shortSummary) // 45 轮 + 90 条通知
	var allRounds []string
	for i, id := range ids {
		if i%3 == 0 {
			allRounds = append(allRounds, id)
		}
	}

	page1 := historyCall(t, srv, map[string]any{"workflow_id": wf})
	r1, n1 := historyIDs(t, page1)
	if len(r1) != 30 || page1["rounds"].(float64) != 30 {
		t.Fatalf("默认应列 30 轮：%d", len(r1))
	}
	if len(n1) == 0 || len(n1) > historyNoticeMax || page1["notices"].(float64) != float64(len(n1)) {
		t.Fatalf("进度通知应只列有限几条（≤%d）且 notices 计数一致：%d %v", historyNoticeMax, len(n1), page1["notices"])
	}
	if page1["omitted_rounds"].(float64) != 15 {
		t.Fatalf("应还有 15 轮没列出：%v", page1["omitted_rounds"])
	}
	next, _ := page1["next_before"].(string)
	if next != r1[len(r1)-1] {
		t.Fatalf("next_before 应是列出的最老一轮 %s：%q", r1[len(r1)-1], next)
	}
	if note, _ := page1["history_note"].(string); !strings.Contains(note, next) || !strings.Contains(note, "before") {
		t.Fatalf("说明里应写明怎么翻页：%q", note)
	}
	// 通知是精简项
	for _, it := range page1["history"].([]any) {
		m := it.(map[string]any)
		if m["kind"] != "notice" {
			continue
		}
		if m["compact"] != true || m["summary"] == "" {
			t.Fatalf("通知应是带第一行的精简项：%v", m)
		}
		for _, k := range []string{"response_text", "user_messages", "host_name", "project_directory", "updated_at"} {
			if _, ok := m[k]; ok {
				t.Fatalf("精简通知不该带 %s：%v", k, m)
			}
		}
		if strings.HasPrefix(m["summary"].(string), "#") {
			t.Fatalf("第一行应去掉 Markdown 标题符号：%q", m["summary"])
		}
	}

	// 往前翻：剩下的 15 轮，没有更早的了
	page2 := historyCall(t, srv, map[string]any{"workflow_id": wf, "before": next})
	r2, _ := historyIDs(t, page2)
	if len(r2) != 15 {
		t.Fatalf("第二页应是剩下的 15 轮：%d", len(r2))
	}
	if _, ok := page2["next_before"]; ok {
		t.Fatalf("翻到头不该再有 next_before：%v", page2["next_before"])
	}
	if _, ok := page2["omitted_rounds"]; ok {
		t.Fatalf("翻到头不该有 omitted_rounds")
	}
	got := append(append([]string{}, r1...), r2...)
	var want []string
	for i := len(allRounds) - 1; i >= 0; i-- {
		want = append(want, allRounds[i])
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("两页拼起来应正好是全部 45 轮（新→旧、不重不漏）：\n got %v\nwant %v", got, want)
	}

	// 自己指定轮数
	small := historyCall(t, srv, map[string]any{"workflow_id": wf, "rounds": 5})
	if r, _ := historyIDs(t, small); len(r) != 5 || small["omitted_rounds"].(float64) != 40 {
		t.Fatalf("rounds=5 应只列 5 轮、还有 40 轮：%d %v", len(r), small["omitted_rounds"])
	}
}

// 字符预算：每轮一万字，预算 2.5 万只放得下两轮；一页页翻完正好是全部，没有任何一轮被截断。
func TestHistoryCharBudgetPaging(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-budget"
	ids := seedHistory(t, srv, wf, "RRRRRR", bigSummary(10000))

	var got []string
	args := map[string]any{"workflow_id": wf, "max_chars": 25000, "appended": 0}
	pages := 0
	for {
		pages++
		out := historyCall(t, srv, args)
		r, _ := historyIDs(t, out)
		if len(r) != 2 {
			t.Fatalf("第 %d 页应放下 2 轮：%d", pages, len(r))
		}
		for _, it := range out["history"].([]any) {
			if it.(map[string]any)["truncated"] != nil {
				t.Fatalf("放得下的轮次不该被截断")
			}
		}
		got = append(got, r...)
		next, ok := out["next_before"].(string)
		if !ok {
			break
		}
		if want := (6 - len(got)); out["omitted_rounds"].(float64) != float64(want) {
			t.Fatalf("第 %d 页后应还剩 %d 轮：%v", pages, want, out["omitted_rounds"])
		}
		args["before"] = next
		if pages > 5 {
			t.Fatal("翻页不收敛")
		}
	}
	if pages != 3 {
		t.Fatalf("6 轮、每页 2 轮应是 3 页：%d", pages)
	}
	want := []string{ids[5], ids[4], ids[3], ids[2], ids[1], ids[0]}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("翻完应是全部 6 轮、新→旧：%v", got)
	}
}

// 最新的一轮单独就超出预算：截断它而不是丢掉，并告诉智能体怎么读全文；用 session_id 单独读则给全文。
func TestHistoryOversizeFirstRoundIsTruncatedNotDropped(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-big"
	ids := seedHistory(t, srv, wf, "RR", func(i int) string {
		if i == 1 {
			return strings.Repeat("长", 50000)
		}
		return "旧的一轮"
	})

	out := historyCall(t, srv, map[string]any{"workflow_id": wf, "max_chars": 5000, "appended": 0})
	items := out["history"].([]any)
	if len(items) != 1 || out["rounds"].(float64) != 1 {
		t.Fatalf("超大的第一轮应被截断保留（只放得下这一轮）：%d", len(items))
	}
	first := items[0].(map[string]any)
	sum := first["summary"].(string)
	if first["truncated"] != true || first["chars_total"].(float64) < 50000 || !strings.Contains(sum, "已截断") {
		t.Fatalf("应标明被截断与全文字数：truncated=%v chars_total=%v 摘要长度=%d", first["truncated"], first["chars_total"], utf8.RuneCountInString(sum))
	}
	if n := utf8.RuneCountInString(sum); n > 5000 {
		t.Fatalf("截断后应在预算之内：%d", n)
	}
	if out["omitted_rounds"].(float64) != 1 || out["next_before"] != ids[1] {
		t.Fatalf("更早的 1 轮应被报告为省略、游标是列出的这一轮：%v %v", out["omitted_rounds"], out["next_before"])
	}
	if note, _ := out["history_note"].(string); !strings.Contains(note, "truncated") || !strings.Contains(note, "session_id") {
		t.Fatalf("说明里应写明怎么读全文：%q", note)
	}

	// 单条：默认给全文（5 万字在 10 万的默认上限之内）
	full := historyCall(t, srv, map[string]any{"session_id": ids[1]})
	one := full["history"].([]any)[0].(map[string]any)
	if one["truncated"] != nil || utf8.RuneCountInString(one["summary"].(string)) != 50000 {
		t.Fatalf("单条读取应给全文：truncated=%v 长度=%d", one["truncated"], utf8.RuneCountInString(one["summary"].(string)))
	}
	if full["rounds"].(float64) != 1 || full["workflow_id"] != wf {
		t.Fatalf("单条读取应带上所属工作流：%v %v", full["rounds"], full["workflow_id"])
	}
	// 单条 + 小预算：同样截断并标明
	cut := historyCall(t, srv, map[string]any{"session_id": ids[1], "max_chars": 3000})
	c := cut["history"].([]any)[0].(map[string]any)
	if c["truncated"] != true || utf8.RuneCountInString(c["summary"].(string)) > 3000 {
		t.Fatalf("单条超出 max_chars 应截断：%v", c["truncated"])
	}
}

// 进度通知不占轮数：一堆通知夹在两轮汇报中间，两轮汇报都看得到，通知只列有限几条并说明还有多少没列。
func TestHistoryNoticesDoNotCrowdOutRounds(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-notices"
	ids := seedHistory(t, srv, wf, "R"+strings.Repeat("N", 50)+"R", shortSummary)

	out := historyCall(t, srv, map[string]any{"workflow_id": wf})
	rounds, notices := historyIDs(t, out)
	if fmt.Sprint(rounds) != fmt.Sprint([]string{ids[51], ids[0]}) {
		t.Fatalf("夹着 50 条通知的两轮汇报都应看得到：%v", rounds)
	}
	if len(notices) != historyNoticeMax || out["notices"].(float64) != float64(historyNoticeMax) {
		t.Fatalf("通知应只列最近 %d 条：%d", historyNoticeMax, len(notices))
	}
	if out["notices_omitted"].(float64) != float64(50-historyNoticeMax) {
		t.Fatalf("应报告有 %d 条通知没列出：%v", 50-historyNoticeMax, out["notices_omitted"])
	}
	// 列出的是最新的 20 条（新→旧）
	if notices[0] != ids[50] || notices[len(notices)-1] != ids[31] {
		t.Fatalf("列出的应是最新的 20 条通知：首 %s 末 %s", notices[0], notices[len(notices)-1])
	}
	if _, ok := out["next_before"]; ok {
		t.Fatalf("没有更早的内容了，不该有 next_before")
	}
}

// 只有通知、没有汇报的工作流：照样能读，通知限量列出，不会翻个没完。
func TestHistoryOnlyNotices(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-only-notices"
	seedHistory(t, srv, wf, strings.Repeat("N", 120), shortSummary)

	out := historyCall(t, srv, map[string]any{"workflow_id": wf})
	if out["rounds"].(float64) != 0 || out["notices"].(float64) != float64(historyNoticeMax) || out["notices_omitted"].(float64) != float64(120-historyNoticeMax) {
		t.Fatalf("只有通知：rounds=%v notices=%v omitted=%v", out["rounds"], out["notices"], out["notices_omitted"])
	}
	if _, ok := out["next_before"]; ok {
		t.Fatalf("120 行没超过翻阅上限，翻到头了就不该有 next_before")
	}
}

func TestParseHistoryKind(t *testing.T) {
	for _, c := range []struct {
		in   string
		want store.SessionKindFilter
		ok   bool
	}{
		{"", store.SessionsAll, true},
		{"all", store.SessionsAll, true},
		{"  ", store.SessionsAll, true},
		{"round", store.SessionsRounds, true},
		{"Rounds", store.SessionsRounds, true},
		{"notice", store.SessionsNotices, true},
		{" NOTICES ", store.SessionsNotices, true},
		{"notices-only", store.SessionsAll, false},
		{"report", store.SessionsAll, false},
	} {
		got, err := parseHistoryKind(c.in)
		if (err == nil) != c.ok || (c.ok && got != c.want) {
			t.Errorf("parseHistoryKind(%q) = %q, %v；期望 %q，ok=%v", c.in, got, err, c.want, c.ok)
		}
	}
}

// kind: "notice"：默认视图里被「最多 20 条」挡掉的进度通知，用它能翻着读全，不重不漏、不夹汇报。
func TestHistoryKindNoticePagesThroughEveryNotice(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-kind-notice"
	ids := seedHistory(t, srv, wf, "R"+strings.Repeat("N", 50)+"R", shortSummary)
	wantNotices := ids[1:51] // 旧→新

	first := historyCall(t, srv, map[string]any{"workflow_id": wf, "kind": "notice", "rounds": 30, "appended": 0})
	rounds, notices := historyIDs(t, first)
	if len(rounds) != 0 || len(notices) != 30 || first["rounds"].(float64) != 0 || first["notices"].(float64) != 30 {
		t.Fatalf("notice 模式第一页应是 30 条通知、没有汇报：rounds=%v notices=%d", rounds, len(notices))
	}
	if notices[0] != ids[50] || notices[29] != ids[21] {
		t.Fatalf("第一页应是最新的 30 条通知（新→旧）：首 %s 末 %s", notices[0], notices[29])
	}
	if _, ok := first["omitted_rounds"]; ok {
		t.Fatalf("notice 模式不报汇报轮数：%s", keysOf(first))
	}
	if first["omitted_notices"].(float64) != 20 || first["next_before"] != ids[21] {
		t.Fatalf("还有 20 条更早的通知，游标是本页最老的一条：%v %v", first["omitted_notices"], first["next_before"])
	}
	if note, _ := first["history_note"].(string); !strings.Contains(note, "kind") || !strings.Contains(note, ids[21]) {
		t.Fatalf("应说明怎么往前翻：%q", note)
	}
	for _, it := range first["history"].([]any) {
		m := it.(map[string]any)
		if m["compact"] != true || m["kind"] != "notice" {
			t.Fatalf("通知应是精简项：%v", m)
		}
	}

	second := historyCall(t, srv, map[string]any{"workflow_id": wf, "kind": "notice", "rounds": 30, "appended": 0, "before": first["next_before"]})
	_, more := historyIDs(t, second)
	if len(more) != 20 || more[0] != ids[20] || more[19] != ids[1] {
		t.Fatalf("第二页应是剩下的 20 条（新→旧）：%d", len(more))
	}
	if _, ok := second["next_before"]; ok {
		t.Fatalf("翻到头了不该再有 next_before：%s", keysOf(second))
	}
	seen := map[string]bool{}
	for _, id := range append(notices, more...) {
		if seen[id] {
			t.Fatalf("通知重复了：%s", id)
		}
		seen[id] = true
	}
	for _, id := range wantNotices {
		if !seen[id] {
			t.Fatalf("通知漏了：%s", id)
		}
	}
}

// notice 模式也受字符预算约束：预算小时一页放不下 50 条，游标接着翻，最终读全。
func TestHistoryKindNoticeHonorsTheCharBudget(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-kind-notice-budget"
	seedHistory(t, srv, wf, strings.Repeat("N", 60), bigSummary(60))

	seen := map[string]bool{}
	cursor := ""
	pages := 0
	for {
		args := map[string]any{"workflow_id": wf, "kind": "notice", "rounds": 100, "max_chars": 2000, "appended": 0}
		if cursor != "" {
			args["before"] = cursor
		}
		out := historyCall(t, srv, args)
		_, notices := historyIDs(t, out)
		if len(notices) == 0 {
			t.Fatalf("每页至少要有一条：第 %d 页", pages+1)
		}
		for _, id := range notices {
			if seen[id] {
				t.Fatalf("通知重复了：%s", id)
			}
			seen[id] = true
		}
		pages++
		next, _ := out["next_before"].(string)
		if next == "" {
			break
		}
		if len(notices) >= 60 {
			t.Fatalf("预算 2000 字不该一页放下 60 条：%d", len(notices))
		}
		cursor = next
		if pages > 20 {
			t.Fatalf("翻页没有收敛")
		}
	}
	if pages < 2 || len(seen) != 60 {
		t.Fatalf("应分成多页读全 60 条通知：pages=%d seen=%d", pages, len(seen))
	}
}

// kind: "round"：只读汇报，通知不出现、也不报通知的数量。
func TestHistoryKindRoundHasNoNotices(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-kind-round"
	// 下标：0 = 汇报，1..12 = 通知，13、14 = 汇报，15 = 通知
	ids := seedHistory(t, srv, wf, "R"+strings.Repeat("N", 12)+"RRN", shortSummary)

	out := historyCall(t, srv, map[string]any{"workflow_id": wf, "kind": "round", "rounds": 2, "appended": 0})
	rounds, notices := historyIDs(t, out)
	if len(notices) != 0 || len(rounds) != 2 || rounds[0] != ids[14] || rounds[1] != ids[13] {
		t.Fatalf("只读汇报：应是最新的两轮、没有通知：rounds=%v notices=%v", rounds, notices)
	}
	if _, ok := out["notices"]; ok {
		t.Fatalf("round 模式不该有 notices 计数：%s", keysOf(out))
	}
	if _, ok := out["omitted_notices"]; ok {
		t.Fatalf("round 模式不报通知条数：%s", keysOf(out))
	}
	if _, ok := out["notices_omitted"]; ok {
		t.Fatalf("round 模式不该有 notices_omitted：%s", keysOf(out))
	}
	if out["omitted_rounds"].(float64) != 1 || out["next_before"] != ids[13] {
		t.Fatalf("还有 1 轮更早的汇报：%v %v", out["omitted_rounds"], out["next_before"])
	}
	next := historyCall(t, srv, map[string]any{"workflow_id": wf, "kind": "round", "rounds": 2, "appended": 0, "before": out["next_before"]})
	r2, n2 := historyIDs(t, next)
	if len(r2) != 1 || r2[0] != ids[0] || len(n2) != 0 {
		t.Fatalf("翻页后应只剩最早的一轮：%v %v", r2, n2)
	}
}

// 写错的 kind 要明说；只读单条会话时 kind 不起作用（但写错了仍然报错）。
func TestHistoryKindValidation(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-kind-valid"
	ids := seedHistory(t, srv, wf, "RN", shortSummary)

	res := inboxCall(t, srv, asyncCred(), "get_session_history", map[string]any{"workflow_id": wf, "kind": "bogus"})
	if !res.IsError || !strings.Contains(resultText(res), "kind") {
		t.Fatalf("不认识的 kind 应报错并点名 kind：%s", resultText(res))
	}
	res = inboxCall(t, srv, asyncCred(), "get_session_history", map[string]any{"session_id": ids[0], "kind": "bogus"})
	if !res.IsError {
		t.Fatalf("单条读取时写错的 kind 也该报错：%s", resultText(res))
	}
	// 单条读取：kind: notice 不能把这一条（汇报）过滤掉
	out := historyCall(t, srv, map[string]any{"session_id": ids[0], "kind": "notice"})
	r, n := historyIDs(t, out)
	if len(r) != 1 || r[0] != ids[0] || len(n) != 0 {
		t.Fatalf("单条读取不受 kind 影响：%v %v", r, n)
	}
}

// 默认视图遇到被挡掉的通知时，要指路 kind: "notice"。
func TestHistoryDefaultNoteMentionsKindNotice(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-kind-note"
	seedHistory(t, srv, wf, "R"+strings.Repeat("N", 30), shortSummary)

	out := historyCall(t, srv, map[string]any{"workflow_id": wf, "appended": 0})
	if out["notices_omitted"].(float64) != 10 {
		t.Fatalf("应有 10 条通知没列出：%v", out["notices_omitted"])
	}
	if note, _ := out["history_note"].(string); !strings.Contains(note, `kind: "notice"`) {
		t.Fatalf("history_note 应指路 kind: \"notice\"：%q", note)
	}
}

// 用户追加：默认只给最近 10 条；0 = 不要；长追加按 3000 字截断并标明；字符预算会让出追加的那一份。
func TestHistoryAppendedLimit(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-appended"
	seedHistory(t, srv, wf, "R", shortSummary)
	for i := 1; i <= 15; i++ {
		queueInbox(t, srv, wf, fmt.Sprintf("追加-%02d", i))
	}

	out := historyCall(t, srv, map[string]any{"workflow_id": wf})
	appended := out["appended_messages"].([]any)
	if len(appended) != 10 || out["appended_omitted"].(float64) != 5 {
		t.Fatalf("默认应只给最近 10 条、还有 5 条没列出：%d %v", len(appended), out["appended_omitted"])
	}
	if appended[0].(map[string]any)["text"] != "追加-06" || appended[9].(map[string]any)["text"] != "追加-15" {
		t.Fatalf("应是最近的 10 条、从早到晚：%v … %v", appended[0], appended[9])
	}
	if note, _ := out["appended_omitted_note"].(string); !strings.Contains(note, "5") || !strings.Contains(note, "appended") {
		t.Fatalf("应说明还有几条、怎么多看：%q", note)
	}

	all := historyCall(t, srv, map[string]any{"workflow_id": wf, "appended": 15})
	if len(all["appended_messages"].([]any)) != 15 {
		t.Fatalf("appended=15 应给全部")
	}
	if _, ok := all["appended_omitted"]; ok {
		t.Fatalf("全给了就不该有 appended_omitted")
	}

	none := historyCall(t, srv, map[string]any{"workflow_id": wf, "appended": 0})
	if _, ok := none["appended_messages"]; ok {
		t.Fatalf("appended=0 不该给追加")
	}
	if _, ok := none["appended_omitted"]; ok {
		t.Fatalf("appended=0 不该有 appended_omitted")
	}
}

func TestHistoryLongAppendedMessageIsCut(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-hist-appended-long"
	seedHistory(t, srv, wf, "R", shortSummary)
	queueInbox(t, srv, wf, strings.Repeat("很长的追加", 1000)) // 5000 字

	out := historyCall(t, srv, map[string]any{"workflow_id": wf})
	m := out["appended_messages"].([]any)[0].(map[string]any)
	if m["text_truncated"] != true || m["text_chars"].(float64) != 5000 || utf8.RuneCountInString(m["text"].(string)) != historyAppendedTextRunes {
		t.Fatalf("长追加应按 %d 字截断并标明全文字数：%v %v %d", historyAppendedTextRunes, m["text_truncated"], m["text_chars"], utf8.RuneCountInString(m["text"].(string)))
	}
}

// 游标必须是这个工作流里的会话，写错了要明说，不要悄悄给一页空的。
func TestHistoryRejectsBadCursor(t *testing.T) {
	srv := setupTestMCPServer(t)
	ids := seedHistory(t, srv, "wf-hist-cursor", "RR", shortSummary)
	other := seedHistory(t, srv, "wf-hist-cursor-other", "R", shortSummary)

	for _, before := range []string{"sess-不存在", other[0]} {
		res := inboxCall(t, srv, asyncCred(), "get_session_history", map[string]any{"workflow_id": "wf-hist-cursor", "before": before})
		if !res.IsError {
			t.Fatalf("before=%q 应报错：%s", before, resultText(res))
		}
	}
	// 正确的游标没问题：翻到比第二轮更早的一轮
	out := historyCall(t, srv, map[string]any{"workflow_id": "wf-hist-cursor", "before": ids[1]})
	if r, _ := historyIDs(t, out); len(r) != 1 || r[0] != ids[0] {
		t.Fatalf("游标之后应只剩第一轮：%v", r)
	}
}

// list_sessions 按工作流列的时候，条数也不再被悄悄压成 10。
func TestListSessionsByWorkflowIsNotCappedAtTen(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-list-many"
	seedHistory(t, srv, wf, strings.Repeat("R", 40), shortSummary)

	out := firstJSON(t, inboxCall(t, srv, asyncCred(), "list_sessions", map[string]any{"workflow_id": wf, "limit": 35}))
	if out["total"].(float64) != 35 {
		t.Fatalf("limit=35 应给 35 条（旧版只有 10）：%v", out["total"])
	}
	def := firstJSON(t, inboxCall(t, srv, asyncCred(), "list_sessions", map[string]any{"workflow_id": wf}))
	if def["total"].(float64) != 20 {
		t.Fatalf("默认 limit 是 20：%v", def["total"])
	}
}
