package hookcli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGoPostToolUse_RemindsWithServerMessage(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": true, "unread": 1, "message": remindMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})
	r := s.run(s.project, toolPayload(s.project), tokenEnv(), "post-tool-use")
	out := r.json(t)
	if out["additional_context"] != remindMsg || len(out) != 1 {
		t.Fatalf("应原样转述: %v", out)
	}
	hits := f.hits()
	if len(hits) != 1 || hits[0].auth != "Bearer "+testToken {
		t.Fatalf("Authorization: %+v", hits)
	}
	args := hits[0].args()
	want := map[string]any{"action": "inbox_peek", "workflow_id": "wf-1", "reminder": true, "source": "hook", "agent_event": "tool"}
	for k, v := range want {
		if args[k] != v {
			t.Fatalf("参数 %s: want %v got %v", k, v, args[k])
		}
	}
}

func TestGoPostToolUse_NothingToSay(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": false, "unread": 0})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})
	if len(s.run(s.project, toolPayload(s.project), tokenEnv(), "post-tool-use").json(t)) != 0 {
		t.Fatal("应输出 {}")
	}
	f.mu.Lock()
	f.peek = map[string]any{"remind": true, "unread": 1}
	f.mu.Unlock()
	if len(s.run(s.project, toolPayload(s.project), tokenEnv(), "post-tool-use").json(t)) != 0 {
		t.Fatal("无文案不应输出")
	}
}

func TestGoPostToolUse_ThrottlesLocally(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": true, "unread": 1, "message": remindMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	first := s.run(s.project, toolPayload(s.project), tokenEnv(), "post-tool-use").json(t)
	if first["additional_context"] != remindMsg {
		t.Fatal("第一次应提醒")
	}
	if len(s.run(s.project, toolPayload(s.project), tokenEnv(), "post-tool-use").json(t)) != 0 || len(f.hits()) != 1 {
		t.Fatal("15 秒内不应再问")
	}
	states, _ := filepath.Glob(filepath.Join(s.tmp, "relaymesh-inbox-*.json"))
	if len(states) != 1 {
		t.Fatalf("节流文件: %v", states)
	}
	old := time.Now().Add(-time.Hour).Unix()
	_ = os.WriteFile(states[0], []byte(`{"last": `+itoaJSON(old)+`}`), 0o644)
	third := s.run(s.project, toolPayload(s.project), tokenEnv(), "post-tool-use").json(t)
	if third["additional_context"] != remindMsg || len(f.hits()) != 2 {
		t.Fatalf("间隔后应再问: %v %d", third, len(f.hits()))
	}
	b, _ := os.ReadFile(states[0])
	assertNoSecret(t, string(b), "节流文件", testToken)
}

func TestGoPostToolUse_ThrottleIsPerWorkflow(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": false})
	s.config(map[string]any{"workflow_id": "wf-a", "mcp_url": f.url()})
	s.run(s.project, toolPayload(s.project), tokenEnv(), "post-tool-use")
	s.config(map[string]any{"workflow_id": "wf-b", "mcp_url": f.url()})
	s.run(s.project, toolPayload(s.project), tokenEnv(), "post-tool-use")
	if len(f.hits()) != 2 {
		t.Fatalf("工作流独立节流: %d", len(f.hits()))
	}
}

func TestGoStop_BlocksOnceWhenUnread(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"unread": 2, "stop_message": stopMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	out := s.run(s.project, stopPayload(s.project, "completed", 0), tokenEnv(), "stop").json(t)
	if out["followup_message"] != stopMsg || len(out) != 1 {
		t.Fatalf("应拦一次: %v", out)
	}
	args := f.hits()[0].args()
	if _, has := args["reminder"]; has {
		t.Fatalf("stop 不消耗提醒: %v", args)
	}
}

func TestGoStop_LetsGoWhenNothingUnread(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"unread": 0})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	if len(s.run(s.project, stopPayload(s.project, "completed", 0), tokenEnv(), "stop").json(t)) != 0 {
		t.Fatal("无未读不拦")
	}
	f.mu.Lock()
	f.peek = map[string]any{"unread": 3}
	f.mu.Unlock()
	if len(s.run(s.project, stopPayload(s.project, "completed", 0), tokenEnv(), "stop").json(t)) != 0 {
		t.Fatal("无文案不拦")
	}
}

