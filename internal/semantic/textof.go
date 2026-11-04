package semantic

import (
	"strings"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// Prepared 是一条原文清洗、切块后的结果：嵌入流水线与查询时的回源校验共用 Prepare，
// 所以两边切出的块与 text_hash 永远一致（V3 / V4）。凭据隐去也发生在这里：外发的、哈希的、给用户看的片段，都是隐去之后的文本。
type Prepared struct {
	Built   Built
	Title   string
	Lines   []string
	LineSeq []int64 // 群消息段：每一行对应的消息 seq；其它类型为 nil
}

// Prepare 对回源读到的最新原文做「清洗 → 切块」。
func Prepare(t *store.SemanticText) Prepared {
	p := Prepared{}
	if t.Kind == store.SearchKindChat {
		if g := strings.TrimSpace(t.DisplayTitle); g != "" {
			p.Title = CleanLine("群聊：" + g)
		}
		p.Lines = make([]string, 0, len(t.Messages))
		p.LineSeq = make([]int64, 0, len(t.Messages))
		for _, m := range t.Messages {
			body := CleanLine(m.Body)
			if body == "" {
				continue
			}
			p.Lines = append(p.Lines, CleanLine(m.Sender+"：")+body)
			p.LineSeq = append(p.LineSeq, m.Seq)
		}
	} else {
		p.Title = CleanLine(t.EmbedTitle)
		p.Lines = strings.Split(Clean(t.Body), "\n")
	}
	p.Built = Build(p.Title, p.Lines, DefaultParams)
	return p
}

// Chunk 取序号为 seq 的块；找不到时取第一块；没有块返回 false。
func (p Prepared) Chunk(seq int) (Chunk, bool) {
	for _, c := range p.Built.Chunks {
		if c.Seq == seq {
			return c, true
		}
	}
	if len(p.Built.Chunks) > 0 {
		return p.Built.Chunks[0], true
	}
	return Chunk{}, false
}

// Snippet 取一个块覆盖的源行拼成片段（单行、按字符数截断）。
func (p Prepared) Snippet(c Chunk, maxRunes int) string {
	if len(p.Lines) == 0 || c.First < 0 || c.First >= len(p.Lines) {
		return ""
	}
	last := c.Last
	if last >= len(p.Lines) {
		last = len(p.Lines) - 1
	}
	if last < c.First {
		last = c.First
	}
	s := strings.TrimSpace(strings.Join(p.Lines[c.First:last+1], " "))
	if maxRunes > 0 && utf8.RuneCountInString(s) > maxRunes {
		r := []rune(s)
		s = strings.TrimSpace(string(r[:maxRunes])) + "…"
	}
	return s
}

// MessageSeq 返回一个块第一行对应的群消息 seq（用来跳到群里的那条消息）；不是群消息段返回 0。
func (p Prepared) MessageSeq(c Chunk) int64 {
	if c.First >= 0 && c.First < len(p.LineSeq) {
		return p.LineSeq[c.First]
	}
	return 0
}
