package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/semantic"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// MCP search 工具（#274）的测试：参数、范围（只查自己的项目）、两个智能体开关、限流、语义伪造器、逐条权限判定、审计不含查询词。

const searchProbe = "zyxquasar"

// fakeSemantic 是语义检索的伪造器：记录每次调用的参数，返回预设的结果。
type fakeSemantic struct {
	mu    sync.Mutex
	calls []semantic.QueryParams
	res   *semantic.QueryResult
	err   error
}

func (f *fakeSemantic) Query(_ context.Context, p semantic.QueryParams) (*semantic.QueryResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, p)
	if f.err != nil {
		return nil, f.err
	}
	if f.res == nil {
		return &semantic.QueryResult{State: semantic.StateOK, Hits: []semantic.QueryHit{}}, nil
	}
	return f.res, nil
}

func (f *fakeSemantic) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type searchWorld struct {
	t   *testing.T
	srv *Server
	st  *store.Store
	ctx context.Context

	pP, pQ                *model.Project
	docA, docB, docQ      *model.ProjectDoc
	sessB                 *model.FeedbackSession
	taskSeqP, taskSeqQ    int
	confirmSeqP           int
	cred                  *CredentialContext
	fake                  *fakeSemantic
	idA, idB, idX, idFree uint
}

func newSearchWorld(t *testing.T) *searchWorld {
	t.Helper()
	srv := setupTestMCPServer(t)
	st := srv.store
	ctx := context.Background()
	w := &searchWorld{t: t, srv: srv, st: st, ctx: ctx}
	w.cred = &CredentialContext{CredentialID: 11, CredentialName: "测试令牌", Source: "db_credential", Permissions: model.AllPermissions(), HostName: "h"}

	for _, d := range []struct{ id, dir string }{{"wf-a", "/code/a"}, {"wf-b", "/code/b"}, {"wf-x", "/code/x"}, {"wf-free", "/code/free"}} {
		if _, err := st.CreateFeedbackSession(ctx, store.CreateSessionInput{SessionID: "s-" + d.id, WorkflowID: d.id, EnvHostName: "h", ProjectDirectory: d.dir, Title: "t-" + d.id, Summary: "会话摘要 " + d.id}); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if w.pP, err = st.CreateProject(ctx, store.ProjectInput{Name: "项目 P", Slug: "p"}); err != nil {
		t.Fatal(err)
	}
	if w.pQ, err = st.CreateProject(ctx, store.ProjectInput{Name: "项目 Q", Slug: "q"}); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		p   *model.Project
		dir string
	}{{w.pP, "/code/a"}, {w.pP, "/code/b"}, {w.pQ, "/code/x"}} {
		if _, err := st.AddProjectDir(ctx, x.p.ID, "h", x.dir, ""); err != nil {
			t.Fatal(err)
		}
	}
	doc := func(wf, path, title, body string) *model.ProjectDoc {
		r, err := st.CreateProjectDoc(ctx, store.ProjectDocInput{WorkflowID: wf, Path: path, Title: title, Body: body}, store.DocActor{})
		if err != nil {
			t.Fatal(err)
		}
		return r.Doc
	}
	w.docA = doc("wf-a", "design/alpha.md", "Alpha 设计", "本文讨论 "+searchProbe+" 的落地方案，包含限流与降级。")
	w.docB = doc("wf-b", "notes/beta.md", "Beta 笔记", "另一篇笔记，只在这里提到 "+searchProbe+" 一次。")
	w.docQ = doc("wf-x", "design/gamma.md", "Gamma（Q 项目）", "Q 项目自己的 "+searchProbe+" 文档，P 项目不该看到。")

	w.taskSeqP = w.mustTask("wf-a", "实现 "+searchProbe+" 网关", "任务描述里也有 "+searchProbe)
	w.taskSeqQ = w.mustTask("wf-x", "Q 的 "+searchProbe+" 任务", "Q 项目的任务")

	txt, isErr := callToolRaw(t, srv, "async_ask", map[string]any{
		"workflow_id": "wf-b", "title": "是否采用 " + searchProbe + " 方案", "body": "背景：" + searchProbe + " 的取舍",
		"options": []map[string]any{{"label": "采用"}, {"label": "暂缓"}},
	})
	if isErr {
		t.Fatalf("async_ask 失败: %s", txt)
	}
	var ask struct {
		Ref string `json:"ref"`
		Seq int    `json:"seq"`
	}
	_ = json.Unmarshal([]byte(txt), &ask)
	if n, err := strconv.Atoi(strings.TrimPrefix(ask.Ref, "Q")); err == nil {
		w.confirmSeqP = n
	} else if ask.Seq > 0 {
		w.confirmSeqP = ask.Seq
	} else {
		t.Fatalf("没能读出确认项编号: %s", txt)
	}

	if w.sessB, err = st.CreateFeedbackSession(ctx, store.CreateSessionInput{SessionID: "s-b-hit", WorkflowID: "wf-b", EnvHostName: "h", ProjectDirectory: "/code/b", Title: "检索讨论", Summary: "会话里提到 " + searchProbe + " 的结论"}); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *searchWorld) mustTask(wf, title, desc string) int {
	w.t.Helper()
	txt, isErr := callToolRaw(w.t, w.srv, "workflow_context", map[string]any{"action": "task_create", "workflow_id": wf, "title": title, "description": desc})
	if isErr {
		w.t.Fatalf("task_create 失败: %s", txt)
	}
	var out struct {
		TaskID int `json:"task_id"`
		Task   struct {
			TaskID int `json:"task_id"`
		} `json:"task"`
	}
	_ = json.Unmarshal([]byte(txt), &out)
	if out.TaskID == 0 {
		out.TaskID = out.Task.TaskID
	}
	if out.TaskID == 0 {
		w.t.Fatalf("没能读出任务编号: %s", txt)
	}
	return out.TaskID
}

// useFake 接入语义伪造器。
func (w *searchWorld) useFake(res *semantic.QueryResult) *fakeSemantic {
	w.t.Helper()
	w.fake = &fakeSemantic{res: res}
	w.srv.SetSemanticQuerier(w.fake)
	return w.fake
}

func (w *searchWorld) setAccess(keyword, sem bool) {
	w.t.Helper()
	if _, err := w.st.SetAgentSearchAccess(w.ctx, &keyword, &sem); err != nil {
		w.t.Fatal(err)
	}
}

func (w *searchWorld) setACL(p *model.Project, mode string) {
	w.t.Helper()
	if _, err := w.st.UpdateProject(w.ctx, p.ID, store.ProjectPatch{ACLMode: &mode}); err != nil {
		w.t.Fatal(err)
	}
}

// call 以默认令牌调用 search，返回解析后的 JSON 与是否工具错误。
func (w *searchWorld) call(args map[string]any) (map[string]any, bool) {
	w.t.Helper()
	return w.callAs(w.cred, args)
}

func (w *searchWorld) callAs(cred *CredentialContext, args map[string]any) (map[string]any, bool) {
	w.t.Helper()
	raw, _ := json.Marshal(args)
	res, isErr, err := w.srv.dispatchTool(w.ctx, cred, "search", raw)
	if err != nil {
		w.t.Fatalf("dispatchTool 返回错误: %v", err)
	}
	var b []byte
	if tr, ok := res.(toolCallResult); ok {
		b = []byte(tr.Content[0].Text)
	} else {
		b, _ = json.Marshal(res)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		w.t.Fatalf("结果不是 JSON: %v %s", err, b)
	}
	return out, isErr
}

