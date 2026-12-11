package hookcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Grok 主机方言（#411）的测试。载荷样本在 testdata/grok：
//   - 不带 doc_ 前缀的是真实的 Grok 2.0.15 在无头 `agent -p` 里捕获的载荷（路径、会话号、工具调用号已脱敏）；
//   - doc_ 前缀的是照 Grok 文档的字段说明，由真实样本改出来的（取消 / 失败 / 压缩 / 子智能体 / 追问中）。

const grokFixtureSID = "7f3c2a10-5b6d-4e8f-9a01-2b3c4d5e6f70"

// grokLeakNeedles 是样本里的「内容」：提示词、工具参数与结果、助手回复、转录路径、工具调用号、错误正文。
// 它们不许出现在任何翻译结果与上报里（铁律：只报「发生了什么」）。
var grokLeakNeedles = []string{
	"依次做三件事", "nonexistent-dir-rm", "List expected-to-fail", "# spike", "target_file", "README.md",
	"toolInput", "tool_input", "toolResult", "tool_response", "lastAssistantMessage", "last_assistant_message",
	"DONE", "transcript", "chatcmpl-tool", "原始错误细节", "工具错误正文", "rate_limit", "permission", "bypass",
}

// grokPayloadKeys 是翻译结果里允许出现的键（白名单）。
var grokPayloadKeys = map[string]bool{
	payloadClientKind: true, "cursor_version": true, "conversation_id": true, "workspace_roots": true,
	"cwd": true, "tool_name": true, "duration_ms": true, "loop_count": true, "status": true, "reason": true,
}

func noEnv(string) string { return "" }

func grokFixtureBytes(t *testing.T, name, root string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "grok", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if root != "" {
		b = bytes.ReplaceAll(b, []byte("/work/proj"), []byte(root))
	}
	return b
}

func grokFixtureMap(t *testing.T, name string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(grokFixtureBytes(t, name, ""), &m); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return m
}

func assertNoGrokLeak(t *testing.T, text, what string) {
	t.Helper()
	for _, needle := range grokLeakNeedles {
		if strings.Contains(text, needle) {
			t.Fatalf("%s里不能出现内容 %q:\n%s", what, needle, text)
		}
	}
}

func TestGrokPayload_RealSamples(t *testing.T) {
	cases := []struct{ fixture, sub string }{
		{"session_start", "session-start"},
		{"user_prompt_submit", "before-submit-prompt"},
		{"pre_tool_use_read_file", "pre-tool-use"},
		{"post_tool_use_read_file", "post-tool-use"},
		{"pre_tool_use_shell", "pre-tool-use"},
		{"post_tool_use_shell", "post-tool-use"},
		{"stop_end_turn", "stop"},
		{"session_end_shutdown", "session-end"},
		{"doc_post_tool_use_failure", "post-tool-use-failure"},
		{"doc_pre_compact", "pre-compact"},
		{"doc_stop_cancelled", "stop-cancelled"},
		{"doc_stop_failure", "stop-failure"},
	}
	for _, c := range cases {
		t.Run(c.fixture+"/"+c.sub, func(t *testing.T) {
			in := grokFixtureMap(t, c.fixture)
			out, ok := grokPayload(c.sub, in, noEnv)
			if !ok {
				t.Fatal("应当处理这个事件")
			}
			for k := range out {
				if !grokPayloadKeys[k] {
					t.Fatalf("翻译结果里出现了白名单之外的键 %q: %v", k, out)
				}
			}
			if out[payloadClientKind] != "cli" || out["cursor_version"] != grokVersionLabel {
				t.Fatalf("客户端类型 / 版本标签: %v", out)
			}
			if out["conversation_id"] != grokFixtureSID {
				t.Fatalf("对话编号应取 session_id: %v", out["conversation_id"])
			}
			if !reflect.DeepEqual(out["workspace_roots"], []any{"/work/proj"}) || out["cwd"] != "/work/proj" {
				t.Fatalf("工作区: %v %v", out["workspace_roots"], out["cwd"])
			}
			if want, has := in["tool_name"]; has {
				if out["tool_name"] != want {
					t.Fatalf("工具名: want %v got %v", want, out["tool_name"])
				}
			} else if _, got := out["tool_name"]; got {
				t.Fatalf("没有工具的事件不该带工具名: %v", out)
			}
			if want, has := in["duration_ms"]; has {
				if out["duration_ms"] != want {
					t.Fatalf("耗时: want %v got %v", want, out["duration_ms"])
				}
			} else if _, got := out["duration_ms"]; got {
				t.Fatalf("没有耗时的事件不该带耗时: %v", out)
			}
			b, _ := json.Marshal(out)
			assertNoGrokLeak(t, string(b), "翻译结果")
		})
	}
}

