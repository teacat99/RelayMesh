package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

func TestEtagMatches(t *testing.T) {
	etag := weakETag([]byte("内容"))
	if !strings.HasPrefix(etag, `W/"`) || !strings.HasSuffix(etag, `"`) {
		t.Fatalf("应是弱校验符: %s", etag)
	}
	if etag != weakETag([]byte("内容")) || etag == weakETag([]byte("内容 ")) {
		t.Fatalf("同样内容同一个 ETag，不同内容不同: %s", etag)
	}
	strong := strings.TrimPrefix(etag, "W/")
	cases := []struct {
		name   string
		header string
		want   bool
	}{
		{"空头", "", false},
		{"弱 = 弱", etag, true},
		{"弱比较：对方是强校验符也算命中", strong, true},
		{"星号", "*", true},
		{"多个里命中一个", `"other", ` + etag + `, W/"x"`, true},
		{"首尾空白", "  " + etag + "  ", true},
		{"不同", `W/"deadbeef"`, false},
		{"前缀相同但不等", strings.TrimSuffix(etag, `"`) + `0"`, false},
	}
	for _, tc := range cases {
		if got := etagMatches(tc.header, etag); got != tc.want {
			t.Errorf("%s: etagMatches(%q) = %v，应为 %v", tc.name, tc.header, got, tc.want)
		}
	}
	if etagMatches(etag, "") {
		t.Error("服务端没有 ETag 时不能命中")
	}
}

