package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 群聊回收站的 REST 接口（#321）：只有网页登录会话能用（MCP 令牌 403）、预览与拦截、名字核对、删除 / 列表 / 恢复的完整流程、
// 群授权撤销与恢复不还原、审计只记数量不记正文、SSE 事件，以及到期清理会记 system 审计。

const groupTrashAPITitle = "要删除的归档群"

type groupTrashAPIFix struct {
	e     *cfEnv
	p     *model.Project
	gid   string
	grant *model.ACLGrant
}

// newGroupTrashAPIFix 造一个绑定了项目、带一条群授权、有两个成员（会话都在）、有几条消息的群，并把它归档。
func newGroupTrashAPIFix(t *testing.T, wfA, wfB string) *groupTrashAPIFix {
	t.Helper()
	e := newCfEnv(t)
	ctx := context.Background()
	for _, wf := range []string{wfA, wfB} {
		enableChatMode(t, e, wf)
		if _, err := e.srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{WorkflowID: wf, ProjectDirectory: "/tmp/gt-api", Summary: "汇报", TimeoutSeconds: 60}); err != nil {
			t.Fatal(err)
		}
	}
	p, err := e.srv.store.CreateProject(ctx, store.ProjectInput{Name: "群删除项目", Slug: "gt-api-p"})
	if err != nil {
		t.Fatal(err)
	}
	res := e.call("POST", "/api/v1/groups", map[string]any{"title": groupTrashAPITitle, "project_id": strconv.Itoa(int(p.ID)), "workflow_ids": []string{wfA, wfB}})
	if res.Code != http.StatusOK {
		t.Fatalf("建群: %d %s", res.Code, res.Raw)
	}
	gid := res.Body["group"].(map[string]any)["id"].(string)
	for _, text := range []string{"机密正文：先看一下", "再补一条"} {
		if r := e.call("POST", groupMsgPath(gid, "/messages"), map[string]any{"text": text, "mentions": []string{wfA}}); r.Code != http.StatusOK {
			t.Fatalf("发消息: %d %s", r.Code, r.Raw)
		}
	}
	grant, err := e.srv.store.CreateGrant(ctx, store.GrantInput{
		ProjectID: p.ID, PrincipalKind: model.PrincipalGroup, PrincipalRef: gid, ScopeKind: model.ScopeProject, ScopeRef: "x", Role: model.RoleRead,
		GrantedByKind: "human", GrantedByRef: "human", GrantedByLabel: "你",
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := e.call("PUT", "/api/v1/groups/"+url.PathEscape(gid), map[string]any{"archived": true}); r.Code != http.StatusOK {
		t.Fatalf("归档: %d %s", r.Code, r.Raw)
	}
	return &groupTrashAPIFix{e: e, p: p, gid: gid, grant: grant}
}

func (f *groupTrashAPIFix) path(tail string) string {
	return "/api/v1/groups/" + url.PathEscape(f.gid) + tail
}

// groupRows 数一下这个群在会话表与消息表里还剩几行。
func (f *groupTrashAPIFix) groupRows(t *testing.T) (convs, msgs int64) {
	t.Helper()
	db := f.e.srv.store.DB()
	if err := db.Model(&model.Conversation{}).Where("id = ?", f.gid).Count(&convs).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.ChatMessage{}).Where("conversation_id = ?", f.gid).Count(&msgs).Error; err != nil {
		t.Fatal(err)
	}
	return convs, msgs
}

func (f *groupTrashAPIFix) grantRevoked(t *testing.T) bool {
	t.Helper()
	var g model.ACLGrant
	if err := f.e.srv.store.DB().First(&g, f.grant.ID).Error; err != nil {
		t.Fatal(err)
	}
	return g.RevokedAt != nil
}

func TestGroupTrashAPI_OnlyForWebUsers(t *testing.T) {
	f := newGroupTrashAPIFix(t, "wf-gta-1", "wf-gta-2")
	e := f.e
	calls := []struct {
		method, path string
		body         any
	}{
		{"GET", f.path("/trash-preview"), nil},
		{"POST", f.path("/trash"), map[string]string{"confirm_name": groupTrashAPITitle}},
		{"GET", "/api/v1/trash/groups", nil},
		{"POST", "/api/v1/trash/groups/1/restore", nil},
	}
	for _, c := range calls {
		if res := wiredCall(e.srv, c.method, c.path, c.body); res.Code != http.StatusUnauthorized {
			t.Errorf("匿名 %s %s 应 401，实际 %d %s", c.method, c.path, res.Code, res.Raw)
		}
		for name, tok := range map[string]string{"环境变量 MCP 令牌": wiredMCPToken, "凭据库令牌": e.cred} {
			res := wiredCall(e.srv, c.method, c.path, c.body, "Authorization", "Bearer "+tok)
			if res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
				t.Errorf("%s 调 %s %s 应 403 mcp_token_forbidden（智能体不能删群），实际 %d %s", name, c.method, c.path, res.Code, res.Raw)
			}
		}
	}
	if convs, msgs := f.groupRows(t); convs != 1 || msgs == 0 {
		t.Fatalf("被拒绝的请求什么也不该动: 群 %d 条、消息 %d 条", convs, msgs)
	}
	if list, _ := e.srv.store.ListGroupTrash(context.Background()); len(list) != 0 {
		t.Fatalf("被拒绝的请求不该产生回收站条目: %+v", list)
	}
}

