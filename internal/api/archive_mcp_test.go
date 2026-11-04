package api

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// #272：MCP 令牌导出项目归档。整条链路：令牌带「项目归档导出」位 + 项目名单 → project_archive 的 plan / export / status →
// 一次性票据下载（Bearer + 票据）→ 包能被 Verify 核对 → 审计署名「令牌 + 自报身份」。
// 这里覆盖：位关着 / 项目不在名单 / 票据过期 / 复用 / 换令牌 / 并发 / 失败重试 / 限额 / include 子集 / 授权管理（解锁、审计）。

// unlockHeaders 是「登录 + 刚解锁」的请求头：授予项目归档导出权限需要二次解锁。
func (e *archiveEnv) unlockHeaders(t *testing.T) []string {
	t.Helper()
	return append(append([]string{}, e.auth()...), "X-Terminal-Unlock", wiredUnlock(t, e.srv, e.tok))
}

// newBackupToken 建一把带归档位、名单为 projects 的令牌，返回完整令牌与凭据编号。
func (e *archiveEnv) newBackupToken(t *testing.T, name string, projects ...int) (token, id string) {
	t.Helper()
	res := wiredCall(e.srv, "POST", "/api/v1/credentials", map[string]any{
		"name": name, "permissions": map[string]any{"archive": true}, "archive_projects": projects,
	}, e.unlockHeaders(t)...)
	if res.Code != http.StatusOK || res.str("token") == "" {
		t.Fatalf("创建备份令牌 %s: %d %s", name, res.Code, res.Raw)
	}
	return res.str("token"), credID(t, res)
}

func (e *archiveEnv) newProject(t *testing.T, name, slug string) int {
	t.Helper()
	res := wiredCall(e.srv, "POST", "/api/v1/projects", map[string]any{
		"name": name, "slug": slug, "dirs": []map[string]any{{"host_name": "h", "project_directory": "/code/" + slug}},
	}, e.auth()...)
	if res.Code != http.StatusCreated {
		t.Fatalf("创建项目 %s: %d %s", slug, res.Code, res.Raw)
	}
	return int(res.Body["project"].(map[string]any)["id"].(float64))
}

// tool 以令牌调用 project_archive；返回解析后的 JSON、原文与 isError（JSON-RPC 层的错误也算 isError）。
func (e *archiveEnv) tool(t *testing.T, token string, args map[string]any) (map[string]any, string, bool) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "project_archive", "arguments": args},
	})
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.7:4040"
	w := httptest.NewRecorder()
	e.srv.Engine().ServeHTTP(w, req)
	var rpc struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rpc); err != nil {
		t.Fatalf("MCP 响应不是 JSON-RPC: %v %s", err, w.Body.String())
	}
	if rpc.Error != nil {
		return nil, rpc.Error.Message, true
	}
	if len(rpc.Result.Content) == 0 {
		t.Fatalf("MCP 响应没有内容: %s", w.Body.String())
	}
	text := rpc.Result.Content[0].Text
	var parsed map[string]any
	_ = json.Unmarshal([]byte(text), &parsed)
	return parsed, text, rpc.Result.IsError
}

// mustTool 调用并要求成功。
func (e *archiveEnv) mustTool(t *testing.T, token string, args map[string]any) map[string]any {
	t.Helper()
	res, text, isErr := e.tool(t, token, args)
	if isErr || res == nil {
		t.Fatalf("project_archive %v 应成功: %s", args, text)
	}
	return res
}

// toolCode 调用并要求被拒绝，返回错误码。
func (e *archiveEnv) toolCode(t *testing.T, token string, args map[string]any) (string, string) {
	t.Helper()
	res, text, isErr := e.tool(t, token, args)
	if !isErr {
		t.Fatalf("project_archive %v 应被拒绝: %s", args, text)
	}
	errObj, _ := res["error"].(map[string]any)
	code, _ := errObj["code"].(string)
	return code, text
}

// fetch 用令牌（可为空）请求下载网址；Accept-Encoding: gzip 用来确认归档不会被二次压缩。
func (e *archiveEnv) fetch(t *testing.T, rawURL, token string) *httptest.ResponseRecorder {
	t.Helper()
	u, err := neturl.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, u.RequestURI(), nil)
	req.RemoteAddr = "198.51.100.7:4040"
	req.Header.Set("Accept-Encoding", "gzip")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	e.srv.Engine().ServeHTTP(w, req)
	return w
}

func downloadCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var p struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || p.Code == "" || p.Error == "" {
		t.Fatalf("下载被拒绝时应是带 code 与 error 的 JSON: %d %v %s", w.Code, err, w.Body.String())
	}
	return p.Code
}

func readZipEntries(t *testing.T, data []byte) map[string][]byte {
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
		rc.Close()
		out[f.Name] = b
	}
	return out
}

