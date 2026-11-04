package archive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

func TestNormalizeInclude(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
		bad  bool
	}{
		{"空 = 全部", nil, nil, false},
		{"只有空白 = 全部", []string{"", "  "}, nil, false},
		{"单类自动补 workflows、按固定顺序", []string{"tasks"}, []string{"workflows", "tasks"}, false},
		{"乱序、大小写、空白、重复", []string{" Docs ", "TASKS", "docs", "tasks"}, []string{"workflows", "tasks", "docs"}, false},
		{"只要工作流清单", []string{"workflows"}, []string{"workflows"}, false},
		{"全选 = 全部（与不选同一个包）", []string{"docs", "sessions", "inbox", "confirms", "tasks", "groups", "workflows"}, nil, false},
		{"全选但漏了 workflows 也是全部", []string{"docs", "sessions", "inbox", "confirms", "tasks", "groups"}, nil, false},
		{"未知类别", []string{"tasks", "images"}, nil, true},
		{"不能用路径逃出", []string{"../etc"}, nil, true},
	}
	for _, c := range cases {
		got, err := NormalizeInclude(c.in)
		if c.bad {
			if !errors.Is(err, ErrInvalidOptions) {
				t.Errorf("%s：应是 ErrInvalidOptions，得到 %v（%v）", c.name, err, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s：意外错误 %v", c.name, err)
			continue
		}
		if strings.Join(got, ",") != strings.Join(c.want, ",") || (got == nil) != (c.want == nil) {
			t.Errorf("%s：得到 %v，想要 %v", c.name, got, c.want)
		}
	}
}

func TestExport_IncludeAllEqualsDefaultByteForByte(t *testing.T) {
	f := buildFake(25, 40)
	ref, _ := export(t, f, baseOpts())
	o := baseOpts()
	o.Include = append([]string(nil), AllIncludes...)
	got, m := export(t, f, o)
	if !bytes.Equal(ref, got) {
		t.Fatal("include 写成全部类别，导出应与不写 include 逐字节相同（旧调用方的字节不能变）")
	}
	if m.Scope.Include != nil {
		t.Fatalf("全部类别时清单不该写 scope.include：%v", m.Scope.Include)
	}
	if strings.Contains(string(unzip(t, got).files[ManifestName]), `"include"`) {
		t.Fatal("manifest.json 里不该出现 include 字段")
	}
}

func TestExport_IncludeSubset(t *testing.T) {
	f := buildFake(25, 40)
	fullData, fullM := export(t, f, baseOpts())
	full := unzip(t, fullData)

	o := baseOpts()
	o.Include = []string{"docs", "tasks"}
	data, m := export(t, f, o)
	if _, probs := Verify(bytes.NewReader(data), int64(len(data))); len(probs) != 0 {
		t.Fatalf("部分导出的包 Verify 发现问题：%v", probs)
	}
	u := unzip(t, data)

	for _, need := range []string{"README.md", "workflows.jsonl", "tasks.jsonl", "tasks.md", "task-modules.jsonl", "docs/design/a.md", "docs/INDEX.md", "manifest.json"} {
		if _, ok := u.files[need]; !ok {
			t.Errorf("部分导出缺 %s；有：%v", need, u.names)
		}
	}
	for name := range u.files {
		for _, banned := range []string{"groups", "confirms", "inbox-user", "sessions/"} {
			if strings.HasPrefix(name, banned) {
				t.Errorf("没选 %s 却出现了文件 %s", banned, name)
			}
		}
	}

	// 清单：范围里写明类别；没选的类别计数与水位都是零（不会让人以为它们是空的而被覆盖）。
	if got := strings.Join(m.Scope.Include, ","); got != "workflows,tasks,docs" {
		t.Fatalf("scope.include 不对：%s", got)
	}
	if m.Counts.Groups != 0 || m.Counts.GroupMessages != 0 || m.Counts.Confirms != 0 || m.Counts.Inbox != 0 || m.Counts.Sessions != 0 {
		t.Fatalf("没选的类别计数应为 0：%+v", m.Counts)
	}
	if m.Counts.Tasks != fullM.Counts.Tasks || m.Counts.Docs != fullM.Counts.Docs || m.Counts.Workflows != fullM.Counts.Workflows {
		t.Fatalf("选中的类别计数应与全量一致：%+v vs %+v", m.Counts, fullM.Counts)
	}
	if len(m.Watermark.GroupLastSeq) != 0 || m.Watermark.InboxMaxID != 0 || m.Watermark.ConfirmMaxID != 0 || m.Watermark.SessionsMaxRowID != 0 {
		t.Fatalf("没选的类别水位应为零值：%+v", m.Watermark)
	}
	if m.Watermark.TaskMaxID != fullM.Watermark.TaskMaxID {
		t.Fatalf("任务水位应与全量一致：%d vs %d", m.Watermark.TaskMaxID, fullM.Watermark.TaskMaxID)
	}
	last := m.Excluded[len(m.Excluded)-1]
	for _, k := range []string{"groups", "confirms", "inbox", "sessions"} {
		if !strings.Contains(last, k) {
			t.Errorf("excluded 末行应写明没包含 %s：%q", k, last)
		}
	}
	if strings.Contains(last, "tasks") || strings.Contains(last, "docs") {
		t.Errorf("excluded 末行不该提到选中的类别：%q", last)
	}
	readme := string(u.files["README.md"])
	if !strings.Contains(readme, "这是一个部分导出") || !strings.Contains(readme, "workflows、tasks、docs") {
		t.Errorf("README 应说明这是部分导出并列出类别：\n%s", readme)
	}

	// 选中的数据文件与全量导出逐字节相同（部分导出只是「少几个文件」，不是另一种格式）。
	for _, name := range []string{"tasks.jsonl", "tasks.md", "task-modules.jsonl", "docs/design/a.md", "docs/z/last.md", "docs/INDEX.md"} {
		if !bytes.Equal(u.files[name], full.files[name]) {
			t.Errorf("%s 与全量导出不同", name)
		}
	}
	// 工作流记录不指向包里没有的会话文件。
	if strings.Contains(string(u.files["workflows.jsonl"]), "sessions_file") {
		t.Errorf("没选 sessions 时，workflows.jsonl 不该指向会话文件：\n%s", u.files["workflows.jsonl"])
	}
}

func TestExport_IncludeWorkflowsOnly(t *testing.T) {
	f := buildFake(25, 40)
	o := baseOpts()
	o.Include = []string{"workflows"}
	data, m := export(t, f, o)
	if _, probs := Verify(bytes.NewReader(data), int64(len(data))); len(probs) != 0 {
		t.Fatalf("Verify 发现问题：%v", probs)
	}
	u := unzip(t, data)
	if got := strings.Join(u.names, ","); got != "README.md,workflows.jsonl,manifest.json" {
		t.Fatalf("只要工作流清单时应只有三个文件，得到 %s", got)
	}
	if m.Counts.Workflows != 3 {
		t.Fatalf("工作流数不对：%+v", m.Counts)
	}
}

func TestExport_IncludeWithoutGroupsRejectsGroupParams(t *testing.T) {
	f := buildFake(25, 5)
	for _, o := range []Options{
		func() Options {
			o := baseOpts()
			o.Include = []string{"tasks"}
			o.Groups = []string{"grp:aaaa1111"}
			return o
		}(),
		func() Options {
			o := baseOpts()
			o.Include = []string{"tasks"}
			o.Groups = []string{"grp:aaaa1111"}
			o.AfterSeq = 3
			return o
		}(),
	} {
		_, err := Prepare(context.Background(), f, o)
		if !errors.Is(err, ErrInvalidOptions) {
			t.Fatalf("include 不含 groups 却指定 group / after_seq，应被拒绝：%v", err)
		}
	}
	// 含 groups 时正常续导；include 里写了 groups 且只选一个群也行。
	o := baseOpts()
	o.Include = []string{"groups"}
	o.Groups = []string{"grp:aaaa1111"}
	o.AfterSeq = 3
	if _, m := export(t, f, o); m.Counts.GroupMessages != 22 {
		t.Fatalf("续导应有 22 条，得到 %+v", m.Counts)
	}
	// 空白的 group 不算指定。
	o2 := baseOpts()
	o2.Include = []string{"tasks"}
	o2.Groups = []string{"  "}
	if _, err := Prepare(context.Background(), f, o2); err != nil {
		t.Fatalf("空白 group 不该被当成指定：%v", err)
	}
}

func TestExport_UnknownIncludeFailsBeforeAnyByte(t *testing.T) {
	o := baseOpts()
	o.Include = []string{"tasks", "passwords"}
	var buf bytes.Buffer
	_, err := Export(context.Background(), buildFake(5, 5), o, &buf)
	if !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("未知类别应是 ErrInvalidOptions：%v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("参数错误时不该写出任何字节，写了 %d", buf.Len())
	}
}

func TestManifestSHA256MatchesPackedManifest(t *testing.T) {
	f := buildFake(25, 40)
	data, m := export(t, f, baseOpts())
	u := unzip(t, data)
	sum := sha256.Sum256(u.files[ManifestName])
	want := hex.EncodeToString(sum[:])
	got, err := m.SHA256()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("Manifest.SHA256 应等于包内 manifest.json 的 SHA-256：%s vs %s", got, want)
	}
	// 清单里任何一处不同，值就不同（导出时刻也算）。
	o := baseOpts()
	o.Now = o.Now.Add(time.Hour)
	_, m2 := export(t, f, o)
	if g2, _ := m2.SHA256(); g2 == got {
		t.Fatal("导出时刻不同，清单的 SHA-256 应不同")
	}
}

