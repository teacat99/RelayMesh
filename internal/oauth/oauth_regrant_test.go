package oauth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// #294：同一个应用再次授权——批准页能看到旧授权，新授权可以沿用旧设置，旧授权在新授权发出令牌之后才被撤销。
// 全部走真实的 HTTP 路由（授权页读取 → 批准 → 授权码换令牌 → 凭据列表 / 授权列表 / 审计），不碰内部函数。

type regrantEnv struct {
	*manageEnv
	redirectURI string
	verifier    string
	challenge   string
	oldGrantID  uint // 第一次授权（newManageEnv 里做完的那一次）
	oldCredID   uint
}

func newRegrantEnv(t *testing.T) *regrantEnv {
	t.Helper()
	e := newManageEnv(t)
	row := e.mustOAuthRow()
	verifier := strings.Repeat("b", 43) // 与 registerTestClient 一致
	return &regrantEnv{
		manageEnv: e, redirectURI: "http://127.0.0.1:9999/cb", verifier: verifier, challenge: pkceS256(verifier),
		oldGrantID: row.OAuth.GrantID, oldCredID: row.ID,
	}
}

// authorize 让同一个连接器再发起一次授权，返回待决请求编号。
func (r *regrantEnv) authorize() string {
	r.t.Helper()
	return startPendingAuthorize(r.t, r.engine, r.clientID, r.redirectURI, r.resource, r.challenge)
}

