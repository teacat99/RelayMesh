package archive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

const (
	defaultPageSize = 500
	maxPageSize     = 2000
	inboxChunk      = 200
)

// Options 控制一次导出。
type Options struct {
	// Now 是写进清单的导出时刻（测试里固定它）；零值取当前时间。
	Now        time.Time
	HubVersion string
	// AfterSeq 只导 seq 大于它的群消息（续导用：上次清单里该群的 exported.to_seq / watermark）；0 = 从头。
	// seq 是每个群各自的序号（各从 1 起），所以一个数字只对一个群有意义：AfterSeq > 0 时必须用 Groups 指明是哪些群，
	// 否则同一个数字会被套在所有群上，序号较小的群会被悄悄漏掉消息。
	AfterSeq int64
	// Groups 非空时只导这些群；空 = 范围内的全部群（此时只能从头导，不能续导）。
	Groups   []string
	PageSize int
	// Include 只导这些类别（取值见 AllIncludes；workflows 总是会在包里）。空 = 全部类别。
	// 不含 groups 时不能再指定 Groups / AfterSeq（它们只对群消息有意义，悄悄忽略会让调用方以为续导成功了）。
	Include []string
	// Docs 取项目文档（含生成的目录文件）；nil = 包里没有 docs/。
	Docs func(ctx context.Context) ([]DocFile, error)
	// DocsCount 只数文档的篇数（不读正文），给 Summary 用；nil = Summary 里的文档数记 0。
	DocsCount func(ctx context.Context) (int, error)

	// Since 非 nil = 增量导出：只写相对这个基线新增 / 改动的记录、删除清单、群里新增的消息与有变化的文档。
	// 范围（Include）由基线决定，所以不能再指定 Include / Groups / AfterSeq。
	Since *Since
	// NewBaselineID 非空 = 这次导出要登记一个新基线（清单里写 baseline 一项）；摘要在清单写出之前交给 OnBaseline。
	// 登记的基线必须覆盖整个范围，所以不能与 Groups / AfterSeq 同用。
	NewBaselineID string
	// OnBaseline 在最后一个数据文件写完、清单还没写出时被调用：manifestSHA256 是即将写出的 manifest.json 的 SHA-256。
	// 它返回错误就中止整个导出——这样「包里有基线编号」就一定意味着「基线已经登记」。
	OnBaseline func(b *Baseline, manifestSHA256 string) error
}

// UnknownGroupError 表示请求的群不在这个项目的归档范围内。
type UnknownGroupError struct{ ID string }

func (e *UnknownGroupError) Error() string {
	return fmt.Sprintf("群 %q 不在这个项目的归档范围内（项目绑定的群，或项目里的工作流做过成员的群）", e.ID)
}

// ErrInvalidOptions 表示导出参数不合法。
var ErrInvalidOptions = errors.New("archive: 导出参数不合法")

// Plan 是准备好的一次导出：范围已经确定、水位已经取好。Prepare 只做小查询，
// 能在写出第一个字节之前把「群不存在」这类错误报给调用方；真正的大数据在 Write 里分页流式写出。
type Plan struct {
	src          Source
	opts         Options
	project      ProjectInfo
	workflows    []WorkflowInfo
	groups       []GroupInfo // 选中的群，按编号升序
	lastSeq      map[string]int64
	inboxIDs     []uint
	sessionsMax  int64
	sessionFiles map[string]string // 工作流 → 会话文件路径（只有有会话的）
	// includeList 是规整后的 include（nil = 全部类别）；include 是同一份的集合形式，nil 同样表示全部。
	includeList []string
	include     map[string]bool
	// since 非 nil = 增量导出；tr 是这次 Write 的摘要记录器（Write 开头建，完整导出且不登记基线时是关着的）。
	since *Since
	tr    *tracker
}

