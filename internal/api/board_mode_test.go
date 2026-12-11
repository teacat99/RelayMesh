package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 分支任务板模式（#379）的接口层：状态码、请求 / 响应形状、广播、幂等、谁能调。
// 板的解析、预检与切换的细节（合并 / 删除 / 退回、审计、通知文字）在 internal/store/board_mode_test.go，这里只验接口。

type boardModeFixture struct {
	srv   *Server
	call  func(method, path string, body any) wiredResp
	board string // 项目 main 的任务板
}

// newBoardModeFixture 造真实装配的服务（设了密码）、项目 main（目录 /code/proj）、落在项目里的主会话 wf-main 与它的活动分支 wf-br（目录没登记进项目）。
func newBoardModeFixture(t *testing.T) *boardModeFixture {
	t.Helper()
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + tok}
	f := &boardModeFixture{srv: srv, call: func(m, p string, body any) wiredResp { return wiredCall(srv, m, p, body, auth...) }}
	ctx := context.Background()
	for _, wf := range []struct{ id, dir string }{{"wf-main", "/code/proj"}, {"wf-br", "/code/br"}} {
		if _, err := srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{SessionID: "s-" + wf.id, WorkflowID: wf.id, EnvHostName: "h", ProjectDirectory: wf.dir, Title: "标题-" + wf.id, Summary: "s"}); err != nil {
			t.Fatal(err)
		}
	}
	res := f.call("POST", "/api/v1/projects", map[string]any{
		"name": "主项目", "slug": "main",
		"dirs": []map[string]any{{"host_name": "h", "project_directory": "/code/proj"}},
	})
	if res.Code != http.StatusCreated {
		t.Fatalf("创建项目: %d %s", res.Code, res.Raw)
	}
	f.board = "p" + strconv.Itoa(int(res.Body["project"].(map[string]any)["id"].(float64)))
	if _, err := srv.store.LinkBranch(ctx, store.LinkBranchInput{ParentWorkflowID: "wf-main", BranchWorkflowID: "wf-br", CreatedBy: "human", SkipRateLimit: true}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *boardModeFixture) putMode(body map[string]any) wiredResp {
	return f.call("PUT", "/api/v1/workflows/wf-br/board-mode", body)
}

func (f *boardModeFixture) addTask(t *testing.T, wf, title string) {
	t.Helper()
	if r := f.call("POST", "/api/v1/work-items", map[string]any{"workflow_id": wf, "title": title}); r.Code != http.StatusCreated {
		t.Fatalf("建任务 %s: %d %s", title, r.Code, r.Raw)
	}
}

func (f *boardModeFixture) items(t *testing.T, wf string) (board string, n int, raw wiredResp) {
	t.Helper()
	r := f.call("GET", "/api/v1/work-items?workflow_id="+wf, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("%s 清单: %d %s", wf, r.Code, r.Raw)
	}
	list, _ := r.Body["items"].([]any)
	return r.str("board_key"), len(list), r
}

func sseText(sse chan string) string { return strings.Join(drainSSE(sse), "\n") }

func boardModeOf(t *testing.T, r wiredResp) map[string]any {
	t.Helper()
	v, _ := r.Body["board_mode"].(map[string]any)
	if v == nil {
		t.Fatalf("响应里没有 board_mode: %s", r.Raw)
	}
	return v
}

func planOf(t *testing.T, r wiredResp) map[string]any {
	t.Helper()
	v, _ := r.Body["plan"].(map[string]any)
	if v == nil {
		t.Fatalf("响应里没有 plan: %s", r.Raw)
	}
	return v
}

func TestBoardModeAPIAuthBoundaries(t *testing.T) {
	srv, dbToken := newConvergenceServer(t, nil)
	for _, call := range []struct{ method, path string }{
		{"GET", "/api/v1/workflows/wf-br/board-mode"},
		{"GET", "/api/v1/workflows/wf-br/board-mode/preview?mode=own"},
		{"PUT", "/api/v1/workflows/wf-br/board-mode"},
	} {
		if res := wiredCall(srv, call.method, call.path, map[string]any{"mode": "own"}); res.Code != http.StatusUnauthorized {
			t.Fatalf("未登录访问 %s %s 应 401: %d %s", call.method, call.path, res.Code, res.Raw)
		}
		// 合并会让任务重新编号、删除是永久的：智能体（任何 MCP 令牌）一律不能走这些接口。
		for name, tok := range map[string]string{"环境令牌": wiredMCPToken, "凭据库令牌": dbToken} {
			res := wiredCall(srv, call.method, call.path, map[string]any{"mode": "own"}, "Authorization", "Bearer "+tok)
			if res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
				t.Fatalf("%s 访问 %s %s 应得到 403 mcp_token_forbidden: %d %s", name, call.method, call.path, res.Code, res.Raw)
			}
		}
	}
}

