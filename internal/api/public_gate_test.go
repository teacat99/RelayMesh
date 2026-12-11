package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// #366 一期的公网安全门回归测试（H2 状态接口匿名最小化、H3 登录请求体上限、H4 改 / 重置口令吊销旧令牌）。
// 图片直链的门（H1）见 image_access_test.go。

// gateRawToken 签一个管理员 JWT。iat 为 0 表示不带该字段（模拟旧版本签发的令牌）。
func gateRawToken(t *testing.T, sub string, iat int64) string {
	t.Helper()
	claims := jwt.MapClaims{"sub": sub, "role": "admin", "exp": time.Now().Add(24 * time.Hour).Unix()}
	if iat != 0 {
		claims["iat"] = iat
	}
	return signTestJWT(t, jwt.SigningMethodHS256, testStrongJWTSecret, claims)
}

func gateBearer(raw string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + raw}
}

// gateMarker 读出库里的令牌分界线（Unix 秒）。
func gateMarker(t *testing.T, st *store.Store) int64 {
	t.Helper()
	creds, err := st.GetAuthCredentials(t.Context())
	if err != nil || creds == nil {
		t.Fatalf("读取凭据记录: %v / %v", creds, err)
	}
	return creds.TokensValidAfter
}

// ---------------------------------------------------------------- H2：状态接口

func TestStatus_IdentityOnlyForLoggedInCallers(t *testing.T) {
	st := newMemStore(t)
	auth, engine := newCredsTestAuth(t, st, "env-password-123")
	auth.cfg.HostName = "lab-box"
	auth.cfg.Version = "v9.9.9-gate"
	auth.cfg.MCPToken = "mcp-token-for-gate-test"
	now := time.Now().Unix()

	hidden := func(name string, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("%s：状态接口应保持 200，实际 %d", name, w.Code)
		}
		body := decodeBody(t, w)
		for _, k := range []string{"current_username", "host_name"} {
			if _, has := body[k]; has {
				t.Fatalf("%s：匿名可见的状态里不应出现 %s：%v", name, k, body)
			}
		}
		// 匿名仍然需要的字段都在：前端启动、部署脚本的版本核验、发布门禁与监控都靠它们。
		if body["auth_required"] != true || body["version"] != "v9.9.9-gate" || body["project_id"] != "test-proj" || body["run_mode"] != "serve" {
			t.Fatalf("%s：匿名应仍能拿到登录要求 / 版本 / 项目 / 运行方式：%v", name, body)
		}
	}
	hidden("匿名", doReq(engine, http.MethodGet, "/status", nil))
	hidden("乱写的令牌", doReq(engine, http.MethodGet, "/status", gateBearer("not-a-jwt")))
	otherSecret := signTestJWT(t, jwt.SigningMethodHS256, "some-other-secret-value-0123456789abcdef", jwt.MapClaims{
		"sub": "admin", "role": "admin", "exp": time.Now().Add(time.Hour).Unix(), "iat": now,
	})
	hidden("别的密钥签的令牌", doReq(engine, http.MethodGet, "/status", gateBearer(otherSecret)))
	hidden("MCP 令牌（不是网页登录令牌）", doReq(engine, http.MethodGet, "/status", gateBearer("mcp-token-for-gate-test")))
	hidden("放在查询串里的有效令牌（只认请求头）", doReq(engine, http.MethodGet, "/status?token="+gateRawToken(t, "admin", now), nil))

	body := decodeBody(t, doReq(engine, http.MethodGet, "/status", gateBearer(gateRawToken(t, "admin", now))))
	if body["current_username"] != "admin" || body["host_name"] != "lab-box" {
		t.Fatalf("带有效登录令牌的请求应拿到用户名与主机名：%v", body)
	}
}