func searchHitsOf(out map[string]any) []map[string]any {
	var res []map[string]any
	list, _ := out["hits"].([]any)
	for _, h := range list {
		m, _ := h.(map[string]any)
		res = append(res, m)
	}
	return res
}

func searchKindCounts(out map[string]any) map[string]int {
	m := map[string]int{}
	for _, h := range searchHitsOf(out) {
		m[fmt.Sprint(h["kind"])]++
	}
	return m
}

func searchErrCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	return fmt.Sprint(e["code"])
}

func searchNotes(out map[string]any) string {
	var parts []string
	list, _ := out["notes"].([]any)
	for _, n := range list {
		parts = append(parts, fmt.Sprint(n))
	}
	return strings.Join(parts, "\n")
}

// ---- 工具可见性与参数 ----

func TestSearchToolVisibilityFollowsGovernanceTier(t *testing.T) {
	has := func(perms model.Permissions) bool {
		for _, d := range GetToolDefinitionsForPermissions(perms) {
			if d.Name == "search" {
				return true
			}
		}
		return false
	}
	if !has(model.Permissions{Feedback: true}) || !has(model.Permissions{Sessions: true}) || !has(model.AllPermissions()) {
		t.Fatalf("能发反馈或看会话的凭据应能看到 search")
	}
	for name, p := range map[string]model.Permissions{
		"仅执行进度": {Execute: true}, "仅终端": {Terminal: true}, "仅归档": {Archive: true}, "仅系统信息": {SystemInfo: true}, "仅预设": {Launcher: true},
	} {
		if has(p) {
			t.Fatalf("%s 的令牌不该看到 search", name)
		}
	}
	var def ToolDefinition
	for _, d := range GetToolDefinitionsForPermissions(model.Permissions{Feedback: true}) {
		if d.Name == "search" {
			def = d
		}
	}
	var schema struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(def.InputSchema, &schema); err != nil {
		t.Fatalf("schema 不是合法 JSON: %v", err)
	}
	if len(schema.Required) != 2 || schema.Required[0] != "query" || schema.Required[1] != "workflow_id" {
		t.Fatalf("required 应是 query 与 workflow_id: %v", schema.Required)
	}
	for _, p := range []string{"query", "workflow_id", "mode", "kinds", "limit", "project_directory", "host_name"} {
		if _, ok := schema.Properties[p]; !ok {
			t.Fatalf("schema 缺少参数 %s", p)
		}
	}
	if len([]rune(def.Description)) > 4200 {
		t.Fatalf("工具描述太长（%d 字），每次对话都要带着它", len([]rune(def.Description)))
	}
}

