package search

import (
	"strings"
	"unicode/utf8"
)

const (
	// maxQueryRunes 是参与规划的查询字符数上限，超出部分直接丢弃（粘贴整段文字当查询时不至于生成巨型表达式）。
	maxQueryRunes = 256
	// maxMatchTokens 是一个查询最多生成的 FTS5 词条数；超出的词条不再约束（结果只会多、不会少，由精确校验兜底）。
	maxMatchTokens = 40
	// maxBigramsPerRun 是长汉字片段最多取的二元组数；其余靠整段子串校验保证正确。
	maxBigramsPerRun = 8
	// prefixMinRunes 是启用前缀匹配的最短词长：一两个字母的前缀会命中几乎整个词表，又慢又没有意义。
	prefixMinRunes = 3
)

// Plan 是把一条用户查询翻译成「FTS5 候选 + 原文校验」两步之后的结果。
//
// 匹配语义（与此前逐表 LIKE 的差别见 docs/search.md）：
//   - 查询按词切开，所有词都要命中（AND），没有顺序要求；
//   - 汉字 / 假名片段按子串匹配（与 LIKE 一致）：两个字走一个二元组，三个字及以上走二元组 AND 加原文子串校验；
//   - 单个汉字无法走索引（索引里只有二元组）；整条查询只剩单字时 Indexable 为 false，由调用方走原来的 LIKE；
//   - 英文 / 数字按整词匹配，三个字符及以上的词自动带前缀（「archiv」能找到「archive」），不再匹配词中间的片段；
//   - 大小写不敏感，全角英文数字等同半角；不折叠变音符号。
type Plan struct {
	// Match 是 FTS5 的词条表达式（空格拼接 = AND），不含列过滤；Indexable 为 false 时为空。
	Match string
	// Verify 是候选文本必须包含的精确子串（已归一）：三字及以上的汉字片段、单个汉字。
	Verify []string
	// Terms 是归一后的查询词（汉字片段保持原样），用于定位片段与高亮。
	Terms []string
	// Words 是查询里的英文 / 数字词（已归一）及是否按前缀匹配；MatchesAll 用它对原文做整词校验。
	Words []Word
	// Indexable 报告这条查询能否走全文索引。
	Indexable bool

	// pairs 是两个字的汉字片段：索引里它就是一个二元组，不需要 Verify；但索引可能落后于原文，所以 MatchesAll 仍按子串再核一遍。
	pairs []string
}

// Word 是一个英文 / 数字查询词。Prefix 为 true 表示它按前缀匹配（三个字符及以上，见 prefixMinRunes）。
type Word struct {
	Text   string
	Prefix bool
}

// NewPlan 规划一条查询。raw 为空、只有标点或只有单个汉字时返回 Indexable 为 false 的计划。
func NewPlan(raw string) Plan {
	rs := []rune(strings.TrimSpace(raw))
	if len(rs) > maxQueryRunes {
		rs = rs[:maxQueryRunes]
	}
	for i, r := range rs {
		rs[i] = foldRune(r)
	}
	var (
		p     Plan
		parts []string
		seen  = map[string]bool{}
		seenT = map[string]bool{}
		seenV = map[string]bool{}
	)
	addPart := func(expr string) {
		if len(parts) >= maxMatchTokens || seen[expr] {
			return
		}
		seen[expr] = true
		parts = append(parts, expr)
	}
	addTerm := func(t string) {
		if !seenT[t] {
			seenT[t] = true
			p.Terms = append(p.Terms, t)
		}
	}
	addVerify := func(v string) {
		if !seenV[v] {
			seenV[v] = true
			p.Verify = append(p.Verify, v)
		}
	}
	for i := 0; i < len(rs); {
		r := rs[i]
		switch {
		case IsCJK(r):
			j := i
			for j < len(rs) && IsCJK(rs[j]) {
				j++
			}
			run := rs[i:j]
			addTerm(string(run))
			switch {
			case len(run) == 1:
				addVerify(string(run))
			case len(run) == 2:
				addPart(quoteToken(string(run)))
				p.pairs = append(p.pairs, string(run))
			default:
				for _, bg := range sampleBigrams(run, maxBigramsPerRun) {
					addPart(quoteToken(bg))
				}
				addVerify(string(run))
			}
			i = j
		case isWordRune(r):
			j := i
			for j < len(rs) && !IsCJK(rs[j]) && isWordRune(rs[j]) {
				j++
			}
			tok := string(rs[i:j])
			addTerm(tok)
			expr := quoteToken(tok)
			prefix := utf8.RuneCountInString(tok) >= prefixMinRunes
			if prefix {
				expr += "*"
			}
			addPart(expr)
			p.Words = append(p.Words, Word{Text: tok, Prefix: prefix})
			i = j
		default:
			i++
		}
	}
	if len(parts) > 0 {
		p.Indexable = true
		p.Match = strings.Join(parts, " ")
	}
	return p
}

