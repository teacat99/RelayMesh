package archive

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 离线合并：把一个完整包与按顺序排好的增量包还原成一个目录，数据文件与「同一时刻新做一次完整导出」逐字节相同。
//
// 做法：
//  1. 按集合逐条合并「记录行」——原位替换、追加、按墓碑删除，行本身保持原始字节，不重新编码；
//     唯一的例外是群消息里的发送者名字：它是导出时按当时的群成员表现算出来的，合并时按最终的群记录重新取名（见 renameSenders）；
//  2. 群记录里的 exported（描述「这个包导出了哪一段」）按合并后的消息重算；
//  3. .md 渲染、README、文件名与清单文件列表用导出同一批函数重新生成；
//  4. 合并结果与链上最后一个包清单里的整体状态（counts / id_ranges / watermark）逐项对账，对不上就报错而不是产出一个「看起来对」的目录；
//  5. 写完再把输出目录当一个包核对一遍。
//
// 方案与不变量见 .cursor/planning/2026-10-26-272-stage2-incremental-plan.md。

// ErrMerge 是合并失败的统一前缀：包链对不上、数据不自洽、或来自更新版本的 RelayMesh。
var ErrMerge = errors.New("archive: 合并失败")

func mergeErr(format string, a ...any) error {
	return fmt.Errorf("%w：%s", ErrMerge, fmt.Sprintf(format, a...))
}

// MergeReport 是合并的结果摘要。
type MergeReport struct {
	Manifest *Manifest
	Packages int
	Files    int
	Bytes    int64
}

// mline 是集合里的一行记录（原始 JSON，不含结尾换行）。
type mline struct {
	key  Key
	line []byte
	dead bool
}

// lineSet 是一个按键合并的有序集合：已有的键原位替换，新键追加，删除只做标记。
type lineSet struct {
	items []*mline
	idx   map[string]*mline
}

func newLineSet() *lineSet { return &lineSet{idx: map[string]*mline{}} }

func (s *lineSet) put(key Key, line []byte) {
	ks := key.String()
	if e, ok := s.idx[ks]; ok {
		e.line = line
		return
	}
	e := &mline{key: key, line: line}
	s.items = append(s.items, e)
	s.idx[ks] = e
}

func (s *lineSet) del(key Key) bool {
	ks := key.String()
	e, ok := s.idx[ks]
	if !ok {
		return false
	}
	e.dead = true
	delete(s.idx, ks)
	return true
}

func (s *lineSet) live() []*mline {
	out := make([]*mline, 0, len(s.idx))
	for _, e := range s.items {
		if !e.dead {
			out = append(out, e)
		}
	}
	return out
}

// keyOf 从一行记录里取出它的键（宽松解码，只看键字段）。
type keyFn func(line []byte) (Key, error)

func keyBy(fields func(raw map[string]json.RawMessage) (Key, error)) keyFn {
	return func(line []byte) (Key, error) {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(line, &raw); err != nil {
			return nil, err
		}
		return fields(raw)
	}
}

func rawString(raw map[string]json.RawMessage, name string) (string, error) {
	v, ok := raw[name]
	if !ok {
		return "", fmt.Errorf("缺少字段 %s", name)
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return "", fmt.Errorf("字段 %s 不是字符串", name)
	}
	return s, nil
}

func rawInt(raw map[string]json.RawMessage, name string) (string, error) {
	v, ok := raw[name]
	if !ok {
		return "", fmt.Errorf("缺少字段 %s", name)
	}
	var n uint64
	if err := json.Unmarshal(v, &n); err != nil {
		return "", fmt.Errorf("字段 %s 不是非负整数", name)
	}
	return strconv.FormatUint(n, 10), nil
}