func TestSearchParseArgsTable(t *testing.T) {
	all := model.AllPermissions()
	noSessions := model.Permissions{Feedback: true}
	long := strings.Repeat("字", agentSearchMaxQueryRunes+1)
	type tc struct {
		name  string
		args  string
		perms model.Permissions
		code  string // 期望的错误码；空 = 成功
		check func(t *testing.T, r *agentSearchReq)
	}
	for _, c := range []tc{
		{name: "缺 query", args: `{"workflow_id":"w"}`, perms: all, code: "invalid_input"},
		{name: "query 只有空白", args: `{"query":"   ","workflow_id":"w"}`, perms: all, code: "invalid_input"},
		{name: "query 超长", args: `{"query":"` + long + `","workflow_id":"w"}`, perms: all, code: "invalid_input"},
		{name: "query 恰好 300 字", args: `{"query":"` + strings.Repeat("字", agentSearchMaxQueryRunes) + `","workflow_id":"w"}`, perms: all},
		{name: "缺 workflow_id", args: `{"query":"q"}`, perms: all, code: "invalid_input"},
		{name: "未知 mode", args: `{"query":"q","workflow_id":"w","mode":"fuzzy"}`, perms: all, code: "invalid_input"},
		{name: "JSON 坏了", args: `{"query":`, perms: all, code: "invalid_input"},
		{name: "kinds 含群聊", args: `{"query":"q","workflow_id":"w","kinds":["chat"]}`, perms: all, code: "invalid_input"},
		{name: "kinds 未知", args: `{"query":"q","workflow_id":"w","kinds":["doc","wiki"]}`, perms: all, code: "invalid_input"},
		{name: "无 Sessions 位不能点名 session", args: `{"query":"q","workflow_id":"w","kinds":["session"]}`, perms: noSessions, code: "invalid_input"},
		{name: "默认值", args: `{"query":" q ","workflow_id":" w "}`, perms: all, check: func(t *testing.T, r *agentSearchReq) {
			if r.Query != "q" || r.WorkflowID != "w" || r.Mode != agentSearchModeKeyword || r.Limit != agentSearchDefaultLimit || !r.KindsDefaulted {
				t.Fatalf("默认值不对: %+v", r)
			}
			if strings.Join(r.Kinds, ",") != "doc,task,confirm,session,message" {
				t.Fatalf("默认应含全部五类（含用户追加）: %v", r.Kinds)
			}
		}},
		{name: "默认类型按令牌权限收窄", args: `{"query":"q","workflow_id":"w"}`, perms: noSessions, check: func(t *testing.T, r *agentSearchReq) {
			if strings.Join(r.Kinds, ",") != "doc,task,confirm" || !r.KindsDefaulted {
				t.Fatalf("无 Sessions 位时默认不含 session 与 message: %v", r.Kinds)
			}
		}},
		{name: "无 Sessions 位不能点名 message", args: `{"query":"q","workflow_id":"w","kinds":["message"]}`, perms: noSessions, code: "invalid_input"},
		{name: "可以只搜用户追加", args: `{"query":"q","workflow_id":"w","kinds":["MESSAGE"]}`, perms: all, check: func(t *testing.T, r *agentSearchReq) {
			if strings.Join(r.Kinds, ",") != "message" || r.KindsDefaulted {
				t.Fatalf("message 应被接受: %v", r.Kinds)
			}
		}},
		{name: "kinds 单个字符串、大小写、去重、固定顺序", args: `{"query":"q","workflow_id":"w","kinds":"DOC"}`, perms: all, check: func(t *testing.T, r *agentSearchReq) {
			if strings.Join(r.Kinds, ",") != "doc" || r.KindsDefaulted {
				t.Fatalf("单个字符串应被接受: %v", r.Kinds)
			}
		}},
		{name: "kinds 乱序重复", args: `{"query":"q","workflow_id":"w","kinds":["message","session","doc","session","task"]}`, perms: all, check: func(t *testing.T, r *agentSearchReq) {
			if strings.Join(r.Kinds, ",") != "doc,task,session,message" {
				t.Fatalf("应去重并按固定顺序: %v", r.Kinds)
			}
		}},
		{name: "limit 夹到 1..20", args: `{"query":"q","workflow_id":"w","limit":0}`, perms: all, check: func(t *testing.T, r *agentSearchReq) {
			if r.Limit != 1 {
				t.Fatalf("limit 0 应夹到 1: %d", r.Limit)
			}
		}},
		{name: "limit 过大", args: `{"query":"q","workflow_id":"w","limit":999}`, perms: all, check: func(t *testing.T, r *agentSearchReq) {
			if r.Limit != agentSearchMaxLimit {
				t.Fatalf("limit 应夹到 %d: %d", agentSearchMaxLimit, r.Limit)
			}
		}},
		{name: "limit 给字符串与小数", args: `{"query":"q","workflow_id":"w","limit":"7"}`, perms: all, check: func(t *testing.T, r *agentSearchReq) {
			if r.Limit != 7 {
				t.Fatalf("字符串 7: %d", r.Limit)
			}
		}},
		{name: "mode 大小写", args: `{"query":"q","workflow_id":"w","mode":" BOTH "}`, perms: all, check: func(t *testing.T, r *agentSearchReq) {
			if r.Mode != agentSearchModeBoth || !r.wantKeyword() || !r.wantSemantic() {
				t.Fatalf("both: %+v", r)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, prob := parseAgentSearchArgs(json.RawMessage(c.args), c.perms)
			if c.code != "" {
				if prob == nil || prob.Code != c.code {
					t.Fatalf("应报 %s，得到 %+v", c.code, prob)
				}
				if strings.TrimSpace(prob.Message) == "" {
					t.Fatalf("错误要带一句话说明")
				}
				return
			}
			if prob != nil {
				t.Fatalf("不该失败: %+v", prob)
			}
			if c.check != nil {
				c.check(t, r)
			}
		})
	}
}

// ---- 范围与命中形状 ----

func TestSearchKeywordScopedToCallersProject(t *testing.T) {
	w := newSearchWorld(t)

	out, isErr := w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "limit": 20})
	if isErr || out["status"] != "ok" || out["mode"] != "keyword" {
		t.Fatalf("keyword 检索应成功: err=%v %+v", isErr, out)
	}
	if ran, _ := out["ran"].([]any); len(ran) != 1 || ran[0] != "keyword" {
		t.Fatalf("ran 应是 [keyword]: %v", out["ran"])
	}
	if p, _ := out["project"].(map[string]any); p == nil || uint(p["id"].(float64)) != w.pP.ID {
		t.Fatalf("应回报调用者所属的项目 P: %v", out["project"])
	}
	kinds := searchKindCounts(out)
	if kinds["doc"] != 2 || kinds["task"] != 1 || kinds["confirm"] != 1 || kinds["session"] != 1 || len(searchHitsOf(out)) != 5 {
		t.Fatalf("P 项目应命中 2 文档 + 1 任务 + 1 确认项 + 1 会话: %v", kinds)
	}
	if int(out["count"].(float64)) != 5 {
		t.Fatalf("count 应是 5: %v", out["count"])
	}
	for _, h := range searchHitsOf(out) {
		txt := fmt.Sprint(h)
		if strings.Contains(txt, "Q 项目") || strings.Contains(txt, "gamma") || strings.Contains(fmt.Sprint(h["workflow_id"]), "wf-x") {
			t.Fatalf("不能跨项目：命中里出现了 Q 项目的内容: %v", h)
		}
		if h["source"] != "keyword" {
			t.Fatalf("每条命中都应标明来源 keyword: %v", h)
		}
		if _, has := h["score"]; has {
			t.Fatalf("全文命中没有分数: %v", h)
		}
		if n := len([]rune(fmt.Sprint(h["snippet"]))); n == 0 || n > agentSearchSnippetRunes {
			t.Fatalf("片段应非空且不超过 %d 字，得到 %d: %v", agentSearchSnippetRunes, n, h)
		}
		if strings.TrimSpace(fmt.Sprint(h["title"])) == "" || h["ref"] == "" || h["updated_at"] == nil {
			t.Fatalf("命中缺 title/ref/updated_at: %v", h)
		}
	}

	byKind := map[string]map[string]any{}
	for _, h := range searchHitsOf(out) {
		k := fmt.Sprint(h["kind"])
		if k == "doc" && fmt.Sprint(h["path"]) != "design/alpha.md" {
			continue // 取 alpha 作为代表
		}
		byKind[k] = h
	}
	if d := byKind["doc"]; d["ref"] != "d"+strconv.Itoa(int(w.docA.ID)) || d["path"] != "design/alpha.md" || d["workflow_id"] != "wf-a" {
		t.Fatalf("文档命中的引用/路径不对: %v", d)
	}
	if tk := byKind["task"]; tk["ref"] != "#"+strconv.Itoa(w.taskSeqP) || int(tk["task_id"].(float64)) != w.taskSeqP {
		t.Fatalf("任务命中的引用应是 #N 并带 task_id: %v", tk)
	}
	if c := byKind["confirm"]; c["ref"] != "Q"+strconv.Itoa(w.confirmSeqP) || c["workflow_id"] != "wf-b" {
		t.Fatalf("确认项命中的引用应是 Q<N>: %v", c)
	}
	if s := byKind["session"]; s["ref"] != w.sessB.ID || s["workflow_id"] != "wf-b" {
		t.Fatalf("会话命中的引用应是会话编号: %v want %s", s, w.sessB.ID)
	}

	// 只要文档
	out, _ = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "kinds": []string{"doc"}})
	if k := searchKindCounts(out); len(k) != 1 || k["doc"] != 2 {
		t.Fatalf("kinds=doc 只应返回文档: %v", k)
	}
	// limit
	out, _ = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "limit": 2})
	if len(searchHitsOf(out)) != 2 {
		t.Fatalf("limit=2 应只返回 2 条: %d", len(searchHitsOf(out)))
	}

	// 另一个项目的调用者只看得到自己项目的
	out, _ = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-x", "limit": 20})
	if k := searchKindCounts(out); k["doc"] != 1 || k["task"] != 1 || len(searchHitsOf(out)) != 2 {
		t.Fatalf("Q 项目应只命中自己的 1 文档 + 1 任务: %v", k)
	}
	for _, h := range searchHitsOf(out) {
		if strings.Contains(fmt.Sprint(h), "Alpha") || strings.Contains(fmt.Sprint(h["workflow_id"]), "wf-a") || strings.Contains(fmt.Sprint(h["workflow_id"]), "wf-b") {
			t.Fatalf("Q 的调用者不该看到 P 的内容: %v", h)
		}
	}
}

func TestSearchNoProjectAndNoMatchAndShortQuery(t *testing.T) {
	w := newSearchWorld(t)

	out, isErr := w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-free"})
	if !isErr || searchErrCode(out) != "no_project" {
		t.Fatalf("不属于项目的工作流应报 no_project: err=%v %+v", isErr, out)
	}
	out, isErr = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-never-seen"})
	if !isErr || searchErrCode(out) != "no_project" {
		t.Fatalf("没见过的工作流也报 no_project: %+v", out)
	}

	out, isErr = w.call(map[string]any{"query": "qwertyuiopnothing", "workflow_id": "wf-a"})
	if isErr || out["status"] != "ok" || len(searchHitsOf(out)) != 0 || int(out["count"].(float64)) != 0 {
		t.Fatalf("没有命中是合法答案（status ok、hits 为空数组）: %+v", out)
	}
	if _, isArr := out["hits"].([]any); !isArr {
		t.Fatalf("hits 应是空数组而不是 null: %v", out["hits"])
	}

	// 单个汉字走不了索引：不报错，给出说明
	out, isErr = w.call(map[string]any{"query": "字", "workflow_id": "wf-a"})
	if isErr || out["status"] != "ok" || !strings.Contains(searchNotes(out), "太短") {
		t.Fatalf("单个汉字应在 notes 里提示太短: %+v", out)
	}
}

