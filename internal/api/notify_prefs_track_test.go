package api

import (
	"context"
	"net/http"
	"testing"
)

// 偏好接口里的追踪行设置（#330 R1）：默认值、局部修改、边界、越界拒绝（不悄悄收到边界上）、生效值与出厂默认随响应给出，
// 且不串到「指派久无人接」的设置上。
func TestNotifyPrefsAPITrack(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	events := listenSSE(t, srv)
	put := func(body any) (int, map[string]any, string) {
		return ntfyCall(t, srv, http.MethodPut, "/api/v1/notify/prefs", body)
	}

	// 默认：不写字段，生效值 180、出厂默认 180。
	code, out, raw := ntfyCall(t, srv, http.MethodGet, "/api/v1/notify/prefs", nil)
	prefs := notifyPrefsOf(t, out)
	if code != http.StatusOK || prefs["track_stale_after_minutes"] != float64(180) || prefs["track_stale_default_minutes"] != float64(180) {
		t.Fatalf("默认应带生效值与出厂默认 180: %d %s", code, raw)
	}
	for _, k := range []string{"track_off", "track_stale_minutes"} {
		if _, has := prefs[k]; has {
			t.Fatalf("没改过的设置不该写进输出（%s）: %s", k, raw)
		}
	}

	// 改阈值：存的是用户选的值，生效值同步；「久无人接」的设置不受影响；广播给其他标签页。
	code, out, raw = put(map[string]any{"track_stale_minutes": 90})
	prefs = notifyPrefsOf(t, out)
	if code != http.StatusOK || prefs["track_stale_minutes"] != float64(90) || prefs["track_stale_after_minutes"] != float64(90) ||
		prefs["board_stale_after_minutes"] != float64(120) || prefs["dnd"] != false {
		t.Fatalf("只改追踪阈值: %d %s", code, raw)
	}
	if !sawEvent(drainSSE(events), "notify_prefs_updated") {
		t.Fatal("修改后应广播 notify_prefs_updated")
	}
	// 关追踪：阈值保持。
	code, out, raw = put(map[string]any{"track_off": true})
	prefs = notifyPrefsOf(t, out)
	if code != http.StatusOK || prefs["track_off"] != true || prefs["track_stale_minutes"] != float64(90) {
		t.Fatalf("只关开关时阈值应保持: %d %s", code, raw)
	}
	// 边界合法：30 与 1440；0 恢复默认并从输出里消失。
	for _, m := range []int{30, 1440} {
		if code, out, raw = put(map[string]any{"track_stale_minutes": m}); code != http.StatusOK || notifyPrefsOf(t, out)["track_stale_after_minutes"] != float64(m) {
			t.Fatalf("边界值 %d 应被接受: %d %s", m, code, raw)
		}
	}
	code, out, raw = put(map[string]any{"track_stale_minutes": 0, "track_off": false})
	prefs = notifyPrefsOf(t, out)
	if code != http.StatusOK || prefs["track_stale_after_minutes"] != float64(180) {
		t.Fatalf("0 应恢复默认: %d %s", code, raw)
	}
	for _, k := range []string{"track_off", "track_stale_minutes"} {
		if _, has := prefs[k]; has {
			t.Fatalf("恢复默认后不该再输出 %s: %s", k, raw)
		}
	}

	// 越界、类型不对：400，且不落库、不广播。
	put(map[string]any{"track_stale_minutes": 45})
	drainSSE(events)
	for _, bad := range []any{
		map[string]any{"track_stale_minutes": 29},
		map[string]any{"track_stale_minutes": 1441},
		map[string]any{"track_stale_minutes": -1},
		map[string]any{"track_stale_minutes": 100000},
		map[string]any{"track_stale_minutes": "三小时"},
		map[string]any{"track_stale_minutes": 90.5},
		map[string]any{"track_off": "yes"},
	} {
		if code, _, raw := put(bad); code != http.StatusBadRequest {
			t.Errorf("%v 应返回 400: %d %s", bad, code, raw)
		}
	}
	got, _ := st.GetNotifyPrefs(context.Background())
	if got.TrackStaleMinutes != 45 || got.TrackOff {
		t.Fatalf("被拒绝的请求不应改变偏好: %+v", got)
	}
	if sawEvent(drainSSE(events), "notify_prefs_updated") {
		t.Fatal("被拒绝的请求不应广播")
	}
}
