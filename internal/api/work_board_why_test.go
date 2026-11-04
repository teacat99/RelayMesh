package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 任务页的归板提示（#280）：任务钉在了与「目录现在该落的板」不同的板上时，GET /work-items 才带 board_why；平常的工作流不带。
func TestWorkItemsBoardWhyOnlyWhenPinnedAndDiverged(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + tok}
	call := func(m, p string, body any) wiredResp { return wiredCall(srv, m, p, body, auth...) }
	ctx := context.Background()

	for _, wf := range []struct{ id, dir string }{{"wf-ok", "/code/proj"}, {"wf-late", "/code/late"}, {"wf-lone", "/code/lone"}} {
		if _, err := srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{SessionID: "s-" + wf.id, WorkflowID: wf.id, EnvHostName: "h", ProjectDirectory: wf.dir, Title: "t", Summary: "s"}); err != nil {
			t.Fatal(err)
		}
	}
	res := call("POST", "/api/v1/projects", map[string]any{
		"name": "主项目", "slug": "main",
		"dirs": []map[string]any{{"host_name": "h", "project_directory": "/code/proj"}},
	})
	if res.Code != http.StatusCreated {
		t.Fatalf("创建项目: %d %s", res.Code, res.Raw)
	}
	pid := int(res.Body["project"].(map[string]any)["id"].(float64))
	board := "p" + strconv.Itoa(pid)

	for _, wf := range []string{"wf-ok", "wf-late", "wf-lone"} {
		for _, title := range []string{"甲", "乙"} {
			if r := call("POST", "/api/v1/work-items", map[string]any{"workflow_id": wf, "title": wf + title}); r.Code != http.StatusCreated {
				t.Fatalf("建任务: %d %s", r.Code, r.Raw)
			}
		}
	}
	list := func(wf string) wiredResp {
		t.Helper()
		r := call("GET", "/api/v1/work-items?workflow_id="+wf, nil)
		if r.Code != 200 {
			t.Fatalf("%s 列表: %d %s", wf, r.Code, r.Raw)
		}
		return r
	}

	// 目录与任务同在项目板上 / 项目外的独立工作流（没有登记过目录）：都没有分歧，不带 board_why，响应形状与以前一致。
	for wf, key := range map[string]string{"wf-ok": board, "wf-late": "w:wf-late", "wf-lone": "w:wf-lone"} {
		r := list(wf)
		if r.Body["board_key"] != key {
			t.Fatalf("%s 的板应是 %s: %s", wf, key, r.Raw)
		}
		if _, has := r.Body["board_why"]; has {
			t.Fatalf("%s 没有分歧，不该带 board_why: %s", wf, r.Raw)
		}
	}

	// wf-late 的目录后来才登记进项目（任务已经钉在独立板上）：板不变，出现分歧，带 board_why。
	if r := call("POST", "/api/v1/projects/"+strconv.Itoa(pid)+"/dirs", map[string]any{"host_name": "h", "project_directory": "/code/late"}); r.Code != http.StatusCreated && r.Code != http.StatusOK {
		t.Fatalf("登记目录: %d %s", r.Code, r.Raw)
	}
	r := list("wf-late")
	why, _ := r.Body["board_why"].(map[string]any)
	if r.Body["board_key"] != "w:wf-late" || why == nil {
		t.Fatalf("登记后应带 board_why 且板不变: %s", r.Raw)
	}
	if why["code"] != "pinned_by_tasks" || num(why["pinned"]) != 2 || why["board_key"] != "w:wf-late" || why["dir_board_key"] != board {
		t.Fatalf("board_why 的字段: %v", why)
	}
	text, _ := why["text"].(string)
	for _, want := range []string{"这个工作流名下已有 2 个任务", "自己的独立任务板", "会话目录现在属于项目 main", "显式合并"} {
		if !strings.Contains(text, want) {
			t.Fatalf("board_why.text 应含 %q: %s", want, text)
		}
	}
	// 其余工作流不受影响。
	for _, wf := range []string{"wf-ok", "wf-lone"} {
		if _, has := list(wf).Body["board_why"]; has {
			t.Fatalf("%s 不该带 board_why", wf)
		}
	}
	// 不指定工作流（全部任务）没有「当前板」，不带。
	if _, has := call("GET", "/api/v1/work-items", nil).Body["board_why"]; has {
		t.Fatal("全部任务的列表不该带 board_why")
	}
}

