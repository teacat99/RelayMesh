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

// 重点消息「已确认」的静默回执（#377，D-568）在 MCP 层的行为：
//   - 异步会话里用户确认过的重点消息，智能体在下一次回执里读到一行 ack:（只出现一次、批量合并、不等于批准）；
//   - 它是静默的：不进收件箱、不计未读、hook 的轮询不会替智能体「读掉」它、同步会话与异步已降级时不出现也不被记成已告知；
//   - 回执头（interactive_feedback）、收件箱、chat read、其余任何工具的回执末尾，四处共用同一次认领，同一条确认只会出现一次。

// publishKey 发一条重点通知并返回落库的会话行。
func publishKey(t *testing.T, srv *Server, wf, title string) model.FeedbackSession {
	t.Helper()
	callNotice(t, srv, wf, "正文 "+title, map[string]any{"level": "key", "title": title})
	for _, n := range noticesOf(t, srv, wf) {
		if n.Title == title && n.NoticeLevel == model.FeedbackNoticeLevelKey {
			return n
		}
	}
	t.Fatalf("没找到刚发布的重点通知 %q", title)
	return model.FeedbackSession{}
}

// userAcks 模拟用户在网页上确认（确认接口只认网页登录，MCP 测试里直接走存储层）。
func userAcks(t *testing.T, srv *Server, id string, at time.Time) {
	t.Helper()
	if _, changed, err := srv.store.AckKeyNotice(context.Background(), id, at); err != nil || !changed {
		t.Fatalf("确认 %s 应生效: changed=%v err=%v", id, changed, err)
	}
}

// ackLines 取出一次工具回执里所有以 ack: 开头的行（不论在哪个文本块里）。
func ackLines(res toolCallResult) []string { return ackLinesOfText(resultText(res)) }

func ackLinesOfText(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "ack: ") {
			out = append(out, line)
		}
	}
	return out
}

func feedbackNotice(t *testing.T, srv *Server, wf, summary string) toolCallResult {
	t.Helper()
	res := inboxCall(t, srv, asyncCred(), "interactive_feedback", map[string]any{
		"workflow_id": wf, "summary": summary, "title": "进度", "project_directory": asyncTestProject, "wait": false,
	})
	if res.IsError {
		t.Fatalf("发布通知失败: %s", resultText(res))
	}
	return res
}

func toldAt(t *testing.T, srv *Server, id string) *time.Time {
	t.Helper()
	row, err := srv.store.GetFeedbackSession(context.Background(), id)
	if err != nil || row == nil {
		t.Fatalf("读取会话 %s 失败: %v", id, err)
	}
	return row.AckToldAt
}

