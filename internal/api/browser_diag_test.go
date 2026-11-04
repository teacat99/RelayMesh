package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 浏览器自报的崩溃（#290，Reporting API）：匿名只写入口的收、拒、整理、限流、开关，诊断面板用的配置接口，以及首页响应头。

const (
	browserDiagURL    = "/api/v1/diag/browser-reports"
	browserDiagConfig = "/api/v1/diag/config"
)

// rawPost 直接向引擎投递一个原样请求体（匿名、可指定内容类型与来源地址），返回状态码与响应体。
func rawPost(t *testing.T, srv *Server, path, contentType, remoteAddr string, body []byte, headers ...string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	srv.Engine().ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func crashReport(body map[string]any) map[string]any {
	return map[string]any{
		"type":       "crash",
		"age":        1200,
		"url":        "https://hub.example/app/session?wf=idcm-core&token=SECRET#frag",
		"user_agent": "Mozilla/5.0 Edg/150 Test",
		"body":       body,
	}
}

func postReports(t *testing.T, srv *Server, remote string, reports ...map[string]any) (int, string) {
	t.Helper()
	raw, err := json.Marshal(reports)
	if err != nil {
		t.Fatal(err)
	}
	return rawPost(t, srv, browserDiagURL, "application/reports+json", remote, raw)
}

func (e *cfEnv) browserCrashRows(t *testing.T) []model.PageDiagReport {
	t.Helper()
	rows, err := e.srv.store.ListPageDiagReports(context.Background(), store.PageDiagKindBrowserCrash, 0)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func payloadOf(t *testing.T, r model.PageDiagReport) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Payload), &m); err != nil {
		t.Fatalf("payload 不是合法 JSON: %v %s", err, r.Payload)
	}
	return m
}

// 匿名就能投递；只收 crash，其余类型丢弃；字段经白名单整理，网址只留主机 + 路径 + wf，body 里没见过的字段只留名字。
func TestBrowserDiag_AcceptsAnonymousCrashAndSanitizes(t *testing.T) {
	e := newCfEnv(t)

	code, body := postReports(t, e.srv, "",
		crashReport(map[string]any{
			"reason":           "oom",
			"is_top_level":     true,
			"visibility_state": "visible",
			"stack":            "at renderRows (app.js:10:5)\nat tick (app.js:99:1)",
			"crash_report_api": map[string]any{"path": "/s/idcm-core", "heap": "812", "nodes": 48210, "ok": true, "nested": map[string]any{"a": 1}},
			"future_field":     "do-not-store-this-value",
		}),
		map[string]any{"type": "deprecation", "url": "https://hub.example/", "body": map[string]any{"id": "x"}},
		map[string]any{"type": "intervention", "url": "https://hub.example/", "body": map[string]any{"id": "y"}},
	)
	if code != http.StatusNoContent || body != "" {
		t.Fatalf("匿名投递应 204 且无正文: %d %q", code, body)
	}
	rows := e.browserCrashRows(t)
	if len(rows) != 1 {
		t.Fatalf("三条报告里只有 crash 入库，应有 1 行，实际 %d", len(rows))
	}
	r := rows[0]
	if r.Kind != store.PageDiagKindBrowserCrash || r.UserAgent != "Mozilla/5.0 Edg/150 Test" || r.Flags != "" {
		t.Fatalf("kind / user_agent / flags 不对: %+v", r)
	}
	p := payloadOf(t, r)
	if p["v"] != float64(1) || p["source"] != "reporting-api" || p["reason"] != "oom" || p["is_top_level"] != true || p["visibility_state"] != "visible" {
		t.Fatalf("白名单字段不对: %s", r.Payload)
	}
	if p["url"] != "https://hub.example/app/session?wf=idcm-core" {
		t.Fatalf("网址只应留主机 + 路径 + wf（不含 token 与片段）: %v", p["url"])
	}
	if p["age_ms"] != float64(1200) {
		t.Fatalf("age 应记为 age_ms: %v", p["age_ms"])
	}
	if p["stack"] != "at renderRows (app.js:10:5)\nat tick (app.js:99:1)" {
		t.Fatalf("调用栈应原样保留（含换行）: %q", p["stack"])
	}
	api, _ := p["crash_report_api"].(map[string]any)
	if api["path"] != "/s/idcm-core" || api["heap"] != "812" || api["nodes"] != "48210" || api["ok"] != "true" || api["nested"] != nil {
		t.Fatalf("crash_report_api 应收下字符串 / 数字 / 布尔、丢掉嵌套对象: %v", api)
	}
	if extra, _ := p["extra_keys"].([]any); len(extra) != 1 || extra[0] != "future_field" {
		t.Fatalf("没见过的 body 字段只记名字: %v", p["extra_keys"])
	}
	for _, leak := range []string{"SECRET", "do-not-store-this-value", "frag"} {
		if strings.Contains(r.Payload, leak) {
			t.Fatalf("不该存入 %q: %s", leak, r.Payload)
		}
	}

	// 登录后能经现有列表接口按 kind 读到，payload 原样给出
	list := e.call("GET", pageDiagPath+"?kind=browser-crash", nil)
	items, _ := list.Body["items"].([]any)
	if list.Code != http.StatusOK || len(items) != 1 {
		t.Fatalf("按 kind=browser-crash 应列出 1 条: %d %s", list.Code, list.Raw)
	}
	if list.Body["browser_keep"] != float64(store.BrowserCrashKeep) || list.Body["keep"] != float64(store.PageDiagKeep) {
		t.Fatalf("应带上两类的保留条数: %s", list.Raw)
	}
}

