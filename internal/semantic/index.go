package semantic

import (
	"container/heap"
	"errors"
	"runtime"
	"sort"
	"sync"
)

// ErrDimMismatch 表示向量维度与索引不一致（换了模型 / 维度，或提供商悄悄变了）：不写入、不比较。
var ErrDimMismatch = errors.New("语义索引：向量维度与索引不一致")

// Key 是一个条目的标识（类型 + ref）。
type Key struct{ Kind, Ref string }

// Meta 是一个条目在内存里保留的归属快照：查询时先按它筛范围（便宜），命中后仍会回源按真实归属再核一遍（V4）。
type Meta struct {
	Kind, Ref      string
	WorkflowID     string
	ProjectID      uint
	ConversationID string
	TextHash       string
}

// Vec 是一个向量块（已量化）。
type Vec struct {
	Seq   int
	Scale float32
	Q     []int8
}

type indexEntry struct {
	meta   Meta
	chunks []Vec
}

// Hit 是一个条目的最近邻结果：条目分数取它所有块里最高的。
type Hit struct {
	Meta  Meta
	Score float32
	Seq   int // 最匹配的那一块的序号
}

// Index 是向量库在内存里的副本，只用来做「扫一遍」的最近邻查询（几十万块以内，纯 Go 点积，不引入任何依赖）。
// 所有方法并发安全；查询持读锁，写入（Apply / Remove）持写锁——一次全量扫描是几十到一两百毫秒，写入最多等这么久。
type Index struct {
	mu      sync.RWMutex
	sig     string
	dims    int
	entries []*indexEntry
	pos     map[Key]int
	chunks  int

	workers int // 测试用：0 = 自动（块数大时并行扫描）
}

// NewIndex 创建一个空索引；sig 是 model|dims 签名，dims 是向量维度。
func NewIndex(sig string, dims int) *Index {
	return &Index{sig: sig, dims: dims, pos: map[Key]int{}}
}

// Sig 返回索引对应的签名。
func (ix *Index) Sig() string { return ix.sig }

// Dims 返回向量维度。
func (ix *Index) Dims() int { return ix.dims }

// Apply 用 chunks 整体替换一个条目（没有则新增）；chunks 为空等于删除。
func (ix *Index) Apply(meta Meta, chunks []Vec) error {
	for _, c := range chunks {
		if len(c.Q) != ix.dims {
			return ErrDimMismatch
		}
	}
	k := Key{meta.Kind, meta.Ref}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if len(chunks) == 0 {
		ix.removeLocked(k)
		return nil
	}
	cp := make([]Vec, len(chunks))
	copy(cp, chunks)
	sort.Slice(cp, func(i, j int) bool { return cp[i].Seq < cp[j].Seq })
	if i, ok := ix.pos[k]; ok {
		ix.chunks += len(cp) - len(ix.entries[i].chunks)
		ix.entries[i] = &indexEntry{meta: meta, chunks: cp}
		return nil
	}
	ix.pos[k] = len(ix.entries)
	ix.entries = append(ix.entries, &indexEntry{meta: meta, chunks: cp})
	ix.chunks += len(cp)
	return nil
}

// SetMeta 只更新一个已有条目的快照（归属变了、向量没变）；条目不在索引里返回 false。
func (ix *Index) SetMeta(meta Meta) bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	i, ok := ix.pos[Key{meta.Kind, meta.Ref}]
	if !ok {
		return false
	}
	ix.entries[i].meta = meta
	return true
}

// Remove 删除若干条目；不存在的忽略。返回实际删掉的条目数。
func (ix *Index) Remove(keys ...Key) int {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	n := 0
	for _, k := range keys {
		if ix.removeLocked(k) {
			n++
		}
	}
	return n
}

func (ix *Index) removeLocked(k Key) bool {
	i, ok := ix.pos[k]
	if !ok {
		return false
	}
	ix.chunks -= len(ix.entries[i].chunks)
	last := len(ix.entries) - 1
	if i != last {
		moved := ix.entries[last]
		ix.entries[i] = moved
		ix.pos[Key{moved.meta.Kind, moved.meta.Ref}] = i
	}
	ix.entries[last] = nil
	ix.entries = ix.entries[:last]
	delete(ix.pos, k)
	return true
}

// Clear 清空索引。
func (ix *Index) Clear() {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.entries, ix.pos, ix.chunks = nil, map[Key]int{}, 0
}

// Len 返回条目数与块数。
func (ix *Index) Len() (entries, chunks int) {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return len(ix.entries), ix.chunks
}

