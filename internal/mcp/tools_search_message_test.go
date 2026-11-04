package mcp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 「用户追加」检索类型（#303 B）：追加被智能体读取之后才进索引，撤回就出索引；
// 可见范围、权限与「会话轮次」一致：只在自己的项目里，且令牌要能读会话历史。

func inboxReadAs(t *testing.T, w *searchWorld, wf string) {
	t.Helper()
	res := inboxCall(t, w.srv, w.cred, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	if res.IsError {
		t.Fatalf("读取收件箱失败: %s", resultText(res))
	}
}

func messageHitsOf(out map[string]any) []map[string]any {
	var res []map[string]any
	for _, h := range searchHitsOf(out) {
		if fmt.Sprint(h["kind"]) == store.SearchKindMessage {
			res = append(res, h)
		}
	}
	return res
}

func TestSearchMessageKindAppearsOnlyAfterTheAgentReadsIt(t *testing.T) {
	w := newSearchWorld(t)
	text := "请改成按 " + searchProbe + " 排序，保留原来的筛选条件"
	q, err := w.st.QueueWorkflowFeedback(w.ctx, store.QueueFeedbackInput{WorkflowID: "wf-b", ResponseText: text, UserMessages: []string{"优先处理"}})
	if err != nil {
		t.Fatal(err)
	}
	onlyMsg := map[string]any{"query": searchProbe, "workflow_id": "wf-b", "kinds": []string{"message"}}

	out, isErr := w.call(onlyMsg)
	if isErr || out["status"] != "ok" {
		t.Fatalf("搜索应正常: %+v", out)
	}
	if n := len(messageHitsOf(out)); n != 0 {
		t.Fatalf("还在排队、没被读过的追加不能被检索到: %+v", out)
	}

	inboxReadAs(t, w, "wf-b")
	out, _ = w.call(onlyMsg)
	hits := messageHitsOf(out)
	if len(hits) != 1 {
		t.Fatalf("读取之后应能检索到这条追加: %+v", out)
	}
	h := hits[0]
	if h["ref"] != fmt.Sprint(q.ID) || h["workflow_id"] != "wf-b" || h["source"] != "keyword" {
		t.Fatalf("命中的指针不对: %+v", h)
	}
	if h["status"] != model.InboxStateDelivered {
		t.Fatalf("读取未确认的追加状态应是 delivered: %+v", h)
	}
	if !strings.Contains(fmt.Sprint(h["title"]), searchProbe) {
		t.Fatalf("标题应取正文开头: %+v", h)
	}
	// 快捷标签也在索引正文里，但绝不会把正文整段塞进命中（只有至多 200 字的摘要）
	if r := []rune(fmt.Sprint(h["snippet"])); len(r) > 200 {
		t.Fatalf("摘要不能超过 200 字: %d", len(r))
	}

	// 默认 kinds（不写）也包含它；确认之后状态变成 acked，仍然能搜到
	out, _ = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-b"})
	if searchKindCounts(out)[store.SearchKindMessage] != 1 {
		t.Fatalf("默认类型应包含用户追加: %v", searchKindCounts(out))
	}
	ack := inboxCall(t, w.srv, w.cred, "workflow_context", map[string]any{"action": "inbox_ack", "workflow_id": "wf-b"})
	if ack.IsError {
		t.Fatalf("确认失败: %s", resultText(ack))
	}
	out, _ = w.call(onlyMsg)
	if hits := messageHitsOf(out); len(hits) != 1 || hits[0]["status"] != model.InboxStateAcked {
		t.Fatalf("确认后仍应搜到，状态 acked: %+v", out)
	}

	// 快捷标签（只在网页上显示的标签）是可检索的正文
	out, _ = w.call(map[string]any{"query": "优先处理", "workflow_id": "wf-b", "kinds": []string{"message"}})
	if len(messageHitsOf(out)) != 1 {
		t.Fatalf("快捷标签应能检索到: %+v", out)
	}
}

func TestSearchMessageRetractedLeavesTheResults(t *testing.T) {
	w := newSearchWorld(t)
	q, err := w.st.QueueWorkflowFeedback(w.ctx, store.QueueFeedbackInput{WorkflowID: "wf-b", ResponseText: "撤回之前先看这条 " + searchProbe})
	if err != nil {
		t.Fatal(err)
	}
	inboxReadAs(t, w, "wf-b")
	args := map[string]any{"query": searchProbe, "workflow_id": "wf-b", "kinds": []string{"message"}}
	if out, _ := w.call(args); len(messageHitsOf(out)) != 1 {
		t.Fatalf("读取后应有 1 条命中: %+v", out)
	}
	if _, err := w.st.RevokeQueuedFeedback(w.ctx, q.ID); err != nil {
		t.Fatal(err)
	}
	out, isErr := w.call(args)
	if isErr || len(messageHitsOf(out)) != 0 {
		t.Fatalf("被撤回的追加必须立刻搜不到: %+v", out)
	}
}

func TestSearchMessageScopeAndSessionsPermission(t *testing.T) {
	w := newSearchWorld(t)
	// wf-b 属于项目 P，wf-x 属于项目 Q：各自读一条同样关键词的追加
	for _, wf := range []string{"wf-b", "wf-x"} {
		if _, err := w.st.QueueWorkflowFeedback(w.ctx, store.QueueFeedbackInput{WorkflowID: wf, ResponseText: "来自 " + wf + " 的追加 " + searchProbe}); err != nil {
			t.Fatal(err)
		}
		inboxReadAs(t, w, wf)
	}
	args := map[string]any{"query": searchProbe, "workflow_id": "wf-b", "kinds": []string{"message"}}
	out, _ := w.call(args)
	hits := messageHitsOf(out)
	if len(hits) != 1 || hits[0]["workflow_id"] != "wf-b" {
		t.Fatalf("项目 P 只能搜到自己项目里的追加: %+v", out)
	}
	args["workflow_id"] = "wf-x"
	out, _ = w.call(args)
	if hits := messageHitsOf(out); len(hits) != 1 || hits[0]["workflow_id"] != "wf-x" {
		t.Fatalf("项目 Q 只能搜到自己项目里的追加: %+v", out)
	}

	// 没有 Sessions 位的令牌：默认搜不到 message，也不能点名它
	noSessions := &CredentialContext{CredentialID: 12, CredentialName: "只能发反馈", Source: "db_credential", Permissions: model.Permissions{Feedback: true}, HostName: "h"}
	out, isErr := w.callAs(noSessions, map[string]any{"query": searchProbe, "workflow_id": "wf-b"})
	if isErr || searchKindCounts(out)[store.SearchKindMessage] != 0 || searchKindCounts(out)[store.SearchKindSession] != 0 {
		t.Fatalf("无 Sessions 位默认不应返回会话与追加: %+v", out)
	}
	out, isErr = w.callAs(noSessions, map[string]any{"query": searchProbe, "workflow_id": "wf-b", "kinds": []string{"message"}})
	if !isErr || searchErrCode(out) != "invalid_input" {
		t.Fatalf("无 Sessions 位点名 message 应是 invalid_input: %+v", out)
	}
}

func TestSearchMessageIgnoresSystemRowsAndQueuedRows(t *testing.T) {
	w := newSearchWorld(t)
	// 确认项答复这类系统行不是「用户追加」，读过也不进索引；还在排队的追加同理
	if _, err := w.st.QueueWorkflowFeedback(w.ctx, store.QueueFeedbackInput{WorkflowID: "wf-b", ResponseText: "系统答复 " + searchProbe, Kind: "answer"}); err != nil {
		t.Fatal(err)
	}
	inboxReadAs(t, w, "wf-b")
	if _, err := w.st.QueueWorkflowFeedback(w.ctx, store.QueueFeedbackInput{WorkflowID: "wf-b", ResponseText: "还在排队 " + searchProbe}); err != nil {
		t.Fatal(err)
	}
	out, _ := w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-b", "kinds": []string{"message"}})
	if hits := messageHitsOf(out); len(hits) != 0 {
		t.Fatalf("系统行与排队中的追加都不应被检索到: %+v", out)
	}
}
