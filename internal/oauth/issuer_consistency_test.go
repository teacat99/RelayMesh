package oauth_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/api"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// RFC 9207：授权响应（批准 / 拒绝 / 出错三种重定向）里的 iss 必须与授权服务器元数据的 issuer 逐字相同，
// 否则客户端（Cursor 等 MCP 客户端）会报「OAuth authorization response issuer does not match the expected issuer」
// 并放弃这次授权（用户 #2936）。
//
// 事故原因：批准 / 拒绝来自 Web 的 REST 调用，没有可以推导 issuer 的原始请求，之前用不带请求的
// ResolvePublicBase 算 iss——环境变量与设置页都没配对外地址时只能得到 http://127.0.0.1，
// 而元数据里的 issuer 是按反代头推导的 https://域名。其余测试都预设了 PublicURL，没覆盖这条路径。
func TestAuthorizationResponseIssMatchesMetadataIssuer(t *testing.T) {
	cases := []struct {
		name      string
		publicURL string // 空 = 环境变量与设置页都没配，issuer 按请求头推导
		wantIss   string
	}{
		{"没配对外地址：按反代头推导", "", "https://relay.example.org"},
		{"配了对外地址：用配置值", "https://hub.example.test", "https://hub.example.test"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			st, _ := store.New(":memory:")
			enableOAuthServer(t, st)
			cfg := oauthTestCfg()
			cfg.PublicURL = tc.publicURL
			engine := api.NewServer(cfg, st, nil).Engine()
			jwt := loginJWT(t, engine, "admin", "oauth-test-pass")
			unlock := terminalUnlock(t, engine, jwt, "oauth-test-pass")

			// 公网上的客户端经反向代理访问：Host 是内网地址，真实域名在 X-Forwarded-* 里。
			viaProxy := func(req *http.Request) {
				req.Host = "127.0.0.1:18775"
				req.Header.Set("X-Forwarded-Proto", "https")
				req.Header.Set("X-Forwarded-Host", "relay.example.org")
			}

			// 客户端读到的 issuer（它会拿这个值去比对授权响应里的 iss）。
			wm := httptest.NewRecorder()
			rm := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
			viaProxy(rm)
			engine.ServeHTTP(wm, rm)
			if wm.Code != http.StatusOK {
				t.Fatalf("metadata %d %s", wm.Code, wm.Body.String())
			}
			var meta map[string]any
			_ = json.Unmarshal(wm.Body.Bytes(), &meta)
			issuer, _ := meta["issuer"].(string)
			if issuer != tc.wantIss {
				t.Fatalf("元数据 issuer=%q，期望 %q", issuer, tc.wantIss)
			}
			if meta["authorization_response_iss_parameter_supported"] != true {
				t.Fatalf("元数据没有声明 authorization_response_iss_parameter_supported，客户端不会校验 iss（本测试的前提不成立）")
			}

			clientID, redirectURI, _, _, challenge := registerTestClient(t, engine)

			// authorize 发起授权，返回待决请求编号（或错误重定向的 Location）。
			authorize := func(mutate func(string) string) (reqID, location string) {
				t.Helper()
				target := mutate(buildAuthorizeURL(clientID, redirectURI, "", challenge, "st"))
				w := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, target, nil)
				viaProxy(req)
				engine.ServeHTTP(w, req)
				if w.Code != http.StatusFound {
					t.Fatalf("authorize %d %s", w.Code, w.Body.String())
				}
				location = w.Header().Get("Location")
				if i := strings.Index(location, "req="); i >= 0 {
					reqID, _ = url.QueryUnescape(location[i+4:])
					if j := strings.IndexAny(reqID, "&"); j >= 0 {
						reqID = reqID[:j]
					}
				}
				return reqID, location
			}
			// decide 模拟 Web 授权页的 REST 调用：它的 Host / 转发头与发起授权的请求不一定相同，
			// 这里故意不带反代头——iss 必须取决于「发起授权那一刻」而不是「批准那一刻」的请求。
			decide := func(reqID string, approve bool) string {
				t.Helper()
				body, _ := json.Marshal(map[string]any{
					"approve": approve, "nonce": reqID, "terminal_hosts": []string{"*"}, "terminal_mode_cap": "approve",
				})
				w := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/requests/"+reqID+"/decision", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+jwt)
				req.Header.Set("X-Terminal-Unlock", unlock)
				engine.ServeHTTP(w, req)
				if w.Code != http.StatusOK {
					t.Fatalf("decision(approve=%v) %d %s", approve, w.Code, w.Body.String())
				}
				var res map[string]any
				_ = json.Unmarshal(w.Body.Bytes(), &res)
				redirect, _ := res["redirect_url"].(string)
				return redirect
			}
			issOf := func(what, location string) string {
				t.Helper()
				u, err := url.Parse(location)
				if err != nil {
					t.Fatalf("%s 的重定向地址解析失败: %v", what, err)
				}
				iss, ok := u.Query()["iss"]
				if !ok || len(iss) != 1 {
					t.Fatalf("%s 的重定向里 iss 参数个数不对（RFC 9207 要求恰好一个）: %s", what, location)
				}
				return iss[0]
			}

			reqID, _ := authorize(func(s string) string { return s })
			approved := decide(reqID, true)
			if !strings.Contains(approved, "code=") {
				t.Fatalf("批准的重定向里没有授权码: %s", approved)
			}
			if got := issOf("批准", approved); got != issuer {
				t.Fatalf("批准的重定向 iss=%q，元数据 issuer=%q：客户端会判定「issuer 不匹配」并拒绝授权", got, issuer)
			}

			reqID, _ = authorize(func(s string) string { return s })
			denied := decide(reqID, false)
			if !strings.Contains(denied, "error=access_denied") {
				t.Fatalf("拒绝的重定向里没有 access_denied: %s", denied)
			}
			if got := issOf("拒绝", denied); got != issuer {
				t.Fatalf("拒绝的重定向 iss=%q，元数据 issuer=%q", got, issuer)
			}

			_, errLoc := authorize(func(s string) string {
				return strings.Replace(s, "response_type=code", "response_type=token", 1)
			})
			if !strings.Contains(errLoc, "error=unsupported_response_type") {
				t.Fatalf("出错重定向不是 unsupported_response_type: %s", errLoc)
			}
			if got := issOf("出错", errLoc); got != issuer {
				t.Fatalf("出错重定向 iss=%q，元数据 issuer=%q", got, issuer)
			}
		})
	}
}