// 没设口令（免密模式）时没有「登录」可言，保持旧行为。
func TestStatus_OpenModeKeepsIdentityVisible(t *testing.T) {
	st := newMemStore(t)
	auth, engine := newCredsTestAuth(t, st, "")
	auth.cfg.HostName = "lab-box"
	body := decodeBody(t, doReq(engine, http.MethodGet, "/status", nil))
	if body["auth_required"] != false || body["current_username"] != "admin" || body["host_name"] != "lab-box" {
		t.Fatalf("免密模式应照旧返回用户名与主机名：%v", body)
	}
}

// 读不到凭据时按「需要登录」处理，更不能把身份信息白送给匿名访问者。
func TestStatus_HidesIdentityWhenCredentialsUnreadable(t *testing.T) {
	st := newMemStore(t)
	if err := st.SaveAuthCredentials(t.Context(), "root", "db-password-789"); err != nil {
		t.Fatal(err)
	}
	auth, engine := newCredsTestAuth(t, st, "")
	auth.cfg.HostName = "lab-box"
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	body := decodeBody(t, doReq(engine, http.MethodGet, "/status", nil))
	if body["auth_required"] != true {
		t.Fatalf("读不到凭据时应报告需要登录：%v", body)
	}
	if _, has := body["current_username"]; has {
		t.Fatalf("读不到凭据时不应返回用户名：%v", body)
	}
	if _, has := body["host_name"]; has {
		t.Fatalf("读不到凭据时不应返回主机名：%v", body)
	}
}

// ---------------------------------------------------------------- H3：登录请求体上限

func newGateServer(t *testing.T) *Server {
	t.Helper()
	cfg := &config.Config{ProjectID: "gate-proj", WebUsername: "admin", WebPassword: "gate-password-1234", JWTSecret: testStrongJWTSecret}
	srv := NewServer(cfg, newMemStore(t), nil)
	t.Cleanup(func() { srv.Shutdown(context.Background()) })
	return srv
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// endlessJSONReader 产生一个永远不会闭合的 JSON 对象，最多吐 8 MiB（防止万一被整个读取时测试挂死）。
type endlessJSONReader struct {
	prefix string
	off    int
	n      int
}

func (e *endlessJSONReader) Read(p []byte) (int, error) {
	if e.n >= 8<<20 {
		return 0, io.EOF
	}
	for i := range p {
		if e.off < len(e.prefix) {
			p[i] = e.prefix[e.off]
			e.off++
		} else {
			p[i] = 'a'
		}
	}
	e.n += len(p)
	return len(p), nil
}

func TestLogin_BodyIsCapped(t *testing.T) {
	srv := newGateServer(t)
	login := func(body io.Reader, contentLength int64) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", body)
		req.Header.Set("Content-Type", "application/json")
		req.ContentLength = contentLength
		w := httptest.NewRecorder()
		srv.Engine().ServeHTTP(w, req)
		return w
	}

	// 正常请求不受影响。
	ok := `{"username":"admin","password":"gate-password-1234"}`
	if w := login(strings.NewReader(ok), int64(len(ok))); w.Code != http.StatusOK {
		t.Fatalf("正常登录应成功，实际 %d：%s", w.Code, w.Body.String())
	}

	// 声明了超限长度：直接 413，请求体一个字节都不读。
	huge := `{"username":"` + strings.Repeat("a", 1<<20) + `"}`
	counting := &countingReader{r: strings.NewReader(huge)}
	if w := login(counting, int64(len(huge))); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("声明超限长度应返回 413，实际 %d：%s", w.Code, w.Body.String())
	}
	if counting.n != 0 {
		t.Fatalf("声明超限的请求体不应被读取，实际读了 %d 字节", counting.n)
	}

	// 恰好在上限内的请求仍然放行到处理器（口令不对 → 401，而不是 413）。
	pad := strings.Repeat("p", loginBodyMax-len(`{"username":"admin","password":""}`))
	atLimit := `{"username":"admin","password":"` + pad + `"}`
	if len(atLimit) != loginBodyMax {
		t.Fatalf("测试数据长度不对：%d", len(atLimit))
	}
	if w := login(strings.NewReader(atLimit), int64(len(atLimit))); w.Code != http.StatusUnauthorized {
		t.Fatalf("恰好等于上限的请求应进入校验并因口令错误返回 401，实际 %d", w.Code)
	}

	// 没声明长度（分块传输）：读到上限就停，按请求体无效回 400，不会把整个请求体吞下去。
	endless := &endlessJSONReader{prefix: `{"username":"`}
	if w := login(endless, -1); w.Code != http.StatusBadRequest {
		t.Fatalf("分块的超大请求体应按无效请求返回 400，实际 %d：%s", w.Code, w.Body.String())
	}
	if endless.n > loginBodyMax+1 {
		t.Fatalf("分块请求体最多读到上限（%d）+1 字节，实际读了 %d", loginBodyMax, endless.n)
	}
}

