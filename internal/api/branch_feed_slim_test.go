package api

import (
	"context"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 分支消息流 slim=1（#365 S5）：消息正文截到 200 字（带 truncated / text_runes），事件行与短消息不动，
// 顺序与其余字段与完整形态一致；全文按编号取（GET …/branch-feed/messages/:message_id），只认本会话的消息流里有的消息。
func TestBranchFeedRESTSlim(t *testing.T) {
	srv, st := branchAPIFixture(t)
	ctx := context.Background()
	bwf, _ := newBranchViaAPI(t, srv, "瘦身分支", nil)
	long := strings.Repeat("很长的一句话。", 120) // 840 字
	say := func(from, to, text string) uint {
		t.Helper()
		res, err := st.BranchSay(ctx, store.BranchSayInput{From: from, To: to, Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return res.Row.ID
	}
	longDown := say(branchMain, bwf, long)
	shortUp := say(bwf, "", "短的一句")
	longUp := say(bwf, "", strings.Repeat("上", 250))

	feedURL := "/api/v1/workflows/" + bwf + "/branch-feed"
	items := func(url string) []map[string]any {
		t.Helper()
		code, out, raw := ntfyCall(t, srv, http.MethodGet, url, nil)
		if code != http.StatusOK {
			t.Fatalf("%s 应 200: %d %s", url, code, raw)
		}
		feed, _ := out["branch_feed"].(map[string]any)
		var res []map[string]any
		for _, it := range feed["items"].([]any) {
			res = append(res, it.(map[string]any))
		}
		return res
	}
	fullItems, slimItems := items(feedURL), items(feedURL+"?slim=1")
	if len(fullItems) != len(slimItems) || len(fullItems) < 4 {
		t.Fatalf("两种形态条数应一致，且至少有 建立事件 + 三条消息: %d / %d", len(fullItems), len(slimItems))
	}
	idOf := func(m map[string]any) uint { v, _ := m["id"].(float64); return uint(v) }

	for i := range fullItems {
		f, s := fullItems[i], slimItems[i]
		if f["kind"] == "event" {
			if !reflect.DeepEqual(f, s) {
				t.Fatalf("事件行必须原样: %v vs %v", f, s)
			}
			continue
		}
		fullText, _ := f["text"].(string)
		if _, has := f["truncated"]; has {
			t.Fatalf("完整形态不该带 truncated: %v", f)
		}
		switch idOf(f) {
		case longDown:
			text, _ := s["text"].(string)
			if s["truncated"] != true || s["text_runes"] != float64(utf8.RuneCountInString(fullText)) || utf8.RuneCountInString(text) != 201 || !strings.HasPrefix(fullText, strings.TrimSuffix(text, "…")) {
				t.Fatalf("长消息应截成 200 字 + 省略号，带 truncated 与全文字数: %v", s)
			}
		case longUp:
			if s["truncated"] != true || s["text_runes"] != float64(250) {
				t.Fatalf("250 字的消息也该被截: %v", s)
			}
		case shortUp:
			if !reflect.DeepEqual(f, s) {
				t.Fatalf("短消息必须原样、不带 truncated: %v vs %v", f, s)
			}
		default:
			t.Fatalf("意外的消息: %v", f)
		}
		// 除正文与截断标记外逐项一致（含顺序、状态、发言者）
		strip := func(m map[string]any) map[string]any {
			out := map[string]any{}
			for k, v := range m {
				if k != "text" && k != "truncated" && k != "text_runes" {
					out[k] = v
				}
			}
			return out
		}
		if !reflect.DeepEqual(strip(f), strip(s)) {
			t.Fatalf("除正文外应与完整形态一致:\n%v\n%v", strip(f), strip(s))
		}
	}

	// 参数写法：1 / true 才瘦身，其余都是完整形态
	for q, wantSlim := range map[string]bool{"?slim=1": true, "?slim=true": true, "?slim=0": false, "?slim=": false, "?slim=x": false, "": false} {
		var truncated bool
		for _, it := range items(feedURL + q) {
			if it["truncated"] == true {
				truncated = true
			}
		}
		if truncated != wantSlim {
			t.Fatalf("%q：有消息被截 = %v，期望 %v", q, truncated, wantSlim)
		}
	}

	// 两种形态是不同的内容：ETag 不同、各自稳定能 304，瘦身的更小
	fullHit := rawGet(srv, feedURL)
	slimHit := rawGet(srv, feedURL+"?slim=1")
	fe, se := fullHit.Header().Get("ETag"), slimHit.Header().Get("ETag")
	if fe == "" || se == "" || fe == se || slimHit.Body.Len() >= fullHit.Body.Len() {
		t.Fatalf("两种形态应各有不同的 ETag，且瘦身的更小: full=%q(%d) slim=%q(%d)", fe, fullHit.Body.Len(), se, slimHit.Body.Len())
	}
	if again := rawGet(srv, feedURL+"?slim=1", "If-None-Match", se); again.Code != http.StatusNotModified {
		t.Fatalf("内容没变应 304: %d", again.Code)
	}
	if cross := rawGet(srv, feedURL+"?slim=1", "If-None-Match", fe); cross.Code != http.StatusOK {
		t.Fatalf("完整形态的 ETag 不能满足瘦身形态的请求: %d", cross.Code)
	}

	// 全文接口：拿到的正是被截掉之前的内容；不带 slim 的完整流没有被动过
	detail := func(wf string, id uint) (int, map[string]any, string) {
		t.Helper()
		return ntfyCall(t, srv, http.MethodGet, "/api/v1/workflows/"+wf+"/branch-feed/messages/"+strconv.FormatUint(uint64(id), 10), nil)
	}
	code, out, raw := detail(bwf, longDown)
	msg, _ := out["message"].(map[string]any)
	if code != http.StatusOK || msg["text"] != long || msg["id"] != float64(longDown) {
		t.Fatalf("取全文应 200 且是原文: %d %s", code, raw)
	}
	if code, out, _ := detail(branchMain, longDown); code != http.StatusOK || out["message"].(map[string]any)["text"] != long {
		t.Fatalf("主会话一侧也能取到这条: %d", code)
	}
	if code, _, _ := detail("wf-solo", longDown); code != http.StatusNotFound {
		t.Fatalf("没有关系的会话取别人的消息应 404: %d", code)
	}
	if code, _, _ := detail(bwf, 987654); code != http.StatusNotFound {
		t.Fatalf("不存在的消息应 404: %d", code)
	}
	for _, bad := range []string{"0", "abc", "-3", "1.5"} {
		if code, _, _ := ntfyCall(t, srv, http.MethodGet, "/api/v1/workflows/"+bwf+"/branch-feed/messages/"+bad, nil); code != http.StatusBadRequest {
			t.Fatalf("消息编号 %q 不合法应 400: %d", bad, code)
		}
	}
}
