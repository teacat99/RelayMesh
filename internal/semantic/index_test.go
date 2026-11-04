package semantic

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"sync"
	"testing"
)

func randUnit(r *rand.Rand, dims int) []float32 {
	v := make([]float32, dims)
	var n float64
	for i := range v {
		v[i] = float32(r.NormFloat64())
		n += float64(v[i]) * float64(v[i])
	}
	n = math.Sqrt(n)
	for i := range v {
		v[i] = float32(float64(v[i]) / n)
	}
	return v
}

func toVec(t testing.TB, seq int, v []float32) Vec {
	t.Helper()
	q, s, err := Quantize(v)
	if err != nil {
		t.Fatal(err)
	}
	return Vec{Seq: seq, Scale: s, Q: q}
}

func mkMeta(kind, ref string) Meta {
	return Meta{Kind: kind, Ref: ref, WorkflowID: "wf-" + ref, ProjectID: 1}
}

func TestIndexApplyRemoveAccounting(t *testing.T) {
	const dims = 16
	r := rand.New(rand.NewSource(1))
	ix := NewIndex("m|16", dims)
	model := map[Key]int{}
	kinds := []string{"doc", "task", "chat"}
	for step := 0; step < 3000; step++ {
		k := Key{kinds[r.Intn(len(kinds))], fmt.Sprintf("r%d", r.Intn(40))}
		switch r.Intn(3) {
		case 0, 1: // 新增 / 替换（0..4 块；0 块等于删除）
			n := r.Intn(5)
			chunks := make([]Vec, n)
			for i := range chunks {
				chunks[i] = toVec(t, i, randUnit(r, dims))
			}
			if err := ix.Apply(mkMeta(k.Kind, k.Ref), chunks); err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				delete(model, k)
			} else {
				model[k] = n
			}
		case 2:
			got := ix.Remove(k)
			_, had := model[k]
			if (got == 1) != had {
				t.Fatalf("step %d：Remove(%v) 返回 %d，模型里%v", step, k, got, had)
			}
			delete(model, k)
		}
		if step%50 == 0 || step == 2999 {
			entries, chunks := ix.Len()
			want := 0
			for _, n := range model {
				want += n
			}
			if entries != len(model) || chunks != want {
				t.Fatalf("step %d：索引 %d 条目 %d 块，模型 %d / %d", step, entries, chunks, len(model), want)
			}
			keys := ix.Keys()
			if len(keys) != len(model) {
				t.Fatalf("step %d：Keys 数量不一致", step)
			}
			for _, kk := range keys {
				if _, ok := model[kk]; !ok {
					t.Fatalf("step %d：索引里多出 %v", step, kk)
				}
				if m, ok := ix.Has(kk.Kind, kk.Ref); !ok || m.Kind != kk.Kind || m.Ref != kk.Ref {
					t.Fatalf("step %d：Has(%v) 与 pos 不一致：%+v", step, kk, m)
				}
			}
			if ix.Bytes() != int64(want)*dims {
				t.Fatalf("step %d：Bytes 不对：%d", step, ix.Bytes())
			}
		}
	}
	ix.Clear()
	if e, c := ix.Len(); e != 0 || c != 0 {
		t.Fatal("Clear 之后应为空")
	}
}

func TestIndexRejectsWrongDims(t *testing.T) {
	ix := NewIndex("m|8", 8)
	good := toVec(t, 0, randUnit(rand.New(rand.NewSource(2)), 8))
	if err := ix.Apply(mkMeta("doc", "1"), []Vec{good}); err != nil {
		t.Fatal(err)
	}
	bad := toVec(t, 1, randUnit(rand.New(rand.NewSource(3)), 4))
	if err := ix.Apply(mkMeta("doc", "2"), []Vec{bad}); err != ErrDimMismatch {
		t.Fatalf("维度不符应拒绝：%v", err)
	}
	// 混着对错的一批整体拒绝，不留下半个条目
	if err := ix.Apply(mkMeta("doc", "1"), []Vec{good, bad}); err != ErrDimMismatch {
		t.Fatalf("混入错误维度应整体拒绝：%v", err)
	}
	if e, c := ix.Len(); e != 1 || c != 1 {
		t.Fatalf("被拒绝的写入不该改动索引：%d/%d", e, c)
	}
	if _, err := ix.Search(make([]float32, 4), 3, 0, nil); err != ErrDimMismatch {
		t.Fatalf("查询维度不符应报错：%v", err)
	}
	if _, err := ix.Search(make([]float32, 8), 3, 0, nil); err != ErrBadVector {
		t.Fatalf("全零查询向量应报错：%v", err)
	}
	if hits, err := ix.Search(randUnit(rand.New(rand.NewSource(4)), 8), 0, 0, nil); err != nil || hits != nil {
		t.Fatal("k<=0 应返回空")
	}
}