var (
	keyWorkflow = keyBy(func(r map[string]json.RawMessage) (Key, error) {
		w, err := rawString(r, "workflow")
		return Key{w}, err
	})
	keyGroup = keyBy(func(r map[string]json.RawMessage) (Key, error) {
		g, err := rawString(r, "group")
		return Key{g}, err
	})
	keyTask = keyBy(func(r map[string]json.RawMessage) (Key, error) {
		b, err := rawString(r, "board")
		if err != nil {
			return nil, err
		}
		n, err := rawInt(r, "seq")
		return Key{b, n}, err
	})
	keyModule = keyBy(func(r map[string]json.RawMessage) (Key, error) {
		b, err := rawString(r, "board")
		if err != nil {
			return nil, err
		}
		p, err := rawString(r, "path")
		return Key{b, p}, err
	})
	keyConfirm = keyBy(func(r map[string]json.RawMessage) (Key, error) {
		w, err := rawString(r, "workflow")
		if err != nil {
			return nil, err
		}
		n, err := rawInt(r, "seq")
		return Key{w, n}, err
	})
	keyInbox = keyBy(func(r map[string]json.RawMessage) (Key, error) {
		n, err := rawInt(r, "id")
		return Key{n}, err
	})
	keySession = keyBy(func(r map[string]json.RawMessage) (Key, error) {
		w, err := rawString(r, "workflow")
		if err != nil {
			return nil, err
		}
		s, err := rawString(r, "session")
		return Key{w, s}, err
	})
)

// splitLines 把一个 jsonl 文件切成行（不含换行）。校验已经保证了结尾换行；这里仍然拒绝空行。
func splitLines(data []byte) ([][]byte, error) {
	if len(data) == 0 {
		return nil, nil
	}
	if data[len(data)-1] != '\n' {
		return nil, errors.New("jsonl 最后一行没有换行结尾")
	}
	parts := bytes.Split(data[:len(data)-1], []byte("\n"))
	for i, p := range parts {
		if len(p) == 0 {
			return nil, fmt.Errorf("第 %d 行是空行", i+1)
		}
	}
	return parts, nil
}

// decodeStrict 严格解码一行：不认识的字段、多余的内容都是错误（来自更新版本的 RelayMesh 时尤其要报出来，不能悄悄丢字段）。
func decodeStrict(line []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("行尾有多余内容")
	}
	return nil
}

// decodeRecord 严格解码并确认「再编码得到原来的字节」：渲染 .md 要用解码后的记录，这一步保证没有丢信息。
func decodeRecord(line []byte, v any) error {
	if err := decodeStrict(line, v); err != nil {
		return err
	}
	again, err := encodeLine(v)
	if err != nil {
		return err
	}
	if !bytes.Equal(bytes.TrimSuffix(again, []byte("\n")), line) {
		return errors.New("解码后再编码与原文不一致（可能来自更新版本的 RelayMesh）")
	}
	return nil
}

type msgList struct {
	recs  []GroupMessageRecord
	lines [][]byte
}

// groupRecordNames 从群记录还原导出时给发送者起名用的成员表：规则与 groupMemberNames 相同，只是输入是群记录。
func groupRecordNames(g GroupRecord) map[string]string {
	out := make(map[string]string, len(g.Members))
	for _, m := range g.Members {
		if m.Kind == model.MemberKindWorkflow {
			out[m.Ref] = m.Name
		}
	}
	return out
}

// renameSenders 把每条消息里的发送者名字重写成「按最终的成员表此刻会写的名字」。
//
// 发送者名字不属于消息本身：它是导出时按当时的群成员表（工作流此刻的名字）现算出来的，工作流一改名，
// 新做的完整导出里所有历史消息都会换成新名字；而增量包只带新消息，旧消息的行不会重发。
// 所以合并时必须按最终的群记录（它每次成员名字变了都会随增量重发）重新取名，结果才与同一时刻的完整导出逐字节相同。
// 只有名字确实不同的行才重新编码；编码规则与导出相同，改出来的行就是完整导出会写的行。
func (l *msgList) renameSenders(names map[string]string) error {
	for i := range l.recs {
		r := &l.recs[i]
		want := senderName(r.Sender.Kind, r.Sender.Ref, names)
		if r.Sender.Name == want {
			continue
		}
		r.Sender.Name = want
		line, err := encodeLine(*r)
		if err != nil {
			return err
		}
		l.lines[i] = bytes.TrimSuffix(line, []byte("\n"))
	}
	return nil
}

// mergeState 是合并过程中累积的项目状态。
type mergeState struct {
	workflows *lineSet
	groups    *lineSet
	messages  map[string]*msgList
	tasks     *lineSet
	modules   *lineSet
	confirms  *lineSet
	inbox     *lineSet
	sessions  map[string]*lineSet
	docs      map[string][]byte
}

