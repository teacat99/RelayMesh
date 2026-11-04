package archive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// ---------------------------------------------------------------- 测试脚手架

// GroupMessageCount 让 fakeSource 实现 MessageCounter（真实的 store 数据源也实现它）。
func (f *fakeSource) GroupMessageCount(_ context.Context, groupID string, uptoSeq int64) (int, error) {
	n := 0
	for _, m := range f.msgs[groupID] {
		if m.Seq <= uptoSeq {
			n++
		}
	}
	return n, nil
}

// noCounter 把数据源包一层，藏起 MessageCounter：模拟读不到条数的数据源。
type noCounter struct{ Source }

// docStore 是可以改的文档集合。
type docStore struct{ files []DocFile }

func (d *docStore) list(context.Context) ([]DocFile, error) {
	return append([]DocFile(nil), d.files...), nil
}

func (d *docStore) set(path, content string) {
	for i := range d.files {
		if d.files[i].Path == path {
			d.files[i].Content = []byte(content)
			return
		}
	}
	d.files = append(d.files, DocFile{Path: path, Content: []byte(content)})
}

func (d *docStore) remove(path string) {
	for i := range d.files {
		if d.files[i].Path == path {
			d.files = append(d.files[:i], d.files[i+1:]...)
			return
		}
	}
}

// registered 是一次登记的基线（登记时走一遍编码 / 解码，保证测的是真实的存储格式）。
type registered struct {
	id          string
	manifestSHA string
	b           *Baseline
}

type incEnv struct {
	t     *testing.T
	src   Source
	docs  *docStore
	bases map[string]*registered
	now   time.Time
}

func newIncEnv(t *testing.T, src Source) *incEnv {
	t.Helper()
	docs, _ := docsFixture(context.Background())
	return &incEnv{t: t, src: src, docs: &docStore{files: docs}, bases: map[string]*registered{}, now: baseOpts().Now}
}

func (e *incEnv) opts() Options {
	o := baseOpts()
	o.Now = e.now
	o.Docs = e.docs.list
	return o
}

func (e *incEnv) register(id string) func(*Baseline, string) error {
	return func(b *Baseline, sum string) error {
		enc, err := b.Encode()
		if err != nil {
			return err
		}
		dec, err := DecodeBaseline(enc)
		if err != nil {
			return err
		}
		e.bases[id] = &registered{id: id, manifestSHA: sum, b: dec}
		return nil
	}
}

// full 做一次登记基线的完整导出。
func (e *incEnv) full(id string) ([]byte, *Manifest) {
	e.t.Helper()
	o := e.opts()
	o.NewBaselineID, o.OnBaseline = id, e.register(id)
	return export(e.t, e.src, o)
}

// since 做一次相对 base 的增量导出，登记成 id。
func (e *incEnv) since(base, id string) ([]byte, *Manifest) {
	e.t.Helper()
	data, m, err := e.trySince(base, id)
	if err != nil {
		e.t.Fatalf("增量导出失败：%v", err)
	}
	return data, m
}

func (e *incEnv) trySince(base, id string) ([]byte, *Manifest, error) {
	r := e.bases[base]
	if r == nil {
		e.t.Fatalf("没有登记过基线 %s", base)
	}
	o := e.opts()
	o.Since = &Since{BaselineID: r.id, ManifestSHA256: r.manifestSHA, Baseline: r.b}
	o.NewBaselineID, o.OnBaseline = id, e.register(id)
	var buf bytes.Buffer
	m, err := Export(context.Background(), e.src, o, &buf)
	return buf.Bytes(), m, err
}

// freshFull 做一次不登记基线的完整导出（与合并结果对照用）。
func (e *incEnv) freshFull() []byte {
	e.t.Helper()
	data, _ := export(e.t, e.src, e.opts())
	return data
}

func writeTemp(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func openAll(t *testing.T, paths ...string) []*Package {
	t.Helper()
	var out []*Package
	for _, p := range paths {
		pkg, probs, err := OpenPackage(p)
		if err != nil {
			t.Fatalf("打开 %s 失败：%v", p, err)
		}
		if len(probs) > 0 {
			t.Fatalf("%s 自身有问题：%v", p, probs)
		}
		t.Cleanup(func() { pkg.Close() })
		out = append(out, pkg)
	}
	return out
}

// mergeZips 把若干 zip（按顺序）合并到一个新目录。
func mergeZips(t *testing.T, zips ...[]byte) (string, *MergeReport, error) {
	t.Helper()
	var paths []string
	for i, z := range zips {
		paths = append(paths, writeTemp(t, fmt.Sprintf("p%d.zip", i), z))
	}
	out := filepath.Join(t.TempDir(), "merged")
	rep, err := Merge(openAll(t, paths...), out)
	return out, rep, err
}

func readDir(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		b, err := os.ReadFile(p)
		files[filepath.ToSlash(rel)] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// assertSameAsFull：合并出的目录与一份新做的完整导出，除 manifest.json 之外逐字节相同；清单除 merged_from 外相同。
func assertSameAsFull(t *testing.T, dir string, full []byte) {
	t.Helper()
	got := readDir(t, dir)
	want := unzip(t, full)
	var names, wantNames []string
	for n := range got {
		if n != ManifestName {
			names = append(names, n)
		}
	}
	for n := range want.files {
		if n != ManifestName {
			wantNames = append(wantNames, n)
		}
	}
	sort.Strings(names)
	sort.Strings(wantNames)
	if strings.Join(names, "\n") != strings.Join(wantNames, "\n") {
		t.Fatalf("文件集合不同：\n合并 %v\n完整 %v", names, wantNames)
	}
	for _, n := range names {
		if !bytes.Equal(got[n], want.files[n]) {
			t.Errorf("%s 与新做的完整导出不是逐字节相同\n合并：%.400q\n完整：%.400q", n, got[n], want.files[n])
		}
	}
	var gm, wm Manifest
	if err := json.Unmarshal(got[ManifestName], &gm); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want.files[ManifestName], &wm); err != nil {
		t.Fatal(err)
	}
	if len(gm.MergedFrom) == 0 {
		t.Error("合并结果的清单应记录 merged_from")
	}
	gm.MergedFrom = nil
	gj, _ := json.MarshalIndent(&gm, "", "  ")
	wj, _ := json.MarshalIndent(&wm, "", "  ")
	if !bytes.Equal(gj, wj) {
		t.Errorf("清单（去掉 merged_from）与完整导出的清单不同：\n合并：%s\n完整：%s", gj, wj)
	}
}

func chatMsg(group string, id uint, seq int64, kind, body string, at time.Time) model.ChatMessage {
	return model.ChatMessage{ID: id, ConversationID: group, Seq: seq, SenderKind: "workflow", SenderRef: "wf-main", Kind: kind, Body: body, CreatedAt: at}
}

func (f *fakeSource) addMessages(group string, n int) {
	ms := f.msgs[group]
	var seq int64
	var id uint = 9000
	if len(ms) > 0 {
		seq, id = ms[len(ms)-1].Seq, ms[len(ms)-1].ID
	}
	for i := 1; i <= n; i++ {
		f.msgs[group] = append(f.msgs[group], chatMsg(group, id+uint(i), seq+int64(i), "text", fmt.Sprintf("新消息 %d", seq+int64(i)), t0.Add(48*time.Hour+time.Duration(seq+int64(i))*time.Minute)))
	}
}

func (f *fakeSource) task(board string, seq int) *model.WorkItem {
	for i := range f.tasks.Items {
		if f.tasks.Items[i].BoardKey == board && f.tasks.Items[i].Seq == seq {
			return &f.tasks.Items[i]
		}
	}
	return nil
}

func (f *fakeSource) removeTask(board string, seq int) {
	for i := range f.tasks.Items {
		if f.tasks.Items[i].BoardKey == board && f.tasks.Items[i].Seq == seq {
			f.tasks.Items = append(f.tasks.Items[:i], f.tasks.Items[i+1:]...)
			return
		}
	}
}

func (f *fakeSource) workflow(id string) *WorkflowInfo {
	for i := range f.wfs {
		if f.wfs[i].ID == id {
			return &f.wfs[i]
		}
	}
	return nil
}

func (f *fakeSource) removeWorkflow(id string) {
	for i := range f.wfs {
		if f.wfs[i].ID == id {
			f.wfs = append(f.wfs[:i], f.wfs[i+1:]...)
			break
		}
	}
	delete(f.sessions, id)
}

func (f *fakeSource) removeGroup(id string) {
	for i := range f.groups {
		if f.groups[i].ID == id {
			f.groups = append(f.groups[:i], f.groups[i+1:]...)
			break
		}
	}
	delete(f.msgs, id)
}

func (f *fakeSource) addSession(wf string, rowID int64, id, summary string) {
	row := SessionRow{RowID: rowID, FeedbackSession: model.FeedbackSession{ID: id, WorkflowID: wf, Status: "completed", Summary: summary, CreatedAt: t0.Add(72 * time.Hour), UpdatedAt: t0.Add(72 * time.Hour)}}
	rows := append(f.sessions[wf], row)
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].RowID < rows[j].RowID }) // 真实的数据源按追加序给
	f.sessions[wf] = rows
	if w := f.workflow(wf); w != nil {
		w.Rounds = len(rows)
	}
}

