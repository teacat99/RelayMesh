package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// #369 / E1（Q303 a）：异步对话生效时，interactive_feedback 没写 wait 就按不阻塞的通知发布；
// chat(action:"send") 补 level，与 interactive_feedback 共用同一条 createNotice 路径。
// 这一组测试钉住的边界：
//   - 只有「没写」（缺省 / null）才套用默认值；显式 true、认不出的值、同步、异步没生效、没有 workflow_id、开关关着都照旧阻塞；
//   - 显式 wait:false 的回执与 E1 之前逐字节相同（没有 wait_default: 行）；
//   - 退路开关（设置里的 asyncDefaultNonBlocking）关掉即回到旧行为，不用动二进制。

// feedbackCall 调一次 interactive_feedback，返回回执文本与耗时。
func feedbackCall(t *testing.T, srv *Server, wf, summary string, extra map[string]any) (string, time.Duration) {
	t.Helper()
	args := map[string]any{"summary": summary, "title": "进度", "project_directory": asyncTestProject}
	if wf != "" {
		args["workflow_id"] = wf
	}
	for k, v := range extra {
		args[k] = v
	}
	start := time.Now()
	text := resultText(inboxCall(t, srv, asyncCred(), "interactive_feedback", args))
	return text, time.Since(start)
}

// blockedAfter 是「被阻塞了」的判据：测试服务的反馈超时是 1 秒，阻塞的一轮至少要等到它。
//
// 只用来判「阻塞」（耗时下限）。「没阻塞」不能反过来用耗时上限判：-race 加上机器高负载时，一次什么都没等的调用也可能
// 超过一秒（门禁里量到过 982ms），上限会误报；没阻塞改看回执文本——只有发布成通知的回执才有「已发布（不阻塞）」，
// 阻塞的一轮要么带着用户的回复、要么是超时回执，不会有这句话，文本是充分判据。
const blockedAfter = 900 * time.Millisecond

// setAsyncDefault 把全局设置里的开关写成 on / off（整个设置对象只有这一个键，别的都走默认值）。
func setAsyncDefault(t *testing.T, srv *Server, value any) {
	t.Helper()
	settings := map[string]any{}
	if value != nil {
		settings["asyncDefaultNonBlocking"] = value
	}
	if err := srv.store.SaveSettings(context.Background(), settings); err != nil {
		t.Fatalf("写设置失败: %v", err)
	}
}

func TestAsyncDefault_UnsetWaitPublishesNotice(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	const wf = "wf-e1-unset"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)

	// 缺省与显式 null 都是「没写」。
	for i, extra := range []map[string]any{{}, {"wait": nil}} {
		summary := "没写 wait 的进度 " + string(rune('A'+i))
		text, _ := feedbackCall(t, srv, wf, summary, extra)
		if !strings.Contains(text, "已发布（不阻塞）") {
			t.Fatalf("没写 wait（%v）在异步生效时应发布成不阻塞的通知：\n%s", extra, text)
		}
		line := headerLine(text, "wait_default:")
		if line == "" {
			t.Fatalf("回执头应有 wait_default: 行，说明这是默认值：\n%s", text)
		}
		for _, must := range []string{"wait:true", "L2", "async_ask"} {
			if !strings.Contains(line, must) {
				t.Fatalf("wait_default 行应写明 %q（要阻塞怎么写、批准走什么）：%s", must, line)
			}
		}
		if headerLine(text, "wait_ignored:") != "" {
			t.Fatalf("没写 wait 不该出现 wait_ignored：\n%s", text)
		}
		found := false
		for _, n := range noticesOf(t, srv, wf) {
			if n.Summary == summary {
				found = true
			}
		}
		if !found {
			t.Fatalf("通知应落库（kind=notice）：%q", summary)
		}
	}
}

// 显式 wait:false：回执与 E1 之前逐字节相同——没有 wait_default 行。
func TestAsyncDefault_ExplicitFalseKeepsOldReceipt(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	const wf = "wf-e1-false"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	text, _ := feedbackCall(t, srv, wf, "显式 wait:false", map[string]any{"wait": false})
	if !strings.Contains(text, "已发布（不阻塞）") {
		t.Fatalf("wait:false 仍应不阻塞地发布：\n%s", text)
	}
	if strings.Contains(text, "wait_default:") || strings.Contains(text, "wait_ignored:") {
		t.Fatalf("显式 wait:false 的回执不该多任何说明行：\n%s", text)
	}
}