func TestGrokPayload_SkipsSubagentsAndSessionShutdownStop(t *testing.T) {
	for _, c := range []struct{ fixture, sub string }{
		{"doc_subagent_post_tool_use", "post-tool-use"},
		{"doc_subagent_session_end", "session-end"},
		{"stop_shutdown", "stop"},
	} {
		if _, ok := grokPayload(c.sub, grokFixtureMap(t, c.fixture), noEnv); ok {
			t.Fatalf("%s / %s 应当静默放行", c.fixture, c.sub)
		}
	}
	// 蛇形键名的子智能体标记也认；Stop 只有 end_turn（或没有 reason）才是「回合结束」。
	if _, ok := grokPayload("post-tool-use", map[string]any{"subagent_type": "explore"}, noEnv); ok {
		t.Fatal("subagent_type 也应当放行")
	}
	for _, reason := range []string{"shutdown", "channel_closed", "max_turns", "user_interrupt"} {
		if _, ok := grokPayload("stop", map[string]any{"reason": reason}, noEnv); ok {
			t.Fatalf("stop reason=%s 不是回合结束", reason)
		}
	}
	for _, reason := range []any{"end_turn", nil, "", "  "} {
		in := map[string]any{}
		if reason != nil {
			in["reason"] = reason
		}
		if _, ok := grokPayload("stop", in, noEnv); !ok {
			t.Fatalf("stop reason=%v 应当处理", reason)
		}
	}
}

func TestGrokPayload_StopHookActiveCapsFollowup(t *testing.T) {
	out, ok := grokPayload("stop", grokFixtureMap(t, "stop_end_turn"), noEnv)
	if !ok {
		t.Fatal("正常结束的 stop 应处理")
	}
	if _, has := out["loop_count"]; has {
		t.Fatalf("回合里的第一次 stop 不带 loop_count: %v", out)
	}
	for name, in := range map[string]map[string]any{
		"真实结构的追问中": grokFixtureMap(t, "doc_stop_active"),
		"只有蛇形键名":   {"reason": "end_turn", "stop_hook_active": true},
		"只有驼峰键名":   {"reason": "end_turn", "stopHookActive": true},
	} {
		out, ok := grokPayload("stop", in, noEnv)
		if !ok || out["loop_count"] != float64(maxStopLoops) {
			t.Fatalf("%s：追问中的 stop 应封顶（loop_count=%d）: %v ok=%v", name, maxStopLoops, out, ok)
		}
	}
}

func TestGrokPayload_StatusesAndSessionEndReason(t *testing.T) {
	out, _ := grokPayload("stop-cancelled", grokFixtureMap(t, "doc_stop_cancelled"), noEnv)
	if out["status"] != "aborted" {
		t.Fatalf("StopCancelled → aborted: %v", out)
	}
	out, _ = grokPayload("stop-failure", grokFixtureMap(t, "doc_stop_failure"), noEnv)
	if out["status"] != "error" {
		t.Fatalf("StopFailure → error: %v", out)
	}
	out, _ = grokPayload("stop", grokFixtureMap(t, "stop_end_turn"), noEnv)
	if _, has := out["status"]; has {
		t.Fatalf("正常 stop 不带 status（走「完成」默认）: %v", out)
	}
	out, _ = grokPayload("session-end", grokFixtureMap(t, "session_end_shutdown"), noEnv)
	if out["reason"] != "shutdown" {
		t.Fatalf("session-end 带结束原因: %v", out)
	}
	out, _ = grokPayload("session-start", grokFixtureMap(t, "session_start"), noEnv)
	if _, has := out["reason"]; has {
		t.Fatalf("只有 session-end 带原因: %v", out)
	}
}

