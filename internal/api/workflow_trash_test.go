package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 会话回收站的 REST 接口（#292）：只有网页登录会话能用（MCP 令牌 403）、预览与拦截、名字核对、移进回收站 / 列表 / 恢复的完整流程、
// 审计只记数量不记正文、SSE 事件，以及到期清理会记 system 审计。

const trashAPIName = "要删除的归档会话"

// archivedWorkflow 在库里造一条已归档的会话（2 轮，带自定义会话名）。
func (e *cfEnv) archivedWorkflow(t *testing.T, wf string) {
	t.Helper()
	ctx := context.Background()
	for i, title := range []string{"第一轮", "第二轮"} {
		sess, err := e.srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{
			WorkflowID: wf, ProjectDirectory: "/tmp/trash-api", Title: title, Summary: "机密正文-" + title,
		})
		if err != nil {
			t.Fatalf("建第 %d 轮: %v", i+1, err)
		}
		if err := e.srv.store.DB().Model(&model.FeedbackSession{}).Where("id = ?", sess.ID).Update("status", "completed").Error; err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if err := e.srv.store.DB().Model(&model.FeedbackSession{}).Where("workflow_id = ?", wf).Update("status", "archived").Error; err != nil {
		t.Fatal(err)
	}
	if err := e.srv.store.DB().Create(&model.SystemSetting{Key: "wf_custom_title:" + wf, Value: trashAPIName, UpdatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
}

func (e *cfEnv) roundCount(t *testing.T, wf string) int64 {
	t.Helper()
	var n int64
	if err := e.srv.store.DB().Model(&model.FeedbackSession{}).Where("workflow_id = ?", wf).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *cfEnv) auditActions(t *testing.T, action string) []model.AuditEvent {
	t.Helper()
	evs, err := e.srv.store.ListAuditEvents(context.Background(), store.AuditFilter{Action: action, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func TestTrashAPI_OnlyForWebUsers(t *testing.T) {
	e := newCfEnv(t)
	const wf = "wf-trash-auth"
	e.archivedWorkflow(t, wf)

	calls := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/v1/workflows/" + wf + "/trash-preview", nil},
		{"POST", "/api/v1/workflows/" + wf + "/trash", map[string]string{"confirm_name": trashAPIName}},
		{"GET", "/api/v1/trash/workflows", nil},
		{"POST", "/api/v1/trash/workflows/1/restore", nil},
	}
	for _, c := range calls {
		if res := wiredCall(e.srv, c.method, c.path, c.body); res.Code != http.StatusUnauthorized {
			t.Errorf("匿名 %s %s 应 401，实际 %d %s", c.method, c.path, res.Code, res.Raw)
		}
		for name, tok := range map[string]string{"环境变量 MCP 令牌": wiredMCPToken, "凭据库令牌": e.cred} {
			res := wiredCall(e.srv, c.method, c.path, c.body, "Authorization", "Bearer "+tok)
			if res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
				t.Errorf("%s 调 %s %s 应 403 mcp_token_forbidden（智能体不能删会话），实际 %d %s", name, c.method, c.path, res.Code, res.Raw)
			}
		}
	}
	if n := e.roundCount(t, wf); n != 2 {
		t.Fatalf("被拒绝的请求什么也不该动: 轮数 %d", n)
	}
	if list, _ := e.srv.store.ListWorkflowTrash(context.Background()); len(list) != 0 {
		t.Fatalf("被拒绝的请求不该产生回收站条目: %+v", list)
	}
}

func TestTrashAPI_FlowPreviewTrashListRestore(t *testing.T) {
	e := newCfEnv(t)
	const wf = "wf-trash-flow"
	e.archivedWorkflow(t, wf)
	events := watchSSE(t, e.srv)
	events()

	prev := e.call("GET", "/api/v1/workflows/"+wf+"/trash-preview", nil)
	if prev.Code != http.StatusOK || prev.str("confirm_name") != trashAPIName || prev.Body["rounds"] != float64(2) ||
		prev.Body["retention_days"] != float64(30) {
		t.Fatalf("预览不对: %d %s", prev.Code, prev.Raw)
	}
	if bl, _ := prev.Body["blockers"].([]any); len(bl) != 0 {
		t.Fatalf("没有拦截时 blockers 应为空: %s", prev.Raw)
	}
	if res := e.call("GET", "/api/v1/workflows/nope/trash-preview", nil); res.Code != http.StatusNotFound {
		t.Fatalf("不存在的会话预览应 404: %d %s", res.Code, res.Raw)
	}

	// 名字不对 / 没有请求体：400，什么都不删
	if res := e.call("POST", "/api/v1/workflows/"+wf+"/trash", map[string]string{"confirm_name": "别的"}); res.Code != http.StatusBadRequest ||
		!strings.Contains(res.str("error"), "不一致") {
		t.Fatalf("名字不对应 400: %d %s", res.Code, res.Raw)
	}
	if res := e.call("POST", "/api/v1/workflows/"+wf+"/trash", nil); res.Code != http.StatusBadRequest {
		t.Fatalf("缺请求体应 400: %d %s", res.Code, res.Raw)
	}
	if n := e.roundCount(t, wf); n != 2 {
		t.Fatalf("名字不对时轮数应不变: %d", n)
	}
	if got := strings.Join(events(), ""); strings.Contains(got, "workflow_trashed") {
		t.Fatalf("没删成不该广播 workflow_trashed: %q", got)
	}

	res := e.call("POST", "/api/v1/workflows/"+wf+"/trash", map[string]string{"confirm_name": trashAPIName})
	if res.Code != http.StatusOK || res.str("status") != "ok" {
		t.Fatalf("移进回收站应 200: %d %s", res.Code, res.Raw)
	}
	entry, _ := res.Body["trash"].(map[string]any)
	if entry == nil || entry["workflow_id"] != wf || entry["title"] != trashAPIName || entry["rounds"] != float64(2) ||
		entry["days_left"] != float64(30) || entry["id"] == nil {
		t.Fatalf("响应里的回收站条目不对: %s", res.Raw)
	}
	if _, leaked := entry["Payload"]; leaked || strings.Contains(res.Raw, "机密正文") {
		t.Fatalf("响应里不该带快照正文: %s", res.Raw)
	}
	trashID := int(entry["id"].(float64))
	if n := e.roundCount(t, wf); n != 0 {
		t.Fatalf("移进回收站后原表里不该还有轮次: %d", n)
	}
	got := strings.Join(events(), "")
	if !strings.Contains(got, "event: workflow_trashed") || !strings.Contains(got, `"workflow_id":"`+wf+`"`) {
		t.Fatalf("应广播 workflow_trashed: %q", got)
	}
	// 审计：只记数量，不含正文
	evs := e.auditActions(t, model.AuditSessionTrash)
	if len(evs) != 1 || evs[0].ScopeRef != wf || evs[0].Target != trashAPIName || strings.Contains(evs[0].Detail, "机密") || !strings.Contains(evs[0].Detail, `"rounds":2`) {
		t.Fatalf("应记一条 session.trash 审计（只含数量）: %+v", evs)
	}

	list := e.call("GET", "/api/v1/trash/workflows", nil)
	items, _ := list.Body["items"].([]any)
	if list.Code != http.StatusOK || len(items) != 1 || list.Body["retention_days"] != float64(30) || strings.Contains(list.Raw, "机密正文") {
		t.Fatalf("最近删除列表不对: %d %s", list.Code, list.Raw)
	}
	if it, _ := items[0].(map[string]any); it["workflow_id"] != wf || it["days_left"] != float64(30) || it["size_bytes"].(float64) <= 0 {
		t.Fatalf("列表条目不对: %s", list.Raw)
	}
	// 已经没有这条会话了：再预览 / 再删都是 404
	if res := e.call("GET", "/api/v1/workflows/"+wf+"/trash-preview", nil); res.Code != http.StatusNotFound {
		t.Fatalf("已删除的会话预览应 404: %d", res.Code)
	}

	events()
	rest := e.call("POST", "/api/v1/trash/workflows/"+strconv.Itoa(trashID)+"/restore", nil)
	r, _ := rest.Body["result"].(map[string]any)
	if rest.Code != http.StatusOK || r["workflow_id"] != wf || r["rounds"] != float64(2) || r["merged"] != false {
		t.Fatalf("恢复不对: %d %s", rest.Code, rest.Raw)
	}
	if n := e.roundCount(t, wf); n != 2 {
		t.Fatalf("恢复后应有 2 轮: %d", n)
	}
	if got := strings.Join(events(), ""); !strings.Contains(got, "event: workflow_restored") || !strings.Contains(got, `"workflow_id":"`+wf+`"`) {
		t.Fatalf("应广播 workflow_restored: %q", got)
	}
	if evs := e.auditActions(t, model.AuditSessionRestore); len(evs) != 1 || strings.Contains(evs[0].Detail, "机密") {
		t.Fatalf("应记一条 session.restore 审计: %+v", evs)
	}
	if list := e.call("GET", "/api/v1/trash/workflows", nil); len(list.Body["items"].([]any)) != 0 {
		t.Fatalf("恢复后回收站应清空: %s", list.Raw)
	}
	if res := e.call("POST", "/api/v1/trash/workflows/"+strconv.Itoa(trashID)+"/restore", nil); res.Code != http.StatusNotFound {
		t.Fatalf("重复恢复应 404: %d %s", res.Code, res.Raw)
	}
	for _, bad := range []string{"abc", "0", "-1"} {
		if res := e.call("POST", "/api/v1/trash/workflows/"+bad+"/restore", nil); res.Code != http.StatusBadRequest {
			t.Fatalf("编号 %q 应 400: %d", bad, res.Code)
		}
	}
}

func TestTrashAPI_BlockedWhenNotArchived(t *testing.T) {
	e := newCfEnv(t)
	const wf = "wf-trash-blocked"
	e.archivedWorkflow(t, wf)
	// 同一个编号下既有已归档、又有没归档的行：#322 之前「归档之后智能体又汇报」会产生（旧数据里仍可能有）；
	// 现在用这个编号开新会话会把已归档的整体让位、不再产生这种形状，所以直接写库造出它。
	if err := e.srv.store.DB().Create(&model.FeedbackSession{
		ID: "sess-legacy-mixed", WorkflowID: wf, ProjectDirectory: "/tmp/trash-api", Title: "新一轮", Summary: "还没归档", Status: "completed",
	}).Error; err != nil {
		t.Fatal(err)
	}

	prev := e.call("GET", "/api/v1/workflows/"+wf+"/trash-preview", nil)
	bl, _ := prev.Body["blockers"].([]any)
	if prev.Code != http.StatusOK || len(bl) != 1 || !strings.Contains(bl[0].(string), "没有归档") {
		t.Fatalf("预览应列出「没有归档」的拦截: %d %s", prev.Code, prev.Raw)
	}
	res := e.call("POST", "/api/v1/workflows/"+wf+"/trash", map[string]string{"confirm_name": trashAPIName})
	if res.Code != http.StatusConflict || !strings.Contains(res.str("error"), "没有归档") {
		t.Fatalf("被拦下应 409 并带原因: %d %s", res.Code, res.Raw)
	}
	if n := e.roundCount(t, wf); n != 3 {
		t.Fatalf("被拦下时轮数应不变: %d", n)
	}
	if evs := e.auditActions(t, model.AuditSessionTrash); len(evs) != 0 {
		t.Fatalf("被拦下不该记审计: %+v", evs)
	}
}

func TestTrashAPI_SweepRecordsSystemAudit(t *testing.T) {
	e := newCfEnv(t)
	const wf = "wf-trash-sweep"
	e.archivedWorkflow(t, wf)
	long := time.Now().Add(-40 * 24 * time.Hour)
	entry, err := e.srv.store.TrashWorkflow(context.Background(), store.TrashInput{WorkflowID: wf, ConfirmName: trashAPIName, Now: long})
	if err != nil {
		t.Fatal(err)
	}

	e.srv.sweepTrash(context.Background(), time.Now())
	if list, _ := e.srv.store.ListWorkflowTrash(context.Background()); len(list) != 0 {
		t.Fatalf("期满的条目应被清掉: %+v", list)
	}
	evs := e.auditActions(t, model.AuditSessionPurge)
	if len(evs) != 1 || evs[0].ActorKind != "system" || evs[0].ScopeRef != wf || !strings.Contains(evs[0].Detail, `"trash_id":`+strconv.Itoa(int(entry.ID))) || strings.Contains(evs[0].Detail, "机密") {
		t.Fatalf("应记一条 system 的 session.purge 审计（只含数量）: %+v", evs)
	}
	// 再扫一遍：没有新条目，不重复记
	e.srv.sweepTrash(context.Background(), time.Now())
	if evs := e.auditActions(t, model.AuditSessionPurge); len(evs) != 1 {
		t.Fatalf("没有新的期满条目时不该再记审计: %+v", evs)
	}
}
