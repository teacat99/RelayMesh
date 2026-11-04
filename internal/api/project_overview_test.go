package api

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 项目页「群聊」「任务」页签用的两个只读接口（#291）：
//   - GET /api/v1/projects/:id/boards：项目相关的任务板与每张板的代表工作流；
//   - GET /api/v1/groups?project_id=：只列有成员属于这个项目的群，每个群带 project_members。

func TestProjectOverviewAPI_BoardsAndProjectGroups(t *testing.T) {
	e := newCfEnv(t)
	ctx := context.Background()
	st := e.srv.store

	p, err := st.CreateProject(ctx, store.ProjectInput{Name: "概览项目", Slug: "overview"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddProjectDir(ctx, p.ID, "devhost", "/tmp/ov-proj", ""); err != nil {
		t.Fatal(err)
	}
	// 项目里有一个工作流（最近一条会话的目录落在项目目录里），项目外还有一个
	for wf, dir := range map[string]string{"wf-ov-1": "/tmp/ov-proj", "wf-ov-out": "/tmp/ov-elsewhere"} {
		if _, err := st.CreateFeedbackSession(ctx, store.CreateSessionInput{WorkflowID: wf, ProjectDirectory: dir, Title: "t", Summary: "s", CredentialHostName: "devhost"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.CreateWorkItem(ctx, store.WorkItemInput{WorkflowID: "wf-ov-1", Title: "项目里的任务"}, store.WorkActor{Kind: model.WorkActorHuman}); err != nil {
		t.Fatal(err)
	}
	pid := strconv.FormatUint(uint64(p.ID), 10)

	// ---- 任务板 ----
	res := e.call("GET", "/api/v1/projects/"+pid+"/boards", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("boards: %d %s", res.Code, res.Raw)
	}
	boards, _ := res.Body["boards"].([]any)
	if len(boards) != 1 {
		t.Fatalf("应只有项目板一张: %s", res.Raw)
	}
	b0, _ := boards[0].(map[string]any)
	wantKey := store.ProjectBoardKey(p.ID)
	if b0["board_key"] != wantKey || b0["kind"] != "project" || b0["own"] != true || b0["workflow_id"] != "wf-ov-1" || b0["total"] != float64(1) {
		t.Fatalf("项目板字段不对: %s", res.Raw)
	}
	if res.str("default_board") != wantKey {
		t.Fatalf("默认板应是项目板: %s", res.Raw)
	}
	if ms, _ := b0["workflows"].([]any); len(ms) != 1 || ms[0] != "wf-ov-1" {
		t.Fatalf("workflows 应是 [wf-ov-1]（JSON 里始终是数组）: %s", res.Raw)
	}
	if res := e.call("GET", "/api/v1/projects/987654/boards", nil); res.Code != http.StatusNotFound {
		t.Fatalf("不存在的项目应 404: %d %s", res.Code, res.Raw)
	}
	if res := e.call("GET", "/api/v1/projects/abc/boards", nil); res.Code != http.StatusBadRequest {
		t.Fatalf("编号不合法应 400: %d %s", res.Code, res.Raw)
	}

	// ---- 按项目过滤的群 ----
	g1, err := st.CreateGroup(ctx, store.CreateGroupInput{Title: "项目里的群", Members: []string{"wf-ov-1", "wf-ov-out"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateGroup(ctx, store.CreateGroupInput{Title: "项目外的群", Members: []string{"wf-ov-out"}}); err != nil {
		t.Fatal(err)
	}
	if all := e.call("GET", "/api/v1/groups", nil); all.Code != http.StatusOK {
		t.Fatalf("不带 project_id 的列表: %d %s", all.Code, all.Raw)
	} else if gs, _ := all.Body["groups"].([]any); len(gs) != 2 {
		t.Fatalf("不带 project_id 应是全部 2 个群: %s", all.Raw)
	} else if first, _ := gs[0].(map[string]any); first["project_members"] != nil || first["other_members"] != nil {
		t.Fatalf("不带 project_id 时不该有 project_members / other_members: %s", all.Raw)
	}
	res = e.call("GET", "/api/v1/groups?project_id="+pid, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("按项目过滤: %d %s", res.Code, res.Raw)
	}
	gs, _ := res.Body["groups"].([]any)
	if len(gs) != 1 {
		t.Fatalf("应只有项目里的群: %s", res.Raw)
	}
	g, _ := gs[0].(map[string]any)
	if g["id"] != g1.ID || g["project_members"] != float64(1) || g["other_members"] != float64(1) || g["member_count"] != float64(3) {
		t.Fatalf("群行字段不对（本项目成员 1、别处来的 1、群里共 3 人含你）: %s", res.Raw)
	}
	if res := e.call("GET", "/api/v1/groups?project_id=987654", nil); res.Code != http.StatusNotFound {
		t.Fatalf("不存在的项目应 404: %d %s", res.Code, res.Raw)
	}
	for _, bad := range []string{"abc", "0", "-3"} {
		if res := e.call("GET", "/api/v1/groups?project_id="+bad, nil); res.Code != http.StatusBadRequest {
			t.Fatalf("project_id=%s 应 400: %d %s", bad, res.Code, res.Raw)
		}
	}
	// 没有成员的项目：空数组（不是 null）
	empty, err := st.CreateProject(ctx, store.ProjectInput{Name: "没有成员", Slug: "no-members"})
	if err != nil {
		t.Fatal(err)
	}
	res = e.call("GET", "/api/v1/groups?project_id="+strconv.FormatUint(uint64(empty.ID), 10), nil)
	if gs, ok := res.Body["groups"].([]any); res.Code != http.StatusOK || !ok || len(gs) != 0 {
		t.Fatalf("没有成员的项目应是空数组: %d %s", res.Code, res.Raw)
	}
}
