package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/semantic"
	"github.com/teacat99/RelayMesh/v2/internal/semantic/fakeembed"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// ctlAPIEnv 在 semEnv（真实装配的 Hub）之上接一台本机假嵌入服务和一个时间参数调快的语义控制器。
type ctlAPIEnv struct {
	*semEnv
	fake *fakeembed.Server
	ctl  *semantic.Controller
	seq  int
}

const ctlBody = "这是一段足够长的正文，用来确保内容不会因为太短而被判定为不嵌入，同时带有各自独有的标记："

func newCtlAPIEnv(t *testing.T) *ctlAPIEnv {
	t.Helper()
	e := newSemEnv(t)
	fake := fakeembed.New(fakeembed.Options{})
	t.Cleanup(fake.Close)
	ctl := semantic.NewController(semantic.Options{
		Store: e.st, Embed: e.srv.handler.semantic,
		ChunksPerMinute: 1_000_000, QueriesPerMinute: 1_000_000,
		ReconcileEvery: 50 * time.Millisecond, BatchPause: -1, BackoffMin: 10 * time.Millisecond, BackoffMax: 40 * time.Millisecond,
		Logf: func(string, ...any) {},
	})
	t.Cleanup(ctl.Close) // 先于假服务关闭，免得工作协程对着已关的服务报错
	e.srv.handler.semctl.Close()
	e.srv.handler.semctl = ctl
	env := &ctlAPIEnv{semEnv: e, fake: fake, ctl: ctl}
	res := e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{
		"base_url": fake.BaseURL(), "allow_private": true, "dimensions": 64, "model": "fake-model", "batch_size": 5,
	})
	if res.Code != http.StatusOK {
		t.Fatalf("配置假服务失败: %d %s", res.Code, res.Raw)
	}
	return env
}

func (e *ctlAPIEnv) next() int { e.seq++; return e.seq }

func (e *ctlAPIEnv) project(slug, wf string) model.Project {
	e.t.Helper()
	db := e.st.DB()
	p := model.Project{Slug: slug, Name: slug}
	if err := db.Create(&p).Error; err != nil {
		e.t.Fatal(err)
	}
	dir := "/work/" + slug
	if err := db.Create(&model.ProjectDir{ProjectID: p.ID, HostName: "h1", ProjectDirectory: dir, AddedAt: time.Now()}).Error; err != nil {
		e.t.Fatal(err)
	}
	s := model.FeedbackSession{ID: fmt.Sprintf("anchor-%s-%d", slug, e.next()), WorkflowID: wf, HostName: "h1", ProjectDirectory: dir, Summary: "anchor", Status: "completed"}
	if err := db.Create(&s).Error; err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *ctlAPIEnv) doc(wf string, pid uint, title, body string) model.ProjectDoc {
	e.t.Helper()
	n := e.next()
	d := model.ProjectDoc{
		WorkflowID: wf, Seq: n, Path: fmt.Sprintf("notes/doc-%d.md", n), Title: title, Body: body,
		Kind: "note", Status: "draft", Hash: "h", Rev: 1, ProjectID: pid, CreatedBy: "human", UpdatedBy: "human",
	}
	if err := e.st.DB().Create(&d).Error; err != nil {
		e.t.Fatal(err)
	}
	return d
}

func (e *ctlAPIEnv) status(detail bool) wiredResp {
	e.t.Helper()
	path := "/api/v1/search/semantic/status"
	if detail {
		path += "?detail=1"
	}
	res := e.call(http.MethodGet, path, nil)
	if res.Code != http.StatusOK {
		e.t.Fatalf("status: %d %s", res.Code, res.Raw)
	}
	return res
}

func (e *ctlAPIEnv) waitCovered() wiredResp {
	e.t.Helper()
	var res wiredResp
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		res = e.status(true)
		if el, _ := res.Body["eligible"].(float64); el > 0 && res.Body["covered"] == res.Body["eligible"] {
			return res
		}
		time.Sleep(15 * time.Millisecond)
	}
	e.t.Fatalf("等待追平超时: %s", res.Raw)
	return res
}

func (e *ctlAPIEnv) waitState(want string) wiredResp {
	e.t.Helper()
	var res wiredResp
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		res = e.status(false)
		if res.str("state") == want {
			return res
		}
		time.Sleep(15 * time.Millisecond)
	}
	e.t.Fatalf("等待状态 %s 超时: %s", want, res.Raw)
	return res
}