func TestGrokPayload_KeyAliasesAndEnvFallback(t *testing.T) {
	env := envFunc(map[string]string{"GROK_SESSION_ID": "env-session", "GROK_WORKSPACE_ROOT": "/env/root"})
	out, ok := grokPayload("post-tool-use", map[string]any{"tool_name": "shell"}, env)
	if !ok || out["conversation_id"] != "env-session" || !reflect.DeepEqual(out["workspace_roots"], []any{"/env/root"}) {
		t.Fatalf("载荷没有的字段应回退到 GROK_* 环境变量: %v", out)
	}
	out, _ = grokPayload("post-tool-use", map[string]any{"session_id": "from-payload", "workspaceRoot": "/payload/root"}, env)
	if out["conversation_id"] != "from-payload" || !reflect.DeepEqual(out["workspace_roots"], []any{"/payload/root"}) {
		t.Fatalf("载荷优先于环境变量: %v", out)
	}
	// 只有驼峰键名的载荷（文档说两种都有，兜底不依赖蛇形别名）。
	out, _ = grokPayload("post-tool-use", map[string]any{
		"sessionId": "camel", "toolName": "read_file", "durationMs": float64(7), "workspaceRoot": "/w", "cwd": "/w/sub",
	}, noEnv)
	if out["conversation_id"] != "camel" || out["tool_name"] != "read_file" || out["duration_ms"] != float64(7) || out["cwd"] != "/w/sub" {
		t.Fatalf("驼峰键名: %v", out)
	}
}

func TestGrokOutput(t *testing.T) {
	post := grokOutput("post-tool-use", map[string]any{"additional_context": remindMsg})
	want := map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PostToolUse", "additionalContext": remindMsg}}
	if !reflect.DeepEqual(post, want) {
		t.Fatalf("PostToolUse: %v", post)
	}
	stop := grokOutput("stop", map[string]any{"followup_message": stopMsg})
	want = map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "Stop", "additionalContext": stopMsg}}
	if !reflect.DeepEqual(stop, want) {
		t.Fatalf("Stop: %v", stop)
	}
	// 没有文案、文案是空白、没有结果：一律是「没有意见」，不能沿用 Cursor 的输出键。
	for _, c := range []struct {
		sub string
		res map[string]any
	}{
		{"post-tool-use", nil},
		{"post-tool-use", map[string]any{"additional_context": "  "}},
		{"stop", map[string]any{"followup_message": ""}},
		{"stop", map[string]any{"additional_context": "x"}},
		{"session-start", map[string]any{"additional_context": "x", "followup_message": "y"}},
		{"before-submit-prompt", map[string]any{"continue": true}},
		{"pre-tool-use", map[string]any{"continue": true}},
	} {
		if got := grokOutput(c.sub, c.res); len(got) != 0 {
			t.Fatalf("%s %v 应输出 {}: %v", c.sub, c.res, got)
		}
	}
}

// ---- 与 Hub 协议、配置发现连起来的契约测试（假 MCP 服务端）----

func (s *goSandbox) runGrok(dir string, stdin []byte, extraEnv []string, sub string) goResult {
	s.t.Helper()
	goHookTestMu.Lock()
	defer goHookTestMu.Unlock()
	wd, _ := os.Getwd()
	defer func() { _ = os.Chdir(wd) }()
	if err := os.Chdir(dir); err != nil {
		s.t.Fatal(err)
	}
	defer pushEnv(envPairs(extraEnv, map[string]string{
		"HOME": s.home, "USERPROFILE": s.home,
		"TMPDIR": s.tmp, "TMP": s.tmp, "TEMP": s.tmp,
		"LANG": "C.UTF-8",
	}), append(isolatedEnv(), "GROK_SESSION_ID", "GROK_WORKSPACE_ROOT", "GROK_HOME")...)()
	start := time.Now()
	out := RunHookGrok(sub, stdin)
	took := time.Since(start)
	b, _ := json.Marshal(out)
	return goResult{out: out, raw: string(b), took: took}
}

func assertGrokHookOutput(t *testing.T, out map[string]any, event, text string) {
	t.Helper()
	hso, _ := out["hookSpecificOutput"].(map[string]any)
	if len(out) != 1 || hso["hookEventName"] != event || hso["additionalContext"] != text || len(hso) != 2 {
		t.Fatalf("输出应是 Grok 的 %s additionalContext: %v", event, out)
	}
}

