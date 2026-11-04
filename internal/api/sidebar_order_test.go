package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/config"
)

// 侧栏手动顺序的 Web 接口（#318）：默认值、整表替换与版本、409 冲突带当前顺序、形状校验、广播与登录保护。
// 存储的并发语义由 store 的测试覆盖，这里只验证接口层。

func sidebarOrderOf(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	order, ok := out["order"].(map[string]any)
	if !ok {
		t.Fatalf("响应里没有 order：%+v", out)
	}
	return order
}

func sidebarKeysOf(t *testing.T, order map[string]any) []string {
	t.Helper()
	raw, ok := order["keys"].([]any)
	if !ok {
		t.Fatalf("order.keys 应是数组：%+v", order)
	}
	keys := make([]string, 0, len(raw))
	for _, k := range raw {
		keys = append(keys, k.(string))
	}
	return keys
}

func TestSidebarOrderAPI_DefaultsPutAndReadBack(t *testing.T) {
	srv, _ := newNtfyTestServer(t, nil)
	events := listenSSE(t, srv)

	code, out, raw := ntfyCall(t, srv, http.MethodGet, "/api/v1/ui/sidebar-order", nil)
	if code != http.StatusOK {
		t.Fatalf("GET 应返回 200：%d %s", code, raw)
	}
	order := sidebarOrderOf(t, out)
	if order["version"] != float64(0) || len(sidebarKeysOf(t, order)) != 0 || out["now"] == nil {
		t.Fatalf("从未写过应是版本 0、空键表：%s", raw)
	}
	if _, has := order["updated_at"]; has {
		t.Fatalf("从未写过时不应输出 updated_at：%s", raw)
	}
	if !strings.Contains(raw, `"keys":[]`) {
		t.Fatalf("空键表应序列化成 []（不是 null）：%s", raw)
	}

	keys := []string{"feedback:wf-1", "task:12", "feedback:sess-abc"}
	code, out, raw = ntfyCall(t, srv, http.MethodPut, "/api/v1/ui/sidebar-order", map[string]any{"base_version": 0, "keys": keys})
	if code != http.StatusOK {
		t.Fatalf("PUT 应成功：%d %s", code, raw)
	}
	order = sidebarOrderOf(t, out)
	if order["version"] != float64(1) || order["updated_at"] == nil {
		t.Fatalf("第一次写入应是版本 1 且带更新时间：%s", raw)
	}
	if !sawEvent(drainSSE(events), "sidebar_order_updated") {
		t.Fatal("写入后应广播 sidebar_order_updated")
	}

	_, out, raw = ntfyCall(t, srv, http.MethodGet, "/api/v1/ui/sidebar-order", nil)
	got := sidebarKeysOf(t, sidebarOrderOf(t, out))
	if fmt.Sprint(got) != fmt.Sprint(keys) {
		t.Fatalf("读回的顺序不对：%s", raw)
	}

	// 接着改：带上一次返回的版本。
	code, out, raw = ntfyCall(t, srv, http.MethodPut, "/api/v1/ui/sidebar-order", map[string]any{"base_version": 1, "keys": []string{"task:12"}})
	if code != http.StatusOK || sidebarOrderOf(t, out)["version"] != float64(2) {
		t.Fatalf("第二次写入应是版本 2：%d %s", code, raw)
	}
}

func TestSidebarOrderAPI_ConflictReturnsCurrentOrderAndDoesNotBroadcast(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	if _, err := st.ReplaceSidebarOrder(context.Background(), 0, []string{"feedback:a", "feedback:b"}); err != nil {
		t.Fatal(err)
	}
	events := listenSSE(t, srv)

	code, out, raw := ntfyCall(t, srv, http.MethodPut, "/api/v1/ui/sidebar-order", map[string]any{"base_version": 0, "keys": []string{"feedback:z"}})
	if code != http.StatusConflict {
		t.Fatalf("过期的 base_version 应返回 409：%d %s", code, raw)
	}
	order := sidebarOrderOf(t, out)
	if order["version"] != float64(1) || fmt.Sprint(sidebarKeysOf(t, order)) != fmt.Sprint([]string{"feedback:a", "feedback:b"}) {
		t.Fatalf("409 应带当前顺序供前端重放：%s", raw)
	}
	if sawEvent(drainSSE(events), "sidebar_order_updated") {
		t.Fatal("被拒绝的写入不应广播")
	}
	got, _ := st.GetSidebarOrder(context.Background())
	if got.Version != 1 || got.Keys[0] != "feedback:a" {
		t.Fatalf("被拒绝的写入不应改变库：%+v", got)
	}
}