func (e *ctlAPIEnv) query(q string, extra ...string) wiredResp {
	e.t.Helper()
	v := url.Values{"q": {q}}
	for i := 0; i+1 < len(extra); i += 2 {
		v.Set(extra[i], extra[i+1])
	}
	return e.call(http.MethodGet, "/api/v1/search/semantic/query?"+v.Encode(), nil)
}

func hitIDs(res wiredResp) []string {
	var out []string
	hits, _ := res.Body["hits"].([]any)
	for _, h := range hits {
		m, _ := h.(map[string]any)
		out = append(out, fmt.Sprintf("%v:%v", m["kind"], m["ref"]))
	}
	return out
}

// 默认关闭：什么都没点过，就没有协程、没有外呼；状态如实说「已关闭」。
func TestSemanticCtlAPIDefaultsAreInert(t *testing.T) {
	e := newCtlAPIEnv(t)
	e.setKey(semCanary)
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "文档", ctlBody+"轿车保养")

	res := e.status(true)
	if res.str("state") != "off" || res.Body["enabled"] != false {
		t.Fatalf("默认应是关闭: %s", res.Raw)
	}
	kinds, _ := res.Body["all_kinds"].([]any)
	if len(kinds) != 6 || !strings.Contains(res.Raw, `"all_kinds":["doc","task","confirm","session","message","chat"]`) {
		t.Fatalf("应给出六类内容类型（含「用户追加」，#303 B）: %s", res.Raw)
	}
	// 评测脚本靠它判断服务端支不支持单次 min_score（旧版本会悄悄忽略这个参数）；关闭状态下也必须在。
	if caps, _ := res.Body["capabilities"].([]any); len(caps) != 1 || caps[0] != "query_min_score" {
		t.Fatalf("状态里应声明 query_min_score 能力: %s", res.Raw)
	}
	// 默认允许外发的是最初的五类；「用户追加」是后加的、更私人的一类，要用户自己在设置里勾选（#303 B，Q189）。
	if cur, _ := res.Body["kinds"].([]any); len(cur) != 5 || !strings.Contains(res.Raw, `"kinds":["doc","task","confirm","session","chat"]`) {
		t.Fatalf("默认允许的类型应是最初的五类（不含用户追加）: %s", res.Raw)
	}
	if ids, _ := res.Body["project_ids"].([]any); len(ids) != 0 {
		t.Fatalf("默认不勾选任何项目: %s", res.Raw)
	}
	projects, _ := res.Body["projects"].([]any)
	if len(projects) != 1 || sub(map[string]any{"p": projects[0]}, "p", "enabled") != false {
		t.Fatalf("详情里应列出项目且默认未勾选: %s", res.Raw)
	}
	if q := e.query("汽车维修"); q.Code != http.StatusOK || q.str("state") != "off" || len(hitIDs(q)) != 0 {
		t.Fatalf("关闭时查询应回 off: %d %s", q.Code, q.Raw)
	}
	time.Sleep(150 * time.Millisecond)
	if e.ctl.Running() || e.fake.Requests() != 0 {
		t.Fatalf("关闭时不该有协程或外呼: running=%v requests=%d", e.ctl.Running(), e.fake.Requests())
	}
}