// 各字段的收敛：reason 只认固定几种、调用栈与网址截短、异常取值丢弃、没给 reason 记为 unspecified、单次最多处理 5 条。
func TestBrowserDiag_FieldNormalization(t *testing.T) {
	e := newCfEnv(t)

	big := strings.Repeat("a", 6000) // 请求体上限 8 KB：用单字节字符才放得进去，多字节字符的截断单独在 TestTruncRunes 里验
	apiMany := map[string]any{}
	for i := 0; i < 30; i++ {
		apiMany[fmt.Sprintf("k%02d", i)] = "v"
	}
	cases := []struct {
		name  string
		rep   map[string]any
		check func(t *testing.T, p map[string]any, ua string)
	}{
		{"reason 缺失", crashReport(map[string]any{}), func(t *testing.T, p map[string]any, _ string) {
			if p["reason"] != "unspecified" {
				t.Errorf("没给 reason 应记 unspecified: %v", p["reason"])
			}
		}},
		{"reason 是别的字符串", crashReport(map[string]any{"reason": "Weird Reason!!/<script>"}), func(t *testing.T, p map[string]any, _ string) {
			if p["reason"] != "other:weirdreasonscript" {
				t.Errorf("未知 reason 应收敛成 other:<短标记>: %v", p["reason"])
			}
		}},
		{"reason 类型不对", crashReport(map[string]any{"reason": 42, "stack": "s"}), func(t *testing.T, p map[string]any, _ string) {
			if p["reason"] != "unspecified" || p["stack"] != "s" {
				t.Errorf("reason 类型不对时不丢整条、其余字段照收: %v", p)
			}
		}},
		{"调用栈与 crash_report_api 的上限", crashReport(map[string]any{"stack": big, "crash_report_api": apiMany, "visibility_state": "weird", "is_top_level": false}), func(t *testing.T, p map[string]any, _ string) {
			if got := []rune(p["stack"].(string)); len(got) != browserDiagMaxStack {
				t.Errorf("调用栈应截到 %d 个字符，实际 %d", browserDiagMaxStack, len(got))
			}
			if api, _ := p["crash_report_api"].(map[string]any); len(api) != browserDiagMaxAPIPairs {
				t.Errorf("crash_report_api 应最多留 %d 对，实际 %d", browserDiagMaxAPIPairs, len(api))
			}
			if _, has := p["visibility_state"]; has {
				t.Errorf("不认识的 visibility_state 应丢掉: %v", p["visibility_state"])
			}
			if p["is_top_level"] != false {
				t.Errorf("is_top_level=false 应如实记下: %v", p["is_top_level"])
			}
		}},
		{"网址不是 http(s)", func() map[string]any {
			r := crashReport(map[string]any{"reason": "oom"})
			r["url"] = "javascript:alert(1)"
			return r
		}(), func(t *testing.T, p map[string]any, _ string) {
			if p["url"] != "" {
				t.Errorf("非 http(s) 网址应记为空: %v", p["url"])
			}
		}},
		{"没有 user_agent 时用请求头里的", func() map[string]any {
			r := crashReport(map[string]any{})
			delete(r, "user_agent")
			return r
		}(), func(t *testing.T, _ map[string]any, ua string) {
			if ua != "FromHeader/1.0" {
				t.Errorf("应回退到请求头 User-Agent: %q", ua)
			}
		}},
	}
	for _, c := range cases {
		raw, _ := json.Marshal([]map[string]any{c.rep})
		if code, body := rawPost(t, e.srv, browserDiagURL, "application/reports+json; charset=utf-8", fmt.Sprintf("198.51.100.%d:1000", 10+len(c.name)%200), raw, "User-Agent", "FromHeader/1.0"); code != http.StatusNoContent {
			t.Fatalf("%s: 应 204，实际 %d %s", c.name, code, body)
		}
		rows := e.browserCrashRows(t)
		if len(rows) == 0 {
			t.Fatalf("%s: 没入库", c.name)
		}
		c.check(t, payloadOf(t, rows[0]), rows[0].UserAgent)
	}

	// 一次最多处理 5 条
	many := make([]map[string]any, 0, 9)
	for i := 0; i < 9; i++ {
		many = append(many, crashReport(map[string]any{"reason": "unresponsive", "stack": fmt.Sprint(i)}))
	}
	before := len(e.browserCrashRows(t))
	raw, _ := json.Marshal(many)
	if code, _ := rawPost(t, e.srv, browserDiagURL, "application/reports+json", "203.0.113.50:1", raw); code != http.StatusNoContent {
		t.Fatalf("一批 9 条应 204: %d", code)
	}
	if got := len(e.browserCrashRows(t)) - before; got != browserDiagMaxPerRequest {
		t.Fatalf("一次最多处理 %d 条，实际入库 %d 条", browserDiagMaxPerRequest, got)
	}
}

