package api

import (
	"fmt"
	"net/http"
	"testing"
)

// 队列视图（#378）：GET /work-items 只有带 queue=1 才多出 queue；任务按「现在 / 等你 / 下一步 …」分段排名；
// queue 里没有随请求时间走的文字，所以内容没变时 ETag 稳定、条件请求照常回 304。
func TestWorkItemRESTQueue(t *testing.T) {
	srv, _ := newConvergenceServer(t, nil)
	jwt := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + jwt}
	const wf = "wf-queue"
	path := "/api/v1/work-items?workflow_id=" + wf

	create := func(body map[string]any) map[string]any {
		t.Helper()
		body["workflow_id"] = wf
		res := wiredCall(srv, "POST", "/api/v1/work-items", body, auth...)
		if res.Code != http.StatusCreated {
			t.Fatalf("创建应 201: %d %s", res.Code, res.Raw)
		}
		return itemOf(t, res)
	}
	create(map[string]any{"title": "新功能"})
	create(map[string]any{"title": "修缺陷", "kind": "bug"})
	cur := create(map[string]any{"title": "正在做的"})
	if res := wiredCall(srv, "PUT", fmt.Sprintf("/api/v1/work-items/%d", num(cur["id"])), map[string]any{"state": "doing"}, auth...); res.Code != http.StatusOK {
		t.Fatalf("置进行中: %d %s", res.Code, res.Raw)
	}

	queueOf := func(query string) map[string]map[string]any {
		t.Helper()
		res := wiredCall(srv, "GET", path+query, nil, auth...)
		if res.Code != http.StatusOK {
			t.Fatalf("清单应 200: %d %s", res.Code, res.Raw)
		}
		out := map[string]map[string]any{}
		items, _ := res.Body["items"].([]any)
		for _, raw := range items {
			m, _ := raw.(map[string]any)
			title, _ := m["title"].(string)
			q, _ := m["queue"].(map[string]any)
			out[title] = q
		}
		return out
	}

	// 不带 queue（或写成假值）：任何一条都没有 queue 字段，与以前一致。
	for _, q := range []string{"", "&queue=0", "&queue=false"} {
		got := queueOf(q)
		if len(got) != 3 {
			t.Fatalf("应有三条任务: %v", got)
		}
		for title, qq := range got {
			if qq != nil {
				t.Fatalf("%q 没请求队列视图，不该带 queue: %v", title, qq)
			}
		}
	}

	// queue=1 / queue=true：缺陷排「下一步」第 1、功能第 2、进行中的在「现在」。
	for _, q := range []string{"&queue=1", "&queue=true"} {
		got := queueOf(q)
		bug, feat, now := got["修缺陷"], got["新功能"], got["正在做的"]
		if bug == nil || bug["seg"] != "next" || num(bug["rank"]) != 1 || bug["why"] != "缺陷优先" {
			t.Fatalf("%s 缺陷应在 next 第 1 位: %v", q, bug)
		}
		if feat == nil || feat["seg"] != "next" || num(feat["rank"]) != 2 || feat["why"] != "按规划顺序" {
			t.Fatalf("%s 功能应在 next 第 2 位: %v", q, feat)
		}
		if now == nil || now["seg"] != "now" || num(now["rank"]) != 1 {
			t.Fatalf("%s 进行中的应在 now 第 1 位: %v", q, now)
		}
		if _, has := now["why"]; has {
			t.Fatalf("现在这一段不带理由（陈旧由页面按 updated_at 算）: %v", now)
		}
		if _, has := now["stale"]; has {
			t.Fatalf("刚更新的任务不该标陈旧: %v", now)
		}
	}

	// 名次在这次返回的任务里算：只看待办时，缺陷与功能仍是 1、2，进行中的不在清单里。
	only := queueOf("&state=todo&queue=1")
	if len(only) != 2 || num(only["修缺陷"]["rank"]) != 1 || num(only["新功能"]["rank"]) != 2 {
		t.Fatalf("只看待办时名次应在筛出来的里面排: %v", only)
	}

	// ETag：内容没变时稳定（queue 里没有随请求时间走的文字），条件请求命中 304；与不带 queue 的响应是两份内容。
	qpath := path + "&queue=1"
	first := rawGet(srv, qpath, auth...)
	etag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || etag == "" {
		t.Fatalf("首次应 200 且带 ETag: %d %q", first.Code, etag)
	}
	if again := rawGet(srv, qpath, auth...); again.Header().Get("ETag") != etag {
		t.Fatalf("内容没变时 ETag 必须不变: %q → %q", etag, again.Header().Get("ETag"))
	}
	if hit := rawGet(srv, qpath, append([]string{"If-None-Match", etag}, auth...)...); hit.Code != http.StatusNotModified || hit.Body.Len() != 0 {
		t.Fatalf("命中应 304 且无正文: %d len=%d", hit.Code, hit.Body.Len())
	}
	plain := rawGet(srv, path, append([]string{"If-None-Match", etag}, auth...)...)
	if plain.Code != http.StatusOK || plain.Header().Get("ETag") == etag {
		t.Fatalf("不带 queue 是另一份内容，不能被队列视图的 ETag 命中: %d %q", plain.Code, plain.Header().Get("ETag"))
	}
}