// 整表序列化与改造前的 c.JSON(200, gin.H{"sessions": …}) 逐字节一致；ETag 不含 last_keepalive_at，其余字段入版本。
func TestMarshalSessionsPayloadVersion(t *testing.T) {
	t1 := time.Date(2026, 10, 19, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(40 * time.Second)
	mk := func(keepalive *time.Time) []model.FeedbackSession {
		return []model.FeedbackSession{
			{ID: "a", WorkflowID: "wf", Summary: "第一轮 <b>&</b>", Status: "pending", IsMCPActive: true, LastKeepaliveAt: keepalive},
			{ID: "b", WorkflowID: "wf", Summary: "第二轮", Status: "completed"},
		}
	}

	rows := mk(&t1)
	want, err := json.Marshal(gin.H{"sessions": rows})
	if err != nil {
		t.Fatal(err)
	}
	body, etag1, err := marshalSessionsPayload(rows)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != string(want) {
		t.Fatalf("正文必须与改造前逐字节一致:\n got=%s\nwant=%s", body, want)
	}
	if rows[0].LastKeepaliveAt != &t1 {
		t.Fatal("序列化版本时临时清掉的 last_keepalive_at 必须还原")
	}
	if !strings.Contains(string(body), `"last_keepalive_at"`) {
		t.Fatalf("响应正文里要带 last_keepalive_at: %s", body)
	}

	// 心跳时间变了：正文变、ETag 不变
	rows2 := mk(&t2)
	body2, etag2, err := marshalSessionsPayload(rows2)
	if err != nil {
		t.Fatal(err)
	}
	if etag1 != etag2 {
		t.Fatalf("last_keepalive_at 不应进入版本: %s vs %s", etag1, etag2)
	}
	if string(body) == string(body2) {
		t.Fatal("正文里的 last_keepalive_at 应随心跳变化")
	}

	// 没有心跳（没有 Agent 在等）与有心跳的版本一致：等待者开始 / 结束只靠 is_mcp_active 等字段体现
	body3, etag3, err := marshalSessionsPayload(mk(nil))
	if err != nil {
		t.Fatal(err)
	}
	if etag3 != etag1 || strings.Contains(string(body3), "last_keepalive_at") {
		t.Fatalf("无心跳行的版本应与有心跳时一致，且正文不含该字段: %s vs %s", etag3, etag1)
	}

	// 其余字段全部入版本
	mutations := map[string]func(r []model.FeedbackSession){
		"正文":           func(r []model.FeedbackSession) { r[1].Summary += "。" },
		"状态":           func(r []model.FeedbackSession) { r[0].Status = "completed" },
		"等待者在线":        func(r []model.FeedbackSession) { r[0].IsMCPActive = false },
		"等待者开始时间":      func(r []model.FeedbackSession) { r[0].MCPActiveAt = &t1 },
		"多一行":          func(r []model.FeedbackSession) { r[0].ID = "a2" },
		"回复内容":         func(r []model.FeedbackSession) { r[1].ResponseText = "好" },
		"更新时间":         func(r []model.FeedbackSession) { r[1].UpdatedAt = t2 },
		"用户消息追加":       func(r []model.FeedbackSession) { r[1].UserMessages = []string{"追加"} },
		"等待者超时设置":      func(r []model.FeedbackSession) { r[0].MCPTimeoutSec = 600 },
		"带心跳的行变化也要入版本": func(r []model.FeedbackSession) { r[0].Title = "标题" },
	}
	for name, mutate := range mutations {
		rows := mk(&t1)
		mutate(rows)
		_, etag, err := marshalSessionsPayload(rows)
		if err != nil {
			t.Fatal(err)
		}
		if etag == etag1 {
			t.Errorf("%s 变化后 ETag 必须变化", name)
		}
	}
}

func rawGet(srv *Server, path string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	srv.Engine().ServeHTTP(w, req)
	return w
}

// GET /workflows/{id}/sessions：带 ETag 与 no-cache，If-None-Match 命中回 304（无正文、无 Content-Encoding），
// 内容变化或换了接口形状就回 200。
func TestWorkflowSessionsConditionalGet(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + tok}
	ctx := context.Background()
	const wf = "wf-etag"
	path := "/api/v1/workflows/" + wf + "/sessions"

	sess, err := srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{SessionID: "s-etag-1", WorkflowID: wf, ProjectDirectory: "/tmp/etag", Title: "t", Summary: "第一轮", TimeoutSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}

	first := rawGet(srv, path, auth...)
	if first.Code != http.StatusOK {
		t.Fatalf("首次应 200: %d %s", first.Code, first.Body.String())
	}
	etag := first.Header().Get("ETag")
	if !strings.HasPrefix(etag, `W/"`) {
		t.Fatalf("应带弱 ETag: %q", etag)
	}
	if cc := first.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("Cache-Control 应为 private, no-cache: %q", cc)
	}
	var parsed struct {
		Sessions []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &parsed); err != nil || len(parsed.Sessions) != 1 || parsed.Sessions[0]["session_id"] != "s-etag-1" {
		t.Fatalf("正文形状应保持 {sessions:[…]}: %v %s", err, first.Body.String())
	}

	// 条件请求命中：304，无正文
	hit := rawGet(srv, path, append([]string{"If-None-Match", etag}, auth...)...)
	if hit.Code != http.StatusNotModified || hit.Body.Len() != 0 {
		t.Fatalf("命中应 304 且无正文: %d len=%d", hit.Code, hit.Body.Len())
	}
	if hit.Header().Get("ETag") != etag {
		t.Fatalf("304 也要带回 ETag: %q", hit.Header().Get("ETag"))
	}

	// 走 gzip：200 压缩，304 不带 Content-Encoding
	gz200 := rawGet(srv, path, append([]string{"Accept-Encoding", "gzip"}, auth...)...)
	if gz200.Code != http.StatusOK || gz200.Header().Get("Content-Encoding") != "gzip" || gz200.Header().Get("ETag") != etag {
		t.Fatalf("gzip 200: code=%d enc=%q etag=%q（同一份内容在压缩与不压缩下 ETag 必须一致）", gz200.Code, gz200.Header().Get("Content-Encoding"), gz200.Header().Get("ETag"))
	}
	gz304 := rawGet(srv, path, append([]string{"Accept-Encoding", "gzip", "If-None-Match", etag}, auth...)...)
	if gz304.Code != http.StatusNotModified || gz304.Header().Get("Content-Encoding") != "" || gz304.Body.Len() != 0 {
		t.Fatalf("gzip 下 304 不能带 Content-Encoding 与正文: code=%d enc=%q len=%d", gz304.Code, gz304.Header().Get("Content-Encoding"), gz304.Body.Len())
	}
	if gz304.Header().Get("Vary") == "" {
		t.Fatal("304 应保留 Vary: Accept-Encoding")
	}

	// 别人的 ETag 不命中
	if miss := rawGet(srv, path, append([]string{"If-None-Match", `W/"nope"`}, auth...)...); miss.Code != http.StatusOK {
		t.Fatalf("不同 ETag 应 200: %d", miss.Code)
	}

	// Agent 的心跳只改 last_keepalive_at：ETag 不变（页面重连 / 切回时仍是 304），而 200 正文里带上它
	srv.mcpServer.RecordKeepaliveResponse(sess.ID)
	if kept := rawGet(srv, path, append([]string{"If-None-Match", etag}, auth...)...); kept.Code != http.StatusNotModified {
		t.Fatalf("只有心跳变化时应仍命中 304: %d %s", kept.Code, kept.Body.String())
	}
	if full := rawGet(srv, path, auth...); full.Header().Get("ETag") != etag || !strings.Contains(full.Body.String(), "last_keepalive_at") {
		t.Fatalf("心跳后不带条件的 200 应带 last_keepalive_at 且 ETag 不变: etag=%q body=%s", full.Header().Get("ETag"), full.Body.String())
	}

	// 会话内容变化：新 ETag，旧 ETag 不再命中
	if _, err := srv.store.SubmitFeedback(ctx, store.SubmitFeedbackInput{SessionID: sess.ID, ResponseText: "收到"}); err != nil {
		t.Fatal(err)
	}
	changed := rawGet(srv, path, append([]string{"If-None-Match", etag}, auth...)...)
	if changed.Code != http.StatusOK || changed.Header().Get("ETag") == etag {
		t.Fatalf("内容变化后应 200 且 ETag 变化: %d %q", changed.Code, changed.Header().Get("ETag"))
	}

	// 鉴权不受影响：没有凭据照旧 401（不能因为带了 If-None-Match 就绕过）
	if anon := rawGet(srv, path, "If-None-Match", etag); anon.Code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401: %d", anon.Code)
	}
}