// 收不下的请求：内容类型不对 415、体太大 413、解析不了 400；没有可收的内容（非 crash、空数组）一律 204 且不入库。
func TestBrowserDiag_RejectsAndIgnores(t *testing.T) {
	e := newCfEnv(t)
	good, _ := json.Marshal([]map[string]any{crashReport(map[string]any{"reason": "oom"})})

	if code, _ := rawPost(t, e.srv, browserDiagURL, "text/plain", "198.51.100.1:1", good); code != http.StatusUnsupportedMediaType {
		t.Errorf("内容类型不对应 415，实际 %d", code)
	}
	if code, _ := rawPost(t, e.srv, browserDiagURL, "", "198.51.100.2:1", good); code != http.StatusUnsupportedMediaType {
		t.Errorf("没有内容类型应 415，实际 %d", code)
	}
	tooBig, _ := json.Marshal([]map[string]any{crashReport(map[string]any{"stack": strings.Repeat("a", browserDiagMaxBody)})})
	if code, _ := rawPost(t, e.srv, browserDiagURL, "application/reports+json", "198.51.100.3:1", tooBig); code != http.StatusRequestEntityTooLarge {
		t.Errorf("超过 %d 字节应 413，实际 %d", browserDiagMaxBody, code)
	}
	for name, raw := range map[string]string{"不是 JSON": "not json", "空体": "", "数字": "42", "对象里 age 不是数字": `[{"type":"crash","age":"abc"}]`} {
		if code, _ := rawPost(t, e.srv, browserDiagURL, "application/reports+json", "198.51.100.4:1", []byte(raw)); code != http.StatusBadRequest {
			t.Errorf("%s: 应 400，实际 %d", name, code)
		}
	}
	if n := len(e.browserCrashRows(t)); n != 0 {
		t.Fatalf("被拒绝的请求不该入库，实际 %d 行", n)
	}

	// 非 crash 与空数组：204，不入库
	other, _ := json.Marshal([]map[string]any{{"type": "deprecation", "url": "https://hub.example/", "body": map[string]any{"id": "a"}}, {"type": "csp-violation", "body": map[string]any{}}})
	for name, raw := range map[string][]byte{"只有非 crash": other, "空数组": []byte("[]")} {
		if code, _ := rawPost(t, e.srv, browserDiagURL, "application/reports+json", "198.51.100.5:1", raw); code != http.StatusNoContent {
			t.Errorf("%s: 应 204，实际 %d", name, code)
		}
	}
	// 单个报告对象（不是数组）容错接受
	one, _ := json.Marshal(crashReport(map[string]any{"reason": "oom"}))
	if code, _ := rawPost(t, e.srv, browserDiagURL, "application/json", "198.51.100.6:1", one); code != http.StatusNoContent {
		t.Errorf("单个报告对象应 204，实际 %d", code)
	}
	if n := len(e.browserCrashRows(t)); n != 1 {
		t.Fatalf("只有最后那个单个 crash 对象应入库，实际 %d 行", n)
	}
	// 这个入口只收 POST
	if res := wiredCall(e.srv, "GET", browserDiagURL, nil); res.Code == http.StatusOK || res.Code == http.StatusNoContent {
		t.Errorf("GET 不该成功: %d", res.Code)
	}
}

