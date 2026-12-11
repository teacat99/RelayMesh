package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/chat"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// goneBrowserCall 直接调用处理函数，请求自带的上下文一开始就是取消状态：
// 这就是「请求已经通过了鉴权、在处理函数里排队等数据库连接时，用户刷新页面 / 关标签页 / 渲染进程崩溃」时处理函数看到的世界。
// （不走整套路由，因为鉴权中间件读凭据也用请求上下文，取消得太早会在到达处理函数之前就被 503 挡掉，测不到这里要守的东西。）
func goneBrowserCall(h gin.HandlerFunc, path string, params gin.Params, body any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	c.Params = params
	h(c)
	return w
}

// 追加指令：请求一旦被服务器读完，写入就必须做完，不能因为浏览器断开而丢掉（#345 / #346：2026-11-30 16:01 的 `POST …/append` 记成 499）。
// 回归守卫：把 AppendWorkflowFeedback 改回用 c.Request.Context()，这条会红（取消的上下文让 database/sql 直接放弃）。
func TestAppendSurvivesBrowserDisconnect(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	wf := "wf-gone-append"

	w := goneBrowserCall(srv.handler.AppendWorkflowFeedback, "/api/v1/workflows/"+wf+"/append",
		gin.Params{{Key: "workflow_id", Value: wf}}, map[string]any{"response_text": "断线前提交的话"})
	if w.Code != http.StatusOK {
		t.Fatalf("浏览器断开后追加仍应处理完并返回 200：%d %s", w.Code, w.Body.String())
	}
	items, err := st.ListInboxItems(context.Background(), wf)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ResponseText != "断线前提交的话" {
		t.Fatalf("追加的内容必须已经写进收件箱（恰好一条）：%+v", items)
	}
}

// 消息流里 1:1 会话的发送框（POST /conversations/wf:<id>/messages）是用户打字最多的入口，同样不能被浏览器断开掐断。
// 回归守卫：把 SendConversationMessage 改回用 c.Request.Context()，这条会红。
func TestSendConversationMessageSurvivesBrowserDisconnect(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	wf := "wf-gone-conv"

	w := goneBrowserCall(srv.handler.SendConversationMessage, "/api/v1/conversations/wf:"+wf+"/messages",
		gin.Params{{Key: "id", Value: "wf:" + wf}}, map[string]any{"text": "聊天框里断线前发的话"})
	if w.Code != http.StatusOK {
		t.Fatalf("浏览器断开后发送仍应处理完并返回 200：%d %s", w.Code, w.Body.String())
	}
	items, err := st.ListInboxItems(context.Background(), wf)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ResponseText != "聊天框里断线前发的话" {
		t.Fatalf("发送的内容必须已经写进收件箱（恰好一条）：%+v", items)
	}
}

// 群聊的发送框走同一套保护。
func TestSendGroupMessageSurvivesBrowserDisconnect(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	grp, err := st.CreateGroup(context.Background(), store.CreateGroupInput{Title: "断线群", CreatedBy: store.GroupHumanRef, Members: []string{"wf-gone-ga", "wf-gone-gb"}})
	if err != nil {
		t.Fatal(err)
	}

	w := goneBrowserCall(srv.handler.sendGroupMessage, "/api/v1/conversations/"+grp.ID+"/messages",
		gin.Params{{Key: "id", Value: grp.ID}}, map[string]any{"text": "群里断线前发的话"})
	if w.Code != http.StatusOK {
		t.Fatalf("浏览器断开后群发送仍应处理完并返回 200：%d %s", w.Code, w.Body.String())
	}
	page, err := srv.handler.chatService().ListGroup(context.Background(), grp.ID, chat.ListParams{Limit: 10})
	if err != nil {
		t.Fatalf("读回群消息失败：%v", err)
	}
	found := false
	for _, m := range page.Items {
		if strings.Contains(m.Text, "群里断线前发的话") {
			found = true
		}
	}
	if !found {
		t.Fatalf("群消息必须已经写进群里：%+v", page.Items)
	}
}

// 回复一轮待答会话（提交反馈）走同一套保护。
func TestSubmitFeedbackSurvivesBrowserDisconnect(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	if _, err := st.CreateFeedbackSession(context.Background(), store.CreateSessionInput{SessionID: "sess-gone-submit", WorkflowID: "wf-gone-submit", Title: "T", Summary: "S"}); err != nil {
		t.Fatal(err)
	}

	w := goneBrowserCall(srv.handler.SubmitFeedback, "/api/v1/sessions/sess-gone-submit/submit",
		gin.Params{{Key: "id", Value: "sess-gone-submit"}}, map[string]any{"response_text": "断线前的回复"})
	if w.Code != http.StatusOK {
		t.Fatalf("浏览器断开后提交仍应处理完并返回 200：%d %s", w.Code, w.Body.String())
	}
	got, err := st.GetFeedbackSession(context.Background(), "sess-gone-submit")
	if err != nil || got == nil {
		t.Fatalf("读回会话失败：%v", err)
	}
	if got.Status != "completed" || got.ResponseText != "断线前的回复" {
		t.Fatalf("回复必须已经写进会话：status=%q text=%q", got.Status, got.ResponseText)
	}
}