// 核心：用户确认之后，智能体的下一条回执恰有一行 ack:（批量合并成一行、按确认时间从早到晚、写明不等于批准），再下一条没有；
// 库里记下已告知，网页收到 session_updated（卡片上的「智能体已知晓」据此翻转）。
func TestKeyAckLineAppearsOnceInTheNextReceiptAndBatchesIntoOneLine(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-ack-line"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	log := captureEvents(srv)
	now := time.Now()

	k1 := publishKey(t, srv, wf, "部署完成")
	k2 := publishKey(t, srv, wf, "迁移通过")

	// 还没确认：回执里没有 ack:
	if lines := ackLines(feedbackNotice(t, srv, wf, "普通进度 A")); len(lines) != 0 {
		t.Fatalf("没有确认时回执里不该有 ack: %v", lines)
	}

	// 故意先确认第二条再确认第一条：行里按确认时间从早到晚
	userAcks(t, srv, k2.ID, now.Add(-3*time.Minute))
	userAcks(t, srv, k1.ID, now.Add(-20*time.Second))
	res := feedbackNotice(t, srv, wf, "普通进度 B")
	lines := ackLines(res)
	if len(lines) != 1 {
		t.Fatalf("批量确认应合并成恰好一行 ack:，实际 %d 行: %v\n%s", len(lines), lines, resultText(res))
	}
	line := lines[0]
	for _, want := range []string{"用户已确认 2 条重点消息", "「迁移通过」（3 分钟前）", "「部署完成」（不到 1 分钟前）", "不等于批准", "无需回复"} {
		if !strings.Contains(line, want) {
			t.Fatalf("ack: 行缺少 %q：%s", want, line)
		}
	}
	if strings.Index(line, "迁移通过") > strings.Index(line, "部署完成") {
		t.Fatalf("应按确认时间从早到晚：%s", line)
	}
	// 位置：在回执头里（发布说明之前），且在 auth: 行之后
	text := resultText(res)
	at, pub, auth := strings.Index(text, "ack: "), strings.Index(text, "=== 已发布（不阻塞）==="), strings.Index(text, "\nauth: ")
	if at < 0 || pub < 0 || auth < 0 || !(auth < at && at < pub) {
		t.Fatalf("ack: 应在回执头里、auth: 之后、发布说明之前（auth=%d ack=%d pub=%d）：\n%s", auth, at, pub, text)
	}

	// 再下一条回执：没有了（只告知一次）
	if lines := ackLines(feedbackNotice(t, srv, wf, "普通进度 C")); len(lines) != 0 {
		t.Fatalf("已告知的确认不该再出现: %v", lines)
	}

	// 库里记下了已告知；网页收到每条各一个 session_updated，载荷带 ack_told_at
	for _, id := range []string{k1.ID, k2.ID} {
		if toldAt(t, srv, id) == nil {
			t.Fatalf("%s 应被记成已告知", id)
		}
	}
	seen := map[string]bool{}
	for _, e := range log.named("session_updated") {
		if s, ok := e.Payload.(*model.FeedbackSession); ok && s.AckToldAt != nil {
			seen[s.ID] = true
		}
	}
	if !seen[k1.ID] || !seen[k2.ID] {
		t.Fatalf("认领后应给网页推 session_updated（带 ack_told_at）：%v", seen)
	}

	// 之后又有新的确认：只补新的那一条
	k3 := publishKey(t, srv, wf, "回归通过")
	userAcks(t, srv, k3.ID, time.Now())
	lines = ackLines(feedbackNotice(t, srv, wf, "普通进度 D"))
	if len(lines) != 1 || !strings.Contains(lines[0], "用户已确认 1 条重点消息") || !strings.Contains(lines[0], "回归通过") || strings.Contains(lines[0], "部署完成") {
		t.Fatalf("之后的新确认只应补新的一条: %v", lines)
	}
}

// 静默：不进收件箱、不计未读、hook 的轮询既不被它打扰也不会替智能体「读掉」它；智能体自己读收件箱时才带出。
func TestKeyAckIsSilentAndHookPollsDoNotConsumeIt(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-ack-silent"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	cred := asyncCred()
	k := publishKey(t, srv, wf, "静默确认")
	userAcks(t, srv, k.ID, time.Now().Add(-time.Minute))

	// hook 轮询（reminder=true，source=hook）：没有未读、不提醒、没有 stop 追问文案，且不认领这条确认
	for i := 0; i < 2; i++ {
		peek := firstJSON(t, inboxCall(t, srv, cred, "workflow_context", map[string]any{
			"action": "inbox_peek", "workflow_id": wf, "source": "hook", "agent_event": "tool", "conversation_id": "conv-ack", "reminder": true,
		}))
		if peek["unread"].(float64) != 0 || peek["remind"].(bool) || peek["message"] != nil || peek["stop_message"] != nil {
			t.Fatalf("确认不该让 hook 提醒或追问: %+v", peek)
		}
	}
	if !srv.store.HasUntoldKeyNoticeAcks(context.Background(), wf, time.Now()) {
		t.Fatal("hook 的轮询不是智能体，不能替它认领确认")
	}
	sum, err := srv.store.InboxSummary(context.Background(), wf, time.Now())
	if err != nil || sum.Unread != 0 || sum.Delivered != 0 || sum.RetractNotices != 0 {
		t.Fatalf("确认不该在收件箱里留下任何东西: %+v %v", sum, err)
	}

	// 智能体自己读收件箱：最前面带出 ack:，收件箱本身仍是空的
	read := resultText(inboxCall(t, srv, cred, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf}))
	lines := ackLinesOfText(read)
	if len(lines) != 1 || !strings.Contains(lines[0], "静默确认") {
		t.Fatalf("读收件箱应带出一行 ack:：\n%s", read)
	}
	if !strings.Contains(read, "没有新的追加") || strings.Index(read, "ack: ") > strings.Index(read, "没有新的追加") {
		t.Fatalf("ack: 应在收件箱正文之前，且收件箱本身仍是空的：\n%s", read)
	}
	// 读过之后别处不再出现
	if lines := ackLines(feedbackNotice(t, srv, wf, "接着干活")); len(lines) != 0 {
		t.Fatalf("读收件箱时已告知，回执里不该再出现: %v", lines)
	}
	peek := firstJSON(t, inboxCall(t, srv, cred, "workflow_context", map[string]any{"action": "inbox_peek", "workflow_id": wf}))
	if peek["unread"].(float64) != 0 || peek["delivered"].(float64) != 0 {
		t.Fatalf("告知之后收件箱仍应是空的: %+v", peek)
	}
}