// GET /work-items（#353 B）：任务清单带弱 ETag 与 no-cache，If-None-Match 命中回 304（无正文、gzip 下也不带 Content-Encoding）；
// 任务变化或换了查询条件就回 200；正文形状与改造前一致（items / counts / workflows / board_key / links）。
func TestWorkItemsConditionalGet(t *testing.T) {
	srv, _ := newConvergenceServer(t, nil)
	jwt := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + jwt}
	const wf = "wf-etag-items"
	path := "/api/v1/work-items?workflow_id=" + wf + "&with_links=1"
	create := func(title string) {
		t.Helper()
		if res := wiredCall(srv, "POST", "/api/v1/work-items", map[string]any{"workflow_id": wf, "title": title}, auth...); res.Code != http.StatusCreated {
			t.Fatalf("创建应 201: %d %s", res.Code, res.Raw)
		}
	}
	create("第一件")

	first := rawGet(srv, path, auth...)
	if first.Code != http.StatusOK {
		t.Fatalf("首次应 200: %d %s", first.Code, first.Body.String())
	}
	etag := first.Header().Get("ETag")
	if !strings.HasPrefix(etag, `W/"`) {
		t.Fatalf("应带弱 ETag: %q", etag)
	}
	if cc := first.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("Cache-Control 应为 private, no-cache: %q", cc)
	}
	if ct := first.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type 应为 JSON: %q", ct)
	}
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal(first.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("正文应是 JSON 对象: %v %s", err, first.Body.String())
	}
	for _, key := range []string{"items", "counts", "workflows", "board_key", "links"} {
		if _, ok := parsed[key]; !ok {
			t.Fatalf("正文缺少 %q（形状应与改造前一致）: %s", key, first.Body.String())
		}
	}
	var items []map[string]any
	if err := json.Unmarshal(parsed["items"], &items); err != nil || len(items) != 1 || items[0]["title"] != "第一件" {
		t.Fatalf("items 应是这一件任务: %v %s", err, parsed["items"])
	}

	// 同样内容再取一次：ETag 不变（内容哈希，不依赖请求时间）
	if again := rawGet(srv, path, auth...); again.Header().Get("ETag") != etag {
		t.Fatalf("内容没变时 ETag 必须不变: %q → %q", etag, again.Header().Get("ETag"))
	}

	// 条件请求命中：304，无正文，仍带 ETag 与 no-cache
	hit := rawGet(srv, path, append([]string{"If-None-Match", etag}, auth...)...)
	if hit.Code != http.StatusNotModified || hit.Body.Len() != 0 {
		t.Fatalf("命中应 304 且无正文: %d len=%d", hit.Code, hit.Body.Len())
	}
	if hit.Header().Get("ETag") != etag || hit.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("304 也要带回 ETag 与 Cache-Control: %q %q", hit.Header().Get("ETag"), hit.Header().Get("Cache-Control"))
	}

	// 走 gzip：200 压缩且 ETag 一致，304 不带 Content-Encoding
	gz200 := rawGet(srv, path, append([]string{"Accept-Encoding", "gzip"}, auth...)...)
	if gz200.Code != http.StatusOK || gz200.Header().Get("ETag") != etag {
		t.Fatalf("gzip 200: code=%d etag=%q（压缩与否 ETag 必须一致）", gz200.Code, gz200.Header().Get("ETag"))
	}
	gz304 := rawGet(srv, path, append([]string{"Accept-Encoding", "gzip", "If-None-Match", etag}, auth...)...)
	if gz304.Code != http.StatusNotModified || gz304.Header().Get("Content-Encoding") != "" || gz304.Body.Len() != 0 {
		t.Fatalf("gzip 下 304 不能带 Content-Encoding 与正文: code=%d enc=%q len=%d", gz304.Code, gz304.Header().Get("Content-Encoding"), gz304.Body.Len())
	}

	// 别人的 ETag 不命中；换了查询条件（不带 with_links，正文少了 links）是另一份内容，旧 ETag 不能命中它
	if miss := rawGet(srv, path, append([]string{"If-None-Match", `W/"nope"`}, auth...)...); miss.Code != http.StatusOK {
		t.Fatalf("不同 ETag 应 200: %d", miss.Code)
	}
	other := rawGet(srv, "/api/v1/work-items?workflow_id="+wf, append([]string{"If-None-Match", etag}, auth...)...)
	if other.Code != http.StatusOK || other.Header().Get("ETag") == etag {
		t.Fatalf("另一种查询的响应不能被这份的 ETag 命中: code=%d etag=%q", other.Code, other.Header().Get("ETag"))
	}

	// 任务变化：新 ETag，旧 ETag 不再命中
	create("第二件")
	changed := rawGet(srv, path, append([]string{"If-None-Match", etag}, auth...)...)
	if changed.Code != http.StatusOK || changed.Header().Get("ETag") == etag {
		t.Fatalf("内容变化后应 200 且 ETag 变化: %d %q", changed.Code, changed.Header().Get("ETag"))
	}
	if !strings.Contains(changed.Body.String(), "第二件") {
		t.Fatalf("变化后的正文应带上新任务: %s", changed.Body.String())
	}

	// 鉴权不受影响：没有凭据照旧 401（不能因为带了 If-None-Match 就绕过）
	if anon := rawGet(srv, path, "If-None-Match", etag); anon.Code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401: %d", anon.Code)
	}
}