func TestGrokPostToolUse_RemindsThroughAdditionalContext(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": true, "unread": 1, "message": remindMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})
	in := grokFixtureMap(t, "post_tool_use_shell")
	r := s.runGrok(s.project, grokFixtureBytes(t, "post_tool_use_shell", s.project), tokenEnv(), "post-tool-use")
	assertGrokHookOutput(t, r.json(t), "PostToolUse", remindMsg)

	hits := f.hits()
	if len(hits) != 1 || hits[0].auth != "Bearer "+testToken {
		t.Fatalf("应只问一次 Hub: %+v", hits)
	}
	args := hits[0].args()
	want := map[string]any{
		"action": "inbox_peek", "workflow_id": "wf-1", "reminder": true, "source": "hook",
		"agent_event": "tool", "agent_tool": in["tool_name"], "agent_duration_ms": in["duration_ms"],
		"conversation_id": grokFixtureSID, "client_kind": "cli", "cursor_version": "grok", "project_directory": s.project,
	}
	for k, v := range want {
		if !reflect.DeepEqual(args[k], v) {
			t.Fatalf("参数 %s: want %v got %v（全部：%v）", k, v, args[k], args)
		}
	}
	body, _ := json.Marshal(hits[0].body)
	assertNoGrokLeak(t, string(body), "发给 Hub 的请求")
	assertNoSecret(t, string(body), "发给 Hub 的请求", testToken)
}

func TestGrokPostToolUse_QuietWhenNothingToSay(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": false, "unread": 0})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})
	r := s.runGrok(s.project, grokFixtureBytes(t, "post_tool_use_read_file", s.project), tokenEnv(), "post-tool-use")
	if len(r.json(t)) != 0 || r.raw != "{}" {
		t.Fatalf("没有提醒应输出 {}: %s", r.raw)
	}
	if len(f.hits()) != 1 {
		t.Fatalf("仍要上报一次（状态机靠它翻回思考中）: %d", len(f.hits()))
	}
}

func TestGrokStop_FollowupBecomesAdditionalContext(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"stop_followup": map[string]any{"message": stopMsg, "round": 1, "max_rounds": 2}})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	r := s.runGrok(s.project, grokFixtureBytes(t, "stop_end_turn", s.project), tokenEnv(), "stop")
	assertGrokHookOutput(t, r.json(t), "Stop", stopMsg)
	args := f.hits()[0].args()
	for k, v := range map[string]any{
		"agent_event": "stop", "agent_status": "completed", "loop_count": float64(0),
		"conversation_id": grokFixtureSID, "client_kind": "cli", "cursor_version": "grok",
	} {
		if !reflect.DeepEqual(args[k], v) {
			t.Fatalf("参数 %s: want %v got %v", k, v, args[k])
		}
	}
	body, _ := json.Marshal(f.hits()[0].body)
	assertNoGrokLeak(t, string(body), "发给 Hub 的请求")
}

func TestGrokStop_FollowupInProgressOnlyReports(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"stop_followup": map[string]any{"message": stopMsg}, "unread": 2, "stop_message": stopMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	r := s.runGrok(s.project, grokFixtureBytes(t, "doc_stop_active", s.project), tokenEnv(), "stop")
	if r.raw != "{}" {
		t.Fatalf("追问中的 stop 不该再拦（每个回合最多追问一次）: %s", r.raw)
	}
	hits := f.hits()
	if len(hits) != 1 {
		t.Fatalf("仍要上报：%d", len(hits))
	}
	args := hits[0].args()
	if args["agent_event"] != "stop" || args["agent_status"] != "completed" {
		t.Fatalf("上报内容: %v", args)
	}
	if _, has := args["loop_count"]; has {
		t.Fatalf("不拦的 stop 不带 loop_count，免得 Hub 误以为在追问: %v", args)
	}
}

func TestGrokStop_SessionShutdownStopIsIgnored(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"stop_followup": map[string]any{"message": stopMsg}})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	r := s.runGrok(s.project, grokFixtureBytes(t, "stop_shutdown", s.project), tokenEnv(), "stop")
	if r.raw != "{}" || len(f.hits()) != 0 || len(s.reports()) != 0 {
		t.Fatalf("会话结束时额外触发的 stop 不该上报也不该追问: out=%s hits=%d reports=%d", r.raw, len(f.hits()), len(s.reports()))
	}
}