// 同步会话（以及异步已降级）里没有 ack: 行可以承载「已告知」：不出现，也不被悄悄记成已告知；重新异步生效后（新鲜期内）再告知一次。
func TestKeyAckIsNotClaimedWhileAsyncIsNotEffective(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-ack-sync"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	k := publishKey(t, srv, wf, "同步里不告知")
	userAcks(t, srv, k.ID, time.Now().Add(-time.Minute))

	disableAsync(t, srv, wf)
	// 回执头：同步的汇报（等到 1 秒超时返回）
	if lines := ackLinesOfText(seedRound(t, srv, wf)); len(lines) != 0 {
		t.Fatalf("同步会话的回执里不该有 ack:: %v", lines)
	}
	// 其余工具的回执末尾
	res := inboxCall(t, srv, asyncCred(), "workflow_context", map[string]any{"action": "checkpoint_list", "workflow_id": wf})
	if lines := ackLines(res); len(lines) != 0 {
		t.Fatalf("同步会话里其余工具的回执也不该有 ack:: %v", lines)
	}
	if toldAt(t, srv, k.ID) != nil {
		t.Fatal("同步会话里不该把确认记成已告知（智能体并没有读到）")
	}

	enableAsync(t, srv, wf)
	lines := ackLines(feedbackNotice(t, srv, wf, "又异步了"))
	if len(lines) != 1 || !strings.Contains(lines[0], "同步里不告知") {
		t.Fatalf("重新异步生效后应补告知一次: %v", lines)
	}
	if toldAt(t, srv, k.ID) == nil {
		t.Fatal("补告知之后应记成已告知")
	}
}

// 下一次工具调用不论是哪个工具都能读到：回执末尾追加一个独立的 ack: 文本块（不碰坏 JSON 回执），之后不再出现。
func TestKeyAckRidesOnTheNextToolCallWhicheverToolItIs(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-ack-any-tool"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	k := publishKey(t, srv, wf, "任意工具带出")
	userAcks(t, srv, k.ID, time.Now().Add(-time.Minute))

	// 不带 workflow_id 的调用不认领（不知道是哪个工作流）
	_ = inboxCall(t, srv, asyncCred(), "get_system_info", map[string]any{})
	if !srv.store.HasUntoldKeyNoticeAcks(context.Background(), wf, time.Now()) {
		t.Fatal("没带 workflow_id 的调用不该认领确认")
	}

	res := inboxCall(t, srv, asyncCred(), "workflow_context", map[string]any{"action": "checkpoint_list", "workflow_id": wf})
	last := res.Content[len(res.Content)-1]
	if last.Type != "text" || !strings.HasPrefix(last.Text, "ack: ") || !strings.Contains(last.Text, "任意工具带出") {
		t.Fatalf("回执末尾应追加一个 ack: 文本块: %+v", res.Content)
	}
	if len(ackLines(res)) != 1 {
		t.Fatalf("恰好一行 ack:: %v", ackLines(res))
	}
	var first any
	if err := json.Unmarshal([]byte(res.Content[0].Text), &first); err != nil {
		t.Fatalf("追加的文本块不能碰坏第一块的 JSON 回执: %v\n%s", err, res.Content[0].Text)
	}

	// 之后任何工具、任何回执头都不再出现
	again := inboxCall(t, srv, asyncCred(), "workflow_context", map[string]any{"action": "checkpoint_list", "workflow_id": wf})
	if lines := ackLines(again); len(lines) != 0 {
		t.Fatalf("同一条确认只告知一次: %v", lines)
	}
	if lines := ackLines(feedbackNotice(t, srv, wf, "接着干活")); len(lines) != 0 {
		t.Fatalf("同一条确认只告知一次: %v", lines)
	}
}