func TestSearchSessionKindNeedsSessionsPermission(t *testing.T) {
	w := newSearchWorld(t)
	fb := &CredentialContext{CredentialID: 12, CredentialName: "仅反馈", Source: "db_credential", Permissions: model.Permissions{Feedback: true}, HostName: "h"}

	out, isErr := w.callAs(fb, map[string]any{"query": searchProbe, "workflow_id": "wf-a", "limit": 20})
	if isErr || searchKindCounts(out)["session"] != 0 || searchKindCounts(out)["doc"] != 2 {
		t.Fatalf("没有 Sessions 位的令牌默认不检索会话轮次: %v", searchKindCounts(out))
	}
	if !strings.Contains(searchNotes(out), "Sessions") {
		t.Fatalf("应在 notes 里说明为什么没检索会话: %v", out["notes"])
	}
	out, isErr = w.callAs(fb, map[string]any{"query": searchProbe, "workflow_id": "wf-a", "kinds": []string{"session"}})
	if !isErr || searchErrCode(out) != "invalid_input" {
		t.Fatalf("没有 Sessions 位时点名 session 应被拒绝: %+v", out)
	}
	out, isErr = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "kinds": []string{"session"}})
	if isErr || searchKindCounts(out)["session"] != 1 {
		t.Fatalf("有 Sessions 位的令牌能检索会话: %+v", out)
	}
}

func TestSearchArchivedAndDeletedDocsAreNotReturned(t *testing.T) {
	w := newSearchWorld(t)
	if _, err := w.st.ArchiveProjectDoc(w.ctx, w.docB.ID, store.DocActor{}); err != nil {
		t.Fatal(err)
	}
	out, _ := w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "kinds": []string{"doc"}})
	if k := searchKindCounts(out); k["doc"] != 1 {
		t.Fatalf("已归档的文档不该出现: %v", k)
	}
	if err := w.st.SoftDeleteProjectDoc(w.ctx, w.docA.ID); err != nil {
		t.Fatal(err)
	}
	out, _ = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "kinds": []string{"doc"}})
	if len(searchHitsOf(out)) != 0 {
		t.Fatalf("已删除的文档不该出现: %v", out["hits"])
	}
}

// ---- 两个开关 ----

func TestSearchAccessSwitchesGateKeywordAndSemantic(t *testing.T) {
	w := newSearchWorld(t)
	fake := w.useFake(nil)

	// 默认：全文开、语义关
	out, _ := w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "kinds": []string{"doc"}})
	if out["status"] != "ok" || len(searchHitsOf(out)) != 2 {
		t.Fatalf("默认全文应可用: %+v", out)
	}
	out, isErr := w.call(map[string]any{"query": "怎么限流", "workflow_id": "wf-a", "mode": "semantic"})
	if isErr || out["status"] != "unavailable" || out["reason"] != "disabled" || len(searchHitsOf(out)) != 0 {
		t.Fatalf("语义默认关：应回报 unavailable/disabled: %+v", out)
	}
	if !strings.Contains(searchNotes(out), "语义未开启") || fake.callCount() != 0 {
		t.Fatalf("语义没开时说明原因，且绝不能调用语义入口: notes=%s calls=%d", searchNotes(out), fake.callCount())
	}
	// both：语义关 -> 返回全文结果 + 「语义未开启」说明（不是错误）
	out, isErr = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "mode": "both", "kinds": []string{"doc"}})
	if isErr || out["status"] != "ok" || len(searchHitsOf(out)) != 2 || !strings.Contains(searchNotes(out), "语义未开启") || fake.callCount() != 0 {
		t.Fatalf("both 在语义关闭时应返回全文结果并说明: %+v calls=%d", out, fake.callCount())
	}
	if ran, _ := out["ran"].([]any); len(ran) != 1 || ran[0] != "keyword" {
		t.Fatalf("ran 只有 keyword: %v", out["ran"])
	}

	// 关全文
	w.setAccess(false, false)
	out, isErr = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a"})
	if isErr || out["status"] != "unavailable" || out["reason"] != "disabled" || !strings.Contains(searchNotes(out), "全文") {
		t.Fatalf("全文关闭应回报 unavailable: %+v", out)
	}
	out, _ = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "mode": "both"})
	if out["status"] != "unavailable" || fake.callCount() != 0 {
		t.Fatalf("两个开关都关时 both 也不可用: %+v", out)
	}

	// 只开语义：mode=both 只跑语义；mode=keyword 不可用
	w.setAccess(false, true)
	out, _ = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "mode": "keyword"})
	if out["status"] != "unavailable" {
		t.Fatalf("全文关、模式 keyword：不可用: %+v", out)
	}
	out, _ = w.call(map[string]any{"query": "含义查询", "workflow_id": "wf-a", "mode": "both"})
	if out["status"] != "ok" || fake.callCount() != 1 {
		t.Fatalf("全文关、语义开：both 应只跑语义: %+v calls=%d", out, fake.callCount())
	}
	if ran, _ := out["ran"].([]any); len(ran) != 1 || ran[0] != "semantic" {
		t.Fatalf("ran 只有 semantic: %v", out["ran"])
	}
}

// ---- 语义 ----

func semHit(d *model.ProjectDoc, score float32) semantic.QueryHit {
	return semantic.QueryHit{
		SearchHit: store.SearchHit{
			Kind: store.SearchKindDoc, Ref: strconv.Itoa(int(d.ID)), Title: d.Title, Snippet: "语义片段：" + d.Title,
			WorkflowID: d.WorkflowID, ProjectID: d.ProjectID, Seq: int64(d.Seq), Path: d.Path, Status: d.Status, UpdatedAt: time.Now(),
		},
		Score: score,
	}
}

func TestSearchSemanticAndBothMergeKeywordFirstWithoutDuplicates(t *testing.T) {
	w := newSearchWorld(t)
	w.setAccess(true, true)
	// 语义返回：alpha（与全文重复）、beta（也与全文重复）、一篇只在语义里出现的文档
	extra := func() *model.ProjectDoc {
		r, err := w.st.CreateProjectDoc(w.ctx, store.ProjectDocInput{WorkflowID: "wf-a", Path: "notes/semantic-only.md", Title: "只在语义里", Body: "完全不含探针词的一段话"}, store.DocActor{})
		if err != nil {
			t.Fatal(err)
		}
		return r.Doc
	}()
	fake := w.useFake(&semantic.QueryResult{State: semantic.StateOK, Hits: []semantic.QueryHit{semHit(w.docA, 0.9123456), semHit(extra, 0.5), semHit(w.docB, 0.31)}})

	out, isErr := w.call(map[string]any{"query": "落地方案怎么做", "workflow_id": "wf-a", "mode": "semantic", "kinds": []string{"doc"}, "limit": 10})
	if isErr || out["status"] != "ok" || len(searchHitsOf(out)) != 3 {
		t.Fatalf("semantic 模式应原样返回 3 条: %+v", out)
	}
	for _, h := range searchHitsOf(out) {
		if h["source"] != "semantic" || h["score"] == nil {
			t.Fatalf("语义命中应标明来源并带分数: %v", h)
		}
	}
	if sc := searchHitsOf(out)[0]["score"].(float64); sc != 0.912 {
		t.Fatalf("分数应保留 3 位小数: %v", sc)
	}
	if fake.callCount() != 1 {
		t.Fatalf("应调用一次语义入口: %d", fake.callCount())
	}
	p := fake.calls[0]
	if p.Q != "落地方案怎么做" || p.ProjectID != w.pP.ID || p.WorkflowID != "" || len(p.Kinds) != 1 || p.Kinds[0] != "doc" || p.Limit != 10 {
		t.Fatalf("传给语义入口的参数不对（范围必须是调用者的项目）: %+v", p)
	}

	// both：全文先、语义补充，按 (kind, ref) 去重
	out, isErr = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "mode": "both", "kinds": []string{"doc"}, "limit": 10})
	if isErr || out["status"] != "ok" {
		t.Fatalf("both 应成功: %+v", out)
	}
	hits := searchHitsOf(out)
	if len(hits) != 3 {
		t.Fatalf("2 条全文 + 1 条只在语义里的 = 3 条（重复的不再出现）: %v", hits)
	}
	if hits[0]["source"] != "keyword" || hits[1]["source"] != "keyword" || hits[2]["source"] != "semantic" || hits[2]["path"] != "notes/semantic-only.md" {
		t.Fatalf("全文在前、语义补充在后: %v", hits)
	}
	if ran, _ := out["ran"].([]any); len(ran) != 2 {
		t.Fatalf("both 应跑了两种检索: %v", out["ran"])
	}
}