func TestGoStop_OnlyOnceAndOnlyWhenCompleted(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"unread": 2, "stop_message": stopMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	cases := []struct {
		name, status string
		loop         int
	}{
		{"已经拦过一次", "completed", 1},
		{"拦过很多次", "completed", 5},
		{"用户中止", "aborted", 0},
		{"出错", "error", 0},
	}
	for _, c := range cases {
		if len(s.run(s.project, stopPayload(s.project, c.status, c.loop), tokenEnv(), "stop").json(t)) != 0 {
			t.Fatalf("%s 不应拦", c.name)
		}
	}
	hits := f.hits()
	if len(hits) != len(cases) {
		t.Fatalf("应汇报 %d 次", len(cases))
	}
	for i, c := range cases {
		args := hits[i].args()
		if args["agent_event"] != "stop" || args["agent_status"] != c.status {
			t.Fatalf("%s: %v", c.name, args)
		}
	}
}

// 收尾追问（#376）：新版 Hub 在回复里给 stop_followup，hook 只听它的——文案、轮数都由服务端按收尾判定决定。
func TestGoStop_FollowsServerFollowupAcrossRounds(t *testing.T) {
	s := newGoSandbox(t)
	round1 := map[string]any{"message": "第一轮：还有任务没做完", "round": 1, "max_rounds": 2, "reason": "pending"}
	round2 := map[string]any{"message": "最后一次提醒", "round": 2, "max_rounds": 2, "reason": "pending"}
	f := newFakeMCP(t, map[string]any{"unread": 0, "stop_followup": round1})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})

	out := s.run(s.project, stopPayload(s.project, "completed", 0), tokenEnv(), "stop").json(t)
	if out["followup_message"] != round1["message"] || len(out) != 1 {
		t.Fatalf("第一轮应按服务端文案拦一次: %v", out)
	}
	f.mu.Lock()
	f.peek = map[string]any{"unread": 0, "stop_followup": round2}
	f.mu.Unlock()
	out = s.run(s.project, stopPayload(s.project, "completed", 1), tokenEnv(), "stop").json(t)
	if out["followup_message"] != round2["message"] || len(out) != 1 {
		t.Fatalf("第二轮（最后一次提醒）也应拦: %v", out)
	}
	hits := f.hits()
	for i, want := range []float64{0, 1} {
		args := hits[i].args()
		if args["loop_count"] != want || args["source"] != "hook" || args["agent_event"] != "stop" {
			t.Fatalf("第 %d 次 stop 要把已追问次数交给服务端: %v", i+1, args)
		}
	}
}

// 服务端说「这次不拦」（message 为空）就不拦，即使回复里还带着旧口径的 unread / stop_message。
func TestGoStop_ServerFollowupOverridesLegacyFields(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{
		"unread": 2, "stop_message": stopMsg,
		"stop_followup": map[string]any{"message": "", "round": 3, "max_rounds": 2, "exhausted": true},
	})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	if out := s.run(s.project, stopPayload(s.project, "completed", 0), tokenEnv(), "stop").json(t); len(out) != 0 {
		t.Fatalf("服务端没给追问文案时不拦: %v", out)
	}
}

