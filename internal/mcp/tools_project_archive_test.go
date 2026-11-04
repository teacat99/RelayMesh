package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// project_archive（#272）的 MCP 一侧：权限位与可见性、项目名单、参数形状、署名与令牌哈希、强度兜底、错误码透传。
// 打包与下载票据在 api 一侧（internal/api/project_archive_mcp_test.go），这里用假的 ArchiveExporter 验证本层自己的规则。

type archiveCoded struct{ code, msg string }

func (e *archiveCoded) Error() string     { return e.msg }
func (e *archiveCoded) ErrorCode() string { return e.code }

type fakeArchiveExporter struct {
	mu      sync.Mutex
	calls   []string
	actors  []ArchiveActor
	reqs    []ArchiveRequest
	planErr error
	issue   error
}

func (f *fakeArchiveExporter) rec(call string, a ArchiveActor, r ArchiveRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	f.actors = append(f.actors, a)
	f.reqs = append(f.reqs, r)
}

func (f *fakeArchiveExporter) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeArchiveExporter) last() (ArchiveActor, ArchiveRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.actors[len(f.actors)-1], f.reqs[len(f.reqs)-1]
}

func (f *fakeArchiveExporter) Plan(_ context.Context, a ArchiveActor, r ArchiveRequest) (any, error) {
	f.rec("plan", a, r)
	if f.planErr != nil {
		return nil, f.planErr
	}
	return map[string]any{"kind": "plan", "project_id": r.ProjectID}, nil
}

func (f *fakeArchiveExporter) Issue(_ context.Context, a ArchiveActor, r ArchiveRequest) (any, error) {
	f.rec("export", a, r)
	if f.issue != nil {
		return nil, f.issue
	}
	return map[string]any{"export_id": "exp-1", "project_id": r.ProjectID, "base_url": a.BaseURL}, nil
}

func (f *fakeArchiveExporter) Status(_ context.Context, a ArchiveActor, id string) (any, error) {
	f.rec("status:"+id, a, ArchiveRequest{})
	return map[string]any{"export_id": id, "state": "issued"}, nil
}

type archiveFx struct {
	t    *testing.T
	srv  *Server
	exp  *fakeArchiveExporter
	cred *model.MCPCredential // 带归档位、名单 = [7, 9]
}

func newArchiveCredential(t *testing.T, srv *Server, name string, perms model.Permissions, projects ...uint) *model.MCPCredential {
	t.Helper()
	c := &model.MCPCredential{Name: name, Permissions: perms, ArchiveProjects: model.UintList(projects)}
	if err := srv.store.CreateCredential(context.Background(), c); err != nil {
		t.Fatalf("创建令牌 %s: %v", name, err)
	}
	return c
}

func newArchiveFx(t *testing.T) *archiveFx {
	t.Helper()
	srv, _ := setupWorkItemMCP(t)
	exp := &fakeArchiveExporter{}
	srv.SetArchiveExporter(exp)
	cred := newArchiveCredential(t, srv, "nightly-backup", model.Permissions{Archive: true}, 7, 9)
	return &archiveFx{t: t, srv: srv, exp: exp, cred: cred}
}

// call 以给定令牌调用 project_archive；返回文本与 isError（JSON-RPC 层的错误同样当作 isError）。
func (fx *archiveFx) call(token string, args map[string]any) (string, bool) {
	fx.t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "project_archive", "arguments": args},
	})
	code, resp := rpcFrom(fx.t, fx.srv, token, "198.51.100.7:4040", string(body))
	if code != http.StatusOK {
		fx.t.Fatalf("project_archive HTTP %d: %#v", code, resp)
	}
	if resp.Error != nil {
		return resp.Error.Message, true
	}
	b, _ := json.Marshal(resp.Result)
	var res struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(b, &res); err != nil || len(res.Content) == 0 {
		fx.t.Fatalf("project_archive 响应异常: %v %s", err, b)
	}
	return res.Content[0].Text, res.IsError
}

func (fx *archiveFx) codeOf(text string) string {
	fx.t.Helper()
	var p struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(text), &p); err != nil || p.Error.Code == "" || strings.TrimSpace(p.Error.Message) == "" {
		fx.t.Fatalf("应是带 code 与 message 的错误 JSON: %v %s", err, text)
	}
	return p.Error.Code
}

