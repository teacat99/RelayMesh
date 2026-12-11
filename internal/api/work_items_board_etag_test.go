package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// feedFixture 是会话页任务清单（#365 S2 / S2b）的测试夹具：一个项目（登记 /code/proj 与 /code/proj-feat 两个目录）上有
// wf-a、wf-b 两个工作流（同一张项目板），项目外还有一个 wf-out（独立板）；三个工作流各建了一条任务，wf-a 的那条带 3 天后的截止时间。
// 「带截止时间的任务」是必需的夹具：它的 due_in_sec 每秒都变，ETag 必须略过数值（D-519），
// 否则两次请求隔了一个秒边界就会出现「同板不同 ETag」的偶发失败，线上则永远 304 不了。
type feedFixture struct {
	t     *testing.T
	srv   *Server
	auth  []string
	board string // 项目板的 board_key
}

func newFeedFixture(t *testing.T) *feedFixture {
	t.Helper()
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	fx := &feedFixture{t: t, srv: srv, auth: []string{"Authorization", "Bearer " + tok}}
	ctx := context.Background()
	for _, wf := range []struct{ id, dir string }{{"wf-a", "/code/proj"}, {"wf-b", "/code/proj-feat"}, {"wf-out", "/code/elsewhere"}} {
		if _, err := srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{SessionID: "s-" + wf.id, WorkflowID: wf.id, EnvHostName: "h", ProjectDirectory: wf.dir, Title: "t", Summary: "s"}); err != nil {
			t.Fatal(err)
		}
	}
	res := fx.call("POST", "/api/v1/projects", map[string]any{
		"name": "主项目", "slug": "main",
		"dirs": []map[string]any{{"host_name": "h", "project_directory": "/code/proj"}, {"host_name": "h", "project_directory": "/code/proj-feat"}},
	})
	if res.Code != http.StatusCreated {
		t.Fatalf("创建项目: %d %s", res.Code, res.Raw)
	}
	fx.board = "p" + strconv.Itoa(int(res.Body["project"].(map[string]any)["id"].(float64)))
	due := time.Now().Add(72 * time.Hour).Format(time.RFC3339)
	for _, in := range []map[string]any{
		{"workflow_id": "wf-a", "title": "甲", "due_at": due},
		{"workflow_id": "wf-b", "title": "乙"},
		{"workflow_id": "wf-out", "title": "外"},
	} {
		fx.addTask(in)
	}
	return fx
}

func (fx *feedFixture) call(m, p string, body any) wiredResp {
	return wiredCall(fx.srv, m, p, body, fx.auth...)
}

func (fx *feedFixture) addTask(in map[string]any) {
	fx.t.Helper()
	if r := fx.call("POST", "/api/v1/work-items", in); r.Code != http.StatusCreated {
		fx.t.Fatalf("建任务 %v: %d %s", in["title"], r.Code, r.Raw)
	}
}

// get 取清单；query 是 workflow_id 之后的其余查询串；inm 非空时作为 If-None-Match。
func (fx *feedFixture) get(wf, query, inm string) *httptest.ResponseRecorder {
	fx.t.Helper()
	h := append([]string{}, fx.auth...)
	if inm != "" {
		h = append(h, "If-None-Match", inm)
	}
	return rawGet(fx.srv, "/api/v1/work-items?workflow_id="+wf+query, h...)
}

func decodeObj(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("响应不是 JSON 对象: %v %q", err, w.Body.String())
	}
	return m
}

const feedViewQuery = "&with_links=true&slim=1&view=feed" // 会话页真正发的请求