func TestGrokStatusEvents_ReportOnlyWhitelistedFields(t *testing.T) {
	cases := []struct {
		fixture, sub, wire string
		status             string // 期望的 agent_status（空 = 不带）
		tool               bool
	}{
		{"session_start", "session-start", "session_start", "", false},
		{"user_prompt_submit", "before-submit-prompt", "prompt", "", false},
		{"pre_tool_use_read_file", "pre-tool-use", "tool_start", "", true},
		{"doc_post_tool_use_failure", "post-tool-use-failure", "tool_fail", "", true},
		{"doc_pre_compact", "pre-compact", "compact", "", false},
		{"session_end_shutdown", "session-end", "session_end", "shutdown", false},
		{"doc_stop_cancelled", "stop-cancelled", "stop", "aborted", false},
		{"doc_stop_failure", "stop-failure", "stop", "error", false},
	}
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	for _, c := range cases {
		r := s.runGrok(s.project, grokFixtureBytes(t, c.fixture, s.project), tokenEnv(), c.sub)
		if r.raw != "{}" {
			t.Fatalf("%s 不需要回包，应输出 {}: %s", c.sub, r.raw)
		}
	}
	jobs := s.reports()
	if len(jobs) != len(cases) {
		t.Fatalf("每个状态事件交给分离子进程一次：want %d got %d", len(cases), len(jobs))
	}
	if n := s.flush(tokenEnv()); n != len(cases) {
		t.Fatalf("flush: %d", n)
	}
	hits := f.hits()
	if len(hits) != len(cases) {
		t.Fatalf("Hub 应收到 %d 次上报: %d", len(cases), len(hits))
	}
	for i, c := range cases {
		args := hits[i].args()
		if args["agent_event"] != c.wire || args["conversation_id"] != grokFixtureSID ||
			args["client_kind"] != "cli" || args["cursor_version"] != "grok" || args["project_directory"] != s.project {
			t.Fatalf("%s 上报内容: %v", c.sub, args)
		}
		if c.status != "" && args["agent_status"] != c.status {
			t.Fatalf("%s 状态: want %s got %v", c.sub, c.status, args["agent_status"])
		}
		if c.status == "" {
			if _, has := args["agent_status"]; has {
				t.Fatalf("%s 不该带状态: %v", c.sub, args)
			}
		}
		if _, has := args["agent_tool"]; has != c.tool {
			t.Fatalf("%s 工具名: %v", c.sub, args)
		}
		body, _ := json.Marshal(hits[i].body)
		assertNoGrokLeak(t, string(body), c.sub+" 的上报请求")
		assertNoSecret(t, string(body), c.sub+" 的上报请求", testToken)
	}
}

func TestGrokSubagentEventsAreSilent(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"remind": true, "message": remindMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})
	r := s.runGrok(s.project, grokFixtureBytes(t, "doc_subagent_post_tool_use", s.project), tokenEnv(), "post-tool-use")
	r2 := s.runGrok(s.project, grokFixtureBytes(t, "doc_subagent_session_end", s.project), tokenEnv(), "session-end")
	if r.raw != "{}" || r2.raw != "{}" || len(f.hits()) != 0 || len(s.reports()) != 0 {
		t.Fatalf("子智能体的事件不上报、不提醒: %s %s hits=%d reports=%d", r.raw, r2.raw, len(f.hits()), len(s.reports()))
	}
}

func TestGrok_NoConfigOrBadInputIsSilent(t *testing.T) {
	s := newGoSandbox(t)
	// 项目里没有 relaymesh.json：任何事件都静默放行。
	for _, sub := range []string{"post-tool-use", "stop", "session-start", "stop-failure"} {
		r := s.runGrok(s.project, grokFixtureBytes(t, "stop_end_turn", s.project), tokenEnv(), sub)
		if r.raw != "{}" {
			t.Fatalf("%s 无配置应输出 {}: %s", sub, r.raw)
		}
	}
	if len(s.reports()) != 0 {
		t.Fatal("无配置不该上报")
	}
	// 垃圾输入、未知事件、空输入（都在临时目录里跑：别让它找到本仓库自己的 .cursor/relaymesh.json）。
	for _, in := range []string{"", "not json", "[]", "null", "42"} {
		if r := s.runGrok(s.tmp, []byte(in), tokenEnv(), "post-tool-use"); r.raw != "{}" {
			t.Fatalf("输入 %q 应输出 {}: %s", in, r.raw)
		}
	}
	if r := s.runGrok(s.tmp, grokFixtureBytes(t, "stop_end_turn", ""), tokenEnv(), "no-such-event"); r.raw != "{}" {
		t.Fatalf("未知事件: %s", r.raw)
	}
}