func (fx *archiveFx) denyAudits() []model.AuditEvent {
	fx.t.Helper()
	items, err := fx.srv.store.ListAuditEvents(context.Background(), store.AuditFilter{Action: model.AuditProjectExport, Limit: 100})
	if err != nil {
		fx.t.Fatal(err)
	}
	return items
}

// ---------- 可见性与权限位 ----------

func TestArchiveToolVisibleOnlyWithTheBit(t *testing.T) {
	fx := newArchiveFx(t)
	plain := newOrdinary(t, fx.srv, "plain", model.AllPermissions())
	termOnly := newOrdinary(t, fx.srv, "term", model.Permissions{Terminal: true})
	hybrid := newArchiveCredential(t, fx.srv, "hybrid", func() model.Permissions { p := model.AllPermissions(); p.Archive = true; return p }(), 7)

	has := func(token string) bool {
		_, resp := rpcFrom(t, fx.srv, token, "", capToolsList)
		for _, n := range capToolNames(resp) {
			if n == "project_archive" {
				return true
			}
		}
		return false
	}
	if has(plain) || has(termOnly) {
		t.Fatal("没有归档位的令牌不应看到 project_archive")
	}
	if !has(fx.cred.Token) || !has(hybrid.Token) {
		t.Fatal("带归档位的令牌应看到 project_archive")
	}
	// 治理类全部权限不隐式带归档位：它与终端、运行预设一样，必须由用户单独授予。
	if model.AllPermissions().Archive || model.AllPermissions().AllowsTool("project_archive") {
		t.Fatal("AllPermissions 不得隐式带归档位")
	}
}

func TestArchiveToolIsRefusedWithoutTheBitEvenWhenCalledDirectly(t *testing.T) {
	fx := newArchiveFx(t)
	plain := newOrdinary(t, fx.srv, "plain", model.AllPermissions())
	text, isErr := fx.call(plain, map[string]any{"action": "plan", "project_id": 7})
	if !isErr || !strings.Contains(text, "not allowed") {
		t.Fatalf("没有归档位应被分发层拒绝: %v %s", isErr, text)
	}
	if got := fx.exp.called(); len(got) != 0 {
		t.Fatalf("不能走到导出器: %v", got)
	}
}

func TestArchiveToolNeedsAPlainDatabaseCredential(t *testing.T) {
	fx := newArchiveFx(t)
	raw, _ := json.Marshal(map[string]any{"action": "plan", "project_id": 7})
	token := strings.Repeat("a1b2c3d4", 8)
	good := &model.MCPCredential{ID: 5, Name: "x", Permissions: model.Permissions{Archive: true}, ArchiveProjects: model.UintList{7}}
	cases := map[string]*CredentialContext{
		"没有凭据上下文":             nil,
		"没有凭据快照（环境令牌 / 开放访问）": {CredentialName: "env:mcp", TokenString: token, Permissions: model.AllPermissions(), Source: "env_token"},
		"凭据没有归档位":             {CredentialID: 5, TokenString: token, Credential: &model.MCPCredential{ID: 5, Name: "x", Permissions: model.Permissions{Feedback: true}, ArchiveProjects: model.UintList{7}}, Source: "db_credential"},
		"能力 URL 凭据":           {CredentialID: 5, TokenString: token, Credential: func() *model.MCPCredential { c := *good; c.Capability = true; return &c }(), Source: "db_credential"},
		"OAuth 隐藏凭据":          {CredentialID: 5, TokenString: token, Credential: func() *model.MCPCredential { c := *good; c.Hidden = true; return &c }(), Source: "db_credential"},
		"OAuth 授权凭据":          {CredentialID: 5, TokenString: token, Credential: func() *model.MCPCredential { c := *good; c.OAuthSource = "grant:1"; return &c }(), Source: "db_credential"},
	}
	for name, cc := range cases {
		out, isErr, err := fx.srv.handleProjectArchive(context.Background(), cc, raw)
		if err != nil || !isErr {
			t.Fatalf("%s：应以 isError 拒绝: err=%v isErr=%v", name, err, isErr)
		}
		res, ok := out.(toolCallResult)
		if !ok || len(res.Content) != 1 {
			t.Fatalf("%s：应返回单条文本结果: %#v", name, out)
		}
		if code := fx.codeOf(res.Content[0].Text); code != "not_allowed" {
			t.Fatalf("%s：错误码应为 not_allowed，得到 %s", name, code)
		}
	}
	if got := fx.exp.called(); len(got) != 0 {
		t.Fatalf("不合格的凭据不能走到导出器: %v", got)
	}
}

