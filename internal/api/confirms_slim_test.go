package api

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 确认项列表 slim=1（#365 S4）：已处理的确认项不带正文与选项说明（带 slim:true），待处理的照旧带全文；
// 其余字段、答复、顺序与完整形态逐项一致；详情接口仍给全文。
func TestConfirmsRESTListSlim(t *testing.T) {
	e := newCfEnv(t)
	body := strings.Repeat("这是很长的方案正文。", 200)
	mk := func(title, withBody string, detail bool) *model.ConfirmItem {
		opts := cfOptions()
		if detail {
			opts[0].Detail = "方案 A 的详细说明"
			opts[1].Detail = "方案 B 的详细说明"
		}
		item, _, err := e.srv.store.CreateConfirmItem(context.Background(), store.ConfirmCreateInput{
			WorkflowID: cfWF, Title: title, Body: withBody, Options: opts, Risk: "L1", AllowNote: true, CreatedBy: model.ConfirmCreatedByAgent,
		})
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	mk("甲：答复过的（有正文有说明）", body, true) // Q1
	mk("乙：忽略的（只有正文）", body, false)   // Q2
	mk("丙：待处理的（有正文有说明）", body, true) // Q3
	mk("丁：答复过的（什么都没有）", "", false)   // Q4

	base := cfBase(cfWF)
	if res := e.call("POST", base+"/Q1/answer", map[string]any{"options": []string{"a"}, "note": "同意这个"}); res.Code != http.StatusOK {
		t.Fatalf("答复 Q1: %d %s", res.Code, res.Raw)
	}
	if res := e.call("POST", base+"/Q2/dismiss", map[string]any{"reason": "不需要"}); res.Code != http.StatusOK {
		t.Fatalf("忽略 Q2: %d %s", res.Code, res.Raw)
	}
	if res := e.call("POST", base+"/Q4/answer", map[string]any{"options": []string{"b"}}); res.Code != http.StatusOK {
		t.Fatalf("答复 Q4: %d %s", res.Code, res.Raw)
	}

	byRef := func(res wiredResp) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, it := range entries(t, res, "items") {
			out[it["ref"].(string)] = it
		}
		return out
	}
	full := e.call("GET", base, nil)
	slim := e.call("GET", base+"?slim=1", nil)
	fullBy, slimBy := byRef(full), byRef(slim)
	if len(fullBy) != 4 || len(slimBy) != 4 {
		t.Fatalf("两种形态都应有 4 条: %d / %d", len(fullBy), len(slimBy))
	}

	// 1) 完整形态：全文、没有 slim 标记
	if fullBy["Q1"]["body"] != body || strings.Contains(full.Raw, `"slim"`) {
		t.Fatalf("完整形态必须带全文且不出现 slim 标记")
	}
	if d := fullBy["Q1"]["options"].([]any)[0].(map[string]any)["detail"]; d != "方案 A 的详细说明" {
		t.Fatalf("完整形态的选项说明应在: %v", d)
	}

	// 2) 瘦身形态：已处理的没有正文 / 选项说明、带 slim:true，选项 id / 标签 / 推荐保留
	for _, ref := range []string{"Q1", "Q2"} {
		it := slimBy[ref]
		if _, has := it["body"]; has || it["slim"] != true {
			t.Fatalf("%s：已处理且有正文应省略正文并带 slim:true: %v", ref, it)
		}
		for _, o := range it["options"].([]any) {
			if _, has := o.(map[string]any)["detail"]; has {
				t.Fatalf("%s：选项说明应省略: %v", ref, it)
			}
		}
		opts := it["options"].([]any)
		if len(opts) != 2 || opts[0].(map[string]any)["id"] != "a" || opts[0].(map[string]any)["label"] != "方案 A" || opts[0].(map[string]any)["recommended"] != true {
			t.Fatalf("%s：选项的 id / 标签 / 推荐必须保留: %v", ref, opts)
		}
	}
	// Q4：已处理但本来就没有正文与说明：不带 slim 标记（没有东西被省略）
	if _, has := slimBy["Q4"]["slim"]; has {
		t.Fatalf("什么都没被省略的条目不应带 slim: %v", slimBy["Q4"])
	}
	// Q3：待处理：全文照旧、没有 slim 标记
	if slimBy["Q3"]["body"] != body {
		t.Fatalf("待处理的必须带全文（要就地作答）")
	}
	if _, has := slimBy["Q3"]["slim"]; has {
		t.Fatalf("待处理的不应带 slim: %v", slimBy["Q3"])
	}
	if d := slimBy["Q3"]["options"].([]any)[0].(map[string]any)["detail"]; d != "方案 A 的详细说明" {
		t.Fatalf("待处理的选项说明必须保留: %v", d)
	}

	// 3) 除 body / 选项说明 / slim 之外，每一条与完整形态逐项一致（含答复、状态、时间、顺序）
	strip := func(m map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range m {
			switch k {
			case "body", "slim":
			case "options":
				var opts []any
				for _, o := range v.([]any) {
					om := map[string]any{}
					for ok, ov := range o.(map[string]any) {
						if ok != "detail" {
							om[ok] = ov
						}
					}
					opts = append(opts, om)
				}
				out[k] = opts
			default:
				out[k] = v
			}
		}
		return out
	}
	for ref, fm := range fullBy {
		if !reflect.DeepEqual(strip(fm), strip(slimBy[ref])) {
			t.Fatalf("%s 除瘦身字段外应与完整形态一致:\n完整: %v\n瘦身: %v", ref, strip(fm), strip(slimBy[ref]))
		}
	}
	if !sameStrings(cfRefs(entries(t, full, "items")), cfRefs(entries(t, slim, "items"))) {
		t.Fatalf("顺序必须一致")
	}
	if ans := slimBy["Q1"]["answer"].(map[string]any); ans["note"] != "同意这个" {
		t.Fatalf("答复的备注必须保留: %v", ans)
	}

	// 4) 参数写法：1 / true / yes 开，其余（缺省 / 0 / no / 乱写）= 完整形态
	for q, wantSlim := range map[string]bool{"slim=1": true, "slim=true": true, "slim=yes": true, "slim=": false, "slim=0": false, "slim=no": false, "slim=x": false} {
		_, has := byRef(e.call("GET", base+"?"+q, nil))["Q1"]["body"]
		if has == wantSlim {
			t.Fatalf("%s：正文存在 = %v，瘦身 = %v，两者应相反", q, has, wantSlim)
		}
	}

	// 5) 详情接口永远是全文（不受 slim 参数影响）；瘦身没有改库里的内容
	for _, path := range []string{base + "/Q1", base + "/Q1?slim=1"} {
		it := cfItem(t, e.call("GET", path, nil))
		if it["body"] != body || it["options"].([]any)[0].(map[string]any)["detail"] != "方案 A 的详细说明" {
			t.Fatalf("%s 必须给全文: %v", path, it)
		}
		if _, has := it["slim"]; has {
			t.Fatalf("详情不应带 slim: %v", it)
		}
	}
	if again := byRef(e.call("GET", base, nil)); again["Q1"]["body"] != body {
		t.Fatalf("瘦身不能改库里的内容")
	}

	// 6) 待确认区（board）不受 slim 影响
	board := e.call("GET", base+"/board?slim=1", nil)
	if got := entries(t, board, "items"); len(got) != 1 || got[0]["body"] != body {
		t.Fatalf("board 永远带全文: %s", board.Raw)
	}
}

