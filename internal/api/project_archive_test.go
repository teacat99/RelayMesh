package api

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// #270：GET /api/v1/projects/:id/archive。登录边界、参数校验、zip 能被 Verify 核对、审计不含正文、
// 同一时刻只导一份、中途失败会中止连接、归档不被 gzip 二次压缩。

type archiveEnv struct {
	srv  *Server
	tok  string
	pid  int
	base string
}

func (e *archiveEnv) auth() []string { return []string{"Authorization", "Bearer " + e.tok} }

// do 直接对 engine 发请求并保留响应头（wiredCall 不暴露头）。
func (e *archiveEnv) do(path string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+e.tok)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	e.srv.Engine().ServeHTTP(w, req)
	return w
}

func newArchiveEnv(t *testing.T) *archiveEnv {
	t.Helper()
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	ctx := t.Context()
	call := func(m, p string, body any) wiredResp {
		return wiredCall(srv, m, p, body, "Authorization", "Bearer "+tok)
	}

	for _, wf := range []struct{ id, dir string }{{"wf-a", "/code/arch"}, {"wf-b", "/code/arch-feat"}} {
		if _, err := srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{SessionID: "s-" + wf.id, WorkflowID: wf.id, EnvHostName: "h", ProjectDirectory: wf.dir, Title: "会话 " + wf.id, Summary: "汇报 " + wf.id}); err != nil {
			t.Fatal(err)
		}
	}
	if res := call("POST", "/api/v1/workflows/wf-a/docs", map[string]any{"path": "design/x.md", "body": "# X\n归档正文标记"}); res.Code != http.StatusCreated {
		t.Fatalf("建文档: %d %s", res.Code, res.Raw)
	}
	res := call("POST", "/api/v1/projects", map[string]any{
		"name": "归档项目", "slug": "arch",
		"dirs": []map[string]any{{"host_name": "h", "project_directory": "/code/arch"}, {"host_name": "h", "project_directory": "/code/arch-feat"}},
	})
	if res.Code != http.StatusCreated {
		t.Fatalf("创建项目: %d %s", res.Code, res.Raw)
	}
	pid := int(res.Body["project"].(map[string]any)["id"].(float64))

	db := srv.store.DB()
	now := time.Now()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.Create(&model.Conversation{ID: "grp:arch0001", Kind: model.ConversationKindGroup, Title: "项目群", CreatedBy: "human", CreatedAt: now, UpdatedAt: now}).Error)
	for _, ref := range []string{"wf-a", "wf-b"} {
		must(db.Create(&model.ConversationMember{ConversationID: "grp:arch0001", MemberKind: model.MemberKindWorkflow, MemberRef: ref, Role: model.GroupRoleMember, JoinedAt: now, PushPolicy: model.PushMentions}).Error)
	}
	for seq := int64(1); seq <= 5; seq++ {
		must(db.Create(&model.ChatMessage{ConversationID: "grp:arch0001", Seq: seq, SenderKind: model.ChatSenderWorkflow, SenderRef: "wf-a", Kind: model.ChatKindText,
			Body: "群消息 " + strconv.Itoa(int(seq)), CreatedAt: now.Add(time.Duration(seq) * time.Second)}).Error)
	}
	must(db.Create(&model.WorkItem{WorkflowID: "wf-a", BoardKey: store.ProjectBoardKey(uint(pid)), Seq: 1, Title: "归档任务", Kind: "feature", State: "doing",
		Labels: model.StringArray{}, Refs: model.StringArray{}, CreatedBy: "human", CreatedAt: now, UpdatedAt: now}).Error)
	must(db.Create(&model.ConfirmItem{WorkflowID: "wf-a", Seq: 1, Kind: model.ConfirmKindAsk, Title: "归档确认", OptionsJSON: `[{"id":"a","label":"好"}]`,
		Risk: model.ConfirmRiskL1, Status: model.ConfirmStatusPending, CreatedBy: model.ConfirmCreatedByAgent, CreatedAt: now, UpdatedAt: now}).Error)
	if _, err := srv.store.QueueWorkflowFeedback(ctx, store.QueueFeedbackInput{WorkflowID: "wf-a", ResponseText: "用户追加一条"}); err != nil {
		t.Fatal(err)
	}
	return &archiveEnv{srv: srv, tok: tok, pid: pid, base: "/api/v1/projects/" + strconv.Itoa(pid) + "/archive"}
}

