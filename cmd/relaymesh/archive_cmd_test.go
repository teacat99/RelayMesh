package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// #272 阶段 2：relaymesh archive verify / merge。包用真实的 store 数据源现做（与 Hub 导出走同一套打包代码），
// 覆盖：单包与链的核对、各种坏包（改过、截断、不存在、顺序错、少一环、两个完整包）、合并结果与新做的完整导出逐字节相同、
// 输出目录规则、JSON 输出、参数错误的退出码。

type archCaptured struct {
	b   *archive.Baseline
	sha string
}

type archiveFixture struct {
	t     *testing.T
	st    *store.Store
	pid   uint
	dir   string
	now   time.Time
	bases map[string]*archCaptured
}

func newArchiveFixture(t *testing.T) *archiveFixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.New(filepath.Join(t.TempDir(), "cli.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	p, err := st.CreateProject(ctx, store.ProjectInput{Slug: "demo", Name: "演示项目"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddProjectDir(ctx, p.ID, "host-a", "/work/demo", ""); err != nil {
		t.Fatal(err)
	}
	f := &archiveFixture{t: t, st: st, pid: p.ID, dir: t.TempDir(), now: time.Date(2026, 10, 26, 8, 0, 0, 0, time.UTC), bases: map[string]*archCaptured{}}

	db := st.DB()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.Create(&model.FeedbackSession{ID: "s-1", WorkflowID: "wf-main", HostName: "host-a", ProjectDirectory: "/work/demo", Title: "主会话", Summary: "汇报 1", Status: "completed",
		ResponseText: "回复 1", UserMessages: model.StringArray{"回复 1"}, CreatedAt: f.now, UpdatedAt: f.now}).Error)
	must(db.Create(&model.Conversation{ID: "grp:cli00001", Kind: model.ConversationKindGroup, Title: "项目群", ProjectID: fmt.Sprint(p.ID), CreatedBy: "human", CreatedAt: f.now, UpdatedAt: f.now}).Error)
	must(db.Create(&model.ConversationMember{ConversationID: "grp:cli00001", MemberKind: model.MemberKindWorkflow, MemberRef: "wf-main", Role: model.GroupRoleMember, JoinedAt: f.now, PushPolicy: model.PushMentions}).Error)
	f.addMessages(1, 3)
	f.addTask(1, "第一个任务")
	return f
}