// 分支沿用主会话的任务板（#284）：任务页要说明「任务板沿用主会话」，所以 GET /work-items 对沿用的分支带 board_why（code = inherited、from = 主会话）；
// 主会话自己与普通工作流不带；关系结束、分支名下又有任务时，改说「钉住」（任务不搬家）。
func TestWorkItemsBoardWhyWhenBranchInheritsMainBoard(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + tok}
	call := func(m, p string, body any) wiredResp { return wiredCall(srv, m, p, body, auth...) }
	ctx := context.Background()

	for _, wf := range []struct{ id, dir string }{{"wf-main", "/code/proj"}, {"wf-br", "/code/br"}} {
		if _, err := srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{SessionID: "s-" + wf.id, WorkflowID: wf.id, EnvHostName: "h", ProjectDirectory: wf.dir, Title: "t", Summary: "s"}); err != nil {
			t.Fatal(err)
		}
	}
	res := call("POST", "/api/v1/projects", map[string]any{
		"name": "主项目", "slug": "main",
		"dirs": []map[string]any{{"host_name": "h", "project_directory": "/code/proj"}},
	})
	if res.Code != http.StatusCreated {
		t.Fatalf("创建项目: %d %s", res.Code, res.Raw)
	}
	board := "p" + strconv.Itoa(int(res.Body["project"].(map[string]any)["id"].(float64)))
	list := func(wf string) wiredResp {
		t.Helper()
		r := call("GET", "/api/v1/work-items?workflow_id="+wf, nil)
		if r.Code != 200 {
			t.Fatalf("%s 列表: %d %s", wf, r.Code, r.Raw)
		}
		return r
	}

	// 还不是分支：目录没登记，独立板，不带 board_why。
	if r := list("wf-br"); r.Body["board_key"] != "w:wf-br" || r.Body["board_why"] != nil {
		t.Fatalf("还不是分支时按目录: %s", r.Raw)
	}
	if _, err := srv.store.LinkBranch(ctx, store.LinkBranchInput{ParentWorkflowID: "wf-main", BranchWorkflowID: "wf-br", CreatedBy: "human", SkipRateLimit: true}); err != nil {
		t.Fatal(err)
	}

	// 沿用：板就是主会话的项目板，带 board_why（inherited），不是「分歧」提示——字段里 pinned 为 0。
	r := list("wf-br")
	why, _ := r.Body["board_why"].(map[string]any)
	if r.Body["board_key"] != board || why == nil {
		t.Fatalf("沿用主会话板的分支应在项目板上并带 board_why: %s", r.Raw)
	}
	if why["code"] != "inherited" || why["from"] != "wf-main" || why["from_title"] != "t" || why["board_key"] != board || why["dir_board_key"] != "w:wf-br" || num(why["pinned"]) != 0 {
		t.Fatalf("board_why 的字段: %v", why)
	}
	text, _ := why["text"].(string)
	for _, want := range []string{"这个工作流是主会话 wf-main 的分支", "沿用主会话所在的任务板", "项目 main 的任务板"} {
		if !strings.Contains(text, want) {
			t.Fatalf("board_why.text 应含 %q: %s", want, text)
		}
	}
	// 主会话自己不带。
	if r := list("wf-main"); r.Body["board_key"] != board || r.Body["board_why"] != nil {
		t.Fatalf("主会话不该带 board_why: %s", r.Raw)
	}

	// 分支建任务：落在主会话的项目板上，主会话的清单里看得到；建出任务之后原因仍是沿用。
	if r := call("POST", "/api/v1/work-items", map[string]any{"workflow_id": "wf-br", "title": "分支的任务"}); r.Code != http.StatusCreated {
		t.Fatalf("建任务: %d %s", r.Code, r.Raw)
	}
	if r := list("wf-main"); !strings.Contains(r.Raw, "分支的任务") {
		t.Fatalf("主会话的清单应含分支的任务: %s", r.Raw)
	}
	if why, _ := list("wf-br").Body["board_why"].(map[string]any); why == nil || why["code"] != "inherited" {
		t.Fatalf("建过任务但仍在沿用的板上: %v", why)
	}

	// 关系结束：分支名下有任务，仍留在主会话的板上，说明改成「钉住」（目录归属与任务所在的板不一致）。
	if _, err := srv.store.CloseBranch(ctx, "wf-br", "human"); err != nil {
		t.Fatal(err)
	}
	r = list("wf-br")
	why, _ = r.Body["board_why"].(map[string]any)
	if r.Body["board_key"] != board || why == nil || why["code"] != "pinned_by_tasks" || num(why["pinned"]) != 1 {
		t.Fatalf("结束后任务不搬家，说明应是钉住: %s", r.Raw)
	}
	if _, has := why["from"]; has {
		t.Fatalf("钉住的说明不带 from: %v", why)
	}
	if _, has := why["from_title"]; has {
		t.Fatalf("钉住的说明不带 from_title: %v", why)
	}
}
