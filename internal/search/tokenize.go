// Package search 是全文检索底座里「纯逻辑」的一层：把文本变成 SQLite FTS5 能正确索引的形式，
// 把用户输入的查询规划成 FTS5 的 MATCH 表达式，并在候选文本里定位命中位置、生成片段。
// 本包不碰数据库，所有函数都是纯函数，便于做表驱动测试与模糊测试；引擎（建表、增量维护、回填、查询）在 internal/store。
//
// 分词全部在 Go 这一侧完成，FTS5 只负责按空格切开并建倒排：
//   - 索引与查询走同一套规则（IndexText / NewPlan），所以查询里的词条与索引里的词条逐字节一致，
//     不会因为两边对「什么算词字符」的理解不同而漏检；
//   - FTS5 用 ascii 分词器：ASCII 字母数字是词字符，其余 ASCII 是分隔符，非 ASCII 字节一律是词字符。
//     我们送进去的文本已经把所有非词字符换成了空格，所以它不会再切出任何我们没预料的词；
//   - 不用 unicode61，是因为它自带的字符类别表停在很旧的 Unicode 版本，会把未分配或较新的符号当成字母，
//     Go 这边没法和它精确对齐，模糊测试几秒内就能找到「查询词被它切成短语」的输入。
//
// 汉字不靠空格分词：连续的汉字 / 假名展开成相邻二元组（「项目群」→「项目」「目群」），
// 查询时同样展开后做 AND，三字及以上的片段再用原文子串校验去掉二元组拼凑出的假阳性，
// 语义与原来的 LIKE 子串匹配一致。
package search

import (
	"strings"
	"unicode"
)

// SchemaVersion 是「索引文本约定」的版本号：归一化规则、列含义、DDL 任何一项变了就加一，
// 引擎据此判定旧索引作废并整库重建。
const SchemaVersion = 1

// IsCJK 报告 r 是否属于不靠空格分词的文字：汉字、平假名、片假名（含长音符 ー）。
// 韩文按空格分词，泰文等没有空格的文字不在范围内（按普通字母处理，只支持整词 / 前缀）。
func IsCJK(r rune) bool {
	if r < 0x2E80 {
		return false
	}
	if r == 0x30FC { // 长音符 ー：脚本属性是 Common，不在 unicode.Katakana 表里，但属于假名词的一部分
		return true
	}
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r)
}

// foldRune 做逐字符归一：全角 ASCII（！～）转半角，再转小写。
// 不做变音符号折叠：与原来的 LIKE 行为一致（「cafe」不匹配「café」）。
func foldRune(r rune) rune {
	if r < 0x80 {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}
	if r >= 0xFF01 && r <= 0xFF5E {
		return foldRune(r - 0xFEE0)
	}
	return unicode.ToLower(r)
}

// isWordRune 报告（已 foldRune 的）r 是否是非汉字的词字符：字母、数字、组合附加符号（跟着它的基字符走）。
// 空白、标点、符号、控制字符、私用区字符都是分隔符。
func isWordRune(r rune) bool {
	if r < 0x80 {
		return r >= '0' && r <= '9' || r >= 'a' && r <= 'z'
	}
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r)
}

// IndexText 把一段文本转成喂给 FTS5 的索引文本：所有词用单个空格隔开、统一小写，
// 汉字 / 假名连续段展开成相邻二元组，孤立的单个汉字原样保留，非词字符一律变成空格。
// 输出只用于喂给 FTS5，不会存储，也不会返回给用户。
func IndexText(s string) string {
	var b strings.Builder
	b.Grow(len(s) + len(s)/4)
	var prev rune
	runLen := 0
	sp := true // 输出当前是否以空格结尾（开头视为已有空格）
	space := func() {
		if !sp {
			b.WriteByte(' ')
			sp = true
		}
	}
	for _, r := range s {
		r = foldRune(r)
		if IsCJK(r) {
			if runLen == 0 {
				space()
			} else {
				b.WriteRune(prev)
				b.WriteRune(r)
				b.WriteByte(' ')
				sp = true
			}
			prev = r
			runLen++
			continue
		}
		if runLen == 1 {
			b.WriteRune(prev)
			b.WriteByte(' ')
			sp = true
		}
		runLen = 0
		if isWordRune(r) {
			b.WriteRune(r)
			sp = false
		} else {
			space()
		}
	}
	if runLen == 1 {
		b.WriteRune(prev)
	}
	return strings.TrimRight(b.String(), " ")
}
