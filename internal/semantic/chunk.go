package semantic

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

// chunkerVersion 混进文本哈希：切块规则以后改了，旧条目的哈希自然对不上，会被重新切块
// （块哈希相同的向量仍然复用，不会白花 token）。
const chunkerVersion = "c1"

// Params 是切块参数。
type Params struct {
	TargetTokens  int // 每块正文的目标估算 token 数（约 350 ≈ 500 个汉字）
	OverlapTokens int // 相邻块重叠的估算 token 数（约 15%）
	MaxChunks     int // 一个条目最多切多少块；超出的部分不嵌入（Truncated）
	MinRunes      int // 去掉空白与隐去标记后，标题 + 正文少于这么多个字符的条目不嵌入（Skipped）
	TitleMaxRunes int // 标题行最长字符数
}

// EntryMaxChunks 是一个条目最多嵌入多少块（单条上限）：600 块 ≈ 21 万 token ≈ 25 万个汉字，
// 覆盖绝大多数长文档与长对话段；超出的部分不嵌入（关键词检索不受影响，它走全文索引，单条上限是 1 MiB）。
//
// 提高这个上限**不改** chunkerVersion：文本哈希（含 chunkerVersion）只取决于清洗后的文本，与块数上限无关，
// 查询时的回源校验（V4）比的就是它；改了版本号会让库里的每一个命中都被当成「内容变了」丢掉。
// 切块是顺序的（第 i 块只取决于它前面的内容），所以上限变高时前面的块与块哈希一字不变，向量照旧复用，
// 只有新增的后半部分要发出去嵌入。
const EntryMaxChunks = 600

// LegacyEntryMaxChunks 是单条上限提高之前写入的条目所用的上限；库里 chunk_cap = 0 的条目按它算。
const LegacyEntryMaxChunks = 200

// DefaultParams 是线上用的参数。运行期间只读：嵌入流水线与查询时的回源校验共用它（V4），测试要改上限时
// 必须在创建控制器之前改、停掉控制器之后再还原。
var DefaultParams = Params{TargetTokens: 350, OverlapTokens: 50, MaxChunks: EntryMaxChunks, MinRunes: 20, TitleMaxRunes: 200}

// Chunk 是一块要嵌入的文本。
type Chunk struct {
	Seq    int
	Text   string // 要嵌入的文本：标题行 + 块正文
	Hash   string // Text 的哈希（32 个十六进制字符）
	Tokens int    // 估算 token 数（含标题）
	// First / Last 是这一块覆盖的源行下标（含）。群消息段里一行就是一条消息，靠它把块映射回消息。
	First, Last int
}

// Built 是一个条目切块的结果。
type Built struct {
	Chunks    []Chunk
	Truncated bool   // 超过 MaxChunks，后面的内容没有嵌入
	Skipped   bool   // 内容太短或几乎全是隐去内容：不嵌入、不外发
	TextHash  string // 归一化并隐去凭据后的「标题 + 正文」的哈希（含切块规则版本）
}

// Normalize：换行统一、去控制字符与零宽字符、行尾空白、连续空行折成一个、首尾空白。纯函数、幂等。
func Normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\r':
			if i+1 < len(rs) && rs[i+1] == '\n' {
				continue
			}
			b.WriteByte('\n')
		case r == '\n':
			b.WriteByte('\n')
		case r == '\t':
			b.WriteByte(' ')
		case r == utf8.RuneError, unicode.IsControl(r):
			// 丢弃：非法编码与控制字符
		case r == '\u200b', r == '\u200c', r == '\u200d', r == '\u2060', r == '\ufeff':
			// 丢弃：零宽字符
		default:
			b.WriteRune(r)
		}
	}
	lines := strings.Split(b.String(), "\n")
	out := make([]string, 0, len(lines))
	blank := false
	for _, ln := range lines {
		ln = strings.TrimRight(ln, " \u00a0\u3000")
		if strings.TrimSpace(ln) == "" {
			if blank || len(out) == 0 {
				continue
			}
			blank = true
			out = append(out, "")
			continue
		}
		blank = false
		out = append(out, ln)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// Clean 是出站文本的唯一清洗入口：归一化 → 隐去凭据 → 再归一化。嵌入与回源校验都用它。幂等。
func Clean(s string) string { return Normalize(Redact(Normalize(s))) }

// CleanLine 把一段文字清洗成单行（行内换行折成空格），用于标题与群消息。
func CleanLine(s string) string {
	return strings.Join(strings.Fields(Clean(s)), " ")
}

func isWide(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r) || (r >= 0x3000 && r <= 0x303f) || (r >= 0xff00 && r <= 0xffef)
}

func tokenWeight(r rune) float64 {
	switch {
	case r < 0x80:
		return 0.3
	case isWide(r):
		return 0.7
	default:
		return 0.5
	}
}

// EstimateTokens 估算一段文字的 token 数：汉字假名约 0.7、ASCII 约 0.3、其他约 0.5，向上取整。
// 只用来决定块的大小；预算入账用的是服务回报的真实用量。
func EstimateTokens(s string) int {
	var t float64
	for _, r := range s {
		t += tokenWeight(r)
	}
	return int(math.Ceil(t))
}