func decodeMap(b []byte) map[string]any {
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

// previous 读授权页的请求视图里的 previous 列表。
func (r *regrantEnv) previous(reqID string) []map[string]any {
	r.t.Helper()
	code, body := r.rest(http.MethodGet, "/api/v1/oauth/requests/"+reqID, nil)
	if code != http.StatusOK {
		r.t.Fatalf("读授权请求 %d %s", code, body)
	}
	res := decodeMap(body)
	raw, ok := res["previous"].([]any)
	if !ok {
		r.t.Fatalf("响应里必须有 previous 数组（没有旧授权时是空数组）: %s", body)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, v := range raw {
		m, _ := v.(map[string]any)
		out = append(out, m)
	}
	return out
}

// decide 批准（带解锁头）；extra 里放 inherit_from / supersede / terminal_hosts 等。
func (r *regrantEnv) decide(reqID string, extra map[string]any) (int, map[string]any) {
	r.t.Helper()
	body := map[string]any{"approve": true, "nonce": reqID}
	for k, v := range extra {
		body[k] = v
	}
	code, b := r.rest(http.MethodPost, "/api/v1/oauth/requests/"+reqID+"/decision", body)
	return code, decodeMap(b)
}

func authCodeOf(t *testing.T, res map[string]any) string {
	t.Helper()
	redir, _ := res["redirect_url"].(string)
	u, err := url.Parse(redir)
	if err != nil || u.Query().Get("code") == "" {
		t.Fatalf("批准应返回带授权码的重定向: %v", res)
	}
	return u.Query().Get("code")
}

// exchange 用授权码换令牌（连接器那一步）。
func (r *regrantEnv) exchange(code string) (access, refresh string) {
	r.t.Helper()
	return postTokenPair(r.t, r.engine, code, r.clientID, r.redirectURI, r.resource, r.verifier, http.StatusOK)
}

// newRow 返回凭据列表里不属于第一次授权的那一行（新授权换过令牌之后才会出现）。
func (r *regrantEnv) newRow() *listRow {
	r.t.Helper()
	for _, row := range r.credentials() {
		if row.OAuth != nil && row.OAuth.GrantID != r.oldGrantID {
			row := row
			return &row
		}
	}
	return nil
}

func (r *regrantEnv) oauthRows() []listRow {
	r.t.Helper()
	var out []listRow
	for _, row := range r.credentials() {
		if row.OAuth != nil {
			out = append(out, row)
		}
	}
	return out
}

func (r *regrantEnv) auditEvents(event string) []model.TerminalAuditLog {
	r.t.Helper()
	rows, err := r.st.ListTerminalAudit(context.Background(), 500, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []model.TerminalAuditLog
	for _, row := range rows {
		if row.Event == event {
			out = append(out, row)
		}
	}
	return out
}

// customize 把第一次授权对应的凭据调成「管理员手工配置过」的样子：这些就是再次授权时不该丢的东西。
func (r *regrantEnv) customize() {
	r.t.Helper()
	r.mustPut(r.oldCredID, map[string]any{
		"terminal_hosts":    []string{"RM-AAAA-BBBB-CCCC-DDDD"},
		"terminal_mode_cap": "readonly",
		"note":              "手工调过",
		"allowed_cidrs":     []string{"192.0.2.0/24"},
		"expires_at":        "2099-01-01T00:00:00Z",
		"terminal_limits":   map[string]any{"max_concurrent": 2},
		"permissions":       map[string]any{"terminal": true, "terminal_compat": true},
	})
}

func asStrings(v any) []string {
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// 授权页能看到同一个应用名下还没撤销的授权，并且是它们现在的设置；别的应用、已撤销的都不出现。
func TestRegrant_PreviousListsSameClientLiveGrantsOnly(t *testing.T) {
	e := newRegrantEnv(t)
	e.customize()

	prev := e.previous(e.authorize())
	if len(prev) != 1 {
		t.Fatalf("同一个应用应列出 1 条旧授权，got %d: %v", len(prev), prev)
	}
	p := prev[0]
	if uint(p["grant_id"].(float64)) != e.oldGrantID || p["live"] != true {
		t.Fatalf("应是第一次授权且已换过令牌: %v", p)
	}
	if hosts := asStrings(p["terminal_hosts"]); len(hosts) != 1 || hosts[0] != "RM-AAAA-BBBB-CCCC-DDDD" || p["terminal_mode_cap"] != "readonly" {
		t.Fatalf("列出的是凭据「现在」的设置，不是批准时的快照: %v", p)
	}
	if perms, _ := p["permissions"].(map[string]any); perms["terminal"] != true || perms["terminal_compat"] != true {
		t.Fatalf("权限应是现在的: %v", p["permissions"])
	}
	if p["has_limits"] != true || p["allowed_cidr_count"].(float64) != 1 || p["expires_at"] == nil {
		t.Fatalf("限额 / 来源限制 / 有效期的概况: %v", p)
	}

	// 别的应用（另一个 client_id）看不到它。
	clientB, redirB, resB, _, challB := registerTestClient(t, e.engine)
	if got := e.previous(startPendingAuthorize(t, e.engine, clientB, redirB, resB, challB)); len(got) != 0 {
		t.Fatalf("别的应用不该看到这个应用的旧授权: %v", got)
	}

	// 撤销之后不再出现。
	if code, b := e.rest(http.MethodDelete, "/api/v1/oauth/grants/"+itoa(e.oldGrantID), nil); code != http.StatusOK {
		t.Fatalf("撤销 %d %s", code, b)
	}
	if got := e.previous(e.authorize()); len(got) != 0 {
		t.Fatalf("已撤销的授权不该再列出: %v", got)
	}
}

// 沿用：新凭据带着旧凭据现在的设置；没勾「撤销旧授权」时旧授权照旧可用。
func TestRegrant_InheritCopiesCurrentSettingsAndLeavesOldGrantAlone(t *testing.T) {
	e := newRegrantEnv(t)
	e.customize()

	req := e.authorize()
	// 批准页沿用时不再发主机 / 模式上限（页面上没有这两个选项，沿用的就是旧的）。
	code, res := e.decide(req, map[string]any{"inherit_from": e.oldGrantID})
	if code != http.StatusOK {
		t.Fatalf("批准失败 %d %v", code, res)
	}
	if detail := e.auditEvents("oauth_consent_granted"); len(detail) < 2 || !strings.Contains(detail[0].Detail, "inherit=#"+itoa(e.oldGrantID)) ||
		strings.Contains(detail[0].Detail, "supersede=") {
		t.Fatalf("批准审计应记沿用的旧授权编号（不记设置内容）: %+v", detail)
	}
	_, _ = e.exchange(authCodeOf(t, res))

	row := e.newRow()
	if row == nil {
		t.Fatal("新授权换过令牌后应出现在凭据列表里")
	}
	if len(row.TerminalHosts) != 1 || row.TerminalHosts[0] != "RM-AAAA-BBBB-CCCC-DDDD" || row.ModeCap != "readonly" {
		t.Fatalf("主机 / 模式上限应沿用: %v %q", row.TerminalHosts, row.ModeCap)
	}
	if row.raw["note"] != "手工调过" || row.Permissions["terminal_compat"] != true || !row.IsActive {
		t.Fatalf("备注 / 权限应沿用，且换过令牌后启用: %v", row.raw)
	}
	if cidrs := asStrings(row.raw["allowed_cidrs"]); len(cidrs) != 1 || cidrs[0] != "192.0.2.0/24" {
		t.Fatalf("来源限制应沿用: %v", row.raw["allowed_cidrs"])
	}
	if lim, _ := row.raw["terminal_limits"].(map[string]any); lim["max_concurrent"] != float64(2) {
		t.Fatalf("限额应沿用: %v", row.raw["terminal_limits"])
	}
	if exp, _ := row.raw["expires_at"].(string); !strings.HasPrefix(exp, "2099-01-01") {
		t.Fatalf("有效期应沿用: %v", row.raw["expires_at"])
	}

	// 没勾撤销：旧授权的令牌照旧可用，凭据列表里新旧两条并存。
	if code, _ := e.tools(e.access); code != http.StatusOK {
		t.Fatalf("没勾「撤销旧授权」，旧令牌应照旧可用，got %d", code)
	}
	if rows := e.oauthRows(); len(rows) != 2 {
		t.Fatalf("没勾撤销时新旧并存，got %d", len(rows))
	}
	if len(e.auditEvents("oauth_grant_superseded")) != 0 {
		t.Fatal("没勾撤销就不该有取代审计")
	}
}

// 不沿用（没带 inherit_from）：与以前完全一样——批准页默认值（全部主机、approve 模式），旧设置不带过去。
func TestRegrant_WithoutInheritKeepsLegacyDefaults(t *testing.T) {
	e := newRegrantEnv(t)
	e.customize()

	req := e.authorize()
	code, res := e.decide(req, map[string]any{"terminal_hosts": []string{"*"}, "terminal_mode_cap": "approve"})
	if code != http.StatusOK {
		t.Fatalf("批准失败 %d %v", code, res)
	}
	_, _ = e.exchange(authCodeOf(t, res))
	row := e.newRow()
	if row == nil || len(row.TerminalHosts) != 1 || row.TerminalHosts[0] != "*" || row.ModeCap != "approve" || row.raw["note"] == "手工调过" {
		t.Fatalf("不沿用时应是默认值: %+v", row)
	}
}

// 批准页明确给出的主机与模式上限优先于旧凭据的，其余设置仍沿用。
func TestRegrant_ExplicitHostsAndModeCapWinOverInherited(t *testing.T) {
	e := newRegrantEnv(t)
	e.customize()

	code, res := e.decide(e.authorize(), map[string]any{
		"inherit_from": e.oldGrantID, "terminal_hosts": []string{"*"}, "terminal_mode_cap": "approve",
	})
	if code != http.StatusOK {
		t.Fatalf("批准失败 %d %v", code, res)
	}
	_, _ = e.exchange(authCodeOf(t, res))
	row := e.newRow()
	if row == nil || len(row.TerminalHosts) != 1 || row.TerminalHosts[0] != "*" || row.ModeCap != "approve" {
		t.Fatalf("明确给的值应优先: %+v", row)
	}
	if row.raw["note"] != "手工调过" {
		t.Fatalf("其余设置仍应沿用: %v", row.raw["note"])
	}
}

// 撤销旧授权要等新授权**真正发出令牌之后**：批准了但连接器一直没来取令牌，旧授权必须还在（生产上 #1 / #2 就是这样）。
func TestRegrant_SupersedeOnlyAfterNewTokenIsIssued(t *testing.T) {
	e := newRegrantEnv(t)

	req := e.authorize()
	code, res := e.decide(req, map[string]any{"inherit_from": e.oldGrantID, "supersede": []uint{e.oldGrantID}})
	if code != http.StatusOK {
		t.Fatalf("批准失败 %d %v", code, res)
	}
	authCode := authCodeOf(t, res)

	// 批准之后、换令牌之前：旧授权一切照旧。
	if code, _ := e.tools(e.access); code != http.StatusOK {
		t.Fatalf("批准但还没换令牌时，旧令牌必须仍可用，got %d", code)
	}
	if len(e.auditEvents("oauth_grant_superseded")) != 0 {
		t.Fatal("还没发令牌就不该有取代审计")
	}
	if detail := e.auditEvents("oauth_consent_granted"); len(detail) < 2 || !strings.Contains(detail[0].Detail, "supersede=1") {
		t.Fatalf("批准审计应记撤销条数: %+v", detail)
	}

	// 换令牌：新令牌可用，旧令牌失效、旧刷新令牌作废、旧授权标记已撤销、凭据列表里只剩新的一条。
	newAccess, _ := e.exchange(authCode)
	if code, _ := e.tools(newAccess); code != http.StatusOK {
		t.Fatalf("新令牌应可用，got %d", code)
	}
	if code, _ := e.tools(e.access); code != http.StatusUnauthorized {
		t.Fatalf("旧令牌应在新授权发出令牌后失效，got %d", code)
	}
	e.refreshTokens(http.StatusBadRequest) // 旧刷新令牌
	rows := e.oauthRows()
	if len(rows) != 1 || rows[0].OAuth.GrantID == e.oldGrantID {
		t.Fatalf("凭据列表里应只剩新授权: %+v", rows)
	}
	code, body := e.rest(http.MethodGet, "/api/v1/oauth/grants", nil)
	if code != http.StatusOK {
		t.Fatalf("grants %d %s", code, body)
	}
	for _, g := range decodeMap(body)["grants"].([]any) {
		m := g.(map[string]any)
		if uint(m["id"].(float64)) == e.oldGrantID && m["revoked"] != true {
			t.Fatalf("旧授权应已标记撤销: %v", m)
		}
	}

	// 审计：一条 oauth_grant_superseded，只有新旧授权编号与条数。
	ev := e.auditEvents("oauth_grant_superseded")
	if len(ev) != 1 {
		t.Fatalf("应有 1 条取代审计，got %d", len(ev))
	}
	want := "new=#" + itoa(rows[0].OAuth.GrantID) + " old=#" + itoa(e.oldGrantID) + " count=1"
	if ev[0].Detail != want {
		t.Fatalf("取代审计内容 %q，want %q", ev[0].Detail, want)
	}
}

// 新授权只有「第一次」发令牌时才触发撤销；之后的刷新不会再撤销任何东西（授权码也只能兑换一次）。
func TestRegrant_RefreshDoesNotRevokeAnythingAgain(t *testing.T) {
	e := newRegrantEnv(t)
	code, res := e.decide(e.authorize(), map[string]any{"supersede": []uint{e.oldGrantID}})
	if code != http.StatusOK {
		t.Fatalf("批准失败 %d %v", code, res)
	}
	authCode := authCodeOf(t, res)
	newAccess, newRefresh := e.exchange(authCode)
	if len(e.auditEvents("oauth_grant_superseded")) != 1 {
		t.Fatal("首次发令牌应撤销旧授权")
	}
	// 再来一轮：新授权刷新令牌；取代审计仍然只有 1 条。
	postRefresh(t, e.engine, newRefresh, e.clientID, e.resource, http.StatusOK)
	if len(e.auditEvents("oauth_grant_superseded")) != 1 {
		t.Fatal("刷新不应再产生取代审计")
	}
	if code, _ := e.tools(newAccess); code != http.StatusOK {
		t.Fatalf("新授权仍应可用，got %d", code)
	}
}

// 沿用 / 撤销的目标必须是这个应用名下还没撤销的授权；任何一个不合格整体失败、待决请求保留、没有任何修改。
func TestRegrant_RejectsForeignMissingAndRevokedTargets(t *testing.T) {
	e := newRegrantEnv(t)

	// 另一个应用 B 有自己的授权（已换过令牌）。
	clientB, redirB, resB, verB, challB := registerTestClient(t, e.engine)
	codeB := approveFlow(t, e.engine, e.jwt, e.unlock, clientB, redirB, resB, challB, verB)
	accessB, _ := postTokenPair(t, e.engine, codeB, clientB, redirB, resB, verB, http.StatusOK)
	var foreign uint
	_, body := e.rest(http.MethodGet, "/api/v1/oauth/grants", nil)
	for _, g := range decodeMap(body)["grants"].([]any) {
		m := g.(map[string]any)
		if id := uint(m["id"].(float64)); id != e.oldGrantID {
			foreign = id
		}
	}
	if foreign == 0 {
		t.Fatal("没找到另一个应用的授权")
	}

	req := e.authorize()
	cases := []struct {
		name  string
		extra map[string]any
	}{
		{"沿用别的应用的授权", map[string]any{"inherit_from": foreign}},
		{"撤销别的应用的授权", map[string]any{"supersede": []uint{foreign}}},
		{"沿用不存在的授权", map[string]any{"inherit_from": 99999}},
		{"撤销里夹着一个不合格的", map[string]any{"supersede": []uint{e.oldGrantID, foreign}}},
	}
	for _, c := range cases {
		code, res := e.decide(req, c.extra)
		if code != http.StatusBadRequest || res["code"] != "invalid_previous_grant" {
			t.Fatalf("%s：应 400 invalid_previous_grant，got %d %v", c.name, code, res)
		}
	}
	// 失败没有消耗待决请求，也没有动任何授权。
	if code, _ := e.tools(accessB); code != http.StatusOK {
		t.Fatalf("别的应用的令牌不能被影响，got %d", code)
	}
	if code, _ := e.tools(e.access); code != http.StatusOK {
		t.Fatalf("旧令牌不能被影响，got %d", code)
	}
	if len(e.previous(req)) != 1 {
		t.Fatal("待决请求应仍在、旧授权列表不变")
	}
	if code, res := e.decide(req, map[string]any{"inherit_from": e.oldGrantID}); code != http.StatusOK {
		t.Fatalf("改成合法选择后应能批准: %d %v", code, res)
	}

	// 已撤销的授权也不能再被沿用 / 撤销。
	if code, b := e.rest(http.MethodDelete, "/api/v1/oauth/grants/"+itoa(e.oldGrantID), nil); code != http.StatusOK {
		t.Fatalf("撤销 %d %s", code, b)
	}
	req2 := e.authorize()
	if code, res := e.decide(req2, map[string]any{"inherit_from": e.oldGrantID}); code != http.StatusBadRequest || res["code"] != "invalid_previous_grant" {
		t.Fatalf("已撤销的授权不能沿用: %d %v", code, res)
	}
}

// 「拒绝」只会减少授权：它带来的沿用 / 撤销字段一律忽略，旧授权不受影响。
func TestRegrant_DenyIgnoresInheritAndSupersede(t *testing.T) {
	e := newRegrantEnv(t)
	req := e.authorize()
	body := map[string]any{"approve": false, "nonce": req, "inherit_from": e.oldGrantID, "supersede": []uint{e.oldGrantID}}
	code, b := e.rest(http.MethodPost, "/api/v1/oauth/requests/"+req+"/decision", body)
	if code != http.StatusOK || !strings.Contains(string(b), "access_denied") {
		t.Fatalf("拒绝应返回 access_denied 重定向: %d %s", code, b)
	}
	if code, _ := e.tools(e.access); code != http.StatusOK {
		t.Fatalf("拒绝不能动旧授权，got %d", code)
	}
}

// 批准仍然需要终端解锁：沿用 / 撤销不是绕开它的途径；没解锁失败后，请求还在，解锁后可以继续。
func TestRegrant_StillRequiresTerminalUnlock(t *testing.T) {
	e := newRegrantEnv(t)
	req := e.authorize()
	dec, _ := json.Marshal(map[string]any{"approve": true, "nonce": req, "inherit_from": e.oldGrantID, "supersede": []uint{e.oldGrantID}})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/requests/"+req+"/decision", bytes.NewReader(dec))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+e.jwt) // 没有 X-Terminal-Unlock
	e.engine.ServeHTTP(w, r)
	if w.Code == http.StatusOK {
		t.Fatalf("没解锁不能批准: %s", w.Body.String())
	}
	if code, _ := e.tools(e.access); code != http.StatusOK {
		t.Fatalf("没批准成功，旧授权不能被动，got %d", code)
	}
	if code, res := e.decide(req, map[string]any{"inherit_from": e.oldGrantID}); code != http.StatusOK {
		t.Fatalf("解锁后同一个请求应能继续批准: %d %v", code, res)
	}
}

// 「项目归档导出」与「允许整个文件系统」不会借批准页沿用；其余文件设置（允许目录）照常沿用。
func TestRegrant_DoesNotInheritWholeFilesystemOrArchive(t *testing.T) {
	e := newRegrantEnv(t)
	e.mustPut(e.oldCredID, map[string]any{
		"permissions":     map[string]any{"terminal": true, "terminal_files": true},
		"terminal_limits": map[string]any{"allowed_paths": []string{"/srv/files"}, "allow_whole_fs": true},
	})

	// 授权页提示：这条旧授权开着「整个文件系统」，不会被沿用。
	prev := e.previous(e.authorize())
	if len(prev) != 1 || prev[0]["whole_fs"] != true {
		t.Fatalf("授权页应标出旧授权开着整个文件系统: %v", prev)
	}

	code, res := e.decide(e.authorize(), map[string]any{"inherit_from": e.oldGrantID})
	if code != http.StatusOK {
		t.Fatalf("批准失败 %d %v", code, res)
	}
	_, _ = e.exchange(authCodeOf(t, res))
	row := e.newRow()
	if row == nil {
		t.Fatal("新凭据应出现")
	}
	lim, _ := row.raw["terminal_limits"].(map[string]any)
	if lim["allow_whole_fs"] == true {
		t.Fatalf("整个文件系统开关不能沿用: %v", lim)
	}
	if paths := asStrings(lim["allowed_paths"]); len(paths) != 1 || paths[0] != "/srv/files" {
		t.Fatalf("允许目录名单应沿用: %v", lim)
	}
	if row.Permissions["terminal_files"] != true || row.Permissions["archive"] == true {
		t.Fatalf("文件权限（有目录范围）保留、归档导出不沿用: %v", row.Permissions)
	}
}

// 列表里的分组键：同一个应用的多条授权相同、不同应用不同；授权列表与凭据列表给的是同一个键。
func TestRegrant_ListsCarryTheSameClientKey(t *testing.T) {
	e := newRegrantEnv(t)
	code, res := e.decide(e.authorize(), map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("批准失败 %d %v", code, res)
	}
	_, _ = e.exchange(authCodeOf(t, res))

	clientB, redirB, resB, verB, challB := registerTestClient(t, e.engine)
	codeB := approveFlow(t, e.engine, e.jwt, e.unlock, clientB, redirB, resB, challB, verB)
	_, _ = postTokenPair(t, e.engine, codeB, clientB, redirB, resB, verB, http.StatusOK)

	keyOf := func(row listRow) string {
		oauthInfo, _ := row.raw["oauth"].(map[string]any)
		k, _ := oauthInfo["client_key"].(string)
		return k
	}
	byGrant := map[uint]string{}
	for _, row := range e.oauthRows() {
		byGrant[row.OAuth.GrantID] = keyOf(row)
	}
	if len(byGrant) != 3 {
		t.Fatalf("应有 3 条 OAuth 凭据: %v", byGrant)
	}
	_, body := e.rest(http.MethodGet, "/api/v1/oauth/grants", nil)
	grantKey := map[uint]string{}
	for _, g := range decodeMap(body)["grants"].([]any) {
		m := g.(map[string]any)
		grantKey[uint(m["id"].(float64))], _ = m["client_key"].(string)
	}
	distinct := map[string]int{}
	for id, k := range byGrant {
		if len(k) != 16 {
			t.Fatalf("凭据 %d 的分组键应是 16 位: %q", id, k)
		}
		if grantKey[id] != k {
			t.Fatalf("授权列表与凭据列表的分组键必须一致: %d %q vs %q", id, grantKey[id], k)
		}
		distinct[k]++
	}
	if len(distinct) != 2 {
		t.Fatalf("两个应用应有 2 个不同的键（同应用两条授权同键）: %v", distinct)
	}
}

// 批准到发令牌之间旧授权被人手动撤销了：收尾时跳过它（不重复撤销、不记取代审计），新授权照常发令牌。
func TestRegrant_SupersedeSkipsGrantRevokedMeanwhile(t *testing.T) {
	e := newRegrantEnv(t)
	code, res := e.decide(e.authorize(), map[string]any{"supersede": []uint{e.oldGrantID}})
	if code != http.StatusOK {
		t.Fatalf("批准失败 %d %v", code, res)
	}
	if code, b := e.rest(http.MethodDelete, "/api/v1/oauth/grants/"+itoa(e.oldGrantID), nil); code != http.StatusOK {
		t.Fatalf("手动撤销 %d %s", code, b)
	}
	newAccess, _ := e.exchange(authCodeOf(t, res))
	if code, _ := e.tools(newAccess); code != http.StatusOK {
		t.Fatalf("新授权应照常发令牌并可用，got %d", code)
	}
	if got := e.auditEvents("oauth_grant_superseded"); len(got) != 0 {
		t.Fatalf("旧授权已被手动撤销，不该再记取代审计: %+v", got)
	}
}

// 连接器批准了却没来取令牌的半成品授权：授权页列出它（live=false），可以顺手撤销，但不会是「默认沿用」的候选。
// 不断言 is_active：凭据列上的 gorm default:true 会把建凭据时的 false 吃掉（既有行为，没有令牌所以无害），「是否取过令牌」只看 live。
func TestRegrant_HalfFinishedGrantIsListedAsNotLive(t *testing.T) {
	e := newRegrantEnv(t)
	if code, res := e.decide(e.authorize(), map[string]any{}); code != http.StatusOK {
		t.Fatalf("批准失败 %d %v", code, res)
	} // 故意不兑换授权码

	prev := e.previous(e.authorize())
	if len(prev) != 2 {
		t.Fatalf("应列出半成品与第一次授权两条: %v", prev)
	}
	if prev[0]["live"] != false {
		t.Fatalf("最新的是没取过令牌的半成品，应 live=false: %v", prev[0])
	}
	if uint(prev[1]["grant_id"].(float64)) != e.oldGrantID || prev[1]["live"] != true {
		t.Fatalf("第二条应是第一次授权（live）: %v", prev[1])
	}
}
