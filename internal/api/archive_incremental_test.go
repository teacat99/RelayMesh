package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// #272 阶段 2：令牌导出的整项目增量打包。
// 覆盖：基线登记 / 转正（取完整个包才能当起点）、since 的各种错误码（不存在 / 别的令牌 / 别的项目 / 过期 / 还没取完）、
// 保留规则（每个项目每把令牌最近 5 条）、授权收回清基线、下载时基线没了得到 410、写出失败丢弃基线、
// 审计与 status 的字段，以及——最重要的——全量 + 若干增量离线合并后与同一时刻新做的完整导出逐字节相同。

// incrementalEnv 是一把备份令牌 + 一只可拨动的时钟。
type incrementalEnv struct {
	*archiveEnv
	token string
	cid   uint
	clk   *fakeClock
}

func newIncrementalEnv(t *testing.T) *incrementalEnv {
	t.Helper()
	e := newArchiveEnv(t)
	token, id := e.newBackupToken(t, "nightly-backup", e.pid)
	cid, err := strconv.ParseUint(id, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{t: time.Now()}
	e.srv.handler.archives.now = clk.now
	return &incrementalEnv{archiveEnv: e, token: token, cid: uint(cid), clk: clk}
}

// pull 登记并取走一个包，返回 export 的返回与包的字节；取完把时钟拨快 step，避开「每小时 6 次」的上限。
func (e *incrementalEnv) pull(t *testing.T, step time.Duration, args map[string]any) (map[string]any, []byte) {
	t.Helper()
	exp := e.mustTool(t, e.token, args)
	w := e.fetch(t, exp["download_url"].(string), e.token)
	if w.Code != http.StatusOK {
		t.Fatalf("下载 %v: %d %s", args, w.Code, w.Body.String())
	}
	e.clk.advance(step)
	return exp, append([]byte(nil), w.Body.Bytes()...)
}

func (e *incrementalEnv) full(t *testing.T) (map[string]any, []byte) {
	t.Helper()
	return e.pull(t, time.Minute, map[string]any{"action": "export"})
}

func (e *incrementalEnv) since(t *testing.T, base string) (map[string]any, []byte) {
	t.Helper()
	return e.pull(t, time.Minute, map[string]any{"action": "export", "since": base})
}

// baselines 是 status 列出的可用基线编号（新的在前）。
func (e *incrementalEnv) baselines(t *testing.T) []string {
	t.Helper()
	st := e.mustTool(t, e.token, map[string]any{"action": "status"})
	list, _ := st["baselines"].([]any)
	var out []string
	for _, it := range list {
		out = append(out, it.(map[string]any)["baseline_id"].(string))
	}
	return out
}

func baselineIDOf(t *testing.T, exp map[string]any) string {
	t.Helper()
	id, _ := exp["baseline_id"].(string)
	if !strings.HasPrefix(id, "bl-") {
		t.Fatalf("export 应登记基线并返回 baseline_id: %v", exp)
	}
	return id
}

func (e *incrementalEnv) rowCount(t *testing.T, where string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := e.srv.store.DB().Model(&model.ArchiveBaseline{}).Where(where, args...).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// ---------- 数据变动 ----------

func (e *incrementalEnv) addMessages(t *testing.T, from, to int64) {
	t.Helper()
	db := e.srv.store.DB()
	for seq := from; seq <= to; seq++ {
		err := db.Create(&model.ChatMessage{ConversationID: "grp:arch0001", Seq: seq, SenderKind: model.ChatSenderWorkflow, SenderRef: "wf-a", Kind: model.ChatKindText,
			Body: "增量消息 " + strconv.Itoa(int(seq)), CreatedAt: time.Now().Add(time.Duration(seq) * time.Second)}).Error
		if err != nil {
			t.Fatal(err)
		}
	}
}

func (e *incrementalEnv) addTask(t *testing.T, seq int, title string) {
	t.Helper()
	now := time.Now()
	err := e.srv.store.DB().Create(&model.WorkItem{WorkflowID: "wf-a", BoardKey: store.ProjectBoardKey(uint(e.pid)), Seq: seq, Title: title, Kind: "feature", State: "todo",
		Labels: model.StringArray{}, Refs: model.StringArray{}, CreatedBy: "human", CreatedAt: now, UpdatedAt: now}).Error
	if err != nil {
		t.Fatal(err)
	}
}

func (e *incrementalEnv) renameTask(t *testing.T, seq int, title string) {
	t.Helper()
	err := e.srv.store.DB().Model(&model.WorkItem{}).Where("workflow_id = ? AND seq = ?", "wf-a", seq).
		Updates(map[string]any{"title": title, "state": "review", "updated_at": time.Now()}).Error
	if err != nil {
		t.Fatal(err)
	}
}

func (e *incrementalEnv) deleteConfirm(t *testing.T, seq int) {
	t.Helper()
	if err := e.srv.store.DB().Where("workflow_id = ? AND seq = ?", "wf-a", seq).Delete(&model.ConfirmItem{}).Error; err != nil {
		t.Fatal(err)
	}
}

func (e *incrementalEnv) addDoc(t *testing.T, path, body string) {
	t.Helper()
	res := wiredCall(e.srv, "POST", "/api/v1/workflows/wf-a/docs", map[string]any{"path": path, "body": body}, e.auth()...)
	if res.Code != http.StatusCreated {
		t.Fatalf("建文档 %s: %d %s", path, res.Code, res.Raw)
	}
}

func (e *incrementalEnv) editDocBody(t *testing.T, path, body string) {
	t.Helper()
	err := e.srv.store.DB().Model(&model.ProjectDoc{}).Where("workflow_id = ? AND path = ?", "wf-a", path).Update("body", body).Error
	if err != nil {
		t.Fatal(err)
	}
}

func (e *incrementalEnv) addSession(t *testing.T, id string) {
	t.Helper()
	_, err := e.srv.store.CreateFeedbackSession(context.Background(), store.CreateSessionInput{SessionID: id, WorkflowID: "wf-a", EnvHostName: "h", ProjectDirectory: "/code/arch", Title: "会话 " + id, Summary: "汇报 " + id})
	if err != nil {
		t.Fatal(err)
	}
}

func (e *incrementalEnv) addInbox(t *testing.T, text string) {
	t.Helper()
	if _, err := e.srv.store.QueueWorkflowFeedback(context.Background(), store.QueueFeedbackInput{WorkflowID: "wf-a", ResponseText: text}); err != nil {
		t.Fatal(err)
	}
}

// ---------- 包的读写 ----------

func writePkg(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// mergeZips 把若干 zip（按顺序）合并到一个新目录，返回目录里的所有文件。
func mergeZips(t *testing.T, zips ...[]byte) map[string][]byte {
	t.Helper()
	dir := t.TempDir()
	var pkgs []*archive.Package
	for i, z := range zips {
		p := writePkg(t, dir, fmt.Sprintf("p%d.zip", i), z)
		pkg, probs, err := archive.OpenPackage(p)
		if err != nil || len(probs) > 0 {
			t.Fatalf("打开 %s: %v %v", p, err, probs)
		}
		t.Cleanup(func() { _ = pkg.Close() })
		pkgs = append(pkgs, pkg)
	}
	out := filepath.Join(dir, "merged")
	if _, err := archive.Merge(pkgs, out); err != nil {
		t.Fatalf("合并: %v", err)
	}
	files := map[string][]byte{}
	var walk func(rel string)
	walk = func(rel string) {
		des, err := os.ReadDir(filepath.Join(out, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		for _, de := range des {
			name := de.Name()
			if rel != "" {
				name = rel + "/" + name
			}
			if de.IsDir() {
				walk(name)
				continue
			}
			b, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(name)))
			if err != nil {
				t.Fatal(err)
			}
			files[name] = b
		}
	}
	walk("")
	return files
}

// docs/INDEX.md 里写着「生成时间：2026-11-10 18:01」（精确到分钟，取的是墙钟，不是上面那只可拨动的时钟）。合并结果里的那一份来自增量，
// 完整导出是之后新做的：两次生成恰好跨过整分钟时会差一分钟（2026-11-10 18:02:00 的全量回归里出现过一次），与合并是否正确无关，所以比较前把这个时间抹平。
var indexGeneratedAt = regexp.MustCompile(`生成时间：\d{4}-\d{2}-\d{2} \d{2}:\d{2}`)

func normalizeIndexStamp(b []byte) []byte {
	return indexGeneratedAt.ReplaceAll(b, []byte("生成时间：<时间>"))
}

// assertMergeEqualsFull：合并出的目录与新做的完整导出，除 manifest.json 之外逐字节相同（清单带导出时刻，不可能相同；索引里的生成时间见上）。
func assertMergeEqualsFull(t *testing.T, merged map[string][]byte, full []byte) {
	t.Helper()
	want := readZipEntries(t, full)
	var got, wantNames []string
	for n := range merged {
		if n != archive.ManifestName {
			got = append(got, n)
		}
	}
	for n := range want {
		if n != archive.ManifestName {
			wantNames = append(wantNames, n)
		}
	}
	sort.Strings(got)
	sort.Strings(wantNames)
	if strings.Join(got, "\n") != strings.Join(wantNames, "\n") {
		t.Fatalf("文件集合不同：\n合并 %v\n完整 %v", got, wantNames)
	}
	for _, n := range got {
		if !bytes.Equal(normalizeIndexStamp(merged[n]), normalizeIndexStamp(want[n])) {
			t.Errorf("%s 与新做的完整导出不是逐字节相同\n合并：%.300q\n完整：%.300q", n, merged[n], want[n])
		}
	}
	if len(merged[archive.ManifestName]) == 0 {
		t.Error("合并结果应有 manifest.json")
	}
}

// ---------- 整条链路 ----------

func TestArchiveIncremental_FullThenIncrementsMergeToTheFreshFullExport(t *testing.T) {
	e := newIncrementalEnv(t)

	// 全量：登记基线；包取完整之前它不能当起点，取完之后才出现在 status 的基线列表里。
	exp0, full0 := e.full(t)
	bl0 := baselineIDOf(t, exp0)
	if exp0["mode"] != "full" || exp0["based_on"] != nil || exp0["since"] != nil {
		t.Fatalf("全量导出的返回不对: %v", exp0)
	}
	m0, probs := archive.Verify(bytes.NewReader(full0), int64(len(full0)))
	if len(probs) != 0 || m0.Baseline == nil || m0.Baseline.ID != bl0 || m0.Baseline.Kind != archive.BaselineFull {
		t.Fatalf("全量包的清单应写着登记的基线 %s: %+v %v", bl0, m0.Baseline, probs)
	}
	if got := e.baselines(t); len(got) != 1 || got[0] != bl0 {
		t.Fatalf("取完之后 status 应列出这条基线: %v", got)
	}
	st0 := e.mustTool(t, e.token, map[string]any{"action": "status", "export_id": exp0["export_id"].(string)})
	if st0["baseline_state"] != "ready" || st0["baseline_id"] != bl0 || !strings.Contains(st0["hint"].(string), "since="+bl0) {
		t.Fatalf("status 应说明基线已可用: %v", st0)
	}

	// 第一轮变动：新消息、新任务、改任务、删确认项、新文档、改文档、新会话、新追加。
	e.addMessages(t, 6, 7)
	e.addTask(t, 2, "增量任务")
	e.renameTask(t, 1, "归档任务（改名）")
	e.deleteConfirm(t, 1)
	e.addDoc(t, "design/y.md", "# Y\n增量文档正文标记")
	e.editDocBody(t, "design/x.md", "# X\n归档正文标记（改）")
	e.addSession(t, "s-wf-a-2")
	e.addInbox(t, "第二条追加")

	exp1, inc1 := e.since(t, bl0)
	bl1 := baselineIDOf(t, exp1)
	if bl1 == bl0 || exp1["mode"] != "incremental" || exp1["since"] != bl0 {
		t.Fatalf("增量导出的返回不对: %v", exp1)
	}
	basedOn, _ := exp1["based_on"].(map[string]any)
	if basedOn["baseline_id"] != bl0 || basedOn["manifest_sha256"] != sha256hex(readZipEntries(t, full0)[archive.ManifestName]) || basedOn["kind"] != "full" {
		t.Fatalf("based_on 应指向全量包的清单哈希: %v", basedOn)
	}
	if !strings.HasSuffix(exp1["file_name"].(string), "-incremental.zip") {
		t.Fatalf("增量包的文件名应带 -incremental: %v", exp1["file_name"])
	}
	notes, _ := exp1["notes"].([]any)
	if !strings.Contains(fmt.Sprint(notes), "archive merge") {
		t.Fatalf("增量导出应提示离线合并的命令: %v", notes)
	}
	m1, probs := archive.Verify(bytes.NewReader(inc1), int64(len(inc1)))
	if len(probs) != 0 || m1.Mode != "incremental" || m1.Delta == nil {
		t.Fatalf("增量包应通过单包核对: %v %+v", probs, m1)
	}
	d := *m1.Delta
	if d["group_messages"].Added != 2 || d["tasks"].Added != 1 || d["confirms"].Deleted != 1 || d["inbox"].Added != 1 || d["docs"].Added < 1 || d["sessions"].Added+d["sessions"].Changed < 1 {
		t.Fatalf("增量包的变化条数不对: %+v", d)
	}
	entries1 := readZipEntries(t, inc1)
	if _, ok := entries1[archive.TombstonesName]; !ok {
		t.Fatalf("有删除时应带 %s: %v", archive.TombstonesName, keysOf(entries1))
	}
	// 令牌不会写进包里；没变的群消息不重发（旧消息的正文不在增量包里）。
	for name, b := range entries1 {
		if bytes.Contains(b, []byte(e.token)) {
			t.Fatalf("%s 里不应出现令牌", name)
		}
		if bytes.Contains(b, []byte("群消息 1")) {
			t.Fatalf("%s 里不应重发没变的旧消息", name)
		}
	}
	st1 := e.mustTool(t, e.token, map[string]any{"action": "status", "export_id": exp1["export_id"].(string)})
	delta, _ := st1["delta"].(map[string]any)
	if st1["state"] != "done" || st1["mode"] != "incremental" || st1["baseline_state"] != "ready" || delta == nil || delta["group_messages"] == nil {
		t.Fatalf("status 应带模式、基线状态与 delta: %v", st1)
	}
	if got := e.baselines(t); len(got) != 2 || got[0] != bl1 || got[1] != bl0 {
		t.Fatalf("基线列表应新的在前: %v", got)
	}
	// 基线记着它的上一环与种类：增量的基线指向它基于的基线，完整的没有上一环。
	kinds, parents := map[string]string{}, map[string]string{}
	for _, it := range e.mustTool(t, e.token, map[string]any{"action": "status"})["baselines"].([]any) {
		m := it.(map[string]any)
		id := m["baseline_id"].(string)
		kinds[id], _ = m["kind"].(string)
		parents[id], _ = m["parent"].(string)
	}
	if parents[bl1] != bl0 || parents[bl0] != "" || kinds[bl1] != "incremental" || kinds[bl0] != "full" {
		t.Fatalf("基线应记着上一环与种类: kinds=%v parents=%v", kinds, parents)
	}

	// 审计：模式、起点、新基线、变化条数；不含正文。
	events := e.auditAction(t, e.pid, "project.export")
	if len(events) != 2 {
		t.Fatalf("应有 2 条导出审计: %d", len(events))
	}
	var incDetail map[string]any
	for _, ev := range events {
		if dd := detailOf(t, ev); dd["mode"] == "incremental" {
			incDetail = dd
		}
	}
	if incDetail == nil || incDetail["since"] != bl0 || incDetail["baseline_id"] != bl1 || incDetail["baseline_state"] != "ready" || incDetail["delta"] == nil || incDetail["complete"] != true {
		t.Fatalf("增量导出的审计详情不对: %v", incDetail)
	}
	for _, ev := range events {
		raw := fmt.Sprint(ev)
		for _, leak := range []string{"增量消息", "增量任务", "增量文档正文标记"} {
			if strings.Contains(raw, leak) {
				t.Fatalf("审计里不能有正文 %q: %s", leak, raw)
			}
		}
	}

	// 第二轮变动：更多消息、再改任务、改文档、新任务；以第一个增量的基线为起点。
	e.addMessages(t, 8, 10)
	e.renameTask(t, 2, "增量任务（改名）")
	e.editDocBody(t, "design/y.md", "# Y\n增量文档正文标记（二）")
	e.addTask(t, 3, "第三个任务")
	exp2, inc2 := e.since(t, bl1)
	_ = baselineIDOf(t, exp2)
	if exp2["since"] != bl1 {
		t.Fatalf("第二个增量应基于第一个增量的基线: %v", exp2)
	}

	// 同一时刻新做的完整导出（不再有任何变动）与「全量 + 两个增量」合并的结果逐字节相同。
	_, freshFull := e.full(t)
	assertMergeEqualsFull(t, mergeZips(t, full0, inc1, inc2), freshFull)
	// 链上任何一环都能合并到那一刻的状态：全量 + 第一个增量，与第一个增量那一刻的完整状态一致（至少文件集合与 README 一致）。
	if merged := mergeZips(t, full0, inc1); merged["README.md"] == nil || merged[archive.ManifestName] == nil {
		t.Fatalf("前缀链也应能合并: %v", keysOf(merged))
	}
}

// 增量之间没有任何变动：照样是合法的增量包（空的），合并结果不变。
func TestArchiveIncremental_NoChangeIncrementIsEmptyButValid(t *testing.T) {
	e := newIncrementalEnv(t)
	exp0, full0 := e.full(t)
	_, inc1 := e.since(t, baselineIDOf(t, exp0))
	m1, probs := archive.Verify(bytes.NewReader(inc1), int64(len(inc1)))
	if len(probs) != 0 || m1.Delta == nil {
		t.Fatalf("空增量也应通过核对: %v", probs)
	}
	for kind, c := range *m1.Delta {
		if c.Added != 0 || c.Deleted != 0 {
			t.Fatalf("没有变动时 %s 不应有新增 / 删除: %+v", kind, c)
		}
	}
	if _, ok := readZipEntries(t, inc1)[archive.TombstonesName]; ok {
		t.Fatal("没有删除时不应带 tombstones.jsonl")
	}
	_, fresh := e.full(t)
	assertMergeEqualsFull(t, mergeZips(t, full0, inc1), fresh)
}

// ---------- since 的错误 ----------

func TestArchiveIncremental_SinceErrors(t *testing.T) {
	e := newIncrementalEnv(t)

	// 不存在：明确报错，不悄悄退回全量；也不占票据名额。
	code, text := e.toolCode(t, e.token, map[string]any{"action": "export", "since": "bl-doesnotexist"})
	if code != "baseline_missing" || !strings.Contains(text, "全量") {
		t.Fatalf("不存在的基线应 baseline_missing 并提示先做全量: %s %s", code, text)
	}
	if n := len(e.srv.handler.archives.list(e.cid)); n != 0 {
		t.Fatalf("被拒绝的增量登记不应留下导出记录: %d", n)
	}

	// 还没取完整个包的基线不能当起点（登记了、没下载）。
	pending := e.mustTool(t, e.token, map[string]any{"action": "export"})
	pendingID := baselineIDOf(t, pending)
	if code, _ := e.toolCode(t, e.token, map[string]any{"action": "export", "since": pendingID}); code != "baseline_missing" {
		t.Fatalf("没取完的包的基线不能当起点: %s", code)
	}
	if got := e.baselines(t); len(got) != 0 {
		t.Fatalf("没取完的基线不应列在 status 里: %v", got)
	}
	// 取完之后就可以了。
	if w := e.fetch(t, pending["download_url"].(string), e.token); w.Code != http.StatusOK {
		t.Fatalf("下载: %d %s", w.Code, w.Body.String())
	}
	e.clk.advance(time.Minute)
	if _, text, isErr := e.tool(t, e.token, map[string]any{"action": "export", "since": pendingID}); isErr {
		t.Fatalf("取完之后应能做增量: %s", text)
	}

	// since 与 include / group / after_seq 同用、plan 带 since：在工具层就被拒绝。
	for name, args := range map[string]map[string]any{
		"since+include":   {"action": "export", "since": pendingID, "include": []string{"tasks"}},
		"since+group":     {"action": "export", "since": pendingID, "group": []string{"grp:arch0001"}},
		"since+after_seq": {"action": "export", "since": pendingID, "group": []string{"grp:arch0001"}, "after_seq": 3},
	} {
		if code, text := e.toolCode(t, e.token, args); code != "since_conflict" {
			t.Errorf("%s 应 since_conflict: %s %s", name, code, text)
		}
	}
	if code, _ := e.toolCode(t, e.token, map[string]any{"action": "plan", "since": pendingID}); code != "bad_request" {
		t.Fatalf("plan 不能带 since: %s", code)
	}
}

func TestArchiveIncremental_BaselinesBelongToTheTokenAndTheProject(t *testing.T) {
	e := newIncrementalEnv(t)
	second := e.newProject(t, "第二项目", "second")
	both, _ := e.newBackupToken(t, "two-projects", e.pid, second)

	exp, _ := e.pull(t, time.Minute, map[string]any{"action": "export"})
	bl := baselineIDOf(t, exp)

	// 同一个项目、另一把令牌：与不存在无法区分。
	other, _ := e.newBackupToken(t, "other-token", e.pid)
	if code, text := e.toolCode(t, other, map[string]any{"action": "export", "since": bl}); code != "baseline_missing" || strings.Contains(text, "过期") {
		t.Fatalf("别的令牌的基线应显示为不存在: %s %s", code, text)
	}

	// 同一把令牌、另一个项目：同样是不存在。
	bexp := e.mustTool(t, both, map[string]any{"action": "export", "project_id": e.pid})
	if w := e.fetch(t, bexp["download_url"].(string), both); w.Code != http.StatusOK {
		t.Fatalf("下载: %d %s", w.Code, w.Body.String())
	}
	e.clk.advance(time.Minute)
	blA := baselineIDOf(t, bexp)
	if code, _ := e.toolCode(t, both, map[string]any{"action": "export", "project_id": second, "since": blA}); code != "baseline_missing" {
		t.Fatalf("别的项目的基线应显示为不存在: %s", code)
	}
	if _, text, isErr := e.tool(t, both, map[string]any{"action": "export", "project_id": e.pid, "since": blA}); isErr {
		t.Fatalf("基线所在的项目应能做增量: %s", text)
	}
}

func TestArchiveIncremental_BaselineExpiresAfterThirtyDays(t *testing.T) {
	e := newIncrementalEnv(t)
	exp, _ := e.full(t)
	bl := baselineIDOf(t, exp)

	e.clk.advance(29 * 24 * time.Hour)
	if _, text, isErr := e.tool(t, e.token, map[string]any{"action": "export", "since": bl}); isErr {
		t.Fatalf("29 天时基线应还能用: %s", text)
	}
	e.clk.advance(2 * 24 * time.Hour)

	// 过了 30 天：令牌自己看到「已过期」，别人看到「不存在」；status 不再列出它。
	code, text := e.toolCode(t, e.token, map[string]any{"action": "export", "since": bl})
	if code != "baseline_expired" || !strings.Contains(text, "30 天") {
		t.Fatalf("过期应 baseline_expired 并说明保留期: %s %s", code, text)
	}
	other, _ := e.newBackupToken(t, "other-token", e.pid)
	if code, _ := e.toolCode(t, other, map[string]any{"action": "export", "since": bl}); code != "baseline_missing" {
		t.Fatalf("别的令牌不应知道它存在过: %s", code)
	}
	if got := e.baselines(t); len(got) != 0 {
		t.Fatalf("过期的基线不应列在 status 里: %v", got)
	}
}

func TestArchiveIncremental_KeepsTheLatestFiveBaselines(t *testing.T) {
	e := newIncrementalEnv(t)
	var ids []string
	for i := 0; i < 7; i++ {
		exp, _ := e.pull(t, 15*time.Minute, map[string]any{"action": "export"})
		ids = append(ids, baselineIDOf(t, exp))
	}
	got := e.baselines(t)
	if len(got) != 5 || got[0] != ids[6] || got[4] != ids[2] {
		t.Fatalf("应只保留最近 5 条（新的在前）: got=%v ids=%v", got, ids)
	}
	if code, _ := e.toolCode(t, e.token, map[string]any{"action": "export", "since": ids[0]}); code != "baseline_missing" {
		t.Fatalf("被挤掉的最老基线应不存在: %s", code)
	}
	if _, text, isErr := e.tool(t, e.token, map[string]any{"action": "export", "since": ids[2]}); isErr {
		t.Fatalf("还保留着的基线应可用: %s", text)
	}
}

// ---------- 哪些导出登记基线 ----------

func TestArchiveIncremental_OnlyWholeProjectTokenExportsRegisterBaselines(t *testing.T) {
	e := newIncrementalEnv(t)

	// 只续导某个群的消息：不登记基线，返回里没有 baseline_id。
	exp := e.mustTool(t, e.token, map[string]any{"action": "export", "group": []string{"grp:arch0001"}, "after_seq": 3})
	if _, has := exp["baseline_id"]; has {
		t.Fatalf("限定群的续导不应登记基线: %v", exp)
	}
	if w := e.fetch(t, exp["download_url"].(string), e.token); w.Code != http.StatusOK {
		t.Fatalf("下载: %d", w.Code)
	}
	if got := e.baselines(t); len(got) != 0 {
		t.Fatalf("续导不应产生基线: %v", got)
	}

	// 登录用户的网页导出：不登记基线，行为与以前完全一致。
	web := e.do(e.base)
	if web.Code != http.StatusOK {
		t.Fatalf("网页导出: %d", web.Code)
	}
	m, probs := archive.Verify(bytes.NewReader(web.Body.Bytes()), int64(web.Body.Len()))
	if len(probs) != 0 || m.Baseline != nil || m.Mode != "" || m.Delta != nil {
		t.Fatalf("网页导出的清单不应有基线 / 增量字段: %+v %v", m, probs)
	}
	if n := e.rowCount(t, "1 = 1"); n != 0 {
		t.Fatalf("网页导出不应在库里留下基线: %d", n)
	}

	// 部分类别的全量导出（include）照样登记基线，增量沿用这个范围。
	part, _ := e.pull(t, time.Minute, map[string]any{"action": "export", "include": []string{"tasks"}})
	partID := baselineIDOf(t, part)
	e.addTask(t, 2, "部分导出里的新任务")
	inc, incPkg := e.since(t, partID)
	incM, probs := archive.Verify(bytes.NewReader(incPkg), int64(len(incPkg)))
	if len(probs) != 0 || strings.Join(incM.Scope.Include, ",") != "workflows,tasks" {
		t.Fatalf("增量应沿用基线的范围: %+v %v", incM.Scope, probs)
	}
	if got, _ := inc["include"].([]any); fmt.Sprint(got) != "[workflows tasks]" {
		t.Fatalf("增量导出的 include 应来自基线: %v", inc["include"])
	}
}

// ---------- 授权收回 ----------

func TestArchiveIncremental_RevokingTheGrantDropsTheBaselines(t *testing.T) {
	e := newIncrementalEnv(t)
	second := e.newProject(t, "第二项目", "second")
	tok, id := e.newBackupToken(t, "two-projects", e.pid, second)
	cid, _ := strconv.ParseUint(id, 10, 64)
	count := func(project int) int64 {
		var n int64
		q := e.srv.store.DB().Model(&model.ArchiveBaseline{}).Where("credential_id = ?", cid)
		if project != 0 {
			q = q.Where("project_id = ?", project)
		}
		if err := q.Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, pid := range []int{e.pid, second} {
		exp := e.mustTool(t, tok, map[string]any{"action": "export", "project_id": pid})
		if w := e.fetch(t, exp["download_url"].(string), tok); w.Code != http.StatusOK {
			t.Fatalf("下载: %d %s", w.Code, w.Body.String())
		}
		e.clk.advance(time.Minute)
	}
	if count(0) != 2 {
		t.Fatalf("两个项目各一条基线: %d", count(0))
	}

	// 把一个项目从名单里去掉（收紧，只需登录）：只清它的基线。
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"archive_projects": []int{e.pid}}, e.auth()...); res.Code != http.StatusOK {
		t.Fatalf("缩小名单: %d %s", res.Code, res.Raw)
	}
	if count(second) != 0 || count(e.pid) != 1 {
		t.Fatalf("只应清掉被收回的项目的基线: second=%d pid=%d", count(second), count(e.pid))
	}

	// 关掉归档位：全部清掉。重新打开（要解锁）之后基线不会回来，要重新做一次全量。
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"permissions": map[string]any{"feedback": true}}, e.auth()...); res.Code != http.StatusOK {
		t.Fatalf("关位: %d %s", res.Code, res.Raw)
	}
	if count(0) != 0 {
		t.Fatalf("关掉归档位应清空基线: %d", count(0))
	}
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"permissions": map[string]any{"archive": true}}, e.unlockHeaders(t)...); res.Code != http.StatusOK {
		t.Fatalf("重新打开: %d %s", res.Code, res.Raw)
	}
	if count(0) != 0 {
		t.Fatalf("重新打开归档位不应让基线回来: %d", count(0))
	}

	// 停用令牌（刹车，只需登录）：同样清空；重新启用（要解锁）之后基线不会回来。
	again := e.mustTool(t, tok, map[string]any{"action": "export", "project_id": e.pid})
	if w := e.fetch(t, again["download_url"].(string), tok); w.Code != http.StatusOK {
		t.Fatalf("下载: %d %s", w.Code, w.Body.String())
	}
	e.clk.advance(time.Minute)
	if count(0) != 1 {
		t.Fatalf("停用之前应有 1 条基线: %d", count(0))
	}
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"is_active": false}, e.auth()...); res.Code != http.StatusOK {
		t.Fatalf("停用令牌: %d %s", res.Code, res.Raw)
	}
	if count(0) != 0 {
		t.Fatalf("停用令牌应清掉它的全部基线: %d", count(0))
	}
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"is_active": true}, e.unlockHeaders(t)...); res.Code != http.StatusOK {
		t.Fatalf("重新启用: %d %s", res.Code, res.Raw)
	}
	if count(0) != 0 {
		t.Fatalf("重新启用令牌不应让基线回来: %d", count(0))
	}

	// 删除令牌：它名下的一切（包括别的项目遗留的）都没了。
	exp := e.mustTool(t, tok, map[string]any{"action": "export", "project_id": e.pid})
	if w := e.fetch(t, exp["download_url"].(string), tok); w.Code != http.StatusOK {
		t.Fatalf("下载: %d", w.Code)
	}
	if count(0) != 1 {
		t.Fatalf("应有 1 条新基线: %d", count(0))
	}
	if res := wiredCall(e.srv, "DELETE", "/api/v1/credentials/"+id, nil, e.auth()...); res.Code != http.StatusOK {
		t.Fatalf("删除令牌: %d %s", res.Code, res.Raw)
	}
	if count(0) != 0 {
		t.Fatalf("删除令牌应清掉它的全部基线: %d", count(0))
	}
}