func (f *fakeSource) removeSession(wf, id string) {
	rows := f.sessions[wf]
	for i := range rows {
		if rows[i].ID == id {
			f.sessions[wf] = append(rows[:i], rows[i+1:]...)
			break
		}
	}
	if w := f.workflow(wf); w != nil {
		w.Rounds = len(f.sessions[wf])
	}
}

func (f *fakeSource) session(wf, id string) *SessionRow {
	for i := range f.sessions[wf] {
		if f.sessions[wf][i].ID == id {
			return &f.sessions[wf][i]
		}
	}
	return nil
}

func (f *fakeSource) removeInbox(id uint) {
	for i := range f.inbox {
		if f.inbox[i].ID == id {
			f.inbox = append(f.inbox[:i], f.inbox[i+1:]...)
			return
		}
	}
}

func verifyZip(t *testing.T, data []byte) []Problem {
	t.Helper()
	_, probs := Verify(bytes.NewReader(data), int64(len(data)))
	return probs
}

func hasProblem(probs []Problem, sub string) bool {
	for _, p := range probs {
		if strings.Contains(p.String(), sub) {
			return true
		}
	}
	return false
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------- 验收：完整包 + N 个增量包 合并 = 同一时刻的完整导出

func TestIncremental_MergeEqualsFreshFull(t *testing.T) {
	f := buildFake(23, 40)
	env := newIncEnv(t, f)
	full0, m0 := env.full("bl-0")
	if m0.Baseline == nil || m0.Baseline.ID != "bl-0" || m0.Baseline.Kind != BaselineFull {
		t.Fatalf("完整包应登记基线：%+v", m0.Baseline)
	}

	// ---- 第 1 轮：每一类各做一点新增 / 改动 / 删除
	env.now = env.now.Add(time.Hour)
	f.addMessages("grp:aaaa1111", 4)
	f.addMessages("grp:bbbb2222", 1)
	f.groups = append(f.groups, GroupInfo{
		Conversation: model.Conversation{ID: "grp:cccc3333", Kind: "group", Title: "新群", CreatedBy: "human", CreatedAt: t0.Add(50 * time.Hour)},
		Members:      []GroupMember{{ConversationMember: model.ConversationMember{MemberKind: "human", MemberRef: "human", Role: "owner", JoinedAt: t0.Add(50 * time.Hour)}, Name: "你"}},
	})
	f.msgs["grp:cccc3333"] = []model.ChatMessage{
		chatMsg("grp:cccc3333", 8001, 1, "system", "group_created", t0.Add(50*time.Hour)),
		chatMsg("grp:cccc3333", 8002, 2, "text", "新群的第一句", t0.Add(51*time.Hour)),
	}
	f.groups[0].Title = "项目讨论（改名）"
	task := f.task("p7", 1)
	task.Progress, task.State, task.UpdatedAt = "快做完了", "review", t0.Add(2*time.Hour)
	f.tasks.Items = append(f.tasks.Items, model.WorkItem{ID: 14, BoardKey: "p7", Seq: 3, WorkflowID: "wf-main", Title: "新任务", Kind: "feature", State: "todo", CreatedBy: "agent", CreatedAt: t0.Add(3 * time.Hour), UpdatedAt: t0.Add(3 * time.Hour)})
	f.removeTask("w:wf:odd/ID 1", 1)
	f.tasks.Modules = append(f.tasks.Modules, model.WorkModule{ID: 3, BoardKey: "p7", Path: "核心/新功能", Name: "新功能", Depth: 1, Sort: 1, WorkflowID: "wf-main", CreatedAt: t0})
	f.tasks.Modules[1].Description = "补了说明"
	f.confirms[0].Status, f.confirms[0].AnswerJSON, f.confirms[0].AnsweredAt = "answered", `{"options":["a"],"by":"human"}`, ptrTime(t0.Add(4*time.Hour))
	f.confirms = append(f.confirms, model.ConfirmItem{ID: 33, WorkflowID: "wf-main", Seq: 3, Kind: "ask", Title: "第三个问题", OptionsJSON: `[{"id":"x","label":"X"}]`, Risk: "L1", Status: "pending", CreatedBy: "agent", CreatedAt: t0.Add(5 * time.Hour), UpdatedAt: t0.Add(5 * time.Hour)})
	f.confirms = append(f.confirms[:2], f.confirms[3:]...) // 删掉 wf-branch/1（ID 32）
	f.inbox = append(f.inbox, model.QueuedFeedback{ID: 5900, WorkflowID: "wf-main", Kind: "append", Status: "consumed", ResponseText: "新的追加", UserMessages: model.StringArray{"新的追加"}, CreatedAt: t0.Add(6 * time.Hour), AckedAt: ptrTime(t0.Add(7 * time.Hour)), DeliveredAt: ptrTime(t0.Add(7 * time.Hour)), DeliveredVia: "feedback"})
	f.inbox[3].ResponseText = "追加 4（改过）"
	f.removeInbox(5010)
	f.addSession("wf-main", 400, "s-8", "第 8 轮汇报")
	f.session("wf-main", "s-2").ResponseText = "答复 2（改过）"
	f.removeSession("wf-main", "s-4")
	f.wfs = append(f.wfs, WorkflowInfo{ID: "wf-new", Title: "新工作流", Via: ViaDirectory, FirstAt: t0.Add(10 * time.Hour), LastAt: t0.Add(11 * time.Hour)})
	f.addSession("wf-new", 401, "n-1", "新工作流的汇报")
	f.workflow("wf-main").Title = "主会话（改名）"
	env.docs.set("design/a.md", "# a\n改过的正文\n")
	env.docs.set("design/b.md", "# b\n新文档\n")
	env.docs.remove("z/last.md")
	inc1, mi1 := env.since("bl-0", "bl-1")

	if mi1.FormatVersion != FormatVersionIncremental || mi1.Mode != ModeIncremental {
		t.Fatalf("增量包的版本 / mode 不对：%d %q", mi1.FormatVersion, mi1.Mode)
	}
	if mi1.BasedOn == nil || mi1.BasedOn.BaselineID != "bl-0" || mi1.BasedOn.ManifestSHA256 != env.bases["bl-0"].manifestSHA {
		t.Fatalf("based_on 不对：%+v", mi1.BasedOn)
	}
	if mi1.Baseline == nil || mi1.Baseline.ID != "bl-1" || mi1.Baseline.Kind != BaselineIncremental || mi1.Baseline.Parent != "bl-0" {
		t.Fatalf("baseline 不对：%+v", mi1.Baseline)
	}
	if mi1.Before == nil || !sameJSON(*mi1.Before, m0.Watermark) {
		t.Fatalf("before 应等于基线的水位：%+v vs %+v", mi1.Before, m0.Watermark)
	}
	if probs := verifyZip(t, inc1); len(probs) > 0 {
		t.Fatalf("增量包自身校验不过：%v", probs)
	}
	d1 := *mi1.Delta
	if d1[deltaGroupMessages] != (DeltaCount{Added: 4 + 1 + 2}) {
		t.Errorf("群消息应新增 7 条（含新群的 2 条）：%+v", d1[deltaGroupMessages])
	}
	if d1[deltaInbox] != (DeltaCount{Added: 1, Changed: 1, Deleted: 1}) {
		t.Errorf("追加的变化不对：%+v", d1[deltaInbox])
	}
	if d1[deltaDocs] != (DeltaCount{Added: 1, Changed: 1, Deleted: 1}) {
		t.Errorf("文档的变化不对：%+v", d1[deltaDocs])
	}

	// ---- 第 2 轮：群离开范围、工作流被删、会话的旧位置被插入、同名（只差大小写）的文档
	env.now = env.now.Add(time.Hour)
	f.addMessages("grp:aaaa1111", 2)
	f.removeGroup("grp:bbbb2222")
	f.removeWorkflow("wf:odd/ID 1")
	f.task("p7", 2).Conclusion = "二次修复"
	f.addSession("wf-branch", 150, "b-0", "补进来的更早的一行") // rowid 比现存的都小：顺序模拟对不上，整份重发
	f.session("wf-main", "s-8").ResponseText = "答复 8"
	env.docs.set("Docs/Plan.md", "# plan\n")
	env.docs.set("docs/plan.md", "# plan 小写\n") // 只差大小写的两篇：后到的改名
	inc2, mi2 := env.since("bl-1", "bl-2")
	if d := (*mi2.Delta)[deltaGroups]; d.Deleted != 1 {
		t.Fatalf("应有 1 个群被删：%+v", *mi2.Delta)
	}
	if d := (*mi2.Delta)[deltaWorkflows]; d.Deleted != 1 {
		t.Fatalf("应有 1 个工作流被删：%+v", *mi2.Delta)
	}
	var sawReplace bool
	for _, fe := range mi2.Files {
		if fe.Op == OpReplace && strings.HasPrefix(fe.Path, "sessions/") {
			sawReplace = true
			if fe.Subject != "wf-branch" {
				t.Errorf("整份重发的会话文件应登记 subject=wf-branch：%+v", fe)
			}
		}
	}
	if !sawReplace {
		t.Fatalf("会话顺序被打乱时应整份重发（op=replace）：%+v", mi2.Files)
	}

	// ---- 第 3 轮：基线之前的旧消息被动过（现在的系统不会，将来可能出现的删除）：该群的消息整份重发
	env.now = env.now.Add(time.Hour)
	f.msgs["grp:aaaa1111"] = append(f.msgs["grp:aaaa1111"][:2], f.msgs["grp:aaaa1111"][3:]...) // 删掉 seq 3
	f.addMessages("grp:aaaa1111", 1)
	inc3, mi3 := env.since("bl-2", "bl-3")
	var replaceMsgs bool
	for _, fe := range mi3.Files {
		if fe.Op == OpReplace && strings.HasPrefix(fe.Path, "groups/") {
			replaceMsgs = true
		}
	}
	if !replaceMsgs {
		t.Fatalf("旧消息被动过应整份重发该群的消息：%+v", mi3.Files)
	}

	// ---- 第 4 轮：什么都没变
	env.now = env.now.Add(time.Hour)
	inc4, mi4 := env.since("bl-3", "bl-4")
	if len(*mi4.Delta) != 0 {
		t.Fatalf("没有变化时 delta 应为空：%+v", *mi4.Delta)
	}
	for _, fe := range mi4.Files {
		if fe.Path != "README.md" {
			t.Fatalf("没有变化时增量包里只该有 README：%+v", mi4.Files)
		}
	}

	// ---- 合并并与「同一时刻新做的完整导出」对照
	out, rep, err := mergeZips(t, full0, inc1, inc2, inc3, inc4)
	if err != nil {
		t.Fatalf("合并失败：%v", err)
	}
	if rep.Packages != 5 {
		t.Fatalf("应合并 5 个包：%+v", rep)
	}
	assertSameAsFull(t, out, env.freshFull())

	// 合并的结果本身是个有效的包
	pkg, probs, err := OpenPackage(out)
	if err != nil || len(probs) > 0 {
		t.Fatalf("合并结果应是个有效的包：%v %v", probs, err)
	}
	pkg.Close()
}

// 链上任何一段前缀也能合并，并且与那一刻新做的完整导出相同（每个增量都是相对「前一个包」的，不是相对完整包）。
func TestIncremental_EveryPrefixOfTheChainMergesToThatMoment(t *testing.T) {
	f := buildFake(9, 14)
	env := newIncEnv(t, f)
	zips := [][]byte{}
	full0, _ := env.full("bl-0")
	zips = append(zips, full0)
	fresh := [][]byte{env.freshFull()}

	steps := []func(){
		func() { f.addMessages("grp:aaaa1111", 3) },
		func() { f.task("p7", 1).Progress = "第二步"; f.removeInbox(5001) },
		func() {
			f.addSession("wf-main", 410, "s-9", "第 9 轮")
			env.docs.set("design/a.md", "# a\n三改\n")
		},
		func() { f.workflow("wf-branch").Title = "分支（改名）"; f.removeSession("wf-branch", "b-1") },
	}
	prev := "bl-0"
	for i, step := range steps {
		env.now = env.now.Add(time.Minute)
		step()
		id := fmt.Sprintf("bl-%d", i+1)
		inc, _ := env.since(prev, id)
		prev = id
		zips = append(zips, inc)
		fresh = append(fresh, env.freshFull())
	}
	for k := 1; k <= len(steps); k++ {
		out, _, err := mergeZips(t, zips[:k+1]...)
		if err != nil {
			t.Fatalf("合并前 %d 个包失败：%v", k+1, err)
		}
		assertSameAsFull(t, out, fresh[k])
	}
}

// ---------------------------------------------------------------- 增量包的形状

func TestIncremental_PackageContainsOnlyChanges(t *testing.T) {
	f := buildFake(10, 12)
	env := newIncEnv(t, f)
	env.full("bl-0")
	env.now = env.now.Add(time.Minute)
	f.addMessages("grp:aaaa1111", 2)
	f.task("p7", 1).Progress = "又推进了"
	f.removeInbox(5003)
	data, m := env.since("bl-0", "bl-1")
	u := unzip(t, data)

	for _, name := range u.names {
		if strings.HasSuffix(name, ".md") && name != "README.md" {
			t.Errorf("增量包里不该有 .md 渲染：%s", name)
		}
	}
	if got := lines(u.files["tasks.jsonl"]); len(got) != 1 || !strings.Contains(got[0], "又推进了") {
		t.Errorf("tasks.jsonl 应只含改动的那一条：%v", got)
	}
	if _, ok := u.files["workflows.jsonl"]; ok {
		t.Error("工作流没有变化，不该出现 workflows.jsonl")
	}
	var msgFile string
	for _, fe := range m.Files {
		if strings.HasPrefix(fe.Path, "groups/") {
			msgFile = fe.Path
			if fe.Subject != "grp:aaaa1111" || fe.Records != 2 || fe.Op != "" {
				t.Errorf("群消息文件登记不对：%+v", fe)
			}
		}
	}
	if msgFile == "" {
		t.Fatalf("应有新消息文件：%+v", m.Files)
	}
	if got := lines(u.files[msgFile]); len(got) != 2 || !strings.Contains(got[0], `"seq":11`) {
		t.Errorf("新消息应从 seq 11 开始：%v", got)
	}
	tomb := lines(u.files[TombstonesName])
	if len(tomb) != 1 || tomb[0] != `{"kind":"inbox","key":["5003"]}` {
		t.Errorf("墓碑不对：%v", tomb)
	}
	d := *m.Delta
	if d[deltaTasks] != (DeltaCount{Changed: 1}) || d[deltaInbox] != (DeltaCount{Deleted: 1}) || d[deltaGroupMessages] != (DeltaCount{Added: 2}) {
		t.Errorf("delta 不对：%+v", d)
	}
	if d[deltaGroups] != (DeltaCount{Changed: 1}) { // 群记录里有 last_seq：新消息进来它就变了
		t.Errorf("群记录（last_seq 变了）应算一条改动：%+v", d[deltaGroups])
	}
	if len(d) != 4 {
		t.Errorf("只应有这四类变化：%+v", d)
	}
	// counts / id_ranges 是整个项目的状态，与完整包同义
	if m.Counts.GroupMessages != 12+2 || m.Counts.Inbox != 11 || m.Counts.Tasks != 3 {
		t.Errorf("counts 应是整个项目的状态：%+v", m.Counts)
	}
	if r := m.IDRanges.GroupMessages["grp:aaaa1111"]; r.FirstSeq != 1 || r.LastSeq != 12 {
		t.Errorf("id_ranges 应覆盖整个群：%+v", r)
	}
}

func TestIncremental_DataFilesAreDeterministic(t *testing.T) {
	f := buildFake(10, 12)
	env := newIncEnv(t, f)
	env.full("bl-0")
	f.addMessages("grp:aaaa1111", 3)
	f.task("p7", 2).Title = "改了标题"
	a, _ := env.since("bl-0", "bl-1")
	b, _ := env.since("bl-0", "bl-1b")
	ua, ub := unzip(t, a), unzip(t, b)
	if len(ua.files) != len(ub.files) {
		t.Fatalf("文件数不同：%v vs %v", ua.names, ub.names)
	}
	for name, content := range ua.files {
		if name == ManifestName {
			continue // 只差基线编号
		}
		if !bytes.Equal(content, ub.files[name]) {
			t.Errorf("%s 两次增量导出不同", name)
		}
	}
}

// 变化是按内容摘要判断的，不看时间戳：改了又改回去，相对旧基线就不算变化。
func TestIncremental_RevertedChangeIsNotReported(t *testing.T) {
	f := buildFake(5, 5)
	env := newIncEnv(t, f)
	full0, _ := env.full("bl-0")
	task := f.task("p7", 1)
	orig := task.Progress

	env.now = env.now.Add(time.Minute)
	task.Progress = "临时改动"
	inc1, m1 := env.since("bl-0", "bl-1")
	if (*m1.Delta)[deltaTasks] != (DeltaCount{Changed: 1}) {
		t.Fatalf("改动应被发现：%+v", *m1.Delta)
	}

	env.now = env.now.Add(time.Minute)
	task.Progress = orig
	inc2, m2 := env.since("bl-1", "bl-2")
	if (*m2.Delta)[deltaTasks] != (DeltaCount{Changed: 1}) {
		t.Fatalf("相对 bl-1，改回去也是一次改动：%+v", *m2.Delta)
	}
	_, m3 := env.since("bl-0", "bl-3")
	if len(*m3.Delta) != 0 {
		t.Fatalf("相对 bl-0，改回去之后没有任何变化：%+v", *m3.Delta)
	}
	out, _, err := mergeZips(t, full0, inc1, inc2)
	if err != nil {
		t.Fatal(err)
	}
	assertSameAsFull(t, out, env.freshFull())
}

// ---------------------------------------------------------------- 选项与基线的约束

func TestIncremental_OptionsAreValidated(t *testing.T) {
	f := buildFake(3, 3)
	env := newIncEnv(t, f)
	env.full("bl-0")
	r := env.bases["bl-0"]
	since := &Since{BaselineID: r.id, ManifestSHA256: r.manifestSHA, Baseline: r.b}
	for name, mut := range map[string]func(*Options){
		"include":   func(o *Options) { o.Include = []string{"tasks"} },
		"group":     func(o *Options) { o.Groups = []string{"grp:aaaa1111"} },
		"after_seq": func(o *Options) { o.AfterSeq = 2 },
	} {
		o := env.opts()
		o.Since = since
		mut(&o)
		if _, err := Prepare(context.Background(), f, o); !errors.Is(err, ErrInvalidOptions) {
			t.Errorf("%s：增量导出不能再指定范围，应报 ErrInvalidOptions，实际 %v", name, err)
		}
	}
	o := env.opts()
	o.Since = &Since{BaselineID: "x"}
	if _, err := Prepare(context.Background(), f, o); !errors.Is(err, ErrInvalidOptions) {
		t.Errorf("缺少基线应报错：%v", err)
	}
	o = env.opts()
	o.NewBaselineID = "bl-x"
	o.Groups = []string{"grp:aaaa1111"}
	if _, err := Prepare(context.Background(), f, o); !errors.Is(err, ErrInvalidOptions) {
		t.Errorf("登记基线的导出不能只导部分群：%v", err)
	}
}

func TestIncremental_SubsetBaselinesKeepTheirScope(t *testing.T) {
	f := buildFake(6, 6)
	env := newIncEnv(t, f)
	o := env.opts()
	o.Include = []string{"tasks", "confirms"}
	o.NewBaselineID, o.OnBaseline = "bl-0", env.register("bl-0")
	full0, _ := export(t, f, o)
	f.task("p7", 1).Progress = "子集里的改动"
	f.addMessages("grp:aaaa1111", 2) // 不在范围里的类别：增量包里不该出现
	inc1, m1 := env.since("bl-0", "bl-1")
	if got := m1.Scope.Include; len(got) != 3 || got[0] != "workflows" || got[1] != "tasks" || got[2] != "confirms" {
		t.Fatalf("增量包应沿用基线的 include：%v", m1.Scope.Include)
	}
	for _, name := range unzip(t, inc1).names {
		if strings.HasPrefix(name, "groups/") || strings.HasPrefix(name, "sessions/") || strings.HasPrefix(name, "docs/") {
			t.Errorf("子集增量包里不该有 %s", name)
		}
	}
	o2 := env.opts()
	o2.Include = []string{"tasks", "confirms"}
	freshFull, _ := export(t, f, o2)
	out, _, err := mergeZips(t, full0, inc1)
	if err != nil {
		t.Fatal(err)
	}
	assertSameAsFull(t, out, freshFull)
}

func TestIncremental_BaselineMismatchIsAnError(t *testing.T) {
	f := buildFake(3, 3)
	env := newIncEnv(t, f)
	env.full("bl-0")
	// 基线里有 docs，这次却没有提供文档来源：不能把文档当成「全被删了」
	o := env.opts()
	r := env.bases["bl-0"]
	o.Since = &Since{BaselineID: r.id, ManifestSHA256: r.manifestSHA, Baseline: r.b}
	o.Docs = nil
	var buf bytes.Buffer
	if _, err := Export(context.Background(), f, o, &buf); !errors.Is(err, ErrBaselineMismatch) {
		t.Fatalf("应报 ErrBaselineMismatch：%v", err)
	}
}

// 数据源没有实现 MessageCounter 时只比较水位：追加的新消息照样只带增量，合并结果也一样。
func TestIncremental_WithoutMessageCounterOnlyWatermarksAreCompared(t *testing.T) {
	f := buildFake(6, 3)
	env := newIncEnv(t, noCounter{f})
	full0, _ := env.full("bl-0")
	env.now = env.now.Add(time.Minute)
	f.addMessages("grp:aaaa1111", 2)
	inc1, m1 := env.since("bl-0", "bl-1")
	if d := (*m1.Delta)[deltaGroupMessages]; d.Added != 2 {
		t.Fatalf("应只带 2 条新消息：%+v", *m1.Delta)
	}
	out, _, err := mergeZips(t, full0, inc1)
	if err != nil {
		t.Fatal(err)
	}
	assertSameAsFull(t, out, env.freshFull())
}

// ---------------------------------------------------------------- 基线的编码

func TestBaseline_EncodeDecodeRoundTrip(t *testing.T) {
	f := buildFake(8, 8)
	env := newIncEnv(t, f)
	env.full("bl-0")
	b := env.bases["bl-0"].b
	enc, err := b.Encode()
	if err != nil {
		t.Fatal(err)
	}
	dec, err := DecodeBaseline(enc)
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(b, dec) {
		t.Fatal("编码再解码后内容变了")
	}
	if b.Records() == 0 || len(b.Sets[setTasks]) != 3 || b.Groups["grp:aaaa1111"].Count != 8 || b.Groups["grp:aaaa1111"].Upto != 8 {
		t.Fatalf("基线内容不对：%d 条，任务 %d，群 %+v", b.Records(), len(b.Sets[setTasks]), b.Groups)
	}
	if _, err := DecodeBaseline([]byte("not gzip")); err == nil {
		t.Error("坏数据应报错")
	}
	bad := *b
	bad.Version = 99
	enc2, _ := bad.Encode()
	if _, err := DecodeBaseline(enc2); !errors.Is(err, ErrBaselineVersion) {
		t.Errorf("版本不认识应报 ErrBaselineVersion：%v", err)
	}
}

func TestBaseline_DoesNotContainBodies(t *testing.T) {
	f := buildFake(5, 5)
	env := newIncEnv(t, f)
	env.full("bl-0")
	raw, _ := json.Marshal(env.bases["bl-0"].b)
	for _, secret := range []string{"批次任务", "汇报 1", "追加 1", "SECRET-BASE64-DATA", "正文", "做到一半"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("基线里不该有正文：%s", secret)
		}
	}
}