func TestGrok_HubDownIsSilent(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{})
	f.mu.Lock()
	f.status = 500
	f.mu.Unlock()
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})
	for _, sub := range []string{"post-tool-use", "stop"} {
		fixture := "post_tool_use_read_file"
		if sub == "stop" {
			fixture = "stop_end_turn"
		}
		r := s.runGrok(s.project, grokFixtureBytes(t, fixture, s.project), tokenEnv(), sub)
		if r.raw != "{}" {
			t.Fatalf("%s Hub 出错应静默放行: %s", sub, r.raw)
		}
	}
}

// 翻译层写进载荷的客户端类型键，只有翻译层能写：Cursor 路径从 stdin 读到的同名键必须被丢掉。
func TestCursorPathIgnoresInjectedClientKind(t *testing.T) {
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url()})
	payload, _ := json.Marshal(map[string]any{
		"hook_event_name": "sessionStart", "conversation_id": "c-1", "workspace_roots": []string{s.project},
		payloadClientKind: "cli",
	})
	s.run(s.project, string(payload), tokenEnv(), "session-start")
	jobs := s.reports()
	if len(jobs) != 1 {
		t.Fatalf("应上报一次: %d", len(jobs))
	}
	if _, has := jobs[0].Report["client_kind"]; has {
		t.Fatalf("Cursor 路径不接受 stdin 里的客户端类型: %v", jobs[0].Report)
	}
}

// 真的 go build 出 relaymesh-hook，再照 Grok 的做法执行：install --grok 写 hook 文件，再用 shell 执行文件里登记的命令（载荷走标准输入）。
// 守的是入口与安装器接起来之后的整条路：命令行格式、退出码、标准输出的 JSON、分离子进程的上报。
func TestBuiltBinary_GrokDialectEndToEnd(t *testing.T) {
	s := newGoSandbox(t)
	bin := buildHookBinary(t, s)
	f := newFakeMCP(t, map[string]any{"stop_followup": map[string]any{"message": stopMsg, "round": 1, "max_rounds": 2}, "remind": true, "message": remindMsg})
	s.config(map[string]any{"workflow_id": "wf-1", "mcp_url": f.url(), "interval_seconds": 0})

	// 安装（默认用户级：HOME 下的 .grok/hooks）。
	out, se, code, _ := runBinary(t, s, bin, []string{"install", "--grok", "--command", bin}, "", nil)
	if code != 0 || !strings.Contains(out, "Grok 安装完成") {
		t.Fatalf("install --grok: %d\n%s%s", code, out, se)
	}
	hooksFile := filepath.Join(s.home, ".grok", "hooks", grokHooksFile)
	doc := readGrokDocT(t, hooksFile)

	// 照 Grok 的做法：用 shell 执行登记的命令，工作目录是项目，载荷走标准输入，环境里没有令牌以外的东西。
	runRegistered := func(event, fixture string) (stdout string, exit int) {
		t.Helper()
		hs := ourGrokHandlers(doc, event)
		if len(hs) != 1 {
			t.Fatalf("%s 应登记一个处理器: %v", event, hs)
		}
		cmd := exec.Command("sh", "-c", hs[0]["command"].(string))
		cmd.Dir = s.project
		cmd.Env = append([]string{
			"HOME=" + s.home, "TMPDIR=" + s.tmp, "PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8",
			"GROK_AGENT=grok", "GROK_SESSION_ID=" + grokFixtureSID, "GROK_WORKSPACE_ROOT=" + s.project,
		}, tokenEnv()...)
		cmd.Stdin = bytes.NewReader(grokFixtureBytes(t, fixture, s.project))
		var so strings.Builder
		cmd.Stdout = &so
		if err := cmd.Run(); err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Fatalf("执行 %s 的命令: %v", event, err)
			}
			exit = ee.ExitCode()
		}
		return so.String(), exit
	}

	stdout, exit := runRegistered("Stop", "stop_end_turn")
	if exit != 0 {
		t.Fatalf("Stop 退出码应为 0: %d", exit)
	}
	var stop map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &stop); err != nil {
		t.Fatalf("Stop 标准输出不是 JSON: %q", stdout)
	}
	assertGrokHookOutput(t, stop, "Stop", stopMsg)

	stdout, exit = runRegistered("PostToolUse", "post_tool_use_shell")
	var post map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &post); err != nil || exit != 0 {
		t.Fatalf("PostToolUse: exit=%d out=%q", exit, stdout)
	}
	assertGrokHookOutput(t, post, "PostToolUse", remindMsg)

	// 状态事件：父进程立刻返回 {}，分离的子进程把上报送到（cursor_version=grok、client_kind=cli）。
	stdout, exit = runRegistered("SessionStart", "session_start")
	if exit != 0 || strings.TrimSpace(stdout) != "{}" {
		t.Fatalf("SessionStart: exit=%d out=%q", exit, stdout)
	}
	hits := waitHits(t, f, 3, 5*time.Second)
	var start map[string]any
	for _, h := range hits {
		if a := h.args(); a["agent_event"] == "session_start" {
			start = a
		}
	}
	if start == nil || start["cursor_version"] != "grok" || start["client_kind"] != "cli" || start["conversation_id"] != grokFixtureSID {
		t.Fatalf("session_start 上报: %v", start)
	}
	for _, h := range hits {
		body, _ := json.Marshal(h.body)
		assertNoGrokLeak(t, string(body), "发给 Hub 的请求")
	}

	// 用法错误与未知事件也退出 0（Grok 会把退出码 2 当成拦截）。
	for _, args := range [][]string{{"--grok"}, {"--grok", "no-such-event"}} {
		so, _, code, _ := runBinary(t, s, bin, args, string(grokFixtureBytes(t, "stop_end_turn", s.project)), tokenEnv())
		if code != 0 {
			t.Fatalf("%v 退出码应为 0: %d", args, code)
		}
		if len(args) > 1 && strings.TrimSpace(so) != "{}" {
			t.Fatalf("%v 标准输出: %q", args, so)
		}
	}

	// status 看得到 Grok 登记；卸载后文件消失。
	out, _, code, _ = runBinary(t, s, bin, []string{"status"}, "", tokenEnv())
	if !strings.Contains(out, "Grok 用户级 hook：已登记 PostToolUse、Stop；状态事件 8/8") {
		t.Fatalf("status 缺少 Grok 登记:\n%s", out)
	}
	out, _, code, _ = runBinary(t, s, bin, []string{"uninstall", "--grok"}, "", nil)
	if code != 0 || !strings.Contains(out, "已移除 10 条") {
		t.Fatalf("uninstall --grok: %d\n%s", code, out)
	}
	if _, err := os.Stat(hooksFile); !os.IsNotExist(err) {
		t.Fatal("卸载后 hook 文件应消失")
	}
}

