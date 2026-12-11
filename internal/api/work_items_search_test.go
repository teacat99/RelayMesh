package api

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 任务页的服务端检索 REST（#279）：GET /api/v1/work-items/search。
// 这里钉的是 HTTP 这一层：鉴权、参数校验、路由不被 /work-items/:id 抢走、响应的字段与口径（页面和测试都靠它）；
// 检索本身的规则（命中集、排序、分页、回退）在 store 层的 work_search_test.go 里用暴力对照钉过。

// searchHits 取响应里的 hits（每一条是 map）；hits 必须是数组（没有命中也是 []，不是 null）。
func searchHits(t *testing.T, r wiredResp) []map[string]any {
	t.Helper()
	raw, ok := r.Body["hits"].([]any)
	if !ok {
		t.Fatalf("响应里的 hits 应是数组（没有命中也是 []）: %d %s", r.Code, r.Raw)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, h := range raw {
		m, ok := h.(map[string]any)
		if !ok {
			t.Fatalf("hits 的元素应是对象: %s", r.Raw)
		}
		out = append(out, m)
	}
	return out
}

func searchHitItem(t *testing.T, hit map[string]any) map[string]any {
	t.Helper()
	it, ok := hit["item"].(map[string]any)
	if !ok {
		t.Fatalf("命中里没有 item: %v", hit)
	}
	return it
}

func searchHitIDs(t *testing.T, r wiredResp) []int {
	t.Helper()
	var ids []int
	for _, h := range searchHits(t, r) {
		ids = append(ids, num(searchHitItem(t, h)["id"]))
	}
	return ids
}

func searchFacetCounts(t *testing.T, r wiredResp) map[string]int {
	t.Helper()
	fac, ok := r.Body["facets"].(map[string]any)
	if !ok {
		t.Fatalf("响应里没有 facets: %s", r.Raw)
	}
	st, ok := fac["states"].(map[string]any)
	if !ok {
		t.Fatalf("facets 里没有 states: %s", r.Raw)
	}
	out := map[string]int{}
	for k, v := range st {
		out[k] = num(v)
	}
	return out
}

func TestWorkItemSearchREST(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + tok}
	call := func(m, p string, body any) wiredResp { return wiredCall(srv, m, p, body, auth...) }
	ctx := context.Background()

	// wf-a / wf-b 在同一个项目里（共用一张板）；wf-pad 是另一张独立板
	for _, wf := range []struct{ id, dir string }{{"wf-a", "/code/proj"}, {"wf-b", "/code/proj-feat"}, {"wf-pad", "/code/elsewhere"}} {
		if _, err := srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{SessionID: "s-" + wf.id, WorkflowID: wf.id, EnvHostName: "h", ProjectDirectory: wf.dir, Title: "t", Summary: "s"}); err != nil {
			t.Fatal(err)
		}
	}
	if r := call("POST", "/api/v1/projects", map[string]any{
		"name": "主项目", "slug": "main",
		"dirs": []map[string]any{{"host_name": "h", "project_directory": "/code/proj"}, {"host_name": "h", "project_directory": "/code/proj-feat"}},
	}); r.Code != http.StatusCreated {
		t.Fatalf("创建项目: %d %s", r.Code, r.Raw)
	}
	create := func(wf string, body map[string]any) int {
		t.Helper()
		body["workflow_id"] = wf
		r := call("POST", "/api/v1/work-items", body)
		if r.Code != http.StatusCreated {
			t.Fatalf("创建 %v: %d %s", body["title"], r.Code, r.Raw)
		}
		return num(itemOf(t, r)["id"])
	}
	// 垫片先占掉数据库编号，之后每个任务都是「编号 ≠ 序号」
	padArchive := create("wf-pad", map[string]any{"title": "垫片归档任务"})
	create("wf-pad", map[string]any{"title": "垫片二"})
	a1 := create("wf-a", map[string]any{"title": "归档导出方案", "kind": "improve", "description": "增量归档的做法：按月打包再导出"})
	a2 := create("wf-a", map[string]any{"title": "无关的任务", "kind": "bug", "progress": "归档那一步已收尾"})
	a3 := create("wf-a", map[string]any{"title": "第三个任务", "kind": "feature", "description": "和检索词毫无关系"})
	b1 := create("wf-b", map[string]any{"title": "乙在共享板上的归档任务", "kind": "improve"})
	// 索引在后台回填：等它跑完，「走索引」的断言才不看运气（回填没完时检索会回退成子串匹配，结果集相同，只是 mode 不同）
	if err := srv.store.SyncSearchIndex(ctx); err != nil {
		t.Fatal(err)
	}

	search := func(qs string) wiredResp {
		t.Helper()
		return call("GET", "/api/v1/work-items/search?"+qs, nil)
	}
	enc := url.QueryEscape

	// ① 基本命中：这张板（wf-a 与 wf-b 共用）的全部任务里搜「归档」；标题命中的在前（同档按最近更新），其它栏命中的在后
	r := search("workflow_id=wf-a&q=" + enc("归档"))
	if r.Code != http.StatusOK {
		t.Fatalf("应 200: %d %s", r.Code, r.Raw)
	}
	if got := searchHitIDs(t, r); !reflect.DeepEqual(got, []int{b1, a1, a2}) {
		t.Fatalf("命中与顺序不符（应 标题命中的 b1、a1 在前，进度里提到的 a2 在后；wf-pad 的任务不在这张板上）: %v\n%s", got, r.Raw)
	}
	if num(r.Body["total"]) != 3 || num(r.Body["scope_total"]) != 4 {
		t.Fatalf("total / scope_total 应为 3 / 4（共享板上一共 4 个任务）: %s", r.Raw)
	}
	if got := searchFacetCounts(t, r); !reflect.DeepEqual(got, map[string]int{"todo": 3, "user_review": 0, "doing": 0, "review": 0, "done": 0, "shelved": 0, "abandoned": 0}) {
		t.Fatalf("状态数量应七个状态都有（含评审、已废弃）: %v", got)
	}
	if terms, _ := r.Body["terms"].([]any); len(terms) != 1 || terms[0] != "归档" {
		t.Fatalf("terms 应是归一后的检索词: %s", r.Raw)
	}
	if info, _ := r.Body["search"].(map[string]any); info["mode"] != "index" {
		t.Fatalf("索引在工作时应走索引: %s", r.Raw)
	}
	if _, has := r.Body["next_offset"]; has {
		t.Fatalf("没有更多命中时不该有 next_offset: %s", r.Raw)
	}
	hits := searchHits(t, r)
	// 命中片段：标题命中不出片段；a1 的片段来自说明，a2 的来自进度
	if hits[0]["snippet"] != nil || hits[0]["snippet_field"] != nil || hits[0]["title_match"] != true {
		t.Fatalf("只有标题命中的 b1 不该有片段、应标 title_match: %v", hits[0])
	}
	if hits[1]["snippet_field"] != "description" || !strings.Contains(hits[1]["snippet"].(string), "归档") || hits[1]["title_match"] != true {
		t.Fatalf("a1 的片段应来自说明: %v", hits[1])
	}
	if hits[2]["snippet_field"] != "progress" || !strings.Contains(hits[2]["snippet"].(string), "归档") || hits[2]["title_match"] != nil {
		t.Fatalf("a2 的片段应来自进度、且不是标题命中: %v", hits[2])
	}
	// 命中带完整的任务（页面直接拿来渲染一行）
	it := searchHitItem(t, hits[1])
	if num(it["id"]) != a1 || it["title"] != "归档导出方案" || it["state"] != "todo" || it["kind"] != "improve" || it["workflow_id"] != "wf-a" || num(it["seq"]) < 1 {
		t.Fatalf("命中里的任务字段不完整: %v", it)
	}

	// ② 同一个项目的工作流共用一张板：用 wf-b 搜得到同样的结果
	if got := searchHitIDs(t, search("workflow_id=wf-b&q="+enc("归档"))); !reflect.DeepEqual(got, []int{b1, a1, a2}) {
		t.Fatalf("共享板上用 wf-b 搜应得到同样的结果: %v", got)
	}
	// 独立板只看到自己的；不给 workflow_id = 全部任务板
	if r := search("workflow_id=wf-pad&q=" + enc("归档")); !reflect.DeepEqual(searchHitIDs(t, r), []int{padArchive}) || num(r.Body["scope_total"]) != 2 {
		t.Fatalf("独立板只该搜到自己的任务（scope_total=2）: %s", r.Raw)
	}
	all := search("q=" + enc("归档"))
	gotAll := searchHitIDs(t, all)
	sort.Ints(gotAll)
	wantAll := []int{padArchive, a1, a2, b1}
	sort.Ints(wantAll)
	if !reflect.DeepEqual(gotAll, wantAll) || num(all.Body["scope_total"]) != 6 {
		t.Fatalf("不给 workflow_id 应搜全部任务板（4 条命中、共 6 个任务）: %s", all.Raw)
	}
	// 没有这个工作流：当作一张空板，200 与空结果
	if r := search("workflow_id=wf-nobody&q=" + enc("归档")); r.Code != http.StatusOK || len(searchHits(t, r)) != 0 || num(r.Body["scope_total"]) != 0 {
		t.Fatalf("不存在的工作流应得到空结果: %d %s", r.Code, r.Raw)
	}

	// ③ 没有命中：hits 是 []、不是 null，状态数量仍是七个状态（含评审、已废弃）
	none := search("workflow_id=wf-a&q=" + enc("根本不存在的词"))
	if none.Code != http.StatusOK || len(searchHits(t, none)) != 0 || num(none.Body["total"]) != 0 || num(none.Body["scope_total"]) != 4 {
		t.Fatalf("没有命中应 200 与空数组: %d %s", none.Code, none.Raw)
	}
	if got := searchFacetCounts(t, none); len(got) != 7 {
		t.Fatalf("没有命中时状态数量也应有七个状态（含评审、已废弃）: %v", got)
	}

	// ④ 筛选：状态数量不受状态筛选影响，但受类型筛选影响
	if r := call("PUT", "/api/v1/work-items/"+strconv.Itoa(a2), map[string]any{"state": "doing"}); r.Code != http.StatusOK {
		t.Fatalf("置进行中: %d %s", r.Code, r.Raw)
	}
	r = search("workflow_id=wf-a&state=doing&q=" + enc("归档"))
	if got := searchHitIDs(t, r); !reflect.DeepEqual(got, []int{a2}) || num(r.Body["total"]) != 1 {
		t.Fatalf("state=doing 应只剩 a2: %s", r.Raw)
	}
	if got := searchFacetCounts(t, r); got["todo"] != 2 || got["doing"] != 1 {
		t.Fatalf("状态数量不该被状态筛选改变（todo=2、doing=1）: %v", got)
	}
	r = search("workflow_id=wf-a&kind=improve&q=" + enc("归档"))
	if got := searchHitIDs(t, r); !reflect.DeepEqual(got, []int{b1, a1}) {
		t.Fatalf("kind=improve 应只剩 b1、a1: %s", r.Raw)
	}
	if got := searchFacetCounts(t, r); got["todo"] != 2 || got["doing"] != 0 {
		t.Fatalf("状态数量应受类型筛选影响（只数 improve 类：todo=2、doing=0）: %v", got)
	}
	// 中文名 / 逗号分隔也认；传了却一个都不认识 = 什么都不匹配
	if got := searchHitIDs(t, search("workflow_id=wf-a&state="+enc("进行中,todo")+"&q="+enc("归档"))); len(got) != 3 {
		t.Fatalf("状态筛选应认中文名与逗号分隔: %v", got)
	}
	if r := search("workflow_id=wf-a&state=nonsense&q=" + enc("归档")); len(searchHits(t, r)) != 0 || num(r.Body["total"]) != 0 || searchFacetCounts(t, r)["todo"] != 2 {
		t.Fatalf("不认识的状态应什么都不匹配（数量照旧）: %s", r.Raw)
	}

	// ⑤ 分页：next_offset 指向下一页，最后一页没有它
	page1 := search("workflow_id=wf-a&limit=2&q=" + enc("归档"))
	if got := searchHitIDs(t, page1); !reflect.DeepEqual(got, []int{b1, a1}) || num(page1.Body["next_offset"]) != 2 || num(page1.Body["total"]) != 3 {
		t.Fatalf("第一页应是 b1、a1 且 next_offset=2: %s", page1.Raw)
	}
	page2 := search("workflow_id=wf-a&limit=2&offset=2&q=" + enc("归档"))
	if got := searchHitIDs(t, page2); !reflect.DeepEqual(got, []int{a2}) {
		t.Fatalf("第二页应是 a2: %s", page2.Raw)
	}
	if _, has := page2.Body["next_offset"]; has {
		t.Fatalf("最后一页不该有 next_offset: %s", page2.Raw)
	}

	// ⑥ #编号：检索词就是任务编号时，那条任务排最前并标 seq_match
	a3seq := num(itemSeq(t, call, a3))
	if a3seq == a3 {
		t.Fatalf("夹具前提不成立：a3 的数据库编号与序号相同（%d），这一段什么也证明不了", a3)
	}
	r = search("workflow_id=wf-a&q=" + enc("#"+strconv.Itoa(a3seq)))
	hits = searchHits(t, r)
	if len(hits) == 0 || num(searchHitItem(t, hits[0])["id"]) != a3 || hits[0]["seq_match"] != true {
		t.Fatalf("按 #%d 应把 a3 排在最前并标 seq_match: %s", a3seq, r.Raw)
	}

	// ⑦ 它不能把 /work-items/:id 抢走，也不被 /work-items/:id 抢走
	if r := call("GET", "/api/v1/work-items/"+strconv.Itoa(a1), nil); r.Code != http.StatusOK || num(itemOf(t, r)["id"]) != a1 {
		t.Fatalf("按数据库编号取详情应照常: %d %s", r.Code, r.Raw)
	}
	if r := search("q=x"); r.Code != http.StatusOK || r.Body["hits"] == nil {
		t.Fatalf("/work-items/search 不该被当成任务编号: %d %s", r.Code, r.Raw)
	}

	// ⑧ 未登录 401（MCP 令牌 403 在 TestWorkItemRESTAuthBoundaries 里按表钉）
	if r := wiredCall(srv, "GET", "/api/v1/work-items/search?workflow_id=wf-a&q="+enc("归档"), nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401: %d %s", r.Code, r.Raw)
	}
}