func TestSummaryMatchesRealExport(t *testing.T) {
	f := buildFake(25, 450)
	o := baseOpts()
	o.DocsCount = func(context.Context) (int, error) { return 2, nil }
	plan, err := Prepare(context.Background(), f, o)
	if err != nil {
		t.Fatal(err)
	}
	s, err := plan.Summary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, m := export(t, f, o)
	if s.Counts != m.Counts {
		t.Fatalf("预览的条数应与真实导出一致：\n预览 %+v\n导出 %+v", s.Counts, m.Counts)
	}
	if s.Watermark.InboxMaxID != m.Watermark.InboxMaxID || s.Watermark.TaskMaxID != m.Watermark.TaskMaxID ||
		s.Watermark.ConfirmMaxID != m.Watermark.ConfirmMaxID || s.Watermark.SessionsMaxRowID != m.Watermark.SessionsMaxRowID {
		t.Fatalf("预览的水位与导出不一致：%+v vs %+v", s.Watermark, m.Watermark)
	}
	for id, seq := range m.Watermark.GroupLastSeq {
		if s.Watermark.GroupLastSeq[id] != seq {
			t.Fatalf("群 %s 的水位：预览 %d，导出 %d", id, s.Watermark.GroupLastSeq[id], seq)
		}
	}
	if len(s.Groups) != 2 || s.Groups[0].ID != "grp:aaaa1111" || s.Groups[0].LastSeq != 25 || s.Groups[0].Messages != 25 || s.Groups[0].Title == "" {
		t.Fatalf("群摘要不对：%+v", s.Groups)
	}
	if strings.Join(s.Include, ",") != strings.Join(AllIncludes, ",") {
		t.Fatalf("没写 include 时预览应列出全部类别：%v", s.Include)
	}
	if s.Format != FormatName || s.FormatVersion != FormatVersion || s.Project.Slug != "demo" || len(s.Workflows) != 3 {
		t.Fatalf("预览头不对：%+v", s)
	}
}