func TestSidebarOrderAPI_Validation(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	events := listenSSE(t, srv)

	bad := []struct {
		name string
		body any
	}{
		{"没有 base_version", map[string]any{"keys": []string{"feedback:a"}}},
		{"负的 base_version", map[string]any{"base_version": -1, "keys": []string{"feedback:a"}}},
		{"没有 keys", map[string]any{"base_version": 0}},
		{"keys 是 null", map[string]any{"base_version": 0, "keys": nil}},
		{"非法前缀", map[string]any{"base_version": 0, "keys": []string{"group:g1"}}},
		{"重复的键", map[string]any{"base_version": 0, "keys": []string{"feedback:a", "feedback:a"}}},
		{"没有请求体", nil},
		{"base_version 不是数字", map[string]any{"base_version": "0", "keys": []string{"feedback:a"}}},
	}
	for _, c := range bad {
		if code, _, raw := ntfyCall(t, srv, http.MethodPut, "/api/v1/ui/sidebar-order", c.body); code != http.StatusBadRequest {
			t.Errorf("%s：应返回 400，得到 %d %s", c.name, code, raw)
		}
	}

	// 请求体太大：413（不是 400）。
	huge := make([]string, 0, 30000)
	for i := 0; i < 30000; i++ {
		huge = append(huge, "feedback:"+strings.Repeat("x", 60)+fmt.Sprint(i))
	}
	if code, _, raw := ntfyCall(t, srv, http.MethodPut, "/api/v1/ui/sidebar-order", map[string]any{"base_version": 0, "keys": huge}); code != http.StatusRequestEntityTooLarge {
		t.Errorf("太大的请求体应返回 413：%d %.120s", code, raw)
	}
	// 请求体不大、但键数超过上限：400。
	many := make([]string, 0, 5001)
	for i := 0; i < 5001; i++ {
		many = append(many, fmt.Sprintf("task:%d", i))
	}
	if code, _, raw := ntfyCall(t, srv, http.MethodPut, "/api/v1/ui/sidebar-order", map[string]any{"base_version": 0, "keys": many}); code != http.StatusBadRequest {
		t.Errorf("键数超过上限应返回 400：%d %.120s", code, raw)
	}

	// 被拒绝的请求既不落库也不广播。
	got, _ := st.GetSidebarOrder(context.Background())
	if got.Version != 0 || len(got.Keys) != 0 {
		t.Fatalf("被拒绝的请求不应改变库：%+v", got)
	}
	if sawEvent(drainSSE(events), "sidebar_order_updated") {
		t.Fatal("被拒绝的请求不应广播")
	}
}

func TestSidebarOrderAPI_AllowsEmptyKeysAndMaxKeys(t *testing.T) {
	srv, _ := newNtfyTestServer(t, nil)
	if code, _, raw := ntfyCall(t, srv, http.MethodPut, "/api/v1/ui/sidebar-order", map[string]any{"base_version": 0, "keys": []string{}}); code != http.StatusOK {
		t.Fatalf("空键表应合法：%d %s", code, raw)
	}
	max := make([]string, 5000)
	for i := range max {
		max[i] = fmt.Sprintf("feedback:wf-%04d", i)
	}
	if code, _, raw := ntfyCall(t, srv, http.MethodPut, "/api/v1/ui/sidebar-order", map[string]any{"base_version": 1, "keys": max}); code != http.StatusOK {
		t.Fatalf("恰好上限应合法：%d %.200s", code, raw)
	}
}

// 设了 Web 密码时，两个接口都必须带登录令牌。
func TestSidebarOrderAPI_RequiresLogin(t *testing.T) {
	srv, _ := newNtfyTestServer(t, func(c *config.Config) {
		c.WebUsername, c.WebPassword, c.JWTSecret = "admin", "correct-horse-battery-staple", testStrongJWTSecret
	})
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/ui/sidebar-order"},
		{http.MethodPut, "/api/v1/ui/sidebar-order"},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(`{"base_version":0,"keys":[]}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Engine().ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s 没带令牌应返回 401：%d %s", c.method, c.path, w.Code, w.Body.String())
		}
	}
}