func TestSemanticCtlAPIEnableRequiresAUsableKey(t *testing.T) {
	e := newCtlAPIEnv(t)
	res := e.call(http.MethodPut, "/api/v1/search/semantic/enabled", map[string]any{"enabled": true})
	if res.Code != http.StatusConflict || res.str("reason") != "not_ready" || !strings.Contains(res.str("error"), "API Key") {
		t.Fatalf("没有密钥时打开应 409: %d %s", res.Code, res.Raw)
	}
	if e.status(false).Body["enabled"] != false {
		t.Fatal("被拒绝的打开不该改动开关")
	}
	// 请求体的形状
	for _, tc := range []struct{ name, body string }{{"空", ``}, {"没给 enabled", `{}`}, {"未知字段", `{"enabled":true,"x":1}`}, {"类型不对", `{"enabled":"yes"}`}} {
		if r := e.rawCall(http.MethodPut, "/api/v1/search/semantic/enabled", tc.body); r.Code != http.StatusBadRequest {
			t.Errorf("%s 应 400: %d %s", tc.name, r.Code, r.Raw)
		}
	}
	e.setKey(semCanary)
	res = e.call(http.MethodPut, "/api/v1/search/semantic/enabled", map[string]any{"enabled": true})
	if res.Code != http.StatusOK || res.Body["enabled"] != true || res.str("state") != "no_project" {
		t.Fatalf("有密钥后可以打开，没勾项目时状态是 no_project: %d %s", res.Code, res.Raw)
	}
	if e.ctl.Running() || e.fake.Requests() != 0 {
		t.Fatal("没勾项目不该有协程或外呼")
	}
	res = e.call(http.MethodPut, "/api/v1/search/semantic/enabled", map[string]any{"enabled": false})
	if res.Code != http.StatusOK || res.str("state") != "off" {
		t.Fatalf("关闭: %d %s", res.Code, res.Raw)
	}
	if strings.Contains(res.Raw, "CANARY") {
		t.Fatal("响应里不该有密钥")
	}
}

// 「未完整嵌入的条目」明细（#276）：没勾选项目时是空的（数组不是 null、四个原因都在）；勾选后只列已勾选项目里的、
// 写明类型 / 标题 / 所属项目 / 原因；不缓存；响应里不会有未勾选项目的内容。访问控制（匿名 401、智能体令牌 403）由路由测试逐条覆盖。
func TestSemanticCtlAPIIncompleteList(t *testing.T) {
	e := newCtlAPIEnv(t)
	e.setKey(semCanary)

	res := e.call(http.MethodGet, "/api/v1/search/semantic/incomplete", nil)
	if res.Code != http.StatusOK || res.Body["total"] != float64(0) || res.Body["more"] != false {
		t.Fatalf("没勾选项目时明细应为空: %d %s", res.Code, res.Raw)
	}
	if !strings.Contains(res.Raw, `"items":[]`) {
		t.Fatalf("items 应是空数组而不是 null: %s", res.Raw)
	}
	counts, _ := res.Body["counts"].(map[string]any)
	for _, r := range []string{"truncated", "tail_rejected", "rejected", "too_short"} {
		if v, ok := counts[r]; !ok || v != float64(0) {
			t.Fatalf("counts 应带齐四个原因且都是 0，缺 %s: %s", r, res.Raw)
		}
	}
	if res.Body["entry_max_chunks"] != float64(semantic.EntryMaxChunks) || res.Body["min_runes"] != float64(semantic.DefaultParams.MinRunes) {
		t.Fatalf("应回带现行的单条上限与「太短」判定线: %s", res.Raw)
	}

	a := e.project("alpha", "wf-a")
	b := e.project("beta", "wf-b")
	e.doc("wf-a", a.ID, "完整的文档", ctlBody+"这一篇正常嵌入。")
	short := e.doc("wf-a", a.ID, "短", "太")
	e.doc("wf-b", b.ID, "乙项目的短文档 MARK-UNTICKED-B", "太")
	if r := e.call(http.MethodPut, "/api/v1/search/semantic/scope", map[string]any{"kinds": []string{"doc"}, "project_ids": []uint{a.ID}}); r.Code != http.StatusOK {
		t.Fatalf("勾选: %d %s", r.Code, r.Raw)
	}
	if r := e.call(http.MethodPut, "/api/v1/search/semantic/enabled", map[string]any{"enabled": true}); r.Code != http.StatusOK {
		t.Fatalf("打开: %d %s", r.Code, r.Raw)
	}
	e.waitCovered()

	res = e.call(http.MethodGet, "/api/v1/search/semantic/incomplete", nil)
	if res.Code != http.StatusOK || res.Body["total"] != float64(1) || res.Body["more"] != false {
		t.Fatalf("甲项目里只有一篇太短的文档: %d %s", res.Code, res.Raw)
	}
	if c, _ := res.Body["counts"].(map[string]any); c["too_short"] != float64(1) || c["truncated"] != float64(0) {
		t.Fatalf("按原因的条数不对: %s", res.Raw)
	}
	items, _ := res.Body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("应有 1 条: %s", res.Raw)
	}
	it, _ := items[0].(map[string]any)
	projects, _ := it["projects"].([]any)
	if it["kind"] != "doc" || it["ref"] != uid(short.ID) || it["title"] != "短" || it["reason"] != "too_short" || len(projects) != 1 || projects[0] != "alpha" {
		t.Fatalf("条目字段不对: %v", it)
	}
	for _, leak := range []string{"MARK-UNTICKED-B", "乙项目", "CANARY"} {
		if strings.Contains(res.Raw, leak) {
			t.Fatalf("响应里不该有 %q: %s", leak, res.Raw)
		}
	}

	// 明细是实时算的，不让浏览器 / 代理缓存
	req := httptest.NewRequest(http.MethodGet, "/api/v1/search/semantic/incomplete", nil)
	req.Header.Set("Authorization", "Bearer "+e.tok)
	w := httptest.NewRecorder()
	e.srv.Engine().ServeHTTP(w, req)
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control 应为 no-store，得到 %q", got)
	}

	// 取消勾选后立刻不再出现（向量与明细同步消失）
	if r := e.call(http.MethodPut, "/api/v1/search/semantic/scope", map[string]any{"project_ids": []uint{}}); r.Code != http.StatusOK {
		t.Fatalf("取消勾选: %d %s", r.Code, r.Raw)
	}
	res = e.call(http.MethodGet, "/api/v1/search/semantic/incomplete", nil)
	if res.Code != http.StatusOK || res.Body["total"] != float64(0) || !strings.Contains(res.Raw, `"items":[]`) {
		t.Fatalf("取消勾选后明细应为空: %d %s", res.Code, res.Raw)
	}
}