func TestBoardModeAPIViewAndPreview(t *testing.T) {
	f := newBoardModeFixture(t)

	// 现状：主会话 / 不存在的工作流不是分支，is_branch=false（不是错误，界面据此不画开关）。
	for _, wf := range []string{"wf-main", "wf-nope"} {
		r := f.call("GET", "/api/v1/workflows/"+wf+"/board-mode", nil)
		v := boardModeOf(t, r)
		if r.Code != http.StatusOK || v["is_branch"] != false || v["workflow_id"] != wf {
			t.Fatalf("%s 不是分支: %d %s", wf, r.Code, r.Raw)
		}
	}
	// 分支：自动 → 沿用主会话的项目板。
	r := f.call("GET", "/api/v1/workflows/wf-br/board-mode", nil)
	v := boardModeOf(t, r)
	if r.Code != http.StatusOK || v["is_branch"] != true || v["active"] != true || v["parent"] != "wf-main" || v["parent_title"] != "标题-wf-main" ||
		v["mode"] != "auto" || v["effective"] != "inherit" || v["board_key"] != f.board || v["parent_board_key"] != f.board || v["own_board_key"] != "w:wf-br" ||
		v["why_code"] != "inherited" || v["switchable"] != true {
		t.Fatalf("分支的现状: %d %s", r.Code, r.Raw)
	}

	// 预检：参数不对 400；不是分支 404；预检不写任何东西。
	for _, q := range []string{"", "?mode=", "?mode=shared", "?mode=OWN2"} {
		if r := f.call("GET", "/api/v1/workflows/wf-br/board-mode/preview"+q, nil); r.Code != http.StatusBadRequest || !strings.Contains(r.str("error"), "auto、inherit 或 own") {
			t.Fatalf("预检 %q 应 400: %d %s", q, r.Code, r.Raw)
		}
	}
	if r := f.call("GET", "/api/v1/workflows/wf-main/board-mode/preview?mode=own", nil); r.Code != http.StatusNotFound || !strings.Contains(r.str("error"), "不是任何会话的分支") {
		t.Fatalf("主会话预检应 404: %d %s", r.Code, r.Raw)
	}
	p := planOf(t, f.call("GET", "/api/v1/workflows/wf-br/board-mode/preview?mode=own", nil))
	if p["target"] != "own" || p["mode"] != "auto" || p["same"] != false || p["from_board"] != f.board || p["to_board"] != "w:wf-br" || p["blocked"] != nil {
		t.Fatalf("预检 own: %v", p)
	}
	if p := planOf(t, f.call("GET", "/api/v1/workflows/wf-br/board-mode/preview?mode=inherit", nil)); p["same"] != false || p["to_board"] != f.board || p["choices"] != nil {
		t.Fatalf("已经与主会话同板：切到 inherit 没有内容要处理: %v", p)
	}
	if got := f.call("GET", "/api/v1/workflows/wf-br/board-mode", nil); boardModeOf(t, got)["mode"] != "auto" {
		t.Fatalf("预检不该改任何东西: %s", got.Raw)
	}
	evs, err := f.srv.store.ListAuditEvents(context.Background(), store.AuditFilter{Action: store.AuditBranchBoardMode, Limit: 10})
	if err != nil || len(evs) != 0 {
		t.Fatalf("预检不该写审计: %+v %v", evs, err)
	}
}