// ---------------------------------------------------------------- 校验：链、篡改

// rewriteZip 返回一份改过的 zip：每个文件过一遍 fn（返回 nil = 删除该文件）。
func rewriteZip(t *testing.T, data []byte, fn func(name string, content []byte) []byte) []byte {
	t.Helper()
	u := unzip(t, data)
	var buf bytes.Buffer
	pk := newPacker(&buf)
	for _, name := range u.names {
		c := fn(name, u.files[name])
		if c == nil {
			continue
		}
		if err := pk.addRaw(name, KindData, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := pk.close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func editManifest(t *testing.T, data []byte, edit func(m map[string]any)) []byte {
	t.Helper()
	return rewriteZip(t, data, func(name string, c []byte) []byte {
		if name != ManifestName {
			return c
		}
		var m map[string]any
		if err := json.Unmarshal(c, &m); err != nil {
			t.Fatal(err)
		}
		edit(m)
		out, _ := json.MarshalIndent(m, "", "  ")
		return append(out, '\n')
	})
}

// rewriteFile 替换包里一个文件的内容，并把清单里它的 SHA-256 / 字节数 / 记录数改成新内容的——
// 模拟「有人改了内容也改了清单」：单包校验过得去，要靠合并时的一致性检查才能发现。
func rewriteFile(t *testing.T, data []byte, name string, content []byte) []byte {
	t.Helper()
	sum := sha256Hex(content)
	return rewriteZip(t, data, func(n string, c []byte) []byte {
		switch n {
		case name:
			return content
		case ManifestName:
			var m map[string]any
			if err := json.Unmarshal(c, &m); err != nil {
				t.Fatal(err)
			}
			for _, fe := range m["files"].([]any) {
				e := fe.(map[string]any)
				if e["path"] == name {
					e["sha256"], e["bytes"], e["records"] = sum, len(content), bytes.Count(content, []byte("\n"))
				}
			}
			out, _ := json.MarshalIndent(m, "", "  ")
			return append(out, '\n')
		}
		return c
	})
}

func TestVerifyChain_DetectsBrokenChains(t *testing.T) {
	f := buildFake(8, 8)
	env := newIncEnv(t, f)
	full0, _ := env.full("bl-0")
	env.now = env.now.Add(time.Hour)
	f.addMessages("grp:aaaa1111", 2)
	inc1, _ := env.since("bl-0", "bl-1")
	env.now = env.now.Add(time.Hour)
	f.task("p7", 1).Progress = "x"
	inc2, _ := env.since("bl-1", "bl-2")
	env.now = env.now.Add(time.Hour)
	f.addMessages("grp:aaaa1111", 1)
	inc3, _ := env.since("bl-2", "bl-3")

	if _, _, err := mergeZips(t, full0, inc1, inc2, inc3); err != nil {
		t.Fatalf("完整的链应能合并：%v", err)
	}
	cases := map[string][][]byte{
		"少了中间一环": {full0, inc1, inc3},
		"顺序不对":   {full0, inc2, inc1, inc3},
		"从中间开始（第一个不是完整包）": {inc1, inc2},
		"重复的包":  {full0, inc1, inc1},
		"全是完整包": {full0, full0},
	}
	for name, zips := range cases {
		if _, _, err := mergeZips(t, zips...); err == nil || !errors.Is(err, ErrMerge) {
			t.Errorf("%s：应拒绝合并，实际 %v", name, err)
		}
	}

	// 水位线被改（跳过）：before 与前一个包的 watermark 对不上
	jumped := editManifest(t, inc2, func(m map[string]any) {
		m["before"].(map[string]any)["sessions_max_rowid"] = 999999
	})
	if _, _, err := mergeZips(t, full0, inc1, jumped); err == nil || !strings.Contains(err.Error(), "水位") {
		t.Errorf("before 水位被改后应拒绝：%v", err)
	}
	// based_on 的 SHA 被改
	rebased := editManifest(t, inc2, func(m map[string]any) {
		m["based_on"].(map[string]any)["manifest_sha256"] = strings.Repeat("0", 64)
	})
	if _, _, err := mergeZips(t, full0, inc1, rebased); err == nil {
		t.Error("based_on 被改后应拒绝")
	}
	// 前一个包被换成别的包：后面的增量包 based_on 对不上
	other := editManifest(t, inc1, func(m map[string]any) { m["hub_version"] = "被换过" })
	if _, _, err := mergeZips(t, full0, other, inc2); err == nil {
		t.Error("前一个包被换过应拒绝")
	}
	// 不同项目的包混进来
	foreign := editManifest(t, inc1, func(m map[string]any) { m["project"].(map[string]any)["id"] = 999 })
	if _, _, err := mergeZips(t, full0, foreign); err == nil || !strings.Contains(err.Error(), "项目") {
		t.Errorf("别的项目的包应拒绝：%v", err)
	}
	// 时间倒退
	past := editManifest(t, inc1, func(m map[string]any) { m["exported_at"] = "2000-01-01T00:00:00Z" })
	if _, _, err := mergeZips(t, full0, past); err == nil || !strings.Contains(err.Error(), "早于") {
		t.Errorf("导出时刻倒退应拒绝：%v", err)
	}
}

func TestVerifyChain_RejectsEmptyAndMissingManifests(t *testing.T) {
	if probs := VerifyChain(nil); len(probs) == 0 {
		t.Error("没有包时应有问题")
	}
	if probs := VerifyChain([]ChainItem{{Name: "x"}}); len(probs) == 0 {
		t.Error("清单读不出来时应有问题")
	}
}

func TestVerify_IncrementalPackageDetectsTampering(t *testing.T) {
	f := buildFake(8, 8)
	env := newIncEnv(t, f)
	env.full("bl-0")
	f.addMessages("grp:aaaa1111", 2)
	f.task("p7", 1).Progress = "改动标记QQ"
	f.removeInbox(5002)
	inc, _ := env.since("bl-0", "bl-1")
	if probs := verifyZip(t, inc); len(probs) > 0 {
		t.Fatalf("原始增量包应通过：%v", probs)
	}
	// 改一个数据文件
	tampered := rewriteZip(t, inc, func(name string, c []byte) []byte {
		if name == "tasks.jsonl" {
			return bytes.Replace(c, []byte("改动标记QQ"), []byte("改动标记RR"), 1)
		}
		return c
	})
	if probs := verifyZip(t, tampered); !hasProblem(probs, "SHA-256 对不上") {
		t.Errorf("改文件应被发现：%v", probs)
	}
	// 删墓碑文件
	noTomb := rewriteZip(t, inc, func(name string, c []byte) []byte {
		if name == TombstonesName {
			return nil
		}
		return c
	})
	if probs := verifyZip(t, noTomb); !hasProblem(probs, "清单列出了，但压缩包里没有") {
		t.Errorf("少文件应被发现：%v", probs)
	}
	// 多一个清单没列出的文件
	extra := rewriteZip(t, inc, func(name string, c []byte) []byte { return c })
	extra = rewriteZipAdd(t, extra, "stray.jsonl", []byte("{}\n"))
	if probs := verifyZip(t, extra); !hasProblem(probs, "清单没列出") {
		t.Errorf("多文件应被发现：%v", probs)
	}
	// 清单里的 delta 与文件对不上
	lie := editManifest(t, inc, func(mm map[string]any) {
		mm["delta"].(map[string]any)["tasks"].(map[string]any)["changed"] = 5
	})
	if probs := verifyZip(t, lie); !hasProblem(probs, "delta.tasks") {
		t.Errorf("delta 谎报应被发现：%v", probs)
	}
	// 删除数与墓碑对不上
	lieDel := editManifest(t, inc, func(mm map[string]any) {
		mm["delta"].(map[string]any)["inbox"].(map[string]any)["deleted"] = 3
	})
	if probs := verifyZip(t, lieDel); !hasProblem(probs, "tombstones.jsonl") {
		t.Errorf("删除数谎报应被发现：%v", probs)
	}
	// 把增量包伪装成完整包（格式版本改回 1，mode 还在）
	asFull := editManifest(t, inc, func(mm map[string]any) { mm["format_version"] = 1 })
	if probs := verifyZip(t, asFull); !hasProblem(probs, "不应带 mode") {
		t.Errorf("把增量包伪装成完整包应被发现：%v", probs)
	}
	// 缺 based_on
	noBase := editManifest(t, inc, func(mm map[string]any) { delete(mm, "based_on") })
	if probs := verifyZip(t, noBase); !hasProblem(probs, "based_on") {
		t.Errorf("缺 based_on 应被发现：%v", probs)
	}
	// based_on 的 SHA 不是 64 位十六进制
	badSHA := editManifest(t, inc, func(mm map[string]any) { mm["based_on"].(map[string]any)["manifest_sha256"] = "xyz" })
	if probs := verifyZip(t, badSHA); !hasProblem(probs, "based_on") {
		t.Errorf("based_on 的 SHA 不合法应被发现：%v", probs)
	}
	// 路径越界
	evil := editManifest(t, inc, func(mm map[string]any) {
		mm["files"].([]any)[0].(map[string]any)["path"] = "../../etc/passwd"
	})
	if probs := verifyZip(t, evil); !hasProblem(probs, "路径不合法") {
		t.Errorf("越界路径应被发现：%v", probs)
	}
	// 群消息文件没登记 subject
	noSubject := editManifest(t, inc, func(mm map[string]any) {
		for _, fe := range mm["files"].([]any) {
			e := fe.(map[string]any)
			if strings.HasPrefix(e["path"].(string), "groups/") {
				delete(e, "subject")
			}
		}
	})
	if probs := verifyZip(t, noSubject); !hasProblem(probs, "subject") {
		t.Errorf("缺 subject 应被发现：%v", probs)
	}
	// 不认识的 op
	badOp := editManifest(t, inc, func(mm map[string]any) {
		mm["files"].([]any)[0].(map[string]any)["op"] = "weird"
	})
	if probs := verifyZip(t, badOp); !hasProblem(probs, "op") {
		t.Errorf("不认识的 op 应被发现：%v", probs)
	}
	// 版本比认识的新
	future := editManifest(t, inc, func(mm map[string]any) { mm["format_version"] = 9 })
	if probs := verifyZip(t, future); !hasProblem(probs, "format_version") {
		t.Errorf("未来版本应被拒绝：%v", probs)
	}
}

// rewriteZipAdd 在 zip 末尾加一个文件（不改清单）。
func rewriteZipAdd(t *testing.T, data []byte, name string, content []byte) []byte {
	t.Helper()
	u := unzip(t, data)
	var buf bytes.Buffer
	pk := newPacker(&buf)
	for _, n := range u.names {
		if err := pk.addRaw(n, KindData, u.files[n]); err != nil {
			t.Fatal(err)
		}
	}
	if err := pk.addRaw(name, KindData, content); err != nil {
		t.Fatal(err)
	}
	if err := pk.close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMerge_RejectsInconsistentData(t *testing.T) {
	f := buildFake(8, 8)
	env := newIncEnv(t, f)
	full0, _ := env.full("bl-0")
	f.removeInbox(5002)
	inc, _ := env.since("bl-0", "bl-1")

	// 墓碑指向不存在的记录
	forged := rewriteFile(t, inc, TombstonesName, []byte(`{"kind":"inbox","key":["424242"]}`+"\n"))
	if _, _, err := mergeZips(t, full0, forged); err == nil || !strings.Contains(err.Error(), "指向的记录不在") {
		t.Errorf("伪造的墓碑应被拒绝：%v", err)
	}
	// 不认识的墓碑类别
	odd := rewriteFile(t, inc, TombstonesName, []byte(`{"kind":"nope","key":["1"]}`+"\n"))
	if _, _, err := mergeZips(t, full0, odd); err == nil || !strings.Contains(err.Error(), "不认识的墓碑类别") {
		t.Errorf("不认识的墓碑类别应被拒绝：%v", err)
	}
	// 键的段数不对
	short := rewriteFile(t, inc, TombstonesName, []byte(`{"kind":"task","key":["p7"]}`+"\n"))
	if _, _, err := mergeZips(t, full0, short); err == nil || !strings.Contains(err.Error(), "段") {
		t.Errorf("键的段数不对应被拒绝：%v", err)
	}
	// 输出目录非空：拒绝，并且不动里面已有的文件
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	pk := openAll(t, writeTemp(t, "a.zip", full0), writeTemp(t, "b.zip", inc))
	if _, err := Merge(pk, dir); err == nil || !strings.Contains(err.Error(), "不是空目录") {
		t.Errorf("非空目录应被拒绝：%v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "keep.txt")); string(b) != "x" {
		t.Error("拒绝时不能动目录里已有的文件")
	}
	// 输出路径是个文件
	file := writeTemp(t, "occupied", []byte("x"))
	if _, err := Merge(pk, file); err == nil || !strings.Contains(err.Error(), "不是目录") {
		t.Errorf("输出路径是文件应被拒绝：%v", err)
	}
	// 合并失败时清理自己写进去的东西：往一个新目录里合并伪造的包，失败后目录不存在
	badPk := openAll(t, writeTemp(t, "a.zip", full0), writeTemp(t, "c.zip", forged))
	target := filepath.Join(t.TempDir(), "out")
	if _, err := Merge(badPk, target); err == nil {
		t.Fatal("伪造的包应合并失败")
	}
	if _, err := os.Stat(target); err == nil {
		t.Error("合并失败后不应留下半成品的输出目录")
	}
}

// 目录形式的包（合并结果、解压出来的包）与 zip 一样能校验与读取。
func TestOpenPackage_DirectoryFormMatchesZip(t *testing.T) {
	f := buildFake(6, 6)
	env := newIncEnv(t, f)
	full0, _ := env.full("bl-0")
	out, _, err := mergeZips(t, full0)
	if err != nil {
		t.Fatal(err)
	}
	pkg, probs, err := OpenPackage(out)
	if err != nil || len(probs) > 0 {
		t.Fatalf("合并（只有一个完整包）的结果应是有效的包：%v %v", probs, err)
	}
	defer pkg.Close()
	zpkg, zprobs, err := OpenPackage(writeTemp(t, "f.zip", full0))
	if err != nil || len(zprobs) > 0 {
		t.Fatal(zprobs, err)
	}
	defer zpkg.Close()
	if len(pkg.Names()) != len(zpkg.Names()) {
		t.Errorf("目录与 zip 的文件数不同：%d vs %d", len(pkg.Names()), len(zpkg.Names()))
	}
	// 目录里被改了一个字节：能发现
	var victim string
	for _, n := range pkg.Names() {
		if strings.HasSuffix(n, ".jsonl") {
			victim = n
			break
		}
	}
	p := filepath.Join(out, filepath.FromSlash(victim))
	b, _ := os.ReadFile(p)
	b[0] ^= 1
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	_, probs, err = OpenPackage(out)
	if err != nil || !hasProblem(probs, "SHA-256 对不上") {
		t.Errorf("目录里的文件被改应被发现：%v %v", probs, err)
	}
	// 不存在的路径
	if _, _, err := OpenPackage(filepath.Join(out, "nope")); err == nil {
		t.Error("不存在的路径应报错")
	}
	// 既不是 zip 也不是目录
	if _, probs, err := OpenPackage(writeTemp(t, "junk.zip", []byte("junk"))); err != nil || len(probs) == 0 {
		t.Errorf("坏 zip 应给出问题清单：%v %v", probs, err)
	}
}

// 工作流改名：群成员表里的名字变了，新做的完整导出会把所有历史消息的发送者名字换成新名字；
// 增量包不重发旧消息（只带改了的群记录与新消息），合并时必须按最终的群记录重新取名，结果仍与完整导出逐字节相同。
func TestIncremental_SenderRenameReachesOldMessagesAtMerge(t *testing.T) {
	f := buildFake(12, 5)
	env := newIncEnv(t, f)
	full0, _ := env.full("bl-0")

	env.now = env.now.Add(time.Hour)
	f.groups[0].Members[1].Name = "主会话（新名字）" // wf-main 在 grp:aaaa1111 里的名字
	f.addMessages("grp:aaaa1111", 2)
	inc1, mi1 := env.since("bl-0", "bl-1")

	d := *mi1.Delta
	if d[deltaGroups].Changed != 1 || d[deltaGroupMessages].Added != 2 || d[deltaGroupMessages].Changed != 0 {
		t.Fatalf("改名只应让群记录变成「改动」、消息只带新增的 2 条：%+v", d)
	}
	if bytes.Contains(unzip(t, inc1).files["groups/grp-aaaa1111.jsonl"], []byte("第 1 条")) {
		t.Fatal("旧消息不应出现在增量包里")
	}

	out, _, err := mergeZips(t, full0, inc1)
	if err != nil {
		t.Fatal(err)
	}
	assertSameAsFull(t, out, env.freshFull())

	// 防止空转：旧消息（seq 1）真的换成了新名字，.md 里也是。
	got := readDir(t, out)
	first := strings.SplitN(string(got["groups/grp-aaaa1111.jsonl"]), "\n", 2)[0]
	if !strings.Contains(first, `"name":"主会话（新名字）"`) {
		t.Fatalf("合并后旧消息应带新名字：%s", first)
	}
	if !strings.Contains(string(got["groups/grp-aaaa1111.md"]), "· 主会话（新名字）") || strings.Contains(string(got["groups/grp-aaaa1111.md"]), "· 主会话\n") {
		t.Fatal("合并后的 .md 也应只有新名字")
	}
	// 已离开的成员、用户、系统的名字不受影响（用户固定「用户」，系统固定「系统」）。
	if !strings.Contains(string(got["groups/grp-aaaa1111.jsonl"]), `"name":"用户"`) || !strings.Contains(string(got["groups/grp-aaaa1111.jsonl"]), `"name":"系统"`) {
		t.Fatal("用户与系统消息的名字应保持不变")
	}
}

// ---------------------------------------------------------------- 变异对照补上的断言（#272 阶段 2）
//
// 下面这些断言是破坏一处关键判断之后「没有任何测试失败」才补的：每一条都对应一个能被它单独抓住的变异。

// chainOf 把若干 zip 变成链上的条目（每个包自身必须没有问题）。
func chainOf(t *testing.T, zips ...[]byte) []ChainItem {
	t.Helper()
	items := make([]ChainItem, 0, len(zips))
	for i, z := range zips {
		m, probs := Verify(bytes.NewReader(z), int64(len(z)))
		if len(probs) > 0 {
			t.Fatalf("第 %d 个包自身有问题：%v", i, probs)
		}
		items = append(items, ChainItem{Name: fmt.Sprintf("p%d", i), Manifest: m, ManifestSHA256: sha256Hex(unzip(t, z).files[ManifestName])})
	}
	return items
}

// 群里的消息水位倒退（基线之后最后几条消息不见了）：这个群的消息文件整份重发，合并结果仍与完整导出逐字节相同。
// 「只比较水位」的数据源隔离出水位这一条判断；能数条数的数据源还会再用条数确认。
func TestIncremental_WatermarkRegressionResendsTheGroupFile(t *testing.T) {
	for name, wrap := range map[string]func(*fakeSource) Source{
		"只比较水位": func(f *fakeSource) Source { return noCounter{f} },
		"能数条数":  func(f *fakeSource) Source { return f },
	} {
		t.Run(name, func(t *testing.T) {
			f := buildFake(6, 3)
			env := newIncEnv(t, wrap(f))
			full0, _ := env.full("bl-0")
			env.now = env.now.Add(time.Minute)

			const group = "grp:aaaa1111"
			ms := f.msgs[group]
			if len(ms) < 4 {
				t.Fatalf("测试前提：群里至少 4 条消息，实际 %d", len(ms))
			}
			f.msgs[group] = ms[:len(ms)-2] // 基线之后，最后两条消息没有了
			inc1, m1 := env.since("bl-0", "bl-1")

			var replaced bool
			for _, fe := range m1.Files {
				if fe.Subject == group && strings.HasSuffix(fe.Path, ".jsonl") && fe.Op == OpReplace {
					replaced = true
				}
			}
			if !replaced {
				t.Fatalf("水位倒退的群应整份重发（op=replace）：%+v", m1.Files)
			}
			out, _, err := mergeZips(t, full0, inc1)
			if err != nil {
				t.Fatal(err)
			}
			assertSameAsFull(t, out, env.freshFull())
		})
	}
}

// 链上每一环都有自己的判断，报出来的原因要指到那一环：只检查「有没有报错」会让别的错误冒名顶替。
func TestVerifyChain_ReportsTheSpecificBrokenLink(t *testing.T) {
	f := buildFake(8, 8)
	env := newIncEnv(t, f)
	full0, _ := env.full("bl-0")
	env.now = env.now.Add(time.Hour)
	f.addMessages("grp:aaaa1111", 2)
	inc1, _ := env.since("bl-0", "bl-1")
	env.now = env.now.Add(time.Hour)
	f.task("p7", 1).Progress = "x"
	inc2, _ := env.since("bl-1", "bl-2")

	if probs := VerifyChain(chainOf(t, full0, inc1, inc2)); len(probs) != 0 {
		t.Fatalf("完整的链不该有问题：%v", probs)
	}
	edit2 := func(fn func(mm map[string]any)) []byte { return editManifest(t, inc2, fn) }
	cases := []struct {
		name  string
		items []ChainItem
		want  string
	}{
		{"第一个不是完整包", chainOf(t, inc1, inc2), "第一个包必须是完整包"},
		{"第一个之后又出现完整包", chainOf(t, full0, full0), "都必须是增量包"},
		{"基于的包不是前一个", chainOf(t, full0, inc2), "不是它前面的"},
		{"based_on 的 SHA 被改", chainOf(t, full0, inc1, edit2(func(mm map[string]any) {
			mm["based_on"].(map[string]any)["manifest_sha256"] = strings.Repeat("0", 64)
		})), "不是它前面的"},
		{"基线编号对不上前一个包登记的", chainOf(t, full0, inc1, edit2(func(mm map[string]any) {
			mm["based_on"].(map[string]any)["baseline_id"] = "bl-zzz"
		})), "登记的基线不是它"},
		{"baseline.parent 与 based_on 不一致", chainOf(t, full0, inc1, edit2(func(mm map[string]any) {
			mm["baseline"].(map[string]any)["parent"] = "bl-other"
		})), "baseline.parent"},
		{"before 水位对不上", chainOf(t, full0, inc1, edit2(func(mm map[string]any) {
			mm["before"].(map[string]any)["sessions_max_rowid"] = 999999
		})), "before 水位"},
		{"项目不是同一个", chainOf(t, full0, inc1, edit2(func(mm map[string]any) {
			mm["project"].(map[string]any)["slug"] = "other-project"
		})), "不是同一个"},
		{"导出范围变了", chainOf(t, full0, inc1, edit2(func(mm map[string]any) {
			mm["scope"].(map[string]any)["include"] = []any{"workflows", "tasks"}
		})), "scope"},
		{"导出时刻倒退", chainOf(t, full0, inc1, edit2(func(mm map[string]any) {
			mm["exported_at"] = "2000-01-01T00:00:00Z"
		})), "早于"},
		{"导出时刻不是有效的时间", chainOf(t, full0, inc1, edit2(func(mm map[string]any) {
			mm["exported_at"] = "昨天"
		})), "exported_at"},
	}
	for _, c := range cases {
		probs := VerifyChain(c.items)
		if !hasProblem(probs, c.want) {
			t.Errorf("%s：应报出含 %q 的问题，实际 %v", c.name, c.want, probs)
		}
	}
}

// 增量包的范围必须是整个项目；给人读的 .md 渲染只在合并时才生成，不该出现在增量包里（清单列出了也不行）。
func TestVerify_IncrementalPackageMustCoverTheWholeProjectAndCarryNoMarkdown(t *testing.T) {
	f := buildFake(8, 8)
	env := newIncEnv(t, f)
	env.full("bl-0")
	f.addMessages("grp:aaaa1111", 2)
	inc, _ := env.since("bl-0", "bl-1")

	for name, edit := range map[string]func(map[string]any){
		"带了 after_seq": func(mm map[string]any) { mm["scope"].(map[string]any)["after_seq"] = 5 },
		"带了群过滤":        func(mm map[string]any) { mm["scope"].(map[string]any)["groups"] = []any{"grp:aaaa1111"} },
	} {
		if probs := verifyZip(t, editManifest(t, inc, edit)); !hasProblem(probs, "范围必须是整个项目") {
			t.Errorf("%s：增量包的范围不是整个项目应被发现：%v", name, probs)
		}
	}

	md := []byte("# 群聊\n")
	withMD := rewriteZipAdd(t, inc, "groups/grp-aaaa1111.md", md)
	withMD = editManifest(t, withMD, func(mm map[string]any) {
		mm["files"] = append(mm["files"].([]any), map[string]any{
			"path": "groups/grp-aaaa1111.md", "sha256": sha256Hex(md), "bytes": len(md), "kind": KindMarkdown, "subject": "grp:aaaa1111",
		})
	})
	if probs := verifyZip(t, withMD); !hasProblem(probs, "不应有给人读的 .md") {
		t.Errorf("增量包里夹带 .md 应被发现：%v", probs)
	}
}

// 墓碑指向的记录不在已合并的状态里，说明包链对不上：每一类记录都要报，而不是悄悄略过。
func TestMerge_RejectsForgedTombstonesOfEveryKind(t *testing.T) {
	f := buildFake(8, 8)
	env := newIncEnv(t, f)
	full0, _ := env.full("bl-0")
	f.removeInbox(5002)
	inc, _ := env.since("bl-0", "bl-1")

	for _, c := range []struct {
		kind string
		key  []string
	}{
		{TombWorkflow, []string{"wf-none"}},
		{TombGroup, []string{"grp:none"}},
		{TombTask, []string{"p7", "424242"}},
		{TombTaskModule, []string{"p7", "no-such-module"}},
		{TombConfirm, []string{"wf-main", "424242"}},
		{TombInbox, []string{"424242"}},
		{TombSession, []string{"wf-none", "no-such-session"}},
		{TombDoc, []string{"no/such/doc.md"}},
	} {
		line, err := json.Marshal(Tombstone{Kind: c.kind, Key: c.key})
		if err != nil {
			t.Fatal(err)
		}
		forged := rewriteFile(t, inc, TombstonesName, append(line, '\n'))
		if _, _, err := mergeZips(t, full0, forged); err == nil || !strings.Contains(err.Error(), "指向的记录不在") {
			t.Errorf("%s 的墓碑指向不存在的记录应被拒绝：%v", c.kind, err)
		}
	}
}

// 增量包里的新消息必须从已有消息之后接着排：包重复了、顺序不对都会让 seq 对不上。
func TestMerge_RejectsMessagesThatDoNotContinueTheGroup(t *testing.T) {
	f := buildFake(8, 8)
	env := newIncEnv(t, f)
	full0, _ := env.full("bl-0")
	env.now = env.now.Add(time.Minute)
	f.addMessages("grp:aaaa1111", 2)
	inc, _ := env.since("bl-0", "bl-1")

	const file = "groups/grp-aaaa1111.jsonl"
	fullLines := bytes.SplitAfter(unzip(t, full0).files[file], []byte("\n"))
	if len(fullLines) < 3 {
		t.Fatalf("测试前提：完整包里至少 2 条消息：%d", len(fullLines))
	}
	// 把增量里的 2 条新消息换成完整包里最早的 2 条：包自身仍然自洽（条数没变），但接不上已有的消息。
	forged := rewriteFile(t, inc, file, append(append([]byte(nil), fullLines[0]...), fullLines[1]...))
	if _, _, err := mergeZips(t, full0, forged); err == nil || !strings.Contains(err.Error(), "包重复了或顺序不对") {
		t.Errorf("接不上已有消息的新消息应被拒绝：%v", err)
	}
}

// 合并写到一半才发现数据不自洽：输出目录是新建的就整个删掉，是已有的空目录就清空——不留半成品。
func TestMerge_FailureAfterWritingStartedCleansUpTheOutput(t *testing.T) {
	f := buildFake(8, 8)
	env := newIncEnv(t, f)
	full0, _ := env.full("bl-0")
	// 工作流记录里的会话文件名与「按合并后的集合重新取名」对不上：包自身仍然自洽（条数、SHA-256 都是新内容的），
	// 要等 README 与 workflows.jsonl 已经落盘之后才会发现。
	wf := unzip(t, full0).files["workflows.jsonl"]
	bad := bytes.Replace(wf, []byte(`"sessions_file":"sessions/`), []byte(`"sessions_file":"sessions/zz-`), 1)
	if bytes.Equal(bad, wf) {
		t.Fatal("测试前提：workflows.jsonl 里应有 sessions_file")
	}
	forged := rewriteFile(t, full0, "workflows.jsonl", bad)

	out, _, err := mergeZips(t, forged)
	if err == nil || !strings.Contains(err.Error(), "不自洽") {
		t.Fatalf("会话文件名对不上应合并失败：%v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("新建的输出目录在合并失败后应被整个删掉")
	}

	empty := t.TempDir()
	if _, err := Merge(openAll(t, writeTemp(t, "forged.zip", forged)), empty); err == nil {
		t.Fatal("会话文件名对不上应合并失败")
	}
	if ents, _ := os.ReadDir(empty); len(ents) != 0 {
		t.Errorf("已有的空目录在合并失败后应恢复成空的：%d 个残留", len(ents))
	}
}