func (e *archiveEnv) audit(t *testing.T) []map[string]any {
	t.Helper()
	res := wiredCall(e.srv, "GET", "/api/v1/audit?project="+strconv.Itoa(e.pid)+"&action=project.export", nil, e.auth()...)
	if res.Code != http.StatusOK {
		t.Fatalf("读审计: %d %s", res.Code, res.Raw)
	}
	var out []map[string]any
	for _, it := range res.Body["items"].([]any) {
		out = append(out, it.(map[string]any))
	}
	return out
}

func zipFiles(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("不是有效的 zip: %v", err)
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[f.Name] = b
	}
	return out
}

func TestProjectArchiveRoute_AuthAndParameterBoundaries(t *testing.T) {
	e := newArchiveEnv(t)

	if res := wiredCall(e.srv, "GET", e.base, nil); res.Code != http.StatusUnauthorized {
		t.Fatalf("匿名应 401: %d", res.Code)
	}
	if res := wiredCall(e.srv, "GET", e.base, nil, "Authorization", "Bearer "+wiredMCPToken); res.Code != http.StatusForbidden {
		t.Fatalf("MCP 令牌应 403: %d %s", res.Code, res.Raw)
	}
	for path, want := range map[string]int{
		"/api/v1/projects/abc/archive":   http.StatusBadRequest,
		"/api/v1/projects/99999/archive": http.StatusNotFound,
		e.base + "?after_seq=-1":         http.StatusBadRequest,
		e.base + "?after_seq=abc":        http.StatusBadRequest,
		e.base + "?after_seq=3":          http.StatusBadRequest, // seq 是每个群各自的序号：续导必须用 group 指明是哪个群
		e.base + "?group=grp:nope0000":   http.StatusBadRequest,
	} {
		w := e.do(path)
		if w.Code != want {
			t.Errorf("%s 应 %d，得到 %d %s", path, want, w.Code, w.Body.String())
		}
		if strings.HasPrefix(w.Header().Get("Content-Type"), "application/zip") {
			t.Errorf("%s 出错时不能返回 zip", path)
		}
	}
	if w := e.do(e.base + "?group=grp:nope0000"); !strings.Contains(w.Body.String(), "grp:nope0000") {
		t.Errorf("未知群的错误要点名是哪个群: %s", w.Body.String())
	}
	if got := e.audit(t); len(got) != 0 {
		t.Fatalf("被拒绝的请求不应留下导出审计: %v", got)
	}
}

func TestProjectArchiveRoute_ExportsVerifiableZipAndAudits(t *testing.T) {
	e := newArchiveEnv(t)

	// 带 gzip 的浏览器请求：归档本身已压缩，不能再被 gzip 中间件套一层。
	w := e.do(e.base, "Accept-Encoding", "gzip")
	if w.Code != http.StatusOK {
		t.Fatalf("导出: %d %s", w.Code, w.Body.String())
	}
	if ce := w.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("归档不应被 gzip 二次压缩，Content-Encoding = %q", ce)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	cd := w.Header().Get("Content-Disposition")
	if !strings.HasPrefix(cd, `attachment; filename="relaymesh-archive-arch-`) || !strings.HasSuffix(cd, `.zip"`) || strings.Contains(cd, "after") {
		t.Fatalf("Content-Disposition = %q", cd)
	}

	data := w.Body.Bytes()
	m, problems := archive.Verify(bytes.NewReader(data), int64(len(data)))
	if len(problems) != 0 || m == nil {
		t.Fatalf("导出的包没通过核对: %v", problems)
	}
	if m.Project.Slug != "arch" || m.HubVersion != e.srv.handler.cfg.Version {
		t.Fatalf("清单里的项目 / 版本不对: %+v %q", m.Project, m.HubVersion)
	}
	want := archive.Counts{Workflows: 2, Groups: 1, GroupMessages: 5, Tasks: 1, Confirms: 1, Inbox: 1, Sessions: 2, Docs: 1}
	if m.Counts != want {
		t.Fatalf("数量不对:\n got %+v\nwant %+v", m.Counts, want)
	}
	// 这篇文档是项目建立之前写在 wf-a 名下的，还没做「迁移」：它不在项目知识库里，但不能在归档里消失。
	files := zipFiles(t, data)
	if !bytes.Contains(files["docs/_unmigrated/wf-a/design/x.md"], []byte("归档正文标记")) {
		t.Fatalf("未迁移的文档应在 docs/_unmigrated/<工作流>/ 下: %v", keysOf(files))
	}
	if !bytes.Contains(files["docs/INDEX.md"], []byte("_unmigrated/wf-a/design/x.md")) {
		t.Fatalf("目录里应列出未迁移的文档: %s", files["docs/INDEX.md"])
	}

	// 审计：记了范围与数量，不含正文。
	events := e.audit(t)
	if len(events) != 1 {
		t.Fatalf("应有 1 条导出审计: %v", events)
	}
	ev := events[0]
	var detail map[string]any
	if err := json.Unmarshal([]byte(ev["detail"].(string)), &detail); err != nil {
		t.Fatalf("detail 不是 JSON: %v", err)
	}
	if detail["complete"] != true || int64(detail["bytes"].(float64)) != int64(len(data)) {
		t.Fatalf("审计里的完成标记 / 字节数不对: %v（包 %d 字节）", detail, len(data))
	}
	raw, _ := json.Marshal(ev)
	for _, leak := range []string{"归档正文标记", "群消息 1", "用户追加一条", "归档任务", "汇报 wf-a"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("审计里不能有正文 %q: %s", leak, raw)
		}
	}
}

