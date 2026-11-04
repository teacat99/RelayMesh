package guiwake

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

func jsonKeysOf(t *testing.T) []string {
	t.Helper()
	var keys []string
	rt := reflect.TypeOf(Selectors{})
	for i := 0; i < rt.NumField(); i++ {
		tag := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		if tag == "" || tag == "-" {
			t.Fatalf("字段 %s 没有 json 标签：覆盖键与字段名必须一一对应", rt.Field(i).Name)
		}
		keys = append(keys, tag)
	}
	sort.Strings(keys)
	return keys
}

func TestDefaultSelectors_EveryFieldIsFilled(t *testing.T) {
	rv := reflect.ValueOf(DefaultSelectors())
	for i := 0; i < rv.NumField(); i++ {
		if rv.Field(i).String() == "" {
			t.Errorf("默认选择器的 %s 是空的：空值会让页面里的脚本匹配到一切或什么都匹配不到", rv.Type().Field(i).Name)
		}
	}
	if DefaultSelectors().Version != SelectorsVersion {
		t.Fatal("默认表的版本标识应该就是 SelectorsVersion")
	}
}

func TestSelectorKeys_AreExactlyTheJSONFields(t *testing.T) {
	got := selectorKeys()
	sort.Strings(got)
	if want := jsonKeysOf(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("可覆盖的键 %v 与结构体字段 %v 不一致", got, want)
	}
}

func TestCSSKeys_AreKnownKeysWithDefaults(t *testing.T) {
	known := map[string]bool{}
	for _, k := range selectorKeys() {
		known[k] = true
	}
	seen := map[string]bool{}
	for _, k := range cssKeys {
		if !known[k] {
			t.Errorf("cssKeys 里的 %q 不是 Selectors 的字段", k)
		}
		if seen[k] {
			t.Errorf("cssKeys 里的 %q 重复", k)
		}
		seen[k] = true
	}
	// 文案类字段（不是 CSS）不应混进来，否则页面会把「Send message」当选择器去试
	for _, k := range []string{"version", "rowIdAttr", "repoAttr", "stateRunning", "stateDone", "submitSend", "submitStop", "submitActive", "selectedAttr", "selectedValue", "shellIdAttr", "editorIdAttr"} {
		if seen[k] {
			t.Errorf("cssKeys 里不应该有非 CSS 字段 %q", k)
		}
	}
}

func TestWithOverrides_AppliesOnlyWhatWasGiven(t *testing.T) {
	base := DefaultSelectors()
	got, err := base.WithOverrides(map[string]string{"newAgent": `button[aria-label="新建"]`, "stateDone": "已完成"})
	if err != nil {
		t.Fatal(err)
	}
	if got.NewAgent != `button[aria-label="新建"]` || got.StateDone != "已完成" {
		t.Fatalf("覆盖没有生效：%+v", got)
	}
	want := base
	want.NewAgent, want.StateDone = got.NewAgent, got.StateDone
	if got != want {
		t.Fatalf("没有被覆盖的项不应该变化：\n got=%+v\nwant=%+v", got, want)
	}
	if base != DefaultSelectors() {
		t.Fatal("WithOverrides 不应该改动接收者本身")
	}
}

func TestWithOverrides_NilAndEmptyAreNoOps(t *testing.T) {
	base := DefaultSelectors()
	for _, o := range []map[string]string{nil, {}} {
		got, err := base.WithOverrides(o)
		if err != nil || got != base {
			t.Fatalf("空覆盖应当原样返回：%+v %v", got, err)
		}
	}
}

func TestWithOverrides_Rejections(t *testing.T) {
	cases := map[string]map[string]string{
		"未知键":      {"nope": "x"},
		"键名大小写不对":  {"NewAgent": "x"},
		"空值":       {"row": ""},
		"超过上限":     {"row": strings.Repeat("a", maxSelectorBytes+1)},
		"换行":       {"row": "a\nb"},
		"制表符":      {"row": "a\tb"},
		"NUL":      {"row": "a\x00b"},
		"非法 UTF-8": {"row": "a\xffb"},
		"一个坏值带着好值": {"newAgent": "button", "row": ""},
	}
	for name, o := range cases {
		t.Run(name, func(t *testing.T) {
			if got, err := DefaultSelectors().WithOverrides(o); err == nil {
				t.Fatalf("应该被拒绝，却得到 %+v", got)
			}
		})
	}
}

func TestWithOverrides_ExactlyAtTheLimitIsAccepted(t *testing.T) {
	v := strings.Repeat("a", maxSelectorBytes)
	got, err := DefaultSelectors().WithOverrides(map[string]string{"row": v})
	if err != nil || got.Row != v {
		t.Fatalf("恰好 %d 字节应当被接受：%v", maxSelectorBytes, err)
	}
	// 多字节字符按字节计：100 个汉字 = 300 字节，刚好；101 个超限
	if _, err := DefaultSelectors().WithOverrides(map[string]string{"stateDone": strings.Repeat("完", 100)}); err != nil {
		t.Fatalf("300 字节的汉字应当被接受：%v", err)
	}
	if _, err := DefaultSelectors().WithOverrides(map[string]string{"stateDone": strings.Repeat("完", 101)}); err == nil {
		t.Fatal("303 字节应当被拒绝")
	}
}
