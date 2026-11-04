package mcp

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// workflow_context 的 inbox_get（#303 B）：只读地按编号打开一条历史追加。

func sessionsCred() *CredentialContext {
	return &CredentialContext{CredentialName: "agent", Permissions: model.Permissions{Feedback: true, Sessions: true}, Source: "db_credential"}
}

// inboxGet 调 inbox_get，返回工具输出的第一块文字（不含回执末尾的 inbox: 提示块）与是否工具错误。
func inboxGet(t *testing.T, srv *Server, cred *CredentialContext, args map[string]any) (string, bool) {
	t.Helper()
	full := map[string]any{"action": "inbox_get"}
	for k, v := range args {
		full[k] = v
	}
	res := inboxCall(t, srv, cred, "workflow_context", full)
	if len(res.Content) == 0 {
		t.Fatal("inbox_get 没有内容")
	}
	return res.Content[0].Text, res.IsError
}

func inboxPeek(t *testing.T, srv *Server, cred *CredentialContext, wf string) map[string]any {
	t.Helper()
	return firstJSON(t, inboxCall(t, srv, cred, "workflow_context", map[string]any{"action": "inbox_peek", "workflow_id": wf}))
}

func TestInboxGet_OpensAReadMessageWithoutChangingAnyState(t *testing.T) {
	srv := setupTestMCPServer(t)
	cred := sessionsCred()
	wf := "wf-get"
	body := "请把导出按钮挪到右上角，别的不要动"
	id := queueInbox(t, srv, wf, body)

	// 还没被读过：不给正文，也不会因此被标为已送达
	text, isErr := inboxGet(t, srv, cred, map[string]any{"workflow_id": wf, "id": id})
	if isErr || !strings.Contains(text, "还没有被读取过") || strings.Contains(text, body) {
		t.Fatalf("没读过的追加不应给正文: %v\n%s", isErr, text)
	}
	if !strings.Contains(text, `workflow_context(action: "inbox"`) {
		t.Fatalf("应指引去用 inbox 读取:\n%s", text)
	}
	if p := inboxPeek(t, srv, cred, wf); p["unread"].(float64) != 1 || p["delivered"].(float64) != 0 {
		t.Fatalf("inbox_get 不能把没读过的追加标成已送达: %+v", p)
	}

	// 读取之后可以按编号反复打开，状态与读取前后完全一致
	inboxCall(t, srv, cred, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	for i := 0; i < 2; i++ {
		text, isErr = inboxGet(t, srv, cred, map[string]any{"workflow_id": wf, "id": id})
		if isErr {
			t.Fatalf("打开失败: %s", text)
		}
		for _, want := range []string{body, fmt.Sprintf("追加 #%d", id), "不是新的指令", "已读取，尚未确认", "只读"} {
			if !strings.Contains(text, want) {
				t.Fatalf("第 %d 次打开缺少 %q:\n%s", i+1, want, text)
			}
		}
	}
	if p := inboxPeek(t, srv, cred, wf); p["unread"].(float64) != 0 || p["delivered"].(float64) != 1 {
		t.Fatalf("inbox_get 不能改变读取状态: %+v", p)
	}

	// 确认之后仍可打开，状态变成「已确认」；收件箱保持清空
	ack := firstJSON(t, inboxCall(t, srv, cred, "workflow_context", map[string]any{"action": "inbox_ack", "workflow_id": wf}))
	if ack["acked"].(float64) != 1 {
		t.Fatalf("应确认 1 条: %+v", ack)
	}
	text, _ = inboxGet(t, srv, cred, map[string]any{"workflow_id": wf, "id": id})
	if !strings.Contains(text, body) || !strings.Contains(text, "已确认") {
		t.Fatalf("确认后应仍能打开且状态是已确认:\n%s", text)
	}
	if p := inboxPeek(t, srv, cred, wf); p["unread"].(float64) != 0 || p["delivered"].(float64) != 0 {
		t.Fatalf("确认后收件箱应是空的: %+v", p)
	}
}

func TestInboxGet_RetractedUnknownAndForeignMessagesLeakNothing(t *testing.T) {
	srv := setupTestMCPServer(t)
	cred := sessionsCred()
	ctx := context.Background()
	wf := "wf-leak"

	readThenRetract := queueInbox(t, srv, wf, "读过又被撤回的话")
	inboxCall(t, srv, cred, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	if _, err := srv.store.RevokeQueuedFeedback(ctx, readThenRetract); err != nil {
		t.Fatal(err)
	}
	silentlyRevoked := queueInbox(t, srv, wf, "从没被读过就撤回的话")
	if _, err := srv.store.RevokeQueuedFeedback(ctx, silentlyRevoked); err != nil {
		t.Fatal(err)
	}
	foreign := queueInbox(t, srv, "wf-other", "别的工作流的秘密追加")
	inboxCall(t, srv, cred, "workflow_context", map[string]any{"action": "inbox", "workflow_id": "wf-other"})
	answer, err := srv.store.QueueWorkflowFeedback(ctx, store.QueueFeedbackInput{WorkflowID: wf, ResponseText: "确认项答复的系统行", Kind: "answer"})
	if err != nil {
		t.Fatal(err)
	}

	text, isErr := inboxGet(t, srv, cred, map[string]any{"workflow_id": wf, "ids": []any{readThenRetract, silentlyRevoked, foreign, answer.ID, 99999}})
	if isErr {
		t.Fatalf("逐条报告而不是整体报错: %s", text)
	}
	if !strings.Contains(text, fmt.Sprintf("追加 #%d：已被用户撤回", readThenRetract)) {
		t.Fatalf("读过又撤回的应只告知撤回:\n%s", text)
	}
	for _, id := range []uint{silentlyRevoked, foreign, answer.ID, 99999} {
		if !strings.Contains(text, fmt.Sprintf("追加 #%d：找不到", id)) {
			t.Fatalf("追加 #%d 应报「找不到」（不泄露它是否存在）:\n%s", id, text)
		}
	}
	for _, secret := range []string{"读过又被撤回的话", "从没被读过就撤回的话", "别的工作流的秘密追加", "确认项答复的系统行"} {
		if strings.Contains(text, secret) {
			t.Fatalf("输出里不应出现 %q:\n%s", secret, text)
		}
	}
}

func TestInboxGet_ArgumentsPermissionAndLimits(t *testing.T) {
	srv := setupTestMCPServer(t)
	cred := sessionsCred()
	wf := "wf-args"
	a := queueInbox(t, srv, wf, "第一条追加")
	b := queueInbox(t, srv, wf, "第二条追加")
	inboxCall(t, srv, cred, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})

	// 编号的常见写法都认：数字、"#12"、列表，id 与 ids 合并后去重
	text, isErr := inboxGet(t, srv, cred, map[string]any{"workflow_id": wf, "id": fmt.Sprintf("#%d", a), "ids": []any{a, fmt.Sprint(b)}})
	if isErr || strings.Count(text, "第一条追加") != 1 || strings.Count(text, "第二条追加") != 1 {
		t.Fatalf("两条各出现一次: %v\n%s", isErr, text)
	}

	// 参数错误
	for name, args := range map[string]map[string]any{
		"缺 workflow_id": {"id": a},
		"缺 id":          {"workflow_id": wf},
		"id 不是正整数":      {"workflow_id": wf, "id": 0},
		"一次超过 5 条":      {"workflow_id": wf, "ids": []any{1, 2, 3, 4, 5, 6}},
	} {
		if text, isErr := inboxGet(t, srv, cred, args); !isErr {
			t.Fatalf("%s 应是工具错误: %s", name, text)
		}
	}

	// 恰好 5 条可以
	if text, isErr := inboxGet(t, srv, cred, map[string]any{"workflow_id": wf, "ids": []any{1, 2, 3, 4, 5}}); isErr {
		t.Fatalf("5 条应被接受: %s", text)
	}

	// 没有 Sessions 位的令牌不能读历史追加（与读会话历史同一套权限）
	if text, isErr := inboxGet(t, srv, feedbackCred(), map[string]any{"workflow_id": wf, "id": a}); !isErr || strings.Contains(text, "第一条追加") {
		t.Fatalf("没有 Sessions 位应被拒绝且不泄露正文: %v %s", isErr, text)
	}
}

func TestInboxGet_VeryLongMessagesAreClipped(t *testing.T) {
	srv := setupTestMCPServer(t)
	cred := sessionsCred()
	wf := "wf-long"
	long := strings.Repeat("字", inboxGetMaxRunes) + "尾巴标记"
	id := queueInbox(t, srv, wf, long)
	inboxCall(t, srv, cred, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})

	text, isErr := inboxGet(t, srv, cred, map[string]any{"workflow_id": wf, "id": id})
	if isErr {
		t.Fatalf("打开失败: %s", text)
	}
	if strings.Contains(text, "尾巴标记") || !strings.Contains(text, fmt.Sprintf("只给了前 %d 个字", inboxGetMaxRunes)) {
		t.Fatalf("超长正文应截断并说明:\n%.200s", text)
	}
}

