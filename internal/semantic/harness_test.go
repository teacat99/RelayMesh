package semantic

import (
	"context"
	"fmt"
	"math/rand"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/semantic/fakeembed"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

const testKey = "sk-test-0123456789abcdef0123456789abcdef"

// ctlEnv 是一台真实装配的小 Hub：文件库 + 真实的 embedding.Service + 本机假嵌入服务 + 控制器（时间参数调得很快）。
type ctlEnv struct {
	t    *testing.T
	st   *store.Store
	emb  *embedding.Service
	fake *fakeembed.Server
	ctl  *Controller
	ctx  context.Context
	db   *gorm.DB
	seq  int
}

func ptr[T any](v T) *T { return &v }

func newCtlEnv(t *testing.T, mut ...func(*Options)) *ctlEnv {
	t.Helper()
	dir := t.TempDir()
	st, err := store.New(filepath.Join(dir, "relaymesh.db"))
	if err != nil {
		t.Fatal(err)
	}
	fake := fakeembed.New(fakeembed.Options{})
	emb := embedding.NewService(embedding.Options{Persistence: st, DataDir: st.DataDir(), UserAgent: "RelayMesh/test", TestInterval: time.Millisecond})
	ctx := context.Background()
	if _, err := emb.UpdateConfig(ctx, embedding.Update{
		BaseURL: ptr(fake.BaseURL()), Model: ptr("fake-model"), Dimensions: ptr(64), BatchSize: ptr(5),
		AllowPrivate: ptr(true), TimeoutSeconds: ptr(10), DailyTokenCap: ptr(int64(0)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := emb.SetKey(ctx, testKey); err != nil {
		t.Fatal(err)
	}
	o := Options{
		Store: st, Embed: emb,
		ChunksPerMinute: 1_000_000, QueriesPerMinute: 1_000_000, MaxChunks: 100_000,
		ReconcileEvery: 40 * time.Millisecond, BatchPause: -1, BackoffMin: 10 * time.Millisecond, BackoffMax: 40 * time.Millisecond,
		IdleRelease: time.Hour, Logf: func(string, ...any) {},
	}
	for _, m := range mut {
		m(&o)
	}
	e := &ctlEnv{t: t, st: st, emb: emb, fake: fake, ctx: ctx, db: st.DB()}
	e.ctl = NewController(o)
	t.Cleanup(func() {
		e.ctl.Close()
		fake.Close()
		_ = st.Close()
	})
	return e
}

func (e *ctlEnv) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *ctlEnv) next() int { e.seq++; return e.seq }

// ---- 内容夹具 ----

func (e *ctlEnv) project(slug string, wfs ...string) model.Project {
	e.t.Helper()
	p := model.Project{Slug: slug, Name: slug}
	e.must(e.db.Create(&p).Error)
	dir := "/work/" + slug
	e.must(e.db.Create(&model.ProjectDir{ProjectID: p.ID, HostName: "h1", ProjectDirectory: dir, AddedAt: time.Now()}).Error)
	for _, wf := range wfs {
		s := model.FeedbackSession{ID: fmt.Sprintf("anchor-%s-%d", slug, e.next()), WorkflowID: wf, HostName: "h1", ProjectDirectory: dir, Summary: "anchor", Status: "completed"}
		e.must(e.db.Create(&s).Error)
	}
	return p
}

func (e *ctlEnv) doc(wf string, pid uint, title, body string) model.ProjectDoc {
	e.t.Helper()
	n := e.next()
	d := model.ProjectDoc{
		WorkflowID: wf, Seq: n, Path: fmt.Sprintf("notes/doc-%d.md", n), Title: title, Body: body,
		Kind: "note", Status: "draft", Hash: "h", Rev: 1, ProjectID: pid, CreatedBy: "human", UpdatedBy: "human",
	}
	e.must(e.db.Create(&d).Error)
	return d
}

// editDoc 改文档正文（同时推进 rev 与 updated_at，让版本戳变化）。
func (e *ctlEnv) editDoc(id uint, body string) {
	e.t.Helper()
	e.must(e.db.Model(&model.ProjectDoc{}).Where("id = ?", id).Updates(map[string]any{
		"body": body, "rev": gorm.Expr("rev + 1"), "updated_at": time.Now().Add(time.Duration(e.next()) * time.Millisecond),
	}).Error)
}

func (e *ctlEnv) task(wf, board, title, desc string) model.WorkItem {
	e.t.Helper()
	w := model.WorkItem{WorkflowID: wf, BoardKey: board, Seq: e.next(), Title: title, Description: desc, Kind: "feature", State: "todo", CreatedBy: "human"}
	e.must(e.db.Create(&w).Error)
	return w
}

func (e *ctlEnv) confirm(wf, title, body string) model.ConfirmItem {
	e.t.Helper()
	c := model.ConfirmItem{
		WorkflowID: wf, Seq: e.next(), Kind: "decision", Title: title, Body: body,
		OptionsJSON: `[{"id":"a","label":"同意方案"},{"id":"b","label":"暂缓处理"}]`, Status: "pending", Risk: "L1", CreatedBy: "agent",
	}
	e.must(e.db.Create(&c).Error)
	return c
}

func (e *ctlEnv) session(wf, title, summary string) model.FeedbackSession {
	e.t.Helper()
	s := model.FeedbackSession{ID: fmt.Sprintf("sess-%08d", e.next()), WorkflowID: wf, Title: title, Summary: summary, Status: "completed"}
	e.must(e.db.Create(&s).Error)
	return s
}

func (e *ctlEnv) group(id, title, projectID string, members ...string) {
	e.t.Helper()
	e.must(e.db.Create(&model.Conversation{ID: id, Kind: model.ConversationKindGroup, Title: title, ProjectID: projectID, CreatedBy: "human"}).Error)
	for _, m := range members {
		e.must(e.db.Create(&model.ConversationMember{ConversationID: id, MemberKind: model.MemberKindWorkflow, MemberRef: m, JoinedAt: time.Now()}).Error)
	}
}

func (e *ctlEnv) chat(conv, sender, body string) {
	e.t.Helper()
	var maxSeq int64
	e.must(e.db.Model(&model.ChatMessage{}).Where("conversation_id = ?", conv).Select("COALESCE(MAX(seq),0)").Scan(&maxSeq).Error)
	m := model.ChatMessage{ConversationID: conv, Seq: maxSeq + 1, SenderKind: model.MemberKindWorkflow, SenderRef: sender, Kind: model.ChatKindText, Body: body}
	e.must(e.db.Create(&m).Error)
}

func uid(n uint) string { return strconv.FormatUint(uint64(n), 10) }

// filler 生成 n 个「各不相同、与概念词典无关」的汉字（按 seed 确定性生成）。
// 重复的填充文本在假嵌入里会相干叠加、把概念信号淹没，真实模型没有这个问题，所以测试里的长文本用它而不是重复句。
func filler(seed, n int) string {
	r := rand.New(rand.NewSource(int64(seed)*7919 + 13))
	out := make([]rune, 0, n)
	for len(out) < n {
		c := rune(0x4E00 + r.Intn(500))
		if c == '猫' || c == '狗' || c == '犬' {
			continue
		}
		out = append(out, c)
	}
	return string(out)
}

// ---- 控制器操作 ----

// enable 打开总开关并勾选项目（kinds 为 nil = 保持默认五类）。
func (e *ctlEnv) enable(kinds []string, projects ...uint) {
	e.t.Helper()
	if kinds != nil {
		if _, err := e.ctl.SetScope(e.ctx, &kinds, nil); err != nil {
			e.t.Fatal(err)
		}
	}
	if _, err := e.ctl.SetScope(e.ctx, nil, &projects); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.ctl.SetEnabled(e.ctx, true); err != nil {
		e.t.Fatal(err)
	}
}

func (e *ctlEnv) status(detail bool) *Status {
	e.t.Helper()
	st, err := e.ctl.Status(e.ctx, detail)
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

// waitCovered 等到范围内的内容全部追平（至少有一条），并保证返回的是一份自洽的快照。
//
// Status(detail) 是两次读库：先读条目统计（Entries / Skipped / Chunks 等），再「现算」覆盖情况，两次之间没有事务。
// 工作协程恰好在两次读之间写入时，会出现「覆盖已经满了、条目统计还是旧的」——比如 6 条都已追平，Skipped 却只有 3。
// 所以追平的判定要求连续两次读到同样的快照：第二次的条目统计读在第一次的「现算」之后，那时所有写入都已落库，
// 两次一致就说明条目统计不是旧的。（单核抢占下复现：8 个进程挤一个 CPU 跑 800 次，314 次读到旧统计；见 D-424。）
func (e *ctlEnv) waitCovered() *Status {
	e.t.Helper()
	var st *Status
	prev := ""
	waitFor(e.t, "范围内的内容全部追平", 20*time.Second, func() bool {
		cur := e.status(true)
		if cur.Eligible == 0 || cur.Covered != cur.Eligible {
			prev = ""
			return false
		}
		key := fmt.Sprint(cur.Eligible, cur.Covered, cur.Entries, cur.Skipped, cur.Failed, cur.StaleEntries, cur.Truncated, cur.Chunks)
		if key != prev {
			prev = key
			return false
		}
		st = cur
		return true
	})
	return st
}

func (e *ctlEnv) entries() map[string]map[string]model.EmbedEntry {
	e.t.Helper()
	m, err := e.st.SemanticEntries(e.ctx)
	e.must(err)
	return m
}

func (e *ctlEnv) entryCount() int {
	n := 0
	for _, m := range e.entries() {
		n += len(m)
	}
	return n
}

// sent 返回假服务收到过的全部文本拼成的一个字符串（用来断言「发过 / 没发过」）。
func (e *ctlEnv) sent() string { return strings.Join(e.fake.Inputs(), "\n") }

func (e *ctlEnv) query(q string, mut ...func(*QueryParams)) *QueryResult {
	e.t.Helper()
	p := QueryParams{Q: q, Limit: 10}
	for _, m := range mut {
		m(&p)
	}
	res, err := e.ctl.Query(e.ctx, p)
	if err != nil {
		e.t.Fatalf("Query(%q): %v", q, err)
	}
	return res
}

func hitRefs(res *QueryResult) []string {
	out := make([]string, 0, len(res.Hits))
	for _, h := range res.Hits {
		out = append(out, h.Kind+":"+h.Ref)
	}
	return out
}

func hasHit(res *QueryResult, kind, ref string) bool {
	for _, h := range res.Hits {
		if h.Kind == kind && h.Ref == ref {
			return true
		}
	}
	return false
}