// 完整流程：保存密钥 → 勾选项目 → 打开 → 追平 → 用词法搜不到的说法搜到 → 取消勾选立刻删向量、不再外发。
func TestSemanticCtlAPIEndToEnd(t *testing.T) {
	logs := captureLogs(t)
	e := newCtlAPIEnv(t)
	e.setKey(semCanary)
	a := e.project("alpha", "wf-a")
	b := e.project("beta", "wf-b")
	car := e.doc("wf-a", a.ID, "轿车保养手册", ctlBody+"每五千公里要做一次轿车保养，更换机油和滤芯。")
	e.doc("wf-a", a.ID, "数据库备份说明", ctlBody+"每天夜里对数据库做一次备份，并复制到异地机房。")
	e.doc("wf-b", b.ID, "乙项目的轿车笔记", ctlBody+"乙项目没有勾选：轿车保养 MARK-UNTICKED-B")

	// 勾选范围：非法项目 → 400；合法 → 200 并回显新增
	if r := e.call(http.MethodPut, "/api/v1/search/semantic/scope", map[string]any{"project_ids": []uint{9999}}); r.Code != http.StatusBadRequest {
		t.Fatalf("不存在的项目应 400: %d %s", r.Code, r.Raw)
	}
	if r := e.call(http.MethodPut, "/api/v1/search/semantic/scope", map[string]any{"kinds": []string{"nope"}}); r.Code != http.StatusBadRequest {
		t.Fatalf("不认识的类型应 400: %d %s", r.Code, r.Raw)
	}
	if r := e.call(http.MethodPut, "/api/v1/search/semantic/scope", map[string]any{}); r.Code != http.StatusBadRequest {
		t.Fatalf("什么都没给应 400: %d %s", r.Code, r.Raw)
	}
	res := e.call(http.MethodPut, "/api/v1/search/semantic/scope", map[string]any{"kinds": []string{"doc"}, "project_ids": []uint{a.ID}})
	if res.Code != http.StatusOK || sub(res.Body, "scope", "added") == nil {
		t.Fatalf("勾选: %d %s", res.Code, res.Raw)
	}
	if e.ctl.Running() || e.fake.Requests() != 0 {
		t.Fatal("总开关没开之前不该有协程或外呼")
	}
	if r := e.call(http.MethodPut, "/api/v1/search/semantic/enabled", map[string]any{"enabled": true}); r.Code != http.StatusOK {
		t.Fatalf("打开: %d %s", r.Code, r.Raw)
	}
	st := e.waitCovered()
	if st.Body["eligible"] != float64(2) {
		t.Fatalf("甲项目的两篇文档应在范围内（乙没勾选）: %s", st.Raw)
	}

	// 外发的文本只来自勾选的项目
	sent := strings.Join(e.fake.Inputs(), "\n")
	if strings.Contains(sent, "MARK-UNTICKED-B") || !strings.Contains(sent, "轿车保养手册") {
		t.Fatalf("外发内容不对（不该有乙项目的、应有甲项目的）: %q", sent)
	}
	for _, a := range e.fake.Auths() {
		if a != "Bearer "+semCanary {
			t.Fatalf("鉴权头不对（密钥只应出现在 Authorization 里）: %q", a)
		}
	}

	// 查询：用词法完全搜不到的说法（汽车维修 ↔ 轿车保养）
	q := e.query("汽车维修")
	if q.Code != http.StatusOK || q.str("state") != "ok" {
		t.Fatalf("查询: %d %s", q.Code, q.Raw)
	}
	if ids := hitIDs(q); len(ids) != 1 || ids[0] != "doc:"+uid(car.ID) {
		t.Fatalf("应只命中轿车保养手册: %v", ids)
	}
	if q.Body["covered"] != float64(2) || q.Body["total"] != float64(2) {
		t.Fatalf("覆盖率应是 2/2: %s", q.Raw)
	}
	hit := q.Body["hits"].([]any)[0].(map[string]any)
	if hit["title"] != "轿车保养手册" || hit["score"] == nil || !strings.Contains(fmt.Sprint(hit["snippet"]), "轿车") {
		t.Fatalf("命中字段不对: %v", hit)
	}
	// min_score 只覆盖这一次的相似度下限（评测校准用）：取 -1（不设下限）能看到被默认下限挡掉的第二篇；调到接近 1 则一条都不剩
	all := e.query("汽车维修", "min_score", "-1")
	if all.Code != http.StatusOK || len(hitIDs(all)) != 2 || hitIDs(all)[0] != "doc:"+uid(car.ID) {
		t.Fatalf("min_score=-1 应看到范围内的两篇、轿车保养手册排第一: %d %v", all.Code, hitIDs(all))
	}
	allHits := all.Body["hits"].([]any)
	first, second := allHits[0].(map[string]any)["score"].(float64), allHits[1].(map[string]any)["score"].(float64)
	if second > first || second >= 0.5 || first < 0.5 {
		t.Fatalf("被默认下限（0.50）挡掉的那篇分数应低于 0.50 且排在后面，第一名应不低于 0.50: %v %v", first, second)
	}
	if r := e.query("汽车维修", "min_score", "0.999"); r.Code != http.StatusOK || len(hitIDs(r)) != 0 {
		t.Fatalf("min_score=0.999 不该有命中: %d %v", r.Code, hitIDs(r))
	}
	if r := e.query("汽车维修"); len(hitIDs(r)) != 1 {
		t.Fatalf("没有 min_score 时仍用默认下限（覆盖不能留在服务端）: %v", hitIDs(r))
	}
	// 词法检索对同一句话没有命中（这才是语义的价值）——这里只确认语义查询的范围参数
	if r := e.query("汽车维修", "project_id", fmt.Sprint(b.ID)); r.str("state") != "project_off" || len(hitIDs(r)) != 0 {
		t.Fatalf("没勾选的项目应回 project_off: %s", r.Raw)
	}
	if r := e.query("汽车维修", "project_id", fmt.Sprint(a.ID), "workflow_id", "wf-a"); r.Code != http.StatusBadRequest {
		t.Fatalf("project_id 与 workflow_id 同时给应 400: %d %s", r.Code, r.Raw)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"没有检索词", nil},
		{"项目编号无效", []string{"project_id", "abc"}},
		{"类型无效", []string{"kinds", "doc,nope"}},
		{"limit 无效", []string{"limit", "0"}},
		{"min_score 不是数字", []string{"min_score", "abc"}},
		{"min_score 太大", []string{"min_score", "1.5"}},
		{"min_score 太小", []string{"min_score", "-1.5"}},
		{"min_score 是 NaN", []string{"min_score", "NaN"}},
	} {
		path := "/api/v1/search/semantic/query"
		if tc.name != "没有检索词" {
			path += "?" + url.Values{"q": {"汽车维修"}, tc.args[0]: {tc.args[1]}}.Encode()
		}
		if r := e.call(http.MethodGet, path, nil); r.Code != http.StatusBadRequest {
			t.Errorf("%s 应 400: %d %s", tc.name, r.Code, r.Raw)
		}
	}
	if r := e.query(strings.Repeat("长", 301)); r.Code != http.StatusBadRequest {
		t.Fatalf("太长的检索词应 400: %d", r.Code)
	}

	// 取消勾选：响应返回之前向量就已删除，之后不再外发
	reqs := e.fake.Requests()
	res = e.call(http.MethodPut, "/api/v1/search/semantic/scope", map[string]any{"project_ids": []uint{}})
	if res.Code != http.StatusOK || sub(res.Body, "scope", "deleted_entries") == float64(0) {
		t.Fatalf("取消勾选应同步删掉向量: %d %s", res.Code, res.Raw)
	}
	entries, err := e.st.SemanticEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for kind, m := range entries {
		if len(m) != 0 {
			t.Fatalf("取消勾选之后库里不该有 %s 向量条目: %d", kind, len(m))
		}
	}
	if sub(res.Body, "status", "state") != "no_project" {
		t.Fatalf("没有项目时状态应是 no_project: %s", res.Raw)
	}
	if r := e.query("汽车维修"); r.str("state") != "no_project" || len(hitIDs(r)) != 0 {
		t.Fatalf("取消勾选之后查询不该有结果: %s", r.Raw)
	}
	time.Sleep(150 * time.Millisecond)
	if n := e.fake.Requests(); n != reqs {
		t.Fatalf("取消勾选之后不该再有外呼: %d → %d", reqs, n)
	}
	if out := logs.String(); strings.Contains(out, "CANARY") || strings.Contains(out, "汽车维修") || strings.Contains(out, "轿车保养") {
		t.Fatalf("日志里不该有密钥、查询词或内容:\n%s", out)
	}
}