// Grok 把 Stop / PostToolUse 的退出码 2 当成「拦住 / 把标准错误喂给模型」：--grok 入口永远退出 0，用法错误也一样。
func TestMainGrok_AlwaysExitsZero(t *testing.T) {
	// 隔离：在临时目录里跑、标准输入是空的——别让它找到本仓库自己的 .cursor/relaymesh.json 去连真实的 Hub。
	s := newGoSandbox(t)
	goHookTestMu.Lock()
	defer goHookTestMu.Unlock()
	wd, _ := os.Getwd()
	defer func() { _ = os.Chdir(wd) }()
	if err := os.Chdir(s.tmp); err != nil {
		t.Fatal(err)
	}
	defer pushEnv(map[string]string{
		"HOME": s.home, "USERPROFILE": s.home, "TMPDIR": s.tmp, "TMP": s.tmp, "TEMP": s.tmp,
	}, append(isolatedEnv(), "GROK_SESSION_ID", "GROK_WORKSPACE_ROOT", "GROK_HOME")...)()
	in, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	oldIn := os.Stdin
	os.Stdin = in
	defer func() { os.Stdin = oldIn; _ = in.Close() }()

	for _, args := range [][]string{
		{"relaymesh-hook", "--grok"},
		{"relaymesh-hook", "--grok", "no-such-event"},
		{"relaymesh-hook", "--grok", "stop"},
		{"relaymesh-hook", "--grok", "post-tool-use"},
	} {
		var code int
		out := captureStdout(t, func() { code = Main(args) })
		if code != 0 {
			t.Fatalf("%v 退出码应为 0: %d", args, code)
		}
		if len(args) >= 3 && strings.TrimSpace(out) != "{}" {
			t.Fatalf("%v 无输入时应输出 {}: %q", args, out)
		}
	}
}