// ---------- 项目名单 ----------

func TestArchiveToolProjectResolution(t *testing.T) {
	fx := newArchiveFx(t)
	single := newArchiveCredential(t, fx.srv, "single", model.Permissions{Archive: true}, 7)

	// 名单里只有一个项目：不写 project_id 也行。
	text, isErr := fx.call(single.Token, map[string]any{"action": "plan"})
	if isErr || !strings.Contains(text, `"project_id": 7`) {
		t.Fatalf("单项目名单应自动取它: %v %s", isErr, text)
	}
	// 名单里有多个项目：必须点名，错误里列出可选项。
	text, isErr = fx.call(fx.cred.Token, map[string]any{"action": "plan"})
	if !isErr || fx.codeOf(text) != "project_required" || !strings.Contains(text, "7") || !strings.Contains(text, "9") {
		t.Fatalf("多项目名单应要求 project_id: %v %s", isErr, text)
	}
	// 名单里有的项目：放行；project_id 写成字符串也认。
	for _, pid := range []any{9, "9"} {
		text, isErr = fx.call(fx.cred.Token, map[string]any{"action": "export", "project_id": pid})
		if isErr || !strings.Contains(text, `"project_id": 9`) {
			t.Fatalf("project_id=%v 应放行: %v %s", pid, isErr, text)
		}
	}
	// 没勾选任何项目：明确告诉用户去勾选（创建 / 更新时服务端不让这种凭据存在；这里是数据库被手工改动时的兜底）。
	raw, _ := json.Marshal(map[string]any{"action": "plan", "project_id": 7})
	out, isErr2, err := fx.srv.handleProjectArchive(context.Background(), &CredentialContext{
		CredentialID: 3, TokenString: strings.Repeat("a1b2c3d4", 8), Source: "db_credential", Permissions: model.Permissions{Archive: true},
		Credential: &model.MCPCredential{ID: 3, Name: "empty", Permissions: model.Permissions{Archive: true}},
	}, raw)
	if err != nil || !isErr2 {
		t.Fatalf("空名单应以 isError 拒绝: err=%v isErr=%v", err, isErr2)
	}
	if res, _ := out.(toolCallResult); len(res.Content) != 1 || fx.codeOf(res.Content[0].Text) != "no_projects" {
		t.Fatalf("空名单应给 no_projects: %#v", out)
	}
	// status 不需要项目（按 export_id 查这把令牌自己的导出）。
	text, isErr = fx.call(fx.cred.Token, map[string]any{"action": "status", "export_id": "exp-1"})
	if isErr || !strings.Contains(text, "exp-1") {
		t.Fatalf("status 不需要项目: %v %s", isErr, text)
	}
}

func TestArchiveToolRefusesProjectsOutsideTheList(t *testing.T) {
	fx := newArchiveFx(t)
	// 自报的 workflow_id / 目录 / 主机不影响放行：令牌的名单才是边界。
	text, isErr := fx.call(fx.cred.Token, map[string]any{
		"action": "export", "project_id": 8,
		"workflow_id": "wf-of-the-owner", "project_directory": "/srv/owner/project", "host_name": "owner-host",
	})
	if !isErr || fx.codeOf(text) != "project_not_allowed" {
		t.Fatalf("名单外的项目应被拒绝: %v %s", isErr, text)
	}
	if got := fx.exp.called(); len(got) != 0 {
		t.Fatalf("被拒绝的请求不能走到导出器: %v", got)
	}
	// 被拒绝的尝试进项目审计（deny），署名里带自报身份；同一原因重复不刷屏。
	for i := 0; i < 3; i++ {
		fx.call(fx.cred.Token, map[string]any{"action": "plan", "project_id": 8, "workflow_id": "wf-of-the-owner"})
	}
	// 署名（actor_label）不在去重键里：自报身份不同的重复尝试同样合并成一条。
	items := fx.denyAudits()
	if len(items) != 1 {
		t.Fatalf("同一令牌、同一项目、同一原因应合并为一条: %d", len(items))
	}
	ev := items[0]
	if ev.Result != model.AuditDeny || ev.ActorKind != "token" || ev.ProjectID != 8 {
		t.Fatalf("审计字段不对: %#v", ev)
	}
	if !strings.Contains(ev.ActorLabel, "nightly-backup") {
		t.Fatalf("署名应含令牌名称: %q", ev.ActorLabel)
	}
	if strings.Contains(ev.Detail, fx.cred.Token) {
		t.Fatal("审计不能含令牌")
	}
}