func truncateRunes(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// splitSentences 在句末标点之后断开，保留全部字符（拼回去等于原文）。「.」只有后面跟空白时才算句末。
func splitSentences(s string) []string {
	rs := []rune(s)
	var out []string
	start := 0
	for i, r := range rs {
		end := false
		switch r {
		case '。', '！', '？', '；', '!', '?', ';':
			end = true
		case '.':
			end = i+1 >= len(rs) || rs[i+1] == ' '
		}
		if end {
			out = append(out, string(rs[start:i+1]))
			start = i + 1
		}
	}
	if start < len(rs) {
		out = append(out, string(rs[start:]))
	}
	return out
}

// hardCut 按估算 token 数硬切，每段至少一个字符。
func hardCut(s string, maxTok int) []string {
	var out []string
	var cur []rune
	var t float64
	for _, r := range s {
		w := tokenWeight(r)
		if len(cur) > 0 && t+w > float64(maxTok) {
			out = append(out, string(cur))
			cur, t = nil, 0
		}
		cur = append(cur, r)
		t += w
	}
	if len(cur) > 0 {
		out = append(out, string(cur))
	}
	return out
}

// splitUnit 把一行拆成每段不超过 maxTok 的片段：先按句子凑，句子本身太长再硬切。
func splitUnit(u string, maxTok int) []string {
	if EstimateTokens(u) <= maxTok {
		return []string{u}
	}
	var out []string
	var cur strings.Builder
	curTok := 0
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
			curTok = 0
		}
	}
	for _, p := range splitSentences(u) {
		pt := EstimateTokens(p)
		if pt > maxTok {
			flush()
			out = append(out, hardCut(p, maxTok)...)
			continue
		}
		if curTok+pt > maxTok {
			flush()
		}
		cur.WriteString(p)
		curTok += pt
	}
	flush()
	return out
}

// visibleRunes 是去掉空白与隐去标记之后的字符数：判断一个条目有没有值得嵌入的内容。
func visibleRunes(s string) int {
	return utf8.RuneCountInString(strings.Join(strings.Fields(strings.ReplaceAll(s, Redacted, "")), ""))
}

func hashText(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}

// Build 把「标题 + 若干源行」切成块。lines 是已经清洗过的单行文字（文档正文的每一行，或群消息的每条一行）；
// 空行会被忽略。确定性纯函数：嵌入与回源校验用同一个，同样的输入永远得到同样的块。
func Build(title string, lines []string, p Params) Built {
	if p.TargetTokens <= 0 {
		p = DefaultParams
	}
	title = truncateRunes(title, p.TitleMaxRunes)

	type unit struct {
		text string
		tok  int
		src  int
	}
	var units []unit
	var all []string
	visible := visibleRunes(title)
	for i, ln := range lines {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		all = append(all, ln)
		visible += visibleRunes(ln)
		for _, piece := range splitUnit(ln, p.TargetTokens) {
			units = append(units, unit{text: piece, tok: EstimateTokens(piece), src: i})
		}
	}
	out := Built{TextHash: hashText(chunkerVersion + "\x00" + title + "\x00" + strings.Join(all, "\n"))}
	if visible < p.MinRunes {
		out.Skipped = true
		return out
	}

	if len(units) == 0 {
		// 只有标题（比如没有说明的任务）：标题本身够长就嵌入标题。
		out.Chunks = []Chunk{{Seq: 0, Text: title, Hash: hashText(title), Tokens: EstimateTokens(title)}}
		return out
	}

	i := 0
	for i < len(units) {
		if p.MaxChunks > 0 && len(out.Chunks) >= p.MaxChunks {
			out.Truncated = true
			break
		}
		j, sum := i, 0
		for j < len(units) && (j == i || sum+units[j].tok <= p.TargetTokens) {
			sum += units[j].tok
			j++
		}
		parts := make([]string, 0, j-i)
		for _, u := range units[i:j] {
			parts = append(parts, u.text)
		}
		text := strings.Join(parts, "\n")
		if title != "" {
			text = title + "\n" + text
		}
		out.Chunks = append(out.Chunks, Chunk{
			Seq: len(out.Chunks), Text: text, Hash: hashText(text),
			Tokens: sum + EstimateTokens(title), First: units[i].src, Last: units[j-1].src,
		})
		if j >= len(units) {
			break
		}
		// 下一块从尾部回退一点（重叠），但必须至少前进一个单元。
		k, ov := j, 0
		for k > i+1 && ov+units[k-1].tok <= p.OverlapTokens {
			k--
			ov += units[k].tok
		}
		i = k
	}
	return out
}

// BuildText 清洗标题与正文，再按行切块。title 取单行；正文里的空行被忽略。
func BuildText(title, body string, p Params) Built {
	return Build(CleanLine(title), strings.Split(Clean(body), "\n"), p)
}
