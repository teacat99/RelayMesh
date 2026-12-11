package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// 任务计划字段（#330 R2）：REST 创建 / 更新带 due_at / not_before / blocked_by；派生状态随读出现；只改计划不占时间线。
func TestWorkItemRESTSchedule(t *testing.T) {
	srv, _ := newConvergenceServer(t, nil)
	jwt := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + jwt}
	events := watchSSE(t, srv)

	res := wiredCall(srv, "POST", "/api/v1/work-items", map[string]any{"workflow_id": "wf-sched", "title": "前置任务"}, auth...)
	if res.Code != http.StatusCreated {
		t.Fatalf("创建前置应 201: %d %s", res.Code, res.Raw)
	}
	pre := itemOf(t, res)
	for _, k := range []string{"due_at", "not_before", "blocked_by", "due_state", "due_in_sec", "waiting", "blocked_on", "ready"} {
		if _, has := pre[k]; has {
			t.Fatalf("没设计划字段的任务不该带 %s: %s", k, res.Raw)
		}
	}
	preRef := fmt.Sprintf("#%d", num(pre["seq"]))

	// 创建：两小时后到期（RFC3339）、「不早于」写成 Hub 本地时间、前置写数字。
	res = wiredCall(srv, "POST", "/api/v1/work-items", map[string]any{
		"workflow_id": "wf-sched", "title": "被卡住的",
		"due_at": time.Now().Add(2 * time.Hour).Format(time.RFC3339), "not_before": "2026-01-01 09:00", "blocked_by": []string{fmt.Sprintf("%d", num(pre["seq"]))},
	}, auth...)
	if res.Code != http.StatusCreated {
		t.Fatalf("创建应 201: %d %s", res.Code, res.Raw)
	}
	item := itemOf(t, res)
	if item["due_state"] != "soon" || item["due_at"] == nil || item["not_before"] == nil {
		t.Fatalf("应带截止与临近状态: %s", res.Raw)
	}
	if bb, _ := item["blocked_by"].([]any); len(bb) != 1 || bb[0] != preRef {
		t.Fatalf("前置应规整成 %s: %s", preRef, res.Raw)
	}
	if bo, _ := item["blocked_on"].([]any); len(bo) != 1 || bo[0] != preRef {
		t.Fatalf("前置没完成应列在 blocked_on: %s", res.Raw)
	}
	path := fmt.Sprintf("/api/v1/work-items/%d", num(item["id"]))

	// 只改截止：changed=true 并广播，但不动 updated_at、不占时间线。
	events()
	res = wiredCall(srv, "PUT", path, map[string]any{"due_at": "2030-01-01"}, auth...)
	upd := itemOf(t, res)
	if res.Code != 200 || res.Body["changed"] != true || upd["due_at"] == nil || upd["due_state"] != nil {
		t.Fatalf("改截止: %d %s", res.Code, res.Raw)
	}
	if upd["updated_at"] != item["updated_at"] {
		t.Fatalf("只改计划字段不应动 updated_at: %v → %v", item["updated_at"], upd["updated_at"])
	}
	if ups, _ := upd["updates"].([]any); len(ups) != 1 {
		t.Fatalf("只改计划字段不应占时间线: %s", res.Raw)
	}
	if n := workEvents(events()); n != 1 {
		t.Fatalf("改截止应广播 1 次让页面刷新，实际 %d", n)
	}

	// 前置完成后不再被挡，待办的任务变成可开工。
	pp := fmt.Sprintf("/api/v1/work-items/%d", num(pre["id"]))
	if res = wiredCall(srv, "PUT", pp, map[string]any{"state": "done", "conclusion": "好了"}, auth...); res.Code != 200 {
		t.Fatalf("完成前置: %d %s", res.Code, res.Raw)
	}
	res = wiredCall(srv, "GET", path, nil, auth...)
	got := itemOf(t, res)
	if got["ready"] != true || got["blocked_on"] != nil {
		t.Fatalf("前置完成后应可开工: %s", res.Raw)
	}

	// 清单里的任务带同样的派生状态。
	res = wiredCall(srv, "GET", "/api/v1/work-items?workflow_id=wf-sched&states=todo", nil, auth...)
	items, _ := res.Body["items"].([]any)
	var found bool
	for _, it := range items {
		if m, _ := it.(map[string]any); m != nil && num(m["id"]) == num(item["id"]) {
			found = true
			if m["ready"] != true || m["due_at"] == nil {
				t.Fatalf("清单里的任务应带计划字段与派生状态: %v", m)
			}
		}
	}
	if !found {
		t.Fatalf("清单里找不到任务: %s", res.Raw)
	}

	// 非法输入给 400 并点明原因，且不改任何东西。
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"due_at": "下周五"}, "写法不对"},
		{map[string]any{"due_at": "2030-01-10", "not_before": "2030-01-20"}, "不能晚于"},
		{map[string]any{"blocked_by": []string{"#99"}}, "#99"},
		{map[string]any{"blocked_by": []string{"Q9"}}, "Q9"},
	} {
		res = wiredCall(srv, "PUT", path, c.body, auth...)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.str("error"), c.want) {
			t.Fatalf("%v 应 400 并提到 %q: %d %s", c.body, c.want, res.Code, res.Raw)
		}
	}

	// 环：前置任务反过来等它。
	res = wiredCall(srv, "PUT", path, map[string]any{"blocked_by": []string{preRef}}, auth...)
	if res.Code != 200 {
		t.Fatalf("保持前置不变应成功: %d %s", res.Code, res.Raw)
	}
	res = wiredCall(srv, "PUT", pp, map[string]any{"blocked_by": []string{fmt.Sprintf("#%d", num(item["seq"]))}}, auth...)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.str("error"), "循环等待") {
		t.Fatalf("成环应 400 并写明循环等待: %d %s", res.Code, res.Raw)
	}

	// 清除：空串与空清单。
	res = wiredCall(srv, "PUT", path, map[string]any{"due_at": "", "not_before": "", "blocked_by": []string{}}, auth...)
	cleared := itemOf(t, res)
	for _, k := range []string{"due_at", "not_before", "blocked_by", "due_state", "blocked_on", "ready"} {
		if _, has := cleared[k]; has {
			t.Fatalf("清除后不该再带 %s: %s", k, res.Raw)
		}
	}
}