func newMergeState() *mergeState {
	return &mergeState{
		workflows: newLineSet(), groups: newLineSet(), messages: map[string]*msgList{},
		tasks: newLineSet(), modules: newLineSet(), confirms: newLineSet(), inbox: newLineSet(),
		sessions: map[string]*lineSet{}, docs: map[string][]byte{},
	}
}

func putLines(set *lineSet, data []byte, kf keyFn) error {
	lines, err := splitLines(data)
	if err != nil {
		return err
	}
	for i, l := range lines {
		k, err := kf(l)
		if err != nil {
			return fmt.Errorf("第 %d 行：%w", i+1, err)
		}
		set.put(k, l)
	}
	return nil
}

func (s *mergeState) applyMessages(fe FileEntry, data []byte) error {
	lines, err := splitLines(data)
	if err != nil {
		return err
	}
	list := &msgList{}
	var group string
	for i, l := range lines {
		var rec GroupMessageRecord
		if err := decodeRecord(l, &rec); err != nil {
			return fmt.Errorf("第 %d 行：%w", i+1, err)
		}
		if i == 0 {
			group = rec.Group
		}
		if rec.Group != group {
			return fmt.Errorf("第 %d 行属于群 %s，同一个文件里应只有群 %s", i+1, rec.Group, group)
		}
		if i > 0 && rec.Seq <= list.recs[i-1].Seq {
			return fmt.Errorf("第 %d 行的 seq %d 没有递增", i+1, rec.Seq)
		}
		list.recs = append(list.recs, rec)
		list.lines = append(list.lines, l)
	}
	if fe.Subject != "" && group != "" && fe.Subject != group {
		return fmt.Errorf("清单登记它属于群 %s，文件里却是群 %s", fe.Subject, group)
	}
	if group == "" {
		group = fe.Subject
	}
	if group == "" {
		return nil // 完整包里没有消息的群：空文件，没有什么可合并
	}
	if fe.Op == OpReplace {
		s.messages[group] = list
		return nil
	}
	cur := s.messages[group]
	if cur == nil {
		cur = &msgList{}
		s.messages[group] = cur
	}
	if n := len(list.recs); n > 0 && len(cur.recs) > 0 {
		if last := cur.recs[len(cur.recs)-1].Seq; list.recs[0].Seq <= last {
			return fmt.Errorf("群 %s 的新消息从 seq %d 开始，但已有的消息已到 %d（包重复了或顺序不对）", group, list.recs[0].Seq, last)
		}
	}
	cur.recs = append(cur.recs, list.recs...)
	cur.lines = append(cur.lines, list.lines...)
	return nil
}

func (s *mergeState) applySessions(fe FileEntry, data []byte) error {
	lines, err := splitLines(data)
	if err != nil {
		return err
	}
	set := newLineSet()
	var workflow string
	for i, l := range lines {
		k, err := keySession(l)
		if err != nil {
			return fmt.Errorf("第 %d 行：%w", i+1, err)
		}
		if i == 0 {
			workflow = k[0]
		}
		if k[0] != workflow {
			return fmt.Errorf("第 %d 行属于工作流 %s，同一个文件里应只有 %s", i+1, k[0], workflow)
		}
		set.put(k, l)
	}
	if fe.Subject != "" && workflow != "" && fe.Subject != workflow {
		return fmt.Errorf("清单登记它属于工作流 %s，文件里却是 %s", fe.Subject, workflow)
	}
	if workflow == "" {
		workflow = fe.Subject
	}
	if workflow == "" {
		return nil
	}
	if fe.Op == OpReplace || s.sessions[workflow] == nil {
		s.sessions[workflow] = set
		return nil
	}
	for _, e := range set.live() {
		s.sessions[workflow].put(e.key, e.line)
	}
	return nil
}