func sha256hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (e *archiveEnv) auditAction(t *testing.T, pid int, action string) []map[string]any {
	t.Helper()
	res := wiredCall(e.srv, "GET", "/api/v1/audit?project="+strconv.Itoa(pid)+"&action="+action, nil, e.auth()...)
	if res.Code != http.StatusOK {
		t.Fatalf("读审计 %s: %d %s", action, res.Code, res.Raw)
	}
	var out []map[string]any
	for _, it := range res.Body["items"].([]any) {
		out = append(out, it.(map[string]any))
	}
	return out
}

func detailOf(t *testing.T, ev map[string]any) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal([]byte(ev["detail"].(string)), &d); err != nil {
		t.Fatalf("detail 不是 JSON: %v", err)
	}
	return d
}

// ---------- 整条链路 ----------

func TestArchiveMCP_PlanExportDownloadStatusAndAudit(t *testing.T) {
	e := newArchiveEnv(t)
	token, id := e.newBackupToken(t, "nightly-backup", e.pid)
	cid, _ := strconv.ParseUint(id, 10, 64)

	// plan：只读预览（名单里只有一个项目，不写 project_id 也行）。
	plan := e.mustTool(t, token, map[string]any{"action": "plan"})
	if plan["format"] != archive.FormatName || int(plan["format_version"].(float64)) != archive.FormatVersion {
		t.Fatalf("plan 应带格式与版本: %v", plan)
	}
	planCounts, _ := plan["counts"].(map[string]any)
	if _, ok := plan["limits"].(map[string]any); !ok {
		t.Fatalf("plan 应带限额: %v", plan)
	}
	if len(e.srv.handler.archives.list(uint(cid))) != 0 {
		t.Fatal("plan 不登记任何东西")
	}

	// export：登记并拿到一次性下载网址与现成的 curl 命令。令牌本身不出现在任何返回里。
	exp, raw, _ := e.tool(t, token, map[string]any{
		"action": "export", "workflow_id": "wf-backup-script", "project_directory": "/srv/backup", "host_name": "nas-1",
	})
	if exp == nil {
		t.Fatalf("export 应成功: %s", raw)
	}
	if strings.Contains(raw, token) {
		t.Fatal("令牌不能出现在 export 的返回里")
	}
	url, _ := exp["download_url"].(string)
	exportID, _ := exp["export_id"].(string)
	if !strings.HasPrefix(url, "http://example.com/api/v1/archive/download?ticket=") || exportID == "" || exp["state"] != "issued" {
		t.Fatalf("export 返回不对: %v", exp)
	}
	curl, _ := exp["curl"].(string)
	if !strings.Contains(curl, "$RELAYMESH_TOKEN") || !strings.Contains(curl, url) || !strings.Contains(curl, exp["file_name"].(string)) {
		t.Fatalf("curl 命令应引用环境变量并带下载网址: %s", curl)
	}
	if int(exp["expires_in_seconds"].(float64)) != 600 {
		t.Fatalf("票据有效期应是 10 分钟: %v", exp["expires_in_seconds"])
	}
	if exp["expected"].(map[string]any)["counts"] == nil {
		t.Fatalf("export 应带预期条数: %v", exp)
	}

	// 下载：200、zip、不被 gzip、不缓存。
	w := e.fetch(t, url, token)
	if w.Code != http.StatusOK {
		t.Fatalf("下载: %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Content-Type") != "application/zip" || w.Header().Get("Content-Encoding") != "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("响应头不对: %v", w.Header())
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.Contains(cd, exp["file_name"].(string)) {
		t.Fatalf("文件名应与 export 返回一致: %s", cd)
	}
	data := w.Body.Bytes()
	m, probs := archive.Verify(bytes.NewReader(data), int64(len(data)))
	if len(probs) != 0 {
		t.Fatalf("下载的包应通过 Verify: %v", probs)
	}
	// plan 的条数与真正导出的条数一致。
	var gotCounts map[string]any
	rawCounts, _ := json.Marshal(m.Counts)
	_ = json.Unmarshal(rawCounts, &gotCounts)
	if !reflect.DeepEqual(planCounts, gotCounts) {
		t.Fatalf("plan 的条数应与导出一致:\nplan   %v\nexport %v", planCounts, gotCounts)
	}
	if m.Counts.GroupMessages != 5 || m.Counts.Tasks != 1 || m.Counts.Docs != 1 || m.Counts.Inbox != 1 || m.Counts.Confirms != 1 {
		t.Fatalf("导出内容不对: %+v", m.Counts)
	}

	// status：完成、带清单哈希与整包哈希，与自己算的一致。
	st := e.mustTool(t, token, map[string]any{"action": "status", "export_id": exportID})
	entries := readZipEntries(t, data)
	if st["state"] != "done" || st["manifest_sha256"] != sha256hex(entries[archive.ManifestName]) || st["zip_sha256"] != sha256hex(data) || int(st["bytes"].(float64)) != len(data) {
		t.Fatalf("status 应是 done 并带与下载物一致的哈希与字节数: %v（实际 %d 字节）", st, len(data))
	}
	if wm, _ := st["watermark"].(map[string]any); wm == nil || wm["group_last_seq"] == nil {
		t.Fatalf("status 应带水位: %v", st)
	}
	list := e.mustTool(t, token, map[string]any{"action": "status"})
	if items, _ := list["exports"].([]any); len(items) != 1 {
		t.Fatalf("不带 export_id 应列出最近的导出: %v", list)
	}

	// 同一个网址只能完整取一次。
	if again := e.fetch(t, url, token); again.Code != http.StatusGone || downloadCode(t, again) != "ticket_used" {
		t.Fatalf("取完之后再用应 410 ticket_used: %d %s", again.Code, again.Body.String())
	}

	// 审计：署名是令牌名称 + 自报身份，via=mcp，带范围与哈希；不含正文、令牌、票据。
	events := e.auditAction(t, e.pid, "project.export")
	if len(events) != 1 {
		t.Fatalf("应有 1 条导出审计: %v", events)
	}
	ev := events[0]
	if ev["actor_kind"] != "token" || ev["result"] != "allow" {
		t.Fatalf("审计的操作者应是令牌: %v", ev)
	}
	label, _ := ev["actor_label"].(string)
	for _, want := range []string{"nightly-backup", "wf-backup-script", "/srv/backup", "nas-1"} {
		if !strings.Contains(label, want) {
			t.Fatalf("署名 %q 应含 %q", label, want)
		}
	}
	d := detailOf(t, ev)
	if d["via"] != "mcp" || d["complete"] != true || d["export_id"] != exportID || d["manifest_sha256"] != st["manifest_sha256"] || d["watermark"] == nil {
		t.Fatalf("审计详情不对: %v", d)
	}
	rawEv, _ := json.Marshal(ev)
	ticket := strings.TrimPrefix(url[strings.Index(url, "ticket="):], "ticket=")
	for _, leak := range []string{"归档正文标记", "群消息 1", "用户追加一条", "归档任务", token, ticket} {
		if strings.Contains(string(rawEv), leak) {
			t.Fatalf("审计里不能有 %q: %s", leak, rawEv)
		}
	}
}

// ---------- include 子集 / 续导 / 参数 ----------

func TestArchiveMCP_IncludeSubsetAndGroupResume(t *testing.T) {
	e := newArchiveEnv(t)
	token, _ := e.newBackupToken(t, "partial-backup", e.pid)

	exp := e.mustTool(t, token, map[string]any{"action": "export", "include": []string{"tasks", "confirms"}})
	if got := exp["include"]; !reflect.DeepEqual(got, []any{"workflows", "tasks", "confirms"}) {
		t.Fatalf("include 应规整成固定顺序并带上 workflows: %v", got)
	}
	if !strings.Contains(exp["file_name"].(string), "-partial") {
		t.Fatalf("部分导出的文件名应带 -partial: %v", exp["file_name"])
	}
	w := e.fetch(t, exp["download_url"].(string), token)
	if w.Code != http.StatusOK {
		t.Fatalf("下载: %d %s", w.Code, w.Body.String())
	}
	m, probs := archive.Verify(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if len(probs) != 0 {
		t.Fatalf("部分导出的包也应通过 Verify: %v", probs)
	}
	if !reflect.DeepEqual(m.Scope.Include, []string{"workflows", "tasks", "confirms"}) || m.Counts.Tasks != 1 || m.Counts.Confirms != 1 || m.Counts.GroupMessages != 0 || m.Counts.Docs != 0 || m.Counts.Inbox != 0 {
		t.Fatalf("清单应标明部分导出且只有选中的类别: scope=%+v counts=%+v", m.Scope, m.Counts)
	}
	for name := range readZipEntries(t, w.Body.Bytes()) {
		if strings.HasPrefix(name, "groups/") || strings.HasPrefix(name, "docs/") || strings.HasPrefix(name, "sessions/") || name == "inbox-user.jsonl" {
			t.Fatalf("没选的类别不能出现在包里: %s", name)
		}
	}

	// 群消息续导：group + after_seq（seq 是每个群各自的序号）。
	resume := e.mustTool(t, token, map[string]any{"action": "export", "group": "grp:arch0001", "after_seq": 3, "include": []string{"groups"}})
	w = e.fetch(t, resume["download_url"].(string), token)
	if w.Code != http.StatusOK {
		t.Fatalf("续导下载: %d %s", w.Code, w.Body.String())
	}
	m, probs = archive.Verify(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if len(probs) != 0 || m.Counts.GroupMessages != 2 || m.Scope.AfterSeq != 3 || m.Watermark.GroupLastSeq["grp:arch0001"] != 5 {
		t.Fatalf("续导应只有 seq 4、5，并记下水位: %v %+v %+v", probs, m.Counts, m.Watermark)
	}

	// 参数错误：在 export 登记时就报，不会发出一张注定失败的票据。
	for name, tc := range map[string]struct {
		args map[string]any
		code string
	}{
		"after_seq 没有 group": {map[string]any{"action": "export", "after_seq": 2}, "bad_request"},
		"未知的群":               {map[string]any{"action": "export", "group": "grp:nope"}, "group_unknown"},
		"未知的类别":              {map[string]any{"action": "export", "include": []string{"secrets"}}, "bad_request"},
		"没选群却指定群":            {map[string]any{"action": "export", "include": []string{"tasks"}, "group": "grp:arch0001"}, "bad_request"},
		"项目不存在（但在名单里的话先查名单）": {map[string]any{"action": "plan", "project_id": 99999}, "project_not_allowed"},
	} {
		if code, text := e.toolCode(t, token, tc.args); code != tc.code {
			t.Errorf("%s：错误码应为 %s，得到 %s（%s）", name, tc.code, code, text)
		}
	}
	if n := len(e.srv.handler.archives.list(mustCredID(t, e, "partial-backup"))); n != 2 {
		t.Fatalf("参数错误不应登记导出（应只有前面成功的 2 次）: %d", n)
	}
}

func mustCredID(t *testing.T, e *archiveEnv, name string) uint {
	t.Helper()
	list, err := e.srv.store.ListCredentials(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.Name == name {
			return c.ID
		}
	}
	t.Fatalf("没有名为 %s 的凭据", name)
	return 0
}

// ---------- 访问控制 ----------

func TestArchiveMCP_BitAndProjectListAreTheBoundary(t *testing.T) {
	e := newArchiveEnv(t)
	other := e.newProject(t, "另一个项目", "other")
	token, id := e.newBackupToken(t, "backup-a", e.pid)

	// 没有归档位的令牌（普通治理令牌）：工具看不到，直接调用也被分发层拒绝。
	plain := wiredCall(e.srv, "POST", "/api/v1/credentials", map[string]any{"name": "plain", "permissions": map[string]any{"feedback": true, "sessions": true}}, e.auth()...)
	if plain.Code != http.StatusOK {
		t.Fatal(plain.Raw)
	}
	if _, text, isErr := e.tool(t, plain.str("token"), map[string]any{"action": "plan", "project_id": e.pid}); !isErr || !strings.Contains(text, "not allowed") {
		t.Fatalf("没有归档位应被拒绝: %v %s", isErr, text)
	}

	// 项目不在这把令牌的名单里：拒绝，自报的工作流 / 目录不起作用，并留一条 deny 审计。
	code, _ := e.toolCode(t, token, map[string]any{"action": "export", "project_id": other, "workflow_id": "wf-a", "project_directory": "/code/other"})
	if code != "project_not_allowed" {
		t.Fatalf("名单外的项目应 project_not_allowed: %s", code)
	}
	deny := e.auditAction(t, other, "project.export")
	if len(deny) != 1 || deny[0]["result"] != "deny" || deny[0]["actor_kind"] != "token" {
		t.Fatalf("应有一条 deny 审计: %v", deny)
	}

	// 下载只认请求头里的令牌：没有头、JWT、查询串里的令牌都不行。
	exp := e.mustTool(t, token, map[string]any{"action": "export"})
	url := exp["download_url"].(string)
	if w := e.fetch(t, url, ""); w.Code != http.StatusUnauthorized || downloadCode(t, w) != "unauthorized" {
		t.Fatalf("没有 Authorization 头应 401: %d %s", w.Code, w.Body.String())
	}
	if w := e.fetch(t, url, e.tok); w.Code != http.StatusUnauthorized {
		t.Fatalf("登录的 JWT 不是归档令牌，应 401: %d %s", w.Code, w.Body.String())
	}
	if w := e.fetch(t, url+"&token="+token, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("查询串里的令牌不被接受: %d %s", w.Code, w.Body.String())
	}
	if w := e.fetch(t, url+"x", token); w.Code != http.StatusNotFound || downloadCode(t, w) != "ticket_unknown" {
		t.Fatalf("不对的票据应 404: %d %s", w.Code, w.Body.String())
	}
	if w := e.fetch(t, archiveDownloadPath, token); w.Code != http.StatusBadRequest || downloadCode(t, w) != "ticket_required" {
		t.Fatalf("缺票据应 400: %d %s", w.Code, w.Body.String())
	}

	// 另一把同样带归档位、同一个项目的令牌：拿到网址也取不走（票据绑定令牌）。
	other2, _ := e.newBackupToken(t, "backup-b", e.pid)
	if w := e.fetch(t, url, other2); w.Code != http.StatusForbidden || downloadCode(t, w) != "ticket_not_yours" {
		t.Fatalf("别的令牌不能用这张票据: %d %s", w.Code, w.Body.String())
	}
	// ……它也看不到别人的导出。
	if code, _ := e.toolCode(t, other2, map[string]any{"action": "status", "export_id": exp["export_id"].(string)}); code != "export_not_found" {
		t.Fatalf("别的令牌不能查看这次导出: %s", code)
	}

	// 名单被收窄之后：这张票据作废（下载时再核一遍名单）。
	res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"archive_projects": []int{other}}, e.unlockHeaders(t)...)
	if res.Code != http.StatusOK {
		t.Fatalf("改名单: %d %s", res.Code, res.Raw)
	}
	if w := e.fetch(t, url, token); w.Code != http.StatusForbidden || downloadCode(t, w) != "project_not_allowed" {
		t.Fatalf("项目不在名单里了应 403: %d %s", w.Code, w.Body.String())
	}
	// 下载阶段的拒绝也留痕：令牌署名、via=mcp、stage=download、原因代码；不含票据与令牌。
	var denyCodes []string
	for _, ev := range e.auditAction(t, e.pid, "project.export") {
		d := detailOf(t, ev)
		if ev["result"] != "deny" || ev["actor_kind"] != "token" || d["via"] != "mcp" || d["stage"] != "download" {
			t.Fatalf("下载阶段的拒绝应是令牌署名的 deny（via=mcp、stage=download）: %v", ev)
		}
		if raw, _ := json.Marshal(ev); strings.Contains(string(raw), "ticket=") || strings.Contains(string(raw), token) || strings.Contains(string(raw), other2) {
			t.Fatalf("审计里不该有票据或令牌: %s", raw)
		}
		code, _ := d["code"].(string)
		denyCodes = append(denyCodes, code)
	}
	sort.Strings(denyCodes)
	if !reflect.DeepEqual(denyCodes, []string{"project_not_allowed", "ticket_not_yours"}) {
		t.Fatalf("下载阶段两次拒绝（别的令牌拿票据、名单被收窄）都应留痕: %v", denyCodes)
	}
	// 关掉归档位：同样拒绝。
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"permissions": map[string]any{"feedback": true}}, e.auth()...); res.Code != http.StatusOK {
		t.Fatalf("关位: %d %s", res.Code, res.Raw)
	}
	if w := e.fetch(t, url, token); w.Code != http.StatusForbidden || downloadCode(t, w) != "not_allowed" {
		t.Fatalf("没有归档位应 403: %d %s", w.Code, w.Body.String())
	}
}

