package api

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/capsule"
)

// 偏好接口里的恢复胶囊提醒配置（#348）：出厂默认随响应给出、局部修改（只改出现的字段）、合法边界、
// 未知字段 / 越界 / 类型不对一律 400（不悄悄收到边界上）、被拒绝的请求不落库不广播、两个标签页各改一项互不冲掉。
func TestNotifyPrefsAPICapsule(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	events := listenSSE(t, srv)
	put := func(body any) (int, map[string]any, string) {
		return ntfyCall(t, srv, http.MethodPut, "/api/v1/notify/prefs", body)
	}
	capsuleOf := func(prefs map[string]any) map[string]any {
		t.Helper()
		c, ok := prefs["capsule"].(map[string]any)
		if !ok {
			t.Fatalf("响应里应有 capsule 对象：%v", prefs["capsule"])
		}
		return c
	}

	// 出厂默认：字段齐全、与后端默认一致、带取值范围；没有覆盖时不输出 capsule_overrides。
	code, out, raw := ntfyCall(t, srv, http.MethodGet, "/api/v1/notify/prefs", nil)
	prefs := notifyPrefsOf(t, out)
	if code != http.StatusOK {
		t.Fatalf("GET 失败：%d %s", code, raw)
	}
	c := capsuleOf(prefs)
	d := capsule.Defaults()
	if c["enabled"] != true || c["interval_minutes"] != float64(d.IntervalMinutes) || c["turns"] != float64(d.Turns) ||
		c["agent_on"] != true || c["user_on"] != false || c["ntfy_on"] != false || c["cooldown_minutes"] != float64(d.CooldownMinutes) {
		t.Fatalf("默认配置不对：%s", raw)
	}
	if arr, ok := c["fixed_times"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("fixed_times 必须是数组（即使为空，不能是 null）：%s", raw)
	}
	if arr, ok := c["weekdays"].([]any); !ok || len(arr) != 7 {
		t.Fatalf("weekdays 默认是每天：%s", raw)
	}
	if !reflect.DeepEqual(prefs["capsule_defaults"], c) {
		t.Fatalf("没改过时 capsule_defaults 应与 capsule 一致：%s", raw)
	}
	lim, _ := prefs["capsule_limits"].(map[string]any)
	if iv, _ := lim["interval_minutes"].(map[string]any); iv["min"] != float64(15) || iv["max"] != float64(1440) || iv["default"] != float64(120) {
		t.Fatalf("取值范围应随响应给出：%s", raw)
	}
	if _, has := prefs["capsule_overrides"]; has {
		t.Fatalf("没有覆盖时不该输出 capsule_overrides：%s", raw)
	}

	// 局部修改：只改出现的字段，其余保持出厂默认；广播给其他标签页。
	code, out, raw = put(map[string]any{"capsule": map[string]any{"interval_minutes": 45, "user_on": true}})
	prefs = notifyPrefsOf(t, out)
	c = capsuleOf(prefs)
	if code != http.StatusOK || c["interval_minutes"] != float64(45) || c["user_on"] != true || c["turns"] != float64(d.Turns) || c["agent_on"] != true {
		t.Fatalf("局部修改不对：%d %s", code, raw)
	}
	if !sawEvent(drainSSE(events), "notify_prefs_updated") {
		t.Fatal("修改后应广播 notify_prefs_updated")
	}
	// capsule_defaults 仍是出厂默认，不随用户的修改变化（「恢复默认」要用它）。
	if dd, _ := prefs["capsule_defaults"].(map[string]any); dd["interval_minutes"] != float64(120) || dd["user_on"] != false {
		t.Fatalf("capsule_defaults 不该被修改带偏：%s", raw)
	}

	// 第二次只改另一项：上一次改的不能被冲掉（以当前生效配置为底合并）。
	code, out, raw = put(map[string]any{"capsule": map[string]any{"ntfy_on": true, "fixed_on": true, "fixed_times": []string{"17:30", "09:00"}}})
	c = capsuleOf(notifyPrefsOf(t, out))
	if code != http.StatusOK || c["interval_minutes"] != float64(45) || c["user_on"] != true || c["ntfy_on"] != true {
		t.Fatalf("第二次修改冲掉了第一次：%d %s", code, raw)
	}
	if got, _ := c["fixed_times"].([]any); len(got) != 2 || got[0] != "09:00" || got[1] != "17:30" {
		t.Fatalf("定点时刻应规整为升序：%s", raw)
	}

	// 和别的偏好字段同时改也行，互不影响。
	code, out, raw = put(map[string]any{"dnd": true, "capsule": map[string]any{"cooldown_minutes": 60}})
	prefs = notifyPrefsOf(t, out)
	if code != http.StatusOK || prefs["dnd"] != true || capsuleOf(prefs)["cooldown_minutes"] != float64(60) || capsuleOf(prefs)["interval_minutes"] != float64(45) {
		t.Fatalf("同时改 dnd 与 capsule：%d %s", code, raw)
	}

	// 合法边界。
	for _, body := range []map[string]any{
		{"interval_minutes": 15}, {"interval_minutes": 1440}, {"turns": 2}, {"turns": 200},
		{"cooldown_minutes": 5}, {"cooldown_minutes": 720},
		{"window_on": true, "window_from": "22:00", "window_to": "06:00"}, // 跨午夜
		{"window_from": "08:00", "window_to": "24:00"},
		{"timezone": "Asia/Shanghai"}, {"timezone": ""},
		{"weekdays": []int{1, 2, 3, 4, 5}},
	} {
		if code, _, raw := put(map[string]any{"capsule": body}); code != http.StatusOK {
			t.Errorf("%v 应被接受：%d %s", body, code, raw)
		}
	}
	// 0 = 恢复该项的默认。
	code, out, raw = put(map[string]any{"capsule": map[string]any{"interval_minutes": 0, "turns": 0}})
	c = capsuleOf(notifyPrefsOf(t, out))
	if code != http.StatusOK || c["interval_minutes"] != float64(120) || c["turns"] != float64(8) {
		t.Fatalf("0 应恢复默认：%d %s", code, raw)
	}

	// 被拒绝的请求：400，不落库、不广播。
	before, _ := st.GetNotifyPrefs(context.Background())
	drainSSE(events)
	for _, bad := range []map[string]any{
		{"interval_minutes": 14}, {"interval_minutes": 1441}, {"interval_minutes": -5},
		{"turns": 1}, {"turns": 201},
		{"cooldown_minutes": 4}, {"cooldown_minutes": 721},
		{"fixed_times": []string{"25:00"}}, {"fixed_times": []string{"09:00", "09:00"}},
		{"fixed_times": []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}},
		{"window_from": "08:00", "window_to": "08:00"},
		{"window_from": "8am"},
		{"weekdays": []int{7}}, {"weekdays": []int{1, 1}},
		{"timezone": "Mars/Olympus"},
		{"interval_minute": 30}, // 拼错的字段名不能被悄悄忽略
		{"enabled": "yes"}, {"turns": "八"}, {"turns": 8.5},
	} {
		if code, _, raw := put(map[string]any{"capsule": bad}); code != http.StatusBadRequest {
			t.Errorf("%v 应返回 400：%d %s", bad, code, raw)
		}
	}
	for _, bad := range []any{
		map[string]any{"capsule": "everything"}, map[string]any{"capsule": []int{1}}, map[string]any{"capsule": 7},
	} {
		if code, _, raw := put(bad); code != http.StatusBadRequest {
			t.Errorf("%v 应返回 400：%d %s", bad, code, raw)
		}
	}
	after, _ := st.GetNotifyPrefs(context.Background())
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("被拒绝的请求不应改变偏好：\n%+v\n%+v", before, after)
	}
	if sawEvent(drainSSE(events), "notify_prefs_updated") {
		t.Fatal("被拒绝的请求不应广播")
	}
	// capsule: null 等于没写这个字段：只有它时是「没有要修改的字段」。
	if code, _, raw := put(map[string]any{"capsule": nil}); code != http.StatusBadRequest {
		t.Errorf("capsule: null 单独出现应返回 400（没有要修改的字段）：%d %s", code, raw)
	}
}