// 瘦身与完整是两份不同的内容：ETag 必须不同，各自稳定、能 304，且瘦身形态更小。
func TestConfirmsRESTListSlimETag(t *testing.T) {
	e := newCfEnv(t)
	_, _, err := e.srv.store.CreateConfirmItem(context.Background(), store.ConfirmCreateInput{
		WorkflowID: cfWF, Title: "有正文", Body: strings.Repeat("正文", 300), Options: cfOptions(), Risk: "L1", CreatedBy: model.ConfirmCreatedByAgent,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res := e.call("POST", cfBase(cfWF)+"/Q1/answer", map[string]any{"options": []string{"a"}}); res.Code != http.StatusOK {
		t.Fatalf("答复: %d %s", res.Code, res.Raw)
	}
	fullURL := cfBase(cfWF) + "?status=answered"
	slimURL := fullURL + "&slim=1"
	fullHit := rawGet(e.srv, fullURL, e.auth...)
	slimHit := rawGet(e.srv, slimURL, e.auth...)
	fe, se := fullHit.Header().Get("ETag"), slimHit.Header().Get("ETag")
	if fe == "" || se == "" || fe == se {
		t.Fatalf("两种形态都应带 ETag 且互不相同: full=%q slim=%q", fe, se)
	}
	if slimHit.Body.Len() >= fullHit.Body.Len() {
		t.Fatalf("瘦身形态应更小: slim=%d full=%d", slimHit.Body.Len(), fullHit.Body.Len())
	}
	if again := rawGet(e.srv, slimURL, append([]string{"If-None-Match", se}, e.auth...)...); again.Code != http.StatusNotModified {
		t.Fatalf("瘦身形态内容没变时应 304: %d", again.Code)
	}
	if cross := rawGet(e.srv, slimURL, append([]string{"If-None-Match", fe}, e.auth...)...); cross.Code != http.StatusOK {
		t.Fatalf("完整形态的 ETag 不能满足瘦身形态的请求: %d", cross.Code)
	}
}
