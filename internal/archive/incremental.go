package archive

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"
)

// 增量导出的写出侧：记录摘要、挑出新增 / 改动的记录、生成墓碑与 delta 计数、产出新的基线。
// 合并（读出侧）在 merge.go。方案与不变量见 .cursor/planning/2026-10-26-272-stage2-incremental-plan.md。

// MessageCounter 是 Source 可以选择实现的接口：数出群里 seq <= uptoSeq 的消息条数。
// 增量导出用它确认「基线之前的消息还原样在」；没实现就只比较水位。
type MessageCounter interface {
	GroupMessageCount(ctx context.Context, groupID string, uptoSeq int64) (int, error)
}

// ErrBaselineMismatch 表示基线与这次导出的范围对不上（选项不一致或基线损坏）。
var ErrBaselineMismatch = fmt.Errorf("%w：基线与这次导出的范围不一致", ErrInvalidOptions)

// tracker 在一次导出里记录各集合的摘要；增量导出时还负责挑出要写的记录、收集墓碑和 delta。
type tracker struct {
	on        bool // 记摘要（登记基线或增量导出时为真）；关着时所有方法都是空操作，完整导出的字节与以前一致
	since     *Since
	nb        *Baseline
	base      map[string]map[string][sha256.Size]byte
	baseOrder map[string][]string
	touched   map[string]bool
	tombs     []Tombstone
	delta     DeltaSet
}

func newTracker(since *Since, register bool) *tracker {
	t := &tracker{since: since, touched: map[string]bool{}, delta: DeltaSet{}}
	t.on = since != nil || register
	if register {
		t.nb = &Baseline{Version: BaselineVersion, Sets: map[string][]KeyDigest{}, Groups: map[string]GroupMark{}}
	}
	if since != nil {
		t.base = map[string]map[string][sha256.Size]byte{}
		t.baseOrder = map[string][]string{}
	}
	return t
}

func (t *tracker) addDelta(kind string, added, changed, deleted int) {
	if added == 0 && changed == 0 && deleted == 0 {
		return
	}
	c := t.delta[kind]
	c.Added += added
	c.Changed += changed
	c.Deleted += deleted
	t.delta[kind] = c
}

// baseOf 取基线里一个集合的（键 → 摘要）与键顺序；没有这个集合就返回空。
func (t *tracker) baseOf(name string) (map[string][sha256.Size]byte, []string) {
	if m, ok := t.base[name]; ok {
		return m, t.baseOrder[name]
	}
	list := t.since.Baseline.Sets[name]
	m := make(map[string][sha256.Size]byte, len(list))
	order := make([]string, 0, len(list))
	for _, kd := range list {
		m[kd.Key] = kd.Sum
		order = append(order, kd.Key)
	}
	t.base[name], t.baseOrder[name] = m, order
	return m, order
}

// setScan 是对一个集合的一次扫描：每条记录交给 offer，它回答「这条要不要写进包」。
type setScan struct {
	t         *tracker
	name      string
	base      map[string][sha256.Size]byte
	baseOrder []string
	seen      map[string]struct{}
	cur       []KeyDigest
	added     int
	changed   int
	replace   bool
}

func (t *tracker) scan(name string) *setScan {
	s := &setScan{t: t, name: name}
	if !t.on {
		return s
	}
	t.touched[name] = true
	s.seen = map[string]struct{}{}
	if t.since != nil {
		s.base, s.baseOrder = t.baseOf(name)
	}
	return s
}

// offer 登记一条记录，返回它要不要写进这个包。digestInput 是摘要的输入（一般就是这条记录在完整包里的那一行）。
// 完整导出总是返回 true；增量导出只在记录是新的、或摘要与基线不同的时候返回 true。同一集合里键重复是错误。
func (s *setScan) offer(key Key, digestInput []byte) (bool, error) {
	if !s.t.on {
		return true, nil
	}
	ks := key.String()
	if _, dup := s.seen[ks]; dup {
		return false, fmt.Errorf("archive: 集合 %s 里出现了重复的键 %s", s.name, ks)
	}
	s.seen[ks] = struct{}{}
	sum := sha256.Sum256(digestInput)
	s.cur = append(s.cur, KeyDigest{Key: ks, Sum: sum})
	if s.t.since == nil {
		return true, nil
	}
	old, ok := s.base[ks]
	switch {
	case !ok:
		s.added++
		return true, nil
	case old != sum:
		s.changed++
		return true, nil
	}
	return false, nil
}

