package oauth_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/api"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// #286：OAuth 授权创建的凭据进入「MCP 凭据管理」，能像别的凭据一样逐项改权限，改动在连接器的下一次调用就生效。

type manageEnv struct {
	t        *testing.T
	st       *store.Store
	engine   http.Handler
	jwt      string
	unlock   string
	pass     string
	clientID string
	resource string
	access   string
	refresh  string
}

// newManageEnv 起一个 Hub，并让一个测试连接器走完整个授权：批准（全部主机、approve 模式）+ 换令牌。
func newManageEnv(t *testing.T) *manageEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, _ := store.New(":memory:")
	enableOAuthServer(t, st)
	cfg := oauthTestCfg()
	engine := api.NewServer(cfg, st, nil).Engine()
	e := &manageEnv{t: t, st: st, engine: engine, pass: cfg.WebPassword}
	e.jwt = loginJWT(t, engine, "admin", cfg.WebPassword)
	e.unlock = terminalUnlock(t, engine, e.jwt, cfg.WebPassword)
	clientID, redirectURI, resource, verifier, challenge := registerTestClient(t, engine)
	code := approveFlow(t, engine, e.jwt, e.unlock, clientID, redirectURI, resource, challenge, verifier)
	e.clientID, e.resource = clientID, resource
	e.access, e.refresh = postTokenPair(t, engine, code, clientID, redirectURI, resource, verifier, http.StatusOK)
	return e
}

func (e *manageEnv) rest(method, path string, body any) (int, []byte) {
	e.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Authorization", "Bearer "+e.jwt)
	req.Header.Set("X-Terminal-Unlock", e.unlock)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	return w.Code, w.Body.Bytes()
}

// listRow 是 GET /credentials 里的一行（只取测试关心的字段，其余原样保留在 raw 里供整条回传）。
type listRow struct {
	ID            uint           `json:"id"`
	Name          string         `json:"name"`
	Token         string         `json:"token"`
	HostName      string         `json:"host_name"`
	IsActive      bool           `json:"is_active"`
	Permissions   map[string]any `json:"permissions"`
	TerminalHosts []string       `json:"terminal_hosts"`
	ModeCap       string         `json:"terminal_mode_cap"`
	OAuth         *struct {
		GrantID    uint     `json:"grant_id"`
		ClientName string   `json:"client_name"`
		Scopes     []string `json:"scopes"`
		GrantedAt  string   `json:"granted_at"`
	} `json:"oauth"`
	raw map[string]any
}