// ---------- 参数形状 ----------

func TestArchiveToolArgumentShapes(t *testing.T) {
	fx := newArchiveFx(t)
	tok := fx.cred.Token
	ok := func(args map[string]any) ArchiveRequest {
		t.Helper()
		args["project_id"] = 7
		text, isErr := fx.call(tok, args)
		if isErr {
			t.Fatalf("应放行: %v %s", args, text)
		}
		_, req := fx.exp.last()
		return req
	}
	// group 既可以是一个字符串，也可以是数组；空白与空串被丢掉。
	if req := ok(map[string]any{"action": "export", "group": "grp:abc"}); len(req.Groups) != 1 || req.Groups[0] != "grp:abc" {
		t.Fatalf("单个字符串的 group: %#v", req)
	}
	if req := ok(map[string]any{"action": "export", "group": []string{"grp:a", " ", "grp:b"}, "after_seq": "12"}); len(req.Groups) != 2 || req.AfterSeq != 12 {
		t.Fatalf("数组 group + 字符串 after_seq: %#v", req)
	}
	if req := ok(map[string]any{"action": "plan", "include": "tasks"}); len(req.Include) != 1 || req.Include[0] != "tasks" {
		t.Fatalf("单个字符串的 include: %#v", req)
	}
	if req := ok(map[string]any{"action": "plan", "include": []string{"tasks", "docs"}}); len(req.Include) != 2 {
		t.Fatalf("include 数组: %#v", req)
	}
	// 缺省动作是 plan；动作大小写与空白宽容。
	if text, isErr := fx.call(tok, map[string]any{"project_id": 7}); isErr || !strings.Contains(text, `"kind": "plan"`) {
		t.Fatalf("缺省动作应是 plan: %v %s", isErr, text)
	}
	if text, isErr := fx.call(tok, map[string]any{"project_id": 7, "action": "  EXPORT "}); isErr || !strings.Contains(text, "exp-1") {
		t.Fatalf("动作应宽容大小写: %v %s", isErr, text)
	}
	// 错误形状：给出稳定的错误码。
	for name, args := range map[string]map[string]any{
		"未知动作":            {"action": "delete", "project_id": 7},
		"负的 after_seq":    {"action": "export", "project_id": 7, "after_seq": -1},
		"project_id 为 0":  {"action": "plan", "project_id": 0},
		"project_id 不是整数": {"action": "plan", "project_id": "seven"},
	} {
		text, isErr := fx.call(tok, args)
		if !isErr {
			t.Fatalf("%s：应被拒绝: %s", name, text)
		}
		// 不是整数的 project_id 在解码阶段就失败（bad_request），其余是各自的码。
		if c := fx.codeOf(text); c != "bad_action" && c != "bad_request" {
			t.Fatalf("%s：错误码应是 bad_action / bad_request，得到 %s", name, c)
		}
	}
}

// ---------- 增量（since）的参数规则 ----------