// 限流：同一个来源地址每分钟最多 browserDiagPerIPPerMin 条、全站每分钟最多 browserDiagGlobalPerMin 条；超出的静默丢弃（仍 204），窗口过去后恢复。
func TestBrowserDiag_RateLimits(t *testing.T) {
	e := newCfEnv(t)
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	lim := e.srv.handler.browserDiag.get()
	lim.now = func() time.Time { return now }

	rep := crashReport(map[string]any{"reason": "oom"})
	for i := 0; i < browserDiagPerIPPerMin+5; i++ {
		if code, _ := postReports(t, e.srv, "198.51.100.77:5555", rep); code != http.StatusNoContent {
			t.Fatalf("超限的请求也应 204: 第 %d 次 %d", i, code)
		}
	}
	if n := len(e.browserCrashRows(t)); n != browserDiagPerIPPerMin {
		t.Fatalf("同一来源地址每分钟只收 %d 条，实际 %d", browserDiagPerIPPerMin, n)
	}

	// 别的来源地址不受影响，直到全站窗口满
	for ip := 1; ip <= 5; ip++ {
		for i := 0; i < browserDiagPerIPPerMin; i++ {
			_, _ = postReports(t, e.srv, fmt.Sprintf("203.0.113.%d:1", ip), rep)
		}
	}
	if n := len(e.browserCrashRows(t)); n != browserDiagGlobalPerMin {
		t.Fatalf("全站每分钟只收 %d 条，实际 %d", browserDiagGlobalPerMin, n)
	}

	// 窗口过去：恢复
	now = now.Add(61 * time.Second)
	if code, _ := postReports(t, e.srv, "198.51.100.77:5555", rep); code != http.StatusNoContent {
		t.Fatalf("窗口过去后应 204: %d", code)
	}
	if n := len(e.browserCrashRows(t)); n != browserDiagGlobalPerMin+1 {
		t.Fatalf("窗口过去后应能再收，实际 %d 条", n)
	}
}

