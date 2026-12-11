package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 「重点」级进度通知（#275）在 MCP 层的行为：level 的宽松解析、发布成重点或降级、没发成通知时的回执说明、
// 给网页的待确认总数事件。确认本身是网页侧的事，MCP 工具不能替用户确认（见 internal/api 的测试）；
// 用户确认之后智能体怎样被静默告知一次（ack: 行），见 key_ack_test.go（#377）。

func TestParseNoticeLevel(t *testing.T) {
	long := strings.Repeat("很", 40)
	cases := []struct {
		name    string
		raw     string
		wantKey bool
		wantBad string
	}{
		{"缺省", "", false, ""},
		{"null", "null", false, ""},
		{"空串", `""`, false, ""},
		{"normal", `"normal"`, false, ""},
		{"NORMAL", `" NORMAL "`, false, ""},
		{"key", `"key"`, true, ""},
		{"KEY 大写", `"KEY"`, true, ""},
		{"带空白", `"  Key  "`, true, ""},
		{"不认识的值", `"urgent"`, false, "urgent"},
		{"布尔", `true`, false, "true"},
		{"数字", `1`, false, "1"},
		{"对象", `{"a":1}`, false, `{"a":1}`},
		{"换行被压平", `"a\nb\tc"`, false, "a b c"},
		{"过长被截短", `"` + long + `"`, false, strings.Repeat("很", 24) + "…"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var raw json.RawMessage
			if c.raw != "" {
				raw = json.RawMessage(c.raw)
			}
			gotKey, gotBad := parseNoticeLevel(raw)
			if gotKey != c.wantKey || gotBad != c.wantBad {
				t.Fatalf("parseNoticeLevel(%q) = (%v, %q)，期望 (%v, %q)", c.raw, gotKey, gotBad, c.wantKey, c.wantBad)
			}
		})
	}
}

// eventLog 收集 MCP 往网页推的事件（onUpdate）。
type eventLog struct {
	mu     sync.Mutex
	events []loggedEvent
}

type loggedEvent struct {
	Name    string
	Payload any
}

func captureEvents(srv *Server) *eventLog {
	l := &eventLog{}
	srv.onUpdate = func(name string, payload any) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.events = append(l.events, loggedEvent{Name: name, Payload: payload})
	}
	return l
}

func (l *eventLog) named(name string) []loggedEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []loggedEvent
	for _, e := range l.events {
		if e.Name == name {
			out = append(out, e)
		}
	}
	return out
}