// Prepare 确定导出范围并取水位。
func Prepare(ctx context.Context, src Source, opts Options) (*Plan, error) {
	if opts.Since != nil {
		if opts.Since.Baseline == nil {
			return nil, fmt.Errorf("%w：增量导出缺少基线", ErrInvalidOptions)
		}
		if len(opts.Include) > 0 || opts.AfterSeq != 0 || hasNonBlank(opts.Groups) {
			return nil, fmt.Errorf("%w：增量导出的范围由基线决定，不能再指定 include / group / after_seq", ErrInvalidOptions)
		}
		opts.Include = append([]string(nil), opts.Since.Baseline.Include...)
	}
	if opts.NewBaselineID != "" && (opts.AfterSeq != 0 || hasNonBlank(opts.Groups)) {
		return nil, fmt.Errorf("%w：登记基线的导出必须覆盖整个范围，不能用 group / after_seq", ErrInvalidOptions)
	}
	if opts.AfterSeq < 0 {
		return nil, fmt.Errorf("%w：after_seq 不能是负数", ErrInvalidOptions)
	}
	if opts.AfterSeq > 0 && len(opts.Groups) == 0 {
		return nil, fmt.Errorf("%w：after_seq 是每个群各自的序号，续导时请用 group 指明是哪个群", ErrInvalidOptions)
	}
	includeList, err := NormalizeInclude(opts.Include)
	if err != nil {
		return nil, err
	}
	opts.Include = includeList
	if includeList != nil && !contains(includeList, IncludeGroups) && (opts.AfterSeq > 0 || hasNonBlank(opts.Groups)) {
		return nil, fmt.Errorf("%w：include 里没有 groups，却又指定了 group / after_seq（它们只对群消息有意义）", ErrInvalidOptions)
	}
	if opts.PageSize <= 0 {
		opts.PageSize = defaultPageSize
	}
	if opts.PageSize > maxPageSize {
		opts.PageSize = maxPageSize
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	p := &Plan{src: src, opts: opts, project: src.Project(), lastSeq: map[string]int64{}, sessionFiles: map[string]string{}, includeList: includeList, since: opts.Since}
	if includeList != nil {
		p.include = make(map[string]bool, len(includeList))
		for _, k := range includeList {
			p.include[k] = true
		}
	}

	if p.workflows, err = src.Workflows(ctx); err != nil {
		return nil, err
	}
	sort.SliceStable(p.workflows, func(i, j int) bool { return p.workflows[i].ID < p.workflows[j].ID })

	var all []GroupInfo
	if p.has(IncludeGroups) {
		if all, err = src.Groups(ctx); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	if len(opts.Groups) == 0 {
		p.groups = all
	} else {
		byID := make(map[string]GroupInfo, len(all))
		for _, g := range all {
			byID[g.ID] = g
		}
		want := map[string]bool{}
		for _, id := range opts.Groups {
			id = strings.TrimSpace(id)
			if id == "" || want[id] {
				continue
			}
			if _, ok := byID[id]; !ok {
				return nil, &UnknownGroupError{ID: id}
			}
			want[id] = true
		}
		for _, g := range all {
			if want[g.ID] {
				p.groups = append(p.groups, g)
			}
		}
	}
	for _, g := range p.groups {
		seq, err := src.GroupLastSeq(ctx, g.ID)
		if err != nil {
			return nil, err
		}
		p.lastSeq[g.ID] = seq
	}
	if p.has(IncludeInbox) {
		if p.inboxIDs, err = src.InboxIDs(ctx); err != nil {
			return nil, err
		}
	}
	if p.has(IncludeSessions) {
		if p.sessionsMax, err = src.SessionsMaxRowID(ctx); err != nil {
			return nil, err
		}
		sn := newNamer()
		for _, w := range p.workflows {
			if w.Rounds > 0 {
				p.sessionFiles[w.ID] = "sessions/" + sn.stem(w.ID) + ".jsonl"
			}
		}
	}
	return p, nil
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func hasNonBlank(list []string) bool {
	for _, s := range list {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

// Project 返回被导出的项目。
func (p *Plan) Project() ProjectInfo { return p.project }

// Write 把压缩包写到 w：各数据文件依次写出，清单（带全部校验和）最后写。出错时返回错误，
// 此时 zip 没有写完（缺少中央目录与清单），任何解压工具都会报它损坏，不会被当成完整的包。
func (p *Plan) Write(ctx context.Context, w io.Writer) (*Manifest, error) {
	pk := newPacker(w)
	p.tr = newTracker(p.since, p.opts.NewBaselineID != "")
	m := &Manifest{
		Format: FormatName, FormatVersion: FormatVersion,
		ExportedAt: ts(p.opts.Now), HubVersion: p.opts.HubVersion,
		Project: ManifestProject{
			ID: p.project.ID, Slug: p.project.Slug, Name: p.project.Name, Description: p.project.Description,
			Dirs: []ManifestDir{}, CreatedAt: ts(p.project.CreatedAt), ArchivedAt: tsPtr(p.project.ArchivedAt),
		},
		Scope:     ManifestScope{AfterSeq: p.opts.AfterSeq, Groups: []string{}, Include: append([]string(nil), p.includeList...)},
		Watermark: Watermark{GroupLastSeq: map[string]int64{}},
		IDRanges:  IDRanges{GroupMessages: map[string]SeqRange{}},
		Excluded:  p.excludedNotes(),
	}
	if p.since != nil {
		m.FormatVersion = FormatVersionIncremental
		m.Mode = ModeIncremental
		m.BasedOn = &BasedOn{BaselineID: p.since.BaselineID, ManifestSHA256: p.since.ManifestSHA256}
		before := cloneWatermark(p.since.Baseline.Watermark)
		m.Before = &before
	}
	if id := p.opts.NewBaselineID; id != "" {
		m.Baseline = &BaselineRef{ID: id, Kind: BaselineFull}
		if p.since != nil {
			m.Baseline.Kind, m.Baseline.Parent = BaselineIncremental, p.since.BaselineID
		}
	}
	for _, d := range p.project.Dirs {
		m.Project.Dirs = append(m.Project.Dirs, ManifestDir{Host: d.Host, Path: d.Path})
	}
	for _, id := range p.opts.Groups {
		if id = strings.TrimSpace(id); id != "" {
			m.Scope.Groups = append(m.Scope.Groups, id)
		}
	}
	sort.Strings(m.Scope.Groups)
	m.Scope.Groups = dedupSorted(m.Scope.Groups)

	steps := []struct {
		cat  string // 空 = 总是写
		step func(context.Context, *packer, *Manifest) error
	}{
		{"", p.writeReadme}, {IncludeWorkflows, p.writeWorkflows}, {IncludeGroups, p.writeGroups}, {IncludeTasks, p.writeTasks},
		{IncludeConfirms, p.writeConfirms}, {IncludeInbox, p.writeInbox}, {IncludeSessions, p.writeSessions}, {IncludeDocs, p.writeDocs},
	}
	for _, s := range steps {
		if s.cat != "" && !p.has(s.cat) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := s.step(ctx, pk, m); err != nil {
			return nil, err
		}
	}

	if p.since != nil {
		inScope := make(map[string]bool, len(p.workflows))
		for _, wf := range p.workflows {
			inScope[wf.ID] = true
		}
		if err := p.tr.finishAll(inScope); err != nil {
			return nil, err
		}
		if err := p.writeTombstones(pk); err != nil {
			return nil, err
		}
		delta := p.tr.delta
		m.Delta = &delta
	}

	m.Files = append([]FileEntry(nil), pk.files...)
	raw, err := m.Marshal()
	if err != nil {
		return nil, err
	}
	if p.opts.NewBaselineID != "" {
		nb := p.tr.baseline(p.includeList, m.Watermark)
		sum := sha256.Sum256(raw)
		if p.opts.OnBaseline != nil {
			if err := p.opts.OnBaseline(nb, hex.EncodeToString(sum[:])); err != nil {
				return nil, err
			}
		}
	}
	fw, err := pk.zw.CreateHeader(zipHeader(ManifestName))
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(raw); err != nil {
		return nil, err
	}
	if err := pk.close(); err != nil {
		return nil, err
	}
	return m, nil
}

// Export 是 Prepare + Write 的合体，给不需要「先校验再开写」的调用方（测试、命令行）。
func Export(ctx context.Context, src Source, opts Options, w io.Writer) (*Manifest, error) {
	plan, err := Prepare(ctx, src, opts)
	if err != nil {
		return nil, err
	}
	return plan.Write(ctx, w)
}

func dedupSorted(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// ---------------------------------------------------------------- 各个文件

func (p *Plan) writeReadme(_ context.Context, pk *packer, _ *Manifest) error {
	if p.since != nil {
		return p.writeIncrementalReadme(pk)
	}
	return writeReadmeTo(pk, p.project.Name, p.project.Slug, p.includeList)
}

// writeReadmeTo 写完整包的 README.md。导出与离线合并共用它，所以合并结果的 README 与新做的完整导出逐字节相同。
func writeReadmeTo(pk fileAdder, name, slug string, include []string) error {
	return pk.add("README.md", KindReadme, func(e *entry) error {
		if err := e.printf(readmeTemplate, oneLine(name), slug, FormatName, FormatVersion); err != nil {
			return err
		}
		if include != nil {
			return e.printf(readmeSubsetNote, strings.Join(include, "、"))
		}
		return nil
	})
}

func (p *Plan) writeWorkflows(_ context.Context, pk *packer, m *Manifest) error {
	m.Counts.Workflows = len(p.workflows)
	sc := p.tr.scan(setWorkflows)
	if err := p.writeLines(pk, "workflows.jsonl", &fileMeta{}, func(emit func([]byte) error) error {
		for _, w := range p.workflows {
			rec := workflowRecord(w, p.sessionFiles[w.ID])
			line, err := encodeLine(rec)
			if err != nil {
				return err
			}
			ok, err := sc.offer(Key{rec.Workflow}, line)
			if err != nil {
				return err
			}
			if ok {
				if err := emit(line); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return sc.finish()
}

// eachGroupMessage 按 seq 升序分页走完一个群的 (after, upto] 区间。
func (p *Plan) eachGroupMessage(ctx context.Context, groupID string, after, upto int64, fn func(model.ChatMessage) error) error {
	cursor := after
	for cursor < upto {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := p.src.GroupMessages(ctx, groupID, cursor, upto, p.opts.PageSize)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, msg := range page {
			if msg.Seq <= cursor {
				return fmt.Errorf("archive: 群 %s 的消息序号没有前进（%d 之后又读到 %d）", groupID, cursor, msg.Seq)
			}
			if err := fn(msg); err != nil {
				return err
			}
			cursor = msg.Seq
		}
	}
	return nil
}

// messagesIntact 判断一个群在基线之后「基线之前的消息还原样在」：水位没有倒退，并且（Source 能数的话）条数对得上。
// 群消息现在只追加、不改不删，所以正常情况永远为真；一旦不为真（将来出现删除），这个群的消息文件就整份重发，而不是悄悄漏掉变化。
func (p *Plan) messagesIntact(ctx context.Context, groupID string, prev GroupMark) (bool, error) {
	if p.lastSeq[groupID] < prev.Upto {
		return false, nil
	}
	if c, ok := p.src.(MessageCounter); ok && prev.Upto > 0 {
		n, err := c.GroupMessageCount(ctx, groupID, prev.Upto)
		if err != nil {
			return false, err
		}
		if n != prev.Count {
			return false, nil
		}
	}
	return true, nil
}

func (p *Plan) writeGroups(ctx context.Context, pk *packer, m *Manifest) error {
	incr := p.since != nil
	gn := newNamer()
	records := make([]GroupRecord, 0, len(p.groups))
	for _, g := range p.groups {
		names := groupMemberNames(g)
		upto := p.lastSeq[g.ID]
		stem := gn.stem(g.ID)
		exp := GroupExported{File: "groups/" + stem + ".jsonl", MarkdownFile: "groups/" + stem + ".md", AfterSeq: p.opts.AfterSeq}
		after := p.opts.AfterSeq
		var prev GroupMark
		var hadPrev, replace bool
		if incr {
			// 增量包里没有 .md；这个群在基线之后的消息从基线水位接着读（新群从头读；基线之前的消息被动过就整份重读）。
			exp.MarkdownFile = ""
			after = 0
			if prev, hadPrev = p.since.Baseline.Groups[g.ID]; hadPrev {
				intact, err := p.messagesIntact(ctx, g.ID, prev)
				if err != nil {
					return err
				}
				if intact {
					after = prev.Upto
				} else {
					replace = true
				}
			}
			exp.AfterSeq = after
		}
		var first, last GroupMessageRecord
		count := 0
		writeMessages := func(e *entry) error {
			return p.eachGroupMessage(ctx, g.ID, after, upto, func(msg model.ChatMessage) error {
				rec := groupMessageRecord(g.ID, msg, names)
				if count == 0 {
					first = rec
				}
				last = rec
				count++
				return e.jsonLine(rec)
			})
		}
		if !incr {
			if err := pk.add(exp.File, KindData, writeMessages); err != nil {
				return err
			}
			if err := pk.add(exp.MarkdownFile, KindMarkdown, func(e *entry) error {
				return p.eachGroupMessage(ctx, g.ID, after, upto, func(msg model.ChatMessage) error {
					return writeGroupMessageMD(e, groupMessageRecord(g.ID, msg, names))
				})
			}); err != nil {
				return err
			}
		} else if upto > after || replace {
			meta := fileMeta{Subject: g.ID}
			if replace {
				meta.Op = OpReplace
			}
			if err := pk.addMeta(exp.File, KindData, meta, writeMessages); err != nil {
				return err
			}
		}
		if count > 0 {
			exp.FromSeq, exp.ToSeq, exp.Count = first.Seq, last.Seq, count
			exp.FirstID, exp.LastID, exp.FirstAt, exp.LastAt = first.ID, last.ID, first.At, last.At
		}
		// 这个群到这一刻的消息状态（整个群，不只是这个包里的那一段）：清单的 counts / id_ranges 与新基线都用它。
		mark := GroupMark{Upto: upto, Count: count}
		if count > 0 {
			mark.FirstSeq, mark.FirstID, mark.FirstAt = first.Seq, first.ID, first.At
			mark.LastSeq, mark.LastID, mark.LastAt = last.Seq, last.ID, last.At
		}
		if incr && hadPrev && !replace {
			mark = prev
			mark.Upto = upto
			mark.Count = prev.Count + count
			if count > 0 {
				if prev.Count == 0 {
					mark.FirstSeq, mark.FirstID, mark.FirstAt = first.Seq, first.ID, first.At
				}
				mark.LastSeq, mark.LastID, mark.LastAt = last.Seq, last.ID, last.At
			}
		}
		if mark.Count > 0 {
			m.IDRanges.GroupMessages[g.ID] = SeqRange{FirstSeq: mark.FirstSeq, LastSeq: mark.LastSeq, FirstID: mark.FirstID, LastID: mark.LastID}
		}
		m.Watermark.GroupLastSeq[g.ID] = upto
		m.Counts.GroupMessages += mark.Count
		if p.tr.nb != nil {
			p.tr.nb.Groups[g.ID] = mark
		}
		if incr {
			p.tr.addDelta(deltaGroupMessages, count, 0, 0)
		}
		records = append(records, groupRecord(g, upto, exp))
	}
	m.Counts.Groups = len(records)
	sc := p.tr.scan(setGroups)
	if err := p.writeLines(pk, "groups.jsonl", &fileMeta{}, func(emit func([]byte) error) error {
		for _, r := range records {
			line, err := encodeLine(r)
			if err != nil {
				return err
			}
			// 摘要不含 exported：它描述「这个包里导出了哪一段消息」，同一个群在不同的包里本来就不同；
			// 群自身有没有变（标题、成员、last_seq）由其余字段决定。
			digestRec := r
			digestRec.Exported = GroupExported{}
			dline, err := encodeLine(digestRec)
			if err != nil {
				return err
			}
			ok, err := sc.offer(Key{r.Group}, dline)
			if err != nil {
				return err
			}
			if ok {
				if err := emit(line); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return sc.finish()
}

func (p *Plan) writeTasks(ctx context.Context, pk *packer, m *Manifest) error {
	set, err := p.src.Tasks(ctx)
	if err != nil {
		return err
	}
	if set == nil {
		set = &TaskSet{}
	}
	items := append([]model.WorkItem(nil), set.Items...)
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].BoardKey != items[j].BoardKey {
			return items[i].BoardKey < items[j].BoardKey
		}
		return items[i].Seq < items[j].Seq
	})
	modules := append([]model.WorkModule(nil), set.Modules...)
	sort.SliceStable(modules, func(i, j int) bool {
		if modules[i].BoardKey != modules[j].BoardKey {
			return modules[i].BoardKey < modules[j].BoardKey
		}
		return modules[i].Path < modules[j].Path
	})
	recs := make([]TaskRecord, 0, len(items))
	var maxID, minID uint
	for _, it := range items {
		recs = append(recs, taskRecord(it))
		if it.ID > maxID {
			maxID = it.ID
		}
		if minID == 0 || it.ID < minID {
			minID = it.ID
		}
	}
	tasks := p.tr.scan(setTasks)
	if err := p.writeLines(pk, "tasks.jsonl", &fileMeta{}, func(emit func([]byte) error) error {
		for _, r := range recs {
			line, err := encodeLine(r)
			if err != nil {
				return err
			}
			ok, err := tasks.offer(Key{r.Board, strconv.Itoa(r.Seq)}, line)
			if err != nil {
				return err
			}
			if ok {
				if err := emit(line); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := tasks.finish(); err != nil {
		return err
	}
	if p.since == nil {
		if err := pk.add("tasks.md", KindMarkdown, func(e *entry) error { return writeTasksMD(e, p.project.Name, recs) }); err != nil {
			return err
		}
	}
	mods := p.tr.scan(setTaskModules)
	if err := p.writeLines(pk, "task-modules.jsonl", &fileMeta{}, func(emit func([]byte) error) error {
		for _, mod := range modules {
			rec := taskModuleRecord(mod)
			line, err := encodeLine(rec)
			if err != nil {
				return err
			}
			ok, err := mods.offer(Key{rec.Board, rec.Path}, line)
			if err != nil {
				return err
			}
			if ok {
				if err := emit(line); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := mods.finish(); err != nil {
		return err
	}
	m.Counts.Tasks, m.Counts.TaskModules = len(recs), len(modules)
	m.Watermark.TaskMaxID = maxID
	if maxID > 0 {
		m.IDRanges.Tasks = &IDRange{First: minID, Last: maxID}
	}
	return nil
}

func (p *Plan) writeConfirms(ctx context.Context, pk *packer, m *Manifest) error {
	items, err := p.src.Confirms(ctx)
	if err != nil {
		return err
	}
	items = append([]model.ConfirmItem(nil), items...)
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].WorkflowID != items[j].WorkflowID {
			return items[i].WorkflowID < items[j].WorkflowID
		}
		return items[i].Seq < items[j].Seq
	})
	recs := make([]ConfirmRecord, 0, len(items))
	var minID, maxID uint
	for _, it := range items {
		recs = append(recs, confirmRecord(it))
		if it.ID > maxID {
			maxID = it.ID
		}
		if minID == 0 || it.ID < minID {
			minID = it.ID
		}
	}
	sc := p.tr.scan(setConfirms)
	if err := p.writeLines(pk, "confirms.jsonl", &fileMeta{}, func(emit func([]byte) error) error {
		for _, r := range recs {
			line, err := encodeLine(r)
			if err != nil {
				return err
			}
			ok, err := sc.offer(Key{r.Workflow, strconv.Itoa(r.Seq)}, line)
			if err != nil {
				return err
			}
			if ok {
				if err := emit(line); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := sc.finish(); err != nil {
		return err
	}
	if p.since == nil {
		if err := pk.add("confirms.md", KindMarkdown, func(e *entry) error { return writeConfirmsMD(e, p.project.Name, recs) }); err != nil {
			return err
		}
	}
	m.Counts.Confirms = len(recs)
	m.Watermark.ConfirmMaxID = maxID
	if maxID > 0 {
		m.IDRanges.Confirms = &IDRange{First: minID, Last: maxID}
	}
	return nil
}

func (p *Plan) writeInbox(ctx context.Context, pk *packer, m *Manifest) error {
	if n := len(p.inboxIDs); n > 0 {
		m.Watermark.InboxMaxID = p.inboxIDs[n-1]
	}
	var first, last uint
	count := 0
	sc := p.tr.scan(setInbox)
	err := p.writeLines(pk, "inbox-user.jsonl", &fileMeta{}, func(emit func([]byte) error) error {
		for i := 0; i < len(p.inboxIDs); i += inboxChunk {
			if err := ctx.Err(); err != nil {
				return err
			}
			end := i + inboxChunk
			if end > len(p.inboxIDs) {
				end = len(p.inboxIDs)
			}
			rows, err := p.src.InboxRows(ctx, p.inboxIDs[i:end])
			if err != nil {
				return err
			}
			rows = append([]model.QueuedFeedback(nil), rows...)
			sort.SliceStable(rows, func(a, b int) bool { return rows[a].ID < rows[b].ID })
			for _, q := range rows {
				if count == 0 {
					first = q.ID
				}
				last = q.ID
				count++
				rec := inboxRecord(q)
				line, err := encodeLine(rec)
				if err != nil {
					return err
				}
				ok, err := sc.offer(Key{strconv.FormatUint(uint64(rec.ID), 10)}, line)
				if err != nil {
					return err
				}
				if ok {
					if err := emit(line); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := sc.finish(); err != nil {
		return err
	}
	m.Counts.Inbox = count
	if count > 0 {
		m.IDRanges.Inbox = &IDRange{First: first, Last: last}
	}
	return nil
}

func (p *Plan) writeSessions(ctx context.Context, pk *packer, m *Manifest) error {
	for _, w := range p.workflows {
		file, ok := p.sessionFiles[w.ID]
		if !ok {
			continue
		}
		var recs []SessionRecord
		cursor := int64(0)
		for cursor < p.sessionsMax {
			if err := ctx.Err(); err != nil {
				return err
			}
			rows, err := p.src.Sessions(ctx, w.ID, cursor, p.sessionsMax, p.opts.PageSize)
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				break
			}
			for _, r := range rows {
				if r.RowID <= cursor {
					return fmt.Errorf("archive: 工作流 %s 的会话游标没有前进（%d 之后又读到 %d）", w.ID, cursor, r.RowID)
				}
				recs = append(recs, sessionRecord(r))
				cursor = r.RowID
			}
		}
		sc := p.tr.scan(setSessionsPrefix + w.ID)
		meta := fileMeta{}
		if p.since != nil {
			meta.Subject = w.ID
		}
		if err := p.writeLines(pk, file, &meta, func(emit func([]byte) error) error {
			if p.since == nil {
				for _, r := range recs {
					line, err := encodeLine(r)
					if err != nil {
						return err
					}
					if _, err := sc.offer(Key{r.Workflow, r.Session}, line); err != nil {
						return err
					}
					if err := emit(line); err != nil {
						return err
					}
				}
				return nil
			}
			// 增量：先逐条比摘要；再模拟合并看顺序对不对——有记录被挪动过（新行排在老行前面等）就整份重发这个文件。
			lines := make([][]byte, len(recs))
			want := make([]bool, len(recs))
			for i, r := range recs {
				line, err := encodeLine(r)
				if err != nil {
					return err
				}
				ok, err := sc.offer(Key{r.Workflow, r.Session}, line)
				if err != nil {
					return err
				}
				lines[i], want[i] = line, ok
			}
			if !sc.orderPreserved() {
				sc.replaceAll()
				meta.Op = OpReplace
				for i := range want {
					want[i] = true
				}
			}
			for i := range recs {
				if want[i] {
					if err := emit(lines[i]); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if err := sc.finish(); err != nil {
			return err
		}
		if p.since == nil {
			md := strings.TrimSuffix(file, ".jsonl") + ".md"
			if err := pk.add(md, KindMarkdown, func(e *entry) error {
				for _, r := range recs {
					if err := writeSessionMD(e, r); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return err
			}
		}
		m.Counts.Sessions += len(recs)
	}
	m.Watermark.SessionsMaxRowID = p.sessionsMax
	return nil
}

func (p *Plan) writeDocs(ctx context.Context, pk *packer, m *Manifest) error {
	if p.opts.Docs == nil {
		return nil
	}
	files, err := p.opts.Docs(ctx)
	if err != nil {
		return err
	}
	files = append([]DocFile(nil), files...)
	sort.SliceStable(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	used := make(map[string]bool, len(files))
	sc := p.tr.scan(setDocs)
	for _, f := range files {
		name := f.Path
		// 路径只差大小写的两篇文档在不分大小写的文件系统（macOS / Windows）上解压会互相覆盖，打包器也不允许重名：
		// 后到的那篇改名（原路径记进清单），而不是让整个导出在中途失败。
		if used[strings.ToLower(name)] {
			name = uniqueDocName(f.Path, used)
			m.DocRenames = append(m.DocRenames, DocRename{From: f.Path, To: name})
		}
		used[strings.ToLower(name)] = true
		// 文档以「包内路径」为键、以正文为摘要的输入：正文没变就不进增量包。
		ok, err := sc.offer(Key{name}, f.Content)
		if err != nil {
			return err
		}
		if ok {
			if err := pk.addRaw("docs/"+name, KindDoc, f.Content); err != nil {
				return err
			}
		}
		if !f.Generated {
			m.Counts.Docs++
		}
	}
	return sc.finish()
}

// uniqueDocName 给冲突的文档路径加上「原路径哈希前 8 位」后缀（扩展名之前）；万一仍冲突就再追加序号。
func uniqueDocName(p string, used map[string]bool) string {
	ext := path.Ext(p)
	base := strings.TrimSuffix(p, ext)
	sum := sha256.Sum256([]byte(p))
	cand := base + "-" + hex.EncodeToString(sum[:])[:8] + ext
	for i := 2; used[strings.ToLower(cand)]; i++ {
		cand = base + "-" + hex.EncodeToString(sum[:])[:8] + "-" + strconv.Itoa(i) + ext
	}
	return cand
}

// readmeSubsetNote 追加在 README 末尾：这个包只有部分类别，读的人不要把「没有某类文件」当成「项目里没有这类数据」。
const readmeSubsetNote = `
## 这是一个部分导出

这个包只包含这些类别：%s（manifest.json 的 scope.include 同样写明）。没有列出的类别在包里没有对应的文件——
那不代表项目里没有这类数据，只是这次没有导出。workflows.jsonl 与本说明文件总是会有。
`

const readmeTemplate = `# %s 的项目归档

这是 RelayMesh 为项目「%s」导出的归档包（格式 %s，版本 %d）。它把项目在 RelayMesh 里产生的过程信息
——工作流、群聊、任务、确认项、你的追加指令、智能体的会话汇报、项目文档——存成能离开 RelayMesh 单独保存、
能用脚本核对、能被人直接阅读的文件。

## 怎么读

- ` + "`manifest.json`" + `：清单（导出时刻、水位、各类记录数、每个文件的 SHA-256）。它最后写入；没有它的包是被中断的。
- ` + "`workflows.jsonl`" + `：范围内的每个工作流（标题、目录、主会话 / 分支关系、会话文件路径）。
- ` + "`groups.jsonl`" + `、` + "`groups/<群>.jsonl|.md`" + `：群与成员，以及每个群的消息（按 seq 升序，含系统行）。
- ` + "`tasks.jsonl|.md`" + `、` + "`task-modules.jsonl`" + `：任务板（含已完成、已搁置）与规划树。序号只在各自的任务板内唯一。
- ` + "`confirms.jsonl|.md`" + `：确认项（选项、答复、签字人、时间）。
- ` + "`inbox-user.jsonl`" + `：你对这些工作流发过的全部追加（带 #编号、时刻、状态）。
- ` + "`sessions/<工作流>.jsonl|.md`" + `：智能体的每一次汇报与你的答复。
- ` + "`docs/`" + `：项目文档，原样导出；` + "`docs/_unmigrated/<工作流>/`" + ` 是还挂在工作流名下、没有并入项目的文档。

## 约定

- jsonl 每行一条记录、字段名固定；时间一律是 UTC 的 RFC 3339。
- 数据文件的内容只由数据决定：同样的数据导出两次，文件逐字节相同（清单里的 SHA-256 一致），只有清单里的导出时刻不同。
- 群消息文件只有消息、没有表头：用 after_seq 续导得到的文件，接在旧文件后面就等于重新全量导出。
- 图片本体、群消息的 @ 投递记录、终端日志、凭据与设置不在包里；详见 manifest.json 的 excluded。
`
