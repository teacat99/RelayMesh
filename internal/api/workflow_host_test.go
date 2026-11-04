package api

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 工作流级主机覆盖的 REST 接口（#299）：只有网页登录会话能用（MCP 令牌 403）、预览不写任何数据、格式错误与不存在的会话、
// 固定 / 重复提交 / 清除的完整流程、SSE 事件，以及审计只记旧值新值与行数、并且跟着项目归属的变化走。

// hostWorkflow 在库里造一个工作流：第一轮已结束、第二轮仍在等回复，再排一条追加；主机来自「凭据绑定」。
func (e *cfEnv) hostWorkflow(t *testing.T, wf, dir, host string) {
	t.Helper()
	ctx := context.Background()
	for i, title := range []string{"第一轮", "第二轮"} {
		sess, err := e.srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{
			WorkflowID: wf, ProjectDirectory: dir, Title: title, Summary: "机密正文-" + title, CredentialHostName: host,
		})
		if err != nil {
			t.Fatalf("建第 %d 轮: %v", i+1, err)
		}
		if i == 0 {
			if err := e.srv.store.DB().Model(&model.FeedbackSession{}).Where("id = ?", sess.ID).Update("status", "completed").Error; err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	if _, err := e.srv.store.QueueWorkflowFeedback(ctx, store.QueueFeedbackInput{WorkflowID: wf, ResponseText: "机密追加"}); err != nil {
		t.Fatal(err)
	}
}

func (e *cfEnv) hostsOf(t *testing.T, wf string) []string {
	t.Helper()
	b, err := e.srv.store.WorkflowBindingOf(context.Background(), wf)
	if err != nil {
		t.Fatal(err)
	}
	return b.Hosts
}

func TestWorkflowHostAPI_OnlyForWebUsers(t *testing.T) {
	e := newCfEnv(t)
	const wf = "wf-host-auth"
	e.hostWorkflow(t, wf, "/tmp/host-auth", "cred-box")

	calls := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/v1/workflows/" + wf + "/host", nil},
		{"POST", "/api/v1/workflows/" + wf + "/host/preview", map[string]string{"host_name": "tkydev"}},
		{"PUT", "/api/v1/workflows/" + wf + "/host", map[string]string{"host_name": "tkydev"}},
	}
	for _, c := range calls {
		if res := wiredCall(e.srv, c.method, c.path, c.body); res.Code != http.StatusUnauthorized {
			t.Errorf("匿名 %s %s 应 401，实际 %d %s", c.method, c.path, res.Code, res.Raw)
		}
		for name, tok := range map[string]string{"环境变量 MCP 令牌": wiredMCPToken, "凭据库令牌": e.cred} {
			res := wiredCall(e.srv, c.method, c.path, c.body, "Authorization", "Bearer "+tok)
			if res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
				t.Errorf("%s 调 %s %s 应 403 mcp_token_forbidden（模型不能指定主机），实际 %d %s", name, c.method, c.path, res.Code, res.Raw)
			}
		}
	}
	if got := e.hostsOf(t, wf); !reflect.DeepEqual(got, []string{"cred-box"}) {
		t.Fatalf("被拒绝的请求什么也不该动: %v", got)
	}
	if ov, _ := e.srv.store.WorkflowHostOverride(context.Background(), wf); ov != "" {
		t.Fatalf("被拒绝的请求不该写覆盖: %q", ov)
	}
	if evs := e.auditActions(t, model.AuditSessionHost); len(evs) != 0 {
		t.Fatalf("被拒绝的请求不该记审计: %+v", evs)
	}
}