func TestSearchBothSkipsSemanticWhenKeywordFillsLimit(t *testing.T) {
	w := newSearchWorld(t)
	w.setAccess(true, true)
	fake := w.useFake(&semantic.QueryResult{State: semantic.StateOK, Hits: []semantic.QueryHit{semHit(w.docA, 0.8)}})

	out, _ := w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "mode": "both", "limit": 2})
	if len(searchHitsOf(out)) != 2 || fake.callCount() != 0 {
		t.Fatalf("全文已满 limit：不该再调语义（省一次外发）: hits=%d calls=%d", len(searchHitsOf(out)), fake.callCount())
	}
	if !strings.Contains(searchNotes(out), "没有再做语义检索") {
		t.Fatalf("应说明跳过了语义: %v", out["notes"])
	}
	if ran, _ := out["ran"].([]any); len(ran) != 1 || ran[0] != "keyword" {
		t.Fatalf("ran 只有 keyword: %v", out["ran"])
	}
}

func TestSearchSemanticUnavailableStatesFallBackGracefully(t *testing.T) {
	w := newSearchWorld(t)
	w.setAccess(true, true)

	// 语义不可用（比如这个项目没勾选）：semantic 模式 unavailable，both 模式给全文结果 + 说明
	w.useFake(&semantic.QueryResult{State: semantic.StateProjectOff, Reason: "这个项目没有开启语义检索", Hits: []semantic.QueryHit{}})
	out, isErr := w.call(map[string]any{"query": "含义查询", "workflow_id": "wf-a", "mode": "semantic"})
	if isErr || out["status"] != "unavailable" || out["reason"] != "semantic_project_off" || !strings.Contains(searchNotes(out), "这个项目没有开启语义检索") {
		t.Fatalf("语义不可用应带状态与原因: %+v", out)
	}
	out, _ = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "mode": "both", "kinds": []string{"doc"}})
	if out["status"] != "ok" || len(searchHitsOf(out)) != 2 || !strings.Contains(searchNotes(out), "语义检索现在不可用") {
		t.Fatalf("both 应保留全文结果并说明语义不可用: %+v", out)
	}

	// 语义入口报错：不拖垮全文结果；内部错误不外露细节
	w.fake.err = fmt.Errorf("sql: secret internal detail 12345")
	out, isErr = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "mode": "both", "kinds": []string{"doc"}})
	if isErr || out["status"] != "ok" || len(searchHitsOf(out)) != 2 {
		t.Fatalf("语义入口报错不该影响全文: %+v", out)
	}
	if strings.Contains(searchNotes(out), "secret internal detail") {
		t.Fatalf("内部错误细节不该外露: %s", searchNotes(out))
	}
	w.fake.err = store.NewInvalidInputError("项目不存在")
	out, _ = w.call(map[string]any{"query": "含义查询", "workflow_id": "wf-a", "mode": "semantic"})
	if out["status"] != "unavailable" || !strings.Contains(searchNotes(out), "项目不存在") {
		t.Fatalf("业务错误应把原因告诉调用方: %+v", out)
	}

	// 没接入语义入口
	w.srv.SetSemanticQuerier(nil)
	out, _ = w.call(map[string]any{"query": "含义查询", "workflow_id": "wf-a", "mode": "semantic"})
	if out["status"] != "unavailable" || out["reason"] != "semantic_unavailable" {
		t.Fatalf("没接入语义入口应回报不可用: %+v", out)
	}
}

// ---- 限流 ----

func TestSearchThrottlesPerTokenWithoutErrorAndSemanticIsPrecharged(t *testing.T) {
	w := newSearchWorld(t)
	w.setAccess(true, true)
	fake := w.useFake(&semantic.QueryResult{State: semantic.StateOK, Hits: []semantic.QueryHit{semHit(w.docA, 0.7)}})

	// 语义：每分钟 6 次，第 7 次返回 throttled（不是错误），且没有调用语义入口
	for i := 0; i < searchSemanticPerMinute; i++ {
		out, _ := w.call(map[string]any{"query": "含义查询", "workflow_id": "wf-a", "mode": "semantic"})
		if out["status"] != "ok" {
			t.Fatalf("第 %d 次语义应成功: %+v", i+1, out)
		}
	}
	out, isErr := w.call(map[string]any{"query": "含义查询", "workflow_id": "wf-a", "mode": "semantic"})
	if isErr || out["status"] != "throttled" || len(searchHitsOf(out)) != 0 {
		t.Fatalf("第 7 次应是 throttled（不是错误）: err=%v %+v", isErr, out)
	}
	th, _ := out["throttled"].(map[string]any)
	sem, _ := th["semantic"].(map[string]any)
	if sem == nil || sem["retry_after_seconds"].(float64) < 1 || sem["by"] != "token" || sem["limit"] != "6/min" {
		t.Fatalf("应说明多久后能再试与限额: %v", out["throttled"])
	}
	if !strings.Contains(searchNotes(out), "限流") || fake.callCount() != searchSemanticPerMinute {
		t.Fatalf("被限流的调用绝不能外发: calls=%d notes=%s", fake.callCount(), searchNotes(out))
	}
	// 语义用满不影响全文
	out, _ = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "kinds": []string{"doc"}})
	if out["status"] != "ok" || len(searchHitsOf(out)) != 2 {
		t.Fatalf("语义限流不该影响全文: %+v", out)
	}
	// both：语义被限流 -> 返回全文结果，语义那一半在 throttled 里说明
	out, _ = w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "mode": "both", "kinds": []string{"doc"}, "limit": 10})
	if out["status"] != "ok" || len(searchHitsOf(out)) != 2 {
		t.Fatalf("both 语义被限流时应保留全文结果: %+v", out)
	}
	if th, _ := out["throttled"].(map[string]any); th == nil || th["semantic"] == nil || th["keyword"] != nil {
		t.Fatalf("throttled 里只该有 semantic: %v", out["throttled"])
	}
	if fake.callCount() != searchSemanticPerMinute {
		t.Fatalf("仍不该外发: %d", fake.callCount())
	}

	// 另一个令牌有自己的额度
	other := &CredentialContext{CredentialID: 99, CredentialName: "别的令牌", Source: "db_credential", Permissions: model.AllPermissions()}
	out, _ = w.callAs(other, map[string]any{"query": "含义查询", "workflow_id": "wf-a", "mode": "semantic"})
	if out["status"] != "ok" {
		t.Fatalf("别的令牌不受影响: %+v", out)
	}
}