// orderPreserved 模拟合并：基线顺序里还在的键保持原位，新键按本次的顺序追加在后面。
// 结果与本次真实的写出顺序一致，说明「原位替换 + 追加」就能还原顺序；不一致（有记录被挪动过）就要整份重发。
func (s *setScan) orderPreserved() bool {
	if !s.t.on || s.t.since == nil {
		return true
	}
	sim := make([]string, 0, len(s.cur))
	for _, k := range s.baseOrder {
		if _, ok := s.seen[k]; ok {
			sim = append(sim, k)
		}
	}
	for _, kd := range s.cur {
		if _, inBase := s.base[kd.Key]; !inBase {
			sim = append(sim, kd.Key)
		}
	}
	if len(sim) != len(s.cur) {
		return false
	}
	for i := range sim {
		if sim[i] != s.cur[i].Key {
			return false
		}
	}
	return true
}

// replaceAll 声明这个集合整份重发：调用方把全部记录都写进包里（文件登记 op=replace），不再需要逐条墓碑。
func (s *setScan) replaceAll() { s.replace = true }

// finish 收尾：登记新基线里这个集合的摘要；增量时写出墓碑与 delta 计数。
func (s *setScan) finish() error {
	t := s.t
	if !t.on {
		return nil
	}
	if t.nb != nil {
		t.nb.Sets[s.name] = s.cur
	}
	if t.since == nil {
		return nil
	}
	tk := tombKind(s.name)
	dk := deltaKind(tk)
	added, changed, deleted := s.added, s.changed, 0
	if s.replace {
		changed = len(s.cur) - s.added
	} else {
		for _, ks := range s.baseOrder {
			if _, ok := s.seen[ks]; ok {
				continue
			}
			key, err := parseKey(ks)
			if err != nil {
				return err
			}
			t.tombs = append(t.tombs, Tombstone{Kind: tk, Key: key})
			deleted++
		}
	}
	t.addDelta(dk, added, changed, deleted)
	return nil
}