// 写了 wait 但不是「不阻塞」：true、认不出的值——异步生效时也照旧阻塞，不套用默认值。
func TestAsyncDefault_ExplicitOtherValuesStillBlock(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	const wf = "wf-e1-explicit"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	for _, v := range []any{true, "true", "", "maybe", 1} {
		text, elapsed := feedbackCall(t, srv, wf, "要等回复", map[string]any{"wait": v})
		if elapsed < blockedAfter {
			t.Fatalf("wait=%#v 应阻塞等回复，却在 %v 就返回了：\n%s", v, elapsed, text)
		}
		if strings.Contains(text, "已发布（不阻塞）") || strings.Contains(text, "wait_default:") {
			t.Fatalf("wait=%#v 不该套用默认值：\n%s", v, text)
		}
	}
	if n := len(noticesOf(t, srv, wf)); n != 0 {
		t.Fatalf("阻塞的汇报不该产生通知行，实际 %d 条", n)
	}
}

// 默认值只在「异步对话生效」时才有：同步、关闭过、hook 过期、没有 workflow_id 都照旧阻塞，回执里也没有任何新说明。
func TestAsyncDefault_NotAppliedWhenAsyncIsNotEffective(t *testing.T) {
	srv := setupRealTimeMCPServer(t)

	check := func(t *testing.T, wf string) {
		t.Helper()
		text, elapsed := feedbackCall(t, srv, wf, "没写 wait 的汇报", nil)
		if elapsed < blockedAfter {
			t.Fatalf("异步没生效时没写 wait 应照旧阻塞，却在 %v 就返回了：\n%s", elapsed, text)
		}
		for _, bad := range []string{"已发布（不阻塞）", "wait_default:", "wait_ignored:"} {
			if strings.Contains(text, bad) {
				t.Fatalf("不该出现 %q：\n%s", bad, text)
			}
		}
		if wf != "" {
			if n := len(noticesOf(t, srv, wf)); n != 0 {
				t.Fatalf("不该产生通知行，实际 %d 条", n)
			}
		}
	}

	t.Run("从未开启（同步）", func(t *testing.T) {
		const wf = "wf-e1-sync"
		seedRound(t, srv, wf)
		check(t, wf)
	})
	t.Run("开启过又关了", func(t *testing.T) {
		const wf = "wf-e1-disabled"
		seedRound(t, srv, wf)
		enableAsync(t, srv, wf)
		disableAsync(t, srv, wf)
		check(t, wf)
	})
	t.Run("hook 过期（异步开着但没有生效）", func(t *testing.T) {
		const wf = "wf-e1-stale"
		seedRound(t, srv, wf)
		now := time.Now()
		srv.store.RecordHookSeen(wf, now.Add(-3*time.Hour))
		on := true
		if _, err := srv.store.UpdateWorkflowMode(context.Background(), wf, store.ModePatch{Enabled: &on}, now); err != nil {
			t.Fatalf("开启异步失败: %v", err)
		}
		info, err := srv.store.WorkflowModeInfo(context.Background(), wf, time.Now())
		if err != nil || info.State.Effective {
			t.Fatalf("前提不成立：hook 过期时异步不该生效（err=%v effective=%v）", err, info.State.Effective)
		}
		check(t, wf)
	})
	t.Run("没有 workflow_id", func(t *testing.T) {
		check(t, "")
	})
}

// 退路开关：设置里关掉，没写 wait 就回到「一律阻塞」；显式 wait:false 不受影响；再打开 / 删掉键都恢复默认。
func TestAsyncDefault_SwitchOffRestoresOldBehavior(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	ctx := context.Background()
	const wf = "wf-e1-switch"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)

	// 没存过这个键：开。
	if !srv.store.AsyncDefaultNonBlocking(ctx) {
		t.Fatal("没存过开关时应按开（新默认）")
	}

	setAsyncDefault(t, srv, false)
	if srv.store.AsyncDefaultNonBlocking(ctx) {
		t.Fatal("存了 false 应读到关")
	}
	text, elapsed := feedbackCall(t, srv, wf, "开关关着，没写 wait", nil)
	if elapsed < blockedAfter || strings.Contains(text, "已发布（不阻塞）") || strings.Contains(text, "wait_default:") {
		t.Fatalf("开关关着时没写 wait 应照旧阻塞（%v）：\n%s", elapsed, text)
	}
	text, _ = feedbackCall(t, srv, wf, "开关关着，显式 wait:false", map[string]any{"wait": false})
	if !strings.Contains(text, "已发布（不阻塞）") {
		t.Fatalf("开关关着时显式 wait:false 仍应不阻塞：\n%s", text)
	}

	setAsyncDefault(t, srv, true)
	text, _ = feedbackCall(t, srv, wf, "开关打开，没写 wait", nil)
	if !strings.Contains(text, "已发布（不阻塞）") || headerLine(text, "wait_default:") == "" {
		t.Fatalf("开关打开后应恢复默认不阻塞：\n%s", text)
	}

	setAsyncDefault(t, srv, nil) // 把键删掉：回到「没存过」
	if !srv.store.AsyncDefaultNonBlocking(ctx) {
		t.Fatal("删掉键之后应回到默认开")
	}
}