// 截短按字符数、不切坏多字节字符，并去掉控制字符（调用栈允许保留换行与制表符）。
func TestTruncRunes(t *testing.T) {
	if got := truncRunes("甲乙丙丁", 2, false); got != "甲乙" {
		t.Errorf("应按字符截短: %q", got)
	}
	if got := truncRunes("a\x00b\x07c\x7fd", 10, false); got != "abcd" {
		t.Errorf("应去掉控制字符: %q", got)
	}
	if got := truncRunes("a\nb\tc\r\x00d", 10, true); got != "a\nb\tcd" {
		t.Errorf("调用栈应保留换行与制表符、去掉其余控制字符: %q", got)
	}
	if got := truncRunes("a\nb", 10, false); got != "ab" {
		t.Errorf("非调用栈不留换行: %q", got)
	}
	if got := truncRunes("ok\xff\xfeend", 10, false); got != "okend" {
		t.Errorf("应丢掉非法 UTF-8 字节: %q", got)
	}
	if got := sanitizeReportURL("https://h.example/a%20b/c?wf=" + strings.Repeat("x", 200) + "&q=1#f"); !strings.HasPrefix(got, "https://h.example/a%20b/c?wf=") || strings.Contains(got, "q=1") || strings.Contains(got, "#") || len([]rune(got)) > browserDiagMaxURL {
		t.Errorf("网址应只留主机 + 路径 + 截短的 wf: %q", got)
	}
	for _, bad := range []string{"", "not a url", "ftp://h.example/", "file:///etc/passwd", "//h.example/x", "javascript:alert(1)"} {
		if got := sanitizeReportURL(bad); got != "" {
			t.Errorf("%q 应收敛成空: %q", bad, got)
		}
	}
}

// 限流器本身：被拒绝的请求不占名额；来源地址表过大时清掉已过期的窗口。
func TestWindowLimiter_RejectedDoesNotConsumeAndPrunes(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	l := newWindowLimiter(time.Minute, 3, 2)
	l.now = func() time.Time { return now }
	if !l.allow("a") || !l.allow("a") || l.allow("a") {
		t.Fatal("同一个地址应只放行 2 次")
	}
	if !l.allow("b") || l.allow("c") {
		t.Fatal("全站窗口 3 次：b 放行后 c 应被挡（被拒绝的 a 没占名额）")
	}
	now = now.Add(2 * time.Minute)
	for i := 0; i < 600; i++ {
		l.keys[fmt.Sprintf("old-%d", i)] = &windowCount{start: now.Add(-time.Hour), n: 1}
	}
	if !l.allow("fresh") {
		t.Fatal("窗口过去后应放行")
	}
	if len(l.keys) > 10 {
		t.Fatalf("地址表过大时应清掉已过期的窗口，剩 %d 项", len(l.keys))
	}
}

