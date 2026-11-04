package semantic

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 「没有被完整嵌入」的条目明细（设置页「进度与存储」里的「查看明细」，#276）。
//
// 只读、只给登录的人（V9，路由挂在登录之后的 v1 组）；不外发任何内容、不写库。
// 范围与对账同一个口径：已勾选项目 ∩ 允许的内容类型里现在仍然存在的条目（V2）——已取消勾选的向量早已删除，
// 已归档 / 已删除 / 移出范围的内容不会出现在这里。标题经 CleanLine 隐去凭据，与界面上的命中片段同一口径（V3）。

// IncompleteListMax 是一次最多列出多少条（总数另给，界面写明「只列出前 N 条」）。
const IncompleteListMax = 200

// incompleteTitleBatch 是回源取标题时每批的条目数：回源会把正文一起读出来（文档可能很大），
// 分批读、读完即丢，内存与批大小成正比，而不是与明细条数成正比。
const incompleteTitleBatch = 20

// incompleteTitleMax 是标题最多显示多少个字符。
const incompleteTitleMax = 120

// 没有被完整嵌入的原因（界面按它给出人话）。
const (
	// ReasonTruncated：内容超过单条上限，只嵌入了前面一部分。
	ReasonTruncated = "truncated"
	// ReasonTailRejected：补后半部分时被嵌入服务拒绝（比如内容安全拦截），保留了前面已经嵌好的部分。
	ReasonTailRejected = "tail_rejected"
	// ReasonRejected：整条被嵌入服务拒绝（比如内容安全拦截），没有向量。
	ReasonRejected = "rejected"
	// ReasonTooShort：去掉空白与隐去内容之后太短（少于 MinRunes 个字符），不嵌入。
	ReasonTooShort = "too_short"
)

var incompleteReasons = []string{ReasonTruncated, ReasonTailRejected, ReasonRejected, ReasonTooShort}

// IncompleteItem 是一个没有被完整嵌入的条目。
type IncompleteItem struct {
	Kind     string   `json:"kind"`
	Ref      string   `json:"ref"`
	Title    string   `json:"title"`
	Projects []string `json:"projects"` // 条目所属的、已勾选的项目名
	Reason   string   `json:"reason"`
	Chunks   int      `json:"chunks"`              // 已嵌入的块数
	ChunkCap int      `json:"chunk_cap,omitempty"` // 嵌入时的单条上限（truncated / tail_rejected）
	Redo     bool     `json:"redo,omitempty"`      // truncated：单条上限已经提高，后半部分正在或即将补上
}

// IncompleteList 是明细的响应。
type IncompleteList struct {
	Total          int              `json:"total"`
	Counts         map[string]int   `json:"counts"` // 四种原因各有多少条（都在，没有的是 0）
	Items          []IncompleteItem `json:"items"`  // 最多 IncompleteListMax 条：先按原因（截断在前、太短在后），再按内容类型、已嵌入块数（多的在前）
	More           bool             `json:"more"`   // 还有没列出来的（Total > len(Items)）
	EntryMaxChunks int              `json:"entry_max_chunks"`
	MinRunes       int              `json:"min_runes"`
}

// incompleteReason 判断一个条目属不属于「没有被完整嵌入」，属于就返回原因，否则返回空串。
// 签名与当前不同的已嵌入条目不算（它们属于「模型或维度变了、等确认重建」，状态里另有横幅）。
func incompleteReason(e model.EmbedEntry, sig string) string {
	switch {
	case e.State == "skipped" && strings.HasPrefix(e.Sig, failedSigPrefix):
		return ReasonRejected
	case e.State == "skipped":
		return ReasonTooShort
	case e.State == "ok" && e.Sig == sig && e.Truncated:
		// 正常的截断一定正好停在上限上（块数 == 上限）；块数不足上限，说明补后半部分时被服务拒绝了（见 finishWork 的 capOnly 分支）。
		if e.ChunkCap > 0 && e.Chunks < e.ChunkCap {
			return ReasonTailRejected
		}
		return ReasonTruncated
	}
	return ""
}