// 会话页的任务清单（work-items?workflow_id=&with_links=&slim=1&view=feed）在同一张任务板上是同一份内容、同一个 ETag（#365 S2 / S2a）。
//
// 前端据此做两件事：①按「板」缓存清单，切到同板的另一个工作流不再发请求；②缓存过期后用上一份的 ETag 做条件请求，
// 跨工作流也能拿到 304、复用内存里那份。所以这里要守住三条：同板同 ETag（而且 304 真的发生）、换板不同 ETag 且不会被别人的 ETag 满足、
// 内容变了两边一起变。
func TestWorkItemsFeedListSharedByBoard(t *testing.T) {
	fx := newFeedFixture(t)
	get := func(wf, inm string) *httptest.ResponseRecorder { return fx.get(wf, feedViewQuery, inm) }
	a, b, out := get("wf-a", ""), get("wf-b", ""), get("wf-out", "")
	for name, w := range map[string]*httptest.ResponseRecorder{"甲": a, "乙": b, "外": out} {
		if w.Code != http.StatusOK || w.Header().Get("ETag") == "" {
			t.Fatalf("%s：应 200 且带 ETag: %d %q", name, w.Code, w.Header().Get("ETag"))
		}
	}
	ea, eb, eo := a.Header().Get("ETag"), b.Header().Get("ETag"), out.Header().Get("ETag")

	// 同板：同一份内容、同一个 ETag；响应里的 board_key 就是项目板
	if ea != eb {
		t.Fatalf("同一张项目板上的两个工作流，清单的 ETag 必须相同: %s / %s", ea, eb)
	}
	ba, bb := decodeObj(t, a), decodeObj(t, b)
	if ba["board_key"] != fx.board || bb["board_key"] != fx.board {
		t.Fatalf("清单应带项目板的 board_key=%s: %v / %v", fx.board, ba["board_key"], bb["board_key"])
	}
	if ia, ib := ba["items"].([]any), bb["items"].([]any); len(ia) != 2 || len(ib) != 2 {
		t.Fatalf("项目板上的两个工作流各建一条，两边都应看到 2 条: %d / %d", len(ia), len(ib))
	}

	// 换板：ETag 不同；用别的板的 ETag 换不到 304
	if eo == ea {
		t.Fatalf("独立板的清单与项目板的 ETag 不能相同: %s", eo)
	}
	if w := get("wf-out", ea); w.Code != http.StatusOK {
		t.Fatalf("项目板的 ETag 不能满足独立板的请求（否则会把别的板的任务当成自己的）: %d", w.Code)
	}

	// 跨工作流的条件请求（S2a）：拿甲的 ETag 去取乙，同板、内容没变 → 304，没有正文
	w := get("wf-b", ea)
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Fatalf("同板的另一个工作流带着上一份的 ETag 应 304 且无正文: %d len=%d", w.Code, w.Body.Len())
	}
	if got := w.Header().Get("ETag"); got != ea {
		t.Fatalf("304 也应回同一个 ETag，前端靠它续用缓存: %q", got)
	}

	// 内容变了（乙新增一条）：同板两边的 ETag 一起变，旧 ETag 不再 304
	fx.addTask(map[string]any{"workflow_id": "wf-b", "title": "乙二"})
	a2, b2 := get("wf-a", ""), get("wf-b", "")
	if a2.Header().Get("ETag") == ea || a2.Header().Get("ETag") != b2.Header().Get("ETag") {
		t.Fatalf("同板内容变了，两边 ETag 应一起变且仍相同: %q / %q（旧 %q）", a2.Header().Get("ETag"), b2.Header().Get("ETag"), ea)
	}
	for _, wf := range []string{"wf-a", "wf-b"} {
		if w := get(wf, ea); w.Code != http.StatusOK {
			t.Fatalf("%s：内容变了之后拿旧 ETag 必须回 200: %d", wf, w.Code)
		}
	}
}

