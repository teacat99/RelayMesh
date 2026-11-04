package semantic

import (
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 单条上限提高（#276 / Q154）与「未完整嵌入的条目」明细的测试。
//
// 测试要改单条上限（DefaultParams.MaxChunks，运行期间只读）：
//   - 创建控制器之前先用 withEntryCap 改：它的 Cleanup 注册得比控制器的早，所以在控制器关闭之后才还原；
//   - 想在运行中途「升级到新上限」用 recap：先关总开关（工作协程退出）、改上限、再打开，期间没有任何协程在读它。

func withEntryCap(t *testing.T, n int) {
	t.Helper()
	old := DefaultParams.MaxChunks
	DefaultParams.MaxChunks = n
	t.Cleanup(func() { DefaultParams.MaxChunks = old })
}

func (e *ctlEnv) stop() {
	e.t.Helper()
	if _, err := e.ctl.SetEnabled(e.ctx, false); err != nil {
		e.t.Fatal(err)
	}
}

func (e *ctlEnv) start() {
	e.t.Helper()
	if _, err := e.ctl.SetEnabled(e.ctx, true); err != nil {
		e.t.Fatal(err)
	}
}

// recap 模拟「升级到新上限之后第一次启动」。
func (e *ctlEnv) recap(n int) {
	e.t.Helper()
	e.stop()
	DefaultParams.MaxChunks = n
	e.start()
}

func (e *ctlEnv) incomplete() *IncompleteList {
	e.t.Helper()
	l, err := e.ctl.Incomplete(e.ctx)
	e.must(err)
	return l
}

// fullChunkCount 是一个条目在「不限上限」时会被切成多少块（用与流水线相同的 Prepare 取标题与行）。
func (e *ctlEnv) fullChunkCount(kind, ref string) int {
	e.t.Helper()
	ts, err := e.st.SemanticLoad(e.ctx, kind, []string{ref})
	e.must(err)
	if len(ts) != 1 {
		e.t.Fatalf("回源读不到 %s:%s", kind, ref)
	}
	p := Prepare(&ts[0])
	unlimited := DefaultParams
	unlimited.MaxChunks = 0
	return len(Build(p.Title, p.Lines, unlimited).Chunks)
}

// ---- 切块：提高上限不改变已有的块 ----

// 提高上限的两个前提：文本哈希与上限无关（V4 比的就是它），前 k 块的内容与块哈希在更高的上限下一字不变（向量按块哈希复用）。
func TestRaisingTheCapKeepsThePrefixAndTheTextHash(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for i := 0; i < 60; i++ {
		title := "标题" + strconv.Itoa(i)
		var lines []string
		for j, n := 0, 1+r.Intn(6); j < n; j++ {
			lines = append(lines, filler(i*10+j, 100+r.Intn(2500)))
		}
		small, big, unlimited := DefaultParams, DefaultParams, DefaultParams
		small.MaxChunks = 1 + r.Intn(4)
		big.MaxChunks = small.MaxChunks + 1 + r.Intn(6)
		unlimited.MaxChunks = 0
		a, b, u := Build(title, lines, small), Build(title, lines, big), Build(title, lines, unlimited)

		if a.TextHash != b.TextHash || a.TextHash != u.TextHash {
			t.Fatalf("#%d 文本哈希不该随上限变化：%s / %s / %s", i, a.TextHash, b.TextHash, u.TextHash)
		}
		if want := min(len(u.Chunks), small.MaxChunks); len(a.Chunks) != want {
			t.Fatalf("#%d 上限 %d：应有 %d 块，实际 %d", i, small.MaxChunks, want, len(a.Chunks))
		}
		if a.Truncated != (len(u.Chunks) > small.MaxChunks) || b.Truncated != (len(u.Chunks) > big.MaxChunks) {
			t.Fatalf("#%d 截断标记不对：总 %d 块，上限 %d / %d，标记 %v / %v", i, len(u.Chunks), small.MaxChunks, big.MaxChunks, a.Truncated, b.Truncated)
		}
		if len(b.Chunks) < len(a.Chunks) {
			t.Fatalf("#%d 上限更高块数不该更少：%d → %d", i, len(a.Chunks), len(b.Chunks))
		}
		for k, c := range a.Chunks {
			if b.Chunks[k].Hash != c.Hash || b.Chunks[k].Seq != c.Seq || b.Chunks[k].Text != c.Text {
				t.Fatalf("#%d 第 %d 块在更高的上限下变了：块哈希不能变，否则向量复用失效、查询回源校验也对不上", i, k)
			}
		}
	}
}

func TestEntryCapRules(t *testing.T) {
	withEntryCap(t, 600)
	const sig = "m|64"
	info := store.SemanticSourceInfo{FP: "fp"}
	ok := func(mut func(*model.EmbedEntry)) model.EmbedEntry {
		e := model.EmbedEntry{State: "ok", Sig: sig, FP: "fp", Chunks: 10}
		mut(&e)
		return e
	}
	cases := []struct {
		name       string
		e          model.EmbedEntry
		up, stale  bool
		capStale   bool
		reason     string
		wantEffCap int
	}{
		{"旧数据（chunk_cap=0）被截断 → 待办", ok(func(e *model.EmbedEntry) { e.Truncated, e.Chunks = true, 200 }), false, false, true, ReasonTruncated, 200},
		{"旧数据没被截断 → 不受上限影响", ok(func(e *model.EmbedEntry) {}), true, false, false, "", 200},
		{"明确记着 200 的被截断条目 → 待办", ok(func(e *model.EmbedEntry) { e.Truncated, e.Chunks, e.ChunkCap = true, 200, 200 }), false, false, true, ReasonTruncated, 200},
		{"已按当前上限做过、仍被截断 → 不反复重做", ok(func(e *model.EmbedEntry) { e.Truncated, e.Chunks, e.ChunkCap = true, 600, 600 }), true, false, false, ReasonTruncated, 600},
		{"之后上限被调低 → 不动已有的", ok(func(e *model.EmbedEntry) { e.Truncated, e.Chunks, e.ChunkCap = true, 800, 800 }), true, false, false, ReasonTruncated, 800},
		{"补后半部分被拒绝后（块数不足上限）→ 不重做，明细里单独一类", ok(func(e *model.EmbedEntry) { e.Truncated, e.Chunks, e.ChunkCap = true, 200, 600 }), true, false, false, ReasonTailRejected, 600},
		{"签名不同 → 走「需要重建」，不是上限待办", ok(func(e *model.EmbedEntry) { e.Truncated, e.Chunks, e.Sig = true, 200, "m|128" }), false, true, true, "", 200},
		{"被截断但版本戳变了 → 待办（与上限无关）", ok(func(e *model.EmbedEntry) { e.Truncated, e.Chunks, e.ChunkCap, e.FP = true, 600, 600, "old" }), false, false, false, ReasonTruncated, 600},
		{"内容太短（skipped）不受上限影响", model.EmbedEntry{State: "skipped", FP: "fp", Truncated: true}, true, false, false, ReasonTooShort, 200},
		{"服务拒绝（failed|）不受上限影响", model.EmbedEntry{State: "skipped", FP: "fp", Sig: failedSigPrefix + sig, Truncated: true}, true, false, false, ReasonRejected, 200},
	}
	for _, c := range cases {
		up, stale, _ := entryUpToDate(c.e, info, sig)
		if up != c.up || stale != c.stale {
			t.Errorf("%s：entryUpToDate = (%v, %v)，应为 (%v, %v)", c.name, up, stale, c.up, c.stale)
		}
		if got := entryCapStale(c.e); got != c.capStale {
			t.Errorf("%s：entryCapStale = %v，应为 %v", c.name, got, c.capStale)
		}
		if got := entryChunkCap(c.e); got != c.wantEffCap {
			t.Errorf("%s：entryChunkCap = %d，应为 %d", c.name, got, c.wantEffCap)
		}
		if got := incompleteReason(c.e, sig); got != c.reason {
			t.Errorf("%s：incompleteReason = %q，应为 %q", c.name, got, c.reason)
		}
	}
}

// ---- 流水线：只重做被截断的条目、复用前半部分的向量 ----

func TestRaisingTheCapRedoesOnlyTruncatedEntriesAndReusesTheirVectors(t *testing.T) {
	withEntryCap(t, 3)
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	long := e.doc("wf-a", p.ID, "超长文档", filler(31, 4000))
	small := e.doc("wf-a", p.ID, "普通文档", longBody+"mk-small")
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()

	total := e.fullChunkCount("doc", uid(long.ID))
	if total < 8 {
		t.Fatalf("夹具应至少切成 8 块，实际 %d", total)
	}
	before := e.entries()["doc"]
	lb, sb := before[uid(long.ID)], before[uid(small.ID)]
	if !lb.Truncated || lb.Chunks != 3 || lb.ChunkCap != 3 {
		t.Fatalf("上限 3 时超长文档应只嵌入 3 块并记下上限：%+v", lb)
	}
	if sb.Truncated || sb.ChunkCap != 3 {
		t.Fatalf("普通文档不该被截断：%+v", sb)
	}

	// 升到 6：只有被截断的那条重做，而且只发新增的 3 块（前 3 块按块哈希复用）
	e.fake.Reset()
	e.recap(6)
	waitFor(t, "超长文档按新上限重做", 20*time.Second, func() bool { return e.entries()["doc"][uid(long.ID)].ChunkCap == 6 })
	e.waitCovered()
	after := e.entries()["doc"]
	la, sa := after[uid(long.ID)], after[uid(small.ID)]
	if la.Chunks != 6 || !la.Truncated || la.State != "ok" || la.Sig != lb.Sig || la.TextHash != lb.TextHash {
		t.Fatalf("上限 6 时应有 6 块、仍被截断、文本哈希不变：%+v", la)
	}
	if got := len(e.fake.Inputs()); got != 3 {
		t.Fatalf("应只外发新增的 3 块（前 3 块复用）；实际外发 %d 块", got)
	}
	if strings.Contains(e.sent(), "mk-small") {
		t.Fatal("没被截断的条目不该重新外发")
	}
	if !sa.UpdatedAt.Equal(sb.UpdatedAt) || sa.ChunkCap != 3 || sa.Chunks != sb.Chunks {
		t.Fatalf("没被截断的条目应一个字都不动：%+v → %+v", sb, sa)
	}
	vecs, err := e.st.SemanticChunkVectors(e.ctx, "doc", uid(long.ID))
	e.must(err)
	if len(vecs) != 6 {
		t.Fatalf("库里应有 6 块向量，实际 %d", len(vecs))
	}

	// 已经按新上限做过：不会每一轮都重做
	reqs := e.fake.Requests()
	e.ctl.Rescan()
	time.Sleep(250 * time.Millisecond)
	if e.fake.Requests() != reqs {
		t.Fatalf("已按当前上限处理过的条目不该反复重做：%d → %d 次请求", reqs, e.fake.Requests())
	}

	// 升到足够高：补完，不再被截断
	e.fake.Reset()
	e.recap(total + 5)
	waitFor(t, "补完后半部分", 20*time.Second, func() bool { return e.entries()["doc"][uid(long.ID)].ChunkCap == total+5 })
	e.waitCovered()
	la = e.entries()["doc"][uid(long.ID)]
	if la.Truncated || la.Chunks != total {
		t.Fatalf("上限够高时应补完全部 %d 块且不再被截断：%+v", total, la)
	}
	if got := len(e.fake.Inputs()); got != total-6 {
		t.Fatalf("应只外发还缺的 %d 块；实际 %d 块", total-6, got)
	}
	if st := e.status(false); st.Truncated != 0 {
		t.Fatalf("状态里不该再有被截断的条目：%+v", st)
	}
	if l := e.incomplete(); l.Total != 0 {
		t.Fatalf("明细应为空：%+v", l)
	}
}

// 「文本没变、只是源行变了」平时只更新版本戳、不外发；被截断且上限提高了的条目不能被这条捷径吞掉。
func TestCapRedoIsNotSwallowedByTheTextUnchangedShortcut(t *testing.T) {
	withEntryCap(t, 3)
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	d := e.doc("wf-a", p.ID, "超长文档", filler(32, 4000))
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	before := e.entries()["doc"][uid(d.ID)]

	e.stop()
	DefaultParams.MaxChunks = 6
	e.must(e.db.Model(&model.ProjectDoc{}).Where("id = ?", d.ID).Updates(map[string]any{"status": "review", "updated_at": time.Now().Add(time.Hour)}).Error)
	e.start()
	waitFor(t, "补上后半部分", 20*time.Second, func() bool { return e.entries()["doc"][uid(d.ID)].Chunks == 6 })
	after := e.entries()["doc"][uid(d.ID)]
	if after.FP == before.FP || after.ChunkCap != 6 || after.TextHash != before.TextHash {
		t.Fatalf("版本戳应已更新、记下新上限、文本哈希不变：%+v → %+v", before, after)
	}
}

// 补后半部分时被服务拒绝：原来嵌好的前半部分仍然有效，不能整条丢掉；而且不会每一轮都重试。
func TestCapRedoRejectedByTheServiceKeepsTheOldVectorsAndDoesNotRetry(t *testing.T) {
	withEntryCap(t, 3)
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	d := e.doc("wf-a", p.ID, "后半部分会被拒绝的文档", filler(33, 2200)+"DANGERWORD"+filler(34, 1800))
	ref := uid(d.ID)
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()

	// 夹具前提：关键字不在前 3 块里（第一次嵌入不受影响），但在前 6 块里（补后半部分时会撞上）
	ts, err := e.st.SemanticLoad(e.ctx, "doc", []string{ref})
	e.must(err)
	pr := Prepare(&ts[0])
	unlimited := DefaultParams
	unlimited.MaxChunks = 0
	hit := -1
	for _, c := range Build(pr.Title, pr.Lines, unlimited).Chunks {
		if strings.Contains(c.Text, "DANGERWORD") && (hit < 0 || c.Seq < hit) {
			hit = c.Seq
		}
	}
	if hit < 3 || hit >= 6 {
		t.Fatalf("夹具不对：关键字应首次出现在第 4～6 块（下标 3～5），实际下标 %d", hit)
	}

	before := e.entries()["doc"][ref]
	oldVecs, err := e.st.SemanticChunkVectors(e.ctx, "doc", ref)
	e.must(err)
	if before.Chunks != 3 || !before.Truncated || len(oldVecs) != 3 {
		t.Fatalf("上限 3 时应只嵌入 3 块：%+v（向量 %d）", before, len(oldVecs))
	}

	e.fake.RejectContaining("DANGERWORD")
	e.recap(6)
	waitFor(t, "按新上限试过一次", 20*time.Second, func() bool { return e.entries()["doc"][ref].ChunkCap == 6 })
	e.waitCovered()

	after := e.entries()["doc"][ref]
	if after.State != "ok" || strings.HasPrefix(after.Sig, failedSigPrefix) || after.Sig != before.Sig {
		t.Fatalf("被拒绝的是后半部分：条目应保持原状，不能变成「无法嵌入」：%+v", after)
	}
	if after.Chunks != 3 || !after.Truncated || after.TextHash != before.TextHash {
		t.Fatalf("前 3 块与截断标记应原样保留：%+v", after)
	}
	newVecs, err := e.st.SemanticChunkVectors(e.ctx, "doc", ref)
	e.must(err)
	if len(newVecs) != 3 {
		t.Fatalf("前 3 块向量应原样保留，实际 %d 块", len(newVecs))
	}
	for h, v := range oldVecs {
		nv, ok := newVecs[h]
		if !ok || nv.Scale != v.Scale || string(nv.Vec) != string(v.Vec) {
			t.Fatalf("块 %s 的向量被改动或丢失", h)
		}
	}
	if st := e.status(false); st.Failed != 0 || st.Entries != 1 {
		t.Fatalf("它不是「整条被拒绝」：%+v", st)
	}

	// 不会每一轮都重试
	reqs := e.fake.Requests()
	e.ctl.Rescan()
	time.Sleep(250 * time.Millisecond)
	if e.fake.Requests() != reqs {
		t.Fatalf("试过的上限不该反复重试：%d → %d 次请求", reqs, e.fake.Requests())
	}

	// 明细里单独一类，说明是后半部分被拒绝
	l := e.incomplete()
	if l.Total != 1 || len(l.Items) != 1 || l.Items[0].Reason != ReasonTailRejected || l.Items[0].Chunks != 3 || l.Items[0].ChunkCap != 6 || l.Items[0].Redo {
		t.Fatalf("明细应只有一条 tail_rejected：%+v", l)
	}
}

// ---- 明细 ----

func TestIncompleteListsEachReasonWithinTheConsentedScope(t *testing.T) {
	withEntryCap(t, 3)
	e := newCtlEnv(t)
	alpha := e.project("alpha", "wf-a")
	beta := e.project("beta", "wf-b")
	e.doc("wf-a", alpha.ID, "普通文档", longBody+"mk-ok")
	e.doc("wf-a", alpha.ID, "短", "太")
	e.doc("wf-a", alpha.ID, "会被服务拒绝的文档", longBody+"DANGERWORD")
	long := e.doc("wf-a", alpha.ID, "超长设计文档", filler(21, 4000))
	e.doc("wf-b", beta.ID, "另一个项目的超长文档", filler(22, 4000)) // 没勾选的项目：不外发、不入库、不列出
	e.fake.RejectContaining("DANGERWORD")
	e.enable([]string{"doc"}, alpha.ID)
	e.waitCovered()

	l := e.incomplete()
	if l.Total != 3 || l.More || len(l.Items) != 3 || l.EntryMaxChunks != 3 || l.MinRunes != DefaultParams.MinRunes {
		t.Fatalf("明细应有 3 条（截断 / 被拒绝 / 太短）：%+v", l)
	}
	if l.Counts[ReasonTruncated] != 1 || l.Counts[ReasonRejected] != 1 || l.Counts[ReasonTooShort] != 1 || l.Counts[ReasonTailRejected] != 0 || len(l.Counts) != 4 {
		t.Fatalf("各原因的条数不对：%+v", l.Counts)
	}
	wantOrder := []struct{ reason, title string }{
		{ReasonTruncated, "超长设计文档"}, {ReasonRejected, "会被服务拒绝的文档"}, {ReasonTooShort, "短"},
	}
	for i, w := range wantOrder {
		it := l.Items[i]
		if it.Reason != w.reason || it.Title != w.title || it.Kind != "doc" || len(it.Projects) != 1 || it.Projects[0] != "alpha" {
			t.Fatalf("第 %d 条应为 %s「%s」，属于 alpha：%+v", i, w.reason, w.title, it)
		}
	}
	if tr := l.Items[0]; tr.Ref != uid(long.ID) || tr.Chunks != 3 || tr.ChunkCap != 3 || tr.Redo {
		t.Fatalf("截断条目的细节不对：%+v", tr)
	}
	for _, it := range l.Items {
		if strings.Contains(it.Title, "另一个项目") {
			t.Fatalf("没勾选的项目的内容不该出现在明细里：%+v", it)
		}
	}

	// 升级之后、重做之前：截断条目标出「等待补上」
	e.stop()
	DefaultParams.MaxChunks = 6
	if l = e.incomplete(); !l.Items[0].Redo || l.Items[0].ChunkCap != 3 || l.EntryMaxChunks != 6 {
		t.Fatalf("上限提高之后，截断条目应标为等待重做：%+v", l.Items[0])
	}
	e.start()
	e.waitCovered()
	l = e.incomplete()
	if tr := l.Items[0]; tr.Reason != ReasonTruncated || tr.Redo || tr.Chunks != 6 || tr.ChunkCap != 6 {
		t.Fatalf("补完之后：%+v", tr)
	}

	// 换了嵌入模型：旧签名的向量不属于「没完整嵌入」（那是「等确认重建」，状态里另有横幅）；没有向量的两类仍然列出
	if _, err := e.emb.UpdateConfig(e.ctx, embedding.Update{Model: ptr("fake-model-2")}); err != nil {
		t.Fatal(err)
	}
	l = e.incomplete()
	if l.Counts[ReasonTruncated] != 0 || l.Counts[ReasonRejected] != 1 || l.Counts[ReasonTooShort] != 1 {
		t.Fatalf("换了模型之后旧签名的截断条目不该再列出：%+v", l.Counts)
	}
}

// 已经移出范围的内容（这里是被归档）在下一轮对账清掉它的向量之前，库里还留着条目：明细只列范围内现在仍然存在的。
func TestIncompleteSkipsEntriesThatLeftTheScope(t *testing.T) {
	withEntryCap(t, 3)
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	long := e.doc("wf-a", p.ID, "超长设计文档", filler(23, 4000))
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	if l := e.incomplete(); l.Total != 1 {
		t.Fatalf("归档之前应有 1 条：%+v", l)
	}
	e.stop() // 工作协程退出：条目还留在库里，没来得及被当成孤儿清掉
	e.must(e.db.Model(&model.ProjectDoc{}).Where("id = ?", long.ID).Update("status", model.DocStatusArchived).Error)
	if _, ok := e.entries()["doc"][uid(long.ID)]; !ok {
		t.Fatal("夹具前提：归档之后库里还留着这条的向量条目")
	}
	if l := e.incomplete(); l.Total != 0 || len(l.Items) != 0 || l.Counts[ReasonTruncated] != 0 {
		t.Fatalf("已移出范围的条目不该出现在明细里：%+v", l)
	}
}

// 提高单条上限不能改 chunkerVersion：文本哈希是查询时回源校验（V4）比对的东西，库里每个条目都存着它；
// 改了版本号（或清洗规则），所有已嵌入条目的哈希都对不上，每个命中都会被当成「内容变了」丢掉。
// 这里钉住一个样例的哈希：它变了就说明已有向量全部失效，必须是有意为之并配套迁移，而不是顺手改的。
func TestTextHashIsPinnedSoRaisingTheCapCannotInvalidateStoredHits(t *testing.T) {
	const want = "9229b21478bb20a204543e916020ecc9"
	got := Build("标题", []string{"这是一段足够长的正文，用来固定文本哈希。", "第二行也要足够长，才算有内容。"}, DefaultParams).TextHash
	if got != want {
		t.Fatalf("样例文本的哈希变了：%s（原来 %s）——这会让库里每个已嵌入条目的哈希对不上、所有命中被丢弃；上限变化不该碰它", got, want)
	}
	if chunkerVersion != "c1" {
		t.Fatalf("chunkerVersion 不该因为提高单条上限而改变：%s", chunkerVersion)
	}
}

// 对用户说过的两个数字：新上限 600 块，旧数据按 200 块算。
func TestEntryCapConstants(t *testing.T) {
	if EntryMaxChunks != 600 || LegacyEntryMaxChunks != 200 {
		t.Fatalf("单条上限是 600、旧数据按 200 算（对用户承诺的数字）：%d / %d", EntryMaxChunks, LegacyEntryMaxChunks)
	}
	if DefaultParams.MaxChunks != EntryMaxChunks {
		t.Fatalf("线上参数的单条上限应是 EntryMaxChunks：%d", DefaultParams.MaxChunks)
	}
	if entryChunkCap(model.EmbedEntry{}) != 200 || entryChunkCap(model.EmbedEntry{ChunkCap: 600}) != 600 {
		t.Fatal("chunk_cap = 0 按 200 算，否则按记下的值")
	}
}

func TestIncompleteListIsCappedAndStillReportsTheTotal(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	n := IncompleteListMax + 5
	for i := 0; i < n; i++ {
		e.doc("wf-a", p.ID, "短", "太")
	}
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	l := e.incomplete()
	if l.Total != n || !l.More || len(l.Items) != IncompleteListMax || l.Counts[ReasonTooShort] != n {
		t.Fatalf("应只列出前 %d 条、总数 %d：total=%d more=%v items=%d counts=%v", IncompleteListMax, n, l.Total, l.More, len(l.Items), l.Counts)
	}
	for _, it := range l.Items {
		if it.Title != "短" || len(it.Projects) != 1 {
			t.Fatalf("每条都应取到标题与项目：%+v", it)
		}
	}
	if e.fake.Requests() != 0 {
		t.Fatalf("太短的内容不外发：%d 次请求", e.fake.Requests())
	}
}

func TestIncompleteIsEmptyWithoutTickedProjects(t *testing.T) {
	e := newCtlEnv(t)
	l := e.incomplete()
	if l.Total != 0 || len(l.Items) != 0 || l.Items == nil || l.Counts == nil || len(l.Counts) != 4 || l.More {
		t.Fatalf("没有勾选项目时明细为空（但字段齐全，Items 不是 nil）：%+v", l)
	}
}

func TestIncompleteTitleIsRedactedAndChatSegmentsAreNumbered(t *testing.T) {
	secret := "sk-ABCDEFGHIJKLMNOPQRSTUVWX"
	t.Run("凭据被隐去", func(t *testing.T) {
		got := incompleteTitle(&store.SemanticText{Kind: "doc", Ref: "1", DisplayTitle: "含密钥 " + secret + " 的标题"})
		if strings.Contains(got, secret) {
			t.Fatalf("标题里的凭据应被隐去：%q", got)
		}
	})
	t.Run("长标题被截断", func(t *testing.T) {
		got := incompleteTitle(&store.SemanticText{Kind: "doc", Ref: "1", DisplayTitle: strings.Repeat("长", 500)})
		if n := len([]rune(got)); n != incompleteTitleMax {
			t.Fatalf("应截到 %d 个字符，实际 %d", incompleteTitleMax, n)
		}
	})
	t.Run("没有标题时退回路径", func(t *testing.T) {
		if got := incompleteTitle(&store.SemanticText{Kind: "doc", Ref: "1", Path: "notes/a.md"}); got != "notes/a.md" {
			t.Fatalf("得到 %q", got)
		}
	})
	t.Run("群消息段带段号", func(t *testing.T) {
		got := incompleteTitle(&store.SemanticText{Kind: store.SearchKindChat, Ref: "g-a/2", DisplayTitle: "甲群"})
		if got != "甲群（第 3 段）" {
			t.Fatalf("得到 %q", got)
		}
	})
}

// 明细用到的字段名固定下来：前端与 API 手册都按这些名字读。
func TestIncompleteReasonNamesAreStable(t *testing.T) {
	got := fmt.Sprint(incompleteReasons)
	if got != "[truncated tail_rejected rejected too_short]" {
		t.Fatalf("原因的名字与顺序是对外约定：%s", got)
	}
}
