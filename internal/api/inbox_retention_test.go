package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// Q257 c：追加保留期是设置项（默认 7 天，1 小时到 90 天，0 = 永不过期），过期的追加可以重新排队。

func TestInboxAPI_RetentionConfigDefaultsValidationAndPersistence(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)

	code, out, raw := ntfyCall(t, srv, http.MethodGet, "/api/v1/inbox/config", nil)
	if code != http.StatusOK {
		t.Fatalf("GET 应返回 200: %d %s", code, raw)
	}
	if out["retention_hours"] != float64(168) || out["retention_default_hours"] != float64(168) || out["retention_max_hours"] != float64(2160) {
		t.Fatalf("没设置过时应是默认 168 小时，并给出默认值与上限（界面画输入框用）: %s", raw)
	}

	code, out, raw = ntfyCall(t, srv, http.MethodPut, "/api/v1/inbox/config", map[string]any{"retention_hours": 6})
	if code != http.StatusOK || out["retention_hours"] != float64(6) {
		t.Fatalf("改成 6 小时应成功并回显: %d %s", code, raw)
	}
	if out["enabled"] != true || out["hooks"] != true {
		t.Fatalf("只改保留期不应动其他开关: %s", raw)
	}
	if st.InboxRetention() != 6*time.Hour {
		t.Fatalf("保存后应立即生效: %v", st.InboxRetention())
	}
	code, out, raw = ntfyCall(t, srv, http.MethodGet, "/api/v1/inbox/config", nil)
	if code != http.StatusOK || out["retention_hours"] != float64(6) {
		t.Fatalf("GET 应读回 6 小时: %d %s", code, raw)
	}

	// 0 = 永不过期，是合法值（不是「没填」）
	code, out, raw = ntfyCall(t, srv, http.MethodPut, "/api/v1/inbox/config", map[string]any{"retention_hours": 0})
	if code != http.StatusOK || out["retention_hours"] != float64(0) || st.InboxRetention() != 0 {
		t.Fatalf("0 应表示永不过期且被保存: %d %s", code, raw)
	}
	// 只改别的开关，保留期保持（0 不能被「没填」覆盖回默认）
	code, out, raw = ntfyCall(t, srv, http.MethodPut, "/api/v1/inbox/config", map[string]any{"hooks": false})
	if code != http.StatusOK || out["retention_hours"] != float64(0) {
		t.Fatalf("只改 hooks 时保留期应保持为 0: %d %s", code, raw)
	}

	// 越界与类型不对的一律 400，且不改变已保存的值
	for _, bad := range []any{-1, 2161, 100000, "6", 1.5, true} {
		code, _, raw = ntfyCall(t, srv, http.MethodPut, "/api/v1/inbox/config", map[string]any{"retention_hours": bad})
		if code != http.StatusBadRequest {
			t.Fatalf("retention_hours=%v 应报 400，得到 %d %s", bad, code, raw)
		}
	}
	if st.InboxRetention() != 0 {
		t.Fatalf("被拒绝的请求不应改动保留期: %v", st.InboxRetention())
	}
	// 边界值合法
	for _, ok := range []int{1, 2160} {
		code, out, raw = ntfyCall(t, srv, http.MethodPut, "/api/v1/inbox/config", map[string]any{"retention_hours": ok})
		if code != http.StatusOK || out["retention_hours"] != float64(ok) {
			t.Fatalf("retention_hours=%d 是合法边界: %d %s", ok, code, raw)
		}
	}
}