// ---------- 下载时的失败 ----------

func TestArchiveIncremental_BaselineGoneAtDownloadTimeIs410AndWritesNothing(t *testing.T) {
	e := newIncrementalEnv(t)
	exp0, _ := e.full(t)
	bl0 := baselineIDOf(t, exp0)

	exp1 := e.mustTool(t, e.token, map[string]any{"action": "export", "since": bl0})
	// 登记之后、下载之前，基线被收走（比如管理员改了授权）。
	if _, err := e.srv.store.DeleteArchiveBaselines(context.Background(), e.cid, 0); err != nil {
		t.Fatal(err)
	}
	before := len(e.auditAction(t, e.pid, "project.export"))
	w := e.fetch(t, exp1["download_url"].(string), e.token)
	if w.Code != http.StatusGone || downloadCode(t, w) != "baseline_missing" {
		t.Fatalf("下载时基线没了应 410 baseline_missing: %d %s", w.Code, w.Body.String())
	}
	if strings.HasPrefix(w.Header().Get("Content-Type"), "application/zip") || w.Header().Get("Content-Disposition") != "" {
		t.Fatalf("出错时不能返回 zip: %v", w.Header())
	}
	st := e.mustTool(t, e.token, map[string]any{"action": "status", "export_id": exp1["export_id"].(string)})
	if st["state"] != "failed" || !strings.Contains(fmt.Sprint(st["error"]), "基线") {
		t.Fatalf("status 应是 failed 并说明基线的问题: %v", st)
	}
	if n := e.rowCount(t, "credential_id = ?", e.cid); n != 0 {
		t.Fatalf("失败的增量不应留下新基线: %d", n)
	}
	if after := len(e.auditAction(t, e.pid, "project.export")); after != before {
		t.Fatalf("没有数据离开 Hub 的失败不记导出审计: %d → %d", before, after)
	}
	// 重新做一次全量，之后的增量又可以了。
	exp2, _ := e.full(t)
	if _, text, isErr := e.tool(t, e.token, map[string]any{"action": "export", "since": baselineIDOf(t, exp2)}); isErr {
		t.Fatalf("重新全量之后应能做增量: %s", text)
	}
}