func TestProjectArchiveRoute_IncrementalAndGroupFilter(t *testing.T) {
	e := newArchiveEnv(t)

	w := e.do(e.base + "?after_seq=3&group=grp:arch0001")
	if w.Code != http.StatusOK {
		t.Fatalf("续导: %d %s", w.Code, w.Body.String())
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.Contains(cd, "-after3.zip") {
		t.Fatalf("续导的文件名应带 after 序号: %q", cd)
	}
	m, problems := archive.Verify(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if len(problems) != 0 || m == nil {
		t.Fatalf("续导的包没通过核对: %v", problems)
	}
	if m.Counts.GroupMessages != 2 || m.Scope.AfterSeq != 3 || len(m.Scope.Groups) != 1 {
		t.Fatalf("续导应只有 4、5 两条消息: %+v %+v", m.Counts, m.Scope)
	}
}

// 慢客户端：第一个导出卡在写出上，第二个请求必须立刻得到 429；放行后第一个正常结束，之后又能导出。
type blockingWriter struct {
	hdr     http.Header
	started chan struct{}
	release chan struct{}
	once    bool
	buf     bytes.Buffer
	code    int
}

func (b *blockingWriter) Header() http.Header { return b.hdr }
func (b *blockingWriter) WriteHeader(c int)   { b.code = c }
func (b *blockingWriter) Write(p []byte) (int, error) {
	if !b.once {
		b.once = true
		close(b.started)
		<-b.release
	}
	return b.buf.Write(p)
}

func TestProjectArchiveRoute_OnlyOneExportAtATime(t *testing.T) {
	e := newArchiveEnv(t)
	bw := &blockingWriter{hdr: http.Header{}, started: make(chan struct{}), release: make(chan struct{})}
	req := httptest.NewRequest(http.MethodGet, e.base, nil)
	req.Header.Set("Authorization", "Bearer "+e.tok)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.srv.Engine().ServeHTTP(bw, req)
	}()
	select {
	case <-bw.started:
	case <-time.After(10 * time.Second):
		t.Fatal("第一个导出没有开始写出")
	}

	w := e.do(e.base)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("已有导出在进行时应 429 并给 Retry-After: %d %v", w.Code, w.Header())
	}

	close(bw.release)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("第一个导出没有结束")
	}
	if m, problems := archive.Verify(bytes.NewReader(bw.buf.Bytes()), int64(bw.buf.Len())); len(problems) != 0 || m == nil {
		t.Fatalf("被卡住的那个导出放行后应是完整的包: %v", problems)
	}
	if w := e.do(e.base); w.Code != http.StatusOK {
		t.Fatalf("前一个结束后应能再导出: %d", w.Code)
	}
}