func TestArchiveMCP_DisabledOrRegeneratedTokenCannotDownload(t *testing.T) {
	e := newArchiveEnv(t)
	token, id := e.newBackupToken(t, "backup-a", e.pid)
	exp := e.mustTool(t, token, map[string]any{"action": "export"})
	url := exp["download_url"].(string)

	// 停用 = 刹车，只需登录；停用后下载被拒绝。
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"is_active": false}, e.auth()...); res.Code != http.StatusOK {
		t.Fatalf("停用: %d %s", res.Code, res.Raw)
	}
	if w := e.fetch(t, url, token); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "disabled") {
		t.Fatalf("停用的令牌不能下载: %d %s", w.Code, w.Body.String())
	}
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"is_active": true}, e.unlockHeaders(t)...); res.Code != http.StatusOK {
		t.Fatalf("重新启用: %d %s", res.Code, res.Raw)
	}

	// 重新生成令牌：旧令牌立即失效；新令牌虽然是同一个凭据，也取不走旧令牌的票据。
	res := wiredCall(e.srv, "POST", "/api/v1/credentials/"+id+"/regenerate", nil, e.unlockHeaders(t)...)
	if res.Code != http.StatusOK || res.str("token") == "" {
		t.Fatalf("重新生成: %d %s", res.Code, res.Raw)
	}
	fresh := res.str("token")
	if w := e.fetch(t, url, token); w.Code != http.StatusUnauthorized {
		t.Fatalf("旧令牌应失效: %d %s", w.Code, w.Body.String())
	}
	if w := e.fetch(t, url, fresh); w.Code != http.StatusForbidden || downloadCode(t, w) != "ticket_not_yours" {
		t.Fatalf("新令牌不能用旧令牌的票据: %d %s", w.Code, w.Body.String())
	}
	// 新令牌自己登记的导出可以取。
	exp2 := e.mustTool(t, fresh, map[string]any{"action": "export"})
	if w := e.fetch(t, exp2["download_url"].(string), fresh); w.Code != http.StatusOK {
		t.Fatalf("新令牌自己的票据应能下载: %d %s", w.Code, w.Body.String())
	}
}