// pendingFailWriter 在基线已经存成 pending 之后（清单写出之前）让写出失败，模拟客户端在最后一刻断开。
type pendingFailWriter struct {
	hdr     http.Header
	pending func() bool
	failed  bool
}

func (w *pendingFailWriter) Header() http.Header { return w.hdr }
func (w *pendingFailWriter) WriteHeader(int)     {}
func (w *pendingFailWriter) Write(p []byte) (int, error) {
	if w.pending() {
		w.failed = true
		return 0, errors.New("broken pipe")
	}
	return len(p), nil
}

func TestArchiveIncremental_FailedWriteDiscardsThePendingBaselineAndRetryRegistersIt(t *testing.T) {
	e := newIncrementalEnv(t)
	exp := e.mustTool(t, e.token, map[string]any{"action": "export"})
	bl := baselineIDOf(t, exp)
	u, _ := neturl.Parse(exp["download_url"].(string))

	req := httptest.NewRequest(http.MethodGet, u.RequestURI(), nil)
	req.Header.Set("Authorization", "Bearer "+e.token)
	fw := &pendingFailWriter{hdr: http.Header{}, pending: func() bool { return e.rowCount(t, "id = ? AND state = ?", bl, "pending") > 0 }}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		e.srv.Engine().ServeHTTP(fw, req)
	}()
	if !fw.failed || recovered != http.ErrAbortHandler {
		t.Fatalf("应在基线转正之前让写出失败并中止连接: failed=%v recovered=%v", fw.failed, recovered)
	}
	if n := e.rowCount(t, "id = ?", bl); n != 0 {
		t.Fatalf("写出失败的基线必须被丢弃（不能留 pending）: %d", n)
	}
	st := e.mustTool(t, e.token, map[string]any{"action": "status", "export_id": exp["export_id"].(string)})
	if st["state"] != "failed" || st["baseline_state"] != "discarded" {
		t.Fatalf("status 应是 failed + 基线已丢弃: %v", st)
	}
	if code, _ := e.toolCode(t, e.token, map[string]any{"action": "export", "since": bl}); code != "baseline_missing" {
		t.Fatalf("没写完的包的基线不能当起点: %s", code)
	}

	// 有效期内重试同一个网址：成功，基线这次转正。
	w := e.fetch(t, exp["download_url"].(string), e.token)
	if w.Code != http.StatusOK {
		t.Fatalf("重试同一个网址应成功: %d %s", w.Code, w.Body.String())
	}
	if got := e.baselines(t); len(got) != 1 || got[0] != bl {
		t.Fatalf("重试成功后基线应可用: %v", got)
	}
	m, probs := archive.Verify(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if len(probs) != 0 || m.Baseline == nil || m.Baseline.ID != bl {
		t.Fatalf("重试的包应写着同一个基线编号: %+v %v", m.Baseline, probs)
	}
}