func TestWorkflowHostAPI_FlowInfoPreviewSetClear(t *testing.T) {
	e := newCfEnv(t)
	const wf = "wf-host-flow"
	base := "/api/v1/workflows/" + wf + "/host"
	e.hostWorkflow(t, wf, "/tmp/host-flow", "cred-box")
	events := watchSSE(t, e.srv)
	events()

	info := e.call("GET", base, nil)
	if info.Code != http.StatusOK || info.str("host") != "cred-box" || info.str("override") != "" || info.str("project_dir") != "/tmp/host-flow" {
		t.Fatalf("当前状态不对: %d %s", info.Code, info.Raw)
	}

	// 预览：只读，画出将改写多少行
	pv := e.call("POST", base+"/preview", map[string]string{"host_name": "tkydev"})
	p, _ := pv.Body["preview"].(map[string]any)
	if pv.Code != http.StatusOK || p == nil || p["op"] != "set" || p["to_host"] != "tkydev" || p["from_host"] != "cred-box" ||
		p["sessions_to_move"] != float64(2) || p["queued_to_move"] != float64(1) || p["pending"] != float64(1) ||
		p["applied"] != false || p["noop"] != false {
		t.Fatalf("预览不对: %d %s", pv.Code, pv.Raw)
	}
	if got := e.hostsOf(t, wf); !reflect.DeepEqual(got, []string{"cred-box"}) {
		t.Fatalf("预览不该写任何数据: %v", got)
	}

	// 格式错误 / 不存在 / 过长：什么都不写、不广播
	for name, res := range map[string]wiredResp{
		"没有请求体":        e.call("PUT", base, nil),
		"没带 host_name": e.call("PUT", base, map[string]string{"other": "x"}),
		"主机名过长":        e.call("PUT", base, map[string]string{"host_name": strings.Repeat("h", store.WebWorkflowHostNameMaxRunes+1)}),
		"预览没请求体":       e.call("POST", base+"/preview", nil),
	} {
		if res.Code != http.StatusBadRequest {
			t.Errorf("%s 应 400: %d %s", name, res.Code, res.Raw)
		}
	}
	for name, res := range map[string]wiredResp{
		"读取": e.call("GET", "/api/v1/workflows/nope/host", nil),
		"预览": e.call("POST", "/api/v1/workflows/nope/host/preview", map[string]string{"host_name": "x"}),
		"固定": e.call("PUT", "/api/v1/workflows/nope/host", map[string]string{"host_name": "x"}),
	} {
		if res.Code != http.StatusNotFound {
			t.Errorf("不存在的会话 %s 应 404: %d %s", name, res.Code, res.Raw)
		}
	}
	if got := e.hostsOf(t, wf); !reflect.DeepEqual(got, []string{"cred-box"}) {
		t.Fatalf("被拒绝的请求不该改动: %v", got)
	}
	if got := strings.Join(events(), ""); strings.Contains(got, "workflow_host_changed") {
		t.Fatalf("没改成不该广播 workflow_host_changed: %q", got)
	}

	// 固定
	put := e.call("PUT", base, map[string]string{"host_name": " tkydev "})
	r, _ := put.Body["result"].(map[string]any)
	if put.Code != http.StatusOK || put.str("status") != "ok" || r == nil || r["applied"] != true || r["to_host"] != "tkydev" ||
		r["sessions_to_move"] != float64(2) || r["queued_to_move"] != float64(1) {
		t.Fatalf("固定不对: %d %s", put.Code, put.Raw)
	}
	if got := e.hostsOf(t, wf); !reflect.DeepEqual(got, []string{"tkydev"}) {
		t.Fatalf("固定后所有行都应是新主机: %v", got)
	}
	got := strings.Join(events(), "")
	if !strings.Contains(got, "event: workflow_host_changed") || !strings.Contains(got, `"workflow_id":"`+wf+`"`) || !strings.Contains(got, `"host_name":"tkydev"`) {
		t.Fatalf("应广播 workflow_host_changed: %q", got)
	}
	evs := e.auditActions(t, model.AuditSessionHost)
	if len(evs) != 1 || evs[0].ScopeRef != wf || evs[0].Target != "第二轮" || evs[0].ProjectID != 0 ||
		!strings.Contains(evs[0].Detail, `"to_host":"tkydev"`) || !strings.Contains(evs[0].Detail, `"from_host":"cred-box"`) ||
		!strings.Contains(evs[0].Detail, `"sessions":2`) || strings.Contains(evs[0].Detail, "机密") {
		t.Fatalf("应记一条 session.host 审计（只含旧值新值与行数）: %+v", evs)
	}
	if info := e.call("GET", base, nil); info.str("host") != "tkydev" || info.str("override") != "tkydev" {
		t.Fatalf("固定后的当前状态不对: %s", info.Raw)
	}

	// 重复提交同样的值：空操作，不写审计、不广播
	events()
	again := e.call("PUT", base, map[string]string{"host_name": "tkydev"})
	if r, _ := again.Body["result"].(map[string]any); again.Code != http.StatusOK || r["noop"] != true || r["applied"] != false {
		t.Fatalf("重复固定应是空操作: %d %s", again.Code, again.Raw)
	}
	if len(e.auditActions(t, model.AuditSessionHost)) != 1 {
		t.Fatal("空操作不该再记审计")
	}
	if got := strings.Join(events(), ""); strings.Contains(got, "workflow_host_changed") {
		t.Fatalf("空操作不该广播: %q", got)
	}

	// 清除：回到自动，已有的行保持当前标签
	clr := e.call("PUT", base, map[string]string{"host_name": ""})
	if r, _ := clr.Body["result"].(map[string]any); clr.Code != http.StatusOK || r["op"] != "clear" || r["applied"] != true {
		t.Fatalf("清除不对: %d %s", clr.Code, clr.Raw)
	}
	if ov, _ := e.srv.store.WorkflowHostOverride(context.Background(), wf); ov != "" {
		t.Fatalf("清除后覆盖应已删除: %q", ov)
	}
	if got := e.hostsOf(t, wf); !reflect.DeepEqual(got, []string{"tkydev"}) {
		t.Fatalf("清除不改已有的行: %v", got)
	}
	if got := strings.Join(events(), ""); !strings.Contains(got, "event: workflow_host_changed") || !strings.Contains(got, `"op":"clear"`) {
		t.Fatalf("清除应广播 workflow_host_changed: %q", got)
	}
	if evs := e.auditActions(t, model.AuditSessionHost); len(evs) != 2 || !strings.Contains(evs[0].Detail+evs[1].Detail, `"op":"clear"`) {
		t.Fatalf("清除应再记一条审计: %+v", evs)
	}
}