// 令牌强度在下载时再核一遍：令牌后来被判定为弱（或库被手工改动）时，已经登记的票据也取不走；
// 拒绝不会烧掉票据——令牌恢复之后同一个网址仍可用。
func TestArchiveMCP_DownloadRechecksTokenStrength(t *testing.T) {
	e := newArchiveEnv(t)
	token, id := e.newBackupToken(t, "backup-a", e.pid)
	exp := e.mustTool(t, token, map[string]any{"action": "export"})
	url := exp["download_url"].(string)

	const weak = "short-token"
	setToken := func(v string) {
		t.Helper()
		if err := e.srv.store.DB().Model(&model.MCPCredential{}).Where("id = ?", id).Update("token", v).Error; err != nil {
			t.Fatal(err)
		}
	}
	setToken(weak)
	if w := e.fetch(t, url, weak); w.Code != http.StatusForbidden || downloadCode(t, w) != "weak_token" {
		t.Fatalf("弱令牌不能下载（要在比对票据之前就拒绝）: %d %s", w.Code, w.Body.String())
	}
	setToken(token)
	if w := e.fetch(t, url, token); w.Code != http.StatusOK {
		t.Fatalf("令牌恢复之后同一个网址应仍可用（被拒绝不烧票据）: %d %s", w.Code, w.Body.String())
	}
}