func TestBoardModeAPISwitchToOwnAndBack(t *testing.T) {
	f := newBoardModeFixture(t)
	f.addTask(t, "wf-main", "主会话的任务")
	sse := listenSSE(t, f.srv)

	// 请求不对：不是 JSON / mode 缺失 / mode 不认识。
	for _, body := range []map[string]any{nil, {}, {"mode": ""}, {"mode": "shared"}} {
		if r := f.putMode(body); r.Code != http.StatusBadRequest {
			t.Fatalf("请求 %v 应 400: %d %s", body, r.Code, r.Raw)
		}
	}
	if j := sseText(sse); strings.Contains(j, "branch_changed") {
		t.Fatalf("被拒绝的请求不该广播:\n%s", j)
	}

	// 切到独立：没有数据要搬，一步完成。
	r := f.putMode(map[string]any{"mode": "own"})
	v := boardModeOf(t, r)
	if r.Code != http.StatusOK || r.Body["changed"] != true || v["mode"] != "own" || v["effective"] != "own" || v["board_key"] != "w:wf-br" || v["why_code"] != "own_board" {
		t.Fatalf("切到独立: %d %s", r.Code, r.Raw)
	}
	j := sseText(sse)
	if !strings.Contains(j, "event: branch_changed\n") || !strings.Contains(j, `"change":"board_mode"`) || !strings.Contains(j, `"branch":"wf-br"`) {
		t.Fatalf("应广播 branch_changed(board_mode):\n%s", j)
	}
	for _, board := range []string{f.board, "w:wf-br"} { // 受影响的每张板各一条整板刷新事件
		if !strings.Contains(j, `"board_key":"`+board+`"`) || !strings.Contains(j, `"bulk":true`) {
			t.Fatalf("应广播 %s 的整板刷新事件:\n%s", board, j)
		}
	}
	if !strings.Contains(j, "event: work_item_updated\n") || !strings.Contains(j, "event: queued_feedback_updated\n") {
		t.Fatalf("应广播任务刷新与收件箱更新:\n%s", j)
	}
	if strings.Contains(j, "event: work_module_updated\n") {
		t.Fatalf("没有搬规划树，不该广播 work_module_updated:\n%s", j)
	}

	// 任务清单：板是自己的独立板，board_why 说明是用户选的。
	board, n, lr := f.items(t, "wf-br")
	why, _ := lr.Body["board_why"].(map[string]any)
	if board != "w:wf-br" || n != 0 || why == nil || why["code"] != "own_board" || why["mode"] != "own" || why["from"] != "wf-main" ||
		!strings.Contains(why["text"].(string), "用户把它的任务板设成了「独立」") {
		t.Fatalf("独立板的清单与 board_why: %s", lr.Raw)
	}
	// 主会话那边不受影响：仍在项目板上，没有 board_why。
	if board, n, mr := f.items(t, "wf-main"); board != f.board || n != 1 || mr.Body["board_why"] != nil {
		t.Fatalf("主会话不受影响: %s", mr.Raw)
	}

	// 幂等：再切一次什么都不变，也不再广播。
	r = f.putMode(map[string]any{"mode": "own"})
	if r.Code != http.StatusOK || r.Body["changed"] != false || boardModeOf(t, r)["mode"] != "own" {
		t.Fatalf("重复切换应是 changed=false: %d %s", r.Code, r.Raw)
	}
	if j := sseText(sse); strings.Contains(j, "branch_changed") || strings.Contains(j, "work_item_updated") {
		t.Fatalf("重复切换不该广播:\n%s", j)
	}

	// 独立板上建两个任务（编号从 1 起，和主会话的板互不相干）。
	f.addTask(t, "wf-br", "分支任务甲")
	f.addTask(t, "wf-br", "分支任务乙")
	drainSSE(sse)

	// 预检：2 个任务要二选一，带样例；不写任何东西。
	pr := f.call("GET", "/api/v1/workflows/wf-br/board-mode/preview?mode=inherit", nil)
	p := planOf(t, pr)
	choices, _ := p["choices"].([]any)
	samples, _ := p["samples"].([]any)
	if num(p["items"]) != 2 || num(p["open_items"]) != 2 || len(choices) != 2 || choices[0] != "merge" || choices[1] != "delete" || len(samples) != 2 ||
		p["from_board"] != "w:wf-br" || p["to_board"] != f.board || p["merge_blocked"] != nil {
		t.Fatalf("预检 inherit: %s", pr.Raw)
	}

	// 有内容要处理：缺 content / 缺 expect / content 不认识 → 400；数量与预检不符 → 409。什么都不变。
	for label, body := range map[string]map[string]any{
		"缺 content":  {"mode": "inherit"},
		"缺 expect":   {"mode": "inherit", "content": "merge"},
		"content 乱写": {"mode": "inherit", "content": "move", "expect": map[string]any{"items": 2, "modules": 0}},
	} {
		if r := f.putMode(body); r.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400: %d %s", label, r.Code, r.Raw)
		}
	}
	if r := f.putMode(map[string]any{"mode": "inherit", "content": "merge", "expect": map[string]any{"items": 3, "modules": 0}}); r.Code != http.StatusConflict ||
		!strings.Contains(r.str("error"), "重新预检") {
		t.Fatalf("数量不符应 409: %d %s", r.Code, r.Raw)
	}
	if got := boardModeOf(t, f.call("GET", "/api/v1/workflows/wf-br/board-mode", nil)); got["mode"] != "own" || got["board_key"] != "w:wf-br" {
		t.Fatalf("被拒绝的请求什么都不该变: %v", got)
	}
	if j := sseText(sse); strings.Contains(j, "branch_changed") {
		t.Fatalf("被拒绝的请求不该广播:\n%s", j)
	}

	// 合并：任务接在主会话板的编号之后；响应带新旧序号；规划树事件也广播。
	r = f.putMode(map[string]any{"mode": "inherit", "content": "MERGE ", "expect": map[string]any{"items": 2, "modules": 0}})
	v = boardModeOf(t, r)
	res, _ := r.Body["result"].(map[string]any)
	if r.Code != http.StatusOK || r.Body["changed"] != true || v["mode"] != "inherit" || v["effective"] != "inherit" || v["board_key"] != f.board {
		t.Fatalf("合并: %d %s", r.Code, r.Raw)
	}
	pairs, _ := res["renumbered"].([]any)
	if res["content"] != "merge" || num(res["merged_items"]) != 2 || len(pairs) != 2 ||
		num(pairs[0].(map[string]any)["old_seq"]) != 1 || num(pairs[0].(map[string]any)["new_seq"]) != 2 ||
		num(pairs[1].(map[string]any)["old_seq"]) != 2 || num(pairs[1].(map[string]any)["new_seq"]) != 3 {
		t.Fatalf("合并结果（主会话板上已有 #1，接在后面）: %v", res)
	}
	j = sseText(sse)
	if !strings.Contains(j, "event: work_module_updated\n") || !strings.Contains(j, `"change":"board_mode"`) {
		t.Fatalf("合并应广播规划树与关系变化:\n%s", j)
	}
	if board, n, _ := f.items(t, "wf-br"); board != f.board || n != 3 {
		t.Fatalf("合并后分支与主会话同板（共 3 个任务）: %s %d", board, n)
	}
	if _, n, _ := f.items(t, "wf-main"); n != 3 {
		t.Fatalf("主会话板上应有 3 个任务: %d", n)
	}
	evs, err := f.srv.store.ListAuditEvents(context.Background(), store.AuditFilter{Action: store.AuditBranchBoardMerge, Limit: 10})
	if err != nil || len(evs) != 1 || strings.Contains(evs[0].Detail, "分支任务") {
		t.Fatalf("合并应有一条审计且不含标题: %+v %v", evs, err)
	}
	// 再来一次（幂等）：已经是继承，不会再动。
	if r := f.putMode(map[string]any{"mode": "inherit"}); r.Code != http.StatusOK || r.Body["changed"] != false {
		t.Fatalf("重复切到继承应是 changed=false: %d %s", r.Code, r.Raw)
	}
}