// ---------------------------------------------------------------- H4：改 / 重置口令吊销旧令牌

func TestPasswordChange_RevokesOlderTokens(t *testing.T) {
	st := newMemStore(t)
	if err := st.SaveAuthCredentials(t.Context(), failClosedDBUser, failClosedDBPassword); err != nil {
		t.Fatal(err)
	}
	marker := gateMarker(t, st)
	if marker <= 0 {
		t.Fatalf("保存口令应写入令牌分界线，实际 %d", marker)
	}
	auth, engine := newCredsTestAuth(t, st, "")

	cases := []struct {
		name string
		raw  string
		want int
	}{
		{"改口令之前签发（早 1 秒）", gateRawToken(t, "root", marker-1), http.StatusUnauthorized},
		{"改口令之前签发（早一天）", gateRawToken(t, "root", marker-86400), http.StatusUnauthorized},
		{"旧版本签发、没有 iat 的令牌无法证明自己晚于改口令", gateRawToken(t, "root", 0), http.StatusUnauthorized},
		{"与分界线同一秒（改口令当下签发的新令牌）", gateRawToken(t, "root", marker), http.StatusOK},
		{"改口令之后签发", gateRawToken(t, "root", marker+5), http.StatusOK},
	}
	for _, c := range cases {
		for _, route := range []string{"/plain", "/stream"} {
			if w := doReq(engine, http.MethodGet, route, gateBearer(c.raw)); w.Code != c.want {
				t.Fatalf("%s：%s 应返回 %d，实际 %d", c.name, route, c.want, w.Code)
			}
		}
		// 终端等不经过中间件、直接校验令牌的路径同一口径。
		_, okJWT := auth.VerifyJWTToken(c.raw)
		_, okHuman := auth.VerifyHumanJWT(c.raw)
		if wantOK := c.want == http.StatusOK; okJWT != wantOK || okHuman != wantOK {
			t.Fatalf("%s：VerifyJWTToken=%v VerifyHumanJWT=%v，期望 %v", c.name, okJWT, okHuman, wantOK)
		}
	}

	// 登录签发的新令牌可用。
	w := postJSON(engine, "/login", `{"username":"`+failClosedDBUser+`","password":"`+failClosedDBPassword+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("登录应成功，实际 %d：%s", w.Code, w.Body.String())
	}
	fresh, _ := decodeBody(t, w)["token"].(string)
	if w := doReq(engine, http.MethodGet, "/plain", gateBearer(fresh)); w.Code != http.StatusOK {
		t.Fatalf("登录签发的令牌应可用，实际 %d", w.Code)
	}

	// 失效的令牌也不能靠状态接口换到身份信息。
	body := decodeBody(t, doReq(engine, http.MethodGet, "/status", gateBearer(gateRawToken(t, "root", marker-1))))
	if _, has := body["current_username"]; has {
		t.Fatalf("已被吊销的令牌不应在状态接口里拿到用户名：%v", body)
	}
}