func TestArchiveMCP_TicketExpires(t *testing.T) {
	e := newArchiveEnv(t)
	token, _ := e.newBackupToken(t, "backup-a", e.pid)
	clk := &fakeClock{t: time.Now()}
	e.srv.handler.archives.now = clk.now

	exp := e.mustTool(t, token, map[string]any{"action": "export"})
	clk.advance(archiveTicketTTL + time.Second)
	w := e.fetch(t, exp["download_url"].(string), token)
	if w.Code != http.StatusGone || downloadCode(t, w) != "ticket_expired" {
		t.Fatalf("过期的票据应 410 ticket_expired: %d %s", w.Code, w.Body.String())
	}
	st := e.mustTool(t, token, map[string]any{"action": "status", "export_id": exp["export_id"].(string)})
	if st["state"] != "expired" {
		t.Fatalf("没用掉就过期的应显示 expired: %v", st)
	}
	// 过期的票据不占「同时未用」的名额，也不影响重新 export。
	if _, _, isErr := e.tool(t, token, map[string]any{"action": "export"}); isErr {
		t.Fatal("过期之后应能重新 export")
	}
}

func TestArchiveMCP_AtMostThreeUnusedTickets(t *testing.T) {
	e := newArchiveEnv(t)
	token, _ := e.newBackupToken(t, "backup-a", e.pid)
	clk := &fakeClock{t: time.Now()}
	e.srv.handler.archives.now = clk.now

	var urls []string
	for i := 0; i < archiveMaxOpenTickets; i++ {
		urls = append(urls, e.mustTool(t, token, map[string]any{"action": "export", "include": []string{"tasks"}})["download_url"].(string))
	}
	if code, _ := e.toolCode(t, token, map[string]any{"action": "export"}); code != "too_many_open" {
		t.Fatalf("第 %d 张没用掉的票据应被拒绝: %s", archiveMaxOpenTickets+1, code)
	}
	// 别的令牌不受影响。
	other, _ := e.newBackupToken(t, "backup-b", e.pid)
	if _, text, isErr := e.tool(t, other, map[string]any{"action": "export"}); isErr {
		t.Fatalf("另一把令牌应不受影响: %s", text)
	}
	// 取走一张（用掉）就空出一个名额。
	if w := e.fetch(t, urls[0], token); w.Code != http.StatusOK {
		t.Fatalf("下载: %d %s", w.Code, w.Body.String())
	}
	if _, text, isErr := e.tool(t, token, map[string]any{"action": "export"}); isErr {
		t.Fatalf("用掉一张之后应能再登记: %s", text)
	}
	// 过期的票据同样不占名额。
	clk.advance(archiveTicketTTL + time.Second)
	if _, text, isErr := e.tool(t, token, map[string]any{"action": "export"}); isErr && !strings.Contains(text, "rate_limited") {
		t.Fatalf("全部过期之后应能再登记（或只受每小时上限限制）: %s", text)
	}
}