// 令牌拿到别人的基线也没用：增量导出里不会出现登记在别的令牌名下的记录，且 status 只列自己的基线。
func TestArchiveIncremental_StatusOnlyListsTheCallersBaselines(t *testing.T) {
	e := newIncrementalEnv(t)
	exp, _ := e.full(t)
	mine := baselineIDOf(t, exp)
	other, _ := e.newBackupToken(t, "other-token", e.pid)
	st := e.mustTool(t, other, map[string]any{"action": "status"})
	if list, _ := st["baselines"].([]any); len(list) != 0 {
		t.Fatalf("别的令牌不应看到我的基线: %v", st["baselines"])
	}
	if got := e.baselines(t); len(got) != 1 || got[0] != mine {
		t.Fatalf("自己应看到自己的基线: %v", got)
	}
	st = e.mustTool(t, e.token, map[string]any{"action": "status"})
	item := st["baselines"].([]any)[0].(map[string]any)
	for _, k := range []string{"baseline_id", "project_id", "kind", "manifest_sha256", "include", "records", "exported_at", "created_at", "expires_at"} {
		if item[k] == nil {
			t.Errorf("基线条目应带 %s: %v", k, item)
		}
	}
	if raw := fmt.Sprint(item); strings.Contains(raw, "Digests") || strings.Contains(raw, "digests") {
		t.Fatalf("基线条目不应带摘要: %v", item)
	}
}