func TestSummarySubsetAndAfterSeq(t *testing.T) {
	f := buildFake(25, 40)
	o := baseOpts()
	o.Include = []string{"groups"}
	o.Groups = []string{"grp:aaaa1111"}
	o.AfterSeq = 10
	plan, err := Prepare(context.Background(), f, o)
	if err != nil {
		t.Fatal(err)
	}
	s, err := plan.Summary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, m := export(t, f, o)
	if s.Counts != m.Counts {
		t.Fatalf("预览 %+v ≠ 导出 %+v", s.Counts, m.Counts)
	}
	if len(s.Groups) != 1 || s.Groups[0].Messages != 15 || s.Groups[0].LastSeq != 25 {
		t.Fatalf("续导的群摘要不对：%+v", s.Groups)
	}
	if strings.Join(s.Include, ",") != "workflows,groups" || strings.Join(s.Scope.Include, ",") != "workflows,groups" {
		t.Fatalf("预览的类别不对：%v / %v", s.Include, s.Scope.Include)
	}
	if s.Counts.Tasks != 0 || s.Counts.Inbox != 0 || s.Counts.Docs != 0 {
		t.Fatalf("没选的类别不该有计数：%+v", s.Counts)
	}
	if last := s.Excluded[len(s.Excluded)-1]; !strings.Contains(last, "tasks") {
		t.Fatalf("预览的 excluded 应写明没包含的类别：%q", last)
	}
}

func TestSummaryDoesNotReadBodies(t *testing.T) {
	// 预览只数条数、取水位：不能读群消息、会话与收件箱行的正文（那是真正导出才做的事）。
	f := buildFake(25, 450)
	cs := &countingSource{fakeSource: f}
	plan, err := Prepare(context.Background(), cs, baseOpts())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Summary(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cs.groupMessages != 0 || cs.sessions != 0 || cs.inboxRows != 0 {
		t.Fatalf("预览不该读正文：groupMessages=%d sessions=%d inboxRows=%d", cs.groupMessages, cs.sessions, cs.inboxRows)
	}
}

type countingSource struct {
	*fakeSource
	groupMessages, sessions, inboxRows int
}

func (c *countingSource) GroupMessages(ctx context.Context, id string, after, upto int64, limit int) ([]model.ChatMessage, error) {
	c.groupMessages++
	return c.fakeSource.GroupMessages(ctx, id, after, upto, limit)
}

func (c *countingSource) Sessions(ctx context.Context, wf string, after, upto int64, limit int) ([]SessionRow, error) {
	c.sessions++
	return c.fakeSource.Sessions(ctx, wf, after, upto, limit)
}

func (c *countingSource) InboxRows(ctx context.Context, ids []uint) ([]model.QueuedFeedback, error) {
	c.inboxRows++
	return c.fakeSource.InboxRows(ctx, ids)
}