func (f *archiveFixture) addMessages(from, to int) {
	f.t.Helper()
	for seq := from; seq <= to; seq++ {
		err := f.st.DB().Create(&model.ChatMessage{ConversationID: "grp:cli00001", Seq: int64(seq), SenderKind: model.ChatSenderWorkflow, SenderRef: "wf-main", Kind: model.ChatKindText,
			Body: fmt.Sprintf("群消息 %d", seq), CreatedAt: f.now.Add(time.Duration(seq) * time.Minute)}).Error
		if err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *archiveFixture) addTask(seq int, title string) {
	f.t.Helper()
	err := f.st.DB().Create(&model.WorkItem{WorkflowID: "wf-main", BoardKey: store.ProjectBoardKey(f.pid), Seq: seq, Title: title, Kind: "feature", State: "todo",
		Labels: model.StringArray{}, Refs: model.StringArray{}, CreatedBy: "human", CreatedAt: f.now, UpdatedAt: f.now}).Error
	if err != nil {
		f.t.Fatal(err)
	}
}

// export 导出一个包到文件，登记基线 id；since 非空 = 增量。
func (f *archiveFixture) export(name, id, since string) string {
	f.t.Helper()
	ctx := context.Background()
	f.now = f.now.Add(time.Hour)
	src, err := f.st.NewArchiveSource(ctx, f.pid)
	if err != nil {
		f.t.Fatal(err)
	}
	opts := archive.Options{Now: f.now, HubVersion: "test", NewBaselineID: id, OnBaseline: func(b *archive.Baseline, sha string) error {
		f.bases[id] = &archCaptured{b: b, sha: sha}
		return nil
	}}
	if since != "" {
		base := f.bases[since]
		if base == nil {
			f.t.Fatalf("没有基线 %s", since)
		}
		opts.Since = &archive.Since{BaselineID: since, ManifestSHA256: base.sha, Baseline: base.b}
	}
	plan, err := archive.Prepare(ctx, src, opts)
	if err != nil {
		f.t.Fatal(err)
	}
	path := filepath.Join(f.dir, name)
	file, err := os.Create(path)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := plan.Write(ctx, file); err != nil {
		f.t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		f.t.Fatal(err)
	}
	return path
}

// chain 做一个完整包 + 两个增量包（中间有新消息、新任务）。
func (f *archiveFixture) chain() (full, inc1, inc2 string) {
	f.t.Helper()
	full = f.export("full.zip", "bl-0", "")
	f.addMessages(4, 5)
	f.addTask(2, "第二个任务")
	inc1 = f.export("inc1.zip", "bl-1", "bl-0")
	f.addMessages(6, 6)
	inc2 = f.export("inc2.zip", "bl-2", "bl-1")
	return full, inc1, inc2
}

func runCLI(args ...string) (code int, stdout, stderr string) {
	var out, errw bytes.Buffer
	code = runArchiveTo(args, &out, &errw)
	return code, out.String(), errw.String()
}

func zipEntries(t *testing.T, path string) map[string][]byte {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	out := map[string][]byte{}
	for _, zf := range zr.File {
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[zf.Name] = b
	}
	return out
}

func dirFiles(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		b, err := os.ReadFile(p)
		out[filepath.ToSlash(rel)] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// rewriteZip 复制一个 zip，把名为 name 的文件内容换成 mutate 的结果（清单不动，所以文件哈希对不上）。
func rewriteZip(t *testing.T, src, dst, name string, mutate func([]byte) []byte) {
	t.Helper()
	entries := zipEntries(t, src)
	zr, err := zip.OpenReader(src)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, zf := range zr.File {
		order = append(order, zf.Name)
	}
	_ = zr.Close()
	f, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, n := range order {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		b := entries[n]
		if n == name {
			b = mutate(b)
		}
		_, _ = w.Write(b)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func sha256Of(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------- verify

func TestArchiveCLI_VerifySinglePackageAndJSON(t *testing.T) {
	f := newArchiveFixture(t)
	full, _, _ := f.chain()

	code, out, errw := runCLI("verify", full)
	if code != 0 || errw != "" {
		t.Fatalf("完整包应通过：%d %q %q", code, out, errw)
	}
	wantSHA := sha256Of(zipEntries(t, full)[archive.ManifestName])
	for _, want := range []string{"✓ " + full, "完整包", "项目 demo", "manifest.json SHA-256：" + wantSHA, "登记的基线：bl-0", "群消息 3", "结论：通过"} {
		if !strings.Contains(out, want) {
			t.Errorf("输出里应有 %q：\n%s", want, out)
		}
	}

	code, out, _ = runCLI("verify", "--json", full)
	var rep archiveVerifyReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil || code != 0 {
		t.Fatalf("--json 应输出 JSON：%v %d %s", err, code, out)
	}
	if !rep.OK || len(rep.Packages) != 1 || rep.Chain != nil {
		t.Fatalf("JSON 报告不对：%+v", rep)
	}
	p := rep.Packages[0]
	if p.Kind != "full" || p.ManifestSHA256 != wantSHA || p.BaselineID != "bl-0" || p.Counts == nil || p.Counts.GroupMessages != 3 || p.Project != "demo" {
		t.Fatalf("包的报告不对：%+v", p)
	}
}

func TestArchiveCLI_VerifyChain(t *testing.T) {
	f := newArchiveFixture(t)
	full, inc1, inc2 := f.chain()

	code, out, errw := runCLI("verify", full, inc1, inc2)
	if code != 0 {
		t.Fatalf("完整的链应通过：%d\n%s\n%s", code, out, errw)
	}
	for _, want := range []string{"链：✓ 3 个包可以接成一条链（完整包 → 2 个增量包）", "增量包", "基于基线：bl-0", "基于基线：bl-1", "相对基线的变化：", "群消息 新增 2"} {
		if !strings.Contains(out, want) {
			t.Errorf("输出里应有 %q：\n%s", want, out)
		}
	}
	// JSON：链的结果与每个增量包的 based_on。
	_, jout, _ := runCLI("verify", "--json", full, inc1, inc2)
	var rep archiveVerifyReport
	if err := json.Unmarshal([]byte(jout), &rep); err != nil || !rep.OK || rep.Chain == nil || !rep.Chain.OK || len(rep.Packages) != 3 {
		t.Fatalf("JSON 报告不对：%v %+v", err, rep)
	}
	if rep.Packages[1].Kind != "incremental" || rep.Packages[1].BasedOn == nil || rep.Packages[1].BasedOn.BaselineID != "bl-0" ||
		rep.Packages[1].BasedOn.ManifestSHA256 != rep.Packages[0].ManifestSHA256 {
		t.Fatalf("增量包的 based_on 应指向前一个包的清单哈希：%+v", rep.Packages[1])
	}

	// 任何一环不对都要被发现。
	for name, args := range map[string][]string{
		"顺序倒了":     {"verify", full, inc2, inc1},
		"少了中间一环":   {"verify", full, inc2},
		"开头不是完整包":  {"verify", inc1, inc2},
		"同一个包给了两次": {"verify", full, inc1, inc1},
	} {
		code, out, _ := runCLI(args...)
		if code != 1 || !strings.Contains(out, "链：✗") || !strings.Contains(out, "结论：有问题") {
			t.Errorf("%s：应退出码 1 并报链有问题：%d\n%s", name, code, out)
		}
	}
	// 两个完整包（第二个不是增量）。
	other := f.export("full2.zip", "bl-x", "")
	if code, out, _ := runCLI("verify", full, other); code != 1 || !strings.Contains(out, "链：✗") {
		t.Errorf("两个完整包接不成链：%d\n%s", code, out)
	}

	// 单独一个增量包：能确认自身完整，但会提示不能单独还原。
	code, out, _ = runCLI("verify", inc1)
	if code != 0 || !strings.Contains(out, "这是增量包") {
		t.Errorf("单个增量包应通过并给出提示：%d\n%s", code, out)
	}
}

func TestArchiveCLI_VerifyCatchesBadPackages(t *testing.T) {
	f := newArchiveFixture(t)
	full, inc1, _ := f.chain()
	bad := filepath.Join(f.dir, "tampered.zip")

	// 文件内容被改过（清单没改）。
	rewriteZip(t, full, bad, "workflows.jsonl", func(b []byte) []byte {
		return append(append([]byte(nil), b...), []byte("{\"workflow\":\"forged\"}\n")...)
	})
	code, out, _ := runCLI("verify", bad)
	if code != 1 || !strings.Contains(out, "✗ "+bad) || !strings.Contains(out, "问题：") {
		t.Fatalf("被改过的包应被发现：%d\n%s", code, out)
	}
	// 被改过的包混在链里：整体不通过。
	if code, _, _ := runCLI("verify", bad, inc1); code != 1 {
		t.Fatalf("链里有坏包应不通过：%d", code)
	}

	// 截断。
	raw, _ := os.ReadFile(full)
	trunc := filepath.Join(f.dir, "truncated.zip")
	if err := os.WriteFile(trunc, raw[:len(raw)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runCLI("verify", trunc); code != 1 || !strings.Contains(out, "✗") {
		t.Fatalf("截断的包应被发现：%d\n%s", code, out)
	}

	// 不存在的路径、不是 zip 的文件。
	if code, out, _ := runCLI("verify", filepath.Join(f.dir, "nope.zip")); code != 1 || !strings.Contains(out, "打不开") {
		t.Fatalf("不存在的路径应报打不开：%d\n%s", code, out)
	}
	junk := filepath.Join(f.dir, "junk.zip")
	_ = os.WriteFile(junk, []byte("not a zip"), 0o600)
	if code, out, _ := runCLI("verify", junk); code != 1 || !strings.Contains(out, "✗") {
		t.Fatalf("不是 zip 的文件应被发现：%d\n%s", code, out)
	}

	// 增量包的清单被改成「说自己新增了 99 条」：与文件里的记录条数对不上，会被发现。
	badInc := filepath.Join(f.dir, "bad-inc.zip")
	addedRe := regexp.MustCompile(`"added":\s*\d+`)
	rewriteZip(t, inc1, badInc, archive.ManifestName, func(b []byte) []byte {
		loc := addedRe.FindIndex(b)
		if loc == nil {
			t.Fatal("增量包的清单里应有 delta.added")
		}
		return append(append(append([]byte(nil), b[:loc[0]]...), []byte(`"added": 99`)...), b[loc[1]:]...)
	})
	if code, out, _ := runCLI("verify", badInc); code != 1 || !strings.Contains(out, "delta") {
		t.Fatalf("清单与文件对不上应被发现：%d\n%s", code, out)
	}
}

// ---------------------------------------------------------------- merge

func TestArchiveCLI_MergeRestoresTheLatestState(t *testing.T) {
	f := newArchiveFixture(t)
	full, inc1, inc2 := f.chain()
	out := filepath.Join(f.dir, "restored")

	code, stdout, errw := runCLI("merge", "-o", out, full, inc1, inc2)
	if code != 0 {
		t.Fatalf("合并应成功：%d\n%s\n%s", code, stdout, errw)
	}
	for _, want := range []string{"合并完成：3 个包 → " + out, "项目 demo", "群消息 6", "manifest.json SHA-256：", "逐字节相同"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("输出里应有 %q：\n%s", want, stdout)
		}
	}

	// 同一时刻新做的完整导出（之后没有再变动）与合并出的目录逐字节相同（manifest.json 除外）。
	fresh := f.export("fresh.zip", "bl-fresh", "")
	want := zipEntries(t, fresh)
	got := dirFiles(t, out)
	var gotNames, wantNames []string
	for n := range got {
		if n != archive.ManifestName {
			gotNames = append(gotNames, n)
		}
	}
	for n := range want {
		if n != archive.ManifestName {
			wantNames = append(wantNames, n)
		}
	}
	sort.Strings(gotNames)
	sort.Strings(wantNames)
	if strings.Join(gotNames, "\n") != strings.Join(wantNames, "\n") {
		t.Fatalf("文件集合不同：\n合并 %v\n完整 %v", gotNames, wantNames)
	}
	for _, n := range gotNames {
		if !bytes.Equal(got[n], want[n]) {
			t.Errorf("%s 与新做的完整导出不是逐字节相同", n)
		}
	}
	var gm archive.Manifest
	if err := json.Unmarshal(got[archive.ManifestName], &gm); err != nil || len(gm.MergedFrom) != 3 {
		t.Fatalf("合并结果的清单应记录 merged_from（3 个来源）：%v %+v", err, gm.MergedFrom)
	}
	// 合并出的目录本身能用 verify 核对，并显示为合并结果。
	if code, vout, _ := runCLI("verify", out); code != 0 || !strings.Contains(vout, "合并结果（由 3 个包合成）") {
		t.Fatalf("合并结果应能通过 verify：%d\n%s", code, vout)
	}

	// JSON 输出。
	jsonOut := filepath.Join(f.dir, "restored-json")
	code, jout, _ := runCLI("merge", "--json", "-o", jsonOut, full, inc1)
	var rep archiveMergeReport
	if err := json.Unmarshal([]byte(jout), &rep); err != nil || code != 0 || !rep.OK || rep.Packages != 2 || rep.Files == 0 || rep.ManifestSHA256 == "" || rep.Counts == nil || rep.Counts.GroupMessages != 5 {
		t.Fatalf("merge --json 报告不对：%v %d %s", err, code, jout)
	}
	if rep.ManifestSHA256 != sha256Of(dirFiles(t, jsonOut)[archive.ManifestName]) {
		t.Fatal("报告里的 manifest_sha256 应是输出目录里 manifest.json 的哈希")
	}
}

func TestArchiveCLI_MergeOptionsAndFailures(t *testing.T) {
	f := newArchiveFixture(t)
	full, inc1, inc2 := f.chain()

	// 选项可以放在包路径之后；只有一个完整包也能「合并」（等于规整成目录）。
	out1 := filepath.Join(f.dir, "o1")
	if code, so, se := runCLI("merge", full, inc1, "-o", out1); code != 0 {
		t.Fatalf("选项放在后面也应可用：%d\n%s\n%s", code, so, se)
	}
	out2 := filepath.Join(f.dir, "o2")
	if code, so, se := runCLI("merge", "-o", out2, full); code != 0 {
		t.Fatalf("单个完整包应可合并：%d\n%s\n%s", code, so, se)
	}

	// 输出目录必须不存在或为空：非空目录被拒绝，且里面原有的文件原样保留。
	busy := filepath.Join(f.dir, "busy")
	if err := os.MkdirAll(busy, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(busy, "keep.txt")
	_ = os.WriteFile(keep, []byte("原有文件"), 0o600)
	code, _, errw := runCLI("merge", "-o", busy, full, inc1)
	if code != 1 || !strings.Contains(errw, "不是空目录") {
		t.Fatalf("非空目录应被拒绝：%d %q", code, errw)
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "原有文件" {
		t.Fatalf("被拒绝时不能动目录里原有的文件：%v %q", err, b)
	}
	// 已存在的空目录可以用。
	empty := filepath.Join(f.dir, "empty")
	_ = os.MkdirAll(empty, 0o755)
	if code, _, se := runCLI("merge", "-o", empty, full, inc1); code != 0 {
		t.Fatalf("空目录应可用：%d %s", code, se)
	}

	// 链不成立（顺序倒了）：失败，输出目录不应被留下。
	badOut := filepath.Join(f.dir, "bad-order")
	if code, _, errw := runCLI("merge", "-o", badOut, full, inc2, inc1); code != 1 || !strings.Contains(errw, "合并失败") {
		t.Fatalf("链不成立应失败：%d %q", code, errw)
	}
	if _, err := os.Stat(badOut); !os.IsNotExist(err) {
		t.Fatalf("失败不应留下输出目录：%v", err)
	}

	// 有包没通过核对：不开始合并，并点名是哪个包。
	tampered := filepath.Join(f.dir, "tampered.zip")
	rewriteZip(t, inc1, tampered, "tasks.jsonl", func(b []byte) []byte { return append(b, 'x') })
	tOut := filepath.Join(f.dir, "tampered-out")
	code, _, errw = runCLI("merge", "-o", tOut, full, tampered)
	if code != 1 || !strings.Contains(errw, "✗ "+tampered) || !strings.Contains(errw, "没有开始合并") {
		t.Fatalf("坏包应在合并之前被拦下并点名：%d %q", code, errw)
	}
	if _, err := os.Stat(tOut); !os.IsNotExist(err) {
		t.Fatalf("拦下之后不应创建输出目录：%v", err)
	}
	// --json 失败时也是 JSON，退出码仍是 1。
	code, jout, _ := runCLI("merge", "--json", "-o", tOut, full, tampered)
	var rep archiveMergeReport
	if err := json.Unmarshal([]byte(jout), &rep); err != nil || code != 1 || rep.OK || rep.Error == "" || len(rep.Verify) != 2 || rep.Verify[1].OK {
		t.Fatalf("失败的 JSON 报告不对：%v %d %s", err, code, jout)
	}
}

// ---------------------------------------------------------------- 参数

func TestArchiveCLI_UsageErrorsExitWithTwo(t *testing.T) {
	for name, args := range map[string][]string{
		"没有子命令":       {},
		"不认识的子命令":     {"frobnicate"},
		"verify 没有包":  {"verify"},
		"verify 未知选项": {"verify", "--nope", "x.zip"},
		"merge 没有 -o": {"merge", "full.zip"},
		"merge 没有包":   {"merge", "-o", "/tmp/rm-never-created"},
	} {
		code, _, errw := runCLI(args...)
		if code != 2 || !strings.Contains(errw, "用法：") {
			t.Errorf("%s：应退出码 2 并打印用法：%d %q", name, code, errw)
		}
	}
	if code, out, _ := runCLI("help"); code != 0 || !strings.Contains(out, "relaymesh archive verify") {
		t.Errorf("help 应打印用法并退出 0：%d %q", code, out)
	}
	if code, _, errw := runCLI("verify", "-h"); code != 0 || !strings.Contains(errw, "用法：") {
		t.Errorf("-h 应打印用法并退出 0：%d %q", code, errw)
	}
}

// "--" 之后全是包路径（路径可以以 - 开头）。
func TestArchiveCLI_DoubleDashEndsOptions(t *testing.T) {
	f := newArchiveFixture(t)
	full, _, _ := f.chain()
	raw, _ := os.ReadFile(full)
	t.Chdir(f.dir)
	if err := os.WriteFile("-dash.zip", raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runCLI("verify", "--", "-dash.zip"); code != 0 || !strings.Contains(out, "✓ -dash.zip") {
		t.Fatalf("-- 之后的路径应被当作包：%d\n%s", code, out)
	}
	// 没有 -- 时同一个路径会被当成选项。
	if code, _, errw := runCLI("verify", "-dash.zip"); code != 2 || !strings.Contains(errw, "用法：") {
		t.Fatalf("没有 -- 时以 - 开头的参数是选项：%d %q", code, errw)
	}
}
