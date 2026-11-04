package search

import (
	"database/sql"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

// 这组测试把规划器放到真实的 SQLite FTS5 上跑：用与生产相同的建表语句与展开规则建索引，
// 再证明两条性质——
//  1. 不漏：任何由文本里取出来的、按词对齐的片段作查询，原文一定命中（零漏检）；
//  2. 精确：纯汉字查询的最终结果集（FTS 候选 ∩ 原文子串校验）与朴素的 strings.Contains 完全相等。

type ftsHarness struct {
	t    *testing.T
	db   *sql.DB
	text map[int64]string // rowid → 校验用的原文（title + "\n" + body）
	next int64
}

func newFTSHarness(t *testing.T) *ftsHarness {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(CreateFTSSQL); err != nil {
		t.Fatalf("建表失败（当前 SQLite 不支持所需的 FTS5 选项？）: %v", err)
	}
	return &ftsHarness{t: t, db: db, text: map[int64]string{}}
}

func (h *ftsHarness) add(title, body, scope string) int64 {
	h.t.Helper()
	h.next++
	if _, err := h.db.Exec("INSERT INTO "+FTSTable+"(rowid, title, body, scope) VALUES(?,?,?,?)",
		h.next, IndexText(title), IndexText(body), scope); err != nil {
		h.t.Fatal(err)
	}
	h.text[h.next] = title + "\n" + body
	return h.next
}

// search 返回按相关度排序、并通过原文校验的 rowid；indexable 为 false 表示规划器让调用方走旧路径。
func (h *ftsHarness) search(q string, scopes []string) (ids []int64, indexable bool) {
	h.t.Helper()
	plan := NewPlan(q)
	expr, ok := plan.FullMatch(scopes)
	if !ok {
		return nil, false
	}
	rows, err := h.db.Query("SELECT rowid FROM "+FTSTable+" WHERE "+FTSTable+" MATCH ? ORDER BY rowid DESC", expr)
	if err != nil {
		h.t.Fatalf("查询 %q（%s）失败: %v", q, expr, err)
	}
	var cands []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			h.t.Fatal(err)
		}
		cands = append(cands, id)
	}
	if err := rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	_ = rows.Close()
	for _, id := range cands {
		if plan.Matches(h.text[id]) {
			ids = append(ids, id)
		}
	}
	return ids, true
}