func TestSemanticCtlAPIRunControls(t *testing.T) {
	e := newCtlAPIEnv(t)
	e.setKey(semCanary)
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "轿车保养手册", ctlBody+"轿车保养 MARK-RUN")
	e.call(http.MethodPut, "/api/v1/search/semantic/scope", map[string]any{"kinds": []string{"doc"}, "project_ids": []uint{p.ID}})
	e.call(http.MethodPut, "/api/v1/search/semantic/enabled", map[string]any{"enabled": true})
	e.waitCovered()

	// 暂停：协程退出、不再外呼、查询回 paused
	if r := e.call(http.MethodPost, "/api/v1/search/semantic/pause", nil); r.Code != http.StatusOK || r.str("state") != "paused" {
		t.Fatalf("暂停: %d %s", r.Code, r.Raw)
	}
	waitFor(t, "协程退出", func() bool { return !e.ctl.Running() })
	if q := e.query("汽车维修"); q.str("state") != "paused" {
		t.Fatalf("暂停时查询应回 paused: %s", q.Raw)
	}
	e.fake.Reset()
	if r := e.call(http.MethodPost, "/api/v1/search/semantic/resume", nil); r.Code != http.StatusOK || r.Body["paused"] != false {
		t.Fatalf("继续: %d %s", r.Code, r.Raw)
	}
	e.waitState("idle")
	if r := e.call(http.MethodPost, "/api/v1/search/semantic/rescan", nil); r.Code != http.StatusOK {
		t.Fatalf("立即检查: %d %s", r.Code, r.Raw)
	}
	if n := e.fake.Requests(); n != 0 {
		t.Fatalf("内容没变，继续与立即检查都不该重新外发: %d", n)
	}

	// 清除向量需要确认；确认后暂停、库空、勾选保留
	if r := e.call(http.MethodDelete, "/api/v1/search/semantic/vectors", nil); r.Code != http.StatusBadRequest {
		t.Fatalf("不带 confirm 应 400: %d %s", r.Code, r.Raw)
	}
	r := e.call(http.MethodDelete, "/api/v1/search/semantic/vectors?confirm=1", nil)
	if r.Code != http.StatusOK || sub(r.Body, "cleared", "entries") == float64(0) || sub(r.Body, "status", "state") != "paused" {
		t.Fatalf("清除: %d %s", r.Code, r.Raw)
	}
	if ids, _ := sub(r.Body, "status", "project_ids").([]any); len(ids) != 1 {
		t.Fatalf("清除不该动勾选: %s", r.Raw)
	}
	waitFor(t, "协程退出", func() bool { return !e.ctl.Running() })
	if q := e.query("汽车维修"); q.str("state") != "paused" {
		t.Fatalf("清除后查询应回 paused: %s", q.Raw)
	}

	// 重建：签名没变时没有可重建的东西；改了维度之后需要确认
	e.call(http.MethodPost, "/api/v1/search/semantic/resume", nil)
	e.waitCovered()
	if r := e.call(http.MethodPost, "/api/v1/search/semantic/rebuild", map[string]any{"confirm": true}); r.Code != http.StatusBadRequest {
		t.Fatalf("没有可重建的内容应 400: %d %s", r.Code, r.Raw)
	}
	if r := e.call(http.MethodPost, "/api/v1/search/semantic/rebuild", map[string]any{}); r.Code != http.StatusBadRequest {
		t.Fatalf("不带 confirm 应 400: %d %s", r.Code, r.Raw)
	}
	if r := e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{"dimensions": 32}); r.Code != http.StatusOK {
		t.Fatalf("改维度: %d %s", r.Code, r.Raw)
	}
	st := e.waitState("needs_rebuild")
	if st.Body["stale_entries"] == float64(0) {
		t.Fatalf("应有过期条目: %s", st.Raw)
	}
	e.fake.Reset()
	if q := e.query("汽车维修"); q.str("state") != "needs_rebuild" || e.fake.Requests() != 0 {
		t.Fatalf("签名变了之后查询应回 needs_rebuild 且不外发: %s", q.Raw)
	}
	r = e.call(http.MethodPost, "/api/v1/search/semantic/rebuild", map[string]any{"confirm": true})
	if r.Code != http.StatusOK || sub(r.Body, "rebuild", "dropped_entries") == float64(0) {
		t.Fatalf("重建: %d %s", r.Code, r.Raw)
	}
	st = e.waitCovered()
	if st.str("sig") != "fake-model|32" {
		t.Fatalf("重建后签名应是新的: %s", st.Raw)
	}
	if q := e.query("汽车维修"); q.str("state") != "ok" || len(hitIDs(q)) != 1 {
		t.Fatalf("重建后应能查到: %s", q.Raw)
	}
}