// blockAfterWriter 在累计写出超过 after 字节之后的第一次 Write 上卡住（模拟一个收得很慢的客户端）：
// 导出因此停在「已经读过一部分、后面还要接着读」的位置，而不是一开头。
type blockAfterWriter struct {
	hdr     http.Header
	after   int
	started chan struct{}
	release chan struct{}
	atBlock int // 卡住那一刻已经收到的字节数
	blocked bool
	buf     bytes.Buffer
}

func (b *blockAfterWriter) Header() http.Header { return b.hdr }
func (b *blockAfterWriter) WriteHeader(int)     {}
func (b *blockAfterWriter) Write(p []byte) (int, error) {
	if !b.blocked && b.buf.Len() >= b.after {
		b.blocked = true
		b.atBlock = b.buf.Len()
		close(b.started)
		<-b.release
	}
	return b.buf.Write(p)
}

// 库只有一个连接：导出在把一块数据写给慢客户端的时候，绝不能占着这个连接，否则整个 Hub 的其它请求都会排在它后面
// （一个收得慢的下载就能让全站卡住）。读库是按页读完即放、写出在两页之间进行，这条不变量靠这个测试守住。
func TestProjectArchiveRoute_SlowClientDoesNotStarveOtherRequests(t *testing.T) {
	if store.FileDBHarness {
		t.Skip("rmfiledb 模式下纯读请求走只读连接组，不会再被占住的写连接挡住，这个对照实验的前提不成立；默认模式的运行覆盖它")
	}
	e := newArchiveEnv(t)
	db := e.srv.store.DB()

	// 造足够多、压不扁的群消息，让导出在中途就写满缓冲、卡在写出上，而不是读完才写。
	msgs := make([]model.ChatMessage, 0, 3000)
	base := time.Now()
	for i := 6; i < 3006; i++ {
		var sb strings.Builder
		for k := 0; k < 6; k++ {
			sum := sha256.Sum256([]byte(strconv.Itoa(i) + "-" + strconv.Itoa(k)))
			sb.WriteString(hex.EncodeToString(sum[:]))
		}
		msgs = append(msgs, model.ChatMessage{ConversationID: "grp:arch0001", Seq: int64(i), SenderKind: model.ChatSenderWorkflow, SenderRef: "wf-a",
			Kind: model.ChatKindText, Body: sb.String(), CreatedAt: base.Add(time.Duration(i) * time.Second)})
	}
	if err := db.CreateInBatches(msgs, 500).Error; err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if got := sqlDB.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("测试环境的库应与线上一样是单连接，得到 %d", got)
	}
	// 探针：一个要走数据库的普通请求。
	probe := func() <-chan int {
		out := make(chan int, 1)
		go func() { out <- e.do("/api/v1/projects/" + strconv.Itoa(e.pid)).Code }()
		return out
	}

	// 对照：把唯一的连接占住，探针必须被挡住——证明这个探针确实会被「占着连接」拦下，下面的断言才有牙齿。
	conn, err := sqlDB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	held := probe()
	select {
	case code := <-held:
		_ = conn.Close()
		t.Fatalf("对照失败：连接被占住时探针请求竟然返回了 %d——探针没有走数据库，下面的断言没有意义", code)
	case <-time.After(500 * time.Millisecond):
	}
	_ = conn.Close()
	select {
	case code := <-held:
		if code != http.StatusOK {
			t.Fatalf("放开连接后探针请求应成功，得到 %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("放开连接后探针请求仍没有返回")
	}

	// 正式：一个慢客户端把导出卡在写出上，别的请求必须照常得到响应。
	bw := &blockAfterWriter{hdr: http.Header{}, after: 64 << 10, started: make(chan struct{}), release: make(chan struct{})}
	req := httptest.NewRequest(http.MethodGet, e.base, nil)
	req.Header.Set("Authorization", "Bearer "+e.tok)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.srv.Engine().ServeHTTP(bw, req)
	}()
	select {
	case <-bw.started:
	case <-time.After(30 * time.Second):
		t.Fatal("导出没有写到 64 KB（测试数据不够大？）")
	}
	atBlock := bw.atBlock

	select {
	case code := <-probe():
		if code != http.StatusOK {
			t.Fatalf("慢客户端卡住导出时，别的请求应照常成功，得到 %d", code)
		}
	case <-time.After(5 * time.Second):
		close(bw.release) // 别把导出的 goroutine 留在后台
		t.Fatal("慢客户端卡住导出时，别的请求被挡住了：导出在写出期间占着数据库连接")
	}

	close(bw.release)
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("放行之后导出没有结束")
	}
	m, problems := archive.Verify(bytes.NewReader(bw.buf.Bytes()), int64(bw.buf.Len()))
	if len(problems) != 0 || m == nil {
		t.Fatalf("卡住过的导出放行后应是完整的包: %v", problems)
	}
	if m.Counts.GroupMessages != 3005 {
		t.Fatalf("群消息应是 5 + 3000 条，得到 %d", m.Counts.GroupMessages)
	}
	if bw.buf.Len() <= atBlock*2 {
		t.Fatalf("导出应是卡在中途（卡住时只收到 %d 字节，最终 %d 字节）", atBlock, bw.buf.Len())
	}
}