func containsID(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// ---- 随机语料 ----

var (
	genHan   = []rune("项目群迁移归档导出会话任务确认检索")
	genKana  = []rune("のテキストコンピューターひらがな")
	genLatin = []string{"Archive", "export", "MCP", "v2", "rm", "go", "café", "Test123", "busy", "project", "ARCHIVE", "x"}
	// 非英文 / 非汉字的各种文字与怪字符：全角、西里尔、希腊、组合附加符号、未分配码位、私用区、emoji、零宽字符
	genExotic = []string{"Привет", "ÀÉÎ", "ｆｕｌｌ", "e\u0301cole", "😀", "한국어", "\u0e01\u0e32", "ǅ", "İstanbul", "ß", "x\u200by", "\u0378", "\ue000", "ΑΒΓ", "a\u0340b", "0\u03400", "\u19b0\u19b1"}
	genSeps   = []string{" ", " ", " ", "_", "-", ".", "，", "。", "\n", "/", "(", ")", "、", "\u00a0", "\u3000"}
)

func genText(rng *rand.Rand) string {
	var b strings.Builder
	units := 3 + rng.Intn(10)
	for i := 0; i < units; i++ {
		switch rng.Intn(5) {
		case 0, 1: // 汉字 / 假名片段
			n := 1 + rng.Intn(9)
			for k := 0; k < n; k++ {
				if rng.Intn(5) == 0 {
					b.WriteRune(genKana[rng.Intn(len(genKana))])
				} else {
					b.WriteRune(genHan[rng.Intn(len(genHan))])
				}
			}
		case 2: // 英文词
			b.WriteString(genLatin[rng.Intn(len(genLatin))])
		case 3: // 其它文字与怪字符
			b.WriteString(genExotic[rng.Intn(len(genExotic))])
		default: // 不加分隔，制造「项目v2」这种紧挨着的写法
		}
		if rng.Intn(6) != 0 {
			b.WriteString(genSeps[rng.Intn(len(genSeps))])
		}
	}
	return b.String()
}

// alignedSlice 从 text 里取一个「按词对齐」的片段：起点在汉字上或某个英文词的词首，
// 终点在汉字上、词尾，或在英文词里且已满足前缀长度。取不到返回 false。
func alignedSlice(rng *rand.Rand, text string) (string, bool) {
	orig := []rune(text)
	rs := make([]rune, len(orig))
	for i, r := range orig {
		rs[i] = foldRune(r)
	}
	var starts []int
	for i, r := range rs {
		if IsCJK(r) || (isWordRune(r) && (i == 0 || !isWordRune(rs[i-1]) || IsCJK(rs[i-1]))) {
			starts = append(starts, i)
		}
	}
	if len(starts) == 0 {
		return "", false
	}
	i := starts[rng.Intn(len(starts))]
	var ends []int
	tokStart := -1
	for k := i; k < len(rs); k++ {
		r := rs[k]
		switch {
		case IsCJK(r):
			ends = append(ends, k+1)
			tokStart = -1
		case isWordRune(r):
			if tokStart < 0 {
				tokStart = k
			}
			atEnd := k+1 == len(rs) || !isWordRune(rs[k+1]) || IsCJK(rs[k+1])
			if atEnd || k+1-tokStart >= prefixMinRunes {
				ends = append(ends, k+1)
			}
		default:
			tokStart = -1
		}
	}
	if len(ends) == 0 {
		return "", false
	}
	j := ends[rng.Intn(len(ends))]
	return string(orig[i:j]), true
}

func TestFTSNoFalseNegatives(t *testing.T) {
	rng := rand.New(rand.NewSource(266))
	h := newFTSHarness(t)
	var texts []string
	for i := 0; i < 400; i++ {
		tx := genText(rng)
		texts = append(texts, tx)
		// 一部分文本放进标题列，覆盖两列
		if i%4 == 0 && len([]rune(tx)) > 4 {
			rs := []rune(tx)
			cut := len(rs) / 2
			// 把对齐边界之外的切分也放进来：切在哪里都应该不影响各自的命中
			h.add(string(rs[:cut]), string(rs[cut:]), "p1")
			h.text[h.next] = string(rs[:cut]) + "\n" + string(rs[cut:])
			continue
		}
		h.add("", tx, "p1")
	}
	checked, skipped := 0, 0
	for n := 0; n < 4000; n++ {
		idx := rng.Intn(len(texts))
		id := int64(idx + 1)
		q, ok := alignedSlice(rng, texts[idx])
		if !ok {
			skipped++
			continue
		}
		// 一半的查询带上第二个片段（AND 语义，片段取自同一篇）
		if rng.Intn(2) == 0 {
			if q2, ok2 := alignedSlice(rng, texts[idx]); ok2 {
				q += " " + q2
			}
		}
		// 标题 / 正文被切开的文本，片段可能跨越切点；跨列的连续子串本来就不应命中，这里只测整篇都在正文里的
		if idx%4 == 0 && len([]rune(texts[idx])) > 4 {
			continue
		}
		ids, indexable := h.search(q, nil)
		if !indexable {
			skipped++
			continue
		}
		checked++
		if !containsID(ids, id) {
			t.Fatalf("漏检：文本 %q 的片段查询 %q 没有命中它（plan=%+v）", texts[idx], q, NewPlan(q))
		}
	}
	if checked < 1500 {
		t.Fatalf("有效查询太少（checked=%d skipped=%d），生成器有问题", checked, skipped)
	}
	t.Logf("checked=%d skipped=%d", checked, skipped)
}

func TestFTSExactForCJKQueries(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	h := newFTSHarness(t)
	var texts []string
	for i := 0; i < 600; i++ {
		tx := genText(rng)
		texts = append(texts, tx)
		h.add("", tx, "p1")
	}
	checked := 0
	for n := 0; n < 3000; n++ {
		// 纯汉字查询：从字母表里随机拼 2–6 个字，既有真实出现过的，也有拼凑的
		var q string
		if rng.Intn(2) == 0 {
			rs := []rune(texts[rng.Intn(len(texts))])
			var runs [][]rune
			var cur []rune
			for _, r := range rs {
				if IsCJK(r) {
					cur = append(cur, r)
				} else if len(cur) > 0 {
					runs = append(runs, cur)
					cur = nil
				}
			}
			if len(cur) > 0 {
				runs = append(runs, cur)
			}
			if len(runs) == 0 {
				continue
			}
			run := runs[rng.Intn(len(runs))]
			if len(run) < 2 {
				continue
			}
			i := rng.Intn(len(run) - 1)
			j := i + 2 + rng.Intn(len(run)-i-1)
			q = string(run[i:j])
		} else {
			n := 2 + rng.Intn(5)
			rs := make([]rune, n)
			for k := range rs {
				rs[k] = genHan[rng.Intn(len(genHan))]
			}
			q = string(rs)
		}
		ids, indexable := h.search(q, nil)
		if !indexable {
			t.Fatalf("两字及以上的汉字查询必须可走索引: %q", q)
		}
		var want []int64
		lq := strings.ToLower(q)
		for i, tx := range texts {
			if strings.Contains(strings.ToLower(tx), lq) {
				want = append(want, int64(i+1))
			}
		}
		got := append([]int64(nil), ids...)
		sort.Slice(got, func(a, b int) bool { return got[a] < got[b] })
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("查询 %q：索引结果 %v 与朴素子串匹配 %v 不一致", q, got, want)
		}
		checked++
	}
	if checked < 1000 {
		t.Fatalf("有效查询太少: %d", checked)
	}
}

