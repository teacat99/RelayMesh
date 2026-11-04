package search

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// DefaultSnippetWidth 是片段默认宽度（字符数）。
const DefaultSnippetWidth = 160

// Fold 把文本归一成检索用的形式：全角 ASCII 转半角，再转小写（与索引和查询用的是同一套逐字符归一，字符个数不变）。
func Fold(s string) string { return strings.Map(foldRune, s) }

// HasTerm 报告 text 里是否含有 terms 中的任意一个。text 先按 Fold 归一，terms 要求已是归一后的（NewPlan 产出的 Terms 就是）；
// 空串的词不算命中，terms 为空一律为 false。页面搜索用它在几栏文字里挑出「第一个带命中的栏」来取片段。
func HasTerm(text string, terms []string) bool {
	if text == "" {
		return false
	}
	lower := Fold(text)
	for _, t := range terms {
		if t != "" && strings.Contains(lower, t) {
			return true
		}
	}
	return false
}

// Snippet 在 text 里找到 terms 中最靠前的命中位置，取其附近约 width 个字符作为片段；
// 没有命中就取开头。连续空白折叠成一个空格，被截断的一侧加省略号，不会把一个英文词从中间截开。
// terms 要求已是小写（NewPlan 产出的 Terms 就是）。
func Snippet(text string, terms []string, width int) string {
	if width <= 0 {
		width = DefaultSnippetWidth
	}
	if text == "" {
		return ""
	}
	lower := strings.Map(foldRune, text)
	best := -1
	for _, t := range terms {
		if t == "" {
			continue
		}
		if idx := strings.Index(lower, t); idx >= 0 && (best < 0 || idx < best) {
			best = idx
		}
	}
	runes := []rune(text)
	center := 0
	if best >= 0 {
		// foldRune 逐字符一对一映射，字符个数不变，所以可以用归一串里的字符序号直接定位原文
		center = utf8.RuneCountInString(lower[:best])
	}
	start := center - width/4
	if start < 0 {
		start = 0
	}
	// 不从英文词中间开始：最多回退 12 个字符到词首
	for k := 0; k < 12 && start > 0 && start < len(runes) &&
		!IsCJK(runes[start]) && isWordRune(foldRune(runes[start-1])) && isWordRune(foldRune(runes[start])); k++ {
		start--
	}
	end := start + width
	if end > len(runes) {
		end = len(runes)
	}
	var b strings.Builder
	if start > 0 {
		b.WriteString("…")
	}
	pendingSpace := false
	wrote := false
	for _, r := range runes[start:end] {
		if unicode.IsSpace(r) {
			pendingSpace = wrote
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
		wrote = true
	}
	if end < len(runes) {
		b.WriteString("…")
	}
	return b.String()
}