func TestIndexSearchMatchesBruteForce(t *testing.T) {
	const dims, nEntries, queries, k = 128, 600, 30, 10
	r := rand.New(rand.NewSource(7))
	ix := NewIndex("m|128", dims)
	type ent struct {
		key  Key
		vecs [][]float32
	}
	ents := make([]ent, nEntries)
	for i := range ents {
		n := 1 + r.Intn(4)
		e := ent{key: Key{"doc", fmt.Sprintf("%04d", i)}}
		chunks := make([]Vec, n)
		for j := 0; j < n; j++ {
			v := randUnit(r, dims)
			e.vecs = append(e.vecs, v)
			chunks[j] = toVec(t, j, v)
		}
		ents[i] = e
		if err := ix.Apply(mkMeta("doc", e.key.Ref), chunks); err != nil {
			t.Fatal(err)
		}
	}
	var overlapSum float64
	for qi := 0; qi < queries; qi++ {
		q := randUnit(r, dims)
		type sc struct {
			ref string
			s   float64
		}
		var exact []sc
		for _, e := range ents {
			best := -2.0
			for _, v := range e.vecs {
				if c := cosine(q, v); c > best {
					best = c
				}
			}
			exact = append(exact, sc{e.key.Ref, best})
		}
		sort.Slice(exact, func(i, j int) bool { return exact[i].s > exact[j].s })
		hits, err := ix.Search(q, k, -1, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) != k {
			t.Fatalf("应返回 %d 条：%d", k, len(hits))
		}
		want := map[string]float64{}
		for _, e := range exact[:k] {
			want[e.ref] = e.s
		}
		overlap := 0
		for i, h := range hits {
			if _, ok := want[h.Meta.Ref]; ok {
				overlap++
			}
			if i > 0 && hits[i-1].Score < h.Score {
				t.Fatalf("结果应按分数降序：%v", hits)
			}
		}
		overlapSum += float64(overlap) / k
		// 分数与浮点余弦的误差
		for _, h := range hits {
			for _, e := range exact {
				if e.ref == h.Meta.Ref && math.Abs(float64(h.Score)-e.s) > 0.03 {
					t.Fatalf("分数误差过大：%s 量化 %.4f 精确 %.4f", e.ref, h.Score, e.s)
				}
			}
		}
	}
	if avg := overlapSum / queries; avg < 0.9 {
		t.Fatalf("Top-%d 与精确结果平均重合率 %.3f < 0.9", k, avg)
	}
}

func TestIndexSearchSelfIsTopWithBestChunk(t *testing.T) {
	const dims = 64
	r := rand.New(rand.NewSource(11))
	ix := NewIndex("m|64", dims)
	target := randUnit(r, dims)
	// 目标条目有 3 块，第 2 块是目标向量本身
	chunks := []Vec{toVec(t, 0, randUnit(r, dims)), toVec(t, 1, randUnit(r, dims)), toVec(t, 2, target)}
	if err := ix.Apply(mkMeta("doc", "target"), chunks); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if err := ix.Apply(mkMeta("doc", fmt.Sprintf("noise-%d", i)), []Vec{toVec(t, 0, randUnit(r, dims))}); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := ix.Search(target, 3, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].Meta.Ref != "target" || hits[0].Seq != 2 || hits[0].Score < 0.98 {
		t.Fatalf("自己应排第一、且命中第 2 块：%+v", hits)
	}
}