// 默认值发布的通知同样可以带 level:key：限速、降级与 interactive_feedback(wait:false) 是同一套。
func TestAsyncDefault_KeyLevelWorksWithTheDefault(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	const wf = "wf-e1-key"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)

	for i := 0; i < model.KeyNoticeLimitPerHour; i++ {
		text, _ := feedbackCall(t, srv, wf, "重点 "+string(rune('A'+i)), map[string]any{"level": "key"})
		if !strings.Contains(text, "已发布（不阻塞）") {
			t.Fatalf("重点通知不该阻塞：\n%s", text)
		}
		if headerLine(text, "wait_default:") == "" || !strings.HasPrefix(headerLine(text, "level:"), "level: key") {
			t.Fatalf("应是默认值发布的重点通知：\n%s", text)
		}
		if headerLine(text, "level_ignored:") != "" {
			t.Fatalf("没写 wait 的重点通知不该再被说「已忽略」：\n%s", text)
		}
	}
	over, _ := feedbackCall(t, srv, wf, "第四条也想强调", map[string]any{"level": "key"})
	if headerLine(over, "level_downgraded:") == "" || strings.Contains(over, "level: key（重点通知）已发布") {
		t.Fatalf("超过上限应降为普通通知：\n%s", over)
	}
	keys := 0
	for _, n := range noticesOf(t, srv, wf) {
		if n.NoticeLevel == model.FeedbackNoticeLevelKey {
			keys++
		}
	}
	if keys != model.KeyNoticeLimitPerHour {
		t.Fatalf("落库的重点通知应正好 %d 条，实际 %d", model.KeyNoticeLimitPerHour, keys)
	}
}

func TestWaitUnsetParsing(t *testing.T) {
	cases := map[string]bool{
		``: true, `null`: true, ` null `: true,
		`false`: false, `true`: false, `"false"`: false, `"true"`: false, `""`: false, `"maybe"`: false, `0`: false, `1`: false,
	}
	for raw, want := range cases {
		if got := waitUnset([]byte(raw)); got != want {
			t.Errorf("waitUnset(%q) = %v，想要 %v", raw, got, want)
		}
	}
	// 与 explicitFalse 互斥：同一个值不会既是「没写」又是「显式 false」。
	for raw := range cases {
		if waitUnset([]byte(raw)) && explicitFalse([]byte(raw)) {
			t.Errorf("%q 不该同时是 unset 与 explicit false", raw)
		}
	}
}

// ---- chat send 的 level ----

func TestChatSend_LevelKeyMatchesInteractiveFeedback(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	const wf = "wf-e1-chat-key"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)

	// 不带 level：回执形状不变，没有 level_note。
	plain, _, isErr := chatCall(t, srv, map[string]any{"workflow_id": wf, "action": "send", "text": "普通消息", "project_directory": asyncTestProject})
	if isErr || plain["ok"] != true {
		t.Fatalf("send: %v", plain)
	}
	if _, has := plain["level_note"]; has {
		t.Fatalf("没传 level 时不该多 level_note 字段: %v", plain)
	}
	if note, _ := plain["note"].(string); !strings.Contains(note, "async_ask") || !strings.Contains(note, "wait:true") {
		t.Fatalf("send 回执的 note 应改指 async_ask / wait:true：%v", plain["note"])
	}

	// 共用一个小时 3 条的重点额度：chat 发 2 条，interactive_feedback(wait:false) 发 1 条，再发的都降级。
	for i, level := range []string{"key", " KEY "} {
		out, _, isErr := chatCall(t, srv, map[string]any{"workflow_id": wf, "action": "send", "text": "chat 重点 " + string(rune('A'+i)), "level": level, "project_directory": asyncTestProject})
		if isErr {
			t.Fatalf("send level=%q 失败: %v", level, out)
		}
		note, _ := out["level_note"].(string)
		if !strings.HasPrefix(note, "level: key（重点通知）已发布") {
			t.Fatalf("level=%q 应发成重点通知: %v", level, out)
		}
	}
	text, _ := feedbackCall(t, srv, wf, "interactive_feedback 重点", map[string]any{"wait": false, "level": "key"})
	if !strings.HasPrefix(headerLine(text, "level:"), "level: key") {
		t.Fatalf("第三条重点（interactive_feedback）应还在额度内：\n%s", text)
	}
	out, _, isErr := chatCall(t, srv, map[string]any{"workflow_id": wf, "action": "send", "text": "chat 第四条重点", "level": "key", "project_directory": asyncTestProject})
	if isErr {
		t.Fatalf("超额的 send 不该报错，应降级发布: %v", out)
	}
	chatNote, _ := out["level_note"].(string)
	if !strings.HasPrefix(chatNote, "level_downgraded:") {
		t.Fatalf("chat send 超额应降级（与 interactive_feedback 共用额度）: %v", out)
	}
	over, _ := feedbackCall(t, srv, wf, "interactive_feedback 超额重点", map[string]any{"wait": false, "level": "key"})
	if headerLine(over, "level_downgraded:") != chatNote {
		t.Fatalf("两条路径的降级说明应逐字一致：\nchat: %s\nfeedback: %s", chatNote, headerLine(over, "level_downgraded:"))
	}

	keys := 0
	for _, n := range noticesOf(t, srv, wf) {
		if n.NoticeLevel == model.FeedbackNoticeLevelKey {
			keys++
		}
	}
	if keys != model.KeyNoticeLimitPerHour {
		t.Fatalf("落库的重点通知应正好 %d 条，实际 %d", model.KeyNoticeLimitPerHour, keys)
	}
}

