package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 「重点」级进度通知的确认接口与聚合（#275）：只有网页登录会话能确认、确认幂等且不改 updated_at、
// 被拒绝的请求不留痕、列表与当前会话带上待确认总数、确认不进收件箱。

func (e *cfEnv) keyNotice(t *testing.T, wf, summary string) *model.FeedbackSession {
	t.Helper()
	n, err := e.srv.store.CreateNoticeSession(context.Background(), store.CreateSessionInput{
		WorkflowID: wf, ProjectDirectory: "/tmp/key-notice", Title: "重点", Summary: summary,
		NoticeLevel: model.FeedbackNoticeLevelKey, KeyNoticeLimit: model.KeyNoticeLimitPerHour, KeyNoticeWindow: time.Hour,
	})
	if err != nil {
		t.Fatalf("建重点通知 %q: %v", summary, err)
	}
	return n
}

func ackPath(id string) string { return "/api/v1/sessions/" + id + "/ack" }

func TestKeyNoticeAck_OnlyForWebUsers(t *testing.T) {
	e := newCfEnv(t)
	k := e.keyNotice(t, "wf-ack-auth", "要确认的")

	if res := wiredCall(e.srv, "POST", ackPath(k.ID), nil); res.Code != http.StatusUnauthorized {
		t.Errorf("匿名确认应 401，实际 %d %s", res.Code, res.Raw)
	}
	tokens := map[string]string{"环境变量 MCP 令牌": wiredMCPToken, "凭据库令牌": e.cred}
	for name, tok := range tokens {
		res := wiredCall(e.srv, "POST", ackPath(k.ID), nil, "Authorization", "Bearer "+tok)
		if res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
			t.Errorf("%s 确认应 403 mcp_token_forbidden（智能体不能替用户确认），实际 %d %s", name, res.Code, res.Raw)
		}
	}
	// 被拒绝的请求什么也没改
	got, err := e.srv.store.GetFeedbackSession(context.Background(), k.ID)
	if err != nil || got.AckedAt != nil {
		t.Fatalf("被拒绝的确认不该留下 acked_at: %+v %v", got, err)
	}
}

func TestKeyNoticeAck_FlowBroadcastsAndIsIdempotent(t *testing.T) {
	e := newCfEnv(t)
	const wf = "wf-ack-flow"
	k1 := e.keyNotice(t, wf, "第一条重点")
	e.keyNotice(t, wf, "第二条重点")
	before := e.call("GET", "/api/v1/sessions/"+k1.ID, nil)
	if before.Code != http.StatusOK {
		t.Fatalf("取会话应 200: %d %s", before.Code, before.Raw)
	}
	beforeSess, _ := before.Body["session"].(map[string]any)
	if beforeSess == nil {
		beforeSess = before.Body
	}
	if beforeSess["notice_level"] != "key" {
		t.Fatalf("重点通知的会话应带 notice_level=key: %s", before.Raw)
	}
	if _, has := beforeSess["acked_at"]; has {
		t.Fatalf("未确认时不应带 acked_at: %s", before.Raw)
	}

	events := watchSSE(t, e.srv)
	events()

	res := e.call("POST", ackPath(k1.ID), nil)
	if res.Code != http.StatusOK || res.str("status") != "ok" || res.Body["changed"] != true {
		t.Fatalf("第一次确认应 200 且 changed=true: %d %s", res.Code, res.Raw)
	}
	sess, _ := res.Body["session"].(map[string]any)
	ackedAt, _ := sess["acked_at"].(string)
	if sess == nil || ackedAt == "" || sess["notice_level"] != "key" || sess["session_id"] != k1.ID {
		t.Fatalf("响应应带确认后的会话（acked_at 已设置）: %s", res.Raw)
	}
	if sess["unacked_key_notices"] != float64(1) {
		t.Fatalf("响应应带这个工作流此刻待确认的重点通知总数（还剩 1 条）: %s", res.Raw)
	}
	if sess["updated_at"] != beforeSess["updated_at"] {
		t.Fatalf("确认不是内容变化，不应改 updated_at: %v -> %v", beforeSess["updated_at"], sess["updated_at"])
	}

	got := strings.Join(events(), "")
	if !strings.Contains(got, "event: session_updated") || !strings.Contains(got, `"acked_at"`) {
		t.Fatalf("确认后应广播 session_updated（带 acked_at，别的标签页据此换成已确认）: %q", got)
	}
	if !strings.Contains(got, "event: key_notice_updated") || !strings.Contains(got, `"unacked_key_notices":1`) || !strings.Contains(got, `"workflow_id":"`+wf+`"`) {
		t.Fatalf("确认后应广播 key_notice_updated（侧栏徽标据此校准）: %q", got)
	}

	// 幂等：再确认一次，原样返回、不改写时间、不重复广播
	again := e.call("POST", ackPath(k1.ID), nil)
	if again.Code != http.StatusOK || again.Body["changed"] != false {
		t.Fatalf("重复确认应 200 且 changed=false: %d %s", again.Code, again.Raw)
	}
	sess2, _ := again.Body["session"].(map[string]any)
	if sess2["acked_at"] != ackedAt {
		t.Fatalf("重复确认不应改写第一次确认的时间: %v -> %v", ackedAt, sess2["acked_at"])
	}
	if extra := strings.Join(events(), ""); extra != "" {
		t.Fatalf("重复确认不该再广播任何事件: %q", extra)
	}

	// 确认不是给智能体的消息：收件箱里什么也没有
	sum, err := e.srv.store.InboxSummary(context.Background(), wf, time.Now().Add(-time.Hour))
	if err != nil || sum.Unread != 0 {
		t.Fatalf("确认不应在收件箱里留下任何东西: %+v %v", sum, err)
	}
	if msgs := e.answerMessages(t, wf); len(msgs) != 0 {
		t.Fatalf("确认不应产生任何投递给智能体的消息: %+v", msgs)
	}
}