// Bytes 估算向量数据占用的内存（不含元数据与切片头的开销）。
func (ix *Index) Bytes() int64 {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return int64(ix.chunks) * int64(ix.dims)
}

// Has 判断条目是否在索引里，并返回它的快照。
func (ix *Index) Has(kind, ref string) (Meta, bool) {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	if i, ok := ix.pos[Key{kind, ref}]; ok {
		return ix.entries[i].meta, true
	}
	return Meta{}, false
}

// Keys 返回索引里全部条目的键（用于和库里对账）。
func (ix *Index) Keys() []Key {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	out := make([]Key, 0, len(ix.entries))
	for _, e := range ix.entries {
		out = append(out, Key{e.meta.Kind, e.meta.Ref})
	}
	return out
}

type scored struct {
	e     *indexEntry
	score float32
	seq   int
}

// scoredLess 定义「更差」：分数低者更差；同分按 (类型, ref) 字典序大者更差，使结果完全确定。
func scoredLess(a, b scored) bool {
	if a.score != b.score {
		return a.score < b.score
	}
	if a.e.meta.Kind != b.e.meta.Kind {
		return a.e.meta.Kind > b.e.meta.Kind
	}
	return a.e.meta.Ref > b.e.meta.Ref
}

// minHeap 是大小为 K 的小顶堆：堆顶是当前 K 个里最差的。
type minHeap []scored

func (h minHeap) Len() int           { return len(h) }
func (h minHeap) Less(i, j int) bool { return scoredLess(h[i], h[j]) }
func (h minHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *minHeap) Push(x any)        { *h = append(*h, x.(scored)) }
func (h *minHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

func (h *minHeap) offer(s scored, k int) {
	if len(*h) < k {
		heap.Push(h, s)
		return
	}
	if scoredLess((*h)[0], s) {
		(*h)[0] = s
		heap.Fix(h, 0)
	}
}

const parallelMinChunks = 40000

// Search 找与查询向量最相近的前 k 个条目（每个条目取最高分的块）。
// allow 为空表示不筛；非空时对每个条目的快照调用一次，返回 false 的条目不参与（范围过滤，V2 / V4 的第一道）。
// minScore 以下的不返回。结果按分数降序，同分按 (类型, ref) 升序，完全确定。
func (ix *Index) Search(query []float32, k int, minScore float32, allow func(Meta) bool) ([]Hit, error) {
	if k <= 0 {
		return nil, nil
	}
	if len(query) != ix.dims {
		return nil, ErrDimMismatch
	}
	qq, qs, err := Quantize(query)
	if err != nil {
		return nil, err
	}

	ix.mu.RLock()
	defer ix.mu.RUnlock()
	n := len(ix.entries)
	if n == 0 {
		return nil, nil
	}
	workers := ix.workers
	if workers <= 0 {
		workers = 1
		if ix.chunks >= parallelMinChunks {
			workers = runtime.GOMAXPROCS(0)
			if workers > 4 {
				workers = 4
			}
		}
	}
	if workers > n {
		workers = n
	}

	scan := func(from, to int) minHeap {
		h := make(minHeap, 0, k+1)
		for _, e := range ix.entries[from:to] {
			if allow != nil && !allow(e.meta) {
				continue
			}
			best, bestSeq := float32(-2), 0
			for _, c := range e.chunks {
				if s := Score(Dot(qq, c.Q), qs, c.Scale); s > best {
					best, bestSeq = s, c.Seq
				}
			}
			if best < minScore {
				continue
			}
			h.offer(scored{e: e, score: best, seq: bestSeq}, k)
		}
		return h
	}

	var parts []minHeap
	if workers == 1 {
		parts = []minHeap{scan(0, n)}
	} else {
		parts = make([]minHeap, workers)
		var wg sync.WaitGroup
		step := (n + workers - 1) / workers
		for w := 0; w < workers; w++ {
			from, to := w*step, (w+1)*step
			if from >= n {
				break
			}
			if to > n {
				to = n
			}
			wg.Add(1)
			go func(w, from, to int) {
				defer wg.Done()
				parts[w] = scan(from, to)
			}(w, from, to)
		}
		wg.Wait()
	}

	var all []scored
	for _, p := range parts {
		all = append(all, p...)
	}
	sort.Slice(all, func(i, j int) bool { return scoredLess(all[j], all[i]) }) // 更好的在前
	if len(all) > k {
		all = all[:k]
	}
	out := make([]Hit, len(all))
	for i, s := range all {
		out[i] = Hit{Meta: s.e.meta, Score: s.score, Seq: s.seq}
	}
	return out, nil
}