func TestSearchKeywordThrottleAfterSixtyCalls(t *testing.T) {
	w := newSearchWorld(t)
	for i := 0; i < searchKeywordPerMinute; i++ {
		out, _ := w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "kinds": []string{"task"}, "limit": 1})
		if out["status"] != "ok" {
			t.Fatalf("第 %d 次全文应成功: %+v", i+1, out)
		}
	}
	out, isErr := w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "kinds": []string{"task"}})
	if isErr || out["status"] != "throttled" || len(searchHitsOf(out)) != 0 {
		t.Fatalf("第 61 次应被限流: %+v", out)
	}
	if th, _ := out["throttled"].(map[string]any); th == nil || th["keyword"] == nil {
		t.Fatalf("应带 keyword 的限流说明: %v", out["throttled"])
	}
	// 限流只记一条审计（同一调用方 1 分钟内去重），且不含查询词
	for i := 0; i < 5; i++ {
		w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a"})
	}
	evs, err := w.st.ListAuditEvents(w.ctx, store.AuditFilter{Action: model.AuditAgentSearchThrottled, Limit: 50})
	if err != nil || len(evs) != 1 {
		t.Fatalf("同一调用方的限流审计 1 分钟内只记一条: n=%d err=%v", len(evs), err)
	}
	if evs[0].Result != model.AuditDeny || strings.Contains(evs[0].Detail+evs[0].Target+evs[0].ActorLabel, searchProbe) {
		t.Fatalf("限流审计应是 deny 且不含查询词: %+v", evs[0])
	}
}

// ---- 额度（#303 C）：用户在设置里改的每分钟次数，下一次调用就生效 ----

func TestSearchQuotaChangesApplyImmediately(t *testing.T) {
	w := newSearchWorld(t)
	ip := func(v int) *int { return &v }
	setQuota := func(p store.AgentSearchQuotaPatch) {
		t.Helper()
		if _, err := w.st.SetAgentSearchQuota(w.ctx, p); err != nil {
			t.Fatalf("改额度失败: %v", err)
		}
	}
	kw := func() (map[string]any, bool) {
		return w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "kinds": []string{"task"}, "limit": 1})
	}
	limitOf := func(out map[string]any, part string) any {
		th, _ := out["throttled"].(map[string]any)
		p, _ := th[part].(map[string]any)
		return p["limit"]
	}

	// 全文调成每分钟 3 次：第 4 次被挡，回执里的限额是 3/min（不是出厂的 60）
	setQuota(store.AgentSearchQuotaPatch{KeywordPerMinute: ip(3)})
	for i := 0; i < 3; i++ {
		if out, _ := kw(); out["status"] != "ok" {
			t.Fatalf("第 %d 次应成功: %+v", i+1, out)
		}
	}
	out, isErr := kw()
	if isErr || out["status"] != "throttled" || limitOf(out, "keyword") != "3/min" {
		t.Fatalf("第 4 次应按新额度被挡（3/min）: err=%v %+v", isErr, out)
	}
	if !strings.Contains(searchNotes(out), "3 次") {
		t.Fatalf("限流提示应写当前额度: %s", searchNotes(out))
	}

	// 调大到 5：窗口里已有的 3 次照算，立刻多出 2 次名额，第 6 次再被挡
	setQuota(store.AgentSearchQuotaPatch{KeywordPerMinute: ip(5)})
	for i := 0; i < 2; i++ {
		if out, _ := kw(); out["status"] != "ok" {
			t.Fatalf("调大后第 %d 次应马上放行: %+v", i+1, out)
		}
	}
	if out, _ := kw(); out["status"] != "throttled" || limitOf(out, "keyword") != "5/min" {
		t.Fatalf("用满 5 次后应被挡（5/min）: %+v", out)
	}

	// 调小到 2：窗口里已有 5 次，新的调用一直被挡到老的滑出窗口（不会因为调小而 panic 或放行）
	setQuota(store.AgentSearchQuotaPatch{KeywordPerMinute: ip(2)})
	if out, _ := kw(); out["status"] != "throttled" || limitOf(out, "keyword") != "2/min" {
		t.Fatalf("调小后应继续被挡（2/min）: %+v", out)
	}

	// 恢复默认：马上放行
	if _, err := w.st.ResetAgentSearchQuota(w.ctx); err != nil {
		t.Fatal(err)
	}
	if out, _ := kw(); out["status"] != "ok" {
		t.Fatalf("恢复默认（60/min）后应放行: %+v", out)
	}
}

func TestSearchQuotaSemanticPerTokenAndGlobal(t *testing.T) {
	w := newSearchWorld(t)
	w.setAccess(true, true)
	fake := w.useFake(&semantic.QueryResult{State: semantic.StateOK, Hits: []semantic.QueryHit{semHit(w.docA, 0.7)}})
	ip := func(v int) *int { return &v }
	sem := func(cred *CredentialContext) map[string]any {
		out, _ := w.callAs(cred, map[string]any{"query": "含义查询", "workflow_id": "wf-a", "mode": "semantic"})
		return out
	}
	semLimit := func(out map[string]any) (limit, by any) {
		th, _ := out["throttled"].(map[string]any)
		p, _ := th["semantic"].(map[string]any)
		return p["limit"], p["by"]
	}
	a := &CredentialContext{CredentialID: 11, CredentialName: "A", Source: "db_credential", Permissions: model.AllPermissions()}
	b := &CredentialContext{CredentialID: 12, CredentialName: "B", Source: "db_credential", Permissions: model.AllPermissions()}

	// 每个令牌 4 次、合计 6 次：A 用 4 次后被令牌窗口挡（4/min），B 只剩合计里的 2 次，第 3 次被全局窗口挡（6/min）
	if _, err := w.st.SetAgentSearchQuota(w.ctx, store.AgentSearchQuotaPatch{SemanticGlobalPerMinute: ip(6), SemanticPerMinute: ip(4)}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if out := sem(a); out["status"] != "ok" {
			t.Fatalf("A 第 %d 次应成功: %+v", i+1, out)
		}
	}
	out := sem(a)
	if lim, by := semLimit(out); out["status"] != "throttled" || lim != "4/min" || by != "token" {
		t.Fatalf("A 第 5 次应被令牌窗口挡回（4/min）: %+v", out)
	}
	for i := 0; i < 2; i++ {
		if out := sem(b); out["status"] != "ok" {
			t.Fatalf("B 第 %d 次应成功（合计还剩名额）: %+v", i+1, out)
		}
	}
	out = sem(b)
	if lim, by := semLimit(out); out["status"] != "throttled" || lim != "6/min" || by != "global" {
		t.Fatalf("B 第 3 次应被全局窗口挡回（6/min）: %+v", out)
	}
	if fake.callCount() != 6 {
		t.Fatalf("被限流的调用绝不能外发：应共 6 次外发，得到 %d", fake.callCount())
	}
	// 调大合计到 10：B 马上又有名额
	if _, err := w.st.SetAgentSearchQuota(w.ctx, store.AgentSearchQuotaPatch{SemanticGlobalPerMinute: ip(10)}); err != nil {
		t.Fatal(err)
	}
	if out := sem(b); out["status"] != "ok" {
		t.Fatalf("合计调大后 B 应马上放行: %+v", out)
	}
}

// ---- 权限：逐条判定读权限 ----

