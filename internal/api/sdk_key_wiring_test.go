package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 这一组测试守的是「装配」：终端 Hub 在真实的 Engine 里拿到了对外地址与保险库，兑换入口真的挂在公开路由上。
// Hub 保管 Key 的逻辑本身（票据、限速、审计、密文）在 internal/terminal 与 internal/embedding 里测。

const (
	sdkWiringKey  = "crsr_wiring_canary_7f3a9c1e5b2d4086"
	sdkSettingsAt = "/api/v1/terminal/sdk/settings"
	sdkKeyAt      = "/api/v1/terminal/sdk/key"
	sdkRedeemAt   = "/sdk/cursor/key"
)

// newSDKWiredServer 装配一台完整的服务。内存库没有数据目录，Hub 保管 Key 所需的主密钥文件就没处放，
// 所以这里默认给它一个临时目录；dir 传空串表示「就要没有数据目录」。prep 在 Hub 创建之前改库（比如存设置页的对外地址）。
func newSDKWiredServer(t *testing.T, dir string, mutate func(*config.Config), prep func(*store.Store)) *Server {
	t.Helper()
	cfg := &config.Config{
		ProjectID:   "sdk-wired",
		WebUsername: "admin",
		WebPassword: wiredPassword,
		JWTSecret:   wiredJWTSecret,
		MCPToken:    wiredMCPToken,
	}
	if mutate != nil {
		mutate(cfg)
	}
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	st.SetDataDir(dir)
	if prep != nil {
		prep(st)
	}
	srv := NewServer(cfg, st, nil)
	srv.Start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
		_ = st.Close()
	})
	return srv
}

// rawCall 与 wiredCall 一样走真实的 Engine，但把响应记录器整个还回来（要看响应头）。
func rawCall(srv *Server, method, path string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	srv.Engine().ServeHTTP(w, req)
	return w
}

func subMap(t *testing.T, res wiredResp, key string) map[string]any {
	t.Helper()
	m, ok := res.Body[key].(map[string]any)
	if !ok {
		t.Fatalf("响应里没有对象 %q: %s", key, res.Raw)
	}
	return m
}

// 主机访问本 Hub 的地址只来自配置：环境变量 > 设置页的「对外地址」；两处都没有就是「没有」，
// 绝不按请求头（Host / X-Forwarded-*）推导——请求头调用方说了算，指向别处就等于把票据送给别人。
func TestWiredSDKHubAddressComesOnlyFromConfiguration(t *testing.T) {
	saved := func(u string) func(*store.Store) {
		return func(st *store.Store) {
			p := model.DefaultOAuthPolicy()
			p.PublicURL = u
			if err := st.SaveOAuthPolicy(context.Background(), p); err != nil {
				t.Fatalf("保存对外地址: %v", err)
			}
		}
	}
	cases := []struct {
		name       string
		env        string
		settings   string
		wantURL    string
		wantSource string
		installOK  bool
		ticketOK   bool
	}{
		{"环境变量", "https://hub.example.com/", "", "https://hub.example.com", "env", true, true},
		{"设置页的对外地址", "", "https://oauth.example.com", "https://oauth.example.com", "oauth", true, true},
		{"两处都有时环境变量优先", "https://env.example.com", "https://oauth.example.com", "https://env.example.com", "env", true, true},
		{"http 地址能装垫片、不能送 Key", "http://hub.lan:18775", "", "http://hub.lan:18775", "env", true, false},
		{"环回地址的 http 也能送 Key", "http://127.0.0.1:18775", "", "http://127.0.0.1:18775", "env", true, true},
		{"两处都没设就是没有", "", "", "", "none", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newSDKWiredServer(t, t.TempDir(), func(c *config.Config) { c.PublicURL = tc.env },
				func() func(*store.Store) {
					if tc.settings == "" {
						return nil
					}
					return saved(tc.settings)
				}())
			jwt := wiredLogin(t, srv)
			// 请求头里塞一个看起来更「像样」的地址：它不能影响结果。
			res := wiredCall(srv, "GET", sdkSettingsAt, nil,
				"Authorization", "Bearer "+jwt,
				"X-Forwarded-Host", "evil.example.com", "X-Forwarded-Proto", "https")
			if res.Code != http.StatusOK {
				t.Fatalf("读设置: %d %s", res.Code, res.Raw)
			}
			hub := subMap(t, res, "hub")
			if got, _ := hub["url"].(string); got != tc.wantURL {
				t.Errorf("地址应为 %q，实际 %q", tc.wantURL, got)
			}
			if got, _ := hub["source"].(string); got != tc.wantSource {
				t.Errorf("来源应为 %q，实际 %q", tc.wantSource, got)
			}
			if got, _ := hub["install_ok"].(bool); got != tc.installOK {
				t.Errorf("install_ok 应为 %t，实际 %t（%s）", tc.installOK, got, res.Raw)
			}
			if got, _ := hub["ticket_ok"].(bool); got != tc.ticketOK {
				t.Errorf("ticket_ok 应为 %t，实际 %t（%s）", tc.ticketOK, got, res.Raw)
			}
			if strings.Contains(res.Raw, "evil.example.com") {
				t.Errorf("请求头里的地址不能出现在结果里: %s", res.Raw)
			}
		})
	}
}

