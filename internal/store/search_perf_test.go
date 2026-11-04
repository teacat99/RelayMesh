package store

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 全文索引的规模验证（#266 步骤 1g）：默认跳过。
//
//	RELAYMESH_SEARCH_PERF=1 [RELAYMESH_SEARCH_PERF_SCALE=1.0] go test ./internal/store -run TestSearchPerfScale -count=1 -v -timeout 30m
//
// 语料是合成的（按齐普夫分布从中英文词表里抽词），不含任何真实数据。规模 1.0 约等于「十万行、六十多 MB 原文」：
// 5000 篇文档 / 20000 个任务 / 5000 个确认项 / 20000 轮会话 / 50000 条群消息。
// 报告：回填速度、索引相对原文的体积、各类查询的延迟分布、后台回填期间前台查询的最坏延迟。

var perfCJK = []rune("的一是在不了有和人这中大为上个国我以要他时来用们生到作地于出就分对成会可主发年动同工也能下过子说产种面而方后多定行学法所民得经十三之进着等部度家电力里如水化高自二理起小物现实加量都两体制机当使点从业本去把性好应开它合还因由其些然前外天政四日那社义事平形相全表间样与关各重新线内数正心反你明看原又么利比或但质气第向道命此变条只没结解问意建月公无系军很情者最立代想已通并提直题党程展五果料象员革位入常文总次品式活设及管特件长求老头基资边流路级少图山统接知较将组见计别她手角期根论运农指几九区强放决西被干做必战先回则任取据处队南给色光门即保治北造百规热领七海口东导器压志世金增争济阶油思术极交受联什认六共权收证改清己美再采转更单风切打白教速花带安场身车例真务具万每目至达走积示议声报斗完类八离华名确才科张信马节话米整空元况今集温传土许步群广石记需段研界拉林律叫且究观越织装影算低持音众书布复容儿须际商非验连断深难近矿千周委素技备半办青省列习响约支般史感劳便团往酸历市克何除消构府称太准精值号率族维划选标写存候毛亲快效斯院查江型眼王按格养易置派层片始却专状育厂京识适属圆包火住调满县局照参红细引听该铁价严")

var perfWordsEN = strings.Fields(`archive export import baseline incremental package manifest session workflow project document task confirm
	decision release deploy rollback backup restore verify checksum token credential scope policy permission audit event stream message
	conversation group member mention thread reply notice progress summary feedback queue inbox window timeout retry cache index search query
	filter cursor page limit offset sort order rank score snippet highlight tokenizer bigram prefix phrase match term column table schema
	migration column constraint transaction commit rollback lock mutex channel goroutine context deadline cancel worker scheduler timer ticker
	buffer reader writer encoder decoder parser lexer compiler runtime kernel driver socket network request response header body status error
	warning debug trace metric counter gauge histogram latency throughput bandwidth memory allocation garbage collector profile benchmark
	regression coverage fixture mutation harness sandbox emulator simulator terminal shell command script binary library module package`)

type perfGen struct {
	rnd     *rand.Rand
	zipfZh  *rand.Zipf
	zipfEn  *rand.Zipf
	zhWords []string
}

func newPerfGen(seed int64) *perfGen {
	rnd := rand.New(rand.NewSource(seed))
	g := &perfGen{rnd: rnd}
	// 合成两千个汉字词（二到四个字），齐普夫分布取用：高频词反复出现，长尾词偶尔出现
	for i := 0; i < 2500; i++ {
		n := 2 + rnd.Intn(3)
		var b strings.Builder
		for j := 0; j < n; j++ {
			b.WriteRune(perfCJK[int(rnd.ExpFloat64()*60)%len(perfCJK)])
		}
		g.zhWords = append(g.zhWords, b.String())
	}
	g.zipfZh = rand.NewZipf(rnd, 1.15, 4, uint64(len(g.zhWords)-1))
	g.zipfEn = rand.NewZipf(rnd, 1.2, 3, uint64(len(perfWordsEN)-1))
	return g
}