// foreignArgs 让调用者以「Q 项目目录里的身份」检索 P 项目：工作流属于 P，身份却属于 Q，不满足 R2（同项目只读）。
func foreignArgs(extra map[string]any) map[string]any {
	out := map[string]any{"query": searchProbe, "workflow_id": "wf-a", "project_directory": "/code/x", "host_name": "h", "limit": 20}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func lastAuditDetail(t *testing.T, w *searchWorld, action string) map[string]any {
	t.Helper()
	evs, err := w.st.ListAuditEvents(w.ctx, store.AuditFilter{Action: action, Limit: 50})
	if err != nil || len(evs) == 0 {
		t.Fatalf("应有 %s 审计: n=%d err=%v", action, len(evs), err)
	}
	var d map[string]any
	if err := json.Unmarshal([]byte(evs[0].Detail), &d); err != nil {
		t.Fatalf("审计详情不是 JSON: %v %q", err, evs[0].Detail)
	}
	return d
}

func TestSearchEnforceHidesDocsFromForeignIdentityButNotSessionData(t *testing.T) {
	w := newSearchWorld(t)
	w.setACL(w.pP, "enforce")

	out, isErr := w.call(foreignArgs(nil))
	if isErr || out["status"] != "ok" {
		t.Fatalf("检索本身应成功: %+v", out)
	}
	k := searchKindCounts(out)
	if k["doc"] != 0 {
		t.Fatalf("enforce 档：别的项目的身份读不到这个项目的文档，命中应被隐去: %v", k)
	}
	if k["task"] != 1 || k["confirm"] != 1 || k["session"] != 1 {
		t.Fatalf("会话类数据按 R4（知道工作流编号即可读）仍应可见: %v", k)
	}
	d := lastAuditDetail(t, w, model.AuditAgentSearch)
	if int(d["hidden"].(float64)) != 2 || int(d["would_hide"].(float64)) != 0 || int(d["hits"].(float64)) != 3 {
		t.Fatalf("审计应记 hidden=2、命中 3 条: %v", d)
	}
	evs, _ := w.st.ListAuditEvents(w.ctx, store.AuditFilter{Action: model.AuditACLDenied, Limit: 20})
	if len(evs) != 1 || evs[0].Result != model.AuditDeny || !strings.Contains(evs[0].Detail, `"via":"search"`) || !strings.Contains(evs[0].Detail, `"would_deny":false`) {
		t.Fatalf("应补一条 acl.denied（deny、via search、真正拦截）: %+v", evs)
	}

	// 自己项目里的身份：R2 放行
	own := foreignArgs(map[string]any{"project_directory": "/code/b"})
	out, _ = w.call(own)
	if k := searchKindCounts(out); k["doc"] != 2 {
		t.Fatalf("同项目的身份读文档应放行（R2）: %v", k)
	}

	// 显式授权：给外来身份一条项目级只读授权，文档又可见了
	id, _ := w.st.ResolveCallerIdentity(w.ctx, "wf-a", w.cred.CredentialID, "h", "/code/x", time.Now())
	if id == 0 {
		t.Fatalf("应能解析出外来身份")
	}
	if _, err := w.st.CreateGrant(w.ctx, store.GrantInput{
		ProjectID: w.pP.ID, PrincipalKind: "identity", PrincipalRef: strconv.FormatUint(uint64(id), 10),
		ScopeKind: "project", ScopeRef: strconv.FormatUint(uint64(w.pP.ID), 10), Role: "read", GrantedByKind: "human", GrantedByRef: "human", GrantedByLabel: "你",
	}); err != nil {
		t.Fatal(err)
	}
	out, _ = w.call(foreignArgs(nil))
	if k := searchKindCounts(out); k["doc"] != 2 {
		t.Fatalf("有显式授权后文档应可见: %v", k)
	}
}

func TestSearchAuditModeKeepsHitsButRecordsWouldHide(t *testing.T) {
	w := newSearchWorld(t)
	w.setACL(w.pP, "audit")

	out, _ := w.call(foreignArgs(nil))
	if k := searchKindCounts(out); k["doc"] != 2 || len(searchHitsOf(out)) != 5 {
		t.Fatalf("audit 档一律放行: %v", k)
	}
	d := lastAuditDetail(t, w, model.AuditAgentSearch)
	if int(d["would_hide"].(float64)) != 2 || int(d["hidden"].(float64)) != 0 {
		t.Fatalf("audit 档应记 would_hide=2、hidden=0: %v", d)
	}
	evs, _ := w.st.ListAuditEvents(w.ctx, store.AuditFilter{Action: model.AuditACLDenied, Limit: 20})
	if len(evs) != 1 || !strings.Contains(evs[0].Detail, `"would_deny":true`) {
		t.Fatalf("audit 档的 acl.denied 应标明「若强制才会拒绝」: %+v", evs)
	}
}

func TestSearchUnassertedCallerIsAssumedNotBlocked(t *testing.T) {
	w := newSearchWorld(t)
	w.setACL(w.pP, "enforce")

	// 没带 project_directory：没有身份断言，无从判定——和 project_docs 读别人文档一样放行，审计标 assumed
	out, _ := w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "limit": 20})
	if k := searchKindCounts(out); k["doc"] != 2 || len(searchHitsOf(out)) != 5 {
		t.Fatalf("无身份断言应放行: %v", k)
	}
	evs, _ := w.st.ListAuditEvents(w.ctx, store.AuditFilter{Action: model.AuditAgentSearch, Limit: 20})
	if len(evs) != 1 || evs[0].Result != model.AuditAllow {
		t.Fatalf("结果仍是 allow（很多智能体从不带身份，不能把每条检索都标成按推断）: %+v", evs)
	}
	if d := lastAuditDetail(t, w, model.AuditAgentSearch); d["assumed"] != true {
		t.Fatalf("detail 应标 assumed: %v", d)
	}
	if denied, _ := w.st.ListAuditEvents(w.ctx, store.AuditFilter{Action: model.AuditACLDenied, Limit: 20}); len(denied) != 0 {
		t.Fatalf("放行的调用不该有 acl.denied: %+v", denied)
	}
}

func TestSearchWithACLOffDoesNoIdentityBookkeeping(t *testing.T) {
	w := newSearchWorld(t)
	w.setACL(w.pP, "off") // 新建项目的默认档位是 audit
	before, _ := w.st.ListAgentIdentities(w.ctx)

	out, _ := w.call(foreignArgs(nil))
	if k := searchKindCounts(out); k["doc"] != 2 {
		t.Fatalf("档位 off 不做任何判定: %v", k)
	}
	after, _ := w.st.ListAgentIdentities(w.ctx)
	if len(after) != len(before) {
		t.Fatalf("档位 off 时 search 不该登记新的 Agent 身份: %d -> %d", len(before), len(after))
	}
	d := lastAuditDetail(t, w, model.AuditAgentSearch)
	if _, has := d["assumed"]; has || int(d["hidden"].(float64)) != 0 {
		t.Fatalf("档位 off 的审计不含权限字段: %v", d)
	}
	evs, _ := w.st.ListAuditEvents(w.ctx, store.AuditFilter{Action: model.AuditAgentSearch, Limit: 20})
	if len(evs) != 1 || evs[0].Result != model.AuditAllow {
		t.Fatalf("应记一条 allow: %+v", evs)
	}
}

// ---- 审计 ----