func TestIndexSearchFilterMinScoreAndTies(t *testing.T) {
	const dims = 32
	r := rand.New(rand.NewSource(13))
	ix := NewIndex("m|32", dims)
	same := randUnit(r, dims)
	// 5 个条目向量完全相同：同分，必须按 (类型, ref) 升序，且与插入顺序无关
	order := []Key{{"task", "9"}, {"doc", "b"}, {"doc", "a"}, {"chat", "z/0"}, {"doc", "c"}}
	for _, k := range order {
		if err := ix.Apply(mkMeta(k.Kind, k.Ref), []Vec{toVec(t, 0, same)}); err != nil {
			t.Fatal(err)
		}
	}
	other := randUnit(r, dims)
	if err := ix.Apply(mkMeta("doc", "other"), []Vec{toVec(t, 0, other)}); err != nil {
		t.Fatal(err)
	}
	hits, err := ix.Search(same, 5, 0.9, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range hits {
		got = append(got, h.Meta.Kind+"/"+h.Meta.Ref)
	}
	want := []string{"chat/z/0", "doc/a", "doc/b", "doc/c", "task/9"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("同分应按 (类型, ref) 升序：got %v want %v", got, want)
	}
	// 范围过滤：最像的被排除时不得出现
	hits, _ = ix.Search(same, 5, 0.9, func(m Meta) bool { return m.Kind != "doc" })
	for _, h := range hits {
		if h.Meta.Kind == "doc" {
			t.Fatalf("被过滤的条目不该出现：%+v", h)
		}
	}
	if len(hits) != 2 {
		t.Fatalf("过滤掉 doc 后应剩 chat 与 task：%d", len(hits))
	}
	// 最低分：无关条目被挡掉；全部低于时返回空
	hits, _ = ix.Search(same, 10, 0.9, nil)
	for _, h := range hits {
		if h.Meta.Ref == "other" {
			t.Fatal("低于最低分的条目不该返回")
		}
	}
	if hits, _ = ix.Search(same, 10, 1.01, nil); len(hits) != 0 {
		t.Fatalf("最低分高于一切时应为空：%d", len(hits))
	}
	// k 大于条目数
	if hits, _ = ix.Search(same, 100, -1, nil); len(hits) != 6 {
		t.Fatalf("k 大于条目数应返回全部：%d", len(hits))
	}
}

func TestIndexParallelEqualsSerial(t *testing.T) {
	const dims = 32
	r := rand.New(rand.NewSource(17))
	ix := NewIndex("m|32", dims)
	for i := 0; i < 700; i++ {
		n := 1 + r.Intn(3)
		chunks := make([]Vec, n)
		for j := range chunks {
			chunks[j] = toVec(t, j, randUnit(r, dims))
		}
		// 故意造一些完全相同的向量，覆盖并行合并时的同分稳定性
		if i%50 == 0 {
			chunks = []Vec{toVec(t, 0, randUnit(rand.New(rand.NewSource(99)), dims))}
		}
		if err := ix.Apply(mkMeta("doc", fmt.Sprintf("%04d", i)), chunks); err != nil {
			t.Fatal(err)
		}
	}
	for qi := 0; qi < 10; qi++ {
		q := randUnit(r, dims)
		ix.workers = 1
		serial, err := ix.Search(q, 15, -1, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range []int{2, 3, 4, 8} {
			ix.workers = w
			par, err := ix.Search(q, 15, -1, nil)
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(par) != fmt.Sprint(serial) {
				t.Fatalf("workers=%d 与串行结果不一致：\n%v\n%v", w, par, serial)
			}
		}
	}
}

func TestIndexConcurrentReadWrite(t *testing.T) {
	const dims = 16
	ix := NewIndex("m|16", dims)
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(w)))
			for i := 0; i < 300; i++ {
				ref := fmt.Sprintf("%d", r.Intn(30))
				switch r.Intn(3) {
				case 0, 1:
					_ = ix.Apply(mkMeta("doc", ref), []Vec{toVec(t, 0, randUnit(r, dims)), toVec(t, 1, randUnit(r, dims))})
				default:
					ix.Remove(Key{"doc", ref})
				}
			}
		}(w)
	}
	for s := 0; s < 4; s++ {
		wg.Add(1)
		go func(s int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(100 + s)))
			for i := 0; i < 200; i++ {
				if _, err := ix.Search(randUnit(r, dims), 5, -1, func(m Meta) bool { return m.ProjectID == 1 }); err != nil {
					t.Error(err)
					return
				}
				ix.Len()
				ix.Keys()
			}
		}(s)
	}
	wg.Wait()
	// 并发结束后内部一致：块数等于各条目之和
	entries, chunks := ix.Len()
	if chunks != entries*2 {
		t.Fatalf("块数应为条目数的 2 倍：%d / %d", entries, chunks)
	}
}

// BenchmarkSearch100kChunks1024 记录 10 万块 × 1024 维一次全量扫描的真实耗时（design §5 的估算要用它核对）。
func BenchmarkSearch100kChunks1024(b *testing.B) {
	const dims, nEntries, perEntry = 1024, 20000, 5
	r := rand.New(rand.NewSource(1))
	ix := NewIndex("m|1024", dims)
	for i := 0; i < nEntries; i++ {
		chunks := make([]Vec, perEntry)
		for j := range chunks {
			chunks[j] = toVec(b, j, randUnit(r, dims))
		}
		if err := ix.Apply(mkMeta("doc", fmt.Sprintf("%06d", i)), chunks); err != nil {
			b.Fatal(err)
		}
	}
	q := randUnit(r, dims)
	for _, w := range []int{1, 4} {
		b.Run(fmt.Sprintf("workers=%d", w), func(b *testing.B) {
			ix.workers = w
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := ix.Search(q, 30, 0.2, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