func TestKeyNoticeAck_RejectsWhatIsNotAKeyNotice(t *testing.T) {
	e := newCfEnv(t)
	ctx := context.Background()
	normal, err := e.srv.store.CreateNoticeSession(ctx, store.CreateSessionInput{WorkflowID: "wf-ack-rej", ProjectDirectory: "/tmp/key-notice", Summary: "普通进度"})
	if err != nil {
		t.Fatal(err)
	}
	round, err := e.srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{WorkflowID: "wf-ack-rej", ProjectDirectory: "/tmp/key-notice", Summary: "常规汇报", TimeoutSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}

	for name, id := range map[string]string{"普通通知": normal.ID, "常规汇报": round.ID} {
		res := e.call("POST", ackPath(id), nil)
		if res.Code != http.StatusBadRequest || res.str("code") != "not_key_notice" {
			t.Errorf("%s 没有什么可确认的，应 400 not_key_notice: %d %s", name, res.Code, res.Raw)
		}
	}
	if res := e.call("POST", ackPath("sess-不存在"), nil); res.Code != http.StatusNotFound {
		t.Errorf("会话不存在应 404: %d %s", res.Code, res.Raw)
	}
	for _, id := range []string{normal.ID, round.ID} {
		got, _ := e.srv.store.GetFeedbackSession(ctx, id)
		if got.AckedAt != nil {
			t.Fatalf("被拒绝的确认不应写 acked_at: %+v", got)
		}
	}
}