// finishAll 在所有步骤之后处理「基线里有、这次一个步骤也没碰过」的集合：
//   - 会话集合：它的工作流还在范围里（只是现在没有会话了）→ 每个键一条墓碑；工作流已经离开范围 → 什么也不写（工作流的墓碑会级联）；
//   - 其他集合：说明这次导出的选项与基线对不上（比如基线有 docs，这次却没带 Docs），宁可报错也不能把它们当成「全被删了」。
func (t *tracker) finishAll(workflows map[string]bool) error {
	if t.since == nil {
		return nil
	}
	names := make([]string, 0, len(t.since.Baseline.Sets))
	for name := range t.since.Baseline.Sets {
		if !t.touched[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if !strings.HasPrefix(name, setSessionsPrefix) {
			if len(t.since.Baseline.Sets[name]) == 0 {
				continue
			}
			return fmt.Errorf("%w：基线里有 %s，这次导出却没有读它", ErrBaselineMismatch, name)
		}
		if !workflows[strings.TrimPrefix(name, setSessionsPrefix)] {
			continue
		}
		_, order := t.baseOf(name)
		deleted := 0
		for _, ks := range order {
			key, err := parseKey(ks)
			if err != nil {
				return err
			}
			t.tombs = append(t.tombs, Tombstone{Kind: TombSession, Key: key})
			deleted++
		}
		t.addDelta(deltaSessions, 0, 0, deleted)
	}
	return nil
}

// baseline 是这次导出登记的基线摘要（水位取清单里的）。
func (t *tracker) baseline(include []string, wm Watermark) *Baseline {
	nb := t.nb
	nb.Include = append([]string(nil), include...)
	nb.Watermark = cloneWatermark(wm)
	return nb
}

func cloneWatermark(w Watermark) Watermark {
	out := w
	out.GroupLastSeq = make(map[string]int64, len(w.GroupLastSeq))
	for k, v := range w.GroupLastSeq {
		out.GroupLastSeq[k] = v
	}
	return out
}

// writeLines 跑一遍 iter（它对每条记录调用 offer，要写的行交给 emit）：完整导出时直接流式写进文件；
// 增量导出时先把要写的行收集起来，有内容才建文件（没变化的类别在增量包里没有对应文件）。
// meta 在 iter 结束之后才读取，所以 iter 可以在里面决定 op=replace。
func (p *Plan) writeLines(pk *packer, file string, meta *fileMeta, iter func(emit func(line []byte) error) error) error {
	if p.since == nil {
		return pk.addMeta(file, KindData, *meta, func(e *entry) error { return iter(e.writeLine) })
	}
	var buf [][]byte
	if err := iter(func(line []byte) error { buf = append(buf, line); return nil }); err != nil {
		return err
	}
	if len(buf) == 0 && meta.Op != OpReplace {
		return nil
	}
	return pk.addMeta(file, KindData, *meta, func(e *entry) error {
		for _, l := range buf {
			if err := e.writeLine(l); err != nil {
				return err
			}
		}
		return nil
	})
}

// writeTombstones 把收集到的墓碑写成 tombstones.jsonl；没有墓碑就不建文件。
func (p *Plan) writeTombstones(pk *packer) error {
	if len(p.tr.tombs) == 0 {
		return nil
	}
	return pk.add(TombstonesName, KindData, func(e *entry) error {
		for _, t := range p.tr.tombs {
			if err := e.jsonLine(t); err != nil {
				return err
			}
		}
		return nil
	})
}

// incrementalReadmeTemplate 是增量包的 README：说明它不是完整的，以及怎么合并。
const incrementalReadmeTemplate = `# %s 的项目归档（增量包）

这是 RelayMesh 为项目「%s」导出的**增量包**（格式 %s，版本 %d）：它只含相对上一个基线新增或改动的记录、
被删除记录的清单（tombstones.jsonl）、群里新增的消息和有变化的文档——**不能单独当作完整归档阅读**。

## 怎么用

- 先找到它基于的完整包（manifest.json 的 based_on 给出基线编号和那个包的 manifest SHA-256）；
- 用 ` + "`relaymesh archive verify <完整包> <增量包…>`" + ` 校验链有没有断；
- 用 ` + "`relaymesh archive merge <完整包> <增量包…> -o <目录>`" + ` 还原出与「同一时刻新做一次完整导出」逐字节相同的数据文件。

## 里面有什么

- ` + "`manifest.json`" + `：清单。counts / id_ranges / watermark 是导出那一刻整个项目的状态（与完整包同义），
  delta 是各类记录新增 / 改动 / 删除了多少条，files[].records 是每个文件里的记录数。
- ` + "`*.jsonl`" + `：新增或改动的记录行，格式与完整包相同；files[].op 为 replace 的文件要整份替换基线里的同名主体文件。
- ` + "`tombstones.jsonl`" + `：被删除的记录的键。群或工作流整个离开范围时只写它们自己的墓碑，它们的消息 / 会话文件随之丢弃。
- ` + "`docs/`" + `：内容有变化或新增的文档，原样导出。
`

func (p *Plan) writeIncrementalReadme(pk *packer) error {
	return pk.add("README.md", KindReadme, func(e *entry) error {
		if err := e.printf(incrementalReadmeTemplate, oneLine(p.project.Name), p.project.Slug, FormatName, FormatVersionIncremental); err != nil {
			return err
		}
		if p.includeList != nil {
			return e.printf(readmeSubsetNote, strings.Join(p.includeList, "、"))
		}
		return nil
	})
}
