package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 网页诊断上报（#290）的 REST 接口：只有网页登录会话能用（MCP 令牌 403）、形状校验、体积上限、只留最近若干条。

const pageDiagPath = "/api/v1/diag/page-reports"

func (e *cfEnv) pageDiagCount(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := e.srv.store.DB().Model(&model.PageDiagReport{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func pageDiagReport(kind string, flags []string, payload any) map[string]any {
	return map[string]any{"kind": kind, "flags": flags, "payload": payload}
}

// withUA 在登录头之外再带一个 User-Agent（拷贝一份，不污染 e.auth）。
func (e *cfEnv) withUA(ua string) []string {
	h := append([]string(nil), e.auth...)
	return append(h, "User-Agent", ua)
}

func TestPageDiagAPI_OnlyForWebUsers(t *testing.T) {
	e := newCfEnv(t)
	good := pageDiagReport("crash-suspect", []string{"tail"}, map[string]any{"n": 1})

	calls := []struct {
		method string
		body   any
	}{
		{"POST", good},
		{"GET", nil},
	}
	for _, c := range calls {
		if res := wiredCall(e.srv, c.method, pageDiagPath, c.body); res.Code != http.StatusUnauthorized {
			t.Errorf("匿名 %s 应 401，实际 %d %s", c.method, res.Code, res.Raw)
		}
		for name, tok := range map[string]string{"环境变量 MCP 令牌": wiredMCPToken, "凭据库令牌": e.cred} {
			res := wiredCall(e.srv, c.method, pageDiagPath, c.body, "Authorization", "Bearer "+tok)
			if res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
				t.Errorf("%s %s 应 403 mcp_token_forbidden，实际 %d %s", name, c.method, res.Code, res.Raw)
			}
		}
	}
	if n := e.pageDiagCount(t); n != 0 {
		t.Fatalf("被拒绝的请求不该写入任何上报，实际 %d 条", n)
	}
}

func TestPageDiagAPI_ReportListAndRetention(t *testing.T) {
	e := newCfEnv(t)

	// 空库：列表是空数组（不是 null），并告知保留条数
	res := e.call("GET", pageDiagPath, nil)
	if res.Code != http.StatusOK || res.Body["keep"] != float64(store.PageDiagKeep) {
		t.Fatalf("空列表: %d %s", res.Code, res.Raw)
	}
	if items, ok := res.Body["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("空库应返回空数组: %s", res.Raw)
	}

	payload := map[string]any{"trace": []any{"fill:begin", "fill:held"}, "heap_mb": 312.5, "dom_nodes": 48210}
	posted := wiredCall(e.srv, "POST", pageDiagPath, pageDiagReport("crash-suspect", []string{"tail", "ime"}, payload), e.withUA("Mozilla/5.0 Edg/156")...)
	if posted.Code != http.StatusOK || posted.str("status") != "ok" || posted.Body["id"] == nil {
		t.Fatalf("上报应成功: %d %s", posted.Code, posted.Raw)
	}
	if res := e.call("POST", pageDiagPath, pageDiagReport("manual", []string{}, map[string]any{"note": "手动"})); res.Code != http.StatusOK {
		t.Fatalf("手动上报（无开关）应成功: %d %s", res.Code, res.Raw)
	}

	list := e.call("GET", pageDiagPath, nil)
	items, _ := list.Body["items"].([]any)
	if list.Code != http.StatusOK || len(items) != 2 {
		t.Fatalf("应有 2 条: %d %s", list.Code, list.Raw)
	}
	newest, _ := items[0].(map[string]any)
	oldest, _ := items[1].(map[string]any)
	if newest["kind"] != "manual" || oldest["kind"] != "crash-suspect" {
		t.Fatalf("应最新在前: %s", list.Raw)
	}
	if fl, _ := newest["flags"].([]any); fl == nil || len(fl) != 0 {
		t.Fatalf("无开关时 flags 应是空数组: %s", list.Raw)
	}
	if fl, _ := oldest["flags"].([]any); len(fl) != 2 || fl[0] != "tail" || fl[1] != "ime" {
		t.Fatalf("开关应按提交顺序原样返回: %s", list.Raw)
	}
	if ua, _ := oldest["user_agent"].(string); ua != "Mozilla/5.0 Edg/156" {
		t.Fatalf("应记下 User-Agent: %q", ua)
	}
	got, _ := oldest["payload"].(map[string]any)
	if got["heap_mb"] != 312.5 || got["dom_nodes"] != float64(48210) {
		t.Fatalf("payload 应原样返回: %s", list.Raw)
	}
	if tr, _ := got["trace"].([]any); len(tr) != 2 || tr[1] != "fill:held" {
		t.Fatalf("payload.trace 应原样返回: %s", list.Raw)
	}

	if one := e.call("GET", pageDiagPath+"?limit=1", nil); len(one.Body["items"].([]any)) != 1 {
		t.Fatalf("limit=1 应只返回 1 条: %s", one.Raw)
	}

	// 保留：再灌入超过上限的条数，库里与列表都只剩最近 PageDiagKeep 条，最新的在最前
	for i := 0; i < store.PageDiagKeep+3; i++ {
		if res := e.call("POST", pageDiagPath, pageDiagReport("crash-suspect", []string{"tail"}, map[string]any{"seq": i})); res.Code != http.StatusOK {
			t.Fatalf("第 %d 次上报失败: %d %s", i, res.Code, res.Raw)
		}
	}
	if n := e.pageDiagCount(t); n != int64(store.PageDiagKeep) {
		t.Fatalf("库里应只留最近 %d 条，实际 %d", store.PageDiagKeep, n)
	}
	list = e.call("GET", pageDiagPath+"?limit=999", nil)
	items, _ = list.Body["items"].([]any)
	if len(items) != store.PageDiagKeep {
		t.Fatalf("limit 超过上限时按保留条数返回: %d", len(items))
	}
	head, _ := items[0].(map[string]any)
	if p, _ := head["payload"].(map[string]any); p["seq"] != float64(store.PageDiagKeep+2) {
		t.Fatalf("最新一条应是最后上报的: %s", list.Raw)
	}
}

// 卡顿录制（#296，kind = record）：和另两种一样原样存取，且整段 payload（帧节奏 / 长帧 / 事件）原样返回；
// 体积上限与形状校验与其它种类相同（record 不是「免检」的口子）。
func TestPageDiagAPI_RecordKind(t *testing.T) {
	e := newCfEnv(t)
	payload := map[string]any{
		"v":      1,
		"ms":     31000,
		"why":    "stop",
		"frames": map[string]any{"n": 1800, "max": 812.5, "o50": 41, "worst": []any{map[string]any{"t": 5200, "g": 812.5}}},
		"loaf":   map[string]any{"n": 3, "sum": 2100, "max": 900, "top": []any{map[string]any{"t": 5000, "d": 900, "rs": 700, "sc": []any{}}}},
		"events": []any{map[string]any{"t": 4800, "k": "focus", "cls": "ime-other", "card": true}},
	}
	posted := wiredCall(e.srv, "POST", pageDiagPath, pageDiagReport("record", []string{"tail", "ime"}, payload), e.withUA("Mozilla/5.0 Chrome/135")...)
	if posted.Code != http.StatusOK || posted.str("status") != "ok" {
		t.Fatalf("record 上报应成功: %d %s", posted.Code, posted.Raw)
	}
	list := e.call("GET", pageDiagPath, nil)
	items, _ := list.Body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("应有 1 条: %s", list.Raw)
	}
	it, _ := items[0].(map[string]any)
	if it["kind"] != "record" {
		t.Fatalf("kind 应原样返回: %s", list.Raw)
	}
	got, _ := it["payload"].(map[string]any)
	frames, _ := got["frames"].(map[string]any)
	if got["why"] != "stop" || frames["max"] != 812.5 || frames["o50"] != float64(41) {
		t.Fatalf("payload 应原样返回: %s", list.Raw)
	}
	if ev, _ := got["events"].([]any); len(ev) != 1 {
		t.Fatalf("payload.events 应原样返回: %s", list.Raw)
	}

	// 与其它种类同一套校验：超限、非对象、开关不合规都拒绝
	big := map[string]any{"blob": strings.Repeat("a", 130<<10)}
	for name, body := range map[string]any{
		"record payload 超过上限":  pageDiagReport("record", []string{"tail"}, big),
		"record payload 是数组":   pageDiagReport("record", []string{"tail"}, []int{1}),
		"record 开关含大写":         pageDiagReport("record", []string{"Tail"}, payload),
		"kind 只差一个字母（records）": pageDiagReport("records", []string{"tail"}, payload),
	} {
		if res := e.call("POST", pageDiagPath, body); res.Code != http.StatusBadRequest {
			t.Errorf("%s: 应 400，实际 %d %.200s", name, res.Code, res.Raw)
		}
	}
	if n := e.pageDiagCount(t); n != 1 {
		t.Fatalf("被拒绝的上报不该落库，应仍是 1 条，实际 %d", n)
	}
}

func TestPageDiagAPI_RejectsBadReports(t *testing.T) {
	e := newCfEnv(t)
	obj := map[string]any{"ok": true}
	bigObj := map[string]any{"blob": strings.Repeat("a", 130<<10)} // 超过 payload 上限（128 KB）但没超过请求体上限（160 KB）

	cases := []struct {
		name string
		body any
		want int
	}{
		{"kind 不在白名单", pageDiagReport("bogus", []string{"tail"}, obj), http.StatusBadRequest},
		{"kind 为空", pageDiagReport("", []string{"tail"}, obj), http.StatusBadRequest},
		{"开关超过 8 个", pageDiagReport("manual", strings.Split("a,b,c,d,e,f,g,h,i", ","), obj), http.StatusBadRequest},
		{"开关含大写", pageDiagReport("manual", []string{"Tail"}, obj), http.StatusBadRequest},
		{"开关含空格", pageDiagReport("manual", []string{"a b"}, obj), http.StatusBadRequest},
		{"开关超过 16 个字符", pageDiagReport("manual", []string{strings.Repeat("x", 17)}, obj), http.StatusBadRequest},
		{"payload 缺失", pageDiagReport("manual", []string{"tail"}, nil), http.StatusBadRequest},
		{"payload 是数组", pageDiagReport("manual", []string{"tail"}, []int{1, 2}), http.StatusBadRequest},
		{"payload 是字符串", pageDiagReport("manual", []string{"tail"}, "text"), http.StatusBadRequest},
		{"payload 超过上限", pageDiagReport("manual", []string{"tail"}, bigObj), http.StatusBadRequest},
		{"请求体不是对象", "just a string", http.StatusBadRequest},
		{"请求体超过上限", pageDiagReport("manual", []string{"tail"}, map[string]any{"blob": strings.Repeat("a", 170<<10)}), http.StatusRequestEntityTooLarge},
	}
	for _, c := range cases {
		if res := e.call("POST", pageDiagPath, c.body); res.Code != c.want {
			t.Errorf("%s: 应 %d，实际 %d %.200s", c.name, c.want, res.Code, res.Raw)
		}
	}
	for _, q := range []string{"?limit=abc", "?limit=0", "?limit=-3"} {
		if res := e.call("GET", pageDiagPath+q, nil); res.Code != http.StatusBadRequest {
			t.Errorf("GET %s 应 400，实际 %d %s", q, res.Code, res.Raw)
		}
	}
	if n := e.pageDiagCount(t); n != 0 {
		t.Fatalf("被拒绝的上报不该落库，实际 %d 条", n)
	}
}