func TestGroupTrashAPI_FlowPreviewTrashListRestore(t *testing.T) {
	f := newGroupTrashAPIFix(t, "wf-gtf-1", "wf-gtf-2")
	e := f.e
	events := watchSSE(t, e.srv)
	events()
	_, msgsBefore := f.groupRows(t)

	prev := e.call("GET", f.path("/trash-preview"), nil)
	if prev.Code != http.StatusOK || prev.str("confirm_name") != groupTrashAPITitle || prev.Body["archived"] != true ||
		prev.Body["messages"].(float64) < 3 || prev.Body["members"] != float64(3) || prev.Body["active_members"] != float64(2) ||
		prev.Body["unread_mentions"] != float64(2) || prev.Body["retention_days"] != float64(30) || prev.str("project_name") != "群删除项目" {
		t.Fatalf("预览不对: %d %s", prev.Code, prev.Raw)
	}
	if bl, _ := prev.Body["blockers"].([]any); len(bl) != 0 {
		t.Fatalf("已归档时 blockers 应为空: %s", prev.Raw)
	}
	gr, _ := prev.Body["grants"].([]any)
	if len(gr) != 1 || gr[0].(map[string]any)["id"] != float64(f.grant.ID) || gr[0].(map[string]any)["project_name"] != "群删除项目" {
		t.Fatalf("预览应列出将被撤销的群授权: %s", prev.Raw)
	}
	if res := e.call("GET", "/api/v1/groups/grp:nope0000/trash-preview", nil); res.Code != http.StatusNotFound {
		t.Fatalf("不存在的群预览应 404: %d %s", res.Code, res.Raw)
	}

	// 名字不对 / 没有请求体：400，什么都不删
	if res := e.call("POST", f.path("/trash"), map[string]string{"confirm_name": "别的"}); res.Code != http.StatusBadRequest ||
		!strings.Contains(res.str("error"), "不一致") {
		t.Fatalf("名字不对应 400: %d %s", res.Code, res.Raw)
	}
	if res := e.call("POST", f.path("/trash"), nil); res.Code != http.StatusBadRequest {
		t.Fatalf("缺请求体应 400: %d %s", res.Code, res.Raw)
	}
	if convs, msgs := f.groupRows(t); convs != 1 || msgs != msgsBefore || f.grantRevoked(t) {
		t.Fatalf("名字不对时什么也不该变: 群 %d、消息 %d/%d、授权已撤销 %v", convs, msgs, msgsBefore, f.grantRevoked(t))
	}
	if got := strings.Join(events(), ""); strings.Contains(got, "group_trashed") {
		t.Fatalf("没删成不该广播 group_trashed: %q", got)
	}

	res := e.call("POST", f.path("/trash"), map[string]string{"confirm_name": groupTrashAPITitle})
	if res.Code != http.StatusOK || res.str("status") != "ok" {
		t.Fatalf("移进回收站应 200: %d %s", res.Code, res.Raw)
	}
	entry, _ := res.Body["trash"].(map[string]any)
	if entry == nil || entry["group_id"] != f.gid || entry["title"] != groupTrashAPITitle || entry["days_left"] != float64(30) ||
		entry["id"] == nil || entry["revoked_grants"] != float64(1) || entry["messages"].(float64) < 3 {
		t.Fatalf("响应里的回收站条目不对: %s", res.Raw)
	}
	if _, leaked := entry["Payload"]; leaked || strings.Contains(res.Raw, "机密正文") {
		t.Fatalf("响应里不该带快照正文: %s", res.Raw)
	}
	revoked, _ := res.Body["revoked_grants"].([]any)
	if len(revoked) != 1 || revoked[0].(map[string]any)["id"] != float64(f.grant.ID) {
		t.Fatalf("响应里应列出被撤销的授权: %s", res.Raw)
	}
	trashID := int(entry["id"].(float64))
	if convs, msgs := f.groupRows(t); convs != 0 || msgs != 0 {
		t.Fatalf("移进回收站后原表里不该还有这个群: 群 %d、消息 %d", convs, msgs)
	}
	if !f.grantRevoked(t) {
		t.Fatal("群授权应随群删除被撤销")
	}
	if got := strings.Join(events(), ""); !strings.Contains(got, "event: group_trashed") || !strings.Contains(got, `"group_id":"`+f.gid+`"`) {
		t.Fatalf("应广播 group_trashed: %q", got)
	}

	// 审计：只记数量，不含正文；每条被撤销的授权在项目名下各记一条 revoke。
	evs := e.auditActions(t, model.AuditGroupTrash)
	if len(evs) != 1 || evs[0].ScopeRef != f.gid || evs[0].Target != groupTrashAPITitle || evs[0].ProjectID != f.p.ID ||
		strings.Contains(evs[0].Detail, "机密") || !strings.Contains(evs[0].Detail, `"revoked_grants":1`) {
		t.Fatalf("应记一条 group.trash 审计（只含数量，归在群绑定的项目下）: %+v", evs)
	}
	rev := e.auditActions(t, model.AuditRevoke)
	if len(rev) != 1 || rev[0].ProjectID != f.p.ID || rev[0].Target != "→group:"+f.gid || !strings.Contains(rev[0].Detail, `"via":"group.trash"`) {
		t.Fatalf("应记一条随群删除的 revoke 审计: %+v", rev)
	}

	// 群已经不在了：详情 / 列表 / 再预览 / 再删都找不到。
	if r := e.call("GET", "/api/v1/groups/"+url.PathEscape(f.gid), nil); r.Code != http.StatusNotFound {
		t.Fatalf("已删除的群详情应 404: %d %s", r.Code, r.Raw)
	}
	if r := e.call("GET", "/api/v1/groups", nil); strings.Contains(r.Raw, f.gid) {
		t.Fatalf("群列表里不该再有这个群: %s", r.Raw)
	}
	if r := e.call("GET", f.path("/trash-preview"), nil); r.Code != http.StatusNotFound {
		t.Fatalf("已删除的群预览应 404: %d", r.Code)
	}
	if r := e.call("POST", f.path("/trash"), map[string]string{"confirm_name": groupTrashAPITitle}); r.Code != http.StatusNotFound {
		t.Fatalf("已删除的群再删应 404: %d %s", r.Code, r.Raw)
	}

	list := e.call("GET", "/api/v1/trash/groups", nil)
	items, _ := list.Body["items"].([]any)
	if list.Code != http.StatusOK || len(items) != 1 || list.Body["retention_days"] != float64(30) || strings.Contains(list.Raw, "机密正文") {
		t.Fatalf("最近删除列表不对: %d %s", list.Code, list.Raw)
	}
	if it, _ := items[0].(map[string]any); it["group_id"] != f.gid || it["days_left"] != float64(30) || it["size_bytes"].(float64) <= 0 || it["project_id"] != strconv.Itoa(int(f.p.ID)) {
		t.Fatalf("列表条目不对: %s", list.Raw)
	}

	events()
	rest := e.call("POST", "/api/v1/trash/groups/"+strconv.Itoa(trashID)+"/restore", nil)
	r, _ := rest.Body["result"].(map[string]any)
	if rest.Code != http.StatusOK || r["group_id"] != f.gid || r["title"] != groupTrashAPITitle || r["members"] != float64(3) ||
		r["left_members"] != float64(0) || r["project_cleared"] != false {
		t.Fatalf("恢复不对: %d %s", rest.Code, rest.Raw)
	}
	rg, _ := r["revoked_grants"].([]any)
	if len(rg) != 1 || rg[0].(map[string]any)["id"] != float64(f.grant.ID) {
		t.Fatalf("恢复结果应列出没有还原的授权: %s", rest.Raw)
	}
	if convs, msgs := f.groupRows(t); convs != 1 || msgs != msgsBefore {
		t.Fatalf("恢复后群与消息应原样回来: 群 %d、消息 %d/%d", convs, msgs, msgsBefore)
	}
	if !f.grantRevoked(t) {
		t.Fatal("恢复不应把被撤销的群授权还回去")
	}
	if got := strings.Join(events(), ""); !strings.Contains(got, "event: group_restored") || !strings.Contains(got, `"group_id":"`+f.gid+`"`) {
		t.Fatalf("应广播 group_restored: %q", got)
	}
	if evs := e.auditActions(t, model.AuditGroupRestore); len(evs) != 1 || strings.Contains(evs[0].Detail, "机密") ||
		!strings.Contains(evs[0].Detail, `"revoked_grants_not_restored":1`) {
		t.Fatalf("应记一条 group.restore 审计: %+v", evs)
	}
	// 恢复回来的群仍是已归档：只读保留，消息流里还能看到原来的内容。
	info := e.call("GET", "/api/v1/groups/"+url.PathEscape(f.gid), nil)
	if info.Code != http.StatusOK || info.Body["archived"] != true {
		t.Fatalf("恢复后的群应仍是已归档: %d %s", info.Code, info.Raw)
	}
	if page := e.call("GET", groupMsgPath(f.gid, "/messages"), nil); !strings.Contains(page.Raw, "机密正文：先看一下") {
		t.Fatalf("恢复后消息流里应有原来的内容: %s", page.Raw)
	}
	if list := e.call("GET", "/api/v1/trash/groups", nil); len(list.Body["items"].([]any)) != 0 {
		t.Fatalf("恢复后回收站应清空: %s", list.Raw)
	}
	if res := e.call("POST", "/api/v1/trash/groups/"+strconv.Itoa(trashID)+"/restore", nil); res.Code != http.StatusNotFound {
		t.Fatalf("重复恢复应 404: %d %s", res.Code, res.Raw)
	}
	for _, bad := range []string{"abc", "0", "-1"} {
		if res := e.call("POST", "/api/v1/trash/groups/"+bad+"/restore", nil); res.Code != http.StatusBadRequest {
			t.Fatalf("编号 %q 应 400: %d", bad, res.Code)
		}
	}
}