func (e *manageEnv) credentials() []listRow {
	e.t.Helper()
	code, body := e.rest(http.MethodGet, "/api/v1/credentials", nil)
	if code != http.StatusOK {
		e.t.Fatalf("list credentials %d %s", code, body)
	}
	var res struct {
		Credentials []json.RawMessage `json:"credentials"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		e.t.Fatal(err)
	}
	out := make([]listRow, 0, len(res.Credentials))
	for _, raw := range res.Credentials {
		var r listRow
		if err := json.Unmarshal(raw, &r); err != nil {
			e.t.Fatal(err)
		}
		_ = json.Unmarshal(raw, &r.raw)
		out = append(out, r)
	}
	return out
}

// oauthRow 返回列表里带 OAuth 来源的那一行；没有则返回 nil。
func (e *manageEnv) oauthRow() *listRow {
	e.t.Helper()
	for _, r := range e.credentials() {
		if r.OAuth != nil {
			r := r
			return &r
		}
	}
	return nil
}

func (e *manageEnv) mustOAuthRow() *listRow {
	e.t.Helper()
	r := e.oauthRow()
	if r == nil {
		e.t.Fatal("OAuth 授权创建的凭据应出现在凭据管理列表里")
	}
	return r
}

func (e *manageEnv) put(id uint, body map[string]any) (int, string) {
	e.t.Helper()
	code, b := e.rest(http.MethodPut, "/api/v1/credentials/"+itoa(id), body)
	return code, string(b)
}

func (e *manageEnv) mustPut(id uint, body map[string]any) {
	e.t.Helper()
	if code, b := e.put(id, body); code != http.StatusOK {
		e.t.Fatalf("PUT credential %d: %d %s", id, code, b)
	}
}

// tools 用访问令牌调 tools/list：返回状态码与工具名。
func (e *manageEnv) tools(bearer string) (int, []string) {
	e.t.Helper()
	return e.toolsFrom(bearer, "")
}

func (e *manageEnv) toolsFrom(bearer, remoteAddr string) (int, []string) {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	var res struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	names := make([]string, 0, len(res.Result.Tools))
	for _, tl := range res.Result.Tools {
		names = append(names, tl.Name)
	}
	return w.Code, names
}

func has(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

// refreshTokens 用刷新令牌换一对新令牌（postRefresh 只返回刷新令牌，这里需要新的访问令牌）。
func (e *manageEnv) refreshTokens(want int) (access, refresh string) {
	e.t.Helper()
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", e.refresh)
	form.Set("client_id", e.clientID)
	form.Set("resource", e.resource)
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	if w.Code != want {
		e.t.Fatalf("refresh want %d got %d %s", want, w.Code, w.Body.String())
	}
	var tok map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &tok)
	access, _ = tok["access_token"].(string)
	refresh, _ = tok["refresh_token"].(string)
	return access, refresh
}

// 授权出现在凭据管理里：带来源、没有令牌；连接器还没换过令牌的半成品不出现。
func TestOAuthCredentialAppearsInCredentialManagement(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st, _ := store.New(":memory:")
	enableOAuthServer(t, st)
	cfg := oauthTestCfg()
	engine := api.NewServer(cfg, st, nil).Engine()
	e := &manageEnv{t: t, st: st, engine: engine, pass: cfg.WebPassword}
	e.jwt = loginJWT(t, engine, "admin", cfg.WebPassword)
	e.unlock = terminalUnlock(t, engine, e.jwt, cfg.WebPassword)

	clientID, redirectURI, resource, verifier, challenge := registerTestClient(t, engine)
	code := approveFlow(t, engine, e.jwt, e.unlock, clientID, redirectURI, resource, challenge, verifier)
	if r := e.oauthRow(); r != nil {
		t.Fatalf("批准了、但连接器还没来换令牌：不应出现在列表里: %#v", r)
	}
	postTokenPair(t, engine, code, clientID, redirectURI, resource, verifier, http.StatusOK)

	r := e.mustOAuthRow()
	if r.Token != "" {
		t.Fatalf("OAuth 凭据没有可显示的令牌，token 应为空串，got %q", r.Token)
	}
	if r.raw["token_weakness"] != "" {
		t.Fatalf("OAuth 凭据不报令牌强度: %v", r.raw["token_weakness"])
	}
	if !r.IsActive || r.Permissions["terminal"] != true {
		t.Fatalf("授权时的权限应如实显示: %#v", r)
	}
	if len(r.TerminalHosts) != 1 || r.TerminalHosts[0] != "*" || r.ModeCap != "approve" {
		t.Fatalf("批准页上选的主机与模式上限应如实显示: %#v", r)
	}
	if r.OAuth.ClientName == "" || r.OAuth.GrantID == 0 || r.OAuth.GrantedAt == "" || len(r.OAuth.Scopes) == 0 {
		t.Fatalf("应带上授权来源: %#v", r.OAuth)
	}
	if !strings.HasPrefix(r.Name, "OAuth: ") {
		t.Fatalf("凭据名: %q", r.Name)
	}

	// 详情接口同样可读，且不泄露令牌。
	codeGet, body := e.rest(http.MethodGet, "/api/v1/credentials/"+itoa(r.ID), nil)
	if codeGet != http.StatusOK || !strings.Contains(string(body), `"oauth"`) || !strings.Contains(string(body), `"token":""`) {
		t.Fatalf("GET /credentials/:id 应带来源且令牌为空: %d %s", codeGet, body)
	}
}

// 核心：在管理页改权限、启停、有效期、来源限制，连接器的下一次调用立刻按新的来。
func TestOAuthCredentialEditTakesEffectOnNextCall(t *testing.T) {
	e := newManageEnv(t)
	r := e.mustOAuthRow()

	code, names := e.tools(e.access)
	if code != http.StatusOK || !has(names, "terminal_exec") || has(names, "interactive_feedback") {
		t.Fatalf("初始：只有终端工具 got %d %v", code, names)
	}

	// 1) ExecMesh 兼容命名：工具名换成 exec 这一套（同一个权限位决定 tools/list 与 tools/call）。
	e.mustPut(r.ID, map[string]any{"permissions": map[string]any{"terminal": true, "terminal_compat": true}})
	if code, names := e.tools(e.access); code != http.StatusOK || has(names, "terminal_exec") || !has(names, "exec") {
		t.Fatalf("开了兼容命名后应暴露 exec 而不是 terminal_exec: %d %v", code, names)
	}

	// 2) 去掉终端、换成反馈：终端工具消失，治理工具出现。
	e.mustPut(r.ID, map[string]any{"permissions": map[string]any{"feedback": true}})
	code, names = e.tools(e.access)
	if code != http.StatusOK || has(names, "exec") || has(names, "terminal_exec") || !has(names, "interactive_feedback") {
		t.Fatalf("改成只有反馈后应只剩治理工具: %d %v", code, names)
	}
	// 改回终端，后面的断言用得到。
	e.mustPut(r.ID, map[string]any{"permissions": map[string]any{"terminal": true}})
	if _, names := e.tools(e.access); !has(names, "terminal_exec") {
		t.Fatalf("改回终端后应恢复: %v", names)
	}

	// 3) 停用 → 401；重新启用 → 恢复。
	e.mustPut(r.ID, map[string]any{"is_active": false})
	if code, _ := e.tools(e.access); code != http.StatusUnauthorized {
		t.Fatalf("停用后应 401，got %d", code)
	}
	e.mustPut(r.ID, map[string]any{"is_active": true})
	if code, _ := e.tools(e.access); code != http.StatusOK {
		t.Fatalf("重新启用后应恢复，got %d", code)
	}

	// 4) 有效期设成过去 → 401；清掉 → 恢复。
	e.mustPut(r.ID, map[string]any{"expires_at": "2020-01-01T00:00:00Z"})
	if code, _ := e.tools(e.access); code != http.StatusUnauthorized {
		t.Fatalf("过期后应 401，got %d", code)
	}
	e.mustPut(r.ID, map[string]any{"expires_at": nil})
	if code, _ := e.tools(e.access); code != http.StatusOK {
		t.Fatalf("清掉有效期后应恢复，got %d", code)
	}

	// 5) 来源限制：不含调用方 IP → 401；含 → 恢复。httptest 的默认来源是 192.0.2.1。
	e.mustPut(r.ID, map[string]any{"allowed_cidrs": []string{"198.51.100.0/24"}})
	if code, _ := e.toolsFrom(e.access, "192.0.2.1:4444"); code != http.StatusUnauthorized {
		t.Fatalf("来源不在白名单应 401，got %d", code)
	}
	e.mustPut(r.ID, map[string]any{"allowed_cidrs": []string{"192.0.2.0/24"}})
	if code, _ := e.toolsFrom(e.access, "192.0.2.1:4444"); code != http.StatusOK {
		t.Fatalf("来源在白名单应放行，got %d", code)
	}
	e.mustPut(r.ID, map[string]any{"allowed_cidrs": []string{}})

	// 6) 授权页（OAuth 授权列表）读到的是凭据当前的值，而不是批准时的快照。
	e.mustPut(r.ID, map[string]any{"terminal_hosts": []string{"RM-AAAA-BBBB-CCCC-DDDD"}, "terminal_mode_cap": "readonly"})
	code, body := e.rest(http.MethodGet, "/api/v1/oauth/grants", nil)
	if code != http.StatusOK {
		t.Fatalf("grants %d %s", code, body)
	}
	var grants struct {
		Grants []struct {
			ID           uint           `json:"id"`
			Hosts        []string       `json:"terminal_hosts"`
			ModeCap      string         `json:"terminal_mode_cap"`
			CredentialID uint           `json:"credential_id"`
			IsActive     bool           `json:"is_active"`
			Live         bool           `json:"live"`
			Permissions  map[string]any `json:"permissions"`
		} `json:"grants"`
	}
	_ = json.Unmarshal(body, &grants)
	if len(grants.Grants) != 1 {
		t.Fatalf("应有 1 条授权: %s", body)
	}
	g := grants.Grants[0]
	if g.ID != r.OAuth.GrantID || g.CredentialID != r.ID || !g.IsActive || !g.Live || g.Permissions["terminal"] != true ||
		len(g.Hosts) != 1 || g.Hosts[0] != "RM-AAAA-BBBB-CCCC-DDDD" || g.ModeCap != "readonly" {
		t.Fatalf("授权列表应反映凭据当前的值并带上凭据编号: %#v", g)
	}
}

// 管理员停用之后，连接器刷新令牌不能把它「刷」回启用（过去只在授权码首次兑换时启用，这里把它钉住）。
func TestOAuthRefreshDoesNotReactivateDisabledCredential(t *testing.T) {
	e := newManageEnv(t)
	r := e.mustOAuthRow()
	e.mustPut(r.ID, map[string]any{"is_active": false})

	access, refresh := e.refreshTokens(http.StatusOK)
	e.refresh = refresh
	if code, _ := e.tools(access); code != http.StatusUnauthorized {
		t.Fatalf("停用的凭据不能被刷新令牌复活，got %d", code)
	}
	if row := e.mustOAuthRow(); row.IsActive {
		t.Fatal("刷新不应改动凭据的启停")
	}

	// 管理员重新启用后，连接器手里的令牌恢复可用（暂停而不是撤销）。
	e.mustPut(r.ID, map[string]any{"is_active": true})
	if code, _ := e.tools(access); code != http.StatusOK {
		t.Fatalf("重新启用后应恢复，got %d", code)
	}
}

// 「删除」OAuth 授权凭据 = 撤销授权：令牌全部失效、刷新不再可用、列表里消失。
func TestOAuthCredentialDeleteRevokesGrant(t *testing.T) {
	e := newManageEnv(t)
	r := e.mustOAuthRow()
	if code, _ := e.tools(e.access); code != http.StatusOK {
		t.Fatalf("撤销前应可用: %d", code)
	}

	code, body := e.rest(http.MethodDelete, "/api/v1/credentials/"+itoa(r.ID), nil)
	if code != http.StatusOK || !strings.Contains(string(body), "revoked_grant") {
		t.Fatalf("删除应撤销授权: %d %s", code, body)
	}
	if e.oauthRow() != nil {
		t.Fatal("撤销后不应再出现在列表里")
	}
	if code, _ := e.tools(e.access); code != http.StatusUnauthorized {
		t.Fatalf("撤销后访问令牌应失效，got %d", code)
	}
	e.refreshTokens(http.StatusBadRequest)

	// 授权列表里这条标成已撤销；凭据行本身留在库里（历史依据）但已停用。
	_, gb := e.rest(http.MethodGet, "/api/v1/oauth/grants", nil)
	if !strings.Contains(string(gb), `"revoked":true`) {
		t.Fatalf("授权应标为已撤销: %s", gb)
	}
	cred, err := e.st.GetCredential(t.Context(), r.ID)
	if err != nil || cred.IsActive {
		t.Fatalf("凭据行应保留且已停用: %v %#v", err, cred)
	}
	// 再删一次：已经不可管理，按未找到处理。
	if code, _ := e.rest(http.MethodDelete, "/api/v1/credentials/"+itoa(r.ID), nil); code != http.StatusNotFound {
		t.Fatalf("重复删除应 404，got %d", code)
	}
}

// OAuth 凭据没有令牌：查看 / 重新生成给出明确的说法；整条记录回传、host_name、归档等边界。
func TestOAuthCredentialTokenOperationsAndUpdateBoundaries(t *testing.T) {
	e := newManageEnv(t)
	r := e.mustOAuthRow()

	for name, tc := range map[string]struct {
		path string
		body any
	}{
		"regenerate": {"/api/v1/credentials/" + itoa(r.ID) + "/regenerate", nil},
		"reveal":     {"/api/v1/credentials/" + itoa(r.ID) + "/reveal", map[string]string{"password": e.pass}},
	} {
		code, body := e.rest(http.MethodPost, tc.path, tc.body)
		if code != http.StatusBadRequest || !strings.Contains(string(body), "oauth_credential_no_token") {
			t.Fatalf("%s 应明确说明没有令牌: %d %s", name, code, body)
		}
	}

	// 前端会把列表里的整条记录回传：来源字段（oauth / hidden …）与令牌、强度一律被忽略而不是报错。
	whole := map[string]any{}
	for k, v := range r.raw {
		whole[k] = v
	}
	whole["hidden"] = true
	whole["oauth_source"] = "oauth"
	whole["oauth_grant_id"] = 1
	whole["note"] = "整条回传"
	e.mustPut(r.ID, whole)
	if got := e.mustOAuthRow(); got.raw["note"] != "整条回传" || got.OAuth == nil {
		t.Fatalf("整条回传应保存可改字段并保留来源: %#v", got.raw)
	}

	// host_name 被忽略；归档导出被拒绝且文案点名。
	e.mustPut(r.ID, map[string]any{"host_name": "wsl"})
	if got := e.mustOAuthRow(); got.HostName != "" {
		t.Fatalf("OAuth 凭据不保存 host_name: %q", got.HostName)
	}
	code, b := e.put(r.ID, map[string]any{"permissions": map[string]any{"terminal": true, "archive": true}, "archive_projects": []int{1}})
	if code != http.StatusBadRequest || !strings.Contains(b, "项目归档导出") {
		t.Fatalf("归档导出应被拒绝: %d %s", code, b)
	}
	if got := e.mustOAuthRow(); got.Permissions["archive"] == true {
		t.Fatal("被拒绝的更新不能有任何落库")
	}

	// 收紧不需要二次解锁，放宽需要：与普通令牌一致（这里去掉解锁头再试）。
	req := httptest.NewRequest(http.MethodPut, "/api/v1/credentials/"+itoa(r.ID), strings.NewReader(`{"is_active":false}`))
	req.Header.Set("Authorization", "Bearer "+e.jwt)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("停用是刹车，只需登录: %d %s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodPut, "/api/v1/credentials/"+itoa(r.ID), strings.NewReader(`{"is_active":true}`))
	req.Header.Set("Authorization", "Bearer "+e.jwt)
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	if w.Code == http.StatusOK {
		t.Fatalf("重新启用带终端能力的 OAuth 凭据应要求二次解锁，got %d %s", w.Code, w.Body.String())
	}
}

// 手动创建接口仍然不能造出 OAuth 隐藏凭据（来源只能由授权流程决定）。
func TestOAuthCredentialCannotBeForgedThroughCreate(t *testing.T) {
	e := newManageEnv(t)
	code, body := e.rest(http.MethodPost, "/api/v1/credentials", map[string]any{
		"name": "forged", "hidden": true, "oauth_source": "oauth", "permissions": map[string]any{"feedback": true},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("手动创建隐藏 / OAuth 来源的凭据应被拒绝: %d %s", code, body)
	}
}