func TestFTSBigramFalsePositiveIsVerified(t *testing.T) {
	h := newFTSHarness(t)
	fake := h.add("", "项目管理的细节 …… 目群", "p1") // 有「项目」和「目群」，但没有「项目群」
	real := h.add("", "新建了一个项目群用于讨论", "p1")
	plan := NewPlan("项目群")
	expr, _ := plan.FullMatch(nil)
	rows, err := h.db.Query("SELECT rowid FROM "+FTSTable+" WHERE "+FTSTable+" MATCH ?", expr)
	if err != nil {
		t.Fatal(err)
	}
	var cands []int64
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		cands = append(cands, id)
	}
	_ = rows.Close()
	if !containsID(cands, fake) || !containsID(cands, real) {
		t.Fatalf("索引层应把两条都当候选（这正是需要校验的原因）: %v", cands)
	}
	ids, _ := h.search("项目群", nil)
	if containsID(ids, fake) || !containsID(ids, real) {
		t.Fatalf("校验后应只剩真正包含的那条: %v", ids)
	}
}

func TestFTSScopeFilterAndFailClosed(t *testing.T) {
	h := newFTSHarness(t)
	a := h.add("", "归档导出的说明", "p1 w1")
	b := h.add("", "归档导出的另一份说明", "p2 w2")
	c := h.add("", "归档导出 archive", "p1 w3")

	all, _ := h.search("归档导出", nil)
	if len(all) != 3 {
		t.Fatalf("无范围应命中全部: %v", all)
	}
	p1, _ := h.search("归档导出", []string{"p1"})
	if !containsID(p1, a) || !containsID(p1, c) || containsID(p1, b) || len(p1) != 2 {
		t.Fatalf("p1 范围: %v", p1)
	}
	either, _ := h.search("归档导出", []string{"w2", "w3"})
	if !containsID(either, b) || !containsID(either, c) || containsID(either, a) {
		t.Fatalf("多个范围取并集: %v", either)
	}
	// 范围词条不能被内容查询误命中：搜 "p1" / "w1" 不应该因为 scope 列里有这个词而命中
	if ids, _ := h.search("p1", nil); len(ids) != 0 {
		t.Fatalf("内容查询不应命中 scope 列: %v", ids)
	}
	// 范围全部非法：失败闭合，规划器不生成表达式
	if _, ok := NewPlan("归档导出").FullMatch([]string{"p1 OR p2", `x"`}); ok {
		t.Fatal("非法范围必须失败闭合")
	}
}