func TestArchiveToolSinceShapes(t *testing.T) {
	fx := newArchiveFx(t)
	tok := fx.cred.Token

	// export + since：交给导出方的请求带着去掉空白的 since，范围字段全空。
	text, isErr := fx.call(tok, map[string]any{"project_id": 7, "action": "export", "since": "  bl-0123456789abcdef0123  "})
	if isErr {
		t.Fatalf("export + since 应放行: %s", text)
	}
	if _, req := fx.exp.last(); req.Since != "bl-0123456789abcdef0123" || len(req.Include) != 0 || len(req.Groups) != 0 || req.AfterSeq != 0 {
		t.Fatalf("since 应原样（去空白）交给导出方且不带范围: %#v", req)
	}

	// 空白的 since 等于没写：这是一次完整导出。
	if text, isErr := fx.call(tok, map[string]any{"project_id": 7, "action": "export", "since": "   "}); isErr {
		t.Fatalf("空白 since 应当作没写: %s", text)
	}
	if _, req := fx.exp.last(); req.Since != "" {
		t.Fatalf("空白 since 不该传下去: %#v", req)
	}

	// after_seq 写成 0 不算「带了范围」（与不写等价）。
	if text, isErr := fx.call(tok, map[string]any{"project_id": 7, "action": "export", "since": "bl-x", "after_seq": 0}); isErr {
		t.Fatalf("since + after_seq=0 应放行: %s", text)
	}

	// 过长的 since 被截断到 80 个字符（带省略号）：不会把任意长的输入塞进审计与错误信息；
	// 截断后的内容不可能对上任何基线，导出方会如实说「基线不存在」。
	long := strings.Repeat("长", 500)
	if text, isErr := fx.call(tok, map[string]any{"project_id": 7, "action": "export", "since": long}); isErr {
		t.Fatalf("过长的 since 应交给导出方判断（它会说基线不存在）: %s", text)
	}
	if _, req := fx.exp.last(); len([]rune(req.Since)) != 81 || !strings.HasSuffix(req.Since, "…") {
		t.Fatalf("过长的 since 应截断到 80 个字符并带省略号，得到 %d 个字符", len([]rune(req.Since)))
	}

	// 与范围同用：since_conflict，而且导出方根本没被调用。
	before := len(fx.exp.called())
	for name, extra := range map[string]map[string]any{
		"include":   {"include": []string{"tasks"}},
		"group":     {"group": "grp:abc"},
		"after_seq": {"after_seq": 5},
		"group+seq": {"group": []string{"grp:a"}, "after_seq": 3},
	} {
		args := map[string]any{"project_id": 7, "action": "export", "since": "bl-x"}
		for k, v := range extra {
			args[k] = v
		}
		text, isErr := fx.call(tok, args)
		if !isErr {
			t.Fatalf("since + %s 应被拒绝: %s", name, text)
		}
		if c := fx.codeOf(text); c != "since_conflict" {
			t.Fatalf("since + %s 的错误码应是 since_conflict，得到 %s", name, c)
		}
	}
	if got := len(fx.exp.called()); got != before {
		t.Fatalf("被拒绝的 since 调用不该到达导出方: 调用前 %d 次，调用后 %d 次", before, got)
	}

	// plan 是对「完整导出」的只读预览，不接受 since：明说，而不是悄悄忽略后给出一份与增量无关的预览。
	text, isErr = fx.call(tok, map[string]any{"project_id": 7, "action": "plan", "since": "bl-x"})
	if !isErr {
		t.Fatalf("plan + since 应被拒绝: %s", text)
	}
	if c := fx.codeOf(text); c != "bad_request" {
		t.Fatalf("plan + since 的错误码应是 bad_request，得到 %s", c)
	}
	if got := len(fx.exp.called()); got != before {
		t.Fatalf("被拒绝的 since 调用不该到达导出方: 调用前 %d 次，调用后 %d 次", before, got)
	}

	// since 不是字符串：解码阶段就拒绝。
	text, isErr = fx.call(tok, map[string]any{"project_id": 7, "action": "export", "since": 12})
	if !isErr || fx.codeOf(text) != "bad_request" {
		t.Fatalf("数字 since 应被拒绝为 bad_request: %v %s", isErr, text)
	}
}