// 没被追问过的第一次 stop（payload 没带 loop_count）按 0 处理；被中断 / 出错的轮不追问也不带 loop_count；
// 客户端硬上限：已追问 3 次起无论服务端说什么都不拦。
func TestGoStop_FollowupGuards(t *testing.T) {
	s := newGoSandbox(t)
	ask := map[string]any{"message": "还有事", "round": 1, "max_rounds": 2, "reason": "pending"}
	f := newFakeMCP(t, map[string]any{"unread": 0, "stop_followup": ask})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})

	noLoop := `{"hook_event_name":"stop","status":"completed","workspace_roots":["` + s.project + `"]}`
	if out := s.run(s.project, noLoop, tokenEnv(), "stop").json(t); out["followup_message"] != "还有事" {
		t.Fatalf("没带 loop_count 按第一次处理: %v", out)
	}
	for _, c := range []struct{ name, status string }{{"用户中止", "aborted"}, {"出错", "error"}} {
		if out := s.run(s.project, stopPayload(s.project, c.status, 0), tokenEnv(), "stop").json(t); len(out) != 0 {
			t.Fatalf("%s 不应拦: %v", c.name, out)
		}
	}
	if out := s.run(s.project, stopPayload(s.project, "completed", maxStopLoops), tokenEnv(), "stop").json(t); len(out) != 0 {
		t.Fatalf("客户端硬上限之后不应再拦: %v", out)
	}
	hits := f.hits()
	if len(hits) != 4 {
		t.Fatalf("四次 stop 都要汇报: %d", len(hits))
	}
	if hits[0].args()["loop_count"] != float64(0) {
		t.Fatalf("没带 loop_count 的第一次应交 0: %v", hits[0].args())
	}
	for i := 1; i < 4; i++ {
		if _, has := hits[i].args()["loop_count"]; has {
			t.Fatalf("不会被拦的 stop 不请服务端决定追问（第 %d 次）: %v", i+1, hits[i].args())
		}
	}
}

// 客户端硬上限用字面值写（不引用常量，免得常量一改测试跟着变）：轮数由服务端定，loop_count 0、1、2 都照服务端说的拦；
// 但无论服务端说什么，loop_count 到 3 起一律放行——这是不让编辑器掉进追问死循环的最后一道保险。
func TestGoStop_ClientCapIsFixedAboveServerRounds(t *testing.T) {
	s := newGoSandbox(t)
	ask := map[string]any{"message": "还有事", "round": 1, "max_rounds": 2, "reason": "pending"}
	f := newFakeMCP(t, map[string]any{"unread": 0, "stop_followup": ask})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	for _, lc := range []int{0, 1, 2} {
		if out := s.run(s.project, stopPayload(s.project, "completed", lc), tokenEnv(), "stop").json(t); out["followup_message"] != "还有事" {
			t.Fatalf("loop_count=%d：客户端不替服务端提前收口，应照服务端说的拦：%v", lc, out)
		}
	}
	for _, lc := range []int{3, 4, 29} {
		if out := s.run(s.project, stopPayload(s.project, "completed", lc), tokenEnv(), "stop").json(t); len(out) != 0 {
			t.Fatalf("loop_count=%d：硬上限之后不论服务端说什么都不再拦：%v", lc, out)
		}
	}
}

func TestGoStop_MissingStatusIsReportedAsCompleted(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"unread": 0})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	payload, _ := json.Marshal(map[string]any{"hook_event_name": "stop", "conversation_id": "conv-7", "workspace_roots": []string{s.project}})
	s.run(s.project, string(payload), tokenEnv(), "stop")
	args := f.hits()[0].args()
	if args["agent_event"] != "stop" || args["agent_status"] != "completed" || args["conversation_id"] != "conv-7" {
		t.Fatalf("缺 status 按 completed: %v", args)
	}
}