// 2a 的密钥与配置接口改动会通知控制器：清除密钥 → 协程停、不再外呼；重新保存 → 恢复。
func TestSemanticCtlAPIKeyAndConfigChangesReachTheController(t *testing.T) {
	e := newCtlAPIEnv(t)
	e.setKey(semCanary)
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "轿车保养手册", ctlBody+"轿车保养 MARK-KEY")
	e.call(http.MethodPut, "/api/v1/search/semantic/scope", map[string]any{"kinds": []string{"doc"}, "project_ids": []uint{p.ID}})
	e.call(http.MethodPut, "/api/v1/search/semantic/enabled", map[string]any{"enabled": true})
	e.waitCovered()
	if !e.ctl.Running() {
		t.Fatal("追平之后工作协程应仍在待命")
	}

	if r := e.call(http.MethodDelete, "/api/v1/search/semantic/key", nil); r.Code != http.StatusOK {
		t.Fatalf("清除密钥: %d %s", r.Code, r.Raw)
	}
	e.waitState("no_key")
	waitFor(t, "协程退出", func() bool { return !e.ctl.Running() })
	e.fake.Reset()
	time.Sleep(120 * time.Millisecond)
	if e.fake.Requests() != 0 {
		t.Fatal("没有密钥之后不该再外呼")
	}
	if q := e.query("汽车维修"); q.str("state") != "no_key" {
		t.Fatalf("没有密钥时查询应回 no_key: %s", q.Raw)
	}

	e.setKey(semCanary)
	waitFor(t, "保存密钥后协程恢复", func() bool { return e.ctl.Running() })
	e.waitCovered()
}