// sampleBigrams 取汉字片段的相邻二元组；超过 max 个时均匀抽取（含首尾），其余由整段子串校验保证。
func sampleBigrams(run []rune, max int) []string {
	n := len(run) - 1
	if n <= 0 {
		return nil
	}
	if n <= max {
		out := make([]string, n)
		for i := 0; i < n; i++ {
			out[i] = string(run[i : i+2])
		}
		return out
	}
	out := make([]string, 0, max)
	last := -1
	for k := 0; k < max; k++ {
		i := k * (n - 1) / (max - 1)
		if i == last {
			continue
		}
		last = i
		out = append(out, string(run[i:i+2]))
	}
	return out
}

// quoteToken 把一个词条写成 FTS5 的字符串字面量。词条只含字母 / 数字 / 汉字，不会出现双引号，
// 这里仍按 FTS5 规则把双引号翻倍，保证任何输入都不会逃出引号。
func quoteToken(tok string) string {
	return `"` + strings.ReplaceAll(tok, `"`, `""`) + `"`
}

// Matches 报告 text 是否满足计划里所有的精确子串要求（按索引同样的规则归一后比较）。没有要求时恒为 true。
func (p Plan) Matches(text string) bool {
	if len(p.Verify) == 0 {
		return true
	}
	norm := strings.Map(foldRune, text)
	for _, v := range p.Verify {
		if !strings.Contains(norm, v) {
			return false
		}
	}
	return true
}