// 出错的调用不认领（智能体没读到东西）。
func TestKeyAckIsNotClaimedByAFailedCall(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-ack-err"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	k := publishKey(t, srv, wf, "出错不认领")
	userAcks(t, srv, k.ID, time.Now().Add(-time.Minute))

	res := inboxCall(t, srv, asyncCred(), "workflow_context", map[string]any{"action": "no_such_action", "workflow_id": wf})
	if !res.IsError {
		t.Fatalf("前置：未知动作应出错: %s", resultText(res))
	}
	if len(ackLines(res)) != 0 || !srv.store.HasUntoldKeyNoticeAcks(context.Background(), wf, time.Now()) {
		t.Fatal("出错的调用既不该带 ack:，也不该认领确认")
	}
}

// chat read：返回里带 ack 与结构化的 acked_notices，只出现一次；确认不是消息，不影响 messages 与 note；回执末尾不再重复一块。
func TestKeyAckInChatReadIsStructuredAndOnlyOnce(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-ack-chat"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	k := publishKey(t, srv, wf, "chat 里带出")
	ackedAt := time.Now().Add(-2 * time.Minute)
	userAcks(t, srv, k.ID, ackedAt)

	res := inboxCall(t, srv, asyncCred(), "chat", map[string]any{"workflow_id": wf, "action": "read"})
	if res.IsError {
		t.Fatalf("chat read 失败: %s", resultText(res))
	}
	out := firstJSON(t, res)
	ack, _ := out["ack"].(string)
	if !strings.HasPrefix(ack, "ack: 用户已确认 1 条重点消息") || !strings.Contains(ack, "chat 里带出") {
		t.Fatalf("chat read 应带 ack 一行: %+v", out)
	}
	entries, _ := out["acked_notices"].([]any)
	if len(entries) != 1 {
		t.Fatalf("acked_notices 应有 1 条: %+v", out)
	}
	e, _ := entries[0].(map[string]any)
	if e["session_id"] != k.ID || e["title"] != "chat 里带出" || e["acked_at"] == nil {
		t.Fatalf("条目应带 session_id / title / acked_at: %+v", e)
	}
	if msgs, _ := out["messages"].([]any); len(msgs) != 0 || out["note"] != "没有新消息。" {
		t.Fatalf("确认不是消息，不该出现在 messages 里，note 也照旧: %+v", out)
	}
	if len(res.Content) != 1 {
		t.Fatalf("chat read 已经带出确认，回执末尾不该再重复一块: %d 块", len(res.Content))
	}

	// 再读一次：没有了
	again := firstJSON(t, inboxCall(t, srv, asyncCred(), "chat", map[string]any{"workflow_id": wf, "action": "read"}))
	if _, has := again["ack"]; has {
		t.Fatalf("只告知一次: %+v", again)
	}
	if _, has := again["acked_notices"]; has {
		t.Fatalf("只告知一次: %+v", again)
	}
}

