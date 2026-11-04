package model

import (
	"encoding/json"
	"testing"
	"time"
)

// 相关线索（#303 D）的存取形状与合并规则。

func hintOf(kind, raw string, score float64) Hint {
	return Hint{Kind: kind, Ref: "r" + raw, RawRef: raw, Title: "标题" + raw, At: time.Date(2026, 11, 2, 14, 20, 0, 0, time.UTC), Score: score}
}

func TestHintsValueIsNullWhenEmpty(t *testing.T) {
	for _, h := range []Hints{nil, {}} {
		v, err := h.Value()
		if err != nil || v != nil {
			t.Fatalf("没有线索应存 NULL（不是 \"[]\"）：%v %v", v, err)
		}
	}
}

func TestHintsRoundTrip(t *testing.T) {
	in := Hints{hintOf("doc", "12", 0.81), hintOf("task", "7", 0.64)}
	v, err := in.Value()
	if err != nil {
		t.Fatal(err)
	}
	b, ok := v.([]byte)
	if !ok {
		t.Fatalf("应存成 JSON 字节：%T", v)
	}
	var out Hints
	if err := out.Scan(b); err != nil || len(out) != 2 || out[0] != in[0] || out[1] != in[1] {
		t.Fatalf("读回应与写入一致：%+v %v", out, err)
	}
	var viaString Hints
	if err := viaString.Scan(string(b)); err != nil || len(viaString) != 2 {
		t.Fatalf("字符串形式也要能读：%+v %v", viaString, err)
	}
}

func TestHintsScanToleratesNullEmptyAndGarbage(t *testing.T) {
	for name, in := range map[string]interface{}{"nil": nil, "空串": "", "空字节": []byte{}, "空数组": "[]", "坏 JSON": "{not json", "整数": "123"} {
		h := Hints{hintOf("doc", "1", 0.7)}
		if err := h.Scan(in); err != nil || len(h) != 0 {
			t.Fatalf("%s：应读成没有线索而不是报错或留着旧值：%+v %v", name, h, err)
		}
	}
	var h Hints
	if err := h.Scan(42); err == nil {
		t.Fatal("类型不对应当报错")
	}
}

func TestHintsJSONOmitsEmptyOnOwners(t *testing.T) {
	b, err := json.Marshal(FeedbackSession{ID: "sess-x"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if _, has := m["reply_hints"]; has {
		t.Fatalf("没有线索时会话里不该有 reply_hints 字段：%s", b)
	}
	if _, has := m["reply_hints_at"]; has {
		t.Fatalf("没有线索时会话里不该有 reply_hints_at 字段：%s", b)
	}
	b, _ = json.Marshal(QueuedFeedback{ID: 1})
	m = nil
	_ = json.Unmarshal(b, &m)
	if _, has := m["hints"]; has {
		t.Fatalf("没有线索时追加里不该有 hints 字段：%s", b)
	}
}

func TestMergeHints(t *testing.T) {
	a := Hints{hintOf("doc", "1", 0.70), hintOf("task", "2", 0.90)}
	b := Hints{hintOf("doc", "1", 0.85), hintOf("session", "3", 0.60), hintOf("task", "4", 0.60)}

	got := MergeHints(0, a, b)
	if len(got) != 4 {
		t.Fatalf("同一条（类型 + 库内引用）只算一条：%+v", got)
	}
	if got[0].RawRef != "2" || got[1].RawRef != "1" || got[1].Score != 0.85 {
		t.Fatalf("按相似度从高到低，重复的留分高那份：%+v", got)
	}
	if got[2].RawRef != "3" || got[3].RawRef != "4" {
		t.Fatalf("分数相同保持先来后到：%+v", got)
	}
	if capped := MergeHints(2, a, b); len(capped) != 2 || capped[0].RawRef != "2" || capped[1].RawRef != "1" {
		t.Fatalf("按 max 截断：%+v", capped)
	}
	// 同一个库内引用但类型不同，是两条
	if got := MergeHints(0, Hints{hintOf("doc", "5", 0.7)}, Hints{hintOf("task", "5", 0.7)}); len(got) != 2 {
		t.Fatalf("类型不同不算重复：%+v", got)
	}
	// 不改入参
	if a[0].Score != 0.70 || b[0].Score != 0.85 || len(a) != 2 {
		t.Fatalf("不能改入参：%+v %+v", a, b)
	}
	if MergeHints(3) != nil || MergeHints(3, nil, Hints{}) != nil {
		t.Fatal("全空应返回 nil")
	}
}
