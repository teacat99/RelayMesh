package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

func searchTestServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return NewServer(&config.Config{}, st, nil), st
}

func searchDo(t *testing.T, srv *Server, method, target, body string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	srv.engine.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestSearchRESTHitsFiltersAndValidation(t *testing.T) {
	srv, st := searchTestServer(t)
	ctx := context.Background()
	if _, err := st.CreateProjectDoc(ctx, store.ProjectDocInput{WorkflowID: "wf1", Path: "design/export.md", Title: "归档导出设计", Body: "增量打包的方案"}, store.DocActor{Kind: "human"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&model.WorkItem{WorkflowID: "wf1", BoardKey: "w:wf1", Seq: 1, Title: "实现归档导出", Kind: "feature", State: "todo", CreatedBy: "human"}).Error; err != nil {
		t.Fatal(err)
	}

	code, body := searchDo(t, srv, http.MethodGet, "/api/v1/search?q="+url.QueryEscape("归档导出"), "")
	if code != http.StatusOK {
		t.Fatalf("HTTP %d %v", code, body)
	}
	hits, _ := body["hits"].([]any)
	if len(hits) != 2 {
		t.Fatalf("文档与任务都应命中: %v", body)
	}
	for _, h := range hits {
		m := h.(map[string]any)
		if m["kind"] == nil || m["ref"] == nil || m["title"] == nil {
			t.Fatalf("命中缺字段: %v", m)
		}
	}
	if terms, _ := body["terms"].([]any); len(terms) == 0 {
		t.Fatalf("应带归一后的查询词给前端高亮: %v", body)
	}

	code, body = searchDo(t, srv, http.MethodGet, "/api/v1/search?q="+url.QueryEscape("归档导出")+"&kinds=task", "")
	if code != http.StatusOK || len(body["hits"].([]any)) != 1 {
		t.Fatalf("类型过滤: %d %v", code, body)
	}

	// 只剩单个汉字：200 + too_short，不是错误
	code, body = searchDo(t, srv, http.MethodGet, "/api/v1/search?q="+url.QueryEscape("归"), "")
	if code != http.StatusOK || body["too_short"] != true {
		t.Fatalf("单字: %d %v", code, body)
	}

	for _, bad := range []string{
		"/api/v1/search",
		"/api/v1/search?q=%20%20",
		"/api/v1/search?q=abc&project_id=x",
		"/api/v1/search?q=abc&project_id=0",
		"/api/v1/search?q=abc&limit=-1",
		"/api/v1/search?q=abc&limit=zz",
		"/api/v1/search?q=abc&kinds=nope",
		"/api/v1/search?q=abc&cursor=bogus",
		"/api/v1/search?q=abc&project_id=1&workflow_id=wf1",
	} {
		if code, body := searchDo(t, srv, http.MethodGet, bad, ""); code != http.StatusBadRequest {
			t.Errorf("%s 应是 400, got %d %v", bad, code, body)
		}
	}
	if code, _ := searchDo(t, srv, http.MethodGet, "/api/v1/search?q=abc&project_id=424242", ""); code != http.StatusNotFound {
		t.Errorf("不存在的项目应是 404, got %d", code)
	}
}

func TestSearchRESTSwitchAndStatus(t *testing.T) {
	srv, st := searchTestServer(t)
	if err := st.DB().Create(&model.WorkItem{WorkflowID: "wf1", BoardKey: "w:wf1", Seq: 1, Title: "开关检验任务", Kind: "feature", State: "todo", CreatedBy: "human"}).Error; err != nil {
		t.Fatal(err)
	}

	code, body := searchDo(t, srv, http.MethodGet, "/api/v1/search/status", "")
	if code != http.StatusOK || body["enabled"] != true || body["available"] != true {
		t.Fatalf("默认应开启: %d %v", code, body)
	}
	if kinds, _ := body["kinds"].([]any); len(kinds) != 6 {
		t.Fatalf("状态应列出六类内容（含「用户追加」，#303 B）: %v", body)
	}

	code, _ = searchDo(t, srv, http.MethodPut, "/api/v1/search/settings", `{"index_enabled": false}`)
	if code != http.StatusOK {
		t.Fatalf("关闭: HTTP %d", code)
	}
	code, body = searchDo(t, srv, http.MethodGet, "/api/v1/search?q="+url.QueryEscape("开关检验"), "")
	if code != http.StatusServiceUnavailable || body["error"] != "search_unavailable" || body["reason"] != "disabled" {
		t.Fatalf("关闭后应是 503 search_unavailable: %d %v", code, body)
	}
	_, body = searchDo(t, srv, http.MethodGet, "/api/v1/search/status", "")
	if body["enabled"] != false || body["reason"] != "disabled" {
		t.Fatalf("关闭后状态: %v", body)
	}

	code, _ = searchDo(t, srv, http.MethodPut, "/api/v1/search/settings", `{"index_enabled": true}`)
	if code != http.StatusOK {
		t.Fatalf("重新打开: HTTP %d", code)
	}
	code, body = searchDo(t, srv, http.MethodGet, "/api/v1/search?q="+url.QueryEscape("开关检验"), "")
	if code != http.StatusOK || len(body["hits"].([]any)) != 1 {
		t.Fatalf("重新打开后应可搜: %d %v", code, body)
	}

	for _, bad := range []string{``, `{}`, `{"index_enabled": "yes"}`, `not json`} {
		if code, _ := searchDo(t, srv, http.MethodPut, "/api/v1/search/settings", bad); code != http.StatusBadRequest {
			t.Errorf("请求体 %q 应是 400, got %d", bad, code)
		}
	}
}

func TestSearchRESTEnvOffRejectsEnable(t *testing.T) {
	t.Setenv("RELAYMESH_SEARCH_INDEX", "off")
	srv, _ := searchTestServer(t)
	code, body := searchDo(t, srv, http.MethodGet, "/api/v1/search?q=abc", "")
	if code != http.StatusServiceUnavailable || body["reason"] != "env_off" {
		t.Fatalf("环境变量关闭: %d %v", code, body)
	}
	code, body = searchDo(t, srv, http.MethodPut, "/api/v1/search/settings", `{"index_enabled": true}`)
	if code != http.StatusConflict || body["reason"] != "env_off" {
		t.Fatalf("环境变量强制关闭时打开应是 409: %d %v", code, body)
	}
}

// 页面搜索走全文索引的开关（#266 / 1c）：和全文索引的开关共用 PUT /search/settings，两项都可选、至少给一项。
func TestSearchRESTPageIndexSwitch(t *testing.T) {
	srv, _ := searchTestServer(t)

	code, body := searchDo(t, srv, http.MethodGet, "/api/v1/search/status", "")
	if code != http.StatusOK || body["page_index"] != true {
		t.Fatalf("页面开关默认应是开: %d %v", code, body)
	}
	pages, ok := body["page_index_pages"].([]any)
	if !ok {
		t.Fatalf("page_index_pages 应是数组（没有页面接入时是空数组、不是 null）: %v", body)
	}
	if len(pages) != len(store.PageSearchWired) {
		t.Fatalf("接入的页面清单应与服务端一致: %v vs %v", pages, store.PageSearchWired)
	}

	// 只给页面开关：关
	code, body = searchDo(t, srv, http.MethodPut, "/api/v1/search/settings", `{"page_index_enabled": false}`)
	if code != http.StatusOK || body["status"] != "ok" {
		t.Fatalf("关闭页面开关: %d %v", code, body)
	}
	if idx, _ := body["index"].(map[string]any); idx == nil || idx["page_index"] != false || idx["enabled"] != true {
		t.Fatalf("PUT 的回执应带最新状态：页面开关关、全文索引不受影响: %v", body)
	}
	_, body = searchDo(t, srv, http.MethodGet, "/api/v1/search/status", "")
	if body["page_index"] != false || body["enabled"] != true {
		t.Fatalf("状态: %v", body)
	}

	// 只给索引开关：页面开关保持原样（关）
	if code, _ := searchDo(t, srv, http.MethodPut, "/api/v1/search/settings", `{"index_enabled": false}`); code != http.StatusOK {
		t.Fatalf("关全文索引: %d", code)
	}
	_, body = searchDo(t, srv, http.MethodGet, "/api/v1/search/status", "")
	if body["page_index"] != false || body["enabled"] != false || body["reason"] != "disabled" {
		t.Fatalf("索引关闭时状态仍应照实回显页面开关: %v", body)
	}

	// 两个一起给
	code, _ = searchDo(t, srv, http.MethodPut, "/api/v1/search/settings", `{"index_enabled": true, "page_index_enabled": true}`)
	if code != http.StatusOK {
		t.Fatalf("两项一起: %d", code)
	}
	_, body = searchDo(t, srv, http.MethodGet, "/api/v1/search/status", "")
	if body["page_index"] != true || body["enabled"] != true {
		t.Fatalf("两项一起应都生效: %v", body)
	}

	for _, bad := range []string{`{"page_index_enabled": "yes"}`, `{"page_index_enabled": null}`, `{"page_index_enabled": 1}`, `{"other": true}`} {
		if code, _ := searchDo(t, srv, http.MethodPut, "/api/v1/search/settings", bad); code != http.StatusBadRequest {
			t.Errorf("请求体 %q 应是 400, got %d", bad, code)
		}
	}
}

// 环境变量强制关闭全文索引时，「打开索引 + 改页面开关」的请求被 409 拒绝，页面开关不能被改了一半。
func TestSearchRESTPageIndexSwitchIsNotHalfApplied(t *testing.T) {
	t.Setenv("RELAYMESH_SEARCH_INDEX", "off")
	srv, st := searchTestServer(t)
	code, body := searchDo(t, srv, http.MethodPut, "/api/v1/search/settings", `{"index_enabled": true, "page_index_enabled": false}`)
	if code != http.StatusConflict || body["reason"] != "env_off" {
		t.Fatalf("应是 409 env_off: %d %v", code, body)
	}
	if !st.PageSearchViaIndex(context.Background()) {
		t.Fatal("被拒绝的请求不能把页面开关改掉")
	}
	// 只改页面开关不受环境变量影响（它不碰全文索引）
	if code, body := searchDo(t, srv, http.MethodPut, "/api/v1/search/settings", `{"page_index_enabled": false}`); code != http.StatusOK {
		t.Fatalf("只改页面开关应成功: %d %v", code, body)
	}
	if st.PageSearchViaIndex(context.Background()) {
		t.Fatal("页面开关应已关")
	}
}