// itemSeq 取任务的板内序号。
func itemSeq(t *testing.T, call func(m, p string, body any) wiredResp, id int) any {
	t.Helper()
	r := call("GET", "/api/v1/work-items/"+strconv.Itoa(id), nil)
	if r.Code != http.StatusOK {
		t.Fatalf("取任务 %d: %d %s", id, r.Code, r.Raw)
	}
	return itemOf(t, r)["seq"]
}

// 响应的字段名是页面与测试共同依赖的契约：顶层只有这几个键（next_offset 仅在还有更多时出现），每条命中的键也固定。
func TestWorkItemSearchRESTResponseShape(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	call := func(m, p string, body any) wiredResp {
		return wiredCall(srv, m, p, body, "Authorization", "Bearer "+tok)
	}
	for i := 0; i < 3; i++ {
		if r := call("POST", "/api/v1/work-items", map[string]any{"workflow_id": "wf-shape", "title": "形状检验任务" + strconv.Itoa(i), "description": "说明里也有形状检验"}); r.Code != http.StatusCreated {
			t.Fatalf("创建: %d %s", r.Code, r.Raw)
		}
	}
	if err := srv.store.SyncSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	keysOf := func(m map[string]any) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}

	r := call("GET", "/api/v1/work-items/search?workflow_id=wf-shape&limit=2&q="+url.QueryEscape("形状检验"), nil)
	if r.Code != http.StatusOK {
		t.Fatalf("应 200: %d %s", r.Code, r.Raw)
	}
	if got, want := keysOf(r.Body), []string{"facets", "hits", "next_offset", "scope_total", "search", "terms", "total"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("顶层字段不符：\n got %v\nwant %v", got, want)
	}
	if got, want := keysOf(r.Body["facets"].(map[string]any)), []string{"states"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("facets 的字段不符: %v", got)
	}
	if got, want := keysOf(r.Body["facets"].(map[string]any)["states"].(map[string]any)), []string{"abandoned", "doing", "done", "review", "shelved", "todo", "user_review"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("facets.states 应是七个状态（含评审、已废弃）: %v", got)
	}
	if got, want := keysOf(r.Body["search"].(map[string]any)), []string{"mode"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("走索引时 search 只有 mode（reason 为空时省略）: %v\n%s", got, r.Raw)
	}
	hits := searchHits(t, r)
	if len(hits) != 2 {
		t.Fatalf("limit=2 应给 2 条: %d", len(hits))
	}
	// 标题与说明都命中：有片段、有 title_match，没有 seq_match
	if got, want := keysOf(hits[0]), []string{"item", "snippet", "snippet_field", "title_match"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("命中的字段不符：\n got %v\nwant %v", got, want)
	}
	for _, k := range []string{"id", "workflow_id", "seq", "title", "kind", "state", "description", "updated_at"} {
		if _, ok := searchHitItem(t, hits[0])[k]; !ok {
			t.Fatalf("命中里的任务缺字段 %s: %v", k, searchHitItem(t, hits[0]))
		}
	}

	// 回退时说明原因：关掉「页面搜索走全文索引」后，search 里有 mode=legacy 与 reason
	if err := srv.store.SetPageSearchViaIndex(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	r = call("GET", "/api/v1/work-items/search?workflow_id=wf-shape&q="+url.QueryEscape("形状检验"), nil)
	info, _ := r.Body["search"].(map[string]any)
	if info["mode"] != "legacy" || info["reason"] != "switch_off" {
		t.Fatalf("开关关掉时应回退并说明原因: %s", r.Raw)
	}
	if len(searchHits(t, r)) != 3 {
		t.Fatalf("回退时照样有结果: %s", r.Raw)
	}
}