func TestFTSKindAndScopeAreAnded(t *testing.T) {
	h := newFTSHarness(t)
	docA := h.add("", "归档导出的说明", "kdoc w1")
	taskA := h.add("", "归档导出的任务", "ktask w1")
	docB := h.add("", "归档导出的另一份", "kdoc w2")

	query := func(kind string, restrict bool, scopes []string) ([]int64, bool) {
		t.Helper()
		expr, ok := NewPlan("归档导出").MatchExprIn(kind, restrict, scopes, false)
		if !ok {
			return nil, false
		}
		rows, err := h.db.Query("SELECT rowid FROM "+FTSTable+" WHERE "+FTSTable+" MATCH ? ORDER BY rowid DESC", expr)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			_ = rows.Scan(&id)
			ids = append(ids, id)
		}
		return ids, true
	}
	sameSet := func(got []int64, want ...int64) bool {
		if len(got) != len(want) {
			return false
		}
		for _, w := range want {
			if !containsID(got, w) {
				return false
			}
		}
		return true
	}

	if got, ok := query("kdoc", false, nil); !ok || !sameSet(got, docA, docB) {
		t.Fatalf("只限类型：应是两篇文档，没有任务: %v ok=%v", got, ok)
	}
	if got, ok := query("kdoc", true, []string{"w1"}); !ok || !sameSet(got, docA) {
		t.Fatalf("类型与主人是 AND：只剩 w1 的文档: %v ok=%v", got, ok)
	}
	if got, ok := query("", true, []string{"w1"}); !ok || !sameSet(got, docA, taskA) {
		t.Fatalf("不限类型、限主人：w1 的文档与任务: %v ok=%v", got, ok)
	}
	if got, ok := query("kdoc", false, []string{"w1"}); !ok || !sameSet(got, docA, docB) {
		t.Fatalf("restrict 为 false 时主人词条不参与: %v ok=%v", got, ok)
	}
	if _, ok := query("kdoc", true, []string{`x"`, "w 1"}); ok {
		t.Fatal("要求限定主人却没有一个有效词条：必须失败闭合")
	}
	if _, ok := query("kdoc", true, nil); ok {
		t.Fatal("要求限定主人却给了空名单：必须失败闭合")
	}
	if _, ok := query(`kdoc"`, false, nil); ok {
		t.Fatal("类型词条不合法：必须失败闭合")
	}
}

