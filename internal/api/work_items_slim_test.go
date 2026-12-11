package api

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// slimItems 把清单响应里的任务按标题索引，方便逐条断言。
func slimItems(t *testing.T, res wiredResp) map[string]map[string]any {
	t.Helper()
	list, ok := res.Body["items"].([]any)
	if res.Code != http.StatusOK || !ok {
		t.Fatalf("清单应 200 且带 items: %d %s", res.Code, res.Raw)
	}
	out := map[string]map[string]any{}
	for _, v := range list {
		m := v.(map[string]any)
		out[m["title"].(string)] = m
	}
	return out
}

func runeLen(v any) int {
	s, _ := v.(string)
	return utf8.RuneCountInString(s)
}

// slim=1（#365 S1）：清单形态不带说明、进度 / 结论截短并带标记；其余字段、计数、工作流概况与完整形态逐项一致；
// 完整形态（不带参数）与以前逐字节一致；库里的原文不受影响，详情接口仍给全文。
func TestWorkItemRESTListSlim(t *testing.T) {
	srv, _ := newConvergenceServer(t, nil)
	auth := []string{"Authorization", "Bearer " + wiredLogin(t, srv)}

	desc := strings.Repeat("说明", 200)
	progress := strings.Repeat("进", 300)
	conclusion := strings.Repeat("结", 200)

	create := func(body map[string]any) map[string]any {
		t.Helper()
		res := wiredCall(srv, "POST", "/api/v1/work-items", body, auth...)
		if res.Code != http.StatusCreated {
			t.Fatalf("创建应 201: %d %s", res.Code, res.Raw)
		}
		return itemOf(t, res)
	}
	long := create(map[string]any{"workflow_id": "wf-slim", "title": "长内容", "description": desc, "progress": progress})
	create(map[string]any{"workflow_id": "wf-slim", "title": "短内容", "progress": "短进度"})
	closed := create(map[string]any{"workflow_id": "wf-slim", "title": "已完成", "description": "收尾说明"})
	res := wiredCall(srv, "PUT", fmt.Sprintf("/api/v1/work-items/%d", num(closed["id"])), map[string]any{"state": "done", "conclusion": conclusion}, auth...)
	if res.Code != http.StatusOK {
		t.Fatalf("置完成并写结论: %d %s", res.Code, res.Raw)
	}

	base := "/api/v1/work-items?workflow_id=wf-slim&with_links=1"
	full := wiredCall(srv, "GET", base, nil, auth...)
	slim := wiredCall(srv, "GET", base+"&slim=1", nil, auth...)
	fullItems, slimItemsByTitle := slimItems(t, full), slimItems(t, slim)

	// 1) 完整形态：全文、没有任何瘦身标记，也没有顶层 slim
	if _, has := full.Body["slim"]; has {
		t.Fatalf("完整形态不应带顶层 slim: %s", full.Raw)
	}
	if fullItems["长内容"]["description"] != desc || fullItems["长内容"]["progress"] != progress || fullItems["已完成"]["conclusion"] != conclusion {
		t.Fatalf("完整形态必须是全文")
	}
	for _, key := range []string{"description_omitted", "progress_truncated", "conclusion_truncated"} {
		if strings.Contains(full.Raw, key) {
			t.Fatalf("完整形态不应出现 %s", key)
		}
	}

	// 2) 瘦身形态：顶层标记、说明清空并带标记、进度 / 结论截到 141 字（140 + 省略号）
	if slim.Body["slim"] != true {
		t.Fatalf("瘦身形态应带顶层 slim=true: %s", slim.Raw)
	}
	l := slimItemsByTitle["长内容"]
	if l["description"] != "" || l["description_omitted"] != true {
		t.Fatalf("有说明的任务应清空说明并带 description_omitted: %v", l)
	}
	if runeLen(l["progress"]) != 141 || !strings.HasSuffix(l["progress"].(string), "…") || l["progress_truncated"] != true {
		t.Fatalf("长进度应截到 140 字加省略号并带 progress_truncated: len=%d trunc=%v", runeLen(l["progress"]), l["progress_truncated"])
	}
	if !strings.HasPrefix(progress, strings.TrimSuffix(l["progress"].(string), "…")) {
		t.Fatalf("截断后的进度必须是原文开头")
	}
	if _, has := l["conclusion_truncated"]; has {
		t.Fatalf("没有结论的任务不应带 conclusion_truncated: %v", l)
	}
	s := slimItemsByTitle["短内容"]
	if s["progress"] != "短进度" || s["description"] != "" {
		t.Fatalf("短进度必须原样保留: %v", s)
	}
	for _, key := range []string{"description_omitted", "progress_truncated", "conclusion_truncated"} {
		if _, has := s[key]; has {
			t.Fatalf("没有说明、没有超长文字的任务不应带 %s: %v", key, s)
		}
	}
	c := slimItemsByTitle["已完成"]
	if c["state"] != "done" || runeLen(c["conclusion"]) != 141 || c["conclusion_truncated"] != true || c["description"] != "" || c["description_omitted"] != true {
		t.Fatalf("已完成任务：结论应截短、说明应省略: %v", c)
	}

	// 3) 除了被瘦身的三个字段（及其标记）之外，每条任务、计数、工作流概况、关联都与完整形态逐项一致
	strip := func(m map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range m {
			switch k {
			case "description", "progress", "conclusion", "description_omitted", "progress_truncated", "conclusion_truncated":
			default:
				out[k] = v
			}
		}
		return out
	}
	for title, fm := range fullItems {
		if !reflect.DeepEqual(strip(fm), strip(slimItemsByTitle[title])) {
			t.Fatalf("任务「%s」除瘦身字段外应与完整形态一致:\n完整: %v\n瘦身: %v", title, strip(fm), strip(slimItemsByTitle[title]))
		}
	}
	for _, key := range []string{"counts", "workflows", "modules", "unassigned", "board_key", "links"} {
		if !reflect.DeepEqual(full.Body[key], slim.Body[key]) {
			t.Fatalf("%s 应与完整形态一致:\n完整: %v\n瘦身: %v", key, full.Body[key], slim.Body[key])
		}
	}
	if _, has := slim.Body["links"]; !has {
		t.Fatalf("slim 不影响 with_links，仍应带 links: %s", slim.Raw)
	}

	// 4) 参数写法：1 / true / yes 开；缺省 / 空 / 0 / 乱写 = 完整形态
	for q, wantSlim := range map[string]bool{"slim=1": true, "slim=true": true, "slim=yes": true, "slim=": false, "slim=0": false, "slim=no": false, "slim=abc": false} {
		r := wiredCall(srv, "GET", "/api/v1/work-items?workflow_id=wf-slim&"+q, nil, auth...)
		got := slimItems(t, r)["长内容"]["description"] == ""
		if got != wantSlim {
			t.Fatalf("%s：瘦身 = %v，期望 %v", q, got, wantSlim)
		}
	}

	// 5) 库里的原文不受影响：瘦身后再取完整清单与详情，仍是全文
	again := slimItems(t, wiredCall(srv, "GET", "/api/v1/work-items?workflow_id=wf-slim", nil, auth...))
	if again["长内容"]["description"] != desc || again["长内容"]["progress"] != progress {
		t.Fatalf("瘦身只发生在响应上，不能改库里的内容")
	}
	detail := itemOf(t, wiredCall(srv, "GET", fmt.Sprintf("/api/v1/work-items/%d", num(long["id"])), nil, auth...))
	if detail["description"] != desc || detail["progress"] != progress {
		t.Fatalf("详情接口必须给全文: %v", detail)
	}
	if _, has := detail["description_omitted"]; has {
		t.Fatalf("详情不是瘦身形态，不应带标记")
	}
}