// 开关：关掉之后入口不再入库（仍 204），首页响应头也不再带；再打开恢复。配置接口只给网页登录用，MCP 令牌 403。
func TestBrowserDiag_ConfigAndSwitch(t *testing.T) {
	e := newCfEnv(t)

	// 访问控制：匿名 401、MCP 令牌 403（读写都一样）
	for _, c := range []struct {
		method string
		body   any
	}{{"GET", nil}, {"PUT", map[string]any{"browser_reports_enabled": false}}} {
		if res := wiredCall(e.srv, c.method, browserDiagConfig, c.body); res.Code != http.StatusUnauthorized {
			t.Errorf("匿名 %s 应 401，实际 %d %s", c.method, res.Code, res.Raw)
		}
		for name, tok := range map[string]string{"环境变量 MCP 令牌": wiredMCPToken, "凭据库令牌": e.cred} {
			res := wiredCall(e.srv, c.method, browserDiagConfig, c.body, "Authorization", "Bearer "+tok)
			if res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
				t.Errorf("%s %s 应 403 mcp_token_forbidden，实际 %d %s", name, c.method, res.Code, res.Raw)
			}
		}
	}

	get := e.call("GET", browserDiagConfig, nil)
	br, _ := get.Body["browser_reports"].(map[string]any)
	pg, _ := get.Body["page_reports"].(map[string]any)
	if get.Code != http.StatusOK || br["enabled"] != true || br["count"] != float64(0) || br["keep"] != float64(store.BrowserCrashKeep) ||
		br["endpoint"] != browserDiagPath || br["last_at"] != nil || pg["count"] != float64(0) || pg["keep"] != float64(store.PageDiagKeep) {
		t.Fatalf("默认应开、条数为 0: %d %s", get.Code, get.Raw)
	}

	if code, _ := postReports(t, e.srv, "198.51.100.9:1", crashReport(map[string]any{"reason": "oom"})); code != http.StatusNoContent {
		t.Fatalf("应 204: %d", code)
	}
	br, _ = e.call("GET", browserDiagConfig, nil).Body["browser_reports"].(map[string]any)
	if br["count"] != float64(1) || br["last_at"] == nil {
		t.Fatalf("收到之后条数与最近时间应更新: %v", br)
	}

	put := e.call("PUT", browserDiagConfig, map[string]any{"browser_reports_enabled": false})
	if br, _ := put.Body["browser_reports"].(map[string]any); put.Code != http.StatusOK || br["enabled"] != false {
		t.Fatalf("关掉应回新状态: %d %s", put.Code, put.Raw)
	}
	if code, _ := postReports(t, e.srv, "198.51.100.10:1", crashReport(map[string]any{"reason": "oom"})); code != http.StatusNoContent {
		t.Fatalf("关着时也应 204（不让浏览器重试）: %d", code)
	}
	if n := len(e.browserCrashRows(t)); n != 1 {
		t.Fatalf("关着时不该入库，仍应是 1 行，实际 %d", n)
	}
	if put := e.call("PUT", browserDiagConfig, map[string]any{"browser_reports_enabled": true}); put.Code != http.StatusOK {
		t.Fatalf("重新打开: %d %s", put.Code, put.Raw)
	}
	_, _ = postReports(t, e.srv, "198.51.100.11:1", crashReport(map[string]any{"reason": "oom"}))
	if n := len(e.browserCrashRows(t)); n != 2 {
		t.Fatalf("重新打开后应再入库，实际 %d 行", n)
	}

	// 请求体校验：缺字段 / 类型不对 / 多余字段都 400，且不改变开关
	for name, body := range map[string]any{
		"空对象":   map[string]any{},
		"不是布尔":  map[string]any{"browser_reports_enabled": "yes"},
		"布尔字符串": map[string]any{"browser_reports_enabled": "false"},
		"数字":    map[string]any{"browser_reports_enabled": 0},
		"null":  map[string]any{"browser_reports_enabled": nil},
		"多余字段":  map[string]any{"browser_reports_enabled": false, "other": 1},
		"字段名写错": map[string]any{"enabled": false},
		"嵌套":    map[string]any{"browser_reports": map[string]any{"enabled": false}},
		"不是对象":  "text",
		"数组":    []any{true},
		"过长字符串": map[string]any{"browser_reports_enabled": strings.Repeat("x", 2000)},
	} {
		if res := e.call("PUT", browserDiagConfig, body); res.Code != http.StatusBadRequest {
			t.Errorf("%s: 应 400，实际 %d %s", name, res.Code, res.Raw)
		}
	}
	if on, _ := e.srv.store.DiagBrowserReportsEnabled(context.Background()); !on {
		t.Fatal("被拒绝的请求不该改变开关")
	}
}

