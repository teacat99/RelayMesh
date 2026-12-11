package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func slimTestView() ConfirmItemView {
	return ConfirmItemView{
		Ref: "Q7", Title: "选哪个方案", Status: ConfirmStatusAnswered, Body: "很长的方案正文……",
		Options: []ConfirmOption{
			{ID: "a", Label: "方案 A", Detail: "A 的详细说明", Recommended: true},
			{ID: "b", Label: "方案 B", Detail: "B 的详细说明"},
		},
		Answer: &ConfirmAnswer{OptionIDs: []string{"a"}, Note: "同意", By: "human"},
	}
}

func TestConfirmItemViewSlimDropsBodyAndOptionDetailsButKeepsTheRest(t *testing.T) {
	v := slimTestView()
	v.Slim()
	if v.Body != "" {
		t.Fatalf("正文应清空: %q", v.Body)
	}
	if !v.Slimmed {
		t.Fatalf("省略了东西应置 Slimmed")
	}
	if len(v.Options) != 2 || v.Options[0].ID != "a" || v.Options[0].Label != "方案 A" || !v.Options[0].Recommended || v.Options[1].ID != "b" || v.Options[1].Label != "方案 B" {
		t.Fatalf("选项的 id / 标签 / 推荐标记必须保留（折叠行要用它们显示结局）: %+v", v.Options)
	}
	for _, o := range v.Options {
		if o.Detail != "" {
			t.Fatalf("选项说明应清空: %+v", o)
		}
	}
	if v.Title != "选哪个方案" || v.Status != ConfirmStatusAnswered || v.Answer == nil || v.Answer.Note != "同意" || len(v.Answer.OptionIDs) != 1 {
		t.Fatalf("标题 / 状态 / 答复必须原样保留: %+v", v)
	}
}

func TestConfirmItemViewSlimWithNothingToOmitIsNotMarked(t *testing.T) {
	v := ConfirmItemView{Ref: "Q1", Title: "t", Status: ConfirmStatusDismissed, Options: []ConfirmOption{{ID: "a", Label: "A"}}}
	v.Slim()
	if v.Slimmed {
		t.Fatalf("没有正文也没有选项说明时不应声称省略了东西: %+v", v)
	}
	var empty ConfirmItemView
	empty.Slim() // 空视图（Options 为 nil）也不能 panic
	if empty.Slimmed {
		t.Fatalf("空视图不应置 Slimmed")
	}
}

func TestConfirmItemViewSlimBodyOnlyOrDetailOnlyBothMark(t *testing.T) {
	bodyOnly := ConfirmItemView{Body: "正文", Options: []ConfirmOption{{ID: "a", Label: "A"}}}
	bodyOnly.Slim()
	detailOnly := ConfirmItemView{Options: []ConfirmOption{{ID: "a", Label: "A", Detail: "说明"}}}
	detailOnly.Slim()
	if !bodyOnly.Slimmed || !detailOnly.Slimmed {
		t.Fatalf("只有正文、或只有选项说明被省略，也要置 Slimmed: body=%v detail=%v", bodyOnly.Slimmed, detailOnly.Slimmed)
	}
}

func TestConfirmItemViewSlimIsIdempotent(t *testing.T) {
	v := slimTestView()
	v.Slim()
	once := v
	v.Slim()
	if !reflect.DeepEqual(v, once) || !v.Slimmed {
		t.Fatalf("瘦身两次应与一次相同且标记保留:\n一次: %+v\n两次: %+v", once, v)
	}
}

// 视图是调用方的副本：瘦身换掉选项切片而不是原地改，别的持有者（同一份选项）不被改动。
func TestConfirmItemViewSlimDoesNotMutateSharedOptions(t *testing.T) {
	shared := []ConfirmOption{{ID: "a", Label: "A", Detail: "说明 A"}}
	v := ConfirmItemView{Body: "正文", Options: shared}
	v.Slim()
	if shared[0].Detail != "说明 A" {
		t.Fatalf("共享的选项切片不应被原地修改: %+v", shared)
	}
}

func TestConfirmItemViewSlimMarkerInJSON(t *testing.T) {
	full := slimTestView()
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"slim"`) {
		t.Fatalf("完整形态不应出现 slim: %s", raw)
	}
	slim := slimTestView()
	slim.Slim()
	raw, err = json.Marshal(slim)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, `"slim":true`) || strings.Contains(s, `"body"`) || strings.Contains(s, `"detail"`) {
		t.Fatalf("瘦身形态应带 slim:true、不带 body / detail: %s", s)
	}
}