// Hub 保管 Key 的整条装配：有数据目录才能保存；保存后主密钥文件才出现；数据库、响应、审计里都没有 Key；
// 兑换入口是挂在真实 Engine 上的公开路由，任何失败都是同一个 401。
func TestWiredSDKHubKeyThroughTheRealEngine(t *testing.T) {
	dir := t.TempDir()
	srv := newSDKWiredServer(t, dir, nil, nil)
	jwt := wiredLogin(t, srv)
	login := []string{"Authorization", "Bearer " + jwt}
	unlocked := append(append([]string{}, login...), "X-Terminal-Unlock", wiredUnlock(t, srv, jwt))
	masterKey := filepath.Join(dir, "master.key")

	// 有数据目录：保险库可用；还没保存时也没有主密钥文件（用到才创建）。
	res := wiredCall(srv, "GET", sdkSettingsAt, nil, login...)
	if res.Code != http.StatusOK {
		t.Fatalf("读设置: %d %s", res.Code, res.Raw)
	}
	if key := subMap(t, res, "key"); key["vault_ok"] != true || key["set"] != false {
		t.Fatalf("有数据目录、没保存过：vault_ok 应为 true、set 应为 false: %s", res.Raw)
	}
	if _, err := os.Stat(masterKey); err == nil {
		t.Fatalf("没保存过 Key 就不该创建主密钥文件")
	}

	// 只登录、没解锁：保存与清除都被拒绝，什么都没留下。
	for _, rt := range []struct{ method, path string }{{"PUT", sdkKeyAt}, {"DELETE", sdkKeyAt}} {
		var body any
		if rt.method == "PUT" {
			body = map[string]any{"key": sdkWiringKey}
		}
		if res := wiredCall(srv, rt.method, rt.path, body, login...); res.Code != http.StatusForbidden {
			t.Fatalf("没解锁就 %s %s 应得到 403，实际 %d %s", rt.method, rt.path, res.Code, res.Raw)
		}
	}
	if _, err := os.Stat(masterKey); err == nil {
		t.Fatalf("被拒绝的保存不该创建主密钥文件")
	}

	// MCP 令牌不能碰：整个管理面都不认。
	if res := wiredCall(srv, "PUT", sdkKeyAt, map[string]any{"key": sdkWiringKey}, "Authorization", "Bearer "+wiredMCPToken); res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
		t.Fatalf("MCP 令牌保存 Key 应得到 403 mcp_token_forbidden: %d %s", res.Code, res.Raw)
	}

	// 解锁后保存：响应只有状态；主密钥文件出现且只有所有者可读写。
	res = wiredCall(srv, "PUT", sdkKeyAt, map[string]any{"key": sdkWiringKey}, unlocked...)
	if res.Code != http.StatusOK {
		t.Fatalf("保存 Key: %d %s", res.Code, res.Raw)
	}
	if key := subMap(t, res, "key"); key["set"] != true || key["readable"] != true {
		t.Fatalf("保存后应为 set + readable: %s", res.Raw)
	}
	if strings.Contains(res.Raw, sdkWiringKey) {
		t.Fatalf("保存响应里不能有 Key: %s", res.Raw)
	}
	info, err := os.Stat(masterKey)
	if err != nil {
		t.Fatalf("保存后应创建主密钥文件: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("主密钥文件权限应为 0600，实际 %o", perm)
	}
	blob, _, ok, err := srv.store.GetTerminalSDKKeyBlob(context.Background())
	if err != nil || !ok || blob == "" {
		t.Fatalf("库里应有一份密文: ok=%t err=%v", ok, err)
	}
	if strings.Contains(blob, sdkWiringKey) {
		t.Fatalf("库里存的不能是明文")
	}

	// 之后读设置、读审计：都没有 Key，审计里有这次保存。
	if res := wiredCall(srv, "GET", sdkSettingsAt, nil, login...); strings.Contains(res.Raw, sdkWiringKey) || subMap(t, res, "key")["set"] != true {
		t.Fatalf("读设置应只显示状态: %s", res.Raw)
	}
	audit := wiredCall(srv, "GET", "/api/v1/terminal/audit", nil, login...)
	if audit.Code != http.StatusOK || !strings.Contains(audit.Raw, "sdk_key_set") {
		t.Fatalf("审计里应有 sdk_key_set: %d %s", audit.Code, audit.Raw)
	}
	if strings.Contains(audit.Raw, sdkWiringKey) {
		t.Fatalf("审计里不能有 Key: %s", audit.Raw)
	}

	// 兑换入口：公开（不需要登录）、只收 POST、任何失败都是同一个 401，且禁止缓存。
	for _, tc := range []struct {
		name    string
		headers []string
	}{
		{"没带票据", nil},
		{"随便一张票据", []string{"Authorization", "Bearer abcdefghijklmnopqrstuvwxyz012345"}},
		{"MCP 令牌", []string{"Authorization", "Bearer " + wiredMCPToken}},
		{"登录 JWT", login},
	} {
		w := rawCall(srv, "POST", sdkRedeemAt, tc.headers...)
		if w.Code != http.StatusUnauthorized || strings.TrimSpace(w.Body.String()) != `{"error":"unauthorized"}` {
			t.Errorf("%s：应得到统一的 401，实际 %d %s", tc.name, w.Code, w.Body.String())
		}
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("%s：Cache-Control 应为 no-store，实际 %q", tc.name, cc)
		}
		if strings.Contains(w.Body.String(), sdkWiringKey) {
			t.Errorf("%s：失败的响应里不能有 Key", tc.name)
		}
	}
	if w := rawCall(srv, "GET", sdkRedeemAt); w.Code == http.StatusOK && strings.Contains(w.Body.String(), `"key"`) {
		t.Errorf("兑换入口只该收 POST：GET 不能拿到 Key: %d %s", w.Code, w.Body.String())
	}

	// 清除：回到「没保存」；主密钥文件留着（嵌入服务也用它）。
	res = wiredCall(srv, "DELETE", sdkKeyAt, nil, append(append([]string{}, login...), "X-Terminal-Unlock", wiredUnlock(t, srv, jwt))...)
	if res.Code != http.StatusOK || subMap(t, res, "key")["set"] != false {
		t.Fatalf("清除 Key: %d %s", res.Code, res.Raw)
	}
	if _, err := os.Stat(masterKey); err != nil {
		t.Errorf("清除 Key 不该删主密钥文件: %v", err)
	}
}