func TestArchiveMCP_RateLimitedAfterSixExportsInAnHour(t *testing.T) {
	e := newArchiveEnv(t)
	token, _ := e.newBackupToken(t, "backup-a", e.pid)
	clk := &fakeClock{t: time.Now()}
	e.srv.handler.archives.now = clk.now

	// 每次登记后立即取走（名额释放），累计到 6 次。
	for i := 0; i < archiveExportsPerHour; i++ {
		exp := e.mustTool(t, token, map[string]any{"action": "export", "include": []string{"tasks"}})
		if w := e.fetch(t, exp["download_url"].(string), token); w.Code != http.StatusOK {
			t.Fatalf("第 %d 次下载: %d %s", i+1, w.Code, w.Body.String())
		}
		clk.advance(time.Minute)
	}
	code, text := e.toolCode(t, token, map[string]any{"action": "export"})
	if code != "rate_limited" || !strings.Contains(text, "分钟") {
		t.Fatalf("第 7 次应 rate_limited 并给出等待时间: %s %s", code, text)
	}
	clk.advance(time.Hour)
	if _, text, isErr := e.tool(t, token, map[string]any{"action": "export"}); isErr {
		t.Fatalf("一小时后应恢复: %s", text)
	}
}

// ---------- 并发与失败 ----------

func TestArchiveMCP_BusyKeepsTheTicketAndSharesTheGateWithWebExport(t *testing.T) {
	e := newArchiveEnv(t)
	token, _ := e.newBackupToken(t, "backup-a", e.pid)
	exp := e.mustTool(t, token, map[string]any{"action": "export"})
	url := exp["download_url"].(string)

	// 登录用户的 REST 导出卡在写出上：同一把闸，令牌的下载与预览 / 登记都得到「忙」，票据不被消耗。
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
		t.Fatal("网页导出没有开始写出")
	}

	w := e.fetch(t, url, token)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" || downloadCode(t, w) != "busy" {
		t.Fatalf("已有导出在进行时下载应 429 busy 并带 Retry-After: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if code, _ := e.toolCode(t, token, map[string]any{"action": "plan"}); code != "busy" {
		t.Fatalf("plan 也应得到 busy: %s", code)
	}
	if code, _ := e.toolCode(t, token, map[string]any{"action": "export"}); code != "busy" {
		t.Fatalf("export 也应得到 busy: %s", code)
	}
	if st := e.mustTool(t, token, map[string]any{"action": "status", "export_id": exp["export_id"].(string)}); st["state"] != "issued" || int(st["attempts"].(float64)) != 0 {
		t.Fatalf("被拒绝的下载不能消耗票据: %v", st)
	}

	close(bw.release)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("网页导出没有结束")
	}
	if w := e.fetch(t, url, token); w.Code != http.StatusOK {
		t.Fatalf("闸放开之后同一个网址应能下载: %d %s", w.Code, w.Body.String())
	}
}

