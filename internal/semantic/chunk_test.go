package semantic

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNormalize(t *testing.T) {
	cases := []struct{ in, want string }{
		{"a\r\nb\rc", "a\nb\nc"},
		{"a\n\n\n\nb", "a\n\nb"},
		{"  a  \n  b\t\tc  ", "a\n  b  c"},
		{"零宽\u200b字\ufeff符\u2060", "零宽字符"},
		{"控制\x00\x01\x07字符", "控制字符"},
		{"\n\n  \n x \n\n", "x"},
		{"", ""},
		{"\u3000全角空格行尾\u3000", "全角空格行尾"},
	}
	for _, c := range cases {
		if got := Normalize(c.in); got != c.want {
			t.Errorf("Normalize(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
	// 非法 UTF-8 被丢弃，结果必须是合法 UTF-8
	if got := Normalize("ok\xff\xfeok"); !utf8.ValidString(got) || got != "okok" {
		t.Errorf("非法编码处理不对：%q", got)
	}
}

func TestEstimateTokens(t *testing.T) {
	if EstimateTokens("") != 0 {
		t.Fatal("空串应为 0")
	}
	cjk := strings.Repeat("汉", 500)
	if n := EstimateTokens(cjk); n < 300 || n > 400 {
		t.Errorf("500 个汉字应约 350 token，得到 %d", n)
	}
	ascii := strings.Repeat("a", 1000)
	if n := EstimateTokens(ascii); n < 250 || n > 350 {
		t.Errorf("1000 个 ASCII 应约 300 token，得到 %d", n)
	}
}

func lines(n int, f func(i int) string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = f(i)
	}
	return out
}

func TestBuildIsDeterministicAndCoversEveryLine(t *testing.T) {
	src := lines(120, func(i int) string {
		return fmt.Sprintf("第 %d 行：这是一段用来测试切块的说明文字，里面有编号 %d 以便核对。", i, i*7)
	})
	a := Build("测试标题", src, DefaultParams)
	b := Build("测试标题", src, DefaultParams)
	if a.TextHash != b.TextHash || len(a.Chunks) != len(b.Chunks) {
		t.Fatal("相同输入得到不同结果")
	}
	for i := range a.Chunks {
		if a.Chunks[i] != b.Chunks[i] {
			t.Fatalf("第 %d 块不一致", i)
		}
	}
	if len(a.Chunks) < 3 {
		t.Fatalf("120 行应切成多块，只有 %d 块", len(a.Chunks))
	}
	all := ""
	for _, c := range a.Chunks {
		all += c.Text + "\n"
	}
	for i, ln := range src {
		if !strings.Contains(all, ln) {
			t.Fatalf("第 %d 行没有出现在任何块里", i)
		}
	}
	for i, c := range a.Chunks {
		if c.Seq != i {
			t.Errorf("块 %d 的 Seq=%d", i, c.Seq)
		}
		if !strings.HasPrefix(c.Text, "测试标题\n") {
			t.Errorf("块 %d 没有标题前缀", i)
		}
		if len(c.Hash) != 32 {
			t.Errorf("块 %d 的哈希长度 %d", i, len(c.Hash))
		}
		if c.First > c.Last {
			t.Errorf("块 %d 的 First=%d > Last=%d", i, c.First, c.Last)
		}
	}
	if a.Truncated || a.Skipped {
		t.Fatalf("不该截断或跳过：%+v", a)
	}
}

func TestBuildRespectsTargetAndOverlaps(t *testing.T) {
	src := lines(200, func(i int) string { return fmt.Sprintf("行%03d：%s", i, strings.Repeat("汉字内容", 12)) })
	p := DefaultParams
	got := Build("T", src, p)
	for i, c := range got.Chunks {
		body := strings.TrimPrefix(c.Text, "T\n")
		if tok := EstimateTokens(body); tok > p.TargetTokens+len(strings.Split(body, "\n")) { // 行间换行不计入单元，留一点余量
			t.Errorf("块 %d 超过目标：%d > %d", i, tok, p.TargetTokens)
		}
	}
	// 相邻块应有重叠：后一块的 First 不大于前一块的 Last
	for i := 1; i < len(got.Chunks); i++ {
		if got.Chunks[i].First > got.Chunks[i-1].Last {
			t.Errorf("块 %d 与前一块没有重叠（First=%d，前块 Last=%d）", i, got.Chunks[i].First, got.Chunks[i-1].Last)
		}
		if got.Chunks[i].First <= got.Chunks[i-1].First {
			t.Errorf("块 %d 没有前进（First=%d，前块 First=%d）", i, got.Chunks[i].First, got.Chunks[i-1].First)
		}
	}
	last := got.Chunks[len(got.Chunks)-1]
	if last.Last != 199 {
		t.Errorf("最后一块应覆盖到最后一行，Last=%d", last.Last)
	}
}

func TestBuildAlwaysTerminatesAndCovers(t *testing.T) {
	r := rand.New(rand.NewSource(11))
	for round := 0; round < 300; round++ {
		n := r.Intn(60) + 1
		src := lines(n, func(i int) string {
			switch r.Intn(4) {
			case 0:
				return strings.Repeat("长", r.Intn(1200)+1)
			case 1:
				return strings.Repeat("word ", r.Intn(300)+1)
			case 2:
				return ""
			default:
				return fmt.Sprintf("短行 %d", i)
			}
		})
		p := Params{TargetTokens: r.Intn(400) + 20, OverlapTokens: r.Intn(100), MaxChunks: 0, MinRunes: 1, TitleMaxRunes: 50}
		got := Build("标题", src, p)
		if got.Skipped {
			continue
		}
		if len(got.Chunks) == 0 {
			t.Fatalf("round %d：非空内容没有切出块", round)
		}
		prevFirst := -1
		for _, c := range got.Chunks {
			if c.First < prevFirst {
				t.Fatalf("round %d：块的 First 倒退了", round)
			}
			prevFirst = c.First
		}
		// 每个非空源行至少有一块覆盖它
		for i, ln := range src {
			if strings.TrimSpace(ln) == "" {
				continue
			}
			covered := false
			for _, c := range got.Chunks {
				if c.First <= i && i <= c.Last {
					covered = true
					break
				}
			}
			if !covered {
				t.Fatalf("round %d：第 %d 行没有被任何块覆盖", round, i)
			}
		}
	}
}

func TestBuildSplitsOneVeryLongLine(t *testing.T) {
	long := strings.Repeat("这是一句话。", 400) // 一行，没有换行
	got := Build("", []string{long}, DefaultParams)
	if len(got.Chunks) < 3 {
		t.Fatalf("很长的一行应被切成多块，只有 %d 块", len(got.Chunks))
	}
	for i, c := range got.Chunks {
		if c.First != 0 || c.Last != 0 {
			t.Errorf("块 %d 应都来自第 0 行：%d..%d", i, c.First, c.Last)
		}
		if tok := EstimateTokens(c.Text); tok > DefaultParams.TargetTokens+5 {
			t.Errorf("块 %d 太大：%d token", i, tok)
		}
		if strings.HasPrefix(c.Text, "\n") {
			t.Errorf("没有标题时块不该以换行开头")
		}
	}
	// 在句末断开：除最后一块，每块都应以句号结尾
	for i, c := range got.Chunks[:len(got.Chunks)-1] {
		if !strings.HasSuffix(c.Text, "。") {
			t.Errorf("块 %d 没有在句末断开：…%q", i, c.Text[len(c.Text)-6:])
		}
	}
}

func TestBuildTruncatesAtMaxChunks(t *testing.T) {
	src := lines(2000, func(i int) string { return fmt.Sprintf("第%d行 %s", i, strings.Repeat("内容", 40)) })
	p := DefaultParams
	p.MaxChunks = 7
	got := Build("T", src, p)
	if len(got.Chunks) != 7 || !got.Truncated {
		t.Fatalf("应截断在 7 块：%d 块，Truncated=%v", len(got.Chunks), got.Truncated)
	}
	p.MaxChunks = 0 // 0 = 不限
	if all := Build("T", src, p); all.Truncated || len(all.Chunks) <= 7 {
		t.Fatalf("不限时不该截断：%d 块，Truncated=%v", len(all.Chunks), all.Truncated)
	}
}

func TestBuildSkipsTinyAndAllRedactedContent(t *testing.T) {
	cases := map[string]struct {
		title string
		body  string
	}{
		"太短":      {"", "好的"},
		"只有空白":    {"  ", "   \n \n"},
		"全是隐去内容":  {"", Redacted + " " + Redacted},
		"标题加正文很短": {"短", "也短"},
	}
	for name, c := range cases {
		got := BuildText(c.title, c.body, DefaultParams)
		if !got.Skipped || len(got.Chunks) != 0 {
			t.Errorf("%s：应跳过，得到 %+v", name, got)
		}
		if got.TextHash == "" {
			t.Errorf("%s：跳过的条目也要有文本哈希（用来判断变更）", name)
		}
	}
	ok := BuildText("标题", "这段文字足够长，应该被嵌入，而不是被跳过。", DefaultParams)
	if ok.Skipped || len(ok.Chunks) != 1 {
		t.Fatalf("足够长的内容不该跳过：%+v", ok)
	}
}

func TestBuildTextRedactsBeforeHashingAndChunking(t *testing.T) {
	secret := "sk-abcdefghijklmnopqrstuvwx"
	got := BuildText("含密钥的文档", "前面是一段普通说明文字，后面有一个密钥 "+secret+" 然后继续说明。", DefaultParams)
	for _, c := range got.Chunks {
		if strings.Contains(c.Text, secret) {
			t.Fatalf("出站文本里还有密钥：%q", c.Text)
		}
		if !strings.Contains(c.Text, Redacted) {
			t.Fatalf("应有隐去标记：%q", c.Text)
		}
	}
	// 换一个不同的密钥：隐去之后文本相同，哈希必须相同（密钥变化不该触发重新嵌入）
	other := BuildText("含密钥的文档", "前面是一段普通说明文字，后面有一个密钥 sk-ZYXWVUTSRQPONMLKJIHGFEDC 然后继续说明。", DefaultParams)
	if other.TextHash != got.TextHash || other.Chunks[0].Hash != got.Chunks[0].Hash {
		t.Fatal("只有密钥不同的两段文字，隐去后应得到相同的哈希")
	}
}

func TestBuildTextHashSensitivity(t *testing.T) {
	base := BuildText("标题", "第一段内容足够长，用来测试哈希的灵敏度。\n第二段内容也足够长。", DefaultParams)
	same := BuildText("标题", "第一段内容足够长，用来测试哈希的灵敏度。\r\n第二段内容也足够长。  ", DefaultParams)
	if base.TextHash != same.TextHash {
		t.Fatal("只有换行风格与行尾空白不同，哈希应相同")
	}
	changed := BuildText("标题", "第一段内容足够长，用来测试哈希的灵敏度。\n第二段内容也足够长！", DefaultParams)
	if base.TextHash == changed.TextHash {
		t.Fatal("正文变了，哈希应不同")
	}
	retitled := BuildText("另一个标题", "第一段内容足够长，用来测试哈希的灵敏度。\n第二段内容也足够长。", DefaultParams)
	if base.TextHash == retitled.TextHash {
		t.Fatal("标题变了，哈希应不同")
	}
}

func TestBuildChunkReuseAfterAppend(t *testing.T) {
	// 群消息只会追加：前面的块文本不变，哈希就不变，所以追加几条只需要重嵌尾部的块。
	msgs := lines(300, func(i int) string {
		return fmt.Sprintf("alice：第 %d 条消息，%s", i, strings.Repeat("闲聊内容", 6))
	})
	before := Build("群：测试", msgs, DefaultParams)
	after := Build("群：测试", append(append([]string(nil), msgs...), "bob：新来的一条消息，内容足够长，用来测试追加。"), DefaultParams)
	if before.TextHash == after.TextHash {
		t.Fatal("追加后文本哈希应变化")
	}
	have := map[string]bool{}
	for _, c := range before.Chunks {
		have[c.Hash] = true
	}
	fresh := 0
	for _, c := range after.Chunks {
		if !have[c.Hash] {
			fresh++
		}
	}
	if fresh == 0 || fresh > 2 {
		t.Fatalf("追加一条消息应只新增 1～2 个块，实际新增 %d / %d", fresh, len(after.Chunks))
	}
}

func TestBuildTitleIsCappedAndCountedOnce(t *testing.T) {
	longTitle := strings.Repeat("标", 500)
	got := Build(longTitle, []string{"这是正文内容，足够长，可以被嵌入。"}, DefaultParams)
	if len(got.Chunks) != 1 {
		t.Fatalf("应有 1 块：%d", len(got.Chunks))
	}
	first := strings.SplitN(got.Chunks[0].Text, "\n", 2)[0]
	if utf8.RuneCountInString(first) != DefaultParams.TitleMaxRunes {
		t.Fatalf("标题行应被截到 %d 个字符，实际 %d", DefaultParams.TitleMaxRunes, utf8.RuneCountInString(first))
	}
}

func TestBuildTitleOnlyEntryEmbedsTheTitle(t *testing.T) {
	// 没有说明的任务：标题够长就嵌入标题；太短则跳过。
	long := Build("修复登录页面在手机浏览器上打开速度很慢并且偶尔白屏的问题", nil, DefaultParams)
	if long.Skipped || len(long.Chunks) != 1 || long.Chunks[0].Text != "修复登录页面在手机浏览器上打开速度很慢并且偶尔白屏的问题" {
		t.Fatalf("只有标题的条目应嵌入标题：%+v", long)
	}
	short := Build("修登录", nil, DefaultParams)
	if !short.Skipped || len(short.Chunks) != 0 {
		t.Fatalf("太短的标题应跳过：%+v", short)
	}
	blankBody := BuildText("修复登录页面在手机浏览器上打开速度很慢并且偶尔白屏的问题", "  \n\n ", DefaultParams)
	if len(blankBody.Chunks) != 1 {
		t.Fatalf("正文全空白与没有正文等价：%+v", blankBody)
	}
}