func TestChangeCredentials_RevokesOtherSessionsKeepsTheCurrentOne(t *testing.T) {
	st := newMemStore(t)
	_, engine := newCredsTestAuth(t, st, "env-password-123")
	otherDevice := gateRawToken(t, "admin", time.Now().Unix()-10) // 另一台设备上早先登录得到的令牌
	if w := doReq(engine, http.MethodGet, "/plain", gateBearer(otherDevice)); w.Code != http.StatusOK {
		t.Fatalf("改口令之前令牌应有效，实际 %d", w.Code)
	}

	w := postJSON(engine, "/change-direct", `{"old_password":"env-password-123","new_username":"root2","new_password":"brand-new-pass-1"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("改口令应成功，实际 %d：%s", w.Code, w.Body.String())
	}
	current, _ := decodeBody(t, w)["token"].(string)
	if current == "" {
		t.Fatalf("改口令应签发新令牌")
	}
	if w := doReq(engine, http.MethodGet, "/plain", gateBearer(otherDevice)); w.Code != http.StatusUnauthorized {
		t.Fatalf("改口令之后，其它设备上的旧令牌应立即作废，实际 %d", w.Code)
	}
	if w := doReq(engine, http.MethodGet, "/plain", gateBearer(current)); w.Code != http.StatusOK {
		t.Fatalf("改口令时签发的新令牌应继续有效（当前会话不被踢下线），实际 %d", w.Code)
	}
}

func TestResetCredentials_RevokesOlderTokensAndFallsBackToEnv(t *testing.T) {
	st := newMemStore(t)
	ctx := t.Context()
	if err := st.SaveAuthCredentials(ctx, "root", "db-password-789"); err != nil {
		t.Fatal(err)
	}
	auth, engine := newCredsTestAuth(t, st, "env-password-123")
	if w := postJSON(engine, "/login", `{"username":"root","password":"db-password-789"}`); w.Code != http.StatusOK {
		t.Fatalf("重置之前库里的口令生效，实际 %d", w.Code)
	}

	if err := st.ResetAuthCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	creds, err := st.GetAuthCredentials(ctx)
	if err != nil || creds == nil {
		t.Fatalf("重置后应留下只带分界线的记录：%v / %v", creds, err)
	}
	if creds.Username != "" || creds.Password != "" || creds.TokensValidAfter <= 0 {
		t.Fatalf("重置后的记录应没有账号口令、只有分界线：%+v", creds)
	}
	marker := creds.TokensValidAfter

	// 读取方对空的用户名 / 口令一律回退到环境变量，效果与没有这条记录相同。
	user, pass, err := auth.EffectiveCredentials(ctx)
	if err != nil || user != "admin" || pass != "env-password-123" {
		t.Fatalf("重置后应回退到环境变量凭据，实际 %q / %q / %v", user, pass, err)
	}
	if body := decodeBody(t, doReq(engine, http.MethodGet, "/status", nil)); body["is_customized"] != false {
		t.Fatalf("重置后不应再算已自定义：%v", body)
	}

	if w := doReq(engine, http.MethodGet, "/plain", gateBearer(gateRawToken(t, "root", marker-1))); w.Code != http.StatusUnauthorized {
		t.Fatalf("重置之前签发的令牌应作废，实际 %d", w.Code)
	}
	if w := doReq(engine, http.MethodGet, "/plain", gateBearer(gateRawToken(t, "admin", marker))); w.Code != http.StatusOK {
		t.Fatalf("重置之后签发的令牌应有效，实际 %d", w.Code)
	}
	if w := postJSON(engine, "/login", `{"username":"root","password":"db-password-789"}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("重置后旧的库内口令不应再能登录，实际 %d", w.Code)
	}
	w := postJSON(engine, "/login", `{"username":"admin","password":"env-password-123"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("重置后环境变量口令应能登录，实际 %d：%s", w.Code, w.Body.String())
	}
}

// 口令只来自环境变量、从没改过时没有分界线：部署新版本本身不能把任何人踢下线。
func TestEnvOnlyPassword_NeverRevokesTokens(t *testing.T) {
	st := newMemStore(t)
	_, engine := newCredsTestAuth(t, st, "env-password-123")
	for name, raw := range map[string]string{
		"带 iat（一天前签发）":      gateRawToken(t, "admin", time.Now().Unix()-86400),
		"不带 iat（旧版本签发）":     gateRawToken(t, "admin", 0),
		"带 iat（远早于任何改动的时间）": gateRawToken(t, "admin", 1),
	} {
		if w := doReq(engine, http.MethodGet, "/plain", gateBearer(raw)); w.Code != http.StatusOK {
			t.Fatalf("%s：没改过口令时不应吊销，实际 %d", name, w.Code)
		}
	}
}

// 失效令牌既不放行，也不会被「滑动续期」换成一张新票；有效令牌的续期令牌继续有效。
func TestRevokedTokenIsNeitherServedNorRenewed(t *testing.T) {
	st := newMemStore(t)
	if err := st.SaveAuthCredentials(t.Context(), "root", "db-password-789"); err != nil {
		t.Fatal(err)
	}
	marker := gateMarker(t, st)
	_, engine := newCredsTestAuth(t, st, "")

	w := doReq(engine, http.MethodGet, "/plain", gateBearer(gateRawToken(t, "root", marker-5)))
	if w.Code != http.StatusUnauthorized || w.Header().Get("X-Renewed-Token") != "" {
		t.Fatalf("失效令牌应 401 且不得拿到续期令牌，实际 %d / %q", w.Code, w.Header().Get("X-Renewed-Token"))
	}

	// gateRawToken 的有效期是 24 小时（不足 3 天），请求时会被静默续期。
	w = doReq(engine, http.MethodGet, "/plain", gateBearer(gateRawToken(t, "root", marker)))
	renewed := w.Header().Get("X-Renewed-Token")
	if w.Code != http.StatusOK || renewed == "" {
		t.Fatalf("有效且临近过期的令牌应放行并续期，实际 %d / %q", w.Code, renewed)
	}
	if w := doReq(engine, http.MethodGet, "/plain", gateBearer(renewed)); w.Code != http.StatusOK {
		t.Fatalf("续期得到的令牌应继续有效（它的 iat 不早于分界线），实际 %d", w.Code)
	}
}

// 终端路径直接校验令牌：库读不到且没有环境变量口令兜底时失败即关闭；有环境变量口令兜底时按「没有分界线」处理，与中间件同一口径。
func TestVerifyJWTToken_FailsClosedWhenMarkerUnreadable(t *testing.T) {
	st := newMemStore(t)
	if err := st.SaveAuthCredentials(t.Context(), "root", "db-password-789"); err != nil {
		t.Fatal(err)
	}
	// 令牌要在凭据写入之后、按库里的分界线签：iat 与分界线都精确到秒，先签令牌再写凭据时，只要中间恰好跨过一个整秒
	// （建内存库要几十毫秒，机器忙时更久），iat 就比分界线早一秒，被当成「改密码之前签的失效令牌」，「库健康时有效令牌应通过」随机失败。
	tok := gateRawToken(t, "root", gateMarker(t, st))
	auth, _ := newCredsTestAuth(t, st, "")
	if _, ok := auth.VerifyJWTToken(tok); !ok {
		t.Fatalf("库健康时有效令牌应通过")
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := auth.VerifyJWTToken(tok); ok {
		t.Fatalf("读不到凭据且没有环境变量口令时，终端路径的令牌校验必须失败即关闭")
	}

	st2 := newMemStore(t)
	auth2, _ := newCredsTestAuth(t, st2, "env-password-123")
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := auth2.VerifyJWTToken(tok); !ok {
		t.Fatalf("有环境变量口令兜底时，读不到库应按没有分界线处理，令牌照常通过")
	}
}