// 瘦身与完整是两份不同的内容：ETag 必须不同（否则浏览器会拿一份去满足另一份的 304），各自又要稳定、能 304。
func TestWorkItemRESTListSlimETag(t *testing.T) {
	srv, _ := newConvergenceServer(t, nil)
	auth := []string{"Authorization", "Bearer " + wiredLogin(t, srv)}
	res := wiredCall(srv, "POST", "/api/v1/work-items", map[string]any{
		"workflow_id": "wf-slim-etag", "title": "任务", "description": strings.Repeat("说明", 100), "progress": strings.Repeat("进", 300),
	}, auth...)
	if res.Code != http.StatusCreated {
		t.Fatalf("创建: %d %s", res.Code, res.Raw)
	}

	fullURL := "/api/v1/work-items?workflow_id=wf-slim-etag"
	slimURL := fullURL + "&slim=1"
	fullHit := rawGet(srv, fullURL, auth...)
	slimHit := rawGet(srv, slimURL, auth...)
	fe, se := fullHit.Header().Get("ETag"), slimHit.Header().Get("ETag")
	if fe == "" || se == "" || fe == se {
		t.Fatalf("两种形态都应带 ETag 且互不相同: full=%q slim=%q", fe, se)
	}
	if slimHit.Body.Len() >= fullHit.Body.Len() {
		t.Fatalf("瘦身形态应比完整形态小: slim=%d full=%d", slimHit.Body.Len(), fullHit.Body.Len())
	}
	for name, tc := range map[string]struct{ url, etag string }{"完整": {fullURL, fe}, "瘦身": {slimURL, se}} {
		again := rawGet(srv, tc.url, append([]string{"If-None-Match", tc.etag}, auth...)...)
		if again.Code != http.StatusNotModified {
			t.Fatalf("%s形态内容没变时带 If-None-Match 应 304: %d", name, again.Code)
		}
	}
	// 用完整形态的 ETag 去换瘦身形态：不能 304
	if cross := rawGet(srv, slimURL, append([]string{"If-None-Match", fe}, auth...)...); cross.Code != http.StatusOK {
		t.Fatalf("完整形态的 ETag 不能满足瘦身形态的请求: %d", cross.Code)
	}
}

// 只在清单里瘦身：创建 / 更新 / 详情的响应不受 slim 参数影响（参数只被清单接口读取）。
func TestWorkItemRESTSlimParamOnlyAffectsList(t *testing.T) {
	srv, _ := newConvergenceServer(t, nil)
	auth := []string{"Authorization", "Bearer " + wiredLogin(t, srv)}
	desc := strings.Repeat("说明", 100)
	res := wiredCall(srv, "POST", "/api/v1/work-items?slim=1", map[string]any{"workflow_id": "wf-slim-only", "title": "任务", "description": desc, "progress": strings.Repeat("进", 300)}, auth...)
	item := itemOf(t, res)
	if item["description"] != desc || runeLen(item["progress"]) != 300 {
		t.Fatalf("创建响应不受 slim 影响: %s", res.Raw)
	}
	id := num(item["id"])
	res = wiredCall(srv, "GET", fmt.Sprintf("/api/v1/work-items/%d?slim=1", id), nil, auth...)
	if got := itemOf(t, res); got["description"] != desc || runeLen(got["progress"]) != 300 {
		t.Fatalf("详情响应不受 slim 影响: %s", res.Raw)
	}
}