// 首页响应头：只有首页类响应（根路径、SPA 路由、304）带 Reporting-Endpoints 与 Document-Policy；静态资源与接口不带；开关关着时都不带。
func TestBrowserDiag_DocumentHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	fsys := fstest.MapFS{
		"index.html":               {Data: []byte("<!doctype html><title>RelayMesh</title>")},
		"assets/index-Cqxweu7V.js": {Data: []byte("console.log('app')")},
	}
	srv := NewServer(config.LoadWithMode("stdio"), st, fsys)
	get := func(path string, hdr ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		w := httptest.NewRecorder()
		srv.Engine().ServeHTTP(w, req)
		return w
	}
	wantRE := `crash-reporting="` + browserDiagPath + `", default="` + browserDiagPath + `"`
	hasBoth := func(w *httptest.ResponseRecorder) bool {
		return w.Header().Get("Reporting-Endpoints") == wantRE && w.Header().Get("Document-Policy") == "include-js-call-stacks-in-crash-reports"
	}
	hasNone := func(w *httptest.ResponseRecorder) bool {
		return w.Header().Get("Reporting-Endpoints") == "" && w.Header().Get("Document-Policy") == ""
	}

	root := get("/")
	if root.Code != http.StatusOK || !hasBoth(root) {
		t.Fatalf("根路径应带两个响应头: %d %v", root.Code, root.Header())
	}
	if spa := get("/dashboard/anything"); spa.Code != http.StatusOK || !hasBoth(spa) {
		t.Fatalf("SPA 路由应带两个响应头: %d %v", spa.Code, spa.Header())
	}
	etag := root.Header().Get("ETag")
	if hit := get("/", "If-None-Match", etag); hit.Code != http.StatusNotModified || !hasBoth(hit) {
		t.Fatalf("304 也要带（浏览器按最新响应头登记投递地址）: %d %v", hit.Code, hit.Header())
	}
	if asset := get("/assets/index-Cqxweu7V.js"); asset.Code != http.StatusOK || !hasNone(asset) {
		t.Fatalf("静态资源不该带: %d %v", asset.Code, asset.Header())
	}
	if api := get("/api/v1/auth/status"); !hasNone(api) {
		t.Fatalf("接口响应不该带: %d %v", api.Code, api.Header())
	}

	if err := st.SetDiagBrowserReportsEnabled(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if off := get("/"); off.Code != http.StatusOK || !hasNone(off) {
		t.Fatalf("开关关着时首页不该带: %d %v", off.Code, off.Header())
	}
	if off := get("/dashboard/anything"); !hasNone(off) {
		t.Fatalf("开关关着时 SPA 路由不该带: %v", off.Header())
	}
	if err := st.SetDiagBrowserReportsEnabled(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if on := get("/"); !hasBoth(on) {
		t.Fatalf("重新打开后应恢复: %v", on.Header())
	}
}

// 页面自己交来的上报与浏览器自报的崩溃分开计数：灌满浏览器自报的，不会挤掉用户手动上报的证据。
func TestBrowserDiag_DoesNotEvictPageReports(t *testing.T) {
	e := newCfEnv(t)
	if res := e.call("POST", pageDiagPath, pageDiagReport("manual", []string{"trace"}, map[string]any{"mine": true})); res.Code != http.StatusOK {
		t.Fatalf("手动上报: %d %s", res.Code, res.Raw)
	}
	for i := 0; i < store.BrowserCrashKeep+5; i++ {
		rec := &model.PageDiagReport{Kind: store.PageDiagKindBrowserCrash, Payload: fmt.Sprintf(`{"i":%d}`, i)}
		if err := e.srv.store.AddPageDiagReport(context.Background(), rec, 0); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(e.browserCrashRows(t)); n != store.BrowserCrashKeep {
		t.Fatalf("浏览器自报应只留最近 %d 条，实际 %d", store.BrowserCrashKeep, n)
	}
	list := e.call("GET", pageDiagPath+"?kind=manual", nil)
	if items, _ := list.Body["items"].([]any); len(items) != 1 {
		t.Fatalf("用户手动上报的那一条应还在: %s", list.Raw)
	}
	// 未知 kind 400；不写 kind 则两类混排、最新在前
	if res := e.call("GET", pageDiagPath+"?kind=bogus", nil); res.Code != http.StatusBadRequest {
		t.Fatalf("未知 kind 应 400: %d %s", res.Code, res.Raw)
	}
	all := e.call("GET", pageDiagPath+"?limit=1", nil)
	if items, _ := all.Body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["kind"] != store.PageDiagKindBrowserCrash {
		t.Fatalf("混排时最新的是浏览器自报的那条: %s", all.Raw)
	}
	// 登录用的上报入口不收 browser-crash（它只能经匿名入口、整理后入库）
	if res := e.call("POST", pageDiagPath, pageDiagReport("browser-crash", []string{}, map[string]any{"forged": true})); res.Code != http.StatusBadRequest {
		t.Fatalf("页面上报入口不该收 browser-crash: %d %s", res.Code, res.Raw)
	}
}