func TestBoardModeAPIDeleteNeedsSecondConfirm(t *testing.T) {
	f := newBoardModeFixture(t)
	f.addTask(t, "wf-main", "主会话的任务")
	if r := f.putMode(map[string]any{"mode": "own"}); r.Code != http.StatusOK {
		t.Fatalf("切到独立: %d %s", r.Code, r.Raw)
	}
	f.addTask(t, "wf-br", "要删掉的任务")
	sse := listenSSE(t, f.srv)

	expect := map[string]any{"items": 1, "modules": 0}
	// 没有 confirm=delete（或写成别的）：拒绝，内容原封不动。
	for _, confirm := range []any{nil, "", "yes", "merge"} {
		body := map[string]any{"mode": "inherit", "content": "delete", "expect": expect}
		if confirm != nil {
			body["confirm"] = confirm
		}
		if r := f.putMode(body); r.Code != http.StatusBadRequest || !strings.Contains(r.str("error"), "confirm=delete") {
			t.Fatalf("没有第二道确认（%v）应 400: %d %s", confirm, r.Code, r.Raw)
		}
	}
	if board, n, _ := f.items(t, "wf-br"); board != "w:wf-br" || n != 1 {
		t.Fatalf("被拒绝后任务应原封不动: %s %d", board, n)
	}
	if j := sseText(sse); strings.Contains(j, "branch_changed") {
		t.Fatalf("被拒绝不该广播:\n%s", j)
	}

	r := f.putMode(map[string]any{"mode": "inherit", "content": "delete", "confirm": "delete", "expect": expect})
	res, _ := r.Body["result"].(map[string]any)
	if r.Code != http.StatusOK || r.Body["changed"] != true || res["content"] != "delete" || num(res["deleted_items"]) != 1 || boardModeOf(t, r)["effective"] != "inherit" {
		t.Fatalf("删除: %d %s", r.Code, r.Raw)
	}
	if _, n, _ := f.items(t, "wf-main"); n != 1 {
		t.Fatalf("删除的是分支独立板上的内容，主会话的任务不受影响: %d", n)
	}
	evs, err := f.srv.store.ListAuditEvents(context.Background(), store.AuditFilter{Action: store.AuditBranchBoardDelete, Limit: 10})
	if err != nil || len(evs) != 1 || !strings.Contains(evs[0].Detail, `"items":1`) || strings.Contains(evs[0].Detail, "要删掉的任务") {
		t.Fatalf("删除应有一条审计（数量，不含标题）: %+v %v", evs, err)
	}
	// 重放同一个请求：已经是继承，什么都不删（幂等，不会误删后来新建的东西）。
	f.addTask(t, "wf-br", "删除之后新建的任务") // 现在落在主会话的板上
	if r := f.putMode(map[string]any{"mode": "inherit", "content": "delete", "confirm": "delete", "expect": expect}); r.Code != http.StatusOK || r.Body["changed"] != false {
		t.Fatalf("重放应是 changed=false: %d %s", r.Code, r.Raw)
	}
	if _, n, _ := f.items(t, "wf-main"); n != 2 {
		t.Fatalf("重放不该删任何东西: %d", n)
	}
}

