package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestWorkItemSlimDropsDescriptionAndMarksIt(t *testing.T) {
	w := WorkItem{Title: "标题", Description: "这件事是什么、做到什么程度", Progress: "短进度", Conclusion: "短结论"}
	w.Slim()
	if w.Description != "" || !w.DescriptionOmitted {
		t.Fatalf("有说明的任务瘦身后应清空说明并置 DescriptionOmitted: %+v", w)
	}
	if w.Title != "标题" || w.Progress != "短进度" || w.Conclusion != "短结论" {
		t.Fatalf("标题与没超长的进度 / 结论必须原样保留: %+v", w)
	}
	if w.ProgressTruncated || w.ConclusionTruncated {
		t.Fatalf("没超长的进度 / 结论不应带截短标记: %+v", w)
	}
}

func TestWorkItemSlimEmptyDescriptionIsNotMarked(t *testing.T) {
	w := WorkItem{Title: "没写说明"}
	w.Slim()
	if w.DescriptionOmitted {
		t.Fatalf("本来就没有说明时不应声称「说明被省略了」: %+v", w)
	}
}

func TestWorkItemSlimClipsLongProgressAndConclusionByRunes(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		wantCut  bool
		wantRune int
	}{
		{"恰好 140 字不截", strings.Repeat("甲", WorkItemSlimTextRunes), false, WorkItemSlimTextRunes},
		{"141 字截到 140 字加省略号", strings.Repeat("甲", WorkItemSlimTextRunes+1), true, WorkItemSlimTextRunes + 1},
		{"长得多的中文", strings.Repeat("乙", 480), true, WorkItemSlimTextRunes + 1},
		{"英文 200 字符", strings.Repeat("a", 200), true, WorkItemSlimTextRunes + 1},
		{"中英混排", strings.Repeat("a乙", 150), true, WorkItemSlimTextRunes + 1},
		{"字节数超过 140 但字数没超（100 个汉字 = 300 字节）", strings.Repeat("丙", 100), false, 100},
		{"空串", "", false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := WorkItem{Progress: tc.in, Conclusion: tc.in}
			w.Slim()
			for _, got := range []struct {
				field string
				text  string
				cut   bool
			}{{"progress", w.Progress, w.ProgressTruncated}, {"conclusion", w.Conclusion, w.ConclusionTruncated}} {
				if got.cut != tc.wantCut {
					t.Fatalf("%s 截短标记 = %v，期望 %v", got.field, got.cut, tc.wantCut)
				}
				if !utf8.ValidString(got.text) {
					t.Fatalf("%s 截断后必须仍是合法 UTF-8（不能切在字中间）: %q", got.field, got.text)
				}
				if n := utf8.RuneCountInString(got.text); n != tc.wantRune {
					t.Fatalf("%s 字数 = %d，期望 %d", got.field, n, tc.wantRune)
				}
				if tc.wantCut {
					if !strings.HasSuffix(got.text, "…") {
						t.Fatalf("%s 被截断后应以省略号结尾: %q", got.field, got.text)
					}
					if !strings.HasPrefix(tc.in, strings.TrimSuffix(got.text, "…")) {
						t.Fatalf("%s 截断后的前缀必须是原文开头", got.field)
					}
				} else if got.text != tc.in {
					t.Fatalf("%s 没超长时必须逐字保留: %q", got.field, got.text)
				}
			}
		})
	}
}

func TestWorkItemSlimIsIdempotent(t *testing.T) {
	w := WorkItem{Description: "说明", Progress: strings.Repeat("进", 300), Conclusion: strings.Repeat("结", 200)}
	w.Slim()
	once := w
	w.Slim()
	if !reflect.DeepEqual(w, once) {
		t.Fatalf("瘦身两次应与一次完全相同（含标记）:\n一次: %+v\n两次: %+v", once, w)
	}
	if !w.DescriptionOmitted || !w.ProgressTruncated || !w.ConclusionTruncated {
		t.Fatalf("再次瘦身不能把已有标记清掉: %+v", w)
	}
}

// 完整形态的响应里三个标记一律不出现（与以前逐字节一致）；瘦身形态里只出现真的发生了的那几个。
func TestWorkItemSlimMarkersInJSON(t *testing.T) {
	full := WorkItem{Title: "t", Description: "d", Progress: strings.Repeat("进", 300)}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"description_omitted", "progress_truncated", "conclusion_truncated"} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("完整形态不应出现 %s: %s", key, raw)
		}
	}
	slim := full
	slim.Slim()
	raw, err = json.Marshal(slim)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, `"description_omitted":true`) || !strings.Contains(s, `"progress_truncated":true`) {
		t.Fatalf("瘦身形态应带 description_omitted / progress_truncated: %s", s)
	}
	if strings.Contains(s, "conclusion_truncated") {
		t.Fatalf("没截过的结论不应带标记: %s", s)
	}
	if !strings.Contains(s, `"description":""`) {
		t.Fatalf("description 字段仍应在（空串），旧客户端按空串判断: %s", s)
	}
}

// 瘦身只改响应副本：拷贝一份瘦身，不影响原来那一份（保证「拿库里读出的那份去瘦身」之外的持有者不被改动）。
func TestWorkItemSlimOnlyAffectsTheReceiver(t *testing.T) {
	orig := WorkItem{Description: "说明", Progress: strings.Repeat("进", 300)}
	cp := orig
	cp.Slim()
	if orig.Description != "说明" || utf8.RuneCountInString(orig.Progress) != 300 || orig.DescriptionOmitted || orig.ProgressTruncated {
		t.Fatalf("值拷贝上的瘦身不应影响原对象: %+v", orig)
	}
}

func TestClipRunesInvalidUTF8DoesNotPanic(t *testing.T) {
	bad := strings.Repeat("\xff", 300)
	got, cut := clipRunes(bad, 140)
	if !cut {
		t.Fatalf("300 个非法字节每个按 1 个字算，应被截断")
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("应以省略号结尾: %q", got)
	}
}