func TestGroupTrashAPI_BlockedWhenNotArchived(t *testing.T) {
	f := newGroupTrashAPIFix(t, "wf-gtb-1", "wf-gtb-2")
	e := f.e
	no := false
	if r := e.call("PUT", "/api/v1/groups/"+url.PathEscape(f.gid), map[string]any{"archived": no}); r.Code != http.StatusOK {
		t.Fatalf("取消归档: %d %s", r.Code, r.Raw)
	}
	prev := e.call("GET", f.path("/trash-preview"), nil)
	bl, _ := prev.Body["blockers"].([]any)
	if prev.Code != http.StatusOK || len(bl) != 1 || !strings.Contains(bl[0].(string), "归档") {
		t.Fatalf("预览应列出「还没有归档」的拦截: %d %s", prev.Code, prev.Raw)
	}
	res := e.call("POST", f.path("/trash"), map[string]string{"confirm_name": groupTrashAPITitle})
	if res.Code != http.StatusConflict || !strings.Contains(res.str("error"), "归档") {
		t.Fatalf("被拦下应 409 并带原因: %d %s", res.Code, res.Raw)
	}
	if convs, _ := f.groupRows(t); convs != 1 {
		t.Fatalf("被拦下时群应还在: %d", convs)
	}
	if f.grantRevoked(t) {
		t.Fatal("被拦下时群授权不该被撤销")
	}
	for _, a := range []string{model.AuditGroupTrash, model.AuditRevoke} {
		if evs := e.auditActions(t, a); len(evs) != 0 {
			t.Fatalf("被拦下不该记 %s 审计: %+v", a, evs)
		}
	}
}