// 切换工作流时每次都要取一遍的那几份（#353 B）：分支动态、检查点、确认项、待答复、进展流、文档目录都带弱 ETag——
// 200 带 ETag 与 no-cache，同样内容 ETag 不变，If-None-Match 命中回 304 且无正文（gzip 下也不带 Content-Encoding），别人的 ETag 不命中，没登录照旧 401。
func TestSwitchFetchEndpointsConditional(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + tok}
	const wf = "wf-switch-fetch"
	for _, path := range []string{
		"/api/v1/workflows/" + wf + "/branch-feed",
		"/api/v1/workflows/" + wf + "/checkpoints",
		"/api/v1/workflows/" + wf + "/confirms",
		"/api/v1/workflows/" + wf + "/confirms/board",
		"/api/v1/workflows/" + wf + "/work-updates?limit=60",
		"/api/v1/workflows/" + wf + "/docs",
	} {
		first := rawGet(srv, path, auth...)
		if first.Code != http.StatusOK {
			t.Fatalf("%s 首次应 200: %d %s", path, first.Code, first.Body.String())
		}
		etag := first.Header().Get("ETag")
		if !strings.HasPrefix(etag, `W/"`) {
			t.Fatalf("%s 应带弱 ETag: %q", path, etag)
		}
		if cc := first.Header().Get("Cache-Control"); cc != "private, no-cache" {
			t.Fatalf("%s 的 Cache-Control 应为 private, no-cache: %q", path, cc)
		}
		if !json.Valid(first.Body.Bytes()) {
			t.Fatalf("%s 的正文应是 JSON: %s", path, first.Body.String())
		}
		if again := rawGet(srv, path, auth...); again.Header().Get("ETag") != etag {
			t.Fatalf("%s 内容没变时 ETag 必须不变: %q → %q", path, etag, again.Header().Get("ETag"))
		}
		hit := rawGet(srv, path, append([]string{"If-None-Match", etag}, auth...)...)
		if hit.Code != http.StatusNotModified || hit.Body.Len() != 0 || hit.Header().Get("ETag") != etag {
			t.Fatalf("%s 命中应 304、无正文且带回 ETag: %d len=%d etag=%q", path, hit.Code, hit.Body.Len(), hit.Header().Get("ETag"))
		}
		gz304 := rawGet(srv, path, append([]string{"Accept-Encoding", "gzip", "If-None-Match", etag}, auth...)...)
		if gz304.Code != http.StatusNotModified || gz304.Header().Get("Content-Encoding") != "" || gz304.Body.Len() != 0 {
			t.Fatalf("%s gzip 下 304 不能带 Content-Encoding 与正文: code=%d enc=%q", path, gz304.Code, gz304.Header().Get("Content-Encoding"))
		}
		if miss := rawGet(srv, path, append([]string{"If-None-Match", `W/"nope"`}, auth...)...); miss.Code != http.StatusOK {
			t.Fatalf("%s 不同 ETag 应 200: %d", path, miss.Code)
		}
		if anon := rawGet(srv, path, "If-None-Match", etag); anon.Code != http.StatusUnauthorized {
			t.Fatalf("%s 未登录应 401（不能因为带了 If-None-Match 就绕过）: %d", path, anon.Code)
		}
	}

	// Agent 会话列表的正文带「现在」时间（页面用它校准相对时间），每次内容都不同——加 ETag 只会永远不命中，
	// 命中时还会让页面拿着旧的「现在」去算「N 分钟前」。所以它不带 ETag；切换时的重复请求在页面一侧去掉。
	as := rawGet(srv, "/api/v1/agent-sessions?workflow_id="+wf+"&limit=50", auth...)
	if as.Code != http.StatusOK || as.Header().Get("ETag") != "" {
		t.Fatalf("agent-sessions 不应带 ETag: code=%d etag=%q", as.Code, as.Header().Get("ETag"))
	}
}