func (s *mergeState) applyTombstones(data []byte) error {
	lines, err := splitLines(data)
	if err != nil {
		return err
	}
	for i, l := range lines {
		var t Tombstone
		if err := decodeStrict(l, &t); err != nil {
			return fmt.Errorf("第 %d 行：%w", i+1, err)
		}
		want := map[string]int{TombWorkflow: 1, TombGroup: 1, TombTask: 2, TombTaskModule: 2, TombConfirm: 2, TombInbox: 1, TombSession: 2, TombDoc: 1}[t.Kind]
		if want == 0 {
			return fmt.Errorf("第 %d 行：不认识的墓碑类别 %q", i+1, t.Kind)
		}
		if len(t.Key) != want {
			return fmt.Errorf("第 %d 行：%s 的键应有 %d 段，实际 %d 段", i+1, t.Kind, want, len(t.Key))
		}
		key := Key(t.Key)
		missing := func() error {
			return fmt.Errorf("第 %d 行：墓碑 %s %s 指向的记录不在已合并的状态里（包链对不上）", i+1, t.Kind, key.String())
		}
		switch t.Kind {
		case TombWorkflow:
			if !s.workflows.del(key) {
				return missing()
			}
			delete(s.sessions, key[0])
		case TombGroup:
			if !s.groups.del(key) {
				return missing()
			}
			delete(s.messages, key[0])
		case TombTask:
			if !s.tasks.del(key) {
				return missing()
			}
		case TombTaskModule:
			if !s.modules.del(key) {
				return missing()
			}
		case TombConfirm:
			if !s.confirms.del(key) {
				return missing()
			}
		case TombInbox:
			if !s.inbox.del(key) {
				return missing()
			}
		case TombSession:
			set := s.sessions[key[0]]
			if set == nil || !set.del(Key{key[0], key[1]}) {
				return missing()
			}
		case TombDoc:
			if _, ok := s.docs[key[0]]; !ok {
				return missing()
			}
			delete(s.docs, key[0])
		}
	}
	return nil
}

// apply 把一个包的内容并进状态：先放记录（完整包 = 往空状态里放；增量包 = 替换 / 追加），再处理墓碑。
func (s *mergeState) apply(pkg *Package) error {
	var tombs []byte
	for _, fe := range pkg.Manifest.Files {
		p := fe.Path
		data, err := pkg.Read(p)
		if err != nil {
			return fmt.Errorf("%s：%w", p, err)
		}
		wrap := func(err error) error {
			if err == nil {
				return nil
			}
			return fmt.Errorf("%s：%w", p, err)
		}
		switch {
		case p == "workflows.jsonl":
			err = wrap(putLines(s.workflows, data, keyWorkflow))
		case p == "groups.jsonl":
			err = wrap(putLines(s.groups, data, keyGroup))
		case p == "tasks.jsonl":
			err = wrap(putLines(s.tasks, data, keyTask))
		case p == "task-modules.jsonl":
			err = wrap(putLines(s.modules, data, keyModule))
		case p == "confirms.jsonl":
			err = wrap(putLines(s.confirms, data, keyConfirm))
		case p == "inbox-user.jsonl":
			err = wrap(putLines(s.inbox, data, keyInbox))
		case strings.HasPrefix(p, "groups/") && strings.HasSuffix(p, ".jsonl"):
			err = wrap(s.applyMessages(fe, data))
		case strings.HasPrefix(p, "sessions/") && strings.HasSuffix(p, ".jsonl"):
			err = wrap(s.applySessions(fe, data))
		case strings.HasPrefix(p, "docs/"):
			s.docs[strings.TrimPrefix(p, "docs/")] = data
		case p == TombstonesName:
			tombs = data
		}
		if err != nil {
			return err
		}
	}
	if tombs != nil {
		if err := s.applyTombstones(tombs); err != nil {
			return fmt.Errorf("%s：%w", TombstonesName, err)
		}
	}
	return nil
}

// dirPacker 把文件写进一个目录，并像 packer 一样登记每个文件的 SHA-256 / 字节数 / 记录数。
type dirPacker struct {
	root  string
	files []FileEntry
	seen  map[string]bool
	bytes int64
}