func TestChatSend_UnknownLevelIsIgnoredWithANote(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	const wf = "wf-e1-chat-bad"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	for _, level := range []any{"loud", 2, true} {
		out, _, isErr := chatCall(t, srv, map[string]any{"workflow_id": wf, "action": "send", "text": "level 写错了", "level": level, "project_directory": asyncTestProject})
		if isErr || out["ok"] != true {
			t.Fatalf("level=%v 写错不该拒掉整条消息: %v", level, out)
		}
		note, _ := out["level_note"].(string)
		if !strings.HasPrefix(note, "level_ignored:") {
			t.Fatalf("level=%v 应在 level_note 里说明已忽略: %v", level, out)
		}
	}
	for _, n := range noticesOf(t, srv, wf) {
		if n.NoticeLevel != "" {
			t.Fatalf("写错的 level 不该被当成重点: %+v", n)
		}
	}
	// level:"normal" 等同没传：不多字段。
	out, _, _ := chatCall(t, srv, map[string]any{"workflow_id": wf, "action": "send", "text": "显式 normal", "level": "normal", "project_directory": asyncTestProject})
	if _, has := out["level_note"]; has {
		t.Fatalf("level:normal 等同没传，不该多 level_note: %v", out)
	}
}

// ---- 说明文字：指引、工具说明与参数说明要和行为一致 ----

func TestE1_InstructionsAndSchemasDescribeTheNewDefault(t *testing.T) {
	// 指引的等待流程一节：发消息两种等价写法、默认不阻塞、阻塞要显式 wait:true、决策走 async_ask、chat read 含收件箱。
	for _, must := range []string{
		`chat(action:"send")`, "不写 wait 就是不阻塞", "wait:false", "wait:true", "level:\"key\"", "async_ask", "已包含收件箱",
	} {
		if !strings.Contains(waitFlowsInstructionsSection, must) {
			t.Errorf("等待流程一节应写明 %q", must)
		}
	}

	var fb struct {
		Properties map[string]struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(interactiveFeedbackSchema, &fb); err != nil {
		t.Fatal(err)
	}
	wait := fb.Properties["wait"].Description
	for _, must := range []string{"leaving wait out", "wait_default", "Pass true to block", "wait:false is ignored", "async_ask", "risk=L2"} {
		if !strings.Contains(wait, must) {
			t.Errorf("interactive_feedback 的 wait 说明应写明 %q：%s", must, wait)
		}
	}

	var ch struct {
		Properties map[string]struct {
			Type string   `json:"type"`
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(chatSchema, &ch); err != nil {
		t.Fatal(err)
	}
	lv, ok := ch.Properties["level"]
	if !ok || lv.Type != "string" || len(lv.Enum) != 2 || lv.Enum[0] != "normal" || lv.Enum[1] != "key" {
		t.Fatalf("chat 的参数里应有 level（normal / key）: %+v", lv)
	}

	var chatDesc string
	for _, d := range GetToolDefinitionsForPermissions(model.AllPermissions()) {
		if d.Name == "chat" {
			chatDesc = d.Description
		}
	}
	for _, must := range []string{"send {text, title?, phase?, level?}", "equivalent to interactive_feedback", "async_ask", "wait:true", "already includes everything workflow_context"} {
		if !strings.Contains(chatDesc, must) {
			t.Errorf("chat 工具说明应写明 %q", must)
		}
	}
}
