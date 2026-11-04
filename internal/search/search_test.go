package search

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestIndexText(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"hello World", "hello world"},
		{"项目群", "项目 目群"},
		{"项", "项"},
		{"a项b", "a 项 b"},
		{"v2项目", "v2 项目"},
		{"项目v2", "项目 v2"},
		{"コンピューター", "コン ンピ ピュ ュー ータ ター"},
		{"日本語のテキスト", "日本 本語 語の のテ テキ キス スト"},
		{"项目 迁移", "项目 迁移"},
		{"archive_busy 项目群2", "archive busy 项目 目群 2"},
		{"项目，迁移。", "项目 迁移"},
		{"  A--B..C  ", "a b c"},
		{"ＡＢＣ１２３，ｘ", "abc123 x"},
		{"Привет МИР", "привет мир"},
		{"naïve café", "naïve café"},
		{"emoji 😀 ok", "emoji ok"},
		{"x\u200by", "x y"},
	}
	for _, c := range cases {
		if got := IndexText(c.in); got != c.want {
			t.Errorf("IndexText(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}

func TestIndexTextDoesNotBridgePunctuation(t *testing.T) {
	// 标点把汉字段断开：不能产生跨标点的二元组，否则「项目迁移」会错误地命中「项目，迁移」
	got := IndexText("项目，迁移")
	if strings.Contains(got, "目迁") {
		t.Errorf("产生了跨标点的二元组: %q", got)
	}
}

func TestIndexTextInvalidUTF8(t *testing.T) {
	got := IndexText("\xff项目\xfe")
	if !utf8.ValidString(got) {
		t.Fatalf("IndexText 输出必须是合法 UTF-8: %q", got)
	}
	if got != "项目" {
		t.Fatalf("非法字节应当作分隔符: %q", got)
	}
}

// 输出只含「ASCII 字母数字 / 非 ASCII 字符 / 单个空格」，这是 FTS5 ascii 分词器能按空格精确切开的前提。
func TestIndexTextOutputShape(t *testing.T) {
	inputs := []string{
		"The quick-brown_fox: 项目群的 v2.1.0 版本（含 “引号”）\n\ttab\u00a0nbsp\u3000全角空格",
		"\x00\x01控制字符\x7f", "a\u0301b", "٠١٢", "ǅ", "\U0001F600\u0378\ue000",
	}
	for _, in := range inputs {
		out := IndexText(in)
		if strings.Contains(out, "  ") || strings.HasPrefix(out, " ") || strings.HasSuffix(out, " ") {
			t.Errorf("IndexText(%q) = %q：应只有单个空格且首尾无空格", in, out)
		}
		for _, r := range out {
			if r < 0x80 && !(r == ' ' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z') {
				t.Errorf("IndexText(%q) = %q：含 ASCII 分隔符 %q", in, out, r)
			}
		}
	}
}

func TestIsCJK(t *testing.T) {
	for _, r := range "项目群日本語のテキストー々〇" {
		if !IsCJK(r) {
			t.Errorf("IsCJK(%q) 应为 true", r)
		}
	}
	for _, r := range "abcXYZ019_-.，。 한글é" {
		if IsCJK(r) {
			t.Errorf("IsCJK(%q) 应为 false", r)
		}
	}
}

func TestNewPlan(t *testing.T) {
	cases := []struct {
		raw       string
		match     string
		verify    []string
		terms     []string
		indexable bool
	}{
		{"", "", nil, nil, false},
		{"   ", "", nil, nil, false},
		{"，。！", "", nil, nil, false},
		{"😀", "", nil, nil, false},
		{"迁移", `"迁移"`, nil, []string{"迁移"}, true},
		{"项目群", `"项目" "目群"`, []string{"项目群"}, []string{"项目群"}, true},
		{"群", "", []string{"群"}, []string{"群"}, false},
		{"群 的", "", []string{"群", "的"}, []string{"群", "的"}, false},
		{"项目 群", `"项目"`, []string{"群"}, []string{"项目", "群"}, true},
		{"archive export", `"archive"* "export"*`, nil, []string{"archive", "export"}, true},
		{"ARCHIVE", `"archive"*`, nil, []string{"archive"}, true},
		{"go", `"go"`, nil, []string{"go"}, true},
		{"rm_archive_busy", `"rm" "archive"* "busy"*`, nil, []string{"rm", "archive", "busy"}, true},
		{"v2.1.0", `"v2" "1" "0"`, nil, []string{"v2", "1", "0"}, true},
		{"项目v2", `"项目" "v2"`, nil, []string{"项目", "v2"}, true},
		{"foo foo", `"foo"*`, nil, []string{"foo"}, true},
		{`foo"bar`, `"foo"* "bar"*`, nil, []string{"foo", "bar"}, true},
		{"AND OR NOT", `"and"* "or" "not"*`, nil, []string{"and", "or", "not"}, true},
		{"Café", `"café"*`, nil, []string{"café"}, true},
		{"ＡＢＣ", `"abc"*`, nil, []string{"abc"}, true},
		{"Привет", `"привет"*`, nil, []string{"привет"}, true},
	}
	for _, c := range cases {
		p := NewPlan(c.raw)
		if p.Match != c.match || p.Indexable != c.indexable ||
			!reflect.DeepEqual(nilIfEmpty(p.Verify), c.verify) || !reflect.DeepEqual(nilIfEmpty(p.Terms), c.terms) {
			t.Errorf("NewPlan(%q) = {Match:%q Verify:%q Terms:%q Indexable:%v}，期望 {%q %q %q %v}",
				c.raw, p.Match, p.Verify, p.Terms, p.Indexable, c.match, c.verify, c.terms, c.indexable)
		}
	}
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

func TestNewPlanLongCJKRunIsSampled(t *testing.T) {
	run := strings.Repeat("项目迁移归档导出", 5) // 40 个汉字
	p := NewPlan(run)
	if !p.Indexable {
		t.Fatal("长汉字片段应可走索引")
	}
	if got := strings.Count(p.Match, `"`) / 2; got > maxBigramsPerRun {
		t.Errorf("二元组数 %d 超过上限 %d", got, maxBigramsPerRun)
	}
	if len(p.Verify) != 1 || p.Verify[0] != run {
		t.Errorf("整段子串必须作为精确校验: %q", p.Verify)
	}
	// 首尾二元组必须在抽样里：它们决定了片段的两端
	if !strings.Contains(p.Match, `"项目"`) || !strings.Contains(p.Match, `"导出"`) {
		t.Errorf("抽样应含首尾二元组: %s", p.Match)
	}
}

func TestNewPlanCapsLengthAndTokens(t *testing.T) {
	p := NewPlan(strings.Repeat("abcdefgh ", 500))
	if !p.Indexable || strings.Count(p.Match, `"`)/2 > maxMatchTokens {
		t.Errorf("词条数应受 maxMatchTokens 约束: %q", p.Match)
	}
	var words []string
	for i := 0; i < 100; i++ {
		words = append(words, "word"+string(rune('a'+i%26))+string(rune('a'+(i/26)%26)))
	}
	p = NewPlan(strings.Join(words, " "))
	if got := strings.Count(p.Match, `"`) / 2; got > maxMatchTokens {
		t.Errorf("词条数 %d 超过上限 %d", got, maxMatchTokens)
	}
}

func TestPlanMatches(t *testing.T) {
	p := NewPlan("项目群 迁移")
	if p.Matches("这个项目管理 ... 目群 ... 迁移") {
		t.Error("二元组拼凑出来的假阳性必须被精确校验挡掉")
	}
	if !p.Matches("在【项目群】里讨论迁移") {
		t.Error("真正包含的文本应通过校验")
	}
	if !NewPlan("archive").Matches("whatever") {
		t.Error("没有精确子串要求时恒为 true")
	}
	if !NewPlan("群").Matches("某某群聊") || NewPlan("群").Matches("某某聊天") {
		t.Error("单字校验不对")
	}
}

func TestPlanMatchesAll(t *testing.T) {
	cases := []struct {
		query, text string
		want        bool
	}{
		// 英文：整词；三字符及以上带前缀；大小写与全角不敏感
		{"archive", "The Archive export", true},
		{"archiv", "The Archive export", true},
		{"arc", "rearchive", false},
		{"ar", "archive", false}, // 两个字符的词不带前缀：只匹配整词 "ar"
		{"ar", "an ar value", true},
		{"ＦＵＬＬ", "full width", true},
		{"rm_archive_busy", "rm archive busy", true}, // 下划线是分隔符，查询按词切开
		// 两个字的汉字片段：按子串（索引里是一个二元组，索引落后时靠这里兜底）
		{"归档", "导出归档文件", true},
		{"归档", "归 档", false},
		// 三字及以上：子串
		{"项目群", "在项目群里", true},
		{"项目群", "项目管理 目群", false},
		// 混合：所有要求都要满足
		{"归档 export", "归档 exports", true},
		{"归档 export", "归档 only", false},
		{"归档 export", "export only", false},
		// 没有要求时恒为 true（计划本身不可走索引的情况由调用方先判 Indexable）
		{"", "anything", true},
	}
	for _, c := range cases {
		if got := NewPlan(c.query).MatchesAll(c.text); got != c.want {
			t.Errorf("MatchesAll(%q, %q) = %v, want %v", c.query, c.text, got, c.want)
		}
	}
}

func TestFullMatch(t *testing.T) {
	p := NewPlan("项目群")
	expr, ok := p.FullMatch(nil)
	if !ok || expr != `{title body} : ("项目" "目群")` {
		t.Errorf("无范围: %q %v", expr, ok)
	}
	expr, ok = p.FullMatch([]string{"p12", "w9x"})
	if !ok || expr != `{title body} : ("项目" "目群") AND scope : ("p12" OR "w9x")` {
		t.Errorf("带范围: %q %v", expr, ok)
	}
	// 含非法字符的范围被丢弃，其余仍然有效
	expr, ok = p.FullMatch([]string{`p1" OR "x`, "p2"})
	if !ok || expr != `{title body} : ("项目" "目群") AND scope : ("p2")` {
		t.Errorf("非法范围应丢弃: %q %v", expr, ok)
	}
	// 给了范围但没有一个有效：必须失败闭合，不能退化成无范围
	if expr, ok = p.FullMatch([]string{"", "a-b", `x"y`}); ok || expr != "" {
		t.Errorf("没有有效范围必须返回 ok=false: %q %v", expr, ok)
	}
	if _, ok = NewPlan("群").FullMatch(nil); ok {
		t.Error("不可走索引的计划不应生成表达式")
	}
}

func TestSnippetEnglish(t *testing.T) {
	en := "Line one is about nothing.\n\nThe archive export tool writes a deterministic zip file with a manifest at the end of the archive stream. " +
		"After that comes a long tail of unrelated sentences so the window cannot reach the end of the text."
	got := Snippet(en, []string{"manifest"}, 60)
	if !strings.Contains(got, "manifest") || !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "…") {
		t.Errorf("英文片段应包含命中词且两端带省略号: %q", got)
	}
	if strings.ContainsAny(got, "\n\t") || strings.Contains(got, "  ") {
		t.Errorf("空白应折叠: %q", got)
	}
	// 片段的第一个词必须是原文里的完整词，不能是半个词
	first := strings.Fields(strings.Trim(got, "…"))[0]
	found := false
	for _, w := range strings.Fields(en) {
		if w == first {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("片段从词中间开始: %q（首词 %q）", got, first)
	}
}

func TestSnippetChineseAndFallbacks(t *testing.T) {
	zh := strings.Repeat("无关内容。", 40) + "这里讨论项目群迁移的方案。" + strings.Repeat("后续内容。", 40)
	got := Snippet(zh, []string{"迁移"}, 40)
	if !strings.Contains(got, "迁移") || !utf8.ValidString(got) {
		t.Errorf("中文片段应包含命中词且是合法 UTF-8: %q", got)
	}
	if n := utf8.RuneCountInString(got); n > 40+2 {
		t.Errorf("片段字符数 %d 超过宽度", n)
	}

	// 没有命中：取开头
	got = Snippet("开头的一句话。后面还有很多很多内容。", []string{"不存在"}, 8)
	if !strings.HasPrefix(got, "开头") || !strings.HasSuffix(got, "…") {
		t.Errorf("无命中应取开头: %q", got)
	}
	if Snippet("", []string{"x"}, 10) != "" {
		t.Error("空文本应返回空串")
	}
	// 大小写不敏感，且小写化会改变字节长度的字符（İ）不会让定位错位；全角英文也能定位
	got = Snippet("İstanbul güzel. Target Word here", []string{"target"}, 20)
	if !strings.Contains(got, "Target") {
		t.Errorf("大小写不敏感命中失败: %q", got)
	}
	got = Snippet("前缀文字很长很长很长很长很长很长很长很长很长很长。ＡＲＣＨＩＶＥ 在这里", []string{"archive"}, 24)
	if !strings.Contains(got, "ＡＲＣＨＩＶＥ") {
		t.Errorf("全角英文应能定位: %q", got)
	}
}

func TestFoldAndHasTerm(t *testing.T) {
	// Fold：全角转半角、转小写，字符个数不变；不做变音符号折叠
	for in, want := range map[string]string{
		"ＡＲＣＨＩＶＥ Export": "archive export",
		"归档导出 ABC":       "归档导出 abc",
		"café":           "café",
		"":               "",
	} {
		if got := Fold(in); got != want {
			t.Errorf("Fold(%q) = %q，要 %q", in, got, want)
		}
	}
	if utf8.RuneCountInString(Fold("İstanbul ＡＢＣ")) != utf8.RuneCountInString("İstanbul ＡＢＣ") {
		t.Error("Fold 必须逐字符一对一，不能改变字符个数")
	}

	cases := []struct {
		name  string
		text  string
		terms []string
		want  bool
	}{
		{"命中其一", "把归档列表导出成 CSV", []string{"不存在", "导出"}, true},
		{"一个都没命中", "把归档列表导出成 CSV", []string{"迁移", "项目群"}, false},
		{"大小写不敏感", "Export Tool", []string{"export"}, true},
		{"全角英文", "ＡＲＣＨＩＶＥ", []string{"archive"}, true},
		{"空文本", "", []string{"导出"}, false},
		{"没有词", "导出", nil, false},
		{"空串的词不算命中", "导出", []string{""}, false},
		{"空串的词不影响其它词", "导出", []string{"", "导出"}, true},
	}
	for _, c := range cases {
		if got := HasTerm(c.text, c.terms); got != c.want {
			t.Errorf("%s：HasTerm(%q, %q) = %v，要 %v", c.name, c.text, c.terms, got, c.want)
		}
	}
}
