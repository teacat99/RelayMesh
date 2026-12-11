package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 工作流编号的懒释放（#322）的接口层测试：网页新建时编号被已归档的会话占着 → 旧会话被整体移走、响应与事件写明去向；
// 取消归档时编号改回或保持。store 层的规则与不变量见 internal/store/workflow_release_test.go。

// seedArchivedForRelease 在库里造一条已归档的会话（n 轮），返回第一轮的会话编号。
func seedArchivedForRelease(t *testing.T, st *store.Store, wf string, n int) string {
	t.Helper()
	ctx := context.Background()
	var first string
	for i := 0; i < n; i++ {
		sess, err := st.CreateFeedbackSession(ctx, store.CreateSessionInput{
			WorkflowID: wf, ProjectDirectory: "/tmp/release-api", Title: "旧会话", Summary: "旧会话的正文",
		})
		if err != nil {
			t.Fatalf("建第 %d 轮: %v", i+1, err)
		}
		if first == "" {
			first = sess.ID
		}
		if err := st.DB().Model(&model.FeedbackSession{}).Where("id = ?", sess.ID).Update("status", "completed").Error; err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if err := st.DB().Model(&model.FeedbackSession{}).Where("workflow_id = ?", wf).Update("status", "archived").Error; err != nil {
		t.Fatal(err)
	}
	return first
}

func sseHas(msgs []string, event string, parts ...string) bool {
	for _, m := range msgs {
		if !strings.HasPrefix(m, "event: "+event+"\n") {
			continue
		}
		ok := true
		for _, p := range parts {
			if !strings.Contains(m, p) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func TestCreateWorkflow_ReleasesAnArchivedID(t *testing.T) {
	srv, st := setupTestAPIServer(t)
	seedArchivedForRelease(t, st, "wf-old-1", 2)
	sse := listenSSE(t, srv)

	code, out, raw := createWorkflowCall(t, srv, map[string]any{"title": "新会话", "workflow_id": "wf-old-1"})
	if code != http.StatusCreated {
		t.Fatalf("编号被已归档的会话占着时应能新建: %d %s", code, raw)
	}
	rel, _ := out["released"].(map[string]any)
	moved, _ := rel["moved_to"].(string)
	if rel["workflow_id"] != "wf-old-1" || !strings.HasPrefix(moved, "wf-old-1.arch-") || rel["rounds"] != float64(2) {
		t.Fatalf("响应里应写明旧会话去了哪里: %v", rel)
	}
	sess, _ := out["session"].(map[string]any)
	if _, ok := sess["released"]; ok {
		t.Errorf("会话载荷里不该带 released（它不是会话自己的属性）: %s", raw)
	}
	if sess["workflow_id"] != "wf-old-1" {
		t.Errorf("新会话应用原编号: %v", sess["workflow_id"])
	}

	var n int64
	st.DB().Model(&model.FeedbackSession{}).Where("workflow_id = ?", moved).Count(&n)
	if n != 2 {
		t.Errorf("旧会话的 2 轮应整体在新编号下: %d", n)
	}
	st.DB().Model(&model.FeedbackSession{}).Where("workflow_id = ?", "wf-old-1").Count(&n)
	if n != 1 {
		t.Errorf("原编号下应只有新会话这一行: %d", n)
	}

	msgs := drainSSE(sse)
	if !sseHas(msgs, "workflow_ids_changed", `"wf-old-1"`, `"`+moved+`"`, `"reason":"released"`) {
		t.Errorf("应广播 workflow_ids_changed（页面据此丢掉旧编号下的缓存）: %v", msgs)
	}
	if !sseHas(msgs, "session_updated", `"workflow_id":"wf-old-1"`) {
		t.Errorf("新会话照常广播 session_updated: %v", msgs)
	}
}

func TestCreateWorkflow_ActiveIDStillConflictsWithAReason(t *testing.T) {
	srv, st := setupTestAPIServer(t)
	seedArchivedForRelease(t, st, "wf-active-1", 1)
	if err := st.DB().Model(&model.FeedbackSession{}).Where("workflow_id = ?", "wf-active-1").Update("status", "completed").Error; err != nil {
		t.Fatal(err)
	}

	code, out, raw := createWorkflowCall(t, srv, map[string]any{"title": "撞编号", "workflow_id": "wf-active-1"})
	if code != http.StatusConflict {
		t.Fatalf("编号被没有归档的会话占着应返回 409: %d %s", code, raw)
	}
	msg, _ := out["error"].(string)
	if !strings.Contains(msg, "已存在") || !strings.Contains(msg, "没有归档") || !strings.Contains(msg, "归档之后") {
		t.Errorf("提示应是中文，写明原因与办法: %q", msg)
	}
}

func TestCreateWorkflow_BlockedReleaseSaysWhatToDo(t *testing.T) {
	srv, st := setupTestAPIServer(t)
	seedArchivedForRelease(t, st, "wf-blocked-1", 1)
	now := time.Now()
	if err := st.DB().Create(&model.ConfirmItem{WorkflowID: "wf-blocked-1", Seq: 1, Kind: "ask", Title: "要不要？", OptionsJSON: "[]", Status: model.ConfirmStatusPending, CreatedBy: "agent", CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	sse := listenSSE(t, srv)

	code, out, raw := createWorkflowCall(t, srv, map[string]any{"title": "新会话", "workflow_id": "wf-blocked-1"})
	if code != http.StatusConflict {
		t.Fatalf("还有待答复的确认卡时应返回 409: %d %s", code, raw)
	}
	msg, _ := out["error"].(string)
	if !strings.Contains(msg, "1 张待答复的确认卡") || !strings.Contains(msg, "处理之后再试") {
		t.Errorf("提示应写明拦下的原因与办法: %q", msg)
	}
	if got := drainSSE(sse); sseHas(got, "workflow_ids_changed") {
		t.Errorf("没有腾成就不该广播编号变化: %v", got)
	}
	var n int64
	st.DB().Model(&model.FeedbackSession{}).Where("workflow_id = ?", "wf-blocked-1").Count(&n)
	if n != 1 {
		t.Errorf("被拦下时旧会话应原样留着: %d", n)
	}
}

func TestUnarchiveAPI_RenamesBackOrKeepsTheNewID(t *testing.T) {
	srv, st := setupTestAPIServer(t)
	oldSess := seedArchivedForRelease(t, st, "wf-back-1", 2)
	code, out, raw := createWorkflowCall(t, srv, map[string]any{"title": "新会话", "workflow_id": "wf-back-1"})
	if code != http.StatusCreated {
		t.Fatalf("前置：新建失败: %d %s", code, raw)
	}
	moved, _ := out["released"].(map[string]any)["moved_to"].(string)
	newSess, _ := out["session"].(map[string]any)["session_id"].(string)
	sse := listenSSE(t, srv)

	// 原编号被新会话占着：用现在的编号恢复，写明原因，不合并。
	code, res, raw := ntfyCall(t, srv, http.MethodPost, "/api/v1/sessions/"+oldSess+"/unarchive", nil)
	if code != http.StatusOK {
		t.Fatalf("取消归档应成功: %d %s", code, raw)
	}
	notice, _ := res["notice"].(string)
	if res["workflow_id"] != moved || !strings.Contains(notice, "wf-back-1") || !strings.Contains(notice, "没有与那条合并") {
		t.Fatalf("原编号被占用时应写明: workflow_id=%v notice=%q", res["workflow_id"], notice)
	}
	if _, ok := res["renamed_from"]; ok {
		t.Errorf("没有改回原编号时不该有 renamed_from: %s", raw)
	}
	if got := drainSSE(sse); sseHas(got, "workflow_ids_changed") {
		t.Errorf("编号没变就不该广播编号变化: %v", got)
	}

	// 原编号空闲了（新会话被删掉）：再归档回去、再取消归档，就整体改回原编号。
	if err := st.DB().Model(&model.FeedbackSession{}).Where("workflow_id = ?", moved).Update("status", "archived").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := st.DeleteFeedbackSession(context.Background(), newSess); err != nil {
		t.Fatal(err) // 删掉占着原编号的新会话（同时清掉它的会话名等附属数据）
	}
	code, res, raw = ntfyCall(t, srv, http.MethodPost, "/api/v1/sessions/"+oldSess+"/unarchive", nil)
	if code != http.StatusOK {
		t.Fatalf("取消归档应成功: %d %s", code, raw)
	}
	if res["workflow_id"] != "wf-back-1" || res["renamed_from"] != moved || !strings.Contains(res["notice"].(string), "已按原编号恢复") {
		t.Fatalf("应改回原编号并写明: %s", raw)
	}
	sess, _ := res["session"].(map[string]any)
	if sess["workflow_id"] != "wf-back-1" || sess["status"] != "completed" {
		t.Errorf("返回的会话应在原编号下、已完成: %v", sess)
	}
	if _, ok := sess["original_workflow_id"]; ok {
		t.Errorf("改回之后不再带原编号记号: %v", sess)
	}
	if !sseHas(drainSSE(sse), "workflow_ids_changed", `"`+moved+`"`, `"wf-back-1"`, `"reason":"unarchived"`) {
		t.Errorf("改回原编号应广播编号变化")
	}

	// 没被腾过的会话：响应与以前一样，没有 notice。
	plain := seedArchivedForRelease(t, st, "wf-plain-1", 1)
	code, res, raw = ntfyCall(t, srv, http.MethodPost, "/api/v1/sessions/"+plain+"/unarchive", nil)
	if code != http.StatusOK || res["workflow_id"] != "wf-plain-1" {
		t.Fatalf("普通取消归档: %d %s", code, raw)
	}
	for _, k := range []string{"notice", "renamed_from"} {
		if _, ok := res[k]; ok {
			t.Errorf("没被腾过的会话取消归档不该有 %s: %s", k, raw)
		}
	}
}