func TestGroupTrashAPI_SweepRecordsSystemAudit(t *testing.T) {
	f := newGroupTrashAPIFix(t, "wf-gts-1", "wf-gts-2")
	e := f.e
	long := time.Now().Add(-40 * 24 * time.Hour)
	res, err := e.srv.store.TrashGroup(context.Background(), store.GroupTrashInput{GroupID: f.gid, ConfirmName: groupTrashAPITitle, Now: long})
	if err != nil {
		t.Fatal(err)
	}

	e.srv.sweepTrash(context.Background(), time.Now())
	if list, _ := e.srv.store.ListGroupTrash(context.Background()); len(list) != 0 {
		t.Fatalf("期满的条目应被清掉: %+v", list)
	}
	evs := e.auditActions(t, model.AuditGroupPurge)
	if len(evs) != 1 || evs[0].ActorKind != "system" || evs[0].ScopeRef != f.gid || evs[0].ProjectID != f.p.ID ||
		!strings.Contains(evs[0].Detail, `"trash_id":`+strconv.Itoa(int(res.Entry.ID))) || strings.Contains(evs[0].Detail, "机密") {
		t.Fatalf("应记一条 system 的 group.purge 审计（只含数量）: %+v", evs)
	}
	// 再扫一遍：没有新条目，不重复记
	e.srv.sweepTrash(context.Background(), time.Now())
	if evs := e.auditActions(t, model.AuditGroupPurge); len(evs) != 1 {
		t.Fatalf("没有新的期满条目时不该再记审计: %+v", evs)
	}
	// 没到期的不会被清。
	f2 := newGroupTrashAPIFix(t, "wf-gts-3", "wf-gts-4")
	if _, err := f2.e.srv.store.TrashGroup(context.Background(), store.GroupTrashInput{GroupID: f2.gid, ConfirmName: groupTrashAPITitle}); err != nil {
		t.Fatal(err)
	}
	f2.e.srv.sweepTrash(context.Background(), time.Now())
	if list, _ := f2.e.srv.store.ListGroupTrash(context.Background()); len(list) != 1 {
		t.Fatalf("没到期的条目不该被清掉: %+v", list)
	}
}