// 写给客户端失败（连接断了）：不能把半截 zip 当成功结束；必须中止连接，审计记下未完成，闸要放开。
type failingWriter struct {
	hdr   http.Header
	after int
	n     int
}

func (f *failingWriter) Header() http.Header { return f.hdr }
func (f *failingWriter) WriteHeader(int)     {}
func (f *failingWriter) Write(p []byte) (int, error) {
	if f.n >= f.after {
		return 0, errors.New("broken pipe")
	}
	f.n += len(p)
	return len(p), nil
}

func TestProjectArchiveRoute_MidStreamFailureAbortsConnectionAndAudits(t *testing.T) {
	e := newArchiveEnv(t)
	fw := &failingWriter{hdr: http.Header{}, after: 1}
	req := httptest.NewRequest(http.MethodGet, e.base, nil)
	req.Header.Set("Authorization", "Bearer "+e.tok)

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		e.srv.Engine().ServeHTTP(fw, req)
	}()
	if recovered != http.ErrAbortHandler {
		t.Fatalf("写失败应以 http.ErrAbortHandler 中止连接，得到 %v", recovered)
	}

	events := e.audit(t)
	if len(events) != 1 {
		t.Fatalf("失败的导出也要留一条审计: %v", events)
	}
	var detail map[string]any
	_ = json.Unmarshal([]byte(events[0]["detail"].(string)), &detail)
	if detail["complete"] != false || detail["error"] == nil || detail["error"] == "" {
		t.Fatalf("审计应标明未完成并带错误: %v", detail)
	}
	if w := e.do(e.base); w.Code != http.StatusOK {
		t.Fatalf("失败之后闸必须放开，应能再导出: %d", w.Code)
	}
}

func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// 项目页的「迁移」做完之后，文档属于项目：放在 docs/ 根下（项目内路径），不再有 _unmigrated。
func TestProjectArchiveRoute_MigratedDocsLiveUnderDocsRoot(t *testing.T) {
	e := newArchiveEnv(t)
	base := "/api/v1/projects/" + strconv.Itoa(e.pid)
	rep := wiredCall(e.srv, "GET", base+"/migration", nil, e.auth()...)
	hash, _ := rep.Body["report"].(map[string]any)["hash"].(string)
	if rep.Code != http.StatusOK || hash == "" {
		t.Fatalf("迁移预演: %d %s", rep.Code, rep.Raw)
	}
	if r := wiredCall(e.srv, "POST", base+"/migration", map[string]any{"hash": hash}, e.auth()...); r.Code != http.StatusOK {
		t.Fatalf("确认迁移: %d %s", r.Code, r.Raw)
	}

	w := e.do(e.base)
	if w.Code != http.StatusOK {
		t.Fatalf("导出: %d", w.Code)
	}
	data := w.Body.Bytes()
	if m, problems := archive.Verify(bytes.NewReader(data), int64(len(data))); len(problems) != 0 || m == nil || m.Counts.Docs != 1 {
		t.Fatalf("包不对: %v %+v", problems, m)
	}
	files := zipFiles(t, data)
	if !bytes.Contains(files["docs/design/x.md"], []byte("归档正文标记")) {
		t.Fatalf("迁移后文档应在 docs/design/x.md: %v", keysOf(files))
	}
	for name := range files {
		if strings.Contains(name, "_unmigrated") {
			t.Fatalf("迁移完成后不应再有 _unmigrated: %s", name)
		}
	}
}