func TestArchiveMCP_FailedDownloadCanBeRetriedWithinTheTicketLifetime(t *testing.T) {
	e := newArchiveEnv(t)
	token, _ := e.newBackupToken(t, "backup-a", e.pid)
	exp := e.mustTool(t, token, map[string]any{"action": "export"})
	url := exp["download_url"].(string)

	// 连接中途断了：中止连接（不把半截 zip 当成功）、状态 failed、审计记未完成、闸放开。
	u, _ := neturl.Parse(url)
	req := httptest.NewRequest(http.MethodGet, u.RequestURI(), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	fw := &failingWriter{hdr: http.Header{}, after: 1}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		e.srv.Engine().ServeHTTP(fw, req)
	}()
	if recovered != http.ErrAbortHandler {
		t.Fatalf("写失败应以 http.ErrAbortHandler 中止连接，得到 %v", recovered)
	}
	st := e.mustTool(t, token, map[string]any{"action": "status", "export_id": exp["export_id"].(string)})
	if st["state"] != "failed" || st["error"] == nil || st["error"] == "" || int(st["attempts"].(float64)) != 1 {
		t.Fatalf("失败后应是 failed 并带原因: %v", st)
	}

	// 有效期内重试同一个网址：成功，票据用掉。
	w := e.fetch(t, url, token)
	if w.Code != http.StatusOK {
		t.Fatalf("重试同一个网址应成功: %d %s", w.Code, w.Body.String())
	}
	if _, probs := archive.Verify(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len())); len(probs) != 0 {
		t.Fatalf("重试下载的包应通过 Verify: %v", probs)
	}
	st = e.mustTool(t, token, map[string]any{"action": "status", "export_id": exp["export_id"].(string)})
	if st["state"] != "done" || int(st["attempts"].(float64)) != 2 {
		t.Fatalf("重试成功后应是 done、尝试 2 次: %v", st)
	}
	events := e.auditAction(t, e.pid, "project.export")
	if len(events) != 2 {
		t.Fatalf("失败与成功各记一条审计: %v", events)
	}
	var complete, incomplete int
	for _, ev := range events {
		if detailOf(t, ev)["complete"] == true {
			complete++
		} else {
			incomplete++
		}
	}
	if complete != 1 || incomplete != 1 {
		t.Fatalf("应是 1 条完成 + 1 条未完成: %v", events)
	}
}

func TestArchiveMCP_HubRestartDropsTickets(t *testing.T) {
	e := newArchiveEnv(t)
	token, _ := e.newBackupToken(t, "backup-a", e.pid)
	exp := e.mustTool(t, token, map[string]any{"action": "export"})
	// 登记簿只在内存里：换一个空的登记簿 = Hub 重启。
	e.srv.handler.archives = newArchiveRegistry()
	w := e.fetch(t, exp["download_url"].(string), token)
	if w.Code != http.StatusNotFound || downloadCode(t, w) != "ticket_unknown" {
		t.Fatalf("重启之后旧票据应作废: %d %s", w.Code, w.Body.String())
	}
}

// ---------- 授权管理 ----------