// MatchExprUnion：各类型各有自己的主人范围，一次查询得到按 rowid 排序的同一条结果流。
func TestFTSUnionOfKindScopes(t *testing.T) {
	h := newFTSHarness(t)
	docP1 := h.add("", "归档导出的说明", "kdoc p1")      // 项目 1 的文档
	docP2 := h.add("", "归档导出的说明二", "kdoc p2")     // 项目 2 的文档
	taskW1 := h.add("", "归档导出的任务", "ktask w1 p1") // 项目 1 的任务（会话 w1）
	taskW9 := h.add("", "归档导出的别人的任务", "ktask w9") // 别的会话的任务
	chatC1 := h.add("", "归档导出的群消息", "kchat c1")   // 群消息没有标题，靠正文命中
	chatC2 := h.add("归档导出", "", "kchat c2")       // 标题命中

	run := func(parts []ScopePart, filter bool) ([]int64, bool) {
		t.Helper()
		expr, ok := NewPlan("归档导出").MatchExprUnion(parts, filter, false)
		if !ok {
			return nil, false
		}
		rows, err := h.db.Query("SELECT rowid FROM "+FTSTable+" WHERE "+FTSTable+" MATCH ? ORDER BY rowid DESC", expr)
		if err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			_ = rows.Scan(&id)
			ids = append(ids, id)
		}
		return ids, true
	}
	same := func(got []int64, want ...int64) bool {
		if len(got) != len(want) {
			return false
		}
		for _, w := range want {
			if !containsID(got, w) {
				return false
			}
		}
		return true
	}

	// 项目范围：文档按项目、任务按会话或项目、群消息按群——一条查询里三种主人
	parts := []ScopePart{
		{KindToken: "kdoc", Restrict: true, Owners: []string{"p1"}},
		{KindToken: "ktask", Restrict: true, Owners: []string{"w1", "p1"}},
		{KindToken: "kchat", Restrict: true, Owners: []string{"c1"}},
	}
	if got, ok := run(parts, true); !ok || !same(got, docP1, taskW1, chatC1) {
		t.Fatalf("各类型各按自己的主人：got=%v ok=%v", got, ok)
	}
	if got, _ := run(parts, true); len(got) != 3 || got[0] < got[1] || got[1] < got[2] {
		t.Fatalf("结果流必须按 rowid 倒序: %v", got)
	}

	// 一个类型不限主人，另一个限主人
	mixed := []ScopePart{{KindToken: "kdoc"}, {KindToken: "ktask", Restrict: true, Owners: []string{"w9"}}}
	if got, ok := run(mixed, true); !ok || !same(got, docP1, docP2, taskW9) {
		t.Fatalf("文档不限主人、任务只要 w9：got=%v ok=%v", got, ok)
	}

	// 只限类型（不限主人）：多个类型 OR
	kinds := []ScopePart{{KindToken: "ktask"}, {KindToken: "kchat"}}
	if got, ok := run(kinds, true); !ok || !same(got, taskW1, taskW9, chatC1, chatC2) {
		t.Fatalf("只要任务与群消息：got=%v ok=%v", got, ok)
	}

	// filter=false：所有类型都在查、都不限主人时不加任何 scope 限定
	if got, ok := run(nil, false); !ok || len(got) != 6 {
		t.Fatalf("不过滤：六条全在: %v ok=%v", got, ok)
	}

	// 失败闭合：无效分量被丢弃，不会放宽别的分量；一个有效的都不剩就整体失败
	withBad := []ScopePart{
		{KindToken: "kdoc", Restrict: true, Owners: []string{"p1"}},
		{KindToken: "ktask", Restrict: true, Owners: []string{`x"`, "w 1"}}, // 没有有效主人：整个分量丢掉
		{KindToken: `kchat"`}, // 类型词条不合法：丢掉
	}
	if got, ok := run(withBad, true); !ok || !same(got, docP1) {
		t.Fatalf("无效分量只丢自己：got=%v ok=%v", got, ok)
	}
	if _, ok := run([]ScopePart{{KindToken: "ktask", Restrict: true}}, true); ok {
		t.Fatal("限定了主人却没有有效词条：必须失败闭合")
	}
	if _, ok := run(nil, true); ok {
		t.Fatal("要求过滤却没有任何分量：必须失败闭合")
	}
	if _, ok := NewPlan("归").MatchExprUnion(parts, true, false); ok {
		t.Fatal("不可索引的查询：必须失败闭合")
	}

	// 标题层
	expr, ok := NewPlan("归档导出").MatchExprUnion([]ScopePart{{KindToken: "kchat"}}, true, true)
	if !ok {
		t.Fatal("标题层表达式应可生成")
	}
	rows, err := h.db.Query("SELECT rowid FROM "+FTSTable+" WHERE "+FTSTable+" MATCH ?", expr)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var titleHits []int64
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		titleHits = append(titleHits, id)
	}
	if !same(titleHits, chatC2) {
		t.Fatalf("标题层只命中有标题的那条: %v", titleHits)
	}
}