func TestGoReport_ForwardsOnlyEventConversationAndStatus(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": false, "unread": 0})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})
	rich := func(event string, extra map[string]any) string {
		m := map[string]any{
			"hook_event_name": event, "conversation_id": "conv-7", "user_email": "someone@example.com",
			"tool_input": map[string]any{"command": "cat secrets"}, "workspace_roots": []string{s.project},
		}
		for k, v := range extra {
			m[k] = v
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	s.run(s.project, rich("postToolUse", nil), tokenEnv(), "post-tool-use")
	s.run(s.project, rich("stop", map[string]any{"status": "error", "loop_count": 0}), tokenEnv(), "stop")
	hits := f.hits()
	// v2 在原有三个字段之外只多了「发生了什么」的元数据：时间、工具名、耗时、客户端类型与版本、项目目录。
	allowed := map[string]bool{
		"action": true, "workflow_id": true, "source": true, "reminder": true,
		"agent_event": true, "agent_status": true, "conversation_id": true,
		"agent_ts": true, "agent_tool": true, "agent_duration_ms": true,
		"client_kind": true, "cursor_version": true, "project_directory": true,
	}
	for i, h := range hits {
		for k := range h.args() {
			if !allowed[k] {
				t.Fatalf("第 %d 次多余字段 %q", i, k)
			}
		}
		raw, _ := json.Marshal(h.body)
		for _, secret := range []string{"someone@example.com", "cat secrets"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("泄露 %q", secret)
			}
		}
	}
}

func TestGoReport_ConversationIDIsBounded(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": false})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})
	long, _ := json.Marshal(map[string]any{"hook_event_name": "postToolUse", "conversation_id": strings.Repeat("a", 200), "workspace_roots": []string{s.project}})
	s.run(s.project, string(long), tokenEnv(), "post-tool-use")
	weird, _ := json.Marshal(map[string]any{"hook_event_name": "postToolUse", "conversation_id": 12345, "workspace_roots": []string{s.project}})
	s.run(s.project, string(weird), tokenEnv(), "post-tool-use")
	hits := f.hits()
	if got, _ := hits[0].args()["conversation_id"].(string); len(got) != 64 {
		t.Fatalf("截断 64: %d", len(got))
	}
	if _, has := hits[1].args()["conversation_id"]; has {
		t.Fatal("非字符串应忽略")
	}
}

func TestGoFailOpen(t *testing.T) {
	s := newGoSandbox(t)
	good := newFakeMCP(t, map[string]any{"remind": true, "unread": 1, "message": remindMsg})
	closed := httptest.NewServer(http.NotFoundHandler())
	u := closed.URL + "/mcp"
	closed.Close()
	cases := []struct {
		name  string
		setup func()
		stdin string
		env   []string
	}{
		{"没有配置文件", func() {}, toolPayload(s.project), tokenEnv()},
		{"工作流为空", func() { s.config(map[string]any{"workflow_id": " ", "mcp_url": good.url(), "interval_seconds": 0}) }, toolPayload(s.project), tokenEnv()},
		{"enabled false", func() { s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": good.url(), "enabled": false}) }, toolPayload(s.project), tokenEnv()},
		{"没有令牌", func() { s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": good.url(), "interval_seconds": 0}) }, toolPayload(s.project), nil},
		{"没有 MCP 地址", func() { s.config(map[string]any{"workflow_id": "wf-1"}) }, toolPayload(s.project), tokenEnv()},
		{"stdin 非 JSON", func() { s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": good.url(), "interval_seconds": 0}) }, "bad{", tokenEnv()},
		{"服务端不可达", func() { s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": u, "interval_seconds": 0}) }, toolPayload(s.project), tokenEnv()},
	}
	for _, c := range cases {
		c.setup()
		r := s.run(s.project, c.stdin, c.env, "post-tool-use")
		if len(r.json(t)) != 0 && c.name != "stdin 非 JSON" {
			t.Fatalf("%s: %v", c.name, r.out)
		}
	}
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": good.url(), "interval_seconds": 0})
	if got := s.run(s.project, "bad{", tokenEnv(), "post-tool-use").json(t); got["additional_context"] != remindMsg {
		t.Fatalf("坏 stdin 仍按 cwd 工作: %v", got)
	}
}

func TestGoFailOpen_BadServerReplies(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": true, "message": remindMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})
	for _, c := range []struct {
		name string
		set  func()
	}{
		{"HTTP 500", func() { f.status = 500 }},
		{"HTTP 401", func() { f.status = 401 }},
		{"非 JSON", func() { f.raw = "<html>" }},
		{"无文本", func() { f.raw = `{"jsonrpc":"2.0","id":1,"result":{"content":[]}}` }},
		{"工具错误", func() { f.isError = true }},
	} {
		f.mu.Lock()
		f.status, f.raw, f.isError = 0, "", false
		c.set()
		f.mu.Unlock()
		if len(s.run(s.project, toolPayload(s.project), tokenEnv(), "post-tool-use").json(t)) != 0 {
			t.Fatalf("%s 应 {}", c.name)
		}
	}
}

func TestGoFailOpen_SlowServerWithinTimeout(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": true, "message": remindMsg})
	f.delay = 4 * time.Second
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})
	r := s.run(s.project, toolPayload(s.project), tokenEnv(), "post-tool-use")
	if len(r.json(t)) != 0 {
		t.Fatal("超时应静默")
	}
	if r.took > 3500*time.Millisecond {
		t.Fatalf("超过 HTTP 超时上限: %s", r.took)
	}
	if r.took > httpTimeout+200*time.Millisecond {
		t.Fatalf("应不超过 hook 配置的 %s: %s", httpTimeout, r.took)
	}
}

func TestGoStop_SlowServerFailsOpen(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"unread": 2, "stop_message": stopMsg})
	f.delay = 4 * time.Second
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	r := s.run(s.project, stopPayload(s.project, "error", 0), tokenEnv(), "stop")
	if len(r.json(t)) != 0 || r.took > 3500*time.Millisecond {
		t.Fatalf("stop 出错应快速放行: %s", r.took)
	}
}

func TestGoFindsConfigThroughWorkspaceRootsAndCwd(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": true, "message": remindMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})
	elsewhere := t.TempDir()
	if got := s.run(elsewhere, toolPayload(s.project), tokenEnv(), "post-tool-use").json(t); got["additional_context"] != remindMsg {
		t.Fatal("workspace_roots")
	}
	sub := filepath.Join(s.project, "frontend", "src")
	_ = os.MkdirAll(sub, 0o755)
	payload, _ := json.Marshal(map[string]any{"cwd": sub})
	if got := s.run(elsewhere, string(payload), tokenEnv(), "post-tool-use").json(t); got["additional_context"] != remindMsg {
		t.Fatal("cwd 向上找")
	}
}

func TestGoDoesNotUseConfigAtOrAboveHome(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": true, "message": remindMsg})
	s.writeJSON(filepath.Join(s.home, ".cursor", "relaymesh.json"), map[string]any{"workflow_id": "wf-home", "mcp_url": f.url(), "interval_seconds": 0})
	out := s.run(s.project, toolPayload(s.project), tokenEnv(), "post-tool-use").json(t)
	if len(out) != 0 || len(f.hits()) != 0 {
		t.Fatal("不借用主目录配置")
	}
}

func TestGoTokenFromMcpJSON(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": true, "message": remindMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})
	s.mcpJSON(map[string]any{
		"relaymesh": map[string]any{"url": f.url() + "/", "headers": map[string]any{"authorization": "Bearer from-mcp-json"}},
	})
	if got := s.run(s.project, toolPayload(s.project), nil, "post-tool-use").json(t); got["additional_context"] != remindMsg {
		t.Fatal("mcp.json 令牌")
	}
	s.run(s.project, toolPayload(s.project), tokenEnv(), "post-tool-use")
	if f.hits()[1].auth != "Bearer "+testToken {
		t.Fatal("环境变量优先")
	}
}

func TestGoDefaultsToRelaymeshEntryInMcpJSON(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": true, "message": remindMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "interval_seconds": 0})
	s.mcpJSON(map[string]any{"relaymesh": map[string]any{"url": f.url(), "headers": map[string]any{"Authorization": "Bearer default-entry"}}})
	if got := s.run(s.project, toolPayload(s.project), nil, "post-tool-use").json(t); got["additional_context"] != remindMsg {
		t.Fatal("默认 relaymesh 条目")
	}
}

func TestGoTokenInProjectConfigURL_IsNotUsed(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": true, "message": remindMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url() + "?token=rm-url-secret-123456", "interval_seconds": 0})
	out := s.run(s.project, toolPayload(s.project), nil, "post-tool-use").json(t)
	if len(out) != 0 || len(f.hits()) != 0 {
		t.Fatal("项目文件 URL 令牌不用")
	}
}

func TestGoThrottleKeyIgnoresTheToken(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": true, "message": remindMsg})
	s.config(map[string]any{"workflow_id": "wf-1"})
	s.mcpJSON(map[string]any{"relaymesh": map[string]any{"url": f.url() + "?token=rm-first-token-111111"}})
	s.run(s.project, toolPayload(s.project), nil, "post-tool-use")
	s.mcpJSON(map[string]any{"relaymesh": map[string]any{"url": f.url() + "?token=rm-second-token-222222"}})
	if len(s.run(s.project, toolPayload(s.project), nil, "post-tool-use").json(t)) != 0 || len(f.hits()) != 1 {
		t.Fatal("换令牌不重置节流")
	}
}
