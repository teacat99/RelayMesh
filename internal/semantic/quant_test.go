package semantic

import (
	"math"
	"math/rand"
	"sort"
	"testing"
)

func randVec(r *rand.Rand, dims int) []float32 {
	v := make([]float32, dims)
	for i := range v {
		v[i] = float32(r.NormFloat64())
	}
	return v
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func TestQuantizeRoundTripPreservesCosine(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, dims := range []int{16, 256, 512, 1024} {
		var worst float64
		for n := 0; n < 200; n++ {
			a, b := randVec(r, dims), randVec(r, dims)
			// 让 b 与 a 有相关性，余弦分布更像真实数据
			for i := range b {
				b[i] = 0.6*b[i] + 0.8*a[i]
			}
			qa, sa, err := Quantize(a)
			if err != nil {
				t.Fatal(err)
			}
			qb, sb, err := Quantize(b)
			if err != nil {
				t.Fatal(err)
			}
			got := float64(Score(Dot(qa, qb), sa, sb))
			want := cosine(a, b)
			if d := math.Abs(got - want); d > worst {
				worst = d
			}
		}
		// 维度越低量化误差越大；16 维只是边界，线上最低 256。
		limit := 0.02
		if dims < 128 {
			limit = 0.08
		}
		if worst > limit {
			t.Errorf("%d 维：量化后的余弦与浮点余弦最大相差 %.4f，超过 %.2f", dims, worst, limit)
		}
	}
}

func TestQuantizeKeepsTopResultsOfBruteForce(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	const dims, n, k = 256, 3000, 10
	type item struct {
		q  []int8
		s  float32
		fv []float32
	}
	corpus := make([]item, n)
	for i := range corpus {
		v := randVec(r, dims)
		q, s, err := Quantize(v)
		if err != nil {
			t.Fatal(err)
		}
		corpus[i] = item{q, s, v}
	}
	var overlapSum float64
	const queries = 50
	for qn := 0; qn < queries; qn++ {
		// 查询 = 语料中某条加噪声：真实场景里相关内容的余弦会明显高于随机内容。
		base := corpus[r.Intn(n)].fv
		qv := make([]float32, dims)
		for i := range qv {
			qv[i] = base[i] + 0.7*float32(r.NormFloat64())
		}
		qq, qs, _ := Quantize(qv)
		type sc struct {
			i int
			s float64
		}
		fl, qt := make([]sc, n), make([]sc, n)
		for i, it := range corpus {
			fl[i] = sc{i, cosine(qv, it.fv)}
			qt[i] = sc{i, float64(Score(Dot(qq, it.q), qs, it.s))}
		}
		sort.Slice(fl, func(a, b int) bool { return fl[a].s > fl[b].s })
		sort.Slice(qt, func(a, b int) bool { return qt[a].s > qt[b].s })
		want := map[int]bool{}
		for _, x := range fl[:k] {
			want[x.i] = true
		}
		hit := 0
		for _, x := range qt[:k] {
			if want[x.i] {
				hit++
			}
		}
		overlapSum += float64(hit) / k
	}
	if avg := overlapSum / queries; avg < 0.9 {
		t.Fatalf("量化后的前 %d 名与浮点暴力结果平均只重合 %.2f，应 ≥ 0.9", k, avg)
	}
}

func TestQuantizeRejectsBadVectors(t *testing.T) {
	bad := [][]float32{
		nil,
		{},
		{0, 0, 0},
		{1, float32(math.NaN()), 2},
		{1, float32(math.Inf(1)), 2},
		{float32(math.Inf(-1))},
	}
	for i, v := range bad {
		if _, _, err := Quantize(v); err == nil {
			t.Errorf("第 %d 个坏向量被接受了：%v", i, v)
		}
	}
}

func TestQuantizeDoesNotModifyInputAndHandlesScale(t *testing.T) {
	v := []float32{3, -4, 0, 12}
	orig := append([]float32(nil), v...)
	q, s, err := Quantize(v)
	if err != nil {
		t.Fatal(err)
	}
	for i := range v {
		if v[i] != orig[i] {
			t.Fatal("输入被修改了")
		}
	}
	// 最大分量（12/13）必须量化到 ±127
	if q[3] != 127 {
		t.Fatalf("最大分量应是 127，得到 %d", q[3])
	}
	if s <= 0 {
		t.Fatalf("scale 应为正，得到 %v", s)
	}
	// 还原后应是单位向量（误差很小）
	var n float64
	for _, x := range Dequantize(q, s) {
		n += float64(x) * float64(x)
	}
	if math.Abs(math.Sqrt(n)-1) > 0.02 {
		t.Fatalf("还原向量的范数应≈1，得到 %.4f", math.Sqrt(n))
	}
	// 全负向量也能量化
	if _, _, err := Quantize([]float32{-1, -2, -3}); err != nil {
		t.Fatal(err)
	}
}

func TestDotMatchesNaive(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	for _, n := range []int{0, 1, 2, 3, 4, 5, 7, 8, 15, 16, 255, 256, 1023, 1024, 4096} {
		a, b := make([]int8, n), make([]int8, n)
		for i := range a {
			a[i], b[i] = int8(r.Intn(255)-127), int8(r.Intn(255)-127)
		}
		var want int32
		for i := range a {
			want += int32(a[i]) * int32(b[i])
		}
		if got := Dot(a, b); got != want {
			t.Errorf("n=%d：Dot=%d，朴素算法=%d", n, got, want)
		}
	}
	// 最坏情况不溢出：4096 维全是 -127 与 -127
	a := make([]int8, 4096)
	for i := range a {
		a[i] = -127
	}
	if got := Dot(a, a); got != 127*127*4096 {
		t.Errorf("最坏情况点积错误：%d", got)
	}
}

func TestPackUnpackRoundTrip(t *testing.T) {
	q := []int8{-127, -1, 0, 1, 127, 64, -64}
	got := UnpackInt8(PackInt8(q))
	if len(got) != len(q) {
		t.Fatalf("长度变了：%d != %d", len(got), len(q))
	}
	for i := range q {
		if got[i] != q[i] {
			t.Fatalf("第 %d 个值变了：%d != %d", i, got[i], q[i])
		}
	}
}

func BenchmarkDot1024(b *testing.B) {
	r := rand.New(rand.NewSource(1))
	x, y := make([]int8, 1024), make([]int8, 1024)
	for i := range x {
		x[i], y[i] = int8(r.Intn(255)-127), int8(r.Intn(255)-127)
	}
	b.ResetTimer()
	var sink int32
	for i := 0; i < b.N; i++ {
		sink += Dot(x, y)
	}
	_ = sink
}