// 参数校验：缺检索词 / 检索词全是空白 → 400「请输入检索词」；limit / offset 不是非负整数 → 400。
func TestWorkItemSearchRESTValidation(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	call := func(p string) wiredResp {
		return wiredCall(srv, "GET", p, nil, "Authorization", "Bearer "+tok)
	}
	for name, c := range map[string]struct{ path, want string }{
		"缺 q":           {"/api/v1/work-items/search?workflow_id=wf-a", "请输入检索词"},
		"q 为空":          {"/api/v1/work-items/search?workflow_id=wf-a&q=", "请输入检索词"},
		"q 全是空白":        {"/api/v1/work-items/search?workflow_id=wf-a&q=%20%20%09", "请输入检索词"},
		"limit 不是数字":    {"/api/v1/work-items/search?q=x&limit=abc", "limit"},
		"limit 为负":      {"/api/v1/work-items/search?q=x&limit=-1", "limit"},
		"limit 是小数":     {"/api/v1/work-items/search?q=x&limit=1.5", "limit"},
		"offset 不是数字":   {"/api/v1/work-items/search?q=x&offset=abc", "offset"},
		"offset 为负":     {"/api/v1/work-items/search?q=x&offset=-3", "offset"},
		"offset 刚好为 -1": {"/api/v1/work-items/search?q=x&offset=-1", "offset"},
	} {
		r := call(c.path)
		if r.Code != http.StatusBadRequest || !strings.Contains(r.Raw, c.want) {
			t.Fatalf("%s 应 400 并提到「%s」: %d %s", name, c.want, r.Code, r.Raw)
		}
	}
	// 合法的边界值照常：limit=0 / 超大 limit（取上限）/ 超出范围的 offset（空页）
	for _, p := range []string{"limit=0", "limit=100000", "offset=999999", "limit=1&offset=0"} {
		if r := call("/api/v1/work-items/search?q=x&" + p); r.Code != http.StatusOK {
			t.Fatalf("%s 应 200: %d %s", p, r.Code, r.Raw)
		}
	}
}