func TestInboxAPI_RequeueExpiredAppend(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	wf := "wf-api-requeue"
	ch := listenSSE(t, srv)

	created := time.Now().Add(-10 * 24 * time.Hour)
	expired := model.QueuedFeedback{WorkflowID: wf, ResponseText: "一直没被读到的追加", Status: "expired", Kind: "append", CreatedAt: created, UpdatedAt: created}
	if err := st.DB().Create(&expired).Error; err != nil {
		t.Fatal(err)
	}
	url := "/api/v1/feedbacks/queued/" + idString(float64(expired.ID)) + "/requeue"
	drainSSE(ch)

	code, out, raw := ntfyCall(t, srv, http.MethodPost, url, nil)
	if code != http.StatusOK {
		t.Fatalf("重新排队应返回 200: %d %s", code, raw)
	}
	nq, _ := out["requeued"].(map[string]any)
	if nq == nil || nq["state"] != "queued" || nq["response_text"] != "一直没被读到的追加" || idString(nq["id"]) == idString(float64(expired.ID)) {
		t.Fatalf("应返回一条新的排队中追加: %s", raw)
	}
	if out["from_id"] != float64(expired.ID) {
		t.Fatalf("应带上来源编号: %s", raw)
	}
	var sawEvent bool
	for _, m := range drainSSE(ch) {
		if strings.Contains(m, "event: queued_feedback_updated") && strings.Contains(m, `"workflow_id":"`+wf+`"`) {
			sawEvent = true
		}
	}
	if !sawEvent {
		t.Fatal("重新排队后应广播 queued_feedback_updated，别的页面才会刷新")
	}

	// 列表里：新追加排队中；原来那条仍是已过期，并带 requeued_at（界面据此不再给按钮）
	items, _ := inboxItems(t, srv, wf)
	if len(items) != 2 {
		t.Fatalf("应有两条（新的排队中 + 原来已过期的）: %+v", items)
	}
	states := map[string]map[string]any{}
	for _, it := range items {
		states[idString(it["id"])] = it
	}
	orig := states[idString(float64(expired.ID))]
	if orig == nil || orig["state"] != "expired" || orig["requeued_at"] == nil || orig["requeued_at"] == "" {
		t.Fatalf("原记录应仍是 expired 并带 requeued_at: %+v", orig)
	}
	if neu := states[idString(nq["id"])]; neu == nil || neu["state"] != "queued" || neu["requeued_at"] != nil {
		t.Fatalf("新追加是 queued 且不带 requeued_at: %+v", neu)
	}

	// 同一条再点：冲突，不会多排一条
	if code, _, raw = ntfyCall(t, srv, http.MethodPost, url, nil); code != http.StatusConflict {
		t.Fatalf("重复重新排队应返回 409: %d %s", code, raw)
	}
	if items, _ = inboxItems(t, srv, wf); len(items) != 2 {
		t.Fatalf("重复点击不应多出追加: %d", len(items))
	}
}

func TestInboxAPI_RequeueRejectsWrongTargets(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	wf := "wf-api-requeue-bad"

	if code, _, raw := ntfyCall(t, srv, http.MethodPost, "/api/v1/feedbacks/queued/999999/requeue", nil); code != http.StatusNotFound {
		t.Fatalf("不存在的编号应返回 404: %d %s", code, raw)
	}
	if code, _, raw := ntfyCall(t, srv, http.MethodPost, "/api/v1/feedbacks/queued/abc/requeue", nil); code != http.StatusBadRequest {
		t.Fatalf("编号不是数字应返回 400: %d %s", code, raw)
	}

	pending := appendText(t, srv, wf, "还在排队的追加")
	if code, _, raw := ntfyCall(t, srv, http.MethodPost, "/api/v1/feedbacks/queued/"+idString(pending["id"])+"/requeue", nil); code != http.StatusConflict {
		t.Fatalf("排队中的追加不能重新排队，应返回 409: %d %s", code, raw)
	}

	now := time.Now()
	read := model.QueuedFeedback{
		WorkflowID: wf, ResponseText: "读到过但没确认就过期", Status: "expired", Kind: "append",
		DeliveredAt: &now, DeliveredVia: "hook", CreatedAt: now.Add(-9 * 24 * time.Hour), UpdatedAt: now.Add(-2 * 24 * time.Hour),
	}
	if err := st.DB().Create(&read).Error; err != nil {
		t.Fatal(err)
	}
	if code, _, raw := ntfyCall(t, srv, http.MethodPost, "/api/v1/feedbacks/queued/"+idString(float64(read.ID))+"/requeue", nil); code != http.StatusConflict {
		t.Fatalf("智能体读到过的不需要重新排队，应返回 409: %d %s", code, raw)
	}
}