func (g *perfGen) text(approxChars int) string {
	var b strings.Builder
	for b.Len() < approxChars*3/2 { // 汉字三字节
		switch g.rnd.Intn(10) {
		case 0, 1, 2: // 英文片段
			b.WriteString(perfWordsEN[g.zipfEn.Uint64()])
			if g.rnd.Intn(4) == 0 {
				b.WriteString("_" + perfWordsEN[g.zipfEn.Uint64()])
			}
			b.WriteByte(' ')
		case 3:
			b.WriteString(strconv.Itoa(g.rnd.Intn(5000)))
			b.WriteByte(' ')
		default:
			b.WriteString(g.zhWords[g.zipfZh.Uint64()])
			if g.rnd.Intn(8) == 0 {
				b.WriteString("，")
			}
		}
		if g.rnd.Intn(40) == 0 {
			b.WriteString("。\n")
		}
	}
	return b.String()
}

func perfScale() float64 {
	if v, err := strconv.ParseFloat(os.Getenv("RELAYMESH_SEARCH_PERF_SCALE"), 64); err == nil && v > 0 {
		return v
	}
	return 1
}

func pct(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	i := int(float64(len(d)-1) * p)
	return d[i]
}

func TestSearchPerfScale(t *testing.T) {
	if os.Getenv("RELAYMESH_SEARCH_PERF") == "" {
		t.Skip("规模验证默认跳过（设置 RELAYMESH_SEARCH_PERF=1 运行）")
	}
	scale := perfScale()
	n := func(base int) int { return max(1, int(float64(base)*scale)) }
	dir := t.TempDir()
	st, err := New(dir + "/perf.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	g := newPerfGen(20261026)

	// 关掉索引再灌数据：测「历史数据回填」而不是「逐条写入」；逐条写入的开销下面单独量。
	if err := st.SetSearchIndexEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}

	const projects = 20
	rawBytes := 0
	seq := 0
	nextSeq := func() int { seq++; return seq }
	t0 := time.Now()
	for p := 1; p <= projects; p++ {
		if err := st.db.Create(&model.Project{Slug: fmt.Sprintf("proj-%d", p), Name: fmt.Sprintf("proj-%d", p)}).Error; err != nil {
			t.Fatal(err)
		}
		if err := st.db.Create(&model.ProjectDir{ProjectID: uint(p), HostName: "h", ProjectDirectory: fmt.Sprintf("/w/%d", p), AddedAt: time.Now()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	wfOf := func(i int) string { return fmt.Sprintf("wf-%d-%d", i%projects+1, (i/projects)%5) }
	var docs []model.ProjectDoc
	for i := 0; i < n(5000); i++ {
		body := g.text(1000 + g.rnd.Intn(2000))
		title := g.text(12)
		rawBytes += len(body) + len(title)
		docs = append(docs, model.ProjectDoc{WorkflowID: wfOf(i), Seq: nextSeq(), Path: fmt.Sprintf("d/%d.md", i), Title: title, Body: body,
			Kind: "note", Status: "draft", Hash: "h", Rev: 1, ProjectID: uint(i%projects + 1), CreatedBy: "human", UpdatedBy: "human"})
	}
	if err := st.db.CreateInBatches(&docs, 200).Error; err != nil {
		t.Fatal(err)
	}
	var tasks []model.WorkItem
	for i := 0; i < n(20000); i++ {
		title, desc, prog := g.text(30), g.text(300), g.text(100)
		rawBytes += len(title) + len(desc) + len(prog)
		tasks = append(tasks, model.WorkItem{WorkflowID: wfOf(i), BoardKey: ProjectBoardKey(uint(i%projects + 1)), Seq: nextSeq(), Title: title, Description: desc, Progress: prog,
			Kind: "feature", State: "todo", CreatedBy: "human"})
	}
	if err := st.db.CreateInBatches(&tasks, 500).Error; err != nil {
		t.Fatal(err)
	}
	var cfs []model.ConfirmItem
	for i := 0; i < n(5000); i++ {
		title, body := g.text(30), g.text(400)
		rawBytes += len(title) + len(body)
		cfs = append(cfs, model.ConfirmItem{WorkflowID: wfOf(i), Seq: nextSeq(), Kind: "decision", Title: title, Body: body, OptionsJSON: `[{"id":"a","label":"同意"},{"id":"b","label":"暂缓"}]`,
			Status: "answered", Risk: "L1", CreatedBy: "agent"})
	}
	if err := st.db.CreateInBatches(&cfs, 500).Error; err != nil {
		t.Fatal(err)
	}
	var sess []model.FeedbackSession
	for i := 0; i < n(20000); i++ {
		title, sum, resp := g.text(20), g.text(900), g.text(500)
		rawBytes += len(title) + len(sum) + len(resp)
		sess = append(sess, model.FeedbackSession{ID: fmt.Sprintf("sess-%08d", i), WorkflowID: wfOf(i), HostName: "h", ProjectDirectory: fmt.Sprintf("/w/%d", i%projects+1),
			Title: title, Summary: sum, ResponseText: resp, Status: "completed"})
	}
	if err := st.db.CreateInBatches(&sess, 500).Error; err != nil {
		t.Fatal(err)
	}
	groups := n(200)
	for i := 0; i < groups; i++ {
		if err := st.db.Create(&model.Conversation{ID: fmt.Sprintf("grp:%08x", i), Kind: model.ConversationKindGroup, Title: fmt.Sprintf("群 %d", i), ProjectID: strconv.Itoa(i%projects + 1), CreatedBy: "human"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	var chats []model.ChatMessage
	for i := 0; i < n(50000); i++ {
		body := g.text(80 + g.rnd.Intn(120))
		rawBytes += len(body)
		chats = append(chats, model.ChatMessage{ConversationID: fmt.Sprintf("grp:%08x", i%groups), Seq: int64(i/groups + 1), SenderKind: "workflow", SenderRef: wfOf(i), Kind: "text", Body: body})
	}
	if err := st.db.CreateInBatches(&chats, 1000).Error; err != nil {
		t.Fatal(err)
	}
	total := len(docs) + len(tasks) + len(cfs) + len(sess) + len(chats)
	t.Logf("灌入 %d 行，原文约 %.1f MB，用时 %v", total, float64(rawBytes)/1e6, time.Since(t0).Round(time.Millisecond))

	var pageCount, pageSize int64
	_ = st.db.Raw("PRAGMA page_count").Scan(&pageCount).Error
	_ = st.db.Raw("PRAGMA page_size").Scan(&pageSize).Error
	dbBefore := pageCount * pageSize

	// ---- 回填 ----
	if err := st.SetSearchIndexEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	t1 := time.Now()
	if err := st.SyncSearchIndex(ctx); err != nil {
		t.Fatal(err)
	}
	backfill := time.Since(t1)
	_ = st.db.Raw("PRAGMA page_count").Scan(&pageCount).Error
	dbAfter := pageCount * pageSize
	t.Logf("回填 %d 行用时 %v（%.0f 行/秒）；库文件 %.1f MB → %.1f MB，索引净增 %.1f MB = 原文的 %.2f 倍",
		total, backfill.Round(time.Millisecond), float64(total)/backfill.Seconds(),
		float64(dbBefore)/1e6, float64(dbAfter)/1e6, float64(dbAfter-dbBefore)/1e6, float64(dbAfter-dbBefore)/float64(rawBytes))
	var parts []struct {
		Name string
		Size int64
	}
	if err := st.db.Raw("SELECT name, SUM(pgsize) AS size FROM dbstat WHERE name LIKE 'search_%' GROUP BY name ORDER BY size DESC").Scan(&parts).Error; err == nil {
		for _, p := range parts {
			t.Logf("  %-28s %8.2f MB", p.Name, float64(p.Size)/1e6)
		}
	}

	// ---- 查询延迟 ----
	pick := func() string { return g.zhWords[g.zipfZh.Uint64()] }
	type qcase struct {
		name string
		mk   func() SearchQuery
	}
	cases := []qcase{
		{"高频二字词", func() SearchQuery { return SearchQuery{Q: g.zhWords[g.rnd.Intn(30)][:6]} }},
		{"常见词", func() SearchQuery { return SearchQuery{Q: pick()} }},
		{"长尾词", func() SearchQuery { return SearchQuery{Q: g.zhWords[500+g.rnd.Intn(2000)]} }},
		{"两个词 AND", func() SearchQuery { return SearchQuery{Q: pick() + " " + pick()} }},
		{"英文词", func() SearchQuery { return SearchQuery{Q: perfWordsEN[g.zipfEn.Uint64()]} }},
		{"英文前缀", func() SearchQuery { w := perfWordsEN[g.zipfEn.Uint64()]; return SearchQuery{Q: w[:min(len(w), 4)]} }},
		{"限定项目", func() SearchQuery { return SearchQuery{Q: pick(), ProjectID: uint(1 + g.rnd.Intn(projects))} }},
		{"限定类型 doc", func() SearchQuery { return SearchQuery{Q: pick(), Kinds: []string{"doc"}} }},
		{"限定类型 chat", func() SearchQuery { return SearchQuery{Q: pick(), Kinds: []string{"chat"}} }},
	}
	for range cases { // 预热
		_, _ = st.Search(ctx, SearchQuery{Q: pick()})
	}
	worst := time.Duration(0)
	for _, c := range cases {
		var ds []time.Duration
		hitsTotal := 0
		for i := 0; i < 60; i++ {
			q := c.mk()
			q.Limit = 20
			s := time.Now()
			res, err := st.Search(ctx, q)
			ds = append(ds, time.Since(s))
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			hitsTotal += len(res.Hits)
		}
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		t.Logf("查询 %-12s p50=%-8v p95=%-8v max=%-8v 平均命中 %.1f", c.name, pct(ds, .5).Round(10*time.Microsecond), pct(ds, .95).Round(10*time.Microsecond), ds[len(ds)-1].Round(10*time.Microsecond), float64(hitsTotal)/60)
		if ds[len(ds)-1] > worst {
			worst = ds[len(ds)-1]
		}
	}

	// 项目范围的解析（工作流名单、群名单）与 FTS 查询无关，单独量一下：它的代价随会话数增长，规模上去后要留意。
	var sd []time.Duration
	for i := 0; i < 60; i++ {
		s := time.Now()
		if _, err := st.resolveSearchScope(ctx, SearchQuery{ProjectID: uint(1 + g.rnd.Intn(projects))}); err != nil {
			t.Fatal(err)
		}
		sd = append(sd, time.Since(s))
	}
	sort.Slice(sd, func(i, j int) bool { return sd[i] < sd[j] })
	t.Logf("项目范围解析       p50=%-8v p95=%-8v max=%v", pct(sd, .5).Round(10*time.Microsecond), pct(sd, .95).Round(10*time.Microsecond), sd[len(sd)-1].Round(10*time.Microsecond))

	// ---- 逐条写入的开销 ----
	const edits = 300
	var editNs int64
	for i := 0; i < edits; i++ {
		d := docs[g.rnd.Intn(len(docs))]
		s := time.Now()
		if err := st.db.Model(&model.ProjectDoc{}).Where("id = ?", d.ID).Update("body", g.text(1500)).Error; err != nil {
			t.Fatal(err)
		}
		editNs += time.Since(s).Nanoseconds()
	}
	s := time.Now()
	if err := st.search.drain(ctx, SearchKinds, true, 0); err != nil {
		t.Fatal(err)
	}
	t.Logf("编辑 %d 篇文档：业务写入平均 %v/次（含回调标脏），同步进索引共 %v（%v/篇）", edits, time.Duration(editNs/edits).Round(10*time.Microsecond),
		time.Since(s).Round(time.Millisecond), (time.Since(s) / edits).Round(10*time.Microsecond))

	// ---- 后台回填期间前台查询的最坏延迟（I7） ----
	// 重新建一遍索引（整体重建），前台同时不停地查询：看查询被后台批次挡住的最坏时间。
	var stop atomic.Bool
	var mu sync.Mutex
	var qlat []time.Duration
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			q := SearchQuery{Q: pick(), Limit: 20}
			s := time.Now()
			if _, err := st.Search(ctx, q); err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			qlat = append(qlat, time.Since(s))
			mu.Unlock()
			time.Sleep(5 * time.Millisecond)
		}
	}()
	t2 := time.Now()
	if err := st.search.rebuild(ctx, searchPace); err != nil {
		t.Fatal(err)
	}
	rebuildDur := time.Since(t2)
	stop.Store(true)
	wg.Wait()
	sort.Slice(qlat, func(i, j int) bool { return qlat[i] < qlat[j] })
	t.Logf("后台整体重建 %v（带 %v 的批间让出）期间前台 %d 次查询：p50=%v p95=%v max=%v",
		rebuildDur.Round(time.Millisecond), searchPace, len(qlat), pct(qlat, .5).Round(10*time.Microsecond), pct(qlat, .95).Round(10*time.Microsecond), qlat[len(qlat)-1].Round(10*time.Microsecond))
	t.Logf("静态查询最坏 %v", worst.Round(10*time.Microsecond))
}