func TestListSessions_CarriesUnackedKeyNoticeCountPerWorkflow(t *testing.T) {
	e := newCfEnv(t)
	ctx := context.Background()

	a1 := e.keyNotice(t, "wf-kn-a", "a1")
	e.keyNotice(t, "wf-kn-a", "a2")
	e.keyNotice(t, "wf-kn-arch", "归档里的")
	if _, err := e.srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{WorkflowID: "wf-kn-plain", ProjectDirectory: "/tmp/key-notice", Summary: "没有重点", TimeoutSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.store.ArchiveFeedbackSession(ctx, "wf-kn-arch"); err != nil {
		t.Fatal(err)
	}

	check := func(label string, want map[string]float64) {
		t.Helper()
		for _, query := range []string{"?brief=true", ""} {
			res := e.call("GET", "/api/v1/sessions"+query, nil)
			if res.Code != http.StatusOK {
				t.Fatalf("%s 会话列表%s应 200: %d %s", label, query, res.Code, res.Raw)
			}
			rows, _ := res.Body["sessions"].([]any)
			seen := map[string]bool{}
			for _, r := range rows {
				row, _ := r.(map[string]any)
				wf, _ := row["workflow_id"].(string)
				n, has := row["unacked_key_notices"].(float64)
				if !has {
					t.Fatalf("%s 每一行都应带 unacked_key_notices（0 也要带，前端据此清掉徽标）: %v", label, row)
				}
				if exp, ok := want[wf]; ok && n != exp {
					t.Fatalf("%s %s 的待确认重点通知应是 %v，得到 %v: %v", label, wf, exp, n, row)
				}
				seen[wf] = true
			}
			for wf := range want {
				if !seen[wf] {
					t.Fatalf("%s 列表里应有 %s: %s", label, wf, res.Raw)
				}
			}
		}
	}
	// 归档的工作流不再催：0；没有重点通知的工作流：0（不是缺省）
	check("确认前", map[string]float64{"wf-kn-a": 2, "wf-kn-arch": 0, "wf-kn-plain": 0})

	if res := e.call("POST", ackPath(a1.ID), nil); res.Code != http.StatusOK {
		t.Fatalf("确认应 200: %d %s", res.Code, res.Raw)
	}
	check("确认一条后", map[string]float64{"wf-kn-a": 1, "wf-kn-arch": 0, "wf-kn-plain": 0})
}

// 没有强调的会话在接口里与以前逐字一致：不带 notice_level / acked_at / ack_told_at（它们是只增的可空字段，不进旧数据的 JSON）。
func TestPlainSessionsDoNotCarryKeyNoticeFields(t *testing.T) {
	e := newCfEnv(t)
	ctx := context.Background()
	round, err := e.srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{WorkflowID: "wf-kn-legacy", ProjectDirectory: "/tmp/key-notice", Summary: "常规汇报", TimeoutSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	normal, err := e.srv.store.CreateNoticeSession(ctx, store.CreateSessionInput{WorkflowID: "wf-kn-legacy", ProjectDirectory: "/tmp/key-notice", Summary: "普通进度"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{round.ID, normal.ID} {
		res := e.call("GET", "/api/v1/sessions/"+id, nil)
		if res.Code != http.StatusOK {
			t.Fatalf("取会话应 200: %d %s", res.Code, res.Raw)
		}
		if strings.Contains(res.Raw, `"notice_level"`) || strings.Contains(res.Raw, `"acked_at"`) || strings.Contains(res.Raw, `"ack_told_at"`) {
			t.Fatalf("没有强调的会话不该带 notice_level / acked_at / ack_told_at: %s", res.Raw)
		}
	}
}

// agentTool 以凭据库令牌（智能体）经真实的 /mcp 入口调一次工具，返回所有文本块拼成的回执原文。
func (e *cfEnv) agentTool(t *testing.T, tool string, args map[string]any) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args},
	})
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+e.cred)
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.7:4040"
	w := httptest.NewRecorder()
	e.srv.Engine().ServeHTTP(w, req)
	var rpc struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rpc); err != nil {
		t.Fatalf("MCP 响应不是 JSON-RPC: %v %s", err, w.Body.String())
	}
	if rpc.Error != nil {
		t.Fatalf("%s 的 JSON-RPC 错误: %s", tool, rpc.Error.Message)
	}
	var parts []string
	for _, c := range rpc.Result.Content {
		parts = append(parts, c.Text)
	}
	return strings.Join(parts, "\n")
}

func ackLinesIn(text string) []string {
	var out []string
	for _, ln := range strings.Split(text, "\n") {
		if strings.HasPrefix(ln, "ack: ") {
			out = append(out, ln)
		}
	}
	return out
}