// 审计只记 ID、数量与布尔；日志里同样没有内容、查询词、密钥。
func TestSemanticCtlAPIAuditHasNoContent(t *testing.T) {
	logs := captureLogs(t)
	e := newCtlAPIEnv(t)
	e.setKey(semCanary)
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "机密标题ZZZ", ctlBody+"机密正文YYY 轿车保养")
	e.call(http.MethodPut, "/api/v1/search/semantic/scope", map[string]any{"kinds": []string{"doc", "task"}, "project_ids": []uint{p.ID}})
	e.call(http.MethodPut, "/api/v1/search/semantic/enabled", map[string]any{"enabled": true})
	e.waitCovered()
	e.query("机密查询XXX汽车维修")
	e.call(http.MethodPost, "/api/v1/search/semantic/pause", nil)
	e.call(http.MethodPost, "/api/v1/search/semantic/resume", nil)
	e.call(http.MethodPost, "/api/v1/search/semantic/rescan", nil)
	e.call(http.MethodDelete, "/api/v1/search/semantic/vectors?confirm=1", nil)

	want := map[string]int{
		model.AuditSearchSemanticEnable: 1, model.AuditSearchSemanticScope: 1, model.AuditSearchSemanticRun: 3, model.AuditSearchSemanticClear: 1,
	}
	for action, n := range want {
		events, err := e.st.ListAuditEvents(context.Background(), store.AuditFilter{Action: action})
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != n {
			t.Fatalf("%s 应有 %d 条审计，实际 %d", action, n, len(events))
		}
		for _, ev := range events {
			raw, _ := json.Marshal(ev)
			for _, bad := range []string{"CANARY", "机密", "ZZZ", "YYY", "XXX", "轿车", "汽车"} {
				if strings.Contains(string(raw), bad) {
					t.Fatalf("审计里不该出现 %q: %s", bad, raw)
				}
			}
			if ev.ActorKind != "human" || ev.ScopeKind != "search" {
				t.Fatalf("审计事件不对: %+v", ev)
			}
		}
	}
	events, _ := e.st.ListAuditEvents(context.Background(), store.AuditFilter{Action: model.AuditSearchSemanticScope})
	var d struct {
		Added   []uint   `json:"added"`
		Kinds   []string `json:"kinds"`
		Deleted int      `json:"deleted_entries"`
	}
	_ = json.Unmarshal([]byte(events[0].Detail), &d)
	if len(d.Added) != 1 || d.Added[0] != p.ID || strings.Join(d.Kinds, ",") != "doc,task" {
		t.Fatalf("范围审计应记项目 ID 与类型: %s", events[0].Detail)
	}
	if out := logs.String(); strings.Contains(out, "CANARY") || strings.Contains(out, "机密") || strings.Contains(out, "XXX") {
		t.Fatalf("日志里不该有密钥、内容或查询词:\n%s", out)
	}
}