// MatchesAll 对原文做完整的精确校验：汉字片段按子串、英文 / 数字词按整词（三个字符及以上按前缀），所有要求都要满足。
// 引擎在把候选交给用户之前用它核对「现在的原文」——索引可能落后于原文（刚改完还没来得及重建索引、或索引里留着旧文本），
// 所以不能只信 FTS 的命中。校验规则与 IndexText 的切词规则一致，因此对已索引的最新文本，FTS 命中的一定也通过这里。
func (p Plan) MatchesAll(text string) bool {
	norm := strings.Map(foldRune, text)
	for _, v := range p.Verify {
		if !strings.Contains(norm, v) {
			return false
		}
	}
	for _, v := range p.pairs {
		if !strings.Contains(norm, v) {
			return false
		}
	}
	if len(p.Words) == 0 {
		return true
	}
	toks := strings.FieldsFunc(norm, func(r rune) bool { return IsCJK(r) || !isWordRune(r) })
	for _, w := range p.Words {
		found := false
		for _, t := range toks {
			if t == w.Text || (w.Prefix && strings.HasPrefix(t, w.Text)) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// FullMatch 生成完整的 MATCH 表达式：内容词条在 title / body 两列里找，
// scopes 非空时再加上 scope 列的范围过滤。等价于 MatchExpr(scopes, false)。
func (p Plan) FullMatch(scopes []string) (expr string, ok bool) {
	return p.MatchExpr(scopes, false)
}

// MatchExpr 生成完整的 MATCH 表达式。titleOnly 为 true 时内容词条只在 title 列里找
// （引擎用它先取标题命中的候选，排在只有正文命中的前面）。
// scope 词条是引擎生成的不透明字母数字串；含有其它字符的范围一律丢弃
// （不做「清洗后凑合用」，清洗可能撞上另一个范围的词条）。
//
// 返回 ok 为 false 有两种情况，调用方要分开处理：计划本身不可走索引（Indexable 为 false，走旧的 LIKE 路径）；
// 或者给了范围但没有一个有效（必须按「没有结果」处理，绝不能去掉范围过滤——那会越权）。
func (p Plan) MatchExpr(scopes []string, titleOnly bool) (expr string, ok bool) {
	return p.MatchExprIn("", len(scopes) > 0, scopes, titleOnly)
}

// MatchExprIn 在 MatchExpr 的基础上多一层「类型」限定：kindToken 非空时，scope 列必须含这个词条（引擎给每个条目都写了它的类型词条）；
// restrict 为 true 时，scope 列还必须含 scopes 里的任一词条。
// 两层是 AND 关系，所以「某个类型 × 某几个主人」一次查询就能表达；restrict 为 true 而 scopes 里没有一个有效词条时失败闭合（ok 为 false，
// 调用方按「没有结果」处理，不能去掉限定）。kindToken 不是合法词条同样失败闭合。
func (p Plan) MatchExprIn(kindToken string, restrict bool, scopes []string, titleOnly bool) (expr string, ok bool) {
	if !p.Indexable {
		return "", false
	}
	cols := "{title body}"
	if titleOnly {
		cols = "{title}"
	}
	expr = cols + " : (" + p.Match + ")"
	if kindToken != "" {
		if !validScope(kindToken) {
			return "", false
		}
		expr += " AND scope : (" + quoteToken(kindToken) + ")"
	}
	if !restrict {
		return expr, true
	}
	var sc []string
	for _, s := range scopes {
		if validScope(s) {
			sc = append(sc, quoteToken(s))
		}
	}
	if len(sc) == 0 {
		return "", false
	}
	return expr + " AND scope : (" + strings.Join(sc, " OR ") + ")", true
}

// ScopePart 是 MatchExprUnion 的一个分量：「这个类型的内容，在这些主人名下可见」。
type ScopePart struct {
	// KindToken 是类型词条（必填）。
	KindToken string
	// Restrict 为 true 时，内容还必须属于 Owners 里的任一主人词条；为 false 时这个类型不限主人。
	Restrict bool
	Owners   []string
}

// MatchExprUnion 是 MatchExprIn 的多类型版本：一次查询同时覆盖若干个类型，各类型可以有各自的主人范围。
// 各分量之间是 OR，每个分量内部是「类型 AND 任一主人」，整体再与检索词 AND——这样所有类型的候选落在同一条按 rowid 排序的结果流里，
// 调用方不用再各类型分别扫描、事后再合并。
//
// filter 为 false 时不加任何 scope 限定（调用方确认「所有类型都在查，而且都不限主人」，这是最常见也最便宜的情形）。
// 失败闭合：词条不合法、或限定了主人却没有一个有效词条的分量整个丢掉（它本来就不可能命中）；没有分量留下时 ok 为 false，
// 调用方按「没有结果」处理，不能去掉限定。
func (p Plan) MatchExprUnion(parts []ScopePart, filter bool, titleOnly bool) (expr string, ok bool) {
	if !p.Indexable {
		return "", false
	}
	cols := "{title body}"
	if titleOnly {
		cols = "{title}"
	}
	expr = cols + " : (" + p.Match + ")"
	if !filter {
		return expr, true
	}
	var alts []string
	for _, part := range parts {
		if !validScope(part.KindToken) {
			continue
		}
		clause := quoteToken(part.KindToken)
		if part.Restrict {
			var owners []string
			for _, o := range part.Owners {
				if validScope(o) {
					owners = append(owners, quoteToken(o))
				}
			}
			if len(owners) == 0 {
				continue
			}
			clause = "(" + clause + " AND (" + strings.Join(owners, " OR ") + "))"
		}
		alts = append(alts, clause)
	}
	if len(alts) == 0 {
		return "", false
	}
	return expr + " AND scope : (" + strings.Join(alts, " OR ") + ")", true
}

func validScope(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}