func TestWorkflowHostAPI_AuditFollowsProjectMembership(t *testing.T) {
	e := newCfEnv(t)
	ctx := context.Background()
	p, err := e.srv.store.CreateProject(ctx, store.ProjectInput{Name: "宿主项目", Slug: "host-proj"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.store.AddProjectDir(ctx, p.ID, "tkydev", "/tmp/host-proj-dir", ""); err != nil {
		t.Fatal(err)
	}
	const wf = "wf-host-join"
	base := "/api/v1/workflows/" + wf + "/host"
	e.hostWorkflow(t, wf, "/tmp/host-proj-dir", "cred-box")

	// 现在挂的主机项目没登记：不在项目里；改成 tkydev 会加入
	pv := e.call("POST", base+"/preview", map[string]string{"host_name": "tkydev"})
	pre, _ := pv.Body["preview"].(map[string]any)
	after, _ := pre["project_after"].(map[string]any)
	if pv.Code != http.StatusOK || pre["project_before"] != nil || after == nil || after["name"] != "宿主项目" || pre["project_after_known"] != true {
		t.Fatalf("预览应写明会加入项目: %d %s", pv.Code, pv.Raw)
	}
	if res := e.call("PUT", base, map[string]string{"host_name": "tkydev"}); res.Code != http.StatusOK {
		t.Fatalf("固定失败: %d %s", res.Code, res.Raw)
	}
	evs := e.auditActions(t, model.AuditSessionHost)
	if len(evs) != 1 || evs[0].ProjectID != p.ID || !strings.Contains(evs[0].Detail, `"project_after":"宿主项目"`) || strings.Contains(evs[0].Detail, "project_before") {
		t.Fatalf("加入项目的审计应记在这个项目名下: %+v", evs)
	}

	// 再改到项目没登记的主机：移出，审计仍记在原来的项目名下
	if res := e.call("PUT", base, map[string]string{"host_name": "other-box"}); res.Code != http.StatusOK {
		t.Fatalf("改主机失败: %d %s", res.Code, res.Raw)
	}
	evs = e.auditActions(t, model.AuditSessionHost)
	if len(evs) != 2 {
		t.Fatalf("应有两条审计: %+v", evs)
	}
	var out *model.AuditEvent
	for i := range evs {
		if strings.Contains(evs[i].Detail, `"to_host":"other-box"`) {
			out = &evs[i]
		}
	}
	if out == nil || out.ProjectID != p.ID || !strings.Contains(out.Detail, `"project_before":"宿主项目"`) {
		t.Fatalf("移出项目的审计应记在原项目名下并写明项目名: %+v", evs)
	}
}