// weakETagIgnoringNumber（#353 B / D-519）：只略过指定键的数值，其余一字不差地计入；没出现这个键时与 weakETag 完全相同。
func TestWeakETagIgnoringNumber(t *testing.T) {
	const key = "due_in_sec"
	same := []struct{ name, a, b string }{
		{"数值不同（正负、位数都不同）", `{"items":[{"id":1,"due_in_sec":259200,"due_state":""},{"id":2,"due_in_sec":-5}]}`, `{"items":[{"id":1,"due_in_sec":259199,"due_state":""},{"id":2,"due_in_sec":120}]}`},
		{"键在对象末尾", `{"a":1,"due_in_sec":10}`, `{"a":1,"due_in_sec":9}`},
		{"键在对象开头", `{"due_in_sec":10,"a":1}`, `{"due_in_sec":99999,"a":1}`},
		{"嵌套里也略过", `{"x":{"y":[{"due_in_sec":3}]}}`, `{"x":{"y":[{"due_in_sec":4}]}}`},
	}
	for _, tc := range same {
		if a, b := weakETagIgnoringNumber([]byte(tc.a), key), weakETagIgnoringNumber([]byte(tc.b), key); a != b {
			t.Errorf("%s：只有 %s 的数值不同，ETag 应相同: %s ≠ %s", tc.name, key, a, b)
		}
	}
	diff := []struct{ name, a, b string }{
		{"别的字段变了", `{"id":1,"due_in_sec":10}`, `{"id":2,"due_in_sec":10}`},
		{"状态翻转：due_state 是另一个键，照常计入", `{"due_state":"","due_in_sec":86401}`, `{"due_state":"soon","due_in_sec":86399}`},
		{"键出现与否", `{"id":1}`, `{"id":1,"due_in_sec":10}`},
		{"键后面不是数字时一个字节也不略过", `{"due_in_sec":null}`, `{"due_in_sec":5}`},
		{"字符串值里写着键名的文字不被误判（引号带反斜杠）", `{"note":"x\"due_in_sec\":1"}`, `{"note":"x\"due_in_sec\":2"}`},
		{"类似的键名不被略过", `{"due_in_sec2":1}`, `{"due_in_sec2":2}`},
	}
	for _, tc := range diff {
		if a, b := weakETagIgnoringNumber([]byte(tc.a), key), weakETagIgnoringNumber([]byte(tc.b), key); a == b {
			t.Errorf("%s：内容真的不同，ETag 不能相同: %s", tc.name, a)
		}
	}
	for _, body := range []string{`{"id":1}`, ``, `[]`, `{"due_in_sec2":7}`} {
		if got, want := weakETagIgnoringNumber([]byte(body), key), weakETag([]byte(body)); got != want {
			t.Errorf("正文里没有 %q 这个键时应与 weakETag 完全相同: %q → %s ≠ %s", key, body, got, want)
		}
	}
	if e := weakETagIgnoringNumber([]byte(`{"due_in_sec":5}`), key); !strings.HasPrefix(e, `W/"`) || !strings.HasSuffix(e, `"`) {
		t.Errorf("应是弱校验符: %s", e)
	}
}