// incompleteTitle 取条目给人看的标题：优先展示标题，其次文档路径；群消息段补上「第 N 段」。凭据已隐去，过长截断。
func incompleteTitle(t *store.SemanticText) string {
	s := strings.TrimSpace(t.DisplayTitle)
	if s == "" {
		s = strings.TrimSpace(strings.SplitN(t.EmbedTitle, "\n", 2)[0])
	}
	if s == "" {
		s = strings.TrimSpace(t.Path)
	}
	s = truncateRunes(CleanLine(s), incompleteTitleMax)
	if t.Kind == store.SearchKindChat {
		if _, seg, ok := store.ParseSemanticChatRef(t.Ref); ok {
			s += fmt.Sprintf("（第 %d 段）", seg+1)
		}
	}
	return s
}

// Incomplete 列出没有被完整嵌入的条目（及原因）。
func (c *Controller) Incomplete(ctx context.Context) (*IncompleteList, error) {
	ev, err := c.evaluate(ctx)
	if err != nil {
		return nil, err
	}
	out := &IncompleteList{
		Counts: map[string]int{}, Items: []IncompleteItem{},
		EntryMaxChunks: DefaultParams.MaxChunks, MinRunes: DefaultParams.MinRunes,
	}
	for _, r := range incompleteReasons {
		out.Counts[r] = 0
	}
	if len(ev.pids) == 0 || len(ev.run.Kinds) == 0 {
		return out, nil
	}

	elig, err := c.st.SemanticEligible(ctx, ev.run.Kinds, ev.pids)
	if err != nil {
		return nil, err
	}
	entries, err := c.st.SemanticEntries(ctx)
	if err != nil {
		return nil, err
	}

	type cand struct {
		item   IncompleteItem
		owners []uint
		kindIx int
	}
	var cands []cand
	for kindIx, kind := range store.SearchKinds {
		for ref, info := range elig[kind] {
			e, ok := entries[kind][ref]
			if !ok {
				continue
			}
			reason := incompleteReason(e, ev.sig)
			if reason == "" {
				continue
			}
			it := IncompleteItem{Kind: kind, Ref: ref, Reason: reason, Chunks: e.Chunks}
			if reason == ReasonTruncated || reason == ReasonTailRejected {
				it.ChunkCap = entryChunkCap(e)
				it.Redo = reason == ReasonTruncated && entryCapStale(e)
			}
			cands = append(cands, cand{item: it, owners: info.Owners, kindIx: kindIx})
			out.Counts[reason]++
		}
	}
	out.Total = len(cands)
	if len(cands) == 0 {
		return out, nil
	}

	rank := map[string]int{}
	for i, r := range incompleteReasons {
		rank[r] = i
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if ra, rb := rank[a.item.Reason], rank[b.item.Reason]; ra != rb {
			return ra < rb
		}
		if a.kindIx != b.kindIx {
			return a.kindIx < b.kindIx
		}
		if a.item.Chunks != b.item.Chunks {
			return a.item.Chunks > b.item.Chunks
		}
		return a.item.Ref < b.item.Ref
	})
	if len(cands) > IncompleteListMax {
		cands, out.More = cands[:IncompleteListMax], true
	}

	projects, err := c.st.ListProjects(ctx, true)
	if err != nil {
		return nil, err
	}
	names := make(map[uint]string, len(projects))
	for _, p := range projects {
		names[p.ID] = p.Name
	}
	ticked := make(map[uint]bool, len(ev.pids))
	for _, id := range ev.pids {
		ticked[id] = true
	}
	scope, err := c.st.SemanticScopeUnion(ctx, ev.pids)
	if err != nil {
		return nil, err
	}

	titles := make(map[string]string, len(cands))
	for off := 0; off < len(cands); off += incompleteTitleBatch {
		end := off + incompleteTitleBatch
		if end > len(cands) {
			end = len(cands)
		}
		keys := make([]store.SemanticKey, 0, end-off)
		for _, cd := range cands[off:end] {
			keys = append(keys, store.SemanticKey{Kind: cd.item.Kind, Ref: cd.item.Ref})
		}
		visible, err := c.st.SemanticVisible(ctx, scope, keys)
		if err != nil {
			return nil, err
		}
		for k, t := range visible {
			titles[k] = incompleteTitle(t)
		}
	}

	for _, cd := range cands {
		it := cd.item
		it.Title = titles[store.SemanticKeyOf(it.Kind, it.Ref)]
		it.Projects = []string{}
		for _, id := range cd.owners {
			if ticked[id] && names[id] != "" {
				it.Projects = append(it.Projects, names[id])
			}
		}
		out.Items = append(out.Items, it)
	}
	return out, nil
}