func (p *dirPacker) add(name, kind string, fn func(e *entry) error) error {
	name, err := cleanZipName(name)
	if err != nil {
		return err
	}
	if p.seen[strings.ToLower(name)] {
		return fmt.Errorf("archive: 路径重复：%q", name)
	}
	p.seen[strings.ToLower(name)] = true
	full := filepath.Join(p.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(f)
	e := newEntry(bw)
	err = fn(e)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	p.files = append(p.files, FileEntry{Path: name, SHA256: hex.EncodeToString(e.h.Sum(nil)), Bytes: e.n, Records: e.records, Kind: kind})
	p.bytes += e.n
	return nil
}

func (p *dirPacker) addRaw(name, kind string, content []byte) error {
	return p.add(name, kind, func(e *entry) error {
		_, err := e.Write(content)
		return err
	})
}

// fileAdder 是 packer 与 dirPacker 共同的写文件接口：导出与合并用同一批「写某个文件」的函数。
type fileAdder interface {
	add(name, kind string, fn func(e *entry) error) error
	addRaw(name, kind string, content []byte) error
}

// prepareOutDir 确认输出目录可以写：不存在就建；存在则必须是空目录。返回清理函数（失败时调用，只删这次写进去的东西）。
func prepareOutDir(dir string) (cleanup func(), err error) {
	st, err := os.Stat(dir)
	switch {
	case err == nil:
		if !st.IsDir() {
			return nil, mergeErr("%s 已存在，而且不是目录", dir)
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		if len(ents) > 0 {
			return nil, mergeErr("%s 不是空目录；请换一个新目录，避免和已有文件混在一起", dir)
		}
		return func() {
			ents, _ := os.ReadDir(dir)
			for _, e := range ents {
				_ = os.RemoveAll(filepath.Join(dir, e.Name()))
			}
		}, nil
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		return func() { _ = os.RemoveAll(dir) }, nil
	default:
		return nil, err
	}
}

// Merge 把 pkgs（第一个是完整包，其后依次是增量包）合并到 outDir。调用方先用 OpenPackage 打开并确认各包自身没有问题。
func Merge(pkgs []*Package, outDir string) (*MergeReport, error) {
	if len(pkgs) == 0 {
		return nil, mergeErr("没有给出任何包")
	}
	items := make([]ChainItem, len(pkgs))
	for i, p := range pkgs {
		if p == nil || p.Manifest == nil {
			return nil, mergeErr("第 %d 个包读不出清单", i+1)
		}
		items[i] = ChainItem{Name: p.Path, Manifest: p.Manifest, ManifestSHA256: p.ManifestSHA256}
	}
	if probs := VerifyChain(items); len(probs) > 0 {
		return nil, mergeErr("包链不成立：%s", probs[0])
	}
	st := newMergeState()
	for i, p := range pkgs {
		if err := st.apply(p); err != nil {
			return nil, mergeErr("%s（第 %d 个包）：%v", p.Path, i+1, err)
		}
	}
	last := pkgs[len(pkgs)-1].Manifest

	cleanup, err := prepareOutDir(outDir)
	if err != nil {
		return nil, err
	}
	rep, err := st.assemble(last, pkgs, outDir)
	if err != nil {
		cleanup()
		return nil, err
	}
	// 写完当一个包再核对一遍：自己产出的东西自己先过一遍校验。
	out, probs, err := OpenPackage(outDir)
	if err != nil {
		cleanup()
		return nil, err
	}
	defer out.Close()
	if len(probs) > 0 {
		cleanup()
		return nil, mergeErr("合并结果没有通过自检：%s", probs[0])
	}
	return rep, nil
}

// assemble 按导出同样的顺序、用同样的函数把状态写成一个完整包的目录形式。
func (s *mergeState) assemble(last *Manifest, pkgs []*Package, outDir string) (*MergeReport, error) {
	include := map[string]bool(nil)
	if len(last.Scope.Include) > 0 {
		include = map[string]bool{}
		for _, k := range last.Scope.Include {
			include[k] = true
		}
	}
	has := func(cat string) bool { return include == nil || include[cat] }
	dp := &dirPacker{root: outDir, seen: map[string]bool{}}

	// 先把需要类型的记录解出来（同时核对「再编码得到原文」）。
	workflows := s.workflows.live()
	sortLines(workflows, func(a, b Key) bool { return a[0] < b[0] })
	groups := s.groups.live()
	sortLines(groups, func(a, b Key) bool { return a[0] < b[0] })
	groupRecs := make([]GroupRecord, len(groups))
	for i, g := range groups {
		if err := decodeRecord(g.line, &groupRecs[i]); err != nil {
			return nil, mergeErr("群 %s 的记录：%v", g.key[0], err)
		}
	}

	if err := writeReadmeTo(dp, last.Project.Name, last.Project.Slug, last.Scope.Include); err != nil {
		return nil, err
	}
	if err := dp.add("workflows.jsonl", KindData, func(e *entry) error { return writeRawLines(e, workflows) }); err != nil {
		return nil, err
	}

	// 工作流记录里的 sessions_file 必须等于「按合并后的工作流集合重新取名」的结果（不变量 I1 的一次现场验证）。
	sessionFiles := map[string]string{}
	sn := newNamer()
	for _, w := range workflows {
		var wr struct {
			Rounds       int    `json:"rounds"`
			SessionsFile string `json:"sessions_file"`
		}
		if err := json.Unmarshal(w.line, &wr); err != nil {
			return nil, mergeErr("工作流 %s 的记录：%v", w.key[0], err)
		}
		if wr.Rounds > 0 {
			sessionFiles[w.key[0]] = "sessions/" + sn.stem(w.key[0]) + ".jsonl"
		}
		if has(IncludeSessions) && wr.SessionsFile != sessionFiles[w.key[0]] {
			return nil, mergeErr("工作流 %s 记录里的会话文件是 %q，按合并后的集合应为 %q——包链不自洽", w.key[0], wr.SessionsFile, sessionFiles[w.key[0]])
		}
	}

	var totalMsgs, totalSessions int
	ranges := IDRanges{GroupMessages: map[string]SeqRange{}}
	if has(IncludeGroups) {
		gn := newNamer()
		finalGroups := make([]GroupRecord, 0, len(groupRecs))
		for i, g := range groups {
			rec := groupRecs[i]
			gid := g.key[0]
			stem := gn.stem(gid)
			exp := GroupExported{File: "groups/" + stem + ".jsonl", MarkdownFile: "groups/" + stem + ".md"}
			list := s.messages[gid]
			if list == nil {
				list = &msgList{}
			}
			if err := list.renameSenders(groupRecordNames(rec)); err != nil {
				return nil, mergeErr("群 %s 的消息重新取发送者名字失败：%v", gid, err)
			}
			if err := dp.add(exp.File, KindData, func(e *entry) error {
				for _, l := range list.lines {
					if err := e.writeLine(append(append([]byte(nil), l...), '\n')); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return nil, err
			}
			if err := dp.add(exp.MarkdownFile, KindMarkdown, func(e *entry) error {
				for _, r := range list.recs {
					if err := writeGroupMessageMD(e, r); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return nil, err
			}
			if n := len(list.recs); n > 0 {
				first, lastMsg := list.recs[0], list.recs[n-1]
				exp.FromSeq, exp.ToSeq, exp.Count = first.Seq, lastMsg.Seq, n
				exp.FirstID, exp.LastID, exp.FirstAt, exp.LastAt = first.ID, lastMsg.ID, first.At, lastMsg.At
				ranges.GroupMessages[gid] = SeqRange{FirstSeq: first.Seq, LastSeq: lastMsg.Seq, FirstID: first.ID, LastID: lastMsg.ID}
				if lastMsg.Seq > rec.LastSeq {
					return nil, mergeErr("群 %s 的最后一条消息是 seq %d，群记录的 last_seq 却只有 %d", gid, lastMsg.Seq, rec.LastSeq)
				}
			}
			totalMsgs += len(list.recs)
			rec.Exported = exp
			finalGroups = append(finalGroups, rec)
		}
		for gid := range s.messages {
			if s.groups.idx[Key{gid}.String()] == nil {
				return nil, mergeErr("有群 %s 的消息，却没有这个群的记录", gid)
			}
		}
		if err := dp.add("groups.jsonl", KindData, func(e *entry) error {
			for _, r := range finalGroups {
				if err := e.jsonLine(r); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}

	var taskRecs []TaskRecord
	var confirmRecs []ConfirmRecord
	var inboxMin, inboxMax uint
	inboxN := 0
	if has(IncludeTasks) {
		tasks := s.tasks.live()
		sortLines(tasks, func(a, b Key) bool {
			if a[0] != b[0] {
				return a[0] < b[0]
			}
			return atoi(a[1]) < atoi(b[1])
		})
		taskRecs = make([]TaskRecord, len(tasks))
		for i, t := range tasks {
			if err := decodeRecord(t.line, &taskRecs[i]); err != nil {
				return nil, mergeErr("任务 %s：%v", t.key.String(), err)
			}
		}
		if err := dp.add("tasks.jsonl", KindData, func(e *entry) error { return writeRawLines(e, tasks) }); err != nil {
			return nil, err
		}
		if err := dp.add("tasks.md", KindMarkdown, func(e *entry) error { return writeTasksMD(e, last.Project.Name, taskRecs) }); err != nil {
			return nil, err
		}
		mods := s.modules.live()
		sortLines(mods, func(a, b Key) bool {
			if a[0] != b[0] {
				return a[0] < b[0]
			}
			return a[1] < b[1]
		})
		if err := dp.add("task-modules.jsonl", KindData, func(e *entry) error { return writeRawLines(e, mods) }); err != nil {
			return nil, err
		}
		if n := len(taskRecs); n > 0 {
			lo, hi := taskRecs[0].ID, taskRecs[0].ID
			for _, r := range taskRecs {
				if r.ID < lo {
					lo = r.ID
				}
				if r.ID > hi {
					hi = r.ID
				}
			}
			ranges.Tasks = &IDRange{First: lo, Last: hi}
		}
	}
	if has(IncludeConfirms) {
		items := s.confirms.live()
		sortLines(items, func(a, b Key) bool {
			if a[0] != b[0] {
				return a[0] < b[0]
			}
			return atoi(a[1]) < atoi(b[1])
		})
		confirmRecs = make([]ConfirmRecord, len(items))
		for i, c := range items {
			if err := decodeRecord(c.line, &confirmRecs[i]); err != nil {
				return nil, mergeErr("确认项 %s：%v", c.key.String(), err)
			}
		}
		if err := dp.add("confirms.jsonl", KindData, func(e *entry) error { return writeRawLines(e, items) }); err != nil {
			return nil, err
		}
		if err := dp.add("confirms.md", KindMarkdown, func(e *entry) error { return writeConfirmsMD(e, last.Project.Name, confirmRecs) }); err != nil {
			return nil, err
		}
		if n := len(confirmRecs); n > 0 {
			lo, hi := confirmRecs[0].ID, confirmRecs[0].ID
			for _, r := range confirmRecs {
				if r.ID < lo {
					lo = r.ID
				}
				if r.ID > hi {
					hi = r.ID
				}
			}
			ranges.Confirms = &IDRange{First: lo, Last: hi}
		}
	}
	if has(IncludeInbox) {
		rows := s.inbox.live()
		sortLines(rows, func(a, b Key) bool { return atoi(a[0]) < atoi(b[0]) })
		if err := dp.add("inbox-user.jsonl", KindData, func(e *entry) error { return writeRawLines(e, rows) }); err != nil {
			return nil, err
		}
		inboxN = len(rows)
		if inboxN > 0 {
			inboxMin, inboxMax = uint(atoi(rows[0].key[0])), uint(atoi(rows[inboxN-1].key[0]))
			ranges.Inbox = &IDRange{First: inboxMin, Last: inboxMax}
		}
	}
	if has(IncludeSessions) {
		for _, w := range workflows {
			file, ok := sessionFiles[w.key[0]]
			if !ok {
				continue
			}
			set := s.sessions[w.key[0]]
			var rows []*mline
			if set != nil {
				rows = set.live()
			}
			recs := make([]SessionRecord, len(rows))
			for i, r := range rows {
				if err := decodeRecord(r.line, &recs[i]); err != nil {
					return nil, mergeErr("会话 %s：%v", r.key.String(), err)
				}
			}
			if err := dp.add(file, KindData, func(e *entry) error { return writeRawLines(e, rows) }); err != nil {
				return nil, err
			}
			if err := dp.add(strings.TrimSuffix(file, ".jsonl")+".md", KindMarkdown, func(e *entry) error {
				for _, r := range recs {
					if err := writeSessionMD(e, r); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return nil, err
			}
			totalSessions += len(recs)
		}
		for w := range s.sessions {
			if _, ok := sessionFiles[w]; !ok && len(s.sessions[w].live()) > 0 {
				return nil, mergeErr("工作流 %s 在合并结果里没有会话文件，却留有会话记录（它已离开范围，或 rounds 与会话不符）", w)
			}
		}
	}
	if has(IncludeDocs) && len(s.docs) > 0 {
		renamedFrom := map[string]string{}
		for _, r := range last.DocRenames {
			renamedFrom[r.To] = r.From
		}
		type doc struct{ orig, name string }
		docs := make([]doc, 0, len(s.docs))
		for name := range s.docs {
			orig := name
			if from, ok := renamedFrom[name]; ok {
				orig = from
			}
			docs = append(docs, doc{orig, name})
		}
		sort.Slice(docs, func(i, j int) bool { return docs[i].orig < docs[j].orig })
		for _, d := range docs {
			if err := dp.addRaw("docs/"+d.name, KindDoc, s.docs[d.name]); err != nil {
				return nil, err
			}
		}
	}

	// 与链上最后一个包清单里的整体状态对账。
	var taskMax, confirmMax uint
	for _, r := range taskRecs {
		if r.ID > taskMax {
			taskMax = r.ID
		}
	}
	for _, r := range confirmRecs {
		if r.ID > confirmMax {
			confirmMax = r.ID
		}
	}
	got := Counts{Workflows: len(workflows), Groups: len(groups), GroupMessages: totalMsgs, Tasks: len(taskRecs),
		TaskModules: len(s.modules.live()), Confirms: len(confirmRecs), Inbox: inboxN, Sessions: totalSessions, Docs: last.Counts.Docs}
	if !has(IncludeGroups) {
		got.Groups = 0
	}
	if !has(IncludeTasks) {
		got.TaskModules = 0
	}
	if got != last.Counts {
		return nil, mergeErr("合并结果的各类记录数 %+v 与最后一个包清单里的整体状态 %+v 对不上", got, last.Counts)
	}
	if !sameJSON(ranges, last.IDRanges) {
		return nil, mergeErr("合并结果的 id_ranges 与最后一个包清单里的不一致")
	}
	if last.Watermark.TaskMaxID != taskMax || last.Watermark.ConfirmMaxID != confirmMax || inboxMax > last.Watermark.InboxMaxID {
		return nil, mergeErr("合并结果的编号水位与最后一个包清单里的 watermark 对不上")
	}
	if has(IncludeGroups) {
		if len(last.Watermark.GroupLastSeq) != len(groups) {
			return nil, mergeErr("watermark.group_last_seq 里有 %d 个群，合并结果里有 %d 个", len(last.Watermark.GroupLastSeq), len(groups))
		}
		for i, g := range groups {
			if w, ok := last.Watermark.GroupLastSeq[g.key[0]]; !ok || w != groupRecs[i].LastSeq {
				return nil, mergeErr("群 %s 的 last_seq 与 watermark 对不上", g.key[0])
			}
		}
	}

	m := *last
	m.FormatVersion = FormatVersion
	m.Mode, m.Baseline, m.BasedOn, m.Before, m.Delta = "", nil, nil, nil, nil
	m.Files = append([]FileEntry(nil), dp.files...)
	m.MergedFrom = nil
	for _, p := range pkgs {
		mode := "full"
		if p.Manifest.Mode != "" {
			mode = p.Manifest.Mode
		}
		m.MergedFrom = append(m.MergedFrom, MergedFrom{Mode: mode, ManifestSHA256: p.ManifestSHA256, ExportedAt: p.Manifest.ExportedAt})
	}
	raw, err := m.Marshal()
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(outDir, ManifestName), raw, 0o644); err != nil {
		return nil, err
	}
	return &MergeReport{Manifest: &m, Packages: len(pkgs), Files: len(dp.files) + 1, Bytes: dp.bytes + int64(len(raw))}, nil
}

// writeRawLines 把集合里的行原样（再补上换行）写出；记录数按行计。
func writeRawLines(e *entry, lines []*mline) error {
	for _, l := range lines {
		if err := e.writeLine(append(append([]byte(nil), l.line...), '\n')); err != nil {
			return err
		}
	}
	return nil
}

func sortLines(lines []*mline, less func(a, b Key) bool) {
	sort.SliceStable(lines, func(i, j int) bool { return less(lines[i].key, lines[j].key) })
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