// 重启恢复：持久化的设置在新进程里被 Notify 一下就接着跑；默认关闭时 Notify 什么都不启动。
func TestSemanticCtlRestartRestoresTheRun(t *testing.T) {
	e := newCtlAPIEnv(t)
	e.setKey(semCanary)
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "轿车保养手册", ctlBody+"轿车保养 MARK-RESTART")

	// 还没开：Notify 不起协程
	e.ctl.Notify()
	if e.ctl.Running() {
		t.Fatal("默认关闭时 Notify 不该启动协程")
	}
	e.call(http.MethodPut, "/api/v1/search/semantic/scope", map[string]any{"kinds": []string{"doc"}, "project_ids": []uint{p.ID}})
	e.call(http.MethodPut, "/api/v1/search/semantic/enabled", map[string]any{"enabled": true})
	e.waitCovered()

	// 模拟进程重启：关掉旧控制器，新控制器 Notify 之后接着跑（已追平，所以不再外发）
	e.ctl.Close()
	e.fake.Reset()
	c2 := semantic.NewController(semantic.Options{
		Store: e.st, Embed: e.srv.handler.semantic, ReconcileEvery: 50 * time.Millisecond, Logf: func(string, ...any) {},
	})
	defer c2.Close()
	e.srv.handler.semctl = c2
	c2.Notify()
	waitFor(t, "新控制器恢复运行", func() bool { return c2.Running() })
	time.Sleep(150 * time.Millisecond)
	if n := e.fake.Requests(); n != 0 {
		t.Fatalf("重启后内容没变，不该重新外发: %d", n)
	}
	if q := e.query("汽车维修"); q.str("state") != "ok" || len(hitIDs(q)) != 1 {
		t.Fatalf("重启后应能直接查询: %s", q.Raw)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

func uid(n uint) string { return fmt.Sprintf("%d", n) }