func TestArchiveToolActorSignatureAndTokenHash(t *testing.T) {
	fx := newArchiveFx(t)
	text, isErr := fx.call(fx.cred.Token, map[string]any{
		"action": "export", "project_id": 7,
		"workflow_id": "wf-backup", "project_directory": "/srv/backup", "host_name": "nas-1",
	})
	if isErr {
		t.Fatal(text)
	}
	actor, req := fx.exp.last()
	if req.ProjectID != 7 {
		t.Fatalf("项目: %#v", req)
	}
	if actor.CredentialID != fx.cred.ID || actor.CredentialName != "nightly-backup" {
		t.Fatalf("凭据: %#v", actor)
	}
	for _, want := range []string{"nightly-backup", "wf-backup", "/srv/backup", "nas-1"} {
		if !strings.Contains(actor.Label, want) {
			t.Fatalf("署名 %q 应含 %q", actor.Label, want)
		}
	}
	sum := sha256.Sum256([]byte(fx.cred.Token))
	if actor.TokenSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("应带令牌的 SHA-256: %q", actor.TokenSHA256)
	}
	if strings.Contains(actor.Label, fx.cred.Token) || strings.Contains(text, fx.cred.Token) {
		t.Fatal("令牌不能出现在署名或返回里")
	}
	if actor.RemoteIP != "198.51.100.7" {
		t.Fatalf("来源 IP: %q", actor.RemoteIP)
	}
	// 自报的东西过长会被截断，不能撑爆审计。
	fx.call(fx.cred.Token, map[string]any{"action": "plan", "project_id": 7, "workflow_id": strings.Repeat("长", 500)})
	actor, _ = fx.exp.last()
	if n := len([]rune(actor.Label)); n > 200 {
		t.Fatalf("署名应被截断: %d", n)
	}
}

func TestArchiveToolRefusesWeakTokensAtRuntime(t *testing.T) {
	fx := newArchiveFx(t)
	raw, _ := json.Marshal(map[string]any{"action": "plan", "project_id": 7})
	for name, token := range map[string]string{"空令牌": "", "太短": "short-token", "占位符": "changeme-changeme-changeme-changeme-changeme"} {
		out, isErr, err := fx.srv.handleProjectArchive(context.Background(), &CredentialContext{
			CredentialID: 1, TokenString: token, Source: "db_credential", Permissions: model.Permissions{Archive: true},
			Credential: &model.MCPCredential{ID: 1, Name: "weak", Permissions: model.Permissions{Archive: true}, ArchiveProjects: model.UintList{7}},
		}, raw)
		if err != nil || !isErr {
			t.Fatalf("%s：应以 isError 拒绝: err=%v isErr=%v", name, err, isErr)
		}
		res, _ := out.(toolCallResult)
		if len(res.Content) != 1 || fx.codeOf(res.Content[0].Text) != "weak_token" {
			t.Fatalf("%s：错误码应为 weak_token: %#v", name, out)
		}
	}
	if got := fx.exp.called(); len(got) != 0 {
		t.Fatalf("弱令牌不能走到导出器: %v", got)
	}
}

// ---------- 错误透传 ----------

func TestArchiveToolPassesExporterErrors(t *testing.T) {
	fx := newArchiveFx(t)
	fx.exp.issue = &archiveCoded{"rate_limited", "这把令牌每小时最多 6 次导出，请稍后再试"}
	text, isErr := fx.call(fx.cred.Token, map[string]any{"action": "export", "project_id": 7})
	if !isErr || fx.codeOf(text) != "rate_limited" || !strings.Contains(text, "6 次") {
		t.Fatalf("带码的错误应原样透传: %v %s", isErr, text)
	}
	fx.exp.planErr = errors.New("boom")
	text, isErr = fx.call(fx.cred.Token, map[string]any{"action": "plan", "project_id": 7})
	if !isErr || !strings.Contains(text, "boom") {
		t.Fatalf("不带码的错误应作为工具错误返回: %v %s", isErr, text)
	}
}

func TestArchiveToolWithoutExporterSaysSo(t *testing.T) {
	srv, _ := setupWorkItemMCP(t)
	cred := newArchiveCredential(t, srv, "bk", model.Permissions{Archive: true}, 7)
	fx := &archiveFx{t: t, srv: srv}
	text, isErr := fx.call(cred.Token, map[string]any{"action": "plan"})
	if !isErr || fx.codeOf(text) != "archive_unavailable" {
		t.Fatalf("没有导出器应明确说不可用: %v %s", isErr, text)
	}
}

// ---------- 档位与指引 ----------