// 静默确认回执的整条真实链路（#377）：网页确认 → 智能体的下一次工具调用里恰有一行 ack: → 库里记下 ack_told_at，
// 并经真实 SSE 广播（session_updated 带 ack_told_at，网页据此从「已确认」换成「智能体已知晓」）→ 再调不再重复。
func TestKeyNoticeAck_TellsTheAgentOnceAndBroadcastsTold(t *testing.T) {
	e := newCfEnv(t)
	const wf = "wf-ack-told"
	k := e.keyNotice(t, wf, "要告知的")

	now := time.Now()
	e.srv.store.RecordHookSeen(wf, now)
	on := true
	if _, err := e.srv.store.UpdateWorkflowMode(context.Background(), wf, store.ModePatch{Enabled: &on}, now); err != nil {
		t.Fatalf("开启异步失败: %v", err)
	}
	inbox := func() string {
		return e.agentTool(t, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	}
	events := watchSSE(t, e.srv)
	events()

	if lines := ackLinesIn(inbox()); len(lines) != 0 {
		t.Fatalf("用户还没确认，回执里不该有 ack: 行: %v", lines)
	}

	res := e.call("POST", ackPath(k.ID), nil)
	if res.Code != http.StatusOK || res.Body["changed"] != true {
		t.Fatalf("网页确认应 200 且 changed=true: %d %s", res.Code, res.Raw)
	}
	webEvents := strings.Join(events(), "")
	if !strings.Contains(webEvents, `"acked_at"`) || strings.Contains(webEvents, `"ack_told_at"`) {
		t.Fatalf("网页确认时已确认但智能体还不知道：广播带 acked_at、不带 ack_told_at: %q", webEvents)
	}
	if sess, _ := res.Body["session"].(map[string]any); sess == nil || sess["ack_told_at"] != nil {
		t.Fatalf("确认响应里的会话不该带 ack_told_at（智能体还没被告知）: %s", res.Raw)
	}

	// 智能体的下一次调用：恰有一行 ack:，点名这条重点消息，并声明不等于批准
	got := inbox()
	lines := ackLinesIn(got)
	if len(lines) != 1 || !strings.Contains(lines[0], "「重点」") || !strings.Contains(lines[0], "不等于批准") {
		t.Fatalf("确认后的下一次调用应恰有一行 ack:（点名、不等于批准）: %v\n%s", lines, got)
	}
	toldEvents := strings.Join(events(), "")
	if !strings.Contains(toldEvents, "event: session_updated") || !strings.Contains(toldEvents, `"ack_told_at"`) || !strings.Contains(toldEvents, `"session_id":"`+k.ID+`"`) {
		t.Fatalf("告知智能体后应广播 session_updated（带 ack_told_at 与 session_id）: %q", toldEvents)
	}
	read := e.call("GET", "/api/v1/sessions/"+k.ID, nil)
	if read.Code != http.StatusOK || !strings.Contains(read.Raw, `"ack_told_at"`) || !strings.Contains(read.Raw, `"acked_at"`) {
		t.Fatalf("取会话应同时带 acked_at 与 ack_told_at: %d %s", read.Code, read.Raw)
	}

	// 只一次：智能体再调、网页重复确认，都不再有 ack: 行，也不再广播
	if lines := ackLinesIn(inbox()); len(lines) != 0 {
		t.Fatalf("同一次确认只告诉一次，再调不该重复: %v", lines)
	}
	if again := e.call("POST", ackPath(k.ID), nil); again.Code != http.StatusOK || again.Body["changed"] != false {
		t.Fatalf("重复确认应 200 且 changed=false: %d %s", again.Code, again.Raw)
	}
	if lines := ackLinesIn(inbox()); len(lines) != 0 {
		t.Fatalf("重复确认不会让智能体再被告知一次: %v", lines)
	}
	if extra := strings.Join(events(), ""); strings.Contains(extra, "event: session_updated") {
		t.Fatalf("没有新的确认就不该再有 session_updated: %q", extra)
	}

	// 静默：智能体从头到尾没有多出任何收件箱消息
	sum, err := e.srv.store.InboxSummary(context.Background(), wf, time.Now().Add(-time.Hour))
	if err != nil || sum.Unread != 0 {
		t.Fatalf("静默回执不应在收件箱里留下任何东西: %+v %v", sum, err)
	}
}