// GET /work-items 的 ETag 不被 due_in_sec（距截止的秒数，读取时现算、每秒都变）拖累：带截止时间的任务在清单里每过一秒数值就不同，
// 内容哈希若算进去，生产上就一次 304 也拿不到（#353 B 复测：D-519）。过一秒多再取：正文不同、ETag 相同、If-None-Match 命中 304；
// 真正的内容变化（新增任务）照常换 ETag。
func TestWorkItemsETagIgnoresDueCountdown(t *testing.T) {
	srv, _ := newConvergenceServer(t, nil)
	jwt := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + jwt}
	const wf = "wf-etag-due"
	path := "/api/v1/work-items?workflow_id=" + wf + "&with_links=1"
	due := time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
	for _, body := range []map[string]any{
		{"workflow_id": wf, "title": "有截止", "due_at": due},
		{"workflow_id": wf, "title": "没截止"},
	} {
		if res := wiredCall(srv, "POST", "/api/v1/work-items", body, auth...); res.Code != http.StatusCreated {
			t.Fatalf("创建应 201: %d %s", res.Code, res.Raw)
		}
	}

	first := rawGet(srv, path, auth...)
	if first.Code != http.StatusOK {
		t.Fatalf("首次应 200: %d %s", first.Code, first.Body.String())
	}
	if !strings.Contains(first.Body.String(), `"due_in_sec":`) {
		t.Fatalf("夹具应带 due_in_sec（否则这条测试什么也没守住）: %s", first.Body.String())
	}
	etag := first.Header().Get("ETag")
	if !strings.HasPrefix(etag, `W/"`) {
		t.Fatalf("应带弱 ETag: %q", etag)
	}

	time.Sleep(1100 * time.Millisecond) // due_in_sec 是向下取整的秒数：过了一秒多必然少 1
	second := rawGet(srv, path, auth...)
	if second.Code != http.StatusOK {
		t.Fatalf("再取应 200: %d", second.Code)
	}
	if second.Body.String() == first.Body.String() {
		t.Fatalf("过了一秒多 due_in_sec 应已变化（夹具没覆盖到会漂移的字段）")
	}
	if got := second.Header().Get("ETag"); got != etag {
		t.Fatalf("只有 due_in_sec 变了，ETag 必须不变: %q → %q", etag, got)
	}
	hit := rawGet(srv, path, append([]string{"If-None-Match", etag}, auth...)...)
	if hit.Code != http.StatusNotModified || hit.Body.Len() != 0 {
		t.Fatalf("带着第一次的 ETag 应命中 304 且无正文: %d len=%d", hit.Code, hit.Body.Len())
	}

	// 真的有内容变化（新增一件任务）：新 ETag，旧的不再命中
	if res := wiredCall(srv, "POST", "/api/v1/work-items", map[string]any{"workflow_id": wf, "title": "第三件"}, auth...); res.Code != http.StatusCreated {
		t.Fatalf("创建应 201: %d %s", res.Code, res.Raw)
	}
	changed := rawGet(srv, path, append([]string{"If-None-Match", etag}, auth...)...)
	if changed.Code != http.StatusOK || changed.Header().Get("ETag") == etag {
		t.Fatalf("内容变化后应 200 且 ETag 变化: %d %q", changed.Code, changed.Header().Get("ETag"))
	}
}