func TestFTSTitleTier(t *testing.T) {
	h := newFTSHarness(t)
	body := h.add("无关标题", "这里正文里提到了迁移方案的若干细节", "p1")
	title := h.add("迁移方案", "正文很短", "p1")
	later := h.add("另一篇", "后来又写了迁移方案的内容", "p1")

	plan := NewPlan("迁移方案")
	queryIDs := func(titleOnly bool) []int64 {
		expr, ok := plan.MatchExpr(nil, titleOnly)
		if !ok {
			t.Fatal("应可生成表达式")
		}
		rows, err := h.db.Query("SELECT rowid FROM "+FTSTable+" WHERE "+FTSTable+" MATCH ? ORDER BY rowid DESC", expr)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			_ = rows.Scan(&id)
			ids = append(ids, id)
		}
		return ids
	}
	if got := queryIDs(true); fmt.Sprint(got) != fmt.Sprint([]int64{title}) {
		t.Fatalf("只查标题列应只命中标题里有的那篇: %v", got)
	}
	if got := queryIDs(false); fmt.Sprint(got) != fmt.Sprint([]int64{later, title, body}) {
		t.Fatalf("全列查询按 rowid 倒序（越新越靠前）: %v", got)
	}
}

func TestFTSEnglishWordAndPrefixSemantics(t *testing.T) {
	h := newFTSHarness(t)
	doc := h.add("", "The Archive export writes rm_archive_busy errors when busy. Café au lait. ＦＵＬＬ width.", "p1")
	other := h.add("", "Archives are different, and exported files too", "p1")
	for _, c := range []struct {
		q    string
		want []int64
	}{
		{"archive", []int64{doc, other}},        // 前缀：archive* 也命中 archives
		{"ARCHIVE EXPORT", []int64{doc, other}}, // 大小写不敏感 + 多词 AND（两个词都带前缀：exported 也算）
		{"archive writes", []int64{doc}},        // AND：只有 doc 同时有这两个词
		{"rm_archive_busy", []int64{doc}},       // 下划线标识符
		{"café", []int64{doc}},                  // 带变音符号的词按原样匹配（不做折叠）
		{"cafe", nil},                           // 不折叠变音符号：与原来的 LIKE 一致
		{"full", []int64{doc}},                  // 全角英文等同半角
		{"chive", nil},                          // 不匹配词中间的片段（与 LIKE 的已知差异）
		{"archive nonexistent", nil},            // AND：缺一个词就不命中
		{"export", []int64{doc, other}},         // export* 命中 exported
		{"go", nil},                             // 两字符词只做整词匹配
		{"export writes busy", []int64{doc}},    // 三词 AND
	} {
		got, indexable := h.search(c.q, nil)
		if !indexable {
			t.Fatalf("%q 应可走索引", c.q)
		}
		sort.Slice(got, func(a, b int) bool { return got[a] < got[b] })
		if fmt.Sprint(got) != fmt.Sprint(c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("查询 %q: 得到 %v，期望 %v", c.q, got, c.want)
		}
	}
}

func FuzzPlanNeverBreaksFTS(f *testing.F) {
	for _, s := range []string{"", "项目群", "a b", `"`, `foo"bar`, "NEAR(a b)", "a*", "-x", "(", "title:x", "{a}", "\x00", "AND", "项目v2 群", "ａｂ", "😀"} {
		f.Add(s)
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		f.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	f.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(CreateFTSSQL); err != nil {
		f.Fatal(err)
	}
	_, _ = db.Exec("INSERT INTO "+FTSTable+"(rowid, title, body, scope) VALUES(1, ?, ?, 'p1')", IndexText("标题"), IndexText("正文 archive 项目群 v2"))
	f.Fuzz(func(t *testing.T, q string) {
		p := NewPlan(q)
		if p.Indexable != (p.Match != "") {
			t.Fatalf("Indexable 与 Match 不一致: %+v", p)
		}
		expr, ok := p.FullMatch([]string{"p1"})
		if !ok {
			return
		}
		// 任何输入生成的表达式都必须是合法的 FTS5 查询（不报语法错误、不报「不支持短语」）
		rows, err := db.Query("SELECT rowid FROM "+FTSTable+" WHERE "+FTSTable+" MATCH ? ORDER BY rowid DESC", expr)
		if err != nil {
			t.Fatalf("输入 %q 生成的表达式 %q 被 FTS5 拒绝: %v", q, expr, err)
		}
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("输入 %q 生成的表达式 %q 执行出错: %v", q, expr, err)
		}
		_ = rows.Close()
		_ = Snippet("正文 archive 项目群 v2", p.Terms, 20)
	})
}