func TestBoardModeAPIClosedRelationAndAuto(t *testing.T) {
	f := newBoardModeFixture(t)
	if r := f.putMode(map[string]any{"mode": "own"}); r.Code != http.StatusOK {
		t.Fatalf("切到独立: %d %s", r.Code, r.Raw)
	}
	// 自动：接口里写 auto，库里存空串；回到按目录 / 任务归属解析（没有任务、目录没登记 → 沿用主会话的板）。
	r := f.putMode(map[string]any{"mode": "auto"})
	v := boardModeOf(t, r)
	if r.Code != http.StatusOK || r.Body["changed"] != true || v["mode"] != "auto" || v["effective"] != "inherit" {
		t.Fatalf("恢复自动: %d %s", r.Code, r.Raw)
	}
	// 关系结束后不能再改，预检也一样；现状里标明不可切换并写明原因。
	if r := f.call("POST", "/api/v1/workflows/wf-br/branch/close", nil); r.Code != http.StatusOK {
		t.Fatalf("结束分支: %d %s", r.Code, r.Raw)
	}
	for _, r := range []wiredResp{
		f.putMode(map[string]any{"mode": "own"}),
		f.call("GET", "/api/v1/workflows/wf-br/board-mode/preview?mode=own", nil),
	} {
		if r.Code != http.StatusBadRequest || !strings.Contains(r.str("error"), "分支关系已经结束") {
			t.Fatalf("关系结束后应 400: %d %s", r.Code, r.Raw)
		}
	}
	got := boardModeOf(t, f.call("GET", "/api/v1/workflows/wf-br/board-mode", nil))
	if got["active"] != false || got["switchable"] != false || !strings.Contains(got["reason"].(string), "分支关系已经结束") {
		t.Fatalf("关系结束后现状应不可切换: %v", got)
	}
}