// view=feed 是会话页的精简视图（#365 S2b）：响应只含这张板自己的内容，ETag 因此是「板内」的——别的板上的任务写入不会让它变，
// 条件请求才有机会拿到 304。不带它的完整视图里 workflows 是跨板的全局汇总，任何板上的写入都会让它变（这正是要有精简视图的原因）。
func TestWorkItemsFeedViewIsBoardLocal(t *testing.T) {
	fx := newFeedFixture(t)
	ctx := context.Background()

	// 夹具补两样「随工作流而不是随板变」或「全局口径」的东西，精简视图都不该带：
	// ① 一个沿用 wf-a 项目板的分支 wf-br（完整视图里它带 board_why，同板的别的工作流没有）；
	// ② 一项指派给 wf-b、还没接取的任务（完整视图里有跨板的 offered）。
	if _, err := fx.srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{SessionID: "s-wf-br", WorkflowID: "wf-br", EnvHostName: "h", ProjectDirectory: "/code/br", Title: "t", Summary: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.store.LinkBranch(ctx, store.LinkBranchInput{ParentWorkflowID: "wf-a", BranchWorkflowID: "wf-br", CreatedBy: "human", SkipRateLimit: true}); err != nil {
		t.Fatal(err)
	}
	fx.addTask(map[string]any{"workflow_id": "wf-a", "title": "派单", "assignee_workflow_id": "wf-b"})
	const fullQuery = "&with_links=true&slim=1" // 不带 view：任务页 / 其他调用方的完整视图

	// 完整视图：分支带 board_why、全局带 offered、都带 counts / workflows / modules——下面的对照要成立，先确认夹具确实造出了这些
	fullBr := decodeObj(t, fx.get("wf-br", fullQuery, ""))
	if why, _ := fullBr["board_why"].(map[string]any); why == nil || why["code"] != "inherited" {
		t.Fatalf("夹具有误：沿用项目板的分支在完整视图里应带 board_why: %v", fullBr["board_why"])
	}
	for _, k := range []string{"counts", "workflows", "modules", "offered"} {
		if _, ok := fullBr[k]; !ok {
			t.Fatalf("完整视图应带 %s（夹具有误或完整视图被改了）", k)
		}
	}

	// 形状：只有 board_key / items / links / slim；任务页与侧栏才用的汇总一律不带
	w := fx.get("wf-a", feedViewQuery, "")
	if w.Code != http.StatusOK {
		t.Fatalf("精简视图应 200: %d %s", w.Code, w.Body.String())
	}
	body := decodeObj(t, w)
	assertFeedShape := func(who string, m map[string]any) {
		t.Helper()
		var keys []string
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		want := []string{"board_key", "items", "links", "slim"}
		if fmt.Sprint(keys) != fmt.Sprint(want) {
			t.Fatalf("%s：精简视图的响应字段应只有 %v，实际 %v", who, want, keys)
		}
	}
	assertFeedShape("wf-a", body)
	brBody := decodeObj(t, fx.get("wf-br", feedViewQuery, ""))
	assertFeedShape("wf-br", brBody)

	// 内容与完整视图一致：条目是同一批（编号 + 标题 + 序号），省下的只是汇总
	full := decodeObj(t, fx.get("wf-a", fullQuery, ""))
	idsOf := func(m map[string]any) []string {
		var out []string
		for _, it := range m["items"].([]any) {
			o := it.(map[string]any)
			out = append(out, strconv.Itoa(int(o["id"].(float64)))+":"+o["title"].(string)+"#"+strconv.Itoa(int(o["seq"].(float64))))
		}
		return out
	}
	if a, b := idsOf(body), idsOf(full); len(a) != 3 || fmt.Sprint(a) != fmt.Sprint(b) {
		t.Fatalf("精简视图与完整视图的任务应是同一批（项目板上共 3 条）: %v / %v", a, b)
	}
	if full["board_key"] != body["board_key"] || brBody["board_key"] != body["board_key"] {
		t.Fatalf("同一张板的 board_key 应一致: %v / %v / %v", full["board_key"], body["board_key"], brBody["board_key"])
	}

	// 同板的分支与主会话：ETag 相同（board_why 不进精简视图，否则分支永远与别的工作流对不上）
	etagFeed := w.Header().Get("ETag")
	if got := fx.get("wf-br", feedViewQuery, "").Header().Get("ETag"); got != etagFeed {
		t.Fatalf("沿用同一张板的分支，精简视图的 ETag 应与主会话相同: %q / %q", got, etagFeed)
	}
	if r := fx.get("wf-br", feedViewQuery, etagFeed); r.Code != http.StatusNotModified {
		t.Fatalf("分支拿主会话的 ETag 应 304: %d", r.Code)
	}

	// 别的板上的写入：精简视图的 ETag 不变、旧 ETag 仍 304；完整视图的 ETag 会变（workflows 是全局汇总）
	etagFull := fx.get("wf-a", fullQuery, "").Header().Get("ETag")
	fx.addTask(map[string]any{"workflow_id": "wf-out", "title": "外二"})
	if r := fx.get("wf-a", feedViewQuery, etagFeed); r.Code != http.StatusNotModified {
		t.Fatalf("别的板上新增任务不该影响这张板的清单：旧 ETag 应仍 304，实际 %d（精简视图的 ETag 必须只由这张板的内容决定）", r.Code)
	}
	if got := fx.get("wf-a", fullQuery, "").Header().Get("ETag"); got == etagFull {
		t.Fatalf("完整视图的 ETag 本来就会被别的板的写入改变（workflows 是全局汇总）——如果这一条失败了，说明完整视图也变成板内的了，精简视图可以考虑退役")
	}
	// 自己这张板上的写入：ETag 变了，旧 ETag 回 200
	fx.addTask(map[string]any{"workflow_id": "wf-b", "title": "乙二"})
	r := fx.get("wf-a", feedViewQuery, etagFeed)
	if r.Code != http.StatusOK || r.Header().Get("ETag") == etagFeed {
		t.Fatalf("这张板上新增了任务，旧 ETag 必须回 200 并换新: %d %q", r.Code, r.Header().Get("ETag"))
	}
	if got := len(decodeObj(t, r)["items"].([]any)); got != 4 {
		t.Fatalf("项目板现在应有 4 条任务: %d", got)
	}
}

// view 的参数校验：精简视图必须指定工作流；不认识的取值明确拒绝，而不是悄悄回完整视图。
func TestWorkItemsFeedViewValidation(t *testing.T) {
	fx := newFeedFixture(t)
	h := append([]string{}, fx.auth...)
	if w := rawGet(fx.srv, "/api/v1/work-items?view=feed", h...); w.Code != http.StatusBadRequest {
		t.Fatalf("view=feed 不带 workflow_id 应 400: %d", w.Code)
	}
	if w := fx.get("wf-a", "&view=bogus", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("不认识的 view 应 400: %d", w.Code)
	}
	if w := fx.get("wf-a", "&view=", ""); w.Code != http.StatusOK {
		t.Fatalf("view 为空等同没带，应 200: %d", w.Code)
	}
}