// 工作流各管各的；窗口外（超过新鲜期）的确认永远不告知。
func TestKeyAckIsWorkflowScopedAndStaleIsNeverTold(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wfA, wfB = "wf-ack-a", "wf-ack-b"
	for _, wf := range []string{wfA, wfB} {
		seedRound(t, srv, wf)
		enableAsync(t, srv, wf)
	}
	ka := publishKey(t, srv, wfA, "甲工作流的确认")
	userAcks(t, srv, ka.ID, time.Now().Add(-time.Minute))
	if lines := ackLines(feedbackNotice(t, srv, wfB, "乙在干活")); len(lines) != 0 {
		t.Fatalf("别的工作流的确认不该出现在这里: %v", lines)
	}
	if lines := ackLines(feedbackNotice(t, srv, wfA, "甲在干活")); len(lines) != 1 {
		t.Fatalf("自己的确认应出现: %v", lines)
	}

	stale := publishKey(t, srv, wfB, "三天前确认")
	userAcks(t, srv, stale.ID, time.Now().Add(-store.KeyAckTellWindow-time.Hour))
	if lines := ackLines(feedbackNotice(t, srv, wfB, "乙又在干活")); len(lines) != 0 {
		t.Fatalf("超过新鲜期的确认不告知: %v", lines)
	}
	if toldAt(t, srv, stale.ID) != nil {
		t.Fatal("窗口外的确认不该被伪造成已告知")
	}
}

// 超过三条只点名前三条，开头写总数；仍是一行。
func TestKeyAckBatchOverThreeNamesFirstThreeOnOneLine(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-ack-many"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	now := time.Now()
	// 每小时最多 3 条重点通知的限速是发布时的事：这里直接走存储层放宽限速，造 5 条
	for i, name := range []string{"一", "二", "三", "四", "五"} {
		n, err := srv.store.CreateNoticeSession(context.Background(), store.CreateSessionInput{
			WorkflowID: wf, ProjectDirectory: asyncTestProject, Title: "条目" + name, Summary: "正文",
			NoticeLevel: model.FeedbackNoticeLevelKey, KeyNoticeLimit: 100, KeyNoticeWindow: time.Hour,
		})
		if err != nil {
			t.Fatal(err)
		}
		userAcks(t, srv, n.ID, now.Add(-time.Duration(5-i)*time.Minute))
	}
	lines := ackLines(feedbackNotice(t, srv, wf, "接着干活"))
	if len(lines) != 1 {
		t.Fatalf("应合并成一行: %v", lines)
	}
	if !strings.Contains(lines[0], "用户已确认 5 条重点消息（列出前 3 条）") || !strings.Contains(lines[0], "「条目一」") ||
		!strings.Contains(lines[0], "「条目三」") || strings.Contains(lines[0], "条目四") {
		t.Fatalf("只点名前三条、开头写总数: %s", lines[0])
	}
}

// 历史里能查到哪些重点消息被确认过（ack: 行只告知一次，错过了的智能体可以回头看）；没确认的、普通通知没有这个字段。
func TestSessionHistoryShowsAckedAtOnlyForAckedKeyNotices(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-ack-history"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	acked := publishKey(t, srv, wf, "已确认的重点")
	publishKey(t, srv, wf, "没确认的重点")
	callNotice(t, srv, wf, "普通进度", map[string]any{"title": "普通通知"})
	userAcks(t, srv, acked.ID, time.Now().Add(-time.Minute))

	hist := historyCall(t, srv, map[string]any{"workflow_id": wf})
	items, _ := hist["history"].([]any)
	found := 0
	for _, raw := range items {
		it, _ := raw.(map[string]any)
		if it["kind"] != "notice" {
			continue
		}
		found++
		_, has := it["acked_at"]
		switch it["title"] {
		case "已确认的重点":
			if !has {
				t.Errorf("已确认的重点消息应带 acked_at: %+v", it)
			}
		default:
			if has {
				t.Errorf("没确认的重点 / 普通通知不该有 acked_at: %+v", it)
			}
		}
	}
	if found != 3 {
		t.Fatalf("应在历史里看到 3 条通知，实际 %d：%+v", found, hist)
	}
}