// 没有数据目录（内存库）时：设置页能看到「保险库不可用」，保存被明确拒绝，什么都没写。
func TestWiredSDKHubKeyNeedsADataDirectory(t *testing.T) {
	srv := newSDKWiredServer(t, "", nil, nil)
	jwt := wiredLogin(t, srv)
	login := []string{"Authorization", "Bearer " + jwt}
	unlocked := append(append([]string{}, login...), "X-Terminal-Unlock", wiredUnlock(t, srv, jwt))

	res := wiredCall(srv, "GET", sdkSettingsAt, nil, login...)
	if key := subMap(t, res, "key"); key["vault_ok"] != false {
		t.Fatalf("没有数据目录时 vault_ok 应为 false: %s", res.Raw)
	}
	res = wiredCall(srv, "PUT", sdkKeyAt, map[string]any{"key": sdkWiringKey}, unlocked...)
	if res.Code != http.StatusConflict || res.str("code") != "vault_unavailable" {
		t.Fatalf("没有数据目录时保存应得到 409 vault_unavailable: %d %s", res.Code, res.Raw)
	}
	if strings.Contains(res.Raw, sdkWiringKey) {
		t.Fatalf("拒绝的响应里不能有 Key: %s", res.Raw)
	}
	if _, _, ok, _ := srv.store.GetTerminalSDKKeyBlob(context.Background()); ok {
		t.Fatalf("被拒绝的保存不该写库")
	}
}