func TestArchiveCredentialAdmin_UnlockValidationAndAudit(t *testing.T) {
	e := newArchiveEnv(t)
	other := e.newProject(t, "另一个项目", "other")
	login := e.auth()
	unlocked := e.unlockHeaders(t)
	create := func(body map[string]any, hdr []string) wiredResp {
		return wiredCall(e.srv, "POST", "/api/v1/credentials", body, hdr...)
	}
	perms := map[string]any{"archive": true}

	// 授予要二次解锁；名单不能为空；项目必须存在。
	if res := create(map[string]any{"name": "a1", "permissions": perms, "archive_projects": []int{e.pid}}, login); res.Code != http.StatusForbidden {
		t.Fatalf("只凭登录不能授予归档位: %d %s", res.Code, res.Raw)
	}
	if res := create(map[string]any{"name": "a2", "permissions": perms}, unlocked); res.Code != http.StatusBadRequest {
		t.Fatalf("归档位必须同时有项目名单: %d %s", res.Code, res.Raw)
	}
	if res := create(map[string]any{"name": "a3", "permissions": perms, "archive_projects": []int{e.pid, 99999}}, unlocked); res.Code != http.StatusBadRequest || !strings.Contains(res.Raw, "99999") {
		t.Fatalf("名单里的项目必须存在并点名不存在的: %d %s", res.Code, res.Raw)
	}
	if res := create(map[string]any{"name": "a4", "permissions": map[string]any{"archive": true, "terminal": true}, "archive_projects": []int{e.pid}, "capability": true}, unlocked); res.Code != http.StatusBadRequest {
		t.Fatalf("能力 URL 凭据不能带归档位: %d %s", res.Code, res.Raw)
	}
	created := create(map[string]any{"name": "bk", "permissions": perms, "archive_projects": []int{e.pid}}, unlocked)
	if created.Code != http.StatusOK {
		t.Fatalf("解锁后应能创建: %d %s", created.Code, created.Raw)
	}
	id := credID(t, created)

	// 列表带回名单。
	list := wiredCall(e.srv, "GET", "/api/v1/credentials", nil, login...)
	var found bool
	for _, it := range list.Body["credentials"].([]any) {
		c := it.(map[string]any)
		if c["name"] == "bk" {
			found = true
			if !reflect.DeepEqual(c["archive_projects"], []any{float64(e.pid)}) || c["tier"] != "archive" {
				t.Fatalf("列表应带名单与档位: %v", c)
			}
		}
	}
	if !found {
		t.Fatalf("列表里没有新令牌: %s", list.Raw)
	}

	// 扩大名单 = 授予（要解锁、项目要存在）；缩小名单 / 关掉位 = 收紧（只需登录）；重新打开位又是授予。
	widen := map[string]any{"archive_projects": []int{e.pid, other}}
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, widen, login...); res.Code != http.StatusForbidden {
		t.Fatalf("扩大名单要解锁: %d %s", res.Code, res.Raw)
	}
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"archive_projects": []int{e.pid, 88888}}, unlocked...); res.Code != http.StatusBadRequest || !strings.Contains(res.Raw, "88888") {
		t.Fatalf("新加入的项目必须存在: %d %s", res.Code, res.Raw)
	}
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, widen, unlocked...); res.Code != http.StatusOK {
		t.Fatalf("解锁后扩大名单应成功: %d %s", res.Code, res.Raw)
	}
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"archive_projects": []int{other}}, login...); res.Code != http.StatusOK {
		t.Fatalf("缩小名单是收紧，只需登录: %d %s", res.Code, res.Raw)
	}
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"permissions": map[string]any{"feedback": true}}, login...); res.Code != http.StatusOK {
		t.Fatalf("关掉归档位是收紧，只需登录: %d %s", res.Code, res.Raw)
	}
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"permissions": map[string]any{"archive": true}}, login...); res.Code != http.StatusForbidden {
		t.Fatalf("重新打开归档位要解锁: %d %s", res.Code, res.Raw)
	}
	if res := wiredCall(e.srv, "POST", "/api/v1/credentials/"+id+"/regenerate", nil, login...); res.Code != http.StatusForbidden {
		t.Fatalf("取走带归档名单的令牌的新值要解锁: %d %s", res.Code, res.Raw)
	}
	// 位关着 + 名单不空：名单是惰性的，不构成授权，但令牌仍然保留名单；再打开位（解锁）就恢复。
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"permissions": map[string]any{"archive": true}}, unlocked...); res.Code != http.StatusOK {
		t.Fatalf("解锁后重新打开归档位应成功（名单还在）: %d %s", res.Code, res.Raw)
	}
	// 位开着时不能把名单清空。
	if res := wiredCall(e.srv, "PUT", "/api/v1/credentials/"+id, map[string]any{"archive_projects": []int{}}, login...); res.Code != http.StatusBadRequest {
		t.Fatalf("归档位开着时名单不能清空: %d %s", res.Code, res.Raw)
	}
	if res := wiredCall(e.srv, "DELETE", "/api/v1/credentials/"+id, nil, login...); res.Code != http.StatusOK {
		t.Fatalf("删除令牌只需登录: %d %s", res.Code, res.Raw)
	}

	// 审计：每个项目各自记下谁能导出它——授予与收回都留痕，署名是令牌名称。
	count := func(pid int, action string) int {
		n := 0
		for _, ev := range e.auditAction(t, pid, action) {
			if ev["target"] != "bk" {
				continue
			}
			if d := detailOf(t, ev); d["credential_name"] != "bk" || d["credential_id"] == nil {
				t.Fatalf("授权审计应带令牌名称与编号: %v", d)
			}
			n++
		}
		return n
	}
	// pid：创建时授予，扩大名单后仍在，缩小到 [other] 时收回（1 授予 + 1 收回）。
	if g, r := count(e.pid, "archive.grant"), count(e.pid, "archive.revoke"); g != 1 || r != 1 {
		t.Fatalf("项目 %d：应 1 条授予 + 1 条收回，得到 %d + %d", e.pid, g, r)
	}
	// other：扩大名单时授予；之后关位收回、重新开位再授予、删除时再收回（2 授予 + 2 收回）。
	if g, r := count(other, "archive.grant"), count(other, "archive.revoke"); g != 2 || r != 2 {
		t.Fatalf("项目 %d：应 2 条授予 + 2 条收回，得到 %d + %d", other, g, r)
	}
}