// headerLine 取回执文本里以 prefix 开头的那一行（整行）；没有返回空串。
func headerLine(text, prefix string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

func callNotice(t *testing.T, srv *Server, wf, summary string, extra map[string]any) string {
	t.Helper()
	args := map[string]any{"workflow_id": wf, "summary": summary, "title": "进度", "project_directory": asyncTestProject, "wait": false}
	for k, v := range extra {
		args[k] = v
	}
	res := inboxCall(t, srv, asyncCred(), "interactive_feedback", args)
	if res.IsError {
		t.Fatalf("发布通知失败: %s", resultText(res))
	}
	return resultText(res)
}

func noticesOf(t *testing.T, srv *Server, wf string) []model.FeedbackSession {
	t.Helper()
	all, err := srv.store.GetSessionsByWorkflow(context.Background(), wf, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []model.FeedbackSession
	for _, s := range all {
		if s.Kind == model.FeedbackKindNotice {
			out = append(out, s)
		}
	}
	return out
}

func TestKeyLevelNoticeIsPublishedAndTellsTheWebTheCount(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-key-pub"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	log := captureEvents(srv)

	text := callNotice(t, srv, wf, "决定：改走方案 B，原因见正文", map[string]any{"level": "key"})
	if !strings.Contains(text, "=== 已发布（不阻塞）===") {
		t.Fatalf("应是不阻塞的发布确认：\n%s", text)
	}
	line := headerLine(text, "level: key")
	// #377 起确认不再「完全不通知」：它是静默回执——不进收件箱、不计未读、不必等，但下一条回执里会有一行 ack:（只告知一次、不等于批准）。
	if line == "" || !strings.Contains(line, "静默回执") || !strings.Contains(line, "不进收件箱") || !strings.Contains(line, "不必等它") ||
		!strings.Contains(line, "ack:") || !strings.Contains(line, "不等于批准") || strings.Contains(line, "不会通知你") {
		t.Fatalf("回执头应有 level: key 一行，并讲清确认是静默回执（不进收件箱、不必等，下一条回执有 ack: 行、不等于批准），不能还写「不会通知你」：\n%s", text)
	}
	if strings.Index(text, "level: key") > strings.Index(text, "=== 已发布（不阻塞）===") {
		t.Fatalf("level 行应在回执头里（发布说明之前）：\n%s", text)
	}

	ns := noticesOf(t, srv, wf)
	if len(ns) != 1 || ns[0].NoticeLevel != model.FeedbackNoticeLevelKey || ns[0].AckedAt != nil || ns[0].Status != "completed" || !ns[0].ConsumedByAI {
		t.Fatalf("应落库为一条未确认的重点通知（已完成、已消费，不阻塞）：%+v", ns)
	}

	evs := log.named("key_notice_updated")
	if len(evs) != 1 {
		t.Fatalf("发布重点通知后应推一次 key_notice_updated，实际 %d", len(evs))
	}
	p, ok := evs[0].Payload.(map[string]any)
	if !ok || p["workflow_id"] != wf || p["unacked_key_notices"] != 1 {
		t.Fatalf("事件载荷应带工作流与待确认总数 1：%#v", evs[0].Payload)
	}

	// 普通通知不推这个事件（它不影响待确认总数）；第二条重点把总数推到 2
	callNotice(t, srv, wf, "普通进度", nil)
	if n := len(log.named("key_notice_updated")); n != 1 {
		t.Fatalf("普通通知不该推 key_notice_updated，累计 %d", n)
	}
	callNotice(t, srv, wf, "又一条要强调的", map[string]any{"level": "KEY"})
	evs = log.named("key_notice_updated")
	if len(evs) != 2 || evs[1].Payload.(map[string]any)["unacked_key_notices"] != 2 {
		t.Fatalf("第二条重点通知后总数应是 2：%#v", evs)
	}
}

func TestNormalLevelNoticeReceiptIsUnchanged(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-key-normal"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	log := captureEvents(srv)

	plain := callNotice(t, srv, wf, "普通进度 A", nil)
	for _, lv := range []any{"normal", "NORMAL", "", nil} {
		text := callNotice(t, srv, wf, "普通进度 B", map[string]any{"level": lv})
		if headerLine(text, "level") != "" || strings.Contains(text, "重点通知") {
			t.Fatalf("level=%v 等同没传，回执里不该出现 level 行 / 重点通知 字样：\n%s", lv, text)
		}
	}
	if headerLine(plain, "level") != "" || strings.Contains(plain, "重点通知") {
		t.Fatalf("没传 level 的回执不该出现 level 行 / 重点通知 字样：\n%s", plain)
	}
	for _, n := range noticesOf(t, srv, wf) {
		if n.NoticeLevel != "" {
			t.Fatalf("普通通知不该有强调级别: %+v", n)
		}
	}
	if n := len(log.named("key_notice_updated")); n != 0 {
		t.Fatalf("普通通知不该推 key_notice_updated，实际 %d", n)
	}
}

func TestKeyLevelOverLimitIsDowngradedNotRejected(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-key-limit"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	log := captureEvents(srv)

	for i := 0; i < model.KeyNoticeLimitPerHour; i++ {
		text := callNotice(t, srv, wf, "要强调的 "+string(rune('A'+i)), map[string]any{"level": "key"})
		if headerLine(text, "level: key") == "" {
			t.Fatalf("上限之内的应发成重点：\n%s", text)
		}
	}
	over := callNotice(t, srv, wf, "第四条也想强调", map[string]any{"level": "key"})
	if !strings.Contains(over, "=== 已发布（不阻塞）===") {
		t.Fatalf("超限不是报错，仍应发布成功：\n%s", over)
	}
	line := headerLine(over, "level_downgraded:")
	if line == "" || !strings.Contains(line, "每小时最多 3 条") || headerLine(over, "level: key") != "" {
		t.Fatalf("回执应说明降为普通通知（并写明上限），而不是 level: key：\n%s", over)
	}
	var last model.FeedbackSession
	for _, n := range noticesOf(t, srv, wf) {
		if n.Summary == "第四条也想强调" {
			last = n
		}
	}
	if last.ID == "" || last.NoticeLevel != "" {
		t.Fatalf("降级的那条应作为普通通知落库：%+v", last)
	}
	if n := len(log.named("key_notice_updated")); n != model.KeyNoticeLimitPerHour {
		t.Fatalf("降级的那条不推事件（总数没变），应累计 %d 次，实际 %d", model.KeyNoticeLimitPerHour, n)
	}
}

func TestKeyLevelIgnoredWhenTheCallIsNotANotice(t *testing.T) {
	srv := setupTestMCPServer(t)
	cred := asyncCred()

	// #369 / E1：异步生效时「没写 wait」就是通知（重点级也算数，见 async_default_test.go）；
	// 想让重点级被忽略，只剩显式 wait:true 这一种（它明确要阻塞等回复）。
	t.Run("异步生效但显式 wait:true", func(t *testing.T) {
		const wf = "wf-key-block"
		seedRound(t, srv, wf)
		enableAsync(t, srv, wf)
		text := resultText(inboxCall(t, srv, cred, "interactive_feedback", map[string]any{
			"workflow_id": wf, "summary": "我想强调但写了 wait:true", "project_directory": asyncTestProject, "level": "key", "wait": true,
		}))
		line := headerLine(text, "level_ignored:")
		if line == "" || !strings.Contains(line, "wait:false") {
			t.Fatalf("应说明 level:key 只对不阻塞的通知有意义（不写 wait 或 wait:false），本次已忽略：\n%s", text)
		}
		for _, s := range noticesOf(t, srv, wf) {
			if s.NoticeLevel != "" {
				t.Fatalf("普通汇报不会变成重点通知: %+v", s)
			}
		}
		rounds, _ := srv.store.GetFeedbackRoundsByWorkflow(context.Background(), wf, 20)
		for _, r := range rounds {
			if r.NoticeLevel != "" {
				t.Fatalf("普通汇报（一轮）不该带强调级别: %+v", r)
			}
		}
	})

	t.Run("异步没有生效：两条说明都在", func(t *testing.T) {
		const wf = "wf-key-never"
		seedRound(t, srv, wf)
		text := resultText(inboxCall(t, srv, cred, "interactive_feedback", map[string]any{
			"workflow_id": wf, "summary": "同步工作流里想发重点", "project_directory": asyncTestProject, "wait": false, "level": "key",
		}))
		if headerLine(text, "wait_ignored:") == "" || headerLine(text, "level_ignored:") == "" {
			t.Fatalf("wait_ignored 与 level_ignored 都应出现：\n%s", text)
		}
		if strings.Contains(text, "已发布（不阻塞）") || len(noticesOf(t, srv, wf)) != 0 {
			t.Fatalf("不该发布 notice：\n%s", text)
		}
	})

	t.Run("level:normal 的普通汇报不多一行", func(t *testing.T) {
		const wf = "wf-key-normal-block"
		seedRound(t, srv, wf)
		text := resultText(inboxCall(t, srv, cred, "interactive_feedback", map[string]any{
			"workflow_id": wf, "summary": "普通汇报", "project_directory": asyncTestProject, "level": "normal",
		}))
		if headerLine(text, "level") != "" {
			t.Fatalf("level:normal 等同没传，不该多出说明（同步回执保持原样）：\n%s", text)
		}
	})
}

func TestUnknownLevelPublishesAsNormalNoticeAndSaysSo(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-key-unknown"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	log := captureEvents(srv)

	for _, lv := range []any{"urgent", true, "高"} {
		text := callNotice(t, srv, wf, "手滑了", map[string]any{"level": lv})
		line := headerLine(text, "level_ignored:")
		if line == "" || !strings.Contains(line, `"normal" 或 "key"`) || !strings.Contains(line, "按普通处理") {
			t.Fatalf("level=%v 应在回执头说明只认 normal / key，本次按普通处理：\n%s", lv, text)
		}
		if !strings.Contains(text, "=== 已发布（不阻塞）===") {
			t.Fatalf("写错 level 不该拒掉整条汇报：\n%s", text)
		}
	}
	for _, n := range noticesOf(t, srv, wf) {
		if n.NoticeLevel != "" {
			t.Fatalf("不认识的 level 不该被当成重点: %+v", n)
		}
	}
	if len(log.named("key_notice_updated")) != 0 {
		t.Fatalf("不认识的 level 不该推重点事件")
	}
}

func TestInteractiveFeedbackSchemaDocumentsLevel(t *testing.T) {
	var schema struct {
		Properties map[string]struct {
			Type        string   `json:"type"`
			Enum        []string `json:"enum"`
			Description string   `json:"description"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(interactiveFeedbackSchema, &schema); err != nil {
		t.Fatal(err)
	}
	lv, ok := schema.Properties["level"]
	if !ok {
		t.Fatalf("interactive_feedback 的参数里应有 level")
	}
	if lv.Type != "string" || len(lv.Enum) != 2 || lv.Enum[0] != "normal" || lv.Enum[1] != "key" {
		t.Fatalf("level 应是 normal / key 的枚举: %+v", lv)
	}
	for _, must := range []string{"wait:false", "silent read receipt", "inbox", "never wait", "ack:", "never approval", "at most 3", "level_downgraded"} {
		if !strings.Contains(lv.Description, must) {
			t.Fatalf("level 的说明里应写明 %q：%s", must, lv.Description)
		}
	}
	if strings.Contains(lv.Description, "NOT notified") {
		t.Fatalf("确认现在是静默回执（下一条回执有 ack: 行），level 的说明不能还写「你不会被通知」：%s", lv.Description)
	}
	for _, r := range schema.Required {
		if r == "level" {
			t.Fatalf("level 是可选参数，不该进 required")
		}
	}
}