func TestSearchAuditNeverContainsQueryTextOrHitContent(t *testing.T) {
	w := newSearchWorld(t)
	w.setAccess(true, true)
	w.useFake(&semantic.QueryResult{State: semantic.StateOK, Hits: []semantic.QueryHit{semHit(w.docA, 0.7)}})
	secretQuery := "SECRET-QUERY-9f3a 内部口令 hunter2 " + searchProbe

	for _, mode := range []string{"keyword", "semantic", "both"} {
		out, isErr := w.call(map[string]any{"query": secretQuery, "workflow_id": "wf-a", "mode": mode})
		if isErr {
			t.Fatalf("%s: %+v", mode, out)
		}
	}
	w.setACL(w.pP, "enforce")
	w.call(foreignArgs(map[string]any{"query": secretQuery}))
	for i := 0; i < searchSemanticPerMinute+1; i++ { // 触发一次限流审计
		w.call(map[string]any{"query": secretQuery, "workflow_id": "wf-a", "mode": "semantic"})
	}

	evs, err := w.st.ListAuditEvents(w.ctx, store.AuditFilter{Limit: 500})
	if err != nil || len(evs) == 0 {
		t.Fatalf("应有审计: %v", err)
	}
	var sawSearch, sawThrottle bool
	for _, e := range evs {
		blob := strings.Join([]string{e.Action, e.ActorKind, e.ActorRef, e.ActorLabel, e.ScopeKind, e.ScopeRef, e.Target, e.Result, e.Detail}, "\n")
		for _, bad := range []string{"SECRET-QUERY", "hunter2", "内部口令", searchProbe, "Alpha", "alpha.md"} {
			if strings.Contains(blob, bad) {
				t.Fatalf("审计里不该出现查询词或命中内容 %q: %+v", bad, e)
			}
		}
		switch e.Action {
		case model.AuditAgentSearch:
			sawSearch = true
		case model.AuditAgentSearchThrottled:
			sawThrottle = true
		}
	}
	if !sawSearch || !sawThrottle {
		t.Fatalf("应同时有检索与限流审计: search=%v throttled=%v", sawSearch, sawThrottle)
	}
}

func TestSearchAuditRecordsModeKindsCountsAndTokenName(t *testing.T) {
	w := newSearchWorld(t)
	w.setAccess(true, true)
	w.useFake(&semantic.QueryResult{State: semantic.StateOK, Hits: []semantic.QueryHit{semHit(w.docA, 0.9)}})

	w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "mode": "both", "kinds": []string{"doc"}, "limit": 5})
	d := lastAuditDetail(t, w, model.AuditAgentSearch)
	if d["mode"] != "both" || int(d["limit"].(float64)) != 5 || int(d["hits"].(float64)) != 2 || int(d["keyword_hits"].(float64)) != 2 || int(d["semantic_hits"].(float64)) != 0 {
		t.Fatalf("审计详情不对: %v", d)
	}
	if ks, _ := d["kinds"].([]any); len(ks) != 1 || ks[0] != "doc" {
		t.Fatalf("应记 kinds: %v", d["kinds"])
	}
	if d["credential"] != "测试令牌" || int(d["credential_id"].(float64)) != 11 {
		t.Fatalf("应记令牌名与编号: %v", d)
	}
	if int(d["query_chars"].(float64)) != len([]rune(searchProbe)) {
		t.Fatalf("只记查询词的长度: %v", d["query_chars"])
	}
	evs, _ := w.st.ListAuditEvents(w.ctx, store.AuditFilter{Action: model.AuditAgentSearch, Limit: 5})
	if len(evs) != 1 || evs[0].ProjectID != w.pP.ID || evs[0].ScopeKind != "project" || evs[0].Result != model.AuditAllow {
		t.Fatalf("审计应落在 P 项目名下: %+v", evs)
	}
}

func TestSearchUnavailableAndInvalidCallsLeaveNoSearchAudit(t *testing.T) {
	w := newSearchWorld(t)
	w.call(map[string]any{"query": "", "workflow_id": "wf-a"})                              // 参数错误
	w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-free"})                  // no_project
	w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a", "mode": "semantic"}) // 语义没开
	w.setAccess(false, false)
	w.call(map[string]any{"query": searchProbe, "workflow_id": "wf-a"}) // 全文关闭
	evs, _ := w.st.ListAuditEvents(w.ctx, store.AuditFilter{Action: "search.", Limit: 50})
	for _, e := range evs {
		if e.Action == model.AuditAgentSearch {
			t.Fatalf("没有执行任何检索时不该记 search.agent: %+v", e)
		}
	}
}

// 工具说明、设置页与文档里写的是「标题、片段各 ≤200 字」：数字用字面值钉住（改它要连同这些文字一起改），
// 并且上限含末尾的省略号：通用的 clampRunes 会多带一个字，这里不能。
func TestAgentHitOfClampsTitleAndSnippetToTwoHundredRunesIncludingEllipsis(t *testing.T) {
	long := strings.Repeat("长", 500)
	h := agentHitOf(store.SearchHit{Kind: store.SearchKindDoc, Ref: "12", Path: "a.md", Title: "  " + long + "  ", Snippet: "  " + long + "  "}, agentSearchSourceKeyword, nil)
	for name, got := range map[string]string{"title": h.Title, "snippet": h.Snippet} {
		if n := len([]rune(got)); n != 200 || !strings.HasSuffix(got, "…") {
			t.Fatalf("%s 应截到恰好 200 字（含末尾的省略号），得到 %d 字", name, n)
		}
	}
	// 刚好 200 字：不截、不加省略号；更短的只去首尾空白
	exact := strings.Repeat("短", 200)
	h = agentHitOf(store.SearchHit{Kind: store.SearchKindDoc, Ref: "12", Title: exact, Snippet: exact}, agentSearchSourceKeyword, nil)
	if h.Title != exact || h.Snippet != exact {
		t.Fatalf("刚好 200 字不该被截: title=%d snippet=%d", len([]rune(h.Title)), len([]rune(h.Snippet)))
	}
	h = agentHitOf(store.SearchHit{Kind: store.SearchKindDoc, Ref: "12", Title: " 标题 ", Snippet: " 片段 "}, agentSearchSourceKeyword, nil)
	if h.Title != "标题" || h.Snippet != "片段" {
		t.Fatalf("短的标题 / 片段只去首尾空白: %q %q", h.Title, h.Snippet)
	}
}

// enforce 档会隐去一部分命中：只取 limit 条再隐去的话，前几名里有被隐去的文档时，结果就会比实际能看的少。
// 所以 enforce 档要多取一些（limit 的 2 倍、上限 40）再逐条过滤、最后截到 limit。
// 世界里共有 5 条命中（2 篇文档 + 任务 / 确认项 / 会话各 1），外来身份看不到文档：limit=4 时，
// 不论排名怎样，只取 4 条都必然带进至少 1 篇文档，结果会少于 3 条，或者审计里的 hidden 会小于 2。
func TestSearchEnforceOverfetchesSoHiddenHitsDoNotShrinkTheResult(t *testing.T) {
	w := newSearchWorld(t)
	w.setACL(w.pP, "enforce")
	out, isErr := w.call(foreignArgs(map[string]any{"limit": 4}))
	if isErr || out["status"] != "ok" {
		t.Fatalf("检索本身应成功: %+v", out)
	}
	hits := searchHitsOf(out)
	if len(hits) != 3 {
		t.Fatalf("两篇文档被隐去后应剩 3 条（任务 / 确认项 / 会话），得到 %d 条: %v", len(hits), searchKindCounts(out))
	}
	for _, h := range hits {
		if h["kind"] == "doc" {
			t.Fatalf("被隐去的文档不该出现在结果里: %v", h)
		}
	}
	d := lastAuditDetail(t, w, model.AuditAgentSearch)
	if int(d["hidden"].(float64)) != 2 {
		t.Fatalf("多取之后应把两篇文档都判到并记 hidden=2: %v", d)
	}
	// 其它档位不多取：audit 档放行全部命中，limit=4 就只给 4 条
	w.setACL(w.pP, "audit")
	out, _ = w.call(foreignArgs(map[string]any{"limit": 4}))
	if n := len(searchHitsOf(out)); n != 4 {
		t.Fatalf("audit 档按 limit 给 4 条，得到 %d 条", n)
	}
}