func TestArchiveTierAndInstructions(t *testing.T) {
	for _, tc := range []struct {
		name string
		perm model.Permissions
		want string
	}{
		{"只有归档", model.Permissions{Archive: true}, TierArchive},
		{"归档 + 治理", model.Permissions{Archive: true, Feedback: true}, TierRelayMesh},
		{"归档 + 终端", model.Permissions{Archive: true, Terminal: true}, TierExecMesh},
		{"归档 + 治理 + 终端", model.Permissions{Archive: true, Feedback: true, Terminal: true}, TierHybrid},
		{"什么都没有", model.Permissions{}, TierNone},
	} {
		if got := TierForPermissions(tc.perm); got != tc.want {
			t.Errorf("%s：档位应为 %s，得到 %s", tc.name, tc.want, got)
		}
	}

	srv, _ := setupWorkItemMCP(t)
	ctx := context.Background()
	only := srv.InstructionsForPermissions(ctx, model.Permissions{Archive: true})
	if !strings.Contains(only, "project_archive") || strings.Contains(only, "interactive_feedback") {
		t.Fatalf("纯备份令牌的指引应只讲 project_archive、不含治理文本:\n%s", only)
	}
	for _, want := range []string{"plan", "export", "status", "curl", "429", "不要贴进对话"} {
		if !strings.Contains(only, want) {
			t.Errorf("指引应提到 %q", want)
		}
	}
	gov := srv.InstructionsForPermissions(ctx, func() model.Permissions { p := model.AllPermissions(); p.Archive = true; return p }())
	if !strings.Contains(gov, "9c.") || !strings.Contains(gov, "project_archive") {
		t.Fatal("治理档令牌带归档位时指引应追加 9c 一节")
	}
	if plain := srv.InstructionsForPermissions(ctx, model.AllPermissions()); strings.Contains(plain, "project_archive") {
		t.Fatal("没有归档位的令牌不应收到归档指引")
	}
	exec := srv.InstructionsForPermissions(ctx, model.Permissions{Terminal: true, Archive: true})
	if !strings.Contains(exec, "project_archive") || !strings.Contains(exec, "terminal_exec") {
		t.Fatal("ExecMesh 档带归档位时应同时有终端与归档指引")
	}
}

// ---------- 下载端点解析令牌 ----------

func TestArchiveCredentialResolver(t *testing.T) {
	fx := newArchiveFx(t)
	ctx := context.Background()

	cc, err := fx.srv.ArchiveCredential(ctx, fx.cred.Token, "198.51.100.7")
	if err != nil || cc == nil || cc.Credential == nil || cc.CredentialID != fx.cred.ID || cc.TokenString != fx.cred.Token || cc.RemoteIP != "198.51.100.7" {
		t.Fatalf("有效的普通凭据应通过: %v %#v", err, cc)
	}
	for name, token := range map[string]string{"空": "", "未知": strings.Repeat("ab", 32), "OAuth 形状": "rmo_" + strings.Repeat("ab", 32)} {
		if _, err := fx.srv.ArchiveCredential(ctx, token, "198.51.100.7"); err == nil {
			t.Fatalf("%s令牌应被拒绝", name)
		}
	}
	// 能力 URL 凭据只能走它自己的网址。
	if _, capTok := newCapability(t, fx.srv, "cap", nil); capTok != "" {
		if _, err := fx.srv.ArchiveCredential(ctx, capTok, "198.51.100.7"); err == nil {
			t.Fatal("能力 URL 令牌不能用在下载端点")
		}
	}
	// 停用 / 来源白名单与 MCP 通道同一套规则。
	if _, err := fx.srv.store.UpdateCredential(ctx, fx.cred.ID, map[string]any{"is_active": false}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.ArchiveCredential(ctx, fx.cred.Token, "198.51.100.7"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("停用的凭据应被拒绝: %v", err)
	}
	if _, err := fx.srv.store.UpdateCredential(ctx, fx.cred.ID, map[string]any{"is_active": true, "allowed_cidrs": model.StringList{"10.0.0.0/8"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.ArchiveCredential(ctx, fx.cred.Token, "198.51.100.7"); err == nil || !strings.Contains(err.Error(), "source address") {
		t.Fatalf("来源不在白名单应被拒绝: %v", err)
	}
	if _, err := fx.srv.ArchiveCredential(ctx, fx.cred.Token, "10.1.2.3"); err != nil {
		t.Fatalf("白名单内的来源应通过: %v", err)
	}
}