func TestInboxGet_StateLineSaysHowTheMessageWasReadAndWhereItStands(t *testing.T) {
	sent := time.Date(2026, 11, 3, 9, 30, 0, 0, time.Local)
	for _, c := range []struct {
		name  string
		state string
		via   string
		want  []string
	}{
		{"已确认·读取", model.InboxStateAcked, store.InboxViaTool, []string{"已确认", "由智能体主动读取", "2026-11-03 09:30"}},
		{"已读未确认·hook", model.InboxStateDelivered, store.InboxViaHook, []string{"已读取，尚未确认", "经 hook 提醒后读取"}},
		{"已读未确认·回执提示行", model.InboxStateDelivered, store.InboxViaReceipt, []string{"经回执里的 inbox: 提示行读取"}},
		{"已读未确认·随交互带走", model.InboxStateDelivered, store.InboxViaFeedback, []string{"随智能体的一次交互带走"}},
		{"过期", model.InboxStateExpired, "", []string{"已过期（从未送达给智能体）"}},
	} {
		line := inboxGetStateLine(model.QueuedFeedback{State: c.state, DeliveredVia: c.via, CreatedAt: sent})
		for _, w := range c.want {
			if !strings.Contains(line, w) {
				t.Fatalf("%s：状态行缺少 %q: %s", c.name, w, line)
			}
		}
	}
}

func TestInboxGet_IsAdvertisedAndIsAReadOnlyAction(t *testing.T) {
	var found bool
	for _, def := range GetToolDefinitionsForPermissions(model.AllPermissions()) {
		if def.Name != "workflow_context" {
			continue
		}
		found = true
		raw := string(def.InputSchema)
		if !strings.Contains(raw, `"inbox_get"`) || !strings.Contains(raw, `"id"`) {
			t.Fatal("workflow_context 的 schema 应带 inbox_get 动作与 id 参数")
		}
		if !strings.Contains(def.Description, "inbox_get") {
			t.Fatal("workflow_context 的说明应介绍 inbox_get")
		}
	}
	if !found {
		t.Fatal("没找到 workflow_context")
	}
	if aclIsWrite("workflow_context", "inbox_get") {
		t.Fatal("inbox_get 是只读动作，不该按写操作过 ACL 闸")
	}
}
